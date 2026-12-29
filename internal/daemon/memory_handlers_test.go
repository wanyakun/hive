package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	if len(templates) != 4 {
		t.Fatalf("expected 4 templates, got %d", len(templates))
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
