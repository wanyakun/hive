use std::cell::RefCell;
use std::rc::Rc;
use std::sync::Arc;

use gpui::{
    ClipboardItem, Context, CursorStyle, Focusable, FontStyle, FontWeight, HighlightStyle,
    IntoElement, KeyDownEvent, MouseButton, MouseDownEvent, MouseMoveEvent, MouseUpEvent,
    RenderImage, SharedString, StrikethroughStyle, StyledText, UnderlineStyle, Window, anchored,
    canvas, deferred, div, img, point, prelude::*, px, relative,
};

use crate::code_editor::{CodeEditorView, MarkdownFormatAction};
use crate::fs_browser::{
    CalloutKind, DiffLine, DiffLineKind, FilePreviewContent, HighlightedLine, InlineSpanKind,
    MarkdownBlock, MarkdownDocument, MarkdownInline, MarkdownViewMode, TableAlign,
};
use crate::icons::{UiIcon, agent_brand_icon, ui_icon, ui_tooltip};
use crate::models::{DiffLineComment, DiffViewMode, diff_side_display_label};
use crate::terminal::{TerminalAttachment, TerminalAttachmentKind};
use crate::text_input::TextField;
use crate::theme::ThemePalette;
use crate::webview_host::open_external_url;
use crate::workspace::{
    ContextMenuKind, CreatingWorktreeProject, DragSplitter, ModalState, PreviewSurfaceId,
    PreviewTextPos, PreviewTextSegment, RepoProvisionStage, TabKind, WorkspaceApp,
    clamp_str_char_boundary, format_relative_ts, hit_test_preview_segments,
    recent_member_turn_events, select_word_range_in_str,
};

fn format_bytes_compact(bytes: u64) -> String {
    if bytes >= 1024 * 1024 {
        format!("{:.1} MB", bytes as f64 / (1024.0 * 1024.0))
    } else if bytes >= 1024 {
        format!("{:.1} KB", bytes as f64 / 1024.0)
    } else {
        format!("{bytes} B")
    }
}

fn attachment_file_icon(ext: &str, kind: TerminalAttachmentKind) -> UiIcon {
    if kind == TerminalAttachmentKind::Image {
        return UiIcon::Image;
    }
    match ext.to_ascii_lowercase().as_str() {
        "rs" | "go" | "ts" | "tsx" | "js" | "jsx" | "py" | "swift" | "kt" | "java" | "c"
        | "cpp" | "h" | "hpp" | "sh" | "zsh" | "bash" | "json" | "toml" | "yaml" | "yml"
        | "xml" | "html" | "css" | "sql" | "vue" | "dart" => UiIcon::FileCode,
        _ => UiIcon::FileText,
    }
}

