use std::ops::Range;

use gpui::{
    App, Bounds, ClipboardItem, Context, CursorStyle, Element, ElementId, ElementInputHandler,
    Entity, EntityInputHandler, EventEmitter, FocusHandle, Focusable, GlobalElementId, Hsla,
    IntoElement, KeyDownEvent, LayoutId, MouseButton, MouseDownEvent, MouseMoveEvent, MouseUpEvent,
    PaintQuad, Pixels, Point, Render, ScrollDelta, ScrollEvent, ShapedLine, SharedString,
    Style, TextRun, UTF16Selection, UnderlineStyle, Window, div, fill, point, prelude::*, px,
    relative, size,
};
use unicode_segmentation::UnicodeSegmentation;

use crate::fs_browser::{HighlightedLine, highlight_code};
use crate::theme::ThemePalette;

const LINE_HEIGHT: f32 = 20.0;
const FONT_SIZE: f32 = 12.5;
const GUTTER_WIDTH: f32 = 52.0;
const TEXT_PAD_LEFT: f32 = 10.0;
const PAD_TOP: f32 = 8.0;
const MAX_UNDO_STEPS: usize = 120;

#[derive(Debug, Clone)]
pub enum CodeEditorEvent {
    Changed { is_dirty: bool },
    SaveRequested,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum MarkdownFormatAction {
    Paragraph,
    Heading(u8),
    Bold,
    Italic,
    Strikethrough,
    BulletList,
    OrderedList,
    TaskList,
    Blockquote,
    Link,
    Image,
    InlineCode,
    CodeBlock,
    Table,
    HorizontalRule,
}

fn clamp_char_boundary_str(text: &str, offset: usize) -> usize {
    let mut o = offset.min(text.len());
    while o > 0 && !text.is_char_boundary(o) {
        o -= 1;
    }
    o
}

fn strip_heading_prefix(line: &str) -> &str {
    let hashes = line.bytes().take_while(|&b| b == b'#').count();
    if (1..=6).contains(&hashes) && line.as_bytes().get(hashes) == Some(&b' ') {
        &line[hashes + 1..]
    } else {
        line
    }
}

fn strip_ordered_list_prefix(line: &str) -> Option<&str> {
    let digits = line.bytes().take_while(|b| b.is_ascii_digit()).count();
    if digits > 0 && line.as_bytes().get(digits) == Some(&b'.') && line.as_bytes().get(digits + 1) == Some(&b' ') {
        Some(&line[digits + 2..])
    } else {
        None
    }
}

fn strip_task_list_prefix(line: &str) -> Option<&str> {
    line.strip_prefix("- [ ] ")
        .or_else(|| line.strip_prefix("- [x] "))
        .or_else(|| line.strip_prefix("- [X] "))
}

fn strip_bullet_list_prefix(line: &str) -> Option<&str> {
    if strip_task_list_prefix(line).is_some() {
        return None;
    }
    line.strip_prefix("- ").or_else(|| line.strip_prefix("* "))
}

fn strip_any_list_prefix(line: &str) -> &str {
    if let Some(rest) = strip_task_list_prefix(line) {
        rest
    } else if let Some(rest) = strip_bullet_list_prefix(line) {
        rest
    } else if let Some(rest) = strip_ordered_list_prefix(line) {
        rest
    } else {
        line
    }
}

fn strip_any_block_prefix(line: &str) -> &str {
    let mut cur = line;
    loop {
        let next = if let Some(rest) = cur.strip_prefix("> ") {
            rest
        } else {
            let no_heading = strip_heading_prefix(cur);
            if no_heading.len() != cur.len() {
                no_heading
            } else {
                strip_any_list_prefix(cur)
            }
        };
        if next.len() == cur.len() {
            return cur;
        }
        cur = next;
    }
}

fn line_index_for_offset_in(line_starts: &[usize], text_len: usize, offset: usize) -> usize {
    let clamped = offset.min(text_len);
    match line_starts.binary_search(&clamped) {
        Ok(idx) => idx,
        Err(ins) => ins.saturating_sub(1),
    }
}

fn apply_inline_wrap_markdown(
    content: &str,
    sel: Range<usize>,
    marker: &str,
    placeholder: &str,
) -> (String, Range<usize>) {
    let start = clamp_char_boundary_str(content, sel.start);
    let end = clamp_char_boundary_str(content, sel.end).max(start);
    let mlen = marker.len();
    let selected = &content[start..end];

    // Case 1: Selected text itself starts and ends with marker -> unwrap
    if selected.len() >= mlen * 2 && selected.starts_with(marker) && selected.ends_with(marker) {
        let inner = &selected[mlen..selected.len() - mlen];
        let mut out = String::with_capacity(content.len().saturating_sub(mlen * 2));
        out.push_str(&content[..start]);
        out.push_str(inner);
        out.push_str(&content[end..]);
        let new_end = start + inner.len();
        return (out, start..new_end);
    }

    // Case 2: Immediately surrounding text has marker -> unwrap outer markers
    if start >= mlen
        && end + mlen <= content.len()
        && content.is_char_boundary(start - mlen)
        && content.is_char_boundary(end + mlen)
        && &content[start - mlen..start] == marker
        && &content[end..end + mlen] == marker
    {
        let mut out = String::with_capacity(content.len().saturating_sub(mlen * 2));
        out.push_str(&content[..start - mlen]);
        out.push_str(selected);
        out.push_str(&content[end + mlen..]);
        let new_start = start - mlen;
        let new_end = new_start + selected.len();
        return (out, new_start..new_end);
    }

    // Case 3: Wrap selected text (or insert placeholder when empty)
    let inner = if selected.is_empty() {
        placeholder
    } else {
        selected
    };
    let mut out = String::with_capacity(content.len() + mlen * 2 + inner.len());
    out.push_str(&content[..start]);
    out.push_str(marker);
    out.push_str(inner);
    out.push_str(marker);
    out.push_str(&content[end..]);
    let inner_start = start + mlen;
    let inner_end = inner_start + inner.len();
    (out, inner_start..inner_end)
}

pub fn apply_markdown_format_to_text(
    content: &str,
    sel: Range<usize>,
    action: MarkdownFormatAction,
) -> (String, Range<usize>) {
    let start = clamp_char_boundary_str(content, sel.start);
    let end = clamp_char_boundary_str(content, sel.end).max(start);

    match action {
        MarkdownFormatAction::Bold => {
            apply_inline_wrap_markdown(content, start..end, "**", "粗体文本")
        }
        MarkdownFormatAction::Italic => {
            apply_inline_wrap_markdown(content, start..end, "*", "斜体文本")
        }
        MarkdownFormatAction::Strikethrough => {
            apply_inline_wrap_markdown(content, start..end, "~~", "删除线文本")
        }
        MarkdownFormatAction::InlineCode => {
            apply_inline_wrap_markdown(content, start..end, "`", "code")
        }
        MarkdownFormatAction::Link => {
            let selected = &content[start..end];
            let mut out = String::with_capacity(content.len() + 24);
            out.push_str(&content[..start]);
            let new_sel = if selected.is_empty() {
                let text = "链接文本";
                out.push('[');
                let s = out.len();
                out.push_str(text);
                let e = out.len();
                out.push_str("](https://)");
                s..e
            } else {
                out.push('[');
                out.push_str(selected);
                out.push_str("](");
                let s = out.len();
                out.push_str("https://");
                let e = out.len();
                out.push(')');
                s..e
            };
            out.push_str(&content[end..]);
            (out, new_sel)
        }
        MarkdownFormatAction::Image => {
            let selected = &content[start..end];
            let alt = if selected.is_empty() {
                "图片描述"
            } else {
                selected
            };
            let path = "path/to/image.png";
            let mut out = String::with_capacity(content.len() + alt.len() + path.len() + 8);
            out.push_str(&content[..start]);
            out.push_str("![");
            out.push_str(alt);
            out.push_str("](");
            let s = out.len();
            out.push_str(path);
            let e = out.len();
            out.push(')');
            out.push_str(&content[end..]);
            (out, s..e)
        }
        MarkdownFormatAction::CodeBlock => {
            let selected = &content[start..end];
            let inner = if selected.is_empty() { "代码" } else { selected };
            let need_leading_nl = start > 0 && content.as_bytes().get(start - 1) != Some(&b'\n');
            let need_trailing_nl = end < content.len() && content.as_bytes().get(end) != Some(&b'\n');
            let mut out = String::with_capacity(content.len() + inner.len() + 16);
            out.push_str(&content[..start]);
            if need_leading_nl {
                out.push('\n');
            }
            out.push_str("```\n");
            let s = out.len();
            out.push_str(inner);
            let e = out.len();
            out.push_str("\n```");
            if need_trailing_nl {
                out.push('\n');
            }
            out.push_str(&content[end..]);
            (out, s..e)
        }
        MarkdownFormatAction::Table => {
            let tpl = "| 列 1 | 列 2 |\n| --- | --- |\n| 内容 | 内容 |";
            let need_leading_nl = start > 0 && content.as_bytes().get(start - 1) != Some(&b'\n');
            let need_trailing_nl = end < content.len() && content.as_bytes().get(end) != Some(&b'\n');
            let mut out = String::with_capacity(content.len() + tpl.len() + 8);
            out.push_str(&content[..start]);
            if need_leading_nl {
                out.push('\n');
            }
            let s = out.len() + 2;
            let e = s + "列 1".len();
            out.push_str(tpl);
            if need_trailing_nl {
                out.push('\n');
            }
            out.push_str(&content[end..]);
            (out, s..e)
        }
        MarkdownFormatAction::HorizontalRule => {
            let need_leading_nl = start > 0 && content.as_bytes().get(start - 1) != Some(&b'\n');
            let mut out = String::with_capacity(content.len() + 10);
            out.push_str(&content[..start]);
            if need_leading_nl {
                out.push('\n');
            }
            out.push_str("---\n");
            let pos = out.len();
            out.push_str(&content[end..]);
            (out, pos..pos)
        }
        MarkdownFormatAction::Paragraph
        | MarkdownFormatAction::Heading(_)
        | MarkdownFormatAction::BulletList
        | MarkdownFormatAction::OrderedList
        | MarkdownFormatAction::TaskList
        | MarkdownFormatAction::Blockquote => {
            let line_starts = compute_line_starts(content);
            let total_lines = line_starts.len();
            let start_line = line_index_for_offset_in(&line_starts, content.len(), start);
            // If selection ends right at a newline start (column 0 of next line) and is non-empty, keep end_line on previous line.
            let mut end_line = line_index_for_offset_in(&line_starts, content.len(), end);
            if end > start && end_line > start_line && line_starts[end_line] == end {
                end_line -= 1;
            }

            let lines: Vec<&str> = (0..total_lines)
                .map(|idx| {
                    let ls = line_starts[idx];
                    let le = if idx + 1 < total_lines {
                        line_starts[idx + 1].saturating_sub(1)
                    } else {
                        content.len()
                    };
                    &content[ls..le.max(ls)]
                })
                .collect();

            let selected_lines = &lines[start_line..=end_line];
            let heading_prefix = match action {
                MarkdownFormatAction::Heading(lvl) => {
                    let n = lvl.clamp(1, 3) as usize;
                    format!("{} ", "#".repeat(n))
                }
                _ => String::new(),
            };

            let all_match = match action {
                MarkdownFormatAction::Heading(_) => {
                    !selected_lines.is_empty()
                        && selected_lines
                            .iter()
                            .all(|l| l.starts_with(heading_prefix.as_str()))
                }
                MarkdownFormatAction::BulletList => {
                    !selected_lines.is_empty()
                        && selected_lines
                            .iter()
                            .all(|l| strip_bullet_list_prefix(l).is_some())
                }
                MarkdownFormatAction::OrderedList => {
                    !selected_lines.is_empty()
                        && selected_lines
                            .iter()
                            .all(|l| strip_ordered_list_prefix(l).is_some())
                }
                MarkdownFormatAction::TaskList => {
                    !selected_lines.is_empty()
                        && selected_lines
                            .iter()
                            .all(|l| strip_task_list_prefix(l).is_some())
                }
                MarkdownFormatAction::Blockquote => {
                    !selected_lines.is_empty()
                        && selected_lines.iter().all(|l| l.starts_with("> "))
                }
                _ => false,
            };

            let mut new_lines: Vec<String> = Vec::with_capacity(total_lines);
            let mut first_delta: isize = 0;
            let mut total_delta: isize = 0;

            for (idx, &line) in lines.iter().enumerate() {
                if idx >= start_line && idx <= end_line {
                    let transformed = match action {
                        MarkdownFormatAction::Paragraph => {
                            strip_any_block_prefix(line).to_string()
                        }
                        MarkdownFormatAction::Heading(_) => {
                            if all_match {
                                line.strip_prefix(heading_prefix.as_str())
                                    .unwrap_or(line)
                                    .to_string()
                            } else {
                                let clean = strip_heading_prefix(line);
                                format!("{heading_prefix}{clean}")
                            }
                        }
                        MarkdownFormatAction::BulletList => {
                            if all_match {
                                strip_bullet_list_prefix(line).unwrap_or(line).to_string()
                            } else {
                                let clean = strip_any_list_prefix(line);
                                format!("- {clean}")
                            }
                        }
                        MarkdownFormatAction::OrderedList => {
                            if all_match {
                                strip_ordered_list_prefix(line).unwrap_or(line).to_string()
                            } else {
                                let clean = strip_any_list_prefix(line);
                                let num = idx - start_line + 1;
                                format!("{num}. {clean}")
                            }
                        }
                        MarkdownFormatAction::TaskList => {
                            if all_match {
                                strip_task_list_prefix(line).unwrap_or(line).to_string()
                            } else {
                                let clean = strip_any_list_prefix(line);
                                format!("- [ ] {clean}")
                            }
                        }
                        MarkdownFormatAction::Blockquote => {
                            if all_match {
                                line.strip_prefix("> ").unwrap_or(line).to_string()
                            } else {
                                format!("> {line}")
                            }
                        }
                        _ => line.to_string(),
                    };
                    let delta = transformed.len() as isize - line.len() as isize;
                    if idx == start_line {
                        first_delta = delta;
                    }
                    total_delta += delta;
                    new_lines.push(transformed);
                } else {
                    new_lines.push(line.to_string());
                }
            }

            let out = new_lines.join("\n");
            let new_start = clamp_char_boundary_str(&out, (start as isize + first_delta).max(0) as usize);
            let new_end = clamp_char_boundary_str(
                &out,
                (end as isize + total_delta).max(new_start as isize) as usize,
            );
            (out, new_start..new_end)
        }
    }
}

struct VisualEditorRow {
    line_idx: usize,
    /// Byte range relative to the start of `line_idx`.
    sub_range: Range<usize>,
    y_top: Pixels,
    shaped: ShapedLine,
}

pub fn display_col_width(ch: char) -> usize {
    if ch == '\t' {
        return 4;
    }
    let cp = ch as u32;
    let is_wide = (0x1100..=0x115F).contains(&cp)
        || (0x2E80..=0xA4CF).contains(&cp)
        || (0xAC00..=0xD7A3).contains(&cp)
        || (0xF900..=0xFAFF).contains(&cp)
        || (0xFE10..=0xFE19).contains(&cp)
        || (0xFE30..=0xFE6F).contains(&cp)
        || (0xFF00..=0xFF60).contains(&cp)
        || (0xFFE0..=0xFFE6).contains(&cp)
        || (0x1F300..=0x1FAFF).contains(&cp)
        || (0x20000..=0x3FFFD).contains(&cp);
    if is_wide { 2 } else { 1 }
}

pub fn line_display_cols(s: &str) -> usize {
    s.chars().map(display_col_width).sum()
}

/// Splits a single logical line into soft-wrapped byte ranges bounded by `wrap_cols` monospace
/// columns, preferring whitespace/punctuation boundaries when available and always preserving
/// valid UTF-8 character boundaries.
pub fn compute_soft_wrap_ranges(line: &str, wrap_cols: usize) -> Vec<Range<usize>> {
    if line.is_empty() || wrap_cols == 0 {
        return vec![0..line.len()];
    }
    let max_cols = wrap_cols.max(8);
    let mut ranges = Vec::new();
    let mut seg_start = 0usize;

    while seg_start < line.len() {
        let mut cols = 0usize;
        let mut last_break_end: Option<usize> = None;
        let mut cut: Option<usize> = None;

        for (rel_idx, ch) in line[seg_start..].char_indices() {
            let abs_idx = seg_start + rel_idx;
            let cw = display_col_width(ch);
            if cols > 0 && cols + cw > max_cols {
                cut = Some(
                    last_break_end
                        .filter(|&b| b > seg_start && b <= abs_idx)
                        .unwrap_or(abs_idx),
                );
                break;
            }
            cols += cw;
            let next_abs = abs_idx + ch.len_utf8();
            if cols >= max_cols / 3
                && matches!(
                    ch,
                    ' ' | '\t' | ',' | ';' | ')' | ']' | '}' | '/' | '-' | '，' | '。' | '、'
                )
            {
                last_break_end = Some(next_abs);
            }
        }

        match cut {
            Some(c) if c > seg_start && c < line.len() => {
                ranges.push(seg_start..c);
                seg_start = c;
            }
            _ => {
                ranges.push(seg_start..line.len());
                break;
            }
        }
    }

    if ranges.is_empty() {
        ranges.push(0..line.len());
    }
    ranges
}

/// Computes the strict horizontal scroll ceiling for the editor canvas.
/// Returns `0.0` whenever word-wrap is enabled or when the widest line fits inside the viewport.
pub fn compute_max_scroll_x(
    word_wrap: bool,
    max_line_cols: usize,
    mono_col_px: f32,
    observed_max_px: f32,
    viewport_w: f32,
) -> f32 {
    if word_wrap {
        return 0.0;
    }
    let text_view_w = (viewport_w - GUTTER_WIDTH - TEXT_PAD_LEFT - 16.0).max(80.0);
    let content_max_w = (max_line_cols as f32 * mono_col_px).max(observed_max_px) + 24.0;
    (content_max_w - text_view_w).max(0.0)
}

fn compute_max_line_cols(content: &str, line_starts: &[usize]) -> usize {
    let mut max_cols = 0usize;
    let total = line_starts.len();
    for idx in 0..total {
        let start = line_starts[idx];
        let end = if idx + 1 < total {
            line_starts[idx + 1].saturating_sub(1)
        } else {
            content.len()
        };
        if end >= start {
            max_cols = max_cols.max(line_display_cols(&content[start..end]));
        }
    }
    max_cols
}

/// Native GPUI multi-line syntax-highlighted code & Markdown source editor
/// with virtualized viewport painting, optional soft word-wrap (enabled by default),
/// bounded horizontal scrolling, full macOS IME (`EntityInputHandler`),
/// multi-line mouse/keyboard selection, auto-indent, Tab/Shift-Tab, Undo/Redo, and `⌘S` save.
pub struct CodeEditorView {
    focus_handle: FocusHandle,
    content: String,
    saved_content: String,
    line_starts: Vec<usize>,
    ext: String,
    language: String,
    highlighted: Vec<HighlightedLine>,
    selected_range: Range<usize>,
    selection_reversed: bool,
    marked_range: Option<Range<usize>>,
    preferred_col_chars: Option<usize>,
    undo_stack: Vec<(String, Range<usize>)>,
    redo_stack: Vec<(String, Range<usize>)>,
    scroll_y: f32,
    scroll_x: f32,
    word_wrap: bool,
    read_only: bool,
    max_line_cols: usize,
    observed_max_line_px: f32,
    mono_col_px: f32,
    viewport_bounds: Option<Bounds<Pixels>>,
    visual_rows: Vec<VisualEditorRow>,
    is_selecting: bool,
    find_query: String,
    active_jump_line: Option<usize>,
    palette: ThemePalette,
}

impl EventEmitter<CodeEditorEvent> for CodeEditorView {}

impl Focusable for CodeEditorView {
    fn focus_handle(&self, _: &App) -> FocusHandle {
        self.focus_handle.clone()
    }
}

fn normalize_newlines(raw: &str) -> String {
    if raw.contains('\r') {
        raw.replace("\r\n", "\n").replace('\r', "\n")
    } else {
        raw.to_string()
    }
}

fn compute_line_starts(text: &str) -> Vec<usize> {
    let mut starts = vec![0usize];
    for (idx, b) in text.bytes().enumerate() {
        if b == b'\n' {
            starts.push(idx + 1);
        }
    }
    starts
}

impl CodeEditorView {
    pub fn new(
        initial_text: &str,
        ext: impl Into<String>,
        palette: ThemePalette,
        cx: &mut Context<Self>,
    ) -> Self {
        let content = normalize_newlines(initial_text);
        let ext = ext.into();
        let line_starts = compute_line_starts(&content);
        let max_line_cols = compute_max_line_cols(&content, &line_starts);
        let (language, highlighted) = highlight_code(&content, &ext, &palette);
        Self {
            focus_handle: cx.focus_handle(),
            saved_content: content.clone(),
            content,
            line_starts,
            ext,
            language,
            highlighted,
            selected_range: 0..0,
            selection_reversed: false,
            marked_range: None,
            preferred_col_chars: None,
            undo_stack: Vec::new(),
            redo_stack: Vec::new(),
            scroll_y: 0.0,
            scroll_x: 0.0,
            word_wrap: true,
            read_only: false,
            max_line_cols,
            observed_max_line_px: 0.0,
            mono_col_px: 7.55,
            viewport_bounds: None,
            visual_rows: Vec::new(),
            is_selecting: false,
            find_query: String::new(),
            active_jump_line: None,
            palette,
        }
    }

