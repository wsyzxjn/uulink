package dashboard

import (
	"image"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/wsyzxjn/uulink/internal/control"
	"github.com/wsyzxjn/uulink/pkg/auth"
	"github.com/wsyzxjn/uulink/pkg/logging"
)

func TestDashboardNavigation(t *testing.T) {
	a := newApp(Node{Name: "本机", URL: "http://127.0.0.1:19800"})
	a.status = status{APIVersion: 1, Hostname: "MacBook Pro", GOOS: "darwin", QUIC: true}
	tt := ui.NewTester(a.view, 980, 680)
	click := func(s string) {
		t.Helper()
		if err := tt.Click(s); err != nil {
			t.Fatalf("%s: %v (%v)", s, err, tt.Texts())
		}
	}
	click("创建隧道")
	if !tt.HasText("启动隧道") {
		t.Fatal(tt.Texts())
	}
	click("连接设备")
	if a.form.mode != 2 || !tt.HasText("前往登录") {
		t.Fatalf("device mode: %v", tt.Texts())
	}
	click("取消")
	click("连接隧道")
	click("前往登录")
	if !tt.HasText("扫码登录") {
		t.Fatal(tt.Texts())
	}
	click("节点")
	tt.SetSize(390, 844)
	click("验证并连接")
	if !tt.HasText("请填写完整的 HTTP 或 HTTPS 控制 API 地址") {
		t.Fatal(tt.Texts())
	}
	click("菜单")
	click("隧道")
	if !tt.HasText("活动隧道") {
		t.Fatal(tt.Texts())
	}
	click("创建隧道")
	for _, field := range []string{"本地端口", "对端端口"} {
		click(field)
		if !tt.Focused(field) {
			t.Fatalf("cannot edit %s", field)
		}
	}
}

func TestSidebarNameBelowWindowControls(t *testing.T) {
	a := newApp(Node{Name: "本机", URL: "http://127.0.0.1:19800"})
	a.APIVersion = 1
	tt := ui.NewTester(a.view, 680, 480)
	bar := ui.TitleBar{Left: 76, Bottom: 36, Height: 58}
	tt.SetTitleBar(bar)
	brand, ok := tt.Find("UULink")
	if !ok || brand.Y <= bar.Bottom || brand.X >= bar.Left {
		t.Fatalf("wordmark must sit below the window controls: %+v", brand)
	}
	if first, ok := tt.Find("隧道"); !ok || first.Y <= brand.Y+brand.H {
		t.Fatalf("navigation must start below the wordmark: %+v", first)
	}
	title, ok := tt.Find("隧道管理")
	if !ok || title.Y+title.H > bar.Height || title.X < brand.X+brand.W {
		t.Fatalf("page heading must share the title bar: %+v", title)
	}
	tt.SetTitleBar(ui.TitleBar{})
	if full, ok := tt.Find("UULink"); !ok || full.Y >= brand.Y || full.X != brand.X {
		t.Fatalf("full screen must reclaim the window control inset: %+v", full)
	}
}

