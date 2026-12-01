package application

import (
	"context"
	"errors"
	"path/filepath"
	"skiff/internal/contexts/transfer/domain"
	"slices"
	"strings"
	"sync"
	"time"
)

type Command = domain.Command

const (
	Prioritize        = domain.Prioritize
	ResumeUnsupported = domain.ResumeUnsupported
	Pause             = domain.Pause
	Resume            = domain.Resume
	Retry             = domain.Retry
	Restart           = domain.Restart
	Remove            = domain.Remove
)

type SourceInfo struct {
	Digest string
	domain.SourceVersion
	Filename   string
	RangeBytes int64
	RetryAt    time.Time
}

type NetworkSettings = domain.NetworkSettings
type DiskSettings = domain.DiskSettings
type SeedPolicy = domain.SeedPolicy
type TransferSpec struct {
	LegacyVideoPath            string                                            `json:",omitempty"`
	DirectVideo                bool                                              `json:",omitempty"`
	DirectAttempt              string                                            `json:",omitempty"`
	SubtitleSuffixes           []string                                          `json:",omitempty"`
	SubtitleOwnerID            string                                            `json:",omitempty"`
	ConfirmSource              func(context.Context, domain.SourceVersion) error `json:"-"`
	CheckpointResource         string
	PageMedia                  bool
	Media                      *MediaPlan
	Seed                       SeedPolicy
	PeerLimit                  int
	BT                         BTSettings
	Trackers                   string
	TorrentHash, SelectedFiles string
	Network                    NetworkSettings `json:",omitzero"`
	DownloadLimit              int64           `json:",omitempty"`
	Digest                     string
	Disk                       DiskSettings
	Headers                    string
	FTPUser, FTPPassword       string
	ConnectionLimit            int
	Version                    domain.SourceVersion
	ID, URL, Directory         string
	OutputName                 string
	Paused                     bool
}
type Observation struct {
	ProgressKnown                 bool
	RetryAt                       time.Time
	MergeProgress                 float64
	Merging                       bool
	Seeding                       bool
	DirectHTTP, LocalRoute        bool
	HTTPRejected                  bool
	NetworkInterrupted            bool
	AwaitingVideoName             bool
	NextInQueue                   bool
	Connections                   int
	ID, Status, Name, Path, Error string
	Failure                       string
	Total, Completed, Speed       int64
}
type OutputCandidate struct{ ID, Name, Group, Stem string }

type ResumeProbe struct {
	Ready   bool
	RetryAt time.Time
}

type Engine interface {
	SetDownloadLimit(context.Context, string, int64) error
	ProtectCheckpoints(context.Context, string, []OutputCandidate) (map[string]string, error)
	SetConcurrency(context.Context, int) error
	// ProbeResume supplies the next eligible probe time for temporary outages and an error for definitive refusals.
	ProbeResume(ctx context.Context, spec TransferSpec, completed, total int64) (ResumeProbe, error)
	HasPartial(context.Context, domain.Record) (bool, error)
	InspectRequest(context.Context, TransferSpec, bool) (SourceInfo, error)
	Enqueue(context.Context, TransferSpec) error
	Execute(context.Context, string, Command) error
	Observe(context.Context) ([]Observation, error)
}
type State struct {
	RecentLinks     RecentLinks      `json:",omitzero"`
	BTSubscriptions []BTSubscription `json:",omitempty"`
	Preferences     Preferences
	Version         int
	Directory       string
	Tasks           []domain.Record
}
type Repository interface {
	Load(context.Context) (State, error)
	Save(context.Context, State) error
}
type TaskDTO struct {
	VideoRecovery                                 VideoRecovery `json:"-"`
	Merging                                       bool
	Seeding                                       bool
	PeerLimit                                     int
	TorrentHash                                   string
	DownloadLimit                                 int64 `json:",omitempty"`
	MirrorSource                                  string
	NeedsFTPLogin                                 bool
	CanPrioritize, NextInQueue                    bool
	Connections, ConnectionLimit                  int
	ID, URL, Name, Directory, Path, Status, Error string
	Failure                                       string
	Total, Completed, Speed                       int64
	Progress                                      float64
	CanPause, CanResume, CanRetry                 bool
	CanRestart                                    bool
}
type Snapshot struct {
	RecentLinks     RecentLinks
	BTSubscriptions []BTSubscription
	Preferences     Preferences
	Tasks           []TaskDTO
	Directory       string
	Speed           int64
	Active          int
}

