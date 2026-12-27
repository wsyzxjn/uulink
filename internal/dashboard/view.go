package dashboard

import (
	"fmt"
	"runtime"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// Run starts the standalone API client, including in a browser.
func Run() error {
	return newApp(Node{}).run(nil)
}

func (a *app) run(ready func(*mygo.Window)) error {
	mygo.App.SetName("UULink")
	mygo.Theme.SetSource(mygo.ThemeLight)
	mygo.App.WhenReady(func() {
		opts := mygo.WindowOptions{
			Title: "UULink", Width: 980, Height: 640, MinWidth: 680, MinHeight: 480,
			BackgroundColor: "#F5F9FF",
			Content:         ui.View(a.view),
		}
		if runtime.GOOS == "darwin" {
			opts.TitleBarStyle = mygo.TitleBarHiddenInset
			opts.TrafficLightPosition = &mygo.Point{X: 20, Y: 22}
			opts.Vibrancy = mygo.VibrancySidebar
		}
		win := mygo.NewWindow(opts)
		a.update = win.Update
		if ready != nil {
			ready(win)
		}
	})
	return mygo.App.Run()
}

type navItem struct {
	label string
	icon  *ui.SVG
	group int
}

var navItems = []navItem{
	{label: "隧道", icon: iconNavTunnels, group: 0},
	{label: "设备", icon: iconNavDevices, group: 0},
	{label: "端口映射", icon: iconNavMappings, group: 0},
	{label: "日志", icon: iconNavLogs, group: 0},
	{label: "节点", icon: iconNavNodes, group: 1},
	{label: "账号", icon: iconNavAccount, group: 1},
}

func (a *app) nodeStateColors(p palette) (string, ui.Color) {
	if a.node.URL == "" {
		return "未连接", p.textMuted
	}
	if a.offline != "" {
		return "连接中断", p.danger
	}
	if a.APIVersion == 0 {
		return "连接中", p.warning
	}
	return "在线", p.success
}

func (a *app) nodeStatusCompact(c *ui.Context, p palette) {
	if a.node.URL == "" {
		muted(c, "未连接节点")
		return
	}
	label, color := a.nodeStateColors(p)
	ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
		statusDot(c, color, 7)
		ui.Text(c, a.node.Name).FontSize(small).FontWeight(600).SingleLine().Grow(1).MinWidth(0).Tooltip(a.node.Name)
		ui.Text(c, label).FontSize(micro).FontWeight(600).TextColor(color).SingleLine()
	})
}

