package dashboard

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/skip2/go-qrcode"
	"github.com/wsyzxjn/uulink/internal/control"
	"github.com/wsyzxjn/uulink/pkg/auth"
)

type app struct {
	loadPorts func(*portPicker)
	update    func(func())
	local     Node
	remotes   []Node
	draft     Node
	page      string
	menuOpen  bool
	*session
}

// A new session owns each node's view state, including its in-flight requests.
type session struct {
	node Node
	snapshot
	next                     time.Time
	polling, busy            bool
	problem, offline, notice string
	account                  accountState
	checkingAccount          bool
	nextAccountCheck         time.Time
	devices                  deviceList
	qrImage                  *ui.Bitmap
	filter                   string
	logLevel                 string
	form                     connectForm
	mappings                 []auth.PortMapping
	loaded                   bool
	mapping                  auth.PortMapping
}

func newApp(local Node) *app {
	a := &app{local: local}
	a.selectNode(local)
	if local.URL == "" {
		a.page = "节点"
		a.draft.URL = "http://127.0.0.1:19800"
	}
	return a
}

func (a *app) selectNode(n Node) {
	a.session = &session{node: n}
	a.page = "隧道"
	a.draft = Node{}
}

func (a *app) open(page string) {
	a.page = page
	a.problem, a.notice = "", ""
	a.next = time.Time{}
	if page == "账号" {
		a.nextAccountCheck = time.Time{}
	}
	if page == "设备" && a.loggedIn() {
		a.loadDevices()
	}
	if page == "端口映射" {
		a.loadMappings()
	}
}

func (s *session) loggedIn() bool {
	return s.HasJWT && s.account.Valid
}

func (s *session) resetAccount() {
	s.account = accountState{}
	s.devices = deviceList{}
	s.nextAccountCheck = time.Time{}
}

// /account checks the token with UU. Keep it off the two-second telemetry path.
func (a *app) checkAccount() {
	s := a.session
	if !s.HasJWT || s.checkingAccount || s.qrImage != nil || time.Now().Before(s.nextAccountCheck) {
		return
	}
	s.checkingAccount = true
	userID := s.UserID
	go func() {
		account := s.node.readAccount()
		a.update(func() {
			s.checkingAccount = false
			if a.session != s || !s.HasJWT || s.UserID != userID || s.qrImage != nil {
				return
			}
			wasLoggedIn := s.loggedIn()
			s.account = account
			s.nextAccountCheck = time.Now().Add(time.Minute)
			if !account.Valid {
				s.devices = deviceList{}
			} else if !wasLoggedIn && a.page == "设备" {
				a.loadDevices()
			}
		})
	}()
}

// Network work runs off the UI thread. Only apply results to their owning node.
func (a *app) action(work func(Node) error, done func()) {
	if a.busy {
		return
	}
	s := a.session
	s.busy = true
	s.problem, s.notice = "", ""
	go func() {
		err := work(s.node)
		a.update(func() {
			if a.session != s {
				return
			}
			s.busy = false
			if err != nil {
				s.problem = err.Error()
				return
			}
			s.next = time.Time{}
			done()
		})
	}()
}

func (a *app) refresh(c *ui.Context) {
	s := a.session
	if a.update == nil || s.node.URL == "" || s.polling || s.busy {
		return
	}
	if delay := s.next.Sub(c.Now()); delay > 0 {
		c.After(delay)
		return
	}
	logs, qr := a.page == "日志", s.qrImage != nil
	s.polling = true
	go func() {
		data, err := s.node.poll(logs, qr)
		a.update(func() {
			s.polling = false
			if a.session != s || s.busy || qr != (s.qrImage != nil) {
				return
			}
			s.next = time.Now().Add(2 * time.Second)
			if err != nil {
				s.offline = err.Error()
				return
			}
			s.offline = ""
			if !data.HasJWT || data.UserID != s.UserID {
				s.resetAccount()
			}
			s.snapshot = data
			if qr && !data.QR.Active {
				s.qrImage = nil
				if data.QR.Status == "confirmed" {
					s.resetAccount()
					s.next = time.Time{}
					s.notice = "登录成功"
				} else {
					s.problem = first(data.QR.Error, "二维码已失效，请重新获取")
				}
			}
			a.checkAccount()
		})
	}()
}

