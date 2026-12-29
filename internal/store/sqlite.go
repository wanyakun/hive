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
    governance     TEXT NOT NULL DEFAULT '',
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
    driver             TEXT NOT NULL CHECK (driver IN ('agy', 'codex', 'claude', 'gemini', 'opencode', 'acp')),
    model              TEXT NOT NULL DEFAULT '',
    native_session_id  TEXT UNIQUE,
    checkin_token      TEXT NOT NULL DEFAULT '',
    workspace_mode     TEXT NOT NULL CHECK (workspace_mode IN ('readonly', 'inherit', 'worktree', 'scoped_dir', 'external')),
    worktree_path      TEXT NOT NULL DEFAULT '',
    branch_name        TEXT NOT NULL DEFAULT '',
    state              TEXT NOT NULL DEFAULT 'waiting'
                       CHECK (state IN ('waiting', 'working', 'hibernated', 'attached', 'failed', 'killed', 'retired')),
    state_reason       TEXT NOT NULL DEFAULT '',
    last_read_seq      INTEGER NOT NULL DEFAULT 0,
    active_turn_id     TEXT NOT NULL DEFAULT '',
    active_turn_pid    INTEGER NOT NULL DEFAULT 0,
    created_by         TEXT NOT NULL DEFAULT 'human' CHECK (created_by IN ('human', 'coord', 'template', 'lead')),
    ttl_expires_at     INTEGER,
    last_heartbeat_at  INTEGER NOT NULL,
    created_at         INTEGER NOT NULL,
    primary_repo       TEXT NOT NULL DEFAULT '',
    remote_peer        TEXT NOT NULL DEFAULT '',
    lifecycle          TEXT NOT NULL DEFAULT 'persistent',
    scope_path         TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (session_id, name)
);

CREATE TABLE IF NOT EXISTS board_posts (
    session_id       TEXT NOT NULL REFERENCES hive_sessions(id) ON DELETE CASCADE,
    seq              INTEGER NOT NULL,
    author           TEXT NOT NULL,
    mentions_json    TEXT NOT NULL DEFAULT '[]',
    type             TEXT NOT NULL CHECK (type IN (
                         'BRIEF', 'PATCH', 'REVIEW', 'TELEMETRY',
                         'DECISION', 'QUESTION', 'HUMAN_STEER', 'SYSTEM_ALERT', 'PROGRESS', 'REPORT'
                     )),
    title            TEXT NOT NULL,
    body             TEXT NOT NULL,
    verdict          TEXT NOT NULL DEFAULT '',
    commit_sha       TEXT NOT NULL DEFAULT '',
    lock_after       TEXT NOT NULL DEFAULT '',
    review_round     INTEGER NOT NULL DEFAULT 1,
    created_at       INTEGER NOT NULL,
    lock_repo        TEXT NOT NULL DEFAULT '',
    commits_json     TEXT NOT NULL DEFAULT '{}',
    silent           INTEGER NOT NULL DEFAULT 0,
    ask_question     TEXT NOT NULL DEFAULT '',
    options_json     TEXT NOT NULL DEFAULT '[]',
    answered_option  TEXT NOT NULL DEFAULT '',
    answered_by_seq  INTEGER NOT NULL DEFAULT 0,
    untrusted_source TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (session_id, seq)
);

CREATE TABLE IF NOT EXISTS write_leases (
    session_id     TEXT NOT NULL REFERENCES hive_sessions(id) ON DELETE CASCADE,
    repo_root      TEXT NOT NULL,
    uses_main_tree INTEGER NOT NULL DEFAULT 0 CHECK (uses_main_tree IN (0, 1)),
    owner_member   TEXT NOT NULL DEFAULT '',
    holder_pid     INTEGER NOT NULL DEFAULT 0,
    status         TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'stale_alert', 'released')),
    updated_at     INTEGER NOT NULL,
    PRIMARY KEY (session_id, repo_root)
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_main_tree_exclusive
    ON write_leases(repo_root) WHERE uses_main_tree = 1 AND status != 'released';

