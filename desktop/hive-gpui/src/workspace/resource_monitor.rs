use std::collections::{BTreeMap, HashMap, HashSet, VecDeque};
use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::OnceLock;

use gpui::{
    ClipboardItem, Context, CursorStyle, FontWeight, IntoElement, MouseButton, SharedString, div,
    prelude::*, px, relative,
};

use crate::fs_browser::scan_listening_ports;
use crate::icons::{UiIcon, ui_icon, ui_tooltip};
use crate::models::ListeningPort;
use crate::terminal::inspect_pasted_images_cache;
use crate::webview_host::open_external_url;
use crate::workspace::{STATUSBAR_HEIGHT, WorkspaceApp};

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum ResourcePopoverTab {
    #[default]
    Resources,
    PtyList,
    Cleanup,
}

#[derive(Debug, Clone)]
pub struct ProjectScopeSpec {
    pub root: String,
    pub name: String,
    pub extra_dirs: Vec<String>,
}

#[derive(Debug, Clone)]
#[allow(dead_code)]
pub struct OpenTerminalProbe {
    pub session_key: String,
    pub session_id: String,
    pub session_label: String,
    pub project_root: String,
    pub project_name: String,
    pub tab_id: u64,
    pub tab_index: usize,
    pub title: String,
    pub is_agent: bool,
    pub is_hibernated: bool,
    pub driver: Option<String>,
    pub work_dir: String,
    pub child_pid: u32,
    pub alive: bool,
}

#[derive(Debug, Clone)]
pub struct ResourceProbeInput {
    pub hive_pid: u32,
    pub hive_home: PathBuf,
    pub projects: Vec<ProjectScopeSpec>,
    pub terminals: Vec<OpenTerminalProbe>,
}

#[derive(Debug, Clone, Default)]
#[allow(dead_code)]
pub struct ProcessMetric {
    pub pid: u32,
    pub ppid: u32,
    pub cpu_pct: f32,
    pub rss_bytes: u64,
    pub comm: String,
}

#[derive(Debug, Clone)]
#[allow(dead_code)]
pub struct TerminalResourceItem {
    pub session_key: String,
    pub session_id: String,
    pub project_root: String,
    pub project_name: String,
    pub session_label: String,
    pub tab_id: u64,
    pub tab_index: usize,
    pub title: String,
    pub is_agent: bool,
    pub is_hibernated: bool,
    pub alive: bool,
    pub child_pid: u32,
    pub work_dir: String,
    pub cpu_pct: f32,
    pub rss_bytes: u64,
    pub process_count: usize,
}

#[derive(Debug, Clone)]
pub struct SessionResourceGroup {
    pub session_key: String,
    pub session_label: String,
    pub cpu_pct: f32,
    pub rss_bytes: u64,
    pub terminals: Vec<TerminalResourceItem>,
}

#[derive(Debug, Clone)]
pub struct ProjectResourceGroup {
    pub project_root: String,
    pub project_name: String,
    pub cpu_pct: f32,
    pub rss_bytes: u64,
    pub sessions: Vec<SessionResourceGroup>,
}

#[derive(Debug, Clone, Default)]
#[allow(dead_code)]
pub struct HiveComponentResource {
    pub label: &'static str,
    pub pid: u32,
    pub cpu_pct: f32,
    pub rss_bytes: u64,
}

