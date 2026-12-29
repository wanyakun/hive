use std::collections::{HashMap, HashSet};
use std::path::Path;
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::{SystemTime, UNIX_EPOCH};

use gpui::{
    ClipboardItem, Context, CursorStyle, Entity, FontWeight, Global, IntoElement, MouseButton,
    SharedString, div, prelude::*, px,
};
use serde::{Deserialize, Deserializer, Serialize};
use serde_json::{Value, json};

use crate::icons::{UiIcon, ui_icon, ui_tooltip};
use crate::text_input::TextField;
use crate::theme::{ThemeId, ThemePalette};
use crate::workspace::WorkspaceApp;

use super::{section_header, strip_toml_inline_comment, unquote_toml_str};

pub const REMOTE_SERVE_GUIDE_CMD: &str = "hive serve --listen 0.0.0.0:9477 --token <你的密钥>";

pub const NOTIFY_EVENT_SPECS: &[(&str, &str, &str)] = &[
    ("decision_card", "决策卡", "智能体发起选项决策卡等待拍板时推送"),
    ("human_gate", "人类闸门", "任务进入人工审核闸门或升级求助时推送"),
    ("circuit_breaker", "L0 熔断", "内存、Swap、磁盘或超时触发 L0 熔断时推送"),
    ("milestone", "里程碑", "阶段验收通过或关键里程碑达成时推送"),
];

pub fn default_notify_events() -> Vec<String> {
    vec![
        "human_gate".to_string(),
        "circuit_breaker".to_string(),
        "milestone".to_string(),
        "decision_card".to_string(),
    ]
}

