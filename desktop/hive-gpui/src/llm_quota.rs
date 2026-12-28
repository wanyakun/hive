use std::fs::File;
use std::io::{BufRead, BufReader, Read, Seek, SeekFrom, Write};
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

use serde_json::Value;

use crate::agent_catalog::{detect_agent_account, find_cli_binary};

#[derive(Debug, Clone, PartialEq)]
pub struct QuotaWindow {
    pub label: String,
    pub used_pct: f32,
    pub reset_at: String,
}

#[derive(Debug, Clone, PartialEq)]
pub struct ProviderQuota {
    pub id: &'static str,
    pub name: &'static str,
    pub short_tag: &'static str,
    pub installed: bool,
    pub primary_used_pct: Option<u8>,
    pub windows: Vec<QuotaWindow>,
    pub account: String,
    pub note: String,
}

#[derive(Debug, Clone, Default)]
pub struct LlmQuotaSnapshot {
    pub providers: Vec<ProviderQuota>,
    pub updated_at: i64,
    pub loading: bool,
}

fn run_command_with_timeout(
    bin: &Path,
    args: &[&str],
    extra_env: &[(&str, &str)],
    timeout: Duration,
) -> Option<String> {
    let mut cmd = Command::new(bin);
    cmd.args(args)
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::null());
    for &(k, v) in extra_env {
        cmd.env(k, v);
    }
    let mut child = cmd.spawn().ok()?;

    // Drain stdout concurrently on a worker thread so large JSON outputs can never deadlock pipe buffers.
    let stdout = child.stdout.take()?;
    let (tx, rx) = std::sync::mpsc::channel();
    std::thread::spawn(move || {
        let mut reader = stdout;
        let mut out = String::new();
        let _ = reader.read_to_string(&mut out);
        let _ = tx.send(out);
    });

    let deadline = Instant::now() + timeout;
    loop {
        match child.try_wait() {
            Ok(Some(status)) => {
                if !status.success() {
                    return None;
                }
                return rx.recv_timeout(Duration::from_secs(2)).ok();
            }
            Ok(None) => {
                if Instant::now() >= deadline {
                    let _ = child.kill();
                    let _ = child.wait();
                    return None;
                }
                std::thread::sleep(Duration::from_millis(40));
            }
            Err(_) => return None,
        }
    }
}

fn format_reset_timestamp(ts: i64, now_ts: i64) -> String {
    if ts <= 0 {
        return String::new();
    }
    let diff = ts - now_ts;
    if diff <= 0 {
        return "即将重置".to_string();
    }
    let hours = diff / 3600;
    let mins = (diff % 3600) / 60;
    if hours >= 24 {
        let days = hours / 24;
        let rem_h = hours % 24;
        format!("{days}天{rem_h}小时后重置")
    } else if hours > 0 {
        format!("{hours}小时{mins}分后重置")
    } else {
        format!("{}分后重置", mins.max(1))
    }
}

fn format_reset_rfc3339(raw: &str, now_ts: i64) -> String {
    let t = raw.trim();
    if t.is_empty() {
        return String::new();
    }
    if let Ok(dt) = chrono::DateTime::parse_from_rfc3339(t) {
        return format_reset_timestamp(dt.timestamp(), now_ts);
    }
    if let Ok(ts) = t.parse::<i64>() {
        return format_reset_timestamp(ts, now_ts);
    }
    t.to_string()
}

