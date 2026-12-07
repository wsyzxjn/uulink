//go:build !uulink_quic

package peer

import (
	"context"
	"crypto/tls"

	"github.com/pion/webrtc/v4"
	"github.com/wsyzxjn/uulink/pkg/settings"
)

const quicAvailable = false

func quicCertificate() (*tls.Certificate, error) { return nil, ErrQUICUnavailable }

func connectQUIC(context.Context, *webrtc.DTLSTransport, *tls.Certificate, bool, settings.Network) (quicTCP, error) {
	return nil, ErrQUICUnavailable
}
