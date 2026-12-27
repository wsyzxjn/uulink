//go:build desktop

package main

import (
	"net"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/wsyzxjn/uulink/pkg/auth"
)

func TestDesktopAPI(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	srv, stop, err := startDesktopAPI(path)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	host, port, err := net.SplitHostPort(srv.address)
	if err != nil || host != "127.0.0.1" || port == "0" || srv.token == "" {
		t.Fatalf("invalid desktop listener %q: %v", srv.address, err)
	}
	for _, authn := range []bool{false, true} {
		req, err := http.NewRequest("GET", "http://"+srv.address+"/api/status", nil)
		if err != nil {
			t.Fatal(err)
		}
		expected := http.StatusUnauthorized
		if authn {
			req.Header.Set("Authorization", "Bearer "+srv.token)
			expected = http.StatusOK
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != expected {
			t.Fatalf("status %d, want %d", res.StatusCode, expected)
		}
	}
	cfg, err := auth.LoadConfigFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.API.Enabled || cfg.API.Token != "" || cfg.API.Listen != "" {
		t.Fatal("desktop API settings persisted")
	}
	stop()
	if conn, err := net.Dial("tcp", srv.address); err == nil {
		conn.Close()
		t.Fatal("desktop API kept listening after shutdown")
	}
}