fn deserialize_null_vec<'de, D>(deserializer: D) -> Result<Vec<String>, D::Error>
where
    D: Deserializer<'de>,
{
    let opt = Option::<Vec<String>>::deserialize(deserializer)?;
    Ok(opt.unwrap_or_default())
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct NotifyConfigDto {
    #[serde(default)]
    pub feishu_webhook_url: String,
    #[serde(default)]
    pub feishu_secret: String,
    #[serde(default)]
    pub telegram_bot_token: String,
    #[serde(default)]
    pub telegram_chat_id: String,
    #[serde(default)]
    pub generic_webhook_url: String,
    #[serde(default)]
    pub inbound_listen_addr: String,
    #[serde(default)]
    pub inbound_token: String,
    #[serde(default, deserialize_with = "deserialize_null_vec")]
    pub events: Vec<String>,
}

impl Default for NotifyConfigDto {
    fn default() -> Self {
        Self {
            feishu_webhook_url: String::new(),
            feishu_secret: String::new(),
            telegram_bot_token: String::new(),
            telegram_chat_id: String::new(),
            generic_webhook_url: String::new(),
            inbound_listen_addr: String::new(),
            inbound_token: String::new(),
            events: default_notify_events(),
        }
    }
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct NotifyGetConfigResp {
    #[serde(default)]
    pub notify: NotifyConfigDto,
    #[serde(default)]
    pub inbound_listening_addr: String,
    #[serde(default)]
    pub config_path: String,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct RemotePeerItem {
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub url: String,
    #[serde(default)]
    pub token: String,
    #[serde(default)]
    pub default_work_dir: String,
    #[serde(default)]
    pub added_at: i64,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PeerAddRequest {
    pub name: String,
    pub url: String,
    pub token: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub default_work_dir: String,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct PeerPingResp {
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub url: String,
    #[serde(default)]
    pub ok: bool,
    #[serde(default)]
    pub hostname: String,
    #[serde(default, deserialize_with = "deserialize_null_vec")]
    pub drivers: Vec<String>,
    #[serde(default)]
    pub version: String,
    #[serde(default)]
    pub latency_ms: i64,
}

#[derive(Debug, Clone)]
enum PeerPingState {
    Pinging,
    Ok(PeerPingResp),
    Err(String),
}

pub fn notify_event_enabled(events: &[String], key: &str) -> bool {
    let want = key.trim().to_ascii_lowercase();
    if want.is_empty() {
        return false;
    }
    events.iter().any(|ev| {
        let norm = ev.trim().to_ascii_lowercase();
        norm == "*" || norm == "all" || norm == want
    })
}

pub fn toggle_notify_event(events: &mut Vec<String>, key: &str) {
    let want = key.trim().to_ascii_lowercase();
    if want.is_empty() {
        return;
    }
    let has_wildcard = events.iter().any(|ev| {
        let norm = ev.trim().to_ascii_lowercase();
        norm == "*" || norm == "all"
    });
    if has_wildcard {
        *events = NOTIFY_EVENT_SPECS
            .iter()
            .map(|(k, _, _)| (*k).to_string())
            .filter(|k| k != &want)
            .collect();
        return;
    }
    let before = events.len();
    events.retain(|ev| !ev.trim().eq_ignore_ascii_case(&want));
    if events.len() == before {
        events.push(want);
    }
}

pub fn validate_notify_config(cfg: &NotifyConfigDto) -> Result<(), String> {
    let feishu = cfg.feishu_webhook_url.trim();
    if !feishu.is_empty() && !feishu.starts_with("http://") && !feishu.starts_with("https://") {
        return Err("飞书 Webhook URL 必须以 http:// 或 https:// 开头".to_string());
    }
    let generic = cfg.generic_webhook_url.trim();
    if !generic.is_empty() && !generic.starts_with("http://") && !generic.starts_with("https://") {
        return Err("通用 Webhook URL 必须以 http:// 或 https:// 开头".to_string());
    }
    let listen = cfg.inbound_listen_addr.trim();
    if !listen.is_empty() && !is_valid_host_port(listen) {
        return Err("入站监听地址格式无效，请使用 host:port（如 127.0.0.1:9480）".to_string());
    }
    Ok(())
}

fn is_valid_host_port(raw: &str) -> bool {
    let s = raw.trim();
    let Some((host, port_str)) = s.rsplit_once(':') else {
        return false;
    };
    if port_str.is_empty() || port_str.parse::<u16>().map(|p| p == 0).unwrap_or(true) {
        return false;
    }
    if host.starts_with('[') {
        return host.ends_with(']') && host.len() > 2;
    }
    !host.contains(':') && !host.chars().any(char::is_whitespace)
}

pub fn generate_random_inbound_token() -> String {
    let mut bytes = [0u8; 16];
    let mut filled = false;
    #[cfg(unix)]
    {
        use std::io::Read;
        if let Ok(mut f) = std::fs::File::open("/dev/urandom") {
            if f.read_exact(&mut bytes).is_ok() {
                filled = true;
            }
        }
    }
    if !filled {
        static COUNTER: AtomicU64 = AtomicU64::new(1);
        let seq = COUNTER.fetch_add(1, Ordering::Relaxed);
        let nanos = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .map(|d| d.as_nanos() as u64)
            .unwrap_or(0);
        let mut s = nanos ^ (std::process::id() as u64).rotate_left(17) ^ seq.wrapping_mul(0x9E37_79B9_7F4A_7C15);
        for chunk in bytes.chunks_mut(8) {
            s = s.wrapping_add(0x9E37_79B9_7F4A_7C15);
            let mut z = s;
            z = (z ^ (z >> 30)).wrapping_mul(0xBF58_476D_1CE4_E5B9);
            z = (z ^ (z >> 27)).wrapping_mul(0x94D0_49BB_1331_11EB);
            z ^= z >> 31;
            chunk.copy_from_slice(&z.to_le_bytes());
        }
    }
    let mut hex = String::with_capacity(5 + bytes.len() * 2);
    hex.push_str("hive_");
    for b in bytes {
        use std::fmt::Write as _;
        let _ = write!(&mut hex, "{b:02x}");
    }
    hex
}

pub fn parse_notify_get_config_value(val: &Value) -> NotifyGetConfigResp {
    if val.get("notify").is_some() {
        serde_json::from_value::<NotifyGetConfigResp>(val.clone()).unwrap_or_default()
    } else if let Ok(notify) = serde_json::from_value::<NotifyConfigDto>(val.clone()) {
        NotifyGetConfigResp {
            notify,
            inbound_listening_addr: String::new(),
            config_path: String::new(),
        }
    } else {
        NotifyGetConfigResp::default()
    }
}

pub fn parse_notify_from_config_toml(raw: &str) -> NotifyConfigDto {
    let mut cfg = NotifyConfigDto::default();
    let mut in_notify = false;
    let mut collecting_events = false;
    let mut events_buf = String::new();
    let mut events_defined = false;

    for raw_line in raw.lines() {
        let clean = strip_toml_inline_comment(raw_line).trim();
        if clean.is_empty() {
            continue;
        }
        if collecting_events {
            events_buf.push(' ');
            events_buf.push_str(clean);
            if clean.contains(']') {
                cfg.events = parse_toml_string_array(&events_buf);
                collecting_events = false;
                events_buf.clear();
            }
            continue;
        }
        if clean.starts_with('[') && clean.ends_with(']') {
            let sec = clean[1..clean.len() - 1].trim();
            in_notify = sec == "notify";
            continue;
        }
        if !in_notify {
            continue;
        }
        let Some((k, v)) = clean.split_once('=') else {
            continue;
        };
        let key = k.trim();
        let val = v.trim();
        match key {
            "feishu_webhook_url" => cfg.feishu_webhook_url = unquote_toml_str(val),
            "feishu_secret" => cfg.feishu_secret = unquote_toml_str(val),
            "telegram_bot_token" => cfg.telegram_bot_token = unquote_toml_str(val),
            "telegram_chat_id" => cfg.telegram_chat_id = unquote_toml_str(val),
            "generic_webhook_url" => cfg.generic_webhook_url = unquote_toml_str(val),
            "inbound_listen_addr" => cfg.inbound_listen_addr = unquote_toml_str(val),
            "inbound_token" => cfg.inbound_token = unquote_toml_str(val),
            "events" => {
                events_defined = true;
                if val.contains(']') {
                    cfg.events = parse_toml_string_array(val);
                } else {
                    collecting_events = true;
                    events_buf.clear();
                    events_buf.push_str(val);
                }
            }
            _ => {}
        }
    }
    if !events_defined {
        cfg.events = default_notify_events();
    }
    cfg
}

fn parse_toml_string_array(raw: &str) -> Vec<String> {
    let inner = raw
        .trim()
        .trim_start_matches('[')
        .trim_end_matches(']')
        .trim();
    if inner.is_empty() {
        return Vec::new();
    }
    let mut out = Vec::new();
    let mut cur = String::new();
    let mut in_quotes = false;
    let mut escaped = false;
    for ch in inner.chars() {
        if escaped {
            cur.push(ch);
            escaped = false;
            continue;
        }
        match ch {
            '\\' if in_quotes => escaped = true,
            '"' => {
                if in_quotes {
                    let s = cur.trim().to_string();
                    if !s.is_empty() {
                        out.push(s);
                    }
                    cur.clear();
                    in_quotes = false;
                } else {
                    cur.clear();
                    in_quotes = true;
                }
            }
            _ if in_quotes => cur.push(ch),
            _ => {}
        }
    }
    out
}

fn load_notify_from_toml_file(path: &Path) -> NotifyConfigDto {
    match std::fs::read_to_string(path) {
        Ok(raw) => parse_notify_from_config_toml(&raw),
        Err(_) => NotifyConfigDto::default(),
    }
}

pub fn parse_peer_list_value(val: &Value) -> Vec<RemotePeerItem> {
    if val.is_null() {
        return Vec::new();
    }
    if let Ok(list) = serde_json::from_value::<Vec<RemotePeerItem>>(val.clone()) {
        return list;
    }
    if let Some(arr) = val.get("peers") {
        if let Ok(list) = serde_json::from_value::<Vec<RemotePeerItem>>(arr.clone()) {
            return list;
        }
    }
    Vec::new()
}

fn load_peers_from_json_file(path: &Path) -> Vec<RemotePeerItem> {
    let Ok(raw) = std::fs::read_to_string(path) else {
        return Vec::new();
    };
    let Ok(val) = serde_json::from_str::<Value>(&raw) else {
        return Vec::new();
    };
    parse_peer_list_value(&val)
}

pub fn validate_peer_add_form(
    name: &str,
    url: &str,
    token: &str,
    default_work_dir: &str,
) -> Result<PeerAddRequest, String> {
    let clean_name = name.trim();
    if clean_name.is_empty() {
        return Err("节点别名不能为空（例如 linux-gpu）".to_string());
    }
    if clean_name
        .chars()
        .any(|c| c.is_whitespace() || matches!(c, '/' | '\\' | ':'))
    {
        return Err("节点别名不可包含空白字符或 / \\ : 符号".to_string());
    }

    let raw_url = url.trim().trim_end_matches('/');
    if raw_url.is_empty() {
        return Err("网关地址 URL 不能为空（例如 http://192.168.1.20:9477）".to_string());
    }
    let parsed = url::Url::parse(raw_url)
        .map_err(|e| format!("网关地址 URL 格式无效: {e}"))?;
    let scheme = parsed.scheme().to_ascii_lowercase();
    if scheme != "http" && scheme != "https" {
        return Err("网关地址 URL 仅支持 http:// 或 https:// 协议".to_string());
    }
    if parsed.host_str().map(str::trim).unwrap_or("").is_empty() {
        return Err("网关地址 URL 缺少有效主机名或 IP".to_string());
    }
    let clean_url = parsed.as_str().trim_end_matches('/').to_string();

    let clean_token = token.trim();
    if clean_token.is_empty() {
        return Err("Bearer Token 不能为空（需与远端 hive serve --token 一致）".to_string());
    }

    Ok(PeerAddRequest {
        name: clean_name.to_string(),
        url: clean_url,
        token: clean_token.to_string(),
        default_work_dir: default_work_dir.trim().to_string(),
    })
}

pub fn format_peer_ping_ok_badge(resp: &PeerPingResp) -> String {
    let mut parts = vec![format!("✓ {}ms", resp.latency_ms.max(0))];
    if !resp.hostname.trim().is_empty() {
        parts.push(resp.hostname.trim().to_string());
    }
    let drivers: Vec<&str> = resp
        .drivers
        .iter()
        .map(|s| s.trim())
        .filter(|s| !s.is_empty())
        .collect();
    if !drivers.is_empty() {
        parts.push(drivers.join("/"));
    }
    parts.join(" · ")
}

#[derive(Default)]
struct NotifyPeersSettingsState {
    last_palette_id: Option<ThemeId>,
    // Notifications & Bridge
    notify_loaded: bool,
    notify_loading: bool,
    notify_saving: bool,
    notify_testing: bool,
    notify_fallback_readonly: bool,
    notify_inbound_listening_addr: String,
    notify_config_path: String,
    notify_status_banner: Option<(String, bool)>,
    notify_events: Vec<String>,
    feishu_url_input: Option<Entity<TextField>>,
    feishu_secret_input: Option<Entity<TextField>>,
    telegram_token_input: Option<Entity<TextField>>,
    telegram_chat_id_input: Option<Entity<TextField>>,
    generic_url_input: Option<Entity<TextField>>,
    inbound_addr_input: Option<Entity<TextField>>,
    inbound_token_input: Option<Entity<TextField>>,
    // Remote Peers
    peers_loaded: bool,
    peers_loading: bool,
    peers_submitting: bool,
    peers_fallback_readonly: bool,
    peers_status_banner: Option<(String, bool)>,
    peers: Vec<RemotePeerItem>,
    peer_pings: HashMap<String, PeerPingState>,
    peer_removing: HashSet<String>,
    peer_name_input: Option<Entity<TextField>>,
    peer_url_input: Option<Entity<TextField>>,
    peer_token_input: Option<Entity<TextField>>,
    peer_workdir_input: Option<Entity<TextField>>,
}

impl Global for NotifyPeersSettingsState {}

impl WorkspaceApp {
    pub(super) fn ensure_notify_page_ready(&self, cx: &mut Context<Self>) {
        let pal = self.palette;
        let need_inputs = cx
            .default_global::<NotifyPeersSettingsState>()
            .feishu_url_input
            .is_none();
        if need_inputs {
            let feishu_url = cx.new(|cx| {
                TextField::new("https://open.feishu.cn/open-apis/bot/v2/hook/...", pal, cx)
            });
            let feishu_secret = cx.new(|cx| {
                TextField::new("可选：飞书群机器人加签校验密钥 (HMAC-SHA256)", pal, cx)
            });
            let tg_token = cx.new(|cx| TextField::new("例如 123456789:AAH...", pal, cx));
            let tg_chat_id = cx.new(|cx| TextField::new("例如 -1001234567890", pal, cx));
            let generic_url = cx.new(|cx| {
                TextField::new("https://hooks.example.com/hive-events", pal, cx)
            });
            let inbound_addr = cx.new(|cx| {
                TextField::new("例如 127.0.0.1:9480（留空关闭入站监听）", pal, cx)
            });
            let inbound_token = cx.new(|cx| {
                TextField::new("用于鉴权远程拍板 HTTP 请求的 Bearer Token", pal, cx)
            });
            let st = cx.default_global::<NotifyPeersSettingsState>();
            st.feishu_url_input = Some(feishu_url);
            st.feishu_secret_input = Some(feishu_secret);
            st.telegram_token_input = Some(tg_token);
            st.telegram_chat_id_input = Some(tg_chat_id);
            st.generic_url_input = Some(generic_url);
            st.inbound_addr_input = Some(inbound_addr);
            st.inbound_token_input = Some(inbound_token);
            st.notify_events = default_notify_events();
            st.last_palette_id = Some(pal.id);
        } else {
            self.sync_notify_peers_palettes(cx);
        }

        let need_load = {
            let st = cx.default_global::<NotifyPeersSettingsState>();
            !st.notify_loaded && !st.notify_loading
        };
        if need_load {
            self.trigger_notify_config_load(cx, false);
        }
    }

    pub(super) fn ensure_peers_page_ready(&self, cx: &mut Context<Self>) {
        let pal = self.palette;
        let need_inputs = cx
            .default_global::<NotifyPeersSettingsState>()
            .peer_name_input
            .is_none();
        if need_inputs {
            let name_in = cx.new(|cx| TextField::new("例如 linux-gpu", pal, cx));
            let url_in = cx.new(|cx| TextField::new("例如 http://192.168.1.20:9477", pal, cx));
            let token_in =
                cx.new(|cx| TextField::new("与远端 hive serve --token 一致的密钥", pal, cx));
            let wd_in = cx.new(|cx| {
                TextField::new("可选：如 /home/dev/workspace（留空用远端默认目录）", pal, cx)
            });
            let st = cx.default_global::<NotifyPeersSettingsState>();
            st.peer_name_input = Some(name_in);
            st.peer_url_input = Some(url_in);
            st.peer_token_input = Some(token_in);
            st.peer_workdir_input = Some(wd_in);
            st.last_palette_id = Some(pal.id);
        } else {
            self.sync_notify_peers_palettes(cx);
        }

        let need_load = {
            let st = cx.default_global::<NotifyPeersSettingsState>();
            !st.peers_loaded && !st.peers_loading
        };
        if need_load {
            self.trigger_peers_load(cx, false);
        }
    }

    fn sync_notify_peers_palettes(&self, cx: &mut Context<Self>) {
        let pal = self.palette;
        let inputs: Vec<Entity<TextField>> = {
            let st = cx.default_global::<NotifyPeersSettingsState>();
            if st.last_palette_id == Some(pal.id) {
                return;
            }
            st.last_palette_id = Some(pal.id);
            [
                &st.feishu_url_input,
                &st.feishu_secret_input,
                &st.telegram_token_input,
                &st.telegram_chat_id_input,
                &st.generic_url_input,
                &st.inbound_addr_input,
                &st.inbound_token_input,
                &st.peer_name_input,
                &st.peer_url_input,
                &st.peer_token_input,
                &st.peer_workdir_input,
            ]
            .into_iter()
            .filter_map(|opt| opt.clone())
            .collect()
        };
        for inp in inputs {
            inp.update(cx, |f, _| f.set_palette(pal));
        }
    }

    fn read_notify_form(&self, cx: &mut Context<Self>) -> NotifyConfigDto {
        let (f_url, f_sec, tg_tok, tg_chat, g_url, in_addr, in_tok, events) = {
            let st = cx.default_global::<NotifyPeersSettingsState>();
            (
                st.feishu_url_input.clone(),
                st.feishu_secret_input.clone(),
                st.telegram_token_input.clone(),
                st.telegram_chat_id_input.clone(),
                st.generic_url_input.clone(),
                st.inbound_addr_input.clone(),
                st.inbound_token_input.clone(),
                st.notify_events.clone(),
            )
        };
        let txt = |opt: Option<Entity<TextField>>| -> String {
            opt.map(|e| e.read(cx).text().trim().to_string())
                .unwrap_or_default()
        };
        NotifyConfigDto {
            feishu_webhook_url: txt(f_url),
            feishu_secret: txt(f_sec),
            telegram_bot_token: txt(tg_tok),
            telegram_chat_id: txt(tg_chat),
            generic_webhook_url: txt(g_url),
            inbound_listen_addr: txt(in_addr),
            inbound_token: txt(in_tok),
            events,
        }
    }

    fn apply_notify_form_values(&self, cfg: &NotifyConfigDto, cx: &mut Context<Self>) {
        let inputs = {
            let st = cx.default_global::<NotifyPeersSettingsState>();
            st.notify_events = cfg.events.clone();
            (
                st.feishu_url_input.clone(),
                st.feishu_secret_input.clone(),
                st.telegram_token_input.clone(),
                st.telegram_chat_id_input.clone(),
                st.generic_url_input.clone(),
                st.inbound_addr_input.clone(),
                st.inbound_token_input.clone(),
            )
        };
        if let Some(e) = inputs.0 {
            e.update(cx, |f, cx| f.set_text(cfg.feishu_webhook_url.clone(), cx));
        }
        if let Some(e) = inputs.1 {
            e.update(cx, |f, cx| f.set_text(cfg.feishu_secret.clone(), cx));
        }
        if let Some(e) = inputs.2 {
            e.update(cx, |f, cx| f.set_text(cfg.telegram_bot_token.clone(), cx));
        }
        if let Some(e) = inputs.3 {
            e.update(cx, |f, cx| f.set_text(cfg.telegram_chat_id.clone(), cx));
        }
        if let Some(e) = inputs.4 {
            e.update(cx, |f, cx| f.set_text(cfg.generic_webhook_url.clone(), cx));
        }
        if let Some(e) = inputs.5 {
            e.update(cx, |f, cx| f.set_text(cfg.inbound_listen_addr.clone(), cx));
        }
        if let Some(e) = inputs.6 {
            e.update(cx, |f, cx| f.set_text(cfg.inbound_token.clone(), cx));
        }
    }

    fn trigger_notify_config_load(&self, cx: &mut Context<Self>, show_toast: bool) {
        {
            let st = cx.default_global::<NotifyPeersSettingsState>();
            st.notify_loading = true;
        }
        let daemon = self.daemon.clone();
        let fallback_path = daemon.hive_home().join("config.toml");
        cx.spawn(async move |this, cx| {
            let outcome = cx
                .background_executor()
                .spawn(async move {
                    match daemon.call::<Value, Value>("notify.get_config", None) {
                        Ok(val) => {
                            let mut parsed = parse_notify_get_config_value(&val);
                            if parsed.config_path.trim().is_empty() {
                                parsed.config_path = fallback_path.to_string_lossy().to_string();
                            }
                            (parsed, false, None)
                        }
                        Err(err) => {
                            let local_cfg = load_notify_from_toml_file(&fallback_path);
                            (
                                NotifyGetConfigResp {
                                    notify: local_cfg,
                                    inbound_listening_addr: String::new(),
                                    config_path: fallback_path.to_string_lossy().to_string(),
                                },
                                true,
                                Some(err.to_string()),
                            )
                        }
                    }
                })
                .await;
            let _ = this.update(cx, |app, cx| {
                let (resp, is_fallback, err_opt) = outcome;
                app.apply_notify_form_values(&resp.notify, cx);
                {
                    let st = cx.default_global::<NotifyPeersSettingsState>();
                    st.notify_loaded = true;
                    st.notify_loading = false;
                    st.notify_fallback_readonly = is_fallback;
                    st.notify_inbound_listening_addr = resp.inbound_listening_addr.clone();
                    st.notify_config_path = resp.config_path.clone();
                    if is_fallback {
                        if let Some(err) = err_opt {
                            st.notify_status_banner = Some((
                                format!("hived 未返回通知配置，已回退只读加载本地 config.toml（{err}）"),
                                true,
                            ));
                        }
                    } else if show_toast {
                        st.notify_status_banner = None;
                    }
                }
                if show_toast {
                    if is_fallback {
                        app.set_toast("已回退读取本地 ~/.hive/config.toml（只读）", true, cx);
                    } else {
                        app.set_toast("已刷新通知与拍板桥配置", false, cx);
                    }
                }
                cx.notify();
            });
        })
        .detach();
    }

    fn trigger_notify_config_save(&mut self, cx: &mut Context<Self>) {
        let cfg = self.read_notify_form(cx);
        if let Err(msg) = validate_notify_config(&cfg) {
            cx.default_global::<NotifyPeersSettingsState>().notify_status_banner =
                Some((msg.clone(), true));
            self.set_toast(msg, true, cx);
            cx.notify();
            return;
        }
        {
            let st = cx.default_global::<NotifyPeersSettingsState>();
            if st.notify_saving {
                return;
            }
            st.notify_saving = true;
            st.notify_status_banner = None;
        }
        cx.notify();

        let daemon = self.daemon.clone();
        let payload = serde_json::to_value(&cfg).unwrap_or_else(|_| json!({}));
        cx.spawn(async move |this, cx| {
            let res = cx
                .background_executor()
                .spawn(async move {
                    daemon.call::<Value, Value>("notify.save_config", Some(payload))
                })
                .await;
            let _ = this.update(cx, |app, cx| {
                match res {
                    Ok(val) => {
                        let resp = parse_notify_get_config_value(&val);
                        let listening = resp.inbound_listening_addr.clone();
                        let banner = if !listening.trim().is_empty() {
                            format!("已保存并热生效 · 入站拍板桥正在监听 {listening}")
                        } else {
                            "已保存通知配置并热生效（入站监听未启用）".to_string()
                        };
                        {
                            let st = cx.default_global::<NotifyPeersSettingsState>();
                            st.notify_saving = false;
                            st.notify_fallback_readonly = false;
                            st.notify_inbound_listening_addr = listening;
                            if !resp.config_path.trim().is_empty() {
                                st.notify_config_path = resp.config_path;
                            }
                            st.notify_status_banner = Some((banner.clone(), false));
                        }
                        app.set_toast(banner, false, cx);
                    }
                    Err(err) => {
                        let msg = format!("保存并热生效失败: {err}");
                        {
                            let st = cx.default_global::<NotifyPeersSettingsState>();
                            st.notify_saving = false;
                            st.notify_status_banner = Some((msg.clone(), true));
                        }
                        app.set_toast(msg, true, cx);
                    }
                }
                cx.notify();
            });
        })
        .detach();
    }

    fn trigger_notify_test(&mut self, cx: &mut Context<Self>) {
        let cfg = self.read_notify_form(cx);
        if let Err(msg) = validate_notify_config(&cfg) {
            cx.default_global::<NotifyPeersSettingsState>().notify_status_banner =
                Some((msg.clone(), true));
            self.set_toast(msg, true, cx);
            cx.notify();
            return;
        }
        {
            let st = cx.default_global::<NotifyPeersSettingsState>();
            if st.notify_testing {
                return;
            }
            st.notify_testing = true;
            st.notify_status_banner = None;
        }
        cx.notify();

        let daemon = self.daemon.clone();
        let payload = serde_json::to_value(&cfg).unwrap_or_else(|_| json!({}));
        cx.spawn(async move |this, cx| {
            let res = cx
                .background_executor()
                .spawn(async move { daemon.call::<Value, Value>("notify.test", Some(payload)) })
                .await;
            let _ = this.update(cx, |app, cx| {
                match res {
                    Ok(val) => {
                        let channels: Vec<String> = val
                            .get("channels")
                            .and_then(|v| v.as_array())
                            .map(|arr| {
                                arr.iter()
                                    .filter_map(|x| x.as_str().map(str::to_string))
                                    .collect()
                            })
                            .unwrap_or_default();
                        let msg = if channels.is_empty() {
                            "测试通知发送成功".to_string()
                        } else {
                            format!("测试通知发送成功 · 渠道: {}", channels.join(", "))
                        };
                        {
                            let st = cx.default_global::<NotifyPeersSettingsState>();
                            st.notify_testing = false;
                            st.notify_status_banner = Some((msg.clone(), false));
                        }
                        app.set_toast(msg, false, cx);
                    }
                    Err(err) => {
                        let msg = format!("发送测试通知失败: {err}");
                        {
                            let st = cx.default_global::<NotifyPeersSettingsState>();
                            st.notify_testing = false;
                            st.notify_status_banner = Some((msg.clone(), true));
                        }
                        app.set_toast(msg, true, cx);
                    }
                }
                cx.notify();
            });
        })
        .detach();
    }

    fn trigger_peers_load(&self, cx: &mut Context<Self>, show_toast: bool) {
        {
            let st = cx.default_global::<NotifyPeersSettingsState>();
            st.peers_loading = true;
        }
        let daemon = self.daemon.clone();
        let fallback_path = daemon.hive_home().join("peers.json");
        cx.spawn(async move |this, cx| {
            let outcome = cx
                .background_executor()
                .spawn(async move {
                    match daemon.call::<Value, Value>("peer.list", None) {
                        Ok(val) => (parse_peer_list_value(&val), false, None),
                        Err(err) => (
                            load_peers_from_json_file(&fallback_path),
                            true,
                            Some(err.to_string()),
                        ),
                    }
                })
                .await;
            let _ = this.update(cx, |app, cx| {
                let (peers, is_fallback, err_opt) = outcome;
                let count = peers.len();
                let live_names: HashSet<String> = peers.iter().map(|p| p.name.clone()).collect();
                {
                    let st = cx.default_global::<NotifyPeersSettingsState>();
                    st.peers = peers;
                    st.peer_pings.retain(|k, _| live_names.contains(k));
                    st.peers_loaded = true;
                    st.peers_loading = false;
                    st.peers_fallback_readonly = is_fallback;
                    if is_fallback {
                        if let Some(err) = err_opt {
                            st.peers_status_banner = Some((
                                format!("hived 未连接，已回退只读展示本地 peers.json（{err}）"),
                                true,
                            ));
                        }
                    } else if show_toast {
                        st.peers_status_banner = None;
                    }
                }
                if show_toast {
                    if is_fallback {
                        app.set_toast("已回退读取本地 peers.json（只读）", true, cx);
                    } else {
                        app.set_toast(format!("已刷新远端节点列表（共 {count} 个）"), false, cx);
                    }
                }
                cx.notify();
            });
        })
        .detach();
    }

    fn trigger_peer_add(&mut self, cx: &mut Context<Self>) {
        let (n_in, u_in, t_in, w_in) = {
            let st = cx.default_global::<NotifyPeersSettingsState>();
            if st.peers_submitting {
                return;
            }
            (
                st.peer_name_input.clone(),
                st.peer_url_input.clone(),
                st.peer_token_input.clone(),
                st.peer_workdir_input.clone(),
            )
        };
        let name = n_in.as_ref().map(|e| e.read(cx).text().to_string()).unwrap_or_default();
        let url = u_in.as_ref().map(|e| e.read(cx).text().to_string()).unwrap_or_default();
        let token = t_in.as_ref().map(|e| e.read(cx).text().to_string()).unwrap_or_default();
        let workdir = w_in.as_ref().map(|e| e.read(cx).text().to_string()).unwrap_or_default();

        let req = match validate_peer_add_form(&name, &url, &token, &workdir) {
            Ok(r) => r,
            Err(msg) => {
                cx.default_global::<NotifyPeersSettingsState>().peers_status_banner =
                    Some((msg.clone(), true));
                self.set_toast(msg, true, cx);
                cx.notify();
                return;
            }
        };

        {
            let st = cx.default_global::<NotifyPeersSettingsState>();
            st.peers_submitting = true;
            st.peers_status_banner = None;
        }
        cx.notify();

        let peer_name = req.name.clone();
        let daemon = self.daemon.clone();
        let payload = serde_json::to_value(&req).unwrap_or_else(|_| json!({}));
        cx.spawn(async move |this, cx| {
            let res = cx
                .background_executor()
                .spawn(async move { daemon.call::<Value, Value>("peer.add", Some(payload)) })
                .await;
            let _ = this.update(cx, |app, cx| {
                match res {
                    Ok(_) => {
                        if let Some(e) = n_in {
                            e.update(cx, |f, cx| f.clear(cx));
                        }
                        if let Some(e) = u_in {
                            e.update(cx, |f, cx| f.clear(cx));
                        }
                        if let Some(e) = t_in {
                            e.update(cx, |f, cx| f.clear(cx));
                        }
                        if let Some(e) = w_in {
                            e.update(cx, |f, cx| f.clear(cx));
                        }
                        let msg = format!("已配对远端节点: {peer_name}");
                        {
                            let st = cx.default_global::<NotifyPeersSettingsState>();
                            st.peers_submitting = false;
                            st.peers_fallback_readonly = false;
                            st.peers_status_banner = Some((msg.clone(), false));
                        }
                        app.set_toast(msg, false, cx);
                        app.trigger_peers_load(cx, false);
                    }
                    Err(err) => {
                        let msg = format!("添加配对节点失败: {err}");
                        {
                            let st = cx.default_global::<NotifyPeersSettingsState>();
                            st.peers_submitting = false;
                            st.peers_status_banner = Some((msg.clone(), true));
                        }
                        app.set_toast(msg, true, cx);
                    }
                }
                cx.notify();
            });
        })
        .detach();
    }

    fn trigger_peer_ping(&self, peer_name: String, cx: &mut Context<Self>) {
        {
            let st = cx.default_global::<NotifyPeersSettingsState>();
            if matches!(st.peer_pings.get(&peer_name), Some(PeerPingState::Pinging)) {
                return;
            }
            st.peer_pings.insert(peer_name.clone(), PeerPingState::Pinging);
        }
        cx.notify();

        let daemon = self.daemon.clone();
        let name_for_rpc = peer_name.clone();
        cx.spawn(async move |this, cx| {
            let res = cx
                .background_executor()
                .spawn(async move {
                    daemon.call::<Value, Value>("peer.ping", Some(json!({ "name": name_for_rpc })))
                })
                .await;
            let _ = this.update(cx, |app, cx| {
                match res {
                    Ok(val) => match serde_json::from_value::<PeerPingResp>(val) {
                        Ok(resp) if resp.ok => {
                            let badge = format_peer_ping_ok_badge(&resp);
                            cx.default_global::<NotifyPeersSettingsState>()
                                .peer_pings
                                .insert(peer_name.clone(), PeerPingState::Ok(resp));
                            app.set_toast(format!("远端节点 {peer_name} 连通: {badge}"), false, cx);
                        }
                        Ok(resp) => {
                            let msg = format!("节点返回未就绪 ({})", resp.url);
                            cx.default_global::<NotifyPeersSettingsState>()
                                .peer_pings
                                .insert(peer_name.clone(), PeerPingState::Err(msg.clone()));
                            app.set_toast(format!("Ping {peer_name} 失败: {msg}"), true, cx);
                        }
                        Err(e) => {
                            let msg = format!("响应解析失败: {e}");
                            cx.default_global::<NotifyPeersSettingsState>()
                                .peer_pings
                                .insert(peer_name.clone(), PeerPingState::Err(msg.clone()));
                            app.set_toast(format!("Ping {peer_name} 失败: {msg}"), true, cx);
                        }
                    },
                    Err(err) => {
                        let msg = err.to_string();
                        cx.default_global::<NotifyPeersSettingsState>()
                            .peer_pings
                            .insert(peer_name.clone(), PeerPingState::Err(msg.clone()));
                        app.set_toast(format!("Ping {peer_name} 失败: {msg}"), true, cx);
                    }
                }
                cx.notify();
            });
        })
        .detach();
    }

    fn trigger_peer_remove(&self, peer_name: String, cx: &mut Context<Self>) {
        {
            let st = cx.default_global::<NotifyPeersSettingsState>();
            if !st.peer_removing.insert(peer_name.clone()) {
                return;
            }
        }
        cx.notify();

        let daemon = self.daemon.clone();
        let name_for_rpc = peer_name.clone();
        cx.spawn(async move |this, cx| {
            let res = cx
                .background_executor()
                .spawn(async move {
                    daemon.call::<Value, Value>(
                        "peer.remove",
                        Some(json!({ "name": name_for_rpc })),
                    )
                })
                .await;
            let _ = this.update(cx, |app, cx| {
                {
                    let st = cx.default_global::<NotifyPeersSettingsState>();
                    st.peer_removing.remove(&peer_name);
                }
                match res {
                    Ok(_) => {
                        let msg = format!("已移除远端节点: {peer_name}");
                        {
                            let st = cx.default_global::<NotifyPeersSettingsState>();
                            st.peer_pings.remove(&peer_name);
                            st.peers_status_banner = Some((msg.clone(), false));
                        }
                        app.set_toast(msg, false, cx);
                        app.trigger_peers_load(cx, false);
                    }
                    Err(err) => {
                        let msg = format!("移除远端节点 {peer_name} 失败: {err}");
                        cx.default_global::<NotifyPeersSettingsState>().peers_status_banner =
                            Some((msg.clone(), true));
                        app.set_toast(msg, true, cx);
                    }
                }
                cx.notify();
            });
        })
        .detach();
    }

    pub(super) fn render_settings_notifications(&self, cx: &mut Context<Self>) -> gpui::Div {
        self.ensure_notify_page_ready(cx);
        let p = self.palette;
        let (
            loading,
            saving,
            testing,
            fallback,
            listening_addr,
            config_path,
            banner,
            events,
            f_url,
            f_sec,
            tg_tok,
            tg_chat,
            g_url,
            in_addr,
            in_tok,
        ) = {
            let st = cx.default_global::<NotifyPeersSettingsState>();
            (
                st.notify_loading,
                st.notify_saving,
                st.notify_testing,
                st.notify_fallback_readonly,
                st.notify_inbound_listening_addr.clone(),
                st.notify_config_path.clone(),
                st.notify_status_banner.clone(),
                st.notify_events.clone(),
                st.feishu_url_input.clone(),
                st.feishu_secret_input.clone(),
                st.telegram_token_input.clone(),
                st.telegram_chat_id_input.clone(),
                st.generic_url_input.clone(),
                st.inbound_addr_input.clone(),
                st.inbound_token_input.clone(),
            )
        };

        let is_listening = !listening_addr.trim().is_empty();
        let cfg_display = if config_path.trim().is_empty() {
            self.daemon
                .hive_home()
                .join("config.toml")
                .to_string_lossy()
                .to_string()
        } else {
            config_path
        };

        let mut root = div()
            .flex()
            .flex_col()
            .gap_4()
            .child(section_header(
                "通知与拍板桥",
                "配置飞书、Telegram 与通用 Webhook 出站推送，以及鉴权入站 HTTP 远程拍板监听桥（支持热生效）。",
                p,
            ))
            // Top live status + refresh bar
            .child(
                div()
                    .w_full()
                    .min_w_0()
                    .overflow_hidden()
                    .flex()
                    .items_center()
                    .justify_between()
                    .gap_2()
                    .px_3p5()
                    .py_2p5()
                    .rounded(px(8.0))
                    .bg(p.bg_elevated)
                    .border_1()
                    .border_color(p.border)
                    .child(
                        div()
                            .flex()
                            .flex_col()
                            .flex_1()
                            .min_w_0()
                            .gap_0p5()
                            .child(
                                div()
                                    .flex()
                                    .items_center()
                                    .gap_1p5()
                                    .min_w_0()
                                    .child(
                                        div()
                                            .w(px(8.0))
                                            .h(px(8.0))
                                            .rounded(px(999.0))
                                            .flex_shrink_0()
                                            .bg(if is_listening {
                                                p.success
                                            } else if fallback {
                                                p.warning
                                            } else {
                                                p.text_muted
                                            }),
                                    )
                                    .child(
                                        div()
                                            .min_w_0()
                                            .truncate()
                                            .text_size(crate::theme::ui_px(12.0))
                                            .font_weight(FontWeight::SEMIBOLD)
                                            .text_color(p.text_primary)
                                            .child(if is_listening {
                                                format!("入站拍板桥运行中 · {listening_addr}")
                                            } else if fallback {
                                                "离线只读兜底 · 读取自本地 config.toml".to_string()
                                            } else {
                                                "入站拍板桥未启动（填写监听地址与 Token 保存即热启动）"
                                                    .to_string()
                                            }),
                                    ),
                            )
                            .child(
                                div()
                                    .w_full()
                                    .min_w_0()
                                    .truncate()
                                    .font_family(SharedString::from("Menlo"))
                                    .text_size(crate::theme::ui_px(10.5))
                                    .text_color(p.text_muted)
                                    .child(cfg_display),
                            ),
                    )
                    .child(
                        div()
                            .id("set-notify-refresh")
                            .flex_shrink_0()
                            .flex()
                            .items_center()
                            .gap_1()
                            .px_2p5()
                            .py_1()
                            .rounded(px(6.0))
                            .bg(p.bg_canvas)
                            .border_1()
                            .border_color(p.border_strong)
                            .cursor(CursorStyle::PointingHand)
                            .hover(move |s| s.bg(p.bg_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.trigger_notify_config_load(cx, true);
                                }),
                            )
                            .child(ui_icon(UiIcon::RefreshCw, 12.0, p.text_secondary))
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(11.0))
                                    .text_color(p.text_primary)
                                    .child(if loading { "刷新中…" } else { "刷新" }),
                            ),
                    ),
            );

        if let Some((msg, is_err)) = banner {
            root = root.child(status_banner(
                "set-notify-banner-close",
                msg,
                is_err,
                p,
                cx.listener(|_, _, _, cx| {
                    cx.default_global::<NotifyPeersSettingsState>().notify_status_banner = None;
                    cx.notify();
                }),
            ));
        }

        // 1. Feishu Robot Card
        let mut feishu_card = elevated_card(
            "飞书自定义机器人",
            "通过飞书群机器人 Webhook 推送决策卡、人类闸门与 L0 熔断告警；若机器人开启签名校验请填写 Secret。",
            p,
        );
        if let Some(inp) = f_url {
            feishu_card = feishu_card.child(labeled_input("Webhook URL", inp, p));
        }
        if let Some(inp) = f_sec {
            feishu_card =
                feishu_card.child(labeled_input("签名密钥（Feishu Secret，可选）", inp, p));
        }

        // 2. Telegram Robot Card
        let mut tg_card = elevated_card(
            "Telegram 机器人",
            "需同时填写 Bot Token 与目标 Chat ID 才会启用 Telegram 出站消息推送。",
            p,
        );
        if let (Some(tok_in), Some(chat_in)) = (tg_tok, tg_chat) {
            tg_card = tg_card.child(
                div()
                    .w_full()
                    .min_w_0()
                    .flex()
                    .gap_2p5()
                    .child(div().flex_1().min_w_0().child(labeled_input("Bot Token", tok_in, p)))
                    .child(div().flex_1().min_w_0().child(labeled_input("Chat ID", chat_in, p))),
            );
        }

        // 3. Generic Webhook Card
        let mut generic_card = elevated_card(
            "通用 Webhook",
            "向自定义 HTTP 接口 POST 标准化 Hive 事件 JSON（携带 X-Hive-Event 请求头）。",
            p,
        );
        if let Some(inp) = g_url {
            generic_card = generic_card.child(labeled_input("Generic Webhook URL", inp, p));
        }

        // 4. Inbound Remote Decision Listener Card
        let mut inbound_card = div()
            .w_full()
            .min_w_0()
            .overflow_hidden()
            .flex()
            .flex_col()
            .gap_2p5()
            .p_3p5()
            .rounded(px(8.0))
            .bg(p.bg_elevated)
            .border_1()
            .border_color(p.border)
            .child(
                div()
                    .w_full()
                    .min_w_0()
                    .flex()
                    .items_center()
                    .justify_between()
                    .gap_2()
                    .child(
                        div()
                            .min_w_0()
                            .text_size(crate::theme::ui_px(13.0))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(p.text_primary)
                            .child("入站远程拍板监听"),
                    )
                    .child(
                        div()
                            .flex_shrink_0()
                            .flex()
                            .items_center()
                            .gap_1()
                            .px_2()
                            .py(px(2.0))
                            .rounded(px(999.0))
                            .bg(if is_listening {
                                p.success_bg
                            } else {
                                p.bg_canvas
                            })
                            .border_1()
                            .border_color(if is_listening { p.success } else { p.border })
                            .child(
                                div()
                                    .w(px(6.0))
                                    .h(px(6.0))
                                    .rounded(px(999.0))
                                    .bg(if is_listening { p.success } else { p.text_muted }),
                            )
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(10.5))
                                    .font_weight(FontWeight::MEDIUM)
                                    .text_color(if is_listening {
                                        p.success
                                    } else {
                                        p.text_muted
                                    })
                                    .child(if is_listening {
                                        format!("监听中 · {listening_addr}")
                                    } else {
                                        "未监听".to_string()
                                    }),
                            ),
                    ),
            )
            .child(
                div()
                    .w_full()
                    .min_w_0()
                    .line_height(px(18.0))
                    .text_size(crate::theme::ui_px(12.0))
                    .text_color(p.text_muted)
                    .child("配置监听地址与鉴权 Token 后，可通过 Bearer Token 或 /decide 回调在外部远程拍板决策卡。"),
            );

        if let Some(addr_in) = in_addr {
            inbound_card =
                inbound_card.child(labeled_input("监听地址（如 127.0.0.1:9480）", addr_in, p));
        }
        if let Some(tok_in) = in_tok {
            let tok_for_gen = tok_in.clone();
            let tok_for_copy = tok_in.clone();
            inbound_card = inbound_card.child(
                div()
                    .w_full()
                    .min_w_0()
                    .flex()
                    .flex_col()
                    .gap_1()
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(11.5))
                            .font_weight(FontWeight::MEDIUM)
                            .text_color(p.text_secondary)
                            .child("鉴权 Token"),
                    )
                    .child(
                        div()
                            .w_full()
                            .min_w_0()
                            .flex()
                            .items_center()
                            .gap_2()
                            .child(div().flex_1().min_w_0().child(tok_in))
                            .child(
                                div()
                                    .id("set-notify-gen-token")
                                    .flex_shrink_0()
                                    .px_2p5()
                                    .py_1p5()
                                    .rounded(px(6.0))
                                    .bg(p.bg_canvas)
                                    .border_1()
                                    .border_color(p.border_strong)
                                    .cursor(CursorStyle::PointingHand)
                                    .text_size(crate::theme::ui_px(11.0))
                                    .font_weight(FontWeight::MEDIUM)
                                    .text_color(p.text_primary)
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            let token = generate_random_inbound_token();
                                            tok_for_gen.update(cx, |f, cx| {
                                                f.set_text(token.clone(), cx);
                                            });
                                            app.set_toast(
                                                "已生成随机鉴权 Token，请点击「保存并热生效」应用",
                                                false,
                                                cx,
                                            );
                                            cx.notify();
                                        }),
                                    )
                                    .child("随机生成 Token"),
                            )
                            .child(
                                div()
                                    .id("set-notify-copy-token")
                                    .flex_shrink_0()
                                    .flex()
                                    .items_center()
                                    .justify_center()
                                    .w(px(30.0))
                                    .h(px(30.0))
                                    .rounded(px(6.0))
                                    .bg(p.bg_canvas)
                                    .border_1()
                                    .border_color(p.border_strong)
                                    .cursor(CursorStyle::PointingHand)
                                    .tooltip(ui_tooltip("复制鉴权 Token", "", p))
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            let cur = tok_for_copy.read(cx).text().trim().to_string();
                                            if cur.is_empty() {
                                                app.set_toast("当前 Token 为空", true, cx);
                                            } else {
                                                cx.write_to_clipboard(ClipboardItem::new_string(cur));
                                                app.set_toast("已复制鉴权 Token 到剪贴板", false, cx);
                                            }
                                        }),
                                    )
                                    .child(ui_icon(UiIcon::Copy, 13.0, p.text_secondary)),
                            ),
                    ),
            );
        }

        // 5. Outbound Event Filter Chips Card
        let mut event_chips = div().flex().flex_wrap().gap_2();
        for (idx, &(key, label, hint)) in NOTIFY_EVENT_SPECS.iter().enumerate() {
            let active = notify_event_enabled(&events, key);
            event_chips = event_chips.child(
                div()
                    .id(("set-notify-ev", idx))
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .px_2p5()
                    .py_1p5()
                    .rounded(px(6.0))
                    .cursor(CursorStyle::PointingHand)
                    .tooltip(ui_tooltip(format!("{label} ({key})"), hint, p))
                    .bg(if active { p.accent_bg } else { p.bg_canvas })
                    .border_1()
                    .border_color(if active { p.accent } else { p.border_strong })
                    .hover(move |s| s.border_color(p.accent))
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(move |_, _, _, cx| {
                            let st = cx.default_global::<NotifyPeersSettingsState>();
                            toggle_notify_event(&mut st.notify_events, key);
                            cx.notify();
                        }),
                    )
                    .child(if active {
                        ui_icon(UiIcon::Check, 12.0, p.accent).into_any_element()
                    } else {
                        div()
                            .w(px(12.0))
                            .h(px(12.0))
                            .rounded(px(3.0))
                            .border_1()
                            .border_color(p.border_strong)
                            .into_any_element()
                    })
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(11.5))
                            .font_weight(if active {
                                FontWeight::SEMIBOLD
                            } else {
                                FontWeight::NORMAL
                            })
                            .text_color(if active { p.accent } else { p.text_primary })
                            .child(label),
                    )
                    .child(
                        div()
                            .font_family(SharedString::from("Menlo"))
                            .text_size(crate::theme::ui_px(10.0))
                            .text_color(if active { p.accent } else { p.text_muted })
                            .child(key),
                    ),
            );
        }

        let events_card = elevated_card(
            "推送事件过滤 (events)",
            "选择需要触发外部出站通知的协作事件类型，点击芯片即可开关。",
            p,
        )
        .child(event_chips);

        // 6. Action Buttons Row
        let actions_bar = div()
            .w_full()
            .min_w_0()
            .flex()
            .flex_wrap()
            .items_center()
            .justify_end()
            .gap_2()
            .pt_1()
            .child(
                div()
                    .id("set-notify-test-btn")
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .px_3()
                    .py_1p5()
                    .rounded(px(6.0))
                    .bg(p.bg_elevated)
                    .border_1()
                    .border_color(p.border_strong)
                    .cursor(CursorStyle::PointingHand)
                    .text_size(crate::theme::ui_px(12.0))
                    .font_weight(FontWeight::MEDIUM)
                    .text_color(p.text_primary)
                    .hover(move |s| s.bg(p.bg_hover))
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(|app, _, _, cx| {
                            app.trigger_notify_test(cx);
                        }),
                    )
                    .child(ui_icon(UiIcon::Bell, 13.0, p.text_secondary))
                    .child(if testing {
                        "测试发送中…"
                    } else {
                        "发送测试通知"
                    }),
            )
            .child(
                div()
                    .id("set-notify-save-btn")
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .px_3p5()
                    .py_1p5()
                    .rounded(px(6.0))
                    .bg(p.accent)
                    .cursor(CursorStyle::PointingHand)
                    .text_size(crate::theme::ui_px(12.0))
                    .font_weight(FontWeight::SEMIBOLD)
                    .text_color(p.bg_canvas)
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(|app, _, _, cx| {
                            app.trigger_notify_config_save(cx);
                        }),
                    )
                    .child(if saving {
                        "保存并生效中…"
                    } else {
                        "保存并热生效"
                    }),
            );

        root.child(feishu_card)
            .child(tg_card)
            .child(generic_card)
            .child(inbound_card)
            .child(events_card)
            .child(actions_bar)
    }

    pub(super) fn render_settings_remote_peers(&self, cx: &mut Context<Self>) -> gpui::Div {
        self.ensure_peers_page_ready(cx);
        let p = self.palette;
        let (
            loading,
            submitting,
            fallback,
            banner,
            peers,
            pings,
            removing,
            n_in,
            u_in,
            t_in,
            w_in,
        ) = {
            let st = cx.default_global::<NotifyPeersSettingsState>();
            (
                st.peers_loading,
                st.peers_submitting,
                st.peers_fallback_readonly,
                st.peers_status_banner.clone(),
                st.peers.clone(),
                st.peer_pings.clone(),
                st.peer_removing.clone(),
                st.peer_name_input.clone(),
                st.peer_url_input.clone(),
                st.peer_token_input.clone(),
                st.peer_workdir_input.clone(),
            )
        };

        let peers_path = self
            .daemon
            .hive_home()
            .join("peers.json")
            .to_string_lossy()
            .to_string();

        let mut root = div()
            .flex()
            .flex_col()
            .gap_4()
            .child(section_header(
                "远端节点 (Remote Peers)",
                "配对运行 `hive serve` 的远端宿主机，将多智能体成员的无头回合透明分派到远端算力节点执行。",
                p,
            ))
            // Summary + Refresh bar
            .child(
                div()
                    .w_full()
                    .min_w_0()
                    .overflow_hidden()
                    .flex()
                    .items_center()
                    .justify_between()
                    .gap_2()
                    .px_3p5()
                    .py_2p5()
                    .rounded(px(8.0))
                    .bg(p.bg_elevated)
                    .border_1()
                    .border_color(p.border)
                    .child(
                        div()
                            .flex()
                            .flex_col()
                            .flex_1()
                            .min_w_0()
                            .gap_0p5()
                            .child(
                                div()
                                    .flex()
                                    .items_center()
                                    .gap_1p5()
                                    .child(
                                        div()
                                            .w(px(8.0))
                                            .h(px(8.0))
                                            .rounded(px(999.0))
                                            .flex_shrink_0()
                                            .bg(if fallback {
                                                p.warning
                                            } else if !peers.is_empty() {
                                                p.success
                                            } else {
                                                p.text_muted
                                            }),
                                    )
                                    .child(
                                        div()
                                            .text_size(crate::theme::ui_px(12.0))
                                            .font_weight(FontWeight::SEMIBOLD)
                                            .text_color(p.text_primary)
                                            .child(if fallback {
                                                format!("离线只读展示 · 已配对 {} 个远端节点", peers.len())
                                            } else {
                                                format!("当前已配对 {} 个远端节点", peers.len())
                                            }),
                                    ),
                            )
                            .child(
                                div()
                                    .w_full()
                                    .min_w_0()
                                    .truncate()
                                    .font_family(SharedString::from("Menlo"))
                                    .text_size(crate::theme::ui_px(10.5))
                                    .text_color(p.text_muted)
                                    .child(peers_path),
                            ),
                    )
                    .child(
                        div()
                            .id("set-peers-refresh")
                            .flex_shrink_0()
                            .flex()
                            .items_center()
                            .gap_1()
                            .px_2p5()
                            .py_1()
                            .rounded(px(6.0))
                            .bg(p.bg_canvas)
                            .border_1()
                            .border_color(p.border_strong)
                            .cursor(CursorStyle::PointingHand)
                            .hover(move |s| s.bg(p.bg_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.trigger_peers_load(cx, true);
                                }),
                            )
                            .child(ui_icon(UiIcon::RefreshCw, 12.0, p.text_secondary))
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(11.0))
                                    .text_color(p.text_primary)
                                    .child(if loading { "刷新中…" } else { "刷新" }),
                            ),
                    ),
            );

        if let Some((msg, is_err)) = banner {
            root = root.child(status_banner(
                "set-peers-banner-close",
                msg,
                is_err,
                p,
                cx.listener(|_, _, _, cx| {
                    cx.default_global::<NotifyPeersSettingsState>().peers_status_banner = None;
                    cx.notify();
                }),
            ));
        }

        // 1. Add / Update Paired Peer Form Card
        let mut add_card = elevated_card(
            "添加 / 更新配对节点",
            "填写远端网关别名、地址与 Bearer Token；同名节点将自动覆盖更新配置。",
            p,
        );
        if let (Some(name_in), Some(url_in)) = (n_in, u_in) {
            add_card = add_card.child(
                div()
                    .w_full()
                    .min_w_0()
                    .flex()
                    .gap_2p5()
                    .child(
                        div()
                            .w(px(190.0))
                            .flex_shrink_0()
                            .child(labeled_input("节点别名", name_in, p)),
                    )
                    .child(
                        div()
                            .flex_1()
                            .min_w_0()
                            .child(labeled_input("网关地址 URL", url_in, p)),
                    ),
            );
        }
        if let Some(tok_in) = t_in {
            add_card = add_card.child(labeled_input("Bearer Token", tok_in, p));
        }
        if let Some(wd_in) = w_in {
            add_card = add_card.child(labeled_input("远端默认工作目录（可选）", wd_in, p));
        }
        add_card = add_card.child(
            div()
                .w_full()
                .min_w_0()
                .flex()
                .justify_end()
                .pt_1()
                .child(
                    div()
                        .id("set-peer-add-btn")
                        .px_3p5()
                        .py_1p5()
                        .rounded(px(6.0))
                        .bg(p.accent)
                        .cursor(CursorStyle::PointingHand)
                        .text_size(crate::theme::ui_px(12.0))
                        .font_weight(FontWeight::SEMIBOLD)
                        .text_color(p.bg_canvas)
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(|app, _, _, cx| {
                                app.trigger_peer_add(cx);
                            }),
                        )
                        .child(if submitting {
                            "提交配对中…"
                        } else {
                            "+ 添加配对节点"
                        }),
                ),
        );

        // 2. Paired Peers List Card
        let mut list_card = elevated_card(
            "已配对节点列表",
            "点击「Ping 测速」异步检测远端延迟、主机名与可用智能体驱动（不阻塞界面）。",
            p,
        );
        if peers.is_empty() {
            list_card = list_card.child(
                div()
                    .w_full()
                    .min_w_0()
                    .p_3()
                    .rounded(px(6.0))
                    .bg(p.bg_canvas)
                    .border_1()
                    .border_color(p.border)
                    .text_size(crate::theme::ui_px(11.5))
                    .text_color(p.text_muted)
                    .child("暂无已配对远端节点。请先在远端宿主机运行下方启动命令，然后在上方表单添加节点。"),
            );
        } else {
            let mut rows = div().flex().flex_col().gap_2();
            for (idx, peer) in peers.iter().enumerate() {
                let pname = peer.name.clone();
                let ping_state = pings.get(&pname).cloned();
                let is_pinging = matches!(ping_state, Some(PeerPingState::Pinging));
                let is_removing = removing.contains(&pname);
                let ping_name = pname.clone();
                let remove_name = pname.clone();

                let ping_badge: Option<gpui::AnyElement> = match ping_state {
                    Some(PeerPingState::Pinging) => Some(
                        div()
                            .px_2()
                            .py(px(1.5))
                            .rounded(px(999.0))
                            .bg(p.info_bg)
                            .text_size(crate::theme::ui_px(10.5))
                            .text_color(p.info)
                            .child("测速中…")
                            .into_any_element(),
                    ),
                    Some(PeerPingState::Ok(resp)) => {
                        let summary = format_peer_ping_ok_badge(&resp);
                        let tip_detail = if resp.version.trim().is_empty() {
                            resp.url.clone()
                        } else {
                            format!("{} · {}", resp.version, resp.url)
                        };
                        Some(
                            div()
                                .id(("set-peer-ok", idx))
                                .max_w(px(280.0))
                                .truncate()
                                .px_2()
                                .py(px(1.5))
                                .rounded(px(999.0))
                                .bg(p.success_bg)
                                .border_1()
                                .border_color(p.success)
                                .text_size(crate::theme::ui_px(10.5))
                                .font_weight(FontWeight::MEDIUM)
                                .text_color(p.success)
                                .tooltip(ui_tooltip(summary.clone(), tip_detail, p))
                                .child(summary)
                                .into_any_element(),
                        )
                    }
                    Some(PeerPingState::Err(err)) => Some(
                        div()
                            .id(("set-peer-err", idx))
                            .max_w(px(280.0))
                            .truncate()
                            .px_2()
                            .py(px(1.5))
                            .rounded(px(999.0))
                            .bg(p.danger_bg)
                            .border_1()
                            .border_color(p.danger)
                            .text_size(crate::theme::ui_px(10.5))
                            .text_color(p.danger)
                            .tooltip(ui_tooltip("Ping 失败详情", err.clone(), p))
                            .child(format!("✕ {err}"))
                            .into_any_element(),
                    ),
                    None => None,
                };

                rows = rows.child(
                    div()
                        .w_full()
                        .min_w_0()
                        .overflow_hidden()
                        .flex()
                        .flex_col()
                        .gap_1p5()
                        .p_3()
                        .rounded(px(7.0))
                        .bg(p.bg_canvas)
                        .border_1()
                        .border_color(p.border)
                        .child(
                            div()
                                .w_full()
                                .min_w_0()
                                .flex()
                                .items_center()
                                .justify_between()
                                .gap_2()
                                .child(
                                    div()
                                        .flex()
                                        .flex_wrap()
                                        .items_center()
                                        .flex_1()
                                        .min_w_0()
                                        .gap_1p5()
                                        .child(ui_icon(UiIcon::Globe, 14.0, p.accent))
                                        .child(
                                            div()
                                                .flex_shrink_0()
                                                .text_size(crate::theme::ui_px(12.5))
                                                .font_weight(FontWeight::SEMIBOLD)
                                                .text_color(p.text_primary)
                                                .child(peer.name.clone()),
                                        )
                                        .when_some(ping_badge, |this, badge| this.child(badge)),
                                )
                                .child(
                                    div()
                                        .flex()
                                        .items_center()
                                        .flex_shrink_0()
                                        .gap_1p5()
                                        .child(
                                            div()
                                                .id(("set-peer-ping", idx))
                                                .px_2()
                                                .py(px(3.0))
                                                .rounded(px(5.0))
                                                .bg(p.bg_elevated)
                                                .border_1()
                                                .border_color(p.border_strong)
                                                .cursor(CursorStyle::PointingHand)
                                                .text_size(crate::theme::ui_px(11.0))
                                                .text_color(p.text_primary)
                                                .hover(move |s| s.bg(p.bg_hover))
                                                .on_mouse_down(
                                                    MouseButton::Left,
                                                    cx.listener(move |app, _, _, cx| {
                                                        app.trigger_peer_ping(
                                                            ping_name.clone(),
                                                            cx,
                                                        );
                                                    }),
                                                )
                                                .child(if is_pinging {
                                                    "测速中…"
                                                } else {
                                                    "Ping 测速"
                                                }),
                                        )
                                        .child(
                                            div()
                                                .id(("set-peer-rm", idx))
                                                .px_2()
                                                .py(px(3.0))
                                                .rounded(px(5.0))
                                                .bg(p.danger_bg)
                                                .border_1()
                                                .border_color(p.danger)
                                                .cursor(CursorStyle::PointingHand)
                                                .text_size(crate::theme::ui_px(11.0))
                                                .text_color(p.danger)
                                                .on_mouse_down(
                                                    MouseButton::Left,
                                                    cx.listener(move |app, _, _, cx| {
                                                        app.trigger_peer_remove(
                                                            remove_name.clone(),
                                                            cx,
                                                        );
                                                    }),
                                                )
                                                .child(if is_removing { "移除中…" } else { "移除" }),
                                        ),
                                ),
                        )
                        .child(
                            div()
                                .w_full()
                                .min_w_0()
                                .flex()
                                .flex_col()
                                .gap(px(2.0))
                                .child(
                                    div()
                                        .w_full()
                                        .min_w_0()
                                        .truncate()
                                        .font_family(SharedString::from("Menlo"))
                                        .text_size(crate::theme::ui_px(10.5))
                                        .text_color(p.text_secondary)
                                        .child(format!("URL: {}", peer.url)),
                                )
                                .when(!peer.default_work_dir.trim().is_empty(), |this| {
                                    this.child(
                                        div()
                                            .w_full()
                                            .min_w_0()
                                            .truncate()
                                            .font_family(SharedString::from("Menlo"))
                                            .text_size(crate::theme::ui_px(10.5))
                                            .text_color(p.text_muted)
                                            .child(format!(
                                                "默认工作目录: {}",
                                                peer.default_work_dir
                                            )),
                                    )
                                }),
                        ),
                );
            }
            list_card = list_card.child(rows);
        }

        // 3. Remote Host Launch Guide Card
        let guide_card = elevated_card(
            "远端宿主机启动指引",
            "在远端 Linux / macOS 机器安装 `hive` 后，执行下方命令启动鉴权远端网关，再于上方填入网关地址与密钥完成配对。",
            p,
        )
        .child(
            div()
                .w_full()
                .min_w_0()
                .flex()
                .items_center()
                .justify_between()
                .gap_2()
                .px_3()
                .py_2()
                .rounded(px(6.0))
                .bg(p.bg_canvas)
                .border_1()
                .border_color(p.border_strong)
                .child(
                    div()
                        .flex_1()
                        .min_w_0()
                        .truncate()
                        .font_family(SharedString::from("Menlo"))
                        .text_size(crate::theme::ui_px(11.0))
                        .text_color(p.text_primary)
                        .child(REMOTE_SERVE_GUIDE_CMD),
                )
                .child(
                    div()
                        .id("set-peer-copy-serve-cmd")
                        .flex_shrink_0()
                        .flex()
                        .items_center()
                        .gap_1()
                        .px_2p5()
                        .py_1()
                        .rounded(px(5.0))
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
                                cx.write_to_clipboard(ClipboardItem::new_string(
                                    REMOTE_SERVE_GUIDE_CMD.to_string(),
                                ));
                                app.set_toast("已复制远端启动命令到剪贴板", false, cx);
                            }),
                        )
                        .child(ui_icon(UiIcon::Copy, 12.0, p.text_secondary))
                        .child("复制启动命令"),
                ),
        );

        root.child(add_card).child(list_card).child(guide_card)
    }
}

