package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

const MaxTurnEventsPerMember = 500

type StartTurnInput struct {
	SessionID  string
	MemberName string
	TriggerSeq int
	Driver     string
	Model      string
}

type FinishTurnInput struct {
	SessionID       string
	TurnID          string
	MemberName      string
	Status          string // ok | error | timeout | quota_halted | cancelled
	TokensIn        int
	TokensOut       int
	ErrorMsg        string
	NextMemberState string // waiting | hibernated | failed | killed
	StateReason     string
	AdvanceReadSeq  int
}

func generateTurnID(now time.Time) string {
	return fmt.Sprintf("trn_%d_%s", now.Unix(), randomHex(3))
}

// StartTurn creates a running turn record and transitions the member to working.
func (s *Store) StartTurn(ctx context.Context, in StartTurnInput) (*Turn, error) {
	now := time.Now()
	nowUnix := now.Unix()
	tid := generateTurnID(now)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var curState string
	if err := tx.QueryRowContext(
		ctx,
		`SELECT state FROM members WHERE session_id = ? AND name = ?`,
		in.SessionID, in.MemberName,
	).Scan(&curState); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrMemberNotFound
		}
		return nil, err
	}
	if curState == "killed" || curState == "hibernated" {
		return nil, fmt.Errorf("member @%s is %s; cannot start headless turn", in.MemberName, curState)
	}

	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO turns (id, session_id, member_name, trigger_seq, driver, model, pid, status, tokens_in, tokens_out, error_msg, started_at)
		 VALUES (?, ?, ?, ?, ?, ?, 0, 'running', 0, 0, '', ?)`,
		tid, in.SessionID, in.MemberName, in.TriggerSeq, in.Driver, in.Model, nowUnix,
	); err != nil {
		return nil, fmt.Errorf("insert turn: %w", err)
	}

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE members
		 SET state = 'working', state_reason = '', active_turn_id = ?, active_turn_pid = 0, last_heartbeat_at = ?
		 WHERE session_id = ? AND name = ?`,
		tid, nowUnix, in.SessionID, in.MemberName,
	); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return &Turn{
		ID:         tid,
		SessionID:  in.SessionID,
		MemberName: in.MemberName,
		TriggerSeq: in.TriggerSeq,
		Driver:     in.Driver,
		Model:      in.Model,
		Status:     "running",
		StartedAt:  nowUnix,
	}, nil
}

