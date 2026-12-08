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
	id     string
	slot   int
	peer   TCPPeer
	ctx    context.Context
	cancel context.CancelFunc
	active atomic.Int64
}

type SessionInfo struct {
	ID            string
	Slot          int
	ActiveStreams int64
	Peer          TCPPeer
}

func (p *SessionPool) Sessions() []SessionInfo {
	p.mu.Lock()
	defer p.mu.Unlock()
	result := make([]SessionInfo, 0, len(p.sessions))
	for _, entry := range p.sessions {
		result = append(result, SessionInfo{ID: entry.id, Slot: entry.slot, ActiveStreams: entry.active.Load(), Peer: entry.peer})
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
	p.mu.Lock()
	defer p.mu.Unlock()
	if slot != 0 {
		for _, s := range p.sessions {
			if s.slot == slot {
				s.active.Add(1)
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
		h := health[i]
		if best == nil || (bestDegraded && !h.Degraded) ||
			(h.Degraded == bestDegraded && (h.ActiveStreams < bestLoad || h.ActiveStreams == bestLoad && h.Delay > 0 && bestDelay > 0 && h.Delay < bestDelay)) {
			best = s
			bestDelay, bestDegraded, bestLoad = h.Delay, h.Degraded, h.ActiveStreams
		}
	}
	if best != nil {
		best.active.Add(1)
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
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, s := range p.sessions {
		if s.id == id {
			p.sessions = slices.Delete(p.sessions, i, i+1)
			s.cancel()
			return
		}
	}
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
