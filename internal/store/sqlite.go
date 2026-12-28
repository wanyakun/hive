package store

import (
    "database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

const schemaDDL = `
CREATE TABLE IF NOT EXISTS hive_sessions (
    id             TEXT PRIMARY KEY,
    name           TEXT NOT NULL,
    repo_root      TEXT NOT NULL,
    mode           TEXT NOT NULL DEFAULT 'team',
    sub_repos_json TEXT NOT NULL DEFAULT '[]',
    phase          TEXT NOT NULL DEFAULT 'PLANNING',
    verdict        TEXT NOT NULL DEFAULT 'IN_PROGRESS',
    plan_json      TEXT NOT NULL DEFAULT '{}',
    status         TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'archived')),
    created_at     INTEGER NOT NULL,
    updated_at     INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_sessions_active_name
    ON hive_sessions(repo_root, name) WHERE status = 'active';
CREATE INDEX IF NOT EXISTS idx_sessions_repo_status
    ON hive_sessions(repo_root, status);

CREATE TABLE IF NOT EXISTS members (
    session_id         TEXT NOT NULL REFERENCES hive_sessions(id) ON DELETE CASCADE,
    name               TEXT NOT NULL,
    role               TEXT NOT NULL CHECK (role IN ('coordinator', 'worker', 'verifier', 'monitor')),
    driver             TEXT NOT NULL CHECK (driver IN ('agy', 'codex', 'claude')),
    model              TEXT NOT NULL DEFAULT '',
    native_session_id  TEXT UNIQUE,
    checkin_token      TEXT NOT NULL DEFAULT '',
    workspace_mode     TEXT NOT NULL CHECK (workspace_mode IN ('readonly', 'inherit', 'worktree')),
    worktree_path      TEXT NOT NULL DEFAULT '',
    branch_name        TEXT NOT NULL DEFAULT '',
    state              TEXT NOT NULL DEFAULT 'waiting'
                       CHECK (state IN ('waiting', 'working', 'hibernated', 'attached', 'failed', 'killed')),
    state_reason       TEXT NOT NULL DEFAULT '',
    last_read_seq      INTEGER NOT NULL DEFAULT 0,
    active_turn_id     TEXT NOT NULL DEFAULT '',
    active_turn_pid    INTEGER NOT NULL DEFAULT 0,
    created_by         TEXT NOT NULL DEFAULT 'human' CHECK (created_by IN ('human', 'coord', 'template')),
    ttl_expires_at     INTEGER,
    last_heartbeat_at  INTEGER NOT NULL,
    created_at         INTEGER NOT NULL,
    PRIMARY KEY (session_id, name)
);

CREATE TABLE IF NOT EXISTS board_posts (
    session_id    TEXT NOT NULL REFERENCES hive_sessions(id) ON DELETE CASCADE,
    seq           INTEGER NOT NULL,
    author        TEXT NOT NULL,
    mentions_json TEXT NOT NULL DEFAULT '[]',
    type          TEXT NOT NULL CHECK (type IN (
                      'BRIEF', 'PATCH', 'REVIEW', 'TELEMETRY',
                      'DECISION', 'QUESTION', 'HUMAN_STEER', 'SYSTEM_ALERT'
                  )),
    title         TEXT NOT NULL,
    body          TEXT NOT NULL,
    verdict       TEXT NOT NULL DEFAULT '',
    commit_sha    TEXT NOT NULL DEFAULT '',
    lock_after    TEXT NOT NULL DEFAULT '',
    review_round  INTEGER NOT NULL DEFAULT 1,
    created_at    INTEGER NOT NULL,
    PRIMARY KEY (session_id, seq)
);

CREATE TABLE IF NOT EXISTS write_leases (
    session_id     TEXT PRIMARY KEY REFERENCES hive_sessions(id) ON DELETE CASCADE,
    repo_root      TEXT NOT NULL,
    uses_main_tree INTEGER NOT NULL DEFAULT 0 CHECK (uses_main_tree IN (0, 1)),
    owner_member   TEXT NOT NULL DEFAULT '',
    holder_pid     INTEGER NOT NULL DEFAULT 0,
    status         TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'stale_alert', 'released')),
    updated_at     INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_main_tree_exclusive
    ON write_leases(repo_root) WHERE uses_main_tree = 1 AND status != 'released';

CREATE TABLE IF NOT EXISTS turns (
    id            TEXT PRIMARY KEY,
    session_id    TEXT NOT NULL REFERENCES hive_sessions(id) ON DELETE CASCADE,
    member_name   TEXT NOT NULL,
    trigger_seq   INTEGER NOT NULL DEFAULT 0,
    driver        TEXT NOT NULL,
    model         TEXT NOT NULL DEFAULT '',
    pid           INTEGER NOT NULL DEFAULT 0,
    status        TEXT NOT NULL CHECK (status IN ('running', 'ok', 'error', 'timeout', 'quota_halted', 'cancelled')),
    tokens_in     INTEGER NOT NULL DEFAULT 0,
    tokens_out    INTEGER NOT NULL DEFAULT 0,
    error_msg     TEXT NOT NULL DEFAULT '',
    started_at    INTEGER NOT NULL,
    finished_at   INTEGER
);
CREATE INDEX IF NOT EXISTS idx_turns_session_member ON turns(session_id, member_name, started_at DESC);

CREATE TABLE IF NOT EXISTS turn_events (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id   TEXT NOT NULL REFERENCES hive_sessions(id) ON DELETE CASCADE,
    turn_id      TEXT NOT NULL REFERENCES turns(id) ON DELETE CASCADE,
    member_name  TEXT NOT NULL,
    kind         TEXT NOT NULL CHECK (kind IN (
                     'turn_start', 'thinking', 'text', 'tool_call',
                     'tool_result', 'quota_halt', 'error', 'turn_end'
                 )),
    summary      TEXT NOT NULL DEFAULT '',
    detail       TEXT NOT NULL DEFAULT '',
    created_at   INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_events_session_member ON turn_events(session_id, member_name, id DESC);
`

// Store wraps SQLite WAL persistence for all Hive Sessions.
type Store struct {
	db *sql.DB
}

// Open initializes the SQLite WAL database and runs idempotent schema migrations.
func Open(dbPath string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return nil, fmt.Errorf("mkdir db dir: %w", err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("sql open sqlite: %w", err)
	}
	// Single writer connection keeps SQLite transactions completely free of SQLITE_BUSY races.
	db.SetMaxOpenConns(1)

	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA foreign_keys=ON;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA synchronous=NORMAL;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("exec %q: %w", p, err)
		}
	}
	if _, err := db.Exec(schemaDDL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("apply schema DDL: %w", err)
	}
	// Idempotent migration: widen legacy members.driver CHECK constraint to include 'claude'.
	if err := migrateMembersDriverCheck(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate members driver check: %w", err)
	}
	// Idempotent migration: add mode and sub_repos_json columns to hive_sessions.
	if err := migrateSessionsModeAndSubRepos(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate sessions mode and sub_repos: %w", err)
	}
	// Idempotent migration: clear legacy invalid hardcoded model ID so CLI default model is inherited.
	_, _ = db.Exec(`UPDATE members SET model = '' WHERE model = 'gemini-neon-high';`)
	return &Store{db: db}, nil
}

