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

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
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

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct Session {
    #[serde(default)]
    pub id: String,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub repo_root: String,
    #[serde(default)]
    pub mode: String,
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
    pub members: Vec<Member>,
    #[serde(default, deserialize_with = "deserialize_null_default")]
    pub recent_posts: Vec<BoardPost>,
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
}

impl GitContext {
    pub fn dirty_total(&self) -> i32 {
        self.staged_count + self.modified_count + self.untracked_count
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
}
