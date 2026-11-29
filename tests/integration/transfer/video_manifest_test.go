//go:build integration

package transfer_test

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"skiff/internal/contexts/transfer/application"
)

func TestVideoManifestMergeRetry(t *testing.T) {
	for _, kind := range []string{"hls", "dash"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			cwd := func(name string) string { return filepath.Join(dir, name) }
			var source string
			if kind == "dash" {
				source = "movie.mpd"
				// The DASH muxer uses URL separators to locate the manifest's sibling segments.
				mediaTool(t, "ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=4", "-f", "lavfi", "-i", "sine=frequency=440", "-t", "2", "-c:v", "libx264", "-c:a", "aac", "-f", "dash", filepath.ToSlash(cwd(source)))
			} else {
				source = "master.m3u8"
				mediaTool(t, "ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=4", "-t", "2", "-c:v", "libx264", "-f", "hls", "-hls_time", "1", cwd("video.m3u8"))
				mediaTool(t, "ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "sine=frequency=440", "-t", "2", "-c:a", "aac", "-f", "hls", "-hls_time", "1", cwd("audio.m3u8"))
				if err := os.WriteFile(cwd(source), []byte("#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"a\",NAME=\"Main\",DEFAULT=YES,URI=\"audio.m3u8\"\n#EXT-X-STREAM-INF:BANDWIDTH=300000,RESOLUTION=320x180,AUDIO=\"a\"\nvideo.m3u8\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var gets atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/page" {
					fmt.Fprintf(w, `<html><video title="Lecture" src="%s"></video></html>`, source)
					return
				}
				if r.Method == "GET" && (strings.HasSuffix(r.URL.Path, ".ts") || strings.HasSuffix(r.URL.Path, ".m4s")) {
					gets.Add(1)
				}
				http.FileServer(http.Dir(dir)).ServeHTTP(w, r)
			}))
			defer server.Close()
			svc, _, state := downloadServiceWithClient(t)
			items, err := svc.FindVideos(t.Context(), server.URL+"/page", application.NetworkSettings{})
			if err != nil || len(items) != 1 {
				t.Fatalf("discovery %v %v", items, err)
			}
			var format application.VideoFormat
			audio := false
			for _, f := range items[0].Formats {
				if f.Height == 180 {
					format = f
				}
				audio = audio || f.AudioOnly
			}
			if format.Plan == nil || format.Plan.SourcePage != server.URL+"/page" || !audio || gets.Load() != 0 {
				t.Fatalf("unexpected formats or early media downloads: %+v, %d", items[0].Formats, gets.Load())
			}
			ff, err := exec.LookPath("ffmpeg")
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("SKIFF_FFMPEG_BINARY", cwd("missing"))
			_, err = svc.AddVideos(t.Context(), []application.VideoSelection{{Title: "Lecture", Format: format}}, svc.Snapshot().Directory, 0, application.NetworkSettings{})
			if err != nil {
				t.Fatal(err)
			}
			id := svc.Snapshot().Tasks[0].ID
			failed := awaitTask(t, svc, id, func(v application.TaskDTO) bool { return v.Status == "error" })
			if failed.Failure != string(application.ErrVideoTool) || !failed.CanRetry {
				t.Fatal(failed)
			}
			before := gets.Load()
			if before == 0 {
				t.Fatal("no segments downloaded")
			}
			t.Setenv("SKIFF_FFMPEG_BINARY", ff)
			if err = svc.Execute(t.Context(), id, application.Retry); err != nil {
				t.Fatal(err)
			}
			done := awaitTask(t, svc, id, func(v application.TaskDTO) bool { return v.Status == "complete" })
			if _, e := os.Stat(filepath.Join(state, "media", id, "ready")); !os.IsNotExist(e) {
				t.Errorf("completed media kept its downloaded spool: %v", e)
			}
			probe := mediaTool(t, "ffprobe", "-v", "error", "-show_entries", "stream=codec_type,height", "-of", "csv=p=0", done.Path)
			if !strings.Contains(probe, "video,180") || !strings.Contains(probe, "audio") || gets.Load() != before {
				t.Fatalf("remaining file %s, %d -> %d", probe, before, gets.Load())
			}
		})
	}
}

