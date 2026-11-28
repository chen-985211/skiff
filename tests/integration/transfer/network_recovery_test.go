//go:build integration

package transfer_test

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/infrastructure/aria2"
)

// Use -skiff.outage=10m to run the product acceptance scenario in wall-clock time.
var outageDuration = flag.Duration("skiff.outage", 2*time.Second, "time to keep the local download source offline")

// Track bytes actually transferred. When reopening a control file aria2 may
// read response headers with a GET before it asks for the missing data.
type countingWriter struct {
	http.ResponseWriter
	bytes *atomic.Int64
}

func (w countingWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.bytes.Add(int64(n))
	return n, err
}
func (w countingWriter) Flush() { w.ResponseWriter.(http.Flusher).Flush() }

type recoverySource struct {
	address string
	server  *httptest.Server
	handler http.Handler
}

func (s *recoverySource) connect(t *testing.T) {
	t.Helper()
	server := httptest.NewUnstartedServer(s.handler)
	if s.address != "" {
		server.Listener.Close()
		listener, err := net.Listen("tcp4", s.address)
		if err != nil {
			t.Fatal(err)
		}
		server.Listener = listener
	}
	s.address = server.Listener.Addr().String()
	server.Start()
	s.server = server
	t.Cleanup(server.Close)
}

func (s *recoverySource) disconnect() {
	s.server.Listener.Close()
	s.server.CloseClientConnections()
	s.server.Close()
}

