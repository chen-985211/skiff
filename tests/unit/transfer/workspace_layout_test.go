package transfer_test

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/presentation"
	"skiff/internal/contexts/transfer/presentation/i18n"
)

func TestWorkspaceSearchCountSitsAboveFirstCard(t *testing.T) {
	v := presentation.New(nil, presentation.Actions{})
	v.Snapshot.Tasks = []application.TaskDTO{
		{ID: "b", Name: "archive-b.zip", Status: "paused", CanResume: true},
		{ID: "a", Name: "archive-a.zip", Status: "paused", CanResume: true},
	}
	tt := interactionScene(v, 1020, 680)
	for _, tc := range []struct {
		query     string
		engineErr error
		count     string
	}{
		{"archive-a", nil, "1 个结果"},
		{"archive", nil, "2 个结果"},
		{"archive", errors.New("无法连接下载引擎"), "2 个结果"},
	} {
		v.Query, v.EngineError = tc.query, tc.engineErr
		tt.Frame()
		card, okCard := tt.AccessByRole(ui.RoleGroup, "archive-a.zip")
		count, okCount := tt.Find(tc.count)
		if !okCard || !okCount {
			t.Fatalf("missing card or count for %q", tc.query)
		}
		if gap := card.Bounds.Y - (count.Y + count.H); count.X != card.Bounds.X || gap != 12 {
			t.Errorf("query=%q engineErr=%v: count x=%.1f, card x=%.1f, gap=%.1f; want aligned and 12 pt", tc.query, tc.engineErr, count.X, card.Bounds.X, gap)
		}
	}
}

func TestWorkspaceEngineFailureKeepsCardAndSearchCountInPlace(t *testing.T) {
	v := presentation.New(nil, presentation.Actions{})
	v.Ready, v.Query = true, "archive"
	v.Snapshot.Tasks = []application.TaskDTO{{ID: "a", Name: "archive.zip", Status: "complete"}}
	tt := interactionScene(v, 1020, 680)
	card, foundCard := tt.Find("archive.zip")
	count, foundCount := tt.Find("1 个结果")
	if !foundCard || !foundCount {
		t.Fatal("missing card or search count")
	}
	v.EngineError = errors.New("无法连接下载引擎")
	tt.Frame()
	afterCard, _ := tt.Find("archive.zip")
	afterCount, _ := tt.Find("1 个结果")
	if afterCard != card || afterCount != count {
		t.Errorf("engine failure moved card %v → %v or count %v → %v", card, afterCard, count, afterCount)
	}
	if _, ok := tt.Find("关闭提示"); ok {
		t.Error("engine failure created a dismissible global banner")
	}
}

func TestWorkspaceBatchActionAlignsWithBrandAndCardGrid(t *testing.T) {
	v := presentation.New(nil, presentation.Actions{})
	v.Ready = true
	for _, name := range []string{"other.zip", "match-b.zip", "match-a.zip"} {
		v.Snapshot.Tasks = append(v.Snapshot.Tasks, application.TaskDTO{ID: name, Name: name, Status: "paused", CanResume: true})
	}
	tt := interactionScene(v, 800, 800)
	tt.SetTitleBar(ui.TitleBar{Bottom: 33})
	get := func(label string) ui.Rect {
		t.Helper()
		r, found := tt.Find(label)
		if !found {
			t.Fatalf("missing %q", label)
		}
		return r
	}
	for _, size := range []struct {
		width int
		last  string
	}{{800, "match-a.zip"}, {1020, "match-b.zip"}, {1440, "other.zip"}} {
		tt.SetSize(size.width, 800)
		v.Query, v.EngineError = "", nil
		tt.Frame()
		card := get(size.last)
		brand := get("Skiff")
		for _, state := range []struct {
			query     string
			engineErr error
			button    string
		}{
			{"", nil, "继续 3 项"},
			{"match", errors.New("无法连接下载引擎"), "继续 2 项"},
		} {
			v.Query, v.EngineError = state.query, state.engineErr
			tt.Frame()
			button := get(state.button)
			if math.Abs(float64((button.Y+button.H/2)-(brand.Y+brand.H/2))) > 1 || button.X+button.W != card.X+card.W {
				t.Errorf("width %d: button %v, brand %v, grid ends at %.1f", size.width, button, brand, card.X+card.W)
			}
		}
	}
}

