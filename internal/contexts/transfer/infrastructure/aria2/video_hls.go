package aria2

import (
	"context"
	"math"
	"net/url"
	"regexp"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/domain"
	"strconv"
	"strings"
)

const maxMediaPieces = 20000

var hlsFields = regexp.MustCompile(`([A-Z0-9-]+)=("[^"]*"|[^,]*)`)

func hlsAttrs(line string) map[string]string {
	m := map[string]string{}
	for _, v := range hlsFields.FindAllStringSubmatch(line, -1) {
		m[v[1]] = strings.Trim(v[2], "\"")
	}
	return m
}

type rendition struct {
	url, group string
	height     int
	audioOnly  bool
	inferAudio bool
}

func onlyAudioCodecs(codecs string) bool {
	for codec := range strings.SplitSeq(codecs, ",") {
		name, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(codec)), ".")
		switch name {
		case "mp4a", "ac-3", "ec-3", "ac-4", "opus", "flac", "alac", "mp3":
		default:
			return false
		}
	}
	return true
}

func hlsStreamType(unknown bool) string {
	if unknown {
		return "auto"
	}
	return "video"
}

func hlsAudioFormat(address string, parts []string, manifests ...domain.MediaManifest) application.VideoFormat {
	return application.VideoFormat{URL: address, Extension: "m4a", AudioOnly: true, Plan: &application.MediaPlan{Tracks: [][]string{parts}, AudioOnly: true, Manifests: manifests}}
}

func audioSegments(parts []string) bool {
	for _, part := range parts {
		switch application.MediaExtension(part) {
		case "aac", "mp3", "m4a", "ac3", "ec3", "eac3":
		default:
			return false
		}
	}
	return len(parts) > 0
}

