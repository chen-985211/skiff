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
	next   time.Time
	delay  time.Duration
	cancel context.CancelFunc
}

type recoveryProbe struct {
	ctx    context.Context
	record domain.Record
	wait   *networkWait
}

const maxRecoveryProbes = 4

// RecoverNetwork checks sources due at the start of this refresh.
func (s *Service) RecoverNetwork(ctx context.Context) error {
	var failures []error
	s.runRecovery(ctx, nil, func(err error) { failures = append(failures, err) })
	return errors.Join(append(failures, ctx.Err())...)
}

// RunNetworkRecovery also admits newly due work while slower responses are in flight.
func (s *Service) RunNetworkRecovery(ctx context.Context, report func(error)) {
	ticker := time.NewTicker(700 * time.Millisecond)
	defer ticker.Stop()
	s.runRecovery(ctx, ticker.C, report)
}

func (s *Service) runRecovery(ctx context.Context, ticks <-chan time.Time, report func(error)) {
	done := make(chan error, maxRecoveryProbes)
	due := time.Now()
	running := 0
	for ctx.Err() == nil {
		for _, p := range s.takeProbes(ctx, due) {
			running++
			go func() { done <- s.checkNetwork(p.ctx, p) }()
		}
		if running == 0 && ticks == nil {
			return
		}
		select {
		case <-ticks:
			due = time.Now()
		case err := <-done:
			running--
			if err != nil && ctx.Err() == nil {
				report(err)
			}
		case <-ctx.Done():
		}
	}
	for ; running > 0; running-- {
		<-done
	}
}

func (s *Service) takeProbes(ctx context.Context, due time.Time) []recoveryProbe {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.networkWait) == 0 || s.probeCount == maxRecoveryProbes {
		return nil
	}
	var probes []recoveryProbe
	for _, task := range s.tasks {
		r := task.Record()
		wait := s.networkWait[r.ID]
		if wait != nil && wait.cancel == nil && !due.Before(wait.next) {
			probes = append(probes, recoveryProbe{record: r, wait: wait})
		}
	}
	slices.SortStableFunc(probes, func(a, b recoveryProbe) int { return a.wait.next.Compare(b.wait.next) })
	probes = probes[:min(maxRecoveryProbes-s.probeCount, len(probes))]
	for i := range probes {
		p := &probes[i]
		p.ctx, p.wait.cancel = context.WithCancel(ctx)
	}
	s.probeCount += len(probes)
	return probes
}

// Caller owns the queue lock. In-flight work keeps its slot until it actually exits.
func (s *Service) forgetNetworkWait(id string) {
	if w := s.networkWait[id]; w != nil && w.cancel != nil {
		w.cancel()
	}
	delete(s.networkWait, id)
}

func (s *Service) checkNetwork(ctx context.Context, probe recoveryProbe) error {
	r := probe.record
	var mirror mirrorCandidate
	var lookup sync.WaitGroup
	if r.Mirrors != "" {
		lookup.Go(func() { mirror = s.reachableMirror(ctx, r) })
	}
	result, probeErr := s.engine.ProbeResume(ctx, transferSpec(r, false), r.Completed, r.Total)
	lookup.Wait()

	s.mu.Lock()
	defer s.mu.Unlock()
	id := probe.record.ID
	wait := probe.wait
	defer wait.cancel()
	wait.cancel = nil
	s.probeCount--
	// A pause, removal or later interruption supersedes this probe.
	if s.networkWait[id] != wait {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	i := slices.IndexFunc(s.tasks, func(t domain.Task) bool { return t.Record().ID == id })
	task := &s.tasks[i]
	if !result.Ready && probeErr == nil {
		wait.delay = min(2*wait.delay, 30*time.Second)
		wait.next = time.Now().Add(wait.delay)
		if result.RetryAt.After(wait.next) {
			wait.next = result.RetryAt
		}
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

// Persist the identity of the first data response before forwarding any bytes.
// HEAD is a hint for planning and cannot establish which URL supplied the checkpoint.
func (s *Service) confirmSource(ctx context.Context, id string, actual domain.SourceVersion) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	i := slices.IndexFunc(s.tasks, func(t domain.Task) bool { return t.Record().ID == id })
	if i < 0 {
		return context.Canceled
	}
	task := &s.tasks[i]
	r := task.Record()
	if r.SourceConfirmed || r.Completed > 0 {
		expected := r.Version
		if expected.Resource == "" {
			expected.Resource = transferSpec(r, false).URL
		}
		if expected.Resource != actual.Resource || expected.Changed(actual) {
			return domain.ErrorCode(domain.SourceChanged)
		}
		// A parallel request may already have been in flight when the first
		// response established its validator. Check it before accepting bytes.
		if expected.ETag != "" && actual.ETag == "" || expected.ETag == "" && expected.LastModified != "" && actual.LastModified == "" {
			return domain.ErrorCode(domain.CheckpointUnverified)
		}
		if r.SourceConfirmed {
			return nil
		}
	}
	previous := *task
	task.ConfirmSource(actual)
	if err := s.persist(ctx); err != nil {
		*task = previous
		return err
	}
	return nil
}
