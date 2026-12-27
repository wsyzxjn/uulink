package dashboard

import (
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
)

type localService struct {
	proto, host, name string
	port              int
	pid               int32
}

type portPicker struct {
	open, loading bool
	query         string
	services      []localService
	err           error
}

func (a *app) servicePorts(c *ui.Context, p palette) {
	f := &a.form
	ui.Column(c).Gap(6).Children(func() {
		ui.Text(c, "允许对端访问的端口").FontSize(small).FontWeight(550).TextColor(p.textSecondary)
		ui.Row(c).Gap(8).Children(func() {
			ui.TextInput(c, &f.allowedPorts).Label("允许对端访问的端口").Placeholder("例如 8080 或 80,443").
				Height(inputHeight).Radius(8).Basis(0).Grow(1)
			if a.node == a.local && a.loadPorts != nil {
				secondaryButton(c, p, iconServer, "发现本机端口").Height(inputHeight).OnClick(func() {
					f.picker = &portPicker{open: true}
					a.loadPorts(f.picker)
				})
			}
		})
		if f.official {
			muted(c, "留空沿用节点设置。官方客户端仅支持 TCP。")
		} else {
			muted(c, "留空沿用节点设置。填写后，本次隧道仅允许访问这些端口，TCP 和 UDP 均生效。")
		}
	})
	if d := f.picker; d != nil {
		ui.DialogBase(c, &d.open, func(backdrop, panel ui.Element) {
			backdrop.Background(ui.RGBA(10, 18, 32, .34))
			panel.Width(480).MaxWidthPercent(94).Height(420).MaxHeightPercent(92).
				Background(p.card).Radius(14).Padding(16).Gap(10)
			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				ui.Text(c, "本机服务").FontSize(heading).Bold().Grow(1)
				ghostButton(c, p, iconRefresh, "刷新").Disabled(d.loading).OnClick(func() { a.loadPorts(d) })
				ghostButton(c, p, iconClose, "").Label("关闭端口列表").OnClick(func() { d.open = false })
			})
			ui.SearchField(c, &d.query).Label("搜索本机端口").Placeholder("搜索端口、进程、协议或地址").AutoFocus()
			switch {
			case d.loading:
				ui.Row(c).Grow(1).Center().Gap(8).Children(func() {
					ui.Spinner(c)
					muted(c, "正在读取本机端口…")
				})
			case d.err != nil:
				muted(c, "无法读取本机端口，可手动填写。").Tooltip(d.err.Error())
			case len(d.services) == 0:
				muted(c, "未发现可用的本机服务，请启动服务后刷新。")
			default:
				d.list(c, p, f)
			}
		})
		if !d.open {
			f.picker = nil
		}
	}
}

func (d *portPicker) list(c *ui.Context, p palette, f *connectForm) {
	query := strings.ToLower(strings.TrimSpace(d.query))
	ui.Scroll(c.Key(query)).Grow(1).Gap(2).Children(func() {
		found := false
		for i, s := range d.services {
			if f.official && s.proto != "TCP" {
				continue
			}
			port := strconv.Itoa(s.port)
			name := s.name
			if name == "" && s.pid > 0 {
				name = fmt.Sprintf("PID %d", s.pid)
			}
			label := strings.Join([]string{s.proto, port, name, s.host}, " ")
			if !strings.Contains(strings.ToLower(label), query) {
				continue
			}
			found = true
			row := ui.ButtonBase(c.Key(i)).Label(label).Height(36).PaddingX(9).Gap(10).AlignItems(ui.Center).Radius(8)
			if row.Hovered() {
				row.Background(p.accentSoft)
			}
			row.Children(func() {
				protoPill(c, p, s.proto)
				ui.Text(c, port).Font("monospace").FontSize(body).FontWeight(650).Width(48)
				ui.Text(c, name).SingleLine().Grow(1).MinWidth(0).Tooltip(name)
				muted(c, s.host).SingleLine().MaxWidthPercent(40).Tooltip(s.host)
				ui.Icon(c, iconPlus).FontSize(13).TextColor(p.accentText)
			}).OnClick(func() {
				d.open = false
				for entry := range strings.SplitSeq(f.allowedPorts, ",") {
					if strings.TrimSpace(entry) == port {
						return
					}
				}
				f.allowedPorts = strings.TrimSpace(f.allowedPorts)
				if f.allowedPorts != "" {
					f.allowedPorts += ","
				}
				f.allowedPorts += port
			})
		}
		if !found {
			muted(c, "没有匹配的端口")
		}
	})
}

// A mapping opens a new listener, so ask the OS for a free port instead of
// offering one of the services already bound on this machine.
func (a *app) freePortButton(c *ui.Context, p palette, host string, proto int, port *string) {
	if a.node != a.local || a.local.URL == "" {
		return
	}
	secondaryButton(c, p, nil, "选空闲端口").Height(30).PaddingX(8).
		Tooltip("自动填写当前可用的本地端口，不预留端口").OnClick(func() {
		n, err := freePort(host, proto == 1)
		if err != nil {
			c.Toast("无法分配端口，请检查本地监听地址")
			return
		}
		*port = strconv.Itoa(n)
	})
}

func freePort(host string, udp bool) (int, error) {
	// Keep DNS lookups off the UI thread. A suggested port needs a local IP.
	host = strings.TrimSpace(host)
	if host == "" || strings.EqualFold(host, "localhost") {
		host = "127.0.0.1"
	}
	if net.ParseIP(host) == nil {
		return 0, fmt.Errorf("invalid local IP %q", host)
	}
	addr := net.JoinHostPort(host, "0")
	if udp {
		conn, err := net.ListenPacket("udp", addr)
		if err != nil {
			return 0, err
		}
		defer conn.Close()
		return conn.LocalAddr().(*net.UDPAddr).Port, nil
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}