func TestWorkspaceCardsKeepTheirSizeAndAlignmentOnResize(t *testing.T) {
	v := presentation.New(nil, presentation.Actions{})
	v.Ready = true
	v.Snapshot.Tasks = []application.TaskDTO{
		{ID: "c", Name: "third.zip", Status: "error"},
		{ID: "b", Name: "second.zip", Status: "paused"},
		{ID: "a", Name: "first.zip", Status: "active", CanPause: true},
	}
	const height = 800
	tt := interactionScene(v, 800, height)
	tt.SetTitleBar(ui.TitleBar{Bottom: 33})
	for _, size := range []struct{ width, columns int }{{800, 1}, {1000, 2}, {1200, 2}, {1440, 3}, {2016, 5}, {830, 1}} {
		tt.SetSize(size.width, height)
		tt.Frame()
		get := func(label string) ui.Rect {
			t.Helper()
			r, ok := tt.Find(label)
			if !ok {
				t.Fatalf("%d: missing %s", size.width, label)
			}
			return r
		}
		card := get("first.zip")
		nav := get("全部任务")
		if card.W != 336 || card.H != 156 || card.Y != nav.Y {
			t.Errorf("%d: card %v, navigation starts at %.1f", size.width, card, nav.Y)
		}
		for i, name := range []string{"second.zip", "third.zip"} {
			next := get(name)
			column, row := (i+1)%size.columns, (i+1)/size.columns
			if next.X != card.X+float32(column)*348 || next.Y != card.Y+float32(row)*168 || next.W != card.W || next.H != card.H {
				t.Errorf("%d: %s at %v, first %v; want column %d row %d", size.width, name, next, card, column, row)
			}
		}
		bar := get("下载工具栏")
		settings := get("设置")
		if bar.X != card.X || bar.Y+bar.H != settings.Y+settings.H || bar.Y+bar.H != height-23 {
			t.Errorf("%d: bottom toolbar %v, card %v, settings %v", size.width, bar, card, settings)
		}
		add := get("新建下载")
		if add.X+add.W != bar.X+bar.W {
			t.Errorf("%d: new download button %v does not meet the right edge of %v", size.width, add, bar)
		}
		search := get("任务搜索")
		if search.X != card.X || search.Y != bar.Y || search.H != bar.H || add.X-(search.X+search.W) != 12 {
			t.Errorf("%d: search %v does not fill the toolbar height or leave a 12 pt gap to %v", size.width, search, add)
		}
		if add.Y != search.Y || add.H != search.H {
			t.Errorf("%d: new download %v and search %v should be equally tall and vertically aligned", size.width, add, search)
		}
	}
}

func TestWorkspaceDownloadSheetSharesTheSearchBarAnchor(t *testing.T) {
	v := presentation.New(nil, presentation.Actions{})
	v.Ready = true
	tt := interactionScene(v, 1020, 680)
	bar, found := tt.AccessByRole(ui.RoleToolbar, "下载工具栏")
	if !found {
		t.Fatal("missing download toolbar")
	}
	trigger := sourceBounds(t, tt, ui.RoleButton, "新建下载")
	if err := tt.Click("新建下载"); err != nil {
		t.Fatal(err)
	}
	sheet, found := tt.AccessByRole(ui.RoleDialog, "")
	if !found || sheet.Bounds.X != bar.Bounds.X || sheet.Bounds.Y+sheet.Bounds.H != bar.Bounds.Y+bar.Bounds.H {
		t.Fatalf("sheet %v does not open from the leading and bottom edges of the search bar %v", sheet.Bounds, bar.Bounds)
	}
	submit := sourceBounds(t, tt, ui.RoleButton, "开始下载")
	if trigger.H != submit.H {
		t.Errorf("new download is %.1f pt high, start download is %.1f pt high", trigger.H, submit.H)
	}
}

