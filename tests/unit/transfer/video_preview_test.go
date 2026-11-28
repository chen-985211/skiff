package transfer_test

import (
	"context"
	"fmt"
	"github.com/egoist/mygo/ui"
	"path/filepath"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/domain"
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

func TestVideoOutputOmitsSourceMediaExtension(t *testing.T) {
	for _, format := range []string{"mp4", "webm"} {
		engine := &fakeEngine{}
		s := service(t, engine, &fakeRepo{})
		v := application.VideoSelection{Title: "sintel-short.mp4", Format: application.VideoFormat{URL: "https://example.test/movie." + format, Extension: format}, Subtitle: &application.VideoSubtitle{URL: "https://example.test/en.vtt", Extension: "vtt", Language: "en"}}
		_, err := s.AddVideos(t.Context(), []application.VideoSelection{v}, s.Snapshot().Directory, 0, application.NetworkSettings{})
		if err != nil || len(engine.enqueued) != 2 || engine.enqueued[0].OutputName != "sintel-short."+format || engine.enqueued[1].OutputName != "sintel-short.en.vtt" {
			t.Fatalf("unexpected output names: %v, %v", engine.enqueued, err)
		}
	}
}

type previewVideoAPI struct{ *application.Service }

func (api previewVideoAPI) FindVideos(context.Context, string, application.NetworkSettings) ([]application.PageVideo, error) {
	f := []application.VideoFormat{{URL: "https://example.test/lesson.mp4", Extension: "mp4", Height: 720}}
	return []application.PageVideo{{Title: "预告", Formats: f}, {Title: "公开课", Formats: f, Target: true}}, nil
}
func TestPageResultsKeepSelectionAfterCorrectingAdvancedOptions(t *testing.T) {
	done := make(chan func(), 1)
	api := previewVideoAPI{service(t, &fakeEngine{}, &fakeRepo{})}
	v := presentation.New(api, presentation.Actions{Dispatch: func(f func()) { done <- f }})
	v.Snapshot = api.Snapshot()
	v.OpenNew()
	v.URLs = "https://example.test/course#lesson"
	scene := interactionScene(v, 800, 560)
	for _, label := range []string{"高级选项", "单文件连接上限"} {
		chooseSource(t, scene, label)
	}
	scene.Type("20")
	for _, label := range []string{"返回链接", "查找网页内容", "查找视频"} {
		chooseSource(t, scene, label)
	}
	attachmentCompletion(t, done)()
	scene.Frame()
	chooseSource(t, scene, "开始下载")
	if _, ok := scene.AccessByRole(ui.RoleTabList, "高级下载选项"); !ok {
		t.Fatalf("validation did not restore the options toolbar: %v", scene.Texts())
	}
	chooseSource(t, scene, "单文件连接上限")
	scene.Key(ui.Cmd, ui.KeyA)
	scene.Type("2")
	scene.Key(0, ui.KeyEscape)
	scene.Frame()
	if !scene.HasText("已选 1 / 2") || !scene.Focused("返回链接") {
		t.Fatalf("lost selection or focus after editing: %v", scene.Texts())
	}
}

func TestRenderVideoOptionsReverseAndRespectReducedMotion(t *testing.T) {
	for _, reduced := range []bool{false, true} {
		done := make(chan func(), 1)
		v := presentation.New(previewVideoAPI{service(t, &fakeEngine{}, &fakeRepo{})}, presentation.Actions{Dispatch: func(f func()) { done <- f }})
		v.OpenNew()
		v.URLs = "https://example.test/course#lesson"
		scene := ui.NewTesterWith(v.Render, 800, 560, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: reduced, ReduceTransparency: true}})
		scene.Advance(time.Second)
		chooseSource(t, scene, "查找网页内容")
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

func TestChangedVideoReopensDiscoveryAndPreservesCheckpointAndDraft(t *testing.T) {
	for _, reduced := range []bool{false, true} {
		t.Run(fmt.Sprint("reduced-", reduced), func(t *testing.T) {
			const page = "https://example.test/master.m3u8"
			network := application.NetworkSettings{Mode: "direct"}
			dir := t.TempDir()
			old := domain.Record{ID: "old", Name: "Clip.mp4", URL: "https://example.test/old.m3u8", Directory: dir, Status: domain.Failed,
				Failure: domain.SourceChanged, Completed: 2048, Network: network, PageMedia: true,
				Media: &domain.MediaPlan{Manifests: []domain.MediaManifest{{SourceVersion: domain.SourceVersion{Resource: page}}}}}
			e := &fakeEngine{}
			repo := &fakeRepo{state: application.State{Tasks: []domain.Record{old}}}
			s := application.New(e, repo, dir, func() string { return "new" }, application.WithVideoReader(func(_ context.Context, url string, n application.NetworkSettings) ([]application.PageVideo, error) {
				if url != page || n != network {
					t.Errorf("reopened %s with %+v", url, n)
				}
				return []application.PageVideo{{Title: "Clip", Formats: []application.VideoFormat{{URL: "https://example.test/new.m3u8", Extension: "mp4", Plan: &domain.MediaPlan{Tracks: [][]string{{"https://example.test/new.ts"}}}}}}}, nil
			}))
			if err := s.Open(t.Context()); err != nil {
				t.Fatal(err)
			}
			done := make(chan func(), 1)
			v := presentation.New(s, presentation.Actions{Dispatch: func(f func()) { done <- f }})
			v.Snapshot = s.Snapshot()
			v.URLs = "https://draft.test/my-download"
			scene := ui.NewTesterWith(v.Render, 800, 560, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: reduced, ReduceTransparency: true}})
			scene.Advance(time.Second)
			if !scene.HasText("视频来源已变化。原下载已保留，可重新查找视频。") {
				t.Fatal(scene.Texts())
			}
			chooseSource(t, scene, "重新查找视频")
			scene.Advance(65 * time.Millisecond)
			mid := sourceBounds(t, scene, ui.RoleDialog, "").W
			attachmentCompletion(t, done)()
			scene.Advance(time.Second)
			width := sourceBounds(t, scene, ui.RoleDialog, "").W
			if reduced && mid != width || !reduced && mid >= width {
				t.Fatalf("unexpected recovery sheet widths: %.1f -> %.1f", mid, width)
			}
			if !scene.HasText("已选 1 / 1") || v.Directory != dir {
				t.Fatalf("rediscovery did not return to selection: %v", scene.Texts())
			}
			chooseSource(t, scene, "开始下载")
			attachmentCompletion(t, done)()
			scene.Advance(time.Second)
			if len(e.enqueued) != 1 || e.enqueued[0].ID != "new" || e.enqueued[0].Media.Tracks[0][0] != "https://example.test/new.ts" || len(repo.state.Tasks) != 2 || repo.state.Tasks[0].Completed != 2048 || repo.state.Tasks[0].Failure != domain.SourceChanged {
				t.Fatalf("new selection changed old checkpoint: %+v", repo.state.Tasks)
			}
			v.OpenNew()
			if v.URLs != "https://draft.test/my-download" {
				t.Fatalf("lost previous draft: %s", v.URLs)
			}
		})
	}
}

