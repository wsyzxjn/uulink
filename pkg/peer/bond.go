package peer

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/datachannel"
	"github.com/pion/transport/v4/packetio"
	"github.com/pion/webrtc/v4"
	"github.com/wsyzxjn/uulink/pkg/logging"
)

// Bond is one additional QUIC transport for an entire tunnel. All links for
// this tunnel use the same per-run WebRTC certificate on each side. QUIC
// retains the stream offsets, acknowledgements and in-flight retransmits
// when the underlying set of ICE paths changes.
type Bond struct {
	ctx          context.Context
	certificate  func() (*tls.Certificate, error)
	mu           sync.Mutex
	packets      *bondPackets
	transport    quicTCP
	accept       func(datachannel.ReadWriteCloserDeadliner)
	handlerReady chan struct{}
}

func NewBond(ctx context.Context) *Bond {
	return &Bond{ctx: ctx, certificate: sync.OnceValues(quicCertificate), handlerReady: make(chan struct{})}
}

func (b *Bond) OnTCP(fn func(datachannel.ReadWriteCloserDeadliner)) {
	b.accept = fn
	close(b.handlerReady)
}

func (b *Bond) OpenTCP(ctx context.Context) (datachannel.ReadWriteCloserDeadliner, error) {
	b.mu.Lock()
	tr := b.transport
	b.mu.Unlock()
	if tr == nil {
		return nil, net.ErrClosed
	}
	return tr.openTCP(ctx)
}

func (b *Bond) PathCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.transport == nil {
		return 0
	}
	b.packets.mu.Lock()
	defer b.packets.mu.Unlock()
	return len(b.packets.links)
}

// 0x0b sits outside STUN, DTLS, RTP and the regular QUIC endpoint ranges
// in Pion's post-ICE mux. Only negotiated uulink peers enable this endpoint.
const bondTag byte = 0x0b

var bondFramePool = sync.Pool{New: func() any { return new([2048]byte) }}

type bondLink struct {
	net.Conn
	tx, rx   atomic.Uint64
	degraded atomic.Bool
}

// Expose the changing group as one PacketConn with a stable address. Each
// write is exactly one QUIC packet and never enters a second reliable stream.
type bondPackets struct {
	*packetio.Buffer
	local, remote    net.Addr
	peerCert         []byte
	mu               sync.Mutex
	links            []*bondLink
	index, remaining int
	ready            chan struct{}
}

func (b *bondPackets) LocalAddr() net.Addr              { return b.local }
func (b *bondPackets) SetWriteDeadline(time.Time) error { return nil }
func (b *bondPackets) SetDeadline(t time.Time) error    { return b.SetReadDeadline(t) }
func (b *bondPackets) ReadFrom(buf []byte) (int, net.Addr, error) {
	n, err := b.Read(buf)
	return n, b.remote, err
}

func (b *bondPackets) add(link *bondLink) {
	b.mu.Lock()
	b.links = append(b.links, link)
	b.mu.Unlock()
	go func() {
		defer func() {
			b.mu.Lock()
			b.links = slices.DeleteFunc(b.links, func(l *bondLink) bool { return l == link })
			b.remaining = 0
			b.mu.Unlock()
			_ = link.Close()
		}()
		var frame [2048]byte
		for {
			n, err := link.Read(frame[:])
			if err != nil {
				return
			}
			if n > 1 && frame[0] == bondTag {
				link.rx.Add(uint64(n))
				_, _ = b.Buffer.Write(frame[1:n])
			}
		}
	}()
}

// Send contiguous bursts instead of alternating individual packets. This
// limits reordering on paths with different latencies. With no working
// link, loss is left to QUIC's retransmission and idle timeout machinery.
func (b *bondPackets) WriteTo(payload []byte, _ net.Addr) (int, error) {
	b.mu.Lock()
	if len(b.links) == 0 {
		b.mu.Unlock()
		return len(payload), nil
	}
	if b.remaining <= 0 || b.links[b.index].degraded.Load() {
		for range b.links {
			b.index = (b.index + 1) % len(b.links)
			if !b.links[b.index].degraded.Load() {
				break
			}
		}
		b.remaining = 8 << 10
	}
	link := b.links[b.index]
	b.remaining -= len(payload)
	b.mu.Unlock()
	frame := bondFramePool.Get().(*[2048]byte)
	defer bondFramePool.Put(frame)
	if len(payload) >= len(frame) {
		return 0, io.ErrShortBuffer
	}
	frame[0] = bondTag
	copy(frame[1:], payload)
	if n, err := link.Write(frame[:1+len(payload)]); err == nil {
		link.tx.Add(uint64(n))
	}
	return len(payload), nil
}

func (p *Peer) SetBondDegraded(degraded bool) {
	p.mu.Lock()
	link := p.bondLink
	p.mu.Unlock()
	if link != nil {
		link.degraded.Store(degraded)
	}
}

func (p *Peer) joinBond(ctx context.Context, dtls *webrtc.DTLSTransport, dial bool) error {
	b := p.bond
	endpoint, err := openBondEndpoint(dtls, p.network.UDPBufferBytes)
	if err != nil {
		return err
	}
	remoteCert := dtls.GetRemoteCertificate()
	b.mu.Lock()
	packets := b.packets
	first := packets == nil
	if first {
		packets = &bondPackets{Buffer: packetio.NewBuffer(), local: endpoint.LocalAddr(), remote: endpoint.RemoteAddr(), peerCert: remoteCert, ready: make(chan struct{})}
		packets.SetLimitSize(p.network.UDPBufferBytes)
		b.packets = packets
	} else if !bytes.Equal(packets.peerCert, remoteCert) {
		b.mu.Unlock()
		_ = endpoint.Close()
		return errors.New("bond peer certificate differs from the active tunnel")
	}
	b.mu.Unlock()
	link := &bondLink{Conn: endpoint}
	p.mu.Lock()
	p.bondLink = link
	p.mu.Unlock()
	packets.add(link)
	if !first {
		select {
		case <-packets.ready:
			if b.PathCount() == 0 {
				return net.ErrClosed
			}
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	tr, err := connectQUIC(ctx, dtls, p.quicCert, dial, p.network, packets)
	b.mu.Lock()
	if err != nil {
		b.packets = nil
	} else {
		b.transport = tr
	}
	close(packets.ready)
	b.mu.Unlock()
	if err != nil {
		return err
	}
	logging.Infof("[pool] bonded QUIC transport ready")
	go func() {
		stop := context.AfterFunc(b.ctx, tr.close)
		err := tr.serve(func(ch datachannel.ReadWriteCloserDeadliner) {
			select {
			case <-b.handlerReady:
				b.accept(ch)
			case <-b.ctx.Done():
			}
		}, nil)
		b.mu.Lock()
		b.transport, b.packets = nil, nil
		b.mu.Unlock()
		if stop() {
			logging.Warnf("[pool] bonded QUIC transport ended: %v", err)
			tr.close()
		}
	}()
	return nil
}
