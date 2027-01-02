package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// Three-tier canonical identity prefixes enforced across Hive:
//   - L1 Hive Project : prj_<12-hex> (deterministic SHA-256 prefix of canonical repo_root)
//   - L2 Hive Session : hs_YYYYMMDD_<6-hex> (collaboration workspace inside a Project)
//   - L3 Agent Session: as_<driver>_<raw_native_id> (global unique binding for CLI conversations)
const (
	ProjectIDPrefix      = "prj_"
	HiveSessionIDPrefix  = "hs_"
	AgentSessionIDPrefix = "as_"
)

// ProjectIDForRoot returns the deterministic L1 Hive Project ID (`prj_<12hex>`) for a repository root.
func ProjectIDForRoot(repoRoot string) string {
	norm := normalizeRepoPath(repoRoot)
	if norm == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(norm))
	return ProjectIDPrefix + hex.EncodeToString(sum[:6])
}

// NormalizeAgentDriver normalizes a CLI driver name for canonical `as_<driver>_<id>` keys.
func NormalizeAgentDriver(driver string) string {
	d := strings.ToLower(strings.TrimSpace(driver))
	switch d {
	case "antigravity", "agy":
		return "agy"
	case "claude", "claude-code", "claudecode":
		return "claude"
	case "codex":
		return "codex"
	case "gemini", "gemini-cli":
		return "gemini"
	case "opencode":
		return "opencode"
	case "acp":
		return "acp"
	default:
		if d == "" {
			return "unknown"
		}
		return d
	}
}

// StripAgentSessionKeyPrefix extracts the raw provider conversation/thread ID if the caller passed
// a prefixed `as_<driver>_<raw_id>` key, otherwise returns the trimmed input unchanged.
func StripAgentSessionKeyPrefix(driver, rawOrKey string) string {
	s := strings.TrimSpace(rawOrKey)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, AgentSessionIDPrefix) {
		rest := strings.TrimPrefix(s, AgentSessionIDPrefix)
		normDrv := NormalizeAgentDriver(driver)
		if normDrv != "unknown" && strings.HasPrefix(strings.ToLower(rest), normDrv+"_") {
			return strings.TrimSpace(rest[len(normDrv)+1:])
		}
		if idx := strings.IndexByte(rest, '_'); idx > 0 && idx+1 < len(rest) {
			return strings.TrimSpace(rest[idx+1:])
		}
	}
	return s
}

// AgentSessionKey builds the canonical L3 Agent Session ID (`as_<driver>_<raw_native_id>`).
func AgentSessionKey(driver, nativeSessionID string) string {
	raw := StripAgentSessionKeyPrefix(driver, nativeSessionID)
	if raw == "" {
		return ""
	}
	return fmt.Sprintf("%s%s_%s", AgentSessionIDPrefix, NormalizeAgentDriver(driver), raw)
}

// ValidateNativeSessionID rejects cross-tier ID confusion (e.g. passing a Hive Session ID `hs_*`
// or Project ID `prj_*` as an Agent native session ID).
func ValidateNativeSessionID(nativeSessionID string) error {
	s := strings.TrimSpace(nativeSessionID)
	if s == "" {
		return fmt.Errorf("%w: native_session_id 不能为空", ErrInvalidCheckin)
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, HiveSessionIDPrefix) {
		return fmt.Errorf("%w: 禁止将 Hive Session ID (%s) 绑定为智能体原生会话 ID", ErrInvalidCheckin, s)
	}
	if strings.HasPrefix(lower, ProjectIDPrefix) {
		return fmt.Errorf("%w: 禁止将 Hive Project ID (%s) 绑定为智能体原生会话 ID", ErrInvalidCheckin, s)
	}
	return nil
}

// AgentSessionBinding represents a globally unique ownership claim of a native CLI conversation
// (`as_<driver>_<native_session_id>`) by either a Hive team member (`owner_kind="member"`) or
// a standalone Agent tab (`owner_kind="standalone_tab"`).
type AgentSessionBinding struct {
	AgentSessionKey string `json:"agent_session_key"`
	Driver          string `json:"driver"`
	NativeSessionID string `json:"native_session_id"`
	ProjectID       string `json:"project_id"`
	RepoRoot        string `json:"repo_root"`
	HiveSessionID   string `json:"hive_session_id"`
	OwnerKind       string `json:"owner_kind"` // "member" | "standalone_tab"
	OwnerID         string `json:"owner_id"`   // member name or "ht_<8hex>"
	WorkDir         string `json:"work_dir"`
	CreatedAt       int64  `json:"created_at"`
	UpdatedAt       int64  `json:"updated_at"`
}

// ClaimAgentSessionInput describes a global single-owner claim for a native CLI session.
type ClaimAgentSessionInput struct {
	Driver          string
	NativeSessionID string
	ProjectID       string
	RepoRoot        string
	HiveSessionID   string
	OwnerKind       string // "member" | "standalone_tab"
	OwnerID         string
	WorkDir         string
}

