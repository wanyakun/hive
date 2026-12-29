package daemon

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/wanyakun/hive/internal/store"
)

// CoordWaker handles reverse wakeups for native interactive @coord sessions.
// - For agy @coord: UDS `board.wait` is already woken immediately via eventHub.Publish.
// - For codex @coord: pushes a sanitized constant template via `codex queue --thread ... --resume`.
type CoordWaker struct {
	CodexBin string
	OnWake   func(sessionID, nativeID, msg string) // optional test hook
}

func NewCoordWaker() *CoordWaker {
	return &CoordWaker{}
}

func (w *CoordWaker) resolveCodexBin() string {
	if strings.TrimSpace(w.CodexBin) != "" {
		return w.CodexBin
	}
	if envBin := strings.TrimSpace(os.Getenv("HIVE_CODEX_BIN")); envBin != "" {
		return envBin
	}
	return "codex"
}

// WakeIfNeeded checks whether post qualifies as a @coord milestone and triggers the codex queue channel if applicable.
func (w *CoordWaker) WakeIfNeeded(ctx context.Context, sess *store.Session, coord *store.Member, post *store.BoardPost) {
	if w == nil || sess == nil || coord == nil || post == nil || post.Silent {
		return
	}
	if matchSinglePostForWake(coord, *post, false) == "" {
		return
	}
	if coord.Driver != "codex" || strings.TrimSpace(coord.NativeSessionID) == "" {
		return
	}

	// Strictly sanitized constant template: never interpolate untrusted post title/body!
	safeMsg := fmt.Sprintf("[HIVE %s] 收到里程碑事件 #%d (%s)，请调用 hive_read 审阅并向用户汇报。",
		sess.ID, post.Seq, post.Type)

	if w.OnWake != nil {
		w.OnWake(sess.ID, coord.NativeSessionID, safeMsg)
	}

	bin := w.resolveCodexBin()
	repoRoot := sess.RepoRoot
	threadID := coord.NativeSessionID
	go func() {
		cmdCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		args := []string{"queue", "--thread", threadID, "--message", safeMsg, "--resume"}
		if repoRoot != "" {
			args = append(args, "-C", repoRoot)
		}
		cmd := exec.CommandContext(cmdCtx, bin, args...)
		_ = cmd.Run()
	}()
}
