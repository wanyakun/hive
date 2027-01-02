package daemon

import (
	"encoding/json"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/store"
)

// RPCRequest is a single NDJSON line sent from CLI / TUI / MCP to hived.
type RPCRequest struct {
	ID     string          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// RPCResponse is a single NDJSON line returned by hived.
type RPCResponse struct {
	ID     string          `json:"id"`
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *RPCError       `json:"error,omitempty"`
}

type RPCError struct {
	Code       string          `json:"code"`
	Message    string          `json:"message"`
	Candidates []store.Session `json:"candidates,omitempty"`
}

// StreamEvent is broadcast per session_id over Unix Socket for hive watch / hive board / board.wait.
type StreamEvent struct {
	SessionID  string            `json:"session_id"`
	Kind       string            `json:"kind"` // "post" | "lock" | "member" | "session" | "turn_event" | "plan"
	TS         int64             `json:"ts"`
	Summary    string            `json:"summary"`
	TurnID        string            `json:"turn_id,omitempty"`
	MemberName    string            `json:"member_name,omitempty"`
	OldMemberName string            `json:"old_member_name,omitempty"`
	IsPlan        bool              `json:"is_plan,omitempty"`
	EventKind     string            `json:"event_kind,omitempty"`
	Detail     string            `json:"detail,omitempty"`
	TokensIn   int               `json:"tokens_in,omitempty"`
	TokensOut  int               `json:"tokens_out,omitempty"`
	PlanJSON   string            `json:"plan_json,omitempty"`
	Post       *store.BoardPost  `json:"post,omitempty"`
	Lease      *store.WriteLease `json:"lease,omitempty"`
	Member     *store.Member     `json:"member,omitempty"`
}

type PingResult struct {
	PID        int    `json:"pid"`
	SocketPath string `json:"socket_path"`
	DBPath     string `json:"db_path"`
	StartedAt  int64  `json:"started_at"`
}

type CreateSessionParams struct {
	Name        string                  `json:"name"`
	RepoRoot    string                  `json:"repo_root"`
	Mode        string                  `json:"mode,omitempty"`
	Governance  string                  `json:"governance,omitempty"`
	Template    string                  `json:"template,omitempty"`
	Members     []config.MemberTemplate `json:"members,omitempty"`
	HasRoster   bool                    `json:"has_roster,omitempty"`
	SubRepos    []store.SubRepoSpec     `json:"sub_repos,omitempty"`
	CoordDriver string                  `json:"coord_driver"`
	CoordModel  string                  `json:"coord_model"`
	Phase       string                  `json:"phase"`
	Empty       bool                    `json:"empty"`
}

type ScanChildrenParams struct {
	Dir string `json:"dir"`
}

type ListSessionsParams struct {
	RepoRoot   string `json:"repo_root"`
	IncludeAll bool   `json:"include_all"`
}

type ResolveSessionParams struct {
	Selector string `json:"selector"`
	RepoRoot string `json:"repo_root"`
}

type SessionIDParams struct {
	SessionID  string `json:"session_id"`
	Force      bool   `json:"force,omitempty"`
	MemoryNote string `json:"memory_note,omitempty"`
}

type RenameSessionParams struct {
	SessionID string `json:"session_id"`
	Name      string `json:"name"`
}

type AddWorkerParams struct {
	SessionID     string `json:"session_id"`
	Name          string `json:"name"`
	Role          string `json:"role"`
	Driver        string `json:"driver"`
	Model         string `json:"model"`
	WorkspaceMode string `json:"workspace_mode"`
	WorktreePath  string `json:"worktree_path,omitempty"`
	BranchName    string `json:"branch_name,omitempty"`
	CreatedBy     string `json:"created_by"`
	TTLSeconds    int64  `json:"ttl_seconds,omitempty"`
	PrimaryRepo   string `json:"primary_repo,omitempty"`
	RemotePeer    string `json:"remote_peer,omitempty"`
	Lifecycle     string `json:"lifecycle,omitempty"`
	ScopePath     string `json:"scope_path,omitempty"`
}

type GitContextParams struct {
	SessionID   string `json:"session_id,omitempty"`
	MemberName  string `json:"member_name,omitempty"`
	Dir         string `json:"dir,omitempty"`
	IncludeDiff bool   `json:"include_diff,omitempty"`
}

type UIFocusParams struct {
	SessionID  string `json:"session_id"`
	MemberName string `json:"member_name,omitempty"`
	IsPlan     bool   `json:"is_plan,omitempty"`
}

type WorkerStateParams struct {
	SessionID string `json:"session_id"`
	Name      string `json:"name"`
	State     string `json:"state"`
	Reason    string `json:"reason"`
}

type WorkerModelParams struct {
	SessionID string `json:"session_id"`
	Name      string `json:"name"`
	Model     string `json:"model"`
}

type RenameWorkerParams struct {
	SessionID string `json:"session_id"`
	OldName   string `json:"old_name"`
	NewName   string `json:"new_name"`
}

type RemoveWorkerParams struct {
	SessionID string `json:"session_id"`
	Name      string `json:"name"`
	Force     bool   `json:"force"`
}

type CheckinParams struct {
	SessionID       string `json:"session_id"`
	Agent           string `json:"agent"`
	CheckinToken    string `json:"checkin_token"`
	NativeSessionID string `json:"native_session_id"`
}

type PostParams struct {
	SessionID        string                 `json:"session_id"`
	Author           string                 `json:"author"`
	Mentions         []string               `json:"mentions"`
	Type             string                 `json:"type"`
	Title            string                 `json:"title"`
	Body             string                 `json:"body"`
	LockTo           string                 `json:"lock_to"`
	LockRepo         string                 `json:"lock_repo,omitempty"`
	Phase            string                 `json:"phase"`
	Verdict          string                 `json:"verdict"`
	CommitSHA        string                 `json:"commit_sha"`
	Commits          map[string]string      `json:"commits,omitempty"`
	Silent           bool                   `json:"silent,omitempty"`
	Ask              string                 `json:"ask,omitempty"`
	Options          []store.DecisionOption `json:"options,omitempty"`
	UntrustedSource  string                 `json:"untrusted_source,omitempty"`
	CompleteThreadID string                 `json:"complete_thread_id,omitempty"`
}

type PostResult struct {
	Post  store.BoardPost  `json:"post"`
	Lease store.WriteLease `json:"lease"`
}

type AnswerDecisionParams struct {
	SessionID string `json:"session_id"`
	PostSeq   int    `json:"post_seq"`
	Actor     string `json:"actor,omitempty"`
	Choice    string `json:"choice"`
	Comment   string `json:"comment,omitempty"`
}

type AnswerDecisionResult struct {
	QuestionPost store.BoardPost  `json:"question_post"`
	AnswerPost   store.BoardPost  `json:"answer_post"`
	Lease        store.WriteLease `json:"lease"`
}

type ReadParams struct {
	SessionID string `json:"session_id"`
	Agent     string `json:"agent"`
	SinceSeq  int    `json:"since_seq"`
	Limit     int    `json:"limit"`
	MarkRead  bool   `json:"mark_read"`
	FullBody  bool   `json:"full_body"`
}

type TransferLockParams struct {
	SessionID string `json:"session_id"`
	RepoRoot  string `json:"repo_root,omitempty"`
	Actor     string `json:"actor"`
	ToMember  string `json:"to_member"`
	Reason    string `json:"reason"`
}

type WaitParams struct {
	SessionID   string `json:"session_id"`
	Agent       string `json:"agent"`
	TimeoutSecs int    `json:"timeout_secs"` // <= 0 means wait until event or disconnect
	WakeAll     bool   `json:"wake_all"`
}

type WaitResult struct {
	TimedOut  bool              `json:"timed_out"`
	Immediate bool              `json:"immediate"`
	Reason    string            `json:"reason"`
	SessionID string            `json:"session_id"`
	LatestSeq int               `json:"latest_seq"`
	Lease     store.WriteLease  `json:"lease"`
	Posts     []store.BoardPost `json:"posts"`
}

type SubscribeParams struct {
	SessionID string `json:"session_id"`
}

type LookupNativeParams struct {
	NativeSessionID string `json:"native_session_id"`
}

type ClaimAgentSessionParams struct {
	Driver          string `json:"driver"`
	NativeSessionID string `json:"native_session_id"`
	ProjectID       string `json:"project_id,omitempty"`
	RepoRoot        string `json:"repo_root,omitempty"`
	HiveSessionID   string `json:"hive_session_id,omitempty"`
	OwnerKind       string `json:"owner_kind"` // "member" | "standalone_tab"
	OwnerID         string `json:"owner_id"`
	WorkDir         string `json:"work_dir,omitempty"`
}

type ReleaseAgentSessionParams struct {
	AgentSessionKey string `json:"agent_session_key,omitempty"`
	NativeSessionID string `json:"native_session_id,omitempty"`
	HiveSessionID   string `json:"hive_session_id,omitempty"`
	OwnerKind       string `json:"owner_kind,omitempty"`
	OwnerID         string `json:"owner_id,omitempty"`
}

type LookupAgentSessionParams struct {
	Driver          string `json:"driver,omitempty"`
	AgentSessionKey string `json:"agent_session_key,omitempty"`
	NativeSessionID string `json:"native_session_id,omitempty"`
}

type ListAgentSessionBindingsParams struct {
	HiveSessionID string `json:"hive_session_id,omitempty"`
	ProjectID     string `json:"project_id,omitempty"`
}

type PlanUpdateParams struct {
	SessionID string             `json:"session_id"`
	Actor     string             `json:"actor"`
	GoalTitle string             `json:"goal_title"`
	GoalLine  string             `json:"goal_line,omitempty"`
	Tasks     map[string]string  `json:"tasks,omitempty"`
	Threads   []store.PlanThread `json:"threads,omitempty"`
}

type SpawnWorkerParams struct {
	SessionID       string `json:"session_id"`
	Actor           string `json:"actor"`
	Name            string `json:"name"`
	Role            string `json:"role"`
	Driver          string `json:"driver"`
	Model           string `json:"model,omitempty"`
	WorkspaceMode   string `json:"workspace_mode"`
	Brief           string `json:"brief"`
	TTL             string `json:"ttl,omitempty"`
	PrimaryRepo     string `json:"primary_repo,omitempty"`
	RemotePeer      string `json:"remote_peer,omitempty"`
	Lifecycle       string `json:"lifecycle,omitempty"`
	ScopePath       string `json:"scope_path,omitempty"`
	Wait            bool   `json:"wait,omitempty"`
	WaitTimeoutSecs int    `json:"wait_timeout_secs,omitempty"`
}

type SpawnWorkerResult struct {
	Member       store.Member      `json:"member"`
	Post         store.BoardPost   `json:"post"`
	Lease        store.WriteLease  `json:"lease"`
	Waited       bool              `json:"waited,omitempty"`
	TimedOut     bool              `json:"timed_out,omitempty"`
	Deliverables []store.BoardPost `json:"deliverables,omitempty"`
}

type RetireWorkerParams struct {
	SessionID     string `json:"session_id"`
	Actor         string `json:"actor"`
	Name          string `json:"name"`
	CleanWorktree bool   `json:"clean_worktree"`
	Force         bool   `json:"force,omitempty"`
}

type AdoptWorkerParams struct {
	SessionID       string `json:"session_id"`
	Name            string `json:"name"`
	Role            string `json:"role"`
	Driver          string `json:"driver"`
	Model           string `json:"model,omitempty"`
	NativeSessionID string `json:"native_session_id"`
	WorkspaceMode   string `json:"workspace_mode"`
	WorktreePath    string `json:"worktree_path,omitempty"`
	BranchName      string `json:"branch_name,omitempty"`
	State           string `json:"state,omitempty"`
	StateReason     string `json:"state_reason,omitempty"`
	LastReadSeq     *int   `json:"last_read_seq,omitempty"`
}

type ImportCollabParams struct {
	SessionID     string            `json:"session_id"`
	Rename        string            `json:"rename,omitempty"`
	Phase         string            `json:"phase,omitempty"`
	Verdict       string            `json:"verdict,omitempty"`
	LockOwner     string            `json:"lock_owner,omitempty"`
	Plan          *store.PlanSpec   `json:"plan,omitempty"`
	Posts         []store.BoardPost `json:"posts,omitempty"`
	MemberCursors map[string]int    `json:"member_cursors,omitempty"`
}

type ImportCollabResult struct {
	Session       store.Session    `json:"session"`
	Lease         store.WriteLease `json:"lease"`
	ImportedPosts int              `json:"imported_posts"`
	LatestSeq     int              `json:"latest_seq"`
}

type AttachWorkerParams struct {
	SessionID string `json:"session_id"`
	Name      string `json:"name"`
}

type ListTurnEventsParams struct {
	SessionID  string `json:"session_id"`
	MemberName string `json:"member_name,omitempty"`
	SinceID    int64  `json:"since_id,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

type TriggerTurnParams struct {
	SessionID  string `json:"session_id"`
	MemberName string `json:"member_name"`
	Reason     string `json:"reason,omitempty"`
}

type TerminalBridgeParams struct {
	SessionID  string `json:"session_id"`
	MemberName string `json:"member_name"`
	Source     string `json:"source,omitempty"` // hive-open | hive-desktop | cockpit
	PID        int    `json:"pid,omitempty"`
}

type TerminalWakeEvent struct {
	SessionID  string `json:"session_id"`
	MemberName string `json:"member_name"`
	TriggerSeq int    `json:"trigger_seq"`
	PostType   string `json:"post_type,omitempty"`
	Author     string `json:"author,omitempty"`
	Prompt     string `json:"prompt"`
	TS         int64  `json:"ts"`
}

type InspectRepoBranchesParams struct {
	Dirs        []string `json:"dirs"`
	FetchRemote bool     `json:"fetch_remote,omitempty"`
}

type CreateWorktreeProjectParams struct {
	ProjectName    string             `json:"project_name"`
	ParentDir      string             `json:"parent_dir"`
	Repos          []RepoWorktreeSpec `json:"repos"`
	InitSubmodules bool               `json:"init_submodules,omitempty"`
	LinkShared     bool               `json:"link_shared,omitempty"`
	SharedDirs     []string           `json:"shared_dirs,omitempty"`
}

type RepoWorktreeSpec struct {
	Name         string `json:"name,omitempty"`
	SourcePath   string `json:"source_path"`
	Action       string `json:"action"` // "new_branch" | "checkout" | "reference"
	BaseRef      string `json:"base_ref,omitempty"`
	TargetBranch string `json:"target_branch,omitempty"`
}
