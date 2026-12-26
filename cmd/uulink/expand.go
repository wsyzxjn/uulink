package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/wsyzxjn/uulink/pkg/api"
	"github.com/wsyzxjn/uulink/pkg/auth"
	"github.com/wsyzxjn/uulink/pkg/logging"
	"github.com/wsyzxjn/uulink/pkg/peer"
	"github.com/wsyzxjn/uulink/pkg/tunnel"
)

// Relayed sessions are rate limited per TURN allocation, so a pooled tunnel
// only gains bandwidth when each session owns a separate allocation. The
// controller therefore negotiates the extra rooms in band once it sees that the
// primary session landed on a relay, which keeps the published share stable and
// spares the operator from copying a list of share codes between hosts.
//
// Peers exchange expansion messages on their control data channel.

const (
	expandProtocolVersion = 1

	expandTypeRequest = "expand_request"
	expandTypeOffer   = "expand_offer"
	expandTypeError   = "expand_error"

	// expandOfferTimeout bounds the wait for the peer's reply. Minting a guest
	// room involves several API round trips per session.
	expandOfferTimeout = 90 * time.Second

	// maxExpandSessions caps what a peer may ask us to create, so a buggy or
	// hostile controller cannot make us mint rooms without bound. The default
	// target remains four; this upper bound allows explicit high-session tests.
	maxExpandSessions = maxRelaySessions - 1

	// expandChannelTimeout bounds the wait for the control channel to open.
	expandChannelTimeout = 30 * time.Second
)

// expandMessage is the wire format of the in-band pool expansion exchange.
type expandMessage struct {
	RequestID string        `json:"request_id,omitempty"`
	UULink    int           `json:"uulink"`
	Type      string        `json:"type"`
	Sessions  int           `json:"sessions,omitempty"`
	Minimum   int           `json:"minimum,omitempty"`
	Shares    []expandShare `json:"shares,omitempty"`
	Message   string        `json:"message,omitempty"`
}

// expandShare is one additional room the controller may join.
type expandShare struct {
	ID   string `json:"id"`
	Code string `json:"code"`
}

func parseExpandMessage(data []byte) (*expandMessage, bool) {
	if len(data) == 0 || data[0] != '{' {
		return nil, false
	}
	var msg expandMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		return nil, false
	}
	if msg.UULink != expandProtocolVersion || msg.Type == "" {
		return nil, false
	}
	return &msg, true
}

// controlSender is the half of *peer.Peer the expansion exchange needs, so the
// protocol can be exercised without a live WebRTC connection.
type controlSender interface {
	SendControl(data []byte) error
}

func sendExpandMessage(p controlSender, msg *expandMessage) error {
	msg.UULink = expandProtocolVersion
	payload, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("encode %s: %w", msg.Type, err)
	}
	if err := p.SendControl(payload); err != nil {
		return fmt.Errorf("send %s: %w", msg.Type, err)
	}
	return nil
}

// expandNegotiator collects the peer's reply to one expansion request.
type expandNegotiator struct {
	mu          sync.Mutex
	requestMu   sync.Mutex
	next        uint64
	active      string
	result      chan *expandMessage
	minimum     int
	limit       int
	nextControl int
}

func newExpandNegotiator() *expandNegotiator {
	return &expandNegotiator{}
}

// handle feeds a control channel message to the negotiator and reports
// whether it belonged to the expansion exchange.
func (n *expandNegotiator) handle(data []byte) bool {
	msg, ok := parseExpandMessage(data)
	if !ok {
		return false
	}
	switch msg.Type {
	case expandTypeOffer, expandTypeError:
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.active == "" || msg.RequestID != n.active {
			return true
		}
		select {
		case n.result <- msg:
		default:
			logging.Debugf("[expand] dropping duplicate %s", msg.Type)
		}
		return true
	}
	return false
}

// request asks the peer for extra sessions and returns the offered rooms.
func (n *expandNegotiator) request(p controlSender, extra int) ([]expandShare, error) {
	return n.requestContext(context.Background(), p, extra)
}

