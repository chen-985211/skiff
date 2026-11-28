package transfer_test

import (
	"context"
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

func (e *delayedProbeEngine) ProbeResume(context.Context, application.TransferSpec, int64, int64) (bool, error) {
	close(e.probing)
	<-e.online
	return true, nil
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
				if err := s.Execute(t.Context(), "transfer", cmd); err != nil {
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
				} else if len(e.enqueued) != 2 || !e.enqueued[1].Paused || repo.state.Tasks[0].Status != domain.Paused {
					t.Fatal("probe resumed a manually paused task")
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

type recoveringMirrors struct {
	fakeEngine
	available map[string]string
}

func (e *recoveringMirrors) ProbeResume(context.Context, application.TransferSpec, int64, int64) (bool, error) {
	return false, nil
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
