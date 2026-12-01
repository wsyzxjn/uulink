package peer

import (
	"context"
	"errors"
	"net"

	"github.com/pion/datachannel"
	"github.com/pion/webrtc/v4"
)

func (p *Peer) acceptDataChannel(dc *webrtc.DataChannel) {
	switch dc.Label() {
	case "control":
		p.attachControl(dc)
	case "tcp":
		dc.OnOpen(func() {
			ch, err := dc.DetachWithDeadline()
			if err != nil {
				return
			}
			defer ch.Close()
			select {
			case <-p.tcpHandlerReady:
				p.tcpHandler(ch)
			case <-p.statsDone:
			}
		})
	default:
		_ = dc.Close()
	}
}

func (p *Peer) attachControl(dc *webrtc.DataChannel) {
	dc.OnOpen(func() {
		ch, err := dc.DetachWithDeadline()
		if err != nil {
			return
		}
		defer ch.Close()
		p.mu.Lock()
		if p.control != nil {
			p.mu.Unlock()
			return
		}
		p.control = ch
		close(p.controlReady)
		p.mu.Unlock()

		select {
		case <-p.controlHandlerReady:
		case <-p.statsDone:
			return
		}
		buf := make([]byte, 64<<10)
		for {
			n, err := ch.Read(buf)
			if err != nil {
				return
			}
			p.controlHandler(buf[:n])
		}
	})
}

func (p *Peer) ControlReady() <-chan struct{} { return p.controlReady }

func (p *Peer) OnControlOpen(fn func()) {
	go func() {
		select {
		case <-p.controlReady:
			fn()
		case <-p.statsDone:
		}
	}()
}

// OnControlMessage and OnTCP install the session's consumers once. Reads wait
// for registration, including when the remote end opens its channels first.
func (p *Peer) OnControlMessage(fn func([]byte)) {
	p.controlHandler = fn
	close(p.controlHandlerReady)
}

func (p *Peer) OnTCP(fn func(datachannel.ReadWriteCloserDeadliner)) {
	p.tcpHandler = fn
	close(p.tcpHandlerReady)
}

func (p *Peer) SendControl(data []byte) error {
	select {
	case <-p.controlReady:
		_, err := p.control.Write(data)
		return err
	default:
		return errors.New("control channel not open")
	}
}

// OpenTCP opens one reliable, ordered SCTP stream pair on the existing peer.
func (p *Peer) OpenTCP(ctx context.Context) (datachannel.ReadWriteCloserDeadliner, error) {
	p.mu.Lock()
	pc := p.pc
	p.mu.Unlock()
	if pc == nil {
		return nil, net.ErrClosed
	}
	dc, err := pc.CreateDataChannel("tcp", nil)
	if err != nil {
		return nil, err
	}
	type result struct {
		channel datachannel.ReadWriteCloserDeadliner
		err     error
	}
	opened := make(chan result)
	done := make(chan struct{})
	defer close(done)
	dc.OnOpen(func() {
		ch, err := dc.DetachWithDeadline()
		select {
		case opened <- result{ch, err}:
		case <-done:
			if ch != nil {
				_ = ch.Close()
			}
		}
	})
	select {
	case r := <-opened:
		return r.channel, r.err
	case <-ctx.Done():
		err = ctx.Err()
	case <-p.statsDone:
		err = net.ErrClosed
	}
	_ = dc.Close()
	return nil, err
}
