package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// GetLease returns the write lease for a Hive Session.
func (s *Store) GetLease(ctx context.Context, sessionID string) (*WriteLease, error) {
	var lease WriteLease
	var usesMain int
	err := s.db.QueryRowContext(
		ctx,
		`SELECT session_id, repo_root, uses_main_tree, owner_member, holder_pid, status, updated_at
		 FROM write_leases WHERE session_id = ?`,
		sessionID,
	).Scan(&lease.SessionID, &lease.RepoRoot, &usesMain, &lease.OwnerMember, &lease.HolderPID, &lease.Status, &lease.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, ErrSessionNotFound
	}
	if err != nil {
		return nil, err
	}
	lease.UsesMainTree = usesMain == 1
	return &lease, nil
}

// TransferLock transfers the session's code write lock between worker/verifier members.
// Hard-forbids transferring lock to coordinator or monitor roles.
func (s *Store) TransferLock(ctx context.Context, sessionID, actor, toMember, reason string) (*WriteLease, error) {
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

	var lease WriteLease
	var usesMain int
	if err := tx.QueryRowContext(
		ctx,
		`SELECT session_id, repo_root, uses_main_tree, owner_member, holder_pid, status, updated_at
		 FROM write_leases WHERE session_id = ?`,
		sessionID,
	).Scan(&lease.SessionID, &lease.RepoRoot, &usesMain, &lease.OwnerMember, &lease.HolderPID, &lease.Status, &lease.UpdatedAt); err != nil {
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
	if targetRole != "worker" && targetRole != "verifier" {
		return nil, fmt.Errorf("%w: 严禁将写锁赋予 %s 角色 (@%s)", ErrLockViolation, targetRole, toMember)
	}

	if actor != "human" {
		var actorRole string
		if err := tx.QueryRowContext(
			ctx,
			`SELECT role FROM members WHERE session_id = ? AND name = ?`,
			sessionID, actor,
		).Scan(&actorRole); err != nil {
			if err == sql.ErrNoRows {
				return nil, fmt.Errorf("%w: actor @%s", ErrMemberNotFound, actor)
			}
			return nil, err
		}
		if actorRole != "coordinator" && actor != lease.OwnerMember && lease.OwnerMember != "" {
			return nil, fmt.Errorf("%w: 当前写锁归 @%s 持有，@%s 无权调拨", ErrLockViolation, lease.OwnerMember, actor)
		}
	}

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE write_leases SET owner_member = ?, holder_pid = 0, status = 'active', updated_at = ? WHERE session_id = ?`,
		toMember, nowUnix, sessionID,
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

// MarkLeaseStale marks the session's write lease as stale_alert (e.g. holder process crashed or was SIGKILLed).
func (s *Store) MarkLeaseStale(ctx context.Context, sessionID string) (*WriteLease, error) {
	nowUnix := time.Now().Unix()
	res, err := s.db.ExecContext(
		ctx,
		`UPDATE write_leases SET status = 'stale_alert', holder_pid = 0, updated_at = ? WHERE session_id = ? AND status != 'released'`,
		nowUnix, sessionID,
	)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrSessionNotFound
	}
	return s.GetLease(ctx, sessionID)
}
