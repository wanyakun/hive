package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/wanyakun/hive/internal/config"
)

type AddMemberInput struct {
	SessionID          string
	Name               string
	Role               string
	Driver             string
	Model              string
	WorkspaceMode      string
	CreatedBy          string
	MaxTotalMembers    int
	TTLExpiresAt       *int64
	InitialLastReadSeq *int
	PrimaryRepo        string
	RemotePeer         string
	Lifecycle          string
	ScopePath          string
}

func insertMemberTx(ctx context.Context, tx *sql.Tx, m Member) error {
	var nativeID any
	if strings.TrimSpace(m.NativeSessionID) != "" {
		nativeID = m.NativeSessionID
	}
	lifecycle := strings.ToLower(strings.TrimSpace(m.Lifecycle))
	if lifecycle == "" {
		lifecycle = "persistent"
	}
	_, err := tx.ExecContext(
		ctx,
		`INSERT INTO members (
			session_id, name, role, driver, model, native_session_id, checkin_token,
			workspace_mode, worktree_path, branch_name, state, state_reason,
			last_read_seq, active_turn_id, active_turn_pid, created_by, ttl_expires_at,
			last_heartbeat_at, created_at, primary_repo, remote_peer, lifecycle, scope_path
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.SessionID, m.Name, m.Role, m.Driver, m.Model, nativeID, m.CheckinToken,
		m.WorkspaceMode, m.WorktreePath, m.BranchName, m.State, m.StateReason,
		m.LastReadSeq, m.ActiveTurnID, m.ActiveTurnPID, m.CreatedBy, m.TTLExpiresAt,
		m.LastHeartbeatAt, m.CreatedAt, strings.TrimSpace(m.PrimaryRepo), strings.TrimSpace(m.RemotePeer),
		lifecycle, strings.TrimSpace(m.ScopePath),
	)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") || strings.Contains(err.Error(), "PRIMARY KEY") {
			return fmt.Errorf("%w: %s", ErrMemberExists, m.Name)
		}
		return fmt.Errorf("insert member %s: %w", m.Name, err)
	}
	return nil
}

// AddMember adds a new role member strictly scoped to sessionID.
// Enforces member count limit and cross-session repo_root main working tree exclusivity.
func (s *Store) AddMember(ctx context.Context, in AddMemberInput) (*Member, error) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || in.Name == "coord" || in.Name == "human" || in.Name == "all" {
		return nil, fmt.Errorf("invalid member name %q", in.Name)
	}
	if err := config.ValidateRole(in.Role); err != nil {
		return nil, err
	}
	if in.Role == "coordinator" {
		return nil, fmt.Errorf("cannot add a second coordinator to a hive session")
	}
	if err := config.ValidateDriver(in.Driver); err != nil {
		return nil, err
	}
	if err := config.ValidateWorkspace(in.WorkspaceMode); err != nil {
		return nil, err
	}
	if err := config.ValidateLifecycle(in.Lifecycle); err != nil {
		return nil, err
	}
	if in.CreatedBy == "" {
		in.CreatedBy = "human"
	}

	nowUnix := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var repoRoot, status, subReposRaw, sessGov string
	if err := tx.QueryRowContext(
		ctx,
		`SELECT repo_root, status, COALESCE(sub_repos_json, '[]'), COALESCE(governance, '') FROM hive_sessions WHERE id = ?`,
		in.SessionID,
	).Scan(&repoRoot, &status, &subReposRaw, &sessGov); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrSessionNotFound
		}
		return nil, err
	}
	if status != "active" {
		return nil, fmt.Errorf("hive session %s is %s; cannot add member", in.SessionID, status)
	}
	var subRepos []SubRepoSpec
	if strings.TrimSpace(subReposRaw) != "" && subReposRaw != "[]" {
		_ = json.Unmarshal([]byte(subReposRaw), &subRepos)
	}

	if in.MaxTotalMembers > 0 {
		var count int
		if err := tx.QueryRowContext(
			ctx,
			`SELECT COUNT(*) FROM members WHERE session_id = ? AND state NOT IN ('killed', 'retired')`,
			in.SessionID,
		).Scan(&count); err != nil {
			return nil, err
		}
		if count >= in.MaxTotalMembers {
			return nil, fmt.Errorf("%w (%d/%d)", ErrLimitExceeded, count, in.MaxTotalMembers)
		}
	}

	var curUsesMain int
	var curOwner string
	if err := tx.QueryRowContext(
		ctx,
		`SELECT uses_main_tree, owner_member FROM write_leases WHERE session_id = ? AND repo_root = ?`,
		in.SessionID, repoRoot,
	).Scan(&curUsesMain, &curOwner); err != nil {
		return nil, fmt.Errorf("read write_lease: %w", err)
	}

	if in.WorkspaceMode == "inherit" && curUsesMain == 0 {
		var otherSID string
		err := tx.QueryRowContext(
			ctx,
			`SELECT session_id FROM write_leases WHERE repo_root = ? AND uses_main_tree = 1 AND status != 'released' AND session_id != ? LIMIT 1`,
			repoRoot, in.SessionID,
		).Scan(&otherSID)
		if err == nil && otherSID != "" {
			return nil, fmt.Errorf("%w: 主目录正由会话 %s 占用，请改用 --workspace worktree", ErrMainTreeOccupied, otherSID)
		}
		if err != nil && err != sql.ErrNoRows {
			return nil, err
		}
		if _, err := tx.ExecContext(
			ctx,
			`UPDATE write_leases SET uses_main_tree = 1, updated_at = ? WHERE session_id = ? AND repo_root = ?`,
			nowUnix, in.SessionID, repoRoot,
		); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrMainTreeOccupied, err)
		}
	}

	var latestSeq int
	if err := tx.QueryRowContext(
		ctx,
		`SELECT COALESCE(MAX(seq), 0) FROM board_posts WHERE session_id = ?`,
		in.SessionID,
	).Scan(&latestSeq); err != nil {
		return nil, err
	}
	lastReadSeq := latestSeq
	if in.InitialLastReadSeq != nil {
		lastReadSeq = *in.InitialLastReadSeq
		if lastReadSeq < 0 {
			lastReadSeq = 0
		}
	}

	primaryRepo := strings.TrimSpace(in.PrimaryRepo)
	remotePeer := strings.TrimSpace(in.RemotePeer)
	lifecycle := strings.ToLower(strings.TrimSpace(in.Lifecycle))
	if lifecycle == "" {
		lifecycle = "persistent"
	}
	// Hard domain invariant: ONLY ephemeral burst workers carry an auto-reap TTL.
	// Persistent workers and coordinators never expire automatically.
	var effectiveTTL *int64
	if lifecycle == "ephemeral" && in.Role != "coordinator" {
		effectiveTTL = in.TTLExpiresAt
	}
	scopePath := strings.TrimSpace(in.ScopePath)
	if in.WorkspaceMode == "scoped_dir" && scopePath == "" {
		scopePath = filepath.ToSlash(filepath.Join(".hive", "workspaces", in.SessionID, in.Name))
	}
	var resolvedScopeDir string
	if scopePath != "" {
		baseRoot := repoRoot
		if primaryRepo != "" {
			if pr, matched := resolveRepoTarget(repoRoot, subRepos, primaryRepo); matched && pr != "" {
				baseRoot = pr
			}
		}
		var serr error
		resolvedScopeDir, serr = ResolveScopePath(baseRoot, scopePath)
		if serr != nil {
			return nil, serr
		}
	}

	m := Member{
		SessionID:       in.SessionID,
		Name:            in.Name,
		Role:            in.Role,
		Driver:          in.Driver,
		Model:           in.Model,
		WorkspaceMode:   in.WorkspaceMode,
		State:           "waiting",
		LastReadSeq:     lastReadSeq,
		CreatedBy:       in.CreatedBy,
		TTLExpiresAt:    effectiveTTL,
		LastHeartbeatAt: nowUnix,
		CreatedAt:       nowUnix,
		PrimaryRepo:     primaryRepo,
		RemotePeer:      remotePeer,
		Lifecycle:       lifecycle,
		ScopePath:       scopePath,
	}
	if err := insertMemberTx(ctx, tx, m); err != nil {
		return nil, err
	}

	// Auto-initialize write lease ownership when adding a non-readonly worker/verifier:
	// - If ScopePath (scoped_dir) is specified, enforce hierarchical conflict check and claim its scope lease.
	// - Else if PrimaryRepo is specified, resolve its sub-repo lease row and claim it if unowned.
	// - Otherwise fall back to claiming the primary repo lease if unowned.
	if (in.Role == "worker" || in.Role == "verifier") && in.WorkspaceMode != "readonly" && strings.ToLower(strings.TrimSpace(sessGov)) != "open" {
		if resolvedScopeDir != "" {
			if err := checkHierarchicalScopeConflictTx(ctx, tx, in.SessionID, repoRoot, subRepos, resolvedScopeDir, in.Name); err != nil {
				return nil, err
			}
			var subOwner string
			serr := tx.QueryRowContext(
				ctx,
				`SELECT owner_member FROM write_leases WHERE session_id = ? AND repo_root = ?`,
				in.SessionID, resolvedScopeDir,
			).Scan(&subOwner)
			if serr == sql.ErrNoRows {
				if _, ierr := tx.ExecContext(
					ctx,
					`INSERT INTO write_leases (session_id, repo_root, uses_main_tree, owner_member, holder_pid, status, updated_at)
					 VALUES (?, ?, 0, ?, 0, 'active', ?)`,
					in.SessionID, resolvedScopeDir, in.Name, nowUnix,
				); ierr != nil {
					return nil, ierr
				}
			} else if serr != nil {
				return nil, serr
			} else if subOwner == "" {
				if _, uerr := tx.ExecContext(
					ctx,
					`UPDATE write_leases SET owner_member = ?, updated_at = ? WHERE session_id = ? AND repo_root = ?`,
					in.Name, nowUnix, in.SessionID, resolvedScopeDir,
				); uerr != nil {
					return nil, uerr
				}
			}
		} else if primaryRepo != "" {
			_, targetRepo, _, rerr := resolveLeaseRepoRoot(ctx, tx, in.SessionID, primaryRepo)
			if rerr != nil {
				return nil, rerr
			}
			if targetRepo == "" {
				targetRepo = normalizeRepoPath(primaryRepo)
			}
			var subOwner string
			serr := tx.QueryRowContext(
				ctx,
				`SELECT owner_member FROM write_leases WHERE session_id = ? AND repo_root = ?`,
				in.SessionID, targetRepo,
			).Scan(&subOwner)
			if serr == sql.ErrNoRows {
				if _, ierr := tx.ExecContext(
					ctx,
					`INSERT INTO write_leases (session_id, repo_root, uses_main_tree, owner_member, holder_pid, status, updated_at)
					 VALUES (?, ?, 0, ?, 0, 'active', ?)`,
					in.SessionID, targetRepo, in.Name, nowUnix,
				); ierr != nil {
					return nil, ierr
				}
			} else if serr != nil {
				return nil, serr
			} else if subOwner == "" {
				if _, uerr := tx.ExecContext(
					ctx,
					`UPDATE write_leases SET owner_member = ?, updated_at = ? WHERE session_id = ? AND repo_root = ?`,
					in.Name, nowUnix, in.SessionID, targetRepo,
				); uerr != nil {
					return nil, uerr
				}
			}
		} else if curOwner == "" {
			if _, err := tx.ExecContext(
				ctx,
				`UPDATE write_leases SET owner_member = ?, updated_at = ? WHERE session_id = ? AND repo_root = ?`,
				in.Name, nowUnix, in.SessionID, repoRoot,
			); err != nil {
				return nil, err
			}
		}
	}

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE hive_sessions SET updated_at = ? WHERE id = ?`,
		nowUnix, in.SessionID,
	); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &m, nil
}

