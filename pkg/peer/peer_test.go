package peer

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/wsyzxjn/uulink/pkg/signaling"
)

func TestControlledOfferFailureLeavesPeerReadyForNextOffer(t *testing.T) {
	p := &Peer{controlledReady: make(chan struct{}), statsDone: make(chan struct{})}
	close(p.controlledReady)

	emptyOffer, err := json.Marshal(map[string]any{
		"client_id": "controller-1",
		"data":      map[string]any{"type": "offer", "sdp": "", "app_control_id": "ac-1", "ice_id": "ice-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	p.handleControlledSOAC(&signaling.Event{Name: "soac", Args: []json.RawMessage{emptyOffer}})

	p.mu.Lock()
	pc := p.pc
	p.mu.Unlock()
	if pc != nil {
		t.Fatal("failed offer left a PeerConnection behind; later offers would be dropped as duplicates")
	}

	// A failed offer must not poison the connection with a stale, never-applied
	// remote description or with candidates that belonged to it.
	p.mu.Lock()
	remoteDescSet, pendingCandidates := p.remoteDescSet, len(p.pendingCandidates)
	p.mu.Unlock()
	if remoteDescSet || pendingCandidates != 0 {
		t.Fatalf("stale state after failed offer: remoteDescSet=%v pending=%d", remoteDescSet, pendingCandidates)
	}

	// An offer that is rejected before validation must not adopt the sender's
	// routing identity; that only happens once a valid offer is answered.
	if p.routingClientID != "" || p.appControlID != "" {
		t.Fatalf("invalid offer changed identity: routing=%q app_control=%q", p.routingClientID, p.appControlID)
	}
}

func TestControlErrorFormattingAndReasons(t *testing.T) {
	reasons := map[int]string{
		CodeControlSelf:                "control self",
		CodeControlAcquireLock:         "control acquire lock",
		CodeAlreadyControlled:          "already controlled",
		CodeControlDisconnected:        "control disconnected",
		CodeControlModifiedCount:       "control modified count",
		CodeControlAuthorizeDenied:     "control authorize denied",
		CodeMultiChannelDenied:         "multi channel denied",
		CodeInternationalConnectDenied: "international connect denied",
		999999:                         "",
	}
	for code, want := range reasons {
		if got := ControlErrorReason(code); got != want {
			t.Errorf("ControlErrorReason(%d) = %q, want %q", code, got, want)
		}
	}

	cases := []struct {
		name string
		err  ControlError
		want string
	}{
		{
			name: "known code without server message",
			err:  ControlError{Code: CodeInternationalConnectDenied},
			want: "control rejected, code 900006 (international connect denied)",
		},
		{
			name: "known code with server message",
			err:  ControlError{Code: CodeInternationalConnectDenied, Message: "SVIP required"},
			want: "control rejected, code 900006 (international connect denied): SVIP required",
		},
		{
			name: "known code with duplicate server message",
			err:  ControlError{Code: CodeAlreadyControlled, Message: " already controlled "},
			want: "control rejected, code 900001 (already controlled)",
		},
		{
			name: "unknown code with server message",
			err:  ControlError{Code: 900099, Message: "custom reason"},
			want: "control rejected, code 900099: custom reason",
		},
		{
			name: "unknown code without server message",
			err:  ControlError{Code: 900099},
			want: "control rejected, code 900099",
		},
	}
	for _, tc := range cases {
		if got := tc.err.Error(); got != tc.want {
			t.Errorf("%s: Error() = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestControlAckDataUnmarshalMsg(t *testing.T) {
	raw := []byte(`{"code":900006,"msg":"cross-border control denied"}`)
	var ack ControlAckData
	if err := json.Unmarshal(raw, &ack); err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	if ack.Code != CodeInternationalConnectDenied || ack.Msg != "cross-border control denied" {
		t.Fatalf("ack = %+v, want code=%d msg=%q", ack, CodeInternationalConnectDenied, "cross-border control denied")
	}
}

func TestEvaluateQUICQuality(t *testing.T) {
	// Healthy path with 1% loss: delay scaled by 1.1x, not stalled.
	delay, stalled := evaluateQUICQuality(QUICStats{SmoothedRTTMs: 200, MinRTTMs: 180, LossRate: 0.01}, PathProbeStats{})
	if stalled {
		t.Fatal("healthy 1% loss path should not be marked stalled")
	}
	if delay < 215*time.Millisecond || delay > 225*time.Millisecond {
		t.Fatalf("unexpected effective delay %s", delay)
	}

	// High loss (>= 8%) must mark stalled.
	delay, stalled = evaluateQUICQuality(QUICStats{SmoothedRTTMs: 200, MinRTTMs: 180, LossRate: 0.10}, PathProbeStats{})
	if !stalled || delay < 390*time.Millisecond {
		t.Fatalf("10%% loss should mark stalled with penalized delay, got delay=%s stalled=%v", delay, stalled)
	}

	// Extreme RTT bloat (>= 3x minRTT and +150ms) must mark stalled.
	_, stalled = evaluateQUICQuality(QUICStats{SmoothedRTTMs: 600, MinRTTMs: 180, LossRate: 0}, PathProbeStats{})
	if !stalled {
		t.Fatal("3.3x RTT bloat should mark stalled")
	}

	// Small absolute RTT jump (5ms -> 20ms) must NOT mark stalled.
	_, stalled = evaluateQUICQuality(QUICStats{SmoothedRTTMs: 20, MinRTTMs: 5, LossRate: 0}, PathProbeStats{})
	if stalled {
		t.Fatal("tiny absolute RTT jump on LAN should not mark stalled")
	}

	// Probe timeout rate >= 30% must mark stalled.
	_, stalled = evaluateQUICQuality(QUICStats{SmoothedRTTMs: 180, MinRTTMs: 170}, PathProbeStats{Samples: 5, Timeouts: 2})
	if !stalled {
		t.Fatal("40% path probe timeouts should mark stalled")
	}
}

func TestProbeRecoveryUsesRecentSamples(t *testing.T) {
	p := Peer{pathProbe: PathProbeStats{Samples: 10000, Timeouts: 100}, probeMisses: 0x1f}
	if !p.recentProbe().degraded() {
		t.Fatal("lifetime successes masked a recent outage")
	}
	p.probeMisses = 0
	p.pathProbe.Timeouts = 5000
	if p.recentProbe().degraded() {
		t.Fatal("historical timeouts kept a recovered path out of service")
	}
}
