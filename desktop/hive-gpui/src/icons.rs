use gpui::{
    AnyElement, AnyView, App, FontWeight, Hsla, SharedString, Svg, Window, div, img, prelude::*,
    px, svg,
};
use unicode_width::UnicodeWidthChar;

use crate::brand_logos::agent_color_brand_image;
use crate::theme::{ThemePalette, hex};

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
#[allow(dead_code)]
pub enum UiIcon {
    Workspace,
    Inbox,
    Zap,
    Settings,
    PanelLeft,
    PanelRight,
    Plus,
    Search,
    SplitPane,
    Play,
    Stop,
    Pause,
    Terminal,
    Globe,
    FileText,
    FileCode,
    Image,
    Folder,
    FolderOpen,
    FolderPlus,
    FolderTree,
    GitBranch,
    MessageSquare,
    History,
    Plug,
    RefreshCw,
    ChevronRight,
    ChevronDown,
    MoreHorizontal,
    X,
    Lock,
    Eye,
    EyeOff,
    RotateCcw,
    Copy,
    Check,
    Palette,
    Cpu,
    Keyboard,
    Gauge,
    ListTree,
    Edit,
    Trash,
    ExternalLink,
    ChevronsDownUp,
    ChevronsUpDown,
    LocateTarget,
    ClipboardList,
    AlertTriangle,
    Archive,
    ArrowLeft,
    ArrowUp,
    ArrowDown,
    Filter,
    ArrowUpDown,
    BookOpen,
    Columns,
    Code,
    Layers,
    Moon,
    Star,
    StarFilled,
    Pin,
    Sliders,
    CollapseAll,
    Bell,
    Home,
    Folders,
    CheckCheck,
    Pilcrow,
    ListBullet,
    ListOrdered,
    ListTodo,
    Quote,
    Link,
    Table,
    Minus,
    Maximize2,
    Activity,
    CircleCheck,
    CircleStop,
    MessageCircleQuestion,
    Spinner0,
    Spinner1,
    Spinner2,
    Spinner3,
    Spinner4,
    Spinner5,
    Spinner6,
    Spinner7,
    // Official monochrome agent brand vector icons
    AgentAntigravity,
    AgentCodex,
    AgentClaude,
    AgentGrok,
    AgentGemini,
    AgentOpenCode,
    AgentCopilot,
    AgentCursor,
    AgentGeneric,
}

macro_rules! lucide_svg {
    ($body:expr) => {
        concat!(
            r##"<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="#000000" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round">"##,
            $body,
            "</svg>"
        )
        .as_bytes()
    };
}

macro_rules! mono_fill_svg {
    ($body:expr) => {
        concat!(
            r##"<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="#000000" fill-rule="evenodd">"##,
            $body,
            "</svg>"
        )
        .as_bytes()
    };
}

/// Maps any local agent CLI identifier to its official monochrome vector SVG icon.
pub fn agent_ui_icon(driver_id: &str) -> UiIcon {
    match driver_id.trim().to_ascii_lowercase().as_str() {
        "agy" | "antigravity" => UiIcon::AgentAntigravity,
        "codex" | "openai" => UiIcon::AgentCodex,
        "claude" | "claude-code" | "claude-agent-teams" | "openclaude" => UiIcon::AgentClaude,
        "grok" => UiIcon::AgentGrok,
        "gemini" => UiIcon::AgentGemini,
        "opencode" | "opencode2" => UiIcon::AgentOpenCode,
        "copilot" => UiIcon::AgentCopilot,
        "cursor" | "cursor-agent" => UiIcon::AgentCursor,
        _ => UiIcon::AgentGeneric,
    }
}

struct UiTooltipView {
    title: SharedString,
    detail: SharedString,
    palette: ThemePalette,
}

impl gpui::Render for UiTooltipView {
    fn render(&mut self, _window: &mut Window, _cx: &mut gpui::Context<Self>) -> impl IntoElement {
        let p = self.palette;
        div()
            .px_2()
            .py(px(4.0))
            .rounded(px(6.0))
            .bg(p.bg_elevated)
            .border_1()
            .border_color(p.border_strong)
            .shadow_md()
            .flex()
            .items_center()
            .gap_1p5()
            .child(
                div()
                    .text_size(crate::theme::ui_px(11.5))
                    .font_weight(FontWeight::MEDIUM)
                    .text_color(p.text_primary)
                    .child(self.title.clone()),
            )
            .when(!self.detail.is_empty(), |this| {
                this.child(
                    div()
                        .px_1()
                        .py(px(1.0))
                        .rounded(px(4.0))
                        .bg(p.bg_sidebar)
                        .border_1()
                        .border_color(p.border)
                        .font_family(SharedString::from("Menlo"))
                        .text_size(crate::theme::ui_px(10.0))
                        .text_color(p.text_muted)
                        .child(self.detail.clone()),
                )
            })
    }
}

/// Builds a native GPUI 0.3 hover tooltip closure showing the button title and optional shortcut/hint.
pub fn ui_tooltip(
    title: impl Into<SharedString>,
    detail: impl Into<SharedString>,
    palette: ThemePalette,
) -> impl Fn(&mut Window, &mut App) -> AnyView + 'static {
    let title: SharedString = title.into();
    let detail: SharedString = detail.into();
    move |_window, cx| {
        let t = title.clone();
        let d = detail.clone();
        cx.new(move |_| UiTooltipView {
            title: t,
            detail: d,
            palette,
        })
        .into()
    }
}

