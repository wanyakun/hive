package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ResolveScopePath resolves a relative or contained absolute subdirectory path strictly within baseRoot,
// rejecting path traversal outside baseRoot.
func ResolveScopePath(baseRoot, scopePath string) (string, error) {
	base := normalizeRepoPath(baseRoot)
	raw := strings.TrimSpace(scopePath)
	if base == "" {
		return "", fmt.Errorf("base root is required for scope_path")
	}
	if raw == "" || raw == "." {
		return base, nil
	}
	var candidate string
	if filepath.IsAbs(raw) {
		candidate = filepath.Clean(raw)
	} else {
		candidate = filepath.Clean(filepath.Join(base, raw))
	}
	rel, err := filepath.Rel(base, candidate)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: scope_path %q 超出项目根目录 %s 边界", ErrPermissionDenied, scopePath, base)
	}
	return candidate, nil
}

func isStrictPathDescendant(inner, outer string) bool {
	ni := normalizeRepoPath(inner)
	no := normalizeRepoPath(outer)
	if ni == "" || no == "" || sameRepoPath(ni, no) {
		return false
	}
	if ri, ei := filepath.EvalSymlinks(ni); ei == nil {
		ni = filepath.Clean(ri)
	}
	if ro, eo := filepath.EvalSymlinks(no); eo == nil {
		no = filepath.Clean(ro)
	}
	if ni == no {
		return false
	}
	sep := string(filepath.Separator)
	if no == sep {
		return strings.HasPrefix(ni, sep)
	}
	return strings.HasPrefix(ni, no+sep)
}

func checkHierarchicalScopeConflictTx(
	ctx context.Context,
	q queryRower,
	sessionID string,
	primaryRepo string,
	subRepos []SubRepoSpec,
	targetScope string,
	targetOwner string,
) error {
	target := normalizeRepoPath(targetScope)
	if target == "" {
		return nil
	}
	subRepoSet := make(map[string]bool, len(subRepos))
	for _, sr := range subRepos {
		if p := subRepoEffectivePath(sr); p != "" && !sameRepoPath(p, primaryRepo) {
			subRepoSet[p] = true
		}
	}
	isSubRepo := func(p string) bool {
		np := normalizeRepoPath(p)
		if subRepoSet[np] {
			return true
		}
		for sr := range subRepoSet {
			if sameRepoPath(np, sr) {
				return true
			}
		}
		return false
	}

	rows, err := q.QueryContext(
		ctx,
		`SELECT repo_root, owner_member FROM write_leases
		 WHERE session_id = ? AND status != 'released' AND owner_member != '' AND owner_member != ?`,
		sessionID, targetOwner,
	)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var heldRoot, heldOwner string
		if scanErr := rows.Scan(&heldRoot, &heldOwner); scanErr != nil {
			return scanErr
		}
		if sameRepoPath(heldRoot, target) {
			continue
		}
		if isStrictPathDescendant(target, heldRoot) {
			if sameRepoPath(heldRoot, primaryRepo) && isSubRepo(target) {
				continue
			}
			return fmt.Errorf("%w: 目标目录 %s 与父目录写锁 %s（当前由 @%s 持有）存在层级路径冲突",
				ErrLockViolation, target, heldRoot, heldOwner)
		}
		if isStrictPathDescendant(heldRoot, target) {
			if sameRepoPath(target, primaryRepo) && isSubRepo(heldRoot) {
				continue
			}
			return fmt.Errorf("%w: 目标目录 %s 包含已被 @%s 锁定的子目录 %s，存在层级路径冲突",
				ErrLockViolation, target, heldOwner, heldRoot)
		}
	}
	return rows.Err()
}

func normalizeRepoPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

func sameRepoPath(a, b string) bool {
	na := normalizeRepoPath(a)
	nb := normalizeRepoPath(b)
	if na == "" || nb == "" {
		return false
	}
	if na == nb {
		return true
	}
	ra, ea := filepath.EvalSymlinks(na)
	rb, eb := filepath.EvalSymlinks(nb)
	if ea == nil && eb == nil && filepath.Clean(ra) == filepath.Clean(rb) {
		return true
	}
	return false
}

func subRepoEffectivePath(sr SubRepoSpec) string {
	if p := normalizeRepoPath(sr.EffectivePath); p != "" {
		return p
	}
	return normalizeRepoPath(sr.Path)
}

