package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wsyzxjn/uulink/pkg/api"
	"github.com/wsyzxjn/uulink/pkg/auth"
	"github.com/wsyzxjn/uulink/pkg/tunnel"
)

func TestRegistrationPreservesDashboardEditsAndAccountIdentity(t *testing.T) {
	for _, mode := range []string{"serve", "unbound"} {
		t.Run(mode, func(t *testing.T) {
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/device/macos/init":
					fmt.Fprint(w, `{"code":0,"data":{"device_id":"registered-device"}}`)
				case "/api/v1/guest/create":
					fmt.Fprintf(w, `{"code":0,"data":{"guest_id":"guest","token":%q}}`, unsignedTestJWT("test-guest"))
				default:
					fmt.Fprint(w, `{"code":1001,"msg":"stop after registration"}`)
				}
			}))
			defer gateway.Close()
			server := &dashboardServer{configPath: filepath.Join(t.TempDir(), "config.json")}
			running := &auth.Config{
				ClientID: "account-client", DeviceID: "account-device", Platform: auth.MacPlatform,
				JWT: "test-token", UserID: "account", Hostname: "before", APIBaseURL: gateway.URL,
			}
			if err := auth.SaveConfigFile(server.configPath, running); err != nil {
				t.Fatal(err)
			}
			edited := `{"hostname":"after","mappings":[{"local_port":18080,"remote_port":80}]}`
			recorder := httptest.NewRecorder()
			server.handleConfig(recorder, httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(edited)))
			if recorder.Code != http.StatusOK {
				t.Fatalf("edit returned %d", recorder.Code)
			}
			client := api.NewClient(running)
			var err error
			if mode == "serve" {
				err = doServe(t.Context(), client, running, nil, server.configPath, "", tunnel.SecurityPolicy{}, 1, false, nil)
			} else {
				err = doUnboundGuestServe(t.Context(), client, running, nil, "", guestShareOptions{ConfigPath: server.configPath}, tunnel.SecurityPolicy{}, 1, nil)
			}
			if err == nil || !strings.Contains(err.Error(), "stop after registration") {
				t.Fatalf("registration did not reach the test gateway's stop point: %v", err)
			}
			saved, err := auth.LoadConfigFile(server.configPath)
			if err != nil {
				t.Fatal(err)
			}
			if saved.Hostname != "after" || len(saved.Mappings) != 1 || saved.Mappings[0].LocalPort != 18080 ||
				saved.UserID != "account" || saved.ClientID != "account-client" || saved.JWT != "test-token" {
				t.Fatal("registration rewrote independently managed settings or account fields")
			}
			if mode == "serve" && saved.DeviceID != "registered-device" {
				t.Fatal("bound registration did not save its new device ID")
			}
			if mode == "unbound" && (saved.DeviceID != "account-device" || saved.UnboundDeviceID != "registered-device" ||
				saved.UnboundClientID == "" || saved.UnboundClientID == saved.ClientID || running.DeviceID != saved.DeviceID) {
				t.Fatal("unbound registration did not keep the two device identities separate")
			}
		})
	}
}
