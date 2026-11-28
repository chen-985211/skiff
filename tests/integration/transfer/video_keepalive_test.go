//go:build integration

package transfer_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/domain"
	"testing"
	"time"
)

func TestSlowCheckpointValidationKeepsPrivateTransferAlive(t *testing.T) {
	checking := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(checking)
		<-r.Context().Done()
	}))
	defer srv.Close()
	_, client, state := downloadServiceWithClient(t)
	const id = "0000000000000001"
	cache := filepath.Join(state, "media", id, "pieces")
	if err := os.MkdirAll(cache, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "0-0"), []byte("cached"), 0600); err != nil {
		t.Fatal(err)
	}
	spec := application.TransferSpec{ID: id, Directory: t.TempDir(), Paused: true, Media: &application.MediaPlan{
		Tracks: [][]string{{srv.URL + "/one", srv.URL + "/two"}}, Manifests: []domain.MediaManifest{{SourceVersion: domain.SourceVersion{Resource: srv.URL + "/manifest"}}},
	}}
	if err := client.Enqueue(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	var task struct {
		Files []struct{ URIs []struct{ URI string } }
	}
	testAria2RPC(t, state)("tellStatus", &task, id, []string{"files"})
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, task.Files[0].URIs[0].URI, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal("loopback transfer timed out during validation", err)
	}
	defer resp.Body.Close()
	select {
	case <-checking:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, 2)); err != nil {
		t.Fatal("idle private stream during prolonged validation", err)
	}
}
