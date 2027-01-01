use gpui::{Bounds, Pixels, Window};
use raw_window_handle::{HasWindowHandle, RawWindowHandle};
use std::borrow::Cow;
use std::collections::HashMap;
use std::fs::File;
use std::io::{Read, Seek, SeekFrom};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{LazyLock, Mutex};
use wry::dpi::{LogicalPosition, LogicalSize};
use wry::http::{Method, Request, Response, StatusCode, header};
use wry::{Rect, WebView, WebViewBuilder};

const MAX_MEDIA_CHUNK_BYTES: u64 = 2 * 1024 * 1024; // 2 MiB streaming range chunk

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum MediaKind {
    Video,
    Audio,
}

/// Returns the media kind & MIME type for supported local/remote audio and video extensions.
pub fn media_info_for_ext(ext: &str) -> Option<(MediaKind, &'static str)> {
    match ext.trim().trim_start_matches('.').to_ascii_lowercase().as_str() {
        "mp4" | "m4v" => Some((MediaKind::Video, "video/mp4")),
        "mov" => Some((MediaKind::Video, "video/quicktime")),
        "webm" => Some((MediaKind::Video, "video/webm")),
        "ogv" => Some((MediaKind::Video, "video/ogg")),
        "mkv" => Some((MediaKind::Video, "video/x-matroska")),
        "mp3" => Some((MediaKind::Audio, "audio/mpeg")),
        "m4a" => Some((MediaKind::Audio, "audio/mp4")),
        "wav" => Some((MediaKind::Audio, "audio/wav")),
        "ogg" => Some((MediaKind::Audio, "audio/ogg")),
        "aac" => Some((MediaKind::Audio, "audio/aac")),
        "flac" => Some((MediaKind::Audio, "audio/flac")),
        "opus" => Some((MediaKind::Audio, "audio/opus")),
        _ => None,
    }
}

pub fn media_kind_for_ext(ext: &str) -> Option<MediaKind> {
    media_info_for_ext(ext).map(|(k, _)| k)
}

/// Detects whether a URL (`file://`, `http://`, `https://`, or raw path) points to a supported audio/video file.
pub fn media_kind_for_url(raw_url: &str) -> Option<MediaKind> {
    let trimmed = raw_url.trim();
    if trimmed.is_empty() {
        return None;
    }
    if let Ok(parsed) = url::Url::parse(trimmed) {
        if let Some(ext) = Path::new(parsed.path()).extension() {
            return media_kind_for_ext(&ext.to_string_lossy());
        }
    }
    Path::new(trimmed)
        .extension()
        .and_then(|e| media_kind_for_ext(&e.to_string_lossy()))
}

/// Extracts a local filesystem path when `raw_url` is a `file://` URL pointing to a supported audio/video file.
pub fn local_media_path_from_url(raw_url: &str) -> Option<(PathBuf, MediaKind, &'static str)> {
    let parsed = url::Url::parse(raw_url.trim()).ok()?;
    if parsed.scheme() != "file" {
        return None;
    }
    let path = parsed.to_file_path().ok()?;
    let ext = path.extension()?.to_string_lossy().to_lowercase();
    let (kind, mime) = media_info_for_ext(&ext)?;
    Some((path, kind, mime))
}

#[derive(Clone)]
struct RegisteredMedia {
    path: PathBuf,
    kind: MediaKind,
    mime: &'static str,
}

static MEDIA_TOKEN_SEQ: AtomicU64 = AtomicU64::new(1);
static MEDIA_BY_TOKEN: LazyLock<Mutex<HashMap<String, RegisteredMedia>>> =
    LazyLock::new(|| Mutex::new(HashMap::new()));
static TOKEN_BY_PATH: LazyLock<Mutex<HashMap<PathBuf, String>>> =
    LazyLock::new(|| Mutex::new(HashMap::new()));

