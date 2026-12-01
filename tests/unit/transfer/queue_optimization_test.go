package transfer_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/domain"
)

func TestBatchPauseAndResumeSaveOncePerBatch(t *testing.T) {
	repo := &fakeRepo{}
	s := service(t, &fakeEngine{}, repo)
	var links []string
	for i := range 100 {
		links = append(links, fmt.Sprintf("https://example.org/file-%d", i))
	}
	if result, err := s.AddBatch(t.Context(), strings.Join(links, "\n"), s.Snapshot().Directory); err != nil || result.Added != len(links) {
		t.Fatalf("add = %+v, %v", result, err)
	}
	var ids []string
	for _, task := range s.Snapshot().Tasks {
		ids = append(ids, task.ID)
	}
	for _, step := range []struct {
		paused bool
		want   domain.Status
	}{{true, domain.Paused}, {false, domain.Waiting}} {
		writes := repo.saves
		if err := s.SetPaused(t.Context(), ids, step.paused); err != nil {
			t.Fatal(err)
		}
		if got := repo.saves - writes; got != 1 {
			t.Errorf("batch targeting %s saved %d times, want 1", step.want, got)
		}
		for _, task := range repo.state.Tasks {
			if task.Status != step.want {
				t.Fatalf("saved task %s as %s, want %s", task.ID, task.Status, step.want)
			}
		}
	}
}

type cancelPauseEngine struct {
	fakeEngine
	cancel context.CancelFunc
}

func (e *cancelPauseEngine) Execute(ctx context.Context, id string, cmd application.Command) error {
	if cmd == application.Pause {
		e.cancel()
	}
	return e.fakeEngine.Execute(ctx, id, cmd)
}

type cancelAwareRepo struct{ fakeRepo }

func (r *cancelAwareRepo) Save(ctx context.Context, state application.State) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return r.fakeRepo.Save(ctx, state)
}

func TestCanceledBatchStillSavesAppliedPause(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	engine := &cancelPauseEngine{cancel: cancel}
	repo := &cancelAwareRepo{}
	next := 0
	s := application.New(engine, repo, t.TempDir(), func() string { next++; return fmt.Sprint(next) })
	if _, err := s.Add(t.Context(), "https://example.org/one\nhttps://example.org/two", s.Snapshot().Directory); err != nil {
		t.Fatal(err)
	}
	writes := repo.saves
	if err := s.SetPaused(ctx, []string{"1", "2"}, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("batch should report cancellation: %v", err)
	}
	if repo.saves != writes+1 || repo.state.Tasks[0].Status != domain.Paused || repo.state.Tasks[1].Status != domain.Waiting {
		t.Fatalf("cancelled batch did not save completed actions: %v, %+v", repo.saves-writes, repo.state.Tasks)
	}
}

type inspectingQueueEngine struct {
	fakeEngine
	inspect func(context.Context, application.TransferSpec) (application.SourceInfo, error)
}

func (e *inspectingQueueEngine) InspectRequest(ctx context.Context, spec application.TransferSpec, _ bool) (application.SourceInfo, error) {
	return e.inspect(ctx, spec)
}

func TestSlowRetryAndRestartLeaveOtherTasksAvailable(t *testing.T) {
	for _, cmd := range []application.Command{application.Retry, application.Restart} {
		t.Run(string(cmd), func(t *testing.T) {
			const blockedURL = "https://example.org/slow"
			started, release := make(chan struct{}), make(chan struct{})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			engine := &inspectingQueueEngine{inspect: func(ctx context.Context, spec application.TransferSpec) (application.SourceInfo, error) {
				if spec.URL == blockedURL {
					close(started)
					select {
					case <-release:
					case <-ctx.Done():
						return application.SourceInfo{}, ctx.Err()
					}
				}
				return application.SourceInfo{}, nil
			}}
			dir := t.TempDir()
			repo := &fakeRepo{state: application.State{Version: 1, Tasks: []domain.Record{{ID: "slow", URL: blockedURL, Directory: dir, Status: domain.Failed}}}}
			s := application.New(engine, repo, dir, func() string { return "other" })
			if err := s.Open(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Add(ctx, "https://example.org/other", dir); err != nil {
				t.Fatal(err)
			}
			finished := make(chan error, 1)
			go func() { finished <- s.Execute(ctx, "slow", cmd) }()
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("command did not start the source probe")
			}
			operations := make(chan error, 1)
			go func() {
				err := s.Execute(ctx, "other", application.Pause)
				if err == nil {
					err = s.Execute(ctx, "slow", application.Remove)
				}
				operations <- err
			}()
			select {
			case err := <-operations:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				close(release)
				<-finished
				<-operations
				t.Fatal("source probe held up pause and removal")
			}
			close(release)
			if err := <-finished; !errors.Is(err, application.ErrTaskNotFound) {
				t.Fatalf("late probe revived removed task: %v", err)
			}
			if tasks := s.Snapshot().Tasks; len(tasks) != 1 || tasks[0].Status != "paused" {
				t.Fatalf("unexpected remaining tasks: %+v", tasks)
			}
		})
	}
}

