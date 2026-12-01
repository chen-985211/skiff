package presentation

import (
	"context"
	"slices"

	"github.com/egoist/mygo/ui"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/presentation/i18n"
)

type attachmentDraft struct {
	recovery    application.VideoRecovery
	focusBack   bool
	lookupVideo bool
	video       bool
	videos      []videoRow
	open        bool
	files       []application.Attachment
	types       []string
	selected    []bool
	list        ui.ListState
	cancel      context.CancelFunc
	lookup      uint64
}

func (a *attachmentDraft) cancelLookup() {
	if a.cancel != nil {
		a.cancel()
		a.cancel = nil
		a.lookup++
	}
}

func (a *attachmentDraft) selectedFiles() []application.Attachment {
	var files []application.Attachment
	for i, f := range a.files {
		if a.selected[i] {
			files = append(files, f)
		}
	}
	return files
}

func (a *attachmentDraft) selectRemaining(urls []string) {
	remaining := make(map[string]bool, len(urls))
	for _, u := range urls {
		remaining[u] = true
	}
	for i, f := range a.files {
		a.selected[i] = remaining[f.URL]
	}
}

func (v *View) findPage(video bool) {
	a := &v.attachments
	api := v.API
	a.cancelLookup()
	source := v.URLs
	network := normalizedNetwork(v.taskNetwork)
	v.FormError = nil
	parent := v.Actions.Context
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	a.lookup++
	seq := a.lookup
	a.cancel = cancel
	a.lookupVideo = video
	go func() {
		defer cancel()
		var files []application.Attachment
		var videos []application.PageVideo
		var err error
		if video {
			videos, err = api.FindVideos(ctx, source, network)
		} else {
			files, err = api.FindAttachments(ctx, source, network)
		}
		history := api.Snapshot().SearchHistory
		v.dispatch(func() {
			if seq != a.lookup {
				return
			}
			a.cancel = nil
			v.Snapshot.SearchHistory = history
			if !v.DialogOpen || v.bt.tab != 0 || v.URLs != source {
				return
			}
			if err != nil {
				v.FormError = err
				return
			}
			a.video = video
			a.focusBack = true
			if video {
				a.setVideos(videos)
				a.open = true
				return
			}
			a.files = files
			a.selected = make([]bool, len(files))
			a.types = nil
			for _, f := range files {
				a.types = append(a.types, f.Type)
			}
			slices.Sort(a.types)
			a.types = slices.Compact(a.types)
			a.list = ui.ListState{}
			a.open = true
		})
	}()
}

func (v *View) backToPageLink() {
	v.attachments.open = false
	v.attachments.focusBack = false
	v.focusLinks = true
	v.FormError = nil
}

func (v *View) pageLookupAction(c *ui.Context, p palette, presence float32, eligible bool) {
	a := &v.attachments
	active := eligible && !v.advanced && v.bt.tab == 0 && !a.open && v.DialogOpen
	anchor := ui.Box(c.Key("lookup-action")).Transition(pageFade).Absolute().Bottom(5).Left(7).Right(7).Height(32).
		Opacity(presence).IgnoreInput(!active).AccessHidden(!active)
	pending := a.cancel != nil || a.open
	phase := anchor.AnimateTo("pending", amount(pending), colorFade)
	anchor.Children(func() {
		if !pending || phase < 1 {
			ui.Row(c.Key("lookup-menu")).Transition(pageFade).Absolute().Right(0).Bottom(0).
				Opacity(editorOpacity(1 - phase)).IgnoreInput(pending).AccessHidden(pending).Children(func() {
				label := tr(c, "page.find")
				fieldActionMenu(c, p, label, v.Busy || !active || pending, func(m *ui.Menu) {
					if m.Item(tr(c, "attachments.find")).Chosen() {
						v.findPage(false)
					}
					if m.Item(tr(c, "video.find")).Chosen() {
						v.findPage(true)
					}
				})
			})
		}
		if pending || phase > 0 {
			key := "page.findingFiles"
			if a.lookupVideo {
				key = "page.findingVideos"
			}
			stop := ui.ButtonBase(c.Key("cancel-lookup")).Transition(controlMotion).Absolute().Right(0).Bottom(0).
				Height(32).PaddingX(8).Radius(cornerSmall).Row().AlignItems(ui.Center).Gap(6).
				Opacity(editorOpacity(phase)).IgnoreInput(!pending).AccessHidden(!pending).
				Label(tr(c, "attachments.cancel")).Tooltip(tr(c, "attachments.cancel")).FocusRing(true).Disabled(v.Busy)
			if stop.Hovered() {
				stop.Background(p.panel.Alpha(.45))
			}
			stop.Children(func() {
				ui.Text(c, tr(c, key)).FontSize(12).TextColor(p.muted).SingleLine()
				ui.Icon(c, icons["close"]).Size(13, 13).TextColor(p.muted).AccessHidden(true)
			})
			if stop.Clicked() {
				a.cancelLookup()
				v.focusLinks = true
				c.Invalidate()
			}
		}
	})
}