fn register_local_media(path: PathBuf, kind: MediaKind, mime: &'static str) -> String {
    let canon = std::fs::canonicalize(&path).unwrap_or(path);
    if let Ok(map) = TOKEN_BY_PATH.lock() {
        if let Some(existing) = map.get(&canon) {
            return existing.clone();
        }
    }
    let token = format!("m{}", MEDIA_TOKEN_SEQ.fetch_add(1, Ordering::Relaxed));
    if let Ok(mut by_tok) = MEDIA_BY_TOKEN.lock() {
        if by_tok.len() >= 128 {
            by_tok.clear();
            if let Ok(mut by_path) = TOKEN_BY_PATH.lock() {
                by_path.clear();
            }
        }
        by_tok.insert(
            token.clone(),
            RegisteredMedia {
                path: canon.clone(),
                kind,
                mime,
            },
        );
    }
    if let Ok(mut by_path) = TOKEN_BY_PATH.lock() {
        by_path.insert(canon, token.clone());
    }
    token
}

fn lookup_local_media(token: &str) -> Option<RegisteredMedia> {
    MEDIA_BY_TOKEN
        .lock()
        .ok()
        .and_then(|map| map.get(token).cloned())
}

fn html_escape(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    for ch in s.chars() {
        match ch {
            '&' => out.push_str("&amp;"),
            '<' => out.push_str("&lt;"),
            '>' => out.push_str("&gt;"),
            '"' => out.push_str("&quot;"),
            '\'' => out.push_str("&#39;"),
            _ => out.push(ch),
        }
    }
    out
}

fn format_file_size(bytes: u64) -> String {
    const KB: f64 = 1024.0;
    const MB: f64 = 1024.0 * 1024.0;
    const GB: f64 = 1024.0 * 1024.0 * 1024.0;
    let b = bytes as f64;
    if b >= GB {
        format!("{:.2} GB", b / GB)
    } else if b >= MB {
        format!("{:.2} MB", b / MB)
    } else if b >= KB {
        format!("{:.1} KB", b / KB)
    } else {
        format!("{bytes} B")
    }
}

/// Parses an HTTP `Range: bytes=...` header into an inclusive `(start, end)` byte range
/// capped to `MAX_MEDIA_CHUNK_BYTES` for open-ended ranges.
pub(crate) fn parse_http_byte_range(
    range_header: &str,
    total_len: u64,
) -> Result<(u64, u64), ()> {
    if total_len == 0 {
        return Err(());
    }
    let spec = range_header
        .trim()
        .strip_prefix("bytes=")
        .ok_or(())?
        .split(',')
        .next()
        .ok_or(())?
        .trim();
    let (start_s, end_s) = spec.split_once('-').ok_or(())?;
    let start_s = start_s.trim();
    let end_s = end_s.trim();

    if start_s.is_empty() {
        // Suffix range: bytes=-N
        let suffix: u64 = end_s.parse().map_err(|_| ())?;
        if suffix == 0 {
            return Err(());
        }
        let start = total_len.saturating_sub(suffix);
        return Ok((start, total_len - 1));
    }

    let start: u64 = start_s.parse().map_err(|_| ())?;
    if start >= total_len {
        return Err(());
    }
    let end = if end_s.is_empty() {
        start
            .saturating_add(MAX_MEDIA_CHUNK_BYTES - 1)
            .min(total_len - 1)
    } else {
        let parsed_end: u64 = end_s.parse().map_err(|_| ())?;
        if parsed_end < start {
            return Err(());
        }
        parsed_end
            .min(total_len - 1)
            .min(start.saturating_add(MAX_MEDIA_CHUNK_BYTES - 1))
    };
    Ok((start, end))
}

