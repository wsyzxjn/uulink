//go:build uulink_quic

package peer

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/GridCastIO/quicquic-go"
	"github.com/pion/datachannel"
)

const (
	quicMuxALPN = "uulink-mux/1"
	quicTCPALPN = "uulink-tcp/1"

	quicStreamTypeTCP byte = 0x01
	quicStreamTypeUDP byte = 0x02

	quicUDPFlagSingle   byte = 0x00
	quicUDPFlagFragment byte = 0x01

	quicUDPSingleHeaderLen = 5 // flowID(4) + flags(1)
	quicUDPFragHeaderLen   = 9 // flowID(4) + flags(1) + msgID(2) + fragIdx(1) + fragCnt(1)

	defaultMaxQUICDatagram = 1192
	minMaxQUICDatagram     = 128
	quicUDPMaxFragments    = 64
	quicUDPInboxCap        = 256
	quicUDPReasmMaxEntries = 16
	quicUDPReasmTTL        = 500 * time.Millisecond
	quicUDPEarlyMaxFlows   = 16
	quicUDPEarlyMaxFrames  = 32
	quicUDPEarlyTTL        = 2 * time.Second
)

type earlyUDPQueue struct {
	createdAt time.Time
	frames    [][]byte
}

type udpReassemblyEntry struct {
	fragCnt   int
	received  int
	totalLen  int
	createdAt time.Time
	chunks    [][]byte
}

type udpReassembler struct {
	mu      sync.Mutex
	entries map[uint16]*udpReassemblyEntry
}

