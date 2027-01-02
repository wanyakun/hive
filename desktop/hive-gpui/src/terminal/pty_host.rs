use anyhow::{Context as _, Result, anyhow};
use parking_lot::Mutex;
use portable_pty::{CommandBuilder, MasterPty, PtySize, native_pty_system};
use serde::{Deserialize, Serialize};
use std::collections::{HashMap, VecDeque};
use std::io::{BufRead, BufReader, Read, Write};
use std::os::unix::net::{UnixListener, UnixStream};
use std::os::unix::process::CommandExt;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, AtomicU16, AtomicU32, AtomicU64, Ordering};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use crate::agent_catalog::collect_all_cli_search_dirs;

const REPLAY_RING_CAPACITY: usize = 512 * 1024;
const PROTOCOL_VERSION_V2: u32 = 2;
const FRAME_STDIN: u8 = 0x01;
const FRAME_RESIZE: u8 = 0x02;
const FRAME_KILL: u8 = 0x03;
const FRAME_FOCUS: u8 = 0x04;
const FRAME_STDOUT: u8 = 0x11;
const FRAME_EXITED: u8 = 0x12;

static REGISTRY_FILE_LOCK: Mutex<()> = Mutex::new(());
static VIEWPORTS_FILE_LOCK: Mutex<()> = Mutex::new(());

#[cfg(unix)]
unsafe extern "C" {
    fn kill(pid: i32, sig: i32) -> i32;
}

pub fn is_pid_alive(pid: u32) -> bool {
    if pid == 0 {
        return false;
    }
    #[cfg(unix)]
    {
        let rc = unsafe { kill(pid as i32, 0) };
        if rc == 0 {
            return true;
        }
        // EPERM == 1 on macOS & Linux: process exists even if owned by another user.
        std::io::Error::last_os_error().raw_os_error() == Some(1)
    }
    #[cfg(not(unix))]
    {
        true
    }
}

fn send_sigwinch_to_pid(pid: u32) {
    if pid == 0 {
        return;
    }
    #[cfg(unix)]
    {
        const SIGWINCH: i32 = 28;
        unsafe {
            let _ = kill(pid as i32, SIGWINCH);
        }
    }
}

fn now_unix_secs() -> i64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_secs() as i64)
        .unwrap_or(0)
}

fn now_unix_millis() -> i64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_millis() as i64)
        .unwrap_or(0)
}

const DEC_MODE_BRACKETED_PASTE: u32 = 1 << 0; // ?2004h/l
const DEC_MODE_ALT_SCREEN: u32 = 1 << 1; // ?1049h/l, ?1047h/l, ?47h/l
const DEC_MODE_MOUSE_1000: u32 = 1 << 2; // ?1000h/l
const DEC_MODE_MOUSE_1002: u32 = 1 << 3; // ?1002h/l
const DEC_MODE_MOUSE_1003: u32 = 1 << 4; // ?1003h/l
const DEC_MODE_SGR_MOUSE: u32 = 1 << 5; // ?1006h/l

fn scan_dec_private_modes(chunk: &[u8], modes: &AtomicU32) {
    let mut i = 0;
    let len = chunk.len();
    while i + 4 < len {
        if chunk[i] == 0x1b && chunk[i + 1] == b'[' && chunk[i + 2] == b'?' {
            let mut j = i + 3;
            while j < len && (chunk[j].is_ascii_digit() || chunk[j] == b';') {
                j += 1;
            }
            if j < len && j > i + 3 && (chunk[j] == b'h' || chunk[j] == b'l') {
                let enable = chunk[j] == b'h';
                let mut set_mask = 0u32;
                let mut clear_mask = 0u32;
                for part in chunk[i + 3..j].split(|&b| b == b';') {
                    let bit = match part {
                        b"2004" => DEC_MODE_BRACKETED_PASTE,
                        b"1049" | b"1047" | b"47" => DEC_MODE_ALT_SCREEN,
                        b"1000" => DEC_MODE_MOUSE_1000,
                        b"1002" => DEC_MODE_MOUSE_1002,
                        b"1003" => DEC_MODE_MOUSE_1003,
                        b"1006" => DEC_MODE_SGR_MOUSE,
                        _ => 0,
                    };
                    if bit != 0 {
                        if enable {
                            set_mask |= bit;
                        } else {
                            clear_mask |= bit;
                        }
                    }
                }
                if set_mask != 0 {
                    modes.fetch_or(set_mask, Ordering::AcqRel);
                }
                if clear_mask != 0 {
                    modes.fetch_and(!clear_mask, Ordering::AcqRel);
                }
                i = j + 1;
                continue;
            }
        }
        i += 1;
    }
}

fn build_dec_mode_preamble(bits: u32) -> Vec<u8> {
    let mut out = Vec::new();
    if bits & DEC_MODE_ALT_SCREEN != 0 {
        out.extend_from_slice(b"\x1b[?1049h");
    }
    if bits & DEC_MODE_MOUSE_1000 != 0 {
        out.extend_from_slice(b"\x1b[?1000h");
    }
    if bits & DEC_MODE_MOUSE_1002 != 0 {
        out.extend_from_slice(b"\x1b[?1002h");
    }
    if bits & DEC_MODE_MOUSE_1003 != 0 {
        out.extend_from_slice(b"\x1b[?1003h");
    }
    if bits & DEC_MODE_SGR_MOUSE != 0 {
        out.extend_from_slice(b"\x1b[?1006h");
    }
    if bits & DEC_MODE_BRACKETED_PASTE != 0 {
        out.extend_from_slice(b"\x1b[?2004h");
    }
    out
}

static NEXT_PTY_SEQ: AtomicU64 = AtomicU64::new(1);

pub fn socket_path(hive_home: &Path) -> PathBuf {
    hive_home.join("pty-host.sock")
}

pub fn pid_path(hive_home: &Path) -> PathBuf {
    hive_home.join("pty-host.pid")
}

pub fn registry_path(hive_home: &Path) -> PathBuf {
    hive_home.join("pty-registry.json")
}

pub fn viewports_path(hive_home: &Path) -> PathBuf {
    hive_home.join("pty-viewports.json")
}

fn host_binary_path(hive_home: &Path) -> PathBuf {
    hive_home.join("bin").join("hive-pty-host")
}

pub fn agent_logical_key(session_id: &str, member_name: &str) -> String {
    format!("agent:{}:{}", session_id.trim(), member_name.trim())
}

pub fn standalone_logical_key(session_id: &str, driver: &str, slot_key: &str) -> String {
    let clean_slot: String = slot_key
        .trim()
        .chars()
        .map(|c| {
            if c.is_ascii_alphanumeric() || c == '-' || c == '_' {
                c.to_ascii_lowercase()
            } else {
                '_'
            }
        })
        .collect();
    let slot = if clean_slot.is_empty() {
        "default".to_string()
    } else {
        clean_slot
    };
    format!(
        "standalone:{}:{}:{}",
        session_id.trim(),
        driver.trim().to_ascii_lowercase(),
        slot
    )
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq, Default)]
pub struct SharedPtyRegistryEntry {
    pub logical_key: String,
    pub pty_id: String,
    #[serde(default)]
    pub session_id: String,
    #[serde(default)]
    pub member_name: String,
    #[serde(default)]
    pub driver: String,
    #[serde(default)]
    pub title: String,
    #[serde(default)]
    pub work_dir: String,
    #[serde(default)]
    pub child_pid: u32,
    #[serde(default)]
    pub updated_at: i64,
}

#[derive(Debug, Serialize, Deserialize, Default)]
struct SharedPtyRegistryFile {
    #[serde(default = "default_registry_version")]
    version: u32,
    #[serde(default)]
    entries: Vec<SharedPtyRegistryEntry>,
}

fn default_registry_version() -> u32 {
    1
}

fn write_registry_locked(hive_home: &Path, entries: &[SharedPtyRegistryEntry]) {
    let _ = std::fs::create_dir_all(hive_home);
    let path = registry_path(hive_home);
    let payload = SharedPtyRegistryFile {
        version: 1,
        entries: entries.to_vec(),
    };
    let Ok(bytes) = serde_json::to_vec_pretty(&payload) else {
        return;
    };
    let nanos = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_nanos())
        .unwrap_or(0);
    let tmp = hive_home.join(format!(
        ".pty-registry.{}.{}.tmp",
        std::process::id(),
        nanos
    ));
    if std::fs::write(&tmp, bytes).is_ok() {
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            let _ = std::fs::set_permissions(&tmp, std::fs::Permissions::from_mode(0o600));
        }
        let _ = std::fs::rename(&tmp, &path);
    }
}

fn read_registry_raw_locked(hive_home: &Path) -> Vec<SharedPtyRegistryEntry> {
    let path = registry_path(hive_home);
    let Ok(raw) = std::fs::read(&path) else {
        return Vec::new();
    };
    if let Ok(parsed) = serde_json::from_slice::<SharedPtyRegistryFile>(&raw) {
        return parsed.entries;
    }
    if let Ok(list) = serde_json::from_slice::<Vec<SharedPtyRegistryEntry>>(&raw) {
        return list;
    }
    Vec::new()
}

pub fn load_live_registry(hive_home: &Path) -> Vec<SharedPtyRegistryEntry> {
    let _guard = REGISTRY_FILE_LOCK.lock();
    let raw = read_registry_raw_locked(hive_home);
    if raw.is_empty() {
        return raw;
    }
    let orig_len = raw.len();
    let live: Vec<SharedPtyRegistryEntry> = raw
        .into_iter()
        .filter(|e| !e.pty_id.trim().is_empty() && (e.child_pid == 0 || is_pid_alive(e.child_pid)))
        .collect();
    if live.len() != orig_len {
        write_registry_locked(hive_home, &live);
    }
    live
}

