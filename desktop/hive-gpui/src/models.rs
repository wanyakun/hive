use serde::{Deserialize, Deserializer, Serialize};
use std::collections::BTreeMap;

fn deserialize_null_default<'de, D, T>(deserializer: D) -> Result<T, D::Error>
where
    T: Default + Deserialize<'de>,
    D: Deserializer<'de>,
{
    let opt = Option::deserialize(deserializer)?;
    Ok(opt.unwrap_or_default())
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct DecisionOption {
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub id: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub label: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub description: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub recommended: bool,
}

impl DecisionOption {
    /// Returns `id` if non-empty, otherwise `label`, matching backend `board.answer` choice resolution.
    pub fn id_or_label(&self) -> &str {
        let id = self.id.trim();
        if !id.is_empty() {
            id
        } else {
            self.label.trim()
        }
    }
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct PlanThread {
    #[serde(default)]
    pub id: String,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub owner: String,
    #[serde(default)]
    pub status: String,
    #[serde(default)]
    pub summary: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub deps: Vec<String>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub deliverable: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub commit_sha: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub post_seq: i32,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct PlanSpec {
    #[serde(default)]
    pub goal_title: String,
    #[serde(default)]
    pub goal_line: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub tasks: BTreeMap<String, String>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub threads: Vec<PlanThread>,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct SubRepoSpec {
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub path: String,
    #[serde(default)]
    pub is_git: bool,
    #[serde(default)]
    pub base_branch: String,
    #[serde(default)]
    pub isolation_mode: String,
    #[serde(default)]
    pub target_branch: String,
    #[serde(default)]
    pub effective_path: String,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct RepoBranchInfo {
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub source_path: String,
    #[serde(default)]
    pub main_repo_path: String,
    #[serde(default)]
    pub is_git: bool,
    #[serde(default)]
    pub has_remote: bool,
    #[serde(default)]
    pub has_submodules: bool,
    #[serde(default)]
    pub source_branch: String,
    #[serde(default)]
    pub default_base_ref: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub local_branches: Vec<String>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub remote_branches: Vec<String>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub checked_out_branches: BTreeMap<String, String>,
    #[serde(default)]
    pub fetch_warning: String,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct RepoWorktreePlan {
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub name: String,
    pub source_path: String,
    pub action: String, // "new_branch" | "checkout" | "reference"
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub base_ref: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub target_branch: String,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct CreateWorktreeProjectInput {
    pub project_name: String,
    pub parent_dir: String,
    pub repos: Vec<RepoWorktreePlan>,
    #[serde(default)]
    pub init_submodules: bool,
    #[serde(default)]
    pub link_shared: bool,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub shared_dirs: Vec<String>,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct CreateWorktreeProjectResult {
    #[serde(default)]
    pub project_root: String,
    #[serde(default)]
    pub single_repo: bool,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub sub_repos: Vec<SubRepoSpec>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub source_project_root: String,
    #[serde(default)]
    pub backfilled_source_atlas: bool,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct WorktreeProgressEvent {
    #[serde(default)]
    pub phase: String,
    #[serde(default)]
    pub repo_index: i32,
    #[serde(default)]
    pub total_repos: i32,
    #[serde(default)]
    pub repo_name: String,
    #[serde(default)]
    pub action: String,
    #[serde(default)]
    pub branch: String,
    #[serde(default)]
    pub message: String,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum CreateProjectTabMode {
    #[default]
    Standard,
    Worktree,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum WorktreeBranchMode {
    #[default]
    NewBranch,
    CheckoutExisting,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum WorktreeBranchMatch {
    Empty,
    Local(String),
    LocalOccupied(String),
    Remote(String),
    NotFound,
}

#[derive(Debug, Clone)]
pub struct WorktreeRepoRow {
    pub selected: bool,
    pub info: RepoBranchInfo,
    pub base_ref: String,
    pub reference_only: bool,
    pub picking_base: bool,
}

impl WorktreeRepoRow {
    pub fn from_info(info: RepoBranchInfo) -> Self {
        let base_ref = if !info.default_base_ref.trim().is_empty() {
            info.default_base_ref.clone()
        } else {
            info.source_branch.clone()
        };
        let is_git = info.is_git;
        Self {
            selected: is_git,
            info,
            base_ref,
            reference_only: !is_git,
            picking_base: false,
        }
    }

    pub fn all_base_candidates(&self) -> Vec<(String, bool)> {
        let mut out = Vec::new();
        for b in &self.info.local_branches {
            out.push((b.clone(), false));
        }
        for b in &self.info.remote_branches {
            out.push((b.clone(), true));
        }
        if out.is_empty() && !self.info.source_branch.is_empty() {
            out.push((self.info.source_branch.clone(), false));
        }
        out
    }

    pub fn match_target_branch(&self, target: &str) -> WorktreeBranchMatch {
        let want = target.trim();
        if want.is_empty() {
            return WorktreeBranchMatch::Empty;
        }
        if self.info.remote_branches.iter().any(|r| r == want) {
            return WorktreeBranchMatch::Remote(want.to_string());
        }
        if self.info.local_branches.iter().any(|l| l == want) {
            if let Some(used_at) = self.info.checked_out_branches.get(want) {
                return WorktreeBranchMatch::LocalOccupied(used_at.clone());
            }
            return WorktreeBranchMatch::Local(want.to_string());
        }
        if let Some(rem) = self
            .info
            .remote_branches
            .iter()
            .find(|r| r.as_str() == format!("origin/{want}"))
            .or_else(|| {
                self.info
                    .remote_branches
                    .iter()
                    .find(|r| r.ends_with(&format!("/{want}")))
            })
        {
            return WorktreeBranchMatch::Remote(rem.clone());
        }
        WorktreeBranchMatch::NotFound
    }
}

/// Aggregates candidate existing branches across all selected Git source rows for dropdown selection.
/// Returns `(branch_name, is_remote_only, repo_hit_count)` sorted by hit count descending.
pub fn aggregate_candidate_branches(rows: &[WorktreeRepoRow]) -> Vec<(String, bool, usize)> {
    let mut local_hits: BTreeMap<String, usize> = BTreeMap::new();
    let mut remote_hits: BTreeMap<String, usize> = BTreeMap::new();

    for row in rows {
        if !row.selected || !row.info.is_git || row.reference_only {
            continue;
        }
        let mut seen_short = std::collections::HashSet::new();
        for b in &row.info.local_branches {
            *local_hits.entry(b.clone()).or_insert(0) += 1;
            seen_short.insert(b.clone());
        }
        for r in &row.info.remote_branches {
            *remote_hits.entry(r.clone()).or_insert(0) += 1;
            if let Some((_, short)) = r.split_once('/') {
                if !short.is_empty() && seen_short.insert(short.to_string()) {
                    *remote_hits.entry(short.to_string()).or_insert(0) += 1;
                }
            }
        }
    }

    let mut combined: BTreeMap<String, (bool, usize)> = BTreeMap::new();
    for (name, cnt) in local_hits {
        combined.insert(name, (false, cnt));
    }
    for (name, cnt) in remote_hits {
        combined
            .entry(name)
            .and_modify(|e| e.1 += cnt)
            .or_insert((true, cnt));
    }

    let mut out: Vec<(String, bool, usize)> = combined
        .into_iter()
        .map(|(name, (is_remote, cnt))| (name, is_remote, cnt))
        .collect();
    out.sort_by(|a, b| {
        b.2.cmp(&a.2)
            .then_with(|| a.1.cmp(&b.1))
            .then_with(|| a.0.cmp(&b.0))
    });
    out
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct Session {
    #[serde(default)]
    pub id: String,
    #[serde(default)]
    pub project_id: String,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub repo_root: String,
    #[serde(default)]
    pub mode: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub governance: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub sub_repos: Vec<SubRepoSpec>,
    #[serde(default)]
    pub phase: String,
    #[serde(default)]
    pub verdict: String,
    #[serde(default)]
    pub plan_json: String,
    #[serde(default)]
    pub status: String,
    #[serde(default)]
    pub created_at: i64,
    #[serde(default)]
    pub updated_at: i64,
    #[serde(default)]
    pub latest_seq: i32,
    #[serde(default)]
    pub member_count: i32,
    #[serde(default)]
    pub working_count: i32,
    #[serde(default)]
    pub lock_owner: String,
    #[serde(default)]
    pub uses_main_tree: bool,
}

impl Session {
    pub fn parsed_plan(&self) -> PlanSpec {
        if self.plan_json.trim().is_empty() {
            return PlanSpec::default();
        }
        serde_json::from_str(&self.plan_json).unwrap_or_default()
    }

    pub fn is_solo(&self) -> bool {
        self.mode.trim().eq_ignore_ascii_case("solo")
    }

    pub fn effective_governance(&self) -> &str {
        let g = self.governance.trim();
        if !g.is_empty() {
            return g;
        }
        if self.is_solo() {
            "autonomous"
        } else {
            "cooperative"
        }
    }

    /// Returns only genuine child Git repositories or explicitly linked folders associated with
    /// this session. When `repo_root` itself is a standalone Git repository on disk, plain
    /// internal subfolders without their own `.git` are strictly excluded.
    pub fn valid_sub_repos(&self) -> Vec<&SubRepoSpec> {
        let root = self.repo_root.trim().trim_end_matches('/');
        let root_has_git_on_disk =
            !root.is_empty() && std::path::Path::new(root).join(".git").exists();
        self.sub_repos
            .iter()
            .filter(|sr| {
                let p = if !sr.path.trim().is_empty() {
                    sr.path.trim().trim_end_matches('/')
                } else {
                    sr.effective_path.trim().trim_end_matches('/')
                };
                if p.is_empty() || p == root {
                    return false;
                }
                if root_has_git_on_disk {
                    sr.is_git && std::path::Path::new(p).join(".git").exists()
                } else {
                    true
                }
            })
            .collect()
    }

    pub fn effective_extra_dirs(&self, exclude_dir: &str) -> Vec<String> {
        let excl = exclude_dir.trim().trim_end_matches('/');
        let excl_prefix = if excl.is_empty() {
            String::new()
        } else {
            format!("{excl}/")
        };
        let mut seen = std::collections::HashSet::new();
        let mut out = Vec::new();
        for sr in self.valid_sub_repos() {
            let raw = if !sr.effective_path.trim().is_empty() {
                sr.effective_path.trim()
            } else {
                sr.path.trim()
            };
            let norm = raw.trim_end_matches('/');
            if norm.is_empty() || norm == excl {
                continue;
            }
            if !excl_prefix.is_empty() && norm.starts_with(&excl_prefix) {
                continue;
            }
            if !sr.is_git && !std::path::Path::new(norm).is_dir() {
                continue;
            }
            if seen.insert(norm.to_string()) {
                out.push(norm.to_string());
            }
        }
        out
    }
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct Member {
    #[serde(default)]
    pub session_id: String,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub role: String,
    #[serde(default)]
    pub driver: String,
    #[serde(default)]
    pub model: String,
    #[serde(default)]
    pub native_session_id: String,
    #[serde(default)]
    pub agent_session_key: String,
    #[serde(default)]
    pub checkin_token: String,
    #[serde(default)]
    pub workspace_mode: String,
    #[serde(default)]
    pub worktree_path: String,
    #[serde(default)]
    pub branch_name: String,
    #[serde(default)]
    pub state: String,
    #[serde(default)]
    pub state_reason: String,
    #[serde(default)]
    pub last_read_seq: i32,
    #[serde(default)]
    pub active_turn_id: String,
    #[serde(default)]
    pub active_turn_pid: i32,
    #[serde(default)]
    pub created_by: String,
    #[serde(default)]
    pub last_heartbeat_at: i64,
    #[serde(default)]
    pub created_at: i64,
    #[serde(default)]
    pub live_terminals: i32,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub primary_repo: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub remote_peer: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub lifecycle: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub scope_path: String,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord)]
pub enum MemberTier {
    Normal = 0,
    Abnormal = 1,
    Retired = 2,
}

impl Member {
    pub fn effective_work_dir(&self, session_repo_root: &str) -> String {
        if !self.worktree_path.trim().is_empty() {
            return self.worktree_path.clone();
        }
        session_repo_root.to_string()
    }

    pub fn is_coord(&self) -> bool {
        self.role == "coordinator" || self.name == "coord"
    }

    pub fn is_ephemeral(&self) -> bool {
        self.lifecycle.trim().eq_ignore_ascii_case("ephemeral")
    }

    pub fn is_retired(&self) -> bool {
        matches!(
            self.state.trim().to_ascii_lowercase().as_str(),
            "killed" | "retired"
        )
    }

    pub fn is_abnormal(&self) -> bool {
        if self.is_retired() {
            return false;
        }
        let st = self.state.trim().to_ascii_lowercase();
        if matches!(st.as_str(), "failed" | "error" | "blocked" | "needs_human") {
            return true;
        }
        if matches!(st.as_str(), "hibernated" | "paused") {
            let reason = self.state_reason.trim().to_ascii_lowercase();
            return matches!(reason.as_str(), "quota_exhausted" | "ttl_expired_dirty");
        }
        false
    }

    pub fn tier(&self) -> MemberTier {
        if self.is_retired() {
            MemberTier::Retired
        } else if self.is_abnormal() {
            MemberTier::Abnormal
        } else {
            MemberTier::Normal
        }
    }

    pub fn is_paused(&self) -> bool {
        matches!(
            self.state.trim().to_ascii_lowercase().as_str(),
            "hibernated" | "paused" | "offline"
        )
    }
}

fn normal_role_rank(m: &Member) -> u8 {
    if m.is_coord() {
        return 0;
    }
    match m.role.trim().to_ascii_lowercase().as_str() {
        "worker" => 1,
        "verifier" => 2,
        _ => 3,
    }
}

/// Deterministic 3-tier member ordering (100% isomorphic with TUI `SortMembersForDisplay`):
/// 0. Normal (coord first, then worker -> verifier -> others, created_at ASC, name ASC)
/// 1. Abnormal (failed/error/blocked/needs_human/quota_exhausted/ttl_expired_dirty; created_at ASC, name ASC)
/// 2. Retired (killed/retired; created_at ASC, name ASC)
pub fn sort_members_for_display(members: &mut [Member]) {
    members.sort_by(|a, b| {
        let ta = a.tier();
        let tb = b.tier();
        ta.cmp(&tb)
            .then_with(|| {
                if ta == MemberTier::Normal {
                    normal_role_rank(a).cmp(&normal_role_rank(b))
                } else {
                    std::cmp::Ordering::Equal
                }
            })
            .then_with(|| a.created_at.cmp(&b.created_at))
            .then_with(|| a.name.cmp(&b.name))
    });
}

/// Partitions members into sorted `(normal, abnormal, retired)` buckets.
pub fn partition_members_by_tier(members: &[Member]) -> (Vec<Member>, Vec<Member>, Vec<Member>) {
    let mut sorted = members.to_vec();
    sort_members_for_display(&mut sorted);
    let mut normal = Vec::new();
    let mut abnormal = Vec::new();
    let mut retired = Vec::new();
    for m in sorted {
        match m.tier() {
            MemberTier::Normal => normal.push(m),
            MemberTier::Abnormal => abnormal.push(m),
            MemberTier::Retired => retired.push(m),
        }
    }
    (normal, abnormal, retired)
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct BoardPost {
    #[serde(default)]
    pub session_id: String,
    #[serde(default)]
    pub seq: i32,
    #[serde(default)]
    pub author: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub mentions: Vec<String>,
    #[serde(default, rename = "type")]
    pub post_type: String,
    #[serde(default)]
    pub title: String,
    #[serde(default)]
    pub body: String,
    #[serde(default)]
    pub verdict: String,
    #[serde(default)]
    pub commit_sha: String,
    #[serde(default)]
    pub lock_after: String,
    #[serde(default)]
    pub review_round: i32,
    #[serde(default)]
    pub created_at: i64,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub lock_repo: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub commits: BTreeMap<String, String>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub silent: bool,
    #[serde(
        default,
        alias = "ask_question",
        deserialize_with = "deserialize_null_default"
    )]
    pub ask: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub options: Vec<DecisionOption>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub answered_option: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub answered_by_seq: i32,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub untrusted_source: String,
}

impl BoardPost {
    pub fn has_decision_card(&self) -> bool {
        !self.ask.trim().is_empty() || !self.options.is_empty()
    }

    pub fn is_decision_answered(&self) -> bool {
        !self.answered_option.trim().is_empty()
    }
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct WriteLease {
    #[serde(default)]
    pub session_id: String,
    #[serde(default)]
    pub repo_root: String,
    #[serde(default)]
    pub uses_main_tree: bool,
    #[serde(default)]
    pub owner_member: String,
    #[serde(default)]
    pub holder_pid: i32,
    #[serde(default)]
    pub status: String,
    #[serde(default)]
    pub updated_at: i64,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct TurnEvent {
    #[serde(default)]
    pub id: i64,
    #[serde(default)]
    pub session_id: String,
    #[serde(default)]
    pub turn_id: String,
    #[serde(default)]
    pub member_name: String,
    #[serde(default)]
    pub kind: String,
    #[serde(default)]
    pub summary: String,
    #[serde(default)]
    pub detail: String,
    #[serde(default)]
    pub created_at: i64,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct SessionStatus {
    #[serde(default)]
    pub session: Session,
    #[serde(default)]
    pub lease: WriteLease,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub leases: Vec<WriteLease>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub members: Vec<Member>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub recent_posts: Vec<BoardPost>,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct DiffLineComment {
    #[serde(default)]
    pub id: u64,
    #[serde(default)]
    pub file_path: String,
    #[serde(default)]
    pub line_no: usize,
    #[serde(default)]
    pub side: String,
    #[serde(default)]
    pub code_snippet: String,
    #[serde(default)]
    pub comment: String,
}

fn diff_side_sort_rank(side: &str) -> u8 {
    match side.trim().to_ascii_lowercase().as_str() {
        "old" | "del" | "left" | "-" => 0,
        "context" | "ctx" => 1,
        "new" | "add" | "right" | "+" => 2,
        _ => 3,
    }
}

pub fn diff_side_display_label(side: &str) -> &'static str {
    match side.trim().to_ascii_lowercase().as_str() {
        "old" | "del" | "left" | "-" => "旧行",
        "new" | "add" | "right" | "+" => "新行",
        _ => "上下文",
    }
}

/// Appends a non-empty `DiffLineComment` using a monotonically increasing ID.
pub fn add_diff_line_comment(
    comments: &mut Vec<DiffLineComment>,
    next_id: &mut u64,
    file_path: impl Into<String>,
    side: impl Into<String>,
    line_no: usize,
    code_snippet: impl Into<String>,
    comment: impl Into<String>,
) -> Option<u64> {
    let text = comment.into().trim().to_string();
    if text.is_empty() {
        return None;
    }
    if *next_id == 0 {
        *next_id = 1;
    }
    let id = *next_id;
    *next_id = next_id.saturating_add(1);
    comments.push(DiffLineComment {
        id,
        file_path: file_path.into().trim().to_string(),
        line_no,
        side: side.into().trim().to_string(),
        code_snippet: code_snippet.into(),
        comment: text,
    });
    Some(id)
}

/// Removes a single `DiffLineComment` by its ID, returning true if an item was removed.
pub fn remove_diff_line_comment(comments: &mut Vec<DiffLineComment>, id: u64) -> bool {
    let before = comments.len();
    comments.retain(|c| c.id != id);
    comments.len() != before
}

/// Deterministically groups comments by file path (alphabetical) and sorts each file's comments
/// by `(line_no, side, id)`.
pub fn group_diff_comments_by_file(
    comments: &[DiffLineComment],
) -> BTreeMap<String, Vec<DiffLineComment>> {
    let mut grouped: BTreeMap<String, Vec<DiffLineComment>> = BTreeMap::new();
    for c in comments {
        if c.comment.trim().is_empty() {
            continue;
        }
        let key = if c.file_path.trim().is_empty() {
            "(unknown)".to_string()
        } else {
            c.file_path.trim().to_string()
        };
        grouped.entry(key).or_default().push(c.clone());
    }
    for list in grouped.values_mut() {
        list.sort_by(|a, b| {
            a.line_no
                .cmp(&b.line_no)
                .then_with(|| diff_side_sort_rank(&a.side).cmp(&diff_side_sort_rank(&b.side)))
                .then_with(|| a.id.cmp(&b.id))
        });
    }
    grouped
}

/// Formats line-level Git Diff comments into a structured Markdown review body grouped by file
/// and sorted by line number, emitting standard `file:line` references for AI agents.
pub fn format_diff_review_markdown(comments: &[DiffLineComment]) -> String {
    let grouped = group_diff_comments_by_file(comments);
    let total: usize = grouped.values().map(Vec::len).sum();
    if total == 0 {
        return String::new();
    }
    let mut out = String::new();
    out.push_str(&format!(
        "以下共 {total} 条 Git Diff 行级审查批注（涉及 {} 个文件），请逐项修改后重新提交：\n",
        grouped.len()
    ));
    for (file_path, items) in &grouped {
        out.push_str(&format!("\n### `{file_path}`\n"));
        for c in items {
            let side_lbl = diff_side_display_label(&c.side);
            out.push_str(&format!(
                "- **`{file_path}:{}`** ({side_lbl}): {}\n",
                c.line_no,
                c.comment.trim()
            ));
            let snippet = c.code_snippet.trim_matches(['\r', '\n']);
            if !snippet.trim().is_empty() {
                let single_line = snippet.replace('\t', "    ");
                let fence = if single_line.contains('`') { "``" } else { "`" };
                let pad = if single_line.starts_with('`') || single_line.ends_with('`') {
                    " "
                } else {
                    ""
                };
                out.push_str(&format!("  > {fence}{pad}{single_line}{pad}{fence}\n"));
            }
        }
    }
    out.trim_end().to_string()
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct GitFileStatus {
    #[serde(default)]
    pub code: String,
    #[serde(default)]
    pub path: String,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct GitCommitSummary {
    #[serde(default)]
    pub sha: String,
    #[serde(default)]
    pub subject: String,
    #[serde(default)]
    pub author: String,
    #[serde(default)]
    pub rel_time: String,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct GitContext {
    #[serde(default)]
    pub work_dir: String,
    #[serde(default)]
    pub folder_name: String,
    #[serde(default)]
    pub is_git: bool,
    #[serde(default)]
    pub is_linked_worktree: bool,
    #[serde(default)]
    pub common_repo_root: String,
    #[serde(default)]
    pub branch: String,
    #[serde(default)]
    pub head_sha: String,
    #[serde(default)]
    pub head_subject: String,
    #[serde(default)]
    pub staged_count: i32,
    #[serde(default)]
    pub modified_count: i32,
    #[serde(default)]
    pub untracked_count: i32,
    #[serde(default)]
    pub ahead_count: i32,
    #[serde(default)]
    pub behind_count: i32,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub changed_files: Vec<GitFileStatus>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub recent_commits: Vec<GitCommitSummary>,
    #[serde(default)]
    pub diff_text: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub sub_repos: Vec<GitContext>,
}

impl GitContext {
    #[allow(dead_code)]
    pub fn has_any_git(&self) -> bool {
        self.is_git || !self.sub_repos.is_empty()
    }

    pub fn is_multi_repo_view(&self) -> bool {
        !self.sub_repos.is_empty()
    }

    pub fn effective_repos(&self) -> Vec<GitContext> {
        if self.is_git && self.sub_repos.is_empty() {
            return vec![self.clone()];
        }
        if !self.is_git && !self.sub_repos.is_empty() {
            return self.sub_repos.clone();
        }
        if self.is_git && !self.sub_repos.is_empty() {
            let mut primary = self.clone();
            primary.sub_repos.clear();
            let mut out = Vec::with_capacity(1 + self.sub_repos.len());
            out.push(primary);
            out.extend(self.sub_repos.iter().cloned());
            return out;
        }
        Vec::new()
    }

    pub fn aggregated_counts(&self) -> (i32, i32, i32, i32, i32) {
        if self.sub_repos.is_empty() {
            return (
                self.staged_count,
                self.modified_count,
                self.untracked_count,
                self.ahead_count,
                self.behind_count,
            );
        }
        let mut s = if self.is_git { self.staged_count } else { 0 };
        let mut m = if self.is_git { self.modified_count } else { 0 };
        let mut u = if self.is_git { self.untracked_count } else { 0 };
        let mut a = if self.is_git { self.ahead_count } else { 0 };
        let mut b = if self.is_git { self.behind_count } else { 0 };
        for sub in &self.sub_repos {
            s += sub.staged_count;
            m += sub.modified_count;
            u += sub.untracked_count;
            a += sub.ahead_count;
            b += sub.behind_count;
        }
        (s, m, u, a, b)
    }

    pub fn dirty_total(&self) -> i32 {
        let (s, m, u, _, _) = self.aggregated_counts();
        s + m + u
    }
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct StreamEvent {
    #[serde(default)]
    pub session_id: String,
    #[serde(default)]
    pub kind: String,
    #[serde(default)]
    pub ts: i64,
    #[serde(default)]
    pub summary: String,
    #[serde(default)]
    pub turn_id: String,
    #[serde(default)]
    pub member_name: String,
    #[serde(default)]
    pub old_member_name: String,
    #[serde(default)]
    pub is_plan: bool,
    #[serde(default)]
    pub event_kind: String,
    #[serde(default)]
    pub detail: String,
    #[serde(default)]
    pub tokens_in: i32,
    #[serde(default)]
    pub tokens_out: i32,
    #[serde(default)]
    pub plan_json: String,
    #[serde(default)]
    pub post: Option<BoardPost>,
    #[serde(default)]
    pub lease: Option<WriteLease>,
    #[serde(default)]
    pub member: Option<Member>,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct TerminalWakeEvent {
    #[serde(default)]
    pub session_id: String,
    #[serde(default)]
    pub member_name: String,
    #[serde(default)]
    pub trigger_seq: i32,
    #[serde(default)]
    pub post_type: String,
    #[serde(default)]
    pub author: String,
    #[serde(default)]
    pub prompt: String,
    #[serde(default)]
    pub ts: i64,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct CreateSessionResult {
    #[serde(default)]
    pub session: Session,
    #[serde(default)]
    pub lease: WriteLease,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub members: Vec<Member>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct QuickCommand {
    pub label: String,
    pub command: String,
}

impl QuickCommand {
    pub fn defaults() -> Vec<Self> {
        vec![
            Self {
                label: "git status".into(),
                command: "git status -sb".into(),
            },
            Self {
                label: "git diff".into(),
                command: "git diff --stat".into(),
            },
            Self {
                label: "git log".into(),
                command: "git log -n 8 --oneline --decorate".into(),
            },
            Self {
                label: "ls -la".into(),
                command: "ls -la".into(),
            },
            Self {
                label: "clear".into(),
                command: "clear".into(),
            },
        ]
    }
}

/// Globally unique ownership binding for a native CLI conversation (`as_<driver>_<raw_id>`),
/// synchronized with daemon SQLite table `agent_session_bindings`.
#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct AgentSessionBinding {
    #[serde(default)]
    pub agent_session_key: String,
    #[serde(default)]
    pub driver: String,
    #[serde(default)]
    pub native_session_id: String,
    #[serde(default)]
    pub project_id: String,
    #[serde(default)]
    pub repo_root: String,
    #[serde(default)]
    pub hive_session_id: String,
    #[serde(default)]
    pub owner_kind: String, // "member" | "standalone_tab"
    #[serde(default)]
    pub owner_id: String,   // member name or "ht_<8hex>"
    #[serde(default)]
    pub work_dir: String,
    #[serde(default)]
    pub created_at: i64,
    #[serde(default)]
    pub updated_at: i64,
}

/// Normalizes a driver name to its canonical L3 Agent Session key segment.
pub fn normalize_agent_driver_key(driver: &str) -> &'static str {
    match driver.trim().to_ascii_lowercase().as_str() {
        "antigravity" | "agy" => "agy",
        "claude" | "claude-code" | "claudecode" => "claude",
        "codex" => "codex",
        "gemini" | "gemini-cli" => "gemini",
        "opencode" => "opencode",
        "acp" => "acp",
        _ => "agent",
    }
}

/// Formats the canonical L3 Agent Session ID (`as_<driver>_<raw_native_id>`).
pub fn canonical_agent_session_key(driver: &str, native_session_id: &str) -> String {
    let raw = native_session_id.trim();
    if raw.is_empty() {
        return String::new();
    }
    if raw.starts_with("as_") {
        return raw.to_string();
    }
    format!("as_{}_{}", normalize_agent_driver_key(driver), raw)
}

/// Generates a stable unique tab owner ID (`ht_<8hex>`) for standalone Agent tabs.
pub fn generate_tab_uid() -> String {
    use std::sync::atomic::{AtomicU64, Ordering};
    static COUNTER: AtomicU64 = AtomicU64::new(1);
    let nanos = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|d| d.as_nanos() as u64)
        .unwrap_or(0);
    let seq = COUNTER.fetch_add(1, Ordering::Relaxed);
    let mixed = nanos.wrapping_mul(0x9E37_79B9_7F4A_7C15) ^ seq.wrapping_mul(0xBF58_476D_1CE4_E5B9);
    format!("ht_{:08x}", (mixed ^ (mixed >> 32)) as u32)
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
#[serde(tag = "kind", rename_all = "snake_case")]
pub enum SavedTabDescriptor {
    Agent {
        member_name: String,
        #[serde(default)]
        was_live: bool,
        #[serde(default)]
        native_session_id: Option<String>,
        #[serde(default, skip_serializing_if = "Option::is_none")]
        pty_id: Option<String>,
    },
    Shell {
        title: String,
        work_dir: String,
        #[serde(default)]
        agent_driver: Option<String>,
        #[serde(default)]
        native_session_id: Option<String>,
        #[serde(default, skip_serializing_if = "Option::is_none")]
        pty_id: Option<String>,
        #[serde(default, skip_serializing_if = "Option::is_none")]
        tab_uid: Option<String>,
    },
    File {
        root_dir: String,
        rel_path: String,
    },
    Diff {
        work_dir: String,
        rel_path: String,
    },
    Web {
        title: String,
        url: String,
        is_pdf: bool,
    },
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct SavedSessionTabs {
    #[serde(default)]
    pub tabs: Vec<SavedTabDescriptor>,
    #[serde(default)]
    pub active_index: usize,
    #[serde(default)]
    pub active_member_name: String,
    #[serde(default)]
    pub plan_focused: bool,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct ProjectGroup {
    #[serde(default)]
    pub id: String,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub projects: Vec<String>,
    #[serde(default)]
    pub collapsed: bool,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct ListeningPort {
    #[serde(default)]
    pub port: u16,
    #[serde(default)]
    pub pid: u32,
    #[serde(default)]
    pub process: String,
    #[serde(default)]
    pub addr: String,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum NavRailMode {
    #[default]
    Workspace,
    Inbox,
    #[allow(dead_code)]
    QuickCommands,
    Settings,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum SettingsCategory {
    #[default]
    Appearance,
    Terminal,
    Agents,
    NetworkProxy,
    PrivacyPermissions,
    Notifications,
    RemotePeers,
    #[allow(dead_code)]
    QuickCommands,
    SkillsMcp,
    Shortcuts,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum DiffViewMode {
    #[default]
    Unified,
    SideBySide,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct TemplateRoleDto {
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub name: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub role: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub driver: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub model: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub workspace: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub primary_repo: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub scope_path: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub lifecycle: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub soul_prompt: String,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct TeamTemplateDto {
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub id: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub name: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub description: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub mode: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub governance: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub charter_rules: Vec<String>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub roles: Vec<TemplateRoleDto>,
}

impl TeamTemplateDto {
    /// Offline fallback presets matching the 4 built-in Go backend templates.
    pub fn builtin_fallbacks() -> Vec<Self> {
        vec![
            Self {
                id: "multirepo-cooperative".into(),
                name: "多模块协同分治组".into(),
                description: "非对抗平行分治：scout 只读并发探测定位，builder 按模块或子目录独立落盘实现。".into(),
                mode: "team".into(),
                governance: "cooperative".into(),
                charter_rules: vec![],
                roles: vec![
                    TemplateRoleDto {
                        name: "scout".into(),
                        role: "worker".into(),
                        driver: "agy".into(),
                        workspace: "readonly".into(),
                        ..Default::default()
                    },
                    TemplateRoleDto {
                        name: "builder".into(),
                        role: "worker".into(),
                        driver: "codex".into(),
                        workspace: "inherit".into(),
                        ..Default::default()
                    },
                ],
            },
            Self {
                id: "fullstack-redblue".into(),
                name: "全栈红蓝对抗组".into(),
                description: "coder 负责最小化实现与单测，verifier 在独立 worktree 审校阻断回归。".into(),
                mode: "team".into(),
                governance: "adversarial".into(),
                charter_rules: vec![],
                roles: vec![
                    TemplateRoleDto {
                        name: "coder".into(),
                        role: "worker".into(),
                        driver: "codex".into(),
                        workspace: "inherit".into(),
                        ..Default::default()
                    },
                    TemplateRoleDto {
                        name: "verifier".into(),
                        role: "verifier".into(),
                        driver: "agy".into(),
                        workspace: "worktree".into(),
                        ..Default::default()
                    },
                ],
            },
            Self {
                id: "writing-editorial".into(),
                name: "多智能体写作编审组".into(),
                description: "writer 执笔成稿，fact-checker 事实核查，humanizer 去 AI 味自然润色。".into(),
                mode: "writing".into(),
                governance: "cooperative".into(),
                charter_rules: vec![],
                roles: vec![
                    TemplateRoleDto {
                        name: "writer".into(),
                        role: "worker".into(),
                        driver: "claude".into(),
                        workspace: "inherit".into(),
                        ..Default::default()
                    },
                    TemplateRoleDto {
                        name: "fact-checker".into(),
                        role: "verifier".into(),
                        driver: "agy".into(),
                        workspace: "readonly".into(),
                        ..Default::default()
                    },
                    TemplateRoleDto {
                        name: "humanizer".into(),
                        role: "verifier".into(),
                        driver: "claude".into(),
                        workspace: "inherit".into(),
                        ..Default::default()
                    },
                ],
            },
            Self {
                id: "research-synthesis".into(),
                name: "并行调研综合组".into(),
                description: "双路独立调研员交叉取证避免确认偏差，synthesizer 综合输出研报。".into(),
                mode: "research".into(),
                governance: "cooperative".into(),
                charter_rules: vec![],
                roles: vec![
                    TemplateRoleDto {
                        name: "researcher-a".into(),
                        role: "worker".into(),
                        driver: "agy".into(),
                        workspace: "worktree".into(),
                        ..Default::default()
                    },
                    TemplateRoleDto {
                        name: "researcher-b".into(),
                        role: "worker".into(),
                        driver: "codex".into(),
                        workspace: "worktree".into(),
                        ..Default::default()
                    },
                    TemplateRoleDto {
                        name: "synthesizer".into(),
                        role: "verifier".into(),
                        driver: "claude".into(),
                        workspace: "inherit".into(),
                        ..Default::default()
                    },
                ],
            },
        ]
    }
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct AtlasDocDto {
    #[serde(default)]
    pub exists: bool,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub level: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub content: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub path: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub updated_at: i64,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub byte_size: usize,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub source_project: String,
    #[serde(default)]
    pub building: bool,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct MemoryDocDto {
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub version: i32,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub content: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub path: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub updated_at: i64,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub byte_size: usize,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct RoleSoulItemDto {
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub name: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub role: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub path: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub exists: bool,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub preview: String,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct RoleSoulReadDto {
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub target: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub path: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub exists: bool,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub content: String,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct RoleSoulWriteDto {
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub target: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub path: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub byte_size: usize,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub truncated: bool,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct TriggerDto {
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub id: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub session_id: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub kind: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub name: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub expr: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub interval_secs: i32,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub timeout_secs: i32,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub wake_member: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub wake_prompt: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub max_runs: i32,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub run_count: i32,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub status: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub last_result: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub created_at: i64,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct PeerDto {
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub name: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub url: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub default_work_dir: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub added_at: i64,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct McpSharedProcessStatusDto {
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub server_id: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub server_name: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub running: bool,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub pid: i32,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub started_at: i64,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub request_count: i64,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub last_error: String,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct McpManagedServerDto {
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub id: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub name: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub transport: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub command: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub args: Vec<String>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub env_keys: Vec<String>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub has_secrets: bool,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub url: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub header_keys: Vec<String>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub enabled: bool,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub disabled_agents: Vec<String>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub workspaces: Vec<String>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub shared_process: bool,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub normalize_schema_for_agy: bool,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub delivery_mode: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub source_hint: String,
    #[serde(default)]
    pub shared_runtime: Option<McpSharedProcessStatusDto>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub created_at: i64,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub updated_at: i64,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct McpDiscoveredSourceDto {
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub agent: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub scope: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub file_path: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub disabled: bool,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct McpDiscoveredServerDto {
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub key: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub name: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub transport: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub command: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub args: Vec<String>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub env_keys: Vec<String>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub url: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub header_keys: Vec<String>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub sources: Vec<McpDiscoveredSourceDto>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub already_managed: bool,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub managed_id: String,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct McpToolSummaryDto {
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub name: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub description: String,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct McpInspectResultDto {
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub name: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub transport: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub ok: bool,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub latency_ms: i64,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub server_info: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub tools: Vec<McpToolSummaryDto>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub error: String,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct McpOverviewDto {
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub proxy_running: bool,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub proxy_base_url: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub syncable_agents: Vec<String>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub installed_agents: Vec<String>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub managed: Vec<McpManagedServerDto>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub discovered: Vec<McpDiscoveredServerDto>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub shared_processes: Vec<McpSharedProcessStatusDto>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub scanned_at: i64,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct McpSyncResultDto {
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub agent: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub file_path: String,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub added: Vec<String>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub updated: Vec<String>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub removed: Vec<String>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub skipped: bool,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub error: String,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct McpUpsertInput {
    #[serde(skip_serializing_if = "String::is_empty")]
    pub id: String,
    pub name: String,
    pub transport: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub command: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub args: Vec<String>,
    #[serde(skip_serializing_if = "std::collections::BTreeMap::is_empty")]
    pub env: std::collections::BTreeMap<String, String>,
    pub keep_existing_env: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub url: String,
    #[serde(skip_serializing_if = "std::collections::BTreeMap::is_empty")]
    pub headers: std::collections::BTreeMap<String, String>,
    pub keep_existing_headers: bool,
    pub enabled: Option<bool>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub disabled_agents: Vec<String>,
    pub shared_process: Option<bool>,
    pub normalize_schema_for_agy: Option<bool>,
}

#[cfg(test)]
mod tests {
    use super::*;

    fn mk_member(name: &str, role: &str, state: &str, reason: &str, created_at: i64) -> Member {
        Member {
            name: name.into(),
            role: role.into(),
            state: state.into(),
            state_reason: reason.into(),
            created_at,
            ..Default::default()
        }
    }

    #[test]
    fn test_member_tier_classification() {
        assert_eq!(
            mk_member("coord", "coordinator", "waiting", "", 1).tier(),
            MemberTier::Normal
        );
        // Manual pause stays in Normal tier (not Abnormal)
        assert_eq!(
            mk_member("gpt", "worker", "hibernated", "manual_pause", 2).tier(),
            MemberTier::Normal
        );
        // Abnormal states & reasons
        assert_eq!(
            mk_member("bad1", "worker", "failed", "", 3).tier(),
            MemberTier::Abnormal
        );
        assert_eq!(
            mk_member("bad2", "worker", "error", "", 4).tier(),
            MemberTier::Abnormal
        );
        assert_eq!(
            mk_member("bad3", "worker", "blocked", "", 5).tier(),
            MemberTier::Abnormal
        );
        assert_eq!(
            mk_member("bad4", "worker", "needs_human", "", 6).tier(),
            MemberTier::Abnormal
        );
        assert_eq!(
            mk_member("q", "worker", "hibernated", "quota_exhausted", 7).tier(),
            MemberTier::Abnormal
        );
        assert_eq!(
            mk_member("ttl", "worker", "paused", "ttl_expired_dirty", 8).tier(),
            MemberTier::Abnormal
        );
        // Retired states
        let k = mk_member("old1", "worker", "killed", "retired", 9);
        assert!(k.is_retired());
        assert!(!k.is_abnormal());
        assert_eq!(k.tier(), MemberTier::Retired);

        let r = mk_member("old2", "verifier", "retired", "", 10);
        assert!(r.is_retired());
        assert_eq!(r.tier(), MemberTier::Retired);
    }

    #[test]
    fn test_sort_and_partition_members_for_display() {
        let input = vec![
            mk_member("old-b", "worker", "killed", "", 50),
            mk_member("err-b", "worker", "failed", "crash", 40),
            mk_member("ver1", "verifier", "waiting", "", 15),
            mk_member("mon1", "monitor", "working", "", 10),
            mk_member("paused-ok", "worker", "hibernated", "manual_pause", 25),
            mk_member("w1", "worker", "waiting", "", 20),
            mk_member("quota-a", "worker", "hibernated", "quota_exhausted", 30),
            mk_member("old-a", "verifier", "retired", "", 12),
            mk_member("coord", "coordinator", "waiting", "", 100),
            mk_member("dirty-ttl", "worker", "hibernated", "ttl_expired_dirty", 35),
        ];

        let (normal, abnormal, retired) = partition_members_by_tier(&input);

        let normal_names: Vec<&str> = normal.iter().map(|m| m.name.as_str()).collect();
        let abnormal_names: Vec<&str> = abnormal.iter().map(|m| m.name.as_str()).collect();
        let retired_names: Vec<&str> = retired.iter().map(|m| m.name.as_str()).collect();

        // coord always 1st, then worker (by created_at), then verifier, then monitor
        assert_eq!(
            normal_names,
            vec!["coord", "w1", "paused-ok", "ver1", "mon1"]
        );
        // Abnormal sorted by created_at ASC, name ASC
        assert_eq!(abnormal_names, vec!["quota-a", "dirty-ttl", "err-b"]);
        // Retired last, sorted by created_at ASC, name ASC
        assert_eq!(retired_names, vec!["old-a", "old-b"]);

        let mut all = input.clone();
        sort_members_for_display(&mut all);
        let all_names: Vec<&str> = all.iter().map(|m| m.name.as_str()).collect();
        assert_eq!(
            all_names,
            vec![
                "coord",
                "w1",
                "paused-ok",
                "ver1",
                "mon1",
                "quota-a",
                "dirty-ttl",
                "err-b",
                "old-a",
                "old-b",
            ]
        );
    }

    #[test]
    fn test_effective_extra_dirs_filters_non_git_and_nested_children() {
        let sess = Session {
            repo_root: "/tmp/mono".into(),
            sub_repos: vec![
                SubRepoSpec {
                    name: "assets".into(),
                    path: "/tmp/mono/assets".into(),
                    is_git: false,
                    effective_path: "/tmp/mono/assets".into(),
                    ..Default::default()
                },
                SubRepoSpec {
                    name: "nested-git".into(),
                    path: "/tmp/mono/nested-git".into(),
                    is_git: true,
                    effective_path: "/tmp/mono/nested-git".into(),
                    ..Default::default()
                },
                SubRepoSpec {
                    name: "sibling-git".into(),
                    path: "/tmp/sibling-git".into(),
                    is_git: true,
                    effective_path: "/tmp/sibling-git".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        };
        assert_eq!(
            sess.effective_extra_dirs("/tmp/mono"),
            vec!["/tmp/sibling-git".to_string()]
        );
    }

    #[test]
    fn test_valid_sub_repos_rejects_plain_subfolders_inside_standalone_git_repo() {
        let tmp = tempfile::tempdir().unwrap();
        let root = tmp.path();
        std::fs::create_dir_all(root.join(".git")).unwrap();
        let plain_src = root.join("src");
        let plain_assets = root.join("assets");
        let real_submodule = root.join("vendor-sub");
        std::fs::create_dir_all(&plain_src).unwrap();
        std::fs::create_dir_all(&plain_assets).unwrap();
        std::fs::create_dir_all(real_submodule.join(".git")).unwrap();

        let sess = Session {
            repo_root: root.to_string_lossy().to_string(),
            sub_repos: vec![
                SubRepoSpec {
                    name: "src".into(),
                    path: plain_src.to_string_lossy().to_string(),
                    is_git: true,
                    effective_path: plain_src.to_string_lossy().to_string(),
                    ..Default::default()
                },
                SubRepoSpec {
                    name: "assets".into(),
                    path: plain_assets.to_string_lossy().to_string(),
                    is_git: true,
                    effective_path: plain_assets.to_string_lossy().to_string(),
                    ..Default::default()
                },
                SubRepoSpec {
                    name: "vendor-sub".into(),
                    path: real_submodule.to_string_lossy().to_string(),
                    is_git: true,
                    effective_path: real_submodule.to_string_lossy().to_string(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        };

        let valid = sess.valid_sub_repos();
        assert_eq!(valid.len(), 1);
        assert_eq!(valid[0].name, "vendor-sub");
    }

    #[test]
    fn test_board_post_and_session_status_new_fields_and_legacy_compat() {
        // 1. Full new protocol JSON payload (Decision card + silent + untrusted_source + multi-repo commits)
        let rich_json = r#"{
            "session_id": "hs_01",
            "seq": 12,
            "author": "coord",
            "mentions": ["human"],
            "type": "BLOCKER",
            "title": "确认发布策略",
            "body": "请选择灰度发布方案",
            "lock_repo": "api-py",
            "commits": {
                "api-py": "1111111aaaaaaa",
                "ios": "2222222bbbbbbb"
            },
            "silent": true,
            "ask": "是否先灰度 10% 流量？",
            "options": [
                {
                    "id": "opt_canary",
                    "label": "灰度 10%",
                    "description": "先观察 30 分钟错误率",
                    "recommended": true
                },
                {
                    "id": "opt_full",
                    "label": "直接全量",
                    "description": "跳过灰度直接发布",
                    "recommended": false
                }
            ],
            "answered_option": "opt_canary",
            "answered_by_seq": 13,
            "untrusted_source": "github-issue#42"
        }"#;
        let rich: BoardPost = serde_json::from_str(rich_json).unwrap();
        assert_eq!(rich.seq, 12);
        assert_eq!(rich.lock_repo, "api-py");
        assert_eq!(rich.commits.get("api-py").map(String::as_str), Some("1111111aaaaaaa"));
        assert_eq!(rich.commits.get("ios").map(String::as_str), Some("2222222bbbbbbb"));
        assert!(rich.silent);
        assert_eq!(rich.ask, "是否先灰度 10% 流量？");
        assert_eq!(rich.options.len(), 2);
        assert_eq!(rich.options[0].id, "opt_canary");
        assert_eq!(rich.options[0].label, "灰度 10%");
        assert_eq!(rich.options[0].description, "先观察 30 分钟错误率");
        assert!(rich.options[0].recommended);
        assert_eq!(rich.options[0].id_or_label(), "opt_canary");
        assert!(!rich.options[1].recommended);
        assert_eq!(rich.answered_option, "opt_canary");
        assert_eq!(rich.answered_by_seq, 13);
        assert_eq!(rich.untrusted_source, "github-issue#42");
        assert!(rich.has_decision_card());
        assert!(rich.is_decision_answered());

        // 2. Legacy JSON missing all new fields
        let legacy_json = r#"{
            "session_id": "hs_old",
            "seq": 3,
            "author": "worker",
            "type": "PATCH",
            "body": "legacy post"
        }"#;
        let legacy: BoardPost = serde_json::from_str(legacy_json).unwrap();
        assert_eq!(legacy.seq, 3);
        assert!(legacy.lock_repo.is_empty());
        assert!(legacy.commits.is_empty());
        assert!(!legacy.silent);
        assert!(legacy.ask.is_empty());
        assert!(legacy.options.is_empty());
        assert!(legacy.answered_option.is_empty());
        assert_eq!(legacy.answered_by_seq, 0);
        assert!(legacy.untrusted_source.is_empty());
        assert!(!legacy.has_decision_card());
        assert!(!legacy.is_decision_answered());

        // 3. Explicit null values must deserialize cleanly into defaults
        let null_json = r#"{
            "session_id": "hs_null",
            "seq": 4,
            "author": "worker",
            "mentions": null,
            "type": "PROGRESS",
            "lock_repo": null,
            "commits": null,
            "silent": null,
            "ask": null,
            "options": null,
            "answered_option": null,
            "answered_by_seq": null,
            "untrusted_source": null
        }"#;
        let nulled: BoardPost = serde_json::from_str(null_json).unwrap();
        assert!(nulled.mentions.is_empty());
        assert!(nulled.commits.is_empty());
        assert!(nulled.options.is_empty());
        assert!(!nulled.silent);
        assert_eq!(nulled.answered_by_seq, 0);

        // 4. SessionStatus multi-repo leases + Member primary_repo/remote_peer compatibility
        let status_json = r#"{
            "session": { "id": "hs_multi", "repo_root": "/tmp/ws" },
            "lease": { "session_id": "hs_multi", "repo_root": "/tmp/ws", "owner_member": "coord" },
            "leases": [
                { "session_id": "hs_multi", "repo_root": "/tmp/ws/api-py", "owner_member": "py" },
                { "session_id": "hs_multi", "repo_root": "/tmp/ws/ios", "owner_member": "ios" }
            ],
            "members": [
                { "name": "py", "role": "worker", "primary_repo": "api-py", "remote_peer": "mac-mini" },
                { "name": "legacy-w", "role": "worker" }
            ]
        }"#;
        let status: SessionStatus = serde_json::from_str(status_json).unwrap();
        assert_eq!(status.leases.len(), 2);
        assert_eq!(status.leases[0].owner_member, "py");
        assert_eq!(status.leases[1].owner_member, "ios");
        assert_eq!(status.members[0].primary_repo, "api-py");
        assert_eq!(status.members[0].remote_peer, "mac-mini");
        assert!(status.members[1].primary_repo.is_empty());
        assert!(status.members[1].remote_peer.is_empty());

        let status_null_leases: SessionStatus =
            serde_json::from_str(r#"{ "leases": null }"#).unwrap();
        assert!(status_null_leases.leases.is_empty());
    }

    #[test]
    fn test_plan_thread_dag_fields_and_legacy_compat() {
        let dag_json = r#"{
            "id": "t3",
            "name": "联调支付接口",
            "owner": "ios",
            "status": "pending",
            "summary": "等待后端 schema 与签名库完成",
            "deps": ["t1", "t2"],
            "deliverable": "ios/PaymentClient.swift + 单测",
            "commit_sha": "deadbeef1234",
            "post_seq": 27
        }"#;
        let th: PlanThread = serde_json::from_str(dag_json).unwrap();
        assert_eq!(th.id, "t3");
        assert_eq!(th.deps, vec!["t1", "t2"]);
        assert_eq!(th.deliverable, "ios/PaymentClient.swift + 单测");
        assert_eq!(th.commit_sha, "deadbeef1234");
        assert_eq!(th.post_seq, 27);

        let legacy_th: PlanThread = serde_json::from_str(
            r#"{ "id": "t0", "name": "旧线程", "status": "done", "deps": null }"#,
        )
        .unwrap();
        assert_eq!(legacy_th.id, "t0");
        assert!(legacy_th.deps.is_empty());
        assert!(legacy_th.deliverable.is_empty());
        assert!(legacy_th.commit_sha.is_empty());
        assert_eq!(legacy_th.post_seq, 0);
    }

    #[test]
    fn test_diff_line_comments_crud_grouping_and_markdown() {
        let mut comments: Vec<DiffLineComment> = Vec::new();
        let mut next_id: u64 = 1;

        // Blank comments must be rejected
        assert_eq!(
            add_diff_line_comment(&mut comments, &mut next_id, "src/a.rs", "new", 10, "let x = 1;", "   "),
            None
        );
        assert!(comments.is_empty());

        // Add comments across multiple files in unsorted order
        let id1 = add_diff_line_comment(
            &mut comments,
            &mut next_id,
            "src/zeta.rs",
            "new",
            42,
            "unwrap()",
            "避免直接 unwrap，请返回 anyhow 错误",
        )
        .unwrap();
        let id2 = add_diff_line_comment(
            &mut comments,
            &mut next_id,
            "src/alpha.rs",
            "new",
            25,
            "let timeout = 1;",
            "超时时间过短，建议至少 5 秒",
        )
        .unwrap();
        let id3 = add_diff_line_comment(
            &mut comments,
            &mut next_id,
            "src/alpha.rs",
            "new",
            10,
            "pub fn run()",
            "需要补充文档注释",
        )
        .unwrap();
        let id4 = add_diff_line_comment(
            &mut comments,
            &mut next_id,
            "src/alpha.rs",
            "old",
            10,
            "fn run()",
            "确认旧签名没有外部调用方遗漏",
        )
        .unwrap();
        let id5 = add_diff_line_comment(
            &mut comments,
            &mut next_id,
            "src/mid.rs",
            "new",
            7,
            "todo!()",
            "临时占位，记得删除",
        )
        .unwrap();

        assert_eq!((id1, id2, id3, id4, id5), (1, 2, 3, 4, 5));
        assert_eq!(comments.len(), 5);

        // Remove one comment and verify unknown id returns false
        assert!(remove_diff_line_comment(&mut comments, id5));
        assert!(!remove_diff_line_comment(&mut comments, 999));
        assert_eq!(comments.len(), 4);

        // Verify deterministic multi-file alphabetical grouping and intra-file line+side sorting
        let grouped = group_diff_comments_by_file(&comments);
        let keys: Vec<&str> = grouped.keys().map(String::as_str).collect();
        assert_eq!(keys, vec!["src/alpha.rs", "src/zeta.rs"]);
        let alpha = &grouped["src/alpha.rs"];
        assert_eq!(alpha.len(), 3);
        assert_eq!((alpha[0].line_no, alpha[0].side.as_str()), (10, "old"));
        assert_eq!((alpha[1].line_no, alpha[1].side.as_str()), (10, "new"));
        assert_eq!((alpha[2].line_no, alpha[2].side.as_str()), (25, "new"));

        // Verify formatted Markdown review body
        let md = format_diff_review_markdown(&comments);
        assert!(md.contains("共 4 条 Git Diff 行级审查批注（涉及 2 个文件）"));
        assert!(md.contains("### `src/alpha.rs`"));
        assert!(md.contains("### `src/zeta.rs`"));
        assert!(md.contains("- **`src/alpha.rs:10`** (旧行): 确认旧签名没有外部调用方遗漏"));
        assert!(md.contains("- **`src/alpha.rs:10`** (新行): 需要补充文档注释"));
        assert!(md.contains("- **`src/alpha.rs:25`** (新行): 超时时间过短，建议至少 5 秒"));
        assert!(md.contains("- **`src/zeta.rs:42`** (新行): 避免直接 unwrap，请返回 anyhow 错误"));
        assert!(md.contains("> `unwrap()`"));
        assert!(!md.contains("src/mid.rs"));

        let pos_alpha_10_old = md.find("`src/alpha.rs:10`** (旧行)").unwrap();
        let pos_alpha_10_new = md.find("`src/alpha.rs:10`** (新行)").unwrap();
        let pos_alpha_25 = md.find("`src/alpha.rs:25`").unwrap();
        let pos_zeta_42 = md.find("`src/zeta.rs:42`").unwrap();
        assert!(pos_alpha_10_old < pos_alpha_10_new);
        assert!(pos_alpha_10_new < pos_alpha_25);
        assert!(pos_alpha_25 < pos_zeta_42);

        // Empty list returns empty Markdown
        assert_eq!(format_diff_review_markdown(&[]), "");
    }

    #[test]
    fn test_worktree_repo_row_matching_and_branch_aggregation() {
        let mut checked_out = BTreeMap::new();
        checked_out.insert("develop".to_string(), "/tmp/repo-a".to_string());

        let row_a = WorktreeRepoRow::from_info(RepoBranchInfo {
            name: "repo-a".into(),
            source_path: "/tmp/repo-a".into(),
            main_repo_path: "/tmp/repo-a".into(),
            is_git: true,
            has_remote: true,
            has_submodules: false,
            source_branch: "develop".into(),
            default_base_ref: "develop".into(),
            local_branches: vec!["develop".into(), "main".into()],
            remote_branches: vec!["origin/main".into(), "origin/topic/v2".into()],
            checked_out_branches: checked_out,
            fetch_warning: String::new(),
        });
        let row_b = WorktreeRepoRow::from_info(RepoBranchInfo {
            name: "repo-b".into(),
            source_path: "/tmp/repo-b".into(),
            main_repo_path: "/tmp/repo-b".into(),
            is_git: true,
            has_remote: false,
            has_submodules: false,
            source_branch: "main".into(),
            default_base_ref: "main".into(),
            local_branches: vec!["main".into()],
            remote_branches: vec![],
            checked_out_branches: BTreeMap::new(),
            fetch_warning: String::new(),
        });

        assert_eq!(row_a.base_ref, "develop");
        assert_eq!(row_b.base_ref, "main");
        assert_eq!(
            row_a.match_target_branch("develop"),
            WorktreeBranchMatch::LocalOccupied("/tmp/repo-a".into())
        );
        assert_eq!(
            row_a.match_target_branch("main"),
            WorktreeBranchMatch::Local("main".into())
        );
        assert_eq!(
            row_a.match_target_branch("topic/v2"),
            WorktreeBranchMatch::Remote("origin/topic/v2".into())
        );
        assert_eq!(
            row_b.match_target_branch("topic/v2"),
            WorktreeBranchMatch::NotFound
        );

        let agg = aggregate_candidate_branches(&[row_a, row_b]);
        assert_eq!(agg.first().map(|x| (x.0.as_str(), x.2)), Some(("main", 2)));
        assert!(agg.iter().any(|(name, is_remote, _)| name == "topic/v2" && *is_remote));
    }

    #[test]
    fn test_six_pillars_new_dtos_deserialization_and_null_tolerance() {
        let tmpl_json = r##"{
            "id": "fullstack-redblue",
            "name": "全栈红蓝对抗工程团队",
            "description": "红蓝对抗协作",
            "mode": "team",
            "charter_rules": ["规则1", "规则2"],
            "roles": [
                {
                    "name": "coder",
                    "role": "worker",
                    "driver": "codex",
                    "model": "gpt-5.4",
                    "workspace": "inherit",
                    "primary_repo": "api-py",
                    "soul_prompt": "# Coder"
                }
            ]
        }"##;
        let tmpl: TeamTemplateDto = serde_json::from_str(tmpl_json).unwrap();
        assert_eq!(tmpl.id, "fullstack-redblue");
        assert_eq!(tmpl.mode, "team");
        assert_eq!(tmpl.charter_rules.len(), 2);
        assert_eq!(tmpl.roles.len(), 1);
        assert_eq!(tmpl.roles[0].primary_repo, "api-py");
        assert_eq!(tmpl.roles[0].soul_prompt, "# Coder");

        let fallbacks = TeamTemplateDto::builtin_fallbacks();
        assert_eq!(fallbacks.len(), 4);
        assert_eq!(fallbacks[0].id, "multirepo-cooperative");
        assert_eq!(fallbacks[0].mode, "team");
        assert_eq!(fallbacks[0].governance, "cooperative");
        assert_eq!(fallbacks[1].id, "fullstack-redblue");
        assert_eq!(fallbacks[1].governance, "adversarial");
        assert_eq!(fallbacks[2].id, "writing-editorial");
        assert_eq!(fallbacks[2].mode, "writing");
        assert_eq!(fallbacks[3].id, "research-synthesis");
        assert_eq!(fallbacks[3].mode, "research");

        let atlas: AtlasDocDto = serde_json::from_str(
            r##"{
                "exists": true,
                "level": "L1",
                "content": "# Workspace Atlas",
                "path": "/repo/.hive/ATLAS.md",
                "updated_at": 1735000300,
                "byte_size": 17,
                "source_project": "/src",
                "building": false
            }"##,
        )
        .unwrap();
        assert!(atlas.exists);
        assert_eq!(atlas.level, "L1");
        assert_eq!(atlas.source_project, "/src");
        assert!(!atlas.building);

        let sess_solo: Session = serde_json::from_str(r#"{"id":"hs_s","mode":"solo"}"#).unwrap();
        assert_eq!(sess_solo.effective_governance(), "autonomous");
        let sess_coop: Session =
            serde_json::from_str(r#"{"id":"hs_c","mode":"team","governance":"cooperative"}"#)
                .unwrap();
        assert_eq!(sess_coop.effective_governance(), "cooperative");
        let mem_eph: Member = serde_json::from_str(
            r#"{"name":"scout-1","lifecycle":"ephemeral","workspace_mode":"scoped_dir","scope_path":"services/api"}"#,
        )
        .unwrap();
        assert!(mem_eph.is_ephemeral());
        assert_eq!(mem_eph.scope_path, "services/api");

        let wt_res: CreateWorktreeProjectResult = serde_json::from_str(
            r#"{"project_root":"/wt/p","single_repo":false,"source_project_root":"/src/p","backfilled_source_atlas":true}"#,
        )
        .unwrap();
        assert!(wt_res.backfilled_source_atlas);
        assert_eq!(wt_res.source_project_root, "/src/p");

        let mem_json = r###"{
            "version": 4,
            "content": "## 经验\n- 覆盖索引",
            "path": "/repo/.hive/MEMORY.md",
            "updated_at": 1735000000,
            "byte_size": 512
        }"###;
        let mem: MemoryDocDto = serde_json::from_str(mem_json).unwrap();
        assert_eq!(mem.version, 4);
        assert_eq!(mem.byte_size, 512);
        assert_eq!(mem.path, "/repo/.hive/MEMORY.md");

        let soul_item: RoleSoulItemDto = serde_json::from_str(
            r##"{ "name": "coder", "role": "worker", "path": "/repo/.hive/roles/coder.md", "exists": true, "preview": "主程" }"##,
        )
        .unwrap();
        assert!(soul_item.exists);
        assert_eq!(soul_item.name, "coder");

        let soul_read: RoleSoulReadDto = serde_json::from_str(
            r##"{ "target": "coder", "path": "/repo/.hive/roles/coder.md", "exists": true, "content": "# Coder Soul" }"##,
        )
        .unwrap();
        assert_eq!(soul_read.target, "coder");
        assert_eq!(soul_read.content, "# Coder Soul");

        let soul_write: RoleSoulWriteDto = serde_json::from_str(
            r##"{ "target": "writer", "path": "/repo/.hive/roles/writer.md", "byte_size": 49 }"##,
        )
        .unwrap();
        assert_eq!(soul_write.target, "writer");
        assert_eq!(soul_write.path, "/repo/.hive/roles/writer.md");
        assert_eq!(soul_write.byte_size, 49);
        assert!(!soul_write.truncated);

        let soul_write_trunc: RoleSoulWriteDto = serde_json::from_str(
            r##"{ "target": "writer", "path": "/repo/.hive/roles/writer.md", "byte_size": 6144, "truncated": true }"##,
        )
        .unwrap();
        assert_eq!(soul_write_trunc.byte_size, 6144);
        assert!(soul_write_trunc.truncated);

        let trig: TriggerDto = serde_json::from_str(
            r#"{
                "id": "trg_01",
                "session_id": "hs_01",
                "kind": "cron",
                "name": "巡检",
                "expr": "@every 5m",
                "interval_secs": 60,
                "timeout_secs": 3600,
                "wake_member": "coord",
                "wake_prompt": "检查进度",
                "max_runs": 0,
                "run_count": 2,
                "status": "active",
                "last_result": "ok",
                "created_at": 1735000100
            }"#,
        )
        .unwrap();
        assert_eq!(trig.id, "trg_01");
        assert_eq!(trig.kind, "cron");
        assert_eq!(trig.run_count, 2);
        assert_eq!(trig.wake_member, "coord");

        let peer: PeerDto = serde_json::from_str(
            r#"{ "name": "mac-mini", "url": "http://10.0.0.8:18899", "default_work_dir": "/srv/work", "added_at": 1735000200 }"#,
        )
        .unwrap();
        assert_eq!(peer.name, "mac-mini");
        assert_eq!(peer.default_work_dir, "/srv/work");

        // Explicit nulls deserialize safely to defaults.
        let null_tmpl: TeamTemplateDto =
            serde_json::from_str(r#"{ "id": null, "charter_rules": null, "roles": null }"#)
                .unwrap();
        assert!(null_tmpl.roles.is_empty());
        assert!(null_tmpl.charter_rules.is_empty());

        let null_trig: TriggerDto = serde_json::from_str(
            r#"{ "id": null, "run_count": null, "last_result": null, "max_runs": null }"#,
        )
        .unwrap();
        assert_eq!(null_trig.run_count, 0);
        assert!(null_trig.last_result.is_empty());
    }
}