func (m mediaPage) hls(ctx context.Context, address string, height int) ([]application.VideoFormat, int, []application.VideoSubtitle, error) {
	data, base, master, err := m.manifest(ctx, address)
	if err != nil {
		return nil, 0, nil, err
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r", ""), "\n")
	if len(lines) == 0 || strings.TrimPrefix(strings.TrimSpace(lines[0]), "\ufeff") != "#EXTM3U" {
		return nil, 0, nil, application.ErrVideoSource
	}
	var variants []rendition
	audios := map[string]string{}
	var subs []application.VideoSubtitle
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		switch {
		case strings.HasPrefix(line, "#EXT-X-SESSION-KEY:"):
			return nil, 0, nil, application.ErrVideoSource
		case strings.HasPrefix(line, "#EXT-X-MEDIA:"):
			a := hlsAttrs(line)
			u := mediaURL(base, a["URI"])
			group := a["GROUP-ID"]
			if a["TYPE"] == "AUDIO" && group != "" && (u != "" || a["URI"] == "") {
				// A selected entry without a URI uses the variant's own audio.
				if _, selected := audios[group]; !selected || a["DEFAULT"] == "YES" {
					audios[group] = u
				}
			}
			if a["TYPE"] == "SUBTITLES" && u != "" && len(subs) < 64 {
				if sub, ok := hlsSubtitle(u, a); ok {
					subs = append(subs, sub)
				}
			}
		case strings.HasPrefix(line, "#EXT-X-STREAM-INF:") && i+1 < len(lines):
			a := hlsAttrs(line)
			_, h, _ := strings.Cut(a["RESOLUTION"], "x")
			v, _ := strconv.Atoi(h)
			u := mediaURL(base, lines[i+1])
			if u != "" && len(variants) < 64 {
				unsized := a["RESOLUTION"] == "" && a["VIDEO"] == ""
				variants = append(variants, rendition{url: u, group: a["AUDIO"], height: v, audioOnly: unsized && onlyAudioCodecs(a["CODECS"]), inferAudio: unsized && a["CODECS"] == ""})
			}
		}
	}
	if len(variants) == 0 {
		pieces, _, dur, ok := hlsPieces(lines, base)
		if !ok {
			return nil, 0, nil, application.ErrVideoSource
		}
		if audioSegments(pieces) {
			return []application.VideoFormat{hlsAudioFormat(address, pieces, master)}, dur, subs, nil
		}
		return []application.VideoFormat{{URL: address, Height: height, Extension: "mp4", Plan: &application.MediaPlan{StreamType: hlsStreamType(height == 0), Tracks: [][]string{pieces}, Manifests: []domain.MediaManifest{master}}}}, dur, subs, nil
	}
	type track struct {
		parts    []string
		seconds  int
		manifest domain.MediaManifest
	}
	var readErr error
	get := func(u string) track {
		b, url, manifest, e := m.manifest(ctx, u)
		if e != nil {
			if readErr == nil {
				readErr = e
			}
			return track{}
		}
		parts, _, d, ok := hlsPieces(strings.Split(string(b), "\n"), url)
		if !ok {
			return track{}
		}
		return track{parts, d, manifest}
	}
	var result []application.VideoFormat
	duration := 0
	audioPieces := map[string]track{}
	for _, v := range variants {
		variant := get(v.url)
		parts, d := variant.parts, variant.seconds
		if len(parts) == 0 {
			continue
		}
		if v.audioOnly || v.inferAudio && audioSegments(parts) {
			if audioPieces[v.url].parts == nil {
				result = append(result, hlsAudioFormat(v.url, parts, master, variant.manifest))
				audioPieces[v.url] = variant
			}
			duration = max(duration, d)
			continue
		}
		tracks := [][]string{parts}
		manifests := []domain.MediaManifest{master, variant.manifest}
		if u := audios[v.group]; u != "" {
			audio, exists := audioPieces[u]
			if !exists {
				audio = get(u)
				audioPieces[u] = audio
				if len(audio.parts) > 0 {
					result = append(result, hlsAudioFormat(u, audio.parts, master, audio.manifest))
				}
			}
			if len(audio.parts) == 0 {
				continue
			}
			tracks = append(tracks, audio.parts)
			manifests = append(manifests, audio.manifest)
		}
		result = append(result, application.VideoFormat{URL: v.url, Height: v.height, Extension: "mp4", Plan: &application.MediaPlan{StreamType: hlsStreamType(v.inferAudio), Tracks: tracks, Manifests: manifests}})
		duration = max(duration, d)
	}
	if len(result) == 0 {
		if readErr != nil {
			return nil, 0, nil, readErr
		}
		return nil, 0, nil, application.ErrVideoSource
	}
	return result, duration, subs, nil
}
func hlsPieces(lines []string, base *url.URL) ([]string, []int, int, bool) {
	var parts []string
	headers := []int{}
	var seconds float64
	ended := false
	for _, line := range lines {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
		case line == "#EXT-X-ENDLIST":
			ended = true
		case strings.HasPrefix(line, "#EXT-X-KEY:"):
			if hlsAttrs(line)["METHOD"] != "NONE" {
				return nil, nil, 0, false
			}
		case strings.HasPrefix(line, "#EXT-X-BYTERANGE"), strings.HasPrefix(line, "#EXT-X-STREAM-INF"):
			return nil, nil, 0, false
		case strings.HasPrefix(line, "#EXT-X-MAP:"):
			a := hlsAttrs(line)
			u := mediaURL(base, a["URI"])
			if u == "" || a["BYTERANGE"] != "" {
				return nil, nil, 0, false
			}
			headers = append(headers, len(parts))
			parts = append(parts, u)
		case strings.HasPrefix(line, "#EXTINF:"):
			v, _, _ := strings.Cut(strings.TrimPrefix(line, "#EXTINF:"), ",")
			d, _ := strconv.ParseFloat(v, 64)
			seconds += d
		case !strings.HasPrefix(line, "#"):
			u := mediaURL(base, line)
			if u == "" {
				return nil, nil, 0, false
			}
			parts = append(parts, u)
		}
		if len(parts) > maxMediaPieces {
			return nil, nil, 0, false
		}
	}
	return parts, headers, int(math.Round(seconds)), ended && len(parts) > 0
}