pub fn upsert_registry_entry(hive_home: &Path, mut entry: SharedPtyRegistryEntry) {
    if entry.pty_id.trim().is_empty() || entry.logical_key.trim().is_empty() {
        return;
    }
    if entry.updated_at <= 0 {
        entry.updated_at = now_unix_secs();
    }
    let _guard = REGISTRY_FILE_LOCK.lock();
    let mut entries: Vec<SharedPtyRegistryEntry> = read_registry_raw_locked(hive_home)
        .into_iter()
        .filter(|e| {
            !e.pty_id.trim().is_empty()
                && (e.child_pid == 0 || is_pid_alive(e.child_pid))
                && e.pty_id != entry.pty_id
                && e.logical_key != entry.logical_key
        })
        .collect();
    entries.push(entry);
    write_registry_locked(hive_home, &entries);
}

pub fn remove_registry_by_pty_id(hive_home: &Path, pty_id: &str) {
    if pty_id.trim().is_empty() {
        return;
    }
    {
        let _guard = REGISTRY_FILE_LOCK.lock();
        let mut entries = read_registry_raw_locked(hive_home);
        let before = entries.len();
        entries.retain(|e| e.pty_id != pty_id);
        if entries.len() != before {
            write_registry_locked(hive_home, &entries);
        }
    }
    remove_viewport_by_pty_id(hive_home, pty_id);
}

pub fn clear_registry(hive_home: &Path) {
    {
        let _guard = REGISTRY_FILE_LOCK.lock();
        write_registry_locked(hive_home, &[]);
    }
    clear_viewports(hive_home);
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq, Default)]
pub struct SharedPtyClientViewport {
    pub client_id: String,
    #[serde(default)]
    pub pid: u32,
    pub cols: u16,
    pub rows: u16,
    #[serde(default)]
    pub focused: bool,
    #[serde(default)]
    pub window_active: bool,
    #[serde(default)]
    pub inactive: bool,
    #[serde(default)]
    pub updated_at_ms: i64,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq, Default)]
pub struct SharedPtyViewportRecord {
    #[serde(default)]
    pub pty_cols: u16,
    #[serde(default)]
    pub pty_rows: u16,
    #[serde(default)]
    pub owner_client_id: String,
    #[serde(default)]
    pub owner_resize_ms: i64,
    #[serde(default)]
    pub clients: Vec<SharedPtyClientViewport>,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq, Default)]
struct SharedPtyViewportFile {
    #[serde(default = "default_registry_version")]
    version: u32,
    #[serde(default)]
    ptys: HashMap<String, SharedPtyViewportRecord>,
}

#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct SharedPtyViewportSnapshot {
    pub eff_cols: u16,
    pub eff_rows: u16,
    pub recorded_pty_cols: u16,
    pub recorded_pty_rows: u16,
    pub owner_client_id: String,
    pub owner_resize_ms: i64,
    pub is_owner: bool,
    pub any_desktop_window_active: bool,
    pub peer_count: usize,
    pub has_focused_peer: bool,
}

fn read_viewports_raw_locked(hive_home: &Path) -> SharedPtyViewportFile {
    let path = viewports_path(hive_home);
    let Ok(raw) = std::fs::read(&path) else {
        return SharedPtyViewportFile {
            version: 1,
            ptys: HashMap::new(),
        };
    };
    serde_json::from_slice::<SharedPtyViewportFile>(&raw).unwrap_or_else(|_| {
        SharedPtyViewportFile {
            version: 1,
            ptys: HashMap::new(),
        }
    })
}

fn write_viewports_locked(hive_home: &Path, data: &SharedPtyViewportFile) {
    let _ = std::fs::create_dir_all(hive_home);
    let path = viewports_path(hive_home);
    let Ok(bytes) = serde_json::to_vec_pretty(data) else {
        return;
    };
    let nanos = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_nanos())
        .unwrap_or(0);
    let tmp = hive_home.join(format!(
        ".pty-viewports.{}.{}.tmp",
        std::process::id(),
        nanos
    ));
    if std::fs::write(&tmp, bytes).is_ok() {
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            let _ = std::fs::set_permissions(&tmp, std::fs::Permissions::from_mode(0o600));
        }
        let _ = std::fs::rename(&tmp, &path);
    }
}

fn prune_dead_viewport_clients(file: &mut SharedPtyViewportFile) -> bool {
    let mut changed = false;
    let now_ms = now_unix_millis();
    for rec in file.ptys.values_mut() {
        let before = rec.clients.len();
        rec.clients.retain(|c| {
            !c.client_id.trim().is_empty()
                && c.cols >= 20
                && c.rows >= 6
                && (c.pid == 0 || is_pid_alive(c.pid))
        });
        if rec.clients.len() != before {
            changed = true;
            if let Some((owner_id, eff_c, eff_r)) = compute_effective_viewport_owner(rec) {
                rec.owner_client_id = owner_id;
                if rec.pty_cols != eff_c || rec.pty_rows != eff_r {
                    rec.pty_cols = eff_c;
                    rec.pty_rows = eff_r;
                    rec.owner_resize_ms = now_ms;
                }
            } else {
                rec.owner_client_id.clear();
            }
        }
    }
    changed
}

/// Computes the authoritative `(owner_client_id, eff_cols, eff_rows)` for a shared PTY using
/// Active-Owner Authority:
/// 1. Existing `owner_client_id` if still live and visible (`!inactive`);
/// 2. Focused active client (most recently updated);
/// 3. OS-foreground `window_active` client (most recently updated);
/// 4. Most recently updated active client.
/// Whichever app the user is actively interacting with or resizing owns the PTY geometry so TUI
/// CLIs (`agy` / `codex` / `claude`) wrap paragraphs and status bars across 100% of that window,
/// while passive peers mirror without resize flicker.
fn compute_effective_viewport_owner(rec: &SharedPtyViewportRecord) -> Option<(String, u16, u16)> {
    let valid: Vec<&SharedPtyClientViewport> = rec
        .clients
        .iter()
        .filter(|c| !c.client_id.trim().is_empty() && c.cols >= 20 && c.rows >= 6)
        .collect();
    if valid.is_empty() {
        return None;
    }
    let active: Vec<&SharedPtyClientViewport> =
        valid.iter().copied().filter(|c| !c.inactive).collect();
    let pool = if active.is_empty() { &valid } else { &active };

    let cur_owner = rec.owner_client_id.trim();
    if !cur_owner.is_empty() {
        if let Some(found) = pool.iter().find(|c| c.client_id == cur_owner) {
            return Some((found.client_id.clone(), found.cols, found.rows));
        }
    }
    if let Some(best) = pool
        .iter()
        .filter(|c| c.focused)
        .max_by_key(|c| c.updated_at_ms)
    {
        return Some((best.client_id.clone(), best.cols, best.rows));
    }
    if let Some(best) = pool
        .iter()
        .filter(|c| c.window_active)
        .max_by_key(|c| c.updated_at_ms)
    {
        return Some((best.client_id.clone(), best.cols, best.rows));
    }
    pool.iter()
        .max_by_key(|c| c.updated_at_ms)
        .map(|c| (c.client_id.clone(), c.cols, c.rows))
}

fn summarize_viewport_for_client(
    rec: &SharedPtyViewportRecord,
    client_id: &str,
    fallback_cols: u16,
    fallback_rows: u16,
    recorded_before: (u16, u16),
) -> SharedPtyViewportSnapshot {
    let mut peer_count = 0usize;
    let mut has_focused_peer = false;
    let mut any_desktop_window_active = false;
    for c in &rec.clients {
        if !c.inactive && c.client_id.starts_with("desktop:") && c.window_active {
            any_desktop_window_active = true;
        }
        if c.client_id == client_id || c.inactive {
            continue;
        }
        peer_count += 1;
        if c.focused {
            has_focused_peer = true;
        }
    }
    let (owner_client_id, eff_cols, eff_rows) = compute_effective_viewport_owner(rec)
        .unwrap_or_else(|| (client_id.to_string(), fallback_cols, fallback_rows));
    let is_owner = owner_client_id.is_empty() || owner_client_id == client_id;
    SharedPtyViewportSnapshot {
        eff_cols,
        eff_rows,
        recorded_pty_cols: recorded_before.0,
        recorded_pty_rows: recorded_before.1,
        owner_client_id,
        owner_resize_ms: rec.owner_resize_ms,
        is_owner,
        any_desktop_window_active,
        peer_count,
        has_focused_peer,
    }
}

/// Returns the last recorded PTY `(cols, rows)` for `pty_id` from `~/.hive/pty-viewports.json`
/// so attaching clients replay historical ANSI bytes at the exact geometry they were produced in.
pub fn read_recorded_pty_size(hive_home: &Path, pty_id: &str) -> Option<(usize, usize)> {
    let pid = pty_id.trim();
    if pid.is_empty() {
        return None;
    }
    let _guard = VIEWPORTS_FILE_LOCK.lock();
    let mut file = read_viewports_raw_locked(hive_home);
    if prune_dead_viewport_clients(&mut file) {
        write_viewports_locked(hive_home, &file);
    }
    let rec = file.ptys.get(pid)?;
    if rec.pty_cols >= 20 && rec.pty_rows >= 6 {
        return Some((rec.pty_cols as usize, rec.pty_rows as usize));
    }
    compute_effective_viewport_owner(rec).map(|(_, c, r)| (c as usize, r as usize))
}

