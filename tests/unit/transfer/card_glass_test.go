package transfer_test

import (
	"image/color"
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/presentation"
)

// Sample the uninterrupted area between the filename and the progress
// track. Both compact and expanded cards should have their own moving face.
func TestRenderCardMaterialIlluminatesInterior(t *testing.T) {
	for _, tc := range []struct {
		name, status        string
		detail, dark, still bool
		prefs               ui.Preferences
	}{
		{name: "downloading", status: "active"}, {name: "paused", status: "paused"},
		{name: "complete in dark", status: "complete", dark: true},
		{name: "failed detail", status: "error", detail: true},
		{name: "static", status: "paused", still: true},
		{name: "reduce motion", status: "complete", prefs: ui.Preferences{ReduceMotion: true}},
		{name: "opaque", status: "error", prefs: ui.Preferences{ReduceTransparency: true}},
		{name: "high contrast", status: "error", prefs: ui.Preferences{HighContrast: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := presentation.New(nil, presentation.Actions{})
			v.Ready = true
			v.Snapshot.Preferences.StaticBackground = tc.still
			v.Snapshot.Tasks = []application.TaskDTO{{ID: "a", Name: "one.zip", Status: tc.status, Total: 100, Completed: 50, Progress: .5}}
			tt := ui.NewTesterWith(v.Render, 820, 540, ui.TesterOptions{Dark: tc.dark, Preferences: tc.prefs})
			if tc.detail {
				if err := tt.Click("查看详情 one.zip"); err != nil {
					t.Fatal(err)
				}
			}
			tt.Advance(700 * time.Millisecond)
			bar, ok := tt.Find("下载进度")
			if tc.status == "complete" {
				bar, ok = tt.Find("查看详情 one.zip")
				bar.Y += bar.H + 32
			}
			if !ok {
				t.Fatal("missing card sample area")
			}
			sample := func() []color.RGBA {
				im := tt.Image()
				var pixels []color.RGBA
				for y := int(bar.Y) - 28; y < int(bar.Y)-7; y += 5 {
					for x := int(bar.X + bar.W*.25); x < int(bar.X+bar.W*.89); x += 7 {
						pixels = append(pixels, im.RGBAAt(x, y))
					}
				}
				return pixels
			}
			first := sample()
			tt.Advance(1800 * time.Millisecond)
			next := sample()
			wantMotion := !tc.still && !tc.prefs.ReduceMotion && !tc.prefs.ReduceTransparency && !tc.prefs.HighContrast
			moved := changedFraction(first, next, 7)
			if wantMotion && moved < .27 || !wantMotion && moved > 0 {
				t.Errorf("moving interior %.0f%%, want motion %t", 100*moved, wantMotion)
			}
			// Put another task at the exact same place and time. A card that
			// only samples the window would give it the same background.
			snapshot := func(id string) []color.RGBA {
				v.Snapshot.Tasks[0].ID = id
				v.Snapshot.Preferences.StaticBackground = true
				fresh := presentation.New(nil, presentation.Actions{})
				fresh.Ready = true
				fresh.Snapshot = v.Snapshot
				tt = ui.NewTesterWith(fresh.Render, 820, 540, ui.TesterOptions{Dark: tc.dark, Preferences: tc.prefs})
				return sample()
			}
			if tc.name == "paused" || tc.name == "complete in dark" {
				unique := changedFraction(snapshot("a"), snapshot("another-task"), 9)
				if unique < .30 {
					t.Errorf("only %.0f%% of the interior belongs to the card", unique*100)
				}
			}
		})
	}
}

func changedFraction(before, after []color.RGBA, threshold int) float64 {
	var changed int
	for i, a := range before {
		b := after[i]
		lo := min(int(a.R)-int(b.R), int(a.G)-int(b.G), int(a.B)-int(b.B))
		hi := max(int(a.R)-int(b.R), int(a.G)-int(b.G), int(a.B)-int(b.B))
		if max(-lo, hi) >= threshold {
			changed++
		}
	}
	return float64(changed) / float64(len(before))
}

