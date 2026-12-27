package dashboard

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/wsyzxjn/uulink/pkg/auth"
	"github.com/wsyzxjn/uulink/pkg/logging"
)

func (a *app) startForm(mode int, device string) {
	a.form = connectForm{mode: mode, device: device}
	if mode == 1 {
		a.form.code = a.CustomCode
	}
	a.open("新建隧道")
}

var modeHints = []string{
	"输入对端分享的连接 ID 与验证码，快速接入目标网络服务。",
	"生成连接 ID 与验证码，供他人访问本机或内网服务。",
	"直接连接同一 UU 远程账号下的在线设备。",
	"在当前节点启动同账号隧道服务，供其他已登录设备直连。",
	"通过远程托管的配置链接自动拉取隧道参数并建立连接。",
}

func (a *app) connectView(c *ui.Context, p palette, tiny bool) {
	f := &a.form
	if tiny {
		name := modes[f.mode]
		if ui.Select(c, &name, modes).Label("类型").Changed() {
			a.startForm(slices.Index(modes, name), "")
		}
	} else {
		seg := ui.SegmentedBase(c, &f.mode, len(modes))
		seg.Track.Label("类型").Padding(4).Radius(11).Background(p.subtle).Border(1, p.border).Children(func() {
			for i, name := range modes {
				option := seg.Segment(i).Label(name).Height(32).Radius(8).Center().TextColor(p.textSecondary)
				if f.mode == i {
					option.Background(p.card).Border(1, p.navActiveBr).TextColor(p.accentText).Shadow(0, 1, 3, 0, p.navShadow)
				} else if option.Hovered() {
					option.Background(p.subtleHover).TextColor(p.text)
				}
				option.Children(func() { ui.Text(c, name).SingleLine().FontSize(small).FontWeight(600) })
			}
		}).FillEqually()
		if seg.Track.Changed() {
			a.startForm(f.mode, "")
		}
	}
	card(c, p).Padding(20).Gap(14).Children(func() {
		ui.Column(c).Gap(4).Children(func() {
			ui.Text(c, modes[f.mode]).FontSize(heading).Bold()
			muted(c, modeHints[f.mode])
		})
		if !a.loggedIn() && f.mode != 1 {
			ui.Divider(c).Background(p.border)
			ui.Row(c).Padding(12, 14).Gap(10).Radius(9).AlignItems(ui.Center).
				Background(p.warningSoft).Border(1, p.warningBorder).Children(func() {
				ui.Icon(c, iconAlert).FontSize(16).TextColor(p.warning).Shrink(0)
				ui.Text(c, "请先在当前节点登录 UU 远程账号，再使用该模式。").FontSize(small).TextColor(p.warning).Grow(1)
				primary(c, "前往登录").Height(30).PaddingX(12).OnClick(func() { a.open("账号") })
			})
			return
		}
		switch f.mode {
		case 0:
			if tiny {
				field(c, p, "连接 ID", "服务端生成的连接 ID", &f.id)
				field(c, p, "验证码", "临时或固定验证码", &f.code).Password()
			} else {
				ui.Row(c).Gap(12).Children(func() {
					fieldColumn(c, p, "连接 ID", "服务端生成的连接 ID", &f.id, false)
					fieldColumn(c, p, "验证码", "临时或固定验证码", &f.code, true)
				})
			}
		case 1:
			field(c, p, "固定验证码", "可选，8–16 位字母与数字组合", &f.code).Password()
			muted(c, "留空仅本次使用临时验证码，不会删除已保存的固定验证码。")
		case 2:
			field(c, p, "设备 ID", "输入目标设备 ID，或从设备列表选择", &f.device)
		case 3:
			ui.Row(c).Padding(10, 12).Gap(8).Radius(8).AlignItems(ui.Center).Background(p.subtle).Children(func() {
				ui.Icon(c, iconNavTunnels).FontSize(15).TextColor(p.accentText).Shrink(0)
				ui.Text(c, "将在当前节点启动同账号隧道服务").FontSize(small).TextColor(p.textSecondary)
			})
		case 4:
			field(c, p, "远程配置链接", "https://…", &f.remoteURL)
		}
		if f.mode == 1 || f.mode == 3 {
			a.servicePorts(c, p)
		}
		if f.mode != 1 {
			ui.Row(c).Wrap().Gap(18).PaddingY(2).Children(func() {
				if f.mode == 2 || f.mode == 3 {
					ui.Checkbox(c, &f.official, "使用官方客户端的 TCP 映射")
				}
				if f.mode != 3 {
					ui.Checkbox(c, &f.relay, "仅通过中继连接")
				}
			})
		}
		if f.mode != 4 {
			ui.Column(c).Padding(14).Gap(10).Radius(10).Background(p.subtle).Border(1, p.border).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Children(func() {
					ui.Column(c).Gap(2).Grow(1).Children(func() {
						ui.Text(c, "本地监听 → 对端服务").FontSize(body).FontWeight(650)
						if a.Mappings == 0 {
							muted(c, "留空时，本节点不监听额外端口。")
						} else {
							muted(c, fmt.Sprintf("留空沿用 %d 条默认映射，填写后仅使用本次规则。", a.Mappings))
						}
					})
					protoSegmented(c, p, &f.proto)
				})
				ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
					localHint, targetHint := "本地端口（如 8080）", "对端端口（如 80）"
					if tiny {
						localHint, targetHint = "本地端口", "对端端口"
					}
					ui.TextInput(c, &f.localPort).Placeholder(localHint).Label("本地端口").Height(inputHeight).Radius(8).Basis(0).Grow(1)
					a.freePortButton(c, p, "", f.proto, &f.localPort)
					ui.Icon(c, iconArrowRight).FontSize(14).TextColor(p.textMuted).Shrink(0)
					ui.TextInput(c, &f.targetPort).Placeholder(targetHint).Label("对端端口").Height(inputHeight).Radius(8).Basis(0).Grow(1)
				})
			})
		}
		ui.Row(c).Justify(ui.End).Gap(8).PaddingTop(2).Children(func() {
			primaryWithIcon(c, iconPlus, "启动隧道").Height(36).PaddingX(18).Disabled(a.busy).OnClick(func() {
				req, err := f.request()
				if err != nil {
					a.problem = err.Error()
					return
				}
				a.change("POST", "tunnels", req, func() { a.form = connectForm{}; a.open("隧道") })
			})
		})
	})
}

