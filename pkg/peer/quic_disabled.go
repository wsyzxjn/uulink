//go:build !uulink_quic

package peer

import (
	"context"
	"crypto/tls"

	"github.com/pion/webrtc/v4"
)

const quicAvailable = false

func quicCertificate() (*tls.Certificate, error) { return nil, ErrQUICUnavailable }

func connectQUIC(context.Context, *webrtc.DTLSTransport, *tls.Certificate, bool, int) (quicTCP, error) {
	return nil, ErrQUICUnavailable
}
