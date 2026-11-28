package application

import (
	"context"
	"image"
	"net/url"
	"path"
	"regexp"
	"slices"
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

func (in *downloadInput) matchQueuedVideo(ownerName string) {
	stem := strings.TrimSuffix(ownerName, path.Ext(ownerName))
	in.name = stem + strings.TrimPrefix(in.name, in.stem)
	in.stem = stem
}

func (in downloadInput) duplicate(queued []domain.Record, ownerAlreadyQueued bool) bool {
	if in.subtitleFor == "" {
		return len(queued) > 0
	}
	suffix := strings.TrimPrefix(in.name, in.stem)
	for _, r := range queued {
		// Older sidecars have only their reserved disk name to identify the pair.
		if r.SubtitleFor == in.subtitleFor && strings.HasSuffix(r.OutputName, suffix) ||
			ownerAlreadyQueued && r.SubtitleFor == "" && r.OutputName == in.name {
			return true
		}
	}
	return false
}

// Older queues identified DASH renditions by their position in the manifest.
func (s *Service) queuedRenditionURL(f VideoFormat, directory string) string {
	manifest, _, dash := strings.Cut(f.URL, "#skiff-dash-")
	if !dash || f.Plan == nil {
		return f.URL
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, task := range s.tasks {
		r := task.Record()
		if r.Media != nil && r.SubtitleFor == "" && queuedInDirectory(r.Status, r.Directory, directory) &&
			strings.HasPrefix(r.URL, manifest+"#skiff-rendition-") && slices.EqualFunc(r.Media.Tracks, f.Plan.Tracks, slices.Equal[[]string]) {
			return r.URL
		}
	}
	return f.URL
}

func (s *Service) AddVideos(ctx context.Context, selected []VideoSelection, directory string, limit int, network NetworkSettings) (BatchResult, error) {
	if len(selected) == 0 {
		return BatchResult{}, ErrLinksRequired
	}
	var inputs []downloadInput
	var deferred []string
	for _, video := range selected {
		f := video.Format
		f.URL = strings.TrimSpace(f.URL)
		if !IsAttachmentPageURL(f.URL) || !mediaSuffix.MatchString(f.Extension) {
			return BatchResult{}, ErrVideoSource
		}
		needed := 1
		if video.Subtitle != nil {
			needed++
		}
		if len(inputs)+needed > 100 {
			deferred = append(deferred, f.URL)
			continue
		}
		f.URL = s.queuedRenditionURL(f, directory)
		base := videoStem(video.Title)
		inputs = append(inputs, downloadInput{url: f.URL, name: base + "." + f.Extension, stem: base, group: f.URL, plan: f.Plan})
		if t := video.Subtitle; t != nil {
			if !IsAttachmentPageURL(t.URL) || !mediaSuffix.MatchString(t.Language) || !mediaSuffix.MatchString(t.Extension) {
				return BatchResult{}, ErrVideoSource
			}
			inputs = append(inputs, downloadInput{url: strings.TrimSpace(t.URL), name: base + "." + t.Language + "." + t.Extension, stem: base, group: f.URL, subtitleFor: f.URL, plan: t.Plan})
		}
	}
	result, err := s.queueDownloads(ctx, inputs, BatchResult{}, directory, AddOptions{Network: network, ConnectionLimit: limit})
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

// VideoRecovery reopens discovery using the failed task's source and settings.
type VideoRecovery struct {
	Page        string
	Network     NetworkSettings
	Connections int
}

func videoRecovery(t domain.Task) VideoRecovery {
	r := t.Record()
	if r.RemovalPending || r.Status != domain.Failed || r.Media == nil || !t.ResumeBlocked() {
		return VideoRecovery{}
	}
	page := r.Media.SourcePage
	if page == "" {
		switch {
		case r.Media.WebVTT && r.SubtitleFor != "":
			page = r.SubtitleFor
		case len(r.Media.Manifests) > 0 && r.Media.Manifests[0].Resource != "":
			page = r.Media.Manifests[0].Resource
		default:
			page = r.URL
		}
	}
	return VideoRecovery{Page: page, Network: r.Network, Connections: r.RequestedConnections}
}
