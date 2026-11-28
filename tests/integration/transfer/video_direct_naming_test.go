//go:build integration

package transfer_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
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
	"skiff/internal/contexts/transfer/domain"
	"skiff/internal/contexts/transfer/infrastructure/aria2"
	"skiff/internal/contexts/transfer/infrastructure/persistence"
)

func TestDirectVideoCollisionRecoversUnconfirmedPublication(t *testing.T) {
	for _, replaced := range []bool{false, true} {
		t.Run(map[bool]string{false: "published", true: "replaced"}[replaced], func(t *testing.T) {
			t.Parallel()
			_, client, state := downloadServiceWithClient(t)
			dir := t.TempDir()
			repo := persistence.Repository{Path: filepath.Join(state, "direct-queue.json")}
			var allow atomic.Bool
			var serial int
			nextID := func() string { serial++; return fmt.Sprintf("%016x", serial) }
			svc := application.New(client, rejectCompletedQueue{Repository: repo, allow: &allow}, dir, nextID)
			if err := svc.Open(t.Context()); err != nil {
				t.Fatal(err)
			}
			gate := make(chan struct{})
			release := sync.OnceFunc(func() { close(gate) })
			var gets atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/clip.mp4" {
					w.Header().Set("ETag", "\"movie\"")
					if r.Method == "GET" {
						select {
						case <-gate:
						case <-r.Context().Done():
							return
						}
						gets.Add(1)
					}
					http.ServeContent(w, r, "video.mp4", time.Time{}, bytes.NewReader([]byte("movie data")))
				} else {
					fmt.Fprint(w, "caption")
				}
			}))
			defer srv.Close()
			defer release()
			sel := application.VideoSelection{Title: "Clip", Format: application.VideoFormat{URL: srv.URL + "/clip.mp4", Extension: "mp4"}, Subtitle: &application.VideoSubtitle{URL: srv.URL + "/en.vtt", Language: "en", Extension: "vtt"}}
			if _, err := svc.AddVideos(t.Context(), []application.VideoSelection{sel}, dir, 0, application.NetworkSettings{}); err != nil {
				t.Fatal(err)
			}
			foreign := filepath.Join(dir, "Clip.en.vtt")
			if err := os.WriteFile(foreign, []byte("previous caption"), 0600); err != nil {
				t.Fatal(err)
			}
			release()
			for until := time.Now().Add(8 * time.Second); ; {
				err := svc.Refresh(t.Context())
				if errors.Is(err, os.ErrPermission) {
					break
				}
				if err != nil || time.Now().After(until) {
					t.Fatal("completion was not rejected", err)
				}
				time.Sleep(25 * time.Millisecond)
			}
			target := filepath.Join(dir, "Clip.1.mp4")
			if data, err := os.ReadFile(target); err != nil || string(data) != "movie data" {
				t.Fatal(string(data), err)
			}
			if replaced {
				if err := os.WriteFile(target, []byte("user bytes"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			reopened := application.New(client, repo, dir, nextID)
			if err := reopened.Open(t.Context()); err != nil {
				t.Fatal(err)
			}
			for _, r := range reopened.Snapshot().Tasks {
				if r.CanResume {
					if err := reopened.Execute(t.Context(), r.ID, application.Resume); err != nil {
						t.Fatal(err)
					}
				}
			}
			rows := reopened.Snapshot().Tasks
			done := func(r application.TaskDTO) bool { return r.Status == "complete" || r.Status == "error" }
			movie := awaitTask(t, reopened, rows[0].ID, done)
			sub := awaitTask(t, reopened, rows[1].ID, done)
			wanted, requests := "Clip.1", int32(1)
			if replaced {
				wanted, requests = "Clip.2", 2
			}
			if movie.Status != "complete" || sub.Status != "complete" || filepath.Base(movie.Path) != wanted+".mp4" || filepath.Base(sub.Path) != wanted+".en.vtt" || gets.Load() != requests {
				t.Fatal(movie, sub, gets.Load())
			}
			if _, err := os.Lstat(filepath.Join(dir, "Clip.mp4")); !os.IsNotExist(err) {
				t.Fatal("obsolete public filename still pairs with a foreign subtitle", err)
			}
			if got, err := os.ReadFile(movie.Path); err != nil || string(got) != "movie data" {
				t.Fatal(string(got), err)
			}
			if got, err := os.ReadFile(foreign); err != nil || string(got) != "previous caption" {
				t.Fatal("changed preexisting subtitle", err)
			}
			if replaced {
				if got, err := os.ReadFile(target); err != nil || string(got) != "user bytes" {
					t.Fatal("changed user's replacement", err)
				}
			}
		})
	}
}

func TestDirectVideoRestartsBetweenDownloadAndFirstPoll(t *testing.T) {
	for _, chunked := range []bool{false, true} {
		t.Run(fmt.Sprintf("chunked=%t", chunked), func(t *testing.T) {
			t.Parallel()
			reopenUnpolledVideo(t, chunked)
		})
	}
}

