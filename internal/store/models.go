package store

import (
	"errors"
	"fmt"
	"strings"
)

var (
	ErrSessionNotFound  = errors.New("hive session not found")
	ErrNoActiveSession  = errors.New("no active hive session for repository")
	ErrMainTreeOccupied = errors.New("repository main working tree is already occupied by another active hive session")
	ErrMemberNotFound   = errors.New("member not found in hive session")
	ErrMemberExists     = errors.New("member already exists in hive session")
	ErrLimitExceeded    = errors.New("hive session member limit exceeded")
	ErrLockViolation    = errors.New("write lock policy violation")
	ErrInvalidCheckin         = errors.New("invalid checkin token or native session binding")
	ErrSessionBindingConflict = errors.New("agent session already bound to another owner")
	ErrPermissionDenied       = errors.New("permission denied")
	ErrPatchGateFailed  = errors.New("patch gate check failed")
	ErrInvalidPlanDAG   = errors.New("invalid plan DAG")
	ErrTriggerNotFound  = errors.New("session trigger not found")
)

type DecisionOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Recommended bool   `json:"recommended,omitempty"`
}

type PlanThread struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Owner       string   `json:"owner,omitempty"`
	Status      string   `json:"status"` // pending | in_progress | done | blocked
	Summary     string   `json:"summary,omitempty"`
	Deps        []string `json:"deps,omitempty"`
	Deliverable string   `json:"deliverable,omitempty"`
	CommitSHA   string   `json:"commit_sha,omitempty"`
	PostSeq     int      `json:"post_seq,omitempty"`
}

type PlanSpec struct {
	GoalTitle string            `json:"goal_title"`
	GoalLine  string            `json:"goal_line,omitempty"`
	Tasks     map[string]string `json:"tasks,omitempty"`
	Threads   []PlanThread      `json:"threads,omitempty"`
}

// AmbiguousSessionError is returned when multiple active Hive Sessions exist for a repository
// and no explicit -s/--session selector was provided (never guesses to prevent cross-talk).
type AmbiguousSessionError struct {
	RepoRoot   string
	Candidates []Session
}

func (e *AmbiguousSessionError) Error() string {
	var parts []string
	for _, s := range e.Candidates {
		parts = append(parts, fmt.Sprintf("%s (%s)", s.ID, s.Name))
	}
	return fmt.Sprintf(
		"仓库 %s 下存在 %d 个活跃 Hive Session，严禁盲猜串台，请通过 -s/--session 显式指定：%s",
		e.RepoRoot, len(e.Candidates), strings.Join(parts, ", "),
	)
}

type SubRepoSpec struct {
	Name          string `json:"name"`
	Path          string `json:"path"`
	IsGit         bool   `json:"is_git"`
	BaseBranch    string `json:"base_branch,omitempty"`
	IsolationMode string `json:"isolation_mode,omitempty"` // "" | "none" | "branch" | "worktree"
	TargetBranch  string `json:"target_branch,omitempty"`
	EffectivePath string `json:"effective_path,omitempty"`
}

type Session struct {
	ID         string        `json:"id"`
	ProjectID  string        `json:"project_id,omitempty"`
	Name       string        `json:"name"`
	RepoRoot   string        `json:"repo_root"`
	Mode       string        `json:"mode,omitempty"`
	Governance string        `json:"governance,omitempty"`
	SubRepos   []SubRepoSpec `json:"sub_repos,omitempty"`
	Phase      string        `json:"phase"`
	Verdict    string        `json:"verdict"`
	PlanJSON   string        `json:"plan_json"`
	Status     string        `json:"status"`
	CreatedAt  int64         `json:"created_at"`
	UpdatedAt  int64         `json:"updated_at"`
	// Enriched summary fields for ls/status responses.
	LatestSeq    int    `json:"latest_seq,omitempty"`
	MemberCount  int    `json:"member_count,omitempty"`
	WorkingCount int    `json:"working_count,omitempty"`
	LockOwner    string `json:"lock_owner,omitempty"`
	UsesMainTree bool   `json:"uses_main_tree,omitempty"`
}

// IsSolo reports whether this session runs in lightweight elastic single-lead mode.
func (s Session) IsSolo() bool {
	return strings.EqualFold(strings.TrimSpace(s.Mode), "solo")
}

// IsWritingOrResearch reports whether this session runs in document-centric writing or research mode.
func (s Session) IsWritingOrResearch() bool {
	m := strings.ToLower(strings.TrimSpace(s.Mode))
	return m == "writing" || m == "research"
}

// EffectiveGovernance resolves the session's governance policy while preserving legacy `.hive.toml`
// behavior when Governance is empty on traditional team sessions.
func (s Session) EffectiveGovernance(legacyEnforceHandoff bool) string {
	g := strings.ToLower(strings.TrimSpace(s.Governance))
	if g != "" {
		return g
	}
	if s.IsSolo() {
		return "autonomous"
	}
	if strings.EqualFold(strings.TrimSpace(s.Mode), "research") {
		return "cooperative"
	}
	if !legacyEnforceHandoff {
		return "cooperative"
	}
	return ""
}

// IsLeadMember reports whether m holds session-lead authority (team @coord or solo human-created primary agent).
func (s Session) IsLeadMember(m *Member) bool {
	if m == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(m.Role), "coordinator") {
		return true
	}
	return s.IsSolo() && strings.EqualFold(strings.TrimSpace(m.CreatedBy), "human") && !m.IsEphemeral()
}