#[derive(Debug, Clone, Default)]
pub struct HiveSelfResource {
    pub total_cpu_pct: f32,
    pub total_rss_bytes: u64,
    pub components: Vec<HiveComponentResource>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct AttributedPort {
    pub port: u16,
    pub pid: u32,
    pub process: String,
    pub agent_label: String,
    pub addr: String,
    pub endpoint: String,
    pub url: String,
    pub project_root: String,
    pub project_name: String,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ProjectPortGroup {
    pub project_root: String,
    pub project_name: String,
    pub ports: Vec<AttributedPort>,
}

#[derive(Debug, Clone, Default)]
#[allow(dead_code)]
pub struct ResourceAndPortSnapshot {
    pub total_ram_bytes: u64,
    pub hive_mem_bytes: u64,
    pub agents_mem_bytes: u64,
    pub shells_mem_bytes: u64,
    pub total_live_ptys: usize,
    pub total_hibernated_ptys: usize,
    pub project_groups: Vec<ProjectResourceGroup>,
    pub all_terminals: Vec<TerminalResourceItem>,
    pub hive_self: HiveSelfResource,
    pub workspace_port_groups: Vec<ProjectPortGroup>,
    pub workspace_port_count: usize,
    pub external_ports: Vec<AttributedPort>,
    pub pasted_cache_count: usize,
    pub pasted_cache_bytes: u64,
    pub updated_at: i64,
}

static TOTAL_RAM_CACHE: OnceLock<u64> = OnceLock::new();

pub fn system_total_ram_bytes() -> u64 {
    *TOTAL_RAM_CACHE.get_or_init(|| {
        #[cfg(target_os = "macos")]
        {
            if let Ok(out) = Command::new("/usr/sbin/sysctl")
                .args(["-n", "hw.memsize"])
                .output()
            {
                if out.status.success() {
                    if let Ok(v) = String::from_utf8_lossy(&out.stdout).trim().parse::<u64>() {
                        if v > 0 {
                            return v;
                        }
                    }
                }
            }
        }
        #[cfg(target_os = "linux")]
        {
            if let Ok(txt) = std::fs::read_to_string("/proc/meminfo") {
                for line in txt.lines() {
                    if let Some(rest) = line.strip_prefix("MemTotal:") {
                        if let Some(kb_str) = rest.split_whitespace().next() {
                            if let Ok(kb) = kb_str.parse::<u64>() {
                                return kb.saturating_mul(1024);
                            }
                        }
                    }
                }
            }
        }
        16 * 1024 * 1024 * 1024
    })
}

/// Parses `ps -axo pid=,ppid=,pcpu=,rss=,comm=` output into process metrics.
pub fn parse_ps_output(raw: &str) -> HashMap<u32, ProcessMetric> {
    let mut map = HashMap::new();
    for line in raw.lines() {
        let trimmed = line.trim();
        if trimmed.is_empty() {
            continue;
        }
        let mut parts = trimmed.split_whitespace();
        let Some(pid_s) = parts.next() else { continue };
        let Some(ppid_s) = parts.next() else { continue };
        let Some(cpu_s) = parts.next() else { continue };
        let Some(rss_s) = parts.next() else { continue };
        let comm = parts.collect::<Vec<_>>().join(" ");
        let Ok(pid) = pid_s.parse::<u32>() else {
            continue;
        };
        let ppid = ppid_s.parse::<u32>().unwrap_or(0);
        let cpu_pct = cpu_s.replace(',', ".").parse::<f32>().unwrap_or(0.0).max(0.0);
        let rss_kb = rss_s.parse::<u64>().unwrap_or(0);
        let base_comm = Path::new(&comm)
            .file_name()
            .map(|n| n.to_string_lossy().to_string())
            .filter(|s| !s.is_empty())
            .unwrap_or(comm);
        map.insert(
            pid,
            ProcessMetric {
                pid,
                ppid,
                cpu_pct,
                rss_bytes: rss_kb.saturating_mul(1024),
                comm: base_comm,
            },
        );
    }
    map
}

fn sample_process_table() -> HashMap<u32, ProcessMetric> {
    #[cfg(unix)]
    {
        for bin in ["/bin/ps", "ps"] {
            if let Ok(out) = Command::new(bin)
                .args(["-axo", "pid=,ppid=,pcpu=,rss=,comm="])
                .output()
            {
                if out.status.success() || !out.stdout.is_empty() {
                    return parse_ps_output(&String::from_utf8_lossy(&out.stdout));
                }
            }
        }
        HashMap::new()
    }
    #[cfg(not(unix))]
    {
        HashMap::new()
    }
}

pub fn build_children_map(procs: &HashMap<u32, ProcessMetric>) -> HashMap<u32, Vec<u32>> {
    let mut children: HashMap<u32, Vec<u32>> = HashMap::new();
    for p in procs.values() {
        if p.ppid > 0 && p.ppid != p.pid {
            children.entry(p.ppid).or_default().push(p.pid);
        }
    }
    children
}

/// Traverses the descendant process tree rooted at `root_pid`, excluding any PIDs in `exclude`,
/// returning `(sum_cpu_pct, sum_rss_bytes, visited_pids)`.
pub fn collect_process_tree_usage(
    root_pid: u32,
    procs: &HashMap<u32, ProcessMetric>,
    children_map: &HashMap<u32, Vec<u32>>,
    exclude: &HashSet<u32>,
) -> (f32, u64, HashSet<u32>) {
    if root_pid == 0 || exclude.contains(&root_pid) || !procs.contains_key(&root_pid) {
        return (0.0, 0, HashSet::new());
    }
    let mut visited = HashSet::new();
    let mut queue = VecDeque::new();
    queue.push_back(root_pid);
    visited.insert(root_pid);

    let mut total_cpu = 0.0f32;
    let mut total_rss = 0u64;

    while let Some(pid) = queue.pop_front() {
        if let Some(m) = procs.get(&pid) {
            total_cpu += m.cpu_pct;
            total_rss = total_rss.saturating_add(m.rss_bytes);
        }
        if let Some(kids) = children_map.get(&pid) {
            for &kid in kids {
                if !exclude.contains(&kid) && visited.insert(kid) {
                    queue.push_back(kid);
                }
            }
        }
    }
    (total_cpu, total_rss, visited)
}

fn parse_lsof_cwd_output(raw: &str) -> HashMap<u32, String> {
    let mut out = HashMap::new();
    let mut cur_pid = 0u32;
    for line in raw.lines() {
        let mut chars = line.chars();
        let Some(tag) = chars.next() else { continue };
        let val = chars.as_str().trim();
        match tag {
            'p' => {
                cur_pid = val.parse::<u32>().unwrap_or(0);
            }
            'n' if cur_pid > 0 && !val.is_empty() => {
                out.insert(cur_pid, val.to_string());
            }
            _ => {}
        }
    }
    out
}

fn query_process_cwds(pids: &[u32]) -> HashMap<u32, String> {
    if pids.is_empty() {
        return HashMap::new();
    }
    #[cfg(unix)]
    {
        let joined: String = pids
            .iter()
            .take(64)
            .map(|p| p.to_string())
            .collect::<Vec<_>>()
            .join(",");
        for bin in ["/usr/sbin/lsof", "lsof"] {
            if let Ok(out) = Command::new(bin)
                .args(["-nP", "-a", "-d", "cwd", "-p", &joined, "-Fpn"])
                .output()
            {
                if out.status.success() || !out.stdout.is_empty() {
                    return parse_lsof_cwd_output(&String::from_utf8_lossy(&out.stdout));
                }
            }
        }
        HashMap::new()
    }
    #[cfg(not(unix))]
    {
        HashMap::new()
    }
}

fn normalize_dir_str(p: &str) -> String {
    let trimmed = p.trim();
    if trimmed.is_empty() {
        return String::new();
    }
    std::fs::canonicalize(trimmed)
        .map(|c| c.to_string_lossy().trim_end_matches('/').to_string())
        .unwrap_or_else(|_| trimmed.trim_end_matches('/').to_string())
}

fn dir_contains_path(base: &str, candidate: &str) -> bool {
    if base.is_empty() || candidate.is_empty() {
        return false;
    }
    if candidate == base {
        return true;
    }
    candidate
        .strip_prefix(base)
        .is_some_and(|rest| rest.starts_with('/'))
}

fn display_port_endpoint_and_url(addr: &str, port: u16) -> (String, String) {
    let host = match addr.trim() {
        "" | "*" | "0.0.0.0" | "::" | "[::]" | "[::1]" | "127.0.0.1" | "localhost" => "127.0.0.1",
        other => other.trim_matches(['[', ']']),
    };
    let endpoint = format!("{host}:{port}");
    let url = format!("http://{endpoint}");
    (endpoint, url)
}

/// Pure port attribution helper (unit-testable without live OS calls):
/// Tier 1 matches `port.pid` (or any ancestor PID up to 16 hops) against live Hive terminal trees;
/// Tier 2 matches `cwd_by_pid[port.pid]` against registered Hive project roots / extra dirs;
/// Remaining ports are classified into `external_ports`.
pub fn attribute_listening_ports(
    ports: &[ListeningPort],
    procs: &HashMap<u32, ProcessMetric>,
    pid_to_terminal: &HashMap<u32, (String, String, String)>, // pid -> (project_root, project_name, agent_label)
    projects: &[ProjectScopeSpec],
    cwd_by_pid: &HashMap<u32, String>,
) -> (Vec<ProjectPortGroup>, usize, Vec<AttributedPort>) {
    let mut normalized_scopes: Vec<(String, String, String)> = Vec::new();
    for proj in projects {
        let norm_root = normalize_dir_str(&proj.root);
        if !norm_root.is_empty() {
            normalized_scopes.push((norm_root.clone(), proj.root.clone(), proj.name.clone()));
        }
        for extra in &proj.extra_dirs {
            let norm_ex = normalize_dir_str(extra);
            if !norm_ex.is_empty() {
                normalized_scopes.push((norm_ex, proj.root.clone(), proj.name.clone()));
            }
        }
    }
    // Longest directory path first so nested sub-repos match the most specific project!
    normalized_scopes.sort_by(|a, b| b.0.len().cmp(&a.0.len()));

    let mut groups: BTreeMap<String, ProjectPortGroup> = BTreeMap::new();
    let mut external: Vec<AttributedPort> = Vec::new();

    for lp in ports {
        let (endpoint, url) = display_port_endpoint_and_url(&lp.addr, lp.port);

        // Tier 1: Direct or ancestor match in open Hive terminal process trees.
        let mut matched: Option<(String, String, String)> = None;
        let mut walk_pid = lp.pid;
        for _ in 0..16 {
            if walk_pid <= 1 {
                break;
            }
            if let Some(hit) = pid_to_terminal.get(&walk_pid) {
                matched = Some(hit.clone());
                break;
            }
            walk_pid = procs.get(&walk_pid).map(|m| m.ppid).unwrap_or(0);
        }

        // Tier 2: Process CWD falls inside any registered Hive project / sub-repo directory.
        if matched.is_none() {
            if let Some(raw_cwd) = cwd_by_pid.get(&lp.pid) {
                let norm_cwd = normalize_dir_str(raw_cwd);
                for (scope_dir, proj_root, proj_name) in &normalized_scopes {
                    if dir_contains_path(scope_dir, &norm_cwd) {
                        matched = Some((
                            proj_root.clone(),
                            proj_name.clone(),
                            String::new(),
                        ));
                        break;
                    }
                }
            }
        }

        if let Some((proj_root, proj_name, agent_label)) = matched {
            let key = format!("{}\0{}", proj_name.to_lowercase(), proj_root);
            let entry = groups.entry(key).or_insert_with(|| ProjectPortGroup {
                project_root: proj_root.clone(),
                project_name: proj_name.clone(),
                ports: Vec::new(),
            });
            entry.ports.push(AttributedPort {
                port: lp.port,
                pid: lp.pid,
                process: lp.process.clone(),
                agent_label,
                addr: lp.addr.clone(),
                endpoint,
                url,
                project_root: proj_root,
                project_name: proj_name,
            });
        } else {
            external.push(AttributedPort {
                port: lp.port,
                pid: lp.pid,
                process: lp.process.clone(),
                agent_label: String::new(),
                addr: lp.addr.clone(),
                endpoint,
                url,
                project_root: String::new(),
                project_name: String::new(),
            });
        }
    }

    let mut group_vec: Vec<ProjectPortGroup> = groups.into_values().collect();
    let mut workspace_total = 0usize;
    for g in &mut group_vec {
        g.ports.sort_by_key(|p| p.port);
        workspace_total += g.ports.len();
    }
    external.sort_by_key(|p| p.port);
    (group_vec, workspace_total, external)
}

fn read_pid_file(path: &Path) -> u32 {
    std::fs::read_to_string(path)
        .ok()
        .and_then(|s| s.trim().parse::<u32>().ok())
        .unwrap_or(0)
}

fn detect_hived_pid(procs: &HashMap<u32, ProcessMetric>, hive_home: &Path, exclude: &HashSet<u32>) -> u32 {
    let pid_file = read_pid_file(&hive_home.join("hived.pid"));
    if pid_file > 1 && procs.contains_key(&pid_file) && !exclude.contains(&pid_file) {
        return pid_file;
    }
    #[cfg(unix)]
    {
        for bin in ["/bin/ps", "ps"] {
            if let Ok(out) = Command::new(bin).args(["-axo", "pid=,command="]).output() {
                if out.status.success() {
                    let txt = String::from_utf8_lossy(&out.stdout);
                    for line in txt.lines() {
                        let trimmed = line.trim();
                        if let Some((pid_s, cmd)) = trimmed.split_once(char::is_whitespace) {
                            let c = cmd.trim();
                            if (c.contains("hive daemon run") || c.contains("hived"))
                                && !c.contains("--pty-host")
                            {
                                if let Ok(pid) = pid_s.trim().parse::<u32>() {
                                    if pid > 1 && !exclude.contains(&pid) {
                                        return pid;
                                    }
                                }
                            }
                        }
                    }
                }
            }
        }
    }
    0
}

/// Pure resource + port aggregation from pre-sampled process table (unit-testable).
pub fn aggregate_resource_and_port_snapshot(
    input: &ResourceProbeInput,
    procs: &HashMap<u32, ProcessMetric>,
    ports: &[ListeningPort],
    cwd_by_pid: &HashMap<u32, String>,
    total_ram_bytes: u64,
    pty_host_pid: u32,
    hived_pid: u32,
    pasted_cache: (usize, u64),
) -> ResourceAndPortSnapshot {
    let children_map = build_children_map(procs);
    let empty_exclude = HashSet::new();

    let mut all_terminal_pids: HashSet<u32> = HashSet::new();
    let mut pid_to_terminal: HashMap<u32, (String, String, String)> = HashMap::new();
    let mut all_terminals: Vec<TerminalResourceItem> = Vec::with_capacity(input.terminals.len());

    let mut agents_mem_bytes = 0u64;
    let mut shells_mem_bytes = 0u64;
    let mut total_live_ptys = 0usize;
    let mut total_hibernated_ptys = 0usize;

    for tp in &input.terminals {
        if tp.is_hibernated {
            total_hibernated_ptys += 1;
        } else if tp.alive {
            total_live_ptys += 1;
        }

        let (cpu_pct, rss_bytes, tree_pids) = if tp.alive && !tp.is_hibernated && tp.child_pid > 1 {
            collect_process_tree_usage(tp.child_pid, procs, &children_map, &empty_exclude)
        } else {
            (0.0, 0, HashSet::new())
        };

        if tp.is_agent {
            agents_mem_bytes = agents_mem_bytes.saturating_add(rss_bytes);
        } else {
            shells_mem_bytes = shells_mem_bytes.saturating_add(rss_bytes);
        }

        let agent_lbl = if tp.is_agent {
            tp.title.clone()
        } else {
            tp.title.clone()
        };
        for &pid in &tree_pids {
            all_terminal_pids.insert(pid);
            pid_to_terminal.insert(
                pid,
                (
                    tp.project_root.clone(),
                    tp.project_name.clone(),
                    agent_lbl.clone(),
                ),
            );
        }

        all_terminals.push(TerminalResourceItem {
            session_key: tp.session_key.clone(),
            session_id: tp.session_id.clone(),
            project_root: tp.project_root.clone(),
            project_name: tp.project_name.clone(),
            session_label: tp.session_label.clone(),
            tab_id: tp.tab_id,
            tab_index: tp.tab_index,
            title: tp.title.clone(),
            is_agent: tp.is_agent,
            is_hibernated: tp.is_hibernated,
            alive: tp.alive,
            child_pid: tp.child_pid,
            work_dir: tp.work_dir.clone(),
            cpu_pct,
            rss_bytes,
            process_count: tree_pids.len(),
        });
    }

    // Group terminals by Project -> Session -> Terminal (sorted by memory descending)
    let mut proj_map: HashMap<String, (String, HashMap<String, (String, Vec<TerminalResourceItem>)>)> =
        HashMap::new();
    for item in &all_terminals {
        let proj_entry = proj_map
            .entry(item.project_root.clone())
            .or_insert_with(|| (item.project_name.clone(), HashMap::new()));
        let sess_entry = proj_entry
            .1
            .entry(item.session_key.clone())
            .or_insert_with(|| (item.session_label.clone(), Vec::new()));
        sess_entry.1.push(item.clone());
    }

    let mut project_groups: Vec<ProjectResourceGroup> = Vec::with_capacity(proj_map.len());
    for (proj_root, (proj_name, sess_map)) in proj_map {
        let mut sessions: Vec<SessionResourceGroup> = Vec::with_capacity(sess_map.len());
        let mut proj_cpu = 0.0f32;
        let mut proj_rss = 0u64;
        for (sess_key, (sess_label, mut terms)) in sess_map {
            terms.sort_by(|a, b| b.rss_bytes.cmp(&a.rss_bytes).then_with(|| a.tab_id.cmp(&b.tab_id)));
            let sess_cpu: f32 = terms.iter().map(|t| t.cpu_pct).sum();
            let sess_rss: u64 = terms.iter().map(|t| t.rss_bytes).sum();
            proj_cpu += sess_cpu;
            proj_rss = proj_rss.saturating_add(sess_rss);
            sessions.push(SessionResourceGroup {
                session_key: sess_key,
                session_label: sess_label,
                cpu_pct: sess_cpu,
                rss_bytes: sess_rss,
                terminals: terms,
            });
        }
        sessions.sort_by(|a, b| b.rss_bytes.cmp(&a.rss_bytes));
        project_groups.push(ProjectResourceGroup {
            project_root: proj_root,
            project_name: proj_name,
            cpu_pct: proj_cpu,
            rss_bytes: proj_rss,
            sessions,
        });
    }
    project_groups.sort_by(|a, b| {
        b.rss_bytes
            .cmp(&a.rss_bytes)
            .then_with(|| a.project_name.cmp(&b.project_name))
    });
    all_terminals.sort_by(|a, b| b.rss_bytes.cmp(&a.rss_bytes).then_with(|| a.tab_id.cmp(&b.tab_id)));

    // Hive own processes (explicitly excluding all PTY child subtrees so zero double-counting!)
    let mut hive_exclude = all_terminal_pids.clone();
    let mut hive_components = Vec::new();
    let mut hive_total_cpu = 0.0f32;
    let mut hive_total_rss = 0u64;

    if input.hive_pid > 1 {
        let mut main_exclude = hive_exclude.clone();
        if pty_host_pid > 1 {
            main_exclude.insert(pty_host_pid);
        }
        if hived_pid > 1 {
            main_exclude.insert(hived_pid);
        }
        let (cpu, rss, used) =
            collect_process_tree_usage(input.hive_pid, procs, &children_map, &main_exclude);
        hive_exclude.extend(used);
        hive_total_cpu += cpu;
        hive_total_rss = hive_total_rss.saturating_add(rss);
        hive_components.push(HiveComponentResource {
            label: "主进程 (HiveDesktop)",
            pid: input.hive_pid,
            cpu_pct: cpu,
            rss_bytes: rss,
        });
    }
    if hived_pid > 1 && !hive_exclude.contains(&hived_pid) {
        let (cpu, rss, used) =
            collect_process_tree_usage(hived_pid, procs, &children_map, &hive_exclude);
        hive_exclude.extend(used);
        hive_total_cpu += cpu;
        hive_total_rss = hive_total_rss.saturating_add(rss);
        hive_components.push(HiveComponentResource {
            label: "守护进程 (hived)",
            pid: hived_pid,
            cpu_pct: cpu,
            rss_bytes: rss,
        });
    }
    if pty_host_pid > 1 && !hive_exclude.contains(&pty_host_pid) {
        // Count only hive-pty-host itself (excluding all hosted PTY subtrees!)
        if let Some(m) = procs.get(&pty_host_pid) {
            hive_total_cpu += m.cpu_pct;
            hive_total_rss = hive_total_rss.saturating_add(m.rss_bytes);
            hive_components.push(HiveComponentResource {
                label: "终端宿主 (hive-pty-host)",
                pid: pty_host_pid,
                cpu_pct: m.cpu_pct,
                rss_bytes: m.rss_bytes,
            });
        }
    }

    let (workspace_port_groups, workspace_port_count, external_ports) =
        attribute_listening_ports(ports, procs, &pid_to_terminal, &input.projects, cwd_by_pid);

    ResourceAndPortSnapshot {
        total_ram_bytes,
        hive_mem_bytes: hive_total_rss,
        agents_mem_bytes,
        shells_mem_bytes,
        total_live_ptys,
        total_hibernated_ptys,
        project_groups,
        all_terminals,
        hive_self: HiveSelfResource {
            total_cpu_pct: hive_total_cpu,
            total_rss_bytes: hive_total_rss,
            components: hive_components,
        },
        workspace_port_groups,
        workspace_port_count,
        external_ports,
        pasted_cache_count: pasted_cache.0,
        pasted_cache_bytes: pasted_cache.1,
        updated_at: chrono::Utc::now().timestamp(),
    }
}

/// Full background OS probe combining process tree CPU/RAM, listening TCP port attribution,
/// and pasted-image cache stats. Runs completely off the UI thread.
pub fn collect_resource_and_port_snapshot(input: ResourceProbeInput) -> ResourceAndPortSnapshot {
    let total_ram = system_total_ram_bytes();
    let procs = sample_process_table();
    let ports = scan_listening_ports();

    let children_map = build_children_map(&procs);
    let empty_exclude = HashSet::new();
    let mut known_term_pids: HashSet<u32> = HashSet::new();
    for tp in &input.terminals {
        if tp.alive && !tp.is_hibernated && tp.child_pid > 1 {
            let (_, _, tree) =
                collect_process_tree_usage(tp.child_pid, &procs, &children_map, &empty_exclude);
            known_term_pids.extend(tree);
        }
    }

    // Only query `lsof -d cwd` for listening PIDs not already attributed via Tier 1 PTY process tree.
    let mut unmatched_pids: Vec<u32> = Vec::new();
    for lp in &ports {
        if lp.pid > 1 && !known_term_pids.contains(&lp.pid) && !unmatched_pids.contains(&lp.pid) {
            unmatched_pids.push(lp.pid);
        }
    }
    let cwd_by_pid = query_process_cwds(&unmatched_pids);

    let pty_host_pid = read_pid_file(&input.hive_home.join("pty-host.pid"));
    let hived_pid = detect_hived_pid(&procs, &input.hive_home, &known_term_pids);
    let pasted_cache = inspect_pasted_images_cache(&input.hive_home);

    aggregate_resource_and_port_snapshot(
        &input,
        &procs,
        &ports,
        &cwd_by_pid,
        total_ram,
        pty_host_pid,
        hived_pid,
        pasted_cache,
    )
}

pub fn format_cpu_compact(cpu_pct: f32) -> String {
    if cpu_pct < 0.05 {
        "0%".to_string()
    } else if cpu_pct < 1.0 {
        "<1%".to_string()
    } else {
        format!("{}%", cpu_pct.round() as u64)
    }
}

pub fn format_mem_human(bytes: u64) -> String {
    const KB: f64 = 1024.0;
    const MB: f64 = 1024.0 * 1024.0;
    const GB: f64 = 1024.0 * 1024.0 * 1024.0;
    let b = bytes as f64;
    if b >= GB {
        let g = b / GB;
        if g >= 10.0 && (g - g.round()).abs() < 0.05 {
            format!("{} GB", g.round() as u64)
        } else {
            format!("{g:.1} GB")
        }
    } else if b >= MB {
        format!("{} MB", (b / MB).round().max(1.0) as u64)
    } else if b >= KB {
        format!("{} KB", (b / KB).round().max(1.0) as u64)
    } else {
        format!("{bytes} B")
    }
}

impl WorkspaceApp {
    /// Bottom-left floating Resource Manager popover (`资源` / `PTY N` / `清理`).
    pub fn render_resource_popover(&self, cx: &mut Context<Self>) -> impl IntoElement {
        let p = self.palette;
        let snap = &self.resource_snapshot;
        let active_tab = self.resource_popover_tab;
        let live_pty_count = self.total_live_pty_count(cx);
        let used_total = snap
            .hive_mem_bytes
            .saturating_add(snap.agents_mem_bytes)
            .saturating_add(snap.shells_mem_bytes);
        let ram_total = snap.total_ram_bytes.max(1);
        let hive_ratio = (snap.hive_mem_bytes as f64 / ram_total as f64).clamp(0.0, 1.0) as f32;
        let agent_ratio =
            (snap.agents_mem_bytes as f64 / ram_total as f64).clamp(0.0, 1.0 - hive_ratio as f64)
                as f32;
        let shell_ratio = (snap.shells_mem_bytes as f64 / ram_total as f64)
            .clamp(0.0, (1.0 - hive_ratio as f64 - agent_ratio as f64).max(0.0))
            as f32;

        let tab_btn = |id: &'static str,
                       tab: ResourcePopoverTab,
                       icon: UiIcon,
                       label: String,
                       cx: &mut Context<Self>| {
            let is_active = active_tab == tab;
            div()
                .id(id)
                .flex()
                .items_center()
                .gap_1p5()
                .h(px(34.0))
                .px_1()
                .cursor(CursorStyle::PointingHand)
                .border_b_2()
                .border_color(if is_active {
                    p.text_primary
                } else {
                    gpui::transparent_black()
                })
                .text_size(crate::theme::ui_px(12.0))
                .font_weight(if is_active {
                    FontWeight::SEMIBOLD
                } else {
                    FontWeight::MEDIUM
                })
                .text_color(if is_active {
                    p.text_primary
                } else {
                    p.text_muted
                })
                .hover(move |s| s.text_color(p.text_primary))
                .on_mouse_down(
                    MouseButton::Left,
                    cx.listener(move |app, _, _, cx| {
                        app.resource_popover_tab = tab;
                        cx.notify();
                        cx.stop_propagation();
                    }),
                )
                .child(ui_icon(
                    icon,
                    13.0,
                    if is_active {
                        p.text_primary
                    } else {
                        p.text_muted
                    },
                ))
                .child(label)
        };

        let header = div()
            .flex()
            .items_center()
            .justify_between()
            .px_3()
            .h(px(36.0))
            .border_b_1()
            .border_color(p.border)
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_3p5()
                    .child(tab_btn(
                        "res-tab-overview",
                        ResourcePopoverTab::Resources,
                        UiIcon::Activity,
                        "资源".to_string(),
                        cx,
                    ))
                    .child(tab_btn(
                        "res-tab-pty",
                        ResourcePopoverTab::PtyList,
                        UiIcon::Terminal,
                        format!("PTY  {live_pty_count}"),
                        cx,
                    ))
                    .child(tab_btn(
                        "res-tab-cleanup",
                        ResourcePopoverTab::Cleanup,
                        UiIcon::Trash,
                        "清理".to_string(),
                        cx,
                    )),
            )
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1()
                    .child(
                        div()
                            .id("res-pop-refresh")
                            .flex()
                            .items_center()
                            .justify_center()
                            .w(px(22.0))
                            .h(px(22.0))
                            .rounded(px(5.0))
                            .cursor(CursorStyle::PointingHand)
                            .tooltip(ui_tooltip("立即刷新资源占用", "", p))
                            .hover(move |s| s.bg(p.bg_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.refresh_resource_and_ports_async(cx);
                                    cx.stop_propagation();
                                }),
                            )
                            .child(ui_icon(UiIcon::RefreshCw, 12.5, p.text_muted)),
                    )
                    .child(
                        div()
                            .id("res-pop-close")
                            .flex()
                            .items_center()
                            .justify_center()
                            .w(px(22.0))
                            .h(px(22.0))
                            .rounded(px(5.0))
                            .cursor(CursorStyle::PointingHand)
                            .tooltip(ui_tooltip("关闭资源管理器", "Esc", p))
                            .hover(move |s| s.bg(p.bg_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.resource_popover_open = false;
                                    cx.notify();
                                    cx.stop_propagation();
                                }),
                            )
                            .child(ui_icon(UiIcon::X, 12.5, p.text_muted)),
                    ),
            );

        let body: gpui::AnyElement = match active_tab {
            ResourcePopoverTab::Resources => {
                let mem_summary = div()
                    .flex()
                    .flex_col()
                    .gap_2()
                    .px_3()
                    .py_2p5()
                    .border_b_1()
                    .border_color(p.border)
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .justify_between()
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(12.0))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .text_color(p.text_primary)
                                    .child("内存"),
                            )
                            .child(
                                div()
                                    .flex()
                                    .items_center()
                                    .gap_1()
                                    .text_size(crate::theme::ui_px(11.5))
                                    .child(
                                        div()
                                            .font_weight(FontWeight::SEMIBOLD)
                                            .text_color(p.text_primary)
                                            .child(format_mem_human(used_total)),
                                    )
                                    .child(
                                        div()
                                            .text_color(p.text_muted)
                                            .child(format!("/ {}", format_mem_human(ram_total))),
                                    ),
                            ),
                    )
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .justify_between()
                            .gap_2()
                            .child(resource_legend_col(
                                p.info,
                                "Hive",
                                format_mem_human(snap.hive_mem_bytes),
                                p,
                            ))
                            .child(resource_legend_col(
                                p.success,
                                "智能体",
                                format_mem_human(snap.agents_mem_bytes),
                                p,
                            ))
                            .child(resource_legend_col(
                                p.text_muted,
                                "其他终端",
                                format_mem_human(snap.shells_mem_bytes),
                                p,
                            )),
                    )
                    .child(
                        div()
                            .flex()
                            .w_full()
                            .h(px(4.0))
                            .rounded_full()
                            .bg(p.bg_active)
                            .overflow_hidden()
                            .when(hive_ratio > 0.001, |this| {
                                this.child(
                                    div()
                                        .h_full()
                                        .w(relative(hive_ratio.max(0.015)))
                                        .bg(p.info),
                                )
                            })
                            .when(agent_ratio > 0.001, |this| {
                                this.child(
                                    div()
                                        .h_full()
                                        .w(relative(agent_ratio.max(0.015)))
                                        .bg(p.success),
                                )
                            })
                            .when(shell_ratio > 0.001, |this| {
                                this.child(
                                    div()
                                        .h_full()
                                        .w(relative(shell_ratio.max(0.01)))
                                        .bg(p.text_muted),
                                )
                            }),
                    );

                let table_hdr = div()
                    .flex()
                    .items_center()
                    .justify_between()
                    .px_3()
                    .py_1p5()
                    .border_b_1()
                    .border_color(p.border)
                    .text_size(crate::theme::ui_px(10.5))
                    .text_color(p.text_muted)
                    .child(div().flex_1().child("名称"))
                    .child(div().w(px(50.0)).text_right().child("CPU"))
                    .child(div().w(px(72.0)).text_right().child("↓ 内存"));

                let mut tree = div()
                    .id("res-tree-scroll")
                    .flex()
                    .flex_col()
                    .py_1()
                    .max_h(px(336.0))
                    .overflow_y_scroll();

                for (pi, pg) in snap.project_groups.iter().enumerate() {
                    let proj_key = format!("proj:{}", pg.project_root);
                    let proj_collapsed = self.resource_collapsed_nodes.contains(&proj_key);
                    let toggle_proj = proj_key.clone();
                    tree = tree.child(
                        div()
                            .id(("res-proj-row", pi))
                            .flex()
                            .items_center()
                            .justify_between()
                            .px_3()
                            .py_1()
                            .cursor(CursorStyle::PointingHand)
                            .hover(move |s| s.bg(p.bg_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(move |app, _, _, cx| {
                                    if !app.resource_collapsed_nodes.remove(&toggle_proj) {
                                        app.resource_collapsed_nodes.insert(toggle_proj.clone());
                                    }
                                    cx.notify();
                                    cx.stop_propagation();
                                }),
                            )
                            .child(
                                div()
                                    .flex()
                                    .items_center()
                                    .gap_1p5()
                                    .flex_1()
                                    .min_w_0()
                                    .child(ui_icon(
                                        if proj_collapsed {
                                            UiIcon::ChevronRight
                                        } else {
                                            UiIcon::ChevronDown
                                        },
                                        11.0,
                                        p.text_muted,
                                    ))
                                    .child(
                                        div()
                                            .text_size(crate::theme::ui_px(12.0))
                                            .font_weight(FontWeight::SEMIBOLD)
                                            .text_color(p.text_primary)
                                            .truncate()
                                            .child(pg.project_name.clone()),
                                    ),
                            )
                            .child(
                                div()
                                    .w(px(50.0))
                                    .text_right()
                                    .text_size(crate::theme::ui_px(11.5))
                                    .text_color(p.text_secondary)
                                    .child(format_cpu_compact(pg.cpu_pct)),
                            )
                            .child(
                                div()
                                    .w(px(72.0))
                                    .text_right()
                                    .text_size(crate::theme::ui_px(11.5))
                                    .font_weight(FontWeight::MEDIUM)
                                    .text_color(p.text_primary)
                                    .child(format_mem_human(pg.rss_bytes)),
                            ),
                    );

                    if !proj_collapsed {
                        for (si, sg) in pg.sessions.iter().enumerate() {
                            let sess_key_id = format!("sess:{}", sg.session_key);
                            let sess_collapsed =
                                self.resource_collapsed_nodes.contains(&sess_key_id);
                            let toggle_sess = sess_key_id.clone();
                            tree = tree.child(
                                div()
                                    .id(SharedString::from(format!("res-sess-{pi}-{si}")))
                                    .flex()
                                    .items_center()
                                    .justify_between()
                                    .pl(px(22.0))
                                    .pr_3()
                                    .py_1()
                                    .cursor(CursorStyle::PointingHand)
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            if !app.resource_collapsed_nodes.remove(&toggle_sess) {
                                                app.resource_collapsed_nodes
                                                    .insert(toggle_sess.clone());
                                            }
                                            cx.notify();
                                            cx.stop_propagation();
                                        }),
                                    )
                                    .child(
                                        div()
                                            .flex()
                                            .items_center()
                                            .gap_1p5()
                                            .flex_1()
                                            .min_w_0()
                                            .child(ui_icon(
                                                if sess_collapsed {
                                                    UiIcon::ChevronRight
                                                } else {
                                                    UiIcon::ChevronDown
                                                },
                                                10.5,
                                                p.text_muted,
                                            ))
                                            .child(
                                                div()
                                                    .text_size(crate::theme::ui_px(11.5))
                                                    .text_color(p.text_secondary)
                                                    .truncate()
                                                    .child(sg.session_label.clone()),
                                            ),
                                    )
                                    .child(
                                        div()
                                            .w(px(50.0))
                                            .text_right()
                                            .text_size(crate::theme::ui_px(11.0))
                                            .text_color(p.text_muted)
                                            .child(format_cpu_compact(sg.cpu_pct)),
                                    )
                                    .child(
                                        div()
                                            .w(px(72.0))
                                            .text_right()
                                            .text_size(crate::theme::ui_px(11.0))
                                            .text_color(p.text_secondary)
                                            .child(format_mem_human(sg.rss_bytes)),
                                    ),
                            );

                            if !sess_collapsed {
                                for term in &sg.terminals {
                                    let jump_sid = term.session_id.clone();
                                    let jump_root = term.project_root.clone();
                                    let jump_tab_id = term.tab_id;
                                    let dot_color = if term.is_hibernated {
                                        p.text_muted
                                    } else if term.is_agent {
                                        p.success
                                    } else {
                                        p.info
                                    };
                                    tree = tree.child(
                                        div()
                                            .id(("res-term-row", term.tab_id))
                                            .flex()
                                            .items_center()
                                            .justify_between()
                                            .pl(px(38.0))
                                            .pr_3()
                                            .py_1()
                                            .cursor(CursorStyle::PointingHand)
                                            .tooltip(ui_tooltip(
                                                format!("点击跳转至 {}", term.title),
                                                if term.child_pid > 0 {
                                                    format!("PID #{}", term.child_pid)
                                                } else {
                                                    String::new()
                                                },
                                                p,
                                            ))
                                            .hover(move |s| s.bg(p.bg_hover))
                                            .on_mouse_down(
                                                MouseButton::Left,
                                                cx.listener(move |app, _, window, cx| {
                                                    app.jump_to_resource_terminal(
                                                        &jump_sid,
                                                        &jump_root,
                                                        jump_tab_id,
                                                        window,
                                                        cx,
                                                    );
                                                    cx.stop_propagation();
                                                }),
                                            )
                                            .child(
                                                div()
                                                    .flex()
                                                    .items_center()
                                                    .gap_1p5()
                                                    .flex_1()
                                                    .min_w_0()
                                                    .child(
                                                        div()
                                                            .w(px(6.0))
                                                            .h(px(6.0))
                                                            .rounded_full()
                                                            .flex_shrink_0()
                                                            .bg(dot_color),
                                                    )
                                                    .child(
                                                        div()
                                                            .text_size(crate::theme::ui_px(11.5))
                                                            .text_color(p.text_primary)
                                                            .truncate()
                                                            .child(term.title.clone()),
                                                    ),
                                            )
                                            .child(
                                                div()
                                                    .w(px(50.0))
                                                    .text_right()
                                                    .text_size(crate::theme::ui_px(11.0))
                                                    .text_color(p.text_muted)
                                                    .child(format_cpu_compact(term.cpu_pct)),
                                            )
                                            .child(
                                                div()
                                                    .w(px(72.0))
                                                    .text_right()
                                                    .text_size(crate::theme::ui_px(11.0))
                                                    .text_color(p.text_secondary)
                                                    .child(if term.is_hibernated {
                                                        "已休眠".to_string()
                                                    } else {
                                                        format_mem_human(term.rss_bytes)
                                                    }),
                                            ),
                                    );
                                }
                            }
                        }
                    }
                }

                // Bottom collapsible Hive own-process breakdown (collapsed by default like screenshot 1)
                let hive_expanded = self.resource_hive_self_expanded;
                tree = tree.child(
                    div()
                        .id("res-hive-self-hdr")
                        .mt_1()
                        .border_t_1()
                        .border_color(p.border)
                        .flex()
                        .items_center()
                        .justify_between()
                        .px_3()
                        .py_1p5()
                        .cursor(CursorStyle::PointingHand)
                        .hover(move |s| s.bg(p.bg_hover))
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(|app, _, _, cx| {
                                app.resource_hive_self_expanded = !app.resource_hive_self_expanded;
                                cx.notify();
                                cx.stop_propagation();
                            }),
                        )
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .gap_1p5()
                                .flex_1()
                                .child(ui_icon(
                                    if hive_expanded {
                                        UiIcon::ChevronDown
                                    } else {
                                        UiIcon::ChevronRight
                                    },
                                    11.0,
                                    p.text_muted,
                                ))
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(12.0))
                                        .font_weight(FontWeight::SEMIBOLD)
                                        .text_color(p.text_primary)
                                        .child("Hive"),
                                ),
                        )
                        .child(
                            div()
                                .w(px(50.0))
                                .text_right()
                                .text_size(crate::theme::ui_px(11.5))
                                .text_color(p.text_secondary)
                                .child(format_cpu_compact(snap.hive_self.total_cpu_pct)),
                        )
                        .child(
                            div()
                                .w(px(72.0))
                                .text_right()
                                .text_size(crate::theme::ui_px(11.5))
                                .font_weight(FontWeight::MEDIUM)
                                .text_color(p.text_primary)
                                .child(format_mem_human(snap.hive_self.total_rss_bytes)),
                        ),
                );
                if hive_expanded {
                    for (ci, comp) in snap.hive_self.components.iter().enumerate() {
                        tree = tree.child(
                            div()
                                .id(("res-hive-comp", ci))
                                .flex()
                                .items_center()
                                .justify_between()
                                .pl(px(30.0))
                                .pr_3()
                                .py_1()
                                .hover(move |s| s.bg(p.bg_hover))
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(11.5))
                                        .text_color(p.text_secondary)
                                        .truncate()
                                        .child(comp.label),
                                )
                                .child(
                                    div()
                                        .w(px(50.0))
                                        .text_right()
                                        .text_size(crate::theme::ui_px(11.0))
                                        .text_color(p.text_muted)
                                        .child(format_cpu_compact(comp.cpu_pct)),
                                )
                                .child(
                                    div()
                                        .w(px(72.0))
                                        .text_right()
                                        .text_size(crate::theme::ui_px(11.0))
                                        .text_color(p.text_secondary)
                                        .child(format_mem_human(comp.rss_bytes)),
                                ),
                        );
                    }
                }

                div()
                    .flex()
                    .flex_col()
                    .child(mem_summary)
                    .child(table_hdr)
                    .child(tree)
                    .into_any_element()
            }
            ResourcePopoverTab::PtyList => {
                let mut list = div()
                    .id("res-pty-scroll")
                    .flex()
                    .flex_col()
                    .gap_1()
                    .p_2p5()
                    .max_h(px(400.0))
                    .overflow_y_scroll();

                if snap.all_terminals.is_empty() {
                    list = list.child(
                        div()
                            .py_6()
                            .text_center()
                            .text_size(crate::theme::ui_px(11.5))
                            .text_color(p.text_muted)
                            .child("当前暂无打开的 PTY 终端或智能体会话"),
                    );
                } else {
                    for item in &snap.all_terminals {
                        let jump_sid = item.session_id.clone();
                        let jump_root = item.project_root.clone();
                        let jump_tid = item.tab_id;
                        let close_skey = item.session_key.clone();
                        let close_tid = item.tab_id;
                        let kind_badge = if item.is_hibernated {
                            "已休眠"
                        } else if item.is_agent {
                            "智能体"
                        } else {
                            "Shell"
                        };
                        let meta = if item.child_pid > 0 {
                            format!(
                                "{} · {} · PID #{} · {} · {}",
                                item.project_name,
                                kind_badge,
                                item.child_pid,
                                format_cpu_compact(item.cpu_pct),
                                format_mem_human(item.rss_bytes)
                            )
                        } else {
                            format!("{} · {}", item.project_name, kind_badge)
                        };

                        list = list.child(
                            div()
                                .flex()
                                .items_center()
                                .justify_between()
                                .gap_2()
                                .px_2p5()
                                .py_1p5()
                                .rounded(px(6.0))
                                .bg(p.bg_canvas)
                                .border_1()
                                .border_color(p.border)
                                .hover(move |s| s.border_color(p.border_strong))
                                .child(
                                    div()
                                        .id(("res-pty-jump", item.tab_id))
                                        .flex()
                                        .flex_col()
                                        .gap(px(2.0))
                                        .flex_1()
                                        .min_w_0()
                                        .cursor(CursorStyle::PointingHand)
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, window, cx| {
                                                app.jump_to_resource_terminal(
                                                    &jump_sid,
                                                    &jump_root,
                                                    jump_tid,
                                                    window,
                                                    cx,
                                                );
                                                cx.stop_propagation();
                                            }),
                                        )
                                        .child(
                                            div()
                                                .flex()
                                                .items_center()
                                                .gap_1p5()
                                                .child(
                                                    div()
                                                        .w(px(6.0))
                                                        .h(px(6.0))
                                                        .rounded_full()
                                                        .bg(if item.is_hibernated {
                                                            p.text_muted
                                                        } else if item.is_agent {
                                                            p.success
                                                        } else {
                                                            p.info
                                                        }),
                                                )
                                                .child(
                                                    div()
                                                        .text_size(crate::theme::ui_px(11.5))
                                                        .font_weight(FontWeight::MEDIUM)
                                                        .text_color(p.text_primary)
                                                        .truncate()
                                                        .child(item.title.clone()),
                                                ),
                                        )
                                        .child(
                                            div()
                                                .text_size(crate::theme::ui_px(10.0))
                                                .text_color(p.text_muted)
                                                .truncate()
                                                .child(meta),
                                        ),
                                )
                                .child(
                                    div()
                                        .id(("res-pty-kill", item.tab_id))
                                        .flex()
                                        .items_center()
                                        .justify_center()
                                        .w(px(22.0))
                                        .h(px(22.0))
                                        .rounded(px(4.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .tooltip(ui_tooltip("关闭此终端标签页", "", p))
                                        .hover(move |s| s.bg(p.danger_bg))
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, _, cx| {
                                                app.close_terminal_tab_across_sessions(
                                                    &close_skey,
                                                    close_tid,
                                                    cx,
                                                );
                                                cx.stop_propagation();
                                            }),
                                        )
                                        .child(ui_icon(UiIcon::X, 11.0, p.text_muted)),
                                ),
                        );
                    }
                }
                list.into_any_element()
            }
            ResourcePopoverTab::Cleanup => {
                let bg_shell_count = snap
                    .all_terminals
                    .iter()
                    .filter(|t| !t.is_agent && !t.is_hibernated && t.alive)
                    .count();
                div()
                    .flex()
                    .flex_col()
                    .gap_2p5()
                    .p_3()
                    .child(
                        div()
                            .flex()
                            .flex_col()
                            .gap_2()
                            .p_2p5()
                            .rounded(px(8.0))
                            .bg(p.bg_canvas)
                            .border_1()
                            .border_color(p.border)
                            .child(
                                div()
                                    .flex()
                                    .items_center()
                                    .justify_between()
                                    .child(
                                        div()
                                            .text_size(crate::theme::ui_px(12.0))
                                            .font_weight(FontWeight::SEMIBOLD)
                                            .text_color(p.text_primary)
                                            .child("后台空闲 Shell 终端"),
                                    )
                                    .child(
                                        div()
                                            .text_size(crate::theme::ui_px(10.5))
                                            .text_color(p.text_muted)
                                            .child(format!(
                                                "{bg_shell_count} 个运行中 · {} 个已休眠",
                                                snap.total_hibernated_ptys
                                            )),
                                    ),
                            )
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(10.5))
                                    .text_color(p.text_muted)
                                    .child("仅休眠非当前聚焦的普通 Shell 终端以释放内存；智能体 CLI 会话不受影响，随时点击秒级恢复。"),
                            )
                            .child(
                                div()
                                    .id("res-clean-hibernate-shells")
                                    .self_start()
                                    .px_2p5()
                                    .py_1()
                                    .rounded(px(6.0))
                                    .bg(p.bg_elevated)
                                    .border_1()
                                    .border_color(p.border_strong)
                                    .cursor(CursorStyle::PointingHand)
                                    .text_size(crate::theme::ui_px(11.0))
                                    .font_weight(FontWeight::MEDIUM)
                                    .text_color(p.text_primary)
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| {
                                            app.hibernate_background_shells_now(cx);
                                            cx.stop_propagation();
                                        }),
                                    )
                                    .child("立即休眠后台 Shell 终端"),
                            ),
                    )
                    .child(
                        div()
                            .flex()
                            .flex_col()
                            .gap_2()
                            .p_2p5()
                            .rounded(px(8.0))
                            .bg(p.bg_canvas)
                            .border_1()
                            .border_color(p.border)
                            .child(
                                div()
                                    .flex()
                                    .items_center()
                                    .justify_between()
                                    .child(
                                        div()
                                            .text_size(crate::theme::ui_px(12.0))
                                            .font_weight(FontWeight::SEMIBOLD)
                                            .text_color(p.text_primary)
                                            .child("粘贴截图缓存"),
                                    )
                                    .child(
                                        div()
                                            .text_size(crate::theme::ui_px(10.5))
                                            .text_color(p.text_muted)
                                            .child(format!(
                                                "{} 张 · {}",
                                                snap.pasted_cache_count,
                                                format_mem_human(snap.pasted_cache_bytes)
                                            )),
                                    ),
                            )
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(10.5))
                                    .text_color(p.text_muted)
                                    .child("清理 ~/.hive/pasted-images 中未在当前标签页引用的历史临时粘贴截图，不影响工作区原文件。"),
                            )
                            .child(
                                div()
                                    .id("res-clean-pasted-images")
                                    .self_start()
                                    .px_2p5()
                                    .py_1()
                                    .rounded(px(6.0))
                                    .bg(p.bg_elevated)
                                    .border_1()
                                    .border_color(p.border_strong)
                                    .cursor(CursorStyle::PointingHand)
                                    .text_size(crate::theme::ui_px(11.0))
                                    .font_weight(FontWeight::MEDIUM)
                                    .text_color(p.text_primary)
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| {
                                            app.cleanup_unused_pasted_images_now(cx);
                                            cx.stop_propagation();
                                        }),
                                    )
                                    .child("清理未使用的粘贴截图"),
                            ),
                    )
                    .into_any_element()
            }
        };

        div()
            .id("resource-manager-popover")
            .absolute()
            .bottom(px(STATUSBAR_HEIGHT + 8.0))
            .left(px(10.0))
            .w(px(396.0))
            .rounded(px(10.0))
            .bg(p.bg_elevated)
            .border_1()
            .border_color(p.border_strong)
            .shadow_lg()
            .flex()
            .flex_col()
            .overflow_hidden()
            .occlude()
            .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
            .on_mouse_down_out(cx.listener(|app, _, _, cx| {
                if app.resource_popover_open {
                    app.resource_popover_open = false;
                    cx.notify();
                }
            }))
            .child(header)
            .child(body)
    }

    /// Bottom-left floating Ports popover grouped by Hive project & agent processes.
    pub fn render_ports_popover(&self, cx: &mut Context<Self>) -> impl IntoElement {
        let p = self.palette;
        let snap = &self.resource_snapshot;
        let ws_count = snap.workspace_port_count;
        let ext_count = snap.external_ports.len();
        let show_external = self.ports_show_external;

        let header = div()
            .flex()
            .items_center()
            .justify_between()
            .gap_2()
            .px_3()
            .h(px(36.0))
            .border_b_1()
            .border_color(p.border)
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .child(ui_icon(UiIcon::Plug, 13.5, p.text_primary))
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(12.5))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(p.text_primary)
                            .child("端口"),
                    ),
            )
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .child(
                        div()
                            .id("ports-toggle-ext")
                            .px_1p5()
                            .py(px(2.0))
                            .rounded(px(4.0))
                            .cursor(CursorStyle::PointingHand)
                            .tooltip(ui_tooltip(
                                if show_external {
                                    "点击隐藏外部系统端口"
                                } else {
                                    "点击展开外部系统端口"
                                },
                                "",
                                p,
                            ))
                            .text_size(crate::theme::ui_px(10.5))
                            .text_color(if show_external {
                                p.accent
                            } else {
                                p.text_muted
                            })
                            .hover(move |s| s.bg(p.bg_hover).text_color(p.text_primary))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.ports_show_external = !app.ports_show_external;
                                    cx.notify();
                                    cx.stop_propagation();
                                }),
                            )
                            .child(format!("{ws_count} 个工作区 · {ext_count} 个外部")),
                    )
                    .child(
                        div()
                            .id("ports-pop-refresh")
                            .flex()
                            .items_center()
                            .justify_center()
                            .w(px(22.0))
                            .h(px(22.0))
                            .rounded(px(5.0))
                            .cursor(CursorStyle::PointingHand)
                            .tooltip(ui_tooltip("刷新工作区监听端口", "", p))
                            .hover(move |s| s.bg(p.bg_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.refresh_resource_and_ports_async(cx);
                                    cx.stop_propagation();
                                }),
                            )
                            .child(ui_icon(UiIcon::RefreshCw, 12.0, p.text_muted)),
                    ),
            );

        let mut scroll = div()
            .id("ports-pop-scroll")
            .flex()
            .flex_col()
            .max_h(px(416.0))
            .overflow_y_scroll();

        if snap.workspace_port_groups.is_empty() && !show_external {
            scroll = scroll.child(
                div()
                    .px_4()
                    .py_6()
                    .flex()
                    .flex_col()
                    .items_center()
                    .gap_1p5()
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(12.0))
                            .text_color(p.text_secondary)
                            .child("当前工作区与智能体暂无监听端口"),
                    )
                    .when(ext_count > 0, |this| {
                        this.child(
                            div()
                                .id("ports-empty-show-ext")
                                .px_2()
                                .py_1()
                                .rounded(px(5.0))
                                .cursor(CursorStyle::PointingHand)
                                .text_size(crate::theme::ui_px(11.0))
                                .text_color(p.accent)
                                .hover(move |s| s.bg(p.bg_hover))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|app, _, _, cx| {
                                        app.ports_show_external = true;
                                        cx.notify();
                                        cx.stop_propagation();
                                    }),
                                )
                                .child(format!("查看 {ext_count} 个外部监听端口")),
                        )
                    }),
            );
        } else {
            for (gi, grp) in snap.workspace_port_groups.iter().enumerate() {
                scroll = scroll.child(
                    div()
                        .flex()
                        .items_center()
                        .justify_between()
                        .px_3()
                        .py_1p5()
                        .when(gi > 0, |this| this.border_t_1().border_color(p.border))
                        .bg(p.bg_sidebar)
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(12.0))
                                .font_weight(FontWeight::SEMIBOLD)
                                .text_color(p.text_primary)
                                .truncate()
                                .child(grp.project_name.clone()),
                        )
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .gap_1()
                                .text_size(crate::theme::ui_px(11.0))
                                .text_color(p.text_muted)
                                .child(ui_icon(UiIcon::Folder, 12.0, p.text_muted))
                                .child(format!("{}", grp.ports.len())),
                        ),
                );
                for (pi, ap) in grp.ports.iter().enumerate() {
                    scroll = scroll.child(render_port_item_row(
                        format!("ws-{gi}-{pi}"),
                        ap,
                        p,
                        cx,
                    ));
                }
            }

            if show_external && !snap.external_ports.is_empty() {
                scroll = scroll.child(
                    div()
                        .flex()
                        .items_center()
                        .justify_between()
                        .px_3()
                        .py_1p5()
                        .border_t_1()
                        .border_color(p.border)
                        .bg(p.bg_sidebar)
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(11.5))
                                .font_weight(FontWeight::SEMIBOLD)
                                .text_color(p.text_muted)
                                .child("外部系统进程"),
                        )
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(10.5))
                                .text_color(p.text_muted)
                                .child(format!("{ext_count}")),
                        ),
                );
                for (ei, ap) in snap.external_ports.iter().enumerate() {
                    scroll = scroll.child(render_port_item_row(
                        format!("ext-{ei}"),
                        ap,
                        p,
                        cx,
                    ));
                }
            }
        }

        div()
            .id("ports-monitor-popover")
            .absolute()
            .bottom(px(STATUSBAR_HEIGHT + 8.0))
            .left(px(10.0))
            .w(px(376.0))
            .rounded(px(10.0))
            .bg(p.bg_elevated)
            .border_1()
            .border_color(p.border_strong)
            .shadow_lg()
            .flex()
            .flex_col()
            .overflow_hidden()
            .occlude()
            .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
            .on_mouse_down_out(cx.listener(|app, _, _, cx| {
                if app.ports_popover_open {
                    app.ports_popover_open = false;
                    cx.notify();
                }
            }))
            .child(header)
            .child(scroll)
    }
}

