package presentation

import (
	"context"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/presentation/i18n"
	"strconv"
	"strings"
	"time"
)

func (v *View) dispatch(fn func()) {
	if v.Actions.Dispatch != nil {
		v.Actions.Dispatch(fn)
	} else {
		fn()
	}
}
func (v *View) submit() {
	if v.bt.tab == 1 {
		v.submitTorrent()
		return
	}
	if strings.TrimSpace(v.URLs) == "" {
		v.advanced, v.focusLinks = false, true
		v.FormError = copyError("download.fileLinksRequired", nil)
		return
	}
	if strings.TrimSpace(v.Directory) == "" {
		v.FormError = copyError("download.chooseDirectory", nil)
		return
	}
	network := normalizedNetwork(v.taskNetwork)
	if err := network.Validate(); err != nil {
		v.optionTab = proxyTab
		v.advanced = true
		v.FormError = err
		return
	}
	if v.API == nil {
		return
	}
	limit := 0
	if value := strings.TrimSpace(v.connectionLimit); value != "" {
		var err error
		limit, err = strconv.Atoi(value)
		if err != nil || limit < 1 || limit > application.MaxConnectionLimit {
			v.FormError = copyError("download.connectionLimitError", i18n.Args{"limit": application.MaxConnectionLimit})
			v.optionTab = fileTab
			v.advanced = true
			return
		}
	}
	text, dir := v.URLs, v.Directory
	opts := application.AddOptions{ConnectionLimit: limit, Network: network, Mirrors: v.mirrorText, Headers: v.headerBlock(), OutputName: v.outputName}
	fromPage := v.attachments.open
	api := v.API
	var files []application.Attachment
	var videos []application.VideoSelection
	fromVideo := fromPage && v.attachments.video
	recoveryID := v.attachments.recovery.SubtitleTaskID
	if fromVideo {
		videos = v.attachments.selectedVideos()
		if len(videos) == 0 {
			return
		}
	} else if fromPage {
		files = v.attachments.selectedFiles()
		if len(files) == 0 {
			return
		}
	}
	v.Busy = true
	v.FormError = nil
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var result application.BatchResult
		var err error
		if fromVideo && recoveryID != "" {
			var subs []application.VideoSubtitle
			for _, v := range videos {
				if v.Subtitle != nil {
					subs = append(subs, *v.Subtitle)
				}
			}
			result, err = api.RecoverSubtitles(ctx, recoveryID, subs, dir, limit, network)
		} else if fromVideo {
			result, err = api.AddVideos(ctx, videos, dir, limit, network)
		} else if fromPage {
			result, err = api.AddAttachments(ctx, files, dir, limit, network)
		} else {
			result, err = api.AddWithOptions(ctx, text, dir, opts)
		}
		snap := api.Snapshot()
		v.dispatch(func() {
			v.Busy = false
			v.ApplySnapshot(snap)
			if result.Invalid > 0 {
				v.advanced, v.focusLinks = false, true
			}
			if err != nil && result.Added == 0 {
				v.FormError = err
				return
			}
			if fromPage && len(result.Remaining) > 0 {
				if fromVideo {
					v.attachments.keepVideos(result.Remaining)
				} else {
					v.attachments.selectRemaining(result.Remaining)
				}
			} else {
				v.URLs = strings.Join(result.Remaining, "\n")
			}
			if len(result.Remaining) == 0 {
				v.attachments = attachmentDraft{lookup: v.attachments.lookup}
			}
			v.selectCategory("all")
			v.Query = ""
			summary := copyError("batch.summary", i18n.Args{"added": result.Added, "duplicates": result.Duplicates, "invalid": result.Invalid})
			if result.Deferred > 0 {
				summary = copyError("batch.summaryDeferred", i18n.Args{"added": result.Added, "duplicates": result.Duplicates, "invalid": result.Invalid, "deferred": result.Deferred})
			}
			switch {
			case err != nil:
				v.FormError = copyError("batch.partialFailure", i18n.Args{"added": result.Added, "reason": err})
				if len(result.Remaining) > 0 || result.Duplicates > 0 {
					v.FormError = copyError("batch.withPartialFailure", i18n.Args{"summary": summary, "failure": v.FormError})
				}
			case len(result.Remaining) > 0:
				v.FormError = summary
				if result.Invalid > 0 {
					v.FormError = copyError("batch.fixInvalid", i18n.Args{"summary": summary})
				}
			default:
				v.DialogOpen = false
				v.Directory = ""
				v.advanced = false
				v.optionTab = fileTab
				v.headerErr = nil
				v.connectionLimit = ""
				v.outputName = ""
				v.fields = nil
				v.importedURL = ""
				v.mirrorText = ""
				v.taskNetwork = application.NetworkSettings{}
				if fromPage || result.Added+result.Duplicates > 1 || result.Duplicates > 0 {
					v.batchNotice = summary
				}
			}
		})
	}()
}
func (v *View) command(id string, cmd application.Command) {
	v.queueError = nil
	api := v.API
	v.runTasks([]string{id}, func(ctx context.Context) error { return api.Execute(ctx, id, cmd) }, func(err error) {
		v.setTaskError(id, err)
	})
}