func (a *app) nodesView(c *ui.Context, p palette, tiny bool) {
	blockSwitch := a.busy || (a.qrImage != nil && a.offline == "")
	nodes := a.remotes
	if a.local.URL != "" {
		nodes = append([]Node{a.local}, nodes...)
	}
	if len(nodes) > 0 {
		card(c, p).Padding(0).Gap(0).Children(func() {
			ui.Row(c).Padding(12, 16).AlignItems(ui.Center).BorderWidth(0, 0, 1, 0).BorderColor(p.border).Children(func() {
				ui.Text(c, "已配置节点").FontSize(body).FontWeight(650).Grow(1)
				pill(c, fmt.Sprintf("%d 个", len(nodes)), p.textSecondary, p.subtle, p.border)
			})
			for idx, n := range nodes {
				row := ui.Row(c.Key(n.URL)).Padding(13, 16).Gap(12).AlignItems(ui.Center)
				if idx > 0 {
					row.BorderWidth(1, 0, 0, 0).BorderColor(p.border)
				}
				row.Children(func() {
					iconBg, iconFg := p.subtle, p.textSecondary
					if n == a.node {
						iconBg, iconFg = p.accentSoft, p.accentText
					}
					ui.Box(c).Size(34, 34).Radius(9).Background(iconBg).Center().Shrink(0).Children(func() {
						ui.Icon(c, iconServer).FontSize(16).TextColor(iconFg)
					})
					ui.Column(c).Gap(2).Grow(1).MinWidth(0).Children(func() {
						ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
							ui.Text(c, n.Name).FontSize(14).FontWeight(600).SingleLine()
							if n == a.local {
								pill(c, "内置", p.textSecondary, p.subtle, p.border)
							}
						})
						if n == a.local {
							muted(c, "内置服务随应用启动，切换节点后继续运行。").SingleLine()
						} else {
							ui.Text(c, n.URL).Font("monospace").FontSize(micro).TextColor(p.textMuted).SingleLine().Selectable()
						}
					})
					ui.Row(c).Gap(8).AlignItems(ui.Center).Shrink(0).Children(func() {
						if n != a.local {
							ghostButton(c, p, iconEdit, "编辑").Disabled(a.busy).OnClick(func() { a.draft = n })
						}
						if n == a.node {
							statusPill(c, "当前节点", p.accentText, p.accentSoft, p.accentBorder)
						} else {
							secondaryButton(c, p, nil, "切换").Height(30).PaddingX(12).
								Disabled(blockSwitch).OnClick(func() { a.selectNode(n) })
						}
					})
				})
			}
		})
	}
	if a.qrImage != nil {
		message := "请先完成或取消当前节点的扫码登录，再切换节点。"
		if a.offline != "" {
			message = "节点已离线，可以切换节点。原节点可能仍在等待扫码确认。"
		}
		alertBanner(c, iconAlert, message, p.warning, p.warningSoft, p.warningBorder, nil)
	}
	card(c, p).Padding(18).Gap(12).Children(func() {
		ui.Column(c).Gap(3).Children(func() {
			ui.Text(c, "连接远程节点").FontSize(heading).Bold()
			muted(c, "请使用已启用控制 API 的 UULink 服务。节点和令牌仅在本次运行期间保留。")
		})
		if tiny {
			field(c, p, "节点名称", "可选，默认使用主机地址", &a.draft.Name)
			field(c, p, "API 地址", "https://example.com", &a.draft.URL)
		} else {
			ui.Row(c).Gap(12).Children(func() {
				fieldColumn(c, p, "节点名称", "可选，默认使用主机地址", &a.draft.Name, false)
				fieldColumn(c, p, "API 地址", "https://example.com", &a.draft.URL, false)
			})
		}
		field(c, p, "API 令牌", "填写配置中的 api.token", &a.draft.Token).Password()
		ui.Row(c).Justify(ui.End).PaddingTop(2).Children(func() {
			primaryWithIcon(c, iconLink, "验证并连接").Height(35).PaddingX(16).
				Disabled(blockSwitch).OnClick(a.addNode)
		})
	})
}

