//go:build integration

package transfer_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"skiff/internal/contexts/transfer/domain"
	"skiff/internal/contexts/transfer/infrastructure/aria2"
	"skiff/internal/contexts/transfer/infrastructure/persistence"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"skiff/internal/contexts/transfer/application"
)

// The first request after clicking Continue should fetch missing file data.
func TestContinueRequestsOnlyMissingData(t *testing.T) {
	for _, tag := range []string{"", `"v1"`} {
		t.Run("etag="+tag, func(t *testing.T) {
			data := bytes.Repeat([]byte("download"), 512<<10)
			var resumed atomic.Bool
			var resumedRanges atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tag != "" {
					w.Header().Set("ETag", tag)
				}
				if resumed.Load() {
					span := r.Header.Get("Range")
					var offset int64
					_, err := fmt.Sscanf(span, "bytes=%d-", &offset)
					if r.Method != "GET" || err != nil || offset < 512<<10 {
						t.Errorf("continue requested %s %q before fetching missing data", r.Method, span)
					}
					if r.Header.Get("If-Match") != tag {
						t.Errorf("lost original version %q", tag)
					}
					resumedRanges.Add(1)
				}
				http.ServeContent(slowWriter{w, r.Context()}, r, "file.bin", time.Time{}, bytes.NewReader(data))
			}))
			defer server.Close()
			svc := downloadService(t)
			if _, err := svc.Add(t.Context(), server.URL+"/file.bin", svc.Snapshot().Directory); err != nil {
				t.Fatal(err)
			}
			id := svc.Snapshot().Tasks[0].ID
			awaitTask(t, svc, id, func(v application.TaskDTO) bool { return v.Completed >= 512<<10 })
			if err := svc.Execute(t.Context(), id, application.Pause); err != nil {
				t.Fatal(err)
			}
			awaitTask(t, svc, id, func(v application.TaskDTO) bool { return v.CanResume })
			resumed.Store(true)
			if err := svc.Execute(t.Context(), id, application.Resume); err != nil {
				t.Fatal(err)
			}
			end := awaitTask(t, svc, id, func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" })
			got, err := os.ReadFile(end.Path)
			if err != nil || !bytes.Equal(got, data) || resumedRanges.Load() == 0 || end.Status != "complete" {
				t.Fatalf("resume failed: %+v, %v", end, err)
			}
		})
	}
}

func TestManualResumeUsesFirstDataValidator(t *testing.T) {
	for _, kind := range []string{"file", "direct video"} {
		for _, changed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/changed=%t", kind, changed), func(t *testing.T) {
				t.Parallel()
				first := bytes.Repeat([]byte{'a'}, 4<<20)
				second := bytes.Repeat([]byte{'b'}, len(first))
				const tag = `"first-get"`
				var resumed, conditional atomic.Bool
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body := first
					if r.Method == http.MethodGet {
						if !resumed.Load() {
							w.Header().Set("ETag", tag)
						} else {
							if r.Header.Get("If-Match") == tag && r.Header.Get("Range") != "" {
								conditional.Store(true)
								if changed {
									w.WriteHeader(http.StatusPreconditionFailed)
									return
								}
							}
							if changed {
								body = second
							}
							// The server honors the precondition without echoing its ETag.
							r.Header.Del("If-Match")
						}
					}
					http.ServeContent(slowWriter{w, r.Context()}, r, "clip.mp4", time.Time{}, bytes.NewReader(body))
				}))
				defer server.Close()
				s, _, state := downloadServiceWithClient(t)
				url, dir := server.URL+"/clip.mp4", s.Snapshot().Directory
				var err error
				if kind == "file" {
					_, err = s.Add(t.Context(), url, dir)
				} else {
					sel := application.VideoSelection{Title: "Clip", Format: application.VideoFormat{URL: url, Extension: "mp4"}}
					_, err = s.AddVideos(t.Context(), []application.VideoSelection{sel}, dir, 0, application.NetworkSettings{})
				}
				if err != nil {
					t.Fatal(err)
				}
				id := s.Snapshot().Tasks[0].ID
				awaitTask(t, s, id, func(v application.TaskDTO) bool { return v.Completed >= 512<<10 })
				if err := s.Execute(t.Context(), id, application.Pause); err != nil {
					t.Fatal(err)
				}
				awaitTask(t, s, id, func(v application.TaskDTO) bool { return v.Status == "paused" })
				var files []struct{ Path string }
				testAria2RPC(t, state)("getFiles", &files, id)
				if len(files) != 1 {
					t.Fatal("missing paused payload", files)
				}
				partial, err := os.ReadFile(files[0].Path)
				if err != nil || len(partial) == 0 {
					t.Fatal("missing checkpoint bytes", err)
				}
				resumed.Store(true)
				if err := s.Execute(t.Context(), id, application.Resume); err != nil {
					t.Fatal(err)
				}
				end := awaitTask(t, s, id, func(v application.TaskDTO) bool { return v.Status == "error" || v.Status == "complete" })
				if !conditional.Load() {
					t.Error("resumed range did not carry the first GET's ETag")
				}
				if changed {
					if end.Failure != application.FailureSourceChanged || !end.CanRestart {
						t.Fatalf("replacement not stopped: %+v", end)
					}
					if current, err := os.ReadFile(files[0].Path); err != nil || !bytes.Equal(partial, current) {
						t.Fatal("replacement modified the checkpoint", err)
					}
				} else if b, err := os.ReadFile(end.Path); end.Status != "complete" || err != nil || !bytes.Equal(b, first) {
					t.Fatal("original representation did not resume intact", end, err)
				}
			})
		}
	}
}