func (v *View) setTaskError(id string, err error) {
	delete(v.taskErrors, id)
	if err == nil {
		return
	}
	for _, task := range v.Snapshot.Tasks {
		if task.ID != id {
			continue
		}
		// A failure already stored on the task will clear with the next engine observation.
		if task.Status != "error" || task.Failure != string(application.CodeOf(err)) {
			v.taskErrors[id] = err
		}
		return
	}
	// A remove can take effect in the engine before saving the queue fails.
	v.queueError = err
}

func (v *View) run(action func(context.Context) error, done func(error)) {
	if v.Busy || v.API == nil {
		return
	}
	v.Busy = true
	v.perform(action, func(err error) {
		v.Busy = false
		done(err)
	})
}

func (v *View) runTasks(ids []string, action func(context.Context) error, done func(error)) {
	if v.Busy || v.API == nil {
		return
	}
	for _, id := range ids {
		if v.pendingTasks[id] {
			return
		}
	}
	for _, id := range ids {
		v.pendingTasks[id] = true
	}
	v.perform(action, func(err error) {
		for _, id := range ids {
			delete(v.pendingTasks, id)
		}
		done(err)
	})
}

func (v *View) perform(action func(context.Context) error, done func(error)) {
	api := v.API
	parent := v.Actions.Context
	if parent == nil {
		parent = context.Background()
	}
	go func() {
		err := action(parent)
		snap := api.Snapshot()
		v.dispatch(func() {
			v.ApplySnapshot(snap)
			done(err)
		})
	}()
}

// Each preference applies on input and serializes its own writes. The UI
// thread owns pending and the snapshot; the worker only sees the submitted value.
type preferenceSave[T comparable] struct {
	pending *T
	err     error
}

func (p *preferenceSave[T]) current(saved T) T {
	if p.pending != nil {
		return *p.pending
	}
	return saved
}

func (p *preferenceSave[T]) choose(v *View, saved *T, choice T, write func(context.Context, T) error) {
	if p.current(*saved) == choice {
		return
	}
	p.store(v, choice, write, func(value, latest T, err error) {
		if err == nil {
			*saved = value
		}
		if latest != value {
			p.choose(v, saved, latest, write)
		}
	})
}

// store coalesces edits made during one write. On the UI thread the caller
// receives both the completed value and the latest requested value.
func (p *preferenceSave[T]) store(v *View, choice T, write func(context.Context, T) error, completed func(value, latest T, err error)) {
	p.err = nil
	if p.pending != nil {
		*p.pending = choice
		return
	}
	// The in-flight value stays immutable even if a later click retargets pending.
	submitted := choice
	p.pending = &choice
	go func() {
		parent := v.Actions.Context
		if parent == nil {
			parent = context.Background()
		}
		ctx, cancel := context.WithTimeout(parent, 30*time.Second)
		defer cancel()
		err := write(ctx, submitted)
		v.dispatch(func() {
			latest := *p.pending
			p.pending = nil
			if latest == submitted {
				p.err = err
			}
			completed(submitted, latest, err)
		})
	}()
}

func (v *View) selectedTheme() application.ThemeMode {
	return v.themeSave.current(v.Snapshot.Preferences.Theme)
}

func (v *View) staticBackground() bool {
	return v.flowSave.current(v.Snapshot.Preferences.StaticBackground)
}
