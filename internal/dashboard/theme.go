package dashboard

import (
	_ "embed"
	"sync"

	"github.com/egoist/mygo/ui"
)

//go:embed icon.png
var logoPNG []byte

var (
	logoOnce sync.Once
	logoImg  *ui.Bitmap
)

func brandLogo() *ui.Bitmap {
	logoOnce.Do(func() {
		img, err := ui.DecodeBitmap(logoPNG)
		if err == nil {
			logoImg = img
		}
	})
	return logoImg
}

const (
	micro         = 11.5
	small         = 12.5
	body          = 13.5
	heading       = 15.5
	pageTitleSize = 18
	maxWidth      = 1040
	toolbarHeight = 56
	inputHeight   = 36
)

type palette struct {
	canvas        ui.Color
	sidebar       ui.Color
	sidebarBorder ui.Color
	card          ui.Color
	cardShadow    ui.Color
	subtle        ui.Color
	subtleHover   ui.Color
	border        ui.Color
	borderStrong  ui.Color
	text          ui.Color
	textSecondary ui.Color
	textMuted     ui.Color
	accent        ui.Color
	accentHover   ui.Color
	accentText    ui.Color
	accentSoft    ui.Color
	accentBorder  ui.Color
	success       ui.Color
	successSoft   ui.Color
	successBorder ui.Color
	warning       ui.Color
	warningSoft   ui.Color
	warningBorder ui.Color
	danger        ui.Color
	dangerSoft    ui.Color
	dangerBorder  ui.Color
	udp           ui.Color
	udpSoft       ui.Color
	navActiveBg   ui.Color
	navActiveBr   ui.Color
	navHoverBg    ui.Color
	navShadow     ui.Color
}

func blueWhitePalette() palette {
	return palette{
		canvas:        ui.Hex("#F5F9FF"),
		sidebar:       ui.Hex("#EAF2FF"),
		sidebarBorder: ui.Hex("#D5E4FA"),
		card:          ui.Hex("#FFFFFF"),
		cardShadow:    ui.RGBA(16, 56, 118, .05),
		subtle:        ui.Hex("#F1F7FF"),
		subtleHover:   ui.Hex("#E4F0FF"),
		border:        ui.Hex("#DCE8F8"),
		borderStrong:  ui.Hex("#C3D6F2"),
		text:          ui.Hex("#0D203B"),
		textSecondary: ui.Hex("#385375"),
		textMuted:     ui.Hex("#637E9E"),
		accent:        ui.Hex("#1664D8"),
		accentHover:   ui.Hex("#1152B8"),
		accentText:    ui.Hex("#155BC4"),
		accentSoft:    ui.Hex("#E8F2FF"),
		accentBorder:  ui.RGBA(22, 100, 216, .24),
		success:       ui.Hex("#0A875D"),
		successSoft:   ui.Hex("#E8F7F1"),
		successBorder: ui.RGBA(10, 135, 93, .24),
		warning:       ui.Hex("#B56208"),
		warningSoft:   ui.Hex("#FEF5E6"),
		warningBorder: ui.RGBA(181, 98, 8, .24),
		danger:        ui.Hex("#CF2E43"),
		dangerSoft:    ui.Hex("#FDECEF"),
		dangerBorder:  ui.RGBA(207, 46, 67, .24),
		udp:           ui.Hex("#0284C7"),
		udpSoft:       ui.Hex("#E6F5FE"),
		navActiveBg:   ui.Hex("#FFFFFF"),
		navActiveBr:   ui.Hex("#D0E2FC"),
		navHoverBg:    ui.RGBA(255, 255, 255, .62),
		navShadow:     ui.RGBA(22, 100, 216, .10),
	}
}

func buildTheme(c *ui.Context, p palette) *ui.Theme {
	t := ui.LightTheme().WithPreferences(c.Preferences()).WithAccent(p.accent)
	t.Background = p.canvas
	t.Surface = p.card
	t.SurfaceHover = p.subtleHover
	t.SurfacePressed = p.subtle
	t.Border = p.borderStrong
	t.Text = p.text
	t.TextMuted = p.textMuted
	t.Success = p.success
	t.Warning = p.warning
	t.Danger = p.danger
	t.FontSize = body
	t.Radius = 8
	return t
}

func muted(c *ui.Context, s string) ui.Element {
	return ui.Text(c, s).FontSize(small).TextColor(c.Theme().TextMuted)
}

func card(c *ui.Context, p palette) ui.Element {
	return ui.Column(c).Padding(18).Gap(12).Radius(12).
		Border(1, p.border).Background(p.card).
		Shadow(0, 1, 3, 0, p.cardShadow)
}

func field(c *ui.Context, p palette, title, hint string, value *string) ui.Element {
	var input ui.Element
	ui.Column(c.Key("field:" + title)).Gap(6).Children(func() {
		ui.Text(c, title).FontSize(small).FontWeight(550).TextColor(p.textSecondary)
		input = ui.TextInput(c.Key(title), value).Label(title).Placeholder(hint).
			Height(inputHeight).Radius(8)
	})
	return input
}

func fieldColumn(c *ui.Context, p palette, title, hint string, value *string, password bool) ui.Element {
	var input ui.Element
	ui.Column(c.Key("col:" + title)).Basis(0).Grow(1).MinWidth(0).Children(func() {
		input = field(c, p, title, hint, value)
		if password {
			input.Password()
		}
	})
	return input
}

