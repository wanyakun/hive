package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/driver"
	"github.com/wanyakun/hive/internal/store"
)

func TestWorkerSpawnAfter400PostsAlignsCursorAndLaunchesAgyWithoutArgMax(t *testing.T) {
	shortDir, err := os.MkdirTemp("/tmp", "hive-argmax-test-*")
	if err != nil {
		t.Fatalf("MkdirTemp /tmp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shortDir) })

	paths := config.HomePathsFromRoot(shortDir)
	st, err := store.Open(paths.DBPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	argsOut := filepath.Join(t.TempDir(), "whale_scout_args.txt")
	fakeAgyBin := filepath.Join(t.TempDir(), "fake-agy-spawn")
	script := "#!/usr/bin/env bash\nset -euo pipefail\n" +
		`printf '%s\n' "$@" > "` + argsOut + `"` + "\n" +
		`echo '{"type":"system","conversation_id":"conv-whale-scout-1"}'` + "\n" +
		`echo '{"type":"result","text":"已收到 #401 出生任务并开始执行"}'` + "\n"
	if err := os.WriteFile(fakeAgyBin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake agy script: %v", err)
	}

	srv := NewServer(paths, st)
	srv.SetDrivers(map[string]driver.Driver{
		"agy":   &driver.AgyDriver{BinPath: fakeAgyBin},
		"codex": driver.NewCodexDriver(),
	})
	srv.SetAutoDispatch(true)
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	t.Cleanup(srv.Stop)

	cli := NewClient(paths)
	ctx := context.Background()
	repo := initGitRepoForDaemon(t)

	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:        "argmax-400-e2e",
		RepoRoot:    repo,
		CoordDriver: "agy",
		Empty:       true,
	}, &created); err != nil {
		t.Fatalf("session.create: %v", err)
	}
	sid := created.Session.ID

	// Seed 400 historical posts (> 1 KiB each, > 400 KiB total) silently into the session.
	histPosts := make([]store.BoardPost, 0, 400)
	pad := strings.Repeat("H", 1100)
	baseTS := time.Now().Unix() - 1000
	for seq := 1; seq <= 400; seq++ {
		histPosts = append(histPosts, store.BoardPost{
			SessionID:   sid,
			Seq:         seq,
			Author:      "coord",
			Mentions:    []string{"human"},
			Type:        "TELEMETRY",
			Title:       fmt.Sprintf("Historical post #%d", seq),
			Body:        fmt.Sprintf("HISTORY_MARKER_%04d\n%s", seq, pad),
			Verdict:     "IN_PROGRESS",
			ReviewRound: 1,
			CreatedAt:   baseTS + int64(seq),
		})
	}
	var imp ImportCollabResult
	if err := cli.Call(ctx, "session.import_collab", ImportCollabParams{
		SessionID: sid,
		Posts:     histPosts,
	}, &imp); err != nil {
		t.Fatalf("session.import_collab 400 posts: %v", err)
	}
	if imp.ImportedPosts != 400 || imp.LatestSeq != 400 {
		t.Fatalf("expected 400 imported posts (latest=400), got %+v", imp)
	}

	// Spawn a brand new `agy` worker @whale-scout on top of the 400-post history.
	var spawnRes SpawnWorkerResult
	if err := cli.Call(ctx, "worker.spawn", SpawnWorkerParams{
		SessionID:     sid,
		Actor:         "coord",
		Name:          "whale-scout",
		Role:          "worker",
		Driver:        "agy",
		WorkspaceMode: "worktree",
		Brief:         "SPAWN_BRIEF_401_TARGET: 执行 V6 鲸鱼行为分析并回报结论。",
	}, &spawnRes); err != nil {
		t.Fatalf("worker.spawn whale-scout: %v", err)
	}

	// 1. Verify initial cursor aligned to board head 400 and birth BRIEF post is #401.
	if spawnRes.Member.LastReadSeq != 400 {
		t.Fatalf("expected spawned member LastReadSeq=400, got %d", spawnRes.Member.LastReadSeq)
	}
	if spawnRes.Post.Seq != 401 || spawnRes.Post.Type != "BRIEF" {
		t.Fatalf("expected birth BRIEF post #401, got %+v", spawnRes.Post)
	}

	// 2. Wait for Scheduler to launch fake `agy` headlessly and finish turn cleanly.
	deadline := time.Now().Add(8 * time.Second)
	var finalMember *store.Member
	for time.Now().Before(deadline) {
		var stNow store.SessionStatus
		if err := cli.Call(ctx, "session.status", SessionIDParams{SessionID: sid}, &stNow); err == nil {
			for i := range stNow.Members {
				if stNow.Members[i].Name == "whale-scout" {
					m := stNow.Members[i]
					if m.State == "failed" {
						t.Fatalf("whale-scout fell into failed state: %+v", m)
					}
					if m.NativeSessionID == "conv-whale-scout-1" && m.State == "waiting" && m.LastReadSeq == 401 {
						finalMember = &m
						goto turnDone
					}
				}
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for whale-scout headless turn to complete cleanly")

turnDone:
	if finalMember == nil || finalMember.State != "waiting" {
		t.Fatalf("expected whale-scout waiting cleanly, got %+v", finalMember)
	}

	// 3. Verify NO SYSTEM_ALERT posts were created (zero turn error / ARG_MAX failure).
	var recentPosts []store.BoardPost
	if err := cli.Call(ctx, "board.read", ReadParams{
		SessionID: sid,
		SinceSeq:  400,
		FullBody:  true,
	}, &recentPosts); err != nil {
		t.Fatalf("board.read since 400: %v", err)
	}
	for _, p := range recentPosts {
		if p.Type == "SYSTEM_ALERT" {
			t.Fatalf("unexpected SYSTEM_ALERT after worker.spawn: #%d %s\n%s", p.Seq, p.Title, p.Body)
		}
	}

	// 4. Verify fake `agy` received ONLY the #401 birth BRIEF post and NONE of #1..#400!
	rawArgs, err := os.ReadFile(argsOut)
	if err != nil {
		t.Fatalf("read fake agy args: %v", err)
	}
	argsText := string(rawArgs)
	for _, want := range []string{"## #401 [BRIEF]", "SPAWN_BRIEF_401_TARGET"} {
		if !strings.Contains(argsText, want) {
			t.Fatalf("expected %q in fake agy prompt, got:\n%s", want, argsText)
		}
	}
	for _, forbidden := range []string{"HISTORY_MARKER_0001", "HISTORY_MARKER_0200", "HISTORY_MARKER_0400", "## #400 "} {
		if strings.Contains(argsText, forbidden) {
			t.Fatalf("forbidden historical content %q leaked into spawned worker first turn prompt", forbidden)
		}
	}
}
