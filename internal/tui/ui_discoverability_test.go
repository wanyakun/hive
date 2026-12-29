package tui

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/wanyakun/hive/internal/daemon"
	"github.com/wanyakun/hive/internal/driver"
	"github.com/wanyakun/hive/internal/memory"
	"github.com/wanyakun/hive/internal/remote"
	"github.com/wanyakun/hive/internal/store"
)

type discoverabilityFakeClient struct {
	mu          sync.Mutex
	calls       []fakeCall
	status      store.SessionStatus
	sessions    []store.Session
	peers       []remote.PeerConfig
	memoryDoc   memory.MemoryDoc
	triggers    []store.Trigger
	archiveRaw  []string
	createCalls []daemon.CreateSessionParams
	addCalls    []daemon.AddWorkerParams
}

func (f *discoverabilityFakeClient) Call(_ context.Context, method string, params any, out any) error {
	f.mu.Lock()
	f.calls = append(f.calls, fakeCall{method: method, params: params})
	var src any
	switch method {
	case "session.status":
		src = f.status
	case "session.list":
		src = f.sessions
	case "board.read":
		src = []store.BoardPost{}
	case "turn.events":
		src = []store.TurnEvent{}
	case "peer.list":
		cp := append([]remote.PeerConfig(nil), f.peers...)
		src = cp
	case "memory.read":
		src = f.memoryDoc
	case "trigger.list":
		cp := append([]store.Trigger(nil), f.triggers...)
		src = cp
	case "session.create":
		if p, ok := params.(daemon.CreateSessionParams); ok {
			f.createCalls = append(f.createCalls, p)
			src = store.CreateSessionResult{
				Session: store.Session{
					ID:       "hs_created_1",
					Name:     p.Name,
					RepoRoot: p.RepoRoot,
					Mode:     p.Mode,
					Phase:    "PLANNING",
					Status:   "active",
				},
				Lease: store.WriteLease{SessionID: "hs_created_1", Status: "active"},
				Members: []store.Member{
					{SessionID: "hs_created_1", Name: "coord", Role: "coordinator", Driver: p.CoordDriver, State: "waiting"},
				},
			}
		}
	case "worker.add":
		if p, ok := params.(daemon.AddWorkerParams); ok {
			f.addCalls = append(f.addCalls, p)
			src = store.Member{
				SessionID:     p.SessionID,
				Name:          p.Name,
				Role:          p.Role,
				Driver:        p.Driver,
				Model:         p.Model,
				WorkspaceMode: p.WorkspaceMode,
				PrimaryRepo:   p.PrimaryRepo,
				RemotePeer:    p.RemotePeer,
				State:         "waiting",
			}
		}
	case "session.archive":
		b, _ := json.Marshal(params)
		f.archiveRaw = append(f.archiveRaw, string(b))
		src = map[string]any{
			"archived":       f.status.Session.ID,
			"memory_version": 3,
			"memory_path":    f.memoryDoc.Path,
		}
	}
	f.mu.Unlock()

	if out == nil || src == nil {
		return nil
	}
	b, _ := json.Marshal(src)
	return json.Unmarshal(b, out)
}

func (f *discoverabilityFakeClient) Subscribe(ctx context.Context, _ string, _ func(daemon.StreamEvent)) error {
	<-ctx.Done()
	return nil
}

func sixFirstClassDetectedCLIs() []driver.DetectedAgentCLI {
	return []driver.DetectedAgentCLI{
		{ID: "agy", Name: "Antigravity", Binary: "agy", Installed: true, Supported: true, Models: []string{"gemini-4-neon-high"}},
		{ID: "codex", Name: "OpenAI Codex", Binary: "codex", Installed: true, Supported: true, Models: []string{"gpt-5.4"}},
		{ID: "claude", Name: "Claude Code", Binary: "claude", Installed: true, Supported: true, Models: []string{"sonnet", "opus"}},
		{ID: "gemini", Name: "Gemini CLI", Binary: "gemini", Installed: true, Supported: true, Models: []string{"gemini-2.5-pro", "gemini-2.5-flash"}},
		{ID: "opencode", Name: "OpenCode", Binary: "opencode", Installed: true, Supported: true, Models: []string{"anthropic/claude-sonnet-4-5"}},
		{ID: "acp", Name: "ACP Agent", Binary: "acp-agent", Installed: false, Supported: true, Models: []string{"default"}},
	}
}

