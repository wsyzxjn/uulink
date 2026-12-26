//go:build uulink_quic

package peer

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/GridCastIO/quicquic-go"
	"github.com/pion/datachannel"
	"github.com/pion/dtls/v3/pkg/crypto/selfsign"
	"github.com/pion/webrtc/v4"
	"github.com/wsyzxjn/uulink/pkg/settings"
)

const quicServerName = "uulink.invalid"
const quicAvailable = true

func quicCertificate() (*tls.Certificate, error) {
	cert, err := selfsign.GenerateSelfSignedWithDNS(quicServerName)
	return &cert, err
}

type icePackets struct {
	net.Conn
	remote net.Addr
}

func (p icePackets) ReadFrom(buf []byte) (int, net.Addr, error) {
	size, err := p.Read(buf)
	return size, p.remote, err
}

func (p icePackets) WriteTo(buf []byte, _ net.Addr) (int, error) {
	return p.Write(buf)
}

const (
	quicLossMinPackets = 20
	quicLossWindow     = 10 * time.Second
	quicLossHold       = 30 * time.Second
)

type quicLossTracker struct {
	mu           sync.Mutex
	initialized  bool
	winStartSent uint64
	winStartLost uint64
	winStartAt   time.Time
	prevRate     float64
	prevAt       time.Time
}

func (t *quicLossTracker) sample(now time.Time, sent, lost uint64) float64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.initialized {
		t.initialized = true
		t.winStartAt = now
	}
	var dSent, dLost uint64
	if sent > t.winStartSent {
		dSent = sent - t.winStartSent
	}
	if lost > t.winStartLost {
		dLost = lost - t.winStartLost
	}
	if dSent >= quicLossMinPackets {
		rate := min(1.0, float64(dLost)/float64(dSent))
		if now.Sub(t.winStartAt) >= quicLossWindow {
			t.prevRate = rate
			t.prevAt = now
			t.winStartSent = sent
			t.winStartLost = lost
			t.winStartAt = now
		}
		return rate
	}
	if !t.prevAt.IsZero() && now.Sub(t.prevAt) <= quicLossHold {
		return t.prevRate
	}
	return 0
}

type quicSession struct {
	conn        *quic.Conn
	transport   *quic.Transport
	loss        quicLossTracker
	muxed       bool
	maxDatagram atomic.Int32
	nextFlowID  atomic.Uint32
	udpMu       sync.RWMutex
	udpFlows    map[uint32]*quicUDPChannel
	earlyUDP    map[uint32]*earlyUDPQueue
}

func openBondEndpoint(dtls *webrtc.DTLSTransport, n int) (net.Conn, error) {
	return dtls.ICETransport().OpenBondEndpoint(n, bondTag)
}

func connectQUIC(ctx context.Context, dtls *webrtc.DTLSTransport, cert *tls.Certificate, dial bool, network settings.Network, bond *bondPackets) (quicTCP, error) {
	if bond != nil {
		return openQUIC(ctx, bond, bond.remote, bond.peerCert, cert, dial, network, []string{"uulink-bond/1"})
	}
	endpoint, err := dtls.ICETransport().OpenQUICEndpoint(network.UDPBufferBytes)
	if err != nil {
		return nil, err
	}
	packets := icePackets{Conn: endpoint, remote: endpoint.RemoteAddr()}
	return openQUIC(ctx, packets, packets.remote, dtls.GetRemoteCertificate(), cert, dial, network, []string{quicMuxALPN, quicTCPALPN})
}

func openQUIC(ctx context.Context, packets net.PacketConn, remote net.Addr, remoteCert []byte, cert *tls.Certificate, dial bool, network settings.Network, protocols []string) (quicTCP, error) {
	peerCert, err := x509.ParseCertificate(remoteCert)
	if err != nil {
		_ = packets.Close()
		return nil, err
	}
	roots := x509.NewCertPool()
	roots.AddCert(peerCert)
	secure := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		NextProtos:   protocols,
		Certificates: []tls.Certificate{*cert},
		RootCAs:      roots,
		ClientCAs:    roots,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ServerName:   quicServerName,
	}
	side := &quicSession{
		transport: &quic.Transport{Conn: packets},
		udpFlows:  make(map[uint32]*quicUDPChannel),
	}
	side.maxDatagram.Store(defaultMaxQUICDatagram)
	if !dial {
		side.nextFlowID.Store(1)
	}
	keepAlive := time.Duration(network.KeepAliveSeconds) * time.Second
	maxIdle := max(30*time.Second, 3*keepAlive)
	baseWindow := uint64(max(4<<20, network.SCTPReceiveBufferBytes))
	maxStreamWindow := min(uint64(32<<20), max(uint64(16<<20), baseWindow*2))
	maxConnWindow := min(uint64(64<<20), max(uint64(32<<20), baseWindow*4))
	config := &quic.Config{
		KeepAlivePeriod:                keepAlive,
		MaxIdleTimeout:                 maxIdle,
		InitialStreamReceiveWindow:     min(baseWindow, maxStreamWindow),
		MaxStreamReceiveWindow:         maxStreamWindow,
		InitialConnectionReceiveWindow: min(baseWindow*2, maxConnWindow),
		MaxConnectionReceiveWindow:     maxConnWindow,
		MaxIncomingStreams:             4096,
		InitialPacketSize:              1280,
		DisablePathMTUDiscovery:        true,
		EnableDatagrams:                protocols[0] == quicMuxALPN,
	}
	if err := config.SetCongestionControlV1("bbrv3"); err != nil {
		side.close()
		return nil, err
	}
	if dial {
		side.conn, err = side.transport.Dial(ctx, remote, secure, config)
	} else {
		var listener *quic.Listener
		listener, err = side.transport.Listen(secure, config)
		if err == nil {
			side.conn, err = listener.Accept(ctx)
			_ = listener.Close()
		}
	}
	if err != nil {
		side.close()
		return nil, err
	}
	state := side.conn.ConnectionState()
	side.muxed = state.TLS.NegotiatedProtocol == quicMuxALPN &&
		state.SupportsDatagrams.Local && state.SupportsDatagrams.Remote
	return side, nil
}