func (n *expandNegotiator) requestContext(ctx context.Context, p controlSender, extra int) ([]expandShare, error) {
	n.requestMu.Lock()
	defer n.requestMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	n.mu.Lock()
	n.next++
	n.active = fmt.Sprint(n.next)
	id := n.active
	result := make(chan *expandMessage, 1)
	n.result = result
	n.mu.Unlock()
	defer func() {
		n.mu.Lock()
		n.active = ""
		n.result = nil
		n.mu.Unlock()
	}()

	if err := sendExpandMessage(p, &expandMessage{Type: expandTypeRequest, Sessions: extra, RequestID: id}); err != nil {
		return nil, err
	}
	select {
	case msg := <-result:
		if msg.Sessions > 0 {
			n.limit = msg.Sessions
		}
		if msg.Type == expandTypeError {
			return nil, fmt.Errorf("peer declined to expand the pool: %s", msg.Message)
		}
		if len(msg.Shares) == 0 {
			return nil, fmt.Errorf("peer offered no additional rooms")
		}
		if len(msg.Shares) > extra || len(msg.Shares) > maxExpandSessions {
			return nil, fmt.Errorf("peer offered too many additional rooms")
		}
		seen := make(map[string]bool, len(msg.Shares))
		for _, share := range msg.Shares {
			if share.ID == "" || share.Code == "" || seen[share.ID] {
				return nil, fmt.Errorf("peer offered an empty or duplicate room")
			}
			seen[share.ID] = true
		}
		n.minimum = msg.Minimum
		return msg.Shares, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(expandOfferTimeout):
		return nil, fmt.Errorf("peer did not answer the expansion request within %s", expandOfferTimeout)
	}
}

// expandMinter returns waiting or newly created rooms the controller may join.
type expandMinter func(extra int) ([]expandShare, error)

// Requests are replayable. The minter reconciles a bounded set of room slots,
// so repeated requests repair failed rooms instead of leaking guest identities.
func serveExpandRequests(p controlSender, maxExtra, minimum int, mint expandMinter) func([]byte) {
	var previous *expandMessage
	return func(data []byte) {
		msg, ok := parseExpandMessage(data)
		if !ok || msg.Type != expandTypeRequest {
			return
		}
		if previous != nil && previous.RequestID == msg.RequestID {
			_ = sendExpandMessage(p, previous)
			return
		}
		extra := min(msg.Sessions, maxExtra, maxExpandSessions)
		reply := &expandMessage{RequestID: msg.RequestID, Type: expandTypeOffer, Minimum: minimum, Sessions: maxExtra + 1}
		if extra <= 0 {
			reply.Type = expandTypeError
			reply.Message = "this endpoint is configured for a single session"
		} else {
			logging.Infof("[expand] controller requested %d additional session(s)", extra)
			shares, err := mint(extra)
			if err != nil {
				reply.Type = expandTypeError
				reply.Message = err.Error()
			} else {
				reply.Shares = shares
			}
		}
		previous = reply
		if err := sendExpandMessage(p, reply); err != nil {
			logging.Warnf("[expand] offer failed: %v", err)
		}
	}
}

// Every slot keeps its own guest identity across repair attempts. Healthy rooms
// and their TCP connections remain untouched when another slot is repaired.
func newExpansionMinter(cfg *auth.Config, tun *tunnel.Tunnel, pool *tunnel.SessionPool, set *sessionSet, maxExtra int, primary guestShareOptions, policy tunnel.SecurityPolicy) expandMinter {
	type slot struct {
		config auth.Config
		rt     *sessionRuntime
		share  expandShare
	}
	// The last slot can replace the original room only after it has left
	// the pool. Waiting rooms count against the same bound as live rooms.
	slots := make([]slot, maxExtra+1)
	for i := range slots {
		slots[i].config = *cfg
		slots[i].config.UnboundClientID = ""
		slots[i].config.UnboundDeviceID = ""
		slots[i].config.UnboundPlatform = 0
		slots[i].config.CustomCode = ""
		slots[i].config.ShareID = ""
	}
	// Same-account primary rooms have no share mode. Their extra rooms
	// still need a valid guest code for the controller to join.
	options := guestShareOptions{AuthMode: primary.AuthMode, CustomCode: primary.CustomCode}
	if options.AuthMode == "" {
		options.AuthMode = api.ShareAuthTemporary
	}
	var mu sync.Mutex
	return func(extra int) ([]expandShare, error) {
		if !set.begin() {
			return nil, context.Canceled
		}
		defer set.jobs.Done()
		mu.Lock()
		defer mu.Unlock()
		if err := set.ctx.Err(); err != nil {
			return nil, err
		}
		available := slots
		for _, s := range pool.Sessions() {
			if s.ID == "primary" {
				available = slots[:maxExtra]
				break
			}
		}
		extra = min(extra, len(available))
		shares := make([]expandShare, 0, extra)
		free := make([]int, 0, len(slots))
		for i, slot := range available {
			if slot.rt == nil {
				free = append(free, i)
				continue
			}
			select {
			case <-slot.rt.done:
				free = append(free, i)
				continue
			default:
			}
			select {
			case <-slot.rt.peer.ControlReady():
				// A connected room is already carrying this controller's traffic.
			default:
				shares = append(shares, slot.share)
				if len(shares) == extra {
					return shares, nil
				}
			}
		}
		indices := free[:min(len(free), extra-len(shares))]
		if len(shares) == 0 && len(indices) == 0 {
			return nil, fmt.Errorf("no additional room slot available")
		}
		var wg sync.WaitGroup
		for _, i := range indices {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				slot := &slots[i]
				slot.rt = nil
				copyConfig := slot.config
				rt, share, err := startPooledGuestServer(set.ctx, api.NewClient(&copyConfig), &copyConfig, tun, pool, set, nextSessionID(fmt.Sprintf("expand-%d", i+1)), fmt.Sprintf("uulink-expand-%d", i+1), options, nil, policy)
				slot.config = copyConfig
				if err != nil {
					logging.Warnf("[expand] room %d repair failed: %v", i+1, err)
					return
				}
				set.add(rt)
				slot.rt = rt
				slot.share = expandShare{ID: share.ConnectID, Code: share.ConnectCode}
			}(i)
		}
		wg.Wait()
		if err := set.ctx.Err(); err != nil {
			return nil, err
		}
		for _, i := range indices {
			if slots[i].rt != nil {
				select {
				case <-slots[i].rt.done:
				default:
					shares = append(shares, slots[i].share)
				}
			}
		}
		if len(shares) == 0 {
			return nil, fmt.Errorf("no additional room could be created")
		}
		return shares, nil
	}
}

