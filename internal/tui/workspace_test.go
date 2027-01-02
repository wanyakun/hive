package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/wanyakun/hive/internal/bootstrap"
	"github.com/wanyakun/hive/internal/cockpit"
	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/daemon"
	"github.com/wanyakun/hive/internal/driver"
	"github.com/wanyakun/hive/internal/store"
	"github.com/wanyakun/hive/internal/worktree"
)

type multiSessionFakeClient struct {
	mu       sync.Mutex
	calls    []fakeCall
	sessions []store.Session
	statuses map[string]store.SessionStatus
	posts    map[string][]store.BoardPost
	events   map[string][]store.TurnEvent
	gitCtxs  map[string]worktree.GitContext
}

func (f *multiSessionFakeClient) Call(_ context.Context, method string, params any, out any) error {
	f.mu.Lock()
	f.calls = append(f.calls, fakeCall{method: method, params: params})
	defer f.mu.Unlock()

	if out == nil {
		return nil
	}
	var src any
	switch method {
	case "session.list":
		src = f.sessions
	case "session.status":
		if p, ok := params.(daemon.SessionIDParams); ok {
			src = f.statuses[p.SessionID]
		}
	case "board.read":
		if p, ok := params.(daemon.ReadParams); ok {
			src = f.posts[p.SessionID]
		}
	case "turn.events":
		if p, ok := params.(daemon.ListTurnEventsParams); ok {
			src = f.events[p.SessionID+":"+p.MemberName]
		}
	case "git.context":
		if p, ok := params.(daemon.GitContextParams); ok {
			if gc, ok := f.gitCtxs[p.Dir]; ok {
				src = gc
			} else if gc, ok := f.gitCtxs[p.SessionID+":"+p.MemberName]; ok {
				src = gc
			} else if p.Dir != "" {
				src = worktree.InspectGitContext(p.Dir, p.IncludeDiff)
			}
		}
	case "session.create":
		if p, ok := params.(daemon.CreateSessionParams); ok {
			newSess := store.Session{
				ID:       "hs_created_1",
				Name:     p.Name,
				RepoRoot: p.RepoRoot,
				Phase:    "PLANNING",
				Status:   "active",
			}
			coord := store.Member{SessionID: newSess.ID, Name: "coord", Role: "coordinator", Driver: p.CoordDriver, State: "waiting"}
			src = store.CreateSessionResult{
				Session: newSess,
				Lease:   store.WriteLease{SessionID: newSess.ID, RepoRoot: p.RepoRoot, Status: "active"},
				Members: []store.Member{coord},
			}
		}
	default:
		return nil
	}
	b, _ := json.Marshal(src)
	return json.Unmarshal(b, out)
}

func (f *multiSessionFakeClient) Subscribe(ctx context.Context, _ string, _ func(daemon.StreamEvent)) error {
	<-ctx.Done()
	return nil
}

func TestWorkspaceThreeLevelTreeCrossSessionZeroJumpAndMenus(t *testing.T) {
	t.Setenv("HIVE_HOME", t.TempDir())
	ApplyTheme("hive-dark")

	projA := filepath.Join(t.TempDir(), "proj-alpha")
	projB := filepath.Join(t.TempDir(), "proj-beta-wt")
	plainProj := filepath.Join(t.TempDir(), "plain-notes")
	for _, d := range []string{projA, projB, plainProj} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate linked worktree marker (.git as regular file) on projB.
	if err := os.WriteFile(filepath.Join(projB, ".git"), []byte("gitdir: /tmp/fake-main/.git/worktrees/proj-beta-wt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projA, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Now().Unix()
	fc := &multiSessionFakeClient{
		sessions: []store.Session{
			{ID: "hs_a1", Name: "alpha-v1", RepoRoot: projA, Status: "active", Phase: "DEV", LatestSeq: 5, MemberCount: 2, WorkingCount: 1, LockOwner: "agy", UpdatedAt: now},
			{ID: "hs_b1", Name: "beta-arb", RepoRoot: projB, Status: "active", Phase: "REVIEW", LatestSeq: 2, MemberCount: 2, LockOwner: "gpt", UpdatedAt: now - 10},
		},
		statuses: map[string]store.SessionStatus{
			"hs_a1": {
				Session: store.Session{ID: "hs_a1", Name: "alpha-v1", RepoRoot: projA, Status: "active", Phase: "DEV", LatestSeq: 5, PlanJSON: `{"goal_title":"完成三列工作台"}`},
				Lease:   store.WriteLease{SessionID: "hs_a1", OwnerMember: "agy", Status: "active"},
				Members: []store.Member{
					{SessionID: "hs_a1", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting", LiveTerminals: 1, LastReadSeq: 5},
					{SessionID: "hs_a1", Name: "agy", Role: "worker", Driver: "agy", State: "working", BranchName: "feat/tui-3col", WorktreePath: projA, LastReadSeq: 2},
				},
			},
			"hs_b1": {
				Session: store.Session{ID: "hs_b1", Name: "beta-arb", RepoRoot: projB, Status: "active", Phase: "REVIEW", LatestSeq: 2, PlanJSON: `{"goal_title":"Linked Worktree 校验"}`},
				Lease:   store.WriteLease{SessionID: "hs_b1", OwnerMember: "gpt", Status: "active"},
				Members: []store.Member{
					{SessionID: "hs_b1", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting", LastReadSeq: 2},
					{SessionID: "hs_b1", Name: "gpt", Role: "worker", Driver: "codex", State: "waiting", BranchName: "track/beta-wt", WorktreePath: projB, LastReadSeq: 1},
				},
			},
		},
		posts: map[string][]store.BoardPost{
			"hs_a1": {{SessionID: "hs_a1", Seq: 5, Author: "coord", Type: "BRIEF", Title: "Alpha Task", CreatedAt: now}},
			"hs_b1": {{SessionID: "hs_b1", Seq: 2, Author: "gpt", Type: "PATCH", Title: "Beta Patch", CreatedAt: now}},
		},
		events: map[string][]store.TurnEvent{},
		gitCtxs: map[string]worktree.GitContext{
			projB: {
				WorkDir:          projB,
				FolderName:       "proj-beta-wt",
				IsGit:            true,
				IsLinkedWorktree: true,
				Branch:           "track/beta-wt",
				HeadSHA:          "abc1234",
				HeadSubject:      "feat: linked worktree test",
				ModifiedCount:    1,
				ChangedFiles:     []worktree.GitFileStatus{{Code: " M", Path: "main.go"}},
			},
		},
	}

	m := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_a1",
		RepoRoot:         projA,
		CockpitRole:      "left",
		WorkspaceMode:    true,
	})
	defer m.Close()

	m.Update(tea.WindowSizeMsg{Width: 40, Height: 36})
	m.Update(m.loadSessionsCmd(false)())
	m.Update(m.loadSnapshotCmd("hs_a1", false)())

	// Initially only active project projA is expanded (projB stays cleanly collapsed).
	initialLeftView := ansi.Strip(m.View())
	if strings.Contains(initialLeftView, "beta-arb") {
		t.Fatalf("inactive project proj-beta-wt should start collapsed, got:\n%s", initialLeftView)
	}
	// Explicitly expand proj-beta-wt to browse its sessions.
	m.expandedProjects[normalizeProjectDir(projB)] = true

	// Render left tree and verify all 3 levels: Project -> Session -> Members ([status] [logo] @name, zero [TTY]),
	// minimal top bar [+] [⚙] [?], zero legacy bottom "+ 添加项目目录..." placeholder, and zero "▸ ▸" double arrows.
	leftView := ansi.Strip(m.View())
	for _, want := range []string{"项目", "[+]", "[⚙]", "[?]", "proj-alpha", "alpha-v1", "▲ @coord", "▲ @agy", "feat/tui-3col", "全局计划 (PLAN)", "proj-beta-wt", "[WT]", "beta-arb"} {
		if !strings.Contains(leftView, want) {
			t.Fatalf("expected %q in 3-level workspace tree, got:\n%s", want, leftView)
		}
	}
	if strings.Contains(leftView, "[TTY]") {
		t.Fatalf("legacy [TTY] badge must be removed to match desktop sidebar:\n%s", leftView)
	}
	if strings.Contains(leftView, "添加项目目录") {
		t.Fatalf("legacy bottom '+ 添加项目目录...' placeholder must be removed from sidebar tree:\n%s", leftView)
	}
	if strings.Contains(leftView, "▸ ▸") || strings.Contains(leftView, "▸ ▾") {
		t.Fatalf("duplicate arrow found in workspace tree:\n%s", leftView)
	}

	// Zero-jump cross-project & cross-session switch: navigate to hs_b1 session node and expand it.
	if !m.selectTreeNodeByKey("sess:hs_b1") {
		t.Fatal("expected sess:hs_b1 node in tree")
	}
	_, switchCmd := m.Update(tea.KeyMsg{Type: tea.KeyRight}) // expands hs_b1 and fetches status
	if switchCmd != nil {
		if sm := switchCmd(); sm != nil {
			m.Update(sm)
		}
	}
	// Move down to @gpt inside hs_b1 -> switches active sessionID to hs_b1 in-place!
	_, downCmd := m.Update(tea.KeyMsg{Type: tea.KeyDown}) // @coord
	if downCmd != nil {
		downCmd()
	}
	if m.sessionID != "hs_b1" {
		t.Fatalf("expected zero-jump switch to hs_b1, got %q", m.sessionID)
	}
	if m.mode != viewSession {
		t.Fatalf("expected to stay in viewSession (no Home Lobby jump), got %v", m.mode)
	}

	// Space on project node opens modalProjectMenu; pressing 'n' on project node opens Launchpad targeted to projB.
	if !m.selectTreeNodeByKey("proj:" + normalizeProjectDir(projB)) {
		t.Fatal("expected projB node")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	if m.modal != modalProjectMenu {
		t.Fatalf("expected modalProjectMenu on Space over project node, got %v", m.modal)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	if m.modal != modalLaunchpad || normalizeProjectDir(m.launchTargetRepo) != normalizeProjectDir(projB) {
		t.Fatalf("expected modalLaunchpad targeted to projB on 'n', got modal=%v target=%q", m.modal, m.launchTargetRepo)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// Test "+ 添加项目目录" with plain non-Git directory (0 forced Worktree!).
	m.openAddProjectModal()
	m.input.SetValue(plainProj)
	_, addProjCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if addProjCmd == nil {
		t.Fatal("expected addProjectDirCmd")
	}
	m.Update(addProjCmd())
	if _, err := os.Stat(filepath.Join(plainProj, ".git")); !os.IsNotExist(err) {
		t.Fatalf("adding plain project directory must NEVER create .git/worktree")
	}
	if !strings.Contains(ansi.Strip(m.View()), "plain-notes") {
		t.Fatalf("expected added plain-notes project in tree:\n%s", ansi.Strip(m.View()))
	}

	// Verify Esc in WorkspaceMode never bounces back to legacy Home Lobby.
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.mode != viewSession {
		t.Fatalf("expected Esc in WorkspaceMode to remain in workspace, got %v", m.mode)
	}
}

func TestRightFourTabsPinnedGitCardFilesAndCenterCodeDiffViewer(t *testing.T) {
	t.Setenv("HIVE_HOME", t.TempDir())
	ApplyTheme("hive-dark")

	// Create a real temp git repo with a modified file so fsview ReadFile & ReadFileDiff work end-to-end.
	repo := t.TempDir()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git required for diff viewer test")
	}
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=tester",
			"GIT_AUTHOR_EMAIL=tester@example.com",
			"GIT_COMMITTER_NAME=tester",
			"GIT_COMMITTER_EMAIL=tester@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, string(out))
		}
	}
	runGit("init")
	if err := os.MkdirAll(filepath.Join(repo, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "pkg", "hello.go"), []byte("package pkg\n\nfunc Greet() string { return \"v1\" }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "initial")
	// Modify pkg/hello.go
	if err := os.WriteFile(filepath.Join(repo, "pkg", "hello.go"), []byte("package pkg\n\nfunc Greet() string { return \"v2\" }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fc := &multiSessionFakeClient{
		statuses: map[string]store.SessionStatus{
			"hs_code_1": {
				Session: store.Session{ID: "hs_code_1", Name: "code-sess", RepoRoot: repo, Status: "active", Phase: "DEV"},
				Members: []store.Member{
					{SessionID: "hs_code_1", Name: "agy", Role: "worker", Driver: "agy", State: "waiting", WorktreePath: repo, BranchName: "feat/demo"},
				},
			},
		},
		posts: map[string][]store.BoardPost{},
		gitCtxs: map[string]worktree.GitContext{
			repo: {
				WorkDir:          repo,
				FolderName:       filepath.Base(repo),
				IsGit:            true,
				IsLinkedWorktree: true,
				Branch:           "feat/linked-demo",
				HeadSHA:          "1234abc",
				HeadSubject:      "initial",
				ModifiedCount:    1,
				ChangedFiles:     []worktree.GitFileStatus{{Code: " M", Path: "pkg/hello.go"}},
			},
		},
	}

	// 1. Right inspector renders minimal 1-line clickable tabs (文件 / Git(1) / 看板) with ZERO pinned 2-line Git card and NO redundant 动态 tab.
	rightM := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_code_1",
		RepoRoot:         repo,
		CockpitRole:      "right",
		WorkspaceMode:    true,
	})
	defer rightM.Close()
	rightM.Update(tea.WindowSizeMsg{Width: 50, Height: 32})
	rightM.Update(rightM.loadSnapshotCmd("hs_code_1", false)())
	rightM.Update(rightM.loadGitContextCmd("agy", true)())
	rightM.Update(rightM.reloadFileTreeCmd()())

	rightView := ansi.Strip(rightM.View())
	for _, want := range []string{"文件", "Git(1)", "看板"} {
		if !strings.Contains(rightView, want) {
			t.Fatalf("expected %q in cockpit right inspector minimal tab bar, got:\n%s", want, rightView)
		}
	}
	if strings.Contains(strings.Split(rightView, "\n")[0], "动态") {
		t.Fatalf("redundant 动态 tab must be removed from cockpit right tab bar, got:\n%s", rightView)
	}
	if strings.Contains(rightView, "[linked-worktree]") {
		t.Fatalf("pinned 2-line Git card must be removed when viewing non-Git tab:\n%s", rightView)
	}
	// Switching to Git tab ('2') shows full linked-worktree Git info.
	rightM.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	gitTabView := ansi.Strip(rightM.View())
	for _, want := range []string{"feat/linked-demo", "[linked-worktree]", "pkg/hello.go"} {
		if !strings.Contains(gitTabView, want) {
			t.Fatalf("expected %q in cockpit right Git tab, got:\n%s", want, gitTabView)
		}
	}

	// Switch to [1]文件 tab, expand pkg/, verify hello.go appears.
	rightM.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	if rightM.activeTab != tabFiles {
		t.Fatalf("expected tabFiles on '1', got %v", rightM.activeTab)
	}
	rightM.Update(tea.KeyMsg{Type: tea.KeyRight}) // expand pkg/
	filesView := ansi.Strip(rightM.View())
	if !strings.Contains(filesView, "pkg") || !strings.Contains(filesView, "hello.go") {
		t.Fatalf("expected expanded pkg/hello.go in [1]文件 tab:\n%s", filesView)
	}

	// 2. Center viewer renders syntax-highlighted source AND red/green Git Diff cleanly with zero broken ANSI.
	centerM := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_code_1",
		RepoRoot:         repo,
		CockpitRole:      "center",
		WorkspaceMode:    true,
	})
	defer centerM.Close()
	centerM.Update(tea.WindowSizeMsg{Width: 88, Height: 30})
	centerM.Update(centerM.loadSnapshotCmd("hs_code_1", false)())

	// Simulate right pane opening pkg/hello.go in Diff mode via workspace_focus.json.
	if err := cockpit.WriteWorkspaceFocus(cockpit.FocusState{
		SessionID:   "hs_code_1",
		MemberName:  "agy",
		CenterMode:  "diff",
		PreviewRoot: repo,
		PreviewPath: "pkg/hello.go",
		PreviewMode: "diff",
		ThemeID:     "tokyo-night",
		UpdatedAt:   time.Now().UnixNano(),
	}); err != nil {
		t.Fatalf("WriteWorkspaceFocus failed: %v", err)
	}
	tickCmd := centerM.applyExternalFocusTick()
	if tickCmd != nil {
		msg := tickCmd()
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, sub := range batch {
				if sub == nil {
					continue
				}
				done := make(chan tea.Msg, 1)
				go func(c tea.Cmd) { done <- c() }(sub)
				select {
				case sm := <-done:
					if _, isPrev := sm.(filePreviewLoadedMsg); isPrev {
						centerM.Update(sm)
					}
				case <-time.After(200 * time.Millisecond):
				}
			}
		}
	}
	if centerM.themeID != "tokyo-night" {
		t.Fatalf("expected center pane to hot-sync theme to tokyo-night, got %q", centerM.themeID)
	}
	diffView := ansi.Strip(centerM.View())
	for _, want := range []string{"Diff: hello.go", "pkg/hello.go", `-func Greet() string { return "v1" }`, `+func Greet() string { return "v2" }`} {
		if !strings.Contains(diffView, want) {
			t.Fatalf("expected %q in center diff viewer:\n%s", want, diffView)
		}
	}

	// Pressing 'd' toggles from Diff -> Syntax-Highlighted File Source with line numbers!
	_, toggleCmd := centerM.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	if toggleCmd == nil {
		t.Fatal("expected loadFilePreviewCmd on 'd' toggle")
	}
	centerM.Update(toggleCmd())
	srcView := ansi.Strip(centerM.View())
	for _, want := range []string{"源码高亮", "  1 │ package pkg", "  3 │ func Greet()"} {
		if !strings.Contains(srcView, want) {
			t.Fatalf("expected %q in center source viewer:\n%s", want, srcView)
		}
	}

	// Pressing 'T' activates Shell mode cleanly.
	centerM.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'T'}})
	if centerM.centerMode != "shell" {
		t.Fatalf("expected centerMode=shell after 'T', got %q", centerM.centerMode)
	}
}