func (a *app) accountView(c *ui.Context, p palette) {
	card(c, p).MaxWidth(460).FillWidth().AlignSelf(ui.Center).AlignItems(ui.Center).Padding(28, 24).Gap(14).Children(func() {
		ui.Box(c).Size(52, 52).Radius(16).Background(p.accentSoft).Border(1, p.accentBorder).Center().Children(func() {
			ic := iconNavAccount
			if a.qrImage != nil {
				ic = iconQR
			}
			ui.Icon(c, ic).FontSize(24).TextColor(p.accentText)
		})
		ui.Column(c).AlignItems(ui.Center).Gap(4).Children(func() {
			ui.Text(c, "UU 远程账号").FontSize(17).Bold()
			muted(c, "所属节点 · "+first(a.node.Name, "当前节点"))
		})
		switch {
		case a.qrImage != nil:
			ui.Box(c).Padding(6).Radius(12).Background(ui.Hex("#FFFFFF")).Border(1, p.border).Children(func() {
				ui.Image(c, a.qrImage).Size(200, 200).Radius(6)
			})
			if a.QR.Status == "scanned" {
				statusPill(c, "已扫码，请在手机上确认登录", p.success, p.successSoft, p.successBorder)
			} else {
				statusPill(c, "请用 UU 远程 App 扫码登录", p.accentText, p.accentSoft, p.accentBorder)
			}
			secondaryButton(c, p, nil, "取消登录").Disabled(a.busy).OnClick(func() {
				a.qrImage, a.QR = nil, qrState{}
				if a.offline != "" {
					a.problem = "已停止本地扫码等待，无法确认原节点是否取消登录。"
					return
				}
				a.change("POST", "auth/qr/cancel", nil, func() {})
			})
		case a.loggedIn():
			userID := first(a.account.UserID, a.UserID)
			statusPill(c, "已登录", p.success, p.successSoft, p.successBorder)
			ui.Row(c).Padding(9, 12).Gap(10).Radius(9).AlignItems(ui.Center).
				Background(p.subtle).Border(1, p.border).Children(func() {
				ui.Text(c, "用户 ID").FontSize(micro).FontWeight(600).TextColor(p.textMuted)
				ui.Text(c, userID).Font("monospace").FontSize(body).FontWeight(650).FontFeatures("tnum").Selectable()
				copyBtn := ghostButton(c, p, iconCopy, "").Tooltip("复制用户 ID").Size(26, 26).Padding(0)
				copyBtn.OnClick(func() {
					c.WriteClipboard(userID)
					c.Toast("已复制用户 ID")
				})
			})
		case a.checkingAccount:
			muted(c, "正在验证登录状态…")
		default:
			message := "登录后可查看同账号在线设备，或使用验证码连接隧道。"
			if a.account.Error != "" {
				message = "无法验证登录状态 · " + a.account.Error
			} else if a.HasJWT {
				message = "登录已失效，请重新扫码登录。"
			}
			muted(c, message).TextAlign(ui.Center)
			primaryWithIcon(c, iconQR, "扫码登录").Height(36).PaddingX(20).Disabled(a.busy).OnClick(a.login)
		}
		if a.HasJWT && a.qrImage == nil {
			dangerButton(c, p, nil, "退出登录").Height(34).PaddingX(16).Disabled(a.busy).OnClick(func() {
				a.change("POST", "auth/logout", nil, func() {
					a.HasJWT, a.UserID = false, ""
					a.resetAccount()
				})
			})
		}
	})
}

