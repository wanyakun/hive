use std::ops::Range;
use std::sync::Arc;
use std::time::Duration;

use alacritty_terminal::grid::Dimensions;
use alacritty_terminal::index::{Column, Line, Point as TermPoint, Side};
use alacritty_terminal::term::TermMode;
use alacritty_terminal::term::cell::Flags as CellFlags;
use alacritty_terminal::vte::ansi::{Color as AnsiColor, CursorShape, NamedColor};
use gpui::{
    App, Bounds, ClipboardItem, Context, CursorStyle, Element, ElementId, ElementInputHandler,
    Entity, EntityInputHandler, EventEmitter, FocusHandle, Focusable, Font, FontStyle, FontWeight,
    GlobalElementId, Hsla, IntoElement, KeyDownEvent, LayoutId, MouseButton, MouseDownEvent,
    MouseMoveEvent, MouseUpEvent, PaintQuad, Pixels, Point, Render, Rgba, ScrollDelta,
    ScrollEvent, ShapedLine, SharedString, StrikethroughStyle, Style, TextAlign, TextRun,
    UTF16Selection, UnderlineStyle, Window, div, fill, point, prelude::*, px, relative, size,
};

use crate::terminal::pty_session::{
    TerminalDetectedLink, TerminalLinkTarget, TerminalSearchMatch, ViewportRowLinkInput,
    detect_links_in_viewport_rows, encode_special_key,
};
use crate::terminal::TerminalSession;
use crate::theme::ThemePalette;

