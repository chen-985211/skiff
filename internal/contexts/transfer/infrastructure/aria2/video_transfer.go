package aria2

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"mime/multipart"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/infrastructure/persistence"
)

type mediaJob struct {
	subtitleSuffixes atomic.Pointer[[]string]
	emptyInput       bool
	awaitingName     bool
	checking         bool
	legacyOutput     string
	outMicros        atomic.Int64
	spec             application.TransferSpec
	dir              string
	pieces           *mediaPieces
	paused           bool
	cancel           context.CancelFunc
	done             chan struct{}
	result           *application.Observation
}
type mediaJobs struct {
	checks chan struct{}
	mu     sync.Mutex
	jobs   map[string]*mediaJob
	pieces map[string]*mediaPieces
}

func (g *mediaJobs) stop(id string, remove bool) {
	g.mu.Lock()
	j := g.jobs[id]
	if j == nil {
		g.mu.Unlock()
		return
	}
	j.paused = true
	if remove {
		delete(g.jobs, id)
	}
	if j.cancel != nil {
		j.cancel()
	}
	done := j.done
	g.mu.Unlock()
	if done != nil {
		<-done
	}
}
func (g *mediaJobs) close() {
	g.mu.Lock()
	ids := make([]string, 0, len(g.jobs))
	for id := range g.jobs {
		ids = append(ids, id)
	}
	g.mu.Unlock()
	for _, id := range ids {
		g.stop(id, true)
	}
}
func (c *Client) enqueueMedia(ctx context.Context, s application.TransferSpec) error {
	cache := c.mediaCache(s.ID)
	if cache == "" {
		return application.ErrVideoSource
	}
	if err := os.MkdirAll(cache, 0700); err != nil {
		return downloadDirectoryError(err)
	}
	// Taking ownership after a retry or restart is the first safe time to reap
	// the previous FFmpeg job's private scratch tracks.
	if err := cleanTargetScratch(cache); err != nil {
		return downloadDirectoryError(err)
	}
	entries, err := os.ReadDir(cache)
	if err != nil {
		return downloadDirectoryError(err)
	}
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "merge-") {
			if err := os.RemoveAll(filepath.Join(cache, entry.Name())); err != nil {
				return downloadDirectoryError(err)
			}
		}
	}
	j := &mediaJob{spec: s, dir: cache, paused: s.Paused, awaitingName: s.SubtitleOwnerID != ""}
	j.subtitleSuffixes.Store(&s.SubtitleSuffixes)
	receipt, err := legacySubtitleReceipt(j)
	if err != nil {
		return downloadDirectoryError(err)
	}
	legacyAttempt := receipt != nil
	if !legacyAttempt {
		if err := selectDirectAttempt(cache, s.DirectAttempt); err != nil {
			return downloadDirectoryError(err)
		}
		receipt, err = readOutputReceipt(j)
		if err != nil {
			return err
		}
	}
	pendingIntent := false
	migrate := false
	if receipt == nil && s.DirectVideo {
		receipt, err = j.directPublicationIntent()
		if err != nil {
			return err
		}
		pendingIntent = receipt != nil
		if receipt == nil {
			migrate, err = j.needsLegacyVideoInput()
			if err != nil {
				return downloadDirectoryError(err)
			}
		}
	}
	if receipt == nil && !migrate {
		if _, err := c.prepareMedia(ctx, j); err != nil {
			return err
		}
	}
	c.media.mu.Lock()
	if c.media.jobs == nil {
		c.media.jobs = map[string]*mediaJob{}
	}
	c.media.jobs[s.ID] = j
	if receipt != nil || migrate {
		c.startMediaPreparation(j, receipt, legacyAttempt, pendingIntent)
	}
	c.media.mu.Unlock()
	return nil
}

// Caller holds the media lock.
func (c *Client) startMediaPreparation(j *mediaJob, receipt *publicationIntent, legacyAttempt, pendingIntent bool) {
	if c.media.checks == nil {
		c.media.checks = make(chan struct{}, 2)
	}
	j.checking = true
	verifyCtx, cancel := context.WithCancel(context.Background())
	j.cancel, j.done = cancel, make(chan struct{})
	go c.prepareRestoredMedia(verifyCtx, j, receipt, legacyAttempt, pendingIntent)
}

