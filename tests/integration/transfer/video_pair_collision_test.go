//go:build integration

package transfer_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/domain"
	"skiff/internal/contexts/transfer/infrastructure/persistence"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLateVideoCollisionKeepsEarlySubtitlesWithTheirMovie(t *testing.T) {
	for _, kind := range []string{"direct subtitles", "segmented subtitles", "occupied companion", "remove completed owner", "later subtitle", "recovered subtitle", "later subtitle for direct movie"} {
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
				if strings.HasSuffix(r.URL.Path, ".ts") || r.URL.Path == "/clip.mp4" {
					if r.Method == "GET" {
						select {
						case <-gate:
						case <-r.Context().Done():
							return
						}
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
			if kind == "later subtitle for direct movie" {
				movie = application.VideoFormat{URL: srv.URL + "/clip.mp4", Extension: "mp4"}
			}
			dest := s.Snapshot().Directory
			if strings.HasPrefix(kind, "later subtitle") {
				if _, err := s.AddVideos(t.Context(), []application.VideoSelection{{Title: "Clip", Format: movie}}, dest, 0, application.NetworkSettings{}); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "recovered subtitle" {
				_, client, state := downloadServiceWithClient(t)
				repo := persistence.Repository{Path: filepath.Join(state, "restore.json")}
				owner := domain.Record{ID: "0000000000000010", URL: movie.URL, Name: "Clip.mp4", OutputName: "Clip.mp4", Directory: dest, PageMedia: true, Media: movie.Plan, Status: domain.Paused}
				failed := domain.Record{ID: "0000000000000011", URL: srv.URL + "/old.vtt", Name: "Clip.en.vtt", OutputName: "Clip.en.vtt", Directory: dest, PageMedia: true, SubtitleFor: movie.URL, SubtitleOwnerID: owner.ID, SubtitleSuffix: ".en.vtt", Status: domain.Failed, Failure: domain.SourceChanged}
				if err := repo.Save(t.Context(), application.State{Version: 1, Tasks: []domain.Record{owner, failed}}); err != nil {
					t.Fatal(err)
				}
				s = application.New(client, repo, dest, func() string { return "0000000000000012" })
				if err := s.Open(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := s.Execute(t.Context(), owner.ID, application.Resume); err != nil {
					t.Fatal(err)
				}
				if _, err := s.RecoverSubtitles(t.Context(), failed.ID, []application.VideoSubtitle{sub}, dest, 0, application.NetworkSettings{}); err != nil {
					t.Fatal(err)
				}
			} else if _, err := s.AddVideos(t.Context(), []application.VideoSelection{{Title: "Clip", Format: movie, Subtitle: &sub}}, dest, 0, application.NetworkSettings{}); err != nil {
				t.Fatal(err)
			}
			select {
			case <-delivered:
			case <-time.After(6 * time.Second):
				t.Fatal("subtitle could not download while movie was busy")
			}
			submitted := s.Snapshot().Tasks
			early := awaitTask(t, s, submitted[len(submitted)-1].ID, func(row application.TaskDTO) bool {
				return row.Status == "complete" || row.Status == "waiting" && row.Completed >= int64(len(captions))
			})
			if early.CanPrioritize {
				t.Error("ready subtitle offered an engine queue operation")
			}
			if kind == "direct subtitles" {
				if err := s.Execute(t.Context(), early.ID, application.Pause); err != nil {
					t.Fatal(err)
				}
				if err := s.Execute(t.Context(), early.ID, application.Resume); err != nil {
					t.Fatal(err)
				}
				current := s.Snapshot().Tasks[len(submitted)-1]
				if current.CanPrioritize {
					t.Error("resume offered queue priority before the next poll")
				}
				if err := s.Execute(t.Context(), early.ID, application.Prioritize); err != application.ErrCommandUnavailable {
					t.Fatalf("non-queue operation reached the engine: %v", err)
				}
			}
			if early.Status == "complete" {
				t.Fatal("published the sidecar before the owner had a final filename")
			}
			original := filepath.Join(dest, "Clip.mp4")
			foreign := original
			if strings.HasPrefix(kind, "later subtitle") {
				foreign = filepath.Join(dest, "Clip.en.vtt")
			}
			if err := os.WriteFile(foreign, []byte("keep existing"), 0600); err != nil {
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
			sidecar := awaitTask(t, s, tasks[len(tasks)-1].ID, terminal)
			if video.Status != "complete" || sidecar.Status != "complete" {
				t.Fatal(video, sidecar)
			}
			got, err := os.ReadFile(sidecar.Path)
			if filepath.Base(video.Path) != wanted+".mp4" || filepath.Base(sidecar.Path) != wanted+".en.vtt" || err != nil || !strings.Contains(string(got), "Lecture") {
				t.Fatal("subtitle published against the wrong movie", video, sidecar, err)
			}
			if _, err := os.Stat(filepath.Join(dest, "Clip.en.vtt")); !strings.HasPrefix(kind, "later subtitle") && !os.IsNotExist(err) {
				t.Fatal("early subtitle is paired with the pre-existing movie", err)
			}
			if got, err := os.ReadFile(foreign); err != nil || string(got) != "keep existing" {
				t.Fatal("overwrote the existing movie")
			}
		})
	}
}

func TestDirectVideoNetworkRecoveryKeepsSubtitleName(t *testing.T) {
	t.Parallel()
	var online atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/movie.mp4" {
			w.Header().Set("ETag", "\"movie\"")
			if r.Method == "GET" && !online.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			fmt.Fprint(w, "movie")
		} else {
			fmt.Fprint(w, "subtitle")
		}
	}))
	defer server.Close()
	s := downloadService(t)
	dir := s.Snapshot().Directory
	sel := application.VideoSelection{Title: "Clip", Format: application.VideoFormat{URL: server.URL + "/movie.mp4", Extension: "mp4"}, Subtitle: &application.VideoSubtitle{URL: server.URL + "/en.vtt", Extension: "vtt", Language: "en"}}
	if _, err := s.AddVideos(t.Context(), []application.VideoSelection{sel}, dir, 0, application.NetworkSettings{}); err != nil {
		t.Fatal(err)
	}
	rows := s.Snapshot().Tasks
	awaitTask(t, s, rows[0].ID, func(v application.TaskDTO) bool { return v.Status == "waiting_network" })
	foreign := filepath.Join(dir, "Clip.en.vtt")
	if err := os.WriteFile(foreign, []byte("existing subtitle"), 0600); err != nil {
		t.Fatal(err)
	}
	online.Store(true)
	done := func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" }
	movie, sub := awaitTask(t, s, rows[0].ID, done), awaitTask(t, s, rows[1].ID, done)
	if filepath.Base(movie.Path) != "Clip.1.mp4" || filepath.Base(sub.Path) != "Clip.1.en.vtt" {
		t.Fatal(movie, sub)
	}
	if b, err := os.ReadFile(foreign); err != nil || string(b) != "existing subtitle" {
		t.Fatal(string(b), err)
	}
}