func TestLaunchpadSixDriversAndTemplateModeSubmit(t *testing.T) {
	repo := t.TempDir()
	fc := &discoverabilityFakeClient{}
	m := NewBoardModelWithOptions(fc, BoardOptions{
		RepoRoot:      repo,
		DefaultName:   "discover-demo",
		DefaultDriver: "agy",
		StartMode:     "home",
	})
	defer m.Close()
	m.cliScannerFn = sixFirstClassDetectedCLIs
	m.detectedCLIs = nil

	m.openLaunchpadModalForRepo(repo)

	// 1. Verify all 6 first-class drivers and default preset render cleanly with strict geometry.
	for _, vp := range [][2]int{{60, 28}, {84, 30}, {120, 34}} {
		m.Update(tea.WindowSizeMsg{Width: vp[0], Height: vp[1]})
		frame := m.View()
		assertStrictFrameGeometry(t, "launchpad", vp[0], vp[1], frame)
		if vp[0] >= 84 {
			plain := ansi.Strip(frame)
			for _, want := range []string{"agy", "codex", "claude", "gemini", "opencode", "acp", "协同分治团队 (team · cooperative)"} {
				if !strings.Contains(plain, want) {
					t.Fatalf("expected %q in launchpad view (%dx%d):\n%s", want, vp[0], vp[1], plain)
				}
			}
		}
	}

	// 2. Navigate to driver row (focus=1), move 3x right (agy -> codex -> claude -> gemini).
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	for i := 0; i < 3; i++ {
		m.Update(tea.KeyMsg{Type: tea.KeyRight})
	}
	if got := m.supportedCLIChoices()[m.launchDriverIdx].ID; got != "gemini" {
		t.Fatalf("expected driver gemini, got %q", got)
	}

	// 3. Navigate past model row (focus=2) to preset/template row (focus=3) and cycle all 6 presets.
	m.Update(tea.KeyMsg{Type: tea.KeyDown}) // focus=2 (model)
	m.Update(tea.KeyMsg{Type: tea.KeyDown}) // focus=3 (preset)
	wantPresets := []struct {
		label      string
		mode       string
		governance string
		template   string
	}{
		{"协同分治团队 (team · cooperative)", "team", "cooperative", ""},
		{"多模块协同预设 (multirepo-cooperative)", "team", "cooperative", "multirepo-cooperative"},
		{"红蓝对抗团队 (fullstack-redblue · adversarial)", "team", "adversarial", "fullstack-redblue"},
		{"写作编审组 (writing-editorial)", "writing", "cooperative", "writing-editorial"},
		{"调研综合组 (research-synthesis)", "research", "cooperative", "research-synthesis"},
		{"弹性单主控 (solo)", "solo", "autonomous", ""},
	}
	for i, wp := range wantPresets {
		got := launchPresetChoices[m.launchPresetIdx]
		if got.label != wp.label || got.mode != wp.mode || got.governance != wp.governance || got.template != wp.template {
			t.Fatalf("preset[%d] = %+v, want %+v", i, got, wp)
		}
		if !strings.Contains(ansi.Strip(m.View()), wp.label) {
			t.Fatalf("expected rendered launchpad to contain preset %q", wp.label)
		}
		m.Update(tea.KeyMsg{Type: tea.KeyRight})
	}
	// Now wrapped back to 0; press right 3x -> writing-editorial.
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	m.Update(tea.KeyMsg{Type: tea.KeyRight})

	_, createCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if createCmd == nil {
		t.Fatal("expected createSessionWithOptionsCmd on Enter")
	}
	createCmd()

	fc.mu.Lock()
	defer fc.mu.Unlock()
	if len(fc.createCalls) != 1 {
		t.Fatalf("expected 1 session.create call, got %d", len(fc.createCalls))
	}
	got := fc.createCalls[0]
	if got.CoordDriver != "gemini" || got.Mode != "writing" || got.Governance != "cooperative" || got.Template != "writing-editorial" {
		t.Fatalf("unexpected session.create params: %+v", got)
	}
}

