package presentation

import (
	"context"

	"github.com/egoist/mygo/ui"

	"skiff/internal/contexts/transfer/presentation/i18n"
)

func (v *View) recentSearchesMenu(c *ui.Context, p palette, width float32, disabled bool) {
	title := tr(c, "page.recentSearches")
	dropdownControl(c, p, title, title, disabled, toolbarMenu, func(m *ui.Menu) {
		m.MaxWidth(width)
		if v.searchRemovalFailed {
			m.Item(tr(c, "page.removeSearchFailed")).Disabled(true)
		}
		if v.Snapshot.SearchHistory[0].URL == "" {
			m.Item(tr(c, "page.noRecentSearches")).Disabled(true)
			return
		}
		for _, search := range v.Snapshot.SearchHistory {
			if search.URL == "" {
				break
			}
			kind := tr(c, "attachments.find")
			if search.Video {
				kind = tr(c, "video.find")
			}
			hint := trf(c, "page.replaySearch", i18n.Args{"action": kind})
			item := m.Item(search.URL).ID(search.URL).Subtitle(hint).Disabled(v.forgettingSearch == search.URL)
			item.Content(func(content ui.MenuItemContent) {
				v.searchHistoryRow(content, search.URL, kind)
			})
			if item.Chosen() {
				v.URLs = search.URL
				v.linksEdited()
				v.findPage(search.Video)
			}
		}
	}, icons["clock"]).FillWidth()
}

func (v *View) searchHistoryRow(content ui.MenuItemContent, url, kind string) {
	ctx := content.Context
	ui.Row(ctx).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
		ui.Text(ctx, url).Grow(1).MinWidth(0).SingleLine().TruncateMiddle().Tooltip(url).TextColor(content.Text).FontSize(13)
		ui.Text(ctx, kind).Shrink(0).SingleLine().TextColor(content.Muted).FontSize(11)
		label := trf(ctx, "page.removeSearch", i18n.Args{"url": url})
		remove := ui.ButtonBase(ctx.Key("remove-search")).Transition(controlMotion).Size(24, 24).Center().Radius(cornerInline).
			Label(label).Tooltip(label).FocusRing(true).Disabled(v.forgettingSearch != "")
		if remove.Hovered() || remove.FocusVisible() {
			remove.Background(content.Muted.Alpha(.12))
		}
		remove.Children(func() { ui.Icon(ctx, icons["close"]).Size(12, 12).TextColor(content.Muted).AccessHidden(true) })
		keyDelete := content.Highlighted && (ctx.Shortcut(0, ui.KeyDelete) || ctx.Shortcut(0, ui.KeyBackspace))
		if remove.Clicked() || keyDelete {
			v.forgetPageSearch(url)
		}
	})
}

func (v *View) forgetPageSearch(url string) {
	if v.forgettingSearch != "" || v.API == nil {
		return
	}
	v.forgettingSearch = url
	v.searchRemovalFailed = false
	api := v.API
	ctx := v.Actions.Context
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		err := api.ForgetPageSearch(ctx, url)
		history := api.Snapshot().SearchHistory
		v.dispatch(func() {
			v.forgettingSearch = ""
			v.Snapshot.SearchHistory = history
			v.searchRemovalFailed = err != nil
		})
	}()
}