fn read_file_text_snippet(path: &str) -> Option<Vec<String>> {
    let meta = std::fs::metadata(path).ok()?;
    if !meta.is_file() || meta.len() == 0 || meta.len() > 2 * 1024 * 1024 {
        return None;
    }
    let mut file = std::fs::File::open(path).ok()?;
    let mut buf = vec![0u8; (meta.len() as usize).min(4096)];
    let n = std::io::Read::read(&mut file, &mut buf).ok()?;
    buf.truncate(n);
    // Reject binary files containing NUL bytes.
    if buf.contains(&0) {
        return None;
    }
    let text = String::from_utf8_lossy(&buf);
    let lines: Vec<String> = text
        .lines()
        .take(6)
        .map(|l| {
            let trimmed: String = l.chars().take(64).collect();
            if l.chars().count() > 64 {
                format!("{trimmed}…")
            } else {
                trimmed
            }
        })
        .collect();
    if lines.is_empty() { None } else { Some(lines) }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SplitDiffRow {
    pub is_header: bool,
    pub header_text: String,
    pub header_kind: DiffLineKind,
    pub file_path: String,
    pub left_line_no: Option<usize>,
    pub left_text: String,
    pub left_kind: DiffLineKind,
    pub right_line_no: Option<usize>,
    pub right_text: String,
    pub right_kind: DiffLineKind,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct UnifiedDiffRow {
    pub raw_index: usize,
    pub file_path: String,
    pub kind: DiffLineKind,
    pub text: String,
    pub old_line_no: Option<usize>,
    pub new_line_no: Option<usize>,
}

fn extract_diff_meta_file_path(line: &str) -> Option<String> {
    let trimmed = line.trim();
    if let Some(rest) = trimmed.strip_prefix("+++ b/") {
        let p = rest.trim();
        if !p.is_empty() && p != "/dev/null" {
            return Some(p.to_string());
        }
    } else if let Some(rest) = trimmed.strip_prefix("+++ ") {
        let p = rest.trim();
        if !p.is_empty() && p != "/dev/null" {
            return Some(p.trim_start_matches("b/").to_string());
        }
    } else if trimmed.starts_with("diff --git ") {
        if let Some(pos) = trimmed.rfind(" b/") {
            let p = trimmed[pos + 3..].trim();
            if !p.is_empty() {
                return Some(p.to_string());
            }
        }
    } else if let Some(rest) = trimmed.strip_prefix("--- a/") {
        let p = rest.trim();
        if !p.is_empty() && p != "/dev/null" {
            return Some(p.to_string());
        }
    }
    None
}

fn is_diff_file_boundary_meta(text: &str) -> bool {
    text.starts_with("diff --git") || text.starts_with("--- ") || text.starts_with("+++ ")
}

fn is_no_newline_meta(text: &str) -> bool {
    text.starts_with("\\ ")
}

/// Annotates unified `DiffLine` items with accurate old/new file line numbers and active file paths.
pub fn build_unified_diff_rows(lines: &[DiffLine], default_file_path: &str) -> Vec<UnifiedDiffRow> {
    let mut rows = Vec::with_capacity(lines.len());
    let mut old_no: usize = 1;
    let mut new_no: usize = 1;
    let mut in_hunk = false;
    let mut cur_file = default_file_path.trim().to_string();

    for (raw_index, dl) in lines.iter().enumerate() {
        match dl.kind {
            DiffLineKind::Meta => {
                if let Some(parsed) = extract_diff_meta_file_path(&dl.text) {
                    cur_file = parsed;
                }
                if is_diff_file_boundary_meta(&dl.text) {
                    in_hunk = false;
                }
                rows.push(UnifiedDiffRow {
                    raw_index,
                    file_path: cur_file.clone(),
                    kind: dl.kind,
                    text: dl.text.clone(),
                    old_line_no: None,
                    new_line_no: None,
                });
            }
            DiffLineKind::Hunk => {
                if let Some((o, n)) = parse_hunk_starts(&dl.text) {
                    old_no = o;
                    new_no = n;
                    in_hunk = true;
                }
                rows.push(UnifiedDiffRow {
                    raw_index,
                    file_path: cur_file.clone(),
                    kind: dl.kind,
                    text: dl.text.clone(),
                    old_line_no: None,
                    new_line_no: None,
                });
            }
            DiffLineKind::Context => {
                if !in_hunk {
                    rows.push(UnifiedDiffRow {
                        raw_index,
                        file_path: cur_file.clone(),
                        kind: DiffLineKind::Meta,
                        text: dl.text.clone(),
                        old_line_no: None,
                        new_line_no: None,
                    });
                    continue;
                }
                rows.push(UnifiedDiffRow {
                    raw_index,
                    file_path: cur_file.clone(),
                    kind: dl.kind,
                    text: dl.text.clone(),
                    old_line_no: Some(old_no),
                    new_line_no: Some(new_no),
                });
                old_no += 1;
                new_no += 1;
            }
            DiffLineKind::Del => {
                if !in_hunk {
                    rows.push(UnifiedDiffRow {
                        raw_index,
                        file_path: cur_file.clone(),
                        kind: DiffLineKind::Meta,
                        text: dl.text.clone(),
                        old_line_no: None,
                        new_line_no: None,
                    });
                    continue;
                }
                rows.push(UnifiedDiffRow {
                    raw_index,
                    file_path: cur_file.clone(),
                    kind: dl.kind,
                    text: dl.text.clone(),
                    old_line_no: Some(old_no),
                    new_line_no: None,
                });
                old_no += 1;
            }
            DiffLineKind::Add => {
                if !in_hunk {
                    rows.push(UnifiedDiffRow {
                        raw_index,
                        file_path: cur_file.clone(),
                        kind: DiffLineKind::Meta,
                        text: dl.text.clone(),
                        old_line_no: None,
                        new_line_no: None,
                    });
                    continue;
                }
                rows.push(UnifiedDiffRow {
                    raw_index,
                    file_path: cur_file.clone(),
                    kind: dl.kind,
                    text: dl.text.clone(),
                    old_line_no: None,
                    new_line_no: Some(new_no),
                });
                new_no += 1;
            }
        }
    }
    rows
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ParsedDelimitedTable {
    pub headers: Vec<String>,
    pub rows: Vec<Vec<String>>,
    pub truncated_rows: bool,
    pub truncated_cols: bool,
}

fn parse_hunk_starts(header: &str) -> Option<(usize, usize)> {
    // Parses unified diff header: `@@ -12,5 +14,8 @@ ...`
    let after = header.strip_prefix("@@")?.trim_start();
    let mut old_start = None;
    let mut new_start = None;
    for tok in after.split_whitespace() {
        if tok == "@@" {
            break;
        }
        if let Some(rest) = tok.strip_prefix('-') {
            let num = rest.split(',').next().unwrap_or("");
            old_start = num.parse::<usize>().ok();
        } else if let Some(rest) = tok.strip_prefix('+') {
            let num = rest.split(',').next().unwrap_or("");
            new_start = num.parse::<usize>().ok();
        }
    }
    Some((old_start?, new_start?))
}

/// Converts unified `DiffLine` items into paired left/right rows with accurate old/new line numbers
/// for Side-by-Side Split Diff rendering.
pub fn build_side_by_side_diff_rows(lines: &[DiffLine]) -> Vec<SplitDiffRow> {
    build_side_by_side_diff_rows_for_file(lines, "")
}

/// Converts unified `DiffLine` items into paired left/right rows while tracking the active file path
/// across single-file and multi-file diffs.
pub fn build_side_by_side_diff_rows_for_file(
    lines: &[DiffLine],
    default_file_path: &str,
) -> Vec<SplitDiffRow> {
    let mut rows = Vec::with_capacity(lines.len());
    let mut old_no: usize = 1;
    let mut new_no: usize = 1;
    let mut in_hunk = false;
    let mut cur_file = default_file_path.trim().to_string();
    let mut i = 0usize;

    while i < lines.len() {
        let dl = &lines[i];
        match dl.kind {
            DiffLineKind::Meta | DiffLineKind::Hunk => {
                if dl.kind == DiffLineKind::Meta {
                    if let Some(parsed) = extract_diff_meta_file_path(&dl.text) {
                        cur_file = parsed;
                    }
                    if is_diff_file_boundary_meta(&dl.text) {
                        in_hunk = false;
                    }
                } else if dl.kind == DiffLineKind::Hunk {
                    if let Some((o, n)) = parse_hunk_starts(&dl.text) {
                        old_no = o;
                        new_no = n;
                        in_hunk = true;
                    }
                }
                rows.push(SplitDiffRow {
                    is_header: true,
                    header_text: dl.text.clone(),
                    header_kind: dl.kind,
                    file_path: cur_file.clone(),
                    left_line_no: None,
                    left_text: String::new(),
                    left_kind: DiffLineKind::Context,
                    right_line_no: None,
                    right_text: String::new(),
                    right_kind: DiffLineKind::Context,
                });
                i += 1;
            }
            DiffLineKind::Context => {
                if !in_hunk {
                    rows.push(SplitDiffRow {
                        is_header: true,
                        header_text: dl.text.clone(),
                        header_kind: DiffLineKind::Meta,
                        file_path: cur_file.clone(),
                        left_line_no: None,
                        left_text: String::new(),
                        left_kind: DiffLineKind::Context,
                        right_line_no: None,
                        right_text: String::new(),
                        right_kind: DiffLineKind::Context,
                    });
                    i += 1;
                    continue;
                }
                let text = dl
                    .text
                    .strip_prefix(' ')
                    .unwrap_or(&dl.text)
                    .to_string();
                rows.push(SplitDiffRow {
                    is_header: false,
                    header_text: String::new(),
                    header_kind: DiffLineKind::Context,
                    file_path: cur_file.clone(),
                    left_line_no: Some(old_no),
                    left_text: text.clone(),
                    left_kind: DiffLineKind::Context,
                    right_line_no: Some(new_no),
                    right_text: text,
                    right_kind: DiffLineKind::Context,
                });
                old_no += 1;
                new_no += 1;
                i += 1;
            }
            DiffLineKind::Del | DiffLineKind::Add => {
                if !in_hunk {
                    rows.push(SplitDiffRow {
                        is_header: true,
                        header_text: dl.text.clone(),
                        header_kind: DiffLineKind::Meta,
                        file_path: cur_file.clone(),
                        left_line_no: None,
                        left_text: String::new(),
                        left_kind: DiffLineKind::Context,
                        right_line_no: None,
                        right_text: String::new(),
                        right_kind: DiffLineKind::Context,
                    });
                    i += 1;
                    continue;
                }
                let mut dels: Vec<(usize, String)> = Vec::new();
                let mut adds: Vec<(usize, String)> = Vec::new();
                let mut trailing_metas: Vec<String> = Vec::new();
                while i < lines.len() && lines[i].kind == DiffLineKind::Del {
                    let t = lines[i]
                        .text
                        .strip_prefix('-')
                        .unwrap_or(&lines[i].text)
                        .to_string();
                    dels.push((old_no, t));
                    old_no += 1;
                    i += 1;
                }
                while i < lines.len()
                    && lines[i].kind == DiffLineKind::Meta
                    && is_no_newline_meta(&lines[i].text)
                {
                    trailing_metas.push(lines[i].text.clone());
                    i += 1;
                }
                while i < lines.len() && lines[i].kind == DiffLineKind::Add {
                    let t = lines[i]
                        .text
                        .strip_prefix('+')
                        .unwrap_or(&lines[i].text)
                        .to_string();
                    adds.push((new_no, t));
                    new_no += 1;
                    i += 1;
                }
                while i < lines.len()
                    && lines[i].kind == DiffLineKind::Meta
                    && is_no_newline_meta(&lines[i].text)
                {
                    trailing_metas.push(lines[i].text.clone());
                    i += 1;
                }
                let pair_len = dels.len().max(adds.len());
                for p_idx in 0..pair_len {
                    let left = dels.get(p_idx);
                    let right = adds.get(p_idx);
                    rows.push(SplitDiffRow {
                        is_header: false,
                        header_text: String::new(),
                        header_kind: DiffLineKind::Context,
                        file_path: cur_file.clone(),
                        left_line_no: left.map(|(n, _)| *n),
                        left_text: left.map(|(_, t)| t.clone()).unwrap_or_default(),
                        left_kind: if left.is_some() {
                            DiffLineKind::Del
                        } else {
                            DiffLineKind::Context
                        },
                        right_line_no: right.map(|(n, _)| *n),
                        right_text: right.map(|(_, t)| t.clone()).unwrap_or_default(),
                        right_kind: if right.is_some() {
                            DiffLineKind::Add
                        } else {
                            DiffLineKind::Context
                        },
                    });
                }
                for meta in trailing_metas {
                    rows.push(SplitDiffRow {
                        is_header: true,
                        header_text: meta,
                        header_kind: DiffLineKind::Meta,
                        file_path: cur_file.clone(),
                        left_line_no: None,
                        left_text: String::new(),
                        left_kind: DiffLineKind::Context,
                        right_line_no: None,
                        right_text: String::new(),
                        right_kind: DiffLineKind::Context,
                    });
                }
            }
        }
    }
    rows
}

fn split_delimited_line(line: &str, delimiter: char) -> Vec<String> {
    let mut fields = Vec::new();
    let mut cur = String::new();
    let mut in_quotes = false;
    let mut chars = line.chars().peekable();
    while let Some(ch) = chars.next() {
        if in_quotes {
            if ch == '"' {
                if chars.peek() == Some(&'"') {
                    chars.next();
                    cur.push('"');
                } else {
                    in_quotes = false;
                }
            } else {
                cur.push(ch);
            }
        } else if ch == '"' && cur.is_empty() {
            in_quotes = true;
        } else if ch == delimiter {
            fields.push(cur.trim().to_string());
            cur.clear();
        } else {
            cur.push(ch);
        }
    }
    fields.push(cur.trim().to_string());
    fields
}

/// Bounded RFC-4180 CSV / TSV parser preventing large data files from causing UI memory bloat.
pub fn parse_delimited_table(
    raw: &str,
    delimiter: char,
    max_rows: usize,
    max_cols: usize,
) -> ParsedDelimitedTable {
    let mut all_lines = raw
        .lines()
        .map(|l| l.trim_end_matches('\r'))
        .filter(|l| !l.trim().is_empty());

    let Some(header_line) = all_lines.next() else {
        return ParsedDelimitedTable {
            headers: Vec::new(),
            rows: Vec::new(),
            truncated_rows: false,
            truncated_cols: false,
        };
    };

    let mut truncated_cols = false;
    let mut headers = split_delimited_line(header_line, delimiter);
    if headers.len() > max_cols {
        headers.truncate(max_cols);
        truncated_cols = true;
    }

    let mut rows = Vec::new();
    let mut truncated_rows = false;
    for line in all_lines {
        if rows.len() >= max_rows {
            truncated_rows = true;
            break;
        }
        let mut cols = split_delimited_line(line, delimiter);
        if cols.len() > max_cols {
            cols.truncate(max_cols);
            truncated_cols = true;
        }
        if cols.len() > headers.len() {
            for idx in headers.len()..cols.len() {
                headers.push(format!("Col {}", idx + 1));
            }
        }
        while cols.len() < headers.len() {
            cols.push(String::new());
        }
        rows.push(cols);
    }

    ParsedDelimitedTable {
        headers,
        rows,
        truncated_rows,
        truncated_cols,
    }
}

pub fn collect_case_insensitive_matches<'a, I>(lines: I, query: &str) -> Vec<usize>
where
    I: IntoIterator<Item = &'a str>,
{
    let q = query.trim().to_lowercase();
    if q.is_empty() {
        return Vec::new();
    }
    lines
        .into_iter()
        .enumerate()
        .filter(|(_, line)| line.to_lowercase().contains(&q))
        .map(|(idx, _)| idx)
        .collect()
}

impl WorkspaceApp {
    /// Renders the entire center workspace area starting at `y = 0`:
    /// - Single-pane mode: one 36px tab header + stage body
    /// - Dual-pane split mode: two full-height side-by-side columns with INDEPENDENT 36px top tab
    ///   headers reaching `y = 0`, separated by a full-height 1px divider + draggable resize hitbox.
    pub fn render_center_workspace_panes(
        &mut self,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) -> impl IntoElement {
        let p = self.palette;
        let key = self.active_tab_key();

        let (primary_idx_opt, sec_idx_opt, split_ratio, primary_is_web) = self
            .session_tabs
            .get(&key)
            .map(|set| {
                let primary = set.resolved_primary_index();
                let p_web = primary
                    .and_then(|idx| set.tabs.get(idx))
                    .is_some_and(|t| matches!(t.kind, TabKind::Web { .. }));
                let sec = set.resolved_split_right_index();
                (primary, sec, set.split_ratio.clamp(0.25, 0.75), p_web)
            })
            .unwrap_or((None, None, 0.5, false));

        let find_bar = if self.find_bar_open {
            Some(self.render_floating_find_bar(cx))
        } else {
            None
        };

        if let (Some(primary_idx), Some(sec_idx)) = (primary_idx_opt, sec_idx_opt) {
            let left_header = self.render_pane_tab_header(false, true, window, cx);
            let left_body = self.render_tab_body_at(primary_idx, "primary", true, cx);
            let right_header = self.render_pane_tab_header(true, true, window, cx);
            let right_body = self.render_tab_body_at(sec_idx, "secondary", !primary_is_web, cx);

            div()
                .relative()
                .flex()
                .flex_1()
                .min_w(px(360.0))
                .h_full()
                .min_h_0()
                .overflow_hidden()
                .bg(p.bg_canvas)
                // Left primary pane column (y = 0 .. bottom, own 36px tab header + content)
                .child(
                    div()
                        .flex()
                        .flex_col()
                        .w(relative(split_ratio))
                        .min_w(px(200.0))
                        .h_full()
                        .min_h_0()
                        .bg(p.bg_shell)
                        .border_r_1()
                        .border_color(if self.dragging_splitter == Some(DragSplitter::CenterSplit) {
                            p.accent
                        } else {
                            p.border_panel
                        })
                        .overflow_hidden()
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(|app, _, _, cx| {
                                app.mark_pane_focused(false, cx);
                            }),
                        )
                        .child(left_header)
                        .child(
                            div()
                                .relative()
                                .flex_1()
                                .min_h_0()
                                .w_full()
                                .overflow_hidden()
                                .child(left_body),
                        ),
                )
                // Right secondary split pane column (y = 0 .. bottom, own 36px tab header + content)
                .child(
                    div()
                        .relative()
                        .flex()
                        .flex_col()
                        .flex_1()
                        .min_w(px(200.0))
                        .h_full()
                        .min_h_0()
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(|app, _, _, cx| {
                                app.mark_pane_focused(true, cx);
                            }),
                        )
                        .child(
                            div()
                                .flex()
                                .flex_col()
                                .size_full()
                                .min_h_0()
                                .overflow_hidden()
                                .child(right_header)
                                .child(
                                    div()
                                        .relative()
                                        .flex_1()
                                        .min_h_0()
                                        .w_full()
                                        .overflow_hidden()
                                        .child(right_body),
                                ),
                        )
                        // Full-height y=0..bottom zero-gap drag splitter hitbox
                        .child(
                            div()
                                .id("center-split-handle")
                                .absolute()
                                .top_0()
                                .bottom_0()
                                .left(px(-3.0))
                                .w(px(6.0))
                                .cursor(CursorStyle::ResizeLeftRight)
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|app, _, _, cx| {
                                        app.dragging_splitter = Some(DragSplitter::CenterSplit);
                                        cx.notify();
                                        cx.stop_propagation();
                                    }),
                                ),
                        ),
                )
                .when_some(find_bar, |this, bar| this.child(bar))
        } else {
            let header = self.render_pane_tab_header(false, false, window, cx);
            let creating_opt = if self.active_session_id.is_empty() {
                self.creating_project_for_root(&self.selected_project_root)
                    .cloned()
            } else {
                None
            };
            let body: gpui::AnyElement = if let Some(creating) = creating_opt {
                self.render_worktree_provisioning_canvas(&creating, cx)
                    .into_any_element()
            } else {
                match primary_idx_opt {
                    None => self.render_welcome_canvas(cx).into_any_element(),
                    Some(primary_idx) => self
                        .render_tab_body_at(primary_idx, "primary", true, cx)
                        .into_any_element(),
                }
            };
            div()
                .relative()
                .flex()
                .flex_col()
                .flex_1()
                .min_w(px(320.0))
                .h_full()
                .min_h_0()
                .overflow_hidden()
                .bg(p.bg_canvas)
                .child(header)
                .child(
                    div()
                        .relative()
                        .flex_1()
                        .min_h_0()
                        .w_full()
                        .overflow_hidden()
                        .child(body)
                        .when_some(find_bar, |this, bar| this.child(bar)),
                )
        }
    }

    fn render_worktree_provisioning_canvas(
        &self,
        cp: &CreatingWorktreeProject,
        cx: &mut Context<Self>,
    ) -> gpui::Div {
        let p = self.palette;
        let total = cp.items.len().max(1);
        let done_count = cp
            .items
            .iter()
            .filter(|i| matches!(i.stage, RepoProvisionStage::Done))
            .count();
        let pct = if cp.finished && cp.error.is_none() {
            1.0_f32
        } else {
            (done_count as f32 / total as f32).clamp(0.06, 1.0)
        };
        let has_err = cp.error.is_some();
        let compact_root = crate::workspace::statusbar::compact_home_path(&cp.project_root);
        let root_retry = cp.project_root.clone();
        let root_dismiss = cp.project_root.clone();

        let mut repo_list = div().flex().flex_col().gap_1p5();
        for (ri, item) in cp.items.iter().enumerate() {
            let (status_badge, status_color, row_border) = match &item.stage {
                RepoProvisionStage::Done => ("✓ 已完成", p.success, p.border),
                RepoProvisionStage::Running => ("⟳ 执行中", p.accent, p.accent),
                RepoProvisionStage::Pending => ("○ 等待中", p.text_muted, p.border),
                RepoProvisionStage::Failed(_) => ("✕ 失败", p.danger, p.danger),
            };
            let action_lbl = match item.action.as_str() {
                "reference" => "关联原仓".to_string(),
                "checkout" => format!("检出 {}", item.target_branch),
                _ => {
                    if item.base_ref.is_empty() {
                        format!("新建 {}", item.target_branch)
                    } else {
                        format!("{} ← {}", item.target_branch, item.base_ref)
                    }
                }
            };
            repo_list = repo_list.child(
                div()
                    .id(("wt-prov-row", ri))
                    .flex()
                    .items_center()
                    .justify_between()
                    .gap_2()
                    .px_3()
                    .py_2()
                    .rounded(px(7.0))
                    .bg(p.bg_sidebar)
                    .border_1()
                    .border_color(row_border)
                    .child(
                        div()
                            .flex()
                            .flex_col()
                            .gap_0p5()
                            .min_w_0()
                            .flex_1()
                            .child(
                                div()
                                    .flex()
                                    .items_center()
                                    .gap_2()
                                    .child(
                                        div()
                                            .text_size(crate::theme::ui_px(12.5))
                                            .font_weight(FontWeight::SEMIBOLD)
                                            .text_color(p.text_primary)
                                            .truncate()
                                            .child(item.name.clone()),
                                    )
                                    .child(
                                        div()
                                            .px_1p5()
                                            .py(px(1.0))
                                            .rounded(px(4.0))
                                            .bg(p.bg_elevated)
                                            .font_family(SharedString::from("Menlo"))
                                            .text_size(crate::theme::ui_px(10.0))
                                            .text_color(p.text_secondary)
                                            .truncate()
                                            .child(action_lbl),
                                    ),
                            )
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(11.0))
                                    .text_color(if matches!(item.stage, RepoProvisionStage::Failed(_)) {
                                        p.danger
                                    } else {
                                        p.text_muted
                                    })
                                    .truncate()
                                    .child(item.detail.clone()),
                            ),
                    )
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(11.0))
                            .font_weight(FontWeight::MEDIUM)
                            .text_color(status_color)
                            .flex_shrink_0()
                            .child(status_badge),
                    ),
            );
        }

        let mut log_box = div()
            .p_2p5()
            .rounded(px(7.0))
            .bg(p.term_bg)
            .border_1()
            .border_color(p.border)
            .flex()
            .flex_col()
            .gap_0p5();
        let tail_start = cp.logs.len().saturating_sub(6);
        for line in &cp.logs[tail_start..] {
            log_box = log_box.child(
                div()
                    .font_family(SharedString::from("Menlo"))
                    .text_size(crate::theme::ui_px(10.5))
                    .text_color(p.text_secondary)
                    .truncate()
                    .child(format!("› {line}")),
            );
        }

        div()
            .flex()
            .flex_col()
            .items_center()
            .justify_center()
            .size_full()
            .p_6()
            .bg(p.bg_canvas)
            .child(
                div()
                    .id("wt-prov-card-scroll")
                    .w(px(640.0))
                    .max_w_full()
                    .max_h_full()
                    .overflow_y_scroll()
                    .p_5()
                    .rounded(px(12.0))
                    .bg(p.bg_elevated)
                    .border_1()
                    .border_color(if has_err { p.danger } else { p.border_strong })
                    .shadow_md()
                    .flex()
                    .flex_col()
                    .gap_3()
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .justify_between()
                            .gap_2()
                            .child(
                                div()
                                    .flex()
                                    .items_center()
                                    .gap_2()
                                    .min_w_0()
                                    .child(ui_icon(
                                        if has_err {
                                            UiIcon::AlertTriangle
                                        } else {
                                            UiIcon::GitBranch
                                        },
                                        16.0,
                                        if has_err { p.danger } else { p.accent },
                                    ))
                                    .child(
                                        div()
                                            .text_size(crate::theme::ui_px(15.0))
                                            .font_weight(FontWeight::BOLD)
                                            .text_color(p.text_primary)
                                            .truncate()
                                            .child(if has_err {
                                                format!("Worktree 项目创建失败 · {}", cp.project_name)
                                            } else {
                                                format!("正在初始化 Git Worktree · {}", cp.project_name)
                                            }),
                                    ),
                            )
                            .child(
                                div()
                                    .px_2()
                                    .py(px(2.0))
                                    .rounded(px(5.0))
                                    .bg(if has_err { p.danger_bg } else { p.accent_bg })
                                    .text_size(crate::theme::ui_px(11.0))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .text_color(if has_err { p.danger } else { p.accent })
                                    .child(format!("{done_count} / {}", cp.items.len())),
                            ),
                    )
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .flex_wrap()
                            .gap_2()
                            .text_size(crate::theme::ui_px(11.0))
                            .text_color(p.text_muted)
                            .child(format!("目录: {compact_root}"))
                            .when(!cp.branch_label.is_empty(), |this| {
                                this.child(format!("· 目标分支: {}", cp.branch_label))
                            })
                            .when(!has_err, |this| {
                                this.child("· 完成后将自动进入项目并激活原生智能体终端")
                            }),
                    )
                    // Progress bar
                    .child(
                        div()
                            .w_full()
                            .h(px(6.0))
                            .rounded(px(3.0))
                            .bg(p.bg_sidebar)
                            .overflow_hidden()
                            .child(
                                div()
                                    .h_full()
                                    .w(relative(pct))
                                    .rounded(px(3.0))
                                    .bg(if has_err { p.danger } else { p.accent }),
                            ),
                    )
                    .child(repo_list)
                    .child(log_box)
                    .when_some(cp.error.clone(), |this, err| {
                        this.child(
                            div()
                                .p_2p5()
                                .rounded(px(7.0))
                                .bg(p.danger_bg)
                                .border_1()
                                .border_color(p.danger)
                                .text_size(crate::theme::ui_px(11.5))
                                .text_color(p.danger)
                                .child(format!("错误详情（已自动回滚未完成目录与分支）: {err}")),
                        )
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .justify_end()
                                .gap_2()
                                .child(
                                    div()
                                        .id("wt-prov-dismiss")
                                        .px_3()
                                        .py_1p5()
                                        .rounded(px(6.0))
                                        .bg(p.bg_sidebar)
                                        .border_1()
                                        .border_color(p.border_strong)
                                        .text_size(crate::theme::ui_px(12.0))
                                        .text_color(p.text_secondary)
                                        .cursor(CursorStyle::PointingHand)
                                        .hover(move |s| s.bg(p.bg_hover))
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, _, cx| {
                                                app.dismiss_creating_worktree_project(
                                                    &root_dismiss,
                                                    cx,
                                                );
                                            }),
                                        )
                                        .child("移除占位项目"),
                                )
                                .child(
                                    div()
                                        .id("wt-prov-retry")
                                        .px_3()
                                        .py_1p5()
                                        .rounded(px(6.0))
                                        .bg(p.accent)
                                        .text_size(crate::theme::ui_px(12.0))
                                        .font_weight(FontWeight::SEMIBOLD)
                                        .text_color(p.bg_canvas)
                                        .cursor(CursorStyle::PointingHand)
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, window, cx| {
                                                app.retry_creating_worktree_project(
                                                    &root_retry,
                                                    window,
                                                    cx,
                                                );
                                            }),
                                        )
                                        .child("重新修改配置"),
                                ),
                        )
                    }),
            )
    }

    /// Interactive hover preview card for a pasted image or attached file.
    /// Wrapped with a zero-gap transparent top hover bridge (`pt(px(4.0))`) and its own `on_hover`
    /// handler so moving the cursor from the top-right pill into the preview card NEVER dismisses it.
    fn render_attachment_hover_card(
        &self,
        tab_id: u64,
        att: &TerminalAttachment,
        thumb: Option<(Arc<RenderImage>, u32, u32)>,
        cx: &mut Context<Self>,
    ) -> gpui::Stateful<gpui::Div> {
        let p = self.palette;
        let size_str = format_bytes_compact(att.size_bytes);
        let ext_upper = if att.ext.trim().is_empty() {
            if att.kind == TerminalAttachmentKind::Image {
                "IMG".to_string()
            } else {
                "FILE".to_string()
            }
        } else {
            att.ext.to_ascii_uppercase()
        };
        let title_str = att.display_title();
        let meta_line = match (&att.kind, &thumb) {
            (TerminalAttachmentKind::Image, Some((_, orig_w, orig_h)))
                if *orig_w > 0 && *orig_h > 0 =>
            {
                if att.attached_at_hm.is_empty() {
                    format!("{ext_upper} · {orig_w} × {orig_h} · {size_str}")
                } else {
                    format!(
                        "{ext_upper} · {orig_w} × {orig_h} · {size_str} · {}",
                        att.attached_at_hm
                    )
                }
            }
            _ => {
                if att.attached_at_hm.is_empty() {
                    format!("{ext_upper} · {size_str}")
                } else {
                    format!("{ext_upper} · {size_str} · {}", att.attached_at_hm)
                }
            }
        };

        let path_hover = att.path.clone();
        let path_open_img = att.path.clone();
        let path_open_btn = att.path.clone();
        let path_copy = att.path.clone();
        let path_finder = att.path.clone();
        let path_del = att.path.clone();
        let att_kind = att.kind;
        let is_managed = att.is_managed_paste;

        let preview_box: gpui::AnyElement = if att.kind == TerminalAttachmentKind::Image {
            if let Some((ref render_img, orig_w, orig_h)) = thumb {
                let (box_w, box_h) = if orig_w > 0 && orig_h > 0 {
                    let scale = (260.0 / orig_w as f32).min(150.0 / orig_h as f32).min(1.0);
                    (
                        (orig_w as f32 * scale).max(48.0),
                        (orig_h as f32 * scale).max(36.0),
                    )
                } else {
                    (256.0, 148.0)
                };
                div()
                    .id(SharedString::from(format!("att-card-img-{tab_id}")))
                    .w_full()
                    .h(px(156.0))
                    .rounded(px(7.0))
                    .bg(p.bg_canvas)
                    .border_1()
                    .border_color(p.border)
                    .flex()
                    .items_center()
                    .justify_center()
                    .overflow_hidden()
                    .p_1()
                    .cursor(CursorStyle::PointingHand)
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(move |app, _, _, cx| {
                            app.hovered_attachment_card = None;
                            app.open_terminal_attachment_on_right(tab_id, &path_open_img, cx);
                            cx.stop_propagation();
                        }),
                    )
                    .child(
                        img(render_img.clone())
                            .w(px(box_w))
                            .h(px(box_h))
                            .rounded(px(4.0)),
                    )
                    .into_any_element()
            } else {
                div()
                    .w_full()
                    .h(px(96.0))
                    .rounded(px(7.0))
                    .bg(p.bg_canvas)
                    .border_1()
                    .border_color(p.border)
                    .flex()
                    .items_center()
                    .justify_center()
                    .child(ui_icon(UiIcon::Image, 26.0, p.text_muted))
                    .into_any_element()
            }
        } else {
            let snippet = read_file_text_snippet(&att.path);
            let compact_p = crate::workspace::statusbar::compact_home_path(&att.path);
            let mut box_div = div()
                .id(SharedString::from(format!("att-card-file-{tab_id}")))
                .w_full()
                .max_h(px(140.0))
                .rounded(px(7.0))
                .bg(p.bg_canvas)
                .border_1()
                .border_color(p.border)
                .p_2()
                .flex()
                .flex_col()
                .gap_1()
                .overflow_hidden()
                .cursor(CursorStyle::PointingHand)
                .on_mouse_down(
                    MouseButton::Left,
                    cx.listener(move |app, _, _, cx| {
                        app.hovered_attachment_card = None;
                        app.open_terminal_attachment_on_right(tab_id, &path_open_img, cx);
                        cx.stop_propagation();
                    }),
                )
                .child(
                    div()
                        .font_family(SharedString::from("Menlo"))
                        .text_size(crate::theme::ui_px(9.5))
                        .text_color(p.text_muted)
                        .truncate()
                        .child(compact_p),
                );
            if let Some(lines) = snippet {
                for l in lines {
                    box_div = box_div.child(
                        div()
                            .font_family(SharedString::from("Menlo"))
                            .text_size(crate::theme::ui_px(9.5))
                            .text_color(p.text_secondary)
                            .truncate()
                            .child(l),
                    );
                }
            }
            box_div.into_any_element()
        };

        let copy_tip = if att_kind == TerminalAttachmentKind::Image {
            "复制图片到剪贴板"
        } else {
            "复制文件到剪贴板"
        };
        let del_tip = if is_managed {
            "删除粘贴截图并从当前输入移除"
        } else {
            "从当前输入与附件栏移除（保留原文件）"
        };

        div()
            .id(SharedString::from(format!(
                "att-hover-bridge-{tab_id}-{}",
                att.name
            )))
            .pt(px(4.0))
            .on_hover(cx.listener(move |app, &hovered, _, cx| {
                if hovered {
                    app.on_attachment_hover_enter(tab_id, path_hover.clone(), cx);
                } else {
                    app.on_attachment_hover_leave(tab_id, path_hover.clone(), cx);
                }
            }))
            .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
            .on_mouse_down_out(cx.listener(|app, _, _, cx| {
                if app.hovered_attachment_card.take().is_some() {
                    cx.notify();
                }
            }))
            .child(
                div()
                    .w(px(284.0))
                    .p_2p5()
                    .rounded(px(10.0))
                    .bg(p.bg_elevated)
                    .border_1()
                    .border_color(p.border_strong)
                    .shadow_lg()
                    .flex()
                    .flex_col()
                    .gap_2()
                    .occlude()
                    .child(preview_box)
                    .child(
                        div()
                            .flex()
                            .flex_col()
                            .gap_0p5()
                            .px_0p5()
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(12.5))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .text_color(p.text_primary)
                                    .truncate()
                                    .child(title_str),
                            )
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(10.5))
                                    .text_color(p.text_muted)
                                    .truncate()
                                    .child(meta_line),
                            ),
                    )
                    .child(div().w_full().h(px(1.0)).bg(p.border))
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .justify_between()
                            .gap_2()
                            .child(
                                div()
                                    .id(SharedString::from(format!("att-card-open-{tab_id}")))
                                    .flex()
                                    .items_center()
                                    .gap_1p5()
                                    .h(px(26.0))
                                    .px_2p5()
                                    .rounded(px(6.0))
                                    .bg(p.bg_canvas)
                                    .border_1()
                                    .border_color(p.border_strong)
                                    .cursor(CursorStyle::PointingHand)
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            app.hovered_attachment_card = None;
                                            app.open_terminal_attachment_on_right(
                                                tab_id,
                                                &path_open_btn,
                                                cx,
                                            );
                                            cx.stop_propagation();
                                        }),
                                    )
                                    .child(ui_icon(UiIcon::Maximize2, 12.0, p.text_primary))
                                    .child(
                                        div()
                                            .text_size(crate::theme::ui_px(11.5))
                                            .font_weight(FontWeight::MEDIUM)
                                            .text_color(p.text_primary)
                                            .child("打开预览"),
                                    ),
                            )
                            .child(
                                div()
                                    .flex()
                                    .items_center()
                                    .gap_1()
                                    .child(
                                        div()
                                            .id(SharedString::from(format!(
                                                "att-card-copy-{tab_id}"
                                            )))
                                            .flex()
                                            .items_center()
                                            .justify_center()
                                            .w(px(26.0))
                                            .h(px(26.0))
                                            .rounded(px(6.0))
                                            .cursor(CursorStyle::PointingHand)
                                            .tooltip(ui_tooltip(copy_tip, "", p))
                                            .hover(move |s| s.bg(p.bg_hover))
                                            .on_mouse_down(
                                                MouseButton::Left,
                                                cx.listener(move |app, _, _, cx| {
                                                    app.copy_terminal_attachment(
                                                        &path_copy,
                                                        att_kind,
                                                        cx,
                                                    );
                                                    cx.stop_propagation();
                                                }),
                                            )
                                            .child(ui_icon(UiIcon::Copy, 13.5, p.text_secondary)),
                                    )
                                    .child(
                                        div()
                                            .id(SharedString::from(format!(
                                                "att-card-finder-{tab_id}"
                                            )))
                                            .flex()
                                            .items_center()
                                            .justify_center()
                                            .w(px(26.0))
                                            .h(px(26.0))
                                            .rounded(px(6.0))
                                            .cursor(CursorStyle::PointingHand)
                                            .tooltip(ui_tooltip("在 Finder 中显示", "", p))
                                            .hover(move |s| s.bg(p.bg_hover))
                                            .on_mouse_down(
                                                MouseButton::Left,
                                                cx.listener(move |app, _, _, cx| {
                                                    app.hovered_attachment_card = None;
                                                    app.reveal_in_finder(&path_finder, cx);
                                                    cx.stop_propagation();
                                                }),
                                            )
                                            .child(ui_icon(UiIcon::Folder, 13.5, p.text_secondary)),
                                    )
                                    .child(
                                        div()
                                            .id(SharedString::from(format!(
                                                "att-card-del-{tab_id}"
                                            )))
                                            .flex()
                                            .items_center()
                                            .justify_center()
                                            .w(px(26.0))
                                            .h(px(26.0))
                                            .rounded(px(6.0))
                                            .cursor(CursorStyle::PointingHand)
                                            .tooltip(ui_tooltip(del_tip, "", p))
                                            .hover(move |s| s.bg(p.danger_bg))
                                            .on_mouse_down(
                                                MouseButton::Left,
                                                cx.listener(move |app, _, _, cx| {
                                                    app.delete_terminal_attachment(
                                                        tab_id,
                                                        &path_del,
                                                        cx,
                                                    );
                                                    cx.stop_propagation();
                                                }),
                                            )
                                            .child(ui_icon(UiIcon::Trash, 13.0, p.text_muted)),
                                    ),
                            ),
                    ),
            )
    }

    fn render_terminal_attachments_popover(
        &self,
        tab_id: u64,
        attachments: &[TerminalAttachment],
        cx: &mut Context<Self>,
    ) -> gpui::Stateful<gpui::Div> {
        let p = self.palette;
        let mut list = div()
            .id(SharedString::from(format!("term-att-scroll-{tab_id}")))
            .flex()
            .flex_col()
            .gap_1()
            .max_h(px(280.0))
            .overflow_y_scroll();

        for (idx, att) in attachments.iter().enumerate() {
            let path_preview = att.path.clone();
            let path_insert = att.path.clone();
            let path_copy = att.path.clone();
            let path_finder = att.path.clone();
            let path_remove = att.path.clone();
            let att_kind = att.kind;
            let is_managed = att.is_managed_paste;
            let thumb = if att.kind == TerminalAttachmentKind::Image {
                self.get_or_load_attachment_thumb(&att.path)
            } else {
                None
            };
            let size_label = format_bytes_compact(att.size_bytes);
            let title_label = att.display_title();
            let sub_meta = if let Some((_, ow, oh)) = thumb {
                if ow > 0 && oh > 0 {
                    format!("{ow}×{oh} · {size_label} · {}", att.attached_at_hm)
                } else {
                    format!("{size_label} · {}", att.attached_at_hm)
                }
            } else {
                format!(
                    "{size_label} · {}",
                    crate::workspace::statusbar::compact_home_path(&att.path)
                )
            };

            let leading: gpui::AnyElement = if let Some((ref rimg, _, _)) = thumb {
                img(rimg.clone())
                    .w(px(24.0))
                    .h(px(24.0))
                    .rounded(px(4.0))
                    .flex_shrink_0()
                    .into_any_element()
            } else {
                div()
                    .w(px(24.0))
                    .h(px(24.0))
                    .rounded(px(4.0))
                    .bg(p.bg_elevated)
                    .border_1()
                    .border_color(p.border)
                    .flex()
                    .items_center()
                    .justify_center()
                    .flex_shrink_0()
                    .child(ui_icon(
                        attachment_file_icon(&att.ext, att.kind),
                        13.0,
                        p.accent,
                    ))
                    .into_any_element()
            };

            list = list.child(
                div()
                    .flex()
                    .items_center()
                    .justify_between()
                    .gap_1p5()
                    .px_2()
                    .py_1p5()
                    .rounded(px(6.0))
                    .bg(p.bg_canvas)
                    .border_1()
                    .border_color(p.border)
                    .hover(move |s| s.border_color(p.border_strong))
                    .child(
                        div()
                            .id(("term-att-open", idx))
                            .flex()
                            .items_center()
                            .gap_2()
                            .flex_1()
                            .min_w_0()
                            .cursor(CursorStyle::PointingHand)
                            .tooltip(ui_tooltip("点击在右侧分屏打开预览", "", p))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(move |app, _, _, cx| {
                                    app.open_terminal_attachment_on_right(
                                        tab_id,
                                        &path_preview,
                                        cx,
                                    );
                                    cx.stop_propagation();
                                }),
                            )
                            .child(leading)
                            .child(
                                div()
                                    .flex()
                                    .flex_col()
                                    .min_w_0()
                                    .child(
                                        div()
                                            .text_size(crate::theme::ui_px(11.0))
                                            .font_weight(FontWeight::MEDIUM)
                                            .text_color(p.text_primary)
                                            .truncate()
                                            .child(title_label),
                                    )
                                    .child(
                                        div()
                                            .text_size(crate::theme::ui_px(9.5))
                                            .text_color(p.text_muted)
                                            .truncate()
                                            .child(sub_meta),
                                    ),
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
                                    .id(("term-att-insert", idx))
                                    .px_1p5()
                                    .py(px(2.0))
                                    .rounded(px(4.0))
                                    .bg(p.bg_elevated)
                                    .border_1()
                                    .border_color(p.border)
                                    .cursor(CursorStyle::PointingHand)
                                    .tooltip(ui_tooltip("再次附加到终端", "", p))
                                    .text_size(crate::theme::ui_px(10.0))
                                    .text_color(p.text_secondary)
                                    .hover(move |s| s.bg(p.bg_hover).text_color(p.accent))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            app.reinsert_terminal_attachment_into_tab(
                                                tab_id,
                                                &path_insert,
                                                cx,
                                            );
                                            cx.stop_propagation();
                                        }),
                                    )
                                    .child("插入"),
                            )
                            .child(
                                div()
                                    .id(("term-att-copy", idx))
                                    .flex()
                                    .items_center()
                                    .justify_center()
                                    .w(px(20.0))
                                    .h(px(20.0))
                                    .rounded(px(4.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .tooltip(ui_tooltip(
                                        if att_kind == TerminalAttachmentKind::Image {
                                            "复制图片到剪贴板"
                                        } else {
                                            "复制文件到剪贴板"
                                        },
                                        "",
                                        p,
                                    ))
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            app.copy_terminal_attachment(&path_copy, att_kind, cx);
                                            cx.stop_propagation();
                                        }),
                                    )
                                    .child(ui_icon(UiIcon::Copy, 11.0, p.text_muted)),
                            )
                            .child(
                                div()
                                    .id(("term-att-finder", idx))
                                    .flex()
                                    .items_center()
                                    .justify_center()
                                    .w(px(20.0))
                                    .h(px(20.0))
                                    .rounded(px(4.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .tooltip(ui_tooltip("在 Finder 中显示", "", p))
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            app.attachments_popover_tab = None;
                                            app.reveal_in_finder(&path_finder, cx);
                                            cx.stop_propagation();
                                        }),
                                    )
                                    .child(ui_icon(UiIcon::Folder, 11.0, p.text_muted)),
                            )
                            .child(
                                div()
                                    .id(("term-att-rm", idx))
                                    .flex()
                                    .items_center()
                                    .justify_center()
                                    .w(px(20.0))
                                    .h(px(20.0))
                                    .rounded(px(4.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .tooltip(ui_tooltip(
                                        if is_managed {
                                            "彻底删除粘贴截图并从当前输入移除"
                                        } else {
                                            "从当前输入与列表移除（保留原文件）"
                                        },
                                        "",
                                        p,
                                    ))
                                    .hover(move |s| s.bg(p.danger_bg))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            app.delete_terminal_attachment(
                                                tab_id,
                                                &path_remove,
                                                cx,
                                            );
                                            cx.stop_propagation();
                                        }),
                                    )
                                    .child(ui_icon(UiIcon::Trash, 10.5, p.text_muted)),
                            ),
                    ),
            );
        }

        div()
            .id(SharedString::from(format!("term-att-popover-{tab_id}")))
            .w(px(348.0))
            .p_2()
            .rounded(px(8.0))
            .bg(p.bg_elevated)
            .border_1()
            .border_color(p.border_strong)
            .shadow_lg()
            .flex()
            .flex_col()
            .gap_2()
            .occlude()
            .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
            .on_mouse_down_out(cx.listener(|app, _, _, cx| {
                if app.attachments_popover_tab.take().is_some() {
                    cx.notify();
                }
            }))
            .child(
                div()
                    .flex()
                    .items_center()
                    .justify_between()
                    .gap_2()
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(11.5))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(p.text_primary)
                            .child(format!("已附加图片与文件 ({})", attachments.len())),
                    )
                    .child(
                        div()
                            .id(SharedString::from(format!("term-att-clear-all-{tab_id}")))
                            .px_1p5()
                            .py(px(2.0))
                            .rounded(px(4.0))
                            .cursor(CursorStyle::PointingHand)
                            .tooltip(ui_tooltip(
                                "清空本标签页全部附件并删除临时粘贴截图文件",
                                "",
                                p,
                            ))
                            .text_size(crate::theme::ui_px(10.0))
                            .text_color(p.danger)
                            .hover(move |s| s.bg(p.danger_bg))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(move |app, _, _, cx| {
                                    app.clear_all_terminal_attachments_for_tab(tab_id, cx);
                                    cx.stop_propagation();
                                }),
                            )
                            .child("清空全部"),
                    ),
            )
            .child(list)
    }

    fn render_floating_find_bar(&self, cx: &mut Context<Self>) -> gpui::Div {
        let p = self.palette;
        let query = self.find_query_input.read(cx).text().trim().to_string();
        let total = self.active_find_match_count(cx);
        let counter = if query.is_empty() {
            "⌘F 查找".to_string()
        } else if total == 0 {
            "0/0".to_string()
        } else {
            format!("{}/{}", (self.find_match_index % total) + 1, total)
        };

        div()
            .absolute()
            .top(px(10.0))
            .right(px(14.0))
            .flex()
            .items_center()
            .gap_1p5()
            .w(px(340.0))
            .px_2p5()
            .py_1p5()
            .rounded(px(8.0))
            .bg(p.bg_elevated)
            .border_1()
            .border_color(p.border_strong)
            .shadow_md()
            .child(ui_icon(UiIcon::Search, 12.5, p.text_muted))
            .child(div().flex_1().min_w_0().child(self.find_query_input.clone()))
            .child(
                div()
                    .text_size(crate::theme::ui_px(10.5))
                    .text_color(if !query.is_empty() && total == 0 {
                        p.danger
                    } else {
                        p.text_muted
                    })
                    .child(counter),
            )
            .child(nav_btn(
                "find-prev-btn",
                "↑",
                "上一个匹配项",
                p,
                cx.listener(|app, _, _, cx| {
                    app.step_find_match(-1, cx);
                }),
            ))
            .child(nav_btn(
                "find-next-btn",
                "↓",
                "下一个匹配项",
                p,
                cx.listener(|app, _, _, cx| {
                    app.step_find_match(1, cx);
                }),
            ))
            .child(nav_btn(
                "find-close-btn",
                "×",
                "关闭页内查找 (Esc)",
                p,
                cx.listener(|app, _, _, cx| {
                    app.close_find_bar(cx);
                }),
            ))
    }

    #[allow(dead_code)]
    fn render_quick_commands_bar(&self, cx: &mut Context<Self>) -> gpui::Div {
        let p = self.palette;
        let cmds = self.prefs.quick_commands.clone();
        let mut row = div()
            .flex()
            .flex_wrap()
            .items_center()
            .gap_1p5()
            .px_3()
            .py_1p5()
            .bg(p.bg_elevated)
            .border_b_1()
            .border_color(p.border);

        row = row.child(
            div()
                .text_size(crate::theme::ui_px(11.0))
                .text_color(p.text_muted)
                .child("Quick Commands:"),
        );

        for (i, qc) in cmds.into_iter().enumerate() {
            let label = qc.label.clone();
            let qc_run = qc.clone();
            row = row.child(
                div()
                    .id(("qc-run", i))
                    .px_2()
                    .py(px(2.0))
                    .rounded(px(5.0))
                    .bg(p.bg_canvas)
                    .border_1()
                    .border_color(p.border_strong)
                    .cursor(CursorStyle::PointingHand)
                    .text_size(crate::theme::ui_px(11.0))
                    .text_color(p.text_primary)
                    .hover(move |s| s.bg(p.accent_bg).text_color(p.accent))
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(move |app, _, window, cx| {
                            app.run_quick_command(&qc_run, window, cx);
                        }),
                    )
                    .child(format!("▶ {label}")),
            );
        }

        row = row.child(
            div()
                .id("qc-add-btn")
                .px_2()
                .py(px(2.0))
                .rounded(px(5.0))
                .bg(p.accent_bg)
                .cursor(CursorStyle::PointingHand)
                .text_size(crate::theme::ui_px(11.0))
                .text_color(p.accent)
                .on_mouse_down(
                    MouseButton::Left,
                    cx.listener(|app, _, window, cx| {
                        let pal = app.palette;
                        let label_input =
                            cx.new(|cx| TextField::new("名称 (如 cargo test)", pal, cx));
                        let cmd_input =
                            cx.new(|cx| TextField::new("命令 (如 cargo test --all)", pal, cx));
                        let fh = label_input.read(cx).focus_handle(cx);
                        window.focus(&fh, cx);
                        app.open_modal(
                            ModalState::AddQuickCommand {
                                label_input,
                                cmd_input,
                            },
                            cx,
                        );
                    }),
                )
                .child("+ 自定义"),
        );

        row
    }

    fn render_tab_body_at(
        &mut self,
        tab_idx: usize,
        pane_tag: &'static str,
        allow_webview_sync: bool,
        cx: &mut Context<Self>,
    ) -> gpui::AnyElement {
        let p = self.palette;
        let key = self.active_tab_key();

        enum TabViewSnapshot {
            Empty,
            Hibernated {
                tab_id: u64,
                label: String,
                is_agent: bool,
            },
            AgentLanding {
                member_name: String,
            },
            Terminal {
                tab_id: u64,
                title: String,
                brand_driver: Option<String>,
                tv: gpui::Entity<crate::terminal::TerminalView>,
                work_dir: String,
                is_shell: bool,
            },
            File {
                tab_id: u64,
                root_dir: String,
                rel_path: String,
                ext: String,
                content: FilePreviewContent,
                editor: Option<gpui::Entity<crate::code_editor::CodeEditorView>>,
                is_dirty: bool,
                image_zoom: f32,
                markdown_raw: bool,
                markdown_mode: MarkdownViewMode,
                markdown_toc_open: bool,
            },
            Diff {
                tab_id: u64,
                rel_path: String,
                work_dir: String,
                lines: Vec<DiffLine>,
            },
            Web {
                tab_id: u64,
                url: String,
                is_pdf: bool,
                url_input: gpui::Entity<TextField>,
            },
        }

        let snap = match self.session_tabs.get(&key).and_then(|s| s.tabs.get(tab_idx)) {
            None => TabViewSnapshot::Empty,
            Some(tab) => {
                if self.hibernated_tabs.contains(&tab.id) {
                    let is_agent = matches!(tab.kind, TabKind::AgentCli { .. });
                    TabViewSnapshot::Hibernated {
                        tab_id: tab.id,
                        label: tab.title.clone(),
                        is_agent,
                    }
                } else {
                    match &tab.kind {
                        TabKind::AgentCli {
                            member_name,
                            terminal: None,
                            ..
                        } => TabViewSnapshot::AgentLanding {
                            member_name: member_name.clone(),
                        },
                        TabKind::AgentCli {
                            member_name,
                            terminal: Some(tv),
                            ..
                        } => {
                            let drv = self
                                .session_status
                                .as_ref()
                                .and_then(|st| st.members.iter().find(|m| &m.name == member_name))
                                .map(|m| m.driver.clone())
                                .unwrap_or_else(|| "agy".to_string());
                            TabViewSnapshot::Terminal {
                                tab_id: tab.id,
                                title: tab.title.clone(),
                                brand_driver: Some(drv),
                                tv: tv.clone(),
                                work_dir: tv.read(cx).session().work_dir.clone(),
                                is_shell: false,
                            }
                        }
                        TabKind::Shell {
                            work_dir,
                            terminal,
                            agent_driver,
                            ..
                        } => TabViewSnapshot::Terminal {
                            tab_id: tab.id,
                            title: tab.title.clone(),
                            brand_driver: agent_driver.clone(),
                            tv: terminal.clone(),
                            work_dir: work_dir.clone(),
                            is_shell: agent_driver.is_none(),
                        },
                        TabKind::FilePreview {
                            root_dir,
                            rel_path,
                            ext,
                            content,
                            editor,
                            is_dirty,
                            image_zoom,
                            markdown_raw,
                            markdown_mode,
                            markdown_toc_open,
                            ..
                        } => TabViewSnapshot::File {
                            tab_id: tab.id,
                            root_dir: root_dir.clone(),
                            rel_path: rel_path.clone(),
                            ext: ext.clone(),
                            content: content.clone(),
                            editor: editor.clone(),
                            is_dirty: *is_dirty,
                            image_zoom: *image_zoom,
                            markdown_raw: *markdown_raw,
                            markdown_mode: *markdown_mode,
                            markdown_toc_open: *markdown_toc_open,
                        },
                        TabKind::Diff {
                            work_dir,
                            rel_path,
                            lines,
                            ..
                        } => TabViewSnapshot::Diff {
                            tab_id: tab.id,
                            rel_path: rel_path.clone(),
                            work_dir: work_dir.clone(),
                            lines: lines.clone(),
                        },
                        TabKind::Web {
                            url,
                            is_pdf,
                            url_input,
                        } => TabViewSnapshot::Web {
                            tab_id: tab.id,
                            url: url.clone(),
                            is_pdf: *is_pdf,
                            url_input: url_input.clone(),
                        },
                    }
                }
            }
        };

        match snap {
            TabViewSnapshot::Empty => self.render_welcome_canvas(cx).into_any_element(),
            TabViewSnapshot::Hibernated {
                tab_id,
                label,
                is_agent,
            } => self
                .render_hibernated_terminal_overlay(tab_id, &label, is_agent, pane_tag, cx)
                .into_any_element(),
            TabViewSnapshot::AgentLanding { member_name } => self
                .render_agent_landing_card(&member_name, pane_tag, cx)
                .into_any_element(),
            TabViewSnapshot::Terminal {
                tab_id,
                title,
                brand_driver,
                tv,
                work_dir,
                is_shell,
            } => {
                let attachments = self
                    .terminal_attachments
                    .get(&tab_id)
                    .cloned()
                    .unwrap_or_default();
                let att_count = attachments.len();
                let popover_open = self.attachments_popover_tab == Some(tab_id) && att_count > 0;
                let compact_wd = crate::workspace::statusbar::compact_home_path(&work_dir);

                // On-demand attachment strip: completely hidden when zero attachments exist!
                let attachments_strip: Option<gpui::Div> = if att_count == 0 {
                    None
                } else {
                    let managed_total = attachments.iter().filter(|a| a.is_managed_paste).count();
                    let mut managed_seen = 0usize;
                    let mut strip = div().relative().flex().items_center().gap_1().mr_1();
                    for (ai, att) in attachments.iter().take(2).enumerate() {
                        let thumb = if att.kind == TerminalAttachmentKind::Image {
                            self.get_or_load_attachment_thumb(&att.path)
                        } else {
                            None
                        };
                        let open_path = att.path.clone();
                        let hover_path = att.path.clone();
                        let is_card_open = !popover_open
                            && self.hovered_attachment_card.as_ref()
                                == Some(&(tab_id, att.path.clone()));
                        let chip_label = if att.is_managed_paste {
                            managed_seen += 1;
                            if managed_total <= 1 || managed_seen == 1 {
                                "粘贴的图片".to_string()
                            } else {
                                format!("粘贴的图片 {managed_seen}")
                            }
                        } else {
                            att.name.clone()
                        };

                        let chip_icon = ui_icon(
                            attachment_file_icon(&att.ext, att.kind),
                            12.0,
                            if is_card_open {
                                p.text_primary
                            } else {
                                p.text_secondary
                            },
                        );

                        let mut chip_wrap = div().relative().flex().items_center().child(
                            div()
                                .id(SharedString::from(format!(
                                    "pane-att-chip-{pane_tag}-{tab_id}-{ai}"
                                )))
                                .flex()
                                .items_center()
                                .gap_1p5()
                                .h(px(22.0))
                                .max_w(px(136.0))
                                .px_2()
                                .rounded(px(6.0))
                                .bg(if is_card_open {
                                    p.bg_hover
                                } else {
                                    p.bg_elevated
                                })
                                .border_1()
                                .border_color(if is_card_open {
                                    p.border_strong
                                } else {
                                    p.border
                                })
                                .cursor(CursorStyle::PointingHand)
                                .hover(move |s| s.bg(p.bg_hover).border_color(p.border_strong))
                                .on_hover(cx.listener(move |app, &hovered, _, cx| {
                                    if hovered {
                                        app.on_attachment_hover_enter(
                                            tab_id,
                                            hover_path.clone(),
                                            cx,
                                        );
                                    } else {
                                        app.on_attachment_hover_leave(
                                            tab_id,
                                            hover_path.clone(),
                                            cx,
                                        );
                                    }
                                }))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(move |app, _, _, cx| {
                                        app.hovered_attachment_card = None;
                                        app.open_terminal_attachment_on_right(
                                            tab_id,
                                            &open_path,
                                            cx,
                                        );
                                        cx.stop_propagation();
                                    }),
                                )
                                .child(chip_icon)
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(11.0))
                                        .font_weight(FontWeight::MEDIUM)
                                        .text_color(p.text_primary)
                                        .truncate()
                                        .child(chip_label),
                                ),
                        );

                        if is_card_open {
                            chip_wrap = chip_wrap.child(
                                deferred(
                                    anchored()
                                        .snap_to_window()
                                        .offset(point(px(-148.0), px(22.0)))
                                        .child(self.render_attachment_hover_card(
                                            tab_id,
                                            att,
                                            thumb,
                                            cx,
                                        )),
                                )
                                .with_priority(38),
                            );
                        }
                        strip = strip.child(chip_wrap);
                    }

                    // Compact overflow/manage button (shows `+N` when >2 attachments, or `▾` for actions).
                    strip = strip.child(
                        div()
                            .id(SharedString::from(format!(
                                "pane-att-more-{pane_tag}-{tab_id}"
                            )))
                            .flex()
                            .items_center()
                            .gap_0p5()
                            .h(px(22.0))
                            .px_1()
                            .rounded(px(5.0))
                            .cursor(CursorStyle::PointingHand)
                            .tooltip(ui_tooltip(
                                "管理全部终端附件",
                                format!("共 {att_count} 项 · 查看历史 / 批量清理"),
                                p,
                            ))
                            .bg(if popover_open {
                                p.bg_active
                            } else if att_count > 2 {
                                p.accent_bg
                            } else {
                                gpui::transparent_black()
                            })
                            .hover(move |s| s.bg(p.bg_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(move |app, _, _, cx| {
                                    app.new_tab_menu_open = false;
                                    app.context_menu = None;
                                    app.terminal_link_popover = None;
                                    app.hovered_attachment_card = None;
                                    if app.attachments_popover_tab == Some(tab_id) {
                                        app.attachments_popover_tab = None;
                                    } else {
                                        app.webview_host.borrow_mut().hide();
                                        app.attachments_popover_tab = Some(tab_id);
                                    }
                                    cx.notify();
                                    cx.stop_propagation();
                                }),
                            )
                            .when(att_count > 2, |this| {
                                this.child(
                                    div()
                                        .text_size(crate::theme::ui_px(9.5))
                                        .font_weight(FontWeight::SEMIBOLD)
                                        .text_color(p.accent)
                                        .child(format!("+{}", att_count - 2)),
                                )
                            })
                            .child(ui_icon(
                                UiIcon::ChevronDown,
                                10.5,
                                if popover_open || att_count > 2 {
                                    p.accent
                                } else {
                                    p.text_muted
                                },
                            )),
                    );

                    if popover_open {
                        strip = strip.child(
                            deferred(
                                anchored()
                                    .snap_to_window()
                                    .offset(point(px(-270.0), px(25.0)))
                                    .child(self.render_terminal_attachments_popover(
                                        tab_id,
                                        &attachments,
                                        cx,
                                    )),
                            )
                            .with_priority(36),
                        );
                    }
                    Some(strip)
                };

                let subheader = div()
                    .flex()
                    .items_center()
                    .justify_between()
                    .gap_2()
                    .h(px(26.0))
                    .min_h(px(26.0))
                    .px_2p5()
                    .bg(p.term_bg)
                    .border_b_1()
                    .border_color(p.border)
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .gap_1p5()
                            .min_w_0()
                            .flex_1()
                            .child(if let Some(ref drv) = brand_driver {
                                agent_brand_icon(drv, 12.5, p.text_secondary)
                            } else {
                                ui_icon(UiIcon::Terminal, 12.5, p.text_muted).into_any_element()
                            })
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(11.0))
                                    .font_weight(FontWeight::MEDIUM)
                                    .text_color(p.text_secondary)
                                    .truncate()
                                    .child(title),
                            )
                            .when(is_shell && !compact_wd.is_empty(), |this| {
                                this.child(
                                    div()
                                        .text_size(crate::theme::ui_px(10.0))
                                        .text_color(p.text_muted)
                                        .truncate()
                                        .child(format!("· {compact_wd}")),
                                )
                            }),
                    )
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .gap_0p5()
                            .flex_shrink_0()
                            .when_some(attachments_strip, |this, strip| this.child(strip))
                            .child(
                                div()
                                    .id(SharedString::from(format!(
                                        "pane-split-right-{pane_tag}-{tab_id}"
                                    )))
                                    .flex()
                                    .items_center()
                                    .justify_center()
                                    .w(px(22.0))
                                    .h(px(20.0))
                                    .rounded(px(4.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .tooltip(ui_tooltip("向右拆分终端", "", p))
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, window, cx| {
                                            app.split_terminal_right_from_tab(tab_id, window, cx);
                                            cx.stop_propagation();
                                        }),
                                    )
                                    .child(ui_icon(UiIcon::SplitPane, 12.0, p.text_muted)),
                            )
                            .child(
                                div()
                                    .id(SharedString::from(format!(
                                        "pane-close-tab-{pane_tag}-{tab_id}"
                                    )))
                                    .flex()
                                    .items_center()
                                    .justify_center()
                                    .w(px(22.0))
                                    .h(px(20.0))
                                    .rounded(px(4.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .tooltip(ui_tooltip("关闭选项卡", "⌘W", p))
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            app.close_tab_by_id(tab_id, cx);
                                            cx.stop_propagation();
                                        }),
                                    )
                                    .child(ui_icon(UiIcon::X, 11.5, p.text_muted)),
                            ),
                    );

                div()
                    .flex()
                    .flex_col()
                    .size_full()
                    .bg(p.term_bg)
                    .child(subheader)
                    .child(div().flex_1().min_h_0().w_full().child(tv))
                    .into_any_element()
            }
            TabViewSnapshot::File {
                tab_id,
                root_dir,
                rel_path,
                ext,
                content,
                editor,
                is_dirty,
                image_zoom,
                markdown_raw,
                markdown_mode,
                markdown_toc_open,
            } => self
                .render_file_preview(
                    tab_id,
                    &root_dir,
                    &rel_path,
                    &ext,
                    &content,
                    editor,
                    is_dirty,
                    image_zoom,
                    markdown_raw,
                    markdown_mode,
                    markdown_toc_open,
                    tab_idx,
                    pane_tag,
                    cx,
                )
                .into_any_element(),
            TabViewSnapshot::Diff {
                tab_id,
                rel_path,
                work_dir,
                lines,
            } => self
                .render_diff_preview(tab_id, &rel_path, &work_dir, &lines, pane_tag, cx)
                .into_any_element(),
            TabViewSnapshot::Web {
                tab_id,
                url,
                is_pdf,
                url_input,
            } => self
                .render_web_tab(
                    tab_id,
                    &url,
                    is_pdf,
                    url_input,
                    pane_tag,
                    allow_webview_sync,
                    cx,
                )
                .into_any_element(),
        }
    }

    /// Minimal ambient empty state (zero marketing card / zero tech-stack slogan clutter).
    fn render_welcome_canvas(&self, cx: &mut Context<Self>) -> gpui::Div {
        let p = self.palette;
        let work_dir = self.current_work_dir();
        div()
            .flex()
            .flex_col()
            .items_center()
            .justify_center()
            .size_full()
            .gap_3()
            .bg(p.bg_canvas)
            .child(
                div()
                    .text_size(px(28.0))
                    .text_color(p.border_strong)
                    .child("⬡"),
            )
            .child(
                div()
                    .flex()
                    .flex_wrap()
                    .items_center()
                    .justify_center()
                    .gap_2()
                    .child(subtle_hint_pill(
                        "empty-new-sess",
                        "⌘N",
                        "新建会话",
                        p,
                        cx.listener(|app, _, window, cx| {
                            let root = app.current_work_dir();
                            app.open_new_session_modal(root, window, cx);
                        }),
                    ))
                    .child(subtle_hint_pill(
                        "empty-new-shell",
                        "⌘T",
                        "新建终端",
                        p,
                        cx.listener(|app, _, window, cx| {
                            app.open_shell_tab(None, None, window, cx);
                        }),
                    ))
                    .child(subtle_hint_pill(
                        "empty-cmdk",
                        "⌘K",
                        "命令面板",
                        p,
                        cx.listener(|app, _, window, cx| {
                            app.open_command_palette(false, window, cx);
                        }),
                    ))
                    .child(subtle_hint_pill(
                        "empty-settings",
                        "⌘,",
                        "设置",
                        p,
                        cx.listener(|app, _, _, cx| {
                            app.open_settings(None, cx);
                        }),
                    )),
            )
            .child(
                div()
                    .text_size(crate::theme::ui_px(11.0))
                    .text_color(p.text_muted)
                    .child(work_dir),
            )
    }

    /// Sleeping pane overlay for idle-reaped background PTY tabs.
    fn render_hibernated_terminal_overlay(
        &self,
        tab_id: u64,
        label: &str,
        is_agent: bool,
        pane_tag: &'static str,
        cx: &mut Context<Self>,
    ) -> gpui::Div {
        let p = self.palette;
        let sleep_mins = self.prefs.idle_terminal_sleep_mins.max(1);
        div()
            .flex()
            .items_center()
            .justify_center()
            .size_full()
            .bg(p.bg_canvas)
            .child(
                div()
                    .flex()
                    .flex_col()
                    .items_center()
                    .gap_2p5()
                    .px_6()
                    .py_5()
                    .rounded(px(10.0))
                    .bg(p.bg_sidebar)
                    .border_1()
                    .border_color(p.border)
                    .child(ui_icon(UiIcon::Moon, 24.0, p.text_muted))
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(13.5))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(p.text_primary)
                            .child(format!("{label} · 终端已自动休眠释放内存")),
                    )
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(11.5))
                            .text_color(p.text_muted)
                            .child(if is_agent {
                                format!(
                                    "空闲超过 {sleep_mins} 分钟已回收底层 CLI 进程，原生会话 ID 与历史已完整保留"
                                )
                            } else {
                                format!(
                                    "空闲超过 {sleep_mins} 分钟已回收后台 Shell 进程，工作目录已保留"
                                )
                            }),
                    )
                    .child(
                        div()
                            .id(SharedString::from(format!("wake-tab-{pane_tag}-{tab_id}")))
                            .mt_1()
                            .px_3()
                            .py_1p5()
                            .rounded(px(6.0))
                            .bg(p.accent)
                            .text_color(p.bg_canvas)
                            .text_size(crate::theme::ui_px(12.0))
                            .font_weight(FontWeight::MEDIUM)
                            .cursor(CursorStyle::PointingHand)
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(move |app, _, window, cx| {
                                    app.wake_hibernated_tab(tab_id, window, cx);
                                }),
                            )
                            .child("▶ 点击或按 Enter 秒级恢复"),
                    ),
            )
    }

    fn render_agent_landing_card(
        &self,
        member_name: &str,
        pane_tag: &'static str,
        cx: &mut Context<Self>,
    ) -> gpui::Div {
        let p = self.palette;
        let member = self
            .session_status
            .as_ref()
            .and_then(|s| s.members.iter().find(|m| m.name == member_name))
            .cloned();
        let sess_root = self
            .active_session()
            .map(|s| s.repo_root.clone())
            .unwrap_or_default();
        let work_dir = member
            .as_ref()
            .map(|m| m.effective_work_dir(&sess_root))
            .unwrap_or(sess_root);
        let driver = member
            .as_ref()
            .map(|m| m.driver.clone())
            .unwrap_or_else(|| "agy".to_string());
        let model = member
            .as_ref()
            .map(|m| {
                if m.model.is_empty() {
                    "默认模型".to_string()
                } else {
                    m.model.clone()
                }
            })
            .unwrap_or_else(|| "默认模型".to_string());
        let is_coord = member.as_ref().map(|m| m.is_coord()).unwrap_or(false);
        let is_working = member
            .as_ref()
            .map(|m| !m.is_coord() && m.state.trim().eq_ignore_ascii_case("working"))
            .unwrap_or(false);
        let active_turn_id = member
            .as_ref()
            .map(|m| m.active_turn_id.trim().to_string())
            .unwrap_or_default();
        let takeover_key = format!("{}:{member_name}", self.active_session_id);
        let takeover_busy = self.pending_takeovers.contains(&takeover_key);
        let m_for_launch = member_name.to_string();
        let m_for_takeover = member_name.to_string();
        let wd_for_shell = work_dir.clone();

        if is_working {
            let recent_events = recent_member_turn_events(&self.turn_events, member_name, 16);
            let mut stream_box = div()
                .id(SharedString::from(format!("landing-live-events-{pane_tag}")))
                .flex()
                .flex_col()
                .gap_1()
                .max_h(px(210.0))
                .overflow_y_scroll()
                .p_2p5()
                .rounded(px(6.0))
                .bg(p.bg_canvas)
                .border_1()
                .border_color(p.border)
                .child(
                    div()
                        .flex()
                        .items_center()
                        .justify_between()
                        .pb_1()
                        .border_b_1()
                        .border_color(p.border)
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(11.0))
                                .font_weight(FontWeight::SEMIBOLD)
                                .text_color(p.accent)
                                .child(if active_turn_id.is_empty() {
                                    "⚡ 后台无头执行实时流".to_string()
                                } else {
                                    format!("⚡ 后台无头执行实时流 · Turn {active_turn_id}")
                                }),
                        )
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(10.5))
                                .text_color(p.text_muted)
                                .child(format!("最近 {} 条事件", recent_events.len())),
                        ),
                );

            if recent_events.is_empty() {
                stream_box = stream_box.child(
                    div()
                        .py_2()
                        .text_size(crate::theme::ui_px(11.5))
                        .text_color(p.text_muted)
                        .child("正在等待后台无头执行推送 Thinking / Tool 实时事件..."),
                );
            } else {
                for ev in recent_events {
                    let (icon, color) = match ev.kind.trim().to_ascii_lowercase().as_str() {
                        "thinking" => ("💭", p.text_muted),
                        "tool_call" | "tool" => ("🔧", p.info),
                        "tool_result" => ("✓", p.success),
                        "error" | "failed" => ("✗", p.danger),
                        "quota_halt" => ("⚠", p.warning),
                        "turn_start" => ("▶", p.accent),
                        "turn_end" => ("■", p.text_muted),
                        _ => ("📝", p.text_secondary),
                    };
                    let text = if !ev.summary.trim().is_empty() {
                        ev.summary.trim().to_string()
                    } else {
                        ev.detail
                            .lines()
                            .next()
                            .unwrap_or("")
                            .trim()
                            .to_string()
                    };
                    stream_box = stream_box.child(
                        div()
                            .flex()
                            .items_start()
                            .gap_1p5()
                            .text_size(crate::theme::ui_px(11.0))
                            .child(
                                div()
                                    .font_family(SharedString::from("Menlo"))
                                    .text_size(crate::theme::ui_px(10.0))
                                    .text_color(p.text_muted)
                                    .child(format_relative_ts(ev.created_at)),
                            )
                            .child(div().text_color(color).child(icon))
                            .child(
                                div()
                                    .flex_1()
                                    .min_w_0()
                                    .text_color(p.text_secondary)
                                    .truncate()
                                    .child(text),
                            ),
                    );
                }
            }

            return div()
                .flex()
                .items_center()
                .justify_center()
                .size_full()
                .p_6()
                .child(
                    div()
                        .flex()
                        .flex_col()
                        .gap_3()
                        .w(px(640.0))
                        .max_w_full()
                        .p_5()
                        .rounded(px(10.0))
                        .bg(p.bg_sidebar)
                        .border_1()
                        .border_color(p.warning)
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .justify_between()
                                .gap_2()
                                .child(
                                    div()
                                        .flex()
                                        .items_center()
                                        .gap_2()
                                        .child(
                                            div()
                                                .text_size(crate::theme::ui_px(16.0))
                                                .font_weight(FontWeight::BOLD)
                                                .text_color(p.text_primary)
                                                .child(format!("@{member_name}")),
                                        )
                                        .child(
                                            div()
                                                .px_2()
                                                .py(px(2.0))
                                                .rounded(px(999.0))
                                                .bg(p.warning_bg)
                                                .border_1()
                                                .border_color(p.warning)
                                                .text_color(p.warning)
                                                .text_size(crate::theme::ui_px(11.0))
                                                .font_weight(FontWeight::SEMIBOLD)
                                                .child("⚡ 正在后台无头执行中"),
                                        ),
                                )
                                .child(
                                    div()
                                        .px_2()
                                        .py(px(2.0))
                                        .rounded(px(999.0))
                                        .bg(p.accent_bg)
                                        .text_color(p.accent)
                                        .text_size(crate::theme::ui_px(10.5))
                                        .child(format!("{driver} · {model}")),
                                ),
                        )
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(12.0))
                                .text_color(p.text_secondary)
                                .child("后台无头轮次正在同步输出；可直接打开原生 CLI 查看历史（不中断后台任务），或一键中断当前轮次并无缝接管原生 CLI（自动保留最新会话并恢复共驾唤醒）。"),
                        )
                        .child(stream_box)
                        .child(
                            div()
                                .p_2()
                                .rounded(px(6.0))
                                .bg(p.bg_canvas)
                                .border_1()
                                .border_color(p.border)
                                .text_size(crate::theme::ui_px(11.0))
                                .text_color(p.text_muted)
                                .truncate()
                                .child(format!("真实工作树目录: {work_dir}")),
                        )
                        .child(
                            div()
                                .flex()
                                .flex_wrap()
                                .items_center()
                                .gap_2()
                                .pt_1()
                                .child(
                                    div()
                                        .id(SharedString::from(format!(
                                            "btn-landing-launch-agent-{pane_tag}"
                                        )))
                                        .px_3()
                                        .py_1p5()
                                        .rounded(px(6.0))
                                        .bg(if takeover_busy {
                                            p.bg_elevated
                                        } else {
                                            p.accent
                                        })
                                        .when(takeover_busy, |this| {
                                            this.border_1().border_color(p.border)
                                        })
                                        .text_color(if takeover_busy {
                                            p.text_muted
                                        } else {
                                            p.bg_canvas
                                        })
                                        .text_size(crate::theme::ui_px(12.0))
                                        .font_weight(FontWeight::SEMIBOLD)
                                        .cursor(if takeover_busy {
                                            CursorStyle::Arrow
                                        } else {
                                            CursorStyle::PointingHand
                                        })
                                        .when(!takeover_busy, |this| {
                                            this.on_mouse_down(
                                                MouseButton::Left,
                                                cx.listener(move |app, _, window, cx| {
                                                    app.launch_or_stop_agent_terminal(
                                                        &m_for_launch,
                                                        window,
                                                        cx,
                                                    );
                                                }),
                                            )
                                        })
                                        .child("▶ 直接打开原生 CLI"),
                                )
                                .child(
                                    div()
                                        .id(SharedString::from(format!(
                                            "btn-landing-interrupt-takeover-{pane_tag}"
                                        )))
                                        .px_3()
                                        .py_1p5()
                                        .rounded(px(6.0))
                                        .bg(p.warning_bg)
                                        .border_1()
                                        .border_color(p.warning)
                                        .text_color(p.warning)
                                        .text_size(crate::theme::ui_px(12.0))
                                        .font_weight(FontWeight::SEMIBOLD)
                                        .cursor(if takeover_busy {
                                            CursorStyle::Arrow
                                        } else {
                                            CursorStyle::PointingHand
                                        })
                                        .when(!takeover_busy, |this| {
                                            this.on_mouse_down(
                                                MouseButton::Left,
                                                cx.listener(move |app, _, window, cx| {
                                                    app.interrupt_and_launch_agent_terminal(
                                                        &m_for_takeover,
                                                        window,
                                                        cx,
                                                    );
                                                }),
                                            )
                                        })
                                        .child(if takeover_busy {
                                            "⏳ 正在中断并接管原生 CLI..."
                                        } else {
                                            "⚡ 中断无头轮次并接管原生 CLI"
                                        }),
                                )
                                .child(
                                    div()
                                        .id(SharedString::from(format!(
                                            "btn-landing-open-shell-{pane_tag}"
                                        )))
                                        .px_3()
                                        .py_1p5()
                                        .rounded(px(6.0))
                                        .bg(p.bg_elevated)
                                        .border_1()
                                        .border_color(p.border_strong)
                                        .text_color(p.text_primary)
                                        .text_size(crate::theme::ui_px(12.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, window, cx| {
                                                app.open_shell_tab(
                                                    Some(wd_for_shell.clone()),
                                                    None,
                                                    window,
                                                    cx,
                                                );
                                            }),
                                        )
                                        .child("⌘ 在此目录开 Shell"),
                                ),
                        ),
                );
        }

        div()
            .flex()
            .items_center()
            .justify_center()
            .size_full()
            .p_6()
            .child(
                div()
                    .flex()
                    .flex_col()
                    .gap_3()
                    .w(px(500.0))
                    .p_5()
                    .rounded(px(10.0))
                    .bg(p.bg_sidebar)
                    .border_1()
                    .border_color(p.border)
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .justify_between()
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(15.0))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .text_color(p.text_primary)
                                    .child(format!("@{member_name}")),
                            )
                            .child(
                                div()
                                    .px_2()
                                    .py(px(2.0))
                                    .rounded(px(999.0))
                                    .bg(p.accent_bg)
                                    .text_color(p.accent)
                                    .text_size(crate::theme::ui_px(10.5))
                                    .child(format!("{driver} · {model}")),
                            ),
                    )
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(12.0))
                            .text_color(p.text_secondary)
                            .child(if is_coord {
                                "按需启动 @coord 原生 CLI（不抢占外部运行中的协调官会话）。"
                            } else {
                                "按需启动原生 CLI 并自动接入共驾唤醒（10s 人工输入防冲突保护）。"
                            }),
                    )
                    .child(
                        div()
                            .p_2()
                            .rounded(px(6.0))
                            .bg(p.bg_canvas)
                            .border_1()
                            .border_color(p.border)
                            .text_size(crate::theme::ui_px(11.0))
                            .text_color(p.text_muted)
                            .truncate()
                            .child(work_dir),
                    )
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .gap_2()
                            .pt_1()
                            .child(
                                div()
                                    .id(SharedString::from(format!(
                                        "btn-landing-launch-agent-{pane_tag}"
                                    )))
                                    .px_3()
                                    .py_1p5()
                                    .rounded(px(6.0))
                                    .bg(if takeover_busy {
                                        p.bg_elevated
                                    } else {
                                        p.accent
                                    })
                                    .text_color(if takeover_busy {
                                        p.text_muted
                                    } else {
                                        p.bg_canvas
                                    })
                                    .text_size(crate::theme::ui_px(12.0))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .cursor(if takeover_busy {
                                        CursorStyle::Arrow
                                    } else {
                                        CursorStyle::PointingHand
                                    })
                                    .when(!takeover_busy, |this| {
                                        this.on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, window, cx| {
                                                app.launch_or_stop_agent_terminal(
                                                    &m_for_launch,
                                                    window,
                                                    cx,
                                                );
                                            }),
                                        )
                                    })
                                    .child(if takeover_busy {
                                        "⏳ 正在中断接管中..."
                                    } else {
                                        "▶ 启动原生 CLI 终端"
                                    }),
                            )
                            .child(
                                div()
                                    .id(SharedString::from(format!(
                                        "btn-landing-open-shell-{pane_tag}"
                                    )))
                                    .px_3()
                                    .py_1p5()
                                    .rounded(px(6.0))
                                    .bg(p.bg_elevated)
                                    .border_1()
                                    .border_color(p.border_strong)
                                    .text_color(p.text_primary)
                                    .text_size(crate::theme::ui_px(12.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, window, cx| {
                                            app.open_shell_tab(
                                                Some(wd_for_shell.clone()),
                                                None,
                                                window,
                                                cx,
                                            );
                                        }),
                                    )
                                    .child("⌘ 在此目录开 Shell"),
                            ),
                    ),
            )
    }

    #[allow(clippy::too_many_arguments)]
    fn render_file_preview(
        &mut self,
        tab_id: u64,
        root_dir: &str,
        rel_path: &str,
        ext: &str,
        content: &FilePreviewContent,
        editor: Option<gpui::Entity<crate::code_editor::CodeEditorView>>,
        is_dirty: bool,
        image_zoom: f32,
        markdown_raw: bool,
        markdown_mode: MarkdownViewMode,
        markdown_toc_open: bool,
        tab_idx: usize,
        pane_tag: &'static str,
        cx: &mut Context<Self>,
    ) -> gpui::Div {
        let p = self.palette;
        let find_q = if self.find_bar_open {
            self.find_query_input.read(cx).text().trim().to_lowercase()
        } else {
            String::new()
        };
        let target_hl_line = self
            .highlighted_file_line
            .as_ref()
            .filter(|(path, _)| path == rel_path)
            .map(|(_, line)| *line);

        let header_icon = match content {
            FilePreviewContent::Markdown { .. } => UiIcon::BookOpen,
            FilePreviewContent::Image { .. } => UiIcon::Image,
            FilePreviewContent::Pdf { .. } => UiIcon::FileText,
            _ => UiIcon::FileCode,
        };

        let mut header = div()
            .flex()
            .items_center()
            .gap_2()
            .px_3()
            .py_1p5()
            .bg(p.bg_sidebar)
            .border_b_1()
            .border_color(p.border)
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .flex_1()
                    .min_w_0()
                    .child(ui_icon(header_icon, 14.0, p.text_muted))
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(12.5))
                            .font_weight(FontWeight::MEDIUM)
                            .text_color(p.text_primary)
                            .truncate()
                            .child(rel_path.to_string()),
                    )
                    .when_some(target_hl_line, |this, ln| {
                        this.child(
                            div()
                                .px_1p5()
                                .py(px(1.0))
                                .rounded(px(4.0))
                                .bg(p.accent_bg)
                                .text_size(crate::theme::ui_px(10.5))
                                .text_color(p.accent)
                                .child(format!(":{ln}")),
                        )
                    }),
            );

        match content {
            FilePreviewContent::Code {
                language,
                raw_text,
                highlighted,
                truncated,
                ..
            } => {
                // CSV / TSV aligned table preview (toggleable back to raw code!)
                let is_delimited = ext == "csv" || ext == "tsv";
                if is_delimited && !markdown_raw {
                    let delim = if ext == "tsv" { '\t' } else { ',' };
                    let table = parse_delimited_table(raw_text, delim, 500, 40);
                    header = header.child(
                        div()
                            .flex()
                            .items_center()
                            .gap_2()
                            .text_size(crate::theme::ui_px(11.0))
                            .text_color(p.text_muted)
                            .child(format!(
                                "{} · {} 行 × {} 列",
                                ext.to_uppercase(),
                                table.rows.len(),
                                table.headers.len()
                            ))
                            .when(table.truncated_rows || *truncated, |this| {
                                this.child(div().text_color(p.warning).child("(已安全截断)"))
                            })
                            .child(
                                div()
                                    .id(SharedString::from(format!("csv-raw-toggle-{pane_tag}")))
                                    .px_2()
                                    .py(px(2.0))
                                    .rounded(px(5.0))
                                    .bg(p.bg_elevated)
                                    .border_1()
                                    .border_color(p.border_strong)
                                    .cursor(CursorStyle::PointingHand)
                                    .text_size(crate::theme::ui_px(11.0))
                                    .text_color(p.text_primary)
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            let k = app.active_tab_key();
                                            if let Some(set) = app.session_tabs.get_mut(&k) {
                                                if let Some(tab) = set.tabs.get_mut(tab_idx) {
                                                    if let TabKind::FilePreview {
                                                        markdown_raw, ..
                                                    } = &mut tab.kind
                                                    {
                                                        *markdown_raw = !*markdown_raw;
                                                    }
                                                }
                                            }
                                            cx.notify();
                                        }),
                                    )
                                    .child("查看源码"),
                            ),
                    );

                    // Compute aligned pixel width per column from headers + sample rows.
                    let col_widths: Vec<f32> = (0..table.headers.len())
                        .map(|c_idx| {
                            let mut max_chars = table.headers[c_idx].chars().count();
                            for r in table.rows.iter().take(60) {
                                if let Some(val) = r.get(c_idx) {
                                    max_chars = max_chars.max(val.chars().count());
                                }
                            }
                            ((max_chars.clamp(4, 34) as f32) * 8.0 + 18.0).clamp(64.0, 280.0)
                        })
                        .collect();

                    let csv_surface: PreviewSurfaceId = (tab_id, pane_tag, "csv");
                    let csv_fh = self.ensure_preview_surface(csv_surface, cx);
                    let mut csv_rec = self.begin_preview_recorder(csv_surface, p.term_selection);

                    let mut header_row = div()
                        .flex()
                        .items_center()
                        .bg(p.bg_sidebar)
                        .border_b_1()
                        .border_color(p.border_strong)
                        .font_weight(FontWeight::SEMIBOLD)
                        .text_size(crate::theme::ui_px(11.5))
                        .text_color(p.text_primary)
                        .child(
                            div()
                                .w(px(44.0))
                                .min_w(px(44.0))
                                .px_2()
                                .py_1()
                                .text_right()
                                .text_color(p.text_muted)
                                .border_r_1()
                                .border_color(p.border)
                                .child("#"),
                        );
                    let h_len = table.headers.len();
                    for (c_idx, h_text) in table.headers.iter().enumerate() {
                        let cw = col_widths.get(c_idx).copied().unwrap_or(120.0);
                        let sep = if c_idx + 1 < h_len { "\t" } else { "\n" };
                        let cell_el = csv_rec.push_plain(h_text.clone(), sep, String::new());
                        header_row = header_row.child(
                            div()
                                .w(px(cw))
                                .min_w(px(cw))
                                .px_2()
                                .py_1()
                                .border_r_1()
                                .border_color(p.border)
                                .truncate()
                                .child(cell_el),
                        );
                    }

                    let mut table_scroll = attach_preview_selection_handlers(
                        div()
                            .id(SharedString::from(format!("csv-table-scroll-{pane_tag}")))
                            .flex()
                            .flex_col()
                            .flex_1()
                            .min_h_0()
                            .overflow_scroll()
                            .font_family(SharedString::from("Menlo"))
                            .text_size(crate::theme::ui_px(11.5))
                            .child(header_row),
                        csv_surface,
                        csv_fh,
                        pane_tag == "secondary",
                        Some(raw_text.clone()),
                        None,
                        cx,
                    );

                    let mut matched_row_idx = 0usize;
                    let total_csv_matches = if !find_q.is_empty() {
                        table
                            .rows
                            .iter()
                            .filter(|r| {
                                r.iter().any(|cell| cell.to_lowercase().contains(&find_q))
                            })
                            .count()
                    } else {
                        0
                    };
                    let active_hit_ord = if total_csv_matches > 0 {
                        Some(self.find_match_index % total_csv_matches)
                    } else {
                        None
                    };

                    for (r_idx, row_vals) in table.rows.iter().enumerate() {
                        let is_hit = !find_q.is_empty()
                            && row_vals
                                .iter()
                                .any(|cell| cell.to_lowercase().contains(&find_q));
                        let is_active_hit = if is_hit {
                            let hit = active_hit_ord == Some(matched_row_idx);
                            matched_row_idx += 1;
                            hit
                        } else {
                            false
                        };
                        let row_bg = if is_active_hit {
                            p.accent_bg
                        } else if is_hit {
                            p.warning_bg
                        } else if r_idx % 2 == 1 {
                            p.bg_sidebar
                        } else {
                            gpui::transparent_black()
                        };

                        let mut tr = div()
                            .flex()
                            .items_center()
                            .bg(row_bg)
                            .border_b_1()
                            .border_color(p.border)
                            .text_color(p.text_primary)
                            .child(
                                div()
                                    .w(px(44.0))
                                    .min_w(px(44.0))
                                    .px_2()
                                    .py(px(3.0))
                                    .text_right()
                                    .text_color(p.text_muted)
                                    .border_r_1()
                                    .border_color(p.border)
                                    .child(format!("{}", r_idx + 1)),
                            );
                        let r_len = row_vals.len();
                        for (c_idx, val) in row_vals.iter().enumerate() {
                            let cw = col_widths.get(c_idx).copied().unwrap_or(120.0);
                            let sep = if c_idx + 1 < r_len { "\t" } else { "\n" };
                            let cell_el = csv_rec.push_plain(val.clone(), sep, String::new());
                            tr = tr.child(
                                div()
                                    .w(px(cw))
                                    .min_w(px(cw))
                                    .px_2()
                                    .py(px(3.0))
                                    .border_r_1()
                                    .border_color(p.border)
                                    .truncate()
                                    .child(cell_el),
                            );
                        }
                        table_scroll = table_scroll.child(tr);
                    }

                    return div()
                        .flex()
                        .flex_col()
                        .size_full()
                        .child(header.child(pane_split_and_close_btns(tab_id, pane_tag, p, cx)))
                        .child(table_scroll);
                }

                let is_editor_read_only = editor
                    .as_ref()
                    .is_some_and(|ed| ed.read(cx).is_read_only());
                let line_count_display = editor
                    .as_ref()
                    .map(|ed| ed.read(cx).line_count())
                    .unwrap_or_else(|| highlighted.len());
                let cur_wrap = self.prefs.editor_word_wrap;
                let wrap_btn = editor.is_some().then(|| {
                    div()
                        .id(SharedString::from(format!("code-wrap-btn-{pane_tag}-{tab_id}")))
                        .flex()
                        .items_center()
                        .gap_1()
                        .px_2()
                        .py(px(2.5))
                        .rounded(px(5.0))
                        .cursor(CursorStyle::PointingHand)
                        .tooltip(ui_tooltip(
                            if cur_wrap {
                                "关闭自动折行（切换为横向滚动至行尾）"
                            } else {
                                "开启自动折行（按面板宽度自动换行）"
                            },
                            "",
                            p,
                        ))
                        .bg(if cur_wrap { p.accent_bg } else { p.bg_elevated })
                        .border_1()
                        .border_color(if cur_wrap { p.accent } else { p.border })
                        .text_size(crate::theme::ui_px(11.0))
                        .text_color(if cur_wrap {
                            p.accent
                        } else {
                            p.text_secondary
                        })
                        .hover(move |s| s.bg(if cur_wrap { p.accent_bg } else { p.bg_hover }))
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                app.set_editor_word_wrap(!cur_wrap, cx);
                            }),
                        )
                        .child(if cur_wrap { "折行: 开" } else { "折行: 关" })
                });
                let save_btn = (editor.is_some() && !is_editor_read_only).then(|| {
                    div()
                        .id(SharedString::from(format!("code-save-btn-{pane_tag}-{tab_id}")))
                        .flex()
                        .items_center()
                        .gap_1()
                        .px_2()
                        .py(px(2.5))
                        .rounded(px(5.0))
                        .cursor(CursorStyle::PointingHand)
                        .tooltip(ui_tooltip("保存修改到磁盘", "⌘S", p))
                        .bg(if is_dirty { p.accent } else { p.bg_elevated })
                        .border_1()
                        .border_color(if is_dirty { p.accent } else { p.border })
                        .text_size(crate::theme::ui_px(11.0))
                        .font_weight(if is_dirty {
                            FontWeight::SEMIBOLD
                        } else {
                            FontWeight::NORMAL
                        })
                        .text_color(if is_dirty {
                            p.bg_canvas
                        } else {
                            p.text_secondary
                        })
                        .hover(move |s| s.bg(if is_dirty { p.accent } else { p.bg_hover }))
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                app.save_file_tab_by_id(tab_id, cx);
                            }),
                        )
                        .child(if is_dirty { "保存 ●" } else { "已保存" })
                });
                let cursor_info = editor.as_ref().map(|ed| {
                    let (ln, col) = ed.read(cx).cursor_line_col();
                    format!("行 {ln}, 列 {col}")
                });

                header = header.child(
                    div()
                        .flex()
                        .items_center()
                        .gap_2()
                        .text_size(crate::theme::ui_px(11.0))
                        .text_color(p.text_muted)
                        .when_some(cursor_info, |this, ci| this.child(ci))
                        .child(format!("{language} · {line_count_display} 行"))
                        .when(*truncated, |this| {
                            this.child(div().text_color(p.warning).child("(已截断 512KB · 只读)"))
                        })
                        .when(is_delimited, |this| {
                            this.child(
                                div()
                                    .id(SharedString::from(format!("csv-tbl-toggle-{pane_tag}")))
                                    .px_2()
                                    .py(px(2.0))
                                    .rounded(px(5.0))
                                    .bg(p.bg_elevated)
                                    .border_1()
                                    .border_color(p.border_strong)
                                    .cursor(CursorStyle::PointingHand)
                                    .text_size(crate::theme::ui_px(11.0))
                                    .text_color(p.text_primary)
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            let k = app.active_tab_key();
                                            if let Some(set) = app.session_tabs.get_mut(&k) {
                                                if let Some(tab) = set.tabs.get_mut(tab_idx) {
                                                    if let TabKind::FilePreview {
                                                        markdown_raw, ..
                                                    } = &mut tab.kind
                                                    {
                                                        *markdown_raw = !*markdown_raw;
                                                    }
                                                }
                                            }
                                            cx.notify();
                                        }),
                                    )
                                    .child("表格视图"),
                            )
                        })
                        .when_some(wrap_btn, |this, btn| this.child(btn))
                        .when_some(save_btn, |this, btn| this.child(btn)),
                );

                if let Some(ed) = editor {
                    return div()
                        .flex()
                        .flex_col()
                        .size_full()
                        .min_h_0()
                        .child(header.child(pane_split_and_close_btns(tab_id, pane_tag, p, cx)))
                        .child(div().flex_1().min_h_0().w_full().child(ed));
                }

                let match_lines = if !find_q.is_empty() {
                    collect_case_insensitive_matches(raw_text.lines().take(1500), &find_q)
                } else {
                    Vec::new()
                };
                let active_match_line = if match_lines.is_empty() {
                    None
                } else {
                    Some(match_lines[self.find_match_index % match_lines.len()] + 1)
                };

                let mut code_body = div()
                    .id(SharedString::from(format!("code-preview-scroll-{pane_tag}")))
                    .flex()
                    .flex_col()
                    .flex_1()
                    .min_h_0()
                    .overflow_y_scroll()
                    .when(pane_tag == "primary", |this| {
                        this.track_scroll(self.code_scroll_handle())
                    })
                    .p_2()
                    .font_family(SharedString::from("Menlo"))
                    .text_size(crate::theme::ui_px(12.5));

                for line in highlighted.iter().take(1500) {
                    let is_jump_target = target_hl_line == Some(line.line_no);
                    let is_find_active = active_match_line == Some(line.line_no);
                    let is_find_hit = !find_q.is_empty()
                        && match_lines.binary_search(&(line.line_no - 1)).is_ok();
                    let row_bg = if is_jump_target || is_find_active {
                        p.accent_bg
                    } else if is_find_hit {
                        p.warning_bg
                    } else {
                        gpui::transparent_black()
                    };

                    let mut row = div()
                        .flex()
                        .items_start()
                        .gap_3()
                        .bg(row_bg)
                        .when(is_jump_target || is_find_active, |this| {
                            this.border_l_2().border_color(p.accent)
                        })
                        .line_height(px(19.0));
                    row = row.child(
                        div()
                            .w(px(44.0))
                            .min_w(px(44.0))
                            .text_right()
                            .font_weight(if is_jump_target {
                                FontWeight::BOLD
                            } else {
                                FontWeight::NORMAL
                            })
                            .text_color(if is_jump_target {
                                p.accent
                            } else {
                                p.text_muted
                            })
                            .child(format!("{}", line.line_no)),
                    );
                    let mut spans_row = div().flex().flex_wrap().flex_1().min_w_0();
                    if line.spans.is_empty() {
                        spans_row = spans_row.child(" ");
                    } else {
                        for sp in &line.spans {
                            spans_row = spans_row
                                .child(div().text_color(sp.color).child(sp.text.clone()));
                        }
                    }
                    code_body = code_body.child(row.child(spans_row));
                }

                div()
                    .flex()
                    .flex_col()
                    .size_full()
                    .child(header.child(pane_split_and_close_btns(tab_id, pane_tag, p, cx)))
                    .child(code_body)
            }

            FilePreviewContent::Markdown {
                raw_text,
                doc,
                highlighted_source,
                truncated,
                ..
            } => {
                let has_toc = !doc.toc.is_empty();
                let show_toc = has_toc && markdown_toc_open && markdown_mode != MarkdownViewMode::Source;
                let raw_for_copy = raw_text.clone();
                let is_md_editor_read_only = editor
                    .as_ref()
                    .is_some_and(|ed| ed.read(cx).is_read_only());

                let mode_pill = |id_suffix: &'static str,
                                 icon: UiIcon,
                                 label: &'static str,
                                 target_mode: MarkdownViewMode| {
                    let active = markdown_mode == target_mode;
                    div()
                        .id(SharedString::from(format!("md-mode-{id_suffix}-{pane_tag}")))
                        .flex()
                        .items_center()
                        .gap_1()
                        .px_2()
                        .py(px(2.5))
                        .rounded(px(4.0))
                        .cursor(CursorStyle::PointingHand)
                        .bg(if active {
                            p.bg_active
                        } else {
                            gpui::transparent_black()
                        })
                        .hover(move |s| s.bg(if active { p.bg_active } else { p.bg_hover }))
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                let k = app.active_tab_key();
                                if let Some(set) = app.session_tabs.get_mut(&k) {
                                    if let Some(tab) = set.tabs.get_mut(tab_idx) {
                                        if let TabKind::FilePreview { markdown_mode, .. } =
                                            &mut tab.kind
                                        {
                                            *markdown_mode = target_mode;
                                        }
                                    }
                                }
                                cx.notify();
                            }),
                        )
                        .child(ui_icon(
                            icon,
                            12.0,
                            if active { p.text_primary } else { p.text_muted },
                        ))
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(11.0))
                                .font_weight(if active {
                                    FontWeight::MEDIUM
                                } else {
                                    FontWeight::NORMAL
                                })
                                .text_color(if active {
                                    p.text_primary
                                } else {
                                    p.text_secondary
                                })
                                .child(label),
                        )
                };

                header = header.child(
                    div()
                        .flex()
                        .items_center()
                        .gap_2()
                        .flex_shrink_0()
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(11.0))
                                .text_color(p.text_muted)
                                .child(format!("{} 字 · 约 {} 分钟", doc.word_count, doc.reading_mins)),
                        )
                        .when(*truncated, |this| {
                            this.child(
                                div()
                                    .text_size(crate::theme::ui_px(11.0))
                                    .text_color(p.warning)
                                    .child("(已截断)"),
                            )
                        })
                        // 3-state view mode segmented switcher: Reading | Split | Source
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .p(px(2.0))
                                .rounded(px(6.0))
                                .bg(p.bg_canvas)
                                .border_1()
                                .border_color(p.border)
                                .child(mode_pill("read", UiIcon::BookOpen, "阅读", MarkdownViewMode::Reading))
                                .child(mode_pill("split", UiIcon::Columns, "分栏", MarkdownViewMode::Split))
                                .child(mode_pill("src", UiIcon::Code, "源码", MarkdownViewMode::Source)),
                        )
                        .when(has_toc && markdown_mode != MarkdownViewMode::Source, |this| {
                            this.child(
                                div()
                                    .id(SharedString::from(format!("md-toc-toggle-{pane_tag}")))
                                    .flex()
                                    .items_center()
                                    .gap_1()
                                    .px_2()
                                    .py(px(3.0))
                                    .rounded(px(5.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .tooltip(ui_tooltip("展开或隐藏文档大纲目录", "", p))
                                    .bg(if markdown_toc_open {
                                        p.bg_active
                                    } else {
                                        p.bg_elevated
                                    })
                                    .border_1()
                                    .border_color(p.border)
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            let k = app.active_tab_key();
                                            if let Some(set) = app.session_tabs.get_mut(&k) {
                                                if let Some(tab) = set.tabs.get_mut(tab_idx) {
                                                    if let TabKind::FilePreview {
                                                        markdown_toc_open, ..
                                                    } = &mut tab.kind
                                                    {
                                                        *markdown_toc_open = !*markdown_toc_open;
                                                    }
                                                }
                                            }
                                            cx.notify();
                                        }),
                                    )
                                    .child(ui_icon(
                                        UiIcon::ListTree,
                                        12.5,
                                        if markdown_toc_open {
                                            p.text_primary
                                        } else {
                                            p.text_muted
                                        },
                                    ))
                                    .child(
                                        div()
                                            .text_size(crate::theme::ui_px(11.0))
                                            .text_color(if markdown_toc_open {
                                                p.text_primary
                                            } else {
                                                p.text_secondary
                                            })
                                            .child("目录"),
                                    ),
                            )
                        })
                        .when(editor.is_some() && markdown_mode != MarkdownViewMode::Reading, |this| {
                            let cur_wrap = self.prefs.editor_word_wrap;
                            this.child(
                                div()
                                    .id(SharedString::from(format!("md-wrap-btn-{pane_tag}-{tab_id}")))
                                    .flex()
                                    .items_center()
                                    .gap_1()
                                    .px_2()
                                    .py(px(3.0))
                                    .rounded(px(5.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .tooltip(ui_tooltip(
                                        if cur_wrap {
                                            "关闭源码自动折行"
                                        } else {
                                            "开启源码自动折行"
                                        },
                                        "",
                                        p,
                                    ))
                                    .bg(if cur_wrap { p.accent_bg } else { p.bg_elevated })
                                    .border_1()
                                    .border_color(if cur_wrap { p.accent } else { p.border })
                                    .text_size(crate::theme::ui_px(11.0))
                                    .text_color(if cur_wrap {
                                        p.accent
                                    } else {
                                        p.text_secondary
                                    })
                                    .hover(move |s| {
                                        s.bg(if cur_wrap { p.accent_bg } else { p.bg_hover })
                                    })
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            app.set_editor_word_wrap(!cur_wrap, cx);
                                        }),
                                    )
                                    .child(if cur_wrap { "折行: 开" } else { "折行: 关" }),
                            )
                        })
                        .when(editor.is_some() && !is_md_editor_read_only, |this| {
                            this.child(
                                div()
                                    .id(SharedString::from(format!("md-save-btn-{pane_tag}-{tab_id}")))
                                    .flex()
                                    .items_center()
                                    .gap_1()
                                    .px_2()
                                    .py(px(3.0))
                                    .rounded(px(5.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .tooltip(ui_tooltip("保存 Markdown 修改", "⌘S", p))
                                    .bg(if is_dirty { p.accent } else { p.bg_elevated })
                                    .border_1()
                                    .border_color(if is_dirty { p.accent } else { p.border })
                                    .text_size(crate::theme::ui_px(11.0))
                                    .font_weight(if is_dirty {
                                        FontWeight::SEMIBOLD
                                    } else {
                                        FontWeight::NORMAL
                                    })
                                    .text_color(if is_dirty {
                                        p.bg_canvas
                                    } else {
                                        p.text_secondary
                                    })
                                    .hover(move |s| {
                                        s.bg(if is_dirty { p.accent } else { p.bg_hover })
                                    })
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            app.save_file_tab_by_id(tab_id, cx);
                                        }),
                                    )
                                    .child(if is_dirty { "保存 ●" } else { "已保存" }),
                            )
                        })
                        .child(
                            div()
                                .id(SharedString::from(format!("md-copy-all-{pane_tag}")))
                                .flex()
                                .items_center()
                                .gap_1()
                                .px_2()
                                .py(px(3.0))
                                .rounded(px(5.0))
                                .cursor(CursorStyle::PointingHand)
                                .tooltip(ui_tooltip("复制 Markdown 全部源码", "", p))
                                .bg(p.bg_elevated)
                                .border_1()
                                .border_color(p.border)
                                .hover(move |s| s.bg(p.bg_hover))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(move |app, _, _, cx| {
                                        cx.write_to_clipboard(ClipboardItem::new_string(
                                            raw_for_copy.clone(),
                                        ));
                                        app.set_toast("已复制 Markdown 全文", false, cx);
                                    }),
                                )
                                .child(ui_icon(UiIcon::Copy, 12.0, p.text_muted))
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(11.0))
                                        .text_color(p.text_secondary)
                                        .child("复制"),
                                ),
                        ),
                );

                let editor_for_source = editor.clone();
                let render_source_pane = |scroll_id: SharedString| -> gpui::AnyElement {
                    if let Some(ed) = editor_for_source.clone() {
                        div().size_full().min_h_0().child(ed).into_any_element()
                    } else {
                        render_highlighted_source_lines(
                            scroll_id,
                            raw_text,
                            highlighted_source,
                            &find_q,
                            self.find_match_index,
                            p,
                        )
                        .into_any_element()
                    }
                };

                let main_body: gpui::AnyElement = match markdown_mode {
                    MarkdownViewMode::Source => render_source_pane(SharedString::from(format!(
                        "md-source-scroll-{pane_tag}"
                    ))),
                    MarkdownViewMode::Split => {
                        let split_src = render_source_pane(SharedString::from(format!(
                            "md-split-src-{pane_tag}"
                        )));
                        let split_read = self.render_markdown_reading_article(
                            tab_id,
                            root_dir,
                            rel_path,
                            raw_text,
                            SharedString::from(format!("md-split-read-{pane_tag}")),
                            doc,
                            pane_tag,
                            cx,
                        );
                        div()
                            .flex()
                            .flex_1()
                            .min_h_0()
                            .min_w_0()
                            .size_full()
                            .child(
                                div()
                                    .w(relative(0.48))
                                    .min_w(px(220.0))
                                    .h_full()
                                    .min_h_0()
                                    .border_r_1()
                                    .border_color(p.border)
                                    .child(split_src),
                            )
                            .child(
                                div()
                                    .flex_1()
                                    .min_w_0()
                                    .h_full()
                                    .min_h_0()
                                    .child(split_read),
                            )
                            .into_any_element()
                    }
                    MarkdownViewMode::Reading => {
                        let read_el = self.render_markdown_reading_article(
                            tab_id,
                            root_dir,
                            rel_path,
                            raw_text,
                            SharedString::from(format!("md-read-scroll-{pane_tag}")),
                            doc,
                            pane_tag,
                            cx,
                        );
                        let toc_el = show_toc
                            .then(|| self.render_markdown_toc_sidebar(doc, pane_tag, cx));
                        div()
                            .flex()
                            .flex_1()
                            .min_h_0()
                            .min_w_0()
                            .size_full()
                            .child(read_el)
                            .when_some(toc_el, |this, toc| this.child(toc))
                            .into_any_element()
                    }
                };

                let format_toolbar =
                    if markdown_mode != MarkdownViewMode::Reading && !is_md_editor_read_only {
                        editor
                            .clone()
                            .map(|ed| render_markdown_editor_toolbar(tab_id, pane_tag, ed, p, cx))
                    } else {
                        None
                    };

                div()
                    .flex()
                    .flex_col()
                    .size_full()
                    .min_h_0()
                    .child(header.child(pane_split_and_close_btns(tab_id, pane_tag, p, cx)))
                    .when_some(format_toolbar, |this, bar| this.child(bar))
                    .child(main_body)
            }

            FilePreviewContent::Image {
                render_image,
                width,
                height,
                size_bytes,
                format,
            } => {
                let disp_w = (*width as f32 * image_zoom).clamp(32.0, 4096.0);
                let disp_h = (*height as f32 * image_zoom).clamp(32.0, 4096.0);
                header = header.child(
                    div()
                        .flex()
                        .items_center()
                        .gap_1p5()
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(11.0))
                                .text_color(p.text_muted)
                                .child(format!(
                                    "{format} · {width}×{height} · {:.1} KB · {}%",
                                    *size_bytes as f64 / 1024.0,
                                    (image_zoom * 100.0).round() as i32
                                )),
                        )
                        .child(zoom_btn(
                            SharedString::from(format!("img-zoom-out-{pane_tag}")),
                            "−",
                            "缩小图片",
                            p,
                            cx.listener(move |app, _, _, cx| {
                                app.adjust_image_zoom(tab_idx, -0.2, cx);
                            }),
                        ))
                        .child(zoom_btn(
                            SharedString::from(format!("img-zoom-reset-{pane_tag}")),
                            "100%",
                            "重置图片缩放比例",
                            p,
                            cx.listener(move |app, _, _, cx| {
                                app.set_image_zoom(tab_idx, 1.0, cx);
                            }),
                        ))
                        .child(zoom_btn(
                            SharedString::from(format!("img-zoom-in-{pane_tag}")),
                            "+",
                            "放大图片",
                            p,
                            cx.listener(move |app, _, _, cx| {
                                app.adjust_image_zoom(tab_idx, 0.2, cx);
                            }),
                        )),
                );

                div()
                    .flex()
                    .flex_col()
                    .size_full()
                    .child(header.child(pane_split_and_close_btns(tab_id, pane_tag, p, cx)))
                    .child(
                        div()
                            .id(SharedString::from(format!("img-preview-scroll-{pane_tag}")))
                            .flex()
                            .flex_1()
                            .min_h_0()
                            .overflow_scroll()
                            .items_center()
                            .justify_center()
                            .p_6()
                            .bg(p.bg_canvas)
                            .child(
                                img(render_image.clone())
                                    .w(px(disp_w))
                                    .h(px(disp_h))
                                    .rounded(px(6.0))
                                    .border_1()
                                    .border_color(p.border_strong),
                            ),
                    )
            }

            FilePreviewContent::Pdf { abs_path, .. } => {
                let pdf_url = crate::webview_host::file_path_to_url(abs_path);
                let u_clone = pdf_url.clone();
                div()
                    .flex()
                    .flex_col()
                    .size_full()
                    .child(header.child(pane_split_and_close_btns(tab_id, pane_tag, p, cx)))
                    .child(
                        div()
                            .flex()
                            .flex_1()
                            .items_center()
                            .justify_center()
                            .child(
                                div()
                                    .id(SharedString::from(format!("open-pdf-webview-{pane_tag}")))
                                    .px_3()
                                    .py_2()
                                    .rounded(px(6.0))
                                    .bg(p.accent)
                                    .text_color(p.bg_canvas)
                                    .cursor(CursorStyle::PointingHand)
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            app.open_web_tab(
                                                u_clone.clone(),
                                                Some("PDF 预览".into()),
                                                true,
                                                cx,
                                            );
                                        }),
                                    )
                                    .child(
                                        div()
                                            .flex()
                                            .items_center()
                                            .gap_1p5()
                                            .child(ui_icon(UiIcon::FileText, 14.0, p.bg_canvas))
                                            .child("在局部原生 PDF 查看器中打开"),
                                    ),
                            ),
                    )
            }

            FilePreviewContent::Binary { size_bytes } => div()
                .flex()
                .flex_col()
                .size_full()
                .child(header.child(pane_split_and_close_btns(tab_id, pane_tag, p, cx)))
                .child(
                    div()
                        .flex()
                        .flex_1()
                        .items_center()
                        .justify_center()
                        .text_color(p.text_muted)
                        .child(format!(
                            "二进制文件，暂不支持文本预览 ({:.1} KB)",
                            *size_bytes as f64 / 1024.0
                        )),
                ),

            FilePreviewContent::Error(err) => div()
                .flex()
                .flex_col()
                .size_full()
                .child(header.child(pane_split_and_close_btns(tab_id, pane_tag, p, cx)))
                .child(
                    div()
                        .p_4()
                        .text_color(p.danger)
                        .child(format!("无法读取文件: {err}")),
                ),
        }
    }

    fn adjust_image_zoom(&mut self, tab_idx: usize, delta: f32, cx: &mut Context<Self>) {
        let k = self.active_tab_key();
        if let Some(set) = self.session_tabs.get_mut(&k) {
            if let Some(tab) = set.tabs.get_mut(tab_idx) {
                if let TabKind::FilePreview { image_zoom, .. } = &mut tab.kind {
                    *image_zoom = (*image_zoom + delta).clamp(0.2, 4.0);
                }
            }
        }
        cx.notify();
    }

    fn set_image_zoom(&mut self, tab_idx: usize, zoom: f32, cx: &mut Context<Self>) {
        let k = self.active_tab_key();
        if let Some(set) = self.session_tabs.get_mut(&k) {
            if let Some(tab) = set.tabs.get_mut(tab_idx) {
                if let TabKind::FilePreview { image_zoom, .. } = &mut tab.kind {
                    *image_zoom = zoom;
                }
            }
        }
        cx.notify();
    }

    fn render_diff_comment_bubble(
        &self,
        c: &DiffLineComment,
        pane_tag: &'static str,
        cx: &mut Context<Self>,
    ) -> gpui::Div {
        let p = self.palette;
        let cid = c.id;
        let side_lbl = diff_side_display_label(&c.side);
        div()
            .flex()
            .items_start()
            .justify_between()
            .gap_2()
            .px_2p5()
            .py_1()
            .rounded(px(5.0))
            .bg(p.bg_elevated)
            .border_1()
            .border_l_2()
            .border_color(p.accent)
            .font_family(SharedString::from(".SystemUIFont"))
            .child(
                div()
                    .flex()
                    .flex_col()
                    .gap(px(2.0))
                    .flex_1()
                    .min_w_0()
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .gap_1()
                            .child(
                                div()
                                    .px_1()
                                    .py(px(0.5))
                                    .rounded(px(3.0))
                                    .bg(p.accent_bg)
                                    .font_family(SharedString::from("Menlo"))
                                    .text_size(crate::theme::ui_px(9.5))
                                    .font_weight(FontWeight::MEDIUM)
                                    .text_color(p.accent)
                                    .child(format!("{}:{}", c.file_path, c.line_no)),
                            )
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(9.0))
                                    .text_color(p.text_muted)
                                    .child(side_lbl),
                            ),
                    )
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(11.5))
                            .text_color(p.text_primary)
                            .child(c.comment.clone()),
                    ),
            )
            .child(
                div()
                    .id(SharedString::from(format!("diff-cmt-del-{pane_tag}-{cid}")))
                    .px_1()
                    .py(px(1.0))
                    .rounded(px(4.0))
                    .cursor(CursorStyle::PointingHand)
                    .tooltip(ui_tooltip("删除此条行级批注", "", p))
                    .text_size(crate::theme::ui_px(11.0))
                    .text_color(p.text_muted)
                    .hover(move |s| s.bg(p.danger_bg).text_color(p.danger))
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(move |app, _, _, cx| {
                            app.delete_diff_comment(cid, cx);
                        }),
                    )
                    .child("×"),
            )
    }

    fn render_diff_inline_comment_editor(
        &self,
        file_path: &str,
        side: &str,
        line_no: usize,
        pane_tag: &'static str,
        editor_tag: &str,
        cx: &mut Context<Self>,
    ) -> gpui::Div {
        let p = self.palette;
        let side_lbl = diff_side_display_label(side);
        div()
            .flex()
            .flex_col()
            .gap_1p5()
            .mx_3()
            .my_1()
            .px_2p5()
            .py_1p5()
            .rounded(px(6.0))
            .bg(p.bg_elevated)
            .border_1()
            .border_color(p.accent)
            .font_family(SharedString::from(".SystemUIFont"))
            .child(
                div()
                    .flex()
                    .items_center()
                    .justify_between()
                    .gap_1()
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .gap_1()
                            .child(
                                div()
                                    .px_1p5()
                                    .py(px(1.0))
                                    .rounded(px(4.0))
                                    .bg(p.accent_bg)
                                    .font_family(SharedString::from("Menlo"))
                                    .text_size(crate::theme::ui_px(10.0))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .text_color(p.accent)
                                    .child(format!("{file_path}:{line_no}")),
                            )
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(10.0))
                                    .text_color(p.text_muted)
                                    .child(format!("添加行级批注（{side_lbl}）")),
                            ),
                    ),
            )
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .child(
                        div()
                            .flex_1()
                            .min_w_0()
                            .px_2()
                            .py(px(3.0))
                            .rounded(px(5.0))
                            .bg(p.bg_canvas)
                            .border_1()
                            .border_color(p.border_strong)
                            .child(self.diff_comment_input.clone()),
                    )
                    .child(
                        div()
                            .id(SharedString::from(format!(
                                "diff-cmt-save-{pane_tag}-{editor_tag}"
                            )))
                            .px_2()
                            .py(px(4.0))
                            .rounded(px(5.0))
                            .bg(p.accent)
                            .text_color(p.bg_canvas)
                            .text_size(crate::theme::ui_px(11.0))
                            .font_weight(FontWeight::SEMIBOLD)
                            .cursor(CursorStyle::PointingHand)
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.commit_active_diff_comment(cx);
                                }),
                            )
                            .child("添加批注"),
                    )
                    .child(
                        div()
                            .id(SharedString::from(format!(
                                "diff-cmt-cancel-{pane_tag}-{editor_tag}"
                            )))
                            .px_2()
                            .py(px(4.0))
                            .rounded(px(5.0))
                            .bg(p.bg_sidebar)
                            .border_1()
                            .border_color(p.border)
                            .text_color(p.text_secondary)
                            .text_size(crate::theme::ui_px(11.0))
                            .cursor(CursorStyle::PointingHand)
                            .hover(move |s| s.bg(p.bg_hover).text_color(p.text_primary))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.cancel_active_diff_comment(cx);
                                }),
                            )
                            .child("取消"),
                    ),
            )
    }

    fn render_diff_preview(
        &mut self,
        tab_id: u64,
        rel_path: &str,
        work_dir: &str,
        lines: &[DiffLine],
        pane_tag: &'static str,
        cx: &mut Context<Self>,
    ) -> gpui::Div {
        let p = self.palette;
        let wd = work_dir.to_string();
        let rp = rel_path.to_string();
        let is_split = self.diff_view_mode == DiffViewMode::SideBySide;
        let find_q = if self.find_bar_open {
            self.find_query_input.read(cx).text().trim().to_lowercase()
        } else {
            String::new()
        };
        let comment_count = self.diff_comments.len();
        let review_target = self.effective_diff_review_target();
        let candidate_count = self.diff_review_candidates().len();
        let target_can_hold_lock = self.diff_review_target_can_hold_lock(&review_target);

        let header = div()
            .flex()
            .items_center()
            .justify_between()
            .gap_2()
            .px_3()
            .py_1p5()
            .bg(p.bg_sidebar)
            .border_b_1()
            .border_color(p.border)
            .child(
                div()
                    .flex_1()
                    .min_w_0()
                    .text_size(crate::theme::ui_px(12.0))
                    .font_weight(FontWeight::MEDIUM)
                    .text_color(p.text_primary)
                    .truncate()
                    .child(format!("Δ Git Diff · {rel_path}")),
            )
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .flex_shrink_0()
                    .when(comment_count > 0, |bar| {
                        let target_label = if review_target.is_empty() {
                            "@未选定".to_string()
                        } else if candidate_count > 1 {
                            format!("@{review_target} ▾")
                        } else {
                            format!("@{review_target}")
                        };
                        bar.child(
                            div()
                                .id(SharedString::from(format!("diff-rev-target-{pane_tag}")))
                                .px_2()
                                .py(px(2.0))
                                .rounded(px(5.0))
                                .bg(p.bg_elevated)
                                .border_1()
                                .border_color(p.border_strong)
                                .cursor(if candidate_count > 1 {
                                    CursorStyle::PointingHand
                                } else {
                                    CursorStyle::Arrow
                                })
                                .tooltip(ui_tooltip(
                                    "批注派发目标角色",
                                    if candidate_count > 1 {
                                        "点击切换接收审查批注并获得写锁的 Worker"
                                    } else {
                                        "当前会话目标角色"
                                    },
                                    p,
                                ))
                                .text_size(crate::theme::ui_px(11.0))
                                .font_weight(FontWeight::MEDIUM)
                                .text_color(p.text_primary)
                                .hover(move |s| s.border_color(p.accent))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|app, _, _, cx| {
                                        app.cycle_diff_review_target(cx);
                                    }),
                                )
                                .child(target_label),
                        )
                        .child(
                            div()
                                .id(SharedString::from(format!("diff-rev-send-{pane_tag}")))
                                .px_2()
                                .py(px(2.0))
                                .rounded(px(5.0))
                                .bg(p.accent)
                                .text_color(p.bg_canvas)
                                .cursor(CursorStyle::PointingHand)
                                .tooltip(ui_tooltip(
                                    if target_can_hold_lock {
                                        "发送行级 Diff 审查批注并交锁"
                                    } else {
                                        "发送行级 Diff 审查批注"
                                    },
                                    if target_can_hold_lock {
                                        "汇总所有批注为 REVIEW (CHANGES_REQUESTED) 帖子发往看板并移交写锁"
                                    } else {
                                        "汇总所有批注为 REVIEW (CHANGES_REQUESTED) 帖子发往看板（该角色不持代码写锁）"
                                    },
                                    p,
                                ))
                                .text_size(crate::theme::ui_px(11.0))
                                .font_weight(FontWeight::SEMIBOLD)
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|app, _, _, cx| {
                                        app.send_diff_review_comments(cx);
                                    }),
                                )
                                .child(if target_can_hold_lock {
                                    format!("发送 {comment_count} 条批注并交锁")
                                } else {
                                    format!("发送 {comment_count} 条批注")
                                }),
                        )
                        .child(
                            div()
                                .id(SharedString::from(format!("diff-rev-clear-{pane_tag}")))
                                .px_1p5()
                                .py(px(2.0))
                                .rounded(px(5.0))
                                .bg(p.bg_elevated)
                                .border_1()
                                .border_color(p.border)
                                .cursor(CursorStyle::PointingHand)
                                .tooltip(ui_tooltip("清空全部待发 Diff 批注", "", p))
                                .text_size(crate::theme::ui_px(11.0))
                                .text_color(p.text_secondary)
                                .hover(move |s| {
                                    s.bg(p.danger_bg)
                                        .border_color(p.danger)
                                        .text_color(p.danger)
                                })
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|app, _, _, cx| {
                                        app.clear_diff_comments(cx);
                                    }),
                                )
                                .child("清空"),
                        )
                    })
                    .child(
                        div()
                            .id(SharedString::from(format!("diff-mode-toggle-{pane_tag}")))
                            .px_2()
                            .py(px(2.0))
                            .rounded(px(5.0))
                            .tooltip(ui_tooltip("切换统一视图 / 双栏并排 Diff 视图", "", p))
                            .bg(if is_split {
                                p.accent_bg
                            } else {
                                p.bg_elevated
                            })
                            .border_1()
                            .border_color(if is_split { p.accent } else { p.border })
                            .cursor(CursorStyle::PointingHand)
                            .text_size(crate::theme::ui_px(11.0))
                            .text_color(if is_split {
                                p.accent
                            } else {
                                p.text_secondary
                            })
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.toggle_diff_view_mode(cx);
                                }),
                            )
                            .child(if is_split {
                                "双栏 Side-by-Side"
                            } else {
                                "单栏 Unified"
                            }),
                    )
                    .child(
                        div()
                            .id(SharedString::from(format!("diff-open-full-{pane_tag}")))
                            .px_2()
                            .py(px(2.0))
                            .rounded(px(5.0))
                            .tooltip(ui_tooltip("在新标签页打开完整文件预览", "", p))
                            .bg(p.bg_elevated)
                            .border_1()
                            .border_color(p.border)
                            .cursor(CursorStyle::PointingHand)
                            .text_size(crate::theme::ui_px(11.0))
                            .text_color(p.accent)
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(move |app, _, _, cx| {
                                    app.open_file_tab(wd.clone(), rp.clone(), cx);
                                }),
                            )
                            .child("打开完整文件"),
                    )
                    .child(pane_split_and_close_btns(tab_id, pane_tag, p, cx)),
            );

        if is_split {
            let split_rows = build_side_by_side_diff_rows_for_file(lines, rel_path);
            let split_hit_indices: Vec<usize> = if !find_q.is_empty() {
                split_rows
                    .iter()
                    .enumerate()
                    .filter(|(_, row)| {
                        !row.is_header
                            && (row.left_text.to_lowercase().contains(&find_q)
                                || row.right_text.to_lowercase().contains(&find_q))
                    })
                    .map(|(idx, _)| idx)
                    .collect()
            } else {
                Vec::new()
            };
            let active_split_hit = if split_hit_indices.is_empty() {
                None
            } else {
                Some(split_hit_indices[self.find_match_index % split_hit_indices.len()])
            };
            let diff_surface: PreviewSurfaceId = (tab_id, pane_tag, "diff");
            let diff_fh = self.ensure_preview_surface(diff_surface, cx);
            let mut diff_rec = self.begin_preview_recorder(diff_surface, p.term_selection);
            let full_diff_copy: String = lines
                .iter()
                .map(|dl| dl.text.as_str())
                .collect::<Vec<_>>()
                .join("\n");
            let mut body = attach_preview_selection_handlers(
                div()
                    .id(SharedString::from(format!("diff-split-scroll-{pane_tag}")))
                    .flex()
                    .flex_col()
                    .flex_1()
                    .min_h_0()
                    .overflow_y_scroll()
                    .when(pane_tag == "primary", |this| {
                        this.track_scroll(self.diff_scroll_handle())
                    })
                    .py_1()
                    .font_family(SharedString::from("Menlo"))
                    .text_size(crate::theme::ui_px(11.5)),
                diff_surface,
                diff_fh,
                pane_tag == "secondary",
                Some(full_diff_copy),
                None,
                cx,
            );

            for (row_idx, row) in split_rows.into_iter().enumerate() {
                if row.is_header {
                    let (bg, fg) = if row.header_kind == DiffLineKind::Hunk {
                        (p.diff_hunk_bg, p.info)
                    } else {
                        (p.bg_sidebar, p.text_muted)
                    };
                    let hdr_el = diff_rec.push_plain(row.header_text, "\n", String::new());
                    body = body.child(
                        div()
                            .w_full()
                            .px_3()
                            .py(px(1.5))
                            .bg(bg)
                            .text_color(fg)
                            .child(hdr_el),
                    );
                    continue;
                }
                let is_active_row = active_split_hit == Some(row_idx);
                let left_hit = !find_q.is_empty() && row.left_text.to_lowercase().contains(&find_q);
                let right_hit =
                    !find_q.is_empty() && row.right_text.to_lowercase().contains(&find_q);
                let (l_bg, l_fg) = if is_active_row && left_hit {
                    (p.accent_bg, p.text_primary)
                } else if left_hit {
                    (p.warning_bg, p.text_primary)
                } else if row.left_kind == DiffLineKind::Del {
                    (p.diff_del_bg, p.diff_del_fg)
                } else {
                    (gpui::transparent_black(), p.text_primary)
                };
                let (r_bg, r_fg) = if is_active_row && right_hit {
                    (p.accent_bg, p.text_primary)
                } else if right_hit {
                    (p.warning_bg, p.text_primary)
                } else if row.right_kind == DiffLineKind::Add {
                    (p.diff_add_bg, p.diff_add_fg)
                } else {
                    (gpui::transparent_black(), p.text_primary)
                };

                let row_file = if row.file_path.is_empty() {
                    rel_path.to_string()
                } else {
                    row.file_path.clone()
                };
                let left_comments: Vec<&DiffLineComment> = match row.left_line_no {
                    Some(lno) => self
                        .diff_comments
                        .iter()
                        .filter(|c| {
                            c.file_path == row_file && c.side == "old" && c.line_no == lno
                        })
                        .collect(),
                    None => Vec::new(),
                };
                let right_comments: Vec<&DiffLineComment> = match row.right_line_no {
                    Some(rno) => self
                        .diff_comments
                        .iter()
                        .filter(|c| {
                            c.file_path == row_file && c.side == "new" && c.line_no == rno
                        })
                        .collect(),
                    None => Vec::new(),
                };
                let left_editor_active = match (&self.active_diff_comment_anchor, row.left_line_no)
                {
                    (Some((af, aside, alno, _)), Some(lno)) => {
                        af == &row_file && aside == "old" && *alno == lno
                    }
                    _ => false,
                };
                let right_editor_active =
                    match (&self.active_diff_comment_anchor, row.right_line_no) {
                        (Some((af, aside, alno, _)), Some(rno)) => {
                            af == &row_file && aside == "new" && *alno == rno
                        }
                        _ => false,
                    };

                let left_btn = if let Some(lno) = row.left_line_no {
                    let cnt = left_comments.len();
                    let f_clone = row_file.clone();
                    let snippet = row.left_text.clone();
                    div()
                        .id(SharedString::from(format!(
                            "diff-s-l-add-{pane_tag}-{row_idx}"
                        )))
                        .w(px(20.0))
                        .min_w(px(20.0))
                        .h(px(16.0))
                        .flex()
                        .items_center()
                        .justify_center()
                        .rounded(px(3.0))
                        .cursor(CursorStyle::PointingHand)
                        .bg(if cnt > 0 {
                            p.accent_bg
                        } else {
                            gpui::transparent_black()
                        })
                        .text_size(crate::theme::ui_px(10.0))
                        .font_weight(if cnt > 0 {
                            FontWeight::BOLD
                        } else {
                            FontWeight::NORMAL
                        })
                        .text_color(if cnt > 0 { p.accent } else { p.text_muted })
                        .hover(move |s| s.bg(p.accent_bg).text_color(p.accent))
                        .tooltip(ui_tooltip(
                            if cnt > 0 {
                                format!("旧行第 {lno} 行（已有 {cnt} 条批注，点击继续添加）")
                            } else {
                                format!("为旧行第 {lno} 行添加审阅批注")
                            },
                            "",
                            p,
                        ))
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, window, cx| {
                                app.open_diff_comment_editor(
                                    f_clone.clone(),
                                    "old".to_string(),
                                    lno,
                                    snippet.clone(),
                                    window,
                                    cx,
                                );
                                cx.stop_propagation();
                            }),
                        )
                        .child(if cnt > 0 {
                            format!("{cnt}")
                        } else {
                            "+".to_string()
                        })
                        .into_any_element()
                } else {
                    div().w(px(20.0)).min_w(px(20.0)).into_any_element()
                };

                let right_btn = if let Some(rno) = row.right_line_no {
                    let cnt = right_comments.len();
                    let f_clone = row_file.clone();
                    let snippet = row.right_text.clone();
                    div()
                        .id(SharedString::from(format!(
                            "diff-s-r-add-{pane_tag}-{row_idx}"
                        )))
                        .w(px(20.0))
                        .min_w(px(20.0))
                        .h(px(16.0))
                        .flex()
                        .items_center()
                        .justify_center()
                        .rounded(px(3.0))
                        .cursor(CursorStyle::PointingHand)
                        .bg(if cnt > 0 {
                            p.accent_bg
                        } else {
                            gpui::transparent_black()
                        })
                        .text_size(crate::theme::ui_px(10.0))
                        .font_weight(if cnt > 0 {
                            FontWeight::BOLD
                        } else {
                            FontWeight::NORMAL
                        })
                        .text_color(if cnt > 0 { p.accent } else { p.text_muted })
                        .hover(move |s| s.bg(p.accent_bg).text_color(p.accent))
                        .tooltip(ui_tooltip(
                            if cnt > 0 {
                                format!("新行第 {rno} 行（已有 {cnt} 条批注，点击继续添加）")
                            } else {
                                format!("为新行第 {rno} 行添加审阅批注")
                            },
                            "",
                            p,
                        ))
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, window, cx| {
                                app.open_diff_comment_editor(
                                    f_clone.clone(),
                                    "new".to_string(),
                                    rno,
                                    snippet.clone(),
                                    window,
                                    cx,
                                );
                                cx.stop_propagation();
                            }),
                        )
                        .child(if cnt > 0 {
                            format!("{cnt}")
                        } else {
                            "+".to_string()
                        })
                        .into_any_element()
                } else {
                    div().w(px(20.0)).min_w(px(20.0)).into_any_element()
                };

                let left_sep = if row.right_text.is_empty() { "\n" } else { "\t" };
                let left_el = diff_rec.push_plain(row.left_text, left_sep, String::new());
                let right_el = diff_rec.push_plain(row.right_text, "\n", String::new());
                body = body.child(
                    div()
                        .flex()
                        .w_full()
                        .when(is_active_row, |this| {
                            this.border_l_2().border_color(p.accent)
                        })
                        .line_height(px(18.5))
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .w(relative(0.5))
                                .min_w_0()
                                .px_1p5()
                                .bg(l_bg)
                                .text_color(l_fg)
                                .border_r_1()
                                .border_color(p.border)
                                .child(left_btn)
                                .child(
                                    div()
                                        .w(px(34.0))
                                        .min_w(px(34.0))
                                        .text_right()
                                        .pr_2()
                                        .text_color(p.text_muted)
                                        .child(
                                            row.left_line_no
                                                .map(|n| n.to_string())
                                                .unwrap_or_default(),
                                        ),
                                )
                                .child(div().flex_1().min_w_0().truncate().child(left_el)),
                        )
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .w(relative(0.5))
                                .min_w_0()
                                .px_1p5()
                                .bg(r_bg)
                                .text_color(r_fg)
                                .child(right_btn)
                                .child(
                                    div()
                                        .w(px(34.0))
                                        .min_w(px(34.0))
                                        .text_right()
                                        .pr_2()
                                        .text_color(p.text_muted)
                                        .child(
                                            row.right_line_no
                                                .map(|n| n.to_string())
                                                .unwrap_or_default(),
                                        ),
                                )
                                .child(div().flex_1().min_w_0().truncate().child(right_el)),
                        ),
                );

                if !left_comments.is_empty() || !right_comments.is_empty() {
                    let mut left_col = div()
                        .flex()
                        .flex_col()
                        .gap_1()
                        .w(relative(0.5))
                        .min_w_0()
                        .px_2()
                        .py_1()
                        .border_r_1()
                        .border_color(p.border);
                    for c in left_comments {
                        left_col = left_col.child(self.render_diff_comment_bubble(c, pane_tag, cx));
                    }
                    let mut right_col = div()
                        .flex()
                        .flex_col()
                        .gap_1()
                        .w(relative(0.5))
                        .min_w_0()
                        .px_2()
                        .py_1();
                    for c in right_comments {
                        right_col =
                            right_col.child(self.render_diff_comment_bubble(c, pane_tag, cx));
                    }
                    body = body.child(div().flex().w_full().child(left_col).child(right_col));
                }

                if left_editor_active {
                    if let Some(lno) = row.left_line_no {
                        body = body.child(self.render_diff_inline_comment_editor(
                            &row_file,
                            "old",
                            lno,
                            pane_tag,
                            &format!("sl-{row_idx}"),
                            cx,
                        ));
                    }
                }
                if right_editor_active {
                    if let Some(rno) = row.right_line_no {
                        body = body.child(self.render_diff_inline_comment_editor(
                            &row_file,
                            "new",
                            rno,
                            pane_tag,
                            &format!("sr-{row_idx}"),
                            cx,
                        ));
                    }
                }
            }

            return div()
                .flex()
                .flex_col()
                .size_full()
                .child(header)
                .child(body);
        }

        let unified_rows = build_unified_diff_rows(lines, rel_path);
        let match_indices = if !find_q.is_empty() {
            collect_case_insensitive_matches(lines.iter().map(|dl| dl.text.as_str()), &find_q)
        } else {
            Vec::new()
        };
        let active_match_idx = if match_indices.is_empty() {
            None
        } else {
            Some(match_indices[self.find_match_index % match_indices.len()])
        };

        let diff_surface: PreviewSurfaceId = (tab_id, pane_tag, "diff");
        let diff_fh = self.ensure_preview_surface(diff_surface, cx);
        let mut diff_rec = self.begin_preview_recorder(diff_surface, p.term_selection);
        let full_diff_copy: String = lines
            .iter()
            .map(|dl| dl.text.as_str())
            .collect::<Vec<_>>()
            .join("\n");

        let mut body = attach_preview_selection_handlers(
            div()
                .id(SharedString::from(format!("diff-preview-scroll-{pane_tag}")))
                .flex()
                .flex_col()
                .flex_1()
                .min_h_0()
                .overflow_y_scroll()
                .when(pane_tag == "primary", |this| {
                    this.track_scroll(self.diff_scroll_handle())
                })
                .py_1()
                .font_family(SharedString::from("Menlo"))
                .text_size(crate::theme::ui_px(12.0)),
            diff_surface,
            diff_fh,
            pane_tag == "secondary",
            Some(full_diff_copy),
            None,
            cx,
        );

        for (i, row) in unified_rows.into_iter().enumerate() {
            let is_active_hit = active_match_idx == Some(i);
            let is_hit = !find_q.is_empty() && match_indices.binary_search(&i).is_ok();
            let (bg, fg) = if is_active_hit {
                (p.accent_bg, p.text_primary)
            } else if is_hit {
                (p.warning_bg, p.text_primary)
            } else {
                match row.kind {
                    DiffLineKind::Add => (p.diff_add_bg, p.diff_add_fg),
                    DiffLineKind::Del => (p.diff_del_bg, p.diff_del_fg),
                    DiffLineKind::Hunk => (p.diff_hunk_bg, p.info),
                    DiffLineKind::Meta => (p.bg_sidebar, p.text_muted),
                    DiffLineKind::Context => (gpui::transparent_black(), p.text_primary),
                }
            };

            let is_commentable = !matches!(row.kind, DiffLineKind::Meta | DiffLineKind::Hunk)
                && (row.old_line_no.is_some() || row.new_line_no.is_some());
            let row_file = if row.file_path.is_empty() {
                rel_path.to_string()
            } else {
                row.file_path.clone()
            };

            let (anchor_side, anchor_line_no, snippet) = match row.kind {
                DiffLineKind::Del => (
                    "old",
                    row.old_line_no.unwrap_or(row.raw_index + 1),
                    row.text.strip_prefix('-').unwrap_or(&row.text).to_string(),
                ),
                DiffLineKind::Add => (
                    "new",
                    row.new_line_no.unwrap_or(row.raw_index + 1),
                    row.text.strip_prefix('+').unwrap_or(&row.text).to_string(),
                ),
                DiffLineKind::Context => (
                    "new",
                    row.new_line_no.unwrap_or(row.raw_index + 1),
                    row.text.strip_prefix(' ').unwrap_or(&row.text).to_string(),
                ),
                _ => ("new", 0, String::new()),
            };

            let row_comments: Vec<&DiffLineComment> = if is_commentable {
                self.diff_comments
                    .iter()
                    .filter(|c| {
                        if c.file_path != row_file {
                            return false;
                        }
                        match row.kind {
                            DiffLineKind::Del => c.side == "old" && Some(c.line_no) == row.old_line_no,
                            DiffLineKind::Add => c.side == "new" && Some(c.line_no) == row.new_line_no,
                            DiffLineKind::Context => {
                                (c.side == "new" && Some(c.line_no) == row.new_line_no)
                                    || (c.side == "old" && Some(c.line_no) == row.old_line_no)
                            }
                            _ => false,
                        }
                    })
                    .collect()
            } else {
                Vec::new()
            };

            let editor_match: Option<(&str, usize)> = if is_commentable {
                self.active_diff_comment_anchor
                    .as_ref()
                    .and_then(|(af, aside, alno, _)| {
                        if af != &row_file {
                            return None;
                        }
                        match row.kind {
                            DiffLineKind::Del
                                if aside == "old" && Some(*alno) == row.old_line_no =>
                            {
                                Some(("old", *alno))
                            }
                            DiffLineKind::Add
                                if aside == "new" && Some(*alno) == row.new_line_no =>
                            {
                                Some(("new", *alno))
                            }
                            DiffLineKind::Context
                                if aside == "new" && Some(*alno) == row.new_line_no =>
                            {
                                Some(("new", *alno))
                            }
                            DiffLineKind::Context
                                if aside == "old" && Some(*alno) == row.old_line_no =>
                            {
                                Some(("old", *alno))
                            }
                            _ => None,
                        }
                    })
            } else {
                None
            };

            let gutter_btn = if is_commentable {
                let cnt = row_comments.len();
                let f_clone = row_file.clone();
                let side_clone = anchor_side.to_string();
                let snip_clone = snippet.clone();
                div()
                    .id(SharedString::from(format!("diff-u-add-{pane_tag}-{i}")))
                    .w(px(20.0))
                    .min_w(px(20.0))
                    .h(px(16.0))
                    .flex()
                    .items_center()
                    .justify_center()
                    .rounded(px(3.0))
                    .cursor(CursorStyle::PointingHand)
                    .bg(if cnt > 0 {
                        p.accent_bg
                    } else {
                        gpui::transparent_black()
                    })
                    .text_size(crate::theme::ui_px(10.0))
                    .font_weight(if cnt > 0 {
                        FontWeight::BOLD
                    } else {
                        FontWeight::NORMAL
                    })
                    .text_color(if cnt > 0 { p.accent } else { p.text_muted })
                    .hover(move |s| s.bg(p.accent_bg).text_color(p.accent))
                    .tooltip(ui_tooltip(
                        if cnt > 0 {
                            format!("第 {anchor_line_no} 行（已有 {cnt} 条批注，点击继续添加）")
                        } else {
                            format!("为第 {anchor_line_no} 行添加审阅批注")
                        },
                        "",
                        p,
                    ))
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(move |app, _, window, cx| {
                            app.open_diff_comment_editor(
                                f_clone.clone(),
                                side_clone.clone(),
                                anchor_line_no,
                                snip_clone.clone(),
                                window,
                                cx,
                            );
                            cx.stop_propagation();
                        }),
                    )
                    .child(if cnt > 0 {
                        format!("{cnt}")
                    } else {
                        "+".to_string()
                    })
                    .into_any_element()
            } else {
                div().w(px(20.0)).min_w(px(20.0)).into_any_element()
            };

            let row_text_el = diff_rec.push_plain(row.text, "\n", String::new());
            body = body.child(
                div()
                    .flex()
                    .items_center()
                    .w_full()
                    .px_2()
                    .bg(bg)
                    .when(is_active_hit, |this| {
                        this.border_l_2().border_color(p.accent)
                    })
                    .text_color(fg)
                    .line_height(px(18.5))
                    .child(gutter_btn)
                    .child(
                        div()
                            .w(px(34.0))
                            .min_w(px(34.0))
                            .text_right()
                            .pr_1p5()
                            .text_color(p.text_muted)
                            .child(
                                row.old_line_no
                                    .map(|n| n.to_string())
                                    .unwrap_or_default(),
                            ),
                    )
                    .child(
                        div()
                            .w(px(34.0))
                            .min_w(px(34.0))
                            .text_right()
                            .pr_2()
                            .text_color(p.text_muted)
                            .child(
                                row.new_line_no
                                    .map(|n| n.to_string())
                                    .unwrap_or_default(),
                            ),
                    )
                    .child(div().flex_1().min_w_0().child(row_text_el)),
            );

            if !row_comments.is_empty() {
                let mut bubbles = div().flex().flex_col().gap_1().mx_3().my_1();
                for c in row_comments {
                    bubbles = bubbles.child(self.render_diff_comment_bubble(c, pane_tag, cx));
                }
                body = body.child(bubbles);
            }

            if let Some((ed_side, ed_lno)) = editor_match {
                body = body.child(self.render_diff_inline_comment_editor(
                    &row_file,
                    ed_side,
                    ed_lno,
                    pane_tag,
                    &format!("u-{i}"),
                    cx,
                ));
            }
        }

        div()
            .flex()
            .flex_col()
            .size_full()
            .child(header)
            .child(body)
    }

    /// Renders the GPUI-native browser toolbar + exact-bounds canvas placeholder hosting the
    /// on-demand `wry` Child `WKWebView`.
    fn render_web_tab(
        &self,
        tab_id: u64,
        url: &str,
        is_pdf: bool,
        url_input: gpui::Entity<TextField>,
        pane_tag: &'static str,
        allow_webview_sync: bool,
        cx: &mut Context<Self>,
    ) -> gpui::Div {
        let p = self.palette;
        let url_ext = url.to_string();
        let url_sync = url.to_string();
        let host_rc = self.webview_host.clone();
        let bounds_rc = self.last_web_bounds.clone();
        let has_any_web = self.has_any_web_tabs();
        let overlay_active = self.modal.is_some()
            || self.quick_commands_open
            || self.settings_open
            || self.new_tab_menu_open
            || self.project_add_menu_open
            || self.context_menu.is_some()
            || self.terminal_link_popover.is_some()
            || self.attachments_popover_tab.is_some()
            || self.hovered_attachment_card.is_some()
            || self.find_bar_open
            || self.quota_popover_open
            || self.resource_popover_open
            || self.ports_popover_open
            || self.history_filter_dropdown_open;
        let last_err = host_rc.borrow().last_error().map(|s| s.to_string());

        let media_kind = crate::webview_host::media_kind_for_url(url);
        let is_local_media = crate::webview_host::local_media_path_from_url(url).is_some();
        let toolbar_badge: Option<&'static str> = if is_pdf {
            Some("PDF")
        } else {
            match media_kind {
                Some(crate::webview_host::MediaKind::Video) => Some("视频"),
                Some(crate::webview_host::MediaKind::Audio) => Some("音频"),
                None => None,
            }
        };
        let is_dark = p.is_dark;

        let toolbar = div()
            .flex()
            .items_center()
            .gap_1p5()
            .px_2p5()
            .py_1p5()
            .bg(p.bg_sidebar)
            .border_b_1()
            .border_color(p.border)
            .when(!is_local_media, |this| {
                this.child(nav_btn(
                    SharedString::from(format!("web-back-{pane_tag}")),
                    "←",
                    "后退",
                    p,
                    cx.listener(|app, _, _, _| {
                        app.webview_host.borrow().go_back();
                    }),
                ))
                .child(nav_btn(
                    SharedString::from(format!("web-fwd-{pane_tag}")),
                    "→",
                    "前进",
                    p,
                    cx.listener(|app, _, _, _| {
                        app.webview_host.borrow().go_forward();
                    }),
                ))
            })
            .child(nav_btn(
                SharedString::from(format!("web-reload-{pane_tag}")),
                "↻",
                if is_local_media { "重新加载" } else { "刷新网页" },
                p,
                cx.listener(|app, _, _, _| {
                    app.webview_host.borrow().reload();
                }),
            ))
            .when_some(toolbar_badge, |this, badge| {
                this.child(
                    div()
                        .px_1p5()
                        .py(px(2.0))
                        .rounded(px(4.0))
                        .bg(p.accent_bg)
                        .text_color(p.accent)
                        .text_size(crate::theme::ui_px(10.0))
                        .child(badge),
                )
            })
            .child(div().flex_1().min_w_0().child(url_input))
            .child(nav_btn(
                SharedString::from(format!("web-ext-{pane_tag}")),
                "↗ 外部打开",
                if is_local_media {
                    "使用系统默认播放器打开"
                } else {
                    "使用系统默认浏览器打开当前链接"
                },
                p,
                cx.listener(move |_, _, _, _| {
                    open_external_url(&url_ext);
                }),
            ))
            .child(pane_split_and_close_btns(tab_id, pane_tag, p, cx));

        let mount_canvas = canvas(
            |_bounds, _window, _cx| (),
            move |bounds, _, window, _cx| {
                if allow_webview_sync {
                    *bounds_rc.borrow_mut() = Some(bounds);
                    host_rc.borrow_mut().sync(
                        window,
                        has_any_web,
                        Some(&url_sync),
                        overlay_active,
                        is_dark,
                        Some(bounds),
                    );
                }
            },
        )
        .size_full();

        div()
            .flex()
            .flex_col()
            .size_full()
            .child(toolbar)
            .when_some(last_err, |this, err| {
                this.child(
                    div()
                        .px_3()
                        .py_1()
                        .bg(p.danger_bg)
                        .text_color(p.danger)
                        .text_size(crate::theme::ui_px(11.5))
                        .child(err),
                )
            })
            .child(
                div()
                    .relative()
                    .flex_1()
                    .min_h_0()
                    .w_full()
                    .bg(p.bg_canvas)
                    .child(mount_canvas)
                    .when(!allow_webview_sync, |this| {
                        this.child(
                            div()
                                .absolute()
                                .inset_0()
                                .flex()
                                .items_center()
                                .justify_center()
                                .bg(p.bg_canvas)
                                .text_color(p.text_muted)
                                .text_size(crate::theme::ui_px(12.0))
                                .child("WebView 仅在主分屏中挂载，切换到主窗格查看页面或点击右上角外部打开"),
                        )
                    })
                    .when(allow_webview_sync && overlay_active, |this| {
                        this.child(
                            div()
                                .absolute()
                                .inset_0()
                                .flex()
                                .items_center()
                                .justify_center()
                                .bg(p.bg_canvas)
                                .text_color(p.text_muted)
                                .text_size(crate::theme::ui_px(12.0))
                                .child("已自动隐藏局部 WebView 以防遮挡顶层浮层"),
                        )
                    }),
            )
    }

    fn begin_preview_recorder(
        &self,
        surface: PreviewSurfaceId,
        sel_bg: gpui::Hsla,
    ) -> PreviewSegmentRecorder {
        let (segments, selection) = match self.preview_surfaces.get(&surface) {
            Some(st) => {
                st.segments.borrow_mut().clear();
                (st.segments.clone(), st.normalized_selection())
            }
            None => (Rc::new(RefCell::new(Vec::new())), None),
        };
        PreviewSegmentRecorder {
            segments,
            selection,
            sel_bg,
        }
    }

    #[allow(clippy::too_many_arguments)]
    fn render_markdown_reading_article(
        &mut self,
        tab_id: u64,
        root_dir: &str,
        rel_path: &str,
        raw_text: &str,
        scroll_id: SharedString,
        doc: &MarkdownDocument,
        pane_tag: &'static str,
        cx: &mut Context<Self>,
    ) -> gpui::Stateful<gpui::Div> {
        let p = self.palette;
        let max_w_opt = self.prefs.markdown_content_width.max_width_px();
        let md_surface: PreviewSurfaceId = (tab_id, pane_tag, "md-read");
        let md_fh = self.ensure_preview_surface(md_surface, cx);
        let mut rec = self.begin_preview_recorder(md_surface, p.term_selection);
        let toc_anchors: Vec<(String, usize)> = doc
            .toc
            .iter()
            .map(|e| (e.text.clone(), e.block_index))
            .collect();
        let link_ctx = MarkdownLinkClickContext {
            root_dir: root_dir.to_string(),
            rel_path: rel_path.to_string(),
            toc_anchors,
        };

        let mut container = attach_preview_selection_handlers(
            div()
                .id(scroll_id)
                .flex()
                .flex_col()
                .items_center()
                .flex_1()
                .min_h_0()
                .min_w_0()
                .h_full()
                .overflow_y_scroll()
                .when(pane_tag == "primary", |this| {
                    this.track_scroll(&self.md_scroll_handle)
                })
                .px_8()
                .py_6()
                .gap_3(),
            md_surface,
            md_fh,
            pane_tag == "secondary",
            Some(raw_text.to_string()),
            Some(link_ctx),
            cx,
        );

        if doc.blocks.is_empty() {
            return container.child(
                div()
                    .w_full()
                    .when_some(max_w_opt, |el, mw| el.max_w(px(mw)))
                    .text_size(crate::theme::ui_px(13.0))
                    .text_color(p.text_muted)
                    .child("此 Markdown 文档为空"),
            );
        }

        for (blk_idx, blk) in doc.blocks.iter().enumerate() {
            let blk_el: gpui::AnyElement = match blk {
                MarkdownBlock::Frontmatter(pairs) => {
                    let mut tags = div().flex().flex_wrap().gap_1p5();
                    for (k, v) in pairs {
                        let kv_el = rec.push_plain(format!("{k}: {v}"), "\n", String::new());
                        tags = tags.child(
                            div()
                                .flex()
                                .items_center()
                                .gap_1()
                                .px_2()
                                .py(px(2.0))
                                .rounded(px(4.0))
                                .bg(p.bg_canvas)
                                .border_1()
                                .border_color(p.border)
                                .text_size(crate::theme::ui_px(11.0))
                                .text_color(p.text_secondary)
                                .child(kv_el),
                        );
                    }
                    div()
                        .w_full()
                        .p_2p5()
                        .rounded(px(8.0))
                        .bg(p.bg_sidebar)
                        .border_1()
                        .border_color(p.border)
                        .child(tags)
                        .into_any_element()
                }

                MarkdownBlock::Heading { level, content, .. } => {
                    let (font_sz, top_pad, has_rule, color) = match level {
                        1 => (23.0, 4.0, true, p.text_primary),
                        2 => (18.5, 10.0, true, p.text_primary),
                        3 => (15.5, 8.0, false, p.text_primary),
                        4 => (14.0, 6.0, false, p.text_primary),
                        _ => (13.0, 4.0, false, p.text_secondary),
                    };
                    div()
                        .w_full()
                        .pt(px(top_pad))
                        .pb(if has_rule { px(6.0) } else { px(2.0) })
                        .border_b_1()
                        .border_color(if has_rule {
                            p.border
                        } else {
                            gpui::transparent_black()
                        })
                        .text_size(px(font_sz))
                        .font_weight(if *level <= 2 {
                            FontWeight::BOLD
                        } else {
                            FontWeight::SEMIBOLD
                        })
                        .text_color(color)
                        .child(rec.push_md_inline(
                            content,
                            &format!("md-h-{pane_tag}-{blk_idx}"),
                            &p,
                            "\n\n",
                            String::new(),
                        ))
                        .into_any_element()
                }

                MarkdownBlock::Paragraph(inline) => div()
                    .w_full()
                    .text_size(crate::theme::ui_px(14.0))
                    .line_height(px(23.0))
                    .text_color(p.text_primary)
                    .child(rec.push_md_inline(
                        inline,
                        &format!("md-p-{pane_tag}-{blk_idx}"),
                        &p,
                        "\n\n",
                        String::new(),
                    ))
                    .into_any_element(),

                MarkdownBlock::List(items) => {
                    let mut list_box = div().flex().flex_col().gap_1p5().w_full();
                    let items_len = items.len();
                    for (item_idx, item) in items.iter().enumerate() {
                        let indent_px = (item.indent as f32) * 18.0;
                        let indent_spaces = "  ".repeat(item.indent);
                        let copy_prefix = if let Some(checked) = item.checked {
                            format!("{indent_spaces}- [{}] ", if checked { "x" } else { " " })
                        } else if item.ordered {
                            format!("{indent_spaces}{}. ", item.number)
                        } else {
                            format!("{indent_spaces}- ")
                        };
                        let sep = if item_idx + 1 < items_len { "\n" } else { "\n\n" };
                        let marker: gpui::AnyElement = if let Some(checked) = item.checked {
                            div()
                                .mt(px(4.0))
                                .w(px(14.0))
                                .h(px(14.0))
                                .rounded(px(3.0))
                                .flex()
                                .items_center()
                                .justify_center()
                                .flex_shrink_0()
                                .bg(if checked { p.accent } else { p.bg_canvas })
                                .border_1()
                                .border_color(if checked {
                                    p.accent
                                } else {
                                    p.border_strong
                                })
                                .when(checked, |this| {
                                    this.child(ui_icon(UiIcon::Check, 10.5, p.bg_canvas))
                                })
                                .into_any_element()
                        } else if item.ordered {
                            div()
                                .min_w(px(20.0))
                                .text_right()
                                .text_size(crate::theme::ui_px(13.0))
                                .font_weight(FontWeight::MEDIUM)
                                .text_color(p.text_muted)
                                .flex_shrink_0()
                                .child(format!("{}.", item.number))
                                .into_any_element()
                        } else {
                            div()
                                .w(px(14.0))
                                .text_center()
                                .text_size(crate::theme::ui_px(13.5))
                                .text_color(p.text_muted)
                                .flex_shrink_0()
                                .child("•")
                                .into_any_element()
                        };

                        list_box = list_box.child(
                            div()
                                .flex()
                                .items_start()
                                .gap_2()
                                .pl(px(indent_px))
                                .w_full()
                                .text_size(crate::theme::ui_px(13.5))
                                .line_height(px(22.0))
                                .text_color(if item.checked == Some(true) {
                                    p.text_muted
                                } else {
                                    p.text_primary
                                })
                                .child(marker)
                                .child(div().flex_1().min_w_0().child(rec.push_md_inline(
                                    &item.content,
                                    &format!("md-li-{pane_tag}-{blk_idx}-{item_idx}"),
                                    &p,
                                    sep,
                                    copy_prefix,
                                ))),
                        );
                    }
                    list_box.into_any_element()
                }

                MarkdownBlock::Quote { callout, lines } => {
                    let (bar_color, bg_color, callout_icon) = match callout {
                        Some(CalloutKind::Note) => (p.info, p.info_bg, Some(UiIcon::FileText)),
                        Some(CalloutKind::Tip) => (p.success, p.success_bg, Some(UiIcon::Zap)),
                        Some(CalloutKind::Important) => {
                            (p.purple, p.bg_sidebar, Some(UiIcon::AlertTriangle))
                        }
                        Some(CalloutKind::Warning) => {
                            (p.warning, p.warning_bg, Some(UiIcon::AlertTriangle))
                        }
                        Some(CalloutKind::Caution) => {
                            (p.danger, p.danger_bg, Some(UiIcon::AlertTriangle))
                        }
                        None => (p.border_strong, p.bg_sidebar, None),
                    };

                    let mut qbox = div()
                        .flex()
                        .flex_col()
                        .gap_1()
                        .w_full()
                        .pl_3p5()
                        .pr_3()
                        .py_2()
                        .rounded_r(px(6.0))
                        .border_l_2()
                        .border_color(bar_color)
                        .bg(bg_color);

                    if let Some(kind) = callout {
                        let lbl_el = rec.push_plain(kind.label().to_string(), "\n", String::new());
                        qbox = qbox.child(
                            div()
                                .flex()
                                .items_center()
                                .gap_1p5()
                                .text_size(crate::theme::ui_px(11.5))
                                .font_weight(FontWeight::SEMIBOLD)
                                .text_color(bar_color)
                                .when_some(callout_icon, |this, ic| {
                                    this.child(ui_icon(ic, 13.0, bar_color))
                                })
                                .child(lbl_el),
                        );
                    }

                    let q_len = lines.len();
                    for (li, line_in) in lines.iter().enumerate() {
                        let sep = if li + 1 < q_len { "\n" } else { "\n\n" };
                        qbox = qbox.child(
                            div()
                                .text_size(crate::theme::ui_px(13.5))
                                .line_height(px(21.5))
                                .text_color(p.text_secondary)
                                .child(rec.push_md_inline(
                                    line_in,
                                    &format!("md-q-{pane_tag}-{blk_idx}-{li}"),
                                    &p,
                                    sep,
                                    String::new(),
                                )),
                        );
                    }
                    qbox.into_any_element()
                }

                MarkdownBlock::Table {
                    headers,
                    alignments,
                    rows,
                } => {
                    let col_count = headers.len().max(1);
                    let mut tbl = div()
                        .id(SharedString::from(format!("md-tbl-{pane_tag}-{blk_idx}")))
                        .flex()
                        .flex_col()
                        .w_full()
                        .rounded(px(8.0))
                        .border_1()
                        .border_color(p.border_strong)
                        .overflow_x_scroll();

                    let mut hdr_row = div()
                        .flex()
                        .items_stretch()
                        .w_full()
                        .bg(p.bg_sidebar)
                        .border_b_1()
                        .border_color(p.border_strong);

                    for (c_idx, h_in) in headers.iter().enumerate() {
                        let align = alignments.get(c_idx).copied().unwrap_or(TableAlign::Left);
                        let sep = if c_idx + 1 < col_count { "\t" } else { "\n" };
                        let mut cell = div()
                            .flex_1()
                            .min_w(px(100.0))
                            .px_3()
                            .py_2()
                            .text_size(crate::theme::ui_px(12.5))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(p.text_primary)
                            .when(c_idx + 1 < col_count, |this| {
                                this.border_r_1().border_color(p.border)
                            });
                        cell = match align {
                            TableAlign::Center => cell.text_center(),
                            TableAlign::Right => cell.text_right(),
                            TableAlign::Left => cell,
                        };
                        hdr_row = hdr_row.child(cell.child(rec.push_md_inline(
                            h_in,
                            &format!("md-th-{pane_tag}-{blk_idx}-{c_idx}"),
                            &p,
                            sep,
                            String::new(),
                        )));
                    }
                    tbl = tbl.child(hdr_row);

                    let total_rows = rows.len();
                    for (r_idx, row_cells) in rows.iter().enumerate() {
                        let mut tr = div()
                            .flex()
                            .items_stretch()
                            .w_full()
                            .bg(if r_idx % 2 == 1 {
                                p.bg_sidebar
                            } else {
                                p.bg_canvas
                            })
                            .when(r_idx + 1 < total_rows, |this| {
                                this.border_b_1().border_color(p.border)
                            });
                        for c_idx in 0..col_count {
                            let align = alignments.get(c_idx).copied().unwrap_or(TableAlign::Left);
                            let sep = if c_idx + 1 < col_count {
                                "\t"
                            } else if r_idx + 1 < total_rows {
                                "\n"
                            } else {
                                "\n\n"
                            };
                            let mut cell = div()
                                .flex_1()
                                .min_w(px(100.0))
                                .px_3()
                                .py_1p5()
                                .text_size(crate::theme::ui_px(12.5))
                                .line_height(px(20.0))
                                .text_color(p.text_primary)
                                .when(c_idx + 1 < col_count, |this| {
                                    this.border_r_1().border_color(p.border)
                                });
                            cell = match align {
                                TableAlign::Center => cell.text_center(),
                                TableAlign::Right => cell.text_right(),
                                TableAlign::Left => cell,
                            };
                            if let Some(cell_in) = row_cells.get(c_idx) {
                                cell = cell.child(rec.push_md_inline(
                                    cell_in,
                                    &format!("md-td-{pane_tag}-{blk_idx}-{r_idx}-{c_idx}"),
                                    &p,
                                    sep,
                                    String::new(),
                                ));
                            }
                            tr = tr.child(cell);
                        }
                        tbl = tbl.child(tr);
                    }
                    tbl.into_any_element()
                }

                MarkdownBlock::Rule => div()
                    .w_full()
                    .h(px(1.0))
                    .my_2()
                    .bg(p.border_strong)
                    .into_any_element(),

                MarkdownBlock::CodeBlock {
                    lang,
                    raw_code,
                    lines,
                } => {
                    let lang_label = if lang.trim().is_empty() {
                        "text".to_string()
                    } else {
                        lang.clone()
                    };
                    let code_for_copy = raw_code.clone();
                    let mut code_body = div()
                        .id(SharedString::from(format!(
                            "md-code-body-{pane_tag}-{blk_idx}"
                        )))
                        .flex()
                        .flex_col()
                        .p_3()
                        .overflow_x_scroll()
                        .font_family(SharedString::from("Menlo"))
                        .text_size(crate::theme::ui_px(12.0));

                    let code_line_total = lines.len();
                    for (li, l) in lines.iter().enumerate() {
                        let sep = if li + 1 < code_line_total { "\n" } else { "\n\n" };
                        let mut line_text = String::new();
                        let mut line_hls: Vec<(std::ops::Range<usize>, HighlightStyle)> =
                            Vec::with_capacity(l.spans.len());
                        for sp in &l.spans {
                            let start = line_text.len();
                            line_text.push_str(&sp.text);
                            let end = line_text.len();
                            if start < end {
                                line_hls.push((
                                    start..end,
                                    HighlightStyle {
                                        color: Some(sp.color),
                                        ..Default::default()
                                    },
                                ));
                            }
                        }
                        let code_el = if line_text.is_empty() {
                            div().child(" ").into_any_element()
                        } else {
                            rec.push_highlighted(
                                line_text,
                                line_hls,
                                Vec::new(),
                                Vec::new(),
                                sep,
                                String::new(),
                            )
                        };
                        let lrow = div()
                            .flex()
                            .items_start()
                            .gap_2p5()
                            .line_height(px(18.5))
                            .child(
                                div()
                                    .w(px(28.0))
                                    .min_w(px(28.0))
                                    .text_right()
                                    .text_size(crate::theme::ui_px(11.0))
                                    .text_color(p.text_muted)
                                    .child(format!("{}", l.line_no)),
                            )
                            .child(div().flex_1().min_w_0().child(code_el));
                        code_body = code_body.child(lrow);
                    }

                    div()
                        .flex()
                        .flex_col()
                        .w_full()
                        .rounded(px(8.0))
                        .bg(p.bg_sidebar)
                        .border_1()
                        .border_color(p.border)
                        .overflow_hidden()
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .justify_between()
                                .h(px(28.0))
                                .px_3()
                                .bg(p.bg_elevated)
                                .border_b_1()
                                .border_color(p.border)
                                .child(
                                    div()
                                        .font_family(SharedString::from("Menlo"))
                                        .text_size(crate::theme::ui_px(10.5))
                                        .text_color(p.text_muted)
                                        .child(lang_label),
                                )
                                .child(
                                    div()
                                        .id(SharedString::from(format!(
                                            "md-code-copy-{pane_tag}-{blk_idx}"
                                        )))
                                        .flex()
                                        .items_center()
                                        .gap_1()
                                        .px_1p5()
                                        .py(px(2.0))
                                        .rounded(px(4.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .hover(move |s| s.bg(p.bg_hover))
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, _, cx| {
                                                cx.write_to_clipboard(ClipboardItem::new_string(
                                                    code_for_copy.clone(),
                                                ));
                                                app.set_toast("已复制代码片段", false, cx);
                                                cx.stop_propagation();
                                            }),
                                        )
                                        .child(ui_icon(UiIcon::Copy, 11.5, p.text_muted))
                                        .child(
                                            div()
                                                .text_size(crate::theme::ui_px(10.5))
                                                .text_color(p.text_secondary)
                                                .child("复制"),
                                        ),
                                ),
                        )
                        .child(code_body)
                        .into_any_element()
                }

                MarkdownBlock::Image { alt, src, resolved } => {
                    if let Some((ri, w, h)) = resolved {
                        let max_w = 720.0_f32;
                        let fw = (*w as f32).max(1.0);
                        let fh = (*h as f32).max(1.0);
                        let scale = if fw > max_w { max_w / fw } else { 1.0 };
                        let disp_w = (fw * scale).max(24.0);
                        let disp_h = (fh * scale).max(24.0);

                        div()
                            .flex()
                            .flex_col()
                            .items_center()
                            .gap_1p5()
                            .w_full()
                            .py_1()
                            .child(
                                img(ri.clone())
                                    .w(px(disp_w))
                                    .h(px(disp_h))
                                    .rounded(px(6.0))
                                    .border_1()
                                    .border_color(p.border),
                            )
                            .when(!alt.is_empty(), |this| {
                                this.child(
                                    div()
                                        .text_size(crate::theme::ui_px(11.5))
                                        .text_color(p.text_muted)
                                        .child(alt.clone()),
                                )
                            })
                            .into_any_element()
                    } else {
                        let is_remote =
                            src.starts_with("http://") || src.starts_with("https://");
                        let url_open = src.clone();
                        let label = if alt.is_empty() {
                            src.clone()
                        } else {
                            format!("{alt} ({src})")
                        };
                        div()
                            .id(SharedString::from(format!(
                                "md-img-link-{pane_tag}-{blk_idx}"
                            )))
                            .flex()
                            .items_center()
                            .gap_2()
                            .w_full()
                            .px_3()
                            .py_2()
                            .rounded(px(6.0))
                            .bg(p.bg_sidebar)
                            .border_1()
                            .border_color(p.border)
                            .when(is_remote, |this| {
                                this.cursor(CursorStyle::PointingHand)
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(MouseButton::Left, move |_, _, cx| {
                                        let _ = open_external_url(&url_open);
                                        cx.stop_propagation();
                                    })
                            })
                            .child(ui_icon(UiIcon::Image, 14.0, p.text_muted))
                            .child(
                                div()
                                    .flex_1()
                                    .min_w_0()
                                    .truncate()
                                    .text_size(crate::theme::ui_px(12.0))
                                    .text_color(if is_remote {
                                        p.accent
                                    } else {
                                        p.text_secondary
                                    })
                                    .child(label),
                            )
                            .when(is_remote, |this| {
                                this.child(ui_icon(UiIcon::ExternalLink, 12.0, p.text_muted))
                            })
                            .into_any_element()
                    }
                }
            };

            container = container.child(
                div()
                    .w_full()
                    .when_some(max_w_opt, |el, mw| el.max_w(px(mw)))
                    .child(blk_el),
            );
        }

        container
    }

    fn render_markdown_toc_sidebar(
        &self,
        doc: &MarkdownDocument,
        pane_tag: &'static str,
        cx: &mut Context<Self>,
    ) -> gpui::Div {
        let p = self.palette;
        let mut list = div()
            .id(SharedString::from(format!("md-toc-scroll-{pane_tag}")))
            .flex()
            .flex_col()
            .flex_1()
            .min_h_0()
            .overflow_y_scroll()
            .px_2()
            .py_2()
            .gap_0p5();

        for (i, entry) in doc.toc.iter().enumerate() {
            let block_idx = entry.block_index;
            let pad_left = (entry.level.saturating_sub(1).min(4) as f32) * 10.0 + 6.0;
            list = list.child(
                div()
                    .id(SharedString::from(format!("md-toc-item-{pane_tag}-{i}")))
                    .pl(px(pad_left))
                    .pr_2()
                    .py_1()
                    .rounded(px(4.0))
                    .cursor(CursorStyle::PointingHand)
                    .hover(move |s| s.bg(p.bg_hover))
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(move |app, _, _, cx| {
                            app.md_scroll_handle.scroll_to_top_of_item(block_idx);
                            cx.notify();
                        }),
                    )
                    .child(
                        div()
                            .text_size(if entry.level <= 2 {
                                px(11.5)
                            } else {
                                px(11.0)
                            })
                            .font_weight(if entry.level == 1 {
                                FontWeight::SEMIBOLD
                            } else {
                                FontWeight::NORMAL
                            })
                            .text_color(if entry.level <= 2 {
                                p.text_primary
                            } else {
                                p.text_secondary
                            })
                            .truncate()
                            .child(entry.text.clone()),
                    ),
            );
        }

        div()
            .flex()
            .flex_col()
            .w(px(210.0))
            .min_w(px(210.0))
            .h_full()
            .min_h_0()
            .bg(p.bg_sidebar)
            .border_l_1()
            .border_color(p.border)
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .px_3()
                    .py_2()
                    .border_b_1()
                    .border_color(p.border)
                    .child(ui_icon(UiIcon::ListTree, 13.0, p.text_muted))
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(11.5))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(p.text_secondary)
                            .child("大纲目录"),
                    ),
            )
            .child(list)
    }
}

