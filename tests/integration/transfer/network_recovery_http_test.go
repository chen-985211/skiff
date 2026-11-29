//go:build integration

package transfer_test

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"skiff/internal/contexts/transfer/application"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestInitialProbeHonorsRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		probe  string
		status int
	}{
		{http.MethodHead, http.StatusTooManyRequests},
		{http.MethodGet, http.StatusServiceUnavailable},
	} {
		t.Run(tc.probe, func(t *testing.T) {
			t.Parallel()
			var retryAt atomic.Int64
			source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				deadline := retryAt.Load()
				if deadline == 0 {
					if tc.probe == http.MethodGet && r.Method == http.MethodHead {
						w.WriteHeader(http.StatusMethodNotAllowed)
						return
					}
					if r.Method != tc.probe || r.Method == http.MethodGet && r.Header.Get("Range") != "bytes=0-0" {
						t.Errorf("unexpected initial probe: %s %q", r.Method, r.Header.Get("Range"))
					}
					until := time.Now().Add(3 * time.Second)
					header := "3"
					if tc.probe == http.MethodGet {
						until = until.UTC().Truncate(time.Second)
						header = until.Format(http.TimeFormat)
					}
					retryAt.Store(until.UnixNano())
					w.Header().Set("Retry-After", header)
					w.WriteHeader(tc.status)
					return
				}
				if time.Now().UnixNano() < deadline {
					t.Errorf("%s request before the advertised Retry-After deadline", r.Method)
				}
				fmt.Fprint(w, "downloaded after backoff")
			}))
			defer source.Close()
			svc := downloadService(t)
			if n, err := svc.Add(t.Context(), source.URL+"/file", svc.Snapshot().Directory); err != nil || n != 1 {
				t.Fatalf("add = %d, %v", n, err)
			}
			task := svc.Snapshot().Tasks[0]
			if task.Status != "waiting_network" {
				t.Errorf("status after initial probe = %s, want waiting_network", task.Status)
			}
			done := awaitTask(t, svc, task.ID, func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" })
			data, err := os.ReadFile(done.Path)
			if err != nil || done.Status != "complete" || string(data) != "downloaded after backoff" {
				t.Fatalf("download after deadline: %s, %q, %v", done.Status, data, err)
			}
		})
	}
}

func TestDataResponse503RecoversAtServerDeadline(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "part.ts")
	mediaTool(t, "ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=128x96:rate=4", "-t", "0.5", "-c:v", "libx264", "-f", "mpegts", file)
	media, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"file", "video", "subtitle"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			var start atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/owner.mp4" {
					fmt.Fprint(w, "companion")
					return
				}
				if r.Method == http.MethodGet && r.Header.Get("Range") != "bytes=0-0" && start.CompareAndSwap(0, time.Now().UnixNano()) {
					w.Header().Set("Retry-After", "3")
					w.WriteHeader(503)
					return
				}
				if at := start.Load(); at != 0 && time.Since(time.Unix(0, at)) < 3*time.Second {
					t.Error("retried before the advertised deadline")
				}
				body := media
				if kind == "subtitle" {
					body = []byte("WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nHello\n")
				}
				http.ServeContent(w, r, "payload", time.Time{}, bytes.NewReader(body))
			}))
			defer srv.Close()
			svc := downloadService(t)
			dir := svc.Snapshot().Directory
			if kind == "file" {
				_, err := svc.Add(t.Context(), srv.URL+"/file.bin", dir)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				plan := &application.MediaPlan{Tracks: [][]string{{srv.URL + "/piece"}}, WebVTT: kind == "subtitle"}
				sel := application.VideoSelection{Title: "Clip", Format: application.VideoFormat{URL: srv.URL + "/video.m3u8", Plan: plan, Extension: "mp4"}}
				if kind == "subtitle" {
					sel.Format = application.VideoFormat{URL: srv.URL + "/owner.mp4", Extension: "mp4"}
					sel.Subtitle = &application.VideoSubtitle{URL: srv.URL + "/subs.m3u8", Language: "en", Extension: "vtt", Plan: plan}
				}
				if _, err := svc.AddVideos(t.Context(), []application.VideoSelection{sel}, dir, 0, application.NetworkSettings{}); err != nil {
					t.Fatal(err)
				}
			}
			tasks := svc.Snapshot().Tasks
			id := tasks[len(tasks)-1].ID
			mid := awaitTask(t, svc, id, func(v application.TaskDTO) bool { return v.Status == "waiting_network" || v.Status == "error" })
			if mid.Status != "waiting_network" {
				t.Fatalf("data response ended the task: %s", mid.Failure)
			}
			end := awaitTask(t, svc, id, func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" })
			b, err := os.ReadFile(end.Path)
			if err != nil || end.Status != "complete" || len(b) == 0 || kind == "file" && !bytes.Equal(b, media) || kind == "subtitle" && !strings.Contains(string(b), "Hello") {
				t.Fatal(end, err)
			}
		})
	}
}

func TestRetryAfterAllowsHealthyMirrors(t *testing.T) {
	for _, phase := range []string{"data", "recovery probe"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			var primaryRequests, backupRequests atomic.Int32
			var primaryWaiting, backupWaiting atomic.Bool
			source := func(requests *atomic.Int32, waiting *atomic.Bool, abortFirst bool) *httptest.Server {
				return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if waiting.Load() {
						t.Errorf("contacted throttled source again: %s %s", r.Method, r.URL)
					}
					if r.Method == http.MethodGet {
						if requests.Add(1) == 1 && abortFirst {
							panic(http.ErrAbortHandler)
						}
						waiting.Store(true)
						w.Header().Set("Retry-After", "3600")
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					fmt.Fprint(w, "file")
				}))
			}
			primary := source(&primaryRequests, &primaryWaiting, phase == "recovery probe")
			defer primary.Close()
			backup := source(&backupRequests, &backupWaiting, false)
			defer backup.Close()
			var throttledHeads atomic.Int32
			throttled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodHead || throttledHeads.Add(1) > 1 {
					t.Errorf("metadata probe ignored the mirror's Retry-After: %s", r.Method)
				}
				w.Header().Set("Retry-After", "3600")
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			defer throttled.Close()
			final := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, "file")
			}))
			defer final.Close()
			s := downloadService(t)
			finalURL := final.URL + "/backup\u00a0file"
			options := application.AddOptions{Mirrors: throttled.URL + "/file\n" + backup.URL + "/file\n" + finalURL}
			if _, err := s.AddWithOptions(t.Context(), primary.URL+"/file", s.Snapshot().Directory, options); err != nil {
				t.Fatal(err)
			}
			id := s.Snapshot().Tasks[0].ID
			end := awaitTaskWithin(t, s, id, 8*time.Second, func(r application.TaskDTO) bool { return r.Status == "complete" })
			data, err := os.ReadFile(end.Path)
			if err != nil || string(data) != "file" || !primaryWaiting.Load() || !backupWaiting.Load() || throttledHeads.Load() != 1 || end.MirrorSource != finalURL {
				t.Fatal(end, string(data), err)
			}
		})
	}
}
