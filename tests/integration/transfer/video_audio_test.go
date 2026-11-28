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
