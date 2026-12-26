package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/wsyzxjn/uulink/pkg/settings"
	"github.com/wsyzxjn/uulink/pkg/tunnel"
)

type replySender func([]byte) error

func (f replySender) SendControl(data []byte) error { return f(data) }

func expansionReply(n *expandNegotiator, shares []expandShare) controlSender {
	return replySender(func(data []byte) error {
		request, _ := parseExpandMessage(data)
		reply, err := json.Marshal(&expandMessage{UULink: expandProtocolVersion, Type: expandTypeOffer, RequestID: request.RequestID, Shares: shares})
		if err == nil {
			n.handle(reply)
		}
		return err
	})
}

func TestNegotiatorDoesNotReuseCanceledReply(t *testing.T) {
	n := newExpandNegotiator()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var requestID string
	_, err := n.requestContext(ctx, replySender(func(data []byte) error {
		request, _ := parseExpandMessage(data)
		requestID = request.RequestID
		cancel()
		return nil
	}), 1)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled request returned %v", err)
	}
	late, _ := json.Marshal(&expandMessage{UULink: expandProtocolVersion, Type: expandTypeOffer, RequestID: requestID, Shares: []expandShare{{ID: "old", Code: "A"}}})
	n.handle(late)
	shares, err := n.request(expansionReply(n, []expandShare{{ID: "current", Code: "B"}}), 1)
	if err != nil || len(shares) != 1 || shares[0].ID != "current" {
		t.Fatalf("new request consumed stale reply: shares=%v err=%v", shares, err)
	}
}

// fakeSender records what the expansion exchange writes to the peer.
type fakeSender struct{ sent [][]byte }

func (f *fakeSender) SendControl(data []byte) error {
	f.sent = append(f.sent, append([]byte(nil), data...))
	return nil
}

func (f *fakeSender) last() *expandMessage {
	if len(f.sent) == 0 {
		return nil
	}
	var msg expandMessage
	if err := json.Unmarshal(f.sent[len(f.sent)-1], &msg); err != nil {
		return nil
	}
	return &msg
}

func TestParseExpandMessageRejectsForeignJSON(t *testing.T) {
	for _, payload := range []string{
		`{"type":"expand_request","sessions":3}`, // missing version key
		`{"uulink":99,"type":"expand_request"}`,  // unknown version
		`{"uulink":1}`,                           // no type
		``,
		`not json`,
	} {
		if _, ok := parseExpandMessage([]byte(payload)); ok {
			t.Fatalf("payload %q should not parse as a uulink message", payload)
		}
	}
}

func TestParseExpandMessageAcceptsOffer(t *testing.T) {
	msg, ok := parseExpandMessage([]byte(`{"uulink":1,"type":"expand_offer","shares":[{"id":"1","code":"A"}]}`))
	if !ok {
		t.Fatal("offer did not parse")
	}
	if msg.Type != expandTypeOffer || len(msg.Shares) != 1 || msg.Shares[0].ID != "1" {
		t.Fatalf("unexpected message: %+v", msg)
	}
}

func TestNegotiatorIgnoresUnrelatedPayloads(t *testing.T) {
	n := newExpandNegotiator()
	if n.handle([]byte(`{"uulink":1,"type":"expand_request","sessions":2}`)) {
		t.Fatal("the controller must not consume its own request type")
	}
	if n.handle([]byte("garbage")) {
		t.Fatal("garbage must not be consumed")
	}
	if !n.handle([]byte(`{"uulink":1,"type":"expand_offer","shares":[{"id":"7","code":"C"}]}`)) {
		t.Fatal("offer should be consumed")
	}
	select {
	case <-n.result:
		t.Fatal("unsolicited offer was queued")
	default:
	}
}

func TestNegotiatorDropsDuplicateOffers(t *testing.T) {
	n := newExpandNegotiator()
	shares, err := n.request(replySender(func(data []byte) error {
		if err := expansionReply(n, []expandShare{{ID: "1", Code: "A"}}).SendControl(data); err != nil {
			return err
		}
		return expansionReply(n, []expandShare{{ID: "2", Code: "B"}}).SendControl(data)
	}), 1)
	if err != nil || len(shares) != 1 || shares[0].ID != "1" {
		t.Fatalf("first reply not preserved: shares=%v err=%v", shares, err)
	}
}

