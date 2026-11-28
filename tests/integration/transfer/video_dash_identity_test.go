//go:build integration

package transfer_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/infrastructure/aria2"
	"sync/atomic"
	"testing"
)

func TestDASHSelectionSurvivesManifestReordering(t *testing.T) {
	for _, withIDs := range []bool{true, false} {
		t.Run(fmt.Sprintf("ids-%t", withIDs), func(t *testing.T) {
			var reverse atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, "<MPD><Period><AdaptationSet id='visual' contentType='video'>")
				heights := []int{720, 1080}
				if reverse.Load() {
					heights = []int{1080, 720}
				}
				for _, h := range heights {
					attr := ""
					if withIDs {
						attr = fmt.Sprintf("id='v%d'", h)
					}
					// The two anonymous renditions even share the same initialization URL.
					fmt.Fprintf(w, "<Representation %s height='%d'><SegmentList><Initialization sourceURL='init'/><SegmentURL media='%d.m4s'/></SegmentList></Representation>", attr, h, h)
				}
				fmt.Fprint(w, "</AdaptationSet></Period></MPD>")
			}))
			defer srv.Close()
			read := func() map[int]string {
				vs, err := aria2.ReadVideos(t.Context(), srv.URL+"/movie.mpd", application.NetworkSettings{})
				if err != nil || len(vs) != 1 || len(vs[0].Formats) != 2 {
					t.Fatal(vs, err)
				}
				ids := map[int]string{}
				for _, f := range vs[0].Formats {
					ids[f.Height] = f.URL
				}
				return ids
			}
			before := read()
			reverse.Store(true)
			after := read()
			if after[720] == after[1080] || before[720] != after[720] || before[1080] != after[1080] {
				t.Fatalf("reordered rendition keys %v -> %v", before, after)
			}
		})
	}
}
