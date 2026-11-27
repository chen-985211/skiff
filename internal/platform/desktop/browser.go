package desktop

import (
	"github.com/egoist/mygo"

	"skiff/internal/contexts/transfer/infrastructure/browserbridge"
	"skiff/internal/contexts/transfer/presentation/i18n"
	"skiff/internal/platform/diagnostics"
)

func browserMenu(locale string, win *mygo.Window, bridge *browserbridge.Connection, logger *diagnostics.Logger) *mygo.MenuItem {
	notify := func(key string, err error) {
		if err != nil {
			logger.Unexpected(logger.Start("browser.connection", "configure"), err)
			key = "native.browserConnectionError"
		}
		_, _ = mygo.Dialog.Message(mygo.MessageOptions{Parent: win, Title: i18n.Text(locale, "native.browserExtension"), Message: i18n.Text(locale, key)})
	}
	return &mygo.MenuItem{Label: i18n.Text(locale, "native.browserExtension"), Submenu: []*mygo.MenuItem{
		{Label: i18n.Text(locale, "native.browserPair"), Click: func(*mygo.MenuItem, *mygo.Window) {
			go func() {
				code, err := bridge.Enable()
				if err == nil {
					mygo.Clipboard.WriteText(code)
				}
				notify("native.browserCopied", err)
			}()
		}},
		{Label: i18n.Text(locale, "native.browserDisconnect"), Click: func(*mygo.MenuItem, *mygo.Window) {
			go func() { notify("native.browserDisconnected", bridge.Disable()) }()
		}},
	}}
}