func (r *udpReassembler) add(now time.Time, msgID uint16, idx, cnt int, chunk []byte) ([]byte, bool) {
	if cnt < 2 || cnt > quicUDPMaxFragments || idx < 0 || idx >= cnt {
		return nil, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.entries == nil {
		r.entries = make(map[uint16]*udpReassemblyEntry)
	}
	for id, e := range r.entries {
		if now.Sub(e.createdAt) > quicUDPReasmTTL {
			delete(r.entries, id)
		}
	}
	entry := r.entries[msgID]
	if entry == nil || entry.fragCnt != cnt {
		if len(r.entries) >= quicUDPReasmMaxEntries {
			var oldestID uint16
			var oldestAt time.Time
			for id, e := range r.entries {
				if oldestAt.IsZero() || e.createdAt.Before(oldestAt) {
					oldestID = id
					oldestAt = e.createdAt
				}
			}
			delete(r.entries, oldestID)
		}
		entry = &udpReassemblyEntry{
			fragCnt:   cnt,
			createdAt: now,
			chunks:    make([][]byte, cnt),
		}
		r.entries[msgID] = entry
	}
	if entry.chunks[idx] == nil {
		cp := make([]byte, len(chunk))
		copy(cp, chunk)
		entry.chunks[idx] = cp
		entry.received++
		entry.totalLen += len(cp)
	}
	if entry.received < entry.fragCnt {
		return nil, false
	}
	delete(r.entries, msgID)
	out := make([]byte, 0, entry.totalLen)
	for _, c := range entry.chunks {
		out = append(out, c...)
	}
	return out, true
}

type quicUDPChannel struct {
	session *quicSession
	flowID  uint32
	ctrl    *quic.Stream
	msgSeq  atomic.Uint32

	inbox  chan []byte
	reasm  udpReassembler
	closed chan struct{}
	once   sync.Once

	deadlineMu    sync.Mutex
	readDeadline  time.Time
	writeDeadline time.Time
	deadlineWake  chan struct{}
}

func newQUICUDPChannel(s *quicSession, flowID uint32, ctrl *quic.Stream) *quicUDPChannel {
	return &quicUDPChannel{
		session:      s,
		flowID:       flowID,
		ctrl:         ctrl,
		inbox:        make(chan []byte, quicUDPInboxCap),
		closed:       make(chan struct{}),
		deadlineWake: make(chan struct{}),
	}
}

func (c *quicUDPChannel) deliver(payload []byte) {
	select {
	case <-c.closed:
		return
	default:
	}
	select {
	case c.inbox <- payload:
	default:
	}
}

func (c *quicUDPChannel) deliverFragment(msgID uint16, idx, cnt int, chunk []byte) {
	if msg, ok := c.reasm.add(time.Now(), msgID, idx, cnt, chunk); ok {
		c.deliver(msg)
	}
}

func (c *quicUDPChannel) closeLocal() {
	c.once.Do(func() {
		c.session.unregisterUDPFlow(c.flowID, c)
		close(c.closed)
		if c.ctrl != nil {
			c.ctrl.CancelRead(0)
			_ = c.ctrl.Close()
		}
	})
}

func (c *quicUDPChannel) Close() error {
	c.closeLocal()
	return nil
}

func (c *quicUDPChannel) SetReadDeadline(t time.Time) error {
	c.deadlineMu.Lock()
	c.readDeadline = t
	close(c.deadlineWake)
	c.deadlineWake = make(chan struct{})
	c.deadlineMu.Unlock()
	return nil
}

func (c *quicUDPChannel) SetWriteDeadline(t time.Time) error {
	c.deadlineMu.Lock()
	c.writeDeadline = t
	c.deadlineMu.Unlock()
	return nil
}

func (c *quicUDPChannel) Read(p []byte) (int, error) {
	for {
		c.deadlineMu.Lock()
		dl := c.readDeadline
		wake := c.deadlineWake
		c.deadlineMu.Unlock()

		var timer *time.Timer
		var timerCh <-chan time.Time
		if !dl.IsZero() {
			wait := time.Until(dl)
			if wait <= 0 {
				return 0, os.ErrDeadlineExceeded
			}
			timer = time.NewTimer(wait)
			timerCh = timer.C
		}

		select {
		case msg := <-c.inbox:
			if timer != nil {
				timer.Stop()
			}
			return copy(p, msg), nil
		case <-c.closed:
			if timer != nil {
				timer.Stop()
			}
			return 0, io.EOF
		case <-wake:
			if timer != nil {
				timer.Stop()
			}
		case <-timerCh:
			return 0, os.ErrDeadlineExceeded
		}
	}
}

func (c *quicUDPChannel) ReadDataChannel(p []byte) (int, bool, error) {
	n, err := c.Read(p)
	return n, false, err
}

func (c *quicUDPChannel) Write(p []byte) (int, error) {
	select {
	case <-c.closed:
		return 0, net.ErrClosed
	default:
	}
	c.deadlineMu.Lock()
	dl := c.writeDeadline
	c.deadlineMu.Unlock()
	if !dl.IsZero() && !time.Now().Before(dl) {
		return 0, os.ErrDeadlineExceeded
	}
	if err := c.session.sendUDPDatagram(c.flowID, &c.msgSeq, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *quicUDPChannel) WriteDataChannel(p []byte, _ bool) (int, error) {
	return c.Write(p)
}

func (s *quicSession) supportsUDP() bool {
	return s.muxed
}

func (s *quicSession) registerUDPFlow(flowID uint32, ch *quicUDPChannel) ([][]byte, bool) {
	s.udpMu.Lock()
	defer s.udpMu.Unlock()
	if _, exists := s.udpFlows[flowID]; exists {
		return nil, false
	}
	s.udpFlows[flowID] = ch
	var early [][]byte
	if q := s.earlyUDP[flowID]; q != nil {
		early = q.frames
		delete(s.earlyUDP, flowID)
	}
	return early, true
}

func (s *quicSession) stashEarlyUDP(flowID uint32, frame []byte) {
	now := time.Now()
	s.udpMu.Lock()
	defer s.udpMu.Unlock()
	if ch := s.udpFlows[flowID]; ch != nil {
		// Flow registered concurrently; deliver right away outside lock.
		s.udpMu.Unlock()
		s.dispatchUDPFrame(ch, frame)
		s.udpMu.Lock()
		return
	}
	if s.earlyUDP == nil {
		s.earlyUDP = make(map[uint32]*earlyUDPQueue)
	}
	for id, q := range s.earlyUDP {
		if now.Sub(q.createdAt) > quicUDPEarlyTTL {
			delete(s.earlyUDP, id)
		}
	}
	q := s.earlyUDP[flowID]
	if q == nil {
		if len(s.earlyUDP) >= quicUDPEarlyMaxFlows {
			return
		}
		q = &earlyUDPQueue{createdAt: now}
		s.earlyUDP[flowID] = q
	}
	if len(q.frames) < quicUDPEarlyMaxFrames {
		q.frames = append(q.frames, frame)
	}
}

func (s *quicSession) dispatchUDPFrame(ch *quicUDPChannel, frame []byte) {
	if len(frame) < quicUDPSingleHeaderLen {
		return
	}
	switch frame[4] {
	case quicUDPFlagSingle:
		ch.deliver(frame[quicUDPSingleHeaderLen:])
	case quicUDPFlagFragment:
		if len(frame) < quicUDPFragHeaderLen {
			return
		}
		msgID := binary.BigEndian.Uint16(frame[5:7])
		fragIdx := int(frame[7])
		fragCnt := int(frame[8])
		ch.deliverFragment(msgID, fragIdx, fragCnt, frame[quicUDPFragHeaderLen:])
	}
}

func (s *quicSession) unregisterUDPFlow(flowID uint32, ch *quicUDPChannel) {
	s.udpMu.Lock()
	if s.udpFlows[flowID] == ch {
		delete(s.udpFlows, flowID)
	}
	s.udpMu.Unlock()
}

func (s *quicSession) closeAllUDPFlows() {
	s.udpMu.Lock()
	flows := make([]*quicUDPChannel, 0, len(s.udpFlows))
	for _, ch := range s.udpFlows {
		flows = append(flows, ch)
	}
	clear(s.udpFlows)
	clear(s.earlyUDP)
	s.udpMu.Unlock()
	for _, ch := range flows {
		ch.closeLocal()
	}
}

func (s *quicSession) openUDP(ctx context.Context, target string) (datachannel.ReadWriteCloserDeadliner, error) {
	if !s.muxed {
		return nil, errors.New("QUIC datagram UDP not negotiated")
	}
	if len(target) == 0 || len(target) > 65535 {
		return nil, errors.New("invalid QUIC UDP target length")
	}
	stream, err := s.conn.OpenStreamSync(ctx)
	if err != nil {
		return nil, err
	}
	flowID := s.nextFlowID.Add(2)
	ch := newQUICUDPChannel(s, flowID, stream)
	s.registerUDPFlow(flowID, ch)

	header := make([]byte, 1+4+2+len(target))
	header[0] = quicStreamTypeUDP
	binary.BigEndian.PutUint32(header[1:5], flowID)
	binary.BigEndian.PutUint16(header[5:7], uint16(len(target)))
	copy(header[7:], target)
	if _, err := stream.Write(header); err != nil {
		ch.closeLocal()
		return nil, err
	}
	go watchUDPControlStream(stream, ch)
	return ch, nil
}

func watchUDPControlStream(stream *quic.Stream, ch *quicUDPChannel) {
	var b [1]byte
	_, _ = stream.Read(b[:])
	ch.closeLocal()
}

func (s *quicSession) acceptUDPStream(stream *quic.Stream, accept func(string, datachannel.ReadWriteCloserDeadliner)) {
	var header [6]byte
	if _, err := io.ReadFull(stream, header[:]); err != nil {
		stream.CancelRead(0)
		_ = stream.Close()
		return
	}
	flowID := binary.BigEndian.Uint32(header[0:4])
	targetLen := int(binary.BigEndian.Uint16(header[4:6]))
	if targetLen == 0 {
		stream.CancelRead(0)
		_ = stream.Close()
		return
	}
	targetBuf := make([]byte, targetLen)
	if _, err := io.ReadFull(stream, targetBuf); err != nil {
		stream.CancelRead(0)
		_ = stream.Close()
		return
	}
	ch := newQUICUDPChannel(s, flowID, stream)
	early, ok := s.registerUDPFlow(flowID, ch)
	if !ok {
		stream.CancelRead(0)
		_ = stream.Close()
		return
	}
	for _, frame := range early {
		s.dispatchUDPFrame(ch, frame)
	}
	go watchUDPControlStream(stream, ch)
	defer ch.Close()
	accept(string(targetBuf), ch)
}

func (s *quicSession) receiveDatagrams() {
	ctx := s.conn.Context()
	for {
		frame, err := s.conn.ReceiveDatagram(ctx)
		if err != nil {
			return
		}
		if len(frame) < quicUDPSingleHeaderLen {
			continue
		}
		flowID := binary.BigEndian.Uint32(frame[0:4])
		s.udpMu.RLock()
		ch := s.udpFlows[flowID]
		s.udpMu.RUnlock()
		if ch == nil {
			s.stashEarlyUDP(flowID, frame)
			continue
		}
		s.dispatchUDPFrame(ch, frame)
	}
}

func (s *quicSession) sendUDPDatagram(flowID uint32, msgSeq *atomic.Uint32, payload []byte) error {
	for range 2 {
		maxDgram := int(s.maxDatagram.Load())
		if maxDgram < minMaxQUICDatagram {
			maxDgram = minMaxQUICDatagram
		}
		if len(payload)+quicUDPSingleHeaderLen <= maxDgram {
			frame := make([]byte, quicUDPSingleHeaderLen+len(payload))
			binary.BigEndian.PutUint32(frame[0:4], flowID)
			frame[4] = quicUDPFlagSingle
			copy(frame[quicUDPSingleHeaderLen:], payload)
			err := s.conn.SendDatagram(frame)
			if err == nil {
				return nil
			}
			var tooLarge *quic.DatagramTooLargeError
			if errors.As(err, &tooLarge) && tooLarge.MaxDatagramPayloadSize >= minMaxQUICDatagram {
				s.clampMaxDatagram(int(tooLarge.MaxDatagramPayloadSize))
				continue
			}
			return err
		}

		chunkMax := maxDgram - quicUDPFragHeaderLen
		fragCnt := (len(payload) + chunkMax - 1) / chunkMax
		if fragCnt > quicUDPMaxFragments {
			return syscall.EMSGSIZE
		}
		msgID := uint16(msgSeq.Add(1))
		retry := false
		for i := range fragCnt {
			start := i * chunkMax
			end := min(start+chunkMax, len(payload))
			frame := make([]byte, quicUDPFragHeaderLen+(end-start))
			binary.BigEndian.PutUint32(frame[0:4], flowID)
			frame[4] = quicUDPFlagFragment
			binary.BigEndian.PutUint16(frame[5:7], msgID)
			frame[7] = byte(i)
			frame[8] = byte(fragCnt)
			copy(frame[quicUDPFragHeaderLen:], payload[start:end])
			err := s.conn.SendDatagram(frame)
			if err == nil {
				continue
			}
			var tooLarge *quic.DatagramTooLargeError
			if errors.As(err, &tooLarge) && tooLarge.MaxDatagramPayloadSize >= minMaxQUICDatagram && i == 0 {
				s.clampMaxDatagram(int(tooLarge.MaxDatagramPayloadSize))
				retry = true
				break
			}
			return err
		}
		if !retry {
			return nil
		}
	}
	return syscall.EMSGSIZE
}

func (s *quicSession) clampMaxDatagram(limit int) {
	for {
		cur := int(s.maxDatagram.Load())
		if limit >= cur {
			return
		}
		if s.maxDatagram.CompareAndSwap(int32(cur), int32(limit)) {
			return
		}
	}
}
