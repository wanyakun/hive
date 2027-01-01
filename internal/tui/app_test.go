package tui

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/wanyakun/hive/internal/bootstrap"
	"github.com/wanyakun/hive/internal/daemon"
	"github.com/wanyakun/hive/internal/store"
)

type fakeCall struct {
	method string
	params any
}

type fakeBoardClient struct {
	mu       sync.Mutex
	calls    []fakeCall
	status   store.SessionStatus
	posts    []store.BoardPost
	events   []store.TurnEvent
	sessions []store.Session
}

func (f *fakeBoardClient) Call(_ context.Context, method string, params any, out any) error {
	f.mu.Lock()
	f.calls = append(f.calls, fakeCall{method: method, params: params})
	var src any
	if out != nil {
		switch method {
		case "session.status":
			src = f.status
		case "board.read":
			src = f.posts
		case "turn.events":
			src = f.events
		case "session.list":
			src = f.sessions
		case "session.create":
			src = store.CreateSessionResult{
				Session: f.status.Session,
				Lease:   f.status.Lease,
				Members: f.status.Members,
			}
		}
	}
	f.mu.Unlock()

	if out == nil || src == nil {
		return nil
	}
	b, _ := json.Marshal(src)
	return json.Unmarshal(b, out)
}

func (f *fakeBoardClient) Subscribe(ctx context.Context, _ string, _ func(daemon.StreamEvent)) error {
	<-ctx.Done()
	return nil
}

func TestBoardModelStateMachineRenderingAndActions(t *testing.T) {
	now := time.Now().Unix()
	fc := &fakeBoardClient{
		status: store.SessionStatus{
			Session: store.Session{
				ID:       "hs_tui_1",
				Name:     "demo-tui",
				RepoRoot: "/tmp/demo",
				Phase:    "DEV",
				Verdict:  "IN_PROGRESS",
				PlanJSON: `{"goal_title":"完成 V1 看板","threads":[{"id":"t1","name":"核心引擎","owner":"gpt","status":"done"}]}`,
				Status:   "active",
			},
			Lease: store.WriteLease{SessionID: "hs_tui_1", OwnerMember: "gpt", Status: "active"},
			Members: []store.Member{
				{SessionID: "hs_tui_1", Name: "coord", Role: "coordinator", Driver: "agy", Model: "", State: "waiting"},
				{SessionID: "hs_tui_1", Name: "gpt", Role: "worker", Driver: "codex", Model: "gpt-5.4", State: "working"},
				{SessionID: "hs_tui_1", Name: "verifier", Role: "verifier", Driver: "agy", State: "waiting"},
			},
		},
		posts: []store.BoardPost{
			{SessionID: "hs_tui_1", Seq: 1, Author: "coord", Mentions: []string{"gpt"}, Type: "BRIEF", Title: "开始开发", Body: "# 目标\n```diff\n+added line\n-old line\n```", LockAfter: "gpt", CreatedAt: now},
		},
		events: []store.TurnEvent{
			{ID: 1, SessionID: "hs_tui_1", MemberName: "coord", Kind: "turn_start", Summary: "ready", CreatedAt: now},
		},
		sessions: []store.Session{
			{ID: "hs_tui_1", Name: "demo-tui", Status: "active", Phase: "DEV"},
			{ID: "hs_tui_2", Name: "other-sess", Status: "active", Phase: "PLANNING"},
		},
	}

	m := NewBoardModel(fc, "hs_tui_1", false)
	defer m.Close()

	snapMsg := m.loadSnapshotCmd("hs_tui_1", false)()
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m.Update(snapMsg)

	view1 := ansi.Strip(m.View())
	for _, want := range []string{"HIVE", "demo-tui (hs_tui_1)", "@coord", "@gpt", "+ 添加角色", "完成 V1 看板", "核心引擎"} {
		if !strings.Contains(view1, want) {
			t.Fatalf("expected %q in initial view, got:\n%s", want, view1)
		}
	}

	// Move down to @gpt (index 1) and verify real-time StreamEvent updates Live Stream.
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m.Update(streamEventMsg{ev: daemon.StreamEvent{
		SessionID:  "hs_tui_1",
		Kind:       "turn_event",
		TS:         now,
		MemberName: "gpt",
		EventKind:  "tool_call",
		Summary:    "🔧 Bash: go test ./...",
	}})
	viewLive := ansi.Strip(m.View())
	if !strings.Contains(viewLive, "go test ./...") {
		t.Fatalf("expected streamed tool_call in live view, got:\n%s", viewLive)
	}

	// Press Enter on @gpt -> opens member action menu -> select "暂停休眠" (index 3) -> worker.state(hibernated).
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != modalMemberMenu {
		t.Fatalf("expected modalMemberMenu on Enter for @gpt, got %v", m.modal)
	}
	for i, item := range m.memberMenuItems {
		if item.id == "pause" {
			m.memberMenuIdx = i
			break
		}
	}
	_, cmdPause := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmdPause == nil {
		t.Fatal("expected pause cmd from member menu")
	}
	cmdPause()

	// Move down to @verifier -> Enter -> select "lock" -> lock.transfer(verifier).
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != modalMemberMenu {
		t.Fatalf("expected modalMemberMenu for @verifier, got %v", m.modal)
	}
	for i, item := range m.memberMenuItems {
		if item.id == "lock" {
			m.memberMenuIdx = i
			break
		}
	}
	_, cmdLock := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmdLock == nil {
		t.Fatal("expected lock transfer cmd from member menu")
	}
	cmdLock()

	// Press 'i' to open Quick Steer, type text, press Enter -> board.post(HUMAN_STEER).
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'i'}})
	if m.modal != modalQuickSteer {
		t.Fatalf("expected modalQuickSteer on 'i', got %v", m.modal)
	}
	m.input.SetValue("优先检查边界条件")
	_, cmdSteer := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmdSteer == nil {
		t.Fatal("expected steer cmd")
	}
	cmdSteer()

	// Move down to "+ 添加角色..." row -> Enter -> modalAddWorker -> right arrow toggles verifier -> Enter submits worker.add.
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if !m.isAddMemberSelected() {
		t.Fatalf("expected add-member visual row selected, got idx=%d len=%d", m.selectedMember, len(m.status.Members))
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != modalAddWorker {
		t.Fatalf("expected modalAddWorker, got %v", m.modal)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRight}) // switch role worker -> verifier (auto-prefills verifier-2 since verifier exists)
	if m.addNameInput.Value() != "verifier-2" {
		t.Fatalf("expected auto-suffixed member name verifier-2, got %q", m.addNameInput.Value())
	}
	_, cmdAdd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmdAdd == nil {
		t.Fatal("expected addWorkerCmd on single Enter")
	}
	cmdAdd()

	// Switch to Tab 2 (Master-Detail Board) via Tab, focus right pane via Right arrow, verify preview + Enter expand.
	m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	if m.focusPane != focusRight || m.activeTab != tabBoard {
		t.Fatalf("expected focusRight + tabBoard, got focus=%v tab=%v", m.focusPane, m.activeTab)
	}
	boardView := ansi.Strip(m.View())
	if !strings.Contains(boardView, "开始开发") || !strings.Contains(boardView, "+added line") {
		t.Fatalf("expected Master-Detail board view with live diff preview, got:\n%s", boardView)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !m.boardExpanded {
		t.Fatal("expected Enter on Board right pane to expand full post detail")
	}
	if !strings.Contains(ansi.Strip(m.View()), "帖子详情 #1") {
		t.Fatalf("expected expanded post detail title")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.boardExpanded || m.mode != viewSession {
		t.Fatalf("expected Esc to collapse post detail while staying in session, expanded=%v mode=%v", m.boardExpanded, m.mode)
	}

	// Verify async split failure NEVER hijacks current view and shows error notice cleanly.
	m.Update(paneLaunchedMsg{target: "@coord", backend: "ghostty", layout: bootstrap.LayoutSplit, err: errors.New("boom")})
	if !m.noticeIsErr || !strings.Contains(m.notice, "分屏打开 @coord 失败") {
		t.Fatalf("expected error notice on paneLaunchedMsg failure, got isErr=%v notice=%q", m.noticeIsErr, m.notice)
	}

	// Verify recorded RPC calls include worker.state, lock.transfer, board.post, worker.add.
	fc.mu.Lock()
	var methods []string
	for _, c := range fc.calls {
		methods = append(methods, c.method)
	}
	fc.mu.Unlock()
	joined := strings.Join(methods, ",")
	for _, want := range []string{"worker.state", "lock.transfer", "board.post", "worker.add"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected RPC method %q in calls %v", want, methods)
		}
	}
}

