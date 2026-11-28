//go:build integration

package transfer_test

import (
	"compress/gzip"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"skiff/internal/contexts/transfer/application"
)

func TestSubtitleResumeComparesBytesWhenValidatorDisappears(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprintf("changed=%t", changed), func(t *testing.T) {
			t.Parallel()
			const first = "WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nFirst\n"
			var resumed atomic.Bool
			var fullGets atomic.Int32
			var once sync.Once
			second := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/first":
					if !resumed.Load() {
						w.Header().Set("ETag", `"one"`)
						fmt.Fprint(w, first)
						return
					}
					if r.Method == "HEAD" || r.Header.Get("Range") != "" {
						w.WriteHeader(http.StatusMethodNotAllowed)
						return
					}
					fullGets.Add(1)
					w.Header().Set("Content-Encoding", "gzip")
					gz := gzip.NewWriter(w)
					body := first
					if changed {
						body = strings.Replace(first, "First", "Other", 1)
					}
					fmt.Fprint(gz, body)
					gz.Close()
				case "/second":
					if !resumed.Load() {
						once.Do(func() { close(second) })
						<-r.Context().Done()
						return
					}
					fmt.Fprint(w, "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nSecond\n")
				default:
					fmt.Fprint(w, "video")
				}
			}))
			defer server.Close()
			s := downloadService(t)
			plan := &application.MediaPlan{WebVTT: true, Tracks: [][]string{{server.URL + "/first", server.URL + "/second"}}}
			sel := application.VideoSelection{Title: "Clip", Format: application.VideoFormat{URL: server.URL + "/clip.mp4", Extension: "mp4"},
				Subtitle: &application.VideoSubtitle{URL: server.URL + "/subs.m3u8", Language: "en", Extension: "vtt", Plan: plan}}
			if _, err := s.AddVideos(t.Context(), []application.VideoSelection{sel}, s.Snapshot().Directory, 0, application.NetworkSettings{}); err != nil {
				t.Fatal(err)
			}
			id := s.Snapshot().Tasks[1].ID
			select {
			case <-second:
			case <-time.After(8 * time.Second):
				t.Fatal("first caption was not cached")
			}
			if err := s.Execute(t.Context(), id, application.Pause); err != nil {
				t.Fatal(err)
			}
			awaitTask(t, s, id, func(v application.TaskDTO) bool { return v.Status == "paused" })
			resumed.Store(true)
			if err := s.Execute(t.Context(), id, application.Resume); err != nil {
				t.Fatal(err)
			}
			end := awaitTask(t, s, id, func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" })
			if fullGets.Load() != 1 {
				t.Errorf("requested the complete checkpoint body %d times", fullGets.Load())
			}
			if changed {
				if end.Failure != application.FailureSourceChanged {
					t.Fatalf("replaced segment: %s, %s", end.Status, end.Failure)
				}
			} else if b, err := os.ReadFile(end.Path); err != nil || !strings.Contains(string(b), "First") || !strings.Contains(string(b), "Second") {
				t.Fatalf("matching segment: %s, %s, %v", end.Status, end.Failure, err)
			}
		})
	}
}

func TestSegmentedResumeRejectsChangedSource(t *testing.T) {
	for _, mode := range []string{"manifest", "segment", "unversioned manifest", "unversioned segments", "offline manifest", "redirect"} {
		t.Run(mode, func(t *testing.T) {
			waiting := make(chan struct{})
			var once sync.Once
			var changed atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				modified := changed.Load()
				if (mode == "manifest" || mode == "offline manifest") && r.URL.Path == "/video.m3u8" || mode == "segment" && r.URL.Path == "/one.ts" {
					w.Header().Set("ETag", fmt.Sprintf("\"edition-%t\"", modified))
				}
				switch r.URL.Path {
				case "/video.m3u8":
					fmt.Fprint(w, "#EXTM3U\n#EXTINF:1,\none.ts\n#EXTINF:1,\n")
					if modified && mode == "unversioned manifest" {
						fmt.Fprint(w, "new-two.ts\n")
					} else {
						fmt.Fprint(w, "two.ts\n")
					}
					fmt.Fprint(w, "#EXT-X-ENDLIST\n")
				case "/one.ts":
					if mode == "unversioned segments" && modified {
						fmt.Fprint(w, "newer edition!")
						return
					}
					if mode == "redirect" {
						http.Redirect(w, r, fmt.Sprintf("/edition-%t.ts", modified), http.StatusFound)
						return
					}
					fmt.Fprint(w, "cached edition")
				case "/edition-false.ts":
					w.Header().Set("ETag", `"1"`)
					fmt.Fprint(w, "cached edition")
				case "/edition-true.ts":
					w.Header().Set("ETag", `"1"`)
					fmt.Fprint(w, "new edition")
				case "/two.ts":
					once.Do(func() { close(waiting) })
					if !modified {
						if mode == "offline manifest" {
							panic(http.ErrAbortHandler)
						}
						<-r.Context().Done()
						return
					}
					fmt.Fprint(w, "next edition")
				}
			}))
			defer srv.Close()
			s, _, state := downloadServiceWithClient(t)
			items, err := s.FindVideos(t.Context(), srv.URL+"/video.m3u8", application.NetworkSettings{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.AddVideos(t.Context(), []application.VideoSelection{{Title: "Movie", Format: items[0].Formats[0]}}, s.Snapshot().Directory, 0, application.NetworkSettings{}); err != nil {
				t.Fatal(err)
			}
			select {
			case <-waiting:
			case <-time.After(8 * time.Second):
				t.Fatal("first piece was not committed")
			}
			id := s.Snapshot().Tasks[0].ID
			if mode == "offline manifest" {
				awaitTask(t, s, id, func(row application.TaskDTO) bool { return row.Status == "waiting_network" })
				changed.Store(true)
			} else {
				if err = s.Execute(t.Context(), id, application.Pause); err != nil {
					t.Fatal(err)
				}
				awaitTask(t, s, id, func(row application.TaskDTO) bool { return row.Status == "paused" })
				changed.Store(true)
				if err = s.Execute(t.Context(), id, application.Resume); err != nil {
					t.Fatal(err)
				}
			}
			row := awaitTask(t, s, id, func(row application.TaskDTO) bool { return row.Status == "error" || row.Status == "complete" })
			if row.Failure != application.FailureSourceChanged {
				t.Fatalf("source change was missed: status %s, failure %s", row.Status, row.Failure)
			}
			cache := filepath.Join(state, "media", id, "pieces")
			if b, err := os.ReadFile(filepath.Join(cache, "0-0")); err != nil || string(b) != "cached edition" {
				t.Fatal("lost the original checkpoint", err)
			}
			if _, err := os.Stat(filepath.Join(cache, "0-1")); !os.IsNotExist(err) {
				t.Fatal("mixed versions in the checkpoint", err)
			}
		})
	}
}
