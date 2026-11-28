//go:build integration

package transfer_test

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/infrastructure/aria2"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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

func TestDASHKeepsFractionalPeriodWhenCountingSegments(t *testing.T) {
	for _, tc := range []struct {
		period, manifest    string
		scale, ticks, count int
	}{{"", "PT2.4S", 1000, 2000, 2}, {"PT0.4S", "PT2S", 1000, 200, 2}, {"PT0.07S", "", 1000, 10, 7},
		{"PT590.590S", "", 1000000000, 2002000000, 295}, {"PT6.000000003S", "", 1000000000, 2000000001, 3}} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `<MPD mediaPresentationDuration="%s"><Period duration="%s"><AdaptationSet contentType="video"><SegmentTemplate timescale="%d" duration="%d" media="part-$Number$.m4s"/><Representation id="v"/></AdaptationSet></Period></MPD>`, tc.manifest, tc.period, tc.scale, tc.ticks)
		}))
		vs, err := aria2.ReadVideos(t.Context(), s.URL+"/movie.mpd", application.NetworkSettings{})
		s.Close()
		if err != nil || len(vs) != 1 || len(vs[0].Formats) != 1 {
			t.Fatalf("discovery: %v %v", vs, err)
		}
		parts := vs[0].Formats[0].Plan.Tracks[0]
		if len(parts) != tc.count || parts[len(parts)-1] != fmt.Sprintf("%s/part-%d.m4s", s.URL, tc.count) {
			t.Errorf("period %q, MPD %q: got %d segments, want %d", tc.period, tc.manifest, len(parts), tc.count)
		}
	}
}

func TestVideoMetadataSurvivesPlayerPlaceholders(t *testing.T) {
	for _, tc := range []struct {
		name, html string
		want       []string
	}{
		{"empty player", `<video></video><script type="application/ld+json">{"@type":"VideoObject","contentUrl":"a.mp4"}</script>`, []string{"a.mp4"}},
		{"Open Graph fallback", `<video src="blob:stream"></video><meta property="og:video" content="b.mp4">`, []string{"b.mp4"}},
		{"deduplicated sources", `<video src="a.mp4"></video><script type="application/ld+json">[{"@type":"VideoObject","contentUrl":"a.mp4"},{"@type":"VideoObject","contentUrl":"b.mp4"},{"@type":"VideoObject","contentUrl":"b.mp4"}]</script><meta property="og:video" content="b.mp4">`, []string{"a.mp4", "b.mp4"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, "<html>"+tc.html+"</html>")
			}))
			defer srv.Close()
			items, err := aria2.ReadVideos(t.Context(), srv.URL, application.NetworkSettings{})
			if err != nil || len(items) != len(tc.want) {
				t.Fatalf("videos = %v, want %v (%v)", items, tc.want, err)
			}
			for i, name := range tc.want {
				if len(items[i].Formats) != 1 || items[i].Formats[0].URL != srv.URL+"/"+name {
					t.Fatalf("video %d = %+v", i, items[i])
				}
			}
		})
	}
}

func TestOnlyPlayableVideoKeepsPageMetadataAndPlaceholder(t *testing.T) {
	for _, player := range []string{`<video src="lecture.mp4"></video>`, `<video id="selected"><track kind="captions" src="lecture.vtt"></video><meta property="og:video" content="lecture.mp4">`} {
		mux := http.NewServeMux()
		mux.HandleFunc("/page", func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `<html><meta property="og:title" content="Lecture"><meta property="og:image" content="/poster.png">`+player+`<meta property="og:video" content="/embed/lecture"></html>`)
		})
		mux.HandleFunc("/poster.png", func(w http.ResponseWriter, _ *http.Request) { _ = png.Encode(w, image.NewRGBA(image.Rect(0, 0, 2, 2))) })
		srv := httptest.NewServer(mux)
		items, err := aria2.ReadVideos(t.Context(), srv.URL+"/page#selected", application.NetworkSettings{})
		srv.Close()
		if err != nil || len(items) != 1 || items[0].Title != "Lecture" || items[0].Poster == nil {
			t.Fatalf("playable result metadata: %+v %v", items, err)
		}
		if strings.Contains(player, "track") && (!items[0].Target || len(items[0].Subtitles) != 1) {
			t.Fatal("lost placeholder association", items)
		}
	}
}

func TestSlowPostersDoNotConsumeVideoDiscovery(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/page", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "<html>")
		for i := range 44 {
			fmt.Fprintf(w, "<video src='v%d.mp4' poster='p%d.jpg'></video>", i, i)
		}
		fmt.Fprint(w, "</html>")
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	vs, err := aria2.ReadVideos(ctx, srv.URL+"/page", application.NetworkSettings{})
	if err != nil || len(vs) != 44 || vs[43].Formats[0].URL != srv.URL+"/v43.mp4" {
		t.Fatalf("playable entries %d, %v", len(vs), err)
	}
}

