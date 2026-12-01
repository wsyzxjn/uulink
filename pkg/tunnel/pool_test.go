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
	if p.acquire() != nil {
		t.Fatal("acquired empty pool")
	}
	for _, id := range []string{"A", "B"} {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		p.sessions = append(p.sessions, &session{id: id, ctx: ctx, cancel: cancel})
	}
	a, b := p.acquire(), p.acquire()
	if a == b {
		t.Fatal("two active connections chose the same session")
	}
	a.active.Add(-1)
	if p.acquire() != a {
		t.Fatal("expected less loaded session")
	}
	p.RemoveSession(a.id)
	if a.ctx.Err() == nil || b.ctx.Err() != nil || p.acquire() != b {
		t.Fatal("removal did not isolate the failed session")
	}
}