    pub fn with_word_wrap(mut self, enabled: bool) -> Self {
        self.word_wrap = enabled;
        if enabled {
            self.scroll_x = 0.0;
        }
        self
    }

    pub fn with_read_only(mut self, read_only: bool) -> Self {
        self.read_only = read_only;
        self
    }

    pub fn is_read_only(&self) -> bool {
        self.read_only
    }

    pub fn set_word_wrap(&mut self, enabled: bool, cx: &mut Context<Self>) {
        if self.word_wrap != enabled {
            self.word_wrap = enabled;
            self.scroll_x = 0.0;
            self.observed_max_line_px = 0.0;
            self.scroll_y = self.clamp_scroll_y(self.scroll_y);
            self.ensure_cursor_visible();
            cx.notify();
        }
    }

    pub fn text(&self) -> &str {
        &self.content
    }

    #[allow(dead_code)]
    pub fn language(&self) -> &str {
        &self.language
    }

    pub fn line_count(&self) -> usize {
        self.line_starts.len().max(1)
    }

    pub fn is_dirty(&self) -> bool {
        self.content != self.saved_content
    }

    pub fn cursor_line_col(&self) -> (usize, usize) {
        let off = self.cursor_offset();
        let line_idx = self.line_index_for_offset(off);
        let ls = self.line_starts[line_idx];
        let col = self.content[ls..off].chars().count();
        (line_idx + 1, col + 1)
    }

