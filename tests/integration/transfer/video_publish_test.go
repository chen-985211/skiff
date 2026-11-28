//go:build integration

package transfer_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"skiff/internal/contexts/transfer/application"
)

func TestMergedVideoPublishesWithoutOverwriting(t *testing.T) {
	source := t.TempDir()
	mediaTool(t, "ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=128x96:rate=4", "-t", "1", "-c:v", "libx264", "-f", "mpegts", filepath.Join(source, "clip.ts"))
	for _, fs := range []string{"native", "exfat"} {
		t.Run(fs, func(t *testing.T) {
			dest := t.TempDir()
			if fs == "exfat" {
				if runtime.GOOS != "darwin" {
					t.Skip("the disk image fixture uses macOS hdiutil")
				}
				image := filepath.Join(t.TempDir(), "disk.dmg")
				if out, err := exec.Command("hdiutil", "create", "-quiet", "-size", "32m", "-fs", "ExFAT", "-volname", "SkiffTest", image).CombinedOutput(); err != nil {
					t.Fatal(err, string(out))
				}
				if out, err := exec.Command("hdiutil", "attach", "-quiet", "-nobrowse", "-mountpoint", dest, image).CombinedOutput(); err != nil {
					t.Fatal(err, string(out))
				}
				t.Cleanup(func() {
					if out, err := exec.Command("hdiutil", "detach", "-quiet", dest).CombinedOutput(); err != nil {
						t.Error(err, string(out))
					}
				})
			}
			release := make(chan struct{})
			files := http.FileServer(http.Dir(source))
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				select {
				case <-release:
					files.ServeHTTP(w, r)
				case <-r.Context().Done():
				}
			}))
			defer server.Close()
			s := downloadService(t)
			format := application.VideoFormat{URL: server.URL + "/playlist.m3u8", Extension: "mp4", Plan: &application.MediaPlan{Tracks: [][]string{{server.URL + "/clip.ts"}}}}
			_, err := s.AddVideos(t.Context(), []application.VideoSelection{{Title: "Clip", Format: format}}, dest, 0, application.NetworkSettings{})
			// Occupy the reserved name after enqueue, before the mux output is published.
			original := filepath.Join(dest, "Clip.mp4")
			writeErr := os.WriteFile(original, []byte("keep this file"), 0600)
			close(release)
			if err != nil || writeErr != nil {
				t.Fatal(err, writeErr)
			}
			row := awaitTask(t, s, s.Snapshot().Tasks[0].ID, func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" })
			if row.Status != "complete" || filepath.Base(row.Path) != "Clip.1.mp4" {
				t.Fatalf("publishing alongside an existing file: %+v", row)
			}
			if names, err := filepath.Glob(filepath.Join(dest, "Clip*.mp4")); err != nil || len(names) != 2 {
				t.Fatalf("unexpected number of published files: %d, %v", len(names), err)
			}
			if got, err := os.ReadFile(original); err != nil || string(got) != "keep this file" {
				t.Fatalf("original contents %q, %v", got, err)
			}
			if stream := mediaTool(t, "ffprobe", "-v", "error", "-show_entries", "stream=codec_type", "-of", "csv=p=0", row.Path); strings.TrimSpace(stream) != "video" {
				t.Fatalf("unexpected output streams %q", stream)
			}
		})
	}
}