func (s *quicSession) close() {
	s.closeAllUDPFlows()
	if s.conn != nil {
		_ = s.conn.CloseWithError(0, "")
	}
	_ = s.transport.Close()
	_ = s.transport.Conn.Close()
}

func (s *quicSession) stats() QUICStats {
	stats := s.conn.ConnectionStats()
	lossRate := s.loss.sample(time.Now(), stats.PacketsSent, stats.PacketsLost)
	return QUICStats{
		BytesLost:     stats.BytesLost,
		BytesSent:     stats.BytesSent,
		BytesReceived: stats.BytesReceived,
		PacketsSent:   stats.PacketsSent,
		PacketsLost:   stats.PacketsLost,
		LossRate:      lossRate,
		SmoothedRTTMs: stats.SmoothedRTT.Seconds() * 1000,
		MinRTTMs:      stats.MinRTT.Seconds() * 1000,
		Datagrams:     s.muxed,
	}
}

func (s *quicSession) openTCP(ctx context.Context) (datachannel.ReadWriteCloserDeadliner, error) {
	stream, err := s.conn.OpenStreamSync(ctx)
	if err != nil {
		return nil, err
	}
	return &quicStream{Stream: stream, writeType: s.muxed}, nil
}

func (s *quicSession) serve(acceptTCP func(datachannel.ReadWriteCloserDeadliner), acceptUDP func(string, datachannel.ReadWriteCloserDeadliner)) error {
	if s.muxed {
		go s.receiveDatagrams()
	}
	for {
		stream, err := s.conn.AcceptStream(s.conn.Context())
		if err != nil {
			return err
		}
		go func() {
			if !s.muxed {
				channel := &quicStream{Stream: stream, readTarget: true}
				defer channel.Close()
				acceptTCP(channel)
				return
			}
			var kind [1]byte
			if _, err := io.ReadFull(stream, kind[:]); err != nil {
				stream.CancelRead(0)
				_ = stream.Close()
				return
			}
			switch kind[0] {
			case quicStreamTypeTCP:
				channel := &quicStream{Stream: stream, readTarget: true}
				defer channel.Close()
				acceptTCP(channel)
			case quicStreamTypeUDP:
				s.acceptUDPStream(stream, acceptUDP)
			default:
				stream.CancelRead(0)
				_ = stream.Close()
			}
		}()
	}
}

type quicStream struct {
	*quic.Stream
	writeType  bool
	readTarget bool
	readEOF    bool
}

func (s *quicStream) ReadDataChannel(buf []byte) (int, bool, error) {
	if s.readTarget {
		s.readTarget = false
		var header [2]byte
		if _, err := io.ReadFull(s.Stream, header[:]); err != nil {
			return 0, false, err
		}
		size := int(binary.BigEndian.Uint16(header[:]))
		if size == 0 || size > len(buf) {
			return 0, false, errors.New("invalid QUIC TCP target length")
		}
		n, err := io.ReadFull(s.Stream, buf[:size])
		return n, true, err
	}
	n, err := s.Stream.Read(buf)
	if err == io.EOF && !s.readEOF {
		if n == 0 {
			s.readEOF = true
		}
		return n, false, nil
	}
	return n, false, err
}

func (s *quicStream) Write(buf []byte) (int, error) {
	if len(buf) == 0 {
		return 0, s.Stream.Close()
	}
	return s.Stream.Write(buf)
}

func (s *quicStream) WriteDataChannel(buf []byte, text bool) (int, error) {
	if text {
		if len(buf) == 0 || len(buf) > 65535 {
			return 0, errors.New("invalid QUIC TCP target length")
		}
		if s.writeType {
			s.writeType = false
			frame := make([]byte, 3+len(buf))
			frame[0] = quicStreamTypeTCP
			binary.BigEndian.PutUint16(frame[1:3], uint16(len(buf)))
			copy(frame[3:], buf)
			if _, err := s.Stream.Write(frame); err != nil {
				return 0, err
			}
			return len(buf), nil
		}
		var header [2]byte
		binary.BigEndian.PutUint16(header[:], uint16(len(buf)))
		if _, err := s.Stream.Write(header[:]); err != nil {
			return 0, err
		}
	}
	return s.Write(buf)
}

func (s *quicStream) Close() error {
	s.CancelRead(0)
	return s.Stream.Close()
}
