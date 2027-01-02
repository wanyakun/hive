use parking_lot::Mutex;
use serde::{Deserialize, Serialize};
use std::collections::BTreeMap;
use std::time::{Duration, Instant};

pub const PROXY_ENV_KEYS: &[&str] = &[
    "HTTP_PROXY",
    "http_proxy",
    "HTTPS_PROXY",
    "https_proxy",
    "ALL_PROXY",
    "all_proxy",
    "NO_PROXY",
    "no_proxy",
];

const DEFAULT_LOCAL_BYPASS: &[&str] = &["127.0.0.1", "localhost", "::1"];
const SYSTEM_PROXY_CACHE_TTL: Duration = Duration::from_secs(3);

#[derive(Debug, Clone, Copy, Serialize, Deserialize, PartialEq, Eq, Default)]
#[serde(rename_all = "kebab-case")]
pub enum NetworkProxyMode {
    #[default]
    Auto,
    Custom,
    Direct,
}

impl NetworkProxyMode {
    pub const ALL: &'static [NetworkProxyMode] = &[
        NetworkProxyMode::Auto,
        NetworkProxyMode::Custom,
        NetworkProxyMode::Direct,
    ];

    pub fn display_name(self) -> &'static str {
        match self {
            NetworkProxyMode::Auto => "自动 (跟随系统)",
            NetworkProxyMode::Custom => "自定义代理",
            NetworkProxyMode::Direct => "直连 (禁用代理)",
        }
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct NetworkProxyPrefs {
    #[serde(default)]
    pub mode: NetworkProxyMode,
    #[serde(default)]
    pub proxy_url: String,
    #[serde(default)]
    pub bypass_rules: String,
    #[serde(default = "default_true")]
    pub inject_into_terminals: bool,
}

fn default_true() -> bool {
    true
}

