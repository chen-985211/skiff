package application

import (
	"context"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"skiff/internal/contexts/transfer/domain"
)

const (
	MaxConnectionLimit = domain.MaxConnectionLimit
	sourceProbeTimeout = 3 * time.Second
)

func (s *Service) Add(ctx context.Context, text, directory string) (int, error) {
	result, err := s.AddBatch(ctx, text, directory)
	if err == nil && len(result.Remaining) > 0 {
		err = ErrBatchRemaining
	}
	return result.Added, err
}

type BatchResult struct {
	Added, Duplicates, Invalid, Deferred int
	Remaining                            []string
}

func (s *Service) AddBatch(ctx context.Context, text, directory string) (BatchResult, error) {
	return s.AddBatchWithConnections(ctx, text, directory, 0)
}

func (s *Service) AddBatchWithConnections(ctx context.Context, text, directory string, limit int) (BatchResult, error) {
	return s.AddWithOptions(ctx, text, directory, AddOptions{ConnectionLimit: limit})
}

type AddOptions struct {
	subtitleTaskID  string
	browserID       string
	Network         NetworkSettings `json:",omitzero"`
	Mirrors         string
	Headers         string
	OutputName      string
	ConnectionLimit int
}

// Each selected output keeps its name and media plan even when several
// videos reference the same subtitle URL.
type downloadInput struct {
	sourcePage                      string
	url, name                       string
	stem, group, subtitleFor        string
	subtitleTarget, subtitleOwnerID string
	plan                            *MediaPlan
}

func (s *Service) AddWithOptions(ctx context.Context, text, directory string, opts AddOptions) (BatchResult, error) {
	return s.addWithNames(ctx, text, directory, opts, nil)
}

func validOutputName(name string) bool {
	return filepath.IsLocal(name) && filepath.Base(name) == name && name != "." && !strings.ContainsAny(name, `<>:"/\|?*`+"\x00\r\n")
}

func (s *Service) addWithNames(ctx context.Context, text, directory string, opts AddOptions, filenames map[string]string) (BatchResult, error) {
	if request, ok, err := ImportCurl(text); ok {
		if err != nil {
			return BatchResult{}, err
		}
		text = request.URL
		opts.Headers = strings.TrimSpace(request.Headers + "\n" + opts.Headers)
	}
	batch, err := domain.ParseBatch(text)
	if err != nil {
		return BatchResult{}, err
	}
	result := BatchResult{Duplicates: batch.Duplicates, Invalid: batch.Invalid, Deferred: batch.Deferred, Remaining: batch.Remaining}
	inputs := make([]downloadInput, len(batch.Sources))
	for i, source := range batch.Sources {
		inputs[i] = downloadInput{url: source, name: filenames[source]}
	}
	return s.queueDownloads(ctx, inputs, result, directory, opts)
}

