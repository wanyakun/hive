use std::collections::HashSet;
use std::path::{Path, PathBuf};

use serde_json::Value;

use crate::theme::{AgentUserConfig, DesktopPrefs};

#[derive(Debug, Clone, Copy)]
pub struct AgentSpec {
    pub id: &'static str,
    pub display_name: &'static str,
    pub detect_cmds: &'static [&'static str],
    pub resume_kind: ResumeKind,
    pub permission_auto_flag: &'static str,
    pub permission_full_flag: &'static str,
    #[allow(dead_code)]
    pub description: &'static str,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ResumeKind {
    FlagResume,      // `<bin> --resume <id>`
    SubcmdResume,    // `<bin> resume <id>`
    GenericResume,   // `<bin> --resume <id>`
}

/// Built-in catalog of mainstream local AI Agent CLIs for automatic host discovery.
pub const AGENT_SPECS: &[AgentSpec] = &[
    AgentSpec {
        id: "agy",
        display_name: "Antigravity",
        detect_cmds: &["agy"],
        resume_kind: ResumeKind::FlagResume,
        permission_auto_flag: "--mode auto",
        permission_full_flag: "--dangerously-skip-permissions",
        description: "Google Antigravity CLI",
    },
    AgentSpec {
        id: "codex",
        display_name: "Codex",
        detect_cmds: &["codex"],
        resume_kind: ResumeKind::SubcmdResume,
        permission_auto_flag: "--full-auto",
        permission_full_flag: "--dangerously-bypass-approvals-and-sandbox",
        description: "OpenAI Codex CLI",
    },
    AgentSpec {
        id: "claude",
        display_name: "Claude Code",
        detect_cmds: &["claude"],
        resume_kind: ResumeKind::FlagResume,
        permission_auto_flag: "--permission-mode acceptEdits",
        permission_full_flag: "--dangerously-skip-permissions",
        description: "Anthropic Claude Code CLI",
    },
    AgentSpec {
        id: "grok",
        display_name: "Grok",
        detect_cmds: &["grok"],
        resume_kind: ResumeKind::GenericResume,
        permission_auto_flag: "",
        permission_full_flag: "",
        description: "xAI Grok CLI",
    },
    AgentSpec {
        id: "gemini",
        display_name: "Gemini CLI",
        detect_cmds: &["gemini"],
        resume_kind: ResumeKind::FlagResume,
        permission_auto_flag: "--approval-mode auto_edit",
        permission_full_flag: "--yolo",
        description: "Google Gemini CLI",
    },
    AgentSpec {
        id: "opencode",
        display_name: "OpenCode",
        detect_cmds: &["opencode", "opencode2"],
        resume_kind: ResumeKind::FlagResume,
        permission_auto_flag: "",
        permission_full_flag: "",
        description: "OpenCode Terminal Agent",
    },
    AgentSpec {
        id: "acp",
        display_name: "ACP Agent",
        detect_cmds: &["acp-agent"],
        resume_kind: ResumeKind::FlagResume,
        permission_auto_flag: "",
        permission_full_flag: "",
        description: "Agent Client Protocol (JSON-RPC stdio)",
    },
    AgentSpec {
        id: "cursor",
        display_name: "Cursor Agent",
        detect_cmds: &["cursor-agent"],
        resume_kind: ResumeKind::FlagResume,
        permission_auto_flag: "",
        permission_full_flag: "--force",
        description: "Cursor CLI Agent",
    },
    AgentSpec {
        id: "aider",
        display_name: "Aider",
        detect_cmds: &["aider"],
        resume_kind: ResumeKind::GenericResume,
        permission_auto_flag: "--yes-always",
        permission_full_flag: "--yes-always",
        description: "Aider AI Pair Programming CLI",
    },
    AgentSpec {
        id: "goose",
        display_name: "Goose",
        detect_cmds: &["goose"],
        resume_kind: ResumeKind::GenericResume,
        permission_auto_flag: "",
        permission_full_flag: "",
        description: "Block Goose CLI Agent",
    },
    AgentSpec {
        id: "amp",
        display_name: "Amp",
        detect_cmds: &["amp"],
        resume_kind: ResumeKind::GenericResume,
        permission_auto_flag: "",
        permission_full_flag: "",
        description: "Sourcegraph Amp CLI",
    },
    AgentSpec {
        id: "kimi",
        display_name: "Kimi Code",
        detect_cmds: &["kimi", "kimi-code"],
        resume_kind: ResumeKind::GenericResume,
        permission_auto_flag: "",
        permission_full_flag: "--yolo",
        description: "Moonshot Kimi Code CLI",
    },
    AgentSpec {
        id: "copilot",
        display_name: "GitHub Copilot",
        detect_cmds: &["copilot"],
        resume_kind: ResumeKind::GenericResume,
        permission_auto_flag: "",
        permission_full_flag: "--allow-all-tools",
        description: "GitHub Copilot CLI",
    },
    AgentSpec {
        id: "droid",
        display_name: "Droid",
        detect_cmds: &["droid"],
        resume_kind: ResumeKind::GenericResume,
        permission_auto_flag: "",
        permission_full_flag: "",
        description: "Factory Droid CLI",
    },
    AgentSpec {
        id: "qwen",
        display_name: "Qwen Code",
        detect_cmds: &["qwen"],
        resume_kind: ResumeKind::FlagResume,
        permission_auto_flag: "",
        permission_full_flag: "--yolo",
        description: "Alibaba Qwen Code CLI",
    },
    AgentSpec {
        id: "kilo",
        display_name: "Kilocode",
        detect_cmds: &["kilo"],
        resume_kind: ResumeKind::GenericResume,
        permission_auto_flag: "",
        permission_full_flag: "",
        description: "Kilo Code CLI",
    },
    AgentSpec {
        id: "kiro",
        display_name: "Kiro",
        detect_cmds: &["kiro-cli"],
        resume_kind: ResumeKind::GenericResume,
        permission_auto_flag: "",
        permission_full_flag: "",
        description: "AWS Kiro CLI",
    },
    AgentSpec {
        id: "cline",
        display_name: "Cline",
        detect_cmds: &["cline"],
        resume_kind: ResumeKind::GenericResume,
        permission_auto_flag: "",
        permission_full_flag: "",
        description: "Cline CLI Agent",
    },
    AgentSpec {
        id: "trae",
        display_name: "Trae CLI",
        detect_cmds: &["traecli"],
        resume_kind: ResumeKind::GenericResume,
        permission_auto_flag: "",
        permission_full_flag: "",
        description: "Trae Terminal CLI",
    },
    AgentSpec {
        id: "codebuddy",
        display_name: "CodeBuddy",
        detect_cmds: &["codebuddy", "cbc"],
        resume_kind: ResumeKind::GenericResume,
        permission_auto_flag: "",
        permission_full_flag: "",
        description: "Tencent CodeBuddy CLI",
    },
    AgentSpec {
        id: "vibe",
        display_name: "Mistral Vibe",
        detect_cmds: &["vibe", "mistral-vibe"],
        resume_kind: ResumeKind::GenericResume,
        permission_auto_flag: "",
        permission_full_flag: "",
        description: "Mistral Vibe CLI",
    },
];