func TestSlowOptionalHLSSubtitleKeepsVideoAndOtherCaptions(t *testing.T) {
	t.Parallel()
	var videoRead atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/master.m3u8", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "#EXTM3U\n#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID=\"s\",LANGUAGE=\"fr\",URI=\"slow.m3u8\"\n#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID=\"s\",LANGUAGE=\"en\",URI=\"en.m3u8\"\n#EXT-X-STREAM-INF:BANDWIDTH=500,SUBTITLES=\"s\"\nvideo.m3u8\n")
	})
	mux.HandleFunc("/video.m3u8", func(w http.ResponseWriter, _ *http.Request) {
		videoRead.Store(true)
		fmt.Fprint(w, "#EXTM3U\n#EXTINF:2,\nscene.ts\n#EXT-X-ENDLIST\n")
	})
	mux.HandleFunc("/slow.m3u8", func(w http.ResponseWriter, r *http.Request) {
		if !videoRead.Load() {
			t.Error("optional caption was fetched before the playable track")
		}
		<-r.Context().Done()
	})
	mux.HandleFunc("/en.m3u8", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "#EXTM3U\n#EXTINF:2,\nen.vtt\n#EXT-X-ENDLIST\n")
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	defer cancel()
	source := srv.URL + "/master.m3u8"
	vs, err := aria2.ReadVideos(ctx, source, application.NetworkSettings{})
	if err != nil || len(vs) != 1 || len(vs[0].Formats) != 1 || len(vs[0].Subtitles) != 1 {
		t.Fatalf("lost playable media or available captions: %+v, %v", vs, err)
	}
	sub := vs[0].Subtitles[0]
	if sub.Language != "en" || sub.Plan == nil || sub.Plan.SourcePage != source || sub.Plan.Tracks[0][0] != srv.URL+"/en.vtt" {
		t.Fatal("caption recovery plan", sub)
	}
}

func TestDASHInheritsPeriodTemplate(t *testing.T) {
	for _, tc := range []struct {
		name, set, rep string
		want           []string
	}{
		{"period", "", "", []string{"/init-v", "/segment-4", "/segment-5"}},
		{"explicit zero offset", "<SegmentTemplate presentationTimeOffset='4000'/>", "<SegmentTemplate presentationTimeOffset='0'/>", []string{"/init-v", "/segment-4", "/segment-5"}},
		{"nested overrides", "<SegmentTemplate startNumber='9' initialization='set-init'/>", "<SegmentTemplate media='r-$Number$' startNumber='0'/>", []string{"/set-init", "/r-0", "/r-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, "<MPD><Period duration='PT4S'><SegmentTemplate timescale='1000' duration='2000' startNumber='4' initialization='init-$RepresentationID$' media='segment-$Number$'/><AdaptationSet contentType='video'>%s<Representation id='v'>%s</Representation></AdaptationSet></Period></MPD>", tc.set, tc.rep)
			}))
			defer srv.Close()
			items, err := aria2.ReadVideos(t.Context(), srv.URL+"/clip.mpd", application.NetworkSettings{})
			if err != nil || len(items) != 1 || len(items[0].Formats) != 1 {
				t.Fatalf("discovery: %v, %v", items, err)
			}
			want := make([]string, len(tc.want))
			for i, path := range tc.want {
				want[i] = srv.URL + path
			}
			if got := items[0].Formats[0].Plan.Tracks[0]; !slices.Equal(got, want) {
				t.Fatalf("segments = %v, want %v", got, want)
			}
		})
	}
}

func TestDASHInheritsPeriodSegmentList(t *testing.T) {
	for _, tc := range []struct {
		name, set, rep string
		want           []string
	}{
		{"period list", "", "", []string{"init.mp4", "one.m4s", "two.m4s"}},
		{"adaptation initialization", "<SegmentList><Initialization sourceURL='set.mp4'/></SegmentList>", "", []string{"set.mp4", "one.m4s", "two.m4s"}},
		{"representation segments", "", "<SegmentList><SegmentURL media='replacement.m4s'/></SegmentList>", []string{"init.mp4", "replacement.m4s"}},
		{"self-initializing segments", "", "<SegmentList><Initialization/><SegmentURL media='standalone.mp4'/></SegmentList>", []string{"standalone.mp4"}},
		{"representation template", "", "<SegmentTemplate duration='2' initialization='rep.mp4' media='v-$Number$.m4s'/>", []string{"rep.mp4", "v-1.m4s"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, "<MPD><Period duration='PT2S'><BaseURL>movie/</BaseURL><SegmentList><Initialization sourceURL='init.mp4'/><SegmentURL media='one.m4s'/><SegmentURL media='two.m4s'/></SegmentList><AdaptationSet contentType='video'>%s<Representation id='v'><BaseURL>hd/</BaseURL>%s</Representation></AdaptationSet></Period></MPD>", tc.set, tc.rep)
			}))
			defer server.Close()
			vs, err := aria2.ReadVideos(t.Context(), server.URL+"/clip.mpd", application.NetworkSettings{})
			if err != nil || len(vs) != 1 || len(vs[0].Formats) != 1 {
				t.Fatal("missing rendition", vs, err)
			}
			var want []string
			for _, name := range tc.want {
				want = append(want, server.URL+"/movie/hd/"+name)
			}
			if got := vs[0].Formats[0].Plan.Tracks[0]; !slices.Equal(got, want) {
				t.Fatalf("resolved segments %v, want %v", got, want)
			}
		})
	}
}