func (a *app) change(method, path string, body any, done func()) {
	a.action(func(n Node) error { return n.request(method, path, body, nil) }, done)
}

func (a *app) addNode() {
	remote, err := a.draft.normalized()
	if err != nil {
		a.problem = err.Error()
		return
	}
	a.action(func(Node) error { _, err := remote.readStatus(); return err }, func() {
		a.remotes = slices.DeleteFunc(a.remotes, func(n Node) bool { return n.URL == remote.URL })
		a.remotes = append(a.remotes, remote)
		a.selectNode(remote)
	})
}

func (a *app) login() {
	var qr qrState
	a.action(func(n Node) error { return n.request("POST", "auth/qr/start", nil, &qr) }, func() {
		code, err := qrcode.New(qr.URL, qrcode.Medium)
		if err != nil {
			a.problem = err.Error()
			return
		}
		a.QR = qr
		a.qrImage = ui.NewBitmap(code.Image(440))
	})
}

func (a *app) loadDevices() {
	var list deviceList
	a.action(func(n Node) error { return n.request("GET", "devices", nil, &list) }, func() { a.devices = list })
}

func (a *app) loadMappings() {
	a.loaded = false
	var config struct{ Mappings []auth.PortMapping }
	a.action(func(n Node) error { return n.request("GET", "config", nil, &config) }, func() {
		a.mappings = config.Mappings
		a.loaded = true
	})
}

func (a *app) saveMappings(items []auth.PortMapping) {
	a.change("PUT", "config", map[string]any{"mappings": items}, func() {
		a.mappings = items
		a.mapping = auth.PortMapping{}
		a.notice = "映射已保存，下次启动隧道时生效"
	})
}

type connectForm struct {
	mode, proto                                        int
	id, code, device, remoteURL, localPort, targetPort string
	official, relay                                    bool
	allowedPorts                                       string
	picker                                             *portPicker
}

var modes = []string{"连接隧道", "创建隧道", "连接设备", "同账号服务", "配置链接"}

func (f connectForm) request() (control.StartTunnelRequest, error) {
	req := control.StartTunnelRequest{Kind: []string{"share_join", "share_serve", "connect", "serve", "connect"}[f.mode], UseConfigMap: true}
	switch f.mode {
	case 0:
		req.ShareID, req.ShareCode = strings.TrimSpace(f.id), strings.TrimSpace(f.code)
		if req.ShareID == "" || req.ShareCode == "" {
			return req, fmt.Errorf("请输入连接 ID 和验证码")
		}
	case 1:
		req.CustomCode = strings.TrimSpace(f.code)
		if req.CustomCode == "" {
			req.AuthMode = "temporary"
		}
		req.AllowedPorts = strings.TrimSpace(f.allowedPorts)
	case 2:
		req.DeviceID = strings.TrimSpace(f.device)
		if req.DeviceID == "" {
			return req, fmt.Errorf("请输入设备 ID")
		}
		req.Official = f.official
	case 3:
		req.Official = f.official
		req.AllowedPorts = strings.TrimSpace(f.allowedPorts)
	case 4:
		req.UseConfigMap = false
		req.ConfigURL = strings.TrimSpace(f.remoteURL)
		if req.ConfigURL == "" {
			return req, fmt.Errorf("请输入配置链接")
		}
	}
	if req.Official {
		req.Sessions = "1"
	}
	if f.relay && req.Kind != "serve" && req.Kind != "share_serve" {
		req.Transport = "relay"
	}
	if f.mode != 4 && (f.localPort != "" || f.targetPort != "") {
		req.UseConfigMap = false
		req.Mappings = []auth.PortMapping{{Protocol: []string{"tcp", "udp"}[f.proto], LocalRange: strings.TrimSpace(f.localPort), RemoteRange: strings.TrimSpace(f.targetPort)}}
	}
	return req, nil
}

func first(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
