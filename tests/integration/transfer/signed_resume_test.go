//go:build integration

package transfer_test

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"skiff/internal/contexts/transfer/application"
)

type signedRelease struct {
	change                   string
	first, second            []byte
	rotated, fresh           atomic.Bool
	prefix, repeated, ranged atomic.Int64
}

func newSignedRelease(change string) *signedRelease {
	data := make([]byte, 4<<20)
	for i := range data {
		data[i] = byte(i*31 + i/509 + i/(1<<16))
	}
	s := &signedRelease{change: change, first: data, second: data}
	switch change {
	case "length":
		s.second = data[:len(data)-1]
	case "etag":
		s.second = bytes.Repeat([]byte{'v'}, len(data))
	}
	return s
}

func (s *signedRelease) redirectTo(store string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		path, version, signature := "/archive.bin", "1", "first"
		if s.rotated.Load() {
			signature = "second"
			switch s.change {
			case "path":
				path = "/another.bin"
			case "versionId":
				version = "2"
			}
		}
		http.Redirect(w, r, store+path+"?versionId="+version+"&X-Amz-Signature="+signature, http.StatusFound)
	}
}

func (s *signedRelease) serveObject(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("ETag", `"release-1"`)
	payload := s.first
	if r.URL.Query().Get("X-Amz-Signature") == "second" {
		payload = s.second
		span := r.Header.Get("Range")
		var start, end int64
		n, _ := fmt.Sscanf(span, "bytes=%d-%d", &start, &end)
		probe := n == 2 && start == end
		// Simulate an origin ignoring If-Match. Check the response itself.
		r.Header.Del("If-Match")
		if s.change == "etag" {
			w.Header().Set("ETag", `"release-2"`)
		} else if s.change == "missing" || s.change == "after-probe" && !probe {
			w.Header().Del("ETag")
		}
		if !s.fresh.Load() && r.Method == http.MethodGet {
			var sent atomic.Int64
			w = countingWriter{w, &sent}
			defer func() {
				overlap := min(sent.Load(), max(0, s.prefix.Load()-start))
				s.repeated.Add(overlap)
				if span != "" && !probe {
					s.ranged.Add(sent.Load() - overlap)
				}
			}()
		}
	} else if s.change == "head-only" && r.Method == http.MethodGet {
		// The initial HEAD advertised a version that the actual body never returned.
		w.Header().Del("ETag")
		r.Header.Del("If-Match")
	}
	if !s.fresh.Load() {
		w = slowWriter{w, r.Context()}
	}
	http.ServeContent(w, r, "archive.bin", time.Time{}, bytes.NewReader(payload))
}

func TestSignedRedirectResume(t *testing.T) {
	for _, tc := range []struct {
		name, change, failure string
		offline               bool
	}{
		{name: "pause"},
		{name: "outage", offline: true},
		{name: "different-etag", change: "etag", failure: application.FailureSourceChanged},
		{name: "different-path", change: "path", offline: true, failure: application.FailureSourceChanged},
		{name: "different-content-query", change: "versionId", failure: application.FailureSourceChanged},
		{name: "different-length", change: "length", failure: application.FailureSourceChanged},
		{name: "original-etag-only-on-head", change: "head-only", failure: application.FailureCheckpointUnverified},
		{name: "missing-etag", change: "missing", offline: true, failure: application.FailureCheckpointUnverified},
		{name: "missing-etag-after-probe", change: "after-probe", offline: true, failure: application.FailureCheckpointUnverified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fixture := newSignedRelease(tc.change)
			store := recoverySource{handler: http.HandlerFunc(fixture.serveObject)}
			store.connect(t)
			release := httptest.NewServer(fixture.redirectTo(store.server.URL))
			t.Cleanup(release.Close)
			svc, _, state := downloadServiceWithClient(t)
			if _, err := svc.AddWithOptions(t.Context(), release.URL+"/latest/archive.bin", svc.Snapshot().Directory, application.AddOptions{ConnectionLimit: 1}); err != nil {
				t.Fatal(err)
			}
			id := svc.Snapshot().Tasks[0].ID
			awaitTaskWithin(t, svc, id, 30*time.Second, func(v application.TaskDTO) bool { return v.Status == "active" && v.Completed >= 1536<<10 })
			var status struct{ PieceLength string }
			testAria2RPC(t, state)("tellStatus", &status, id, []string{"pieceLength"})
			piece, err := strconv.ParseInt(status.PieceLength, 10, 64)
			if err != nil || piece <= 0 {
				t.Fatalf("invalid aria2 piece length %q", status.PieceLength)
			}
			if tc.offline {
				store.disconnect()
			} else if err := svc.Execute(t.Context(), id, application.Pause); err != nil {
				t.Fatal(err)
			}
			partial := awaitTask(t, svc, id, func(v application.TaskDTO) bool {
				return tc.offline && v.Status == "waiting_network" || !tc.offline && v.CanResume
			})
			prefix := partial.Completed / piece * piece
			fixture.prefix.Store(prefix)
			if prefix < piece {
				t.Fatalf("checkpoint %d has no complete %d-byte piece", partial.Completed, piece)
			}
			hash := func(path string) [sha256.Size]byte {
				t.Helper()
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return sha256.Sum256(b)
			}
			partialHash, controlHash := hash(partial.Path), hash(partial.Path+".aria2")
			fixture.rotated.Store(true)
			if tc.offline {
				store.connect(t)
			} else if err := svc.Execute(t.Context(), id, application.Resume); err != nil {
				t.Fatal(err)
			}
			terminal := func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" }
			end := awaitTaskWithin(t, svc, id, 30*time.Second, terminal)
			if tc.failure == "" {
				if end.Status != "complete" || len(svc.Snapshot().Tasks) != 1 || end.Path != partial.Path || hash(end.Path) != sha256.Sum256(fixture.first) {
					t.Fatalf("resume did not finish the original task and file: %+v", end)
				}
				repeated, ranged := fixture.repeated.Load(), fixture.ranged.Load()
				if ranged == 0 || repeated >= piece {
					t.Fatalf("recovery sent %d bytes from completed pieces and %d new ranged bytes (piece %d)", repeated, ranged, piece)
				}
				t.Logf("checkpoint %d, complete prefix %d, piece %d, bytes resent from prefix %d, new ranged bytes %d, SHA-256 %x", partial.Completed, prefix, piece, repeated, ranged, hash(end.Path))
				return
			}
			if end.Status != "error" || end.Failure != tc.failure || !end.CanRestart || end.CanRetry || hash(partial.Path) != partialHash || hash(partial.Path+".aria2") != controlHash {
				t.Fatalf("resume did not preserve the checkpoint with failure %s: %+v", tc.failure, end)
			}
			fixture.fresh.Store(true)
			if err := svc.Execute(t.Context(), id, application.Restart); err != nil {
				t.Fatal(err)
			}
			other := awaitTaskWithin(t, svc, id, 30*time.Second, terminal)
			if other.Status != "complete" || other.Path == partial.Path || hash(other.Path) != sha256.Sum256(fixture.second) || hash(partial.Path) != partialHash || hash(partial.Path+".aria2") != controlHash {
				t.Fatalf("fresh download did not preserve the original checkpoint: %+v", other)
			}
		})
	}
}
