package dashboard

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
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
		if err != nil || req.Kind != kind || !req.UseConfigMap {
			t.Fatalf("%+v %v", req, err)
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