func TestThemesQuickPaletteAndGeometryInWorkspaceMode(t *testing.T) {
	t.Setenv("HIVE_HOME", t.TempDir())
	ApplyTheme("hive-dark")

	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# Workspace Test\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fc := &multiSessionFakeClient{
		sessions: []store.Session{
			{ID: "hs_p1", Name: "task-one", RepoRoot: repo, Status: "active", Phase: "IMPL", MemberCount: 1},
			{ID: "hs_p2", Name: "task-two", RepoRoot: repo, Status: "active", Phase: "REVIEW", MemberCount: 1},
		},
		statuses: map[string]store.SessionStatus{
			"hs_p1": {
				Session: store.Session{ID: "hs_p1", Name: "task-one", RepoRoot: repo, Status: "active", Phase: "IMPL"},
				Members: []store.Member{{SessionID: "hs_p1", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"}},
			},
			"hs_p2": {
				Session: store.Session{ID: "hs_p2", Name: "task-two", RepoRoot: repo, Status: "active", Phase: "REVIEW"},
				Members: []store.Member{{SessionID: "hs_p2", Name: "coord", Role: "coordinator", Driver: "codex", State: "waiting"}},
			},
		},
		posts: map[string][]store.BoardPost{},
	}

	m := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_p1",
		RepoRoot:         repo,
		WorkspaceMode:    true,
	})
	defer m.Close()
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m.Update(m.loadSessionsCmd(false)())
	m.Update(m.loadSnapshotCmd("hs_p1", false)())

	// 1. Ctrl+T opens Theme Picker; selecting Hive Light persists to <HIVE_HOME>/ui-prefs.json.
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlT})
	if m.modal != modalThemePicker {
		t.Fatalf("expected modalThemePicker on Ctrl+T, got %v", m.modal)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyDown}) // Hive Light
	_, saveThemeCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if saveThemeCmd != nil {
		saveThemeCmd()
	}
	if m.themeID != "hive-light" || LoadSavedTheme() != "hive-light" {
		t.Fatalf("expected hive-light persisted, got model=%q saved=%q", m.themeID, LoadSavedTheme())
	}

	// 2. Ctrl+K opens Quick Palette; typing "#task-two" filters sessions and Enter jumps in-place!
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlK})
	if m.modal != modalQuickPalette {
		t.Fatalf("expected modalQuickPalette on Ctrl+K, got %v", m.modal)
	}
	m.paletteInput.SetValue("#task-two")
	m.rebuildPaletteItems()
	if len(m.paletteItems) != 1 || m.paletteItems[0].sessionID != "hs_p2" {
		t.Fatalf("expected #task-two palette hit hs_p2, got %+v", m.paletteItems)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.sessionID != "hs_p2" {
		t.Fatalf("expected Ctrl+K jump to switch session to hs_p2, got %q", m.sessionID)
	}

	// 3. Ctrl+K ":README" opens README.md inline in 2-col WorkspaceMode.
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlK})
	m.paletteInput.SetValue(":README")
	m.rebuildPaletteItems()
	if len(m.paletteItems) == 0 || m.paletteItems[0].relPath != "README.md" {
		t.Fatalf("expected :README file match, got %+v", m.paletteItems)
	}
	_, openCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if openCmd == nil {
		t.Fatal("expected openFilePreviewCmd from Ctrl+K file pick")
	}
	m.Update(openCmd())
	if !m.inlineViewerOpen || !strings.Contains(ansi.Strip(m.View()), "Workspace Test") {
		t.Fatalf("expected inline README reading preview open, inline=%v view:\n%s", m.inlineViewerOpen, ansi.Strip(m.View()))
	}
	// Toggle Markdown source mode via 'm' key and verify raw heading `# Workspace Test` renders cleanly.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'m'}})
	if !strings.Contains(ansi.Strip(m.View()), "# Workspace Test") {
		t.Fatalf("expected raw markdown view after pressing 'm', view:\n%s", ansi.Strip(m.View()))
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'m'}})

	// 4. Geometry & zero broken ANSI across all themes and screen sizes.
	unterminatedESC := regexp.MustCompile(`\x1b\[[0-9;]*$`)
	leakedSGR := regexp.MustCompile(`(?:38;2;\d+;\d+;\d+m|\x1b)`)
	for _, th := range AllThemes() {
		ApplyTheme(th.ID)
		m.themeID = th.ID
		for _, sz := range [][2]int{{60, 22}, {100, 30}, {150, 40}} {
			m.Update(tea.WindowSizeMsg{Width: sz[0], Height: sz[1]})
			frame := m.View()
			lines := strings.Split(frame, "\n")
			if len(lines) > sz[1] {
				t.Fatalf("[%s %dx%d] height overflow: %d > %d", th.ID, sz[0], sz[1], len(lines), sz[1])
			}
			for i, l := range lines {
				if ansi.StringWidth(l) > sz[0] {
					t.Fatalf("[%s %dx%d] line %d width overflow: %d > %d", th.ID, sz[0], sz[1], i, ansi.StringWidth(l), sz[0])
				}
				plain := ansi.Strip(l)
				if unterminatedESC.MatchString(l) || leakedSGR.MatchString(plain) {
					t.Fatalf("[%s %dx%d] line %d broken ANSI: raw=%q plain=%q", th.ID, sz[0], sz[1], i, l, plain)
				}
			}
		}
	}
	ApplyTheme("hive-dark")
}

func TestMemberTierSortingAndStableOrder(t *testing.T) {
	raw := []store.Member{
		{Name: "retired-b", Role: "worker", State: "killed", CreatedAt: 20},
		{Name: "err-late", Role: "worker", State: "failed", StateReason: "exit_1", CreatedAt: 50},
		{Name: "verifier-1", Role: "verifier", State: "waiting", CreatedAt: 10},
		{Name: "retired-a", Role: "verifier", State: "retired", CreatedAt: 15},
		{Name: "quota-hit", Role: "worker", State: "hibernated", StateReason: "quota_exhausted", CreatedAt: 30},
		{Name: "ttl-dirty", Role: "worker", State: "hibernated", StateReason: "ttl_expired_dirty", CreatedAt: 40},
		{Name: "manual-pause", Role: "worker", State: "hibernated", StateReason: "manual_pause_tui", CreatedAt: 25},
		{Name: "worker-early", Role: "worker", State: "waiting", CreatedAt: 12},
		{Name: "worker-busy", Role: "worker", State: "working", CreatedAt: 18},
		{Name: "blocked-agent", Role: "worker", State: "blocked", CreatedAt: 35},
		{Name: "coord", Role: "coordinator", State: "waiting", CreatedAt: 100},
	}

	sorted := SortMembersForDisplay(raw)
	gotNames := make([]string, 0, len(sorted))
	for _, mem := range sorted {
		gotNames = append(gotNames, mem.Name)
	}
	wantNames := []string{
		// Tier 0: Normal (coord first, then worker by CreatedAt ASC, then verifier)
		"coord",
		"worker-early",
		"worker-busy",
		"manual-pause",
		"verifier-1",
		// Tier 1: Abnormal (CreatedAt ASC)
		"quota-hit",
		"blocked-agent",
		"ttl-dirty",
		"err-late",
		// Tier 2: Retired (CreatedAt ASC)
		"retired-a",
		"retired-b",
	}
	if strings.Join(gotNames, ",") != strings.Join(wantNames, ",") {
		t.Fatalf("unexpected 3-tier member order:\n got: %v\nwant: %v", gotNames, wantNames)
	}

	// Verify working/waiting state changes do NOT reorder normal members (no 3s auto-sync cursor jump).
	swapped := make([]store.Member, len(sorted))
	copy(swapped, sorted)
	for i := range swapped {
		if swapped[i].Name == "worker-early" {
			swapped[i].State = "working"
		}
		if swapped[i].Name == "worker-busy" {
			swapped[i].State = "waiting"
		}
	}
	resorted := SortMembersForDisplay(swapped)
	for i := range sorted {
		if resorted[i].Name != sorted[i].Name {
			t.Fatalf("working/waiting toggle must not jump member order at idx %d: got %q want %q", i, resorted[i].Name, sorted[i].Name)
		}
	}

	// Verify activeMemberCounts excludes retired members from denominator.
	working, activeTotal := activeMemberCounts(sorted)
	if working != 1 || activeTotal != 9 {
		t.Fatalf("expected activeMemberCounts=(1, 9), got (%d, %d)", working, activeTotal)
	}
}