const (
	defaultSlotWarmup        = 30 * time.Second
	defaultSlotEvictCooldown = 2 * time.Minute
	defaultSlotIdleTicks     = 6  // 30s at 5s reconcile cadence
	defaultSlotBusyTicks     = 12 // 60s at 5s reconcile cadence
)

// poolHealthTracker identifies persistently degraded expansion slots while
// protecting freshly joined sessions, active streams, and pools where every
// path is simultaneously impaired.
type poolHealthTracker struct {
	warmup        time.Duration
	cooldown      time.Duration
	idleTicks     int
	busyTicks     int
	joinedAt      map[string]time.Time
	degradedTicks map[string]int
	lastEvictAt   time.Time
}

func newPoolHealthTracker() *poolHealthTracker {
	return &poolHealthTracker{
		warmup:        defaultSlotWarmup,
		cooldown:      defaultSlotEvictCooldown,
		idleTicks:     defaultSlotIdleTicks,
		busyTicks:     defaultSlotBusyTicks,
		joinedAt:      make(map[string]time.Time),
		degradedTicks: make(map[string]int),
	}
}

func (t *poolHealthTracker) evaluate(now time.Time, sessions []tunnel.SessionHealth, evictable map[string]bool) *tunnel.SessionHealth {
	present := make(map[string]bool, len(sessions))
	healthyCount := 0
	for _, s := range sessions {
		present[s.ID] = true
		if _, ok := t.joinedAt[s.ID]; !ok {
			t.joinedAt[s.ID] = now
		}
		if s.Degraded {
			t.degradedTicks[s.ID]++
		} else {
			t.degradedTicks[s.ID] = 0
			healthyCount++
		}
	}
	for id := range t.joinedAt {
		if !present[id] {
			delete(t.joinedAt, id)
			delete(t.degradedTicks, id)
		}
	}
	if healthyCount == 0 {
		return nil
	}
	if !t.lastEvictAt.IsZero() && now.Sub(t.lastEvictAt) < t.cooldown {
		return nil
	}
	var victim *tunnel.SessionHealth
	victimTicks := 0
	for i := range sessions {
		s := &sessions[i]
		if !s.Degraded || !evictable[s.ID] {
			continue
		}
		if now.Sub(t.joinedAt[s.ID]) < t.warmup {
			continue
		}
		ticks := t.degradedTicks[s.ID]
		threshold := t.idleTicks
		if s.ActiveStreams > 0 {
			threshold = t.busyTicks
		}
		if ticks < threshold {
			continue
		}
		if victim == nil || ticks > victimTicks || (ticks == victimTicks && s.Delay > victim.Delay) {
			victim = s
			victimTicks = ticks
		}
	}
	if victim != nil {
		t.lastEvictAt = now
		delete(t.joinedAt, victim.ID)
		delete(t.degradedTicks, victim.ID)
		copyVictim := *victim
		return &copyVictim
	}
	return nil
}

