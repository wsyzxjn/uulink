//go:build !uulink_quic

package peer

import (
	"context"
	"crypto/tls"
	"net"

	"github.com/pion/webrtc/v4"
	"github.com/wsyzxjn/uulink/pkg/settings"
)

const quicAvailable = false

func quicCertificate() (*tls.Certificate, error) { return nil, ErrQUICUnavailable }

func connectQUIC(context.Context, *webrtc.DTLSTransport, *tls.Certificate, bool, settings.Network, *bondPackets) (quicTCP, error) {
	return nil, ErrQUICUnavailable
}

func openBondEndpoint(*webrtc.DTLSTransport, int) (net.Conn, error) { return nil, ErrQUICUnavailable }
