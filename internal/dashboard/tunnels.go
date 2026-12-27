package dashboard

import (
	"fmt"
	"math"
	"net/url"
	"strings"

	"github.com/egoist/mygo/ui"
)

func rate(v uint64) string {
	if v < 1024 {
		return fmt.Sprintf("%d B/s", v)
	}
	if v < 1024*1024 {
		return fmt.Sprintf("%.1f KB/s", float64(v)/1024)
	}
	if v < 1024*1024*1024 {
		return fmt.Sprintf("%.1f MB/s", float64(v)/(1024*1024))
	}
	return fmt.Sprintf("%.1f GB/s", float64(v)/(1024*1024*1024))
}

func (a *app) tunnelActions(c *ui.Context, p palette, compact bool) {
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		connect := secondaryButton(c, p, iconLink, "连接隧道").Disabled(a.busy)
		connect.OnClick(func() { a.startForm(0, "") })
		create := primaryWithIcon(c, iconPlus, "创建隧道").Disabled(a.busy)
		create.OnClick(func() { a.startForm(1, "") })
		if compact {
			connect.Height(30).PaddingX(10)
			create.Height(30).PaddingX(11)
		} else {
			connect.Height(36).PaddingX(16)
			create.Height(36).PaddingX(16)
		}
	})
}

// The empty view is a stack of cross-sections along a gently curved tunnel.
func tunnelArtwork() func(*ui.Painter, ui.Rect) {
	return func(p *ui.Painter, r ui.Rect) {
		blue, cyan := ui.Hex("#1664D8"), ui.Hex("#26C6EC")
		alphaBase := float32(.56)
		var ring ui.Path
		for i := 0; i < 44; i++ {
			t := float32(i) / 43
			phase := float64(t) * math.Pi
			waist := float32(math.Sin(phase))
			x := r.X + r.W*(.20+.60*t)
			y := r.Y + r.H*(.51+.095*float32(math.Sin(2*phase)))
			rx := r.W * (.148 - .068*waist)
			ry := r.H * (.355 - .185*waist)
			skew := r.W * (.082 - .155*t)
			ring.Reset().MoveTo(x+skew, y-ry).
				CubeTo(x+skew+rx*1.333, y-ry, x-skew+rx*1.333, y+ry, x-skew, y+ry).
				CubeTo(x-skew-rx*1.333, y+ry, x+skew-rx*1.333, y-ry, x+skew, y-ry).Close()
			p.StrokePath(&ring, 1.1, blue.Mix(cyan, t).Alpha(alphaBase-.18*waist))
		}
	}
}

func (a *app) tunnelSummaryBar(c *ui.Context, p palette, width float32) {
	var tx, rx uint64
	for _, v := range a.Tunnels {
		tx += v.Tx
		rx += v.Rx
	}
	ui.Row(c).Padding(11, 16).Gap(16).Radius(12).AlignItems(ui.Center).
		Background(p.card).Border(1, p.border).Shadow(0, 1, 2, 0, p.cardShadow).Shrink(0).Children(func() {
		// Active count
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			dotColor := p.textMuted
			if a.Active > 0 {
				dotColor = p.success
			}
			statusDot(c, dotColor, 7)
			ui.Text(c, "活动隧道").FontSize(small).TextColor(p.textMuted).SingleLine()
			ui.Text(c, fmt.Sprint(a.Active)).FontSize(14).FontWeight(700).FontFeatures("tnum").SingleLine()
		})
		ui.Box(c).Size(1, 16).Background(p.border)
		// Upload
		ui.Row(c).Gap(5).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, iconUpload).FontSize(13).TextColor(p.accentText).Shrink(0)
			ui.Text(c, "上传").FontSize(small).TextColor(p.textMuted).SingleLine()
			ui.Text(c, rate(tx)).Font("monospace").FontSize(small).FontWeight(650).FontFeatures("tnum").SingleLine()
		})
		ui.Box(c).Size(1, 16).Background(p.border)
		// Download
		ui.Row(c).Gap(5).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, iconDownload).FontSize(13).TextColor(p.success).Shrink(0)
			ui.Text(c, "下载").FontSize(small).TextColor(p.textMuted).SingleLine()
			ui.Text(c, rate(rx)).Font("monospace").FontSize(small).FontWeight(650).FontFeatures("tnum").SingleLine()
		})
		if width > 560 {
			ui.Spacer(c)
			proto := "SCTP"
			if a.QUIC {
				proto = "QUIC / SCTP"
			}
			platform := map[string]string{"darwin": "macOS", "windows": "Windows", "linux": "Linux"}[a.GOOS]
			meta := first(platform, a.GOOS)
			if a.Version != "" {
				meta += " · " + a.Version
			}
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				if meta != "" {
					ui.Text(c, meta).FontSize(micro).TextColor(p.textMuted).SingleLine()
				}
				pill(c, proto, p.accentText, p.accentSoft, p.accentBorder)
			})
		}
	})
}