#[derive(Debug, Clone)]
pub struct DiscoveredAgent {
    pub id: &'static str,
    pub display_name: &'static str,
    pub detect_cmd: &'static str,
    #[allow(dead_code)]
    pub description: &'static str,
    pub installed: bool,
    pub enabled: bool,
    pub resolved_path: Option<String>,
    pub account: Option<String>,
    pub config: AgentUserConfig,
}

pub fn find_agent_spec(id: &str) -> Option<&'static AgentSpec> {
    let lower = id.trim().to_ascii_lowercase();
    let norm = match lower.as_str() {
        "antigravity" => "agy",
        "claude-code" | "claude-agent-teams" => "claude",
        "gemini-cli" => "gemini",
        "opencode2" | "open-code" => "opencode",
        "acp-agent" | "acp-cli" => "acp",
        "cursor-agent" => "cursor",
        "qwen-code" => "qwen",
        "mistral-vibe" => "vibe",
        other => other,
    };
    AGENT_SPECS.iter().find(|s| s.id == norm)
}

pub fn agent_display_name(id: &str) -> String {
    if let Some(spec) = find_agent_spec(id) {
        spec.display_name.to_string()
    } else {
        id.to_string()
    }
}

pub fn normalize_agent_driver_id(id: &str) -> String {
    if let Some(spec) = find_agent_spec(id) {
        spec.id.to_string()
    } else {
        id.trim().to_ascii_lowercase()
    }
}

pub fn drivers_match(a: &str, b: &str) -> bool {
    let na = normalize_agent_driver_id(a);
    let nb = normalize_agent_driver_id(b);
    !na.is_empty() && na == nb
}

/// Collects an exhaustive list of CLI executable search directories, including Node/Rust/Python
/// version managers (`~/.nvm/versions/node/*/bin`, `~/.volta/bin`, `~/.fnm`, `~/.bun/bin`,
/// `~/.local/bin`, Homebrew) so Finder-launched macOS bundles discover every installed CLI.
pub fn collect_all_cli_search_dirs() -> Vec<PathBuf> {
    let mut dirs = Vec::new();
    let mut seen: HashSet<PathBuf> = HashSet::new();
    let mut push_dir = |p: PathBuf| {
        if p.is_dir() && seen.insert(p.clone()) {
            dirs.push(p);
        }
    };

    if let Ok(home) = std::env::var("HOME") {
        let h = PathBuf::from(&home);
        for rel in [
            ".local/bin",
            ".volta/bin",
            ".bun/bin",
            ".cargo/bin",
            "go/bin",
            ".npm-global/bin",
            ".pnpm-global/bin",
            "Library/pnpm",
            ".fnm/current/bin",
            ".asdf/shims",
            ".mise/shims",
            ".pyenv/shims",
            "bin",
        ] {
            push_dir(h.join(rel));
        }

        // Scan `~/.nvm/versions/node/*/bin` sorted newest version first
        let nvm_nodes = h.join(".nvm/versions/node");
        if let Ok(rd) = std::fs::read_dir(&nvm_nodes) {
            let mut versions: Vec<PathBuf> = rd
                .flatten()
                .map(|e| e.path().join("bin"))
                .filter(|p| p.is_dir())
                .collect();
            versions.sort();
            versions.reverse();
            for v in versions {
                push_dir(v);
            }
        }
    }

    for fixed in [
        "/opt/homebrew/bin",
        "/opt/homebrew/sbin",
        "/usr/local/bin",
        "/usr/local/sbin",
        "/usr/bin",
        "/bin",
        "/usr/sbin",
        "/sbin",
    ] {
        push_dir(PathBuf::from(fixed));
    }

    if let Ok(path_env) = std::env::var("PATH") {
        for dir in std::env::split_paths(&path_env) {
            push_dir(dir);
        }
    }

    dirs
}

const HIVE_PATH_MARKER_START: &str = "__HIVE_PATH_START__";
const HIVE_PATH_MARKER_END: &str = "__HIVE_PATH_END__";

/// Extracts the `$PATH` payload enclosed between `__HIVE_PATH_START__` and `__HIVE_PATH_END__`,
/// ignoring any interactive shell banner text printed by `.zshrc`.
pub fn extract_marked_shell_path(raw: &str) -> Option<String> {
    let start = raw.find(HIVE_PATH_MARKER_START)?;
    let rest = &raw[start + HIVE_PATH_MARKER_START.len()..];
    let end = rest.find(HIVE_PATH_MARKER_END)?;
    let val = rest[..end].trim();
    if val.is_empty() {
        None
    } else {
        Some(val.to_string())
    }
}

