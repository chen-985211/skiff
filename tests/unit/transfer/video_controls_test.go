package transfer_test

import (
	"context"
	"image"
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/presentation"
)

type videoControlsAPI struct{ *application.Service }

const longSubtitle = "Português do Brasil · Audiodescrição"

func (videoControlsAPI) FindVideos(context.Context, string, application.NetworkSettings) ([]application.PageVideo, error) {
	formats := []application.VideoFormat{{URL: "https://example.test/film.mp4", Extension: "mp4"}, {URL: "https://example.test/film.webm", Extension: "webm"}}
	subs := []application.VideoSubtitle{{Label: longSubtitle, Language: "pt-BR", URL: "https://example.test/sub.vtt", Extension: "vtt"}}
	return []application.PageVideo{{Title: "Trailer", Poster: image.NewRGBA(image.Rect(0, 0, 64, 36)), Formats: formats, Subtitles: subs, Duration: 71}, {Title: "sintel-short.mp4", Target: true, Formats: formats, Subtitles: subs}}, nil
}

func TestVideoSelectorsAlignWithHeadingAndKeepColumnsWhenValueChanges(t *testing.T) {
	for _, width := range []int{660, 1020} {
		api := videoControlsAPI{service(t, &fakeEngine{}, &fakeRepo{})}
		done := make(chan func(), 1)
		v := presentation.New(api, presentation.Actions{Dispatch: func(f func()) { done <- f }})
		v.OpenNew()
		v.URLs = "https://example.test/course"
		s := interactionScene(v, width, 600)
		chooseSource(t, s, "查找网页内容")
		chooseSource(t, s, "查找视频")
		attachmentCompletion(t, done)()
		s.Frame()
		title := sourceBounds(t, s, ui.RoleText, "网页视频")
		trailer := sourceBounds(t, s, ui.RoleCheckBox, "Trailer")
		film := sourceBounds(t, s, ui.RoleCheckBox, "sintel-short.mp4")
		if trailer.X != film.X {
			t.Errorf("posters moved selection column: %v, %v", trailer, film)
		}
		format := sourceBounds(t, s, ui.RoleMenuButton, "格式")
		caption := sourceBounds(t, s, ui.RoleMenuButton, "字幕")
		if format.X != title.X || format.Y != caption.Y || format.H != caption.H || math.Abs(float64(format.W-caption.W)) > 1 || caption.X-format.X-format.W < 8 {
			t.Errorf("heading %v, format %v, subtitles %v", title, format, caption)
		}
		chooseSource(t, s, "字幕")
		chooseSource(t, s, longSubtitle)
		if after := sourceBounds(t, s, ui.RoleMenuButton, "字幕"); after != caption {
			t.Errorf("subtitle changed field bounds: %v -> %v", caption, after)
		}
		if f := sourceBounds(t, s, ui.RoleMenuButton, "格式"); f != format {
			t.Errorf("neighbour shifted: %v -> %v", format, f)
		}
		s.Key(0, ui.KeyDown)
		n, ok := s.AccessByRole(ui.RoleMenuItemCheckBox, longSubtitle)
		if !ok || !n.Checked {
			t.Fatal("selected full subtitle not readable in keyboard menu")
		}
	}
}

func TestRenderDropdownRestingFaceStaysCloseToOpaquePanel(t *testing.T) {
	for _, dark := range []bool{false, true} {
		v := presentation.New(nil, presentation.Actions{})
		v.Ready = true
		s := ui.NewTesterWith(v.Render, 900, 600, ui.TesterOptions{Dark: dark, Preferences: ui.Preferences{ReduceMotion: true, ReduceTransparency: true}})
		chooseSource(t, s, "设置")
		s.Move(2, 2)
		s.Advance(time.Second)
		r := sourceBounds(t, s, ui.RoleMenuButton, "全局限速 · 不限速")
		im := s.Image()
		x := int(r.X + r.W/2)
		inside := im.RGBAAt(x, int(r.Y+4))
		outside := im.RGBAAt(x, int(r.Y-3))
		if diff := math.Abs(float64(inside.R) - float64(outside.R)); diff > 10 {
			t.Errorf("dark=%t face %v, surrounding panel %v, contrast %.0f", dark, inside, outside, diff)
		}
	}
}