func TestWorkspaceTreeAbnormalAndRetiredCollapsibleGroups(t *testing.T) {
	t.Setenv("HIVE_HOME", t.TempDir())
	ApplyTheme("hive-dark")

	repo := t.TempDir()
	now := time.Now().Unix()

	fc := &multiSessionFakeClient{
		sessions: []store.Session{
			{ID: "hs_tier_1", Name: "tier-demo", RepoRoot: repo, Status: "active", Phase: "DEV", LatestSeq: 10, MemberCount: 6, WorkingCount: 1, UpdatedAt: now},
		},
		statuses: map[string]store.SessionStatus{
			"hs_tier_1": {
				Session: store.Session{ID: "hs_tier_1", Name: "tier-demo", RepoRoot: repo, Status: "active", Phase: "DEV", LatestSeq: 10},
				Lease:   store.WriteLease{SessionID: "hs_tier_1", OwnerMember: "coder", Status: "active"},
				Members: []store.Member{
					{SessionID: "hs_tier_1", Name: "retired-old", Role: "worker", Driver: "codex", State: "killed", LastReadSeq: 0, CreatedAt: 1},
					{SessionID: "hs_tier_1", Name: "quota-bot", Role: "worker", Driver: "agy", State: "hibernated", StateReason: "quota_exhausted", LastReadSeq: 10, CreatedAt: 3},
					{SessionID: "hs_tier_1", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting", LastReadSeq: 10, CreatedAt: 5},
					{SessionID: "hs_tier_1", Name: "fail-bot", Role: "worker", Driver: "agy", State: "failed", StateReason: "exit_code_1", LastReadSeq: 10, CreatedAt: 4},
					{SessionID: "hs_tier_1", Name: "coder", Role: "worker", Driver: "codex", State: "working", LastReadSeq: 8, CreatedAt: 2},
					{SessionID: "hs_tier_1", Name: "retired-2", Role: "verifier", Driver: "agy", State: "retired", LastReadSeq: 0, CreatedAt: 6},
				},
			},
		},
		posts: map[string][]store.BoardPost{},
	}

	m := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_tier_1",
		RepoRoot:         repo,
		CockpitRole:      "left",
		WorkspaceMode:    true,
	})
	defer m.Close()

	m.Update(tea.WindowSizeMsg{Width: 44, Height: 42})
	m.Update(m.loadSessionsCmd(false)())
	m.Update(m.loadSnapshotCmd("hs_tier_1", false)())

	// 1. Default state: Abnormal group is EXPANDED (shows @quota-bot, @fail-bot),
	//    Retired group is COLLAPSED (shows "▸ 📦 已退役 (2)" and hides @retired-old / @retired-2).
	nodes := m.workspaceTreeNodes()
	var keys []string
	var sessUnread int
	for _, n := range nodes {
		keys = append(keys, n.stableKey())
		if n.kind == nodeSession && n.sessionID == "hs_tier_1" {
			sessUnread = n.unreadCount
		}
	}
	// Only @coder has unread (10 - 8 = 2); retired members (LastReadSeq=0) must NOT inflate sessUnread!
	if sessUnread != 2 {
		t.Fatalf("expected sessUnread=2 (retired members excluded), got %d", sessUnread)
	}
	wantDefaultOrder := []string{
		"mem:hs_tier_1:coord",
		"mem:hs_tier_1:coder",
		"mgrp:hs_tier_1:abnormal",
		"mem:hs_tier_1:quota-bot",
		"mem:hs_tier_1:fail-bot",
		"mgrp:hs_tier_1:retired",
		"addmem:hs_tier_1",
		"plan:hs_tier_1",
	}
	joinedKeys := strings.Join(keys, ",")
	if !strings.Contains(joinedKeys, strings.Join(wantDefaultOrder, ",")) {
		t.Fatalf("unexpected default tree keys order:\n got: %v\nwant subsequence: %v", keys, wantDefaultOrder)
	}
	viewDefault := ansi.Strip(m.View())
	for _, want := range []string{"▾ ⚠ 异常角色 (2)", "@quota-bot", "@fail-bot", "▸ 📦 已退役 (2)"} {
		if !strings.Contains(viewDefault, want) {
			t.Fatalf("expected %q in default tree view:\n%s", want, viewDefault)
		}
	}
	if strings.Contains(viewDefault, "@retired-old") {
		t.Fatalf("retired member @retired-old must be hidden while retired group is collapsed:\n%s", viewDefault)
	}

	// 2. Fold abnormal group via Left arrow; pressing Left again jumps up to parent sess:hs_tier_1.
	if !m.selectTreeNodeByKey("mgrp:hs_tier_1:abnormal") {
		t.Fatal("expected mgrp:hs_tier_1:abnormal node")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyLeft}) // collapse abnormal
	if !m.collapsedAbnormal["hs_tier_1"] {
		t.Fatal("expected abnormal group collapsed on KeyLeft")
	}
	if strings.Contains(ansi.Strip(m.View()), "@quota-bot") {
		t.Fatalf("expected @quota-bot hidden after collapsing abnormal group")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyLeft}) // already collapsed -> jump to parent session
	if cur := m.selectedTreeNode(); cur == nil || cur.stableKey() != "sess:hs_tier_1" {
		t.Fatalf("expected KeyLeft on collapsed group to jump to sess:hs_tier_1, got %+v", cur)
	}

	// Expand abnormal group via Right arrow; in 3-column cockpit left, bare Right arrow never jumps
	// into the center native CLI (Shift+←/→ or F1-F3 switch columns symmetrically), while Down enters
	// @quota-bot and Left returns to group.
	var rightFocusedSlot string
	m.focusSlotFn = func(_ string, slot string) error {
		rightFocusedSlot = slot
		return nil
	}
	m.selectTreeNodeByKey("mgrp:hs_tier_1:abnormal")
	m.Update(tea.KeyMsg{Type: tea.KeyRight}) // expand
	if m.collapsedAbnormal["hs_tier_1"] {
		t.Fatal("expected abnormal group expanded on KeyRight")
	}
	if _, focusCmd := m.Update(tea.KeyMsg{Type: tea.KeyRight}); focusCmd != nil {
		focusCmd()
	}
	if rightFocusedSlot != "" {
		t.Fatalf("bare KeyRight on expanded abnormal group must not jump focus, got %q", rightFocusedSlot)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyDown}) // enter first child (@quota-bot)
	if cur := m.selectedTreeNode(); cur == nil || cur.stableKey() != "mem:hs_tier_1:quota-bot" {
		t.Fatalf("expected KeyDown on expanded abnormal group to enter @quota-bot, got %+v", cur)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyLeft}) // jump back to group header
	if cur := m.selectedTreeNode(); cur == nil || cur.stableKey() != "mgrp:hs_tier_1:abnormal" {
		t.Fatalf("expected KeyLeft on abnormal child to return to mgrp:hs_tier_1:abnormal, got %+v", cur)
	}

	// 3. Expand retired group via Enter (and Space toggles), verify ⊘ icon, ·已退役 tag, 0 unread, and memberIdx alignment.
	if !m.selectTreeNodeByKey("mgrp:hs_tier_1:retired") {
		t.Fatal("expected mgrp:hs_tier_1:retired node")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !m.expandedRetired["hs_tier_1"] {
		t.Fatal("expected retired group expanded on Enter")
	}
	viewExpanded := ansi.Strip(m.View())
	for _, want := range []string{"▾ 📦 已退役 (2)", "─ ◈ @retired-old", "─ ▲ @retired-2"} {
		if !strings.Contains(viewExpanded, want) {
			t.Fatalf("expected %q in expanded retired tree view:\n%s", want, viewExpanded)
		}
	}
	// Move into retired child and verify m.status.Members[node.memberIdx].Name == "retired-old" and Left jumps back to group.
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	curRet := m.selectedTreeNode()
	if curRet == nil || curRet.memberName != "retired-old" {
		t.Fatalf("expected @retired-old selected, got %+v", curRet)
	}
	if curRet.unreadCount != 0 {
		t.Fatalf("expected retired member unreadCount=0, got %d", curRet.unreadCount)
	}
	if curRet.memberIdx < 0 || curRet.memberIdx >= len(m.status.Members) || m.status.Members[curRet.memberIdx].Name != "retired-old" {
		t.Fatalf("memberIdx mismatch for @retired-old: idx=%d members=%+v", curRet.memberIdx, m.status.Members)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyLeft})
	if cur := m.selectedTreeNode(); cur == nil || cur.stableKey() != "mgrp:hs_tier_1:retired" {
		t.Fatalf("expected KeyLeft on retired child to return to mgrp:hs_tier_1:retired, got %+v", cur)
	}
	// Space collapses retired group again.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	if m.expandedRetired["hs_tier_1"] {
		t.Fatal("expected Space to collapse retired group")
	}

	// 4. Verify live stream member transition re-sorts and re-anchors selectedMember cleanly.
	m.selectTreeNodeByKey("mem:hs_tier_1:coder")
	m.onTreeCursorChanged()
	if cur := m.currentMember(); cur == nil || cur.Name != "coder" {
		t.Fatalf("expected @coder selected, got %+v", cur)
	}
	m.Update(streamEventMsg{ev: daemon.StreamEvent{
		SessionID:  "hs_tier_1",
		Kind:       "member",
		MemberName: "coder",
		Member:     &store.Member{SessionID: "hs_tier_1", Name: "coder", Role: "worker", Driver: "codex", State: "failed", StateReason: "crash", CreatedAt: 2},
	}})
	if cur := m.currentMember(); cur == nil || cur.Name != "coder" {
		t.Fatalf("expected @coder to stay anchored after transitioning to abnormal tier, got %+v", cur)
	}
	// Verify @coder now sits in Abnormal tier after @coord.
	if m.status.Members[0].Name != "coord" || m.status.Members[1].Name != "coder" {
		t.Fatalf("expected sorted order [coord, coder(abnormal), ...], got %+v", m.status.Members)
	}

	// 5. Verify traditional --2col roster & header show active denominator (4 non-retired) and section dividers.
	mClassic := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_tier_1",
		RepoRoot:         repo,
		WorkspaceMode:    false,
	})
	defer mClassic.Close()
	mClassic.Update(tea.WindowSizeMsg{Width: 110, Height: 38})
	mClassic.Update(mClassic.loadSnapshotCmd("hs_tier_1", false)())
	classicView := ansi.Strip(mClassic.View())
	for _, want := range []string{"● 1/4", "团队角色 (4 · 2已退役)", "⚠ 异常角色 (2)", "📦 已退役 (2)", "─ ◈ @retired-old"} {
		if !strings.Contains(classicView, want) {
			t.Fatalf("expected %q in classic 2-col view:\n%s", want, classicView)
		}
	}
}