// SetMemberWorktree stores the created git worktree path and branch name on a member.
func (s *Store) SetMemberWorktree(ctx context.Context, sessionID, memberName, wtPath, branch string) error {
	res, err := s.db.ExecContext(
		ctx,
		`UPDATE members SET worktree_path = ?, branch_name = ?, last_heartbeat_at = ? WHERE session_id = ? AND name = ?`,
		wtPath, branch, time.Now().Unix(), sessionID, memberName,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrMemberNotFound
	}
	return nil
}

// GetMember retrieves a single member in sessionID.
func (s *Store) GetMember(ctx context.Context, sessionID, name string) (*Member, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT session_id, name, role, driver, model, COALESCE(native_session_id, ''), checkin_token,
       workspace_mode, worktree_path, branch_name, state, state_reason,
       last_read_seq, active_turn_id, active_turn_pid, created_by, ttl_expires_at,
       last_heartbeat_at, created_at, COALESCE(primary_repo, ''), COALESCE(remote_peer, ''),
       COALESCE(lifecycle, 'persistent'), COALESCE(scope_path, '')
FROM members WHERE session_id = ? AND name = ?`, sessionID, name)
	m, err := scanMember(row)
	if err == sql.ErrNoRows {
		return nil, ErrMemberNotFound
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// ListMembers lists all members belonging strictly to sessionID.
func (s *Store) ListMembers(ctx context.Context, sessionID string) ([]Member, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT session_id, name, role, driver, model, COALESCE(native_session_id, ''), checkin_token,
       workspace_mode, worktree_path, branch_name, state, state_reason,
       last_read_seq, active_turn_id, active_turn_pid, created_by, ttl_expires_at,
       last_heartbeat_at, created_at, COALESCE(primary_repo, ''), COALESCE(remote_peer, ''),
       COALESCE(lifecycle, 'persistent'), COALESCE(scope_path, '')
FROM members
WHERE session_id = ?
ORDER BY CASE role WHEN 'coordinator' THEN 0 WHEN 'worker' THEN 1 WHEN 'verifier' THEN 2 ELSE 3 END, created_at ASC`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Member
	for rows.Next() {
		m, err := scanMember(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// SetMemberState transitions a member's state (e.g. pause -> hibernated, resume -> waiting).
func (s *Store) SetMemberState(ctx context.Context, sessionID, name, state, reason string) (*Member, error) {
	nowUnix := time.Now().Unix()
	var (
		res sql.Result
		err error
	)
	if state == "waiting" {
		// Restoring a non-ephemeral member to waiting also clears any legacy stale TTL.
		res, err = s.db.ExecContext(
			ctx,
			`UPDATE members
			 SET state = ?, state_reason = ?, last_heartbeat_at = ?,
			     ttl_expires_at = CASE WHEN LOWER(COALESCE(NULLIF(lifecycle, ''), 'persistent')) != 'ephemeral' OR role = 'coordinator' THEN NULL ELSE ttl_expires_at END
			 WHERE session_id = ? AND name = ?`,
			state, reason, nowUnix, sessionID, name,
		)
	} else {
		res, err = s.db.ExecContext(
			ctx,
			`UPDATE members SET state = ?, state_reason = ?, last_heartbeat_at = ? WHERE session_id = ? AND name = ?`,
			state, reason, nowUnix, sessionID, name,
		)
	}
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrMemberNotFound
	}
	return s.GetMember(ctx, sessionID, name)
}

// MigrateLegacyAttachedStates converts any persisted legacy `state = 'attached'` rows back to their
// non-blocking scheduling state (`hibernated` if prev_hibernated:*, otherwise `waiting`).
func (s *Store) MigrateLegacyAttachedStates(ctx context.Context) (int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT session_id, name, state_reason FROM members WHERE state = 'attached'`)
	if err != nil {
		return 0, err
	}
	type legacyRow struct {
		sid    string
		name   string
		reason string
	}
	var list []legacyRow
	for rows.Next() {
		var r legacyRow
		if err := rows.Scan(&r.sid, &r.name, &r.reason); err != nil {
			rows.Close()
			return 0, err
		}
		list = append(list, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(list) == 0 {
		return 0, nil
	}
	nowUnix := time.Now().Unix()
	migrated := 0
	for _, r := range list {
		nextState := "waiting"
		nextReason := ""
		if strings.HasPrefix(r.reason, "prev_hibernated:") {
			nextState = "hibernated"
			nextReason = strings.TrimPrefix(r.reason, "prev_hibernated:")
		}
		if _, err := s.db.ExecContext(ctx,
			`UPDATE members SET state = ?, state_reason = ?, last_heartbeat_at = ? WHERE session_id = ? AND name = ? AND state = 'attached'`,
			nextState, nextReason, nowUnix, r.sid, r.name,
		); err == nil {
			migrated++
		}
	}
	return migrated, nil
}

// SetMemberModel updates a member's target model in place while preserving native_session_id.
func (s *Store) SetMemberModel(ctx context.Context, sessionID, name, model string) (*Member, error) {
	nowUnix := time.Now().Unix()
	res, err := s.db.ExecContext(
		ctx,
		`UPDATE members SET model = ?, last_heartbeat_at = ? WHERE session_id = ? AND name = ?`,
		strings.TrimSpace(model), nowUnix, sessionID, name,
	)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrMemberNotFound
	}
	return s.GetMember(ctx, sessionID, name)
}

func validateMemberRenameTarget(name string) error {
	if name == "" {
		return fmt.Errorf("新角色名称不能为空")
	}
	if len([]rune(name)) > 32 {
		return fmt.Errorf("角色名称过长（最多 32 个字符）")
	}
	switch name {
	case "coord", "human", "all":
		return fmt.Errorf("角色名称 %q 为系统保留标识，请换一个名称", name)
	}
	for _, r := range name {
		if unicode.IsSpace(r) || r == '/' || r == '\\' || r == ':' || r == ',' || r == '@' {
			return fmt.Errorf("角色名称 %q 不能包含空白字符或 / \\ : , @ 等特殊符号", name)
		}
	}
	return nil
}

// RenameMember atomically renames a non-coordinator member within sessionID while preserving
// its native_session_id, worktree path (never moves disk directories), write lease ownership,
// live turn events, plan ownership, and unread board mentions.
func (s *Store) RenameMember(ctx context.Context, sessionID, oldName, newName string) (*Member, error) {
	oldName = strings.TrimSpace(strings.TrimPrefix(oldName, "@"))
	newName = strings.TrimSpace(strings.TrimPrefix(newName, "@"))
	if oldName == "" {
		return nil, fmt.Errorf("原角色名称不能为空")
	}
	if oldName == "coord" {
		return nil, fmt.Errorf("%w: 总协调官 @coord 为系统保留标识，不支持重命名", ErrPermissionDenied)
	}
	if err := validateMemberRenameTarget(newName); err != nil {
		return nil, err
	}

	nowUnix := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	row := tx.QueryRowContext(ctx, `
SELECT session_id, name, role, driver, model, COALESCE(native_session_id, ''), checkin_token,
       workspace_mode, worktree_path, branch_name, state, state_reason,
       last_read_seq, active_turn_id, active_turn_pid, created_by, ttl_expires_at,
       last_heartbeat_at, created_at, COALESCE(primary_repo, ''), COALESCE(remote_peer, ''),
       COALESCE(lifecycle, 'persistent'), COALESCE(scope_path, '')
FROM members WHERE session_id = ? AND name = ?`, sessionID, oldName)
	cur, err := scanMember(row)
	if err == sql.ErrNoRows {
		return nil, ErrMemberNotFound
	}
	if err != nil {
		return nil, err
	}
	if cur.Role == "coordinator" {
		return nil, fmt.Errorf("%w: 总协调官 @coord 为系统保留标识，不支持重命名", ErrPermissionDenied)
	}
	if oldName == newName {
		return &cur, nil
	}
	if cur.State == "working" {
		return nil, fmt.Errorf("成员 @%s 正在后台执行中，请等待本轮完成或暂停后再重命名", oldName)
	}

	var exists int
	if err := tx.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM members WHERE session_id = ? AND name = ?`,
		sessionID, newName,
	).Scan(&exists); err != nil {
		return nil, err
	}
	if exists > 0 {
		return nil, fmt.Errorf("%w: @%s 已存在", ErrMemberExists, newName)
	}

	// 1. Rename member primary key in place (preserves native_session_id, worktree_path, branch_name, cursor, state).
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE members SET name = ?, last_heartbeat_at = ? WHERE session_id = ? AND name = ?`,
		newName, nowUnix, sessionID, oldName,
	); err != nil {
		return nil, fmt.Errorf("rename member @%s -> @%s: %w", oldName, newName, err)
	}
	// Follow global agent_session_bindings ownership seamlessly.
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE agent_session_bindings SET owner_id = ?, updated_at = ? WHERE hive_session_id = ? AND owner_kind = 'member' AND owner_id = ?`,
		newName, nowUnix, sessionID, oldName,
	); err != nil {
		return nil, err
	}

	// 2. Follow write lease ownership seamlessly.
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE write_leases SET owner_member = ?, updated_at = ? WHERE session_id = ? AND owner_member = ?`,
		newName, nowUnix, sessionID, oldName,
	); err != nil {
		return nil, err
	}

	// 3. Preserve historical turns & live events under the new handle.
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE turns SET member_name = ? WHERE session_id = ? AND member_name = ?`,
		newName, sessionID, oldName,
	); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE turn_events SET member_name = ? WHERE session_id = ? AND member_name = ?`,
		newName, sessionID, oldName,
	); err != nil {
		return nil, err
	}

	// 4. Synchronize plan_json thread owners & task keys when valid JSON.
	var planJSON string
	if err := tx.QueryRowContext(ctx, `SELECT plan_json FROM hive_sessions WHERE id = ?`, sessionID).Scan(&planJSON); err == nil {
		updatedPlan := false
		var spec PlanSpec
		if strings.TrimSpace(planJSON) != "" && json.Unmarshal([]byte(planJSON), &spec) == nil {
			for i := range spec.Threads {
				if spec.Threads[i].Owner == oldName {
					spec.Threads[i].Owner = newName
					updatedPlan = true
				}
			}
			if spec.Tasks != nil {
				if val, ok := spec.Tasks[oldName]; ok {
					if _, existsNew := spec.Tasks[newName]; !existsNew {
						spec.Tasks[newName] = val
					}
					delete(spec.Tasks, oldName)
					updatedPlan = true
				}
			}
			if updatedPlan {
				if raw, merr := json.Marshal(spec); merr == nil {
					_, err = tx.ExecContext(ctx, `UPDATE hive_sessions SET plan_json = ?, updated_at = ? WHERE id = ?`, string(raw), nowUnix, sessionID)
					if err != nil {
						return nil, err
					}
				}
			}
		}
		if !updatedPlan {
			if _, err := tx.ExecContext(ctx, `UPDATE hive_sessions SET updated_at = ? WHERE id = ?`, nowUnix, sessionID); err != nil {
				return nil, err
			}
		}
	}

	// 5. Update unread board posts (seq > cur.LastReadSeq) so pending mentions / lock_after still target @newName,
	// while keeping already-read historical posts intact as immutable audit trail.
	type postPatch struct {
		seq          int
		mentionsJSON string
		lockAfter    string
	}
	var patches []postPatch
	rows, err := tx.QueryContext(
		ctx,
		`SELECT seq, mentions_json, lock_after FROM board_posts WHERE session_id = ? AND seq > ?`,
		sessionID, cur.LastReadSeq,
	)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var seq int
		var mJSON, lockAfter string
		if scanErr := rows.Scan(&seq, &mJSON, &lockAfter); scanErr != nil {
			_ = rows.Close()
			return nil, scanErr
		}
		changed := false
		var mentions []string
		if err := json.Unmarshal([]byte(mJSON), &mentions); err == nil {
			for i, mn := range mentions {
				if mn == oldName {
					mentions[i] = newName
					changed = true
				}
			}
			if changed {
				if raw, merr := json.Marshal(mentions); merr == nil {
					mJSON = string(raw)
				}
			}
		}
		if lockAfter == oldName {
			lockAfter = newName
			changed = true
		}
		if changed {
			patches = append(patches, postPatch{seq: seq, mentionsJSON: mJSON, lockAfter: lockAfter})
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	for _, pt := range patches {
		if _, err := tx.ExecContext(
			ctx,
			`UPDATE board_posts SET mentions_json = ?, lock_after = ? WHERE session_id = ? AND seq = ?`,
			pt.mentionsJSON, pt.lockAfter, sessionID, pt.seq,
		); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetMember(ctx, sessionID, newName)
}

// RemoveMember removes a non-coordinator member from sessionID and clears write lock if held.
func (s *Store) RemoveMember(ctx context.Context, sessionID, name string) error {
	if name == "coord" {
		return fmt.Errorf("cannot remove coordinator member %q", name)
	}
	nowUnix := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `DELETE FROM members WHERE session_id = ? AND name = ?`, sessionID, name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrMemberNotFound
	}
	if _, err := tx.ExecContext(
		ctx,
		`DELETE FROM agent_session_bindings WHERE hive_session_id = ? AND owner_kind = 'member' AND owner_id = ?`,
		sessionID, name,
	); err != nil {
		return err
	}

	// If deleted member owned the write lock, clear owner_member.
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE write_leases SET owner_member = '', holder_pid = 0, updated_at = ? WHERE session_id = ? AND owner_member = ?`,
		nowUnix, sessionID, name,
	); err != nil {
		return err
	}

	// If no remaining inherit members exist, release uses_main_tree for this session.
	var inheritLeft int
	if err := tx.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM members WHERE session_id = ? AND workspace_mode = 'inherit'`,
		sessionID,
	).Scan(&inheritLeft); err == nil && inheritLeft == 0 {
		_, _ = tx.ExecContext(
			ctx,
			`UPDATE write_leases SET uses_main_tree = 0, updated_at = ? WHERE session_id = ?`,
			nowUnix, sessionID,
		)
	}

	return tx.Commit()
}

// CheckinNativeSession verifies checkin_token (if set) and establishes 1:1 native_session_id binding
// atomically in both `members` and global `agent_session_bindings`.
func (s *Store) CheckinNativeSession(ctx context.Context, sessionID, agentName, token, nativeSessionID string) error {
	m, err := s.GetMember(ctx, sessionID, agentName)
	if err != nil {
		return err
	}
	if m.CheckinToken != "" && token != "" && m.CheckinToken != token {
		return fmt.Errorf("%w: checkin token mismatch", ErrInvalidCheckin)
	}
	nowUnix := time.Now().Unix()
	rawID := StripAgentSessionKeyPrefix(m.Driver, nativeSessionID)
	if rawID != "" {
		if err := ValidateNativeSessionID(rawID); err != nil {
			return err
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if rawID != "" {
		var repoRoot, projectID string
		_ = tx.QueryRowContext(ctx, `SELECT repo_root, COALESCE(project_id, '') FROM hive_sessions WHERE id = ?`, sessionID).Scan(&repoRoot, &projectID)
		wd := m.WorktreePath
		if wd == "" {
			wd = repoRoot
		}
		if _, err := claimAgentSessionBindingTx(ctx, tx, ClaimAgentSessionInput{
			Driver:          m.Driver,
			NativeSessionID: rawID,
			ProjectID:       projectID,
			RepoRoot:        repoRoot,
			HiveSessionID:   sessionID,
			OwnerKind:       "member",
			OwnerID:         m.Name,
			WorkDir:         wd,
		}, nowUnix); err != nil {
			return err
		}
	}

	var native any
	if rawID != "" {
		native = rawID
	}
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE members SET native_session_id = COALESCE(?, native_session_id), checkin_token = '', last_heartbeat_at = ? WHERE session_id = ? AND name = ?`,
		native, nowUnix, sessionID, agentName,
	); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidCheckin, err)
	}
	return tx.Commit()
}