/// Parses `agy usage --json` output into a structured `ProviderQuota`.
/// Prioritizes weekly quota (Gemini primary pool first, then other weekly pools)
/// for the status bar headline metric, and orders weekly windows ahead of 5h windows.
pub fn parse_agy_usage_json(raw: &str, now_ts: i64) -> Option<ProviderQuota> {
    let root: Value = serde_json::from_str(raw.trim()).ok()?;
    let groups = root
        .pointer("/command/data/groups")
        .or_else(|| root.pointer("/data/groups"))
        .or_else(|| root.get("groups"))
        .and_then(|v| v.as_array())?;

    let mut windows = Vec::new();
    let mut gemini_weekly: Option<f32> = None;
    let mut any_weekly: Option<f32> = None;
    let mut first_any: Option<f32> = None;

    for grp in groups {
        let grp_name = grp
            .get("name")
            .or_else(|| grp.get("label"))
            .or_else(|| grp.get("title"))
            .and_then(|v| v.as_str())
            .unwrap_or("Models");
        let grp_lower = grp_name.to_lowercase();
        let is_gemini_grp = grp_lower.contains("gemini");
        let short_grp = if is_gemini_grp {
            "Gemini"
        } else if grp_lower.contains("claude") || grp_lower.contains("gpt") {
            "Claude/GPT"
        } else {
            grp_name
        };

        let items = grp
            .get("windows")
            .or_else(|| grp.get("buckets"))
            .or_else(|| grp.get("quotas"))
            .or_else(|| grp.get("limits"))
            .and_then(|v| v.as_array());

        if let Some(arr) = items {
            let mut group_weekly = Vec::new();
            let mut group_other = Vec::new();

            for item in arr {
                if item.get("disabled").and_then(|v| v.as_bool()) == Some(true) {
                    continue;
                }
                let win_id = item
                    .get("id")
                    .or_else(|| item.get("window"))
                    .or_else(|| item.get("name"))
                    .and_then(|v| v.as_str())
                    .unwrap_or("");
                let win_kind = item
                    .get("window")
                    .and_then(|v| v.as_str())
                    .unwrap_or(win_id);
                let item_name = item.get("name").and_then(|v| v.as_str()).unwrap_or("");
                let win_mins = item
                    .get("window_minutes")
                    .or_else(|| item.get("windowMinutes"))
                    .or_else(|| item.get("windowDurationMins"))
                    .and_then(|v| v.as_i64());

                let used_pct = if let Some(rem) = item
                    .get("remaining_fraction")
                    .or_else(|| item.get("remainingFraction"))
                    .and_then(|v| v.as_f64())
                {
                    ((1.0 - rem) * 100.0).clamp(0.0, 100.0) as f32
                } else if let Some(used) = item
                    .get("used_percent")
                    .or_else(|| item.get("usedPercent"))
                    .and_then(|v| v.as_f64())
                {
                    used.clamp(0.0, 100.0) as f32
                } else if let Some(used_frac) = item
                    .get("used_fraction")
                    .or_else(|| item.get("usedFraction"))
                    .and_then(|v| v.as_f64())
                {
                    (used_frac * 100.0).clamp(0.0, 100.0) as f32
                } else {
                    continue;
                };

                let reset_raw = item
                    .get("reset_time")
                    .or_else(|| item.get("resetTime"))
                    .or_else(|| item.get("resets_at"))
                    .and_then(|v| {
                        v.as_str()
                            .map(|s| s.to_string())
                            .or_else(|| v.as_i64().map(|n| n.to_string()))
                    })
                    .unwrap_or_default();

                let win_kind_lower = win_kind.to_ascii_lowercase();
                let win_id_lower = win_id.to_ascii_lowercase();
                let item_name_lower = item_name.to_ascii_lowercase();

                let is_week = win_mins.is_some_and(|m| m >= 7 * 1440)
                    || win_kind_lower.contains("week")
                    || win_kind_lower == "7d"
                    || win_id_lower.contains("week")
                    || win_id_lower.ends_with("-7d")
                    || item_name_lower.contains("weekly");
                let is_5h = !is_week
                    && (win_mins == Some(300)
                        || win_kind_lower.contains("5h")
                        || win_id_lower.contains("5h")
                        || item_name_lower.contains("five hour"));
                let is_gemini_pool = is_gemini_grp || win_id_lower.starts_with("gemini");

                let win_suffix = if is_week {
                    "周额度"
                } else if is_5h {
                    "5h"
                } else if !win_id.is_empty() {
                    win_id
                } else {
                    "窗口"
                };

                if first_any.is_none() {
                    first_any = Some(used_pct);
                }
                if is_week {
                    any_weekly = Some(any_weekly.map_or(used_pct, |cur| cur.max(used_pct)));
                    if is_gemini_pool {
                        gemini_weekly =
                            Some(gemini_weekly.map_or(used_pct, |cur| cur.max(used_pct)));
                    }
                }

                let entry = QuotaWindow {
                    label: format!("{short_grp} · {win_suffix}"),
                    used_pct,
                    reset_at: format_reset_rfc3339(&reset_raw, now_ts),
                };
                if is_week {
                    group_weekly.push(entry);
                } else {
                    group_other.push(entry);
                }
            }

            windows.extend(group_weekly);
            windows.extend(group_other);
        } else if let Some(rem) = grp
            .get("remaining_fraction")
            .or_else(|| grp.get("remainingFraction"))
            .and_then(|v| v.as_f64())
        {
            let used_pct = ((1.0 - rem) * 100.0).clamp(0.0, 100.0) as f32;
            if first_any.is_none() {
                first_any = Some(used_pct);
            }
            let reset_raw = grp
                .get("reset_time")
                .or_else(|| grp.get("resetTime"))
                .and_then(|v| v.as_str())
                .unwrap_or("");
            windows.push(QuotaWindow {
                label: short_grp.to_string(),
                used_pct,
                reset_at: format_reset_rfc3339(reset_raw, now_ts),
            });
        }
    }

    // Always prefer weekly quota (Gemini primary pool first, then any weekly pool).
    let chosen = gemini_weekly.or(any_weekly).or(first_any);
    let primary_used_pct = chosen.map(|v| v.round().clamp(0.0, 100.0) as u8);

    Some(ProviderQuota {
        id: "agy",
        name: "Antigravity",
        short_tag: "A",
        installed: true,
        primary_used_pct,
        windows,
        account: String::new(),
        note: "agy usage 实时额度".to_string(),
    })
}