func TestWorkingMemberOpenNotBlockedAndCenterShowsLiveEvents(t *testing.T) {
	t.Setenv("HIVE_HOME", t.TempDir())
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
	ApplyTheme("hive-dark")

	repo := t.TempDir()
	now := time.Now().Unix()

	fc := &multiSessionFakeClient{
		sessions: []store.Session{
			{ID: "hs_work_1", Name: "working-demo", RepoRoot: repo, Status: "active", Phase: "DEV", MemberCount: 2, WorkingCount: 1, UpdatedAt: now},
		},
		statuses: map[string]store.SessionStatus{
			"hs_work_1": {
				Session: store.Session{ID: "hs_work_1", Name: "working-demo", RepoRoot: repo, Status: "active", Phase: "DEV"},
				Lease:   store.WriteLease{SessionID: "hs_work_1", OwnerMember: "gpt", Status: "active"},
				Members: []store.Member{
					{SessionID: "hs_work_1", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"},
					{SessionID: "hs_work_1", Name: "gpt", Role: "worker", Driver: "codex", Model: "gpt-5.4", State: "working", ActiveTurnID: "turn_gpt_01", WorktreePath: repo},
				},
			},
		},
		posts: map[string][]store.BoardPost{},
		events: map[string][]store.TurnEvent{
			"hs_work_1:gpt": {
				{ID: 1, SessionID: "hs_work_1", TurnID: "turn_gpt_01", MemberName: "gpt", Kind: "thinking", Summary: "分析无头跟随切换路径", CreatedAt: now - 2},
				{ID: 2, SessionID: "hs_work_1", TurnID: "turn_gpt_01", MemberName: "gpt", Kind: "tool_call", Summary: "go test ./internal/tui", CreatedAt: now - 1},
				{ID: 3, SessionID: "hs_work_1", TurnID: "turn_gpt_01", MemberName: "gpt", Kind: "tool_result", Summary: "PASS ok 0.52s", CreatedAt: now},
				{ID: 4, SessionID: "hs_work_1", TurnID: "turn_gpt_01", MemberName: "gpt", Kind: "error", Summary: "", Detail: "\n首行异常摘要\r\n第二行堆栈不应破框\n第三行细节", CreatedAt: now},
			},
		},
	}

	// 1. Cockpit Left: pressing Enter (or openMemberWithLayoutCmd) on working @gpt must NOT block with error!
	leftM := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_work_1",
		RepoRoot:         repo,
		CockpitRole:      "left",
		WorkspaceMode:    true,
	})
	defer leftM.Close()
	leftM.Update(tea.WindowSizeMsg{Width: 42, Height: 34})
	leftM.Update(leftM.loadSessionsCmd(false)())
	leftM.Update(leftM.loadSnapshotCmd("hs_work_1", false)())

	gptMem := leftM.status.Members[1]
	if gptMem.Name != "gpt" || gptMem.State != "working" {
		t.Fatalf("expected working @gpt at idx 1, got %+v", gptMem)
	}
	cmd := leftM.openMemberWithLayoutCmd(gptMem, bootstrap.LayoutSplit, false)
	if cmd == nil {
		t.Fatal("expected non-nil activation cmd for working @gpt in cockpit left")
	}
	if leftM.noticeIsErr {
		t.Fatalf("expected non-error notice for working @gpt, got err notice=%q", leftM.notice)
	}
	if strings.Contains(leftM.notice, "正在无头执行中，请先在菜单中暂停后再接管") {
		t.Fatalf("legacy hard-block error must be removed, got %q", leftM.notice)
	}
	wantNotice := "已在中间列打开 @gpt（实时跟随无头执行，结束后自动切入原生 CLI）"
	if leftM.notice != wantNotice {
		t.Fatalf("unexpected cockpit left notice:\n got: %q\nwant: %q", leftM.notice, wantNotice)
	}

	// 2. Non-cockpit (2-col Ghostty): openMemberWithLayoutCmd on working @gpt must also launch `hive open` without blocking.
	classicM := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_work_1",
		RepoRoot:         repo,
		WorkspaceMode:    false,
	})
	defer classicM.Close()
	classicM.Update(tea.WindowSizeMsg{Width: 110, Height: 32})
	classicM.Update(classicM.loadSnapshotCmd("hs_work_1", false)())
	splitCmd := classicM.openMemberWithLayoutCmd(gptMem, bootstrap.LayoutSplit, false)
	if splitCmd == nil {
		t.Fatal("expected non-nil split launch cmd for working @gpt in 2-col mode")
	}
	if classicM.noticeIsErr || strings.Contains(classicM.notice, "正在无头执行中，请先在菜单中暂停后再接管") {
		t.Fatalf("expected non-blocking notice in 2-col mode, got isErr=%v notice=%q", classicM.noticeIsErr, classicM.notice)
	}

	// 3. Cockpit Center placeholder: when cursor stops on working @gpt, show background-execution header + live events (💭/🔧/✓) and NEVER "（待命）".
	centerM := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_work_1",
		RepoRoot:         repo,
		CockpitRole:      "center",
		WorkspaceMode:    true,
	})
	defer centerM.Close()
	centerM.Update(tea.WindowSizeMsg{Width: 96, Height: 30})
	centerM.Update(centerM.loadSnapshotCmd("hs_work_1", false)())
	centerM.selectedMember = 1 // @gpt
	centerM.Update(centerM.loadMemberEventsCmd("hs_work_1", "gpt")())

	centerView := ansi.Strip(centerM.View())
	for _, want := range []string{
		"@gpt 正在后台执行中（按 Enter 实时跟随并自动切入原生 CLI）",
		"turn_gpt_01",
		"💭",
		"分析无头跟随切换路径",
		"🔧",
		"go test ./internal/tui",
		"✓",
		"PASS ok 0.52s",
		"首行异常摘要",
	} {
		if !strings.Contains(centerView, want) {
			t.Fatalf("expected %q in cockpit center view for working @gpt:\n%s", want, centerView)
		}
	}
	if strings.Contains(centerView, "第二行堆栈不应破框") {
		t.Fatalf("multiline Detail must be collapsed to first line without breaking panel box:\n%s", centerView)
	}
	if strings.Contains(centerView, "（待命）") {
		t.Fatalf("working @gpt center placeholder must NOT display '（待命）':\n%s", centerView)
	}

	// 4. Verify working @gpt center placeholder obeys geometry, intact borders & zero broken ANSI across narrow/wide sizes.
	unterminatedESC := regexp.MustCompile(`\x1b\[[0-9;]*$`)
	for _, sz := range [][2]int{{60, 20}, {96, 30}} {
		centerM.Update(tea.WindowSizeMsg{Width: sz[0], Height: sz[1]})
		rawFrame := centerM.View()
		lines := strings.Split(rawFrame, "\n")
		if len(lines) > sz[1] {
			t.Fatalf("[%dx%d] working center height overflow: %d > %d", sz[0], sz[1], len(lines), sz[1])
		}
		for idx, line := range lines {
			if ansi.StringWidth(line) > sz[0] {
				t.Fatalf("[%dx%d] working center line %d width overflow: %d > %d", sz[0], sz[1], idx, ansi.StringWidth(line), sz[0])
			}
			if unterminatedESC.MatchString(line) {
				t.Fatalf("[%dx%d] working center line %d unterminated ANSI: %q", sz[0], sz[1], idx, line)
			}
			plain := ansi.Strip(line)
			if strings.ContainsAny(plain, "╭╮╰╯") {
				t.Fatalf("[%dx%d] cockpit center must be frameless (no ╭╮╰╯), line %d: %q", sz[0], sz[1], idx, plain)
			}
		}
	}
}

func TestFormatCenterLiveEventLineCollapsesMultilineDetail(t *testing.T) {
	ev := store.TurnEvent{
		Kind:      "error",
		Summary:   "   \n\t  ",
		Detail:    "\n\r\n\t首行真实错误信息\t细节\n第二行堆栈不应出现\n第三行也不应出现",
		CreatedAt: time.Unix(1_700_000_000, 0).Unix(),
	}
	line := ansi.Strip(formatCenterLiveEventLine(ev))
	if strings.ContainsAny(line, "\r\n\t") {
		t.Fatalf("formatted live event line must be single-line without tabs/newlines: %q", line)
	}
	if !strings.Contains(line, "首行真实错误信息") {
		t.Fatalf("expected first non-empty line of Detail in formatted output, got %q", line)
	}
	if strings.Contains(line, "第二行堆栈不应出现") {
		t.Fatalf("subsequent lines must be collapsed out, got %q", line)
	}
}

func TestM4TerminalStatusBarSettingsModalAndPersistence(t *testing.T) {
	hiveHome := t.TempDir()
	t.Setenv("HIVE_HOME", hiveHome)
	ApplyTheme("hive-dark")
	defer ApplyTheme("hive-dark")

	repo := t.TempDir()
	now := time.Now().Unix()
	fc := &multiSessionFakeClient{
		sessions: []store.Session{
			{ID: "hs_m4_1", Name: "m4-demo", RepoRoot: repo, Status: "active", Phase: "CODING", MemberCount: 2, WorkingCount: 1, UpdatedAt: now},
		},
		statuses: map[string]store.SessionStatus{
			"hs_m4_1": {
				Session: store.Session{ID: "hs_m4_1", Name: "m4-demo", RepoRoot: repo, Status: "active", Phase: "CODING"},
				Lease:   store.WriteLease{SessionID: "hs_m4_1", OwnerMember: "gpt", Status: "active"},
				Members: []store.Member{
					{SessionID: "hs_m4_1", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"},
					{SessionID: "hs_m4_1", Name: "gpt", Role: "worker", Driver: "codex", State: "working"},
				},
			},
		},
		posts:  map[string][]store.BoardPost{},
		events: map[string][]store.TurnEvent{},
	}

	m := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_m4_1",
		RepoRoot:         repo,
		WorkspaceMode:    true,
	})
	defer m.Close()
	m.Update(tea.WindowSizeMsg{Width: 112, Height: 32})
	m.Update(m.loadSessionsCmd(false)())
	m.Update(m.loadSnapshotCmd("hs_m4_1", false)())
	m.gitCtx = worktree.GitContext{IsGit: true, Branch: "feat/m4-term", WorkDir: repo}
	m.hostRes = hostResourceSnapshot{
		TurnsFootprintMB: 1536,
		SwapMB:           2048,
		FreeDiskGB:       42,
		SampledAt:        time.Now(),
	}

	// 1. High-density compact status bar shows session, branch, active count, mem/swap/disk, and settings shortcut.
	statusLine := ansi.Strip(m.renderCompactStatusBarLine(112))
	for _, want := range []string{"m4-demo", "⎇ feat/m4-term", "● 1/2", "Mem 1.5G", "Swap 2.0G", "Disk 42G", "[^,]设置"} {
		if !strings.Contains(statusLine, want) {
			t.Fatalf("expected %q in status bar, got %q", want, statusLine)
		}
	}
	if ansi.StringWidth(statusLine) > 112 {
		t.Fatalf("status bar width overflow: %d > 112", ansi.StringWidth(statusLine))
	}

	// 2. Open settings modal via /settings command bar, preview theme, Esc restores previous theme.
	m.executeCommandBar("/settings")
	if m.modal != modalSettings {
		t.Fatalf("expected modalSettings via /settings, got %v", m.modal)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRight}) // preview next theme
	if m.themeID == "hive-dark" {
		t.Fatalf("expected theme preview to change from hive-dark")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.modal != modalNone || m.themeID != "hive-dark" {
		t.Fatalf("expected Esc to close modal and restore hive-dark, modal=%v theme=%q", m.modal, m.themeID)
	}

	// 3. Open settings modal via Ctrl+, shortcut, change theme + thresholds + idle sleep, Enter saves to disk!
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{','}})
	if m.modal != modalSettings {
		t.Fatalf("expected modalSettings via ',' shortcut, got %v", m.modal)
	}
	modalView := ansi.Strip(m.View())
	for _, want := range []string{"设置中心", "单 Turn 物理足迹上限", "全机 Turn 汇总上限", "全机 Swap 熔断上限", "系统盘最低安全余量", "空闲终端自动休眠"} {
		if !strings.Contains(modalView, want) {
			t.Fatalf("expected %q in settings modal view:\n%s", want, modalView)
		}
	}

	// Switch theme right once -> hive-light
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	// Row 1 (MaxTurnFootprintMB, default 0): increase 512 -> 512
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	// Row 2 (MaxTotalTurnsFootprintMB, default 0): increase 512 -> 512
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	// Row 3 (MaxSystemSwapMB, default 0): increase 1024 -> 1024
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	// Row 4 (MinFreeDiskGB, default 0): increase 1 -> 1
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	// Row 5 (IdleTerminalSleepMins): decrease 5 -> 25
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m.Update(tea.KeyMsg{Type: tea.KeyLeft})

	_, saveCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != modalNone {
		t.Fatalf("expected settings modal closed after Enter, err=%q", m.settingsErr)
	}
	if saveCmd == nil {
		t.Fatal("expected non-nil saveSettingsCmd")
	}
	savedMsg := saveCmd()
	m.Update(savedMsg)
	if m.noticeIsErr {
		t.Fatalf("unexpected error saving settings: %q", m.notice)
	}

	// Verify persisted ~/.hive/config.toml & ~/.hive/ui-prefs.json
	if gotTheme := LoadSavedTheme(); gotTheme != "hive-light" {
		t.Fatalf("expected persisted theme=hive-light, got %q", gotTheme)
	}
	reloadedCfg, err := config.LoadRepoConfig("")
	if err != nil {
		t.Fatalf("LoadRepoConfig after settings save: %v", err)
	}
	if reloadedCfg.Limits.MaxTurnFootprintMB != 512 ||
		reloadedCfg.Limits.MaxTotalTurnsFootprintMB != 512 ||
		reloadedCfg.Limits.MaxSystemSwapMB != 1024 ||
		reloadedCfg.Limits.MinFreeDiskGB != 1 ||
		reloadedCfg.Limits.IdleTerminalSleepMins != 25 {
		t.Fatalf("unexpected persisted limits: %+v", reloadedCfg.Limits)
	}
}

