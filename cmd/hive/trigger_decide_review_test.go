package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/daemon"
	"github.com/wanyakun/hive/internal/store"
)

func TestTriggerDecideAndReviewDiffCommandShapes(t *testing.T) {
	triggerCmd := newTriggerCmd()
	if triggerCmd == nil {
		t.Fatalf("expected non-nil trigger command")
	}

	waitCmd, _, err := triggerCmd.Find([]string{"wait"})
	if err != nil {
		t.Fatalf("find trigger wait: %v", err)
	}
	for _, f := range []string{"cmd", "interval", "timeout", "wake", "prompt", "name"} {
		if waitCmd.Flags().Lookup(f) == nil {
			t.Fatalf("expected --%s flag on hive trigger wait", f)
		}
	}

	cronCmd, _, err := triggerCmd.Find([]string{"cron"})
	if err != nil {
		t.Fatalf("find trigger cron: %v", err)
	}
	for _, f := range []string{"expr", "wake", "prompt", "max-runs", "timeout", "name"} {
		if cronCmd.Flags().Lookup(f) == nil {
			t.Fatalf("expected --%s flag on hive trigger cron", f)
		}
	}

	lsCmd, _, err := triggerCmd.Find([]string{"ls"})
	if err != nil {
		t.Fatalf("find trigger ls: %v", err)
	}
	for _, f := range []string{"status", "all"} {
		if lsCmd.Flags().Lookup(f) == nil {
			t.Fatalf("expected --%s flag on hive trigger ls", f)
		}
	}

	cancelCmd, _, err := triggerCmd.Find([]string{"cancel"})
	if err != nil {
		t.Fatalf("find trigger cancel: %v", err)
	}
	if cancelCmd.Name() != "cancel" {
		t.Fatalf("unexpected cancel cmd name: %s", cancelCmd.Name())
	}

	decideCmd := newDecideCmd()
	for _, f := range []string{"comment", "from"} {
		if decideCmd.Flags().Lookup(f) == nil {
			t.Fatalf("expected --%s flag on hive decide", f)
		}
	}

	reviewDiffCmd := newReviewDiffCmd()
	for _, f := range []string{"to", "comment", "lock-to", "lock-repo", "title", "from", "verdict"} {
		if reviewDiffCmd.Flags().Lookup(f) == nil {
			t.Fatalf("expected --%s flag on hive review-diff", f)
		}
	}
}

func TestParseDiffCommentSpecAndMarkdownFormatting(t *testing.T) {
	c1, err := parseDiffCommentSpec("internal/foo.go:42:请处理空指针: 边界检查")
	if err != nil {
		t.Fatalf("parseDiffCommentSpec unix path: %v", err)
	}
	if c1.FilePath != "internal/foo.go" || c1.LineNo != 42 || c1.Comment != "请处理空指针: 边界检查" {
		t.Fatalf("unexpected parsed comment 1: %+v", c1)
	}

	cWin, err := parseDiffCommentSpec(`C:\repo\main.go:108:修复锁顺序`)
	if err != nil {
		t.Fatalf("parseDiffCommentSpec windows path: %v", err)
	}
	if cWin.FilePath != `C:\repo\main.go` || cWin.LineNo != 108 || cWin.Comment != "修复锁顺序" {
		t.Fatalf("unexpected parsed windows comment: %+v", cWin)
	}

	for _, bad := range []string{"", "file.go", "file.go:42", "file.go:abc:msg", "file.go:0:msg", ":10:msg", "file.go:10:"} {
		if _, err := parseDiffCommentSpec(bad); err == nil {
			t.Fatalf("expected error for invalid diff comment spec %q", bad)
		}
	}

	md := formatDiffReviewCommentsMarkdown([]diffReviewComment{
		{FilePath: "b.go", LineNo: 20, Comment: "第二条"},
		{FilePath: "a.go", LineNo: 5, Comment: "首个文件"},
		{FilePath: "b.go", LineNo: 10, Comment: "第一条"},
	})
	idxA := strings.Index(md, "### `a.go`")
	idxB := strings.Index(md, "### `b.go`")
	idxB10 := strings.Index(md, "`b.go:10`: 第一条")
	idxB20 := strings.Index(md, "`b.go:20`: 第二条")
	if idxA < 0 || idxB < 0 || idxA > idxB || idxB10 < 0 || idxB20 < 0 || idxB10 > idxB20 {
		t.Fatalf("expected grouped and line-sorted markdown, got:\n%s", md)
	}
}