// Service is the single serialized entry point for download intent and progress.
// Call it from workers, never from the UI thread.
type Service struct {
	recentLinks        RecentLinks
	recheckMedia       map[string]bool
	completedMedia     map[string]error
	probeCount         int
	networkWait        map[string]*networkWait
	sourceRetryAt      map[string]map[string]time.Time
	readAttachments    AttachmentReader
	readVideos         VideoReader
	subscriptions      map[string]BTSubscription
	subscriptionMu     sync.Mutex
	concurrencyPending bool
	preferences        Preferences
	mu                 sync.Mutex
	engine             Engine
	repo               Repository
	directory          string
	nextID             func() string
	tasks              []domain.Task
	dirty              bool
	lastSave           time.Time
}

type ServiceOption func(*Service)

func New(engine Engine, repo Repository, directory string, nextID func() string, options ...ServiceOption) *Service {
	s := &Service{recheckMedia: make(map[string]bool), completedMedia: make(map[string]error), engine: engine, repo: repo, directory: directory, nextID: nextID, networkWait: make(map[string]*networkWait), sourceRetryAt: make(map[string]map[string]time.Time)}
	for _, option := range options {
		option(s)
	}
	return s
}
func transferSpec(r domain.Record, paused bool) TransferSpec {
	name := r.OutputName
	if r.Path != "" && filepath.Clean(filepath.Dir(r.Path)) == filepath.Clean(r.Directory) {
		name = filepath.Base(r.Path)
	}
	source, headers := r.URL, r.Headers
	digest := ""
	if r.MirrorSource != "" {
		source = r.MirrorSource
		digest = r.Digest
		if !sameOrigin(r.URL, source) {
			headers = ""
		}
	}
	checkpointResource := ""
	version := r.Version
	if r.Completed > 0 && r.Media == nil && r.TorrentHash == "" {
		checkpointResource = version.Resource
		// Older confirmed checkpoints store the full length only in the engine observation.
		if r.SourceConfirmed && version.Length == 0 {
			version.Length = r.Total
		}
	}
	attempt := r.SubtitleAttempt
	legacyPath := ""
	if r.DirectVideo() {
		attempt = r.OutputName
		if !r.PrivateVideo && r.SourceConfirmed && r.Digest != "" && r.Path != "" && filepath.Clean(filepath.Dir(r.Path)) == filepath.Clean(r.Directory) {
			legacyPath = r.Path
			digest = r.Digest
		}
	}
	return TransferSpec{LegacyVideoPath: legacyPath, DirectVideo: r.DirectVideo(), DirectAttempt: attempt, SubtitleOwnerID: r.SubtitleOwnerID, CheckpointResource: checkpointResource, PageMedia: r.PageMedia, Media: r.Media, Seed: r.Seed, PeerLimit: r.PeerLimit, TorrentHash: r.TorrentHash, SelectedFiles: r.SelectedFiles, Network: r.Network, DownloadLimit: r.DownloadLimit, Digest: digest, Disk: r.Disk, Headers: headers, FTPUser: r.FTPUser, FTPPassword: r.FTPPassword, ID: r.ID, URL: source, Directory: r.Directory, OutputName: name, Version: version, ConnectionLimit: r.ConnectionLimit, Paused: paused}
}
func (s *Service) Open(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, err := s.repo.Load(ctx)
	if err != nil {
		return err
	}
	s.preferences = state.Preferences
	s.subscriptions = make(map[string]BTSubscription)
	for _, sub := range state.BTSubscriptions {
		if sub.Error != "" && sub.Failure == "" {
			sub.Failure = ErrUnexpected
		}
		sub.Error = ""
		s.subscriptions[sub.URL] = sub
	}
	if s.preferences.Concurrency < 1 || s.preferences.Concurrency > MaxConcurrency {
		s.preferences.Concurrency = DefaultConcurrency
	}
	if err := s.engine.SetDownloadLimit(ctx, "", s.preferences.DownloadLimit); err != nil {
		return err
	}
	s.concurrencyPending = true
	if err := s.applyConcurrency(ctx); err != nil {
		return err
	}
	if !s.preferences.Theme.valid() {
		s.preferences.Theme = ThemeSystem
	}
	if state.Directory != "" {
		s.directory = state.Directory
	}
	s.recentLinks = state.RecentLinks
	s.tasks = nil
	clear(s.completedMedia)
	clear(s.recheckMedia)
	for id := range s.networkWait {
		s.forgetNetworkWait(id)
	}
	clear(s.sourceRetryAt)
	for _, record := range state.Tasks {
		task := domain.Restore(record)
		if state.RecentLinks[0].URL == "" {
			s.recentLinks.remember(record, task.Record().Name)
		}
		if record.Status == domain.Complete && record.HasMediaCache() && !record.RemovalPending {
			var pending bool
			var err error
			if verifier, ok := s.engine.(interface{ NeedsMediaConfirmation(string) (bool, error) }); ok {
				pending, err = verifier.NeedsMediaConfirmation(record.ID)
			}
			switch {
			case err != nil:
				task.MarkFailure(ErrDirectoryUnavailable, err.Error())
			case pending:
				task.Mark(domain.Paused, "")
			default:
				s.completedMedia[record.ID] = nil
			}
		}
		s.tasks = append(s.tasks, task)
	}
	observations, err := s.engine.Observe(ctx)
	if err != nil {
		return err
	}
	found := map[string]Observation{}
	for _, o := range observations {
		found[o.ID] = o
	}
	// A durable removal may have been interrupted after the engine stopped or
	// the private cache was freed. Complete it before reconciling live transfers.
	for i := len(s.tasks) - 1; i >= 0; i-- {
		if s.tasks[i].Record().RemovalPending {
			if err := s.removeTask(ctx, i); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				s.tasks[i].MarkFailure(CodeOf(err), err.Error())
			}
		}
	}
	for i := range s.tasks {
		task := &s.tasks[i]
		r := task.Record()
		if r.RemovalPending {
			continue
		}
		if r.Status == domain.Complete || r.Status == domain.Failed {
			// A force-saved aria2 session can resurrect terminal history as
			// paused transfers. Remove only that runtime copy, never its files.
			if _, exists := found[r.ID]; exists {
				if err := s.engine.Execute(ctx, r.ID, Remove); err != nil {
					return err
				}
			}
			continue
		}
		if o, ok := found[r.ID]; ok && (r.HasMediaCache() || r.Headers != "" || o.LocalRoute || o.DirectHTTP && r.TorrentHash == "" || r.Status == domain.WaitingNetwork) {
			// Recreate expired loopback routes and interrupted transfers in the paused startup queue.
			if err := s.engine.Execute(ctx, r.ID, Remove); err != nil {
				return err
			}
			delete(found, r.ID)
		}
		if r.Status == domain.Paused && r.DetachedPause {
			continue
		}
		if o, ok := found[r.ID]; ok {
			if o.Status != "complete" && o.Status != "error" {
				if err := s.engine.SetDownloadLimit(ctx, r.ID, r.DownloadLimit); err != nil {
					return err
				}
			}
			s.apply(task, o)
			if task.Allows(domain.Pause) {
				if err := s.engine.Execute(ctx, r.ID, Pause); err != nil {
					return err
				}
				task.Mark(domain.Paused, "")
			}
		} else {
			err := s.enqueue(ctx, transferSpec(r, true))
			if err != nil {
				task.MarkFailure(CodeOf(err), err.Error())
			} else {
				task.Mark(domain.Paused, "")
			}
		}
	}
	if err := s.persist(ctx); err != nil {
		return err
	}
	s.releaseCompletedMedia()
	return nil
}
func (s *Service) Execute(ctx context.Context, id string, command Command) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	index := slices.IndexFunc(s.tasks, func(t domain.Task) bool { return t.Record().ID == id })
	if index < 0 {
		return ErrTaskNotFound
	}
	return s.execute(ctx, index, command)
}