// In the open area below the cards, most of the contrast comes from broad
// folds. Fine reflections can come and go as the surface turns.
func TestRenderWindowLightKeepsBroadTonalFolds(t *testing.T) {
	for _, dark := range []bool{false, true} {
		v := presentation.New(nil, presentation.Actions{})
		v.Ready = true
		tt := ui.NewTesterWith(v.Render, 900, 600, ui.TesterOptions{Dark: dark})
		tt.Advance(time.Second)
		im := tt.Image()
		var sum, squares, withinPatches, samples float64
		for left := 0; left < 900; left += 90 {
			var patch, patchSquares, size float64
			for y := 380; y < 465; y += 5 {
				for x := left + 2; x < left+90; x += 5 {
					c := im.RGBAAt(x, y)
					luma := (54*float64(c.R) + 183*float64(c.G) + 19*float64(c.B)) / 256
					patch += luma
					patchSquares += luma * luma
					size++
				}
			}
			withinPatches += patchSquares - patch*patch/size
			sum, squares, samples = sum+patch, squares+patchSquares, samples+size
		}
		if mean := sum / samples; !dark && mean < 207 {
			t.Errorf("light workspace is too dim: mean luma %.1f/255", mean)
		}
		variation := squares - sum*sum/samples
		minContrast := 8.0
		if !dark {
			minContrast = 17
		}
		if contrast := math.Sqrt(variation / samples); contrast < minContrast {
			t.Errorf("dark=%t: ambient luma deviation %.1f/255, want at least %.0f", dark, contrast, minContrast)
		} else if withinPatches > .30*variation {
			t.Errorf("dark=%t: broad folds account for only %.0f%% of the contrast", dark, 100*(1-withinPatches/variation))
		}
	}
}

func TestRenderWindowLightLeftFoldReflectsIceAndLilac(t *testing.T) {
	for _, dark := range []bool{false, true} {
		v := presentation.New(nil, presentation.Actions{})
		v.Ready = true
		tt := ui.NewTesterWith(v.Render, 1440, 900, ui.TesterOptions{Dark: dark, Preferences: ui.Preferences{ReduceMotion: true}})
		im := tt.Image()
		// The exposed part of the upper-left facet narrows toward the bottom.
		// Sample below the navigation and cards so only the window is measured.
		var ice, lilac, total int
		for y := 360; y < 700; y += 8 {
			for x := 16; x < 540-y/3; x += 8 {
				c := im.RGBAAt(x, y)
				r, g, b := int(c.R), int(c.G), int(c.B)
				if g-r >= 8 && b > g {
					ice++
				}
				if r-g >= 2 && b > r {
					lilac++
				}
				total++
			}
		}
		if ice < total/10 || lilac < total/20 {
			t.Errorf("dark=%t: left fold has %d icy and %d lilac samples out of %d", dark, ice, lilac, total)
		}
	}
}