// RecheckMedia is requested on the first poll after a completed queue save failed.
func (c *Client) RecheckMedia(id string) {
	c.media.mu.Lock()
	defer c.media.mu.Unlock()
	j := c.media.jobs[id]
	if j == nil || j.result == nil || j.result.Status != "complete" {
		return
	}
	j.result = nil
	receipt, err := readOutputReceipt(j)
	if err != nil {
		j.result = &application.Observation{ID: id, Status: "error", Failure: string(application.CodeOf(err))}
		return
	}
	if receipt != nil {
		c.startMediaPreparation(j, receipt, false, false)
	}
}

// Prepare the cached merge, or enqueue its missing input. A receipt check uses
// a paused input so the user can change the task's state during verification.
func (c *Client) prepareMedia(ctx context.Context, j *mediaJob) (bool, error) {
	cache, s := j.dir, j.spec
	if s.DirectVideo {
		return c.prepareDirectVideo(ctx, j)
	}
	if ready, err := os.Stat(filepath.Join(cache, "ready")); errors.Is(err, os.ErrNotExist) {
		if s.Media == nil {
			path := directCaptionPath(cache, s.DirectAttempt)
			s.Directory, s.OutputName = filepath.Dir(path), filepath.Base(path)
			return true, c.enqueueFile(ctx, s)
		}
		j.pieces, err = c.media.openPieces(cache)
		if err != nil {
			return false, downloadDirectoryError(err)
		}
		_, size, err := j.pieces.next(ctx, s.Media.Tracks)
		if err != nil {
			return false, err
		}
		j.pieces.bytes.Store(size)
		source, err := c.routes.register(s, j.pieces)
		if err != nil {
			return false, err
		}
		opts := map[string]string{"gid": s.ID, "dir": cache, "out": "incoming", "pause": strconv.FormatBool(s.Paused), "max-connection-per-server": "1", "split": "1", "allow-overwrite": "true", "auto-file-renaming": "false", "continue": "false", "file-allocation": "none", "no-proxy": "127.0.0.1", "all-proxy": "", "max-download-limit": strconv.FormatInt(s.DownloadLimit, 10), "max-tries": "1"}
		if err = c.call(ctx, "aria2.addUri", []any{[]string{source}, opts}, nil); err != nil {
			c.routes.remove(s.ID)
			return false, err
		}
		return true, nil
	} else if err != nil {
		return false, downloadDirectoryError(err)
	} else if ready.Size() == 0 && s.Media != nil {
		j.pieces = &mediaPieces{dir: filepath.Join(cache, "pieces")}
	}
	return false, nil
}

func (c *Client) prepareRestoredMedia(ctx context.Context, j *mediaJob, receipt *publicationIntent, legacyAttempt, pendingIntent bool) {
	var filename string
	var err error
	select {
	case c.media.checks <- struct{}{}:
		switch {
		case receipt == nil:
			err = j.importLegacyVideo(ctx)
		case legacyAttempt:
			filename, err = j.adoptSubtitleReceipt(ctx, *receipt)
		default:
			filename, err = receipt.match(ctx, j.spec.Directory)
			if err == nil && filename != "" && pendingIntent {
				filename, err = receipt.confirm(j)
			}
			if err == nil && filename == "" && j.spec.DirectVideo {
				err = c.recoverDirectInput(ctx, j, *receipt)
			}
		}
		<-c.media.checks
	case <-ctx.Done():
		err = ctx.Err()
	}
	pending := mediaJob{dir: j.dir, spec: j.spec}
	pending.spec.Paused = true
	var queued bool
	if err == nil && filename == "" {
		queued, err = c.prepareMedia(ctx, &pending)
	}
	c.media.mu.Lock()
	defer c.media.mu.Unlock()
	j.pieces, j.emptyInput = pending.pieces, pending.emptyInput
	if queued && !j.paused && ctx.Err() == nil {
		err = c.call(ctx, "aria2.unpause", []any{j.spec.ID}, nil)
	}
	if err == nil && filename != "" {
		j.result = mediaComplete(j.spec.ID, filename)
	} else if err != nil && ctx.Err() == nil {
		j.result = &application.Observation{ID: j.spec.ID, Name: j.spec.OutputName, Status: "error", Failure: string(application.CodeOf(err))}
	}
	j.checking = false
	close(j.done)
	j.done = nil
	j.cancel()
	j.cancel = nil
}
func (c *Client) mediaCache(id string) string {
	raw, e := hex.DecodeString(id)
	if e != nil || len(raw) != 8 || c.mediaDir == "" {
		return ""
	}
	return filepath.Join(c.mediaDir, id)
}

