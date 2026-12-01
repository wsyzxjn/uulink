package peer

import (
	"testing"

	"github.com/pion/webrtc/v4"
)

func TestICEDiagnosisSeparatesPolicyAndFailedChecks(t *testing.T) {
	report := webrtc.StatsReport{
		"host":     webrtc.ICECandidateStats{CandidateType: webrtc.ICECandidateTypeHost},
		"public":   webrtc.ICECandidateStats{CandidateType: webrtc.ICECandidateTypeSrflx},
		"relay":    webrtc.ICECandidateStats{CandidateType: webrtc.ICECandidateTypeRelay},
		"checked":  webrtc.ICECandidatePairStats{LocalCandidateID: "host", RemoteCandidateID: "public", State: webrtc.StatsICECandidatePairStateFailed},
		"selected": webrtc.ICECandidatePairStats{LocalCandidateID: "relay", RemoteCandidateID: "public", State: webrtc.StatsICECandidatePairStateSucceeded},
	}
	for _, test := range []struct {
		forced bool
		policy TransportMode
		reason string
	}{{true, TransportAuto, "server_requires_relay"}, {false, TransportRelay, "local_relay_policy"}, {false, TransportAuto, "direct_checks_failed"}} {
		var diag ICEDiagnostics
		diag.diagnose(report, "relay", test.policy, test.forced)
		if diag.Route != test.reason || diag.DirectFailed != 1 || diag.DirectPairs != 1 || diag.DirectSucceeded != 0 {
			t.Fatalf("want %s with one failed direct pair, got %+v", test.reason, diag)
		}
	}
}