/// Parses a Codex `rate_limits` JSON object (from local `~/.codex/sessions/*.jsonl` or
/// `codex app-server` `account/rateLimits/read`).
#[allow(dead_code)]
pub fn parse_codex_rate_limits_value(rl: &Value, now_ts: i64, note: &str) -> Option<ProviderQuota> {
    parse_codex_rate_limits_inner(rl, now_ts, note, false)
}

fn parse_codex_rate_limits_inner(
    rl: &Value,
    now_ts: i64,
    note: &str,
    expire_stale_windows: bool,
) -> Option<ProviderQuota> {
    let target = if rl.get("primary").is_none() && rl.get("secondary").is_none() {
        rl.pointer("/rateLimitsByLimitId/codex")
            .or_else(|| rl.get("rateLimits"))
            .or_else(|| rl.get("rate_limits"))
            .unwrap_or(rl)
    } else {
        rl
    };

    let mut weekly_windows = Vec::new();
    let mut other_windows = Vec::new();
    let mut weekly_max: Option<f32> = None;

    for (key, default_label) in [("primary", "5小时窗口"), ("secondary", "周额度窗口")] {
        let Some(obj) = target.get(key).filter(|v| v.is_object()) else {
            continue;
        };
        let used = obj
            .get("used_percent")
            .or_else(|| obj.get("usedPercent"))
            .and_then(|v| v.as_f64());
        let Some(used_val) = used else {
            continue;
        };
        let reset_ts = obj
            .get("resets_at")
            .or_else(|| obj.get("resetsAt"))
            .or_else(|| obj.get("reset_at"))
            .and_then(|v| v.as_i64())
            .unwrap_or(0);
        let win_mins = obj
            .get("window_minutes")
            .or_else(|| obj.get("windowDurationMins"))
            .and_then(|v| v.as_i64())
            .or_else(|| {
                obj.get("limit_window_seconds")
                    .and_then(|v| v.as_i64())
                    .filter(|&s| s > 0)
                    .map(|s| (s + 59) / 60)
            });

        let is_weekly = match win_mins {
            Some(m) => m >= 7 * 1440,
            None => key == "secondary",
        };
        let label = if is_weekly {
            "周额度窗口".to_string()
        } else if let Some(m) = win_mins.filter(|&m| m >= 60) {
            format!("{}小时窗口", m / 60)
        } else {
            default_label.to_string()
        };

        let (used_pct, reset_at) = if expire_stale_windows && reset_ts > 0 && reset_ts <= now_ts {
            (0.0_f32, "已重置".to_string())
        } else {
            (
                used_val.clamp(0.0, 100.0) as f32,
                format_reset_timestamp(reset_ts, now_ts),
            )
        };

        let entry = QuotaWindow {
            label,
            used_pct,
            reset_at,
        };
        if is_weekly {
            weekly_max = Some(weekly_max.map_or(used_pct, |cur| cur.max(used_pct)));
            weekly_windows.push(entry);
        } else {
            other_windows.push(entry);
        }
    }

    let mut windows = Vec::with_capacity(weekly_windows.len() + other_windows.len());
    windows.extend(weekly_windows);
    windows.extend(other_windows);

    if windows.is_empty() {
        return None;
    }

    let chosen = weekly_max.unwrap_or(windows[0].used_pct);
    let primary_used_pct = Some(chosen.round().clamp(0.0, 100.0) as u8);
    Some(ProviderQuota {
        id: "codex",
        name: "Codex",
        short_tag: "C",
        installed: true,
        primary_used_pct,
        windows,
        account: String::new(),
        note: note.to_string(),
    })
}

