package tunnel

import (
	"context"
	"testing"
	"time"
)

func TestAdaptiveSessionPoolRelayModeExpandsOnce(t *testing.T) {
	targets := make(chan int, 2)
	ap := NewSessionPool(4, func(target int) error {
		targets <- target
		return nil
	})
	ap.OnModeDetected("direct")
	if ap.CurrentMode() != "direct" {
		t.Fatal("unexpected direct mode")
	}
	select {
	case <-targets:
		t.Fatal("expanded a direct session")
	default:
	}

	ap.OnModeDetected("relay")
	ap.OnModeDetected("relay") // a second detection must not expand again
	if ap.CurrentMode() != "relay" {
		t.Errorf("expected relay mode, got %s", ap.CurrentMode())
	}

	select {
	case target := <-targets:
		if target != 4 {
			t.Errorf("expected expand target 4, got %d", target)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for expandFn")
	}
	select {
	case <-targets:
		t.Fatal("expandFn was called twice")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestSessionSelectionAndRemoval(t *testing.T) {
	p := NewSessionPool(2, nil)
	if p.acquireSlot(0) != nil {
		t.Fatal("acquired empty pool")
	}
	for _, id := range []string{"A", "B"} {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		p.add(&session{id: id, ctx: ctx, cancel: cancel})
	}
	a, b := p.acquireSlot(0), p.acquireSlot(0)
	if a == b {
		t.Fatal("two active connections chose the same session")
	}
	a.active.Add(-1)
	if p.acquireSlot(0) != a {
		t.Fatal("expected less loaded session")
	}
	p.RemoveSession(a.id)
	if a.ctx.Err() == nil || b.ctx.Err() != nil || p.acquireSlot(0) != b || p.acquireSlot(a.slot) != nil || p.acquireSlot(b.slot) != b {
		t.Fatal("removal did not isolate the failed session")
	}
}

type measuredPeer struct {
	TCPPeer
	delay   time.Duration
	stalled bool
}

func (peer measuredPeer) PathQuality() (time.Duration, bool) { return peer.delay, peer.stalled }

func TestPoolUsesMeasuredDelayAndBackpressure(t *testing.T) {
	pool := NewSessionPool(2, nil)
	slow := &session{peer: measuredPeer{delay: 200 * time.Millisecond}}
	fast := &session{peer: measuredPeer{delay: 20 * time.Millisecond}}
	pool.add(slow)
	pool.add(fast)
	if pool.acquireSlot(0) != fast || pool.acquireSlot(0) != slow {
		t.Fatal("equally loaded paths should prefer lower delay, then balance active flows")
	}
	fast.peer = measuredPeer{delay: time.Millisecond, stalled: true}
	for range 2 {
		if pool.acquireSlot(0) != slow {
			t.Fatal("scheduled an automatic flow onto a stalled path")
		}
	}
	if pool.acquireSlot(fast.slot) != fast {
		t.Fatal("explicitly pinned flow changed paths")
	}
}

func TestPoolAvoidsRelativeLatencyOutlier(t *testing.T) {
	pool := NewSessionPool(4, nil)
	g1 := &session{id: "g1", peer: measuredPeer{delay: 180 * time.Millisecond}}
	g2 := &session{id: "g2", peer: measuredPeer{delay: 185 * time.Millisecond}}
	g3 := &session{id: "g3", peer: measuredPeer{delay: 190 * time.Millisecond}}
	bad := &session{id: "bad", peer: measuredPeer{delay: 450 * time.Millisecond}}
	for _, s := range []*session{g1, g2, g3, bad} {
		pool.add(s)
	}

	health := pool.SessionHealth()
	var badHealth *SessionHealth
	for i := range health {
		if health[i].ID == "bad" {
			badHealth = &health[i]
		} else if health[i].Degraded || health[i].Outlier {
			t.Fatalf("healthy slot %s flagged degraded: %+v", health[i].ID, health[i])
		}
	}
	if badHealth == nil || !badHealth.Outlier || !badHealth.Degraded {
		t.Fatalf("expected bad slot to be flagged outlier+degraded, got %+v", badHealth)
	}

	// Automatic scheduling must avoid the outlier even after healthy slots carry load.
	for range 9 {
		picked := pool.acquireSlot(0)
		if picked == bad {
			t.Fatal("automatic scheduler routed a flow onto the latency outlier slot")
		}
	}
	if pool.acquireSlot(bad.slot) != bad {
		t.Fatal("explicitly pinned slot must still route to the outlier slot")
	}
}

func TestPoolUniformLatenciesNotFlaggedOutlier(t *testing.T) {
	pool := NewSessionPool(3, nil)
	s1 := &session{id: "s1", peer: measuredPeer{delay: 180 * time.Millisecond}}
	s2 := &session{id: "s2", peer: measuredPeer{delay: 210 * time.Millisecond}}
	s3 := &session{id: "s3", peer: measuredPeer{delay: 240 * time.Millisecond}}
	for _, s := range []*session{s1, s2, s3} {
		pool.add(s)
	}
	for _, h := range pool.SessionHealth() {
		if h.Degraded || h.Outlier {
			t.Fatalf("uniform pool should not flag outlier: %+v", h)
		}
	}
	seen := make(map[string]bool)
	for range 3 {
		seen[pool.acquireSlot(0).id] = true
	}
	if len(seen) != 3 {
		t.Fatalf("expected balanced scheduling across all 3 sessions, saw %v", seen)
	}
}