func TestLaunchpadZeroSessionOneEnterCreate(t *testing.T) {
	fc := &fakeBoardClient{
		status: store.SessionStatus{
			Session: store.Session{ID: "hs_new_1", Name: "myrepo-main", RepoRoot: "/tmp/myrepo", Phase: "PLANNING", Status: "active"},
			Lease:   store.WriteLease{SessionID: "hs_new_1", OwnerMember: "", Status: "active"},
			Members: []store.Member{
				{SessionID: "hs_new_1", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"},
			},
		},
	}

	m := NewBoardModelWithOptions(fc, BoardOptions{
		RepoRoot:      "/tmp/myrepo",
		DefaultName:   "myrepo-main",
		DefaultDriver: "agy",
		DefaultModel:  "",
		StartMode:     "home",
	})
	defer m.Close()

	m.Update(tea.WindowSizeMsg{Width: 110, Height: 32})
	m.Update(m.loadSessionsCmd(false)())

	// With 0 sessions, homeIdx == 0 highlights "+ 新建第一个 Hive Session...".
	if !m.isHomeCreateSelected() {
		t.Fatalf("expected create row highlighted when 0 sessions, got homeIdx=%d", m.homeIdx)
	}
	// First Enter opens Launchpad modal.
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != modalLaunchpad {
		t.Fatalf("expected modalLaunchpad on Enter, got %v", m.modal)
	}
	launchView := ansi.Strip(m.View())
	for _, want := range []string{"新建隔离 Hive Session", "myrepo-main", "agy", "codex", "claude"} {
		if !strings.Contains(launchView, want) {
			t.Fatalf("expected %q in launchpad view, got:\n%s", want, launchView)
		}
	}

	// Single Enter on Launchpad immediately creates session with empty default model!
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("expected Enter on launchpad to return createSessionCmd")
	}
	createdMsg := cmd()
	m.Update(createdMsg)

	if m.modal != modalNone || m.sessionID != "hs_new_1" {
		t.Fatalf("expected launchpad closed and session loaded, got modal=%v sid=%q", m.modal, m.sessionID)
	}
	fc.mu.Lock()
	defer fc.mu.Unlock()
	for _, c := range fc.calls {
		if c.method == "session.create" {
			p, ok := c.params.(daemon.CreateSessionParams)
			if !ok {
				t.Fatalf("unexpected create params type %T", c.params)
			}
			if p.CoordModel != "" {
				t.Fatalf("expected empty CoordModel to inherit CLI default, got %q", p.CoordModel)
			}
		}
	}
}