/// Synchronizes a live attached client's physical viewport into `~/.hive/pty-viewports.json`
/// and computes the authoritative Active-Owner `(eff_cols, eff_rows)` and `owner_resize_ms`.
/// Callers MUST invoke this BEFORE sending `FRAME_RESIZE` so passive peers observe the updated
/// `owner_resize_ms` before any `SIGWINCH` redraw bytes arrive.
#[allow(clippy::too_many_arguments)]
pub fn sync_client_viewport(
    hive_home: &Path,
    pty_id: &str,
    client_id: &str,
    pid: u32,
    phys_cols: usize,
    phys_rows: usize,
    claim_owner: Option<bool>,
    window_active: Option<bool>,
    inactive: bool,
) -> SharedPtyViewportSnapshot {
    let cols_u16 = phys_cols.clamp(20, 400) as u16;
    let rows_u16 = phys_rows.clamp(6, 200) as u16;
    let clean_pty = pty_id.trim();
    let clean_client = client_id.trim();
    if clean_pty.is_empty() || clean_client.is_empty() {
        return SharedPtyViewportSnapshot {
            eff_cols: cols_u16,
            eff_rows: rows_u16,
            owner_client_id: clean_client.to_string(),
            is_owner: true,
            ..SharedPtyViewportSnapshot::default()
        };
    }

    let _guard = VIEWPORTS_FILE_LOCK.lock();
    let mut file = read_viewports_raw_locked(hive_home);
    let mut changed = prune_dead_viewport_clients(&mut file);
    let now_ms = now_unix_millis();

    let rec = file.ptys.entry(clean_pty.to_string()).or_default();
    let recorded_before = (rec.pty_cols, rec.pty_rows);

    if claim_owner == Some(true) && !inactive {
        if rec.owner_client_id != clean_client {
            rec.owner_client_id = clean_client.to_string();
            changed = true;
        }
        for other in &mut rec.clients {
            if other.client_id != clean_client && other.focused {
                other.focused = false;
                changed = true;
            }
        }
    } else if inactive && rec.owner_client_id == clean_client {
        rec.owner_client_id.clear();
        changed = true;
    }

    if let Some(existing) = rec.clients.iter_mut().find(|c| c.client_id == clean_client) {
        let next_focused = if inactive {
            false
        } else if claim_owner == Some(true) {
            true
        } else if claim_owner == Some(false) {
            false
        } else {
            existing.focused
        };
        let next_win_active = if inactive {
            false
        } else {
            window_active.unwrap_or(existing.window_active)
        };
        if existing.pid != pid
            || existing.cols != cols_u16
            || existing.rows != rows_u16
            || existing.focused != next_focused
            || existing.window_active != next_win_active
            || existing.inactive != inactive
        {
            existing.pid = pid;
            existing.cols = cols_u16;
            existing.rows = rows_u16;
            existing.focused = next_focused;
            existing.window_active = next_win_active;
            existing.inactive = inactive;
            existing.updated_at_ms = now_ms;
            changed = true;
        }
    } else {
        rec.clients.push(SharedPtyClientViewport {
            client_id: clean_client.to_string(),
            pid,
            cols: cols_u16,
            rows: rows_u16,
            focused: !inactive && claim_owner == Some(true),
            window_active: !inactive && window_active.unwrap_or(false),
            inactive,
            updated_at_ms: now_ms,
        });
        changed = true;
    }

    if let Some((eff_owner, eff_c, eff_r)) = compute_effective_viewport_owner(rec) {
        if rec.owner_client_id != eff_owner {
            rec.owner_client_id = eff_owner;
            changed = true;
        }
        if rec.pty_cols != eff_c || rec.pty_rows != eff_r {
            rec.pty_cols = eff_c;
            rec.pty_rows = eff_r;
            rec.owner_resize_ms = now_ms;
            changed = true;
        }
    }

    let snap =
        summarize_viewport_for_client(rec, clean_client, cols_u16, rows_u16, recorded_before);
    if changed {
        write_viewports_locked(hive_home, &file);
    }
    snap
}

/// Inspects current peer viewport constraints for `pty_id` (pruning any dead peer PIDs) without
/// rewriting the file unless stale dead peers were cleaned up.
pub fn inspect_client_viewport(
    hive_home: &Path,
    pty_id: &str,
    client_id: &str,
    local_cols: usize,
    local_rows: usize,
) -> SharedPtyViewportSnapshot {
    let cols_u16 = local_cols.clamp(20, 400) as u16;
    let rows_u16 = local_rows.clamp(6, 200) as u16;
    let clean_pty = pty_id.trim();
    if clean_pty.is_empty() {
        return SharedPtyViewportSnapshot {
            eff_cols: cols_u16,
            eff_rows: rows_u16,
            owner_client_id: client_id.trim().to_string(),
            is_owner: true,
            ..SharedPtyViewportSnapshot::default()
        };
    }
    let _guard = VIEWPORTS_FILE_LOCK.lock();
    let mut file = read_viewports_raw_locked(hive_home);
    let pruned = prune_dead_viewport_clients(&mut file);
    let snap = if let Some(rec) = file.ptys.get(clean_pty) {
        summarize_viewport_for_client(
            rec,
            client_id.trim(),
            cols_u16,
            rows_u16,
            (rec.pty_cols, rec.pty_rows),
        )
    } else {
        SharedPtyViewportSnapshot {
            eff_cols: cols_u16,
            eff_rows: rows_u16,
            owner_client_id: client_id.trim().to_string(),
            is_owner: true,
            ..SharedPtyViewportSnapshot::default()
        }
    };
    if pruned {
        write_viewports_locked(hive_home, &file);
    }
    snap
}

/// Removes a detaching/exiting client from `~/.hive/pty-viewports.json` and recomputes
/// `owner_client_id` / `pty_cols` / `pty_rows` for any remaining clients.
pub fn unregister_client_viewport(hive_home: &Path, pty_id: &str, client_id: &str) {
    let clean_pty = pty_id.trim();
    let clean_client = client_id.trim();
    if clean_pty.is_empty() || clean_client.is_empty() {
        return;
    }
    let _guard = VIEWPORTS_FILE_LOCK.lock();
    let mut file = read_viewports_raw_locked(hive_home);
    let mut changed = prune_dead_viewport_clients(&mut file);
    let now_ms = now_unix_millis();
    if let Some(rec) = file.ptys.get_mut(clean_pty) {
        let before = rec.clients.len();
        rec.clients.retain(|c| c.client_id != clean_client);
        if rec.clients.len() != before {
            changed = true;
            if rec.owner_client_id == clean_client {
                rec.owner_client_id.clear();
            }
            if let Some((eff_owner, eff_c, eff_r)) = compute_effective_viewport_owner(rec) {
                rec.owner_client_id = eff_owner;
                if rec.pty_cols != eff_c || rec.pty_rows != eff_r {
                    rec.pty_cols = eff_c;
                    rec.pty_rows = eff_r;
                    rec.owner_resize_ms = now_ms;
                }
            }
        }
    }
    if changed {
        write_viewports_locked(hive_home, &file);
    }
}

pub fn remove_viewport_by_pty_id(hive_home: &Path, pty_id: &str) {
    let clean_pty = pty_id.trim();
    if clean_pty.is_empty() {
        return;
    }
    let _guard = VIEWPORTS_FILE_LOCK.lock();
    let mut file = read_viewports_raw_locked(hive_home);
    if file.ptys.remove(clean_pty).is_some() {
        write_viewports_locked(hive_home, &file);
    }
}

pub fn clear_viewports(hive_home: &Path) {
    let _guard = VIEWPORTS_FILE_LOCK.lock();
    write_viewports_locked(
        hive_home,
        &SharedPtyViewportFile {
            version: 1,
            ptys: HashMap::new(),
        },
    );
}

#[derive(Debug, Serialize, Deserialize)]
#[serde(tag = "op", rename_all = "snake_case")]
enum HostRequest {
    Ping,
    Spawn {
        title: String,
        work_dir: String,
        argv: Vec<String>,
        env: Vec<(String, String)>,
        cols: u16,
        rows: u16,
    },
    SpawnOrAttach {
        logical_key: String,
        #[serde(default)]
        session_id: String,
        #[serde(default)]
        member_name: String,
        #[serde(default)]
        driver: String,
        title: String,
        work_dir: String,
        argv: Vec<String>,
        env: Vec<(String, String)>,
        cols: u16,
        rows: u16,
    },
    Attach {
        pty_id: String,
        cols: u16,
        rows: u16,
    },
    List,
    Kill {
        pty_id: String,
    },
    KillAll,
}

#[derive(Debug, Serialize, Deserialize, Default)]
struct HostResponse {
    ok: bool,
    #[serde(default)]
    error: String,
    #[serde(default)]
    protocol_version: u32,
    #[serde(default)]
    pty_id: String,
    #[serde(default)]
    logical_key: String,
    #[serde(default)]
    child_pid: u32,
    #[serde(default)]
    alive: bool,
    #[serde(default)]
    attached_existing: bool,
    #[serde(default)]
    cols: u16,
    #[serde(default)]
    rows: u16,
    #[serde(default)]
    replay_len: usize,
    #[serde(default)]
    count: usize,
    #[serde(default)]
    entries: Vec<SharedPtyRegistryEntry>,
}

pub struct HostedPtyConnection {
    pub pty_id: String,
    pub logical_key: String,
    pub child_pid: u32,
    pub alive: bool,
    pub attached_existing: bool,
    pub pty_cols: u16,
    pub pty_rows: u16,
    pub replay_bytes: Vec<u8>,
    pub reader_stream: UnixStream,
    pub writer_stream: UnixStream,
}

struct HostedPty {
    pty_id: String,
    logical_key: String,
    session_id: String,
    member_name: String,
    driver: String,
    title: String,
    work_dir: String,
    child_pid: u32,
    master: Mutex<Option<Box<dyn MasterPty + Send>>>,
    writer: Mutex<Option<Box<dyn Write + Send>>>,
    child: Mutex<Option<Box<dyn portable_pty::Child + Send + Sync>>>,
    ring_buf: Mutex<VecDeque<u8>>,
    subscribers: Mutex<Vec<(u64, UnixStream)>>,
    subscriber_sizes: Mutex<HashMap<u64, (u16, u16)>>,
    active_sub_id: AtomicU64,
    alive: AtomicBool,
    dec_modes: AtomicU32,
    cols: AtomicU16,
    rows: AtomicU16,
    updated_at: AtomicU64,
}

impl HostedPty {
    fn to_registry_entry(&self) -> SharedPtyRegistryEntry {
        SharedPtyRegistryEntry {
            logical_key: self.logical_key.clone(),
            pty_id: self.pty_id.clone(),
            session_id: self.session_id.clone(),
            member_name: self.member_name.clone(),
            driver: self.driver.clone(),
            title: self.title.clone(),
            work_dir: self.work_dir.clone(),
            child_pid: self.child_pid,
            updated_at: self.updated_at.load(Ordering::Relaxed) as i64,
        }
    }

