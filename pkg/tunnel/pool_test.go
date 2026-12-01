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
	if pool.acquireSlot(0) != slow || pool.acquireSlot(0) != slow {
		t.Fatal("scheduled an automatic flow onto a stalled path")
	}
	if pool.acquireSlot(fast.slot) != fast {
		t.Fatal("explicitly pinned flow changed paths")
	}
}