#[derive(Clone)]
struct MarkdownLinkClickContext {
    root_dir: String,
    rel_path: String,
    toc_anchors: Vec<(String, usize)>,
}

/// Splits `base_highlights`, `font_overrides`, and an optional selection range `sel_range`
/// across sorted, deduplicated UTF-8 character boundaries so every output `(Range<usize>, HighlightStyle)`
/// is strictly increasing and non-overlapping (required by GPUI `StyledText::compute_runs`),
/// and every font override matches run boundaries cleanly.
pub(crate) fn build_selectable_highlights_and_fonts(
    text: &str,
    base_highlights: &[(std::ops::Range<usize>, HighlightStyle)],
    font_overrides: &[(std::ops::Range<usize>, SharedString)],
    sel_range: Option<std::ops::Range<usize>>,
    sel_bg: gpui::Hsla,
) -> (
    Vec<(std::ops::Range<usize>, HighlightStyle)>,
    Vec<(std::ops::Range<usize>, SharedString)>,
) {
    let len = text.len();
    if len == 0 {
        return (Vec::new(), Vec::new());
    }
    let mut cuts: Vec<usize> = Vec::with_capacity(base_highlights.len() * 2 + font_overrides.len() * 2 + 4);
    cuts.push(0);
    cuts.push(len);

    let mut clean_hls: Vec<(std::ops::Range<usize>, HighlightStyle)> =
        Vec::with_capacity(base_highlights.len());
    for (r, st) in base_highlights {
        let s = clamp_str_char_boundary(text, r.start);
        let e = clamp_str_char_boundary(text, r.end);
        if s < e {
            cuts.push(s);
            cuts.push(e);
            clean_hls.push((s..e, *st));
        }
    }

    let mut clean_fonts: Vec<(std::ops::Range<usize>, SharedString)> =
        Vec::with_capacity(font_overrides.len());
    for (r, fam) in font_overrides {
        let s = clamp_str_char_boundary(text, r.start);
        let e = clamp_str_char_boundary(text, r.end);
        if s < e {
            cuts.push(s);
            cuts.push(e);
            clean_fonts.push((s..e, fam.clone()));
        }
    }

    let clean_sel = sel_range.and_then(|r| {
        let s = clamp_str_char_boundary(text, r.start);
        let e = clamp_str_char_boundary(text, r.end);
        if s < e {
            cuts.push(s);
            cuts.push(e);
            Some(s..e)
        } else {
            None
        }
    });

    cuts.sort_unstable();
    cuts.dedup();

    let mut out_hls: Vec<(std::ops::Range<usize>, HighlightStyle)> = Vec::new();
    let mut out_fonts: Vec<(std::ops::Range<usize>, SharedString)> = Vec::new();

    for w in cuts.windows(2) {
        let (a, b) = (w[0], w[1]);
        if a >= b {
            continue;
        }
        let mut merged = HighlightStyle::default();
        let mut has_style = false;
        for (r, st) in &clean_hls {
            if r.start <= a && b <= r.end {
                if st.color.is_some() {
                    merged.color = st.color;
                }
                if st.font_weight.is_some() {
                    merged.font_weight = st.font_weight;
                }
                if st.font_style.is_some() {
                    merged.font_style = st.font_style;
                }
                if st.background_color.is_some() {
                    merged.background_color = st.background_color;
                }
                if st.underline.is_some() {
                    merged.underline = st.underline;
                }
                if st.strikethrough.is_some() {
                    merged.strikethrough = st.strikethrough;
                }
                if st.fade_out.is_some() {
                    merged.fade_out = st.fade_out;
                }
                has_style = true;
            }
        }
        if let Some(ref sr) = clean_sel {
            if sr.start <= a && b <= sr.end {
                merged.background_color = Some(sel_bg);
                has_style = true;
            }
        }
        if has_style {
            out_hls.push((a..b, merged));
        }

        if let Some((_, fam)) = clean_fonts.iter().rfind(|(r, _)| r.start <= a && b <= r.end) {
            out_fonts.push((a..b, fam.clone()));
        }
    }

    (out_hls, out_fonts)
}