    pub fn mark_saved(&mut self, cx: &mut Context<Self>) {
        self.saved_content = self.content.clone();
        cx.emit(CodeEditorEvent::Changed { is_dirty: false });
        cx.notify();
    }

    pub fn set_palette(&mut self, palette: ThemePalette, cx: &mut Context<Self>) {
        self.palette = palette;
        let (lang, hl) = highlight_code(&self.content, &self.ext, &self.palette);
        self.language = lang;
        self.highlighted = hl;
        cx.notify();
    }

    pub fn set_find_query(&mut self, query: String, cx: &mut Context<Self>) {
        let lower = query.trim().to_lowercase();
        if self.find_query != lower {
            self.find_query = lower;
            cx.notify();
        }
    }

    pub fn jump_to_line(&mut self, line_1based: usize, cx: &mut Context<Self>) {
        let idx = line_1based.saturating_sub(1).min(self.line_count().saturating_sub(1));
        self.active_jump_line = Some(idx);
        let off = self.line_starts[idx];
        self.selected_range = off..off;
        self.selection_reversed = false;
        self.preferred_col_chars = None;
        let vis_row = self.visual_row_for_offset(off);
        let target_y = (vis_row as f32 * LINE_HEIGHT - 120.0).max(0.0);
        self.scroll_y = self.clamp_scroll_y(target_y);
        cx.notify();
    }

    pub fn apply_markdown_action(
        &mut self,
        action: MarkdownFormatAction,
        window: Option<&Window>,
        cx: &mut Context<Self>,
    ) {
        if self.read_only {
            return;
        }
        let (next_text, next_sel) =
            apply_markdown_format_to_text(&self.content, self.selected_range.clone(), action);
        if next_text == self.content && next_sel == self.selected_range {
            return;
        }
        self.push_undo();
        self.content = next_text;
        let s = self.clamp_to_char_boundary(next_sel.start);
        let e = self.clamp_to_char_boundary(next_sel.end).max(s);
        self.selected_range = s..e;
        self.selection_reversed = false;
        self.marked_range = None;
        self.preferred_col_chars = None;
        if let Some(w) = window {
            w.notify_text_selection_changed(&self.focus_handle);
        }
        self.rebuild_after_edit(cx);
    }

    fn rebuild_after_edit(&mut self, cx: &mut Context<Self>) {
        self.line_starts = compute_line_starts(&self.content);
        self.max_line_cols = compute_max_line_cols(&self.content, &self.line_starts);
        self.observed_max_line_px = 0.0;
        let (lang, hl) = highlight_code(&self.content, &self.ext, &self.palette);
        self.language = lang;
        self.highlighted = hl;
        self.scroll_x = self.clamp_scroll_x(self.scroll_x);
        self.ensure_cursor_visible();
        cx.emit(CodeEditorEvent::Changed {
            is_dirty: self.is_dirty(),
        });
        cx.notify();
    }

    fn push_undo(&mut self) {
        self.undo_stack
            .push((self.content.clone(), self.selected_range.clone()));
        if self.undo_stack.len() > MAX_UNDO_STEPS {
            self.undo_stack.remove(0);
        }
        self.redo_stack.clear();
    }

    fn cursor_offset(&self) -> usize {
        if self.selection_reversed {
            self.selected_range.start
        } else {
            self.selected_range.end
        }
    }

    fn line_index_for_offset(&self, offset: usize) -> usize {
        let clamped = offset.min(self.content.len());
        match self.line_starts.binary_search(&clamped) {
            Ok(idx) => idx,
            Err(ins) => ins.saturating_sub(1),
        }
    }

    fn line_range_bytes(&self, line_idx: usize) -> Range<usize> {
        let idx = line_idx.min(self.line_starts.len().saturating_sub(1));
        let start = self.line_starts[idx];
        let end = if idx + 1 < self.line_starts.len() {
            self.line_starts[idx + 1].saturating_sub(1)
        } else {
            self.content.len()
        };
        start..end.max(start)
    }

    fn line_str(&self, line_idx: usize) -> &str {
        let r = self.line_range_bytes(line_idx);
        &self.content[r]
    }

    fn clamp_to_char_boundary(&self, offset: usize) -> usize {
        let mut o = offset.min(self.content.len());
        while o > 0 && !self.content.is_char_boundary(o) {
            o -= 1;
        }
        o
    }

    fn offset_to_utf16(&self, offset: usize) -> usize {
        let target = self.clamp_to_char_boundary(offset);
        self.content[..target].encode_utf16().count()
    }

    fn offset_from_utf16(&self, utf16_offset: usize) -> usize {
        let mut utf16 = 0usize;
        let mut utf8 = 0usize;
        for ch in self.content.chars() {
            if utf16 >= utf16_offset {
                break;
            }
            utf16 += ch.len_utf16();
            utf8 += ch.len_utf8();
        }
        utf8
    }

    fn range_to_utf16(&self, range: &Range<usize>) -> Range<usize> {
        self.offset_to_utf16(range.start)..self.offset_to_utf16(range.end)
    }

    fn range_from_utf16(&self, range_utf16: &Range<usize>) -> Range<usize> {
        self.offset_from_utf16(range_utf16.start)..self.offset_from_utf16(range_utf16.end)
    }

    fn previous_boundary(&self, offset: usize) -> usize {
        let off = self.clamp_to_char_boundary(offset);
        if off == 0 {
            return 0;
        }
        let line_idx = self.line_index_for_offset(off);
        let ls = self.line_starts[line_idx];
        if off == ls {
            return off.saturating_sub(1);
        }
        let slice = &self.content[ls..off];
        slice
            .grapheme_indices(true)
            .next_back()
            .map(|(i, _)| ls + i)
            .unwrap_or(ls)
    }

    fn next_boundary(&self, offset: usize) -> usize {
        let off = self.clamp_to_char_boundary(offset);
        if off >= self.content.len() {
            return self.content.len();
        }
        if self.content.as_bytes()[off] == b'\n' {
            return (off + 1).min(self.content.len());
        }
        let line_idx = self.line_index_for_offset(off);
        let lr = self.line_range_bytes(line_idx);
        let tail = &self.content[off..lr.end];
        tail.grapheme_indices(true)
            .nth(1)
            .map(|(i, _)| off + i)
            .unwrap_or(lr.end)
    }

    fn prev_word_boundary(&self, offset: usize) -> usize {
        let off = self.clamp_to_char_boundary(offset);
        if off == 0 {
            return 0;
        }
        let mut idx = off;
        let chars: Vec<(usize, char)> = self.content[..off].char_indices().collect();
        let mut i = chars.len();
        while i > 0 && chars[i - 1].1.is_whitespace() {
            i -= 1;
            idx = chars[i].0;
        }
        while i > 0 && (chars[i - 1].1.is_alphanumeric() || chars[i - 1].1 == '_') {
            i -= 1;
            idx = chars[i].0;
        }
        if idx == off && i > 0 {
            idx = chars[i - 1].0;
        }
        idx
    }

    fn next_word_boundary(&self, offset: usize) -> usize {
        let off = self.clamp_to_char_boundary(offset);
        if off >= self.content.len() {
            return self.content.len();
        }
        let tail = &self.content[off..];
        let mut iter = tail.char_indices().peekable();
        let mut end = 0usize;
        while let Some(&(i, ch)) = iter.peek() {
            if ch.is_whitespace() {
                end = i + ch.len_utf8();
                iter.next();
            } else {
                break;
            }
        }
        let mut advanced_word = false;
        while let Some(&(i, ch)) = iter.peek() {
            if ch.is_alphanumeric() || ch == '_' {
                end = i + ch.len_utf8();
                advanced_word = true;
                iter.next();
            } else {
                break;
            }
        }
        if !advanced_word && end == 0 {
            if let Some((_, ch)) = iter.next() {
                end = ch.len_utf8();
            }
        }
        (off + end).min(self.content.len())
    }

    fn move_to(&mut self, offset: usize, keep_preferred_col: bool, window: Option<&Window>, cx: &mut Context<Self>) {
        let clamped = self.clamp_to_char_boundary(offset);
        self.selected_range = clamped..clamped;
        self.selection_reversed = false;
        if !keep_preferred_col {
            self.preferred_col_chars = None;
        }
        self.ensure_cursor_visible();
        if let Some(w) = window {
            w.notify_text_selection_changed(&self.focus_handle);
        }
        cx.notify();
    }

    fn select_to(&mut self, offset: usize, keep_preferred_col: bool, window: Option<&Window>, cx: &mut Context<Self>) {
        let clamped = self.clamp_to_char_boundary(offset);
        if self.selection_reversed {
            self.selected_range.start = clamped;
        } else {
            self.selected_range.end = clamped;
        }
        if self.selected_range.end < self.selected_range.start {
            self.selection_reversed = !self.selection_reversed;
            self.selected_range = self.selected_range.end..self.selected_range.start;
        }
        if !keep_preferred_col {
            self.preferred_col_chars = None;
        }
        self.ensure_cursor_visible();
        if let Some(w) = window {
            w.notify_text_selection_changed(&self.focus_handle);
        }
        cx.notify();
    }