#[cfg(unix)]
fn probe_user_login_shell_path() -> Option<String> {
    use std::io::Read;
    use std::process::{Command, Stdio};
    use std::time::{Duration, Instant};

    let shell = std::env::var("SHELL")
        .ok()
        .map(|s| s.trim().to_string())
        .filter(|s| !s.is_empty() && Path::new(s).is_file())
        .unwrap_or_else(|| {
            for cand in ["/bin/zsh", "/bin/bash", "/bin/sh"] {
                if Path::new(cand).is_file() {
                    return cand.to_string();
                }
            }
            "/bin/sh".to_string()
        });

    let mut child = Command::new(&shell)
        .args([
            "-lic",
            "printf '__HIVE_PATH_START__%s__HIVE_PATH_END__' \"$PATH\"",
        ])
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::null())
        .spawn()
        .ok()?;

    let mut stdout_pipe = child.stdout.take()?;
    let reader_handle = std::thread::spawn(move || {
        let mut buf = String::new();
        let _ = stdout_pipe.read_to_string(&mut buf);
        buf
    });

    let deadline = Instant::now() + Duration::from_millis(2000);
    loop {
        match child.try_wait() {
            Ok(Some(_)) => break,
            Ok(None) if Instant::now() < deadline => {
                std::thread::sleep(Duration::from_millis(25));
            }
            _ => {
                let _ = child.kill();
                let _ = child.wait();
                break;
            }
        }
    }

    let raw = reader_handle.join().unwrap_or_default();
    extract_marked_shell_path(&raw)
}

#[cfg(not(unix))]
fn probe_user_login_shell_path() -> Option<String> {
    None
}

/// Resolves (once per process) a complete `PATH` combining the user's login/interactive shell
/// `$PATH` (so NVM, Homebrew, `~/.local/bin`, Volta, Bun, Cargo, Go are present even when launched
/// from macOS Finder/Spotlight/Dock) with deterministic fallback directories and existing `PATH`.
pub fn resolve_enriched_process_path() -> &'static str {
    static ENRICHED_PATH: std::sync::OnceLock<String> = std::sync::OnceLock::new();
    ENRICHED_PATH
        .get_or_init(|| {
            let mut parts: Vec<String> = Vec::new();
            let mut seen: HashSet<String> = HashSet::new();
            let mut push_entry = |dir: String, must_exist: bool| {
                let trimmed = dir.trim();
                if trimmed.is_empty() {
                    return;
                }
                if must_exist && !Path::new(trimmed).is_dir() {
                    return;
                }
                if seen.insert(trimmed.to_string()) {
                    parts.push(trimmed.to_string());
                }
            };

            if let Some(login_path) = probe_user_login_shell_path() {
                for dir in std::env::split_paths(&login_path) {
                    push_entry(dir.to_string_lossy().to_string(), true);
                }
            }
            for dir in collect_all_cli_search_dirs() {
                push_entry(dir.to_string_lossy().to_string(), true);
            }
            if let Ok(existing) = std::env::var("PATH") {
                for dir in std::env::split_paths(&existing) {
                    push_entry(dir.to_string_lossy().to_string(), false);
                }
            }

            let sep = if cfg!(windows) { ";" } else { ":" };
            parts.join(sep)
        })
        .as_str()
}

/// Enriches the GUI process's own `PATH` early in `main()` (before worker threads start) so
/// spawned `hived`, `pty-host`, CLI tools, and `git` inherit the user's full login shell `$PATH`.
pub fn bootstrap_gui_process_path() {
    #[cfg(unix)]
    {
        let enriched = resolve_enriched_process_path();
        if !enriched.is_empty() {
            // SAFETY: Called single-threaded at the very beginning of `main()` before spawning threads.
            unsafe {
                std::env::set_var("PATH", enriched);
            }
        }
    }
}

/// Detects (and caches per binary path) whether the given `codex` CLI binary supports
/// `--no-daemon` (introduced in Codex 0.17x/0.18x) so Hive interactive TUI tabs can bypass
/// any wedged global `~/.codex/app-server-control/app-server-control.sock` background daemon.
pub fn codex_binary_supports_no_daemon(bin_path: &str) -> bool {
    use std::collections::HashMap;
    use std::io::Read;
    use std::process::{Command, Stdio};
    use std::sync::{Mutex, OnceLock};
    use std::time::{Duration, Instant};

    static CACHE: OnceLock<Mutex<HashMap<String, bool>>> = OnceLock::new();
    let trimmed = bin_path.trim();
    if trimmed.is_empty() {
        return false;
    }

    let resolved = if trimmed.contains('/') {
        let p = PathBuf::from(trimmed);
        if !p.is_file() {
            return false;
        }
        p
    } else {
        let Some(p) = find_cli_binary(trimmed) else {
            return false;
        };
        p
    };
    let cache_key = resolved.to_string_lossy().to_string();

    let cache = CACHE.get_or_init(|| Mutex::new(HashMap::new()));
    if let Ok(guard) = cache.lock() {
        if let Some(&supported) = guard.get(&cache_key) {
            return supported;
        }
    }

    let supported = (|| {
        let mut child = Command::new(&resolved)
            .arg("--help")
            .env("PATH", resolve_enriched_process_path())
            .stdin(Stdio::null())
            .stdout(Stdio::piped())
            .stderr(Stdio::piped())
            .spawn()
            .ok()?;

        let mut stdout_pipe = child.stdout.take();
        let mut stderr_pipe = child.stderr.take();
        let out_handle = std::thread::spawn(move || {
            let mut s = String::new();
            if let Some(mut p) = stdout_pipe.take() {
                let _ = p.read_to_string(&mut s);
            }
            s
        });
        let err_handle = std::thread::spawn(move || {
            let mut s = String::new();
            if let Some(mut p) = stderr_pipe.take() {
                let _ = p.read_to_string(&mut s);
            }
            s
        });

        let deadline = Instant::now() + Duration::from_millis(1500);
        loop {
            match child.try_wait() {
                Ok(Some(_)) => break,
                Ok(None) if Instant::now() < deadline => {
                    std::thread::sleep(Duration::from_millis(20));
                }
                _ => {
                    let _ = child.kill();
                    let _ = child.wait();
                    break;
                }
            }
        }
        let stdout_txt = out_handle.join().unwrap_or_default();
        let stderr_txt = err_handle.join().unwrap_or_default();
        Some(stdout_txt.contains("--no-daemon") || stderr_txt.contains("--no-daemon"))
    })()
    .unwrap_or(false);

    if let Ok(mut guard) = cache.lock() {
        guard.insert(cache_key, supported);
    }
    supported
}