    fn kill_and_close(&self) {
        self.alive.store(false, Ordering::Release);
        let _ = self.writer.lock().take();
        let _ = self.master.lock().take();
        if let Some(mut child) = self.child.lock().take() {
            let _ = child.kill();
            let _ = child.wait();
        }
        let subs = std::mem::take(&mut *self.subscribers.lock());
        self.subscriber_sizes.lock().clear();
        for (_, mut s) in subs {
            let _ = write_frame(&mut s, FRAME_EXITED, &[]);
            let _ = s.shutdown(std::net::Shutdown::Both);
        }
    }

    fn apply_resize_now(&self, cols: u16, rows: u16, nudge_if_same: bool) {
        let cols = cols.clamp(20, 400);
        let rows = rows.clamp(6, 200);
        let prev_cols = self.cols.swap(cols, Ordering::AcqRel);
        let prev_rows = self.rows.swap(rows, Ordering::AcqRel);
        if prev_cols == cols && prev_rows == rows {
            if nudge_if_same && self.alive.load(Ordering::Acquire) {
                send_sigwinch_to_pid(self.child_pid);
            }
            return;
        }
        if let Some(master) = self.master.lock().as_ref() {
            let _ = master.resize(PtySize {
                rows,
                cols,
                pixel_width: 0,
                pixel_height: 0,
            });
        }
    }

    /// Implements Active-Owner Authority for v2 `hive-pty-host`: tracks every subscriber's size
    /// and applies `master.resize` for the active/claiming subscriber (or sole subscriber) so the
    /// active app always gets 100% full-width TUI formatting without being clamped by background
    /// peers.
    fn resize_from_subscriber(&self, sub_id: u64, cols: u16, rows: u16, claim_focus: bool) {
        let cols = cols.clamp(20, 400);
        let rows = rows.clamp(6, 200);
        self.subscriber_sizes.lock().insert(sub_id, (cols, rows));
        let active = self.active_sub_id.load(Ordering::Acquire);
        let sub_count = self.subscribers.lock().len();
        if claim_focus || active == 0 || active == sub_id || sub_count <= 1 {
            self.active_sub_id.store(sub_id, Ordering::Release);
            self.apply_resize_now(cols, rows, false);
        }
    }

    fn write_stdin_from_subscriber(&self, sub_id: u64, bytes: &[u8]) {
        if bytes.is_empty() || !self.alive.load(Ordering::Acquire) {
            return;
        }
        self.active_sub_id.store(sub_id, Ordering::Release);
        self.updated_at
            .store(now_unix_secs().max(0) as u64, Ordering::Relaxed);
        if let Some(writer) = self.writer.lock().as_mut() {
            let _ = writer.write_all(bytes);
            let _ = writer.flush();
        }
    }

    fn remove_subscriber(&self, sub_id: u64) {
        let remaining_next: Option<u64> = {
            let mut subs = self.subscribers.lock();
            subs.retain(|(id, _)| *id != sub_id);
            subs.last().map(|(id, _)| *id)
        };
        self.subscriber_sizes.lock().remove(&sub_id);
        if self.active_sub_id.load(Ordering::Acquire) == sub_id {
            if let Some(next_id) = remaining_next {
                self.active_sub_id.store(next_id, Ordering::Release);
                if let Some(&(cols, rows)) = self.subscriber_sizes.lock().get(&next_id) {
                    self.apply_resize_now(cols, rows, false);
                }
            } else {
                self.active_sub_id.store(0, Ordering::Release);
            }
        }
    }
}

struct HostState {
    hive_home: PathBuf,
    entries: Mutex<HashMap<String, Arc<HostedPty>>>,
    key_index: Mutex<HashMap<String, String>>,
    next_sub_id: AtomicU64,
    shutdown: AtomicBool,
}

impl HostState {
    fn new(hive_home: PathBuf) -> Self {
        Self {
            hive_home,
            entries: Mutex::new(HashMap::new()),
            key_index: Mutex::new(HashMap::new()),
            next_sub_id: AtomicU64::new(1),
            shutdown: AtomicBool::new(false),
        }
    }

    fn remove_entry_indexes(&self, pty_id: &str, logical_key: &str) {
        self.entries.lock().remove(pty_id);
        if !logical_key.is_empty() {
            let mut kidx = self.key_index.lock();
            if kidx.get(logical_key).map(String::as_str) == Some(pty_id) {
                kidx.remove(logical_key);
            }
        }
        remove_registry_by_pty_id(&self.hive_home, pty_id);
    }
}

fn write_frame<W: Write>(w: &mut W, tag: u8, payload: &[u8]) -> std::io::Result<()> {
    let mut header = [0u8; 5];
    header[0] = tag;
    header[1..5].copy_from_slice(&(payload.len() as u32).to_le_bytes());
    w.write_all(&header)?;
    if !payload.is_empty() {
        w.write_all(payload)?;
    }
    w.flush()
}

pub fn read_frame<R: Read>(r: &mut R) -> std::io::Result<Option<(u8, Vec<u8>)>> {
    let mut header = [0u8; 5];
    match r.read_exact(&mut header) {
        Ok(()) => {}
        Err(e) if e.kind() == std::io::ErrorKind::UnexpectedEof => return Ok(None),
        Err(e) => return Err(e),
    }
    let tag = header[0];
    let len = u32::from_le_bytes([header[1], header[2], header[3], header[4]]) as usize;
    if len > 16 * 1024 * 1024 {
        return Err(std::io::Error::new(
            std::io::ErrorKind::InvalidData,
            "frame too large",
        ));
    }
    let mut payload = vec![0u8; len];
    if len > 0 {
        r.read_exact(&mut payload)?;
    }
    Ok(Some((tag, payload)))
}

pub fn send_stdin_frame(w: &mut UnixStream, data: &[u8]) -> std::io::Result<()> {
    write_frame(w, FRAME_STDIN, data)
}

pub fn send_resize_frame(w: &mut UnixStream, cols: u16, rows: u16) -> std::io::Result<()> {
    let mut payload = [0u8; 4];
    payload[0..2].copy_from_slice(&cols.to_le_bytes());
    payload[2..4].copy_from_slice(&rows.to_le_bytes());
    write_frame(w, FRAME_RESIZE, &payload)
}

pub fn send_focus_frame(w: &mut UnixStream, cols: u16, rows: u16) -> std::io::Result<()> {
    let mut payload = [0u8; 4];
    payload[0..2].copy_from_slice(&cols.to_le_bytes());
    payload[2..4].copy_from_slice(&rows.to_le_bytes());
    write_frame(w, FRAME_FOCUS, &payload)
}

pub fn send_kill_frame(w: &mut UnixStream) -> std::io::Result<()> {
    write_frame(w, FRAME_KILL, &[])
}

pub fn is_stdout_frame(tag: u8) -> bool {
    tag == FRAME_STDOUT
}

pub fn is_exited_frame(tag: u8) -> bool {
    tag == FRAME_EXITED
}

fn send_json_line(stream: &mut UnixStream, resp: &HostResponse) -> std::io::Result<()> {
    let mut s = serde_json::to_string(resp).unwrap_or_else(|_| "{\"ok\":false}".to_string());
    s.push('\n');
    stream.write_all(s.as_bytes())?;
    stream.flush()
}

struct SpawnMeta {
    logical_key: String,
    session_id: String,
    member_name: String,
    driver: String,
    title: String,
}

fn spawn_hosted_entry(
    state: &Arc<HostState>,
    meta: SpawnMeta,
    work_dir: &str,
    argv: &[String],
    extra_env: &[(String, String)],
    cols: u16,
    rows: u16,
) -> Result<Arc<HostedPty>> {
    if argv.is_empty() {
        return Err(anyhow!("empty argv"));
    }
    let cols = cols.clamp(20, 400);
    let rows = rows.clamp(6, 200);

    let pty_system = native_pty_system();
    let pair = pty_system
        .openpty(PtySize {
            rows,
            cols,
            pixel_width: 0,
            pixel_height: 0,
        })
        .context("openpty failed")?;

    let mut cmd = CommandBuilder::new(&argv[0]);
    for arg in &argv[1..] {
        cmd.arg(arg);
    }
    if !work_dir.trim().is_empty() && Path::new(work_dir).is_dir() {
        cmd.cwd(work_dir);
    }
    cmd.env("TERM", "xterm-256color");
    cmd.env("COLORTERM", "truecolor");
    cmd.env("LANG", "en_US.UTF-8");
    cmd.env("LC_CTYPE", "UTF-8");

    let mut path_parts: Vec<String> = crate::agent_catalog::resolve_enriched_process_path()
        .split(':')
        .filter(|s| !s.is_empty())
        .map(|s| s.to_string())
        .collect();
    for p in collect_all_cli_search_dirs() {
        let s = p.to_string_lossy().to_string();
        if !s.is_empty() && !path_parts.iter().any(|existing| existing == &s) {
            path_parts.push(s);
        }
    }
    if let Ok(existing_path) = std::env::var("PATH") {
        for part in existing_path.split(':') {
            if !part.is_empty() && !path_parts.iter().any(|p| p == part) {
                path_parts.push(part.to_string());
            }
        }
    }
    cmd.env("PATH", path_parts.join(":"));

    for (k, v) in extra_env {
        if !k.trim().is_empty() {
            if v.is_empty() && crate::network_proxy::is_proxy_env_key(k) {
                cmd.env_remove(k);
            } else {
                cmd.env(k, v);
            }
        }
    }

    let child = pair
        .slave
        .spawn_command(cmd)
        .with_context(|| format!("spawn hosted PTY failed: {}", argv[0]))?;
    let child_pid = child.process_id().unwrap_or(0);
    drop(pair.slave);

    let reader = pair.master.try_clone_reader().context("clone PTY reader")?;
    let writer = pair.master.take_writer().context("take PTY writer")?;

    let ms = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_millis())
        .unwrap_or(0);
    let seq = NEXT_PTY_SEQ.fetch_add(1, Ordering::Relaxed);
    let pty_id = format!("pty_{ms}_{seq}");

    let entry = Arc::new(HostedPty {
        pty_id: pty_id.clone(),
        logical_key: meta.logical_key.clone(),
        session_id: meta.session_id,
        member_name: meta.member_name,
        driver: meta.driver,
        title: meta.title,
        work_dir: work_dir.to_string(),
        child_pid,
        master: Mutex::new(Some(pair.master)),
        writer: Mutex::new(Some(writer)),
        child: Mutex::new(Some(child)),
        ring_buf: Mutex::new(VecDeque::with_capacity(64 * 1024)),
        subscribers: Mutex::new(Vec::new()),
        subscriber_sizes: Mutex::new(HashMap::new()),
        active_sub_id: AtomicU64::new(0),
        alive: AtomicBool::new(true),
        dec_modes: AtomicU32::new(0),
        cols: AtomicU16::new(cols),
        rows: AtomicU16::new(rows),
        updated_at: AtomicU64::new(now_unix_secs().max(0) as u64),
    });

    state.entries.lock().insert(pty_id.clone(), entry.clone());
    if !meta.logical_key.is_empty() {
        state
            .key_index
            .lock()
            .insert(meta.logical_key.clone(), pty_id.clone());
        upsert_registry_entry(&state.hive_home, entry.to_registry_entry());
    }

    let entry_bg = entry.clone();
    let state_bg = state.clone();
    std::thread::spawn(move || {
        let mut reader = reader;
        let mut buf = [0u8; 8192];
        loop {
            match reader.read(&mut buf) {
                Ok(0) => break,
                Ok(n) => {
                    let chunk = &buf[..n];
                    scan_dec_private_modes(chunk, &entry_bg.dec_modes);
                    {
                        let mut ring = entry_bg.ring_buf.lock();
                        if chunk.len() >= REPLAY_RING_CAPACITY {
                            ring.clear();
                            ring.extend(&chunk[chunk.len() - REPLAY_RING_CAPACITY..]);
                        } else {
                            let overflow =
                                (ring.len() + chunk.len()).saturating_sub(REPLAY_RING_CAPACITY);
                            if overflow > 0 {
                                ring.drain(..overflow);
                            }
                            ring.extend(chunk.iter().copied());
                        }
                    }
                    entry_bg
                        .updated_at
                        .store(now_unix_secs().max(0) as u64, Ordering::Relaxed);
                    let mut subs = entry_bg.subscribers.lock();
                    subs.retain_mut(|(_, stream)| write_frame(stream, FRAME_STDOUT, chunk).is_ok());
                }
                Err(_) => break,
            }
        }
        entry_bg.alive.store(false, Ordering::Release);
        // Reap exited child process immediately to prevent `<defunct>` zombie processes.
        if let Some(mut child) = entry_bg.child.lock().take() {
            let _ = child.wait();
        }
        let mut subs = entry_bg.subscribers.lock();
        subs.retain_mut(|(_, stream)| write_frame(stream, FRAME_EXITED, &[]).is_ok());
        drop(subs);
        state_bg.remove_entry_indexes(&entry_bg.pty_id, &entry_bg.logical_key);
    });

    Ok(entry)
}

