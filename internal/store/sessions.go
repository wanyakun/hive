package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/wanyakun/hive/internal/config"
)

type CreateSessionInput struct {
	Name        string
	RepoRoot    string
	Mode        string
	Governance  string
	SubRepos    []SubRepoSpec
	Phase       string
	CoordDriver string
	CoordModel  string
	Templates   []config.MemberTemplate
	Empty       bool
}

type CreateSessionResult struct {
	Session           Session    `json:"session"`
	Lease             WriteLease `json:"lease"`
	Members           []Member   `json:"members"`
	DowngradedMembers []string   `json:"downgraded_members,omitempty"`
}

func randomHex(nBytes int) string {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%06x", time.Now().UnixNano()&0xffffff)
	}
	return hex.EncodeToString(buf)
}

func generateSessionID(now time.Time) string {
	return fmt.Sprintf("hs_%s_%s", now.Format("20060102"), randomHex(3))
}

// CreateSession atomically creates an isolated Hive Session, its @coord member,
// its initial template roster, and its write lease (auto-downgrading template inherit -> worktree
// if another active session on the same repo_root already holds the main working tree).
func (s *Store) CreateSession(ctx context.Context, in CreateSessionInput) (*CreateSessionResult, error) {
	if strings.TrimSpace(in.RepoRoot) == "" {
		return nil, fmt.Errorf("repo_root must not be empty")
	}
	coordDriver := in.CoordDriver
	if coordDriver == "" {
		coordDriver = "agy"
	}
	if err := config.ValidateDriver(coordDriver); err != nil {
		return nil, err
	}
	phase := strings.TrimSpace(in.Phase)
	if phase == "" {
		phase = "PLANNING"
	}
	mode := strings.ToLower(strings.TrimSpace(in.Mode))
	switch mode {
	case "solo", "team", "writing", "research":
	default:
		mode = "team"
	}
	governance := strings.ToLower(strings.TrimSpace(in.Governance))
	if err := config.ValidateGovernance(governance); err != nil {
		return nil, err
	}
	if governance == "" && mode == "solo" {
		governance = "autonomous"
	}
	subReposJSON := "[]"
	if len(in.SubRepos) > 0 {
		if b, merr := json.Marshal(in.SubRepos); merr == nil {
			subReposJSON = string(b)
		}
	}

	now := time.Now()
	nowUnix := now.Unix()
	sid := generateSessionID(now)
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = sid
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// Check whether another active session already holds the main working tree for this repo_root.
	var mainTreeHolder string
	err = tx.QueryRowContext(
		ctx,
		`SELECT session_id FROM write_leases WHERE repo_root = ? AND uses_main_tree = 1 AND status != 'released' LIMIT 1`,
		in.RepoRoot,
	).Scan(&mainTreeHolder)
	if err != nil && err != sql.ErrNoRows {
		return nil, fmt.Errorf("check main tree lease: %w", err)
	}
	mainTreeOccupied := mainTreeHolder != ""

	// Check friendly duplicate active session name in the same repo_root before INSERT.
	var dupID string
	dupErr := tx.QueryRowContext(
		ctx,
		`SELECT id FROM hive_sessions WHERE repo_root = ? AND name = ? AND status = 'active' LIMIT 1`,
		in.RepoRoot, name,
	).Scan(&dupID)
	if dupErr == nil && dupID != "" {
		return nil, fmt.Errorf("当前仓库已存在同名活跃 Session %q (%s)，请更换名称或先删除/归档旧会话", name, dupID)
	}
	if dupErr != nil && dupErr != sql.ErrNoRows {
		return nil, fmt.Errorf("check duplicate session name: %w", dupErr)
	}

	projectID := ProjectIDForRoot(in.RepoRoot)
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO hive_sessions (id, project_id, name, repo_root, mode, governance, sub_repos_json, phase, verdict, plan_json, status, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'IN_PROGRESS', '{}', 'active', ?, ?)`,
		sid, projectID, name, in.RepoRoot, mode, governance, subReposJSON, phase, nowUnix, nowUnix,
	); err != nil {
		return nil, fmt.Errorf("insert hive_session %q: %w", name, err)
	}

	checkinToken := randomHex(16)
	var members []Member
	var downgraded []string
	usesMainTree := false
	initialOwner := ""

	if mode == "solo" {
		soloMember := Member{
			SessionID:       sid,
			Name:            coordDriver,
			Role:            "worker",
			Driver:          coordDriver,
			Model:           in.CoordModel,
			CheckinToken:    checkinToken,
			WorkspaceMode:   "inherit",
			State:           "waiting",
			CreatedBy:       "human",
			LastHeartbeatAt: nowUnix,
			CreatedAt:       nowUnix,
			Lifecycle:       "persistent",
		}
		if err := insertMemberTx(ctx, tx, soloMember); err != nil {
			return nil, err
		}
		members = []Member{soloMember}
	} else {
		coord := Member{
			SessionID:       sid,
			Name:            "coord",
			Role:            "coordinator",
			Driver:          coordDriver,
			Model:           in.CoordModel,
			CheckinToken:    checkinToken,
			WorkspaceMode:   "readonly",
			State:           "waiting",
			CreatedBy:       "template",
			LastHeartbeatAt: nowUnix,
			CreatedAt:       nowUnix,
			Lifecycle:       "persistent",
		}
		if err := insertMemberTx(ctx, tx, coord); err != nil {
			return nil, err
		}

		members = []Member{coord}

		if !in.Empty {
			for _, tmpl := range in.Templates {
				if err := config.ValidateRole(tmpl.Role); err != nil {
					return nil, err
				}
				if err := config.ValidateDriver(tmpl.Driver); err != nil {
					return nil, err
				}
				if err := config.ValidateWorkspace(tmpl.Workspace); err != nil {
					return nil, err
				}

				ws := tmpl.Workspace
				if ws == "inherit" {
					if mainTreeOccupied {
						ws = "worktree"
						downgraded = append(downgraded, tmpl.Name)
					} else {
						usesMainTree = true
					}
				}
				if initialOwner == "" && (tmpl.Role == "worker" || tmpl.Role == "verifier") {
					initialOwner = tmpl.Name
				}

				lifecycle := strings.ToLower(strings.TrimSpace(tmpl.Lifecycle))
				if err := config.ValidateLifecycle(lifecycle); err != nil {
					return nil, err
				}
				if lifecycle == "" {
					lifecycle = "persistent"
				}
				m := Member{
					SessionID:       sid,
					Name:            tmpl.Name,
					Role:            tmpl.Role,
					Driver:          tmpl.Driver,
					Model:           tmpl.Model,
					WorkspaceMode:   ws,
					State:           "waiting",
					CreatedBy:       "template",
					LastHeartbeatAt: nowUnix,
					CreatedAt:       nowUnix,
					PrimaryRepo:     strings.TrimSpace(tmpl.PrimaryRepo),
					Lifecycle:       lifecycle,
					ScopePath:       strings.TrimSpace(tmpl.ScopePath),
				}
				if err := insertMemberTx(ctx, tx, m); err != nil {
					return nil, err
				}
				members = append(members, m)
			}
		}
	}

	usesMainInt := 0
	if usesMainTree {
		usesMainInt = 1
	}
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO write_leases (session_id, repo_root, uses_main_tree, owner_member, holder_pid, status, updated_at)
		 VALUES (?, ?, ?, ?, 0, 'active', ?)`,
		sid, in.RepoRoot, usesMainInt, initialOwner, nowUnix,
	); err != nil {
		return nil, fmt.Errorf("insert write_lease: %w", err)
	}

	// Initialize an independent write lease row for each attached sub-repository.
	primaryNorm := normalizeRepoPath(in.RepoRoot)
	seenSub := map[string]bool{primaryNorm: true}
	for _, sr := range in.SubRepos {
		srPath := subRepoEffectivePath(sr)
		if srPath == "" || seenSub[srPath] {
			continue
		}
		seenSub[srPath] = true
		if _, err := tx.ExecContext(
			ctx,
			`INSERT OR IGNORE INTO write_leases (session_id, repo_root, uses_main_tree, owner_member, holder_pid, status, updated_at)
			 VALUES (?, ?, 0, '', 0, 'active', ?)`,
			sid, srPath, nowUnix,
		); err != nil {
			return nil, fmt.Errorf("insert sub_repo write_lease (%s): %w", srPath, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit create session: %w", err)
	}

	sess := Session{
		ID:           sid,
		ProjectID:    projectID,
		Name:         name,
		RepoRoot:     in.RepoRoot,
		Mode:         mode,
		Governance:   governance,
		SubRepos:     in.SubRepos,
		Phase:        phase,
		Verdict:      "IN_PROGRESS",
		PlanJSON:     "{}",
		Status:       "active",
		CreatedAt:    nowUnix,
		UpdatedAt:    nowUnix,
		MemberCount:  len(members),
		LockOwner:    initialOwner,
		UsesMainTree: usesMainTree,
	}
	lease := WriteLease{
		SessionID:    sid,
		RepoRoot:     in.RepoRoot,
		UsesMainTree: usesMainTree,
		OwnerMember:  initialOwner,
		Status:       "active",
		UpdatedAt:    nowUnix,
	}
	return &CreateSessionResult{
		Session:           sess,
		Lease:             lease,
		Members:           members,
		DowngradedMembers: downgraded,
	}, nil
}

// ListSessions returns Hive Sessions filtered by repoRoot unless includeAll is true.
func (s *Store) ListSessions(ctx context.Context, repoRoot string, includeAll bool) ([]Session, error) {
	query := `
SELECT
    hs.id, COALESCE(hs.project_id, ''), hs.name, hs.repo_root, COALESCE(hs.mode, 'team'), COALESCE(hs.governance, ''), COALESCE(hs.sub_repos_json, '[]'),
    hs.phase, hs.verdict, hs.plan_json, hs.status, hs.created_at, hs.updated_at,
    COALESCE((SELECT MAX(seq) FROM board_posts bp WHERE bp.session_id = hs.id), 0) AS latest_seq,
    COALESCE((SELECT COUNT(*) FROM members m WHERE m.session_id = hs.id AND m.state NOT IN ('killed', 'retired')), 0) AS member_count,
    COALESCE((SELECT COUNT(*) FROM members m WHERE m.session_id = hs.id AND m.state = 'working'), 0) AS working_count,
    COALESCE(wl.owner_member, '') AS lock_owner,
    COALESCE(wl.uses_main_tree, 0) AS uses_main_tree
FROM hive_sessions hs
LEFT JOIN write_leases wl ON wl.session_id = hs.id AND wl.repo_root = hs.repo_root
`
	var args []any
	if !includeAll && strings.TrimSpace(repoRoot) != "" {
		query += `WHERE hs.repo_root = ? `
		args = append(args, repoRoot)
	}
	query += `ORDER BY CASE WHEN hs.status = 'active' THEN 0 ELSE 1 END, hs.updated_at DESC, hs.id DESC`

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	defer rows.Close()

	var out []Session
	for rows.Next() {
		var sess Session
		var usesMain int
		var subReposRaw string
		if err := rows.Scan(
			&sess.ID, &sess.ProjectID, &sess.Name, &sess.RepoRoot, &sess.Mode, &sess.Governance, &subReposRaw,
			&sess.Phase, &sess.Verdict,
			&sess.PlanJSON, &sess.Status, &sess.CreatedAt, &sess.UpdatedAt,
			&sess.LatestSeq, &sess.MemberCount, &sess.WorkingCount, &sess.LockOwner, &usesMain,
		); err != nil {
			return nil, fmt.Errorf("scan session: %w", err)
		}
		if sess.ProjectID == "" {
			sess.ProjectID = ProjectIDForRoot(sess.RepoRoot)
		}
		if strings.TrimSpace(subReposRaw) != "" && subReposRaw != "[]" {
			_ = json.Unmarshal([]byte(subReposRaw), &sess.SubRepos)
		}
		sess.UsesMainTree = usesMain == 1
		out = append(out, sess)
	}
	return out, rows.Err()
}

// GetSession fetches a single Hive Session by exact ID.
func (s *Store) GetSession(ctx context.Context, sessionID string) (*Session, error) {
	var sess Session
	var usesMain int
	var subReposRaw string
	err := s.db.QueryRowContext(ctx, `
SELECT
    hs.id, COALESCE(hs.project_id, ''), hs.name, hs.repo_root, COALESCE(hs.mode, 'team'), COALESCE(hs.governance, ''), COALESCE(hs.sub_repos_json, '[]'),
    hs.phase, hs.verdict, hs.plan_json, hs.status, hs.created_at, hs.updated_at,
    COALESCE((SELECT MAX(seq) FROM board_posts bp WHERE bp.session_id = hs.id), 0),
    COALESCE((SELECT COUNT(*) FROM members m WHERE m.session_id = hs.id AND m.state NOT IN ('killed', 'retired')), 0),
    COALESCE((SELECT COUNT(*) FROM members m WHERE m.session_id = hs.id AND m.state = 'working'), 0),
    COALESCE(wl.owner_member, ''),
    COALESCE(wl.uses_main_tree, 0)
FROM hive_sessions hs
LEFT JOIN write_leases wl ON wl.session_id = hs.id AND wl.repo_root = hs.repo_root
WHERE hs.id = ?`, sessionID).Scan(
		&sess.ID, &sess.ProjectID, &sess.Name, &sess.RepoRoot, &sess.Mode, &sess.Governance, &subReposRaw,
		&sess.Phase, &sess.Verdict,
		&sess.PlanJSON, &sess.Status, &sess.CreatedAt, &sess.UpdatedAt,
		&sess.LatestSeq, &sess.MemberCount, &sess.WorkingCount, &sess.LockOwner, &usesMain,
	)
	if err == sql.ErrNoRows {
		return nil, ErrSessionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get session %q: %w", sessionID, err)
	}
	if sess.ProjectID == "" {
		sess.ProjectID = ProjectIDForRoot(sess.RepoRoot)
	}
	if strings.TrimSpace(subReposRaw) != "" && subReposRaw != "[]" {
		_ = json.Unmarshal([]byte(subReposRaw), &sess.SubRepos)
	}
	sess.UsesMainTree = usesMain == 1
	return &sess, nil
}

// UpdateSessionSubRepos updates persisted sub_repos_json metadata and ensures independent
// write_leases rows exist for every attached sub-repository (migrating symlink/worktree paths cleanly).
func (s *Store) UpdateSessionSubRepos(ctx context.Context, sessionID string, subRepos []SubRepoSpec) error {
	raw := "[]"
	if len(subRepos) > 0 {
		b, err := json.Marshal(subRepos)
		if err != nil {
			return fmt.Errorf("marshal sub_repos: %w", err)
		}
		raw = string(b)
	}
	nowUnix := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var primaryRepo, oldSubReposRaw string
	if err := tx.QueryRowContext(
		ctx,
		`SELECT repo_root, COALESCE(sub_repos_json, '[]') FROM hive_sessions WHERE id = ?`,
		sessionID,
	).Scan(&primaryRepo, &oldSubReposRaw); err != nil {
		if err == sql.ErrNoRows {
			return ErrSessionNotFound
		}
		return err
	}

	var oldSubRepos []SubRepoSpec
	if strings.TrimSpace(oldSubReposRaw) != "" && oldSubReposRaw != "[]" {
		_ = json.Unmarshal([]byte(oldSubReposRaw), &oldSubRepos)
	}
	oldByName := make(map[string]string, len(oldSubRepos))
	for _, osr := range oldSubRepos {
		if osr.Name != "" {
			if p := subRepoEffectivePath(osr); p != "" {
				oldByName[osr.Name] = p
			}
		}
	}

	// Snapshot existing lease repo_root keys so symlink-equivalent paths migrate in-place.
	var existingLeases []string
	lrows, err := tx.QueryContext(ctx, `SELECT repo_root FROM write_leases WHERE session_id = ?`, sessionID)
	if err != nil {
		return err
	}
	for lrows.Next() {
		var rr string
		if scanErr := lrows.Scan(&rr); scanErr != nil {
			lrows.Close()
			return scanErr
		}
		existingLeases = append(existingLeases, rr)
	}
	lrows.Close()
	if err := lrows.Err(); err != nil {
		return err
	}

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE hive_sessions SET sub_repos_json = ?, updated_at = ? WHERE id = ?`,
		raw, nowUnix, sessionID,
	); err != nil {
		return err
	}

	primaryNorm := normalizeRepoPath(primaryRepo)
	seen := map[string]bool{primaryNorm: true}
	for _, sr := range subRepos {
		eff := subRepoEffectivePath(sr)
		orig := normalizeRepoPath(sr.Path)
		if eff == "" || seen[eff] || sameRepoPath(eff, primaryRepo) {
			continue
		}
		seen[eff] = true

		// Identify an existing lease row to migrate in place:
		// 1) exact match already exists -> keep;
		// 2) symlink-equivalent existing lease row (e.g. macOS /var -> /private/var);
		// 3) previous effective path for the same sub-repo name or raw sr.Path -> EffectivePath transition.
		alreadyExact := false
		migrateFrom := ""
		for _, ex := range existingLeases {
			if ex == eff {
				alreadyExact = true
				break
			}
			if !sameRepoPath(ex, primaryRepo) && sameRepoPath(ex, eff) {
				migrateFrom = ex
			}
		}
		if alreadyExact {
			continue
		}
		if migrateFrom == "" && orig != "" && orig != eff && !sameRepoPath(orig, primaryRepo) {
			for _, ex := range existingLeases {
				if ex == orig || sameRepoPath(ex, orig) {
					migrateFrom = ex
					break
				}
			}
		}
		if migrateFrom == "" && sr.Name != "" {
			if oldPath := oldByName[sr.Name]; oldPath != "" && oldPath != eff && !sameRepoPath(oldPath, primaryRepo) {
				for _, ex := range existingLeases {
					if ex == oldPath {
						migrateFrom = ex
						break
					}
				}
			}
		}

		if migrateFrom != "" {
			res, uerr := tx.ExecContext(
				ctx,
				`UPDATE write_leases SET repo_root = ?, updated_at = ? WHERE session_id = ? AND repo_root = ?`,
				eff, nowUnix, sessionID, migrateFrom,
			)
			if uerr == nil {
				if n, _ := res.RowsAffected(); n > 0 {
					for i, ex := range existingLeases {
						if ex == migrateFrom {
							existingLeases[i] = eff
						}
					}
					continue
				}
			}
		}

		if _, err := tx.ExecContext(
			ctx,
			`INSERT OR IGNORE INTO write_leases (session_id, repo_root, uses_main_tree, owner_member, holder_pid, status, updated_at)
			 VALUES (?, ?, 0, '', 0, 'active', ?)`,
			sessionID, eff, nowUnix,
		); err != nil {
			return fmt.Errorf("upsert sub_repo write_lease (%s): %w", eff, err)
		}
		existingLeases = append(existingLeases, eff)
	}

	return tx.Commit()
}

// ResolveSession resolves a Hive Session strictly following anti-cross-talk rules:
// 1. Explicit selector: matches exact ID, active name in repoRoot, unique ID prefix, or unique name globally.
// 2. Empty selector: finds active sessions for repoRoot; 0 -> ErrNoActiveSession, 1 -> returns it, >=2 -> AmbiguousSessionError.
func (s *Store) ResolveSession(ctx context.Context, selector, repoRoot string) (*Session, error) {
	selector = strings.TrimSpace(selector)
	if selector != "" {
		// Exact ID match.
		if sess, err := s.GetSession(ctx, selector); err == nil {
			return sess, nil
		}
		// Exact active name match in repoRoot.
		if repoRoot != "" {
			var id string
			err := s.db.QueryRowContext(
				ctx,
				`SELECT id FROM hive_sessions WHERE repo_root = ? AND name = ? AND status = 'active' LIMIT 1`,
				repoRoot, selector,
			).Scan(&id)
			if err == nil {
				return s.GetSession(ctx, id)
			}
		}
		// Unique ID prefix or exact name match across repoRoot (or globally if repoRoot empty).
		all, err := s.ListSessions(ctx, repoRoot, repoRoot == "")
		if err != nil {
			return nil, err
		}
		var matches []Session
		for _, cand := range all {
			if cand.Name == selector || strings.HasPrefix(cand.ID, selector) {
				matches = append(matches, cand)
			}
		}
		if len(matches) == 0 && repoRoot != "" {
			// Fallback to global search by explicit selector so `hive board -s <id_or_name>` works from any dir.
			globalAll, gerr := s.ListSessions(ctx, "", true)
			if gerr != nil {
				return nil, gerr
			}
			for _, cand := range globalAll {
				if cand.Name == selector || strings.HasPrefix(cand.ID, selector) {
					matches = append(matches, cand)
				}
			}
		}
		if len(matches) == 1 {
			return &matches[0], nil
		}
		if len(matches) > 1 {
			return nil, &AmbiguousSessionError{RepoRoot: repoRoot, Candidates: matches}
		}
		return nil, fmt.Errorf("%w: %q", ErrSessionNotFound, selector)
	}

	// No selector: strictly inspect active sessions for repoRoot.
	all, err := s.ListSessions(ctx, repoRoot, false)
	if err != nil {
		return nil, err
	}
	var active []Session
	for _, cand := range all {
		if cand.Status == "active" {
			active = append(active, cand)
		}
	}
	switch len(active) {
	case 0:
		return nil, fmt.Errorf("%w (%s)", ErrNoActiveSession, repoRoot)
	case 1:
		return &active[0], nil
	default:
		return nil, &AmbiguousSessionError{RepoRoot: repoRoot, Candidates: active}
	}
}

// RenameSession updates a Hive Session's display name while enforcing uniqueness among active
// sessions within the same `repo_root`.
func (s *Store) RenameSession(ctx context.Context, sessionID, newName string) (*Session, error) {
	sid := strings.TrimSpace(sessionID)
	cleanName := strings.TrimSpace(newName)
	if sid == "" {
		return nil, fmt.Errorf("session_id 不能为空")
	}
	if cleanName == "" {
		return nil, fmt.Errorf("会话名称不能为空")
	}

	cur, err := s.GetSession(ctx, sid)
	if err != nil {
		return nil, err
	}
	if cur.Name == cleanName {
		return cur, nil
	}

	nowUnix := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if cur.Status == "active" {
		var conflictID string
		qerr := tx.QueryRowContext(
			ctx,
			`SELECT id FROM hive_sessions WHERE repo_root = ? AND name = ? AND status = 'active' AND id != ? LIMIT 1`,
			cur.RepoRoot, cleanName, sid,
		).Scan(&conflictID)
		if qerr == nil && conflictID != "" {
			return nil, fmt.Errorf("同项目下已存在名为 %q 的活跃会话", cleanName)
		}
	}

	res, err := tx.ExecContext(
		ctx,
		`UPDATE hive_sessions SET name = ?, updated_at = ? WHERE id = ?`,
		cleanName, nowUnix, sid,
	)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, fmt.Errorf("同项目下已存在名为 %q 的活跃会话", cleanName)
		}
		return nil, fmt.Errorf("rename session %s: %w", sid, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return nil, ErrSessionNotFound
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetSession(ctx, sid)
}

// ArchiveSession marks a Hive Session as archived and releases its write lease (freeing main tree).
func (s *Store) ArchiveSession(ctx context.Context, sessionID string) error {
	nowUnix := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(
		ctx,
		`UPDATE hive_sessions SET status = 'archived', updated_at = ? WHERE id = ?`,
		nowUnix, sessionID,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrSessionNotFound
	}
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE write_leases SET status = 'released', holder_pid = 0, updated_at = ? WHERE session_id = ?`,
		nowUnix, sessionID,
	); err != nil {
		return err
	}
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE members SET state = 'hibernated', state_reason = 'session archived', active_turn_pid = 0 WHERE session_id = ? AND state != 'killed'`,
		sessionID,
	); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteSession permanently deletes a Hive Session and cascades strictly to its own members,
// board_posts, write_leases, turns, and turn_events.
func (s *Store) DeleteSession(ctx context.Context, sessionID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `DELETE FROM agent_session_bindings WHERE hive_session_id = ?`, sessionID); err != nil {
		return fmt.Errorf("delete session bindings %s: %w", sessionID, err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM hive_sessions WHERE id = ?`, sessionID)
	if err != nil {
		return fmt.Errorf("delete session %s: %w", sessionID, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrSessionNotFound
	}
	return tx.Commit()
}