struct PreviewSegmentRecorder {
    segments: Rc<RefCell<Vec<PreviewTextSegment>>>,
    selection: Option<(PreviewTextPos, PreviewTextPos)>,
    sel_bg: gpui::Hsla,
}

impl PreviewSegmentRecorder {
    fn selection_for_segment(&self, seg_idx: usize, text: &str) -> Option<std::ops::Range<usize>> {
        let (start, end) = self.selection?;
        if seg_idx < start.seg_idx || seg_idx > end.seg_idx {
            return None;
        }
        let lo = if seg_idx == start.seg_idx {
            clamp_str_char_boundary(text, start.byte_offset)
        } else {
            0
        };
        let hi = if seg_idx == end.seg_idx {
            clamp_str_char_boundary(text, end.byte_offset)
        } else {
            text.len()
        };
        if lo < hi { Some(lo..hi) } else { None }
    }

    fn push_plain(
        &mut self,
        text: String,
        sep_after: &'static str,
        copy_prefix: String,
    ) -> gpui::AnyElement {
        self.push_highlighted(text, Vec::new(), Vec::new(), Vec::new(), sep_after, copy_prefix)
    }

    fn push_highlighted(
        &mut self,
        text: String,
        base_highlights: Vec<(std::ops::Range<usize>, HighlightStyle)>,
        font_overrides: Vec<(std::ops::Range<usize>, SharedString)>,
        links: Vec<(std::ops::Range<usize>, String)>,
        sep_after: &'static str,
        copy_prefix: String,
    ) -> gpui::AnyElement {
        if text.is_empty() {
            return div().into_any_element();
        }
        let seg_idx = self.segments.borrow().len();
        let sel_range = self.selection_for_segment(seg_idx, &text);
        let (merged_hls, merged_fonts) = build_selectable_highlights_and_fonts(
            &text,
            &base_highlights,
            &font_overrides,
            sel_range,
            self.sel_bg,
        );
        let mut styled = StyledText::new(text.clone());
        if !merged_hls.is_empty() {
            styled = styled.with_highlights(merged_hls);
        }
        if !merged_fonts.is_empty() {
            styled = styled.with_font_family_overrides(merged_fonts);
        }
        let layout = styled.layout().clone();
        self.segments.borrow_mut().push(PreviewTextSegment {
            text,
            layout,
            sep_after,
            copy_prefix,
            links,
        });
        div().child(styled).into_any_element()
    }

