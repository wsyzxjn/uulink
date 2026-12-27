package main

import (
	"context"
	"sync"
	"time"

	"github.com/wsyzxjn/uulink/pkg/peer"
	"github.com/wsyzxjn/uulink/pkg/tunnel"
)

type telemetryContextKey struct{}

type sessionTelemetry struct {
	ID            string  `json:"id"`
	Slot          int     `json:"slot"`
	ActiveStreams int64   `json:"active_streams"`
	QueueMs       float64 `json:"queue_delay_ms,omitempty"`
	Busy          bool    `json:"busy,omitempty"`
	peer.ConnectionStats
}

type tunnelTelemetrySnapshot struct {
	PathMode       string             `json:"path_mode,omitempty"`
	RTTMs          float64            `json:"rtt_ms,omitempty"`
	SCTP           *peer.SCTPStats    `json:"sctp,omitempty"`
	SessionStats   []sessionTelemetry `json:"session_stats,omitempty"`
	ActiveSessions int                `json:"active_sessions"`
	SendLimit      uint64             `json:"bulk_send_limit_bytes_per_second,omitempty"`
	ActiveStreams  int                `json:"active_streams"`
	TotalStreams   uint64             `json:"total_streams"`
	UDPDropped     uint64             `json:"udp_ingress_dropped"`
	UDPMoves       uint64             `json:"udp_migrations"`
	BondPaths      int                `json:"bond_paths"`
	BondedStreams  int64              `json:"bonded_streams"`
	BytesSent      uint64             `json:"bytes_sent"`
	BytesReceived  uint64             `json:"bytes_received"`
	TxBps          uint64             `json:"tx_bps"`
	RxBps          uint64             `json:"rx_bps"`
	LocalAddr      string             `json:"local_addr,omitempty"`
	RemoteAddr     string             `json:"remote_addr,omitempty"`
}

type tunnelTelemetrySink struct {
	mu           sync.Mutex
	peer         *peer.Peer
	pool         *tunnel.SessionPool
	tun          *tunnel.Tunnel
	remoteRules  []tunnel.Rule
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

// Keep the latest validated document's rules for both CLI and API tunnels.
// The controller treats each resolved slice as immutable across retries.
func reportRemoteRules(ctx context.Context, rules []tunnel.Rule) {
	if sink, _ := ctx.Value(telemetryContextKey{}).(*tunnelTelemetrySink); sink != nil {
		sink.mu.Lock()
		sink.remoteRules = rules
		sink.mu.Unlock()
	}
}

func attachTelemetry(ctx context.Context, p *peer.Peer, pool *tunnel.SessionPool, tun *tunnel.Tunnel) func() {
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
	var primary peer.ConnectionStats
	var primaryInPool bool
	if pool != nil {
		out.SendLimit = pool.SendLimit()
		for _, info := range pool.Sessions() {
			item := sessionTelemetry{ID: info.ID, Slot: info.Slot, ActiveStreams: info.ActiveStreams, QueueMs: info.QueueDelay.Seconds() * 1000, Busy: info.Busy}
			if provider, ok := info.Peer.(interface{ ConnectionStats() peer.ConnectionStats }); ok {
				item.ConnectionStats = provider.ConnectionStats()
			}
			out.SessionStats = append(out.SessionStats, item)
			if p != nil && info.ID == "primary" {
				primary, primaryInPool = item.ConnectionStats, true
			}
		}
		out.ActiveSessions = len(out.SessionStats)
		if mode := pool.CurrentMode(); mode != "" && mode != "unavailable" {
			out.PathMode = mode
		}
		if !primaryInPool && len(out.SessionStats) > 0 {
			mode := out.SessionStats[0].Mode
			for _, item := range out.SessionStats[1:] {
				if item.Mode != mode {
					mode = "mixed"
					break
				}
			}
			out.PathMode = mode
		}
	}
	if p != nil {
		if !primaryInPool && len(out.SessionStats) > 0 {
			primary = out.SessionStats[0].ConnectionStats
		} else if pool == nil {
			primary = p.ConnectionStats()
		}
		if primaryInPool && primary.Mode != "" && primary.Mode != "unavailable" {
			out.PathMode = primary.Mode
		}
		out.RTTMs = primary.RTTMs
		out.SCTP = primary.SCTP
		out.LocalAddr = primary.LocalAddr
		out.RemoteAddr = primary.RemoteAddr
		out.BytesSent = primary.BytesSent
		out.BytesReceived = primary.BytesReceived
	}
	if tun != nil {
		ts := tun.Stats()
		out.ActiveStreams = ts.ActiveStreams
		out.TotalStreams = ts.TotalStreams
		out.UDPDropped = ts.UDPDropped
		out.UDPMoves = ts.UDPMoves
		out.BondedStreams, out.BondPaths = ts.BondedStreams, ts.BondPaths
		out.BytesSent = ts.BytesSent
		out.BytesReceived = ts.BytesReceived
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