CREATE TABLE IF NOT EXISTS session_triggers (
    id              TEXT PRIMARY KEY,
    session_id      TEXT NOT NULL REFERENCES hive_sessions(id) ON DELETE CASCADE,
    kind            TEXT NOT NULL CHECK (kind IN ('condition', 'cron')),
    name            TEXT NOT NULL DEFAULT '',
    expr            TEXT NOT NULL,
    interval_secs   INTEGER NOT NULL DEFAULT 30,
    timeout_secs    INTEGER NOT NULL DEFAULT 0,
    wake_member     TEXT NOT NULL DEFAULT 'coord',
    wake_prompt     TEXT NOT NULL DEFAULT '',
    max_runs        INTEGER NOT NULL DEFAULT 1,
    run_count       INTEGER NOT NULL DEFAULT 0,
    status          TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'fired', 'expired', 'cancelled')),
    last_checked_at INTEGER NOT NULL DEFAULT 0,
    next_check_at   INTEGER NOT NULL DEFAULT 0,
    expires_at      INTEGER NOT NULL DEFAULT 0,
    last_result     TEXT NOT NULL DEFAULT '',
    created_at      INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_triggers_status_next
    ON session_triggers(status, next_check_at);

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
	// Idempotent migration: widen members.driver CHECK and add primary_repo / remote_peer columns.
	if err := migrateMembersSchema(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate members schema: %w", err)
	}
	// Idempotent migration: upgrade write_leases PK from (session_id) to (session_id, repo_root).
	if err := migrateWriteLeasesCompositePK(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate write_leases composite pk: %w", err)
	}
	// Idempotent migration: widen board_posts.type CHECK (PROGRESS) and add multi-repo/silent/decision columns.
	if err := migrateBoardPostsSchema(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate board_posts schema: %w", err)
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

type tableColumnInfo struct {
	name string
	pk   int
}

func inspectTableColumns(db *sql.DB, tableName string) (map[string]tableColumnInfo, error) {
	rows, err := db.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, tableName))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	cols := make(map[string]tableColumnInfo)
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		key := strings.ToLower(strings.TrimSpace(name))
		cols[key] = tableColumnInfo{name: key, pk: pk}
	}
	return cols, rows.Err()
}

func migrateSessionsModeAndSubRepos(db *sql.DB) error {
	cols, err := inspectTableColumns(db, "hive_sessions")
	if err != nil {
		return err
	}
	if _, ok := cols["mode"]; !ok {
		if _, err := db.Exec(`ALTER TABLE hive_sessions ADD COLUMN mode TEXT NOT NULL DEFAULT 'team';`); err != nil {
			return err
		}
	}
	if _, ok := cols["sub_repos_json"]; !ok {
		if _, err := db.Exec(`ALTER TABLE hive_sessions ADD COLUMN sub_repos_json TEXT NOT NULL DEFAULT '[]';`); err != nil {
			return err
		}
	}
	if _, ok := cols["governance"]; !ok {
		if _, err := db.Exec(`ALTER TABLE hive_sessions ADD COLUMN governance TEXT NOT NULL DEFAULT '';`); err != nil {
			return err
		}
	}
	return nil
}