// BindTurnPID binds the OS PID of a running headless turn to turns, members, and write_leases (if owner).
func (s *Store) BindTurnPID(ctx context.Context, sessionID, turnID, memberName string, pid int) error {
	nowUnix := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE turns SET pid = ? WHERE id = ? AND session_id = ?`,
		pid, turnID, sessionID,
	); err != nil {
		return err
	}
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE members SET active_turn_pid = ?, last_heartbeat_at = ? WHERE session_id = ? AND name = ? AND active_turn_id = ?`,
		pid, nowUnix, sessionID, memberName, turnID,
	); err != nil {
		return err
	}
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE write_leases SET holder_pid = ?, status = 'active', updated_at = ? WHERE session_id = ? AND owner_member = ? AND status != 'released'`,
		pid, nowUnix, sessionID, memberName,
	); err != nil {
		return err
	}
	return tx.Commit()
}

// AppendTurnEvent persists a normalized TurnEvent and prunes older events beyond MaxTurnEventsPerMember.
func (s *Store) AppendTurnEvent(ctx context.Context, ev TurnEvent) (*TurnEvent, error) {
	nowUnix := ev.CreatedAt
	if nowUnix <= 0 {
		nowUnix = time.Now().Unix()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(
		ctx,
		`INSERT INTO turn_events (session_id, turn_id, member_name, kind, summary, detail, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		ev.SessionID, ev.TurnID, ev.MemberName, ev.Kind, ev.Summary, ev.Detail, nowUnix,
	)
	if err != nil {
		return nil, fmt.Errorf("insert turn_event: %w", err)
	}
	id, _ := res.LastInsertId()

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE members SET last_heartbeat_at = ? WHERE session_id = ? AND name = ?`,
		nowUnix, ev.SessionID, ev.MemberName,
	); err != nil {
		return nil, err
	}

	// Keep the latest MaxTurnEventsPerMember events per (session_id, member_name).
	_, _ = tx.ExecContext(
		ctx,
		`DELETE FROM turn_events
		 WHERE session_id = ? AND member_name = ? AND id <= (
		     SELECT id FROM turn_events
		     WHERE session_id = ? AND member_name = ?
		     ORDER BY id DESC
		     LIMIT 1 OFFSET ?
		 )`,
		ev.SessionID, ev.MemberName, ev.SessionID, ev.MemberName, MaxTurnEventsPerMember,
	)

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	ev.ID = id
	ev.CreatedAt = nowUnix
	return &ev, nil
}

// FinishTurn completes a turn, clears active_turn pointers, advances read cursor if needed,
// and updates member state without clobbering external hibernated/killed/attached transitions.
func (s *Store) FinishTurn(ctx context.Context, in FinishTurnInput) (*Turn, *Member, error) {
	nowUnix := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE turns
		 SET status = ?, tokens_in = ?, tokens_out = ?, error_msg = ?, finished_at = ?
		 WHERE id = ? AND session_id = ?`,
		in.Status, in.TokensIn, in.TokensOut, in.ErrorMsg, nowUnix, in.TurnID, in.SessionID,
	); err != nil {
		return nil, nil, err
	}

	var curState string
	var curReason string
	var curReadSeq int
	if err := tx.QueryRowContext(
		ctx,
		`SELECT state, state_reason, last_read_seq FROM members WHERE session_id = ? AND name = ?`,
		in.SessionID, in.MemberName,
	).Scan(&curState, &curReason, &curReadSeq); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil, ErrMemberNotFound
		}
		return nil, nil, err
	}

	nextState := curState
	nextReason := curReason
	isCircuitBreakerReason := func(r string) bool {
		return r == "oom_circuit_breaker" || r == "swap_pressure_guard" || r == "low_disk_swap_guard"
	}
	preserveExistingBreaker := curState == "failed" && isCircuitBreakerReason(curReason) &&
		in.NextMemberState != "killed" && !isCircuitBreakerReason(in.StateReason)
	forceState := in.NextMemberState == "hibernated" || in.NextMemberState == "failed" || in.NextMemberState == "killed"
	if !preserveExistingBreaker && (curState == "working" || (forceState && curState != "killed")) {
		if in.NextMemberState != "" {
			nextState = in.NextMemberState
			nextReason = in.StateReason
		} else {
			nextState = "waiting"
			nextReason = ""
		}
	}
	nextReadSeq := curReadSeq
	if in.AdvanceReadSeq > nextReadSeq {
		nextReadSeq = in.AdvanceReadSeq
	}

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE members
		 SET state = ?, state_reason = ?, active_turn_id = '', active_turn_pid = 0,
		     last_read_seq = ?, last_heartbeat_at = ?
		 WHERE session_id = ? AND name = ?`,
		nextState, nextReason, nextReadSeq, nowUnix, in.SessionID, in.MemberName,
	); err != nil {
		return nil, nil, err
	}

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE write_leases SET holder_pid = 0, updated_at = ? WHERE session_id = ? AND owner_member = ? AND holder_pid != 0`,
		nowUnix, in.SessionID, in.MemberName,
	); err != nil {
		return nil, nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}

	turn, err := s.GetTurn(ctx, in.SessionID, in.TurnID)
	if err != nil {
		return nil, nil, err
	}
	member, err := s.GetMember(ctx, in.SessionID, in.MemberName)
	if err != nil {
		return nil, nil, err
	}
	return turn, member, nil
}

// GetTurn fetches a turn by session_id and turn id.
func (s *Store) GetTurn(ctx context.Context, sessionID, turnID string) (*Turn, error) {
	var t Turn
	var finished sql.NullInt64
	err := s.db.QueryRowContext(
		ctx,
		`SELECT id, session_id, member_name, trigger_seq, driver, model, pid, status, tokens_in, tokens_out, error_msg, started_at, finished_at
		 FROM turns WHERE session_id = ? AND id = ?`,
		sessionID, turnID,
	).Scan(&t.ID, &t.SessionID, &t.MemberName, &t.TriggerSeq, &t.Driver, &t.Model, &t.PID, &t.Status, &t.TokensIn, &t.TokensOut, &t.ErrorMsg, &t.StartedAt, &finished)
	if err != nil {
		return nil, err
	}
	if finished.Valid {
		v := finished.Int64
		t.FinishedAt = &v
	}
	return &t, nil
}