// LookupByNativeSession resolves (session_id, member) uniquely from a native agy/codex session ID
// (also accepts canonical `as_<driver>_<id>` keys).
func (s *Store) LookupByNativeSession(ctx context.Context, nativeSessionID string) (*Member, error) {
	rawID := StripAgentSessionKeyPrefix("", nativeSessionID)
	row := s.db.QueryRowContext(ctx, `
SELECT session_id, name, role, driver, model, COALESCE(native_session_id, ''), checkin_token,
       workspace_mode, worktree_path, branch_name, state, state_reason,
       last_read_seq, active_turn_id, active_turn_pid, created_by, ttl_expires_at,
       last_heartbeat_at, created_at, COALESCE(primary_repo, ''), COALESCE(remote_peer, ''),
       COALESCE(lifecycle, 'persistent'), COALESCE(scope_path, '')
FROM members WHERE native_session_id = ?`, rawID)
	m, err := scanMember(row)
	if err == sql.ErrNoRows {
		return nil, ErrMemberNotFound
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// BindNativeSessionID idempotently binds a discovered native agy/codex conversation/thread ID to a member
// while enforcing global single-owner uniqueness across both team members and standalone tabs.
func (s *Store) BindNativeSessionID(ctx context.Context, sessionID, memberName, nativeID string) error {
	m, err := s.GetMember(ctx, sessionID, memberName)
	if err != nil {
		return err
	}
	rawID := StripAgentSessionKeyPrefix(m.Driver, nativeID)
	if rawID == "" {
		return nil
	}
	if err := ValidateNativeSessionID(rawID); err != nil {
		return err
	}
	if m.NativeSessionID != "" && m.NativeSessionID != rawID {
		return fmt.Errorf("%w: member @%s already bound to native session %s", ErrInvalidCheckin, memberName, m.NativeSessionID)
	}
	nowUnix := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var repoRoot, projectID string
	_ = tx.QueryRowContext(ctx, `SELECT repo_root, COALESCE(project_id, '') FROM hive_sessions WHERE id = ?`, sessionID).Scan(&repoRoot, &projectID)
	wd := m.WorktreePath
	if wd == "" {
		wd = repoRoot
	}
	if _, err := claimAgentSessionBindingTx(ctx, tx, ClaimAgentSessionInput{
		Driver:          m.Driver,
		NativeSessionID: rawID,
		ProjectID:       projectID,
		RepoRoot:        repoRoot,
		HiveSessionID:   sessionID,
		OwnerKind:       "member",
		OwnerID:         m.Name,
		WorkDir:         wd,
	}, nowUnix); err != nil {
		return err
	}
	if m.NativeSessionID != rawID {
		if _, err := tx.ExecContext(
			ctx,
			`UPDATE members SET native_session_id = ?, last_heartbeat_at = ? WHERE session_id = ? AND name = ?`,
			rawID, nowUnix, sessionID, memberName,
		); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidCheckin, err)
		}
	}
	return tx.Commit()
}