// A queue rename can become visible even when syncing its directory fails.
// The cache carries a separate acknowledgement only after Save returns success.
func (c *Client) NeedsMediaConfirmation(id string) (bool, error) {
	dir := c.mediaCache(id)
	if dir == "" {
		return false, nil
	}
	for _, key := range []string{"ready", "pieces"} {
		if _, err := os.Stat(filepath.Join(dir, key)); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return false, err
		}
		ack, err := os.ReadFile(filepath.Join(dir, "acknowledged"))
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		receipt, err := os.ReadFile(filepath.Join(dir, "output"))
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		return !bytes.Equal(receipt, ack), err
	}
	return false, nil
}

// The application calls this only after the complete queue record is durable.
func (c *Client) AcknowledgeMedia(id string) error {
	dir := c.mediaCache(id)
	if dir == "" {
		return nil
	}
	pending, err := c.NeedsMediaConfirmation(id)
	if err != nil {
		return err
	}
	if pending {
		receipt, err := os.ReadFile(filepath.Join(dir, "output"))
		if err != nil {
			return err
		}
		if err := persistence.WriteAtomic(filepath.Join(dir, "acknowledged"), receipt); err != nil {
			return err
		}
	}
	c.media.mu.Lock()
	delete(c.media.pieces, dir)
	c.media.mu.Unlock()
	if err := cleanVideoInputs(dir); err != nil {
		return err
	}
	return errors.Join(cleanTargetScratch(dir), os.RemoveAll(filepath.Join(dir, directInputJournal)), os.RemoveAll(filepath.Join(dir, "ready")), os.RemoveAll(filepath.Join(dir, "pieces")), os.RemoveAll(filepath.Join(dir, "incoming.aria2")), os.RemoveAll(filepath.Join(dir, "subtitle-source")), os.RemoveAll(filepath.Join(dir, "subtitle-source.aria2")), os.RemoveAll(filepath.Join(dir, "subtitle-restarts")))
}
func (c *Client) DiscardMedia(id string) error {
	if dir := c.mediaCache(id); dir != "" {
		c.routes.remove(id)
		c.media.mu.Lock()
		pieces := c.media.pieces[dir]
		delete(c.media.pieces, dir)
		c.media.mu.Unlock()
		// An already dispatched request may be finishing a version or subtitle write.
		if pieces != nil {
			pieces.mu.Lock()
			defer pieces.mu.Unlock()
		}
		if err := errors.Join(cleanTargetScratch(dir), cleanVideoInputs(dir)); err != nil {
			return err
		}
		return os.RemoveAll(dir)
	}
	return nil
}
func (g *mediaJobs) action(id string, cmd application.Command) bool {
	g.mu.Lock()
	j := g.jobs[id]
	if j == nil {
		g.mu.Unlock()
		return false
	}
	if j.checking && (cmd == application.Resume || cmd == application.Pause) {
		j.paused = cmd == application.Pause
		g.mu.Unlock()
		return true
	}
	_, err := os.Stat(filepath.Join(j.dir, "ready"))
	cached := err == nil || j.result != nil
	if cmd == application.Resume {
		j.paused = false
	}
	g.mu.Unlock()
	switch cmd {
	case application.Pause:
		g.stop(id, false)
	case application.Retry, application.Restart, application.Remove:
		g.stop(id, true)
	}
	return cached && (cmd == application.Pause || cmd == application.Resume)
}
func (g *mediaJobs) observe(all []application.Observation) []application.Observation {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.jobs) == 0 {
		return all
	}
	indexes := map[string]int{}
	for i, v := range all {
		indexes[v.ID] = i
	}
	for id, j := range g.jobs {
		i, found := indexes[id]
		o := application.Observation{ID: id, Status: "waiting"}
		if found {
			o = all[i]
			if o.Completed > 0 {
				j.emptyInput = false
			}
		}
		o.ProgressKnown = j.emptyInput
		ready := false
		if !j.checking && j.result == nil {
			inputComplete := o.Status == "complete" && j.result == nil
			if inputComplete {
				// Only publication completes the public task.
				o.Status = "active"
			}
			var err error
			ready, err = mediaInputReady(j.dir, inputComplete && j.done == nil)
			if err != nil {
				j.result = &application.Observation{ID: id, Name: j.spec.OutputName, Status: "error", Failure: string(application.CodeOf(downloadDirectoryError(err))), Error: err.Error()}
			}
		}
		if j.pieces != nil && !o.Merging && o.Status != "complete" {
			o.Completed = j.pieces.bytes.Load()
		}
		o.Name = j.spec.OutputName
		o.Path = ""
		if j.checking {
			o.Status = "active"
			if j.paused {
				o.Status = "paused"
			}
		} else if j.result != nil {
			o = *j.result
		} else if ready {
			if j.paused {
				o.Status = "paused"
			} else if j.awaitingName {
				o.Status = "waiting"
				o.AwaitingVideoName = true
			} else {
				o.Status = "active"
				o.Merging = true
				o.MergeProgress = -1
				if j.spec.Media != nil && j.spec.Media.Seconds > 0 {
					o.MergeProgress = min(1, float64(j.outMicros.Load())/(1e6*float64(j.spec.Media.Seconds)))
				}
				if j.done == nil {
					ctx, cancel := context.WithCancel(context.Background())
					j.cancel = cancel
					j.done = make(chan struct{})
					go g.finish(ctx, j)
				}
			}
		}
		if found {
			all[i] = o
		} else {
			all = append(all, o)
		}
	}
	return all
}
func mediaInputReady(dir string, completed bool) (bool, error) {
	marker := filepath.Join(dir, "ready")
	if _, err := os.Stat(marker); err == nil {
		return true, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if !completed {
		return false, nil
	}
	if err := os.WriteFile(marker, nil, 0600); err != nil {
		return false, err
	}
	_ = os.Remove(filepath.Join(dir, "incoming"))
	return true, nil
}

func mediaComplete(id, filename string) *application.Observation {
	result := &application.Observation{ID: id, Status: "complete", Name: filepath.Base(filename), Path: filename}
	stat, err := os.Lstat(filename)
	if err != nil || !stat.Mode().IsRegular() {
		return &application.Observation{ID: id, Status: "error", Failure: string(application.ErrDirectoryUnavailable)}
	}
	result.Total, result.Completed = stat.Size(), stat.Size()
	return result
}
func (g *mediaJobs) finish(ctx context.Context, j *mediaJob) {
	filename, err := mergeMedia(ctx, j)
	g.mu.Lock()
	defer g.mu.Unlock()
	if err == nil {
		j.result = mediaComplete(j.spec.ID, filename)
	} else if ctx.Err() == nil {
		j.result = &application.Observation{ID: j.spec.ID, Name: j.spec.OutputName, Status: "error", Failure: string(application.CodeOf(err))}
	}
	close(j.done)
	j.done = nil
	j.cancel()
	j.cancel = nil
}

func (g *mediaJobs) fail(id string, code application.ErrorCode) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if j := g.jobs[id]; j != nil {
		j.result = &application.Observation{ID: id, Name: j.spec.OutputName, Status: "error", Failure: string(code)}
	}
}
func mergeMedia(ctx context.Context, j *mediaJob) (string, error) {
	if published, err := recoverPublishedMedia(ctx, j); published != "" || err != nil {
		return published, err
	}
	if j.spec.DirectVideo {
		return publishDirectVideo(ctx, j)
	}
	if j.spec.Media == nil {
		return publishDirectSubtitle(ctx, j)
	}
	if j.spec.Media.WebVTT {
		return publishCaptions(ctx, j)
	}
	tool := os.Getenv("SKIFF_FFMPEG_BINARY")
	if tool == "" {
		var err error
		tool, err = exec.LookPath("ffmpeg")
		if err != nil {
			for _, p := range []string{"/opt/homebrew/bin/ffmpeg", "/usr/local/bin/ffmpeg"} {
				if _, e := os.Stat(p); e == nil {
					tool = p
					break
				}
			}
		}
	}
	if tool == "" {
		return "", application.ErrVideoTool
	}
	if _, err := exec.LookPath(tool); err != nil {
		return "", application.ErrVideoTool
	}
	spool, err := os.Open(filepath.Join(j.dir, "ready"))
	if err != nil {
		return "", application.Wrap(application.ErrVideoMerge, err)
	}
	defer spool.Close()
	scratch, err := os.MkdirTemp(j.dir, "merge-")
	if err != nil {
		return "", downloadDirectoryError(err)
	}
	defer os.RemoveAll(scratch)
	mr := multipart.NewReader(spool, "skiff-"+j.spec.ID)
	args := []string{"-nostdin", "-v", "error", "-y", "-progress", "pipe:1", "-nostats"}
	for i := range j.spec.Media.Tracks {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		name := filepath.Join(scratch, strconv.Itoa(i))
		f, e := os.Create(name)
		if e != nil {
			return "", downloadDirectoryError(e)
		}
		if j.pieces != nil {
			e = j.pieces.copyTrack(ctx, f, i, len(j.spec.Media.Tracks[i]))
		} else {
			var part *multipart.Part
			part, e = mr.NextPart()
			if e == nil {
				_, e = io.Copy(f, cancellableReader{part, ctx})
			}
		}
		closeErr := f.Close()
		if e != nil || closeErr != nil {
			return "", application.ErrVideoMerge
		}
		// Accept only self-contained media. Playlists inside a downloaded segment must not resolve local paths or make network requests.
		args = append(args, "-protocol_whitelist", "file", "-format_whitelist", "mov,mpegts,aac,ac3,eac3,mp3,matroska,webm,ogg", "-i", name)
	}
	if j.pieces == nil {
		if _, e := mr.NextPart(); e != io.EOF {
			return "", application.ErrVideoMerge
		}
	}
	if len(j.spec.Media.Tracks) == 2 {
		args = append(args, "-map", "0:v:0", "-map", "1:a:0")
	} else if j.spec.Media.AudioOnly {
		args = append(args, "-map", "0:a:0")
	} else {
		video := "0:v:0"
		plan := j.spec.Media
		// A legacy standalone HLS playlist also has no declared stream type.
		legacyHLS := plan.StreamType == "" && len(plan.Manifests) == 1 && plan.Manifests[0].Resource == j.spec.URL && application.MediaExtension(j.spec.URL) == "m3u8"
		if plan.StreamType == "auto" || legacyHLS {
			video += "?"
		}
		args = append(args, "-map", video, "-map", "0:a?")
	}
	if err := os.MkdirAll(j.spec.Directory, 0755); err != nil {
		return "", downloadDirectoryError(err)
	}
	f, err := createTargetScratch(j)
	if err != nil {
		return "", downloadDirectoryError(err)
	}
	tmp := f.Name()
	f.Close()
	defer cleanTargetScratch(j.dir)
	args = append(args, "-c", "copy", "-movflags", "+faststart", "-f", "mp4", tmp)
	cmd := exec.CommandContext(ctx, tool, args...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return "", application.ErrVideoMerge
	}
	if err = cmd.Start(); err != nil {
		return "", application.Wrap(application.ErrVideoMerge, err)
	}
	lines := bufio.NewScanner(out)
	for lines.Scan() {
		if value, ok := strings.CutPrefix(lines.Text(), "out_time_us="); ok {
			if n, e := strconv.ParseInt(value, 10, 64); e == nil && n >= 0 {
				j.outMicros.Store(n)
			}
		}
	}
	if err := cmd.Wait(); err != nil {
		return "", application.Wrap(application.ErrVideoMerge, err)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return publishMediaOutput(ctx, j, tmp)
}