    fn move_vertical(&mut self, delta_lines: isize, extend_sel: bool, window: &Window, cx: &mut Context<Self>) {
        let cur = self.cursor_offset();
        let cur_line = self.line_index_for_offset(cur);
        let cur_ls = self.line_starts[cur_line];
        let col_chars = self
            .preferred_col_chars
            .unwrap_or_else(|| self.content[cur_ls..cur].chars().count());
        self.preferred_col_chars = Some(col_chars);

        let max_line = self.line_count().saturating_sub(1) as isize;
        let target_line = (cur_line as isize + delta_lines).clamp(0, max_line) as usize;
        let lr = self.line_range_bytes(target_line);
        let line_slice = &self.content[lr.clone()];
        let mut target_off = lr.end;
        for (ci, (bi, _)) in line_slice.char_indices().enumerate() {
            if ci == col_chars {
                target_off = lr.start + bi;
                break;
            }
        }
        if extend_sel {
            self.select_to(target_off, true, Some(window), cx);
        } else {
            self.move_to(target_off, true, Some(window), cx);
        }
    }

    fn replace_range_internal(&mut self, range: Range<usize>, replacement: &str, cx: &mut Context<Self>) {
        if self.read_only {
            return;
        }
        let start = self.clamp_to_char_boundary(range.start);
        let end = self.clamp_to_char_boundary(range.end).max(start);
        let norm = normalize_newlines(replacement);
        self.push_undo();
        self.content.replace_range(start..end, &norm);
        let next = start + norm.len();
        self.selected_range = next..next;
        self.selection_reversed = false;
        self.marked_range = None;
        self.preferred_col_chars = None;
        self.rebuild_after_edit(cx);
    }

    fn indent_selection(&mut self, unindent: bool, cx: &mut Context<Self>) {
        if self.read_only {
            return;
        }
        let indent_unit = match self.ext.as_str() {
            "ts" | "tsx" | "js" | "jsx" | "json" | "yaml" | "yml" | "html" | "css" | "md" => "  ",
            _ => "    ",
        };
        if self.selected_range.is_empty() && !unindent {
            self.replace_range_internal(self.selected_range.clone(), indent_unit, cx);
            return;
        }
        let start_line = self.line_index_for_offset(self.selected_range.start);
        let end_line = self.line_index_for_offset(self.selected_range.end);
        self.push_undo();

        let mut new_lines: Vec<String> = Vec::with_capacity(self.line_count());
        let mut first_delta: isize = 0;
        let mut total_delta: isize = 0;

        for idx in 0..self.line_count() {
            let line = self.line_str(idx);
            if idx >= start_line && idx <= end_line {
                if unindent {
                    let removed = if let Some(rest) = line.strip_prefix(indent_unit) {
                        new_lines.push(rest.to_string());
                        indent_unit.len() as isize
                    } else if let Some(rest) = line.strip_prefix('\t') {
                        new_lines.push(rest.to_string());
                        1
                    } else {
                        let spaces = line.bytes().take_while(|&b| b == b' ').count().min(indent_unit.len());
                        new_lines.push(line[spaces..].to_string());
                        spaces as isize
                    };
                    if idx == start_line {
                        first_delta = -removed;
                    }
                    total_delta -= removed;
                } else {
                    new_lines.push(format!("{indent_unit}{line}"));
                    if idx == start_line {
                        first_delta = indent_unit.len() as isize;
                    }
                    total_delta += indent_unit.len() as isize;
                }
            } else {
                new_lines.push(line.to_string());
            }
        }

        self.content = new_lines.join("\n");
        let new_start = (self.selected_range.start as isize + first_delta).max(0) as usize;
        let new_end = (self.selected_range.end as isize + total_delta)
            .max(new_start as isize) as usize;
        self.selected_range =
            self.clamp_to_char_boundary(new_start)..self.clamp_to_char_boundary(new_end);
        self.preferred_col_chars = None;
        self.rebuild_after_edit(cx);
    }

    fn insert_newline_with_indent(&mut self, cx: &mut Context<Self>) {
        if self.read_only {
            return;
        }
        let start = self.selected_range.start;
        let line_idx = self.line_index_for_offset(start);
        let ls = self.line_starts[line_idx];
        let prefix = &self.content[ls..start.min(self.content.len())];
        let leading_ws: String = prefix
            .chars()
            .take_while(|c| *c == ' ' || *c == '\t')
            .collect();
        let insert = format!("\n{leading_ws}");
        self.replace_range_internal(self.selected_range.clone(), &insert, cx);
    }

    fn undo(&mut self, cx: &mut Context<Self>) {
        if self.read_only {
            return;
        }
        if let Some((prev_text, prev_sel)) = self.undo_stack.pop() {
            self.redo_stack
                .push((self.content.clone(), self.selected_range.clone()));
            self.content = prev_text;
            let s = self.clamp_to_char_boundary(prev_sel.start);
            let e = self.clamp_to_char_boundary(prev_sel.end).max(s);
            self.selected_range = s..e;
            self.selection_reversed = false;
            self.marked_range = None;
            self.rebuild_after_edit(cx);
        }
    }

    fn redo(&mut self, cx: &mut Context<Self>) {
        if self.read_only {
            return;
        }
        if let Some((next_text, next_sel)) = self.redo_stack.pop() {
            self.undo_stack
                .push((self.content.clone(), self.selected_range.clone()));
            self.content = next_text;
            let s = self.clamp_to_char_boundary(next_sel.start);
            let e = self.clamp_to_char_boundary(next_sel.end).max(s);
            self.selected_range = s..e;
            self.selection_reversed = false;
            self.marked_range = None;
            self.rebuild_after_edit(cx);
        }
    }

    fn effective_wrap_cols_for_width(&self, viewport_w: f32) -> usize {
        if !self.word_wrap {
            return 0;
        }
        let avail_px = (viewport_w - GUTTER_WIDTH - TEXT_PAD_LEFT - 18.0).max(96.0);
        let col_px = self.mono_col_px.max(6.0);
        ((avail_px / col_px).floor() as usize).max(12)
    }

    fn current_wrap_cols(&self) -> usize {
        let vw = self
            .viewport_bounds
            .map(|b| f32::from(b.size.width))
            .unwrap_or(800.0);
        self.effective_wrap_cols_for_width(vw)
    }

    fn total_visual_rows(&self) -> usize {
        if !self.word_wrap {
            return self.line_count();
        }
        let wrap_cols = self.current_wrap_cols();
        let mut total = 0usize;
        for li in 0..self.line_count() {
            total += compute_soft_wrap_ranges(self.line_str(li), wrap_cols).len();
        }
        total.max(1)
    }

    fn visual_row_for_offset(&self, offset: usize) -> usize {
        let clamped = self.clamp_to_char_boundary(offset);
        let target_line = self.line_index_for_offset(clamped);
        if !self.word_wrap {
            return target_line;
        }
        let wrap_cols = self.current_wrap_cols();
        let mut row = 0usize;
        for li in 0..target_line {
            row += compute_soft_wrap_ranges(self.line_str(li), wrap_cols).len();
        }
        let lr = self.line_range_bytes(target_line);
        let local = clamped.saturating_sub(lr.start);
        let segs = compute_soft_wrap_ranges(&self.content[lr], wrap_cols);
        for (si, seg) in segs.iter().enumerate() {
            let is_last = si + 1 == segs.len();
            if local < seg.end || (is_last && local <= seg.end) {
                return row + si;
            }
        }
        row + segs.len().saturating_sub(1)
    }

    fn max_scroll_y(&self) -> f32 {
        let view_h = self
            .viewport_bounds
            .map(|b| f32::from(b.size.height))
            .unwrap_or(400.0);
        let content_h = self.total_visual_rows() as f32 * LINE_HEIGHT + PAD_TOP * 2.0 + 40.0;
        (content_h - view_h).max(0.0)
    }

    fn clamp_scroll_y(&self, y: f32) -> f32 {
        y.clamp(0.0, self.max_scroll_y())
    }

    fn max_scroll_x(&self) -> f32 {
        let view_w = self
            .viewport_bounds
            .map(|b| f32::from(b.size.width))
            .unwrap_or(800.0);
        compute_max_scroll_x(
            self.word_wrap,
            self.max_line_cols,
            self.mono_col_px,
            self.observed_max_line_px,
            view_w,
        )
    }

    fn clamp_scroll_x(&self, x: f32) -> f32 {
        x.clamp(0.0, self.max_scroll_x())
    }

    fn ensure_cursor_visible(&mut self) {
        let Some(bounds) = self.viewport_bounds else {
            return;
        };
        let view_h = f32::from(bounds.size.height).max(LINE_HEIGHT * 2.0);
        let cur_off = self.cursor_offset();
        let cur_vis_row = self.visual_row_for_offset(cur_off);
        let line_top = PAD_TOP + cur_vis_row as f32 * LINE_HEIGHT;
        let line_bottom = line_top + LINE_HEIGHT;

        if line_top < self.scroll_y + LINE_HEIGHT {
            self.scroll_y = self.clamp_scroll_y((line_top - LINE_HEIGHT).max(0.0));
        } else if line_bottom > self.scroll_y + view_h - LINE_HEIGHT {
            self.scroll_y = self.clamp_scroll_y(line_bottom - view_h + LINE_HEIGHT);
        }

        if self.word_wrap {
            self.scroll_x = 0.0;
        } else {
            let text_view_w =
                (f32::from(bounds.size.width) - GUTTER_WIDTH - TEXT_PAD_LEFT - 16.0).max(80.0);
            let li = self.line_index_for_offset(cur_off);
            let ls = self.line_starts[li];
            let cursor_x = line_display_cols(&self.content[ls..cur_off]) as f32 * self.mono_col_px;
            if cursor_x < self.scroll_x + 24.0 {
                self.scroll_x = self.clamp_scroll_x((cursor_x - 24.0).max(0.0));
            } else if cursor_x > self.scroll_x + text_view_w - 24.0 {
                self.scroll_x = self.clamp_scroll_x(cursor_x - text_view_w + 36.0);
            }
        }
    }

    fn offset_for_mouse_position(&self, pos: Point<Pixels>) -> usize {
        let Some(bounds) = self.viewport_bounds else {
            return self.content.len();
        };
        let text_left = bounds.left()
            + px(GUTTER_WIDTH + TEXT_PAD_LEFT - if self.word_wrap { 0.0 } else { self.scroll_x });
        let rel_x = (pos.x - text_left).max(px(0.0));

        if !self.visual_rows.is_empty() {
            let hit = self
                .visual_rows
                .iter()
                .find(|r| pos.y >= r.y_top && pos.y < r.y_top + px(LINE_HEIGHT))
                .or_else(|| {
                    if pos.y < self.visual_rows[0].y_top {
                        self.visual_rows.first()
                    } else {
                        self.visual_rows.last()
                    }
                });
            if let Some(row) = hit {
                let lr = self.line_range_bytes(row.line_idx);
                let sub_len = row.sub_range.end.saturating_sub(row.sub_range.start);
                let local_in_sub = row.shaped.closest_index_for_x(rel_x).min(sub_len);
                return self.clamp_to_char_boundary(lr.start + row.sub_range.start + local_in_sub);
            }
        }

        let rel_y = f32::from(pos.y - bounds.top()) + self.scroll_y - PAD_TOP;
        let line_idx = if rel_y < 0.0 {
            0
        } else {
            ((rel_y / LINE_HEIGHT).floor() as usize).min(self.line_count().saturating_sub(1))
        };
        let lr = self.line_range_bytes(line_idx);
        let approx_col = (f32::from(rel_x) / self.mono_col_px.max(6.0)).round() as usize;
        let slice = &self.content[lr.clone()];
        slice
            .char_indices()
            .nth(approx_col)
            .map(|(bi, _)| lr.start + bi)
            .unwrap_or(lr.end)
    }

