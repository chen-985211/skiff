//go:build integration

package transfer_test

import (
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/domain"
	"skiff/internal/contexts/transfer/infrastructure/persistence"
	"skiff/internal/contexts/transfer/presentation"
)

func captureVideoStep(t *testing.T, scene *ui.Tester, step string) {
	t.Helper()
	scene.Move(10, 10)
	scene.Advance(time.Second)
	scene.Frame()
	dir := os.Getenv("SKIFF_VIDEO_SCREENSHOTS")
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, step+".png"))
	if err != nil {
		t.Fatal(err)
	}
	full := scene.Image()
	var frame image.Image = full
	if dlg, ok := scene.AccessByRole(ui.RoleDialog, "新建下载"); ok {
		b := dlg.Bounds
		scale := float32(full.Bounds().Dx()) / 900
		clip := image.Rect(int((b.X-8)*scale), int((b.Y-8)*scale), int((b.X+b.W+8)*scale), int((b.Y+b.H+8)*scale))
		frame = full.SubImage(clip)
	}
	if err = png.Encode(f, frame); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
}

func mediaTool(t *testing.T, tool string, args ...string) string {
	t.Helper()
	data, err := exec.CommandContext(t.Context(), tool, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v: %s", tool, err, data)
	}
	return string(data)
}
func TestWebVideoSelectionAcceptance(t *testing.T) {
	svc := downloadService(t)
	if err := svc.SetDefaultDirectory(t.Context(), filepath.Join(t.TempDir(), "课程下载")); err != nil {
		t.Fatal(err)
	}
	files := t.TempDir()
	mediaTool(t, "ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "smptebars=size=1920x1080:rate=1/4", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=16000", "-t", "492", "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", "-b:a", "24k", filepath.Join(files, "lesson.mp4"))
	mediaTool(t, "ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "gradients=s=240x136:c0=salmon:c1=midnightblue:seed=9", "-frames:v", "1", filepath.Join(files, "intro.png"))
	mediaTool(t, "ffmpeg", "-loglevel", "error", "-i", filepath.Join(files, "lesson.mp4"), "-vf", "scale=240:136", "-frames:v", "1", filepath.Join(files, "lesson.png"))
	const subs = "WEBVTT\n\n00:00:00.000 --> 00:00:01.500\nLight and colour\n"
	if err := os.WriteFile(filepath.Join(files, "lesson.vtt"), []byte(subs), 0600); err != nil {
		t.Fatal(err)
	}
	var unwanted atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/course", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<html><title>光与色彩</title><video title="课程预告" poster="/intro.png" data-duration="75" src="/intro.mp4"></video><video id="lecture" title="光与色彩 · 完整讲座" poster="/lesson.png" data-duration="492"><source src="/small.mp4" label="720p"><source src="/lesson.mp4" label="1080p"><track kind="subtitles" srclang="en" label="English" src="/lesson.vtt"></video></html>`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/intro.mp4" || r.URL.Path == "/small.mp4" {
			unwanted.Add(1)
		}
		http.FileServer(http.Dir(files)).ServeHTTP(w, r)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	updates := make(chan func(), 1)
	v := presentation.New(svc, presentation.Actions{Context: t.Context(), Dispatch: func(f func()) { updates <- f }})
	v.Snapshot = svc.Snapshot()
	scene := ui.NewTesterWith(v.Render, 900, 600, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	scene.SetScale(1.5)
	click := func(label string) {
		t.Helper()
		if err := scene.Click(label); err != nil {
			t.Fatalf("%s: %v; %v", label, err, scene.Texts())
		}
		scene.Frame()
	}
	receive := func() {
		t.Helper()
		select {
		case f := <-updates:
			f()
			scene.Frame()
		case <-time.After(12 * time.Second):
			t.Fatal("no completion")
		}
	}
	captureVideoStep(t, scene, "00-search")
	click("新建下载")
	click("下载链接")
	scene.Type(server.URL + "/course")
	scene.Frame()
	captureVideoStep(t, scene, "01-paste")
	click("查找网页内容")
	captureVideoStep(t, scene, "01-find-menu")
	click("查找视频")
	receive()
	if !scene.HasText("01:15") || !scene.HasText("08:12") {
		t.Fatal(scene.Texts())
	}
	captureVideoStep(t, scene, "02-videos")
	click("光与色彩 · 完整讲座")
	click("画质")
	click("1080p")
	click("字幕")
	click("English")
	captureVideoStep(t, scene, "03-selection")
	click("开始下载")
	receive()
	if v.DialogOpen {
		t.Fatal(scene.Texts())
	}
	dir := svc.Snapshot().Directory
	for _, task := range svc.Snapshot().Tasks {
		awaitTask(t, svc, task.ID, func(row application.TaskDTO) bool { return row.Status == "complete" })
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 || unwanted.Load() != 0 {
		t.Fatalf("files=%v unwanted=%d error=%v", entries, unwanted.Load(), err)
	}
	base := filepath.Join(dir, "光与色彩 · 完整讲座")
	b, err := os.ReadFile(base + ".en.vtt")
	if err != nil || string(b) != subs {
		t.Fatalf("subtitle %q %v", b, err)
	}
	info := mediaTool(t, "ffprobe", "-v", "error", "-show_entries", "stream=codec_type,height", "-of", "csv=p=0", base+".mp4")
	if !strings.Contains(info, "video,1080") || !strings.Contains(info, "audio") {
		t.Fatal(info)
	}
	v.Snapshot = svc.Snapshot()
	scene.Frame()
	captureVideoStep(t, scene, "04-complete")
}

func TestVideoSubtitleUsesMatchingAvailableName(t *testing.T) {
	svc := downloadService(t)
	dir := svc.Snapshot().Directory
	if err := os.WriteFile(filepath.Join(dir, "Talk.mp4"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, r.URL.Path) }))
	defer server.Close()
	_, err := svc.AddVideos(t.Context(), []application.VideoSelection{{Title: "Talk", Format: application.VideoFormat{URL: server.URL + "/movie", Extension: "mp4"}, Subtitle: &application.VideoSubtitle{URL: server.URL + "/subs", Language: "en", Extension: "vtt"}}}, dir, 0, application.NetworkSettings{})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range svc.Snapshot().Tasks {
		awaitTask(t, svc, row.ID, func(v application.TaskDTO) bool { return v.Status == "complete" })
	}
	for name, content := range map[string]string{"Talk.mp4": "keep", "Talk.1.mp4": "/movie", "Talk.1.en.vtt": "/subs"} {
		raw, e := os.ReadFile(filepath.Join(dir, name))
		if e != nil || string(raw) != content {
			t.Errorf("%s: %s %v", name, raw, e)
		}
	}
}

func TestVideosSharingSubtitlesKeepSeparateFiles(t *testing.T) {
	svc := downloadService(t)
	dir := svc.Snapshot().Directory
	if err := os.WriteFile(filepath.Join(dir, "Intro.mp4"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, r.URL.Path)
	}))
	defer srv.Close()
	subtitle := &application.VideoSubtitle{URL: srv.URL + "/shared.vtt", Language: "en", Extension: "vtt"}
	selected := []application.VideoSelection{
		{Title: "Intro", Format: application.VideoFormat{URL: srv.URL + "/one", Extension: "mp4"}, Subtitle: subtitle},
		{Title: "Talk", Format: application.VideoFormat{URL: srv.URL + "/two", Extension: "mp4"}, Subtitle: subtitle},
	}
	first, err := svc.AddVideos(t.Context(), selected, dir, 0, application.NetworkSettings{})
	if err != nil || first.Added != 4 || first.Duplicates != 0 {
		t.Fatalf("expected two video/subtitle pairs: %+v, %v", first, err)
	}
	repeat, err := svc.AddVideos(t.Context(), selected, dir, 0, application.NetworkSettings{})
	if err != nil || repeat.Added != 0 || repeat.Duplicates != 4 {
		t.Fatalf("repeated selection enqueued again: %+v, %v", repeat, err)
	}
	for _, row := range svc.Snapshot().Tasks {
		awaitTask(t, svc, row.ID, func(v application.TaskDTO) bool { return v.Status == "complete" })
	}
	for name, want := range map[string]string{"Intro.mp4": "keep", "Intro.1.mp4": "/one", "Intro.1.en.vtt": "/shared.vtt", "Talk.mp4": "/two", "Talk.en.vtt": "/shared.vtt"} {
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != want {
			t.Errorf("file %s: got %q, want %q, %v", name, got, want, err)
		}
	}
}