fn pump_client_control_frames(
    state: &Arc<HostState>,
    entry: &Arc<HostedPty>,
    sub_id: u64,
    reader: &mut BufReader<UnixStream>,
) {
    loop {
        match read_frame(reader) {
            Ok(Some((FRAME_STDIN, payload))) => {
                entry.write_stdin_from_subscriber(sub_id, &payload);
            }
            Ok(Some((FRAME_RESIZE, payload))) => {
                if payload.len() >= 4 {
                    let cols = u16::from_le_bytes([payload[0], payload[1]]);
                    let rows = u16::from_le_bytes([payload[2], payload[3]]);
                    entry.resize_from_subscriber(sub_id, cols, rows, false);
                }
            }
            Ok(Some((FRAME_FOCUS, payload))) => {
                if payload.len() >= 4 {
                    let cols = u16::from_le_bytes([payload[0], payload[1]]);
                    let rows = u16::from_le_bytes([payload[2], payload[3]]);
                    entry.resize_from_subscriber(sub_id, cols, rows, true);
                } else {
                    entry.active_sub_id.store(sub_id, Ordering::Release);
                }
            }
            Ok(Some((FRAME_KILL, _))) => {
                state.remove_entry_indexes(&entry.pty_id, &entry.logical_key);
                entry.kill_and_close();
                return;
            }
            Ok(Some(_)) => {}
            Ok(None) | Err(_) => {
                // Client disconnected (GUI exited, hot-restarting, or terminal detached):
                // detach subscriber ONLY, keep the hosted PTY process alive!
                entry.remove_subscriber(sub_id);
                return;
            }
        }
    }
}

fn attach_subscriber_to_entry(
    state: &Arc<HostState>,
    entry: Arc<HostedPty>,
    cols: u16,
    rows: u16,
    attached_existing: bool,
    write_stream: &mut UnixStream,
    reader: &mut BufReader<UnixStream>,
) {
    let sub_id = state.next_sub_id.fetch_add(1, Ordering::Relaxed);
    let Ok(sub_stream) = write_stream.try_clone() else {
        return;
    };
    let alive = entry.alive.load(Ordering::Acquire);
    let replay: Vec<u8> = {
        let ring = entry.ring_buf.lock();
        let mut subs = entry.subscribers.lock();
        let preamble = if attached_existing {
            build_dec_mode_preamble(entry.dec_modes.load(Ordering::Acquire))
        } else {
            Vec::new()
        };
        let mut snap = Vec::with_capacity(preamble.len() + ring.len());
        snap.extend_from_slice(&preamble);
        snap.extend(ring.iter().copied());
        if alive {
            subs.push((sub_id, sub_stream));
        }
        snap
    };
    let prev_cols = entry.cols.load(Ordering::Acquire);
    let prev_rows = entry.rows.load(Ordering::Acquire);
    let resp = HostResponse {
        ok: true,
        error: String::new(),
        protocol_version: PROTOCOL_VERSION_V2,
        pty_id: entry.pty_id.clone(),
        logical_key: entry.logical_key.clone(),
        child_pid: entry.child_pid,
        alive,
        attached_existing,
        cols: prev_cols,
        rows: prev_rows,
        replay_len: replay.len(),
        count: 0,
        entries: Vec::new(),
    };
    if send_json_line(write_stream, &resp).is_err() {
        entry.remove_subscriber(sub_id);
        return;
    }
    if !replay.is_empty() && write_stream.write_all(&replay).is_err() {
        entry.remove_subscriber(sub_id);
        return;
    }
    let _ = write_stream.flush();
    if alive {
        let claim_on_attach = !attached_existing || entry.active_sub_id.load(Ordering::Acquire) == 0;
        entry.resize_from_subscriber(sub_id, cols, rows, claim_on_attach);
        pump_client_control_frames(state, &entry, sub_id, reader);
    } else {
        state.remove_entry_indexes(&entry.pty_id, &entry.logical_key);
    }
}

fn handle_client_connection(state: Arc<HostState>, stream: UnixStream) {
    let Ok(mut write_stream) = stream.try_clone() else {
        return;
    };
    let mut reader = BufReader::new(stream);
    let mut line = String::new();
    if reader.read_line(&mut line).is_err() || line.trim().is_empty() {
        return;
    }

    let req: HostRequest = match serde_json::from_str(line.trim()) {
        Ok(r) => r,
        Err(e) => {
            let _ = send_json_line(
                &mut write_stream,
                &HostResponse {
                    ok: false,
                    error: format!("invalid request: {e}"),
                    protocol_version: PROTOCOL_VERSION_V2,
                    ..HostResponse::default()
                },
            );
            return;
        }
    };

    match req {
        HostRequest::Ping => {
            let count = state.entries.lock().len();
            let _ = send_json_line(
                &mut write_stream,
                &HostResponse {
                    ok: true,
                    protocol_version: PROTOCOL_VERSION_V2,
                    alive: true,
                    count,
                    ..HostResponse::default()
                },
            );
        }
        HostRequest::List => {
            let entries: Vec<SharedPtyRegistryEntry> = state
                .entries
                .lock()
                .values()
                .filter(|e| e.alive.load(Ordering::Acquire))
                .map(|e| e.to_registry_entry())
                .collect();
            let count = entries.len();
            let _ = send_json_line(
                &mut write_stream,
                &HostResponse {
                    ok: true,
                    protocol_version: PROTOCOL_VERSION_V2,
                    alive: true,
                    count,
                    entries,
                    ..HostResponse::default()
                },
            );
        }
        HostRequest::Kill { pty_id } => {
            let entry_opt = state.entries.lock().remove(&pty_id);
            if let Some(entry) = entry_opt {
                state.remove_entry_indexes(&entry.pty_id, &entry.logical_key);
                entry.kill_and_close();
            } else {
                remove_registry_by_pty_id(&state.hive_home, &pty_id);
            }
            let _ = send_json_line(
                &mut write_stream,
                &HostResponse {
                    ok: true,
                    protocol_version: PROTOCOL_VERSION_V2,
                    pty_id,
                    ..HostResponse::default()
                },
            );
        }
        HostRequest::KillAll => {
            let all: Vec<Arc<HostedPty>> = state.entries.lock().drain().map(|(_, v)| v).collect();
            state.key_index.lock().clear();
            clear_registry(&state.hive_home);
            for entry in all {
                entry.kill_and_close();
            }
            state.shutdown.store(true, Ordering::Release);
            let _ = send_json_line(
                &mut write_stream,
                &HostResponse {
                    ok: true,
                    protocol_version: PROTOCOL_VERSION_V2,
                    ..HostResponse::default()
                },
            );
        }
        HostRequest::Spawn {
            title,
            work_dir,
            argv,
            env,
            cols,
            rows,
        } => {
            let meta = SpawnMeta {
                logical_key: String::new(),
                session_id: String::new(),
                member_name: String::new(),
                driver: String::new(),
                title,
            };
            match spawn_hosted_entry(&state, meta, &work_dir, &argv, &env, cols, rows) {
                Ok(entry) => {
                    attach_subscriber_to_entry(
                        &state,
                        entry,
                        cols,
                        rows,
                        false,
                        &mut write_stream,
                        &mut reader,
                    );
                }
                Err(e) => {
                    let _ = send_json_line(
                        &mut write_stream,
                        &HostResponse {
                            ok: false,
                            error: format!("{e:#}"),
                            protocol_version: PROTOCOL_VERSION_V2,
                            ..HostResponse::default()
                        },
                    );
                }
            }
        }
        HostRequest::SpawnOrAttach {
            logical_key,
            session_id,
            member_name,
            driver,
            title,
            work_dir,
            argv,
            env,
            cols,
            rows,
        } => {
            let clean_key = logical_key.trim().to_string();
            let existing = if !clean_key.is_empty() {
                let pty_id_opt = state.key_index.lock().get(&clean_key).cloned();
                pty_id_opt.and_then(|pid| {
                    let guard = state.entries.lock();
                    guard
                        .get(&pid)
                        .filter(|e| e.alive.load(Ordering::Acquire))
                        .cloned()
                })
            } else {
                None
            };

            if let Some(entry) = existing {
                attach_subscriber_to_entry(
                    &state,
                    entry,
                    cols,
                    rows,
                    true,
                    &mut write_stream,
                    &mut reader,
                );
                return;
            }

            let meta = SpawnMeta {
                logical_key: clean_key,
                session_id,
                member_name,
                driver,
                title,
            };
            match spawn_hosted_entry(&state, meta, &work_dir, &argv, &env, cols, rows) {
                Ok(entry) => {
                    attach_subscriber_to_entry(
                        &state,
                        entry,
                        cols,
                        rows,
                        false,
                        &mut write_stream,
                        &mut reader,
                    );
                }
                Err(e) => {
                    let _ = send_json_line(
                        &mut write_stream,
                        &HostResponse {
                            ok: false,
                            error: format!("{e:#}"),
                            protocol_version: PROTOCOL_VERSION_V2,
                            ..HostResponse::default()
                        },
                    );
                }
            }
        }
        HostRequest::Attach { pty_id, cols, rows } => {
            let entry_opt = state.entries.lock().get(&pty_id).cloned();
            let Some(entry) = entry_opt else {
                let _ = send_json_line(
                    &mut write_stream,
                    &HostResponse {
                        ok: false,
                        error: "not_found".to_string(),
                        protocol_version: PROTOCOL_VERSION_V2,
                        pty_id,
                        ..HostResponse::default()
                    },
                );
                return;
            };
            attach_subscriber_to_entry(
                &state,
                entry,
                cols,
                rows,
                true,
                &mut write_stream,
                &mut reader,
            );
        }
    }
}

