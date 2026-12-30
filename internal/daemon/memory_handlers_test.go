package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/memory"
	"github.com/wanyakun/hive/internal/store"
)

func TestMemoryAndTemplateDaemonHandlers(t *testing.T) {
	ctx := context.Background()
	paths, srv, _ := startTestDaemon(t)
	repo := initGitRepoForDaemon(t)

	// 1. template.list returns built-in + custom templates under paths.Root/templates.
	tplDir := memory.TemplatesDir(paths.Root)
	if err := os.MkdirAll(tplDir, 0o755); err != nil {
		t.Fatal(err)
	}
	customTOML := `id = "custom-qa"
name = "定制 QA 组"
mode = "team"
[[roles]]
name = "qa"
role = "verifier"
driver = "agy"
workspace = "worktree"
soul_prompt = "专注回归验收。"
`
	if err := os.WriteFile(filepath.Join(tplDir, "custom-qa.toml"), []byte(customTOML), 0o644); err != nil {
		t.Fatal(err)
	}

	resp, handled := srv.HandleMemoryRPC(ctx, RPCRequest{ID: "req-1", Method: "template.list"})
	if !handled || !resp.OK {
		t.Fatalf("template.list failed: handled=%v resp=%+v", handled, resp)
	}
	var templates []memory.TeamTemplate
	if err := json.Unmarshal(resp.Result, &templates); err != nil {
		t.Fatalf("unmarshal templates: %v", err)
	}
	if len(templates) != 5 {
		t.Fatalf("expected 5 templates, got %d", len(templates))
	}

	// 2. applyTemplateToCreateSession seeds mode, roster templates, and .hive/roles/*.md SOUL files.
	createIn := store.CreateSessionInput{Name: "editorial-run", RepoRoot: repo}
	applied, err := srv.applyTemplateToCreateSession(ctx, repo, "writing-editorial", &createIn)
	if err != nil {
		t.Fatalf("applyTemplateToCreateSession failed: %v", err)
	}
	if applied.ID != "writing-editorial" || createIn.Mode != "writing" || len(createIn.Templates) != 3 {
		t.Fatalf("unexpected createIn after template apply: mode=%q templates=%+v", createIn.Mode, createIn.Templates)
	}
	for _, roleName := range []string{"writer", "fact-checker", "humanizer"} {
		if got := memory.LoadMemberSoul(repo, roleName, ""); got == "" {
			t.Fatalf("expected SOUL file seeded for @%s", roleName)
		}
	}

	// 3. memory.read & memory.write optimistic lock + conflict code + append mode.
	readParams, _ := json.Marshal(MemoryReadParams{RepoRoot: repo})
	resp, handled = srv.HandleMemoryRPC(ctx, RPCRequest{ID: "req-2", Method: "memory.read", Params: readParams})
	if !handled || !resp.OK {
		t.Fatalf("memory.read initial failed: %+v", resp)
	}
	var doc memory.MemoryDoc
	if err := json.Unmarshal(resp.Result, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Version != 0 {
		t.Fatalf("expected initial Version=0, got %d", doc.Version)
	}

	v0 := 0
	writeV1, _ := json.Marshal(MemoryWriteParams{
		RepoRoot:        repo,
		Content:         "# 团队记忆\n\n初始约定\n",
		ExpectedVersion: &v0,
	})
	resp, handled = srv.HandleMemoryRPC(ctx, RPCRequest{ID: "req-3", Method: "memory.write", Params: writeV1})
	if !handled || !resp.OK {
		t.Fatalf("memory.write v0->v1 failed: %+v", resp)
	}

	// Re-submitting expected_version=0 must return MEMORY_VERSION_CONFLICT.
	resp, handled = srv.HandleMemoryRPC(ctx, RPCRequest{ID: "req-4", Method: "memory.write", Params: writeV1})
	if !handled || resp.OK || resp.Error == nil || resp.Error.Code != "MEMORY_VERSION_CONFLICT" {
		t.Fatalf("expected MEMORY_VERSION_CONFLICT, got %+v", resp)
	}

	// Append mode via RPC.
	appendParams, _ := json.Marshal(MemoryWriteParams{
		RepoRoot: repo,
		Mode:     "append",
		Title:    "接口约定",
		Summary:  "统一通过 HandleMemoryRPC 路由 memory.* 方法。",
	})
	resp, handled = srv.HandleMemoryRPC(ctx, RPCRequest{ID: "req-5", Method: "memory.write", Params: appendParams})
	if !handled || !resp.OK {
		t.Fatalf("memory.write append failed: %+v", resp)
	}

	// 4. Create session and verify appendArchiveMemory + package-level AppendArchiveMemory.
	created, err := srv.store.CreateSession(ctx, createIn)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	if _, _, err := srv.store.CreatePost(ctx, store.CreatePostInput{
		SessionID: created.Session.ID,
		Author:    "coord",
		Mentions:  []string{"writer"},
		Type:      "DECISION",
		Title:     "定稿采用精简结构",
		Body:      "主文控制在 3000 字以内。",
		LockTo:    "keep",
	}); err != nil {
		t.Fatalf("CreatePost failed: %v", err)
	}

	archDoc, err := srv.appendArchiveMemory(ctx, created.Session.ID, "")
	if err != nil {
		t.Fatalf("appendArchiveMemory failed: %v", err)
	}
	if !strings.Contains(archDoc.Content, "定稿采用精简结构") || !strings.Contains(archDoc.Content, created.Session.ID) {
		t.Fatalf("expected archive memory to include highlight post and session id, got:\n%s", archDoc.Content)
	}

	pkgArchDoc, err := AppendArchiveMemory(repo, created.Session.ID, "手工归档补充经验")
	if err != nil {
		t.Fatalf("AppendArchiveMemory failed: %v", err)
	}
	if !strings.Contains(pkgArchDoc.Content, "手工归档补充经验") {
		t.Fatalf("expected manual archive note in MEMORY.md")
	}
}

func TestSoulListReadWriteAndPathTraversalGuard(t *testing.T) {
	ctx := context.Background()
	_, _, cli := startTestDaemon(t)
	repo := initGitRepoForDaemon(t)

	// Create a session with @coord and @coder.
	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:     "soul-rpc-test",
		RepoRoot: repo,
		Empty:    true,
	}, &created); err != nil {
		t.Fatalf("session.create: %v", err)
	}
	sid := created.Session.ID

	if err := cli.Call(ctx, "worker.add", AddWorkerParams{
		SessionID:     sid,
		Name:          "coder",
		Role:          "worker",
		Driver:        "codex",
		WorkspaceMode: "readonly",
	}, nil); err != nil {
		t.Fatalf("worker.add coder: %v", err)
	}

	// Seed an extra role file on disk not currently in session roster.
	rolesDir := memory.RolesDir(repo)
	if err := os.MkdirAll(rolesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rolesDir, "reviewer.md"), []byte("# 红队审校\n\n重点核查并发竞态与边界条件。\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. soul.list merges session members + disk *.md files.
	var listRes SoulListResult
	if err := cli.Call(ctx, "soul.list", SoulListParams{SessionID: sid}, &listRes); err != nil {
		t.Fatalf("soul.list: %v", err)
	}
	if listRes.RolesDir == "" || listRes.RepoRoot == "" {
		t.Fatalf("expected non-empty repo_root and roles_dir, got %+v", listRes)
	}
	itemByName := make(map[string]RoleSoulItem)
	for _, it := range listRes.Items {
		itemByName[it.Name] = it
	}
	if _, ok := itemByName["coord"]; !ok {
		t.Fatalf("expected coord in soul.list items: %+v", listRes.Items)
	}
	if coderItem, ok := itemByName["coder"]; !ok || coderItem.Exists || coderItem.Role != "worker" {
		t.Fatalf("expected coder(role=worker, exists=false) in soul.list, got %+v", coderItem)
	}
	if revItem, ok := itemByName["reviewer"]; !ok || !revItem.Exists || !strings.Contains(revItem.Preview, "红队审校") {
		t.Fatalf("expected reviewer(exists=true, preview) in soul.list, got %+v", revItem)
	}

	// 2. soul.read on non-existent target returns exists=false, content="", canonical path.
	var missingRes SoulReadResult
	if err := cli.Call(ctx, "soul.read", SoulReadParams{SessionID: sid, Target: "coder"}, &missingRes); err != nil {
		t.Fatalf("soul.read missing: %v", err)
	}
	if missingRes.Exists || missingRes.Content != "" || missingRes.Target != "coder" || !strings.HasSuffix(missingRes.Path, filepath.Join(".hive", "roles", "coder.md")) {
		t.Fatalf("unexpected soul.read missing result: %+v", missingRes)
	}

	// 3. soul.write persists atomically and soul.read / soul.list reflect updated content.
	soulBody := "# 主程灵魂\n\n- 严格执行最小化修改\n- 提交前必跑 go test -race\n"
	var writeRes SoulWriteResult
	if err := cli.Call(ctx, "soul.write", SoulWriteParams{
		SessionID: sid,
		Target:    "@coder",
		Content:   soulBody,
	}, &writeRes); err != nil {
		t.Fatalf("soul.write coder: %v", err)
	}
	if writeRes.Target != "coder" || writeRes.ByteSize != len(soulBody) || writeRes.Truncated {
		t.Fatalf("unexpected soul.write result: %+v", writeRes)
	}

	var readRes SoulReadResult
	if err := cli.Call(ctx, "soul.read", SoulReadParams{RepoRoot: repo, Target: "coder"}, &readRes); err != nil {
		t.Fatalf("soul.read after write: %v", err)
	}
	if !readRes.Exists || readRes.Content != soulBody {
		t.Fatalf("unexpected soul.read after write: %+v", readRes)
	}

	var listAfter SoulListResult
	if err := cli.Call(ctx, "soul.list", SoulListParams{SessionID: sid}, &listAfter); err != nil {
		t.Fatalf("soul.list after write: %v", err)
	}
	foundCoder := false
	for _, it := range listAfter.Items {
		if it.Name == "coder" {
			foundCoder = true
			if !it.Exists || !strings.Contains(it.Preview, "主程灵魂") {
				t.Fatalf("expected updated coder preview in soul.list, got %+v", it)
			}
		}
	}
	if !foundCoder {
		t.Fatalf("coder missing from soul.list after write")
	}

	// 4. Oversized CJK content (> 6 KiB MaxSoulBytes) is safely truncated on UTF-8 rune boundaries.
	oversized := strings.Repeat("中文角色灵魂测试规范", 400) // ~12 KiB
	var truncRes SoulWriteResult
	if err := cli.Call(ctx, "soul.write", SoulWriteParams{
		RepoRoot: repo,
		Target:   "coder",
		Content:  oversized,
	}, &truncRes); err != nil {
		t.Fatalf("soul.write oversized: %v", err)
	}
	if !truncRes.Truncated || truncRes.ByteSize > memory.MaxSoulBytes || truncRes.ByteSize <= 0 {
		t.Fatalf("expected truncated <= %d bytes, got %+v", memory.MaxSoulBytes, truncRes)
	}
	var readTrunc SoulReadResult
	if err := cli.Call(ctx, "soul.read", SoulReadParams{RepoRoot: repo, Target: "coder"}, &readTrunc); err != nil {
		t.Fatalf("soul.read truncated: %v", err)
	}
	if !utf8.ValidString(readTrunc.Content) || len(readTrunc.Content) != truncRes.ByteSize {
		t.Fatalf("truncated soul content must be valid UTF-8 and match byte_size=%d (got len=%d)", truncRes.ByteSize, len(readTrunc.Content))
	}

	// 5. Strict path traversal rejection on both soul.read and soul.write.
	badTargets := []string{
		"",
		".",
		"..",
		"../MEMORY",
		"../../etc/passwd",
		"sub/coder",
		`sub\coder`,
		".hidden",
		"coder.md",
		"bad name",
	}
	for _, bad := range badTargets {
		if err := cli.Call(ctx, "soul.read", SoulReadParams{RepoRoot: repo, Target: bad}, nil); err == nil || !strings.Contains(err.Error(), "BAD_PARAMS") {
			t.Fatalf("soul.read(%q) expected BAD_PARAMS error, got %v", bad, err)
		}
		if err := cli.Call(ctx, "soul.write", SoulWriteParams{RepoRoot: repo, Target: bad, Content: "pwned"}, nil); err == nil || !strings.Contains(err.Error(), "BAD_PARAMS") {
			t.Fatalf("soul.write(%q) expected BAD_PARAMS error, got %v", bad, err)
		}
	}
	// Verify MEMORY.md was NOT overwritten by ../MEMORY attempt.
	if _, err := os.Stat(memory.MemoryPath(repo)); err == nil {
		t.Fatalf("path traversal test should never touch .hive/MEMORY.md")
	}

	// 6. Verify session.archive with explicit empty memory_note auto-summarizes milestones into MEMORY.md.
	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: sid,
		Author:    "coord",
		Type:      "DECISION",
		Title:     "采用统一 SOUL 读写 RPC",
		Body:      "前后端共用 soul.list / soul.read / soul.write。",
		LockTo:    "keep",
	}, nil); err != nil {
		t.Fatalf("post milestone: %v", err)
	}
	var archRes map[string]any
	if err := cli.Call(ctx, "session.archive", map[string]any{
		"session_id":  sid,
		"memory_note": "",
	}, &archRes); err != nil {
		t.Fatalf("session.archive with empty memory_note: %v", err)
	}
	if archRes["memory_version"] == nil {
		t.Fatalf("expected memory_version returned when archiving with explicit memory_note key, got %+v", archRes)
	}
	var memAfter memory.MemoryDoc
	if err := cli.Call(ctx, "memory.read", MemoryReadParams{RepoRoot: repo}, &memAfter); err != nil {
		t.Fatalf("memory.read after archive: %v", err)
	}
	if !strings.Contains(memAfter.Content, "采用统一 SOUL 读写 RPC") {
		t.Fatalf("expected auto-summarized milestone in MEMORY.md, got:\n%s", memAfter.Content)
	}
}