func TestNetworkRecoveryKeepsManualPauses(t *testing.T) {
	data := bytes.Repeat([]byte("Skiff range payload\n"), 260000)
	var onlineAgain atomic.Bool
	var resumedGets, pausedRequests atomic.Int32
	var dataOffset, bootstrapBytes atomic.Int64
	source := recoverySource{handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"original"`)
		if onlineAgain.Load() {
			if r.URL.Path != "/active.bin" {
				pausedRequests.Add(1)
			}
			if r.Method == http.MethodGet && r.URL.Path == "/active.bin" {
				span := r.Header.Get("Range")
				if span == "" {
					w = countingWriter{w, &bootstrapBytes}
				} else {
					var start, end int64
					if _, err := fmt.Sscanf(span, "bytes=%d-%d", &start, &end); err != nil || start <= 0 {
						t.Errorf("unexpected recovery range %q", span)
					}
					if end > start {
						dataOffset.Store(start)
						resumedGets.Add(1)
					}
				}
			}
		}
		http.ServeContent(slowWriter{w, r.Context()}, r, "download", time.Time{}, bytes.NewReader(data))
	})}
	source.connect(t)
	svc := downloadService(t)
	for _, name := range []string{"paused.bin", "active.bin", "cancel.bin"} {
		if _, err := svc.Add(t.Context(), source.server.URL+"/"+name, svc.Snapshot().Directory); err != nil {
			t.Fatal(err)
		}
	}
	tasks := svc.Snapshot().Tasks
	pause := func(id string) {
		t.Helper()
		if err := svc.Execute(t.Context(), id, application.Pause); err != nil {
			t.Fatal(err)
		}
		awaitTask(t, svc, id, func(v application.TaskDTO) bool { return v.CanResume })
	}
	progress := func(v application.TaskDTO) bool { return v.Status == "active" && v.Completed >= 512<<10 }
	awaitTask(t, svc, tasks[0].ID, progress)
	pause(tasks[0].ID)
	active := awaitTask(t, svc, tasks[1].ID, progress)
	awaitTask(t, svc, tasks[2].ID, progress)
	source.disconnect()
	waiting := func(v application.TaskDTO) bool { return v.Status == "waiting_network" && v.CanPause && v.Speed == 0 }
	stopped := awaitTask(t, svc, active.ID, waiting)
	awaitTask(t, svc, tasks[2].ID, waiting)
	pause(tasks[2].ID)
	baseline := svc.Snapshot().Tasks
	for until := time.Now().Add(*outageDuration); time.Now().Before(until); {
		if err := svc.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := svc.Snapshot().Tasks; !waiting(got[1]) || got[1].Completed != stopped.Completed || !got[0].CanResume || !got[2].CanResume {
			t.Fatalf("offline queue changed: %+v", got)
		}
		time.Sleep(min(250*time.Millisecond, time.Until(until)))
	}
	onlineAgain.Store(true)
	source.connect(t)
	end := awaitTaskWithin(t, svc, active.ID, 45*time.Second, func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" })
	got, err := os.ReadFile(end.Path)
	if err != nil || end.Status != "complete" || end.Path != active.Path || !bytes.Equal(got, data) || resumedGets.Load() != 1 || dataOffset.Load() != stopped.Completed || bootstrapBytes.Load() >= stopped.Completed {
		t.Fatalf("resumed file: %+v, %v, requests %d", end, err, resumedGets.Load())
	}
	for _, i := range []int{0, 2} {
		task := svc.Snapshot().Tasks[i]
		if task.Status != "paused" || task.Completed != baseline[i].Completed || pausedRequests.Load() != 0 {
			t.Fatalf("manual pause lost: %+v, requests %d", task, pausedRequests.Load())
		}
	}
	t.Logf("offline %v, checkpoint %d bytes, resumed GET from byte %d, verified %d bytes, paused requests %d", *outageDuration, stopped.Completed, dataOffset.Load(), len(got), pausedRequests.Load())
}

func TestNetworkRecoveryPreservesPartialWhenSourceRejectsResume(t *testing.T) {
	for _, tc := range []struct{ name, failure string }{
		{"login", string(application.ErrDownloadAuthorization)},
		{"changed", application.FailureSourceChanged},
		{"changed-size", application.FailureSourceChanged},
		{"no-range", application.FailureResumeUnsupported},
		{"redirect", application.FailureSourceChanged},
		{"redirect-after-probe", application.FailureSourceChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			data := bytes.Repeat([]byte("protected\n"), 300000)
			var reconnect atomic.Bool
			source := recoverySource{handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.name != "redirect-after-probe" && r.Header.Get("Cookie") != "session=test" {
					t.Error("lost task credentials")
				}
				w.Header().Set("ETag", `"original"`)
				payload := data
				if tc.name == "changed-size" {
					w.Header().Del("ETag")
				}
				if reconnect.Load() {
					switch tc.name {
					case "redirect", "redirect-after-probe":
						if r.URL.Path == "/protected.bin" {
							var start, end int64
							n, _ := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &end)
							if tc.name == "redirect" || n != 2 || start != end {
								http.Redirect(w, r, "/replacement.bin", http.StatusFound)
								return
							}
						} else {
							payload = bytes.Repeat([]byte{'x'}, len(data))
						}
					case "login":
						w.WriteHeader(http.StatusForbidden)
						return
					case "changed":
						w.Header().Set("ETag", `"new"`)
					case "changed-size":
						payload = data[:len(data)/2]
					case "no-range":
						r.Header.Del("Range")
					}
				}
				http.ServeContent(slowWriter{w, r.Context()}, r, "protected.bin", time.Time{}, bytes.NewReader(payload))
			})}
			source.connect(t)
			svc := downloadService(t)
			options := application.AddOptions{Headers: "Cookie: session=test"}
			if tc.name == "redirect-after-probe" {
				options = application.AddOptions{Network: application.NetworkSettings{Mode: "direct"}}
			}
			if _, err := svc.AddWithOptions(t.Context(), source.server.URL+"/protected.bin", svc.Snapshot().Directory, options); err != nil {
				t.Fatal(err)
			}
			id := svc.Snapshot().Tasks[0].ID
			awaitTask(t, svc, id, func(v application.TaskDTO) bool { return v.Status == "active" && v.Completed >= 512<<10 })
			source.disconnect()
			partial := awaitTask(t, svc, id, func(v application.TaskDTO) bool { return v.Status == "waiting_network" })
			read := func(path string) []byte {
				t.Helper()
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return b
			}
			original, control := read(partial.Path), read(partial.Path+".aria2")
			reconnect.Store(true)
			source.connect(t)
			end := awaitTask(t, svc, id, func(v application.TaskDTO) bool { return v.Status == "error" || v.Status == "complete" })
			if end.Failure != tc.failure || end.CanRetry != (tc.name == "login") || !end.CanRestart || !bytes.Equal(read(partial.Path), original) || !bytes.Equal(read(partial.Path+".aria2"), control) {
				t.Fatalf("unsafe recovery: %+v", end)
			}
		})
	}
}

func TestNetworkRecoveryBeforeFirstByte(t *testing.T) {
	for _, headers := range []string{"", "X-Test: forwarded"} {
		t.Run(map[bool]string{false: "direct", true: "forwarded"}[headers != ""], func(t *testing.T) {
			t.Parallel()
			var onlineAgain atomic.Bool
			var unavailableAt atomic.Int64
			started := make(chan struct{}, 1)
			source := recoverySource{handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("ETag", `"initial"`)
				if r.Method == http.MethodGet && !onlineAgain.Load() {
					select {
					case started <- struct{}{}:
					default:
					}
					<-r.Context().Done()
					return
				}
				if onlineAgain.Load() && unavailableAt.CompareAndSwap(0, time.Now().UnixNano()) {
					w.Header().Set("Retry-After", "3")
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				if last := unavailableAt.Load(); last != 0 && time.Since(time.Unix(0, last)) < 3*time.Second {
					t.Error("probed again before Retry-After elapsed")
				}
				http.ServeContent(w, r, "first.bin", time.Time{}, bytes.NewReader([]byte("payload")))
			})}
			source.connect(t)
			svc := downloadService(t)
			if _, err := svc.AddWithOptions(t.Context(), source.server.URL+"/first.bin", svc.Snapshot().Directory, application.AddOptions{Headers: headers, Network: application.NetworkSettings{Mode: "direct"}}); err != nil {
				t.Fatal(err)
			}
			id := svc.Snapshot().Tasks[0].ID
			awaitTask(t, svc, id, func(v application.TaskDTO) bool { return v.Status == "active" })
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("download did not reach the source")
			}
			source.disconnect()
			awaitTask(t, svc, id, func(v application.TaskDTO) bool { return v.Status == "waiting_network" })
			onlineAgain.Store(true)
			source.connect(t)
			end := awaitTask(t, svc, id, func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" })
			b, err := os.ReadFile(end.Path)
			if end.Status != "complete" || err != nil || string(b) != "payload" {
				t.Fatalf("fresh connection failed: %s %q %v", end.Failure, b, err)
			}
		})
	}
}

func TestNetworkRecoveryCanStillUseAReachableMirror(t *testing.T) {
	data := bytes.Repeat([]byte("mirror data\n"), 300000)
	serve := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(slowWriter{w, r.Context()}, r, "mirror.bin", time.Time{}, bytes.NewReader(data))
	})
	source := recoverySource{handler: serve}
	source.connect(t)
	mirror := httptest.NewServer(serve)
	defer mirror.Close()
	svc := downloadService(t)
	if _, err := svc.AddWithOptions(t.Context(), source.server.URL+"/file", svc.Snapshot().Directory, application.AddOptions{Mirrors: mirror.URL + "/file"}); err != nil {
		t.Fatal(err)
	}
	id := svc.Snapshot().Tasks[0].ID
	active := awaitTask(t, svc, id, func(v application.TaskDTO) bool { return v.Completed >= 512<<10 })
	source.disconnect()
	end := awaitTask(t, svc, id, func(v application.TaskDTO) bool { return v.Status == "complete" })
	got, err := os.ReadFile(end.Path)
	if err != nil || end.MirrorSource != mirror.URL+"/file" || end.Path == active.Path || !bytes.Equal(got, data) {
		t.Fatalf("unsafe mirror fallback: %+v %v", end, err)
	}
	if _, err := os.Stat(active.Path + ".aria2"); err != nil {
		t.Fatal("lost original checkpoint", err)
	}
}

func TestSlowOnlineSourceCanPassRecoveryProbe(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(6 * time.Second):
			http.ServeContent(w, r, "file", time.Time{}, bytes.NewReader([]byte("abcdefgh")))
		}
	}))
	defer server.Close()
	client := aria2.NewClient("", "")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ready, err := client.ProbeResume(ctx, application.TransferSpec{URL: server.URL}, 4, 8)
	if err != nil || !ready.Ready {
		t.Fatalf("online slow source was treated as offline: %t, %v", ready.Ready, err)
	}
}

func TestCheckpointUsesFirstDataResponseAcrossRedirects(t *testing.T) {
	for _, mode := range []string{"different HEAD", "unavailable HEAD", "manual pause", "conditional GET omits validator"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			var switched atomic.Bool
			original := bytes.Repeat([]byte("original"), 384<<10)
			other := bytes.Repeat([]byte("replaced"), 384<<10)
			src := recoverySource{handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/file.bin" && mode != "conditional GET omits validator" {
					if r.Method == http.MethodHead && mode == "unavailable HEAD" {
						http.NotFound(w, r)
						return
					}
					target := "/b/file.bin"
					if switched.Load() || r.Method == http.MethodHead && mode == "different HEAD" {
						target = "/a/file.bin"
					}
					http.Redirect(w, r, target, http.StatusFound)
					return
				}
				data := original
				if r.URL.Path == "/a/file.bin" {
					data = other
				}
				if mode == "conditional GET omits validator" && r.Method == http.MethodGet {
					if switched.Load() {
						if r.Header.Get("If-Match") == `"1"` {
							w.WriteHeader(http.StatusPreconditionFailed)
							return
						}
						data = other
					}
					// The condition was honored, but the GET does not repeat the ETag.
					r.Header.Del("If-Match")
				} else {
					w.Header().Set("ETag", `"1"`)
				}
				http.ServeContent(slowWriter{w, r.Context()}, r, "file.bin", time.Time{}, bytes.NewReader(data))
			})}
			src.connect(t)
			s := downloadService(t)
			if _, err := s.Add(t.Context(), src.server.URL+"/file.bin", s.Snapshot().Directory); err != nil {
				t.Fatal(err)
			}
			id := s.Snapshot().Tasks[0].ID
			awaitTask(t, s, id, func(r application.TaskDTO) bool { return r.Status == "active" && r.Completed >= 512<<10 })
			if mode == "manual pause" {
				if err := s.Execute(t.Context(), id, application.Pause); err != nil {
					t.Fatal(err)
				}
				awaitTask(t, s, id, func(r application.TaskDTO) bool { return r.CanResume })
				switched.Store(true)
				if err := s.Execute(t.Context(), id, application.Resume); err != nil {
					t.Fatal(err)
				}
			} else {
				src.disconnect()
				awaitTask(t, s, id, func(r application.TaskDTO) bool { return r.Status == "waiting_network" })
				switched.Store(true)
				src.connect(t)
			}
			row := awaitTask(t, s, id, func(r application.TaskDTO) bool { return r.Status == "error" || r.Status == "complete" })
			if row.Failure != application.FailureSourceChanged || !row.CanRestart {
				t.Fatalf("mixed redirect targets: %+v", row)
			}
		})
	}
}