func (a *app) sidebar(c *ui.Context, p palette, panel ui.Element, width float32) {
	tint := p.sidebar
	if c.Vibrancy() {
		tint = tint.Alpha(.84)
	}
	// AppKit reports a zero inset when the traffic lights are hidden.
	top := max(16, c.TitleBar().Bottom+12)
	panel.Width(width).FillHeight().Background(tint).BorderWidth(0, 1, 0, 0).BorderColor(p.sidebarBorder).Children(func() {
		ui.Row(c).Padding(top, 16, 10, 16).Gap(9).AlignItems(ui.Center).Shrink(0).DragWindow().Children(func() {
			if logo := brandLogo(); logo != nil {
				ui.Image(c, logo).Size(22, 22).Radius(6).Shrink(0)
			}
			ui.Text(c, "UULink").FontSize(16.5).Bold().LetterSpacing(-0.2).SingleLine()
		})
		ui.Scroll(c).Grow(1).Padding(6, 10, 10, 10).Gap(3).DragWindow().Children(func() {
			ui.Text(c, "工作区").FontSize(11).FontWeight(600).TextColor(p.textMuted).Padding(4, 10, 4, 10)
			for _, item := range navItems {
				if item.label == "节点" {
					ui.Divider(c).Background(p.sidebarBorder).Margin(8, 8)
					ui.Text(c, "系统").FontSize(11).FontWeight(600).TextColor(p.textMuted).Padding(2, 10, 4, 10)
				}
				selected := a.page == item.label || (item.label == "隧道" && a.page == "新建隧道")
				disabled := a.busy || (a.node.URL == "" && item.label != "节点")
				b := ui.ButtonBase(c.Key(item.label)).Label(item.label).Height(34).PaddingX(10).Gap(9).
					Justify(ui.Start).AlignItems(ui.Center).Radius(8).TextColor(p.textSecondary).Disabled(disabled)
				weight := 500
				iconColor := p.textMuted
				if selected {
					b.Background(p.navActiveBg).Border(1, p.navActiveBr).TextColor(p.accentText).Shadow(0, 1, 4, 0, p.navShadow)
					weight = 600
					iconColor = p.accentText
				} else if b.Hovered() {
					b.Background(p.navHoverBg).TextColor(p.accentText)
					iconColor = p.accentText
				}
				if !c.Preferences().ReduceMotion {
					b.Transition(ui.ElementTransition{Colors: true, Duration: 140 * time.Millisecond})
				}
				b.Children(func() {
					ui.Icon(c, item.icon).FontSize(15.5).TextColor(iconColor).Shrink(0)
					ui.Text(c, item.label).FontSize(body).FontWeight(weight).SingleLine().Grow(1)
					switch item.label {
					case "隧道":
						if a.Active > 0 {
							badgeBg, badgeFg := p.accentSoft, p.accentText
							ui.Row(c).Height(19).PaddingX(6.5).Radius(999).AlignItems(ui.Center).Background(badgeBg).Shrink(0).Children(func() {
								ui.Text(c, fmt.Sprint(a.Active)).FontSize(11).FontWeight(650).FontFeatures("tnum").TextColor(badgeFg).SingleLine()
							})
						}
					case "端口映射":
						if a.Mappings > 0 {
							ui.Text(c, fmt.Sprint(a.Mappings)).FontSize(micro).FontFeatures("tnum").TextColor(p.textMuted).SingleLine()
						}
					case "账号":
						if a.loggedIn() {
							statusDot(c, p.success, 7)
						}
					}
				}).OnClick(func() {
					a.menuOpen = false
					a.open(item.label)
				})
			}
		})
		ui.Column(c).Padding(8, 10, 12, 10).Shrink(0).Children(func() {
			label, color := a.nodeStateColors(p)
			cardBtn := ui.ButtonBase(c).Label("当前节点状态").Padding(10, 11).Radius(10).
				Background(p.navActiveBg).Border(1, p.sidebarBorder).TextColor(p.text)
			if cardBtn.Hovered() {
				cardBtn.Border(1, p.accentBorder)
			}
			cardBtn.Children(func() {
				ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
					ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
						statusDot(c, color, 7)
						name := first(a.node.Name, "未连接节点")
						ui.Text(c, name).FontSize(small).FontWeight(600).SingleLine().Grow(1).MinWidth(0).Tooltip(name)
						ui.Text(c, label).FontSize(11).FontWeight(600).TextColor(color).SingleLine()
					})
					sub := a.Hostname
					if sub == "" && a.node.URL != "" {
						sub = a.node.URL
					}
					if sub != "" {
						ui.Text(c, sub).FontSize(micro).TextColor(p.textMuted).SingleLine().Tooltip(sub)
					}
				})
			}).OnClick(func() {
				a.menuOpen = false
				a.open("节点")
			})
		})
	})
}

func (a *app) pageHeader(c *ui.Context, p palette, pad float32) {
	title := a.page
	if title == "隧道" {
		title = "隧道管理"
	}
	ui.Row(c).Height(toolbarHeight).Shrink(0).PaddingX(pad).Gap(10).AlignItems(ui.Center).
		Background(p.card).BorderWidth(0, 0, 1, 0).BorderColor(p.border).DragWindow().Children(func() {
		ui.Text(c, title).FontSize(pageTitleSize).Bold().LetterSpacing(-0.2).SingleLine()
		switch a.page {
		case "隧道":
			if len(a.Tunnels) > 0 {
				pill(c, fmt.Sprintf("%d 条", len(a.Tunnels)), p.textSecondary, p.subtle, p.border)
			}
		case "设备":
			if len(a.devices.Devices) > 0 {
				pill(c, fmt.Sprintf("%d 台", len(a.devices.Devices)), p.textSecondary, p.subtle, p.border)
			}
		case "端口映射":
			if a.loaded && len(a.mappings) > 0 {
				pill(c, fmt.Sprintf("%d 条规则", len(a.mappings)), p.textSecondary, p.subtle, p.border)
			}
		}
		ui.Spacer(c)
		if a.busy {
			ui.Spinner(c)
		}
		switch a.page {
		case "新建隧道":
			secondaryButton(c, p, nil, "取消").Height(30).PaddingX(12).Disabled(a.busy).OnClick(func() { a.open("隧道") })
		case "隧道":
			ghostButton(c, p, iconRefresh, "刷新").Tooltip("刷新隧道列表").OnClick(func() { a.next = time.Time{} })
			if len(a.Tunnels) > 0 {
				a.tunnelActions(c, p, true)
			}
		case "设备":
			if a.loggedIn() {
				secondaryButton(c, p, iconRefresh, "刷新设备").Height(30).PaddingX(11).Disabled(a.busy).OnClick(a.loadDevices)
			}
		case "端口映射":
			if a.loaded {
				ghostButton(c, p, iconRefresh, "刷新").Disabled(a.busy).OnClick(a.loadMappings)
			}
		case "日志":
			ghostButton(c, p, iconRefresh, "刷新").OnClick(func() { a.next = time.Time{} })
		}
	})
}