func TestServeExpandRequestsMintsOnlyOnce(t *testing.T) {
	calls := 0
	sender := &fakeSender{}
	handler := serveExpandRequests(sender, 3, 1, func(extra int) ([]expandShare, error) {
		calls++
		return []expandShare{{ID: "1", Code: "A"}}, nil
	})
	// A reconnecting controller may ask twice; minting again would leak guest
	// devices, so only the first request is honoured.
	handler([]byte(`{"uulink":1,"type":"expand_request","sessions":2}`))
	handler([]byte(`{"uulink":1,"type":"expand_request","sessions":2}`))
	if calls != 1 {
		t.Fatalf("mint called %d times, want 1", calls)
	}
	if reply := sender.last(); reply == nil || reply.Type != expandTypeOffer || len(reply.Shares) != 1 {
		t.Fatalf("unexpected reply: %+v", reply)
	}
}

func TestServeExpandRequestsIgnoresNonRequests(t *testing.T) {
	handler := serveExpandRequests(&fakeSender{}, 3, 1, func(extra int) ([]expandShare, error) {
		t.Fatal("mint must not run for an unrelated payload")
		return nil, nil
	})
	handler([]byte(`{"uulink":1,"type":"expand_offer"}`))
	handler([]byte("garbage"))
}

func TestServeExpandRequestsClampsToLocalTarget(t *testing.T) {
	var got int
	handler := serveExpandRequests(&fakeSender{}, 2, 1, func(extra int) ([]expandShare, error) {
		got = extra
		return []expandShare{{ID: "1", Code: "A"}}, nil
	})
	handler([]byte(`{"uulink":1,"type":"expand_request","sessions":50}`))
	if got != 2 {
		t.Fatalf("extra = %d, want it clamped to the local target of 2", got)
	}
}

func TestServeExpandRequestsReportsSingleSessionConfig(t *testing.T) {
	sender := &fakeSender{}
	handler := serveExpandRequests(sender, 0, 1, func(extra int) ([]expandShare, error) {
		t.Fatal("a single-session endpoint must not mint rooms")
		return nil, nil
	})
	handler([]byte(`{"uulink":1,"type":"expand_request","sessions":3}`))
	reply := sender.last()
	if reply == nil || reply.Type != expandTypeError {
		t.Fatalf("want an error reply, got %+v", reply)
	}
}

func TestExpansionOfferValidation(t *testing.T) {
	for _, shares := range [][]expandShare{
		{{ID: "1", Code: "A"}, {ID: "2", Code: "B"}},
		{{ID: "", Code: "A"}},
		{{ID: "1", Code: ""}},
	} {
		n := newExpandNegotiator()
		if _, err := n.request(expansionReply(n, shares), 1); err == nil {
			t.Fatalf("accepted invalid offer: %+v", shares)
		}
	}
	n := newExpandNegotiator()
	if _, err := n.request(expansionReply(n, []expandShare{{ID: "1", Code: "A"}, {ID: "1", Code: "A"}}), 2); err == nil {
		t.Fatal("accepted duplicate rooms")
	}
}

func TestExpansionTotalSessionLimit(t *testing.T) {
	for _, tt := range []struct{ allowed, want int }{{15, 15}, {23, 23}, {100, maxExpandSessions}} {
		var got int
		handler := serveExpandRequests(&fakeSender{}, tt.allowed, 1, func(extra int) ([]expandShare, error) {
			got = extra
			return []expandShare{{ID: "1", Code: "A"}}, nil
		})
		handler([]byte(`{"uulink":1,"type":"expand_request","sessions":100}`))
		if got != tt.want {
			t.Fatalf("limit %d: got %d extra rooms, want %d", tt.allowed, got, tt.want)
		}
	}
}