func devicePlatformIcon(platform int) *ui.SVG {
	if platform == 3 {
		return iconPhone
	}
	return iconNavDevices
}

func (a *app) devicesView(c *ui.Context, p palette) {
	if !a.loggedIn() {
		card(c, p).AlignItems(ui.Center).Padding(32, 24).Gap(12).Children(func() {
			ui.Box(c).Size(44, 44).Radius(12).Background(p.subtle).Center().Children(func() {
				ui.Icon(c, iconNavDevices).FontSize(20).TextColor(p.textMuted)
			})
			ui.Text(c, "需要登录账号").FontSize(heading).Bold()
			muted(c, "登录后可查看并直连同账号下的在线设备。")
			primary(c, "前往登录").OnClick(func() { a.open("账号") })
		})
		return
	}
	if !a.busy && len(a.devices.Devices) == 0 {
		card(c, p).AlignItems(ui.Center).Padding(32, 24).Gap(8).Children(func() {
			ui.Icon(c, iconNavDevices).FontSize(24).TextColor(p.textMuted)
			ui.Text(c, "暂无设备").FontSize(heading).Bold()
			muted(c, "当前账号下未发现可用设备，可点击右上角刷新重试。")
		})
		return
	}
	card(c, p).Padding(0).Gap(0).Children(func() {
		for idx, d := range a.devices.Devices {
			online := strings.EqualFold(d.Status, "online") || strings.EqualFold(d.Status, "connected")
			row := ui.Row(c.Key(d.DeviceID)).Padding(14, 18).Gap(13).AlignItems(ui.Center)
			if idx > 0 {
				row.BorderWidth(1, 0, 0, 0).BorderColor(p.border)
			}
			row.Children(func() {
				iconBg, iconFg := p.subtle, p.textMuted
				if online {
					iconBg, iconFg = p.accentSoft, p.accentText
				}
				ui.Box(c).Size(38, 38).Radius(10).Background(iconBg).Center().Shrink(0).Children(func() {
					ui.Icon(c, devicePlatformIcon(d.Platform)).FontSize(18).TextColor(iconFg)
				})
				ui.Column(c).Gap(4).Grow(1).MinWidth(0).Children(func() {
					ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, first(d.Alias, d.DeviceID)).FontSize(14.5).FontWeight(650).SingleLine()
						if d.IsCurrent {
							pill(c, "当前设备", p.accentText, p.accentSoft, p.accentBorder)
						}
					})
					ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
						if online {
							statusPill(c, "在线", p.success, p.successSoft, p.successBorder)
						} else {
							label := d.Status
							if strings.EqualFold(label, "offline") || strings.EqualFold(label, "disconnected") {
								label = "离线"
							}
							statusPill(c, label, p.textMuted, p.subtle, p.border)
						}
						ui.Text(c, d.DeviceID).Font("monospace").FontSize(micro).TextColor(p.textMuted).Selectable()
						if d.VersionName != "" {
							ui.Text(c, "v"+strings.TrimPrefix(d.VersionName, "v")).Font("monospace").FontSize(micro).TextColor(p.textMuted)
						}
					})
				})
				if !d.IsCurrent {
					secondaryButton(c, p, iconLink, "连接").Height(32).PaddingX(13).
						OnClick(func() { a.startForm(2, d.DeviceID) })
				}
			})
		}
	})
}

