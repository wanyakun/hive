package main

import "testing"

func TestNewRootCmdBuildsWithoutFlagConflicts(t *testing.T) {
	root := newRootCmd()
	if root == nil {
		t.Fatalf("expected non-nil root command")
	}
	want := []string{
		"cockpit", "desktop", "worker", "daemon",
		"memory", "templates", "trigger", "decide", "review-diff", "serve", "peer",
		"_cockpit-left", "_cockpit-center", "_cockpit-right",
	}
	for _, name := range want {
		found := false
		for _, c := range root.Commands() {
			if c.Name() == name {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected subcommand %q to be registered", name)
		}
	}

	// Verify --workspace flag is wired on all 3 hidden cockpit pane commands.
	for _, paneCmdName := range []string{"_cockpit-left", "_cockpit-center", "_cockpit-right"} {
		for _, c := range root.Commands() {
			if c.Name() == paneCmdName {
				if c.Flags().Lookup("workspace") == nil {
					t.Fatalf("expected --workspace flag on %s", paneCmdName)
				}
			}
		}
	}

	// Verify Wave-1 extended CLI flags on post, lock, worker add, and new.
	postCmd, _, err := root.Find([]string{"post"})
	if err != nil {
		t.Fatalf("find post cmd: %v", err)
	}
	for _, f := range []string{"lock-repo", "commits", "silent", "ask", "option", "complete-thread"} {
		if postCmd.Flags().Lookup(f) == nil {
			t.Fatalf("expected --%s flag on hive post", f)
		}
	}

	lockCmd, _, err := root.Find([]string{"lock"})
	if err != nil {
		t.Fatalf("find lock cmd: %v", err)
	}
	if lockCmd.Flags().Lookup("repo") == nil {
		t.Fatalf("expected --repo flag on hive lock")
	}

	workerAddCmd, _, err := root.Find([]string{"worker", "add"})
	if err != nil {
		t.Fatalf("find worker add cmd: %v", err)
	}
	for _, f := range []string{"primary-repo", "peer"} {
		if workerAddCmd.Flags().Lookup(f) == nil {
			t.Fatalf("expected --%s flag on hive worker add", f)
		}
	}

	newCmd, _, err := root.Find([]string{"new"})
	if err != nil {
		t.Fatalf("find new cmd: %v", err)
	}
	for _, f := range []string{"mode", "template"} {
		if newCmd.Flags().Lookup(f) == nil {
			t.Fatalf("expected --%s flag on hive new", f)
		}
	}

	archiveCmd, _, err := root.Find([]string{"archive"})
	if err != nil {
		t.Fatalf("find archive cmd: %v", err)
	}
	if archiveCmd.Flags().Lookup("remember") == nil {
		t.Fatalf("expected --remember flag on hive archive")
	}
}

func TestParseCommitsAndDecisionOptionFlags(t *testing.T) {
	cm, err := parseCommitsFlag([]string{"api-py=abc123,ios=def456"})
	if err != nil || cm["api-py"] != "abc123" || cm["ios"] != "def456" {
		t.Fatalf("parseCommitsFlag kv failed: %+v err=%v", cm, err)
	}
	cmJSON, err := parseCommitsFlag([]string{`{"web":"789abc"}`})
	if err != nil || cmJSON["web"] != "789abc" {
		t.Fatalf("parseCommitsFlag json failed: %+v err=%v", cmJSON, err)
	}
	if _, err := parseCommitsFlag([]string{"invalid-no-equals"}); err == nil {
		t.Fatalf("expected error on invalid --commits format")
	}

	opts := parseDecisionOptionsFlag([]string{"*a:方案A:推荐使用", "b:方案B", "仅标签"})
	if len(opts) != 3 {
		t.Fatalf("expected 3 parsed options, got %+v", opts)
	}
	if !opts[0].Recommended || opts[0].ID != "a" || opts[0].Label != "方案A" || opts[0].Description != "推荐使用" {
		t.Fatalf("unexpected option 0: %+v", opts[0])
	}
	if opts[1].Recommended || opts[1].ID != "b" || opts[1].Label != "方案B" {
		t.Fatalf("unexpected option 1: %+v", opts[1])
	}
	if opts[2].ID != "3" || opts[2].Label != "仅标签" {
		t.Fatalf("unexpected option 2: %+v", opts[2])
	}
}
