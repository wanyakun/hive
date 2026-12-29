package tui

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/wanyakun/hive/internal/daemon"
	"github.com/wanyakun/hive/internal/store"
)

type decisionFakeClient struct {
	mu          sync.Mutex
	calls       []fakeCall
	status      store.SessionStatus
	posts       []store.BoardPost
	events      []store.TurnEvent
	sessions    []store.Session
	answerErr   error
	answerCalls []daemon.AnswerDecisionParams
}

func (f *decisionFakeClient) Call(_ context.Context, method string, params any, out any) error {
	f.mu.Lock()
	f.calls = append(f.calls, fakeCall{method: method, params: params})
	var src any
	switch method {
	case "session.status":
		src = f.status
	case "board.read":
		cp := append([]store.BoardPost(nil), f.posts...)
		src = cp
	case "turn.events":
		src = f.events
	case "session.list":
		src = f.sessions
	case "board.answer":
		p, ok := params.(daemon.AnswerDecisionParams)
		if !ok {
			f.mu.Unlock()
			return errors.New("unexpected board.answer params type")
		}
		f.answerCalls = append(f.answerCalls, p)
		if f.answerErr != nil {
			err := f.answerErr
			f.mu.Unlock()
			return err
		}
		nextSeq := 1
		for _, post := range f.posts {
			if post.Seq >= nextSeq {
				nextSeq = post.Seq + 1
			}
		}
		var qPost store.BoardPost
		for i := range f.posts {
			if f.posts[i].Seq == p.PostSeq {
				chosen := p.Choice
				if len(f.posts[i].Options) > 0 {
					for idx, opt := range f.posts[i].Options {
						if p.Choice == opt.ID || p.Choice == opt.Label || p.Choice == string(rune('0'+idx+1)) {
							if opt.ID != "" {
								chosen = opt.ID
							} else {
								chosen = opt.Label
							}
							break
						}
					}
				}
				f.posts[i].AnsweredOption = chosen
				f.posts[i].AnsweredBySeq = nextSeq
				qPost = f.posts[i]
				break
			}
		}
		ansPost := store.BoardPost{
			SessionID: p.SessionID,
			Seq:       nextSeq,
			Author:    p.Actor,
			Type:      "HUMAN_STEER",
			Title:     "拍板决策 #" + p.Choice,
			Body:      "已选择: " + qPost.AnsweredOption,
			CreatedAt: time.Now().Unix(),
		}
		f.posts = append(f.posts, ansPost)
		src = daemon.AnswerDecisionResult{
			QuestionPost: qPost,
			AnswerPost:   ansPost,
			Lease:        f.status.Lease,
		}
	}
	f.mu.Unlock()

	if out == nil || src == nil {
		return nil
	}
	b, _ := json.Marshal(src)
	return json.Unmarshal(b, out)
}

func (f *decisionFakeClient) Subscribe(ctx context.Context, _ string, _ func(daemon.StreamEvent)) error {
	<-ctx.Done()
	return nil
}

func assertStrictFrameGeometry(t *testing.T, label string, w, h int, frame string) {
	t.Helper()
	brokenSGR := regexp.MustCompile(`(?:\x1b\[[0-9;]*$|\b38;2;\d+;\d+;\d+m)`)
	lines := strings.Split(frame, "\n")
	if len(lines) > h {
		t.Fatalf("[%s %dx%d] frame height overflow: got %d > %d", label, w, h, len(lines), h)
	}
	for idx, line := range lines {
		colW := ansi.StringWidth(line)
		if colW > w {
			t.Fatalf("[%s %dx%d] line %d width overflow: got %d > %d\nraw=%q\nplain=%q",
				label, w, h, idx, colW, w, line, ansi.Strip(line))
		}
		plain := ansi.Strip(line)
		if brokenSGR.MatchString(line) || brokenSGR.MatchString(plain) {
			t.Fatalf("[%s %dx%d] line %d has broken ANSI SGR:\nraw=%q\nplain=%q",
				label, w, h, idx, line, plain)
		}
	}
}

