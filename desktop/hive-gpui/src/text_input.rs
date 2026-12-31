use std::ops::Range;

use gpui::{
    App, Bounds, ClipboardItem, Context, CursorStyle, Element, ElementId, ElementInputHandler,
    Entity, EntityInputHandler, EventEmitter, FocusHandle, Focusable, GlobalElementId, Hsla,
    IntoElement, KeyDownEvent, LayoutId, MouseButton, MouseDownEvent, MouseMoveEvent, MouseUpEvent,
    PaintQuad, Pixels, Point, Render, ShapedLine, SharedString, Style, TextRun, UTF16Selection,
    UnderlineStyle, Window, div, fill, point, prelude::*, px, relative, size,
};
use unicode_segmentation::UnicodeSegmentation;

use crate::theme::ThemePalette;

#[derive(Default)]
struct ActiveImeFocus(Option<FocusHandle>);

impl gpui::Global for ActiveImeFocus {}

pub fn set_ime_composing_focus(focus_handle: &FocusHandle, composing: bool, cx: &mut App) {
    let slot = &mut cx.default_global::<ActiveImeFocus>().0;
    if composing {
        *slot = Some(focus_handle.clone());
    } else if slot.as_ref().is_some_and(|fh| fh == focus_handle) {
        *slot = None;
    }
}

pub fn is_ime_composing_focused(window: &Window, cx: &App) -> bool {
    cx.try_global::<ActiveImeFocus>()
        .and_then(|g| g.0.as_ref())
        .is_some_and(|fh| fh.is_focused(window))
}

pub(crate) fn compute_horizontal_scroll(
    current_scroll: f32,
    cursor_x: f32,
    content_width: f32,
    viewport_width: f32,
) -> f32 {
    let avail = (viewport_width - 4.0).max(1.0);
    if content_width <= avail {
        return 0.0;
    }
    let mut s = current_scroll.max(0.0);
    if cursor_x < s {
        s = cursor_x.max(0.0);
    } else if cursor_x > s + avail {
        s = (cursor_x - avail).max(0.0);
    }
    let max_s = (content_width - avail).max(0.0);
    s.clamp(0.0, max_s)
}

#[derive(Debug, Clone)]
#[allow(dead_code)]
pub enum TextFieldEvent {
    Changed(String),
    Submit(String),
    Escape,
}

/// Native GPUI text input field with full macOS IME (`EntityInputHandler`) support,
/// cursor navigation, clipboard (`⌘C/⌘V/⌘X/⌘A`), selection, and live theme adaptation.
pub struct TextField {
    focus_handle: FocusHandle,
    content: SharedString,
    placeholder: SharedString,
    selected_range: Range<usize>,
    selection_reversed: bool,
    marked_range: Option<Range<usize>>,
    last_layout: Option<ShapedLine>,
    last_bounds: Option<Bounds<Pixels>>,
    last_font: Option<gpui::Font>,
    scroll_x: Pixels,
    is_selecting: bool,
    multiline_submit_with_cmd: bool,
    borderless: bool,
    palette: ThemePalette,
}

impl EventEmitter<TextFieldEvent> for TextField {}

impl TextField {
    pub fn new(placeholder: impl Into<SharedString>, palette: ThemePalette, cx: &mut Context<Self>) -> Self {
        Self {
            focus_handle: cx.focus_handle(),
            content: SharedString::default(),
            placeholder: placeholder.into(),
            selected_range: 0..0,
            selection_reversed: false,
            marked_range: None,
            last_layout: None,
            last_bounds: None,
            last_font: None,
            scroll_x: px(0.0),
            is_selecting: false,
            multiline_submit_with_cmd: false,
            borderless: false,
            palette,
        }
    }

    pub fn with_borderless(mut self) -> Self {
        self.borderless = true;
        self
    }

    pub fn is_focused(&self, window: &Window) -> bool {
        self.focus_handle.is_focused(window)
    }

    pub fn with_initial_value(mut self, value: impl Into<String>) -> Self {
        let s = value.into();
        let len = s.len();
        self.content = s.into();
        self.selected_range = len..len;
        self
    }

    pub fn set_palette(&mut self, palette: ThemePalette) {
        self.palette = palette;
    }

    pub fn text(&self) -> &str {
        self.content.as_ref()
    }

