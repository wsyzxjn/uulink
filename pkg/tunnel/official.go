package tunnel

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/transport/v4/deadline"
	"github.com/wsyzxjn/uulink/pkg/proto/gvpb"
)

type mappingStreamID struct{ rule, stream string }

const officialStreamRange uint32 = 1 << 29

type officialMapping struct {
	tunnel     *Tunnel
	sender     func([]byte) error
	streams    sync.Map
	streamBase uint32
	nextStream atomic.Uint32
	seq        atomic.Uint64
	// peerAcks is set by the first DATA_ACK. UU Remote never sends one, so the
	// send window only applies to uulink peers.
	peerAcks atomic.Bool
}

type officialStream struct {
	id            mappingStreamID
	mapping       *officialMapping
	inbox         chan []byte
	queuedBytes   atomic.Int64
	unread        []byte
	readDeadline  *deadline.Deadline
	writeDeadline *deadline.Deadline
	window        chan struct{}
	ready         chan bool
	ctx           context.Context
	cancel        context.CancelFunc
	sentFIN       atomic.Bool
}

func (t *Tunnel) UseOfficialMapping(send func([]byte) error, controlling bool) func([]byte) {
	mapping := &officialMapping{tunnel: t, sender: send, streamBase: officialStreamRange}
	if !controlling {
		mapping.streamBase += officialStreamRange
	}
	t.official = mapping
	return mapping.receive
}

func (m *officialMapping) register(ctx context.Context, id mappingStreamID) *officialStream {
	ctx, cancel := context.WithCancel(ctx)
	stream := &officialStream{id: id, mapping: m, inbox: make(chan []byte, 4096), readDeadline: deadline.New(), writeDeadline: deadline.New(),
		window: make(chan struct{}, 128), ready: make(chan bool, 1), ctx: ctx, cancel: cancel}
	if _, exists := m.streams.LoadOrStore(id, stream); exists {
		cancel()
		return nil
	}
	return stream
}

func (m *officialMapping) forward(ctx context.Context, conn net.Conn, rule Rule) {
	defer conn.Close()
	streamID := m.streamBase + m.nextStream.Add(1)%officialStreamRange
	id := mappingStreamID{rule.ID, strconv.FormatUint(uint64(streamID), 10)}
	stream := m.register(ctx, id)
	if stream == nil {
		return
	}
	defer stream.close()
	if err := stream.send(gvpb.TypeConnect, gvpb.NewConnect(rule.TargetHost, rule.TargetPort)); err != nil {
		return
	}
	timer := time.NewTimer(time.Duration(m.tunnel.network.TransportTimeoutSeconds) * time.Second)
	defer timer.Stop()
	select {
	case ok := <-stream.ready:
		if !ok {
			return
		}
	case <-stream.ctx.Done():
		return
	case <-timer.C:
		_ = stream.finish()
		return
	}
	m.tunnel.bridge(stream.ctx, conn, stream)
	_ = stream.finish()
}

func (m *officialMapping) receive(raw []byte) {
	message, err := gvpb.DecodeMessage(raw)
	if err != nil || message.PortMappingFrame == nil {
		return
	}
	frame := message.PortMappingFrame
	if frame.SessionID != "1" || frame.RuleID == "" || frame.StreamID == "" {
		return
	}
	id := mappingStreamID{frame.RuleID, frame.StreamID}
	if frame.Type == gvpb.TypeConnect {
		var target struct {
			Host string `json:"target_host"`
			Port int    `json:"target_port"`
		}
		if err := json.Unmarshal(frame.Payload, &target); err != nil {
			_ = m.send(id, gvpb.TypeSynAck, []byte(`{"ok":false,"version":1}`))
			return
		}
		if stream := m.register(m.tunnel.ctx, id); stream != nil {
			go m.accept(stream, net.JoinHostPort(target.Host, strconv.Itoa(target.Port)))
		}
		return
	}
	entry, ok := m.streams.Load(id)
	if !ok {
		return
	}
	stream := entry.(*officialStream)
	switch frame.Type {
	case gvpb.TypeSynAck:
		var ack struct {
			OK bool `json:"ok"`
		}
		valid := json.Unmarshal(frame.Payload, &ack) == nil && ack.OK
		select {
		case stream.ready <- valid:
		default:
		}
	case gvpb.TypeData:
		if len(frame.Payload) == 0 {
			_ = stream.send(gvpb.TypeDataAck, nil)
			return
		}
		stream.enqueue(frame.Payload)
	case gvpb.TypeDataAck:
		m.peerAcks.Store(true)
		select {
		case <-stream.window:
		default:
		}
	case gvpb.TypeFin:
		stream.enqueue(nil)
	}
}

