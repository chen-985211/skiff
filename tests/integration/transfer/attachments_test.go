//go:build integration

package transfer_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/infrastructure/aria2"
	"skiff/internal/contexts/transfer/infrastructure/persistence"
	"skiff/internal/contexts/transfer/presentation"
)

func TestWebAttachmentPDFSelectionAcceptance(t *testing.T) {
	var zipRequests atomic.Int32
	holdFirst := make(chan struct{})
	releaseFirst := sync.OnceFunc(func() { close(holdFirst) })
	mux := http.NewServeMux()
	mux.HandleFunc("/course", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/lessons/index.html", http.StatusFound)
	})
	mux.HandleFunc("/lessons/index.html", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<base href="../files/"><a href="one.pdf">第一讲</a>
        <a href="two.pdf#p1"><b>第二讲</b></a><a href="two.pdf">重复入口</a>
        <a href="handout?id=3" download="three.pdf">第三讲</a><a href="extra.zip">压缩包</a>
        <a href="/detail.html">讲义详情</a>`)
	})
	mux.HandleFunc("/files/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/files/one.pdf" {
			select {
			case <-holdFirst:
			case <-r.Context().Done():
				return
			}
		}
		if r.URL.Path == "/files/extra.zip" {
			zipRequests.Add(1)
		}
		fmt.Fprint(w, "attachment "+r.URL.Path)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	defer releaseFirst()
	svc := downloadService(t)
	dir := svc.Snapshot().Directory
	if _, err := svc.Add(t.Context(), server.URL+"/files/one.pdf", dir); err != nil {
		t.Fatal(err)
	}
	dispatch := make(chan func(), 1)
	v := presentation.New(svc, presentation.Actions{Context: t.Context(), Dispatch: func(fn func()) { dispatch <- fn }})
	v.Snapshot = svc.Snapshot()
	v.OpenNew()
	scene := ui.NewTesterWith(v.Render, 800, 560, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true, ReduceTransparency: true}})
	click := func(label string) {
		t.Helper()
		if err := scene.Click(label); err != nil {
			t.Fatalf("%s: %v; visible: %v", label, err, scene.Texts())
		}
		scene.Frame()
	}
	receive := func() {
		t.Helper()
		select {
		case f := <-dispatch:
			f()
			scene.Frame()
		case <-time.After(10 * time.Second):
			t.Fatal("no completion")
		}
	}
	click("下载链接")
	scene.Type(server.URL + "/course")
	click("查找网页内容")
	click("查找附件")
	receive()
	if !scene.HasText("已在队列") || !scene.HasText("第二讲") || !scene.HasText("two.pdf") {
		t.Fatalf("attachment preview: %v", scene.Texts())
	}
	click("按类型勾选")
	click("PDF")
	click("开始下载")
	receive()
	if !scene.HasText("新增 2 · 重复 2 · 无效 0") || v.DialogOpen {
		t.Fatalf("wrong batch summary: %v", scene.Texts())
	}
	if len(v.Snapshot.Tasks) != 3 || zipRequests.Load() != 0 {
		t.Fatalf("unexpected tasks or ZIP requests: %+v / %d", v.Snapshot.Tasks, zipRequests.Load())
	}
	releaseFirst()
	want := map[string]string{"one.pdf": "attachment /files/one.pdf", "two.pdf": "attachment /files/two.pdf", "three.pdf": "attachment /files/handout"}
	for _, task := range v.Snapshot.Tasks {
		done := awaitTask(t, svc, task.ID, func(t application.TaskDTO) bool { return t.Status == "complete" })
		name := filepath.Base(done.Path)
		contents, err := os.ReadFile(filepath.Join(dir, name))
		expected, ok := want[name]
		if err != nil || !ok || string(contents) != expected {
			t.Fatalf("wrong downloaded file %s: %q %v", name, contents, err)
		}
		delete(want, name)
	}
	t.Log("PDF selection: 2 new, 2 duplicates, 3 PDF files verified, 0 ZIP requests")
}

func TestSearchHistoryKeepsOriginalPageAcrossRestartAndForgetsIt(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/course", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/resources", http.StatusFound) })
	mux.HandleFunc("/resources", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `<a href="/files/course.pdf">Handout</a>`) })
	server := httptest.NewServer(mux)
	defer server.Close()
	_, client, state := downloadServiceWithClient(t)
	queue := filepath.Join(state, "tasks.json")
	dir := t.TempDir()
	if err := os.WriteFile(queue, []byte(`{"Version":1,"RecentLinks":[{"URL":"https://old.test/asset.zip","Name":"asset.zip"}],"Tasks":[{"ID":"0000000000000011","URL":"https://old.test/asset.zip","Name":"asset.zip","Status":"complete"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	open := func() *application.Service {
		s := application.New(client, persistence.Repository{Path: queue}, dir, nil, application.WithAttachmentReader(aria2.ReadAttachments))
		if err := s.Open(t.Context()); err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	if s.Snapshot().SearchHistory[0].URL != "" {
		t.Fatal("old downloads became search history")
	}
	url := server.URL + "/course?semester=1"
	files, err := s.FindAttachments(t.Context(), url, application.NetworkSettings{})
	if err != nil || len(files) != 1 {
		t.Fatalf("search: %v, %v", files, err)
	}
	s = open()
	if got := s.Snapshot().SearchHistory; got[0].URL != url || got[0].Video || got[1].URL != "" {
		t.Fatalf("restored wrong source: %+v", got)
	}
	if err := s.ForgetPageSearch(t.Context(), url); err != nil {
		t.Fatal(err)
	}
	if snap := open().Snapshot(); snap.SearchHistory[0].URL != "" || len(snap.Tasks) != 1 {
		t.Fatalf("deleted entry returned or queue changed: %+v", snap)
	}
}
