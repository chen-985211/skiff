//go:build integration

package transfer_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/domain"
	"skiff/internal/contexts/transfer/infrastructure/persistence"
	"testing"
)

func TestRemoveRecoversOnlyOwnedMuxScratch(t *testing.T) {
	t.Parallel()
	_, client, state := downloadServiceWithClient(t)
	const id = "00000000000000af"
	dir := t.TempDir()
	cache := filepath.Join(state, "media", id)
	for _, mode := range []string{"owned", "unrelated marker", "unrelated contents", "directory swapped"} {
		t.Run(mode, func(t *testing.T) {
			token := "an-owned-random-token"
			work := filepath.Join(dir, ".skiff-work-"+token)
			if err := os.MkdirAll(cache, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(work, 0700); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(work) })
			data, _ := json.Marshal(map[string]string{"Directory": dir, "Token": token})
			if err := os.WriteFile(filepath.Join(cache, "scratch.json"), data, 0600); err != nil {
				t.Fatal(err)
			}
			marker := token
			if mode == "unrelated marker" {
				marker = "other owner"
			}
			if err := os.WriteFile(filepath.Join(work, "owner"), []byte(marker), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(work, "payload"), []byte("unfinished mux"), 0600); err != nil {
				t.Fatal(err)
			}
			if mode == "unrelated contents" {
				if err := os.WriteFile(filepath.Join(work, "note"), []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "directory swapped" {
				if err := os.Rename(dir, dir+"-original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := client.DiscardMedia(id); err == nil {
					t.Error("acknowledged cleanup on another directory")
				}
				if err := os.Remove(dir); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(dir+"-original", dir); err != nil {
					t.Fatal(err)
				}
			}
			if err := client.DiscardMedia(id); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "owned", "directory swapped":
				if _, err := os.Stat(work); !os.IsNotExist(err) {
					t.Fatal("left the old destination spool", err)
				}
			case "unrelated marker":
				if _, err := os.Stat(filepath.Join(work, "payload")); err != nil {
					t.Fatal("removed another owner's file", err)
				}
			case "unrelated contents":
				if got, err := os.ReadFile(filepath.Join(work, "note")); err != nil || string(got) != "keep" {
					t.Fatal("removed user's note", err)
				}
				if _, err := os.Stat(filepath.Join(work, "payload")); !os.IsNotExist(err) {
					t.Fatal("left the old mux", err)
				}
			}
		})
	}
}

func TestDirectVideoRetryAfterInterruptedScratchCreation(t *testing.T) {
	_, client, state := downloadServiceWithClient(t)
	dir := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "contents") }))
	defer srv.Close()
	const id = "000000000000007a"
	record := domain.Record{ID: id, URL: srv.URL + "/movie.mp4", Directory: dir, PageMedia: true, PrivateVideo: true, Name: "Clip.mp4", OutputName: "Clip.mp4", Status: domain.Failed, Failure: string(application.ErrInsufficientDiskSpace)}
	spec := application.TransferSpec{ID: id, URL: record.URL, Directory: dir, OutputName: record.OutputName, DirectAttempt: record.OutputName, DirectVideo: true, PageMedia: true, Paused: true}
	if err := client.Enqueue(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	if err := client.Execute(t.Context(), id, application.Remove); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(state, "media", id)
	paths, err := filepath.Glob(filepath.Join(dir, ".skiff-work-*", "owner"))
	if err != nil || len(paths) != 1 {
		t.Fatal(paths, err)
	}
	init, err := filepath.Glob(filepath.Join(cache, "video-inputs", "*", "initialized"))
	if err != nil || len(init) != 1 {
		t.Fatal(init, err)
	}
	for _, f := range []string{paths[0], init[0], filepath.Join(filepath.Dir(paths[0]), "payload")} {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	// Without its owner marker this directory might now contain a user's files.
	foreign := filepath.Join(filepath.Dir(paths[0]), "note")
	if err := os.WriteFile(foreign, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	repo := persistence.Repository{Path: filepath.Join(state, "interrupted-video.json")}
	if err := repo.Save(t.Context(), application.State{Version: 1, Tasks: []domain.Record{record}}); err != nil {
		t.Fatal(err)
	}
	s := application.New(client, repo, dir, nil)
	if err := s.Open(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.Execute(t.Context(), id, application.Retry); err != nil {
		t.Fatal("retry after freeing space:", err)
	}
	movie := awaitTask(t, s, id, func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" })
	if movie.Status != "complete" {
		t.Fatal(movie)
	}
	if b, err := os.ReadFile(foreign); err != nil || string(b) != "keep" {
		t.Fatal(string(b), err)
	}
}
