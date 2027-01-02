use std::collections::{BTreeSet, HashMap, HashSet};
use std::fs::File;
use std::io::{BufRead, BufReader, Seek, SeekFrom};
use std::path::{Path, PathBuf};

use serde_json::Value;

use crate::agent_catalog::detect_agent_account;
use crate::models::{AgentSessionBinding, canonical_agent_session_key};

const MAX_HISTORY_READ_BYTES: u64 = 4 * 1024 * 1024;
const MAX_HISTORY_ENTRIES: usize = 300;
const DETAIL_TAIL_READ_BYTES: u64 = 256 * 1024;
const DETAIL_HEAD_READ_BYTES: u64 = 64 * 1024;

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct SessionDetailPreview {
    pub first_user: String,
    pub latest_user: String,
    pub latest_agent: String,
    pub account: String,
    pub log_path: String,
}

pub fn history_entry_key(driver: &str, session_id: &str) -> String {
    format!("{}:{}", driver.trim().to_ascii_lowercase(), session_id.trim())
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum HistoryScope {
    #[default]
    Session,
    Project,
    All,
}

impl HistoryScope {
    pub fn label(self) -> &'static str {
        match self {
            Self::Session => "会话",
            Self::Project => "项目",
            Self::All => "全部",
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
#[allow(dead_code)]
pub enum HistoryDriverFilter {
    #[default]
    All,
    Agy,
    Codex,
    Claude,
}

#[allow(dead_code)]
impl HistoryDriverFilter {
    pub fn label(self) -> &'static str {
        match self {
            Self::All => "全部驱动",
            Self::Agy => "agy",
            Self::Codex => "codex",
            Self::Claude => "claude",
        }
    }

    pub fn next(self) -> Self {
        match self {
            Self::All => Self::Agy,
            Self::Agy => Self::Codex,
            Self::Codex => Self::Claude,
            Self::Claude => Self::All,
        }
    }

    pub fn matches(self, driver: &str) -> bool {
        match self {
            Self::All => true,
            Self::Agy => driver.eq_ignore_ascii_case("agy"),
            Self::Codex => driver.eq_ignore_ascii_case("codex"),
            Self::Claude => driver.eq_ignore_ascii_case("claude"),
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum HistoryGroupBy {
    #[default]
    Time,
    Driver,
    Project,
}

impl HistoryGroupBy {
    #[allow(dead_code)]
    pub const ALL: &'static [HistoryGroupBy] = &[Self::Time, Self::Project, Self::Driver];

    pub fn label(self) -> &'static str {
        match self {
            Self::Time => "按时间",
            Self::Driver => "按智能体",
            Self::Project => "按项目",
        }
    }

    #[allow(dead_code)]
    pub fn next(self) -> Self {
        match self {
            Self::Time => Self::Driver,
            Self::Driver => Self::Project,
            Self::Project => Self::Time,
        }
    }
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct AgentHistoryEntry {
    pub driver: String,
    pub session_id: String,
    pub agent_session_key: String,
    pub title: String,
    pub workspace: String,
    pub project_name: String,
    pub first_ts: i64,
    pub last_ts: i64,
    pub turn_count: usize,
    pub hive_session_id: Option<String>,
    pub hive_member_name: Option<String>,
    pub owner_kind: Option<String>,
    pub owner_id: Option<String>,
    pub binding_project_id: Option<String>,
    pub binding_repo_root: Option<String>,
}

fn normalize_unix_ts(raw: i64) -> i64 {
    if raw <= 0 {
        return 0;
    }
    // Millisecond epoch timestamps (>= year 2286 in seconds, typical JS Date.now())
    if raw > 10_000_000_000 {
        raw / 1000
    } else {
        raw
    }
}

fn clean_title_snippet(raw: &str) -> String {
    let mut out = String::new();
    let mut last_ws = false;
    for ch in raw.trim().chars() {
        if ch.is_whitespace() {
            if !last_ws && !out.is_empty() {
                out.push(' ');
                last_ws = true;
            }
        } else {
            out.push(ch);
            last_ws = false;
        }
        if out.chars().count() >= 110 {
            out.push('…');
            break;
        }
    }
    out.trim().to_string()
}

fn extract_project_name(workspace: &str) -> String {
    let trimmed = workspace.trim().trim_end_matches('/');
    if trimmed.is_empty() {
        return "未关联目录".to_string();
    }
    Path::new(trimmed)
        .file_name()
        .map(|s| s.to_string_lossy().to_string())
        .filter(|s| !s.is_empty())
        .unwrap_or_else(|| trimmed.to_string())
}

fn read_head_lines(path: &Path, max_bytes: u64) -> Vec<String> {
    let Ok(file) = File::open(path) else {
        return Vec::new();
    };
    let mut reader = BufReader::new(file);
    let mut lines = Vec::new();
    let mut read_bytes = 0u64;
    let mut buf = String::new();
    while read_bytes < max_bytes {
        buf.clear();
        let Ok(n) = reader.read_line(&mut buf) else {
            break;
        };
        if n == 0 {
            break;
        }
        read_bytes += n as u64;
        let trimmed = buf.trim();
        if !trimmed.is_empty() {
            lines.push(trimmed.to_string());
        }
    }
    lines
}

fn read_tail_lines(path: &Path, max_bytes: u64) -> Vec<String> {
    let Ok(mut file) = File::open(path) else {
        return Vec::new();
    };
    let len = file.metadata().map(|m| m.len()).unwrap_or(0);
    let mut skip_first_partial = false;
    if len > max_bytes {
        let _ = file.seek(SeekFrom::Start(len - max_bytes));
        skip_first_partial = true;
    }
    let reader = BufReader::new(file);
    let mut lines = Vec::new();
    for (idx, line) in reader.lines().enumerate() {
        let Ok(l) = line else { continue };
        if idx == 0 && skip_first_partial {
            continue;
        }
        if !l.trim().is_empty() {
            lines.push(l);
        }
    }
    lines
}

fn upsert_history(
    map: &mut HashMap<(String, String), AgentHistoryEntry>,
    driver: &str,
    session_id: String,
    title: String,
    workspace: String,
    ts: i64,
) {
    let sid = session_id.trim().to_string();
    if sid.is_empty() {
        return;
    }
    let clean_title = clean_title_snippet(&title);
    let clean_ws = workspace.trim().to_string();
    let key = (driver.to_string(), sid.clone());
    map.entry(key)
        .and_modify(|e| {
            e.turn_count += 1;
            if ts > 0 && (e.first_ts == 0 || ts < e.first_ts) {
                e.first_ts = ts;
            }
            if ts >= e.last_ts {
                e.last_ts = ts;
                if !clean_title.is_empty() {
                    e.title = clean_title.clone();
                }
                if !clean_ws.is_empty() {
                    e.workspace = clean_ws.clone();
                    e.project_name = extract_project_name(&clean_ws);
                }
            } else {
                if e.title.is_empty() && !clean_title.is_empty() {
                    e.title = clean_title.clone();
                }
                if e.workspace.is_empty() && !clean_ws.is_empty() {
                    e.workspace = clean_ws.clone();
                    e.project_name = extract_project_name(&clean_ws);
                }
            }
        })
        .or_insert_with(|| AgentHistoryEntry {
            driver: driver.to_string(),
            agent_session_key: canonical_agent_session_key(driver, &sid),
            session_id: sid,
            title: clean_title,
            project_name: extract_project_name(&clean_ws),
            workspace: clean_ws,
            first_ts: ts,
            last_ts: ts,
            turn_count: 1,
            hive_session_id: None,
            hive_member_name: None,
            owner_kind: None,
            owner_id: None,
            binding_project_id: None,
            binding_repo_root: None,
        });
}

fn scan_codex_session_cwds(codex_sessions_dir: &Path) -> HashMap<String, String> {
    let mut cwds = HashMap::new();
    if !codex_sessions_dir.is_dir() {
        return cwds;
    }
    let mut files: Vec<PathBuf> = Vec::new();
    collect_jsonl_files_bounded(codex_sessions_dir, 0, 4, 400, &mut files);
    for path in files {
        let Ok(file) = File::open(&path) else {
            continue;
        };
        let mut reader = BufReader::new(file);
        let mut first_line = String::new();
        if reader.read_line(&mut first_line).is_err() || first_line.trim().is_empty() {
            continue;
        }
        let Ok(val) = serde_json::from_str::<Value>(&first_line) else {
            continue;
        };
        let payload = val.get("payload").unwrap_or(&val);
        let sid = payload
            .get("id")
            .and_then(|v| v.as_str())
            .or_else(|| val.get("session_id").and_then(|v| v.as_str()))
            .unwrap_or("")
            .trim();
        let cwd = payload
            .get("cwd")
            .and_then(|v| v.as_str())
            .unwrap_or("")
            .trim();
        if !sid.is_empty() && !cwd.is_empty() {
            cwds.insert(sid.to_string(), cwd.to_string());
        }
    }
    cwds
}

fn collect_jsonl_files_bounded(
    dir: &Path,
    depth: usize,
    max_depth: usize,
    max_files: usize,
    out: &mut Vec<PathBuf>,
) {
    if depth > max_depth || out.len() >= max_files {
        return;
    }
    let Ok(rd) = std::fs::read_dir(dir) else {
        return;
    };
    let mut entries: Vec<PathBuf> = rd.flatten().map(|e| e.path()).collect();
    entries.sort();
    entries.reverse(); // newest YYYY/MM/DD directories first
    for path in entries {
        if out.len() >= max_files {
            break;
        }
        if path.is_dir() {
            collect_jsonl_files_bounded(&path, depth + 1, max_depth, max_files, out);
        } else if path.extension().and_then(|e| e.to_str()) == Some("jsonl") {
            out.push(path);
        }
    }
}

/// Scans local `agy`, `codex`, and `claude` CLI history files under `home_dir`, enriches Codex
/// entries with session `cwd`, and attaches Hive session/member bindings where `native_session_id` matches.
/// `hive_members` elements are `(hive_session_id, member_name, native_session_id)`.
pub fn scan_agent_history_local(
    home_dir: &Path,
    hive_members: &[(String, String, String)],
) -> Vec<AgentHistoryEntry> {
    let mut map: HashMap<(String, String), AgentHistoryEntry> = HashMap::new();

    // 1. Antigravity (`~/.gemini/antigravity-cli/history.jsonl`)
    let agy_history = home_dir.join(".gemini/antigravity-cli/history.jsonl");
    for line in read_tail_lines(&agy_history, MAX_HISTORY_READ_BYTES) {
        let Ok(v) = serde_json::from_str::<Value>(&line) else {
            continue;
        };
        let sid = v
            .get("conversationId")
            .or_else(|| v.get("conversation_id"))
            .or_else(|| v.get("sessionId"))
            .and_then(|x| x.as_str())
            .unwrap_or("")
            .to_string();
        let display = v
            .get("display")
            .or_else(|| v.get("prompt"))
            .or_else(|| v.get("text"))
            .and_then(|x| x.as_str())
            .unwrap_or("")
            .to_string();
        let ws = v
            .get("workspace")
            .or_else(|| v.get("cwd"))
            .or_else(|| v.get("project"))
            .and_then(|x| x.as_str())
            .unwrap_or("")
            .to_string();
        let ts = v
            .get("timestamp")
            .or_else(|| v.get("ts"))
            .and_then(|x| x.as_i64())
            .map(normalize_unix_ts)
            .unwrap_or(0);
        upsert_history(&mut map, "agy", sid, display, ws, ts);
    }

    // 2. Codex (`~/.codex/history.jsonl` + `~/.codex/sessions/*/*/*.jsonl` cwd)
    let codex_history = home_dir.join(".codex/history.jsonl");
    let codex_cwds = scan_codex_session_cwds(&home_dir.join(".codex/sessions"));
    for line in read_tail_lines(&codex_history, MAX_HISTORY_READ_BYTES) {
        let Ok(v) = serde_json::from_str::<Value>(&line) else {
            continue;
        };
        let sid = v
            .get("session_id")
            .or_else(|| v.get("sessionId"))
            .and_then(|x| x.as_str())
            .unwrap_or("")
            .to_string();
        let text = v
            .get("text")
            .or_else(|| v.get("display"))
            .and_then(|x| x.as_str())
            .unwrap_or("")
            .to_string();
        let ws = v
            .get("cwd")
            .and_then(|x| x.as_str())
            .map(|s| s.to_string())
            .or_else(|| codex_cwds.get(&sid).cloned())
            .unwrap_or_default();
        let ts = v
            .get("ts")
            .or_else(|| v.get("timestamp"))
            .and_then(|x| x.as_i64())
            .map(normalize_unix_ts)
            .unwrap_or(0);
        upsert_history(&mut map, "codex", sid, text, ws, ts);
    }

    // 3. Claude Code (`~/.claude/history.jsonl`)
    let claude_history = home_dir.join(".claude/history.jsonl");
    for line in read_tail_lines(&claude_history, MAX_HISTORY_READ_BYTES) {
        let Ok(v) = serde_json::from_str::<Value>(&line) else {
            continue;
        };
        let sid = v
            .get("sessionId")
            .or_else(|| v.get("session_id"))
            .and_then(|x| x.as_str())
            .unwrap_or("")
            .to_string();
        let display = v
            .get("display")
            .or_else(|| v.get("text"))
            .and_then(|x| x.as_str())
            .unwrap_or("")
            .to_string();
        let ws = v
            .get("project")
            .or_else(|| v.get("cwd"))
            .and_then(|x| x.as_str())
            .unwrap_or("")
            .to_string();
        let ts = v
            .get("timestamp")
            .or_else(|| v.get("ts"))
            .and_then(|x| x.as_i64())
            .map(normalize_unix_ts)
            .unwrap_or(0);
        upsert_history(&mut map, "claude", sid, display, ws, ts);
    }

    // Map Hive native_session_id -> (hive_session_id, member_name)
    let mut hive_binding: HashMap<String, (String, String)> = HashMap::new();
    for (hs_id, m_name, native_id) in hive_members {
        let nid = native_id.trim();
        if !nid.is_empty() {
            hive_binding.insert(nid.to_string(), (hs_id.clone(), m_name.clone()));
        }
    }

    let mut items: Vec<AgentHistoryEntry> = map
        .into_values()
        .map(|mut e| {
            if e.agent_session_key.is_empty() {
                e.agent_session_key = canonical_agent_session_key(&e.driver, &e.session_id);
            }
            if let Some((hs_id, m_name)) = hive_binding.get(&e.session_id) {
                e.hive_session_id = Some(hs_id.clone());
                e.hive_member_name = Some(m_name.clone());
                e.owner_kind = Some("member".to_string());
                e.owner_id = Some(m_name.clone());
            }
            if e.title.is_empty() {
                e.title = format!("会话 {}", &e.session_id[..e.session_id.len().min(12)]);
            }
            e
        })
        .collect();

    items.sort_by(|a, b| {
        b.last_ts
            .cmp(&a.last_ts)
            .then_with(|| a.session_id.cmp(&b.session_id))
    });
    if items.len() > MAX_HISTORY_ENTRIES {
        items.truncate(MAX_HISTORY_ENTRIES);
    }
    items
}

/// Enriches scanned local history entries with authoritative global SQLite bindings
/// (`agent_session_bindings`), covering BOTH Hive team members and standalone Agent tabs
/// across every Project and Hive Session (active, archived, or retired).
pub fn apply_global_bindings_to_history(
    entries: &mut [AgentHistoryEntry],
    bindings: &[AgentSessionBinding],
) {
    if bindings.is_empty() {
        return;
    }
    let mut by_key: HashMap<&str, &AgentSessionBinding> = HashMap::new();
    let mut by_native: HashMap<&str, &AgentSessionBinding> = HashMap::new();
    for b in bindings {
        if !b.agent_session_key.trim().is_empty() {
            by_key.insert(b.agent_session_key.trim(), b);
        }
        if !b.native_session_id.trim().is_empty() {
            by_native.insert(b.native_session_id.trim(), b);
        }
    }
    for e in entries.iter_mut() {
        let matched = by_key
            .get(e.agent_session_key.as_str())
            .or_else(|| by_native.get(e.session_id.trim()));
        if let Some(b) = matched {
            if !b.hive_session_id.trim().is_empty() {
                e.hive_session_id = Some(b.hive_session_id.clone());
            }
            e.owner_kind = Some(b.owner_kind.clone());
            e.owner_id = Some(b.owner_id.clone());
            if b.owner_kind == "member" && !b.owner_id.trim().is_empty() {
                e.hive_member_name = Some(b.owner_id.clone());
            }
            if !b.project_id.trim().is_empty() {
                e.binding_project_id = Some(b.project_id.clone());
            }
            if !b.repo_root.trim().is_empty() {
                e.binding_repo_root = Some(b.repo_root.clone());
            }
            // Authoritative SQLite binding overrides stale first-turn workspace recorded in CLI history.jsonl
            // so migrated conversations appear under their true Hive Project and Session.
            let auth_dir = if !b.work_dir.trim().is_empty() {
                b.work_dir.trim()
            } else {
                b.repo_root.trim()
            };
            if !auth_dir.is_empty() {
                e.workspace = auth_dir.to_string();
                e.project_name = extract_project_name(auth_dir);
            }
        }
    }
}

/// Returns true strictly when `entry_ws` equals `root_dir` or is a subdirectory inside `root_dir`.
/// Never matches a parent directory (e.g., `~` or `/repo`) into a child project (`/repo/alpha`).
pub fn path_is_within_root(entry_ws: &str, root_dir: &str) -> bool {
    let a = entry_ws.trim().trim_end_matches('/');
    let b = root_dir.trim().trim_end_matches('/');
    if a.is_empty() || b.is_empty() {
        return false;
    }
    if a == b {
        return true;
    }
    if let Some(rest) = a.strip_prefix(b) {
        if rest.starts_with('/') {
            return true;
        }
    }
    // Match canonicalized paths one-way when symlinks exist (e.g. ~/Documents -> /Volumes/...)
    if let (Ok(ca), Ok(cb)) = (std::fs::canonicalize(a), std::fs::canonicalize(b)) {
        return ca == cb || ca.starts_with(&cb);
    }
    false
}

/// Returns true when two paths point to the exact same directory (including symlink canonicalization).
pub fn paths_refer_same_dir(a: &str, b: &str) -> bool {
    let ta = a.trim().trim_end_matches('/');
    let tb = b.trim().trim_end_matches('/');
    if ta.is_empty() || tb.is_empty() {
        return false;
    }
    if ta == tb {
        return true;
    }
    if let (Ok(ca), Ok(cb)) = (std::fs::canonicalize(ta), std::fs::canonicalize(tb)) {
        return ca == cb;
    }
    false
}

pub struct HistoryScopeContext<'a> {
    // Project scope fields (strictly scoped to the currently selected project)
    pub active_project_root: &'a str,
    pub project_associated_dirs: &'a [String],
    pub project_hive_session_ids: &'a HashSet<String>,
    pub project_native_ids: &'a HashSet<String>,
    // Session scope fields (strictly scoped to the currently selected Hive Session)
    pub active_hive_session_id: &'a str,
    pub active_session_repo_root: &'a str,
    pub active_session_extra_dirs: &'a [String],
    pub active_session_isolated_dirs: &'a [String],
    pub active_session_native_ids: &'a HashSet<String>,
    pub active_session_created_at: i64,
    pub active_session_unbound_drivers: &'a HashSet<String>,
    /// All `(session_id, created_at)` belonging to the same project, used to attribute
    /// unbound interactive/solo conversations to the closest preceding Hive Session.
    pub sibling_sessions_created_at: &'a [(String, i64)],
}

/// Multi-select driver + starred + hide_empty + scope + query filter.
#[allow(clippy::too_many_arguments)]
pub fn filter_agent_history_multi<'a>(
    entries: &'a [AgentHistoryEntry],
    scope: HistoryScope,
    selected_drivers: &BTreeSet<String>,
    starred_only: bool,
    hide_empty: bool,
    starred_keys: &HashSet<String>,
    ctx: &HistoryScopeContext<'_>,
    query: &str,
) -> Vec<&'a AgentHistoryEntry> {
    let q = query.trim().to_lowercase();
    entries
        .iter()
        .filter(|e| {
            selected_drivers.is_empty()
                || selected_drivers.contains(&e.driver.to_ascii_lowercase())
        })
        .filter(|e| {
            !starred_only || starred_keys.contains(&history_entry_key(&e.driver, &e.session_id))
        })
        .filter(|e| {
            if !hide_empty {
                return true;
            }
            let t = e.title.trim().to_ascii_lowercase();
            let is_trivial = t.is_empty() || matches!(t.as_str(), "/exit" | "exit" | "/quit" | "quit");
            !(is_trivial && e.turn_count <= 1)
        })
        .filter(|e| match scope {
            HistoryScope::All => true,
            HistoryScope::Project => {
                if ctx.active_project_root.trim().is_empty() {
                    return false;
                }
                path_is_within_root(&e.workspace, ctx.active_project_root)
                    || ctx
                        .project_associated_dirs
                        .iter()
                        .any(|d| path_is_within_root(&e.workspace, d))
                    || e.hive_session_id
                        .as_ref()
                        .is_some_and(|sid| ctx.project_hive_session_ids.contains(sid))
                    || ctx.project_native_ids.contains(&e.session_id)
            }
            HistoryScope::Session => {
                if ctx.active_hive_session_id.trim().is_empty() {
                    return false;
                }
                // 1. Explicit binding to this Hive Session (or resumed inside it)
                if e.hive_session_id.as_deref() == Some(ctx.active_hive_session_id)
                    || ctx.active_session_native_ids.contains(&e.session_id)
                {
                    return true;
                }
                // Skip sessions explicitly bound to another Hive Session
                if e.hive_session_id.is_some() {
                    return false;
                }
                // 2. Exclusive isolated worktree directory belonging to this Hive Session
                if ctx
                    .active_session_isolated_dirs
                    .iter()
                    .any(|d| path_is_within_root(&e.workspace, d))
                {
                    return true;
                }
                // 3. Unbound interactive / solo conversation started in this session's directory after creation
                let in_session_dir = path_is_within_root(&e.workspace, ctx.active_session_repo_root)
                    || ctx
                        .active_session_extra_dirs
                        .iter()
                        .any(|d| path_is_within_root(&e.workspace, d));
                if !in_session_dir {
                    return false;
                }
                if !ctx.active_session_unbound_drivers.is_empty()
                    && !ctx
                        .active_session_unbound_drivers
                        .contains(&e.driver.to_ascii_lowercase())
                {
                    return false;
                }
                let ref_ts = if e.first_ts > 0 { e.first_ts } else { e.last_ts };
                if ctx.active_session_created_at <= 0
                    || ref_ts < ctx.active_session_created_at - 30
                {
                    return false;
                }
                // When multiple Hive Sessions share the same project repo_root, attribute to the
                // closest preceding Hive Session (`created_at <= ref_ts + 30` with maximum `created_at`).
                if !ctx.sibling_sessions_created_at.is_empty() {
                    let best = ctx
                        .sibling_sessions_created_at
                        .iter()
                        .filter(|(_, created)| *created > 0 && *created <= ref_ts + 30)
                        .max_by_key(|(_, created)| *created);
                    if let Some((best_sid, _)) = best {
                        return best_sid == ctx.active_hive_session_id;
                    }
                }
                true
            }
        })
        .filter(|e| {
            if q.is_empty() {
                return true;
            }
            e.title.to_lowercase().contains(&q)
                || e.project_name.to_lowercase().contains(&q)
                || e.workspace.to_lowercase().contains(&q)
                || e.session_id.to_lowercase().contains(&q)
                || e.driver.to_lowercase().contains(&q)
                || e.hive_member_name
                    .as_deref()
                    .map(|m| m.to_lowercase().contains(&q))
                    .unwrap_or(false)
        })
        .collect()
}

fn clean_turn_preview(raw: &str, max_chars: usize) -> String {
    let mut text = raw.trim().to_string();
    // Strip Antigravity `<USER_REQUEST>...</USER_REQUEST>` wrapper tags if present
    if let Some(start) = text.find("<USER_REQUEST>") {
        let after = &text[start + "<USER_REQUEST>".len()..];
        if let Some(end) = after.find("</USER_REQUEST>") {
            text = after[..end].trim().to_string();
        } else {
            text = after.trim().to_string();
        }
    }
    if let Some(meta_idx) = text.find("<ADDITIONAL_METADATA>") {
        text = text[..meta_idx].trim().to_string();
    }
    let mut out = String::new();
    let mut prev_nl = false;
    for ch in text.chars() {
        if ch == '\r' {
            continue;
        }
        if ch == '\n' {
            if !prev_nl && !out.is_empty() {
                out.push('\n');
                prev_nl = true;
            }
        } else {
            out.push(ch);
            prev_nl = false;
        }
        if out.chars().count() >= max_chars {
            out.push('…');
            break;
        }
    }
    out.trim().to_string()
}

fn extract_text_from_content_value(val: &Value) -> String {
    if let Some(s) = val.as_str() {
        return s.trim().to_string();
    }
    if let Some(arr) = val.as_array() {
        let mut parts = Vec::new();
        for item in arr {
            if let Some(t) = item.get("text").and_then(|x| x.as_str()) {
                let tr = t.trim();
                if !tr.is_empty()
                    && !tr.starts_with("<environment_context>")
                    && !tr.starts_with("<INSTRUCTIONS>")
                    && !tr.starts_with("# AGENTS.md")
                {
                    parts.push(tr);
                }
            }
        }
        return parts.join("\n");
    }
    String::new()
}

fn find_matching_jsonl_file(root: &Path, needle: &str, max_depth: usize) -> Option<PathBuf> {
    if !root.is_dir() || needle.is_empty() {
        return None;
    }
    let mut files = Vec::new();
    collect_jsonl_files_bounded(root, 0, max_depth, 500, &mut files);
    files.into_iter().find(|p| {
        p.file_name()
            .map(|n| n.to_string_lossy().contains(needle))
            .unwrap_or(false)
    })
}

/// On-demand detail loader invoked only when the user expands a session row in the inspector:
/// extracts the first User prompt, latest User turn, latest Agent turn, signed-in Account, and log path.
pub fn load_session_detail_preview(
    home_dir: &Path,
    entry: &AgentHistoryEntry,
) -> SessionDetailPreview {
    let driver = entry.driver.trim().to_ascii_lowercase();
    let account = detect_agent_account(&driver, home_dir)
        .filter(|s| !s.trim().is_empty())
        .unwrap_or_else(|| "未知".to_string());
    let mut first_user = String::new();
    let mut latest_user = String::new();
    let mut latest_agent = String::new();
    let mut log_path = String::new();

    match driver.as_str() {
        "agy" | "antigravity" => {
            let p = home_dir
                .join(".gemini/antigravity-cli/brain")
                .join(&entry.session_id)
                .join(".system_generated/logs/transcript.jsonl");
            if p.is_file() {
                log_path = p.to_string_lossy().to_string();
                for line in read_head_lines(&p, DETAIL_HEAD_READ_BYTES) {
                    let Ok(v) = serde_json::from_str::<Value>(&line) else {
                        continue;
                    };
                    if v.get("type").and_then(|x| x.as_str()) == Some("USER_INPUT") {
                        if let Some(c) = v.get("content").and_then(|x| x.as_str()) {
                            let cleaned = clean_turn_preview(c, 320);
                            if !cleaned.is_empty() {
                                first_user = cleaned;
                                break;
                            }
                        }
                    }
                }
                let lines = read_tail_lines(&p, DETAIL_TAIL_READ_BYTES);
                for line in lines.iter().rev() {
                    if !latest_user.is_empty() && !latest_agent.is_empty() {
                        break;
                    }
                    let Ok(v) = serde_json::from_str::<Value>(line) else {
                        continue;
                    };
                    let ty = v.get("type").and_then(|x| x.as_str()).unwrap_or("");
                    if ty == "USER_INPUT" && latest_user.is_empty() {
                        if let Some(c) = v.get("content").and_then(|x| x.as_str()) {
                            let cleaned = clean_turn_preview(c, 320);
                            if !cleaned.is_empty() {
                                latest_user = cleaned;
                            }
                        }
                    } else if ty == "PLANNER_RESPONSE" && latest_agent.is_empty() {
                        let raw = v
                            .get("content")
                            .and_then(|x| x.as_str())
                            .filter(|s| !s.trim().is_empty())
                            .or_else(|| {
                                v.get("thinking")
                                    .and_then(|x| x.as_str())
                                    .filter(|s| !s.trim().is_empty())
                            })
                            .unwrap_or("");
                        let cleaned = clean_turn_preview(raw, 420);
                        if !cleaned.is_empty() {
                            latest_agent = cleaned;
                        }
                    }
                }
            }
        }
        "codex" => {
            if let Some(p) = find_matching_jsonl_file(&home_dir.join(".codex/sessions"), &entry.session_id, 4) {
                log_path = p.to_string_lossy().to_string();
                for line in read_head_lines(&p, DETAIL_HEAD_READ_BYTES) {
                    let Ok(v) = serde_json::from_str::<Value>(&line) else {
                        continue;
                    };
                    let ty = v.get("type").and_then(|x| x.as_str()).unwrap_or("");
                    let payload = v.get("payload").unwrap_or(&v);
                    if ty == "event_msg"
                        && payload.get("type").and_then(|x| x.as_str()) == Some("user_message")
                    {
                        if let Some(m) = payload.get("message").and_then(|x| x.as_str()) {
                            let c = clean_turn_preview(m, 320);
                            if !c.is_empty() {
                                first_user = c;
                                break;
                            }
                        }
                    } else if ty == "response_item"
                        && payload.get("role").and_then(|x| x.as_str()) == Some("user")
                    {
                        if let Some(cv) = payload.get("content") {
                            let c = clean_turn_preview(&extract_text_from_content_value(cv), 320);
                            if !c.is_empty() {
                                first_user = c;
                                break;
                            }
                        }
                    }
                }
                let lines = read_tail_lines(&p, DETAIL_TAIL_READ_BYTES);
                for line in lines.iter().rev() {
                    if !latest_user.is_empty() && !latest_agent.is_empty() {
                        break;
                    }
                    let Ok(v) = serde_json::from_str::<Value>(line) else {
                        continue;
                    };
                    let ty = v.get("type").and_then(|x| x.as_str()).unwrap_or("");
                    let payload = v.get("payload").unwrap_or(&v);
                    if ty == "event_msg" {
                        let pty = payload.get("type").and_then(|x| x.as_str()).unwrap_or("");
                        if pty == "user_message" && latest_user.is_empty() {
                            if let Some(m) = payload.get("message").and_then(|x| x.as_str()) {
                                let c = clean_turn_preview(m, 320);
                                if !c.is_empty() {
                                    latest_user = c;
                                }
                            }
                        } else if pty == "agent_message" && latest_agent.is_empty() {
                            if let Some(m) = payload.get("message").and_then(|x| x.as_str()) {
                                let c = clean_turn_preview(m, 420);
                                if !c.is_empty() {
                                    latest_agent = c;
                                }
                            }
                        }
                    } else if ty == "response_item" {
                        let role = payload.get("role").and_then(|x| x.as_str()).unwrap_or("");
                        if role == "user" && latest_user.is_empty() {
                            if let Some(cv) = payload.get("content") {
                                let c = clean_turn_preview(&extract_text_from_content_value(cv), 320);
                                if !c.is_empty() {
                                    latest_user = c;
                                }
                            }
                        } else if role == "assistant" && latest_agent.is_empty() {
                            if let Some(cv) = payload.get("content") {
                                let c = clean_turn_preview(&extract_text_from_content_value(cv), 420);
                                if !c.is_empty() {
                                    latest_agent = c;
                                }
                            }
                        }
                    }
                }
            }
        }
        "claude" | "claude-code" => {
            if let Some(p) = find_matching_jsonl_file(&home_dir.join(".claude/projects"), &entry.session_id, 3) {
                log_path = p.to_string_lossy().to_string();
                for line in read_head_lines(&p, DETAIL_HEAD_READ_BYTES) {
                    let Ok(v) = serde_json::from_str::<Value>(&line) else {
                        continue;
                    };
                    let ty = v.get("type").and_then(|x| x.as_str()).unwrap_or("");
                    let msg = v.get("message").unwrap_or(&v);
                    let role = msg.get("role").and_then(|x| x.as_str()).unwrap_or(ty);
                    if role == "user" {
                        if let Some(cv) = msg.get("content") {
                            let c = clean_turn_preview(&extract_text_from_content_value(cv), 320);
                            if !c.is_empty() {
                                first_user = c;
                                break;
                            }
                        }
                    }
                }
                let lines = read_tail_lines(&p, DETAIL_TAIL_READ_BYTES);
                for line in lines.iter().rev() {
                    if !latest_user.is_empty() && !latest_agent.is_empty() {
                        break;
                    }
                    let Ok(v) = serde_json::from_str::<Value>(line) else {
                        continue;
                    };
                    let ty = v.get("type").and_then(|x| x.as_str()).unwrap_or("");
                    let msg = v.get("message").unwrap_or(&v);
                    let role = msg.get("role").and_then(|x| x.as_str()).unwrap_or(ty);
                    if role == "user" && latest_user.is_empty() {
                        if let Some(cv) = msg.get("content") {
                            let c = clean_turn_preview(&extract_text_from_content_value(cv), 320);
                            if !c.is_empty() {
                                latest_user = c;
                            }
                        }
                    } else if role == "assistant" && latest_agent.is_empty() {
                        if let Some(cv) = msg.get("content") {
                            let c = clean_turn_preview(&extract_text_from_content_value(cv), 420);
                            if !c.is_empty() {
                                latest_agent = c;
                            }
                        }
                    }
                }
            }
        }
        _ => {}
    }

    if latest_user.is_empty() && !entry.title.is_empty() {
        latest_user = entry.title.clone();
    }
    if first_user.is_empty() {
        first_user = latest_user.clone();
    }

    SessionDetailPreview {
        first_user,
        latest_user,
        latest_agent,
        account,
        log_path,
    }
}

/// Filters scanned agent history entries by Scope (`项目` / `Session` / `全部`), driver filter,
/// and live search query.
#[allow(dead_code)]
pub fn filter_agent_history<'a>(
    entries: &'a [AgentHistoryEntry],
    scope: HistoryScope,
    driver_filter: HistoryDriverFilter,
    active_project_root: &str,
    active_hive_session_id: &str,
    active_session_native_ids: &HashSet<String>,
    query: &str,
) -> Vec<&'a AgentHistoryEntry> {
    let q = query.trim().to_lowercase();
    entries
        .iter()
        .filter(|e| driver_filter.matches(&e.driver))
        .filter(|e| match scope {
            HistoryScope::All => true,
            HistoryScope::Project => path_is_within_root(&e.workspace, active_project_root),
            HistoryScope::Session => {
                (!active_hive_session_id.is_empty()
                    && e.hive_session_id.as_deref() == Some(active_hive_session_id))
                    || active_session_native_ids.contains(&e.session_id)
            }
        })
        .filter(|e| {
            if q.is_empty() {
                return true;
            }
            e.title.to_lowercase().contains(&q)
                || e.project_name.to_lowercase().contains(&q)
                || e.workspace.to_lowercase().contains(&q)
                || e.session_id.to_lowercase().contains(&q)
                || e.driver.to_lowercase().contains(&q)
                || e.hive_member_name
                    .as_deref()
                    .map(|m| m.to_lowercase().contains(&q))
                    .unwrap_or(false)
        })
        .collect()
}