// EffectiveExtraDirs returns deduplicated extra sub-repository directories attached to this session.
func (s Session) EffectiveExtraDirs(excludeDir string) []string {
	excl := strings.TrimRight(strings.TrimSpace(excludeDir), "/")
	seen := make(map[string]struct{}, len(s.SubRepos))
	var out []string
	for _, sr := range s.SubRepos {
		p := strings.TrimSpace(sr.EffectivePath)
		if p == "" {
			p = strings.TrimSpace(sr.Path)
		}
		p = strings.TrimRight(p, "/")
		if p == "" || p == excl {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out
}

type Member struct {
	SessionID       string `json:"session_id"`
	Name            string `json:"name"`
	Role            string `json:"role"`
	Driver          string `json:"driver"`
	Model           string `json:"model"`
	NativeSessionID string `json:"native_session_id,omitempty"`
	AgentSessionKey string `json:"agent_session_key,omitempty"`
	CheckinToken    string `json:"checkin_token,omitempty"`
	WorkspaceMode   string `json:"workspace_mode"`
	WorktreePath    string `json:"worktree_path,omitempty"`
	BranchName      string `json:"branch_name,omitempty"`
	State           string `json:"state"`
	StateReason     string `json:"state_reason,omitempty"`
	LastReadSeq     int    `json:"last_read_seq"`
	ActiveTurnID    string `json:"active_turn_id,omitempty"`
	ActiveTurnPID   int    `json:"active_turn_pid,omitempty"`
	CreatedBy       string `json:"created_by"`
	TTLExpiresAt    *int64 `json:"ttl_expires_at,omitempty"`
	LastHeartbeatAt int64  `json:"last_heartbeat_at"`
	CreatedAt       int64  `json:"created_at"`
	LiveTerminals   int    `json:"live_terminals,omitempty"`
	PrimaryRepo     string `json:"primary_repo,omitempty"`
	RemotePeer      string `json:"remote_peer,omitempty"`
	Lifecycle       string `json:"lifecycle,omitempty"`
	ScopePath       string `json:"scope_path,omitempty"`
}

// IsEphemeral reports whether this member is a one-shot burst worker that auto-retires upon deliverable completion.
func (m Member) IsEphemeral() bool {
	return strings.EqualFold(strings.TrimSpace(m.Lifecycle), "ephemeral")
}

type BoardPost struct {
	SessionID       string            `json:"session_id"`
	Seq             int               `json:"seq"`
	Author          string            `json:"author"`
	Mentions        []string          `json:"mentions"`
	Type            string            `json:"type"`
	Title           string            `json:"title"`
	Body            string            `json:"body"`
	Verdict         string            `json:"verdict"`
	CommitSHA       string            `json:"commit_sha"`
	LockAfter       string            `json:"lock_after"`
	ReviewRound     int               `json:"review_round"`
	CreatedAt       int64             `json:"created_at"`
	LockRepo        string            `json:"lock_repo,omitempty"`
	Commits         map[string]string `json:"commits,omitempty"`
	Silent          bool              `json:"silent,omitempty"`
	Ask             string            `json:"ask,omitempty"`
	Options         []DecisionOption  `json:"options,omitempty"`
	AnsweredOption  string            `json:"answered_option,omitempty"`
	AnsweredBySeq   int               `json:"answered_by_seq,omitempty"`
	UntrustedSource string            `json:"untrusted_source,omitempty"`
}

type WriteLease struct {
	SessionID    string `json:"session_id"`
	RepoRoot     string `json:"repo_root"`
	UsesMainTree bool   `json:"uses_main_tree"`
	OwnerMember  string `json:"owner_member"`
	HolderPID    int    `json:"holder_pid"`
	Status       string `json:"status"`
	UpdatedAt    int64  `json:"updated_at"`
}

type Turn struct {
	ID         string `json:"id"`
	SessionID  string `json:"session_id"`
	MemberName string `json:"member_name"`
	TriggerSeq int    `json:"trigger_seq"`
	Driver     string `json:"driver"`
	Model      string `json:"model"`
	PID        int    `json:"pid"`
	Status     string `json:"status"`
	TokensIn   int    `json:"tokens_in"`
	TokensOut  int    `json:"tokens_out"`
	ErrorMsg   string `json:"error_msg,omitempty"`
	StartedAt  int64  `json:"started_at"`
	FinishedAt *int64 `json:"finished_at,omitempty"`
}

type TurnEvent struct {
	ID         int64  `json:"id"`
	SessionID  string `json:"session_id"`
	TurnID     string `json:"turn_id"`
	MemberName string `json:"member_name"`
	Kind       string `json:"kind"`
	Summary    string `json:"summary"`
	Detail     string `json:"detail"`
	CreatedAt  int64  `json:"created_at"`
}

type Trigger struct {
	ID            string `json:"id"`
	SessionID     string `json:"session_id"`
	Kind          string `json:"kind"` // condition | cron
	Name          string `json:"name,omitempty"`
	Expr          string `json:"expr"`
	IntervalSecs  int    `json:"interval_secs"`
	TimeoutSecs   int    `json:"timeout_secs,omitempty"`
	WakeMember    string `json:"wake_member"`
	WakePrompt    string `json:"wake_prompt,omitempty"`
	MaxRuns       int    `json:"max_runs"`
	RunCount      int    `json:"run_count"`
	Status        string `json:"status"` // active | fired | expired | cancelled
	LastCheckedAt int64  `json:"last_checked_at,omitempty"`
	NextCheckAt   int64  `json:"next_check_at,omitempty"`
	ExpiresAt     int64  `json:"expires_at,omitempty"`
	LastResult    string `json:"last_result,omitempty"`
	CreatedAt     int64  `json:"created_at"`
}

type SessionStatus struct {
	Session     Session      `json:"session"`
	Lease       WriteLease   `json:"lease"`
	Leases      []WriteLease `json:"leases,omitempty"`
	Members     []Member     `json:"members"`
	RecentPosts []BoardPost  `json:"recent_posts"`
}
