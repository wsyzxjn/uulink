//go:build integration

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/wsyzxjn/uulink/pkg/api"
	"github.com/wsyzxjn/uulink/pkg/auth"
	"github.com/wsyzxjn/uulink/pkg/peer"
	"github.com/wsyzxjn/uulink/pkg/tunnel"
)

// Opt-in real relay acceptance. The config supplies a login and one share
// running TCP echo and UDP echo-with-source-address on the same remote port.
// Call runController directly: an outer reconnect must not hide a pool outage.
func TestLiveRelayPool(t *testing.T) {
	file := os.Getenv("UULINK_POOL_LIVE_CONFIG")
	if file == "" {
		t.Skip("set UULINK_POOL_LIVE_CONFIG and UULINK_POOL_LIVE_PORT for the real two-host test")
	}
	cfg, err := auth.LoadConfigFile(file)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(os.Getenv("UULINK_POOL_LIVE_PORT"))
	if err != nil || port < 1 || port > 65535 || cfg.JWT == "" || cfg.ShareID == "" || cfg.ShareCode == "" {
		t.Fatal("missing relay fixture settings")
	}
	elastic := os.Getenv("UULINK_POOL_LIVE_MODE") == "elastic"
	ctx, cancel := context.WithTimeout(t.Context(), 235*time.Second)
	defer cancel()
	sink := &tunnelTelemetrySink{}
	ready, done := make(chan struct{}), make(chan error, 1)
	rules := []tunnel.Rule{{ID: "tcp", TargetHost: "127.0.0.1", TargetPort: port}, {ID: "udp", Protocol: "udp", TargetHost: "127.0.0.1", TargetPort: port}}
	if !elastic {
		rules = append(rules, tunnel.Rule{ID: "pinned", TargetHost: "127.0.0.1", TargetPort: port, SessionSlot: 2})
	}
	opts := controllerOptions{shareJoin: true, shareID: cfg.ShareID, shareCode: cfg.ShareCode, transportMode: peer.TransportRelay,
		sessions: sessionPolicy{auto: elastic, target: 3}, rules: rules, onReady: func() { close(ready) }}
	go func() {
		defer close(done)
		done <- runController(withTelemetrySink(ctx, sink), api.NewClient(cfg), cfg, tunnel.SecurityPolicy{AllowedPorts: map[int]bool{}}, opts)
	}()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil && !t.Failed() {
				t.Errorf("shutdown: %v", err)
			}
		case <-time.After(15 * time.Second):
			t.Error("controller did not shut down")
		}
	}()
	started := time.Now()
	wait := func(cond func() bool) {
		t.Helper()
		for !cond() {
			select {
			case err := <-done:
				t.Fatalf("controller exited: %v", err)
			case <-ctx.Done():
				t.Fatalf("timed out after %s, live slots %d", time.Since(started), sink.snapshot().ActiveSessions)
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	wait(func() bool {
		select {
		case <-ready:
			return true
		default:
			return false
		}
	})
	sink.mu.Lock()
	tun, pool, primary := sink.tun, sink.pool, sink.peer
	sink.mu.Unlock()
	dial := func(id string) net.Conn {
		t.Helper()
		addr, err := tun.ListenerAddr(id)
		if err != nil {
			t.Fatal(err)
		}
		conn, err := net.Dial(addr.Network(), addr.String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return conn
	}
	waitCount := func(n int) {
		t.Helper()
		wait(func() bool { return pool.SessionCount() == n && (!cfg.Network.BondTCP || tun.Stats().BondPaths == n) })
		t.Logf("relay sessions=%d bond links=%d after %s", n, tun.Stats().BondPaths, time.Since(started).Round(time.Millisecond))
	}
	if elastic {
		waitCount(2)
		loadCtx, stop := context.WithCancel(ctx)
		defer stop()
		result := make(chan error, 2)
		for range 2 {
			c := dial("tcp")
			go func() {
				defer c.Close()
				payload := make([]byte, 128<<10)
				rand.Read(payload)
				reply := make([]byte, len(payload))
				for loadCtx.Err() == nil {
					_ = c.SetDeadline(time.Now().Add(5 * time.Second))
					if _, err := c.Write(payload); err != nil {
						result <- err
						return
					}
					if _, err := io.ReadFull(c, reply); err != nil || !bytes.Equal(payload, reply) {
						result <- fmt.Errorf("load echo failed: %v", err)
						return
					}
				}
				result <- nil
			}()
		}
		waitCount(3)
		stop()
		for range 2 {
			if err := <-result; err != nil {
				t.Fatal(err)
			}
		}
		waitCount(1)
		c := dial("tcp")
		verifyRelayEcho(t, c, 128)
		waitCount(2)
		verifyRelayEcho(t, c, 128)
		return
	}
	udp := dial("udp")
	udpEcho := func() string {
		t.Helper()
		var b [256]byte
		for range 40 {
			rand.Read(b[:16])
			_ = udp.SetDeadline(time.Now().Add(500 * time.Millisecond))
			if _, err := udp.Write(b[:16]); err != nil {
				t.Fatal(err)
			}
			if n, err := udp.Read(b[16:]); err == nil && n > 16 && bytes.Equal(b[:16], b[16:32]) {
				return string(b[32 : 16+n])
			}
		}
		t.Fatal("no UDP reply")
		return ""
	}
	before := udpEcho()
	waitCount(3)
	if pool.Sessions()[0].ID != "primary" || pool.Sessions()[0].ActiveStreams != 1 {
		t.Fatal("UDP did not start on primary")
	}
	survivor := dial("pinned")
	verifyRelayEcho(t, survivor, 4096)
	var bonded net.Conn
	if cfg.Network.BondTCP {
		bonded = dial("tcp")
		verifyRelayEcho(t, bonded, 1<<20)
		if tun.Stats().BondedStreams != 1 {
			t.Fatal("expected a bonded stream")
		}
	}
	var fault time.Time
	inject := func() {
		t.Log("closing primary with active streams")
		fault = time.Now()
		if err := primary.Close(); err != nil {
			t.Log(err)
		}
	}
	if bonded != nil {
		paths := 0
		for _, s := range sink.snapshot().SessionStats {
			t.Logf("slot=%d bonded tx=%d rx=%d", s.Slot, s.BondBytesSent, s.BondBytesReceived)
			if s.BondBytesSent > 64<<10 && s.BondBytesReceived > 64<<10 {
				paths++
			}
		}
		if paths < 2 {
			t.Fatal("insufficient evidence of striping")
		}
		verifyDuringLoss(t, bonded, 4<<20, inject)
	} else {
		verifyDuringLoss(t, survivor, 1<<20, inject)
	}
	verifyRelayEcho(t, survivor, 256<<10)
	if after := udpEcho(); after != before || tun.Stats().UDPMoves == 0 {
		t.Fatalf("UDP source changed=%v migrations=%d", before != after, tun.Stats().UDPMoves)
	}
	t.Logf("same TCP connections and UDP source port after %s, migrations=%d", time.Since(fault).Round(time.Millisecond), tun.Stats().UDPMoves)
	probe := dial("tcp")
	verifyRelayEcho(t, probe, 128<<10)
	probe.Close()
	waitCount(3)
	recovered := time.Since(fault)
	for _, s := range pool.Sessions() {
		if s.ID == "primary" {
			t.Fatal("initial room is still in pool")
		}
		if s.Peer.(*peer.Peer).SelectedPairMode() != "relay" {
			t.Fatal("non-relay path")
		}
	}
	verifyRelayEcho(t, survivor, 64<<10)
	if bonded != nil {
		verifyRelayEcho(t, bonded, 1<<20)
		if err := bonded.(*net.TCPConn).CloseWrite(); err != nil {
			t.Fatal(err)
		}
		if tail, err := io.ReadAll(bonded); err != nil || len(tail) != 0 {
			t.Fatalf("half-close: tail=%d err=%v", len(tail), err)
		}
	}
	if after := udpEcho(); after != before {
		t.Fatal("UDP endpoint changed during repair")
	}
	t.Logf("replenished via surviving control channel after %s", recovered.Round(time.Millisecond))
}

func verifyRelayEcho(t *testing.T, c net.Conn, n int) {
	t.Helper()
	verifyDuringLoss(t, c, n, nil)
}

func verifyDuringLoss(t *testing.T, c net.Conn, n int, inject func()) {
	t.Helper()
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	payload := make([]byte, n)
	rand.Read(payload)
	expected := sha256.Sum256(payload)
	written := make(chan error, 1)
	go func() { _, err := c.Write(payload); written <- err }()
	h := sha256.New()
	remaining := int64(n)
	if inject != nil {
		offset := remaining / 4
		if _, err := io.CopyN(h, c, offset); err != nil {
			t.Fatal(err)
		}
		remaining -= offset
		t.Logf("received %d/%d before fault", offset, n)
		inject()
	}
	if _, err := io.CopyN(h, c, remaining); err != nil {
		t.Fatalf("echo %d bytes: %v", n, err)
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(h.Sum(nil), expected[:]) {
		t.Fatalf("SHA-256 mismatch (%d bytes)", n)
	}
	t.Logf("verified SHA-256 over %d random bytes", n)
}