fn collect_recent_codex_session_files(sessions_dir: &Path, limit: usize) -> Vec<PathBuf> {
    let mut found: Vec<(SystemTime, PathBuf)> = Vec::new();
    fn walk(dir: &Path, depth: usize, out: &mut Vec<(SystemTime, PathBuf)>) {
        if depth > 4 || out.len() >= 240 {
            return;
        }
        let Ok(rd) = std::fs::read_dir(dir) else {
            return;
        };
        let mut entries: Vec<PathBuf> = rd.flatten().map(|e| e.path()).collect();
        entries.sort();
        entries.reverse();
        for p in entries {
            if out.len() >= 240 {
                break;
            }
            if p.is_dir() {
                walk(&p, depth + 1, out);
            } else if p.extension().and_then(|e| e.to_str()) == Some("jsonl") {
                let mtime = p
                    .metadata()
                    .and_then(|m| m.modified())
                    .unwrap_or(UNIX_EPOCH);
                out.push((mtime, p));
            }
        }
    }
    walk(sessions_dir, 0, &mut found);
    found.sort_by(|a, b| b.0.cmp(&a.0));
    found.into_iter().take(limit).map(|(_, p)| p).collect()
}

/// Fast local extraction of Codex rate limits from the tail of the most recent `~/.codex/sessions/*/*.jsonl`.
pub fn scan_codex_local_rate_limits(home_dir: &Path, now_ts: i64) -> Option<ProviderQuota> {
    let sessions_dir = home_dir.join(".codex/sessions");
    if !sessions_dir.is_dir() {
        return None;
    }
    let files = collect_recent_codex_session_files(&sessions_dir, 8);
    for path in files {
        let Ok(mut file) = File::open(&path) else {
            continue;
        };
        let len = file.metadata().map(|m| m.len()).unwrap_or(0);
        let tail_bytes: u64 = 256 * 1024;
        if len > tail_bytes {
            let _ = file.seek(SeekFrom::Start(len - tail_bytes));
        }
        let reader = BufReader::new(file);
        let lines: Vec<String> = reader.lines().flatten().collect();
        for line in lines.iter().rev() {
            if !line.contains("rate_limits") {
                continue;
            }
            let Ok(v) = serde_json::from_str::<Value>(line) else {
                continue;
            };
            let rl = v
                .pointer("/payload/rate_limits")
                .or_else(|| v.get("rate_limits"));
            if let Some(rl_obj) = rl {
                if let Some(parsed) =
                    parse_codex_rate_limits_inner(rl_obj, now_ts, "本地 Codex 会话额度", true)
                {
                    return Some(parsed);
                }
            }
        }
    }
    None
}