// GetSessionStatus returns full status snapshot (session, primary lease, all sub-repo leases, members, last 5 posts).
func (s *Store) GetSessionStatus(ctx context.Context, sessionID string) (*SessionStatus, error) {
	sess, err := s.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	lease, err := s.GetLease(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	leases, err := s.ListLeases(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	members, err := s.ListMembers(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	recent, err := s.ReadPosts(ctx, ReadPostsInput{
		SessionID: sessionID,
		SinceSeq:  0,
		Limit:     5,
		FullBody:  true,
	})
	if err != nil {
		return nil, err
	}
	return &SessionStatus{
		Session:     *sess,
		Lease:       *lease,
		Leases:      leases,
		Members:     members,
		RecentPosts: recent,
	}, nil
}

// UpdateSessionPlan validates and persists structured plan_json for a Hive Session.
func (s *Store) UpdateSessionPlan(ctx context.Context, sessionID, planJSON string) (*Session, error) {
	trimmed := strings.TrimSpace(planJSON)
	if trimmed == "" {
		trimmed = "{}"
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		return nil, fmt.Errorf("invalid plan_json: %w", err)
	}
	canonical, err := json.Marshal(obj)
	if err != nil {
		return nil, fmt.Errorf("marshal plan_json: %w", err)
	}
	res, err := s.db.ExecContext(
		ctx,
		`UPDATE hive_sessions SET plan_json = ?, updated_at = ? WHERE id = ?`,
		string(canonical), time.Now().Unix(), sessionID,
	)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrSessionNotFound
	}
	return s.GetSession(ctx, sessionID)
}