fn elevated_card(title: &'static str, desc: &'static str, p: ThemePalette) -> gpui::Div {
    div()
        .w_full()
        .min_w_0()
        .overflow_hidden()
        .flex()
        .flex_col()
        .gap_2p5()
        .p_3p5()
        .rounded(px(8.0))
        .bg(p.bg_elevated)
        .border_1()
        .border_color(p.border)
        .child(
            div()
                .w_full()
                .min_w_0()
                .flex()
                .flex_col()
                .gap_0p5()
                .child(
                    div()
                        .w_full()
                        .min_w_0()
                        .text_size(crate::theme::ui_px(13.0))
                        .font_weight(FontWeight::SEMIBOLD)
                        .text_color(p.text_primary)
                        .child(title),
                )
                .child(
                    div()
                        .w_full()
                        .min_w_0()
                        .line_height(px(18.0))
                        .text_size(crate::theme::ui_px(12.0))
                        .text_color(p.text_muted)
                        .child(desc),
                ),
        )
}

fn labeled_input(label: &'static str, field: Entity<TextField>, p: ThemePalette) -> gpui::Div {
    div()
        .w_full()
        .min_w_0()
        .flex()
        .flex_col()
        .gap_1()
        .child(
            div()
                .text_size(crate::theme::ui_px(11.5))
                .font_weight(FontWeight::MEDIUM)
                .text_color(p.text_secondary)
                .child(label),
        )
        .child(field)
}