/// Live JSON-RPC query via `codex app-server` (`initialize` + `initialized` + `account/rateLimits/read`).
fn query_codex_app_server_rate_limits(bin: &Path, now_ts: i64) -> Option<ProviderQuota> {
    let mut child = Command::new(bin)
        .arg("app-server")
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::null())
        .spawn()
        .ok()?;

    // Keep stdin open until we receive the id=2 response (or time out),
    // otherwise codex app-server sees EOF and exits before replying.
    let mut stdin = child.stdin.take();
    if let Some(ref mut writer) = stdin {
        let _ = writeln!(
            writer,
            r#"{{"jsonrpc":"2.0","id":1,"method":"initialize","params":{{"clientInfo":{{"name":"hive-desktop","version":"0.1.0"}}}}}}"#
        );
        let _ = writeln!(
            writer,
            r#"{{"jsonrpc":"2.0","method":"initialized","params":{{}}}}"#
        );
        let _ = writeln!(
            writer,
            r#"{{"jsonrpc":"2.0","id":2,"method":"account/rateLimits/read","params":{{}}}}"#
        );
        let _ = writer.flush();
    }

    let stdout = child.stdout.take()?;
    let (tx, rx) = std::sync::mpsc::channel();
    std::thread::spawn(move || {
        let reader = BufReader::new(stdout);
        for line in reader.lines().flatten() {
            let Ok(v) = serde_json::from_str::<Value>(&line) else {
                continue;
            };
            if v.get("id").and_then(|x| x.as_i64()) == Some(2) {
                let _ = tx.send(v);
                break;
            }
        }
    });

    let val_opt = rx.recv_timeout(Duration::from_millis(4500)).ok();
    drop(stdin);
    let _ = child.kill();
    let _ = child.wait();

    let val = val_opt?;
    let rl = val
        .pointer("/result/rateLimitsByLimitId/codex")
        .or_else(|| val.pointer("/result/rateLimits"))
        .or_else(|| val.pointer("/result/rate_limits"))
        .or_else(|| val.get("result"))?;
    parse_codex_rate_limits_inner(rl, now_ts, "codex app-server 实时额度", false)
}

fn read_claude_oauth_token(home_dir: &Path) -> Option<String> {
    // 1. macOS Keychain (`Claude Code-credentials`)
    #[cfg(target_os = "macos")]
    {
        if let Some(raw) = run_command_with_timeout(
            Path::new("/usr/bin/security"),
            &["find-generic-password", "-s", "Claude Code-credentials", "-w"],
            &[],
            Duration::from_secs(3),
        ) {
            if let Ok(v) = serde_json::from_str::<Value>(raw.trim()) {
                if let Some(tok) = v
                    .pointer("/claudeAiOauth/accessToken")
                    .and_then(|x| x.as_str())
                    .map(str::trim)
                    .filter(|s| !s.is_empty())
                {
                    return Some(tok.to_string());
                }
            }
        }
    }
    // 2. Credentials file fallback (`~/.claude/.credentials.json`)
    let cred_path = home_dir.join(".claude/.credentials.json");
    if let Ok(raw) = std::fs::read_to_string(&cred_path) {
        if let Ok(v) = serde_json::from_str::<Value>(&raw) {
            if let Some(tok) = v
                .pointer("/claudeAiOauth/accessToken")
                .and_then(|x| x.as_str())
                .map(str::trim)
                .filter(|s| !s.is_empty())
            {
                return Some(tok.to_string());
            }
        }
    }
    None
}

pub fn parse_claude_oauth_usage_json(raw: &str, now_ts: i64) -> Option<ProviderQuota> {
    let v: Value = serde_json::from_str(raw.trim()).ok()?;
    let mut windows = Vec::new();
    let mut main_weekly_pct: Option<f32> = None;
    let mut fallback_weekly_pct: Option<f32> = None;

    for (key, label, is_weekly) in [
        ("seven_day", "周额度窗口", true),
        ("five_hour", "5小时窗口", false),
        ("seven_day_sonnet", "Sonnet 周额度", true),
        ("seven_day_opus", "Opus 周额度", true),
    ] {
        let Some(obj) = v.get(key).filter(|x| x.is_object()) else {
            continue;
        };
        let Some(util) = obj
            .get("utilization")
            .or_else(|| obj.get("used_percentage"))
            .and_then(|x| x.as_f64())
        else {
            continue;
        };
        let reset_raw = obj
            .get("resets_at")
            .and_then(|x| x.as_str())
            .unwrap_or("");
        let used_pct = util.clamp(0.0, 100.0) as f32;
        if key == "seven_day" {
            main_weekly_pct = Some(used_pct);
        } else if is_weekly {
            fallback_weekly_pct = Some(fallback_weekly_pct.map_or(used_pct, |cur| cur.max(used_pct)));
        }
        windows.push(QuotaWindow {
            label: label.to_string(),
            used_pct,
            reset_at: format_reset_rfc3339(reset_raw, now_ts),
        });
    }
    if windows.is_empty() {
        return None;
    }
    let chosen = main_weekly_pct
        .or(fallback_weekly_pct)
        .unwrap_or(windows[0].used_pct);
    let primary_used_pct = Some(chosen.round().clamp(0.0, 100.0) as u8);
    Some(ProviderQuota {
        id: "claude",
        name: "Claude Code",
        short_tag: "Cl",
        installed: true,
        primary_used_pct,
        windows,
        account: String::new(),
        note: "Anthropic OAuth 实时额度".to_string(),
    })
}