func TestHomeLobbySessionLifecycleCommandBarAndUniqueName(t *testing.T) {
	now := time.Now().Unix()
	fc := &fakeBoardClient{
		sessions: []store.Session{
			{ID: "hs_exist_1", Name: "myrepo-main", RepoRoot: "/tmp/myrepo", Status: "active", Phase: "PLANNING", MemberCount: 1, UpdatedAt: now},
		},
		status: store.SessionStatus{
			Session: store.Session{ID: "hs_new_2", Name: "myrepo-main-2", RepoRoot: "/tmp/myrepo", Status: "active", Phase: "PLANNING"},
			Members: []store.Member{{SessionID: "hs_new_2", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"}},
		},
	}

	m := NewBoardModelWithOptions(fc, BoardOptions{
		RepoRoot:      "/tmp/myrepo",
		DefaultName:   "myrepo-main",
		DefaultDriver: "agy",
		StartMode:     "home",
	})
	defer m.Close()

	m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m.Update(m.loadSessionsCmd(false)())

	homeView := ansi.Strip(m.View())
	for _, want := range []string{"HIVE", "myrepo-main", "hs_exist_1", "+ 新建 Hive Session"} {
		if !strings.Contains(homeView, want) {
			t.Fatalf("expected %q in Home Lobby view, got:\n%s", want, homeView)
		}
	}

	// Pressing 'n' auto-increments default name to myrepo-main-2 to prevent duplicate name error.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	if m.modal != modalLaunchpad || m.launchNameInput.Value() != "myrepo-main-2" {
		t.Fatalf("expected launchpad auto-suffixed name myrepo-main-2, got modal=%v val=%q", m.modal, m.launchNameInput.Value())
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// Pressing 'd' then 'y' deletes selected session right inside the lobby.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	if m.confirmDel == nil || m.confirmDel.id != "hs_exist_1" {
		t.Fatalf("expected delete confirmation for hs_exist_1, got %+v", m.confirmDel)
	}
	_, delCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if delCmd == nil {
		t.Fatal("expected deleteSessionCmd on 'y'")
	}
	delCmd()

	// Pressing '/' opens inline `hive>` command bar and executes `/new custom-task codex`.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	if !m.cmdBarActive {
		t.Fatal("expected command bar active after '/'")
	}
	m.cmdInput.SetValue("/new custom-task codex")
	_, newCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if newCmd == nil {
		t.Fatal("expected createSessionCmd from /new command bar")
	}
	newCmd()

	fc.mu.Lock()
	var methods []string
	for _, c := range fc.calls {
		methods = append(methods, c.method)
	}
	fc.mu.Unlock()
	joined := strings.Join(methods, ",")
	for _, want := range []string{"session.delete", "session.create"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in recorded calls %v", want, methods)
		}
	}
}

