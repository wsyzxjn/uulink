package tunnel

import (
	"testing"

	"github.com/wsyzxjn/uulink/pkg/settings"
)

func TestTunnelRejectsStartAfterStop(t *testing.T) {
	tun, err := NewTunnelWithSettings([]Rule{{ID: "1"}}, NewSessionPool(1, nil), settings.Network{})
	if err != nil {
		t.Fatal(err)
	}
	tun.Stop()
	if err := tun.Start(); err == nil {
		t.Fatal("opened listener on stopped tunnel")
	}
}