func TestM4TerminalIdleTmuxPaneSleepAndResumeWake(t *testing.T) {
	t.Setenv("HIVE_HOME", t.TempDir())
	repo := t.TempDir()
	nowUnix := time.Now().Unix()
	fc := &multiSessionFakeClient{
		sessions: []store.Session{
			{ID: "hs_sleep_1", Name: "sleep-demo", RepoRoot: repo, Status: "active", Phase: "CODING", MemberCount: 2, UpdatedAt: nowUnix},
		},
		statuses: map[string]store.SessionStatus{
			"hs_sleep_1": {
				Session: store.Session{ID: "hs_sleep_1", Name: "sleep-demo", RepoRoot: repo, Status: "active", Phase: "CODING"},
				Lease:   store.WriteLease{SessionID: "hs_sleep_1", OwnerMember: "gpt", Status: "active"},
				Members: []store.Member{
					{SessionID: "hs_sleep_1", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"},
					{SessionID: "hs_sleep_1", Name: "gpt", Role: "worker", Driver: "codex", State: "waiting", NativeSessionID: "codex-resume-id-7"},
				},
			},
		},
		posts:  map[string][]store.BoardPost{},
		events: map[string][]store.TurnEvent{},
	}

	m := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_sleep_1",
		RepoRoot:         repo,
		CockpitRole:      "left",
		WorkspaceMode:    true,
	})
	defer m.Close()
	m.Update(tea.WindowSizeMsg{Width: 46, Height: 30})
	m.Update(m.loadSessionsCmd(false)())
	m.Update(m.loadSnapshotCmd("hs_sleep_1", false)())

	// Inject mock idle sleep hook simulating @gpt pane idle for 45m while @coord is focused.
	now := time.Unix(1_800_000_000, 0)
	var capturedOpts cockpit.IdleSleepOptions
	m.idleSleepFn = func(_ string, opts cockpit.IdleSleepOptions) ([]cockpit.SleptPane, error) {
		capturedOpts = opts
		return []cockpit.SleptPane{
			{PaneID: "%9", SessionID: "hs_sleep_1", MemberName: "gpt", Role: cockpit.AgentPaneRole("hs_sleep_1", "gpt"), IdleSecs: 2700},
		}, nil
	}

	sweepCmd := m.reapIdleTmuxPanesCmd(now)
	if sweepCmd == nil {
		t.Fatal("expected non-nil reapIdleTmuxPanesCmd")
	}
	m.Update(sweepCmd())

	if capturedOpts.ActiveMemberName != "coord" || capturedOpts.IdleMins != 30 {
		t.Fatalf("unexpected IdleSleepOptions passed: %+v", capturedOpts)
	}
	if !m.isMemberPaneSlept("hs_sleep_1", "gpt") {
		t.Fatal("expected @gpt recorded as slept in m.sleptPanes")
	}
	leftView := ansi.Strip(m.View())
	if !strings.Contains(leftView, "💤") {
		t.Fatalf("expected 💤 indicator in left view after idle sleep:\n%s", leftView)
	}

	// Center view on slept @gpt shows clean sleep overlay prompt.
	centerM := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_sleep_1",
		RepoRoot:         repo,
		CockpitRole:      "center",
		WorkspaceMode:    true,
	})
	defer centerM.Close()
	centerM.Update(tea.WindowSizeMsg{Width: 92, Height: 26})
	centerM.Update(centerM.loadSnapshotCmd("hs_sleep_1", false)())
	centerM.selectedMember = 1 // @gpt
	centerM.sleptPanes[memberPaneKey("hs_sleep_1", "gpt")] = now
	centerView := ansi.Strip(centerM.View())
	if !strings.Contains(centerView, "终端已空闲休眠释放内存") || !strings.Contains(centerView, "--resume") {
		t.Fatalf("expected idle sleep notice with --resume hint in center view:\n%s", centerView)
	}
	// Empty center view should stay minimal without bloated promo headline.
	centerM.selectedMember = -1
	emptyCenterView := ansi.Strip(centerM.View())
	if strings.Contains(emptyCenterView, "Hive 零跳转三列工作台") {
		t.Fatalf("expected minimal center empty view without promo copy:\n%s", emptyCenterView)
	}

	// Pressing Enter / opening @gpt clears slept state and gives instant --resume wake notice!
	gptMem := m.status.Members[1]
	wakeCmd := m.openMemberWithLayoutCmd(gptMem, bootstrap.LayoutSplit, false)
	if wakeCmd == nil {
		t.Fatal("expected non-nil wake cmd when opening slept member")
	}
	if m.isMemberPaneSlept("hs_sleep_1", "gpt") {
		t.Fatal("expected slept state cleared upon waking @gpt")
	}
	if !strings.Contains(m.notice, "已秒级无损唤醒 @gpt（--resume 续接原会话）") {
		t.Fatalf("expected --resume wake notice, got %q", m.notice)
	}
}

func TestSidebarNavigationPreservesCenterPreviewAndRemovesIntroCards(t *testing.T) {
	t.Setenv("HIVE_HOME", t.TempDir())
	repo := t.TempDir()
	samplePath := filepath.Join(repo, "README.md")
	if err := os.WriteFile(samplePath, []byte("# Demo Project\n\nPreview content stays visible!\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()

	fc := &multiSessionFakeClient{
		sessions: []store.Session{
			{ID: "hs_prev_1", Name: "preview-keep", RepoRoot: repo, Status: "active", Phase: "CODING", MemberCount: 2, UpdatedAt: now},
		},
		statuses: map[string]store.SessionStatus{
			"hs_prev_1": {
				Session: store.Session{ID: "hs_prev_1", Name: "preview-keep", RepoRoot: repo, Status: "active", Phase: "CODING"},
				Lease:   store.WriteLease{SessionID: "hs_prev_1", OwnerMember: "gpt", Status: "active"},
				Members: []store.Member{
					{SessionID: "hs_prev_1", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"},
					{SessionID: "hs_prev_1", Name: "gpt", Role: "worker", Driver: "codex", State: "waiting"},
				},
			},
		},
		posts:  map[string][]store.BoardPost{},
		events: map[string][]store.TurnEvent{},
	}

	// 1. Left pane: moving ↑/↓ across Project / Session / Member / +Add / PLAN must NEVER clobber centerMode="diff" or previewPath!
	leftM := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_prev_1",
		RepoRoot:         repo,
		CockpitRole:      "left",
		WorkspaceMode:    true,
	})
	defer leftM.Close()
	leftM.Update(tea.WindowSizeMsg{Width: 42, Height: 30})
	leftM.Update(leftM.loadSessionsCmd(false)())
	leftM.Update(leftM.loadSnapshotCmd("hs_prev_1", false)())
	leftM.centerMode = "diff"
	leftM.previewRoot = repo
	leftM.previewPath = "README.md"
	leftM.previewMode = "diff"

	// Navigate across every single node in the tree via down/up arrows.
	nodes := leftM.workspaceTreeNodes()
	for i := 0; i < len(nodes); i++ {
		leftM.treeIdx = i
		leftM.onTreeCursorChanged()
		if leftM.centerMode != "diff" || leftM.previewPath != "README.md" {
			t.Fatalf("node %d (%v) clobbered preview state: centerMode=%q previewPath=%q",
				i, nodes[i].kind, leftM.centerMode, leftM.previewPath)
		}
	}

	// 2. Center pane: whenever previewPath is set, moving selection onto Member / +Add / PLAN
	//    (even if external focus had centerMode="agent") ALWAYS keeps rendering the preview viewer!
	centerM := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_prev_1",
		RepoRoot:         repo,
		CockpitRole:      "center",
		WorkspaceMode:    true,
	})
	defer centerM.Close()
	centerM.Update(tea.WindowSizeMsg{Width: 96, Height: 28})
	centerM.Update(centerM.loadSnapshotCmd("hs_prev_1", false)())
	centerM.previewRoot = repo
	centerM.previewPath = "README.md"
	centerM.previewMode = "file"
	centerM.centerMode = "agent" // simulate mismatched external center_mode
	centerM.Update(centerM.loadFilePreviewCmd(repo, "README.md", "file")())

	for _, selIdx := range []int{0, 1, len(centerM.status.Members), len(centerM.status.Members) + 1} {
		centerM.selectedMember = selIdx
		view := ansi.Strip(centerM.View())
		if !strings.Contains(view, "Preview content stays visible!") {
			t.Fatalf("selectedMember=%d lost center preview! View:\n%s", selIdx, view)
		}
		if strings.Contains(view, "添加团队新角色") || strings.Contains(view, "支持 4 种可选工作区") {
			t.Fatalf("selectedMember=%d rendered legacy intro card! View:\n%s", selIdx, view)
		}
	}

	// 3. Cold-start center pane with no explicit preview auto-selects README.md on fileTreeLoadedMsg!
	coldM := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_prev_1",
		RepoRoot:         repo,
		CockpitRole:      "center",
		WorkspaceMode:    true,
	})
	defer coldM.Close()
	coldM.Update(tea.WindowSizeMsg{Width: 96, Height: 28})
	coldM.Update(coldM.loadSnapshotCmd("hs_prev_1", false)())
	_, previewCmd := coldM.Update(coldM.loadFileTreeForDirCmd(repo)())
	if previewCmd == nil {
		t.Fatal("expected cold-start center pane to auto-load README.md preview on fileTreeLoadedMsg")
	}
	coldM.Update(previewCmd())
	coldView := ansi.Strip(coldM.View())
	if !strings.Contains(coldView, "Preview content stays visible!") {
		t.Fatalf("expected auto-loaded README.md preview in cold-start center view:\n%s", coldView)
	}
}

