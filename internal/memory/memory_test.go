package memory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func TestMemoryReadMissingAndStrictOptimisticLocking(t *testing.T) {
	repo := t.TempDir()

	// Missing MEMORY.md returns Version=0, empty content, nil error.
	doc, err := ReadMemory(repo)
	if err != nil {
		t.Fatalf("ReadMemory on missing file: %v", err)
	}
	if doc.Version != 0 || doc.Content != "" || doc.ByteSize != 0 {
		t.Fatalf("unexpected initial doc: %+v", doc)
	}
	if doc.Path != MemoryPath(repo) {
		t.Fatalf("unexpected path: got %q want %q", doc.Path, MemoryPath(repo))
	}

	// Wrong expectedVersion=1 when file does not exist yet must fail with ErrMemoryVersionConflict.
	if _, err := WriteMemory(repo, "hello", 1); !errors.Is(err, ErrMemoryVersionConflict) {
		t.Fatalf("expected ErrMemoryVersionConflict for expectedVersion=1 on missing file, got %v", err)
	}

	// Create with expectedVersion=0 succeeds -> Version=1.
	doc1, err := WriteMemory(repo, "# 项目记忆\n\n第一版规范\n", 0)
	if err != nil {
		t.Fatalf("WriteMemory create failed: %v", err)
	}
	if doc1.Version != 1 {
		t.Fatalf("expected Version=1, got %d", doc1.Version)
	}
	rawDisk, err := os.ReadFile(MemoryPath(repo))
	if err != nil {
		t.Fatalf("read MEMORY.md: %v", err)
	}
	if !strings.HasPrefix(string(rawDisk), "<!-- hive-memory-version: 1 -->\n") {
		t.Fatalf("expected version header on first line, got %q", string(rawDisk))
	}

	// expectedVersion=0 when file already exists (v1) must fail with ErrMemoryVersionConflict.
	if _, err := WriteMemory(repo, "overwrite attempt", 0); !errors.Is(err, ErrMemoryVersionConflict) {
		t.Fatalf("expected ErrMemoryVersionConflict for expectedVersion=0 on existing v1, got %v", err)
	}

	// Update with expectedVersion=1 succeeds -> Version=2.
	doc2, err := WriteMemory(repo, "# 项目记忆\n\n第二版规范\n", 1)
	if err != nil {
		t.Fatalf("WriteMemory v1->v2 failed: %v", err)
	}
	if doc2.Version != 2 {
		t.Fatalf("expected Version=2, got %d", doc2.Version)
	}

	// Second write with stale expectedVersion=1 MUST fail with ErrMemoryVersionConflict.
	if _, err := WriteMemory(repo, "stale write", 1); !errors.Is(err, ErrMemoryVersionConflict) {
		t.Fatalf("expected ErrMemoryVersionConflict for second expectedVersion=1, got %v", err)
	}

	// Force overwrite with expectedVersion=-1 succeeds -> Version=3.
	doc3, err := WriteMemory(repo, "# 强制覆盖\n", -1)
	if err != nil {
		t.Fatalf("WriteMemory force (-1) failed: %v", err)
	}
	if doc3.Version != 3 || strings.TrimSpace(doc3.Content) != "# 强制覆盖" {
		t.Fatalf("unexpected doc3: %+v", doc3)
	}
}

func TestMemoryConcurrentOptimisticLockConflict(t *testing.T) {
	repo := t.TempDir()

	if _, err := WriteMemory(repo, "seed v1\n", 0); err != nil {
		t.Fatalf("seed write failed: %v", err)
	}

	const workers = 12
	start := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	successCount := 0
	conflictCount := 0
	var otherErr error

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			_, err := WriteMemory(repo, fmt.Sprintf("writer-%d update\n", idx), 1)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				successCount++
			case errors.Is(err, ErrMemoryVersionConflict):
				conflictCount++
			default:
				otherErr = err
			}
		}(i)
	}

	close(start)
	wg.Wait()

	if otherErr != nil {
		t.Fatalf("unexpected non-conflict error: %v", otherErr)
	}
	if successCount != 1 {
		t.Fatalf("expected exactly 1 writer to win expectedVersion=1 CAS, got %d successes", successCount)
	}
	if conflictCount != workers-1 {
		t.Fatalf("expected %d ErrMemoryVersionConflict errors, got %d", workers-1, conflictCount)
	}

	finalDoc, err := ReadMemory(repo)
	if err != nil {
		t.Fatalf("ReadMemory after concurrent writes: %v", err)
	}
	if finalDoc.Version != 2 {
		t.Fatalf("expected final Version=2, got %d", finalDoc.Version)
	}
}

