//go:build integration

package transfer_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"skiff/internal/contexts/transfer/application"
)

func TestHLSPackedAudioPlaylists(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct{ codec, ext, demux, attrs string }{
		{"aac", "aac", "adts", ""}, {"ac3", "ac3", "ac3", ",CODECS=\"ac-3\""}, {"eac3", "ec3", "eac3", ",CODECS=\"ec-3\""},
	} {
		mediaTool(t, "ffmpeg", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=440", "-t", "1", "-c:a", tc.codec, "-f", tc.demux, filepath.Join(dir, "one."+tc.ext))
		list := tc.codec + ".m3u8"
		if err := os.WriteFile(filepath.Join(dir, list), []byte("#EXTM3U\n#EXTINF:1,\none."+tc.ext+"\n#EXT-X-ENDLIST\n"), 0600); err != nil {
			t.Fatal(err)
		}
		master := "master-" + list
		if err := os.WriteFile(filepath.Join(dir, master), []byte(fmt.Sprintf("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=64000%s\n%s\n", tc.attrs, list)), 0600); err != nil {
			t.Fatal(err)
		}
		t.Run(tc.codec, func(t *testing.T) {
			srv := httptest.NewServer(http.FileServer(http.Dir(dir)))
			defer srv.Close()
			s := downloadService(t)
			var format application.VideoFormat
			for _, address := range []string{master, list} {
				vs, err := s.FindVideos(t.Context(), srv.URL+"/"+address, application.NetworkSettings{})
				if err != nil || len(vs) != 1 || len(vs[0].Formats) != 1 {
					t.Fatalf("%s: %v, %v", address, vs, err)
				}
				format = vs[0].Formats[0]
				if !format.AudioOnly || !format.Plan.AudioOnly || format.Extension != "m4a" {
					t.Errorf("%s: got %+v", address, format)
				}
			}
			if _, err := s.AddVideos(t.Context(), []application.VideoSelection{{Title: "Audio", Format: format}}, s.Snapshot().Directory, 0, application.NetworkSettings{}); err != nil {
				t.Fatal(err)
			}
			task := awaitTask(t, s, s.Snapshot().Tasks[0].ID, func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" })
			if task.Status != "complete" {
				t.Fatal(task.Failure)
			}
			stream := mediaTool(t, "ffprobe", "-v", "error", "-show_entries", "stream=codec_name", "-of", "default=nokey=1:noprint_wrappers=1", task.Path)
			if strings.TrimSpace(stream) != tc.codec {
				t.Fatalf("got %q", stream)
			}
		})
	}
}

func TestDirectHLSDetectsAudioInTransportStreamAtMerge(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mediaTool(t, "ffmpeg", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=400", "-t", "0.5", "-c:a", "aac", "-f", "mpegts", filepath.Join(dir, "audio.ts"))
	if err := os.WriteFile(filepath.Join(dir, "session.m3u8"), []byte("#EXTM3U\n#EXTINF:0.5,\naudio.ts\n#EXT-X-ENDLIST\n"), 0600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.FileServer(http.Dir(dir)))
	defer srv.Close()
	s := downloadService(t)
	videos, err := s.FindVideos(t.Context(), srv.URL+"/session.m3u8", application.NetworkSettings{})
	if err != nil || len(videos) != 1 || len(videos[0].Formats) != 1 {
		t.Fatal(videos, err)
	}
	if _, err = s.AddVideos(t.Context(), []application.VideoSelection{{Title: "Session", Format: videos[0].Formats[0]}}, s.Snapshot().Directory, 0, application.NetworkSettings{}); err != nil {
		t.Fatal(err)
	}
	done := awaitTask(t, s, s.Snapshot().Tasks[0].ID, func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" })
	if done.Status != "complete" {
		t.Fatalf("audio-only TS merge: %s", done.Failure)
	}
	if codec := mediaTool(t, "ffprobe", "-v", "error", "-show_entries", "stream=codec_name", "-of", "csv=p=0", done.Path); strings.TrimSpace(codec) != "aac" {
		t.Fatal(codec)
	}
}

func TestHLSKeepsDefaultInBandAudio(t *testing.T) {
	dir := t.TempDir()
	mediaTool(t, "ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=128x96:rate=4", "-f", "lavfi", "-i", "sine=frequency=440",
		"-t", "1", "-c:v", "libx264", "-c:a", "aac", "-f", "mpegts", filepath.Join(dir, "scene.ts"))
	mediaTool(t, "ffmpeg", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=880", "-t", "1", "-c:a", "ac3", filepath.Join(dir, "dub.ac3"))
	for _, tc := range []struct {
		name            string
		externalFirst   bool
		externalDefault bool
	}{
		{name: "in-band first"},
		{name: "in-band last", externalFirst: true},
		{name: "external default", externalDefault: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			original := "#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"a\",NAME=\"Original\",DEFAULT=YES"
			dub := "#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"a\",NAME=\"Dub\",URI=\"dub.m3u8\",DEFAULT=NO"
			if tc.externalDefault {
				original = strings.Replace(original, "DEFAULT=YES", "DEFAULT=NO", 1)
				dub = strings.Replace(dub, "DEFAULT=NO", "DEFAULT=YES", 1)
			}
			if tc.externalFirst {
				original, dub = dub, original
			}
			mux := http.NewServeMux()
			mux.HandleFunc("/master.m3u8", func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, "#EXTM3U\n%s\n%s\n#EXT-X-STREAM-INF:BANDWIDTH=300000,RESOLUTION=128x96,AUDIO=\"a\"\nvideo.m3u8\n", original, dub)
			})
			mux.HandleFunc("/video.m3u8", func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, "#EXTM3U\n#EXTINF:1,\nscene.ts\n#EXT-X-ENDLIST\n")
			})
			mux.HandleFunc("/dub.m3u8", func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, "#EXTM3U\n#EXTINF:1,\ndub.ac3\n#EXT-X-ENDLIST\n")
			})
			mux.Handle("/", http.FileServer(http.Dir(dir)))
			server := httptest.NewServer(mux)
			defer server.Close()
			s := downloadService(t)
			items, err := s.FindVideos(t.Context(), server.URL+"/master.m3u8", application.NetworkSettings{})
			if err != nil || len(items) != 1 || len(items[0].Formats) == 0 {
				t.Fatal(items, err)
			}
			sel := application.VideoSelection{Title: "Scene", Format: items[0].Formats[0]}
			if _, err := s.AddVideos(t.Context(), []application.VideoSelection{sel}, s.Snapshot().Directory, 0, application.NetworkSettings{}); err != nil {
				t.Fatal(err)
			}
			end := awaitTask(t, s, s.Snapshot().Tasks[0].ID, func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" })
			want := "aac"
			if tc.externalDefault {
				want = "ac3"
			}
			if end.Status != "complete" {
				t.Fatal(end.Failure)
			}
			if got := strings.TrimSpace(mediaTool(t, "ffprobe", "-v", "error", "-select_streams", "a", "-show_entries", "stream=codec_name", "-of", "default=noprint_wrappers=1:nokey=1", end.Path)); got != want {
				t.Fatalf("published audio %q, want default %q", got, want)
			}
		})
	}
}