/// Locates any executable binary by name across all enriched search directories.
pub fn find_cli_binary(cmd_name: &str) -> Option<PathBuf> {
    let trimmed = cmd_name.trim();
    if trimmed.is_empty() {
        return None;
    }
    if trimmed.contains('/') {
        let p = PathBuf::from(trimmed);
        return p.is_file().then_some(p);
    }
    collect_all_cli_search_dirs()
        .into_iter()
        .map(|d| d.join(trimmed))
        .find(|p| p.is_file())
}

/// Discovers all 20 supported local Agent CLIs, merging user overrides (custom paths, disabled state)
/// and local account metadata. Installed agents are ordered first.
pub fn discover_all_agents(prefs: &DesktopPrefs, home_dir: &Path) -> Vec<DiscoveredAgent> {
    let search_dirs = collect_all_cli_search_dirs();
    let mut out = Vec::with_capacity(AGENT_SPECS.len());

    for spec in AGENT_SPECS {
        let user_cfg = prefs.agent_configs.get(spec.id).cloned().unwrap_or_default();
        let mut resolved: Option<String> = None;

        if !user_cfg.custom_path.trim().is_empty() {
            let expanded = expand_tilde(&user_cfg.custom_path, home_dir);
            if expanded.is_file() {
                resolved = Some(expanded.to_string_lossy().to_string());
            }
        }
        if resolved.is_none() {
            'outer: for &cmd in spec.detect_cmds {
                for dir in &search_dirs {
                    let cand = dir.join(cmd);
                    if cand.is_file() {
                        resolved = Some(cand.to_string_lossy().to_string());
                        break 'outer;
                    }
                }
            }
        }

        let installed = resolved.is_some();
        let account = if installed {
            detect_agent_account(spec.id, home_dir)
        } else {
            None
        };

        out.push(DiscoveredAgent {
            id: spec.id,
            display_name: spec.display_name,
            detect_cmd: spec.detect_cmds[0],
            description: spec.description,
            installed,
            enabled: !user_cfg.disabled,
            resolved_path: resolved,
            account,
            config: user_cfg,
        });
    }

    // Sort: installed first (preserving curated priority order within each partition)
    out.sort_by_key(|a| !a.installed);
    out
}

fn expand_tilde(raw: &str, home_dir: &Path) -> PathBuf {
    let t = raw.trim();
    if let Some(rest) = t.strip_prefix("~/") {
        home_dir.join(rest)
    } else if t == "~" {
        home_dir.to_path_buf()
    } else {
        PathBuf::from(t)
    }
}

/// Zero-dependency Base64URL decoder used strictly for local JWT payload claims (e.g. email).
fn decode_base64url(input: &str) -> Option<Vec<u8>> {
    let mut buf = Vec::with_capacity(input.len() * 3 / 4);
    let mut val: u32 = 0;
    let mut bits: i32 = -8;
    for b in input.bytes() {
        let digit = match b {
            b'A'..=b'Z' => (b - b'A') as u32,
            b'a'..=b'z' => (b - b'a' + 26) as u32,
            b'0'..=b'9' => (b - b'0' + 52) as u32,
            b'-' | b'+' => 62,
            b'_' | b'/' => 63,
            b'=' => break,
            b' ' | b'\n' | b'\r' | b'\t' => continue,
            _ => return None,
        };
        val = (val << 6) | digit;
        bits += 6;
        if bits >= 0 {
            buf.push(((val >> bits) & 0xFF) as u8);
            bits -= 8;
        }
    }
    Some(buf)
}