    fn select_word_at(&mut self, offset: usize, window: &Window, cx: &mut Context<Self>) {
        let off = self.clamp_to_char_boundary(offset);
        let line_idx = self.line_index_for_offset(off);
        let lr = self.line_range_bytes(line_idx);
        let line = &self.content[lr.clone()];
        let rel = off.saturating_sub(lr.start).min(line.len());

        let is_word = |c: char| c.is_alphanumeric() || c == '_';
        let mut s = rel;
        for (bi, ch) in line[..rel].char_indices().rev() {
            if is_word(ch) {
                s = bi;
            } else {
                break;
            }
        }
        let mut e = rel;
        for (bi, ch) in line[rel..].char_indices() {
            if is_word(ch) {
                e = rel + bi + ch.len_utf8();
            } else {
                break;
            }
        }
        self.selected_range = (lr.start + s)..(lr.start + e);
        self.selection_reversed = false;
        window.notify_text_selection_changed(&self.focus_handle);
        cx.notify();
    }

    fn on_mouse_down(
        &mut self,
        event: &MouseDownEvent,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        window.focus(&self.focus_handle, cx);
        let off = self.offset_for_mouse_position(event.position);
        if event.click_count >= 3 {
            let li = self.line_index_for_offset(off);
            let lr = self.line_range_bytes(li);
            self.selected_range = lr;
            self.selection_reversed = false;
            self.is_selecting = false;
            window.notify_text_selection_changed(&self.focus_handle);
            cx.notify();
        } else if event.click_count == 2 {
            self.select_word_at(off, window, cx);
            self.is_selecting = false;
        } else {
            self.is_selecting = true;
            if event.modifiers.shift {
                self.select_to(off, false, Some(window), cx);
            } else {
                self.move_to(off, false, Some(window), cx);
            }
        }
        cx.stop_propagation();
    }

    fn on_mouse_up(&mut self, _: &MouseUpEvent, _window: &mut Window, _: &mut Context<Self>) {
        self.is_selecting = false;
    }

    fn on_mouse_move(
        &mut self,
        event: &MouseMoveEvent,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        if self.is_selecting {
            let off = self.offset_for_mouse_position(event.position);
            self.select_to(off, false, Some(window), cx);
        }
    }

    fn on_scroll_wheel(
        &mut self,
        event: &ScrollEvent,
        _window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let (dx, dy) = match event.delta {
            ScrollDelta::Lines(pt) => (pt.x * 24.0, pt.y * LINE_HEIGHT * 3.0),
            ScrollDelta::Pixels(pt) => (f32::from(pt.x), f32::from(pt.y)),
        };
        let next_y = self.clamp_scroll_y(self.scroll_y - dy);
        let next_x = if self.word_wrap {
            0.0
        } else {
            self.clamp_scroll_x(self.scroll_x - dx)
        };
        if (next_y - self.scroll_y).abs() > 0.1 || (next_x - self.scroll_x).abs() > 0.1 {
            self.scroll_y = next_y;
            self.scroll_x = next_x;
            cx.notify();
        }
    }

    fn on_key_down(&mut self, event: &KeyDownEvent, window: &mut Window, cx: &mut Context<Self>) {
        let ks = &event.keystroke;
        let cmd = ks.modifiers.platform;
        let ctrl = ks.modifiers.control;
        let alt = ks.modifiers.alt;
        let shift = ks.modifiers.shift;
        let primary = cmd || ctrl;

        if self.marked_range.is_some() {
            return;
        }

        match ks.key.as_str() {
            "s" if primary => {
                if !self.read_only {
                    cx.emit(CodeEditorEvent::SaveRequested);
                }
                cx.stop_propagation();
            }
            "z" if primary && shift => {
                if !self.read_only {
                    self.redo(cx);
                }
                cx.stop_propagation();
            }
            "y" if primary => {
                if !self.read_only {
                    self.redo(cx);
                }
                cx.stop_propagation();
            }
            "z" if primary => {
                if !self.read_only {
                    self.undo(cx);
                }
                cx.stop_propagation();
            }
            "a" if primary => {
                self.selected_range = 0..self.content.len();
                self.selection_reversed = false;
                window.notify_text_selection_changed(&self.focus_handle);
                cx.notify();
                cx.stop_propagation();
            }
            "c" if primary => {
                if !self.selected_range.is_empty() {
                    let s = self.content[self.selected_range.clone()].to_string();
                    cx.write_to_clipboard(ClipboardItem::new_string(s));
                }
                cx.stop_propagation();
            }
            "x" if primary => {
                if !self.read_only && !self.selected_range.is_empty() {
                    let s = self.content[self.selected_range.clone()].to_string();
                    cx.write_to_clipboard(ClipboardItem::new_string(s));
                    self.replace_range_internal(self.selected_range.clone(), "", cx);
                }
                cx.stop_propagation();
            }
            "v" if primary => {
                if !self.read_only {
                    if let Some(txt) = crate::terminal::read_clipboard_text_robust(cx) {
                        self.replace_range_internal(self.selected_range.clone(), &txt, cx);
                    }
                }
                cx.stop_propagation();
            }
            "enter" => {
                if !self.read_only {
                    self.insert_newline_with_indent(cx);
                }
                cx.stop_propagation();
            }
            "tab" => {
                if !self.read_only {
                    self.indent_selection(shift, cx);
                }
                cx.stop_propagation();
            }
            "backspace" => {
                if !self.read_only {
                    if self.selected_range.is_empty() {
                        let cur = self.cursor_offset();
                        let prev = if alt {
                            self.prev_word_boundary(cur)
                        } else if cmd {
                            let li = self.line_index_for_offset(cur);
                            self.line_starts[li]
                        } else {
                            self.previous_boundary(cur)
                        };
                        if prev < cur {
                            self.replace_range_internal(prev..cur, "", cx);
                        }
                    } else {
                        self.replace_range_internal(self.selected_range.clone(), "", cx);
                    }
                }
                cx.stop_propagation();
            }
            "delete" => {
                if !self.read_only {
                    if self.selected_range.is_empty() {
                        let cur = self.cursor_offset();
                        let next = if alt {
                            self.next_word_boundary(cur)
                        } else {
                            self.next_boundary(cur)
                        };
                        if next > cur {
                            self.replace_range_internal(cur..next, "", cx);
                        }
                    } else {
                        self.replace_range_internal(self.selected_range.clone(), "", cx);
                    }
                }
                cx.stop_propagation();
            }
            "left" => {
                let target = if cmd {
                    let li = self.line_index_for_offset(self.cursor_offset());
                    let lr = self.line_range_bytes(li);
                    let first_non_ws = self.content[lr.clone()]
                        .find(|c: char| !c.is_whitespace())
                        .map(|i| lr.start + i)
                        .unwrap_or(lr.start);
                    if self.cursor_offset() == first_non_ws {
                        lr.start
                    } else {
                        first_non_ws
                    }
                } else if alt {
                    self.prev_word_boundary(self.cursor_offset())
                } else if !shift && !self.selected_range.is_empty() {
                    self.selected_range.start
                } else {
                    self.previous_boundary(self.cursor_offset())
                };
                if shift {
                    self.select_to(target, false, Some(window), cx);
                } else {
                    self.move_to(target, false, Some(window), cx);
                }
                cx.stop_propagation();
            }
            "right" => {
                let target = if cmd {
                    let li = self.line_index_for_offset(self.cursor_offset());
                    self.line_range_bytes(li).end
                } else if alt {
                    self.next_word_boundary(self.cursor_offset())
                } else if !shift && !self.selected_range.is_empty() {
                    self.selected_range.end
                } else {
                    self.next_boundary(self.cursor_offset())
                };
                if shift {
                    self.select_to(target, false, Some(window), cx);
                } else {
                    self.move_to(target, false, Some(window), cx);
                }
                cx.stop_propagation();
            }
            "up" => {
                if cmd {
                    if shift {
                        self.select_to(0, false, Some(window), cx);
                    } else {
                        self.move_to(0, false, Some(window), cx);
                    }
                } else {
                    self.move_vertical(-1, shift, window, cx);
                }
                cx.stop_propagation();
            }
            "down" => {
                if cmd {
                    let end = self.content.len();
                    if shift {
                        self.select_to(end, false, Some(window), cx);
                    } else {
                        self.move_to(end, false, Some(window), cx);
                    }
                } else {
                    self.move_vertical(1, shift, window, cx);
                }
                cx.stop_propagation();
            }
            "pageup" => {
                self.move_vertical(-18, shift, window, cx);
                cx.stop_propagation();
            }
            "pagedown" => {
                self.move_vertical(18, shift, window, cx);
                cx.stop_propagation();
            }
            "home" => {
                let li = self.line_index_for_offset(self.cursor_offset());
                let target = self.line_starts[li];
                if shift {
                    self.select_to(target, false, Some(window), cx);
                } else {
                    self.move_to(target, false, Some(window), cx);
                }
                cx.stop_propagation();
            }
            "end" => {
                let li = self.line_index_for_offset(self.cursor_offset());
                let target = self.line_range_bytes(li).end;
                if shift {
                    self.select_to(target, false, Some(window), cx);
                } else {
                    self.move_to(target, false, Some(window), cx);
                }
                cx.stop_propagation();
            }
            _ => {}
        }
    }
}

impl EntityInputHandler for CodeEditorView {
    fn text_for_range(
        &mut self,
        range_utf16: Range<usize>,
        actual_range: &mut Option<Range<usize>>,
        _window: &mut Window,
        _cx: &mut Context<Self>,
    ) -> Option<String> {
        let range = self.range_from_utf16(&range_utf16);
        let start = self.clamp_to_char_boundary(range.start);
        let end = self.clamp_to_char_boundary(range.end).max(start);
        *actual_range = Some(self.range_to_utf16(&(start..end)));
        Some(self.content[start..end].to_string())
    }

    fn selected_text_range(
        &mut self,
        _ignore_disabled_input: bool,
        _window: &mut Window,
        _cx: &mut Context<Self>,
    ) -> Option<UTF16Selection> {
        Some(UTF16Selection {
            range: self.range_to_utf16(&self.selected_range),
            reversed: self.selection_reversed,
        })
    }