func TestRetryRecognizesOutputPublishedBeforeReceipt(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".vtt") {
			w.Write([]byte("WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nHello\n"))
			return
		}
		w.Write([]byte("movie"))
	}))
	defer srv.Close()
	for _, replaced := range []bool{false, true} {
		t.Run(map[bool]string{false: "same output", true: "user replacement"}[replaced], func(t *testing.T) {
			svc, _, state := downloadServiceWithClient(t)
			dest := svc.Snapshot().Directory
			const subID = "0000000000000002"
			receipt := filepath.Join(state, "media", subID, "output")
			if err := os.MkdirAll(receipt, 0700); err != nil {
				t.Fatal(err)
			}
			selection := application.VideoSelection{Title: "Clip", Format: application.VideoFormat{URL: srv.URL + "/video.mp4", Extension: "mp4"}, Subtitle: &application.VideoSubtitle{URL: srv.URL + "/captions.m3u8", Extension: "vtt", Language: "en", Plan: &application.MediaPlan{WebVTT: true, Tracks: [][]string{{srv.URL + "/piece.vtt"}}}}}
			if _, err := svc.AddVideos(t.Context(), []application.VideoSelection{selection}, dest, 0, application.NetworkSettings{}); err != nil {
				t.Fatal(err)
			}
			row := awaitTask(t, svc, subID, func(row application.TaskDTO) bool { return row.Status == "error" })
			path := filepath.Join(dest, "Clip.en.vtt")
			data, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(data), "Hello") {
				t.Fatal("first publication", err)
			}
			if replaced {
				if err := os.WriteFile(path, []byte(strings.Replace(string(data), "Hello", "Other", 1)), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Remove(receipt); err != nil {
				t.Fatal(err)
			}
			// A hard exit also leaves FFmpeg's per-task concatenated input tracks.
			scratch := filepath.Join(filepath.Dir(receipt), "merge-15421309")
			if err := os.Mkdir(scratch, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(scratch, "0"), data, 0600); err != nil {
				t.Fatal(err)
			}
			if err := svc.Execute(t.Context(), row.ID, application.Retry); err != nil {
				t.Fatal(err)
			}
			end := awaitTask(t, svc, subID, func(row application.TaskDTO) bool { return row.Status == "complete" || row.Status == "error" })
			if _, err := os.Stat(scratch); !os.IsNotExist(err) {
				t.Errorf("orphaned merge tracks after recovery: %v", err)
			}
			expected := path
			if replaced {
				expected = filepath.Join(dest, "Clip.en.1.vtt")
				old, _ := os.ReadFile(path)
				if !strings.Contains(string(old), "Other") {
					t.Fatal("lost replacement")
				}
			}
			matches, _ := filepath.Glob(filepath.Join(dest, "Clip*.vtt"))
			if end.Status != "complete" || end.Path != expected || (!replaced && len(matches) != 1) {
				t.Fatalf("retry published %s, files %v, failure %s", end.Path, matches, end.Failure)
			}
		})
	}
}

func TestMediaPublicationWaitsForDestinationDirectorySync(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires ordinary POSIX directory permissions")
	}
	t.Parallel()
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".vtt") {
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
			fmt.Fprint(w, "WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nhello\n")
			return
		}
		fmt.Fprint(w, "movie")
	}))
	defer srv.Close()
	defer release()
	s, _, state := downloadServiceWithClient(t)
	dest := s.Snapshot().Directory
	selection := application.VideoSelection{Title: "Clip", Format: application.VideoFormat{URL: srv.URL + "/file.mp4", Extension: "mp4"}, Subtitle: &application.VideoSubtitle{URL: srv.URL + "/sub.m3u8", Language: "en", Extension: "vtt", Plan: &application.MediaPlan{WebVTT: true, Tracks: [][]string{{srv.URL + "/seg.vtt"}}}}}
	if _, err := s.AddVideos(t.Context(), []application.VideoSelection{selection}, dest, 0, application.NetworkSettings{}); err != nil {
		t.Fatal(err)
	}
	// Hold the subtitle response until its owner has published and chosen its final name.
	rows := s.Snapshot().Tasks
	terminal := func(o application.TaskDTO) bool { return o.Status == "error" || o.Status == "complete" }
	if owner := awaitTask(t, s, rows[0].ID, terminal); owner.Status != "complete" {
		t.Fatal(owner)
	}
	if err := os.Chmod(dest, 0300); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dest, 0700)
	release()
	id := rows[1].ID
	row := awaitTask(t, s, id, terminal)
	if row.Failure != string(application.ErrDirectoryUnavailable) {
		t.Fatalf("published without directory sync: %+v", row)
	}
	if _, err := os.Stat(filepath.Join(state, "media", id, "output")); !os.IsNotExist(err) {
		t.Fatal("success receipt before destination sync", err)
	}
	if err := os.Chmod(dest, 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.Execute(t.Context(), id, application.Retry); err != nil {
		t.Fatal(err)
	}
	if row = awaitTask(t, s, id, terminal); row.Status != "complete" || filepath.Base(row.Path) != "Clip.en.vtt" {
		t.Fatal(row)
	}
}