func TestViewGeometryAndNoBrokenANSI(t *testing.T) {
	now := time.Now().Unix()
	brokenSGRPattern := regexp.MustCompile(`(?:\x1b\[[0-9;]*$|\b38;2;\d+;\d+;\d+m)`)

	sizes := []struct {
		name string
		w, h int
	}{
		{"narrow-split-52x22", 52, 22},
		{"standard-80x24", 80, 24},
		{"medium-100x30", 100, 30},
		{"wide-140x40", 140, 40},
	}

	assertFrame := func(t *testing.T, label string, w, h int, view string, mustContain ...string) {
		t.Helper()
		lines := strings.Split(view, "\n")
		if len(lines) > h {
			t.Fatalf("[%s %dx%d] frame height overflow: got %d lines > %d", label, w, h, len(lines), h)
		}
		for idx, line := range lines {
			colW := ansi.StringWidth(line)
			if colW > w {
				t.Fatalf("[%s %dx%d] line %d width overflow: got %d cols > %d\nraw=%q\nplain=%q",
					label, w, h, idx, colW, w, line, ansi.Strip(line))
			}
			plain := ansi.Strip(line)
			if brokenSGRPattern.MatchString(line) || brokenSGRPattern.MatchString(plain) {
				t.Fatalf("[%s %dx%d] line %d contains broken ANSI SGR escape:\nraw=%q\nplain=%q",
					label, w, h, idx, line, plain)
			}
		}
		stripped := ansi.Strip(view)
		for _, want := range mustContain {
			if !strings.Contains(stripped, want) {
				t.Fatalf("[%s %dx%d] expected %q visible in frame, got:\n%s", label, w, h, want, stripped)
			}
		}
	}

	longRepo := "/tmp/very-long-chinese-workspace-path/demo/git/alpha-strategy-workspace"
	fc := &fakeBoardClient{
		sessions: []store.Session{
			{ID: "hs_20261225_abc123", Name: "alpha-demo-超长中文分支名-实验迭代", RepoRoot: longRepo, Status: "active", Phase: "REVIEW", LockOwner: "verifier", MemberCount: 3, WorkingCount: 1, LatestSeq: 12, UpdatedAt: now},
			{ID: "hs_20261225_def456", Name: "another-very-long-session-name-for-testing-truncation", RepoRoot: longRepo, Status: "archived", Phase: "DONE", MemberCount: 2, LatestSeq: 4, UpdatedAt: now},
		},
		status: store.SessionStatus{
			Session: store.Session{
				ID:       "hs_20261225_abc123",
				Name:     "alpha-demo-超长中文分支名-实验迭代",
				RepoRoot: longRepo,
				Phase:    "REVIEW",
				Verdict:  "IN_PROGRESS",
				PlanJSON: `{"goal_title":"完成极简高可读 TUI 重构与全链路分屏防闪退治理","threads":[{"id":"t1","name":"ANSI 数学级定宽定高布局引擎重构","owner":"coder","status":"done"},{"id":"t2","name":"红队全维度几何断言回归测试","owner":"verifier","status":"in_progress"}]}`,
				Status:   "active",
			},
			Lease: store.WriteLease{SessionID: "hs_20261225_abc123", OwnerMember: "coder", Status: "active"},
			Members: []store.Member{
				{SessionID: "hs_20261225_abc123", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"},
				{SessionID: "hs_20261225_abc123", Name: "coder", Role: "worker", Driver: "codex", Model: "gpt-5.4", State: "working", WorktreePath: longRepo + "/wt/coder", BranchName: "hive/demo/coder"},
				{SessionID: "hs_20261225_abc123", Name: "verifier", Role: "verifier", Driver: "agy", Model: "gemini-4-neon-high", State: "hibernated", StateReason: "配额不足已暂停"},
			},
		},
		posts: []store.BoardPost{
			{
				SessionID: "hs_20261225_abc123",
				Seq:       1,
				Author:    "coder",
				Mentions:  []string{"verifier", "coord"},
				Type:      "PATCH",
				Title:     "修复一个包含超长中文标题与多段 Diff 补丁的边界条件验证提交记录",
				Body:      "# 修改说明\n> 这是一段非常长的中文引用说明，用来测试窄分屏和宽屏下自动折行是否严格遵守列宽上限。\n```diff\n@@ -10,4 +10,5 @@\n+added_very_long_identifier_name_that_must_wrap_cleanly_without_overflowing_panel_borders_1234567890()\n-removed_old_broken_rune_truncation_logic()\n```",
				LockAfter: "verifier",
				CommitSHA: "abcdef1234567890",
				CreatedAt: now,
			},
		},
		events: []store.TurnEvent{
			{ID: 1, SessionID: "hs_20261225_abc123", MemberName: "coder", Kind: "tool_call", Summary: "🔧 Bash: go test -v ./... --run TestViewGeometryAndNoBrokenANSI_WithVeryLongArguments", Detail: "line1\nline2\nline3\nline4", CreatedAt: now},
			{ID: 2, SessionID: "hs_20261225_abc123", MemberName: "coder", Kind: "error", Summary: "✗ 模拟一段非常长的中文报错信息以验证 ANSI 截断不会破坏颜色重置码", Detail: "error detail", CreatedAt: now},
		},
	}

	for _, sz := range sizes {
		// 1. Home Lobby (empty)
		mEmpty := NewBoardModelWithOptions(&fakeBoardClient{}, BoardOptions{RepoRoot: longRepo, StartMode: "home"})
		mEmpty.Update(tea.WindowSizeMsg{Width: sz.w, Height: sz.h})
		mEmpty.Update(mEmpty.loadSessionsCmd(false)())
		wantHomeFooter := []string{"退出"}
		assertFrame(t, "home-empty", sz.w, sz.h, mEmpty.View(), wantHomeFooter...)
		mEmpty.Close()

		// 2. Home Lobby (populated + delete confirm + command bar)
		mHome := NewBoardModelWithOptions(fc, BoardOptions{RepoRoot: longRepo, StartMode: "home"})
		mHome.Update(tea.WindowSizeMsg{Width: sz.w, Height: sz.h})
		mHome.Update(mHome.loadSessionsCmd(false)())
		assertFrame(t, "home-list", sz.w, sz.h, mHome.View(), "退出")

		mHome.confirmDel = &deleteTarget{kind: "session", id: "hs_20261225_abc123", name: "demo"}
		assertFrame(t, "home-confirm-del", sz.w, sz.h, mHome.View())
		mHome.confirmDel = nil

		mHome.openCommandBar("/new ")
		assertFrame(t, "home-cmdbar", sz.w, sz.h, mHome.View(), "hive>")
		mHome.cmdBarActive = false

		// 3. Launchpad modal
		mHome.openLaunchpadModal()
		assertFrame(t, "modal-launchpad", sz.w, sz.h, mHome.View(), "新建隔离")
		mHome.Close()

		// 4. Session Control Room: Live, Board Master-Detail, Expanded Detail, Modals
		mSess := NewBoardModelWithOptions(fc, BoardOptions{InitialSessionID: "hs_20261225_abc123", RepoRoot: longRepo})
		mSess.Update(tea.WindowSizeMsg{Width: sz.w, Height: sz.h})
		mSess.Update(mSess.loadSnapshotCmd("hs_20261225_abc123", false)())
		assertFrame(t, "session-live-coord", sz.w, sz.h, mSess.View(), "回大厅")

		mSess.selectedMember = 1 // @coder
		mSess.liveEvents = fc.events
		assertFrame(t, "session-live-coder", sz.w, sz.h, mSess.View(), "回大厅")

		mSess.selectPlanEntry()
		assertFrame(t, "session-plan-detail", sz.w, sz.h, mSess.View(), "回大厅")

		mSess.openEditPlanModal()
		assertFrame(t, "modal-edit-plan", sz.w, sz.h, mSess.View())
		mSess.modal = modalNone
		mSess.selectedMember = 1

		mSess.activeTab = tabBoard
		mSess.focusPane = focusRight
		assertFrame(t, "session-board-master-detail", sz.w, sz.h, mSess.View(), "回大厅")

		mSess.activeTab = tabGit
		mSess.gitCtx.IsGit = true
		mSess.gitCtx.IsLinkedWorktree = true
		mSess.gitCtx.FolderName = "alpha-demo-agy"
		mSess.gitCtx.Branch = "track/agy-5m"
		assertFrame(t, "session-git-tab", sz.w, sz.h, mSess.View(), "track/agy-5m")
		mSess.activeTab = tabBoard

		mSess.boardExpanded = true
		assertFrame(t, "session-board-expanded", sz.w, sz.h, mSess.View(), "回大厅")
		mSess.boardExpanded = false

		mSess.openMemberMenuModal()
		assertFrame(t, "modal-member-menu", sz.w, sz.h, mSess.View())

		mSess.openRenameMemberModal()
		assertFrame(t, "modal-rename-member", sz.w, sz.h, mSess.View())

		mSess.selectedMember = 0 // @coord
		mSess.openMemberMenuModal()
		assertFrame(t, "modal-coord-menu", sz.w, sz.h, mSess.View())

		mSess.openAddWorkerModal()
		assertFrame(t, "modal-add-worker", sz.w, sz.h, mSess.View())

		mSess.openQuickSteerModal()
		assertFrame(t, "modal-quick-steer", sz.w, sz.h, mSess.View())

		mSess.Close()
	}
}

func TestCoordUnifiedMenuAndCompanionPaneShortcuts(t *testing.T) {
	t.Setenv("WEZTERM_PANE", "")
	t.Setenv("KITTY_WINDOW_ID", "")
	if runtime.GOOS == "darwin" {
		t.Setenv("TMUX", "")
		t.Setenv("TERM_PROGRAM", "ghostty")
	} else {
		// Ghostty AppleScript split is macOS-only; use cross-platform tmux backend on Linux/Windows CI.
		t.Setenv("TMUX", "/tmp/tmux-test,1,0")
		t.Setenv("TERM_PROGRAM", "")
	}

	fc := &fakeBoardClient{
		status: store.SessionStatus{
			Session: store.Session{ID: "hs_pane_1", Name: "pane-demo", RepoRoot: "/tmp/demo", Phase: "DEV", Status: "active"},
			Lease:   store.WriteLease{SessionID: "hs_pane_1", OwnerMember: "agy", Status: "active"},
			Members: []store.Member{
				{SessionID: "hs_pane_1", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"},
				{SessionID: "hs_pane_1", Name: "agy", Role: "verifier", Driver: "agy", State: "waiting"},
				{SessionID: "hs_pane_1", Name: "gpt", Role: "worker", Driver: "codex", State: "hibernated", StateReason: "weekly_quota_paused"},
			},
		},
	}

	m := NewBoardModel(fc, "hs_pane_1", false)
	defer m.Close()
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m.Update(m.loadSnapshotCmd("hs_pane_1", false)())

	// 1. Pressing Enter on @coord (index 0) now opens unified modalMemberMenu with open_split/open_tab/zoom_split/close_pane.
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != modalMemberMenu || m.memberMenuTarget != "coord" {
		t.Fatalf("expected coord modalMemberMenu on Enter, got modal=%v target=%q", m.modal, m.memberMenuTarget)
	}
	ids := map[string]bool{}
	for _, it := range m.memberMenuItems {
		ids[it.id] = true
	}
	for _, want := range []string{"open_split", "open_tab", "zoom_split", "steer", "model", "close_pane"} {
		if !ids[want] {
			t.Fatalf("expected %q in @coord member menu, got %+v", want, m.memberMenuItems)
		}
	}
	// First item is open_split; pressing Enter returns launch cmd and closes modal.
	_, cmdCoordOpen := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != modalNone || cmdCoordOpen == nil {
		t.Fatalf("expected Enter on @coord menu first item to close modal and return cmd, modal=%v cmd=%v", m.modal, cmdCoordOpen)
	}

	// 2. Select @agy (worker @gpt sorts before verifier @agy under 3-tier stable order) -> shortcuts o/t/w/z/C dispatch cmds cleanly.
	m.Update(tea.KeyMsg{Type: tea.KeyDown}) // @gpt (worker)
	m.Update(tea.KeyMsg{Type: tea.KeyDown}) // @agy (verifier)
	if cur := m.currentMember(); cur == nil || cur.Name != "agy" {
		t.Fatalf("expected @agy selected, got %+v", cur)
	}
	for _, r := range []rune{'o', 't', 'w', 'z', 'C'} {
		_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		if cmd == nil {
			t.Fatalf("expected non-nil cmd for shortcut %q on ghostty", string(r))
		}
	}

	// 3. Verify paneLaunchedMsg notices for replaced_split and stacked_split.
	m.Update(paneLaunchedMsg{target: "@gpt", backend: "ghostty", layout: bootstrap.LayoutSplit, result: "replaced_split"})
	if !strings.Contains(m.notice, "原位切换至 @gpt") {
		t.Fatalf("unexpected replaced_split notice: %q", m.notice)
	}
	m.Update(paneLaunchedMsg{target: "@agy", backend: "ghostty", layout: bootstrap.LayoutSplit, result: "stacked_split"})
	if !strings.Contains(m.notice, "右侧下方分屏打开 @agy") {
		t.Fatalf("unexpected stacked_split notice: %q", m.notice)
	}

	// 4. Verify member menu rename action dispatches worker.rename RPC.
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != modalMemberMenu {
		t.Fatalf("expected modalMemberMenu for @agy, got %v", m.modal)
	}
	foundRename := false
	for i, it := range m.memberMenuItems {
		if it.id == "rename" {
			m.memberMenuIdx = i
			foundRename = true
			break
		}
	}
	if !foundRename {
		t.Fatalf("expected rename item in non-coord member menu, got %+v", m.memberMenuItems)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != modalRenameMember {
		t.Fatalf("expected modalRenameMember after selecting rename, got %v", m.modal)
	}
	m.input.SetValue("verifier-5m")
	_, renameCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if renameCmd == nil {
		t.Fatal("expected renameMemberCmd on Enter in modalRenameMember")
	}
	renameCmd()
	fc.mu.Lock()
	var renamedRPC bool
	for _, c := range fc.calls {
		if c.method == "worker.rename" {
			if p, ok := c.params.(daemon.RenameWorkerParams); ok && p.OldName == "agy" && p.NewName == "verifier-5m" {
				renamedRPC = true
			}
		}
	}
	fc.mu.Unlock()
	if !renamedRPC {
		t.Fatalf("expected worker.rename(agy -> verifier-5m) RPC call, got calls=%+v", fc.calls)
	}

	// 5. Verify Shift+R ('R') triggers in-place hot reload keeping current sessionID.
	_, reloadCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'R'}})
	if reloadCmd == nil {
		t.Fatal("expected quit cmd on 'R' hot reload")
	}
	if sum := m.ExitSummary(); sum == nil || !sum.ReloadRequested || sum.ReloadSessionID != "hs_pane_1" {
		t.Fatalf("expected ReloadRequested=true & ReloadSessionID=hs_pane_1, got %+v", sum)
	}
}