    fn marked_text_range(
        &self,
        _window: &mut Window,
        _cx: &mut Context<Self>,
    ) -> Option<Range<usize>> {
        self.marked_range.as_ref().map(|r| self.range_to_utf16(r))
    }

    fn unmark_text(&mut self, _window: &mut Window, cx: &mut Context<Self>) {
        self.marked_range = None;
        crate::text_input::set_ime_composing_focus(&self.focus_handle, false, cx);
        cx.notify();
    }

    fn replace_text_in_range(
        &mut self,
        range_utf16: Option<Range<usize>>,
        new_text: &str,
        _window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        if self.read_only {
            return;
        }
        let range = range_utf16
            .as_ref()
            .map(|r| self.range_from_utf16(r))
            .or_else(|| self.marked_range.clone())
            .unwrap_or_else(|| self.selected_range.clone());
        self.replace_range_internal(range, new_text, cx);
        crate::text_input::set_ime_composing_focus(&self.focus_handle, false, cx);
    }

    fn replace_and_mark_text_in_range(
        &mut self,
        range_utf16: Option<Range<usize>>,
        new_text: &str,
        new_selected_range_utf16: Option<Range<usize>>,
        _window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        if self.read_only {
            return;
        }
        let range = range_utf16
            .as_ref()
            .map(|r| self.range_from_utf16(r))
            .or_else(|| self.marked_range.clone())
            .unwrap_or_else(|| self.selected_range.clone());

        let start = self.clamp_to_char_boundary(range.start);
        let end = self.clamp_to_char_boundary(range.end).max(start);
        let norm = normalize_newlines(new_text);

        if self.marked_range.is_none() {
            self.push_undo();
        }
        self.content.replace_range(start..end, &norm);
        if !norm.is_empty() {
            self.marked_range = Some(start..start + norm.len());
        } else {
            self.marked_range = None;
        }
        let ins_utf16 = self.offset_to_utf16(start);
        let ins_len = norm.encode_utf16().count();
        self.selected_range = new_selected_range_utf16
            .map(|sel| {
                self.range_from_utf16(
                    &(ins_utf16 + sel.start.min(ins_len)..ins_utf16 + sel.end.min(ins_len)),
                )
            })
            .unwrap_or_else(|| start + norm.len()..start + norm.len());
        self.selection_reversed = false;
        crate::text_input::set_ime_composing_focus(
            &self.focus_handle,
            self.marked_range.is_some(),
            cx,
        );
        self.rebuild_after_edit(cx);
    }

    fn bounds_for_range(
        &mut self,
        range_utf16: Range<usize>,
        bounds: Bounds<Pixels>,
        window: &mut Window,
        _cx: &mut Context<Self>,
    ) -> Option<Bounds<Pixels>> {
        let range = self.range_from_utf16(&range_utf16);
        let off = self.clamp_to_char_boundary(range.start);
        let li = self.line_index_for_offset(off);
        let lr = self.line_range_bytes(li);
        let line_str = &self.content[lr.clone()];
        let local_start = off.saturating_sub(lr.start);
        let local_end = self
            .clamp_to_char_boundary(range.end.clamp(off, lr.end))
            .saturating_sub(lr.start);
        let text_left = bounds.left()
            + px(GUTTER_WIDTH + TEXT_PAD_LEFT - if self.word_wrap { 0.0 } else { self.scroll_x });

        let sub = if self.word_wrap {
            let wrap_cols = self.effective_wrap_cols_for_width(f32::from(bounds.size.width).max(200.0));
            let segs = compute_soft_wrap_ranges(line_str, wrap_cols);
            segs.iter()
                .enumerate()
                .find_map(|(si, seg)| {
                    let is_last = si + 1 == segs.len();
                    if local_start < seg.end || (is_last && local_start <= seg.end) {
                        Some(seg.clone())
                    } else {
                        None
                    }
                })
                .unwrap_or(0..line_str.len())
        } else {
            0..line_str.len()
        };

        let sub_str = &line_str[sub.clone()];
        let s_in_sub = local_start
            .saturating_sub(sub.start)
            .min(sub_str.len());
        let e_in_sub = local_end
            .min(sub.end)
            .saturating_sub(sub.start)
            .min(sub_str.len());

        let mut mono_font = window.text_style().font();
        mono_font.family = SharedString::from("JetBrains Mono");
        mono_font.weight = gpui::FontWeight::NORMAL;
        mono_font.fallbacks = Some(gpui::FontFallbacks::from_fonts(vec![
            "Menlo".to_string(),
            "PingFang SC".to_string(),
            "Hiragino Sans GB".to_string(),
            "Apple Symbols".to_string(),
        ]));
        let (x0, x1) = if sub_str.is_empty() {
            (px(0.0), px(2.0))
        } else {
            let run = TextRun {
                len: sub_str.len(),
                font: mono_font,
                color: self.palette.text_primary,
                background_color: None,
                underline: None,
                strikethrough: None,
            };
            let shaped = window.text_system().shape_line(
                SharedString::from(sub_str.to_string()),
                px(FONT_SIZE),
                &[run],
                None,
            );
            let a = shaped.x_for_index(s_in_sub);
            let b = shaped.x_for_index(e_in_sub).max(a + px(2.0));
            (a, b)
        };

        let vis_row = self.visual_row_for_offset(off);
        let max_top = (bounds.bottom() - px(LINE_HEIGHT)).max(bounds.top());
        let y_top = (bounds.top() + px(PAD_TOP + vis_row as f32 * LINE_HEIGHT - self.scroll_y))
            .clamp(bounds.top(), max_top);
        let x_start = (text_left + x0).clamp(bounds.left(), bounds.right());
        let width = (x1 - x0).max(px(2.0));
        Some(Bounds::new(
            point(x_start, y_top),
            size(width, px(LINE_HEIGHT)),
        ))
    }

    fn character_index_for_point(
        &mut self,
        pt: Point<Pixels>,
        _window: &mut Window,
        _cx: &mut Context<Self>,
    ) -> Option<usize> {
        let off = self.offset_for_mouse_position(pt);
        Some(self.offset_to_utf16(off))
    }
}

struct CodeEditorCanvas {
    editor: Entity<CodeEditorView>,
}

struct PreparedEditorLine {
    line_idx: usize,
    sub_range: Range<usize>,
    y_top: Pixels,
    row_bg: Option<Hsla>,
    gutter_shaped: Option<ShapedLine>,
    code_shaped: ShapedLine,
    sel_quad: Option<PaintQuad>,
    cursor_quad: Option<PaintQuad>,
}

struct CodeEditorPrepaint {
    mono_col_px: f32,
    frame_max_line_px: f32,
    lines: Vec<PreparedEditorLine>,
}

fn slice_runs_for_subrange(runs: &[TextRun], sub: &Range<usize>) -> Vec<TextRun> {
    if sub.is_empty() {
        return Vec::new();
    }
    let mut out = Vec::new();
    let mut cursor = 0usize;
    for r in runs {
        let r_end = cursor + r.len;
        if r_end > sub.start && cursor < sub.end {
            let os = cursor.max(sub.start);
            let oe = r_end.min(sub.end);
            if oe > os {
                let mut nr = r.clone();
                nr.len = oe - os;
                out.push(nr);
            }
        }
        cursor = r_end;
        if cursor >= sub.end {
            break;
        }
    }
    out
}

fn build_line_runs(
    line_text: &str,
    hl_line: Option<&HighlightedLine>,
    marked_local: Option<Range<usize>>,
    font: gpui::Font,
    default_color: Hsla,
    accent: Hsla,
) -> Vec<TextRun> {
    if line_text.is_empty() {
        return Vec::new();
    }
    let mut base_runs: Vec<(Range<usize>, Hsla)> = Vec::new();
    let mut cursor = 0usize;
    if let Some(hl) = hl_line {
        for sp in &hl.spans {
            if cursor >= line_text.len() {
                break;
            }
            let sp_len = sp.text.len().min(line_text.len() - cursor);
            if sp_len > 0 && line_text.is_char_boundary(cursor + sp_len) {
                base_runs.push((cursor..cursor + sp_len, sp.color));
                cursor += sp_len;
            }
        }
    }
    if cursor < line_text.len() {
        base_runs.push((cursor..line_text.len(), default_color));
    }
    if base_runs.is_empty() {
        base_runs.push((0..line_text.len(), default_color));
    }

    let Some(marked) = marked_local else {
        return base_runs
            .into_iter()
            .filter(|(r, _)| !r.is_empty())
            .map(|(r, c)| TextRun {
                len: r.end - r.start,
                font: font.clone(),
                color: c,
                background_color: None,
                underline: None,
                strikethrough: None,
            })
            .collect();
    };

    let ms = marked.start.min(line_text.len());
    let me = marked.end.min(line_text.len()).max(ms);
    let mut out = Vec::new();
    for (r, c) in base_runs {
        if r.end <= ms || r.start >= me {
            out.push(TextRun {
                len: r.end - r.start,
                font: font.clone(),
                color: c,
                background_color: None,
                underline: None,
                strikethrough: None,
            });
            continue;
        }
        if r.start < ms {
            out.push(TextRun {
                len: ms - r.start,
                font: font.clone(),
                color: c,
                background_color: None,
                underline: None,
                strikethrough: None,
            });
        }
        let os = r.start.max(ms);
        let oe = r.end.min(me);
        if oe > os {
            out.push(TextRun {
                len: oe - os,
                font: font.clone(),
                color: c,
                background_color: None,
                underline: Some(UnderlineStyle {
                    color: Some(accent),
                    thickness: px(1.5),
                    wavy: false,
                }),
                strikethrough: None,
            });
        }
        if r.end > me {
            out.push(TextRun {
                len: r.end - me,
                font: font.clone(),
                color: c,
                background_color: None,
                underline: None,
                strikethrough: None,
            });
        }
    }
    out
}

impl Element for CodeEditorCanvas {
    type RequestLayoutState = ();
    type PrepaintState = CodeEditorPrepaint;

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
        let ed = self.editor.read(cx);
        let p = ed.palette;
        let total_lines = ed.line_count();
        let view_h = f32::from(bounds.size.height).max(LINE_HEIGHT);
        let view_w = f32::from(bounds.size.width).max(200.0);
        let scroll_y = ed.scroll_y;
        let word_wrap = ed.word_wrap;
        let scroll_x = if word_wrap { 0.0 } else { ed.scroll_x };

        let mut mono_font = window.text_style().font();
        mono_font.family = SharedString::from("JetBrains Mono");
        mono_font.weight = gpui::FontWeight::NORMAL;
        mono_font.fallbacks = Some(gpui::FontFallbacks::from_fonts(vec![
            "Menlo".to_string(),
            "PingFang SC".to_string(),
            "Hiragino Sans GB".to_string(),
            "Apple Symbols".to_string(),
        ]));