func TestAddWorkerSixDriversPrimaryRepoAndRemotePeerSubmit(t *testing.T) {
	now := time.Now().Unix()
	repo := t.TempDir()
	fc := &discoverabilityFakeClient{
		status: store.SessionStatus{
			Session: store.Session{
				ID:       "hs_add_1",
				Name:     "multi-repo-remote",
				RepoRoot: repo,
				Phase:    "DEV",
				Status:   "active",
				SubRepos: []store.SubRepoSpec{
					{Name: "api-py", Path: filepath.Join(repo, "api-py"), IsGit: true},
					{Name: "web-ts", Path: filepath.Join(repo, "web-ts"), IsGit: true},
				},
			},
			Lease: store.WriteLease{SessionID: "hs_add_1", OwnerMember: "coord", Status: "active"},
			Members: []store.Member{
				{SessionID: "hs_add_1", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"},
			},
		},
		peers: []remote.PeerConfig{
			{Name: "linux-gpu", URL: "http://192.168.1.20:9477", DefaultWorkDir: "/srv/hive", AddedAt: now},
			{Name: "mac-studio", URL: "http://192.168.1.30:9477", AddedAt: now},
		},
	}

	m := NewBoardModel(fc, "hs_add_1", false)
	defer m.Close()
	m.cliScannerFn = sixFirstClassDetectedCLIs
	m.detectedCLIs = nil
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 32})
	m.Update(m.loadSnapshotCmd("hs_add_1", false)())

	// Open modalAddWorker -> async peer.list cmd is returned and populates addPeerList.
	loadPeersCmd := m.openAddWorkerModal()
	if loadPeersCmd == nil {
		t.Fatal("expected openAddWorkerModal to return async peer.list cmd")
	}
	m.Update(loadPeersCmd())

	if len(m.addPeerList) != 2 || m.addPeerList[0].Name != "linux-gpu" {
		t.Fatalf("expected 2 loaded peers, got %+v", m.addPeerList)
	}

	// Render check across multiple viewports.
	for _, vp := range [][2]int{{60, 28}, {84, 30}, {120, 34}} {
		m.Update(tea.WindowSizeMsg{Width: vp[0], Height: vp[1]})
		frame := m.View()
		assertStrictFrameGeometry(t, "add-worker", vp[0], vp[1], frame)
		if vp[0] >= 84 {
			plain := ansi.Strip(frame)
			for _, want := range []string{"agy", "codex", "claude", "gemini", "opencode", "acp", "主责子仓", "默认主仓", "执行节点", "本机 (Local)"} {
				if !strings.Contains(plain, want) {
					t.Fatalf("expected %q in add-worker view (%dx%d):\n%s", want, vp[0], vp[1], plain)
				}
			}
		}
	}

	// Navigate: role(0) -> driver(1): default is codex(idx 1), move 3x right -> opencode(idx 4).
	m.Update(tea.KeyMsg{Type: tea.KeyDown}) // driver
	for i := 0; i < 3; i++ {
		m.Update(tea.KeyMsg{Type: tea.KeyRight})
	}
	if got := m.supportedCLIChoices()[m.addDriverIdx].ID; got != "opencode" {
		t.Fatalf("expected driver opencode, got %q", got)
	}

	// Move down to primary repo row: workspace(2) -> name(3) -> model(4) -> primaryRepo(5).
	for i := 0; i < 4; i++ {
		m.Update(tea.KeyMsg{Type: tea.KeyDown})
	}
	if m.currentAddWorkerField() != addFieldPrimaryRepo {
		t.Fatalf("expected focus on addFieldPrimaryRepo, got %v", m.currentAddWorkerField())
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRight}) // 默认主仓 -> api-py
	if !strings.Contains(ansi.Strip(m.View()), "api-py") {
		t.Fatalf("expected selected primary repo api-py visible in modal")
	}

	// Move down to remote peer row (6) and select linux-gpu.
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if m.currentAddWorkerField() != addFieldRemotePeer {
		t.Fatalf("expected focus on addFieldRemotePeer, got %v", m.currentAddWorkerField())
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRight}) // 本机 (Local) -> linux-gpu
	if !strings.Contains(ansi.Strip(m.View()), "linux-gpu") {
		t.Fatalf("expected selected remote peer linux-gpu visible in modal")
	}

	// Submit via Enter -> worker.add receives Driver=opencode, PrimaryRepo=api-py, RemotePeer=linux-gpu.
	_, addCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if addCmd == nil {
		t.Fatal("expected addWorkerWithOptionsCmd on Enter")
	}
	addCmd()

	fc.mu.Lock()
	if len(fc.addCalls) != 1 {
		fc.mu.Unlock()
		t.Fatalf("expected 1 worker.add call, got %d", len(fc.addCalls))
	}
	gotAdd := fc.addCalls[0]
	fc.mu.Unlock()
	if gotAdd.Driver != "opencode" || gotAdd.PrimaryRepo != "api-py" || gotAdd.RemotePeer != "linux-gpu" {
		t.Fatalf("unexpected worker.add params: %+v", gotAdd)
	}

	// When session has no SubRepos, PrimaryRepo row is omitted while RemotePeer still works.
	m.status.Session.SubRepos = nil
	if cmd := m.openAddWorkerModal(); cmd != nil {
		m.Update(cmd())
	}
	noSubView := ansi.Strip(m.View())
	if strings.Contains(noSubView, "主责子仓") {
		t.Fatalf("did not expect primary repo row when session has no SubRepos:\n%s", noSubView)
	}
	if !strings.Contains(noSubView, "执行节点") {
		t.Fatalf("expected remote peer row even without SubRepos:\n%s", noSubView)
	}
}