func TestFixedRosterWidthOnResize(t *testing.T) {
	fc := &fakeBoardClient{
		status: store.SessionStatus{
			Session: store.Session{ID: "hs_resize_1", Name: "resize-demo", RepoRoot: "/tmp/demo", Phase: "DEV", Status: "active"},
			Lease:   store.WriteLease{SessionID: "hs_resize_1", OwnerMember: "agy", Status: "active"},
			Members: []store.Member{
				{SessionID: "hs_resize_1", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"},
				{SessionID: "hs_resize_1", Name: "agy", Role: "verifier", Driver: "agy", State: "waiting"},
				{SessionID: "hs_resize_1", Name: "gpt", Role: "worker", Driver: "codex", State: "hibernated", StateReason: "weekly_quota_paused"},
			},
		},
	}

	m := NewBoardModel(fc, "hs_resize_1", false)
	defer m.Close()
	m.Update(m.loadSnapshotCmd("hs_resize_1", false)())

	assertLeftRight := func(totalW, wantLeft int) {
		t.Helper()
		m.Update(tea.WindowSizeMsg{Width: totalW, Height: 30})
		lines := strings.Split(ansi.Strip(m.View()), "\n")
		if len(lines) < 3 {
			t.Fatalf("width=%d: unexpected frame line count %d", totalW, len(lines))
		}
		topBorder := lines[2] // 2 header lines followed by top border of [团队角色] + space + [右侧面板]
		parts := strings.SplitN(topBorder, "╮ ╭", 2)
		if len(parts) != 2 {
			t.Fatalf("width=%d: expected side-by-side panels with fixed left roster, got border=%q", totalW, topBorder)
		}
		leftColW := ansi.StringWidth(parts[0] + "╮")
		rightColW := ansi.StringWidth("╭" + parts[1])
		wantRightW := totalW - wantLeft - 1
		if leftColW != wantLeft {
			t.Fatalf("width=%d: expected fixed roster width %d, got %d (line=%q)", totalW, wantLeft, leftColW, topBorder)
		}
		if rightColW != wantRightW {
			t.Fatalf("width=%d: expected right pane width %d, got %d (line=%q)", totalW, wantRightW, rightColW, topBorder)
		}
	}

	// Default left roster stays strictly fixed at 38 cols across all normal split sizes.
	for _, totalW := range []int{64, 80, 96, 120, 160, 200} {
		assertLeftRight(totalW, defaultRosterWidth)
	}
	// Very narrow 52-col split clamps gracefully without overflowing.
	assertLeftRight(52, 52-minRightPaneWidth-1)

	// Pressing ']' widens left sidebar by +2 cols and keeps that width fixed on resize; '[' narrows by -2.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}})
	assertLeftRight(120, defaultRosterWidth+2)
	assertLeftRight(180, defaultRosterWidth+2)
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'['}})
	assertLeftRight(120, defaultRosterWidth)
}

