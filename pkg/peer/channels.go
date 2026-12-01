package peer

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/pion/datachannel"
	"github.com/pion/webrtc/v4"
	"github.com/wsyzxjn/uulink/pkg/logging"
)

func (p *Peer) attachPeerConnection(pc *webrtc.PeerConnection) {
	p.mu.Lock()
	p.pc = pc
	p.transportStarted = time.Now()
	p.iceSelected = time.Time{}
	p.dtlsConnected = time.Time{}
	p.mu.Unlock()
	pc.SCTP().Transport().OnStateChange(func(state webrtc.DTLSTransportState) {
		if state == webrtc.DTLSTransportStateConnected {
			p.mu.Lock()
			p.dtlsConnected = time.Now()
			p.mu.Unlock()
		}
	})
}

func (p *Peer) acceptDataChannel(dc *webrtc.DataChannel) {
	switch dc.Label() {
	case "control":
		p.attachControl(dc)
	case "probe":
		dc.OnOpen(func() {
			ch, err := dc.DetachWithDeadline()
			if err == nil {
				defer ch.Close()
				answerPathProbes(ch)
			}
		})
	case "tcp", "udp":
		dc.OnOpen(func() {
			ch, err := dc.DetachWithDeadline()
			if err != nil {
				return
			}
			defer ch.Close()
			if dc.Label() == "udp" {
				select {
				case <-p.udpHandlerReady:
					p.udpHandler(dc.Protocol(), ch)
				case <-p.statsDone:
				}
				return
			}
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
		start, selected, secured, opened := p.transportStarted, p.iceSelected, p.dtlsConnected, time.Now()
		close(p.controlReady)
		p.mu.Unlock()
		if p.network.PathProbeIntervalSeconds > 0 {
			go p.probePath()
		}
		if !start.IsZero() && !selected.Before(start) && !secured.Before(selected) {
			logging.Infof("[startup] ice_selected_ms=%d dtls_ready_ms=%d control_open_ms=%d transport_total_ms=%d",
				selected.Sub(start).Milliseconds(), secured.Sub(selected).Milliseconds(),
				opened.Sub(secured).Milliseconds(), opened.Sub(start).Milliseconds())
		}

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

func (p *Peer) OnUDP(fn func(string, datachannel.ReadWriteCloserDeadliner)) {
	p.udpHandler = fn
	close(p.udpHandlerReady)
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
	return p.openChannel(ctx, "tcp", nil)
}

func (p *Peer) OpenUDP(ctx context.Context, target string) (datachannel.ReadWriteCloserDeadliner, error) {
	return p.openDatagrams(ctx, "udp", target)
}

func (p *Peer) openDatagrams(ctx context.Context, label, protocol string) (datachannel.ReadWriteCloserDeadliner, error) {
	ordered, retries := false, uint16(0)
	return p.openChannel(ctx, label, &webrtc.DataChannelInit{Ordered: &ordered, MaxRetransmits: &retries, Protocol: &protocol})
}

func (p *Peer) openChannel(ctx context.Context, label string, init *webrtc.DataChannelInit) (datachannel.ReadWriteCloserDeadliner, error) {
	p.mu.Lock()
	pc := p.pc
	p.mu.Unlock()
	if pc == nil {
		return nil, net.ErrClosed
	}
	dc, err := pc.CreateDataChannel(label, init)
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