/// Runs the standalone out-of-process `hive-pty-host` Unix socket daemon.
/// Lives in its own process group (`~/.hive/bin/hive-pty-host --pty-host`), surviving GUI exits
/// and hot-updates so all interactive Agent CLI & Shell PTY sessions continue uninterrupted.
pub fn run_pty_host_server(hive_home: &Path) -> Result<()> {
    let _ = std::fs::create_dir_all(hive_home);
    let sock = socket_path(hive_home);
    if ping_pty_host(hive_home).is_ok() {
        return Ok(());
    }
    let _ = std::fs::remove_file(&sock);

    let listener = UnixListener::bind(&sock)
        .with_context(|| format!("bind pty-host socket failed: {}", sock.display()))?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let _ = std::fs::set_permissions(&sock, std::fs::Permissions::from_mode(0o600));
    }
    let _ = std::fs::write(pid_path(hive_home), format!("{}\n", std::process::id()));
    let _ = listener.set_nonblocking(true);

    let state = Arc::new(HostState::new(hive_home.to_path_buf()));
    while !state.shutdown.load(Ordering::Acquire) {
        match listener.accept() {
            Ok((stream, _)) => {
                let _ = stream.set_nonblocking(false);
                let st = state.clone();
                std::thread::spawn(move || handle_client_connection(st, stream));
            }
            Err(e) if e.kind() == std::io::ErrorKind::WouldBlock => {
                std::thread::sleep(Duration::from_millis(25));
            }
            Err(_) => {
                std::thread::sleep(Duration::from_millis(50));
            }
        }
    }

    let _ = std::fs::remove_file(&sock);
    let _ = std::fs::remove_file(pid_path(hive_home));
    Ok(())
}

