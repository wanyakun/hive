package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// ImportSnapshotInput holds historical session metadata, write lock, plan, and board posts
// imported silently into an existing Hive Session without triggering headless worker wakes.
type ImportSnapshotInput struct {
	SessionID     string
	Rename        string
	Phase         string
	Verdict       string
	LockOwner     string
	Plan          *PlanSpec
	Posts         []BoardPost
	MemberCursors map[string]int
}

type ImportSnapshotResult struct {
	Session       Session
	Lease         WriteLease
	ImportedPosts int
	LatestSeq     int
}

// ImportSessionSnapshot atomically imports historical board posts, phase/verdict, plan,
// write lease owner, and member read cursors into an existing Hive Session.
func (s *Store) ImportSessionSnapshot(ctx context.Context, in ImportSnapshotInput) (*ImportSnapshotResult, error) {
	nowUnix := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var repoRoot, curName, curPhase, curVerdict, curPlan string
	if err := tx.QueryRowContext(
		ctx,
		`SELECT repo_root, name, phase, verdict, plan_json FROM hive_sessions WHERE id = ?`,
		in.SessionID,
	).Scan(&repoRoot, &curName, &curPhase, &curVerdict, &curPlan); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrSessionNotFound
		}
		return nil, err
	}

	nextName := curName
	if rn := strings.TrimSpace(in.Rename); rn != "" && rn != curName {
		var dupID string
		derr := tx.QueryRowContext(
			ctx,
			`SELECT id FROM hive_sessions WHERE repo_root = ? AND name = ? AND status = 'active' AND id != ? LIMIT 1`,
			repoRoot, rn, in.SessionID,
		).Scan(&dupID)
		if derr == nil && dupID != "" {
			return nil, fmt.Errorf("同仓库已存在活跃会话 %q (%s)，无法重命名", rn, dupID)
		}
		if derr != nil && derr != sql.ErrNoRows {
			return nil, derr
		}
		nextName = rn
	}

	nextPhase := curPhase
	if p := strings.TrimSpace(in.Phase); p != "" {
		nextPhase = p
	}
	nextVerdict := curVerdict
	if v := strings.TrimSpace(in.Verdict); v != "" {
		nextVerdict = v
	}
	nextPlan := curPlan
	if in.Plan != nil {
		if b, err := json.Marshal(in.Plan); err == nil {
			nextPlan = string(b)
		}
	}

	importedCount := 0
	maxSeq := 0
	for _, p := range in.Posts {
		if p.Seq <= 0 {
			continue
		}
		postType := strings.ToUpper(strings.TrimSpace(p.Type))
		if !validPostTypes[postType] {
			postType = "BRIEF"
		}
		author := strings.TrimSpace(strings.TrimPrefix(p.Author, "@"))
		if author == "" {
			author = "system"
		}
		title := strings.TrimSpace(p.Title)
		if title == "" {
			title = fmt.Sprintf("#%d [%s]", p.Seq, postType)
		}
		mentions := p.Mentions
		if mentions == nil {
			mentions = []string{}
		}
		mentionsBytes, err := json.Marshal(mentions)
		if err != nil {
			return nil, err
		}
		round := p.ReviewRound
		if round <= 0 {
			round = 1
		}
		createdAt := p.CreatedAt
		if createdAt <= 0 {
			createdAt = nowUnix
		}
		if _, err := tx.ExecContext(
			ctx,
			`INSERT OR REPLACE INTO board_posts (
				session_id, seq, author, mentions_json, type, title, body,
				verdict, commit_sha, lock_after, review_round, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			in.SessionID, p.Seq, author, string(mentionsBytes), postType, title, strings.TrimSpace(p.Body),
			strings.TrimSpace(p.Verdict), strings.TrimSpace(p.CommitSHA),
			strings.TrimSpace(strings.TrimPrefix(p.LockAfter, "@")), round, createdAt,
		); err != nil {
			return nil, fmt.Errorf("import board_post #%d: %w", p.Seq, err)
		}
		importedCount++
		if p.Seq > maxSeq {
			maxSeq = p.Seq
		}
	}

	// Update write_leases owner and main-tree flag based on adopted members.
	var inheritCnt int
	_ = tx.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM members WHERE session_id = ? AND workspace_mode = 'inherit' AND state != 'killed'`,
		in.SessionID,
	).Scan(&inheritCnt)
	usesMain := 0
	if inheritCnt > 0 {
		usesMain = 1
	}

	lockOwner := strings.TrimSpace(strings.TrimPrefix(in.LockOwner, "@"))
	if lockOwner != "" {
		var role string
		rerr := tx.QueryRowContext(
			ctx,
			`SELECT role FROM members WHERE session_id = ? AND name = ?`,
			in.SessionID, lockOwner,
		).Scan(&role)
		if rerr != nil || (role != "worker" && role != "verifier") {
			lockOwner = ""
		}
	}
	if lockOwner != "" {
		if _, err := tx.ExecContext(
			ctx,
			`UPDATE write_leases SET owner_member = ?, uses_main_tree = ?, holder_pid = 0, status = 'active', updated_at = ? WHERE session_id = ? AND repo_root = ?`,
			lockOwner, usesMain, nowUnix, in.SessionID, repoRoot,
		); err != nil {
			return nil, err
		}
	} else {
		if _, err := tx.ExecContext(
			ctx,
			`UPDATE write_leases SET uses_main_tree = ?, updated_at = ? WHERE session_id = ? AND repo_root = ?`,
			usesMain, nowUnix, in.SessionID, repoRoot,
		); err != nil {
			return nil, err
		}
	}

	for name, seq := range in.MemberCursors {
		clean := strings.TrimSpace(strings.TrimPrefix(name, "@"))
		if clean == "" || seq < 0 {
			continue
		}
		_, _ = tx.ExecContext(
			ctx,
			`UPDATE members SET last_read_seq = ?, last_heartbeat_at = ? WHERE session_id = ? AND name = ?`,
			seq, nowUnix, in.SessionID, clean,
		)
	}

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE hive_sessions SET name = ?, phase = ?, verdict = ?, plan_json = ?, updated_at = ? WHERE id = ?`,
		nextName, nextPhase, nextVerdict, nextPlan, nowUnix, in.SessionID,
	); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	sess, err := s.GetSession(ctx, in.SessionID)
	if err != nil {
		return nil, err
	}
	lease, err := s.GetLease(ctx, in.SessionID)
	if err != nil {
		return nil, err
	}
	return &ImportSnapshotResult{
		Session:       *sess,
		Lease:         *lease,
		ImportedPosts: importedCount,
		LatestSeq:     sess.LatestSeq,
	}, nil
}
