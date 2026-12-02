//go:build experiments

package main

import (
	"bytes"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestMixKCPRequiresCompleteExplicitDatagram(t *testing.T) {
	path := filepath.Join(t.TempDir(), "frame.bin")
	for _, data := range [][]byte{nil, make([]byte, 17), make([]byte, 65508)} {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readMixKCPFrame(path); err == nil {
			t.Fatalf("accepted %d-byte datagram", len(data))
		}
	}
	want := bytes.Repeat([]byte{0x91}, 33)
	if err := os.WriteFile(path, want, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := readMixKCPFrame(path)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("datagram changed: %x, err=%v", got, err)
	}
}

func TestInspectCapturedPortMappingAndExperimentalHeaders(t *testing.T) {
	frame, err := hex.DecodeString("080710a5e7d1d406da010f080110cafcd3c08cc6960318012001")
	if err != nil {
		t.Fatal(err)
	}
	info, err := inspectFrame("auto", frame)
	if err != nil || info["format"] != "portmap" || info["rule_id"] != "1788015422013002" {
		t.Fatalf("official frame: %v %v", info, err)
	}
	opaque := bytes.Repeat([]byte{0xff}, 40)
	if _, err := inspectFrame("auto", opaque); err == nil {
		t.Fatal("identified opaque data without a signature")
	}
	info, err = inspectFrame("mixkcp", opaque)
	if err != nil || info["validation"] != "structural_only" || info["payload_bytes"] != 22 {
		t.Fatalf("explicit structural decode: %v %v", info, err)
	}
}

func TestInspectOfficialKCPOutput(t *testing.T) {
	push, err := hex.DecodeString("50434b0256330200510000010d5200000000000000000000150000006aebfa149c8736430ab3fddea30ff5d61b01000100")
	if err != nil {
		t.Fatal(err)
	}
	acks, err := hex.DecodeString("50434b02563302005200fd001752000001000000040000000000000050434b02563302005200fd001752000002000000040000000000000050434b02563302005200fd0017520000030000000400000000000000")
	if err != nil {
		t.Fatal(err)
	}
	info, err := inspectFrame("auto", push)
	if err != nil || info["conv"] != uint32(0x23356) || info["version"] != byte(2) {
		t.Fatalf("PCK v2 header: %v, %v", info, err)
	}
	want := pckSegment{Command: "PUSH", Window: 256, Timestamp: 21005, PayloadBytes: 21}
	if segments := info["segments"].([]pckSegment); len(segments) != 1 || segments[0] != want {
		t.Fatalf("PUSH: %+v", segments)
	}
	retransmit, err := hex.DecodeString("50434b025633020055000001b004000000000000000000000c000000ddd7a592162aae8df6d94e29")
	if err != nil {
		t.Fatal(err)
	}
	retry, err := inspectPCKSegments(retransmit)
	want = pckSegment{Command: "PUSH_RETRANSMIT", Window: 256, Timestamp: 1200, PayloadBytes: 12}
	if err != nil || len(retry) != 1 || retry[0] != want {
		t.Fatalf("retransmitted PUSH: %+v, %v", retry, err)
	}
	segments, err := inspectPCKSegments(acks)
	if err != nil || len(segments) != 3 {
		t.Fatalf("compound ACK: %+v, %v", segments, err)
	}
	for index, segment := range segments {
		want = pckSegment{Command: "ACK", Window: 253, Timestamp: 21015, Sequence: uint32(index + 1), Unacked: 4}
		if segment != want {
			t.Fatalf("ACK %d: %+v, want %+v", index, segment, want)
		}
	}
	otherConversation := bytes.Clone(acks)
	otherConversation[28+4]++
	for _, invalid := range [][]byte{nil, push[:len(push)-1], acks[:len(acks)-1], otherConversation} {
		if _, err := inspectFrame("pck", invalid); err == nil {
			t.Fatalf("accepted invalid datagram of %d bytes", len(invalid))
		}
	}
}