func validateOwnerKind(kind string) (string, error) {
	k := strings.ToLower(strings.TrimSpace(kind))
	switch k {
	case "member", "standalone_tab":
		return k, nil
	default:
		return "", fmt.Errorf("无效的 owner_kind %q（仅支持 member / standalone_tab）", kind)
	}
}

func claimAgentSessionBindingTx(ctx context.Context, tx *sql.Tx, in ClaimAgentSessionInput, nowUnix int64) (*AgentSessionBinding, error) {
	driver := NormalizeAgentDriver(in.Driver)
	rawID := StripAgentSessionKeyPrefix(driver, in.NativeSessionID)
	if err := ValidateNativeSessionID(rawID); err != nil {
		return nil, err
	}
	ownerKind, err := validateOwnerKind(in.OwnerKind)
	if err != nil {
		return nil, err
	}
	ownerID := strings.TrimSpace(strings.TrimPrefix(in.OwnerID, "@"))
	if ownerID == "" {
		return nil, fmt.Errorf("owner_id 不能为空")
	}
	hiveSessionID := strings.TrimSpace(in.HiveSessionID)
	repoRoot := normalizeRepoPath(in.RepoRoot)
	projectID := strings.TrimSpace(in.ProjectID)
	if projectID == "" && repoRoot != "" {
		projectID = ProjectIDForRoot(repoRoot)
	}
	workDir := strings.TrimSpace(in.WorkDir)
	if workDir != "" {
		workDir = normalizeRepoPath(workDir)
	}
	key := AgentSessionKey(driver, rawID)

	// Check existing binding by canonical key OR same raw native_session_id (prevents cross-driver UUID hijacking).
	var existing AgentSessionBinding
	qerr := tx.QueryRowContext(ctx, `
SELECT agent_session_key, driver, native_session_id, project_id, repo_root,
       hive_session_id, owner_kind, owner_id, work_dir, created_at, updated_at
FROM agent_session_bindings
WHERE agent_session_key = ? OR native_session_id = ?
LIMIT 1`, key, rawID).Scan(
		&existing.AgentSessionKey, &existing.Driver, &existing.NativeSessionID,
		&existing.ProjectID, &existing.RepoRoot, &existing.HiveSessionID,
		&existing.OwnerKind, &existing.OwnerID, &existing.WorkDir,
		&existing.CreatedAt, &existing.UpdatedAt,
	)
	if qerr != nil && qerr != sql.ErrNoRows {
		return nil, qerr
	}
	if qerr == nil {
		sameOwner := existing.HiveSessionID == hiveSessionID &&
			existing.OwnerKind == ownerKind &&
			existing.OwnerID == ownerID
		if !sameOwner {
			return nil, fmt.Errorf(
				"%w: 智能体会话 %s 已绑定至 %s (project=%s, session=%s, %s=%s)，禁止跨项目/跨会话冲突绑定",
				ErrSessionBindingConflict, key, existing.RepoRoot, existing.ProjectID,
				existing.HiveSessionID, existing.OwnerKind, existing.OwnerID,
			)
		}
		// Idempotent refresh for the same owner.
		if projectID == "" {
			projectID = existing.ProjectID
		}
		if repoRoot == "" {
			repoRoot = existing.RepoRoot
		}
		if workDir == "" {
			workDir = existing.WorkDir
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE agent_session_bindings
SET project_id = ?, repo_root = ?, work_dir = ?, updated_at = ?
WHERE agent_session_key = ?`,
			projectID, repoRoot, workDir, nowUnix, existing.AgentSessionKey,
		); err != nil {
			return nil, err
		}
		existing.ProjectID = projectID
		existing.RepoRoot = repoRoot
		existing.WorkDir = workDir
		existing.UpdatedAt = nowUnix
		return &existing, nil
	}

	b := AgentSessionBinding{
		AgentSessionKey: key,
		Driver:          driver,
		NativeSessionID: rawID,
		ProjectID:       projectID,
		RepoRoot:        repoRoot,
		HiveSessionID:   hiveSessionID,
		OwnerKind:       ownerKind,
		OwnerID:         ownerID,
		WorkDir:         workDir,
		CreatedAt:       nowUnix,
		UpdatedAt:       nowUnix,
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO agent_session_bindings (
    agent_session_key, driver, native_session_id, project_id, repo_root,
    hive_session_id, owner_kind, owner_id, work_dir, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		b.AgentSessionKey, b.Driver, b.NativeSessionID, b.ProjectID, b.RepoRoot,
		b.HiveSessionID, b.OwnerKind, b.OwnerID, b.WorkDir, b.CreatedAt, b.UpdatedAt,
	); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSessionBindingConflict, err)
	}
	return &b, nil
}

// ClaimAgentSessionBinding atomically claims global ownership of a native CLI conversation.
func (s *Store) ClaimAgentSessionBinding(ctx context.Context, in ClaimAgentSessionInput) (*AgentSessionBinding, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	// Auto-populate repo_root & project_id from hive_sessions if caller supplied hive_session_id.
	if strings.TrimSpace(in.HiveSessionID) != "" && (strings.TrimSpace(in.RepoRoot) == "" || strings.TrimSpace(in.ProjectID) == "") {
		var dbRoot, dbProj string
		if qerr := tx.QueryRowContext(
			ctx,
			`SELECT repo_root, COALESCE(project_id, '') FROM hive_sessions WHERE id = ?`,
			strings.TrimSpace(in.HiveSessionID),
		).Scan(&dbRoot, &dbProj); qerr == nil {
			if strings.TrimSpace(in.RepoRoot) == "" {
				in.RepoRoot = dbRoot
			}
			if strings.TrimSpace(in.ProjectID) == "" {
				in.ProjectID = dbProj
			}
		}
	}

	b, err := claimAgentSessionBindingTx(ctx, tx, in, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return b, nil
}

// ReleaseAgentSessionBinding removes a binding from the global registry.
// When ownerKind and ownerID are provided, only deletes if owned by that owner.
func (s *Store) ReleaseAgentSessionBinding(ctx context.Context, keyOrNativeID, hiveSessionID, ownerKind, ownerID string) error {
	target := strings.TrimSpace(keyOrNativeID)
	raw := StripAgentSessionKeyPrefix("", target)
	if target == "" {
		return fmt.Errorf("agent_session_key 或 native_session_id 不能为空")
	}
	okind := strings.ToLower(strings.TrimSpace(ownerKind))
	oid := strings.TrimSpace(strings.TrimPrefix(ownerID, "@"))
	hsid := strings.TrimSpace(hiveSessionID)

	if okind != "" && oid != "" {
		_, err := s.db.ExecContext(ctx, `
DELETE FROM agent_session_bindings
WHERE (agent_session_key = ? OR native_session_id = ?)
  AND hive_session_id = ? AND owner_kind = ? AND owner_id = ?`,
			target, raw, hsid, okind, oid,
		)
		return err
	}
	_, err := s.db.ExecContext(ctx, `
DELETE FROM agent_session_bindings
WHERE agent_session_key = ? OR native_session_id = ?`,
		target, raw,
	)
	return err
}

// LookupAgentSessionBinding resolves the global owner of a native session ID or `as_<driver>_<id>` key.
func (s *Store) LookupAgentSessionBinding(ctx context.Context, driver, keyOrNativeID string) (*AgentSessionBinding, error) {
	target := strings.TrimSpace(keyOrNativeID)
	if target == "" {
		return nil, ErrMemberNotFound
	}
	raw := StripAgentSessionKeyPrefix(driver, target)
	key := target
	if !strings.HasPrefix(target, AgentSessionIDPrefix) && strings.TrimSpace(driver) != "" {
		key = AgentSessionKey(driver, raw)
	}
	var b AgentSessionBinding
	err := s.db.QueryRowContext(ctx, `
SELECT agent_session_key, driver, native_session_id, project_id, repo_root,
       hive_session_id, owner_kind, owner_id, work_dir, created_at, updated_at
FROM agent_session_bindings
WHERE agent_session_key = ? OR native_session_id = ?
LIMIT 1`, key, raw).Scan(
		&b.AgentSessionKey, &b.Driver, &b.NativeSessionID,
		&b.ProjectID, &b.RepoRoot, &b.HiveSessionID,
		&b.OwnerKind, &b.OwnerID, &b.WorkDir,
		&b.CreatedAt, &b.UpdatedAt,
	)
	if err == sql.ErrNoRows {
		return nil, ErrMemberNotFound
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

// ListAgentSessionBindings returns global agent session bindings, optionally filtered by
// hiveSessionID and/or projectID.
func (s *Store) ListAgentSessionBindings(ctx context.Context, hiveSessionID, projectID string) ([]AgentSessionBinding, error) {
	query := `
SELECT agent_session_key, driver, native_session_id, project_id, repo_root,
       hive_session_id, owner_kind, owner_id, work_dir, created_at, updated_at
FROM agent_session_bindings`
	var conds []string
	var args []any
	if hsid := strings.TrimSpace(hiveSessionID); hsid != "" {
		conds = append(conds, "hive_session_id = ?")
		args = append(args, hsid)
	}
	if pid := strings.TrimSpace(projectID); pid != "" {
		conds = append(conds, "project_id = ?")
		args = append(args, pid)
	}
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY updated_at DESC, agent_session_key ASC"

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []AgentSessionBinding
	for rows.Next() {
		var b AgentSessionBinding
		if err := rows.Scan(
			&b.AgentSessionKey, &b.Driver, &b.NativeSessionID,
			&b.ProjectID, &b.RepoRoot, &b.HiveSessionID,
			&b.OwnerKind, &b.OwnerID, &b.WorkDir,
			&b.CreatedAt, &b.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}