    fn push_md_inline(
        &mut self,
        inline: &MarkdownInline,
        id_prefix: &str,
        p: &ThemePalette,
        sep_after: &'static str,
        copy_prefix: String,
    ) -> gpui::AnyElement {
        if inline.text.is_empty() {
            return div().into_any_element();
        }
        let mut highlights: Vec<(std::ops::Range<usize>, HighlightStyle)> =
            Vec::with_capacity(inline.spans.len());
        let mut font_overrides: Vec<(std::ops::Range<usize>, SharedString)> = Vec::new();
        let mut clickable_links: Vec<(std::ops::Range<usize>, String)> = Vec::new();
        let mut ext_chips: Vec<(String, String)> = Vec::new();

        for sp in &inline.spans {
            if sp.range.start >= sp.range.end
                || sp.range.end > inline.text.len()
                || !inline.text.is_char_boundary(sp.range.start)
                || !inline.text.is_char_boundary(sp.range.end)
            {
                continue;
            }
            let style = match &sp.kind {
                InlineSpanKind::Bold => HighlightStyle {
                    font_weight: Some(FontWeight::BOLD),
                    ..Default::default()
                },
                InlineSpanKind::Italic => HighlightStyle {
                    font_style: Some(FontStyle::Italic),
                    ..Default::default()
                },
                InlineSpanKind::BoldItalic => HighlightStyle {
                    font_weight: Some(FontWeight::BOLD),
                    font_style: Some(FontStyle::Italic),
                    ..Default::default()
                },
                InlineSpanKind::Strikethrough => HighlightStyle {
                    color: Some(p.text_muted),
                    strikethrough: Some(StrikethroughStyle {
                        thickness: px(1.0),
                        color: Some(p.text_muted),
                    }),
                    ..Default::default()
                },
                InlineSpanKind::Code => {
                    font_overrides.push((sp.range.clone(), SharedString::from("Menlo")));
                    HighlightStyle {
                        color: Some(p.accent),
                        background_color: Some(p.bg_elevated),
                        ..Default::default()
                    }
                }
                InlineSpanKind::Link { url } => {
                    clickable_links.push((sp.range.clone(), url.clone()));
                    if url.starts_with("http://") || url.starts_with("https://") {
                        let label = inline.text[sp.range.clone()].to_string();
                        ext_chips.push((label, url.clone()));
                    }
                    HighlightStyle {
                        color: Some(p.accent),
                        underline: Some(UnderlineStyle {
                            thickness: px(1.0),
                            color: Some(p.accent),
                            wavy: false,
                        }),
                        ..Default::default()
                    }
                }
            };
            highlights.push((sp.range.clone(), style));
        }

        let styled_el = self.push_highlighted(
            inline.text.clone(),
            highlights,
            font_overrides,
            clickable_links,
            sep_after,
            copy_prefix,
        );

        if ext_chips.is_empty() {
            return styled_el;
        }

        let mut link_row = div().flex().flex_wrap().items_center().gap_1p5().pt_1();
        for (li, (label, url)) in ext_chips.into_iter().take(4).enumerate() {
            let short_lbl: String = label.chars().take(28).collect();
            let u_open = url.clone();
            let pal = *p;
            link_row = link_row.child(
                div()
                    .id(SharedString::from(format!("{id_prefix}-lnk-{li}")))
                    .flex()
                    .items_center()
                    .gap_1()
                    .px_1p5()
                    .py(px(1.5))
                    .rounded(px(4.0))
                    .bg(pal.bg_sidebar)
                    .border_1()
                    .border_color(pal.border)
                    .cursor(CursorStyle::PointingHand)
                    .hover(move |s| s.bg(pal.bg_hover))
                    .on_mouse_down(MouseButton::Left, move |_, _, cx| {
                        let _ = open_external_url(&u_open);
                        cx.stop_propagation();
                    })
                    .child(ui_icon(UiIcon::ExternalLink, 10.5, pal.text_muted))
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(10.5))
                            .text_color(pal.accent)
                            .child(short_lbl),
                    ),
            );
        }

        div()
            .flex()
            .flex_col()
            .child(styled_el)
            .child(link_row)
            .into_any_element()
    }
}

