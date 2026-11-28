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
	"sync"
	"testing"
	"time"
)

func TestLateVideoCollisionKeepsEarlySubtitlesWithTheirMovie(t *testing.T) {
	for _, kind := range []string{"direct subtitles", "segmented subtitles", "occupied companion", "remove completed owner"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			segment := filepath.Join(dir, "part.ts")
			mediaTool(t, "ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=64x48:rate=1", "-t", "1", "-c:v", "libx264", "-f", "mpegts", segment)
			gate, delivered := make(chan struct{}), make(chan struct{})
			resume := sync.OnceFunc(func() { close(gate) })
			gotCaption := sync.OnceFunc(func() { close(delivered) })
			const captions = "WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nLecture\n"
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, ".ts") {
					select {
					case <-gate:
					case <-r.Context().Done():
						return
					}
					http.ServeFile(w, r, segment)
					return
				}
				fmt.Fprint(w, captions)
				if r.Method == "GET" {
					gotCaption()
				}
			}))
			defer srv.Close()
			defer resume()
			s := downloadService(t)
			sub := application.VideoSubtitle{URL: srv.URL + "/en.vtt", Language: "en", Extension: "vtt"}
			if kind == "segmented subtitles" {
				sub.URL = srv.URL + "/en.m3u8"
				sub.Plan = &application.MediaPlan{WebVTT: true, Tracks: [][]string{{srv.URL + "/en.vtt"}}}
			}
			movie := application.VideoFormat{URL: srv.URL + "/film.m3u8", Extension: "mp4", Plan: &application.MediaPlan{Tracks: [][]string{{srv.URL + "/part.ts"}}}}
			dest := s.Snapshot().Directory
			if _, err := s.AddVideos(t.Context(), []application.VideoSelection{{Title: "Clip", Format: movie, Subtitle: &sub}}, dest, 0, application.NetworkSettings{}); err != nil {
				t.Fatal(err)
			}
			select {
			case <-delivered:
			case <-time.After(6 * time.Second):
				t.Fatal("subtitle could not download while movie was busy")
			}
			early := awaitTask(t, s, s.Snapshot().Tasks[1].ID, func(row application.TaskDTO) bool {
				return row.Status == "complete" || row.Status == "waiting" && row.Completed >= int64(len(captions))
			})
			if early.CanPrioritize {
				t.Error("ready subtitle offered an engine queue operation")
			}
			if early.Status == "complete" {
				t.Fatal("published the sidecar before the owner had a final filename")
			}
			original := filepath.Join(dest, "Clip.mp4")
			if err := os.WriteFile(original, []byte("other movie"), 0600); err != nil {
				t.Fatal(err)
			}
			wanted := "Clip.1"
			if kind == "occupied companion" {
				if err := os.WriteFile(filepath.Join(dest, "Clip.1.en.vtt"), []byte("other caption"), 0600); err != nil {
					t.Fatal(err)
				}
				wanted = "Clip.2"
			}
			resume()
			tasks := s.Snapshot().Tasks
			terminal := func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" }
			video := awaitTask(t, s, tasks[0].ID, terminal)
			if kind == "remove completed owner" {
				if err := s.Execute(t.Context(), tasks[0].ID, application.Remove); err != nil {
					t.Fatal(err)
				}
			}
			sidecar := awaitTask(t, s, tasks[1].ID, terminal)
			if video.Status != "complete" || sidecar.Status != "complete" {
				t.Fatal(video, sidecar)
			}
			got, err := os.ReadFile(sidecar.Path)
			if filepath.Base(video.Path) != wanted+".mp4" || filepath.Base(sidecar.Path) != wanted+".en.vtt" || err != nil || !strings.Contains(string(got), "Lecture") {
				t.Fatal("subtitle published against the wrong movie", video, sidecar, err)
			}
			if _, err := os.Stat(filepath.Join(dest, "Clip.en.vtt")); !os.IsNotExist(err) {
				t.Fatal("early subtitle is paired with the pre-existing movie", err)
			}
			if got, err := os.ReadFile(original); err != nil || string(got) != "other movie" {
				t.Fatal("overwrote the existing movie")
			}
		})
	}
}