func TestPlanSelectableDetailViewAndEditModal(t *testing.T) {
	fc := &fakeBoardClient{
		status: store.SessionStatus{
			Session: store.Session{
				ID:       "hs_plan_1",
				Name:     "plan-demo",
				RepoRoot: "/tmp/demo",
				Phase:    "MODEL_RND_5M_V5",
				Verdict:  "IN_PROGRESS",
				PlanJSON: `{"goal_title":"完成 15 小时纯纸盘采跑与数据验收","goal_line":"aws-live 节点 24h 稳定观测，确认零漏帧后再评估小资金实盘","tasks":{"agy":"负责 15h 采跑监控与汇总"},"threads":[{"id":"t1","name":"15h 采跑观测","owner":"agy","status":"in_progress","summary":"PID 1654 预计明早 01:48 收官"}]}`,
				Status:   "active",
			},
			Lease: store.WriteLease{SessionID: "hs_plan_1", OwnerMember: "agy", Status: "active"},
			Members: []store.Member{
				{SessionID: "hs_plan_1", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"},
				{SessionID: "hs_plan_1", Name: "agy", Role: "verifier", Driver: "agy", State: "waiting"},
			},
		},
	}

	m := NewBoardModel(fc, "hs_plan_1", false)
	defer m.Close()
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m.Update(m.loadSnapshotCmd("hs_plan_1", false)())

	// Navigate down past @agy -> "+ 添加角色..." -> "📋 全局计划 (PLAN)".
	m.Update(tea.KeyMsg{Type: tea.KeyDown}) // @agy
	m.Update(tea.KeyMsg{Type: tea.KeyDown}) // + 添加角色...
	m.Update(tea.KeyMsg{Type: tea.KeyDown}) // 📋 全局计划 (PLAN)
	if !m.isPlanSelected() {
		t.Fatalf("expected plan entry selected, got selectedMember=%d", m.selectedMember)
	}

	planView := ansi.Strip(m.View())
	for _, want := range []string{"全局计划详情", "完成 15 小时纯纸盘采跑与数据验收", "15h 采跑观测", "PID 1654 预计明早 01:48 收官", "负责 15h 采跑监控与汇总"} {
		if !strings.Contains(planView, want) {
			t.Fatalf("expected %q in selected plan detail view, got:\n%s", want, planView)
		}
	}

	// Also verify shortcut 'p' jumps directly to Plan even from Board tab.
	m.selectedMember = 0
	m.activeTab = tabBoard
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'p'}})
	if !m.isPlanSelected() || m.activeTab != tabLive {
		t.Fatalf("expected 'p' to select plan and switch right view to plan detail, selected=%v tab=%v", m.isPlanSelected(), m.activeTab)
	}

	// Pressing Enter opens modalEditPlan and submits session.plan_update preserving existing threads/tasks.
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != modalEditPlan {
		t.Fatalf("expected modalEditPlan on Enter when plan selected, got %v", m.modal)
	}
	m.planGoalInput.SetValue("15h 纯纸盘采跑 + 次日复盘")
	_, cmdSave := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmdSave == nil || m.modal != modalNone {
		t.Fatalf("expected updatePlanCmd and closed modal, modal=%v cmd=%v", m.modal, cmdSave)
	}
	cmdSave()

	fc.mu.Lock()
	var savedPlan bool
	for _, c := range fc.calls {
		if c.method == "session.plan_update" {
			if p, ok := c.params.(daemon.PlanUpdateParams); ok &&
				p.GoalTitle == "15h 纯纸盘采跑 + 次日复盘" &&
				len(p.Threads) == 1 && p.Threads[0].Name == "15h 采跑观测" &&
				p.Tasks["agy"] == "负责 15h 采跑监控与汇总" {
				savedPlan = true
			}
		}
	}
	fc.mu.Unlock()
	if !savedPlan {
		t.Fatalf("expected session.plan_update preserving threads & tasks, calls=%+v", fc.calls)
	}
}

