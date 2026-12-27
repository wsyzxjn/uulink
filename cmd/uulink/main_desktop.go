//go:build desktop

package main

import (
	"log"
	"os"
	"path/filepath"

	"github.com/wsyzxjn/uulink/internal/dashboard"
	"github.com/wsyzxjn/uulink/pkg/auth"
)

func main() {
	if err := runDesktop(); err != nil {
		log.Fatal(err)
	}
}

func runDesktop() error {
	dir, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	dir = filepath.Join(dir, "uulink")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	srv, stop, err := startDesktopAPI(filepath.Join(dir, "config.json"))
	if err != nil {
		return err
	}
	defer stop()
	return dashboard.RunDesktop(dashboard.Node{URL: "http://" + srv.address, Token: srv.token, Name: "本机"})
}

func startDesktopAPI(path string) (*dashboardServer, func(), error) {
	cfg, err := auth.LoadOrInitConfigFile(path)
	if err != nil {
		return nil, nil, err
	}
	// Only this process needs the address and token. Keep both out of the config.
	cfg.API.Enabled = true
	cfg.API.Listen = "127.0.0.1:0"
	cfg.API.Token, _, err = resolveDashboardToken("", "")
	if err != nil {
		return nil, nil, err
	}
	return startControlAPIIfEnabled(path, cfg)
}