/// Reads the local signed-in account display string (email, plan, or API gateway host)
/// for a given agent CLI directly from local config files (0 network, 0 secrets logged).
pub fn detect_agent_account(agent_id: &str, home_dir: &Path) -> Option<String> {
    match agent_id.trim().to_ascii_lowercase().as_str() {
        "agy" | "antigravity" => {
            for rel in [
                ".gemini/antigravity-cli/antigravity-oauth-token-unified",
                ".gemini/antigravity-cli/antigravity-oauth-token",
            ] {
                let path = home_dir.join(rel);
                if let Ok(raw) = std::fs::read_to_string(&path) {
                    if let Ok(v) = serde_json::from_str::<Value>(&raw) {
                        if let Some(email) = v
                            .get("id_token_email")
                            .or_else(|| v.get("email"))
                            .and_then(|x| x.as_str())
                            .map(str::trim)
                            .filter(|s| !s.is_empty())
                        {
                            return Some(email.to_string());
                        }
                    }
                }
            }
            None
        }
        "codex" => {
            let auth_path = home_dir.join(".codex/auth.json");
            let raw = std::fs::read_to_string(&auth_path).ok()?;
            let v: Value = serde_json::from_str(&raw).ok()?;
            if let Some(id_tok) = v.pointer("/tokens/id_token").and_then(|x| x.as_str()) {
                let mut parts = id_tok.split('.');
                let _hdr = parts.next();
                if let Some(payload_b64) = parts.next() {
                    if let Some(bytes) = decode_base64url(payload_b64) {
                        if let Ok(payload) = serde_json::from_slice::<Value>(&bytes) {
                            let email = payload
                                .get("email")
                                .and_then(|x| x.as_str())
                                .map(str::trim)
                                .unwrap_or("");
                            let plan = payload
                                .pointer("/https:~1~1api.openai.com~1auth/chatgpt_plan_type")
                                .and_then(|x| x.as_str())
                                .map(str::trim)
                                .unwrap_or("");
                            if !email.is_empty() {
                                return Some(if !plan.is_empty() {
                                    format!("{email} ({plan})")
                                } else {
                                    email.to_string()
                                });
                            }
                        }
                    }
                }
            }
            if v.get("OPENAI_API_KEY")
                .and_then(|x| x.as_str())
                .map(|s| !s.trim().is_empty())
                .unwrap_or(false)
            {
                return Some("OpenAI API Key".to_string());
            }
            None
        }
        "claude" | "claude-code" => {
            if let Ok(raw) = std::fs::read_to_string(home_dir.join(".claude.json")) {
                if let Ok(v) = serde_json::from_str::<Value>(&raw) {
                    if let Some(email) = v
                        .pointer("/oauthAccount/emailAddress")
                        .and_then(|x| x.as_str())
                        .map(str::trim)
                        .filter(|s| !s.is_empty())
                    {
                        return Some(email.to_string());
                    }
                }
            }
            if let Ok(raw) = std::fs::read_to_string(home_dir.join(".claude/settings.json")) {
                if let Ok(v) = serde_json::from_str::<Value>(&raw) {
                    if let Some(base_url) = v
                        .pointer("/env/ANTHROPIC_BASE_URL")
                        .and_then(|x| x.as_str())
                        .map(str::trim)
                        .filter(|s| !s.is_empty())
                    {
                        let host = url::Url::parse(base_url)
                            .ok()
                            .and_then(|u| u.host_str().map(|s| s.to_string()))
                            .unwrap_or_else(|| base_url.to_string());
                        return Some(format!("API · {host}"));
                    }
                }
            }
            None
        }
        "grok" => {
            if home_dir.join(".grok/auth.json").is_file() {
                Some("Grok OAuth".to_string())
            } else {
                None
            }
        }
        "gemini" => {
            if home_dir.join(".gemini/oauth_creds.json").is_file() {
                Some("Google OAuth".to_string())
            } else {
                None
            }
        }
        _ => None,
    }
}

/// Model presets dynamically matched to any discovered agent CLI.
pub fn model_presets_for_agent(driver: &str) -> Vec<(String, String)> {
    match normalize_agent_driver_id(driver).as_str() {
        "agy" => vec![
            (String::new(), "默认 (继承 CLI)".into()),
            ("gemini-4-carbon-high".into(), "gemini-4-carbon-high".into()),
            ("gemini-4-neon-xhigh".into(), "gemini-4-neon-xhigh".into()),
            ("gemini-4-neon-high".into(), "gemini-4-neon-high".into()),
            ("gemini-4-helium-high".into(), "gemini-4-helium-high".into()),
        ],
        "codex" => vec![
            (String::new(), "默认 (继承 CLI)".into()),
            ("gpt-5.4".into(), "gpt-5.4".into()),
            ("gpt-5.3-codex".into(), "gpt-5.3-codex".into()),
            ("o3".into(), "o3".into()),
            ("o4-mini".into(), "o4-mini".into()),
        ],
        "claude" => vec![
            (String::new(), "默认 (继承 Claude)".into()),
            ("opus".into(), "opus".into()),
            ("sonnet".into(), "sonnet".into()),
            ("haiku".into(), "haiku".into()),
        ],
        "grok" => vec![
            ("".into(), "默认".into()),
            ("grok-4".into(), "Grok 4".into()),
            ("grok-code-fast-1".into(), "Grok Code Fast".into()),
        ],
        "gemini" => vec![
            (String::new(), "默认 (继承 Gemini)".into()),
            ("gemini-2.5-pro".into(), "Gemini 2.5 Pro".into()),
            ("gemini-2.5-flash".into(), "Gemini 2.5 Flash".into()),
        ],
        "opencode" => vec![
            (String::new(), "默认 (继承 OpenCode)".into()),
            ("anthropic/claude-sonnet-4-5".into(), "Claude Sonnet 4.5".into()),
            ("openai/gpt-5.4".into(), "OpenAI GPT-5.4".into()),
            ("google/gemini-2.5-pro".into(), "Gemini 2.5 Pro".into()),
        ],
        "acp" => vec![
            (String::new(), "默认 (ACP 协商)".into()),
            ("default".into(), "ACP Default".into()),
            ("claude-sonnet-4-5".into(), "claude-sonnet-4-5".into()),
            ("gpt-5.4".into(), "gpt-5.4".into()),
        ],
        _ => vec![("".into(), "默认".into())],
    }
}

