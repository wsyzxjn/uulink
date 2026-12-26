package main

import (
	"testing"
	"time"

	"github.com/wsyzxjn/uulink/pkg/tunnel"
)

func TestAutoPoolDemand(t *testing.T) {
	now := time.Unix(123, 0)
	paths := []tunnel.SessionInfo{{ID: "primary", Slot: 1}, {ID: "two", Slot: 2}, {ID: "three", Slot: 3}, {ID: "four", Slot: 4}}
	d := poolDemand{policy: sessionPolicy{auto: true, target: 4}}
	check := func(n, minimum, want int, drop string) {
		t.Helper()
		target, retire := d.evaluate(now, paths[:n], minimum)
		if target != want || retire != drop {
			t.Fatalf("target=%d retire=%q, want %d %q", target, retire, want, drop)
		}
	}
	check(1, 1, 2, "")
	paths[0].Busy = true
	paths[0].ActiveStreams = 4
	check(2, 1, 4, "")
	check(4, 1, 4, "")
	paths[0].Busy = false
	paths[0].ActiveStreams = 0
	paths[3].ActiveStreams = 1
	now = now.Add(idleRetireAfter)
	check(4, 3, 3, "")
	check(4, 1, 2, "three")
	paths[3].ActiveStreams = 0
	check(4, 1, 2, "three")
	now = now.Add(idleRetireAfter)
	check(4, 1, 1, "four")
	check(2, 2, 2, "")
	check(2, 999, 4, "")
	paths[0].ID = "new"
	check(2, 1, 2, "")
	d.policy.auto = false
	check(4, 1, 4, "")
}

func TestMissingPinRequiresReplacement(t *testing.T) {
	d := poolDemand{policy: sessionPolicy{auto: true, target: 3}}
	paths := []tunnel.SessionInfo{{ID: "primary", Slot: 1}, {ID: "third", Slot: 3}}
	if target, retire := d.evaluate(time.Now(), paths, 2); target != 3 || retire != "" {
		t.Fatalf("slot 2 missing, target=%d retire=%q", target, retire)
	}
}

func TestGrowthStopsWithoutAggregateGain(t *testing.T) {
	d := poolDemand{policy: sessionPolicy{auto: true, target: 12}}
	paths := []tunnel.SessionInfo{{ID: "primary", Slot: 1, Busy: true, ActiveStreams: 8, RateBps: 2000000}, {ID: "other", Slot: 2}}
	now := time.Now()
	if target, _ := d.evaluate(now, paths, 1); target != 4 {
		t.Fatalf("unexpected first step %d", target)
	}
	paths = append(paths, tunnel.SessionInfo{ID: "three", Slot: 3}, tunnel.SessionInfo{ID: "four", Slot: 4})
	if target, _ := d.evaluate(now, paths, 1); target != 4 {
		t.Fatalf("continued to grow without delivery gain: %d", target)
	}
	paths[1].RateBps = 1 << 20
	if target, _ := d.evaluate(now, paths, 1); target <= 4 {
		t.Fatalf("did not resume growth: %d", target)
	}
}

func TestPoolFinishesPartialStepBeforeCheckingThroughput(t *testing.T) {
	d := poolDemand{policy: sessionPolicy{auto: true, target: 8}}
	paths := []tunnel.SessionInfo{{ID: "primary", Slot: 1, Busy: true, ActiveStreams: 5, RateBps: 2000000},
		{ID: "two", Slot: 2}, {ID: "three", Slot: 3}, {ID: "four", Slot: 4}}
	now := time.Now()
	check := func(live, want int) {
		t.Helper()
		got, _ := d.evaluate(now, paths[:live], 1)
		if got != want {
			t.Fatalf("with %d sessions and %d streams got target %d, want %d", live, paths[0].ActiveStreams, got, want)
		}
	}
	check(2, 4)
	// Only one of the two requested rooms became available.
	check(3, 4)
	check(4, 4)
	paths[0].ActiveStreams++
	check(4, 7)
	// Falling demand should cancel the outstanding growth request.
	paths[0].ActiveStreams = 1
	check(4, 2)
	paths[0].ActiveStreams = 4
	check(4, 5)
}
