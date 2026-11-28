//go:build integration && browser

package transfer_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/infrastructure/browserbridge"
)

func TestBrowserExtensionAcceptance(t *testing.T) {
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			fmt.Fprintf(w, `<!doctype html><dl id="batch"><dt><a style="display:contents" href="/new.zip"><span>Download</span></a></dt><dd>http://%[1]s/existing.zip</dd><dt>http://%[1]s/retry.zip</dt><dd hidden> http://%[1]s/hidden.zip <a href="/hidden-link.zip">Hidden</a></dd></dl><a href="/browser.zip" download>Browser download</a>`, r.Host)
			return
		}
		if r.URL.Path == "/existing.zip" && r.Method == "GET" {
			<-r.Context().Done()
			return
		}
		if r.Method == "GET" && (r.URL.Path == "/new.zip" || r.URL.Path == "/retry.zip") && r.Header.Get("X-Skiff-Test") != "batch" {
			http.Error(w, "missing request headers", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filepath.Base(r.URL.Path)))
		fmt.Fprint(w, "fixture "+r.URL.Path)
	}))
	defer source.Close()
	svc := downloadService(t)
	dir := svc.Snapshot().Directory
	// Keep the existing task paused so it is demonstrably still in the queue.
	if _, err := svc.Add(t.Context(), source.URL+"/existing.zip", dir); err != nil {
		t.Fatal(err)
	}
	if err := svc.Execute(t.Context(), svc.Snapshot().Tasks[0].ID, application.Pause); err != nil {
		t.Fatal(err)
	}
	badDir := filepath.Join(t.TempDir(), "occupied")
	if err := os.WriteFile(badDir, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var calls []string
	first := true
	bridge := browserbridge.New(t.TempDir(), func(ctx context.Context, l application.BrowserLink) application.BrowserReceipt {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, l.URL)
		if l.URL == source.URL+"/retry.zip" && first {
			first = false
			if err := svc.SetDefaultDirectory(ctx, badDir); err != nil {
				t.Error(err)
			}
			defer func() {
				if err := svc.SetDefaultDirectory(ctx, dir); err != nil {
					t.Error(err)
				}
			}()
		}
		return svc.AddBrowserLink(ctx, l)
	})
	defer bridge.Close()
	code, err := bridge.Enable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "node", "../browser/acceptance.cjs")
	cmd.Env = append(os.Environ(), "SKIFF_TEST_PAIRING="+code, "SKIFF_TEST_SOURCE="+source.URL, "SKIFF_TEST_PROFILE="+t.TempDir())
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("browser acceptance: %v\n%s", err, b)
	} else {
		t.Log(string(b))
	}
	mu.Lock()
	got := slices.Clone(calls)
	mu.Unlock()
	if len(got) != 4 || got[3] != source.URL+"/retry.zip" {
		t.Fatalf("unexpected browser submissions: %v", got)
	}
	for _, name := range []string{"new.zip", "retry.zip"} {
		var id string
		for _, r := range svc.Snapshot().Tasks {
			if r.URL == source.URL+"/"+name {
				id = r.ID
			}
		}
		end := awaitTask(t, svc, id, func(r application.TaskDTO) bool { return r.Status == "complete" || r.Status == "error" })
		if end.Status != "complete" || end.Directory != dir {
			t.Fatal("desktop download failed", end)
		}
		if data, err := os.ReadFile(end.Path); err != nil || string(data) != "fixture /"+name {
			t.Fatalf("desktop file %s: %v %q", name, err, data)
		}
	}
	if len(svc.Snapshot().Tasks) != 3 {
		t.Fatal("normal browser download entered Skiff")
	}
}