/// Builds a shell-safe interactive resume command incorporating per-agent custom binary path,
/// permission mode flags, extra launch arguments, and environment overrides.
pub fn build_agent_resume_command(
    driver_id: &str,
    session_id: &str,
    prefs: &DesktopPrefs,
    home_dir: &Path,
) -> String {
    let spec = find_agent_spec(driver_id);
    let id_key = spec.map(|s| s.id).unwrap_or(driver_id);
    let user_cfg = prefs.agent_configs.get(id_key).cloned().unwrap_or_default();

    let bin = if !user_cfg.custom_path.trim().is_empty() {
        expand_tilde(&user_cfg.custom_path, home_dir)
            .to_string_lossy()
            .to_string()
    } else if let Some(sp) = spec {
        sp.detect_cmds
            .iter()
            .find_map(|c| find_cli_binary(c))
            .map(|p| p.to_string_lossy().to_string())
            .unwrap_or_else(|| sp.detect_cmds[0].to_string())
    } else {
        driver_id.trim().to_string()
    };

    let quoted_bin = shell_quote(&bin);
    let quoted_id = shell_quote(session_id);

    // Resolve effective permission mode: per-agent override -> global default -> none
    let eff_perm = if !user_cfg.permission_mode.trim().is_empty() {
        user_cfg.permission_mode.trim()
    } else {
        prefs.global_agent_permission.trim()
    };

    let mut extra_parts: Vec<String> = Vec::new();
    if let Some(sp) = spec {
        match eff_perm {
            "auto" if !sp.permission_auto_flag.is_empty() => {
                extra_parts.push(sp.permission_auto_flag.to_string());
            }
            "full" if !sp.permission_full_flag.is_empty() => {
                extra_parts.push(sp.permission_full_flag.to_string());
            }
            _ => {}
        }
    }
    if !user_cfg.extra_args.trim().is_empty() {
        extra_parts.push(user_cfg.extra_args.trim().to_string());
    }

    let extra_str = if extra_parts.is_empty() {
        String::new()
    } else {
        format!(" {}", extra_parts.join(" "))
    };

    let env_prefix = parse_env_prefix(&user_cfg.env_vars);
    let cmd_core = match spec.map(|s| s.resume_kind) {
        Some(ResumeKind::SubcmdResume) => format!("{quoted_bin}{extra_str} resume {quoted_id}"),
        _ => format!("{quoted_bin}{extra_str} --resume {quoted_id}"),
    };

    if env_prefix.is_empty() {
        cmd_core
    } else {
        format!("{env_prefix} {cmd_core}")
    }
}

/// Builds argv + environment pairs for launching (or natively resuming via `--resume` / `resume`)
/// a standalone interactive Agent CLI session inside any Hive Session workspace, honoring
/// per-agent custom binary paths, permission modes, extra launch arguments, multi-repo
/// `--add-dir` paths, and custom environment variables.
pub fn build_standalone_agent_argv_and_env(
    driver_id: &str,
    resume_session_id: Option<&str>,
    work_dir: &str,
    extra_dirs: &[String],
    prefs: &DesktopPrefs,
    home_dir: &Path,
) -> Result<(Vec<String>, Vec<(String, String)>), String> {
    let spec = find_agent_spec(driver_id);
    let id_key = spec.map(|s| s.id).unwrap_or(driver_id).trim();
    if id_key.is_empty() {
        return Err("未指定智能体标识".to_string());
    }
    let user_cfg = prefs.agent_configs.get(id_key).cloned().unwrap_or_default();

    let bin = if !user_cfg.custom_path.trim().is_empty() {
        expand_tilde(&user_cfg.custom_path, home_dir)
            .to_string_lossy()
            .to_string()
    } else if let Some(sp) = spec {
        sp.detect_cmds
            .iter()
            .find_map(|c| find_cli_binary(c))
            .map(|p| p.to_string_lossy().to_string())
            .unwrap_or_else(|| sp.detect_cmds[0].to_string())
    } else {
        find_cli_binary(id_key)
            .map(|p| p.to_string_lossy().to_string())
            .unwrap_or_else(|| id_key.to_string())
    };

    let mut argv = vec![bin.clone()];

    if id_key == "codex"
        && !user_cfg.extra_args.contains("--no-daemon")
        && codex_binary_supports_no_daemon(&bin)
    {
        argv.push("--no-daemon".to_string());
    }

    let eff_perm = if !user_cfg.permission_mode.trim().is_empty() {
        user_cfg.permission_mode.trim()
    } else {
        prefs.global_agent_permission.trim()
    };
    if let Some(sp) = spec {
        let perm_flags = match eff_perm {
            "auto" => sp.permission_auto_flag,
            "full" => sp.permission_full_flag,
            _ => "",
        };
        for tok in split_cli_args(perm_flags) {
            argv.push(tok);
        }
    }

    for tok in split_cli_args(&user_cfg.extra_args) {
        argv.push(tok);
    }

    let resume_id = resume_session_id
        .map(str::trim)
        .filter(|s| !s.is_empty());
    let wd = work_dir.trim();
    let wd_norm = wd.trim_end_matches('/');

    match (spec.map(|s| s.resume_kind), resume_id) {
        (Some(ResumeKind::SubcmdResume), Some(sid)) => {
            argv.push("resume".to_string());
            if id_key == "codex" {
                argv.push("--include-non-interactive".to_string());
            }
            if id_key == "codex" && !wd.is_empty() {
                argv.push("-C".to_string());
                argv.push(wd.to_string());
            }
            if matches!(id_key, "agy" | "codex" | "claude") {
                for d in extra_dirs {
                    let dt = d.trim().trim_end_matches('/');
                    if !dt.is_empty() && dt != wd_norm {
                        argv.push("--add-dir".to_string());
                        argv.push(dt.to_string());
                    }
                }
            }
            argv.push(sid.to_string());
        }
        (_, Some(sid)) => {
            argv.push("--resume".to_string());
            argv.push(sid.to_string());
            if id_key == "codex" && !wd.is_empty() {
                argv.push("-C".to_string());
                argv.push(wd.to_string());
            }
            if matches!(id_key, "agy" | "codex" | "claude") {
                for d in extra_dirs {
                    let dt = d.trim().trim_end_matches('/');
                    if !dt.is_empty() && dt != wd_norm {
                        argv.push("--add-dir".to_string());
                        argv.push(dt.to_string());
                    }
                }
            }
        }
        (_, None) => {
            if id_key == "codex" && !wd.is_empty() {
                argv.push("-C".to_string());
                argv.push(wd.to_string());
            }
            if matches!(id_key, "agy" | "codex" | "claude") {
                for d in extra_dirs {
                    let dt = d.trim().trim_end_matches('/');
                    if !dt.is_empty() && dt != wd_norm {
                        argv.push("--add-dir".to_string());
                        argv.push(dt.to_string());
                    }
                }
            }
        }
    }

    let env_pairs = parse_env_pairs(&user_cfg.env_vars);
    Ok((argv, env_pairs))
}