func (a *app) tunnelsView(c *ui.Context, p palette, width float32) {
	if a.APIVersion == 0 {
		ui.Column(c).Grow(1).Center().Gap(12).Children(func() {
			if a.offline == "" {
				ui.Spinner(c)
				muted(c, "正在读取节点状态…")
			} else {
				muted(c, "当前无法读取节点状态，请检查节点配置或服务状态。")
				secondaryButton(c, p, iconNavNodes, "管理节点").OnClick(func() { a.open("节点") })
			}
		})
		return
	}
	a.tunnelSummaryBar(c, p, width)
	if len(a.Tunnels) == 0 {
		ui.Column(c).Grow(1).Center().Gap(10).PaddingBottom(28).Children(func() {
			ui.Box(c).Width(min(248, width*.75)).AspectRatio(2.1).Draw(tunnelArtwork()).MarginBottom(4)
			ui.Text(c, "暂无隧道").FontSize(18).Bold()
			muted(c, "创建隧道共享本地服务，或用连接 ID 接入已有隧道。").TextAlign(ui.Center)
			ui.Box(c).Height(6)
			a.tunnelActions(c, p, false)
		})
	} else {
		ui.Scroll(c.Key("tunnels")).Grow(1).Gap(12).MarginX(-4).Padding(2, 4, 20, 4).Children(func() {
			for _, v := range a.Tunnels {
				a.tunnelCard(c, p, v)
			}
		})
	}
}

func tunnelKindLabel(kind string) string {
	switch kind {
	case "share_serve":
		return "共享服务"
	case "share_join":
		return "接入隧道"
	case "connect":
		return "设备连接"
	case "serve":
		return "同账号服务"
	default:
		return kind
	}
}

