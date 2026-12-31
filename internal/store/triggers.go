package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

func generateTriggerID(now time.Time) string {
	return fmt.Sprintf("trg_%s_%s", now.Format("20060102"), randomHex(4))
}

// CreateTrigger inserts a new session trigger (condition or cron) into session_triggers.
func (s *Store) CreateTrigger(ctx context.Context, in Trigger) (*Trigger, error) {
	in.SessionID = strings.TrimSpace(in.SessionID)
	if in.SessionID == "" {
		return nil, fmt.Errorf("session_id is required")
	}
	in.Kind = strings.ToLower(strings.TrimSpace(in.Kind))
	if in.Kind != "condition" && in.Kind != "cron" {
		return nil, fmt.Errorf("invalid trigger kind %q (allowed: condition, cron)", in.Kind)
	}
	in.Expr = strings.TrimSpace(in.Expr)
	if in.Expr == "" {
		return nil, fmt.Errorf("trigger expr is required")
	}

	// Ensure session exists before inserting trigger.
	var exists int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM hive_sessions WHERE id = ?`, in.SessionID).Scan(&exists); err != nil {
		return nil, err
	}
	if exists == 0 {
		return nil, ErrSessionNotFound
	}

	now := time.Now()
	nowUnix := now.Unix()
	if strings.TrimSpace(in.ID) == "" {
		in.ID = generateTriggerID(now)
	}
	in.Name = strings.TrimSpace(in.Name)
	in.WakeMember = strings.TrimPrefix(strings.TrimSpace(in.WakeMember), "@")
	if in.WakeMember == "" {
		in.WakeMember = "coord"
	}
	if in.IntervalSecs <= 0 {
		in.IntervalSecs = 30
	}
	if in.Kind == "condition" {
		if in.MaxRuns < 0 {
			// Negative sentinel (-1) explicitly requests continuous unlimited monitoring (persisted as 0).
			in.MaxRuns = 0
		} else if in.MaxRuns == 0 {
			// Preserve backward-compatible one-shot default when omitted.
			in.MaxRuns = 1
		}
	}
	if in.Status == "" {
		in.Status = "active"
	}
	switch in.Status {
	case "active", "fired", "expired", "cancelled":
	default:
		return nil, fmt.Errorf("invalid trigger status %q", in.Status)
	}
	if in.CreatedAt <= 0 {
		in.CreatedAt = nowUnix
	}
	if in.NextCheckAt <= 0 {
		in.NextCheckAt = nowUnix
	}
	if in.TimeoutSecs > 0 && in.ExpiresAt <= 0 {
		in.ExpiresAt = in.CreatedAt + int64(in.TimeoutSecs)
	}

	if _, err := s.db.ExecContext(
		ctx,
		`INSERT INTO session_triggers (
			id, session_id, kind, name, expr, interval_secs, timeout_secs,
			wake_member, wake_prompt, max_runs, run_count, status,
			last_checked_at, next_check_at, expires_at, last_result, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.ID, in.SessionID, in.Kind, in.Name, in.Expr, in.IntervalSecs, in.TimeoutSecs,
		in.WakeMember, in.WakePrompt, in.MaxRuns, in.RunCount, in.Status,
		in.LastCheckedAt, in.NextCheckAt, in.ExpiresAt, in.LastResult, in.CreatedAt,
	); err != nil {
		return nil, fmt.Errorf("insert session_trigger: %w", err)
	}
	return s.GetTrigger(ctx, in.SessionID, in.ID)
}

// GetTrigger retrieves a trigger by ID (optionally scoped to sessionID when non-empty).
func (s *Store) GetTrigger(ctx context.Context, sessionID, triggerID string) (*Trigger, error) {
	var row *sql.Row
	if strings.TrimSpace(sessionID) != "" {
		row = s.db.QueryRowContext(ctx, `
SELECT id, session_id, kind, name, expr, interval_secs, timeout_secs,
       wake_member, wake_prompt, max_runs, run_count, status,
       last_checked_at, next_check_at, expires_at, last_result, created_at
FROM session_triggers
WHERE session_id = ? AND id = ?`, strings.TrimSpace(sessionID), strings.TrimSpace(triggerID))
	} else {
		row = s.db.QueryRowContext(ctx, `
SELECT id, session_id, kind, name, expr, interval_secs, timeout_secs,
       wake_member, wake_prompt, max_runs, run_count, status,
       last_checked_at, next_check_at, expires_at, last_result, created_at
FROM session_triggers
WHERE id = ?`, strings.TrimSpace(triggerID))
	}
	trg, err := scanTrigger(row)
	if err == sql.ErrNoRows {
		return nil, ErrTriggerNotFound
	}
	if err != nil {
		return nil, err
	}
	return &trg, nil
}