fn split_cli_args(raw: &str) -> Vec<String> {
    let mut out = Vec::new();
    let mut cur = String::new();
    let mut in_single = false;
    let mut in_double = false;
    let mut escaped = false;
    for ch in raw.chars() {
        if escaped {
            cur.push(ch);
            escaped = false;
            continue;
        }
        if ch == '\\' && !in_single {
            escaped = true;
            continue;
        }
        if ch == '\'' && !in_double {
            in_single = !in_single;
            continue;
        }
        if ch == '"' && !in_single {
            in_double = !in_double;
            continue;
        }
        if ch.is_whitespace() && !in_single && !in_double {
            if !cur.is_empty() {
                out.push(std::mem::take(&mut cur));
            }
            continue;
        }
        cur.push(ch);
    }
    if !cur.is_empty() {
        out.push(cur);
    }
    out
}

pub fn parse_env_pairs(raw: &str) -> Vec<(String, String)> {
    let mut out = Vec::new();
    for line in raw.lines() {
        let t = line.trim();
        if t.is_empty() || t.starts_with('#') {
            continue;
        }
        if let Some((k, v)) = t.split_once('=') {
            let key = k.trim();
            if !key.is_empty()
                && key
                    .chars()
                    .all(|c| c.is_ascii_alphanumeric() || c == '_')
            {
                out.push((key.to_string(), v.trim().to_string()));
            }
        }
    }
    out
}

fn shell_quote(s: &str) -> String {
    format!("'{}'", s.replace('\'', "'\\''"))
}