func TestBrowserStartsOnNodes(t *testing.T) {
	a := newApp(Node{})
	tt := ui.NewTester(a.view, 800, 600)
	if !tt.HasText("连接远程节点") || a.node.URL != "" {
		t.Fatal(tt.Texts())
	}
	if err := tt.Click("验证并连接"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("请填写控制 API 令牌") {
		t.Fatal(tt.Texts())
	}
}

func TestConnectForm(t *testing.T) {
	f := connectForm{mode: 0, id: " 1234 ", code: "abcd", localPort: "8080", targetPort: "80", proto: 1}
	req, err := f.request()
	if err != nil || req.Kind != "share_join" || req.ShareID != "1234" || req.UseConfigMap || len(req.Mappings) != 1 || req.Mappings[0].Protocol != "udp" {
		t.Fatalf("%+v %v", req, err)
	}
	for mode, kind := range []string{"share_join", "share_serve", "connect", "serve", "connect"} {
		f := connectForm{mode: mode, id: "123", code: "code", device: "device", remoteURL: "https://example.org/share.json"}
		req, err := f.request()
		if err != nil || req.Kind != kind || req.UseConfigMap != (mode != 4) {
			t.Fatalf("%+v %v", req, err)
		}
	}
}

func TestOfficialFormOverridesSessionCount(t *testing.T) {
	for _, mode := range []int{2, 3} {
		f := connectForm{mode: mode, device: "peer", official: true}
		if req, err := f.request(); err != nil || !req.Official || req.Sessions != "1" {
			t.Fatalf("official mode %d: %+v, %v", mode, req, err)
		}
		f.official = false
		if req, err := f.request(); err != nil || req.Sessions != "" {
			t.Fatalf("normal mode %d must inherit the node's policy: %+v, %v", mode, req, err)
		}
	}
}

func TestCreateFormUsesSavedCodeOnlyForServing(t *testing.T) {
	a := newApp(Node{})
	a.CustomCode = "Saved123"
	a.startForm(1, "")
	if req, err := a.form.request(); err != nil || req.CustomCode != a.CustomCode {
		t.Fatalf("fixed share: %+v, %v", req, err)
	}
	a.form.code = " "
	if req, err := a.form.request(); err != nil || req.CustomCode != "" || req.AuthMode != "temporary" || a.CustomCode != "Saved123" {
		t.Fatalf("temporary share: %+v, %v", req, err)
	}
	a.startForm(0, "")
	if a.form.code != "" {
		t.Fatal("local fixed code appeared in the join form")
	}
}

func TestOfflineQRAllowsLeavingNode(t *testing.T) {
	local := Node{Name: "本机", URL: "http://127.0.0.1:19800"}
	remote := Node{Name: "远端", URL: "https://example.org"}
	a := newApp(local)
	a.remotes = []Node{remote}
	a.selectNode(remote)
	a.qrImage = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 8, 8)))
	a.QR = qrState{Active: true, Status: "pending"}
	a.open("节点")
	tt := ui.NewTester(a.view, 980, 680)
	if err := tt.Click("切换"); err != nil || a.node != remote {
		t.Fatalf("online login must be completed or cancelled first: %v", err)
	}
	a.offline = "offline"
	tt.Frame()
	if err := tt.Click("验证并连接"); err != nil || a.problem == "" {
		t.Fatalf("new node form is still blocked: %v", err)
	}
	if err := tt.Click("切换"); err != nil || a.node != local || a.qrImage != nil || a.QR.Active {
		t.Fatalf("unable to return to the built-in node: %v (%v)", err, tt.Texts())
	}
}

func TestOfflineQRCancelStopsLocalPolling(t *testing.T) {
	a := newApp(Node{Name: "远端", URL: "https://example.org"})
	a.open("账号")
	a.qrImage = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 8, 8)))
	a.QR = qrState{Active: true, Status: "scanned"}
	a.offline = "offline"
	tt := ui.NewTester(a.view, 980, 800)
	if err := tt.Click("取消登录"); err != nil {
		t.Fatal(err)
	}
	if a.busy || a.qrImage != nil || a.QR.Active || !tt.HasText("扫码登录") || !strings.Contains(a.problem, "无法确认") {
		t.Fatalf("offline cancel must leave the account usable and warn about the remote login: %v", tt.Texts())
	}
}

func TestAccountValidation(t *testing.T) {
	for _, tc := range []struct {
		name, response, want string
		valid                bool
	}{
		{"expired", `{"logged_in":false,"valid":false}`, "登录已失效", false},
		{"unavailable", `{"logged_in":true,"valid":false,"error":"timeout"}`, "无法验证登录状态", false},
		{"valid", `{"logged_in":true,"valid":true,"user_id":"verified"}`, "已登录", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
				w.Write([]byte(`{"api_version":1,"has_jwt":true,"user_id":"saved"}`))
			})
			mux.HandleFunc("/api/tunnels", func(w http.ResponseWriter, r *http.Request) {
				w.Write([]byte(`{"tunnels":[]}`))
			})
			mux.HandleFunc("/api/account", func(w http.ResponseWriter, r *http.Request) {
				w.Write([]byte(tc.response))
			})
			server := httptest.NewServer(mux)
			defer server.Close()
			a := newApp(Node{URL: server.URL})
			a.open("账号")
			updates := make(chan func(), 2)
			a.update = func(fn func()) { updates <- fn }
			tt := ui.NewTester(a.view, 980, 680)
			// Apply the telemetry and account callbacks on the same thread as the view.
			for range 2 {
				select {
				case update := <-updates:
					update()
				case <-time.After(3 * time.Second):
					t.Fatalf("missing update: %v", tt.Texts())
				}
			}
			tt.Frame()
			if !strings.Contains(strings.Join(tt.Texts(), " "), tc.want) || tt.HasText("扫码登录") == tc.valid || a.loggedIn() != tc.valid {
				t.Fatal(tt.Texts())
			}
			if tc.valid && !tt.HasText("verified") {
				t.Fatal("missing verified account ID")
			}
		})
	}
}

