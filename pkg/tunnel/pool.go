package tunnel

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/datachannel"
	"github.com/wsyzxjn/uulink/pkg/logging"
)

type TCPPeer interface {
	OpenTCP(context.Context) (datachannel.ReadWriteCloserDeadliner, error)
	OnTCP(func(datachannel.ReadWriteCloserDeadliner))
}

type datagramPeer interface {
	OpenUDP(context.Context, string) (datachannel.ReadWriteCloserDeadliner, error)
	OnUDP(func(string, datachannel.ReadWriteCloserDeadliner))
}

type session struct {
	id         string
	slot       int
	peer       TCPPeer
	ctx        context.Context
	cancel     context.CancelFunc
	active     atomic.Int64
	udpCtx     context.Context
	moveUDP    context.CancelFunc
	badSamples int
	usage      pathUsage // guarded by the pool mutex
}

type SessionInfo struct {
	ID            string
	Slot          int
	ActiveStreams int64
	Peer          TCPPeer
	Context       context.Context
	QueueDelay    time.Duration
	Busy          bool
	RateBps       uint64
}

func (p *SessionPool) Sessions() []SessionInfo {
	p.mu.Lock()
	defer p.mu.Unlock()
	result := make([]SessionInfo, 0, len(p.sessions))
	for _, entry := range p.sessions {
		result = append(result, SessionInfo{
			ID: entry.id, Slot: entry.slot, ActiveStreams: entry.active.Load(),
			Peer: entry.peer, Context: entry.ctx, QueueDelay: entry.usage.queue, Busy: entry.usage.busy, RateBps: entry.usage.rateBps,
		})
	}
	return result
}

// SessionPool selects a peer once per accepted TCP connection.
type SessionPool struct {
	mu       sync.Mutex
	sessions []*session
	target   int
	expand   func(int) error
	mode     string
	budget   sendBudget
}

func NewSessionPool(target int, expand func(int) error) *SessionPool {
	return &SessionPool{target: target, expand: expand}
}

type SessionHealth struct {
	ID            string
	Slot          int
	ActiveStreams int64
	Delay         time.Duration
	Stalled       bool
	Outlier       bool
	Degraded      bool
	QueueDelay    time.Duration
	Busy          bool
}

const (
	poolOutlierMinSessions = 3
	poolOutlierMinRatio    = 2
	poolOutlierMinExcess   = 100 * time.Millisecond
)

// evaluateLocked measures each session's current health and flags relative
// latency outliers when at least three sessions are present.
func (p *SessionPool) evaluateLocked() []SessionHealth {
	health := make([]SessionHealth, len(p.sessions))
	var delays []time.Duration
	measure := len(p.sessions) > 1
	for i, s := range p.sessions {
		var delay time.Duration
		var stalled bool
		if measure {
			if quality, ok := s.peer.(interface{ PathQuality() (time.Duration, bool) }); ok {
				delay, stalled = quality.PathQuality()
			}
		}
		health[i] = SessionHealth{
			ID:            s.id,
			Slot:          s.slot,
			ActiveStreams: s.active.Load(),
			Delay:         delay,
			Stalled:       stalled,
			Degraded:      stalled,
			QueueDelay:    s.usage.queue,
			Busy:          s.usage.busy,
		}
		if !stalled && delay > 0 {
			delays = append(delays, delay)
		}
	}
	if len(p.sessions) >= poolOutlierMinSessions && len(delays) >= poolOutlierMinSessions {
		slices.Sort(delays)
		median := delays[len(delays)/2]
		if median > 0 {
			for i := range health {
				if health[i].Delay >= median*poolOutlierMinRatio && health[i].Delay-median >= poolOutlierMinExcess {
					health[i].Outlier = true
					health[i].Degraded = true
				}
			}
		}
	}
	return health
}

func (p *SessionPool) SessionHealth() []SessionHealth {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.evaluateLocked()
}

func (p *SessionPool) acquireSlot(slot int) *session {
	return p.acquire(slot, nil, false)
}

func (s *session) reserve() {
	previous := s.active.Add(1) - 1
	s.usage.quiet = min(previous, s.usage.quiet)
	s.usage.idleTicks = 0
}

func (p *SessionPool) acquire(slot int, skip *session, roaming bool) *session {
	p.mu.Lock()
	defer p.mu.Unlock()
	if slot != 0 {
		for _, s := range p.sessions {
			if s.slot == slot && s != skip {
				s.reserve()
				return s
			}
		}
		return nil
	}
	health := p.evaluateLocked()
	var best *session
	var bestDelay time.Duration
	var bestDegraded bool
	var bestLoad int64
	for i, s := range p.sessions {
		if s == skip || roaming && !canRoam(s) {
			continue
		}
		h := health[i]
		load := s.usage.load(h.ActiveStreams)
		if best == nil || (bestDegraded && !h.Degraded) ||
			(h.Degraded == bestDegraded && (load < bestLoad || load == bestLoad && h.Delay > 0 && bestDelay > 0 && h.Delay < bestDelay)) {
			best = s
			bestDelay, bestDegraded, bestLoad = h.Delay, h.Degraded, load
		}
	}
	if best != nil {
		best.reserve()
	}
	return best
}

func (p *SessionPool) add(s *session) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for slot := 1; ; slot++ {
		if !slices.ContainsFunc(p.sessions, func(existing *session) bool { return existing.slot == slot }) {
			s.slot = slot
			break
		}
	}
	p.sessions = append(p.sessions, s)
}

func (p *SessionPool) RemoveSession(id string) {
	p.remove(id, false)
}

// RemoveIdleSession checks activity and withdraws the path in the same
// critical section used for assigning new local flows.
func (p *SessionPool) RemoveIdleSession(id string) bool {
	return p.remove(id, true)
}

func (p *SessionPool) remove(id string, idleOnly bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, s := range p.sessions {
		if s.id == id {
			if idleOnly && s.active.Load() != 0 {
				return false
			}
			p.sessions = slices.Delete(p.sessions, i, i+1)
			s.cancel()
			return true
		}
	}
	return false
}

func (p *SessionPool) SessionCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.sessions)
}

func (p *SessionPool) CurrentMode() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.mode
}

func (p *SessionPool) OnModeDetected(mode string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.mode = mode
	if mode == "relay" && p.target > 1 && p.expand != nil {
		expand := p.expand
		p.expand = nil
		go func() {
			if err := expand(p.target); err != nil {
				logging.Errorf("[pool] expansion: %v", err)
			}
		}()
	}
}