fn attach_preview_selection_handlers(
    el: gpui::Stateful<gpui::Div>,
    surface: PreviewSurfaceId,
    focus_handle: gpui::FocusHandle,
    is_secondary_pane: bool,
    full_text_for_menu: Option<String>,
    md_link_ctx: Option<MarkdownLinkClickContext>,
    cx: &mut Context<WorkspaceApp>,
) -> gpui::Stateful<gpui::Div> {
    let fh_down = focus_handle.clone();
    let fh_right = focus_handle.clone();
    el.cursor(CursorStyle::IBeam)
        .track_focus(&focus_handle)
        .on_action(cx.listener(move |app, _: &crate::EditCopy, _window, cx| {
            app.copy_preview_selection(surface, false, cx);
        }))
        .on_action(cx.listener(move |app, _: &crate::EditSelectAll, _window, cx| {
            app.select_all_preview(surface, cx);
        }))
        .on_key_down(
            cx.listener(move |app, ev: &KeyDownEvent, _window, cx| {
                let ks = &ev.keystroke;
                let primary = ks.modifiers.platform || ks.modifiers.control;
                match ks.key.as_str() {
                    "c" if primary => {
                        app.copy_preview_selection(surface, false, cx);
                        cx.stop_propagation();
                    }
                    "a" if primary => {
                        app.select_all_preview(surface, cx);
                        cx.stop_propagation();
                    }
                    "escape" => {
                        if app.preview_selection_bounds(surface).is_some() {
                            app.clear_preview_selection(surface, cx);
                            cx.stop_propagation();
                        }
                    }
                    _ => {}
                }
            }),
        )
        .on_mouse_down(
            MouseButton::Left,
            cx.listener(move |app, ev: &MouseDownEvent, window, cx| {
                app.mark_pane_focused(is_secondary_pane, cx);
                window.focus(&fh_down, cx);
                let hit = app
                    .preview_surfaces
                    .get(&surface)
                    .and_then(|st| hit_test_preview_segments(&st.segments.borrow(), ev.position));
                if let Some(pos) = hit {
                    if let Some(st) = app.preview_surfaces.get_mut(&surface) {
                        if ev.click_count >= 3 {
                            let seg_len = st
                                .segments
                                .borrow()
                                .get(pos.seg_idx)
                                .map(|s| s.text.len())
                                .unwrap_or(0);
                            st.anchor = Some(PreviewTextPos {
                                seg_idx: pos.seg_idx,
                                byte_offset: 0,
                            });
                            st.head = Some(PreviewTextPos {
                                seg_idx: pos.seg_idx,
                                byte_offset: seg_len,
                            });
                            st.is_dragging = false;
                            st.mouse_down_pos = None;
                        } else if ev.click_count == 2 {
                            let word_range = st
                                .segments
                                .borrow()
                                .get(pos.seg_idx)
                                .map(|s| select_word_range_in_str(&s.text, pos.byte_offset))
                                .unwrap_or(pos.byte_offset..pos.byte_offset);
                            st.anchor = Some(PreviewTextPos {
                                seg_idx: pos.seg_idx,
                                byte_offset: word_range.start,
                            });
                            st.head = Some(PreviewTextPos {
                                seg_idx: pos.seg_idx,
                                byte_offset: word_range.end,
                            });
                            st.is_dragging = false;
                            st.mouse_down_pos = None;
                        } else {
                            if ev.modifiers.shift && st.anchor.is_some() {
                                st.head = Some(pos);
                            } else {
                                st.anchor = Some(pos);
                                st.head = Some(pos);
                            }
                            st.is_dragging = true;
                            st.mouse_down_pos = Some(ev.position);
                        }
                    }
                    cx.notify();
                } else {
                    app.clear_preview_selection(surface, cx);
                }
                cx.stop_propagation();
            }),
        )
        .on_mouse_move(cx.listener(move |app, ev: &MouseMoveEvent, _window, cx| {
            let is_drag = app
                .preview_surfaces
                .get(&surface)
                .is_some_and(|st| st.is_dragging);
            if !is_drag {
                return;
            }
            let hit = app
                .preview_surfaces
                .get(&surface)
                .and_then(|st| hit_test_preview_segments(&st.segments.borrow(), ev.position));
            if let Some(pos) = hit {
                if let Some(st) = app.preview_surfaces.get_mut(&surface) {
                    if st.head != Some(pos) {
                        st.head = Some(pos);
                        cx.notify();
                    }
                }
            }
        }))
        .on_mouse_up(
            MouseButton::Left,
            cx.listener(move |app, ev: &MouseUpEvent, _window, cx| {
                let mut clicked_url: Option<String> = None;
                if let Some(st) = app.preview_surfaces.get_mut(&surface) {
                    let down_pt = st.mouse_down_pos.take();
                    st.is_dragging = false;
                    let is_tiny_click = down_pt.is_some_and(|p0| {
                        let dx = f32::from(ev.position.x - p0.x).abs();
                        let dy = f32::from(ev.position.y - p0.y).abs();
                        dx < 4.0 && dy < 4.0
                    });
                    if is_tiny_click && st.normalized_selection().is_none() && md_link_ctx.is_some()
                    {
                        let segs = st.segments.borrow();
                        if let Some(hit) = hit_test_preview_segments(&segs, ev.position) {
                            if let Some(seg) = segs.get(hit.seg_idx) {
                                if let Some((_, url)) = seg
                                    .links
                                    .iter()
                                    .find(|(r, _)| hit.byte_offset >= r.start && hit.byte_offset < r.end)
                                {
                                    clicked_url = Some(url.clone());
                                }
                            }
                        }
                    }
                }
                if let (Some(url), Some(ctx)) = (clicked_url, md_link_ctx.as_ref()) {
                    app.open_markdown_inline_link(
                        &ctx.root_dir,
                        &ctx.rel_path,
                        &url,
                        &ctx.toc_anchors,
                        cx,
                    );
                }
            }),
        )
        .on_mouse_down(
            MouseButton::Right,
            cx.listener(move |app, ev: &MouseDownEvent, window, cx| {
                app.mark_pane_focused(is_secondary_pane, cx);
                window.focus(&fh_right, cx);
                let has_selection = app.preview_selection_bounds(surface).is_some();
                app.open_context_menu(
                    ContextMenuKind::PreviewSelection {
                        surface,
                        has_selection,
                        full_text: full_text_for_menu.clone(),
                    },
                    f32::from(ev.position.x),
                    f32::from(ev.position.y),
                    cx,
                );
                cx.stop_propagation();
            }),
        )
}