func (v *View) resultsHeader(c *ui.Context, p palette, phase float32, active bool) {
	a := &v.attachments
	key := "attachments.files"
	if a.video {
		key = "video.list"
		if a.recovery.SubtitleTaskID != "" {
			key = "video.subtitles"
		}
	}
	row := ui.Row(c.Key("result-navigation")).Transition(pageFade).Absolute().Left(0).Right(0).Top(0).Bottom(0).
		AlignItems(ui.Center).Gap(formLabelGap).Opacity(editorOpacity(phase)).IgnoreInput(!active).AccessHidden(!active)
	row.Children(func() {
		label := tr(c, "download.backToLinks")
		back := ui.ButtonBase(c.Key("back")).Transition(controlMotion).Size(formLeadingWidth, formHeaderHeight).Radius(cornerSmall).
			Center().Label(label).Tooltip(label).FocusRing(true).Disabled(v.Busy)
		if back.Hovered() || back.FocusVisible() {
			back.Background(p.panel.Alpha(.6))
		}
		back.Children(func() {
			ui.Icon(c, icons["chevron"]).Size(17, 17).Rotate(90).TextColor(c.Theme().Text).AccessHidden(true)
		})
		if active && a.focusBack {
			back.Focus()
			a.focusBack = false
		}
		if back.Clicked() {
			v.backToPageLink()
			c.Invalidate()
		}
		ui.Text(c, tr(c, key)).FontSize(15).FontWeight(620).SingleLine().Grow(1).MinWidth(0)
		selected := 0
		for _, on := range a.selected {
			if on {
				selected++
			}
		}
		ui.Text(c, trf(c, "attachments.count", i18n.Args{"selected": selected, "total": len(a.selected)})).SingleLine().FontSize(12).TextColor(p.muted).ContentTransition(numberChange)
	})
}

func (v *View) linkEditor(c *ui.Context, p palette) {
	viewport := ui.Column(c.Key("link-editor")).FillWidth().MinHeight(sourceMinHeight)
	a := &v.attachments
	ink := viewport.AnimateTo("preview", amount(a.open), colorFade)
	sourceEditors(c, viewport, a.open, ink, func() { v.linkInput(c, p) }, func() { v.attachmentPreview(c, p) })
}

func (v *View) attachmentPreview(c *ui.Context, p palette) {
	a := &v.attachments
	if a.video {
		v.videoPreview(c, p)
		return
	}
	if len(a.files) == 0 {
		ui.Text(c, tr(c, "attachments.empty")).Transition(pageFade).FillWidth().FontSize(13).TextColor(p.muted)
		return
	}
	queued := v.Snapshot.QueuedURLs(v.Directory)
	ui.Column(c).FillWidth().Gap(6).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
			choose := tr(c, "attachments.byType")
			dropdownControl(c.Key("attachment-types"), p, choose, choose, v.Busy, composerSelect, func(m *ui.Menu) {
				unchecked := make(map[string]bool, len(a.types))
				for i, f := range a.files {
					if !a.selected[i] {
						unchecked[f.Type] = true
					}
				}
				for _, kind := range a.types {
					label := kind
					if label == "" {
						label = tr(c, "attachments.other")
					}
					if m.Item(label).Checked(!unchecked[kind]).Chosen() {
						for i, f := range a.files {
							if f.Type == kind {
								a.selected[i] = unchecked[kind]
							}
						}
					}
				}
				m.Separator()
				if m.Item(tr(c, "attachments.all")).Chosen() {
					for i := range a.selected {
						a.selected[i] = true
					}
				}
				if m.Item(tr(c, "attachments.none")).Chosen() {
					clear(a.selected)
				}
			}, icons["filter"])
		})
		ui.List(c.Key("attachment-files"), &a.list, len(a.files), func(i int) {
			f := a.files[i]
			ui.Row(c.Key(f.URL)).FillWidth().Height(38).Padding(0, 0, 0, formGlyphInset).AlignItems(ui.Center).Gap(8).Children(func() {
				ui.Checkbox(c, &a.selected[i], f.Title).Transition(controlMotion).Gap(formGlyphTextGap).Grow(1).MinWidth(0).Label(f.Title).Tooltip(f.Title).Disabled(v.Busy)
				ui.Text(c, f.Filename).MaxWidthPercent(40).FontSize(12).SingleLine().TruncateMiddle().Tooltip(f.Filename).TextColor(p.muted)
				if queued[f.URL] {
					ui.Text(c, tr(c, "attachments.queued")).Transition(pageFade).Shrink(0).SingleLine().FontSize(11).TextColor(p.active)
				}
			})
		}).FillWidth().Height(152).Padding(0, settingsScrollGutter, 0, 0).
			ScrollbarStyle(settingsScrollbar(c, p)).Label(tr(c, "attachments.files"))
	})
}