func TestCockpitFramelessThreeDotHandlesArrowNavAndOSC22Cursor(t *testing.T) {
	t.Setenv("HIVE_HOME", t.TempDir())
	repo := t.TempDir()
	subDir := filepath.Join(repo, "src")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()

	fc := &multiSessionFakeClient{
		sessions: []store.Session{
			{ID: "hs_ux_1", Name: "ux-demo", RepoRoot: repo, Status: "active", Phase: "CODING", MemberCount: 2, UpdatedAt: now},
		},
		statuses: map[string]store.SessionStatus{
			"hs_ux_1": {
				Session: store.Session{ID: "hs_ux_1", Name: "ux-demo", RepoRoot: repo, Status: "active", Phase: "CODING"},
				Lease:   store.WriteLease{SessionID: "hs_ux_1", OwnerMember: "coord", Status: "active"},
				Members: []store.Member{
					{SessionID: "hs_ux_1", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"},
					{SessionID: "hs_ux_1", Name: "gpt", Role: "worker", Driver: "codex", State: "waiting"},
				},
			},
		},
		posts:  map[string][]store.BoardPost{},
		events: map[string][]store.TurnEvent{},
	}

	// 1. Verify OSC 22 sequence formatting (direct vs tmux DCS passthrough).
	if got := BuildOSC22CursorSequence("ew-resize", false); got != "\x1b]22;ew-resize\x07" {
		t.Fatalf("direct OSC 22 = %q", got)
	}
	if got := BuildOSC22CursorSequence("ew-resize", true); got != "\x1bPtmux;\x1b\x1b]22;ew-resize\x07\x1b\\" {
		t.Fatalf("tmux passthrough OSC 22 = %q", got)
	}
	if got := BuildOSC22CursorSequence("default", true); got != "\x1bPtmux;\x1b\x1b]22;default\x07\x1b\\" {
		t.Fatalf("tmux passthrough default OSC 22 = %q", got)
	}

	// 2. Verify all 3 cockpit panes render completely frameless (zero ╭╮╰╯), with centered 3-dot handles on left & right.
	leftM := NewBoardModelWithOptions(fc, BoardOptions{InitialSessionID: "hs_ux_1", RepoRoot: repo, CockpitRole: "left", WorkspaceMode: true})
	defer leftM.Close()
	leftM.Update(tea.WindowSizeMsg{Width: 40, Height: 24})
	leftM.Update(leftM.loadSessionsCmd(false)())
	leftM.Update(leftM.loadSnapshotCmd("hs_ux_1", false)())

	centerM := NewBoardModelWithOptions(fc, BoardOptions{InitialSessionID: "hs_ux_1", RepoRoot: repo, CockpitRole: "center", WorkspaceMode: true})
	defer centerM.Close()
	centerM.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	centerM.Update(centerM.loadSnapshotCmd("hs_ux_1", false)())

	rightM := NewBoardModelWithOptions(fc, BoardOptions{InitialSessionID: "hs_ux_1", RepoRoot: repo, CockpitRole: "right", WorkspaceMode: true})
	defer rightM.Close()
	rightM.Update(tea.WindowSizeMsg{Width: 46, Height: 24})
	rightM.Update(rightM.loadSnapshotCmd("hs_ux_1", false)())
	rightM.Update(rightM.loadFileTreeForDirCmd(repo)())

	checkNoBoxChars := func(label, frame string) {
		plain := ansi.Strip(frame)
		if strings.ContainsAny(plain, "╭╮╰╯") {
			t.Fatalf("%s must be frameless without ╭╮╰╯:\n%s", label, plain)
		}
	}

	leftPlain := ansi.Strip(leftM.View())
	checkNoBoxChars("left", leftPlain)
	if strings.Contains(leftPlain, "•") {
		t.Fatalf("left cockpit pane must NOT render legacy 3-dot drag handle:\n%s", leftPlain)
	}

	checkNoBoxChars("center", centerM.View())

	rightPlain := ansi.Strip(rightM.View())
	checkNoBoxChars("right", rightPlain)
	if strings.Contains(rightPlain, "•") {
		t.Fatalf("right cockpit pane must NOT render legacy 3-dot drag handle:\n%s", rightPlain)
	}

	// Focus / Blur updates indicator dot cleanly.
	rightM.Update(tea.FocusMsg{})
	if !strings.Contains(ansi.Strip(rightM.View()), "●") {
		t.Fatalf("focused right pane should display active dot ●")
	}
	rightM.Update(tea.BlurMsg{})
	if rightM.paneFocused {
		t.Fatal("expected BlurMsg to clear paneFocused")
	}

	// 3. Bare ←/→ arrows strictly expand/collapse trees and NEVER jump focus into center native CLI.
	var focusedSlots []string
	recordFocus := func(_ string, slot string) error {
		focusedSlots = append(focusedSlots, slot)
		return nil
	}
	leftM.focusSlotFn = recordFocus
	centerM.focusSlotFn = recordFocus
	rightM.focusSlotFn = recordFocus

	// Left pane on collapsed project -> first → expands, second → stays in left pane!
	leftM.expandedProjects[normalizeProjectDir(repo)] = false
	leftM.treeIdx = 0
	_, cmd1 := leftM.Update(tea.KeyMsg{Type: tea.KeyRight})
	if cmd1 != nil {
		cmd1()
	}
	if !leftM.expandedProjects[normalizeProjectDir(repo)] || len(focusedSlots) != 0 {
		t.Fatalf("first → on collapsed project should expand without leaving left, expanded=%v focused=%v",
			leftM.expandedProjects[normalizeProjectDir(repo)], focusedSlots)
	}
	_, cmd2 := leftM.Update(tea.KeyMsg{Type: tea.KeyRight})
	if cmd2 != nil {
		cmd2()
	}
	// Member node -> bare → must NOT jump into center CLI.
	leftM.selectTreeNodeByKey("mem:hs_ux_1:coord")
	_, cmd3 := leftM.Update(tea.KeyMsg{Type: tea.KeyRight})
	if cmd3 != nil {
		cmd3()
	}

	// Center pane: bare ←/→ must NOT jump out (use Shift+←/→ or F1-F3 symmetrically).
	if _, cLeft := centerM.Update(tea.KeyMsg{Type: tea.KeyLeft}); cLeft != nil {
		cLeft()
	}
	if _, cRight := centerM.Update(tea.KeyMsg{Type: tea.KeyRight}); cRight != nil {
		cRight()
	}

	// Right pane: in [1]Live bare ← does not jump; in [4]Files ← collapses dir only!
	rightM.activeTab = tabLive
	if _, rLiveLeft := rightM.Update(tea.KeyMsg{Type: tea.KeyLeft}); rLiveLeft != nil {
		rLiveLeft()
	}

	rightM.activeTab = tabFiles
	rightM.fileTreeIdx = 0 // "src" directory
	_ = rightM.fileTree.Expand("src")
	if _, rDirCollapse := rightM.Update(tea.KeyMsg{Type: tea.KeyLeft}); rDirCollapse != nil {
		rDirCollapse()
	}
	if rightM.fileTree.VisibleRows()[0].Expanded {
		t.Fatal("first ← on expanded dir in [4]Files should collapse it")
	}
	if _, rDirLeft := rightM.Update(tea.KeyMsg{Type: tea.KeyLeft}); rDirLeft != nil {
		rDirLeft()
	}

	if len(focusedSlots) != 0 {
		t.Fatalf("bare ←/→ must never switch cockpit panes, got focused=%v", focusedSlots)
	}
}

func TestTerminalV2MinimalHeadersNoDoubleArrowsCLIDetectionAndHelpModal(t *testing.T) {
	t.Setenv("HIVE_HOME", t.TempDir())
	ApplyTheme("hive-dark")

	parent := t.TempDir()
	repo := filepath.Join(parent, "demo-app")
	subDir := filepath.Join(repo, "services")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "api.go"), []byte("package services\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()

	fc := &multiSessionFakeClient{
		sessions: []store.Session{
			{ID: "hs_v2_1", Name: "v2-demo", RepoRoot: repo, Status: "active", Phase: "CODING", MemberCount: 3, WorkingCount: 1, UpdatedAt: now},
		},
		statuses: map[string]store.SessionStatus{
			"hs_v2_1": {
				Session: store.Session{ID: "hs_v2_1", Name: "v2-demo", RepoRoot: repo, Status: "active", Phase: "CODING"},
				Lease:   store.WriteLease{SessionID: "hs_v2_1", OwnerMember: "claude-dev", Status: "active"},
				Members: []store.Member{
					{SessionID: "hs_v2_1", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"},
					{SessionID: "hs_v2_1", Name: "claude-dev", Role: "worker", Driver: "claude", Model: "sonnet", State: "working"},
					{SessionID: "hs_v2_1", Name: "err-bot", Role: "worker", Driver: "codex", State: "failed", StateReason: "exit_1"},
				},
			},
		},
		posts: map[string][]store.BoardPost{
			"hs_v2_1": {{SessionID: "hs_v2_1", Seq: 1, Author: "coord", Type: "BRIEF", Title: "V2 Upgrade", CreatedAt: now}},
		},
		events: map[string][]store.TurnEvent{},
	}

	mockCLIs := []driver.DetectedAgentCLI{
		{ID: "agy", Name: "Antigravity", Binary: "agy", Path: "/usr/local/bin/agy", Installed: true, Supported: true, Models: []string{"gemini-4-neon-high", "gemini-4-pro"}},
		{ID: "codex", Name: "OpenAI Codex", Binary: "codex", Path: "/opt/homebrew/bin/codex", Installed: true, Supported: true, DefaultModel: "gpt-5.4-custom", Models: []string{"gpt-5.4-custom", "gpt-5.4"}},
		{ID: "claude", Name: "Claude Code", Binary: "claude", Path: "/Users/me/.local/bin/claude", Installed: true, Supported: true, Models: []string{"sonnet", "opus", "haiku"}},
	}

	// 1. Left pane: minimal 1-line header + 0 permanent bottom shortcut rows + ZERO "▸ ▸" across EVERY tree node!
	leftM := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_v2_1",
		RepoRoot:         repo,
		CockpitRole:      "left",
		WorkspaceMode:    true,
	})
	defer leftM.Close()
	leftM.cliScannerFn = func() []driver.DetectedAgentCLI { return mockCLIs }
	leftM.Update(tea.WindowSizeMsg{Width: 42, Height: 28})
	leftM.Update(leftM.loadSessionsCmd(false)())
	leftM.Update(leftM.loadSnapshotCmd("hs_v2_1", false)())

	nodes := leftM.workspaceTreeNodes()
	if len(nodes) == 0 {
		t.Fatal("expected non-empty workspace tree nodes")
	}
	for i := range nodes {
		leftM.treeIdx = i
		frame := ansi.Strip(leftM.View())
		if strings.Contains(frame, "▸ ▸") || strings.Contains(frame, "▸ ▾") {
			t.Fatalf("node %d (%v) rendered duplicate arrow:\n%s", i, nodes[i].kind, frame)
		}
		if !strings.Contains(frame, "▎") {
			t.Fatalf("node %d (%v) selected row must use left accent bar '▎':\n%s", i, nodes[i].kind, frame)
		}
		lines := strings.Split(frame, "\n")
		// Row 0 = minimal header ("项目" + [+] [⚙] [?]), Row 1 = divider.
		if !strings.Contains(lines[0], "项目") || !strings.Contains(lines[0], "[+]") || !strings.Contains(lines[0], "[⚙]") || !strings.Contains(lines[0], "[?]") {
			t.Fatalf("row 0 must be minimal 1-line left header, got %q", lines[0])
		}
		// Bottom line must NOT contain permanent shortcut hint footer.
		lastLine := lines[len(lines)-1]
		if strings.Contains(lastLine, "[↑↓]") || strings.Contains(lastLine, "[^K]") || strings.Contains(lastLine, "[^,]") {
			t.Fatalf("left cockpit must have 0 permanent bottom shortcut rows, got %q", lastLine)
		}
	}

	// Clicking [?] / [⚙] / [+] in row 0 arms on MouseActionPress (must NOT open immediately so tmux
	// release events outside the centered popup never auto-dismiss it), then opens on MouseActionRelease!
	findHit := func(hits []hitRegion, id string) int {
		for _, h := range hits {
			if h.id == id {
				return h.start
			}
		}
		t.Fatalf("hit region %q not found in %+v", id, hits)
		return 0
	}
	clickLeftHeader := func(id string) {
		x := findHit(leftM.leftActionHits, id)
		leftM.Update(tea.MouseMsg{X: x, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
		if leftM.modal != modalNone {
			t.Fatalf("pressing %q must arm only and not open modal before release, got %v", id, leftM.modal)
		}
		_, relCmd := leftM.Update(tea.MouseMsg{X: x, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionRelease})
		if relCmd == nil {
			t.Fatalf("releasing %q must schedule delayedLeftActionMsg", id)
		}
		leftM.Update(relCmd())
	}

	clickLeftHeader("help")
	if leftM.modal != modalHelp {
		t.Fatalf("clicking [?] expected modalHelp, got %v", leftM.modal)
	}
	helpView := ansi.Strip(leftM.View())
	for _, want := range []string{"Hive 系统介绍与快捷键中心", "三层隔离模型", "Shift+← / Shift+→"} {
		if !strings.Contains(helpView, want) {
			t.Fatalf("expected %q in help modal:\n%s", want, helpView)
		}
	}
	// Scroll down inside help modal to verify detected CLI footer.
	leftM.Update(tea.KeyMsg{Type: tea.KeyPgDown})
	leftM.Update(tea.KeyMsg{Type: tea.KeyPgDown})
	helpScrolled := ansi.Strip(leftM.View())
	if !strings.Contains(helpScrolled, "✓ claude") {
		t.Fatalf("expected '✓ claude' after scrolling help modal:\n%s", helpScrolled)
	}
	leftM.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if leftM.modal != modalNone {
		t.Fatalf("Esc must close help modal, got %v", leftM.modal)
	}

	clickLeftHeader("settings")
	if leftM.modal != modalSettings {
		t.Fatalf("clicking [⚙] expected modalSettings, got %v", leftM.modal)
	}
	settingsView := ansi.Strip(leftM.View())
	for _, want := range []string{"本机已检出 Agent CLI", "✓ agy", "✓ codex", "gpt-5.4-custom", "✓ claude"} {
		if !strings.Contains(settingsView, want) {
			t.Fatalf("expected %q in settings modal:\n%s", want, settingsView)
		}
	}
	leftM.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// 2. Add project modal: live path auto-completion with Tab drill-down!
	clickLeftHeader("add")
	if leftM.modal != modalAddProject {
		t.Fatalf("clicking [+] expected modalAddProject, got %v", leftM.modal)
	}
	leftM.input.SetValue(parent + "/dem")
	leftM.refreshPathCompletion(leftM.input.Value())
	if len(leftM.pathCandidates) != 1 || leftM.pathCandidates[0] != repo {
		t.Fatalf("expected path completion hit %q, got %v", repo, leftM.pathCandidates)
	}
	leftM.Update(tea.KeyMsg{Type: tea.KeyTab})
	if leftM.input.Value() != repo+"/" {
		t.Fatalf("Tab must drill down with trailing slash, got %q", leftM.input.Value())
	}
	if len(leftM.pathCandidates) != 1 || leftM.pathCandidates[0] != subDir {
		t.Fatalf("after Tab drill-down expected child dir %q, got %v", subDir, leftM.pathCandidates)
	}
	leftM.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// 3. Dynamic CLI & model linkage in Launchpad (new session) + SwitchModel for claude member (wide popup dimensions)!
	leftM.Update(tea.WindowSizeMsg{Width: 96, Height: 30})
	leftM.openLaunchpadModalForRepo(repo)
	// Row 1 = driver: switch twice (agy -> codex -> claude)
	leftM.Update(tea.KeyMsg{Type: tea.KeyDown})
	leftM.Update(tea.KeyMsg{Type: tea.KeyRight}) // codex
	codexLaunchView := ansi.Strip(leftM.View())
	if !strings.Contains(codexLaunchView, "继承默认 (gpt-5.4-custom)") {
		t.Fatalf("expected codex default model from config in launchpad:\n%s", codexLaunchView)
	}
	leftM.Update(tea.KeyMsg{Type: tea.KeyRight}) // claude
	leftM.Update(tea.KeyMsg{Type: tea.KeyDown})  // model row
	leftM.Update(tea.KeyMsg{Type: tea.KeyRight}) // sonnet
	claudeLaunchView := ansi.Strip(leftM.View())
	if !strings.Contains(claudeLaunchView, "sonnet") || !strings.Contains(claudeLaunchView, "✓ claude") {
		t.Fatalf("expected claude driver + linked sonnet model in launchpad:\n%s", claudeLaunchView)
	}
	_, createCmd := leftM.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if createCmd == nil {
		t.Fatal("expected createSessionForRepoCmd")
	}
	createCmd()
	fc.mu.Lock()
	var sawClaudeCreate bool
	for _, c := range fc.calls {
		if c.method == "session.create" {
			if p, ok := c.params.(daemon.CreateSessionParams); ok && p.CoordDriver == "claude" && p.CoordModel == "sonnet" {
				sawClaudeCreate = true
			}
		}
	}
	fc.mu.Unlock()
	if !sawClaudeCreate {
		t.Fatal("expected session.create RPC with CoordDriver=claude and CoordModel=sonnet")
	}

	// SwitchModel for claude-dev shows claude presets (sonnet/opus/haiku).
	leftM.selectedMember = 1 // claude-dev
	leftM.openSwitchModelModal()
	swView := ansi.Strip(leftM.View())
	for _, want := range []string{"claude", "sonnet", "opus", "haiku", "自定义输入..."} {
		if !strings.Contains(swView, want) {
			t.Fatalf("expected %q in claude switch-model modal:\n%s", want, swView)
		}
	}
	leftM.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// 4. Right pane: minimal 1-line clickable tabs (文件 / Git / 看板(1)), NO redundant 动态 tab, 0 bottom footer, zero "▸ ▸" in file tree!
	rightM := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_v2_1",
		RepoRoot:         repo,
		CockpitRole:      "right",
		WorkspaceMode:    true,
	})
	defer rightM.Close()
	rightM.Update(tea.WindowSizeMsg{Width: 48, Height: 24})
	rightM.Update(rightM.loadSnapshotCmd("hs_v2_1", false)())
	rightM.Update(rightM.loadFileTreeForDirCmd(repo)())
	rightFrame := ansi.Strip(rightM.View())
	rightLines := strings.Split(rightFrame, "\n")
	if !strings.Contains(rightLines[0], "文件") || !strings.Contains(rightLines[0], "Git") || !strings.Contains(rightLines[0], "看板(1)") || strings.Contains(rightLines[0], "动态") {
		t.Fatalf("row 0 must be minimal 1-line right tab bar (文件/Git/看板 only), got %q", rightLines[0])
	}
	if strings.Contains(rightLines[len(rightLines)-1], "[1-4/Tab]") {
		t.Fatalf("right cockpit must have 0 permanent bottom shortcut rows, got %q", rightLines[len(rightLines)-1])
	}
	// Click "文件" tab in row 0 (full-width bar, no drag-handle column offset).
	rightM.Update(tea.MouseMsg{X: findHit(rightM.rightTabHits, "files"), Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if rightM.activeTab != tabFiles {
		t.Fatalf("clicking 文件 tab expected tabFiles, got %v", rightM.activeTab)
	}
	filesFrame := ansi.Strip(rightM.View())
	if strings.Contains(filesFrame, "▸ ▸") {
		t.Fatalf("file tree must not render duplicate arrows '▸ ▸':\n%s", filesFrame)
	}

	// 5. Global tmux display-popup hook dispatch + standalone PopupModalKind auto-close lifecycle.
	var launchedPopups []string
	leftM.popupLauncherFn = func(_ string, title string, wPct, hPct int, extraArgs ...string) error {
		launchedPopups = append(launchedPopups, strings.Join(extraArgs, " "))
		return nil
	}
	_, helpPopupCmd := leftM.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'?'}})
	if helpPopupCmd == nil {
		t.Fatal("expected popup launch cmd on '?'")
	}
	msg := helpPopupCmd()
	if _, ok := msg.(popupClosedRefreshMsg); !ok {
		t.Fatalf("expected popupClosedRefreshMsg after popup closes, got %T", msg)
	}
	if len(launchedPopups) != 1 || !strings.Contains(launchedPopups[0], "--kind help") {
		t.Fatalf("unexpected launched popup args: %v", launchedPopups)
	}

	// Standalone popup process (`hive _cockpit-modal --kind add-project`) quits cleanly upon adding project.
	popupM := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_v2_1",
		RepoRoot:         repo,
		WorkspaceMode:    true,
		PopupModalKind:   "add-project",
	})
	defer popupM.Close()
	if popupM.modal != modalAddProject {
		t.Fatalf("expected PopupModalKind=add-project to open modalAddProject, got %v", popupM.modal)
	}
	popupM.input.SetValue(repo)
	_, addCmd := popupM.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if addCmd == nil {
		t.Fatal("expected addProjectDirCmd in popup mode")
	}
	_, quitCmd := popupM.Update(addCmd())
	if quitCmd == nil {
		t.Fatal("expected tea.Quit cmd after popup modal succeeds")
	}
}

