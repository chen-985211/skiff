package presentation

import (
	"fmt"
	"slices"
	"strconv"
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
	autoSelect := a.recovery.SubtitleTaskID == ""
	if !autoSelect {
		var available, matches []application.PageVideo
		foundOwner := false
		for _, item := range items {
			ownsTrack := slices.ContainsFunc(item.Formats, func(f application.VideoFormat) bool { return f.URL == a.recovery.SubtitleFor })
			foundOwner = foundOwner || ownsTrack
			if len(item.Subtitles) == 0 {
				continue
			}
			available = append(available, item)
			if ownsTrack {
				matches = append(matches, item)
			}
		}
		items = available
		if foundOwner {
			autoSelect = true
			items = matches
		}
	}
	a.videos = make([]videoRow, len(items))
	a.selected = make([]bool, len(items))
	for i, item := range items {
		a.videos[i] = videoRow{item: item, subtitle: -1}
		a.selected[i] = autoSelect && (item.Target || len(items) == 1)
		if a.recovery.SubtitleTaskID != "" {
			sub := slices.IndexFunc(item.Subtitles, func(s application.VideoSubtitle) bool { return s.URL == a.recovery.SubtitleURL })
			if sub < 0 {
				sub = slices.IndexFunc(item.Subtitles, func(s application.VideoSubtitle) bool {
					return strings.EqualFold(s.Language, a.recovery.SubtitleLanguage)
				})
			}
			a.videos[i].subtitle = max(0, sub)
		}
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

// Qualify only labels that otherwise hide a choice between different containers.
func videoFormatLabels(c *ui.Context, formats []application.VideoFormat) []string {
	labels := make([]string, len(formats))
	extensions := make(map[string]string)
	for i, f := range formats {
		label := qualityText(c, f)
		labels[i] = label
		ext := strings.ToUpper(f.Extension)
		if previous, ok := extensions[label]; ok && previous != ext {
			extensions[label] = ""
		} else {
			extensions[label] = ext
		}
	}
	for i, label := range labels {
		if ext := formats[i].Extension; extensions[label] == "" && ext != "" {
			labels[i] += " · " + strings.ToUpper(ext)
		}
	}
	return labels
}

const (
	videoHeadingHeight = 40
	videoOptionsHeight = dropdownHeight + 4
	videoRowPadding    = 4
	videoRowHeight     = videoHeadingHeight + videoOptionsHeight + 2*videoRowPadding
)

func (v *View) videoPreview(c *ui.Context, p palette) {
	a := &v.attachments
	if len(a.videos) == 0 {
		key := "video.empty"
		if a.recovery.SubtitleTaskID != "" {
			key = "video.noCaptionsFound"
		}
		ui.Text(c, tr(c, key)).Transition(pageFade).FillWidth().FontSize(13).TextColor(p.muted)
		return
	}
	gutter := float32(0)
	if len(a.videos) > 2 {
		gutter = settingsScrollGutter
	}
	listLabel := "video.list"
	if a.recovery.SubtitleTaskID != "" {
		listLabel = "video.subtitles"
	}
	// Use one column width across rows and selections, including localized audio labels.
	labels := make([][]string, len(a.videos))
	width := max(86, groupedDropdownWidth(c, tr(c, "video.audio"), false))
	measured := make(map[string]bool)
	for i, row := range a.videos {
		labels[i] = videoFormatLabels(c, row.item.Formats)
		for _, label := range labels[i] {
			if !measured[label] {
				width = max(width, groupedDropdownWidth(c, label, false))
				measured[label] = true
			}
		}
	}
	ui.Scroll(c.Key("video-list")).Height(float32(min(2, len(a.videos)) * videoRowHeight)).FillWidth().Label(tr(c, listLabel)).ScrollbarStyle(settingsScrollbar(c, p)).Children(func() {
		ui.Column(c).FillWidth().Padding(0, gutter, 0, 0).Children(func() {
			for i := range a.videos {
				v.videoResult(c.Key(i), p, &a.videos[i], &a.selected[i], labels[i], width)
			}
		})
	})
}

func (v *View) videoResult(c *ui.Context, p palette, row *videoRow, selected *bool, labels []string, formatWidth float32) {
	item := row.item
	box := ui.Column(c).FillWidth().Padding(videoRowPadding, 0)
	open := box.AnimateTo("options", amount(*selected), colorFade)
	box.Children(func() {
		ui.Row(c).FillWidth().Height(videoHeadingHeight).Padding(0, 0, 0, formGlyphInset).AlignItems(ui.Center).Gap(8).Children(func() {
			check := ui.Checkbox(c, selected, "").Transition(controlMotion).Grow(1).MinWidth(0).Gap(formGlyphTextGap).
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
			ui.Row(c.Key("video-options")).Transition(pageFade).Height(videoOptionsHeight*open).Opacity(open).Clip().FillWidth().Padding(0, 0, 0, formTextInset).
				IgnoreInput(!*selected).AccessHidden(!*selected).Children(func() {
				ui.Row(c).Height(dropdownHeight).MinWidth(0).AlignItems(ui.Center).Radius(cornerSmall).Background(p.panel).Clip().
					Children(func() { v.videoOptions(c, p, row, labels, formatWidth) })
			})
		}
	})
}

func (v *View) videoOptions(c *ui.Context, p palette, row *videoRow, labels []string, formatWidth float32) {
	item := row.item
	recovering := v.attachments.recovery.SubtitleTaskID != ""
	if !recovering {
		formatLabel := "video.format"
		for _, f := range item.Formats {
			if f.Height > 0 {
				formatLabel = "video.quality"
				break
			}
		}
		dropdownControl(c.Key("quality"), p, tr(c, formatLabel), labels[row.format], v.Busy, groupedSelect, func(m *ui.Menu) {
			for j, label := range labels {
				if m.Item(label).Checked(j == row.format).Chosen() {
					row.format = j
				}
			}
		}).Width(formatWidth).MinWidth(0)
		if len(item.Subtitles) == 0 {
			return
		}
		ui.Box(c).Size(1, 16).Shrink(0).Background(p.muted.Alpha(.22)).IgnoreInput(true).AccessHidden(true)

	}
	off := tr(c, "video.noSubtitle")
	caption := off
	if row.subtitle >= 0 {
		caption = item.Subtitles[row.subtitle].Label
	}
	dropdownControl(c.Key("subtitles"), p, tr(c, "video.subtitles"), caption, v.Busy, groupedSelect, func(m *ui.Menu) {
		if !recovering && m.Item(off).Checked(row.subtitle < 0).Chosen() {
			row.subtitle = -1
		}
		for j, sub := range item.Subtitles {
			if m.Item(sub.Label).Checked(j == row.subtitle).Chosen() {
				row.subtitle = j
			}
		}
	}, icons["captions"]).Width(max(136, groupedDropdownWidth(c, off, true))).MinWidth(0)
}

func (v *View) reopenVideo(t application.TaskDTO) {
	if v.DialogOpen || !v.Ready || v.Busy {
		return
	}
	v.restoreComposeDraft()
	previous := v.composeDraft
	v.OpenNew()
	if !v.DialogOpen {
		return
	}
	v.savedDraft = &previous
	v.composeDraft = composeDraft{
		URLs: t.VideoRecovery.Page, Directory: t.Directory, taskNetwork: t.VideoRecovery.Network,
		attachments: attachmentDraft{lookup: previous.attachments.lookup, recovery: t.VideoRecovery}, bt: torrentDraft{generation: previous.bt.generation},
	}
	if t.VideoRecovery.Connections > 0 {
		v.connectionLimit = strconv.Itoa(t.VideoRecovery.Connections)
	}
	v.findPage(true)
}

func (v *View) restoreComposeDraft() {
	if v.savedDraft == nil {
		return
	}
	v.attachments.cancelLookup()
	v.bt.stopLookup()
	v.savedDraft.attachments.lookup = v.attachments.lookup
	v.savedDraft.bt.generation = v.bt.generation
	v.composeDraft = *v.savedDraft
	v.savedDraft = nil
}