func TestWorkspaceSearchAndOpenSheetShareResponsiveWidth(t *testing.T) {
	for _, screenWidth := range []int{660, 800, 1200} {
		v := presentation.New(nil, presentation.Actions{})
		v.Ready = true
		tt := interactionScene(v, screenWidth, 640)
		search := sourceBounds(t, tt, ui.RoleSearch, "任务搜索")
		button := sourceBounds(t, tt, ui.RoleButton, "新建下载")
		wantWidth := min(float32(472), float32(screenWidth)-search.X-26)
		if got := button.X + button.W - search.X; got != wantWidth || search.W != wantWidth-button.W-12 {
			t.Errorf("window %d: search %v button %v, want combined width %v", screenWidth, search, button, wantWidth)
		}
		if err := tt.Click("新建下载"); err != nil {
			t.Fatal(err)
		}
		sheet := sourceBounds(t, tt, ui.RoleDialog, "新建下载")
		if sheet.X != search.X || sheet.W != wantWidth || sheet.X+sheet.W > float32(screenWidth)-26 {
			t.Errorf("window %d: sheet %v, expected width %v", screenWidth, sheet, wantWidth)
		}
	}
}

func TestWorkspaceDockFitsTranslationsWithoutMovingControls(t *testing.T) {
	v := presentation.New(nil, presentation.Actions{})
	v.Ready = true
	var placeholderWidth, actionLabelWidth float32
	tt := ui.NewTesterWith(func(c *ui.Context) {
		placeholder := i18n.Text(c.Locale(), "workspace.searchPlaceholder")
		placeholderWidth, _ = c.MeasureText(0, ui.Span{Text: placeholder, Size: 13})
		actionLabelWidth = 0
		for _, key := range []string{"download.new", "engine.download", "engine.downloading"} {
			w, _ := c.MeasureText(0, ui.Span{Text: i18n.Text(c.Locale(), key), Size: 13, Weight: 600})
			actionLabelWidth = max(actionLabelWidth, w)
		}
		v.Render(c)
	}, 800, 560, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true, ReduceTransparency: true}})
	wantSearch := sourceBounds(t, tt, ui.RoleSearch, "任务搜索")
	wantAdd := sourceBounds(t, tt, ui.RoleButton, "新建下载")
	if wantSearch.W < 1.5*wantAdd.W {
		t.Errorf("search should have at least 50%% more room than the button: %v and %v", wantSearch, wantAdd)
	}
	for _, locale := range i18n.Languages() {
		t.Run(locale, func(t *testing.T) {
			tt.SetLocale(locale)
			tt.Frame()
			search := sourceBounds(t, tt, ui.RoleSearch, i18n.Text(locale, "workspace.searchRegion"))
			add := sourceBounds(t, tt, ui.RoleButton, i18n.Text(locale, "download.new"))
			field := sourceBounds(t, tt, ui.RoleTextField, i18n.Text(locale, "workspace.searchLabel"))
			if search != wantSearch || add != wantAdd {
				t.Errorf("language switch moved controls: search %v → %v, action %v → %v", wantSearch, search, wantAdd, add)
			}
			if field.W < placeholderWidth {
				t.Errorf("search field has %.1f pt for a %.1f pt placeholder", field.W, placeholderWidth)
			}
			const actionChrome = 2*8 + 7 + 15 // Button insets, gap, and icon.
			if add.W-actionChrome < actionLabelWidth {
				t.Errorf("action has %.1f pt for a %.1f pt label", add.W-actionChrome, actionLabelWidth)
			}
		})
	}
}