func (a *app) tunnelCard(c *ui.Context, p palette, v tunnel) {
	state := map[string]string{"starting": "启动中", "running": "运行中", "reconnecting": "重连中", "error": "出错", "stopped": "已停止"}[v.Status]
	fg, bg, br := p.textMuted, p.subtle, p.border
	switch v.Status {
	case "running":
		fg, bg, br = p.success, p.successSoft, p.successBorder
	case "error":
		fg, bg, br = p.danger, p.dangerSoft, p.dangerBorder
	case "starting", "reconnecting":
		fg, bg, br = p.warning, p.warningSoft, p.warningBorder
	}
	path := "tunnels/" + url.PathEscape(v.ID)
	card(c.Key(v.ID), p).Padding(16, 18).Gap(12).Children(func() {
		// Header row: title + kind badge + status pill
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, v.Label).FontSize(15).FontWeight(650).SingleLine().Tooltip(v.Label)
			if kind := tunnelKindLabel(v.Kind); kind != "" {
				pill(c, kind, p.textSecondary, p.subtle, p.border)
			}
			if v.Official {
				pill(c, "官方模式", p.accentText, p.accentSoft, p.accentBorder)
			}
			ui.Spacer(c)
			statusPill(c, first(state, v.Status), fg, bg, br)
		})

		// Share credentials strip with one-click copy
		if v.Kind == "share_serve" && v.ShareID != "" {
			// The server supplies the complete join code, including both parts in dual mode.
			code := first(v.Code, v.CustomCode)
			ui.Row(c).Padding(9, 12).Gap(12).Radius(9).AlignItems(ui.Center).Wrap().
				Background(p.accentSoft).Border(1, p.accentBorder).Children(func() {
				ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Text(c, "连接 ID").FontSize(micro).FontWeight(600).TextColor(p.textMuted)
					ui.Text(c, v.ShareID).Font("monospace").FontSize(13.5).FontWeight(700).FontFeatures("tnum").TextColor(p.accentText).Selectable()
				})
				if code != "" {
					ui.Box(c).Size(1, 14).Background(p.accentBorder)
					ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
						ui.Text(c, "验证码").FontSize(micro).FontWeight(600).TextColor(p.textMuted)
						ui.Text(c, code).Font("monospace").FontSize(13.5).FontWeight(700).FontFeatures("tnum").TextColor(p.accentText).Selectable()
					})
				}
				ui.Spacer(c)
				copyBtn := ui.ButtonBase(c).Label("复制连接信息").Height(26).PaddingX(9).Gap(5).Radius(6).
					Background(p.card).Border(1, p.accentBorder).TextColor(p.accentText).Center()
				if copyBtn.Hovered() {
					copyBtn.Background(p.subtle)
				}
				copyBtn.Children(func() {
					ui.Icon(c, iconCopy).FontSize(12.5)
					ui.Text(c, "复制").FontSize(micro).FontWeight(600).SingleLine()
				}).OnClick(func() {
					text := "连接 ID: " + v.ShareID
					if code != "" {
						text += "  验证码: " + code
					}
					if v.AllowedPorts != "" {
						text += "  对端端口: " + v.AllowedPorts
					}
					c.WriteClipboard(text)
					c.Toast("已复制连接信息")
				})
			})
		}

		if v.AllowedPorts != "" {
			muted(c, "允许对端访问的端口 · "+v.AllowedPorts).Selectable()
		}

		// Port forwarding rules
		if len(v.Rules) > 0 {
			ui.Column(c).Gap(6).Children(func() {
				for i, r := range v.Rules {
					ui.Row(c.Key(i)).Padding(7, 10).Gap(9).Radius(8).AlignItems(ui.Center).
						Background(p.subtle).Children(func() {
						protoPill(c, p, strings.ToUpper(r.Protocol))
						ui.Text(c, fmt.Sprintf("%s:%d", r.LocalHost, r.LocalPort)).
							Font("monospace").FontSize(small).FontFeatures("tnum").TextColor(p.text).Selectable()
						ui.Icon(c, iconArrowRight).FontSize(12).TextColor(p.textMuted).Shrink(0)
						ui.Text(c, fmt.Sprintf("%s:%d", r.TargetHost, r.TargetPort)).
							Font("monospace").FontSize(small).FontFeatures("tnum").TextColor(p.textSecondary).Selectable()
					})
				}
			})
		}

		// Last error
		if v.LastError != "" {
			alertBanner(c, iconAlert, v.LastError, p.danger, p.dangerSoft, p.dangerBorder, nil)
		}

		// Telemetry + Actions footer
		ui.Row(c).Wrap().Gap(10).AlignItems(ui.Center).PaddingTop(2).Children(func() {
			if v.Status == "running" {
				ui.Row(c).Wrap().Gap(10).AlignItems(ui.Center).Children(func() {
					if v.Mode == "direct" {
						pill(c, "直连", p.success, p.successSoft, p.successBorder)
					} else if v.Mode == "relay" {
						pill(c, "中继", p.warning, p.warningSoft, p.warningBorder)
					}
					if v.RTT > 0 {
						ui.Text(c, fmt.Sprintf("%.0f ms", v.RTT)).Font("monospace").FontSize(small).FontWeight(600).FontFeatures("tnum").TextColor(p.textSecondary)
					}
					ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
						ui.Icon(c, iconUpload).FontSize(12).TextColor(p.textMuted)
						ui.Text(c, rate(v.Tx)).Font("monospace").FontSize(small).FontFeatures("tnum").TextColor(p.textSecondary)
					})
					ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
						ui.Icon(c, iconDownload).FontSize(12).TextColor(p.textMuted)
						ui.Text(c, rate(v.Rx)).Font("monospace").FontSize(small).FontFeatures("tnum").TextColor(p.textSecondary)
					})
				})
			}
			ui.Spacer(c)
			ui.Row(c).Gap(8).Children(func() {
				if v.ID != "primary" {
					secondaryButton(c, p, iconRestart, "重启").Height(30).PaddingX(11).Disabled(a.busy).
						OnClick(func() { a.change("POST", path+"/restart", nil, func() {}) })
				}
				label, ic := "停止", iconStop
				if v.Status == "stopped" || v.Status == "error" {
					label, ic = "移除", iconTrash
				}
				dangerButton(c, p, ic, label).Disabled(a.busy).
					OnClick(func() { a.change("DELETE", path, nil, func() {}) })
			})
		})
	})
}