#[allow(dead_code)]
pub(crate) fn render_md_inline(
    inline: &MarkdownInline,
    id_prefix: &str,
    p: &ThemePalette,
) -> gpui::AnyElement {
    render_md_inline_with_code_bg(inline, id_prefix, p, p.bg_elevated, p.accent)
}

pub(crate) fn render_md_inline_with_code_bg(
    inline: &MarkdownInline,
    id_prefix: &str,
    p: &ThemePalette,
    code_bg: gpui::Hsla,
    code_fg: gpui::Hsla,
) -> gpui::AnyElement {
    if inline.text.is_empty() {
        return div().into_any_element();
    }
    if inline.spans.is_empty() {
        return div().child(inline.text.clone()).into_any_element();
    }

    let mut highlights: Vec<(std::ops::Range<usize>, HighlightStyle)> =
        Vec::with_capacity(inline.spans.len());
    let mut font_overrides: Vec<(std::ops::Range<usize>, SharedString)> = Vec::new();
    let mut links: Vec<(String, String)> = Vec::new();

    for sp in &inline.spans {
        if sp.range.start >= sp.range.end
            || sp.range.end > inline.text.len()
            || !inline.text.is_char_boundary(sp.range.start)
            || !inline.text.is_char_boundary(sp.range.end)
        {
            continue;
        }
        let style = match &sp.kind {
            InlineSpanKind::Bold => HighlightStyle {
                color: None,
                font_weight: Some(FontWeight::BOLD),
                font_style: None,
                background_color: None,
                underline: None,
                strikethrough: None,
                fade_out: None,
            },
            InlineSpanKind::Italic => HighlightStyle {
                color: None,
                font_weight: None,
                font_style: Some(FontStyle::Italic),
                background_color: None,
                underline: None,
                strikethrough: None,
                fade_out: None,
            },
            InlineSpanKind::BoldItalic => HighlightStyle {
                color: None,
                font_weight: Some(FontWeight::BOLD),
                font_style: Some(FontStyle::Italic),
                background_color: None,
                underline: None,
                strikethrough: None,
                fade_out: None,
            },
            InlineSpanKind::Strikethrough => HighlightStyle {
                color: Some(p.text_muted),
                font_weight: None,
                font_style: None,
                background_color: None,
                underline: None,
                strikethrough: Some(StrikethroughStyle {
                    thickness: px(1.0),
                    color: Some(p.text_muted),
                }),
                fade_out: None,
            },
            InlineSpanKind::Code => {
                font_overrides.push((sp.range.clone(), SharedString::from("Menlo")));
                HighlightStyle {
                    color: Some(code_fg),
                    font_weight: None,
                    font_style: None,
                    background_color: Some(code_bg),
                    underline: None,
                    strikethrough: None,
                    fade_out: None,
                }
            }
            InlineSpanKind::Link { url } => {
                if url.starts_with("http://") || url.starts_with("https://") {
                    let label = inline.text[sp.range.clone()].to_string();
                    links.push((label, url.clone()));
                }
                HighlightStyle {
                    color: Some(p.accent),
                    font_weight: None,
                    font_style: None,
                    background_color: None,
                    underline: Some(UnderlineStyle {
                        thickness: px(1.0),
                        color: Some(p.accent),
                        wavy: false,
                    }),
                    strikethrough: None,
                    fade_out: None,
                }
            }
        };
        highlights.push((sp.range.clone(), style));
    }

    let mut styled = StyledText::new(inline.text.clone()).with_highlights(highlights);
    if !font_overrides.is_empty() {
        styled = styled.with_font_family_overrides(font_overrides);
    }

    if links.is_empty() {
        return div().child(styled).into_any_element();
    }

    let mut link_row = div().flex().flex_wrap().items_center().gap_1p5().pt_1();
    for (li, (label, url)) in links.into_iter().take(4).enumerate() {
        let short_lbl: String = label.chars().take(28).collect();
        let u_open = url.clone();
        let pal = *p;
        link_row = link_row.child(
            div()
                .id(SharedString::from(format!("{id_prefix}-lnk-{li}")))
                .flex()
                .items_center()
                .gap_1()
                .px_1p5()
                .py(px(1.5))
                .rounded(px(4.0))
                .bg(pal.bg_sidebar)
                .border_1()
                .border_color(pal.border)
                .cursor(CursorStyle::PointingHand)
                .hover(move |s| s.bg(pal.bg_hover))
                .on_mouse_down(MouseButton::Left, move |_, _, _| {
                    let _ = open_external_url(&u_open);
                })
                .child(ui_icon(UiIcon::ExternalLink, 10.5, pal.text_muted))
                .child(
                    div()
                        .text_size(crate::theme::ui_px(10.5))
                        .text_color(pal.accent)
                        .child(short_lbl),
                ),
        );
    }

    div()
        .flex()
        .flex_col()
        .child(styled)
        .child(link_row)
        .into_any_element()
}

/// Compact native GPUI Markdown renderer optimized for the right-sidebar Board (`看板`) & inspector cards.
pub(crate) fn render_compact_markdown_blocks(
    blocks: &[MarkdownBlock],
    id_prefix: &str,
    p: &ThemePalette,
    muted_tone: bool,
    cx: &mut Context<WorkspaceApp>,
) -> gpui::Div {
    let body_color = if muted_tone {
        p.text_muted
    } else {
        p.text_secondary
    };
    let heading_color = if muted_tone {
        p.text_secondary
    } else {
        p.text_primary
    };
    let code_bg = if p.is_dark { p.bg_canvas } else { p.bg_sidebar };
    let code_fg = if p.is_dark { p.info } else { p.accent };

    let mut container = div().flex().flex_col().w_full().min_w_0().gap(px(5.0));

    for (blk_idx, blk) in blocks.iter().enumerate() {
        let el: gpui::AnyElement = match blk {
            MarkdownBlock::Frontmatter(pairs) => {
                let mut tags = div().flex().flex_wrap().gap_1();
                for (k, v) in pairs {
                    tags = tags.child(
                        div()
                            .flex()
                            .items_center()
                            .gap_1()
                            .px_1p5()
                            .py(px(1.5))
                            .rounded(px(4.0))
                            .bg(p.bg_sidebar)
                            .border_1()
                            .border_color(p.border)
                            .text_size(crate::theme::ui_px(9.5))
                            .child(div().text_color(p.text_muted).child(format!("{k}:")))
                            .child(div().text_color(p.text_secondary).child(v.clone())),
                    );
                }
                tags.into_any_element()
            }

            MarkdownBlock::Heading { level, content, .. } => {
                let (font_sz, top_pad, has_rule) = match level {
                    1 => (crate::theme::ui_px(13.5), 4.0, true),
                    2 => (crate::theme::ui_px(12.5), 4.0, true),
                    3 => (crate::theme::ui_px(12.0), 3.0, false),
                    _ => (crate::theme::ui_px(11.5), 2.0, false),
                };
                div()
                    .w_full()
                    .min_w_0()
                    .pt(px(top_pad))
                    .pb(if has_rule { px(3.0) } else { px(1.0) })
                    .when(has_rule, |this| this.border_b_1().border_color(p.border))
                    .text_size(font_sz)
                    .font_weight(if *level <= 2 {
                        FontWeight::BOLD
                    } else {
                        FontWeight::SEMIBOLD
                    })
                    .text_color(heading_color)
                    .child(render_md_inline_with_code_bg(
                        content,
                        &format!("{id_prefix}-h-{blk_idx}"),
                        p,
                        code_bg,
                        code_fg,
                    ))
                    .into_any_element()
            }

            MarkdownBlock::Paragraph(inline) => div()
                .w_full()
                .min_w_0()
                .text_size(crate::theme::ui_px(11.5))
                .line_height(px(19.0))
                .text_color(body_color)
                .child(render_md_inline_with_code_bg(
                    inline,
                    &format!("{id_prefix}-p-{blk_idx}"),
                    p,
                    code_bg,
                    code_fg,
                ))
                .into_any_element(),

            MarkdownBlock::List(items) => {
                let mut list_box = div().flex().flex_col().gap(px(3.0)).w_full().min_w_0();
                for (item_idx, item) in items.iter().enumerate() {
                    let indent_px = (item.indent.min(4) as f32) * 14.0;
                    let marker: gpui::AnyElement = if let Some(checked) = item.checked {
                        div()
                            .mt(px(3.0))
                            .w(px(12.0))
                            .h(px(12.0))
                            .rounded(px(3.0))
                            .flex()
                            .items_center()
                            .justify_center()
                            .flex_shrink_0()
                            .bg(if checked { p.accent } else { p.bg_sidebar })
                            .border_1()
                            .border_color(if checked { p.accent } else { p.border_strong })
                            .when(checked, |this| {
                                this.child(ui_icon(UiIcon::Check, 9.0, p.bg_canvas))
                            })
                            .into_any_element()
                    } else if item.ordered {
                        div()
                            .min_w(px(16.0))
                            .text_right()
                            .text_size(crate::theme::ui_px(10.5))
                            .font_weight(FontWeight::MEDIUM)
                            .text_color(p.text_muted)
                            .flex_shrink_0()
                            .child(format!("{}.", item.number))
                            .into_any_element()
                    } else {
                        div()
                            .w(px(10.0))
                            .text_center()
                            .text_size(crate::theme::ui_px(11.5))
                            .text_color(p.text_muted)
                            .flex_shrink_0()
                            .child("•")
                            .into_any_element()
                    };

                    list_box = list_box.child(
                        div()
                            .flex()
                            .items_start()
                            .gap_1p5()
                            .pl(px(indent_px))
                            .w_full()
                            .min_w_0()
                            .text_size(crate::theme::ui_px(11.5))
                            .line_height(px(18.5))
                            .text_color(if item.checked == Some(true) {
                                p.text_muted
                            } else {
                                body_color
                            })
                            .child(marker)
                            .child(div().flex_1().min_w_0().child(
                                render_md_inline_with_code_bg(
                                    &item.content,
                                    &format!("{id_prefix}-li-{blk_idx}-{item_idx}"),
                                    p,
                                    code_bg,
                                    code_fg,
                                ),
                            )),
                    );
                }
                list_box.into_any_element()
            }

            MarkdownBlock::Quote { callout, lines } => {
                let (bar_color, bg_color) = match callout {
                    Some(CalloutKind::Note) => (p.info, p.info_bg),
                    Some(CalloutKind::Tip) => (p.success, p.success_bg),
                    Some(CalloutKind::Important) => (p.purple, p.bg_sidebar),
                    Some(CalloutKind::Warning) => (p.warning, p.warning_bg),
                    Some(CalloutKind::Caution) => (p.danger, p.danger_bg),
                    None => (p.border_strong, p.bg_sidebar),
                };
                let mut qbox = div()
                    .flex()
                    .flex_col()
                    .gap(px(2.0))
                    .w_full()
                    .min_w_0()
                    .pl_2p5()
                    .pr_2()
                    .py_1()
                    .rounded_r(px(5.0))
                    .border_l_2()
                    .border_color(bar_color)
                    .bg(bg_color);
                if let Some(kind) = callout {
                    qbox = qbox.child(
                        div()
                            .text_size(crate::theme::ui_px(10.0))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(bar_color)
                            .child(kind.label()),
                    );
                }
                for (li, line_in) in lines.iter().enumerate() {
                    qbox = qbox.child(
                        div()
                            .text_size(crate::theme::ui_px(11.0))
                            .line_height(px(18.0))
                            .text_color(p.text_secondary)
                            .child(render_md_inline_with_code_bg(
                                line_in,
                                &format!("{id_prefix}-q-{blk_idx}-{li}"),
                                p,
                                code_bg,
                                code_fg,
                            )),
                    );
                }
                qbox.into_any_element()
            }

            MarkdownBlock::Table {
                headers,
                alignments,
                rows,
            } => {
                let col_count = headers.len().max(1);
                let mut tbl = div()
                    .id(SharedString::from(format!("{id_prefix}-tbl-{blk_idx}")))
                    .flex()
                    .flex_col()
                    .w_full()
                    .rounded(px(6.0))
                    .border_1()
                    .border_color(p.border_strong)
                    .overflow_x_scroll();
                let mut hdr_row = div()
                    .flex()
                    .items_stretch()
                    .w_full()
                    .bg(p.bg_sidebar)
                    .border_b_1()
                    .border_color(p.border_strong);
                for (c_idx, h_in) in headers.iter().enumerate() {
                    let align = alignments.get(c_idx).copied().unwrap_or(TableAlign::Left);
                    let mut cell = div()
                        .flex_1()
                        .min_w(px(68.0))
                        .px_2()
                        .py_1()
                        .text_size(crate::theme::ui_px(10.5))
                        .font_weight(FontWeight::SEMIBOLD)
                        .text_color(p.text_primary)
                        .when(c_idx + 1 < col_count, |this| {
                            this.border_r_1().border_color(p.border)
                        });
                    cell = match align {
                        TableAlign::Center => cell.text_center(),
                        TableAlign::Right => cell.text_right(),
                        TableAlign::Left => cell,
                    };
                    hdr_row = hdr_row.child(cell.child(render_md_inline_with_code_bg(
                        h_in,
                        &format!("{id_prefix}-th-{blk_idx}-{c_idx}"),
                        p,
                        code_bg,
                        code_fg,
                    )));
                }
                tbl = tbl.child(hdr_row);
                for (r_idx, row_cells) in rows.iter().enumerate() {
                    let mut tr = div()
                        .flex()
                        .items_stretch()
                        .w_full()
                        .bg(if r_idx % 2 == 1 {
                            p.bg_sidebar
                        } else {
                            p.bg_elevated
                        })
                        .when(r_idx + 1 < rows.len(), |this| {
                            this.border_b_1().border_color(p.border)
                        });
                    for c_idx in 0..col_count {
                        let align = alignments.get(c_idx).copied().unwrap_or(TableAlign::Left);
                        let mut cell = div()
                            .flex_1()
                            .min_w(px(68.0))
                            .px_2()
                            .py(px(3.0))
                            .text_size(crate::theme::ui_px(10.5))
                            .line_height(px(17.0))
                            .text_color(body_color)
                            .when(c_idx + 1 < col_count, |this| {
                                this.border_r_1().border_color(p.border)
                            });
                        cell = match align {
                            TableAlign::Center => cell.text_center(),
                            TableAlign::Right => cell.text_right(),
                            TableAlign::Left => cell,
                        };
                        if let Some(cell_in) = row_cells.get(c_idx) {
                            cell = cell.child(render_md_inline_with_code_bg(
                                cell_in,
                                &format!("{id_prefix}-td-{blk_idx}-{r_idx}-{c_idx}"),
                                p,
                                code_bg,
                                code_fg,
                            ));
                        }
                        tr = tr.child(cell);
                    }
                    tbl = tbl.child(tr);
                }
                tbl.into_any_element()
            }

            MarkdownBlock::Rule => div()
                .w_full()
                .h(px(1.0))
                .my_1()
                .bg(p.border_strong)
                .into_any_element(),

            MarkdownBlock::CodeBlock {
                lang,
                raw_code,
                lines,
            } => {
                let lang_label = if lang.trim().is_empty() {
                    "text".to_string()
                } else {
                    lang.clone()
                };
                let code_for_copy = raw_code.clone();
                let pal = *p;
                let mut code_body = div()
                    .id(SharedString::from(format!("{id_prefix}-cb-{blk_idx}")))
                    .flex()
                    .flex_col()
                    .p_2()
                    .overflow_x_scroll()
                    .font_family(SharedString::from("Menlo"))
                    .text_size(crate::theme::ui_px(10.5));
                for l in lines.iter().take(120) {
                    let mut sp_row = div()
                        .flex()
                        .flex_wrap()
                        .line_height(px(16.5));
                    if l.spans.is_empty() {
                        sp_row = sp_row.child(" ");
                    } else {
                        for sp in &l.spans {
                            sp_row = sp_row
                                .child(div().text_color(sp.color).child(sp.text.clone()));
                        }
                    }
                    code_body = code_body.child(sp_row);
                }
                div()
                    .flex()
                    .flex_col()
                    .w_full()
                    .rounded(px(6.0))
                    .bg(p.bg_canvas)
                    .border_1()
                    .border_color(p.border)
                    .overflow_hidden()
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .justify_between()
                            .h(px(22.0))
                            .px_2()
                            .bg(p.bg_sidebar)
                            .border_b_1()
                            .border_color(p.border)
                            .child(
                                div()
                                    .font_family(SharedString::from("Menlo"))
                                    .text_size(crate::theme::ui_px(9.5))
                                    .text_color(p.text_muted)
                                    .child(lang_label),
                            )
                            .child(
                                div()
                                    .id(SharedString::from(format!(
                                        "{id_prefix}-cb-copy-{blk_idx}"
                                    )))
                                    .flex()
                                    .items_center()
                                    .gap_1()
                                    .px_1()
                                    .py(px(1.0))
                                    .rounded(px(3.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .text_size(crate::theme::ui_px(9.0))
                                    .text_color(p.text_muted)
                                    .hover(move |s| s.bg(pal.bg_hover).text_color(pal.text_primary))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            cx.write_to_clipboard(ClipboardItem::new_string(
                                                code_for_copy.clone(),
                                            ));
                                            app.set_toast("已复制代码块", false, cx);
                                        }),
                                    )
                                    .child(ui_icon(UiIcon::Copy, 10.0, p.text_muted))
                                    .child("复制"),
                            ),
                    )
                    .child(code_body)
                    .into_any_element()
            }
            MarkdownBlock::Image { alt, src, resolved } => {
                let caption = if alt.trim().is_empty() {
                    src.clone()
                } else {
                    alt.clone()
                };
                if let Some((img, w, h)) = resolved {
                    let max_h = if *w > 0 && *h > 0 {
                        ((*h as f32 / (*w as f32).max(1.0)) * 280.0).clamp(80.0, 220.0)
                    } else {
                        160.0
                    };
                    div()
                        .w_full()
                        .my(px(4.0))
                        .p_1p5()
                        .rounded(px(6.0))
                        .bg(p.bg_sidebar)
                        .border_1()
                        .border_color(p.border)
                        .flex()
                        .flex_col()
                        .gap_1()
                        .child(
                            gpui::img(img.clone())
                                .max_w_full()
                                .max_h(px(max_h))
                                .rounded(px(4.0)),
                        )
                        .when(!alt.trim().is_empty(), |box_el| {
                            box_el.child(
                                div()
                                    .text_size(crate::theme::ui_px(10.0))
                                    .text_color(p.text_muted)
                                    .child(alt.clone()),
                            )
                        })
                        .into_any_element()
                } else {
                    let src_copy = src.clone();
                    div()
                        .id(SharedString::from(format!("{id_prefix}-img-{blk_idx}")))
                        .w_full()
                        .my(px(2.0))
                        .px_2()
                        .py_1()
                        .rounded(px(5.0))
                        .bg(p.bg_sidebar)
                        .border_1()
                        .border_color(p.border)
                        .cursor(CursorStyle::PointingHand)
                        .text_size(crate::theme::ui_px(10.5))
                        .text_color(p.info)
                        .hover(move |s| s.bg(p.bg_hover))
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                cx.write_to_clipboard(ClipboardItem::new_string(src_copy.clone()));
                                app.set_toast("已复制图片地址", false, cx);
                            }),
                        )
                        .child(format!("[图片] {caption}"))
                        .into_any_element()
                }
            }
        };
        container = container.child(el);
    }

    container
}