func TestSessionCreateWithCustomRosterAndTemplateOverrides(t *testing.T) {
	ctx := context.Background()
	_, _, cli := startTestDaemon(t)
	repo := initGitRepoForDaemon(t)

	// 1. Preset template with overridden drivers/models on scout & builder (still seeds SOUL files).
	var resPreset store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:        "preset-override",
		RepoRoot:    repo,
		Mode:        "team",
		Governance:  "cooperative",
		Template:    "multirepo-cooperative",
		CoordDriver: "claude",
		CoordModel:  "claude-opus-4-6",
		HasRoster:   true,
		Members: []config.MemberTemplate{
			{Name: "scout", Role: "worker", Driver: "gemini", Model: "gemini-2.5-pro"},
			{Name: "builder", Role: "worker", Driver: "codex", Model: "gpt-5.4"},
		},
	}, &resPreset); err != nil {
		t.Fatalf("session.create preset override failed: %v", err)
	}
	byName := map[string]store.Member{}
	for _, m := range resPreset.Members {
		byName[m.Name] = m
	}
	if byName["coord"].Driver != "claude" || byName["coord"].Model != "claude-opus-4-6" {
		t.Fatalf("unexpected @coord: %+v", byName["coord"])
	}
	if byName["scout"].Driver != "gemini" || byName["scout"].Model != "gemini-2.5-pro" || byName["scout"].WorkspaceMode != "readonly" {
		t.Fatalf("unexpected @scout override (workspace should inherit template readonly): %+v", byName["scout"])
	}
	if byName["builder"].Driver != "codex" || byName["builder"].Model != "gpt-5.4" {
		t.Fatalf("unexpected @builder override: %+v", byName["builder"])
	}
	if memory.LoadMemberSoul(repo, "scout", "") == "" {
		t.Fatalf("expected template SOUL seeded for @scout")
	}

	// 2. Custom team roster with multiple custom roles (worker, verifier, monitor).
	var resCustom store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:        "custom-squad",
		RepoRoot:    repo,
		Mode:        "team",
		Governance:  "cooperative",
		CoordDriver: "agy",
		HasRoster:   true,
		Members: []config.MemberTemplate{
			{Name: "backend", Role: "worker", Driver: "codex", Model: "gpt-5.4"},
			{Name: "qa-lead", Role: "verifier", Driver: "claude", Model: "claude-sonnet-4-6"},
			{Name: "watch", Role: "monitor", Driver: "agy"},
		},
	}, &resCustom); err != nil {
		t.Fatalf("session.create custom roster failed: %v", err)
	}
	if len(resCustom.Members) != 4 {
		t.Fatalf("expected 4 members (@coord + 3 custom), got %d", len(resCustom.Members))
	}
	customMap := map[string]store.Member{}
	for _, m := range resCustom.Members {
		customMap[m.Name] = m
	}
	if customMap["qa-lead"].Role != "verifier" || customMap["qa-lead"].Model != "claude-sonnet-4-6" {
		t.Fatalf("unexpected custom @qa-lead: %+v", customMap["qa-lead"])
	}
	if customMap["watch"].Role != "monitor" || customMap["watch"].WorkspaceMode != "readonly" {
		t.Fatalf("expected monitor default readonly workspace: %+v", customMap["watch"])
	}

	// 3. Coord-only explicit empty roster (HasRoster=true, Members=nil).
	var resCoordOnly store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:        "coord-only",
		RepoRoot:    repo,
		Mode:        "team",
		Governance:  "cooperative",
		CoordDriver: "agy",
		HasRoster:   true,
		Members:     []config.MemberTemplate{},
	}, &resCoordOnly); err != nil {
		t.Fatalf("session.create coord-only failed: %v", err)
	}
	if len(resCoordOnly.Members) != 1 || resCoordOnly.Members[0].Name != "coord" {
		t.Fatalf("expected only @coord, got %+v", resCoordOnly.Members)
	}
}
