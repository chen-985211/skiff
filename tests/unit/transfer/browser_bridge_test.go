package transfer_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/infrastructure/browserbridge"
)

func TestBrowserBridgeAcceptsOnlyPairedExtensionRequests(t *testing.T) {
	calls := 0
	handler := browserbridge.Handler("secret", func(_ context.Context, link application.BrowserLink) application.BrowserReceipt {
		calls++
		return application.BrowserReceipt{ID: link.ID, Status: "added"}
	})
	for _, tc := range []struct {
		origin, key, body string
		status            int
	}{
		{"https://site.example", "secret", "{}", 403},
		{"chrome-extension://" + strings.Repeat("a", 32), "wrong", "{}", 403},
		{"chrome-extension://" + strings.Repeat("a", 32), "secret", `{"url":"x","directory":"/tmp"}`, 400},
		{"chrome-extension://" + strings.Repeat("a", 32), "secret", `{"id":"abc","url":"https://example.com/file"}`, 200},
	} {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:21489/v1/link", strings.NewReader(tc.body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("Authorization", "Bearer "+tc.key)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Errorf("HTTP %d want %d", w.Code, tc.status)
		}
	}
	if calls != 1 {
		t.Fatalf("queue called %d times", calls)
	}
}
