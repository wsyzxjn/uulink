package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync/atomic"
	"time"

	"github.com/wsyzxjn/uulink/pkg/api"
	"github.com/wsyzxjn/uulink/pkg/logging"
	"github.com/wsyzxjn/uulink/pkg/peer"
	"github.com/wsyzxjn/uulink/pkg/tunnel"
)

var sessionGeneration atomic.Uint64
var errTransportLost = errors.New("transport disconnected")

const disconnectGrace = 10 * time.Second

func nextSessionID(base string) string { return fmt.Sprintf("%s-g%d", base, sessionGeneration.Add(1)) }

func waitRecovery(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func recoveryDelay(attempt int) time.Duration {
	attempt = min(max(attempt, 0), 6)
	base := min(time.Second*time.Duration(1<<attempt), 60*time.Second)
	return min(base+time.Duration(rand.Int64N(int64(base/5)+1)), 60*time.Second)
}

func recoveryDelayForError(err error, attempt int) time.Duration {
	var respErr *api.ResponseError
	if errors.As(err, &respErr) {
		switch respErr.Code {
		case api.CodeTooFrequent:
			return longCooldown(attempt)
		case api.CodeControlledDeviceOffline:
			// When the target device is offline, back off further (up to 5 minutes)
			// to avoid hammering the API during long peer WAN outages.
			delays := [...]time.Duration{
				15 * time.Second,
				30 * time.Second,
				1 * time.Minute,
				2 * time.Minute,
				5 * time.Minute,
			}
			idx := min(attempt, len(delays)-1)
			base := delays[idx]
			return base + time.Duration(rand.Int64N(int64(10*time.Second)+1))
		}
	}
	var controlErr *peer.ControlError
	if errors.As(err, &controlErr) && controlErr.Code == peer.CodeInternationalConnectDenied {
		return longCooldown(attempt)
	}
	return recoveryDelay(attempt)
}

func longCooldown(attempt int) time.Duration {
	minutes := [...]time.Duration{1, 2, 5, 10, 15}
	base := minutes[min(attempt, len(minutes)-1)] * time.Minute
	return base + time.Duration(rand.Int64N(int64(15*time.Second)+1))
}

// permanentError marks a failure that a retry cannot fix: bad flags or
// configuration, or an API answer that says the request itself is wrong.
type permanentError struct{ err error }

func (e *permanentError) Error() string { return e.err.Error() }
func (e *permanentError) Unwrap() error { return e.err }

// permanent wraps err so the recovery loop does not retry it.
func permanent(err error) error {
	if err == nil {
		return nil
	}
	return &permanentError{err: err}
}

// isPermanentError reports whether err was marked permanent or carries an API
// business code that only new input or fresh credentials can clear.
func isPermanentError(err error) bool {
	var perm *permanentError
	if errors.As(err, &perm) || errors.Is(err, peer.ErrQUICUnavailable) {
		return true
	}
	var response *api.ResponseError
	return errors.As(err, &response) && response.Permanent()
}

// healthyAttemptAfter is how long an attempt must remain ready before a later
// drop resets the reconnect backoff counter. An attempt that hangs during
// startup or API calls without ever becoming ready must keep backing off.
var healthyAttemptAfter = time.Minute

// sleepRecovery is overridden in tests to observe backoff delays without
// sleeping in real time.
var sleepRecovery = waitRecovery

func recoverTunnelContext(ctx context.Context, onEvent func(status string, err error), run func(context.Context, func()) error) error {
	for attempt := 0; ; attempt++ {
		if onEvent != nil {
			if attempt == 0 {
				onEvent("starting", nil)
			} else {
				onEvent("reconnecting", nil)
			}
		}
		var readyAt atomic.Int64
		ready := func() {
			if readyAt.CompareAndSwap(0, time.Now().UnixNano()) {
				if onEvent != nil {
					onEvent("running", nil)
				}
			}
		}
		err := run(ctx, ready)
		if err == nil || ctx.Err() != nil {
			if onEvent != nil {
				onEvent("stopped", nil)
			}
			return nil
		}
		if isPermanentError(err) {
			if onEvent != nil {
				onEvent("error", err)
			}
			return err
		}
		if at := readyAt.Load(); at != 0 && time.Since(time.Unix(0, at)) >= healthyAttemptAfter {
			attempt = 0
		}
		delay := recoveryDelayForError(err, attempt)
		if onEvent != nil {
			onEvent("reconnecting", err)
		}
		logging.Warnf("[recovery] %v; reconnecting in %s", err, delay.Round(time.Millisecond))
		if !sleepRecovery(ctx, delay) {
			if onEvent != nil {
				onEvent("stopped", nil)
			}
			return nil
		}
	}
}

// relayProbeAfter is how long a relay session has to stay ready before the
// next reconnect probes a direct P2P connection again. It matches the
// one-minute threshold the recovery loop uses to call an attempt healthy.
var relayProbeAfter = time.Minute

// runWithRelayFallbackContext runs a controller with retries. When a P2P
// attempt times out in auto mode, the next attempts require a TURN relay.
// The fallback is not permanent: once a relay session has stayed ready for
// relayProbeAfter, the reconnect after it starts from the initial mode again,
// because the conditions that forced the relay may have changed since.
//
// run calls ready when its transport is ready; later calls are ignored.
func runWithRelayFallbackContext(ctx context.Context, initial peer.TransportMode, p2pTimeout time.Duration, onEvent func(status string, err error), run func(ctx context.Context, mode peer.TransportMode, ready func()) error) error {
	fallback := &relayFallback{initial: initial, mode: initial, p2pTimeout: p2pTimeout}
	return recoverTunnelContext(ctx, onEvent, func(ctx context.Context, ready func()) error {
		var readyAt atomic.Int64
		err := run(ctx, fallback.mode, func() {
			if readyAt.CompareAndSwap(0, time.Now().UnixNano()) {
				ready()
			}
		})
		// A clean exit, a shutdown or a permanent error ends recovery, so
		// there is no next attempt to choose a mode for.
		if err == nil || ctx.Err() != nil || isPermanentError(err) {
			return err
		}
		var readyFor time.Duration
		if at := readyAt.Load(); at != 0 {
			readyFor = time.Since(time.Unix(0, at))
		}
		fallback.next(err, readyFor)
		return err
	})
}

// relayFallback holds the transport mode of the next controller attempt.
type relayFallback struct {
	initial    peer.TransportMode
	mode       peer.TransportMode
	p2pTimeout time.Duration
}

// next picks the mode for the attempt after one that failed with err and
// whose transport stayed ready for readyFor (zero if it never was ready).
func (f *relayFallback) next(err error, readyFor time.Duration) {
	switch {
	case errors.Is(err, errP2PTimeout) && f.mode == peer.TransportAuto:
		logging.Warnf("[peer] P2P punch-through timed out after %s; falling back to relay transport", f.p2pTimeout)
		f.mode = peer.TransportRelay
	case f.mode != f.initial && readyFor >= relayProbeAfter:
		logging.Infof("[peer] relay session ended after %s; the next attempt probes a direct P2P connection again", readyFor.Round(time.Second))
		f.mode = f.initial
	}
}

// lostTransport tolerates a short disconnected interval but not a failed or
// closed peer. A remote replacement offer also requires a fresh room handshake.
func lostTransport(p *peer.Peer, since *time.Time, now time.Time) bool {
	select {
	case <-p.RestartRequested():
		return true
	default:
	}
	state := p.ConnectionState()
	switch state {
	case "failed", "closed":
		return true
	case "disconnected":
		if since.IsZero() {
			*since = now
		}
		return now.Sub(*since) >= disconnectGrace
	default:
		*since = time.Time{}
	}
	return false
}

func monitorSession(set *sessionSet, rt *sessionRuntime) {
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		var since time.Time
		for {
			select {
			case <-set.ctx.Done():
				return
			case <-rt.done:
				return
			case <-rt.sig.Done():
				rt.mu.Lock()
				closing := rt.closed
				rt.mu.Unlock()
				if closing {
					return
				}
				logging.Warnf("[recovery] %s signaling lost", rt.id)
				rt.close()
				set.remove(rt.id)
				return
			case now := <-ticker.C:
				if lostTransport(rt.peer, &since, now) {
					logging.Warnf("[recovery] %s transport lost", rt.id)
					set.remove(rt.id)
					rt.close()
					return
				}
			}
		}
	}()
}