// ListTurns lists recent turns for a member (or all members in sessionID if memberName is empty).
func (s *Store) ListTurns(ctx context.Context, sessionID, memberName string, limit int) ([]Turn, error) {
	if limit <= 0 {
		limit = 20
	}
	var (
		rows *sql.Rows
		err  error
	)
	if memberName != "" {
		rows, err = s.db.QueryContext(
			ctx,
			`SELECT id, session_id, member_name, trigger_seq, driver, model, pid, status, tokens_in, tokens_out, error_msg, started_at, finished_at
			 FROM turns WHERE session_id = ? AND member_name = ?
			 ORDER BY started_at DESC LIMIT ?`,
			sessionID, memberName, limit,
		)
	} else {
		rows, err = s.db.QueryContext(
			ctx,
			`SELECT id, session_id, member_name, trigger_seq, driver, model, pid, status, tokens_in, tokens_out, error_msg, started_at, finished_at
			 FROM turns WHERE session_id = ?
			 ORDER BY started_at DESC LIMIT ?`,
			sessionID, limit,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Turn
	for rows.Next() {
		var t Turn
		var finished sql.NullInt64
		if err := rows.Scan(&t.ID, &t.SessionID, &t.MemberName, &t.TriggerSeq, &t.Driver, &t.Model, &t.PID, &t.Status, &t.TokensIn, &t.TokensOut, &t.ErrorMsg, &t.StartedAt, &finished); err != nil {
			return nil, err
		}
		if finished.Valid {
			v := finished.Int64
			t.FinishedAt = &v
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListTurnEvents returns structured turn events ordered by id ASC (if limit > 0, returns the latest limit events in ASC order).
func (s *Store) ListTurnEvents(ctx context.Context, sessionID, memberName string, sinceID int64, limit int) ([]TurnEvent, error) {
	if limit <= 0 {
		limit = 100
	}
	var (
		rows *sql.Rows
		err  error
	)
	if memberName != "" {
		if sinceID > 0 {
			rows, err = s.db.QueryContext(
				ctx,
				`SELECT id, session_id, turn_id, member_name, kind, summary, detail, created_at
				 FROM turn_events
				 WHERE session_id = ? AND member_name = ? AND id > ?
				 ORDER BY id ASC LIMIT ?`,
				sessionID, memberName, sinceID, limit,
			)
		} else {
			rows, err = s.db.QueryContext(
				ctx,
				`SELECT id, session_id, turn_id, member_name, kind, summary, detail, created_at
				 FROM (
				     SELECT id, session_id, turn_id, member_name, kind, summary, detail, created_at
				     FROM turn_events
				     WHERE session_id = ? AND member_name = ?
				     ORDER BY id DESC LIMIT ?
				 ) ORDER BY id ASC`,
				sessionID, memberName, limit,
			)
		}
	} else {
		if sinceID > 0 {
			rows, err = s.db.QueryContext(
				ctx,
				`SELECT id, session_id, turn_id, member_name, kind, summary, detail, created_at
				 FROM turn_events
				 WHERE session_id = ? AND id > ?
				 ORDER BY id ASC LIMIT ?`,
				sessionID, sinceID, limit,
			)
		} else {
			rows, err = s.db.QueryContext(
				ctx,
				`SELECT id, session_id, turn_id, member_name, kind, summary, detail, created_at
				 FROM (
				     SELECT id, session_id, turn_id, member_name, kind, summary, detail, created_at
				     FROM turn_events
				     WHERE session_id = ?
				     ORDER BY id DESC LIMIT ?
				 ) ORDER BY id ASC`,
				sessionID, limit,
			)
		}
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []TurnEvent
	for rows.Next() {
		var ev TurnEvent
		if err := rows.Scan(&ev.ID, &ev.SessionID, &ev.TurnID, &ev.MemberName, &ev.Kind, &ev.Summary, &ev.Detail, &ev.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}