// SetPaused applies a queue action to the given task IDs. Refreshes and other
// commands are serialized with the batch. Tasks that changed state before
// the action arrived are rechecked against the aggregate's current rules.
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
	for i := range s.tasks {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		record := s.tasks[i].Record()
		if _, ok := selected[record.ID]; !ok || !s.tasks[i].Allows(command) {
			continue
		}
		if err := s.execute(ctx, i, command); err != nil {
			failures = append(failures, &TaskActionError{TaskName: record.Name, Cause: err})
		}
	}
	return errors.Join(failures...)
}

// execute requires s.mu and persists each accepted change before returning.
func (s *Service) execute(ctx context.Context, index int, command Command) error {
	task := &s.tasks[index]
	if !task.Allows(command) {
		return ErrCommandUnavailable
	}
	r := task.Record()
	id := r.ID
	if r.Status == domain.WaitingNetwork && command == Pause {
		s.forgetNetworkWait(id)
		task.PauseDetached()
		return s.persist(ctx)
	}
	if command == Resume && r.DetachedPause {
		if err := s.enqueue(ctx, transferSpec(r, false)); err != nil {
			return err
		}
		task.Mark(domain.Waiting, "")
		return s.persist(ctx)
	}
	if command == Remove {
		return s.removeTask(ctx, index)
	}
	if command == Prioritize {
		return s.engine.Execute(ctx, id, Prioritize)
	}
	// A paused task already owns an aria2 checkpoint. Resume it in place.
	// A failed task with no bytes can adopt the source's current version on retry.
	if command == Retry && r.Media == nil && r.TorrentHash == "" && r.Completed == 0 {
		partial, err := s.engine.HasPartial(ctx, r)
		if err != nil {
			return err
		}
		if !partial {
			info, _ := s.engine.InspectRequest(ctx, transferSpec(r, false), r.RequestedConnections != 1)
			previous := *task
			task.SetVersion(info.SourceVersion)
			task.PlanConnections(r.RequestedConnections, info.RangeBytes)
			if err := s.persist(ctx); err != nil {
				*task = previous
				return err
			}
		}
	}
	if command == Restart {
		previous := *task
		name := filepath.Base(r.Name)
		ext := filepath.Ext(name)
		outputName := strings.TrimSuffix(name, ext) + ".restart-" + s.nextID() + ext
		version, _ := s.engine.InspectRequest(ctx, transferSpec(r, false), false)
		task.RestartAs(outputName)
		task.SetVersion(version.SourceVersion)
		// Commit the new target before any external effect. The previous partial
		// file and its control file are never removed or overwritten.
		if err := s.persist(ctx); err != nil {
			*task = previous
			return err
		}
		if err := s.engine.Execute(ctx, id, Restart); err != nil {
			task.MarkFailure(CodeOf(err), err.Error())
			_ = s.persist(ctx)
			return err
		}
		if err := s.enqueue(ctx, transferSpec(task.Record(), false)); err != nil {
			task.MarkFailure(CodeOf(err), err.Error())
			_ = s.persist(ctx)
			return err
		}
	} else if command == Retry {
		if err := s.engine.Execute(ctx, id, Retry); err != nil {
			return err
		}
		if err := s.enqueue(ctx, transferSpec(task.Record(), false)); err != nil {
			task.MarkFailure(CodeOf(err), err.Error())
			_ = s.persist(ctx)
			return err
		}
		task.SetBrowserEnqueueFailed(false)
		task.Mark(domain.Waiting, "")
	} else {
		if err := s.engine.Execute(ctx, id, command); err != nil {
			return err
		}
		switch command {
		case Pause:
			task.Mark(domain.Paused, "")
		case Resume:
			task.Mark(domain.Waiting, "")
		}
	}
	return s.persist(ctx)
}

