package driver

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/store"
)

func TestBuildTurnPromptBounds400LongPostsAndPreservesLatest(t *testing.T) {
	// Case 1: 400 long posts (~2.5 KiB each, plus a 16 KiB oversized #400 body with multibyte Chinese + emoji).
	posts := make([]store.BoardPost, 0, 400)
	chunkCN := strings.Repeat("多字节中文测试数据🔥数据行\n", 80) // ~2.8 KiB
	for seq := 1; seq <= 400; seq++ {
		body := fmt.Sprintf("POST_MARKER_%04d\n%s", seq, chunkCN)
		if seq == 400 {
			body = fmt.Sprintf("LATEST_POST_400_START\n%s\nLATEST_POST_400_END", strings.Repeat("超长正文测试中文内容🚀", 600)) // > 18 KiB
		}
		posts = append(posts, store.BoardPost{
			SessionID:   "hs_argmax_1",
			Seq:         seq,
			Author:      "coord",
			Mentions:    []string{"whale-scout"},
			Type:        "TELEMETRY",
			Title:       fmt.Sprintf("历史汇报 #%d", seq),
			Body:        body,
			Verdict:     "IN_PROGRESS",
			LockAfter:   "agy",
			ReviewRound: 1,
		})
	}

	prompt := BuildTurnPrompt(PromptInput{
		Session: store.Session{
			ID:      "hs_argmax_1",
			Name:    "long-session",
			Phase:   "MODEL_RND_5M_V6",
			Verdict: "IN_PROGRESS",
		},
		Member: store.Member{
			Name:          "whale-scout",
			Role:          "worker",
			Driver:        "agy",
			WorkspaceMode: "worktree",
		},
		Lease:        store.WriteLease{OwnerMember: "agy"},
		WorkDir:      "/tmp/wt",
		CharterRules: []string{"全程简体中文"},
		UnreadPosts:  posts,
		ReviewRound:  1,
		Gates:        config.DefaultConfig().Gates,
	})

	if len(prompt) > MaxTurnPromptBytes {
		t.Fatalf("BuildTurnPrompt exceeded MaxTurnPromptBytes: got %d > %d", len(prompt), MaxTurnPromptBytes)
	}
	if !utf8.ValidString(prompt) {
		t.Fatalf("BuildTurnPrompt produced invalid UTF-8 after truncation")
	}
	for _, want := range []string{
		"历史未读已自动折叠",
		"hive_read(",
		"## #400 [TELEMETRY]",
		"历史汇报 #400",
		"LATEST_POST_400_START",
		"正文已截断",
		"full_body=true",
		"查阅 #400",
		"请基于以上增量完成本轮职责",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("expected %q in bounded prompt (len=%d)", want, len(prompt))
		}
	}
	if strings.Contains(prompt, "POST_MARKER_0001") {
		t.Fatalf("expected oldest post #1 to be folded out of prompt")
	}

	// Case 2: 400 medium posts (~1 KiB each) -> folds #1..#380 (380 posts) and keeps latest 20 (#381..#400).
	medPosts := make([]store.BoardPost, 0, 400)
	medBody := strings.Repeat("abcdefghij0123456789", 50) // 1000 bytes
	for seq := 1; seq <= 400; seq++ {
		medPosts = append(medPosts, store.BoardPost{
			SessionID: "hs_argmax_2",
			Seq:       seq,
			Author:    "agy",
			Type:      "TELEMETRY",
			Title:     fmt.Sprintf("中长帖 #%d", seq),
			Body:      fmt.Sprintf("MED_%04d %s", seq, medBody),
		})
	}
	medPrompt := BuildTurnPrompt(PromptInput{
		Session:     store.Session{ID: "hs_argmax_2", Name: "med-session", Phase: "DEV"},
		Member:      store.Member{Name: "scout", Role: "worker", Driver: "agy", WorkspaceMode: "worktree"},
		UnreadPosts: medPosts,
	})
	if len(medPrompt) > MaxTurnPromptBytes {
		t.Fatalf("medium prompt exceeded cap: %d > %d", len(medPrompt), MaxTurnPromptBytes)
	}
	for _, want := range []string{"#1..#380", "较早的 380 条", "最新 20 条", "## #381 ", "## #400 "} {
		if !strings.Contains(medPrompt, want) {
			t.Fatalf("expected %q in 400-post window prompt", want)
		}
	}
	if strings.Contains(medPrompt, "## #380 ") {
		t.Fatalf("expected #380 to be folded when keeping latest 20 posts")
	}
}