// resolveRepoTarget resolves a repo selector (empty, primary repo path, SubRepoSpec.Name,
// SubRepoSpec.Path, SubRepoSpec.EffectivePath, or basename) against session metadata.
func resolveRepoTarget(primaryRepoRoot string, subRepos []SubRepoSpec, selector string) (string, bool) {
	primary := normalizeRepoPath(primaryRepoRoot)
	sel := strings.TrimSpace(selector)
	if sel == "" {
		return primary, true
	}
	cleanSel := filepath.Clean(sel)
	if sel == primaryRepoRoot || cleanSel == primary || sameRepoPath(sel, primaryRepoRoot) {
		return primary, true
	}

	// Pass 1: exact or symlink-equivalent match on SubRepo Name, EffectivePath, or Path.
	for _, sr := range subRepos {
		eff := subRepoEffectivePath(sr)
		orig := normalizeRepoPath(sr.Path)
		if eff == "" {
			continue
		}
		if sr.Name != "" && sr.Name == sel {
			return eff, true
		}
		if cleanSel == eff || sameRepoPath(cleanSel, eff) || (orig != "" && (cleanSel == orig || sameRepoPath(cleanSel, orig))) {
			return eff, true
		}
	}

	// Pass 2: case-insensitive match on SubRepo Name or basename.
	for _, sr := range subRepos {
		eff := subRepoEffectivePath(sr)
		orig := normalizeRepoPath(sr.Path)
		if eff == "" {
			continue
		}
		if sr.Name != "" && strings.EqualFold(sr.Name, sel) {
			return eff, true
		}
		if filepath.Base(eff) == sel || (orig != "" && filepath.Base(orig) == sel) {
			return eff, true
		}
	}

	// Pass 3: primary repo basename fallback.
	if primary != "" && filepath.Base(primary) == sel {
		return primary, true
	}
	return cleanSel, false
}

type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// resolveLeaseRepoRoot resolves a selector for sessionID to the canonical repo_root key in write_leases.
// Returns (sessionPrimaryRepo, resolvedTargetRepo, matchedKnownRepo, err).
func resolveLeaseRepoRoot(ctx context.Context, q queryRower, sessionID, selector string) (string, string, bool, error) {
	var primaryRepo, subReposRaw string
	if err := q.QueryRowContext(
		ctx,
		`SELECT repo_root, COALESCE(sub_repos_json, '[]') FROM hive_sessions WHERE id = ?`,
		sessionID,
	).Scan(&primaryRepo, &subReposRaw); err != nil {
		if err == sql.ErrNoRows {
			return "", "", false, ErrSessionNotFound
		}
		return "", "", false, err
	}

	var subRepos []SubRepoSpec
	if strings.TrimSpace(subReposRaw) != "" && subReposRaw != "[]" {
		_ = json.Unmarshal([]byte(subReposRaw), &subRepos)
	}

	resolved, matched := resolveRepoTarget(primaryRepo, subRepos, selector)
	if matched {
		if resolved == normalizeRepoPath(primaryRepo) {
			return primaryRepo, primaryRepo, true, nil
		}
		return primaryRepo, resolved, true, nil
	}

	// Check if write_leases already has an entry matching selector directly (exact, clean, or basename).
	rows, err := q.QueryContext(ctx, `SELECT repo_root FROM write_leases WHERE session_id = ?`, sessionID)
	if err != nil {
		return primaryRepo, resolved, false, err
	}
	defer rows.Close()

	sel := strings.TrimSpace(selector)
	cleanSel := filepath.Clean(sel)
	var baseMatches []string
	for rows.Next() {
		var rr string
		if scanErr := rows.Scan(&rr); scanErr != nil {
			return primaryRepo, resolved, false, scanErr
		}
		if rr == sel || normalizeRepoPath(rr) == cleanSel || sameRepoPath(rr, sel) {
			return primaryRepo, rr, true, nil
		}
		if filepath.Base(rr) == sel {
			baseMatches = append(baseMatches, rr)
		}
	}
	if err := rows.Err(); err != nil {
		return primaryRepo, resolved, false, err
	}
	if len(baseMatches) == 1 {
		return primaryRepo, baseMatches[0], true, nil
	}

	// Pass 4: support scoped_dir subdirectory paths under primaryRepo (when existing on disk
	// or declared on any member's scope_path within this session).
	if sel != "" && primaryRepo != "" {
		if cand, serr := ResolveScopePath(primaryRepo, sel); serr == nil && cand != "" {
			if fi, statErr := os.Stat(cand); statErr == nil && fi.IsDir() {
				return primaryRepo, cand, true, nil
			}
			var scopeMatch int
			if mErr := q.QueryRowContext(
				ctx,
				`SELECT COUNT(*) FROM members WHERE session_id = ? AND scope_path != ''`,
				sessionID,
			).Scan(&scopeMatch); mErr == nil && scopeMatch > 0 {
				mRows, qErr := q.QueryContext(ctx, `SELECT scope_path, COALESCE(primary_repo, '') FROM members WHERE session_id = ? AND scope_path != ''`, sessionID)
				if qErr == nil {
					for mRows.Next() {
						var sp, pr string
						if mRows.Scan(&sp, &pr) == nil {
							base := primaryRepo
							if pr != "" {
								if r, ok := resolveRepoTarget(primaryRepo, subRepos, pr); ok && r != "" {
									base = r
								}
							}
							if resolvedMemberScope, rErr := ResolveScopePath(base, sp); rErr == nil && sameRepoPath(resolvedMemberScope, cand) {
								mRows.Close()
								return primaryRepo, cand, true, nil
							}
						}
					}
					mRows.Close()
				}
			}
		}
	}
	return primaryRepo, resolved, false, nil
}

