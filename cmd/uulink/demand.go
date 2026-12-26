package main

import (
	"time"

	"github.com/wsyzxjn/uulink/pkg/tunnel"
)

const idleRetireAfter = time.Minute

// The controller alone adjusts the room count. Keep one warm alternate
// until the tunnel has been quiet for a full minute. Retire at most one
// empty slot per reconciliation and never cross a pinned listener.
type poolDemand struct {
	policy       sessionPolicy
	lastActive   time.Time
	idleSince    map[string]time.Time
	growthTarget int
	growthDemand int
	growthRate   uint64
}

func (d *poolDemand) evaluate(now time.Time, paths []tunnel.SessionInfo, minimum int) (int, string) {
	if !d.policy.auto {
		return d.policy.target, ""
	}
	if d.lastActive.IsZero() {
		d.lastActive = now
	}
	idle := make(map[string]time.Time)
	bulk := 0
	var rate uint64
	hasPrimary := false
	pinnedReady := 0
	for _, path := range paths {
		rate += path.RateBps
		if path.Slot <= minimum {
			pinnedReady++
		}
		hasPrimary = hasPrimary || path.ID == "primary"
		if path.ActiveStreams > 0 || path.Busy {
			d.lastActive = now
			if path.Busy {
				bulk += max(1, int(path.ActiveStreams))
			}
		} else {
			start, ok := d.idleSince[path.ID]
			if !ok {
				start = now
			}
			idle[path.ID] = start
		}
	}
	d.idleSince = idle
	target := max(1, minimum)
	if !hasPrimary || now.Sub(d.lastActive) < idleRetireAfter {
		target = max(target, 2)
	}
	// Slots are allocated into the lowest gap. A surviving higher slot
	// does not satisfy a listener pinned to a lower one.
	if pinnedReady < minimum {
		target = max(target, len(paths)+min(minimum, d.policy.target)-pinnedReady)
	}
	// Evaluate a growth step only after all its rooms have joined.
	// A plateau applies to the demand that triggered that step.
	want := min(d.policy.target, bulk+1, 2*len(paths))
	if want <= len(paths) {
		d.growthTarget = 0
	} else if want > target {
		switch {
		case len(paths) < d.growthTarget:
			want = min(want, d.growthTarget)
		case d.growthTarget > 0 && bulk <= d.growthDemand && rate > 0 && rate <= d.growthRate:
			want = len(paths)
		default:
			d.growthTarget, d.growthDemand, d.growthRate = want, bulk, rate
		}
	}
	target = min(d.policy.target, max(target, want))
	var retire tunnel.SessionInfo
	if len(paths) > target {
		for _, path := range paths {
			since, ok := idle[path.ID]
			if ok && path.ID != "primary" && path.Slot > minimum && path.Slot > retire.Slot && now.Sub(since) >= idleRetireAfter {
				retire = path
			}
		}
	}
	return target, retire.ID
}