fn render_media_player_html(token: &str, media: &RegisteredMedia, is_dark: bool) -> String {
    let file_name = media
        .path
        .file_name()
        .map(|s| s.to_string_lossy().to_string())
        .unwrap_or_else(|| "媒体文件".to_string());
    let ext_label = media
        .path
        .extension()
        .map(|e| e.to_string_lossy().to_uppercase())
        .unwrap_or_else(|| "MEDIA".to_string());
    let size_label = std::fs::metadata(&media.path)
        .map(|m| format_file_size(m.len()))
        .unwrap_or_default();
    let escaped_name = html_escape(&file_name);
    let escaped_ext = html_escape(&ext_label);
    let escaped_size = html_escape(&size_label);
    let stream_url = format!("hivemedia://localhost/stream/{token}");

    let (bg, card_bg, border, text_pri, text_mut, accent_bg, accent_fg) = if is_dark {
        (
            "#111318", "#1a1d24", "#2a2f3a", "#e6eaf2", "#8d96a8", "#1e2a3d", "#60a5fa",
        )
    } else {
        (
            "#f4f5f7", "#ffffff", "#dfe3ea", "#181c24", "#5c6473", "#e8f1ff", "#2563eb",
        )
    };

    match media.kind {
        MediaKind::Video => format!(
            r#"<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>{escaped_name}</title>
<style>
  * {{ box-sizing: border-box; margin: 0; padding: 0; }}
  html, body {{
    width: 100%; height: 100%; overflow: hidden;
    background: {bg}; color: {text_pri};
    font-family: -apple-system, BlinkMacSystemFont, "SF Pro Text", "PingFang SC", sans-serif;
    display: flex; flex-direction: column; align-items: center; justify-content: center;
  }}
  .stage {{
    width: 100%; height: 100%; padding: 16px;
    display: flex; flex-direction: column; align-items: center; justify-content: center; gap: 12px;
  }}
  video {{
    max-width: 100%; max-height: calc(100vh - 56px);
    width: auto; height: auto;
    border-radius: 8px; background: #000;
    box-shadow: 0 12px 32px rgba(0, 0, 0, 0.28);
    outline: none;
  }}
  .meta {{
    font-size: 12px; color: {text_mut};
    display: flex; align-items: center; gap: 8px;
    max-width: 100%; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
  }}
  .badge {{
    padding: 1px 6px; border-radius: 4px; font-size: 11px; font-weight: 600;
    background: {accent_bg}; color: {accent_fg};
  }}
  .err {{
    display: none; padding: 12px 16px; border-radius: 8px;
    background: {card_bg}; border: 1px solid {border};
    color: {text_mut}; font-size: 13px; text-align: center; max-width: 460px; line-height: 1.5;
  }}
</style>
</head>
<body>
  <div class="stage">
    <video id="player" controls playsinline preload="metadata" src="{stream_url}"></video>
    <div id="err" class="err">当前视频编码暂无法在内置播放器中解码，请点击右上角「↗ 外部打开」使用系统播放器播放。</div>
    <div class="meta">
      <span class="badge">{escaped_ext}</span>
      <span>{escaped_name}</span>
      <span>{escaped_size}</span>
    </div>
  </div>
<script>
  const v = document.getElementById('player');
  const errEl = document.getElementById('err');
  v.addEventListener('error', () => {{ errEl.style.display = 'block'; }});
  window.addEventListener('keydown', (e) => {{
    if (e.code === 'Space') {{ e.preventDefault(); v.paused ? v.play() : v.pause(); }}
    else if (e.code === 'ArrowRight') {{ v.currentTime = Math.min(v.duration || 0, v.currentTime + 5); }}
    else if (e.code === 'ArrowLeft') {{ v.currentTime = Math.max(0, v.currentTime - 5); }}
  }});
</script>
</body>
</html>"#
        ),
        MediaKind::Audio => format!(
            r#"<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>{escaped_name}</title>
<style>
  * {{ box-sizing: border-box; margin: 0; padding: 0; }}
  html, body {{
    width: 100%; height: 100%; overflow: hidden;
    background: {bg}; color: {text_pri};
    font-family: -apple-system, BlinkMacSystemFont, "SF Pro Text", "PingFang SC", sans-serif;
    display: flex; align-items: center; justify-content: center;
  }}
  .card {{
    width: min(520px, calc(100vw - 48px));
    padding: 28px 24px; border-radius: 14px;
    background: {card_bg}; border: 1px solid {border};
    box-shadow: 0 12px 32px rgba(0, 0, 0, 0.16);
    display: flex; flex-direction: column; align-items: center; gap: 16px;
  }}
  .icon {{
    width: 52px; height: 52px; border-radius: 14px;
    background: {accent_bg}; color: {accent_fg};
    display: flex; align-items: center; justify-content: center;
  }}
  .title {{
    font-size: 15px; font-weight: 600; text-align: center;
    word-break: break-all; line-height: 1.4;
  }}
  .meta {{
    font-size: 12px; color: {text_mut};
    display: flex; align-items: center; gap: 8px;
  }}
  .badge {{
    padding: 1px 6px; border-radius: 4px; font-size: 11px; font-weight: 600;
    background: {accent_bg}; color: {accent_fg};
  }}
  audio {{ width: 100%; outline: none; }}
  .err {{
    display: none; font-size: 12.5px; color: {text_mut}; text-align: center; line-height: 1.5;
  }}
</style>
</head>
<body>
  <div class="card">
    <div class="icon">
      <svg width="26" height="26" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
        <path d="M9 18V5l12-2v13"></path>
        <circle cx="6" cy="18" r="3"></circle>
        <circle cx="18" cy="16" r="3"></circle>
      </svg>
    </div>
    <div class="title">{escaped_name}</div>
    <div class="meta">
      <span class="badge">{escaped_ext}</span>
      <span>{escaped_size}</span>
    </div>
    <audio id="player" controls preload="metadata" src="{stream_url}"></audio>
    <div id="err" class="err">当前音频编码暂无法在内置播放器中解码，请点击右上角「↗ 外部打开」使用系统播放器播放。</div>
  </div>
<script>
  const a = document.getElementById('player');
  const errEl = document.getElementById('err');
  a.addEventListener('error', () => {{ errEl.style.display = 'block'; }});
  window.addEventListener('keydown', (e) => {{
    if (e.code === 'Space') {{ e.preventDefault(); a.paused ? a.play() : a.pause(); }}
    else if (e.code === 'ArrowRight') {{ a.currentTime = Math.min(a.duration || 0, a.currentTime + 5); }}
    else if (e.code === 'ArrowLeft') {{ a.currentTime = Math.max(0, a.currentTime - 5); }}
  }});
</script>
</body>
</html>"#
        ),
    }
}

