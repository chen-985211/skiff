package aria2

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"skiff/internal/contexts/transfer/domain"
	"skiff/internal/contexts/transfer/infrastructure/persistence"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"skiff/internal/contexts/transfer/application"
)

func hlsSubtitle(u string, attrs map[string]string) (application.VideoSubtitle, bool) {
	language := attrs["LANGUAGE"]
	if language == "" {
		language = "und"
	}
	label := attrs["NAME"]
	if label == "" {
		label = language
	}
	s := application.VideoSubtitle{URL: u, Language: language, Label: label, Extension: application.MediaExtension(u)}
	if s.Extension == "" {
		// EXT-X-MEDIA identifies the subtitle playlist even without a URL suffix.
		s.Extension = "m3u8"
	}
	return s, s.Extension == "vtt" || s.Extension == "srt" || s.Extension == "m3u8"
}

// Resolve optional caption playlists only after finding all playable formats.
// Use one time budget for the page and keep successful tracks in source order.
func (m mediaPage) loadHLSSubtitles(ctx context.Context, entries []videoEntry) {
	var pending []*application.VideoSubtitle
	for i := range entries {
		for j := range entries[i].Subtitles {
			sub := &entries[i].Subtitles[j]
			if sub.Extension == "m3u8" {
				pending = append(pending, sub)
			}
		}
	}
	if len(pending) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	jobs := make(chan *application.VideoSubtitle, len(pending))
	for _, sub := range pending {
		jobs <- sub
	}
	close(jobs)
	var workers sync.WaitGroup
	for range min(4, len(pending)) {
		workers.Go(func() {
			for sub := range jobs {
				if ctx.Err() != nil {
					return
				}
				data, base, manifest, err := m.manifest(ctx, sub.URL)
				if err != nil {
					continue
				}
				if pieces, headers, _, ok := hlsPieces(strings.Split(string(data), "\n"), base); ok {
					sub.Extension = "vtt"
					sub.Plan = &application.MediaPlan{WebVTT: true, CaptionHeaders: headers, Tracks: [][]string{pieces}, Manifests: []domain.MediaManifest{manifest}}
				}
			}
		})
	}
	workers.Wait()
	for i := range entries {
		entries[i].Subtitles = slices.DeleteFunc(entries[i].Subtitles, func(sub application.VideoSubtitle) bool { return sub.Extension == "m3u8" })
	}
}

var cueTimes = regexp.MustCompile(`(?m)^((?:[0-9]{2,}:)?[0-9]{2}:[0-9]{2}\.[0-9]{3})[ \t]+-->[ \t]+((?:[0-9]{2,}:)?[0-9]{2}:[0-9]{2}\.[0-9]{3})([ \t][^\n]*)?$`)
var captionGap = regexp.MustCompile(`\n[ \t]*\n+`)

func cueMillis(value string) (int64, bool) {
	clock, frac, ok := strings.Cut(value, ".")
	if !ok || len(frac) != 3 {
		return 0, false
	}
	ms, e := strconv.ParseInt(frac, 10, 64)
	fields := strings.Split(clock, ":")
	if e != nil || ms < 0 || len(fields) < 2 || len(fields) > 3 {
		return 0, false
	}
	var seconds int64
	for i, f := range fields {
		n, err := strconv.ParseInt(f, 10, 32)
		if err != nil || n < 0 || i > 0 && n > 59 {
			return 0, false
		}
		seconds = seconds*60 + n
	}
	return 1000*seconds + ms, true
}

func cueClock(ms int64) string {
	ms = max(int64(0), ms)
	return fmt.Sprintf("%02d:%02d:%02d.%03d", ms/3600000, ms/60000%60, ms/1000%60, ms%1000)
}

// WebVTT segments may restart their local clock. MPEGTS maps it to the shared 90 kHz media timeline.
type captionTrack struct {
	legacyLayout bool
	shared       bool
	sharedOffset int64
	origin       int64
	mapped       bool
	seen         map[string]bool
}

func (t *captionTrack) offset(header string) (int64, bool) {
	for _, line := range strings.Split(header, "\n") {
		raw, ok := strings.CutPrefix(strings.TrimSpace(line), "X-TIMESTAMP-MAP=")
		if !ok {
			continue
		}
		local, ticks := int64(-1), int64(-1)
		for _, field := range strings.Split(raw, ",") {
			key, value, _ := strings.Cut(strings.TrimSpace(field), ":")
			switch key {
			case "LOCAL":
				if n, ok := cueMillis(value); ok {
					local = n
				}
			case "MPEGTS":
				if n, e := strconv.ParseUint(value, 10, 33); e == nil {
					ticks = int64(n)
				}
			}
		}
		if local < 0 || ticks < 0 {
			return 0, false
		}
		if !t.mapped {
			t.origin = ticks - local*90
			t.mapped = true
		}
		delta := ticks - t.origin
		if delta < -(1 << 32) {
			delta += 1 << 33
		}
		return delta/90 - local, true
	}
	return 0, true
}

