package aria2

import (
	"context"
	"crypto/sha256"
	"encoding/xml"
	"fmt"
	"math"
	"math/bits"
	"net/url"
	"regexp"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/domain"
	"strconv"
	"strings"
	"time"
)

type dashPoint struct {
	T *int64 `xml:"t,attr"`
	D int64  `xml:"d,attr"`
	R int    `xml:"r,attr"`
}
type dashTemplate struct {
	Init     string      `xml:"initialization,attr"`
	Media    string      `xml:"media,attr"`
	Scale    int64       `xml:"timescale,attr"`
	Duration int64       `xml:"duration,attr"`
	Start    *int64      `xml:"startNumber,attr"`
	Offset   *int64      `xml:"presentationTimeOffset,attr"`
	Timeline []dashPoint `xml:"SegmentTimeline>S"`
}
type dashList struct {
	Init *struct {
		URL   string `xml:"sourceURL,attr"`
		Range string `xml:"range,attr"`
	} `xml:"Initialization"`
	Segments []struct {
		URL   string `xml:"media,attr"`
		Range string `xml:"mediaRange,attr"`
	} `xml:"SegmentURL"`
}
type dashNode struct {
	Base       string        `xml:"BaseURL"`
	Template   *dashTemplate `xml:"SegmentTemplate"`
	List       *dashList     `xml:"SegmentList"`
	Protection []struct{}    `xml:"ContentProtection"`
	Mime       string        `xml:"mimeType,attr"`
	Type       string        `xml:"contentType,attr"`
	Height     int           `xml:"height,attr"`
}
type dashRep struct {
	dashNode
	ID   string `xml:"id,attr"`
	Rate int    `xml:"bandwidth,attr"`
}
type dashSet struct {
	dashNode
	ID       string    `xml:"id,attr"`
	Reps     []dashRep `xml:"Representation"`
	Language string    `xml:"lang,attr"`
}
type dashPeriod struct {
	dashNode
	Sets     []dashSet `xml:"AdaptationSet"`
	Duration string    `xml:"duration,attr"`
}
type dashManifest struct {
	dashNode
	Type     string       `xml:"type,attr"`
	Duration string       `xml:"mediaPresentationDuration,attr"`
	Periods  []dashPeriod `xml:"Period"`
}

func dashBase(parent *url.URL, ref string) *url.URL {
	if parent == nil || strings.TrimSpace(ref) == "" {
		return parent
	}
	return resolveAttachmentURL(parent, ref)
}

var dashVar = regexp.MustCompile(`\$(Number|Time|Bandwidth|RepresentationID)(?:%0([1-9][0-9]?)d)?\$|\$\$`)

// Ceil to the first tick at or after the end of the period. The product can
// exceed 64 bits even when the final timestamp fits comfortably in int64.
func dashEndTick(duration time.Duration, scale, offset int64) (int64, bool) {
	if duration <= 0 || offset < 0 {
		return 0, false
	}
	hi, lo := bits.Mul64(uint64(duration), uint64(scale))
	if hi >= uint64(time.Second) {
		return 0, false
	}
	ticks, remainder := bits.Div64(hi, lo, uint64(time.Second))
	limit := uint64(math.MaxInt64 - offset)
	if ticks > limit || ticks == limit && remainder != 0 {
		return 0, false
	}
	if remainder != 0 {
		ticks++
	}
	return int64(ticks) + offset, true
}

func dashListParts(base *url.URL, list *dashList) []string {
	if len(list.Segments) == 0 || len(list.Segments) > maxMediaPieces {
		return nil
	}
	var parts []string
	if init := list.Init; init != nil {
		if init.Range != "" {
			return nil
		}
		if init.URL != "" {
			u := mediaURL(base, init.URL)
			if u == "" {
				return nil
			}
			parts = append(parts, u)
		}
	}
	for _, s := range list.Segments {
		u := mediaURL(base, s.URL)
		if s.Range != "" || u == "" {
			return nil
		}
		parts = append(parts, u)
	}
	return parts
}

