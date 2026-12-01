package main

import (
	"context"
	"testing"
	"time"
)

func TestSessionRepairKeepsHealthySession(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	set := newSessionSet(ctx)
	defer set.closeAll()
	healthy := &sessionRuntime{id: "healthy", done: make(chan struct{})}
	failed := &sessionRuntime{id: "failed", done: make(chan struct{})}
	set.add(healthy)
	set.add(failed)
	set.remove(failed.id)
	repaired := make(chan *sessionRuntime, 1)
	set.maintainSession(failed, func(context.Context) (*sessionRuntime, error) {
		rt := &sessionRuntime{id: "replacement", done: make(chan struct{})}
		repaired <- rt
		return rt, nil
	})
	select {
	case <-repaired:
	case <-time.After(time.Second):
		t.Fatal("failed session was not replaced")
	}
	select {
	case <-healthy.done:
		t.Fatal("repair closed a healthy session")
	case err := <-set.failed:
		t.Fatalf("repair failed the whole pool: %v", err)
	default:
	}
	cancel()
	set.closeAll()
	select {
	case <-healthy.done:
	default:
		t.Fatal("shutdown did not close the healthy session")
	}
}
