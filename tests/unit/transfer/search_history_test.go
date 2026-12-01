package transfer_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"skiff/internal/contexts/transfer/application"
)

func TestSearchHistoryOrdersAttemptsAndPersistsIndividualRemoval(t *testing.T) {
	repo := &fakeRepo{}
	fail := errors.New("offline")
	s := application.New(&fakeEngine{}, repo, t.TempDir(), nil,
		application.WithAttachmentReader(func(context.Context, string, application.NetworkSettings) ([]application.Attachment, error) {
			return nil, fail
		}),
		application.WithVideoReader(func(context.Context, string, application.NetworkSettings) ([]application.PageVideo, error) {
			return nil, nil
		}))
	if err := s.Open(t.Context()); err != nil {
		t.Fatal(err)
	}
	page := func(i int) string { return fmt.Sprintf("https://site.test/pages?id=%d", i) }
	for i := range 6 {
		if _, err := s.FindAttachments(t.Context(), page(i), application.NetworkSettings{}); !errors.Is(err, fail) {
			t.Fatal(err)
		}
	}
	if _, err := s.FindVideos(t.Context(), "  "+page(2)+"  ", application.NetworkSettings{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FindVideos(t.Context(), "invalid", application.NetworkSettings{}); err == nil {
		t.Fatal("invalid search accepted")
	}
	got := s.Snapshot().SearchHistory
	for i, want := range []int{2, 5, 4, 3, 1} {
		if got[i].URL != page(want) || got[i].Video != (i == 0) {
			t.Fatalf("incorrect history: %+v", got)
		}
	}
	repo.saveErr = errors.New("disk error")
	if err := s.ForgetPageSearch(t.Context(), page(4)); err == nil || s.Snapshot().SearchHistory != got {
		t.Fatal("failed deletion should leave the entry available")
	}
	repo.saveErr = nil
	if err := s.ForgetPageSearch(t.Context(), page(4)); err != nil {
		t.Fatal(err)
	}
	restored := service(t, &fakeEngine{}, repo).Snapshot()
	if restored.SearchHistory[2].URL != page(3) || restored.SearchHistory[4].URL != "" || len(restored.Tasks) != 0 {
		t.Fatalf("unexpected persisted history: %+v", restored)
	}
}

func TestForgetPendingPageSearchSurvivesLateLookupResult(t *testing.T) {
	const page = "https://site.test/page"
	started, finish := make(chan struct{}), make(chan struct{})
	s := application.New(&fakeEngine{}, &fakeRepo{}, t.TempDir(), nil,
		application.WithAttachmentReader(func(context.Context, string, application.NetworkSettings) ([]application.Attachment, error) {
			close(started)
			<-finish
			return nil, nil
		}))
	if err := s.Open(t.Context()); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := s.FindAttachments(t.Context(), page, application.NetworkSettings{}); done <- err }()
	<-started
	err := s.ForgetPageSearch(t.Context(), page)
	close(finish)
	if readErr := <-done; err != nil || readErr != nil || s.Snapshot().SearchHistory[0].URL != "" {
		t.Fatalf("removed search returned: %v, %v", err, readErr)
	}
}
