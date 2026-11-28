//go:build integration

package transfer_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/infrastructure/aria2"
	"strings"
	"testing"
)

func TestMediaManifestReadErrorsDescribeTheResource(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/master.m3u8":
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\nshort.m3u8\n")
			return
		case "/audio-master.m3u8":
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"a\",NAME=\"audio\",URI=\"large.m3u8\"\n#EXT-X-STREAM-INF:BANDWIDTH=1,AUDIO=\"a\"\nvalid.m3u8\n")
			return
		case "/valid.m3u8":
			fmt.Fprint(w, "#EXTM3U\n#EXTINF:1,\nvideo.ts\n#EXT-X-ENDLIST\n")
			return
		}
		if r.URL.Path == "/short.m3u8" {
			w.Header().Set("Content-Length", "1024")
			fmt.Fprint(w, "#EXTM3U")
			return
		}
		fmt.Fprint(w, strings.Repeat("x", (2<<20)+1))
	}))
	defer srv.Close()
	_, err := aria2.ReadVideos(t.Context(), srv.URL+"/short.m3u8", application.NetworkSettings{})
	if !errors.Is(err, io.ErrUnexpectedEOF) || application.CodeOf(err) != application.ErrVideoManifestRead {
		t.Errorf("truncated manifest: %v", err)
	}
	_, err = aria2.ReadVideos(t.Context(), srv.URL+"/large.mpd", application.NetworkSettings{})
	if application.CodeOf(err) != application.ErrVideoManifestSize {
		t.Errorf("oversized manifest: %v", err)
	}
	for path, want := range map[string]application.ErrorCode{"/master.m3u8": application.ErrVideoManifestRead, "/audio-master.m3u8": application.ErrVideoManifestSize} {
		_, err := aria2.ReadVideos(t.Context(), srv.URL+path, application.NetworkSettings{})
		if application.CodeOf(err) != want || (want == application.ErrVideoManifestRead && !errors.Is(err, io.ErrUnexpectedEOF)) {
			t.Errorf("%s lost child manifest error: %v", path, err)
		}
	}
}
