package tunnel

import (
	"testing"
	"time"
)

type sampledPeer struct {
	measuredPeer
	tx, rx         uint64
	bondTx, bondRx uint64
	queue          time.Duration
}

func (p *sampledPeer) PathUsage() (uint64, uint64, uint64, uint64, time.Duration) {
	return p.tx, p.rx, p.bondTx, p.bondRx, p.queue
}

func TestBondTrafficDoesNotReviveOrdinaryQueuePressure(t *testing.T) {
	p := NewSessionPool(2, nil)
	peers := []*sampledPeer{{queue: 40 * time.Millisecond}, {queue: 50 * time.Millisecond}}
	for _, peer := range peers {
		p.add(&session{peer: peer})
	}
	for range idleSamples {
		for _, peer := range peers {
			peer.bondTx += bulkBytes
		}
		p.sample(samplePeriod)
		if p.SendLimit() != 0 {
			t.Fatal("striping a single bonded connection activated the shared budget")
		}
	}
	for _, path := range p.Sessions() {
		if !path.Busy || path.RateBps == 0 || path.QueueDelay != 0 {
			t.Fatalf("incorrect bonded activity: %+v", path)
		}
	}
	for range 2 {
		for _, peer := range peers {
			peer.bondTx += bulkBytes
			peer.tx += bulkBytes
		}
		p.sample(samplePeriod)
	}
	if got := p.SendLimit(); got <= uint64(2*bulkBytes*time.Second/samplePeriod) {
		t.Fatalf("mixed traffic budget omitted the bonded connection: %d", got)
	}
}

func TestPoolPrefersIdleSocketsToQueuedTransfer(t *testing.T) {
	p := NewSessionPool(2, nil)
	idle, busy := &sampledPeer{}, &sampledPeer{}
	a, b := &session{id: "idle", peer: idle}, &session{id: "busy", peer: busy}
	p.add(a)
	p.add(b)
	a.active.Store(12)
	b.active.Store(1)
	for range idleSamples {
		busy.rx += 512 << 10
		p.sample(samplePeriod)
	}
	if p.acquireSlot(0) != a {
		t.Fatal("idle connections counted as downloads")
	}
	a.active.Store(0)
	b.active.Store(0)
	idle.queue = 50 * time.Millisecond
	p.sample(samplePeriod)
	if p.acquireSlot(0) != b {
		t.Fatal("ignored queue delay on equally active paths")
	}
	if p.RemoveIdleSession(b.id) {
		t.Fatal("retired a busy path")
	}
}

func TestPoolForgetsIdleQueueBeforeNewReservations(t *testing.T) {
	pool := NewSessionPool(4, nil)
	for i := range 4 {
		peer := &sampledPeer{tx: bulkBytes}
		peer.delay = time.Duration(150+i) * time.Millisecond
		peer.queue = time.Duration(i) * queueThreshold
		pool.add(&session{peer: peer})
	}
	// QUIC keeps reporting the last smoothed RTT until new data is ACKed.
	// Small keepalives should not keep a past transfer's penalty alive.
	pool.sample(samplePeriod)
	if pool.Sessions()[3].QueueDelay == 0 {
		t.Fatal("a busy path lost its queue estimate")
	}
	for range idleSamples {
		for _, s := range pool.sessions {
			s.peer.(*sampledPeer).tx += 64
		}
		pool.sample(samplePeriod)
	}
	for _, info := range pool.Sessions() {
		if info.Busy || info.QueueDelay != 0 || info.RateBps != 0 {
			t.Fatalf("idle path still has a load penalty: %+v", info)
		}
	}
	for range 4 {
		pool.acquireSlot(0)
	}
	for _, s := range pool.sessions {
		if got := s.active.Load(); got != 1 {
			t.Fatalf("slot %d received %d concurrent reservations", s.slot, got)
		}
	}
}

func TestBudgetRespondsOnlyToSustainedCommonPressure(t *testing.T) {
	p := NewSessionPool(4, nil)
	for range 5 {
		p.budget.update(3, 1, 2e6)
	}
	if p.SendLimit() != 0 {
		t.Fatal("one congested path throttled the pool")
	}
	p.budget.update(3, 3, 2e6)
	if p.SendLimit() != 0 {
		t.Fatal("a single sample throttled the pool")
	}
	p.budget.update(3, 3, 2e6)
	before := p.SendLimit()
	if before == 0 || before >= 2e6 {
		t.Fatal("no response to sustained concurrent pressure")
	}
	for range 6 {
		p.budget.update(3, 0, 2e6)
	}
	if p.SendLimit() <= before {
		t.Fatal("capacity was never probed again")
	}
	p.budget.update(1, 1, 2e6)
	if p.SendLimit() != 0 {
		t.Fatal("single transfer is still throttled")
	}
}