func TestDevicePlatformAndConnectionStatus(t *testing.T) {
	if devicePlatformIcon(auth.MacPlatform) != iconNavDevices || devicePlatformIcon(auth.WindowsPlatform) != iconNavDevices {
		t.Fatal("desktop platform rendered as a phone")
	}
	a := newApp(Node{})
	a.HasJWT, a.account.Valid = true, true
	a.page = "设备"
	a.devices.Devices = []control.Device{{DeviceID: "desktop", Platform: auth.MacPlatform}}
	tt := ui.NewTester(a.view, 980, 640)
	for status, want := range map[string]string{"CONNECTED": "在线", "online": "在线", "disconnected": "离线", "OFFLINE": "离线", "busy": "busy"} {
		a.devices.Devices[0].Status = status
		tt.Frame()
		if !tt.HasText(want) {
			t.Errorf("%s: %v", status, tt.Texts())
		}
	}
}

func TestSwitchNodes(t *testing.T) {
	local := Node{Name: "本机", URL: "http://127.0.0.1:19800", Token: "local-token"}
	remote := Node{Name: "NAS", URL: "https://example.org", Token: "remote-token"}
	a := newApp(local)
	a.remotes = []Node{remote}
	tt := ui.NewTester(a.view, 980, 680)
	for _, want := range []Node{remote, local} {
		a.UserID = "previous"
		a.form.code = "previous"
		for _, label := range []string{"节点", "切换"} {
			if err := tt.Click(label); err != nil {
				t.Fatal(err)
			}
		}
		if a.node != want || a.UserID != "" || a.form.code != "" || a.page != "隧道" {
			t.Fatal("switch did not isolate node state")
		}
	}
}

func TestNodeAddress(t *testing.T) {
	n, err := (Node{URL: " https://example.org/uulink/ ", Token: " key "}).normalized()
	if err != nil || n.URL != "https://example.org/uulink" || n.Token != "key" || n.Name != "example.org" {
		t.Fatal(n, err)
	}
	for _, bad := range []string{"", "file:///foo", "http://user:pass@example.org", "http://example.org?token=abc"} {
		if _, err := (Node{URL: bad, Token: "token"}).normalized(); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestTunnelCopyAndLogFilter(t *testing.T) {
	a := newApp(Node{Name: "本机", URL: "http://127.0.0.1:19800"})
	a.status = status{APIVersion: 1, Hostname: "MacBook", GOOS: "darwin", QUIC: true, Active: 1}
	a.Tunnels = []tunnel{{
		ID: "t1", Kind: "share_serve", Label: "测试服", Status: "running",
		ShareID: "123456", Code: "ABCDEF", Mode: "direct", RTT: 12,
	}}
	a.Entries = []logging.Entry{
		{Timestamp: time.Now().Format(time.RFC3339), Level: "INFO", Message: "ready"},
		{Timestamp: time.Now().Format(time.RFC3339), Level: "ERROR", Message: "boom"},
	}

	tt := ui.NewTester(a.view, 980, 640)
	if err := tt.Click("复制连接信息"); err != nil {
		t.Fatal(err)
	}
	if got := tt.Clipboard(); got != "连接 ID: 123456  验证码: ABCDEF" {
		t.Fatalf("unexpected clipboard: %q", got)
	}
	a.Tunnels[0].AllowedPorts = "8080,8443"
	tt.Frame()
	if err := tt.Click("复制连接信息"); err != nil {
		t.Fatal(err)
	}
	if got := tt.Clipboard(); got != "连接 ID: 123456  验证码: ABCDEF  对端端口: 8080,8443" {
		t.Fatalf("missing service ports: %q", got)
	}
	a.Tunnels[0].CustomCode = "Fixed123"
	a.Tunnels[0].Code = "ABCDEFGHFixed123"
	tt.Frame()
	if err := tt.Click("复制连接信息"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText(a.Tunnels[0].Code) || !strings.Contains(tt.Clipboard(), a.Tunnels[0].Code) {
		t.Fatalf("dual mode lost part of the join code: %q", tt.Clipboard())
	}

	tt.SetDark(true)
	tt.Frame()
	if !tt.HasText("测试服") {
		t.Fatal("missing tunnel label in dark mode")
	}

	if err := tt.Click("日志"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("ready") || !tt.HasText("boom") {
		t.Fatalf("expected all logs: %v", tt.Texts())
	}
	if err := tt.Click("级别 ERROR"); err != nil {
		t.Fatal(err)
	}
	if tt.HasText("ready") || !tt.HasText("boom") {
		t.Fatalf("level filter failed: %v", tt.Texts())
	}
}