fn status_banner(
    close_id: &'static str,
    message: String,
    is_error: bool,
    p: ThemePalette,
    on_close: impl Fn(&gpui::MouseDownEvent, &mut gpui::Window, &mut gpui::App) + 'static,
) -> impl IntoElement {
    div()
        .w_full()
        .min_w_0()
        .flex()
        .items_center()
        .justify_between()
        .gap_2()
        .px_3()
        .py_2()
        .rounded(px(7.0))
        .bg(if is_error { p.danger_bg } else { p.success_bg })
        .border_1()
        .border_color(if is_error { p.danger } else { p.success })
        .child(
            div()
                .flex_1()
                .min_w_0()
                .text_size(crate::theme::ui_px(11.5))
                .text_color(if is_error { p.danger } else { p.success })
                .child(message),
        )
        .child(
            div()
                .id(close_id)
                .flex_shrink_0()
                .cursor(CursorStyle::PointingHand)
                .on_mouse_down(MouseButton::Left, on_close)
                .child(ui_icon(
                    UiIcon::X,
                    12.0,
                    if is_error { p.danger } else { p.success },
                )),
        )
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_notify_config_json_roundtrip_and_event_toggling() {
        let mut cfg = NotifyConfigDto {
            feishu_webhook_url: "https://open.feishu.cn/open-apis/bot/v2/hook/abc".into(),
            feishu_secret: "sec-123".into(),
            telegram_bot_token: "999:TOKEN".into(),
            telegram_chat_id: "-10012345".into(),
            generic_webhook_url: "https://hooks.example.com/hive".into(),
            inbound_listen_addr: "127.0.0.1:9480".into(),
            inbound_token: "hive_abcdef0123456789".into(),
            events: default_notify_events(),
        };
        assert!(validate_notify_config(&cfg).is_ok());

        let raw = serde_json::to_string(&cfg).unwrap();
        let decoded: NotifyConfigDto = serde_json::from_str(&raw).unwrap();
        assert_eq!(decoded, cfg);

        // Toggle off & toggle back on
        assert!(notify_event_enabled(&cfg.events, "decision_card"));
        toggle_notify_event(&mut cfg.events, "decision_card");
        assert!(!notify_event_enabled(&cfg.events, "decision_card"));
        assert!(notify_event_enabled(&cfg.events, "human_gate"));
        toggle_notify_event(&mut cfg.events, "decision_card");
        assert!(notify_event_enabled(&cfg.events, "decision_card"));

        // Wildcard expansion on toggle off
        let mut wild = vec!["*".to_string()];
        assert!(notify_event_enabled(&wild, "milestone"));
        toggle_notify_event(&mut wild, "milestone");
        assert!(!notify_event_enabled(&wild, "milestone"));
        assert!(notify_event_enabled(&wild, "decision_card"));
        assert!(notify_event_enabled(&wild, "human_gate"));
        assert!(notify_event_enabled(&wild, "circuit_breaker"));

        // Null events array and RPC envelope compatibility
        let env_val = json!({
            "notify": {
                "feishu_webhook_url": "https://open.feishu.cn/hook/1",
                "events": null
            },
            "inbound_listening_addr": "127.0.0.1:9480",
            "config_path": "/Users/test/.hive/config.toml"
        });
        let resp = parse_notify_get_config_value(&env_val);
        assert_eq!(resp.inbound_listening_addr, "127.0.0.1:9480");
        assert_eq!(resp.notify.feishu_webhook_url, "https://open.feishu.cn/hook/1");
        assert!(resp.notify.events.is_empty());

        // Validation catches bad URLs and bad listen address
        let mut bad = NotifyConfigDto::default();
        bad.feishu_webhook_url = "ftp://bad.example".into();
        assert!(validate_notify_config(&bad).is_err());

        let mut bad_addr = NotifyConfigDto::default();
        bad_addr.inbound_listen_addr = "not-a-host-port".into();
        assert!(validate_notify_config(&bad_addr).is_err());
    }

    #[test]
    fn test_notify_config_toml_readonly_fallback_parser() {
        let toml = r#"
version = 1

[coordinator]
driver = "agy"

[notify]
feishu_webhook_url = "https://open.feishu.cn/open-apis/bot/v2/hook/xyz" # comment
feishu_secret = "my#secret"
telegram_bot_token = "123:ABC"
telegram_chat_id = "-100999"
generic_webhook_url = "https://hooks.example.org/events"
inbound_listen_addr = "127.0.0.1:9480"
inbound_token = "tok_9988"
events = [
  "decision_card",
  "circuit_breaker",
]
"#;
        let parsed = parse_notify_from_config_toml(toml);
        assert_eq!(
            parsed.feishu_webhook_url,
            "https://open.feishu.cn/open-apis/bot/v2/hook/xyz"
        );
        assert_eq!(parsed.feishu_secret, "my#secret");
        assert_eq!(parsed.telegram_bot_token, "123:ABC");
        assert_eq!(parsed.telegram_chat_id, "-100999");
        assert_eq!(parsed.generic_webhook_url, "https://hooks.example.org/events");
        assert_eq!(parsed.inbound_listen_addr, "127.0.0.1:9480");
        assert_eq!(parsed.inbound_token, "tok_9988");
        assert_eq!(parsed.events, vec!["decision_card", "circuit_breaker"]);
    }

    #[test]
    fn test_generate_random_inbound_token_properties() {
        let t1 = generate_random_inbound_token();
        let t2 = generate_random_inbound_token();
        assert!(t1.starts_with("hive_"));
        assert_eq!(t1.len(), 37);
        assert!(t1[5..].chars().all(|c| c.is_ascii_hexdigit()));
        assert_ne!(t1, t2);
    }

    #[test]
    fn test_peer_form_validation_list_parsing_and_ping_badge() {
        // Valid form normalizes trailing slash and trims whitespace
        let req = validate_peer_add_form(
            " linux-gpu ",
            " http://192.168.1.20:9477/ ",
            " secret-token ",
            " /srv/work ",
        )
        .unwrap();
        assert_eq!(req.name, "linux-gpu");
        assert_eq!(req.url, "http://192.168.1.20:9477");
        assert_eq!(req.token, "secret-token");
        assert_eq!(req.default_work_dir, "/srv/work");

        // Reject invalid name, URL, scheme, or empty token
        assert!(validate_peer_add_form("", "http://127.0.0.1:9477", "tok", "").is_err());
        assert!(validate_peer_add_form("bad/name", "http://127.0.0.1:9477", "tok", "").is_err());
        assert!(validate_peer_add_form("bad name", "http://127.0.0.1:9477", "tok", "").is_err());
        assert!(validate_peer_add_form("gpu", "ftp://127.0.0.1:9477", "tok", "").is_err());
        assert!(validate_peer_add_form("gpu", "not-a-url", "tok", "").is_err());
        assert!(validate_peer_add_form("gpu", "http://127.0.0.1:9477", "   ", "").is_err());

        // Peer list parsing supports null, raw array, and {peers: [...]}
        assert!(parse_peer_list_value(&Value::Null).is_empty());
        let arr = json!([{ "name": "gpu-1", "url": "http://10.0.0.2:9477", "default_work_dir": "/work" }]);
        let parsed = parse_peer_list_value(&arr);
        assert_eq!(parsed.len(), 1);
        assert_eq!(parsed[0].name, "gpu-1");

        // Ping badge formatting
        let pong = PeerPingResp {
            name: "linux-gpu".into(),
            url: "http://192.168.1.20:9477".into(),
            ok: true,
            hostname: "gpu-host".into(),
            drivers: vec!["agy".into(), "codex".into(), "acp".into()],
            version: "0.2.0".into(),
            latency_ms: 3,
        };
        assert_eq!(
            format_peer_ping_ok_badge(&pong),
            "✓ 3ms · gpu-host · agy/codex/acp"
        );
    }
}