// Bind the request to the chosen path so losing it unblocks the repair loop.
func (n *expandNegotiator) requestFromPool(ctx context.Context, pool *tunnel.SessionPool, missing int) ([]expandShare, error) {
	live := pool.Sessions()
	if len(live) == 0 {
		return nil, errTransportLost
	}
	// A broken control channel can coexist with working TCP streams. Rotate
	// away from the failed channel without discarding the underlying path.
	path := live[n.nextControl%len(live)]
	p, ok := path.Peer.(interface {
		controlSender
		ControlReady() <-chan struct{}
	})
	if !ok {
		return nil, fmt.Errorf("session %s has no control channel", path.ID)
	}
	n.nextControl = (n.nextControl + 1) % len(live)
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(path.Context, cancel)
	defer stop()
	select {
	case <-reqCtx.Done():
		return nil, reqCtx.Err()
	case <-p.ControlReady():
	case <-time.After(expandChannelTimeout):
		return nil, fmt.Errorf("control channel readiness timeout")
	}
	shares, err := n.requestContext(reqCtx, p, missing)
	return shares, err
}

// maintainControllerPool is the sole repair coordinator. It retries partial
// expansion with capped backoff and never rejoins an already healthy room.
func maintainControllerPool(client *api.Client, cfg *auth.Config, n *expandNegotiator, tun *tunnel.Tunnel, pool *tunnel.SessionPool, set *sessionSet, sessions sessionPolicy, mode peer.TransportMode, p2pTimeout time.Duration, policy tunnel.SecurityPolicy) error {
	if !set.begin() {
		return nil
	}
	defer set.jobs.Done()
	if cfg.JWT == "" {
		return nil
	}
	known := make(map[string]*sessionRuntime)
	healthTracker := newPoolHealthTracker()
	demand := poolDemand{policy: sessions}
	return reconcileLoop(set.ctx, func(ctx context.Context) error {
		for id, rt := range known {
			select {
			case <-rt.done:
				delete(known, id)
			default:
			}
		}
		live := pool.Sessions()
		before := len(live)
		if n.limit > 0 {
			demand.policy.target = min(sessions.target, n.limit)
		}
		minimum := max(tun.MinSessions(), n.minimum)
		if tun.Stats().BondedStreams > 0 {
			minimum = max(2, minimum)
		}
		target, retire := demand.evaluate(time.Now(), live, minimum)
		if retire != "" {
			if pool.RemoveIdleSession(retire) {
				logging.Infof("[pool] retiring idle session %s (target=%d cap=%d)", retire, target, sessions.target)
				set.remove(retire)
			}
			return nil
		}
		if before >= target {
			evictable := make(map[string]bool, len(known))
			bySessionID := make(map[string]string, len(known))
			for shareID, rt := range known {
				evictable[rt.id] = true
				bySessionID[rt.id] = shareID
			}
			if victim := healthTracker.evaluate(time.Now(), pool.SessionHealth(), evictable); victim != nil {
				if shareID, ok := bySessionID[victim.ID]; ok {
					logging.Warnf("[pool] evicting degraded session %s (slot=%d delay=%s active=%d stalled=%t outlier=%t); requesting replacement",
						victim.ID, victim.Slot, victim.Delay.Round(time.Millisecond), victim.ActiveStreams, victim.Stalled, victim.Outlier)
					delete(known, shareID)
					set.remove(victim.ID)
				}
			}
			return nil
		}
		// The peer mints and this side joins every missing room in parallel.
		shares, err := n.requestFromPool(ctx, pool, target-before)
		if err != nil {
			return err
		}
		type joined struct {
			share expandShare
			rt    *sessionRuntime
		}
		results := make([]joined, len(shares))
		var wg sync.WaitGroup
		for i, share := range shares {
			if known[share.ID] != nil {
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				if ctx.Err() != nil {
					return
				}
				rt, err := startPooledController(ctx, client, cfg, tun, pool, set, nextSessionID("expand"), shareEntry(share), false, mode, p2pTimeout, nil, policy)
				if errors.Is(err, errP2PTimeout) && mode == peer.TransportAuto {
					logging.Infof("[expand] P2P timed out, retrying session with relay transport")
					rt, err = startPooledController(ctx, client, cfg, tun, pool, set, nextSessionID("expand"), shareEntry(share), false, peer.TransportRelay, p2pTimeout, nil, policy)
				}
				if err != nil {
					logging.Warnf("[recovery] join extra room failed: %v", err)
					return
				}
				set.add(rt)
				results[i] = joined{share, rt}
			}()
		}
		wg.Wait()
		for _, r := range results {
			if r.rt != nil {
				known[r.share.ID] = r.rt
			}
		}
		count := pool.SessionCount()
		logging.Infof("[expand] pool ready: %d/%d session(s)", count, target)
		if count < target {
			if count > before {
				return nil
			}
			return fmt.Errorf("pool below target: %d/%d", count, target)
		}
		return nil
	})
}
