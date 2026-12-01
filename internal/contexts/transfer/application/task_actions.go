package application

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"skiff/internal/contexts/transfer/domain"
)

func (s *Service) Execute(ctx context.Context, id string, command Command) error {
	s.mu.Lock()
	index := s.taskIndex(id)
	if index < 0 {
		s.mu.Unlock()
		return ErrTaskNotFound
	}
	task := s.tasks[index]
	if !task.Allows(command) {
		s.mu.Unlock()
		return ErrCommandUnavailable
	}
	record := task.Record()
	if !inspectsBeforeAction(record, command) {
		defer s.mu.Unlock()
		return s.execute(ctx, index, command, nil)
	}
	s.mu.Unlock()

	source, err := s.inspectActionSource(ctx, record, command)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	index = s.taskIndex(id)
	if index < 0 {
		return ErrTaskNotFound
	}
	// A concurrent action or engine update can supersede an in-flight probe.
	if s.tasks[index].Record() != record {
		return ErrCommandUnavailable
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.execute(ctx, index, command, source)
}

func (s *Service) taskIndex(id string) int {
	return slices.IndexFunc(s.tasks, func(t domain.Task) bool { return t.Record().ID == id })
}

func inspectsBeforeAction(r domain.Record, command Command) bool {
	return command == Restart || command == Retry && r.Media == nil && r.TorrentHash == "" && r.Completed == 0
}

func (s *Service) inspectActionSource(ctx context.Context, r domain.Record, command Command) (*SourceInfo, error) {
	if command == Retry {
		partial, err := s.engine.HasPartial(ctx, r)
		if partial || err != nil {
			return nil, err
		}
	}
	info, _ := s.engine.InspectRequest(ctx, transferSpec(r, false), command == Retry && r.RequestedConnections != 1)
	return &info, ctx.Err()
}

// SetPaused applies eligible actions in queue order and saves the changes together.
func (s *Service) SetPaused(ctx context.Context, ids []string, paused bool) error {
	command := Resume
	if paused {
		command = Pause
	}
	selected := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		selected[id] = struct{}{}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	var failures []error
	changed := false
	for i := range s.tasks {
		if ctx.Err() != nil {
			break
		}
		task := &s.tasks[i]
		record := task.Record()
		if _, ok := selected[record.ID]; !ok || !task.Allows(command) {
			continue
		}
		if err := s.changePaused(ctx, task, command); err != nil {
			failures = append(failures, &TaskActionError{TaskName: record.Name, Cause: err})
			continue
		}
		changed = true
	}
	if err := ctx.Err(); err != nil {
		failures = append(failures, err)
	}
	if changed {
		// The engine has already applied these changes, including on cancellation.
		if err := s.persist(context.WithoutCancel(ctx)); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (s *Service) changePaused(ctx context.Context, task *domain.Task, command Command) error {
	r := task.Record()
	if command == Pause && r.Status == domain.WaitingNetwork {
		s.forgetNetworkWait(r.ID)
		task.PauseDetached()
		return nil
	}
	if command == Resume && r.DetachedPause {
		if err := s.enqueue(ctx, transferSpec(r, false)); err != nil {
			return err
		}
	} else if err := s.engine.Execute(ctx, r.ID, command); err != nil {
		return err
	}
	if command == Pause {
		task.Mark(domain.Paused, "")
	} else {
		task.Mark(domain.Waiting, "")
	}
	return nil
}

// retryLocked serves retries that are part of another serialized use case.
func (s *Service) retryLocked(ctx context.Context, index int) error {
	task := s.tasks[index]
	if !task.Allows(Retry) {
		return ErrCommandUnavailable
	}
	var source *SourceInfo
	if r := task.Record(); inspectsBeforeAction(r, Retry) {
		var err error
		source, err = s.inspectActionSource(ctx, r, Retry)
		if err != nil {
			return err
		}
	}
	return s.execute(ctx, index, Retry, source)
}

// execute requires s.mu and an eligible action. A restart includes its inspected source.
func (s *Service) execute(ctx context.Context, index int, command Command, source *SourceInfo) error {
	task := &s.tasks[index]
	r := task.Record()
	switch command {
	case Pause, Resume:
		if err := s.changePaused(ctx, task, command); err != nil {
			return err
		}
	case Remove:
		return s.removeTask(ctx, index)
	case Prioritize:
		return s.engine.Execute(ctx, r.ID, Prioritize)
	case Restart:
		previous := *task
		name := filepath.Base(r.Name)
		ext := filepath.Ext(name)
		outputName := strings.TrimSuffix(name, ext) + ".restart-" + s.nextID() + ext
		task.RestartAs(outputName)
		task.SetVersion(source.SourceVersion)
		// Commit the new target before replacing the running attempt.
		if err := s.persist(ctx); err != nil {
			*task = previous
			return err
		}
		if err := s.engine.Execute(ctx, r.ID, Restart); err != nil {
			task.MarkFailure(CodeOf(err), err.Error())
			_ = s.persist(ctx)
			return err
		}
		if err := s.enqueue(ctx, transferSpec(task.Record(), false)); err != nil {
			task.MarkFailure(CodeOf(err), err.Error())
			_ = s.persist(ctx)
			return err
		}
	case Retry:
		if source != nil {
			previous := *task
			task.SetVersion(source.SourceVersion)
			task.PlanConnections(r.RequestedConnections, source.RangeBytes)
			if err := s.persist(ctx); err != nil {
				*task = previous
				return err
			}
		}
		if err := s.engine.Execute(ctx, r.ID, Retry); err != nil {
			return err
		}
		if err := s.enqueue(ctx, transferSpec(task.Record(), false)); err != nil {
			task.MarkFailure(CodeOf(err), err.Error())
			_ = s.persist(ctx)
			return err
		}
		task.SetBrowserEnqueueFailed(false)
		task.Mark(domain.Waiting, "")
	}
	return s.persist(ctx)
}

func (s *Service) RetryFTP(ctx context.Context, id, user, password string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.taskIndex(id)
	if i < 0 || s.tasks[i].Record().Failure != domain.FTPLoginRequired {
		return ErrFTPLoginUnneeded
	}
	if strings.TrimSpace(user) == "" || strings.ContainsAny(user+password, "\r\n\x00") {
		return ErrInvalidFTPLogin
	}
	previous := s.tasks[i]
	s.tasks[i].SetFTPLogin(user, password)
	if err := s.persist(ctx); err != nil {
		s.tasks[i] = previous
		return err
	}
	return s.retryLocked(ctx, i)
}