fn plain_status_response(status: StatusCode, body: &'static str) -> Response<Cow<'static, [u8]>> {
    Response::builder()
        .status(status)
        .header(header::CONTENT_TYPE, "text/plain; charset=utf-8")
        .body(Cow::Borrowed(body.as_bytes()))
        .unwrap()
}

fn handle_hivemedia_protocol(
    _id: wry::WebViewId,
    request: Request<Vec<u8>>,
) -> Response<Cow<'static, [u8]>> {
    let uri = request.uri();
    let path = uri.path();
    let query = uri.query().unwrap_or("");

    if let Some(token) = path.strip_prefix("/player/") {
        let token = token.trim_matches('/');
        let Some(media) = lookup_local_media(token) else {
            return plain_status_response(StatusCode::NOT_FOUND, "media not found");
        };
        let is_dark = !query.contains("dark=0");
        let html = render_media_player_html(token, &media, is_dark);
        return Response::builder()
            .status(StatusCode::OK)
            .header(header::CONTENT_TYPE, "text/html; charset=utf-8")
            .header(header::CACHE_CONTROL, "no-store")
            .body(Cow::Owned(html.into_bytes()))
            .unwrap();
    }

    if let Some(token) = path.strip_prefix("/stream/") {
        let token = token.trim_matches('/');
        let Some(media) = lookup_local_media(token) else {
            return plain_status_response(StatusCode::NOT_FOUND, "media not found");
        };
        let Ok(mut file) = File::open(&media.path) else {
            return plain_status_response(StatusCode::NOT_FOUND, "file unavailable");
        };
        let Ok(meta) = file.metadata() else {
            return plain_status_response(StatusCode::INTERNAL_SERVER_ERROR, "metadata failed");
        };
        let total_len = meta.len();

        if request.method() == Method::HEAD {
            return Response::builder()
                .status(StatusCode::OK)
                .header(header::CONTENT_TYPE, media.mime)
                .header(header::ACCEPT_RANGES, "bytes")
                .header(header::CONTENT_LENGTH, total_len.to_string())
                .body(Cow::Borrowed(&[] as &[u8]))
                .unwrap();
        }

        if let Some(range_val) = request
            .headers()
            .get(header::RANGE)
            .and_then(|v| v.to_str().ok())
        {
            match parse_http_byte_range(range_val, total_len) {
                Ok((start, end)) => {
                    let chunk_len = end - start + 1;
                    if file.seek(SeekFrom::Start(start)).is_err() {
                        return plain_status_response(
                            StatusCode::INTERNAL_SERVER_ERROR,
                            "seek failed",
                        );
                    }
                    let mut buf = Vec::with_capacity(chunk_len as usize);
                    if file.take(chunk_len).read_to_end(&mut buf).is_err() {
                        return plain_status_response(
                            StatusCode::INTERNAL_SERVER_ERROR,
                            "read failed",
                        );
                    }
                    let actual_end = start + (buf.len() as u64).saturating_sub(1);
                    return Response::builder()
                        .status(StatusCode::PARTIAL_CONTENT)
                        .header(header::CONTENT_TYPE, media.mime)
                        .header(header::ACCEPT_RANGES, "bytes")
                        .header(
                            header::CONTENT_RANGE,
                            format!("bytes {start}-{actual_end}/{total_len}"),
                        )
                        .header(header::CONTENT_LENGTH, buf.len().to_string())
                        .body(Cow::Owned(buf))
                        .unwrap();
                }
                Err(()) => {
                    return Response::builder()
                        .status(StatusCode::RANGE_NOT_SATISFIABLE)
                        .header(header::CONTENT_RANGE, format!("bytes */{total_len}"))
                        .body(Cow::Borrowed(&[] as &[u8]))
                        .unwrap();
                }
            }
        }

        // Non-range GET: stream up to full file (or bounded first chunk if huge).
        let read_len = total_len.min(MAX_MEDIA_CHUNK_BYTES * 8);
        let mut buf = Vec::with_capacity(read_len as usize);
        if file.take(read_len).read_to_end(&mut buf).is_err() {
            return plain_status_response(StatusCode::INTERNAL_SERVER_ERROR, "read failed");
        }
        if (buf.len() as u64) < total_len {
            let end = (buf.len() as u64).saturating_sub(1);
            return Response::builder()
                .status(StatusCode::PARTIAL_CONTENT)
                .header(header::CONTENT_TYPE, media.mime)
                .header(header::ACCEPT_RANGES, "bytes")
                .header(header::CONTENT_RANGE, format!("bytes 0-{end}/{total_len}"))
                .header(header::CONTENT_LENGTH, buf.len().to_string())
                .body(Cow::Owned(buf))
                .unwrap();
        }
        return Response::builder()
            .status(StatusCode::OK)
            .header(header::CONTENT_TYPE, media.mime)
            .header(header::ACCEPT_RANGES, "bytes")
            .header(header::CONTENT_LENGTH, buf.len().to_string())
            .body(Cow::Owned(buf))
            .unwrap();
    }

    plain_status_response(StatusCode::NOT_FOUND, "not found")
}