func TestPoolHealthTrackerEviction(t *testing.T) {
	tr := newPoolHealthTracker()
	t0 := time.Date(2026, 12, 8, 6, 0, 0, 0, time.UTC)
	evictable := map[string]bool{"exp-1": true, "exp-2": true}

	// Warmup: even if exp-1 is degraded immediately, do not evict before 30s.
	for i := range 5 {
		now := t0.Add(time.Duration(i*5) * time.Second)
		v := tr.evaluate(now, []tunnel.SessionHealth{
			{ID: "primary", Slot: 1, Delay: 180 * time.Millisecond},
			{ID: "exp-1", Slot: 2, Delay: 450 * time.Millisecond, Degraded: true, Outlier: true},
		}, evictable)
		if v != nil {
			t.Fatalf("evicted during warmup at tick %d: %+v", i, v)
		}
	}

	// If ALL sessions are degraded (ISP blip), never evict.
	v := tr.evaluate(t0.Add(35*time.Second), []tunnel.SessionHealth{
		{ID: "primary", Slot: 1, Degraded: true, Stalled: true},
		{ID: "exp-1", Slot: 2, Degraded: true, Stalled: true},
	}, evictable)
	if v != nil {
		t.Fatalf("evicted when zero healthy sessions remain: %+v", v)
	}

	// Primary is never evicted even when degraded past threshold.
	trPrimary := newPoolHealthTracker()
	for i := range 15 {
		now := t0.Add(time.Duration(i*5) * time.Second)
		v := trPrimary.evaluate(now, []tunnel.SessionHealth{
			{ID: "primary", Slot: 1, Degraded: true, Stalled: true},
			{ID: "exp-1", Slot: 2, Delay: 180 * time.Millisecond},
		}, evictable)
		if v != nil {
			t.Fatalf("primary must never be evicted: %+v", v)
		}
	}

	// Idle degraded expansion slot is evicted once warmup & 6 ticks reached.
	v = tr.evaluate(t0.Add(40*time.Second), []tunnel.SessionHealth{
		{ID: "primary", Slot: 1, Delay: 180 * time.Millisecond},
		{ID: "exp-1", Slot: 2, Delay: 450 * time.Millisecond, Degraded: true, Outlier: true, ActiveStreams: 0},
		{ID: "exp-2", Slot: 3, Delay: 450 * time.Millisecond, Degraded: true, Outlier: true, ActiveStreams: 0},
	}, evictable)
	if v == nil || v.ID != "exp-1" {
		t.Fatalf("expected exp-1 to be evicted, got %+v", v)
	}

	// Cooldown prevents immediate second eviction.
	v = tr.evaluate(t0.Add(45*time.Second), []tunnel.SessionHealth{
		{ID: "primary", Slot: 1, Delay: 180 * time.Millisecond},
		{ID: "exp-2", Slot: 3, Delay: 450 * time.Millisecond, Degraded: true, Outlier: true, ActiveStreams: 0},
	}, evictable)
	if v != nil {
		t.Fatalf("cooldown violated: evicted %+v", v)
	}

	// Busy degraded slot waits for 12 ticks (60s) instead of 6 ticks (30s).
	trBusy := newPoolHealthTracker()
	for i := range 11 {
		now := t0.Add(time.Duration(i*5) * time.Second)
		v := trBusy.evaluate(now, []tunnel.SessionHealth{
			{ID: "primary", Slot: 1, Delay: 180 * time.Millisecond},
			{ID: "exp-1", Slot: 2, Degraded: true, Stalled: true, ActiveStreams: 2},
		}, evictable)
		if v != nil {
			t.Fatalf("busy slot evicted prematurely at tick %d: %+v", i, v)
		}
	}
	v = trBusy.evaluate(t0.Add(55*time.Second), []tunnel.SessionHealth{
		{ID: "primary", Slot: 1, Delay: 180 * time.Millisecond},
		{ID: "exp-1", Slot: 2, Degraded: true, Stalled: true, ActiveStreams: 2},
	}, evictable)
	if v == nil || v.ID != "exp-1" {
		t.Fatalf("expected busy degraded slot to be evicted at 12th tick, got %+v", v)
	}
}

type repairPeer struct {
	measuredPeer
	controlSender
	ready chan struct{}
}

func (p *repairPeer) ControlReady() <-chan struct{} { return p.ready }

func TestExpansionRepairRotatesControlAndRespectsRemotePolicy(t *testing.T) {
	n := newExpandNegotiator()
	pool := tunnel.NewSessionPool(4, nil)
	tun, err := tunnel.NewTunnelWithSettings(nil, pool, settings.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	defer tun.Stop()
	ready := make(chan struct{})
	close(ready)
	for _, id := range []string{"primary", "secondary"} {
		tun.AddSession(id, &repairPeer{controlSender: replySender(func([]byte) error { return errors.New("closed channel") }), ready: ready})
	}
	deliver := replySender(func(raw []byte) error { n.handle(raw); return nil })
	handler := serveExpandRequests(deliver, 3, 2, func(i int) ([]expandShare, error) { return []expandShare{{ID: "replacement", Code: "code"}}, nil })
	tun.AddSession("third", &repairPeer{controlSender: replySender(func(raw []byte) error { handler(raw); return nil }), ready: ready})
	for range 2 {
		if _, err := n.requestFromPool(t.Context(), pool, 1); err == nil {
			t.Fatal("expected a failed control send")
		}
	}
	got, err := n.requestFromPool(t.Context(), pool, 1)
	if err != nil || len(got) != 1 || n.limit != 4 || n.minimum != 2 || pool.SessionCount() != 3 {
		t.Fatalf("repair=%v min=%d cap=%d err=%v", got, n.minimum, n.limit, err)
	}
}