        // Measure actual monospace cell advance for JetBrains Mono at FONT_SIZE
        let probe_run = TextRun {
            len: 8,
            font: mono_font.clone(),
            color: p.text_primary,
            background_color: None,
            underline: None,
            strikethrough: None,
        };
        let probe_shaped = window.text_system().shape_line(
            SharedString::from("MMMMMMMM"),
            px(FONT_SIZE),
            &[probe_run],
            None,
        );
        let mono_col_px = (f32::from(probe_shaped.width) / 8.0).clamp(6.0, 14.0);
        let wrap_cols = if word_wrap {
            let avail_px = (view_w - GUTTER_WIDTH - TEXT_PAD_LEFT - 18.0).max(96.0);
            ((avail_px / mono_col_px).floor() as usize).max(12)
        } else {
            0
        };

        let first_vis_row = ((scroll_y - PAD_TOP) / LINE_HEIGHT).floor().max(0.0) as usize;
        let vis_count = (view_h / LINE_HEIGHT).ceil() as usize + 4;
        let last_vis_row = first_vis_row + vis_count;

        let cursor_off = ed.cursor_offset();
        let cursor_line = ed.line_index_for_offset(cursor_off);
        let sel = ed.selected_range.clone();
        let marked = ed.marked_range.clone();
        let find_q = ed.find_query.clone();

        let text_left = bounds.left() + px(GUTTER_WIDTH + TEXT_PAD_LEFT - scroll_x);
        let mut prepared = Vec::with_capacity(vis_count + 2);
        let mut frame_max_line_px: f32 = 0.0;

        let mut push_subrow = |li: usize,
                               lr: &Range<usize>,
                               line_str: &str,
                               full_runs: &[TextRun],
                               sub: Range<usize>,
                               sub_idx: usize,
                               total_subs: usize,
                               vis_row: usize,
                               row_bg: Option<Hsla>,
                               is_cursor_line: bool| {
            let y_top = bounds.top() + px(PAD_TOP + vis_row as f32 * LINE_HEIGHT - scroll_y);
            let gutter_shaped = if sub_idx == 0 {
                let gutter_str = SharedString::from(format!("{}", li + 1));
                let gutter_run = TextRun {
                    len: gutter_str.len(),
                    font: mono_font.clone(),
                    color: if is_cursor_line {
                        p.text_primary
                    } else {
                        p.text_muted
                    },
                    background_color: None,
                    underline: None,
                    strikethrough: None,
                };
                Some(window.text_system().shape_line(
                    gutter_str,
                    px(11.0),
                    &[gutter_run],
                    None,
                ))
            } else {
                None
            };

            let sub_str = &line_str[sub.clone()];
            let sub_runs = if sub.start == 0 && sub.end == line_str.len() {
                full_runs.to_vec()
            } else {
                slice_runs_for_subrange(full_runs, &sub)
            };
            let code_shaped = window.text_system().shape_line(
                SharedString::from(sub_str.to_string()),
                px(FONT_SIZE),
                &sub_runs,
                None,
            );
            frame_max_line_px = frame_max_line_px.max(f32::from(code_shaped.width));

            let abs_sub_start = lr.start + sub.start;
            let abs_sub_end = lr.start + sub.end;
            let is_last_sub = sub_idx + 1 == total_subs;

            let sel_quad = if !sel.is_empty() && sel.start <= abs_sub_end && sel.end >= abs_sub_start
            {
                let local_s = sel.start.saturating_sub(abs_sub_start).min(sub_str.len());
                let local_e = sel.end.saturating_sub(abs_sub_start).min(sub_str.len());
                let x0 = code_shaped.x_for_index(local_s);
                let mut x1 = code_shaped.x_for_index(local_e);
                if is_last_sub && sel.end > lr.end {
                    x1 += px(8.0);
                }
                if x1 > x0 {
                    Some(fill(
                        Bounds::from_corners(
                            point(text_left + x0, y_top + px(1.0)),
                            point(text_left + x1, y_top + px(LINE_HEIGHT - 1.0)),
                        ),
                        p.accent_bg,
                    ))
                } else {
                    None
                }
            } else {
                None
            };

            let cursor_in_sub = is_cursor_line
                && sel.is_empty()
                && cursor_off >= abs_sub_start
                && (cursor_off < abs_sub_end || (is_last_sub && cursor_off <= abs_sub_end));
            let cursor_quad = if cursor_in_sub {
                let local_c = cursor_off.saturating_sub(abs_sub_start).min(sub_str.len());
                let cx_pos = code_shaped.x_for_index(local_c);
                Some(fill(
                    Bounds::new(
                        point(text_left + cx_pos, y_top + px(1.5)),
                        size(px(1.75), px(LINE_HEIGHT - 3.0)),
                    ),
                    p.accent,
                ))
            } else {
                None
            };

            prepared.push(PreparedEditorLine {
                line_idx: li,
                sub_range: sub,
                y_top,
                row_bg,
                gutter_shaped,
                code_shaped,
                sel_quad,
                cursor_quad,
            });
        };

        if !word_wrap {
            let first_line = first_vis_row.min(total_lines.saturating_sub(1));
            let last_line = last_vis_row.min(total_lines.saturating_sub(1));
            for li in first_line..=last_line {
                let lr = ed.line_range_bytes(li);
                let line_str = &ed.content[lr.clone()];
                let is_cursor_line = li == cursor_line;
                let is_find_hit = !find_q.is_empty() && line_str.to_lowercase().contains(&find_q);
                let row_bg = if is_find_hit {
                    Some(p.warning_bg)
                } else if is_cursor_line {
                    Some(p.bg_hover)
                } else {
                    None
                };
                let marked_local = marked.as_ref().and_then(|mr| {
                    let s = mr.start.max(lr.start);
                    let e = mr.end.min(lr.end);
                    (e > s).then_some((s - lr.start)..(e - lr.start))
                });
                let runs = build_line_runs(
                    line_str,
                    ed.highlighted.get(li),
                    marked_local,
                    mono_font.clone(),
                    p.text_primary,
                    p.accent,
                );
                push_subrow(
                    li,
                    &lr,
                    line_str,
                    &runs,
                    0..line_str.len(),
                    0,
                    1,
                    li,
                    row_bg,
                    is_cursor_line,
                );
            }
        } else {
            let mut cur_vis_row = 0usize;
            for li in 0..total_lines {
                let lr = ed.line_range_bytes(li);
                let line_str = &ed.content[lr.clone()];
                let segs = compute_soft_wrap_ranges(line_str, wrap_cols);
                let seg_count = segs.len();
                let end_vis_row = cur_vis_row + seg_count;
                if end_vis_row <= first_vis_row {
                    cur_vis_row = end_vis_row;
                    continue;
                }
                if cur_vis_row > last_vis_row {
                    break;
                }
                let is_cursor_line = li == cursor_line;
                let is_find_hit = !find_q.is_empty() && line_str.to_lowercase().contains(&find_q);
                let row_bg = if is_find_hit {
                    Some(p.warning_bg)
                } else if is_cursor_line {
                    Some(p.bg_hover)
                } else {
                    None
                };
                let marked_local = marked.as_ref().and_then(|mr| {
                    let s = mr.start.max(lr.start);
                    let e = mr.end.min(lr.end);
                    (e > s).then_some((s - lr.start)..(e - lr.start))
                });
                let runs = build_line_runs(
                    line_str,
                    ed.highlighted.get(li),
                    marked_local,
                    mono_font.clone(),
                    p.text_primary,
                    p.accent,
                );
                for (si, sub) in segs.into_iter().enumerate() {
                    let vr = cur_vis_row + si;
                    if vr < first_vis_row || vr > last_vis_row {
                        continue;
                    }
                    push_subrow(
                        li,
                        &lr,
                        line_str,
                        &runs,
                        sub,
                        si,
                        seg_count,
                        vr,
                        row_bg,
                        is_cursor_line,
                    );
                }
                cur_vis_row = end_vis_row;
            }
        }

