//go:build !js

package dashboard

import (
	"net"
	"slices"
	"strconv"
	"syscall"
	"testing"

	"github.com/egoist/mygo/ui"
	psnet "github.com/shirou/gopsutil/v4/net"
)

func TestListeningServices(t *testing.T) {
	tcp := psnet.ConnectionStat{Pid: 1, Type: syscall.SOCK_STREAM, Laddr: psnet.Addr{IP: "127.0.0.1", Port: 8090}, Status: "LISTEN"}
	udp := psnet.ConnectionStat{Pid: 2, Type: syscall.SOCK_DGRAM, Laddr: psnet.Addr{IP: "*", Port: 5353}}
	lan, self, client, connected, wildcard := tcp, tcp, tcp, udp, udp
	lan.Laddr.IP = "192.168.1.20"
	self.Pid = 3
	client.Status = "ESTABLISHED"
	client.Laddr.Port = 56010
	connected.Raddr.Port = 53
	connected.Laddr.Port = 56100
	wildcard.Laddr.IP = "::"
	conns := []psnet.ConnectionStat{tcp, udp, lan, self, client, connected, wildcard}
	want := []localService{
		{proto: "UDP", host: "*", port: 5353, pid: 2},
		{proto: "TCP", host: "127.0.0.1", port: 8090, pid: 1},
	}
	if got := listeningServices(conns, false, 3); !slices.Equal(got, want) {
		t.Fatalf("loopback: %+v", got)
	}
	want = append(want, localService{proto: "TCP", host: "192.168.1.20", port: 8090, pid: 1})
	if got := listeningServices(conns, true, 3); !slices.Equal(got, want) {
		t.Fatalf("LAN: %+v", got)
	}
}

func TestPortPicker(t *testing.T) {
	a := newApp(Node{Name: "本机", URL: "http://127.0.0.1:19800"})
	a.HasJWT = true
	a.account.Valid = true
	a.loadPorts = func(d *portPicker) {
		d.services = []localService{
			{proto: "TCP", host: "127.0.0.1", port: 3000, name: "node"},
			{proto: "UDP", host: "*", port: 5353, name: "resolver"},
		}
	}
	for _, mode := range []int{1, 3} {
		a.startForm(mode, "")
		a.form.allowedPorts = "80"
		tt := ui.NewTester(a.view, 980, 640)
		if mode == 3 {
			tt.SetSize(390, 844)
		}
		click := func(label string) {
			t.Helper()
			if err := tt.Click(label); err != nil {
				t.Fatalf("%s: %v (%v)", label, err, tt.Texts())
			}
		}
		click("发现本机端口")
		click("搜索本机端口")
		tt.Type("RESOL")
		if tt.HasText("node") || !tt.HasText("resolver") {
			t.Fatal(tt.Texts())
		}
		click("5353")
		click("发现本机端口")
		click("刷新")
		click("5353")
		req, err := a.form.request()
		if err != nil || req.AllowedPorts != "80,5353" || len(req.Mappings) != 0 || !req.UseConfigMap || tt.HasText("本机服务") {
			t.Fatalf("request: %+v, %v (%v)", req, err, tt.Texts())
		}
	}
	a.selectNode(Node{Name: "NAS", URL: "https://example.org"})
	a.startForm(1, "")
	tt := ui.NewTester(a.view, 980, 640)
	if tt.HasText("发现本机端口") || tt.HasText("选空闲端口") {
		t.Fatal("desktop services must not be offered for a remote node")
	}
}

func TestFreePortButtons(t *testing.T) {
	a := newApp(Node{Name: "本机", URL: "http://127.0.0.1:19800"})
	a.startForm(1, "")
	tt := ui.NewTester(a.view, 390, 844)
	if err := tt.Click("选空闲端口"); err != nil {
		t.Fatal(err)
	}
	if _, err := strconv.ParseUint(a.form.localPort, 10, 16); err != nil || a.form.targetPort != "" {
		t.Fatalf("unexpected mapping: %+v", a.form)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:"+a.form.localPort)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	a.page, a.loaded, a.mapping.Protocol = "端口映射", true, "udp"
	tt.SetSize(980, 640)
	if err := tt.Click("选空闲端口"); err != nil {
		t.Fatal(err)
	}
	if _, err := strconv.ParseUint(a.mapping.LocalRange, 10, 16); err != nil || a.mapping.RemoteRange != "" {
		t.Fatalf("unexpected mapping: %+v", a.mapping)
	}
	conn, err := net.ListenPacket("udp", "127.0.0.1:"+a.mapping.LocalRange)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
}
