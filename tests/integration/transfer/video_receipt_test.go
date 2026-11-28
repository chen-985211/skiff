//go:build integration

package transfer_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/domain"
	"skiff/internal/contexts/transfer/infrastructure/persistence"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type rejectCompletedQueue struct {
	persistence.Repository
	allow       *atomic.Bool
	afterRename bool
}

func (r rejectCompletedQueue) Save(ctx context.Context, s application.State) error {
	if !r.allow.Load() && len(s.Tasks) > 0 && s.Tasks[0].Status == domain.Complete {
		if r.afterRename {
			dir := filepath.Dir(r.Path)
			if err := os.Chmod(dir, 0300); err != nil {
				return err
			}
			defer os.Chmod(dir, 0700)
			return r.Repository.Save(ctx, s)
		}
		return os.ErrPermission
	}
	return r.Repository.Save(ctx, s)
}

func TestReopenVerifiesMediaReceiptBeforeDiscardingPieces(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"original", "missing", "replacement", "legacy", "unmounted", "live-replacement", "live-missing", "ambiguous-save"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			if mode == "ambiguous-save" && (runtime.GOOS == "windows" || os.Geteuid() == 0) {
				t.Skip("POSIX permission fixture")
			}
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				fmt.Fprint(w, "WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nHello\n")
			}))
			defer srv.Close()
			_, client, state := downloadServiceWithClient(t)
			dir := filepath.Join(t.TempDir(), "output")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			const id = "00000000000000ab"
			record := domain.Record{ID: id, URL: srv.URL + "/captions.m3u8", Directory: dir, Name: "Talk.en.vtt", OutputName: "Talk.en.vtt", Status: domain.Waiting, PageMedia: true, Media: &domain.MediaPlan{WebVTT: true, Tracks: [][]string{{srv.URL + "/track.vtt"}}}}
			repo := persistence.Repository{Path: filepath.Join(state, "receipt-state", "receipt-queue.json")}
			if err := repo.Save(t.Context(), application.State{Version: 1, Tasks: []domain.Record{record}}); err != nil {
				t.Fatal(err)
			}
			var allowSave atomic.Bool
			first := application.New(client, rejectCompletedQueue{repo, &allowSave, mode == "ambiguous-save"}, dir, nil)
			if err := first.Open(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := first.Execute(t.Context(), id, application.Resume); err != nil {
				t.Fatal(err)
			}
			for until := time.Now().Add(8 * time.Second); ; {
				err := first.Refresh(t.Context())
				if errors.Is(err, os.ErrPermission) {
					break
				}
				if err != nil || time.Now().After(until) {
					t.Fatalf("queue save was not interrupted: %v", err)
				}
				time.Sleep(25 * time.Millisecond)
			}
			if mode == "ambiguous-save" {
				state, err := repo.Load(t.Context())
				if err != nil || len(state.Tasks) != 1 || state.Tasks[0].Status != domain.Complete {
					t.Fatalf("expected renamed but unconfirmed queue: %+v, %v", state, err)
				}
			}
			cache := filepath.Join(state, "media", id)
			if _, err := os.Stat(filepath.Join(cache, "pieces", "0-0")); err != nil {
				t.Errorf("released the only cached copy before durable completion: %v", err)
			}
			path := filepath.Join(dir, record.OutputName)
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			expected := path
			switch mode {
			case "unmounted":
				if err := os.Rename(dir, dir+"-away"); err != nil {
					t.Fatal(err)
				}
			case "missing", "live-missing", "ambiguous-save":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "legacy":
				if err := os.WriteFile(filepath.Join(cache, "output"), []byte(record.OutputName), 0600); err != nil {
					t.Fatal(err)
				}
			case "replacement", "live-replacement":
				if err := os.WriteFile(path, []byte(strings.Replace(string(original), "Hello", "Other", 1)), 0600); err != nil {
					t.Fatal(err)
				}
				expected = filepath.Join(dir, "Talk.en.1.vtt")
			}
			reopened := application.New(client, repo, dir, nil)
			if strings.HasPrefix(mode, "live-") {
				reopened = first
				allowSave.Store(true)
				if err := reopened.Flush(t.Context()); err != nil {
					t.Fatal(err)
				}
				saved, err := repo.Load(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if saved.Tasks[0].Status == domain.Complete {
					t.Error("flush committed the stale completion after the first save failed")
				}
			} else if err := reopened.Open(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := reopened.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			row := reopened.Snapshot().Tasks[0]
			if mode == "unmounted" {
				if row.Status == "complete" {
					t.Fatal("reported completion on a missing volume", row)
				}
				if _, err := os.Stat(dir); !os.IsNotExist(err) {
					t.Fatal("recreated an unmounted destination", err)
				}
				if err := os.Rename(dir+"-away", dir); err != nil {
					t.Fatal(err)
				}
			}
			switch row.Status {
			case "paused":
				err = reopened.Execute(t.Context(), id, application.Resume)
			case "error":
				err = reopened.Execute(t.Context(), id, application.Retry)
			}
			if err != nil {
				t.Fatal(err)
			}
			end := awaitTask(t, reopened, id, func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" })
			b, err := os.ReadFile(end.Path)
			if end.Status != "complete" || end.Path != expected || err != nil || string(b) != string(original) || requests.Load() != 1 {
				t.Fatalf("recovered %s %s, %q, requests %d: %v", end.Status, end.Path, b, requests.Load(), err)
			}
			if strings.HasSuffix(mode, "replacement") {
				b, _ := os.ReadFile(path)
				if !strings.Contains(string(b), "Other") {
					t.Fatal("replaced public file was changed")
				}
			}
			if _, err := os.Stat(filepath.Join(cache, "pieces")); !os.IsNotExist(err) {
				t.Fatal("confirmed task kept the pieces", err)
			}
		})
	}
}

