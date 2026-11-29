package transfer_test

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/domain"
)

type delayedProbeEngine struct {
	fakeEngine
	probing, online chan struct{}
}

func (e *delayedProbeEngine) SetDownloadLimit(ctx context.Context, id string, rate int64) error {
	if id != "" && e.addErr != nil {
		return application.ErrTaskNotFound
	}
	return e.fakeEngine.SetDownloadLimit(ctx, id, rate)
}

func (e *delayedProbeEngine) ProbeResume(context.Context, application.TransferSpec, int64, int64) (application.ResumeProbe, error) {
	close(e.probing)
	<-e.online
	return application.ResumeProbe{Ready: true}, nil
}

func TestUserActionSupersedesInFlightNetworkProbe(t *testing.T) {
	for _, cmd := range []application.Command{application.Pause, application.Remove} {
		t.Run(string(cmd), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := &delayedProbeEngine{probing: make(chan struct{}), online: make(chan struct{})}
				repo := &fakeRepo{}
				s := application.New(e, repo, t.TempDir(), func() string { return "transfer" })
				if err := s.Open(t.Context()); err != nil {
					t.Fatal(err)
				}
				if _, err := s.Add(t.Context(), "https://example.com/file", s.Snapshot().Directory); err != nil {
					t.Fatal(err)
				}
				e.observed = []application.Observation{{ID: "transfer", Status: "error", Completed: 1024, NetworkInterrupted: true}}
				if err := s.Refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
				e.observed = nil
				time.Sleep(30 * time.Second)
				refreshed := make(chan error, 1)
				go func() { refreshed <- s.Refresh(t.Context()) }()
				<-e.probing
				e.addErr = application.ErrDirectoryUnavailable
				if err := s.Execute(t.Context(), "transfer", cmd); err != nil {
					close(e.online)
					<-refreshed
					t.Fatal(err)
				}
				close(e.online)
				if err := <-refreshed; err != nil {
					t.Fatal(err)
				}
				if cmd == application.Remove {
					if len(e.enqueued) != 1 || len(repo.state.Tasks) != 0 {
						t.Fatal("probe revived a removed task")
					}
				} else {
					if len(e.enqueued) != 1 || repo.state.Tasks[0].Status != domain.Paused {
						t.Fatal("pausing offline unexpectedly enqueued the task")
					}
					if err := s.Execute(t.Context(), "transfer", application.Resume); err == nil || !s.Snapshot().Tasks[0].CanResume {
						t.Fatal("failed manual resume lost paused intent", err)
					}
					s = application.New(e, repo, t.TempDir(), nil)
					if err := s.Open(t.Context()); err != nil || !s.Snapshot().Tasks[0].CanResume {
						t.Fatal("reopening while offline lost the pause", err)
					}
					if err := s.SetDownloadLimit(t.Context(), "transfer", 4096); err != nil || repo.state.Tasks[0].DownloadLimit != 4096 {
						t.Fatal("could not save the detached rate", err)
					}
					e.addErr = nil
					if err := s.Execute(t.Context(), "transfer", application.Resume); err != nil || len(e.enqueued) != 3 || e.enqueued[2].Paused || e.enqueued[2].DownloadLimit != 4096 {
						t.Fatal("manual resume did not reattach the checkpoint", err, e.enqueued)
					}
				}
			})
		})
	}
}

func TestReopenNetworkWaitAsManuallyResumable(t *testing.T) {
	e := &fakeEngine{}
	r := domain.NewTask("saved", "https://example.com/archive", t.TempDir()).Record()
	r.Status, r.Completed, r.Total = domain.WaitingNetwork, 64, 256
	repo := &fakeRepo{state: application.State{Tasks: []domain.Record{r}}}
	s := service(t, e, repo)
	if task := s.Snapshot().Tasks[0]; !task.CanResume || task.Completed != 64 || len(e.enqueued) != 1 || !e.enqueued[0].Paused {
		t.Fatalf("reopened task: %+v", task)
	}
}

type throttledProbeEngine struct {
	fakeEngine
	url     string
	retryAt time.Time
}