func TestReopenLegacyRefusalUsesOriginalCheckpoint(t *testing.T) {
	data := bytes.Repeat([]byte("abc"), 1<<20)
	var recovering, resumed atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "HEAD" {
			w.WriteHeader(405)
			return
		}
		w.Header().Set("ETag", `"download-revision"`)
		name := "initial.bin"
		if recovering.Load() {
			name = "new-name.bin"
		}
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
		if recovering.Load() && strings.HasPrefix(r.Header.Get("Range"), "bytes=") && !strings.HasPrefix(r.Header.Get("Range"), "bytes=0-") {
			resumed.Store(true)
		}
		http.ServeContent(slowWriter{w, r.Context()}, r, "file", time.Time{}, bytes.NewReader(data))
	}))
	defer server.Close()
	binary, err := aria2.FindBinary()
	if err != nil {
		t.Fatal(err)
	}
	proc, err := aria2.Start(t.Context(), t.TempDir(), binary)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := proc.Close(ctx); err != nil {
			t.Error(err)
		}
	}()
	dir := t.TempDir()
	repo := persistence.Repository{Path: filepath.Join(t.TempDir(), "tasks.json")}
	newService := func() *application.Service {
		return application.New(proc.Client, repo, dir, func() string { return "0000000000000001" })
	}
	svc := newService()
	if err := svc.Open(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Add(t.Context(), server.URL+"/download", dir); err != nil {
		t.Fatal(err)
	}
	id := svc.Snapshot().Tasks[0].ID
	task := awaitTask(t, svc, id, func(v application.TaskDTO) bool { return v.Completed >= 128<<10 })
	if err := svc.Execute(t.Context(), id, application.Pause); err != nil {
		t.Fatal(err)
	}
	awaitTask(t, svc, id, func(v application.TaskDTO) bool { return v.Status == "paused" })
	state, err := repo.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	row := &state.Tasks[0]
	row.Version = domain.SourceVersion{}
	row.Status = domain.Failed
	row.Failure = domain.SourceUnverified
	if err := repo.Save(t.Context(), state); err != nil {
		t.Fatal(err)
	}
	if err := proc.Client.Execute(t.Context(), id, application.Remove); err != nil {
		t.Fatal(err)
	}
	recovering.Store(true)
	svc = newService()
	if err := svc.Open(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := svc.Snapshot().Tasks[0]; !got.CanResume {
		t.Fatal(got)
	}
	if err := svc.Execute(t.Context(), id, application.Resume); err != nil {
		t.Fatal(err)
	}
	end := awaitTask(t, svc, id, func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" })
	got, err := os.ReadFile(task.Path)
	if end.Path != task.Path || end.Status != "complete" || !resumed.Load() || err != nil || !bytes.Equal(got, data) {
		t.Fatalf("checkpoint resume failed: %+v, requested missing data %t", end, resumed.Load())
	}
}

func TestCaptureValidatorFromGetWhenHEADUnavailable(t *testing.T) {
	const total = 20 << 20
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "HEAD" {
			w.WriteHeader(405)
			return
		}
		if r.Header.Get("Range") != "bytes=0-0" {
			t.Error("metadata probe requested full file")
		}
		w.Header().Set("Content-Range", "bytes 0-0/20971520")
		w.Header().Set("ETag", `"get-only"`)
		w.WriteHeader(206)
		_, _ = w.Write([]byte("x"))
	}))
	defer server.Close()
	info, err := aria2.NewClient("", "").InspectSource(t.Context(), server.URL, true)
	if err != nil || info.ETag != `"get-only"` || info.RangeBytes != total {
		t.Fatal(info, err)
	}
}
