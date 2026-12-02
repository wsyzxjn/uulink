package gvpb

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"testing"
)

// The original captured profile is a regression fixture, never a runtime template.
func TestConnectOptionsMatchesCompatibleCapture(t *testing.T) {
	const capture = "080110ffffffffffffffffff011a190802100620012a0608802810c01632003801408087a70e583c220c0878100218801e20f0102801220c0878100218801e20f0102803220c0878100118801e20f0102801220c0878100118801e20f0102803320808802810c01618783a0608802810c01640044a103030303030303030303030303030303050015a10080610021801200230023802400248016206342e33382e30"
	want, err := hex.DecodeString(capture)
	if err != nil {
		t.Fatal(err)
	}
	got := ConnectOptions("0000000000000000", "4.38.0", nil)
	if !bytes.Equal(got, want) {
		t.Fatalf("compatibility profile changed:\ngot  %x\nwant %x", got, want)
	}
}

func TestStructuredConnectOptionsUsesPerPeerIdentity(t *testing.T) {
	capability := mustHex(t, "08061003180320022801300238024003480150015801")
	encoded := ConnectOptions("long-device-id-beyond-sixteen-characters", "5.2.1", capability)
	if device, ok := pbBytesField(encoded, 9); !ok || string(device) != "long-device-id-beyond-sixteen-characters" {
		t.Fatal("device identity not encoded")
	}
	if version, ok := pbBytesField(encoded, 12); !ok || string(version) != "5.2.1" {
		t.Fatal("version not encoded")
	}
	if cap, ok := pbBytesField(encoded, 11); !ok || !bytes.Equal(cap, capability) {
		t.Fatal("capability not encoded")
	}
	other := ConnectOptions("another-device", "5.2.2", nil)
	if bytes.Contains(other, capability) {
		t.Fatal("capability override leaked into another peer")
	}
}

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestControlEchoUsesRemoteSequenceAndFlags(t *testing.T) {
	input := mustHex(t, "08291a080801220410f20101")
	got := ControlEcho(input, 3, 1234)
	want := mustHex(t, "080310d2091a140801120a7b22736571223a34317d220410f20101")
	if !bytes.Equal(got, want) || ControlEcho(ControlHandshake(1, 1234, nil), 3, 1234) != nil {
		t.Fatalf("control echo %x, want %x", got, want)
	}
}

func pbBytesField(data []byte, want uint64) ([]byte, bool) {
	pos := 0
	for pos < len(data) {
		tag, n := binary.Uvarint(data[pos:])
		if n <= 0 {
			return nil, false
		}
		pos += n
		fieldNum := tag >> 3
		wireType := tag & 7
		switch wireType {
		case 0:
			_, n := binary.Uvarint(data[pos:])
			if n <= 0 {
				return nil, false
			}
			pos += n
		case 2:
			length, n := binary.Uvarint(data[pos:])
			if n <= 0 || length > uint64(len(data)-pos-n) {
				return nil, false
			}
			start := pos + n
			end := start + int(length)
			if fieldNum == want {
				return data[start:end], true
			}
			pos = end
		default:
			return nil, false
		}
	}
	return nil, false
}