    pub fn set_text(&mut self, value: impl Into<String>, cx: &mut Context<Self>) {
        let s = value.into();
        let len = s.len();
        self.content = s.into();
        self.selected_range = len..len;
        self.selection_reversed = false;
        self.marked_range = None;
        self.scroll_x = px(0.0);
        set_ime_composing_focus(&self.focus_handle, false, cx);
        cx.notify();
    }

    pub fn clear(&mut self, cx: &mut Context<Self>) {
        self.set_text(String::new(), cx);
    }

    #[allow(dead_code)]
    pub fn focus(&self, window: &mut Window, cx: &mut App) {
        window.focus(&self.focus_handle, cx);
    }

    fn clamp_to_char_boundary(&self, offset: usize) -> usize {
        let mut idx = offset.min(self.content.len());
        while idx > 0 && !self.content.is_char_boundary(idx) {
            idx -= 1;
        }
        idx
    }

    fn ensure_current_layout(&mut self, window: &Window) -> &ShapedLine {
        let stale = self
            .last_layout
            .as_ref()
            .is_none_or(|l| l.text != self.content);
        if stale {
            let font = self
                .last_font
                .clone()
                .unwrap_or_else(|| window.text_style().font());
            let runs = if self.content.is_empty() {
                Vec::new()
            } else {
                vec![TextRun {
                    len: self.content.len(),
                    font,
                    color: self.palette.text_primary,
                    background_color: None,
                    underline: None,
                    strikethrough: None,
                }]
            };
            let shaped = window.text_system().shape_line(
                self.content.clone(),
                crate::theme::ui_px(12.2),
                &runs,
                None,
            );
            self.last_layout = Some(shaped);
        }
        self.last_layout.as_ref().expect("layout just populated")
    }

    fn cursor_offset(&self) -> usize {
        if self.selection_reversed {
            self.selected_range.start
        } else {
            self.selected_range.end
        }
    }

    fn offset_to_utf16(&self, offset: usize) -> usize {
        let mut utf16 = 0;
        let mut utf8 = 0;
        for ch in self.content.chars() {
            if utf8 >= offset {
                break;
            }
            utf8 += ch.len_utf8();
            utf16 += ch.len_utf16();
        }
        utf16
    }

