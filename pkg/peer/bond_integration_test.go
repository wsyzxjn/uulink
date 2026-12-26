//go:build uulink_quic && integration

package peer

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/pion/datachannel"
	"github.com/wsyzxjn/uulink/pkg/settings"
	"github.com/wsyzxjn/uulink/pkg/tunnel"
)

func TestBondRequiresAgreement(t *testing.T) {
	for _, controller := range []bool{false, true} {
		bond := NewBond(t.Context())
		left, right := bond, (*Bond)(nil)
		if !controller {
			left, right = right, left
		}
		a, z := localWANPair(t, settings.Defaults(), newWANLink(wanProfile{}, 1), newWANLink(wanProfile{}, 2), left, right)
		if bond.PathCount() != 0 || a.ConnectionStats().TCPProtocol != "quic" || z.ConnectionStats().TCPProtocol != "quic" {
			t.Fatal("one-sided bonding must retain ordinary QUIC")
		}
	}
}

// The server replies only after the client's TCP half-close. An interrupted
// stream, a replayed target dial or a changed byte fails the exchange.
func TestBondedTCPStreamSurvivesPathLoss(t *testing.T) {
	target, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	const size = 4 << 20
	progress := make(chan struct{})
	go func() {
		c, err := target.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		h := sha256.New()
		if _, err := io.CopyN(h, c, size/4); err != nil {
			return
		}
		close(progress)
		if _, err := io.Copy(h, c); err != nil {
			return
		}
		_, _ = c.Write(h.Sum(nil))
	}()
	n := settings.Defaults()
	n.BondTCP = true
	port := target.Addr().(*net.TCPAddr).Port
	rule := tunnel.Rule{ID: "1", TargetHost: "127.0.0.1", TargetPort: port}
	lp, rp := tunnel.NewSessionPool(2, nil), tunnel.NewSessionPool(2, nil)
	l, r := NewBond(t.Context()), NewBond(t.Context())
	local, err := tunnel.NewTunnelWithSettings([]tunnel.Rule{rule}, lp, n)
	if err != nil {
		t.Fatal(err)
	}
	defer local.Stop()
	remote, err := tunnel.NewTunnelWithSettings(nil, rp, n)
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Stop()
	remote.SetSecurityPolicy(tunnel.SecurityPolicy{AllowedPorts: map[int]bool{port: true}})
	local.UseBond(l)
	remote.UseBond(r)
	add := func(id string) (*Peer, *Peer) {
		profile := wanProfile{oneWayDelay: 10 * time.Millisecond, rateMbps: 20}
		a, z := newWANLink(profile, 101), newWANLink(profile, 102)
		left, right := localWANPair(t, n, a, z, l, r)
		a.setImpairActive(true)
		z.setImpairActive(true)
		local.AddSession(id, left)
		remote.AddSession(id, right)
		return left, right
	}
	first, firstRemote := add("primary")
	second, _ := add("other")
	if l.PathCount() != 2 || r.PathCount() != 2 {
		t.Fatalf("paths before: %d/%d", l.PathCount(), r.PathCount())
	}
	if err := local.Start(); err != nil {
		t.Fatal(err)
	}
	addr, err := local.ListenerAddr(rule.ID)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", addr.String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	payload := make([]byte, size)
	rand.Read(payload)
	hash := sha256.Sum256(payload)
	written := make(chan error, 1)
	go func() {
		_, err := conn.Write(payload)
		if err == nil {
			err = conn.(*net.TCPConn).CloseWrite()
		}
		written <- err
	}()
	select {
	case <-progress:
	case <-time.After(10 * time.Second):
		t.Fatal("no progress on bonded stream")
	}
	if local.Stats().BondedStreams != 1 || first.bondLink.tx.Load() < 128<<10 || second.bondLink.tx.Load() < 128<<10 {
		t.Fatalf("single stream not split: %+v tx=%d/%d", local.Stats(), first.bondLink.tx.Load(), second.bondLink.tx.Load())
	}
	lp.RemoveSession("primary")
	rp.RemoveSession("primary")
	_ = first.Close()
	_ = firstRemote.Close()
	third, _ := add("replacement")
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	reply, err := io.ReadAll(conn)
	if err != nil || !bytes.Equal(reply, hash[:]) {
		t.Fatalf("bad response %x, %v", reply, err)
	}
	if third.bondLink.tx.Load() == 0 || remote.Stats().TotalStreams != 1 {
		t.Fatalf("replacement bytes=%d remote=%+v", third.bondLink.tx.Load(), remote.Stats())
	}
}

// Keep the application, byte count and network profile identical when
// comparing a single path with multiple independently rate-limited links.
func TestWANBondDelivery(t *testing.T) {
	if os.Getenv("UULINK_WAN_BENCH") != "1" {
		t.Skip("set UULINK_WAN_BENCH=1")
	}
	for _, tc := range []struct {
		name  string
		paths int
		skew  time.Duration
	}{
		{"one", 1, 0}, {"four", 4, 0}, {"four_skew", 4, 3 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := settings.Defaults()
			n.BondTCP = true
			left, right := NewBond(t.Context()), NewBond(t.Context())
			data := make([]byte, 16<<20)
			rand.Read(data)
			want := sha256.Sum256(data)
			result := make(chan error, 1)
			right.OnTCP(func(ch datachannel.ReadWriteCloserDeadliner) {
				buf := make([]byte, 128)
				_, _, err := ch.ReadDataChannel(buf)
				if err == nil {
					_, err = ch.Write(data)
				}
				if err == nil {
					_, err = ch.Write(nil)
				}
				result <- err
			})
			for i := range tc.paths {
				profile := wanProfile{oneWayDelay: 75*time.Millisecond + time.Duration(i)*tc.skew, rateMbps: 20, lossRate: 0.002}
				a, z := newWANLink(profile, uint64(20+i*2)), newWANLink(profile, uint64(21+i*2))
				localWANPair(t, n, a, z, left, right)
				a.setImpairActive(true)
				z.setImpairActive(true)
			}
			if left.PathCount() != tc.paths {
				t.Fatal("missing paths")
			}
			ch, err := left.OpenTCP(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer ch.Close()
			started := time.Now()
			_ = ch.SetReadDeadline(time.Now().Add(35 * time.Second))
			if _, err := ch.WriteDataChannel([]byte("127.0.0.1:12345"), true); err != nil {
				t.Fatal(err)
			}
			h := sha256.New()
			received, err := io.CopyN(h, ch, int64(len(data)))
			elapsed := time.Since(started)
			if err != nil || !bytes.Equal(want[:], h.Sum(nil)) {
				t.Fatalf("received=%d error=%v", received, err)
			}
			if err := <-result; err != nil {
				t.Fatal(err)
			}
			right.mu.Lock()
			stats := right.transport.stats()
			right.mu.Unlock()
			t.Logf("paths=%d payload=%.2f Mbps loss=%.2f%% srtt=%.1f ms duration=%v", tc.paths, float64(received)*8/elapsed.Seconds()/1e6, float64(stats.PacketsLost)*100/float64(stats.PacketsSent), stats.SmoothedRTTMs, elapsed)
		})
	}
}
