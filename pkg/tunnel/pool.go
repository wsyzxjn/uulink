package tunnel

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/pion/datachannel"
	"github.com/wsyzxjn/uulink/pkg/logging"
)

type TCPPeer interface {
	OpenTCP(context.Context) (datachannel.ReadWriteCloserDeadliner, error)
	OnTCP(func(datachannel.ReadWriteCloserDeadliner))
}

type session struct {
	id     string
	peer   TCPPeer
	ctx    context.Context
	cancel context.CancelFunc
	active atomic.Int64
}

type SessionInfo struct {
	ID            string
	ActiveStreams int64
	Peer          TCPPeer
}

func (p *SessionPool) Sessions() []SessionInfo {
	p.mu.Lock()
	defer p.mu.Unlock()
	result := make([]SessionInfo, 0, len(p.sessions))
	for _, entry := range p.sessions {
		result = append(result, SessionInfo{ID: entry.id, ActiveStreams: entry.active.Load(), Peer: entry.peer})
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

func (p *SessionPool) acquire() *session {
	p.mu.Lock()
	defer p.mu.Unlock()
	var best *session
	for _, s := range p.sessions {
		if best == nil || s.active.Load() < best.active.Load() {
			best = s
		}
	}
	if best != nil {
		best.active.Add(1)
	}
	return best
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