func mappingEndpoints(m auth.PortMapping) (proto, local, remote string) {
	proto = strings.ToUpper(first(m.Protocol, "tcp"))
	if m.Range != "" {
		return proto, m.Range, ""
	}
	local = fmt.Sprintf("%s:%s", first(m.LocalHost, "127.0.0.1"), first(m.LocalRange, strconv.Itoa(m.LocalPort)))
	remote = fmt.Sprintf("%s:%s", first(m.RemoteHost, "127.0.0.1"), first(m.RemoteRange, strconv.Itoa(m.RemotePort)))
	return proto, local, remote
}

func (a *app) mappingsView(c *ui.Context, p palette, tiny bool) {
	if !a.loaded {
		if !a.busy {
			card(c, p).AlignItems(ui.Center).Padding(28, 20).Gap(10).Children(func() {
				muted(c, "未能加载端口映射配置。")
				secondaryButton(c, p, iconRefresh, "重新加载").OnClick(a.loadMappings)
			})
		}
		return
	}
	// Existing rules card
	card(c, p).Padding(0).Gap(0).Children(func() {
		ui.Row(c).Padding(13, 18).Gap(10).AlignItems(ui.Center).BorderWidth(0, 0, 1, 0).BorderColor(p.border).Children(func() {
			ui.Column(c).Gap(2).Grow(1).Children(func() {
				ui.Text(c, "默认映射规则").FontSize(heading).Bold()
				muted(c, "新启动隧道时自动生效，修改不会中断已建立的连接。")
			})
		})
		if len(a.mappings) == 0 {
			ui.Row(c).Padding(18).Center().Children(func() {
				muted(c, "暂无默认映射规则，可在下方添加。")
			})
		} else {
			for i, m := range a.mappings {
				proto, local, remote := mappingEndpoints(m)
				row := ui.Row(c.Key(i)).Padding(11, 18).Gap(10).AlignItems(ui.Center)
				if i > 0 {
					row.BorderWidth(1, 0, 0, 0).BorderColor(p.border)
				}
				row.Children(func() {
					protoPill(c, p, proto)
					ui.Row(c).Gap(8).AlignItems(ui.Center).Grow(1).MinWidth(0).Children(func() {
						ui.Text(c, local).Font("monospace").FontSize(body).FontFeatures("tnum").Selectable()
						if remote != "" {
							ui.Icon(c, iconArrowRight).FontSize(13).TextColor(p.textMuted).Shrink(0)
							ui.Text(c, remote).Font("monospace").FontSize(body).FontFeatures("tnum").TextColor(p.textSecondary).Selectable()
						}
					})
					dangerButton(c, p, iconTrash, "移除").Height(28).PaddingX(10).Disabled(a.busy).OnClick(func() {
						a.saveMappings(slices.Delete(slices.Clone(a.mappings), i, i+1))
					})
				})
			}
		}
	})

	// Add mapping card (compact 2x2 grid on desktop)
	card(c, p).Padding(18).Gap(12).Children(func() {
		m := &a.mapping
		if m.Protocol == "" {
			m.Protocol = "tcp"
		}
		protoIdx := 0
		if strings.EqualFold(m.Protocol, "udp") {
			protoIdx = 1
		}
		ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "添加映射").FontSize(heading).Bold().Grow(1)
			a.freePortButton(c, p, m.LocalHost, protoIdx, &m.LocalRange)
			if protoSegmented(c, p, &protoIdx).Changed() {
				m.Protocol = []string{"tcp", "udp"}[protoIdx]
			}
		})
		if tiny {
			field(c, p, "本地监听地址", "127.0.0.1", &m.LocalHost)
			field(c, p, "本地端口", "例如 8080 或 9000-9005", &m.LocalRange)
			field(c, p, "对端目标地址", "127.0.0.1", &m.RemoteHost)
			field(c, p, "对端端口", "例如 80 或 8000-8005", &m.RemoteRange)
		} else {
			ui.Row(c).Gap(12).Children(func() {
				fieldColumn(c, p, "本地监听地址", "127.0.0.1", &m.LocalHost, false)
				fieldColumn(c, p, "本地端口", "例如 8080 或 9000-9005", &m.LocalRange, false)
			})
			ui.Row(c).Gap(12).Children(func() {
				fieldColumn(c, p, "对端目标地址", "127.0.0.1", &m.RemoteHost, false)
				fieldColumn(c, p, "对端端口", "例如 80 或 8000-8005", &m.RemoteRange, false)
			})
		}
		ui.Row(c).Justify(ui.End).PaddingTop(2).Children(func() {
			primaryWithIcon(c, iconPlus, "添加并保存").Height(35).PaddingX(16).Disabled(a.busy).OnClick(func() {
				a.saveMappings(append(slices.Clone(a.mappings), *m))
			})
		})
	})
}

