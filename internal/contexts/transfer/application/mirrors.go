package application

import (
	"context"
	"net"
	"net/netip"
	"net/url"
	"strconv"

	"golang.org/x/net/idna"
	"path/filepath"
	"skiff/internal/contexts/transfer/domain"
	"slices"
	"strings"
)

func normalizeMirrors(text string, primary string) (string, error) {
	if strings.TrimSpace(text) == "" {
		return "", nil
	}
	seen := map[string]bool{primary: true}
	var sources []string
	for raw := range strings.Lines(text) {
		line := strings.TrimSpace(raw)
		if line == "" || seen[line] {
			continue
		}
		u, e := url.Parse(line)
		if e != nil || u.Hostname() == "" || u.User != nil || u.Scheme != "http" && u.Scheme != "https" || strings.ContainsAny(line, " \t") {
			return "", ErrInvalidMirrors
		}
		seen[line] = true
		sources = append(sources, line)
	}
	return strings.Join(sources, "\n"), nil
}
func sameOrigin(a, b string) bool {
	x, ex := url.Parse(a)
	y, ey := url.Parse(b)
	if ex != nil || ey != nil {
		return false
	}
	origin := HTTPOrigin(x)
	return origin != "" && origin == HTTPOrigin(y)
}

var browserHost = idna.New(idna.MapForLookup(), idna.StrictDomainName(false), idna.BidiRule())

// HTTPOrigin normalizes browser and server URLs before scoping private headers.
func HTTPOrigin(u *url.URL) string {
	if u == nil || u.User != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	host := u.Hostname()
	if ip, err := netip.ParseAddr(host); err == nil {
		host = ip.String()
	} else {
		ascii, err := browserHost.ToASCII(host)
		if err != nil {
			return ""
		}
		host = strings.ToLower(ascii)
	}
	port := u.Port()
	if port != "" {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			return ""
		}
		port = strconv.FormatUint(number, 10)
	} else if u.Scheme == "https" {
		port = "443"
	} else {
		port = "80"
	}
	return u.Scheme + "://" + net.JoinHostPort(host, port)
}

func canFallBackToMirror(failure string) bool {
	switch failure {
	case domain.SourceUnavailable, ResumeUnsupported, domain.SourceChanged,
		string(ErrTooManyRedirects), string(ErrDownloadAuthorization), string(ErrDownloadChecksum), string(ErrDownloadNotFound):
		return true
	default:
		return false
	}
}

type mirrorCandidate struct {
	url, remaining string
	info           SourceInfo
}

func mirrorRequest(r domain.Record, next string) TransferSpec {
	spec := transferSpec(r, false)
	spec.URL = next
	if sameOrigin(r.URL, next) {
		spec.Headers = r.Headers
	} else {
		spec.Headers = ""
	}
	return spec
}

// Keep unavailable alternatives in the queue during an outage. Only switch
// once an alternative responds with metadata for an actual resource.
func (s *Service) reachableMirror(ctx context.Context, r domain.Record) mirrorCandidate {
	urls := strings.Split(r.Mirrors, "\n")
	specs := make([]TransferSpec, len(urls))
	for i, u := range urls {
		specs[i] = mirrorRequest(r, u)
	}
	for i, info := range s.inspectBatch(ctx, specs, false) {
		if info.Resource != "" {
			next := urls[i]
			remaining := slices.Delete(urls, i, i+1)
			return mirrorCandidate{next, strings.Join(remaining, "\n"), info}
		}
	}
	return mirrorCandidate{}
}

func (s *Service) tryMirror(ctx context.Context, r domain.Record) error {
	next, rest, _ := strings.Cut(r.Mirrors, "\n")
	info, _ := s.engine.InspectRequest(ctx, mirrorRequest(r, next), false)
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.tasks, func(t domain.Task) bool { return t.Record() == r })
	if i < 0 {
		return nil
	}
	return s.useMirror(ctx, &s.tasks[i], mirrorCandidate{next, rest, info}, false)
}

// Caller holds the queue lock and has checked the task is still eligible.
func (s *Service) useMirror(ctx context.Context, task *domain.Task, mirror mirrorCandidate, interrupted bool) error {
	r := task.Record()
	info := mirror.info
	previous := *task
	if r.Digest != "" && info.Digest != "" && r.Digest != info.Digest {
		task.SkipMirror(mirror.remaining)
		if err := s.persist(ctx); err != nil {
			*task = previous
			return err
		}
		return nil
	}
	partial, err := s.engine.HasPartial(ctx, r)
	if err != nil {
		return err
	}
	sameContent := r.Digest != "" && r.Digest == info.Digest || r.Version.Resource != "" && r.Version.Resource == info.Resource && r.Version.ETag != "" && r.Version.ETag == info.ETag
	if err := s.engine.Execute(ctx, r.ID, Retry); err != nil {
		return err
	}
	if (partial || r.Completed > 0) && !sameContent {
		name := filepath.Base(r.Name)
		ext := filepath.Ext(name)
		task.RestartAs(strings.TrimSuffix(name, ext) + ".mirror-" + s.nextID() + ext)
	} else if r.OutputName == "" {
		task.SetOutputName(filepath.Base(r.Name))
	}
	if interrupted {
		current := r.MirrorSource
		if current == "" {
			current = r.URL
		}
		mirror.remaining = strings.TrimPrefix(mirror.remaining+"\n"+current, "\n")
	}
	task.UseMirror(mirror.url, mirror.remaining, info.SourceVersion)
	if err := s.persist(ctx); err != nil {
		*task = previous
		return err
	}
	s.forgetNetworkWait(r.ID)
	if err := s.enqueue(ctx, transferSpec(task.Record(), false)); err != nil {
		task.MarkFailure(CodeOf(err), err.Error())
		return s.persist(ctx)
	}
	return nil
}
