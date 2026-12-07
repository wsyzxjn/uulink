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
	"time"

	"github.com/pion/datachannel"
	"github.com/pion/dtls/v3/pkg/crypto/selfsign"
	"github.com/pion/webrtc/v4"
	"github.com/quic-go/quic-go"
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

type quicSession struct {
	conn      *quic.Conn
	transport *quic.Transport
}

func connectQUIC(ctx context.Context, dtls *webrtc.DTLSTransport, cert *tls.Certificate, dial bool, network settings.Network) (quicTCP, error) {
	peerCert, err := x509.ParseCertificate(dtls.GetRemoteCertificate())
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	roots.AddCert(peerCert)
	secure := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		NextProtos:   []string{"uulink-tcp/1"},
		Certificates: []tls.Certificate{*cert},
		RootCAs:      roots,
		ClientCAs:    roots,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ServerName:   quicServerName,
	}
	endpoint, err := dtls.ICETransport().OpenQUICEndpoint(network.UDPBufferBytes)
	if err != nil {
		return nil, err
	}
	packets := icePackets{Conn: endpoint, remote: endpoint.RemoteAddr()}
	side := &quicSession{transport: &quic.Transport{Conn: packets}}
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
	}
	if dial {
		side.conn, err = side.transport.Dial(ctx, packets.remote, secure, config)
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
	return side, nil
}

func (s *quicSession) close() {
	if s.conn != nil {
		_ = s.conn.CloseWithError(0, "")
	}
	_ = s.transport.Close()
	_ = s.transport.Conn.Close()
}

func (s *quicSession) stats() QUICStats {
	stats := s.conn.ConnectionStats()
	return QUICStats{BytesSent: stats.BytesSent, BytesReceived: stats.BytesReceived,
		PacketsLost: stats.PacketsLost, SmoothedRTTMs: stats.SmoothedRTT.Seconds() * 1000}
}

func (s *quicSession) openTCP(ctx context.Context) (datachannel.ReadWriteCloserDeadliner, error) {
	stream, err := s.conn.OpenStreamSync(ctx)
	if err != nil {
		return nil, err
	}
	return &quicStream{Stream: stream}, nil
}

func (s *quicSession) serveTCP(accept func(datachannel.ReadWriteCloserDeadliner)) error {
	for {
		stream, err := s.conn.AcceptStream(s.conn.Context())
		if err != nil {
			return err
		}
		go func() {
			channel := &quicStream{Stream: stream, readTarget: true}
			defer channel.Close()
			accept(channel)
		}()
	}
}

type quicStream struct {
	*quic.Stream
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
