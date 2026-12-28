use gpui::{Bounds, Pixels, Window};
use raw_window_handle::{HasWindowHandle, RawWindowHandle};
use std::path::Path;
use wry::dpi::{LogicalPosition, LogicalSize};
use wry::{Rect, WebView, WebViewBuilder};

/// On-demand local child WebView manager (`wry` `WKWebView` on macOS).
///
/// Design invariants:
/// - **Zero resident WebView instances** when no web/PDF tab is open.
/// - Mounted ONLY within the exact center tab canvas `Bounds<Pixels>` rectangle.
/// - Immediately calls `set_visible(false)` whenever switching away from a web/PDF tab
///   OR whenever ANY top-level modal overlay (`⌘K`, dialogs, theme picker) is open so the
///   native child view never occludes GPUI modals!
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

    /// Synchronizes visibility, bounds, and URL for the active web/PDF tab.
    /// Pass `active_url = None` when no web/PDF tab is currently active OR when a modal is open.
    /// Pass `has_any_web_tabs = false` to drop the underlying `WKWebView` completely (0 resident instances!).
    pub fn sync(
        &mut self,
        window: &Window,
        has_any_web_tabs: bool,
        active_url: Option<&str>,
        modal_open: bool,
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

        let target_url = normalize_web_url(active_url.unwrap());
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
                let _ = wv.set_visible(false);
                self.visible = false;
            }
            let _ = wv.focus_parent();
        }
    }

    pub fn destroy(&mut self) {
        if let Some(wv) = self.webview.take() {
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

    pub fn navigate(&mut self, url: &str) {
        let normalized = normalize_web_url(url);
        if let Some(wv) = &self.webview {
            let _ = wv.load_url(&normalized);
            self.loaded_url = normalized;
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
    }

    #[test]
    fn test_default_host_has_zero_resident_webview() {
        let host = ChildWebViewHost::default();
        assert!(!host.is_mounted());
        assert!(!host.is_visible());
    }
}
