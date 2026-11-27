//go:build integration

package transfer_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/infrastructure/aria2"
	"testing"
)

func TestVideoPageMetadataAndExplicitSelection(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/course", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<html><base href="/files/"><video id="intro" src="intro.mp4"></video><video id="talk"><source type='video/mp4; codecs="avc1"' src="deliver.aspx?id=2#preview"><track kind="captions" srclang="en" src="transcript.vtt"></video><script type="application/ld+json">{"@graph":[{"@type":"VideoObject","name":"Lesson 2","duration":"PT17M5S","contentUrl":"deliver.aspx?id=2"}]}</script></html>`)
	})
	mux.HandleFunc("/live.m3u8", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "#EXTM3U\n#EXTINF:3,\na.ts\n") })
	mux.HandleFunc("/master-live.m3u8", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=200\nlive.m3u8\n")
	})
	mux.HandleFunc("/protected.m3u8", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "#EXTM3U\n#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"key\"\n#EXTINF:3,\na.ts\n#EXT-X-ENDLIST\n")
	})
	s := httptest.NewServer(mux)
	defer s.Close()
	items, e := aria2.ReadVideos(t.Context(), s.URL+"/course#talk", application.NetworkSettings{})
	if e != nil || len(items) != 2 {
		t.Fatalf("%d videos, %v", len(items), e)
	}
	v := items[1]
	if items[0].Target || !v.Target || v.Title != "Lesson 2" || v.Duration != 1025 || v.Formats[0].URL != s.URL+"/files/deliver.aspx?id=2" || v.Subtitles[0].URL != s.URL+"/files/transcript.vtt" {
		t.Fatalf("wrong page metadata: %+v", v)
	}
	for _, path := range []string{"/live.m3u8", "/protected.m3u8", "/master-live.m3u8"} {
		v, e := aria2.ReadVideos(t.Context(), s.URL+path, application.NetworkSettings{})
		if len(v) != 0 || !errors.Is(e, application.ErrVideoSource) {
			t.Fatalf("%s: %+v %v", path, v, e)
		}
	}
}
