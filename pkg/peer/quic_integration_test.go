//go:build uulink_quic && integration

package peer

import (
	"testing"

	"github.com/wsyzxjn/uulink/pkg/settings"
)

func TestQUICTCPNegotiation(t *testing.T) {
	t.Run("both", func(t *testing.T) { testSymmetricTunnel(t, false, true, true) })
	t.Run("controller_only", func(t *testing.T) { testSymmetricTunnel(t, false, true, false) })
	t.Run("controlled_only", func(t *testing.T) { testSymmetricTunnel(t, false, false, true) })
	t.Run("official_mapping", func(t *testing.T) { testSymmetricTunnel(t, true, true, true) })
	t.Run("default_enabled", func(t *testing.T) {
		if !useQUIC(settings.Defaults(), false) {
			t.Fatal("QUIC build should default to QUIC when network.enable_quic is omitted")
		}
		if useQUIC(settings.Network{EnableQUIC: settings.BoolPtr(false)}, false) {
			t.Fatal("explicit enable_quic=false must disable QUIC")
		}
		if useQUIC(settings.Defaults(), true) {
			t.Fatal("official mode must remain on SCTP even when enable_quic is omitted")
		}
	})
}