/// Computes time-bucket label (`今天` / `昨天` / `近 7 天` / `更早`) for grouped display.
pub fn history_time_bucket(ts: i64, now_ts: i64) -> &'static str {
    let diff = (now_ts - ts).max(0);
    if diff < 86_400 {
        "今天"
    } else if diff < 2 * 86_400 {
        "昨天"
    } else if diff < 7 * 86_400 {
        "近 7 天"
    } else {
        "更早"
    }
}

/// Builds a shell-safe `--resume` command to reopen a historical CLI conversation in a center terminal tab.
#[allow(dead_code)]
pub fn resume_command_for_history(entry: &AgentHistoryEntry) -> String {
    let quoted_id = format!("'{}'", entry.session_id.replace('\'', "'\\''"));
    match entry.driver.trim().to_ascii_lowercase().as_str() {
        "agy" => format!("agy --resume {quoted_id}"),
        "codex" => format!("codex resume {quoted_id}"),
        "claude" => format!("claude --resume {quoted_id}"),
        other => format!("{other} --resume {quoted_id}"),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_scan_and_filter_agent_history_three_providers() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();

        // 1. Antigravity history
        let agy_dir = home.join(".gemini/antigravity-cli");
        std::fs::create_dir_all(&agy_dir).unwrap();
        std::fs::write(
            agy_dir.join("history.jsonl"),
            concat!(
                r#"{"display":"排查部署超时","timestamp":1766700000000,"workspace":"/repo/alpha","conversationId":"agy-1"}"#,
                "\n",
                r#"{"display":"确认修复完成","timestamp":1766700500000,"workspace":"/repo/alpha","conversationId":"agy-1"}"#,
                "\n",
                r#"{"display":"其他项目调研","timestamp":1766600000000,"workspace":"/repo/beta","conversationId":"agy-2"}"#,
                "\n"
            ),
        )
        .unwrap();

        // 2. Codex history + session cwd metadata
        let codex_dir = home.join(".codex");
        let codex_sess_dir = codex_dir.join("sessions/2026/12/26");
        std::fs::create_dir_all(&codex_sess_dir).unwrap();
        std::fs::write(
            codex_dir.join("history.jsonl"),
            r#"{"session_id":"codex-9","ts":1766701000,"text":"重构 Markdown 视图"}"#,
        )
        .unwrap();
        std::fs::write(
            codex_sess_dir.join("rollout-codex-9.jsonl"),
            r#"{"type":"session_meta","payload":{"id":"codex-9","cwd":"/repo/alpha"}}"#,
        )
        .unwrap();

        // 3. Claude history
        let claude_dir = home.join(".claude");
        std::fs::create_dir_all(&claude_dir).unwrap();
        std::fs::write(
            claude_dir.join("history.jsonl"),
            r#"{"display":"写单元测试","timestamp":1766650000000,"project":"/repo/gamma","sessionId":"claude-7"}"#,
        )
        .unwrap();

        let hive_members = vec![(
            "hs_alpha".to_string(),
            "coord".to_string(),
            "agy-1".to_string(),
        )];
        let items = scan_agent_history_local(home, &hive_members);
        assert_eq!(items.len(), 4);
        assert_eq!(items[0].session_id, "codex-9");
        assert_eq!(items[0].workspace, "/repo/alpha");
        assert_eq!(items[1].session_id, "agy-1");
        assert_eq!(items[1].turn_count, 2);
        assert_eq!(items[1].title, "确认修复完成");
        assert_eq!(items[1].hive_member_name.as_deref(), Some("coord"));

        // Scope: Project (`/repo/alpha`) -> codex-9 & agy-1
        let native_ids: HashSet<String> = ["agy-1".to_string()].into_iter().collect();
        let proj = filter_agent_history(
            &items,
            HistoryScope::Project,
            HistoryDriverFilter::All,
            "/repo/alpha",
            "hs_alpha",
            &native_ids,
            "",
        );
        assert_eq!(proj.len(), 2);

        // Scope: Session -> only agy-1
        let sess = filter_agent_history(
            &items,
            HistoryScope::Session,
            HistoryDriverFilter::All,
            "/repo/alpha",
            "hs_alpha",
            &native_ids,
            "",
        );
        assert_eq!(sess.len(), 1);
        assert_eq!(sess[0].session_id, "agy-1");

        // Scope: All + Driver filter + Search
        let searched = filter_agent_history(
            &items,
            HistoryScope::All,
            HistoryDriverFilter::Claude,
            "/repo/alpha",
            "hs_alpha",
            &native_ids,
            "单元",
        );
        assert_eq!(searched.len(), 1);
        assert_eq!(searched[0].session_id, "claude-7");
        assert_eq!(
            resume_command_for_history(searched[0]),
            "claude --resume 'claude-7'"
        );

        // Verify multi-select driver + starred + hide_empty + extra_dirs filter
        assert_eq!(HistoryScope::default(), HistoryScope::Session);
        assert_eq!(HistoryScope::Session.label(), "会话");
        let mut multi = BTreeSet::new();
        multi.insert("agy".to_string());
        multi.insert("claude".to_string());
        let mut starred = HashSet::new();
        starred.insert(history_entry_key("claude", "claude-7"));
        let extra_dirs = vec!["/repo/gamma".to_string()];
        let empty_set: HashSet<String> = HashSet::new();
        let proj_sids: HashSet<String> = ["hs_alpha".to_string()].into_iter().collect();
        let scope_ctx = HistoryScopeContext {
            active_project_root: "/repo/alpha",
            project_associated_dirs: &extra_dirs,
            project_hive_session_ids: &proj_sids,
            project_native_ids: &native_ids,
            active_hive_session_id: "hs_alpha",
            active_session_repo_root: "/repo/alpha",
            active_session_extra_dirs: &extra_dirs,
            active_session_isolated_dirs: &[],
            active_session_native_ids: &native_ids,
            active_session_created_at: 1766700000,
            active_session_unbound_drivers: &empty_set,
            sibling_sessions_created_at: &[],
        };
        let starred_only = filter_agent_history_multi(
            &items,
            HistoryScope::All,
            &multi,
            true,
            false,
            &starred,
            &scope_ctx,
            "",
        );
        assert_eq!(starred_only.len(), 1);
        assert_eq!(starred_only[0].session_id, "claude-7");

        let proj_with_extra = filter_agent_history_multi(
            &items,
            HistoryScope::Project,
            &BTreeSet::new(),
            false,
            false,
            &HashSet::new(),
            &scope_ctx,
            "",
        );
        assert_eq!(proj_with_extra.len(), 3);

        // Parent directories (e.g. `/repo` or `/Users/demo`) MUST NEVER leak into child project `/repo/alpha`
        assert!(!path_is_within_root("/repo", "/repo/alpha"));
        assert!(!path_is_within_root("/Users/demo", "/Users/demo/git/alpha"));
        assert!(path_is_within_root("/repo/alpha/sub", "/repo/alpha"));
        assert!(path_is_within_root("/repo/alpha", "/repo/alpha"));

        // Verify Solo / unbound interactive session attribution vs older pre-session history
        let solo_entries = vec![
            AgentHistoryEntry {
                driver: "agy".into(),
                session_id: "old-pre-session".into(),
                title: "导入前的旧会话".into(),
                workspace: "/repo/action".into(),
                project_name: "action".into(),
                first_ts: 1766600000,
                last_ts: 1766600500,
                turn_count: 2,
                ..Default::default()
            },
            AgentHistoryEntry {
                driver: "agy".into(),
                session_id: "solo-live-1".into(),
                title: "Solo 新会话".into(),
                workspace: "/repo/action".into(),
                project_name: "action".into(),
                first_ts: 1766700020,
                last_ts: 1766700300,
                turn_count: 3,
                ..Default::default()
            },
            AgentHistoryEntry {
                driver: "agy".into(),
                session_id: "parent-leak".into(),
                title: "父目录会话".into(),
                workspace: "/repo".into(),
                project_name: "repo".into(),
                first_ts: 1766700050,
                last_ts: 1766700400,
                turn_count: 1,
                ..Default::default()
            },
        ];
        let unbound_drvs: HashSet<String> = ["agy".to_string()].into_iter().collect();
        let siblings = vec![("hs_solo_1".to_string(), 1766700000)];
        let solo_ctx = HistoryScopeContext {
            active_project_root: "/repo/action",
            project_associated_dirs: &[],
            project_hive_session_ids: &["hs_solo_1".to_string()].into_iter().collect(),
            project_native_ids: &empty_set,
            active_hive_session_id: "hs_solo_1",
            active_session_repo_root: "/repo/action",
            active_session_extra_dirs: &[],
            active_session_isolated_dirs: &[],
            active_session_native_ids: &empty_set,
            active_session_created_at: 1766700000,
            active_session_unbound_drivers: &unbound_drvs,
            sibling_sessions_created_at: &siblings,
        };
        let proj_res = filter_agent_history_multi(
            &solo_entries,
            HistoryScope::Project,
            &BTreeSet::new(),
            false,
            false,
            &HashSet::new(),
            &solo_ctx,
            "",
        );
        // Project shows both old-pre-session and solo-live-1, excluding parent-leak
        assert_eq!(proj_res.len(), 2);
        assert!(proj_res.iter().all(|e| e.session_id != "parent-leak"));

        let sess_res = filter_agent_history_multi(
            &solo_entries,
            HistoryScope::Session,
            &BTreeSet::new(),
            false,
            false,
            &HashSet::new(),
            &solo_ctx,
            "",
        );
        // Session shows ONLY solo-live-1 started in this Hive Session, excluding old-pre-session & parent-leak
        assert_eq!(sess_res.len(), 1);
        assert_eq!(sess_res[0].session_id, "solo-live-1");

        // Verify on-demand first_user + latest User + Agent turns extraction for Antigravity
        let agy_log_dir = home.join(".gemini/antigravity-cli/brain/agy-1/.system_generated/logs");
        std::fs::create_dir_all(&agy_log_dir).unwrap();
        std::fs::write(
            agy_log_dir.join("transcript.jsonl"),
            concat!(
                r#"{"type":"USER_INPUT","content":"<USER_REQUEST>\n首次提问：初始化配置\n</USER_REQUEST>"}"#,
                "\n",
                r#"{"type":"PLANNER_RESPONSE","content":"已初始化完成。"}"#,
                "\n",
                r#"{"type":"USER_INPUT","content":"<USER_REQUEST>\n帮我检查线上额度接口\n</USER_REQUEST>"}"#,
                "\n",
                r#"{"type":"PLANNER_RESPONSE","content":"已完成排查，根因是 5 秒超时过短。"}"#,
                "\n"
            ),
        )
        .unwrap();
        let detail = load_session_detail_preview(home, &items[1]);
        assert_eq!(detail.first_user, "首次提问：初始化配置");
        assert_eq!(detail.latest_user, "帮我检查线上额度接口");
        assert!(detail.latest_agent.contains("已完成排查"));
    }
}