func (e *throttledProbeEngine) InspectRequest(ctx context.Context, spec application.TransferSpec, ranges bool) (application.SourceInfo, error) {
	if spec.URL == e.url {
		return application.SourceInfo{RetryAt: e.retryAt}, nil
	}
	return e.fakeEngine.InspectRequest(ctx, spec, ranges)
}

func TestInitialRetryAfterOnlyDefersMatchingBatchItem(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const existing, limited, healthy = "https://example.test/existing", "https://example.test/limited", "https://example.test/healthy"
		e := &throttledProbeEngine{url: limited, retryAt: time.Now().Add(time.Hour)}
		repo := &fakeRepo{}
		n := 0
		s := application.New(e, repo, t.TempDir(), func() string { n++; return fmt.Sprint(n) })
		if err := s.Open(t.Context()); err != nil {
			t.Fatal(err)
		}
		dir := s.Snapshot().Directory
		if _, err := s.Add(t.Context(), existing, dir); err != nil {
			t.Fatal(err)
		}
		got, err := s.AddBatch(t.Context(), strings.Join([]string{existing, limited, healthy}, "\n"), dir)
		if err != nil || got.Added != 2 || got.Duplicates != 1 {
			t.Fatal(got, err)
		}
		if len(e.enqueued) != 2 || e.enqueued[1].URL != healthy || repo.state.Tasks[1].Status != domain.WaitingNetwork {
			t.Fatalf("expected only the healthy new item to start: %d enqueues, limited task %s", len(e.enqueued), repo.state.Tasks[1].Status)
		}
		time.Sleep(time.Hour - time.Nanosecond)
		if err := s.RecoverNetwork(t.Context()); err != nil || len(e.enqueued) != 2 {
			t.Fatal("started before deadline", err)
		}
		time.Sleep(time.Nanosecond)
		if err := s.RecoverNetwork(t.Context()); err != nil || len(e.enqueued) != 3 || e.enqueued[2].URL != limited {
			t.Fatal("did not start at deadline", err)
		}
	})
}

type recoveringMirrors struct {
	fakeEngine
	available map[string]string
}

func (e *recoveringMirrors) ProbeResume(context.Context, application.TransferSpec, int64, int64) (application.ResumeProbe, error) {
	return application.ResumeProbe{Ready: false}, nil
}

func (e *recoveringMirrors) InspectRequest(_ context.Context, spec application.TransferSpec, _ bool) (application.SourceInfo, error) {
	if digest := e.available[spec.URL]; digest != "" {
		return application.SourceInfo{SourceVersion: domain.SourceVersion{Resource: spec.URL}, Digest: digest}, nil
	}
	return application.SourceInfo{}, nil
}

func TestRecoveryKeepsTemporarilyUnavailableMirrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const primary, first, wrong, last = "https://example.com/file", "https://a.test/file", "https://b.test/file", "https://c.test/file"
		e := &recoveringMirrors{available: map[string]string{primary: "expected", wrong: "wrong"}}
		repo := &fakeRepo{}
		s := application.New(e, repo, t.TempDir(), func() string { return "download" })
		if err := s.Open(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddWithOptions(t.Context(), primary, s.Snapshot().Directory, application.AddOptions{Mirrors: first + "\n" + wrong + "\n" + last}); err != nil {
			t.Fatal(err)
		}
		e.observed = []application.Observation{{ID: "download", Status: "error", NetworkInterrupted: true}}
		if err := s.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		e.observed = nil
		time.Sleep(time.Second)
		if err := s.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := repo.state.Tasks[0].Mirrors; got != first+"\n"+last {
			t.Errorf("remaining alternatives after checksum rejection: %q", got)
		}
		e.available[first] = "expected"
		time.Sleep(2 * time.Second)
		if err := s.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(e.enqueued) != 2 || e.enqueued[1].URL != first || repo.state.Tasks[0].Mirrors != last+"\n"+primary {
			t.Fatalf("recovered mirror was lost: %+v", repo.state.Tasks[0])
		}
		delete(e.available, first)
		delete(e.available, primary)
		e.available[last] = "expected"
		switchSource := func(want string) {
			t.Helper()
			e.observed = []application.Observation{{ID: "download", Status: "error", NetworkInterrupted: true}}
			if err := s.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			e.observed = nil
			time.Sleep(time.Second)
			if err := s.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := e.enqueued[len(e.enqueued)-1].URL; got != want {
				t.Fatalf("switched to %s, want %s", got, want)
			}
		}
		switchSource(last)
		delete(e.available, last)
		e.available[first] = "expected"
		switchSource(first)
	})
}

