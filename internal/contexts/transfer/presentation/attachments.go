package presentation

import (
	"context"
	"slices"

	"github.com/egoist/mygo/ui"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/presentation/i18n"
)

type attachmentDraft struct {
	video    bool
	videos   []videoRow
	open     bool
	files    []application.Attachment
	types    []string
	selected []bool
	list     ui.ListState
	cancel   context.CancelFunc
	lookup   uint64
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

func (v *View) findAttachments() { v.findPage(false) }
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
		v.dispatch(func() {
			if seq != a.lookup {
				return
			}
			a.cancel = nil
			if !v.DialogOpen || v.bt.tab != 0 || v.URLs != source {
				return
			}
			if err != nil {
				v.FormError = err
				return
			}
			a.video = video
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

func (v *View) attachmentTool(c *ui.Context, ink, btInk float32, disabled bool) {
	if v.API == nil || !application.IsAttachmentPageURL(v.URLs) {
		return
	}
	a := &v.attachments
	key := "attachments.find"
	if a.cancel != nil {
		key = "attachments.cancel"
	} else if a.open {
		key = "download.backToLinks"
	}
	caption := tr(c, key)
	active := !v.advanced && v.bt.tab == 0
	if !active && (ink == 1 || btInk == 1) {
		return
	}
	tool := ui.Box(c.Key("find-attachments")).Transition(pageFade).Absolute().Right(0).Top(0).Bottom(0).
		Opacity(editorOpacity(1-ink) * editorOpacity(1-btInk)).IgnoreInput(!active).AccessHidden(!active)
	tool.Row().AlignItems(ui.Center).Gap(4).Children(func() {
		title := caption
		if !a.open && a.cancel == nil {
			title = tr(c, "video.filesButton")
		}
		if secondaryAction(c, title).Label(caption).Tooltip(caption).PaddingX(7).FocusRing(true).Disabled(disabled || !active).Clicked() {
			switch {
			case a.cancel != nil:
				a.cancelLookup()
			case a.open:
				a.open = false
				v.focusLinks = true
				v.FormError = nil
			default:
				v.findAttachments()
			}
			c.Invalidate()
		}
		if !a.open && a.cancel == nil {
			label := tr(c, "video.find")
			if secondaryAction(c, tr(c, "video.videoButton")).Label(label).Tooltip(label).PaddingX(7).FocusRing(true).Disabled(disabled || !active).Clicked() {
				v.findPage(true)
				c.Invalidate()
			}
		}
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
			dropdown(c.Key("attachment-types"), p, choose, choose, v.Busy, func(m *ui.Menu) {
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
			})
			selected := 0
			for _, on := range a.selected {
				if on {
					selected++
				}
			}
			ui.Text(c, trf(c, "attachments.count", i18n.Args{"selected": selected, "total": len(a.files)})).SingleLine().FontSize(12).TextColor(p.muted).ContentTransition(numberChange)
		})
		ui.List(c.Key("attachment-files"), &a.list, len(a.files), func(i int) {
			f := a.files[i]
			ui.Row(c.Key(f.URL)).FillWidth().Height(38).AlignItems(ui.Center).Gap(8).Children(func() {
				ui.Checkbox(c, &a.selected[i], f.Title).Transition(controlMotion).Grow(1).MinWidth(0).Label(f.Title).Tooltip(f.Title).Disabled(v.Busy)
				ui.Text(c, f.Filename).MaxWidthPercent(40).FontSize(12).SingleLine().TruncateMiddle().Tooltip(f.Filename).TextColor(p.muted)
				if queued[f.URL] {
					ui.Text(c, tr(c, "attachments.queued")).Transition(pageFade).Shrink(0).SingleLine().FontSize(11).TextColor(p.active)
				}
			})
		}).FillWidth().Height(152).Padding(0, settingsScrollGutter, 0, 0).
			ScrollbarStyle(settingsScrollbar(c, p)).Label(tr(c, "attachments.files"))
	})
}
