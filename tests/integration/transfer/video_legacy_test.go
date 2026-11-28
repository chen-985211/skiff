//go:build integration

package transfer_test

import (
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
