package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wsyzxjn/uulink/internal/control"
	"github.com/wsyzxjn/uulink/pkg/auth"
	"github.com/wsyzxjn/uulink/pkg/logging"
	"github.com/wsyzxjn/uulink/pkg/settings"
)

func TestPrimaryShareCanBeCopiedBeforeForwarding(t *testing.T) {
	server := &dashboardServer{tunnels: make(map[string]*managedTunnel)}
	onEvent, onShareReady := server.registerPrimaryTunnel(managedTunnel{Kind: "share_serve"}, nil, nil)
	onShareReady("share", "code")
	entry := server.tunnels["primary"]
	if entry.ShareID != "share" || entry.ShareCode != "code" || entry.Status != "starting" {
		t.Fatalf("published share status=%q id=%q code=%q", entry.Status, entry.ShareID, entry.ShareCode)
	}
	onEvent("running", nil)
	if entry.Status != "running" {
		t.Fatalf("forwarding ready status=%q", entry.Status)
	}
}

func TestDashboardServerAPI(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if _, err := auth.LoadOrInitConfigFile(cfgPath); err != nil {
		t.Fatalf("init config: %v", err)
	}

	srv := &dashboardServer{
		configPath: cfgPath,
		token:      "test-dashboard-token",
		startedAt:  time.Now(),
		tunnels:    make(map[string]*managedTunnel),
		qr:         qrLoginState{Status: "idle"},
	}
	mux := http.NewServeMux()
	srv.registerRoutes(mux)
	handler := srv.withMiddleware(mux)
	authReq := func(method, target string, body *bytes.Buffer) *http.Request {
		var r *http.Request
		if body != nil {
			r = httptest.NewRequest(method, target, body)
		} else {
			r = httptest.NewRequest(method, target, nil)
		}
		r.Header.Set("Authorization", "Bearer test-dashboard-token")
		return r
	}

	// 1. GET /api/status
	req := authReq(http.MethodGet, "/api/status", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var status map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if status["client_id"] == "" {
		t.Fatalf("expected non-empty client_id in status: %v", status)
	}

	// 2. PUT /api/config with mappings and settings
	payload := `{
		"hostname": "studio-mac",
		"allow_lan": true,
		"allowed_ports": [22, 3389, 8080],
		"session_mode": "auto",
		"sessions": 6,
		"mappings": [
			{"local_host": "127.0.0.1", "local_port": 13389, "remote_host": "127.0.0.1", "remote_port": 3389},
			{"range": "9000-9002:8000-8002"}
		]
	}`
	req = authReq(http.MethodPut, "/api/config", bytes.NewBufferString(payload))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/config = %d, body=%s", rec.Code, rec.Body.String())
	}

	// 3. GET /api/config verifies persistence
	req = authReq(http.MethodGet, "/api/config", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/config = %d, body=%s", rec.Code, rec.Body.String())
	}
	var gotCfg configPayload
	if err := json.Unmarshal(rec.Body.Bytes(), &gotCfg); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	if gotCfg.Hostname != "studio-mac" || !gotCfg.AllowLAN || len(gotCfg.Mappings) != 2 || gotCfg.Sessions != 6 {
		t.Fatalf("unexpected persisted config: %+v", gotCfg)
	}

	for _, update := range []struct {
		network string
		quic    *bool
		probe   int
		bond    bool
	}{
		{`{"enable_quic":true,"path_probe_interval_seconds":7}`, settings.BoolPtr(true), 7, false},
		{`{"bond_tcp":true}`, settings.BoolPtr(true), 7, true},
		{`{"enable_quic":false,"bond_tcp":false}`, settings.BoolPtr(false), 7, false},
		{`{"path_probe_interval_seconds":0}`, settings.BoolPtr(false), 0, false},
		{`{"enable_quic":null}`, nil, 0, false},
	} {
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, authReq(http.MethodPut, "/api/config", bytes.NewBufferString(`{"network":`+update.network+`}`)))
		saved, err := auth.LoadConfigFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		quicMatch := (saved.Network.EnableQUIC == nil && update.quic == nil) ||
			(saved.Network.EnableQUIC != nil && update.quic != nil && *saved.Network.EnableQUIC == *update.quic)
		if rec.Code != http.StatusOK || !quicMatch || saved.Network.BondTCP != update.bond || saved.Network.PathProbeIntervalSeconds != update.probe ||
			saved.Hostname != "studio-mac" || len(saved.Mappings) != 2 || len(saved.AllowedPorts) != 3 {
			t.Fatalf("sparse network update %s was not persisted independently (HTTP %d)", update.network, rec.Code)
		}
	}

	// 4. GET /api/logs includes recent logging entries
	logging.Infof("dashboard test log marker")
	req = authReq(http.MethodGet, "/api/logs", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/logs = %d", rec.Code)
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("dashboard test log marker")) {
		t.Fatalf("expected log marker in /api/logs response: %s", rec.Body.String())
	}

	// 5. GET /api/tunnels returns empty list cleanly
	req = authReq(http.MethodGet, "/api/tunnels", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/tunnels = %d", rec.Code)
	}

	// 6. POST /api/tunnels/{id}/restart returns 404 for unknown tunnel
	req = authReq(http.MethodPost, "/api/tunnels/tun-missing/restart", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("POST /api/tunnels/tun-missing/restart = %d, want 404", rec.Code)
	}

	// 7. Telemetry snapshot returns safe zero values before peer/tunnel attachment
	sink := &tunnelTelemetrySink{}
	snap := sink.snapshot()
	if snap.ActiveSessions != 0 || snap.ActiveStreams != 0 || snap.BytesSent != 0 || snap.BytesReceived != 0 {
		t.Fatalf("unexpected non-zero empty telemetry snapshot: %+v", snap)
	}
}

