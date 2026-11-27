package presentation

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"

	"skiff/internal/contexts/transfer/application"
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

// The checkmark sits under the back arrow. Its label and the options below
// share the same leading edge as the results heading.
const (
	videoCheckInset    = 8
	videoCheckGap      = 16
	videoTitleInset    = videoCheckInset + 16 + videoCheckGap
	videoHeadingHeight = 40
	videoOptionsHeight = dropdownHeight + 4
	videoRowPadding    = 4
	videoRowHeight     = videoHeadingHeight + videoOptionsHeight + 2*videoRowPadding
)

func (v *View) videoPreview(c *ui.Context, p palette) {
	a := &v.attachments
	if len(a.videos) == 0 {
		ui.Text(c, tr(c, "video.empty")).Transition(pageFade).FillWidth().FontSize(13).TextColor(p.muted)
		return
	}
	gutter := float32(0)
	if len(a.videos) > 2 {
		gutter = settingsScrollGutter
	}
	ui.Scroll(c.Key("video-list")).Height(float32(min(2, len(a.videos)) * videoRowHeight)).FillWidth().Label(tr(c, "video.list")).ScrollbarStyle(settingsScrollbar(c, p)).Children(func() {
		ui.Column(c).FillWidth().Padding(0, gutter, 0, 0).Children(func() {
			for i := range a.videos {
				v.videoResult(c.Key(i), p, &a.videos[i], &a.selected[i])
			}
		})
	})
}

func (v *View) videoResult(c *ui.Context, p palette, row *videoRow, selected *bool) {
	item := row.item
	box := ui.Column(c).FillWidth().Padding(videoRowPadding, 0)
	open := box.AnimateTo("options", amount(*selected), colorFade)
	box.Children(func() {
		ui.Row(c).FillWidth().Height(videoHeadingHeight).Padding(0, 0, 0, videoCheckInset).AlignItems(ui.Center).Gap(8).Children(func() {
			check := ui.Checkbox(c, selected, "").Transition(controlMotion).Grow(1).MinWidth(0).Gap(videoCheckGap).
				Label(item.Title).Tooltip(item.Title).Disabled(v.Busy)
			check.Children(func() {
				ui.Text(c, item.Title).Grow(1).MinWidth(0).SingleLine().TruncateMiddle().FontSize(13).FontWeight(540)
			})
			if item.Duration > 0 {
				ui.Text(c, fmt.Sprintf("%02d:%02d", item.Duration/60, item.Duration%60)).Transition(pageFade).FontSize(11).FontFeatures("tnum").SingleLine().Shrink(0).TextColor(p.muted)
			}
			if row.poster != nil {
				ui.Image(c, row.poster).Transition(pageFade).Size(53, 30).Shrink(0).Fit(ui.Cover).Radius(cornerInline).Clip().AccessHidden(true)
			}
		})
		if open > 0 || *selected {
			ui.Row(c.Key("video-options")).Transition(pageFade).Height(videoOptionsHeight*open).Opacity(open).Clip().FillWidth().Padding(0, 0, 0, videoTitleInset).
				IgnoreInput(!*selected).AccessHidden(!*selected).Children(func() {
				bar := ui.Row(c).Height(dropdownHeight).MinWidth(0).AlignItems(ui.Center).Clip()
				dropdownSurface(c, bar, p).Children(func() { v.videoOptions(c, p, row) })
			})
		}
	})
}

func (v *View) videoOptions(c *ui.Context, p palette, row *videoRow) {
	item := row.item
	formatLabel := "video.format"
	for _, f := range item.Formats {
		if f.Height > 0 {
			formatLabel = "video.quality"
			break
		}
	}
	// Reserve the same columns for every video, including localized audio-only and subtitle choices.
	formatWidth := max(86, groupedDropdownWidth(c, tr(c, "video.audio"), false))
	dropdownControl(c.Key("quality"), p, tr(c, formatLabel), qualityText(c, item.Formats[row.format]), v.Busy, groupedSelect, func(m *ui.Menu) {
		for j, f := range item.Formats {
			if m.Item(qualityText(c, f)).Checked(j == row.format).Chosen() {
				row.format = j
			}
		}
	}).Width(formatWidth).MinWidth(0)
	if len(item.Subtitles) == 0 {
		return
	}
	ui.Box(c).Size(1, 16).Shrink(0).Background(p.muted.Alpha(.32)).IgnoreInput(true).AccessHidden(true)
	off := tr(c, "video.noSubtitle")
	caption := off
	if row.subtitle >= 0 {
		caption = item.Subtitles[row.subtitle].Label
	}
	dropdownControl(c.Key("subtitles"), p, tr(c, "video.subtitles"), caption, v.Busy, groupedSelect, func(m *ui.Menu) {
		if m.Item(off).Checked(row.subtitle < 0).Chosen() {
			row.subtitle = -1
		}
		for j, sub := range item.Subtitles {
			if m.Item(sub.Label).Checked(j == row.subtitle).Chosen() {
				row.subtitle = j
			}
		}
	}, icons["captions"]).Width(max(136, groupedDropdownWidth(c, off, true))).MinWidth(0)
}