func TestWorkspaceTreeCursorNeverSnapsBackOnUpDownAndSync(t *testing.T) {
	t.Setenv("HIVE_HOME", t.TempDir())
	ApplyTheme("hive-dark")

	repo := t.TempDir()
	status := store.SessionStatus{
		Session: store.Session{ID: "hs_cur_1", Name: "cursor-stability", RepoRoot: repo, Status: "active", Phase: "DEV"},
		Members: []store.Member{
			{SessionID: "hs_cur_1", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"},
			{SessionID: "hs_cur_1", Name: "dev", Role: "worker", Driver: "codex", State: "waiting"},
			{SessionID: "hs_cur_1", Name: "err-bot", Role: "worker", Driver: "codex", State: "failed"},
			{SessionID: "hs_cur_1", Name: "old-bot", Role: "worker", Driver: "codex", State: "retired"},
		},
	}
	fc := &multiSessionFakeClient{
		sessions: []store.Session{status.Session},
		statuses: map[string]store.SessionStatus{"hs_cur_1": status},
		posts:    map[string][]store.BoardPost{"hs_cur_1": {}},
		events:   map[string][]store.TurnEvent{},
	}

	leftM := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_cur_1",
		RepoRoot:         repo,
		CockpitRole:      "left",
		WorkspaceMode:    true,
	})
	defer leftM.Close()
	leftM.Update(tea.WindowSizeMsg{Width: 40, Height: 28})
	leftM.Update(leftM.loadSessionsCmd(false)())
	leftM.Update(leftM.loadSnapshotCmd("hs_cur_1", false)())

	assertStableAcrossAllRefreshes := func(step string, wantKey string) {
		t.Helper()
		node := leftM.selectedTreeNode()
		if node == nil || node.stableKey() != wantKey {
			got := "<nil>"
			if node != nil {
				got = node.stableKey()
			}
			t.Fatalf("%s: before sync got %q, want %q", step, got, wantKey)
		}
		// Simulate writing workspace_focus.json + 140ms focus tick + sessionsLoaded + silentSync + snapshotLoaded.
		if pubCmd := leftM.publishCockpitFocusCmd(); pubCmd != nil {
			leftM.Update(pubCmd())
		}
		// Even if mtime check were reset, SourceRole=="left" must NEVER self-reload/snap cursor back!
		leftM.cockpitFocusMod = time.Time{}
		leftM.Update(cockpitFocusTickMsg{})
		leftM.Update(leftM.loadSessionsCmd(false)())
		leftM.Update(silentSyncLoadedMsg{
			sessionID:   "hs_cur_1",
			status:      status,
			sessions:    fc.sessions,
			hasSessions: true,
		})
		leftM.Update(leftM.loadSnapshotCmd("hs_cur_1", false)())

		after := leftM.selectedTreeNode()
		if after == nil || after.stableKey() != wantKey {
			got := "<nil>"
			if after != nil {
				got = after.stableKey()
			}
			t.Fatalf("%s: cursor snapped back after async refreshes! got %q, want %q", step, got, wantKey)
		}
	}

	// Start on @coord -> press ↑ to Session -> press ↑ to Project!
	if !leftM.selectTreeNodeByKey("mem:hs_cur_1:coord") {
		t.Fatal("failed to locate @coord node")
	}
	leftM.Update(tea.KeyMsg{Type: tea.KeyUp})
	assertStableAcrossAllRefreshes("up from @coord -> Session", "sess:hs_cur_1")

	leftM.Update(tea.KeyMsg{Type: tea.KeyUp})
	assertStableAcrossAllRefreshes("up from Session -> Project", "proj:"+normalizeProjectDir(repo))

	// Move to last active member (@dev) -> press ↓ all the way through abnormal, retired, +AddMember, PLAN, +NewSession!
	if !leftM.selectTreeNodeByKey("mem:hs_cur_1:dev") {
		t.Fatal("failed to locate @dev node")
	}
	// Walk downward step by step and verify we reach retired group, +addmem, plan, and +newsession without snapping back.
	seenKeys := map[string]bool{}
	for step := 0; step < 12; step++ {
		leftM.Update(tea.KeyMsg{Type: tea.KeyDown})
		cur := leftM.selectedTreeNode()
		if cur == nil {
			t.Fatalf("step %d: nil node", step)
		}
		k := cur.stableKey()
		assertStableAcrossAllRefreshes(fmt.Sprintf("down step %d (%s)", step, k), k)
		seenKeys[k] = true
		if k == "mgrp:hs_cur_1:retired" {
			// Expand retired group via Enter and confirm cursor stays on retired group, then moves to @old-bot!
			leftM.Update(tea.KeyMsg{Type: tea.KeyEnter})
			assertStableAcrossAllRefreshes("expand retired group", "mgrp:hs_cur_1:retired")
		}
	}
	for _, mustReach := range []string{
		"mgrp:hs_cur_1:retired",
		"mem:hs_cur_1:old-bot",
		"addmem:hs_cur_1",
		"plan:hs_cur_1",
		"newsess:" + normalizeProjectDir(repo),
	} {
		if !seenKeys[mustReach] {
			t.Fatalf("down arrow traversal never reached %q; visited=%v", mustReach, seenKeys)
		}
	}
}

func TestAllModalsWideViewportNeverPanicOnCJKPlaceholders(t *testing.T) {
	t.Setenv("HIVE_HOME", t.TempDir())
	ApplyTheme("hive-dark")

	repo := t.TempDir()
	status := store.SessionStatus{
		Session: store.Session{ID: "hs_cjk_1", Name: "cjk-modal", RepoRoot: repo, Status: "active", Phase: "DEV"},
		Members: []store.Member{
			{SessionID: "hs_cjk_1", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"},
			{SessionID: "hs_cjk_1", Name: "dev", Role: "worker", Driver: "codex", State: "waiting"},
		},
	}
	fc := &multiSessionFakeClient{
		sessions: []store.Session{status.Session},
		statuses: map[string]store.SessionStatus{"hs_cjk_1": status},
		posts:    map[string][]store.BoardPost{"hs_cjk_1": {}},
		events:   map[string][]store.TurnEvent{},
	}

	m := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_cjk_1",
		RepoRoot:         repo,
		WorkspaceMode:    true,
		PopupModalKind:   "add-project",
	})
	defer m.Close()
	m.Update(m.loadSessionsCmd(false)())
	m.Update(m.loadSnapshotCmd("hs_cjk_1", false)())
	m.selectedMember = 1

	for _, w := range []int{38, 96, 160} {
		m.Update(tea.WindowSizeMsg{Width: w, Height: 30})

		m.openAddProjectModal()
		_ = m.View()

		m.openLaunchpadModalForRepo(repo)
		m.launchNameInput.SetValue("")
		_ = m.View()

		m.openAddWorkerModal()
		m.addNameInput.SetValue("")
		m.addWorkspaceIdx = 2 // external -> shows addPathInput with CJK placeholder
		_ = m.View()

		m.openSwitchModelModal()
		m.switchModelCustom = true
		m.input.SetValue("")
		_ = m.View()

		m.openQuickSteerModal()
		_ = m.View()

		m.openRenameMemberModal()
		m.input.SetValue("")
		_ = m.View()

		m.openEditPlanModal()
		m.planGoalInput.SetValue("")
		m.planLineInput.SetValue("")
		_ = m.View()

		m.openQuickPaletteModal()
		_ = m.View()

		m.openSettingsModal()
		m.settingsInputs[0].SetValue("")
		_ = m.View()

		m.modal = modalNone
		m.openCommandBar("")
		_ = m.View()
		m.cmdBarActive = false
	}

	// Verify standard theme aliases resolve cleanly.
	if got := ThemeByID("dark"); got.ID != "hive-dark" {
		t.Fatalf("expected hive-dark for dark alias, got %+v", got)
	}
	if got := ThemeByID("light"); got.ID != "hive-light" {
		t.Fatalf("expected hive-light for light alias, got %+v", got)
	}
}

