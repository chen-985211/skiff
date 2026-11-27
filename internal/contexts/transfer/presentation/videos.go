package presentation

import (
	"fmt"
	"github.com/egoist/mygo/ui"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/presentation/i18n"
	"slices"
	"strings"
)

type videoRow struct {
	item             application.PageVideo
	poster           *ui.Bitmap
	format, subtitle int
}

func (a *attachmentDraft) setVideos(items []application.PageVideo) {
	a.videos = make([]videoRow, len(items))
	a.selected = make([]bool, len(items))
	for i, item := range items {
		a.videos[i] = videoRow{item: item, subtitle: -1}
		a.selected[i] = item.Target || len(items) == 1
		if item.Poster != nil {
			a.videos[i].poster = ui.NewBitmap(item.Poster)
		}
	}
}
func (a *attachmentDraft) selectedVideos() []application.VideoSelection {
	var chosen []application.VideoSelection
	for i, r := range a.videos {
		if a.selected[i] && len(r.item.Formats) > 0 {
			v := application.VideoSelection{Title: r.item.Title, Format: r.item.Formats[r.format]}
			if r.subtitle >= 0 {
				sub := r.item.Subtitles[r.subtitle]
				v.Subtitle = &sub
			}
			chosen = append(chosen, v)
		}
	}
	return chosen
}
func (a *attachmentDraft) keepVideos(remaining []string) {
	for i, r := range a.videos {
		f := r.item.Formats[r.format]
		a.selected[i] = slices.Contains(remaining, f.URL) || r.subtitle >= 0 && slices.Contains(remaining, r.item.Subtitles[r.subtitle].URL)
	}
}
func qualityText(c *ui.Context, f application.VideoFormat) string {
	if f.AudioOnly {
		return tr(c, "video.audio")
	}
	if f.Height > 0 {
		return fmt.Sprintf("%dp", f.Height)
	}
	return strings.ToUpper(f.Extension)
}
func (v *View) videoPreview(c *ui.Context, p palette) {
	a := &v.attachments
	if len(a.videos) == 0 {
		ui.Text(c, tr(c, "video.empty")).Transition(pageFade).FontSize(13).TextColor(p.muted).FillWidth()
		return
	}
	selected := 0
	for _, on := range a.selected {
		if on {
			selected++
		}
	}
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
		ui.Text(c, tr(c, "video.list")).FontSize(14).FontWeight(630)
		ui.Text(c, trf(c, "attachments.count", i18n.Args{"selected": selected, "total": len(a.videos)})).FontSize(12).TextColor(p.muted).ContentTransition(numberChange)
	})
	ui.Scroll(c.Key("video-list")).Height(float32(min(2, len(a.videos))) * 88).FillWidth().Label(tr(c, "video.list")).ScrollbarStyle(settingsScrollbar(c, p)).Children(func() {
		ui.Column(c).FillWidth().Padding(0, settingsScrollGutter, 0, 0).Children(func() {
			for i := range a.videos {
				row := &a.videos[i]
				item := row.item
				box := ui.Column(c.Key(i)).FillWidth().Padding(4, 0)
				open := box.AnimateTo("options", amount(a.selected[i]), colorFade)
				box.Children(func() {
					ui.Row(c).FillWidth().Height(44).AlignItems(ui.Center).Gap(7).Children(func() {
						if row.poster != nil {
							ui.Image(c, row.poster).Transition(pageFade).Size(62, 37).Fit(ui.Cover).Radius(cornerSmall).Clip().AccessHidden(true)
						}
						ui.Checkbox(c, &a.selected[i], item.Title).Transition(controlMotion).Grow(1).MinWidth(0).Label(item.Title).Tooltip(item.Title).Disabled(v.Busy)
						if item.Duration > 0 {
							ui.Text(c, fmt.Sprintf("%02d:%02d", item.Duration/60, item.Duration%60)).Transition(pageFade).FontSize(11).SingleLine().TextColor(p.muted)
						}
					})
					if open > 0 || a.selected[i] {
						ui.Row(c.Key("video-options")).Transition(pageFade).Height(34 * open).Opacity(open).Clip().FillWidth().Gap(6).IgnoreInput(!a.selected[i]).AccessHidden(!a.selected[i]).Children(func() {
							dropdown(c.Key("quality"), p, tr(c, "video.quality"), qualityText(c, item.Formats[row.format]), v.Busy, func(m *ui.Menu) {
								for j, f := range item.Formats {
									if m.Item(qualityText(c, f)).Checked(j == row.format).Chosen() {
										row.format = j
									}
								}
							})
							if len(item.Subtitles) > 0 {
								caption := tr(c, "video.noSubtitle")
								if row.subtitle >= 0 {
									caption = item.Subtitles[row.subtitle].Label
								}
								dropdown(c.Key("subtitles"), p, tr(c, "video.subtitles"), caption, v.Busy, func(m *ui.Menu) {
									if m.Item(tr(c, "video.noSubtitle")).Checked(row.subtitle < 0).Chosen() {
										row.subtitle = -1
									}
									for j, sub := range item.Subtitles {
										if m.Item(sub.Label).Checked(j == row.subtitle).Chosen() {
											row.subtitle = j
										}
									}
								})
							}
						})
					}
				})
			}
		})
	})
}
