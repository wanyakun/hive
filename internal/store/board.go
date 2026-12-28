package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const MaxTruncatedBodyRunes = 4000

var validPostTypes = map[string]bool{
	"BRIEF":        true,
	"PATCH":        true,
	"REVIEW":       true,
	"TELEMETRY":    true,
	"DECISION":     true,
	"QUESTION":     true,
	"HUMAN_STEER":  true,
	"SYSTEM_ALERT": true,
}

type CreatePostInput struct {
	SessionID          string
	Author             string
	Mentions           []string
	Type               string
	Title              string
	Body               string
	LockTo             string // "", "keep", or target member name
	Phase              string
	Verdict            string
	CommitSHA          string
	EnforceLockHandoff bool
}

type ReadPostsInput struct {
	SessionID string
	Agent     string
	SinceSeq  int // < 0 means use agent's last_read_seq
	Limit     int
	MarkRead  bool
	FullBody  bool
}

// CreatePost appends an atomic board post strictly scoped to SessionID (seq starts at 1 per session)
// and enforces lock ownership & handoff governance rules.
func (s *Store) CreatePost(ctx context.Context, in CreatePostInput) (*BoardPost, *WriteLease, error) {
	in.Type = strings.ToUpper(strings.TrimSpace(in.Type))
	if !validPostTypes[in.Type] {
		return nil, nil, fmt.Errorf("invalid post type %q", in.Type)
	}
	in.Author = strings.TrimSpace(strings.TrimPrefix(in.Author, "@"))
	if in.Author == "" {
		return nil, nil, fmt.Errorf("post author is required")
	}
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" {
		return nil, nil, fmt.Errorf("post title is required")
	}

	// Normalize mentions list.
	var mentions []string
	seenM := map[string]bool{}
	for _, raw := range in.Mentions {
		m := strings.TrimSpace(strings.TrimPrefix(raw, "@"))
		if m == "" || m == "none" {
			continue
		}
		if !seenM[m] {
			seenM[m] = true
			mentions = append(mentions, m)
		}
	}

	nowUnix := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	// Verify session exists and load all session members.
	var curPhase, curVerdict string
	if err := tx.QueryRowContext(
		ctx,
		`SELECT phase, verdict FROM hive_sessions WHERE id = ?`,
		in.SessionID,
	).Scan(&curPhase, &curVerdict); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil, ErrSessionNotFound
		}
		return nil, nil, err
	}

	memberRoles := map[string]string{}
	rows, err := tx.QueryContext(ctx, `SELECT name, role FROM members WHERE session_id = ?`, in.SessionID)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var n, r string
		if err := rows.Scan(&n, &r); err != nil {
			rows.Close()
			return nil, nil, err
		}
		memberRoles[n] = r
	}
	rows.Close()

	// Validate author (either registered member or "human" / "system").
	authorRole := memberRoles[in.Author]
	if authorRole == "" && in.Author != "human" && in.Author != "system" {
		return nil, nil, fmt.Errorf("%w: author %q", ErrMemberNotFound, in.Author)
	}
	// Validate mentions belong to this session (or special "human").
	for _, m := range mentions {
		if m == "human" {
			continue
		}
		if _, ok := memberRoles[m]; !ok {
			return nil, nil, fmt.Errorf("%w: mention target %q not in session %s", ErrMemberNotFound, m, in.SessionID)
		}
	}

	// Load current write lease.
	var lease WriteLease
	var usesMain int
	if err := tx.QueryRowContext(
		ctx,
		`SELECT session_id, repo_root, uses_main_tree, owner_member, holder_pid, status, updated_at
		 FROM write_leases WHERE session_id = ?`,
		in.SessionID,
	).Scan(&lease.SessionID, &lease.RepoRoot, &usesMain, &lease.OwnerMember, &lease.HolderPID, &lease.Status, &lease.UpdatedAt); err != nil {
		return nil, nil, fmt.Errorf("read write_lease: %w", err)
	}
	lease.UsesMainTree = usesMain == 1

	// Resolve requested lock transfer with hard governance checks.
	reqLock := strings.TrimSpace(strings.TrimPrefix(in.LockTo, "@"))
	if reqLock == "" {
		reqLock = "keep"
	}
	newOwner := lease.OwnerMember
	if reqLock != "keep" {
		if authorRole == "monitor" {
			return nil, nil, fmt.Errorf("%w: @%s 为只读哨兵角色，严禁变更写锁（请保持 --lock-to keep）", ErrLockViolation, in.Author)
		}
		targetRole, ok := memberRoles[reqLock]
		if !ok {
			return nil, nil, fmt.Errorf("%w: 写锁目标 %q 不存在于当前 Hive Session", ErrLockViolation, reqLock)
		}
		if targetRole != "worker" && targetRole != "verifier" {
			return nil, nil, fmt.Errorf("%w: 严禁将代码写锁移交给 %s 角色 (@%s)", ErrLockViolation, targetRole, reqLock)
		}
		if reqLock != lease.OwnerMember {
			canChange := in.Author == "human" || authorRole == "coordinator" || in.Author == lease.OwnerMember || lease.OwnerMember == ""
			if !canChange {
				return nil, nil, fmt.Errorf("%w: 当前写锁归 @%s 持有，@%s 无权将其改为 @%s", ErrLockViolation, lease.OwnerMember, in.Author, reqLock)
			}
		}
		newOwner = reqLock
	}

	// Enforce mandatory lock handoff when dev peer (worker/verifier) mentions another dev peer on PATCH or CHANGES_REQUESTED.
	if in.EnforceLockHandoff && (authorRole == "worker" || authorRole == "verifier") {
		var mentionedPeers []string
		for _, m := range mentions {
			r := memberRoles[m]
			if m != in.Author && (r == "worker" || r == "verifier") {
				mentionedPeers = append(mentionedPeers, m)
			}
		}
		if len(mentionedPeers) > 0 {
			verdictUpper := strings.ToUpper(strings.TrimSpace(in.Verdict))
			if in.Type == "PATCH" && !containsString(mentionedPeers, newOwner) {
				return nil, nil, fmt.Errorf(
					"%w: @%s 发布 PATCH 并点名交审对象 %v 时，必须同步移交写锁（请指定 --lock-to %s）",
					ErrLockViolation, in.Author, mentionedPeers, mentionedPeers[0],
				)
			}
			if in.Type == "REVIEW" && verdictUpper == "CHANGES_REQUESTED" && !containsString(mentionedPeers, newOwner) {
				return nil, nil, fmt.Errorf(
					"%w: @%s 发布 REVIEW (CHANGES_REQUESTED) 并点名 %v 时，必须归还写锁（请指定 --lock-to %s）",
					ErrLockViolation, in.Author, mentionedPeers, mentionedPeers[0],
				)
			}
		}
	}

	// Compute per-session monotonic seq & review_round.
	var maxSeq int
	var lastRound int
	if err := tx.QueryRowContext(
		ctx,
		`SELECT COALESCE(MAX(seq), 0), COALESCE(MAX(review_round), 1) FROM board_posts WHERE session_id = ?`,
		in.SessionID,
	).Scan(&maxSeq, &lastRound); err != nil {
		return nil, nil, err
	}
	nextSeq := maxSeq + 1
	nextRound := lastRound
	if in.Type == "REVIEW" && strings.ToUpper(strings.TrimSpace(in.Verdict)) == "CHANGES_REQUESTED" {
		nextRound++
	}

	mentionsBytes, err := json.Marshal(mentions)
	if err != nil {
		return nil, nil, err
	}
	verdict := strings.TrimSpace(in.Verdict)
	if verdict == "" {
		verdict = curVerdict
	}
	phase := strings.TrimSpace(in.Phase)
	if phase == "" {
		phase = curPhase
	}

	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO board_posts (
			session_id, seq, author, mentions_json, type, title, body,
			verdict, commit_sha, lock_after, review_round, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.SessionID, nextSeq, in.Author, string(mentionsBytes), in.Type,
		in.Title, strings.TrimSpace(in.Body), verdict, strings.TrimSpace(in.CommitSHA),
		newOwner, nextRound, nowUnix,
	); err != nil {
		return nil, nil, fmt.Errorf("insert board_post: %w", err)
	}

	// Advance author's last_read_seq & heartbeat if registered member.
	if authorRole != "" {
		if _, err := tx.ExecContext(
			ctx,
			`UPDATE members SET last_read_seq = ?, last_heartbeat_at = ? WHERE session_id = ? AND name = ?`,
			nextSeq, nowUnix, in.SessionID, in.Author,
		); err != nil {
			return nil, nil, err
		}
	}

	// Persist write_lease update.
	if newOwner != lease.OwnerMember {
		if _, err := tx.ExecContext(
			ctx,
			`UPDATE write_leases SET owner_member = ?, holder_pid = 0, status = 'active', updated_at = ? WHERE session_id = ?`,
			newOwner, nowUnix, in.SessionID,
		); err != nil {
			return nil, nil, err
		}
		lease.OwnerMember = newOwner
		lease.HolderPID = 0
		lease.Status = "active"
		lease.UpdatedAt = nowUnix
	}

	// Update hive_sessions metadata.
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE hive_sessions SET phase = ?, verdict = ?, updated_at = ? WHERE id = ?`,
		phase, verdict, nowUnix, in.SessionID,
	); err != nil {
		return nil, nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}

	post := &BoardPost{
		SessionID:   in.SessionID,
		Seq:         nextSeq,
		Author:      in.Author,
		Mentions:    mentions,
		Type:        in.Type,
		Title:       in.Title,
		Body:        strings.TrimSpace(in.Body),
		Verdict:     verdict,
		CommitSHA:   strings.TrimSpace(in.CommitSHA),
		LockAfter:   newOwner,
		ReviewRound: nextRound,
		CreatedAt:   nowUnix,
	}
	return post, &lease, nil
}

// ReadPosts incrementally reads posts for SessionID after SinceSeq (or agent's last_read_seq).
func (s *Store) ReadPosts(ctx context.Context, in ReadPostsInput) ([]BoardPost, error) {
	if in.MarkRead && strings.TrimSpace(in.Agent) == "" {
		return nil, fmt.Errorf("--mark-read requires --agent")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	since := in.SinceSeq
	if since < 0 {
		if in.Agent != "" {
			var lastRead int
			err := tx.QueryRowContext(
				ctx,
				`SELECT last_read_seq FROM members WHERE session_id = ? AND name = ?`,
				in.SessionID, in.Agent,
			).Scan(&lastRead)
			if err == sql.ErrNoRows {
				return nil, fmt.Errorf("%w: %s", ErrMemberNotFound, in.Agent)
			}
			if err != nil {
				return nil, err
			}
			since = lastRead
		} else {
			since = 0
		}
	}

	rows, err := tx.QueryContext(ctx, `