func TestExplicitVideoRenditionRequiresVideoStream(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mediaTool(t, "ffmpeg", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=450", "-t", "0.5", "-c:a", "aac", "-f", "mpegts", filepath.Join(dir, "only.ts"))
	for name, body := range map[string]string{
		"clip.m3u8":  "#EXTM3U\n#EXTINF:0.5,\nonly.ts\n#EXT-X-ENDLIST\n",
		"movie.m3u8": "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1200000,RESOLUTION=1280x720,CODECS=\"avc1.4d401f\"\nclip.m3u8\n",
		"movie.mpd":  "<MPD><Period><AdaptationSet contentType='video'><Representation id='720' height='720'><BaseURL>only.ts</BaseURL></Representation></AdaptationSet></Period></MPD>",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(http.FileServer(http.Dir(dir)))
	defer srv.Close()
	for _, name := range []string{"movie.mpd", "movie.m3u8"} {
		s := downloadService(t)
		vs, err := s.FindVideos(t.Context(), srv.URL+"/"+name, application.NetworkSettings{})
		if err != nil || len(vs) != 1 || len(vs[0].Formats) != 1 {
			t.Fatal(vs, err)
		}
		if _, err := s.AddVideos(t.Context(), []application.VideoSelection{{Title: "Movie", Format: vs[0].Formats[0]}}, s.Snapshot().Directory, 0, application.NetworkSettings{}); err != nil {
			t.Fatal(err)
		}
		row := awaitTask(t, s, s.Snapshot().Tasks[0].ID, func(row application.TaskDTO) bool { return row.Status == "complete" || row.Status == "error" })
		if row.Status != "error" || row.Failure != string(application.ErrVideoMerge) {
			t.Errorf("%s exposed audio as a completed video: %s, %s", name, row.Status, row.Failure)
		}
	}
}
