package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wanyakun/hive/internal/store"
)

// ExportBoardMarkdown writes a read-only Markdown archive snapshot of a single Hive Session's board
// to <archivesDir>/<session_id>/BOARD.md atomically.
func ExportBoardMarkdown(ctx context.Context, archivesDir string, st *store.Store, sessionID string) error {
	sess, err := st.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	posts, err := st.ReadPosts(ctx, store.ReadPostsInput{
		SessionID: sessionID,
		SinceSeq:  0,
		FullBody:  true,
	})
	if err != nil {
		return err
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# Hive Session Board — %s (`%s`)\n\n", sess.Name, sess.ID)
	fmt.Fprintf(&b, "- **Repo**: `%s`\n", sess.RepoRoot)
	fmt.Fprintf(&b, "- **Status**: `%s` | **Phase**: `%s` | **Verdict**: `%s`\n", sess.Status, sess.Phase, sess.Verdict)
	fmt.Fprintf(&b, "- **Exported At**: `%s`\n", time.Now().Format(time.RFC3339))

	for _, p := range posts {
		mentionStr := "@all"
		if len(p.Mentions) > 0 {
			parts := make([]string, len(p.Mentions))
			for i, m := range p.Mentions {
				parts[i] = "@" + m
			}
			mentionStr = strings.Join(parts, ", ")
		}
		fmt.Fprintf(&b, "\n---\n\n## #%d [%s] %s\n\n", p.Seq, p.Type, p.Title)
		fmt.Fprintf(
			&b,
			"- **时间**: `%s` | **发帖人**: `@%s` | **点名**: %s | **写锁**: `%s` | **判定**: `%s`",
			time.Unix(p.CreatedAt, 0).Format(time.RFC3339),
			p.Author, mentionStr, p.LockAfter, p.Verdict,
		)
		if p.CommitSHA != "" {
			fmt.Fprintf(&b, " | **Commit**: `%s`", p.CommitSHA)
		}
		b.WriteString("\n\n")
		if p.Body != "" {
			b.WriteString(p.Body)
			b.WriteString("\n")
		}
	}

	dir := filepath.Join(archivesDir, sessionID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	dst := filepath.Join(dir, "BOARD.md")
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}
