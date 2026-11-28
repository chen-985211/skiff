//go:build integration

package transfer_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"skiff/internal/contexts/transfer/application"
	"sync/atomic"
	"testing"
)

// Isolate the test CA and the package's cached HTTP transport from other transfers.
func TestHTTP2ResetDuringSegmentBodyCanResume(t *testing.T) {
	if os.Getenv("SKIFF_TEST_LOCAL_H2") != "1" {
		t.Parallel()
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHTTP2ResetDuringSegmentBodyCanResume$")
		cmd.Env = append(os.Environ(), "SKIFF_TEST_LOCAL_H2=1")
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, b)
		}
		return
	}
	var first atomic.Bool
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Error("expected HTTP/2")
		}
		if r.URL.Path == "/movie.mp4" {
			fmt.Fprint(w, "movie")
			return
		}
		if r.Method == http.MethodGet && first.CompareAndSwap(false, true) {
			fmt.Fprint(w, "WEBVTT\n\n")
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		fmt.Fprint(w, "WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nRecovered\n")
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	http.DefaultTransport = transport
	s := downloadService(t)
	sel := application.VideoSelection{Title: "Clip", Format: application.VideoFormat{URL: srv.URL + "/movie.mp4", Extension: "mp4"}, Subtitle: &application.VideoSubtitle{URL: srv.URL + "/subs.m3u8", Language: "en", Extension: "vtt", Plan: &application.MediaPlan{WebVTT: true, Tracks: [][]string{{srv.URL + "/part.vtt"}}}}}
	if _, err := s.AddVideos(t.Context(), []application.VideoSelection{sel}, s.Snapshot().Directory, 0, application.NetworkSettings{}); err != nil {
		t.Fatal(err)
	}
	id := s.Snapshot().Tasks[1].ID
	mid := awaitTask(t, s, id, func(v application.TaskDTO) bool { return v.Status == "waiting_network" || v.Status == "error" })
	if mid.Status != "waiting_network" {
		t.Fatalf("reset treated as damaged content: %+v", mid)
	}
	end := awaitTask(t, s, id, func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" })
	if end.Status != "complete" {
		t.Fatal(end)
	}
}