func (t *captionTrack) appendTo(out *bytes.Buffer, data []byte, init bool) error {
	raw := strings.ReplaceAll(strings.TrimPrefix(string(data), "\ufeff"), "\r\n", "\n")
	blocks := captionGap.Split(strings.TrimSpace(raw), -1)
	offset := t.sharedOffset
	headerOnly := false
	if signature := strings.Fields(blocks[0]); len(signature) > 0 && signature[0] == "WEBVTT" {
		var ok bool
		offset, ok = t.offset(blocks[0])
		if !ok {
			return application.ErrVideoSource
		}
		headerOnly = true
		blocks = blocks[1:]
	} else if init || !t.shared {
		return application.ErrVideoSource
	}
	for _, block := range blocks {
		if block == "" {
			continue
		}
		if loc := cueTimes.FindStringSubmatchIndex(block); loc != nil {
			headerOnly = false
			start, a := cueMillis(block[loc[2]:loc[3]])
			end, b := cueMillis(block[loc[4]:loc[5]])
			if !a || !b || end < start {
				return application.ErrVideoSource
			}
			block = block[:loc[2]] + cueClock(start+offset) + " --> " + cueClock(end+offset) + block[loc[5]:]
		} else if first, _, _ := strings.Cut(block, "\n"); first != "STYLE" && first != "REGION" && first != "NOTE" && !strings.HasPrefix(first, "NOTE ") && !strings.HasPrefix(first, "NOTE\t") {
			return application.ErrVideoSource
		}
		if out != nil && !t.seen[block] {
			out.WriteString(block + "\n\n")
			t.seen[block] = true
		}
	}
	// A legacy queue kept the initialization segment itself but not its index.
	// Its WEBVTT header and optional metadata, with no cues, establish the clock
	// for later bare cue segments, even when only cached pieces are available.
	if init || t.legacyLayout && headerOnly {
		t.shared, t.sharedOffset = true, offset
	}
	return nil
}

const maxCaptionSegment = 2 << 20
const maxCaptionTrack = 16 << 20

// Flush small subtitle chunks as they arrive. aria2 owns this private transfer,
// including its bandwidth limit and timeout. Only checked cues reach the final file.
type captionStream struct{ http.ResponseWriter }

func (w captionStream) Write(b []byte) (int, error) {
	n, err := w.ResponseWriter.Write(b)
	if err == nil {
		err = http.NewResponseController(w.ResponseWriter).Flush()
	}
	return n, err
}

func readCaptionPiece(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, downloadDirectoryError(err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxCaptionSegment+1))
	if err != nil {
		return nil, downloadDirectoryError(err)
	}
	if len(data) > maxCaptionSegment {
		return nil, application.ErrVideoCaptionSegmentSize
	}
	return data, nil
}

func (p *mediaPieces) fetchCaption(ctx context.Context, client *http.Client, address, name string, w http.ResponseWriter, completed int64, track *captionTrack, init bool) (int64, error) {
	resp, err := openMediaSource(ctx, client, address)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	stream := mediaProgressWriter{captionStream{w}, &p.bytes}
	data, err := io.ReadAll(io.TeeReader(io.LimitReader(resp.Body, maxCaptionSegment+1), stream))
	if err != nil {
		return 0, err
	}
	if len(data) > maxCaptionSegment {
		return 0, application.ErrVideoCaptionSegmentSize
	}
	n := int64(len(data))
	if completed+n > maxCaptionTrack {
		return 0, application.ErrVideoSource
	}
	if err := track.appendTo(nil, data, init); err != nil {
		return 0, err
	}
	if err := savePieceVersion(name, responseVersion(resp)); err != nil {
		return 0, downloadDirectoryError(err)
	}
	if err := persistence.WriteAtomic(name, data); err != nil {
		return 0, downloadDirectoryError(err)
	}
	return n, nil
}

func publishCaptions(ctx context.Context, j *mediaJob) (string, error) {
	if j.pieces == nil || len(j.spec.Media.Tracks) != 1 {
		return "", application.ErrVideoSource
	}
	var out bytes.Buffer
	out.WriteString("WEBVTT\n\n")
	track := captionTrack{legacyLayout: j.spec.Media.CaptionHeaders == nil, seen: map[string]bool{}}
	for i := range j.spec.Media.Tracks[0] {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		data, err := readCaptionPiece(j.pieces.path(0, i))
		if err != nil {
			return "", err
		}
		_, init := slices.BinarySearch(j.spec.Media.CaptionHeaders, i)
		if err := track.appendTo(&out, data, init); err != nil {
			return "", err
		}
	}
	if err := os.MkdirAll(j.spec.Directory, 0755); err != nil {
		return "", downloadDirectoryError(err)
	}
	f, err := createTargetScratch(j)
	if err != nil {
		return "", downloadDirectoryError(err)
	}
	defer cleanTargetScratch(j.dir)
	_, err = f.Write(out.Bytes())
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return "", downloadDirectoryError(err)
	}
	return publishMediaOutput(ctx, j, f.Name())
}