fn fetch_agy_quota(home_dir: &Path, now_ts: i64) -> ProviderQuota {
    let agy_account = detect_agent_account("agy", home_dir).unwrap_or_default();
    if let Some(agy_bin) = find_cli_binary("agy") {
        let parsed = run_command_with_timeout(
            &agy_bin,
            &["--no-server", "usage", "--json"],
            &[("AGY_CLI_DISABLE_AUTO_UPDATE", "true")],
            Duration::from_secs(30),
        )
        .or_else(|| {
            run_command_with_timeout(
                &agy_bin,
                &["usage", "--json"],
                &[("AGY_CLI_DISABLE_AUTO_UPDATE", "true")],
                Duration::from_secs(30),
            )
        })
        .and_then(|out| parse_agy_usage_json(&out, now_ts));
        match parsed {
            Some(mut q) => {
                q.account = agy_account;
                q
            }
            None => ProviderQuota {
                id: "agy",
                name: "Antigravity",
                short_tag: "A",
                installed: true,
                primary_used_pct: None,
                windows: Vec::new(),
                account: agy_account,
                note: "已安装 · 暂未获取到额度数据（可点击刷新重试）".to_string(),
            },
        }
    } else {
        ProviderQuota {
            id: "agy",
            name: "Antigravity",
            short_tag: "A",
            installed: false,
            primary_used_pct: None,
            windows: Vec::new(),
            account: agy_account,
            note: "未安装 agy CLI".to_string(),
        }
    }
}

fn fetch_codex_quota(home_dir: &Path, now_ts: i64) -> ProviderQuota {
    let codex_account = detect_agent_account("codex", home_dir).unwrap_or_default();
    let codex_bin = find_cli_binary("codex");

    // Prefer live RPC via `codex app-server` so reset/updated weekly usage is always fresh;
    // fall back to local session logs (with stale-window expiration) when offline or unavailable.
    if let Some(ref bin) = codex_bin {
        if let Some(mut q) = query_codex_app_server_rate_limits(bin, now_ts) {
            q.account = codex_account;
            return q;
        }
    }
    if let Some(mut q) = scan_codex_local_rate_limits(home_dir, now_ts) {
        q.installed = codex_bin.is_some();
        q.account = codex_account;
        return q;
    }

    if codex_bin.is_some() {
        ProviderQuota {
            id: "codex",
            name: "Codex",
            short_tag: "C",
            installed: true,
            primary_used_pct: None,
            windows: Vec::new(),
            account: codex_account,
            note: "已安装 · 暂无最近额度记录".to_string(),
        }
    } else {
        ProviderQuota {
            id: "codex",
            name: "Codex",
            short_tag: "C",
            installed: false,
            primary_used_pct: None,
            windows: Vec::new(),
            account: codex_account,
            note: "未安装 codex CLI".to_string(),
        }
    }
}