func TestRediscoverFailedSubtitleKeepsCompletedVideo(t *testing.T) {
	const master = "https://example.test/master.m3u8"
	const variant = "https://example.test/720.m3u8"
	const subURL = "https://example.test/new-en.m3u8"
	for _, mode := range []string{"legacy", "current", "no tracks on owner", "owner removed", "direct subtitle"} {
		legacy := mode == "legacy"
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			owner := domain.Record{ID: "movie", URL: variant, Directory: dir, Name: "Talk.1.mp4", OutputName: "Talk.mp4", Path: filepath.Join(dir, "Talk.1.mp4"), Status: domain.Complete, PageMedia: true, Media: &domain.MediaPlan{Manifests: []domain.MediaManifest{{SourceVersion: domain.SourceVersion{Resource: master}}}}}
			failed := domain.Record{ID: "subtitle", URL: "https://example.test/old-en.m3u8", Directory: dir, Name: "Talk.en.vtt", OutputName: "Talk.en.vtt", Status: domain.Failed, Failure: domain.SourceChanged, Completed: 103, PageMedia: true, SubtitleFor: variant, Media: &domain.MediaPlan{WebVTT: true}}
			if !legacy {
				failed.Media.SourcePage = master
			}
			if mode == "direct subtitle" {
				failed.Media = nil
				failed.URL = "https://example.test/captions.srt"
			}
			repo := &fakeRepo{state: application.State{Tasks: []domain.Record{owner, failed}}}
			engine := &fakeEngine{}
			var next int
			svc := application.New(engine, repo, dir, func() string { next++; return fmt.Sprint(next) }, application.WithVideoReader(func(_ context.Context, page string, _ application.NetworkSettings) ([]application.PageVideo, error) {
				if page != master {
					t.Errorf("subtitle recovery opened %s", page)
				}
				items := []application.PageVideo{
					{Title: "Other", Formats: []application.VideoFormat{{URL: "https://example.test/other.mp4", Extension: "mp4"}}, Subtitles: []application.VideoSubtitle{{URL: "https://example.test/other.vtt", Language: "en", Label: "Other captions", Extension: "vtt"}}},
					{Title: "Talk", Formats: []application.VideoFormat{{URL: variant, Extension: "mp4"}}, Subtitles: []application.VideoSubtitle{
						{URL: "https://example.test/jp.vtt", Language: "ja", Label: "日本語", Extension: "vtt"},
						{URL: subURL, Language: "en", Label: "English", Extension: "vtt", Plan: &application.MediaPlan{WebVTT: true, Tracks: [][]string{{"https://example.test/new.vtt"}}}},
					}},
				}
				if mode == "no tracks on owner" {
					items[1].Subtitles = nil
				}
				if mode == "owner removed" {
					items = items[:1]
					items[0].Target = true
				}
				return items, nil
			}))
			if err := svc.Open(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := svc.Snapshot().Tasks[1].VideoRecovery.Page; got != master {
				t.Fatalf("reopened %s, want master playlist", got)
			}
			done := make(chan func(), 1)
			v := presentation.New(svc, presentation.Actions{Dispatch: func(f func()) { done <- f }})
			v.Snapshot = svc.Snapshot()
			scene := interactionScene(v, 930, 610)
			chooseSource(t, scene, "重新查找字幕")
			attachmentCompletion(t, done)()
			scene.Advance(time.Second)
			if mode == "no tracks on owner" {
				if !scene.HasText("此页面没有可下载的字幕。") {
					t.Fatalf("offered unrelated tracks: %v", scene.Texts())
				}
				return
			}
			if mode == "owner removed" {
				if !scene.HasText("已选 0 / 1") {
					t.Fatalf("unrelated remaining video preselected: %v", scene.Texts())
				}
				chooseSource(t, scene, "Other")
				scene.Advance(time.Second)
				if !scene.HasText("已选 1 / 1") {
					t.Fatal("could not explicitly select replacement")
				}
				return
			}
			if field, ok := scene.AccessByRole(ui.RoleMenuButton, "字幕"); !ok || field.Value != "English" {
				t.Fatalf("recovery did not select original language: %+v", field)
			}
			if _, ok := scene.AccessByRole(ui.RoleMenuButton, "格式"); ok {
				t.Fatal("subtitle recovery offered a video download format")
			}
			chooseSource(t, scene, "开始下载")
			attachmentCompletion(t, done)()
			if len(engine.enqueued) != 1 || engine.enqueued[0].URL != subURL || engine.enqueued[0].OutputName != "Talk.1.en.vtt" || len(repo.state.Tasks) != 3 || repo.state.Tasks[2].SubtitleFor != variant || repo.state.Tasks[0].Status != domain.Complete || repo.state.Tasks[1].Completed != 103 {
				t.Fatalf("subtitle recovery changed companion or checkpoint: %+v, %+v", engine.enqueued, repo.state.Tasks)
			}
		})
	}
}