// ListTriggers lists triggers for a session (or globally when sessionID is empty), optionally filtered by status.
func (s *Store) ListTriggers(ctx context.Context, sessionID, status string) ([]Trigger, error) {
	var clauses []string
	var args []any
	if sid := strings.TrimSpace(sessionID); sid != "" {
		clauses = append(clauses, "session_id = ?")
		args = append(args, sid)
	}
	if st := strings.TrimSpace(status); st != "" {
		clauses = append(clauses, "status = ?")
		args = append(args, st)
	}
	query := `
SELECT id, session_id, kind, name, expr, interval_secs, timeout_secs,
       wake_member, wake_prompt, max_runs, run_count, status,
       last_checked_at, next_check_at, expires_at, last_result, created_at
FROM session_triggers`
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += " ORDER BY created_at ASC, id ASC"

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Trigger
	for rows.Next() {
		trg, err := scanTrigger(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, trg)
	}
	return out, rows.Err()
}

// ListDueTriggers returns all active triggers across active Hive Sessions whose next_check_at <= nowUnix.
func (s *Store) ListDueTriggers(ctx context.Context, nowUnix int64) ([]Trigger, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT t.id, t.session_id, t.kind, t.name, t.expr, t.interval_secs, t.timeout_secs,
       t.wake_member, t.wake_prompt, t.max_runs, t.run_count, t.status,
       t.last_checked_at, t.next_check_at, t.expires_at, t.last_result, t.created_at
FROM session_triggers t
JOIN hive_sessions hs ON hs.id = t.session_id
WHERE hs.status = 'active' AND t.status = 'active' AND t.next_check_at <= ?
ORDER BY t.next_check_at ASC, t.id ASC`, nowUnix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Trigger
	for rows.Next() {
		trg, err := scanTrigger(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, trg)
	}
	return out, rows.Err()
}

// UpdateTriggerState atomically updates execution state for an active trigger.
// If the trigger was concurrently transitioned to a terminal state (e.g. cancelled),
// the row is left untouched and its current persisted state is returned.
func (s *Store) UpdateTriggerState(
	ctx context.Context,
	triggerID, status string,
	runCount int,
	lastCheckedAt, nextCheckAt int64,
	lastResult string,
) (*Trigger, error) {
	triggerID = strings.TrimSpace(triggerID)
	status = strings.TrimSpace(status)
	switch status {
	case "active", "fired", "expired", "cancelled":
	default:
		return nil, fmt.Errorf("invalid trigger status %q", status)
	}
	if _, err := s.db.ExecContext(
		ctx,
		`UPDATE session_triggers
		 SET status = ?, run_count = ?, last_checked_at = ?, next_check_at = ?, last_result = ?
		 WHERE id = ? AND status = 'active'`,
		status, runCount, lastCheckedAt, nextCheckAt, lastResult, triggerID,
	); err != nil {
		return nil, err
	}
	return s.GetTrigger(ctx, "", triggerID)
}

// CancelTrigger marks an active trigger as cancelled.
func (s *Store) CancelTrigger(ctx context.Context, sessionID, triggerID string) (*Trigger, error) {
	triggerID = strings.TrimSpace(triggerID)
	sessionID = strings.TrimSpace(sessionID)
	var (
		res sql.Result
		err error
	)
	if sessionID != "" {
		res, err = s.db.ExecContext(
			ctx,
			`UPDATE session_triggers SET status = 'cancelled' WHERE session_id = ? AND id = ?`,
			sessionID, triggerID,
		)
	} else {
		res, err = s.db.ExecContext(
			ctx,
			`UPDATE session_triggers SET status = 'cancelled' WHERE id = ?`,
			triggerID,
		)
	}
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrTriggerNotFound
	}
	return s.GetTrigger(ctx, sessionID, triggerID)
}

func scanTrigger(r rowScanner) (Trigger, error) {
	var t Trigger
	err := r.Scan(
		&t.ID, &t.SessionID, &t.Kind, &t.Name, &t.Expr, &t.IntervalSecs, &t.TimeoutSecs,
		&t.WakeMember, &t.WakePrompt, &t.MaxRuns, &t.RunCount, &t.Status,
		&t.LastCheckedAt, &t.NextCheckAt, &t.ExpiresAt, &t.LastResult, &t.CreatedAt,
	)
	if err != nil {
		return Trigger{}, err
	}
	return t, nil
}