    fn offset_from_utf16(&self, offset: usize) -> usize {
        let mut utf16 = 0;
        let mut utf8 = 0;
        for ch in self.content.chars() {
            if utf16 >= offset {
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
        self.content
            .grapheme_indices(true)
            .rev()
            .find_map(|(idx, _)| (idx < offset).then_some(idx))
            .unwrap_or(0)
    }

    fn next_boundary(&self, offset: usize) -> usize {
        self.content
            .grapheme_indices(true)
            .find_map(|(idx, _)| (idx > offset).then_some(idx))
            .unwrap_or(self.content.len())
    }

    fn move_to(&mut self, offset: usize, window: &Window, cx: &mut Context<Self>) {
        let clamped = offset.min(self.content.len());
        self.selected_range = clamped..clamped;
        self.selection_reversed = false;
        window.notify_text_selection_changed(&self.focus_handle);
        cx.notify();
    }

    fn select_to(&mut self, offset: usize, window: &Window, cx: &mut Context<Self>) {
        let clamped = offset.min(self.content.len());
        if self.selection_reversed {
            self.selected_range.start = clamped;
        } else {
            self.selected_range.end = clamped;
        }
        if self.selected_range.end < self.selected_range.start {
            self.selection_reversed = !self.selection_reversed;
            self.selected_range = self.selected_range.end..self.selected_range.start;
        }
        window.notify_text_selection_changed(&self.focus_handle);
        cx.notify();
    }

    fn index_for_mouse_position(&self, position: Point<Pixels>) -> usize {
        if self.content.is_empty() {
            return 0;
        }
        let (Some(bounds), Some(line)) = (self.last_bounds.as_ref(), self.last_layout.as_ref())
        else {
            return self.content.len();
        };
        if position.y < bounds.top() {
            return 0;
        }
        if position.y > bounds.bottom() {
            return self.content.len();
        }
        line.closest_index_for_x((position.x - bounds.left() + self.scroll_x).max(px(0.0)))
    }

    fn on_mouse_down(&mut self, event: &MouseDownEvent, window: &mut Window, cx: &mut Context<Self>) {
        window.focus(&self.focus_handle, cx);
        self.is_selecting = true;
        if event.modifiers.shift {
            self.select_to(self.index_for_mouse_position(event.position), window, cx);
        } else {
            self.move_to(self.index_for_mouse_position(event.position), window, cx);
        }
    }

    fn on_mouse_up(&mut self, _: &MouseUpEvent, _window: &mut Window, _: &mut Context<Self>) {
        self.is_selecting = false;
    }

    fn on_mouse_move(&mut self, event: &MouseMoveEvent, window: &mut Window, cx: &mut Context<Self>) {
        if self.is_selecting {
            self.select_to(self.index_for_mouse_position(event.position), window, cx);
        }
    }

    fn on_key_down(&mut self, event: &KeyDownEvent, window: &mut Window, cx: &mut Context<Self>) {
        let ks = &event.keystroke;
        let cmd = ks.modifiers.platform || ks.modifiers.control;

        if self.marked_range.is_some() {
            return;
        }

        match ks.key.as_str() {
            "escape" => {
                cx.emit(TextFieldEvent::Escape);
                cx.stop_propagation();
            }
            "enter" => {
                if !self.multiline_submit_with_cmd || cmd {
                    cx.emit(TextFieldEvent::Submit(self.content.to_string()));
                    cx.stop_propagation();
                }
            }
            "backspace" => {
                if self.selected_range.is_empty() {
                    let prev = self.previous_boundary(self.cursor_offset());
                    if prev != self.cursor_offset() {
                        self.select_to(prev, window, cx);
                        self.replace_text_in_range(None, "", window, cx);
                    }
                } else {
                    self.replace_text_in_range(None, "", window, cx);
                }
                cx.stop_propagation();
            }
            "delete" => {
                if self.selected_range.is_empty() {
                    let next = self.next_boundary(self.cursor_offset());
                    if next != self.cursor_offset() {
                        self.select_to(next, window, cx);
                        self.replace_text_in_range(None, "", window, cx);
                    }
                } else {
                    self.replace_text_in_range(None, "", window, cx);
                }
                cx.stop_propagation();
            }
            "left" => {
                if ks.modifiers.shift {
                    self.select_to(self.previous_boundary(self.cursor_offset()), window, cx);
                } else if self.selected_range.is_empty() {
                    self.move_to(self.previous_boundary(self.cursor_offset()), window, cx);
                } else {
                    self.move_to(self.selected_range.start, window, cx);
                }
                cx.stop_propagation();
            }
            "right" => {
                if ks.modifiers.shift {
                    self.select_to(self.next_boundary(self.cursor_offset()), window, cx);
                } else if self.selected_range.is_empty() {
                    self.move_to(self.next_boundary(self.selected_range.end), window, cx);
                } else {
                    self.move_to(self.selected_range.end, window, cx);
                }
                cx.stop_propagation();
            }
            "home" => {
                self.move_to(0, window, cx);
                cx.stop_propagation();
            }
            "end" => {
                self.move_to(self.content.len(), window, cx);
                cx.stop_propagation();
            }
            "a" if cmd => {
                self.selected_range = 0..self.content.len();
                self.selection_reversed = false;
                cx.notify();
                cx.stop_propagation();
            }
            "c" if cmd => {
                if !self.selected_range.is_empty() {
                    cx.write_to_clipboard(ClipboardItem::new_string(
                        self.content[self.selected_range.clone()].to_string(),
                    ));
                }
                cx.stop_propagation();
            }
            "x" if cmd => {
                if !self.selected_range.is_empty() {
                    cx.write_to_clipboard(ClipboardItem::new_string(
                        self.content[self.selected_range.clone()].to_string(),
                    ));
                    self.replace_text_in_range(None, "", window, cx);
                }
                cx.stop_propagation();
            }
            "v" if cmd => {
                if let Some(text) = crate::terminal::read_clipboard_text_robust(cx) {
                    self.replace_text_in_range(None, &text.replace(['\r', '\n'], " "), window, cx);
                }
                cx.stop_propagation();
            }
            _ => {}
        }
    }
}

impl Focusable for TextField {
    fn focus_handle(&self, _cx: &App) -> FocusHandle {
        self.focus_handle.clone()
    }
}

impl EntityInputHandler for TextField {
    fn text_for_range(
        &mut self,
        range_utf16: Range<usize>,
        actual_range: &mut Option<Range<usize>>,
        _window: &mut Window,
        _cx: &mut Context<Self>,
    ) -> Option<String> {
        let range = self.range_from_utf16(&range_utf16);
        actual_range.replace(self.range_to_utf16(&range));
        Some(self.content[range].to_string())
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

    fn set_selected_text_range(
        &mut self,
        range_utf16: Range<usize>,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        self.selected_range = self.range_from_utf16(&range_utf16);
        self.selection_reversed = false;
        window.notify_text_selection_changed(&self.focus_handle);
        cx.notify();
    }

    fn text_length_utf16(&mut self, _window: &mut Window, _cx: &mut Context<Self>) -> Option<usize> {
        Some(self.content.encode_utf16().count())
    }

    fn marked_text_range(&self, _window: &mut Window, _cx: &mut Context<Self>) -> Option<Range<usize>> {
        self.marked_range.as_ref().map(|r| self.range_to_utf16(r))
    }

    fn unmark_text(&mut self, _window: &mut Window, cx: &mut Context<Self>) {
        self.marked_range = None;
        set_ime_composing_focus(&self.focus_handle, false, cx);
        cx.notify();
    }

    fn replace_text_in_range(
        &mut self,
        range_utf16: Option<Range<usize>>,
        new_text: &str,
        _window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let range = range_utf16
            .as_ref()
            .map(|r| self.range_from_utf16(r))
            .or_else(|| self.marked_range.clone())
            .unwrap_or_else(|| self.selected_range.clone());

        let start = self.clamp_to_char_boundary(range.start);
        let end = self.clamp_to_char_boundary(range.end).max(start);

        let updated = format!("{}{}{}", &self.content[..start], new_text, &self.content[end..]);
        self.content = updated.clone().into();
        let caret = start + new_text.len();
        self.selected_range = caret..caret;
        self.selection_reversed = false;
        self.marked_range = None;
        set_ime_composing_focus(&self.focus_handle, false, cx);
        cx.emit(TextFieldEvent::Changed(updated));
        cx.notify();
    }

    fn replace_and_mark_text_in_range(
        &mut self,
        range_utf16: Option<Range<usize>>,
        new_text: &str,
        new_selected_range_utf16: Option<Range<usize>>,
        _window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let range = range_utf16
            .as_ref()
            .map(|r| self.range_from_utf16(r))
            .or_else(|| self.marked_range.clone())
            .unwrap_or_else(|| self.selected_range.clone());

        let start = self.clamp_to_char_boundary(range.start);
        let end = self.clamp_to_char_boundary(range.end).max(start);

        let updated = format!("{}{}{}", &self.content[..start], new_text, &self.content[end..]);
        self.content = updated.into();
        if !new_text.is_empty() {
            self.marked_range = Some(start..start + new_text.len());
        } else {
            self.marked_range = None;
        }
        let ins_utf16 = self.offset_to_utf16(start);
        let ins_len = new_text.encode_utf16().count();
        self.selected_range = new_selected_range_utf16
            .map(|sel| {
                self.range_from_utf16(
                    &(ins_utf16 + sel.start.min(ins_len)..ins_utf16 + sel.end.min(ins_len)),
                )
            })
            .unwrap_or_else(|| start + new_text.len()..start + new_text.len());
        self.selection_reversed = false;
        set_ime_composing_focus(&self.focus_handle, self.marked_range.is_some(), cx);
        cx.notify();
    }

    fn bounds_for_range(
        &mut self,
        range_utf16: Range<usize>,
        bounds: Bounds<Pixels>,
        window: &mut Window,
        _cx: &mut Context<Self>,
    ) -> Option<Bounds<Pixels>> {
        let h = bounds.size.height.max(crate::theme::ui_px(19.0));
        if self.content.is_empty() {
            self.scroll_x = px(0.0);
            return Some(Bounds::new(
                point(bounds.left(), bounds.top()),
                size(px(2.0), h),
            ));
        }
        let range = self.range_from_utf16(&range_utf16);
        let start = self.clamp_to_char_boundary(range.start);
        let end = self.clamp_to_char_boundary(range.end).max(start);
        let cursor_off = self.clamp_to_char_boundary(self.cursor_offset());
        let (start_x, end_x, cursor_x, total_w) = {
            let line = self.ensure_current_layout(window);
            (
                f32::from(line.x_for_index(start)),
                f32::from(line.x_for_index(end)),
                f32::from(line.x_for_index(cursor_off)),
                f32::from(line.width),
            )
        };
        let view_w = f32::from(bounds.size.width).max(24.0);
        let next_scroll = compute_horizontal_scroll(
            f32::from(self.scroll_x),
            cursor_x,
            total_w,
            view_w,
        );
        self.scroll_x = px(next_scroll);
        let x0 = (start_x - next_scroll).clamp(0.0, view_w);
        let x1 = (end_x - next_scroll).max(x0 + 2.0).min(view_w.max(x0 + 2.0));
        Some(Bounds::new(
            point(bounds.left() + px(x0), bounds.top()),
            size(px(x1 - x0), h),
        ))
    }

    fn character_index_for_point(
        &mut self,
        point: Point<Pixels>,
        window: &mut Window,
        _cx: &mut Context<Self>,
    ) -> Option<usize> {
        let local = self.last_bounds?.localize(&point)?;
        if self.content.is_empty() {
            return Some(0);
        }
        let scroll_x = self.scroll_x;
        let idx = {
            let line = self.ensure_current_layout(window);
            line.closest_index_for_x((local.x + scroll_x).max(px(0.0)))
        };
        Some(self.offset_to_utf16(idx))
    }
}

struct TextFieldElement {
    field: Entity<TextField>,
}

struct TextFieldPrepaint {
    line: Option<ShapedLine>,
    font: gpui::Font,
    scroll_x: Pixels,
    is_placeholder: bool,
    cursor: Option<PaintQuad>,
    selection: Option<PaintQuad>,
}

impl Element for TextFieldElement {
    type RequestLayoutState = ();
    type PrepaintState = TextFieldPrepaint;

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
        style.size.height = crate::theme::ui_px(19.0).into();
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
        let field = self.field.read(cx);
        let content = field.content.clone();
        let selected_range = field.selected_range.clone();
        let cursor = field.cursor_offset();
        let palette = field.palette;
        let style = window.text_style();

        let (display_text, text_color): (SharedString, Hsla) = if content.is_empty() {
            (field.placeholder.clone(), palette.text_muted)
        } else {
            (content, palette.text_primary)
        };

        let base_run = TextRun {
            len: display_text.len(),
            font: style.font(),
            color: text_color,
            background_color: None,
            underline: None,
            strikethrough: None,
        };
        let runs = if let Some(marked) = field.marked_range.as_ref() {
            let s = marked.start.min(display_text.len());
            let e = marked.end.min(display_text.len()).max(s);
            vec![
                TextRun {
                    len: s,
                    ..base_run.clone()
                },
                TextRun {
                    len: e - s,
                    underline: Some(UnderlineStyle {
                        color: Some(palette.accent),
                        thickness: px(1.5),
                        wavy: false,
                    }),
                    ..base_run.clone()
                },
                TextRun {
                    len: display_text.len() - e,
                    ..base_run
                },
            ]
            .into_iter()
            .filter(|r| r.len > 0)
            .collect()
        } else {
            vec![base_run]
        };

        let font_size = crate::theme::ui_px(12.2);
        let is_placeholder = field.content.is_empty();
        let font = style.font();
        let line = window
            .text_system()
            .shape_line(display_text, font_size, &runs, None);
        let cursor_x = if is_placeholder {
            px(0.0)
        } else {
            line.x_for_index(cursor.min(field.content.len()))
        };
        let scroll_x = if is_placeholder {
            px(0.0)
        } else {
            px(compute_horizontal_scroll(
                f32::from(field.scroll_x),
                f32::from(cursor_x),
                f32::from(line.width),
                f32::from(bounds.size.width).max(24.0),
            ))
        };

        let (selection, cursor_quad) = if selected_range.is_empty() {
            let line_h = crate::theme::ui_px(19.0);
            let cursor_h = crate::theme::ui_px(16.0);
            let top_pad = ((line_h - cursor_h) * 0.5).max(px(1.0));
            (
                None,
                Some(fill(
                    Bounds::new(
                        point(bounds.left() + cursor_x - scroll_x, bounds.top() + top_pad),
                        size(px(1.5), cursor_h),
                    ),
                    palette.accent,
                )),
            )
        } else {
            (
                Some(fill(
                    Bounds::from_corners(
                        point(
                            bounds.left()
                                + line.x_for_index(selected_range.start.min(field.content.len()))
                                - scroll_x,
                            bounds.top() + px(1.0),
                        ),
                        point(
                            bounds.left()
                                + line.x_for_index(selected_range.end.min(field.content.len()))
                                - scroll_x,
                            bounds.bottom() - px(1.0),
                        ),
                    ),
                    palette.accent_bg,
                )),
                None,
            )
        };

        TextFieldPrepaint {
            line: Some(line),
            font,
            scroll_x,
            is_placeholder,
            cursor: cursor_quad,
            selection,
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
        let focus_handle = self.field.read(cx).focus_handle.clone();
        window.handle_input(
            &focus_handle,
            ElementInputHandler::new(bounds, self.field.clone()),
            cx,
        );
        if let Some(sel) = prepaint.selection.take() {
            window.paint_quad(sel);
        }
        let scroll_x = prepaint.scroll_x;
        let font = prepaint.font.clone();
        let is_placeholder = prepaint.is_placeholder;
        if let Some(line) = prepaint.line.take() {
            let _ = line.paint(
                point(bounds.left() - scroll_x, bounds.top()),
                crate::theme::ui_px(19.0),
                gpui::TextAlign::Left,
                None,
                window,
                cx,
            );
            self.field.update(cx, |f, _| {
                if !is_placeholder {
                    f.last_layout = Some(line);
                } else {
                    f.last_layout = None;
                }
                f.last_bounds = Some(bounds);
                f.last_font = Some(font);
                f.scroll_x = scroll_x;
            });
        }
        if focus_handle.is_focused(window) {
            if let Some(cursor) = prepaint.cursor.take() {
                window.paint_quad(cursor);
            }
        }
    }
}

impl Render for TextField {
    fn render(&mut self, window: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let focused = self.focus_handle.is_focused(window);
        let p = self.palette;
        let base = if self.borderless {
            div()
                .flex()
                .items_center()
                .w_full()
                .flex_shrink_0()
                .py(px(1.0))
                .cursor(CursorStyle::IBeam)
                .overflow_hidden()
        } else {
            let input_h = crate::theme::ui_input_h();
            div()
                .flex()
                .items_center()
                .w_full()
                .h(input_h)
                .min_h(input_h)
                .flex_shrink_0()
                .px_2p5()
                .rounded(px(6.0))
                .bg(p.bg_canvas)
                .border_1()
                .border_color(if focused { p.accent } else { p.border_strong })
                .cursor(CursorStyle::IBeam)
                .overflow_hidden()
        };

        base.track_focus(&self.focus_handle)
            .on_action(cx.listener(|this, _: &crate::EditCopy, _window, cx| {
                if !this.selected_range.is_empty() {
                    cx.write_to_clipboard(ClipboardItem::new_string(
                        this.content[this.selected_range.clone()].to_string(),
                    ));
                }
            }))
            .on_action(cx.listener(|this, _: &crate::EditCut, window, cx| {
                if !this.selected_range.is_empty() {
                    cx.write_to_clipboard(ClipboardItem::new_string(
                        this.content[this.selected_range.clone()].to_string(),
                    ));
                    this.replace_text_in_range(None, "", window, cx);
                }
            }))
            .on_action(cx.listener(|this, _: &crate::EditPaste, window, cx| {
                if let Some(text) = crate::terminal::read_clipboard_text_robust(cx) {
                    this.replace_text_in_range(None, &text.replace(['\r', '\n'], " "), window, cx);
                }
            }))
            .on_action(cx.listener(|this, _: &crate::EditSelectAll, _window, cx| {
                this.selected_range = 0..this.content.len();
                this.selection_reversed = false;
                cx.notify();
            }))
            .on_mouse_down(MouseButton::Left, cx.listener(Self::on_mouse_down))
            .on_mouse_up(MouseButton::Left, cx.listener(Self::on_mouse_up))
            .on_mouse_move(cx.listener(Self::on_mouse_move))
            .on_key_down(cx.listener(Self::on_key_down))
            .child(TextFieldElement {
                field: cx.entity().clone(),
            })
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_compute_horizontal_scroll_keeps_cursor_and_ime_visible() {
        // Content fits within viewport -> zero scroll
        assert_eq!(compute_horizontal_scroll(12.0, 40.0, 100.0, 200.0), 0.0);

        // Cursor moves beyond right edge of 100px viewport (avail = 96px) -> scrolls right
        assert_eq!(compute_horizontal_scroll(0.0, 150.0, 240.0, 100.0), 54.0);

        // Cursor stays inside visible window -> scroll stays stable
        assert_eq!(compute_horizontal_scroll(54.0, 110.0, 240.0, 100.0), 54.0);

        // Cursor moves left of current scroll -> follows cursor left
        assert_eq!(compute_horizontal_scroll(54.0, 20.0, 240.0, 100.0), 20.0);

        // Content shrinks -> clamps to max_scroll
        assert_eq!(compute_horizontal_scroll(120.0, 130.0, 150.0, 100.0), 54.0);
    }
}
