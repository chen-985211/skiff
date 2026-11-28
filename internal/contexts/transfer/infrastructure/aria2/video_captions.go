package aria2

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"skiff/internal/contexts/transfer/application"
)

func (m mediaPage) hlsSubtitle(ctx context.Context, u string, attrs map[string]string) (application.VideoSubtitle, bool) {
	language := attrs["LANGUAGE"]
	if language == "" {
		language = "und"
	}
	label := attrs["NAME"]
	if label == "" {
		label = language
	}
	s := application.VideoSubtitle{URL: u, Language: language, Label: label, Extension: application.MediaExtension(u)}
	switch s.Extension {
	case "vtt", "srt":
		return s, true
	case "m3u8":
		data, base, _, err := m.resource(ctx, u, 2<<20)
		if err != nil {
			return s, false
		}
		pieces, _, ok := hlsPieces(strings.Split(string(data), "\n"), base)
		if !ok {
			return s, false
		}
		s.Extension = "vtt"
		s.Plan = &application.MediaPlan{WebVTT: true, Tracks: [][]string{pieces}}
		return s, true
	}
	return s, false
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
	origin int64
	mapped bool
	seen   map[string]bool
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
			t.origin = ticks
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

func (t *captionTrack) appendTo(out *bytes.Buffer, data []byte) error {
	raw := strings.ReplaceAll(strings.TrimPrefix(string(data), "\ufeff"), "\r\n", "\n")
	blocks := captionGap.Split(strings.TrimSpace(raw), -1)
	if !strings.HasPrefix(blocks[0], "WEBVTT") {
		return application.ErrVideoSource
	}
	offset, ok := t.offset(blocks[0])
	if !ok {
		return application.ErrVideoSource
	}
	for _, block := range blocks[1:] {
		if loc := cueTimes.FindStringSubmatchIndex(block); loc != nil {
			start, a := cueMillis(block[loc[2]:loc[3]])
			end, b := cueMillis(block[loc[4]:loc[5]])
			if !a || !b || end < start {
				return application.ErrVideoSource
			}
			block = block[:loc[2]] + cueClock(start+offset) + " --> " + cueClock(end+offset) + block[loc[5]:]
		}
		if !t.seen[block] {
			out.WriteString(block + "\n\n")
			t.seen[block] = true
		}
	}
	return nil
}

func serveWebVTT(w http.ResponseWriter, r *http.Request, s application.TransferSpec) error {
	if len(s.Media.Tracks) != 1 {
		return application.ErrVideoSource
	}
	client := sourceClient(s)
	var out bytes.Buffer
	out.WriteString("WEBVTT\n\n")
	track := captionTrack{seen: map[string]bool{}}
	var size int
	for _, address := range s.Media.Tracks[0] {
		resp, err := openMediaSource(r.Context(), client, address)
		if err != nil {
			return err
		}
		const maxSegment = 2 << 20
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxSegment+1))
		resp.Body.Close()
		if err != nil {
			if !connectionInterrupted(err) {
				return application.Wrap(application.ErrVideoSource, err)
			}
			return err
		}
		if len(data) > maxSegment {
			return application.ErrAttachmentPageSize
		}
		size += len(data)
		if size > 16<<20 {
			return application.ErrVideoSource
		}
		if err := track.appendTo(&out, data); err != nil {
			return err
		}
	}
	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	http.ServeContent(w, r, "subtitles.vtt", time.Time{}, bytes.NewReader(out.Bytes()))
	return nil
}
