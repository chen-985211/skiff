//go:build integration

package transfer_test

import (
	"bytes"
	"compress/gzip"
	"errors"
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

func TestReopeningMediaCacheReclaimsOnlyAbandonedPieces(t *testing.T) {
	_, client, state := downloadServiceWithClient(t)
	const id = "0000000000000001"
	cache := filepath.Join(state, "media", id, "pieces")
	if err := os.MkdirAll(cache, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"0-0", ".part-abandoned"} {
		if err := os.WriteFile(filepath.Join(cache, name), []byte("cached bytes"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	spec := application.TransferSpec{ID: id, Directory: t.TempDir(), OutputName: "movie.mp4", Paused: true, Media: &application.MediaPlan{Tracks: [][]string{{"http://127.0.0.1/first", "http://127.0.0.1/next"}}}}
	if err := client.Enqueue(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cache, ".part-abandoned")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("incomplete segment still occupies the cache: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(cache, "0-0")); err != nil || string(b) != "cached bytes" {
		t.Fatalf("lost complete segment %q, %v", b, err)
	}
}

func TestSegmentedVideoResumesAtInterruptedSegment(t *testing.T) {
	dir := t.TempDir()
	mediaTool(t, "ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=128x96:rate=8", "-t", "3", "-c:v", "libx264", "-g", "8", "-sc_threshold", "0", "-f", "hls", "-hls_time", "1", filepath.Join(dir, "film.m3u8"))
	for _, mode := range []string{"pause", "offline", "head-missing-tag", "gzip-vary", "gzip-only recovery", "gzip without range", "range rejected", "slow probes"} {
		t.Run(mode, func(t *testing.T) {
			var firstGets, conditionalGets atomic.Int32
			fullGzipOnly := mode == "gzip without range" || mode == "slow probes"
			gzipVariant := mode == "gzip-vary" || fullGzipOnly || mode == "range rejected"
			var canceledFull atomic.Bool
			var online atomic.Bool
			var once sync.Once
			second := make(chan struct{})
			files := http.FileServer(http.Dir(dir))
			var compressed bytes.Buffer
			if gzipVariant {
				source, err := os.ReadFile(filepath.Join(dir, "film0.ts"))
				if err != nil {
					t.Fatal(err)
				}
				writer := gzip.NewWriter(&compressed)
				if _, err := writer.Write(source); err != nil {
					t.Fatal(err)
				}
				if err := writer.Close(); err != nil {
					t.Fatal(err)
				}
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, ".ts") && (mode != "head-missing-tag" || r.Method != http.MethodHead) {
					w.Header().Set("ETag", `"unchanged"`)
				}
				switch r.URL.Path {
				case "/film0.ts":
					if r.Method == http.MethodGet && r.Header.Get("Range") == "" {
						if r.Header.Get("If-Match") != "" {
							conditionalGets.Add(1)
						} else {
							firstGets.Add(1)
						}
					}
					if gzipVariant {
						w.Header().Set("Vary", "Accept-Encoding")
						if mode == "slow probes" && r.Header.Get("If-Match") != "" {
							select {
							case <-time.After(4 * time.Second):
							case <-r.Context().Done():
								if r.Method == http.MethodGet && r.Header.Get("Range") == "" {
									canceledFull.Store(true)
								}
								return
							}
						}
						if r.Method == http.MethodHead {
							w.WriteHeader(http.StatusMethodNotAllowed)
							return
						}
						if mode == "range rejected" && r.Header.Get("Range") != "" {
							w.WriteHeader(http.StatusNotAcceptable)
							return
						}
						if r.Header.Get("Accept-Encoding") == "gzip" && (!fullGzipOnly || r.Header.Get("Range") == "") {
							w.Header().Set("ETag", "\"compressed\"")
							w.Header().Set("Content-Encoding", "gzip")
							http.ServeContent(w, r, "film0.ts", time.Time{}, bytes.NewReader(compressed.Bytes()))
							return
						}
					}
				case "/film1.ts":
					if mode == "gzip-only recovery" && r.Header.Get("Accept-Encoding") != "gzip" {
						w.WriteHeader(http.StatusNotAcceptable)
						return
					}
					once.Do(func() { close(second) })
					if !online.Load() {
						if mode == "pause" {
							<-r.Context().Done()
							return
						}
						panic(http.ErrAbortHandler)
					}
				}
				files.ServeHTTP(w, r)
			}))
			defer server.Close()
			s := downloadService(t)
			vs, err := s.FindVideos(t.Context(), server.URL+"/film.m3u8", application.NetworkSettings{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.AddVideos(t.Context(), []application.VideoSelection{{Title: "Film", Format: vs[0].Formats[0]}}, s.Snapshot().Directory, 0, application.NetworkSettings{}); err != nil {
				t.Fatal(err)
			}
			id := s.Snapshot().Tasks[0].ID
			select {
			case <-second:
			case <-time.After(8 * time.Second):
				t.Fatal("second segment not requested")
			}
			if mode == "pause" {
				awaitTask(t, s, id, func(v application.TaskDTO) bool { return v.Status == "active" })
				if err := s.Execute(t.Context(), id, application.Pause); err != nil {
					t.Fatal(err)
				}
				awaitTask(t, s, id, func(v application.TaskDTO) bool { return v.Status == "paused" })
				online.Store(true)
				if err := s.Execute(t.Context(), id, application.Resume); err != nil {
					t.Fatal(err)
				}
			} else {
				awaitTask(t, s, id, func(v application.TaskDTO) bool { return v.Status == "waiting_network" })
				online.Store(true)
			}
			timeout := 12 * time.Second
			if mode == "slow probes" {
				timeout += 12 * time.Second
			}
			task := awaitTaskWithin(t, s, id, timeout, func(v application.TaskDTO) bool {
				return v.Status == "complete" || v.Status == "error" || canceledFull.Load()
			})
			if task.Status != "complete" {
				t.Fatal(task)
			}
			if (fullGzipOnly || mode == "range rejected") && conditionalGets.Load() != 1 {
				t.Errorf("expected one full conditional verification, got %d", conditionalGets.Load())
			}
			if n := firstGets.Load(); n != 1 {
				t.Errorf("completed first segment fetched %d times", n)
			}
			frames := mediaTool(t, "ffprobe", "-v", "error", "-count_frames", "-select_streams", "v:0", "-show_entries", "stream=nb_read_frames", "-of", "csv=p=0", task.Path)
			if strings.TrimSpace(frames) != "24" {
				t.Errorf("resumed file has %q frames, want 24", frames)
			}
		})
	}
}
