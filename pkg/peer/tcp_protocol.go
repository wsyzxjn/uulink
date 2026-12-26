package peer

import (
	"context"
	"errors"
	"strings"

	"github.com/pion/datachannel"
	"github.com/pion/webrtc/v4"
	"github.com/wsyzxjn/uulink/pkg/settings"
)

const quicAttribute = "a=x-uulink-tcp:quic/1"
const roamingAttribute = "a=x-uulink-udp:roaming/1"
const bondAttribute = "a=x-uulink-bond:quic/1"

var ErrQUICUnavailable = errors.New("network.enable_quic and network.bond_tcp require a QUIC build (python3 build/quic/go.py build -o uulink ./cmd/uulink)")

func QUICAvailable() bool { return quicAvailable }

func ValidateTCPProtocol(network settings.Network, official bool) error {
	if (network.QUICEnabled(false) || network.BondTCP) && !official && !quicAvailable {
		return ErrQUICUnavailable
	}
	return nil
}

func useQUIC(network settings.Network, official bool) bool {
	return !official && network.QUICEnabled(quicAvailable)
}

type quicTCP interface {
	openTCP(context.Context) (datachannel.ReadWriteCloserDeadliner, error)
	openUDP(context.Context, string) (datachannel.ReadWriteCloserDeadliner, error)
	supportsUDP() bool
	serve(func(datachannel.ReadWriteCloserDeadliner), func(string, datachannel.ReadWriteCloserDeadliner)) error
	stats() QUICStats
	close()
}

type QUICStats struct {
	BytesLost     uint64  `json:"bytes_lost,omitempty"`
	BytesSent     uint64  `json:"bytes_sent"`
	BytesReceived uint64  `json:"bytes_received"`
	PacketsSent   uint64  `json:"packets_sent,omitempty"`
	PacketsLost   uint64  `json:"packets_lost"`
	LossRate      float64 `json:"loss_rate,omitempty"`
	SmoothedRTTMs float64 `json:"smoothed_rtt_ms"`
	MinRTTMs      float64 `json:"min_rtt_ms,omitempty"`
	Datagrams     bool    `json:"datagrams,omitempty"`
}

func supportsQUIC(desc *webrtc.SessionDescription) bool {
	return hasAttribute(desc, quicAttribute)
}

func hasAttribute(desc *webrtc.SessionDescription, attr string) bool {
	if desc == nil {
		return false
	}
	session, _, _ := strings.Cut(desc.SDP, "\nm=")
	for line := range strings.SplitSeq(session, "\n") {
		if strings.TrimSuffix(line, "\r") == attr {
			return true
		}
	}
	return false
}

func (p *Peer) wireSDP(sdp string, remote *webrtc.SessionDescription) string {
	if p.official != nil {
		return sdp
	}
	var attrs []string
	if remote == nil || hasAttribute(remote, roamingAttribute) {
		attrs = append(attrs, roamingAttribute)
	}
	if p.quicCert != nil && (remote == nil || supportsQUIC(remote)) {
		attrs = append(attrs, quicAttribute)
		if p.bond != nil && (remote == nil || hasAttribute(remote, bondAttribute)) {
			attrs = append(attrs, bondAttribute)
		}
	}
	if len(attrs) == 0 {
		return sdp
	}
	return strings.Replace(sdp, "\r\nm=", "\r\n"+strings.Join(attrs, "\r\n")+"\r\nm=", 1)
}

func (p *Peer) SupportsUDPRoaming() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.roaming
}

func (p *Peer) newPeerConnection(cfg webrtc.Configuration) (*webrtc.PeerConnection, error) {
	if cert := p.quicCert; cert != nil {
		cfg.Certificates = []webrtc.Certificate{webrtc.CertificateFromX509(cert.PrivateKey, cert.Leaf)}
	}
	return newWebRTCAPI(p.network).NewPeerConnection(cfg)
}