func TestCockpitSidebarCollapseAndRestoreButtonsAndKeys(t *testing.T) {
	t.Setenv("HIVE_HOME", t.TempDir())
	ApplyTheme("hive-dark")

	repo := t.TempDir()
	status := store.SessionStatus{
		Session: store.Session{ID: "hs_col_1", Name: "collapse-demo", RepoRoot: repo, Status: "active", Phase: "DEV"},
		Members: []store.Member{
			{SessionID: "hs_col_1", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"},
		},
	}
	fc := &multiSessionFakeClient{
		sessions: []store.Session{status.Session},
		statuses: map[string]store.SessionStatus{"hs_col_1": status},
		posts:    map[string][]store.BoardPost{"hs_col_1": {}},
		events:   map[string][]store.TurnEvent{},
	}

	leftToggles := 0
	rightToggles := 0

	leftM := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_col_1",
		RepoRoot:         repo,
		CockpitRole:      "left",
		WorkspaceMode:    true,
	})
	defer leftM.Close()
	leftM.toggleLeftFn = func(_ string) (string, error) {
		leftToggles++
		return "hidden", nil
	}
	leftM.toggleRightFn = func(_ string) (string, error) {
		rightToggles++
		if leftM.rightSidebarCollapsed {
			return "shown", nil
		}
		return "hidden", nil
	}
	leftM.Update(tea.WindowSizeMsg{Width: 42, Height: 24})
	leftM.Update(leftM.loadSessionsCmd(false)())
	leftM.Update(leftM.loadSnapshotCmd("hs_col_1", false)())

	leftHeader := strings.Split(ansi.Strip(leftM.View()), "\n")[0]
	if !strings.Contains(leftHeader, "[◧]") {
		t.Fatalf("left header must display collapse button [◧], got %q", leftHeader)
	}
	if strings.Contains(leftHeader, "[◨]") {
		t.Fatalf("left header should hide [◨] restore button while right sidebar is visible, got %q", leftHeader)
	}

	// Pressing ']' in cockpit toggles right sidebar; once hidden, left header reveals [◨] restore button!
	_, cmd := leftM.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}})
	if cmd == nil {
		t.Fatal("expected toggleRight cmd on ']'")
	}
	leftM.Update(cmd())
	if rightToggles != 1 || !leftM.rightSidebarCollapsed {
		t.Fatalf("expected rightSidebarCollapsed=true after ']', toggles=%d", rightToggles)
	}
	leftHeaderCollapsedRight := strings.Split(ansi.Strip(leftM.View()), "\n")[0]
	if !strings.Contains(leftHeaderCollapsedRight, "[◨]") {
		t.Fatalf("left header must reveal [◨] when right sidebar is collapsed, got %q", leftHeaderCollapsedRight)
	}

	// Clicking [◧] in left header triggers left collapse.
	var collapseHit hitRegion
	for _, h := range leftM.leftActionHits {
		if h.id == "collapse_left" {
			collapseHit = h
		}
	}
	if collapseHit.end <= collapseHit.start {
		t.Fatalf("missing collapse_left hit region: %+v", leftM.leftActionHits)
	}
	leftM.Update(tea.MouseMsg{X: collapseHit.start, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	_, leftBtnCmd := leftM.Update(tea.MouseMsg{X: collapseHit.start, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionRelease})
	if leftBtnCmd == nil {
		t.Fatal("expected left collapse cmd on clicking [◧]")
	}
	leftM.Update(leftBtnCmd())
	if leftToggles != 1 || !leftM.leftSidebarCollapsed {
		t.Fatalf("expected leftToggles=1 and leftSidebarCollapsed=true, got %d %v", leftToggles, leftM.leftSidebarCollapsed)
	}

	// Right pane header shows [◨] collapse button and reveals [◧] when left sidebar is collapsed.
	rightM := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_col_1",
		RepoRoot:         repo,
		CockpitRole:      "right",
		WorkspaceMode:    true,
	})
	defer rightM.Close()
	rightM.leftSidebarCollapsed = true
	rightM.toggleLeftFn = func(_ string) (string, error) {
		leftToggles++
		return "shown", nil
	}
	rightM.Update(tea.WindowSizeMsg{Width: 48, Height: 24})
	rightHeader := strings.Split(ansi.Strip(rightM.View()), "\n")[0]
	if !strings.Contains(rightHeader, "[◧]") || !strings.Contains(rightHeader, "[◨]") {
		t.Fatalf("right header must show both [◧] (restore left) and [◨] (collapse right), got %q", rightHeader)
	}
	var restoreLeftHit hitRegion
	for _, h := range rightM.rightTabHits {
		if h.id == "restore_left" {
			restoreLeftHit = h
		}
	}
	_, restoreCmd := rightM.Update(tea.MouseMsg{X: restoreLeftHit.start, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if restoreCmd == nil {
		t.Fatal("expected restore_left cmd on clicking [◧] in right header")
	}
	rightM.Update(restoreCmd())
	if leftToggles != 2 || rightM.leftSidebarCollapsed {
		t.Fatalf("expected left sidebar restored from right header button, toggles=%d collapsed=%v", leftToggles, rightM.leftSidebarCollapsed)
	}
}

func TestPressingEnterOnCoordPreservesCollapsedProjects(t *testing.T) {
	t.Setenv("HIVE_HOME", t.TempDir())
	ApplyTheme("hive-dark")

	repoA := t.TempDir()
	repoB := t.TempDir()
	repoC := t.TempDir()
	normA := normalizeProjectDir(repoA)
	normB := normalizeProjectDir(repoB)
	normC := normalizeProjectDir(repoC)

	sessions := []store.Session{
		{ID: "hs_a", Name: "sess-a", RepoRoot: repoA, Status: "active", Phase: "DEV"},
		{ID: "hs_b", Name: "sess-b", RepoRoot: repoB, Status: "active", Phase: "DEV"},
		{ID: "hs_c", Name: "sess-c", RepoRoot: repoC, Status: "active", Phase: "DEV"},
	}
	statusA := store.SessionStatus{
		Session: sessions[0],
		Members: []store.Member{
			{SessionID: "hs_a", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"},
		},
	}
	fc := &fakeBoardClient{sessions: sessions, status: statusA}

	m := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_a",
		RepoRoot:         repoA,
		CockpitRole:      "left",
		WorkspaceMode:    true,
	})
	defer m.Close()
	m.Update(tea.WindowSizeMsg{Width: 42, Height: 30})
	m.Update(m.loadSnapshotCmd("hs_a", false)())
	m.Update(m.loadSessionsCmd(false)())

	// Ensure user explicitly has repoA expanded and repoB/repoC collapsed.
	m.expandedProjects[normA] = true
	m.expandedProjects[normB] = false
	m.expandedProjects[normC] = false

	// Simulate selecting @coord and pressing Enter -> reload triggers snapshotLoadedMsg + sessionsLoadedMsg.
	if !m.selectTreeNodeByKey("mem:hs_a:coord") {
		t.Fatal("expected @coord node in tree")
	}
	m.Update(actionResultMsg{notice: "activated", reload: true})
	m.Update(m.loadSnapshotCmd("hs_a", false)())
	m.Update(m.loadSessionsCmd(false)())

	if !m.expandedProjects[normA] {
		t.Fatalf("expected active project A to stay expanded")
	}
	if m.expandedProjects[normB] || m.expandedProjects[normC] {
		t.Fatalf("pressing Enter on @coord must NOT auto-expand collapsed projects B/C: B=%v C=%v",
			m.expandedProjects[normB], m.expandedProjects[normC])
	}
}

func TestConfirmQuitAllModalCancelAndConfirm(t *testing.T) {
	t.Setenv("HIVE_HOME", t.TempDir())
	ApplyTheme("hive-dark")

	repo := t.TempDir()
	fc := &fakeBoardClient{
		sessions: []store.Session{{ID: "hs_q1", Name: "demo", RepoRoot: repo, Status: "active"}},
		status: store.SessionStatus{
			Session: store.Session{ID: "hs_q1", Name: "demo", RepoRoot: repo, Status: "active"},
			Members: []store.Member{{SessionID: "hs_q1", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"}},
		},
	}
	m := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_q1",
		RepoRoot:         repo,
		WorkspaceMode:    true,
	})
	defer m.Close()
	m.Update(tea.WindowSizeMsg{Width: 96, Height: 28})
	m.Update(m.loadSnapshotCmd("hs_q1", false)())

	// Pressing Shift+Q opens confirmation modal focused on Cancel (0).
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'Q'}})
	if m.modal != modalConfirmQuitAll || m.quitConfirmFocus != 0 {
		t.Fatalf("expected modalConfirmQuitAll focused on cancel (0), got modal=%v focus=%d", m.modal, m.quitConfirmFocus)
	}
	view := ansi.Strip(m.View())
	if !strings.Contains(view, "停止所有终端会话并退出 Hive?") || !strings.Contains(view, "停止并退出") {
		t.Fatalf("expected confirmation prompt in modal view, got:\n%s", view)
	}
	// Pressing Enter while focused on Cancel safely closes modal without quitting.
	_, cancelCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != modalNone || cancelCmd != nil {
		t.Fatalf("expected Enter on Cancel to dismiss modal without quitting")
	}
	// Reopen, toggle to Confirm button with Right arrow, press Enter -> returns quit cmd.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'Q'}})
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	if m.quitConfirmFocus != 1 {
		t.Fatalf("expected quitConfirmFocus=1 after Right arrow, got %d", m.quitConfirmFocus)
	}
	_, quitCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if quitCmd == nil {
		t.Fatal("expected non-nil quit command upon confirming Stop & Quit")
	}
}

func TestMemberRowMatchesDesktopLayoutWithoutTTYOrRedundantDriverLine(t *testing.T) {
	t.Setenv("HIVE_HOME", t.TempDir())
	ApplyTheme("hive-dark")

	repo := t.TempDir()
	now := time.Now().Unix()
	fc := &fakeBoardClient{
		sessions: []store.Session{{ID: "hs_align", Name: "align-demo", RepoRoot: repo, Status: "active", UpdatedAt: now}},
		status: store.SessionStatus{
			Session: store.Session{ID: "hs_align", Name: "align-demo", RepoRoot: repo, Status: "active"},
			Members: []store.Member{
				{SessionID: "hs_align", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting", LiveTerminals: 1, LastHeartbeatAt: now - 120},
				{SessionID: "hs_align", Name: "gpt", Role: "worker", Driver: "codex", State: "waiting", LastHeartbeatAt: now - 3600},
				{SessionID: "hs_align", Name: "claude", Role: "worker", Driver: "claude", State: "working", BranchName: "feat/align", LastHeartbeatAt: now - 30},
			},
		},
	}
	m := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_align",
		RepoRoot:         repo,
		CockpitRole:      "left",
		WorkspaceMode:    true,
	})
	defer m.Close()

	m.Update(tea.WindowSizeMsg{Width: 42, Height: 30})
	m.Update(m.loadSessionsCmd(false)())
	m.Update(m.loadSnapshotCmd("hs_align", false)())

	view := ansi.Strip(m.View())
	for _, want := range []string{"● ▲ @coord", "○ ◈ @gpt", "◑ ✻ @claude", "⎇ feat/align"} {
		if !strings.Contains(view, want) {
			t.Fatalf("expected desktop-aligned member row %q in TUI left tree, got:\n%s", want, view)
		}
	}
	for _, forbid := range []string{"[TTY]", "·协调", "\n       codex", "\n       agy"} {
		if strings.Contains(view, forbid) {
			t.Fatalf("forbidden legacy marker %q still present in TUI left tree:\n%s", forbid, view)
		}
	}
}

func TestMultiRepoGitTabAndInstantDeleteProjectModal(t *testing.T) {
	t.Setenv("HIVE_HOME", t.TempDir())
	ApplyTheme("hive-dark")

	tmp := t.TempDir()
	outer := filepath.Join(tmp, "multi-ws")
	repoA := filepath.Join(outer, "svc-a")
	repoB := filepath.Join(outer, "svc-b")
	if err := os.MkdirAll(repoA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(repoB, 0o755); err != nil {
		t.Fatal(err)
	}

	fc := &multiSessionFakeClient{
		statuses: map[string]store.SessionStatus{
			"hs_multi_1": {
				Session: store.Session{ID: "hs_multi_1", Name: "multi-sess", RepoRoot: outer, Status: "active"},
				Members: []store.Member{{SessionID: "hs_multi_1", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"}},
			},
		},
		posts: map[string][]store.BoardPost{},
		gitCtxs: map[string]worktree.GitContext{
			outer: {
				WorkDir:       outer,
				FolderName:    "multi-ws",
				IsGit:         false,
				ModifiedCount: 1,
				SubRepos: []worktree.GitContext{
					{
						WorkDir:          repoA,
						FolderName:       "svc-a",
						IsGit:            true,
						IsLinkedWorktree: true,
						Branch:           "feat/multi",
						HeadSHA:          "abc1234",
						ModifiedCount:    1,
						ChangedFiles:     []worktree.GitFileStatus{{Code: " M", Path: "main.go"}},
					},
					{
						WorkDir:          repoB,
						FolderName:       "svc-b",
						IsGit:            true,
						IsLinkedWorktree: true,
						Branch:           "feat/multi",
						HeadSHA:          "def5678",
					},
				},
			},
		},
	}

	rightM := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_multi_1",
		RepoRoot:         outer,
		CockpitRole:      "right",
		WorkspaceMode:    true,
	})
	defer rightM.Close()
	rightM.Update(tea.WindowSizeMsg{Width: 68, Height: 30})
	rightM.Update(rightM.loadSnapshotCmd("hs_multi_1", false)())
	rightM.Update(rightM.loadGitContextForDirCmd("coord", outer, false)())
	rightM.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})

	view := ansi.Strip(rightM.View())
	if strings.Contains(view, "不是 Git 仓库") {
		t.Fatalf("multi-repo outer workspace must render per-repo git list, not non-git notice:\n%s", view)
	}
	for _, want := range []string{"Git(1)", "共 2 个 Git 仓库", "svc-a", "svc-b", "main.go", "✓洁净"} {
		if !strings.Contains(view, want) {
			t.Fatalf("expected %q in multi-repo Git tab, got:\n%s", want, view)
		}
	}
	flat := flattenGitChangedFiles(rightM.gitCtx)
	if len(flat) != 1 || flat[0].WorkDir != repoA || flat[0].Path != "main.go" {
		t.Fatalf("unexpected flattened multi-repo files: %+v", flat)
	}

	// Verify openConfirmDeleteProjectModal opens immediately without blocking.
	leftM := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_multi_1",
		RepoRoot:         outer,
		WorkspaceMode:    true,
	})
	defer leftM.Close()
	leftM.Update(tea.WindowSizeMsg{Width: 80, Height: 28})
	_ = leftM.openConfirmDeleteProjectModal(outer)
	if leftM.modal != modalConfirmDeleteProject {
		t.Fatalf("expected modalConfirmDeleteProject, got %v", leftM.modal)
	}
	modalView := ansi.Strip(leftM.View())
	if !strings.Contains(modalView, "删除项目") || !strings.Contains(modalView, "multi-ws") {
		t.Fatalf("expected delete project confirmation modal content, got:\n%s", modalView)
	}
}
