//go:build integration

package transfer_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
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
