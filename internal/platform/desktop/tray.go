package desktop

import (
	"bytes"
	"image/color"
	"image/png"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"skiff/internal/contexts/transfer/presentation/i18n"
)

func trayMenu(locale string, show func()) *mygo.Menu {
	return mygo.NewMenu([]*mygo.MenuItem{
		{Label: i18n.Text(locale, "native.showMainWindow"), Click: func(*mygo.MenuItem, *mygo.Window) { show() }},
		{Label: i18n.Text(locale, "native.quit"), Click: func(*mygo.MenuItem, *mygo.Window) { mygo.App.Quit() }},
	})
}

func newBackgroundTray(locale string, show func()) (*mygo.Tray, error) {
	// The sail and hull from the app mark, tinted by the native menu bar or tray.
	mark := ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="18 17 90 90"><path fill="currentColor" d="M24 77 94 24 78 79 65 78 49 68Z M24 88 101 74 80 92 26 97 38 89Z"/></svg>`))
	var icon bytes.Buffer
	if err := png.Encode(&icon, mark.Image(36, 36, color.Black)); err != nil {
		return nil, err
	}
	return mygo.NewTray(mygo.TrayOptions{ID: "skiff", Icon: icon.Bytes(), IconIsTemplate: true,
		ToolTip: i18n.Text(locale, "common.appName"), Menu: trayMenu(locale, show)})
}