SELECT session_id, seq, author, mentions_json, type, title, body, verdict, commit_sha, lock_after, review_round, created_at
FROM board_posts
WHERE session_id = ? AND seq > ?
ORDER BY seq ASC`, in.SessionID, since)
	if err != nil {
		return nil, err
	}

	var posts []BoardPost
	for rows.Next() {
		var p BoardPost
		var mentionsRaw string
		if err := rows.Scan(
			&p.SessionID, &p.Seq, &p.Author, &mentionsRaw, &p.Type,
			&p.Title, &p.Body, &p.Verdict, &p.CommitSHA, &p.LockAfter, &p.ReviewRound, &p.CreatedAt,
		); err != nil {
			rows.Close()
			return nil, err
		}
		_ = json.Unmarshal([]byte(mentionsRaw), &p.Mentions)
		if !in.FullBody {
			p.Body = truncateRunes(p.Body, MaxTruncatedBodyRunes)
		}
		posts = append(posts, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if in.Limit > 0 && len(posts) > in.Limit {
		posts = posts[len(posts)-in.Limit:]
	}

	if in.MarkRead && in.Agent != "" {
		var maxSeq int
		if err := tx.QueryRowContext(
			ctx,
			`SELECT COALESCE(MAX(seq), 0) FROM board_posts WHERE session_id = ?`,
			in.SessionID,
		).Scan(&maxSeq); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(
			ctx,
			`UPDATE members SET last_read_seq = ?, last_heartbeat_at = ? WHERE session_id = ? AND name = ?`,
			maxSeq, time.Now().Unix(), in.SessionID, in.Agent,
		); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return posts, nil
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "\n... (truncated; pass --full to inspect complete body)"
}

func containsString(list []string, target string) bool {
	for _, v := range list {
		if v == target {
			return true
		}
	}
	return false
}