func migrateMembersSchema(db *sql.DB) error {
	var tableSQL string
	if err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='members'`).Scan(&tableSQL); err != nil {
		return nil
	}
	cols, err := inspectTableColumns(db, "members")
	if err != nil {
		return err
	}

	needsRebuild := !strings.Contains(tableSQL, "'claude'") ||
		!strings.Contains(tableSQL, "'gemini'") ||
		!strings.Contains(tableSQL, "'opencode'") ||
		!strings.Contains(tableSQL, "'acp'") ||
		!strings.Contains(tableSQL, "'scoped_dir'") ||
		!strings.Contains(tableSQL, "'retired'") ||
		!strings.Contains(tableSQL, "'lead'")

	if !needsRebuild {
		if _, ok := cols["primary_repo"]; !ok {
			if _, err := db.Exec(`ALTER TABLE members ADD COLUMN primary_repo TEXT NOT NULL DEFAULT '';`); err != nil {
				return err
			}
		}
		if _, ok := cols["remote_peer"]; !ok {
			if _, err := db.Exec(`ALTER TABLE members ADD COLUMN remote_peer TEXT NOT NULL DEFAULT '';`); err != nil {
				return err
			}
		}
		if _, ok := cols["lifecycle"]; !ok {
			if _, err := db.Exec(`ALTER TABLE members ADD COLUMN lifecycle TEXT NOT NULL DEFAULT 'persistent';`); err != nil {
				return err
			}
		}
		if _, ok := cols["scope_path"]; !ok {
			if _, err := db.Exec(`ALTER TABLE members ADD COLUMN scope_path TEXT NOT NULL DEFAULT '';`); err != nil {
				return err
			}
		}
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

	primaryRepoExpr := "''"
	if _, ok := cols["primary_repo"]; ok {
		primaryRepoExpr = "COALESCE(primary_repo, '')"
	}
	remotePeerExpr := "''"
	if _, ok := cols["remote_peer"]; ok {
		remotePeerExpr = "COALESCE(remote_peer, '')"
	}
	lifecycleExpr := "'persistent'"
	if _, ok := cols["lifecycle"]; ok {
		lifecycleExpr = "COALESCE(NULLIF(lifecycle, ''), 'persistent')"
	}
	scopePathExpr := "''"
	if _, ok := cols["scope_path"]; ok {
		scopePathExpr = "COALESCE(scope_path, '')"
	}

	stmts := []string{
		`CREATE TABLE members_migrated (
    session_id         TEXT NOT NULL REFERENCES hive_sessions(id) ON DELETE CASCADE,
    name               TEXT NOT NULL,
    role               TEXT NOT NULL CHECK (role IN ('coordinator', 'worker', 'verifier', 'monitor')),
    driver             TEXT NOT NULL CHECK (driver IN ('agy', 'codex', 'claude', 'gemini', 'opencode', 'acp')),
    model              TEXT NOT NULL DEFAULT '',
    native_session_id  TEXT UNIQUE,
    checkin_token      TEXT NOT NULL DEFAULT '',
    workspace_mode     TEXT NOT NULL CHECK (workspace_mode IN ('readonly', 'inherit', 'worktree', 'scoped_dir', 'external')),
    worktree_path      TEXT NOT NULL DEFAULT '',
    branch_name        TEXT NOT NULL DEFAULT '',
    state              TEXT NOT NULL DEFAULT 'waiting'
                       CHECK (state IN ('waiting', 'working', 'hibernated', 'attached', 'failed', 'killed', 'retired')),
    state_reason       TEXT NOT NULL DEFAULT '',
    last_read_seq      INTEGER NOT NULL DEFAULT 0,
    active_turn_id     TEXT NOT NULL DEFAULT '',
    active_turn_pid    INTEGER NOT NULL DEFAULT 0,
    created_by         TEXT NOT NULL DEFAULT 'human' CHECK (created_by IN ('human', 'coord', 'template', 'lead')),
    ttl_expires_at     INTEGER,
    last_heartbeat_at  INTEGER NOT NULL,
    created_at         INTEGER NOT NULL,
    primary_repo       TEXT NOT NULL DEFAULT '',
    remote_peer        TEXT NOT NULL DEFAULT '',
    lifecycle          TEXT NOT NULL DEFAULT 'persistent',
    scope_path         TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (session_id, name)
);`,
		fmt.Sprintf(`INSERT INTO members_migrated (
    session_id, name, role, driver, model, native_session_id, checkin_token,
    workspace_mode, worktree_path, branch_name, state, state_reason,
    last_read_seq, active_turn_id, active_turn_pid, created_by, ttl_expires_at,
    last_heartbeat_at, created_at, primary_repo, remote_peer, lifecycle, scope_path
) SELECT
    session_id, name, role, driver, model, native_session_id, checkin_token,
    workspace_mode, worktree_path, branch_name, state, state_reason,
    last_read_seq, active_turn_id, active_turn_pid, created_by, ttl_expires_at,
    last_heartbeat_at, created_at, %s, %s, %s, %s
FROM members;`, primaryRepoExpr, remotePeerExpr, lifecycleExpr, scopePathExpr),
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

func migrateWriteLeasesCompositePK(db *sql.DB) error {
	cols, err := inspectTableColumns(db, "write_leases")
	if err != nil {
		return err
	}
	if len(cols) == 0 {
		return nil
	}
	pkCount := 0
	for _, info := range cols {
		if info.pk > 0 {
			pkCount++
		}
	}
	if pkCount >= 2 {
		// Ensure unique index exists even on already-migrated DBs.
		_, err := db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_main_tree_exclusive ON write_leases(repo_root) WHERE uses_main_tree = 1 AND status != 'released';`)
		return err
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
		`DROP INDEX IF EXISTS idx_main_tree_exclusive;`,
		`CREATE TABLE write_leases_migrated (
    session_id     TEXT NOT NULL REFERENCES hive_sessions(id) ON DELETE CASCADE,
    repo_root      TEXT NOT NULL,
    uses_main_tree INTEGER NOT NULL DEFAULT 0 CHECK (uses_main_tree IN (0, 1)),
    owner_member   TEXT NOT NULL DEFAULT '',
    holder_pid     INTEGER NOT NULL DEFAULT 0,
    status         TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'stale_alert', 'released')),
    updated_at     INTEGER NOT NULL,
    PRIMARY KEY (session_id, repo_root)
);`,
		`INSERT INTO write_leases_migrated (
    session_id, repo_root, uses_main_tree, owner_member, holder_pid, status, updated_at
) SELECT
    session_id, repo_root, uses_main_tree, owner_member, holder_pid, status, updated_at
FROM write_leases;`,
		`DROP TABLE write_leases;`,
		`ALTER TABLE write_leases_migrated RENAME TO write_leases;`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_main_tree_exclusive
    ON write_leases(repo_root) WHERE uses_main_tree = 1 AND status != 'released';`,
	}
	for _, stmt := range stmts {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func migrateBoardPostsSchema(db *sql.DB) error {
	var tableSQL string
	if err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='board_posts'`).Scan(&tableSQL); err != nil {
		return nil
	}
	cols, err := inspectTableColumns(db, "board_posts")
	if err != nil {
		return err
	}

	extraCols := []struct {
		name string
		ddl  string
		def  string
	}{
		{"lock_repo", "TEXT NOT NULL DEFAULT ''", "''"},
		{"commits_json", "TEXT NOT NULL DEFAULT '{}'", "'{}'"},
		{"silent", "INTEGER NOT NULL DEFAULT 0", "0"},
		{"ask_question", "TEXT NOT NULL DEFAULT ''", "''"},
		{"options_json", "TEXT NOT NULL DEFAULT '[]'", "'[]'"},
		{"answered_option", "TEXT NOT NULL DEFAULT ''", "''"},
		{"answered_by_seq", "INTEGER NOT NULL DEFAULT 0", "0"},
		{"untrusted_source", "TEXT NOT NULL DEFAULT ''", "''"},
	}

	needsRebuild := !strings.Contains(tableSQL, "'PROGRESS'") || !strings.Contains(tableSQL, "'REPORT'")
	if !needsRebuild {
		for _, ec := range extraCols {
			if _, ok := cols[ec.name]; !ok {
				if _, err := db.Exec(fmt.Sprintf(`ALTER TABLE board_posts ADD COLUMN %s %s;`, ec.name, ec.ddl)); err != nil {
					return err
				}
			}
		}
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

	selectExprs := []string{
		"session_id", "seq", "author", "mentions_json", "type", "title", "body",
		"verdict", "commit_sha", "lock_after", "review_round", "created_at",
	}
	for _, ec := range extraCols {
		if _, ok := cols[ec.name]; ok {
			selectExprs = append(selectExprs, fmt.Sprintf("COALESCE(%s, %s)", ec.name, ec.def))
		} else {
			selectExprs = append(selectExprs, ec.def)
		}
	}

	stmts := []string{
		`CREATE TABLE board_posts_migrated (
    session_id       TEXT NOT NULL REFERENCES hive_sessions(id) ON DELETE CASCADE,
    seq              INTEGER NOT NULL,
    author           TEXT NOT NULL,
    mentions_json    TEXT NOT NULL DEFAULT '[]',
    type             TEXT NOT NULL CHECK (type IN (
                         'BRIEF', 'PATCH', 'REVIEW', 'TELEMETRY',
                         'DECISION', 'QUESTION', 'HUMAN_STEER', 'SYSTEM_ALERT', 'PROGRESS', 'REPORT'
                     )),
    title            TEXT NOT NULL,
    body             TEXT NOT NULL,
    verdict          TEXT NOT NULL DEFAULT '',
    commit_sha       TEXT NOT NULL DEFAULT '',
    lock_after       TEXT NOT NULL DEFAULT '',
    review_round     INTEGER NOT NULL DEFAULT 1,
    created_at       INTEGER NOT NULL,
    lock_repo        TEXT NOT NULL DEFAULT '',
    commits_json     TEXT NOT NULL DEFAULT '{}',
    silent           INTEGER NOT NULL DEFAULT 0,
    ask_question     TEXT NOT NULL DEFAULT '',
    options_json     TEXT NOT NULL DEFAULT '[]',
    answered_option  TEXT NOT NULL DEFAULT '',
    answered_by_seq  INTEGER NOT NULL DEFAULT 0,
    untrusted_source TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (session_id, seq)
);`,
		fmt.Sprintf(`INSERT INTO board_posts_migrated (
    session_id, seq, author, mentions_json, type, title, body,
    verdict, commit_sha, lock_after, review_round, created_at,
    lock_repo, commits_json, silent, ask_question, options_json,
    answered_option, answered_by_seq, untrusted_source
) SELECT %s FROM board_posts;`, strings.Join(selectExprs, ", ")),
		`DROP TABLE board_posts;`,
		`ALTER TABLE board_posts_migrated RENAME TO board_posts;`,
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