/// On-demand local child WebView manager (`WKWebView` on macOS).
///
/// Design invariants:
/// - **Zero resident WebView instances** when no web/PDF/media tab is open.
/// - Mounted ONLY within the exact center tab canvas `Bounds<Pixels>` rectangle.
/// - Immediately pauses playing media & calls `set_visible(false)` whenever switching away from
///   a web/PDF/media tab OR whenever ANY top-level modal overlay is open so the native child view
///   never occludes GPUI modals!
pub struct ChildWebViewHost {
    webview: Option<WebView>,
    loaded_url: String,
    last_bounds: Option<(f64, f64, f64, f64)>,
    visible: bool,
    last_error: Option<String>,
}

impl Default for ChildWebViewHost {
    fn default() -> Self {
        Self {
            webview: None,
            loaded_url: String::new(),
            last_bounds: None,
            visible: false,
            last_error: None,
        }
    }
}

impl ChildWebViewHost {
    #[allow(dead_code)]
    pub fn is_mounted(&self) -> bool {
        self.webview.is_some()
    }

    #[allow(dead_code)]
    pub fn is_visible(&self) -> bool {
        self.visible
    }

    pub fn last_error(&self) -> Option<&str> {
        self.last_error.as_deref()
    }

    fn resolve_target_url(raw_url: &str, is_dark: bool) -> String {
        let normalized = normalize_web_url(raw_url);
        if let Some((path, kind, mime)) = local_media_path_from_url(&normalized) {
            let token = register_local_media(path, kind, mime);
            let dark_flag = if is_dark { "1" } else { "0" };
            return format!("hivemedia://localhost/player/{token}?dark={dark_flag}");
        }
        normalized
    }