fn render_highlighted_source_lines(
    scroll_id: SharedString,
    raw_text: &str,
    highlighted: &[HighlightedLine],
    find_q: &str,
    find_match_index: usize,
    p: ThemePalette,
) -> gpui::Stateful<gpui::Div> {
    let match_lines = if !find_q.is_empty() {
        collect_case_insensitive_matches(raw_text.lines().take(2000), find_q)
    } else {
        Vec::new()
    };
    let active_match_line = if match_lines.is_empty() {
        None
    } else {
        Some(match_lines[find_match_index % match_lines.len()] + 1)
    };

    let mut code_body = div()
        .id(scroll_id)
        .flex()
        .flex_col()
        .flex_1()
        .min_h_0()
        .h_full()
        .overflow_y_scroll()
        .p_2()
        .font_family(SharedString::from("Menlo"))
        .text_size(crate::theme::ui_px(12.5));

    for line in highlighted.iter().take(2000) {
        let is_find_active = active_match_line == Some(line.line_no);
        let is_find_hit =
            !find_q.is_empty() && match_lines.binary_search(&(line.line_no - 1)).is_ok();
        let row_bg = if is_find_active {
            p.accent_bg
        } else if is_find_hit {
            p.warning_bg
        } else {
            gpui::transparent_black()
        };

        let row = div()
            .flex()
            .items_start()
            .gap_3()
            .bg(row_bg)
            .when(is_find_active, |this| {
                this.border_l_2().border_color(p.accent)
            })
            .line_height(px(19.0))
            .child(
                div()
                    .w(px(40.0))
                    .min_w(px(40.0))
                    .text_right()
                    .text_color(if is_find_active {
                        p.accent
                    } else {
                        p.text_muted
                    })
                    .child(format!("{}", line.line_no)),
            );

        let mut spans_row = div().flex().flex_wrap().flex_1().min_w_0();
        if line.spans.is_empty() {
            spans_row = spans_row.child(" ");
        } else {
            for sp in &line.spans {
                spans_row = spans_row.child(div().text_color(sp.color).child(sp.text.clone()));
            }
        }
        code_body = code_body.child(row.child(spans_row));
    }

    code_body
}

fn subtle_hint_pill(
    id: &'static str,
    shortcut: &'static str,
    label: &'static str,
    p: crate::theme::ThemePalette,
    handler: impl Fn(&gpui::MouseDownEvent, &mut Window, &mut gpui::App) + 'static,
) -> impl IntoElement {
    div()
        .id(id)
        .flex()
        .items_center()
        .gap_1p5()
        .px_2p5()
        .py_1()
        .rounded(px(6.0))
        .bg(p.bg_sidebar)
        .border_1()
        .border_color(p.border)
        .cursor(CursorStyle::PointingHand)
        .hover(move |s| s.bg(p.bg_hover).border_color(p.border_strong))
        .on_mouse_down(MouseButton::Left, handler)
        .child(
            div()
                .px_1()
                .rounded(px(3.0))
                .bg(p.bg_elevated)
                .font_family(SharedString::from("Menlo"))
                .text_size(crate::theme::ui_px(10.5))
                .text_color(p.text_secondary)
                .child(shortcut),
        )
        .child(
            div()
                .text_size(crate::theme::ui_px(11.5))
                .text_color(p.text_muted)
                .child(label),
        )
}

fn zoom_btn(
    id: SharedString,
    label: &'static str,
    tooltip: &'static str,
    p: crate::theme::ThemePalette,
    handler: impl Fn(&gpui::MouseDownEvent, &mut Window, &mut gpui::App) + 'static,
) -> impl IntoElement {
    div()
        .id(id)
        .px_1p5()
        .py(px(2.0))
        .rounded(px(4.0))
        .bg(p.bg_elevated)
        .border_1()
        .border_color(p.border)
        .cursor(CursorStyle::PointingHand)
        .tooltip(ui_tooltip(tooltip, "", p))
        .text_size(crate::theme::ui_px(11.0))
        .text_color(p.text_primary)
        .hover(move |s| s.bg(p.bg_hover))
        .on_mouse_down(MouseButton::Left, handler)
        .child(label)
}

fn pane_split_and_close_btns(
    tab_id: u64,
    pane_tag: &'static str,
    p: ThemePalette,
    cx: &mut Context<WorkspaceApp>,
) -> gpui::Div {
    div()
        .flex()
        .items_center()
        .gap_0p5()
        .pl_1()
        .ml_1()
        .border_l_1()
        .border_color(p.border)
        .flex_shrink_0()
        .child(
            div()
                .id(SharedString::from(format!(
                    "pane-split-right-{pane_tag}-{tab_id}"
                )))
                .flex()
                .items_center()
                .justify_center()
                .w(px(22.0))
                .h(px(20.0))
                .rounded(px(4.0))
                .cursor(CursorStyle::PointingHand)
                .tooltip(ui_tooltip("向右拆分终端", "", p))
                .hover(move |s| s.bg(p.bg_hover))
                .on_mouse_down(
                    MouseButton::Left,
                    cx.listener(move |app, _, window, cx| {
                        app.split_terminal_right_from_tab(tab_id, window, cx);
                        cx.stop_propagation();
                    }),
                )
                .child(ui_icon(UiIcon::SplitPane, 12.0, p.text_muted)),
        )
        .child(
            div()
                .id(SharedString::from(format!(
                    "pane-close-tab-{pane_tag}-{tab_id}"
                )))
                .flex()
                .items_center()
                .justify_center()
                .w(px(22.0))
                .h(px(20.0))
                .rounded(px(4.0))
                .cursor(CursorStyle::PointingHand)
                .tooltip(ui_tooltip("关闭选项卡", "⌘W", p))
                .hover(move |s| s.bg(p.bg_hover))
                .on_mouse_down(
                    MouseButton::Left,
                    cx.listener(move |app, _, _, cx| {
                        app.close_tab_by_id(tab_id, cx);
                        cx.stop_propagation();
                    }),
                )
                .child(ui_icon(UiIcon::X, 11.5, p.text_muted)),
        )
}

fn render_markdown_editor_toolbar(
    tab_id: u64,
    pane_tag: &'static str,
    editor: gpui::Entity<CodeEditorView>,
    p: ThemePalette,
    cx: &mut Context<WorkspaceApp>,
) -> gpui::Div {
    let sep = || {
        div()
            .w(px(1.0))
            .h(px(14.0))
            .mx_1()
            .bg(p.border_strong)
            .flex_shrink_0()
    };

    let text_btn = |key: &'static str,
                    label: &'static str,
                    tip_title: &'static str,
                    tip_hint: &'static str,
                    action: MarkdownFormatAction,
                    bold: bool,
                    italic: bool,
                    strike: bool,
                    ed: gpui::Entity<CodeEditorView>,
                    cx: &mut Context<WorkspaceApp>| {
        let mut lbl = div()
            .text_size(crate::theme::ui_px(12.0))
            .text_color(p.text_secondary)
            .when(bold, |this| this.font_weight(FontWeight::BOLD))
            .when(!bold, |this| this.font_weight(FontWeight::MEDIUM))
            .when(italic, |this| this.italic())
            .when(strike, |this| this.line_through())
            .child(label);
        if key.starts_with('h') {
            lbl = lbl.font_family(SharedString::from("Menlo"));
        }
        div()
            .id(SharedString::from(format!(
                "md-fmt-{key}-{pane_tag}-{tab_id}"
            )))
            .flex()
            .items_center()
            .justify_center()
            .min_w(px(24.0))
            .h(px(24.0))
            .px_1p5()
            .rounded(px(4.0))
            .cursor(CursorStyle::PointingHand)
            .tooltip(ui_tooltip(tip_title, tip_hint, p))
            .hover(move |s| s.bg(p.bg_hover))
            .on_mouse_down(
                MouseButton::Left,
                cx.listener(move |_app, _, window, cx| {
                    ed.update(cx, |editor_view, cx| {
                        editor_view.apply_markdown_action(action, Some(window), cx);
                    });
                    let fh = ed.read(cx).focus_handle(cx);
                    window.focus(&fh, cx);
                    cx.stop_propagation();
                }),
            )
            .child(lbl)
    };

    let icon_btn = |key: &'static str,
                    icon: UiIcon,
                    tip_title: &'static str,
                    tip_hint: &'static str,
                    action: MarkdownFormatAction,
                    ed: gpui::Entity<CodeEditorView>,
                    cx: &mut Context<WorkspaceApp>| {
        div()
            .id(SharedString::from(format!(
                "md-fmt-{key}-{pane_tag}-{tab_id}"
            )))
            .flex()
            .items_center()
            .justify_center()
            .w(px(24.0))
            .h(px(24.0))
            .rounded(px(4.0))
            .cursor(CursorStyle::PointingHand)
            .tooltip(ui_tooltip(tip_title, tip_hint, p))
            .hover(move |s| s.bg(p.bg_hover))
            .on_mouse_down(
                MouseButton::Left,
                cx.listener(move |_app, _, window, cx| {
                    ed.update(cx, |editor_view, cx| {
                        editor_view.apply_markdown_action(action, Some(window), cx);
                    });
                    let fh = ed.read(cx).focus_handle(cx);
                    window.focus(&fh, cx);
                    cx.stop_propagation();
                }),
            )
            .child(ui_icon(icon, 13.5, p.text_secondary))
    };

    div()
        .flex()
        .items_center()
        .gap_0p5()
        .h(px(32.0))
        .min_h(px(32.0))
        .px_3()
        .bg(p.bg_sidebar)
        .border_b_1()
        .border_color(p.border)
        .overflow_hidden()
        // Group 1: Paragraph & Headings
        .child(icon_btn(
            "para",
            UiIcon::Pilcrow,
            "正文段落",
            "清除标题与列表前缀",
            MarkdownFormatAction::Paragraph,
            editor.clone(),
            cx,
        ))
        .child(text_btn(
            "h1",
            "H₁",
            "一级标题",
            "# ",
            MarkdownFormatAction::Heading(1),
            false,
            false,
            false,
            editor.clone(),
            cx,
        ))
        .child(text_btn(
            "h2",
            "H₂",
            "二级标题",
            "## ",
            MarkdownFormatAction::Heading(2),
            false,
            false,
            false,
            editor.clone(),
            cx,
        ))
        .child(text_btn(
            "h3",
            "H₃",
            "三级标题",
            "### ",
            MarkdownFormatAction::Heading(3),
            false,
            false,
            false,
            editor.clone(),
            cx,
        ))
        .child(sep())
        // Group 2: Inline styles
        .child(text_btn(
            "bold",
            "B",
            "粗体",
            "**文本**",
            MarkdownFormatAction::Bold,
            true,
            false,
            false,
            editor.clone(),
            cx,
        ))
        .child(text_btn(
            "italic",
            "I",
            "斜体",
            "*文本*",
            MarkdownFormatAction::Italic,
            false,
            true,
            false,
            editor.clone(),
            cx,
        ))
        .child(text_btn(
            "strike",
            "S",
            "删除线",
            "~~文本~~",
            MarkdownFormatAction::Strikethrough,
            false,
            false,
            true,
            editor.clone(),
            cx,
        ))
        .child(sep())
        // Group 3: Lists
        .child(icon_btn(
            "ul",
            UiIcon::ListBullet,
            "无序列表",
            "- 项目",
            MarkdownFormatAction::BulletList,
            editor.clone(),
            cx,
        ))
        .child(icon_btn(
            "ol",
            UiIcon::ListOrdered,
            "有序列表",
            "1. 项目",
            MarkdownFormatAction::OrderedList,
            editor.clone(),
            cx,
        ))
        .child(icon_btn(
            "todo",
            UiIcon::ListTodo,
            "任务列表",
            "- [ ] 待办",
            MarkdownFormatAction::TaskList,
            editor.clone(),
            cx,
        ))
        .child(sep())
        // Group 4: Blockquote, Link & Image
        .child(icon_btn(
            "quote",
            UiIcon::Quote,
            "引用块",
            "> 引用",
            MarkdownFormatAction::Blockquote,
            editor.clone(),
            cx,
        ))
        .child(icon_btn(
            "link",
            UiIcon::Link,
            "插入超链接",
            "[文本](url)",
            MarkdownFormatAction::Link,
            editor.clone(),
            cx,
        ))
        .child(icon_btn(
            "img",
            UiIcon::Image,
            "插入图片",
            "![描述](路径)",
            MarkdownFormatAction::Image,
            editor.clone(),
            cx,
        ))
        .child(sep())
        // Group 5: Code, Table & Horizontal Rule
        .child(icon_btn(
            "icode",
            UiIcon::Code,
            "行内代码",
            "`code`",
            MarkdownFormatAction::InlineCode,
            editor.clone(),
            cx,
        ))
        .child(icon_btn(
            "cblock",
            UiIcon::FileCode,
            "插入代码块",
            "```",
            MarkdownFormatAction::CodeBlock,
            editor.clone(),
            cx,
        ))
        .child(icon_btn(
            "table",
            UiIcon::Table,
            "插入表格",
            "GFM 表格",
            MarkdownFormatAction::Table,
            editor.clone(),
            cx,
        ))
        .child(icon_btn(
            "hr",
            UiIcon::Minus,
            "插入分割线",
            "---",
            MarkdownFormatAction::HorizontalRule,
            editor,
            cx,
        ))
}

fn nav_btn(
    id: impl Into<gpui::ElementId>,
    label: &'static str,
    tooltip: &'static str,
    p: crate::theme::ThemePalette,
    handler: impl Fn(&gpui::MouseDownEvent, &mut Window, &mut gpui::App) + 'static,
) -> impl IntoElement {
    div()
        .id(id)
        .px_2()
        .py(px(2.0))
        .rounded(px(4.0))
        .bg(p.bg_elevated)
        .border_1()
        .border_color(p.border)
        .cursor(CursorStyle::PointingHand)
        .tooltip(ui_tooltip(tooltip, "", p))
        .text_size(crate::theme::ui_px(11.0))
        .text_color(p.text_secondary)
        .hover(move |s| s.bg(p.bg_hover).text_color(p.text_primary))
        .on_mouse_down(MouseButton::Left, handler)
        .child(label)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_build_side_by_side_diff_rows_pairs_del_and_add_with_line_numbers() {
        let lines = vec![
            DiffLine {
                kind: DiffLineKind::Meta,
                text: "--- a/demo.rs".into(),
            },
            DiffLine {
                kind: DiffLineKind::Hunk,
                text: "@@ -10,4 +10,5 @@ fn demo()".into(),
            },
            DiffLine {
                kind: DiffLineKind::Context,
                text: " let a = 1;".into(),
            },
            DiffLine {
                kind: DiffLineKind::Del,
                text: "-let b = 2;".into(),
            },
            DiffLine {
                kind: DiffLineKind::Add,
                text: "+let b = 20;".into(),
            },
            DiffLine {
                kind: DiffLineKind::Add,
                text: "+let c = 30;".into(),
            },
        ];

        let rows = build_side_by_side_diff_rows(&lines);
        assert_eq!(rows.len(), 5);
        assert!(rows[0].is_header);
        assert!(rows[1].is_header);

        // Context line
        assert_eq!(rows[2].left_line_no, Some(10));
        assert_eq!(rows[2].right_line_no, Some(10));
        assert_eq!(rows[2].left_text, "let a = 1;");

        // Paired Del + first Add
        assert_eq!(rows[3].left_line_no, Some(11));
        assert_eq!(rows[3].left_text, "let b = 2;");
        assert_eq!(rows[3].left_kind, DiffLineKind::Del);
        assert_eq!(rows[3].right_line_no, Some(11));
        assert_eq!(rows[3].right_text, "let b = 20;");
        assert_eq!(rows[3].right_kind, DiffLineKind::Add);

        // Unpaired second Add
        assert_eq!(rows[4].left_line_no, None);
        assert_eq!(rows[4].right_line_no, Some(12));
        assert_eq!(rows[4].right_text, "let c = 30;");
    }

    #[test]
    fn test_parse_delimited_table_csv_quotes_and_bounds() {
        let csv = "name,role,note\n\"gpt,v1\",worker,\"uses \"\"quotes\"\"\"\nver,verifier,ok\nextra,worker,clipped\n";
        let tbl = parse_delimited_table(csv, ',', 2, 10);
        assert_eq!(tbl.headers, vec!["name", "role", "note"]);
        assert_eq!(tbl.rows.len(), 2);
        assert!(tbl.truncated_rows);
        assert!(!tbl.truncated_cols);
        assert_eq!(tbl.rows[0], vec!["gpt,v1", "worker", "uses \"quotes\""]);
        assert_eq!(tbl.rows[1], vec!["ver", "verifier", "ok"]);

        let tsv = "a\tb\tc\n1\t2\t3\n";
        let tbl_tsv = parse_delimited_table(tsv, '\t', 10, 2);
        assert_eq!(tbl_tsv.headers, vec!["a", "b"]);
        assert!(tbl_tsv.truncated_cols);
        assert_eq!(tbl_tsv.rows[0], vec!["1", "2"]);
    }

    #[test]
    fn test_collect_case_insensitive_matches() {
        let lines = ["Alpha", "beta_token", "GAMMA TOKEN", "delta"];
        let hits = collect_case_insensitive_matches(lines, "token");
        assert_eq!(hits, vec![1, 2]);
        assert!(collect_case_insensitive_matches(lines, "   ").is_empty());
    }

    #[test]
    fn test_build_unified_and_split_diff_rows_track_file_path_and_line_numbers() {
        let lines = vec![
            DiffLine {
                kind: DiffLineKind::Meta,
                text: "diff --git a/src/foo.rs b/src/foo.rs".into(),
            },
            DiffLine {
                kind: DiffLineKind::Meta,
                text: "+++ b/src/foo.rs".into(),
            },
            DiffLine {
                kind: DiffLineKind::Hunk,
                text: "@@ -20,3 +20,4 @@ fn foo()".into(),
            },
            DiffLine {
                kind: DiffLineKind::Context,
                text: " let keep = 1;".into(),
            },
            DiffLine {
                kind: DiffLineKind::Del,
                text: "-let old = 2;".into(),
            },
            DiffLine {
                kind: DiffLineKind::Add,
                text: "+let new_a = 20;".into(),
            },
            DiffLine {
                kind: DiffLineKind::Add,
                text: "+let new_b = 30;".into(),
            },
        ];

        let unified = build_unified_diff_rows(&lines, "fallback.rs");
        assert_eq!(unified.len(), 7);
        assert_eq!(unified[3].file_path, "src/foo.rs");
        assert_eq!(unified[3].old_line_no, Some(20));
        assert_eq!(unified[3].new_line_no, Some(20));
        assert_eq!(unified[4].old_line_no, Some(21));
        assert_eq!(unified[4].new_line_no, None);
        assert_eq!(unified[5].old_line_no, None);
        assert_eq!(unified[5].new_line_no, Some(21));
        assert_eq!(unified[6].new_line_no, Some(22));

        let split = build_side_by_side_diff_rows_for_file(&lines, "fallback.rs");
        assert_eq!(split[3].file_path, "src/foo.rs");
        assert_eq!(split[4].left_line_no, Some(21));
        assert_eq!(split[4].right_line_no, Some(21));
        assert_eq!(split[5].left_line_no, None);
        assert_eq!(split[5].right_line_no, Some(22));
    }

    #[test]
    fn test_diff_no_newline_extended_headers_and_non_hunk_lines() {
        let raw_diff = concat!(
            "commit 1234567890abcdef\n",
            "Author: Tester <test@hive.local>\n",
            "diff --git a/src/new.rs b/src/new.rs\n",
            "new file mode 100644\n",
            "index 0000000..1111111\n",
            "--- /dev/null\n",
            "+++ b/src/new.rs\n",
            "@@ -1,2 +1,2 @@\n",
            " fn a() {}\n",
            "-old_tail\n",
            "\\ No newline at end of file\n",
            "+new_tail\n",
            "\\ No newline at end of file\n",
        );
        let parsed = crate::fs_browser::parse_diff_lines(raw_diff);
        assert_eq!(parsed[3].kind, DiffLineKind::Meta); // new file mode 100644
        assert_eq!(parsed[10].kind, DiffLineKind::Meta); // \ No newline at end of file
        assert_eq!(parsed[12].kind, DiffLineKind::Meta); // \ No newline at end of file

        // Unified: commit header lines before hunk must NOT receive line numbers;
        // \ No newline at end of file must NOT shift old_no/new_no.
        let unified = build_unified_diff_rows(&parsed, "fallback.rs");
        assert_eq!(unified[0].old_line_no, None);
        assert_eq!(unified[0].new_line_no, None);
        assert_eq!(unified[1].old_line_no, None);
        assert_eq!(unified[1].new_line_no, None);
        assert_eq!(unified[8].old_line_no, Some(1));
        assert_eq!(unified[8].new_line_no, Some(1));
        assert_eq!(unified[9].old_line_no, Some(2));
        assert_eq!(unified[9].new_line_no, None);
        assert_eq!(unified[10].old_line_no, None); // \ No newline
        assert_eq!(unified[10].new_line_no, None);
        assert_eq!(unified[11].old_line_no, None);
        assert_eq!(unified[11].new_line_no, Some(2));

        // Side-by-Side: Del/Add pairing MUST stay intact across `\ No newline at end of file`!
        let split = build_side_by_side_diff_rows_for_file(&parsed, "fallback.rs");
        assert!(split[0].is_header && split[0].left_line_no.is_none());
        let paired = split
            .iter()
            .find(|r| !r.is_header && r.left_kind == DiffLineKind::Del && r.right_kind == DiffLineKind::Add)
            .expect("Del and Add should remain paired across No newline marker");
        assert_eq!(paired.left_line_no, Some(2));
        assert_eq!(paired.left_text, "old_tail");
        assert_eq!(paired.right_line_no, Some(2));
        assert_eq!(paired.right_text, "new_tail");

        // Empty-state non-hunk notice text must NOT get fake line numbers.
        let empty_notice = crate::fs_browser::parse_diff_lines("(暂无可展示的文本变更: binary.png)");
        let u_empty = build_unified_diff_rows(&empty_notice, "binary.png");
        assert_eq!(u_empty[0].old_line_no, None);
        assert_eq!(u_empty[0].new_line_no, None);
        let s_empty = build_side_by_side_diff_rows_for_file(&empty_notice, "binary.png");
        assert!(s_empty[0].is_header);
        assert_eq!(s_empty[0].left_line_no, None);
        assert_eq!(s_empty[0].right_line_no, None);
    }

    #[test]
    fn test_build_selectable_highlights_and_fonts_overlapping_and_cjk() {
        let p = crate::theme::ThemeId::HiveDark.resolve(gpui::WindowAppearance::Dark);
        let text = "前缀 bold 与 `code片段` 和 link结尾";
        let bold_s = text.find("bold").unwrap();
        let bold_e = bold_s + "bold".len();
        let code_s = text.find("code片段").unwrap();
        let code_e = code_s + "code片段".len();
        let link_s = text.find("link结尾").unwrap();
        let link_e = link_s + "link结尾".len();

        let base_hls = vec![
            (
                bold_s..bold_e,
                HighlightStyle {
                    font_weight: Some(FontWeight::BOLD),
                    ..Default::default()
                },
            ),
            (
                code_s..code_e,
                HighlightStyle {
                    color: Some(p.accent),
                    background_color: Some(p.bg_elevated),
                    ..Default::default()
                },
            ),
            (
                link_s..link_e,
                HighlightStyle {
                    color: Some(p.accent),
                    ..Default::default()
                },
            ),
        ];
        let font_overrides = vec![(code_s..code_e, SharedString::from("Menlo"))];

        // Selection starts inside "bold" and ends inside "code片段" (overlapping multiple spans & CJK!)
        let sel_start = bold_s + 2;
        let sel_end = code_s + "code片".len();
        let (hls, fonts) = build_selectable_highlights_and_fonts(
            text,
            &base_hls,
            &font_overrides,
            Some(sel_start..sel_end),
            p.term_selection,
        );

        // 1. Every highlight range must be strictly increasing, non-overlapping, and UTF-8 char-aligned.
        let mut prev_end = 0usize;
        for (r, _) in &hls {
            assert!(r.start < r.end);
            assert!(r.start >= prev_end, "overlapping highlight runs: {hls:?}");
            assert!(text.is_char_boundary(r.start) && text.is_char_boundary(r.end));
            prev_end = r.end;
        }
        // 2. Selected portion inside `code片段` keeps font override AND switches background to selection.
        let sel_code = hls
            .iter()
            .find(|(r, _)| r.start == code_s && r.end == sel_end)
            .expect("expected split selected code sub-run");
        assert_eq!(sel_code.1.background_color, Some(p.term_selection));
        assert_eq!(sel_code.1.color, Some(p.accent));
        // 3. Font overrides are split cleanly at selection boundary so GPUI apply_font_family_overrides matches.
        assert_eq!(fonts.len(), 2);
        assert_eq!(fonts[0].0, code_s..sel_end);
        assert_eq!(fonts[1].0, sel_end..code_e);
    }

    #[test]
    fn test_extract_selected_text_from_slices_cross_block_and_prefix() {
        let segs: Vec<(&str, &str, &str)> = vec![
            ("标题行", "\n\n", ""),
            ("第一段正文内容", "\n\n", ""),
            ("列表项一", "\n", "- "),
            ("列表项二", "\n\n", "- "),
            ("colA", "\t", ""),
            ("colB", "\n", ""),
        ];

        // Single-segment partial selection (should NOT prepend list prefix)
        let s1 = crate::workspace::extract_selected_text_from_slices(
            &segs,
            PreviewTextPos { seg_idx: 2, byte_offset: 0 },
            PreviewTextPos { seg_idx: 2, byte_offset: "列表".len() },
        );
        assert_eq!(s1.as_deref(), Some("列表"));

        // Reverse drag across paragraph -> two list items -> table row
        let s2 = crate::workspace::extract_selected_text_from_slices(
            &segs,
            PreviewTextPos { seg_idx: 5, byte_offset: 4 },
            PreviewTextPos { seg_idx: 1, byte_offset: "第一段".len() },
        );
        assert_eq!(
            s2.as_deref(),
            Some("正文内容\n\n- 列表项一\n- 列表项二\n\ncolA\tcolB")
        );
    }
}
