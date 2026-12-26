//go:build uulink_quic && integration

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

func TestQUICLossTrackerWindowing(t *testing.T) {
	var tracker quicLossTracker
	t0 := time.Date(2026, 12, 8, 6, 0, 0, 0, time.UTC)

	// Below minimum packet threshold: should not report noisy loss.
	if r := tracker.sample(t0, 5, 2); r != 0 {
		t.Fatalf("expected 0 below min packet threshold, got %v", r)
	}
	// 100 packets sent, 12 lost => 12% loss.
	if r := tracker.sample(t0.Add(5*time.Second), 100, 12); r < 0.119 || r > 0.121 {
		t.Fatalf("expected ~0.12 loss rate, got %v", r)
	}
	// Roll window at 12s (still 12/100 = 0.12), then go idle for 15s: degraded rate must be held.
	_ = tracker.sample(t0.Add(12*time.Second), 100, 12)
	if r := tracker.sample(t0.Add(27*time.Second), 105, 12); r < 0.119 || r > 0.121 {
		t.Fatalf("expected held loss rate ~0.12 during idle grace, got %v", r)
	}
	// Past 30s hold with no new traffic: decays back to 0.
	if r := tracker.sample(t0.Add(45*time.Second), 105, 12); r != 0 {
		t.Fatalf("expected 0 after hold expiry, got %v", r)
	}
	// Non-monotonic PacketsLost (spurious loss recovery) must not underflow.
	if r := tracker.sample(t0.Add(50*time.Second), 200, 10); r != 0 {
		t.Fatalf("expected 0 when cumulative lost decreased, got %v", r)
	}
}

func TestQUICUDPReassembler(t *testing.T) {
	var r udpReassembler
	t0 := time.Date(2026, 12, 8, 6, 0, 0, 0, time.UTC)

	// Out-of-order 3-fragment delivery.
	if _, ok := r.add(t0, 1, 2, 3, []byte("ccc")); ok {
		t.Fatal("premature completion on frag 2")
	}
	if _, ok := r.add(t0.Add(5*time.Millisecond), 1, 0, 3, []byte("aaa")); ok {
		t.Fatal("premature completion on frag 0")
	}
	got, ok := r.add(t0.Add(10*time.Millisecond), 1, 1, 3, []byte("bbb"))
	if !ok || string(got) != "aaabbbccc" {
		t.Fatalf("reassembled = %q (ok=%v), want aaabbbccc", got, ok)
	}

	// Incomplete packet expires cleanly without blocking new messages.
	if _, ok := r.add(t0, 2, 0, 2, []byte("half")); ok {
		t.Fatal("premature completion on msg 2")
	}
	got, ok = r.add(t0.Add(time.Second), 3, 0, 2, []byte("hi"))
	if ok {
		t.Fatal("premature completion on msg 3")
	}
	got, ok = r.add(t0.Add(time.Second+time.Millisecond), 3, 1, 2, []byte("!"))
	if !ok || string(got) != "hi!" {
		t.Fatalf("reassembled msg 3 = %q (ok=%v), want hi!", got, ok)
	}
	if _, exists := r.entries[2]; exists {
		t.Fatal("expired incomplete msg 2 was not pruned")
	}
}

func TestQUICDatagramUDPMapping(t *testing.T) {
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
	network.EnableQUIC = settings.BoolPtr(true)
	network.UDPIdleTimeoutSeconds = 1
	port := echo.LocalAddr().(*net.UDPAddr).Port
	rule := tunnel.Rule{ID: "1", Protocol: "udp", TargetHost: "127.0.0.1", TargetPort: port}
	pool := tunnel.NewSessionPool(1, nil)
	local, err := tunnel.NewTunnelWithSettings([]tunnel.Rule{rule}, pool, network)
	if err != nil {
		t.Fatal(err)
	}
	remote, err := tunnel.NewTunnelWithSettings(nil, tunnel.NewSessionPool(1, nil), network)
	if err != nil {
		t.Fatal(err)
	}
	remote.SetSecurityPolicy(tunnel.SecurityPolicy{AllowedPorts: map[int]bool{port: true}})
	left, right := localWANPeerPair(t, network, newWANLink(wanProfile{name: "loopback"}, 1), newWANLink(wanProfile{name: "loopback"}, 2))
	local.AddSession("primary", left)
	remote.AddSession("primary", right)
	t.Cleanup(local.Stop)
	t.Cleanup(remote.Stop)
	if err := local.Start(); err != nil {
		t.Fatal(err)
	}

	stats := left.ConnectionStats()
	if stats.QUIC == nil || !stats.QUIC.Datagrams {
		t.Fatalf("expected QUIC datagram UDP negotiation, got stats=%+v", stats.QUIC)
	}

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

	// Covers empty, single-datagram (33B, 1150B), 2-frag default WG (1452B), and jumbo (9000B, 60000B).
	for _, size := range []int{0, 33, 1150, 1452, 9000, 60000} {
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
				t.Fatalf("QUIC datagram UDP echo of %d bytes returned %d: %v", size, count, err)
			}
		}
	}
	if got := local.Stats().TotalStreams; got != 2 {
		t.Fatalf("two UDP sources opened %d associations", got)
	}
	end := time.Now().Add(4 * time.Second)
	for pool.Sessions()[0].ActiveStreams != 0 {
		if time.Now().After(end) {
			t.Fatal("idle QUIC UDP associations still occupy the session")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Verify the live controllers on both endpoints. In particular this also
// covers the separate QUIC connection used for bonded TCP.
func TestQUICBBRv3(t *testing.T) {
	n := settings.Defaults()
	n.BondTCP = true
	l, r := NewBond(t.Context()), NewBond(t.Context())
	left, right := localWANPair(t, n, newWANLink(wanProfile{}, 1), newWANLink(wanProfile{}, 2), l, r)
	for _, p := range []*Peer{left, right} {
		p.mu.Lock()
		tr := p.quic
		p.mu.Unlock()
		p.bond.mu.Lock()
		bond := p.bond.transport
		p.bond.mu.Unlock()
		for name, session := range map[string]quicTCP{"ordinary": tr, "bonded": bond} {
			q, ok := session.(*quicSession)
			if !ok {
				t.Fatalf("%s QUIC connection missing", name)
			}
			if got := q.conn.CongestionControlV1(); got != "bbrv3" {
				t.Fatalf("%s congestion controller = %q, want bbrv3", name, got)
			}
		}
	}
}
