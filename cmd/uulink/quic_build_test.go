//go:build !uulink_quic

package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/wsyzxjn/uulink/internal/control"
	"github.com/wsyzxjn/uulink/pkg/auth"
	"github.com/wsyzxjn/uulink/pkg/peer"
	"github.com/wsyzxjn/uulink/pkg/settings"
)

func TestUnsupportedQUICStopsBeforeTunnelStartup(t *testing.T) {
	if !errors.Is(peer.ValidateTCPProtocol(settings.Network{BondTCP: true}, false), peer.ErrQUICUnavailable) {
		t.Fatal("non-QUIC build accepted TCP bonding")
	}
	if err := peer.ValidateTCPProtocol(settings.Network{}, false); err != nil {
		t.Fatalf("omitted enable_quic should default to SCTP on non-QUIC builds: %v", err)
	}
	cfg := &auth.Config{ClientID: "test-client", Network: settings.Network{EnableQUIC: settings.BoolPtr(true)}}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := auth.SaveConfigFile(path, cfg); err != nil {
		t.Fatal(err)
	}
	run := func(context.Context, func(string, error), func(string, string)) error {
		t.Fatal("entered tunnel startup on a build without QUIC")
		return nil
	}
	err := runWithControlAPI(&globalOptions{configPath: path}, cfg, managedTunnel{}, run)
	if !errors.Is(err, peer.ErrQUICUnavailable) || !isPermanentError(err) {
		t.Fatalf("CLI must stop without retry: %v", err)
	}
	server := &dashboardServer{configPath: path}
	if _, err := server.startTunnel(control.StartTunnelRequest{Kind: "share_serve"}); !errors.Is(err, peer.ErrQUICUnavailable) || len(server.tunnels) != 0 {
		t.Fatalf("API must reject before scheduling a room: %v", err)
	}
	if err := peer.ValidateTCPProtocol(settings.Network{EnableQUIC: settings.BoolPtr(true)}, true); err != nil {
		t.Fatalf("official SCTP mapping should still be available: %v", err)
	}
}