type offlineQueueEngine struct{ fakeEngine }

func (e *offlineQueueEngine) ProbeResume(_ context.Context, spec application.TransferSpec, _, _ int64) (application.ResumeProbe, error) {
	return application.ResumeProbe{Ready: spec.URL == "https://example.com/11"}, nil
}

func TestRecoveryProbesOldestWaitingSourcesFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := &offlineQueueEngine{}
		n := 0
		s := application.New(e, &fakeRepo{}, t.TempDir(), func() string { n++; return fmt.Sprint(n) })
		if err := s.Open(t.Context()); err != nil {
			t.Fatal(err)
		}
		var urls []string
		for i := range 12 {
			urls = append(urls, fmt.Sprintf("https://example.com/%d", i))
		}
		if _, err := s.Add(t.Context(), strings.Join(urls, "\n"), s.Snapshot().Directory); err != nil {
			t.Fatal(err)
		}
		for _, task := range s.Snapshot().Tasks {
			e.observed = append(e.observed, application.Observation{ID: task.ID, Status: "error", NetworkInterrupted: true})
		}
		if err := s.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		e.observed = nil
		for range 3 {
			// Every previously probed failure is eligible again by the next refresh.
			time.Sleep(31 * time.Second)
			if err := s.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if got := s.Snapshot().Tasks[11]; got.Status != "waiting" || len(e.enqueued) != 13 {
			t.Fatalf("reachable source starved: %s, %d enqueues", got.Status, len(e.enqueued))
		}
	})
}

type slowQueueEngine struct {
	fakeEngine
	ready        chan struct{}
	active, peak atomic.Int32
}

func (e *slowQueueEngine) ProbeResume(ctx context.Context, spec application.TransferSpec, _, _ int64) (application.ResumeProbe, error) {
	n := e.active.Add(1)
	defer e.active.Add(-1)
	for old := e.peak.Load(); old < n && !e.peak.CompareAndSwap(old, n); old = e.peak.Load() {
	}
	switch spec.ID {
	case "1":
		<-ctx.Done()
	case "5":
		close(e.ready)
		return application.ResumeProbe{Ready: true}, nil
	}
	return application.ResumeProbe{Ready: false}, nil
}

func TestSlowProbeReleasesOtherSlotsAndStopsOnRemoval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := &slowQueueEngine{ready: make(chan struct{})}
		n := 0
		s := application.New(e, &fakeRepo{}, t.TempDir(), func() string { n++; return fmt.Sprint(n) })
		if err := s.Open(t.Context()); err != nil {
			t.Fatal(err)
		}
		for i := 1; i <= 5; i++ {
			if _, err := s.Add(t.Context(), fmt.Sprintf("https://example.test/%d", i), s.Snapshot().Directory); err != nil {
				t.Fatal(err)
			}
			e.observed = append(e.observed, application.Observation{ID: fmt.Sprint(i), Status: "error", NetworkInterrupted: true})
		}
		if err := s.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		e.observed = nil
		time.Sleep(time.Second)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- s.RecoverNetwork(ctx) }()
		synctest.Wait()
		select {
		case <-e.ready:
		default:
			t.Error("the slow first source blocked a ready fifth source")
		}
		if err := s.Execute(t.Context(), "1", application.Remove); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		default:
			t.Error("removing the task left its network probe running")
		}
		if e.peak.Load() > 4 {
			t.Fatalf("too many active probes: %d", e.peak.Load())
		}
	})
}