impl Default for NetworkProxyPrefs {
    fn default() -> Self {
        Self {
            mode: NetworkProxyMode::Auto,
            proxy_url: String::new(),
            bypass_rules: String::new(),
            inject_into_terminals: true,
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ProxySource {
    Direct,
    Custom,
    InheritedEnv,
    SystemMacos,
    SystemWindows,
    SystemLinuxGnome,
    SystemLinuxKde,
    SystemPacOnly,
    InvalidCustom,
    None,
}

impl ProxySource {
    pub fn label(&self) -> &'static str {
        match self {
            ProxySource::Direct => "直连模式（已清除代理变量）",
            ProxySource::Custom => "Hive 自定义代理",
            ProxySource::InheritedEnv => "继承环境变量",
            ProxySource::SystemMacos => "macOS 系统代理 (scutil)",
            ProxySource::SystemWindows => "Windows 系统代理 (注册表)",
            ProxySource::SystemLinuxGnome => "Linux 系统代理 (GNOME)",
            ProxySource::SystemLinuxKde => "Linux 系统代理 (KDE)",
            ProxySource::SystemPacOnly => "仅检测到系统 PAC 脚本",
            ProxySource::InvalidCustom => "自定义代理地址格式无效",
            ProxySource::None => "未检测到代理（直连）",
        }
    }
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct SystemProxySnapshot {
    pub source_kind: Option<SystemProxyKind>,
    pub http_proxy: Option<String>,
    pub https_proxy: Option<String>,
    pub all_proxy: Option<String>,
    pub no_proxy: Vec<String>,
    pub pac_url: Option<String>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
#[allow(dead_code)]
pub enum SystemProxyKind {
    Macos,
    Windows,
    LinuxGnome,
    LinuxKde,
}

impl SystemProxySnapshot {
    pub fn has_any_proxy(&self) -> bool {
        self.http_proxy.is_some() || self.https_proxy.is_some() || self.all_proxy.is_some()
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ResolvedProxy {
    pub source: ProxySource,
    pub http_proxy: Option<String>,
    pub https_proxy: Option<String>,
    pub all_proxy: Option<String>,
    pub no_proxy: String,
    pub pac_url: Option<String>,
    pub error: Option<String>,
}

impl ResolvedProxy {
    pub fn summary_url(&self) -> Option<&str> {
        self.https_proxy
            .as_deref()
            .or(self.http_proxy.as_deref())
            .or(self.all_proxy.as_deref())
    }

    pub fn is_active(&self) -> bool {
        self.summary_url().is_some()
    }

    /// Returns `(key, value)` pairs to pass to child process / `hive-pty-host`.
    /// Empty string for a proxy key signals `env_remove` in both `pty_host` and local spawn.
    pub fn to_env_pairs(&self) -> Vec<(String, String)> {
        if self.source == ProxySource::Direct {
            return PROXY_ENV_KEYS
                .iter()
                .map(|k| ((*k).to_string(), String::new()))
                .collect();
        }
        if !self.is_active() {
            return Vec::new();
        }
        let mut pairs = Vec::with_capacity(8);
        if let Some(ref http) = self.http_proxy {
            pairs.push(("HTTP_PROXY".to_string(), http.clone()));
            pairs.push(("http_proxy".to_string(), http.clone()));
        }
        if let Some(ref https) = self.https_proxy {
            pairs.push(("HTTPS_PROXY".to_string(), https.clone()));
            pairs.push(("https_proxy".to_string(), https.clone()));
        }
        if let Some(ref all) = self.all_proxy {
            pairs.push(("ALL_PROXY".to_string(), all.clone()));
            pairs.push(("all_proxy".to_string(), all.clone()));
        }
        if !self.no_proxy.is_empty() {
            pairs.push(("NO_PROXY".to_string(), self.no_proxy.clone()));
            pairs.push(("no_proxy".to_string(), self.no_proxy.clone()));
        }
        pairs
    }
}

pub fn is_proxy_env_key(key: &str) -> bool {
    matches!(
        key.to_ascii_lowercase().as_str(),
        "http_proxy" | "https_proxy" | "all_proxy" | "no_proxy"
    )
}

/// Validates and normalizes a user-supplied proxy URL.
/// Supports `http`, `https`, `socks`, `socks4`, `socks5`, `socks5h`.
/// Bare `host:port` is normalized to `http://host:port`.
pub fn normalize_proxy_url(raw: &str) -> Result<String, String> {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return Ok(String::new());
    }
    if trimmed.len() > 2048 {
        return Err("代理地址过长（最多 2048 个字符）".to_string());
    }
    if trimmed.chars().any(|c| c.is_whitespace() || c.is_control()) {
        return Err("代理地址不能包含空格或换行符".to_string());
    }
    let candidate = if trimmed.contains("://") {
        trimmed.to_string()
    } else {
        format!("http://{trimmed}")
    };
    let parsed = url::Url::parse(&candidate)
        .map_err(|_| "请输入有效的代理地址，例如 http://127.0.0.1:7897".to_string())?;
    let scheme = parsed.scheme().to_ascii_lowercase();
    if !matches!(
        scheme.as_str(),
        "http" | "https" | "socks" | "socks4" | "socks5" | "socks5h"
    ) {
        return Err("仅支持 http、https、socks、socks4、socks5、socks5h 协议".to_string());
    }
    let host = parsed
        .host_str()
        .filter(|h| !h.is_empty())
        .ok_or_else(|| "代理地址必须包含主机名或 IP".to_string())?;
    let mut out = format!("{scheme}://");
    if !parsed.username().is_empty() || parsed.password().is_some() {
        out.push_str(parsed.username());
        if let Some(pass) = parsed.password() {
            out.push(':');
            out.push_str(pass);
        }
        out.push('@');
    }
    out.push_str(host);
    if let Some(port) = parsed.port() {
        out.push(':');
        out.push_str(&port.to_string());
    }
    Ok(out)
}

pub fn normalize_bypass_rules(raw: &str) -> Vec<String> {
    let mut out = Vec::new();
    for part in raw.split(|c: char| matches!(c, ',' | ';' | '\n' | '\r') || c.is_whitespace()) {
        let token = part.trim();
        if token.is_empty() {
            continue;
        }
        if token.eq_ignore_ascii_case("<local>") {
            for local in DEFAULT_LOCAL_BYPASS {
                if !out.iter().any(|x: &String| x.eq_ignore_ascii_case(local)) {
                    out.push((*local).to_string());
                }
            }
            continue;
        }
        let cleaned = if let Some(rest) = token.strip_prefix("*.") {
            format!(".{rest}")
        } else {
            token.to_string()
        };
        if !out.iter().any(|x| x.eq_ignore_ascii_case(&cleaned)) {
            out.push(cleaned);
        }
    }
    out
}

pub fn merge_no_proxy_lists(lists: &[&[String]], include_local_defaults: bool) -> String {
    let mut out: Vec<String> = Vec::new();
    if include_local_defaults {
        for local in DEFAULT_LOCAL_BYPASS {
            out.push((*local).to_string());
        }
    }
    for list in lists {
        for item in *list {
            for cleaned in normalize_bypass_rules(item) {
                if !out.iter().any(|x| x.eq_ignore_ascii_case(&cleaned)) {
                    out.push(cleaned);
                }
            }
        }
    }
    out.join(",")
}

struct CachedSystemProxy {
    fetched_at: Instant,
    snapshot: SystemProxySnapshot,
}

static SYSTEM_PROXY_CACHE: Mutex<Option<CachedSystemProxy>> = Mutex::new(None);

pub fn detect_system_proxy(force_refresh: bool) -> SystemProxySnapshot {
    if !force_refresh {
        let guard = SYSTEM_PROXY_CACHE.lock();
        if let Some(ref cached) = *guard
            && cached.fetched_at.elapsed() < SYSTEM_PROXY_CACHE_TTL
        {
            return cached.snapshot.clone();
        }
    }
    let snapshot = probe_system_proxy_uncached();
    let mut guard = SYSTEM_PROXY_CACHE.lock();
    *guard = Some(CachedSystemProxy {
        fetched_at: Instant::now(),
        snapshot: snapshot.clone(),
    });
    snapshot
}

fn probe_system_proxy_uncached() -> SystemProxySnapshot {
    #[cfg(target_os = "macos")]
    {
        return probe_macos_scutil_proxy();
    }
    #[cfg(target_os = "windows")]
    {
        return probe_windows_registry_proxy();
    }
    #[cfg(target_os = "linux")]
    {
        return probe_linux_desktop_proxy();
    }
    #[allow(unreachable_code)]
    SystemProxySnapshot::default()
}

#[cfg(target_os = "macos")]
fn probe_macos_scutil_proxy() -> SystemProxySnapshot {
    use std::process::{Command, Stdio};
    let output = Command::new("/usr/sbin/scutil")
        .arg("--proxy")
        .stdin(Stdio::null())
        .stderr(Stdio::null())
        .output();
    match output {
        Ok(out) if out.status.success() => {
            let text = String::from_utf8_lossy(&out.stdout);
            parse_macos_scutil_proxy(&text)
        }
        _ => SystemProxySnapshot::default(),
    }
}

pub fn parse_macos_scutil_proxy(raw: &str) -> SystemProxySnapshot {
    let mut kv: BTreeMap<String, String> = BTreeMap::new();
    let mut exceptions: Vec<String> = Vec::new();
    let mut in_exceptions = false;

    for line in raw.lines() {
        let trimmed = line.trim();
        if in_exceptions {
            if trimmed == "}" {
                in_exceptions = false;
                continue;
            }
            if let Some((_, val)) = trimmed.split_once(':') {
                let v = val.trim();
                if !v.is_empty() {
                    exceptions.push(v.to_string());
                }
            }
            continue;
        }
        if trimmed.starts_with("ExceptionsList") && trimmed.contains('{') {
            in_exceptions = true;
            continue;
        }
        if let Some((k, v)) = trimmed.split_once(':') {
            kv.insert(k.trim().to_string(), v.trim().to_string());
        }
    }

    let enabled = |key: &str| kv.get(key).map(|v| v == "1").unwrap_or(false);
    let make_url = |scheme: &str, host_key: &str, port_key: &str| -> Option<String> {
        let host = kv.get(host_key)?.trim();
        if host.is_empty() {
            return None;
        }
        let port = kv
            .get(port_key)
            .map(|s| s.trim())
            .filter(|s| !s.is_empty() && *s != "0");
        let host_fmt = if host.contains(':') && !host.starts_with('[') {
            format!("[{host}]")
        } else {
            host.to_string()
        };
        Some(match port {
            Some(p) => format!("{scheme}://{host_fmt}:{p}"),
            None => format!("{scheme}://{host_fmt}"),
        })
    };

    let http_proxy = if enabled("HTTPEnable") {
        make_url("http", "HTTPProxy", "HTTPPort")
    } else {
        None
    };
    // Note: macOS HTTPSProxy is an HTTP CONNECT proxy endpoint (e.g. Clash/Mihomo 127.0.0.1:7897),
    // so its proxy URL scheme is `http://`.
    let https_proxy = if enabled("HTTPSEnable") {
        make_url("http", "HTTPSProxy", "HTTPSPort")
    } else {
        None
    };
    let socks_proxy = if enabled("SOCKSEnable") {
        make_url("socks5", "SOCKSProxy", "SOCKSPort")
    } else {
        None
    };
    let pac_url = if enabled("ProxyAutoConfigEnable") {
        kv.get("ProxyAutoConfigURLString")
            .map(|s| s.trim().to_string())
            .filter(|s| !s.is_empty())
    } else {
        None
    };

    let eff_http = http_proxy.clone().or_else(|| https_proxy.clone());
    let eff_https = https_proxy.clone().or_else(|| http_proxy.clone());
    let eff_all = socks_proxy
        .clone()
        .or_else(|| eff_https.clone())
        .or_else(|| eff_http.clone());

    let mut snap = SystemProxySnapshot {
        source_kind: None,
        http_proxy: eff_http,
        https_proxy: eff_https,
        all_proxy: eff_all,
        no_proxy: exceptions,
        pac_url,
    };
    if snap.has_any_proxy() || snap.pac_url.is_some() {
        snap.source_kind = Some(SystemProxyKind::Macos);
    }
    snap
}

#[cfg(target_os = "windows")]
fn probe_windows_registry_proxy() -> SystemProxySnapshot {
    use std::process::{Command, Stdio};
    let output = Command::new("reg")
        .args([
            "query",
            r"HKCU\Software\Microsoft\Windows\CurrentVersion\Internet Settings",
        ])
        .stdin(Stdio::null())
        .stderr(Stdio::null())
        .output();
    match output {
        Ok(out) if out.status.success() => {
            let text = String::from_utf8_lossy(&out.stdout);
            parse_windows_reg_proxy(&text)
        }
        _ => SystemProxySnapshot::default(),
    }
}

pub fn parse_windows_reg_proxy(raw: &str) -> SystemProxySnapshot {
    let mut proxy_enable = false;
    let mut proxy_server = String::new();
    let mut proxy_override = String::new();
    let mut pac_url: Option<String> = None;

    for line in raw.lines() {
        let trimmed = line.trim();
        if trimmed.is_empty() {
            continue;
        }
        let mut parts = trimmed.split_whitespace();
        let Some(name) = parts.next() else { continue };
        let Some(_reg_type) = parts.next() else {
            continue;
        };
        let rest: String = parts.collect::<Vec<_>>().join(" ");
        match name.to_ascii_lowercase().as_str() {
            "proxyenable" => {
                proxy_enable = rest == "0x1" || rest == "1";
            }
            "proxyserver" => {
                proxy_server = rest;
            }
            "proxyoverride" => {
                proxy_override = rest;
            }
            "autoconfigurl" => {
                if !rest.is_empty() {
                    pac_url = Some(rest);
                }
            }
            _ => {}
        }
    }

    let mut snap = SystemProxySnapshot {
        pac_url,
        ..Default::default()
    };

    if proxy_enable && !proxy_server.trim().is_empty() {
        if proxy_server.contains('=') {
            for entry in proxy_server.split(';') {
                let entry = entry.trim();
                if let Some((proto, addr)) = entry.split_once('=') {
                    let addr = addr.trim();
                    if addr.is_empty() {
                        continue;
                    }
                    match proto.trim().to_ascii_lowercase().as_str() {
                        "http" => {
                            if let Ok(u) = normalize_proxy_url(addr) {
                                snap.http_proxy = Some(u);
                            }
                        }
                        "https" => {
                            if let Ok(u) = normalize_proxy_url(addr) {
                                snap.https_proxy = Some(u);
                            }
                        }
                        "socks" | "socks5" => {
                            let with_scheme = if addr.contains("://") {
                                addr.to_string()
                            } else {
                                format!("socks5://{addr}")
                            };
                            if let Ok(u) = normalize_proxy_url(&with_scheme) {
                                snap.all_proxy = Some(u);
                            }
                        }
                        _ => {}
                    }
                }
            }
        } else if let Ok(u) = normalize_proxy_url(&proxy_server) {
            snap.http_proxy = Some(u.clone());
            snap.https_proxy = Some(u.clone());
            snap.all_proxy = Some(u);
        }

        if snap.http_proxy.is_none() {
            snap.http_proxy = snap.https_proxy.clone();
        }
        if snap.https_proxy.is_none() {
            snap.https_proxy = snap.http_proxy.clone();
        }
        if snap.all_proxy.is_none() {
            snap.all_proxy = snap
                .https_proxy
                .clone()
                .or_else(|| snap.http_proxy.clone());
        }
        if !proxy_override.trim().is_empty() {
            snap.no_proxy = normalize_bypass_rules(&proxy_override);
        }
    }

    if snap.has_any_proxy() || snap.pac_url.is_some() {
        snap.source_kind = Some(SystemProxyKind::Windows);
    }
    snap
}

#[cfg(target_os = "linux")]
fn probe_linux_desktop_proxy() -> SystemProxySnapshot {
    if let Some(snap) = probe_linux_gnome_proxy() {
        return snap;
    }
    if let Ok(home) = std::env::var("HOME") {
        let kde_path = std::path::PathBuf::from(home).join(".config/kioslaverc");
        if let Ok(raw) = std::fs::read_to_string(&kde_path) {
            let snap = parse_linux_kde_kioslaverc(&raw);
            if snap.has_any_proxy() || snap.pac_url.is_some() {
                return snap;
            }
        }
    }
    SystemProxySnapshot::default()
}

#[cfg(target_os = "linux")]
fn probe_linux_gnome_proxy() -> Option<SystemProxySnapshot> {
    use std::process::{Command, Stdio};
    let gget = |schema: &str, key: &str| -> Option<String> {
        let out = Command::new("gsettings")
            .args(["get", schema, key])
            .stdin(Stdio::null())
            .stderr(Stdio::null())
            .output()
            .ok()?;
        if !out.status.success() {
            return None;
        }
        Some(String::from_utf8_lossy(&out.stdout).trim().to_string())
    };

    let mode = gget("org.gnome.system.proxy", "mode")?;
    let clean_mode = mode.trim_matches('\'');
    if clean_mode == "auto" {
        let pac = gget("org.gnome.system.proxy", "autoconfig-url")
            .map(|s| s.trim_matches('\'').trim().to_string())
            .filter(|s| !s.is_empty());
        if pac.is_some() {
            return Some(SystemProxySnapshot {
                source_kind: Some(SystemProxyKind::LinuxGnome),
                pac_url: pac,
                ..Default::default()
            });
        }
        return None;
    }
    if clean_mode != "manual" {
        return None;
    }

    let read_endpoint = |sub: &str, scheme: &str| -> Option<String> {
        let schema = format!("org.gnome.system.proxy.{sub}");
        let host = gget(&schema, "host")?
            .trim_matches('\'')
            .trim()
            .to_string();
        if host.is_empty() {
            return None;
        }
        let port = gget(&schema, "port")
            .and_then(|s| s.trim().parse::<u16>().ok())
            .unwrap_or(0);
        if port > 0 {
            Some(format!("{scheme}://{host}:{port}"))
        } else {
            Some(format!("{scheme}://{host}"))
        }
    };

    let http_proxy = read_endpoint("http", "http");
    let https_proxy = read_endpoint("https", "http");
    let socks_proxy = read_endpoint("socks", "socks5");
    let ignore_hosts = gget("org.gnome.system.proxy", "ignore-hosts")
        .map(|s| parse_gnome_string_list(&s))
        .unwrap_or_default();

    let eff_http = http_proxy.clone().or_else(|| https_proxy.clone());
    let eff_https = https_proxy.clone().or_else(|| http_proxy.clone());
    let eff_all = socks_proxy
        .or_else(|| eff_https.clone())
        .or_else(|| eff_http.clone());

    let snap = SystemProxySnapshot {
        source_kind: Some(SystemProxyKind::LinuxGnome),
        http_proxy: eff_http,
        https_proxy: eff_https,
        all_proxy: eff_all,
        no_proxy: ignore_hosts,
        pac_url: None,
    };
    if snap.has_any_proxy() {
        Some(snap)
    } else {
        None
    }
}

pub fn parse_gnome_string_list(raw: &str) -> Vec<String> {
    let trimmed = raw
        .trim()
        .trim_start_matches("@as")
        .trim()
        .trim_start_matches('[')
        .trim_end_matches(']');
    let mut out = Vec::new();
    for item in trimmed.split(',') {
        let s = item.trim().trim_matches('\'').trim_matches('"').trim();
        if !s.is_empty() {
            out.push(s.to_string());
        }
    }
    out
}

pub fn parse_linux_kde_kioslaverc(raw: &str) -> SystemProxySnapshot {
    let mut in_section = false;
    let mut proxy_type = 0i32;
    let mut http_raw = String::new();
    let mut https_raw = String::new();
    let mut socks_raw = String::new();
    let mut no_proxy_raw = String::new();
    let mut pac_raw = String::new();

    for line in raw.lines() {
        let trimmed = line.trim();
        if trimmed.is_empty() || trimmed.starts_with('#') || trimmed.starts_with(';') {
            continue;
        }
        if trimmed.starts_with('[') && trimmed.ends_with(']') {
            in_section = trimmed.eq_ignore_ascii_case("[Proxy Settings]");
            continue;
        }
        if !in_section {
            continue;
        }
        if let Some((k, v)) = trimmed.split_once('=') {
            let val = v.trim();
            match k.trim() {
                "ProxyType" => proxy_type = val.parse().unwrap_or(0),
                "httpProxy" => http_raw = val.to_string(),
                "httpsProxy" => https_raw = val.to_string(),
                "socksProxy" => socks_raw = val.to_string(),
                "NoProxyFor" => no_proxy_raw = val.to_string(),
                "Proxy Config Script" => pac_raw = val.to_string(),
                _ => {}
            }
        }
    }

    let parse_kde_addr = |val: &str, default_scheme: &str| -> Option<String> {
        let trimmed = val.trim();
        if trimmed.is_empty() {
            return None;
        }
        // KDE stores `http://127.0.0.1 7897` with a space before the port.
        let normalized = if let Some((left, right)) = trimmed.rsplit_once(' ')
            && right.chars().all(|c| c.is_ascii_digit())
            && !left.trim().is_empty()
        {
            format!("{}:{right}", left.trim())
        } else {
            trimmed.to_string()
        };
        let with_scheme = if normalized.contains("://") {
            normalized
        } else {
            format!("{default_scheme}://{normalized}")
        };
        normalize_proxy_url(&with_scheme).ok()
    };

    if proxy_type == 2 && !pac_raw.is_empty() {
        return SystemProxySnapshot {
            source_kind: Some(SystemProxyKind::LinuxKde),
            pac_url: Some(pac_raw),
            ..Default::default()
        };
    }
    if proxy_type != 1 {
        return SystemProxySnapshot::default();
    }

    let http_proxy = parse_kde_addr(&http_raw, "http");
    let https_proxy = parse_kde_addr(&https_raw, "http");
    let socks_proxy = parse_kde_addr(&socks_raw, "socks5");

    let eff_http = http_proxy.clone().or_else(|| https_proxy.clone());
    let eff_https = https_proxy.clone().or_else(|| http_proxy.clone());
    let eff_all = socks_proxy
        .or_else(|| eff_https.clone())
        .or_else(|| eff_http.clone());

    let mut snap = SystemProxySnapshot {
        source_kind: None,
        http_proxy: eff_http,
        https_proxy: eff_https,
        all_proxy: eff_all,
        no_proxy: normalize_bypass_rules(&no_proxy_raw),
        pac_url: None,
    };
    if snap.has_any_proxy() {
        snap.source_kind = Some(SystemProxyKind::LinuxKde);
    }
    snap
}

fn read_inherited_env_proxy() -> Option<(Option<String>, Option<String>, Option<String>, Vec<String>)>
{
    let get_pair = |upper: &str, lower: &str| -> Option<String> {
        std::env::var(upper)
            .ok()
            .filter(|s| !s.trim().is_empty())
            .or_else(|| std::env::var(lower).ok().filter(|s| !s.trim().is_empty()))
            .map(|s| s.trim().to_string())
    };
    let http = get_pair("HTTP_PROXY", "http_proxy");
    let https = get_pair("HTTPS_PROXY", "https_proxy");
    let all = get_pair("ALL_PROXY", "all_proxy");
    if http.is_none() && https.is_none() && all.is_none() {
        return None;
    }
    let no_proxy = get_pair("NO_PROXY", "no_proxy")
        .map(|s| normalize_bypass_rules(&s))
        .unwrap_or_default();
    Some((http, https, all, no_proxy))
}

/// Resolves the effective global network proxy according to `prefs`, inherited process env,
/// and live OS system proxy settings.
pub fn resolve_network_proxy(prefs: &NetworkProxyPrefs, force_refresh: bool) -> ResolvedProxy {
    match prefs.mode {
        NetworkProxyMode::Direct => ResolvedProxy {
            source: ProxySource::Direct,
            http_proxy: None,
            https_proxy: None,
            all_proxy: None,
            no_proxy: String::new(),
            pac_url: None,
            error: None,
        },
        NetworkProxyMode::Custom => {
            if prefs.proxy_url.trim().is_empty() {
                return ResolvedProxy {
                    source: ProxySource::None,
                    http_proxy: None,
                    https_proxy: None,
                    all_proxy: None,
                    no_proxy: String::new(),
                    pac_url: None,
                    error: None,
                };
            }
            match normalize_proxy_url(&prefs.proxy_url) {
                Ok(url) => {
                    let user_bypass = normalize_bypass_rules(&prefs.bypass_rules);
                    let no_proxy = merge_no_proxy_lists(&[&user_bypass], true);
                    ResolvedProxy {
                        source: ProxySource::Custom,
                        http_proxy: Some(url.clone()),
                        https_proxy: Some(url.clone()),
                        all_proxy: Some(url),
                        no_proxy,
                        pac_url: None,
                        error: None,
                    }
                }
                Err(err) => ResolvedProxy {
                    source: ProxySource::InvalidCustom,
                    http_proxy: None,
                    https_proxy: None,
                    all_proxy: None,
                    no_proxy: String::new(),
                    pac_url: None,
                    error: Some(err),
                },
            }
        }
        NetworkProxyMode::Auto => {
            let user_bypass = normalize_bypass_rules(&prefs.bypass_rules);
            if let Some((http, https, all, env_no_proxy)) = read_inherited_env_proxy() {
                let eff_http = http.clone().or_else(|| https.clone()).or_else(|| all.clone());
                let eff_https = https.clone().or_else(|| http.clone()).or_else(|| all.clone());
                let eff_all = all.or_else(|| eff_https.clone()).or_else(|| eff_http.clone());
                let no_proxy = merge_no_proxy_lists(&[&env_no_proxy, &user_bypass], true);
                return ResolvedProxy {
                    source: ProxySource::InheritedEnv,
                    http_proxy: eff_http,
                    https_proxy: eff_https,
                    all_proxy: eff_all,
                    no_proxy,
                    pac_url: None,
                    error: None,
                };
            }

            let sys = detect_system_proxy(force_refresh);
            if sys.has_any_proxy() {
                let source = match sys.source_kind {
                    Some(SystemProxyKind::Macos) => ProxySource::SystemMacos,
                    Some(SystemProxyKind::Windows) => ProxySource::SystemWindows,
                    Some(SystemProxyKind::LinuxGnome) => ProxySource::SystemLinuxGnome,
                    Some(SystemProxyKind::LinuxKde) => ProxySource::SystemLinuxKde,
                    None => ProxySource::None,
                };
                let no_proxy = merge_no_proxy_lists(&[&sys.no_proxy, &user_bypass], true);
                return ResolvedProxy {
                    source,
                    http_proxy: sys.http_proxy,
                    https_proxy: sys.https_proxy,
                    all_proxy: sys.all_proxy,
                    no_proxy,
                    pac_url: sys.pac_url,
                    error: None,
                };
            }

            if sys.pac_url.is_some() {
                return ResolvedProxy {
                    source: ProxySource::SystemPacOnly,
                    http_proxy: None,
                    https_proxy: None,
                    all_proxy: None,
                    no_proxy: String::new(),
                    pac_url: sys.pac_url,
                    error: None,
                };
            }

            ResolvedProxy {
                source: ProxySource::None,
                http_proxy: None,
                https_proxy: None,
                all_proxy: None,
                no_proxy: String::new(),
                pac_url: None,
                error: None,
            }
        }
    }
}

/// Merges layered environment variables in strict priority order:
/// 1. Global Hive network proxy (`Auto` / `Custom` / `Direct`)
/// 2. Per-agent explicit `agent_env_pairs` (if it sets any proxy key, both uppercase and lowercase
///    forms are mirrored and override global proxy)
/// 3. Hive runtime variables (`runtime_env_pairs`)
///
/// On Windows, keys are deduplicated case-insensitively; on Unix, proxy keys are mirrored in both
/// UPPERCASE and lowercase so Go/Rust/Python/Node CLIs all see the same value.
pub fn build_layered_env_pairs(
    proxy: &ResolvedProxy,
    agent_env_pairs: &[(String, String)],
    runtime_env_pairs: &[(String, String)],
) -> Vec<(String, String)> {
    let mut out: Vec<(String, String)> = Vec::new();

    let upsert = |list: &mut Vec<(String, String)>, key: String, val: String| {
        if key.trim().is_empty() {
            return;
        }
        #[cfg(target_os = "windows")]
        let eq = |a: &str, b: &str| a.eq_ignore_ascii_case(b);
        #[cfg(not(target_os = "windows"))]
        let eq = |a: &str, b: &str| a == b;

        if let Some(existing) = list.iter_mut().find(|(k, _)| eq(k, &key)) {
            existing.0 = key;
            existing.1 = val;
        } else {
            list.push((key, val));
        }
    };

    // Layer 1: Global Hive network proxy
    for (k, v) in proxy.to_env_pairs() {
        upsert(&mut out, k, v);
    }

    // Layer 2: Per-agent custom env vars (highest user priority; mirror proxy key casing)
    for (k, v) in agent_env_pairs {
        let key = k.trim();
        if key.is_empty() {
            continue;
        }
        if is_proxy_env_key(key) {
            let upper = key.to_ascii_uppercase();
            let lower = key.to_ascii_lowercase();
            upsert(&mut out, upper, v.clone());
            #[cfg(not(target_os = "windows"))]
            upsert(&mut out, lower, v.clone());
            #[cfg(target_os = "windows")]
            let _ = lower;
        } else {
            upsert(&mut out, key.to_string(), v.clone());
        }
    }

    // Layer 3: Hive runtime metadata variables
    for (k, v) in runtime_env_pairs {
        upsert(&mut out, k.clone(), v.clone());
    }

    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_normalize_proxy_url() {
        assert_eq!(
            normalize_proxy_url("127.0.0.1:7897").unwrap(),
            "http://127.0.0.1:7897"
        );
        assert_eq!(
            normalize_proxy_url("socks5://127.0.0.1:7898").unwrap(),
            "socks5://127.0.0.1:7898"
        );
        assert_eq!(
            normalize_proxy_url("http://user:pass@proxy.local:8080/").unwrap(),
            "http://user:pass@proxy.local:8080"
        );
        assert!(normalize_proxy_url("ftp://127.0.0.1:21").is_err());
        assert!(normalize_proxy_url("http://127.0.0.1:7897 bad").is_err());
    }

    #[test]
    fn test_parse_macos_scutil_proxy() {
        let sample = r#"
<dictionary> {
  ExceptionsList : <array> {
    0 : 192.168.0.0/16
    1 : *.local
    2 : localhost
  }
  HTTPEnable : 1
  HTTPPort : 7897
  HTTPProxy : 127.0.0.1
  HTTPSEnable : 1
  HTTPSPort : 7897
  HTTPSProxy : 127.0.0.1
  SOCKSEnable : 1
  SOCKSPort : 7897
  SOCKSProxy : 127.0.0.1
}
"#;
        let snap = parse_macos_scutil_proxy(sample);
        assert_eq!(snap.source_kind, Some(SystemProxyKind::Macos));
        assert_eq!(snap.http_proxy.as_deref(), Some("http://127.0.0.1:7897"));
        assert_eq!(snap.https_proxy.as_deref(), Some("http://127.0.0.1:7897"));
        assert_eq!(snap.all_proxy.as_deref(), Some("socks5://127.0.0.1:7897"));
        assert_eq!(
            merge_no_proxy_lists(&[&snap.no_proxy], true),
            "127.0.0.1,localhost,::1,192.168.0.0/16,.local"
        );
    }

    #[test]
    fn test_parse_windows_reg_proxy_single_and_per_scheme() {
        let single = r#"
HKEY_CURRENT_USER\Software\Microsoft\Windows\CurrentVersion\Internet Settings
    ProxyEnable    REG_DWORD    0x1
    ProxyServer    REG_SZ    127.0.0.1:7897
    ProxyOverride    REG_SZ    localhost;127.*;*.corp.local;<local>
"#;
        let snap = parse_windows_reg_proxy(single);
        assert_eq!(snap.source_kind, Some(SystemProxyKind::Windows));
        assert_eq!(snap.http_proxy.as_deref(), Some("http://127.0.0.1:7897"));
        assert_eq!(snap.https_proxy.as_deref(), Some("http://127.0.0.1:7897"));
        assert_eq!(snap.all_proxy.as_deref(), Some("http://127.0.0.1:7897"));
        assert!(snap.no_proxy.iter().any(|x| x == ".corp.local"));

        let per_scheme = r#"
    ProxyEnable    REG_DWORD    0x1
    ProxyServer    REG_SZ    http=10.0.0.2:8080;https=10.0.0.2:8443;socks=10.0.0.2:1080
"#;
        let snap2 = parse_windows_reg_proxy(per_scheme);
        assert_eq!(snap2.http_proxy.as_deref(), Some("http://10.0.0.2:8080"));
        assert_eq!(snap2.https_proxy.as_deref(), Some("http://10.0.0.2:8443"));
        assert_eq!(snap2.all_proxy.as_deref(), Some("socks5://10.0.0.2:1080"));
    }

    #[test]
    fn test_parse_linux_kde_and_gnome() {
        let kde = r#"
[Proxy Settings]
ProxyType=1
httpProxy=http://127.0.0.1 7897
httpsProxy=http://127.0.0.1 7897
socksProxy=socks://127.0.0.1 7898
NoProxyFor=localhost,127.0.0.1,*.internal
"#;
        let snap = parse_linux_kde_kioslaverc(kde);
        assert_eq!(snap.source_kind, Some(SystemProxyKind::LinuxKde));
        assert_eq!(snap.http_proxy.as_deref(), Some("http://127.0.0.1:7897"));
        assert_eq!(snap.all_proxy.as_deref(), Some("socks://127.0.0.1:7898"));
        assert!(snap.no_proxy.iter().any(|x| x == ".internal"));

        assert_eq!(
            parse_gnome_string_list("['localhost', '127.0.0.0/8', '::1']"),
            vec!["localhost", "127.0.0.0/8", "::1"]
        );
    }

    #[test]
    fn test_layered_env_agent_override_and_direct_clear() {
        let custom = ResolvedProxy {
            source: ProxySource::Custom,
            http_proxy: Some("http://127.0.0.1:7897".into()),
            https_proxy: Some("http://127.0.0.1:7897".into()),
            all_proxy: Some("http://127.0.0.1:7897".into()),
            no_proxy: "127.0.0.1,localhost,::1".into(),
            pac_url: None,
            error: None,
        };
        let agent_env = vec![
            ("HTTPS_PROXY".to_string(), "http://127.0.0.1:9999".to_string()),
            ("CUSTOM_FLAG".to_string(), "1".to_string()),
        ];
        let runtime_env = vec![("HIVE_SESSION_ID".to_string(), "hs_1".to_string())];
        let merged = build_layered_env_pairs(&custom, &agent_env, &runtime_env);

        let get = |k: &str| {
            merged
                .iter()
                .find(|(ek, _)| ek == k)
                .map(|(_, v)| v.as_str())
        };
        assert_eq!(get("HTTPS_PROXY"), Some("http://127.0.0.1:9999"));
        #[cfg(not(target_os = "windows"))]
        assert_eq!(get("https_proxy"), Some("http://127.0.0.1:9999"));
        assert_eq!(get("HTTP_PROXY"), Some("http://127.0.0.1:7897"));
        assert_eq!(get("CUSTOM_FLAG"), Some("1"));
        assert_eq!(get("HIVE_SESSION_ID"), Some("hs_1"));

        let direct = ResolvedProxy {
            source: ProxySource::Direct,
            http_proxy: None,
            https_proxy: None,
            all_proxy: None,
            no_proxy: String::new(),
            pac_url: None,
            error: None,
        };
        let cleared = build_layered_env_pairs(&direct, &[], &[]);
        assert_eq!(
            cleared
                .iter()
                .find(|(k, _)| k == "HTTPS_PROXY")
                .map(|(_, v)| v.as_str()),
            Some("")
        );
    }
}