func TestVideoMissingSegmentShowsFileError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/video.m3u8", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "#EXTM3U\n#EXTINF:2,\nstart.ts\n#EXTINF:2,\nremoved.ts\n#EXT-X-ENDLIST\n")
	})
	var firstGets atomic.Int32
	mux.HandleFunc("/start.ts", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"first"`)
		if r.Method == http.MethodGet {
			firstGets.Add(1)
		}
		fmt.Fprint(w, "first segment")
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	svc := downloadService(t)
	vs, e := svc.FindVideos(t.Context(), srv.URL+"/video.m3u8", application.NetworkSettings{})
	if e != nil {
		t.Fatal(e)
	}
	_, e = svc.AddVideos(t.Context(), []application.VideoSelection{{Title: "Video", Format: vs[0].Formats[0]}}, svc.Snapshot().Directory, 0, application.NetworkSettings{})
	if e != nil {
		t.Fatal(e)
	}
	row := awaitTask(t, svc, svc.Snapshot().Tasks[0].ID, func(t application.TaskDTO) bool { return t.Status == "error" })
	if row.Failure != string(application.ErrDownloadNotFound) {
		t.Fatalf("missing segment reported as %q", row.Failure)
	}
	if err := svc.Execute(t.Context(), row.ID, application.Retry); err != nil {
		t.Fatal(err)
	}
	awaitTask(t, svc, row.ID, func(t application.TaskDTO) bool { return t.Status == "error" })
	if got := firstGets.Load(); got != 1 {
		t.Errorf("retry fetched a completed first segment again: %d requests", got)
	}
}

func TestHLSSubtitlePlaylistFollowsVideoTime(t *testing.T) {
	for _, mode := range []string{"embedded", "extensionless playlist", "shared", "restored shared", "restored cached header"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			playlist := "subs.m3u8"
			if mode == "extensionless playlist" {
				playlist = "captions?id=en"
			}
			files := map[string]string{
				"/master.m3u8": fmt.Sprintf("#EXTM3U\n#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID=\"s\",LANGUAGE=\"en\",NAME=\"English\",URI=%q\n#EXT-X-STREAM-INF:BANDWIDTH=100,SUBTITLES=\"s\"\nvideo.m3u8\n", playlist),
				"/video.m3u8":  "#EXTM3U\n#EXTINF:5,\nvideo.ts\n#EXT-X-ENDLIST\n",
				"/" + playlist: "#EXTM3U\n#EXTINF:5,\nfirst.vtt\n#EXTINF:5,\nlast.vtt\n#EXT-X-ENDLIST\n",
				"/first.vtt":   "WEBVTT\nX-TIMESTAMP-MAP=LOCAL:00:00:01.000,MPEGTS:990000\n\n00:00:01.000 --> 00:00:02.000\nFirst\n",
				"/last.vtt":    "WEBVTT\nX-TIMESTAMP-MAP=LOCAL:00:00:00.000,MPEGTS:1350000\n\n00:00:01.000 --> 00:00:02.000\nSecond\n",
				"/chosen.mp4":  "direct file",
			}
			if mode == "shared" || strings.HasPrefix(mode, "restored") {
				files["/"+playlist] = "#EXTM3U\n#EXT-X-MAP:URI=\"first-header.vtt\"\n#EXTINF:5,\nfirst.vtt\n#EXT-X-MAP:URI=\"last-header.vtt\"\n#EXTINF:5,\nlast.vtt\n#EXT-X-ENDLIST\n"
				for _, name := range []string{"first", "last"} {
					header, cues, _ := strings.Cut(files["/"+name+".vtt"], "\n\n")
					files["/"+name+"-header.vtt"] = header + "\n"
					files["/"+name+".vtt"] = cues
				}
			}
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, ok := files[r.URL.RequestURI()]
				if !ok {
					http.NotFound(w, r)
					return
				}
				fmt.Fprint(w, b)
			}))
			defer s.Close()
			svc, _, state := downloadServiceWithClient(t)
			vs, err := svc.FindVideos(t.Context(), s.URL+"/master.m3u8", application.NetworkSettings{})
			if err != nil || len(vs) != 1 || len(vs[0].Subtitles) != 1 || vs[0].Subtitles[0].Plan == nil || vs[0].Subtitles[0].Plan.SourcePage != s.URL+"/master.m3u8" {
				t.Fatalf("missing English captions: %v %v", vs, err)
			}
			if strings.HasPrefix(mode, "restored") {
				old := vs[0].Subtitles[0].Plan
				vs[0].Subtitles[0].Plan = &application.MediaPlan{Tracks: old.Tracks, WebVTT: true, Manifests: old.Manifests, SourcePage: old.SourcePage}
			}
			if mode == "restored cached header" {
				pieces := filepath.Join(state, "media", "0000000000000002", "pieces")
				if err := os.MkdirAll(pieces, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(pieces, "0-0"), []byte(files["/first-header.vtt"]), 0600); err != nil {
					t.Fatal(err)
				}
			}
			sel := application.VideoSelection{Title: "Lecture", Format: application.VideoFormat{URL: s.URL + "/chosen.mp4", Extension: "mp4"}, Subtitle: &vs[0].Subtitles[0]}
			_, err = svc.AddVideos(t.Context(), []application.VideoSelection{sel}, svc.Snapshot().Directory, 0, application.NetworkSettings{})
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range svc.Snapshot().Tasks {
				end := awaitTask(t, svc, r.ID, func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" })
				if end.Status != "complete" {
					t.Fatal(end.Failure)
				}
			}
			b, err := os.ReadFile(filepath.Join(svc.Snapshot().Directory, "Lecture.en.vtt"))
			if err != nil || strings.Count(string(b), "WEBVTT") != 1 || !strings.Contains(string(b), "00:00:01.000 --> 00:00:02.000\nFirst") || !strings.Contains(string(b), "00:00:06.000 --> 00:00:07.000\nSecond") {
				t.Fatalf("invalid sidecar %q, %v", b, err)
			}
		})
	}
}

func TestHLSStandaloneAudioVariant(t *testing.T) {
	dir := t.TempDir()
	mediaTool(t, "ffmpeg", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=440", "-t", "1", "-c:a", "aac", "-f", "hls", filepath.Join(dir, "audio.m3u8"))
	master := "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=64000,CODECS=\"mp4a.40.2\"\naudio.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=300000,CODECS=\"avc1.4d401f,mp4a.40.2\"\nmixed.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=200000\nunknown.m3u8\n"
	if err := os.WriteFile(filepath.Join(dir, "master.m3u8"), []byte(master), 0600); err != nil {
		t.Fatal(err)
	}
	files := http.FileServer(http.Dir(dir))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mixed.m3u8" || r.URL.Path == "/unknown.m3u8" {
			fmt.Fprint(w, "#EXTM3U\n#EXTINF:1,\nvideo.ts\n#EXT-X-ENDLIST\n")
			return
		}
		files.ServeHTTP(w, r)
	}))
	defer srv.Close()
	s := downloadService(t)
	vs, err := s.FindVideos(t.Context(), srv.URL+"/master.m3u8", application.NetworkSettings{})
	if err != nil || len(vs) != 1 || len(vs[0].Formats) != 3 {
		t.Fatalf("formats %v, %v", vs, err)
	}
	var audio application.VideoFormat
	for _, f := range vs[0].Formats {
		if f.URL == srv.URL+"/audio.m3u8" {
			audio = f
		} else if f.AudioOnly || f.Plan.AudioOnly || f.Extension != "mp4" {
			t.Fatalf("misclassified a video variant: %+v", f)
		}
	}
	if !audio.AudioOnly || audio.Extension != "m4a" || audio.Plan == nil || !audio.Plan.AudioOnly {
		t.Fatalf("audio variant: %+v", audio)
	}
	if _, err := s.AddVideos(t.Context(), []application.VideoSelection{{Title: "Audio", Format: audio}}, s.Snapshot().Directory, 0, application.NetworkSettings{}); err != nil {
		t.Fatal(err)
	}
	row := awaitTask(t, s, s.Snapshot().Tasks[0].ID, func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" })
	if row.Status != "complete" || filepath.Base(row.Path) != "Audio.m4a" {
		t.Fatal(row)
	}
	if streams := mediaTool(t, "ffprobe", "-v", "error", "-show_entries", "stream=codec_type", "-of", "csv=p=0", row.Path); strings.TrimSpace(streams) != "audio" {
		t.Fatalf("unexpected streams %q", streams)
	}
}

func TestDamagedVideoSegmentReportsSourceError(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"invalid header", "missing trailer"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var data bytes.Buffer
				writer := gzip.NewWriter(&data)
				writer.Write([]byte("payload"))
				writer.Close()
				w.Header().Set("Content-Encoding", "gzip")
				if mode == "invalid header" {
					fmt.Fprint(w, "invalid gzip header")
					return
				}
				raw := data.Bytes()[:data.Len()-8]
				w.Header().Set("Content-Length", fmt.Sprint(len(raw)))
				w.Write(raw)
			}))
			defer srv.Close()
			svc := downloadService(t)
			f := application.VideoFormat{URL: srv.URL + "/clip.m3u8", Extension: "mp4", Plan: &application.MediaPlan{Tracks: [][]string{{srv.URL + "/part.ts"}}}}
			if _, err := svc.AddVideos(t.Context(), []application.VideoSelection{{Title: "Clip", Format: f}}, svc.Snapshot().Directory, 0, application.NetworkSettings{}); err != nil {
				t.Fatal(err)
			}
			row := awaitTask(t, svc, svc.Snapshot().Tasks[0].ID, func(row application.TaskDTO) bool { return row.Status == "error" || row.Status == "waiting_network" })
			if row.Failure != string(application.ErrVideoSource) || row.Status != "error" {
				t.Fatalf("corrupt segment: %s %s", row.Status, row.Failure)
			}

		})
	}
}