/// Soft-wraps multi-line tooltip copy by terminal display column width (CJK = 2 cols, ASCII = 1 col)
/// so text inside GPUI tooltip overlays never overflows its bubble width at any font size.
pub fn wrap_tooltip_lines(raw: &str, max_cols: usize) -> Vec<String> {
    let limit = max_cols.max(12);
    let mut out = Vec::new();
    for para in raw.split('\n') {
        let trimmed = para.trim();
        if trimmed.is_empty() {
            continue;
        }
        let cont_indent = if trimmed.starts_with("· ") || trimmed.starts_with("- ") {
            "  "
        } else {
            ""
        };
        let mut cur = String::new();
        let mut cur_w = 0usize;
        let mut last_break_byte: Option<usize> = None;
        let mut last_break_w = 0usize;
        for ch in trimmed.chars() {
            let cw = UnicodeWidthChar::width(ch).unwrap_or(1).max(1);
            if cur_w + cw > limit && !cur.is_empty() {
                if let Some(b_idx) = last_break_byte {
                    let head = cur[..b_idx].trim_end().to_string();
                    let tail = cur[b_idx..].trim_start().to_string();
                    if !head.is_empty() {
                        out.push(head);
                    }
                    cur = format!("{cont_indent}{tail}");
                    cur_w = cur
                        .chars()
                        .map(|c| UnicodeWidthChar::width(c).unwrap_or(1).max(1))
                        .sum();
                    last_break_byte = None;
                    last_break_w = 0;
                    if cur_w + cw > limit && !cur.trim().is_empty() {
                        out.push(cur.trim_end().to_string());
                        cur = cont_indent.to_string();
                        cur_w = cont_indent.len();
                    }
                } else {
                    out.push(cur.trim_end().to_string());
                    cur = cont_indent.to_string();
                    cur_w = cont_indent.len();
                    last_break_byte = None;
                    last_break_w = 0;
                }
            }
            if cur.trim().is_empty() && ch == ' ' {
                continue;
            }
            cur.push(ch);
            cur_w += cw;
            if ch == ' ' || matches!(ch, '，' | '。' | '；' | '：' | '、' | ',' | ';' | ')' | '）') {
                last_break_byte = Some(cur.len());
                last_break_w = cur_w;
            }
            let _ = last_break_w;
        }
        if !cur.trim().is_empty() {
            out.push(cur.trim_end().to_string());
        }
    }
    out
}

struct UiRichTooltipView {
    title: SharedString,
    badge: SharedString,
    body: SharedString,
    footer: SharedString,
    palette: ThemePalette,
}

impl gpui::Render for UiRichTooltipView {
    fn render(&mut self, _window: &mut Window, _cx: &mut gpui::Context<Self>) -> impl IntoElement {
        let p = self.palette;
        let body_lines = wrap_tooltip_lines(self.body.as_ref(), 44);
        let footer_lines = wrap_tooltip_lines(self.footer.as_ref(), 44);

        div()
            .w(crate::theme::ui_px(356.0))
            .overflow_hidden()
            .px_2p5()
            .py_2()
            .rounded(px(7.0))
            .bg(p.bg_elevated)
            .border_1()
            .border_color(p.border_strong)
            .shadow_lg()
            .flex()
            .flex_col()
            .gap_1()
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
                            .flex_1()
                            .min_w_0()
                            .truncate()
                            .text_size(crate::theme::ui_px(11.5))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(p.text_primary)
                            .child(self.title.clone()),
                    )
                    .when(!self.badge.is_empty(), |this| {
                        this.child(
                            div()
                                .flex_shrink_0()
                                .px_1p5()
                                .py(px(1.0))
                                .rounded(px(4.0))
                                .bg(p.bg_sidebar)
                                .border_1()
                                .border_color(p.border)
                                .font_family(SharedString::from("Menlo"))
                                .text_size(crate::theme::ui_px(9.5))
                                .text_color(p.accent)
                                .child(self.badge.clone()),
                        )
                    }),
            )
            .when(!body_lines.is_empty(), |this| {
                this.child(
                    div()
                        .w_full()
                        .min_w_0()
                        .flex()
                        .flex_col()
                        .gap_0p5()
                        .children(body_lines.into_iter().map(|line| {
                            div()
                                .w_full()
                                .min_w_0()
                                .text_size(crate::theme::ui_px(10.5))
                                .line_height(crate::theme::ui_px(15.5))
                                .text_color(p.text_secondary)
                                .child(line)
                        })),
                )
            })
            .when(!footer_lines.is_empty(), |this| {
                this.child(
                    div()
                        .w_full()
                        .min_w_0()
                        .pt_1()
                        .border_t_1()
                        .border_color(p.border)
                        .flex()
                        .flex_col()
                        .gap_0p5()
                        .children(footer_lines.into_iter().map(|line| {
                            div()
                                .w_full()
                                .min_w_0()
                                .text_size(crate::theme::ui_px(10.0))
                                .line_height(crate::theme::ui_px(14.5))
                                .text_color(p.accent)
                                .child(line)
                        })),
                )
            })
    }
}

/// Builds a multi-line floating explanation tooltip card with optional badge and footer metadata.
pub fn ui_rich_tooltip(
    title: impl Into<SharedString>,
    badge: impl Into<SharedString>,
    body: impl Into<SharedString>,
    footer: impl Into<SharedString>,
    palette: ThemePalette,
) -> impl Fn(&mut Window, &mut App) -> AnyView + 'static {
    let title: SharedString = title.into();
    let badge: SharedString = badge.into();
    let body: SharedString = body.into();
    let footer: SharedString = footer.into();
    move |_window, cx| {
        let t = title.clone();
        let b = badge.clone();
        let body_s = body.clone();
        let f = footer.clone();
        cx.new(move |_| UiRichTooltipView {
            title: t,
            badge: b,
            body: body_s,
            footer: f,
            palette,
        })
        .into()
    }
}