func TestPreferCockpitDefaultAndCockpitLeftEnterActivatesCenter(t *testing.T) {
	now := time.Now().Unix()
	fc := &fakeBoardClient{
		sessions: []store.Session{
			{ID: "hs_3col_1", Name: "polymarket-5m", RepoRoot: "/tmp/poly", Status: "active", Phase: "MODEL_RND", MemberCount: 2, UpdatedAt: now},
		},
		status: store.SessionStatus{
			Session: store.Session{ID: "hs_3col_1", Name: "polymarket-5m", RepoRoot: "/tmp/poly", Status: "active", Phase: "MODEL_RND"},
			Members: []store.Member{
				{SessionID: "hs_3col_1", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"},
				{SessionID: "hs_3col_1", Name: "agy", Role: "verifier", Driver: "agy", State: "waiting"},
			},
		},
	}

	// 1. In Home Lobby with PreferCockpit=true, pressing Enter on a session immediately requests 3-column cockpit.
	homeModel := NewBoardModelWithOptions(fc, BoardOptions{
		RepoRoot:      "/tmp/poly",
		DefaultName:   "poly",
		DefaultDriver: "agy",
		StartMode:     "home",
		PreferCockpit: true,
	})
	defer homeModel.Close()
	homeModel.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	homeModel.Update(homeModel.loadSessionsCmd(false)())

	_, enterCmd := homeModel.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if enterCmd == nil {
		t.Fatal("expected tea.Quit cmd to launch 3-column cockpit")
	}
	if sum := homeModel.ExitSummary(); sum == nil || sum.CockpitSessionID != "hs_3col_1" {
		t.Fatalf("expected CockpitSessionID=hs_3col_1, got %+v", sum)
	}

	// 2. Inside 3-column cockpit left roster, pressing Space opens 3-col menu (no legacy "独立新 Tab"),
	// while pressing Enter directly activates center native CLI without opening a menu modal!
	leftModel := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_3col_1",
		RepoRoot:         "/tmp/poly",
		CockpitRole:      "left",
	})
	defer leftModel.Close()
	leftModel.Update(tea.WindowSizeMsg{Width: 38, Height: 34})
	leftModel.Update(leftModel.loadSnapshotCmd("hs_3col_1", false)())

	leftModel.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	if leftModel.modal != modalMemberMenu {
		t.Fatalf("expected Space in cockpit left to open member menu, got %v", leftModel.modal)
	}
	for _, item := range leftModel.memberMenuItems {
		if strings.Contains(item.label, "独立新 Tab") {
			t.Fatalf("cockpit menu should not include legacy new-tab item, got %+v", leftModel.memberMenuItems)
		}
	}
	leftModel.Update(tea.KeyMsg{Type: tea.KeyEsc})

	_, centerCmd := leftModel.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if leftModel.modal != modalNone {
		t.Fatalf("expected Enter in cockpit left NOT to open legacy modal, got %v", leftModel.modal)
	}
	if centerCmd == nil {
		t.Fatal("expected Enter in cockpit left to return center-column activation cmd")
	}
	if !strings.Contains(leftModel.notice, "中列唤起 @coord") {
		t.Fatalf("expected center activation notice for @coord, got %q", leftModel.notice)
	}
}

