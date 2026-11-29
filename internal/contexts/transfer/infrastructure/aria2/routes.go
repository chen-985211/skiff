package aria2

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/domain"
	"strings"
	"sync"
	"time"
)

// aria2 applies custom headers to every redirect. For requests with private
// fields, resolve redirects here and stream the final response back to aria2.
// A managed HTTP transfer also confirms the identity of each data response here.
type downloadRoute struct {
	lifetime context.Context
	cancel   context.CancelFunc
	spec     application.TransferSpec
	pieces   *mediaPieces
}

type downloadRoutes struct {
	mu       sync.Mutex
	server   *http.Server
	base     string
	byID     map[string]string
	byToken  map[string]downloadRoute
	failures map[string]error
}

const redirectLimitQuery = "redirect-limit"

func (g *downloadRoutes) register(s application.TransferSpec, pieces *mediaPieces) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.server == nil {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return "", err
		}
		g.base = "http://" + l.Addr().String()
		g.server = &http.Server{Handler: http.HandlerFunc(g.serve), ReadHeaderTimeout: 5 * time.Second}
		g.byID = make(map[string]string)
		g.failures = make(map[string]error)
		g.byToken = make(map[string]downloadRoute)
		go g.server.Serve(l)
	}
	delete(g.failures, s.ID)
	g.revoke(s.ID)
	token := rand.Text()
	g.byID[s.ID] = token
	lifetime, cancel := context.WithCancel(context.Background())
	g.byToken[token] = downloadRoute{lifetime, cancel, s, pieces}
	return g.base + "/_skiff_transfer/" + token, nil
}
func (g *downloadRoutes) remove(id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.failures, id)
	g.revoke(id)
}

// Caller holds mu. Revoke the private URL independently of its stopped result.
func (g *downloadRoutes) revoke(id string) {
	if route, ok := g.byToken[g.byID[id]]; ok {
		route.cancel()
	}
	delete(g.byToken, g.byID[id])
	delete(g.byID, id)
}
func (g *downloadRoutes) recordFailure(id, token string, failure error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.byID[id] == token {
		g.failures[id] = failure
	}
}

// An unpaused aria2 task reuses this route and its original queue options.
// Pin the first accepted data response before releasing its bytes to the engine.
func (g *downloadRoutes) pinVersion(token string, version domain.SourceVersion) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if route, ok := g.byToken[token]; ok && route.spec.CheckpointResource == "" {
		route.spec.CheckpointResource = version.Resource
		route.spec.Version = version
		g.byToken[token] = route
	}
}