    /// Synchronizes visibility, bounds, and URL for the active web/PDF/media tab.
    /// Pass `active_url = None` when no web/PDF/media tab is currently active OR when a modal is open.
    /// Pass `has_any_web_tabs = false` to drop the underlying `WKWebView` completely (0 resident instances!).
    pub fn sync(
        &mut self,
        window: &Window,
        has_any_web_tabs: bool,
        active_url: Option<&str>,
        modal_open: bool,
        is_dark: bool,
        canvas_bounds: Option<Bounds<Pixels>>,
    ) {
        if !has_any_web_tabs {
            self.destroy();
            return;
        }

        if modal_open || active_url.is_none() {
            self.hide();
            return;
        }

        let target_url = Self::resolve_target_url(active_url.unwrap(), is_dark);
        let Some(bounds) = canvas_bounds else {
            self.hide();
            return;
        };

        let x = f32::from(bounds.origin.x).max(0.0) as f64;
        let y = f32::from(bounds.origin.y).max(0.0) as f64;
        let w = f32::from(bounds.size.width).max(1.0) as f64;
        let h = f32::from(bounds.size.height).max(1.0) as f64;
        if w < 16.0 || h < 16.0 {
            self.hide();
            return;
        }

        let rect = Rect {
            position: LogicalPosition::new(x, y).into(),
            size: LogicalSize::new(w, h).into(),
        };

        if self.webview.is_none() {
            match WebViewBuilder::new()
                .with_custom_protocol("hivemedia".into(), handle_hivemedia_protocol)
                .with_url(&target_url)
                .with_bounds(rect)
                .with_visible(true)
                .build_as_child(window)
            {
                Ok(wv) => {
                    self.webview = Some(wv);
                    self.loaded_url = target_url;
                    self.last_bounds = Some((x, y, w, h));
                    self.visible = true;
                    self.last_error = None;
                }
                Err(err) => {
                    self.last_error = Some(format!("创建局部 WebView 失败: {err}"));
                }
            }
            return;
        }

        if let Some(wv) = &self.webview {
            let new_tuple = (x, y, w, h);
            if self.last_bounds != Some(new_tuple) {
                let _ = wv.set_bounds(rect);
                self.last_bounds = Some(new_tuple);
            }
            if self.loaded_url != target_url {
                let _ = wv.load_url(&target_url);
                self.loaded_url = target_url;
            }
            if !self.visible {
                let _ = wv.set_visible(true);
                self.visible = true;
            }
        }
    }

    pub fn hide(&mut self) {
        if let Some(wv) = &self.webview {
            if self.visible {
                let _ = wv.evaluate_script(
                    "document.querySelectorAll('video,audio').forEach(function(e){try{e.pause();}catch(_){}});",
                );
                let _ = wv.set_visible(false);
                self.visible = false;
            }
            let _ = wv.focus_parent();
        }
    }

    pub fn destroy(&mut self) {
        if let Some(wv) = self.webview.take() {
            let _ = wv.evaluate_script(
                "document.querySelectorAll('video,audio').forEach(function(e){try{e.pause();}catch(_){}});",
            );
            let _ = wv.set_visible(false);
            let _ = wv.focus_parent();
            drop(wv);
        }
        self.loaded_url.clear();
        self.last_bounds = None;
        self.visible = false;
    }

    pub fn yield_focus_to_parent(&self) {
        if let Some(wv) = &self.webview {
            let _ = wv.focus_parent();
        }
    }

    pub fn navigate(&mut self, url: &str, is_dark: bool) {
        let resolved = Self::resolve_target_url(url, is_dark);
        if let Some(wv) = &self.webview {
            let _ = wv.load_url(&resolved);
            self.loaded_url = resolved;
        }
    }

    pub fn go_back(&self) {
        if let Some(wv) = &self.webview {
            let _ = wv.evaluate_script("window.history.back();");
        }
    }

    pub fn go_forward(&self) {
        if let Some(wv) = &self.webview {
            let _ = wv.evaluate_script("window.history.forward();");
        }
    }

    pub fn reload(&self) {
        if let Some(wv) = &self.webview {
            let _ = wv.evaluate_script("window.location.reload();");
        }
    }
}