fn resource_legend_col(
    dot_color: gpui::Hsla,
    label: &'static str,
    value: String,
    p: crate::theme::ThemePalette,
) -> gpui::Div {
    div()
        .flex()
        .flex_col()
        .gap_0p5()
        .child(
            div()
                .flex()
                .items_center()
                .gap_1()
                .child(div().w(px(7.0)).h(px(7.0)).rounded_full().bg(dot_color))
                .child(
                    div()
                        .text_size(crate::theme::ui_px(11.0))
                        .text_color(p.text_muted)
                        .child(label),
                ),
        )
        .child(
            div()
                .text_size(crate::theme::ui_px(12.5))
                .font_weight(FontWeight::SEMIBOLD)
                .text_color(p.text_primary)
                .child(value),
        )
}

fn render_port_item_row(
    key: String,
    ap: &AttributedPort,
    p: crate::theme::ThemePalette,
    cx: &mut Context<WorkspaceApp>,
) -> gpui::Div {
    let open_url = ap.url.clone();
    let copy_url = ap.url.clone();
    let pid = ap.pid;
    let port = ap.port;
    let proc_line = if !ap.agent_label.is_empty()
        && !ap
            .agent_label
            .eq_ignore_ascii_case(&ap.process)
        && !ap
            .agent_label
            .trim_start_matches('@')
            .eq_ignore_ascii_case(&ap.process)
    {
        format!("{} · {}", ap.process, ap.agent_label)
    } else {
        ap.process.clone()
    };

    div()
        .flex()
        .items_center()
        .justify_between()
        .gap_2()
        .mx_1p5()
        .my(px(2.0))
        .px_2()
        .py_1p5()
        .rounded(px(7.0))
        .hover(move |s| s.bg(p.bg_hover))
        .child(
            div()
                .w(px(62.0))
                .flex_shrink_0()
                .font_family(SharedString::from("Menlo"))
                .text_size(crate::theme::ui_px(13.0))
                .font_weight(FontWeight::BOLD)
                .text_color(p.text_primary)
                .child(format!("{port}")),
        )
        .child(
            div()
                .flex()
                .flex_col()
                .gap(px(1.5))
                .flex_1()
                .min_w_0()
                .child(
                    div()
                        .text_size(crate::theme::ui_px(11.5))
                        .font_weight(FontWeight::MEDIUM)
                        .text_color(p.text_secondary)
                        .truncate()
                        .child(proc_line),
                )
                .child(
                    div()
                        .font_family(SharedString::from("Menlo"))
                        .text_size(crate::theme::ui_px(10.5))
                        .text_color(p.text_muted)
                        .truncate()
                        .child(ap.endpoint.clone()),
                ),
        )
        .child(
            div()
                .flex()
                .items_center()
                .gap_0p5()
                .flex_shrink_0()
                .child(
                    div()
                        .id(SharedString::from(format!("port-open-{key}")))
                        .flex()
                        .items_center()
                        .justify_center()
                        .w(px(24.0))
                        .h(px(24.0))
                        .rounded(px(5.0))
                        .cursor(CursorStyle::PointingHand)
                        .tooltip(ui_tooltip("在浏览器中打开", ap.url.clone(), p))
                        .hover(move |s| s.bg(p.bg_active))
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                open_external_url(&open_url);
                                app.set_toast(format!("已打开 {open_url}"), false, cx);
                                cx.stop_propagation();
                            }),
                        )
                        .child(ui_icon(UiIcon::ExternalLink, 12.5, p.text_muted)),
                )
                .child(
                    div()
                        .id(SharedString::from(format!("port-copy-{key}")))
                        .flex()
                        .items_center()
                        .justify_center()
                        .w(px(24.0))
                        .h(px(24.0))
                        .rounded(px(5.0))
                        .cursor(CursorStyle::PointingHand)
                        .tooltip(ui_tooltip("复制地址链接", ap.url.clone(), p))
                        .hover(move |s| s.bg(p.bg_active))
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                cx.write_to_clipboard(ClipboardItem::new_string(copy_url.clone()));
                                app.set_toast(format!("已复制 {copy_url}"), false, cx);
                                cx.stop_propagation();
                            }),
                        )
                        .child(ui_icon(UiIcon::Copy, 12.5, p.text_muted)),
                )
                .child(
                    div()
                        .id(SharedString::from(format!("port-kill-{key}")))
                        .flex()
                        .items_center()
                        .justify_center()
                        .w(px(24.0))
                        .h(px(24.0))
                        .rounded(px(5.0))
                        .cursor(CursorStyle::PointingHand)
                        .tooltip(ui_tooltip("停止监听进程", format!("PID #{pid}"), p))
                        .hover(move |s| s.bg(p.danger_bg))
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                app.stop_listening_port(pid, port, cx);
                                app.refresh_resource_and_ports_async(cx);
                                cx.stop_propagation();
                            }),
                        )
                        .child(ui_icon(UiIcon::Trash, 12.5, p.text_muted)),
                ),
        )
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_parse_ps_and_process_tree_no_double_count() {
        let sample = "\
  100     1   1.2  102400 HiveDesktop
  200     1   0.5   20480 hive
  300     1   0.3   10240 hive-pty-host
  400   300   4.0  204800 agy
  401   400   2.0  102400 node
  500   300   0.1   16384 zsh
";
        let procs = parse_ps_output(sample);
        assert_eq!(procs.len(), 6);

        let input = ResourceProbeInput {
            hive_pid: 100,
            hive_home: PathBuf::from("/tmp/hive-test"),
            projects: vec![ProjectScopeSpec {
                root: "/workspace/demo".to_string(),
                name: "demo".to_string(),
                extra_dirs: vec![],
            }],
            terminals: vec![
                OpenTerminalProbe {
                    session_key: "hs_1".to_string(),
                    session_id: "hs_1".to_string(),
                    session_label: "main".to_string(),
                    project_root: "/workspace/demo".to_string(),
                    project_name: "demo".to_string(),
                    tab_id: 1,
                    tab_index: 0,
                    title: "@agy".to_string(),
                    is_agent: true,
                    is_hibernated: false,
                    driver: Some("agy".to_string()),
                    work_dir: "/workspace/demo".to_string(),
                    child_pid: 400,
                    alive: true,
                },
                OpenTerminalProbe {
                    session_key: "hs_1".to_string(),
                    session_id: "hs_1".to_string(),
                    session_label: "main".to_string(),
                    project_root: "/workspace/demo".to_string(),
                    project_name: "demo".to_string(),
                    tab_id: 2,
                    tab_index: 1,
                    title: "Shell".to_string(),
                    is_agent: false,
                    is_hibernated: false,
                    driver: None,
                    work_dir: "/workspace/demo".to_string(),
                    child_pid: 500,
                    alive: true,
                },
            ],
        };

        let snap = aggregate_resource_and_port_snapshot(
            &input,
            &procs,
            &[],
            &HashMap::new(),
            32 * 1024 * 1024 * 1024,
            300,
            200,
            (2, 4096),
        );

        // Agent tree = 400 + 401 = 307200 KB; Shell = 500 = 16384 KB;
        // Hive self = 100 + 200 + 300 ONLY (no double counting of 400/401/500!)
        assert_eq!(snap.agents_mem_bytes, 307_200 * 1024);
        assert_eq!(snap.shells_mem_bytes, 16_384 * 1024);
        assert_eq!(snap.hive_mem_bytes, (102_400 + 20_480 + 10_240) * 1024);
        assert_eq!(snap.total_live_ptys, 2);
        assert_eq!(snap.hive_self.components.len(), 3);
        assert_eq!(snap.project_groups.len(), 1);
        assert_eq!(snap.project_groups[0].sessions[0].terminals[0].title, "@agy");
    }

    #[test]
    fn test_workspace_port_two_tier_attribution() {
        let procs = parse_ps_output(
            "\
  400 300 1.0 10000 agy
  401 400 0.5 5000  node
  777   1 0.1 8000  vite
  999   1 0.0 2000  ControlCenter
",
        );
        let mut pid_to_term = HashMap::new();
        pid_to_term.insert(
            400u32,
            (
                "/work/alpha".to_string(),
                "alpha".to_string(),
                "@agy".to_string(),
            ),
        );
        let projects = vec![
            ProjectScopeSpec {
                root: "/work/alpha".to_string(),
                name: "alpha".to_string(),
                extra_dirs: vec![],
            },
            ProjectScopeSpec {
                root: "/work/beta".to_string(),
                name: "beta".to_string(),
                extra_dirs: vec!["/work/beta/sub-web".to_string()],
            },
        ];
        let mut cwds = HashMap::new();
        cwds.insert(777u32, "/work/beta/sub-web/app".to_string());
        cwds.insert(999u32, "/".to_string());

        let ports = vec![
            ListeningPort {
                port: 50730,
                pid: 401,
                process: "node".to_string(),
                addr: "127.0.0.1".to_string(),
            },
            ListeningPort {
                port: 5173,
                pid: 777,
                process: "vite".to_string(),
                addr: "*".to_string(),
            },
            ListeningPort {
                port: 7000,
                pid: 999,
                process: "ControlCenter".to_string(),
                addr: "*".to_string(),
            },
        ];

        let (groups, ws_cnt, ext) =
            attribute_listening_ports(&ports, &procs, &pid_to_term, &projects, &cwds);
        assert_eq!(ws_cnt, 2);
        assert_eq!(groups.len(), 2);
        assert_eq!(groups[0].project_name, "alpha");
        assert_eq!(groups[0].ports[0].port, 50730);
        assert_eq!(groups[0].ports[0].agent_label, "@agy");
        assert_eq!(groups[1].project_name, "beta");
        assert_eq!(groups[1].ports[0].port, 5173);
        assert_eq!(groups[1].ports[0].endpoint, "127.0.0.1:5173");
        assert_eq!(ext.len(), 1);
        assert_eq!(ext[0].port, 7000);
    }

    #[test]
    fn test_format_resource_cpu_and_memory() {
        assert_eq!(format_cpu_compact(0.0), "0%");
        assert_eq!(format_cpu_compact(0.4), "<1%");
        assert_eq!(format_cpu_compact(5.7), "6%");
        assert_eq!(format_mem_human(16 * 1024 * 1024), "16 MB");
        assert_eq!(format_mem_human(1_288_490_188), "1.2 GB");
        assert_eq!(format_mem_human(32 * 1024 * 1024 * 1024), "32 GB");
    }
}
