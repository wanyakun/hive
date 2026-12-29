package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/wanyakun/hive/internal/memory"
)

func TestMemoryAndTemplatesCLICommands(t *testing.T) {
	// Isolate HIVE_HOME so tests never talk to a host daemon or touch ~/.hive.
	hiveHome := t.TempDir()
	t.Setenv("HIVE_HOME", hiveHome)
	t.Setenv("HIVE_SESSION_ID", "")

	origJSON := flagJSON
	origSession := flagSession
	t.Cleanup(func() {
		flagJSON = origJSON
		flagSession = origSession
	})
	flagSession = ""

	repo := t.TempDir()

	// 1. hive templates --json
	flagJSON = true
	var tplBuf bytes.Buffer
	tplCmd := newTemplatesCmd()
	tplCmd.SetOut(&tplBuf)
	tplCmd.SetArgs([]string{})
	if err := tplCmd.Execute(); err != nil {
		t.Fatalf("hive templates --json failed: %v", err)
	}
	var list []memory.TeamTemplate
	if err := json.Unmarshal(tplBuf.Bytes(), &list); err != nil {
		t.Fatalf("unmarshal templates json: %v\nraw=%s", err, tplBuf.String())
	}
	if len(list) != 4 {
		t.Fatalf("expected 4 built-in templates, got %d", len(list))
	}

	// 2. hive templates writing-editorial (human-readable detail)
	flagJSON = false
	var detailBuf bytes.Buffer
	detailCmd := newTemplatesCmd()
	detailCmd.SetOut(&detailBuf)
	detailCmd.SetArgs([]string{"writing-editorial"})
	if err := detailCmd.Execute(); err != nil {
		t.Fatalf("hive templates writing-editorial failed: %v", err)
	}
	for _, want := range []string{"writing-editorial", "@writer", "@fact-checker", "@humanizer"} {
		if !strings.Contains(detailBuf.String(), want) {
			t.Fatalf("expected %q in template detail output:\n%s", want, detailBuf.String())
		}
	}

	// 3. hive memory show --repo <repo> --json (empty v0)
	flagJSON = true
	var showBuf bytes.Buffer
	memCmd := newMemoryCmd()
	memCmd.SetOut(&showBuf)
	memCmd.SetArgs([]string{"show", "--repo", repo})
	if err := memCmd.Execute(); err != nil {
		t.Fatalf("hive memory show failed: %v", err)
	}
	var doc memory.MemoryDoc
	if err := json.Unmarshal(showBuf.Bytes(), &doc); err != nil {
		t.Fatalf("unmarshal show json: %v", err)
	}
	if doc.Version != 0 {
		t.Fatalf("expected Version=0, got %d", doc.Version)
	}

	// 4. hive memory add --repo <repo> --title "..." --summary "..." --json -> v1
	var addBuf bytes.Buffer
	addCmd := newMemoryCmd()
	addCmd.SetOut(&addBuf)
	addCmd.SetArgs([]string{"add", "--repo", repo, "--title", "发版红线", "--summary", "必须全量单测绿灯"})
	if err := addCmd.Execute(); err != nil {
		t.Fatalf("hive memory add failed: %v", err)
	}
	var added memory.MemoryDoc
	if err := json.Unmarshal(addBuf.Bytes(), &added); err != nil {
		t.Fatalf("unmarshal add json: %v", err)
	}
	if added.Version != 1 || !strings.Contains(added.Content, "必须全量单测绿灯") {
		t.Fatalf("unexpected added memory doc: %+v", added)
	}

	// 5. hive memory set with stale --expected-version 0 must fail; with --expected-version 1 succeeds -> v2.
	failSetCmd := newMemoryCmd()
	failSetCmd.SilenceUsage = true
	failSetCmd.SilenceErrors = true
	failSetCmd.SetArgs([]string{"set", "--repo", repo, "--content", "stale", "--expected-version", "0"})
	if err := failSetCmd.Execute(); err == nil {
		t.Fatalf("expected version conflict error on stale --expected-version 0")
	}

	var setBuf bytes.Buffer
	okSetCmd := newMemoryCmd()
	okSetCmd.SetOut(&setBuf)
	okSetCmd.SetArgs([]string{"set", "--repo", repo, "--content", "# 手动沉淀\n已校准\n", "--expected-version", "1"})
	if err := okSetCmd.Execute(); err != nil {
		t.Fatalf("hive memory set expected-version=1 failed: %v", err)
	}
	var updated memory.MemoryDoc
	if err := json.Unmarshal(setBuf.Bytes(), &updated); err != nil {
		t.Fatalf("unmarshal set json: %v", err)
	}
	if updated.Version != 2 || !strings.Contains(updated.Content, "已校准") {
		t.Fatalf("unexpected updated memory doc: %+v", updated)
	}

	// 6. hive memory set --force succeeds regardless of version -> v3.
	var forceBuf bytes.Buffer
	forceCmd := newMemoryCmd()
	forceCmd.SetOut(&forceBuf)
	forceCmd.SetArgs([]string{"set", "--repo", repo, "--content", "# 强制更新\n", "--force"})
	if err := forceCmd.Execute(); err != nil {
		t.Fatalf("hive memory set --force failed: %v", err)
	}
	var forced memory.MemoryDoc
	if err := json.Unmarshal(forceBuf.Bytes(), &forced); err != nil {
		t.Fatalf("unmarshal force json: %v", err)
	}
	if forced.Version != 3 {
		t.Fatalf("expected Version=3 after --force, got %d", forced.Version)
	}
}