func TestQuickPaletteAndSlashDiscoverabilityActions(t *testing.T) {
	now := time.Now().Unix()
	repo := t.TempDir()
	memDir := filepath.Join(repo, ".hive")
	if err := os.MkdirAll(memDir, 0o755); err != nil {
		t.Fatal(err)
	}
	memPath := filepath.Join(memDir, "MEMORY.md")
	memContent := "# 项目长期记忆\n\n## [2026-12-29] 架构规范\n\n- 所有并发写盘必须原子 Rename。\n"
	if err := os.WriteFile(memPath, []byte(memContent), 0o644); err != nil {
		t.Fatal(err)
	}

	fc := &discoverabilityFakeClient{
		status: store.SessionStatus{
			Session: store.Session{
				ID:       "hs_pal_1",
				Name:     "palette-discover",
				RepoRoot: repo,
				Phase:    "DEV",
				Status:   "active",
			},
			Lease: store.WriteLease{SessionID: "hs_pal_1", OwnerMember: "coord", Status: "active"},
			Members: []store.Member{
				{SessionID: "hs_pal_1", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"},
			},
		},
		sessions: []store.Session{
			{ID: "hs_pal_1", Name: "palette-discover", RepoRoot: repo, Phase: "DEV", Status: "active"},
		},
		memoryDoc: memory.MemoryDoc{
			Version:   2,
			Content:   memContent,
			Path:      memPath,
			UpdatedAt: now,
			ByteSize:  len(memContent),
		},
		triggers: []store.Trigger{
			{
				ID:         "trg_1",
				SessionID:  "hs_pal_1",
				Kind:       "condition",
				Name:       "wait-build",
				Expr:       "test -f dist/ok",
				WakeMember: "coord",
				Status:     "active",
				RunCount:   0,
				MaxRuns:    1,
			},
			{
				ID:         "trg_2",
				SessionID:  "hs_pal_1",
				Kind:       "cron",
				Name:       "hourly-audit",
				Expr:       "@hourly",
				WakeMember: "coord",
				Status:     "active",
				RunCount:   2,
				MaxRuns:    5,
			},
		},
		peers: []remote.PeerConfig{
			{Name: "gpu-box", URL: "http://10.0.0.8:9477", DefaultWorkDir: "/data/work", AddedAt: now},
		},
	}

	m := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_pal_1",
		RepoRoot:         repo,
		WorkspaceMode:    true,
	})
	defer m.Close()
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(m.loadSnapshotCmd("hs_pal_1", false)())

	// Helper: open Ctrl+K palette, filter by query, execute first match.
	runPaletteAction := func(query, wantActionID string) tea.Cmd {
		t.Helper()
		m.Update(tea.KeyMsg{Type: tea.KeyCtrlK})
		if m.modal != modalQuickPalette {
			t.Fatalf("expected modalQuickPalette, got %v", m.modal)
		}
		m.paletteInput.SetValue(query)
		m.rebuildPaletteItems()
		foundIdx := -1
		for i, it := range m.paletteItems {
			if it.actionID == wantActionID {
				foundIdx = i
				break
			}
		}
		if foundIdx < 0 {
			t.Fatalf("palette query %q did not match actionID=%q; items=%+v", query, wantActionID, m.paletteItems)
		}
		m.paletteIdx = foundIdx
		_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		return cmd
	}

	// 1. View project long-term memory (.hive/MEMORY.md) via Ctrl+K.
	memCmd := runPaletteAction(">记忆", "view_memory")
	if memCmd == nil {
		t.Fatal("expected loadMemoryForViewerCmd")
	}
	m.Update(memCmd())
	if m.modal != modalInfoViewer || m.infoModalKind != "memory" {
		t.Fatalf("expected modalInfoViewer(memory), got modal=%v kind=%q", m.modal, m.infoModalKind)
	}
	memFrame := m.View()
	assertStrictFrameGeometry(t, "info-memory", 100, 30, memFrame)
	memPlain := ansi.Strip(memFrame)
	for _, want := range []string{"项目长期记忆", "v2", "所有并发写盘必须原子 Rename"} {
		if !strings.Contains(memPlain, want) {
			t.Fatalf("expected %q in memory info modal:\n%s", want, memPlain)
		}
	}
	// Pressing 'e' opens .hive/MEMORY.md in inline file viewer.
	_, openMemFileCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'e'}})
	if openMemFileCmd == nil {
		t.Fatal("expected 'e' in memory viewer to open MEMORY.md preview")
	}
	m.Update(openMemFileCmd())
	if !m.inlineViewerOpen || m.previewPath != ".hive/MEMORY.md" {
		t.Fatalf("expected inline preview for .hive/MEMORY.md, got open=%v path=%q", m.inlineViewerOpen, m.previewPath)
	}
	m.inlineViewerOpen = false

	// 2. View session triggers via Ctrl+K.
	trgCmd := runPaletteAction(">triggers", "view_triggers")
	if trgCmd == nil {
		t.Fatal("expected loadTriggersForViewerCmd")
	}
	m.Update(trgCmd())
	if m.modal != modalInfoViewer || m.infoModalKind != "triggers" {
		t.Fatalf("expected modalInfoViewer(triggers), got modal=%v kind=%q", m.modal, m.infoModalKind)
	}
	trgFrame := m.View()
	assertStrictFrameGeometry(t, "info-triggers", 100, 30, trgFrame)
	trgPlain := ansi.Strip(trgFrame)
	for _, want := range []string{"wait-build", "test -f dist/ok", "hourly-audit", "@hourly"} {
		if !strings.Contains(trgPlain, want) {
			t.Fatalf("expected %q in triggers info modal:\n%s", want, trgPlain)
		}
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// 3. View remote peers via Ctrl+K.
	peerCmd := runPaletteAction(">peers", "view_peers")
	if peerCmd == nil {
		t.Fatal("expected loadPeersCmd(true)")
	}
	m.Update(peerCmd())
	if m.modal != modalInfoViewer || m.infoModalKind != "peers" {
		t.Fatalf("expected modalInfoViewer(peers), got modal=%v kind=%q", m.modal, m.infoModalKind)
	}
	peerFrame := m.View()
	assertStrictFrameGeometry(t, "info-peers", 100, 30, peerFrame)
	peerPlain := ansi.Strip(peerFrame)
	for _, want := range []string{"gpu-box", "http://10.0.0.8:9477", "/data/work"} {
		if !strings.Contains(peerPlain, want) {
			t.Fatalf("expected %q in peers info modal:\n%s", want, peerPlain)
		}
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// 4. Archive current session and distill memory via Ctrl+K.
	runPaletteAction(">归档", "archive_with_memory")
	if m.modal != modalArchiveMemory {
		t.Fatalf("expected modalArchiveMemory, got %v", m.modal)
	}
	archFrame := m.View()
	assertStrictFrameGeometry(t, "archive-memory", 100, 30, archFrame)
	m.archiveMemInput.SetValue("多仓锁与触发器均已验证")
	_, archCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if archCmd == nil {
		t.Fatal("expected archiveSessionWithMemoryCmd on Enter")
	}
	m.Update(archCmd())
	if m.noticeIsErr || !strings.Contains(m.notice, "v3") {
		t.Fatalf("expected archive success notice with memory version v3, got isErr=%v notice=%q", m.noticeIsErr, m.notice)
	}

	// 5. Verify `/` slash commands also reach memory/triggers/peers/archive-memory cleanly (including empty note auto-summary).
	slashCases := []struct {
		cmdStr   string
		wantKind string
	}{
		{"/memory", "memory"},
		{"/triggers", "triggers"},
		{"/peers", "peers"},
	}
	for _, sc := range slashCases {
		m.openCommandBar(sc.cmdStr)
		_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		if cmd == nil {
			t.Fatalf("expected cmd for %q", sc.cmdStr)
		}
		m.Update(cmd())
		if m.modal != modalInfoViewer || m.infoModalKind != sc.wantKind {
			t.Fatalf("slash %q expected modalInfoViewer(%s), got modal=%v kind=%q", sc.cmdStr, sc.wantKind, m.modal, m.infoModalKind)
		}
		m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	}

	m.openCommandBar("/archive-memory")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != modalArchiveMemory {
		t.Fatalf("expected /archive-memory to open modalArchiveMemory, got %v", m.modal)
	}
	// Empty note submit still sends explicit "memory_note":"" so hived auto-summarizes milestones.
	_, emptyArchCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if emptyArchCmd == nil {
		t.Fatal("expected empty note archive cmd")
	}
	emptyArchCmd()

	fc.mu.Lock()
	defer fc.mu.Unlock()
	if len(fc.archiveRaw) != 2 {
		t.Fatalf("expected 2 session.archive calls, got %d (%+v)", len(fc.archiveRaw), fc.archiveRaw)
	}
	if !strings.Contains(fc.archiveRaw[0], "多仓锁与触发器均已验证") {
		t.Fatalf("expected manual note in first archive payload, got %s", fc.archiveRaw[0])
	}
	if !strings.Contains(fc.archiveRaw[1], `"memory_note":""`) {
		t.Fatalf("expected explicit empty memory_note key in second archive payload, got %s", fc.archiveRaw[1])
	}
}