fn fetch_claude_quota(home_dir: &Path, now_ts: i64) -> ProviderQuota {
    let installed = find_cli_binary("claude").is_some();
    let account = detect_agent_account("claude", home_dir).unwrap_or_default();

    if let Some(tok) = read_claude_oauth_token(home_dir) {
        let auth_hdr = format!("Authorization: Bearer {tok}");
        if let Some(body) = run_command_with_timeout(
            Path::new("/usr/bin/curl"),
            &[
                "-sS",
                "--max-time",
                "8",
                "-H",
                &auth_hdr,
                "-H",
                "anthropic-beta: oauth-2025-04-20",
                "-H",
                "Accept: application/json",
                "https://api.anthropic.com/api/oauth/usage",
            ],
            &[],
            Duration::from_secs(10),
        ) {
            if let Some(mut q) = parse_claude_oauth_usage_json(&body, now_ts) {
                q.installed = installed;
                q.account = account;
                return q;
            }
        }
    }

    let note = if !installed {
        "未安装 claude CLI".to_string()
    } else if account.starts_with("API ·") {
        format!("当前使用自定义网关 ({account}) · 无 OAuth 订阅限额")
    } else {
        "已安装 · 未检测到 OAuth 订阅凭证".to_string()
    };

    ProviderQuota {
        id: "claude",
        name: "Claude Code",
        short_tag: "Cl",
        installed,
        primary_used_pct: None,
        windows: Vec::new(),
        account,
        note,
    }
}