func TestRenderWindowLightLowerRightPalette(t *testing.T) {
	v := presentation.New(nil, presentation.Actions{})
	v.Ready = true
	tt := ui.NewTesterWith(v.Render, 1020, 680, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	for _, size := range [][2]int{{1020, 680}, {2016, 1134}} {
		w, h := size[0], size[1]
		tt.SetSize(w, h)
		im := tt.Image()
		brand := im.RGBAAt(132, 38)
		if int(brand.B)-int(brand.R) < 15 {
			t.Errorf("%v: expected the original cool background beside the wordmark, got %v", size, brand)
		}
		var white, blueGrey, lavender, total int
		for y := h * 65 / 100; y < h*96/100; y += 6 {
			for x := w * 60 / 100; x < w*98/100; x += 6 {
				c := im.RGBAAt(x, y)
				r, g, b := int(c.R), int(c.G), int(c.B)
				if min(r, g, b) > 228 {
					white++
				}
				if r > 177 && g-r >= 3 && b-g >= 4 && b-r < 36 {
					blueGrey++
				}
				if r > 188 && r-g >= 2 && b-r >= 4 && b-g < 28 {
					lavender++
				}
				total++
			}
		}
		if white > total/6 || blueGrey < total/3 || lavender < total/40 {
			t.Errorf("%v: lower-right field has %d near-white, %d blue-grey and %d lavender samples out of %d", size, white, blueGrey, lavender, total)
		}
	}
}

func TestRenderWindowLightKeepsRelativePositionOnResize(t *testing.T) {
	v := presentation.New(nil, presentation.Actions{})
	v.Ready = true
	tt := ui.NewTesterWith(v.Render, 1020, 680, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	// Compare background pixels only. The dock covers its greatest proportion
	// of the background in the smallest window, including its shadow.
	dock := sourceBounds(t, tt, ui.RoleToolbar, "下载工具栏")
	const shadowMargin = 14
	sample := func(w, h int) []color.RGBA {
		tt.SetSize(w, h)
		im := tt.Image()
		var pixels []color.RGBA
		for y := 60; y <= 94; y += 2 {
			for x := 50; x <= 98; x += 2 {
				if float32(y)*680/100 >= dock.Y-shadowMargin && float32(x)*1020/100 <= dock.X+dock.W+shadowMargin {
					continue
				}
				pixels = append(pixels, im.RGBAAt(x*w/100, y*h/100))
			}
		}
		return pixels
	}
	window := sample(1020, 680)
	for _, size := range [][2]int{{1500, 900}, {2016, 1134}, {1020, 680}} {
		// Pixel rounding and bitmap interpolation can differ slightly between sizes.
		if moved := changedFraction(window, sample(size[0], size[1]), 6); moved > .02 {
			t.Errorf("%v: %.0f%% of lower-right samples changed at the same relative position", size, 100*moved)
		}
	}
}

func TestCardMaterialExpandsAndReversesFromCurrentSize(t *testing.T) {
	v := presentation.New(nil, presentation.Actions{})
	v.Ready = true
	v.Snapshot.Tasks = []application.TaskDTO{
		{ID: "a", Name: "one.zip", Status: "paused", CanResume: true},
		{ID: "b", Name: "two.zip", Status: "active", CanPause: true},
	}
	tt := ui.NewTesterWith(v.Render, 1020, 600, ui.TesterOptions{Preferences: ui.Preferences{ReduceTransparency: true}})
	// Track the card surface itself: the controls stop growing at their maximum width.
	bounds := func() ui.Rect {
		t.Helper()
		card, ok := tt.AccessByRole(ui.RoleGroup, "one.zip")
		if !ok {
			t.Fatal("missing paused task card")
		}
		return card.Bounds
	}
	open := func() {
		t.Helper()
		if err := tt.Click("查看详情 one.zip"); err != nil {
			t.Fatal(err)
		}
	}
	grid := bounds()
	open()
	start := bounds()
	tt.Advance(95 * time.Millisecond)
	middle := bounds()
	tt.Advance(time.Second)
	detail := bounds()
	if math.Abs(float64(start.W-grid.W)) > .1*float64(detail.W-grid.W) ||
		!(start.W+5 < middle.W && middle.W+5 < detail.W && start.X > middle.X && middle.X > detail.X) {
		t.Fatalf("expansion: grid %v, start %v, middle %v, detail %v", grid, start, middle, detail)
	}
	if err := tt.Click("返回任务列表"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	open()
	tt.Advance(95 * time.Millisecond)
	before := bounds()
	if err := tt.Click("返回任务列表"); err != nil {
		t.Fatal(err)
	}
	after := bounds()
	if math.Abs(float64(after.W-before.W)) > .1*float64(detail.W-grid.W) ||
		math.Abs(float64(after.X-before.X)) > .1*float64(grid.X-detail.X) {
		t.Fatalf("interrupted expansion jumped: %v -> %v", before, after)
	}
	tt.Advance(time.Second)
	if end := bounds(); end != grid {
		t.Fatalf("returned to %v, want original %v", end, grid)
	}
}

func TestRenderCardMaterialStaysVisibleOnHeaderHover(t *testing.T) {
	for _, dark := range []bool{false, true} {
		v := presentation.New(nil, presentation.Actions{})
		v.Snapshot.Tasks = []application.TaskDTO{{ID: "a", Name: "one.zip", Status: "complete"}}
		tt := ui.NewTesterWith(v.Render, 1020, 680, ui.TesterOptions{Dark: dark, Preferences: ui.Preferences{ReduceMotion: true}})
		r, found := tt.Find("查看详情 one.zip")
		if !found {
			t.Fatal("missing card header")
		}
		x, y := int(r.X+r.W-40), int(r.Y+r.H/2)
		before := tt.Image().RGBAAt(x, y)
		tt.Move(float32(x), float32(y))
		tt.Advance(300 * time.Millisecond)
		if after := tt.Image().RGBAAt(x, y); before != after {
			t.Fatalf("dark=%v: header changed on hover: %v -> %v", dark, before, after)
		}
	}
}