func dashParts(base *url.URL, period dashPeriod, set dashSet, rep dashRep, duration time.Duration) []string {
	if base == nil {
		return nil
	}
	var list *dashList
	var tmpl dashTemplate
	for _, node := range []dashNode{period.dashNode, set.dashNode, rep.dashNode} {
		if l := node.List; l != nil {
			tmpl = dashTemplate{}
			if list == nil {
				list = &dashList{}
			}
			if l.Init != nil {
				list.Init = l.Init
			}
			if len(l.Segments) > 0 {
				list.Segments = l.Segments
			}
			continue
		}
		t := node.Template
		if t == nil {
			continue
		}
		list = nil
		if t.Media != "" {
			tmpl.Media = t.Media
		}
		if t.Init != "" {
			tmpl.Init = t.Init
		}
		if t.Start != nil {
			tmpl.Start = t.Start
		}
		if t.Scale != 0 {
			tmpl.Scale = t.Scale
		}
		if t.Duration != 0 {
			tmpl.Duration = t.Duration
		}
		if t.Offset != nil {
			tmpl.Offset = t.Offset
		}
		if t.Timeline != nil {
			tmpl.Timeline = t.Timeline
		}
	}
	if list != nil {
		return dashListParts(base, list)
	}
	if tmpl.Media == "" {
		if rep.Base != "" && application.MediaExtension(base.String()) != "mpd" {
			return []string{base.String()}
		}
		return nil
	}
	scale := max(int64(1), tmpl.Scale)
	var offset int64
	if tmpl.Offset != nil {
		offset = *tmpl.Offset
	}
	number := int64(1)
	if tmpl.Start != nil {
		number = *tmpl.Start
	}
	expand := func(pattern string, t int64) string {
		value := dashVar.ReplaceAllStringFunc(pattern, func(key string) string {
			if key == "$$" {
				return "$"
			}
			p := dashVar.FindStringSubmatch(key)
			if p[1] == "RepresentationID" {
				return rep.ID
			}
			n := number
			if p[1] == "Time" {
				n = t
			} else if p[1] == "Bandwidth" {
				n = int64(rep.Rate)
			}
			width, _ := strconv.Atoi(p[2])
			return fmt.Sprintf("%0*d", min(20, width), n)
		})
		return mediaURL(base, value)
	}
	var parts []string
	if tmpl.Init != "" {
		u := expand(tmpl.Init, 0)
		if u == "" {
			return nil
		}
		parts = append(parts, u)
	}
	points := tmpl.Timeline
	if len(points) == 0 {
		if tmpl.Duration <= 0 || duration <= 0 {
			return nil
		}
		points = []dashPoint{{D: tmpl.Duration, R: -1}}
	}
	stamp := int64(0)
	for i, p := range points {
		if p.D <= 0 {
			return nil
		}
		if p.T != nil {
			stamp = *p.T
		}
		count := int64(p.R) + 1
		if p.R < 0 {
			var end int64
			if i+1 < len(points) && points[i+1].T != nil {
				end = *points[i+1].T
			} else {
				var ok bool
				if end, ok = dashEndTick(duration, scale, offset); !ok {
					return nil
				}
			}
			if stamp < 0 || end <= stamp {
				return nil
			}
			count = 1 + (end-stamp-1)/p.D
		}
		if count <= 0 || count > int64(maxMediaPieces-len(parts)) {
			return nil
		}
		for range count {
			u := expand(tmpl.Media, stamp)
			if u == "" {
				return nil
			}
			parts = append(parts, u)
			stamp += p.D
			number++
		}
	}
	return parts
}

// Only manifests without representation IDs need the actual segment layout for identity.
func dashRenditionURL(address, kind string, set dashSet, rep dashRep, parts []string) string {
	manifest, _, _ := strings.Cut(address, "#")
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s", kind, set.ID, set.Language, rep.ID)
	if rep.ID == "" {
		fmt.Fprintf(h, "\x00%d\x00%d", rep.Rate, max(rep.Height, set.Height))
		for _, part := range parts {
			fmt.Fprintf(h, "\x00%s", part)
		}
	}
	return fmt.Sprintf("%s#skiff-dash-%x", manifest, h.Sum(nil))
}

func (m mediaPage) dash(ctx context.Context, address string) ([]application.VideoFormat, int, []application.VideoSubtitle, error) {
	b, base, manifest, err := m.manifest(ctx, address)
	if err != nil {
		return nil, 0, nil, err
	}
	var doc dashManifest
	if xml.Unmarshal(b, &doc) != nil || doc.Type == "dynamic" || len(doc.Periods) != 1 {
		return nil, 0, nil, application.ErrVideoSource
	}
	p := doc.Periods[0]
	base = dashBase(dashBase(base, doc.Base), p.Base)
	dur := parseMediaDuration(p.Duration)
	if dur == 0 {
		dur = parseMediaDuration(doc.Duration)
	}
	var video, audio []application.VideoFormat
	var subs []application.VideoSubtitle
	for _, set := range p.Sets {
		if len(set.Protection) > 0 {
			continue
		}
		for _, r := range set.Reps {
			if len(r.Protection) > 0 || len(video)+len(audio) > 100 {
				continue
			}
			u := dashBase(dashBase(base, set.Base), r.Base)
			if u == nil {
				continue
			}
			kind := r.Type
			if kind == "" {
				kind = set.Type
			}
			mime := r.Mime
			if mime == "" {
				mime = set.Mime
			}
			if kind == "" {
				kind, _, _ = strings.Cut(mime, "/")
			}
			parts := dashParts(u, p, set, r, dur)
			if len(parts) == 0 {
				continue
			}
			f := application.VideoFormat{URL: dashRenditionURL(address, kind, set, r, parts), Plan: &application.MediaPlan{Tracks: [][]string{parts}, Manifests: []domain.MediaManifest{manifest}}, Extension: "mp4", Height: max(r.Height, set.Height)}
			switch kind {
			case "video":
				video = append(video, f)
			case "audio":
				f.Extension = "m4a"
				f.AudioOnly = true
				f.Plan.AudioOnly = true
				audio = append(audio, f)
			case "text":
				if len(parts) == 1 && (application.MediaExtension(parts[0]) == "vtt" || application.MediaExtension(parts[0]) == "srt") {
					lang := set.Language
					if lang == "" {
						lang = "und"
					}
					subs = append(subs, application.VideoSubtitle{URL: parts[0], Language: lang, Label: lang, Extension: application.MediaExtension(parts[0])})
				}
			}
		}
	}
	if len(audio) > 0 {
		for i := range video {
			video[i].Plan.Tracks = append(video[i].Plan.Tracks, audio[0].Plan.Tracks[0])
			_, audioID, _ := strings.Cut(audio[0].URL, "#skiff-dash-")
			video[i].URL += "." + audioID
		}
	}
	if len(audio)+len(video) == 0 {
		return nil, 0, nil, application.ErrVideoSource
	}
	return append(video, audio...), int(dur.Round(time.Second).Seconds()), subs, nil
}