func migrateSessionsModeAndSubRepos(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA table_info(hive_sessions)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	cols := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return err
		}
		cols[strings.ToLower(strings.TrimSpace(name))] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !cols["mode"] {
		if _, err := db.Exec(`ALTER TABLE hive_sessions ADD COLUMN mode TEXT NOT NULL DEFAULT 'team';`); err != nil {
			return err
		}
	}
	if !cols["sub_repos_json"] {
		if _, err := db.Exec(`ALTER TABLE hive_sessions ADD COLUMN sub_repos_json TEXT NOT NULL DEFAULT '[]';`); err != nil {
			return err
		}
	}
	return nil
}

func migrateMembersDriverCheck(db *sql.DB) error {
	var tableSQL string
	if err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='members'`).Scan(&tableSQL); err != nil {
		return nil
	}
	if strings.Contains(tableSQL, "'claude'") {
		return nil
	}
	if _, err := db.Exec(`PRAGMA foreign_keys=OFF;`); err != nil {
		return err
	}
	defer func() { _, _ = db.Exec(`PRAGMA foreign_keys=ON;`) }()

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmts := []string{
		`CREATE TABLE members_migrated (
    session_id         TEXT NOT NULL REFERENCES hive_sessions(id) ON DELETE CASCADE,
    name               TEXT NOT NULL,
    role               TEXT NOT NULL CHECK (role IN ('coordinator', 'worker', 'verifier', 'monitor')),
    driver             TEXT NOT NULL CHECK (driver IN ('agy', 'codex', 'claude')),
    model              TEXT NOT NULL DEFAULT '',
    native_session_id  TEXT UNIQUE,
    checkin_token      TEXT NOT NULL DEFAULT '',
    workspace_mode     TEXT NOT NULL CHECK (workspace_mode IN ('readonly', 'inherit', 'worktree')),
    worktree_path      TEXT NOT NULL DEFAULT '',
    branch_name        TEXT NOT NULL DEFAULT '',
    state              TEXT NOT NULL DEFAULT 'waiting'
                       CHECK (state IN ('waiting', 'working', 'hibernated', 'attached', 'failed', 'killed')),
    state_reason       TEXT NOT NULL DEFAULT '',
    last_read_seq      INTEGER NOT NULL DEFAULT 0,
    active_turn_id     TEXT NOT NULL DEFAULT '',
    active_turn_pid    INTEGER NOT NULL DEFAULT 0,
    created_by         TEXT NOT NULL DEFAULT 'human' CHECK (created_by IN ('human', 'coord', 'template')),
    ttl_expires_at     INTEGER,
    last_heartbeat_at  INTEGER NOT NULL,
    created_at         INTEGER NOT NULL,
    PRIMARY KEY (session_id, name)
);`,
		`INSERT INTO members_migrated SELECT * FROM members;`,
		`DROP TABLE members;`,
		`ALTER TABLE members_migrated RENAME TO members;`,
	}
	for _, stmt := range stmts {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Close closes the underlying database connection.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}