func TestPasteProbesOnlyNewHTTPLinksInSelectedDirectory(t *testing.T) {
	probes := make(chan string, 4)
	engine := &inspectingQueueEngine{inspect: func(_ context.Context, spec application.TransferSpec) (application.SourceInfo, error) {
		probes <- spec.URL
		return application.SourceInfo{}, nil
	}}
	dir := t.TempDir()
	next := 0
	s := application.New(engine, &fakeRepo{}, dir, func() string { next++; return fmt.Sprint(next) })
	const existing, fresh = "https://example.org/existing", "https://example.org/new"
	if _, err := s.Add(t.Context(), existing, dir); err != nil {
		t.Fatal(err)
	}
	<-probes
	if result, err := s.AddBatch(t.Context(), existing+"\n"+fresh, dir); err != nil || result.Duplicates != 1 || result.Added != 1 {
		t.Fatalf("mixed paste = %+v, %v", result, err)
	}
	if _, err := s.Add(t.Context(), existing, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	close(probes)
	var got []string
	for source := range probes {
		got = append(got, source)
	}
	if want := []string{fresh, existing}; !slices.Equal(got, want) {
		t.Fatalf("probed %v, want %v", got, want)
	}
}

func TestPasteProbesLinkThatLeavesQueueDuringAnotherProbe(t *testing.T) {
	const existing, fresh = "https://example.org/existing", "https://example.org/new"
	started, release := make(chan struct{}), make(chan struct{})
	var removed atomic.Bool
	engine := &inspectingQueueEngine{inspect: func(ctx context.Context, spec application.TransferSpec) (application.SourceInfo, error) {
		if spec.URL == fresh {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return application.SourceInfo{}, ctx.Err()
			}
		}
		var version domain.SourceVersion
		if spec.URL == existing && removed.Load() {
			version.ETag = `"new-version"`
		}
		return application.SourceInfo{SourceVersion: version}, nil
	}}
	dir := t.TempDir()
	repo := &fakeRepo{}
	next := 0
	s := application.New(engine, repo, dir, func() string { next++; return fmt.Sprint(next) })
	if _, err := s.Add(t.Context(), existing, dir); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() {
		result, err := s.AddBatch(t.Context(), existing+"\n"+fresh, dir)
		if err == nil && (result.Added != 2 || result.Duplicates != 0) {
			err = fmt.Errorf("paste after removal = %+v", result)
		}
		finished <- err
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("new link did not start probing")
	}
	err := s.Execute(t.Context(), "1", application.Remove)
	removed.Store(true)
	close(release)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if got := repo.state.Tasks[0].Version.ETag; got != `"new-version"` {
		t.Fatalf("removed duplicate was enqueued with stale or missing probe: %q", got)
	}
}

func TestRecoverSubtitleProbesSharedURLForDifferentVideo(t *testing.T) {
	const subtitleURL = "https://example.org/subtitles.en.srt"
	dir := t.TempDir()
	repo := &fakeRepo{state: application.State{Version: 1, Tasks: []domain.Record{
		{ID: "queued", URL: subtitleURL, Name: "first.en.srt", OutputName: "first.en.srt", Directory: dir, Status: domain.Paused, PageMedia: true, SubtitleFor: "https://example.org/first.mp4"},
		{ID: "failed", URL: subtitleURL, Name: "second.en.srt", OutputName: "second.en.srt", Directory: dir, Status: domain.Failed, Failure: domain.ResumeUnsupported, PageMedia: true, SubtitleFor: "https://example.org/second.mp4"},
	}}}
	s := service(t, &fakeEngine{}, repo)
	result, err := s.RecoverSubtitles(t.Context(), "failed", []application.VideoSubtitle{{URL: subtitleURL, Language: "en", Extension: "srt"}}, dir, 1, application.NetworkSettings{})
	if err != nil || result.Added != 1 || result.Duplicates != 0 {
		t.Fatalf("recovered subtitle = %+v, %v", result, err)
	}
	if got := repo.state.Tasks[2].Version.ETag; got != `"fixture"` {
		t.Fatalf("new subtitle did not receive the source version: %q", got)
	}
}

type completedDownloadEngine struct {
	fakeEngine
	forget func(string) error
}

func (e *completedDownloadEngine) ReleaseDownloadResult(_ context.Context, id string) error {
	return e.forget(id)
}

func TestCompletedHTTPResultRetiresOnlyAfterSuccessfulSave(t *testing.T) {
	repo := &fakeRepo{}
	engine := &completedDownloadEngine{}
	s := application.New(engine, repo, t.TempDir(), func() string { return "download" })
	if _, err := s.Add(t.Context(), "https://example.org/file", s.Snapshot().Directory); err != nil {
		t.Fatal(err)
	}
	engine.observed = []application.Observation{{ID: "download", Status: "complete", Total: 64, Completed: 64}}
	var retired []string
	engine.forget = func(id string) error {
		if repo.state.Tasks[0].Status != domain.Complete {
			t.Error("engine result was removed before its completion became durable")
		}
		retired = append(retired, id)
		engine.observed = nil
		return nil
	}
	repo.saveErr = errors.New("disk is full")
	if err := s.RefreshTransfers(t.Context()); !errors.Is(err, application.ErrSaveQueue) || len(retired) != 0 {
		t.Fatalf("refresh after save failure = %v, retired %v", err, retired)
	}
	repo.saveErr = nil
	if err := s.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshTransfers(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(retired, []string{"download"}) || s.Snapshot().Tasks[0].Status != "complete" {
		t.Fatalf("completion was lost or remained in engine: retired %v, %+v", retired, s.Snapshot())
	}
}
