package application

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"skiff/internal/contexts/transfer/domain"
)

type networkWait struct {
	next    time.Time
	delay   time.Duration
	probing bool
}

type recoveryProbe struct {
	record domain.Record
	wait   *networkWait
}

// Refresh drives recovery for this session. A stopped source can't monopolize the
// queue lock or an engine slot while we wait for its network path to return.
func (s *Service) recoverNetwork(ctx context.Context) error {
	s.mu.Lock()
	if len(s.networkWait) == 0 {
		s.mu.Unlock()
		return nil
	}
	now := time.Now()
	slots := 4
	var probes []recoveryProbe
	for _, task := range s.tasks {
		r := task.Record()
		wait := s.networkWait[r.ID]
		if wait == nil {
			continue
		}
		if wait.probing {
			slots--
		} else if !now.Before(wait.next) {
			probes = append(probes, recoveryProbe{r, wait})
		}
	}
	slices.SortStableFunc(probes, func(a, b recoveryProbe) int { return a.wait.next.Compare(b.wait.next) })
	probes = probes[:min(slots, len(probes))]
	for _, probe := range probes {
		probe.wait.probing = true
	}
	s.mu.Unlock()

	var group sync.WaitGroup
	errs := make([]error, len(probes))
	for i, probe := range probes {
		group.Go(func() {
			errs[i] = s.checkNetwork(ctx, probe)
		})
	}
	group.Wait()
	return errors.Join(errs...)
}

func (s *Service) checkNetwork(ctx context.Context, probe recoveryProbe) error {
	r := probe.record
	var mirror mirrorCandidate
	var lookup sync.WaitGroup
	if r.Mirrors != "" {
		lookup.Go(func() { mirror = s.reachableMirror(ctx, r) })
	}
	ready, probeErr := s.engine.ProbeResume(ctx, transferSpec(r, false), r.Completed, r.Total)
	lookup.Wait()

	s.mu.Lock()
	defer s.mu.Unlock()
	id := probe.record.ID
	wait := probe.wait
	// A pause, removal or later interruption supersedes this probe.
	if s.networkWait[id] != wait {
		return nil
	}
	wait.probing = false
	if err := ctx.Err(); err != nil {
		return err
	}
	i := slices.IndexFunc(s.tasks, func(t domain.Task) bool { return t.Record().ID == id })
	task := &s.tasks[i]
	if !ready && probeErr == nil {
		wait.delay = min(2*wait.delay, 30*time.Second)
		wait.next = time.Now().Add(wait.delay)
		if mirror.url != "" {
			return s.useMirror(ctx, task, mirror, true)
		}
		return nil
	}
	if probeErr == nil {
		probeErr = s.enqueue(ctx, transferSpec(task.Record(), false))
	}
	if probeErr != nil {
		task.MarkFailure(CodeOf(probeErr), probeErr.Error())
	} else {
		task.Mark(domain.Waiting, "")
	}
	delete(s.networkWait, id)
	return s.persist(ctx)
}
