package tunnel

import (
	"bytes"
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/wsyzxjn/uulink/pkg/proto/gvpb"
	"github.com/wsyzxjn/uulink/pkg/settings"
)

func TestTunnelRejectsStartAfterStop(t *testing.T) {
	tun, err := NewTunnelWithSettings([]Rule{{ID: "1"}}, NewSessionPool(1, nil), settings.Network{})
	if err != nil {
		t.Fatal(err)
	}
	tun.Stop()
	if err := tun.Start(); err == nil {
		t.Fatal("opened listener on stopped tunnel")
	}
}

func TestOfficialLargeDataFrameGetsOneAckAfterDelivery(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	acks := make(chan gvpb.FrameType, 4)
	tun := &Tunnel{}
	receive := tun.UseOfficialMapping(func(raw []byte) error {
		message, err := gvpb.DecodeMessage(raw)
		if err == nil {
			acks <- message.PortMappingFrame.Type
		}
		return err
	}, true)
	stream := tun.official.register(ctx, mappingStreamID{rule: "42", stream: "1"})
	defer stream.close()
	payload := bytes.Repeat([]byte("official frame"), 6000)
	message := gvpb.Message{PortMappingFrame: &gvpb.PortMappingFrame{
		SessionID: "1", RuleID: "42", StreamID: "1", Type: gvpb.TypeData, Payload: payload,
	}}
	raw, err := message.Encode()
	if err != nil {
		t.Fatal(err)
	}
	receive(raw)
	clear(raw)
	writer, reader := net.Pipe()
	defer writer.Close()
	defer reader.Close()
	end, _ := ctx.Deadline()
	_ = reader.SetReadDeadline(end)
	done := make(chan error, 1)
	go func() { done <- tun.receiveTCP(writer, stream, nil, func() {}) }()
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(reader, got); err != nil || !bytes.Equal(payload, got) {
		t.Fatalf("large FILE payload mismatch, read error: %v", err)
	}
	select {
	case ack := <-acks:
		if ack != gvpb.TypeDataAck {
			t.Fatalf("unexpected reply: %s", ack)
		}
	case <-ctx.Done():
		t.Fatal("missing DATA_ACK")
	}
	cancel()
	<-done
	if len(acks) != 0 {
		t.Fatalf("one DATA frame produced %d additional ACKs", len(acks))
	}
}