// An undurable receipt for a large file must not consume the deadline shared
// by startup and unrelated queue entries. The sparse file uses no media blocks.
func TestLargeReceiptDoesNotBlockQueueStartup(t *testing.T) {
	t.Parallel()
	_, client, state := downloadServiceWithClient(t)
	directory := t.TempDir()
	const id = "00000000000000ac"
	path := filepath.Join(directory, "large.mp4")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	const size int64 = 8 << 30
	if err := f.Truncate(size); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(state, "media", id)
	if err := os.MkdirAll(cache, 0700); err != nil {
		t.Fatal(err)
	}
	receipt, err := json.Marshal(map[string]any{"Name": "large.mp4", "Size": size, "SHA256": strings.Repeat("0", 64)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "output"), receipt, 0600); err != nil {
		t.Fatal(err)
	}
	record := domain.Record{ID: id, URL: "http://127.0.0.1/large.m3u8", Directory: directory, OutputName: "large.mp4", Status: domain.Active, Media: &domain.MediaPlan{Tracks: [][]string{{"http://127.0.0.1/segment"}}}}
	history := domain.Record{ID: "00000000000000ad", Name: "other.pdf", Directory: directory, Status: domain.Complete}
	repo := persistence.Repository{Path: filepath.Join(state, "tasks-large.json")}
	if err := repo.Save(t.Context(), application.State{Version: 1, Tasks: []domain.Record{record, history}}); err != nil {
		t.Fatal(err)
	}
	s := application.New(client, repo, directory, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
	defer cancel()
	if err := s.Open(ctx); err != nil {
		t.Fatal("receipt hash held up startup:", err)
	}
	if tasks := s.Snapshot().Tasks; len(tasks) != 2 || tasks[1].Status != "complete" {
		t.Fatal(tasks)
	}
	if err := s.Execute(t.Context(), id, application.Remove); err != nil {
		t.Fatal(err)
	}
}
