package aria2

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/domain"
)

type mediaPage struct{ client *http.Client }
type videoEntry struct {
	application.PageVideo
	poster  string
	sources []videoSource
}
type videoSource struct {
	address, mime string
	height        int
}

func field(n *html.Node, key string) string { v, _ := attribute(n, key); return strings.TrimSpace(v) }
func mediaURL(base *url.URL, raw string) string {
	if u := resolveAttachmentURL(base, raw); u != nil {
		return u.String()
	}
	return ""
}
func (m mediaPage) resource(ctx context.Context, address string, limit int64) ([]byte, *url.URL, domain.SourceVersion, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", address, nil)
	if err != nil {
		return nil, nil, domain.SourceVersion{}, application.ErrVideoSource
	}
	res, err := m.client.Do(req)
	if err != nil {
		return nil, nil, domain.SourceVersion{}, application.Wrap(application.ErrVideoManifestRead, err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, nil, domain.SourceVersion{}, application.ErrVideoManifestRead
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, nil, domain.SourceVersion{}, application.Wrap(application.ErrVideoManifestRead, err)
	}
	if int64(len(b)) > limit {
		return nil, nil, domain.SourceVersion{}, application.ErrVideoManifestSize
	}
	version := responseVersion(res)
	version.Resource = address
	return b, res.Request.URL, version, nil
}

func (m mediaPage) manifest(ctx context.Context, address string) ([]byte, *url.URL, domain.MediaManifest, error) {
	data, base, version, err := m.resource(ctx, address, 2<<20)
	return data, base, domain.MediaManifest{SourceVersion: version, SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}, err
}
func (m mediaPage) thumbnail(ctx context.Context, source string) image.Image {
	b, _, _, err := m.resource(ctx, source, 2<<20)
	if err != nil {
		return nil
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > 8_000_000 {
		return nil
	}
	src, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return nil
	}
	scale := min(1.0, 200.0/float64(cfg.Width), 150.0/float64(cfg.Height))
	w, h := max(1, int(float64(cfg.Width)*scale)), max(1, int(float64(cfg.Height)*scale))
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Src, nil)
	return dst
}

// Posters share one optional time budget after all playable formats have been found.
func (m mediaPage) loadPosters(ctx context.Context, entries []videoEntry) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	byURL := map[string][]int{}
	for i, v := range entries {
		if v.poster != "" {
			byURL[v.poster] = append(byURL[v.poster], i)
		}
	}
	jobs := make(chan string, len(byURL))
	for url := range byURL {
		jobs <- url
	}
	close(jobs)
	var workers sync.WaitGroup
	for range min(4, len(byURL)) {
		workers.Go(func() {
			for url := range jobs {
				if ctx.Err() != nil {
					return
				}
				poster := m.thumbnail(ctx, url)
				for _, i := range byURL[url] {
					entries[i].Poster = poster
				}
			}
		})
	}
	workers.Wait()
}

var resLabel = regexp.MustCompile(`(?i)(?:^|[^0-9])([1-9][0-9]{1,3})p(?:$|[^a-z0-9])`)