func (a *app) view(c *ui.Context) {
	a.refresh(c)
	w, _ := c.Size()
	p := blueWhitePalette()
	t := buildTheme(c, p)
	c.SetTheme(t)
	if c.Vibrancy() {
		c.Root().Background(ui.Transparent)
	}
	side := float32(208)
	if w < 840 {
		side = 184
	}
	if w < 640 {
		side = 0
	}
	ui.Row(c).Fill().AlignItems(ui.Stretch).Children(func() {
		if side > 0 {
			a.menuOpen = false
			a.sidebar(c, p, ui.Column(c), side)
		}
		ui.Column(c).Grow(1).MinWidth(0).Background(p.canvas).Children(func() {
			if side == 0 {
				ui.Row(c).Height(50).PaddingX(12).Gap(10).AlignItems(ui.Center).Background(p.card).
					BorderWidth(0, 0, 1, 0).BorderColor(p.border).Children(func() {
					if ghostButton(c, p, iconMenu, "菜单").Clicked() {
						a.menuOpen = true
					}
					if logo := brandLogo(); logo != nil {
						ui.Image(c, logo).Size(20, 20).Radius(5).Shrink(0)
					}
					ui.Text(c, "UULink").FontSize(heading).Bold().SingleLine()
					ui.Spacer(c)
					ui.Box(c).MaxWidthPercent(46).Children(func() { a.nodeStatusCompact(c, p) })
				})
				ui.DialogBase(c, &a.menuOpen, func(backdrop, panel ui.Element) {
					backdrop.Background(ui.RGBA(10, 18, 32, .34)).AlignItems(ui.Start)
					a.sidebar(c, p, panel, 214)
				})
			}
			a.workspace(c, p, w-side)
		})
	})
}

func (a *app) workspace(c *ui.Context, p palette, available float32) {
	tiny := available < 600
	pad := float32(24)
	if available < 740 {
		pad = 16
	}
	if tiny {
		pad = 12
	}
	a.pageHeader(c, p, pad)
	width := float32(maxWidth)
	if a.page != "隧道" && a.page != "日志" && a.page != "端口映射" {
		width = 760
	}
	ui.Column(c).Grow(1).FillWidth().MaxWidth(width+pad*2).AlignSelf(ui.Center).
		Padding(16, pad, 0, pad).Gap(12).Children(func() {
		if a.offline != "" && a.page != "节点" {
			alertBanner(c, iconAlert, "无法连接节点 · "+a.offline, p.danger, p.dangerSoft, p.dangerBorder, nil)
		}
		if a.problem != "" {
			alertBanner(c, iconAlert, a.problem, p.danger, p.dangerSoft, p.dangerBorder, func() { a.problem = "" })
		} else if a.notice != "" {
			alertBanner(c, iconCheck, a.notice, p.success, p.successSoft, p.successBorder, func() { a.notice = "" })
		}
		switch a.page {
		case "日志":
			a.logsView(c, p)
		case "隧道":
			a.tunnelsView(c, p, available-2*pad)
		default:
			ui.Scroll(c.Key(a.page)).Grow(1).Gap(14).MarginX(-6).Padding(2, 6, pad, 6).Children(func() {
				switch a.page {
				case "新建隧道":
					a.connectView(c, p, tiny)
				case "端口映射":
					a.mappingsView(c, p, tiny)
				case "设备":
					a.devicesView(c, p)
				case "节点":
					a.nodesView(c, p, tiny)
				case "账号":
					a.accountView(c, p)
				}
			})
		}
	})
}