func TestLegacySubtitleForSameTitleStaysWithOriginalVideo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, r.URL.Path) }))
	defer srv.Close()
	_, client, state := downloadServiceWithClient(t)
	dir := t.TempDir()
	repo := persistence.Repository{Path: filepath.Join(state, "tasks.json")}
	old := []domain.Record{
		{ID: "0000000000000001", URL: srv.URL + "/first.mp4", OutputName: "Talk.mp4"},
		{ID: "0000000000000002", URL: srv.URL + "/shared.vtt", OutputName: "Talk.en.vtt"},
	}
	for i := range old {
		old[i].PageMedia, old[i].Directory, old[i].Status, old[i].Name = true, dir, domain.Paused, old[i].OutputName
	}
	if err := repo.Save(t.Context(), application.State{Version: 1, Tasks: old}); err != nil {
		t.Fatal(err)
	}
	next := 2
	svc := application.New(client, repo, dir, func() string { next++; return fmt.Sprintf("%016x", next) })
	if err := svc.Open(t.Context()); err != nil {
		t.Fatal(err)
	}
	item := application.VideoSelection{Title: "Talk", Format: application.VideoFormat{URL: srv.URL + "/second.mp4", Extension: "mp4"},
		Subtitle: &application.VideoSubtitle{URL: srv.URL + "/shared.vtt", Language: "en", Extension: "vtt"}}
	result, err := svc.AddVideos(t.Context(), []application.VideoSelection{item}, dir, 0, application.NetworkSettings{})
	if err != nil || result.Added != 2 || result.Duplicates != 0 {
		t.Fatalf("new video inherited an unrelated legacy sidecar: %+v, %v", result, err)
	}
	for _, row := range svc.Snapshot().Tasks {
		if row.Status != "paused" {
			awaitTask(t, svc, row.ID, func(v application.TaskDTO) bool { return v.Status == "complete" })
		}
	}
	for name, want := range map[string]string{"Talk.1.mp4": "/second.mp4", "Talk.1.en.vtt": "/shared.vtt"} {
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != want {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
}