fn parse_env_prefix(raw: &str) -> String {
    let mut parts = Vec::new();
    for line in raw.lines() {
        let t = line.trim();
        if t.is_empty() || t.starts_with('#') {
            continue;
        }
        if let Some((k, v)) = t.split_once('=') {
            let key = k.trim();
            if !key.is_empty()
                && key
                    .chars()
                    .all(|c| c.is_ascii_alphanumeric() || c == '_')
            {
                parts.push(format!("{key}={}", shell_quote(v.trim())));
            }
        }
    }
    parts.join(" ")
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_catalog_contains_broad_agent_specs_and_account_detection() {
        assert!(AGENT_SPECS.len() >= 18);
        assert!(find_agent_spec("agy").is_some());
        assert!(find_agent_spec("antigravity").is_some());
        assert!(find_agent_spec("codex").is_some());
        assert!(find_agent_spec("claude").is_some());
        assert!(find_agent_spec("grok").is_some());

        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();

        // 1. Antigravity account detection
        std::fs::create_dir_all(home.join(".gemini/antigravity-cli")).unwrap();
        std::fs::write(
            home.join(".gemini/antigravity-cli/antigravity-oauth-token-unified"),
            r#"{"id_token_email":"dev@example.com","unified":true}"#,
        )
        .unwrap();
        assert_eq!(
            detect_agent_account("agy", home).as_deref(),
            Some("dev@example.com")
        );

        // 2. Codex JWT payload email + plan detection
        std::fs::create_dir_all(home.join(".codex")).unwrap();
        // Base64URL of `{"email":"coder@openai.test","https://api.openai.com/auth":{"chatgpt_plan_type":"pro"}}`
        let payload = "eyJlbWFpbCI6ImNvZGVyQG9wZW5haS50ZXN0IiwiaHR0cHM6Ly9hcGkub3BlbmFpLmNvbS9hdXRoIjp7ImNoYXRncHRfcGxhbl90eXBlIjoicHJvIn19";
        let fake_jwt = format!("eyJhbGciOiJub25lIn0.{payload}.sig");
        std::fs::write(
            home.join(".codex/auth.json"),
            format!(r#"{{"tokens":{{"id_token":"{fake_jwt}"}}}}"#),
        )
        .unwrap();
        assert_eq!(
            detect_agent_account("codex", home).as_deref(),
            Some("coder@openai.test (pro)")
        );

        // 3. Claude custom gateway detection
        std::fs::create_dir_all(home.join(".claude")).unwrap();
        std::fs::write(
            home.join(".claude/settings.json"),
            r#"{"env":{"ANTHROPIC_BASE_URL":"https://gateway.example.org/v1"}}"#,
        )
        .unwrap();
        assert_eq!(
            detect_agent_account("claude", home).as_deref(),
            Some("API · gateway.example.org")
        );
    }

    #[test]
    fn test_build_standalone_agent_argv_and_env() {
        let tmp = tempfile::tempdir().unwrap();
        let mut prefs = DesktopPrefs::default();
        prefs.global_agent_permission = "auto".into();
        prefs.agent_configs.insert(
            "codex".into(),
            AgentUserConfig {
                custom_path: "/usr/local/bin/codex-custom".into(),
                extra_args: "--model \"gpt-5.4\"".into(),
                env_vars: "FOO=bar\n# comment\nAPI_MODE=fast".into(),
                ..Default::default()
            },
        );
        let (argv, envs) = build_standalone_agent_argv_and_env(
            "codex",
            None,
            "/tmp/proj",
            &["/tmp/extra-repo".into(), "/tmp/proj".into()],
            &prefs,
            tmp.path(),
        )
        .unwrap();
        assert_eq!(
            argv,
            vec![
                "/usr/local/bin/codex-custom",
                "--full-auto",
                "--model",
                "gpt-5.4",
                "-C",
                "/tmp/proj",
                "--add-dir",
                "/tmp/extra-repo",
            ]
        );
        assert_eq!(
            envs,
            vec![
                ("FOO".to_string(), "bar".to_string()),
                ("API_MODE".to_string(), "fast".to_string()),
            ]
        );

        // Resume mode for codex uses `resume --include-non-interactive ... <id>`
        let (codex_resume, _) = build_standalone_agent_argv_and_env(
            "codex",
            Some("sess-codex-99"),
            "/tmp/proj",
            &[],
            &prefs,
            tmp.path(),
        )
        .unwrap();
        assert_eq!(
            codex_resume,
            vec![
                "/usr/local/bin/codex-custom",
                "--full-auto",
                "--model",
                "gpt-5.4",
                "resume",
                "--include-non-interactive",
                "-C",
                "/tmp/proj",
                "sess-codex-99",
            ]
        );

        // Resume mode for agy uses `--resume <id>`
        prefs.agent_configs.insert(
            "agy".into(),
            AgentUserConfig {
                custom_path: "/usr/local/bin/agy".into(),
                ..Default::default()
            },
        );
        let (agy_resume, _) = build_standalone_agent_argv_and_env(
            "antigravity",
            Some("conv-agy-42"),
            "/tmp/proj",
            &["/tmp/extra".into()],
            &prefs,
            tmp.path(),
        )
        .unwrap();
        assert_eq!(
            agy_resume,
            vec![
                "/usr/local/bin/agy",
                "--mode",
                "auto",
                "--resume",
                "conv-agy-42",
                "--add-dir",
                "/tmp/extra",
            ]
        );
        assert!(drivers_match("agy", "antigravity"));
        assert!(drivers_match("claude", "claude-code"));
    }

    #[test]
    fn test_six_first_class_drivers_catalog_and_presets() {
        for (id, expected_name, expected_cmd) in [
            ("agy", "Antigravity", "agy"),
            ("codex", "Codex", "codex"),
            ("claude", "Claude Code", "claude"),
            ("gemini", "Gemini CLI", "gemini"),
            ("opencode", "OpenCode", "opencode"),
            ("acp", "ACP Agent", "acp-agent"),
        ] {
            let spec = find_agent_spec(id).unwrap_or_else(|| panic!("missing spec for {id}"));
            assert_eq!(spec.id, id);
            assert_eq!(spec.display_name, expected_name);
            assert_eq!(spec.detect_cmds[0], expected_cmd);
        }

        // Alias normalization for gemini / opencode / acp
        assert_eq!(find_agent_spec("gemini-cli").unwrap().id, "gemini");
        assert_eq!(find_agent_spec("opencode2").unwrap().id, "opencode");
        assert_eq!(find_agent_spec("open-code").unwrap().id, "opencode");
        assert_eq!(find_agent_spec("acp-agent").unwrap().id, "acp");
        assert!(drivers_match("acp", "acp-agent"));
        assert!(drivers_match("opencode", "opencode2"));
        assert_eq!(find_agent_spec("acp").unwrap().resume_kind, ResumeKind::FlagResume);
        assert_eq!(
            find_agent_spec("acp").unwrap().description,
            "Agent Client Protocol (JSON-RPC stdio)"
        );

        // Friendly model presets for opencode and acp (including alias lookups)
        let oc_presets = model_presets_for_agent("opencode");
        assert!(oc_presets.len() >= 3);
        assert_eq!(oc_presets[0].0, "");
        assert!(oc_presets.iter().any(|(v, _)| v.contains("claude")));
        assert_eq!(model_presets_for_agent("opencode2"), oc_presets);

        let acp_presets = model_presets_for_agent("acp");
        assert!(acp_presets.len() >= 3);
        assert_eq!(acp_presets[0].0, "");
        assert!(acp_presets.iter().any(|(v, _)| v == "default"));
        assert_eq!(model_presets_for_agent("acp-agent"), acp_presets);
    }

    #[test]
    fn test_extract_marked_shell_path_and_enriched_path() {
        let noisy = "Oh My Zsh notice\n__HIVE_PATH_START__/Users/test/.nvm/versions/node/v22.21.1/bin:/opt/homebrew/bin:/usr/bin__HIVE_PATH_END__\ndone\n";
        assert_eq!(
            extract_marked_shell_path(noisy).as_deref(),
            Some("/Users/test/.nvm/versions/node/v22.21.1/bin:/opt/homebrew/bin:/usr/bin")
        );
        assert_eq!(extract_marked_shell_path("no marker output"), None);

        let enriched = resolve_enriched_process_path();
        assert!(!enriched.is_empty());
        #[cfg(unix)]
        assert!(enriched.contains("/usr/bin"));
    }

    #[cfg(unix)]
    #[test]
    fn test_codex_binary_supports_no_daemon_injection() {
        use std::os::unix::fs::PermissionsExt;

        let tmp = tempfile::tempdir().unwrap();
        let mock_codex = tmp.path().join("mock-codex");
        std::fs::write(
            &mock_codex,
            "#!/bin/sh\necho '      --no-daemon  Run without the shared background server'\n",
        )
        .unwrap();
        std::fs::set_permissions(&mock_codex, std::fs::Permissions::from_mode(0o755)).unwrap();
        let mock_path = mock_codex.to_string_lossy().to_string();

        assert!(codex_binary_supports_no_daemon(&mock_path));
        assert!(!codex_binary_supports_no_daemon("/nonexistent/codex-missing-bin"));

        let mut prefs = DesktopPrefs::default();
        prefs.agent_configs.insert(
            "codex".into(),
            AgentUserConfig {
                custom_path: mock_path.clone(),
                ..Default::default()
            },
        );
        let (argv, _) = build_standalone_agent_argv_and_env(
            "codex",
            Some("sess-42"),
            "/tmp/proj",
            &[],
            &prefs,
            tmp.path(),
        )
        .unwrap();
        assert_eq!(argv[0], mock_path);
        assert_eq!(argv[1], "--no-daemon");
        assert!(argv.iter().any(|a| a == "resume"));
    }
}
