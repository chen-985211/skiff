package presentation

import (
	"net/url"
	"strings"

	"github.com/egoist/mygo/ui"
)

func (v *View) recentLinksMenu(c *ui.Context, p palette, disabled bool) {
	title := tr(c, "download.recentLinks")
	dropdownControl(c, p, title, title, disabled, toolbarMenu, func(m *ui.Menu) {
		m.MaxWidth(dockWidth - 2*formInsetX)
		if v.Snapshot.RecentLinks[0].URL == "" {
			m.Item(tr(c, "download.noRecentLinks")).Disabled(true)
			return
		}
		for _, link := range v.Snapshot.RecentLinks {
			if link.URL == "" {
				break
			}
			u, err := url.Parse(link.URL)
			if err != nil {
				continue
			}
			if m.Item(link.Name).ID(link.URL).Trailing(u.Hostname()).Chosen() {
				switch {
				case strings.TrimSpace(v.URLs) == "":
					v.URLs = link.URL
				case strings.HasSuffix(v.URLs, "\n"):
					v.URLs += link.URL
				default:
					v.URLs += "\n" + link.URL
				}
				v.linksEdited()
				v.focusLinks = true
				c.Invalidate()
			}
		}
	}, icons["clock"]).FillWidth()
}

// A change to the draft invalidates the same page lookup and imported credentials
// whether it came from typing or from the recent links menu.
func (v *View) linksEdited() {
	v.attachments.cancelLookup()
	v.FormError = nil
	if v.importedURL != "" && v.URLs != v.importedURL {
		v.fields = nil
		v.importedURL = ""
	}
}
