//go:build integration

package transfer_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/infrastructure/aria2"
)

func TestReadAttachmentPageUsesHTMLFileHintsAndSkipsNavigation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<a download="讲义.pdf" href="/get?id=2&amp;k=3">第 <b>二</b> 讲</a>
        <a href="/archive.ZIP#section"><img alt="练习素材包"></a>
        <a href="/archive.ZIP#other">重复</a>
        <a href="/paper" type="application/pdf">讲义正文</a>
        <a href="/lesson.php">讲义详情</a><a href="javascript:void(0)">more</a>
        <a href="file:///private/example.pdf">local</a><a href="#x">fragment</a>
        <a href="/">首页</a><a href="/files.pdf/">目录</a>`)
	}))
	defer srv.Close()
	files, err := aria2.ReadAttachments(t.Context(), srv.URL, application.NetworkSettings{Mode: "direct"})
	if err != nil || len(files) != 3 {
		t.Fatalf("files=%+v err=%v", files, err)
	}
	if f := files[0]; f.Filename != "讲义.pdf" || f.Title != "第 二 讲" || f.URL != srv.URL+"/get?id=2&k=3" || f.Type != "PDF" {
		t.Fatal(f)
	}
	if f := files[1]; f.Occurrences != 2 || f.URL != srv.URL+"/archive.ZIP" || f.Title != "练习素材包" {
		t.Fatal(f)
	}
	if files[2].Type != "PDF" {
		t.Fatal(files[2])
	}
}

func TestReadAttachmentPageHandlesEmptyNonHTMLAndHTTPFailure(t *testing.T) {
	for _, tc := range []struct {
		name, contentType, body string
		status                  int
		want                    error
	}{
		{"detail links only", "text/html", "<a href='/detail/1'>More</a>", 200, nil},
		{"direct file", "application/pdf", "%PDF-", 200, application.ErrAttachmentPageType},
		{"missing page", "text/html", "missing", 404, application.ErrDownloadNotFound},
		{"oversize page", "text/html", strings.Repeat(" ", (4<<20)+1), 200, application.ErrAttachmentPageSize},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			files, err := aria2.ReadAttachments(t.Context(), srv.URL, application.NetworkSettings{Mode: "direct"})
			if len(files) != 0 || !errors.Is(err, tc.want) {
				t.Fatalf("files=%v err=%v want %v", files, err, tc.want)
			}
		})
	}
}