// ListLeases returns all write leases for a Hive Session (primary repo first, then sub-repos sorted).
func (s *Store) ListLeases(ctx context.Context, sessionID string) ([]WriteLease, error) {
	var primaryRepo string
	if err := s.db.QueryRowContext(ctx, `SELECT repo_root FROM hive_sessions WHERE id = ?`, sessionID).Scan(&primaryRepo); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrSessionNotFound
		}
		return nil, err
	}

	rows, err := s.db.QueryContext(
		ctx,
		`SELECT session_id, repo_root, uses_main_tree, owner_member, holder_pid, status, updated_at
		 FROM write_leases
		 WHERE session_id = ?
		 ORDER BY CASE WHEN repo_root = ? THEN 0 ELSE 1 END, repo_root ASC`,
		sessionID, primaryRepo,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var leases []WriteLease
	for rows.Next() {
		var l WriteLease
		var usesMain int
		if err := rows.Scan(&l.SessionID, &l.RepoRoot, &usesMain, &l.OwnerMember, &l.HolderPID, &l.Status, &l.UpdatedAt); err != nil {
			return nil, err
		}
		l.UsesMainTree = usesMain == 1
		leases = append(leases, l)
	}
	return leases, rows.Err()
}

// GetRepoLease returns the write lease for a specific repository (or sub-repo name/path) in a Hive Session.
// An empty repoRoot resolves to the session's primary repository.
func (s *Store) GetRepoLease(ctx context.Context, sessionID, repoRoot string) (*WriteLease, error) {
	primaryRepo, targetRepo, matched, err := resolveLeaseRepoRoot(ctx, s.db, sessionID, repoRoot)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(repoRoot) != "" && !matched {
		return nil, fmt.Errorf("%w: 仓库 %q 在会话 %s 中不存在写锁", ErrLockViolation, repoRoot, sessionID)
	}

	var lease WriteLease
	var usesMain int
	err = s.db.QueryRowContext(
		ctx,
		`SELECT session_id, repo_root, uses_main_tree, owner_member, holder_pid, status, updated_at
		 FROM write_leases WHERE session_id = ? AND repo_root = ?`,
		sessionID, targetRepo,
	).Scan(&lease.SessionID, &lease.RepoRoot, &usesMain, &lease.OwnerMember, &lease.HolderPID, &lease.Status, &lease.UpdatedAt)
	if err == sql.ErrNoRows && strings.TrimSpace(repoRoot) == "" {
		// Fallback for edge cases where primary repo_root differs slightly from stored lease row.
		err = s.db.QueryRowContext(
			ctx,
			`SELECT session_id, repo_root, uses_main_tree, owner_member, holder_pid, status, updated_at
			 FROM write_leases WHERE session_id = ?
			 ORDER BY CASE WHEN repo_root = ? THEN 0 ELSE 1 END, repo_root ASC LIMIT 1`,
			sessionID, primaryRepo,
		).Scan(&lease.SessionID, &lease.RepoRoot, &usesMain, &lease.OwnerMember, &lease.HolderPID, &lease.Status, &lease.UpdatedAt)
	}
	if err == sql.ErrNoRows {
		if strings.TrimSpace(repoRoot) == "" {
			return nil, ErrSessionNotFound
		}
		return nil, fmt.Errorf("%w: 仓库 %q 在会话 %s 中不存在写锁", ErrLockViolation, repoRoot, sessionID)
	}
	if err != nil {
		return nil, err
	}
	lease.UsesMainTree = usesMain == 1
	return &lease, nil
}