func TestBudgetRecoversWhenCapacityReturns(t *testing.T) {
	p := NewSessionPool(4, nil)
	const initial = 2e6
	for range 2 {
		p.budget.update(3, 3, initial)
	}
	first := p.SendLimit()
	if first == 0 {
		t.Fatal("expected a shared limit")
	}
	var previous uint64
	for range 10 * time.Second / samplePeriod {
		previous = p.SendLimit()
		// A backlogged application delivers up to the current limit.
		p.budget.update(3, 0, float64(previous))
	}
	if current := p.SendLimit(); current < first*5 {
		t.Fatalf("limit after ten clear seconds = %d, started at %d", current, first)
	}
	// A new queue must undo even the larger step within one sample.
	p.budget.update(3, 2, float64(p.SendLimit()))
	if got := p.SendLimit(); got == 0 || got > previous {
		t.Fatalf("renewed pressure left limit at %d, last clear rate %d", got, previous)
	}
}

func TestBudgetDoesNotAccelerateIntoRecurringQueue(t *testing.T) {
	p := NewSessionPool(4, nil)
	const capacity = 2e6
	for range 2 {
		p.budget.update(3, 3, capacity)
	}
	for range 30 * time.Second / samplePeriod {
		current := float64(p.SendLimit())
		if current == 0 || current > 1.05*capacity {
			t.Fatalf("large probe on saturated path: %.0f", current)
		}
		queued := 0
		if current > capacity {
			queued = 3
		}
		p.budget.update(3, queued, min(current, capacity))
	}
	// Non-binding caps must go away even when two writers remain.
	for range 3 {
		p.budget.update(2, 0, capacity/4)
	}
	if p.SendLimit() != 0 {
		t.Fatal("unused budget kept limiting writers")
	}
}

func TestBudgetForgetsTheOldRateAfterMultipleCuts(t *testing.T) {
	p := NewSessionPool(3, nil)
	for range 2 {
		p.budget.update(3, 3, 12e6)
	}
	// A capacity drop outlasts several backoffs. When the queue drains
	// there must be a way out of the much lower rate.
	for range 4 * time.Second / samplePeriod {
		p.budget.update(3, 3, 1.5e6)
	}
	trough := p.SendLimit()
	if trough == 0 || trough > 1.5e6 {
		t.Fatalf("expected a cut below the new capacity, got %d", trough)
	}
	for range 12 * time.Second / samplePeriod {
		p.budget.update(3, 0, float64(p.SendLimit()))
	}
	if got := p.SendLimit(); got < trough*5 {
		t.Fatalf("stale congestion rate blocked recovery: %d to %d", trough, got)
	}
}

func TestOneQueuedPathDoesNotHoldBackRecovery(t *testing.T) {
	p := NewSessionPool(4, nil)
	for range 2 {
		p.budget.update(3, 3, 2e6)
	}
	start := p.SendLimit()
	for range 10 * time.Second / samplePeriod {
		// One relay stays slow, but the other two can fill each increase.
		p.budget.update(3, 1, float64(p.SendLimit()))
	}
	if got := p.SendLimit(); got != 0 && got < start*5 {
		t.Fatalf("one path kept the pool near its old limit: %d to %d", start, got)
	}
}

func TestBudgetIgnoresBriefDeliveryGaps(t *testing.T) {
	p := NewSessionPool(4, nil)
	for range 2 {
		p.budget.update(3, 2, 4e6)
	}
	limit := p.SendLimit()
	for range 3 {
		// An ACK or pacing gap can temporarily depress the sample.
		p.budget.update(3, 0, 1e6)
		p.budget.update(3, 0, float64(limit))
		if p.SendLimit() == 0 {
			t.Fatal("a single low sample released the shared limit")
		}
	}
	for range 3 {
		p.budget.update(3, 0, 1e6)
	}
	if p.SendLimit() != 0 {
		t.Fatal("persistent slack should release the limit")
	}
}