        CodeEditorPrepaint {
            mono_col_px,
            frame_max_line_px,
            lines: prepared,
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
        let (focus_handle, p, scroll_x, read_only) = {
            let ed = self.editor.read(cx);
            (
                ed.focus_handle.clone(),
                ed.palette,
                if ed.word_wrap { 0.0 } else { ed.scroll_x },
                ed.read_only,
            )
        };

        window.handle_input(
            &focus_handle,
            ElementInputHandler::new(bounds, self.editor.clone()),
            cx,
        );

        let focused = focus_handle.is_focused(window);
        let gutter_right = bounds.left() + px(GUTTER_WIDTH);
        let text_left = gutter_right + px(TEXT_PAD_LEFT - scroll_x);

        // Editor canvas background & gutter separator
        window.paint_quad(fill(bounds, p.bg_editor));
        window.paint_quad(fill(
            Bounds::new(bounds.origin, size(px(GUTTER_WIDTH), bounds.size.height)),
            p.bg_sidebar,
        ));
        window.paint_quad(fill(
            Bounds::new(
                point(gutter_right, bounds.top()),
                size(px(1.0), bounds.size.height),
            ),
            p.border,
        ));

        let mut cached_rows: Vec<VisualEditorRow> = Vec::with_capacity(prepaint.lines.len());

        for mut item in prepaint.lines.drain(..) {
            if let Some(bg) = item.row_bg {
                window.paint_quad(fill(
                    Bounds::new(
                        point(gutter_right + px(1.0), item.y_top),
                        size(
                            (bounds.size.width - px(GUTTER_WIDTH + 1.0)).max(px(0.0)),
                            px(LINE_HEIGHT),
                        ),
                    ),
                    bg,
                ));
            }
            if let Some(sel) = item.sel_quad.take() {
                window.paint_quad(sel);
            }

            // Right-align line number inside gutter (only on first visual sub-row of a logical line)
            if let Some(gutter) = item.gutter_shaped.take() {
                let gw = gutter.width;
                let gx = (gutter_right - gw - px(10.0)).max(bounds.left() + px(4.0));
                let _ = gutter.paint(
                    point(gx, item.y_top + px(1.5)),
                    px(LINE_HEIGHT),
                    gpui::TextAlign::Left,
                    None,
                    window,
                    cx,
                );
            }

            // Paint syntax-highlighted code text
            let _ = item.code_shaped.paint(
                point(text_left, item.y_top),
                px(LINE_HEIGHT),
                gpui::TextAlign::Left,
                None,
                window,
                cx,
            );

            if focused && !read_only {
                if let Some(cur) = item.cursor_quad.take() {
                    window.paint_quad(cur);
                }
            }

            cached_rows.push(VisualEditorRow {
                line_idx: item.line_idx,
                sub_range: item.sub_range,
                y_top: item.y_top,
                shaped: item.code_shaped,
            });
        }

        let mono_col_px = prepaint.mono_col_px;
        let frame_max_line_px = prepaint.frame_max_line_px;
        self.editor.update(cx, |ed, _| {
            ed.viewport_bounds = Some(bounds);
            ed.mono_col_px = mono_col_px;
            if !ed.word_wrap {
                ed.observed_max_line_px = ed.observed_max_line_px.max(frame_max_line_px);
                ed.scroll_x = ed.clamp_scroll_x(ed.scroll_x);
            } else {
                ed.scroll_x = 0.0;
            }
            ed.visual_rows = cached_rows;
        });
    }
}

impl Render for CodeEditorView {
    fn render(&mut self, _window: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        div()
            .size_full()
            .min_h_0()
            .min_w_0()
            .overflow_hidden()
            .cursor(CursorStyle::IBeam)
            .track_focus(&self.focus_handle)
            .on_action(cx.listener(|this, _: &crate::EditUndo, _window, cx| {
                if !this.read_only {
                    this.undo(cx);
                }
            }))
            .on_action(cx.listener(|this, _: &crate::EditRedo, _window, cx| {
                if !this.read_only {
                    this.redo(cx);
                }
            }))
            .on_action(cx.listener(|this, _: &crate::EditCopy, _window, cx| {
                if !this.selected_range.is_empty() {
                    let s = this.content[this.selected_range.clone()].to_string();
                    cx.write_to_clipboard(ClipboardItem::new_string(s));
                }
            }))
            .on_action(cx.listener(|this, _: &crate::EditCut, _window, cx| {
                if !this.read_only && !this.selected_range.is_empty() {
                    let s = this.content[this.selected_range.clone()].to_string();
                    cx.write_to_clipboard(ClipboardItem::new_string(s));
                    this.replace_range_internal(this.selected_range.clone(), "", cx);
                }
            }))
            .on_action(cx.listener(|this, _: &crate::EditPaste, _window, cx| {
                if !this.read_only {
                    if let Some(txt) = crate::terminal::read_clipboard_text_robust(cx) {
                        this.replace_range_internal(this.selected_range.clone(), &txt, cx);
                    }
                }
            }))
            .on_action(cx.listener(|this, _: &crate::EditSelectAll, window, cx| {
                this.selected_range = 0..this.content.len();
                this.selection_reversed = false;
                window.notify_text_selection_changed(&this.focus_handle);
                cx.notify();
            }))
            .on_mouse_down(MouseButton::Left, cx.listener(Self::on_mouse_down))
            .on_mouse_up(MouseButton::Left, cx.listener(Self::on_mouse_up))
            .on_mouse_move(cx.listener(Self::on_mouse_move))
            .on_scroll(cx.listener(Self::on_scroll_wheel))
            .on_key_down(cx.listener(Self::on_key_down))
            .child(CodeEditorCanvas {
                editor: cx.entity().clone(),
            })
    }
}

/// Pure key-policy guard shared between `CodeEditorView::on_key_down` and unit tests:
/// read-only editors still allow copy/select-all and navigation keys while blocking all edits.
pub(crate) fn allow_editor_key_action(read_only: bool, key: &str, primary: bool) -> bool {
    if !read_only {
        return true;
    }
    match key {
        "c" | "a" if primary => true,
        "left" | "right" | "up" | "down" | "home" | "end" | "pageup" | "pagedown" => true,
        _ => false,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_normalize_and_line_starts() {
        let s = normalize_newlines("fn main() {\r\n    println!(\"hi\");\r\n}\r\n");
        assert_eq!(s, "fn main() {\n    println!(\"hi\");\n}\n");
        let starts = compute_line_starts(&s);
        assert_eq!(starts.len(), 4);
        assert_eq!(starts[0], 0);
        assert_eq!(starts[1], 12);
    }

    #[test]
    fn test_build_line_runs_handles_marked_ime_segment() {
        let palette = crate::theme::ThemeId::HiveDark.resolve(gpui::WindowAppearance::Dark);
        let (_, hl) = highlight_code("let 你好 = 42;", "rs", &palette);
        let font = gpui::Font {
            family: SharedString::from("Menlo"),
            features: Default::default(),
            fallbacks: None,
            weight: gpui::FontWeight::NORMAL,
            style: gpui::FontStyle::Normal,
        };
        let runs = build_line_runs(
            "let 你好 = 42;",
            hl.first(),
            Some(4..10),
            font,
            palette.text_primary,
            palette.accent,
        );
        let total_len: usize = runs.iter().map(|r| r.len).sum();
        assert_eq!(total_len, "let 你好 = 42;".len());
        assert!(runs.iter().any(|r| r.underline.is_some()));
    }

    #[test]
    fn test_markdown_format_actions_toggle_and_wrap() {
        // Heading 1 -> Heading 2 -> toggle off -> Paragraph strip
        let (h1, sel) =
            apply_markdown_format_to_text("标题文本", 0..0, MarkdownFormatAction::Heading(1));
        assert_eq!(h1, "# 标题文本");
        let (h2, sel) =
            apply_markdown_format_to_text(&h1, sel, MarkdownFormatAction::Heading(2));
        assert_eq!(h2, "## 标题文本");
        let (off, _) =
            apply_markdown_format_to_text(&h2, sel, MarkdownFormatAction::Heading(2));
        assert_eq!(off, "标题文本");
        let (para, _) = apply_markdown_format_to_text(
            "### 标题\n- [ ] 任务\n> 引用",
            0.."### 标题\n- [ ] 任务\n> 引用".len(),
            MarkdownFormatAction::Paragraph,
        );
        assert_eq!(para, "标题\n任务\n引用");

        // Inline wrap & unwrap (Bold / Italic / Strikethrough / InlineCode)
        let (bold, bsel) =
            apply_markdown_format_to_text("hello world", 0..5, MarkdownFormatAction::Bold);
        assert_eq!(bold, "**hello** world");
        assert_eq!(&bold[bsel.clone()], "hello");
        let (unbold, _) =
            apply_markdown_format_to_text(&bold, bsel, MarkdownFormatAction::Bold);
        assert_eq!(unbold, "hello world");

        let (italic, isel) =
            apply_markdown_format_to_text("", 0..0, MarkdownFormatAction::Italic);
        assert_eq!(italic, "*斜体文本*");
        assert_eq!(&italic[isel], "斜体文本");

        let (strike, _) =
            apply_markdown_format_to_text("abc", 0..3, MarkdownFormatAction::Strikethrough);
        assert_eq!(strike, "~~abc~~");

        // Multi-line lists & blockquote
        let src = "第一项\n第二项";
        let (ul, ul_sel) =
            apply_markdown_format_to_text(src, 0..src.len(), MarkdownFormatAction::BulletList);
        assert_eq!(ul, "- 第一项\n- 第二项");
        let (ol, ol_sel) =
            apply_markdown_format_to_text(&ul, ul_sel, MarkdownFormatAction::OrderedList);
        assert_eq!(ol, "1. 第一项\n2. 第二项");
        let (tl, _) =
            apply_markdown_format_to_text(&ol, ol_sel, MarkdownFormatAction::TaskList);
        assert_eq!(tl, "- [ ] 第一项\n- [ ] 第二项");

        // Link, Image, CodeBlock, Table, HorizontalRule
        let (lnk, lsel) =
            apply_markdown_format_to_text("官网", 0.."官网".len(), MarkdownFormatAction::Link);
        assert_eq!(lnk, "[官网](https://)");
        assert_eq!(&lnk[lsel], "https://");

        let (img, _) =
            apply_markdown_format_to_text("预览图", 0.."预览图".len(), MarkdownFormatAction::Image);
        assert_eq!(img, "![预览图](path/to/image.png)");

        let (cb, _) =
            apply_markdown_format_to_text("let x = 1;", 0..10, MarkdownFormatAction::CodeBlock);
        assert_eq!(cb, "```\nlet x = 1;\n```");

        let (tbl, _) = apply_markdown_format_to_text("", 0..0, MarkdownFormatAction::Table);
        assert!(tbl.contains("| 列 1 | 列 2 |"));

        let (hr, _) =
            apply_markdown_format_to_text("上文", "上文".len().."上文".len(), MarkdownFormatAction::HorizontalRule);
        assert_eq!(hr, "上文\n---\n");
    }

    #[test]
    fn test_soft_wrap_ranges_ascii_cjk_and_long_tokens() {
        let s = "hello world this is a long line with 中文字符测试 and_a_very_long_continuous_identifier_1234567890";
        let segs = compute_soft_wrap_ranges(s, 24);
        assert!(segs.len() >= 4, "expected multiple wrapped segments, got {:?}", segs);
        let mut rebuilt = String::new();
        let mut prev_end = 0usize;
        for r in &segs {
            assert_eq!(r.start, prev_end, "wrap ranges must be contiguous");
            assert!(s.is_char_boundary(r.start) && s.is_char_boundary(r.end));
            rebuilt.push_str(&s[r.clone()]);
            prev_end = r.end;
        }
        assert_eq!(prev_end, s.len());
        assert_eq!(rebuilt, s);
        assert_eq!(compute_soft_wrap_ranges("", 24), vec![0..0]);
    }

    #[test]
    fn test_horizontal_scroll_clamps_to_max_line_width_and_zero_when_wrapped() {
        // Word-wrap ON => horizontal scroll strictly disabled (0.0)
        assert_eq!(compute_max_scroll_x(true, 300, 7.55, 2400.0, 700.0), 0.0);
        // Word-wrap OFF + short line fitting in 700px viewport => strictly 0.0 (no infinite slide)
        assert_eq!(compute_max_scroll_x(false, 40, 7.55, 300.0, 700.0), 0.0);
        // Word-wrap OFF + 160-col line (~1208px) in 700px viewport => bounded near ~610px, never 4000px
        let max_x = compute_max_scroll_x(false, 160, 7.55, 1208.0, 700.0);
        assert!(max_x > 500.0 && max_x < 700.0, "unexpected max_scroll_x={max_x}");
    }

    #[test]
    fn test_read_only_editor_key_policy_allows_selection_copy_blocks_mutations() {
        assert!(allow_editor_key_action(true, "c", true));
        assert!(allow_editor_key_action(true, "a", true));
        assert!(allow_editor_key_action(true, "left", false));
        assert!(allow_editor_key_action(true, "down", false));
        assert!(allow_editor_key_action(true, "home", false));
        assert!(allow_editor_key_action(true, "end", false));

        assert!(!allow_editor_key_action(true, "x", true));
        assert!(!allow_editor_key_action(true, "v", true));
        assert!(!allow_editor_key_action(true, "s", true));
        assert!(!allow_editor_key_action(true, "z", true));
        assert!(!allow_editor_key_action(true, "y", true));
        assert!(!allow_editor_key_action(true, "enter", false));
        assert!(!allow_editor_key_action(true, "tab", false));
        assert!(!allow_editor_key_action(true, "backspace", false));
        assert!(!allow_editor_key_action(true, "delete", false));

        // Writable mode allows everything
        assert!(allow_editor_key_action(false, "v", true));
        assert!(allow_editor_key_action(false, "s", true));
        assert!(allow_editor_key_action(false, "backspace", false));
    }
}