// Keep the record addressable until both the private cache and durable queue
// have been updated. Removing an already-stopped engine entry is idempotent.
func (s *Service) removeTask(ctx context.Context, index int) error {
	if r := s.tasks[index].Record(); r.PageMedia && r.Status == domain.Complete && r.SubtitleFor == "" {
		s.bindSubtitleNames()
	}
	task := s.tasks[index]
	r := task.Record()
	if r.HasMediaCache() && !r.RemovalPending {
		s.tasks[index].BeginRemoval()
		if err := s.persist(ctx); err != nil {
			s.tasks[index] = task
			return err
		}
		task = s.tasks[index]
	}
	if task.Record().RemovalPending {
		s.forgetNetworkWait(r.ID)
	}
	if err := s.engine.Execute(ctx, r.ID, Remove); err != nil {
		if task.Record().RemovalPending {
			s.tasks[index].MarkFailure(CodeOf(err), err.Error())
			return errors.Join(err, s.persist(ctx))
		}
		return err
	}
	s.forgetNetworkWait(r.ID)
	if r.HasMediaCache() {
		if cache, ok := s.engine.(interface{ DiscardMedia(string) error }); ok {
			if err := cache.DiscardMedia(r.ID); err != nil {
				s.tasks[index].MarkFailure(ErrDirectoryUnavailable, err.Error())
				return errors.Join(Wrap(ErrDirectoryUnavailable, err), s.persist(ctx))
			}
		}
	}
	s.tasks = slices.Delete(s.tasks, index, index+1)
	if err := s.persist(ctx); err != nil {
		if task.Record().RemovalPending || r.Status != domain.Complete && r.Status != domain.Failed {
			task.MarkFailure(ErrSaveQueue, err.Error())
		}
		s.tasks = slices.Insert(s.tasks, index, task)
		return err
	}
	if r.SubtitleOwnerID != "" {
		s.updateSubtitleSuffixes(r.SubtitleOwnerID, r.Directory)
	}
	delete(s.completedMedia, r.ID)
	delete(s.recheckMedia, r.ID)
	delete(s.sourceRetryAt, r.ID)
	return nil
}

