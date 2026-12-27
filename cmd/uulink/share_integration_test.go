//go:build integration

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/wsyzxjn/uulink/internal/control"
	"github.com/wsyzxjn/uulink/pkg/api"
	"github.com/wsyzxjn/uulink/pkg/auth"
	"github.com/wsyzxjn/uulink/pkg/tunnel"
)

// Run guest registration and room setup against a local gateway. No controller
// joins the rooms, so their signaling connections stay open until teardown.
func guestTestGateway(t *testing.T, mux *http.ServeMux) *auth.Config {
	upgrader := websocket.Upgrader{}
	mux.HandleFunc("/socket.io/", func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		reply := `0{"sid":"local","pingInterval":60000,"pingTimeout":60000}`
		for conn.WriteMessage(websocket.TextMessage, []byte(reply)) == nil {
			_, frame, err := conn.ReadMessage()
			if err != nil {
				return
			}
			text := string(frame)
			id, _, _ := strings.Cut(strings.TrimPrefix(text, "42"), "[")
			switch {
			case text == "40":
				reply = `40{"sid":"local"}`
			case strings.Contains(text, `"room_info"`):
				reply = `43` + id + `[{"room_id":"room","you":{"client_id":"client"}}]`
			case strings.Contains(text, `"refresh_reconnect_key"`):
				reply = `43` + id + `["success",{"reconnect_key":"local"}]`
			default:
				t.Errorf("unexpected signaling message %q", text)
				return
			}
		}
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/device/macos/init":
			fmt.Fprint(w, `{"code":0,"data":{"device_id":"local"}}`)
		case "/api/v1/guest/create":
			fmt.Fprintf(w, `{"code":0,"data":{"guest_id":"guest","token":%q}}`, unsignedTestJWT("guest"))
		case "/api/v1/guest/room/create":
			fmt.Fprintf(w, `{"code":0,"data":{"signaling_server":"ws://%s","token":"local"}}`, r.Host)
		case "/api/v1/guest/share/info":
			fmt.Fprintf(w, `{"code":0,"data":{"connect_id":%q,"connect_code":"TEMPCODE"}}`, r.Header.Get("X-Param-client-id"))
		case "/api/v2/room/share/upload_sign":
			var req api.GuestShareUploadSignRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Sign == "" || req.ControlMode != "by_password" {
				t.Errorf("invalid sign request: mode=%q sign length=%d err=%v", req.ControlMode, len(req.Sign), err)
			}
			fmt.Fprint(w, `{"code":0}`)
		case "/api/v1/device/mac_controllable", "/api/v2/room/share/upload_control_mode":
			fmt.Fprint(w, `{"code":0}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	gateway := httptest.NewServer(mux)
	t.Cleanup(gateway.Close)
	cfg := &auth.Config{ClientID: "local", Platform: auth.MacPlatform, APIBaseURL: gateway.URL}
	cfg.Network.SessionLimit = 2
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestSameAccountExpansionReusesWaitingRoom(t *testing.T) {
	cfg := guestTestGateway(t, http.NewServeMux())
	pool := tunnel.NewSessionPool(2, nil)
	tun, err := tunnel.NewTunnelWithSettings(nil, pool, cfg.Network)
	if err != nil {
		t.Fatal(err)
	}
	defer tun.Stop()
	set := newSessionSet(t.Context(), false)
	defer set.closeAll()
	mint := newExpansionMinter(cfg, tun, pool, set, 1, guestShareOptions{}, tunnel.SecurityPolicy{})
	n := newExpandNegotiator()
	handle := serveExpandRequests(replySender(func(data []byte) error {
		n.handle(data)
		return nil
	}), 1, 1, mint)
	sender := replySender(func(data []byte) error {
		handle(data)
		return nil
	})
	var first *sessionRuntime
	for _, missing := range []int{3, 2, 1} {
		shares, err := n.request(sender, missing)
		if err != nil || len(shares) != 1 || shares[0].Code != "TEMPCODE" {
			t.Fatalf("missing=%d offers=%d err=%v", missing, len(shares), err)
		}
		if len(set.sessions) != 1 {
			t.Fatalf("got %d additional rooms, want one", len(set.sessions))
		}
		if first == nil {
			first = set.sessions[0]
		}
		if set.sessions[0] != first {
			t.Fatal("waiting session replaced on retry")
		}
	}
	set.remove(first.id)
	if _, err := n.request(sender, 1); err != nil || len(set.sessions) != 1 || set.sessions[0] == first {
		t.Fatalf("failed room was not replaced: %v", err)
	}
}

func TestStoppingGuestStartupCancelsShareQuery(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/guest/share/info", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		stop()
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
			t.Error("share query outlived cancellation")
			fmt.Fprint(w, `{"code":0,"data":{"connect_id":"late"}}`)
		}
	})
	cfg := guestTestGateway(t, mux)
	path := filepath.Join(t.TempDir(), "config.json")
	if err := auth.SaveConfigFile(path, cfg); err != nil {
		t.Fatal(err)
	}
	opts := guestShareOptions{ConfigPath: path, AuthMode: api.ShareAuthCustom, CustomCode: "Local123"}
	err := doUnboundGuestServe(ctx, api.NewClient(cfg), cfg, nil, "", opts, tunnel.SecurityPolicy{}, 1, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("startup after stop: %v", err)
	}
	saved, err := auth.LoadConfigFile(path)
	if err != nil || saved.ShareID != "" || saved.CustomCode != "" {
		t.Fatalf("unexpected share state after cancellation: %v", err)
	}
}

func newDashboardShareServer(t *testing.T, fixedCode string) *dashboardServer {
	t.Helper()
	cfg := guestTestGateway(t, http.NewServeMux())
	cfg.CustomCode = fixedCode
	s := &dashboardServer{configPath: filepath.Join(t.TempDir(), "config.json"), tunnels: make(map[string]*managedTunnel)}
	t.Cleanup(s.stopAllTunnels)
	if err := auth.SaveConfigFile(s.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	return s
}

func waitForDashboardShare(t *testing.T, s *dashboardServer, id, wantSavedCode string) managedTunnel {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		s.tunnelsMu.RLock()
		share := *s.tunnels[id]
		s.tunnelsMu.RUnlock()
		saved, err := s.readConfig()
		if err != nil {
			t.Fatal(err)
		}
		if share.ShareID != "" && saved.ShareID == share.ShareID {
			if saved.CustomCode != wantSavedCode {
				t.Fatal("unexpected saved fixed code")
			}
			return share
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("share ID not persisted")
	return managedTunnel{}
}

func TestDashboardTemporarySharePreservesFixedCode(t *testing.T) {
	const fixedCode = "Saved123"
	s := newDashboardShareServer(t, fixedCode)
	started, err := s.startTunnel(control.StartTunnelRequest{Kind: "share_serve", AuthMode: "temporary"})
	if err != nil {
		t.Fatal(err)
	}
	share := waitForDashboardShare(t, s, started.ID, fixedCode)
	if share.CustomCode != "" || share.ShareCode != "TEMPCODE" {
		t.Fatal("temporary share did not use the gateway's temporary code")
	}
}

func TestDashboardRestartKeepsGeneratedCode(t *testing.T) {
	s := newDashboardShareServer(t, "")
	first, err := s.startTunnel(control.StartTunnelRequest{Kind: "share_serve", AuthMode: "custom", Custom: true})
	if err != nil || first.CustomCode == "" {
		t.Fatalf("start: %v", err)
	}
	id := waitForDashboardShare(t, s, first.ID, first.CustomCode).ShareID
	restarted, err := s.restartTunnel(first.ID)
	if err != nil || restarted.CustomCode != first.CustomCode || waitForDashboardShare(t, s, restarted.ID, first.CustomCode).ShareID != id {
		t.Fatalf("restart changed the fixed share: %v", err)
	}
}

func TestJoinMultiShareFileWithoutFlags(t *testing.T) {
	var attempts atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req api.JoinRoomByShareCodeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ConnectCode != "code-"+req.ConnectID {
			t.Errorf("invalid join request: %v", err)
		}
		attempts.Add(1)
		fmt.Fprint(w, `{"code":1001,"msg":"end local test"}`)
	}))
	defer gateway.Close()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	cfg := &auth.Config{APIBaseURL: gateway.URL, JWT: "local", ClientID: "client"}
	if err := auth.SaveConfigFile(path, cfg); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "shares.json")
	shares := []*api.GuestShareInfo{{ConnectID: "a", ConnectCode: "code-a"}, {ConnectID: "b", ConnectCode: "code-b"}}
	if err := saveMultiGuestShareFile(file, shares); err != nil {
		t.Fatal(err)
	}
	err := run([]string{"share", "join", "-config", path, "-room-file", file}, io.Discard)
	if !isPermanentError(err) || attempts.Load() != 2 {
		t.Fatalf("join attempts=%d error=%v", attempts.Load(), err)
	}
}
