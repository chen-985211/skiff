package transfer_test

import (
	"os"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/domain"
	"testing"
)

type cleanupEngine struct {
	fakeEngine
	failure  error
	attempts int
}

func (e *cleanupEngine) AcknowledgeMedia(id string) error { e.attempts++; return e.failure }

func TestMediaCleanupStaysWithItsCompletedTask(t *testing.T) {
	dir := t.TempDir()
	repo := &fakeRepo{state: application.State{Tasks: []domain.Record{
		{ID: "movie", Name: "Movie.mp4", Status: domain.Complete, Directory: dir, Media: &domain.MediaPlan{}},
		{ID: "file", Name: "Other.bin", URL: "https://example.test/file", Status: domain.Waiting, Directory: dir},
	}}}
	engine := &cleanupEngine{failure: os.ErrPermission}
	s := application.New(engine, repo, dir, nil)
	if err := s.Open(t.Context()); err != nil {
		t.Fatal("one cleanup failure prevented startup:", err)
	}
	engine.observed = []application.Observation{{ID: "file", Status: "active", Completed: 21, Total: 42}}
	if err := s.Refresh(t.Context()); err != nil {
		t.Fatal("cleanup blocked refresh:", err)
	}
	rows := s.Snapshot().Tasks
	if rows[0].Failure != string(application.ErrMediaCacheCleanup) || rows[0].Status != "complete" || rows[1].Completed != 21 {
		t.Fatal(rows)
	}
	engine.failure = nil
	if err := s.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rows = s.Snapshot().Tasks; rows[0].Failure != "" || engine.attempts < 2 {
		t.Fatal("cleanup was never retried", rows, engine.attempts)
	}
}