func TestWorkspaceFirstPaintAndPartialRowUseTheSameColumns(t *testing.T) {
	v := presentation.New(nil, presentation.Actions{})
	v.Ready = true
	for _, name := range []string{"e", "d", "c", "b", "a"} {
		v.Snapshot.Tasks = append(v.Snapshot.Tasks, application.TaskDTO{ID: name, Name: name})
	}
	// A new grid has no previous measurement. Also check the bottom row,
	// where the empty third place must not shift the second card sideways.
	tt := interactionScene(v, 1440, 680)
	top, _ := tt.Find("查看详情 b")
	bottom, _ := tt.Find("查看详情 e")
	if top.X != bottom.X || top.W != bottom.W || top.Y >= bottom.Y {
		t.Errorf("partial row moved its second column: %v -> %v", top, bottom)
	}
	tt = interactionScene(v, 800, 680)
	narrow, _ := tt.Find("查看详情 a")
	if narrow.W != top.W {
		t.Errorf("first paint: header width %.1f, want %.1f", narrow.W, top.W)
	}
}

func TestWorkspaceDetailAlignsWithNavigationAndCollapsesInPlace(t *testing.T) {
	v := presentation.New(nil, presentation.Actions{})
	v.Ready = true
	v.Snapshot.Tasks = []application.TaskDTO{{ID: "a", Name: "one.zip", Status: "active", CanPause: true}}
	tt := interactionScene(v, 1020, 680)
	if err := tt.Click("查看详情 one.zip"); err != nil {
		t.Fatal(err)
	}
	detail, ok := tt.AccessByRole(ui.RoleGroup, "one.zip")
	nav, _ := tt.Find("全部任务")
	if !ok || detail.Bounds.Y != nav.Y {
		t.Fatalf("detail %v, navigation %v", detail.Bounds, nav)
	}
	if _, found := tt.Find("返回任务"); found {
		t.Error("duplicate back button")
	}
	if _, found := tt.Find("收起详情 one.zip"); found {
		t.Error("duplicate close control")
	}
	if _, found := tt.Find("返回任务列表"); !found {
		t.Error("missing return action for active task")
	}
	if err := tt.Click("返回任务列表"); err != nil {
		t.Fatal(err)
	}
	if _, found := tt.Find("查看详情 one.zip"); !found {
		t.Fatal("did not return to card")
	}
}