func (s *Service) apply(task *domain.Task, o Observation) {
	before := task.Record()
	if task.Record().TorrentHash != "" {
		o.Name, o.Path = "", ""
	}
	task.Observe(domain.Observation{ProgressKnown: o.ProgressKnown, MergeProgress: o.MergeProgress, Merging: o.Merging, Seeding: o.Seeding, AwaitingVideoName: o.AwaitingVideoName, NextInQueue: o.NextInQueue, Connections: o.Connections, Status: domain.Status(o.Status), Name: o.Name, Path: o.Path, Error: o.Error, Failure: o.Failure, Total: o.Total, Completed: o.Completed, Speed: o.Speed})
	if after := task.Record(); after.Name != before.Name {
		for i, link := range s.recentLinks {
			if link.TaskID == after.ID {
				s.recentLinks[i].Name = after.Name
				break
			}
		}
	}
}
func (s *Service) Refresh(ctx context.Context) error {
	if err := s.RefreshTransfers(ctx); err != nil {
		return err
	}
	return s.RecoverNetwork(ctx)
}

// RefreshTransfers updates the queue independently of potentially slow recovery probes.
func (s *Service) RefreshTransfers(ctx context.Context) error {
	s.mu.Lock()
	rejected, err := s.refresh(ctx)
	var fallbacks []domain.Record
	for _, t := range s.tasks {
		r := t.Record()
		if r.Mirrors != "" && r.Status == domain.Failed && canFallBackToMirror(r.Failure) {
			fallbacks = append(fallbacks, r)
		}
	}
	s.mu.Unlock()
	if err == nil {
		for _, r := range fallbacks {
			if err := s.tryMirror(ctx, r); err != nil {
				return err
			}
		}
	}
	if err != nil || len(rejected) == 0 {
		return err
	}
	// aria2 can collapse a conditional HTTP rejection to "No URI available".
	// Diagnose only failed transfers, outside the queue lock.
	urls := make([]TransferSpec, len(rejected))
	for i, r := range rejected {
		urls[i] = transferSpec(r, false)
	}
	sources := s.inspectBatch(ctx, urls, false)
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for i, r := range rejected {
		if !r.Version.Changed(sources[i].SourceVersion) {
			continue
		}
		for j := range s.tasks {
			if s.tasks[j].Record() == r {
				s.tasks[j].MarkSourceChanged()
				changed = true
				break
			}
		}
	}
	if changed {
		return s.persist(ctx)
	}
	return nil
}

func (s *Service) refresh(ctx context.Context) ([]domain.Record, error) {
	if err := s.applyConcurrency(ctx); err != nil {
		return nil, err
	}
	if checker, ok := s.engine.(interface{ RecheckMedia(string) }); ok {
		for id := range s.recheckMedia {
			checker.RecheckMedia(id)
		}
	}
	clear(s.recheckMedia)
	s.bindSubtitleNames()
	observations, err := s.engine.Observe(ctx)
	if err != nil {
		return nil, err
	}
	byID := map[string]Observation{}
	for _, o := range observations {
		byID[o.ID] = o
	}
	var rejected []domain.Record
	previousMedia := make(map[int]domain.Task)
	transition := false
	for i := range s.tasks {
		if o, ok := byID[s.tasks[i].Record().ID]; ok {
			beforeTask := s.tasks[i]
			before := beforeTask.Record()
			if before.RemovalPending || before.Status == domain.Failed && s.tasks[i].ResumeBlocked() {
				continue
			}
			if o.NetworkInterrupted && o.Status == "error" && (before.Status == domain.Active || before.Status == domain.Waiting) &&
				(strings.HasPrefix(before.URL, "http://") || strings.HasPrefix(before.URL, "https://")) && before.TorrentHash == "" {
				// Remove the stopped RPC result only. The data and control file belong to the task.
				if err := s.engine.Execute(ctx, before.ID, Remove); err != nil {
					return nil, err
				}
				o.Status, o.Error, o.Failure = string(domain.WaitingNetwork), "", ""
				s.scheduleNetworkRecovery(transferSpec(before, false), o.RetryAt)
			}
			s.apply(&s.tasks[i], o)
			after := s.tasks[i].Record()
			if after.Status == domain.Complete {
				delete(s.sourceRetryAt, after.ID)
			}
			if after.HasMediaCache() && after.Status == domain.Complete && before.Status != domain.Complete {
				s.completedMedia[after.ID] = nil
				previousMedia[i] = beforeTask
			}
			if o.HTTPRejected && before.Status != domain.Failed && after.Status == domain.Failed && after.Completed > 0 && after.Version.Verified() {
				rejected = append(rejected, after)
			}
			s.dirty = s.dirty || before != after
			transition = transition || before.Status != after.Status
		}
	}
	if s.dirty && (transition || len(previousMedia) > 0 || time.Since(s.lastSave) > 3*time.Second) {
		if err := s.persist(ctx); err != nil {
			// Other commands may save the queue before the next poll. Restore the
			// last unconfirmed records and verify their public files on that poll.
			for i, previous := range previousMedia {
				s.tasks[i] = previous
				id := previous.Record().ID
				delete(s.completedMedia, id)
				s.recheckMedia[id] = true
			}
			return rejected, err
		}
	}
	s.releaseCompletedMedia()
	return rejected, nil
}

