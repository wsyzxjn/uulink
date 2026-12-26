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
	if p.official != nil {
		p.official.attach(p, dc, false)
		return
	}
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
				p.acceptUDP(dc.Protocol(), ch)
				return
			}
			p.acceptTCP(ch)
		})
	default:
		_ = dc.Close()
	}
}

func (p *Peer) acceptTCP(ch datachannel.ReadWriteCloserDeadliner) {
	select {
	case <-p.tcpHandlerReady:
		p.tcpHandler(ch)
	case <-p.statsDone:
	}
}

func (p *Peer) acceptUDP(target string, ch datachannel.ReadWriteCloserDeadliner) {
	select {
	case <-p.udpHandlerReady:
		p.udpHandler(target, ch)
	case <-p.statsDone:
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
		pc, cert := p.pc, p.quicCert
		p.mu.Unlock()

		var transport quicTCP
		if cert != nil {
			remote := pc.RemoteDescription()
			if supportsQUIC(remote) {
				ctx, cancel := context.WithTimeout(context.Background(), time.Duration(p.network.TransportTimeoutSeconds)*time.Second)
				transport, err = connectQUIC(ctx, dc.Transport().Transport(), cert, remote.Type == webrtc.SDPTypeAnswer, p.network, nil)
				if err == nil && p.bond != nil && hasAttribute(remote, bondAttribute) {
					if bondErr := p.joinBond(ctx, dc.Transport().Transport(), remote.Type == webrtc.SDPTypeAnswer); bondErr != nil {
						logging.Warnf("[pool] QUIC bonding unavailable: %v", bondErr)
					}
				}
				cancel()
				if err != nil {
					logging.Errorf("[peer] negotiated QUIC handshake failed: %v", err)
					_ = p.Close()
					return
				}
			}
		}

		p.mu.Lock()
		select {
		case <-p.statsDone:
			p.mu.Unlock()
			if transport != nil {
				transport.close()
			}
			return
		default:
		}
		p.quic = transport
		p.roaming = hasAttribute(pc.RemoteDescription(), roamingAttribute)
		start, selected, secured, opened := p.transportStarted, p.iceSelected, p.dtlsConnected, time.Now()
		close(p.controlReady)
		p.mu.Unlock()
		if transport != nil {
			if transport.supportsUDP() {
				logging.Infof("[peer] tcp_protocol=quic udp_protocol=quic")
			} else {
				logging.Infof("[peer] tcp_protocol=quic udp_protocol=sctp")
			}
			go func() {
				if err := transport.serve(p.acceptTCP, p.acceptUDP); err != nil {
					select {
					case <-p.statsDone:
						return
					default:
						logging.Warnf("[peer] QUIC connection ended: %v", err)
						_ = p.Close()
					}
				}
			}()
		} else {
			logging.Infof("[peer] tcp_protocol=sctp")
		}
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
	if p.official != nil {
		return errors.New("native control messages are unavailable on official port-mapping channels")
	}
	select {
	case <-p.controlReady:
		_, err := p.control.Write(data)
		return err
	default:
		return errors.New("control channel not open")
	}
}

func (p *Peer) OpenTCP(ctx context.Context) (datachannel.ReadWriteCloserDeadliner, error) {
	if useQUIC(p.network, p.official != nil) {
		select {
		case <-p.controlReady:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-p.statsDone:
			return nil, net.ErrClosed
		}
		if p.quic != nil {
			return p.quic.openTCP(ctx)
		}
	}
	return p.openChannel(ctx, "tcp", nil)
}

func (p *Peer) OpenUDP(ctx context.Context, target string) (datachannel.ReadWriteCloserDeadliner, error) {
	if useQUIC(p.network, p.official != nil) {
		select {
		case <-p.controlReady:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-p.statsDone:
			return nil, net.ErrClosed
		}
		if p.quic != nil && p.quic.supportsUDP() {
			return p.quic.openUDP(ctx, target)
		}
	}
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