func (m *officialMapping) accept(stream *officialStream, target string) {
	defer stream.close()
	session := m.tunnel.pool.acquireSlot(1)
	if session == nil {
		return
	}
	defer session.active.Add(-1)
	conn, err := m.tunnel.dialTarget(stream.ctx, "tcp", target)
	if err != nil {
		_ = stream.send(gvpb.TypeSynAck, []byte(`{"ok":false,"version":1}`))
		return
	}
	defer conn.Close()
	if err := stream.send(gvpb.TypeSynAck, gvpb.NewSynAck()); err != nil {
		return
	}
	m.tunnel.bridge(stream.ctx, conn, stream)
	_ = stream.finish()
}

func (m *officialMapping) send(id mappingStreamID, kind gvpb.FrameType, payload []byte) error {
	message := gvpb.Message{Seq: strconv.FormatUint(m.seq.Add(1), 10), Timestamp: strconv.FormatInt(time.Now().Unix(), 10),
		PortMappingFrame: &gvpb.PortMappingFrame{SessionID: "1", RuleID: id.rule, StreamID: id.stream, Type: kind, Payload: payload}}
	raw, err := message.Encode()
	if err != nil {
		return err
	}
	return m.sender(raw)
}

func (s *officialStream) send(kind gvpb.FrameType, payload []byte) error {
	return s.mapping.send(s.id, kind, payload)
}

func (s *officialStream) finish() error {
	if s.sentFIN.Swap(true) {
		return nil
	}
	return s.send(gvpb.TypeFin, nil)
}

func (s *officialStream) close() {
	s.mapping.streams.Delete(s.id)
	s.cancel()
	s.readDeadline.Set(time.Time{})
	s.writeDeadline.Set(time.Time{})
}

func (s *officialStream) enqueue(payload []byte) {
	size := int64(len(payload))
	if s.queuedBytes.Add(size) <= 8<<20 {
		select {
		case s.inbox <- bytes.Clone(payload):
			return
		default:
		}
	}
	s.queuedBytes.Add(-size)
	s.cancel()
}

func (s *officialStream) ReadDataChannel(buf []byte) (int, bool, error) {
	if len(s.unread) == 0 {
		select {
		case s.unread = <-s.inbox:
			s.queuedBytes.Add(-int64(len(s.unread)))
		case <-s.ctx.Done():
			return 0, false, s.ctx.Err()
		case <-s.readDeadline.Done():
			return 0, false, os.ErrDeadlineExceeded
		}
	}
	size := copy(buf, s.unread)
	s.unread = s.unread[size:]
	return size, false, nil
}

func (s *officialStream) Write(buf []byte) (int, error) {
	if len(buf) == 0 {
		return 0, s.finish()
	}
	select {
	case <-s.ctx.Done():
		return 0, net.ErrClosed
	case <-s.writeDeadline.Done():
		return 0, os.ErrDeadlineExceeded
	default:
	}
	select {
	case s.window <- struct{}{}:
	default:
		if !s.mapping.peerAcks.Load() {
			break
		}
		select {
		case s.window <- struct{}{}:
		case <-s.ctx.Done():
			return 0, net.ErrClosed
		case <-s.writeDeadline.Done():
			return 0, os.ErrDeadlineExceeded
		}
	}
	if err := s.send(gvpb.TypeData, buf); err != nil {
		return 0, err
	}
	return len(buf), nil
}

func (s *officialStream) SetReadDeadline(at time.Time) error {
	s.readDeadline.Set(at)
	return nil
}

func (s *officialStream) SetWriteDeadline(at time.Time) error {
	s.writeDeadline.Set(at)
	return nil
}
