package transfer_test

import (
	"context"
	"image"
	"image/color"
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
	return []application.PageVideo{
		{Title: "Trailer", Poster: image.NewRGBA(image.Rect(0, 0, 64, 36)), Formats: formats[:1], Subtitles: subs, Duration: 71},
		{Title: "sintel-short.mp4", Target: true, Formats: formats, Subtitles: subs},
	}, nil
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
		gap := caption.X - (format.X + format.W)
		if math.Abs(float64(format.X-title.X)) > 1 || format.Y != caption.Y || format.H != caption.H || format.H > 34 || gap < 0 || gap > 2 {
			t.Errorf("heading %v, format %v, subtitles %v", title, format, caption)
		}
		for value, button := range map[string]ui.Rect{"MP4": format, "不保存字幕": caption} {
			text, ok := s.Find(value)
			if !ok || math.Abs(float64((text.Y+text.H/2)-(button.Y+button.H/2))) > 2 {
				t.Errorf("expected %q centered on a single line in %v, got %v", value, button, text)
			}
		}
		chooseSource(t, s, "字幕")
		chooseSource(t, s, longSubtitle)
		if n, ok := s.AccessByRole(ui.RoleMenuButton, "字幕"); !ok || n.Value != longSubtitle {
			t.Errorf("missing full subtitle value on menu button: %q", n.Value)
		}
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
		s.Key(0, ui.KeyEscape)
		chooseSource(t, s, "Trailer")
		first := sourceBounds(t, s, ui.RoleMenuButton, "字幕")
		if first.X != caption.X {
			t.Errorf("videos with different format lists have different subtitle columns: %v and %v", first.X, caption.X)
		}
	}
}

func TestRenderDropdownsMatchSelectedSourceTab(t *testing.T) {
	for _, dark := range []bool{false, true} {
		for _, opaque := range []bool{false, true} {
			base := service(t, &fakeEngine{}, &fakeRepo{})
			files := attachmentPreviewAPI{Service: base, result: []application.Attachment{
				{Title: "Notes", Filename: "notes.pdf", URL: "https://example.test/notes.pdf", Type: "PDF"},
			}}
			cases := []struct {
				api                  presentation.API
				action, menu, option string
				triggers             []string
			}{
				{files, "查找附件", "按类型勾选", "PDF", []string{"按类型勾选", "选择保存目录"}},
				{videoControlsAPI{base}, "查找视频", "字幕", longSubtitle, []string{"格式", "字幕"}},
			}
			for _, tc := range cases {
				done := make(chan func(), 1)
				v := presentation.New(tc.api, presentation.Actions{Dispatch: func(f func()) { done <- f }})
				v.Snapshot = base.Snapshot()
				v.Snapshot.Preferences.StaticBackground = true
				v.Snapshot.Preferences.RecentDirectories[0] = v.Snapshot.Directory
				v.OpenNew()
				v.URLs = "https://example.test/course"
				s := ui.NewTesterWith(v.Render, 900, 600, ui.TesterOptions{Dark: dark, Preferences: ui.Preferences{ReduceMotion: true, ReduceTransparency: opaque}})
				s.Advance(time.Second)
				tabs := sourceBounds(t, s, ui.RoleRadioGroup, "下载类型")
				tabFace := s.Image().RGBAAt(int(tabs.X+tabs.W/4), int(tabs.Y+6))
				chooseSource(t, s, "查找网页内容")
				chooseSource(t, s, tc.action)
				attachmentCompletion(t, done)()
				s.Move(2, 2)
				s.Advance(time.Second)
				for _, name := range tc.triggers {
					r := sourceBounds(t, s, ui.RoleMenuButton, name)
					im := s.Image()
					x := int(r.X + r.W/2)
					top := im.RGBAAt(x, int(r.Y+3))
					base := im.RGBAAt(x, int(r.Y+r.H-3))
					if top != tabFace || base != tabFace {
						t.Errorf("%s dark=%t opaque=%t: top %v, bottom %v, selected source tab %v", name, dark, opaque, top, base, tabFace)
					}
				}
				chooseSource(t, s, tc.menu)
				item := sourceBounds(t, s, ui.RoleMenuItemCheckBox, tc.option)
				s.Move(2, 2)
				s.Advance(time.Second)
				fill := s.Image().RGBAAt(int(item.X+item.W-12), int(item.Y+item.H/2))
				if fill != tabFace {
					t.Errorf("dark=%t opaque=%t: menu face %v, selected source tab %v", dark, opaque, fill, tabFace)
				}
				menu := sourceBounds(t, s, ui.RoleMenu, "")
				outside := func() color.RGBA {
					return s.Image().RGBAAt(int(menu.X+menu.W)+2, int(menu.Y+menu.H/2))
				}
				opened := outside()
				s.Key(0, ui.KeyEscape)
				s.Advance(time.Second)
				if closed := outside(); opened != closed {
					t.Errorf("%s casts a shadow beyond its edge: open %v, closed %v", tc.menu, opened, closed)
				}
			}
		}
	}
}

type sameQualityVideoAPI struct{ *application.Service }

func (sameQualityVideoAPI) FindVideos(context.Context, string, application.NetworkSettings) ([]application.PageVideo, error) {
	return []application.PageVideo{{Title: "Film", Formats: []application.VideoFormat{
		{URL: "https://example.test/hd.mp4", Height: 1080, Extension: "mp4"},
		{URL: "https://example.test/hd.webm", Height: 1080, Extension: "webm"},
		{URL: "https://example.test/sd.mp4", Height: 720, Extension: "mp4"},
	}}}, nil
}

func TestRenderQualityChoicesDistinguishContainers(t *testing.T) {
	for _, width := range []int{660, 1020} {
		done := make(chan func(), 1)
		v := presentation.New(sameQualityVideoAPI{service(t, &fakeEngine{}, &fakeRepo{})}, presentation.Actions{Dispatch: func(f func()) { done <- f }})
		v.OpenNew()
		v.URLs = "https://example.test/page"
		s := interactionScene(v, width, 600)
		chooseSource(t, s, "查找网页内容")
		chooseSource(t, s, "查找视频")
		attachmentCompletion(t, done)()
		s.Frame()
		if button, ok := s.AccessByRole(ui.RoleMenuButton, "画质"); !ok || button.Value != "1080p · MP4" {
			t.Fatalf("default quality %q", button.Value)
		}
		chooseSource(t, s, "画质")
		if _, ok := s.AccessByRole(ui.RoleMenuItemCheckBox, "720p"); !ok {
			t.Fatal("unique resolution lost its short label")
		}
		chooseSource(t, s, "1080p · WEBM")
		if button, ok := s.AccessByRole(ui.RoleMenuButton, "画质"); !ok || button.Value != "1080p · WEBM" {
			t.Fatalf("selected quality %q", button.Value)
		}
		menu := sourceBounds(t, s, ui.RoleMenuButton, "画质")
		label, ok := s.Find("1080p · WEBM")
		if !ok || label.X+label.W > menu.X+menu.W {
			t.Fatalf("selected format clipped: %v in %v", label, menu)
		}
	}
}
