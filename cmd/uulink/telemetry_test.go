package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pion/datachannel"
	"github.com/wsyzxjn/uulink/pkg/peer"
	"github.com/wsyzxjn/uulink/pkg/settings"
	"github.com/wsyzxjn/uulink/pkg/tunnel"
)

type measuredPeer struct {
	tunnel.TCPPeer
	stats peer.ConnectionStats
}

func (*measuredPeer) OnTCP(func(datachannel.ReadWriteCloserDeadliner)) {}

func (p *measuredPeer) ConnectionStats() peer.ConnectionStats { return p.stats }

func TestAPIListsIndividualSessionsAndKeepsAppByteTotals(t *testing.T) {
	pool := tunnel.NewSessionPool(2, nil)
	tun, err := tunnel.NewTunnelWithSettings(nil, pool, settings.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	defer tun.Stop()
	sink := &tunnelTelemetrySink{}
	ctx := withTelemetrySink(context.Background(), sink)
	defer attachTelemetry(ctx, nil, pool, tun)()
	for index, id := range []string{"first", "second"} {
		tun.AddSession(id, &measuredPeer{stats: peer.ConnectionStats{Mode: "relay", BytesReceived: 1024,
			RemoteAddr: "192.0.2.1:4500/relay", SCTP: &peer.SCTPStats{CongestionWindowBytes: uint32(index+1) * 65536}}})
	}
	srv := dashboardServer{tunnels: map[string]*managedTunnel{"test": {ID: "test", Status: "running", telemetry: sink}}}
	read := func() managedTunnel {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.handleTunnels(rec, httptest.NewRequest(http.MethodGet, "/api/tunnels", nil))
		var response struct{ Tunnels []managedTunnel }
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || len(response.Tunnels) != 1 {
			t.Fatalf("unexpected response: %v, %s", err, rec.Body)
		}
		return response.Tunnels[0]
	}
	got := read()
	if got.ActiveSessions != 2 || len(got.SessionStats) != 2 || got.BytesReceived != 0 || got.SCTP != nil {
		t.Fatalf("unexpected pool aggregate: %+v", got)
	}
	second := got.SessionStats[1]
	if second.ID != "second" || second.SCTP.CongestionWindowBytes != 131072 || second.BytesReceived != 1024 {
		t.Fatalf("unexpected session: %+v", second)
	}
	pool.RemoveSession("first")
	got = read()
	if len(got.SessionStats) != 1 || got.SessionStats[0].ID != "second" {
		t.Fatalf("invalid session list after removal: %+v", got.SessionStats)
	}
}