func (a *app) logsView(c *ui.Context, p palette) {
	// Filter toolbar
	ui.Row(c).Gap(10).AlignItems(ui.Center).Wrap().Children(func() {
		ui.SearchField(c, &a.filter).Placeholder("筛选日志内容或级别").Label("筛选日志").Height(34).Grow(1).MinWidth(200)
		ui.Row(c).Padding(3).Gap(2).Radius(9).Background(p.subtle).Border(1, p.border).Shrink(0).Children(func() {
			for _, lv := range []struct{ key, label string }{
				{"", "全部"}, {"INFO", "INFO"}, {"WARN", "WARN"}, {"ERROR", "ERROR"},
			} {
				active := a.logLevel == lv.key
				btn := ui.ButtonBase(c.Key("lv:" + lv.key)).Label("级别 " + lv.label).Height(26).PaddingX(9).Radius(6).Center().TextColor(p.textMuted)
				if active {
					btn.Background(p.card).TextColor(p.text).Shadow(0, 1, 2, 0, p.navShadow)
				} else if btn.Hovered() {
					btn.TextColor(p.text)
				}
				btn.Children(func() {
					ui.Text(c, lv.label).FontSize(micro).FontWeight(600).SingleLine()
				}).OnClick(func() { a.logLevel = lv.key })
			}
		})
	})

	entries := slices.Clone(a.Entries)
	filter := strings.ToLower(a.filter)
	entries = slices.DeleteFunc(entries, func(e logging.Entry) bool {
		if a.logLevel != "" && !strings.EqualFold(e.Level, a.logLevel) {
			return true
		}
		return filter != "" && !strings.Contains(strings.ToLower(e.Level+" "+e.Message), filter)
	})

	ui.Column(c).Grow(1).Radius(12).Background(p.card).Border(1, p.border).
		Shadow(0, 1, 3, 0, p.cardShadow).MarginBottom(18).Children(func() {
		// Log viewport header
		ui.Row(c).Padding(8, 14).Gap(8).AlignItems(ui.Center).Background(p.subtle).Radius(11, 11, 0, 0).
			BorderWidth(0, 0, 1, 0).BorderColor(p.border).Children(func() {
			ui.Icon(c, iconNavLogs).FontSize(13.5).TextColor(p.textMuted)
			ui.Text(c, fmt.Sprintf("共 %d 条日志", len(entries))).FontSize(micro).FontWeight(600).TextColor(p.textSecondary)
			ui.Spacer(c)
			if len(entries) > 0 {
				ghostButton(c, p, iconCopy, "复制").Height(24).PaddingX(8).OnClick(func() {
					var b strings.Builder
					for i := len(entries) - 1; i >= 0; i-- {
						e := entries[i]
						fmt.Fprintf(&b, "%s [%s] %s\n", e.Timestamp, e.Level, e.Message)
					}
					c.WriteClipboard(b.String())
					c.Toast("已复制日志")
				})
			}
		})
		ui.List(c, nil, len(entries), func(i int) {
			e := entries[len(entries)-1-i]
			stamp := e.Timestamp
			if ts, err := time.Parse(time.RFC3339, stamp); err == nil {
				stamp = ts.Local().Format("15:04:05")
			}
			lvFg, lvBg := p.accentText, p.accentSoft
			msgColor := p.text
			switch strings.ToUpper(e.Level) {
			case "ERROR":
				lvFg, lvBg = p.danger, p.dangerSoft
				msgColor = p.danger
			case "WARN":
				lvFg, lvBg = p.warning, p.warningSoft
				msgColor = p.warning
			case "DEBUG":
				lvFg, lvBg = p.textMuted, p.subtle
				msgColor = p.textMuted
			}
			row := ui.Row(c).Padding(7, 14).Gap(10).AlignItems(ui.Start)
			if i > 0 {
				row.BorderWidth(1, 0, 0, 0).BorderColor(p.border.Alpha(.55))
			}
			row.Children(func() {
				ui.Text(c, stamp).Font("monospace").FontSize(12).FontFeatures("tnum").TextColor(p.textMuted).Shrink(0)
				ui.Row(c).Width(50).Height(19).Radius(5).Center().Background(lvBg).Shrink(0).Children(func() {
					ui.Text(c, strings.ToUpper(e.Level)).Font("monospace").FontSize(10.5).FontWeight(700).TextColor(lvFg).SingleLine()
				})
				ui.Text(c, e.Message).Font("monospace").FontSize(12.5).TextColor(msgColor).Selectable().Grow(1)
			})
		}).Grow(1).PaddingBottom(6).Children(func() {
			if len(entries) == 0 {
				ui.Column(c).Grow(1).Center().Padding(32).Gap(6).Children(func() {
					ui.Icon(c, iconNavLogs).FontSize(22).TextColor(p.textMuted)
					muted(c, "暂无匹配的日志")
				})
			}
		})
	})
}
