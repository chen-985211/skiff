package transfer_test

import (
	"context"
	"path/filepath"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/domain"
	"skiff/internal/contexts/transfer/presentation"
	"strings"
	"testing"
)

func TestUnsupportedResumeDoesNotOfferBlindRetry(t *testing.T) {
	task := domain.Restore(domain.Record{Status: domain.Failed, Failure: "resume_unsupported", Error: "No URI available."})
	if task.Allows(domain.Retry) || !task.Allows(domain.Restart) {
		t.Fatal("unsupported resume must offer an explicit fresh download instead of repeating resume")
	}
}

func TestLegacyFailureCanRestartWithoutGuessingItsCause(t *testing.T) {
	task := domain.Restore(domain.Record{Status: domain.Failed, Error: "No URI available."})
	if !task.Allows(domain.Restart) || !task.Allows(domain.Retry) {
		t.Fatal("legacy failures need a safe explicit restart without guessing their cause")
	}
}

func TestRestoredTerminalHistoryDoesNotBecomeAPausedDownload(t *testing.T) {
	for _, status := range []domain.Status{domain.Failed, domain.Complete} {
		f := &fakeEngine{observed: []application.Observation{{ID: "saved", Status: "paused"}}}
		r := &fakeRepo{state: application.State{Version: 1, Tasks: []domain.Record{{ID: "saved", URL: "https://example.com/a", Directory: "/downloads", Status: status}}}}
		s := service(t, f, r)
		if len(f.commands) != 1 || f.commands[0] != application.Remove {
			t.Fatalf("restored terminal task was left in engine: %v", f.commands)
		}
		f.observed = nil
		if err := s.Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		if s.Snapshot().Tasks[0].Status != string(status) {
			t.Fatal("terminal history changed into a resumable task")
		}
	}
}
func TestResumeFailureIsExplainedAndRestartGetsANewOutput(t *testing.T) {
	f, r := &fakeEngine{}, &fakeRepo{}
	s := service(t, f, r)
	dir := s.Snapshot().Directory
	if _, err := s.Add(context.Background(), "https://example.com/archive.zip", dir); err != nil {
		t.Fatal(err)
	}
	id := s.Snapshot().Tasks[0].ID
	f.observed = []application.Observation{{ID: id, Status: "error", Failure: "resume_unsupported", Error: "No URI available.", Total: 100, Completed: 45, Path: filepath.Join(dir, "archive.zip")}}
	if err := s.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	task := s.Snapshot().Tasks[0]
	if task.Failure != application.FailureResumeUnsupported || !task.CanRestart || task.CanRetry {
		t.Fatalf("unhelpful failure: %+v", task)
	}
	if r.state.Tasks[0].Failure != "resume_unsupported" {
		t.Fatal("failure classification not persisted")
	}
	if err := s.Execute(context.Background(), id, application.Restart); err != nil {
		t.Fatal(err)
	}
	spec := f.enqueued[len(f.enqueued)-1]
	if spec.OutputName == "" || spec.OutputName == "archive.zip" || spec.Directory != dir {
		t.Fatalf("restart would reuse original partial file: %+v", spec)
	}
	task = s.Snapshot().Tasks[0]
	if task.ID != id || task.Completed != 0 || task.Path != "" || task.Status != "waiting" {
		t.Fatalf("restart retained stale state: %+v", task)
	}
}
func TestUnsupportedResumeViewExplainsAndConfirmsRestart(t *testing.T) {
	v := presentation.New(nil, presentation.Actions{})
	v.Ready = true
	v.Snapshot.Tasks = []application.TaskDTO{{ID: "a", Name: "file.zip", Status: "error", Failure: application.FailureResumeUnsupported, CanRestart: true}}
	tt := interactionScene(v, 800, 560)
	if !tt.HasText("服务器不支持断点续传，请选择从头下载") {
		t.Fatal("resume failure is hidden")
	}
	if err := tt.Click("从头下载"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("原来的未完成文件会保留，新下载使用不同文件名。") {
		t.Fatal("restart confirmation must explain file preservation")
	}
}

func TestUnverifiedResumeExplainsVersionAndPreservesFile(t *testing.T) {
	v := presentation.New(nil, presentation.Actions{})
	v.Ready = true
	v.Snapshot.Tasks = []application.TaskDTO{{ID: "a", Name: "release.zip", Status: "error", Failure: application.FailureCheckpointUnverified, CanRestart: true}}
	tt := interactionScene(v, 800, 560)
	if !tt.HasText("无法确认远端文件版本。已保留部分文件，可另存重下") {
		t.Fatal("missing version evidence should be explained on the task")
	}
	if err := tt.Click("从头下载"); err != nil || !tt.HasText("原来的未完成文件会保留，新下载使用不同文件名。") {
		t.Fatal("fresh download should explain where both files go", err)
	}
}

func TestRestartsKeepStableFileNameAcrossLegacyRecords(t *testing.T) {
	const legacy = "__down.restart-b3d04c91886174e7.restart-e431adf7fc711393"
	f, r := &fakeEngine{}, &fakeRepo{state: application.State{Version: 1, Tasks: []domain.Record{{ID: "a", Name: legacy, OutputName: legacy, URL: "https://example.org/__down", Directory: t.TempDir(), Status: domain.Failed}}}}
	s := service(t, f, r)
	if got := s.Snapshot().Tasks[0].Name; got != "__down" {
		t.Errorf("restored name = %q", got)
	}
	for range 2 {
		if err := s.Execute(context.Background(), "a", application.Restart); err != nil {
			t.Fatal(err)
		}
		name := f.enqueued[len(f.enqueued)-1].OutputName
		if !strings.HasPrefix(name, "__down.restart-") || strings.Count(name, ".restart-") != 1 {
			t.Errorf("nested output name %q", name)
		}
		f.observed = []application.Observation{{ID: "a", Status: "error", Name: name}}
		if err := s.Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := s.Snapshot().Tasks[0].Name; got != "__down" {
			t.Errorf("engine overwrote display name: %q", got)
		}
	}
}

type unmeasuredPartial struct{ fakeEngine }

func (*unmeasuredPartial) HasPartial(context.Context, domain.Record) (bool, error) { return true, nil }

func TestContinueWithoutAProgressSampleResumesEngineTask(t *testing.T) {
	dir := t.TempDir()
	repo := &fakeRepo{state: application.State{Version: 1, Tasks: []domain.Record{{ID: "old", URL: "https://example.org/file", Directory: dir, Status: domain.Paused}}}}
	engine := &unmeasuredPartial{}
	svc := application.New(engine, repo, dir, func() string { return "new" })
	if err := svc.Open(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := svc.Execute(t.Context(), "old", application.Resume); err != nil {
		t.Fatal(err)
	}
	if task := svc.Snapshot().Tasks[0]; task.Status != "waiting" || len(engine.commands) != 1 || engine.commands[0] != application.Resume {
		t.Fatalf("failed to continue from old checkpoint %+v", task)
	}
}

func TestLegacyMissingVersionRefusalRestoresAsPaused(t *testing.T) {
	dir := t.TempDir()
	r := domain.Record{ID: "old", URL: "https://example.org/file", Directory: dir, Path: filepath.Join(dir, "file"), Status: domain.Failed, Failure: domain.SourceUnverified, Total: 100, Completed: 12}
	s := service(t, &fakeEngine{}, &fakeRepo{state: application.State{Version: 1, Tasks: []domain.Record{r}}})
	if got := s.Snapshot().Tasks[0]; !got.CanResume || got.Completed != 12 || got.Path != r.Path {
		t.Fatalf("old refusal is still terminal: %+v", got)
	}
}
