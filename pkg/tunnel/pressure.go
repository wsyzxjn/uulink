package tunnel

import (
	"context"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"
)

const (
	samplePeriod   = 250 * time.Millisecond
	queueThreshold = 12 * time.Millisecond
	// Keep the same rate thresholds and short-write allowance as the
	// sampling interval changes.
	burstWindow = 500 * time.Millisecond
	bulkBytes   = 64 << 10
	busyBytes   = uint64(bulkBytes * samplePeriod / burstWindow)
	quietBytes  = uint64(1024 * samplePeriod / burstWindow)
	idleSamples = int(time.Second / samplePeriod)
	roamSamples = int(1500 * time.Millisecond / samplePeriod)
	probeAfter  = int(time.Second / samplePeriod)
	drainFactor = 0.90
)

type pathUsage struct {
	sent, received         uint64
	bondSent, bondReceived uint64
	queue                  time.Duration
	busy                   bool
	rateBps                uint64
	idleTicks              int
	quiet                  int64
}

// A quiet socket occupies no transmission capacity. Count new reservations
// immediately, then let idle associations age out of the scheduling cost.
// Never reward a path simply because it is already delivering many bytes.
func (u pathUsage) load(active int64) int64 {
	load := max(0, active-u.quiet)
	if u.busy && active > 0 {
		load = max(1, load) + 1
	}
	return load + min(4, int64(u.queue/queueThreshold))
}

type pathSampler interface {
	PathUsage() (sent, received, bondSent, bondReceived uint64, queue time.Duration)
}

func (p *SessionPool) observe(ctx context.Context) {
	ticker := time.NewTicker(samplePeriod)
	defer ticker.Stop()
	last := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			p.sample(now.Sub(last))
			last = now
		}
	}
}

func (p *SessionPool) sample(elapsed time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var sent uint64
	var sending, queued int
	for _, s := range p.sessions {
		source, ok := s.peer.(pathSampler)
		if !ok {
			continue
		}
		tx, rx, bondTx, bondRx, q := source.PathUsage()
		u := &s.usage
		up, down := tx-min(tx, u.sent), rx-min(rx, u.received)
		bondUp, bondDown := bondTx-min(bondTx, u.bondSent), bondRx-min(bondRx, u.bondReceived)
		u.sent, u.received, u.queue = tx, rx, q
		u.bondSent, u.bondReceived = bondTx, bondRx
		u.busy = max(up+bondUp, down+bondDown) >= busyBytes
		traffic := up + down + bondUp + bondDown
		u.rateBps = (u.rateBps + uint64(float64(traffic)/elapsed.Seconds())) / 2
		if up+down < quietBytes {
			u.idleTicks++
			if u.idleTicks >= idleSamples {
				// There is no fresh delivery sample. An idle QUIC connection
				// can retain its last RTT indefinitely, even after draining.
				u.quiet = s.active.Load()
				u.queue = 0
				if traffic < quietBytes {
					u.rateBps = 0
				}
			}
		} else {
			u.idleTicks = 0
		}
		// Include bonded sends in the available rate. Only ordinary sends
		// produce independent per-path queue observations.
		sent += bondUp
		if up >= busyBytes && up > down {
			sending++
			sent += up
			if q >= queueThreshold {
				queued++
			}
		}
	}
	p.budget.update(sending, queued, float64(sent)/elapsed.Seconds())
	p.updatePathHealth()
}

// Require repeated bad samples and a healthy alternative. Cancelling this
// generation only affects outgoing, unpinned roaming UDP associations.
func (p *SessionPool) updatePathHealth() {
	health := p.evaluateLocked()
	haveAlternate := false
	for i, h := range health {
		if !h.Degraded && canRoam(p.sessions[i]) {
			haveAlternate = true
			break
		}
	}
	for i, h := range health {
		s := p.sessions[i]
		if reporter, ok := s.peer.(interface{ SetBondDegraded(bool) }); ok {
			reporter.SetBondDegraded(h.Degraded)
		}
		if !haveAlternate || !h.Degraded || h.ActiveStreams == 0 || s.moveUDP == nil {
			s.badSamples = 0
			continue
		}
		s.badSamples++
		if s.badSamples >= roamSamples {
			s.moveUDP()
			s.udpCtx, s.moveUDP = context.WithCancel(s.ctx)
			s.badSamples = 0
		}
	}
}

// sendBudget coordinates bulk writers above their individual congestion
// controllers. One congested relay alone must never throttle the other paths.
type sendBudget struct {
	limiter     atomic.Pointer[rate.Limiter]
	pressure    int
	unused      int
	clearTicks  int
	observed    float64
	congestedAt rate.Limit
}

func (b *sendBudget) update(sending, queued int, delivered float64) {
	if sending < 2 {
		b.pressure = 0
		b.unused = 0
		b.clearTicks = 0
		b.observed = 0
		b.congestedAt = 0
		b.limiter.Store(nil)
		return
	}
	// The first interval often covers connection setup. Do not average
	// that partial interval into a long-lived sending cap.
	b.observed = max(delivered, (b.observed+delivered)/2)
	lim := b.limiter.Load()
	if queued >= 2 && queued*2 > sending {
		// A new queue immediately following a capacity probe is evidence
		// that this step went too far. Undo it before a full second elapses.
		probing := lim != nil && b.clearTicks >= probeAfter
		b.clearTicks = 0
		b.unused = 0
		b.pressure++
		if b.pressure < 2 && !probing {
			return
		}
		b.pressure = 0
		// Remember where the queue formed. Keep one cut of history while
		// draining, so a sustained drop also lowers the probe threshold.
		ceiling := rate.Limit(b.observed)
		if lim != nil {
			ceiling = min(ceiling, lim.Limit())
		}
		if lim == nil || probing {
			b.congestedAt = ceiling
		} else {
			b.congestedAt = min(b.congestedAt, ceiling/drainFactor)
		}
		limit := max(256<<10, ceiling*drainFactor)
		if lim == nil {
			b.limiter.Store(rate.NewLimiter(limit, 8<<10))
		} else {
			lim.SetLimit(limit)
		}
		return
	}
	b.pressure = 0
	if lim == nil {
		return
	}
	b.clearTicks++
	current := lim.Limit()
	// Do not remove pacing on a single low delivery sample. A burst
	// behind that gap can immediately rebuild the shared queue.
	if float64(current) > 1.2*b.observed {
		b.unused++
		if b.unused >= 3 {
			b.limiter.Store(nil)
		}
		return
	}
	b.unused = 0
	if b.clearTicks < probeAfter {
		return
	}
	// Probe gently near the old bottleneck. Accelerate only once
	// the senders have passed it without shared queue pressure.
	gain := rate.Limit(1.015)
	if current > b.congestedAt*1.05 && delivered >= 0.9*float64(current) {
		gain = 1.10 // a single 10% cut can undo the whole step
	}
	lim.SetLimit(current * gain)
}

func (p *SessionPool) SendLimit() uint64 {
	if lim := p.budget.limiter.Load(); lim != nil {
		return uint64(lim.Limit())
	}
	return 0
}