// A cleanup failure can be retried without rolling back a successful queue save.
func (s *Service) releaseCompletedMedia() {
	cleaner, ok := s.engine.(interface{ AcknowledgeMedia(string) error })
	if !ok {
		clear(s.completedMedia)
		return
	}
	for id := range s.completedMedia {
		if err := cleaner.AcknowledgeMedia(id); err != nil {
			s.completedMedia[id] = Wrap(ErrMediaCacheCleanup, err)
		} else {
			delete(s.completedMedia, id)
		}
	}
}

// Caller holds s.mu.
func (s *Service) downloadDirectory() string {
	if s.preferences.DefaultDirectory != "" {
		return s.preferences.DefaultDirectory
	}
	return s.directory
}
func (s *Service) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	directory := s.downloadDirectory()
	snap := Snapshot{RecentLinks: s.recentLinks, BTSubscriptions: s.btSources(), Directory: directory, Preferences: s.preferences}
	for _, task := range s.tasks {
		r := task.Record()
		dto := TaskDTO{VideoRecovery: s.videoRecovery(task), Merging: task.Merging(), Seeding: task.Seeding(), PeerLimit: r.PeerLimit, TorrentHash: r.TorrentHash, DownloadLimit: r.DownloadLimit, MirrorSource: r.MirrorSource, NeedsFTPLogin: r.Failure == domain.FTPLoginRequired, CanPrioritize: task.Allows(Prioritize), NextInQueue: task.NextInQueue(), Connections: task.Connections(), ConnectionLimit: r.ConnectionLimit, ID: r.ID, URL: r.URL, Name: r.Name, Directory: r.Directory, Path: r.Path, Status: string(r.Status), Error: r.Error, Failure: r.Failure, Total: r.Total, Completed: r.Completed, Speed: r.Speed, Progress: task.Progress(), CanPause: task.Allows(Pause), CanResume: task.Allows(Resume), CanRetry: task.Allows(Retry), CanRestart: task.Allows(Restart)}
		if cleanup := s.completedMedia[r.ID]; cleanup != nil && r.Status == domain.Complete {
			dto.Failure, dto.Error = string(ErrMediaCacheCleanup), cleanup.Error()
		}
		snap.Tasks = append(snap.Tasks, dto)
		if r.Status == domain.Active {
			snap.Active++
			snap.Speed += r.Speed
		}
	}
	return snap
}
func (s *Service) persist(ctx context.Context) error {
	state := State{RecentLinks: s.recentLinks, BTSubscriptions: s.btSources(), Version: 1, Directory: s.directory, Preferences: s.preferences}
	for _, task := range s.tasks {
		r := task.Record()
		r.Speed = 0
		state.Tasks = append(state.Tasks, r)
	}
	if err := s.repo.Save(ctx, state); err != nil {
		s.dirty = true
		return Wrap(ErrSaveQueue, err)
	}
	s.dirty = false
	s.lastSave = time.Now()
	return nil
}
func (s *Service) Flush(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Collect the last local engine update before shutdown, with time left to
	// save the known queue even when aria2 no longer answers.
	poll, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, err := s.refresh(poll)
	return errors.Join(err, s.persist(ctx))
}

func (s *Service) RetryFTP(ctx context.Context, id, user, password string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.tasks, func(t domain.Task) bool { return t.Record().ID == id })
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
	return s.execute(ctx, i, Retry)
}
