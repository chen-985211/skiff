//go:build integration

package transfer_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"skiff/internal/contexts/transfer/application"
)

func TestSegmentedSubtitleFailureAndRecovery(t *testing.T) {
	for _, tc := range []struct {
		name string
		code application.ErrorCode
	}{{"malformed", application.ErrVideoSource}, {"bad gzip", application.ErrVideoSource}, {"missing", application.ErrDownloadNotFound}, {"interrupted", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			var repaired atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/clip.mp4" {
					fmt.Fprint(w, "video")
					return
				}
				if repaired.Load() {
					fmt.Fprint(w, "WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nHello\n")
					return
				}
				switch tc.name {
				case "malformed":
					fmt.Fprint(w, "this is not a caption")
				case "bad gzip":
					w.Header().Set("Content-Encoding", "gzip")
					fmt.Fprint(w, "invalid gzip header and payload")
				case "missing":
					http.NotFound(w, r)
				case "interrupted":
					w.Header().Set("Content-Length", "1000")
					fmt.Fprint(w, "WEBVTT\n")
				}
			}))
			defer srv.Close()
			s := downloadService(t)
			sel := application.VideoSelection{Title: "Clip", Format: application.VideoFormat{URL: srv.URL + "/clip.mp4", Extension: "mp4"},
				Subtitle: &application.VideoSubtitle{URL: srv.URL + "/captions.m3u8", Language: "en", Extension: "vtt", Plan: &application.MediaPlan{WebVTT: true, Tracks: [][]string{{srv.URL + "/part.vtt"}}}}}
			if _, err := s.AddVideos(t.Context(), []application.VideoSelection{sel}, s.Snapshot().Directory, 0, application.NetworkSettings{}); err != nil {
				t.Fatal(err)
			}
			var id string
			for _, v := range s.Snapshot().Tasks {
				if v.URL == sel.Subtitle.URL {
					id = v.ID
				}
			}
			stop := func(v application.TaskDTO) bool { return v.Status == "error" || v.Status == "waiting_network" }
			for range 2 {
				row := awaitTask(t, s, id, stop)
				if tc.code == "" && row.Status != "waiting_network" || tc.code != "" && (row.Status != "error" || row.Failure != string(tc.code)) {
					t.Fatalf("subtitle failure: status %s, code %q", row.Status, row.Failure)
				}
			}
			repaired.Store(true)
			if tc.code != "" {
				if err := s.Execute(t.Context(), id, application.Retry); err != nil {
					t.Fatal(err)
				}
			}
			done := awaitTask(t, s, id, func(v application.TaskDTO) bool { return v.Status == "complete" })
			b, err := os.ReadFile(done.Path)
			if err != nil || !strings.Contains(string(b), "Hello") {
				t.Fatalf("recovered subtitles %q, %v", b, err)
			}
		})
	}
}

func TestLongSegmentedSubtitleKeepsMakingProgress(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, ".vtt") {
			fmt.Fprint(w, "video")
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(7 * time.Second):
			fmt.Fprintf(w, "WEBVTT\n\n00:00:00.000 --> 00:00:01.000\n%s\n", r.URL.Path)
		}
	}))
	defer srv.Close()
	s := downloadService(t)
	var parts []string
	for i := range 5 {
		parts = append(parts, fmt.Sprintf("%s/%d.vtt", srv.URL, i))
	}
	sel := application.VideoSelection{Title: "Clip", Format: application.VideoFormat{URL: srv.URL + "/clip.mp4", Extension: "mp4"},
		Subtitle: &application.VideoSubtitle{URL: srv.URL + "/captions.m3u8", Language: "en", Extension: "vtt", Plan: &application.MediaPlan{WebVTT: true, Tracks: [][]string{parts}}}}
	if _, err := s.AddVideos(t.Context(), []application.VideoSelection{sel}, s.Snapshot().Directory, 0, application.NetworkSettings{}); err != nil {
		t.Fatal(err)
	}
	id := s.Snapshot().Tasks[1].ID
	row := awaitTaskWithin(t, s, id, 47*time.Second, func(row application.TaskDTO) bool {
		return row.Status == "complete" || row.Status == "error" || row.Status == "waiting_network"
	})
	b, err := os.ReadFile(row.Path)
	if row.Status != "complete" || err != nil || strings.Count(string(b), "WEBVTT") != 1 || strings.Count(string(b), ".vtt\n") != 5 {
		t.Fatalf("long caption result: %s, %q, %v", row.Status, b, err)
	}
}