func protoSegmented(c *ui.Context, p palette, selected *int) ui.Element {
	labels := []string{"TCP", "UDP"}
	seg := ui.SegmentedBase(c, selected, len(labels))
	seg.Track.Label("协议").Padding(3).Radius(8).Background(p.subtle).Border(1, p.border).Shrink(0).Children(func() {
		for i, name := range labels {
			opt := seg.Segment(i).Label(name).Height(26).PaddingX(11).Radius(6).Center().TextColor(p.textMuted)
			if *selected == i {
				fg := p.accentText
				if i == 1 {
					fg = p.udp
				}
				opt.Background(p.card).TextColor(fg).Shadow(0, 1, 2, 0, p.navShadow)
			} else if opt.Hovered() {
				opt.TextColor(p.text)
			}
			opt.Children(func() {
				ui.Text(c, name).Font("monospace").FontSize(micro).FontWeight(650).SingleLine()
			})
		}
	})
	return seg.Track
}

func primary(c *ui.Context, label string) ui.Element {
	return ui.PrimaryButton(c, label).Height(34).PaddingX(14).Radius(8).FontWeight(600)
}

func primaryWithIcon(c *ui.Context, icon *ui.SVG, label string) ui.Element {
	return ui.PrimaryButton(c, "").Label(label).Height(34).PaddingX(14).Radius(8).FontWeight(600).
		Children(func() {
			ui.Icon(c, icon).FontSize(14)
			ui.Text(c, label).SingleLine().FontSize(body).FontWeight(600)
		})
}

func secondaryButton(c *ui.Context, p palette, icon *ui.SVG, label string) ui.Element {
	b := ui.ButtonBase(c).Label(label).Height(34).PaddingX(13).Gap(6).Radius(8).
		Background(p.card).Border(1, p.borderStrong).TextColor(p.text).Center()
	if b.Hovered() {
		b.Background(p.subtle).Border(1, p.accentBorder)
	}
	b.Children(func() {
		if icon != nil {
			ui.Icon(c, icon).FontSize(14).TextColor(p.textSecondary)
		}
		ui.Text(c, label).SingleLine().FontSize(body).FontWeight(550)
	})
	return b
}

func ghostButton(c *ui.Context, p palette, icon *ui.SVG, label string) ui.Element {
	b := ui.ButtonBase(c).Label(label).Height(30).PaddingX(10).Gap(5).Radius(7).
		TextColor(p.textSecondary).Center()
	if b.Hovered() {
		b.Background(p.accentSoft).TextColor(p.accentText)
	}
	b.Children(func() {
		if icon != nil {
			ui.Icon(c, icon).FontSize(14)
		}
		if label != "" {
			ui.Text(c, label).SingleLine().FontSize(small).FontWeight(500)
		}
	})
	return b
}

func dangerButton(c *ui.Context, p palette, icon *ui.SVG, label string) ui.Element {
	b := ui.ButtonBase(c).Label(label).Height(30).PaddingX(11).Gap(5).Radius(7).
		Background(p.dangerSoft).Border(1, p.dangerBorder).TextColor(p.danger).Center()
	if b.Hovered() {
		b.Border(1, p.danger)
	}
	b.Children(func() {
		if icon != nil {
			ui.Icon(c, icon).FontSize(13)
		}
		ui.Text(c, label).SingleLine().FontSize(small).FontWeight(550)
	})
	return b
}

func statusDot(c *ui.Context, color ui.Color, size float32) {
	ui.Box(c).Size(size, size).Radius(size / 2).Background(color).Shrink(0)
}

func pill(c *ui.Context, text string, fg, bg, border ui.Color) ui.Element {
	e := ui.Row(c).Height(22).PaddingX(8).Gap(5).Radius(999).AlignItems(ui.Center).
		Background(bg).Shrink(0)
	if border != ui.Transparent {
		e.Border(1, border)
	}
	e.Children(func() {
		ui.Text(c, text).FontSize(micro).FontWeight(600).TextColor(fg).SingleLine()
	})
	return e
}

func statusPill(c *ui.Context, text string, fg, bg, border ui.Color) ui.Element {
	e := ui.Row(c).Height(24).PaddingX(9).Gap(6).Radius(999).AlignItems(ui.Center).
		Background(bg).Border(1, border).Shrink(0)
	e.Children(func() {
		statusDot(c, fg, 6)
		ui.Text(c, text).FontSize(micro).FontWeight(600).TextColor(fg).SingleLine()
	})
	return e
}

func protoPill(c *ui.Context, p palette, proto string) {
	fg, bg := p.accentText, p.accentSoft
	if proto == "UDP" {
		fg, bg = p.udp, p.udpSoft
	}
	ui.Row(c).Height(20).PaddingX(7).Radius(5).AlignItems(ui.Center).Background(bg).Shrink(0).Children(func() {
		ui.Text(c, proto).Font("monospace").FontSize(11).FontWeight(650).TextColor(fg).SingleLine()
	})
}

func alertBanner(c *ui.Context, icon *ui.SVG, text string, fg, bg, border ui.Color, onDismiss func()) {
	ui.Row(c).Padding(10, 12).Gap(9).Radius(9).AlignItems(ui.Center).
		Background(bg).Border(1, border).Children(func() {
		ui.Icon(c, icon).FontSize(15).TextColor(fg).Shrink(0)
		ui.Text(c, text).FontSize(small).TextColor(fg).Grow(1).Selectable()
		if onDismiss != nil {
			closeBtn := ui.ButtonBase(c).Label("关闭提示").Size(22, 22).Radius(6).Center().TextColor(fg)
			if closeBtn.Hovered() {
				closeBtn.Background(fg.Alpha(.12))
			}
			closeBtn.Children(func() { ui.Icon(c, iconClose).FontSize(12) }).OnClick(onDismiss)
		}
	})
}
