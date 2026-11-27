package transfer_test

import (
	"context"
	"fmt"
	"github.com/egoist/mygo/ui"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/presentation"
	"testing"
	"time"
)

func TestBatchVideosInspectDirectFilesAfterSegmentedSources(t *testing.T) {
	engine := &fakeEngine{}
	svc := service(t, engine, &fakeRepo{})
	var selected []application.VideoSelection
	for i := range 10 {
		f := application.VideoFormat{URL: fmt.Sprintf("https://example.test/video/%d", i), Extension: "mp4"}
		if i < 9 {
			f.Plan = &application.MediaPlan{Tracks: [][]string{{f.URL}}}
		}
		selected = append(selected, application.VideoSelection{Title: fmt.Sprintf("Lesson %d", i), Format: f})
	}
	_, err := svc.AddVideos(t.Context(), selected, svc.Snapshot().Directory, 0, application.NetworkSettings{})
	if err != nil || len(engine.enqueued) != 10 {
		t.Fatalf("queued %d videos: %v", len(engine.enqueued), err)
	}
	if engine.enqueued[9].Version.ETag == "" {
		t.Fatal("direct video did not receive its source metadata")
	}
}

type previewVideoAPI struct{ *application.Service }

func (api previewVideoAPI) FindVideos(context.Context, string, application.NetworkSettings) ([]application.PageVideo, error) {
	f := []application.VideoFormat{{URL: "https://example.test/lesson.mp4", Extension: "mp4", Height: 720}}
	return []application.PageVideo{{Title: "预告", Formats: f}, {Title: "公开课", Formats: f, Target: true}}, nil
}
func TestRenderVideoOptionsReverseAndRespectReducedMotion(t *testing.T) {
	for _, reduced := range []bool{false, true} {
		done := make(chan func(), 1)
		v := presentation.New(previewVideoAPI{service(t, &fakeEngine{}, &fakeRepo{})}, presentation.Actions{Dispatch: func(f func()) { done <- f }})
		v.OpenNew()
		v.URLs = "https://example.test/course#lesson"
		scene := ui.NewTesterWith(v.Render, 800, 560, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: reduced, ReduceTransparency: true}})
		scene.Advance(time.Second)
		chooseSource(t, scene, "查找视频")
		attachmentCompletion(t, done)()
		scene.Advance(time.Second)
		if !scene.HasText("已选 1 / 2") {
			t.Fatal(scene.Texts())
		}
		y := func() float32 { return sourceBounds(t, scene, ui.RoleCheckBox, "公开课").Y }
		base := y()
		chooseSource(t, scene, "预告")
		scene.Advance(65 * time.Millisecond)
		mid := y()
		if mid <= base {
			t.Fatalf("options did not expand: %v %v", base, mid)
		}
		chooseSource(t, scene, "预告")
		scene.Advance(time.Second)
		if y() != base {
			t.Fatalf("interrupted selection did not collapse: %v %v", base, y())
		}
		chooseSource(t, scene, "预告")
		scene.Advance(time.Second)
		if reduced && mid != y() || !reduced && mid >= y() {
			t.Errorf("unexpected intermediate row position reduced=%v: %v %v %v", reduced, base, mid, y())
		}
	}
}