func TestAgyDriverRunTurnSpillsOversizedPromptToTempFileAndCleansUp(t *testing.T) {
	tmpDir := t.TempDir()
	argsOut := filepath.Join(tmpDir, "args.txt")
	capturedOut := filepath.Join(tmpDir, "captured_prompt.md")
	tmpPathOut := filepath.Join(tmpDir, "tmp_path.txt")
	modeOut := filepath.Join(tmpDir, "tmp_mode.txt")

	fakeBin := writeFakeScript(t, "fake-agy-argmax", `
printf '%s\n' "$@" > "`+argsOut+`"
PROMPT_ARG=""
for a in "$@"; do
  case "$a" in
    --print=*) PROMPT_ARG="${a#--print=}" ;;
  esac
done
TMP_PATH="$(printf '%s' "$PROMPT_ARG" | grep -oE '/[^[:space:]"'\''`+"`"+`]*hive-agy-prompt-[^[:space:]"'\''`+"`"+`]*\.md' | head -n 1)"
if [ -z "$TMP_PATH" ] || [ ! -f "$TMP_PATH" ]; then
  echo "missing temp prompt file in arg: $PROMPT_ARG" >&2
  exit 2
fi
printf '%s' "$TMP_PATH" > "`+tmpPathOut+`"
stat -f '%Lp' "$TMP_PATH" > "`+modeOut+`" 2>/dev/null || stat -c '%a' "$TMP_PATH" > "`+modeOut+`"
cp "$TMP_PATH" "`+capturedOut+`"
echo '{"type":"system","conversation_id":"conv-argmax-512k"}'
echo '{"type":"result","text":"已完整读取超长任务文件并完成执行"}'
`)

	// Build a 512 KiB prompt (well above macOS 256 KiB ARG_MAX).
	const targetSize = 512 * 1024
	prefix := "BEGIN_512K_SENTINEL\n"
	suffix := "\nEND_512K_SENTINEL"
	fillerLen := targetSize - len(prefix) - len(suffix)
	oversizedPrompt := prefix + strings.Repeat("X", fillerLen) + suffix
	if len(oversizedPrompt) != targetSize {
		t.Fatalf("unexpected prompt length %d", len(oversizedPrompt))
	}

	d := &AgyDriver{BinPath: fakeBin}
	res, err := d.RunTurn(context.Background(), TurnRequest{
		SessionID: "hs_512k",
		WorkDir:   tmpDir,
		TurnID:    "trn_512k",
		Member: store.Member{
			Name:          "whale-scout",
			Role:          "worker",
			Driver:        "agy",
			WorkspaceMode: "worktree",
		},
		Prompt: oversizedPrompt,
	}, TurnHooks{})
	if err != nil {
		t.Fatalf("RunTurn with 512 KiB prompt failed (must never hit ARG_MAX): %v", err)
	}
	if res.NativeSessionID != "conv-argmax-512k" {
		t.Fatalf("unexpected native session id: %+v", res)
	}

	// Verify CLI `--print=...` arg stays tiny (< 1 KiB).
	rawArgs, err := os.ReadFile(argsOut)
	if err != nil {
		t.Fatalf("read argsOut: %v", err)
	}
	var printArg string
	for _, line := range strings.Split(string(rawArgs), "\n") {
		if strings.HasPrefix(line, "--print=") {
			printArg = strings.TrimPrefix(line, "--print=")
		}
	}
	if printArg == "" || len(printArg) >= 1024 {
		t.Fatalf("expected short guidance prompt < 1 KiB, got len=%d: %q", len(printArg), printArg)
	}

	// Verify temp file had 0600 permissions and carried the exact 512 KiB payload byte-for-byte.
	modeBytes, _ := os.ReadFile(modeOut)
	if strings.TrimSpace(string(modeBytes)) != "600" {
		t.Fatalf("expected temp prompt file mode 600, got %q", strings.TrimSpace(string(modeBytes)))
	}
	captured, err := os.ReadFile(capturedOut)
	if err != nil {
		t.Fatalf("read capturedOut: %v", err)
	}
	if string(captured) != oversizedPrompt {
		t.Fatalf("captured temp file content mismatch: got %d bytes, want %d bytes", len(captured), len(oversizedPrompt))
	}

	// Verify temp file is automatically cleaned up after RunTurn returns.
	tmpPathBytes, err := os.ReadFile(tmpPathOut)
	if err != nil {
		t.Fatalf("read tmpPathOut: %v", err)
	}
	tmpPath := strings.TrimSpace(string(tmpPathBytes))
	if tmpPath == "" {
		t.Fatal("expected non-empty temp prompt path")
	}
	if _, statErr := os.Stat(tmpPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected temp prompt file %s to be deleted on RunTurn return, statErr=%v", tmpPath, statErr)
	}
}