func (g *downloadRoutes) stoppedFailure(id string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.revoke(id)
	return g.failures[id]
}
func (g *downloadRoutes) close() {
	g.mu.Lock()
	server := g.server
	g.mu.Unlock()
	if server != nil {
		server.Close()
	}
}
func applyHeaders(r *http.Request, block string) {
	for line := range strings.Lines(block) {
		k, v, ok := strings.Cut(line, ":")
		if ok {
			r.Header.Add(k, strings.TrimSpace(v))
		}
	}
}
func sourceClient(s application.TransferSpec) *http.Client {
	return &http.Client{Transport: networkTransport{s.Network}, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return application.ErrTooManyRedirects
		}
		origin := application.HTTPOrigin(req.URL)
		for _, prev := range via {
			if origin == "" || application.HTTPOrigin(prev.URL) != origin {
				for line := range strings.Lines(s.Headers) {
					k, _, _ := strings.Cut(line, ":")
					req.Header.Del(k)
				}
				req.Header.Del("Referer")
				break
			}
		}
		return nil
	}}
}
func (g *downloadRoutes) serve(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.URL.Path, "/_skiff_transfer/")
	g.mu.Lock()
	route, ok := g.byToken[token]
	s := route.spec
	g.mu.Unlock()
	if !ok || r.Method != "GET" && r.Method != "HEAD" {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithCancel(route.lifetime)
	defer cancel()
	stop := context.AfterFunc(r.Context(), cancel)
	defer stop()
	r = r.WithContext(ctx)
	if s.Media != nil {
		if err := route.pieces.serve(w, r, s); err != nil {
			var transient *temporarySource
			if r.Context().Err() == nil && (errors.As(err, &transient) || application.CodeOf(err) != application.ErrUnexpected) {
				g.recordFailure(s.ID, token, err)
			}
			panic(http.ErrAbortHandler)
		}
		return
	}
	if r.URL.RawQuery == redirectLimitQuery {
		redirectAtLimit(w, r)
		return
	}
	upstream, err := http.NewRequestWithContext(r.Context(), r.Method, s.URL, nil)
	if err != nil {
		http.Error(w, "invalid source", 400)
		return
	}
	for _, k := range []string{"Range", "If-Range"} {
		if v := r.Header.Get(k); v != "" {
			upstream.Header.Set(k, v)
		}
	}
	upstream.Header.Set("Accept-Encoding", "identity")
	applyHeaders(upstream, s.Headers)
	if key, value, ok := strings.Cut(conditionalHeader(s.Version), ": "); ok {
		upstream.Header.Set(key, value)
	}
	resp, err := sourceClient(s).Do(upstream)
	if err != nil {
		if r.Context().Err() == nil {
			if errors.Is(err, application.ErrTooManyRedirects) {
				redirectAtLimit(w, r)
			} else if connectionInterrupted(err) {
				// Preserve a transport interruption across the loopback hop.
				panic(http.ErrAbortHandler)
			} else {
				http.Error(w, "source unavailable", 502)
			}
		}
		return
	}
	defer resp.Body.Close()
	if wait := sourceBackoff(resp); wait != nil {
		g.recordFailure(s.ID, token, wait)
	}
	if resp.StatusCode == http.StatusPreconditionFailed && s.Version.Verified() {
		g.recordFailure(s.ID, token, domain.ErrorCode(domain.SourceChanged))
	}
	// A redirect may change between the recovery probe and aria2's actual range request.
	if r.Method == http.MethodGet && (resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent) {
		current := fileResponseVersion(resp)
		// A successful conditional GET confirms its validator even when the
		// origin omits it from the response. Bind it only to the final resource.
		if current.Resource == s.Version.Resource {
			if current.ETag == "" && s.Version.ETag != "" && resp.Request.Header.Get("If-Match") == s.Version.ETag {
				current.ETag = s.Version.ETag
				current.ConditionalETag = true
			} else if current.LastModified == "" && resp.Request.Header.Get("If-Unmodified-Since") == s.Version.LastModified {
				current.LastModified = s.Version.LastModified
			}
		}
		var confirmErr error
		if s.ConfirmSource != nil {
			confirmErr = s.ConfirmSource(ctx, current)
		} else if s.CheckpointResource != "" {
			expected := s.Version
			expected.Resource = s.CheckpointResource
			confirmErr = expected.CheckResume(current)
		}
		if confirmErr != nil {
			g.recordFailure(s.ID, token, application.CodeOf(confirmErr))
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		if s.ConfirmSource != nil && s.CheckpointResource == "" {
			g.pinVersion(token, current)
		}
	}
	for _, k := range []string{"Content-Disposition", "Content-Length", "Content-Range", "Content-Type", "Accept-Ranges", "Etag", "Last-Modified", "Content-Encoding", "Retry-After"} {
		if v := resp.Header.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
	if w.Header().Get("Content-Disposition") == "" {
		name := path.Base(resp.Request.URL.Path)
		if name == "." || name == "/" {
			u, _ := url.Parse(s.URL)
			name = u.Hostname()
		}
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	}
	w.WriteHeader(resp.StatusCode)
	if r.Method != "HEAD" {
		if _, err := io.Copy(w, resp.Body); err != nil && r.Context().Err() != context.Canceled {
			panic(http.ErrAbortHandler)
		}
	}
}

func redirectAtLimit(w http.ResponseWriter, r *http.Request) {
	// Skiff handles the remaining redirects locally so aria2 reports its own redirect-limit code.
	w.Header().Set("Location", r.URL.Path+"?"+redirectLimitQuery)
	w.WriteHeader(http.StatusFound)
}