func reopenUnpolledVideo(t *testing.T, chunked bool) {
	t.Helper()
	body := bytes.Repeat([]byte("local video frame"), 160000)
	var gets atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && gets.Add(1) > 1 {
			http.NotFound(w, r)
			return
		}
		if chunked {
			w.(http.Flusher).Flush()
			if r.Method == http.MethodGet {
				_, _ = w.Write(body)
			}
		} else {
			http.ServeContent(w, r, "clip.mp4", time.Time{}, bytes.NewReader(body))
		}
	}))
	defer server.Close()
	state, dir := t.TempDir(), t.TempDir()
	binary, err := aria2.FindBinary()
	if err != nil {
		t.Fatal(err)
	}
	const id = "0123456789abcdef"
	open := func() (*application.Service, func()) {
		t.Helper()
		proc, err := aria2.Start(t.Context(), state, binary)
		if err != nil {
			t.Fatal(err)
		}
		closeProcess := sync.OnceFunc(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := proc.Close(ctx); err != nil {
				t.Error(err)
			}
		})
		t.Cleanup(closeProcess)
		s := application.New(proc.Client, persistence.Repository{Path: filepath.Join(state, "tasks.json")}, dir, func() string { return id })
		if err := s.Open(t.Context()); err != nil {
			t.Fatal(err)
		}
		return s, closeProcess
	}
	s, stop := open()
	sel := application.VideoSelection{Title: "Clip", Format: application.VideoFormat{URL: server.URL + "/clip.mp4", Extension: "mp4"}}
	if _, err := s.AddVideos(t.Context(), []application.VideoSelection{sel}, dir, 0, application.NetworkSettings{}); err != nil {
		t.Fatal(err)
	}
	rpc := testAria2RPC(t, state)
	for deadline := time.Now().Add(8 * time.Second); ; {
		var raw struct{ Status string }
		rpc("tellStatus", &raw, id, []string{"status"})
		if raw.Status == "complete" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("download did not finish", raw.Status)
		}
		time.Sleep(25 * time.Millisecond)
	}
	stop()
	if !chunked {
		// Recover using only the on-disk checkpoint, as after an unclean exit.
		if err := os.Remove(filepath.Join(state, "media", id, "ready")); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	s, _ = open()
	if err := s.Execute(t.Context(), id, application.Resume); err != nil {
		t.Fatal(err)
	}
	end := awaitTask(t, s, id, func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" })
	if got, err := os.ReadFile(end.Path); err != nil || end.Status != "complete" || !bytes.Equal(got, body) || gets.Load() != 1 {
		t.Fatalf("complete private input lost after restart: %s, %s, GETs=%d, read=%v", end.Status, end.Failure, gets.Load(), err)
	}
}

func TestDirectVideoNeverAdoptsFileReplacedBeforeFirstPoll(t *testing.T) {
	for _, replacement := range []string{"other", "a longer user file"} {
		t.Run(replacement, func(t *testing.T) {
			t.Parallel()
			s, _, state := downloadServiceWithClient(t)
			dir := s.Snapshot().Directory
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, ".mp4") {
					fmt.Fprint(w, "video")
				} else {
					fmt.Fprint(w, "subtitle")
				}
			}))
			defer server.Close()
			sel := application.VideoSelection{Title: "Clip", Format: application.VideoFormat{URL: server.URL + "/clip.mp4", Extension: "mp4"}, Subtitle: &application.VideoSubtitle{URL: server.URL + "/sub.vtt", Language: "en", Extension: "vtt"}}
			if _, err := s.AddVideos(t.Context(), []application.VideoSelection{sel}, dir, 0, application.NetworkSettings{}); err != nil {
				t.Fatal(err)
			}
			rows := s.Snapshot().Tasks
			rpc := testAria2RPC(t, state)
			for deadline := time.Now().Add(8 * time.Second); ; {
				var raw struct{ Status string }
				rpc("tellStatus", &raw, rows[0].ID, []string{"status"})
				if raw.Status == "complete" {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("raw download did not finish", raw.Status)
				}
				time.Sleep(25 * time.Millisecond)
			}
			original := filepath.Join(dir, "Clip.mp4")
			other := filepath.Join(dir, "user-file")
			if err := os.WriteFile(other, []byte(replacement), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(other, original); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "Clip.en.vtt"), []byte("user subtitle"), 0600); err != nil {
				t.Fatal(err)
			}
			terminal := func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" }
			movie := awaitTask(t, s, rows[0].ID, terminal)
			sub := awaitTask(t, s, rows[1].ID, terminal)
			if got, err := os.ReadFile(original); err != nil || string(got) != replacement {
				t.Error("replacement was moved or changed", err, string(got))
			}
			if got, err := os.ReadFile(movie.Path); movie.Status != "complete" || filepath.Base(movie.Path) != "Clip.1.mp4" || err != nil || string(got) != "video" {
				t.Fatal(movie, string(got), err)
			}
			if filepath.Base(sub.Path) != "Clip.1.en.vtt" {
				t.Fatal(sub)
			}
		})
	}
}