func sourceInfo(base *url.URL, n *html.Node) videoSource {
	address := mediaURL(base, field(n, "src"))
	height, _ := strconv.Atoi(field(n, "height"))
	for _, v := range []string{field(n, "res"), field(n, "data-height"), field(n, "label"), field(n, "size"), address} {
		if height > 0 {
			break
		}
		if num, e := strconv.Atoi(v); e == nil && num > 0 {
			height = num
		} else if parts := resLabel.FindStringSubmatch(v); len(parts) > 0 {
			height, _ = strconv.Atoi(parts[1])
		}
	}
	return videoSource{address, field(n, "type"), height}
}
func (m mediaPage) formats(ctx context.Context, s videoSource) ([]application.VideoFormat, int, []application.VideoSubtitle, error) {
	ext := application.MediaExtension(s.address)
	s.mime, _, _ = mime.ParseMediaType(s.mime)
	if ext == "m3u8" || strings.Contains(strings.ToLower(s.mime), "mpegurl") {
		return m.hls(ctx, s.address, s.height)
	}
	if ext == "mpd" || s.mime == "application/dash+xml" {
		return m.dash(ctx, s.address)
	}
	switch s.mime {
	case "video/mp4":
		ext = "mp4"
	case "video/webm":
		ext = "webm"
	}
	switch ext {
	case "mp4", "m4v", "mov", "webm", "ogv", "ogg":
		return []application.VideoFormat{{URL: s.address, Height: s.height, Extension: ext}}, 0, nil, nil
	}
	return nil, 0, nil, nil
}
func ReadVideos(parent context.Context, source string, network application.NetworkSettings) ([]application.PageVideo, error) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	m := mediaPage{sourceClient(application.TransferSpec{Network: network})}
	page, err := url.Parse(source)
	if err != nil {
		return nil, application.ErrAttachmentPageURL
	}
	var entries []videoEntry
	var fallback videoEntry
	if ext := application.MediaExtension(source); ext == "mpd" || ext == "m3u8" {
		entries = []videoEntry{{PageVideo: application.PageVideo{Title: path.Base(page.Path)}, sources: []videoSource{{address: source}}}}
	} else {
		doc, final, err := readHTML(ctx, source, network)
		if err != nil {
			return nil, err
		}
		entries, fallback = htmlVideos(doc, pageBase(doc, final), page)
	}
	var wg sync.WaitGroup
	jobs := make(chan int, len(entries))
	for i := range entries {
		jobs <- i
	}
	close(jobs)
	errs := make([]error, len(entries))
	for range min(4, len(entries)) {
		wg.Go(func() {
			for i := range jobs {
				v := &entries[i]
				seen := map[string]bool{}
				for _, s := range v.sources {
					if s.address == "" || seen[s.address] {
						continue
					}
					seen[s.address] = true
					formats, seconds, subs, e := m.formats(ctx, s)
					if e != nil {
						errs[i] = e
						continue
					}
					v.Formats = append(v.Formats, formats...)
					if seconds > 0 {
						v.Duration = seconds
					}
					v.Subtitles = append(v.Subtitles, subs...)
				}
				slices.SortStableFunc(v.Formats, func(a, b application.VideoFormat) int {
					if a.AudioOnly != b.AudioOnly {
						if a.AudioOnly {
							return 1
						}
						return -1
					}
					return b.Height - a.Height
				})
				for _, f := range v.Formats {
					if f.Plan != nil {
						f.Plan.Seconds = v.Duration
						f.Plan.SourcePage = source
					}
				}
				for _, subtitle := range v.Subtitles {
					if subtitle.Plan != nil {
						subtitle.Plan.SourcePage = source
					}
				}
			}
		})
	}
	wg.Wait()
	entries = slices.DeleteFunc(entries, func(v videoEntry) bool { return len(v.Formats) == 0 })
	if len(entries) == 1 {
		v := &entries[0]
		v.fillMetadata(fallback)
		v.Target = v.Target || fallback.Target
		v.Subtitles = append(v.Subtitles, fallback.Subtitles...)
	}
	m.loadPosters(ctx, entries)
	if parent.Err() != nil || (ctx.Err() != nil && len(entries) == 0) {
		return nil, application.Wrap(application.ErrAttachmentPageRead, ctx.Err())
	}
	pos := 0
	if strings.HasSuffix(path.Dir(page.Path), "/video") {
		pos, _ = strconv.Atoi(path.Base(page.Path))
	}
	var videos []application.PageVideo
	for i, v := range entries {
		if v.Title == "" {
			if u, e := url.Parse(v.Formats[0].URL); e == nil && u.Path != "" {
				v.Title = path.Base(u.Path)
			} else {
				v.Title = fmt.Sprint(i + 1)
			}
		}
		for j := range v.Formats {
			v.Formats[j].SourcePage = source
		}
		for j := range v.Subtitles {
			v.Subtitles[j].SourcePage = source
		}
		v.Target = v.Target || i+1 == pos
		videos = append(videos, v.PageVideo)
	}
	if len(videos) == 0 {
		for _, e := range errs {
			if e != nil {
				return nil, e
			}
		}
	}
	return videos, nil
}

