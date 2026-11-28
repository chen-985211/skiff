//go:build integration

package transfer_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/domain"
	"skiff/internal/contexts/transfer/infrastructure/persistence"
)

func TestDirectCaptionRestartDownloadsOnlyTheNewVersion(t *testing.T) {
	t.Parallel()
	first := bytes.Repeat([]byte("A"), 4<<20)
	second := bytes.Repeat([]byte("B"), len(first))
	var replaced atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/movie.mp4" {
			w.Write([]byte("movie"))
			return
		}
		data, tag := first, `"original"`
		if replaced.Load() {
			data, tag = second, `"replacement"`
		}
		w.Header().Set("ETag", tag)
		http.ServeContent(slowWriter{w, r.Context()}, r, "data.vtt", time.Time{}, bytes.NewReader(data))
	}))
	defer server.Close()
	s := downloadService(t)
	sel := application.VideoSelection{Title: "Talk", Format: application.VideoFormat{URL: server.URL + "/movie.mp4", Extension: "mp4"}, Subtitle: &application.VideoSubtitle{URL: server.URL + "/sub.vtt", Extension: "vtt", Language: "en"}}
	if _, err := s.AddVideos(t.Context(), []application.VideoSelection{sel}, s.Snapshot().Directory, 1, application.NetworkSettings{}); err != nil {
		t.Fatal(err)
	}
	id := s.Snapshot().Tasks[1].ID
	awaitTask(t, s, id, func(v application.TaskDTO) bool { return v.Completed >= 512<<10 && v.Status == "active" })
	if err := s.Execute(t.Context(), id, application.Pause); err != nil {
		t.Fatal(err)
	}
	awaitTask(t, s, id, func(v application.TaskDTO) bool { return v.CanResume })
	replaced.Store(true)
	if err := s.Execute(t.Context(), id, application.Resume); err != nil {
		t.Fatal(err)
	}
	awaitTask(t, s, id, func(v application.TaskDTO) bool { return v.CanRestart })
	if err := s.Execute(t.Context(), id, application.Restart); err != nil {
		t.Fatal(err)
	}
	end := awaitTask(t, s, id, func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" })
	got, err := os.ReadFile(end.Path)
	if end.Status != "complete" || err != nil || !bytes.Equal(got, second) {
		t.Fatalf("restart %s retained %d old bytes, length %d: %v", end.Status, bytes.Count(got, []byte("A")), len(got), err)
	}
}

func TestDirectSubtitleRestartAfterPublicationFailure(t *testing.T) {
	t.Parallel()
	var gets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/clip.mp4" {
			fmt.Fprint(w, "movie")
			return
		}
		if r.Method == "GET" {
			fmt.Fprintf(w, "subtitle version %d", gets.Add(1))
			return
		}
		fmt.Fprint(w, "subtitle version 1")
	}))
	defer srv.Close()
	s, _, state := downloadServiceWithClient(t)
	const id = "0000000000000002"
	dir := s.Snapshot().Directory
	cache := filepath.Join(state, "media", id)
	if err := os.MkdirAll(filepath.Join(cache, "output"), 0700); err != nil {
		t.Fatal(err)
	}
	sel := application.VideoSelection{Title: "Clip", Format: application.VideoFormat{URL: srv.URL + "/clip.mp4", Extension: "mp4"}, Subtitle: &application.VideoSubtitle{URL: srv.URL + "/caption.vtt", Language: "en", Extension: "vtt"}}
	if _, err := s.AddVideos(t.Context(), []application.VideoSelection{sel}, dir, 0, application.NetworkSettings{}); err != nil {
		t.Fatal(err)
	}
	awaitTask(t, s, id, func(v application.TaskDTO) bool { return v.CanRestart })
	original := filepath.Join(dir, "Clip.en.vtt")
	if data, err := os.ReadFile(original); err != nil || string(data) != "subtitle version 1" {
		t.Fatal("first publication", string(data), err)
	}
	if err := os.Remove(filepath.Join(cache, "output")); err != nil {
		t.Fatal(err)
	}
	if err := s.Execute(t.Context(), id, application.Restart); err != nil {
		t.Fatal(err)
	}
	done := awaitTask(t, s, id, func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" })
	data, err := os.ReadFile(done.Path)
	if done.Status != "complete" || gets.Load() != 2 || err != nil || string(data) != "subtitle version 2" || done.Path == original {
		t.Fatalf("restart status %s, GETs %d, output %q %s, %v", done.Status, gets.Load(), data, done.Path, err)
	}
	if data, err := os.ReadFile(original); err != nil || string(data) != "subtitle version 1" {
		t.Fatal("changed earlier output", err)
	}
}

func TestUpgradeRecognizesPublishedSubtitleFromSameRestart(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"matching", "same size different attempt", "missing public file"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			_, client, state := downloadServiceWithClient(t)
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); http.Error(w, "gone", http.StatusGone) }))
			defer srv.Close()
			dir := t.TempDir()
			const id, attempt, public = "0000000000000002", "Clip.en.restart-0000000000000003.vtt", "Clip.1.en.vtt"
			cache := filepath.Join(state, "media", id)
			if err := os.MkdirAll(filepath.Join(cache, "subtitle-restarts"), 0700); err != nil {
				t.Fatal(err)
			}
			payload := []byte("subtitle B")
			digest := fmt.Sprintf("%x", sha256.Sum256(payload))
			raw := payload
			if mode == "same size different attempt" {
				raw = []byte("subtitle A")
			}
			write := func(path string, data []byte) {
				t.Helper()
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(filepath.Join(cache, "subtitle-restarts", fmt.Sprintf("%x", sha256.Sum256([]byte(attempt)))), raw)
			meta, _ := json.Marshal(map[string]any{"Name": public, "Size": len(payload), "SHA256": digest})
			write(filepath.Join(cache, "output"), meta)
			write(filepath.Join(cache, "ready"), nil)
			if mode != "missing public file" {
				write(filepath.Join(dir, public), payload)
			}
			repo := persistence.Repository{Path: filepath.Join(state, "upgrade-subtitle.json")}
			r := domain.Record{ID: id, URL: srv.URL + "/en.vtt", Directory: dir, OutputName: public, Name: public, Status: domain.Waiting, PageMedia: true, SubtitleFor: srv.URL + "/clip.mp4", SubtitleOwnerID: "0000000000000001", SubtitleSuffix: ".en.vtt", SubtitleAttempt: attempt}
			if err := repo.Save(t.Context(), application.State{Version: 1, Tasks: []domain.Record{r}}); err != nil {
				t.Fatal(err)
			}
			s := application.New(client, repo, dir, nil)
			if err := s.Open(t.Context()); err != nil {
				t.Fatal(err)
			}
			if s.Snapshot().Tasks[0].CanResume {
				if err := s.Execute(t.Context(), id, application.Resume); err != nil {
					t.Fatal(err)
				}
			}
			done := awaitTask(t, s, id, func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" })
			if mode == "same size different attempt" {
				if done.Status == "complete" || requests.Load() == 0 {
					t.Fatal("adopted a receipt for different bytes", done, requests.Load())
				}
				return
			}
			got, err := os.ReadFile(done.Path)
			if done.Status != "complete" || requests.Load() != 0 || err != nil || !bytes.Equal(got, payload) {
				t.Fatal(done, requests.Load(), err)
			}
		})
	}
}
