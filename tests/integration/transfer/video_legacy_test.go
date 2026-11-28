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
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestOldUnversionedSegmentCannotMixWithReplacedSource(t *testing.T) {
	var next atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/two" {
			next.Add(1)
		}
		fmt.Fprint(w, "new edition")
	}))
	defer srv.Close()
	s, _, state := downloadServiceWithClient(t)
	id := "0000000000000001"
	cache := filepath.Join(state, "media", id, "pieces")
	if err := os.MkdirAll(cache, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "0-0"), []byte("old edition"), 0600); err != nil {
		t.Fatal(err)
	}
	sel := application.VideoSelection{Title: "Legacy", Format: application.VideoFormat{URL: srv.URL + "/video.m3u8", Extension: "mp4",
		Plan: &application.MediaPlan{Tracks: [][]string{{srv.URL + "/one", srv.URL + "/two"}}}}}
	if _, err := s.AddVideos(t.Context(), []application.VideoSelection{sel}, s.Snapshot().Directory, 0, application.NetworkSettings{}); err != nil {
		t.Fatal(err)
	}
	row := awaitTask(t, s, id, func(v application.TaskDTO) bool { return v.Status == "error" })
	if row.Failure != application.FailureSourceChanged || next.Load() != 0 {
		t.Fatalf("failure %s, fetched next piece %d times", row.Failure, next.Load())
	}
}

func TestOldUnversionedSegmentCanFinishWithMatchingContent(t *testing.T) {
	files := t.TempDir()
	mediaTool(t, "ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=128x96:rate=4", "-t", "2", "-c:v", "libx264", "-g", "4", "-sc_threshold", "0", "-f", "hls", "-hls_time", "1", filepath.Join(files, "movie.m3u8"))
	handler := http.FileServer(http.Dir(files))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/movie0.ts" {
			handler.ServeHTTP(w, r)
			return
		}
		body, err := os.ReadFile(filepath.Join(files, "movie0.ts"))
		if err != nil {
			t.Error(err)
			return
		}
		// Twelve seconds overall, with progress well inside the upstream idle interval.
		for i := range 3 {
			if i > 0 {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(6 * time.Second):
				}
			}
			w.Write(body[i*len(body)/3 : (i+1)*len(body)/3])
			w.(http.Flusher).Flush()
		}
	}))
	defer srv.Close()
	s, _, state := downloadServiceWithClient(t)
	const id = "0000000000000001"
	cache := filepath.Join(state, "media", id, "pieces")
	if err := os.MkdirAll(cache, 0700); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(filepath.Join(files, "movie0.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "0-0"), first, 0600); err != nil {
		t.Fatal(err)
	}
	sel := application.VideoSelection{Title: "Legacy", Format: application.VideoFormat{URL: srv.URL + "/movie.m3u8", Extension: "mp4",
		Plan: &application.MediaPlan{Tracks: [][]string{{srv.URL + "/movie0.ts", srv.URL + "/movie1.ts"}}}}}
	if _, err := s.AddVideos(t.Context(), []application.VideoSelection{sel}, s.Snapshot().Directory, 0, application.NetworkSettings{}); err != nil {
		t.Fatal(err)
	}
	row := awaitTaskWithin(t, s, id, 24*time.Second, func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" })
	if row.Status != "complete" {
		t.Fatal(row.Failure)
	}
	if frames := mediaTool(t, "ffprobe", "-v", "error", "-count_frames", "-select_streams", "v:0", "-show_entries", "stream=nb_read_frames", "-of", "csv=p=0", row.Path); strings.TrimSpace(frames) != "8" {
		t.Fatal(frames)
	}
}

func TestStalledCheckpointBodyReleasesDownloadSlot(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "10")
		fmt.Fprint(w, "x")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	defer srv.CloseClientConnections()
	s, _, state := downloadServiceWithClient(t)
	const id = "0000000000000001"
	cache := filepath.Join(state, "media", id, "pieces")
	if err := os.MkdirAll(cache, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "0-0"), []byte("xxxxxxxxxx"), 0600); err != nil {
		t.Fatal(err)
	}
	sel := application.VideoSelection{Title: "Legacy", Format: application.VideoFormat{URL: srv.URL + "/movie.m3u8", Extension: "mp4",
		Plan: &application.MediaPlan{Tracks: [][]string{{srv.URL + "/one", srv.URL + "/two"}}}}}
	if _, err := s.AddVideos(t.Context(), []application.VideoSelection{sel}, s.Snapshot().Directory, 0, application.NetworkSettings{}); err != nil {
		t.Fatal(err)
	}
	awaitTaskWithin(t, s, id, 16*time.Second, func(v application.TaskDTO) bool { return v.Status == "waiting_network" })
}

func TestCheckpointValidationUsesEngineBandwidthLimits(t *testing.T) {
	for _, limit := range []string{"task", "global"} {
		t.Run(limit, func(t *testing.T) {
			t.Parallel()
			data := bytes.Repeat([]byte("bandwidth"), 256<<10)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/last" {
					fmt.Fprint(w, "end")
					return
				}
				w.Write(data)
			}))
			defer srv.Close()
			_, client, state := downloadServiceWithClient(t)
			const id = "0000000000000001"
			dir := filepath.Join(state, "media", id, "pieces")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"0-0", "0-1"} {
				if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			spec := application.TransferSpec{ID: id, Directory: t.TempDir(), Media: &application.MediaPlan{
				Tracks: [][]string{{srv.URL + "/one", srv.URL + "/two", srv.URL + "/last"}},
			}}
			const rate = 1 << 20
			if limit == "global" {
				if err := client.SetDownloadLimit(t.Context(), "", rate); err != nil {
					t.Fatal(err)
				}
			} else {
				spec.DownloadLimit = rate
			}
			start := time.Now()
			if err := client.Enqueue(t.Context(), spec); err != nil {
				t.Fatal(err)
			}
			rpc := testAria2RPC(t, state)
			for {
				var row struct{ Status, CompletedLength string }
				rpc("tellStatus", &row, id, []string{"status", "completedLength"})
				if row.Status == "complete" {
					accounted, err := strconv.Atoi(row.CompletedLength)
					if err != nil || accounted < 2*len(data) || time.Since(start) < 2*time.Second {
						t.Fatalf("%s cap bypassed: %d of %d cached bytes accounted for in %v", limit, accounted, 2*len(data), time.Since(start))
					}
					break
				}
				if row.Status == "error" || time.Since(start) > 20*time.Second {
					t.Fatalf("private transfer ended with %+v", row)
				}
				time.Sleep(50 * time.Millisecond)
			}
		})
	}
}