func htmlVideos(doc *html.Node, base, source *url.URL) ([]videoEntry, videoEntry) {
	var out []videoEntry
	var ogTitle, ogPoster string
	var ogURLs []string
	var placeholder videoEntry
	var placeholders int
	for n := range doc.Descendants() {
		switch n.DataAtom {
		case atom.Meta:
			val := field(n, "content")
			switch field(n, "property") {
			case "og:title":
				ogTitle = val
			case "og:image":
				ogPoster = mediaURL(base, val)
			case "og:video", "og:video:url", "og:video:secure_url":
				if u := mediaURL(base, val); u != "" && len(ogURLs) < 100 && !slices.Contains(ogURLs, u) {
					ogURLs = append(ogURLs, u)
				}
			}
		case atom.Video:
			if len(out) >= 100 {
				continue
			}
			v := videoEntry{poster: mediaURL(base, field(n, "poster"))}
			v.Title = field(n, "title")
			if v.Title == "" {
				v.Title = field(n, "aria-label")
			}
			v.Target = source.Fragment != "" && source.Fragment == field(n, "id")
			v.Duration = int(parseMediaDuration(field(n, "data-duration")).Round(time.Second).Seconds())
			v.sources = append(v.sources, sourceInfo(base, n))
			for ch := range n.Descendants() {
				switch ch.DataAtom {
				case atom.Source:
					v.sources = append(v.sources, sourceInfo(base, ch))
				case atom.Track:
					kind := field(ch, "kind")
					if kind != "" && kind != "captions" && kind != "subtitles" {
						continue
					}
					address := mediaURL(base, field(ch, "src"))
					if address == "" {
						continue
					}
					ext := application.MediaExtension(address)
					if ext != "srt" {
						ext = "vtt"
					}
					lang := field(ch, "srclang")
					if lang == "" {
						lang = "und"
					}
					label := field(ch, "label")
					if label == "" {
						label = lang
					}
					v.Subtitles = append(v.Subtitles, application.VideoSubtitle{URL: address, Language: lang, Label: label, Extension: ext})
				}
			}
			if slices.ContainsFunc(v.sources, func(s videoSource) bool { return s.address != "" }) {
				out = append(out, v)
			} else {
				placeholder = v
				placeholders++
			}
		}
	}
	var details []videoEntry
	for n := range doc.Descendants() {
		if n.DataAtom == atom.Script && field(n, "type") == "application/ld+json" && n.FirstChild != nil {
			var ld any
			if json.Unmarshal([]byte(n.FirstChild.Data), &ld) == nil {
				linkedVideos(ld, base, &details)
			}
		}
	}
	for _, u := range ogURLs {
		details = append(details, videoEntry{sources: []videoSource{{address: u}}})
	}
	hasPlayerSource := len(out) > 0
	byURL := make(map[string]int)
	for i, v := range out {
		for _, src := range v.sources {
			byURL[src.address] = i
		}
	}
	for _, d := range details {
		u := d.sources[0].address
		if i, found := byURL[u]; found {
			out[i].fillMetadata(d)
		} else if len(out) < 100 {
			byURL[u] = len(out)
			out = append(out, d)
		}
	}
	var fallback videoEntry
	if placeholders == 1 && !hasPlayerSource {
		fallback = placeholder
	}
	fallback.fillMetadata(videoEntry{PageVideo: application.PageVideo{Title: ogTitle}, poster: ogPoster})
	return out, fallback
}
func (v *videoEntry) fillMetadata(d videoEntry) {
	if v.Title == "" {
		v.Title = d.Title
	}
	if v.poster == "" {
		v.poster = d.poster
	}
	if v.Duration == 0 {
		v.Duration = d.Duration
	}
}

func linkedVideos(item any, base *url.URL, out *[]videoEntry) {
	if len(*out) >= 100 {
		return
	}
	switch obj := item.(type) {
	case []any:
		for _, child := range obj {
			linkedVideos(child, base, out)
		}
	case map[string]any:
		str := func(k string) string { v, _ := obj[k].(string); return v }
		if str("@type") == "VideoObject" {
			if address := mediaURL(base, str("contentUrl")); address != "" {
				poster := str("thumbnailUrl")
				if a, ok := obj["thumbnailUrl"].([]any); ok && len(a) > 0 {
					poster, _ = a[0].(string)
				}
				*out = append(*out, videoEntry{PageVideo: application.PageVideo{Title: str("name"), Duration: int(parseMediaDuration(str("duration")).Round(time.Second).Seconds())}, poster: mediaURL(base, poster), sources: []videoSource{{address: address}}})
			}
		}
		linkedVideos(obj["@graph"], base, out)
		linkedVideos(obj["video"], base, out)
		linkedVideos(obj["mainEntity"], base, out)
	}
}
func parseMediaDuration(value string) time.Duration {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.ParseFloat(value, 64); err == nil && seconds > 0 && seconds < 1e9 {
		return time.Duration(seconds * float64(time.Second))
	}
	if d, e := time.ParseDuration(strings.ToLower(strings.TrimPrefix(value, "PT"))); e == nil && d > 0 {
		return d
	}
	return 0
}