/// Ensures macOS AppKit `NSWindow.firstResponder` points back to GPUI's root `NSView` (`GPUIView`),
/// even after a child `WKWebView` has been hidden or destroyed (`removeFromSuperview` resets AppKit
/// `firstResponder` to `NSWindow`, which silently breaks all keyboard/IME input across the entire app).
pub fn restore_gpui_first_responder(window: &Window) {
    #[cfg(target_os = "macos")]
    {
        use std::ffi::{c_char, c_void};

        unsafe extern "C" {
            fn sel_registerName(name: *const c_char) -> *mut c_void;
            fn objc_msgSend();
        }

        let Ok(handle) = HasWindowHandle::window_handle(window) else {
            return;
        };
        let RawWindowHandle::AppKit(appkit) = handle.as_raw() else {
            return;
        };
        let ns_view = appkit.ns_view.as_ptr();
        if ns_view.is_null() {
            return;
        }
        unsafe {
            let msg_ptr: unsafe extern "C" fn(*mut c_void, *mut c_void) -> *mut c_void =
                std::mem::transmute(objc_msgSend as *const ());
            let msg_make_fr: unsafe extern "C" fn(*mut c_void, *mut c_void, *mut c_void) -> u8 =
                std::mem::transmute(objc_msgSend as *const ());

            let sel_window = sel_registerName(c"window".as_ptr());
            let ns_window = msg_ptr(ns_view, sel_window);
            if ns_window.is_null() {
                return;
            }
            let sel_first_responder = sel_registerName(c"firstResponder".as_ptr());
            let cur_fr = msg_ptr(ns_window, sel_first_responder);
            if cur_fr != ns_view {
                let sel_make_fr = sel_registerName(c"makeFirstResponder:".as_ptr());
                let _ = msg_make_fr(ns_window, sel_make_fr, ns_view);
            }
        }
    }
    #[cfg(not(target_os = "macos"))]
    {
        let _ = window;
    }
}

pub fn normalize_web_url(raw: &str) -> String {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return "about:blank".to_string();
    }
    if trimmed.starts_with("http://")
        || trimmed.starts_with("https://")
        || trimmed.starts_with("file://")
        || trimmed.starts_with("hivemedia://")
        || trimmed.starts_with("about:")
    {
        return trimmed.to_string();
    }
    if Path::new(trimmed).is_absolute() {
        if let Ok(u) = url::Url::from_file_path(trimmed) {
            return u.to_string();
        }
    }
    if trimmed.starts_with("localhost")
        || trimmed.starts_with("127.0.0.1")
        || trimmed.starts_with("[::1]")
    {
        return format!("http://{trimmed}");
    }
    format!("https://{trimmed}")
}

pub fn file_path_to_url(path: &Path) -> String {
    url::Url::from_file_path(path)
        .map(|u| u.to_string())
        .unwrap_or_else(|_| format!("file://{}", path.to_string_lossy()))
}

