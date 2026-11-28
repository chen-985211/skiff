//go:build integration

package transfer_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/domain"
	"skiff/internal/contexts/transfer/infrastructure/persistence"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type rejectCompletedQueue struct{ persistence.Repository }

func (r rejectCompletedQueue) Save(ctx context.Context, s application.State) error {
	if len(s.Tasks) > 0 && s.Tasks[0].Status == domain.Complete {
		return os.ErrPermission
	}
	return r.Repository.Save(ctx, s)
}

func TestReopenVerifiesMediaReceiptBeforeDiscardingPieces(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"original", "missing", "replacement", "legacy", "unmounted"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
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
			repo := persistence.Repository{Path: filepath.Join(state, "receipt-queue.json")}
			if err := repo.Save(t.Context(), application.State{Version: 1, Tasks: []domain.Record{record}}); err != nil {
				t.Fatal(err)
			}
			first := application.New(client, rejectCompletedQueue{repo}, dir, nil)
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
			case "missing":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "legacy":
				if err := os.WriteFile(filepath.Join(cache, "output"), []byte(record.OutputName), 0600); err != nil {
					t.Fatal(err)
				}
			case "replacement":
				if err := os.WriteFile(path, []byte(strings.Replace(string(original), "Hello", "Other", 1)), 0600); err != nil {
					t.Fatal(err)
				}
				expected = filepath.Join(dir, "Talk.en.1.vtt")
			}
			reopened := application.New(client, repo, dir, nil)
			if err := reopened.Open(t.Context()); err != nil {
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
			if mode == "replacement" {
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