func TestDirectVideoImportsLegacyPartialWithoutChangingUsersFile(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		trustedDigest, replaced bool
	}{
		{"verified resume", true, false},
		{"digest only", true, false},
		{"unverified replacement", false, true},
		{"verified replacement", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, client, state := downloadServiceWithClient(t)
			dir := t.TempDir()
			data := bytes.Repeat([]byte("video frame"), 400000)
			etag := "\"video\""
			if tc.name == "digest only" {
				etag = ""
			}
			var resumed, after atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if etag != "" {
					w.Header().Set("ETag", etag)
				}
				if after.Load() && r.Method == "GET" && strings.HasPrefix(r.Header.Get("Range"), "bytes=") && !strings.HasPrefix(r.Header.Get("Range"), "bytes=0-") {
					resumed.Store(true)
				}
				http.ServeContent(slowWriter{w, r.Context()}, r, "Clip.mp4", time.Time{}, bytes.NewReader(data))
			}))
			defer srv.Close()
			const id = "00000000000000fa"
			spec := application.TransferSpec{ID: id, URL: srv.URL + "/movie.mp4", Directory: dir, OutputName: "Clip.mp4", ConnectionLimit: 1}
			if err := client.Enqueue(t.Context(), spec); err != nil {
				t.Fatal(err)
			}
			rpc := testAria2RPC(t, state)
			for deadline := time.Now().Add(10 * time.Second); ; {
				var raw struct {
					Completed string `json:"completedLength"`
				}
				rpc("tellStatus", &raw, id, []string{"completedLength"})
				var n int64
				fmt.Sscan(raw.Completed, &n)
				if n >= 512<<10 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("legacy transfer did not start")
				}
				time.Sleep(20 * time.Millisecond)
			}
			if err := client.Execute(t.Context(), id, application.Pause); err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(6 * time.Second); ; {
				var status struct{ Status string }
				rpc("tellStatus", &status, id, []string{"status"})
				if status.Status == "paused" {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("old transfer did not pause")
				}
				time.Sleep(20 * time.Millisecond)
			}
			original := filepath.Join(dir, "Clip.mp4")
			if err := client.Execute(t.Context(), id, application.Remove); err != nil {
				t.Fatal(err)
			}
			partial, err := os.ReadFile(original)
			if err != nil {
				t.Fatal(err)
			}
			control, err := os.ReadFile(original + ".aria2")
			if err != nil {
				t.Fatal(err)
			}
			if tc.replaced {
				partial = bytes.Repeat([]byte{'x'}, len(partial))
				if err := os.WriteFile(original, partial, 0600); err != nil {
					t.Fatal(err)
				}
			}
			repo := persistence.Repository{Path: filepath.Join(state, "previous-video.json")}
			record := domain.Record{ID: id, URL: spec.URL, Directory: dir, Name: "Clip.mp4", OutputName: "Clip.mp4", Path: original, PageMedia: true, Status: domain.Paused, Completed: 512 << 10, Total: int64(len(data)), SourceConfirmed: true, Version: domain.SourceVersion{ETag: etag, Resource: spec.URL}, ConnectionLimit: 1}
			if tc.trustedDigest {
				record.Digest = fmt.Sprintf("%x", sha256.Sum256(data))
			}
			if err := repo.Save(t.Context(), application.State{Version: 1, Tasks: []domain.Record{record}}); err != nil {
				t.Fatal(err)
			}
			s := application.New(client, repo, dir, nil)
			after.Store(true)
			if err := s.Open(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := s.Execute(t.Context(), id, application.Resume); err != nil {
				t.Fatal(err)
			}
			end := awaitTask(t, s, id, func(r application.TaskDTO) bool { return r.Status == "complete" || r.Status == "error" })
			if end.Status == "error" && tc.replaced && tc.trustedDigest && end.Failure == string(application.ErrDownloadChecksum) {
				if err := s.Execute(t.Context(), id, application.Retry); err != nil {
					t.Fatal(err)
				}
				end = awaitTask(t, s, id, func(r application.TaskDTO) bool { return r.Status == "complete" || r.Status == "error" })
			}
			got, err := os.ReadFile(end.Path)
			if end.Status != "complete" || err != nil || !bytes.Equal(got, data) || resumed.Load() != tc.trustedDigest || end.Path == original {
				t.Fatal(end, resumed.Load(), err)
			}
			if now, err := os.ReadFile(original); err != nil || !bytes.Equal(now, partial) {
				t.Fatal("legacy partial changed", err)
			}
			if now, err := os.ReadFile(original + ".aria2"); err != nil || !bytes.Equal(now, control) {
				t.Fatal("legacy control file changed", err)
			}
		})
	}
}