pub fn open_external_url(url: &str) {
    let normalized = normalize_web_url(url);
    #[cfg(target_os = "macos")]
    {
        let _ = std::process::Command::new("open").arg(&normalized).spawn();
    }
    #[cfg(target_os = "linux")]
    {
        let _ = std::process::Command::new("xdg-open")
            .arg(&normalized)
            .spawn();
    }
    #[cfg(target_os = "windows")]
    {
        let _ = std::process::Command::new("cmd")
            .args(["/C", "start", "", &normalized])
            .spawn();
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_normalize_web_urls() {
        assert_eq!(normalize_web_url("localhost:3000"), "http://localhost:3000");
        assert_eq!(
            normalize_web_url("127.0.0.1:8080/health"),
            "http://127.0.0.1:8080/health"
        );
        assert_eq!(normalize_web_url("github.com"), "https://github.com");
        assert_eq!(
            normalize_web_url("https://www.google.com"),
            "https://www.google.com"
        );
        assert_eq!(
            normalize_web_url("/tmp/sample.pdf"),
            "file:///tmp/sample.pdf"
        );
        assert_eq!(
            normalize_web_url("/tmp/demo.mp4"),
            "file:///tmp/demo.mp4"
        );
    }

    #[test]
    fn test_default_host_has_zero_resident_webview() {
        let host = ChildWebViewHost::default();
        assert!(!host.is_mounted());
        assert!(!host.is_visible());
    }

    #[test]
    fn test_media_detection_and_byte_range_parsing() {
        assert_eq!(media_kind_for_ext("mp4"), Some(MediaKind::Video));
        assert_eq!(media_kind_for_ext(".MOV"), Some(MediaKind::Video));
        assert_eq!(media_kind_for_ext("mp3"), Some(MediaKind::Audio));
        assert_eq!(media_kind_for_ext("m4a"), Some(MediaKind::Audio));
        assert_eq!(media_kind_for_ext("wav"), Some(MediaKind::Audio));
        assert_eq!(media_kind_for_ext("rs"), None);

        assert_eq!(
            media_kind_for_url("file:///tmp/clip%201.mp4"),
            Some(MediaKind::Video)
        );
        assert_eq!(
            media_kind_for_url("https://cdn.example.com/track.mp3?token=1"),
            Some(MediaKind::Audio)
        );
        assert_eq!(media_kind_for_url("https://github.com"), None);

        // Byte range parsing (Safari/WKWebView probe bytes=0-1, open-ended, suffix, OOB)
        assert_eq!(parse_http_byte_range("bytes=0-1", 1000), Ok((0, 1)));
        assert_eq!(parse_http_byte_range("bytes=500-", 1000), Ok((500, 999)));
        assert_eq!(
            parse_http_byte_range("bytes=0-", 10 * 1024 * 1024),
            Ok((0, MAX_MEDIA_CHUNK_BYTES - 1))
        );
        assert_eq!(parse_http_byte_range("bytes=-100", 1000), Ok((900, 999)));
        assert_eq!(parse_http_byte_range("bytes=1000-1001", 1000), Err(()));
        assert_eq!(parse_http_byte_range("bytes=500-400", 1000), Err(()));
    }

    #[test]
    fn test_hivemedia_protocol_serves_player_and_206_byte_ranges() {
        let dir = tempfile::tempdir().unwrap();
        let mp4_path = dir.path().join("sample.mp4");
        let bytes = b"0123456789abcdef";
        std::fs::write(&mp4_path, bytes).unwrap();

        let token = register_local_media(mp4_path, MediaKind::Video, "video/mp4");

        // 1. Player HTML renders <video> pointing to /stream/{token}
        let player_req = Request::builder()
            .uri(format!("hivemedia://localhost/player/{token}?dark=1"))
            .body(Vec::new())
            .unwrap();
        let player_resp = handle_hivemedia_protocol("test-wv", player_req);
        assert_eq!(player_resp.status(), StatusCode::OK);
        let html = String::from_utf8_lossy(player_resp.body());
        assert!(html.contains("<video "));
        assert!(html.contains(&format!("hivemedia://localhost/stream/{token}")));

        // 2. Range probe `bytes=0-1` returns 206 Partial Content with exact Content-Range
        let range_req = Request::builder()
            .uri(format!("hivemedia://localhost/stream/{token}"))
            .header(header::RANGE, "bytes=0-1")
            .body(Vec::new())
            .unwrap();
        let range_resp = handle_hivemedia_protocol("test-wv", range_req);
        assert_eq!(range_resp.status(), StatusCode::PARTIAL_CONTENT);
        assert_eq!(
            range_resp
                .headers()
                .get(header::CONTENT_RANGE)
                .and_then(|v| v.to_str().ok()),
            Some("bytes 0-1/16")
        );
        assert_eq!(
            range_resp
                .headers()
                .get(header::CONTENT_TYPE)
                .and_then(|v| v.to_str().ok()),
            Some("video/mp4")
        );
        assert_eq!(range_resp.body().as_ref(), b"01");

        // 3. Unknown token rejected with 404 (prevents arbitrary filesystem read)
        let bad_req = Request::builder()
            .uri("hivemedia://localhost/stream/nonexistent")
            .body(Vec::new())
            .unwrap();
        let bad_resp = handle_hivemedia_protocol("test-wv", bad_req);
        assert_eq!(bad_resp.status(), StatusCode::NOT_FOUND);
    }
}
