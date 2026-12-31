package tunnel

import (
	"bytes"
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/pion/datachannel"
	"github.com/wsyzxjn/uulink/pkg/proto/gvpb"
	"github.com/wsyzxjn/uulink/pkg/settings"
)

type openingPeer struct {
	TCPPeer
	err     error
	calls   int
	channel datachannel.ReadWriteCloserDeadliner
}

func (p *openingPeer) OpenTCP(context.Context) (datachannel.ReadWriteCloserDeadliner, error) {
	p.calls++
	return p.channel, p.err
}

type failedTarget struct {
	net.Conn
	address string
}

func (c *failedTarget) WriteDataChannel(b []byte, _ bool) (int, error) {
	c.address = string(b)
	return len(b), io.ErrClosedPipe
}

func (c *failedTarget) ReadDataChannel([]byte) (int, bool, error) { return 0, false, io.EOF }

func TestAmbiguousTargetWriteIsNeverRetried(t *testing.T) {
	pool := NewSessionPool(2, nil)
	tun, err := NewTunnelWithSettings(nil, pool, settings.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	defer tun.Stop()
	wire, receiver := net.Pipe()
	defer receiver.Close()
	ch := &failedTarget{Conn: wire}
	alternate := &openingPeer{}
	pool.add(&session{ctx: t.Context(), peer: &openingPeer{channel: ch}})
	pool.add(&session{ctx: t.Context(), peer: alternate})
	client, c := net.Pipe()
	defer client.Close()
	tun.forward(pool.acquireSlot(1), c, Rule{TargetHost: "127.0.0.1", TargetPort: 18080})
	if ch.address != "127.0.0.1:18080" || alternate.calls != 0 {
		t.Fatalf("target=%q retries=%d", ch.address, alternate.calls)
	}
}

func TestTCPRetriesOnlyUnpinnedOpen(t *testing.T) {
	for _, pinned := range []bool{true, false} {
		pool := NewSessionPool(2, nil)
		tun, err := NewTunnelWithSettings(nil, pool, settings.Defaults())
		if err != nil {
			t.Fatal(err)
		}
		first, second := &openingPeer{err: io.ErrClosedPipe}, &openingPeer{}
		a, b := &session{peer: first, ctx: t.Context()}, &session{peer: second, ctx: t.Context()}
		pool.add(a)
		pool.add(b)
		used, _, err := tun.openTCP(pool.acquireSlot(1), pinned)
		used.active.Add(-1)
		tun.Stop()
		if first.calls != 1 || pinned && (err == nil || second.calls != 0 || used != a) || !pinned && (err != nil || second.calls != 1 || used != b) {
			t.Fatalf("pinned=%t: attempts=%d,%d error=%v", pinned, first.calls, second.calls, err)
		}
		if a.active.Load() != 0 || b.active.Load() != 0 {
			t.Fatal("leaked a stream reservation")
		}
	}
}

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

func TestOfficialFINClosesWholeStream(t *testing.T) {
	for _, remoteFIN := range []bool{true, false} {
		t.Run(map[bool]string{true: "remote", false: "local"}[remoteFIN], func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			tun, err := NewTunnelWithSettings([]Rule{{ID: "42"}}, NewSessionPool(1, nil), settings.Network{})
			if err != nil {
				t.Fatal(err)
			}
			defer tun.Stop()
			fins := make(chan struct{}, 1)
			receive := tun.UseOfficialMapping(func(raw []byte) error {
				message, err := gvpb.DecodeMessage(raw)
				if err == nil && message.PortMappingFrame.Type == gvpb.TypeFin {
					fins <- struct{}{}
				}
				return err
			}, true)
			stream := tun.official.register(t.Context(), mappingStreamID{rule: "42", stream: "1"})
			defer stream.close()
			app, err := net.Dial("tcp", listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer app.Close()
			conn, err := listener.Accept()
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() { tun.bridge(t.Context(), conn, stream); close(done) }()
			deliver := func(kind gvpb.FrameType, payload []byte) {
				message := gvpb.Message{PortMappingFrame: &gvpb.PortMappingFrame{SessionID: "1", RuleID: "42", StreamID: "1", Type: kind, Payload: payload}}
				raw, err := message.Encode()
				if err != nil {
					t.Error(err)
				}
				receive(raw)
			}
			want := ""
			if remoteFIN {
				want = "last bytes"
				deliver(gvpb.TypeData, []byte(want))
				deliver(gvpb.TypeFin, nil)
			} else if err := app.(*net.TCPConn).CloseWrite(); err != nil {
				t.Fatal(err)
			}
			_ = app.SetReadDeadline(time.Now().Add(5 * time.Second))
			got, err := io.ReadAll(app)
			if err != nil || string(got) != want {
				t.Fatalf("read %q before close, want %q: %v", got, want, err)
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("stream stayed half-open after FIN")
			}
			if !remoteFIN {
				select {
				case <-fins:
				default:
					t.Fatal("local EOF did not send FIN")
				}
			}
		})
	}
}

func TestOfficialWindowOnlyAppliesToAcknowledgingPeers(t *testing.T) {
	tun, err := NewTunnelWithSettings([]Rule{{ID: "42"}}, NewSessionPool(1, nil), settings.Network{})
	if err != nil {
		t.Fatal(err)
	}
	defer tun.Stop()
	receive := tun.UseOfficialMapping(func([]byte) error { return nil }, true)
	stream := tun.official.register(t.Context(), mappingStreamID{rule: "42", stream: "1"})
	defer stream.close()
	_ = stream.SetWriteDeadline(time.Now().Add(5 * time.Second))
	for frame := range 3 * cap(stream.window) {
		if _, err := stream.Write([]byte("x")); err != nil {
			t.Fatalf("frame %d stalled without DATA_ACK: %v", frame, err)
		}
	}
	raw, err := (&gvpb.Message{PortMappingFrame: &gvpb.PortMappingFrame{SessionID: "1", RuleID: "42", StreamID: "1", Type: gvpb.TypeDataAck}}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	receive(raw)
	_ = stream.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
	if _, err := stream.Write([]byte("x")); err != nil {
		t.Fatalf("DATA_ACK did not free one slot: %v", err)
	}
	if _, err := stream.Write([]byte("x")); err == nil {
		t.Fatal("window did not limit a peer that acknowledges DATA")
	}
}