func TestDecisionCardAndBadgesRendering(t *testing.T) {
	now := time.Now().Unix()

	pendingPost := store.BoardPost{
		SessionID:       "hs_dec_render",
		Seq:             3,
		Author:          "coord",
		Mentions:        []string{"human"},
		Type:            "QUESTION",
		Title:           "选择分布式缓存方案",
		Body:            "请结合吞吐与部署成本选择默认实现。",
		LockAfter:       "coder",
		LockRepo:        "/tmp/ws/backend-api",
		Commits:         map[string]string{"backend-api": "a1b2c3d4e5f60000111122223333444455556666", "frontend-web": "deadbeef12"},
		Silent:          true,
		UntrustedSource: "webhook:github-pr#42",
		Ask:             "下一阶段默认采用哪种缓存架构？",
		Options: []store.DecisionOption{
			{ID: "redis", Label: "Redis 集群方案", Description: "高并发多节点共享", Recommended: true},
			{ID: "memory", Label: "本地内存缓存", Description: "零外部依赖快速上线"},
		},
		CreatedAt: now,
	}

	answeredPost := store.BoardPost{
		SessionID: "hs_dec_render",
		Seq:       4,
		Author:    "coord",
		Mentions:  []string{"human"},
		Type:      "QUESTION",
		Title:     "数据库迁移策略",
		Body:      "已完成人工裁决。",
		Ask:       "是否采用双写灰度迁移？",
		Options: []store.DecisionOption{
			{ID: "dual_write", Label: "双写灰度迁移", Recommended: true},
			{ID: "downtime", Label: "停机窗口直接切换"},
		},
		AnsweredOption: "dual_write",
		AnsweredBySeq:  9,
		CreatedAt:      now,
	}

	// 1. Direct buildPostDetailLines verification across multiple narrow/wide CJK widths.
	for _, w := range []int{28, 48, 80} {
		lines := buildPostDetailLines(&pendingPost, w)
		for i, line := range lines {
			if colW := ansi.StringWidth(line); colW > w {
				t.Fatalf("buildPostDetailLines(pending, w=%d) line %d overflow: %d > %d (%q)", w, i, colW, w, ansi.Strip(line))
			}
		}
		if w >= 48 {
			plain := ansi.Strip(strings.Join(lines, "\n"))
			wants := []string{
				"[静默]",
				"[外部来源: webhook:github-pr#42]",
				"子仓写锁: backend-api",
				"多仓提交:",
				"backend-api=a1b2c3d4",
				"frontend-web=deadbeef12",
				"下一阶段默认采用哪种缓存架构？",
				"[1] ★ Redis 集群方案 (推荐)",
				"[2] 本地内存缓存",
				"按数字键 1..2 直接拍板",
			}
			if w >= 80 {
				wants = append(wants, "多仓提交: backend-api=a1b2c3d4, frontend-web=deadbeef12")
			}
			for _, want := range wants {
				if !strings.Contains(plain, want) {
					t.Fatalf("buildPostDetailLines(pending, w=%d) missing %q in:\n%s", w, want, plain)
				}
			}
		}

		ansLines := buildPostDetailLines(&answeredPost, w)
		for i, line := range ansLines {
			if colW := ansi.StringWidth(line); colW > w {
				t.Fatalf("buildPostDetailLines(answered, w=%d) line %d overflow: %d > %d (%q)", w, i, colW, w, ansi.Strip(line))
			}
		}
		if w >= 48 {
			ansPlain := ansi.Strip(strings.Join(ansLines, "\n"))
			if !strings.Contains(ansPlain, "✓ 已拍板: dual_write (#9)") {
				t.Fatalf("buildPostDetailLines(answered) missing answered verdict in:\n%s", ansPlain)
			}
			if strings.Contains(ansPlain, "按数字键") {
				t.Fatalf("answered decision card must not show digit hotkey hint, got:\n%s", ansPlain)
			}
		}
	}

	// 2. Full BoardModel render in both Master-Detail and Expanded post detail modes.
	fc := &decisionFakeClient{
		status: store.SessionStatus{
			Session: store.Session{ID: "hs_dec_render", Name: "dec-demo", RepoRoot: "/tmp/ws", Phase: "REVIEW", Status: "active"},
			Lease:   store.WriteLease{SessionID: "hs_dec_render", OwnerMember: "coder", Status: "active"},
			Members: []store.Member{
				{SessionID: "hs_dec_render", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"},
				{SessionID: "hs_dec_render", Name: "coder", Role: "worker", Driver: "codex", State: "waiting"},
			},
		},
		posts: []store.BoardPost{answeredPost, pendingPost}, // newest (seq 3/4) listed top-down
	}

	m := NewBoardModel(fc, "hs_dec_render", false)
	defer m.Close()
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m.Update(m.loadSnapshotCmd("hs_dec_render", false)())
	m.activeTab = tabBoard
	m.focusPane = focusRight

	// Selected newest post is pendingPost (last in slice -> selectedPost == 0).
	masterView := m.View()
	assertStrictFrameGeometry(t, "board-master-pending", 120, 34, masterView)
	masterPlain := ansi.Strip(masterView)
	for _, want := range []string{
		"[静默]",
		"[外部来源: webhook:github-pr#42]",
		"子仓写锁: backend-api",
		"backend-api=a1b2c3d4",
		"[1] ★ Redis 集群方案 (推荐)",
		"[2] 本地内存缓存",
		"按数字键 1..2 直接拍板",
	} {
		if !strings.Contains(masterPlain, want) {
			t.Fatalf("Master-Detail board view missing %q:\n%s", want, masterPlain)
		}
	}

	// Expanded view for pendingPost.
	m.boardExpanded = true
	expPendingView := m.View()
	assertStrictFrameGeometry(t, "board-expanded-pending", 120, 34, expPendingView)
	expPendingPlain := ansi.Strip(expPendingView)
	for _, want := range []string{
		"[静默]",
		"[外部来源: webhook:github-pr#42]",
		"子仓写锁: backend-api",
		"多仓提交: backend-api=a1b2c3d4, frontend-web=deadbeef12",
		"[1] ★ Redis 集群方案 (推荐)",
		"[2] 本地内存缓存",
		"按数字键 1..2 直接拍板",
	} {
		if !strings.Contains(expPendingPlain, want) {
			t.Fatalf("Expanded pending post view missing %q:\n%s", want, expPendingPlain)
		}
	}

	// Switch to answeredPost (selectedPost == 1) and verify Expanded view.
	m.selectedPost = 1
	expAnsView := m.View()
	assertStrictFrameGeometry(t, "board-expanded-answered", 120, 34, expAnsView)
	expAnsPlain := ansi.Strip(expAnsView)
	if !strings.Contains(expAnsPlain, "✓ 已拍板: dual_write (#9)") {
		t.Fatalf("Expanded answered post view missing answered badge:\n%s", expAnsPlain)
	}
	if strings.Contains(expAnsPlain, "按数字键") {
		t.Fatalf("Expanded answered post view should not show digit hotkey hint:\n%s", expAnsPlain)
	}
}

func TestDecisionCardDigitShortcutsCallBoardAnswerRPC(t *testing.T) {
	now := time.Now().Unix()
	fc := &decisionFakeClient{
		status: store.SessionStatus{
			Session: store.Session{ID: "hs_dec_key", Name: "key-demo", RepoRoot: "/tmp/ws", Phase: "REVIEW", Status: "active"},
			Lease:   store.WriteLease{SessionID: "hs_dec_key", OwnerMember: "coder", Status: "active"},
			Members: []store.Member{
				{SessionID: "hs_dec_key", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"},
				{SessionID: "hs_dec_key", Name: "coder", Role: "worker", Driver: "codex", State: "waiting"},
			},
		},
		posts: []store.BoardPost{
			{
				SessionID: "hs_dec_key",
				Seq:       5,
				Author:    "coord",
				Type:      "QUESTION",
				Title:     "选择灰度比例",
				Ask:       "首轮灰度切多少流量？",
				Options: []store.DecisionOption{
					{ID: "p5", Label: "5% 灰度", Recommended: true},
					{ID: "p20", Label: "20% 灰度"},
				},
				CreatedAt: now,
			},
			{
				SessionID: "hs_dec_key",
				Seq:       7,
				Author:    "coord",
				Type:      "QUESTION",
				Title:     "选择缓存后端",
				Ask:       "缓存后端二选一？",
				Options: []store.DecisionOption{
					{ID: "redis", Label: "Redis 集群", Recommended: true},
					{ID: "local", Label: "本地内存"},
				},
				CreatedAt: now,
			},
		},
	}

	m := NewBoardModel(fc, "hs_dec_key", false)
	defer m.Close()
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m.Update(m.loadSnapshotCmd("hs_dec_key", false)())

	// Focus right pane on Board tab; selectedPost=0 points to newest post (#7).
	m.activeTab = tabBoard
	m.focusPane = focusRight

	// Press '1' -> triggers board.answer(SessionID="hs_dec_key", PostSeq=7, Choice="1", Actor="human").
	_, cmd1 := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	if cmd1 == nil {
		t.Fatal("expected board.answer cmd when pressing '1' on unanswered decision card")
	}
	if m.activeTab != tabBoard {
		t.Fatalf("expected activeTab to stay tabBoard when answering decision card, got %v", m.activeTab)
	}
	ansMsg1 := cmd1()
	_, reloadCmd := m.Update(ansMsg1)
	if reloadCmd == nil {
		t.Fatal("expected snapshot reload cmd after decisionAnsweredMsg")
	}
	if m.noticeIsErr || !strings.Contains(m.notice, "已对决策卡 #7 拍板") {
		t.Fatalf("expected success notice after answering #7, got err=%v notice=%q", m.noticeIsErr, m.notice)
	}

	// Verify #7 is now marked answered locally and answer post was inserted.
	var foundQ7 *store.BoardPost
	for i := range m.posts {
		if m.posts[i].Seq == 7 {
			foundQ7 = &m.posts[i]
		}
	}
	if foundQ7 == nil || foundQ7.AnsweredOption != "redis" || foundQ7.AnsweredBySeq == 0 {
		t.Fatalf("expected post #7 marked answered as redis, got %+v", foundQ7)
	}

	// Select post #5 (index 0 in chronological slice -> visIdx = len(m.posts)-1), expand detail, press '2'.
	m.selectedPost = len(m.posts) - 1
	if cur := m.currentPost(); cur == nil || cur.Seq != 5 {
		t.Fatalf("expected currentPost to be #5, got %+v", cur)
	}
	m.boardExpanded = true
	_, cmd2 := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	if cmd2 == nil {
		t.Fatal("expected board.answer cmd when pressing '2' on expanded decision card #5")
	}
	ansMsg2 := cmd2()
	m.Update(ansMsg2)

	// Verify exact RPC arguments recorded for both calls.
	fc.mu.Lock()
	ansCalls := append([]daemon.AnswerDecisionParams(nil), fc.answerCalls...)
	fc.mu.Unlock()
	if len(ansCalls) != 2 {
		t.Fatalf("expected 2 board.answer RPC calls, got %d (%+v)", len(ansCalls), ansCalls)
	}
	if ansCalls[0] != (daemon.AnswerDecisionParams{SessionID: "hs_dec_key", PostSeq: 7, Choice: "1", Actor: "human"}) {
		t.Fatalf("unexpected first board.answer params: %+v", ansCalls[0])
	}
	if ansCalls[1] != (daemon.AnswerDecisionParams{SessionID: "hs_dec_key", PostSeq: 5, Choice: "2", Actor: "human"}) {
		t.Fatalf("unexpected second board.answer params: %+v", ansCalls[1])
	}

	// Verify cockpit right pane mode also supports digit answering without manual focusPane mutation.
	fcCockpit := &decisionFakeClient{
		status: fc.status,
		posts: []store.BoardPost{
			{
				SessionID: "hs_dec_key",
				Seq:       11,
				Author:    "coord",
				Type:      "QUESTION",
				Title:     "三列右栏决策卡",
				Ask:       "确认方案？",
				Options: []store.DecisionOption{
					{ID: "a", Label: "方案 A"},
					{ID: "b", Label: "方案 B"},
				},
				CreatedAt: now,
			},
		},
	}
	mRight := NewBoardModelWithOptions(fcCockpit, BoardOptions{
		InitialSessionID: "hs_dec_key",
		CockpitRole:      "right",
	})
	defer mRight.Close()
	mRight.Update(mRight.loadSnapshotCmd("hs_dec_key", false)())
	mRight.activeTab = tabBoard
	_, cmdRight := mRight.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	if cmdRight == nil {
		t.Fatal("expected board.answer cmd in cockpit right pane on '2'")
	}
	cmdRight()
	fcCockpit.mu.Lock()
	gotCockpitCalls := len(fcCockpit.answerCalls)
	var firstCockpitCall daemon.AnswerDecisionParams
	if gotCockpitCalls > 0 {
		firstCockpitCall = fcCockpit.answerCalls[0]
	}
	fcCockpit.mu.Unlock()
	if gotCockpitCalls != 1 || firstCockpitCall.PostSeq != 11 || firstCockpitCall.Choice != "2" || firstCockpitCall.Actor != "human" {
		t.Fatalf("unexpected cockpit right board.answer call: count=%d call=%+v", gotCockpitCalls, firstCockpitCall)
	}

	// Verify RPC error is surfaced cleanly as an error notice.
	fcErr := &decisionFakeClient{
		status:    fc.status,
		posts:     fcCockpit.posts[:1],
		answerErr: errors.New("rpc timeout"),
	}
	fcErr.posts = []store.BoardPost{
		{
			SessionID: "hs_dec_key",
			Seq:       12,
			Author:    "coord",
			Type:      "QUESTION",
			Title:     "失败路径测试",
			Ask:       "测试报错？",
			Options:   []store.DecisionOption{{ID: "ok", Label: "确认"}},
			CreatedAt: now,
		},
	}
	mErr := NewBoardModel(fcErr, "hs_dec_key", false)
	defer mErr.Close()
	mErr.Update(mErr.loadSnapshotCmd("hs_dec_key", false)())
	mErr.activeTab = tabBoard
	mErr.focusPane = focusRight
	_, errCmd := mErr.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	if errCmd == nil {
		t.Fatal("expected cmd on '1'")
	}
	mErr.Update(errCmd())
	if !mErr.noticeIsErr || !strings.Contains(mErr.notice, "拍板失败") {
		t.Fatalf("expected error notice on board.answer failure, got isErr=%v notice=%q", mErr.noticeIsErr, mErr.notice)
	}
}

func TestDigitKeysPreserveOriginalTabSwitchingWhenNoPendingDecision(t *testing.T) {
	now := time.Now().Unix()
	fc := &decisionFakeClient{
		status: store.SessionStatus{
			Session: store.Session{ID: "hs_tab_compat", Name: "compat-demo", RepoRoot: "/tmp/ws", Phase: "DEV", Status: "active"},
			Lease:   store.WriteLease{SessionID: "hs_tab_compat", OwnerMember: "coder", Status: "active"},
			Members: []store.Member{
				{SessionID: "hs_tab_compat", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"},
				{SessionID: "hs_tab_compat", Name: "coder", Role: "worker", Driver: "codex", State: "waiting"},
			},
		},
		posts: []store.BoardPost{
			{
				SessionID: "hs_tab_compat",
				Seq:       1,
				Author:    "coord",
				Type:      "BRIEF",
				Title:     "普通任务贴（无决策选项）",
				Body:      "正常开发说明",
				CreatedAt: now,
			},
			{
				SessionID:      "hs_tab_compat",
				Seq:            2,
				Author:         "coord",
				Type:           "QUESTION",
				Title:          "已拍板决策卡",
				Ask:            "已决问题",
				Options:        []store.DecisionOption{{ID: "a", Label: "A"}, {ID: "b", Label: "B"}},
				AnsweredOption: "a",
				AnsweredBySeq:  3,
				CreatedAt:      now,
			},
			{
				SessionID: "hs_tab_compat",
				Seq:       4,
				Author:    "coord",
				Type:      "QUESTION",
				Title:     "未拍板决策卡（仅2项）",
				Ask:       "二选一",
				Options:   []store.DecisionOption{{ID: "x", Label: "X"}, {ID: "y", Label: "Y"}},
				CreatedAt: now,
			},
		},
	}

	m := NewBoardModel(fc, "hs_tab_compat", false)
	defer m.Close()
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m.Update(m.loadSnapshotCmd("hs_tab_compat", false)())

	// 1. Even when current post (#4) is an unanswered decision card, if focus is on LEFT pane, '1' switches to tabLive!
	m.activeTab = tabBoard
	m.focusPane = focusLeft
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	if m.activeTab != tabLive {
		t.Fatalf("expected '1' in focusLeft to switch to tabLive, got %v", m.activeTab)
	}

	// 2. When focusRight + tabBoard on normal post (#1, visIdx=2), '1'/'2'/'3'/'4' switch tabs normally.
	m.activeTab = tabBoard
	m.focusPane = focusRight
	m.selectedPost = 2 // #1 BRIEF
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	if m.activeTab != tabLive {
		t.Fatalf("expected '1' on normal post to switch to tabLive, got %v", m.activeTab)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	if m.activeTab != tabGit {
		t.Fatalf("expected '3' to switch to tabGit, got %v", m.activeTab)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'4'}})
	if m.activeTab != tabFiles {
		t.Fatalf("expected '4' to switch to tabFiles, got %v", m.activeTab)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	if m.activeTab != tabBoard {
		t.Fatalf("expected '2' to switch back to tabBoard, got %v", m.activeTab)
	}

	// 3. When focusRight + tabBoard on ALREADY ANSWERED decision card (#2, visIdx=1), '1' still switches to tabLive.
	m.selectedPost = 1 // #2 answered
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	if m.activeTab != tabLive {
		t.Fatalf("expected '1' on answered decision card to switch to tabLive, got %v", m.activeTab)
	}

	// 4. When focusRight + tabBoard on 2-option unanswered decision card (#4, visIdx=0), out-of-range '3' switches to tabGit.
	m.activeTab = tabBoard
	m.focusPane = focusRight
	m.selectedPost = 0 // #4 pending with 2 options
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	if m.activeTab != tabGit {
		t.Fatalf("expected out-of-range '3' on 2-option card to fall back to tabGit, got %v", m.activeTab)
	}

	// 5. When modal input or command bar is active on unanswered decision card (#4), '1' does NOT trigger board.answer.
	m.activeTab = tabBoard
	m.focusPane = focusRight
	m.selectedPost = 0
	m.openQuickSteerModal()
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	m.modal = modalNone

	m.openCommandBar("/")
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	m.cmdBarActive = false

	fc.mu.Lock()
	ansCount := len(fc.answerCalls)
	fc.mu.Unlock()
	if ansCount != 0 {
		t.Fatalf("expected 0 board.answer calls during compatibility checks, got %d", ansCount)
	}
}

func TestDAGDepsAndMultiRepoLeasesRenderingAndCJKWidthSafety(t *testing.T) {
	now := time.Now().Unix()
	planJSON := `{
		"goal_title": "完成多仓 DAG 调度与中文宽字符零越界渲染验证",
		"goal_line": "跨子仓并行开发与依赖自动推进",
		"threads": [
			{"id":"t1","name":"底座协议升级","owner":"coder","status":"done"},
			{"id":"t2","name":"核心引擎多仓锁改造","owner":"coder","status":"in_progress","deps":["t1"]},
			{"id":"t3","name":"全链路集成联调与灰度发布验收长中文名称测试","owner":"verifier","status":"pending","deps":["t1","t2"],"summary":"等待 t1 与 t2 完成后启动联调"}
		]
	}`

	status := store.SessionStatus{
		Session: store.Session{
			ID:       "hs_dag_multi",
			Name:     "multi-repo-中文协同会话",
			RepoRoot: "/tmp/ws/主仓服务",
			SubRepos: []store.SubRepoSpec{
				{Name: "核心网关", Path: "/tmp/ws/gateway", IsGit: true},
				{Name: "前端工作台超长中文子仓库名测试", Path: "/tmp/ws/frontend-console", IsGit: true},
			},
			Phase:    "DEV",
			Verdict:  "IN_PROGRESS",
			PlanJSON: planJSON,
			Status:   "active",
		},
		Lease: store.WriteLease{SessionID: "hs_dag_multi", RepoRoot: "/tmp/ws/主仓服务", OwnerMember: "coder", Status: "active"},
		Leases: []store.WriteLease{
			{SessionID: "hs_dag_multi", RepoRoot: "/tmp/ws/主仓服务", OwnerMember: "coder", Status: "active"},
			{SessionID: "hs_dag_multi", RepoRoot: "/tmp/ws/gateway", OwnerMember: "verifier", Status: "active"},
			{SessionID: "hs_dag_multi", RepoRoot: "/tmp/ws/frontend-console", OwnerMember: "ops", Status: "stale_alert"},
		},
		Members: []store.Member{
			{SessionID: "hs_dag_multi", Name: "coord", Role: "coordinator", Driver: "agy", State: "waiting"},
			{SessionID: "hs_dag_multi", Name: "coder", Role: "worker", Driver: "codex", State: "working"},
			{SessionID: "hs_dag_multi", Name: "verifier", Role: "verifier", Driver: "agy", State: "waiting"},
			{SessionID: "hs_dag_multi", Name: "ops", Role: "worker", Driver: "claude", State: "waiting"},
		},
	}

	fc := &decisionFakeClient{
		status: status,
		sessions: []store.Session{
			status.Session,
		},
		posts: []store.BoardPost{
			{
				SessionID:       "hs_dag_multi",
				Seq:             1,
				Author:          "coder",
				Type:            "QUESTION",
				Title:           "多仓同步发版顺序确认",
				Body:            "请确认网关与前端子仓的发布顺序。",
				LockAfter:       "verifier",
				LockRepo:        "/tmp/ws/gateway",
				Commits:         map[string]string{"/tmp/ws/gateway": "11223344556677889900", "/tmp/ws/frontend-console": "aabbccdd"},
				Silent:          true,
				UntrustedSource: "外部触发器:飞书审批流-超长来源说明测试",
				Ask:             "是否先发核心网关再发前端控制台？",
				Options: []store.DecisionOption{
					{ID: "gw_first", Label: "先发核心网关后发前端控制台（零停机滚更）", Recommended: true},
					{ID: "parallel", Label: "双仓并行灰度发布"},
				},
				CreatedAt: now,
			},
		},
	}

	m := NewBoardModel(fc, "hs_dag_multi", false)
	defer m.Close()
	m.Update(m.loadSnapshotCmd("hs_dag_multi", false)())

	// 1. Verify DAG deps & multi-repo leases appear in both left roster and PLAN detail view.
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 38})
	viewDefault := m.View()
	assertStrictFrameGeometry(t, "multi-repo-default-120x38", 120, 38, viewDefault)
	plainDefault := ansi.Strip(viewDefault)
	for _, want := range []string{"子仓写锁 (3)", "核心网关", "@verifier", "← t1,t2"} {
		if !strings.Contains(plainDefault, want) {
			t.Fatalf("expected %q in left roster / default view, got:\n%s", want, plainDefault)
		}
	}

	m.selectPlanEntry()
	viewPlan := m.View()
	assertStrictFrameGeometry(t, "multi-repo-plan-120x38", 120, 38, viewPlan)
	plainPlan := ansi.Strip(viewPlan)
	for _, want := range []string{"多仓写锁 (3)", "核心网关", "@coder", "@verifier", "⚠@ops", "[t3]", "← t1,t2"} {
		if !strings.Contains(plainPlan, want) {
			t.Fatalf("expected %q in PLAN detail view, got:\n%s", want, plainPlan)
		}
	}

	// 2. Verify live StreamEvent for a sub-repo lock updates Leases without clobbering primary Lease.
	m.applyStreamEvent(daemon.StreamEvent{
		SessionID: "hs_dag_multi",
		Kind:      "lock",
		TS:        now,
		Lease: &store.WriteLease{
			SessionID:   "hs_dag_multi",
			RepoRoot:    "/tmp/ws/gateway",
			OwnerMember: "coder",
			Status:      "active",
		},
	})
	if m.status.Lease.OwnerMember != "coder" || m.status.Lease.RepoRoot != "/tmp/ws/主仓服务" {
		t.Fatalf("primary lease unexpectedly modified: %+v", m.status.Lease)
	}
	var gwOwner string
	for _, l := range m.status.Leases {
		if l.RepoRoot == "/tmp/ws/gateway" {
			gwOwner = l.OwnerMember
		}
	}
	if gwOwner != "coder" {
		t.Fatalf("expected gateway sub-repo lease updated to coder, got %q", gwOwner)
	}

	// 3. Verify strict CJK width & ANSI safety across narrow/standard/wide viewports for all views.
	viewports := []struct {
		name string
		w, h int
	}{
		{"narrow-52x22", 52, 22},
		{"standard-80x24", 80, 24},
		{"medium-100x30", 100, 30},
		{"wide-140x40", 140, 40},
	}
	for _, vp := range viewports {
		m.Update(tea.WindowSizeMsg{Width: vp.w, Height: vp.h})

		m.selectPlanEntry()
		assertStrictFrameGeometry(t, "plan-"+vp.name, vp.w, vp.h, m.View())

		m.selectedMember = 1
		m.activeTab = tabBoard
		m.focusPane = focusRight
		m.boardExpanded = false
		assertStrictFrameGeometry(t, "board-master-"+vp.name, vp.w, vp.h, m.View())

		m.boardExpanded = true
		assertStrictFrameGeometry(t, "board-expanded-"+vp.name, vp.w, vp.h, m.View())
		m.boardExpanded = false
	}

	// 4. Verify Workspace tree mode with multi-repo leases never overflows narrow/standard widths.
	mWS := NewBoardModelWithOptions(fc, BoardOptions{
		InitialSessionID: "hs_dag_multi",
		RepoRoot:         "/tmp/ws/主仓服务",
		WorkspaceMode:    true,
	})
	defer mWS.Close()
	mWS.Update(mWS.loadSessionsCmd(false)())
	mWS.Update(mWS.loadSnapshotCmd("hs_dag_multi", false)())
	for _, vp := range viewports {
		mWS.Update(tea.WindowSizeMsg{Width: vp.w, Height: vp.h})
		assertStrictFrameGeometry(t, "workspace-"+vp.name, vp.w, vp.h, mWS.View())
	}
}
