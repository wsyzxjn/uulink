package tunnel

import (
	"context"
	"io"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/pion/datachannel"
	"github.com/pion/transport/v4/packetio"
	"github.com/wsyzxjn/uulink/pkg/logging"
)

type udpListener struct{ *net.UDPConn }

func (listener *udpListener) Addr() net.Addr { return listener.LocalAddr() }

type udpSource struct {
	*packetio.Buffer
	address netip.AddrPort
	socket  *net.UDPConn
}

func (source *udpSource) Write(packet []byte) (int, error) {
	return source.socket.WriteToUDPAddrPort(packet, source.address)
}

func (t *Tunnel) serveUDP(rule Rule, socket *net.UDPConn) {
	sources := make(map[netip.AddrPort]*udpSource)
	var mutex sync.Mutex
	var packet [65535]byte
	for {
		size, address, err := socket.ReadFromUDPAddrPort(packet[:])
		if err != nil {
			return
		}
		mutex.Lock()
		source := sources[address]
		if source == nil && len(sources) < 256 {
			s := t.pool.acquireSlot(rule.SessionSlot)
			if s != nil {
				source = &udpSource{Buffer: packetio.NewBuffer(), address: address, socket: socket}
				source.SetLimitSize(256 << 10)
				source.SetLimitCount(64)
				sources[address] = source
				go func() {
					defer s.active.Add(-1)
					t.forwardUDP(s, source, net.JoinHostPort(rule.TargetHost, strconv.Itoa(rule.TargetPort)))
					mutex.Lock()
					delete(sources, address)
					mutex.Unlock()
					_ = source.Close()
				}()
			}
		}
		if source != nil {
			if _, err := source.Buffer.Write(packet[:size]); err != nil {
				t.udpDropped.Add(1)
			}
		} else {
			t.udpDropped.Add(1)
		}
		mutex.Unlock()
	}
}

func (t *Tunnel) forwardUDP(s *session, source *udpSource, target string) {
	peer, ok := s.peer.(datagramPeer)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, time.Duration(t.network.TransportTimeoutSeconds)*time.Second)
	ch, err := peer.OpenUDP(ctx, target)
	cancel()
	if err != nil {
		logging.Debugf("[tunnel] open udp channel: %v", err)
		return
	}
	defer t.closeChannel(s.ctx, ch)
	t.bridgeUDP(s.ctx, source, ch)
}

func (t *Tunnel) acceptUDP(ctx context.Context, target string, ch datachannel.ReadWriteCloserDeadliner) {
	defer t.closeChannel(ctx, ch)
	conn, err := t.dialTarget(ctx, "udp", target)
	if err != nil {
		logging.Debugf("[tunnel] dial UDP target: %v", err)
		return
	}
	t.bridgeUDP(ctx, conn, ch)
}

func (t *Tunnel) bridgeUDP(ctx context.Context, socket io.ReadWriteCloser, ch datachannel.ReadWriteCloserDeadliner) {
	t.activeStreams.Add(1)
	t.totalStreams.Add(1)
	defer t.activeStreams.Add(-1)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	idle := time.Duration(t.network.UDPIdleTimeoutSeconds) * time.Second
	timer := time.AfterFunc(idle, cancel)
	defer timer.Stop()
	stopped := make(chan struct{})
	go func() {
		<-ctx.Done()
		_ = socket.Close()
		interrupt(ch, nil)
		close(stopped)
	}()
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		defer cancel()
		var packet [65535]byte
		for {
			size, err := socket.Read(packet[:])
			if err != nil {
				return
			}
			if _, err := ch.Write(packet[:size]); err != nil {
				return
			}
			t.bytesSent.Add(uint64(size))
			timer.Reset(idle)
		}
	}()
	var packet [65535]byte
	for {
		size, text, err := ch.ReadDataChannel(packet[:])
		if err != nil || text {
			break
		}
		if _, err := socket.Write(packet[:size]); err != nil {
			break
		}
		t.bytesReceived.Add(uint64(size))
		timer.Reset(idle)
	}
	cancel()
	<-stopped
	<-sent
}
