//go:build integration

package transfer_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"testing"

	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/infrastructure/aria2"
)

func TestGitHubReleaseAttachmentsMatchAllPublishedAssets(t *testing.T) {
	const repo = "/chen-985211/cleancode"
	const release = repo + "/releases/tag/v0.1.26"
	const list = repo + "/releases/expanded_assets/v0.1.26"
	const downloads = repo + "/releases/download/v0.1.26/"
	const archive = repo + "/archive/refs/tags/v0.1.26"
	uploaded := []string{
		"CleanCode-0.1.26-linux-amd64.deb", "CleanCode-0.1.26-linux-x86_64.AppImage",
		"CleanCode-0.1.26-mac-universal.dmg", "CleanCode-0.1.26-mac-universal.dmg.blockmap",
		"CleanCode-0.1.26-mac-universal.zip", "CleanCode-0.1.26-mac-universal.zip.blockmap",
		"CleanCode-0.1.26-win-x64.exe", "CleanCode-0.1.26-win-x64.exe.blockmap",
		"latest-linux.yml", "latest-mac.yml", "latest.yml", "SHA256SUMS.txt",
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Host != "github.com" {
			t.Errorf("unexpected host during discovery: %s", r.Host)
			http.NotFound(w, r)
			return
		}
		switch r.URL.Path {
		case release:
			fmt.Fprintf(w, `<a href="%[1]s">v0.1.26</a>
				<a href="%[2]s/compare/v0.1.26...main">1 commit</a>
				<a href="%[2]s/tree/v0.1.26">v0.1.26</a>
				<a href="%[2]s/compare/v0.1.25...v0.1.26">Full changelog</a>
				<a href="http://github.com">GitHub</a><a href="http://support.github.com">Contact</a>
				<include-fragment src="%[2]s/refs?tag_name=v0.1.26"></include-fragment>
				<include-fragment src="http://github.com%[3]s" loading="lazy"></include-fragment>`, release, repo, list)
		case list:
			for _, name := range uploaded {
				fmt.Fprintf(w, `<a href="%s%s"><span>%s</span></a>`, downloads, name, name)
			}
			fmt.Fprintf(w, `<a href="%[1]s.zip">Source code (zip)</a>
				<a href="%[1]s.tar.gz">Source code (tar.gz)</a>`, archive)
		default:
			t.Errorf("unexpected request during discovery: %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer proxy.Close()

	network := application.NetworkSettings{Mode: "manual", Proxy: proxy.URL}
	files, err := aria2.ReadAttachments(t.Context(), "http://github.com"+release+"#assets", network)
	if err != nil || len(files) != 14 {
		t.Fatalf("want 12 uploaded files and 2 source archives, got %+v, err=%v", files, err)
	}
	check := func(i int, title, route string) {
		t.Helper()
		f := files[i]
		if f.URL != "http://github.com"+route || f.Filename != path.Base(route) || f.Title != title || f.Occurrences != 1 {
			t.Errorf("attachment %d: got %+v, want %q at %s", i, f, title, route)
		}
	}
	for i, name := range uploaded {
		check(i, name, downloads+name)
	}
	check(12, "Source code (zip)", archive+".zip")
	check(13, "Source code (tar.gz)", archive+".tar.gz")
}

func TestGitHubReleaseAttachmentRoutes(t *testing.T) {
	const repo = "/Owner/Project"
	const tag = "build%2Fv1.2"
	const list = repo + "/releases/expanded_assets/" + tag
	const download = repo + "/releases/download/" + tag + "/SHA256SUMS"
	const archive = repo + "/archive/refs/tags/" + tag + ".zip"
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.EscapedPath() {
		case repo + "/releases/latest":
			http.Redirect(w, r, repo+"/releases/tag/"+tag, http.StatusFound)
		case repo + "/releases/tag/" + tag:
			fmt.Fprintf(w, `<include-fragment src="http://example.invalid%[1]s"></include-fragment>
				<include-fragment src="/Owner/Project/releases/expanded_assets/v1.1"></include-fragment>
				<include-fragment src="%[1]s"></include-fragment>`, list)
		case list:
			if r.Host != "github.com" {
				t.Errorf("unexpected asset list host: %s", r.Host)
			}
			fmt.Fprintf(w, `<a href="%[1]s">Checksums</a><a href="%[2]s">Source code (zip)</a>
				<a href="%[3]s/compare/v1.1...v1.2">Compare</a>
				<a href="%[3]s/releases/download/v1.1/old.zip">Previous release</a>
				<a href="http://example.invalid%[2]s">Other site</a>`, download, archive, repo)
		default:
			t.Errorf("unexpected request: %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer proxy.Close()
	network := application.NetworkSettings{Mode: "manual", Proxy: proxy.URL}
	for _, entry := range []string{repo + "/releases/latest", list} {
		files, err := aria2.ReadAttachments(t.Context(), "http://github.com"+entry, network)
		if err != nil || len(files) != 2 || files[0].URL != "http://github.com"+download || files[1].URL != "http://github.com"+archive {
			t.Errorf("%s: got %+v, err=%v", entry, files, err)
		}
	}
}

func TestGitHubReleaseAttachmentListFailure(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/org/repo/releases/tag/v1.2":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<a href="/org/repo/tree/v1.2">Tag</a>
				<include-fragment src="/org/repo/releases/expanded_assets/v1.2"></include-fragment>`)
		case "/org/repo/releases/expanded_assets/v1.2":
			w.WriteHeader(http.StatusForbidden)
		default:
			t.Errorf("unexpected request: %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer proxy.Close()
	network := application.NetworkSettings{Mode: "manual", Proxy: proxy.URL}
	files, err := aria2.ReadAttachments(t.Context(), "http://github.com/org/repo/releases/tag/v1.2", network)
	if len(files) != 0 || !errors.Is(err, application.ErrDownloadAuthorization) {
		t.Fatalf("got %+v, err=%v", files, err)
	}
}
