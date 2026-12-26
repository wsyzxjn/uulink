package main

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/wsyzxjn/uulink/pkg/settings"
	"github.com/wsyzxjn/uulink/pkg/tunnel"
)

func TestOfficialModeUsesOneTCPSession(t *testing.T) {
	automatic := sessionPolicy{auto: true, target: 4}
	policy, err := automatic.forOfficialPeer([]tunnel.Rule{{Protocol: "tcp", SessionSlot: 1}})
	if err != nil || policy.auto || policy.target != 1 {
		t.Fatalf("single session: %+v, %v", policy, err)
	}
	for _, rule := range []tunnel.Rule{{Protocol: "udp"}, {SessionSlot: 2}} {
		if _, err := automatic.forOfficialPeer([]tunnel.Rule{rule}); err == nil {
			t.Fatalf("accepted unsupported official mapping: %+v", rule)
		}
	}
	if _, err := (sessionPolicy{target: 3}).forOfficialPeer(nil); err == nil {
		t.Fatal("accepted a fixed pool of three official sessions")
	}
}

func TestShareSlotsStartAndRetryIndependently(t *testing.T) {
	set := newSessionSet(context.Background(), false)
	defer set.closeAll()
	sender, receiver := net.Pipe()
	defer receiver.Close()
	_ = receiver.SetDeadline(time.Now().Add(5 * time.Second))
	healthy := &sessionRuntime{id: "healthy", done: make(chan struct{}), cleanup: func() { _ = sender.Close() }}
	var attempts int
	firstRead := make(chan struct{})
	repaired := make(chan struct{})
	set.startShareSlots([]shareEntry{{ID: "later"}, {ID: "healthy"}, {ID: "invalid"}},
		func(ctx context.Context, _ int, share shareEntry) (*sessionRuntime, error) {
			switch share.ID {
			case "later":
				attempts++
				if attempts == 1 {
					select {
					case <-firstRead:
						return nil, errors.New("temporary room failure")
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				close(repaired)
				return &sessionRuntime{id: "repaired", done: make(chan struct{})}, nil
			case "healthy":
				go func() {
					defer sender.Close()
					_, _ = io.WriteString(sender, "first ")
					select {
					case <-repaired:
						_, _ = io.WriteString(sender, "last")
					case <-set.ctx.Done():
					}
				}()
				return healthy, nil
			default:
				return nil, permanent(errors.New("invalid share"))
			}
		})
	first := make([]byte, len("first "))
	if _, err := io.ReadFull(receiver, first); err != nil || string(first) != "first " {
		t.Fatalf("initial download: %q, %v", first, err)
	}
	close(firstRead)
	if data, err := io.ReadAll(receiver); err != nil || string(data) != "last" {
		t.Fatalf("download across slot recovery: %q, %v", data, err)
	}
	select {
	case <-healthy.done:
		t.Fatal("healthy session closed")
	case err := <-set.failed:
		t.Fatalf("a single slot failed the pool: %v", err)
	default:
	}
}

func TestShareSlotsStopWhenAllFailuresArePermanent(t *testing.T) {
	set := newSessionSet(context.Background(), false)
	defer set.closeAll()
	set.startShareSlots([]shareEntry{{ID: "one"}, {ID: "two"}},
		func(context.Context, int, shareEntry) (*sessionRuntime, error) {
			return nil, permanent(errors.New("invalid code"))
		})
	select {
	case err := <-set.failed:
		if !isPermanentError(err) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("no usable shares, but pool did not report failure")
	}
}

func TestSessionRepairKeepsHealthySession(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	set := newSessionSet(ctx, false)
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
	}, set.fail)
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

func TestPrimaryLossPreservesSurvivorsUntilLastPathLeaves(t *testing.T) {
	pool := tunnel.NewSessionPool(3, nil)
	tun, err := tunnel.NewTunnelWithSettings(nil, pool, settings.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	defer tun.Stop()
	for _, id := range []string{"primary", "second", "third"} {
		tun.AddSession(id, &measuredPeer{})
	}
	paths := pool.Sessions()
	lost := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- survivePrimaryLoss(t.Context(), pool, func() { close(lost) }, errTransportLost)
	}()
	<-lost
	if paths[0].Context.Err() == nil || paths[1].Context.Err() != nil || paths[2].Context.Err() != nil {
		t.Fatal("primary loss did not isolate the failed path")
	}
	tun.AddSession("replacement", &measuredPeer{})
	pool.RemoveSession("second")
	pool.RemoveSession("third")
	if left := pool.Sessions(); len(left) != 1 || left[0].Slot != 1 || left[0].Context.Err() != nil {
		t.Fatalf("expected a live replacement in slot 1, got %+v", left)
	}
	pool.RemoveSession("replacement")
	select {
	case err := <-done:
		if !errors.Is(err, errTransportLost) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("did not return to room recovery")
	}
}