// AdoptMemberInput describes parameters for idempotently adopting/binding an external native CLI session.
type AdoptMemberInput struct {
	SessionID       string
	Name            string
	Role            string
	Driver          string
	Model           string
	NativeSessionID string
	WorkspaceMode   string
	State           string
	StateReason     string
	LastReadSeq     *int
	MaxTotalMembers int
}

// UpsertAdoptedMember adopts an external native agy/codex session into sessionID.
// If the member already exists (including @coord), updates its native_session_id, driver/model, state, and cursor in place.
func (s *Store) UpsertAdoptedMember(ctx context.Context, in AdoptMemberInput) (*Member, error) {
	in.Name = strings.TrimSpace(strings.TrimPrefix(in.Name, "@"))
	in.NativeSessionID = StripAgentSessionKeyPrefix(in.Driver, in.NativeSessionID)
	if in.Name == "" {
		return nil, fmt.Errorf("member name is required")
	}
	if err := ValidateNativeSessionID(in.NativeSessionID); err != nil {
		return nil, err
	}
	if err := config.ValidateDriver(in.Driver); err != nil {
		return nil, err
	}
	if in.State != "" {
		switch in.State {
		case "waiting", "hibernated":
		default:
			return nil, fmt.Errorf("invalid initial adopt state %q (allowed: waiting, hibernated)", in.State)
		}
	}

	existing, err := s.GetMember(ctx, in.SessionID, in.Name)
	if err == nil && existing != nil {
		nowUnix := time.Now().Unix()
		tx, txErr := s.db.BeginTx(ctx, nil)
		if txErr != nil {
			return nil, txErr
		}
		defer func() { _ = tx.Rollback() }()

		ws := existing.WorkspaceMode
		if in.Name != "coord" && strings.TrimSpace(in.WorkspaceMode) != "" {
			if err := config.ValidateWorkspace(in.WorkspaceMode); err != nil {
				return nil, err
			}
			ws = in.WorkspaceMode
		}
		nextState := existing.State
		nextReason := existing.StateReason
		if in.State != "" {
			nextState = in.State
			nextReason = in.StateReason
		}
		nextSeq := existing.LastReadSeq
		if in.LastReadSeq != nil && *in.LastReadSeq >= 0 {
			nextSeq = *in.LastReadSeq
		}

		if ws == "inherit" {
			var repoRoot string
			if err := tx.QueryRowContext(ctx, `SELECT repo_root FROM hive_sessions WHERE id = ?`, in.SessionID).Scan(&repoRoot); err != nil {
				return nil, err
			}
			var otherSID string
			oerr := tx.QueryRowContext(
				ctx,
				`SELECT session_id FROM write_leases WHERE repo_root = ? AND uses_main_tree = 1 AND status != 'released' AND session_id != ? LIMIT 1`,
				repoRoot, in.SessionID,
			).Scan(&otherSID)
			if oerr == nil && otherSID != "" {
				return nil, fmt.Errorf("%w: 主目录正由会话 %s 占用，请改用 --workspace worktree", ErrMainTreeOccupied, otherSID)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE write_leases SET uses_main_tree = 1, updated_at = ? WHERE session_id = ? AND repo_root = ?`, nowUnix, in.SessionID, repoRoot); err != nil {
				return nil, err
			}
		}

		var repoRoot, projectID string
		_ = tx.QueryRowContext(ctx, `SELECT repo_root, COALESCE(project_id, '') FROM hive_sessions WHERE id = ?`, in.SessionID).Scan(&repoRoot, &projectID)
		if existing.NativeSessionID != "" && existing.NativeSessionID != in.NativeSessionID {
			if _, err := tx.ExecContext(
				ctx,
				`DELETE FROM agent_session_bindings WHERE hive_session_id = ? AND owner_kind = 'member' AND owner_id = ?`,
				in.SessionID, in.Name,
			); err != nil {
				return nil, err
			}
		}
		wd := existing.WorktreePath
		if wd == "" {
			wd = repoRoot
		}
		if _, err := claimAgentSessionBindingTx(ctx, tx, ClaimAgentSessionInput{
			Driver:          in.Driver,
			NativeSessionID: in.NativeSessionID,
			ProjectID:       projectID,
			RepoRoot:        repoRoot,
			HiveSessionID:   in.SessionID,
			OwnerKind:       "member",
			OwnerID:         in.Name,
			WorkDir:         wd,
		}, nowUnix); err != nil {
			return nil, err
		}

		if _, err := tx.ExecContext(
			ctx,
			`UPDATE members
			 SET driver = ?, model = ?, native_session_id = ?, checkin_token = '',
			     workspace_mode = ?, state = ?, state_reason = ?, last_read_seq = ?, last_heartbeat_at = ?
			 WHERE session_id = ? AND name = ?`,
			in.Driver, strings.TrimSpace(in.Model), in.NativeSessionID,
			ws, nextState, nextReason, nextSeq, nowUnix,
			in.SessionID, in.Name,
		); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidCheckin, err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE hive_sessions SET updated_at = ? WHERE id = ?`, nowUnix, in.SessionID); err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return s.GetMember(ctx, in.SessionID, in.Name)
	}
	if err != nil && err != ErrMemberNotFound {
		return nil, err
	}

	role := in.Role
	if role == "" {
		role = "worker"
	}
	ws := in.WorkspaceMode
	if ws == "" {
		ws = "worktree"
	}
	m, err := s.AdoptMember(ctx, AddMemberInput{
		SessionID:       in.SessionID,
		Name:            in.Name,
		Role:            role,
		Driver:          in.Driver,
		Model:           strings.TrimSpace(in.Model),
		WorkspaceMode:   ws,
		CreatedBy:       "human",
		MaxTotalMembers: in.MaxTotalMembers,
	}, in.NativeSessionID)
	if err != nil {
		return nil, err
	}

	nowUnix := time.Now().Unix()
	if in.State != "" || in.LastReadSeq != nil {
		nextState := m.State
		nextReason := m.StateReason
		if in.State != "" {
			nextState = in.State
			nextReason = in.StateReason
		}
		nextSeq := m.LastReadSeq
		if in.LastReadSeq != nil && *in.LastReadSeq >= 0 {
			nextSeq = *in.LastReadSeq
		}
		if _, err := s.db.ExecContext(
			ctx,
			`UPDATE members SET state = ?, state_reason = ?, last_read_seq = ?, last_heartbeat_at = ? WHERE session_id = ? AND name = ?`,
			nextState, nextReason, nextSeq, nowUnix, in.SessionID, in.Name,
		); err != nil {
			return nil, err
		}
	}
	return s.GetMember(ctx, in.SessionID, in.Name)
}

// AdoptMember registers an existing external native agy/codex session into this Hive Session.
// UNIQUE(native_session_id) prevents adopting the same native session across multiple Hive Sessions.
func (s *Store) AdoptMember(ctx context.Context, in AddMemberInput, nativeSessionID string) (*Member, error) {
	nativeSessionID = strings.TrimSpace(nativeSessionID)
	if nativeSessionID == "" {
		return nil, fmt.Errorf("%w: native_session_id is required for adopt", ErrInvalidCheckin)
	}
	if in.CreatedBy == "" {
		in.CreatedBy = "human"
	}
	m, err := s.AddMember(ctx, in)
	if err != nil {
		return nil, err
	}
	if err := s.BindNativeSessionID(ctx, in.SessionID, m.Name, nativeSessionID); err != nil {
		_ = s.RemoveMember(ctx, in.SessionID, m.Name)
		return nil, err
	}
	m.NativeSessionID = nativeSessionID
	return m, nil
}

// RetireMember marks a non-coordinator member as killed (preserving turns/board audit trail),
// clears its worktree metadata, and releases its write lock / main tree claim if applicable.
func (s *Store) RetireMember(ctx context.Context, sessionID, name, reason string) (*Member, error) {
	if name == "coord" {
		return nil, fmt.Errorf("%w: cannot retire coordinator @coord", ErrPermissionDenied)
	}
	if strings.TrimSpace(reason) == "" {
		reason = "retired"
	}
	nowUnix := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(
		ctx,
		`UPDATE members
		 SET state = 'killed', state_reason = ?, active_turn_id = '', active_turn_pid = 0,
		     worktree_path = '', branch_name = '', last_heartbeat_at = ?
		 WHERE session_id = ? AND name = ?`,
		reason, nowUnix, sessionID, name,
	)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrMemberNotFound
	}

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE write_leases SET owner_member = '', holder_pid = 0, updated_at = ? WHERE session_id = ? AND owner_member = ?`,
		nowUnix, sessionID, name,
	); err != nil {
		return nil, err
	}

	var inheritLeft int
	if err := tx.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM members WHERE session_id = ? AND workspace_mode = 'inherit' AND state NOT IN ('killed', 'retired')`,
		sessionID,
	).Scan(&inheritLeft); err == nil && inheritLeft == 0 {
		_, _ = tx.ExecContext(
			ctx,
			`UPDATE write_leases SET uses_main_tree = 0, updated_at = ? WHERE session_id = ?`,
			nowUnix, sessionID,
		)
	}

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE hive_sessions SET updated_at = ? WHERE id = ?`,
		nowUnix, sessionID,
	); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetMember(ctx, sessionID, name)
}

// ListAllActiveMembers returns all members across all active Hive Sessions (for L0 watchdog).
func (s *Store) ListAllActiveMembers(ctx context.Context) ([]Member, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT m.session_id, m.name, m.role, m.driver, m.model, COALESCE(m.native_session_id, ''), m.checkin_token,
       m.workspace_mode, m.worktree_path, m.branch_name, m.state, m.state_reason,
       m.last_read_seq, m.active_turn_id, m.active_turn_pid, m.created_by, m.ttl_expires_at,
       m.last_heartbeat_at, m.created_at, COALESCE(m.primary_repo, ''), COALESCE(m.remote_peer, ''),
       COALESCE(m.lifecycle, 'persistent'), COALESCE(m.scope_path, '')
FROM members m
JOIN hive_sessions s ON s.id = m.session_id
WHERE s.status = 'active'
ORDER BY m.session_id ASC, m.created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Member
	for rows.Next() {
		m, err := scanMember(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanMember(r rowScanner) (Member, error) {
	var m Member
	var ttl sql.NullInt64
	err := r.Scan(
		&m.SessionID, &m.Name, &m.Role, &m.Driver, &m.Model, &m.NativeSessionID, &m.CheckinToken,
		&m.WorkspaceMode, &m.WorktreePath, &m.BranchName, &m.State, &m.StateReason,
		&m.LastReadSeq, &m.ActiveTurnID, &m.ActiveTurnPID, &m.CreatedBy, &ttl,
		&m.LastHeartbeatAt, &m.CreatedAt, &m.PrimaryRepo, &m.RemotePeer,
		&m.Lifecycle, &m.ScopePath,
	)
	if err != nil {
		return Member{}, err
	}
	if ttl.Valid {
		v := ttl.Int64
		m.TTLExpiresAt = &v
	}
	if strings.TrimSpace(m.NativeSessionID) != "" {
		m.AgentSessionKey = AgentSessionKey(m.Driver, m.NativeSessionID)
	}
	return m, nil
}