impl UiIcon {
    #[cfg(test)]
    pub const ALL: &'static [UiIcon] = &[
        Self::Workspace,
        Self::Inbox,
        Self::Zap,
        Self::Settings,
        Self::PanelLeft,
        Self::PanelRight,
        Self::Plus,
        Self::Search,
        Self::SplitPane,
        Self::Play,
        Self::Stop,
        Self::Pause,
        Self::Terminal,
        Self::Globe,
        Self::FileText,
        Self::FileCode,
        Self::Image,
        Self::Folder,
        Self::FolderOpen,
        Self::FolderPlus,
        Self::FolderTree,
        Self::GitBranch,
        Self::MessageSquare,
        Self::History,
        Self::Plug,
        Self::RefreshCw,
        Self::ChevronRight,
        Self::ChevronDown,
        Self::MoreHorizontal,
        Self::X,
        Self::Lock,
        Self::Eye,
        Self::EyeOff,
        Self::RotateCcw,
        Self::Copy,
        Self::Check,
        Self::Palette,
        Self::Cpu,
        Self::Keyboard,
        Self::Gauge,
        Self::ListTree,
        Self::Edit,
        Self::Trash,
        Self::ExternalLink,
        Self::ChevronsDownUp,
        Self::ChevronsUpDown,
        Self::LocateTarget,
        Self::ClipboardList,
        Self::AlertTriangle,
        Self::Archive,
        Self::ArrowLeft,
        Self::ArrowUp,
        Self::ArrowDown,
        Self::Filter,
        Self::ArrowUpDown,
        Self::BookOpen,
        Self::Columns,
        Self::Code,
        Self::Layers,
        Self::Moon,
        Self::Star,
        Self::StarFilled,
        Self::Pin,
        Self::Sliders,
        Self::CollapseAll,
        Self::Bell,
        Self::Home,
        Self::Folders,
        Self::CheckCheck,
        Self::Pilcrow,
        Self::ListBullet,
        Self::ListOrdered,
        Self::ListTodo,
        Self::Quote,
        Self::Link,
        Self::Table,
        Self::Minus,
        Self::Maximize2,
        Self::Activity,
        Self::CircleCheck,
        Self::CircleStop,
        Self::MessageCircleQuestion,
        Self::Spinner0,
        Self::Spinner1,
        Self::Spinner2,
        Self::Spinner3,
        Self::Spinner4,
        Self::Spinner5,
        Self::Spinner6,
        Self::Spinner7,
        Self::AgentAntigravity,
        Self::AgentCodex,
        Self::AgentClaude,
        Self::AgentGrok,
        Self::AgentGemini,
        Self::AgentOpenCode,
        Self::AgentCopilot,
        Self::AgentCursor,
        Self::AgentGeneric,
    ];

    pub const fn svg_bytes(self) -> &'static [u8] {
        match self {
            Self::Workspace => lucide_svg!(
                r#"<rect width="7" height="7" x="3" y="3" rx="1"/><rect width="7" height="7" x="14" y="3" rx="1"/><rect width="7" height="7" x="14" y="14" rx="1"/><rect width="7" height="7" x="3" y="14" rx="1"/>"#
            ),
            Self::Inbox => lucide_svg!(
                r#"<polyline points="22 12 16 12 14 15 10 15 8 12 2 12"/><path d="M5.45 5.11 2 12v6a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2v-6l-3.45-6.89A2 2 0 0 0 16.76 4H7.24a2 2 0 0 0-1.79 1.11z"/>"#
            ),
            Self::Zap => lucide_svg!(
                r#"<path d="M4 14a1 1 0 0 1-.78-1.63l9.9-10.2a.5.5 0 0 1 .86.46l-1.92 6.02A1 1 0 0 0 13 10h7a1 1 0 0 1 .78 1.63l-9.9 10.2a.5.5 0 0 1-.86-.46l1.92-6.02A1 1 0 0 0 11 14z"/>"#
            ),
            Self::Settings => lucide_svg!(
                r#"<path d="M12.22 2h-.44a2 2 0 0 0-2 2v.18a2 2 0 0 1-1 1.73l-.43.25a2 2 0 0 1-2 0l-.15-.08a2 2 0 0 0-2.73.73l-.22.38a2 2 0 0 0 .73 2.73l.15.1a2 2 0 0 1 1 1.72v.51a2 2 0 0 1-1 1.74l-.15.09a2 2 0 0 0-.73 2.73l.22.38a2 2 0 0 0 2.73.73l.15-.08a2 2 0 0 1 2 0l.43.25a2 2 0 0 1 1 1.73V20a2 2 0 0 0 2 2h.44a2 2 0 0 0 2-2v-.18a2 2 0 0 1 1-1.73l.43-.25a2 2 0 0 1 2 0l.15.08a2 2 0 0 0 2.73-.73l.22-.39a2 2 0 0 0-.73-2.73l-.15-.08a2 2 0 0 1-1-1.74v-.5a2 2 0 0 1 1-1.74l.15-.09a2 2 0 0 0 .73-2.73l-.22-.38a2 2 0 0 0-2.73-.73l-.15.08a2 2 0 0 1-2 0l-.43-.25a2 2 0 0 1-1-1.73V4a2 2 0 0 0-2-2z"/><circle cx="12" cy="12" r="3"/>"#
            ),
            Self::PanelLeft => lucide_svg!(
                r#"<rect width="18" height="18" x="3" y="3" rx="2"/><path d="M9 3v18"/>"#
            ),
            Self::PanelRight => lucide_svg!(
                r#"<rect width="18" height="18" x="3" y="3" rx="2"/><path d="M15 3v18"/>"#
            ),
            Self::Plus => lucide_svg!(r#"<path d="M5 12h14"/><path d="M12 5v14"/>"#),
            Self::Search => lucide_svg!(
                r#"<circle cx="11" cy="11" r="8"/><path d="m21 21-4.3-4.3"/>"#
            ),
            Self::SplitPane => lucide_svg!(
                r#"<rect width="18" height="18" x="3" y="3" rx="2"/><path d="M12 3v18"/>"#
            ),
            Self::Play => lucide_svg!(r#"<polygon points="6 3 20 12 6 21 6 3"/>"#),
            Self::Stop => lucide_svg!(r#"<rect width="14" height="14" x="5" y="5" rx="2"/>"#),
            Self::Pause => lucide_svg!(
                r#"<rect x="6" y="4" width="4" height="16" rx="1"/><rect x="14" y="4" width="4" height="16" rx="1"/>"#
            ),
            Self::Terminal => lucide_svg!(
                r#"<polyline points="4 17 10 11 4 5"/><line x1="12" x2="20" y1="19" y2="19"/>"#
            ),
            Self::Globe => lucide_svg!(
                r#"<circle cx="12" cy="12" r="10"/><path d="M12 2a14.5 14.5 0 0 0 0 20 14.5 14.5 0 0 0 0-20"/><path d="M2 12h20"/>"#
            ),
            Self::FileText => lucide_svg!(
                r#"<path d="M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7Z"/><path d="M14 2v4a2 2 0 0 0 2 2h4"/><path d="M10 9H8"/><path d="M16 13H8"/><path d="M16 17H8"/>"#
            ),
            Self::FileCode => lucide_svg!(
                r#"<path d="M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7Z"/><path d="M14 2v4a2 2 0 0 0 2 2h4"/><path d="m10 13-2 2 2 2"/><path d="m14 17 2-2-2-2"/>"#
            ),
            Self::Image => lucide_svg!(
                r#"<rect width="18" height="18" x="3" y="3" rx="2" ry="2"/><circle cx="9" cy="9" r="2"/><path d="m21 15-3.086-3.086a2 2 0 0 0-2.828 0L6 21"/>"#
            ),
            Self::Folder => lucide_svg!(
                r#"<path d="M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"/>"#
            ),
            Self::FolderOpen => lucide_svg!(
                r#"<path d="m6 14 1.5-2.9A2 2 0 0 1 9.24 10H20a2 2 0 0 1 1.94 2.5l-1.54 6a2 2 0 0 1-1.95 1.5H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h3.9a2 2 0 0 1 1.69.9l.81 1.2a2 2 0 0 0 1.67.9H18a2 2 0 0 1 2 2v2"/>"#
            ),
            Self::FolderPlus => lucide_svg!(
                r#"<path d="M12 10v6"/><path d="M9 13h6"/><path d="M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"/>"#
            ),
            Self::FolderTree => lucide_svg!(
                r#"<path d="M20 10a1 1 0 0 0 1-1V6a1 1 0 0 0-1-1h-2.5a1 1 0 0 1-.8-.4l-.9-1.2A1 1 0 0 0 15 3h-2a1 1 0 0 0-1 1v5a1 1 0 0 0 1 1Z"/><path d="M20 21a1 1 0 0 0 1-1v-3a1 1 0 0 0-1-1h-2.9a1 1 0 0 1-.88-.55l-.42-.85a1 1 0 0 0-.92-.6H13a1 1 0 0 0-1 1v5a1 1 0 0 0 1 1Z"/><path d="M3 5a2 2 0 0 0 2 2h3"/><path d="M3 3v13a2 2 0 0 0 2 2h3"/>"#
            ),
            Self::GitBranch => lucide_svg!(
                r#"<line x1="6" x2="6" y1="3" y2="15"/><circle cx="18" cy="6" r="3"/><circle cx="6" cy="18" r="3"/><path d="M18 9a9 9 0 0 1-9 9"/>"#
            ),
            Self::MessageSquare => lucide_svg!(
                r#"<path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"/>"#
            ),
            Self::History => lucide_svg!(
                r#"<path d="M3 12a9 9 0 1 0 9-9 9.75 9.75 0 0 0-6.74 2.74L3 8"/><path d="M3 3v5h5"/><path d="M12 7v5l4 2"/>"#
            ),
            Self::Plug => lucide_svg!(
                r#"<path d="M12 22v-5"/><path d="M9 8V2"/><path d="M15 8V2"/><path d="M18 8v5a4 4 0 0 1-4 4h-4a4 4 0 0 1-4-4V8Z"/>"#
            ),
            Self::RefreshCw => lucide_svg!(
                r#"<path d="M3 12a9 9 0 0 1 9-9 9.75 9.75 0 0 1 6.74 2.74L21 8"/><path d="M21 3v5h-5"/><path d="M21 12a9 9 0 0 1-9 9 9.75 9.75 0 0 1-6.74-2.74L3 16"/><path d="M8 16H3v5"/>"#
            ),
            Self::ChevronRight => lucide_svg!(r#"<path d="m9 18 6-6-6-6"/>"#),
            Self::ChevronDown => lucide_svg!(r#"<path d="m6 9 6 6 6-6"/>"#),
            Self::MoreHorizontal => lucide_svg!(
                r#"<circle cx="12" cy="12" r="1"/><circle cx="19" cy="12" r="1"/><circle cx="5" cy="12" r="1"/>"#
            ),
            Self::X => lucide_svg!(r#"<path d="M18 6 6 18"/><path d="m6 6 12 12"/>"#),
            Self::Lock => lucide_svg!(
                r#"<rect width="18" height="11" x="3" y="11" rx="2" ry="2"/><path d="M7 11V7a5 5 0 0 1 10 0v4"/>"#
            ),
            Self::Eye => lucide_svg!(
                r#"<path d="M2.062 12.348a1 1 0 0 1 0-.696 10.75 10.75 0 0 1 19.876 0 1 1 0 0 1 0 .696 10.75 10.75 0 0 1-19.876 0"/><circle cx="12" cy="12" r="3"/>"#
            ),
            Self::EyeOff => lucide_svg!(
                r#"<path d="M10.733 5.076a10.744 10.744 0 0 1 11.205 6.575 1 1 0 0 1 0 .696 10.747 10.747 0 0 1-1.444 2.49"/><path d="M14.084 14.158a3 3 0 0 1-4.242-4.242"/><path d="M17.479 17.499a10.75 10.75 0 0 1-15.417-5.151 1 1 0 0 1 0-.696 10.75 10.75 0 0 1 4.446-5.143"/><path d="m2 2 20 20"/>"#
            ),
            Self::RotateCcw => lucide_svg!(
                r#"<path d="M3 12a9 9 0 1 0 9-9 9.75 9.75 0 0 0-6.74 2.74L3 8"/><path d="M3 3v5h5"/>"#
            ),
            Self::Copy => lucide_svg!(
                r#"<rect width="14" height="14" x="8" y="8" rx="2" ry="2"/><path d="M4 16c-1.1 0-2-.9-2-2V4c0-1.1.9-2 2-2h10c1.1 0 2 .9 2 2"/>"#
            ),
            Self::Check => lucide_svg!(r#"<path d="M20 6 9 17l-5-5"/>"#),
            Self::Palette => lucide_svg!(
                r#"<circle cx="13.5" cy="6.5" r=".5"/><circle cx="17.5" cy="10.5" r=".5"/><circle cx="8.5" cy="7.5" r=".5"/><circle cx="6.5" cy="12.5" r=".5"/><path d="M12 2C6.5 2 2 6.5 2 12s4.5 10 10 10c.926 0 1.648-.746 1.648-1.688 0-.437-.18-.835-.437-1.125-.29-.289-.438-.652-.438-1.125a1.64 1.64 0 0 1 1.668-1.668h1.996c3.051 0 5.555-2.503 5.555-5.554C21.965 6.012 17.461 2 12 2z"/>"#
            ),
            Self::Cpu => lucide_svg!(
                r#"<rect width="16" height="16" x="4" y="4" rx="2"/><rect width="6" height="6" x="9" y="9" rx="1"/><path d="M15 2v2"/><path d="M15 20v2"/><path d="M2 15h2"/><path d="M2 9h2"/><path d="M20 15h2"/><path d="M20 9h2"/><path d="M9 2v2"/><path d="M9 20v2"/>"#
            ),
            Self::Keyboard => lucide_svg!(
                r#"<path d="M10 8h.01"/><path d="M12 12h.01"/><path d="M14 8h.01"/><path d="M16 12h.01"/><path d="M18 8h.01"/><path d="M6 8h.01"/><path d="M7 16h10"/><path d="M8 12h.01"/><rect width="20" height="16" x="2" y="4" rx="2"/>"#
            ),
            Self::Gauge => lucide_svg!(
                r#"<path d="m12 14 4-4"/><path d="M3.34 19a10 10 0 1 1 17.32 0"/>"#
            ),
            Self::ListTree => lucide_svg!(
                r#"<path d="M21 12h-8"/><path d="M21 6H8"/><path d="M21 18h-8"/><path d="M3 6v4c0 1.1.9 2 2 2h3"/><path d="M3 10v6c0 1.1.9 2 2 2h3"/>"#
            ),
            Self::Edit => lucide_svg!(
                r#"<path d="M12 20h9"/><path d="M16.376 3.622a1 1 0 0 1 3.002 3.002L7.368 18.635a2 2 0 0 1-.855.506l-2.872.838a.5.5 0 0 1-.62-.62l.838-2.872a2 2 0 0 1 .506-.854z"/>"#
            ),
            Self::Trash => lucide_svg!(
                r#"<path d="M3 6h18"/><path d="M19 6v14c0 1-1 2-2 2H7c-1 0-2-1-2-2V6"/><path d="M8 6V4c0-1 1-2 2-2h4c1 0 2 1 2 2v2"/>"#
            ),
            Self::ExternalLink => lucide_svg!(
                r#"<path d="M15 3h6v6"/><path d="M10 14 21 3"/><path d="M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6"/>"#
            ),
            Self::ChevronsDownUp => lucide_svg!(
                r#"<path d="m7 20 5-5 5 5"/><path d="m7 4 5 5 5-5"/>"#
            ),
            Self::ChevronsUpDown => lucide_svg!(
                r#"<path d="m7 15 5 5 5-5"/><path d="m7 9 5-5 5 5"/>"#
            ),
            Self::LocateTarget => lucide_svg!(
                r#"<circle cx="12" cy="12" r="8.5"/><line x1="21" x2="16.5" y1="12" y2="12"/><line x1="7.5" x2="3" y1="12" y2="12"/><line x1="12" x2="12" y1="7.5" y2="3"/><line x1="12" x2="12" y1="21" y2="16.5"/>"#
            ),
            Self::ClipboardList => lucide_svg!(
                r#"<rect width="8" height="4" x="8" y="2" rx="1" ry="1"/><path d="M16 4h2a2 2 0 0 1 2 2v14a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2h2"/><path d="M12 11h4"/><path d="M12 16h4"/><path d="M8 11h.01"/><path d="M8 16h.01"/>"#
            ),
            Self::AlertTriangle => lucide_svg!(
                r#"<path d="m21.73 18-8-14a2 2 0 0 0-3.48 0l-8 14A2 2 0 0 0 4 21h16a2 2 0 0 0 1.73-3"/><path d="M12 9v4"/><path d="M12 17h.01"/>"#
            ),
            Self::Archive => lucide_svg!(
                r#"<rect width="20" height="5" x="2" y="3" rx="1"/><path d="M4 8v11a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8"/><path d="M10 12h4"/>"#
            ),
            Self::ArrowLeft => lucide_svg!(
                r#"<path d="m12 19-7-7 7-7"/><path d="M19 12H5"/>"#
            ),
            Self::ArrowUp => lucide_svg!(
                r#"<path d="m5 12 7-7 7 7"/><path d="M12 19V5"/>"#
            ),
            Self::ArrowDown => lucide_svg!(
                r#"<path d="M12 5v14"/><path d="m19 12-7 7-7-7"/>"#
            ),
            Self::Filter => lucide_svg!(
                r#"<polygon points="22 3 2 3 10 12.46 10 19 14 21 14 12.46 22 3"/>"#
            ),
            Self::ArrowUpDown => lucide_svg!(
                r#"<path d="m21 16-4 4-4-4"/><path d="M17 20V4"/><path d="m3 8 4-4 4 4"/><path d="M7 4v16"/>"#
            ),
            Self::BookOpen => lucide_svg!(
                r#"<path d="M2 3h6a4 4 0 0 1 4 4v14a3 3 0 0 0-3-3H2z"/><path d="M22 3h-6a4 4 0 0 0-4 4v14a3 3 0 0 1 3-3h7z"/>"#
            ),
            Self::Columns => lucide_svg!(
                r#"<rect width="18" height="18" x="3" y="3" rx="2"/><path d="M12 3v18"/>"#
            ),
            Self::Code => lucide_svg!(
                r#"<polyline points="16 18 22 12 16 6"/><polyline points="8 6 2 12 8 18"/>"#
            ),
            Self::Layers => lucide_svg!(
                r#"<polygon points="12 2 2 7 12 12 22 7 12 2"/><polyline points="2 17 12 22 22 17"/><polyline points="2 12 12 17 22 12"/>"#
            ),
            Self::Moon => lucide_svg!(r#"<path d="M12 3a6 6 0 0 0 9 9 9 9 0 1 1-9-9Z"/>"#),
            Self::Star => lucide_svg!(
                r#"<polygon points="12 2 15.09 8.26 22 9.27 17 14.14 18.18 21.02 12 17.77 5.82 21.02 7 14.14 2 9.27 8.91 8.26 12 2"/>"#
            ),
            Self::StarFilled => mono_fill_svg!(
                r#"<path d="M12 2.2l2.95 5.98 6.6.96-4.78 4.66 1.13 6.57L12 17.27l-5.9 3.1 1.13-6.57-4.78-4.66 6.6-.96L12 2.2z"/>"#
            ),
            Self::Pin => lucide_svg!(
                r#"<path d="M12 17v5"/><path d="M9 10.76a2 2 0 0 1-1.11 1.79l-1.78.9A2 2 0 0 0 5 15.24V16a1 1 0 0 0 1 1h12a1 1 0 0 0 1-1v-.76a2 2 0 0 0-1.11-1.79l-1.78-.9A2 2 0 0 1 15 10.76V7a1 1 0 0 1 1-1 2 2 0 0 0 0-4H8a2 2 0 0 0 0 4 1 1 0 0 1 1 1z"/>"#
            ),
            Self::Sliders => lucide_svg!(
                r#"<line x1="4" x2="4" y1="21" y2="14"/><line x1="4" x2="4" y1="10" y2="3"/><line x1="12" x2="12" y1="21" y2="12"/><line x1="12" x2="12" y1="8" y2="3"/><line x1="20" x2="20" y1="21" y2="16"/><line x1="20" x2="20" y1="12" y2="3"/><line x1="2" x2="6" y1="14" y2="14"/><line x1="10" x2="14" y1="8" y2="8"/><line x1="18" x2="22" y1="16" y2="16"/>"#
            ),
            Self::CollapseAll => lucide_svg!(
                r#"<path d="M4 14h6v6"/><path d="M20 10h-6V4"/><path d="M14 10 21 3"/><path d="M3 21l7-7"/>"#
            ),
            Self::Bell => lucide_svg!(
                r#"<path d="M6 8a6 6 0 0 1 12 0c0 7 3 9 3 9H3s3-2 3-9"/><path d="M10.3 21a1.94 1.94 0 0 0 3.4 0"/>"#
            ),
            Self::Home => lucide_svg!(
                r#"<path d="M15 21v-8a1 1 0 0 0-1-1h-4a1 1 0 0 0-1 1v8"/><path d="M3 10a2 2 0 0 1 .709-1.528l7-5.999a2 2 0 0 1 2.582 0l7 5.999A2 2 0 0 1 21 10v9a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/>"#
            ),
            Self::Folders => lucide_svg!(
                r#"<path d="M20 17a2 2 0 0 0 2-2V9a2 2 0 0 0-2-2h-3.9a2 2 0 0 1-1.69-.9l-.81-1.2a2 2 0 0 0-1.67-.9H8a2 2 0 0 0-2 2v9a2 2 0 0 0 2 2Z"/><path d="M2 8v11a2 2 0 0 0 2 2h14"/>"#
            ),
            Self::CheckCheck => lucide_svg!(
                r#"<path d="M18 6 7 17l-5-5"/><path d="m22 10-7.5 7.5L13 16"/>"#
            ),
            Self::Pilcrow => lucide_svg!(
                r#"<path d="M13 4v16"/><path d="M17 4v16"/><path d="M19 4H9.5a4.5 4.5 0 0 0 0 9H13"/>"#
            ),
            Self::ListBullet => lucide_svg!(
                r#"<path d="M8 6h13"/><path d="M8 12h13"/><path d="M8 18h13"/><path d="M3 6h.01"/><path d="M3 12h.01"/><path d="M3 18h.01"/>"#
            ),
            Self::ListOrdered => lucide_svg!(
                r#"<path d="M10 6h11"/><path d="M10 12h11"/><path d="M10 18h11"/><path d="M4 6h1v4"/><path d="M4 10h2"/><path d="M6 18H4c0-1 2-2 2-3s-1-1.5-2-1"/>"#
            ),
            Self::ListTodo => lucide_svg!(
                r#"<rect x="3" y="5" width="6" height="6" rx="1"/><path d="m3 17 2 2 4-4"/><path d="M13 6h8"/><path d="M13 12h8"/><path d="M13 18h8"/>"#
            ),
            Self::Quote => lucide_svg!(
                r#"<path d="M16 3a2 2 0 0 0-2 2v6a2 2 0 0 0 2 2 1 1 0 0 1 1 1v1a2 2 0 0 1-2 2 1 1 0 0 0-1 1v2a1 1 0 0 0 1 1 6 6 0 0 0 6-6V5a2 2 0 0 0-2-2z"/><path d="M5 3a2 2 0 0 0-2 2v6a2 2 0 0 0 2 2 1 1 0 0 1 1 1v1a2 2 0 0 1-2 2 1 1 0 0 0-1 1v2a1 1 0 0 0 1 1 6 6 0 0 0 6-6V5a2 2 0 0 0-2-2z"/>"#
            ),
            Self::Link => lucide_svg!(
                r#"<path d="M10 13a5 5 0 0 0 7.54.54l3-3a5 5 0 0 0-7.07-7.07l-1.72 1.71"/><path d="M14 11a5 5 0 0 0-7.54-.54l-3 3a5 5 0 0 0 7.07 7.07l1.71-1.71"/>"#
            ),
            Self::Table => lucide_svg!(
                r#"<path d="M12 3v18"/><rect width="18" height="18" x="3" y="3" rx="2"/><path d="M3 9h18"/><path d="M3 15h18"/>"#
            ),
            Self::Minus => lucide_svg!(r#"<path d="M5 12h14"/>"#),
            Self::Maximize2 => lucide_svg!(
                r#"<polyline points="15 3 21 3 21 9"/><polyline points="9 21 3 21 3 15"/><line x1="21" x2="14" y1="3" y2="10"/><line x1="3" x2="10" y1="21" y2="14"/>"#
            ),
            Self::Activity => lucide_svg!(
                r#"<path d="M22 12h-2.48a2 2 0 0 0-1.93 1.46l-2.35 8.36a.25.25 0 0 1-.48 0L9.24 2.18a.25.25 0 0 0-.48 0l-2.35 8.36A2 2 0 0 1 4.49 12H2"/>"#
            ),
            Self::CircleCheck => lucide_svg!(
                r#"<circle cx="12" cy="12" r="9"/><path d="m8.5 12.2 2.3 2.3 4.8-4.8"/>"#
            ),
            Self::CircleStop => lucide_svg!(
                r#"<circle cx="12" cy="12" r="9"/><rect x="9" y="9" width="6" height="6" rx="1"/>"#
            ),
            Self::MessageCircleQuestion => lucide_svg!(
                r#"<path d="M2.992 16.342a2 2 0 0 1 .094 1.167l-1.065 3.29a1 1 0 0 0 1.236 1.168l3.413-.998a2 2 0 0 1 1.099.092 10 10 0 1 0-4.777-4.719"/><path d="M9.09 9a3 3 0 0 1 5.83 1c0 2-3 3-3 3"/><path d="M12 17h.01"/>"#
            ),
            Self::Spinner0 => lucide_svg!(
                r#"<circle cx="12" cy="12" r="9" stroke-opacity="0.24" stroke-width="2.6"/><path d="M12.0 3.0 A9 9 0 0 1 20.69 14.33" stroke-width="2.6"/>"#
            ),
            Self::Spinner1 => lucide_svg!(
                r#"<circle cx="12" cy="12" r="9" stroke-opacity="0.24" stroke-width="2.6"/><path d="M18.36 5.64 A9 9 0 0 1 16.50 19.79" stroke-width="2.6"/>"#
            ),
            Self::Spinner2 => lucide_svg!(
                r#"<circle cx="12" cy="12" r="9" stroke-opacity="0.24" stroke-width="2.6"/><path d="M21.0 12.0 A9 9 0 0 1 9.67 20.69" stroke-width="2.6"/>"#
            ),
            Self::Spinner3 => lucide_svg!(
                r#"<circle cx="12" cy="12" r="9" stroke-opacity="0.24" stroke-width="2.6"/><path d="M18.36 18.36 A9 9 0 0 1 4.21 16.50" stroke-width="2.6"/>"#
            ),
            Self::Spinner4 => lucide_svg!(
                r#"<circle cx="12" cy="12" r="9" stroke-opacity="0.24" stroke-width="2.6"/><path d="M12.0 21.0 A9 9 0 0 1 3.31 9.67" stroke-width="2.6"/>"#
            ),
            Self::Spinner5 => lucide_svg!(
                r#"<circle cx="12" cy="12" r="9" stroke-opacity="0.24" stroke-width="2.6"/><path d="M5.64 18.36 A9 9 0 0 1 7.50 4.21" stroke-width="2.6"/>"#
            ),
            Self::Spinner6 => lucide_svg!(
                r#"<circle cx="12" cy="12" r="9" stroke-opacity="0.24" stroke-width="2.6"/><path d="M3.0 12.0 A9 9 0 0 1 14.33 3.31" stroke-width="2.6"/>"#
            ),
            Self::Spinner7 => lucide_svg!(
                r#"<circle cx="12" cy="12" r="9" stroke-opacity="0.24" stroke-width="2.6"/><path d="M5.64 5.64 A9 9 0 0 1 19.79 7.50" stroke-width="2.6"/>"#
            ),
            // Official Antigravity levitating apex mark
            Self::AgentAntigravity => mono_fill_svg!(
                r#"<path d="M12 2.4c1.25 0 2.38.74 2.9 1.94l6.25 14.35c.54 1.24-.42 2.58-1.76 2.47-1.48-.12-2.75-.9-3.65-2.06-1.08-1.4-2.32-2.22-3.74-2.22s-2.66.82-3.74 2.22c-.9 1.16-2.17 1.94-3.65 2.06-1.34.11-2.3-1.23-1.76-2.47L9.1 4.34C9.62 3.14 10.75 2.4 12 2.4zm0 4.35-3.25 7.72c1.02-.52 2.1-.8 3.25-.8s2.23.28 3.25.8L12 6.75z"/>"#
            ),
            // Official OpenAI Codex 6-petal blossom mark (24x24)
            Self::AgentCodex => mono_fill_svg!(
                r#"<path d="M9.205 8.658v-2.26c0-.19.072-.333.238-.428l4.543-2.616c.619-.357 1.356-.523 2.117-.523 2.854 0 4.662 2.212 4.662 4.566 0 .167 0 .357-.024.547l-4.71-2.759a.797.797 0 00-.856 0l-5.97 3.473zm10.609 8.8V12.06c0-.333-.143-.57-.429-.737l-5.97-3.473 1.95-1.118a.433.433 0 01.476 0l4.543 2.617c1.309.76 2.189 2.378 2.189 3.948 0 1.808-1.07 3.473-2.76 4.163zM7.802 12.703l-1.95-1.142c-.167-.095-.239-.238-.239-.428V5.899c0-2.545 1.95-4.472 4.591-4.472 1 0 1.927.333 2.712.928L8.23 5.067c-.285.166-.428.404-.428.737v6.898zM12 15.128l-2.795-1.57v-3.33L12 8.658l2.795 1.57v3.33L12 15.128zm1.796 7.23c-1 0-1.927-.332-2.712-.927l4.686-2.712c.285-.166.428-.404.428-.737v-6.898l1.974 1.142c.167.095.238.238.238.428v5.233c0 2.545-1.974 4.472-4.614 4.472zm-5.637-5.303l-4.544-2.617c-1.308-.761-2.188-2.378-2.188-3.948A4.482 4.482 0 014.21 6.327v5.423c0 .333.143.571.428.738l5.947 3.449-1.95 1.118a.432.432 0 01-.476 0zm-.262 3.9c-2.688 0-4.662-2.021-4.662-4.519 0-.19.024-.38.047-.57l4.686 2.71c.286.167.571.167.856 0l5.97-3.448v2.26c0 .19-.07.333-.237.428l-4.543 2.616c-.619.357-1.356.523-2.117.523zm5.899 2.83a5.947 5.947 0 005.827-4.756C22.287 18.339 24 15.84 24 13.296c0-1.665-.713-3.282-1.998-4.448.119-.5.19-.999.19-1.498 0-3.401-2.759-5.947-5.946-5.947-.642 0-1.26.095-1.88.31A5.962 5.962 0 0010.205 0a5.947 5.947 0 00-5.827 4.757C1.713 5.447 0 7.945 0 10.49c0 1.666.713 3.283 1.998 4.448-.119.5-.19 1-.19 1.499 0 3.401 2.759 5.946 5.946 5.946.642 0 1.26-.095 1.88-.309a5.96 5.96 0 004.162 1.713z"/>"#
            ),
            // Official Anthropic Claude Code starburst mark (24x24)
            Self::AgentClaude => mono_fill_svg!(
                r#"<path fill-rule="nonzero" d="M4.709 15.955l4.72-2.647.08-.23-.08-.128H9.2l-.79-.048-2.698-.073-2.339-.097-2.266-.122-.571-.121L0 11.784l.055-.352.48-.321.686.06 1.52.103 2.278.158 1.652.097 2.449.255h.389l.055-.157-.134-.098-.103-.097-2.358-1.596-2.552-1.688-1.336-.972-.724-.491-.364-.462-.158-1.008.656-.722.881.06.225.061.893.686 1.908 1.476 2.491 1.833.365.304.145-.103.019-.073-.164-.274-1.355-2.446-1.446-2.49-.644-1.032-.17-.619a2.97 2.97 0 01-.104-.729L6.283.134 6.696 0l.996.134.42.364.62 1.414 1.002 2.229 1.555 3.03.456.898.243.832.091.255h.158V9.01l.128-1.706.237-2.095.23-2.695.08-.76.376-.91.747-.492.584.28.48.685-.067.444-.286 1.851-.559 2.903-.364 1.942h.212l.243-.242.985-1.306 1.652-2.064.73-.82.85-.904.547-.431h1.033l.76 1.129-.34 1.166-1.064 1.347-.881 1.142-1.264 1.7-.79 1.36.073.11.188-.02 2.856-.606 1.543-.28 1.841-.315.833.388.091.395-.328.807-1.969.486-2.309.462-3.439.813-.042.03.049.061 1.549.146.662.036h1.622l3.02.225.79.522.474.638-.079.485-1.215.62-1.64-.389-3.829-.91-1.312-.329h-.182v.11l1.093 1.068 2.006 1.81 2.509 2.33.127.578-.322.455-.34-.049-2.205-1.657-.851-.747-1.926-1.62h-.128v.17l.444.649 2.345 3.521.122 1.08-.17.353-.608.213-.668-.122-1.374-1.925-1.415-2.167-1.143-1.943-.14.08-.674 7.254-.316.37-.729.28-.607-.461-.322-.747.322-1.476.389-1.924.315-1.53.286-1.9.17-.632-.012-.042-.14.018-1.434 1.967-2.18 2.945-1.726 1.845-.414.164-.717-.37.067-.662.401-.589 2.388-3.036 1.44-1.882.93-1.086-.006-.158h-.055L4.132 18.56l-1.13.146-.487-.456.061-.746.231-.243 1.908-1.312-.006.006z"/>"#
            ),
            // Official Grok slash-orbit mark
            Self::AgentGrok => mono_fill_svg!(
                r#"<path d="M9.4 15.2l7.6-5.7c.4-.3.9-.2 1.1.3 1 2.4.5 5.2-1.4 7.1-1.9 1.9-4.5 2.4-7 1.4l-2.6 1.2c3.8 2.6 8.5 2 11.4-.9 2.7-2.7 3.4-6.7 2-10.1l2.1-3.1-1.6-.6-2.4 2.5C15.5 4.2 10.6 4.4 7.2 7.8c-2.6 2.6-3.3 6.3-2 9.5L2.5 21l1.8.4 5.1-6.2zm-1.6 1.4c-2.2-2.6-2-6.5.5-8.9 2.2-2.2 5.4-2.6 8-1.3L10 11.2c-1.5 1.1-2.5 2.9-2.2 5.4z"/>"#
            ),
            // Official Gemini four-point star
            Self::AgentGemini => mono_fill_svg!(
                r#"<path d="M12 1.5c.8 5.2 5.3 9.7 10.5 10.5-5.2.8-9.7 5.3-10.5 10.5-.8-5.2-5.3-9.7-10.5-10.5C6.7 11.2 11.2 6.7 12 1.5z"/>"#
            ),
            // OpenCode concentric frame mark
            Self::AgentOpenCode => mono_fill_svg!(
                r#"<path d="M5 3h14v18H5V3zm3 3v12h8V6H8zm2 3h4v6h-4V9z"/>"#
            ),
            // Copilot visor mark
            Self::AgentCopilot => lucide_svg!(
                r#"<path d="M4 11a8 8 0 0 1 16 0v3a4 4 0 0 1-4 4H8a4 4 0 0 1-4-4v-3z"/><circle cx="9.5" cy="12.5" r="1.2"/><circle cx="14.5" cy="12.5" r="1.2"/>"#
            ),
            // Cursor prism mark
            Self::AgentCursor => mono_fill_svg!(
                r#"<path d="M12 2L3.5 7v10L12 22l8.5-5V7L12 2zm0 2.3l6.3 3.7-6.3 3.7L5.7 8 12 4.3zm-6.5 5.4l5.5 3.2v6.4l-5.5-3.2V9.7zm13 0v6.4l-5.5 3.2v-6.4l5.5-3.2z"/>"#
            ),
            Self::AgentGeneric => lucide_svg!(
                r#"<rect width="16" height="16" x="4" y="4" rx="2"/><rect width="6" height="6" x="9" y="9" rx="1"/><path d="M15 2v2"/><path d="M15 20v2"/><path d="M2 15h2"/><path d="M2 9h2"/><path d="M20 15h2"/><path d="M20 9h2"/><path d="M9 2v2"/><path d="M9 20v2"/>"#
            ),
        }
    }
}

/// Returns the 8-frame clockwise rotating ring spinner icon for active agent turns.
pub fn spinner_frame_icon(frame: usize) -> UiIcon {
    match frame % 8 {
        0 => UiIcon::Spinner0,
        1 => UiIcon::Spinner1,
        2 => UiIcon::Spinner2,
        3 => UiIcon::Spinner3,
        4 => UiIcon::Spinner4,
        5 => UiIcon::Spinner5,
        6 => UiIcon::Spinner6,
        _ => UiIcon::Spinner7,
    }
}

/// Renders a crisp, strictly monochrome vector SVG icon tinted with `color`.
/// GPUI's `Svg::paint` only draws when `style.text.color.is_some()`, so `.text_color(color)` is always applied.
pub fn ui_icon(icon: UiIcon, size_px: f32, color: Hsla) -> Svg {
    svg()
        .data(icon.svg_bytes())
        .w(px(size_px))
        .h(px(size_px))
        .flex_shrink_0()
        .text_color(color)
}

/// Renders an official full-color brand logo for recognized AI agents (e.g. Antigravity,
/// Claude `#D97757`, Gemini, Cursor, Kimi, DeepSeek, etc.), gracefully falling back to crisp
/// theme-adaptive vector marks for monochrome brands like Codex / Copilot / Grok.
pub fn agent_brand_icon(driver_id: &str, size_px: f32, fallback_color: Hsla) -> AnyElement {
    let lower = driver_id.trim().to_ascii_lowercase();
    if matches!(
        lower.as_str(),
        "claude" | "claude-code" | "claude-agent-teams" | "openclaude"
    ) {
        return ui_icon(UiIcon::AgentClaude, size_px, hex(0xD97757)).into_any_element();
    }
    if let Some(render_img) = agent_color_brand_image(&lower) {
        return img(render_img)
            .w(px(size_px))
            .h(px(size_px))
            .flex_shrink_0()
            .into_any_element();
    }
    ui_icon(agent_ui_icon(&lower), size_px, fallback_color).into_any_element()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_all_ui_icons_are_valid_monochrome_svgs() {
        for &icon in UiIcon::ALL {
            let text = std::str::from_utf8(icon.svg_bytes()).expect("valid utf8 svg");
            assert!(
                text.starts_with("<svg ") && text.ends_with("</svg>"),
                "invalid svg wrapper for {icon:?}"
            );
            assert!(
                text.contains(r#"viewBox="0 0 24 24""#),
                "missing 24x24 viewBox for {icon:?}"
            );
            let is_mono_stroke =
                text.contains(r##"stroke="#000000""##) && text.contains(r#"fill="none""#);
            let is_mono_fill = text.contains(r##"fill="#000000""##);
            assert!(
                is_mono_stroke || is_mono_fill,
                "icon {icon:?} must be monochrome stroke or fill SVG"
            );
        }
    }

    #[test]
    fn test_wrap_tooltip_lines_cjk_and_ascii_bounds() {
        let sample = "· 协同分治 (cooperative)：默认推荐，并行分治无强制交锁对抗，互不重叠的子仓库或非 Git 普通子文件夹 (scoped_dir) 可 100% 并发修改。\n· 红蓝对抗 (adversarial)：@coord 只读裁判 + 强制交审交锁 + @verifier 门控。";
        let lines = wrap_tooltip_lines(sample, 44);
        assert!(lines.len() >= 4, "expected wrapped lines, got {lines:?}");
        for line in &lines {
            let cols: usize = line
                .chars()
                .map(|c| UnicodeWidthChar::width(c).unwrap_or(1).max(1))
                .sum();
            assert!(
                cols <= 44,
                "line exceeded 44 cols ({cols}): {line:?}"
            );
        }
        let joined: String = lines.iter().map(|l| l.trim()).collect::<Vec<_>>().join("");
        assert!(joined.contains("scoped_dir"));
        assert!(joined.contains("@verifier"));
    }
}