const DEFAULT_TERM_FONT_SIZE: f32 = 14.0;
const DEFAULT_TERM_FONT_WEIGHT: u16 = 400;
const DEFAULT_TERM_LINE_HEIGHT: f32 = 1.25;
const TERM_PADDING_X: f32 = 10.0;
const TERM_PADDING_Y: f32 = 8.0;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum TerminalAttachmentKind {
    Image,
    File,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct TerminalAttachment {
    pub path: String,
    pub name: String,
    pub ext: String,
    pub kind: TerminalAttachmentKind,
    pub size_bytes: u64,
    pub attached_at_hm: String,
    pub is_managed_paste: bool,
}

impl TerminalAttachment {
    pub fn is_image_ext(ext: &str) -> bool {
        matches!(
            ext.to_ascii_lowercase().as_str(),
            "png" | "jpg" | "jpeg" | "webp" | "gif" | "bmp" | "svg" | "ico" | "tiff" | "tif"
        )
    }

    pub fn display_title(&self) -> String {
        if self.is_managed_paste {
            "粘贴的图片".to_string()
        } else {
            self.name.clone()
        }
    }

    pub fn from_path(path: &std::path::Path) -> Option<Self> {
        let meta = std::fs::metadata(path).ok()?;
        if !meta.is_file() {
            return None;
        }
        let canon = std::fs::canonicalize(path).unwrap_or_else(|_| path.to_path_buf());
        let path_str = canon.to_string_lossy().to_string();
        let name = canon
            .file_name()
            .map(|n| n.to_string_lossy().to_string())
            .filter(|n| !n.is_empty())
            .unwrap_or_else(|| path_str.clone());
        let ext = canon
            .extension()
            .and_then(|e| e.to_str())
            .map(|s| s.to_ascii_lowercase())
            .unwrap_or_default();
        let kind = if Self::is_image_ext(&ext) {
            TerminalAttachmentKind::Image
        } else {
            TerminalAttachmentKind::File
        };
        let mtime = meta.modified().unwrap_or_else(|_| std::time::SystemTime::now());
        let attached_at_hm = chrono::DateTime::<chrono::Local>::from(mtime)
            .format("%H:%M")
            .to_string();
        let is_managed_paste = is_managed_pasted_image_path(&canon);
        Some(Self {
            path: path_str,
            name,
            ext,
            kind,
            size_bytes: meta.len(),
            attached_at_hm,
            is_managed_paste,
        })
    }
}

/// Strictly verifies whether `path` is a Hive-managed temporary pasted screenshot
/// (`<hive_home>/pasted-images/paste_*.<img_ext>`), rejecting symlinks and user-owned external files
/// so physical deletion can never touch arbitrary user files.
pub fn is_managed_pasted_image_path(path: &std::path::Path) -> bool {
    let Ok(sym_meta) = std::fs::symlink_metadata(path) else {
        return false;
    };
    if sym_meta.file_type().is_symlink() || !sym_meta.is_file() {
        return false;
    }
    let Some(file_name) = path.file_name().and_then(|n| n.to_str()) else {
        return false;
    };
    if !file_name.starts_with("paste_") {
        return false;
    }
    let ext = path
        .extension()
        .and_then(|e| e.to_str())
        .unwrap_or_default();
    if !TerminalAttachment::is_image_ext(ext) {
        return false;
    }
    let Some(parent) = path.parent() else {
        return false;
    };
    if parent.file_name().and_then(|n| n.to_str()) != Some("pasted-images") {
        return false;
    }
    let Some(grandparent) = parent.parent() else {
        return false;
    };
    if grandparent.file_name().and_then(|n| n.to_str()) == Some(".hive") {
        return true;
    }
    if let Ok(hive_home) = std::env::var("HIVE_HOME") {
        let trimmed = hive_home.trim();
        if !trimmed.is_empty() {
            let hh = std::fs::canonicalize(trimmed).unwrap_or_else(|_| std::path::PathBuf::from(trimmed));
            let gp = std::fs::canonicalize(grandparent).unwrap_or_else(|_| grandparent.to_path_buf());
            if hh == gp {
                return true;
            }
        }
    }
    false
}

/// Inspects `<hive_home>/pasted-images` and returns `(file_count, total_bytes)`.
pub fn inspect_pasted_images_cache(hive_home: &std::path::Path) -> (usize, u64) {
    let dir = hive_home.join("pasted-images");
    let Ok(entries) = std::fs::read_dir(&dir) else {
        return (0, 0);
    };
    let mut count = 0usize;
    let mut total_bytes = 0u64;
    for entry in entries.flatten() {
        let p = entry.path();
        if is_managed_pasted_image_path(&p) {
            if let Ok(meta) = entry.metadata() {
                count += 1;
                total_bytes = total_bytes.saturating_add(meta.len());
            }
        }
    }
    (count, total_bytes)
}

/// Cleans eligible Hive-managed pasted screenshots in `<hive_home>/pasted-images`:
/// - Never deletes files whose canonical or raw path is listed in `protected_paths`.
/// - When `max_age` is `Some(dur)`, deletes only files older than `dur` (used for startup GC).
/// - When `max_age` is `None`, deletes all unprotected cached paste screenshots immediately.
pub fn cleanup_pasted_images_cache(
    hive_home: &std::path::Path,
    max_age: Option<Duration>,
    protected_paths: &std::collections::HashSet<String>,
) -> (usize, u64) {
    let dir = hive_home.join("pasted-images");
    let Ok(entries) = std::fs::read_dir(&dir) else {
        return (0, 0);
    };
    let now = std::time::SystemTime::now();
    let mut removed = 0usize;
    let mut freed = 0u64;
    for entry in entries.flatten() {
        let p = entry.path();
        if !is_managed_pasted_image_path(&p) {
            continue;
        }
        let raw_s = p.to_string_lossy().to_string();
        let canon_s = std::fs::canonicalize(&p)
            .map(|c| c.to_string_lossy().to_string())
            .unwrap_or_else(|_| raw_s.clone());
        if protected_paths.contains(&raw_s) || protected_paths.contains(&canon_s) {
            continue;
        }
        let Ok(meta) = entry.metadata() else {
            continue;
        };
        if let Some(limit) = max_age {
            let age = meta
                .modified()
                .ok()
                .and_then(|m| now.duration_since(m).ok())
                .unwrap_or(Duration::ZERO);
            if age < limit {
                continue;
            }
        }
        let sz = meta.len();
        if std::fs::remove_file(&p).is_ok() {
            removed += 1;
            freed = freed.saturating_add(sz);
        }
    }
    (removed, freed)
}

/// Copies an image attachment as actual PNG image data (for inline paste into chat/editors/browsers)
/// or a regular file attachment as Finder file URL + UTF-8 path onto the macOS system clipboard.
pub fn copy_attachment_to_system_clipboard(
    path: &std::path::Path,
    kind: TerminalAttachmentKind,
) -> bool {
    #[cfg(target_os = "macos")]
    {
        use std::ffi::{CString, c_char, c_void};

        if !path.is_file() {
            return false;
        }
        let Some(path_str) = path.to_str() else {
            return false;
        };
        let Ok(c_path) = CString::new(path_str) else {
            return false;
        };

        unsafe extern "C" {
            fn objc_getClass(name: *const c_char) -> *mut c_void;
            fn sel_registerName(name: *const c_char) -> *mut c_void;
            fn objc_msgSend();
            fn objc_autoreleasePoolPush() -> *mut c_void;
            fn objc_autoreleasePoolPop(pool: *mut c_void);
        }

        let image_bytes = if kind == TerminalAttachmentKind::Image {
            let Ok(meta) = std::fs::metadata(path) else {
                return false;
            };
            if meta.len() == 0 || meta.len() > 40 * 1024 * 1024 {
                return false;
            }
            std::fs::read(path).ok()
        } else {
            None
        };
        let is_png = path
            .extension()
            .and_then(|e| e.to_str())
            .is_some_and(|e| e.eq_ignore_ascii_case("png"));

        unsafe {
            let pool = objc_autoreleasePoolPush();
            let msg0: unsafe extern "C" fn(*mut c_void, *mut c_void) -> *mut c_void =
                std::mem::transmute(objc_msgSend as *const ());
            let msg0_isize: unsafe extern "C" fn(*mut c_void, *mut c_void) -> isize =
                std::mem::transmute(objc_msgSend as *const ());
            let msg1: unsafe extern "C" fn(*mut c_void, *mut c_void, *mut c_void) -> *mut c_void =
                std::mem::transmute(objc_msgSend as *const ());
            let msg2_bool: unsafe extern "C" fn(
                *mut c_void,
                *mut c_void,
                *mut c_void,
                *mut c_void,
            ) -> i8 = std::mem::transmute(objc_msgSend as *const ());
            let msg_cstr: unsafe extern "C" fn(
                *mut c_void,
                *mut c_void,
                *const c_char,
            ) -> *mut c_void = std::mem::transmute(objc_msgSend as *const ());
            let msg_bytes_len: unsafe extern "C" fn(
                *mut c_void,
                *mut c_void,
                *const u8,
                usize,
            ) -> *mut c_void = std::mem::transmute(objc_msgSend as *const ());
            let msg_rep: unsafe extern "C" fn(
                *mut c_void,
                *mut c_void,
                usize,
                *mut c_void,
            ) -> *mut c_void = std::mem::transmute(objc_msgSend as *const ());

            let ns_string_cls = objc_getClass(c"NSString".as_ptr());
            let ns_data_cls = objc_getClass(c"NSData".as_ptr());
            let ns_array_cls = objc_getClass(c"NSArray".as_ptr());
            let pb_cls = objc_getClass(c"NSPasteboard".as_ptr());
            let rep_cls = objc_getClass(c"NSBitmapImageRep".as_ptr());
            let mut ok = false;

            if !ns_string_cls.is_null() && !pb_cls.is_null() {
                let sel_utf8 = sel_registerName(c"stringWithUTF8String:".as_ptr());
                let sel_general = sel_registerName(c"generalPasteboard".as_ptr());
                let sel_clear = sel_registerName(c"clearContents".as_ptr());
                let sel_set_data = sel_registerName(c"setData:forType:".as_ptr());
                let sel_set_string = sel_registerName(c"setString:forType:".as_ptr());
                let sel_set_plist = sel_registerName(c"setPropertyList:forType:".as_ptr());

                let pb = msg0(pb_cls, sel_general);
                if !pb.is_null() {
                    if let Some(bytes) = image_bytes {
                        if !ns_data_cls.is_null() {
                            let sel_data_with_bytes =
                                sel_registerName(c"dataWithBytes:length:".as_ptr());
                            let raw_ns_data = msg_bytes_len(
                                ns_data_cls,
                                sel_data_with_bytes,
                                bytes.as_ptr(),
                                bytes.len(),
                            );
                            let mut png_ns_data = if is_png {
                                raw_ns_data
                            } else {
                                std::ptr::null_mut()
                            };
                            if png_ns_data.is_null() && !raw_ns_data.is_null() && !rep_cls.is_null() {
                                let rep = msg1(
                                    rep_cls,
                                    sel_registerName(c"imageRepWithData:".as_ptr()),
                                    raw_ns_data,
                                );
                                if !rep.is_null() {
                                    // NSBitmapImageFileTypePNG == 4
                                    png_ns_data = msg_rep(
                                        rep,
                                        sel_registerName(
                                            c"representationUsingType:properties:".as_ptr(),
                                        ),
                                        4,
                                        std::ptr::null_mut(),
                                    );
                                }
                            }
                            if !png_ns_data.is_null() {
                                let _ = msg0_isize(pb, sel_clear);
                                let png_type =
                                    msg_cstr(ns_string_cls, sel_utf8, c"public.png".as_ptr());
                                ok = msg2_bool(pb, sel_set_data, png_ns_data, png_type) != 0;
                            }
                        }
                    } else if !ns_array_cls.is_null() {
                        let ns_path = msg_cstr(ns_string_cls, sel_utf8, c_path.as_ptr());
                        if !ns_path.is_null() {
                            let _ = msg0_isize(pb, sel_clear);
                            let arr = msg1(
                                ns_array_cls,
                                sel_registerName(c"arrayWithObject:".as_ptr()),
                                ns_path,
                            );
                            let ftype = msg_cstr(
                                ns_string_cls,
                                sel_utf8,
                                c"NSFilenamesPboardType".as_ptr(),
                            );
                            let ttype = msg_cstr(
                                ns_string_cls,
                                sel_utf8,
                                c"public.utf8-plain-text".as_ptr(),
                            );
                            let ok_file = !arr.is_null() && msg2_bool(pb, sel_set_plist, arr, ftype) != 0;
                            let ok_str = msg2_bool(pb, sel_set_string, ns_path, ttype) != 0;
                            ok = ok_file || ok_str;
                        }
                    }
                }
            }
            objc_autoreleasePoolPop(pool);
            ok
        }
    }
    #[cfg(not(target_os = "macos"))]
    {
        let _ = (path, kind);
        false
    }
}

#[derive(Debug, Clone)]
pub enum TerminalViewEvent {
    Focused,
    RequestLinkPopover {
        work_dir: String,
        target: TerminalLinkTarget,
        anchor: Point<Pixels>,
    },
    DirectOpenLink {
        work_dir: String,
        target: TerminalLinkTarget,
        open_external: bool,
    },
    AttachmentsAdded {
        items: Vec<TerminalAttachment>,
    },
}

/// Native GPU-rendered `alacritty_terminal` view in GPUI.
///
/// Features:
/// - Zero subpixel vertical white seams (adjacent same-color cell backgrounds are merged into
///   contiguous `PaintQuad` spans with 0.5px overlap).
/// - Real macOS Chinese IME composition via `EntityInputHandler` with accurate cursor candidate-box
///   positioning (`bounds_for_range`) and inline underlined preedit preview.
/// - Pixel-smooth trackpad scrollback + Alternate Screen SGR 1006 mouse wheel forwarding.
/// - Mouse drag text selection + `⌘C`/`⌘V` clipboard (Bracketed Paste aware).
/// - Live theme hot-switching synchronized across bg/fg/cursor/selection/16-color ANSI palette.
pub struct TerminalView {
    session: Arc<TerminalSession>,
    focus_handle: FocusHandle,
    palette: ThemePalette,
    font_family: String,
    font_size: f32,
    font_weight: u16,
    line_height_ratio: f32,
    search_query: String,
    active_search_match: Option<TerminalSearchMatch>,
    detected_links: Vec<TerminalDetectedLink>,
    row_term_origins: Vec<Vec<(i32, usize)>>,
    hovered_link_id: Option<usize>,
    last_rendered_gen: u64,
    marked_text: String,
    is_selecting: bool,
    forwarding_mouse_to_pty: bool,
    pending_plain_link: Option<(usize, usize)>,
    mouse_down_cell: Option<(usize, usize)>,
    mouse_dragged: bool,
    scroll_pixel_accum: f32,
    cell_width: Pixels,
    line_height: Pixels,
    last_bounds: Option<Bounds<Pixels>>,
    cursor_grid_pos: (usize, usize),
    cols: usize,
    rows: usize,
    _poll_task: gpui::Task<()>,
}

impl EventEmitter<TerminalViewEvent> for TerminalView {}

impl TerminalView {
    pub fn new(
        session: Arc<TerminalSession>,
        palette: ThemePalette,
        cx: &mut Context<Self>,
    ) -> Self {
        let focus_handle = cx.focus_handle();
        let initial_gen = session.dirty_generation();
        let sess_for_poll = session.clone();

        // Lightweight dirty-generation poller (~60Hz, zero redraw when idle) + 110ms settled resize commit.
        let poll_task = cx.spawn(async move |this, cx| {
            let mut last_gen = initial_gen;
            loop {
                cx.background_executor()
                    .timer(Duration::from_millis(16))
                    .await;
                let _ = sess_for_poll.flush_settled_resize_if_due();
                let cur = sess_for_poll.dirty_generation();
                if cur != last_gen {
                    last_gen = cur;
                    let updated = this.update(cx, |view, cx| {
                        view.last_rendered_gen = cur;
                        cx.notify();
                    });
                    if updated.is_err() {
                        break;
                    }
                }
            }
        });

        Self {
            session,
            focus_handle,
            palette,
            font_family: "JetBrains Mono".to_string(),
            font_size: DEFAULT_TERM_FONT_SIZE,
            font_weight: DEFAULT_TERM_FONT_WEIGHT,
            line_height_ratio: DEFAULT_TERM_LINE_HEIGHT,
            search_query: String::new(),
            active_search_match: None,
            detected_links: Vec::new(),
            row_term_origins: Vec::new(),
            hovered_link_id: None,
            last_rendered_gen: initial_gen,
            marked_text: String::new(),
            is_selecting: false,
            forwarding_mouse_to_pty: false,
            pending_plain_link: None,
            mouse_down_cell: None,
            mouse_dragged: false,
            scroll_pixel_accum: 0.0,
            cell_width: px(8.4),
            line_height: px(compute_term_line_height(
                DEFAULT_TERM_FONT_SIZE,
                DEFAULT_TERM_LINE_HEIGHT,
            )),
            last_bounds: None,
            cursor_grid_pos: (0, 0),
            cols: 100,
            rows: 30,
            _poll_task: poll_task,
        }
    }

    pub fn session(&self) -> &Arc<TerminalSession> {
        &self.session
    }

    pub fn set_palette(&mut self, palette: ThemePalette, cx: &mut Context<Self>) {
        self.palette = palette;
        cx.notify();
    }

    pub fn set_font_config(
        &mut self,
        family: String,
        size: f32,
        weight: u16,
        line_height_ratio: f32,
        cx: &mut Context<Self>,
    ) {
        let clamped = size.clamp(10.0, 24.0);
        let fam = if family.trim().is_empty() {
            "SF Mono".to_string()
        } else {
            family.trim().to_string()
        };
        let norm_weight = match weight {
            w if w < 450 => 400,
            w if w >= 550 => 600,
            _ => 500,
        };
        let norm_lh = line_height_ratio.clamp(1.10, 1.60);
        if self.font_family != fam
            || (self.font_size - clamped).abs() > 0.01
            || self.font_weight != norm_weight
            || (self.line_height_ratio - norm_lh).abs() > 0.005
        {
            self.font_family = fam;
            self.font_size = clamped;
            self.font_weight = norm_weight;
            self.line_height_ratio = norm_lh;
            self.line_height = px(compute_term_line_height(clamped, norm_lh));
            cx.notify();
        }
    }

    pub fn set_search_highlight(
        &mut self,
        query: String,
        active: Option<TerminalSearchMatch>,
        cx: &mut Context<Self>,
    ) {
        if self.search_query != query || self.active_search_match != active {
            self.search_query = query;
            self.active_search_match = active;
            cx.notify();
        }
    }

    #[allow(dead_code)]
    pub fn focus(&self, window: &mut Window, cx: &mut App) {
        window.focus(&self.focus_handle, cx);
    }

    fn grid_coords_from_point(&self, pos: Point<Pixels>) -> (usize, usize, Side) {
        let Some(bounds) = self.last_bounds else {
            return (0, 0, Side::Left);
        };
        let cw = f32::from(self.cell_width).max(4.0);
        let lh = f32::from(self.line_height).max(10.0);
        let rel_x = (f32::from(pos.x - bounds.origin.x) - TERM_PADDING_X).max(0.0);
        let rel_y = (f32::from(pos.y - bounds.origin.y) - TERM_PADDING_Y).max(0.0);
        let col = ((rel_x / cw) as usize).min(self.cols.saturating_sub(1));
        let row = ((rel_y / lh) as usize).min(self.rows.saturating_sub(1));
        let frac = (rel_x / cw) - (col as f32);
        let side = if frac >= 0.5 { Side::Right } else { Side::Left };
        (col, row, side)
    }

    fn link_at_cell(&self, col: usize, row: usize) -> Option<&TerminalDetectedLink> {
        self.detected_links.iter().find(|link| {
            link.segments
                .iter()
                .any(|seg| seg.display_row == row && col >= seg.col_start && col < seg.col_end)
        })
    }

    fn resolve_term_point(&self, col: usize, row: usize) -> Option<(i32, usize)> {
        let row_map = self.row_term_origins.get(row)?;
        if row_map.is_empty() {
            return None;
        }
        if let Some(&origin) = row_map.get(col) {
            return Some(origin);
        }
        row_map.last().map(|&(ln, tc)| (ln, tc.saturating_add(1)))
    }

    fn on_mouse_down(
        &mut self,
        event: &MouseDownEvent,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        window.focus(&self.focus_handle, cx);
        self.session.notify_client_focused();
        cx.emit(TerminalViewEvent::Focused);
        let (col, row, side) = self.grid_coords_from_point(event.position);
        self.forwarding_mouse_to_pty = false;
        self.pending_plain_link = None;

        if event.modifiers.platform {
            if let Some(link) = self.link_at_cell(col, row).cloned() {
                cx.emit(TerminalViewEvent::DirectOpenLink {
                    work_dir: self.session.work_dir.clone(),
                    target: link.target,
                    open_external: event.modifiers.shift,
                });
                cx.stop_propagation();
                return;
            }
        }

        let hit_link = self.link_at_cell(col, row).is_some();
        if !hit_link
            && !event.modifiers.shift
            && !event.modifiers.platform
            && self.session.should_forward_mouse()
        {
            self.forwarding_mouse_to_pty = true;
            self.is_selecting = false;
            self.mouse_down_cell = Some((col, row));
            self.mouse_dragged = false;
            self.session.clear_selection();
            self.session.send_mouse_sgr(0, col, row, true, false);
            cx.notify();
            return;
        }

        if hit_link && !event.modifiers.shift && !event.modifiers.platform {
            self.pending_plain_link = Some((col, row));
        }

        self.is_selecting = true;
        self.mouse_down_cell = Some((col, row));
        self.mouse_dragged = false;
        if let Some((t_line, t_col)) = self.resolve_term_point(col, row) {
            self.session
                .start_selection_at_term_point(t_line, t_col, side);
        } else {
            self.session.start_selection(col, row, side);
        }
        cx.notify();
    }

    fn on_mouse_move(
        &mut self,
        event: &MouseMoveEvent,
        _window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let (col, row, side) = self.grid_coords_from_point(event.position);
        if self.forwarding_mouse_to_pty {
            if self.mouse_down_cell != Some((col, row)) {
                self.mouse_dragged = true;
                self.session.send_mouse_sgr(32, col, row, true, true);
            }
            return;
        }
        if self.is_selecting {
            if self.mouse_down_cell != Some((col, row)) {
                self.mouse_dragged = true;
                self.pending_plain_link = None;
                if let Some((t_line, t_col)) = self.resolve_term_point(col, row) {
                    self.session
                        .update_selection_at_term_point(t_line, t_col, side);
                } else {
                    self.session.update_selection(col, row, side);
                }
                cx.notify();
            }
            return;
        }
        let next_hover = self.link_at_cell(col, row).map(|l| l.id);
        if self.hovered_link_id != next_hover {
            self.hovered_link_id = next_hover;
            cx.notify();
        }
    }

    fn on_mouse_up(
        &mut self,
        event: &MouseUpEvent,
        _window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let (col, row, _) = self.grid_coords_from_point(event.position);
        if self.forwarding_mouse_to_pty {
            self.forwarding_mouse_to_pty = false;
            self.mouse_dragged = false;
            self.mouse_down_cell = None;
            self.session.send_mouse_sgr(0, col, row, false, false);
            return;
        }

        let was_selecting = self.is_selecting;
        let was_dragged = self.mouse_dragged;
        let had_plain_link = self.pending_plain_link.take().is_some();
        self.is_selecting = false;
        self.mouse_dragged = false;
        self.mouse_down_cell = None;

        if was_selecting && !was_dragged && had_plain_link {
            if let Some(link) = self.link_at_cell(col, row).cloned() {
                self.session.clear_selection();
                cx.emit(TerminalViewEvent::RequestLinkPopover {
                    work_dir: self.session.work_dir.clone(),
                    target: link.target,
                    anchor: event.position,
                });
                cx.notify();
                cx.stop_propagation();
            }
        }
    }

    fn on_scroll_wheel(
        &mut self,
        event: &ScrollEvent,
        _window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let lh = f32::from(self.line_height).max(12.0);
        let delta_px: f32 = match event.delta {
            ScrollDelta::Lines(pt) => pt.y * lh * 2.5,
            ScrollDelta::Pixels(pt) => f32::from(pt.y),
        };
        self.scroll_pixel_accum += delta_px;
        let step_lines = (self.scroll_pixel_accum / lh).trunc() as i32;
        if step_lines != 0 {
            self.scroll_pixel_accum -= (step_lines as f32) * lh;
            let (col, row, _) = self.grid_coords_from_point(event.position);
            self.session.scroll_lines(step_lines, col, row);
            cx.notify();
        }
        cx.stop_propagation();
    }

    pub fn copy_selection_to_clipboard(&mut self, cx: &mut Context<Self>) -> bool {
        if let Some(sel) = self.session.selected_text() {
            if !sel.is_empty() {
                cx.write_to_clipboard(ClipboardItem::new_string(sel));
                self.session.clear_selection();
                cx.notify();
                return true;
            }
        }
        false
    }

    pub fn paste_from_clipboard(&mut self, cx: &mut Context<Self>) {
        // 1. Prefer copied local files from Finder / file managers (`public.file-url` / `NSFilenamesPboardType`),
        // because Finder also puts a bare filename without directory into `public.utf8-plain-text`.
        let file_paths = read_clipboard_file_paths();
        if !file_paths.is_empty() {
            let mut path_strs = Vec::new();
            let mut atts = Vec::new();
            for p in &file_paths {
                if p.exists() {
                    path_strs.push(p.to_string_lossy().to_string());
                    if let Some(att) = TerminalAttachment::from_path(p) {
                        atts.push(att);
                    }
                }
            }
            if !path_strs.is_empty() {
                self.session.paste_attachment_paths(&path_strs);
                if !atts.is_empty() {
                    cx.emit(TerminalViewEvent::AttachmentsAdded { items: atts });
                }
                cx.notify();
                return;
            }
        }

        // 2. Plain text paste (if it is itself a single existing local file/image path, attach it too).
        if let Some(text) = read_clipboard_text_robust(cx) {
            if let Some(att) = extract_pasted_attachment_path(&text) {
                self.session
                    .paste_attachment_paths(std::slice::from_ref(&att.path));
                cx.emit(TerminalViewEvent::AttachmentsAdded { items: vec![att] });
            } else {
                self.session.paste_text(&text);
            }
            cx.notify();
            return;
        }

        // 3. Raw screenshot / bitmap image on clipboard -> persist as PNG and attach cleanly.
        if let Some(saved) = try_save_clipboard_image_to_disk() {
            let path_str = saved.to_string_lossy().to_string();
            self.session
                .paste_attachment_paths(std::slice::from_ref(&path_str));
            if let Some(att) = TerminalAttachment::from_path(&saved) {
                cx.emit(TerminalViewEvent::AttachmentsAdded { items: vec![att] });
            }
            cx.notify();
        }
    }

    fn on_key_down(
        &mut self,
        event: &KeyDownEvent,
        _window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let ks = &event.keystroke;

        // If IME composition is active, let the OS IME handle Enter/Backspace/Arrows/Escape cleanly.
        if !self.marked_text.is_empty() {
            return;
        }

        // Clipboard shortcuts: Cmd+C copies selection (or does nothing if empty so Ctrl+C still works),
        // Cmd+V pastes into PTY (respecting Bracketed Paste Mode).
        if ks.modifiers.platform && !ks.modifiers.control && !ks.modifiers.alt {
            match ks.key.as_str() {
                "c" => {
                    if self.copy_selection_to_clipboard(cx) {
                        cx.stop_propagation();
                    }
                    return;
                }
                "v" => {
                    self.paste_from_clipboard(cx);
                    cx.stop_propagation();
                    return;
                }
                _ => return, // Let global shortcuts (Cmd+K, Cmd+B, Cmd+W, Cmd+1..9) bubble up!
            }
        }

        let mode = *self.session.term().lock().mode();
        if let Some(bytes) = encode_special_key(&ks.key, ks.modifiers, mode) {
            self.session.notify_client_focused();
            self.session.clear_selection();
            self.session.write_user_input(&bytes);
            cx.stop_propagation();
        }
    }
}

impl Focusable for TerminalView {
    fn focus_handle(&self, _cx: &App) -> FocusHandle {
        self.focus_handle.clone()
    }
}

/// Full macOS IME support for native Chinese / Japanese / Korean & normal text input directly into PTY.
impl EntityInputHandler for TerminalView {
    fn text_for_range(
        &mut self,
        range_utf16: Range<usize>,
        adjusted_range: &mut Option<Range<usize>>,
        _window: &mut Window,
        _cx: &mut Context<Self>,
    ) -> Option<String> {
        let len_utf16 = self.marked_text.encode_utf16().count();
        let start = range_utf16.start.min(len_utf16);
        let end = range_utf16.end.min(len_utf16).max(start);
        adjusted_range.replace(start..end);
        let utf16: Vec<u16> = self.marked_text.encode_utf16().collect();
        Some(String::from_utf16_lossy(&utf16[start..end]))
    }

    fn selected_text_range(
        &mut self,
        _ignore_disabled_input: bool,
        _window: &mut Window,
        _cx: &mut Context<Self>,
    ) -> Option<UTF16Selection> {
        let len = self.marked_text.encode_utf16().count();
        Some(UTF16Selection {
            range: len..len,
            reversed: false,
        })
    }

    fn marked_text_range(
        &self,
        _window: &mut Window,
        _cx: &mut Context<Self>,
    ) -> Option<Range<usize>> {
        if self.marked_text.is_empty() {
            None
        } else {
            Some(0..self.marked_text.encode_utf16().count())
        }
    }

    fn unmark_text(&mut self, _window: &mut Window, cx: &mut Context<Self>) {
        if !self.marked_text.is_empty() {
            self.marked_text.clear();
            crate::text_input::set_ime_composing_focus(&self.focus_handle, false, cx);
            cx.notify();
        }
    }

    fn replace_text_in_range(
        &mut self,
        _range_utf16: Option<Range<usize>>,
        text: &str,
        _window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        self.marked_text.clear();
        crate::text_input::set_ime_composing_focus(&self.focus_handle, false, cx);
        if !text.is_empty() {
            self.session.notify_client_focused();
            self.session.clear_selection();
            self.session.write_user_input(text.as_bytes());
        }
        cx.notify();
    }

    fn replace_and_mark_text_in_range(
        &mut self,
        _range_utf16: Option<Range<usize>>,
        new_text: &str,
        _new_selected_range_utf16: Option<Range<usize>>,
        _window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        self.marked_text = new_text.to_string();
        crate::text_input::set_ime_composing_focus(
            &self.focus_handle,
            !self.marked_text.is_empty(),
            cx,
        );
        cx.notify();
    }

    fn bounds_for_range(
        &mut self,
        _range_utf16: Range<usize>,
        element_bounds: Bounds<Pixels>,
        _window: &mut Window,
        _cx: &mut Context<Self>,
    ) -> Option<Bounds<Pixels>> {
        let (col, row) = self.cursor_grid_pos;
        let x = element_bounds.origin.x
            + px(TERM_PADDING_X)
            + px(col as f32 * f32::from(self.cell_width));
        let y = element_bounds.origin.y
            + px(TERM_PADDING_Y)
            + px(row as f32 * f32::from(self.line_height));
        Some(Bounds::new(
            point(x, y),
            size(self.cell_width, self.line_height),
        ))
    }

    fn character_index_for_point(
        &mut self,
        _point: Point<Pixels>,
        _window: &mut Window,
        _cx: &mut Context<Self>,
    ) -> Option<usize> {
        Some(self.marked_text.encode_utf16().count())
    }
}

fn resolve_ansi_color(
    color: AnsiColor,
    palette: &ThemePalette,
    is_fg: bool,
    dim: bool,
) -> Hsla {
    let base = match color {
        AnsiColor::Spec(rgb) => Rgba {
            r: rgb.r as f32 / 255.0,
            g: rgb.g as f32 / 255.0,
            b: rgb.b as f32 / 255.0,
            a: 1.0,
        }
        .into(),
        AnsiColor::Indexed(idx) => palette.ansi_256_color(idx),
        AnsiColor::Named(named) => match named {
            NamedColor::Black => palette.ansi[0],
            NamedColor::Red => palette.ansi[1],
            NamedColor::Green => palette.ansi[2],
            NamedColor::Yellow => palette.ansi[3],
            NamedColor::Blue => palette.ansi[4],
            NamedColor::Magenta => palette.ansi[5],
            NamedColor::Cyan => palette.ansi[6],
            NamedColor::White => palette.ansi[7],
            NamedColor::BrightBlack => palette.ansi[8],
            NamedColor::BrightRed => palette.ansi[9],
            NamedColor::BrightGreen => palette.ansi[10],
            NamedColor::BrightYellow => palette.ansi[11],
            NamedColor::BrightBlue => palette.ansi[12],
            NamedColor::BrightMagenta => palette.ansi[13],
            NamedColor::BrightCyan => palette.ansi[14],
            NamedColor::BrightWhite => palette.ansi[15],
            NamedColor::Foreground | NamedColor::BrightForeground => palette.term_fg,
            NamedColor::DimForeground => ThemePalette::dim_color(palette.term_fg),
            NamedColor::Background => palette.term_bg,
            NamedColor::Cursor => palette.term_cursor,
            NamedColor::DimBlack => ThemePalette::dim_color(palette.ansi[0]),
            NamedColor::DimRed => ThemePalette::dim_color(palette.ansi[1]),
            NamedColor::DimGreen => ThemePalette::dim_color(palette.ansi[2]),
            NamedColor::DimYellow => ThemePalette::dim_color(palette.ansi[3]),
            NamedColor::DimBlue => ThemePalette::dim_color(palette.ansi[4]),
            NamedColor::DimMagenta => ThemePalette::dim_color(palette.ansi[5]),
            NamedColor::DimCyan => ThemePalette::dim_color(palette.ansi[6]),
            NamedColor::DimWhite => ThemePalette::dim_color(palette.ansi[7]),
        },
    };
    if is_fg && dim {
        ThemePalette::dim_color(base)
    } else {
        base
    }
}

fn compute_term_line_height(font_size: f32, ratio: f32) -> f32 {
    (font_size * ratio.clamp(1.10, 1.60) * 1.15)
        .round()
        .max(font_size + 4.0)
}

pub fn shell_escape_path_for_terminal(path: &str) -> String {
    if path.bytes().all(|b| {
        b.is_ascii_alphanumeric() || matches!(b, b'/' | b'.' | b'_' | b'-' | b'@' | b':' | b'~')
    }) {
        path.to_string()
    } else {
        format!("'{}'", path.replace('\'', "'\\''"))
    }
}

pub fn extract_pasted_attachment_path(text: &str) -> Option<TerminalAttachment> {
    let trimmed = text.trim().trim_matches('"').trim_matches('\'').trim();
    if trimmed.is_empty() || trimmed.contains('\n') || trimmed.contains('\r') {
        return None;
    }
    let unescaped = trimmed.replace("\\ ", " ");
    let expanded = if let Some(rest) = unescaped.strip_prefix("~/") {
        let home = std::env::var("HOME").ok()?;
        format!("{}/{rest}", home.trim_end_matches('/'))
    } else {
        unescaped
    };
    let path = std::path::Path::new(&expanded);
    if !path.is_absolute() {
        return None;
    }
    TerminalAttachment::from_path(path)
}

/// Reads copied local file paths from the macOS system clipboard (`NSFilenamesPboardType` or
/// `public.file-url` pasteboard items) so Cmd+C on files in Finder pastes real paths.
pub fn read_clipboard_file_paths() -> Vec<std::path::PathBuf> {
    #[cfg(target_os = "macos")]
    {
        use std::ffi::{CStr, c_char, c_void};

        unsafe extern "C" {
            fn objc_getClass(name: *const c_char) -> *mut c_void;
            fn sel_registerName(name: *const c_char) -> *mut c_void;
            fn objc_msgSend();
            fn objc_autoreleasePoolPush() -> *mut c_void;
            fn objc_autoreleasePoolPop(pool: *mut c_void);
        }

        unsafe {
            let pool = objc_autoreleasePoolPush();
            let msg0: unsafe extern "C" fn(*mut c_void, *mut c_void) -> *mut c_void =
                std::mem::transmute(objc_msgSend as *const ());
            let msg1: unsafe extern "C" fn(*mut c_void, *mut c_void, *mut c_void) -> *mut c_void =
                std::mem::transmute(objc_msgSend as *const ());
            let msg_idx: unsafe extern "C" fn(*mut c_void, *mut c_void, usize) -> *mut c_void =
                std::mem::transmute(objc_msgSend as *const ());
            let msg_count: unsafe extern "C" fn(*mut c_void, *mut c_void) -> usize =
                std::mem::transmute(objc_msgSend as *const ());
            let msg_cstr: unsafe extern "C" fn(
                *mut c_void,
                *mut c_void,
                *const c_char,
            ) -> *mut c_void = std::mem::transmute(objc_msgSend as *const ());
            let msg_utf8: unsafe extern "C" fn(*mut c_void, *mut c_void) -> *const c_char =
                std::mem::transmute(objc_msgSend as *const ());
            let msg_is_kind: unsafe extern "C" fn(*mut c_void, *mut c_void, *mut c_void) -> bool =
                std::mem::transmute(objc_msgSend as *const ());

            let ns_string_cls = objc_getClass(c"NSString".as_ptr());
            let ns_array_cls = objc_getClass(c"NSArray".as_ptr());
            let ns_url_cls = objc_getClass(c"NSURL".as_ptr());
            let pb_cls = objc_getClass(c"NSPasteboard".as_ptr());
            let mut out = Vec::new();

            if !ns_string_cls.is_null() && !pb_cls.is_null() {
                let sel_utf8 = sel_registerName(c"stringWithUTF8String:".as_ptr());
                let sel_general = sel_registerName(c"generalPasteboard".as_ptr());
                let sel_plist = sel_registerName(c"propertyListForType:".as_ptr());
                let sel_count = sel_registerName(c"count".as_ptr());
                let sel_obj_at = sel_registerName(c"objectAtIndex:".as_ptr());
                let sel_utf8_ptr = sel_registerName(c"UTF8String".as_ptr());
                let sel_is_kind = sel_registerName(c"isKindOfClass:".as_ptr());
                let pb = msg0(pb_cls, sel_general);

                if !pb.is_null() {
                    // 1. Legacy/Finder NSFilenamesPboardType array of POSIX paths.
                    if !ns_array_cls.is_null() {
                        let filenames_type =
                            msg_cstr(ns_string_cls, sel_utf8, c"NSFilenamesPboardType".as_ptr());
                        let arr = msg1(pb, sel_plist, filenames_type);
                        if !arr.is_null() && msg_is_kind(arr, sel_is_kind, ns_array_cls) {
                            let n = msg_count(arr, sel_count).min(32);
                            for idx in 0..n {
                                let item = msg_idx(arr, sel_obj_at, idx);
                                if !item.is_null() && msg_is_kind(item, sel_is_kind, ns_string_cls)
                                {
                                    let ptr = msg_utf8(item, sel_utf8_ptr);
                                    if !ptr.is_null() {
                                        let s = CStr::from_ptr(ptr).to_string_lossy().into_owned();
                                        let p = std::path::PathBuf::from(&s);
                                        if p.exists() && !out.contains(&p) {
                                            out.push(p);
                                        }
                                    }
                                }
                            }
                        }
                    }

                    // 2. Modern `public.file-url` pasteboard items.
                    if out.is_empty() && !ns_url_cls.is_null() {
                        let sel_items = sel_registerName(c"pasteboardItems".as_ptr());
                        let sel_str_for_type = sel_registerName(c"stringForType:".as_ptr());
                        let sel_url_with_str = sel_registerName(c"URLWithString:".as_ptr());
                        let sel_path = sel_registerName(c"path".as_ptr());
                        let items = msg0(pb, sel_items);
                        if !items.is_null() {
                            let furl_type =
                                msg_cstr(ns_string_cls, sel_utf8, c"public.file-url".as_ptr());
                            let n = msg_count(items, sel_count).min(32);
                            for idx in 0..n {
                                let item = msg_idx(items, sel_obj_at, idx);
                                if item.is_null() {
                                    continue;
                                }
                                let url_str = msg1(item, sel_str_for_type, furl_type);
                                if url_str.is_null() {
                                    continue;
                                }
                                let ns_url = msg1(ns_url_cls, sel_url_with_str, url_str);
                                if ns_url.is_null() {
                                    continue;
                                }
                                let ns_path = msg0(ns_url, sel_path);
                                if !ns_path.is_null() {
                                    let ptr = msg_utf8(ns_path, sel_utf8_ptr);
                                    if !ptr.is_null() {
                                        let s = CStr::from_ptr(ptr).to_string_lossy().into_owned();
                                        let p = std::path::PathBuf::from(&s);
                                        if p.exists() && !out.contains(&p) {
                                            out.push(p);
                                        }
                                    }
                                }
                            }
                        }
                    }
                }
            }
            objc_autoreleasePoolPop(pool);
            out
        }
    }
    #[cfg(not(target_os = "macos"))]
    {
        Vec::new()
    }
}

/// Reads text from clipboard robustly: first via GPUI's `read_from_clipboard()`, then falling
/// back on macOS to native `NSPasteboard.stringForType:` (letting AppKit coerce legacy / rich
/// text pasteboard representations into UTF-8 automatically).
pub fn read_clipboard_text_robust(cx: &App) -> Option<String> {
    if let Some(text) = cx
        .read_from_clipboard()
        .and_then(|item| item.text())
        .filter(|t| !t.is_empty())
    {
        return Some(text);
    }

    #[cfg(target_os = "macos")]
    {
        use std::ffi::{CStr, c_char, c_void};

        unsafe extern "C" {
            fn objc_getClass(name: *const c_char) -> *mut c_void;
            fn sel_registerName(name: *const c_char) -> *mut c_void;
            fn objc_msgSend();
            fn objc_autoreleasePoolPush() -> *mut c_void;
            fn objc_autoreleasePoolPop(pool: *mut c_void);
        }

        let coerced: Option<String> = unsafe {
            let pool = objc_autoreleasePoolPush();
            let msg0: unsafe extern "C" fn(*mut c_void, *mut c_void) -> *mut c_void =
                std::mem::transmute(objc_msgSend as *const ());
            let msg1: unsafe extern "C" fn(*mut c_void, *mut c_void, *mut c_void) -> *mut c_void =
                std::mem::transmute(objc_msgSend as *const ());
            let msg_cstr: unsafe extern "C" fn(
                *mut c_void,
                *mut c_void,
                *const c_char,
            ) -> *mut c_void = std::mem::transmute(objc_msgSend as *const ());
            let msg_utf8: unsafe extern "C" fn(*mut c_void, *mut c_void) -> *const c_char =
                std::mem::transmute(objc_msgSend as *const ());

            let ns_string_cls = objc_getClass(c"NSString".as_ptr());
            let pb_cls = objc_getClass(c"NSPasteboard".as_ptr());
            let mut result = None;

            if !ns_string_cls.is_null() && !pb_cls.is_null() {
                let sel_utf8 = sel_registerName(c"stringWithUTF8String:".as_ptr());
                let sel_general = sel_registerName(c"generalPasteboard".as_ptr());
                let sel_str_for_type = sel_registerName(c"stringForType:".as_ptr());
                let sel_utf8_ptr = sel_registerName(c"UTF8String".as_ptr());
                let pb = msg0(pb_cls, sel_general);
                if !pb.is_null() {
                    for ptype in [c"public.utf8-plain-text", c"NSStringPboardType"] {
                        let ns_type = msg_cstr(ns_string_cls, sel_utf8, ptype.as_ptr());
                        let ns_str = msg1(pb, sel_str_for_type, ns_type);
                        if !ns_str.is_null() {
                            let ptr = msg_utf8(ns_str, sel_utf8_ptr);
                            if !ptr.is_null() {
                                let s = CStr::from_ptr(ptr).to_string_lossy().into_owned();
                                if !s.is_empty() {
                                    result = Some(s);
                                    break;
                                }
                            }
                        }
                    }
                }
            }
            objc_autoreleasePoolPop(pool);
            result
        };
        if coerced.is_some() {
            return coerced;
        }
    }

    None
}

/// Reads an image (PNG or TIFF converted to PNG) from the macOS system clipboard (`NSPasteboard`)
/// and persists it under `~/.hive/pasted-images/` so CLI agents can reference it by file path.
pub fn try_save_clipboard_image_to_disk() -> Option<std::path::PathBuf> {
    #[cfg(target_os = "macos")]
    {
        use std::ffi::{c_char, c_void};

        unsafe extern "C" {
            fn objc_getClass(name: *const c_char) -> *mut c_void;
            fn sel_registerName(name: *const c_char) -> *mut c_void;
            fn objc_msgSend();
            fn objc_autoreleasePoolPush() -> *mut c_void;
            fn objc_autoreleasePoolPop(pool: *mut c_void);
        }

        let png_bytes: Option<Vec<u8>> = unsafe {
            let pool = objc_autoreleasePoolPush();
            let msg0: unsafe extern "C" fn(*mut c_void, *mut c_void) -> *mut c_void =
                std::mem::transmute(objc_msgSend as *const ());
            let msg1: unsafe extern "C" fn(*mut c_void, *mut c_void, *mut c_void) -> *mut c_void =
                std::mem::transmute(objc_msgSend as *const ());
            let msg_cstr: unsafe extern "C" fn(
                *mut c_void,
                *mut c_void,
                *const c_char,
            ) -> *mut c_void = std::mem::transmute(objc_msgSend as *const ());
            let msg_len: unsafe extern "C" fn(*mut c_void, *mut c_void) -> usize =
                std::mem::transmute(objc_msgSend as *const ());
            let msg_rep: unsafe extern "C" fn(
                *mut c_void,
                *mut c_void,
                usize,
                *mut c_void,
            ) -> *mut c_void = std::mem::transmute(objc_msgSend as *const ());

            let ns_string_cls = objc_getClass(c"NSString".as_ptr());
            let pb_cls = objc_getClass(c"NSPasteboard".as_ptr());
            let rep_cls = objc_getClass(c"NSBitmapImageRep".as_ptr());
            let mut result: Option<Vec<u8>> = None;

            if !ns_string_cls.is_null() && !pb_cls.is_null() {
                let sel_utf8 = sel_registerName(c"stringWithUTF8String:".as_ptr());
                let sel_general = sel_registerName(c"generalPasteboard".as_ptr());
                let sel_data_for_type = sel_registerName(c"dataForType:".as_ptr());
                let pb = msg0(pb_cls, sel_general);
                if !pb.is_null() {
                    let png_type = msg_cstr(ns_string_cls, sel_utf8, c"public.png".as_ptr());
                    let mut ns_data = msg1(pb, sel_data_for_type, png_type);
                    if ns_data.is_null() && !rep_cls.is_null() {
                        let tiff_type = msg_cstr(ns_string_cls, sel_utf8, c"public.tiff".as_ptr());
                        let tiff_data = msg1(pb, sel_data_for_type, tiff_type);
                        if !tiff_data.is_null() {
                            let sel_rep_with_data = sel_registerName(c"imageRepWithData:".as_ptr());
                            let rep = msg1(rep_cls, sel_rep_with_data, tiff_data);
                            if !rep.is_null() {
                                // NSBitmapImageFileTypePNG == 4
                                let sel_repr =
                                    sel_registerName(c"representationUsingType:properties:".as_ptr());
                                ns_data = msg_rep(rep, sel_repr, 4, std::ptr::null_mut());
                            }
                        }
                    }
                    if !ns_data.is_null() {
                        let len = msg_len(ns_data, sel_registerName(c"length".as_ptr()));
                        let ptr = msg0(ns_data, sel_registerName(c"bytes".as_ptr())) as *const u8;
                        if len > 0 && len <= 40 * 1024 * 1024 && !ptr.is_null() {
                            result = Some(std::slice::from_raw_parts(ptr, len).to_vec());
                        }
                    }
                }
            }
            objc_autoreleasePoolPop(pool);
            result
        };

        let bytes = png_bytes?;
        let home = std::env::var("HOME").ok()?;
        let dir = std::path::PathBuf::from(home)
            .join(".hive")
            .join("pasted-images");
        std::fs::create_dir_all(&dir).ok()?;
        let ts_ms = chrono::Utc::now().timestamp_millis();
        static PASTE_SEQ: std::sync::atomic::AtomicU64 = std::sync::atomic::AtomicU64::new(1);
        let seq = PASTE_SEQ.fetch_add(1, std::sync::atomic::Ordering::Relaxed);
        let dest = dir.join(format!("paste_{ts_ms}_{seq}.png"));
        std::fs::write(&dest, bytes).ok()?;
        Some(dest)
    }
    #[cfg(not(target_os = "macos"))]
    {
        None
    }
}

fn resolve_term_font_weight(weight: u16) -> FontWeight {
    match weight {
        w if w < 450 => FontWeight::NORMAL,
        w if w >= 550 => FontWeight::SEMIBOLD,
        _ => FontWeight::MEDIUM,
    }
}

fn terminal_font(family: &str, weight: FontWeight, style: FontStyle) -> Font {
    Font {
        family: SharedString::from(family.to_string()),
        features: Default::default(),
        fallbacks: Some(gpui::FontFallbacks::from_fonts(vec![
            "Menlo".to_string(),
            "PingFang SC".to_string(),
            "Hiragino Sans GB".to_string(),
            "Apple Symbols".to_string(),
            "Apple Color Emoji".to_string(),
        ])),
        weight,
        style,
    }
}

/// True Monospace Metric Guard:
/// Verifies that the requested font resolves to a real fixed-pitch typeface on this OS by
/// comparing 8x `'M'` vs 8x `'i'` shaped advances. If the requested family is missing or private
/// (e.g. `"SF Mono"` which CoreText silently maps to proportional `Helvetica`) or proportional,
/// automatically falls back to guaranteed built-in monospace families (`Menlo` -> `Monaco` -> `Courier New`).
fn resolve_verified_monospace_font(
    window: &mut Window,
    requested_family: &str,
    font_size: Pixels,
    weight: FontWeight,
    color: Hsla,
) -> (String, Font, f32) {
    let mut candidates: Vec<&str> = Vec::with_capacity(4);
    let trimmed = requested_family.trim();
    if !trimmed.is_empty() {
        candidates.push(trimmed);
    }
    for fb in ["JetBrains Mono", "Menlo", "Monaco", "Courier New"] {
        if !candidates.iter().any(|c| c.eq_ignore_ascii_case(fb)) {
            candidates.push(fb);
        }
    }

    for fam in candidates {
        let font = terminal_font(fam, weight, FontStyle::Normal);
        let run_m = [TextRun {
            len: 8,
            font: font.clone(),
            color,
            background_color: None,
            underline: None,
            strikethrough: None,
        }];
        let run_i = [TextRun {
            len: 8,
            font: font.clone(),
            color,
            background_color: None,
            underline: None,
            strikethrough: None,
        }];
        let w_m = f32::from(
            window
                .text_system()
                .shape_line(SharedString::from("MMMMMMMM"), font_size, &run_m, None)
                .width,
        );
        let w_i = f32::from(
            window
                .text_system()
                .shape_line(SharedString::from("iiiiiiii"), font_size, &run_i, None)
                .width,
        );
        if w_m > 0.0 && (w_m - w_i).abs() <= 0.5 {
            return (fam.to_string(), font, (w_m / 8.0).max(6.0));
        }
    }

    let fallback = terminal_font("Menlo", weight, FontStyle::Normal);
    let run = [TextRun {
        len: 8,
        font: fallback.clone(),
        color,
        background_color: None,
        underline: None,
        strikethrough: None,
    }];
    let w = f32::from(
        window
            .text_system()
            .shape_line(SharedString::from("MMMMMMMM"), font_size, &run, None)
            .width,
    );
    ("Menlo".to_string(), fallback, (w / 8.0).max(6.0))
}

struct TerminalCanvasElement {
    view: Entity<TerminalView>,
}

struct PaintedSegment {
    x: Pixels,
    y: Pixels,
    shaped: ShapedLine,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum SegmentKind {
    AsciiNarrow,
    WideChar,
    UnicodeNarrow,
}

#[derive(Debug, Clone)]
struct RawTermSegment {
    start_col: usize,
    next_col: usize,
    kind: SegmentKind,
    text: String,
    runs: Vec<TextRun>,
}

fn is_default_terminal_text_fg(color: Hsla, palette: &ThemePalette) -> bool {
    color == palette.term_fg
        || color == palette.ansi[7]
        || color == palette.ansi[15]
        || color == ThemePalette::dim_color(palette.term_fg)
}

/// Applies Ghostty-style link text highlighting to detected terminal links:
/// - Unhovered links recolor plain default-foreground cells to `palette.info` while preserving
///   explicit semantic ANSI syntax colors (e.g. green/yellow/red).
/// - Hovered links highlight all covered runs in `palette.accent`.
fn apply_detected_link_text_colors(
    row_raw_segments: &mut [Vec<RawTermSegment>],
    detected_links: &[TerminalDetectedLink],
    hovered_link_id: Option<usize>,
    palette: &ThemePalette,
) {
    for link in detected_links {
        let is_hovered = hovered_link_id == Some(link.id);
        let link_fg = if is_hovered {
            palette.accent
        } else {
            palette.info
        };
        for lseg in &link.segments {
            let Some(row_segs) = row_raw_segments.get_mut(lseg.display_row) else {
                continue;
            };
            if lseg.col_end <= lseg.col_start {
                continue;
            }
            for raw_seg in row_segs.iter_mut() {
                let ov_start = raw_seg.start_col.max(lseg.col_start);
                let ov_end = raw_seg.next_col.min(lseg.col_end);
                if ov_end <= ov_start {
                    continue;
                }
                match raw_seg.kind {
                    SegmentKind::WideChar | SegmentKind::UnicodeNarrow => {
                        for run in &mut raw_seg.runs {
                            if is_hovered || is_default_terminal_text_fg(run.color, palette) {
                                run.color = link_fg;
                            }
                        }
                    }
                    SegmentKind::AsciiNarrow => {
                        let rel_start = (ov_start - raw_seg.start_col).min(raw_seg.text.len());
                        let rel_end = (ov_end - raw_seg.start_col).min(raw_seg.text.len());
                        if rel_end <= rel_start {
                            continue;
                        }
                        let mut next_runs: Vec<TextRun> =
                            Vec::with_capacity(raw_seg.runs.len() + 2);
                        let mut cursor = 0usize;
                        for run in raw_seg.runs.drain(..) {
                            let r_start = cursor;
                            let r_end = cursor + run.len;
                            cursor = r_end;
                            if r_end <= rel_start || r_start >= rel_end {
                                next_runs.push(run);
                                continue;
                            }
                            if r_start < rel_start {
                                let mut left = run.clone();
                                left.len = rel_start - r_start;
                                next_runs.push(left);
                            }
                            let mid_start = r_start.max(rel_start);
                            let mid_end = r_end.min(rel_end);
                            if mid_end > mid_start {
                                let mut mid = run.clone();
                                mid.len = mid_end - mid_start;
                                if is_hovered || is_default_terminal_text_fg(mid.color, palette) {
                                    mid.color = link_fg;
                                }
                                next_runs.push(mid);
                            }
                            if r_end > rel_end {
                                let mut right = run;
                                right.len = r_end - rel_end;
                                next_runs.push(right);
                            }
                        }
                        raw_seg.runs = next_runs;
                    }
                }
            }
        }
    }
}

fn is_box_drawing_char(ch: char) -> bool {
    ('\u{2500}'..='\u{259F}').contains(&ch)
}

fn flush_active_ascii(active: &mut Option<RawTermSegment>, out: &mut Vec<RawTermSegment>) {
    if let Some(seg) = active.take() {
        if !seg.text.is_empty() && !seg.runs.is_empty() {
            out.push(seg);
        }
    }
}

/// Pushes a single terminal cell into column-exact segments so:
/// - 1-cell ASCII runs batch together with exact `cell_width` spacing,
/// - 2-cell CJK/Emoji `WIDE_CHAR` glyphs shape independently and center inside `2 * cell_width`,
/// - 1-cell non-ASCII symbols shape independently at exact `col * cell_width` (avoiding fallback width drift).
#[allow(clippy::too_many_arguments)]
fn push_cell_to_segments(
    col: usize,
    ch: char,
    zerowidth: Option<&[char]>,
    is_wide: bool,
    run_template: TextRun,
    active_ascii: &mut Option<RawTermSegment>,
    out: &mut Vec<RawTermSegment>,
) {
    let has_decor = run_template.underline.is_some() || run_template.strikethrough.is_some();
    if ch == ' ' && !is_wide && zerowidth.is_none() && !has_decor {
        flush_active_ascii(active_ascii, out);
        return;
    }

    if is_wide || !ch.is_ascii() || zerowidth.is_some() {
        flush_active_ascii(active_ascii, out);
        let mut s = String::with_capacity(8);
        s.push(ch);
        if let Some(zw) = zerowidth {
            for &zc in zw {
                s.push(zc);
            }
        }
        let mut single_run = run_template;
        single_run.len = s.len();
        out.push(RawTermSegment {
            start_col: col,
            next_col: col + if is_wide { 2 } else { 1 },
            kind: if is_wide {
                SegmentKind::WideChar
            } else {
                SegmentKind::UnicodeNarrow
            },
            text: s,
            runs: vec![single_run],
        });
        return;
    }

    let byte_len = ch.len_utf8();
    if let Some(seg) = active_ascii.as_mut() {
        if seg.next_col == col {
            seg.text.push(ch);
            seg.next_col = col + 1;
            if let Some(prev) = seg.runs.last_mut() {
                if prev.color == run_template.color
                    && prev.font.weight == run_template.font.weight
                    && prev.font.style == run_template.font.style
                    && prev.underline == run_template.underline
                    && prev.strikethrough == run_template.strikethrough
                {
                    prev.len += byte_len;
                    return;
                }
            }
            let mut next_run = run_template;
            next_run.len = byte_len;
            seg.runs.push(next_run);
            return;
        }
    }

    flush_active_ascii(active_ascii, out);
    let mut first_run = run_template;
    first_run.len = byte_len;
    *active_ascii = Some(RawTermSegment {
        start_col: col,
        next_col: col + 1,
        kind: SegmentKind::AsciiNarrow,
        text: ch.to_string(),
        runs: vec![first_run],
    });
}

#[derive(Debug, Clone)]
struct SourceTermCell {
    ch: char,
    zerowidth: Option<Vec<char>>,
    width: u8,
    fg: Hsla,
    bg: Hsla,
    flags: CellFlags,
    hyperlink_uri: Option<String>,
    is_selected: bool,
    term_line: i32,
    term_col: usize,
}

#[derive(Debug, Clone, Default)]
struct ProjectedDisplayRow {
    cells: Vec<(usize, SourceTermCell)>,
    origins: Vec<(i32, usize)>,
    wrapped_to_next: bool,
}

#[derive(Debug)]
struct ProjectedViewport {
    rows: Vec<ProjectedDisplayRow>,
    cursor_pos: (usize, usize),
    cursor_shape: CursorShape,
    display_offset: usize,
}

fn is_horizontal_rule_char(ch: char) -> bool {
    matches!(ch, '─' | '━' | '═' | '╌' | '┄' | '-')
}

/// Reflows one logical line extracted from the underlying VTE grid (`term_cols`) onto Desktop's
/// current viewport width (`view_cols`) at constant native font size:
/// - Full-width horizontal divider lines (`───...───`) adapt cleanly into a single `view_cols` row.
/// - Text, code, and prompts wrap cleanly respecting 2-column CJK wide characters (zero split/overlap).
/// - Maps cursor `(term_line, term_col)` onto its exact reflowed `(row_offset, display_col)`.
fn reflow_logical_line_to_rows(
    cells: &[SourceTermCell],
    term_cols: usize,
    view_cols: usize,
    is_single_phys_line: bool,
    cursor_in_line: Option<(i32, usize)>,
    fallback_term_line: i32,
    term_bg: Hsla,
) -> (Vec<ProjectedDisplayRow>, Option<(usize, usize)>) {
    let view_cols = view_cols.max(1);

    let last_non_empty = cells.iter().rposition(|c| {
        (c.ch != ' ' && c.ch != '\0')
            || c.bg != term_bg
            || c.is_selected
            || c.flags.intersects(CellFlags::ALL_UNDERLINES | CellFlags::STRIKEOUT)
    });

    // Semantic full-width horizontal divider: project as a single `view_cols` rule row so narrow
    // Desktop panels never wrap orphan dashes and fullscreen Desktop stretches cleanly edge-to-edge.
    if is_single_phys_line && cursor_in_line.is_none() {
        if let Some(last_idx) = last_non_empty {
            let slice = &cells[..=last_idx];
            let first = &slice[0];
            let min_rule_len = term_cols.saturating_sub(2).max(20);
            if slice.len() >= min_rule_len
                && first.width == 1
                && !first.is_selected
                && first.bg == term_bg
                && is_horizontal_rule_char(first.ch)
                && slice.iter().all(|c| {
                    c.ch == first.ch
                        && c.width == 1
                        && c.fg == first.fg
                        && c.bg == first.bg
                        && !c.is_selected
                })
            {
                let mut rule_row = ProjectedDisplayRow {
                    cells: Vec::with_capacity(view_cols),
                    origins: Vec::with_capacity(view_cols),
                    wrapped_to_next: false,
                };
                let max_tcol = term_cols.saturating_sub(1);
                for dc in 0..view_cols {
                    let mut c = first.clone();
                    c.term_line = fallback_term_line;
                    c.term_col = dc.min(max_tcol);
                    rule_row.cells.push((dc, c));
                    rule_row.origins.push((fallback_term_line, dc.min(max_tcol)));
                }
                return (vec![rule_row], None);
            }
        }
    }

    let cursor_keep_len = cursor_in_line
        .and_then(|(cl, cc)| {
            cells
                .iter()
                .rposition(|c| c.term_line == cl && c.term_col <= cc)
                .map(|idx| idx + 1)
        })
        .unwrap_or(0);
    let keep_len = last_non_empty
        .map(|idx| idx + 1)
        .unwrap_or(0)
        .max(cursor_keep_len);

    if keep_len == 0 {
        if let Some((cl, cc)) = cursor_in_line {
            let r_off = cc / view_cols;
            let c_off = cc % view_cols;
            let mut out = Vec::with_capacity(r_off + 1);
            for r in 0..=r_off {
                out.push(ProjectedDisplayRow {
                    cells: Vec::new(),
                    origins: vec![(cl, r * view_cols)],
                    wrapped_to_next: r < r_off,
                });
            }
            return (out, Some((r_off, c_off)));
        }
        return (
            vec![ProjectedDisplayRow {
                cells: Vec::new(),
                origins: vec![(fallback_term_line, 0)],
                wrapped_to_next: false,
            }],
            None,
        );
    }

    let mut out_rows: Vec<ProjectedDisplayRow> = Vec::new();
    let mut cur_row = ProjectedDisplayRow::default();
    let mut cur_col = 0usize;
    let mut cursor_hit: Option<(usize, usize)> = None;
    let mut last_end_col_on_cursor_line: Option<usize> = None;

    for cell in &cells[..keep_len] {
        let w = (cell.width as usize).clamp(1, 2).min(view_cols);
        if cur_col > 0 && cur_col + w > view_cols {
            cur_row.wrapped_to_next = true;
            out_rows.push(cur_row);
            cur_row = ProjectedDisplayRow::default();
            cur_col = 0;
        }
        if let Some((cl, cc)) = cursor_in_line {
            if cell.term_line == cl && cell.term_col == cc {
                cursor_hit = Some((out_rows.len(), cur_col));
            }
            if cell.term_line == cl {
                last_end_col_on_cursor_line = Some(cell.term_col + w);
            }
        }
        cur_row.cells.push((cur_col, cell.clone()));
        while cur_row.origins.len() < cur_col + w {
            cur_row.origins.push((cell.term_line, cell.term_col));
        }
        cur_col += w;
    }

    if let Some((cl, cc)) = cursor_in_line {
        if cursor_hit.is_none() {
            let base_tcol = last_end_col_on_cursor_line.unwrap_or(0);
            let extra = cc.saturating_sub(base_tcol);
            cur_col += extra;
            while cur_col >= view_cols {
                cur_row.wrapped_to_next = true;
                out_rows.push(cur_row);
                cur_row = ProjectedDisplayRow {
                    cells: Vec::new(),
                    origins: vec![(cl, cc)],
                    wrapped_to_next: false,
                };
                cur_col -= view_cols;
            }
            cursor_hit = Some((out_rows.len(), cur_col));
        }
    }

    if cur_row.origins.is_empty() {
        cur_row.origins.push((fallback_term_line, 0));
    }
    out_rows.push(cur_row);
    (out_rows, cursor_hit)
}

fn project_term_grid_to_viewport(
    term: &alacritty_terminal::term::Term<crate::terminal::pty_session::TermEventProxy>,
    palette: &ThemePalette,
    view_cols: usize,
    view_rows: usize,
    requested_scroll: usize,
) -> ProjectedViewport {
    let (cursor_line, cursor_col, cursor_shape, selection) = {
        let rc = term.renderable_content();
        (
            rc.cursor.point.line.0,
            rc.cursor.point.column.0,
            rc.cursor.shape,
            rc.selection,
        )
    };
    let is_alt_screen = term.mode().contains(TermMode::ALT_SCREEN);
    let grid = term.grid();
    let term_cols = grid.columns();
    let term_rows = grid.screen_lines();
    let history = grid.history_size() as i32;

    let row_has_content = |ln: i32| -> bool {
        let row = &grid[Line(ln)];
        for c in 0..term_cols {
            let cell = &row[Column(c)];
            if cell.flags.contains(CellFlags::WIDE_CHAR_SPACER)
                || cell.flags.contains(CellFlags::LEADING_WIDE_CHAR_SPACER)
            {
                continue;
            }
            if (cell.c != ' ' && cell.c != '\0')
                || cell.flags.contains(CellFlags::INVERSE)
                || resolve_ansi_color(cell.bg, palette, false, false) != palette.term_bg
                || selection.is_some_and(|sel| sel.contains(TermPoint::new(Line(ln), Column(c))))
            {
                return true;
            }
        }
        false
    };

    let bottom_line = if is_alt_screen {
        (term_rows as i32 - 1).max(0)
    } else {
        let mut found = 0i32;
        for ln in (0..term_rows as i32).rev() {
            if ln == cursor_line || row_has_content(ln) {
                found = ln;
                break;
            }
        }
        found
    };

    let min_line = if is_alt_screen { 0 } else { -history };
    let need_rows = requested_scroll.saturating_add(view_rows).saturating_add(8);

    let mut chunks_rev: Vec<Vec<ProjectedDisplayRow>> = Vec::new();
    let mut total_collected = 0usize;
    let mut cursor_from_bottom: Option<(usize, usize)> = None;
    let mut cur_line = bottom_line;

    while cur_line >= min_line {
        let end_line = cur_line;
        let mut start_line = end_line;
        if !is_alt_screen {
            while start_line > min_line {
                let prev_row = &grid[Line(start_line - 1)];
                if term_cols > 0
                    && prev_row[Column(term_cols - 1)]
                        .flags
                        .contains(CellFlags::WRAPLINE)
                {
                    start_line -= 1;
                } else {
                    break;
                }
            }
        }

        let phys_span = (end_line - start_line + 1).max(1) as usize;
        let mut logical_cells: Vec<SourceTermCell> = Vec::with_capacity(phys_span * term_cols);
        for ln in start_line..=end_line {
            let row = &grid[Line(ln)];
            for c in 0..term_cols {
                let cell = &row[Column(c)];
                let flags = cell.flags;
                if flags.contains(CellFlags::WIDE_CHAR_SPACER)
                    || flags.contains(CellFlags::LEADING_WIDE_CHAR_SPACER)
                {
                    continue;
                }
                let is_selected =
                    selection.is_some_and(|sel| sel.contains(TermPoint::new(Line(ln), Column(c))));
                let mut fg =
                    resolve_ansi_color(cell.fg, palette, true, flags.contains(CellFlags::DIM));
                let mut bg = resolve_ansi_color(cell.bg, palette, false, false);
                if flags.contains(CellFlags::INVERSE) {
                    std::mem::swap(&mut fg, &mut bg);
                }
                if is_selected {
                    bg = palette.term_selection;
                }
                let ch = if flags.contains(CellFlags::HIDDEN) || cell.c == '\0' {
                    ' '
                } else {
                    cell.c
                };
                let width = if flags.contains(CellFlags::WIDE_CHAR) {
                    2
                } else {
                    1
                };
                let zerowidth = if flags.contains(CellFlags::HIDDEN) {
                    None
                } else {
                    cell.zerowidth().map(|s| s.to_vec())
                };
                let hyperlink_uri = cell.hyperlink().map(|h| h.uri().to_string());
                logical_cells.push(SourceTermCell {
                    ch,
                    zerowidth,
                    width,
                    fg,
                    bg,
                    flags,
                    hyperlink_uri,
                    is_selected,
                    term_line: ln,
                    term_col: c,
                });
            }
        }

        let cursor_in_line = if cursor_line >= start_line && cursor_line <= end_line {
            Some((cursor_line, cursor_col))
        } else {
            None
        };
        let (chunk_rows, chunk_cursor) = reflow_logical_line_to_rows(
            &logical_cells,
            term_cols,
            view_cols,
            start_line == end_line,
            cursor_in_line,
            start_line,
            palette.term_bg,
        );
        if let Some((r_in_chunk, c_in_chunk)) = chunk_cursor {
            let dist_from_bottom = total_collected + (chunk_rows.len() - 1 - r_in_chunk);
            cursor_from_bottom = Some((dist_from_bottom, c_in_chunk));
        }
        total_collected += chunk_rows.len();
        chunks_rev.push(chunk_rows);

        if start_line == min_line {
            break;
        }
        cur_line = start_line - 1;
        if total_collected >= need_rows && (cursor_from_bottom.is_some() || start_line <= cursor_line)
        {
            break;
        }
    }

    let mut all_rows: Vec<ProjectedDisplayRow> = Vec::with_capacity(total_collected);
    for chunk in chunks_rev.into_iter().rev() {
        all_rows.extend(chunk);
    }

    let total_rows = all_rows.len();
    let max_offset = total_rows.saturating_sub(view_rows);
    let effective_offset = if is_alt_screen {
        0
    } else {
        requested_scroll.min(max_offset)
    };

    let cursor_abs = cursor_from_bottom.map(|(dist, c)| (total_rows.saturating_sub(1 + dist), c));

    let (win_start, win_end) = if total_rows <= view_rows {
        (0, total_rows)
    } else {
        let mut end = total_rows - effective_offset;
        let mut start = end - view_rows;
        if effective_offset == 0 {
            if let Some((ci, _)) = cursor_abs {
                if ci < start {
                    start = ci;
                    end = (start + view_rows).min(total_rows);
                }
            }
        }
        (start, end)
    };

    let visible_rows: Vec<ProjectedDisplayRow> = all_rows
        .into_iter()
        .skip(win_start)
        .take(win_end.saturating_sub(win_start))
        .collect();

    let cursor_pos = if let Some((ci, cc)) = cursor_abs {
        let rel_r = ci.saturating_sub(win_start).min(view_rows.saturating_sub(1));
        (cc.min(view_cols.saturating_sub(1)), rel_r)
    } else {
        (0, visible_rows.len().saturating_sub(1).min(view_rows.saturating_sub(1)))
    };

    ProjectedViewport {
        rows: visible_rows,
        cursor_pos,
        cursor_shape,
        display_offset: effective_offset,
    }
}

struct TerminalPrepaint {
    bg_quads: Vec<PaintQuad>,
    segments: Vec<PaintedSegment>,
    cursor_quad: Option<PaintQuad>,
    ime_quad: Option<PaintQuad>,
    ime_line: Option<(Point<Pixels>, ShapedLine)>,
    scroll_indicator: Option<(Point<Pixels>, ShapedLine, PaintQuad)>,
    link_preview: Option<(Point<Pixels>, ShapedLine, PaintQuad, PaintQuad)>,
    detected_links: Vec<TerminalDetectedLink>,
    row_term_origins: Vec<Vec<(i32, usize)>>,
    cell_width: Pixels,
    line_height: Pixels,
    cols: usize,
    rows_count: usize,
    cursor_pos: (usize, usize),
}

impl Element for TerminalCanvasElement {
    type RequestLayoutState = ();
    type PrepaintState = TerminalPrepaint;

    fn id(&self) -> Option<ElementId> {
        None
    }

    fn source_location(&self) -> Option<&'static core::panic::Location<'static>> {
        None
    }

    fn request_layout(
        &mut self,
        _id: Option<&GlobalElementId>,
        _inspector_id: Option<&gpui::InspectorElementId>,
        window: &mut Window,
        cx: &mut App,
    ) -> (LayoutId, Self::RequestLayoutState) {
        let mut style = Style::default();
        style.size.width = relative(1.0).into();
        style.size.height = relative(1.0).into();
        (window.request_layout(style, [], cx), ())
    }

    fn prepaint(
        &mut self,
        _id: Option<&GlobalElementId>,
        _inspector_id: Option<&gpui::InspectorElementId>,
        bounds: Bounds<Pixels>,
        _request_layout: &mut Self::RequestLayoutState,
        window: &mut Window,
        cx: &mut App,
    ) -> Self::PrepaintState {
        let view_ref = self.view.read(cx);
        let session = view_ref.session.clone();
        let palette = view_ref.palette;
        let marked_text = view_ref.marked_text.clone();
        let focused = view_ref.focus_handle.is_focused(window);
        let window_active = window.is_window_active();
        let font_family = view_ref.font_family.clone();
        let font_size_f = view_ref.font_size.clamp(10.0, 24.0);
        let base_weight = resolve_term_font_weight(view_ref.font_weight);
        let line_height_f = compute_term_line_height(font_size_f, view_ref.line_height_ratio);
        let search_query = view_ref.search_query.trim().to_lowercase();
        let active_search_match = view_ref.active_search_match.clone();
        let hovered_link_id = view_ref.hovered_link_id;

        let font_size = px(font_size_f);
        let line_height = px(line_height_f);

        // Verify true fixed-pitch advance width via CoreText glyph metrics (guards against
        // uninstalled/private names like "SF Mono" falling back to proportional Helvetica).
        // Font size ALWAYS stays constant at the user's configured value; Desktop reflows lines
        // live onto `(cols, rows_count)` without resizing or flickering an active Terminal peer.
        let (effective_family, base_font, cell_width_f) = resolve_verified_monospace_font(
            window,
            &font_family,
            font_size,
            base_weight,
            palette.term_fg,
        );
        let cell_width = px(cell_width_f);

        let inner_w =
            (f32::from(bounds.size.width) - TERM_PADDING_X * 2.0).max(cell_width_f * 20.0);
        let inner_h =
            (f32::from(bounds.size.height) - TERM_PADDING_Y * 2.0).max(line_height_f * 6.0);
        let cols = ((inner_w / cell_width_f).floor() as usize).clamp(20, 360);
        let rows_count = ((inner_h / line_height_f).floor() as usize).clamp(6, 160);

        let _ = session.resize_with_window_state(cols, rows_count, focused, window_active);

        let mut bg_quads: Vec<PaintQuad> = Vec::with_capacity(rows_count * 2);
        let mut row_texts: Vec<String> = vec![String::with_capacity(cols); rows_count];
        let mut row_char_cols: Vec<Vec<(usize, usize)>> = vec![Vec::new(); rows_count];
        let mut row_link_inputs: Vec<ViewportRowLinkInput> =
            vec![ViewportRowLinkInput::default(); rows_count];
        let mut row_raw_segments: Vec<Vec<RawTermSegment>> = vec![Vec::new(); rows_count];
        let mut row_active_ascii: Vec<Option<RawTermSegment>> = vec![None; rows_count];
        let mut row_bg_spans: Vec<Vec<(usize, usize, Hsla)>> = vec![Vec::new(); rows_count];
        let mut row_term_origins: Vec<Vec<(i32, usize)>> = Vec::new();

        let cursor_pos;
        let cursor_shape;
        let display_offset;

        {
            let term = session.term().lock();
            let term_cols = term.grid().columns();
            let term_rows = term.grid().screen_lines();

            if term_cols == cols && term_rows == rows_count {
                let content = term.renderable_content();
                display_offset = content.display_offset;
                session.set_viewport_scroll_offset(display_offset);
                let selection = content.selection;
                let cursor = content.cursor;
                let cur_row_i = cursor.point.line.0 + display_offset as i32;
                cursor_pos = (
                    cursor.point.column.0.min(cols.saturating_sub(1)),
                    cur_row_i.clamp(0, rows_count.saturating_sub(1) as i32) as usize,
                );
                cursor_shape = cursor.shape;

                for indexed in content.display_iter {
                    let row_i = indexed.point.line.0 + display_offset as i32;
                    if row_i < 0 || row_i >= rows_count as i32 {
                        continue;
                    }
                    let r = row_i as usize;
                    let c = indexed.point.column.0;
                    if c >= cols {
                        continue;
                    }
                    let cell = indexed.cell;
                    let flags = cell.flags;

                    let is_selected = selection.is_some_and(|sel| sel.contains(indexed.point));

                    let mut fg =
                        resolve_ansi_color(cell.fg, &palette, true, flags.contains(CellFlags::DIM));
                    let mut bg = resolve_ansi_color(cell.bg, &palette, false, false);
                    if flags.contains(CellFlags::INVERSE) {
                        std::mem::swap(&mut fg, &mut bg);
                    }
                    if is_selected {
                        bg = palette.term_selection;
                    }

                    // Coalesce contiguous identical non-default background cells into a single PaintQuad.
                    if bg != palette.term_bg {
                        let spans = &mut row_bg_spans[r];
                        if let Some(last) = spans.last_mut() {
                            if last.1 == c && last.2 == bg {
                                last.1 = c + 1;
                            } else {
                                spans.push((c, c + 1, bg));
                            }
                        } else {
                            spans.push((c, c + 1, bg));
                        }
                    }

                    // Skip spacer trailing cell of CJK / emoji wide characters so glyph metrics stay aligned.
                    if flags.contains(CellFlags::WIDE_CHAR_SPACER)
                        || flags.contains(CellFlags::LEADING_WIDE_CHAR_SPACER)
                    {
                        continue;
                    }

                    let ch = if flags.contains(CellFlags::HIDDEN) || cell.c == '\0' {
                        ' '
                    } else {
                        cell.c
                    };
                    let is_wide = flags.contains(CellFlags::WIDE_CHAR);
                    row_texts[r].push(ch);
                    let cell_span = if is_wide { 2 } else { 1 };
                    for _ in ch.to_lowercase() {
                        row_char_cols[r].push((c, cell_span));
                    }
                    row_link_inputs[r].text.push(ch);
                    row_link_inputs[r].char_cols.push((c, cell_span));
                    if c + cell_span >= cols && flags.contains(CellFlags::WRAPLINE) {
                        row_link_inputs[r].wrapped_to_next = true;
                    }
                    if let Some(hl) = cell.hyperlink() {
                        let uri = hl.uri();
                        let spans = &mut row_link_inputs[r].osc8_spans;
                        if let Some(last) = spans.last_mut() {
                            if last.1 == c && last.2 == uri {
                                last.1 = c + cell_span;
                            } else {
                                spans.push((c, c + cell_span, uri.to_string()));
                            }
                        } else {
                            spans.push((c, c + cell_span, uri.to_string()));
                        }
                    }

                    let weight = if flags.contains(CellFlags::BOLD) {
                        FontWeight::BOLD
                    } else {
                        base_weight
                    };
                    let style = if flags.contains(CellFlags::ITALIC) {
                        FontStyle::Italic
                    } else {
                        FontStyle::Normal
                    };
                    let underline = if flags.intersects(CellFlags::ALL_UNDERLINES) {
                        Some(UnderlineStyle {
                            color: Some(fg),
                            thickness: px(1.0),
                            wavy: flags.contains(CellFlags::UNDERCURL),
                        })
                    } else {
                        None
                    };
                    let strikethrough = if flags.contains(CellFlags::STRIKEOUT) {
                        Some(StrikethroughStyle {
                            color: Some(fg),
                            thickness: px(1.0),
                        })
                    } else {
                        None
                    };

                    let font = if weight == base_weight && style == FontStyle::Normal {
                        base_font.clone()
                    } else {
                        terminal_font(&effective_family, weight, style)
                    };

                    let run_template = TextRun {
                        len: 0,
                        font,
                        color: fg,
                        background_color: None,
                        underline,
                        strikethrough,
                    };
                    let zw = if flags.contains(CellFlags::HIDDEN) {
                        None
                    } else {
                        cell.zerowidth()
                    };
                    push_cell_to_segments(
                        c,
                        ch,
                        zw,
                        is_wide,
                        run_template,
                        &mut row_active_ascii[r],
                        &mut row_raw_segments[r],
                    );
                }
            } else {
                // Decoupled Display Reflow Projection: VTE parsed at authoritative PTY geometry
                // `(term_cols, term_rows)` -> project cleanly onto Desktop's `(cols, rows_count)`
                // at constant configured font size with full CJK/link/selection/cursor fidelity!
                let requested_scroll = session.viewport_scroll_offset();
                let projected = project_term_grid_to_viewport(
                    &term,
                    &palette,
                    cols,
                    rows_count,
                    requested_scroll,
                );
                display_offset = projected.display_offset;
                session.set_viewport_scroll_offset(display_offset);
                cursor_pos = projected.cursor_pos;
                cursor_shape = projected.cursor_shape;
                row_term_origins = vec![Vec::new(); rows_count];

                for (r, prow) in projected.rows.into_iter().take(rows_count).enumerate() {
                    row_term_origins[r] = prow.origins;
                    row_link_inputs[r].wrapped_to_next = prow.wrapped_to_next;
                    for (c, cell) in prow.cells {
                        let cell_span = (cell.width as usize).clamp(1, 2);
                        if c >= cols {
                            continue;
                        }
                        if cell.bg != palette.term_bg {
                            let spans = &mut row_bg_spans[r];
                            let end_c = (c + cell_span).min(cols);
                            if let Some(last) = spans.last_mut() {
                                if last.1 == c && last.2 == cell.bg {
                                    last.1 = end_c;
                                } else {
                                    spans.push((c, end_c, cell.bg));
                                }
                            } else {
                                spans.push((c, end_c, cell.bg));
                            }
                        }

                        let ch = cell.ch;
                        let is_wide = cell.width == 2;
                        row_texts[r].push(ch);
                        for _ in ch.to_lowercase() {
                            row_char_cols[r].push((c, cell_span));
                        }
                        row_link_inputs[r].text.push(ch);
                        row_link_inputs[r].char_cols.push((c, cell_span));
                        if let Some(ref uri) = cell.hyperlink_uri {
                            let spans = &mut row_link_inputs[r].osc8_spans;
                            if let Some(last) = spans.last_mut() {
                                if last.1 == c && last.2 == *uri {
                                    last.1 = c + cell_span;
                                } else {
                                    spans.push((c, c + cell_span, uri.clone()));
                                }
                            } else {
                                spans.push((c, c + cell_span, uri.clone()));
                            }
                        }

                        let flags = cell.flags;
                        let weight = if flags.contains(CellFlags::BOLD) {
                            FontWeight::BOLD
                        } else {
                            base_weight
                        };
                        let style = if flags.contains(CellFlags::ITALIC) {
                            FontStyle::Italic
                        } else {
                            FontStyle::Normal
                        };
                        let underline = if flags.intersects(CellFlags::ALL_UNDERLINES) {
                            Some(UnderlineStyle {
                                color: Some(cell.fg),
                                thickness: px(1.0),
                                wavy: flags.contains(CellFlags::UNDERCURL),
                            })
                        } else {
                            None
                        };
                        let strikethrough = if flags.contains(CellFlags::STRIKEOUT) {
                            Some(StrikethroughStyle {
                                color: Some(cell.fg),
                                thickness: px(1.0),
                            })
                        } else {
                            None
                        };

                        let font = if weight == base_weight && style == FontStyle::Normal {
                            base_font.clone()
                        } else {
                            terminal_font(&effective_family, weight, style)
                        };
                        let run_template = TextRun {
                            len: 0,
                            font,
                            color: cell.fg,
                            background_color: None,
                            underline,
                            strikethrough,
                        };
                        push_cell_to_segments(
                            c,
                            ch,
                            cell.zerowidth.as_deref(),
                            is_wide,
                            run_template,
                            &mut row_active_ascii[r],
                            &mut row_raw_segments[r],
                        );
                    }
                }
            }
        }

        for r in 0..rows_count {
            flush_active_ascii(&mut row_active_ascii[r], &mut row_raw_segments[r]);
        }

        let origin_x = bounds.origin.x + px(TERM_PADDING_X);
        let origin_y = bounds.origin.y + px(TERM_PADDING_Y);

        for (r, spans) in row_bg_spans.into_iter().enumerate() {
            let y = origin_y + px(r as f32 * line_height_f);
            for (start_col, end_col, color) in spans {
                let x = origin_x + px(start_col as f32 * cell_width_f);
                // Add 0.5px horizontal overlap to guarantee zero subpixel hairline seams on Retina displays.
                let w = px((end_col - start_col) as f32 * cell_width_f + 0.5);
                bg_quads.push(fill(Bounds::new(point(x, y), size(w, line_height)), color));
            }
        }

        // Paint live Cmd+F search match highlights directly on visible rows (CJK wide-char aligned).
        if !search_query.is_empty() {
            let needle_chars = search_query.chars().count().max(1);
            for (r, text) in row_texts.iter().enumerate() {
                let lower = text.to_lowercase();
                let mut offset = 0usize;
                let y = origin_y + px(r as f32 * line_height_f);
                let grid_line = r as i32 - display_offset as i32;
                let char_cols = &row_char_cols[r];
                while let Some(pos) = lower[offset..].find(&search_query) {
                    let abs_b = offset + pos;
                    let char_start = lower[..abs_b].chars().count();
                    let col_start = char_cols
                        .get(char_start)
                        .map(|(c, _)| *c)
                        .unwrap_or(char_start);
                    let col_end = char_cols
                        .get((char_start + needle_chars).saturating_sub(1))
                        .map(|(c, span)| c + span)
                        .unwrap_or(col_start + needle_chars);
                    let is_active = active_search_match.as_ref().is_some_and(|m| {
                        m.grid_line == grid_line && m.col_start == col_start
                    });
                    let hl_color = if is_active {
                        palette.warning.opacity(0.42)
                    } else {
                        palette.warning_bg
                    };
                    let x = origin_x + px(col_start as f32 * cell_width_f);
                    let w = px((col_end.saturating_sub(col_start).max(1)) as f32 * cell_width_f + 0.5);
                    bg_quads.push(fill(Bounds::new(point(x, y), size(w, line_height)), hl_color));
                    offset = abs_b + search_query.len();
                    if offset >= lower.len() {
                        break;
                    }
                }
            }
        }

        // Detect clickable links (OSC 8 hyperlinks, URLs, file:// URIs, local paths across wrapped lines),
        // apply Ghostty-style link foreground coloring, and paint clean underlines + hover pills.
        let detected_links = detect_links_in_viewport_rows(&row_link_inputs, &session.work_dir);
        apply_detected_link_text_colors(
            &mut row_raw_segments,
            &detected_links,
            hovered_link_id,
            &palette,
        );
        for link in &detected_links {
            let is_hovered = hovered_link_id == Some(link.id);
            for seg in &link.segments {
                if seg.display_row >= rows_count || seg.col_end <= seg.col_start {
                    continue;
                }
                let x = origin_x + px(seg.col_start as f32 * cell_width_f);
                let w = px((seg.col_end - seg.col_start) as f32 * cell_width_f);
                let row_y = origin_y + px(seg.display_row as f32 * line_height_f);
                let ul_y = origin_y + px((seg.display_row as f32 + 1.0) * line_height_f - 2.0);
                if is_hovered {
                    bg_quads.push(fill(
                        Bounds::new(point(x, row_y), size(w, line_height)),
                        palette.accent.opacity(0.16),
                    ));
                    bg_quads.push(fill(
                        Bounds::new(point(x, ul_y), size(w, px(1.5))),
                        palette.accent,
                    ));
                } else {
                    bg_quads.push(fill(
                        Bounds::new(point(x, ul_y), size(w, px(1.0))),
                        palette.info.opacity(0.55),
                    ));
                }
            }
        }

        let mut painted_segments = Vec::with_capacity(rows_count * 4);
        for (r, segs) in row_raw_segments.into_iter().enumerate() {
            if segs.is_empty() {
                continue;
            }
            let y = origin_y + px(r as f32 * line_height_f);
            for seg in segs {
                let base_x = origin_x + px(seg.start_col as f32 * cell_width_f);
                match seg.kind {
                    SegmentKind::AsciiNarrow => {
                        let shaped = window.text_system().shape_line(
                            SharedString::from(seg.text),
                            font_size,
                            &seg.runs,
                            Some(cell_width),
                        );
                        painted_segments.push(PaintedSegment {
                            x: base_x,
                            y,
                            shaped,
                        });
                    }
                    SegmentKind::WideChar => {
                        let shaped = window.text_system().shape_line(
                            SharedString::from(seg.text),
                            font_size,
                            &seg.runs,
                            None,
                        );
                        // Center 2-cell CJK/Emoji glyph cleanly inside its exact 2*cell_width box.
                        let x_pad = ((2.0 * cell_width_f - f32::from(shaped.width)).max(0.0)) * 0.5;
                        painted_segments.push(PaintedSegment {
                            x: base_x + px(x_pad),
                            y,
                            shaped,
                        });
                    }
                    SegmentKind::UnicodeNarrow => {
                        let first_ch = seg.text.chars().next().unwrap_or(' ');
                        let shaped = window.text_system().shape_line(
                            SharedString::from(seg.text),
                            font_size,
                            &seg.runs,
                            None,
                        );
                        let x_pad = if is_box_drawing_char(first_ch) {
                            0.0
                        } else {
                            ((cell_width_f - f32::from(shaped.width)).max(0.0)) * 0.5
                        };
                        painted_segments.push(PaintedSegment {
                            x: base_x + px(x_pad),
                            y,
                            shaped,
                        });
                    }
                }
            }
        }

        // Cursor rendering (hidden when scrolled back or CursorShape::Hidden).
        let cursor_quad = if display_offset == 0 && cursor_shape != CursorShape::Hidden {
            let cx_px = origin_x + px(cursor_pos.0 as f32 * cell_width_f);
            let cy_px = origin_y + px(cursor_pos.1 as f32 * line_height_f);
            let cursor_color = if focused {
                palette.term_cursor
            } else {
                palette.term_cursor.opacity(0.45)
            };
            let rect = match cursor_shape {
                CursorShape::Beam => Bounds::new(point(cx_px, cy_px + px(1.0)), size(px(2.0), line_height - px(2.0))),
                CursorShape::Underline => Bounds::new(
                    point(cx_px, cy_px + line_height - px(2.5)),
                    size(cell_width, px(2.0)),
                ),
                _ => Bounds::new(point(cx_px, cy_px + px(1.0)), size(cell_width, line_height - px(2.0))),
            };
            Some(fill(rect, cursor_color.opacity(if focused { 0.8 } else { 0.35 })))
        } else {
            None
        };

        // Inline IME preedit badge anchored cleanly at cursor position!
        let (ime_quad, ime_line) = if !marked_text.is_empty() {
            let cx_px = origin_x + px(cursor_pos.0 as f32 * cell_width_f);
            let cy_px = origin_y + px(cursor_pos.1 as f32 * line_height_f);
            let ime_run = [TextRun {
                len: marked_text.len(),
                font: base_font.clone(),
                color: palette.text_primary,
                background_color: None,
                underline: Some(UnderlineStyle {
                    color: Some(palette.accent),
                    thickness: px(1.5),
                    wavy: false,
                }),
                strikethrough: None,
            }];
            let shaped = window.text_system().shape_line(
                SharedString::from(marked_text),
                font_size,
                &ime_run,
                None,
            );
            let quad = fill(
                Bounds::new(
                    point(cx_px - px(2.0), cy_px),
                    size(shaped.width + px(6.0), line_height),
                ),
                palette.bg_elevated,
            );
            (Some(quad), Some((point(cx_px + px(1.0), cy_px), shaped)))
        } else {
            (None, None)
        };

        // Ghostty-style floating link URI preview pill (auto-flips to top-left when hovering bottom rows).
        let link_preview = hovered_link_id
            .and_then(|hid| detected_links.iter().find(|l| l.id == hid))
            .map(|link| {
                let raw_uri = link.target.display_uri(&session.work_dir);
                let truncated: String = if raw_uri.chars().count() > 96 {
                    let prefix: String = raw_uri.chars().take(95).collect();
                    format!("{prefix}…")
                } else {
                    raw_uri
                };
                let run = [TextRun {
                    len: truncated.len(),
                    font: base_font.clone(),
                    color: palette.info,
                    background_color: None,
                    underline: None,
                    strikethrough: None,
                }];
                let shaped = window.text_system().shape_line(
                    SharedString::from(truncated),
                    px(11.0),
                    &run,
                    None,
                );
                let max_w = (f32::from(bounds.size.width) - 24.0).max(120.0);
                let box_w = px((f32::from(shaped.width) + 14.0).min(max_w));
                let box_h = px(20.0);
                let near_bottom = link
                    .segments
                    .iter()
                    .any(|s| s.display_row.saturating_add(2) >= rows_count);
                let x = bounds.left() + px(10.0);
                let y = if near_bottom {
                    bounds.top() + px(8.0)
                } else {
                    bounds.bottom() - box_h - px(8.0)
                };
                let border_quad = fill(
                    Bounds::new(
                        point(x - px(1.0), y - px(1.0)),
                        size(box_w + px(2.0), box_h + px(2.0)),
                    ),
                    palette.border_strong,
                );
                let bg_quad = fill(Bounds::new(point(x, y), size(box_w, box_h)), palette.bg_elevated);
                (point(x + px(7.0), y + px(2.0)), shaped, border_quad, bg_quad)
            });

        // Subtle scrollback indicator chip when user has scrolled up into terminal history.
        let scroll_indicator = if display_offset > 0 {
            let label = format!(" ↑ +{display_offset} 行历史 ");
            let run = [TextRun {
                len: label.len(),
                font: base_font,
                color: palette.bg_canvas,
                background_color: None,
                underline: None,
                strikethrough: None,
            }];
            let shaped = window.text_system().shape_line(
                SharedString::from(label),
                px(11.0),
                &run,
                None,
            );
            let w = shaped.width + px(8.0);
            let x = bounds.right() - w - px(12.0);
            let y = bounds.top() + px(8.0);
            let quad = fill(Bounds::new(point(x, y), size(w, px(18.0))), palette.accent);
            Some((point(x + px(4.0), y + px(1.0)), shaped, quad))
        } else {
            None
        };

        TerminalPrepaint {
            bg_quads,
            segments: painted_segments,
            cursor_quad,
            ime_quad,
            ime_line,
            scroll_indicator,
            link_preview,
            detected_links,
            row_term_origins,
            cell_width,
            line_height,
            cols,
            rows_count,
            cursor_pos,
        }
    }

    fn paint(
        &mut self,
        _id: Option<&GlobalElementId>,
        _inspector_id: Option<&gpui::InspectorElementId>,
        bounds: Bounds<Pixels>,
        _request_layout: &mut Self::RequestLayoutState,
        prepaint: &mut Self::PrepaintState,
        window: &mut Window,
        cx: &mut App,
    ) {
        let (focus_handle, palette) = {
            let v = self.view.read(cx);
            (v.focus_handle.clone(), v.palette)
        };

        // Register macOS/OS IME text input handler whenever terminal has focus.
        window.handle_input(
            &focus_handle,
            ElementInputHandler::new(bounds, self.view.clone()),
            cx,
        );

        // Paint seamless full-canvas terminal background first.
        window.paint_quad(fill(bounds, palette.term_bg));

        // Paint merged non-default cell background spans (zero white vertical seams).
        for quad in prepaint.bg_quads.drain(..) {
            window.paint_quad(quad);
        }

        // Paint terminal cursor.
        if let Some(cursor) = prepaint.cursor_quad.take() {
            window.paint_quad(cursor);
        }

        // Paint column-exact shaped text segments on GPU (zero CJK wide-char overlap).
        let paint_lh = prepaint.line_height;
        for seg in prepaint.segments.drain(..) {
            let _ = seg.shaped.paint(
                point(seg.x, seg.y),
                paint_lh,
                TextAlign::Left,
                None,
                window,
                cx,
            );
        }

        // Paint inline IME composition text if active.
        if let Some(quad) = prepaint.ime_quad.take() {
            window.paint_quad(quad);
        }
        if let Some((pt, line)) = prepaint.ime_line.take() {
            let _ = line.paint(pt, paint_lh, TextAlign::Left, None, window, cx);
        }

        if let Some((pt, line, quad)) = prepaint.scroll_indicator.take() {
            window.paint_quad(quad);
            let _ = line.paint(pt, px(16.0), TextAlign::Left, None, window, cx);
        }

        if let Some((pt, line, border_quad, bg_quad)) = prepaint.link_preview.take() {
            window.paint_quad(border_quad);
            window.paint_quad(bg_quad);
            let _ = line.paint(pt, px(16.0), TextAlign::Left, None, window, cx);
        }

        self.view.update(cx, |v, _| {
            v.detected_links = std::mem::take(&mut prepaint.detected_links);
            v.row_term_origins = std::mem::take(&mut prepaint.row_term_origins);
            v.cell_width = prepaint.cell_width;
            v.line_height = prepaint.line_height;
            v.cols = prepaint.cols;
            v.rows = prepaint.rows_count;
            v.cursor_grid_pos = prepaint.cursor_pos;
            v.last_bounds = Some(bounds);
        });
    }
}

impl Render for TerminalView {
    fn render(&mut self, _window: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let cursor = if self.hovered_link_id.is_some() && !self.mouse_dragged {
            CursorStyle::PointingHand
        } else {
            CursorStyle::IBeam
        };
        div()
            .size_full()
            .bg(self.palette.term_bg)
            .cursor(cursor)
            .overflow_hidden()
            .track_focus(&self.focus_handle)
            .on_action(cx.listener(|this, _: &crate::EditCopy, _window, cx| {
                this.copy_selection_to_clipboard(cx);
            }))
            .on_action(cx.listener(|this, _: &crate::EditPaste, _window, cx| {
                this.paste_from_clipboard(cx);
            }))
            .on_mouse_down(MouseButton::Left, cx.listener(Self::on_mouse_down))
            .on_mouse_move(cx.listener(Self::on_mouse_move))
            .on_mouse_up(MouseButton::Left, cx.listener(Self::on_mouse_up))
            .on_scroll(cx.listener(Self::on_scroll_wheel))
            .on_key_down(cx.listener(Self::on_key_down))
            .on_drop(cx.listener(
                |this, ext: &gpui::ExternalPaths, window, cx| {
                    let fh = this.focus_handle.clone();
                    window.focus(&fh, cx);
                    let mut path_strs = Vec::new();
                    let mut atts = Vec::new();
                    for p in ext.paths() {
                        if p.exists() {
                            path_strs.push(p.to_string_lossy().to_string());
                            if let Some(att) = TerminalAttachment::from_path(p) {
                                atts.push(att);
                            }
                        }
                    }
                    if !path_strs.is_empty() {
                        this.session.paste_attachment_paths(&path_strs);
                        if !atts.is_empty() {
                            cx.emit(TerminalViewEvent::AttachmentsAdded { items: atts });
                        }
                        cx.notify();
                    }
                },
            ))
            .child(TerminalCanvasElement {
                view: cx.entity().clone(),
            })
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_cjk_wide_and_mixed_ascii_column_exact_segmentation() {
        let font = terminal_font("Menlo", FontWeight::NORMAL, FontStyle::Normal);
        let tpl = TextRun {
            len: 0,
            font,
            color: gpui::white(),
            background_color: None,
            underline: None,
            strikethrough: None,
        };

        // Simulate row: "• 代码基线 master == origin/master 且已"
        // Columns:
        // 0:'•'(1), 1:' '(1), 2:'代'(2), 4:'码'(2), 6:'基'(2), 8:'线'(2), 10:' '(1),
        // 11..17:"master"(6), 17:' '(1), 18..20:"=="(2), 20:' '(1), 21..34:"origin/master"(13),
        // 34:' '(1), 35:'且'(2), 37:'已'(2)
        let cells: Vec<(usize, char, bool)> = vec![
            (0, '•', false),
            (1, ' ', false),
            (2, '代', true),
            (4, '码', true),
            (6, '基', true),
            (8, '线', true),
            (10, ' ', false),
            (11, 'm', false),
            (12, 'a', false),
            (13, 's', false),
            (14, 't', false),
            (15, 'e', false),
            (16, 'r', false),
            (17, ' ', false),
            (18, '=', false),
            (19, '=', false),
            (20, ' ', false),
            (21, 'o', false),
            (22, 'r', false),
            (23, 'i', false),
            (24, 'g', false),
            (25, 'i', false),
            (26, 'n', false),
            (27, '/', false),
            (28, 'm', false),
            (29, 'a', false),
            (30, 's', false),
            (31, 't', false),
            (32, 'e', false),
            (33, 'r', false),
            (34, ' ', false),
            (35, '且', true),
            (37, '已', true),
        ];

        let mut active = None;
        let mut out = Vec::new();
        for (col, ch, is_wide) in cells {
            push_cell_to_segments(col, ch, None, is_wide, tpl.clone(), &mut active, &mut out);
        }
        flush_active_ascii(&mut active, &mut out);

        // Verify exact column placement and zero overlap across every segment
        assert_eq!(out[0].text, "•");
        assert_eq!(out[0].start_col, 0);
        assert_eq!(out[0].kind, SegmentKind::UnicodeNarrow);

        assert_eq!(out[1].text, "代");
        assert_eq!(out[1].start_col, 2);
        assert_eq!(out[1].next_col, 4);
        assert_eq!(out[1].kind, SegmentKind::WideChar);

        assert_eq!(out[2].text, "码");
        assert_eq!(out[2].start_col, 4);
        assert_eq!(out[2].next_col, 6);

        assert_eq!(out[3].text, "基");
        assert_eq!(out[3].start_col, 6);

        assert_eq!(out[4].text, "线");
        assert_eq!(out[4].start_col, 8);
        assert_eq!(out[4].next_col, 10);

        assert_eq!(out[5].text, "master");
        assert_eq!(out[5].start_col, 11);
        assert_eq!(out[5].next_col, 17);
        assert_eq!(out[5].kind, SegmentKind::AsciiNarrow);

        assert_eq!(out[6].text, "==");
        assert_eq!(out[6].start_col, 18);

        assert_eq!(out[7].text, "origin/master");
        assert_eq!(out[7].start_col, 21);

        assert_eq!(out[8].text, "且");
        assert_eq!(out[8].start_col, 35);
        assert_eq!(out[9].text, "已");
        assert_eq!(out[9].start_col, 37);

        // Monotonic non-overlapping invariant across all segments
        for pair in out.windows(2) {
            assert!(
                pair[0].next_col <= pair[1].start_col,
                "overlapping segments: {:?} vs {:?}",
                pair[0].text,
                pair[1].text
            );
        }
    }

    #[test]
    fn test_terminal_attachment_detection_for_images_and_files() {
        let tmp = tempfile::tempdir().unwrap();
        let img_p = tmp.path().join("shot.png");
        let code_p = tmp.path().join("main.rs");
        std::fs::write(&img_p, b"fake-png-bytes").unwrap();
        std::fs::write(&code_p, b"fn main() {}\n").unwrap();

        let img_att = TerminalAttachment::from_path(&img_p).expect("image attachment");
        assert_eq!(img_att.kind, TerminalAttachmentKind::Image);
        assert_eq!(img_att.name, "shot.png");
        assert_eq!(img_att.size_bytes, 14);

        let file_att = TerminalAttachment::from_path(&code_p).expect("file attachment");
        assert_eq!(file_att.kind, TerminalAttachmentKind::File);
        assert_eq!(file_att.ext, "rs");

        let quoted = format!("'{}'", code_p.to_string_lossy());
        let parsed = extract_pasted_attachment_path(&quoted).expect("extract file path");
        assert_eq!(parsed.kind, TerminalAttachmentKind::File);
        assert_eq!(parsed.name, "main.rs");

        assert!(extract_pasted_attachment_path("plain text message").is_none());
        assert!(extract_pasted_attachment_path("line1\nline2").is_none());
    }

    #[test]
    fn test_is_managed_pasted_image_path_strict_boundary() {
        let tmp = tempfile::tempdir().unwrap();
        let managed_dir = tmp.path().join(".hive").join("pasted-images");
        std::fs::create_dir_all(&managed_dir).unwrap();
        let managed_img = managed_dir.join("paste_1798521859064_1.png");
        std::fs::write(&managed_img, b"png").unwrap();
        let non_paste_img = managed_dir.join("user_photo.png");
        std::fs::write(&non_paste_img, b"png").unwrap();
        let non_img = managed_dir.join("paste_notes.txt");
        std::fs::write(&non_img, b"txt").unwrap();

        let user_dir = tmp.path().join("Desktop");
        std::fs::create_dir_all(&user_dir).unwrap();
        let external_img = user_dir.join("paste_123.png");
        std::fs::write(&external_img, b"png").unwrap();

        assert!(is_managed_pasted_image_path(&managed_img));
        assert!(!is_managed_pasted_image_path(&non_paste_img));
        assert!(!is_managed_pasted_image_path(&non_img));
        assert!(!is_managed_pasted_image_path(&external_img));

        let att = TerminalAttachment::from_path(&managed_img).expect("managed att");
        assert!(att.is_managed_paste);
        assert_eq!(att.display_title(), "粘贴的图片");
        assert_eq!(att.attached_at_hm.len(), 5);

        let ext_att = TerminalAttachment::from_path(&external_img).expect("external att");
        assert!(!ext_att.is_managed_paste);
        assert_eq!(ext_att.display_title(), "paste_123.png");

        #[cfg(unix)]
        {
            let link_path = managed_dir.join("paste_999.png");
            std::os::unix::fs::symlink(&external_img, &link_path).unwrap();
            assert!(!is_managed_pasted_image_path(&link_path));
        }

        let hive_home = tmp.path().join(".hive");
        let (cnt, bytes) = inspect_pasted_images_cache(&hive_home);
        assert_eq!(cnt, 1);
        assert_eq!(bytes, 3);

        let mut protected = std::collections::HashSet::new();
        protected.insert(
            std::fs::canonicalize(&managed_img)
                .unwrap()
                .to_string_lossy()
                .to_string(),
        );
        let (rm_prot, _) = cleanup_pasted_images_cache(&hive_home, None, &protected);
        assert_eq!(rm_prot, 0);
        assert!(managed_img.exists());

        let (rm_all, freed) =
            cleanup_pasted_images_cache(&hive_home, None, &std::collections::HashSet::new());
        assert_eq!(rm_all, 1);
        assert_eq!(freed, 3);
        assert!(!managed_img.exists());
        assert!(external_img.exists());
    }

    #[test]
    fn test_reflow_projection_constant_font_cjk_wrap_divider_stretch_and_cursor_mapping() {
        let fg = gpui::white();
        let bg = gpui::black();
        let make_cell = |ch: char, width: u8, term_col: usize| SourceTermCell {
            ch,
            zerowidth: None,
            width,
            fg,
            bg,
            flags: if width == 2 {
                CellFlags::WIDE_CHAR
            } else {
                CellFlags::empty()
            },
            hyperlink_uri: None,
            is_selected: false,
            term_line: 10,
            term_col,
        };

        // 1. 112-col full-width horizontal divider shrinks cleanly to 1 single 76-col row AND
        //    stretches cleanly to 1 single 148-col row on fullscreen Desktop!
        let rule_112: Vec<SourceTermCell> = (0..112).map(|c| make_cell('─', 1, c)).collect();
        let (narrow_rule, cur1) =
            reflow_logical_line_to_rows(&rule_112, 112, 76, true, None, 10, bg);
        assert!(cur1.is_none());
        assert_eq!(narrow_rule.len(), 1, "divider must never wrap orphan dashes");
        assert_eq!(narrow_rule[0].cells.len(), 76);

        let (wide_rule, _) = reflow_logical_line_to_rows(&rule_112, 112, 148, true, None, 10, bg);
        assert_eq!(wide_rule.len(), 1);
        assert_eq!(wide_rule[0].cells.len(), 148);

        // 2. CJK wide character boundary at col 75 (of 76-col Desktop): 75 ASCII 'a' + '现'(2) + '在'(2)
        //    must wrap '现' intact onto row 1 col 0 without splitting/overlapping!
        let mut cjk_line: Vec<SourceTermCell> = (0..75).map(|c| make_cell('a', 1, c)).collect();
        cjk_line.push(make_cell('现', 2, 75));
        cjk_line.push(make_cell('在', 2, 77));
        let (wrapped_cjk, _) =
            reflow_logical_line_to_rows(&cjk_line, 112, 76, true, None, 10, bg);
        assert_eq!(wrapped_cjk.len(), 2);
        assert!(wrapped_cjk[0].wrapped_to_next);
        assert_eq!(wrapped_cjk[0].cells.len(), 75);
        assert_eq!(wrapped_cjk[1].cells[0].0, 0);
        assert_eq!(wrapped_cjk[1].cells[0].1.ch, '现');
        assert_eq!(wrapped_cjk[1].cells[1].0, 2);
        assert_eq!(wrapped_cjk[1].cells[1].1.ch, '在');

        // 3. Long input prompt (82 ASCII chars + cursor at col 82) reflowed to 76 cols ->
        //    cursor must map accurately to display row 1, col 6!
        let prompt_82: Vec<SourceTermCell> = (0..82).map(|c| make_cell('x', 1, c)).collect();
        let (prompt_rows, cur_pos) =
            reflow_logical_line_to_rows(&prompt_82, 112, 76, true, Some((10, 82)), 10, bg);
        assert_eq!(prompt_rows.len(), 2);
        assert_eq!(cur_pos, Some((1, 6)));
    }

    #[test]
    fn test_apply_detected_link_text_colors_splits_runs_and_preserves_semantic_ansi() {
        use crate::terminal::pty_session::TerminalLinkSegment;
        use crate::theme::ThemeId;

        let palette = ThemePalette::for_concrete(ThemeId::HiveDark);
        let font = terminal_font("Menlo", FontWeight::NORMAL, FontStyle::Normal);
        let make_run = |len: usize, color: Hsla| TextRun {
            len,
            font: font.clone(),
            color,
            background_color: None,
            underline: None,
            strikethrough: None,
        };

        // Row 0: `Read(/tmp/a.rs)` (15 chars, cols 2..17) in default term_fg; link spans `/tmp/a.rs` (cols 7..16).
        // Row 1: wrapped suffix `line2` (cols 0..5) + green ANSI path `/tmp/ok.rs` (cols 6..16).
        let mut rows = vec![
            vec![RawTermSegment {
                start_col: 2,
                next_col: 17,
                kind: SegmentKind::AsciiNarrow,
                text: "Read(/tmp/a.rs)".to_string(),
                runs: vec![make_run(15, palette.term_fg)],
            }],
            vec![
                RawTermSegment {
                    start_col: 0,
                    next_col: 5,
                    kind: SegmentKind::AsciiNarrow,
                    text: "line2".to_string(),
                    runs: vec![make_run(5, palette.term_fg)],
                },
                RawTermSegment {
                    start_col: 6,
                    next_col: 16,
                    kind: SegmentKind::AsciiNarrow,
                    text: "/tmp/ok.rs".to_string(),
                    runs: vec![make_run(10, palette.ansi[2])],
                },
            ],
        ];

        let links = vec![
            TerminalDetectedLink {
                id: 1,
                target: TerminalLinkTarget::File {
                    raw_path: "/tmp/a.rs".to_string(),
                    line: None,
                    col: None,
                },
                segments: vec![
                    TerminalLinkSegment {
                        display_row: 0,
                        col_start: 7,
                        col_end: 16,
                    },
                    TerminalLinkSegment {
                        display_row: 1,
                        col_start: 0,
                        col_end: 5,
                    },
                ],
            },
            TerminalDetectedLink {
                id: 2,
                target: TerminalLinkTarget::File {
                    raw_path: "/tmp/ok.rs".to_string(),
                    line: None,
                    col: None,
                },
                segments: vec![TerminalLinkSegment {
                    display_row: 1,
                    col_start: 6,
                    col_end: 16,
                }],
            },
        ];

        // 1. Unhovered: link 1 splits into 3 runs (`Read(`, `/tmp/a.rs`, `)`) and recolors link to `palette.info`;
        //    link 2 keeps explicit semantic green `palette.ansi[2]`.
        let mut unhovered = rows.clone();
        apply_detected_link_text_colors(&mut unhovered, &links, None, &palette);
        let r0_runs = &unhovered[0][0].runs;
        assert_eq!(r0_runs.len(), 3);
        assert_eq!(r0_runs.iter().map(|r| r.len).sum::<usize>(), 15);
        assert_eq!((r0_runs[0].len, r0_runs[0].color), (5, palette.term_fg));
        assert_eq!((r0_runs[1].len, r0_runs[1].color), (9, palette.info));
        assert_eq!((r0_runs[2].len, r0_runs[2].color), (1, palette.term_fg));
        assert_eq!(unhovered[1][0].runs[0].color, palette.info);
        assert_eq!(unhovered[1][1].runs[0].color, palette.ansi[2]);

        // 2. Hovering link 2 highlights even semantic green runs to `palette.accent`.
        apply_detected_link_text_colors(&mut rows, &links, Some(2), &palette);
        assert_eq!(rows[1][1].runs[0].color, palette.accent);
        assert_eq!(rows[0][0].runs[1].color, palette.info);
    }
}