// GetLease returns the primary repository write lease for a Hive Session (100% backwards compatible).
func (s *Store) GetLease(ctx context.Context, sessionID string) (*WriteLease, error) {
	return s.GetRepoLease(ctx, sessionID, "")
}

// TransferRepoLock transfers a specific repository's write lock between worker/verifier members.
// Supports matching repoRoot by SubRepoSpec.Name, Path, EffectivePath, or empty string for primary repo.
// Hard-forbids transferring lock to coordinator or monitor roles.
func (s *Store) TransferRepoLock(ctx context.Context, sessionID, repoRoot, actor, toMember, reason string) (*WriteLease, error) {
	actor = strings.TrimSpace(strings.TrimPrefix(actor, "@"))
	toMember = strings.TrimSpace(strings.TrimPrefix(toMember, "@"))
	if actor == "" {
		actor = "human"
	}
	if toMember == "" {
		return nil, fmt.Errorf("%w: target member is required", ErrLockViolation)
	}

	nowUnix := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	primaryRepo, targetRepo, matched, err := resolveLeaseRepoRoot(ctx, tx, sessionID, repoRoot)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(repoRoot) != "" && !matched {
		return nil, fmt.Errorf("%w: 仓库 %q 不属于当前 Hive Session %s", ErrLockViolation, repoRoot, sessionID)
	}

	var sessMode, sessGov, subReposRaw string
	if err := tx.QueryRowContext(
		ctx,
		`SELECT COALESCE(mode, 'team'), COALESCE(governance, ''), COALESCE(sub_repos_json, '[]') FROM hive_sessions WHERE id = ?`,
		sessionID,
	).Scan(&sessMode, &sessGov, &subReposRaw); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrSessionNotFound
		}
		return nil, err
	}
	var subRepos []SubRepoSpec
	if strings.TrimSpace(subReposRaw) != "" && subReposRaw != "[]" {
		_ = json.Unmarshal([]byte(subReposRaw), &subRepos)
	}
	effGov := strings.ToLower(strings.TrimSpace(sessGov))
	if effGov == "" && strings.EqualFold(strings.TrimSpace(sessMode), "solo") {
		effGov = "autonomous"
	}
	allowCoordLock := effGov == "cooperative" || effGov == "autonomous" || effGov == "open"

	var lease WriteLease
	var usesMain int
	err = tx.QueryRowContext(
		ctx,
		`SELECT session_id, repo_root, uses_main_tree, owner_member, holder_pid, status, updated_at
		 FROM write_leases WHERE session_id = ? AND repo_root = ?`,
		sessionID, targetRepo,
	).Scan(&lease.SessionID, &lease.RepoRoot, &usesMain, &lease.OwnerMember, &lease.HolderPID, &lease.Status, &lease.UpdatedAt)
	if err == sql.ErrNoRows && matched && targetRepo != "" {
		// Lazily initialize lease row for a registered sub-repo if not yet created.
		if _, ierr := tx.ExecContext(
			ctx,
			`INSERT INTO write_leases (session_id, repo_root, uses_main_tree, owner_member, holder_pid, status, updated_at)
			 VALUES (?, ?, 0, '', 0, 'active', ?)`,
			sessionID, targetRepo, nowUnix,
		); ierr != nil {
			return nil, ierr
		}
		lease = WriteLease{
			SessionID: sessionID,
			RepoRoot:  targetRepo,
			Status:    "active",
			UpdatedAt: nowUnix,
		}
		usesMain = 0
		err = nil
	}
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrSessionNotFound
		}
		return nil, err
	}
	lease.UsesMainTree = usesMain == 1

	var targetRole string
	if err := tx.QueryRowContext(
		ctx,
		`SELECT role FROM members WHERE session_id = ? AND name = ?`,
		sessionID, toMember,
	).Scan(&targetRole); err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("%w: target @%s", ErrMemberNotFound, toMember)
		}
		return nil, err
	}
	if targetRole != "worker" && targetRole != "verifier" && !(allowCoordLock && targetRole == "coordinator") {
		return nil, fmt.Errorf("%w: 严禁将写锁赋予 %s 角色 (@%s)", ErrLockViolation, targetRole, toMember)
	}

	if actor != "human" {
		var actorRole, actorCreatedBy, actorLifecycle string
		if err := tx.QueryRowContext(
			ctx,
			`SELECT role, COALESCE(created_by, ''), COALESCE(lifecycle, 'persistent') FROM members WHERE session_id = ? AND name = ?`,
			sessionID, actor,
		).Scan(&actorRole, &actorCreatedBy, &actorLifecycle); err != nil {
			if err == sql.ErrNoRows {
				return nil, fmt.Errorf("%w: actor @%s", ErrMemberNotFound, actor)
			}
			return nil, err
		}
		isLeadActor := actorRole == "coordinator" || (strings.EqualFold(strings.TrimSpace(sessMode), "solo") && actorCreatedBy == "human" && !strings.EqualFold(actorLifecycle, "ephemeral"))
		if !isLeadActor && actor != lease.OwnerMember && lease.OwnerMember != "" {
			return nil, fmt.Errorf("%w: 仓库 %s 当前写锁归 @%s 持有，@%s 无权调拨", ErrLockViolation, lease.RepoRoot, lease.OwnerMember, actor)
		}
	}

	if effGov != "open" {
		if err := checkHierarchicalScopeConflictTx(ctx, tx, sessionID, primaryRepo, subRepos, lease.RepoRoot, toMember); err != nil {
			return nil, err
		}
	}

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE write_leases SET owner_member = ?, holder_pid = 0, status = 'active', updated_at = ? WHERE session_id = ? AND repo_root = ?`,
		toMember, nowUnix, sessionID, lease.RepoRoot,
	); err != nil {
		return nil, err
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
	lease.OwnerMember = toMember
	lease.HolderPID = 0
	lease.Status = "active"
	lease.UpdatedAt = nowUnix
	return &lease, nil
}

// TransferLock transfers the session's primary repository write lock between worker/verifier members.
// Hard-forbids transferring lock to coordinator or monitor roles.
func (s *Store) TransferLock(ctx context.Context, sessionID, actor, toMember, reason string) (*WriteLease, error) {
	return s.TransferRepoLock(ctx, sessionID, "", actor, toMember, reason)
}

// MarkLeaseStale marks the session's primary write lease as stale_alert (e.g. holder process crashed or was SIGKILLed).
func (s *Store) MarkLeaseStale(ctx context.Context, sessionID string) (*WriteLease, error) {
	var primaryRepo string
	if err := s.db.QueryRowContext(ctx, `SELECT repo_root FROM hive_sessions WHERE id = ?`, sessionID).Scan(&primaryRepo); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrSessionNotFound
		}
		return nil, err
	}
	nowUnix := time.Now().Unix()
	res, err := s.db.ExecContext(
		ctx,
		`UPDATE write_leases SET status = 'stale_alert', holder_pid = 0, updated_at = ?
		 WHERE session_id = ? AND repo_root = ? AND status != 'released'`,
		nowUnix, sessionID, primaryRepo,
	)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrSessionNotFound
	}
	return s.GetLease(ctx, sessionID)
}

// MarkMemberLeasesStale marks all active write leases currently owned by memberName in sessionID as stale_alert.
func (s *Store) MarkMemberLeasesStale(ctx context.Context, sessionID, memberName string) ([]WriteLease, error) {
	memberName = strings.TrimPrefix(strings.TrimSpace(memberName), "@")
	if memberName == "" {
		return nil, nil
	}
	nowUnix := time.Now().Unix()
	if _, err := s.db.ExecContext(
		ctx,
		`UPDATE write_leases SET status = 'stale_alert', holder_pid = 0, updated_at = ?
		 WHERE session_id = ? AND owner_member = ? AND status != 'released'`,
		nowUnix, sessionID, memberName,
	); err != nil {
		return nil, err
	}
	all, err := s.ListLeases(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	var affected []WriteLease
	for _, l := range all {
		if l.OwnerMember == memberName && l.Status == "stale_alert" {
			affected = append(affected, l)
		}
	}
	return affected, nil
}
