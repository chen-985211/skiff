package application

import (
	"context"
	"errors"
	"slices"
	"strings"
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
	ctx          context.Context
	record       domain.Record
	wait         *networkWait
	checkCurrent bool
	mirrors      []string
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
			checkCurrent := !due.Before(s.sourceRetryAt[r.ID][transferSpec(r, false).URL])
			mirrors := s.dueMirrors(r, due)
			if checkCurrent || len(mirrors) > 0 {
				probes = append(probes, recoveryProbe{record: r, wait: wait, checkCurrent: checkCurrent, mirrors: mirrors})
			}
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

func (s *Service) scheduleNetworkRecovery(spec TransferSpec, retryAt time.Time) {
	s.deferSource(spec.ID, spec.URL, retryAt)
	s.networkWait[spec.ID] = &networkWait{delay: time.Second, next: time.Now().Add(time.Second)}
}

// Caller holds the queue lock. A server deadline follows the URL even if the
// task switches mirrors and later considers the previous source again.
func (s *Service) deferSource(id, url string, until time.Time) {
	if !until.After(time.Now()) {
		return
	}
	if s.sourceRetryAt[id] == nil {
		s.sourceRetryAt[id] = make(map[string]time.Time)
	}
	s.sourceRetryAt[id][url] = until
}

func (s *Service) dueMirrors(r domain.Record, now time.Time) []string {
	if r.Mirrors == "" {
		return nil
	}
	return slices.DeleteFunc(strings.Split(r.Mirrors, "\n"), func(url string) bool {
		return now.Before(s.sourceRetryAt[r.ID][url])
	})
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
	var mirrors []SourceInfo
	var lookup sync.WaitGroup
	if len(probe.mirrors) > 0 {
		lookup.Go(func() { mirrors = s.inspectMirrors(ctx, r, probe.mirrors) })
	}
	spec := transferSpec(r, false)
	var result ResumeProbe
	var probeErr error
	if probe.checkCurrent {
		result, probeErr = s.engine.ProbeResume(ctx, spec, r.Completed, r.Total)
	}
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
	mirror := s.reachableMirror(r, probe.mirrors, mirrors)
	if !result.Ready && probeErr == nil {
		wait.delay = min(2*wait.delay, 30*time.Second)
		wait.next = time.Now().Add(wait.delay)
		s.deferSource(id, spec.URL, result.RetryAt)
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
		spec := transferSpec(r, false)
		expected := spec.Version
		if expected.Resource == "" {
			// With no recorded final URL, the original request is the only known resource.
			expected.Resource = spec.URL
			expected.Length = 0
		}
		if err := expected.CheckResume(actual); err != nil {
			return err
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