func TestTunnelRequestMappingSelection(t *testing.T) {
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"code":1120,"msg":"test finished"}`))
	}))
	defer gateway.Close()
	server := &dashboardServer{configPath: filepath.Join(t.TempDir(), "config.json"), tunnels: make(map[string]*managedTunnel)}
	defer server.stopAllTunnels()
	cfg := &auth.Config{
		ClientID: "test-client", DeviceID: "test-local", JWT: "test-token", APIBaseURL: gateway.URL,
		Mappings: []auth.PortMapping{{Protocol: "udp", LocalPort: 15353, RemotePort: 53}},
	}
	if err := auth.SaveConfigFile(server.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		options string
		rules   int
	}{
		{"", 1},
		{`,"use_config_mappings":true`, 1},
		{`,"use_config_mappings":false`, 0},
		{`,"official":true,"use_config_mappings":false,"mappings":[]`, 0},
		{`,"official":true,"mappings":[{"local_port":12222,"remote_port":22}]`, 1},
	} {
		body := `{"kind":"connect","device_id":"test-target","allowed_ports":"8080,8443"` + test.options + `}`
		response := httptest.NewRecorder()
		server.handleTunnels(response, httptest.NewRequest(http.MethodPost, "/api/tunnels", strings.NewReader(body)))
		var started managedTunnel
		if response.Code != http.StatusCreated || json.Unmarshal(response.Body.Bytes(), &started) != nil || len(started.Rules) != test.rules {
			t.Fatalf("tunnel request %s: status=%d rules=%d, want %d", body, response.Code, len(started.Rules), test.rules)
		}
		if started.AllowedPorts != "8080,8443" {
			t.Fatalf("missing tunnel port override: %q", started.AllowedPorts)
		}
	}

	cfg.SessionMode, cfg.Sessions = "manual", 2
	if err := auth.SaveConfigFile(server.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"connect", "serve"} {
		started, err := server.startTunnel(control.StartTunnelRequest{
			Kind: kind, DeviceID: "test-target", Official: true, Sessions: "1",
			Mappings: []auth.PortMapping{{LocalPort: 12222, RemotePort: 22}},
		})
		if err != nil || started.Sessions != 1 {
			t.Fatalf("official %s must override the manual pool: %v", kind, err)
		}
	}
}

func TestConfigURLReportsResolvedMappings(t *testing.T) {
	joined := make(chan struct{}, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/room.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"share_id":"room","share_code":"test","mapping":"udp/18080:80"}`))
	})
	mux.HandleFunc("/api/v2/room/join/share/by_code", func(w http.ResponseWriter, _ *http.Request) {
		joined <- struct{}{}
		w.Write([]byte(`{"code":1001,"msg":"stop after resolving the document"}`))
	})
	gateway := httptest.NewServer(mux)
	defer gateway.Close()
	s := &dashboardServer{configPath: filepath.Join(t.TempDir(), "config.json"), tunnels: make(map[string]*managedTunnel)}
	defer s.stopAllTunnels()
	cfg := &auth.Config{
		ClientID: "local", JWT: "test", APIBaseURL: gateway.URL,
		Mappings: []auth.PortMapping{{LocalPort: 19090, RemotePort: 90}},
	}
	if err := auth.SaveConfigFile(s.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	started, err := s.startTunnel(control.StartTunnelRequest{
		Kind: "connect", ConfigURL: gateway.URL + "/room.json", UseConfigMap: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(started.Rules) != 0 {
		t.Fatalf("advertised local defaults before fetching the document: %+v", started.Rules)
	}
	select {
	case <-joined:
	case <-time.After(3 * time.Second):
		t.Fatal("controller did not reach the room from the document")
	}
	rec := httptest.NewRecorder()
	s.handleTunnels(rec, httptest.NewRequest(http.MethodGet, "/api/tunnels", nil))
	var result struct{ Tunnels []managedTunnel }
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || len(result.Tunnels) != 1 {
		t.Fatalf("tunnel list: %s, %v", rec.Body, err)
	}
	rules := result.Tunnels[0].Rules
	if len(rules) != 1 || rules[0].Protocol != "udp" || rules[0].LocalPort != 18080 || rules[0].TargetPort != 80 {
		t.Fatalf("expected remote mappings, got %+v", rules)
	}
}

func TestDashboardConfigUsesLocalLimitsAndSparseUpdates(t *testing.T) {
	s := &dashboardServer{configPath: filepath.Join(t.TempDir(), "config.json")}
	cfg := &auth.Config{
		ClientID: "local", ShareID: "share", CustomCode: "Local123",
		Network: settings.Network{SessionLimit: 2},
	}
	if err := auth.SaveConfigFile(s.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/status", "/api/config"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		mux := http.NewServeMux()
		s.registerRoutes(mux)
		mux.ServeHTTP(rec, req)
		var got configPayload
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.Sessions != 2 {
			t.Fatalf("%s: status=%d sessions=%d", path, rec.Code, got.Sessions)
		}
	}
	put := func(body string, want int) {
		t.Helper()
		rec := httptest.NewRecorder()
		s.handleConfig(rec, httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(body)))
		if rec.Code != want {
			t.Fatalf("PUT %s: status=%d want=%d", body, rec.Code, want)
		}
	}
	put(`{"mappings":[{"local_port":65535,"remote_port":1,"session_slot":2}]}`, http.StatusOK)
	put(`{"hostname":"updated","network":{"api_timeout_seconds":20}}`, http.StatusOK)
	for _, invalid := range []string{
		`{"mappings":[{"local_port":70000,"remote_port":80}]}`,
		`{"mappings":[{"local_port":8888,"remote_port":65536}]}`,
		`{"mappings":[{"local_port":8888,"remote_port":80.7}]}`,
		`{"mappings":[{"local_port":1.1,"remote_port":80}]}`,
		`{"mappings":[{"local_port":8000,"remote_port":80,"session_slot":3}]}`,
		`{"network":{"session_limit":1}}`,
		`{"network":{"enable_quic":false,"bond_tcp":true}}`,
		`{"session_mode":"auto","sessions":4}`,
		`{"session_mode":"manual","sessions":3}`,
		`{"sessions":3}`,
		`{"allowed_ports":[65536]}`,
	} {
		put(invalid, http.StatusBadRequest)
	}
	saved, err := s.readConfig()
	if err != nil {
		t.Fatal(err)
	}
	if saved.ShareID != cfg.ShareID || saved.CustomCode != cfg.CustomCode || saved.Sessions != 0 ||
		saved.Network.SessionLimit != 2 || saved.Network.APITimeoutSeconds != 20 ||
		saved.Hostname != "updated" || len(saved.Mappings) != 1 || saved.Mappings[0].SessionSlot != 2 {
		t.Fatal("sparse updates or rejected settings overwrote the saved configuration")
	}
	_, err = s.startTunnel(control.StartTunnelRequest{
		Kind: "connect", DeviceID: "target",
		Mappings: []auth.PortMapping{{LocalPort: 8080, RemotePort: 80, SessionSlot: 3}},
	})
	if err == nil || !strings.Contains(err.Error(), "session_slot") {
		t.Fatalf("invalid slot reached tunnel startup: %v", err)
	}
	// A file can already contain a count with no mode. Editing that count
	// must apply it even when the requested number matches the stored value.
	saved.Sessions = 1
	if err := auth.SaveConfigFile(s.configPath, saved); err != nil {
		t.Fatal(err)
	}
	put(`{"sessions":1}`, http.StatusOK)
	saved, err = s.readConfig()
	if err != nil || saved.SessionMode != "auto" || dashboardSessions(saved) != 1 {
		t.Fatalf("single-field sessions edit did not take effect: %v", err)
	}
}

func TestDashboardServerTokenAuthAndPNA(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if _, err := auth.LoadOrInitConfigFile(cfgPath); err != nil {
		t.Fatalf("init config: %v", err)
	}

	srv := &dashboardServer{
		configPath: cfgPath,
		token:      "secret-token-123",
		startedAt:  time.Now(),
		tunnels:    make(map[string]*managedTunnel),
		qr:         qrLoginState{Status: "idle"},
	}
	mux := http.NewServeMux()
	srv.registerRoutes(mux)
	handler := srv.withMiddleware(mux)

	// Missing token -> 401
	req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/status without token = %d, want 401", rec.Code)
	}

	// Wrong token -> 401
	req = httptest.NewRequest(http.MethodGet, "/api/status", nil)
	req.Header.Set("Authorization", "Bearer wrong")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/status with wrong token = %d, want 401", rec.Code)
	}

	// Valid Bearer token -> 200
	req = httptest.NewRequest(http.MethodGet, "/api/status", nil)
	req.Header.Set("Authorization", "Bearer secret-token-123")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/status with valid token = %d, want 200", rec.Code)
	}

	// Preflight OPTIONS with Private-Network request header succeeds without auth
	req = httptest.NewRequest(http.MethodOptions, "/api/status", nil)
	req.Header.Set("Access-Control-Request-Private-Network", "true")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS /api/status = %d, want 204", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Private-Network"); got != "true" {
		t.Fatalf("Access-Control-Allow-Private-Network = %q, want true", got)
	}

	// Query token is accepted only on /api/logs/stream, not on /api/status
	req = httptest.NewRequest(http.MethodGet, "/api/status?token=secret-token-123", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/status?token=... = %d, want 401", rec.Code)
	}

	// Fail-closed: empty server token never permits access
	emptySrv := &dashboardServer{
		configPath: cfgPath,
		startedAt:  time.Now(),
		tunnels:    make(map[string]*managedTunnel),
	}
	emptyMux := http.NewServeMux()
	emptySrv.registerRoutes(emptyMux)
	req = httptest.NewRequest(http.MethodGet, "/api/status", nil)
	rec = httptest.NewRecorder()
	emptySrv.withMiddleware(emptyMux).ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/status on empty-token server = %d, want 401", rec.Code)
	}

	// Auto-generation produces a high-entropy random token when unset
	tok1, gen1, err := resolveDashboardToken("", "")
	if err != nil || !gen1 || len(tok1) < 32 {
		t.Fatalf("resolveDashboardToken empty = (%q, %v, %v)", tok1, gen1, err)
	}
	tok2, gen2, err := resolveDashboardToken("", "")
	if err != nil || !gen2 || tok1 == tok2 {
		t.Fatalf("expected distinct random tokens, got %q and %q", tok1, tok2)
	}
	tokExplicit, genExplicit, err := resolveDashboardToken("my-token", "")
	if err != nil || genExplicit || tokExplicit != "my-token" {
		t.Fatalf("resolveDashboardToken explicit = (%q, %v, %v)", tokExplicit, genExplicit, err)
	}

	// Default config has API disabled and starts no listener.
	disabledCfg := &auth.Config{}
	srvNil, cleanup, err := startControlAPIIfEnabled(cfgPath, disabledCfg)
	if err != nil || srvNil != nil {
		t.Fatalf("expected disabled API to return nil server, got srv=%v err=%v", srvNil, err)
	}
	cleanup()

	// Enabled config with empty token generates one, persists it to config.json, and reuses it.
	persistPath := filepath.Join(t.TempDir(), "config.json")
	persistCfg, err := auth.LoadOrInitConfigFile(persistPath)
	if err != nil {
		t.Fatalf("init persist config: %v", err)
	}
	persistCfg.API = auth.APIConfig{
		Enabled: true,
		Listen:  "127.0.0.1:0",
	}
	firstToken, generated, err := ensureControlAPIToken(persistPath, persistCfg)
	if err != nil {
		t.Fatalf("ensureControlAPIToken first call: %v", err)
	}
	if !generated || len(firstToken) < 32 {
		t.Fatalf("expected generated random token >= 32 chars, got (%q, %v)", firstToken, generated)
	}

	reloaded, err := auth.LoadConfigFile(persistPath)
	if err != nil {
		t.Fatalf("reload persisted config: %v", err)
	}
	if reloaded.API.Token != firstToken {
		t.Fatalf("persisted api.token = %q, want %q", reloaded.API.Token, firstToken)
	}

	secondToken, generatedAgain, err := ensureControlAPIToken(persistPath, reloaded)
	if err != nil || generatedAgain || secondToken != firstToken {
		t.Fatalf("ensureControlAPIToken reload = (%q, %v, %v), want (%q, false, nil)", secondToken, generatedAgain, err, firstToken)
	}
}
