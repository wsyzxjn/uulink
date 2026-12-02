//go:build uulink_quic && integration

package peer

import "testing"

func TestQUICTCPNegotiation(t *testing.T) {
	t.Run("both", func(t *testing.T) { testSymmetricTunnel(t, false, true, true) })
	t.Run("controller_only", func(t *testing.T) { testSymmetricTunnel(t, false, true, false) })
	t.Run("controlled_only", func(t *testing.T) { testSymmetricTunnel(t, false, false, true) })
	t.Run("official_mapping", func(t *testing.T) { testSymmetricTunnel(t, true, true, true) })
}