func TestDecideAndReviewDiffCLIEndToEndAgainstDaemon(t *testing.T) {
	shortHome, err := os.MkdirTemp("/tmp", "hive-cli-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shortHome) })
	t.Setenv("HIVE_HOME", shortHome)

	paths := config.HomePathsFromRoot(shortHome)
	st, err := store.Open(paths.DBPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	srv := daemon.NewServer(paths, st)
	srv.SetAutoDispatch(false)
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	t.Cleanup(srv.Stop)

	repoDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	cli := daemon.NewClient(paths)
	ctx := context.Background()
	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", daemon.CreateSessionParams{
		Name:     "cli-e2e",
		RepoRoot: repoDir,
		Empty:    true,
	}, &created); err != nil {
		t.Fatalf("session.create: %v", err)
	}
	sid := created.Session.ID

	if err := cli.Call(ctx, "worker.add", daemon.AddWorkerParams{
		SessionID:     sid,
		Name:          "worker1",
		Role:          "worker",
		Driver:        "codex",
		WorkspaceMode: "readonly",
	}, nil); err != nil {
		t.Fatalf("worker.add: %v", err)
	}

	var qRes daemon.PostResult
	if err := cli.Call(ctx, "board.post", daemon.PostParams{
		SessionID: sid,
		Author:    "worker1",
		Mentions:  []string{"human"},
		Type:      "QUESTION",
		Title:     "确认接口版本",
		Ask:       "使用 v1 还是 v2？",
		Options: []store.DecisionOption{
			{ID: "v1", Label: "保持 v1"},
			{ID: "v2", Label: "升级 v2", Recommended: true},
		},
	}, &qRes); err != nil {
		t.Fatalf("post decision card: %v", err)
	}

	prevSession := flagSession
	prevJSON := flagJSON
	flagSession = sid
	flagJSON = false
	t.Cleanup(func() {
		flagSession = prevSession
		flagJSON = prevJSON
	})

	// 1. Run `hive decide #1 2 --comment "按推荐走 v2"`.
	decideCmd := newDecideCmd()
	decideCmd.SetContext(ctx)
	decideCmd.SetArgs([]string{"#1", "2", "--comment", "按推荐走 v2"})
	if err := decideCmd.Execute(); err != nil {
		t.Fatalf("decideCmd.Execute: %v", err)
	}

	qAfter, err := st.GetPost(ctx, sid, 1)
	if err != nil {
		t.Fatal(err)
	}
	if qAfter.AnsweredOption != "v2" || qAfter.AnsweredBySeq != 2 {
		t.Fatalf("expected post #1 answered as v2 by #2, got %+v", qAfter)
	}

	// 2. Run `hive review-diff --to worker1 --comment "file.go:42:请处理空指针" --lock-to worker1`.
	reviewCmd := newReviewDiffCmd()
	reviewCmd.SetContext(ctx)
	reviewCmd.SetArgs([]string{
		"--to", "worker1",
		"--comment", "file.go:42:请处理空指针",
		"--comment", "file.go:10:检查入参",
		"--lock-to", "worker1",
	})
	if err := reviewCmd.Execute(); err != nil {
		t.Fatalf("reviewCmd.Execute: %v", err)
	}

	posts, err := st.ReadPosts(ctx, store.ReadPostsInput{SessionID: sid, SinceSeq: 0, FullBody: true})
	if err != nil {
		t.Fatal(err)
	}
	last := posts[len(posts)-1]
	if last.Type != "REVIEW" || last.Verdict != "CHANGES_REQUESTED" || last.LockAfter != "worker1" {
		t.Fatalf("unexpected review-diff post: %+v", last)
	}
	if !strings.Contains(last.Body, "`file.go:10`: 检查入参") || !strings.Contains(last.Body, "`file.go:42`: 请处理空指针") {
		t.Fatalf("unexpected review-diff body:\n%s", last.Body)
	}
}
