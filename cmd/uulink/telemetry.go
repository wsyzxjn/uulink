package main

import (
	"context"
	"sync"
	"time"

	"github.com/wsyzxjn/uulink/pkg/peer"
	"github.com/wsyzxjn/uulink/pkg/tunnel"
)

type telemetryContextKey struct{}

type tunnelTelemetrySnapshot struct {
	PathMode       string  `json:"path_mode,omitempty"`
	RTTMs          float64 `json:"rtt_ms,omitempty"`
	ActiveSessions int     `json:"active_sessions"`
	ActiveStreams  int     `json:"active_streams"`
	TotalStreams   uint64  `json:"total_streams"`
	BytesSent      uint64  `json:"bytes_sent"`
	BytesReceived  uint64  `json:"bytes_received"`
	TxBps          uint64  `json:"tx_bps"`
	RxBps          uint64  `json:"rx_bps"`
	LocalAddr      string  `json:"local_addr,omitempty"`
	RemoteAddr     string  `json:"remote_addr,omitempty"`
}

type tunnelTelemetrySink struct {
	mu           sync.Mutex
	peer         *peer.Peer
	pool         *tunnel.AdaptiveSessionPool
	tun          *tunnel.Tunnel
	lastSampleAt time.Time
	lastSent     uint64
	lastRecv     uint64
	lastTxBps    uint64
	lastRxBps    uint64
}

func withTelemetrySink(ctx context.Context, sink *tunnelTelemetrySink) context.Context {
	if sink == nil {
		return ctx
	}
	return context.WithValue(ctx, telemetryContextKey{}, sink)
}

func attachTelemetry(ctx context.Context, p *peer.Peer, pool *tunnel.AdaptiveSessionPool, tun *tunnel.Tunnel) func() {
	sink, ok := ctx.Value(telemetryContextKey{}).(*tunnelTelemetrySink)
	if !ok || sink == nil {
		return func() {}
	}
	sink.mu.Lock()
	sink.peer = p
	sink.pool = pool
	sink.tun = tun
	sink.lastSampleAt = time.Now()
	sink.lastSent = 0
	sink.lastRecv = 0
	sink.lastTxBps = 0
	sink.lastRxBps = 0
	sink.mu.Unlock()

	return func() {
		sink.mu.Lock()
		if sink.peer == p {
			sink.peer = nil
		}
		if sink.pool == pool {
			sink.pool = nil
		}
		if sink.tun == tun {
			sink.tun = nil
		}
		sink.lastTxBps = 0
		sink.lastRxBps = 0
		sink.mu.Unlock()
	}
}

func (s *tunnelTelemetrySink) snapshot() tunnelTelemetrySnapshot {
	if s == nil {
		return tunnelTelemetrySnapshot{}
	}
	s.mu.Lock()
	p := s.peer
	pool := s.pool
	tun := s.tun
	s.mu.Unlock()

	var out tunnelTelemetrySnapshot
	if pool != nil {
		out.ActiveSessions = pool.Pool().SessionCount()
		if mode := pool.CurrentMode(); mode != "" && mode != "unavailable" {
			out.PathMode = mode
		}
	}
	if p != nil {
		ps := p.ConnectionStats()
		if ps.Mode != "" && ps.Mode != "unavailable" {
			out.PathMode = ps.Mode
		}
		out.RTTMs = ps.RTTMs
		out.LocalAddr = ps.LocalAddr
		out.RemoteAddr = ps.RemoteAddr
		out.BytesSent = ps.BytesSent
		out.BytesReceived = ps.BytesReceived
	}
	if tun != nil {
		ts := tun.Stats()
		out.ActiveStreams = ts.ActiveStreams
		out.TotalStreams = ts.TotalStreams
		if ts.BytesSent > 0 || ts.BytesReceived > 0 {
			out.BytesSent = ts.BytesSent
			out.BytesReceived = ts.BytesReceived
		}
	}

	now := time.Now()
	s.mu.Lock()
	if !s.lastSampleAt.IsZero() {
		dt := now.Sub(s.lastSampleAt).Seconds()
		if dt >= 0.4 {
			if out.BytesSent >= s.lastSent {
				s.lastTxBps = uint64(float64(out.BytesSent-s.lastSent) / dt)
			} else {
				s.lastTxBps = 0
			}
			if out.BytesReceived >= s.lastRecv {
				s.lastRxBps = uint64(float64(out.BytesReceived-s.lastRecv) / dt)
			} else {
				s.lastRxBps = 0
			}
			s.lastSampleAt = now
			s.lastSent = out.BytesSent
			s.lastRecv = out.BytesReceived
		}
	} else {
		s.lastSampleAt = now
		s.lastSent = out.BytesSent
		s.lastRecv = out.BytesReceived
	}
	out.TxBps = s.lastTxBps
	out.RxBps = s.lastRxBps
	s.mu.Unlock()

	return out
}
