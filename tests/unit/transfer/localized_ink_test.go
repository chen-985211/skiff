package transfer_test

import (
	"image"
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/presentation"
	"skiff/internal/contexts/transfer/presentation/i18n"
)

// Count dark glyph pixels on the static light surface at native 2× scale.
func captionInk(img *image.RGBA, area image.Rectangle) int {
	area = area.Intersect(img.Bounds())
	count := 0
	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			col := img.RGBAAt(x, y)
			if col.R < 128 && col.G < 128 && col.B < 148 {
				count++
			}
		}
	}
	return count
}

func TestRenderLocalizedStatusInk(t *testing.T) {
	const scale = 2
	v := presentation.New(nil, presentation.Actions{Reveal: func(string) error { return nil }})
	v.Ready = true
	v.Snapshot.Tasks = []application.TaskDTO{{ID: "asset", Name: "update.dmg", Path: "/sample/update.dmg", Status: "active", CanPause: true}}
	v.Snapshot.Preferences.StaticBackground = true
	scene := ui.NewTesterWith(v.Render, 1026, 718, ui.TesterOptions{Preferences: ui.Preferences{ReduceTransparency: true}})
	scene.SetScale(scale)
	for _, locale := range i18n.Languages() {
		caption, action := i18n.Text(locale, "task.downloading"), i18n.Text(locale, "task.pause")
		scene.SetLocale(locale)
		b := sourceBounds(t, scene, ui.RoleButton, action)
		edges := func() {
			t.Helper()
			img := scene.Image()
			left, right := int(math.Ceil(float64(b.X*scale))), int((b.X+b.W)*scale)
			top, bottom := int((b.Y+3)*scale), int((b.Y+b.H-3)*scale)
			if captionInk(img, image.Rect(left-2*scale, top, left+2*scale, bottom))+
				captionInk(img, image.Rect(right-2*scale, top, right+2*scale, bottom)) != 0 {
				t.Errorf("%s: status ink crossed the button's left or right inset", locale)
			}
		}
		scene.Advance(90 * time.Millisecond)
		edges()
		scene.Advance(time.Second)
		edges()

		// Compare against the entire caption rendered without a width constraint.
		// An ellipsis or a clip can otherwise satisfy a button-bounds assertion.
		ref := ui.NewTester(func(c *ui.Context) {
			ui.Box(c).Fill().Background(ui.Hex("#ffffff")).Center().Children(func() {
				ui.Text(c, caption).SingleLine().FontSize(11).FontWeight(550).TextColor(ui.Hex("#1c2330"))
			})
		}, 190, 36)
		ref.SetLocale(locale)
		ref.SetScale(scale)
		reference := ref.Image()
		expected := captionInk(reference, reference.Bounds())
		textArea := image.Rect(int((b.X+6+14+4)*scale), int(b.Y*scale), int((b.X+b.W-2)*scale), int((b.Y+b.H)*scale))
		if got := captionInk(scene.Image(), textArea); expected == 0 || got < expected*85/100 {
			t.Errorf("%s: %q paints %d ink pixels inside its button, full caption paints %d", locale, caption, got, expected)
		}
	}
}

func TestRenderLocalizedKeyboardActionFits(t *testing.T) {
	v := presentation.New(nil, presentation.Actions{})
	v.Ready = true
	v.Snapshot.Tasks = []application.TaskDTO{{ID: "asset", Name: "update.dmg", Status: "error", VideoRecovery: application.VideoRecovery{Page: "https://example.org/video", SubtitleTaskID: "captions"}}}
	for _, locale := range i18n.Languages() {
		scene := interactionScene(v, 800, 560)
		scene.SetLocale(locale)
		label := i18n.Text(locale, "video.findCaptionsAgain")
		rest := sourceBounds(t, scene, ui.RoleButton, label)
		for i := 0; i < 22 && !scene.Focused(label); i++ {
			scene.Key(0, ui.KeyTab)
		}
		if !scene.Focused(label) || !scene.HasText(label) {
			t.Fatalf("%s: keyboard focus did not reveal %q", locale, label)
		}
		b := sourceBounds(t, scene, ui.RoleButton, label)
		if b != rest {
			t.Errorf("%s: focus moved %q from %v to %v", locale, label, rest, b)
		}
		assertCaptionFits(t, locale, label, ui.Font{Size: 11, Weight: 550}, b, 14+4+2*6, 1)
	}
}
