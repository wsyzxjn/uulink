package tunnel

import (
	"encoding/json"
	"testing"

	"github.com/wsyzxjn/uulink/pkg/auth"
)

func TestDatagramRulesRoundTrip(t *testing.T) {
	var mapping auth.PortMapping
	if err := json.Unmarshal([]byte(`{"protocol":"udp","session_slot":2,"range":"9000-9001:8000-8001"}`), &mapping); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(mapping)
	if err != nil {
		t.Fatal(err)
	}
	var saved auth.PortMapping
	if err := json.Unmarshal(data, &saved); err != nil || saved != mapping {
		t.Fatalf("mapping round trip: %+v, %v", saved, err)
	}
	rules, err := BuildRules([]auth.PortMapping{saved}, CLIMapping{Mapping: "udp/5353:53"})
	if err != nil || len(rules) != 3 || rules[1].Protocol != "udp" || rules[1].SessionSlot != 2 || rules[2].TargetPort != 53 || rules[2].Protocol != "udp" {
		t.Fatalf("expanded rules: %+v, %v", rules, err)
	}
	if _, err := BuildRules(nil, CLIMapping{Mapping: "sctp/2000:2001"}); err == nil {
		t.Fatal("accepted unsupported mapping protocol")
	}
}