func TestAutoSyncTickAndResyncPreservesScrollAndExpandedPost(t *testing.T) {
	now := time.Now().Unix()
	fc := &fakeBoardClient{
		status: store.SessionStatus{
			Session: store.Session{
				ID:       "hs_sync_1",
				Name:     "sync-demo",
				RepoRoot: "/tmp/sync",
				Phase:    "DEV",
				PlanJSON: `{"goal_title":"初始目标"}`,
				Status:   "active",
			},
			Lease: store.WriteLease{SessionID: "hs_sync_1", OwnerMember: "coord", Status: "active"},
			Members: []store.Member{
				{SessionID: "hs_sync_1", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting", LastReadSeq: 1},
				{SessionID: "hs_sync_1", Name: "agy", Role: "worker", Driver: "agy", State: "waiting", LastReadSeq: 1, LiveTerminals: 0},
			},
		},
		posts: []store.BoardPost{
			{SessionID: "hs_sync_1", Seq: 1, Author: "coord", Type: "BRIEF", Title: "初始任务", Body: "body-1", CreatedAt: now},
		},
		events: []store.TurnEvent{
			{ID: 1, SessionID: "hs_sync_1", MemberName: "agy", Kind: "turn_start", Summary: "step-1", CreatedAt: now},
			{ID: 2, SessionID: "hs_sync_1", MemberName: "agy", Kind: "tool_call", Summary: "step-2", CreatedAt: now},
			{ID: 3, SessionID: "hs_sync_1", MemberName: "agy", Kind: "tool_call", Summary: "step-3", CreatedAt: now},
			{ID: 4, SessionID: "hs_sync_1", MemberName: "agy", Kind: "tool_call", Summary: "step-4", CreatedAt: now},
		},
	}

	m := NewBoardModel(fc, "hs_sync_1", false)
	defer m.Close()
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m.Update(m.loadSnapshotCmd("hs_sync_1", false)())

	// Select @agy, scroll up in live view, open Board tab and expand post #1 with detailScroll=7.
	m.selectedMember = 1
	m.liveEvents = fc.events
	m.liveScroll = 2
	m.activeTab = tabBoard
	m.boardExpanded = true
	m.detailScroll = 7
	m.setNotice("保留的用户提示", false)

	// Backend state mutates (new posts #2/#3, @agy working + TTY + cursor=3, lease -> agy, updated plan).
	fc.mu.Lock()
	fc.status.Session.PlanJSON = `{"goal_title":"热更新后的目标"}`
	fc.status.Lease = store.WriteLease{SessionID: "hs_sync_1", OwnerMember: "agy", Status: "active"}
	fc.status.Members[1].State = "working"
	fc.status.Members[1].LastReadSeq = 3
	fc.status.Members[1].LiveTerminals = 1
	fc.posts = append(fc.posts,
		store.BoardPost{SessionID: "hs_sync_1", Seq: 2, Author: "agy", Type: "PATCH", Title: "提交补丁", Body: "body-2", CreatedAt: now + 1},
		store.BoardPost{SessionID: "hs_sync_1", Seq: 3, Author: "agy", Type: "TELEMETRY", Title: "实测数据", Body: "body-3", CreatedAt: now + 2},
	)
	fc.events = append(fc.events,
		store.TurnEvent{ID: 5, SessionID: "hs_sync_1", MemberName: "agy", Kind: "tool_call", Summary: "step-5", CreatedAt: now + 2},
	)
	fc.mu.Unlock()

	// 1. Stream resync triggers asynchronous silent reconciliation without jumping scroll/expanded post.
	_, resyncCmd := m.Update(streamEventMsg{ev: daemon.StreamEvent{
		SessionID: "hs_sync_1",
		Kind:      "resync",
		TS:        now + 2,
		Summary:   "reconnected",
	}})
	if resyncCmd == nil {
		t.Fatal("expected resync stream event to return a sync cmd")
	}
	execBatchAndApply := func(cmd tea.Cmd) {
		t.Helper()
		if cmd == nil {
			return
		}
		msg := cmd()
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, sub := range batch {
				if sub == nil {
					continue
				}
				// Run only synchronous silentSyncCmd (skip 3s tick timers).
				done := make(chan tea.Msg, 1)
				go func(c tea.Cmd) { done <- c() }(sub)
				select {
				case sm := <-done:
					if loaded, ok := sm.(silentSyncLoadedMsg); ok {
						m.Update(loaded)
					}
				case <-time.After(150 * time.Millisecond):
				}
			}
			return
		}
		if loaded, ok := msg.(silentSyncLoadedMsg); ok {
			m.Update(loaded)
		}
	}
	execBatchAndApply(resyncCmd)

	if len(m.posts) != 3 {
		t.Fatalf("expected 3 posts after resync, got %d", len(m.posts))
	}
	if m.status.Lease.OwnerMember != "agy" || m.status.Members[1].State != "working" || m.status.Members[1].LastReadSeq != 3 || m.status.Members[1].LiveTerminals != 1 {
		t.Fatalf("expected updated status/member fields after resync, got lease=%+v member=%+v", m.status.Lease, m.status.Members[1])
	}
	if !strings.Contains(m.status.Session.PlanJSON, "热更新后的目标") {
		t.Fatalf("expected updated plan after resync, got %q", m.status.Session.PlanJSON)
	}
	if !m.boardExpanded || m.detailScroll != 7 || m.currentPost() == nil || m.currentPost().Seq != 1 {
		t.Fatalf("expected expanded post #1 and detailScroll=7 preserved, got expanded=%v scroll=%d cur=%+v", m.boardExpanded, m.detailScroll, m.currentPost())
	}
	if m.liveScroll != 2 || len(m.liveEvents) != 5 {
		t.Fatalf("expected liveScroll=2 preserved and 5 liveEvents, got scroll=%d len=%d", m.liveScroll, len(m.liveEvents))
	}
	if m.notice != "保留的用户提示" {
		t.Fatalf("expected silent sync to preserve notice, got %q", m.notice)
	}

	// Duplicate stream post for seq #3 must be deduplicated cleanly.
	m.Update(streamEventMsg{ev: daemon.StreamEvent{
		SessionID: "hs_sync_1",
		Kind:      "post",
		Post:      &store.BoardPost{SessionID: "hs_sync_1", Seq: 3, Author: "agy", Type: "TELEMETRY", Title: "实测数据", Body: "body-3", CreatedAt: now + 2},
	}})
	if len(m.posts) != 3 {
		t.Fatalf("expected deduplicated posts length 3, got %d", len(m.posts))
	}

	// 2. Collapse back to top of board (selectedPost=0, boardExpanded=false), add post #4, and fire autoSyncTickMsg.
	m.boardExpanded = false
	m.selectedPost = 0
	fc.mu.Lock()
	fc.posts = append(fc.posts, store.BoardPost{SessionID: "hs_sync_1", Seq: 4, Author: "coord", Type: "DECISION", Title: "最新决议", Body: "body-4", CreatedAt: now + 3})
	fc.status.Members[1].State = "waiting"
	fc.mu.Unlock()

	_, tickCmd := m.Update(autoSyncTickMsg{token: m.syncToken})
	if tickCmd == nil {
		t.Fatal("expected autoSyncTickMsg in viewSession to return batch cmd")
	}
	execBatchAndApply(tickCmd)
	if len(m.posts) != 4 || m.currentPost() == nil || m.currentPost().Seq != 4 {
		t.Fatalf("expected autoSyncTickMsg to pull post #4 and stay at top, got len=%d cur=%+v", len(m.posts), m.currentPost())
	}
	if m.status.Members[1].State != "waiting" {
		t.Fatalf("expected @agy state updated to waiting via autoSyncTickMsg, got %+v", m.status.Members[1])
	}

	// 3. Stale token or home mode stops the auto-sync chain cleanly.
	if _, staleCmd := m.Update(autoSyncTickMsg{token: m.syncToken + 99}); staleCmd != nil {
		t.Fatalf("expected stale token tick to return nil cmd")
	}
	m.mode = viewHome
	if _, homeCmd := m.Update(autoSyncTickMsg{token: m.syncToken}); homeCmd != nil {
		t.Fatalf("expected autoSyncTickMsg in viewHome to return nil cmd")
	}
}
