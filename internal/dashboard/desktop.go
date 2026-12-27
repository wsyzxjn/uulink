//go:build !js

package dashboard

import (
	"bytes"
	"image"
	"image/png"
	"log"

	"github.com/egoist/mygo"
	"golang.org/x/image/draw"
)

// RunDesktop opens the built-in node and keeps it running while hidden.
func RunDesktop(local Node) error {
	a := newApp(local)
	a.loadPorts = a.loadDesktopPorts
	return a.run(setupTray)
}

func setupTray(win *mygo.Window) {
	src, err := png.Decode(bytes.NewReader(logoPNG))
	if err != nil {
		log.Print(err)
		return
	}
	icon := image.NewRGBA(image.Rect(0, 0, 32, 32))
	draw.CatmullRom.Scale(icon, icon.Bounds(), src, src.Bounds(), draw.Src, nil)
	var data bytes.Buffer
	if err := png.Encode(&data, icon); err != nil {
		log.Print(err)
		return
	}

	show := func() { win.Show(); win.Focus() }
	_, err = mygo.NewTray(mygo.TrayOptions{ID: "uulink", Icon: data.Bytes(), ToolTip: "UULink",
		Menu: mygo.NewMenu([]*mygo.MenuItem{
			{Label: "打开 UULink", Click: func(*mygo.MenuItem, *mygo.Window) { show() }},
			mygo.Separator(),
			{Label: "退出并停止本机隧道", Role: mygo.RoleQuit},
		}),
	})
	if err != nil {
		log.Print(err)
		return
	}
	mygo.App.OnActivate(func(visible bool) {
		if !visible {
			show()
		}
	})
	quitting := false
	mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) { quitting = true })
	win.OnClose(func(e *mygo.CloseEvent) {
		if !quitting {
			e.PreventDefault()
			win.Hide()
		}
	})
}
