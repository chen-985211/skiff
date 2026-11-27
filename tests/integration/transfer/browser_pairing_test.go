//go:build integration

package transfer_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/infrastructure/browserbridge"
)

func TestBrowserPairingIsOptInAndRevocable(t *testing.T) {
	dir := t.TempDir()
	var calls atomic.Int32
	b := browserbridge.New(dir, func(ctx context.Context, link application.BrowserLink) application.BrowserReceipt {
		calls.Add(1)
		return application.BrowserReceipt{ID: link.ID, Status: "added"}
	})
	defer b.Close()
	if err := b.Restore(); err != nil {
		t.Fatal(err)
	}
	files, _ := os.ReadDir(dir)
	if len(files) != 0 {
		t.Fatal("enabled before pairing")
	}
	code, err := b.Enable()
	if err != nil {
		t.Fatal(err)
	}
	port, key, ok := strings.Cut(code, ".")
	if !ok {
		t.Fatal("invalid pairing format")
	}
	send := func() error {
		req, _ := http.NewRequest("POST", "http://127.0.0.1:"+port+"/v1/link", strings.NewReader(`{"id":"fixture"}`))
		req.Header.Set("Origin", "chrome-extension://"+strings.Repeat("a", 32))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		return nil
	}
	if err := send(); err != nil {
		t.Fatal(err)
	}
	b.Close()
	if err := b.Restore(); err != nil {
		t.Fatal(err)
	}
	if err := send(); err != nil {
		t.Fatal(err)
	}
	if err := b.Disable(); err != nil {
		t.Fatal(err)
	}
	if err := b.Restore(); err != nil {
		t.Fatal(err)
	}
	if err := send(); err == nil || calls.Load() != 2 {
		t.Fatal("revoked connection still active")
	}
}