func TestMemoryAppendRollingEvictionKeepsNewestAndValidUTF8(t *testing.T) {
	repo := t.TempDir()

	origNow := nowFunc
	nowFunc = func() time.Time { return time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { nowFunc = origNow })

	// Append 25 multi-byte Chinese + emoji entries (~1.2 KiB each => ~30 KiB total > 16 KiB cap).
	chunk := strings.Repeat("项目架构沉淀：多仓写锁与并发回放校验🔥中文条目内容。\n", 18)
	var lastDoc *MemoryDoc
	for i := 1; i <= 25; i++ {
		doc, err := AppendMemoryEntry(
			repo,
			fmt.Sprintf("hs_20261229_%02d", i),
			fmt.Sprintf("关键决策 #%02d", i),
			fmt.Sprintf("ENTRY_MARKER_%02d\n%s", i, chunk),
		)
		if err != nil {
			t.Fatalf("AppendMemoryEntry #%d failed: %v", i, err)
		}
		if doc.Version != i {
			t.Fatalf("entry #%d: expected Version=%d, got %d", i, i, doc.Version)
		}
		if doc.ByteSize > MaxMemoryBytes {
			t.Fatalf("entry #%d: ByteSize %d exceeded MaxMemoryBytes %d", i, doc.ByteSize, MaxMemoryBytes)
		}
		rawDisk, err := os.ReadFile(MemoryPath(repo))
		if err != nil {
			t.Fatalf("read disk after #%d: %v", i, err)
		}
		if len(rawDisk) > MaxMemoryBytes {
			t.Fatalf("entry #%d: on-disk file %d bytes exceeded %d bytes", i, len(rawDisk), MaxMemoryBytes)
		}
		if !utf8.Valid(rawDisk) {
			t.Fatalf("entry #%d: on-disk MEMORY.md contains invalid UTF-8", i)
		}
		lastDoc = doc
	}

	if strings.Contains(lastDoc.Content, "ENTRY_MARKER_01") || strings.Contains(lastDoc.Content, "ENTRY_MARKER_02") {
		t.Fatalf("expected oldest entries (#01, #02) to be evicted once MEMORY.md exceeded 16 KiB")
	}
	for _, want := range []string{
		"## [2026-12-29] 关键决策 #25 (hs_20261229_25)",
		"ENTRY_MARKER_25",
		"ENTRY_MARKER_24",
	} {
		if !strings.Contains(lastDoc.Content, want) {
			t.Fatalf("expected latest knowledge %q to be preserved intact", want)
		}
	}

	// Verify oversized unstructured WriteMemory (> 24 KiB CJK) also stays <= 16 KiB and valid UTF-8, preserving tail.
	bigText := "OLD_HEAD_SENTINEL\n" + strings.Repeat("中文长记忆正文测试数据🚀", 800) + "\nNEW_TAIL_SENTINEL\n"
	bigDoc, err := WriteMemory(repo, bigText, lastDoc.Version)
	if err != nil {
		t.Fatalf("WriteMemory oversized failed: %v", err)
	}
	if bigDoc.ByteSize > MaxMemoryBytes {
		t.Fatalf("oversized write exceeded cap: %d > %d", bigDoc.ByteSize, MaxMemoryBytes)
	}
	if !utf8.ValidString(bigDoc.Content) {
		t.Fatalf("oversized write produced invalid UTF-8")
	}
	if !strings.Contains(bigDoc.Content, "NEW_TAIL_SENTINEL") {
		t.Fatalf("expected tail content NEW_TAIL_SENTINEL to be retained")
	}

	// Verify concurrent AppendMemoryEntry under -race never corrupts file or loses increments.
	const appendWorkers = 8
	var wg sync.WaitGroup
	startVer := bigDoc.Version
	for i := 0; i < appendWorkers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if _, aerr := AppendMemoryEntry(repo, "hs_conc", fmt.Sprintf("并发追加 %d", idx), "并发安全验证内容"); aerr != nil {
				t.Errorf("concurrent AppendMemoryEntry %d: %v", idx, aerr)
			}
		}(i)
	}
	wg.Wait()

	afterConc, err := ReadMemory(repo)
	if err != nil {
		t.Fatalf("ReadMemory after concurrent appends: %v", err)
	}
	if afterConc.Version != startVer+appendWorkers {
		t.Fatalf("expected Version=%d after %d concurrent appends, got %d", startVer+appendWorkers, appendWorkers, afterConc.Version)
	}
	if afterConc.ByteSize > MaxMemoryBytes || !utf8.ValidString(afterConc.Content) {
		t.Fatalf("memory invariant broken after concurrent appends: size=%d validUTF8=%v", afterConc.ByteSize, utf8.ValidString(afterConc.Content))
	}
}

