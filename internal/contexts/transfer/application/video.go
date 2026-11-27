package application

import (
	"context"
	"image"
	"net/url"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"skiff/internal/contexts/transfer/domain"
)

type MediaPlan = domain.MediaPlan

type VideoFormat struct {
	URL, Extension string
	Height         int
	AudioOnly      bool
	Plan           *MediaPlan
}
type VideoSubtitle struct {
	URL, Language, Label, Extension string
	Plan                            *MediaPlan
}
type PageVideo struct {
	Title     string
	Duration  int
	Poster    image.Image
	Target    bool
	Formats   []VideoFormat
	Subtitles []VideoSubtitle
}
type VideoSelection struct {
	Title    string
	Format   VideoFormat
	Subtitle *VideoSubtitle
}
type VideoReader func(context.Context, string, NetworkSettings) ([]PageVideo, error)

func WithVideoReader(read VideoReader) ServiceOption { return func(s *Service) { s.readVideos = read } }
func (s *Service) FindVideos(ctx context.Context, source string, network NetworkSettings) ([]PageVideo, error) {
	if !IsAttachmentPageURL(source) {
		return nil, ErrAttachmentPageURL
	}
	if s.readVideos == nil {
		return nil, ErrCommandUnavailable
	}
	s.mu.Lock()
	network = s.effectiveNetwork(network)
	s.mu.Unlock()
	if err := network.Validate(); err != nil {
		return nil, err
	}
	return s.readVideos(ctx, strings.TrimSpace(source), network)
}

var mediaNameChars = regexp.MustCompile(`[<>:"/\\|?*[:cntrl:]]`)
var mediaSuffix = regexp.MustCompile(`^[a-zA-Z0-9-]{1,35}$`)

func videoStem(title string) string {
	stem := strings.Trim(mediaNameChars.ReplaceAllString(title, "_"), " .")
	ext := path.Ext(stem)
	switch strings.ToLower(ext) {
	case ".mp4", ".m4v", ".mov", ".webm", ".ogv", ".ogg", ".m4a", ".mpd", ".m3u8":
		stem = strings.TrimRight(strings.TrimSuffix(stem, ext), " .")
	}
	if len(stem) > 160 {
		stem = stem[:160]
		for !utf8.ValidString(stem) {
			stem = stem[:len(stem)-1]
		}
	}
	if stem == "" || !validOutputName(stem) {
		return "video"
	}
	return stem
}

type mediaOutput struct {
	Stem, Group string
	Plan        *MediaPlan
}

func (s *Service) AddVideos(ctx context.Context, selected []VideoSelection, directory string, limit int, network NetworkSettings) (BatchResult, error) {
	var links []string
	names := map[string]string{}
	outputs := map[string]mediaOutput{}
	var deferred []string
	for _, video := range selected {
		f := video.Format
		if !IsAttachmentPageURL(f.URL) || !mediaSuffix.MatchString(f.Extension) {
			return BatchResult{}, ErrVideoSource
		}
		needed := 1
		if video.Subtitle != nil {
			needed++
		}
		if len(links)+needed > 100 {
			deferred = append(deferred, f.URL)
			continue
		}
		base := videoStem(video.Title)
		links = append(links, f.URL)
		names[f.URL] = base + "." + f.Extension
		outputs[f.URL] = mediaOutput{Stem: base, Group: f.URL, Plan: f.Plan}
		if t := video.Subtitle; t != nil {
			if !IsAttachmentPageURL(t.URL) || !mediaSuffix.MatchString(t.Language) || !mediaSuffix.MatchString(t.Extension) {
				return BatchResult{}, ErrVideoSource
			}
			outputs[t.URL] = mediaOutput{Stem: base, Group: f.URL, Plan: t.Plan}
			links = append(links, t.URL)
			names[t.URL] = base + "." + t.Language + "." + t.Extension
		}
	}
	result, err := s.addWithNames(ctx, strings.Join(links, "\n"), directory, AddOptions{Network: network, ConnectionLimit: limit, media: outputs}, names)
	result.Deferred += len(deferred)
	result.Remaining = append(result.Remaining, deferred...)
	return result, err
}
func MediaExtension(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimPrefix(path.Ext(u.Path), "."))
}
