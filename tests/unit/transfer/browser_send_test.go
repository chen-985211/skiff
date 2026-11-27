package transfer_test

import (
	"strings"
	"testing"

	"skiff/internal/contexts/transfer/application"
)

func TestBrowserHandoffConfirmsIndividualQueueOutcomes(t *testing.T) {
	f, r := &fakeEngine{}, &fakeRepo{}
	s := service(t, f, r)
	dir := t.TempDir()
	if err := s.SetDefaultDirectory(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	submit := func(id, url, referer string) application.BrowserReceipt {
		return s.AddBrowserLink(t.Context(), application.BrowserLink{ID: strings.Repeat(id, 32), URL: url, Referer: referer})
	}
	link := "https://files.example/new.zip"
	if got := submit("a", link, "https://files.example/course"); got.Status != "added" || got.ID != strings.Repeat("a", 32) {
		t.Fatal(got)
	}
	if f.enqueued[0].Directory != dir || f.enqueued[0].Headers != "Referer: https://files.example/course" {
		t.Fatal(f.enqueued)
	}
	if got := submit("b", link, ""); got.Status != "duplicate" {
		t.Fatal(got)
	}
	f.addErr = application.ErrInsufficientDiskSpace
	if got := submit("c", link+"2", "https://private.example/page"); got.Status != "failed" || got.Code != string(application.ErrInsufficientDiskSpace) {
		t.Fatal(got)
	}
	f.addErr = nil
	if got := submit("c", link+"2", ""); got.Status != "added" || len(s.Snapshot().Tasks) != 2 || f.enqueued[2].Headers != "" {
		t.Fatal(got, s.Snapshot().Tasks)
	}
	if got := submit("d", "file:///tmp/private", ""); got.Status != "failed" {
		t.Fatal(got)
	}
	protected := application.BrowserLink{ID: strings.Repeat("e", 32), URL: "https://other.example/private", Headers: "Cookie: session=test", HeaderOrigin: "https://files.example"}
	if got := s.AddBrowserLink(t.Context(), protected); got.Status != "failed" || got.Code != string(application.ErrMixedHeaderOrigins) {
		t.Fatal(got)
	}
	protected.HeaderOrigin = "https://other.example"
	if got := s.AddBrowserLink(t.Context(), protected); got.Status != "added" || f.enqueued[3].Headers != protected.Headers {
		t.Fatal(got)
	}
	// A lost acknowledgment may be retried after the download already finished.
	f.observed = []application.Observation{{ID: s.Snapshot().Tasks[0].ID, Status: "complete"}}
	if err := s.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := submit("b", link, ""); got.Status != "duplicate" || len(f.enqueued) != 4 {
		t.Fatal("lost duplicate acknowledgment enqueued again", got)
	}
	if got := submit("a", link, ""); got.Status != "added" || len(f.enqueued) != 4 {
		t.Fatal(got, f.enqueued)
	}
}