/// Collects real LLM quota snapshots across the primary 3 providers (`agy`, `codex`, `claude`)
/// concurrently while preserving a deterministic order so the bottom status bar always renders
/// their official icons + weekly used %.
/// Designed to run exclusively on a background thread so the GPUI UI never blocks.
pub fn fetch_all_llm_quotas(home_dir: &Path) -> LlmQuotaSnapshot {
    let now_ts = chrono::Utc::now().timestamp();
    let (agy, codex, claude) = std::thread::scope(|s| {
        let h_agy = s.spawn(|| fetch_agy_quota(home_dir, now_ts));
        let h_codex = s.spawn(|| fetch_codex_quota(home_dir, now_ts));
        let h_claude = s.spawn(|| fetch_claude_quota(home_dir, now_ts));
        (
            h_agy.join().expect("agy quota thread panicked"),
            h_codex.join().expect("codex quota thread panicked"),
            h_claude.join().expect("claude quota thread panicked"),
        )
    });

    LlmQuotaSnapshot {
        providers: vec![agy, codex, claude],
        updated_at: now_ts,
        loading: false,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_parse_agy_usage_json_prefers_weekly_over_5h() {
        let sample = r#"{
            "command": {
                "data": {
                    "groups": [
                        {
                            "name": "Gemini Models",
                            "windows": [
                                {"id": "gemini-5h", "remaining_fraction": 0.71, "reset_time": "2026-12-26T18:00:00Z"},
                                {"id": "gemini-weekly", "remaining_fraction": 0.85, "reset_time": "2026-12-30T00:00:00Z"}
                            ]
                        },
                        {
                            "name": "Claude and GPT models",
                            "windows": [
                                {"id": "3p-5h", "remaining_fraction": 0.98, "reset_time": "2026-12-26T18:00:00Z"}
                            ]
                        }
                    ]
                }
            }
        }"#;
        let now = 1798300000;
        let q = parse_agy_usage_json(sample, now).expect("should parse agy usage json");
        assert_eq!(q.id, "agy");
        assert_eq!(q.primary_used_pct, Some(15));
        assert_eq!(q.windows.len(), 3);
        assert_eq!(q.windows[0].label, "Gemini · 周额度");
        assert!((q.windows[0].used_pct - 15.0).abs() < 0.1);
        assert_eq!(q.windows[1].label, "Gemini · 5h");
        assert!((q.windows[1].used_pct - 29.0).abs() < 0.1);
        assert_eq!(q.windows[2].label, "Claude/GPT · 5h");
        assert!((q.windows[2].used_pct - 2.0).abs() < 0.1);
    }

    #[test]
    fn test_parse_agy_usage_json_real_cli_buckets_schema() {
        let sample = r#"{
            "command": {
                "name": "usage",
                "data": {
                    "groups": [
                        {
                            "name": "Gemini Models",
                            "buckets": [
                                {"id": "gemini-weekly", "name": "Weekly Limit Remaining", "window": "weekly", "remaining_fraction": 0.4522, "reset_time": "2026-12-31T08:15:16Z"},
                                {"id": "gemini-5h", "name": "Five Hour Limit Remaining", "window": "5h", "remaining_fraction": 0.8633, "reset_time": "2026-12-27T07:05:46Z"}
                            ]
                        },
                        {
                            "name": "Claude and GPT models",
                            "buckets": [
                                {"id": "3p-weekly", "name": "Weekly Limit Remaining", "window": "weekly", "remaining_fraction": 0.4324, "reset_time": "2026-12-28T00:52:48Z"},
                                {"id": "3p-5h", "name": "Five Hour Limit Remaining", "window": "5h", "remaining_fraction": 1}
                            ]
                        }
                    ]
                }
            }
        }"#;
        let now = 1798354800;
        let q = parse_agy_usage_json(sample, now).expect("should parse real agy buckets json");
        assert_eq!(q.primary_used_pct, Some(55));
        assert_eq!(q.windows.len(), 4);
        assert_eq!(q.windows[0].label, "Gemini · 周额度");
        assert_eq!(q.windows[0].used_pct.round() as u8, 55);
        assert_eq!(q.windows[1].label, "Gemini · 5h");
        assert_eq!(q.windows[1].used_pct.round() as u8, 14);
        assert_eq!(q.windows[2].label, "Claude/GPT · 周额度");
        assert_eq!(q.windows[2].used_pct.round() as u8, 57);
        assert_eq!(q.windows[3].label, "Claude/GPT · 5h");
        assert_eq!(q.windows[3].used_pct.round() as u8, 0);
    }

    #[test]
    fn test_scan_codex_local_rate_limits_prefers_weekly_and_expires_stale() {
        let tmp = tempfile::tempdir().unwrap();
        let sess_dir = tmp.path().join(".codex/sessions/2026/12/26");
        std::fs::create_dir_all(&sess_dir).unwrap();

        // Case A: primary (5h, 8%) + secondary (weekly 10080m, 14.6%) -> weekly 15%
        std::fs::write(
            sess_dir.join("rollout-test.jsonl"),
            concat!(
                r#"{"type":"session_meta","payload":{"id":"s1","cwd":"/tmp"}}"#,
                "\n",
                r#"{"type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":8.0,"window_minutes":300,"resets_at":1798310000},"secondary":{"used_percent":14.6,"window_minutes":10080,"resets_at":1798900000}}}}"#,
                "\n"
            ),
        )
        .unwrap();

        let q = scan_codex_local_rate_limits(tmp.path(), 1798300000)
            .expect("should parse codex rate_limits");
        assert_eq!(q.id, "codex");
        assert_eq!(q.primary_used_pct, Some(15));
        assert_eq!(q.windows.len(), 2);
        assert_eq!(q.windows[0].label, "周额度窗口");
        assert_eq!(q.windows[1].label, "5小时窗口");

        // Case B: single weekly primary window (windowDurationMins = 10080, usedPercent = 0)
        let rpc_rl: Value = serde_json::from_str(
            r#"{"primary":{"usedPercent":0,"windowDurationMins":10080,"resetsAt":1798952743},"secondary":null}"#,
        )
        .unwrap();
        let q_single = parse_codex_rate_limits_value(&rpc_rl, 1798355000, "live")
            .expect("should parse single weekly window");
        assert_eq!(q_single.primary_used_pct, Some(0));
        assert_eq!(q_single.windows.len(), 1);
        assert_eq!(q_single.windows[0].label, "周额度窗口");

        // Case C: stale local session record whose resets_at <= now_ts resets to 0%
        let q_expired = scan_codex_local_rate_limits(tmp.path(), 1798950000)
            .expect("should parse expired local rate_limits");
        assert_eq!(q_expired.primary_used_pct, Some(0));
        assert_eq!(q_expired.windows[0].reset_at, "已重置");
    }

    #[test]
    fn test_parse_claude_oauth_usage_json_prefers_seven_day_weekly() {
        let sample = r#"{
            "five_hour": {"utilization": 14.0, "resets_at": "2026-12-27T12:00:00Z"},
            "seven_day": {"utilization": 37.2, "resets_at": "2026-12-31T00:00:00Z"}
        }"#;
        let q = parse_claude_oauth_usage_json(sample, 1798354800)
            .expect("should parse claude oauth usage");
        assert_eq!(q.id, "claude");
        assert_eq!(q.primary_used_pct, Some(37));
        assert_eq!(q.windows.len(), 2);
        assert_eq!(q.windows[0].label, "周额度窗口");
        assert_eq!(q.windows[1].label, "5小时窗口");
    }
}