// maintainSession repairs one slot without closing the other sessions or
// moving interrupted TCP streams to a replacement transport.
func (s *sessionSet) maintainSession(rt *sessionRuntime, start func(context.Context) (*sessionRuntime, error), onPermanent func(error)) {
	if !s.begin() {
		return
	}
	go func() {
		defer s.jobs.Done()
		err := reconcileLoop(s.ctx, func(ctx context.Context) error {
			if rt != nil {
				select {
				case <-rt.done:
				default:
					return nil
				}
			}
			replacement, err := start(ctx)
			if err != nil {
				return err
			}
			rt = replacement
			s.add(rt)
			return nil
		})
		if err != nil {
			onPermanent(err)
		}
	}()
}

func monitorPrimary(ctx context.Context, p *peer.Peer, failures chan<- error) {
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		var since time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				if lostTransport(p, &since, now) {
					select {
					case failures <- errTransportLost:
					case <-ctx.Done():
					}
					return
				}
			}
		}
	}()
}

// Once the listeners are live the first room is just one path. Its loss must
// not close the other peer connections or restart the published listeners.
// The outer retry loop reopens the original room only when no path remains.
func survivePrimaryLoss(ctx context.Context, pool *tunnel.SessionPool, closePrimary func(), cause error) error {
	pool.RemoveSession("primary")
	closePrimary()
	if remaining := pool.SessionCount(); remaining > 0 {
		logging.Warnf("[pool] primary lost (%v), continuing on %d remaining session(s)", cause, remaining)
	}
	for {
		live := pool.Sessions()
		if len(live) == 0 {
			return cause
		}
		select {
		case <-ctx.Done():
			return nil
		case <-live[0].Context.Done():
		}
	}
}

// reconcileLoop serializes repairs and backs off failed attempts. A healthy
// pool is checked every five seconds; shutdown interrupts both kinds of wait.
func reconcileLoop(ctx context.Context, step func(context.Context) error) error {
	for attempt := 0; ; {
		if ctx.Err() != nil {
			return nil
		}
		err := step(ctx)
		if isPermanentError(err) {
			return err
		}
		delay := 5 * time.Second
		if err != nil {
			delay = recoveryDelayForError(err, attempt)
			attempt++
			logging.Warnf("[recovery] %v; retry in %s", err, delay.Round(time.Millisecond))
		} else {
			attempt = 0
		}
		if !waitRecovery(ctx, delay) {
			return nil
		}
	}
}
