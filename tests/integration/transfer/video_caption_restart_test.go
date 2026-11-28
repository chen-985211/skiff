//go:build integration

package transfer_test

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"skiff/internal/contexts/transfer/application"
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