func TestCompletedMediaInputRequiresReadableReadyMarker(t *testing.T) {
	for _, fault := range []string{"inaccessible", "missing"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			svc, _, state := downloadServiceWithClient(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, "WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nCaption\n")
			}))
			defer srv.Close()
			plan := &application.MediaPlan{Tracks: [][]string{{srv.URL + "/piece.vtt"}}, WebVTT: true}
			selection := application.VideoSelection{Title: "Clip", Format: application.VideoFormat{URL: srv.URL + "/track.m3u8", Extension: "vtt", Plan: plan}}
			if _, err := svc.AddVideos(t.Context(), []application.VideoSelection{selection}, svc.Snapshot().Directory, 0, application.NetworkSettings{}); err != nil {
				t.Fatal(err)
			}
			id := svc.Snapshot().Tasks[0].ID
			rpc := testAria2RPC(t, state)
			for deadline := time.Now().Add(8 * time.Second); ; {
				var raw struct{ Status string }
				rpc("tellStatus", &raw, id, []string{"status"})
				if raw.Status == "complete" {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("private input did not finish", raw.Status)
				}
				time.Sleep(25 * time.Millisecond)
			}
			cache := filepath.Join(state, "media", id)
			if err := os.Rename(cache, cache+".saved"); err != nil {
				t.Fatal(err)
			}
			if fault == "inaccessible" {
				if err := os.WriteFile(cache, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := svc.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			row := svc.Snapshot().Tasks[0]
			if row.Status != "error" || row.Failure != string(application.ErrDirectoryUnavailable) {
				t.Fatalf("unpublished media reported %s / %s", row.Status, row.Failure)
			}
			if fault == "inaccessible" {
				if err := os.Remove(cache); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Rename(cache+".saved", cache); err != nil {
				t.Fatal(err)
			}
			if err := svc.Execute(t.Context(), id, application.Retry); err != nil {
				t.Fatal(err)
			}
			end := awaitTask(t, svc, id, func(v application.TaskDTO) bool { return v.Status == "error" || v.Status == "complete" })
			if data, err := os.ReadFile(end.Path); end.Status != "complete" || err != nil || !strings.Contains(string(data), "Caption") {
				t.Fatal(end, err)
			}
		})
	}
}

func TestFirstDirectVideoCreatesDownloadDirectory(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "movie") }))
	defer server.Close()
	s := downloadService(t)
	dest := filepath.Join(t.TempDir(), "Downloads", "Skiff")
	if err := s.SetDefaultDirectory(t.Context(), dest); err != nil {
		t.Fatal(err)
	}
	sel := application.VideoSelection{Title: "Clip", Format: application.VideoFormat{URL: server.URL + "/clip.mp4", Extension: "mp4"}}
	if _, err := s.AddVideos(t.Context(), []application.VideoSelection{sel}, s.Snapshot().Directory, 0, application.NetworkSettings{}); err != nil {
		t.Fatal(err)
	}
	row := awaitTask(t, s, s.Snapshot().Tasks[0].ID, func(r application.TaskDTO) bool { return r.Status == "complete" || r.Status == "error" })
	b, err := os.ReadFile(filepath.Join(dest, "Clip.mp4"))
	if err != nil || row.Status != "complete" || string(b) != "movie" {
		t.Fatal(row, string(b), err)
	}
}