func (s *Service) queueDownloads(ctx context.Context, inputs []downloadInput, result BatchResult, directory string, opts AddOptions) (BatchResult, error) {
	limit := opts.ConnectionLimit
	if limit < 0 || limit > MaxConnectionLimit {
		return BatchResult{}, ErrConnectionLimit
	}
	name := strings.TrimSpace(opts.OutputName)
	if name != "" && (len(inputs) != 1 || len(result.Remaining) > 0 || !validOutputName(name)) {
		return BatchResult{}, ErrInvalidOutputName
	}
	directory = filepath.Clean(strings.TrimSpace(directory))
	if !filepath.IsAbs(directory) {
		return BatchResult{}, ErrInvalidDirectory
	}
	if len(inputs) == 0 {
		return result, nil
	}
	if opts.Mirrors != "" && (len(inputs) != 1 || len(result.Remaining) > 0 || strings.HasPrefix(inputs[0].url, "ftp://")) {
		return BatchResult{}, ErrSingleMirrorTask
	}
	mirrors, err := normalizeMirrors(opts.Mirrors, inputs[0].url)
	if err != nil {
		return BatchResult{}, err
	}
	headers, err := domain.NormalizeHeaders(opts.Headers)
	if err != nil {
		return BatchResult{}, err
	}
	s.mu.Lock()
	disk := s.preferences.Disk
	network := s.effectiveNetwork(opts.Network)
	s.mu.Unlock()
	if err := network.Validate(); err != nil {
		return BatchResult{}, err
	}
	requests := make([]TransferSpec, len(inputs))
	origin := ""
	for i, input := range inputs {
		if headers != "" {
			u, _ := url.Parse(input.url)
			current := HTTPOrigin(u)
			if current == "" || origin != "" && current != origin {
				return BatchResult{}, ErrMixedHeaderOrigins
			}
			origin = current
		}
		requests[i] = TransferSpec{Media: input.plan, Network: network, URL: input.url, Headers: headers, Disk: disk}
	}
	probeCtx, cancelProbe := context.WithTimeout(ctx, sourceProbeTimeout)
	defer cancelProbe()
	sources := make([]SourceInfo, len(requests))
	inspected := make([]bool, len(requests))
	skipQueuedSources := opts.browserID == "" && opts.subtitleTaskID == ""
	var pending map[string][]domain.Record
	for {
		s.mu.Lock()
		if err := ctx.Err(); err != nil {
			s.mu.Unlock()
			return BatchResult{}, err
		}
		pending = s.queuedByURL(directory)
		var batch []TransferSpec
		var positions []int
		for i, request := range requests {
			if inspected[i] || request.Media != nil {
				continue
			}
			if skipQueuedSources && inputs[i].group == "" && len(pending[request.URL]) > 0 && IsAttachmentPageURL(request.URL) {
				continue
			}
			batch = append(batch, request)
			positions = append(positions, i)
		}
		if len(batch) == 0 {
			break
		}
		s.mu.Unlock()
		// A skipped duplicate can become eligible while another source is inspected.
		// Recheck under the queue lock and share one deadline across all probes.
		for i, source := range s.inspectBatch(probeCtx, batch, limit != 1) {
			position := positions[i]
			sources[position], inspected[position] = source, true
		}
	}
	defer s.mu.Unlock()
	cancelProbe()
	if opts.browserID != "" {
		if result, found, err := s.browserReplay(ctx, opts.browserID, inputs[0].url, directory); found {
			return result, err
		}
	}
	if opts.subtitleTaskID != "" {
		if err := s.bindRecoveredSubtitles(opts.subtitleTaskID, inputs); err != nil {
			return BatchResult{}, err
		}
	}
	queuedVideoNames := make(map[string]string)
	for source, queued := range pending {
		for _, r := range queued {
			if r.PageMedia && r.SubtitleFor == "" && r.OutputName != "" {
				queuedVideoNames[source] = r.OutputName
			}
		}
	}
	oldTasks, oldDir := slices.Clone(s.tasks), s.directory
	var candidates []OutputCandidate
	var queuedRetryAt []time.Time
	for i, input := range inputs {
		task := domain.NewTask("", input.url, directory)
		ownerName := queuedVideoNames[input.subtitleFor]
		if ownerName != "" && opts.subtitleTaskID == "" {
			input.matchQueuedVideo(ownerName)
		}
		if input.duplicate(pending[task.Record().URL], ownerName != "") {
			result.Duplicates++
			continue
		}
		task = domain.NewTask(s.nextID(), input.url, directory)
		if input.group != "" {
			task.SetMedia(input.plan, input.subtitleFor)
			if input.subtitleOwnerID != "" {
				task.BindSubtitle(input.subtitleOwnerID, strings.TrimPrefix(input.name, input.stem))
			} else if input.subtitleFor != "" && opts.subtitleTaskID == "" {
				for _, owner := range slices.Backward(pending[input.subtitleFor]) {
					if owner.PageMedia && owner.SubtitleFor == "" {
						task.BindSubtitle(owner.ID, strings.TrimPrefix(input.name, input.stem))
						break
					}
				}
			}
			if input.plan == nil && input.sourcePage != "" {
				task.SetMediaPage(input.sourcePage)
			}
			if input.subtitleTarget != "" {
				task.SetSubtitleTarget(input.subtitleTarget)
			}
		}
		task.SetBrowserRequestID(opts.browserID)
		task.SetMirrors(mirrors, sources[i].Digest)
		task.SetNetwork(network)
		task.SetDisk(disk)
		task.SetHeaders(headers)
		if name != "" {
			task.SetOutputName(name)
		} else if input.name != "" {
			task.SetOutputName(input.name)
		}
		r := task.Record()
		pending[r.URL] = append(pending[r.URL], r)
		name := r.OutputName
		if name == "" {
			name = sources[i].Filename
		}
		if name == "" {
			name = task.Record().Name
		}
		candidates = append(candidates, OutputCandidate{ID: r.ID, Name: name, Group: input.group, Stem: input.stem})
		task.SetVersion(sources[i].SourceVersion)
		task.PlanConnections(limit, sources[i].RangeBytes)
		queuedRetryAt = append(queuedRetryAt, sources[i].RetryAt)
		s.tasks = append(s.tasks, task)
	}
	result.Added = len(s.tasks) - len(oldTasks)
	if result.Added == 0 {
		return result, nil
	}
	if inputs[0].group != "" {
		for _, t := range oldTasks {
			r := t.Record()
			if queuedInDirectory(r.Status, r.Directory, directory) {
				candidates = append(candidates, OutputCandidate{Name: r.Name})
			}
		}
	}
	protected, err := s.engine.ProtectCheckpoints(ctx, directory, candidates)
	if err != nil {
		s.tasks = oldTasks
		return BatchResult{}, err
	}
	for i := len(oldTasks); i < len(s.tasks); i++ {
		if name, ok := protected[s.tasks[i].Record().ID]; ok {
			s.tasks[i].SetOutputName(name)
		}
	}
	recent := s.preferences.RecentDirectories
	s.preferences.RecentDirectories = [5]string{directory}
	at := 1
	for _, path := range recent {
		if path != "" && path != directory && at < len(recent) {
			s.preferences.RecentDirectories[at] = path
			at++
		}
	}
	s.directory = directory
	// The persistent intent precedes the external effect, so a crash can be reconciled.
	if err := s.persist(ctx); err != nil {
		s.preferences.RecentDirectories = recent
		s.tasks, s.directory = oldTasks, oldDir
		return BatchResult{}, err
	}
	var failures []error
	for i, retryAt := range queuedRetryAt {
		task := &s.tasks[len(oldTasks)+i]
		spec := transferSpec(task.Record(), false)
		if retryAt.After(time.Now()) {
			task.Mark(domain.WaitingNetwork, "")
			s.scheduleNetworkRecovery(spec, retryAt)
			continue
		}
		if err := s.enqueue(ctx, spec); err != nil {
			task.MarkFailure(CodeOf(err), err.Error())
			task.SetBrowserEnqueueFailed(opts.browserID != "")
			failures = append(failures, err)
		}
	}
	if err := s.persist(ctx); err != nil {
		failures = append(failures, err)
	}
	return result, joinOperationFailures(failures)
}

// Caller holds the queue lock.
func (s *Service) queuedByURL(directory string) map[string][]domain.Record {
	pending := make(map[string][]domain.Record)
	for _, task := range s.tasks {
		r := task.Record()
		if queuedInDirectory(r.Status, r.Directory, directory) {
			pending[r.URL] = append(pending[r.URL], r)
		}
	}
	return pending
}

// Bound metadata latency for an entire paste. Sources that do not answer HEAD
// can still download; their partial files require an explicit fresh start.
func (s *Service) inspectBatch(ctx context.Context, sources []TransferSpec, ranges bool) []SourceInfo {
	ctx, cancel := context.WithTimeout(ctx, sourceProbeTimeout)
	defer cancel()
	versions := make([]SourceInfo, len(sources))
	jobs := make(chan int, len(sources))
	for i := range sources {
		jobs <- i
	}
	close(jobs)
	var workers sync.WaitGroup
	for range min(8, len(sources)) {
		workers.Go(func() {
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				if sources[i].Media != nil {
					continue
				}
				versions[i], _ = s.engine.InspectRequest(ctx, sources[i], ranges)
			}
		})
	}
	workers.Wait()
	return versions
}

func ImportHeaders(text string) (string, error) { return domain.NormalizeHeaders(text) }