pub fn ping_pty_host(hive_home: &Path) -> Result<usize> {
    let sock = socket_path(hive_home);
    let mut stream = UnixStream::connect(&sock)?;
    let _ = stream.set_read_timeout(Some(Duration::from_millis(400)));
    let _ = stream.set_write_timeout(Some(Duration::from_millis(400)));
    let mut req = serde_json::to_string(&HostRequest::Ping)?;
    req.push('\n');
    stream.write_all(req.as_bytes())?;
    stream.flush()?;
    let mut reader = BufReader::new(stream);
    let mut line = String::new();
    reader.read_line(&mut line)?;
    let resp: HostResponse = serde_json::from_str(line.trim())?;
    if resp.ok {
        Ok(resp.count)
    } else {
        Err(anyhow!("pty-host ping failed: {}", resp.error))
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum PtyHostAttributionHealth {
    NotRunning,
    Healthy { pid: u32 },
    StaleBinary { pid: u32, reason: String },
}

/// Inspects whether the currently running out-of-process `hive-pty-host` matches the active
/// `Hive.app` executable. On macOS, a long-lived `hive-pty-host` spawned by an older replaced
/// `Hive.app` can lose TCC permission attribution (Microphone / FDA / Accessibility / Automation).
pub fn check_pty_host_attribution_health(hive_home: &Path) -> PtyHostAttributionHealth {
    let pid_file = pid_path(hive_home);
    let pid = std::fs::read_to_string(&pid_file)
        .ok()
        .and_then(|s| s.trim().parse::<u32>().ok())
        .unwrap_or(0);
    if pid == 0 || !is_pid_alive(pid) {
        return PtyHostAttributionHealth::NotRunning;
    }

    let Ok(cur_exe) = std::env::current_exe() else {
        return PtyHostAttributionHealth::Healthy { pid };
    };
    let host_bin = host_binary_path(hive_home);
    let cur_meta = std::fs::metadata(&cur_exe).ok();
    let host_meta = std::fs::metadata(&host_bin).ok();
    let pid_meta = std::fs::metadata(&pid_file).ok();

    if let (Some(c), Some(h)) = (&cur_meta, &host_meta) {
        if c.len() != h.len() {
            return PtyHostAttributionHealth::StaleBinary {
                pid,
                reason: "二进制体积与当前 Hive 不一致".to_string(),
            };
        }
    }
    if let (Some(c), Some(p)) = (&cur_meta, &pid_meta)
        && let (Ok(c_mtime), Ok(p_mtime)) = (c.modified(), p.modified())
        && c_mtime > p_mtime + Duration::from_secs(2)
    {
        return PtyHostAttributionHealth::StaleBinary {
            pid,
            reason: "启动早于当前 Hive.app 构建时间".to_string(),
        };
    }

    PtyHostAttributionHealth::Healthy { pid }
}

/// Stops the currently running `hive-pty-host` (closing its live PTYs) and relaunches a fresh
/// instance attributed to the active `Hive.app` executable.
pub fn restart_pty_host(hive_home: &Path) -> Result<()> {
    let pid_file = pid_path(hive_home);
    let pid = std::fs::read_to_string(&pid_file)
        .ok()
        .and_then(|s| s.trim().parse::<u32>().ok())
        .unwrap_or(0);
    if pid > 0 && is_pid_alive(pid) {
        #[cfg(unix)]
        unsafe {
            const SIGTERM: i32 = 15;
            let _ = kill(pid as i32, SIGTERM);
        }
        for _ in 0..30 {
            if !is_pid_alive(pid) {
                break;
            }
            std::thread::sleep(Duration::from_millis(50));
        }
    }
    let _ = std::fs::remove_file(socket_path(hive_home));
    let _ = std::fs::remove_file(&pid_file);
    ensure_pty_host_running(hive_home)?;
    Ok(())
}

/// Ensures `hive-pty-host` is running from an isolated binary copy under `~/.hive/bin/hive-pty-host`
/// (outside `Hive.app` so replacing `Hive.app` during hot updates never touches the running host image).
/// When an existing host daemon is already running (even an older v1 host), NEVER kill or replace
/// the running process so active user terminals remain 100% uninterrupted.
pub fn ensure_pty_host_running(hive_home: &Path) -> Result<PathBuf> {
    if ping_pty_host(hive_home).is_ok() {
        return Ok(socket_path(hive_home));
    }
    let _ = std::fs::create_dir_all(hive_home);
    let exe = std::env::current_exe().context("resolve current_exe")?;
    let host_bin = host_binary_path(hive_home);
    if let Some(parent) = host_bin.parent() {
        let _ = std::fs::create_dir_all(parent);
    }

    let need_copy = match (std::fs::metadata(&exe), std::fs::metadata(&host_bin)) {
        (Ok(src), Ok(dst)) => {
            src.len() != dst.len() || src.modified().ok() != dst.modified().ok()
        }
        _ => true,
    };
    let launch_bin = if need_copy {
        let _ = std::fs::remove_file(&host_bin);
        if std::fs::copy(&exe, &host_bin).is_ok() {
            #[cfg(unix)]
            {
                use std::os::unix::fs::PermissionsExt;
                let _ = std::fs::set_permissions(&host_bin, std::fs::Permissions::from_mode(0o755));
            }
            #[cfg(target_os = "macos")]
            {
                let _ = Command::new("/usr/bin/codesign")
                    .args(["--force", "--sign", "-"])
                    .arg(&host_bin)
                    .stdin(Stdio::null())
                    .stdout(Stdio::null())
                    .stderr(Stdio::null())
                    .status();
            }
            host_bin
        } else {
            exe
        }
    } else {
        host_bin
    };

    let mut cmd = Command::new(&launch_bin);
    cmd.arg("--pty-host")
        .arg("--hive-home")
        .arg(hive_home)
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .process_group(0);

    let _child = cmd
        .spawn()
        .with_context(|| format!("failed to spawn hive-pty-host: {}", launch_bin.display()))?;

    for _ in 0..40 {
        if ping_pty_host(hive_home).is_ok() {
            return Ok(socket_path(hive_home));
        }
        std::thread::sleep(Duration::from_millis(35));
    }
    Err(anyhow!("timed out waiting for hive-pty-host socket"))
}

fn handshake_stream(sock: &Path, req: &HostRequest) -> Result<HostedPtyConnection> {
    let mut stream = UnixStream::connect(sock)
        .with_context(|| format!("connect pty-host failed: {}", sock.display()))?;
    let _ = stream.set_read_timeout(Some(Duration::from_secs(4)));
    let _ = stream.set_write_timeout(Some(Duration::from_secs(4)));

    let mut req_line = serde_json::to_string(req)?;
    req_line.push('\n');
    stream.write_all(req_line.as_bytes())?;
    stream.flush()?;

    let mut reader = BufReader::new(stream);
    let mut line = String::new();
    reader.read_line(&mut line)?;
    let resp: HostResponse = serde_json::from_str(line.trim())
        .with_context(|| format!("invalid pty-host response: {}", line.trim()))?;
    if !resp.ok {
        return Err(anyhow!("pty-host rejected request: {}", resp.error));
    }

    let mut replay_bytes = vec![0u8; resp.replay_len];
    if resp.replay_len > 0 {
        reader.read_exact(&mut replay_bytes)?;
    }

    let raw_stream = reader.into_inner();
    let _ = raw_stream.set_read_timeout(None);
    let _ = raw_stream.set_write_timeout(None);
    let writer_stream = raw_stream.try_clone()?;

    Ok(HostedPtyConnection {
        pty_id: resp.pty_id,
        logical_key: resp.logical_key,
        child_pid: resp.child_pid,
        alive: resp.alive,
        attached_existing: resp.attached_existing,
        pty_cols: resp.cols,
        pty_rows: resp.rows,
        replay_bytes,
        reader_stream: raw_stream,
        writer_stream,
    })
}

pub fn spawn_via_host(
    hive_home: &Path,
    title: &str,
    work_dir: &str,
    argv: &[String],
    env: &[(String, String)],
    cols: usize,
    rows: usize,
) -> Result<HostedPtyConnection> {
    let sock = ensure_pty_host_running(hive_home)?;
    let req = HostRequest::Spawn {
        title: title.to_string(),
        work_dir: work_dir.to_string(),
        argv: argv.to_vec(),
        env: env.to_vec(),
        cols: cols.clamp(20, 400) as u16,
        rows: rows.clamp(6, 200) as u16,
    };
    handshake_stream(&sock, &req)
}

/// Spawns or transparently attaches to an existing shared PTY identified by `meta.logical_key`.
/// Seamlessly supports both v2 `hive-pty-host` (`spawn_or_attach`) and an already-running v1
/// `hive-pty-host` (falling back via `~/.hive/pty-registry.json` + v1 `attach`/`spawn`) so
/// active user sessions survive hot-upgrades with zero interruption.
pub fn spawn_or_attach_via_host(
    hive_home: &Path,
    meta: &SharedPtyRegistryEntry,
    argv: &[String],
    env: &[(String, String)],
    cols: usize,
    rows: usize,
) -> Result<HostedPtyConnection> {
    let sock = ensure_pty_host_running(hive_home)?;
    let cols_u16 = cols.clamp(20, 400) as u16;
    let rows_u16 = rows.clamp(6, 200) as u16;
    let v2_req = HostRequest::SpawnOrAttach {
        logical_key: meta.logical_key.clone(),
        session_id: meta.session_id.clone(),
        member_name: meta.member_name.clone(),
        driver: meta.driver.clone(),
        title: meta.title.clone(),
        work_dir: meta.work_dir.clone(),
        argv: argv.to_vec(),
        env: env.to_vec(),
        cols: cols_u16,
        rows: rows_u16,
    };
    match handshake_stream(&sock, &v2_req) {
        Ok(mut conn) => {
            if conn.logical_key.is_empty() {
                conn.logical_key = meta.logical_key.clone();
            }
            let mut reg = meta.clone();
            reg.pty_id = conn.pty_id.clone();
            reg.child_pid = conn.child_pid;
            reg.updated_at = now_unix_secs();
            upsert_registry_entry(hive_home, reg);
            Ok(conn)
        }
        Err(err) => {
            let msg = format!("{err:#}");
            let is_v1_host = msg.contains("unknown variant") || msg.contains("invalid request");
            if !is_v1_host {
                return Err(err);
            }
            // V1 host fallback: check shared registry first and reuse live PTY via native v1 Attach.
            if !meta.logical_key.trim().is_empty() {
                let live_entries = load_live_registry(hive_home);
                if let Some(found) = live_entries
                    .iter()
                    .find(|e| e.logical_key == meta.logical_key)
                {
                    if let Ok(mut conn) = attach_via_host(hive_home, &found.pty_id, cols, rows) {
                        if conn.alive {
                            conn.logical_key = meta.logical_key.clone();
                            conn.attached_existing = true;
                            let mut reg = found.clone();
                            reg.child_pid = conn.child_pid;
                            reg.updated_at = now_unix_secs();
                            upsert_registry_entry(hive_home, reg);
                            return Ok(conn);
                        }
                    }
                    remove_registry_by_pty_id(hive_home, &found.pty_id);
                }
            }
            let mut conn = spawn_via_host(
                hive_home,
                &meta.title,
                &meta.work_dir,
                argv,
                env,
                cols,
                rows,
            )?;
            conn.logical_key = meta.logical_key.clone();
            conn.attached_existing = false;
            let mut reg = meta.clone();
            reg.pty_id = conn.pty_id.clone();
            reg.child_pid = conn.child_pid;
            reg.updated_at = now_unix_secs();
            upsert_registry_entry(hive_home, reg);
            Ok(conn)
        }
    }
}

pub fn list_shared_ptys(hive_home: &Path) -> Vec<SharedPtyRegistryEntry> {
    let mut by_pty: HashMap<String, SharedPtyRegistryEntry> = HashMap::new();
    for entry in load_live_registry(hive_home) {
        by_pty.insert(entry.pty_id.clone(), entry);
    }

    let sock = socket_path(hive_home);
    if let Ok(mut stream) = UnixStream::connect(&sock) {
        let _ = stream.set_read_timeout(Some(Duration::from_millis(400)));
        let _ = stream.set_write_timeout(Some(Duration::from_millis(400)));
        if let Ok(mut req) = serde_json::to_string(&HostRequest::List) {
            req.push('\n');
            if stream.write_all(req.as_bytes()).is_ok() && stream.flush().is_ok() {
                let mut reader = BufReader::new(stream);
                let mut line = String::new();
                if reader.read_line(&mut line).is_ok() {
                    if let Ok(resp) = serde_json::from_str::<HostResponse>(line.trim()) {
                        if resp.ok {
                            for e in resp.entries {
                                if !e.pty_id.trim().is_empty()
                                    && (e.child_pid == 0 || is_pid_alive(e.child_pid))
                                {
                                    by_pty.insert(e.pty_id.clone(), e);
                                }
                            }
                        }
                    }
                }
            }
        }
    }

    let mut out: Vec<SharedPtyRegistryEntry> = by_pty.into_values().collect();
    out.sort_by(|a, b| b.updated_at.cmp(&a.updated_at).then_with(|| a.pty_id.cmp(&b.pty_id)));
    out
}

pub fn attach_via_host(
    hive_home: &Path,
    pty_id: &str,
    cols: usize,
    rows: usize,
) -> Result<HostedPtyConnection> {
    let sock = socket_path(hive_home);
    if !sock.exists() {
        return Err(anyhow!("pty-host not running"));
    }
    let req = HostRequest::Attach {
        pty_id: pty_id.to_string(),
        cols: cols.clamp(20, 400) as u16,
        rows: rows.clamp(6, 200) as u16,
    };
    handshake_stream(&sock, &req)
}

pub fn kill_hosted_pty(hive_home: &Path, pty_id: &str) {
    remove_registry_by_pty_id(hive_home, pty_id);
    let sock = socket_path(hive_home);
    let Ok(mut stream) = UnixStream::connect(&sock) else {
        return;
    };
    let _ = stream.set_read_timeout(Some(Duration::from_millis(500)));
    let _ = stream.set_write_timeout(Some(Duration::from_millis(500)));
    if let Ok(mut s) = serde_json::to_string(&HostRequest::Kill {
        pty_id: pty_id.to_string(),
    }) {
        s.push('\n');
        let _ = stream.write_all(s.as_bytes());
        let _ = stream.flush();
        let mut reader = BufReader::new(stream);
        let mut line = String::new();
        let _ = reader.read_line(&mut line);
    }
}

pub fn kill_all_hosted_ptys(hive_home: &Path) {
    clear_registry(hive_home);
    let sock = socket_path(hive_home);
    let Ok(mut stream) = UnixStream::connect(&sock) else {
        return;
    };
    let _ = stream.set_read_timeout(Some(Duration::from_millis(800)));
    let _ = stream.set_write_timeout(Some(Duration::from_millis(800)));
    if let Ok(mut s) = serde_json::to_string(&HostRequest::KillAll) {
        s.push('\n');
        let _ = stream.write_all(s.as_bytes());
        let _ = stream.flush();
        let mut reader = BufReader::new(stream);
        let mut line = String::new();
        let _ = reader.read_line(&mut line);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_dec_private_mode_tracking_and_preamble() {
        let modes = AtomicU32::new(0);
        scan_dec_private_modes(b"hello\x1b[?1049;1000;1006;2004hworld", &modes);
        let bits = modes.load(Ordering::Acquire);
        assert_ne!(bits & DEC_MODE_ALT_SCREEN, 0);
        assert_ne!(bits & DEC_MODE_MOUSE_1000, 0);
        assert_ne!(bits & DEC_MODE_SGR_MOUSE, 0);
        assert_ne!(bits & DEC_MODE_BRACKETED_PASTE, 0);

        let pre = build_dec_mode_preamble(bits);
        assert!(pre.windows(8).any(|w| w == b"\x1b[?2004h"));
        assert!(pre.windows(8).any(|w| w == b"\x1b[?1049h"));
        assert!(pre.windows(8).any(|w| w == b"\x1b[?1006h"));

        scan_dec_private_modes(b"\x1b[?2004l\x1b[?1000l", &modes);
        let after = modes.load(Ordering::Acquire);
        assert_eq!(after & DEC_MODE_BRACKETED_PASTE, 0);
        assert_eq!(after & DEC_MODE_MOUSE_1000, 0);
        assert_ne!(after & DEC_MODE_ALT_SCREEN, 0);
    }

    #[test]
    fn test_shared_registry_upsert_and_dead_pid_pruning() {
        let tmp = tempfile::tempdir().unwrap();
        let live_pid = std::process::id();
        upsert_registry_entry(
            tmp.path(),
            SharedPtyRegistryEntry {
                logical_key: agent_logical_key("s1", "coord"),
                pty_id: "pty_live_1".to_string(),
                session_id: "s1".to_string(),
                member_name: "coord".to_string(),
                driver: "agy".to_string(),
                title: "@coord".to_string(),
                work_dir: "/tmp".to_string(),
                child_pid: live_pid,
                updated_at: 100,
            },
        );
        upsert_registry_entry(
            tmp.path(),
            SharedPtyRegistryEntry {
                logical_key: agent_logical_key("s1", "dead_worker"),
                pty_id: "pty_dead_2".to_string(),
                session_id: "s1".to_string(),
                member_name: "dead_worker".to_string(),
                driver: "codex".to_string(),
                title: "@dead_worker".to_string(),
                work_dir: "/tmp".to_string(),
                child_pid: 999_999,
                updated_at: 101,
            },
        );
        let loaded = load_live_registry(tmp.path());
        assert_eq!(loaded.len(), 1);
        assert_eq!(loaded[0].pty_id, "pty_live_1");
        assert_eq!(loaded[0].logical_key, "agent:s1:coord");

        remove_registry_by_pty_id(tmp.path(), "pty_live_1");
        assert!(load_live_registry(tmp.path()).is_empty());
    }

    #[test]
    fn test_multi_client_spawn_or_attach_fanout_and_disconnect_survival() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().to_path_buf();
        let server_home = home.clone();
        let server_handle = std::thread::spawn(move || {
            let _ = run_pty_host_server(&server_home);
        });

        let mut ready = false;
        for _ in 0..40 {
            if ping_pty_host(&home).is_ok() {
                ready = true;
                break;
            }
            std::thread::sleep(Duration::from_millis(25));
        }
        assert!(ready, "in-process pty-host server failed to start");

        let meta = SharedPtyRegistryEntry {
            logical_key: agent_logical_key("sess_demo", "coord"),
            pty_id: String::new(),
            session_id: "sess_demo".to_string(),
            member_name: "coord".to_string(),
            driver: "shell".to_string(),
            title: "@coord".to_string(),
            work_dir: "/tmp".to_string(),
            child_pid: 0,
            updated_at: 0,
        };
        let argv = vec!["/bin/sh".to_string()];

        let mut conn_a =
            spawn_or_attach_via_host(&home, &meta, &argv, &[], 100, 30).expect("client A spawn");
        assert!(!conn_a.attached_existing);
        assert!(conn_a.alive);
        assert_eq!(conn_a.logical_key, "agent:sess_demo:coord");

        let mut conn_b =
            spawn_or_attach_via_host(&home, &meta, &argv, &[], 80, 24).expect("client B attach");
        assert!(conn_b.attached_existing, "client B must reuse existing PTY");
        assert_eq!(conn_b.pty_id, conn_a.pty_id);
        assert_eq!(conn_b.child_pid, conn_a.child_pid);

        // Both clients verify listing sees the shared entry
        let listed = list_shared_ptys(&home);
        assert!(listed.iter().any(|e| e.pty_id == conn_a.pty_id));

        // Client A sends a command -> both A and B receive stdout broadcast
        let _ = conn_a
            .reader_stream
            .set_read_timeout(Some(Duration::from_secs(3)));
        let _ = conn_b
            .reader_stream
            .set_read_timeout(Some(Duration::from_secs(3)));
        send_focus_frame(&mut conn_a.writer_stream, 110, 32).expect("focus A");
        send_stdin_frame(&mut conn_a.writer_stream, b"echo SHARED_TOKEN_1\n").expect("stdin A");

        let read_until = |stream: &mut UnixStream, needle: &str| -> String {
            let mut acc = String::new();
            for _ in 0..40 {
                match read_frame(stream) {
                    Ok(Some((tag, data))) if is_stdout_frame(tag) => {
                        acc.push_str(&String::from_utf8_lossy(&data));
                        if acc.contains(needle) {
                            return acc;
                        }
                    }
                    _ => break,
                }
            }
            acc
        };
        let out_a = read_until(&mut conn_a.reader_stream, "SHARED_TOKEN_1");
        let out_b = read_until(&mut conn_b.reader_stream, "SHARED_TOKEN_1");
        assert!(out_a.contains("SHARED_TOKEN_1"), "client A missed output: {out_a}");
        assert!(out_b.contains("SHARED_TOKEN_1"), "client B missed output: {out_b}");

        // Client A disconnects (simulating GUI restart / terminal detach): PTY stays alive for B!
        drop(conn_a);
        send_stdin_frame(&mut conn_b.writer_stream, b"echo AFTER_A_DETACH\n").expect("stdin B");
        let out_b2 = read_until(&mut conn_b.reader_stream, "AFTER_A_DETACH");
        assert!(
            out_b2.contains("AFTER_A_DETACH"),
            "client B did not survive client A detach: {out_b2}"
        );

        kill_all_hosted_ptys(&home);
        let _ = server_handle.join();
    }

    #[test]
    fn test_shared_viewport_active_owner_authority_and_resize_timestamps() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let my_pid = std::process::id();

        // 1. Desktop (138x42) active foreground window claims ownership -> full 138x42
        let s1 = sync_client_viewport(
            home,
            "pty_1",
            "desktop:1",
            my_pid,
            138,
            42,
            Some(true),
            Some(true),
            false,
        );
        assert_eq!((s1.eff_cols, s1.eff_rows), (138, 42));
        assert!(s1.is_owner);
        assert_eq!(s1.owner_client_id, "desktop:1");
        assert!(s1.owner_resize_ms > 0);
        assert!(s1.any_desktop_window_active);
        let ts1 = s1.owner_resize_ms;

        // 2. Background Terminal (103x28) attaches passively (claim_owner=None) -> Desktop stays Owner at 138x42!
        let s2 = sync_client_viewport(
            home,
            "pty_1",
            "terminal:2",
            my_pid,
            103,
            28,
            None,
            Some(false),
            false,
        );
        assert_eq!((s2.eff_cols, s2.eff_rows), (138, 42));
        assert!(!s2.is_owner);
        assert_eq!(s2.owner_client_id, "desktop:1");
        assert!(s2.any_desktop_window_active);
        assert_eq!(s2.peer_count, 1);
        assert_eq!(s2.owner_resize_ms, ts1);

        // 3. Desktop resizes wider (152x46) -> Desktop keeps full 152x46 and updates owner_resize_ms!
        let s3 = sync_client_viewport(
            home,
            "pty_1",
            "desktop:1",
            my_pid,
            152,
            46,
            Some(true),
            Some(true),
            false,
        );
        assert_eq!((s3.eff_cols, s3.eff_rows), (152, 46));
        assert!(s3.is_owner);
        assert!(s3.owner_resize_ms >= ts1);
        assert_eq!(read_recorded_pty_size(home, "pty_1"), Some((152, 46)));

        // 4. Desktop loses OS window focus (e.g. user switched to Chrome) without Terminal claiming ->
        //    Desktop STILL stays Owner at 152x46 (no unsolicited jump to Terminal's 103x28!).
        let s4 = sync_client_viewport(
            home,
            "pty_1",
            "desktop:1",
            my_pid,
            152,
            46,
            None,
            Some(false),
            false,
        );
        assert_eq!((s4.eff_cols, s4.eff_rows), (152, 46));
        assert!(s4.is_owner);
        assert!(!s4.any_desktop_window_active);

        // 5. User switches to Terminal -> Terminal explicitly claims ownership -> full 103x28!
        let s5 = sync_client_viewport(
            home,
            "pty_1",
            "terminal:2",
            my_pid,
            103,
            28,
            Some(true),
            Some(true),
            false,
        );
        assert_eq!((s5.eff_cols, s5.eff_rows), (103, 28));
        assert!(s5.is_owner);
        assert_eq!(s5.owner_client_id, "terminal:2");

        // Desktop inspects -> sees Terminal is Owner (103x28)
        let sd = inspect_client_viewport(home, "pty_1", "desktop:1", 152, 46);
        assert_eq!((sd.eff_cols, sd.eff_rows), (103, 28));
        assert!(!sd.is_owner);
        assert_eq!(sd.owner_client_id, "terminal:2");

        // 6. Dead PID client is automatically pruned and never hijacks live clients
        let _ = sync_client_viewport(
            home,
            "pty_1",
            "terminal:dead",
            999_999,
            40,
            12,
            Some(true),
            Some(true),
            false,
        );
        let s6 = inspect_client_viewport(home, "pty_1", "desktop:1", 152, 46);
        assert_eq!((s6.eff_cols, s6.eff_rows), (103, 28));
        assert_eq!(s6.owner_client_id, "terminal:2");
        assert_eq!(s6.peer_count, 1);

        // 7. Terminal becomes inactive -> Desktop immediately reclaims 152x46!
        let _ = sync_client_viewport(
            home,
            "pty_1",
            "terminal:2",
            my_pid,
            103,
            28,
            None,
            Some(false),
            true,
        );
        let s7 = inspect_client_viewport(home, "pty_1", "desktop:1", 152, 46);
        assert_eq!((s7.eff_cols, s7.eff_rows), (152, 46));
        assert!(s7.is_owner);
        assert_eq!(read_recorded_pty_size(home, "pty_1"), Some((152, 46)));

        // 8. Both detach -> last recorded 152x46 preserved for replay!
        unregister_client_viewport(home, "pty_1", "terminal:2");
        unregister_client_viewport(home, "pty_1", "desktop:1");
        assert_eq!(read_recorded_pty_size(home, "pty_1"), Some((152, 46)));
    }
}