func TestRenderWorkspaceCategoryContentFadesAcrossFrames(t *testing.T) {
	v := presentation.New(nil, presentation.Actions{})
	v.Ready = true
	v.Snapshot.Tasks = []application.TaskDTO{{ID: "a", Name: "one.zip", Status: "active", Total: 100, Progress: 1}}
	tt := ui.NewTesterWith(v.Render, 1020, 680, ui.TesterOptions{Preferences: ui.Preferences{ReduceTransparency: true}})
	tt.Advance(time.Second)
	track, ok := tt.Find("下载进度")
	if !ok {
		t.Fatal("missing progress track")
	}
	sample := func() uint8 { return tt.Image().RGBAAt(int(track.X+track.W/2), int(track.Y+track.H/2)).R }
	start := sample()
	if err := tt.Click("已暂停"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(90 * time.Millisecond)
	mid := sample()
	tt.Advance(time.Second)
	end := sample()
	if min(start, end) >= mid || mid >= max(start, end) {
		t.Fatalf("category transition skipped intermediate opacity: %d -> %d -> %d", start, mid, end)
	}
}

func TestWorkspaceInterruptExpansionFromEmptySpace(t *testing.T) {
	v := presentation.New(nil, presentation.Actions{})
	v.Ready = true
	v.Snapshot.Tasks = []application.TaskDTO{{ID: "a", Name: "one.zip"}}
	tt := ui.NewTesterWith(v.Render, 1020, 680, ui.TesterOptions{Preferences: ui.Preferences{ReduceTransparency: true}})
	if err := tt.Click("查看详情 one.zip"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(80 * time.Millisecond)
	tt.ClickAt(850, 465)
	if _, ok := tt.Find("查看详情 one.zip"); !ok {
		t.Fatal("clicking the empty workspace did not reverse expansion")
	}
	if err := tt.Click("查看详情 one.zip"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if _, ok := tt.Find("来源"); !ok {
		t.Fatal("collapse could not be reversed")
	}
}

func TestRenderWorkspaceTerminalTracksUseQuietSteelInBothThemes(t *testing.T) {
	for _, dark := range []bool{false, true} {
		for _, status := range []string{"error", "complete"} {
			v := presentation.New(nil, presentation.Actions{})
			progress := 0.5
			if status == "complete" {
				progress = 1
			}
			v.Snapshot.Tasks = []application.TaskDTO{{ID: "a", Name: "file.zip", Status: status, Total: 100, Progress: progress}}
			tt := ui.NewTesterWith(v.Render, 800, 600, ui.TesterOptions{Dark: dark, Preferences: ui.Preferences{ReduceMotion: true, ReduceTransparency: true}})
			r, ok := tt.Find("下载进度")
			if status == "complete" {
				if ok {
					t.Error("completed track still visible")
				}
				continue
			}
			if !ok {
				t.Fatal("missing track")
			}
			col := tt.Image().RGBAAt(int(r.X+r.W*.15), int(r.Y+r.H/2))
			if col.B <= col.R {
				t.Errorf("%s dark=%v: unexpected track color %v", status, dark, col)
			}
		}
	}
}

func TestWorkspaceCardBodyOpensDetailAndKeepsActionsIndependent(t *testing.T) {
	revealed := ""
	v := presentation.New(nil, presentation.Actions{Reveal: func(path string) error { revealed = path; return nil }})
	v.Ready = true
	v.Snapshot.Tasks = []application.TaskDTO{{ID: "a", Name: "one.zip", Status: "active", Path: "/downloads/one.zip", CanPause: true, Total: 100, Progress: .4}}
	tt := interactionScene(v, 1020, 680)
	if err := tt.Click("在文件夹中显示"); err != nil {
		t.Fatal(err)
	}
	if revealed != "/downloads/one.zip" || tt.HasText("来源") {
		t.Fatal("file action opened details or failed to reveal")
	}
	for _, region := range []string{"background", "progress"} {
		r, _ := tt.Find("one.zip")
		x, y := r.X+r.W-12, r.Y+r.H-14
		if region == "progress" {
			bar, _ := tt.Find("下载进度")
			x, y = bar.X+bar.W/2, bar.Y+bar.H/2
		}
		tt.ClickAt(x, y)
		if !tt.HasText("来源") {
			t.Fatalf("%s did not open details", region)
		}
		if _, ok := tt.Find("移除任务（保留文件）"); ok {
			t.Fatal("detail exposes remove action")
		}
		if err := tt.Click("返回任务列表"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWorkspaceCardContentAlignsAcrossPreviewAndDetail(t *testing.T) {
	v := presentation.New(nil, presentation.Actions{})
	v.Ready = true
	v.Snapshot.Tasks = []application.TaskDTO{{ID: "a", Name: "photo.jpg", Status: "complete", Total: 8388608, URL: "https://example.org/photo.jpg", Path: "/downloads/photo.jpg"}}
	// The translucent card has a different border inset from its opaque fallback.
	tt := ui.NewTesterWith(v.Render, 1020, 680, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	get := func(label string) ui.Rect {
		t.Helper()
		r, ok := tt.Find(label)
		if !ok {
			t.Fatal(label)
		}
		return r
	}
	size := get("8.0 MB")
	action := get("查看文件详情")
	if err := tt.Click("查看详情 photo.jpg"); err != nil {
		t.Fatal(err)
	}
	detailSize := get("8.0 MB")
	source := get("https://example.org/photo.jpg")
	path := get("/downloads/photo.jpg")
	back := get("返回任务列表")
	status, ok := tt.AccessByRole(ui.RoleStatus, "已完成")
	if !ok {
		t.Fatal("completed detail needs a read-only completion badge")
	}
	badge := status.Bounds
	if size.X != detailSize.X || detailSize.X != source.X || path.X != source.X || action.X != badge.X || badge.W > 104 {
		t.Fatalf("preview size %v action %v; detail size %v source %v path %v status %v", size, action, detailSize, source, path, badge)
	}
	card, _ := tt.AccessByRole(ui.RoleGroup, "photo.jpg")
	if back.X+back.W != card.Bounds.X+card.Bounds.W-16 || back.Y+back.H > source.Y {
		t.Errorf("back button should be in the upper right: %v in %v", back, card.Bounds)
	}
	// Each row centers a Chinese label beside a Latin value. The taller font
	// determines the row bounds and can differ across operating systems.
	sourceLabel, pathLabel := get("来源"), get("位置")
	sourceTop := min(source.Y, sourceLabel.Y)
	sourceBottom := max(source.Y+source.H, sourceLabel.Y+sourceLabel.H)
	pathTop := min(path.Y, pathLabel.Y)
	pathBottom := max(path.Y+path.H, pathLabel.Y+pathLabel.H)
	if gap := sourceTop - (card.Bounds.Y + 16 + 44); gap != 16 {
		t.Errorf("space between heading and fields = %.1f, want 16", gap)
	}
	rowGap := pathTop - sourceBottom
	actionGap := badge.Y - pathBottom
	bottom := card.Bounds.Y + card.Bounds.H - (badge.Y + badge.H)
	if rowGap != 6 || actionGap < 16 || bottom != 16 {
		t.Errorf("detail gaps: between fields %.1f, before actions %.1f, below actions %.1f", rowGap, actionGap, bottom)
	}
	tt.ClickAt(badge.X+badge.W/2, badge.Y+badge.H/2)
	if !tt.HasText("来源") {
		t.Fatal("clicking the completion status closed the detail")
	}
	if err := tt.Click("返回任务列表"); err != nil || tt.HasText("来源") {
		t.Fatal("header back button did not close the detail", err)
	}
}

func TestWorkspaceDetailFieldsStayInPlaceWhenDownloadCompletes(t *testing.T) {
	v := presentation.New(nil, presentation.Actions{})
	v.Snapshot.Tasks = []application.TaskDTO{{
		ID: "a", Name: "photo.jpg", URL: "https://example.org/photo.jpg", Path: "/downloads/photo.jpg",
		Status: "active", CanPause: true, Total: 100, Completed: 54, Progress: .54,
	}}
	tt := interactionScene(v, 1020, 680)
	if err := tt.Click("查看详情 photo.jpg"); err != nil {
		t.Fatal(err)
	}
	task := &v.Snapshot.Tasks[0]
	var source, path ui.Rect
	back, _ := tt.Find("返回任务列表")
	for _, status := range []string{"active", "paused", "complete"} {
		task.Status, task.CanPause, task.CanResume = status, status == "active", status == "paused"
		if status == "complete" {
			task.Completed, task.Progress = task.Total, 1
		}
		tt.Frame()
		if r, ok := tt.Find("返回任务列表"); !ok || r != back {
			t.Errorf("%s: back button moved from %v to %v", status, back, r)
		}
		src, hasSource := tt.Find(task.URL)
		dst, hasPath := tt.Find(task.Path)
		if !hasSource || !hasPath {
			t.Fatalf("%s: missing source or destination", status)
		}
		if status == "active" {
			source, path = src, dst
		} else if src != source || dst != path {
			t.Errorf("%s: fields moved from %v, %v to %v, %v", status, source, path, src, dst)
		}
		track, hasTrack := tt.Find("下载进度")
		if status == "complete" {
			if hasTrack {
				t.Error("completed task still shows a progress bar")
			}
		} else if !hasTrack || track.Y <= dst.Y+dst.H {
			t.Errorf("%s: progress bar %v must sit below destination %v", status, track, dst)
		}
	}
}