func TestBuiltinAndCustomTemplatesAndRoleSoulLoading(t *testing.T) {
	builtins := BuiltinTemplates()
	if len(builtins) != 4 {
		t.Fatalf("expected 4 builtin templates, got %d", len(builtins))
	}

	expectedModes := map[string]string{
		"fullstack-redblue":     "team",
		"multirepo-cooperative": "team",
		"writing-editorial":     "writing",
		"research-synthesis":    "research",
	}
	expectedRoles := map[string][]string{
		"fullstack-redblue":     {"coder", "verifier"},
		"multirepo-cooperative": {"scout", "builder"},
		"writing-editorial":     {"writer", "fact-checker", "humanizer"},
		"research-synthesis":    {"researcher-a", "researcher-b", "synthesizer"},
	}

	for _, tpl := range builtins {
		if err := tpl.Validate(); err != nil {
			t.Fatalf("builtin template %q failed Validate: %v", tpl.ID, err)
		}
		if wantMode, ok := expectedModes[tpl.ID]; !ok || tpl.Mode != wantMode {
			t.Fatalf("unexpected builtin template %q mode=%q want=%q", tpl.ID, tpl.Mode, wantMode)
		}
		wantRoleNames := expectedRoles[tpl.ID]
		if len(tpl.Roles) != len(wantRoleNames) {
			t.Fatalf("template %q role count mismatch: got %d want %d", tpl.ID, len(tpl.Roles), len(wantRoleNames))
		}
		for i, r := range tpl.Roles {
			if r.Name != wantRoleNames[i] {
				t.Fatalf("template %q role[%d] = %q, want %q", tpl.ID, i, r.Name, wantRoleNames[i])
			}
			if strings.TrimSpace(r.SoulPrompt) == "" {
				t.Fatalf("template %q role %q missing SoulPrompt", tpl.ID, r.Name)
			}
		}
		if len(tpl.ToMemberTemplates()) != len(tpl.Roles) {
			t.Fatalf("template %q ToMemberTemplates length mismatch", tpl.ID)
		}
	}

	// Custom TOML templates under <hiveHome>/templates/*.toml merge and override built-ins.
	hiveHome := t.TempDir()
	tplDir := TemplatesDir(hiveHome)
	if err := os.MkdirAll(tplDir, 0o755); err != nil {
		t.Fatal(err)
	}
	customTOML := `id = "security-audit"
name = "安全审计特种队"
description = "静态扫描与渗透复核"
mode = "team"
charter_rules = ["仅在隔离沙箱复现漏洞"]

[[roles]]
name = "auditor"
role = "verifier"
driver = "claude"
workspace = "worktree"
soul_prompt = "专注输入校验与权限隔离审计。"
`
	if err := os.WriteFile(filepath.Join(tplDir, "security-audit.toml"), []byte(customTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	overrideTOML := `id = "writing-editorial"
name = "定制编辑部"
description = "覆盖内置写作模板"
mode = "writing"

[[roles]]
name = "chief-writer"
role = "worker"
driver = "claude"
workspace = "inherit"
soul_prompt = "定制主笔风格。"
`
	if err := os.WriteFile(filepath.Join(tplDir, "writing-editorial.toml"), []byte(overrideTOML), 0o644); err != nil {
		t.Fatal(err)
	}

	merged, err := ListTemplates(hiveHome)
	if err != nil {
		t.Fatalf("ListTemplates failed: %v", err)
	}
	if len(merged) != 5 {
		t.Fatalf("expected 5 merged templates (4 builtin slots + 1 custom), got %d", len(merged))
	}

	customTpl, err := GetTemplate(hiveHome, "security-audit")
	if err != nil {
		t.Fatalf("GetTemplate security-audit: %v", err)
	}
	if customTpl.Builtin || len(customTpl.Roles) != 1 || customTpl.Roles[0].Name != "auditor" {
		t.Fatalf("unexpected custom template: %+v", customTpl)
	}

	overridden, err := GetTemplate(hiveHome, "writing-editorial")
	if err != nil {
		t.Fatalf("GetTemplate writing-editorial: %v", err)
	}
	if overridden.Builtin || overridden.Name != "定制编辑部" || len(overridden.Roles) != 1 {
		t.Fatalf("expected writing-editorial to be overridden by custom TOML, got %+v", overridden)
	}

	if _, err := GetTemplate(hiveHome, "does-not-exist"); !errors.Is(err, ErrTemplateNotFound) {
		t.Fatalf("expected ErrTemplateNotFound, got %v", err)
	}

	// Test WriteRoleSoulIfMissing & LoadMemberSoul priority (<member>.md -> <role>.md) + 6 KiB truncation.
	repo := t.TempDir()
	if err := WriteRoleSoulIfMissing(repo, "verifier", "默认审校角色灵魂"); err != nil {
		t.Fatalf("WriteRoleSoulIfMissing role fallback: %v", err)
	}
	// Member file missing -> falls back to <role>.md
	if got := LoadMemberSoul(repo, "fact-checker", "verifier"); got != "默认审校角色灵魂" {
		t.Fatalf("expected fallback to verifier.md, got %q", got)
	}

	// Member-specific SOUL takes precedence over role fallback.
	if err := WriteRoleSoulIfMissing(repo, "fact-checker", "专属事实核查官灵魂"); err != nil {
		t.Fatalf("WriteRoleSoulIfMissing member: %v", err)
	}
	if got := LoadMemberSoul(repo, "fact-checker", "verifier"); got != "专属事实核查官灵魂" {
		t.Fatalf("expected member-specific soul, got %q", got)
	}

	// Existing SOUL file must NEVER be overwritten by WriteRoleSoulIfMissing.
	if err := WriteRoleSoulIfMissing(repo, "fact-checker", "试图覆盖已有灵魂"); err != nil {
		t.Fatalf("WriteRoleSoulIfMissing existing: %v", err)
	}
	if got := LoadMemberSoul(repo, "fact-checker", "verifier"); got != "专属事实核查官灵魂" {
		t.Fatalf("WriteRoleSoulIfMissing overwrote existing soul: got %q", got)
	}

	// Path traversal must be rejected.
	if err := WriteRoleSoulIfMissing(repo, "../escape", "evil"); err == nil {
		t.Fatalf("expected error for path traversal member name")
	}

	// Oversized SOUL (> 6 KiB multibyte CJK) is safely truncated <= MaxSoulBytes with valid UTF-8.
	hugeSoul := strings.Repeat("角色灵魂约束：严谨验证每个边界条件🚀\n", 400) // > 18 KiB
	if err := WriteRoleSoulIfMissing(repo, "huge-role", hugeSoul); err != nil {
		t.Fatalf("WriteRoleSoulIfMissing huge: %v", err)
	}
	loadedHuge := LoadMemberSoul(repo, "huge-role", "worker")
	if len(loadedHuge) > MaxSoulBytes {
		t.Fatalf("LoadMemberSoul exceeded 6 KiB cap: got %d > %d", len(loadedHuge), MaxSoulBytes)
	}
	if !utf8.ValidString(loadedHuge) {
		t.Fatalf("LoadMemberSoul returned invalid UTF-8")
	}
}
