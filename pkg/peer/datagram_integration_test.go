//go:build integration

package peer

import (
	"bytes"
	"crypto/rand"
	"errors"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/wsyzxjn/uulink/pkg/settings"
	"github.com/wsyzxjn/uulink/pkg/tunnel"
)

func mappedPeers(t testing.TB, network settings.Network, rules []tunnel.Rule, sessions int, policy tunnel.SecurityPolicy) (*tunnel.Tunnel, *tunnel.SessionPool, []*Peer) {
	t.Helper()
	pool := tunnel.NewSessionPool(sessions, nil)
	local, err := tunnel.NewTunnelWithSettings(rules, pool, network)
	if err != nil {
		t.Fatal(err)
	}
	remote, err := tunnel.NewTunnelWithSettings(nil, tunnel.NewSessionPool(sessions, nil), network)
	if err != nil {
		t.Fatal(err)
	}
	remote.SetSecurityPolicy(policy)
	var peers []*Peer
	for range sessions {
		left, right := localPeerPair(t, network)
		peers = append(peers, left)
		local.AddSession(tunnel.GenerateRuleID(), left)
		remote.AddSession(tunnel.GenerateRuleID(), right)
	}
	t.Cleanup(local.Stop)
	t.Cleanup(remote.Stop)
	if err := local.Start(); err != nil {
		t.Fatal(err)
	}
	return local, pool, peers
}

func TestUnreliablePathProbeReportsRoundTrips(t *testing.T) {
	network := settings.Defaults()
	network.PathProbeIntervalSeconds = 1
	left, right := localPeerPair(t, network)
	end := time.Now().Add(6 * time.Second)
	for _, peer := range []*Peer{left, right} {
		for {
			probe := peer.ConnectionStats().Probe
			if probe != nil && probe.Samples >= 2 && probe.Timeouts == 0 && probe.RTTMs > 0 {
				break
			}
			if time.Now().After(end) {
				t.Fatalf("no completed path probe exchanges: %+v", probe)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

func TestUDPMappingPreservesDatagramsAndExpires(t *testing.T) {
	echo, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		var payload [65535]byte
		for {
			size, from, err := echo.ReadFrom(payload[:])
			if err != nil {
				return
			}
			_, _ = echo.WriteTo(payload[:size], from)
		}
	}()
	network := settings.Defaults()
	network.UDPIdleTimeoutSeconds = 1
	port := echo.LocalAddr().(*net.UDPAddr).Port
	rule := tunnel.Rule{ID: "1", Protocol: "udp", TargetHost: "127.0.0.1", TargetPort: port}
	local, pool, _ := mappedPeers(t, network, []tunnel.Rule{rule}, 1, tunnel.SecurityPolicy{AllowedPorts: map[int]bool{port: true}})
	addr, err := local.ListenerAddr(rule.ID)
	if err != nil {
		t.Fatal(err)
	}
	first, err := net.Dial("udp", addr.String())
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := net.Dial("udp", addr.String())
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	for _, size := range []int{0, 33, 9000, 16384, 60000} {
		for _, conn := range []net.Conn{first, second} {
			payload := make([]byte, size)
			rand.Read(payload)
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			if _, err := conn.Write(payload); err != nil {
				if errors.Is(err, syscall.EMSGSIZE) {
					t.Logf("host UDP send limit excludes %d-byte datagrams", size)
					break
				}
				t.Fatal(err)
			}
			var received [65535]byte
			count, err := conn.Read(received[:])
			if err != nil || !bytes.Equal(received[:count], payload) {
				t.Fatalf("UDP echo of %d bytes returned %d: %v", size, count, err)
			}
		}
	}
	if got := local.Stats().TotalStreams; got != 2 {
		t.Fatalf("two UDP sources opened %d associations", got)
	}
	end := time.Now().Add(4 * time.Second)
	for pool.Sessions()[0].ActiveStreams != 0 {
		if time.Now().After(end) {
			t.Fatal("idle UDP associations still occupy the session")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
