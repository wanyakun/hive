pub mod app_rail;
pub mod center_stage;
pub mod left_sidebar;
pub mod modals;
pub mod resource_monitor;
pub mod right_inspector;
pub mod settings_view;
pub mod statusbar;
pub mod titlebar;

use std::cell::RefCell;
use std::collections::{BTreeSet, HashMap, HashSet};
use std::path::{Path, PathBuf};
use std::rc::Rc;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::{Duration, Instant};

use gpui::{
    App, Bounds, ClipboardItem, Context, CursorStyle, Entity, FocusHandle, Focusable, FontWeight,
    IntoElement, KeyDownEvent, MouseButton, MouseMoveEvent, MouseUpEvent, PathPromptOptions,
    Pixels, Point, Render, RenderImage, ScrollHandle, SharedString, Window, div, point,
    prelude::*, px,
};

use crate::agent_catalog::{agent_display_name, discover_all_agents, drivers_match};
use crate::agent_history::{
    AgentHistoryEntry, HistoryGroupBy, HistoryScope, SessionDetailPreview,
    apply_global_bindings_to_history, history_entry_key, load_session_detail_preview,
    path_is_within_root, paths_refer_same_dir, scan_agent_history_local,
};
use crate::code_editor::{CodeEditorEvent, CodeEditorView};
use crate::daemon_client::{
    DaemonClient, inspect_commit_diff, inspect_file_diff, run_git_remote_command,
};
use crate::fs_browser::{
    DiffLine, FilePreviewContent, FsTreeEntry, MarkdownBlock, MarkdownViewMode, load_file_preview,
    parse_diff_lines, parse_markdown_document, rehighlight_preview, scan_file_tree_for_search,
    scan_file_tree_with_expanded,
};
use crate::llm_quota::{LlmQuotaSnapshot, fetch_all_llm_quotas};
use crate::models::{
    AgentSessionBinding, AtlasDocDto, BoardPost, CreateProjectTabMode, CreateWorktreeProjectInput,
    DecisionOption, DiffLineComment,
    DiffViewMode, GitContext, ListeningPort, Member, MemoryDocDto, NavRailMode, PeerDto,
    PlanThread, ProjectGroup, QuickCommand, RepoWorktreePlan, RoleSoulItemDto, SavedSessionTabs,
    SavedTabDescriptor, Session, SessionStatus, SettingsCategory, StreamEvent, SubRepoSpec,
    TeamTemplateDto, TriggerDto, TurnEvent, WorktreeBranchMode, WorktreeProgressEvent,
    WorktreeRepoRow, WriteLease, add_diff_line_comment, format_diff_review_markdown,
    generate_tab_uid, group_diff_comments_by_file, remove_diff_line_comment,
    sort_members_for_display,
};
use crate::terminal::pty_host::{
    self, SharedPtyRegistryEntry, agent_logical_key, standalone_logical_key,
};
use crate::terminal::{
    InteractiveTurnPhase, TerminalAttachment, TerminalAttachmentKind, TerminalLinkTarget,
    TerminalSession, TerminalView, TerminalViewEvent, cleanup_pasted_images_cache,
    copy_attachment_to_system_clipboard, is_managed_pasted_image_path,
};
use crate::workspace::resource_monitor::{
    OpenTerminalProbe, ProjectScopeSpec, ResourceAndPortSnapshot, ResourcePopoverTab,
    ResourceProbeInput, collect_resource_and_port_snapshot, format_mem_human,
};
use crate::text_input::{TextField, TextFieldEvent};
use crate::theme::{DesktopPrefs, MarkdownContentWidth, ThemeId, ThemePalette};
use crate::webview_host::{
    ChildWebViewHost, file_path_to_url, normalize_web_url, open_external_url,
    restore_gpui_first_responder,
};

pub const TITLEBAR_HEIGHT: f32 = 36.0;
#[allow(dead_code)]
pub const TABBAR_HEIGHT: f32 = 32.0;
pub const APP_RAIL_WIDTH: f32 = 38.0;
pub const STATUSBAR_HEIGHT: f32 = 24.0;
pub const HUMAN_TAKEOVER_REASON: &str = "human_takeover";

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum RightInspectorTab {
    #[default]
    Explorer,
    SourceControl,
    AgentHistory,
    BoardPlan,
    PortsLive,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum DragSplitter {
    Left,
    Right,
    CenterSplit,
    SourceControlWorktree,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum ActivityCategory {
    #[default]
    All,
    NeedsAttention,
    SessionCompleted,
    BoardDynamic,
}

impl ActivityCategory {
    pub const ALL: &'static [ActivityCategory] = &[
        Self::All,
        Self::NeedsAttention,
        Self::SessionCompleted,
        Self::BoardDynamic,
    ];

    pub fn label(self) -> &'static str {
        match self {
            Self::All => "全部",
            Self::NeedsAttention => "待处理",
            Self::SessionCompleted => "会话完成",
            Self::BoardDynamic => "协作动态",
        }
    }
}

#[derive(Debug, Clone)]
pub struct ActivityItem {
    pub id: String,
    pub category: ActivityCategory,
    pub session_id: String,
    pub session_name: String,
    pub project_name: String,
    pub member_name: String,
    pub driver: String,
    pub status_badge: String,
    pub title: String,
    pub summary: String,
    pub timestamp: i64,
    pub unread: bool,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ContextMenuKind {
    Member {
        session_id: String,
        member_name: String,
    },
    Session {
        session_id: String,
        session_name: String,
    },
    Project {
        repo_root: String,
    },
    ProjectGroup {
        group_id: String,
    },
    File {
        root_dir: String,
        rel_path: String,
        is_dir: bool,
    },
    Tab {
        tab_index: usize,
        tab_id: u64,
    },
    MountedAgentTab {
        session_id: String,
        tab_id: Option<u64>,
        saved_idx: usize,
        title: String,
        work_dir: String,
    },
    PreviewSelection {
        surface: PreviewSurfaceId,
        has_selection: bool,
        full_text: Option<String>,
    },
}

/// Strictly scopes sidebar drag-and-drop reordering so items can only be reordered
/// among siblings at the exact same hierarchy level and parent container.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum SidebarReorderScope {
    ProjectGroups,
    ProjectsInGroup { group_id: String },
    UngroupedProjects,
    SessionsInProject { project_root: String },
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum DropEdge {
    Before,
    After,
}

#[derive(Debug, Clone)]
pub enum SidebarClickAction {
    ToggleProjectGroup { group_id: String },
    SelectProject { repo_root: String },
    SelectSession { session_id: String },
}

#[derive(Debug, Clone)]
pub enum SidebarDragState {
    PendingPress {
        token: u64,
        scope: SidebarReorderScope,
        item_id: String,
        label: String,
        down_pos: Point<Pixels>,
        latest_pos: Point<Pixels>,
        click_action: SidebarClickAction,
    },
    ActiveDrag {
        scope: SidebarReorderScope,
        item_id: String,
        label: String,
        cursor_pos: Point<Pixels>,
        drop_target: Option<(String, DropEdge)>,
    },
}

#[derive(Debug, Clone)]
pub struct SidebarRowHitbox {
    pub scope: SidebarReorderScope,
    pub item_id: String,
    pub bounds: Bounds<Pixels>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct TabDropTarget {
    pub target_tab_id: u64,
    pub target_is_secondary: bool,
    pub edge: DropEdge,
}

#[derive(Debug, Clone)]
pub enum TabDragState {
    PendingPress {
        token: u64,
        tab_id: u64,
        source_is_secondary: bool,
        title: String,
        down_pos: Point<Pixels>,
        latest_pos: Point<Pixels>,
    },
    ActiveDrag {
        tab_id: u64,
        source_is_secondary: bool,
        title: String,
        cursor_pos: Point<Pixels>,
        drop_target: Option<TabDropTarget>,
    },
}

#[derive(Debug, Clone)]
pub struct TabHitbox {
    pub tab_id: u64,
    pub is_secondary_pane: bool,
    pub bounds: Bounds<Pixels>,
}

pub(crate) fn compute_tab_drop_target_from_hitboxes(
    hitboxes: &[TabHitbox],
    dragged_tab_id: u64,
    source_is_secondary: bool,
    pos: Point<Pixels>,
) -> Option<TabDropTarget> {
    if hitboxes.is_empty() {
        return None;
    }

    // Require cursor Y to remain within a generous horizontal band around the tab strip.
    let min_top = hitboxes
        .iter()
        .map(|h| f32::from(h.bounds.top()))
        .fold(f32::INFINITY, f32::min);
    let max_bottom = hitboxes
        .iter()
        .map(|h| f32::from(h.bounds.bottom()))
        .fold(f32::NEG_INFINITY, f32::max);
    let py = f32::from(pos.y);
    if py < min_top - 24.0 || py > max_bottom + 48.0 {
        return None;
    }

    let mut primary: Vec<&TabHitbox> = hitboxes
        .iter()
        .filter(|h| !h.is_secondary_pane)
        .collect();
    let mut secondary: Vec<&TabHitbox> = hitboxes
        .iter()
        .filter(|h| h.is_secondary_pane)
        .collect();
    primary.sort_by(|a, b| f32::from(a.bounds.left()).total_cmp(&f32::from(b.bounds.left())));
    secondary.sort_by(|a, b| f32::from(a.bounds.left()).total_cmp(&f32::from(b.bounds.left())));

    let px_x = f32::from(pos.x);
    let dist_to_pane = |pane: &[&TabHitbox]| -> f32 {
        let Some(first) = pane.first() else {
            return f32::INFINITY;
        };
        let last = pane.last().unwrap();
        let left = f32::from(first.bounds.left());
        let right = f32::from(last.bounds.right());
        if px_x < left {
            left - px_x
        } else if px_x > right {
            px_x - right
        } else {
            0.0
        }
    };

    let (target_is_secondary, pane_tabs): (bool, &[&TabHitbox]) =
        match (primary.is_empty(), secondary.is_empty()) {
            (true, true) => return None,
            (false, true) => (false, &primary),
            (true, false) => (true, &secondary),
            (false, false) => {
                let dp = dist_to_pane(&primary);
                let ds = dist_to_pane(&secondary);
                if ds < dp {
                    (true, &secondary)
                } else {
                    (false, &primary)
                }
            }
        };

    // Single tab in the same pane cannot be reordered onto itself.
    if target_is_secondary == source_is_secondary && pane_tabs.len() < 2 {
        return None;
    }

    let first = pane_tabs.first()?;
    let last = pane_tabs.last()?;
    let first_left = f32::from(first.bounds.left());
    let last_right = f32::from(last.bounds.right());
    if px_x < first_left - 80.0 || px_x > last_right + 160.0 {
        return None;
    }

    let mut chosen: Option<(usize, DropEdge)> = None;
    if px_x <= first_left {
        chosen = Some((0, DropEdge::Before));
    } else if px_x >= last_right {
        chosen = Some((pane_tabs.len() - 1, DropEdge::After));
    } else {
        for (idx, hb) in pane_tabs.iter().enumerate() {
            let left = f32::from(hb.bounds.left());
            let right = f32::from(hb.bounds.right());
            if px_x >= left && px_x <= right {
                let mid = (left + right) * 0.5;
                let edge = if px_x < mid {
                    DropEdge::Before
                } else {
                    DropEdge::After
                };
                chosen = Some((idx, edge));
                break;
            }
            if let Some(next) = pane_tabs.get(idx + 1) {
                let next_left = f32::from(next.bounds.left());
                if px_x > right && px_x < next_left {
                    let gap_mid = (right + next_left) * 0.5;
                    chosen = if px_x < gap_mid {
                        Some((idx, DropEdge::After))
                    } else {
                        Some((idx + 1, DropEdge::Before))
                    };
                    break;
                }
            }
        }
    }

    let (target_pos, edge) = chosen?;
    let target_hb = pane_tabs[target_pos];

    // Filter out no-op drop positions within the same pane (dropping on self or adjacent edge that keeps exact order).
    if target_is_secondary == source_is_secondary {
        if target_hb.tab_id == dragged_tab_id {
            return None;
        }
        if let Some(src_pos) = pane_tabs.iter().position(|h| h.tab_id == dragged_tab_id) {
            let no_op = (edge == DropEdge::Before && target_pos == src_pos + 1)
                || (edge == DropEdge::After && src_pos == target_pos + 1);
            if no_op {
                return None;
            }
        }
    }

    Some(TabDropTarget {
        target_tab_id: target_hb.tab_id,
        target_is_secondary,
        edge,
    })
}

pub(crate) fn reorder_session_tab_in_set(
    set: &mut SessionTabSet,
    dragged_tab_id: u64,
    target: TabDropTarget,
) -> bool {
    let Some(src_idx) = set.tabs.iter().position(|t| t.id == dragged_tab_id) else {
        return false;
    };
    if !set.tabs.iter().any(|t| t.id == target.target_tab_id) {
        return false;
    }

    let was_secondary = set.secondary_tab_ids.contains(&dragged_tab_id);
    let pane_changed = was_secondary != target.target_is_secondary;

    if pane_changed {
        if target.target_is_secondary {
            set.secondary_tab_ids.insert(dragged_tab_id);
            set.split_right_tab_id = Some(dragged_tab_id);
            set.focused_pane_is_secondary = true;
        } else {
            set.secondary_tab_ids.remove(&dragged_tab_id);
            set.primary_active_tab_id = Some(dragged_tab_id);
            set.focused_pane_is_secondary = false;
        }
    }

    let mut order_changed = false;
    if dragged_tab_id != target.target_tab_id {
        let item = set.tabs.remove(src_idx);
        if let Some(new_dst_idx) = set.tabs.iter().position(|t| t.id == target.target_tab_id) {
            let insert_idx = match target.edge {
                DropEdge::Before => new_dst_idx,
                DropEdge::After => new_dst_idx + 1,
            };
            let clamped = insert_idx.min(set.tabs.len());
            order_changed = clamped != src_idx;
            set.tabs.insert(clamped, item);
        } else {
            set.tabs.insert(src_idx.min(set.tabs.len()), item);
        }
    }

    if !pane_changed && !order_changed {
        return false;
    }

    set.rebalance_pane_groups();
    true
}

pub(crate) fn sidebar_item_id_matches(scope: &SidebarReorderScope, a: &str, b: &str) -> bool {
    match scope {
        SidebarReorderScope::ProjectsInGroup { .. } | SidebarReorderScope::UngroupedProjects => {
            paths_refer_same_dir(a, b)
        }
        SidebarReorderScope::ProjectGroups | SidebarReorderScope::SessionsInProject { .. } => {
            a == b
        }
    }
}

pub(crate) fn reorder_items_by_edge<T: Clone>(
    items: &mut Vec<T>,
    dragged_id: &str,
    target_id: &str,
    edge: DropEdge,
    matches_id: impl Fn(&T, &str) -> bool,
) -> bool {
    let Some(src_idx) = items.iter().position(|it| matches_id(it, dragged_id)) else {
        return false;
    };
    let Some(orig_dst_idx) = items.iter().position(|it| matches_id(it, target_id)) else {
        return false;
    };
    if src_idx == orig_dst_idx {
        return false;
    }
    let final_idx_preview = match edge {
        DropEdge::Before => {
            if src_idx < orig_dst_idx {
                orig_dst_idx - 1
            } else {
                orig_dst_idx
            }
        }
        DropEdge::After => {
            if src_idx < orig_dst_idx {
                orig_dst_idx
            } else {
                orig_dst_idx + 1
            }
        }
    };
    if final_idx_preview == src_idx {
        return false;
    }
    let item = items.remove(src_idx);
    let Some(new_dst_idx) = items.iter().position(|it| matches_id(it, target_id)) else {
        items.insert(src_idx.min(items.len()), item);
        return false;
    };
    let insert_idx = match edge {
        DropEdge::Before => new_dst_idx,
        DropEdge::After => new_dst_idx + 1,
    };
    items.insert(insert_idx.min(items.len()), item);
    true
}

pub(crate) fn compute_sidebar_drop_target_from_hitboxes(
    hitboxes: &[SidebarRowHitbox],
    scope: &SidebarReorderScope,
    dragged_id: &str,
    pos: Point<Pixels>,
) -> Option<(String, DropEdge)> {
    let mut siblings: Vec<&SidebarRowHitbox> =
        hitboxes.iter().filter(|r| &r.scope == scope).collect();
    if siblings.len() < 2 {
        return None;
    }
    siblings.sort_by(|a, b| f32::from(a.bounds.top()).total_cmp(&f32::from(b.bounds.top())));

    let min_left = siblings
        .iter()
        .map(|r| f32::from(r.bounds.left()))
        .fold(f32::INFINITY, f32::min);
    let max_right = siblings
        .iter()
        .map(|r| f32::from(r.bounds.right()))
        .fold(f32::NEG_INFINITY, f32::max);
    let px_x = f32::from(pos.x);
    if px_x < min_left - 48.0 || px_x > max_right + 80.0 {
        return None;
    }

    let py_y = f32::from(pos.y);
    for r in &siblings {
        let top = f32::from(r.bounds.top());
        let bottom = f32::from(r.bounds.bottom());
        if py_y >= top && py_y <= bottom {
            if sidebar_item_id_matches(scope, &r.item_id, dragged_id) {
                return None;
            }
            let mid_y = (top + bottom) * 0.5;
            let edge = if py_y < mid_y {
                DropEdge::Before
            } else {
                DropEdge::After
            };
            return Some((r.item_id.clone(), edge));
        }
    }

    // Gentle edge snap within 36px above first / below last sibling, while rejecting distant
    // cross-group or cross-level regions.
    const EDGE_SNAP_PX: f32 = 36.0;
    let first = siblings[0];
    let first_top = f32::from(first.bounds.top());
    if py_y < first_top {
        if first_top - py_y <= EDGE_SNAP_PX
            && !sidebar_item_id_matches(scope, &first.item_id, dragged_id)
        {
            return Some((first.item_id.clone(), DropEdge::Before));
        }
        return None;
    }
    let last = siblings[siblings.len() - 1];
    let last_bottom = f32::from(last.bounds.bottom());
    if py_y > last_bottom {
        if py_y - last_bottom <= EDGE_SNAP_PX
            && !sidebar_item_id_matches(scope, &last.item_id, dragged_id)
        {
            return Some((last.item_id.clone(), DropEdge::After));
        }
        return None;
    }

    // Inside vertical gap between two siblings of the same scope (e.g. expanded child rows).
    for pair in siblings.windows(2) {
        let prev = pair[0];
        let next = pair[1];
        let prev_bottom = f32::from(prev.bounds.bottom());
        let next_top = f32::from(next.bounds.top());
        if py_y > prev_bottom && py_y < next_top {
            if sidebar_item_id_matches(scope, &prev.item_id, dragged_id)
                || sidebar_item_id_matches(scope, &next.item_id, dragged_id)
            {
                return None;
            }
            let mid_gap = (prev_bottom + next_top) * 0.5;
            return if py_y < mid_gap {
                Some((prev.item_id.clone(), DropEdge::After))
            } else {
                Some((next.item_id.clone(), DropEdge::Before))
            };
        }
    }

    None
}

/// Identifies a selectable read-only preview surface (`(tab_id, pane_tag, surface_kind)`),
/// where `surface_kind` is `"md-read"`, `"diff"`, or `"csv"`.
pub type PreviewSurfaceId = (u64, &'static str, &'static str);

#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord)]
pub struct PreviewTextPos {
    pub seg_idx: usize,
    pub byte_offset: usize,
}

#[derive(Clone)]
pub struct PreviewTextSegment {
    pub text: String,
    pub layout: gpui::TextLayout,
    pub sep_after: &'static str,
    pub copy_prefix: String,
    pub links: Vec<(std::ops::Range<usize>, String)>,
}

pub struct PreviewSurfaceState {
    pub focus_handle: FocusHandle,
    pub anchor: Option<PreviewTextPos>,
    pub head: Option<PreviewTextPos>,
    pub is_dragging: bool,
    pub mouse_down_pos: Option<gpui::Point<gpui::Pixels>>,
    pub segments: Rc<RefCell<Vec<PreviewTextSegment>>>,
}

impl PreviewSurfaceState {
    pub fn new(focus_handle: FocusHandle) -> Self {
        Self {
            focus_handle,
            anchor: None,
            head: None,
            is_dragging: false,
            mouse_down_pos: None,
            segments: Rc::new(RefCell::new(Vec::new())),
        }
    }

    pub fn normalized_selection(&self) -> Option<(PreviewTextPos, PreviewTextPos)> {
        let (a, h) = (self.anchor?, self.head?);
        if a == h {
            None
        } else if a < h {
            Some((a, h))
        } else {
            Some((h, a))
        }
    }
}

pub(crate) fn clamp_str_char_boundary(s: &str, idx: usize) -> usize {
    let mut i = idx.min(s.len());
    while i > 0 && !s.is_char_boundary(i) {
        i -= 1;
    }
    i
}

/// Pure multi-segment text extraction shared by preview selection copy and unit tests.
pub(crate) fn extract_selected_text_from_slices(
    segments: &[(&str, &str, &str)],
    anchor: PreviewTextPos,
    head: PreviewTextPos,
) -> Option<String> {
    if segments.is_empty() || anchor == head {
        return None;
    }
    let (start, end) = if anchor < head {
        (anchor, head)
    } else {
        (head, anchor)
    };
    let max_idx = segments.len() - 1;
    let s_idx = start.seg_idx.min(max_idx);
    let e_idx = end.seg_idx.min(max_idx);
    if s_idx > e_idx {
        return None;
    }

    let multi_seg = s_idx < e_idx;
    let mut out = String::new();
    for idx in s_idx..=e_idx {
        let (text, sep_after, copy_prefix) = segments[idx];
        let lo = if idx == s_idx {
            clamp_str_char_boundary(text, start.byte_offset)
        } else {
            0
        };
        let hi = if idx == e_idx {
            clamp_str_char_boundary(text, end.byte_offset)
        } else {
            text.len()
        };
        if lo < hi {
            if multi_seg && lo == 0 && !copy_prefix.is_empty() {
                out.push_str(copy_prefix);
            }
            out.push_str(&text[lo..hi]);
        }
        if idx < e_idx {
            out.push_str(sep_after);
        }
    }
    if out.is_empty() { None } else { Some(out) }
}

pub(crate) fn select_word_range_in_str(text: &str, byte_offset: usize) -> std::ops::Range<usize> {
    let off = clamp_str_char_boundary(text, byte_offset);
    if text.is_empty() {
        return 0..0;
    }
    let is_cjk = |c: char| {
        ('\u{4E00}'..='\u{9FFF}').contains(&c)
            || ('\u{3400}'..='\u{4DBF}').contains(&c)
            || ('\u{3040}'..='\u{30FF}').contains(&c)
            || ('\u{AC00}'..='\u{D7AF}').contains(&c)
    };
    let char_class = |c: char| -> u8 {
        if c.is_whitespace() {
            0
        } else if is_cjk(c) {
            1
        } else if c.is_alphanumeric() || c == '_' || c == '-' {
            2
        } else {
            3
        }
    };

    let target_char = text[off..]
        .chars()
        .next()
        .or_else(|| text[..off].chars().next_back());
    let Some(pivot) = target_char else {
        return off..off;
    };
    let cls = char_class(pivot);

    let mut s = off;
    for (bi, ch) in text[..off].char_indices().rev() {
        if char_class(ch) == cls {
            s = bi;
        } else {
            break;
        }
    }
    let mut e = off;
    for (bi, ch) in text[off..].char_indices() {
        if char_class(ch) == cls {
            e = off + bi + ch.len_utf8();
        } else {
            break;
        }
    }
    s..e
}

pub(crate) fn hit_test_preview_segments(
    segments: &[PreviewTextSegment],
    pos: gpui::Point<gpui::Pixels>,
) -> Option<PreviewTextPos> {
    if segments.is_empty() {
        return None;
    }

    // 1. Direct bounding-box hit test.
    for (idx, seg) in segments.iter().enumerate() {
        let b = seg.layout.bounds();
        if b.contains(&pos) {
            let raw = match seg.layout.index_for_position(pos) {
                Ok(i) | Err(i) => i,
            };
            return Some(PreviewTextPos {
                seg_idx: idx,
                byte_offset: clamp_str_char_boundary(&seg.text, raw),
            });
        }
    }

    // 2. Horizontal row-band match (e.g. clicking in left/right page margin or table padding).
    let mut best_row: Option<(usize, f32, gpui::Bounds<gpui::Pixels>)> = None;
    for (idx, seg) in segments.iter().enumerate() {
        let b = seg.layout.bounds();
        if pos.y >= b.top() && pos.y <= b.bottom() {
            let dx = if pos.x < b.left() {
                f32::from(b.left() - pos.x)
            } else if pos.x > b.right() {
                f32::from(pos.x - b.right())
            } else {
                0.0
            };
            if best_row.as_ref().is_none_or(|(_, best_dx, _)| dx < *best_dx) {
                best_row = Some((idx, dx, b));
            }
        }
    }
    if let Some((idx, _, b)) = best_row {
        let seg = &segments[idx];
        let byte_offset = if pos.x <= b.left() {
            0
        } else if pos.x >= b.right() {
            seg.text.len()
        } else {
            let raw = match seg.layout.index_for_position(pos) {
                Ok(i) | Err(i) => i,
            };
            clamp_str_char_boundary(&seg.text, raw)
        };
        return Some(PreviewTextPos {
            seg_idx: idx,
            byte_offset,
        });
    }

    // 3. Vertical gap between blocks or above/below the entire document.
    let first_b = segments[0].layout.bounds();
    if pos.y < first_b.top() {
        return Some(PreviewTextPos {
            seg_idx: 0,
            byte_offset: 0,
        });
    }
    let last_idx = segments.len() - 1;
    let last_b = segments[last_idx].layout.bounds();
    if pos.y > last_b.bottom() {
        return Some(PreviewTextPos {
            seg_idx: last_idx,
            byte_offset: segments[last_idx].text.len(),
        });
    }

    // Snap to the end of the last segment ending above `pos.y` (browser DOM drag behavior).
    let mut above_best: Option<(usize, f32)> = None;
    for (idx, seg) in segments.iter().enumerate() {
        let b = seg.layout.bounds();
        if b.bottom() <= pos.y {
            let dy = f32::from(pos.y - b.bottom());
            if above_best.as_ref().is_none_or(|(_, best_dy)| dy <= *best_dy) {
                above_best = Some((idx, dy));
            }
        }
    }
    if let Some((idx, _)) = above_best {
        return Some(PreviewTextPos {
            seg_idx: idx,
            byte_offset: segments[idx].text.len(),
        });
    }

    Some(PreviewTextPos {
        seg_idx: 0,
        byte_offset: 0,
    })
}

#[derive(Debug, Clone)]
pub struct ContextMenuState {
    pub kind: ContextMenuKind,
    pub x: f32,
    pub y: f32,
}

#[derive(Debug, Clone)]
pub struct TerminalLinkPopoverState {
    pub source_term_tab_id: Option<u64>,
    pub work_dir: String,
    pub target: TerminalLinkTarget,
    pub x: f32,
    pub y: f32,
}

pub enum TabKind {
    AgentCli {
        member_name: String,
        terminal: Option<Entity<TerminalView>>,
        native_session_id: Option<String>,
        started_at: i64,
    },
    Shell {
        work_dir: String,
        terminal: Entity<TerminalView>,
        agent_driver: Option<String>,
        native_session_id: Option<String>,
        started_at: i64,
    },
    FilePreview {
        root_dir: String,
        rel_path: String,
        ext: String,
        content: FilePreviewContent,
        editor: Option<Entity<CodeEditorView>>,
        is_dirty: bool,
        image_zoom: f32,
        markdown_raw: bool,
        markdown_mode: MarkdownViewMode,
        markdown_toc_open: bool,
    },
    Diff {
        work_dir: String,
        rel_path: String,
        raw_diff: String,
        lines: Vec<DiffLine>,
    },
    Web {
        url: String,
        is_pdf: bool,
        url_input: Entity<TextField>,
    },
}

pub struct WorkspaceTab {
    pub id: u64,
    pub title: String,
    pub kind: TabKind,
}

impl WorkspaceTab {
    pub fn to_saved_descriptor(
        &self,
        pty_id: Option<String>,
        tab_uid: Option<String>,
    ) -> SavedTabDescriptor {
        match &self.kind {
            TabKind::AgentCli {
                member_name,
                terminal,
                native_session_id,
                ..
            } => SavedTabDescriptor::Agent {
                member_name: member_name.clone(),
                was_live: terminal.is_some(),
                native_session_id: native_session_id.clone(),
                pty_id,
            },
            TabKind::Shell {
                work_dir,
                agent_driver,
                native_session_id,
                ..
            } => SavedTabDescriptor::Shell {
                title: self.title.clone(),
                work_dir: work_dir.clone(),
                agent_driver: agent_driver.clone(),
                native_session_id: native_session_id.clone(),
                pty_id,
                tab_uid,
            },
            TabKind::FilePreview {
                root_dir, rel_path, ..
            } => SavedTabDescriptor::File {
                root_dir: root_dir.clone(),
                rel_path: rel_path.clone(),
            },
            TabKind::Diff {
                work_dir, rel_path, ..
            } => SavedTabDescriptor::Diff {
                work_dir: work_dir.clone(),
                rel_path: rel_path.clone(),
            },
            TabKind::Web { url, is_pdf, .. } => SavedTabDescriptor::Web {
                title: self.title.clone(),
                url: url.clone(),
                is_pdf: *is_pdf,
            },
        }
    }
}

pub struct SessionTabSet {
    pub tabs: Vec<WorkspaceTab>,
    pub active_index: usize,
    pub split_right_tab_id: Option<u64>,
    pub secondary_tab_ids: HashSet<u64>,
    pub primary_active_tab_id: Option<u64>,
    pub focused_pane_is_secondary: bool,
    pub split_ratio: f32,
}

impl Default for SessionTabSet {
    fn default() -> Self {
        Self {
            tabs: Vec::new(),
            active_index: 0,
            split_right_tab_id: None,
            secondary_tab_ids: HashSet::new(),
            primary_active_tab_id: None,
            focused_pane_is_secondary: false,
            split_ratio: 0.5,
        }
    }
}

impl SessionTabSet {
    pub fn active_tab(&self) -> Option<&WorkspaceTab> {
        self.tabs.get(self.active_index)
    }

    #[allow(dead_code)]
    pub fn active_tab_mut(&mut self) -> Option<&mut WorkspaceTab> {
        self.tabs.get_mut(self.active_index)
    }

    pub fn clamp_active(&mut self) {
        if self.tabs.is_empty() {
            self.active_index = 0;
        } else if self.active_index >= self.tabs.len() {
            self.active_index = self.tabs.len() - 1;
        }
    }

    /// Returns indices of tabs belonging to the LEFT primary pane group.
    pub fn primary_tab_indices(&self) -> Vec<usize> {
        let mut out = Vec::new();
        for (i, t) in self.tabs.iter().enumerate() {
            if !self.secondary_tab_ids.contains(&t.id) {
                out.push(i);
            }
        }
        out
    }

    /// Returns indices of tabs belonging to the RIGHT secondary split pane group.
    pub fn secondary_tab_indices(&self) -> Vec<usize> {
        let mut out = Vec::new();
        for (i, t) in self.tabs.iter().enumerate() {
            if self.secondary_tab_ids.contains(&t.id) {
                out.push(i);
            }
        }
        if out.is_empty() {
            if let Some(tid) = self.split_right_tab_id {
                if let Some(pos) = self.tabs.iter().position(|t| t.id == tid) {
                    if self.tabs.len() >= 2 && pos != self.active_index {
                        out.push(pos);
                    }
                }
            }
        }
        out
    }

    /// Rebalances primary / secondary pane membership after tab insertion, move, or close:
    /// - Prunes stale IDs
    /// - If primary becomes empty while secondary has tabs, promotes remaining tabs to primary
    /// - If secondary becomes empty, auto-collapses the right split pane
    /// - Keeps `primary_active_tab_id` and `split_right_tab_id` pointing to live tabs in their groups.
    pub fn rebalance_pane_groups(&mut self) {
        self.clamp_active();
        let live_ids: HashSet<u64> = self.tabs.iter().map(|t| t.id).collect();
        self.secondary_tab_ids.retain(|id| live_ids.contains(id));

        if let Some(tid) = self.split_right_tab_id {
            if !live_ids.contains(&tid) {
                self.split_right_tab_id = None;
            } else if !self.secondary_tab_ids.contains(&tid) && self.tabs.len() >= 2 {
                self.secondary_tab_ids.insert(tid);
            }
        }

        let has_primary = self
            .tabs
            .iter()
            .any(|t| !self.secondary_tab_ids.contains(&t.id));
        if !has_primary {
            self.secondary_tab_ids.clear();
            self.split_right_tab_id = None;
            self.focused_pane_is_secondary = false;
        }

        if self.secondary_tab_ids.is_empty() {
            self.split_right_tab_id = None;
            self.focused_pane_is_secondary = false;
        } else {
            let valid_sec = self
                .split_right_tab_id
                .filter(|id| self.secondary_tab_ids.contains(id));
            self.split_right_tab_id = valid_sec.or_else(|| {
                self.tabs
                    .iter()
                    .rev()
                    .find(|t| self.secondary_tab_ids.contains(&t.id))
                    .map(|t| t.id)
            });
        }

        let valid_prim = self
            .primary_active_tab_id
            .filter(|id| live_ids.contains(id) && !self.secondary_tab_ids.contains(id));
        self.primary_active_tab_id = valid_prim.or_else(|| {
            self.tabs
                .get(self.active_index)
                .filter(|t| !self.secondary_tab_ids.contains(&t.id))
                .map(|t| t.id)
                .or_else(|| {
                    self.tabs
                        .iter()
                        .find(|t| !self.secondary_tab_ids.contains(&t.id))
                        .map(|t| t.id)
                })
        });

        // Synchronize `active_index` with whichever pane currently owns focus.
        let focus_tid = if self.focused_pane_is_secondary {
            self.split_right_tab_id.or(self.primary_active_tab_id)
        } else {
            self.primary_active_tab_id.or(self.split_right_tab_id)
        };
        if let Some(tid) = focus_tid {
            if let Some(pos) = self.tabs.iter().position(|t| t.id == tid) {
                self.active_index = pos;
            }
        }
    }

    pub fn resolved_primary_index(&self) -> Option<usize> {
        if self.tabs.is_empty() {
            return None;
        }
        if let Some(pid) = self.primary_active_tab_id {
            if let Some(pos) = self
                .tabs
                .iter()
                .position(|t| t.id == pid && !self.secondary_tab_ids.contains(&t.id))
            {
                return Some(pos);
            }
        }
        if let Some(cur) = self.tabs.get(self.active_index) {
            if !self.secondary_tab_ids.contains(&cur.id) {
                return Some(self.active_index);
            }
        }
        self.tabs
            .iter()
            .position(|t| !self.secondary_tab_ids.contains(&t.id))
            .or(Some(self.active_index.min(self.tabs.len() - 1)))
    }

    /// Strictly resolves the session-local right split pane index WITHOUT any fallback:
    /// returns `Some(pos)` only when `split_right_tab_id` exists in `self.tabs` and differs
    /// from the primary active tab. Closing all right-split tabs immediately collapses the split.
    pub fn resolved_split_right_index(&self) -> Option<usize> {
        let tid = self.split_right_tab_id?;
        let pos = self.tabs.iter().position(|t| t.id == tid)?;
        let prim = self.resolved_primary_index();
        (Some(pos) != prim).then_some(pos)
    }

    pub fn assign_tab_to_secondary(&mut self, tab_id: u64, focus_secondary: bool) {
        if !self.tabs.iter().any(|t| t.id == tab_id) {
            return;
        }
        // Only place in secondary when at least one other tab remains in primary.
        let other_primary = self
            .tabs
            .iter()
            .any(|t| t.id != tab_id && !self.secondary_tab_ids.contains(&t.id));
        if !other_primary {
            return;
        }
        self.secondary_tab_ids.insert(tab_id);
        self.split_right_tab_id = Some(tab_id);
        self.focused_pane_is_secondary = focus_secondary;
        self.rebalance_pane_groups();
    }

    pub fn close_secondary_pane(&mut self) {
        self.secondary_tab_ids.clear();
        self.split_right_tab_id = None;
        self.focused_pane_is_secondary = false;
        self.rebalance_pane_groups();
    }

    /// Resolves which tab `⌘W` should close in the current session:
    /// - Single-pane mode: closes `active_index`
    /// - Dual-pane mode:
    ///   1) If right pane is focused (or an inner right-pane widget owns keyboard focus), closes right tab;
    ///   2) If right pane shows a preview (`FilePreview | Diff | Web`) while left pane hosts a live
    ///      terminal (`AgentCli | Shell`), prefers closing the right preview tab so `⌘W` never kills
    ///      an active terminal while a link preview is open beside it;
    ///   3) Otherwise closes the left primary tab.
    pub fn resolve_cmd_w_target_index(&self, right_widget_focused: bool) -> Option<usize> {
        if self.tabs.is_empty() {
            return None;
        }
        if let Some(sec_idx) = self.resolved_split_right_index() {
            if self.focused_pane_is_secondary || right_widget_focused {
                return Some(sec_idx);
            }
            let right_is_preview = self.tabs.get(sec_idx).is_some_and(|t| {
                matches!(
                    t.kind,
                    TabKind::FilePreview { .. } | TabKind::Diff { .. } | TabKind::Web { .. }
                )
            });
            let left_is_terminal = self
                .resolved_primary_index()
                .and_then(|i| self.tabs.get(i))
                .is_some_and(|t| matches!(t.kind, TabKind::AgentCli { .. } | TabKind::Shell { .. }));
            if right_is_preview && left_is_terminal {
                return Some(sec_idx);
            }
            return self
                .resolved_primary_index()
                .or_else(|| (self.active_index < self.tabs.len()).then_some(self.active_index));
        }
        (self.active_index < self.tabs.len()).then_some(self.active_index)
    }
}

#[derive(Debug, Clone)]
pub struct SubRepoSelection {
    pub spec: SubRepoSpec,
    pub selected: bool,
    pub isolate_write: bool,
}

#[derive(Debug, Clone)]
pub struct CreateProjectWorktreeState {
    pub tab_mode: CreateProjectTabMode,
    pub branch_mode: WorktreeBranchMode,
    pub target_branch_input: Entity<TextField>,
    pub source_label: String,
    pub rows: Vec<WorktreeRepoRow>,
    pub init_submodules: bool,
    pub link_shared: bool,
    pub fetching: bool,
    pub creating: bool,
    pub status_note: String,
    pub error_note: String,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum RepoProvisionStage {
    Pending,
    Running,
    Done,
    Failed(String),
}

#[derive(Debug, Clone)]
pub struct RepoProvisionItem {
    pub name: String,
    #[allow(dead_code)]
    pub source_path: String,
    pub action: String,
    pub base_ref: String,
    pub target_branch: String,
    pub stage: RepoProvisionStage,
    pub detail: String,
}

#[derive(Debug, Clone)]
pub struct CreatingWorktreeProject {
    pub project_root: String,
    pub project_name: String,
    pub target_group_id: Option<String>,
    pub branch_label: String,
    pub init_submodules: bool,
    pub link_shared: bool,
    pub items: Vec<RepoProvisionItem>,
    pub logs: Vec<String>,
    pub finished: bool,
    pub error: Option<String>,
    pub retry_input: CreateWorktreeProjectInput,
    pub retry_source_label: String,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct LinkedWorktreeEntry {
    pub name: String,
    pub wt_dir: String,
    pub main_repo_dir: String,
    pub is_dirty: bool,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ProjectWorktreeDeleteInfo {
    pub entries: Vec<LinkedWorktreeEntry>,
    pub is_outer_container: bool,
}

impl ProjectWorktreeDeleteInfo {
    pub fn has_worktrees(&self) -> bool {
        !self.entries.is_empty()
    }

    pub fn dirty_count(&self) -> usize {
        self.entries.iter().filter(|e| e.is_dirty).count()
    }
}

/// Strictly parses a `.git` gitfile (`gitdir: .../worktrees/<name>`) inside `dir` and returns
/// the canonical main repository root path. Main repositories (where `.git` is a directory) and
/// non-worktree `.git` files return `None` so main repositories can NEVER be deleted by worktree cleanup.
pub fn parse_linked_worktree_gitfile(dir: &Path) -> Option<PathBuf> {
    let dot_git = dir.join(".git");
    let meta = std::fs::symlink_metadata(&dot_git).ok()?;
    if !meta.is_file() {
        return None;
    }
    let content = std::fs::read_to_string(&dot_git).ok()?;
    let gitdir_raw = content.trim().strip_prefix("gitdir:")?.trim();
    if gitdir_raw.is_empty() {
        return None;
    }
    let gitdir_path = if Path::new(gitdir_raw).is_absolute() {
        PathBuf::from(gitdir_raw)
    } else {
        dir.join(gitdir_raw)
    };
    let canon_gitdir = std::fs::canonicalize(&gitdir_path).unwrap_or(gitdir_path);
    // Linked worktree gitdir must live under `<common_git_dir>/worktrees/<entry>`.
    let parent_worktrees = canon_gitdir.parent()?;
    if parent_worktrees.file_name().and_then(|s| s.to_str()) != Some("worktrees") {
        return None;
    }
    let common_git_dir = parent_worktrees.parent()?;
    if common_git_dir.file_name().and_then(|s| s.to_str()) == Some(".git") {
        common_git_dir.parent().map(Path::to_path_buf)
    } else {
        Some(common_git_dir.to_path_buf())
    }
}

fn check_git_worktree_dirty(dir: &Path) -> bool {
    std::process::Command::new("git")
        .args(["-C", &dir.to_string_lossy(), "status", "--porcelain"])
        .output()
        .map(|out| out.status.success() && !String::from_utf8_lossy(&out.stdout).trim().is_empty())
        .unwrap_or(false)
}

/// Fast < 1ms structural detection of physical Linked Git Worktrees belonging to `project_root`
/// (pure `.git` file header reads with zero `git` subprocesses so delete confirmation modals open
/// instantaneously without blocking the UI thread).
/// Main Git repositories (`.git/` folder) and external referenced repos are strictly excluded.
pub fn detect_project_linked_worktrees_fast(project_root: &str) -> ProjectWorktreeDeleteInfo {
    let root = std::fs::canonicalize(project_root).unwrap_or_else(|_| PathBuf::from(project_root));
    if !root.is_dir() {
        return ProjectWorktreeDeleteInfo::default();
    }

    // Case 1: Single-repo linked worktree directly at `project_root`.
    if let Some(main_repo) = parse_linked_worktree_gitfile(&root) {
        let name = root
            .file_name()
            .map(|s| s.to_string_lossy().to_string())
            .unwrap_or_else(|| project_root.to_string());
        return ProjectWorktreeDeleteInfo {
            entries: vec![LinkedWorktreeEntry {
                name,
                wt_dir: root.to_string_lossy().to_string(),
                main_repo_dir: main_repo.to_string_lossy().to_string(),
                is_dirty: false,
            }],
            is_outer_container: false,
        };
    }

    // If `project_root/.git` is a directory (standalone main repo), NEVER classify as worktree.
    if root.join(".git").exists() {
        return ProjectWorktreeDeleteInfo::default();
    }

    // Case 2: Multi-repo outer directory containing direct child linked worktrees.
    let mut entries = Vec::new();
    if let Ok(rd) = std::fs::read_dir(&root) {
        for ent in rd.flatten() {
            let child = ent.path();
            if !child.is_dir() {
                continue;
            }
            if let Some(main_repo) = parse_linked_worktree_gitfile(&child) {
                let name = child
                    .file_name()
                    .map(|s| s.to_string_lossy().to_string())
                    .unwrap_or_default();
                entries.push(LinkedWorktreeEntry {
                    name,
                    wt_dir: child.to_string_lossy().to_string(),
                    main_repo_dir: main_repo.to_string_lossy().to_string(),
                    is_dirty: false,
                });
            }
        }
    }
    entries.sort_by(|a, b| a.name.cmp(&b.name));
    ProjectWorktreeDeleteInfo {
        is_outer_container: !entries.is_empty(),
        entries,
    }
}

/// Checks `git status --porcelain` across all detected worktree entries in parallel.
pub fn populate_worktrees_dirty_parallel(info: &mut ProjectWorktreeDeleteInfo) {
    if info.entries.is_empty() {
        return;
    }
    std::thread::scope(|s| {
        for entry in &mut info.entries {
            s.spawn(move || {
                entry.is_dirty = check_git_worktree_dirty(Path::new(&entry.wt_dir));
            });
        }
    });
}

/// Detects physical Linked Git Worktrees belonging to `project_root` and probes dirty state in parallel.
#[allow(dead_code)]
pub fn detect_project_linked_worktrees(project_root: &str) -> ProjectWorktreeDeleteInfo {
    let mut info = detect_project_linked_worktrees_fast(project_root);
    populate_worktrees_dirty_parallel(&mut info);
    info
}

/// Safely removes verified Linked Git Worktree directories via `git worktree remove --force`
/// + `git worktree prune`, and cleans up an empty multi-repo outer folder if nothing else remains.
pub fn cleanup_linked_worktrees(
    project_root: &str,
    info: &ProjectWorktreeDeleteInfo,
) -> (usize, Vec<String>) {
    let mut removed = 0usize;
    let mut errors = Vec::new();
    for entry in &info.entries {
        let wt_path = Path::new(&entry.wt_dir);
        if !wt_path.exists() {
            continue;
        }
        // Double-check physical safety right before deletion: MUST still be a linked worktree gitfile.
        if parse_linked_worktree_gitfile(wt_path).is_none() {
            errors.push(format!("跳过非工作树目录 {}", entry.name));
            continue;
        }
        let git_ok = std::process::Command::new("git")
            .args([
                "-C",
                &entry.main_repo_dir,
                "worktree",
                "remove",
                "--force",
                &entry.wt_dir,
            ])
            .output()
            .map(|o| o.status.success())
            .unwrap_or(false);
        if !git_ok && wt_path.exists() {
            if let Err(err) = std::fs::remove_dir_all(wt_path) {
                errors.push(format!("{}: {err}", entry.name));
                continue;
            }
        }
        let _ = std::process::Command::new("git")
            .args(["-C", &entry.main_repo_dir, "worktree", "prune"])
            .output();
        removed += 1;
    }

    if info.is_outer_container {
        let root = Path::new(project_root);
        if root.is_dir() {
            let mut only_junk = true;
            if let Ok(rd) = std::fs::read_dir(root) {
                for ent in rd.flatten() {
                    let fname = ent.file_name().to_string_lossy().to_string();
                    let p = ent.path();
                    let removable = if fname == ".DS_Store" {
                        true
                    } else if (fname == "AGENTS.md" || fname == "CLAUDE.md") && p.is_file() {
                        std::fs::read_to_string(&p)
                            .map(|s| {
                                s.starts_with(
                                    "# Workspace Context Entry (Hive Multi-Repo Workspace)",
                                )
                            })
                            .unwrap_or(false)
                    } else if fname == ".hive" && p.is_dir() {
                        std::fs::read_dir(&p)
                            .map(|sub| {
                                sub.flatten().all(|se| {
                                    matches!(
                                        se.file_name().to_string_lossy().as_ref(),
                                        ".DS_Store"
                                            | "origin.json"
                                            | "ATLAS.md"
                                            | "MEMORY.md"
                                            | "atlas.meta.json"
                                            | "roles"
                                    )
                                })
                            })
                            .unwrap_or(false)
                    } else if fname == ".hive.toml" && p.is_file() {
                        root.join(".hive").join("origin.json").is_file()
                    } else {
                        false
                    };
                    if !removable {
                        only_junk = false;
                        break;
                    }
                }
            }
            if only_junk {
                let _ = std::fs::remove_dir_all(root);
            }
        }
    }
    (removed, errors)
}

/// Decodes a local image into a GPUI `RenderImage` (BGRA byte order) capped to 320x220
/// for crisp low-memory thumbnail & hover preview rendering.
pub fn load_attachment_thumbnail_bgra(path: &str) -> Option<(Arc<RenderImage>, u32, u32)> {
    let bytes = std::fs::read(path).ok()?;
    if bytes.is_empty() || bytes.len() > 25 * 1024 * 1024 {
        return None;
    }
    let dyn_img = image::load_from_memory(&bytes).ok()?;
    let orig_w = dyn_img.width();
    let orig_h = dyn_img.height();
    let thumb = if orig_w > 320 || orig_h > 220 {
        dyn_img.thumbnail(320, 220)
    } else {
        dyn_img
    };
    let mut rgba = thumb.to_rgba8();
    // GPUI 0.3 RenderImage expects BGRA pixel byte order.
    for pixel in rgba.chunks_exact_mut(4) {
        pixel.swap(0, 2);
    }
    let frame = image::Frame::new(rgba);
    let render_img = Arc::new(RenderImage::new(smallvec::smallvec![frame]));
    Some((render_img, orig_w, orig_h))
}

#[derive(Clone)]
pub struct NewSessionRoleRow {
    pub name_input: Entity<TextField>,
    pub fixed_name: String,
    pub role: String,
    pub workspace: String,
    pub driver: String,
    pub model_input: Entity<TextField>,
}

pub enum ModalState {
    CommandPalette {
        query: Entity<TextField>,
        selected_idx: usize,
        files_only: bool,
    },
    CreateProject {
        import_dir: Option<String>,
        target_group_id: Option<String>,
        name_input: Entity<TextField>,
        parent_dir_input: Entity<TextField>,
        init_git: bool,
        scanned_dir: String,
        sub_entries: Vec<SubRepoSelection>,
        sub_filter_input: Entity<TextField>,
        wt: CreateProjectWorktreeState,
    },
    NewSession {
        repo_root: String,
        name_input: Entity<TextField>,
        mode: String,
        governance: String,
        template_id: String,
        custom_team: bool,
        templates: Vec<TeamTemplateDto>,
        driver: String,
        model_input: Entity<TextField>,
        role_rows: Vec<NewSessionRoleRow>,
        editing_role_picker: Option<usize>,
        sub_repos: Vec<SubRepoSelection>,
        enable_isolation: bool,
        isolation_kind: String,
        target_branch_input: Entity<TextField>,
    },
    RenameSession {
        session_id: String,
        name_input: Entity<TextField>,
    },
    RenameProject {
        repo_root: String,
        name_input: Entity<TextField>,
    },
    RenameProjectGroup {
        group_id: String,
        name_input: Entity<TextField>,
    },
    ConfirmDeleteProject {
        repo_root: String,
        clean_worktrees: bool,
        wt_info: ProjectWorktreeDeleteInfo,
        checking_dirty: bool,
    },
    ConfirmDeleteProjectGroup {
        group_id: String,
        group_name: String,
    },
    ConfirmRemoveMember {
        #[allow(dead_code)]
        session_id: String,
        member_name: String,
        is_retired: bool,
    },
    ConfirmCloseMountedAgent {
        session_id: String,
        tab_id: Option<u64>,
        saved_idx: usize,
        title: String,
    },
    ConfirmTrashFsEntry {
        root_dir: String,
        rel_path: String,
        is_dir: bool,
    },
    ConfirmDeleteQuickCommand {
        index: usize,
        label: String,
    },
    AddWorker {
        name_input: Entity<TextField>,
        role: String,
        driver: String,
        model_input: Entity<TextField>,
        workspace_mode: String,
        ext_path_input: Entity<TextField>,
        scope_path_input: Entity<TextField>,
        lifecycle: String,
        primary_repo: String,
        remote_peer: String,
        peers: Vec<PeerDto>,
        sub_repos: Vec<String>,
    },
    ArchiveSession {
        session_id: String,
        session_name: String,
        note_input: Entity<TextField>,
    },
    RenameWorker {
        old_name: String,
        new_name_input: Entity<TextField>,
    },
    SwitchModel {
        member_name: String,
        model_input: Entity<TextField>,
    },
    #[allow(dead_code)]
    ThemePicker,
    OpenWebUrl {
        url_input: Entity<TextField>,
    },
    ConfirmDeleteSession {
        session_id: String,
        session_name: String,
    },
    #[allow(dead_code)]
    ConfirmQuitCompletely,
    #[allow(dead_code)]
    AddQuickCommand {
        label_input: Entity<TextField>,
        cmd_input: Entity<TextField>,
    },
    CreateFsEntry {
        root_dir: String,
        parent_rel: String,
        is_dir: bool,
        name_input: Entity<TextField>,
    },
    RenameFsEntry {
        root_dir: String,
        rel_path: String,
        name_input: Entity<TextField>,
    },
}

pub struct WorkspaceApp {
    pub daemon: DaemonClient,
    pub prefs: DesktopPrefs,
    pub palette: ThemePalette,
    pub focus_handle: FocusHandle,

    // Layout & navigation rail state
    pub left_width: f32,
    pub right_width: f32,
    pub left_collapsed: bool,
    pub right_collapsed: bool,
    pub dragging_splitter: Option<DragSplitter>,
    pub quick_commands_open: bool,
    pub nav_rail: NavRailMode,
    pub settings_open: bool,
    pub settings_category: SettingsCategory,
    pub settings_search_input: Entity<TextField>,
    pub sidebar_search_input: Entity<TextField>,
    pub new_tab_search_input: Entity<TextField>,
    pub new_tab_menu_open: bool,
    pub new_tab_target_secondary: bool,
    pub project_add_menu_open: bool,
    pub project_group_add_menu_id: Option<String>,
    pub sidebar_drag: Option<SidebarDragState>,
    pub sidebar_drag_seq: u64,
    pub sidebar_row_bounds: Rc<RefCell<Vec<SidebarRowHitbox>>>,
    pub tab_drag: Option<TabDragState>,
    pub tab_drag_seq: u64,
    pub tab_hitboxes: Rc<RefCell<Vec<TabHitbox>>>,
    pub show_hidden_projects: bool,
    pub context_menu: Option<ContextMenuState>,
    pub terminal_link_popover: Option<TerminalLinkPopoverState>,
    pub terminal_attachments: HashMap<u64, Vec<TerminalAttachment>>,
    pub attachments_popover_tab: Option<u64>,
    pub hovered_attachment_card: Option<(u64, String)>,
    pub attachment_hover_seq: u64,
    pub attachment_thumb_cache: RefCell<HashMap<String, Option<(Arc<RenderImage>, u32, u32)>>>,
    pub creating_projects: HashMap<String, CreatingWorktreeProject>,
    pub resource_snapshot: ResourceAndPortSnapshot,
    pub resource_popover_open: bool,
    pub resource_popover_tab: ResourcePopoverTab,
    pub resource_collapsed_nodes: HashSet<String>,
    pub resource_hive_self_expanded: bool,
    pub ports_popover_open: bool,
    pub ports_show_external: bool,

    // Daemon & collaboration state
    pub daemon_online: bool,
    pub sessions: Vec<Session>,
    pub collapsed_projects: HashSet<String>,
    pub collapsed_sessions: HashSet<String>,
    pub collapsed_abnormal_groups: HashSet<String>,
    pub expanded_retired_groups: HashSet<String>,
    pub active_session_id: String,
    pub active_member_name: String,
    pub selected_project_root: String,
    pub left_focus_is_project: bool,
    pub active_sub_repo_dir: Option<String>,
    pub plan_focused: bool,
    pub session_status: Option<SessionStatus>,
    pub cached_session_members: HashMap<String, Vec<Member>>,
    pub session_resumed_native_ids: HashMap<String, HashSet<String>>,
    pub board_posts: Vec<BoardPost>,
    pub turn_events: Vec<TurnEvent>,
    pub git_context: GitContext,
    pub source_git_context: Option<GitContext>,
    pub git_refresh_seq: u64,
    pub git_remote_busy: Option<String>,
    pub commits_collapsed: bool,
    pub source_commits_collapsed: bool,
    pub sc_split_container_bounds: Rc<RefCell<Option<Bounds<Pixels>>>>,
    pub sc_repo_collapsed: HashMap<String, bool>,
    pub sc_repo_commits_open: HashSet<String>,
    pub repo_commit_inputs: HashMap<String, Entity<TextField>>,
    pub fs_entries: Vec<FsTreeEntry>,
    pub fs_search_entries: Vec<FsTreeEntry>,
    pub fs_root_dir: String,
    pub expanded_dirs: HashSet<String>,
    pub explorer_search_open: bool,
    pub plan_card_collapsed: bool,
    pub show_hidden_files: bool,
    pub file_filter_input: Entity<TextField>,
    pub commit_msg_input: Entity<TextField>,
    pub source_commit_msg_input: Entity<TextField>,
    pub pending_discard_path: Option<String>,
    pub listening_ports: Vec<ListeningPort>,

    // Activity & Notifications inbox + state transition tracking
    pub activity_filter: ActivityCategory,
    pub activity_show_read: bool,
    pub activity_search_input: Entity<TextField>,
    pub activity_items: Vec<ActivityItem>,
    pub read_activity_ids: HashSet<String>,
    pub dismissed_activity_ids: HashSet<String>,
    pub last_member_states: HashMap<(String, String), String>,
    pub last_pty_alive: HashMap<(String, String), bool>,
    pub last_notified_post_seq: HashMap<String, i32>,
    pub member_states_seeded: bool,
    pub window_is_active: bool,
    pub spinner_frame: usize,
    pub last_seen_pty_phase: HashMap<u64, InteractiveTurnPhase>,
    pub last_seen_pty_turn_seq: HashMap<u64, u64>,
    pub last_seen_pty_attention_seq: HashMap<u64, u64>,
    pub last_turn_notified_member_ts: HashMap<(String, String), i64>,
    pub last_os_notification_ts: HashMap<(String, String, bool), i64>,
    pub unread_tab_ids: HashSet<u64>,
    pub unread_members: HashSet<(String, String)>,
    pub shared_live_ptys: HashMap<String, SharedPtyRegistryEntry>,
    pub last_pty_registry_mtime: Option<std::time::SystemTime>,
    pub last_pty_viewports_mtime: Option<std::time::SystemTime>,

    // Right inspector: Agent History & LLM Quotas
    pub agent_history: Vec<AgentHistoryEntry>,
    pub agent_history_loading: bool,
    pub history_scope: HistoryScope,
    pub history_selected_drivers: BTreeSet<String>,
    pub history_starred_only: bool,
    pub history_hide_empty: bool,
    pub history_filter_dropdown_open: bool,
    pub expanded_history_key: Option<String>,
    pub history_detail_cache: HashMap<String, SessionDetailPreview>,
    pub history_group_by: HistoryGroupBy,
    pub history_search_input: Entity<TextField>,
    pub llm_quota: LlmQuotaSnapshot,
    pub quota_popover_open: bool,

    // Agent settings expansion state
    pub expanded_agent_setting: Option<String>,
    pub show_uninstalled_agents: bool,

    // Right inspector & composer inputs
    pub right_tab: RightInspectorTab,
    pub post_type: String,
    pub post_silent: bool,
    pub post_mentions_input: Entity<TextField>,
    pub post_lock_input: Entity<TextField>,
    pub post_title_input: Entity<TextField>,
    pub post_body_input: Entity<TextField>,
    pub post_ask_input: Entity<TextField>,
    pub post_options_input: Entity<TextField>,
    pub plan_title_input: Entity<TextField>,
    pub plan_line_input: Entity<TextField>,
    pub answering_decision_seqs: HashSet<i32>,

    // Right inspector Board & PLAN control center (Memory & SOUL / Triggers / Multi-repo lock / DAG)
    pub board_memory_drawer_open: bool,
    pub board_triggers_drawer_open: bool,
    pub board_plan_editing: bool,
    pub board_dag_expanded: bool,
    pub board_composer_advanced: bool,
    pub board_expanded_posts: HashSet<i32>,
    pub board_collapsed_posts: HashSet<i32>,
    pub board_md_cache: RefCell<HashMap<i32, (ThemeId, u64, Arc<Vec<MarkdownBlock>>)>>,
    pub memory_doc: Option<MemoryDocDto>,
    pub atlas_doc: Option<AtlasDocDto>,
    pub role_souls: Vec<RoleSoulItemDto>,
    pub memory_append_input: Entity<TextField>,
    pub session_triggers: Vec<TriggerDto>,
    pub trigger_kind: String,
    pub trigger_expr_input: Entity<TextField>,
    pub trigger_wake_member: String,
    pub trigger_prompt_input: Entity<TextField>,
    pub selected_lock_repo: String,
    pub plan_add_thread_open: bool,
    pub plan_thread_id_input: Entity<TextField>,
    pub plan_thread_name_input: Entity<TextField>,
    pub plan_thread_owner_input: Entity<TextField>,
    pub plan_thread_deps_input: Entity<TextField>,
    pub plan_thread_deliverable_input: Entity<TextField>,

    // Git Diff line-level review comments (#6.5)
    pub diff_comments: Vec<DiffLineComment>,
    pub diff_comment_next_id: u64,
    pub active_diff_comment_anchor: Option<(String, String, usize, String)>,
    pub diff_comment_input: Entity<TextField>,
    pub diff_review_target: String,

    // Center multi-tab workspace (remembered per session!)
    pub session_tabs: HashMap<String, SessionTabSet>,
    pub pinned_tab_ids: HashSet<u64>,
    pub next_tab_id: u64,
    pub pending_takeovers: HashSet<String>,
    pub find_bar_open: bool,
    pub find_query_input: Entity<TextField>,
    pub find_match_index: usize,
    pub diff_view_mode: DiffViewMode,
    pub last_tab_activity: HashMap<u64, Instant>,
    pub hibernated_tabs: HashSet<u64>,
    pub hibernated_snapshots: HashMap<u64, String>,
    pub highlighted_file_line: Option<(String, usize)>,
    pub pending_focus_active_pane: bool,
    pub preview_surfaces: HashMap<PreviewSurfaceId, PreviewSurfaceState>,
    code_scroll_handle: ScrollHandle,
    diff_scroll_handle: ScrollHandle,
    pub md_scroll_handle: ScrollHandle,
    pub left_tree_scroll_handle: ScrollHandle,
    pub pending_locate_sidebar_target: bool,

    // On-demand local wry Child WebView host (0 instances when no web/PDF tab open!)
    pub webview_host: Rc<RefCell<ChildWebViewHost>>,
    pub last_web_bounds: Rc<RefCell<Option<Bounds<Pixels>>>>,

    // Active top-level modal (automatically hides wry Child WebView when Some!)
    pub modal: Option<ModalState>,
    pub toast: Option<(String, bool)>,
    pub pending_auto_launch: Option<(String, String)>,
    pub pending_project_target_group_id: Option<String>,
    pub tab_pty_ids: HashMap<u64, String>,
    pub tab_uids: HashMap<u64, String>,
    pub global_agent_bindings: Vec<AgentSessionBinding>,

    // Lossless in-app updater (backed by hive-pty-host + stable code signing identity)
    pub available_update: Option<crate::updater::AvailableUpdate>,
    pub update_busy: bool,
    pub update_dismissed_tag: Option<String>,

    // Background subscribe & periodic sync handles
    pub sub_stop: Option<Arc<AtomicBool>>,
    pub pending_stream_events: Arc<parking_lot::Mutex<Vec<StreamEvent>>>,
    _sync_task: gpui::Task<()>,
    _appearance_sub: gpui::Subscription,
}

impl WorkspaceApp {
    pub fn new(
        daemon: DaemonClient,
        initial_session: Option<String>,
        initial_member: Option<String>,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) -> Self {
        let prefs = DesktopPrefs::load(daemon.hive_home());
        let palette = prefs.theme.resolve(window.appearance());
        let focus_handle = cx.focus_handle();

        let file_filter_input =
            cx.new(|cx| TextField::new("过滤文件名...", palette, cx).with_borderless());
        let history_search_input = cx.new(|cx| {
            TextField::new("搜索会话标题 / 项目 / ID...", palette, cx).with_borderless()
        });
        let sidebar_search_input =
            cx.new(|cx| TextField::new("搜索", palette, cx).with_borderless());
        let activity_search_input =
            cx.new(|cx| TextField::new("搜索通知 / 角色 / 项目...", palette, cx).with_borderless());
        let settings_search_input =
            cx.new(|cx| TextField::new("搜索设置项...", palette, cx).with_borderless());
        let new_tab_search_input = cx.new(|cx| {
            TextField::new("搜索打开的标签页、历史记录、文件、URL 和智能体...", palette, cx)
                .with_borderless()
        });
        let commit_msg_input = cx.new(|cx| TextField::new("输入提交说明 (Commit)...", palette, cx));
        let source_commit_msg_input =
            cx.new(|cx| TextField::new("输入主 Worktree 提交说明 (Commit)...", palette, cx));
        let find_query_input =
            cx.new(|cx| TextField::new("页内查找...", palette, cx).with_borderless());
        let post_mentions_input =
            cx.new(|cx| TextField::new("@对象 (如 coord,agy)", palette, cx));
        let post_lock_input = cx.new(|cx| TextField::new("可选交锁 (如 agy)", palette, cx));
        let post_title_input = cx.new(|cx| TextField::new("帖子标题 (可选)", palette, cx));
        let post_body_input =
            cx.new(|cx| TextField::new("以 @human 插话发言，Enter 直接发送...", palette, cx));
        let post_ask_input = cx.new(|cx| TextField::new("决策问题 (Ask，选填)", palette, cx));
        let post_options_input = cx.new(|cx| {
            TextField::new(
                "候选选项（逗号或 | 分隔，末尾加 * 标为推荐，如 方案A*, 方案B）",
                palette,
                cx,
            )
        });
        let plan_title_input = cx.new(|cx| TextField::new("输入全局主目标标题", palette, cx));
        let plan_line_input = cx.new(|cx| TextField::new("输入阶段目标与当前策略说明", palette, cx));
        let memory_append_input = cx.new(|cx| {
            TextField::new("快速记入一条项目经验/结论，Enter 追加...", palette, cx)
        });
        let trigger_expr_input = cx.new(|cx| {
            TextField::new("条件命令 (test -f ready.flag) 或 Cron (@every 5m)", palette, cx)
        });
        let trigger_prompt_input =
            cx.new(|cx| TextField::new("触发后唤醒提示词 (可选)", palette, cx));
        let plan_thread_id_input = cx.new(|cx| TextField::new("线程 ID (如 t4，留空自动)", palette, cx));
        let plan_thread_name_input = cx.new(|cx| TextField::new("线程名称 (必填)", palette, cx));
        let plan_thread_owner_input =
            cx.new(|cx| TextField::new("负责人 @owner (可选)", palette, cx));
        let plan_thread_deps_input =
            cx.new(|cx| TextField::new("前置依赖 deps (逗号分隔，如 t1,t2)", palette, cx));
        let plan_thread_deliverable_input =
            cx.new(|cx| TextField::new("交付物说明 (可选)", palette, cx));
        let diff_comment_input = cx.new(|cx| {
            TextField::new("输入行级审阅意见，Enter 添加，Esc 取消...", palette, cx)
                .with_borderless()
        });

        // Pressing Enter in post_body_input immediately sends @human board message!
        cx.subscribe(&post_body_input, |this, _, ev: &TextFieldEvent, cx| {
            if matches!(ev, TextFieldEvent::Submit(_)) {
                this.submit_board_post(cx);
            }
        })
        .detach();

        cx.subscribe(&memory_append_input, |this, _, ev: &TextFieldEvent, cx| {
            if matches!(ev, TextFieldEvent::Submit(_)) {
                this.append_quick_memory_note(cx);
            }
        })
        .detach();

        cx.subscribe(&post_options_input, |_, _, ev: &TextFieldEvent, cx| {
            if matches!(ev, TextFieldEvent::Changed(_)) {
                cx.notify();
            }
        })
        .detach();

        cx.subscribe(&trigger_prompt_input, |this, _, ev: &TextFieldEvent, cx| {
            if matches!(ev, TextFieldEvent::Submit(_)) {
                this.submit_new_trigger(cx);
            }
        })
        .detach();

        cx.subscribe(
            &plan_thread_deliverable_input,
            |this, _, ev: &TextFieldEvent, cx| {
                if matches!(ev, TextFieldEvent::Submit(_)) {
                    this.add_plan_thread_from_form(cx);
                }
            },
        )
        .detach();

        cx.subscribe(&diff_comment_input, |this, _, ev: &TextFieldEvent, cx| match ev {
            TextFieldEvent::Changed(_) => cx.notify(),
            TextFieldEvent::Submit(_) => this.commit_active_diff_comment(cx),
            TextFieldEvent::Escape => this.cancel_active_diff_comment(cx),
        })
        .detach();

        cx.subscribe(&file_filter_input, |this, _, ev: &TextFieldEvent, cx| {
            if matches!(ev, TextFieldEvent::Changed(_)) {
                this.rescan_explorer_entries(cx);
            }
        })
        .detach();

        cx.subscribe(&history_search_input, |_, _, ev: &TextFieldEvent, cx| {
            if matches!(ev, TextFieldEvent::Changed(_)) {
                cx.notify();
            }
        })
        .detach();

        cx.subscribe(&sidebar_search_input, |_, _, ev: &TextFieldEvent, cx| {
            if matches!(ev, TextFieldEvent::Changed(_)) {
                cx.notify();
            }
        })
        .detach();

        cx.subscribe(&activity_search_input, |_, _, ev: &TextFieldEvent, cx| {
            if matches!(ev, TextFieldEvent::Changed(_)) {
                cx.notify();
            }
        })
        .detach();

        cx.subscribe(&settings_search_input, |_, _, ev: &TextFieldEvent, cx| {
            if matches!(ev, TextFieldEvent::Changed(_)) {
                cx.notify();
            }
        })
        .detach();

        cx.subscribe_in(
            &new_tab_search_input,
            window,
            |this, _, ev: &TextFieldEvent, window, cx| match ev {
                TextFieldEvent::Changed(_) => {
                    cx.notify();
                }
                TextFieldEvent::Submit(_) => {
                    this.execute_new_tab_search_first_match(window, cx);
                }
                TextFieldEvent::Escape => {
                    this.new_tab_menu_open = false;
                    this.focus_active_center_pane(window, cx);
                    cx.notify();
                }
            },
        )
        .detach();

        cx.subscribe(&find_query_input, |this, _, ev: &TextFieldEvent, cx| match ev {
            TextFieldEvent::Changed(_) => {
                this.find_match_index = 0;
                this.sync_active_find_view(cx);
                cx.notify();
            }
            TextFieldEvent::Submit(_) => {
                this.step_find_match(1, cx);
            }
            TextFieldEvent::Escape => {
                this.close_find_bar(cx);
            }
        })
        .detach();

        // Automatically follow macOS Dark/Light appearance changes when ThemeId::System is active.
        let appearance_sub = cx.observe_window_appearance(window, |this, window, cx| {
            if this.prefs.theme == ThemeId::System {
                let next = this.prefs.theme.resolve(window.appearance());
                this.apply_palette_everywhere(next, cx);
            }
        });

        let pending_events: Arc<parking_lot::Mutex<Vec<StreamEvent>>> =
            Arc::new(parking_lot::Mutex::new(Vec::new()));

        let pending_for_loop = pending_events.clone();
        let sync_task = cx.spawn(async move |this, cx| {
            let mut ticks: u64 = 0;
            loop {
                cx.background_executor()
                    .timer(Duration::from_millis(250))
                    .await;
                ticks = ticks.wrapping_add(1);

                let drained: Vec<StreamEvent> = {
                    let mut q = pending_for_loop.lock();
                    if q.is_empty() {
                        Vec::new()
                    } else {
                        std::mem::take(&mut *q)
                    }
                };

                let has_events = !drained.is_empty();
                let is_periodic = ticks % 12 == 0; // Every 3s guaranteed reconciliation sync
                let is_daemon_heal_tick = ticks % 36 == 0; // Every 9s auto-heal offline hived
                let is_identity_tick = ticks % 60 == 0; // Every 15s bind newly created native session IDs & persist snapshots
                let is_quota_tick = ticks % 720 == 0; // Every 180s background LLM quota refresh

                let keep_going = this.update(cx, |app, cx| {
                    // Fast 250ms interactive Agent CLI turn-state polling & completion notifications
                    // + on-demand 8-frame clockwise spinner animation (0 redraws when idle).
                    if has_pending_notification_clicks() {
                        cx.notify();
                    }
                    app.poll_interactive_agent_turns(cx);
                    if app.has_any_working_agent(cx) {
                        app.spinner_frame = (app.spinner_frame + 1) % 8;
                        cx.notify();
                    }
                    let reg_mtime = std::fs::metadata(pty_host::registry_path(
                        app.daemon.hive_home(),
                    ))
                    .and_then(|m| m.modified())
                    .ok();
                    let reg_changed = reg_mtime != app.last_pty_registry_mtime;
                    if reg_changed {
                        app.sync_shared_ptys_from_host(cx);
                    }
                    let vp_mtime = std::fs::metadata(pty_host::viewports_path(
                        app.daemon.hive_home(),
                    ))
                    .and_then(|m| m.modified())
                    .ok();
                    if vp_mtime != app.last_pty_viewports_mtime {
                        app.last_pty_viewports_mtime = vp_mtime;
                        app.sync_shared_viewports_for_open_tabs(cx);
                    }
                    if has_events {
                        app.handle_stream_events(drained, cx);
                    }
                    if is_periodic {
                        if !app.daemon_online && is_daemon_heal_tick {
                            app.refresh_all(cx);
                        } else {
                            app.refresh_active_data(false, cx);
                        }
                        if !reg_changed {
                            app.sync_shared_ptys_from_host(cx);
                        }
                        app.sweep_idle_terminals(cx);
                        if app.resource_popover_open
                            || app.ports_popover_open
                            || is_daemon_heal_tick
                        {
                            app.refresh_resource_and_ports_async(cx);
                        }
                    }
                    if is_identity_tick {
                        app.persist_live_tab_snapshots(cx);
                        if app.has_unbound_live_agent_tabs(cx) {
                            app.refresh_agent_history_async(cx);
                        }
                    }
                    if is_quota_tick {
                        app.refresh_llm_quotas_async(cx);
                    }
                });
                if keep_going.is_err() {
                    break;
                }
            }
        });

        let left_width = prefs.left_width;
        let right_width = prefs.right_width;
        let right_collapsed = prefs.right_collapsed;

        let initial_collapsed_projects: HashSet<String> =
            prefs.collapsed_projects.iter().cloned().collect();
        let initial_collapsed_sessions: HashSet<String> =
            prefs.collapsed_sessions.iter().cloned().collect();
        let mut app = Self {
            daemon,
            prefs,
            palette,
            focus_handle,
            left_width,
            right_width,
            left_collapsed: false,
            right_collapsed,
            dragging_splitter: None,
            quick_commands_open: false,
            nav_rail: NavRailMode::Workspace,
            settings_open: false,
            settings_category: SettingsCategory::Appearance,
            settings_search_input,
            sidebar_search_input,
            new_tab_search_input,
            new_tab_menu_open: false,
            new_tab_target_secondary: false,
            project_add_menu_open: false,
            project_group_add_menu_id: None,
            sidebar_drag: None,
            sidebar_drag_seq: 0,
            sidebar_row_bounds: Rc::new(RefCell::new(Vec::new())),
            tab_drag: None,
            tab_drag_seq: 0,
            tab_hitboxes: Rc::new(RefCell::new(Vec::new())),
            show_hidden_projects: false,
            context_menu: None,
            terminal_link_popover: None,
            terminal_attachments: HashMap::new(),
            attachments_popover_tab: None,
            hovered_attachment_card: None,
            attachment_hover_seq: 0,
            attachment_thumb_cache: RefCell::new(HashMap::new()),
            creating_projects: HashMap::new(),
            resource_snapshot: ResourceAndPortSnapshot::default(),
            resource_popover_open: false,
            resource_popover_tab: ResourcePopoverTab::Resources,
            resource_collapsed_nodes: HashSet::new(),
            resource_hive_self_expanded: false,
            ports_popover_open: false,
            ports_show_external: false,
            daemon_online: false,
            sessions: Vec::new(),
            collapsed_projects: initial_collapsed_projects,
            collapsed_sessions: initial_collapsed_sessions,
            collapsed_abnormal_groups: HashSet::new(),
            expanded_retired_groups: HashSet::new(),
            active_session_id: initial_session.unwrap_or_default(),
            active_member_name: initial_member.unwrap_or_default(),
            selected_project_root: String::new(),
            left_focus_is_project: false,
            active_sub_repo_dir: None,
            plan_focused: false,
            session_status: None,
            cached_session_members: HashMap::new(),
            session_resumed_native_ids: HashMap::new(),
            board_posts: Vec::new(),
            turn_events: Vec::new(),
            git_context: GitContext::default(),
            source_git_context: None,
            git_refresh_seq: 0,
            git_remote_busy: None,
            commits_collapsed: false,
            source_commits_collapsed: false,
            sc_split_container_bounds: Rc::new(RefCell::new(None)),
            sc_repo_collapsed: HashMap::new(),
            sc_repo_commits_open: HashSet::new(),
            repo_commit_inputs: HashMap::new(),
            fs_entries: Vec::new(),
            fs_search_entries: Vec::new(),
            fs_root_dir: String::new(),
            expanded_dirs: HashSet::new(),
            explorer_search_open: false,
            plan_card_collapsed: false,
            show_hidden_files: false,
            file_filter_input,
            commit_msg_input,
            source_commit_msg_input,
            pending_discard_path: None,
            listening_ports: Vec::new(),
            activity_filter: ActivityCategory::All,
            activity_show_read: true,
            activity_search_input,
            activity_items: Vec::new(),
            read_activity_ids: HashSet::new(),
            dismissed_activity_ids: HashSet::new(),
            last_member_states: HashMap::new(),
            last_pty_alive: HashMap::new(),
            last_notified_post_seq: HashMap::new(),
            member_states_seeded: false,
            window_is_active: true,
            spinner_frame: 0,
            last_seen_pty_phase: HashMap::new(),
            last_seen_pty_turn_seq: HashMap::new(),
            last_seen_pty_attention_seq: HashMap::new(),
            last_turn_notified_member_ts: HashMap::new(),
            last_os_notification_ts: HashMap::new(),
            unread_tab_ids: HashSet::new(),
            unread_members: HashSet::new(),
            shared_live_ptys: HashMap::new(),
            last_pty_registry_mtime: None,
            last_pty_viewports_mtime: None,
            agent_history: Vec::new(),
            agent_history_loading: false,
            history_scope: HistoryScope::Session,
            history_selected_drivers: BTreeSet::new(),
            history_starred_only: false,
            history_hide_empty: false,
            history_filter_dropdown_open: false,
            expanded_history_key: None,
            history_detail_cache: HashMap::new(),
            history_group_by: HistoryGroupBy::Time,
            history_search_input,
            llm_quota: LlmQuotaSnapshot::default(),
            quota_popover_open: false,
            expanded_agent_setting: None,
            show_uninstalled_agents: false,
            right_tab: RightInspectorTab::Explorer,
            post_type: "HUMAN_STEER".to_string(),
            post_silent: false,
            post_mentions_input,
            post_lock_input,
            post_title_input,
            post_body_input,
            post_ask_input,
            post_options_input,
            plan_title_input,
            plan_line_input,
            answering_decision_seqs: HashSet::new(),
            board_memory_drawer_open: false,
            board_triggers_drawer_open: false,
            board_plan_editing: false,
            board_dag_expanded: false,
            board_composer_advanced: false,
            board_expanded_posts: HashSet::new(),
            board_collapsed_posts: HashSet::new(),
            board_md_cache: RefCell::new(HashMap::new()),
            memory_doc: None,
            atlas_doc: None,
            role_souls: Vec::new(),
            memory_append_input,
            session_triggers: Vec::new(),
            trigger_kind: "condition".to_string(),
            trigger_expr_input,
            trigger_wake_member: "coord".to_string(),
            trigger_prompt_input,
            selected_lock_repo: String::new(),
            plan_add_thread_open: false,
            plan_thread_id_input,
            plan_thread_name_input,
            plan_thread_owner_input,
            plan_thread_deps_input,
            plan_thread_deliverable_input,
            diff_comments: Vec::new(),
            diff_comment_next_id: 1,
            active_diff_comment_anchor: None,
            diff_comment_input,
            diff_review_target: String::new(),
            session_tabs: HashMap::new(),
            pinned_tab_ids: HashSet::new(),
            next_tab_id: 1,
            pending_takeovers: HashSet::new(),
            find_bar_open: false,
            find_query_input,
            find_match_index: 0,
            diff_view_mode: DiffViewMode::Unified,
            last_tab_activity: HashMap::new(),
            hibernated_tabs: HashSet::new(),
            hibernated_snapshots: HashMap::new(),
            highlighted_file_line: None,
            pending_focus_active_pane: false,
            preview_surfaces: HashMap::new(),
            code_scroll_handle: ScrollHandle::new(),
            diff_scroll_handle: ScrollHandle::new(),
            md_scroll_handle: ScrollHandle::new(),
            left_tree_scroll_handle: ScrollHandle::new(),
            pending_locate_sidebar_target: false,
            webview_host: Rc::new(RefCell::new(ChildWebViewHost::default())),
            last_web_bounds: Rc::new(RefCell::new(None)),
            modal: None,
            toast: None,
            pending_auto_launch: None,
            pending_project_target_group_id: None,
            tab_pty_ids: HashMap::new(),
            tab_uids: HashMap::new(),
            global_agent_bindings: Vec::new(),
            available_update: None,
            update_busy: false,
            update_dismissed_tag: None,
            sub_stop: None,
            pending_stream_events: pending_events,
            _sync_task: sync_task,
            _appearance_sub: appearance_sub,
        };

        app.refresh_all(cx);
        app.seed_all_persisted_live_ptys_to_registry();
        app.sync_shared_ptys_from_host(cx);
        app.refresh_llm_quotas_async(cx);
        app.refresh_agent_history_async(cx);
        app.refresh_resource_and_ports_async(cx);
        // Silently prune orphan pasted screenshots older than 7 days in background.
        {
            let hive_home_gc = app.daemon.hive_home().to_path_buf();
            std::thread::spawn(move || {
                let _ = cleanup_pasted_images_cache(
                    &hive_home_gc,
                    Some(Duration::from_secs(7 * 24 * 3600)),
                    &HashSet::new(),
                );
            });
        }
        cx.spawn(async move |this, cx| {
            cx.background_executor().timer(Duration::from_secs(4)).await;
            let _ = this.update(cx, |app, cx| {
                app.trigger_check_for_updates(false, cx);
            });
        })
        .detach();
        ensure_macos_notification_delegate();
        window.focus(&app.focus_handle, cx);
        app
    }

    pub fn set_toast(&mut self, msg: impl Into<String>, is_error: bool, cx: &mut Context<Self>) {
        self.toast = Some((msg.into(), is_error));
        cx.notify();
        cx.spawn(async move |this, cx| {
            cx.background_executor().timer(Duration::from_secs(3)).await;
            let _ = this.update(cx, |app, cx| {
                app.toast = None;
                cx.notify();
            });
        })
        .detach();
    }

    pub fn save_prefs(&mut self) {
        self.prefs.left_width = self.left_width;
        self.prefs.right_width = self.right_width;
        self.prefs.right_collapsed = self.right_collapsed;
        self.prefs.last_session_id = self.active_session_id.clone();
        self.prefs.last_selected_project_root = self.selected_project_root.clone();
        let mut collapsed_sorted: Vec<String> = self.collapsed_projects.iter().cloned().collect();
        collapsed_sorted.sort();
        self.prefs.collapsed_projects = collapsed_sorted;
        let mut collapsed_sess_sorted: Vec<String> =
            self.collapsed_sessions.iter().cloned().collect();
        collapsed_sess_sorted.sort();
        self.prefs.collapsed_sessions = collapsed_sess_sorted;

        // Persist open tab descriptors & focus state per session!
        for (sid, tab_set) in &self.session_tabs {
            let prev_saved = self.prefs.session_tabs.get(sid);
            let (active_member_name, plan_focused) = if *sid == self.active_session_id {
                (self.active_member_name.clone(), self.plan_focused)
            } else {
                let inferred_member = tab_set
                    .tabs
                    .get(tab_set.active_index)
                    .and_then(|t| match &t.kind {
                        TabKind::AgentCli { member_name, .. } => Some(member_name.clone()),
                        _ => None,
                    })
                    .or_else(|| prev_saved.map(|s| s.active_member_name.clone()))
                    .unwrap_or_default();
                let prev_plan = prev_saved.map(|s| s.plan_focused).unwrap_or(false);
                (inferred_member, prev_plan)
            };
            let saved = SavedSessionTabs {
                tabs: tab_set
                    .tabs
                    .iter()
                    .map(|t| {
                        t.to_saved_descriptor(
                            self.tab_pty_ids.get(&t.id).cloned(),
                            self.tab_uids.get(&t.id).cloned(),
                        )
                    })
                    .collect(),
                active_index: tab_set.active_index,
                active_member_name,
                plan_focused,
            };
            self.prefs.session_tabs.insert(sid.clone(), saved);
        }
        self.prefs.save(self.daemon.hive_home());
    }

    pub fn set_theme(&mut self, theme_id: ThemeId, window: &Window, cx: &mut Context<Self>) {
        self.prefs.theme = theme_id;
        let palette = theme_id.resolve(window.appearance());
        self.apply_palette_everywhere(palette, cx);
        self.save_prefs();
        self.set_toast(format!("已切换主题: {}", theme_id.display_name()), false, cx);
    }

    pub fn apply_palette_everywhere(&mut self, palette: ThemePalette, cx: &mut Context<Self>) {
        self.palette = palette;
        // Propagate theme to all reusable TextFields
        for field in [
            &self.file_filter_input,
            &self.history_search_input,
            &self.sidebar_search_input,
            &self.activity_search_input,
            &self.settings_search_input,
            &self.new_tab_search_input,
            &self.commit_msg_input,
            &self.source_commit_msg_input,
            &self.find_query_input,
            &self.post_mentions_input,
            &self.post_lock_input,
            &self.post_title_input,
            &self.post_body_input,
            &self.post_ask_input,
            &self.post_options_input,
            &self.plan_title_input,
            &self.plan_line_input,
            &self.memory_append_input,
            &self.trigger_expr_input,
            &self.trigger_prompt_input,
            &self.plan_thread_id_input,
            &self.plan_thread_name_input,
            &self.plan_thread_owner_input,
            &self.plan_thread_deps_input,
            &self.plan_thread_deliverable_input,
            &self.diff_comment_input,
        ] {
            field.update(cx, |f, cx| {
                f.set_palette(palette);
                cx.notify();
            });
        }
        for field in self.repo_commit_inputs.values() {
            field.update(cx, |f, cx| {
                f.set_palette(palette);
                cx.notify();
            });
        }
        // Hot-sync ALL open terminals (16-color ANSI palette + bg/fg/cursor) AND syntect code/Markdown tabs!
        for tab_set in self.session_tabs.values_mut() {
            for tab in &mut tab_set.tabs {
                match &mut tab.kind {
                    TabKind::AgentCli {
                        terminal: Some(tv), ..
                    }
                    | TabKind::Shell { terminal: tv, .. } => {
                        tv.update(cx, |t, cx| t.set_palette(palette, cx));
                    }
                    TabKind::FilePreview {
                        rel_path,
                        ext,
                        content,
                        editor,
                        ..
                    } => {
                        let syntax_hint = if rel_path.trim().is_empty() {
                            ext.as_str()
                        } else {
                            rel_path.as_str()
                        };
                        rehighlight_preview(content, syntax_hint, &palette);
                        if let Some(ed) = editor {
                            ed.update(cx, |e, cx| e.set_palette(palette, cx));
                        }
                    }
                    TabKind::Web { url_input, .. } => {
                        url_input.update(cx, |f, cx| {
                            f.set_palette(palette);
                            cx.notify();
                        });
                    }
                    _ => {}
                }
            }
        }
        cx.notify();
    }

    /// Computes deduplicated L1 project directories preserving user-defined `pinned_projects`
    /// ordering and per-project `project_session_orders` (canonicalizing macOS `/tmp` -> `/private/tmp`
    /// symlinks so identical directories never appear twice).
    pub fn project_groups(&self) -> Vec<(String, Vec<Session>)> {
        let canonical_key = |raw: &str| -> String {
            let trimmed = raw.trim();
            if trimmed.is_empty() {
                return "(未指定目录)".to_string();
            }
            std::fs::canonicalize(trimmed)
                .map(|p| p.to_string_lossy().to_string())
                .unwrap_or_else(|_| trimmed.to_string())
        };
        let mut ordered_roots: Vec<String> = Vec::new();
        let mut by_root: HashMap<String, Vec<Session>> = HashMap::new();
        for p in &self.prefs.pinned_projects {
            let trimmed = p.trim();
            if !trimmed.is_empty() {
                let key = canonical_key(trimmed);
                if !by_root.contains_key(&key) {
                    ordered_roots.push(key.clone());
                    by_root.insert(key, Vec::new());
                }
            }
        }
        for grp in &self.prefs.project_groups {
            for p in &grp.projects {
                let trimmed = p.trim();
                if !trimmed.is_empty() {
                    let key = canonical_key(trimmed);
                    if !by_root.contains_key(&key) {
                        ordered_roots.push(key.clone());
                        by_root.insert(key, Vec::new());
                    }
                }
            }
        }
        let mut extra_roots: BTreeSet<String> = BTreeSet::new();
        for s in &self.sessions {
            let key = canonical_key(&s.repo_root);
            if !by_root.contains_key(&key) {
                extra_roots.insert(key.clone());
            }
            by_root.entry(key).or_default().push(s.clone());
        }
        for key in extra_roots {
            ordered_roots.push(key);
        }

        ordered_roots
            .into_iter()
            .filter_map(|root| {
                let mut list = by_root.remove(&root)?;
                list.sort_by(|a, b| b.updated_at.cmp(&a.updated_at).then_with(|| a.id.cmp(&b.id)));
                let saved_order = self
                    .prefs
                    .project_session_orders
                    .get(&root)
                    .or_else(|| {
                        self.prefs
                            .project_session_orders
                            .iter()
                            .find(|(k, _)| paths_refer_same_dir(k, &root))
                            .map(|(_, v)| v)
                    });
                if let Some(order) = saved_order {
                    if !order.is_empty() {
                        list.sort_by_key(|s| {
                            order
                                .iter()
                                .position(|id| id == &s.id)
                                .unwrap_or(usize::MAX)
                        });
                    }
                }
                Some((root, list))
            })
            .collect()
    }

    pub fn execute_sidebar_click_action(
        &mut self,
        action: SidebarClickAction,
        cx: &mut Context<Self>,
    ) {
        match action {
            SidebarClickAction::ToggleProjectGroup { group_id } => {
                self.toggle_project_group_collapsed(&group_id, cx);
            }
            SidebarClickAction::SelectProject { repo_root } => {
                self.select_project_root(repo_root, cx);
            }
            SidebarClickAction::SelectSession { session_id } => {
                self.collapsed_sessions.remove(&session_id);
                if self.active_session_id == session_id {
                    self.left_focus_is_project = false;
                    self.history_scope = crate::agent_history::HistoryScope::Session;
                    self.save_prefs();
                    cx.notify();
                } else {
                    self.select_session(session_id, cx);
                }
            }
        }
    }

    pub fn begin_sidebar_long_press(
        &mut self,
        scope: SidebarReorderScope,
        item_id: String,
        label: String,
        down_pos: Point<Pixels>,
        click_action: SidebarClickAction,
        cx: &mut Context<Self>,
    ) {
        if !self.sidebar_search_input.read(cx).text().trim().is_empty() {
            self.execute_sidebar_click_action(click_action, cx);
            return;
        }
        self.project_add_menu_open = false;
        self.project_group_add_menu_id = None;
        self.sidebar_drag_seq = self.sidebar_drag_seq.wrapping_add(1);
        let token = self.sidebar_drag_seq;
        self.sidebar_drag = Some(SidebarDragState::PendingPress {
            token,
            scope,
            item_id,
            label,
            down_pos,
            latest_pos: down_pos,
            click_action,
        });
        cx.spawn(async move |this, cx| {
            cx.background_executor()
                .timer(Duration::from_millis(220))
                .await;
            let _ = this.update(cx, |app, cx| {
                let promoted = match &app.sidebar_drag {
                    Some(SidebarDragState::PendingPress {
                        token: t,
                        scope,
                        item_id,
                        label,
                        latest_pos,
                        ..
                    }) if *t == token => {
                        let drop_target = {
                            let hitboxes = app.sidebar_row_bounds.borrow();
                            compute_sidebar_drop_target_from_hitboxes(
                                &hitboxes,
                                scope,
                                item_id,
                                *latest_pos,
                            )
                        };
                        Some(SidebarDragState::ActiveDrag {
                            scope: scope.clone(),
                            item_id: item_id.clone(),
                            label: label.clone(),
                            cursor_pos: *latest_pos,
                            drop_target,
                        })
                    }
                    _ => None,
                };
                if let Some(active) = promoted {
                    app.sidebar_drag = Some(active);
                    cx.notify();
                }
            });
        })
        .detach();
    }

    pub fn begin_tab_drag_press(
        &mut self,
        tab_id: u64,
        source_is_secondary: bool,
        title: String,
        down_pos: Point<Pixels>,
        cx: &mut Context<Self>,
    ) {
        self.sidebar_drag = None;
        self.context_menu = None;
        self.new_tab_menu_open = false;
        self.tab_drag_seq = self.tab_drag_seq.wrapping_add(1);
        let token = self.tab_drag_seq;
        self.tab_drag = Some(TabDragState::PendingPress {
            token,
            tab_id,
            source_is_secondary,
            title,
            down_pos,
            latest_pos: down_pos,
        });
        cx.spawn(async move |this, cx| {
            cx.background_executor()
                .timer(Duration::from_millis(180))
                .await;
            let _ = this.update(cx, |app, cx| {
                let promoted = match &app.tab_drag {
                    Some(TabDragState::PendingPress {
                        token: t,
                        tab_id,
                        source_is_secondary,
                        title,
                        latest_pos,
                        ..
                    }) if *t == token => {
                        let drop_target = {
                            let hitboxes = app.tab_hitboxes.borrow();
                            compute_tab_drop_target_from_hitboxes(
                                &hitboxes,
                                *tab_id,
                                *source_is_secondary,
                                *latest_pos,
                            )
                        };
                        Some(TabDragState::ActiveDrag {
                            tab_id: *tab_id,
                            source_is_secondary: *source_is_secondary,
                            title: title.clone(),
                            cursor_pos: *latest_pos,
                            drop_target,
                        })
                    }
                    _ => None,
                };
                if let Some(active) = promoted {
                    app.tab_drag = Some(active);
                    cx.notify();
                }
            });
        })
        .detach();
    }

    pub fn apply_tab_reorder(
        &mut self,
        dragged_tab_id: u64,
        target: TabDropTarget,
        cx: &mut Context<Self>,
    ) {
        let key = self.active_tab_key();
        let changed = self
            .session_tabs
            .get_mut(&key)
            .map(|set| reorder_session_tab_in_set(set, dragged_tab_id, target))
            .unwrap_or(false);
        if changed {
            self.persist_live_tab_snapshots(cx);
            self.save_prefs();
        }
        cx.notify();
    }

    pub fn apply_sidebar_reorder(
        &mut self,
        scope: &SidebarReorderScope,
        dragged_id: &str,
        target_id: &str,
        edge: DropEdge,
        cx: &mut Context<Self>,
    ) {
        let changed = match scope {
            SidebarReorderScope::ProjectGroups => reorder_items_by_edge(
                &mut self.prefs.project_groups,
                dragged_id,
                target_id,
                edge,
                |g, id| g.id == id,
            ),
            SidebarReorderScope::ProjectsInGroup { group_id } => {
                if let Some(grp) = self
                    .prefs
                    .project_groups
                    .iter_mut()
                    .find(|g| &g.id == group_id)
                {
                    reorder_items_by_edge(
                        &mut grp.projects,
                        dragged_id,
                        target_id,
                        edge,
                        |p, id| paths_refer_same_dir(p, id),
                    )
                } else {
                    false
                }
            }
            SidebarReorderScope::UngroupedProjects => {
                // Materialize all current project roots into `pinned_projects` first so
                // reordering also covers session-discovered projects.
                let current_roots: Vec<String> = self
                    .project_groups()
                    .into_iter()
                    .map(|(root, _)| root)
                    .collect();
                for root in current_roots {
                    if !self
                        .prefs
                        .pinned_projects
                        .iter()
                        .any(|p| paths_refer_same_dir(p, &root))
                    {
                        self.prefs.pinned_projects.push(root);
                    }
                }
                reorder_items_by_edge(
                    &mut self.prefs.pinned_projects,
                    dragged_id,
                    target_id,
                    edge,
                    |p, id| paths_refer_same_dir(p, id),
                )
            }
            SidebarReorderScope::SessionsInProject { project_root } => {
                let canon_root = std::fs::canonicalize(project_root)
                    .map(|p| p.to_string_lossy().to_string())
                    .unwrap_or_else(|_| project_root.clone());
                let mut session_ids: Vec<String> = self
                    .project_groups()
                    .into_iter()
                    .find(|(r, _)| paths_refer_same_dir(r, &canon_root))
                    .map(|(_, list)| list.into_iter().map(|s| s.id).collect())
                    .unwrap_or_default();
                let moved = reorder_items_by_edge(
                    &mut session_ids,
                    dragged_id,
                    target_id,
                    edge,
                    |sid, id| sid == id,
                );
                if moved {
                    let old_keys: Vec<String> = self
                        .prefs
                        .project_session_orders
                        .keys()
                        .filter(|k| paths_refer_same_dir(k, &canon_root))
                        .cloned()
                        .collect();
                    for k in old_keys {
                        self.prefs.project_session_orders.remove(&k);
                    }
                    self.prefs
                        .project_session_orders
                        .insert(canon_root, session_ids);
                }
                moved
            }
        };
        if changed {
            self.save_prefs();
            cx.notify();
        }
    }

    pub fn active_session(&self) -> Option<&Session> {
        self.session_status
            .as_ref()
            .map(|s| &s.session)
            .or_else(|| self.sessions.iter().find(|s| s.id == self.active_session_id))
    }

    pub fn active_member(&self) -> Option<&Member> {
        let st = self.session_status.as_ref()?;
        st.members
            .iter()
            .find(|m| m.name == self.active_member_name)
            .or_else(|| st.members.first())
    }

    pub fn project_display_name(&self, repo_root: &str) -> String {
        if let Some(alias) = self.prefs.project_aliases.get(repo_root) {
            let trimmed = alias.trim();
            if !trimmed.is_empty() {
                return trimmed.to_string();
            }
        }
        Path::new(repo_root)
            .file_name()
            .map(|s| s.to_string_lossy().to_string())
            .filter(|s| !s.is_empty())
            .unwrap_or_else(|| repo_root.to_string())
    }

    pub fn current_work_dir(&self) -> String {
        if let Some(sub) = &self.active_sub_repo_dir {
            if !sub.trim().is_empty() && Path::new(sub).is_dir() {
                return sub.clone();
            }
        }
        if let Some(st) = &self.session_status {
            if let Some(m) = st.members.iter().find(|m| m.name == self.active_member_name) {
                return m.effective_work_dir(&st.session.repo_root);
            }
            if !st.session.repo_root.is_empty() {
                return st.session.repo_root.clone();
            }
        }
        if !self.selected_project_root.trim().is_empty() {
            return self.selected_project_root.clone();
        }
        if let Some(first_proj) = self.prefs.pinned_projects.first() {
            return first_proj.clone();
        }
        std::env::current_dir()
            .map(|p| p.to_string_lossy().to_string())
            .unwrap_or_else(|_| "/tmp".to_string())
    }

    #[allow(dead_code)]
    pub fn select_active_sub_repo(&mut self, dir: Option<String>, cx: &mut Context<Self>) {
        self.active_sub_repo_dir = dir;
        self.refresh_git_context_now(cx);
        cx.notify();
    }

    pub fn refresh_all(&mut self, cx: &mut Context<Self>) {
        self.daemon_online = self.daemon.ensure_running();
        if let Ok(list) = self.daemon.list_sessions() {
            self.sessions = list;
        }
        if let Ok(bindings) = self.daemon.list_agent_session_bindings("", "") {
            self.global_agent_bindings = bindings;
        }
        self.sync_background_session_member_completions();
        // Pick active session if empty or deleted.
        let active_exists = self
            .sessions
            .iter()
            .any(|s| s.id == self.active_session_id);
        if !active_exists {
            let prev_sid = self.active_session_id.clone();
            if !self.prefs.last_session_id.is_empty()
                && self
                    .sessions
                    .iter()
                    .any(|s| s.id == self.prefs.last_session_id)
            {
                self.active_session_id = self.prefs.last_session_id.clone();
            } else if let Some(first) = self.sessions.first() {
                self.active_session_id = first.id.clone();
            } else {
                self.active_session_id.clear();
            }
            if self.active_session_id != prev_sid {
                self.clear_session_scoped_review_state(cx);
            }
        }
        self.restart_subscription();
        self.refresh_active_data(true, cx);
        if self.selected_project_root.is_empty() {
            if let Some(s) = self.active_session() {
                self.selected_project_root = s.repo_root.clone();
            } else if !self.prefs.last_selected_project_root.is_empty() {
                self.selected_project_root = self.prefs.last_selected_project_root.clone();
            } else if let Some(first_p) = self.prefs.pinned_projects.first() {
                self.selected_project_root = first_p.clone();
            }
        }
    }

    pub fn restart_subscription(&mut self) {
        if let Some(prev) = self.sub_stop.take() {
            prev.store(true, Ordering::Release);
        }
        if self.active_session_id.is_empty() {
            return;
        }
        let stop = Arc::new(AtomicBool::new(false));
        let queue = self.pending_stream_events.clone();
        self.daemon
            .spawn_subscribe_loop(self.active_session_id.clone(), stop.clone(), move |ev| {
                queue.lock().push(ev);
            });
        self.sub_stop = Some(stop);
    }

    pub fn handle_stream_events(&mut self, events: Vec<StreamEvent>, cx: &mut Context<Self>) {
        let mut need_status = false;
        let mut need_board = false;
        let mut need_turns = false;

        for ev in events {
            match ev.kind.as_str() {
                "resync" | "session" | "lock" | "member" | "plan" => {
                    need_status = true;
                }
                "post" => {
                    need_status = true;
                    need_board = true;
                }
                "turn_event" => {
                    need_turns = true;
                }
                _ => {
                    need_status = true;
                }
            }
        }

        if need_status {
            self.refresh_active_data(false, cx);
        } else {
            if need_board && !self.active_session_id.is_empty() {
                if let Ok(posts) = self.daemon.read_board(&self.active_session_id, 200) {
                    self.board_posts = posts;
                }
            }
            if need_turns && !self.active_session_id.is_empty() {
                if let Ok(evs) =
                    self.daemon
                        .turn_events(&self.active_session_id, &self.active_member_name, 120)
                {
                    self.turn_events = evs;
                }
            }
            cx.notify();
        }
    }

    pub fn refresh_active_data(&mut self, sync_plan_inputs: bool, cx: &mut Context<Self>) {
        self.daemon_online = self.daemon.ping();
        if let Ok(list) = self.daemon.list_sessions() {
            self.sessions = list;
        }
        self.sync_background_session_member_completions();
        if self.active_session_id.is_empty() {
            self.session_status = None;
            self.board_posts.clear();
            self.turn_events.clear();
            self.session_triggers.clear();
            self.memory_doc = None;
            self.atlas_doc = None;
            self.role_souls.clear();
            self.selected_lock_repo.clear();
            self.refresh_git_context_now(cx);
            return;
        }

        if let Ok(mut st) = self.daemon.session_status(&self.active_session_id) {
            sort_members_for_display(&mut st.members);
            let member_exists = st
                .members
                .iter()
                .any(|m| m.name == self.active_member_name);
            if !member_exists {
                self.active_member_name = st
                    .members
                    .first()
                    .map(|m| m.name.clone())
                    .unwrap_or_default();
            }
            if sync_plan_inputs {
                let plan = st.session.parsed_plan();
                self.plan_title_input
                    .update(cx, |f, cx| f.set_text(plan.goal_title, cx));
                self.plan_line_input
                    .update(cx, |f, cx| f.set_text(plan.goal_line, cx));
            }
            self.cached_session_members
                .insert(st.session.id.clone(), st.members.clone());
            self.session_status = Some(st);
            self.ensure_session_tabs_restored(cx);
        }

        if let Ok(posts) = self.daemon.read_board(&self.active_session_id, 200) {
            self.board_posts = posts;
        }
        if let Ok(evs) = self
            .daemon
            .turn_events(&self.active_session_id, &self.active_member_name, 120)
        {
            self.turn_events = evs;
        }
        if let Ok(trigs) = self.daemon.list_triggers(&self.active_session_id) {
            self.session_triggers = trigs;
        }
        if self.board_memory_drawer_open {
            self.refresh_memory_and_souls_quiet();
        }

        self.reconcile_activity_and_notifications(cx);
        self.refresh_git_context_now(cx);
    }

    /// Keeps non-active Hive Sessions' member rosters up to date and detects background member
    /// completions (`working/running -> waiting/idle/done`) or abnormal transitions so macOS
    /// notifications fire even when the user is viewing a different session or tab.
    fn sync_background_session_member_completions(&mut self) {
        let target_sids: Vec<String> = self
            .sessions
            .iter()
            .filter(|s| {
                if s.id == self.active_session_id {
                    return false;
                }
                if !self.cached_session_members.contains_key(&s.id) || s.working_count > 0 {
                    return true;
                }
                self.last_member_states.iter().any(|((sid, _), st)| {
                    sid == &s.id && matches!(st.as_str(), "working" | "running")
                })
            })
            .map(|s| s.id.clone())
            .collect();

        if target_sids.is_empty() {
            return;
        }

        let now_ts = chrono::Utc::now().timestamp();
        let mut added_any = false;

        for sid in target_sids {
            let Ok(mut st) = self.daemon.session_status(&sid) else {
                continue;
            };
            sort_members_for_display(&mut st.members);
            let sname = if st.session.name.trim().is_empty() {
                sid.clone()
            } else {
                st.session.name.clone()
            };
            let project_name = self.project_display_name(&st.session.repo_root);

            for m in &st.members {
                let key = (sid.clone(), m.name.clone());
                let new_state = m.state.trim().to_ascii_lowercase();
                let Some(prev_state) = self.last_member_states.insert(key.clone(), new_state.clone())
                else {
                    // Initial seed for this background member: record state without false alerts.
                    continue;
                };

                let was_working = matches!(prev_state.as_str(), "working" | "running");
                let is_completed = matches!(new_state.as_str(), "waiting" | "idle" | "done");
                if was_working && is_completed {
                    if let Some(&prev_ts) = self.last_turn_notified_member_ts.get(&key) {
                        if now_ts.saturating_sub(prev_ts) <= 3 {
                            continue;
                        }
                    }
                    self.last_turn_notified_member_ts.insert(key.clone(), now_ts);
                    self.unread_members.insert(key);
                    let summary = "后台会话已完成当前轮次，点击打开查看结果".to_string();
                    let item_id = format!("done:{sid}:{}:{now_ts}", m.name);
                    if !self.dismissed_activity_ids.contains(&item_id) {
                        let unread = !self.read_activity_ids.contains(&item_id);
                        self.activity_items.insert(
                            0,
                            ActivityItem {
                                id: item_id,
                                category: ActivityCategory::SessionCompleted,
                                session_id: sid.clone(),
                                session_name: sname.clone(),
                                project_name: project_name.clone(),
                                member_name: m.name.clone(),
                                driver: m.driver.clone(),
                                status_badge: "会话完成".to_string(),
                                title: format!("@{} 完成了一轮会话", m.name),
                                summary: summary.clone(),
                                timestamp: now_ts,
                                unread,
                            },
                        );
                        if self.activity_items.len() > 120 {
                            self.activity_items.truncate(120);
                        }
                        added_any = true;
                    }
                    if self.should_deliver_os_agent_notification(
                        &sid,
                        None,
                        Some(&m.name),
                        false,
                        now_ts,
                        None,
                    ) {
                        let agent_label = self.resolve_member_agent_session_label(&sid, &m.name);
                        let notif_title = format_agent_notification_title(
                            &project_name,
                            &sname,
                            &agent_label,
                            "已完成",
                        );
                        send_macos_notification(
                            &notif_title,
                            "",
                            &summary,
                            self.prefs.enable_notification_sound,
                            Some(NotificationRoute {
                                session_id: sid.clone(),
                                member_name: Some(m.name.clone()),
                                ..Default::default()
                            }),
                        );
                    }
                } else if m.is_abnormal()
                    && !matches!(
                        prev_state.as_str(),
                        "failed" | "error" | "blocked" | "needs_human"
                    )
                {
                    self.last_turn_notified_member_ts.insert(key.clone(), now_ts);
                    self.unread_members.insert(key);
                    let reason = if m.state_reason.trim().is_empty() {
                        m.state.clone()
                    } else {
                        m.state_reason.clone()
                    };
                    let item_id = format!("abn:{sid}:{}:{}:{now_ts}", m.name, m.state);
                    if !self.dismissed_activity_ids.contains(&item_id) {
                        let unread = !self.read_activity_ids.contains(&item_id);
                        self.activity_items.insert(
                            0,
                            ActivityItem {
                                id: item_id,
                                category: ActivityCategory::NeedsAttention,
                                session_id: sid.clone(),
                                session_name: sname.clone(),
                                project_name: project_name.clone(),
                                member_name: m.name.clone(),
                                driver: m.driver.clone(),
                                status_badge: "待处理".to_string(),
                                title: format!("@{} 进入异常态 ({})", m.name, m.state),
                                summary: reason.clone(),
                                timestamp: now_ts,
                                unread,
                            },
                        );
                        if self.activity_items.len() > 120 {
                            self.activity_items.truncate(120);
                        }
                        added_any = true;
                    }
                    if self.should_deliver_os_agent_notification(
                        &sid,
                        None,
                        Some(&m.name),
                        true,
                        now_ts,
                        None,
                    ) {
                        let agent_label = self.resolve_member_agent_session_label(&sid, &m.name);
                        let notif_title = format_agent_notification_title(
                            &project_name,
                            &sname,
                            &agent_label,
                            "待处理",
                        );
                        send_macos_notification(
                            &notif_title,
                            "",
                            &reason,
                            self.prefs.enable_notification_sound,
                            Some(NotificationRoute {
                                session_id: sid.clone(),
                                member_name: Some(m.name.clone()),
                                ..Default::default()
                            }),
                        );
                    }
                }
            }

            self.cached_session_members.insert(sid, st.members);
        }

        if added_any {
            self.activity_items
                .sort_by(|a, b| b.timestamp.cmp(&a.timestamp));
        }
    }

    /// Reconciles member state transitions, local interactive PTY completions, and new board posts
    /// into structured categorized Activity & Notification items, firing macOS native notifications
    /// when an agent finishes a turn or requires human attention.
    pub fn reconcile_activity_and_notifications(&mut self, cx: &mut Context<Self>) {
        let now_ts = chrono::Utc::now().timestamp();
        let Some(st) = self.session_status.clone() else {
            return;
        };
        let sid = st.session.id.clone();
        let sname = if st.session.name.trim().is_empty() {
            sid.clone()
        } else {
            st.session.name.clone()
        };
        let project_name = Path::new(&st.session.repo_root)
            .file_name()
            .map(|s| s.to_string_lossy().to_string())
            .filter(|s| !s.is_empty())
            .unwrap_or_else(|| st.session.repo_root.clone());

        let member_driver = |name: &str| -> String {
            st.members
                .iter()
                .find(|m| m.name == name)
                .map(|m| m.driver.clone())
                .unwrap_or_default()
        };

        let push_unique = |items: &mut Vec<ActivityItem>, dismissed: &HashSet<String>, read_ids: &HashSet<String>, mut item: ActivityItem| {
            if dismissed.contains(&item.id) {
                return;
            }
            if read_ids.contains(&item.id) {
                item.unread = false;
            }
            if let Some(existing) = items.iter_mut().find(|x| x.id == item.id) {
                existing.summary = item.summary;
                existing.status_badge = item.status_badge;
                existing.timestamp = item.timestamp.max(existing.timestamp);
                return;
            }
            items.insert(0, item);
            if items.len() > 120 {
                items.truncate(120);
            }
        };

        if !self.member_states_seeded {
            for m in &st.members {
                let norm = m.state.trim().to_ascii_lowercase();
                self.last_member_states
                    .insert((sid.clone(), m.name.clone()), norm);
                if m.is_abnormal() {
                    let reason = if m.state_reason.trim().is_empty() {
                        m.state.clone()
                    } else {
                        m.state_reason.clone()
                    };
                    let item = ActivityItem {
                        id: format!("abn:{sid}:{}:{}", m.name, m.state),
                        category: ActivityCategory::NeedsAttention,
                        session_id: sid.clone(),
                        session_name: sname.clone(),
                        project_name: project_name.clone(),
                        member_name: m.name.clone(),
                        driver: m.driver.clone(),
                        status_badge: "待处理".to_string(),
                        title: format!("@{} 需要人工关注 ({})", m.name, m.state),
                        summary: reason,
                        timestamp: m.last_heartbeat_at.max(m.created_at).max(now_ts),
                        unread: true,
                    };
                    push_unique(
                        &mut self.activity_items,
                        &self.dismissed_activity_ids,
                        &self.read_activity_ids,
                        item,
                    );
                }
            }
            for post in self.board_posts.iter().rev().take(24) {
                if post.author.eq_ignore_ascii_case("human") {
                    continue;
                }
                let cat = classify_board_post_category(&post.post_type);
                let title = if !post.title.trim().is_empty() {
                    post.title.trim().to_string()
                } else {
                    post.body.lines().next().unwrap_or("").trim().to_string()
                };
                let summary = post
                    .body
                    .lines()
                    .take(2)
                    .collect::<Vec<_>>()
                    .join(" ")
                    .trim()
                    .to_string();
                let item = ActivityItem {
                    id: format!("post:{sid}:{}", post.seq),
                    category: cat,
                    session_id: sid.clone(),
                    session_name: sname.clone(),
                    project_name: project_name.clone(),
                    member_name: post.author.clone(),
                    driver: member_driver(&post.author),
                    status_badge: match cat {
                        ActivityCategory::NeedsAttention => "待处理",
                        ActivityCategory::SessionCompleted => "会话完成",
                        _ => "协作动态",
                    }
                    .to_string(),
                    title: if title.is_empty() {
                        format!("#{} @{} 更新了动态", post.seq, post.author)
                    } else {
                        title
                    },
                    summary,
                    timestamp: post.created_at,
                    unread: false,
                };
                push_unique(
                    &mut self.activity_items,
                    &self.dismissed_activity_ids,
                    &self.read_activity_ids,
                    item,
                );
            }
            let max_seq = self
                .board_posts
                .iter()
                .map(|p| p.seq)
                .max()
                .unwrap_or(st.session.latest_seq);
            self.last_notified_post_seq.insert(sid.clone(), max_seq);

            // Seed current PTY alive states
            for (tab_sid, set) in &self.session_tabs {
                for tab in &set.tabs {
                    if let TabKind::AgentCli {
                        member_name,
                        terminal: Some(tv),
                        ..
                    } = &tab.kind
                    {
                        self.last_pty_alive.insert(
                            (tab_sid.clone(), member_name.clone()),
                            tv.read(cx).session().is_alive(),
                        );
                    }
                }
            }
            self.activity_items
                .sort_by(|a, b| b.timestamp.cmp(&a.timestamp));
            self.member_states_seeded = true;
            return;
        }

        let mut notified_members_this_tick: HashSet<String> = HashSet::new();

        // 1. Detect daemon member state transitions (working -> waiting/idle/done OR -> abnormal)
        for m in &st.members {
            let key = (sid.clone(), m.name.clone());
            let new_state = m.state.trim().to_ascii_lowercase();
            let prev_state = self
                .last_member_states
                .insert(key, new_state.clone())
                .unwrap_or_default();

            let was_working = matches!(prev_state.as_str(), "working" | "running");
            let is_completed = matches!(new_state.as_str(), "waiting" | "idle" | "done");
            if was_working && is_completed {
                let latest_post_summary = self
                    .board_posts
                    .iter()
                    .rev()
                    .find(|p| p.author == m.name)
                    .map(|p| {
                        if !p.title.trim().is_empty() {
                            p.title.trim().to_string()
                        } else {
                            p.body.lines().next().unwrap_or("").trim().to_string()
                        }
                    })
                    .filter(|s| !s.is_empty());
                let latest_turn_summary = self
                    .turn_events
                    .iter()
                    .rev()
                    .find(|e| e.member_name == m.name && !e.summary.trim().is_empty())
                    .map(|e| e.summary.trim().to_string());
                let summary = latest_post_summary
                    .or(latest_turn_summary)
                    .unwrap_or_else(|| "已完成当前会话轮次，点击打开原生会话查看结果".to_string());
                let item = ActivityItem {
                    id: format!("done:{sid}:{}:{now_ts}", m.name),
                    category: ActivityCategory::SessionCompleted,
                    session_id: sid.clone(),
                    session_name: sname.clone(),
                    project_name: project_name.clone(),
                    member_name: m.name.clone(),
                    driver: m.driver.clone(),
                    status_badge: "会话完成".to_string(),
                    title: format!("@{} 完成了一轮会话", m.name),
                    summary: summary.clone(),
                    timestamp: now_ts,
                    unread: true,
                };
                push_unique(
                    &mut self.activity_items,
                    &self.dismissed_activity_ids,
                    &self.read_activity_ids,
                    item,
                );
                notified_members_this_tick.insert(m.name.clone());
                self.last_turn_notified_member_ts
                    .insert((sid.clone(), m.name.clone()), now_ts);
                let is_viewing = self.window_is_active
                    && !self.settings_open
                    && self.active_session_id == sid
                    && !self.plan_focused
                    && self.active_member_name == m.name;
                if !is_viewing {
                    self.unread_members.insert((sid.clone(), m.name.clone()));
                }
                if self.should_deliver_os_agent_notification(
                    &sid,
                    None,
                    Some(&m.name),
                    false,
                    now_ts,
                    Some(cx),
                ) {
                    let agent_label = self.resolve_member_agent_session_label(&sid, &m.name);
                    let notif_title = format_agent_notification_title(
                        &project_name,
                        &sname,
                        &agent_label,
                        "已完成",
                    );
                    send_macos_notification(
                        &notif_title,
                        "",
                        &summary,
                        self.prefs.enable_notification_sound,
                        Some(NotificationRoute {
                            session_id: sid.clone(),
                            member_name: Some(m.name.clone()),
                            ..Default::default()
                        }),
                    );
                }
            } else if m.is_abnormal()
                && !matches!(
                    prev_state.as_str(),
                    "failed" | "error" | "blocked" | "needs_human"
                )
            {
                let reason = if m.state_reason.trim().is_empty() {
                    m.state.clone()
                } else {
                    m.state_reason.clone()
                };
                let item = ActivityItem {
                    id: format!("abn:{sid}:{}:{}:{now_ts}", m.name, m.state),
                    category: ActivityCategory::NeedsAttention,
                    session_id: sid.clone(),
                    session_name: sname.clone(),
                    project_name: project_name.clone(),
                    member_name: m.name.clone(),
                    driver: m.driver.clone(),
                    status_badge: "待处理".to_string(),
                    title: format!("@{} 进入异常态 ({})", m.name, m.state),
                    summary: reason.clone(),
                    timestamp: now_ts,
                    unread: true,
                };
                push_unique(
                    &mut self.activity_items,
                    &self.dismissed_activity_ids,
                    &self.read_activity_ids,
                    item,
                );
                notified_members_this_tick.insert(m.name.clone());
                self.last_turn_notified_member_ts
                    .insert((sid.clone(), m.name.clone()), now_ts);
                let is_viewing = self.window_is_active
                    && !self.settings_open
                    && self.active_session_id == sid
                    && !self.plan_focused
                    && self.active_member_name == m.name;
                if !is_viewing {
                    self.unread_members.insert((sid.clone(), m.name.clone()));
                }
                if self.should_deliver_os_agent_notification(
                    &sid,
                    None,
                    Some(&m.name),
                    true,
                    now_ts,
                    Some(cx),
                ) {
                    let agent_label = self.resolve_member_agent_session_label(&sid, &m.name);
                    let notif_title = format_agent_notification_title(
                        &project_name,
                        &sname,
                        &agent_label,
                        "待处理",
                    );
                    send_macos_notification(
                        &notif_title,
                        "",
                        &reason,
                        self.prefs.enable_notification_sound,
                        Some(NotificationRoute {
                            session_id: sid.clone(),
                            member_name: Some(m.name.clone()),
                            ..Default::default()
                        }),
                    );
                }
            }
        }

        // 2. Detect natural completion of local interactive AgentCli PTY tabs
        let mut exited_pty_notices: Vec<(String, u64, String, String, String, String, String)> =
            Vec::new();
        for (tab_sid, set) in &self.session_tabs {
            for tab in &set.tabs {
                if let TabKind::AgentCli {
                    member_name,
                    terminal: Some(tv),
                    ..
                } = &tab.kind
                {
                    if self.hibernated_tabs.contains(&tab.id) {
                        continue;
                    }
                    let alive = tv.read(cx).session().is_alive();
                    let pkey = (tab_sid.clone(), member_name.clone());
                    let was_alive = self.last_pty_alive.insert(pkey, alive).unwrap_or(alive);
                    if was_alive && !alive && !notified_members_this_tick.contains(member_name) {
                        let (tab_sname, tab_project_name) = self
                            .sessions
                            .iter()
                            .find(|s| &s.id == tab_sid)
                            .map(|s| {
                                let sn = if s.name.trim().is_empty() {
                                    s.id.clone()
                                } else {
                                    s.name.clone()
                                };
                                (sn, self.project_display_name(&s.repo_root))
                            })
                            .unwrap_or_else(|| (sname.clone(), project_name.clone()));
                        let agent_label = if tab.title.trim().is_empty() {
                            format!("@{member_name}")
                        } else {
                            tab.title.trim().to_string()
                        };
                        let summary = "交互式原生 CLI 进程已结束，点击可重新唤醒会话".to_string();
                        let item = ActivityItem {
                            id: format!("pty:{tab_sid}:{member_name}:{now_ts}"),
                            category: ActivityCategory::SessionCompleted,
                            session_id: tab_sid.clone(),
                            session_name: tab_sname.clone(),
                            project_name: tab_project_name.clone(),
                            member_name: member_name.clone(),
                            driver: member_driver(member_name),
                            status_badge: "会话完成".to_string(),
                            title: format!("@{} 原生终端会话已结束", member_name),
                            summary: summary.clone(),
                            timestamp: now_ts,
                            unread: true,
                        };
                        push_unique(
                            &mut self.activity_items,
                            &self.dismissed_activity_ids,
                            &self.read_activity_ids,
                            item,
                        );
                        exited_pty_notices.push((
                            tab_sid.clone(),
                            tab.id,
                            member_name.clone(),
                            tab_project_name,
                            tab_sname,
                            agent_label,
                            summary,
                        ));
                    }
                }
            }
        }
        for (tab_sid, tab_id, member_name, tab_project_name, tab_sname, agent_label, summary) in
            exited_pty_notices
        {
            if self.should_deliver_os_agent_notification(
                &tab_sid,
                Some(tab_id),
                Some(&member_name),
                false,
                now_ts,
                Some(cx),
            ) {
                let notif_title = format_agent_notification_title(
                    &tab_project_name,
                    &tab_sname,
                    &agent_label,
                    "已完成",
                );
                send_macos_notification(
                    &notif_title,
                    "",
                    &summary,
                    self.prefs.enable_notification_sound,
                    Some(NotificationRoute {
                        session_id: tab_sid.clone(),
                        tab_id: Some(tab_id),
                        member_name: Some(member_name.clone()),
                        tab_title: Some(agent_label.clone()),
                        ..Default::default()
                    }),
                );
            }
        }

        // 3. Detect newly arrived board posts for this session
        let prev_seq = self.last_notified_post_seq.get(&sid).copied().unwrap_or(0);
        let mut max_seen = prev_seq;
        let posts_len = self.board_posts.len();
        for idx in 0..posts_len {
            if self.board_posts[idx].seq <= prev_seq {
                continue;
            }
            let post = self.board_posts[idx].clone();
            max_seen = max_seen.max(post.seq);
            if post.author.eq_ignore_ascii_case("human") {
                continue;
            }
            let cat = if !post.silent && post.has_decision_card() && !post.is_decision_answered() {
                ActivityCategory::NeedsAttention
            } else {
                classify_board_post_category(&post.post_type)
            };
            let title = if !post.title.trim().is_empty() {
                post.title.trim().to_string()
            } else if !post.ask.trim().is_empty() {
                post.ask.trim().to_string()
            } else {
                post.body.lines().next().unwrap_or("").trim().to_string()
            };
            let summary = post
                .body
                .lines()
                .take(2)
                .collect::<Vec<_>>()
                .join(" ")
                .trim()
                .to_string();
            let item = ActivityItem {
                id: format!("post:{sid}:{}", post.seq),
                category: cat,
                session_id: sid.clone(),
                session_name: sname.clone(),
                project_name: project_name.clone(),
                member_name: post.author.clone(),
                driver: member_driver(&post.author),
                status_badge: match cat {
                    ActivityCategory::NeedsAttention => "待处理",
                    ActivityCategory::SessionCompleted => "会话完成",
                    _ => "协作动态",
                }
                .to_string(),
                title: if title.is_empty() {
                    format!("#{} @{} 发布了新消息", post.seq, post.author)
                } else {
                    title.clone()
                },
                summary: summary.clone(),
                timestamp: post.created_at.max(now_ts),
                unread: !post.silent,
            };
            push_unique(
                &mut self.activity_items,
                &self.dismissed_activity_ids,
                &self.read_activity_ids,
                item,
            );
            if !post.silent
                && !notified_members_this_tick.contains(&post.author)
                && matches!(
                    cat,
                    ActivityCategory::NeedsAttention | ActivityCategory::SessionCompleted
                )
                && self.should_deliver_os_agent_notification(
                    &sid,
                    None,
                    Some(&post.author),
                    cat == ActivityCategory::NeedsAttention,
                    now_ts,
                    Some(cx),
                )
            {
                let status_suffix = if cat == ActivityCategory::NeedsAttention {
                    "待处理"
                } else {
                    "已完成"
                };
                let agent_label = self.resolve_member_agent_session_label(&sid, &post.author);
                let notif_title = format_agent_notification_title(
                    &project_name,
                    &sname,
                    &agent_label,
                    status_suffix,
                );
                send_macos_notification(
                    &notif_title,
                    "",
                    if summary.is_empty() { &title } else { &summary },
                    self.prefs.enable_notification_sound,
                    Some(NotificationRoute {
                        session_id: sid.clone(),
                        member_name: Some(post.author.clone()),
                        open_board: cat == ActivityCategory::NeedsAttention,
                        ..Default::default()
                    }),
                );
            }
        }
        self.last_notified_post_seq.insert(sid, max_seen);
        self.activity_items
            .sort_by(|a, b| b.timestamp.cmp(&a.timestamp));
    }

    pub fn has_any_working_agent(&self, cx: &Context<Self>) -> bool {
        if let Some(st) = &self.session_status {
            if st.members.iter().any(|m| {
                !m.is_retired()
                    && matches!(
                        m.state.trim().to_ascii_lowercase().as_str(),
                        "working" | "running"
                    )
            }) {
                return true;
            }
        }
        for set in self.session_tabs.values() {
            for tab in &set.tabs {
                if self.hibernated_tabs.contains(&tab.id) {
                    continue;
                }
                let tv_opt = match &tab.kind {
                    TabKind::AgentCli {
                        terminal: Some(tv), ..
                    } => Some(tv),
                    TabKind::Shell {
                        terminal: tv,
                        agent_driver: Some(_),
                        ..
                    } => Some(tv),
                    _ => None,
                };
                if let Some(tv) = tv_opt {
                    let sess = tv.read(cx).session();
                    if sess.is_alive()
                        && sess.poll_agent_turn_snapshot().phase == InteractiveTurnPhase::Working
                    {
                        return true;
                    }
                }
            }
        }
        false
    }

    fn is_tab_currently_visible_in_foreground(&self, session_id: &str, tab_id: u64) -> bool {
        if !self.window_is_active || self.settings_open || self.active_session_id != session_id {
            return false;
        }
        let Some(set) = self.session_tabs.get(session_id) else {
            return false;
        };
        let in_primary = set
            .resolved_primary_index()
            .and_then(|i| set.tabs.get(i))
            .is_some_and(|t| t.id == tab_id);
        let in_secondary = set
            .resolved_split_right_index()
            .and_then(|i| set.tabs.get(i))
            .is_some_and(|t| t.id == tab_id);
        in_primary || in_secondary
    }

    fn is_member_currently_visible_in_foreground(&self, session_id: &str, member_name: &str) -> bool {
        if !self.window_is_active || self.settings_open || self.active_session_id != session_id {
            return false;
        }
        if let Some(set) = self.session_tabs.get(session_id) {
            let visible_matches = |idx_opt: Option<usize>| -> bool {
                idx_opt
                    .and_then(|i| set.tabs.get(i))
                    .is_some_and(|t| {
                        matches!(&t.kind, TabKind::AgentCli { member_name: m, .. } if m == member_name)
                    })
            };
            if visible_matches(set.resolved_primary_index())
                || visible_matches(set.resolved_split_right_index())
            {
                return true;
            }
        }
        !self.plan_focused && self.active_member_name == member_name
    }

    fn is_target_terminal_composing_input(
        &self,
        session_id: &str,
        tab_id: Option<u64>,
        member_name: Option<&str>,
        cx: &Context<Self>,
    ) -> bool {
        let Some(set) = self.session_tabs.get(session_id) else {
            return false;
        };
        for tab in &set.tabs {
            let matched = tab_id.is_some_and(|tid| tab.id == tid)
                || member_name.is_some_and(|mname| {
                    matches!(&tab.kind, TabKind::AgentCli { member_name: m, .. } if m == mname)
                });
            if !matched {
                continue;
            }
            let tv_opt = match &tab.kind {
                TabKind::AgentCli {
                    terminal: Some(tv), ..
                } => Some(tv),
                TabKind::Shell {
                    terminal: tv,
                    agent_driver: Some(_),
                    ..
                } => Some(tv),
                _ => None,
            };
            if let Some(tv) = tv_opt {
                if tv.read(cx).session().is_composing_input() {
                    return true;
                }
            }
        }
        false
    }

    /// Unified Orca-aligned macOS OS notification gate:
    /// 1. Honors global `enable_os_notifications`;
    /// 2. Suppresses desktop banners & sound when `suppress_notifications_when_focused` is enabled
    ///    and the user is actively viewing that exact foreground tab/member (`suppressWhenFocused`);
    /// 3. Suppresses completion notifications while the user is actively composing input in that terminal;
    /// 4. Enforces an 8-second per-target cooldown covering both named members and standalone agent tabs.
    fn should_deliver_os_agent_notification(
        &mut self,
        session_id: &str,
        tab_id: Option<u64>,
        member_name: Option<&str>,
        is_attention: bool,
        now_ts: i64,
        cx: Option<&Context<Self>>,
    ) -> bool {
        if !self.prefs.enable_os_notifications {
            return false;
        }
        if self.prefs.suppress_notifications_when_focused {
            let focused_visible = match (tab_id, member_name) {
                (Some(tid), _) => self.is_tab_currently_visible_in_foreground(session_id, tid),
                (None, Some(mname)) => {
                    self.is_member_currently_visible_in_foreground(session_id, mname)
                }
                (None, None) => false,
            };
            if focused_visible {
                return false;
            }
        }
        if !is_attention {
            if let Some(cx_ref) = cx {
                if self.is_target_terminal_composing_input(session_id, tab_id, member_name, cx_ref)
                {
                    return false;
                }
            }
        }
        let target_key = if let Some(mname) = member_name.filter(|m| !m.trim().is_empty()) {
            format!("member:{mname}")
        } else if let Some(tid) = tab_id {
            format!("tab:{tid}")
        } else {
            "session".to_string()
        };
        let cooldown_key = (session_id.to_string(), target_key, is_attention);
        if let Some(&prev_ts) = self.last_os_notification_ts.get(&cooldown_key) {
            if now_ts.saturating_sub(prev_ts) < 8 {
                return false;
            }
        }
        self.last_os_notification_ts.insert(cooldown_key, now_ts);
        true
    }

    /// Evaluates every live interactive Agent CLI tab (`AgentCli` and mounted standalone Agent tabs)
    /// at 250ms cadence to detect real-time turn completion & approval prompts, update unread/read
    /// status indicators, push Inbox activity entries, and fire macOS native notifications.
    pub fn poll_interactive_agent_turns(&mut self, cx: &mut Context<Self>) {
        struct PendingTurnNotice {
            session_id: String,
            tab_id: u64,
            member_name: Option<String>,
            driver: String,
            label: String,
            is_attention: bool,
            seq: u64,
            summary: String,
        }

        let mut notices: Vec<PendingTurnNotice> = Vec::new();
        let mut updates_turn_seq: Vec<(u64, u64)> = Vec::new();
        let mut updates_attn_seq: Vec<(u64, u64)> = Vec::new();
        let mut updates_phase: Vec<(u64, InteractiveTurnPhase)> = Vec::new();
        let mut any_phase_active = false;
        let mut phase_changed = false;

        for (tab_sid, set) in &self.session_tabs {
            for tab in &set.tabs {
                if self.hibernated_tabs.contains(&tab.id) {
                    continue;
                }
                let (tv, member_name, driver, label) = match &tab.kind {
                    TabKind::AgentCli {
                        member_name,
                        terminal: Some(tv),
                        ..
                    } => {
                        let drv = self
                            .cached_session_members
                            .get(tab_sid)
                            .and_then(|ms| ms.iter().find(|m| &m.name == member_name))
                            .or_else(|| {
                                self.session_status.as_ref().and_then(|st| {
                                    st.members.iter().find(|m| &m.name == member_name)
                                })
                            })
                            .map(|m| m.driver.clone())
                            .unwrap_or_else(|| "agy".to_string());
                        let agent_label = if tab.title.trim().is_empty() {
                            format!("@{member_name}")
                        } else {
                            tab.title.trim().to_string()
                        };
                        (tv, Some(member_name.clone()), drv, agent_label)
                    }
                    TabKind::Shell {
                        terminal: tv,
                        agent_driver: Some(drv),
                        ..
                    } => (tv, None, drv.clone(), tab.title.clone()),
                    _ => continue,
                };

                let sess = tv.read(cx).session().clone();
                if !sess.is_alive() {
                    continue;
                }
                let snap = sess.poll_agent_turn_snapshot();
                if self.last_seen_pty_phase.get(&tab.id).copied() != Some(snap.phase) {
                    phase_changed = true;
                }
                updates_phase.push((tab.id, snap.phase));
                if matches!(
                    snap.phase,
                    InteractiveTurnPhase::Working | InteractiveTurnPhase::WaitingApproval
                ) {
                    any_phase_active = true;
                }

                let prev_done = self
                    .last_seen_pty_turn_seq
                    .get(&tab.id)
                    .copied()
                    .unwrap_or(0);
                if snap.completed_seq > prev_done {
                    updates_turn_seq.push((tab.id, snap.completed_seq));
                    notices.push(PendingTurnNotice {
                        session_id: tab_sid.clone(),
                        tab_id: tab.id,
                        member_name: member_name.clone(),
                        driver: driver.clone(),
                        label: label.clone(),
                        is_attention: false,
                        seq: snap.completed_seq,
                        summary: snap.last_summary.clone(),
                    });
                }

                let prev_attn = self
                    .last_seen_pty_attention_seq
                    .get(&tab.id)
                    .copied()
                    .unwrap_or(0);
                if snap.attention_seq > prev_attn {
                    updates_attn_seq.push((tab.id, snap.attention_seq));
                    notices.push(PendingTurnNotice {
                        session_id: tab_sid.clone(),
                        tab_id: tab.id,
                        member_name,
                        driver,
                        label,
                        is_attention: true,
                        seq: snap.attention_seq,
                        summary: snap.last_summary,
                    });
                }
            }
        }

        for (tid, phase) in updates_phase {
            self.last_seen_pty_phase.insert(tid, phase);
        }
        for (tid, seq) in updates_turn_seq {
            self.last_seen_pty_turn_seq.insert(tid, seq);
        }
        for (tid, seq) in updates_attn_seq {
            self.last_seen_pty_attention_seq.insert(tid, seq);
        }

        if notices.is_empty() {
            if any_phase_active || phase_changed {
                cx.notify();
            }
            return;
        }

        let now_ts = chrono::Utc::now().timestamp();
        for n in notices {
            // Deduplicate against daemon headless completion notifications fired within 3s for same member.
            if let Some(ref mname) = n.member_name {
                let key = (n.session_id.clone(), mname.clone());
                if !n.is_attention {
                    if let Some(&prev_ts) = self.last_turn_notified_member_ts.get(&key) {
                        if now_ts.saturating_sub(prev_ts) <= 3 {
                            continue;
                        }
                    }
                    self.last_turn_notified_member_ts.insert(key, now_ts);
                }
            }

            let is_viewing = self.is_tab_currently_visible_in_foreground(&n.session_id, n.tab_id);
            if !is_viewing {
                self.unread_tab_ids.insert(n.tab_id);
                if let Some(ref mname) = n.member_name {
                    self.unread_members
                        .insert((n.session_id.clone(), mname.clone()));
                }
            }

            let (session_name, project_name) = self
                .sessions
                .iter()
                .find(|s| s.id == n.session_id)
                .map(|s| {
                    let sname = if s.name.trim().is_empty() {
                        s.id.clone()
                    } else {
                        s.name.clone()
                    };
                    let pname = self.project_display_name(&s.repo_root);
                    (sname, pname)
                })
                .unwrap_or_else(|| {
                    let fallback_sess = if n.session_id == "__default__" || n.session_id.is_empty() {
                        if self.git_context.branch.trim().is_empty() {
                            "default".to_string()
                        } else {
                            self.git_context.branch.clone()
                        }
                    } else {
                        n.session_id.clone()
                    };
                    let fallback_proj = if self.selected_project_root.trim().is_empty() {
                        "Hive".to_string()
                    } else {
                        self.project_display_name(&self.selected_project_root)
                    };
                    (fallback_sess, fallback_proj)
                });

            let summary = if n.summary.trim().is_empty() {
                if n.is_attention {
                    "智能体正在等待你的确认或输入".to_string()
                } else {
                    "已完成当前对话轮次，点击查看结果".to_string()
                }
            } else {
                n.summary.clone()
            };

            let item_id = if n.is_attention {
                format!("pty-attn:{}:{}:{}", n.session_id, n.tab_id, n.seq)
            } else {
                format!("pty-turn:{}:{}:{}", n.session_id, n.tab_id, n.seq)
            };
            if !self.dismissed_activity_ids.contains(&item_id) {
                let item = ActivityItem {
                    id: item_id,
                    category: if n.is_attention {
                        ActivityCategory::NeedsAttention
                    } else {
                        ActivityCategory::SessionCompleted
                    },
                    session_id: n.session_id.clone(),
                    session_name: session_name.clone(),
                    project_name: project_name.clone(),
                    member_name: n
                        .member_name
                        .clone()
                        .unwrap_or_else(|| n.label.clone()),
                    driver: n.driver.clone(),
                    status_badge: if n.is_attention {
                        "等待确认".to_string()
                    } else {
                        "回合完成".to_string()
                    },
                    title: if n.is_attention {
                        format!("{} 等待你的确认或输入", n.label)
                    } else {
                        format!("{} 完成了一轮会话", n.label)
                    },
                    summary: summary.clone(),
                    timestamp: now_ts,
                    unread: !is_viewing,
                };
                self.activity_items.insert(0, item);
                if self.activity_items.len() > 120 {
                    self.activity_items.truncate(120);
                }
            }

            if self.should_deliver_os_agent_notification(
                &n.session_id,
                Some(n.tab_id),
                n.member_name.as_deref(),
                n.is_attention,
                now_ts,
                Some(cx),
            ) {
                let status_suffix = if n.is_attention {
                    "等待确认"
                } else {
                    "已完成"
                };
                let notif_title = format_agent_notification_title(
                    &project_name,
                    &session_name,
                    &n.label,
                    status_suffix,
                );
                let project_root = self
                    .sessions
                    .iter()
                    .find(|s| s.id == n.session_id)
                    .map(|s| s.repo_root.clone())
                    .or_else(|| {
                        (!self.selected_project_root.trim().is_empty())
                            .then(|| self.selected_project_root.clone())
                    });
                send_macos_notification(
                    &notif_title,
                    "",
                    &summary,
                    self.prefs.enable_notification_sound,
                    Some(NotificationRoute {
                        session_id: n.session_id.clone(),
                        tab_id: Some(n.tab_id),
                        member_name: n.member_name.clone(),
                        tab_title: Some(n.label.clone()),
                        project_root,
                        open_board: false,
                    }),
                );
            }
        }
        self.activity_items
            .sort_by(|a, b| b.timestamp.cmp(&a.timestamp));
        cx.notify();
    }

    pub fn mark_agent_tab_read(
        &mut self,
        session_id: &str,
        tab_id: Option<u64>,
        member_name: Option<&str>,
    ) -> bool {
        let mut changed = false;
        if let Some(tid) = tab_id {
            if self.unread_tab_ids.remove(&tid) {
                changed = true;
            }
        }
        if let Some(mname) = member_name {
            if self
                .unread_members
                .remove(&(session_id.to_string(), mname.to_string()))
            {
                changed = true;
            }
            if let Some(set) = self.session_tabs.get(session_id) {
                for t in &set.tabs {
                    if matches!(&t.kind, TabKind::AgentCli { member_name: m, .. } if m == mname)
                        && self.unread_tab_ids.remove(&t.id)
                    {
                        changed = true;
                    }
                }
            }
        }
        for item in &mut self.activity_items {
            if item.unread && item.session_id == session_id {
                let matches_member = member_name.is_some_and(|m| item.member_name == m);
                let matches_tab = tab_id.is_some_and(|tid| {
                    item.id.contains(&format!(":{tid}:"))
                });
                if matches_member || matches_tab {
                    item.unread = false;
                    self.read_activity_ids.insert(item.id.clone());
                    changed = true;
                }
            }
        }
        changed
    }

    pub fn notify_visible_terminals_window_active(
        &self,
        window_active: bool,
        cx: &Context<Self>,
    ) {
        let sid = self.active_session_id.as_str();
        if sid.is_empty() {
            return;
        }
        let Some(set) = self.session_tabs.get(sid) else {
            return;
        };
        for idx_opt in [set.resolved_primary_index(), set.resolved_split_right_index()] {
            if let Some(idx) = idx_opt {
                if let Some(tab) = set.tabs.get(idx) {
                    let tv_opt = match &tab.kind {
                        TabKind::AgentCli {
                            terminal: Some(tv), ..
                        }
                        | TabKind::Shell { terminal: tv, .. } => Some(tv),
                        _ => None,
                    };
                    if let Some(tv) = tv_opt {
                        tv.read(cx)
                            .session()
                            .notify_window_active_changed(window_active);
                    }
                }
            }
        }
    }

    pub fn mark_visible_active_tabs_read(&mut self) {
        let sid = self.active_session_id.clone();
        if sid.is_empty() {
            return;
        }
        let mut visible: Vec<(u64, Option<String>)> = Vec::new();
        if let Some(set) = self.session_tabs.get(&sid) {
            for idx_opt in [set.resolved_primary_index(), set.resolved_split_right_index()] {
                if let Some(idx) = idx_opt {
                    if let Some(tab) = set.tabs.get(idx) {
                        let m = match &tab.kind {
                            TabKind::AgentCli { member_name, .. } => Some(member_name.clone()),
                            _ => None,
                        };
                        visible.push((tab.id, m));
                    }
                }
            }
        }
        for (tid, m) in visible {
            self.mark_agent_tab_read(&sid, Some(tid), m.as_deref());
        }
    }

    /// Proactively probes persisted `pty_id`s across ALL saved sessions in `ui-prefs.json` on
    /// startup and backfills every still-alive `hive-pty-host` session into `~/.hive/pty-registry.json`.
    /// This guarantees Terminal clients immediately discover live Desktop sessions even for
    /// background projects/sessions that have not been clicked in Desktop yet.
    pub fn seed_all_persisted_live_ptys_to_registry(&mut self) {
        let hive_home = self.daemon.hive_home().to_path_buf();
        let mut known_pty_ids: HashSet<String> = pty_host::load_live_registry(&hive_home)
            .into_iter()
            .map(|e| e.pty_id)
            .collect();
        let saved_sessions: Vec<(String, SavedSessionTabs)> = self
            .prefs
            .session_tabs
            .iter()
            .filter(|(sid, _)| !sid.trim().is_empty() && sid.as_str() != "__default__")
            .map(|(sid, tabs)| (sid.clone(), tabs.clone()))
            .collect();
        let now_ts = chrono::Utc::now().timestamp();

        for (sid, saved) in saved_sessions {
            let has_unregistered_candidate = saved.tabs.iter().any(|desc| match desc {
                SavedTabDescriptor::Agent {
                    was_live: true,
                    pty_id: Some(pid),
                    ..
                }
                | SavedTabDescriptor::Shell {
                    agent_driver: Some(_),
                    pty_id: Some(pid),
                    ..
                } => {
                    let clean = pid.trim();
                    !clean.is_empty() && !known_pty_ids.contains(clean)
                }
                _ => false,
            });
            if !has_unregistered_candidate {
                continue;
            }

            let repo_root = self
                .sessions
                .iter()
                .find(|s| s.id == sid)
                .map(|s| s.repo_root.clone())
                .unwrap_or_default();
            let members: Vec<Member> = if let Some(cached) = self.cached_session_members.get(&sid) {
                cached.clone()
            } else if let Ok(st) = self.daemon.session_status(&sid) {
                self.cached_session_members
                    .insert(sid.clone(), st.members.clone());
                st.members
            } else {
                Vec::new()
            };

            for desc in saved.tabs {
                match desc {
                    SavedTabDescriptor::Agent {
                        member_name,
                        was_live: true,
                        pty_id: Some(pid),
                        ..
                    } => {
                        let clean_pid = pid.trim();
                        if clean_pid.is_empty() || known_pty_ids.contains(clean_pid) {
                            continue;
                        }
                        let (probe_cols, probe_rows) =
                            pty_host::read_recorded_pty_size(&hive_home, clean_pid)
                                .unwrap_or((109, 37));
                        if let Ok(conn) =
                            pty_host::attach_via_host(&hive_home, clean_pid, probe_cols, probe_rows)
                        {
                            let is_alive = conn.alive;
                            let child_pid = conn.child_pid;
                            drop(conn);
                            if is_alive {
                                let mem_opt = members.iter().find(|m| m.name == member_name);
                                let driver = mem_opt
                                    .map(|m| m.driver.clone())
                                    .filter(|d| !d.trim().is_empty())
                                    .unwrap_or_else(|| "agy".to_string());
                                let work_dir = mem_opt
                                    .map(|m| m.effective_work_dir(&repo_root))
                                    .filter(|w| !w.trim().is_empty())
                                    .unwrap_or_else(|| repo_root.clone());
                                pty_host::upsert_registry_entry(
                                    &hive_home,
                                    SharedPtyRegistryEntry {
                                        logical_key: agent_logical_key(&sid, &member_name),
                                        pty_id: clean_pid.to_string(),
                                        session_id: sid.clone(),
                                        member_name: member_name.clone(),
                                        driver,
                                        title: format!("@{member_name}"),
                                        work_dir,
                                        child_pid,
                                        updated_at: now_ts,
                                    },
                                );
                            }
                        }
                        known_pty_ids.insert(clean_pid.to_string());
                    }
                    SavedTabDescriptor::Shell {
                        title,
                        work_dir,
                        agent_driver: Some(drv),
                        native_session_id,
                        pty_id: Some(pid),
                        ..
                    } => {
                        let clean_pid = pid.trim();
                        if clean_pid.is_empty() || known_pty_ids.contains(clean_pid) {
                            continue;
                        }
                        let (probe_cols, probe_rows) =
                            pty_host::read_recorded_pty_size(&hive_home, clean_pid)
                                .unwrap_or((109, 37));
                        if let Ok(conn) =
                            pty_host::attach_via_host(&hive_home, clean_pid, probe_cols, probe_rows)
                        {
                            let is_alive = conn.alive;
                            let child_pid = conn.child_pid;
                            drop(conn);
                            if is_alive {
                                let slot_seed = native_session_id
                                    .as_deref()
                                    .map(str::trim)
                                    .filter(|s| !s.is_empty())
                                    .unwrap_or_else(|| {
                                        let trimmed_title = title.trim();
                                        if trimmed_title.is_empty() {
                                            clean_pid
                                        } else {
                                            trimmed_title
                                        }
                                    });
                                pty_host::upsert_registry_entry(
                                    &hive_home,
                                    SharedPtyRegistryEntry {
                                        logical_key: standalone_logical_key(&sid, &drv, slot_seed),
                                        pty_id: clean_pid.to_string(),
                                        session_id: sid.clone(),
                                        member_name: String::new(),
                                        driver: drv,
                                        title,
                                        work_dir,
                                        child_pid,
                                        updated_at: now_ts,
                                    },
                                );
                            }
                        }
                        known_pty_ids.insert(clean_pid.to_string());
                    }
                    _ => {}
                }
            }
        }
        self.last_pty_registry_mtime = std::fs::metadata(pty_host::registry_path(&hive_home))
            .and_then(|m| m.modified())
            .ok();
    }

    /// Synchronizes live shared PTYs from `hive-pty-host` / `~/.hive/pty-registry.json`:
    /// - Keeps `shared_live_ptys` fresh so left sidebar dots reflect Terminal-launched CLI sessions.
    /// - Auto-attaches any Terminal-launched Agent PTY belonging to the currently active Hive Session
    ///   as a live synced tab without stealing keyboard focus.
    pub fn sync_shared_ptys_from_host(&mut self, cx: &mut Context<Self>) {
        let entries = pty_host::list_shared_ptys(self.daemon.hive_home());
        self.last_pty_registry_mtime =
            std::fs::metadata(pty_host::registry_path(self.daemon.hive_home()))
                .and_then(|m| m.modified())
                .ok();
        let mut next_map: HashMap<String, SharedPtyRegistryEntry> = HashMap::new();
        for e in &entries {
            if !e.logical_key.trim().is_empty() {
                next_map.insert(e.logical_key.clone(), e.clone());
            }
        }
        let changed_map = next_map != self.shared_live_ptys;
        self.shared_live_ptys = next_map;

        let active_sid = self.active_session_id.clone();
        if active_sid.is_empty() {
            if changed_map {
                cx.notify();
            }
            return;
        }

        let mut attached_any = false;
        let now_ts = chrono::Utc::now().timestamp();
        for entry in entries {
            if entry.session_id != active_sid || entry.pty_id.trim().is_empty() {
                continue;
            }
            // Skip if this exact pty_id is already live-attached in the active session's tabs.
            let already_mounted = self
                .session_tabs
                .get(&active_sid)
                .map(|set| {
                    set.tabs.iter().any(|t| {
                        let pty_match = self
                            .tab_pty_ids
                            .get(&t.id)
                            .is_some_and(|p| p == &entry.pty_id);
                        if !pty_match {
                            return false;
                        }
                        match &t.kind {
                            TabKind::AgentCli {
                                terminal: Some(tv), ..
                            }
                            | TabKind::Shell { terminal: tv, .. } => {
                                tv.read(cx).session().is_alive()
                            }
                            _ => false,
                        }
                    })
                })
                .unwrap_or(false);
            if already_mounted {
                continue;
            }

            if !entry.member_name.trim().is_empty() {
                let mname = entry.member_name.clone();
                let title = format!("@{mname}");
                let work_dir = if entry.work_dir.trim().is_empty() {
                    self.current_work_dir()
                } else {
                    entry.work_dir.clone()
                };
                let (init_cols, init_rows) =
                    pty_host::read_recorded_pty_size(self.daemon.hive_home(), &entry.pty_id)
                        .unwrap_or((109, 37));
                if let Ok(sess) = TerminalSession::try_attach_hosted(
                    self.daemon.hive_home(),
                    &entry.pty_id,
                    title.clone(),
                    &work_dir,
                    init_cols,
                    init_rows,
                    true,
                    Some(mname.clone()),
                    None,
                ) {
                    let tv = self.create_terminal_view(sess, cx);
                    let alloc_id = self.alloc_tab_id();
                    let active_member_matches = self.active_member_name == mname;
                    let (mounted_tid, old_tv_to_detach) = {
                        let set = self.session_tabs.entry(active_sid.clone()).or_default();
                        let primary_is_unlaunched = set
                            .resolved_primary_index()
                            .and_then(|i| set.tabs.get(i))
                            .map(|t| {
                                matches!(
                                    &t.kind,
                                    TabKind::AgentCli { terminal: None, .. }
                                )
                            })
                            .unwrap_or(true);
                        let mut detached_old: Option<Entity<TerminalView>> = None;
                        let tid = if let Some(existing) = set.tabs.iter_mut().find(|t| {
                            matches!(&t.kind, TabKind::AgentCli { member_name, .. } if member_name == &mname)
                        }) {
                            if let TabKind::AgentCli {
                                terminal,
                                started_at,
                                ..
                            } = &mut existing.kind
                            {
                                detached_old = terminal.replace(tv);
                                *started_at = now_ts;
                            }
                            existing.id
                        } else {
                            set.tabs.push(WorkspaceTab {
                                id: alloc_id,
                                title,
                                kind: TabKind::AgentCli {
                                    member_name: mname,
                                    terminal: Some(tv),
                                    native_session_id: None,
                                    started_at: now_ts,
                                },
                            });
                            alloc_id
                        };
                        let should_activate = set.tabs.len() == 1
                            || set.primary_active_tab_id == Some(tid)
                            || (active_member_matches && primary_is_unlaunched);
                        if should_activate {
                            set.primary_active_tab_id = Some(tid);
                            if let Some(pos) = set.tabs.iter().position(|t| t.id == tid) {
                                set.active_index = pos;
                            }
                            set.rebalance_pane_groups();
                        }
                        (tid, detached_old)
                    };
                    if let Some(old_tv) = old_tv_to_detach {
                        old_tv.read(cx).session().detach();
                    }
                    self.hibernated_tabs.remove(&mounted_tid);
                    self.tab_pty_ids.insert(mounted_tid, entry.pty_id.clone());
                    self.touch_tab_activity(mounted_tid);
                    attached_any = true;
                }
            } else if entry.logical_key.starts_with("standalone:") && !entry.driver.trim().is_empty()
            {
                let title = if entry.title.trim().is_empty() {
                    agent_display_name(&entry.driver)
                } else {
                    entry.title.clone()
                };
                let work_dir = if entry.work_dir.trim().is_empty() {
                    self.current_work_dir()
                } else {
                    entry.work_dir.clone()
                };
                let (init_cols, init_rows) =
                    pty_host::read_recorded_pty_size(self.daemon.hive_home(), &entry.pty_id)
                        .unwrap_or((109, 37));
                if let Ok(sess) = TerminalSession::try_attach_hosted(
                    self.daemon.hive_home(),
                    &entry.pty_id,
                    title.clone(),
                    &work_dir,
                    init_cols,
                    init_rows,
                    true,
                    None,
                    None,
                ) {
                    let tv = self.create_terminal_view(sess, cx);
                    let alloc_id = self.alloc_tab_id();
                    let (mounted_tid, old_tv_to_detach) = {
                        let set = self.session_tabs.entry(active_sid.clone()).or_default();
                        let primary_is_unlaunched = set
                            .resolved_primary_index()
                            .and_then(|i| set.tabs.get(i))
                            .map(|t| {
                                matches!(
                                    &t.kind,
                                    TabKind::AgentCli { terminal: None, .. }
                                )
                            })
                            .unwrap_or(true);
                        let existing_tid = set.tabs.iter().find_map(|t| {
                            self.tab_pty_ids
                                .get(&t.id)
                                .filter(|p| *p == &entry.pty_id)
                                .map(|_| t.id)
                        });
                        let mut detached_old: Option<Entity<TerminalView>> = None;
                        let tid = if let Some(etid) = existing_tid {
                            if let Some(existing) = set.tabs.iter_mut().find(|t| t.id == etid) {
                                if let TabKind::Shell {
                                    terminal,
                                    started_at,
                                    ..
                                } = &mut existing.kind
                                {
                                    detached_old = Some(std::mem::replace(terminal, tv));
                                    *started_at = now_ts;
                                }
                            }
                            etid
                        } else {
                            set.tabs.push(WorkspaceTab {
                                id: alloc_id,
                                title,
                                kind: TabKind::Shell {
                                    work_dir,
                                    terminal: tv,
                                    agent_driver: Some(entry.driver.clone()),
                                    native_session_id: None,
                                    started_at: now_ts,
                                },
                            });
                            alloc_id
                        };
                        if set.tabs.len() == 1 || primary_is_unlaunched {
                            set.primary_active_tab_id = Some(tid);
                            if let Some(pos) = set.tabs.iter().position(|t| t.id == tid) {
                                set.active_index = pos;
                            }
                            set.rebalance_pane_groups();
                        }
                        (tid, detached_old)
                    };
                    if let Some(old_tv) = old_tv_to_detach {
                        old_tv.read(cx).session().detach();
                    }
                    self.hibernated_tabs.remove(&mounted_tid);
                    self.tab_pty_ids.insert(mounted_tid, entry.pty_id.clone());
                    self.touch_tab_activity(mounted_tid);
                    attached_any = true;
                }
            }
        }

        if attached_any {
            self.save_prefs();
            cx.notify();
        } else if changed_map {
            cx.notify();
        }
    }

    /// Reconciles shared multi-client viewport constraints from `~/.hive/pty-viewports.json`
    /// across all live open terminal tabs so Desktop immediately matches Terminal's smallest
    /// common `(cols, rows)` envelope and expands back to full width once Terminal detaches.
    pub fn sync_shared_viewports_for_open_tabs(&mut self, cx: &mut Context<Self>) {
        let mut any_resized = false;
        for set in self.session_tabs.values() {
            for tab in &set.tabs {
                if self.hibernated_tabs.contains(&tab.id) {
                    continue;
                }
                let tv_opt = match &tab.kind {
                    TabKind::AgentCli {
                        terminal: Some(tv), ..
                    }
                    | TabKind::Shell { terminal: tv, .. } => Some(tv),
                    _ => None,
                };
                if let Some(tv) = tv_opt {
                    if tv.read(cx).session().refresh_shared_viewport() {
                        any_resized = true;
                    }
                }
            }
        }
        self.last_pty_viewports_mtime =
            std::fs::metadata(pty_host::viewports_path(self.daemon.hive_home()))
                .and_then(|m| m.modified())
                .ok();
        if any_resized {
            cx.notify();
        }
    }

    pub fn mark_all_activities_read(&mut self, cx: &mut Context<Self>) {
        for item in &mut self.activity_items {
            item.unread = false;
            self.read_activity_ids.insert(item.id.clone());
        }
        self.unread_tab_ids.clear();
        self.unread_members.clear();
        cx.notify();
    }

    pub fn clear_completed_activities(&mut self, cx: &mut Context<Self>) {
        let mut removed = 0usize;
        self.activity_items.retain(|it| {
            let should_remove = !it.unread || it.category == ActivityCategory::SessionCompleted;
            if should_remove {
                self.dismissed_activity_ids.insert(it.id.clone());
                removed += 1;
            }
            !should_remove
        });
        if removed > 0 {
            self.set_toast(format!("已清理 {removed} 条已完成/已读通知"), false, cx);
        }
        cx.notify();
    }

    pub fn dismiss_activity(&mut self, id: &str, cx: &mut Context<Self>) {
        self.dismissed_activity_ids.insert(id.to_string());
        self.activity_items.retain(|it| it.id != id);
        cx.notify();
    }

    pub fn handle_notification_click(
        &mut self,
        route: NotificationRoute,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        window.activate_window();

        if self.settings_open {
            self.close_settings(cx);
        }
        self.modal = None;
        self.context_menu = None;
        self.new_tab_menu_open = false;
        self.project_add_menu_open = false;
        self.project_group_add_menu_id = None;
        self.plan_focused = false;

        let target_sid = route.session_id.trim().to_string();
        let has_real_session = !target_sid.is_empty() && target_sid != "__default__";
        if has_real_session {
            if self.active_session_id != target_sid {
                self.select_session(target_sid.clone(), cx);
            }
        } else if let Some(ref proj_root) = route.project_root {
            if !proj_root.trim().is_empty()
                && !paths_refer_same_dir(&self.selected_project_root, proj_root)
            {
                self.select_project_root(proj_root.clone(), cx);
            }
        }

        let tab_key = if has_real_session {
            target_sid.clone()
        } else {
            self.active_tab_key()
        };

        let matched_tab = self
            .session_tabs
            .get(&tab_key)
            .and_then(|set| resolve_notification_tab_index(set, &route))
            .map(|idx| (idx, self.session_tabs[&tab_key].tabs[idx].id));

        if let Some((idx, tid)) = matched_tab {
            let is_hib = self.hibernated_tabs.contains(&tid);
            self.activate_tab(idx, window, cx);
            if is_hib {
                self.wake_hibernated_tab(tid, window, cx);
            }
            self.mark_agent_tab_read(&tab_key, Some(tid), route.member_name.as_deref());
        } else if let Some(member) = route.member_name.as_deref().map(str::trim) {
            if !member.is_empty()
                && !member.eq_ignore_ascii_case("human")
                && !member.eq_ignore_ascii_case("system")
            {
                self.open_or_launch_member_terminal(tab_key.clone(), member.to_string(), window, cx);
            }
        }

        if route.open_board {
            self.right_collapsed = false;
            self.right_tab = RightInspectorTab::BoardPlan;
        }

        // Clear unread badge on matching Inbox items for the opened session/member.
        for item in &mut self.activity_items {
            let sess_match = !has_real_session || item.session_id == target_sid;
            let member_match = route
                .member_name
                .as_deref()
                .map(|m| item.member_name == m)
                .unwrap_or(true);
            if sess_match && member_match && item.unread {
                item.unread = false;
                self.read_activity_ids.insert(item.id.clone());
            }
        }

        self.save_prefs();
        cx.notify();
    }

    pub fn activate_activity_item(
        &mut self,
        id: &str,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let Some(item) = self.activity_items.iter_mut().find(|it| it.id == id) else {
            return;
        };
        item.unread = false;
        self.read_activity_ids.insert(item.id.clone());
        let sid = item.session_id.clone();
        let member = item.member_name.clone();

        if !sid.is_empty() && sid != self.active_session_id {
            self.select_session(sid.clone(), cx);
        }
        let member_exists = self
            .session_status
            .as_ref()
            .map(|st| st.members.iter().any(|m| m.name == member))
            .unwrap_or(false);
        if !member.is_empty()
            && !member.eq_ignore_ascii_case("human")
            && !member.eq_ignore_ascii_case("system")
            && member_exists
        {
            self.open_or_launch_member_terminal(sid, member, window, cx);
        } else {
            self.right_collapsed = false;
            self.right_tab = RightInspectorTab::BoardPlan;
            self.save_prefs();
            cx.notify();
        }
    }

    fn clear_session_scoped_review_state(&mut self, cx: &mut Context<Self>) {
        self.diff_comments.clear();
        self.active_diff_comment_anchor = None;
        self.diff_review_target.clear();
        self.answering_decision_seqs.clear();
        self.selected_lock_repo.clear();
        self.session_triggers.clear();
        self.memory_doc = None;
        self.atlas_doc = None;
        self.role_souls.clear();
        self.plan_add_thread_open = false;
        self.board_plan_editing = false;
        self.board_dag_expanded = false;
        self.board_expanded_posts.clear();
        self.board_collapsed_posts.clear();
        self.board_md_cache.borrow_mut().clear();
        self.diff_comment_input.update(cx, |f, cx| f.clear(cx));
    }

    pub fn select_session(&mut self, session_id: String, cx: &mut Context<Self>) {
        self.left_focus_is_project = false;
        self.history_scope = HistoryScope::Session;
        self.terminal_link_popover = None;
        if self.active_session_id != session_id {
            self.active_session_id = session_id.clone();
            self.active_member_name.clear();
            self.active_sub_repo_dir = None;
            self.plan_focused = false;
            self.clear_session_scoped_review_state(cx);
            if let Some(s) = self.sessions.iter().find(|x| x.id == session_id) {
                let repo_root = s.repo_root.clone();
                self.selected_project_root = repo_root.clone();
                self.collapsed_projects
                    .retain(|p| !paths_refer_same_dir(p, &repo_root));
            }
            self.restart_subscription();
            self.refresh_active_data(true, cx);
            self.refresh_agent_history_async(cx);
            self.pending_focus_active_pane = true;
            self.save_prefs();
        } else {
            self.pending_focus_active_pane = true;
            cx.notify();
        }
    }

    pub fn creating_project_for_root(&self, root: &str) -> Option<&CreatingWorktreeProject> {
        if root.trim().is_empty() {
            return None;
        }
        self.creating_projects
            .values()
            .find(|cp| paths_refer_same_dir(&cp.project_root, root))
    }

    pub fn select_project_root(&mut self, root: String, cx: &mut Context<Self>) {
        let norm = std::fs::canonicalize(&root)
            .unwrap_or_else(|_| PathBuf::from(&root))
            .to_string_lossy()
            .to_string();
        self.selected_project_root = norm.clone();
        self.left_focus_is_project = true;
        self.history_scope = HistoryScope::Project;
        self.active_sub_repo_dir = None;
        self.collapsed_projects
            .retain(|p| !paths_refer_same_dir(p, &norm));
        if self.creating_project_for_root(&norm).is_some() {
            if let Some(prev) = self.sub_stop.take() {
                prev.store(true, Ordering::Release);
            }
            self.active_session_id.clear();
            self.active_member_name.clear();
            self.plan_focused = false;
            self.clear_session_scoped_review_state(cx);
            self.session_status = None;
            cx.notify();
            return;
        }
        // If current session does not belong to this project, switch to this project's active session
        // if one exists, or clear stale session state from the previously selected project.
        let current_belongs = self
            .active_session()
            .map(|s| paths_refer_same_dir(&s.repo_root, &norm))
            .unwrap_or(false);
        if !current_belongs {
            let matching_sid = self
                .sessions
                .iter()
                .find(|s| paths_refer_same_dir(&s.repo_root, &norm))
                .map(|s| s.id.clone());
            if let Some(sid) = matching_sid {
                self.select_session(sid, cx);
                // Preserve project-level focus & history scope after selecting the project header.
                self.left_focus_is_project = true;
                self.history_scope = HistoryScope::Project;
                cx.notify();
                return;
            }
            // No Hive Session under this project yet: clear stale session state so views stay scoped here.
            if let Some(prev) = self.sub_stop.take() {
                prev.store(true, Ordering::Release);
            }
            self.active_session_id.clear();
            self.active_member_name.clear();
            self.plan_focused = false;
            self.clear_session_scoped_review_state(cx);
            self.session_status = None;
            self.board_posts.clear();
            self.turn_events.clear();
            self.refresh_git_context_now(cx);
        }
        self.refresh_agent_history_async(cx);
        cx.notify();
    }

    /// Selects the target session & member for right-inspector / statusbar / context-menu targeting
    /// WITHOUT switching or inserting any center tab (used by right-click context menus).
    pub fn select_member_only(
        &mut self,
        session_id: String,
        member_name: String,
        cx: &mut Context<Self>,
    ) {
        self.left_focus_is_project = false;
        self.history_scope = HistoryScope::Session;
        let switched_session = self.active_session_id != session_id;
        if switched_session {
            self.active_session_id = session_id.clone();
            self.clear_session_scoped_review_state(cx);
            if let Some(s) = self.sessions.iter().find(|x| x.id == session_id) {
                let repo_root = s.repo_root.clone();
                self.selected_project_root = repo_root.clone();
                self.collapsed_projects
                    .retain(|p| !paths_refer_same_dir(p, &repo_root));
            }
            self.restart_subscription();
        }
        self.active_member_name = member_name;
        self.plan_focused = false;
        self.refresh_active_data(switched_session, cx);
        self.save_prefs();
        cx.notify();
    }

    /// Single-click member selection: updates `active_member_name`, `plan_focused = false`, and
    /// right/bottom panels, while preserving active center previews (`FilePreview`/`Diff`/`Web`/`Shell`
    /// or other live terminals). Only switches the center tab when the member already has a live/hibernated
    /// `AgentCli` tab, or opens a live-follow view if the session has zero open tabs and the member is `working`.
    pub fn select_member(
        &mut self,
        session_id: String,
        member_name: String,
        cx: &mut Context<Self>,
    ) {
        self.select_member_only(session_id.clone(), member_name.clone(), cx);

        let is_working = self
            .session_status
            .as_ref()
            .and_then(|st| st.members.iter().find(|m| m.name == member_name))
            .is_some_and(|m| m.state.trim().eq_ignore_ascii_case("working"));

        let key = if session_id.is_empty() {
            "__default__".to_string()
        } else {
            session_id.clone()
        };

        let tabs_snapshot: Vec<TabSnapshotForMemberSelect> = self
            .session_tabs
            .get(&key)
            .map(|set| {
                set.tabs
                    .iter()
                    .map(|t| match &t.kind {
                        TabKind::AgentCli {
                            member_name: m,
                            terminal,
                            ..
                        } => TabSnapshotForMemberSelect {
                            agent_member: Some(m.clone()),
                            has_live_or_attached_pty: terminal.is_some(),
                            is_hibernated: self.hibernated_tabs.contains(&t.id),
                        },
                        _ => TabSnapshotForMemberSelect {
                            agent_member: None,
                            has_live_or_attached_pty: false,
                            is_hibernated: false,
                        },
                    })
                    .collect()
            })
            .unwrap_or_default();

        match resolve_member_select_tab_action(&tabs_snapshot, &member_name, is_working) {
            MemberSelectTabAction::ActivateExisting(pos) => {
                let mut activated_tid = None;
                if let Some(set) = self.session_tabs.get_mut(&key) {
                    if pos < set.tabs.len() {
                        set.active_index = pos;
                        activated_tid = Some(set.tabs[pos].id);
                        if let TabKind::AgentCli {
                            terminal: Some(tv), ..
                        } = &set.tabs[pos].kind
                        {
                            tv.read(cx).session().touch_activity();
                        }
                    }
                }
                if let Some(tid) = activated_tid {
                    self.touch_tab_activity(tid);
                    self.mark_agent_tab_read(&key, Some(tid), Some(&member_name));
                }
                if self.find_bar_open {
                    self.find_match_index = 0;
                    self.sync_active_find_view(cx);
                }
                self.pending_focus_active_pane = true;
                self.save_prefs();
                cx.notify();
            }
            MemberSelectTabAction::OpenWorkingStream => {
                self.focus_or_open_agent_tab(&session_id, &member_name, cx);
                self.save_prefs();
            }
            MemberSelectTabAction::KeepCurrent => {}
        }
    }

    /// Double-click / `Enter` on a member card: activates an existing live PTY, wakes a hibernated
    /// PTY, opens the live-follow view if the member is currently `working` headlessly, or directly
    /// spawns and focuses the member's real native CLI PTY.
    pub fn open_or_launch_member_terminal(
        &mut self,
        session_id: String,
        member_name: String,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        self.select_member_only(session_id.clone(), member_name.clone(), cx);
        let key = self.active_tab_key();

        // 1. If the member already has a live local PTY, activate and focus it (never stop it).
        if let Some(tv) = self.find_live_agent_terminal(&key, &member_name, cx) {
            self.focus_or_open_agent_tab(&key, &member_name, cx);
            tv.read(cx).session().touch_activity();
            tv.read(cx).session().notify_client_focused();
            let fh = tv.read(cx).focus_handle(cx);
            window.focus(&fh, cx);
            self.mark_agent_tab_read(&key, None, Some(&member_name));
            self.save_prefs();
            cx.notify();
            return;
        }

        // 2. If the member has a hibernated AgentCli tab, wake it directly.
        let hibernated_tid = self.session_tabs.get(&key).and_then(|set| {
            set.tabs.iter().find_map(|t| match &t.kind {
                TabKind::AgentCli {
                    member_name: m, ..
                } if m == &member_name && self.hibernated_tabs.contains(&t.id) => Some(t.id),
                _ => None,
            })
        });
        if let Some(tid) = hibernated_tid {
            self.focus_or_open_agent_tab(&key, &member_name, cx);
            self.wake_hibernated_tab(tid, window, cx);
            return;
        }

        // 3. If the member is currently executing a background headless turn (`working`),
        //    open its live-follow stream view (with direct-open & interrupt-takeover controls).
        let is_working = self
            .session_status
            .as_ref()
            .and_then(|st| st.members.iter().find(|m| m.name == member_name))
            .is_some_and(|m| m.state.trim().eq_ignore_ascii_case("working"));
        if is_working {
            self.focus_or_open_agent_tab(&key, &member_name, cx);
            self.save_prefs();
            cx.notify();
            return;
        }

        // 4. Otherwise directly launch and focus the member's real native CLI PTY.
        self.launch_or_stop_agent_terminal(&member_name, window, cx);
    }

    pub fn select_plan_node(&mut self, session_id: String, cx: &mut Context<Self>) {
        self.left_focus_is_project = false;
        self.history_scope = HistoryScope::Session;
        if self.active_session_id != session_id {
            self.active_session_id = session_id;
            self.clear_session_scoped_review_state(cx);
            self.restart_subscription();
            self.refresh_active_data(true, cx);
        }
        self.plan_focused = true;
        self.right_collapsed = false;
        self.right_tab = RightInspectorTab::BoardPlan;
        self.plan_card_collapsed = false;
        cx.notify();
    }

    pub fn open_settings(
        &mut self,
        category: Option<SettingsCategory>,
        cx: &mut Context<Self>,
    ) {
        self.webview_host.borrow_mut().hide();
        self.new_tab_menu_open = false;
        self.project_add_menu_open = false;
        self.project_group_add_menu_id = None;
        self.context_menu = None;
        self.terminal_link_popover = None;
        self.quick_commands_open = false;
        self.settings_open = true;
        self.nav_rail = NavRailMode::Settings;
        if let Some(cat) = category {
            self.settings_category = cat;
        }
        cx.notify();
    }

    pub fn close_settings(&mut self, cx: &mut Context<Self>) {
        self.settings_open = false;
        if self.nav_rail == NavRailMode::Settings {
            self.nav_rail = NavRailMode::Workspace;
        }
        self.pending_focus_active_pane = true;
        cx.notify();
    }

    pub fn set_nav_rail(&mut self, mode: NavRailMode, cx: &mut Context<Self>) {
        self.context_menu = None;
        self.terminal_link_popover = None;
        self.new_tab_menu_open = false;
        self.project_add_menu_open = false;
        self.project_group_add_menu_id = None;
        match mode {
            NavRailMode::Settings => {
                self.open_settings(None, cx);
            }
            NavRailMode::QuickCommands => {
                self.settings_open = false;
                self.nav_rail = NavRailMode::QuickCommands;
                self.quick_commands_open = !self.quick_commands_open;
                if self.quick_commands_open {
                    self.webview_host.borrow_mut().hide();
                }
                cx.notify();
            }
            other => {
                if !self.settings_open && !self.left_collapsed && self.nav_rail == other {
                    self.left_collapsed = true;
                } else {
                    self.settings_open = false;
                    self.quick_commands_open = false;
                    self.nav_rail = other;
                    self.left_collapsed = false;
                }
                cx.notify();
            }
        }
    }

    pub fn set_right_inspector_tab(&mut self, tab: RightInspectorTab, cx: &mut Context<Self>) {
        if !self.right_collapsed && self.right_tab == tab {
            self.right_collapsed = true;
        } else {
            self.right_collapsed = false;
            self.right_tab = tab;
            if tab == RightInspectorTab::PortsLive {
                self.refresh_listening_ports(cx);
            } else if tab == RightInspectorTab::SourceControl {
                self.refresh_git_context_now(cx);
            } else if tab == RightInspectorTab::AgentHistory {
                self.refresh_agent_history_async(cx);
            } else if tab == RightInspectorTab::BoardPlan {
                self.refresh_session_triggers(cx);
                if self.board_memory_drawer_open {
                    self.refresh_memory_and_souls(cx);
                }
            }
        }
        self.save_prefs();
        cx.notify();
    }

    /// Restores macOS AppKit `firstResponder` back to GPUI's root view (if a child `WKWebView`
    /// is mounted) and focuses the active center terminal or code editor so keyboard input works
    /// immediately without extra clicks.
    pub fn focus_active_center_pane(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        self.webview_host.borrow().yield_focus_to_parent();
        restore_gpui_first_responder(window);
        if self.modal.is_some()
            || self.settings_open
            || self.new_tab_menu_open
            || self.find_bar_open
        {
            return;
        }
        let key = self.active_tab_key();
        let target_info = self.session_tabs.get(&key).and_then(|s| {
            let (idx, pane_tag) = if s.focused_pane_is_secondary {
                if let Some(sec) = s.resolved_split_right_index() {
                    (sec, "secondary")
                } else {
                    (s.resolved_primary_index().unwrap_or(s.active_index), "primary")
                }
            } else {
                (s.resolved_primary_index().unwrap_or(s.active_index), "primary")
            };
            let tab = s.tabs.get(idx)?;
            if self.hibernated_tabs.contains(&tab.id) {
                return None;
            }
            match &tab.kind {
                TabKind::AgentCli {
                    terminal: Some(tv), ..
                }
                | TabKind::Shell { terminal: tv, .. } => Some((
                    Some(tv.read(cx).focus_handle(cx)),
                    None::<PreviewSurfaceId>,
                )),
                TabKind::FilePreview {
                    ext,
                    content,
                    editor,
                    markdown_raw,
                    markdown_mode,
                    ..
                } => match content {
                    FilePreviewContent::Markdown { .. }
                        if *markdown_mode == MarkdownViewMode::Reading =>
                    {
                        Some((None, Some((tab.id, pane_tag, "md-read"))))
                    }
                    FilePreviewContent::Code { .. }
                        if (ext == "csv" || ext == "tsv") && !*markdown_raw =>
                    {
                        Some((None, Some((tab.id, pane_tag, "csv"))))
                    }
                    _ => editor
                        .as_ref()
                        .map(|ed| (Some(ed.read(cx).focus_handle(cx)), None)),
                },
                TabKind::Diff { .. } => Some((None, Some((tab.id, pane_tag, "diff")))),
                _ => None,
            }
        });

        if let Some((Some(fh), _)) = target_info {
            window.focus(&fh, cx);
            return;
        }
        if let Some((_, Some(surface))) = target_info {
            let fh = self.ensure_preview_surface(surface, cx);
            window.focus(&fh, cx);
            return;
        }
        window.focus(&self.focus_handle, cx);
    }

    pub fn ensure_preview_surface(
        &mut self,
        surface: PreviewSurfaceId,
        cx: &mut Context<Self>,
    ) -> FocusHandle {
        self.preview_surfaces
            .entry(surface)
            .or_insert_with(|| PreviewSurfaceState::new(cx.focus_handle()))
            .focus_handle
            .clone()
    }

    pub fn preview_selection_bounds(
        &self,
        surface: PreviewSurfaceId,
    ) -> Option<(PreviewTextPos, PreviewTextPos)> {
        self.preview_surfaces
            .get(&surface)
            .and_then(|st| st.normalized_selection())
    }

    pub fn preview_selected_text(&self, surface: PreviewSurfaceId) -> Option<String> {
        let st = self.preview_surfaces.get(&surface)?;
        let (a, h) = st.normalized_selection()?;
        let segs = st.segments.borrow();
        let slices: Vec<(&str, &str, &str)> = segs
            .iter()
            .map(|s| (s.text.as_str(), s.sep_after, s.copy_prefix.as_str()))
            .collect();
        extract_selected_text_from_slices(&slices, a, h)
    }

    pub fn copy_preview_selection(
        &mut self,
        surface: PreviewSurfaceId,
        with_toast: bool,
        cx: &mut Context<Self>,
    ) -> bool {
        let Some(txt) = self.preview_selected_text(surface) else {
            return false;
        };
        cx.write_to_clipboard(ClipboardItem::new_string(txt));
        if with_toast {
            self.set_toast("已复制选中内容", false, cx);
        }
        true
    }

    pub fn select_all_preview(&mut self, surface: PreviewSurfaceId, cx: &mut Context<Self>) {
        if let Some(st) = self.preview_surfaces.get_mut(&surface) {
            let segs = st.segments.borrow();
            if let Some(last) = segs.last() {
                let last_idx = segs.len() - 1;
                let last_len = last.text.len();
                drop(segs);
                st.anchor = Some(PreviewTextPos {
                    seg_idx: 0,
                    byte_offset: 0,
                });
                st.head = Some(PreviewTextPos {
                    seg_idx: last_idx,
                    byte_offset: last_len,
                });
                st.is_dragging = false;
                cx.notify();
            }
        }
    }

    pub fn clear_preview_selection(&mut self, surface: PreviewSurfaceId, cx: &mut Context<Self>) {
        if let Some(st) = self.preview_surfaces.get_mut(&surface) {
            if st.anchor.is_some() || st.head.is_some() || st.is_dragging {
                st.anchor = None;
                st.head = None;
                st.is_dragging = false;
                cx.notify();
            }
        }
    }

    pub fn active_focused_preview_surface(&self) -> Option<PreviewSurfaceId> {
        let key = self.active_tab_key();
        let set = self.session_tabs.get(&key)?;
        let (idx, pane_tag) = if set.focused_pane_is_secondary {
            if let Some(sec) = set.resolved_split_right_index() {
                (sec, "secondary")
            } else {
                (set.resolved_primary_index().unwrap_or(set.active_index), "primary")
            }
        } else {
            (set.resolved_primary_index().unwrap_or(set.active_index), "primary")
        };
        let tab = set.tabs.get(idx)?;
        match &tab.kind {
            TabKind::FilePreview {
                ext,
                content,
                markdown_raw,
                markdown_mode,
                ..
            } => match content {
                FilePreviewContent::Markdown { .. }
                    if *markdown_mode == MarkdownViewMode::Reading =>
                {
                    Some((tab.id, pane_tag, "md-read"))
                }
                FilePreviewContent::Markdown { .. }
                    if *markdown_mode == MarkdownViewMode::Split =>
                {
                    let surf = (tab.id, pane_tag, "md-read");
                    if self.preview_selection_bounds(surf).is_some() {
                        Some(surf)
                    } else {
                        None
                    }
                }
                FilePreviewContent::Code { .. }
                    if (ext == "csv" || ext == "tsv") && !*markdown_raw =>
                {
                    Some((tab.id, pane_tag, "csv"))
                }
                _ => None,
            },
            TabKind::Diff { .. } => Some((tab.id, pane_tag, "diff")),
            _ => None,
        }
    }

    /// Opens an inline link clicked inside a Markdown reading view:
    /// - `http://` / `https://` opens externally;
    /// - `#anchor` scrolls to the matching heading in the TOC;
    /// - relative / `file://` workspace links open the target file (and line if `#L<n>` or `:<n>`).
    pub fn open_markdown_inline_link(
        &mut self,
        root_dir: &str,
        current_rel_path: &str,
        raw_url: &str,
        toc_anchors: &[(String, usize)],
        cx: &mut Context<Self>,
    ) {
        let trimmed = raw_url.trim();
        if trimmed.is_empty() {
            return;
        }
        if trimmed.starts_with("http://") || trimmed.starts_with("https://") {
            open_external_url(trimmed);
            return;
        }
        if let Some(frag) = trimmed.strip_prefix('#') {
            let norm_frag = frag.trim().to_ascii_lowercase();
            if let Some((_, blk_idx)) = toc_anchors.iter().find(|(a, _)| {
                let al = a.to_ascii_lowercase();
                al == norm_frag || al.replace(' ', "-") == norm_frag
            }) {
                self.md_scroll_handle.scroll_to_top_of_item(*blk_idx);
                cx.notify();
            }
            return;
        }

        // Split optional `#L123` / `#123` or `:123` line specifier.
        let mut path_part = trimmed;
        let mut line_opt: Option<usize> = None;
        if let Some((before_hash, frag)) = path_part.split_once('#') {
            path_part = before_hash;
            let digits = frag
                .trim_start_matches(['L', 'l'])
                .split(['-', ':', ','])
                .next()
                .unwrap_or("");
            if !digits.is_empty() && digits.chars().all(|c| c.is_ascii_digit()) {
                line_opt = digits.parse::<usize>().ok();
            }
        }
        if line_opt.is_none() {
            if let Some((before_colon, after_colon)) = path_part.rsplit_once(':') {
                if !after_colon.is_empty()
                    && after_colon.chars().all(|c| c.is_ascii_digit())
                    && !before_colon.ends_with("file")
                {
                    line_opt = after_colon.parse::<usize>().ok();
                    path_part = before_colon;
                }
            }
        }
        let decoded = if let Some(rest) = path_part.strip_prefix("file://") {
            url::Url::parse(path_part)
                .ok()
                .and_then(|u| u.to_file_path().ok())
                .map(|p| p.to_string_lossy().to_string())
                .unwrap_or_else(|| rest.to_string())
        } else {
            path_part.replace("%20", " ")
        };
        if decoded.trim().is_empty() {
            return;
        }

        let candidate_abs = if Path::new(&decoded).is_absolute() {
            PathBuf::from(&decoded)
        } else {
            let base_dir = Path::new(root_dir)
                .join(current_rel_path)
                .parent()
                .map(Path::to_path_buf)
                .unwrap_or_else(|| PathBuf::from(root_dir));
            let rel_from_doc = base_dir.join(&decoded);
            if rel_from_doc.exists() {
                rel_from_doc
            } else {
                Path::new(root_dir).join(decoded.trim_start_matches("./"))
            }
        };

        let root_canon = std::fs::canonicalize(root_dir).unwrap_or_else(|_| PathBuf::from(root_dir));
        let target_canon = match std::fs::canonicalize(&candidate_abs) {
            Ok(c) => c,
            Err(_) => {
                self.set_toast(format!("未找到链接目标文件: {raw_url}"), true, cx);
                return;
            }
        };
        if let Ok(rel) = target_canon.strip_prefix(&root_canon) {
            let rel_str = rel.to_string_lossy().to_string();
            if let Some(ln) = line_opt {
                self.open_file_at_line(root_dir.to_string(), rel_str, ln, cx);
            } else {
                self.open_file_tab(root_dir.to_string(), rel_str, cx);
            }
        } else if target_canon.is_file() {
            let parent = target_canon
                .parent()
                .map(|p| p.to_string_lossy().to_string())
                .unwrap_or_else(|| root_dir.to_string());
            let fname = target_canon
                .file_name()
                .map(|n| n.to_string_lossy().to_string())
                .unwrap_or_default();
            if !fname.is_empty() {
                if let Some(ln) = line_opt {
                    self.open_file_at_line(parent, fname, ln, cx);
                } else {
                    self.open_file_tab(parent, fname, cx);
                }
            }
        }
    }

    pub fn is_current_split_open(&self) -> bool {
        let key = self.active_tab_key();
        self.session_tabs
            .get(&key)
            .and_then(|s| s.resolved_split_right_index())
            .is_some()
    }

    pub fn is_project_collapsed(&self, root_path: &str) -> bool {
        self.collapsed_projects
            .iter()
            .any(|p| paths_refer_same_dir(p, root_path))
    }

    pub fn toggle_project_collapsed(&mut self, root_path: &str, cx: &mut Context<Self>) {
        let norm = std::fs::canonicalize(root_path)
            .unwrap_or_else(|_| PathBuf::from(root_path))
            .to_string_lossy()
            .to_string();
        if self.is_project_collapsed(&norm) {
            self.collapsed_projects
                .retain(|p| !paths_refer_same_dir(p, &norm));
        } else {
            self.collapsed_projects.insert(norm);
        }
        self.save_prefs();
        cx.notify();
    }

    pub fn resolve_member_agent_session_label(
        &self,
        session_id: &str,
        member_name: &str,
    ) -> String {
        if let Some(set) = self.session_tabs.get(session_id) {
            if let Some(tab) = set.tabs.iter().find(|t| match &t.kind {
                TabKind::AgentCli {
                    member_name: m, ..
                } => m == member_name,
                _ => false,
            }) {
                let title = tab.title.trim();
                if !title.is_empty() {
                    return title.to_string();
                }
            }
        }
        let clean = member_name.trim().trim_start_matches('@');
        if clean.is_empty() {
            "Agent".to_string()
        } else {
            format!("@{clean}")
        }
    }

    /// Expands all project groups, projects, Hive sessions, and inner member groups
    /// in the left sidebar tree.
    pub fn expand_all_sidebar_tree(&mut self, cx: &mut Context<Self>) {
        self.project_add_menu_open = false;
        self.project_group_add_menu_id = None;
        for g in &mut self.prefs.project_groups {
            g.collapsed = false;
        }
        self.collapsed_projects.clear();
        self.collapsed_sessions.clear();
        self.collapsed_abnormal_groups.clear();
        for s in &self.sessions {
            self.expanded_retired_groups.insert(s.id.clone());
        }
        self.save_prefs();
        cx.notify();
    }

    /// Collapses all project groups, projects, Hive sessions, and inner member groups
    /// in the left sidebar tree while keeping ungrouped top-level project rows scannable.
    pub fn collapse_all_sidebar_tree(&mut self, cx: &mut Context<Self>) {
        self.project_add_menu_open = false;
        self.project_group_add_menu_id = None;
        for g in &mut self.prefs.project_groups {
            g.collapsed = true;
        }
        for (root, _) in self.project_groups() {
            let norm = std::fs::canonicalize(&root)
                .unwrap_or_else(|_| PathBuf::from(&root))
                .to_string_lossy()
                .to_string();
            if !self.is_project_collapsed(&norm) {
                self.collapsed_projects.insert(norm);
            }
        }
        for s in &self.sessions {
            self.collapsed_sessions.insert(s.id.clone());
            self.collapsed_abnormal_groups.insert(s.id.clone());
        }
        self.expanded_retired_groups.clear();
        self.save_prefs();
        cx.notify();
    }

    /// Expands all collapsed ancestor groups/projects/sessions of the currently active Agent
    /// session (or focused split pane) and schedules an immediate scroll-into-view in the left tree.
    pub fn locate_active_agent_in_sidebar(&mut self, cx: &mut Context<Self>) {
        self.project_add_menu_open = false;
        self.project_group_add_menu_id = None;
        if !self.sidebar_search_input.read(cx).text().trim().is_empty() {
            self.sidebar_search_input.update(cx, |f, cx| f.clear(cx));
        }

        let key = self.active_tab_key();
        if let Some(set) = self.session_tabs.get_mut(&key) {
            let focused_idx = if set.focused_pane_is_secondary {
                set.resolved_split_right_index()
                    .or_else(|| set.resolved_primary_index())
            } else {
                set.resolved_primary_index()
            }
            .unwrap_or(set.active_index);
            if let Some(tab) = set.tabs.get(focused_idx) {
                match &tab.kind {
                    TabKind::AgentCli { member_name, .. } => {
                        self.active_member_name = member_name.clone();
                        self.plan_focused = false;
                        self.left_focus_is_project = false;
                    }
                    TabKind::Shell {
                        agent_driver: Some(_),
                        ..
                    } => {
                        set.active_index = focused_idx;
                        self.plan_focused = false;
                        self.left_focus_is_project = false;
                    }
                    _ => {}
                }
            }
        }

        let target_sid = self.active_session_id.clone();
        let repo_root = self
            .sessions
            .iter()
            .find(|s| s.id == target_sid)
            .map(|s| s.repo_root.clone())
            .filter(|r| !r.trim().is_empty())
            .unwrap_or_else(|| self.selected_project_root.clone());

        if !repo_root.trim().is_empty() {
            if self
                .prefs
                .hidden_projects
                .iter()
                .any(|h| paths_refer_same_dir(h, &repo_root))
            {
                self.show_hidden_projects = true;
            }
            for g in &mut self.prefs.project_groups {
                if g.projects
                    .iter()
                    .any(|p_root| paths_refer_same_dir(p_root, &repo_root))
                {
                    g.collapsed = false;
                }
            }
            self.collapsed_projects
                .retain(|p| !paths_refer_same_dir(p, &repo_root));
        }

        if !target_sid.is_empty() {
            self.collapsed_sessions.remove(&target_sid);
            let target_member = self.active_member_name.clone();
            if !target_member.is_empty() {
                let members_opt = self
                    .session_status
                    .as_ref()
                    .filter(|st| st.session.id == target_sid)
                    .map(|st| st.members.as_slice())
                    .or_else(|| self.cached_session_members.get(&target_sid).map(Vec::as_slice));
                if let Some(members) = members_opt {
                    if let Some(m) = members.iter().find(|m| m.name == target_member) {
                        if m.is_retired() {
                            self.expanded_retired_groups.insert(target_sid.clone());
                        } else if m.is_abnormal() {
                            self.collapsed_abnormal_groups.remove(&target_sid);
                        }
                    }
                }
            }
        }

        self.pending_locate_sidebar_target = true;
        self.save_prefs();
        cx.notify();
    }

    pub fn toggle_split_pane(&mut self, cx: &mut Context<Self>) {
        let key = self.active_tab_key();
        if self.is_current_split_open() {
            self.close_split_pane(cx);
            return;
        }
        if let Some(set) = self.session_tabs.get_mut(&key) {
            if set.tabs.len() >= 2 {
                let prim = set.resolved_primary_index().unwrap_or(0);
                let sec_idx = if prim + 1 < set.tabs.len() {
                    prim + 1
                } else {
                    0
                };
                if let Some(tid) = set.tabs.get(sec_idx).map(|t| t.id) {
                    set.assign_tab_to_secondary(tid, false);
                }
                cx.notify();
                return;
            }
        }
        self.set_toast("请至少打开 2 个标签页后再开启左右分屏 (⌘D)", false, cx);
    }

    pub fn close_split_pane(&mut self, cx: &mut Context<Self>) {
        let key = self.active_tab_key();
        if let Some(set) = self.session_tabs.get_mut(&key) {
            set.close_secondary_pane();
        }
        self.pending_focus_active_pane = true;
        cx.notify();
    }

    /// Clicking `×` on the right split pane header: closes the right-side preview/file/web tab
    /// (which automatically closes the split pane when empty) when safe, or collapses the split
    /// without killing a live terminal / pinned / unsaved file, then returns focus to the left pane.
    pub fn close_split_right_pane_or_tab(
        &mut self,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let key = self.active_tab_key();
        let right_action = self.session_tabs.get(&key).and_then(|set| {
            let idx = set.resolved_split_right_index()?;
            let tab = set.tabs.get(idx)?;
            let is_pinned = self.pinned_tab_ids.contains(&tab.id);
            let close_tab = !is_pinned
                && match &tab.kind {
                    TabKind::FilePreview { is_dirty, .. } => !*is_dirty,
                    TabKind::Diff { .. } | TabKind::Web { .. } => true,
                    TabKind::AgentCli { .. } | TabKind::Shell { .. } => false,
                };
            Some((idx, close_tab))
        });

        match right_action {
            Some((idx, true)) => {
                self.force_close_tab_at(idx, cx);
            }
            _ => {
                if let Some(set) = self.session_tabs.get_mut(&key) {
                    set.close_secondary_pane();
                }
                cx.notify();
            }
        }
        self.pending_focus_active_pane = false;
        self.focus_active_center_pane(window, cx);
    }

    pub fn toggle_find_bar(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        self.find_bar_open = !self.find_bar_open;
        self.find_match_index = 0;
        if self.find_bar_open {
            self.webview_host.borrow_mut().hide();
            let fh = self.find_query_input.read(cx).focus_handle(cx);
            window.focus(&fh, cx);
            self.sync_active_find_view(cx);
        } else {
            self.clear_all_terminal_search_highlights(cx);
            self.focus_active_center_pane(window, cx);
        }
        cx.notify();
    }

    pub fn close_find_bar(&mut self, cx: &mut Context<Self>) {
        self.find_bar_open = false;
        self.clear_all_terminal_search_highlights(cx);
        self.pending_focus_active_pane = true;
        cx.notify();
    }

    pub(crate) fn step_find_match(&mut self, delta: isize, cx: &mut Context<Self>) {
        let total = self.active_find_match_count(cx);
        if total == 0 {
            self.find_match_index = 0;
            self.sync_active_find_view(cx);
            cx.notify();
            return;
        }
        let cur = self.find_match_index % total;
        let next = ((cur as isize + delta).rem_euclid(total as isize)) as usize;
        self.find_match_index = next;
        self.sync_active_find_view(cx);
        cx.notify();
    }

    pub(crate) fn mark_pane_focused(&mut self, secondary: bool, cx: &mut Context<Self>) {
        let key = self.active_tab_key();
        if let Some(set) = self.session_tabs.get_mut(&key) {
            if set.resolved_split_right_index().is_some()
                && set.focused_pane_is_secondary != secondary
            {
                set.focused_pane_is_secondary = secondary;
                set.rebalance_pane_groups();
                cx.notify();
            }
        }
    }

    #[allow(dead_code)]
    pub(crate) fn cycle_secondary_split_tab(&mut self, delta: isize, cx: &mut Context<Self>) {
        let key = self.active_tab_key();
        let mut next_tid = None;
        if let Some(set) = self.session_tabs.get_mut(&key) {
            if set.tabs.len() < 2 {
                set.split_right_tab_id = None;
                cx.notify();
                return;
            }
            let cur = set.resolved_split_right_index().unwrap_or(0);
            let len = set.tabs.len() as isize;
            let mut next = (cur as isize + delta).rem_euclid(len) as usize;
            if next == set.active_index {
                next = (next as isize + if delta >= 0 { 1 } else { -1 }).rem_euclid(len) as usize;
            }
            let tid = set.tabs.get(next).map(|t| t.id);
            set.split_right_tab_id = tid;
            next_tid = tid;
        }
        if let Some(tid) = next_tid {
            self.touch_tab_activity(tid);
        }
        cx.notify();
    }

    pub(crate) fn code_scroll_handle(&self) -> &ScrollHandle {
        &self.code_scroll_handle
    }

    pub(crate) fn diff_scroll_handle(&self) -> &ScrollHandle {
        &self.diff_scroll_handle
    }

    pub(crate) fn active_find_match_count(&self, cx: &Context<Self>) -> usize {
        let query = self.find_query_input.read(cx).text().trim().to_string();
        if query.is_empty() {
            return 0;
        }
        let key = self.active_tab_key();
        let Some(tab) = self.session_tabs.get(&key).and_then(|s| s.active_tab()) else {
            return 0;
        };
        if self.hibernated_tabs.contains(&tab.id) {
            return 0;
        }
        let q_lower = query.to_lowercase();
        match &tab.kind {
            TabKind::AgentCli {
                terminal: Some(tv), ..
            }
            | TabKind::Shell { terminal: tv, .. } => {
                tv.read(cx).session().search_scrollback(&query).len()
            }
            TabKind::FilePreview {
                ext,
                content,
                markdown_raw,
                ..
            } => match content {
                FilePreviewContent::Code { raw_text, .. } => {
                    if (ext == "csv" || ext == "tsv") && !markdown_raw {
                        let delim = if ext == "tsv" { '\t' } else { ',' };
                        let tbl = center_stage::parse_delimited_table(raw_text, delim, 500, 40);
                        tbl.rows
                            .iter()
                            .filter(|r| {
                                r.iter().any(|cell| cell.to_lowercase().contains(&q_lower))
                            })
                            .count()
                    } else {
                        raw_text
                            .lines()
                            .take(1500)
                            .filter(|l| l.to_lowercase().contains(&q_lower))
                            .count()
                    }
                }
                FilePreviewContent::Markdown { raw_text, .. } => raw_text
                    .lines()
                    .filter(|l| l.to_lowercase().contains(&q_lower))
                    .count(),
                _ => 0,
            },
            TabKind::Diff { lines, .. } => {
                if self.diff_view_mode == DiffViewMode::SideBySide {
                    center_stage::build_side_by_side_diff_rows(lines)
                        .iter()
                        .filter(|row| {
                            !row.is_header
                                && (row.left_text.to_lowercase().contains(&q_lower)
                                    || row.right_text.to_lowercase().contains(&q_lower))
                        })
                        .count()
                } else {
                    lines
                        .iter()
                        .filter(|dl| dl.text.to_lowercase().contains(&q_lower))
                        .count()
                }
            }
            _ => 0,
        }
    }

    fn clear_all_terminal_search_highlights(&mut self, cx: &mut Context<Self>) {
        for set in self.session_tabs.values() {
            for tab in &set.tabs {
                match &tab.kind {
                    TabKind::AgentCli {
                        terminal: Some(tv), ..
                    }
                    | TabKind::Shell { terminal: tv, .. } => {
                        tv.update(cx, |t, cx| t.set_search_highlight(String::new(), None, cx));
                    }
                    _ => {}
                }
            }
        }
    }

    fn sync_active_find_view(&mut self, cx: &mut Context<Self>) {
        let query = self.find_query_input.read(cx).text().trim().to_string();
        self.clear_all_terminal_search_highlights(cx);
        let key = self.active_tab_key();
        // Sync CodeEditorView find highlights if active tab is an editable file
        let active_editor = self
            .session_tabs
            .get(&key)
            .and_then(|s| s.active_tab())
            .and_then(|t| match &t.kind {
                TabKind::FilePreview {
                    editor: Some(ed), ..
                } => Some(ed.clone()),
                _ => None,
            });
        if let Some(ed) = active_editor {
            let q_opt = if self.find_bar_open {
                query.clone()
            } else {
                String::new()
            };
            let hit_line = if !q_opt.is_empty() {
                let q_low = q_opt.to_lowercase();
                let hits: Vec<usize> = ed
                    .read(cx)
                    .text()
                    .lines()
                    .enumerate()
                    .filter(|(_, l)| l.to_lowercase().contains(&q_low))
                    .map(|(i, _)| i + 1)
                    .collect();
                if hits.is_empty() {
                    None
                } else {
                    Some(hits[self.find_match_index % hits.len()])
                }
            } else {
                None
            };
            ed.update(cx, |e, cx| {
                e.set_find_query(q_opt, cx);
                if let Some(ln) = hit_line {
                    e.jump_to_line(ln, cx);
                }
            });
            return;
        }
        if !self.find_bar_open || query.is_empty() {
            return;
        }
        let active_term = self
            .session_tabs
            .get(&key)
            .and_then(|s| s.active_tab())
            .and_then(|t| {
                if self.hibernated_tabs.contains(&t.id) {
                    return None;
                }
                match &t.kind {
                    TabKind::AgentCli {
                        terminal: Some(tv), ..
                    }
                    | TabKind::Shell { terminal: tv, .. } => Some(tv.clone()),
                    _ => None,
                }
            });
        if let Some(tv) = active_term {
            let matches = tv.read(cx).session().search_scrollback(&query);
            let active_match = if matches.is_empty() {
                None
            } else {
                let idx = self.find_match_index % matches.len();
                let m = matches[idx].clone();
                tv.read(cx).session().scroll_to_grid_line(m.grid_line);
                Some(m)
            };
            tv.update(cx, |t, cx| t.set_search_highlight(query, active_match, cx));
            return;
        }

        // Scroll Code or Diff preview smoothly to the currently active matching line.
        let q_lower = query.to_lowercase();
        let scroll_target: Option<(bool, usize)> = self
            .session_tabs
            .get(&key)
            .and_then(|s| s.active_tab())
            .and_then(|tab| match &tab.kind {
                TabKind::FilePreview {
                    content: FilePreviewContent::Code { raw_text, .. },
                    ..
                } => {
                    let hit_lines: Vec<usize> = raw_text
                        .lines()
                        .take(1500)
                        .enumerate()
                        .filter(|(_, l)| l.to_lowercase().contains(&q_lower))
                        .map(|(idx, _)| idx)
                        .collect();
                    if hit_lines.is_empty() {
                        None
                    } else {
                        Some((true, hit_lines[self.find_match_index % hit_lines.len()]))
                    }
                }
                TabKind::Diff { lines, .. } => {
                    let hit_lines: Vec<usize> = if self.diff_view_mode == DiffViewMode::SideBySide {
                        center_stage::build_side_by_side_diff_rows(lines)
                            .iter()
                            .enumerate()
                            .filter(|(_, row)| {
                                !row.is_header
                                    && (row.left_text.to_lowercase().contains(&q_lower)
                                        || row.right_text.to_lowercase().contains(&q_lower))
                            })
                            .map(|(idx, _)| idx)
                            .collect()
                    } else {
                        lines
                            .iter()
                            .enumerate()
                            .filter(|(_, dl)| dl.text.to_lowercase().contains(&q_lower))
                            .map(|(idx, _)| idx)
                            .collect()
                    };
                    if hit_lines.is_empty() {
                        None
                    } else {
                        Some((false, hit_lines[self.find_match_index % hit_lines.len()]))
                    }
                }
                _ => None,
            });

        if let Some((is_code, row_idx)) = scroll_target {
            let y_offset = -((row_idx.saturating_sub(3) as f32) * 19.0);
            if is_code {
                self.code_scroll_handle
                    .set_offset(point(px(0.0), px(y_offset)));
            } else {
                self.diff_scroll_handle
                    .set_offset(point(px(0.0), px(y_offset)));
            }
        }
    }

    fn create_terminal_view(
        &self,
        sess: Arc<TerminalSession>,
        cx: &mut Context<Self>,
    ) -> Entity<TerminalView> {
        let p = self.palette;
        let font_family = self.prefs.terminal_font_family.clone();
        let font_size = self.prefs.terminal_font_size;
        let font_weight = self.prefs.terminal_font_weight;
        let line_height = self.prefs.terminal_line_height;
        let tv = cx.new(|cx| {
            let mut v = TerminalView::new(sess, p, cx);
            v.set_font_config(font_family, font_size, font_weight, line_height, cx);
            v
        });
        cx.subscribe(&tv, |this, source_tv, ev: &TerminalViewEvent, cx| {
            let source_entity_id = source_tv.entity_id();
            let active_key = this.active_tab_key();
            let source_term_tab_id = this.session_tabs.get(&active_key).and_then(|set| {
                set.tabs.iter().find_map(|t| match &t.kind {
                    TabKind::AgentCli {
                        terminal: Some(term_ent),
                        ..
                    }
                    | TabKind::Shell {
                        terminal: term_ent, ..
                    } if term_ent.entity_id() == source_entity_id => Some(t.id),
                    _ => None,
                })
            });

            match ev {
                TerminalViewEvent::Focused => {
                    this.webview_host.borrow().yield_focus_to_parent();
                    let mut dismissed = false;
                    if this.terminal_link_popover.take().is_some() {
                        dismissed = true;
                    }
                    if this.attachments_popover_tab.take().is_some() {
                        dismissed = true;
                    }
                    if this.hovered_attachment_card.take().is_some() {
                        dismissed = true;
                    }
                    if this.resource_popover_open {
                        this.resource_popover_open = false;
                        dismissed = true;
                    }
                    if this.ports_popover_open {
                        this.ports_popover_open = false;
                        dismissed = true;
                    }
                    if this.new_tab_menu_open {
                        this.new_tab_menu_open = false;
                        dismissed = true;
                    }
                    if this.context_menu.take().is_some() {
                        dismissed = true;
                    }
                    if let Some(tid) = source_term_tab_id {
                        let mut focused_member: Option<String> = None;
                        if let Some(set) = this.session_tabs.get_mut(&active_key) {
                            let is_sec = set.secondary_tab_ids.contains(&tid);
                            set.focused_pane_is_secondary = is_sec;
                            if is_sec {
                                set.split_right_tab_id = Some(tid);
                            } else {
                                set.primary_active_tab_id = Some(tid);
                            }
                            if let Some(pos) = set.tabs.iter().position(|t| t.id == tid) {
                                set.active_index = pos;
                                if let TabKind::AgentCli { member_name, .. } = &set.tabs[pos].kind {
                                    focused_member = Some(member_name.clone());
                                }
                            }
                        }
                        if this.mark_agent_tab_read(
                            &active_key,
                            Some(tid),
                            focused_member.as_deref(),
                        ) {
                            dismissed = true;
                        }
                    }
                    if dismissed {
                        cx.notify();
                    }
                }
                TerminalViewEvent::RequestLinkPopover {
                    work_dir,
                    target,
                    anchor,
                } => {
                    this.webview_host.borrow_mut().hide();
                    this.new_tab_menu_open = false;
                    this.project_add_menu_open = false;
                    this.project_group_add_menu_id = None;
                    this.context_menu = None;
                    this.attachments_popover_tab = None;
                    this.hovered_attachment_card = None;
                    this.terminal_link_popover = Some(TerminalLinkPopoverState {
                        source_term_tab_id,
                        work_dir: work_dir.clone(),
                        target: target.clone(),
                        x: f32::from(anchor.x),
                        y: f32::from(anchor.y) + 6.0,
                    });
                    cx.notify();
                }
                TerminalViewEvent::DirectOpenLink {
                    work_dir,
                    target,
                    open_external,
                } => {
                    this.terminal_link_popover = None;
                    this.activate_terminal_link_direct(
                        source_term_tab_id,
                        work_dir,
                        target,
                        *open_external,
                        cx,
                    );
                }
                TerminalViewEvent::AttachmentsAdded { items } => {
                    if let Some(tid) = source_term_tab_id {
                        {
                            let list = this.terminal_attachments.entry(tid).or_default();
                            for att in items {
                                list.retain(|existing| existing.path != att.path);
                                list.insert(0, att.clone());
                            }
                            if list.len() > 24 {
                                list.truncate(24);
                            }
                        }
                        for att in items {
                            if att.kind == TerminalAttachmentKind::Image {
                                let _ = this.get_or_load_attachment_thumb(&att.path);
                            }
                        }
                        if items.len() == 1 {
                            let label = match items[0].kind {
                                TerminalAttachmentKind::Image => "图片",
                                TerminalAttachmentKind::File => "文件",
                            };
                            this.set_toast(
                                format!("已附加{label}至终端: {}", items[0].name),
                                false,
                                cx,
                            );
                        } else if items.len() > 1 {
                            this.set_toast(
                                format!("已附加 {} 个文件/图片至终端", items.len()),
                                false,
                                cx,
                            );
                        }
                    }
                }
            }
        })
        .detach();
        tv
    }

    pub fn close_terminal_link_popover(&mut self, cx: &mut Context<Self>) {
        if self.terminal_link_popover.take().is_some() {
            self.pending_focus_active_pane = true;
            cx.notify();
        }
    }

    pub fn resolve_terminal_link_for_popover(
        &self,
        work_dir: &str,
        raw_path: &str,
    ) -> Option<ResolvedTerminalPath> {
        let repo_root = self
            .active_session()
            .map(|s| s.repo_root.clone())
            .unwrap_or_else(|| self.selected_project_root.clone());
        let extra_dirs = self
            .active_session()
            .map(|s| s.effective_extra_dirs(work_dir))
            .unwrap_or_default();
        resolve_terminal_link_target(work_dir, &repo_root, &extra_dirs, raw_path)
    }

    pub fn open_with_default_app(&mut self, path_or_url: &str, cx: &mut Context<Self>) {
        let trimmed = path_or_url.trim();
        if trimmed.is_empty() {
            return;
        }
        #[cfg(target_os = "macos")]
        {
            let _ = std::process::Command::new("/usr/bin/open")
                .arg(trimmed)
                .spawn();
            self.set_toast("已使用系统默认应用打开", false, cx);
        }
        #[cfg(not(target_os = "macos"))]
        {
            open_external_url(trimmed);
            self.set_toast("已使用默认应用打开", false, cx);
        }
    }

    pub fn locate_directory_in_explorer(&mut self, abs_dir: PathBuf, cx: &mut Context<Self>) {
        let cur_root = self.fs_root_dir.clone();
        let dir_str = abs_dir.to_string_lossy().to_string();
        if !cur_root.is_empty() && path_is_within_root(&dir_str, &cur_root) {
            if let Ok(rel) = abs_dir.strip_prefix(
                std::fs::canonicalize(&cur_root).unwrap_or_else(|_| PathBuf::from(&cur_root)),
            ) {
                let mut acc = PathBuf::new();
                for comp in rel.components() {
                    acc.push(comp);
                    let rel_s = acc.to_string_lossy().to_string();
                    if !rel_s.is_empty() {
                        self.expanded_dirs.insert(rel_s);
                    }
                }
                self.right_collapsed = false;
                self.right_tab = RightInspectorTab::Explorer;
                self.rescan_explorer_entries(cx);
                self.set_toast(format!("已在文件树展开目录: {dir_str}"), false, cx);
                return;
            }
        }
        self.open_with_default_app(&dir_str, cx);
    }

    /// Places the just-opened target tab into the independent RIGHT split pane group while keeping
    /// the originating Agent CLI / Shell terminal on the LEFT primary pane group (`primary_active_tab_id`).
    fn place_target_tab_on_right_of_terminal(
        &mut self,
        source_term_tab_id: Option<u64>,
        target_tab_id: Option<u64>,
        cx: &mut Context<Self>,
    ) {
        let (Some(term_tid), Some(target_tid)) = (source_term_tab_id, target_tab_id) else {
            return;
        };
        if term_tid == target_tid {
            return;
        }
        let key = self.active_tab_key();
        if let Some(set) = self.session_tabs.get_mut(&key) {
            if set.tabs.iter().any(|t| t.id == term_tid)
                && set.tabs.iter().any(|t| t.id == target_tid)
            {
                // Keep originating terminal in primary pane (unless it was already in secondary).
                if !set.secondary_tab_ids.contains(&term_tid) {
                    set.primary_active_tab_id = Some(term_tid);
                }
                set.assign_tab_to_secondary(target_tid, true);
                self.pending_focus_active_pane = true;
                cx.notify();
            }
        }
    }

    pub fn open_file_from_terminal(
        &mut self,
        source_term_tab_id: Option<u64>,
        root_dir: String,
        rel_path: String,
        line: Option<usize>,
        in_right_split: bool,
        cx: &mut Context<Self>,
    ) {
        if let Some(ln) = line {
            self.open_file_at_line(root_dir, rel_path, ln, cx);
        } else {
            self.open_file_tab(root_dir, rel_path, cx);
        }
        let key = self.active_tab_key();
        let target_tid = self
            .session_tabs
            .get(&key)
            .and_then(|s| s.active_tab())
            .map(|t| t.id);
        if in_right_split {
            self.place_target_tab_on_right_of_terminal(source_term_tab_id, target_tid, cx);
        } else if let Some(set) = self.session_tabs.get_mut(&key) {
            if set.split_right_tab_id == target_tid {
                set.split_right_tab_id = None;
            }
            cx.notify();
        }
    }

    pub fn open_web_from_terminal(
        &mut self,
        source_term_tab_id: Option<u64>,
        url: String,
        in_right_split: bool,
        cx: &mut Context<Self>,
    ) {
        self.open_web_tab(url, None, false, cx);
        let key = self.active_tab_key();
        let target_tid = self
            .session_tabs
            .get(&key)
            .and_then(|s| s.active_tab())
            .map(|t| t.id);
        if in_right_split {
            self.place_target_tab_on_right_of_terminal(source_term_tab_id, target_tid, cx);
        } else if let Some(set) = self.session_tabs.get_mut(&key) {
            if set.split_right_tab_id == target_tid {
                set.split_right_tab_id = None;
            }
            cx.notify();
        }
    }

    pub fn activate_terminal_link_direct(
        &mut self,
        source_term_tab_id: Option<u64>,
        work_dir: &str,
        target: &TerminalLinkTarget,
        open_external: bool,
        cx: &mut Context<Self>,
    ) {
        match target {
            TerminalLinkTarget::Url(url) => {
                if open_external {
                    open_external_url(url);
                } else {
                    self.open_web_from_terminal(source_term_tab_id, url.clone(), true, cx);
                }
            }
            TerminalLinkTarget::File {
                raw_path, line, ..
            } => match self.resolve_terminal_link_for_popover(work_dir, raw_path) {
                Some(ResolvedTerminalPath::File { root_dir, rel_path }) => {
                    if open_external {
                        let abs = Path::new(&root_dir)
                            .join(&rel_path)
                            .to_string_lossy()
                            .to_string();
                        self.open_with_default_app(&abs, cx);
                    } else {
                        self.open_file_from_terminal(
                            source_term_tab_id,
                            root_dir,
                            rel_path,
                            *line,
                            true,
                            cx,
                        );
                    }
                }
                Some(ResolvedTerminalPath::Directory(abs_dir)) => {
                    if open_external {
                        let s = abs_dir.to_string_lossy().to_string();
                        self.open_with_default_app(&s, cx);
                    } else {
                        self.locate_directory_in_explorer(abs_dir, cx);
                    }
                }
                None => {
                    self.set_toast(format!("未找到目标文件或目录: {raw_path}"), true, cx);
                }
            },
        }
    }

    /// Background idle PTY reaper:
    /// NEVER kills open Agent CLI sessions (`TabKind::AgentCli` or standalone agent `TabKind::Shell`)
    /// so switching back after hours preserves the exact live process and full terminal screen buffer.
    /// Only applies to plain Shell tabs when the user explicitly configures `idle_terminal_sleep_mins > 0`,
    /// saving a screen snapshot beforehand so waking restores prior terminal history cleanly.
    fn sweep_idle_terminals(&mut self, cx: &mut Context<Self>) {
        let sleep_mins = self.prefs.idle_terminal_sleep_mins;
        if sleep_mins == 0 {
            return;
        }
        let active_key = self.active_tab_key();
        let mut protected_tab_ids: HashSet<u64> = HashSet::new();
        if let Some(set) = self.session_tabs.get(&active_key) {
            if let Some(t) = set.active_tab() {
                protected_tab_ids.insert(t.id);
            }
            if let Some(sec_idx) = set.resolved_split_right_index() {
                if let Some(t) = set.tabs.get(sec_idx) {
                    protected_tab_ids.insert(t.id);
                }
            }
        }

        let now = Instant::now();
        let mut newly_hibernated = 0usize;

        for set in self.session_tabs.values_mut() {
            for tab in &mut set.tabs {
                if self.hibernated_tabs.contains(&tab.id) {
                    continue;
                }
                let is_protected = protected_tab_ids.contains(&tab.id);
                let tab_idle_opt = self
                    .last_tab_activity
                    .get(&tab.id)
                    .map(|t| now.saturating_duration_since(*t));

                if let TabKind::Shell {
                    terminal,
                    agent_driver: None,
                    ..
                } = &mut tab.kind
                {
                    let sess = terminal.read(cx).session().clone();
                    if !sess.is_alive() {
                        continue;
                    }
                    let pty_idle = sess.last_activity_age();
                    let effective_idle = tab_idle_opt.unwrap_or(pty_idle).min(pty_idle);
                    if should_hibernate_idle_tab(is_protected, false, effective_idle, sleep_mins) {
                        let snap = sess.export_plain_snapshot(180);
                        if !snap.is_empty() {
                            self.hibernated_snapshots.insert(tab.id, snap);
                        }
                        sess.close();
                        self.hibernated_tabs.insert(tab.id);
                        newly_hibernated += 1;
                    }
                }
            }
        }
        if newly_hibernated > 0 {
            cx.notify();
        }
    }

    pub fn toggle_diff_view_mode(&mut self, cx: &mut Context<Self>) {
        self.diff_view_mode = match self.diff_view_mode {
            DiffViewMode::Unified => DiffViewMode::SideBySide,
            DiffViewMode::SideBySide => DiffViewMode::Unified,
        };
        cx.notify();
    }

    pub fn touch_tab_activity(&mut self, tab_id: u64) {
        self.last_tab_activity.insert(tab_id, Instant::now());
    }

    pub fn wake_hibernated_tab(
        &mut self,
        tab_id: u64,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        self.hibernated_tabs.remove(&tab_id);
        let saved_snap = self.hibernated_snapshots.remove(&tab_id);
        self.touch_tab_activity(tab_id);
        let key = self.active_tab_key();
        let target_info = self.session_tabs.get(&key).and_then(|set| {
            set.tabs.iter().find(|t| t.id == tab_id).map(|t| match &t.kind {
                TabKind::AgentCli { member_name, .. } => {
                    (true, member_name.clone(), None, None, t.title.clone())
                }
                TabKind::Shell {
                    work_dir,
                    agent_driver,
                    native_session_id,
                    ..
                } => (
                    false,
                    work_dir.clone(),
                    agent_driver.clone(),
                    native_session_id.clone(),
                    t.title.clone(),
                ),
                _ => (false, String::new(), None, None, String::new()),
            })
        });
        match target_info {
            Some((true, member_name, _, _, _)) if !member_name.is_empty() => {
                self.launch_or_stop_agent_terminal(&member_name, window, cx);
            }
            Some((false, work_dir, Some(driver_id), native_sid, title)) if !work_dir.is_empty() => {
                let extra_dirs = self
                    .active_session()
                    .map(|s| s.effective_extra_dirs(&work_dir))
                    .unwrap_or_default();
                let sid = self.active_session_id.clone();
                match TerminalSession::spawn_standalone_agent_cli(
                    &self.daemon,
                    &sid,
                    &driver_id,
                    native_sid.as_deref(),
                    title,
                    &work_dir,
                    &extra_dirs,
                    &self.prefs,
                    100,
                    30,
                ) {
                    Ok(sess) => {
                        let hosted_pty_id = sess.pty_id().map(str::to_string);
                        if let Some(snap) = saved_snap.as_deref() {
                            sess.inject_history_seed(snap);
                        }
                        let tv = self.create_terminal_view(sess, cx);
                        self.webview_host.borrow().yield_focus_to_parent();
                        let fh = tv.read(cx).focus_handle(cx);
                        window.focus(&fh, cx);
                        if let Some(set) = self.session_tabs.get_mut(&key) {
                            for tab in &mut set.tabs {
                                if tab.id == tab_id {
                                    if let TabKind::Shell { terminal, .. } = &mut tab.kind {
                                        terminal.read(cx).session().close();
                                        *terminal = tv.clone();
                                    }
                                }
                            }
                        }
                        if let Some(pid) = hosted_pty_id {
                            self.tab_pty_ids.insert(tab_id, pid);
                        } else {
                            self.tab_pty_ids.remove(&tab_id);
                        }
                        self.save_prefs();
                        self.set_toast(
                            format!("已唤醒休眠 {} 会话", agent_display_name(&driver_id)),
                            false,
                            cx,
                        );
                    }
                    Err(err) => {
                        self.set_toast(format!("唤醒智能体会话失败: {err}"), true, cx);
                    }
                }
            }
            Some((false, work_dir, None, _, _)) if !work_dir.is_empty() => {
                match TerminalSession::spawn_shell_hosted(
                    Some(self.daemon.hive_home()),
                    &work_dir,
                    Some(&self.prefs),
                    100,
                    30,
                ) {
                    Ok(sess) => {
                        let hosted_pty_id = sess.pty_id().map(str::to_string);
                        if let Some(snap) = saved_snap.as_deref() {
                            sess.inject_history_seed(snap);
                        }
                        let tv = self.create_terminal_view(sess, cx);
                        self.webview_host.borrow().yield_focus_to_parent();
                        let fh = tv.read(cx).focus_handle(cx);
                        window.focus(&fh, cx);
                        if let Some(set) = self.session_tabs.get_mut(&key) {
                            for tab in &mut set.tabs {
                                if tab.id == tab_id {
                                    if let TabKind::Shell { terminal, .. } = &mut tab.kind {
                                        terminal.read(cx).session().close();
                                        *terminal = tv.clone();
                                    }
                                }
                            }
                        }
                        if let Some(pid) = hosted_pty_id {
                            self.tab_pty_ids.insert(tab_id, pid);
                        } else {
                            self.tab_pty_ids.remove(&tab_id);
                        }
                        self.save_prefs();
                        self.set_toast("已唤醒休眠 Shell 终端", false, cx);
                    }
                    Err(err) => {
                        self.set_toast(format!("唤醒 Shell 终端失败: {err}"), true, cx);
                    }
                }
            }
            _ => {}
        }
        cx.notify();
    }

    pub fn refresh_listening_ports(&mut self, cx: &mut Context<Self>) {
        cx.spawn(async move |this, cx| {
            let ports = cx
                .background_executor()
                .spawn(async move { scan_local_listening_ports() })
                .await;
            let _ = this.update(cx, |app, cx| {
                app.listening_ports = ports;
                cx.notify();
            });
        })
        .detach();
    }

    pub fn create_project_group(
        &mut self,
        name: String,
        projects: Vec<String>,
        cx: &mut Context<Self>,
    ) {
        let trimmed = name.trim().to_string();
        if trimmed.is_empty() {
            return;
        }
        let id = format!(
            "grp_{}",
            std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .map(|d| d.as_millis())
                .unwrap_or(0)
        );
        self.prefs.project_groups.push(ProjectGroup {
            id,
            name: trimmed.clone(),
            projects,
            collapsed: false,
        });
        self.save_prefs();
        self.set_toast(format!("已创建项目组: {trimmed}"), false, cx);
        cx.notify();
    }

    pub fn toggle_project_group_collapsed(&mut self, group_id: &str, cx: &mut Context<Self>) {
        if let Some(g) = self
            .prefs
            .project_groups
            .iter_mut()
            .find(|g| g.id == group_id)
        {
            g.collapsed = !g.collapsed;
            self.save_prefs();
            cx.notify();
        }
    }

    pub fn assign_project_to_group(
        &mut self,
        repo_root: &str,
        group_id: Option<&str>,
        cx: &mut Context<Self>,
    ) {
        let norm = std::fs::canonicalize(repo_root)
            .unwrap_or_else(|_| PathBuf::from(repo_root))
            .to_string_lossy()
            .to_string();
        for g in &mut self.prefs.project_groups {
            g.projects.retain(|p| !paths_refer_same_dir(p, &norm));
        }
        if let Some(gid) = group_id {
            if let Some(g) = self.prefs.project_groups.iter_mut().find(|g| g.id == gid) {
                if !g.projects.iter().any(|p| paths_refer_same_dir(p, &norm)) {
                    g.projects.push(norm);
                }
            }
        }
        self.save_prefs();
        cx.notify();
    }

    pub fn toggle_hide_project(&mut self, repo_root: &str, cx: &mut Context<Self>) {
        if let Some(pos) = self
            .prefs
            .hidden_projects
            .iter()
            .position(|p| p == repo_root)
        {
            self.prefs.hidden_projects.remove(pos);
        } else {
            self.prefs.hidden_projects.push(repo_root.to_string());
        }
        self.save_prefs();
        cx.notify();
    }

    pub fn rescan_explorer_entries(&mut self, cx: &mut Context<Self>) {
        let root_dir = if self.git_context.work_dir.is_empty() {
            self.current_work_dir()
        } else {
            self.git_context.work_dir.clone()
        };
        if self.fs_root_dir != root_dir {
            self.fs_root_dir = root_dir.clone();
            self.expanded_dirs.clear();
            self.fs_search_entries.clear();
        }
        self.fs_entries =
            scan_file_tree_with_expanded(Path::new(&root_dir), &self.expanded_dirs, self.show_hidden_files);
        let q = self.file_filter_input.read(cx).text().trim().to_string();
        if q.is_empty() {
            self.fs_search_entries.clear();
        } else {
            self.fs_search_entries =
                scan_file_tree_for_search(Path::new(&root_dir), &q, self.show_hidden_files);
        }
        cx.notify();
    }

    pub fn toggle_explorer_dir(&mut self, rel_path: String, cx: &mut Context<Self>) {
        if !self.expanded_dirs.remove(&rel_path) {
            self.expanded_dirs.insert(rel_path);
        }
        self.rescan_explorer_entries(cx);
    }

    pub fn collapse_all_explorer_dirs(&mut self, cx: &mut Context<Self>) {
        self.expanded_dirs.clear();
        self.rescan_explorer_entries(cx);
    }

    pub fn expand_top_level_explorer_dirs(&mut self, cx: &mut Context<Self>) {
        let top_dirs: Vec<String> = self
            .fs_entries
            .iter()
            .filter(|e| e.is_dir && e.depth == 0)
            .map(|e| e.rel_path.clone())
            .collect();
        for d in top_dirs {
            self.expanded_dirs.insert(d);
        }
        self.rescan_explorer_entries(cx);
    }

    pub fn refresh_agent_history_async(&mut self, cx: &mut Context<Self>) {
        if self.agent_history_loading {
            return;
        }
        self.agent_history_loading = true;
        let home_dir = std::env::var("HOME")
            .map(PathBuf::from)
            .unwrap_or_else(|_| PathBuf::from("."));
        let daemon = self.daemon.clone();
        let session_ids: Vec<String> = self.sessions.iter().map(|s| s.id.clone()).collect();
        let fallback_status = self.session_status.clone();
        cx.notify();

        cx.spawn(async move |this, cx| {
            let (entries, fetched_members, global_bindings) = cx
                .background_executor()
                .spawn(async move {
                    let mut all_members_map: HashMap<String, Vec<Member>> = HashMap::new();
                    let mut hive_members: Vec<(String, String, String)> = Vec::new();
                    let global_bindings = daemon
                        .list_agent_session_bindings("", "")
                        .unwrap_or_default();

                    for sid in &session_ids {
                        if let Ok(mut st) = daemon.session_status(sid) {
                            sort_members_for_display(&mut st.members);
                            for m in &st.members {
                                if !m.native_session_id.trim().is_empty() {
                                    hive_members.push((
                                        st.session.id.clone(),
                                        m.name.clone(),
                                        m.native_session_id.clone(),
                                    ));
                                }
                            }
                            all_members_map.insert(st.session.id.clone(), st.members);
                        }
                    }
                    if all_members_map.is_empty() {
                        if let Some(st) = fallback_status {
                            for m in &st.members {
                                if !m.native_session_id.trim().is_empty() {
                                    hive_members.push((
                                        st.session.id.clone(),
                                        m.name.clone(),
                                        m.native_session_id.clone(),
                                    ));
                                }
                            }
                            all_members_map.insert(st.session.id.clone(), st.members);
                        }
                    }

                    let mut entries = scan_agent_history_local(&home_dir, &hive_members);
                    apply_global_bindings_to_history(&mut entries, &global_bindings);
                    (entries, all_members_map, global_bindings)
                })
                .await;
            let _ = this.update(cx, |app, cx| {
                for (sid, members) in fetched_members {
                    app.cached_session_members.insert(sid, members);
                }
                if !global_bindings.is_empty() {
                    app.global_agent_bindings = global_bindings;
                }
                app.agent_history = entries;
                app.agent_history_loading = false;
                app.reconcile_live_agent_tab_identities(cx);
                cx.notify();
            });
        })
        .detach();
    }

    pub fn ensure_tab_uid(&mut self, tab_id: u64) -> String {
        self.tab_uids
            .entry(tab_id)
            .or_insert_with(generate_tab_uid)
            .clone()
    }

    /// Aggregates every native CLI session ID already claimed anywhere across SQLite global bindings,
    /// cached/active Hive members, open tabs, and persisted session tabs so unbound tabs can never
    /// hijack an already-owned conversation across projects or sessions.
    pub fn collect_all_bound_native_session_ids(&self) -> HashSet<String> {
        let mut bound_ids: HashSet<String> = HashSet::new();
        for b in &self.global_agent_bindings {
            let n = b.native_session_id.trim();
            if !n.is_empty() {
                bound_ids.insert(n.to_string());
            }
        }
        for members in self.cached_session_members.values() {
            for m in members {
                let n = m.native_session_id.trim();
                if !n.is_empty() {
                    bound_ids.insert(n.to_string());
                }
            }
        }
        if let Some(st) = &self.session_status {
            for m in &st.members {
                let n = m.native_session_id.trim();
                if !n.is_empty() {
                    bound_ids.insert(n.to_string());
                }
            }
        }
        for set in self.session_tabs.values() {
            for tab in &set.tabs {
                match &tab.kind {
                    TabKind::AgentCli {
                        native_session_id: Some(id),
                        ..
                    }
                    | TabKind::Shell {
                        native_session_id: Some(id),
                        ..
                    } if !id.trim().is_empty() => {
                        bound_ids.insert(id.trim().to_string());
                    }
                    _ => {}
                }
            }
        }
        for saved in self.prefs.session_tabs.values() {
            for desc in &saved.tabs {
                match desc {
                    SavedTabDescriptor::Agent {
                        native_session_id: Some(id),
                        ..
                    }
                    | SavedTabDescriptor::Shell {
                        native_session_id: Some(id),
                        ..
                    } if !id.trim().is_empty() => {
                        bound_ids.insert(id.trim().to_string());
                    }
                    _ => {}
                }
            }
        }
        bound_ids
    }

    pub fn has_unbound_live_agent_tabs(&self, cx: &Context<Self>) -> bool {
        self.session_tabs.values().any(|set| {
            set.tabs.iter().any(|tab| match &tab.kind {
                TabKind::Shell {
                    agent_driver: Some(_),
                    native_session_id: None,
                    terminal,
                    ..
                } => terminal.read(cx).session().is_alive(),
                TabKind::AgentCli {
                    terminal: Some(tv),
                    native_session_id: None,
                    ..
                } => tv.read(cx).session().is_alive(),
                _ => false,
            })
        })
    }

    /// Automatically discovers and binds newly created native CLI conversation UUIDs to open
    /// standalone Agent tabs and interactive AgentCli role tabs, mirroring persistent session
    /// identity tracking so restarts always `--resume` the exact same conversation.
    pub fn reconcile_live_agent_tab_identities(&mut self, cx: &mut Context<Self>) {
        if self.agent_history.is_empty() {
            return;
        }
        let mut bound_ids = self.collect_all_bound_native_session_ids();

        let mut any_changed = false;
        let mut pending_checkins: Vec<(String, String, String, String)> = Vec::new();
        let mut pending_tab_claims: Vec<(String, String, String, String, String, String)> =
            Vec::new();
        let history = self.agent_history.clone();

        for (sid, set) in &mut self.session_tabs {
            let sess_members = self
                .cached_session_members
                .get(sid)
                .cloned()
                .or_else(|| {
                    self.session_status
                        .as_ref()
                        .filter(|st| &st.session.id == sid)
                        .map(|st| st.members.clone())
                })
                .unwrap_or_default();
            let sess_root = self
                .sessions
                .iter()
                .find(|s| &s.id == sid)
                .map(|s| s.repo_root.clone())
                .unwrap_or_default();

            for tab in &mut set.tabs {
                match &mut tab.kind {
                    TabKind::Shell {
                        work_dir,
                        terminal,
                        agent_driver: Some(drv),
                        native_session_id,
                        started_at,
                    } if native_session_id.is_none() && terminal.read(cx).session().is_alive() => {
                        if let Some(matched) = match_unbound_agent_tab_session_id(
                            drv,
                            work_dir,
                            *started_at,
                            &tab.title,
                            false,
                            &bound_ids,
                            &history,
                        ) {
                            bound_ids.insert(matched.session_id.clone());
                            *native_session_id = Some(matched.session_id.clone());
                            let tab_uid = self
                                .tab_uids
                                .entry(tab.id)
                                .or_insert_with(generate_tab_uid)
                                .clone();
                            if !sid.is_empty() && sid != "__default__" {
                                self.session_resumed_native_ids
                                    .entry(sid.clone())
                                    .or_default()
                                    .insert(matched.session_id.clone());
                                pending_tab_claims.push((
                                    drv.clone(),
                                    matched.session_id.clone(),
                                    sid.clone(),
                                    tab_uid,
                                    sess_root.clone(),
                                    work_dir.clone(),
                                ));
                            }
                            any_changed = true;
                        }
                    }
                    TabKind::AgentCli {
                        member_name,
                        terminal: Some(tv),
                        native_session_id,
                        started_at,
                    } if native_session_id.is_none() && tv.read(cx).session().is_alive() => {
                        if let Some(mem) = sess_members.iter().find(|m| m.name == *member_name) {
                            if !mem.native_session_id.trim().is_empty() {
                                *native_session_id = Some(mem.native_session_id.trim().to_string());
                                any_changed = true;
                                continue;
                            }
                            let wd = mem.effective_work_dir(&sess_root);
                            if let Some(matched) = match_unbound_agent_tab_session_id(
                                &mem.driver,
                                &wd,
                                *started_at,
                                &tab.title,
                                false,
                                &bound_ids,
                                &history,
                            ) {
                                bound_ids.insert(matched.session_id.clone());
                                *native_session_id = Some(matched.session_id.clone());
                                if !mem.checkin_token.trim().is_empty() {
                                    pending_checkins.push((
                                        sid.clone(),
                                        mem.name.clone(),
                                        mem.checkin_token.clone(),
                                        matched.session_id.clone(),
                                    ));
                                }
                                any_changed = true;
                            }
                        }
                    }
                    _ => {}
                }
            }
        }

        if any_changed {
            self.save_prefs();
        }
        if !pending_checkins.is_empty() || !pending_tab_claims.is_empty() {
            let daemon = self.daemon.clone();
            cx.background_executor()
                .spawn(async move {
                    for (sid, mname, token, native_id) in pending_checkins {
                        let _ = daemon.checkin_native_session(&sid, &mname, &token, &native_id);
                    }
                    for (drv, native_id, sid, tab_uid, repo_root, work_dir) in pending_tab_claims {
                        let _ = daemon.claim_agent_session(
                            &drv,
                            &native_id,
                            &sid,
                            "standalone_tab",
                            &tab_uid,
                            &repo_root,
                            &work_dir,
                        );
                    }
                })
                .detach();
        }
    }

    /// Resolves the native CLI conversation/session ID associated with a Hive member
    /// (`@coord`, `@scout`, `@builder`, Solo lead, etc.) across live tabs, active/cached
    /// daemon snapshots, saved tab descriptors, and direct daemon fallback.
    pub fn resolve_member_native_session_id(
        &mut self,
        session_id: &str,
        member_name: &str,
        cx: &mut Context<Self>,
    ) -> Option<String> {
        self.reconcile_live_agent_tab_identities(cx);

        if let Some(set) = self.session_tabs.get(session_id) {
            for tab in &set.tabs {
                if let TabKind::AgentCli {
                    member_name: m,
                    native_session_id: Some(nid),
                    ..
                } = &tab.kind
                {
                    let trimmed = nid.trim();
                    if m == member_name && !trimmed.is_empty() {
                        return Some(trimmed.to_string());
                    }
                }
            }
        }

        if let Some(st) = &self.session_status {
            if st.session.id == session_id {
                if let Some(id) = find_member_native_session_id_in_slice(&st.members, member_name) {
                    return Some(id);
                }
            }
        }

        if let Some(members) = self.cached_session_members.get(session_id) {
            if let Some(id) = find_member_native_session_id_in_slice(members, member_name) {
                return Some(id);
            }
        }

        if let Some(saved) = self.prefs.session_tabs.get(session_id) {
            if let Some(id) = find_saved_member_native_session_id(&saved.tabs, member_name) {
                return Some(id);
            }
        }

        if !session_id.is_empty() {
            if let Ok(mut st) = self.daemon.session_status(session_id) {
                sort_members_for_display(&mut st.members);
                let found = find_member_native_session_id_in_slice(&st.members, member_name);
                self.cached_session_members
                    .insert(session_id.to_string(), st.members);
                if found.is_some() {
                    return found;
                }
            }
        }

        None
    }

    /// Resolves the native CLI conversation/session ID associated with a mounted standalone Agent
    /// tab (`TabKind::Shell { agent_driver: Some(_), .. }`) across live tabs and saved tabs.
    pub fn resolve_mounted_agent_native_session_id(
        &mut self,
        session_id: &str,
        tab_id: Option<u64>,
        saved_idx: usize,
        cx: &mut Context<Self>,
    ) -> Option<String> {
        self.reconcile_live_agent_tab_identities(cx);

        if let Some(set) = self.session_tabs.get(session_id) {
            let tab = tab_id
                .and_then(|tid| set.tabs.iter().find(|t| t.id == tid))
                .or_else(|| set.tabs.get(saved_idx));
            if let Some(tab) = tab {
                if let TabKind::Shell {
                    native_session_id: Some(nid),
                    ..
                } = &tab.kind
                {
                    let trimmed = nid.trim();
                    if !trimmed.is_empty() {
                        return Some(trimmed.to_string());
                    }
                }
            }
        }

        if let Some(saved) = self.prefs.session_tabs.get(session_id) {
            if let Some(id) = find_saved_mounted_agent_native_session_id(&saved.tabs, saved_idx) {
                return Some(id);
            }
        }

        None
    }

    /// Copies a Hive Session ID (`hs_...`) to the system clipboard and displays a confirmation toast.
    pub fn copy_hive_session_id(&mut self, session_id: &str, cx: &mut Context<Self>) {
        let trimmed = session_id.trim();
        if trimmed.is_empty() {
            self.set_toast("当前会话 ID 为空，无法复制", false, cx);
            return;
        }
        cx.write_to_clipboard(ClipboardItem::new_string(trimmed.to_string()));
        self.set_toast(format!("已复制 Hive 会话 ID: {trimmed}"), false, cx);
    }

    /// Copies the native Agent CLI session ID of a Hive member, falling back to an on-demand
    /// background scan of local native CLI histories when not yet bound in memory.
    pub fn copy_member_native_session_id(
        &mut self,
        session_id: String,
        member_name: String,
        cx: &mut Context<Self>,
    ) {
        if let Some(nid) = self.resolve_member_native_session_id(&session_id, &member_name, cx) {
            cx.write_to_clipboard(ClipboardItem::new_string(nid.clone()));
            self.set_toast(
                format!("已复制 @{member_name} 智能体会话 ID: {nid}"),
                false,
                cx,
            );
            return;
        }

        let home_dir = std::env::var("HOME")
            .map(PathBuf::from)
            .unwrap_or_else(|_| PathBuf::from("."));
        let daemon = self.daemon.clone();
        let sid_bg = session_id.clone();

        cx.spawn(async move |this, cx| {
            let (entries, refreshed_members) = cx
                .background_executor()
                .spawn(async move {
                    let mut hive_members: Vec<(String, String, String)> = Vec::new();
                    let refreshed = if !sid_bg.is_empty() {
                        daemon.session_status(&sid_bg).ok().map(|mut st| {
                            sort_members_for_display(&mut st.members);
                            for m in &st.members {
                                if !m.native_session_id.trim().is_empty() {
                                    hive_members.push((
                                        st.session.id.clone(),
                                        m.name.clone(),
                                        m.native_session_id.clone(),
                                    ));
                                }
                            }
                            st.members
                        })
                    } else {
                        None
                    };
                    let entries = scan_agent_history_local(&home_dir, &hive_members);
                    (entries, refreshed)
                })
                .await;

            let _ = this.update(cx, |app, cx| {
                if let Some(members) = refreshed_members {
                    app.cached_session_members
                        .insert(session_id.clone(), members);
                }
                if !entries.is_empty() {
                    app.agent_history = entries;
                }
                if let Some(nid) =
                    app.resolve_member_native_session_id(&session_id, &member_name, cx)
                {
                    cx.write_to_clipboard(ClipboardItem::new_string(nid.clone()));
                    app.set_toast(
                        format!("已复制 @{member_name} 智能体会话 ID: {nid}"),
                        false,
                        cx,
                    );
                } else {
                    app.set_toast(
                        format!(
                            "@{member_name} 尚未生成原生智能体会话 ID（启动并对话后即可复制）"
                        ),
                        false,
                        cx,
                    );
                }
            });
        })
        .detach();
    }

    /// Copies the native Agent CLI session ID of a mounted standalone Agent tab, falling back to
    /// an on-demand local history scan if the conversation UUID was just created.
    pub fn copy_mounted_agent_native_session_id(
        &mut self,
        session_id: String,
        tab_id: Option<u64>,
        saved_idx: usize,
        cx: &mut Context<Self>,
    ) {
        if let Some(nid) =
            self.resolve_mounted_agent_native_session_id(&session_id, tab_id, saved_idx, cx)
        {
            cx.write_to_clipboard(ClipboardItem::new_string(nid.clone()));
            self.set_toast(format!("已复制智能体会话 ID: {nid}"), false, cx);
            return;
        }

        let home_dir = std::env::var("HOME")
            .map(PathBuf::from)
            .unwrap_or_else(|_| PathBuf::from("."));

        cx.spawn(async move |this, cx| {
            let entries = cx
                .background_executor()
                .spawn(async move { scan_agent_history_local(&home_dir, &[]) })
                .await;

            let _ = this.update(cx, |app, cx| {
                if !entries.is_empty() {
                    app.agent_history = entries;
                }
                if let Some(nid) = app.resolve_mounted_agent_native_session_id(
                    &session_id,
                    tab_id,
                    saved_idx,
                    cx,
                ) {
                    cx.write_to_clipboard(ClipboardItem::new_string(nid.clone()));
                    app.set_toast(format!("已复制智能体会话 ID: {nid}"), false, cx);
                } else {
                    app.set_toast(
                        "当前智能体会话尚未生成会话 ID（发送首条消息后即可复制）",
                        false,
                        cx,
                    );
                }
            });
        })
        .detach();
    }

    /// Returns the lead member name for a Solo Hive Session so the Session context menu can also
    /// offer direct one-click copying of its underlying native Agent session ID.
    pub fn resolve_solo_lead_member_name(&self, session_id: &str) -> Option<String> {
        let is_solo = self
            .sessions
            .iter()
            .find(|s| s.id == session_id)
            .map(|s| s.is_solo())
            .or_else(|| {
                self.session_status
                    .as_ref()
                    .filter(|st| st.session.id == session_id)
                    .map(|st| st.session.is_solo())
            })
            .unwrap_or(false);
        if !is_solo {
            return None;
        }
        let members = self
            .session_status
            .as_ref()
            .filter(|st| st.session.id == session_id)
            .map(|st| st.members.as_slice())
            .or_else(|| {
                self.cached_session_members
                    .get(session_id)
                    .map(Vec::as_slice)
            });
        Some(select_solo_lead_member_name(members.unwrap_or(&[])))
    }

    fn tab_snapshot_path(&self, session_id: &str, tab_index: usize) -> PathBuf {
        let safe_sid: String = session_id
            .chars()
            .map(|c| {
                if c.is_ascii_alphanumeric() || c == '_' || c == '-' {
                    c
                } else {
                    '_'
                }
            })
            .collect();
        self.daemon
            .hive_home()
            .join("tab-snapshots")
            .join(format!("{safe_sid}_{tab_index}.txt"))
    }

    /// Writes lightweight plain-text screen snapshots for open terminal tabs to
    /// `~/.hive/tab-snapshots/` so restarting Hive Desktop preserves visible prior output.
    pub fn persist_live_tab_snapshots(&self, cx: &Context<Self>) {
        let dir = self.daemon.hive_home().join("tab-snapshots");
        let _ = std::fs::create_dir_all(&dir);
        for (sid, set) in &self.session_tabs {
            for (idx, tab) in set.tabs.iter().enumerate() {
                let sess_opt = match &tab.kind {
                    TabKind::AgentCli {
                        terminal: Some(tv), ..
                    }
                    | TabKind::Shell { terminal: tv, .. } => Some(tv.read(cx).session().clone()),
                    _ => None,
                };
                if let Some(sess) = sess_opt {
                    let snap = sess.export_plain_snapshot(160);
                    if !snap.trim().is_empty() {
                        let capped: String = if snap.len() > 32 * 1024 {
                            let start = snap.len() - 32 * 1024;
                            let mut idx_b = start;
                            while idx_b < snap.len() && !snap.is_char_boundary(idx_b) {
                                idx_b += 1;
                            }
                            snap[idx_b..].to_string()
                        } else {
                            snap
                        };
                        let path = self.tab_snapshot_path(sid, idx);
                        let _ = std::fs::write(&path, capped.as_bytes());
                    }
                }
            }
        }
    }

    fn load_tab_snapshot(&self, session_id: &str, tab_index: usize) -> Option<String> {
        let path = self.tab_snapshot_path(session_id, tab_index);
        std::fs::read_to_string(path)
            .ok()
            .map(|s| s.trim().to_string())
            .filter(|s| !s.is_empty())
    }

    pub fn toggle_expand_history_entry(
        &mut self,
        entry: &AgentHistoryEntry,
        cx: &mut Context<Self>,
    ) {
        let key = history_entry_key(&entry.driver, &entry.session_id);
        if self.expanded_history_key.as_deref() == Some(&key) {
            self.expanded_history_key = None;
            cx.notify();
            return;
        }
        self.expanded_history_key = Some(key.clone());
        if !self.history_detail_cache.contains_key(&key) {
            let home_dir = std::env::var("HOME")
                .map(PathBuf::from)
                .unwrap_or_else(|_| PathBuf::from("."));
            let detail = load_session_detail_preview(&home_dir, entry);
            self.history_detail_cache.insert(key, detail);
        }
        cx.notify();
    }

    pub fn toggle_star_history_entry(&mut self, key: String, cx: &mut Context<Self>) {
        if let Some(pos) = self.prefs.starred_sessions.iter().position(|k| k == &key) {
            self.prefs.starred_sessions.remove(pos);
        } else {
            self.prefs.starred_sessions.push(key);
        }
        self.save_prefs();
        cx.notify();
    }

    pub fn resume_agent_history_entry(
        &mut self,
        entry: AgentHistoryEntry,
        force_new_tab: bool,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        // Level 0 (Authoritative Anti-Conflict Ownership Guard):
        // Check global SQLite binding (`agent_session_bindings`) FIRST so a native conversation
        // already bound to a Hive member or another Hive Session's standalone tab can NEVER be
        // duplicated across projects or hijacked into a conflicting tab.
        let global_binding = self
            .global_agent_bindings
            .iter()
            .find(|b| b.native_session_id.trim() == entry.session_id.trim())
            .cloned();

        let mut locked_binding_session: Option<String> = None;
        let mut locked_binding_dir: Option<String> = None;
        let mut locked_binding_tab_uid: Option<String> = None;

        if let Some(ref b) = global_binding {
            if b.owner_kind == "member"
                && !b.hive_session_id.trim().is_empty()
                && !b.owner_id.trim().is_empty()
                && self.sessions.iter().any(|s| s.id == b.hive_session_id)
            {
                let sess_name = self
                    .sessions
                    .iter()
                    .find(|s| s.id == b.hive_session_id)
                    .map(|s| s.name.clone())
                    .unwrap_or_else(|| b.hive_session_id.clone());
                self.open_or_launch_member_terminal(
                    b.hive_session_id.clone(),
                    b.owner_id.clone(),
                    window,
                    cx,
                );
                self.set_toast(
                    format!(
                        "该智能体会话已归属 {sess_name} / @{}，已直接跳转防冲突重开",
                        b.owner_id
                    ),
                    false,
                    cx,
                );
                return;
            }
            if b.owner_kind == "standalone_tab"
                && !b.hive_session_id.trim().is_empty()
                && self.sessions.iter().any(|s| s.id == b.hive_session_id)
            {
                let target_sid = b.hive_session_id.clone();
                let sess_name = self
                    .sessions
                    .iter()
                    .find(|s| s.id == target_sid)
                    .map(|s| s.name.clone())
                    .unwrap_or_else(|| target_sid.clone());
                locked_binding_session = Some(target_sid.clone());
                let auth_dir = if !b.work_dir.trim().is_empty() {
                    b.work_dir.trim().to_string()
                } else {
                    b.repo_root.trim().to_string()
                };
                if !auth_dir.is_empty() {
                    locked_binding_dir = Some(auth_dir);
                }
                if !b.owner_id.trim().is_empty() {
                    locked_binding_tab_uid = Some(b.owner_id.trim().to_string());
                }
                if target_sid != self.active_session_id {
                    self.select_session(target_sid.clone(), cx);
                }
                if let Some(pos) = self.session_tabs.get(&target_sid).and_then(|set| {
                    set.tabs.iter().position(|t| match &t.kind {
                        TabKind::Shell {
                            native_session_id: Some(nsid),
                            ..
                        } => nsid.trim() == entry.session_id.trim(),
                        _ => false,
                    })
                }) {
                    self.activate_tab(pos, window, cx);
                    self.set_toast(
                        format!("该智能体会话已归属 {sess_name} 独立标签页，已直接跳转防重复打开"),
                        false,
                        cx,
                    );
                    return;
                }
            }
        }

        // Level 1: If bound to an existing Hive role in a Session, always switch directly to that
        // Session and wake/focus its native AgentCli tab in place to prevent duplicate conflicts.
        if let (Some(hsid), Some(mname)) = (
            entry.hive_session_id.clone(),
            entry.hive_member_name.clone(),
        ) {
            if self.sessions.iter().any(|s| s.id == hsid) {
                self.open_or_launch_member_terminal(hsid, mname.clone(), window, cx);
                self.set_toast(
                    format!("已切至并唤醒归属角色 @{mname}（防冲突重开）"),
                    false,
                    cx,
                );
                return;
            }
        }

        // Level 2: Align active Hive Session with the history entry's project folder ONLY when no
        // authoritative SQLite `agent_session_bindings` session lock is present (prevents stale
        // first-turn `history.jsonl` workspace from pulling a migrated chat back to the old project).
        if locked_binding_session.is_none() && !entry.workspace.trim().is_empty() {
            let cur_repo = self
                .active_session()
                .map(|s| s.repo_root.clone())
                .unwrap_or_default();
            let ws_canon = std::fs::canonicalize(&entry.workspace)
                .map(|p| p.to_string_lossy().to_string())
                .unwrap_or_else(|_| entry.workspace.clone());
            let cur_canon = std::fs::canonicalize(&cur_repo)
                .map(|p| p.to_string_lossy().to_string())
                .unwrap_or(cur_repo);
            let same_project = !cur_canon.is_empty()
                && (ws_canon == cur_canon || ws_canon.starts_with(&format!("{cur_canon}/")));
            if !same_project {
                if let Some(matched_sess) = self.sessions.iter().find(|s| {
                    let s_canon = std::fs::canonicalize(&s.repo_root)
                        .map(|p| p.to_string_lossy().to_string())
                        .unwrap_or_else(|_| s.repo_root.clone());
                    ws_canon == s_canon || ws_canon.starts_with(&format!("{s_canon}/"))
                }) {
                    let matched_id = matched_sess.id.clone();
                    self.select_session(matched_id, cx);
                }
            }
        }

        if self.active_session_id.is_empty() || self.left_focus_is_project {
            self.ensure_target_hive_session_for_agent(None, cx);
        }

        let target_dir = if let Some(ref bdir) = locked_binding_dir {
            if Path::new(bdir).is_dir() {
                bdir.clone()
            } else {
                self.current_work_dir()
            }
        } else if !entry.workspace.trim().is_empty() && Path::new(&entry.workspace).is_dir() {
            entry.workspace.clone()
        } else {
            self.current_work_dir()
        };
        let short_id = &entry.session_id[..entry.session_id.len().min(8)];
        let short_title: String = entry.title.trim().chars().take(24).collect();
        let display_agent = agent_display_name(&entry.driver);
        let tab_title = if short_title.is_empty() {
            format!("{display_agent} · {short_id}")
        } else {
            short_title
        };

        let key = self.active_tab_key();

        // Level 3: If !force_new_tab, check if a tab for this exact history session is already open
        if !force_new_tab {
            let existing_pos = self.session_tabs.get(&key).and_then(|set| {
                set.tabs.iter().position(|t| {
                    let id_match = match &t.kind {
                        TabKind::Shell {
                            native_session_id: Some(nsid),
                            ..
                        }
                        | TabKind::AgentCli {
                            native_session_id: Some(nsid),
                            ..
                        } => nsid == &entry.session_id,
                        _ => false,
                    };
                    id_match || t.title == tab_title || t.title.contains(short_id)
                })
            });
            if let Some(pos) = existing_pos {
                self.activate_tab(pos, window, cx);
                self.set_toast(format!("已聚焦打开中的 {display_agent} 会话"), false, cx);
                return;
            }
        }

        let extra_dirs = self
            .active_session()
            .map(|s| s.effective_extra_dirs(&target_dir))
            .unwrap_or_default();
        let sid_now = self.active_session_id.clone();

        match TerminalSession::spawn_standalone_agent_cli(
            &self.daemon,
            &sid_now,
            &entry.driver,
            Some(&entry.session_id),
            tab_title.clone(),
            &target_dir,
            &extra_dirs,
            &self.prefs,
            100,
            30,
        ) {
            Ok(sess) => {
                let hosted_pty_id = sess.pty_id().map(str::to_string);
                let tv = self.create_terminal_view(sess, cx);
                self.webview_host.borrow().yield_focus_to_parent();
                let fh = tv.read(cx).focus_handle(cx);
                window.focus(&fh, cx);
                let now_ts = chrono::Utc::now().timestamp();

                // Level 4: If !force_new_tab and current active tab is a plain Shell window,
                // replace its PTY in-place so zero redundant old shell tabs remain!
                let mut bound_tab_id: Option<u64> = None;
                let replaced_in_place = if !force_new_tab {
                    let mut did_replace = false;
                    let mut active_tid = None;
                    if let Some(set) = self.session_tabs.get_mut(&key) {
                        if let Some(active_tab) = set.tabs.get_mut(set.active_index) {
                            if let TabKind::Shell {
                                work_dir: wd,
                                terminal: old_tv,
                                agent_driver: drv_slot,
                                native_session_id: nsid_slot,
                                started_at: started_slot,
                            } = &mut active_tab.kind
                            {
                                if drv_slot.is_none() {
                                    old_tv.read(cx).session().close();
                                    *old_tv = tv.clone();
                                    *wd = target_dir.clone();
                                    *drv_slot = Some(entry.driver.clone());
                                    *nsid_slot = Some(entry.session_id.clone());
                                    *started_slot = now_ts;
                                    active_tab.title = tab_title.clone();
                                    active_tid = Some(active_tab.id);
                                    did_replace = true;
                                }
                            }
                        }
                    }
                    if let Some(tid) = active_tid {
                        bound_tab_id = Some(tid);
                        self.hibernated_tabs.remove(&tid);
                        self.touch_tab_activity(tid);
                        if let Some(pid) = hosted_pty_id.clone() {
                            self.tab_pty_ids.insert(tid, pid);
                        } else {
                            self.tab_pty_ids.remove(&tid);
                        }
                    }
                    did_replace
                } else {
                    false
                };

                if !replaced_in_place {
                    let id = self.alloc_tab_id();
                    bound_tab_id = Some(id);
                    self.touch_tab_activity(id);
                    if let Some(pid) = hosted_pty_id {
                        self.tab_pty_ids.insert(id, pid);
                    }
                    let set = self.session_tabs.entry(key).or_default();
                    set.tabs.push(WorkspaceTab {
                        id,
                        title: tab_title,
                        kind: TabKind::Shell {
                            work_dir: target_dir.clone(),
                            terminal: tv,
                            agent_driver: Some(entry.driver.clone()),
                            native_session_id: Some(entry.session_id.clone()),
                            started_at: now_ts,
                        },
                    });
                    set.primary_active_tab_id = Some(id);
                    set.focused_pane_is_secondary = false;
                    set.active_index = set.tabs.len() - 1;
                    set.rebalance_pane_groups();
                }

                if !self.active_session_id.is_empty() {
                    self.session_resumed_native_ids
                        .entry(self.active_session_id.clone())
                        .or_default()
                        .insert(entry.session_id.clone());
                    if let Some(tid) = bound_tab_id {
                        let tab_uid = if let Some(existing_uid) = locked_binding_tab_uid {
                            self.tab_uids.insert(tid, existing_uid.clone());
                            existing_uid
                        } else {
                            self.ensure_tab_uid(tid)
                        };
                        let daemon = self.daemon.clone();
                        let drv = entry.driver.clone();
                        let nid = entry.session_id.clone();
                        let hsid = self.active_session_id.clone();
                        let repo_root = self
                            .active_session()
                            .map(|s| s.repo_root.clone())
                            .unwrap_or_default();
                        let wd = target_dir;
                        cx.background_executor()
                            .spawn(async move {
                                let _ = daemon.claim_agent_session(
                                    &drv,
                                    &nid,
                                    &hsid,
                                    "standalone_tab",
                                    &tab_uid,
                                    &repo_root,
                                    &wd,
                                );
                            })
                            .detach();
                    }
                }
                self.save_prefs();
                self.set_toast(
                    if replaced_in_place {
                        format!("已在当前窗口恢复 {display_agent} 会话 ({short_id})")
                    } else {
                        format!("正在新标签页恢复 {display_agent} 会话 ({short_id})")
                    },
                    false,
                    cx,
                );
                cx.notify();
            }
            Err(err) => {
                self.set_toast(format!("恢复历史会话失败: {err}"), true, cx);
            }
        }
    }

    pub fn open_commit_diff_tab(
        &mut self,
        work_dir: String,
        sha: String,
        subject: String,
        cx: &mut Context<Self>,
    ) {
        let raw_diff = inspect_commit_diff(&work_dir, &sha);
        let lines = parse_diff_lines(&raw_diff);
        let rel_key = format!("commit:{sha}");
        let key = self.active_tab_key();
        if let Some(set) = self.session_tabs.get_mut(&key) {
            if let Some(pos) = set.tabs.iter().position(|t| {
                matches!(&t.kind, TabKind::Diff { work_dir: w, rel_path: p, .. } if w == &work_dir && p == &rel_key)
            }) {
                set.active_index = pos;
                cx.notify();
                return;
            }
        }
        let short_subj: String = subject.trim().chars().take(18).collect();
        let title = if short_subj.is_empty() {
            format!("Commit {sha}")
        } else {
            format!("{sha} · {short_subj}")
        };
        let id = self.alloc_tab_id();
        let set = self.session_tabs.entry(key).or_default();
        set.tabs.push(WorkspaceTab {
            id,
            title,
            kind: TabKind::Diff {
                work_dir,
                rel_path: rel_key,
                raw_diff,
                lines,
            },
        });
        set.active_index = set.tabs.len() - 1;
        self.save_prefs();
        cx.notify();
    }

    pub fn run_git_remote_async(
        &mut self,
        work_dir: String,
        op: &'static str,
        cx: &mut Context<Self>,
    ) {
        if self.git_remote_busy.is_some() {
            return;
        }
        self.git_remote_busy = Some(format!("{work_dir}::{op}"));
        cx.notify();
        cx.spawn(async move |this, cx| {
            let res = cx
                .background_executor()
                .spawn(async move { run_git_remote_command(&work_dir, op) })
                .await;
            let _ = this.update(cx, |app, cx| {
                app.git_remote_busy = None;
                match res {
                    Ok(_) => {
                        app.refresh_git_context_now(cx);
                        app.set_toast(format!("git {op} 执行成功"), false, cx);
                    }
                    Err(err) => {
                        app.set_toast(format!("git {op} 失败: {err}"), true, cx);
                    }
                }
                cx.notify();
            });
        })
        .detach();
    }

    pub fn run_git_fetch_all_async(&mut self, repo_dirs: Vec<String>, cx: &mut Context<Self>) {
        if self.git_remote_busy.is_some() || repo_dirs.is_empty() {
            return;
        }
        self.git_remote_busy = Some("fetch-all".to_string());
        let total = repo_dirs.len();
        cx.notify();
        cx.spawn(async move |this, cx| {
            let (ok_cnt, err_cnt) = cx
                .background_executor()
                .spawn(async move {
                    let results: Vec<bool> = std::thread::scope(|s| {
                        let handles: Vec<_> = repo_dirs
                            .iter()
                            .map(|dir| {
                                s.spawn(move || run_git_remote_command(dir, "fetch").is_ok())
                            })
                            .collect();
                        handles
                            .into_iter()
                            .map(|h| h.join().unwrap_or(false))
                            .collect()
                    });
                    let ok = results.iter().filter(|&&v| v).count();
                    (ok, results.len().saturating_sub(ok))
                })
                .await;
            let _ = this.update(cx, |app, cx| {
                app.git_remote_busy = None;
                app.refresh_git_context_now(cx);
                if err_cnt == 0 {
                    app.set_toast(format!("已并行拉取全部 {total} 个仓库远端更新"), false, cx);
                } else {
                    app.set_toast(
                        format!("批量拉取完成：{ok_cnt} 个成功，{err_cnt} 个失败/无远端"),
                        false,
                        cx,
                    );
                }
                cx.notify();
            });
        })
        .detach();
    }

    pub fn reveal_in_finder(&mut self, path: &str, cx: &mut Context<Self>) {
        let p = path.trim();
        if p.is_empty() {
            return;
        }
        #[cfg(target_os = "macos")]
        {
            let _ = std::process::Command::new("open")
                .arg("-R")
                .arg(p)
                .spawn();
            self.set_toast("已在 Finder 中显示", false, cx);
        }
        #[cfg(not(target_os = "macos"))]
        {
            let _ = p;
            self.set_toast("当前平台暂不支持打开系统文件管理器", true, cx);
        }
    }

    pub fn move_fs_entry_to_trash(
        &mut self,
        root_dir: &str,
        rel_path: &str,
        cx: &mut Context<Self>,
    ) {
        let Ok((safe_abs, _)) =
            crate::fs_browser::resolve_safe_path(Path::new(root_dir), rel_path)
        else {
            self.set_toast("拒绝操作：目标路径越出工作区根目录", true, cx);
            return;
        };
        let home = std::env::var("HOME").unwrap_or_else(|_| "/tmp".to_string());
        let trash_dir = PathBuf::from(home).join(".Trash");
        let _ = std::fs::create_dir_all(&trash_dir);
        let fname = safe_abs
            .file_name()
            .map(|s| s.to_string_lossy().to_string())
            .unwrap_or_else(|| "item".to_string());
        let mut dest = trash_dir.join(&fname);
        if dest.exists() {
            let ts = chrono::Utc::now().timestamp();
            dest = trash_dir.join(format!("{ts}_{fname}"));
        }
        match std::fs::rename(&safe_abs, &dest) {
            Ok(()) => {
                self.refresh_git_context_now(cx);
                self.set_toast(format!("已移至废纸篓: {fname}"), false, cx);
            }
            Err(err) => {
                // Cross-volume fallback (e.g. external disk `/Volumes/ExternalSSD` -> `~/.Trash`)
                #[cfg(target_os = "macos")]
                {
                    let status = std::process::Command::new("/usr/bin/osascript")
                        .arg("-e")
                        .arg("on run argv\ntell application \"Finder\" to delete (POSIX file (item 1 of argv) as alias)\nend run")
                        .arg("--")
                        .arg(&safe_abs)
                        .status();
                    if status.map(|s| s.success()).unwrap_or(false) {
                        self.refresh_git_context_now(cx);
                        self.set_toast(format!("已移至废纸篓: {fname}"), false, cx);
                        return;
                    }
                }
                self.set_toast(format!("移至废纸篓失败: {err}"), true, cx);
            }
        }
    }

    pub fn stop_listening_port(&mut self, pid: u32, port: u16, cx: &mut Context<Self>) {
        if pid <= 1 || pid == std::process::id() {
            self.set_toast("受保护系统进程，拒绝停止", true, cx);
            return;
        }
        #[cfg(unix)]
        {
            let status = std::process::Command::new("kill")
                .args(["-TERM", &pid.to_string()])
                .status();
            match status {
                Ok(s) if s.success() => {
                    self.set_toast(format!("已向端口 :{port} (PID #{pid}) 发送停止信号"), false, cx);
                    self.refresh_listening_ports(cx);
                }
                _ => {
                    self.set_toast(format!("停止进程 #{pid} 失败（可能无权限）"), true, cx);
                }
            }
        }
    }

    pub fn toggle_pin_tab(&mut self, tab_id: u64, cx: &mut Context<Self>) {
        if !self.pinned_tab_ids.remove(&tab_id) {
            self.pinned_tab_ids.insert(tab_id);
        }
        cx.notify();
    }

    pub fn close_other_tabs(&mut self, keep_idx: usize, cx: &mut Context<Self>) {
        let key = self.active_tab_key();
        let to_close: Vec<usize> = self
            .session_tabs
            .get(&key)
            .map(|set| {
                set.tabs
                    .iter()
                    .enumerate()
                    .filter(|(i, t)| *i != keep_idx && !self.pinned_tab_ids.contains(&t.id))
                    .map(|(i, _)| i)
                    .rev()
                    .collect()
            })
            .unwrap_or_default();
        for idx in to_close {
            self.force_close_tab_at(idx, cx);
        }
    }

    pub fn close_tabs_to_right(&mut self, from_idx: usize, cx: &mut Context<Self>) {
        let key = self.active_tab_key();
        let to_close: Vec<usize> = self
            .session_tabs
            .get(&key)
            .map(|set| {
                set.tabs
                    .iter()
                    .enumerate()
                    .filter(|(i, t)| *i > from_idx && !self.pinned_tab_ids.contains(&t.id))
                    .map(|(i, _)| i)
                    .rev()
                    .collect()
            })
            .unwrap_or_default();
        for idx in to_close {
            self.force_close_tab_at(idx, cx);
        }
    }

    pub fn open_tab_in_split(&mut self, idx: usize, cx: &mut Context<Self>) {
        let key = self.active_tab_key();
        let Some(set) = self.session_tabs.get_mut(&key) else {
            return;
        };
        if set.tabs.len() < 2 || idx >= set.tabs.len() {
            self.set_toast("需要至少 2 个标签页才能在右侧分屏打开", false, cx);
            return;
        }
        let tid = set.tabs[idx].id;
        set.assign_tab_to_secondary(tid, true);
        cx.notify();
    }

    pub fn refresh_llm_quotas_async(&mut self, cx: &mut Context<Self>) {
        if self.llm_quota.loading {
            return;
        }
        self.llm_quota.loading = true;
        let home_dir = std::env::var("HOME")
            .map(PathBuf::from)
            .unwrap_or_else(|_| PathBuf::from("."));
        cx.notify();

        cx.spawn(async move |this, cx| {
            let snap = cx
                .background_executor()
                .spawn(async move { fetch_all_llm_quotas(&home_dir) })
                .await;
            let _ = this.update(cx, |app, cx| {
                app.llm_quota = snap;
                cx.notify();
            });
        })
        .detach();
    }

    pub fn current_associated_sub_repo_dirs(&self, work_dir: &str) -> Vec<String> {
        let norm_wd = std::fs::canonicalize(work_dir)
            .unwrap_or_else(|_| PathBuf::from(work_dir))
            .to_string_lossy()
            .to_string();
        let mut seen = HashSet::new();
        let mut out = Vec::new();
        let mut push = |raw: &str| {
            let t = raw.trim();
            if t.is_empty() {
                return;
            }
            let norm = std::fs::canonicalize(t)
                .unwrap_or_else(|_| PathBuf::from(t))
                .to_string_lossy()
                .to_string();
            if norm != norm_wd && Path::new(&norm).is_dir() && seen.insert(norm.clone()) {
                out.push(norm);
            }
        };

        if let Some(sess) = self.active_session() {
            if paths_refer_same_dir(&sess.repo_root, &norm_wd) {
                for sr in sess.valid_sub_repos() {
                    let p = if !sr.effective_path.trim().is_empty() {
                        sr.effective_path.as_str()
                    } else {
                        sr.path.as_str()
                    };
                    push(p);
                }
            }
        }
        for (proj_key, dirs) in &self.prefs.project_sub_dirs {
            if paths_refer_same_dir(proj_key, &norm_wd) {
                for d in dirs {
                    push(d);
                }
            }
        }
        out
    }

    pub fn refresh_git_context_now(&mut self, cx: &mut Context<Self>) {
        let work_dir = self.current_work_dir();
        let extra_dirs = self.current_associated_sub_repo_dirs(&work_dir);
        let daemon = self.daemon.clone();
        let sid = self.active_session_id.clone();
        let member_name = self.active_member_name.clone();

        self.git_refresh_seq = self.git_refresh_seq.wrapping_add(1);
        let seq = self.git_refresh_seq;

        // Immediately sync explorer root if directory changed so UI stays 0ms responsive.
        if !paths_refer_same_dir(&self.git_context.work_dir, &work_dir) {
            let norm_wd = std::fs::canonicalize(&work_dir)
                .unwrap_or_else(|_| PathBuf::from(&work_dir));
            self.git_context.work_dir = norm_wd.to_string_lossy().to_string();
            self.git_context.folder_name = norm_wd
                .file_name()
                .map(|s| s.to_string_lossy().to_string())
                .unwrap_or_else(|| self.git_context.work_dir.clone());
            self.source_git_context = None;
            self.rescan_explorer_entries(cx);
        }

        cx.spawn(async move |this, cx| {
            let (ctx, src_ctx) = cx
                .background_executor()
                .spawn(async move {
                    let ctx = daemon.git_context_with_extras(
                        &sid,
                        &member_name,
                        &work_dir,
                        &extra_dirs,
                        false,
                    );
                    let src_ctx = crate::daemon_client::inspect_source_main_git_context(&ctx);
                    (ctx, src_ctx)
                })
                .await;
            let _ = this.update(cx, |app, cx| {
                if app.git_refresh_seq != seq {
                    return;
                }
                app.git_context = ctx;
                app.source_git_context = src_ctx;
                app.rescan_explorer_entries(cx);
                cx.notify();
            });
        })
        .detach();
    }

    pub fn set_ui_font_size(&mut self, size: f32, cx: &mut Context<Self>) {
        let clamped = (size.clamp(12.0, 18.0) * 2.0).round() * 0.5;
        self.prefs.ui_font_size = clamped;
        crate::theme::set_active_ui_font_size(clamped);
        self.save_prefs();
        cx.notify();
    }

    pub fn apply_terminal_font_prefs(&mut self, cx: &mut Context<Self>) {
        let family = self.prefs.terminal_font_family.clone();
        let size = self.prefs.terminal_font_size.clamp(10.0, 24.0);
        let weight = self.prefs.terminal_font_weight;
        let line_height = self.prefs.terminal_line_height.clamp(1.10, 1.60);
        self.prefs.terminal_font_size = size;
        self.prefs.terminal_line_height = line_height;
        for set in self.session_tabs.values() {
            for tab in &set.tabs {
                match &tab.kind {
                    TabKind::AgentCli {
                        terminal: Some(tv), ..
                    }
                    | TabKind::Shell { terminal: tv, .. } => {
                        tv.update(cx, |t, cx| {
                            t.set_font_config(family.clone(), size, weight, line_height, cx);
                        });
                    }
                    _ => {}
                }
            }
        }
        self.save_prefs();
        cx.notify();
    }

    pub fn set_terminal_font_size(&mut self, size: f32, cx: &mut Context<Self>) {
        self.prefs.terminal_font_size = size.clamp(10.0, 24.0);
        self.apply_terminal_font_prefs(cx);
    }

    pub fn set_idle_terminal_sleep_mins(&mut self, mins: u32, cx: &mut Context<Self>) {
        self.prefs.idle_terminal_sleep_mins = mins;
        self.save_prefs();
        cx.notify();
    }

    pub fn toggle_statusbar(&mut self, cx: &mut Context<Self>) {
        self.prefs.show_statusbar = !self.prefs.show_statusbar;
        self.save_prefs();
        cx.notify();
    }

    pub fn open_context_menu(
        &mut self,
        kind: ContextMenuKind,
        x: f32,
        y: f32,
        cx: &mut Context<Self>,
    ) {
        self.webview_host.borrow_mut().hide();
        self.new_tab_menu_open = false;
        self.project_add_menu_open = false;
        self.project_group_add_menu_id = None;
        self.sidebar_drag = None;
        self.tab_drag = None;
        self.terminal_link_popover = None;
        self.context_menu = Some(ContextMenuState { kind, x, y });
        cx.notify();
    }

    pub fn close_context_menu(&mut self, cx: &mut Context<Self>) {
        self.context_menu = None;
        self.pending_focus_active_pane = true;
        cx.notify();
    }

    pub fn open_file_at_line(
        &mut self,
        root_dir: String,
        rel_path: String,
        line: usize,
        cx: &mut Context<Self>,
    ) {
        self.open_file_tab(root_dir, rel_path.clone(), cx);
        let safe_line = line.max(1);
        self.highlighted_file_line = Some((rel_path, safe_line));
        let y_offset = -((safe_line.saturating_sub(4) as f32) * 19.0);
        self.code_scroll_handle
            .set_offset(point(px(0.0), px(y_offset)));

        let key = self.active_tab_key();
        let editor_opt = self
            .session_tabs
            .get_mut(&key)
            .and_then(|s| s.tabs.get_mut(s.active_index))
            .and_then(|tab| match &mut tab.kind {
                TabKind::FilePreview {
                    content,
                    editor,
                    markdown_mode,
                    markdown_raw,
                    ..
                } => {
                    if safe_line > 1
                        && matches!(content, FilePreviewContent::Markdown { .. })
                        && *markdown_mode == MarkdownViewMode::Reading
                    {
                        *markdown_mode = MarkdownViewMode::Split;
                        *markdown_raw = false;
                    }
                    editor.clone()
                }
                _ => None,
            });
        if let Some(ed) = editor_opt {
            ed.update(cx, |e, cx| e.jump_to_line(safe_line.saturating_sub(1), cx));
        }
        cx.notify();
    }

    pub fn request_quit_completely(&mut self, cx: &mut Context<Self>) {
        self.new_tab_menu_open = false;
        self.project_add_menu_open = false;
        self.project_group_add_menu_id = None;
        self.context_menu = None;
        self.quota_popover_open = false;
        self.resource_popover_open = false;
        self.ports_popover_open = false;
        self.hovered_attachment_card = None;
        self.webview_host.borrow_mut().hide();
        #[cfg(target_os = "macos")]
        {
            if QUIT_CONFIRM_IN_FLIGHT.swap(true, Ordering::AcqRel) {
                return;
            }
            // Spawn NSAlert on foreground_executor so `[alert runModal]` runs on the macOS main
            // thread AFTER GPUI's `AppCell::borrow_mut()` guard is released (prevents RefCell
            // re-entrancy panics when the modal alert triggers window resign-key / redraw events).
            let prompt_task = cx.foreground_executor().spawn(async move {
                let confirmed = confirm_quit_completely_native_macos();
                QUIT_CONFIRM_IN_FLIGHT.store(false, Ordering::Release);
                confirmed
            });
            cx.spawn(async move |this, cx| {
                let confirmed = prompt_task.await;
                let _ = this.update(cx, |app, cx| {
                    if confirmed {
                        app.quit_completely(cx);
                    } else {
                        cx.notify();
                    }
                });
            })
            .detach();
            return;
        }
        #[cfg(not(target_os = "macos"))]
        {
            self.modal = Some(ModalState::ConfirmQuitCompletely);
            cx.notify();
        }
    }

    pub fn set_markdown_content_width(
        &mut self,
        width: MarkdownContentWidth,
        cx: &mut Context<Self>,
    ) {
        self.prefs.markdown_content_width = width;
        self.save_prefs();
        cx.notify();
    }

    pub fn set_editor_word_wrap(&mut self, enabled: bool, cx: &mut Context<Self>) {
        self.prefs.editor_word_wrap = enabled;
        for set in self.session_tabs.values() {
            for tab in &set.tabs {
                if let TabKind::FilePreview {
                    editor: Some(ed), ..
                } = &tab.kind
                {
                    ed.update(cx, |e, cx| e.set_word_wrap(enabled, cx));
                }
            }
        }
        self.save_prefs();
        cx.notify();
    }

    /// Closes all desktop-opened terminal/agent tabs and clears saved tab descriptors, then quits
    /// Hive Desktop WITHOUT stopping the shared global `hived` daemon (so terminal `hive` and
    /// background headless workers remain completely unaffected).
    pub fn quit_completely(&mut self, cx: &mut Context<Self>) {
        if let Some(stop) = self.sub_stop.take() {
            stop.store(true, Ordering::Release);
        }
        for set in self.session_tabs.values() {
            for tab in &set.tabs {
                match &tab.kind {
                    TabKind::AgentCli {
                        terminal: Some(tv), ..
                    }
                    | TabKind::Shell { terminal: tv, .. } => {
                        tv.read(cx).session().close();
                    }
                    _ => {}
                }
            }
        }
        crate::terminal::pty_host::kill_all_hosted_ptys(self.daemon.hive_home());
        self.session_tabs.clear();
        self.tab_pty_ids.clear();
        self.hibernated_tabs.clear();
        self.hibernated_snapshots.clear();
        self.last_tab_activity.clear();
        self.prefs.session_tabs.clear();
        self.prefs.save(self.daemon.hive_home());
        let _ = std::fs::remove_dir_all(self.daemon.hive_home().join("tab-snapshots"));
        self.webview_host.borrow_mut().destroy();
        cx.quit();
    }

    fn alloc_tab_id(&mut self) -> u64 {
        let id = self.next_tab_id;
        self.next_tab_id += 1;
        id
    }

    fn ensure_session_tabs_restored(&mut self, cx: &mut Context<Self>) {
        let sid = self.active_session_id.clone();
        if sid.is_empty() || self.session_tabs.contains_key(&sid) {
            return;
        }
        let mut set = SessionTabSet::default();
        let mut needs_persist_after_restore = false;
        let live_registry_for_sid: Vec<SharedPtyRegistryEntry> =
            pty_host::load_live_registry(self.daemon.hive_home())
                .into_iter()
                .filter(|e| e.session_id == sid)
                .collect();
        let saved_opt = self.prefs.session_tabs.get(&sid).cloned();

        // Collect all native_session_ids already bound globally across SQLite `agent_session_bindings`,
        // cached/active members, open tabs, and persisted session tabs so multi-workspace conversations
        // can NEVER be cross-bound into the wrong Hive Session during restoration.
        let mut used_restore_ids = self.collect_all_bound_native_session_ids();

        let mut restored_active_member: Option<String> = None;
        let mut restored_plan_focused = false;
        if let Some(saved) = saved_opt {
            if !saved.active_member_name.trim().is_empty() {
                restored_active_member = Some(saved.active_member_name.clone());
            }
            restored_plan_focused = saved.plan_focused;
            // Lazy local history scan only if any persisted agent tab lacks a native_session_id
            // (e.g. legacy ui-prefs.json tabs prior to native_session_id tracking).
            let needs_history_fallback = saved.tabs.iter().any(|d| match d {
                SavedTabDescriptor::Shell {
                    agent_driver: Some(_),
                    native_session_id: None,
                    ..
                } => true,
                SavedTabDescriptor::Agent {
                    was_live: true,
                    native_session_id: None,
                    ..
                } => true,
                _ => false,
            });
            let local_history: Vec<AgentHistoryEntry> = if needs_history_fallback {
                if !self.agent_history.is_empty() {
                    self.agent_history.clone()
                } else {
                    let home_dir = std::env::var("HOME")
                        .map(PathBuf::from)
                        .unwrap_or_else(|_| PathBuf::from("."));
                    scan_agent_history_local(&home_dir, &[])
                }
            } else {
                Vec::new()
            };

            let now_ts = chrono::Utc::now().timestamp();
            for (tab_idx, desc) in saved.tabs.into_iter().enumerate() {
                let id = self.alloc_tab_id();
                let saved_snap = self.load_tab_snapshot(&sid, tab_idx);
                match desc {
                    SavedTabDescriptor::Agent {
                        member_name,
                        was_live,
                        native_session_id,
                        pty_id,
                    } => {
                        let member_opt = self
                            .session_status
                            .as_ref()
                            .and_then(|st| {
                                st.members
                                    .iter()
                                    .find(|m| m.name == member_name)
                                    .map(|m| (st.session.clone(), m.clone()))
                            });
                        let mut resolved_nid = member_opt
                            .as_ref()
                            .map(|(_, m)| m.native_session_id.trim().to_string())
                            .filter(|s| !s.is_empty())
                            .or_else(|| {
                                native_session_id
                                    .as_deref()
                                    .map(str::trim)
                                    .filter(|s| !s.is_empty())
                                    .map(|s| s.to_string())
                            });
                        if resolved_nid.is_none() && was_live {
                            if let Some((ref sess_meta, ref mem)) = member_opt {
                                let wd = mem.effective_work_dir(&sess_meta.repo_root);
                                if let Some(matched) = match_unbound_agent_tab_session_id(
                                    &mem.driver,
                                    &wd,
                                    0,
                                    &member_name,
                                    true,
                                    &used_restore_ids,
                                    &local_history,
                                ) {
                                    used_restore_ids.insert(matched.session_id.clone());
                                    resolved_nid = Some(matched.session_id);
                                    needs_persist_after_restore = true;
                                }
                            }
                        }

                        // Always try to reattach an already-live hosted PTY first (even if the member
                        // was later marked retired/hibernated in DB), so an active interactive terminal
                        // never gets dropped on Hive.app restart.
                        let effective_pty_id = pty_id
                            .as_deref()
                            .map(str::trim)
                            .filter(|s| !s.is_empty())
                            .map(str::to_string)
                            .or_else(|| {
                                let lk = agent_logical_key(&sid, &member_name);
                                live_registry_for_sid
                                    .iter()
                                    .find(|e| e.logical_key == lk || e.member_name == member_name)
                                    .map(|e| e.pty_id.clone())
                            });

                        let mut restored_tv = None;
                        if let Some((sess_meta, mut mem)) = member_opt {
                            if mem.native_session_id.trim().is_empty() {
                                if let Some(ref nid) = resolved_nid {
                                    mem.native_session_id = nid.clone();
                                }
                            }
                            let work_dir = mem.effective_work_dir(&sess_meta.repo_root);
                            let bridge_cfg = Some((
                                self.daemon.clone(),
                                sess_meta.id.clone(),
                                mem.name.clone(),
                            ));
                            let reattached = effective_pty_id.as_deref().and_then(|pid| {
                                let (init_cols, init_rows) = pty_host::read_recorded_pty_size(
                                    self.daemon.hive_home(),
                                    pid,
                                )
                                .unwrap_or((109, 37));
                                TerminalSession::try_attach_hosted(
                                    self.daemon.hive_home(),
                                    pid,
                                    format!("@{member_name}"),
                                    &work_dir,
                                    init_cols,
                                    init_rows,
                                    true,
                                    Some(member_name.clone()),
                                    bridge_cfg,
                                )
                                .ok()
                            });
                            if let Some(sess) = reattached {
                                if let Some(pid) = sess.pty_id() {
                                    self.tab_pty_ids.insert(id, pid.to_string());
                                    pty_host::upsert_registry_entry(
                                        self.daemon.hive_home(),
                                        SharedPtyRegistryEntry {
                                            logical_key: agent_logical_key(&sess_meta.id, &mem.name),
                                            pty_id: pid.to_string(),
                                            session_id: sess_meta.id.clone(),
                                            member_name: mem.name.clone(),
                                            driver: mem.driver.clone(),
                                            title: format!("@{}", mem.name),
                                            work_dir: work_dir.clone(),
                                            child_pid: sess.child_pid(),
                                            updated_at: chrono::Utc::now().timestamp(),
                                        },
                                    );
                                }
                                let tv = self.create_terminal_view(sess, cx);
                                self.touch_tab_activity(id);
                                restored_tv = Some(tv);
                            } else if was_live {
                                let is_headless_working = !mem.is_coord()
                                    && mem.state.trim().eq_ignore_ascii_case("working");
                                if !is_headless_working && !mem.is_retired() {
                                    let team_members: Vec<Member> = self
                                        .session_status
                                        .as_ref()
                                        .map(|st| st.members.clone())
                                        .unwrap_or_default();
                                    if let Ok(sess) = TerminalSession::spawn_agent_cli(
                                        &self.daemon,
                                        &sess_meta,
                                        &mem,
                                        &team_members,
                                        &self.prefs,
                                        100,
                                        30,
                                    ) {
                                        if let Some(pid) = sess.pty_id() {
                                            self.tab_pty_ids.insert(id, pid.to_string());
                                            needs_persist_after_restore = true;
                                        }
                                        if let Some(snap) = saved_snap.as_deref() {
                                            sess.inject_history_seed(snap);
                                        }
                                        let tv = self.create_terminal_view(sess, cx);
                                        self.touch_tab_activity(id);
                                        restored_tv = Some(tv);
                                    }
                                }
                            }
                        }

                        set.tabs.push(WorkspaceTab {
                            id,
                            title: format!("@{member_name}"),
                            kind: TabKind::AgentCli {
                                member_name,
                                terminal: restored_tv,
                                native_session_id: resolved_nid,
                                started_at: now_ts,
                            },
                        });
                    }
                    SavedTabDescriptor::File { root_dir, rel_path } => {
                        let ext = Path::new(&rel_path)
                            .extension()
                            .map(|e| e.to_string_lossy().to_lowercase())
                            .unwrap_or_default();
                        let content = load_file_preview(Path::new(&root_dir), &rel_path, &self.palette);
                        let editor = self.create_editor_for_file_preview(
                            id,
                            &root_dir,
                            &rel_path,
                            &ext,
                            &content,
                            cx,
                        );
                        let title = Path::new(&rel_path)
                            .file_name()
                            .map(|s| s.to_string_lossy().to_string())
                            .unwrap_or_else(|| rel_path.clone());
                        set.tabs.push(WorkspaceTab {
                            id,
                            title,
                            kind: TabKind::FilePreview {
                                root_dir,
                                rel_path,
                                ext,
                                content,
                                editor,
                                is_dirty: false,
                                image_zoom: 1.0,
                                markdown_raw: false,
                                markdown_mode: MarkdownViewMode::Reading,
                                markdown_toc_open: true,
                            },
                        });
                    }
                    SavedTabDescriptor::Diff { work_dir, rel_path } => {
                        let raw_diff = inspect_file_diff(&work_dir, &rel_path);
                        let lines = parse_diff_lines(&raw_diff);
                        let title = format!(
                            "{} (Diff)",
                            Path::new(&rel_path)
                                .file_name()
                                .map(|s| s.to_string_lossy().to_string())
                                .unwrap_or_else(|| rel_path.clone())
                        );
                        set.tabs.push(WorkspaceTab {
                            id,
                            title,
                            kind: TabKind::Diff {
                                work_dir,
                                rel_path,
                                raw_diff,
                                lines,
                            },
                        });
                    }
                    SavedTabDescriptor::Web { title, url, is_pdf } => {
                        let p = self.palette;
                        let display_url = crate::webview_host::local_media_path_from_url(&url)
                            .map(|(path, _, _)| path.to_string_lossy().to_string())
                            .unwrap_or_else(|| url.clone());
                        let url_input = cx.new(|cx| {
                            TextField::new("输入网址...", p, cx).with_initial_value(display_url)
                        });
                        set.tabs.push(WorkspaceTab {
                            id,
                            title,
                            kind: TabKind::Web {
                                url,
                                is_pdf,
                                url_input,
                            },
                        });
                    }
                    SavedTabDescriptor::Shell {
                        title,
                        work_dir,
                        agent_driver,
                        native_session_id,
                        pty_id,
                        tab_uid,
                    } => {
                        // Self-heal stale ui-prefs.json: if SQLite `agent_session_bindings`
                        // authoritatively assigns this native conversation to a DIFFERENT active
                        // Hive Session, skip restoring it here so cross-project leaks auto-clean.
                        if let Some(nid) = native_session_id
                            .as_deref()
                            .map(str::trim)
                            .filter(|s| !s.is_empty())
                        {
                            let owned_elsewhere = self.global_agent_bindings.iter().any(|b| {
                                b.native_session_id.trim() == nid
                                    && !b.hive_session_id.trim().is_empty()
                                    && b.hive_session_id != sid
                                    && self.sessions.iter().any(|s| s.id == b.hive_session_id)
                            });
                            if owned_elsewhere {
                                needs_persist_after_restore = true;
                                continue;
                            }
                        }
                        if let Some(uid) = tab_uid
                            .as_deref()
                            .map(str::trim)
                            .filter(|s| !s.is_empty())
                        {
                            self.tab_uids.insert(id, uid.to_string());
                        } else if agent_driver.is_some() {
                            self.tab_uids.insert(id, generate_tab_uid());
                            needs_persist_after_restore = true;
                        }
                        let mut resolved_nid = native_session_id
                            .as_deref()
                            .map(str::trim)
                            .filter(|s| !s.is_empty())
                            .map(|s| s.to_string());
                        if let Some(ref drv) = agent_driver {
                            if resolved_nid.is_none() {
                                if let Some(matched) = match_unbound_agent_tab_session_id(
                                    drv,
                                    &work_dir,
                                    0,
                                    &title,
                                    true,
                                    &used_restore_ids,
                                    &local_history,
                                ) {
                                    used_restore_ids.insert(matched.session_id.clone());
                                    resolved_nid = Some(matched.session_id);
                                    needs_persist_after_restore = true;
                                }
                            }
                        }
                        let reattached = pty_id
                            .as_deref()
                            .map(str::trim)
                            .filter(|s| !s.is_empty())
                            .and_then(|pid| {
                                let (init_cols, init_rows) = pty_host::read_recorded_pty_size(
                                    self.daemon.hive_home(),
                                    pid,
                                )
                                .unwrap_or((109, 37));
                                TerminalSession::try_attach_hosted(
                                    self.daemon.hive_home(),
                                    pid,
                                    title.clone(),
                                    &work_dir,
                                    init_cols,
                                    init_rows,
                                    agent_driver.is_some(),
                                    None,
                                    None,
                                )
                                .ok()
                            });
                        let (sess_opt, was_reattached) = if let Some(sess) = reattached {
                            (Some(sess), true)
                        } else {
                            let spawned = if let Some(ref drv) = agent_driver {
                                let extra_dirs = self
                                    .active_session()
                                    .map(|s| s.effective_extra_dirs(&work_dir))
                                    .unwrap_or_default();
                                TerminalSession::spawn_standalone_agent_cli(
                                    &self.daemon,
                                    &sid,
                                    drv,
                                    resolved_nid.as_deref(),
                                    title.clone(),
                                    &work_dir,
                                    &extra_dirs,
                                    &self.prefs,
                                    100,
                                    30,
                                )
                            } else {
                                TerminalSession::spawn_shell_hosted(
                                    Some(self.daemon.hive_home()),
                                    &work_dir,
                                    Some(&self.prefs),
                                    100,
                                    30,
                                )
                            };
                            (spawned.ok(), false)
                        };
                        if let Some(sess) = sess_opt {
                            if let Some(pid) = sess.pty_id() {
                                self.tab_pty_ids.insert(id, pid.to_string());
                                if !was_reattached {
                                    needs_persist_after_restore = true;
                                } else if let Some(ref drv) = agent_driver {
                                    let slot_seed = resolved_nid
                                        .as_deref()
                                        .filter(|s| !s.trim().is_empty())
                                        .unwrap_or(&title);
                                    pty_host::upsert_registry_entry(
                                        self.daemon.hive_home(),
                                        SharedPtyRegistryEntry {
                                            logical_key: standalone_logical_key(
                                                &sid, drv, slot_seed,
                                            ),
                                            pty_id: pid.to_string(),
                                            session_id: sid.clone(),
                                            member_name: String::new(),
                                            driver: drv.clone(),
                                            title: title.clone(),
                                            work_dir: work_dir.clone(),
                                            child_pid: sess.child_pid(),
                                            updated_at: chrono::Utc::now().timestamp(),
                                        },
                                    );
                                }
                            }
                            if !was_reattached {
                                if let Some(snap) = saved_snap.as_deref() {
                                    sess.inject_history_seed(snap);
                                }
                            }
                            let tv = self.create_terminal_view(sess, cx);
                            self.touch_tab_activity(id);
                            if let Some(ref nid) = resolved_nid {
                                self.session_resumed_native_ids
                                    .entry(sid.clone())
                                    .or_default()
                                    .insert(nid.clone());
                            }
                            set.tabs.push(WorkspaceTab {
                                id,
                                title,
                                kind: TabKind::Shell {
                                    work_dir,
                                    terminal: tv,
                                    agent_driver,
                                    native_session_id: resolved_nid,
                                    started_at: now_ts,
                                },
                            });
                        }
                    }
                }
            }
            set.active_index = saved.active_index;
            set.clamp_active();
        }

        // Recover any live PTYs in `pty-registry.json` belonging to `sid` that weren't captured in
        // `ui-prefs.json` (e.g. after an ungraceful exit / crash / upgrade), so active agent chats
        // under a Hive Session are never silently lost on reopen.
        let attached_pty_ids: HashSet<String> = set
            .tabs
            .iter()
            .filter_map(|t| self.tab_pty_ids.get(&t.id).cloned())
            .collect();
        let now_ts = chrono::Utc::now().timestamp();
        for entry in live_registry_for_sid {
            if entry.pty_id.trim().is_empty() || attached_pty_ids.contains(&entry.pty_id) {
                continue;
            }
            if !entry.member_name.trim().is_empty() {
                let already_has_member_tab = set.tabs.iter().any(|t| {
                    matches!(&t.kind, TabKind::AgentCli { member_name, .. } if member_name == &entry.member_name)
                });
                if already_has_member_tab {
                    continue;
                }
                let bridge_cfg = Some((
                    self.daemon.clone(),
                    sid.clone(),
                    entry.member_name.clone(),
                ));
                let (init_cols, init_rows) =
                    pty_host::read_recorded_pty_size(self.daemon.hive_home(), &entry.pty_id)
                        .unwrap_or((109, 37));
                if let Ok(sess) = TerminalSession::try_attach_hosted(
                    self.daemon.hive_home(),
                    &entry.pty_id,
                    format!("@{}", entry.member_name),
                    &entry.work_dir,
                    init_cols,
                    init_rows,
                    true,
                    Some(entry.member_name.clone()),
                    bridge_cfg,
                ) {
                    let id = self.alloc_tab_id();
                    self.tab_pty_ids.insert(id, entry.pty_id.clone());
                    let tv = self.create_terminal_view(sess, cx);
                    self.touch_tab_activity(id);
                    let member_nid = self
                        .session_status
                        .as_ref()
                        .and_then(|st| {
                            st.members
                                .iter()
                                .find(|m| m.name == entry.member_name)
                                .map(|m| m.native_session_id.trim().to_string())
                                .filter(|s| !s.is_empty())
                        });
                    set.tabs.push(WorkspaceTab {
                        id,
                        title: format!("@{}", entry.member_name),
                        kind: TabKind::AgentCli {
                            member_name: entry.member_name,
                            terminal: Some(tv),
                            native_session_id: member_nid,
                            started_at: now_ts,
                        },
                    });
                    needs_persist_after_restore = true;
                }
            } else {
                let is_agent = !entry.driver.trim().is_empty();
                let (init_cols, init_rows) =
                    pty_host::read_recorded_pty_size(self.daemon.hive_home(), &entry.pty_id)
                        .unwrap_or((109, 37));
                let tab_title = if entry.title.trim().is_empty() {
                    if is_agent {
                        entry.driver.clone()
                    } else {
                        "Shell".to_string()
                    }
                } else {
                    entry.title.clone()
                };
                if let Ok(sess) = TerminalSession::try_attach_hosted(
                    self.daemon.hive_home(),
                    &entry.pty_id,
                    tab_title.clone(),
                    &entry.work_dir,
                    init_cols,
                    init_rows,
                    is_agent,
                    None,
                    None,
                ) {
                    let id = self.alloc_tab_id();
                    self.tab_pty_ids.insert(id, entry.pty_id.clone());
                    let tv = self.create_terminal_view(sess, cx);
                    self.touch_tab_activity(id);
                    set.tabs.push(WorkspaceTab {
                        id,
                        title: tab_title,
                        kind: TabKind::Shell {
                            work_dir: entry.work_dir,
                            terminal: tv,
                            agent_driver: is_agent.then_some(entry.driver),
                            native_session_id: None,
                            started_at: now_ts,
                        },
                    });
                    needs_persist_after_restore = true;
                }
            }
        }
        set.clamp_active();

        // Restore exact pre-close member & plan focus state for this Hive Session.
        if let Some(ref active_tab) = set.tabs.get(set.active_index)
            && let TabKind::AgentCli { member_name, .. } = &active_tab.kind
        {
            self.active_member_name = member_name.clone();
            self.plan_focused = false;
        } else if let Some(saved_member) = restored_active_member {
            let valid = self
                .session_status
                .as_ref()
                .map(|st| st.members.iter().any(|m| m.name == saved_member))
                .unwrap_or(false);
            if valid {
                self.active_member_name = saved_member;
            }
            self.plan_focused = restored_plan_focused;
        } else {
            self.plan_focused = restored_plan_focused;
        }
        if set.tabs.is_empty() && !self.active_member_name.is_empty() {
            let active_is_working = self
                .session_status
                .as_ref()
                .and_then(|st| st.members.iter().find(|m| m.name == self.active_member_name))
                .is_some_and(|m| m.state.trim().eq_ignore_ascii_case("working"));
            if active_is_working {
                let id = self.alloc_tab_id();
                let member_nid = self
                    .session_status
                    .as_ref()
                    .and_then(|st| st.members.iter().find(|m| m.name == self.active_member_name))
                    .map(|m| m.native_session_id.trim().to_string())
                    .filter(|s| !s.is_empty());
                set.tabs.push(WorkspaceTab {
                    id,
                    title: format!("@{}", self.active_member_name),
                    kind: TabKind::AgentCli {
                        member_name: self.active_member_name.clone(),
                        terminal: None,
                        native_session_id: member_nid,
                        started_at: chrono::Utc::now().timestamp(),
                    },
                });
            }
        }
        self.session_tabs.insert(sid, set);
        if needs_persist_after_restore {
            self.save_prefs();
        }
    }

    pub fn active_tab_key(&self) -> String {
        if !self.active_session_id.is_empty() {
            self.active_session_id.clone()
        } else {
            "__default__".to_string()
        }
    }

    pub fn focus_or_open_agent_tab(
        &mut self,
        session_id: &str,
        member_name: &str,
        cx: &mut Context<Self>,
    ) {
        let key = if session_id.is_empty() {
            "__default__".to_string()
        } else {
            session_id.to_string()
        };
        let tab_id = self.alloc_tab_id();
        let active_tid = {
            let set = self.session_tabs.entry(key).or_default();
            if let Some(pos) = set.tabs.iter().position(|t| {
                matches!(&t.kind, TabKind::AgentCli { member_name: m, .. } if m == member_name)
            }) {
                set.active_index = pos;
                set.tabs[pos].id
            } else {
                set.tabs.push(WorkspaceTab {
                    id: tab_id,
                    title: format!("@{member_name}"),
                    kind: TabKind::AgentCli {
                        member_name: member_name.to_string(),
                        terminal: None,
                        native_session_id: None,
                        started_at: chrono::Utc::now().timestamp(),
                    },
                });
                set.active_index = set.tabs.len() - 1;
                tab_id
            }
        };
        self.touch_tab_activity(active_tid);
        cx.notify();
    }

    fn find_live_agent_terminal(
        &self,
        tab_key: &str,
        member_name: &str,
        cx: &Context<Self>,
    ) -> Option<Entity<TerminalView>> {
        self.session_tabs.get(tab_key).and_then(|s| {
            s.tabs.iter().find_map(|t| match &t.kind {
                TabKind::AgentCli {
                    member_name: m,
                    terminal: Some(tv),
                    ..
                } if m == member_name && tv.read(cx).session().is_alive() => Some(tv.clone()),
                _ => None,
            })
        })
    }

    fn attach_spawned_agent_terminal(
        &mut self,
        tab_key: &str,
        member_name: &str,
        sess: Arc<TerminalSession>,
        focus_window: bool,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        self.focus_or_open_agent_tab(tab_key, member_name, cx);
        let hosted_pty_id = sess.pty_id().map(str::to_string);
        let tv = self.create_terminal_view(sess, cx);
        if focus_window {
            self.webview_host.borrow().yield_focus_to_parent();
            let fh = tv.read(cx).focus_handle(cx);
            window.focus(&fh, cx);
        }
        let member_nid = self
            .session_status
            .as_ref()
            .and_then(|st| st.members.iter().find(|m| m.name == member_name))
            .map(|m| m.native_session_id.trim().to_string())
            .filter(|s| !s.is_empty());
        let now_ts = chrono::Utc::now().timestamp();
        let mut attached_tid = None;
        if let Some(set) = self.session_tabs.get_mut(tab_key) {
            for tab in &mut set.tabs {
                if let TabKind::AgentCli {
                    member_name: m,
                    terminal,
                    native_session_id,
                    started_at,
                } = &mut tab.kind
                {
                    if m == member_name {
                        if let Some(prev) = terminal.take() {
                            if prev.read(cx).session().pty_id() != hosted_pty_id.as_deref() {
                                prev.read(cx).session().close();
                            } else {
                                prev.read(cx).session().detach();
                            }
                        }
                        *terminal = Some(tv.clone());
                        if member_nid.is_some() {
                            *native_session_id = member_nid.clone();
                        }
                        *started_at = now_ts;
                        attached_tid = Some(tab.id);
                    }
                }
            }
        }
        if let Some(tid) = attached_tid {
            self.hibernated_tabs.remove(&tid);
            self.touch_tab_activity(tid);
            if let Some(pid) = hosted_pty_id {
                self.tab_pty_ids.insert(tid, pid);
            } else {
                self.tab_pty_ids.remove(&tid);
            }
            self.save_prefs();
        }
    }

    pub fn launch_or_stop_agent_terminal(
        &mut self,
        member_name: &str,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let Some(cached_st) = self.session_status.clone() else {
            self.set_toast("当前无活跃 Session", true, cx);
            return;
        };

        let key = self.active_tab_key();
        let takeover_key = takeover_pending_key(&cached_st.session.id, member_name);
        let alt_key = takeover_pending_key(&key, member_name);
        if self.pending_takeovers.contains(&takeover_key)
            || self.pending_takeovers.contains(&alt_key)
        {
            self.set_toast(
                format!("@{member_name} 正在执行中断接管，请稍候..."),
                false,
                cx,
            );
            return;
        }

        self.focus_or_open_agent_tab(&key, member_name, cx);

        let already_running = self
            .find_live_agent_terminal(&key, member_name, cx)
            .is_some();

        if already_running {
            if let Some(set) = self.session_tabs.get_mut(&key) {
                for tab in &mut set.tabs {
                    if let TabKind::AgentCli {
                        member_name: m,
                        terminal,
                        ..
                    } = &mut tab.kind
                    {
                        if m == member_name {
                            if let Some(tv) = terminal.take() {
                                tv.read(cx).session().close();
                            }
                        }
                    }
                }
            }
            self.set_toast(format!("已停止 @{member_name} 原生终端"), false, cx);
            cx.notify();
            return;
        }

        // Re-fetch latest session.status before launching so newly bound native_session_id is always used.
        let st = match self.daemon.session_status(&cached_st.session.id) {
            Ok(mut fresh) => {
                sort_members_for_display(&mut fresh.members);
                if self.active_session_id == fresh.session.id {
                    self.session_status = Some(fresh.clone());
                }
                fresh
            }
            Err(_) => cached_st,
        };
        let Some(member) = st.members.iter().find(|m| m.name == member_name).cloned() else {
            self.set_toast(format!("未找到成员 @{member_name}"), true, cx);
            return;
        };

        match TerminalSession::spawn_agent_cli(
            &self.daemon,
            &st.session,
            &member,
            &st.members,
            &self.prefs,
            100,
            30,
        ) {
            Ok(sess) => {
                self.attach_spawned_agent_terminal(&key, member_name, sess, true, window, cx);
                self.set_toast(
                    format!("已启动 @{} 原生 CLI ({})", member.name, member.driver),
                    false,
                    cx,
                );
            }
            Err(err) => {
                self.set_toast(format!("启动 @{} 终端失败: {err}", member.name), true, cx);
            }
        }
        cx.notify();
    }

    /// Interrupts a background headless turn cleanly (`worker.state -> hibernated(human_takeover)`),
    /// refreshes `session.status` to obtain the latest `native_session_id`, spawns the native CLI PTY
    /// with `worker.terminal_bridge`, and only restores `worker.state -> waiting` once the bridge is
    /// confirmed registered on `hived` (with guaranteed guarded fallback recovery on spawn failure
    /// or early exit so the member never remains stranded in `hibernated(human_takeover)`).
    pub fn interrupt_and_launch_agent_terminal(
        &mut self,
        member_name: &str,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let sid = self.active_session_id.clone();
        if sid.is_empty() {
            self.set_toast("当前无活跃 Session", true, cx);
            return;
        }

        let key = self.active_tab_key();
        if let Some(tv) = self.find_live_agent_terminal(&key, member_name, cx) {
            self.focus_or_open_agent_tab(&key, member_name, cx);
            let fh = tv.read(cx).focus_handle(cx);
            window.focus(&fh, cx);
            self.set_toast(format!("已聚焦运行中的 @{member_name} 原生终端"), false, cx);
            return;
        }

        let takeover_key = takeover_pending_key(&sid, member_name);
        if !self.pending_takeovers.insert(takeover_key.clone()) {
            return;
        }

        self.set_toast(
            format!("正在中断 @{member_name} 后台无头轮次并拉取最新会话..."),
            false,
            cx,
        );

        let daemon_interrupt = self.daemon.clone();
        let daemon_restore = self.daemon.clone();
        let sid_interrupt = sid.clone();
        let sid_restore = sid.clone();
        let mname = member_name.to_string();
        let mname_interrupt = mname.clone();
        let mname_restore = mname.clone();

        enum TakeoverPostAction {
            WaitBridge {
                sess: Arc<TerminalSession>,
                base_live: i32,
            },
            FallbackRestore,
        }

        cx.spawn_in(window, async move |this, cx| {
            let settled = cx
                .background_executor()
                .spawn(async move {
                    interrupt_and_wait_member_settled(
                        &daemon_interrupt,
                        &sid_interrupt,
                        &mname_interrupt,
                        Duration::from_millis(1500),
                        Duration::from_millis(80),
                    )
                })
                .await;

            let post_action = this
                .update_in(cx, |app, window, cx| {
                    app.pending_takeovers.remove(&takeover_key);
                    match settled {
                        Err(err) => {
                            app.set_toast(
                                format!("中断 @{mname} 无头轮次失败: {err}"),
                                true,
                                cx,
                            );
                            TakeoverPostAction::FallbackRestore
                        }
                        Ok((mut fresh_st, fresh_member)) => {
                            let base_live = fresh_member.live_terminals;
                            sort_members_for_display(&mut fresh_st.members);
                            let is_current_session = app.active_session_id == sid;
                            if is_current_session {
                                app.session_status = Some(fresh_st.clone());
                            }
                            // Double-check live terminal on main thread to eliminate any concurrent double-PTY race.
                            if let Some(existing_tv) =
                                app.find_live_agent_terminal(&sid, &mname, cx)
                            {
                                app.focus_or_open_agent_tab(&sid, &mname, cx);
                                if is_current_session {
                                    let fh = existing_tv.read(cx).focus_handle(cx);
                                    window.focus(&fh, cx);
                                }
                                let existing_sess = existing_tv.read(cx).session().clone();
                                app.set_toast(
                                    format!("已切至运行中的 @{mname} 原生 CLI 终端"),
                                    false,
                                    cx,
                                );
                                cx.notify();
                                return TakeoverPostAction::WaitBridge {
                                    sess: existing_sess,
                                    base_live,
                                };
                            }
                            match TerminalSession::spawn_agent_cli(
                                &app.daemon,
                                &fresh_st.session,
                                &fresh_member,
                                &fresh_st.members,
                                &app.prefs,
                                100,
                                30,
                            ) {
                                Ok(sess) => {
                                    app.attach_spawned_agent_terminal(
                                        &sid,
                                        &mname,
                                        sess.clone(),
                                        is_current_session,
                                        window,
                                        cx,
                                    );
                                    app.set_toast(
                                        format!(
                                            "已中断无头轮次并接管 @{} 原生 CLI ({})",
                                            fresh_member.name, fresh_member.driver
                                        ),
                                        false,
                                        cx,
                                    );
                                    cx.notify();
                                    TakeoverPostAction::WaitBridge { sess, base_live }
                                }
                                Err(err) => {
                                    app.set_toast(
                                        format!("启动 @{} 原生终端失败: {err}", fresh_member.name),
                                        true,
                                        cx,
                                    );
                                    cx.notify();
                                    TakeoverPostAction::FallbackRestore
                                }
                            }
                        }
                    }
                })
                .unwrap_or(TakeoverPostAction::FallbackRestore);

            let restored = match post_action {
                TakeoverPostAction::WaitBridge { sess, base_live } => cx
                    .background_executor()
                    .spawn(async move {
                        wait_for_bridge_and_restore_waiting(
                            &daemon_restore,
                            &sid_restore,
                            &mname_restore,
                            base_live,
                            || sess.is_alive(),
                            Duration::from_secs(4),
                            Duration::from_millis(50),
                        )
                    })
                    .await,
                TakeoverPostAction::FallbackRestore => cx
                    .background_executor()
                    .spawn(async move {
                        restore_waiting_if_human_takeover(
                            &daemon_restore,
                            &sid_restore,
                            &mname_restore,
                        )
                    })
                    .await,
            };

            if restored {
                let _ = this.update(cx, |app, cx| {
                    app.refresh_active_data(false, cx);
                });
            }
        })
        .detach();
    }

    /// Guarantees that any newly opened or resumed standalone Agent CLI tab is mounted under a
    /// real, expanded Hive Session (and visible in the left sidebar tree under that Session).
    fn ensure_target_hive_session_for_agent(
        &mut self,
        session_id_override: Option<String>,
        cx: &mut Context<Self>,
    ) -> Option<String> {
        if let Some(sid) = session_id_override {
            let trimmed = sid.trim().to_string();
            if !trimmed.is_empty() {
                if trimmed != self.active_session_id {
                    self.select_session(trimmed.clone(), cx);
                }
                self.left_focus_is_project = false;
                self.plan_focused = false;
                self.collapsed_sessions.remove(&trimmed);
                if let Some(root) = self
                    .sessions
                    .iter()
                    .find(|s| s.id == trimmed)
                    .map(|s| s.repo_root.clone())
                {
                    self.collapsed_projects
                        .retain(|p| !paths_refer_same_dir(p, &root));
                }
                return Some(trimmed);
            }
        }

        if self.left_focus_is_project || self.active_session_id.is_empty() {
            let proj_root = if !self.selected_project_root.trim().is_empty() {
                self.selected_project_root.clone()
            } else {
                self.current_work_dir()
            };
            if let Some(matched_sid) = self
                .sessions
                .iter()
                .filter(|s| paths_refer_same_dir(&s.repo_root, &proj_root))
                .max_by_key(|s| s.updated_at.max(s.created_at))
                .map(|s| s.id.clone())
            {
                if matched_sid != self.active_session_id {
                    self.select_session(matched_sid.clone(), cx);
                }
            } else if Path::new(&proj_root).is_dir() {
                let norm = std::fs::canonicalize(&proj_root)
                    .unwrap_or_else(|_| PathBuf::from(&proj_root))
                    .to_string_lossy()
                    .to_string();
                let proj_name = self.project_display_name(&norm);
                let default_drv = self.preferred_installed_driver();
                if let Ok(res) = self.daemon.create_session_ext(
                    &proj_name,
                    &norm,
                    &default_drv,
                    "",
                    "solo",
                    &[],
                ) {
                    if let Ok(list) = self.daemon.list_sessions() {
                        self.sessions = list;
                    }
                    self.select_session(res.session.id, cx);
                }
            }
        }

        if !self.active_session_id.is_empty() {
            let sid = self.active_session_id.clone();
            self.left_focus_is_project = false;
            self.plan_focused = false;
            self.collapsed_sessions.remove(&sid);
            if let Some(root) = self
                .sessions
                .iter()
                .find(|s| s.id == sid)
                .map(|s| s.repo_root.clone())
            {
                self.collapsed_projects
                    .retain(|p| !paths_refer_same_dir(p, &root));
            }
            Some(sid)
        } else {
            None
        }
    }

    /// Focuses a standalone Agent CLI tab mounted under a Hive Session from the left sidebar tree.
    pub fn focus_mounted_agent_tab(
        &mut self,
        session_id: String,
        tab_id: Option<u64>,
        saved_idx: usize,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        if !session_id.is_empty() && session_id != self.active_session_id {
            self.select_session(session_id.clone(), cx);
        }
        self.left_focus_is_project = false;
        self.plan_focused = false;
        self.history_scope = HistoryScope::Session;
        self.collapsed_sessions.remove(&session_id);
        self.ensure_session_tabs_restored(cx);

        let key = if session_id.is_empty() {
            self.active_tab_key()
        } else {
            session_id
        };
        let target = self.session_tabs.get(&key).and_then(|set| {
            tab_id
                .and_then(|tid| set.tabs.iter().position(|t| t.id == tid))
                .or_else(|| (saved_idx < set.tabs.len()).then_some(saved_idx))
                .map(|idx| (idx, set.tabs[idx].id))
        });

        if let Some((idx, tid)) = target {
            let is_hib = self.hibernated_tabs.contains(&tid);
            self.activate_tab(idx, window, cx);
            if is_hib {
                self.wake_hibernated_tab(tid, window, cx);
            }
        } else {
            cx.notify();
        }
    }

    /// Closes a standalone Agent CLI tab mounted under a Hive Session (whether live or persisted).
    pub fn close_mounted_agent_tab(
        &mut self,
        session_id: String,
        tab_id: Option<u64>,
        saved_idx: usize,
        cx: &mut Context<Self>,
    ) {
        if session_id == self.active_session_id {
            let target_idx = self.session_tabs.get(&session_id).and_then(|set| {
                tab_id
                    .and_then(|tid| set.tabs.iter().position(|t| t.id == tid))
                    .or_else(|| (saved_idx < set.tabs.len()).then_some(saved_idx))
            });
            if let Some(idx) = target_idx {
                self.force_close_tab_at(idx, cx);
                return;
            }
        }

        if let Some(set) = self.session_tabs.get_mut(&session_id) {
            let target_idx = tab_id
                .and_then(|tid| set.tabs.iter().position(|t| t.id == tid))
                .or_else(|| (saved_idx < set.tabs.len()).then_some(saved_idx));
            if let Some(idx) = target_idx {
                let removed = set.tabs.remove(idx);
                let removed_standalone_binding = match &removed.kind {
                    TabKind::Shell {
                        agent_driver: Some(_),
                        native_session_id: Some(nid),
                        ..
                    } if !nid.trim().is_empty() => {
                        self.tab_uids
                            .remove(&removed.id)
                            .map(|uid| (nid.trim().to_string(), uid))
                    }
                    _ => {
                        self.tab_uids.remove(&removed.id);
                        None
                    }
                };
                match removed.kind {
                    TabKind::AgentCli {
                        terminal: Some(tv), ..
                    }
                    | TabKind::Shell { terminal: tv, .. } => {
                        tv.read(cx).session().close();
                    }
                    _ => {}
                }
                if let Some((nid, uid)) = removed_standalone_binding {
                    let daemon = self.daemon.clone();
                    let sid_rel = session_id.clone();
                    cx.background_executor()
                        .spawn(async move {
                            let _ = daemon.release_agent_session(
                                &nid,
                                &sid_rel,
                                "standalone_tab",
                                &uid,
                            );
                        })
                        .detach();
                }
                set.secondary_tab_ids.remove(&removed.id);
                if set.split_right_tab_id == Some(removed.id) {
                    set.split_right_tab_id = None;
                }
                if set.primary_active_tab_id == Some(removed.id) {
                    set.primary_active_tab_id = None;
                }
                set.rebalance_pane_groups();
                self.tab_pty_ids.remove(&removed.id);
                self.pinned_tab_ids.remove(&removed.id);
                self.hibernated_tabs.remove(&removed.id);
                self.hibernated_snapshots.remove(&removed.id);
                self.last_tab_activity.remove(&removed.id);
                self.save_prefs();
                cx.notify();
                return;
            }
        }

        if let Some(saved) = self.prefs.session_tabs.get_mut(&session_id) {
            if saved_idx < saved.tabs.len() {
                let removed = saved.tabs.remove(saved_idx);
                let pty_to_kill = match removed {
                    SavedTabDescriptor::Agent { pty_id, .. }
                    | SavedTabDescriptor::Shell { pty_id, .. } => pty_id,
                    _ => None,
                };
                if let Some(pid) = pty_to_kill {
                    crate::terminal::pty_host::kill_hosted_pty(self.daemon.hive_home(), &pid);
                }
                if saved.active_index >= saved.tabs.len() {
                    saved.active_index = saved.tabs.len().saturating_sub(1);
                }
                self.save_prefs();
                cx.notify();
            }
        }
    }

    /// Launches a standalone interactive Agent CLI session tab directly inside the target (or active)
    /// Hive Session workspace, with its official brand logo and immediate keyboard focus.
    pub fn open_standalone_agent_tab(
        &mut self,
        session_id_override: Option<String>,
        driver_id: &str,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        self.ensure_target_hive_session_for_agent(session_id_override, cx);
        let work_dir = self.current_work_dir();
        let extra_dirs = self
            .active_session()
            .map(|s| s.effective_extra_dirs(&work_dir))
            .unwrap_or_default();
        let display_name = agent_display_name(driver_id);
        let key = self.active_tab_key();
        let existing_same = self
            .session_tabs
            .get(&key)
            .map(|set| {
                set.tabs
                    .iter()
                    .filter(|t| {
                        matches!(
                            &t.kind,
                            TabKind::Shell {
                                agent_driver: Some(d),
                                ..
                            } if d.eq_ignore_ascii_case(driver_id)
                        )
                    })
                    .count()
            })
            .unwrap_or(0);
        let tab_title = if existing_same == 0 {
            display_name.clone()
        } else {
            format!("{display_name} #{}", existing_same + 1)
        };
        let sid_now = self.active_session_id.clone();

        match TerminalSession::spawn_standalone_agent_cli(
            &self.daemon,
            &sid_now,
            driver_id,
            None,
            tab_title.clone(),
            &work_dir,
            &extra_dirs,
            &self.prefs,
            100,
            30,
        ) {
            Ok(sess) => {
                let hosted_pty_id = sess.pty_id().map(str::to_string);
                let tv = self.create_terminal_view(sess, cx);
                self.webview_host.borrow().yield_focus_to_parent();
                let fh = tv.read(cx).focus_handle(cx);
                window.focus(&fh, cx);
                let id = self.alloc_tab_id();
                self.touch_tab_activity(id);
                if let Some(pid) = hosted_pty_id {
                    self.tab_pty_ids.insert(id, pid);
                }
                let target_secondary = self.new_tab_target_secondary;
                self.new_tab_target_secondary = false;
                let set = self.session_tabs.entry(key).or_default();
                set.tabs.push(WorkspaceTab {
                    id,
                    title: tab_title,
                    kind: TabKind::Shell {
                        work_dir,
                        terminal: tv,
                        agent_driver: Some(driver_id.to_string()),
                        native_session_id: None,
                        started_at: chrono::Utc::now().timestamp(),
                    },
                });
                if target_secondary && set.tabs.len() >= 2 {
                    set.assign_tab_to_secondary(id, true);
                } else {
                    set.primary_active_tab_id = Some(id);
                    set.focused_pane_is_secondary = false;
                    set.active_index = set.tabs.len() - 1;
                    set.rebalance_pane_groups();
                }
                self.new_tab_menu_open = false;
                self.pending_focus_active_pane = false;
                self.save_prefs();
                self.set_toast(format!("已新建 {display_name} 智能体会话"), false, cx);
                cx.notify();
            }
            Err(err) => {
                self.set_toast(format!("启动 {display_name} 会话失败: {err}"), true, cx);
            }
        }
    }

    /// Executes the top match when pressing Enter inside the top-bar `+` popover search box.
    pub fn execute_new_tab_search_first_match(
        &mut self,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let q = self.new_tab_search_input.read(cx).text().trim().to_string();
        let q_lower = q.to_lowercase();
        let home_dir = std::env::var("HOME")
            .map(PathBuf::from)
            .unwrap_or_else(|_| PathBuf::from("."));
        let installed_agents: Vec<_> = discover_all_agents(&self.prefs, &home_dir)
            .into_iter()
            .filter(|a| a.installed && a.enabled)
            .collect();

        if q.is_empty() {
            if let Some(first) = installed_agents.first() {
                self.open_standalone_agent_tab(None, first.id, window, cx);
            } else {
                self.new_tab_menu_open = false;
                self.open_shell_tab(None, None, window, cx);
            }
            return;
        }

        // 1. Direct URL input
        let looks_like_url = q_lower.starts_with("http://")
            || q_lower.starts_with("https://")
            || q_lower.starts_with("localhost:")
            || q_lower.starts_with("127.0.0.1:")
            || (!q.contains(' ')
                && (q_lower.ends_with(".com")
                    || q_lower.ends_with(".org")
                    || q_lower.ends_with(".io")
                    || q_lower.ends_with(".dev")
                    || q_lower.ends_with(".ai")));
        if looks_like_url {
            self.new_tab_menu_open = false;
            let is_pdf = q_lower.ends_with(".pdf");
            self.open_web_tab(q, None, is_pdf, cx);
            return;
        }

        // 2. Matching installed agent
        if let Some(agent) = installed_agents.iter().find(|a| {
            a.display_name.to_lowercase().contains(&q_lower)
                || a.id.to_lowercase().contains(&q_lower)
                || a.detect_cmd.to_lowercase().contains(&q_lower)
        }) {
            let drv = agent.id;
            self.open_standalone_agent_tab(None, drv, window, cx);
            return;
        }

        // 3. Matching open tab
        let key = self.active_tab_key();
        if let Some(tab_idx) = self.session_tabs.get(&key).and_then(|set| {
            set.tabs
                .iter()
                .position(|t| t.title.to_lowercase().contains(&q_lower))
        }) {
            self.new_tab_menu_open = false;
            self.activate_tab(tab_idx, window, cx);
            return;
        }

        // 4. Matching agent history entry
        if let Some(entry) = self
            .agent_history
            .iter()
            .find(|e| {
                e.title.to_lowercase().contains(&q_lower)
                    || e.project_name.to_lowercase().contains(&q_lower)
                    || e.session_id.to_lowercase().contains(&q_lower)
            })
            .cloned()
        {
            self.new_tab_menu_open = false;
            self.resume_agent_history_entry(entry, false, window, cx);
            return;
        }

        // 5. Matching workspace file
        let work_dir = self.current_work_dir();
        if let Some(file_entry) =
            scan_file_tree_for_search(Path::new(&work_dir), &q, self.show_hidden_files)
                .into_iter()
                .find(|e| !e.is_dir)
        {
            self.new_tab_menu_open = false;
            self.open_file_tab(work_dir, file_entry.rel_path, cx);
            return;
        }

        self.new_tab_menu_open = false;
        self.focus_active_center_pane(window, cx);
        cx.notify();
    }

    pub fn open_shell_tab(
        &mut self,
        work_dir_override: Option<String>,
        initial_cmd: Option<String>,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let work_dir = work_dir_override.unwrap_or_else(|| self.current_work_dir());
        let folder = Path::new(&work_dir)
            .file_name()
            .map(|s| s.to_string_lossy().to_string())
            .unwrap_or_else(|| "shell".to_string());

        match TerminalSession::spawn_shell_hosted(
            Some(self.daemon.hive_home()),
            &work_dir,
            Some(&self.prefs),
            100,
            30,
        ) {
            Ok(sess) => {
                let hosted_pty_id = sess.pty_id().map(str::to_string);
                if let Some(cmd) = initial_cmd {
                    sess.send_command_line(&cmd);
                }
                let tv = self.create_terminal_view(sess, cx);
                self.webview_host.borrow().yield_focus_to_parent();
                let fh = tv.read(cx).focus_handle(cx);
                window.focus(&fh, cx);
                let id = self.alloc_tab_id();
                self.touch_tab_activity(id);
                if let Some(pid) = hosted_pty_id {
                    self.tab_pty_ids.insert(id, pid);
                }
                let target_secondary = self.new_tab_target_secondary;
                self.new_tab_target_secondary = false;
                let key = self.active_tab_key();
                let set = self.session_tabs.entry(key).or_default();
                set.tabs.push(WorkspaceTab {
                    id,
                    title: format!("Shell: {folder}"),
                    kind: TabKind::Shell {
                        work_dir,
                        terminal: tv,
                        agent_driver: None,
                        native_session_id: None,
                        started_at: chrono::Utc::now().timestamp(),
                    },
                });
                if target_secondary && set.tabs.len() >= 2 {
                    set.assign_tab_to_secondary(id, true);
                } else {
                    set.primary_active_tab_id = Some(id);
                    set.focused_pane_is_secondary = false;
                    set.active_index = set.tabs.len() - 1;
                    set.rebalance_pane_groups();
                }
                self.save_prefs();
                cx.notify();
            }
            Err(err) => {
                self.set_toast(format!("打开 Shell 失败: {err}"), true, cx);
            }
        }
    }

    /// Splits a new terminal into the independent RIGHT split pane group, inheriting the source
    /// tab's working directory (or current session work dir).
    pub fn split_terminal_right_from_tab(
        &mut self,
        source_tab_id: u64,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let key = self.active_tab_key();
        let source_work_dir = self
            .session_tabs
            .get(&key)
            .and_then(|set| set.tabs.iter().find(|t| t.id == source_tab_id))
            .and_then(|tab| match &tab.kind {
                TabKind::AgentCli {
                    terminal: Some(tv), ..
                } => Some(tv.read(cx).session().work_dir.clone()),
                TabKind::Shell { work_dir, .. } => Some(work_dir.clone()),
                TabKind::FilePreview { root_dir, .. } => Some(root_dir.clone()),
                TabKind::Diff { work_dir, .. } => Some(work_dir.clone()),
                _ => None,
            })
            .filter(|d| !d.trim().is_empty() && Path::new(d).is_dir());

        self.new_tab_target_secondary = true;
        self.open_shell_tab(source_work_dir, None, window, cx);
    }

    pub fn get_or_load_attachment_thumb(
        &self,
        abs_path: &str,
    ) -> Option<(Arc<RenderImage>, u32, u32)> {
        if let Some(cached) = self.attachment_thumb_cache.borrow().get(abs_path) {
            return cached.clone();
        }
        let loaded = load_attachment_thumbnail_bgra(abs_path);
        let mut cache = self.attachment_thumb_cache.borrow_mut();
        if cache.len() >= 48 {
            cache.clear();
        }
        cache.insert(abs_path.to_string(), loaded.clone());
        loaded
    }

    pub fn open_terminal_attachment_on_right(
        &mut self,
        tab_id: u64,
        abs_path: &str,
        cx: &mut Context<Self>,
    ) {
        self.attachments_popover_tab = None;
        self.hovered_attachment_card = None;
        let path_obj = Path::new(abs_path);
        if !path_obj.exists() {
            self.set_toast("附件文件已不存在于磁盘", true, cx);
            return;
        }
        if let (Some(parent), Some(name)) = (
            path_obj.parent().and_then(|d| d.to_str()),
            path_obj.file_name().and_then(|n| n.to_str()),
        ) {
            self.open_file_from_terminal(
                Some(tab_id),
                parent.to_string(),
                name.to_string(),
                None,
                true,
                cx,
            );
        }
    }

    pub fn on_attachment_hover_enter(
        &mut self,
        tab_id: u64,
        path: String,
        cx: &mut Context<Self>,
    ) {
        self.attachment_hover_seq = self.attachment_hover_seq.wrapping_add(1);
        if self.attachments_popover_tab.is_some() {
            return;
        }
        let next = Some((tab_id, path));
        if self.hovered_attachment_card != next {
            self.hovered_attachment_card = next;
            cx.notify();
        }
    }

    pub fn on_attachment_hover_leave(
        &mut self,
        tab_id: u64,
        path: String,
        cx: &mut Context<Self>,
    ) {
        self.attachment_hover_seq = self.attachment_hover_seq.wrapping_add(1);
        let seq = self.attachment_hover_seq;
        cx.spawn(async move |this, cx| {
            cx.background_executor()
                .timer(Duration::from_millis(180))
                .await;
            let _ = this.update(cx, |app, cx| {
                if app.attachment_hover_seq == seq
                    && app.hovered_attachment_card.as_ref() == Some(&(tab_id, path))
                {
                    app.hovered_attachment_card = None;
                    cx.notify();
                }
            });
        })
        .detach();
    }

    pub fn copy_terminal_attachment(
        &mut self,
        abs_path: &str,
        kind: TerminalAttachmentKind,
        cx: &mut Context<Self>,
    ) {
        let ok = copy_attachment_to_system_clipboard(Path::new(abs_path), kind);
        if !ok {
            cx.write_to_clipboard(ClipboardItem::new_string(abs_path.to_string()));
        }
        let msg = if kind == TerminalAttachmentKind::Image && ok {
            "已复制图片到剪贴板"
        } else if kind == TerminalAttachmentKind::File && ok {
            "已复制文件与路径到剪贴板"
        } else {
            "已复制附件路径"
        };
        self.set_toast(msg, false, cx);
    }

    fn find_terminal_session_by_tab_id(
        &self,
        tab_id: u64,
        cx: &Context<Self>,
    ) -> Option<Arc<TerminalSession>> {
        for set in self.session_tabs.values() {
            if let Some(tab) = set.tabs.iter().find(|t| t.id == tab_id) {
                return match &tab.kind {
                    TabKind::AgentCli {
                        terminal: Some(tv), ..
                    }
                    | TabKind::Shell { terminal: tv, .. } => Some(tv.read(cx).session().clone()),
                    _ => None,
                };
            }
        }
        None
    }

    fn close_preview_tabs_matching_path(&mut self, abs_path: &str, cx: &mut Context<Self>) {
        let target_canon = std::fs::canonicalize(abs_path)
            .unwrap_or_else(|_| PathBuf::from(abs_path));
        let key = self.active_tab_key();
        let to_close: Vec<usize> = self
            .session_tabs
            .get(&key)
            .map(|set| {
                set.tabs
                    .iter()
                    .enumerate()
                    .filter_map(|(i, t)| match &t.kind {
                        TabKind::FilePreview {
                            root_dir, rel_path, ..
                        } => {
                            let full = Path::new(root_dir).join(rel_path);
                            let full_canon = std::fs::canonicalize(&full).unwrap_or_else(|_| full.clone());
                            if full_canon == target_canon || full.to_string_lossy() == abs_path {
                                Some(i)
                            } else {
                                None
                            }
                        }
                        _ => None,
                    })
                    .collect()
            })
            .unwrap_or_default();
        for idx in to_close.into_iter().rev() {
            self.close_tab_at(idx, cx);
        }
    }

    pub fn delete_terminal_attachment(
        &mut self,
        tab_id: u64,
        abs_path: &str,
        cx: &mut Context<Self>,
    ) {
        let retracted = self
            .find_terminal_session_by_tab_id(tab_id, cx)
            .is_some_and(|sess| sess.try_retract_unsubmitted_attachment(abs_path));

        let path_obj = Path::new(abs_path);
        let is_managed = is_managed_pasted_image_path(path_obj);
        let mut deleted_disk = false;
        if is_managed {
            self.close_preview_tabs_matching_path(abs_path, cx);
            if std::fs::remove_file(path_obj).is_ok() {
                deleted_disk = true;
            }
            self.attachment_thumb_cache.borrow_mut().remove(abs_path);
        }

        let mut empty_now = false;
        if let Some(list) = self.terminal_attachments.get_mut(&tab_id) {
            list.retain(|a| a.path != abs_path);
            empty_now = list.is_empty();
        }
        if empty_now {
            self.terminal_attachments.remove(&tab_id);
            if self.attachments_popover_tab == Some(tab_id) {
                self.attachments_popover_tab = None;
            }
        }
        if self
            .hovered_attachment_card
            .as_ref()
            .is_some_and(|(tid, pth)| *tid == tab_id && pth == abs_path)
        {
            self.hovered_attachment_card = None;
        }

        let msg = match (is_managed, deleted_disk, retracted) {
            (true, true, true) => "已从当前输入移除并彻底删除粘贴截图",
            (true, true, false) => "已彻底删除本地粘贴截图文件",
            (true, false, true) => "已从当前输入与附件栏移除粘贴截图",
            (true, false, false) => "已移除粘贴截图记录",
            (false, _, true) => "已从当前输入与附件栏移除（原文件已安全保留）",
            (false, _, false) => "已从附件栏移除记录（原文件已安全保留）",
        };
        self.set_toast(msg, false, cx);
        cx.notify();
    }

    pub fn clear_all_terminal_attachments_for_tab(
        &mut self,
        tab_id: u64,
        cx: &mut Context<Self>,
    ) {
        let items = self
            .terminal_attachments
            .remove(&tab_id)
            .unwrap_or_default();
        if self.attachments_popover_tab == Some(tab_id) {
            self.attachments_popover_tab = None;
        }
        if self
            .hovered_attachment_card
            .as_ref()
            .is_some_and(|(tid, _)| *tid == tab_id)
        {
            self.hovered_attachment_card = None;
        }
        let sess_opt = self.find_terminal_session_by_tab_id(tab_id, cx);
        let mut deleted_managed = 0usize;
        let mut retracted_cnt = 0usize;
        for att in &items {
            if let Some(ref sess) = sess_opt {
                if sess.try_retract_unsubmitted_attachment(&att.path) {
                    retracted_cnt += 1;
                }
            }
            if is_managed_pasted_image_path(Path::new(&att.path)) {
                self.close_preview_tabs_matching_path(&att.path, cx);
                if std::fs::remove_file(&att.path).is_ok() {
                    deleted_managed += 1;
                }
                self.attachment_thumb_cache.borrow_mut().remove(&att.path);
            }
        }
        let msg = if deleted_managed > 0 && retracted_cnt > 0 {
            format!("已清理 {} 项附件（撤回 {retracted_cnt} 项未提交输入，删除 {deleted_managed} 张临时截图）", items.len())
        } else if deleted_managed > 0 {
            format!("已清理 {} 项附件并删除 {deleted_managed} 张临时粘贴截图", items.len())
        } else {
            format!("已清空 {} 项附件记录（外部原文件已保留）", items.len())
        };
        self.set_toast(msg, false, cx);
        cx.notify();
    }

    pub fn total_live_pty_count(&self, cx: &Context<Self>) -> usize {
        let mut count = 0usize;
        for set in self.session_tabs.values() {
            for tab in &set.tabs {
                if self.hibernated_tabs.contains(&tab.id) {
                    continue;
                }
                match &tab.kind {
                    TabKind::AgentCli {
                        terminal: Some(tv), ..
                    }
                    | TabKind::Shell { terminal: tv, .. } => {
                        if tv.read(cx).session().is_alive() {
                            count += 1;
                        }
                    }
                    _ => {}
                }
            }
        }
        count
    }

    pub fn toggle_resource_popover(&mut self, cx: &mut Context<Self>) {
        self.resource_popover_open = !self.resource_popover_open;
        if self.resource_popover_open {
            self.ports_popover_open = false;
            self.quota_popover_open = false;
            self.new_tab_menu_open = false;
            self.project_add_menu_open = false;
            self.project_group_add_menu_id = None;
            self.context_menu = None;
            self.hovered_attachment_card = None;
            self.webview_host.borrow_mut().hide();
            self.refresh_resource_and_ports_async(cx);
        }
        cx.notify();
    }

    pub fn toggle_ports_popover(&mut self, cx: &mut Context<Self>) {
        self.ports_popover_open = !self.ports_popover_open;
        if self.ports_popover_open {
            self.resource_popover_open = false;
            self.quota_popover_open = false;
            self.new_tab_menu_open = false;
            self.project_add_menu_open = false;
            self.project_group_add_menu_id = None;
            self.context_menu = None;
            self.hovered_attachment_card = None;
            self.webview_host.borrow_mut().hide();
            self.refresh_resource_and_ports_async(cx);
        }
        cx.notify();
    }

    fn build_resource_probe_input(&self, cx: &Context<Self>) -> ResourceProbeInput {
        let mut project_specs: Vec<ProjectScopeSpec> = Vec::new();
        let mut seen_roots: HashSet<String> = HashSet::new();

        let mut register_proj = |root: &str, extras: Vec<String>| {
            let trimmed = root.trim();
            if trimmed.is_empty() {
                return;
            }
            let norm = std::fs::canonicalize(trimmed)
                .map(|p| p.to_string_lossy().to_string())
                .unwrap_or_else(|_| trimmed.to_string());
            if seen_roots.insert(norm) {
                let name = Path::new(trimmed)
                    .file_name()
                    .map(|n| n.to_string_lossy().to_string())
                    .filter(|s| !s.is_empty())
                    .unwrap_or_else(|| trimmed.to_string());
                project_specs.push(ProjectScopeSpec {
                    root: trimmed.to_string(),
                    name,
                    extra_dirs: extras,
                });
            }
        };

        for s in &self.sessions {
            let extras: Vec<String> = s.sub_repos.iter().map(|sr| sr.path.clone()).collect();
            register_proj(&s.repo_root, extras);
        }
        for root in &self.prefs.pinned_projects {
            register_proj(root, Vec::new());
        }
        if !self.selected_project_root.trim().is_empty() {
            register_proj(&self.selected_project_root, Vec::new());
        }

        let mut terminals: Vec<OpenTerminalProbe> = Vec::new();
        for (sess_key, set) in &self.session_tabs {
            let sess_opt = self.sessions.iter().find(|s| &s.id == sess_key);
            let (proj_root, sess_label, sid) = if let Some(s) = sess_opt {
                (s.repo_root.clone(), s.name.clone(), s.id.clone())
            } else if let Some(p_root) = sess_key.strip_prefix("proj:") {
                let nm = Path::new(p_root)
                    .file_name()
                    .map(|n| n.to_string_lossy().to_string())
                    .unwrap_or_else(|| p_root.to_string());
                (p_root.to_string(), nm, String::new())
            } else {
                let fallback = self.current_work_dir();
                let nm = Path::new(&fallback)
                    .file_name()
                    .map(|n| n.to_string_lossy().to_string())
                    .unwrap_or_else(|| "工作区".to_string());
                (fallback, nm, String::new())
            };
            let proj_name = Path::new(&proj_root)
                .file_name()
                .map(|n| n.to_string_lossy().to_string())
                .filter(|s| !s.is_empty())
                .unwrap_or_else(|| proj_root.clone());

            for (idx, tab) in set.tabs.iter().enumerate() {
                let is_hib = self.hibernated_tabs.contains(&tab.id);
                match &tab.kind {
                    TabKind::AgentCli {
                        terminal: Some(tv), ..
                    } => {
                        let sess = tv.read(cx).session();
                        terminals.push(OpenTerminalProbe {
                            session_key: sess_key.clone(),
                            session_id: sid.clone(),
                            session_label: sess_label.clone(),
                            project_root: proj_root.clone(),
                            project_name: proj_name.clone(),
                            tab_id: tab.id,
                            tab_index: idx,
                            title: tab.title.clone(),
                            is_agent: true,
                            is_hibernated: is_hib,
                            driver: None,
                            work_dir: sess.work_dir.clone(),
                            child_pid: sess.child_pid(),
                            alive: sess.is_alive(),
                        });
                    }
                    TabKind::Shell {
                        terminal: tv,
                        work_dir,
                        agent_driver,
                        ..
                    } => {
                        let sess = tv.read(cx).session();
                        let is_ag = agent_driver.is_some() || sess.is_agent;
                        terminals.push(OpenTerminalProbe {
                            session_key: sess_key.clone(),
                            session_id: sid.clone(),
                            session_label: sess_label.clone(),
                            project_root: proj_root.clone(),
                            project_name: proj_name.clone(),
                            tab_id: tab.id,
                            tab_index: idx,
                            title: tab.title.clone(),
                            is_agent: is_ag,
                            is_hibernated: is_hib,
                            driver: agent_driver.clone(),
                            work_dir: work_dir.clone(),
                            child_pid: sess.child_pid(),
                            alive: sess.is_alive(),
                        });
                    }
                    _ => {}
                }
            }
        }

        ResourceProbeInput {
            hive_pid: std::process::id(),
            hive_home: self.daemon.hive_home().to_path_buf(),
            projects: project_specs,
            terminals,
        }
    }

    pub fn refresh_resource_and_ports_async(&mut self, cx: &mut Context<Self>) {
        let input = self.build_resource_probe_input(cx);
        cx.spawn(async move |this, cx| {
            let snap = cx
                .background_executor()
                .spawn(async move { collect_resource_and_port_snapshot(input) })
                .await;
            let _ = this.update(cx, |app, cx| {
                app.resource_snapshot = snap;
                cx.notify();
            });
        })
        .detach();
    }

    pub fn jump_to_resource_terminal(
        &mut self,
        session_id: &str,
        project_root: &str,
        tab_id: u64,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        self.resource_popover_open = false;
        if !session_id.trim().is_empty() && session_id != self.active_session_id {
            self.select_session(session_id.to_string(), cx);
        } else if !project_root.trim().is_empty() && session_id.trim().is_empty() {
            self.select_project_root(project_root.to_string(), cx);
        }
        let key = self.active_tab_key();
        let pos = self
            .session_tabs
            .get(&key)
            .and_then(|set| set.tabs.iter().position(|t| t.id == tab_id));
        if let Some(idx) = pos {
            if self.hibernated_tabs.contains(&tab_id) {
                self.activate_tab(idx, window, cx);
                self.wake_hibernated_tab(tab_id, window, cx);
            } else {
                self.activate_tab(idx, window, cx);
            }
        }
        cx.notify();
    }

    pub fn close_terminal_tab_across_sessions(
        &mut self,
        session_key: &str,
        tab_id: u64,
        cx: &mut Context<Self>,
    ) {
        let active_key = self.active_tab_key();
        if session_key == active_key {
            self.close_tab_by_id(tab_id, cx);
            self.refresh_resource_and_ports_async(cx);
            return;
        }
        let mut closed = false;
        if let Some(set) = self.session_tabs.get_mut(session_key) {
            if let Some(pos) = set.tabs.iter().position(|t| t.id == tab_id) {
                let removed = set.tabs.remove(pos);
                let removed_standalone_binding = match &removed.kind {
                    TabKind::Shell {
                        agent_driver: Some(_),
                        native_session_id: Some(nid),
                        ..
                    } if !nid.trim().is_empty() => {
                        self.tab_uids
                            .remove(&removed.id)
                            .map(|uid| (nid.trim().to_string(), uid))
                    }
                    _ => {
                        self.tab_uids.remove(&removed.id);
                        None
                    }
                };
                if let Some(pty_id) = self.tab_pty_ids.remove(&removed.id) {
                    crate::terminal::pty_host::kill_hosted_pty(self.daemon.hive_home(), &pty_id);
                }
                match &removed.kind {
                    TabKind::AgentCli {
                        terminal: Some(tv), ..
                    }
                    | TabKind::Shell { terminal: tv, .. } => {
                        tv.read(cx).session().close();
                    }
                    _ => {}
                }
                if let Some((nid, uid)) = removed_standalone_binding {
                    let daemon = self.daemon.clone();
                    let sid_rel = session_key.to_string();
                    cx.background_executor()
                        .spawn(async move {
                            let _ = daemon.release_agent_session(
                                &nid,
                                &sid_rel,
                                "standalone_tab",
                                &uid,
                            );
                        })
                        .detach();
                }
                set.rebalance_pane_groups();
                self.pinned_tab_ids.remove(&removed.id);
                self.hibernated_tabs.remove(&removed.id);
                self.hibernated_snapshots.remove(&removed.id);
                self.last_tab_activity.remove(&removed.id);
                self.terminal_attachments.remove(&removed.id);
                closed = true;
            }
        }
        if closed {
            self.save_prefs();
            self.refresh_resource_and_ports_async(cx);
            cx.notify();
        }
    }

    pub fn hibernate_background_shells_now(&mut self, cx: &mut Context<Self>) {
        let active_key = self.active_tab_key();
        let mut protected_tab_ids: HashSet<u64> = HashSet::new();
        if let Some(set) = self.session_tabs.get(&active_key) {
            if let Some(t) = set.active_tab() {
                protected_tab_ids.insert(t.id);
            }
            if let Some(sec_idx) = set.resolved_split_right_index() {
                if let Some(t) = set.tabs.get(sec_idx) {
                    protected_tab_ids.insert(t.id);
                }
            }
        }
        let mut hibernated = 0usize;
        for set in self.session_tabs.values_mut() {
            for tab in &mut set.tabs {
                if self.hibernated_tabs.contains(&tab.id) || protected_tab_ids.contains(&tab.id) {
                    continue;
                }
                if let TabKind::Shell {
                    terminal,
                    agent_driver: None,
                    ..
                } = &mut tab.kind
                {
                    let sess = terminal.read(cx).session().clone();
                    if sess.is_alive() && !sess.is_agent {
                        let snap = sess.export_plain_snapshot(180);
                        if !snap.is_empty() {
                            self.hibernated_snapshots.insert(tab.id, snap);
                        }
                        sess.close();
                        self.hibernated_tabs.insert(tab.id);
                        hibernated += 1;
                    }
                }
            }
        }
        if hibernated > 0 {
            self.set_toast(format!("已休眠 {hibernated} 个后台 Shell 终端释放内存"), false, cx);
            self.refresh_resource_and_ports_async(cx);
        } else {
            self.set_toast("暂无可休眠的后台普通 Shell 终端", false, cx);
        }
        cx.notify();
    }

    pub fn cleanup_unused_pasted_images_now(&mut self, cx: &mut Context<Self>) {
        let mut protected: HashSet<String> = HashSet::new();
        for atts in self.terminal_attachments.values() {
            for a in atts {
                protected.insert(a.path.clone());
                if let Ok(canon) = std::fs::canonicalize(&a.path) {
                    protected.insert(canon.to_string_lossy().to_string());
                }
            }
        }
        let (removed, freed) =
            cleanup_pasted_images_cache(self.daemon.hive_home(), None, &protected);
        if removed > 0 {
            self.set_toast(
                format!("已清理 {removed} 张历史粘贴截图，释放 {}", format_mem_human(freed)),
                false,
                cx,
            );
            self.refresh_resource_and_ports_async(cx);
        } else {
            self.set_toast("没有可清理的未使用粘贴截图缓存", false, cx);
        }
    }

    /// Inserts an already-recorded image or file path back into the specified terminal tab.
    pub fn reinsert_terminal_attachment_into_tab(
        &mut self,
        tab_id: u64,
        attachment_path: &str,
        cx: &mut Context<Self>,
    ) {
        let key = self.active_tab_key();
        let target_sess = self
            .session_tabs
            .get(&key)
            .and_then(|set| set.tabs.iter().find(|t| t.id == tab_id))
            .and_then(|tab| match &tab.kind {
                TabKind::AgentCli {
                    terminal: Some(tv), ..
                }
                | TabKind::Shell { terminal: tv, .. } => Some(tv.read(cx).session().clone()),
                _ => None,
            });
        if let Some(sess) = target_sess {
            sess.paste_attachment_paths(&[attachment_path.to_string()]);
            self.attachments_popover_tab = None;
            self.pending_focus_active_pane = true;
            self.set_toast("已重新附加到终端", false, cx);
            cx.notify();
        }
    }

    pub fn close_tab_by_id(&mut self, tab_id: u64, cx: &mut Context<Self>) {
        let key = self.active_tab_key();
        let idx = self
            .session_tabs
            .get(&key)
            .and_then(|set| set.tabs.iter().position(|t| t.id == tab_id));
        if let Some(i) = idx {
            self.close_tab_at(i, cx);
        }
    }

    pub fn run_quick_command(&mut self, cmd: &QuickCommand, window: &mut Window, cx: &mut Context<Self>) {
        self.quick_commands_open = false;
        let key = self.active_tab_key();
        // If current active tab is a live Shell terminal, send directly to it; otherwise spawn a new Shell in current worktree!
        if let Some(set) = self.session_tabs.get(&key) {
            if let Some(tab) = set.active_tab() {
                if let TabKind::Shell { terminal, .. } = &tab.kind {
                    let sess = terminal.read(cx).session().clone();
                    if sess.is_alive() {
                        sess.send_command_line(&cmd.command);
                        let fh = terminal.read(cx).focus_handle(cx);
                        window.focus(&fh, cx);
                        self.set_toast(format!("已执行: {}", cmd.label), false, cx);
                        return;
                    }
                }
            }
        }
        self.open_shell_tab(None, Some(cmd.command.clone()), window, cx);
        self.set_toast(format!("已在新 Shell 中执行: {}", cmd.label), false, cx);
    }

    pub fn open_file_tab(&mut self, root_dir: String, rel_path: String, cx: &mut Context<Self>) {
        // Strictly validate workspace boundary (rejects `..`, absolute paths, NUL, and escaping symlinks)
        // for ALL file types including `.pdf` before resolving URLs or reading content.
        let (safe_abs, norm_rel) =
            match crate::fs_browser::resolve_safe_path(Path::new(&root_dir), &rel_path) {
                Ok(v) => v,
                Err(_) => {
                    self.set_toast("拒绝访问：文件路径越出工作区根目录", true, cx);
                    return;
                }
            };

        let ext = safe_abs
            .extension()
            .map(|e| e.to_string_lossy().to_lowercase())
            .unwrap_or_default();

        // `.pdf` and audio/video media files open cleanly in an on-demand Child WebView tab!
        if ext == "pdf" || crate::webview_host::media_kind_for_ext(&ext).is_some() {
            let is_pdf = ext == "pdf";
            let url = file_path_to_url(&safe_abs);
            let key = self.active_tab_key();
            if let Some(set) = self.session_tabs.get_mut(&key) {
                if let Some(pos) = set.tabs.iter().position(|t| {
                    matches!(&t.kind, TabKind::Web { url: u, .. } if u == &url)
                }) {
                    let tid = set.tabs[pos].id;
                    if set.secondary_tab_ids.contains(&tid) || set.split_right_tab_id == Some(tid) {
                        set.secondary_tab_ids.insert(tid);
                        set.split_right_tab_id = Some(tid);
                        set.focused_pane_is_secondary = true;
                    } else {
                        set.primary_active_tab_id = Some(tid);
                        set.focused_pane_is_secondary = false;
                    }
                    set.active_index = pos;
                    set.rebalance_pane_groups();
                    self.new_tab_target_secondary = false;
                    self.pending_focus_active_pane = true;
                    cx.notify();
                    return;
                }
            }
            let title = if is_pdf {
                safe_abs
                    .file_name()
                    .map(|s| format!("PDF: {}", s.to_string_lossy()))
                    .unwrap_or_else(|| "PDF 预览".to_string())
            } else {
                safe_abs
                    .file_name()
                    .map(|s| s.to_string_lossy().to_string())
                    .unwrap_or_else(|| "媒体播放".to_string())
            };
            self.open_web_tab(url, Some(title), is_pdf, cx);
            return;
        }

        let key = self.active_tab_key();
        if let Some(set) = self.session_tabs.get_mut(&key) {
            if let Some(pos) = set.tabs.iter().position(|t| {
                matches!(&t.kind, TabKind::FilePreview { root_dir: r, rel_path: p, .. } if r == &root_dir && p == &norm_rel)
            }) {
                let tid = set.tabs[pos].id;
                if set.secondary_tab_ids.contains(&tid) || set.split_right_tab_id == Some(tid) {
                    set.secondary_tab_ids.insert(tid);
                    set.split_right_tab_id = Some(tid);
                    set.focused_pane_is_secondary = true;
                } else {
                    set.primary_active_tab_id = Some(tid);
                    set.focused_pane_is_secondary = false;
                }
                set.active_index = pos;
                set.rebalance_pane_groups();
                self.new_tab_target_secondary = false;
                self.pending_focus_active_pane = true;
                cx.notify();
                return;
            }
        }

        let content = load_file_preview(Path::new(&root_dir), &norm_rel, &self.palette);
        let title = safe_abs
            .file_name()
            .map(|s| s.to_string_lossy().to_string())
            .unwrap_or_else(|| norm_rel.clone());
        let id = self.alloc_tab_id();
        let editor = self.create_editor_for_file_preview(
            id,
            &root_dir,
            &norm_rel,
            &ext,
            &content,
            cx,
        );
        let target_secondary = self.new_tab_target_secondary;
        self.new_tab_target_secondary = false;
        let set = self.session_tabs.entry(key).or_default();
        set.tabs.push(WorkspaceTab {
            id,
            title,
            kind: TabKind::FilePreview {
                root_dir,
                rel_path: norm_rel,
                ext,
                content,
                editor,
                is_dirty: false,
                image_zoom: 1.0,
                markdown_raw: false,
                markdown_mode: MarkdownViewMode::Reading,
                markdown_toc_open: true,
            },
        });
        if target_secondary && set.tabs.len() >= 2 {
            set.assign_tab_to_secondary(id, true);
        } else {
            set.primary_active_tab_id = Some(id);
            set.focused_pane_is_secondary = false;
            set.active_index = set.tabs.len() - 1;
            set.rebalance_pane_groups();
        }
        self.pending_focus_active_pane = true;
        self.save_prefs();
        cx.notify();
    }

    fn create_editor_for_file_preview(
        &self,
        tab_id: u64,
        root_dir: &str,
        rel_path: &str,
        ext: &str,
        content: &FilePreviewContent,
        cx: &mut Context<Self>,
    ) -> Option<Entity<CodeEditorView>> {
        let (initial_text, read_only) = match content {
            FilePreviewContent::Code {
                raw_text,
                truncated,
                ..
            } => (raw_text.as_str(), *truncated),
            FilePreviewContent::Markdown {
                raw_text,
                truncated,
                ..
            } => (raw_text.as_str(), *truncated),
            _ => return None,
        };
        let pal = self.palette;
        let ext_owned = if rel_path.trim().is_empty() {
            ext.to_string()
        } else {
            rel_path.to_string()
        };
        let word_wrap = self.prefs.editor_word_wrap;
        let ed = cx.new(|cx| {
            CodeEditorView::new(initial_text, ext_owned, pal, cx)
                .with_word_wrap(word_wrap)
                .with_read_only(read_only)
        });
        let rd_owned = root_dir.to_string();
        let rp_owned = rel_path.to_string();
        cx.subscribe(&ed, move |this, entity, ev: &CodeEditorEvent, cx| match ev {
            CodeEditorEvent::Changed { is_dirty } => {
                let latest_text = entity.read(cx).text().to_string();
                let pal_now = this.palette;
                for set in this.session_tabs.values_mut() {
                    for tab in &mut set.tabs {
                        if tab.id == tab_id {
                            if let TabKind::FilePreview {
                                content,
                                is_dirty: dirty_slot,
                                ..
                            } = &mut tab.kind
                            {
                                *dirty_slot = *is_dirty;
                                match content {
                                    FilePreviewContent::Code { raw_text, .. } => {
                                        *raw_text = latest_text.clone();
                                    }
                                    FilePreviewContent::Markdown { raw_text, doc, .. } => {
                                        *raw_text = latest_text.clone();
                                        let ws_root = Path::new(&rd_owned);
                                        let doc_abs = ws_root.join(&rp_owned);
                                        *doc = parse_markdown_document(
                                            &latest_text,
                                            Some(ws_root),
                                            doc_abs.parent(),
                                            &pal_now,
                                        );
                                    }
                                    _ => {}
                                }
                            }
                        }
                    }
                }
                cx.notify();
            }
            CodeEditorEvent::SaveRequested => {
                this.save_file_tab_by_id(tab_id, cx);
            }
        })
        .detach();
        Some(ed)
    }

    pub fn save_file_tab_by_id(&mut self, tab_id: u64, cx: &mut Context<Self>) {
        let mut target: Option<(String, String, Entity<CodeEditorView>)> = None;
        for set in self.session_tabs.values() {
            for tab in &set.tabs {
                if tab.id == tab_id {
                    if let TabKind::FilePreview {
                        root_dir,
                        rel_path,
                        editor: Some(ed),
                        ..
                    } = &tab.kind
                    {
                        target = Some((root_dir.clone(), rel_path.clone(), ed.clone()));
                    }
                }
            }
        }
        let Some((root_dir, rel_path, ed)) = target else {
            return;
        };
        if ed.read(cx).is_read_only() {
            self.set_toast("当前为大文件只读截断视图，不支持直接保存", true, cx);
            return;
        }
        let (safe_abs, _) =
            match crate::fs_browser::resolve_safe_path(Path::new(&root_dir), &rel_path) {
                Ok(v) => v,
                Err(_) => {
                    self.set_toast("保存失败：文件路径越出工作区根目录", true, cx);
                    return;
                }
            };
        let text = ed.read(cx).text().to_string();
        if let Err(err) = std::fs::write(&safe_abs, text.as_bytes()) {
            self.set_toast(format!("保存失败: {err}"), true, cx);
            return;
        }
        ed.update(cx, |e, cx| e.mark_saved(cx));
        for set in self.session_tabs.values_mut() {
            for tab in &mut set.tabs {
                if tab.id == tab_id {
                    if let TabKind::FilePreview { is_dirty, .. } = &mut tab.kind {
                        *is_dirty = false;
                    }
                }
            }
        }
        self.refresh_git_context_now(cx);
        self.set_toast(format!("已保存 {rel_path}"), false, cx);
        cx.notify();
    }

    pub fn save_active_file_tab(&mut self, cx: &mut Context<Self>) {
        let key = self.active_tab_key();
        let active_id = self.session_tabs.get(&key).and_then(|s| {
            let primary = s.active_tab().and_then(|t| match &t.kind {
                TabKind::FilePreview {
                    editor: Some(_), ..
                } => Some(t.id),
                _ => None,
            });
            if primary.is_some() {
                return primary;
            }
            s.resolved_split_right_index()
                .and_then(|idx| s.tabs.get(idx))
                .and_then(|t| match &t.kind {
                    TabKind::FilePreview {
                        editor: Some(_), ..
                    } => Some(t.id),
                    _ => None,
                })
        });
        if let Some(tid) = active_id {
            self.save_file_tab_by_id(tid, cx);
        }
    }

    pub fn open_diff_tab(&mut self, work_dir: String, rel_path: String, cx: &mut Context<Self>) {
        // Reject lexical path traversal or absolute paths in Git diff requests.
        let trimmed = rel_path.trim();
        if trimmed.is_empty()
            || trimmed.contains('\0')
            || Path::new(trimmed).is_absolute()
            || trimmed.split(['/', '\\']).any(|seg| seg == "..")
        {
            self.set_toast("拒绝访问：Diff 路径非法", true, cx);
            return;
        }
        let raw_diff = inspect_file_diff(&work_dir, trimmed);
        let lines = parse_diff_lines(&raw_diff);
        let key = self.active_tab_key();

        if let Some(set) = self.session_tabs.get_mut(&key) {
            if let Some(pos) = set.tabs.iter().position(|t| {
                matches!(&t.kind, TabKind::Diff { work_dir: w, rel_path: p, .. } if w == &work_dir && p == &rel_path)
            }) {
                if let TabKind::Diff {
                    raw_diff: rd,
                    lines: ls,
                    ..
                } = &mut set.tabs[pos].kind
                {
                    *rd = raw_diff;
                    *ls = lines;
                }
                let tid = set.tabs[pos].id;
                if set.secondary_tab_ids.contains(&tid) || set.split_right_tab_id == Some(tid) {
                    set.secondary_tab_ids.insert(tid);
                    set.split_right_tab_id = Some(tid);
                    set.focused_pane_is_secondary = true;
                } else {
                    set.primary_active_tab_id = Some(tid);
                    set.focused_pane_is_secondary = false;
                }
                set.active_index = pos;
                set.rebalance_pane_groups();
                self.new_tab_target_secondary = false;
                self.pending_focus_active_pane = true;
                cx.notify();
                return;
            }
        }

        let base_file = Path::new(&rel_path)
            .file_name()
            .map(|s| s.to_string_lossy().to_string())
            .unwrap_or_else(|| rel_path.clone());
        let title = if self.git_context.is_multi_repo_view() {
            let repo_lbl = Path::new(&work_dir)
                .file_name()
                .map(|s| s.to_string_lossy().to_string())
                .unwrap_or_default();
            if repo_lbl.is_empty() {
                format!("{base_file} (Diff)")
            } else {
                format!("{base_file} · {repo_lbl} (Diff)")
            }
        } else {
            format!("{base_file} (Diff)")
        };
        let id = self.alloc_tab_id();
        let target_secondary = self.new_tab_target_secondary;
        self.new_tab_target_secondary = false;
        let set = self.session_tabs.entry(key).or_default();
        set.tabs.push(WorkspaceTab {
            id,
            title,
            kind: TabKind::Diff {
                work_dir,
                rel_path,
                raw_diff,
                lines,
            },
        });
        if target_secondary && set.tabs.len() >= 2 {
            set.assign_tab_to_secondary(id, true);
        } else {
            set.primary_active_tab_id = Some(id);
            set.focused_pane_is_secondary = false;
            set.active_index = set.tabs.len() - 1;
            set.rebalance_pane_groups();
        }
        self.pending_focus_active_pane = true;
        self.save_prefs();
        cx.notify();
    }

    pub fn open_web_tab(
        &mut self,
        raw_url: String,
        title_override: Option<String>,
        is_pdf: bool,
        cx: &mut Context<Self>,
    ) {
        let url = normalize_web_url(&raw_url);
        let title = title_override.unwrap_or_else(|| {
            url::Url::parse(&url)
                .ok()
                .and_then(|u| u.host_str().map(|h| h.to_string()))
                .unwrap_or_else(|| "网页浏览".to_string())
        });
        let p = self.palette;
        let display_url = crate::webview_host::local_media_path_from_url(&url)
            .map(|(p, _, _)| p.to_string_lossy().to_string())
            .unwrap_or_else(|| url.clone());
        let url_input = cx.new(|cx| TextField::new("输入网址...", p, cx).with_initial_value(display_url));
        let tab_id = self.alloc_tab_id();

        cx.subscribe(&url_input, move |this, _, ev: &TextFieldEvent, cx| {
            if let TextFieldEvent::Submit(new_url) = ev {
                let normalized = normalize_web_url(new_url);
                let key = this.active_tab_key();
                if let Some(set) = this.session_tabs.get_mut(&key) {
                    for tab in &mut set.tabs {
                        if tab.id == tab_id {
                            if let TabKind::Web { url, .. } = &mut tab.kind {
                                *url = normalized.clone();
                            }
                            if let Ok(parsed) = url::Url::parse(&normalized) {
                                if let Some(host) = parsed.host_str() {
                                    tab.title = host.to_string();
                                }
                            }
                        }
                    }
                }
                let is_dark = this.palette.is_dark;
                this.webview_host.borrow_mut().navigate(&normalized, is_dark);
                this.save_prefs();
                cx.notify();
            }
        })
        .detach();

        let target_secondary = self.new_tab_target_secondary;
        self.new_tab_target_secondary = false;
        let key = self.active_tab_key();
        let set = self.session_tabs.entry(key).or_default();
        set.tabs.push(WorkspaceTab {
            id: tab_id,
            title,
            kind: TabKind::Web {
                url,
                is_pdf,
                url_input,
            },
        });
        if target_secondary && set.tabs.len() >= 2 {
            set.assign_tab_to_secondary(tab_id, true);
        } else {
            set.primary_active_tab_id = Some(tab_id);
            set.focused_pane_is_secondary = false;
            set.active_index = set.tabs.len() - 1;
            set.rebalance_pane_groups();
        }
        self.save_prefs();
        cx.notify();
    }

    pub fn close_tab_at(&mut self, index: usize, cx: &mut Context<Self>) {
        let key = self.active_tab_key();
        if let Some(tid) = self
            .session_tabs
            .get(&key)
            .and_then(|s| s.tabs.get(index))
            .map(|t| t.id)
        {
            if self.pinned_tab_ids.contains(&tid) {
                self.set_toast("该标签页已固定，右键取消固定后再关闭", false, cx);
                return;
            }
        }
        self.force_close_tab_at(index, cx);
    }

    pub fn force_close_tab_at(&mut self, index: usize, cx: &mut Context<Self>) {
        let key = self.active_tab_key();
        let mut removed_id: Option<u64> = None;
        if let Some(set) = self.session_tabs.get_mut(&key) {
            if index < set.tabs.len() {
                let removed = set.tabs.remove(index);
                removed_id = Some(removed.id);
                match removed.kind {
                    TabKind::AgentCli {
                        terminal: Some(tv), ..
                    }
                    | TabKind::Shell { terminal: tv, .. } => {
                        tv.read(cx).session().close();
                    }
                    _ => {}
                }
                if index < set.active_index {
                    set.active_index = set.active_index.saturating_sub(1);
                }
                set.secondary_tab_ids.remove(&removed.id);
                if set.split_right_tab_id == Some(removed.id) {
                    set.split_right_tab_id = None;
                }
                if set.primary_active_tab_id == Some(removed.id) {
                    set.primary_active_tab_id = None;
                }
                set.rebalance_pane_groups();
            }
        }
        if let Some(rid) = removed_id {
            self.tab_pty_ids.remove(&rid);
            self.pinned_tab_ids.remove(&rid);
            self.hibernated_tabs.remove(&rid);
            self.hibernated_snapshots.remove(&rid);
            self.last_tab_activity.remove(&rid);
            self.terminal_attachments.remove(&rid);
            self.last_seen_pty_turn_seq.remove(&rid);
            self.last_seen_pty_attention_seq.remove(&rid);
            self.unread_tab_ids.remove(&rid);
            self.preview_surfaces.retain(|(tid, _, _), _| *tid != rid);
            if self.attachments_popover_tab == Some(rid) {
                self.attachments_popover_tab = None;
            }
            if self
                .hovered_attachment_card
                .as_ref()
                .is_some_and(|(tid, _)| *tid == rid)
            {
                self.hovered_attachment_card = None;
            }
        }
        // Destroy wry Child WebView immediately if zero Web/PDF tabs remain across all sessions!
        if !self.has_any_web_tabs() {
            self.webview_host.borrow_mut().destroy();
        }
        self.pending_focus_active_pane = true;
        self.save_prefs();
        cx.notify();
    }

    #[allow(dead_code)]
    pub fn close_active_tab(&mut self, cx: &mut Context<Self>) {
        let key = self.active_tab_key();
        let idx = self.session_tabs.get(&key).map(|s| s.active_index);
        if let Some(i) = idx {
            self.close_tab_at(i, cx);
        }
    }

    pub fn close_active_tab_in_window(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        let key = self.active_tab_key();
        let target_idx = self.session_tabs.get(&key).and_then(|set| {
            let right_widget_focused = set
                .resolved_split_right_index()
                .and_then(|sec_idx| set.tabs.get(sec_idx))
                .is_some_and(|tab| match &tab.kind {
                    TabKind::FilePreview {
                        editor: Some(ed), ..
                    } => ed.read(cx).focus_handle(cx).is_focused(window),
                    TabKind::AgentCli {
                        terminal: Some(tv), ..
                    }
                    | TabKind::Shell { terminal: tv, .. } => {
                        tv.read(cx).focus_handle(cx).is_focused(window)
                    }
                    TabKind::Web { url_input, .. } => {
                        url_input.read(cx).focus_handle(cx).is_focused(window)
                    }
                    _ => false,
                });
            set.resolve_cmd_w_target_index(right_widget_focused)
        });
        if let Some(idx) = target_idx {
            self.close_tab_at(idx, cx);
        }
        self.pending_focus_active_pane = false;
        self.focus_active_center_pane(window, cx);
    }

    pub fn activate_tab(&mut self, index: usize, window: &mut Window, cx: &mut Context<Self>) {
        self.webview_host.borrow().yield_focus_to_parent();
        let key = self.active_tab_key();
        let mut agent_tab_member: Option<String> = None;
        let mut activated_tid: Option<u64> = None;
        if let Some(set) = self.session_tabs.get_mut(&key) {
            if index < set.tabs.len() {
                let tid = set.tabs[index].id;
                let is_secondary = set.secondary_tab_ids.contains(&tid)
                    || set.split_right_tab_id == Some(tid);
                if is_secondary {
                    set.secondary_tab_ids.insert(tid);
                    set.split_right_tab_id = Some(tid);
                    set.focused_pane_is_secondary = true;
                } else {
                    set.primary_active_tab_id = Some(tid);
                    set.focused_pane_is_secondary = false;
                }
                set.active_index = index;
                set.rebalance_pane_groups();
                if let Some(tab) = set.tabs.get(index) {
                    activated_tid = Some(tab.id);
                    match &tab.kind {
                        TabKind::AgentCli {
                            member_name,
                            terminal,
                            ..
                        } => {
                            agent_tab_member = Some(member_name.clone());
                            if let Some(tv) = terminal {
                                tv.read(cx).session().touch_activity();
                                tv.read(cx).session().notify_client_focused();
                                let fh = tv.read(cx).focus_handle(cx);
                                window.focus(&fh, cx);
                            }
                        }
                        TabKind::Shell { terminal: tv, .. } => {
                            tv.read(cx).session().touch_activity();
                            tv.read(cx).session().notify_client_focused();
                            let fh = tv.read(cx).focus_handle(cx);
                            window.focus(&fh, cx);
                        }
                        TabKind::FilePreview {
                            editor: Some(ed), ..
                        } => {
                            let fh = ed.read(cx).focus_handle(cx);
                            window.focus(&fh, cx);
                        }
                        _ => {}
                    }
                }
            }
        }
        if let Some(tid) = activated_tid {
            self.touch_tab_activity(tid);
            self.mark_agent_tab_read(&key, Some(tid), agent_tab_member.as_deref());
        }

        if let Some(member_name) = agent_tab_member {
            if sync_active_member_for_tab(
                &mut self.active_member_name,
                &mut self.plan_focused,
                &member_name,
            ) && !self.active_session_id.is_empty()
            {
                self.turn_events = self
                    .daemon
                    .turn_events(&self.active_session_id, &self.active_member_name, 120)
                    .unwrap_or_default();
                self.refresh_git_context_now(cx);
            }
        }
        if self.find_bar_open {
            self.find_match_index = 0;
            self.sync_active_find_view(cx);
        }
        self.save_prefs();
        cx.notify();
    }

    pub fn has_any_web_tabs(&self) -> bool {
        self.session_tabs.values().any(|s| {
            s.tabs
                .iter()
                .any(|t| matches!(t.kind, TabKind::Web { .. }))
        })
    }

    pub fn active_web_tab_url(&self) -> Option<String> {
        let key = self.active_tab_key();
        let set = self.session_tabs.get(&key)?;
        if let Some(TabKind::Web { url, .. }) = set.active_tab().map(|t| &t.kind) {
            return Some(url.clone());
        }
        if let Some(sec_idx) = set.resolved_split_right_index() {
            if let Some(TabKind::Web { url, .. }) = set.tabs.get(sec_idx).map(|t| &t.kind) {
                return Some(url.clone());
            }
        }
        None
    }

    pub fn open_modal(&mut self, modal: ModalState, cx: &mut Context<Self>) {
        // Hard invariant: hide any active wry Child WebView immediately so GPUI modals are NEVER occluded!
        self.webview_host.borrow_mut().hide();
        self.quick_commands_open = false;
        self.terminal_link_popover = None;
        self.new_tab_menu_open = false;
        self.project_add_menu_open = false;
        self.project_group_add_menu_id = None;
        self.sidebar_drag = None;
        self.tab_drag = None;
        self.context_menu = None;
        self.modal = Some(modal);
        cx.notify();
    }

    pub fn close_modal(&mut self, cx: &mut Context<Self>) {
        self.modal = None;
        self.pending_project_target_group_id = None;
        self.pending_focus_active_pane = true;
        cx.notify();
    }

    pub fn add_project_folder_dialog(&mut self, cx: &mut Context<Self>) {
        self.project_group_add_menu_id = None;
        self.add_project_folder_dialog_with_group(None, cx);
    }

    pub fn add_project_folder_dialog_with_group(
        &mut self,
        target_group_id: Option<String>,
        cx: &mut Context<Self>,
    ) {
        self.webview_host.borrow_mut().hide();
        self.project_add_menu_open = false;
        self.project_group_add_menu_id = None;
        self.pending_project_target_group_id = target_group_id;
        let rx = cx.prompt_for_paths(PathPromptOptions {
            files: false,
            directories: true,
            multiple: false,
            prompt: None,
        });
        cx.spawn(async move |this, cx| {
            let picked = rx.await.ok().and_then(|r| r.ok()).flatten();
            let _ = this.update(cx, |app, cx| {
                if let Some(dir) = picked.and_then(|paths| paths.into_iter().next()) {
                    let path_str = dir.to_string_lossy().to_string();
                    app.add_project_path(path_str, cx);
                } else {
                    app.pending_project_target_group_id = None;
                }
            });
        })
        .detach();
    }

    pub fn preferred_installed_driver(&self) -> String {
        let installed = crate::workspace::settings_view::first_class_agent_clis(
            crate::workspace::settings_view::discover_installed_agent_clis(),
        );
        for pref in ["agy", "claude", "codex", "gemini", "opencode", "acp"] {
            if installed.iter().any(|c| c.name == pref && c.installed) {
                return pref.to_string();
            }
        }
        "agy".to_string()
    }

    pub fn add_project_path(&mut self, path: String, cx: &mut Context<Self>) {
        let norm = std::fs::canonicalize(&path)
            .unwrap_or_else(|_| PathBuf::from(&path))
            .to_string_lossy()
            .to_string();

        // If project already has an active session, simply jump straight into it.
        let existing_sid = self
            .sessions
            .iter()
            .find(|s| paths_refer_same_dir(&s.repo_root, &norm))
            .map(|s| s.id.clone());
        if let Some(sid) = existing_sid {
            if !self.prefs.pinned_projects.contains(&norm) {
                self.prefs.pinned_projects.push(norm.clone());
            }
            self.prefs.hidden_projects.retain(|h| h != &norm);
            if let Some(gid) = self.pending_project_target_group_id.take() {
                if let Some(g) = self.prefs.project_groups.iter_mut().find(|g| g.id == gid) {
                    g.collapsed = false;
                }
                self.assign_project_to_group(&norm, Some(&gid), cx);
            } else {
                self.assign_project_to_group(&norm, None, cx);
            }
            self.selected_project_root = norm.clone();
            self.collapsed_projects
                .retain(|p| !paths_refer_same_dir(p, &norm));
            self.save_prefs();
            self.select_session(sid, cx);
            self.set_toast(
                format!("已打开项目 {}", self.project_display_name(&norm)),
                false,
                cx,
            );
            return;
        }

        // Standalone single Git repo (e.g. `my-app`): never treat internal folders as sub-repos.
        if Path::new(&norm).join(".git").exists() {
            self.finalize_add_project(norm, None, Vec::new(), cx);
            return;
        }

        // Non-Git outer multi-folder directory: if 2+ child folders/Git repos exist, open the
        // unified multi-select modal so the user can pick specific sub-repos/folders (or Select All).
        let entries = self.daemon.scan_child_entries(&norm);
        if entries.len() >= 2 {
            self.open_import_project_modal(norm, entries, cx);
        } else {
            self.finalize_add_project(norm, None, entries, cx);
        }
    }

    pub fn open_import_project_modal(
        &mut self,
        dir: String,
        entries: Vec<SubRepoSpec>,
        cx: &mut Context<Self>,
    ) {
        let p = self.palette;
        let folder_name = Path::new(&dir)
            .file_name()
            .map(|s| s.to_string_lossy().to_string())
            .filter(|s| !s.is_empty())
            .unwrap_or_else(|| dir.clone());
        let name_input =
            cx.new(|cx| TextField::new("项目名称", p, cx).with_initial_value(folder_name));
        let parent_dir_input =
            cx.new(|cx| TextField::new("项目目录", p, cx).with_initial_value(dir.clone()));
        let sub_filter_input = cx.new(|cx| TextField::new("筛选子目录或 Git 仓库...", p, cx));
        let has_git_child = entries.iter().any(|e| e.is_git);
        let sub_entries: Vec<SubRepoSelection> = entries
            .into_iter()
            .map(|spec| SubRepoSelection {
                selected: if has_git_child { spec.is_git } else { true },
                isolate_write: false,
                spec,
            })
            .collect();
        let target_branch_input = cx.new(|cx| TextField::new("输入分支名称", p, cx));
        let wt = CreateProjectWorktreeState {
            tab_mode: CreateProjectTabMode::Standard,
            branch_mode: WorktreeBranchMode::NewBranch,
            target_branch_input,
            source_label: String::new(),
            rows: Vec::new(),
            init_submodules: false,
            link_shared: true,
            fetching: false,
            creating: false,
            status_note: String::new(),
            error_note: String::new(),
        };
        let target_group_id = self.pending_project_target_group_id.take();
        self.open_modal(
            ModalState::CreateProject {
                import_dir: Some(dir.clone()),
                target_group_id,
                name_input,
                parent_dir_input,
                init_git: false,
                scanned_dir: dir,
                sub_entries,
                sub_filter_input,
                wt,
            },
            cx,
        );
    }

    pub fn finalize_add_project(
        &mut self,
        path: String,
        custom_alias: Option<String>,
        selected_sub_repos: Vec<SubRepoSpec>,
        cx: &mut Context<Self>,
    ) {
        let gid = self.pending_project_target_group_id.take();
        self.finalize_add_project_in_group(path, custom_alias, selected_sub_repos, gid, cx);
    }

    pub fn finalize_add_project_in_group(
        &mut self,
        path: String,
        custom_alias: Option<String>,
        selected_sub_repos: Vec<SubRepoSpec>,
        target_group_id: Option<String>,
        cx: &mut Context<Self>,
    ) {
        let norm = std::fs::canonicalize(&path)
            .unwrap_or_else(|_| PathBuf::from(&path))
            .to_string_lossy()
            .to_string();
        if !self.prefs.pinned_projects.iter().any(|p| paths_refer_same_dir(p, &norm)) {
            self.prefs.pinned_projects.push(norm.clone());
        }
        self.prefs.hidden_projects.retain(|h| !paths_refer_same_dir(h, &norm));
        if let Some(alias) = custom_alias {
            let trimmed = alias.trim();
            let raw_name = Path::new(&norm)
                .file_name()
                .map(|s| s.to_string_lossy().to_string())
                .unwrap_or_default();
            if !trimmed.is_empty() && trimmed != raw_name {
                self.prefs
                    .project_aliases
                    .insert(norm.clone(), trimmed.to_string());
            }
        }
        if selected_sub_repos.is_empty() {
            self.prefs.project_sub_dirs.remove(&norm);
        } else {
            self.prefs.project_sub_dirs.insert(
                norm.clone(),
                selected_sub_repos.iter().map(|s| s.path.clone()).collect(),
            );
        }
        self.selected_project_root = norm.clone();
        self.collapsed_projects
            .retain(|p| !paths_refer_same_dir(p, &norm));
        let resolved_gid = target_group_id.or_else(|| self.pending_project_target_group_id.take());
        if let Some(gid) = resolved_gid {
            if let Some(g) = self.prefs.project_groups.iter_mut().find(|g| g.id == gid) {
                g.collapsed = false;
            }
            self.assign_project_to_group(&norm, Some(&gid), cx);
        } else {
            self.assign_project_to_group(&norm, None, cx);
        }
        self.save_prefs();

        let existing_sid = self
            .sessions
            .iter()
            .find(|s| paths_refer_same_dir(&s.repo_root, &norm))
            .map(|s| s.id.clone());
        if let Some(sid) = existing_sid {
            self.select_session(sid, cx);
            self.set_toast(
                format!("已打开项目 {}", self.project_display_name(&norm)),
                false,
                cx,
            );
            return;
        }

        let folder_name = self.project_display_name(&norm);
        let default_drv = self.preferred_installed_driver();
        match self.daemon.create_session_ext(
            &folder_name,
            &norm,
            &default_drv,
            "",
            "solo",
            &selected_sub_repos,
        ) {
            Ok(res) => {
                if let Ok(list) = self.daemon.list_sessions() {
                    self.sessions = list;
                }
                let sid = res.session.id.clone();
                let first_member = res
                    .members
                    .first()
                    .map(|m| m.name.clone())
                    .unwrap_or(default_drv);
                self.select_session(sid.clone(), cx);
                self.left_focus_is_project = false;
                self.pending_auto_launch = Some((sid, first_member));
                self.pending_focus_active_pane = true;
                let suffix = if selected_sub_repos.is_empty() {
                    String::new()
                } else {
                    format!("（已关联 {} 项）", selected_sub_repos.len())
                };
                self.set_toast(
                    format!("已导入项目 {folder_name}{suffix} 并启动原生会话"),
                    false,
                    cx,
                );
            }
            Err(_) => {
                self.refresh_git_context_now(cx);
                self.set_toast(format!("已添加项目 {folder_name}"), false, cx);
            }
        }
        cx.notify();
    }

    pub fn count_session_open_terminals(&self, session_id: &str, cx: &Context<Self>) -> usize {
        let mut count = 0usize;
        if let Some(set) = self.session_tabs.get(session_id) {
            for tab in &set.tabs {
                match &tab.kind {
                    TabKind::Shell { terminal: tv, .. }
                    | TabKind::AgentCli {
                        terminal: Some(tv), ..
                    } => {
                        if tv.read(cx).session().is_alive() {
                            count += 1;
                        }
                    }
                    _ => {}
                }
            }
        }
        count
    }

    pub fn count_project_open_terminals(&self, repo_root: &str, cx: &Context<Self>) -> usize {
        let norm = std::fs::canonicalize(repo_root)
            .unwrap_or_else(|_| PathBuf::from(repo_root))
            .to_string_lossy()
            .to_string();
        let session_ids: HashSet<String> = self
            .sessions
            .iter()
            .filter(|s| {
                std::fs::canonicalize(&s.repo_root)
                    .unwrap_or_else(|_| PathBuf::from(&s.repo_root))
                    .to_string_lossy()
                    == norm
            })
            .map(|s| s.id.clone())
            .collect();
        let mut count = 0usize;
        for sid in &session_ids {
            if let Some(set) = self.session_tabs.get(sid) {
                for tab in &set.tabs {
                    match &tab.kind {
                        TabKind::Shell { terminal: tv, .. }
                        | TabKind::AgentCli {
                            terminal: Some(tv), ..
                        } => {
                            if tv.read(cx).session().is_alive() {
                                count += 1;
                            }
                        }
                        _ => {}
                    }
                }
            }
        }
        count
    }

    pub fn confirm_remove_project(
        &mut self,
        repo_root: &str,
        clean_worktrees: bool,
        wt_info: &ProjectWorktreeDeleteInfo,
        cx: &mut Context<Self>,
    ) {
        let norm = std::fs::canonicalize(repo_root)
            .unwrap_or_else(|_| PathBuf::from(repo_root))
            .to_string_lossy()
            .to_string();
        let proj_name = self.project_display_name(&norm);

        self.creating_projects
            .retain(|k, v| !paths_refer_same_dir(k, &norm) && !paths_refer_same_dir(&v.project_root, &norm));

        let matching_sids: Vec<String> = self
            .sessions
            .iter()
            .filter(|s| {
                std::fs::canonicalize(&s.repo_root)
                    .unwrap_or_else(|_| PathBuf::from(&s.repo_root))
                    .to_string_lossy()
                    == norm
            })
            .map(|s| s.id.clone())
            .collect();

        // 1. Close all open PTYs and tabs belonging to this project's sessions.
        for sid in &matching_sids {
            if let Some(set) = self.session_tabs.remove(sid) {
                for tab in set.tabs {
                    match tab.kind {
                        TabKind::AgentCli {
                            terminal: Some(tv), ..
                        }
                        | TabKind::Shell { terminal: tv, .. } => {
                            tv.read(cx).session().close();
                        }
                        _ => {}
                    }
                    self.pinned_tab_ids.remove(&tab.id);
                    self.hibernated_tabs.remove(&tab.id);
                    self.last_tab_activity.remove(&tab.id);
                    self.terminal_attachments.remove(&tab.id);
                }
            }
            self.prefs.session_tabs.remove(sid);
            // 2. Delete Hive session record in hived.
            let _ = self.daemon.delete_session(sid);
        }

        // 3. Remove project references from prefs (pinned, groups, aliases, hidden, sub_dirs).
        let is_same = |p: &str| paths_refer_same_dir(p, &norm);
        self.prefs.pinned_projects.retain(|p| !is_same(p));
        self.prefs.hidden_projects.retain(|p| !is_same(p));
        self.prefs.project_aliases.retain(|k, _| !is_same(k));
        self.prefs.project_sub_dirs.retain(|k, _| !is_same(k));
        for g in &mut self.prefs.project_groups {
            g.projects.retain(|p| !is_same(p));
        }
        self.collapsed_projects.retain(|p| !is_same(p));
        if is_same(&self.selected_project_root) {
            self.selected_project_root.clear();
        }
        if matching_sids.iter().any(|id| id == &self.active_session_id) {
            self.active_session_id.clear();
            self.active_member_name.clear();
            self.clear_session_scoped_review_state(cx);
            self.session_status = None;
        }
        if !self.has_any_web_tabs() {
            self.webview_host.borrow_mut().destroy();
        }
        self.save_prefs();

        // 4. Optional local Linked Git Worktree cleanup (never deletes main `.git/` repositories).
        if clean_worktrees && wt_info.has_worktrees() {
            let root_for_clean = norm.clone();
            let info_for_clean = wt_info.clone();
            let name_for_toast = proj_name.clone();
            self.refresh_all(cx);
            self.set_toast(
                format!("已移除项目 {proj_name}，正在后台清理本地 Worktree 目录..."),
                false,
                cx,
            );
            cx.spawn(async move |this, cx| {
                let (removed, errs) = cx
                    .background_executor()
                    .spawn(async move { cleanup_linked_worktrees(&root_for_clean, &info_for_clean) })
                    .await;
                let _ = this.update(cx, |app, cx| {
                    if errs.is_empty() {
                        app.set_toast(
                            format!("已移除项目 {name_for_toast} 并清理 {removed} 个本地 Worktree"),
                            false,
                            cx,
                        );
                    } else {
                        app.set_toast(
                            format!(
                                "已移除项目 {name_for_toast}（已清理 {removed} 个，部分异常: {}）",
                                errs.join("; ")
                            ),
                            true,
                            cx,
                        );
                    }
                    cx.notify();
                });
            })
            .detach();
            cx.notify();
            return;
        }

        self.refresh_all(cx);
        self.set_toast(format!("已从 Hive 移除项目 {proj_name}"), false, cx);
        cx.notify();
    }

    pub fn rename_session(
        &mut self,
        session_id: &str,
        new_name: String,
        cx: &mut Context<Self>,
    ) {
        let trimmed = new_name.trim().to_string();
        if trimmed.is_empty() {
            self.set_toast("请输入会话名称", true, cx);
            return;
        }
        match self.daemon.rename_session(session_id, &trimmed) {
            Ok(updated) => {
                if let Some(s) = self.sessions.iter_mut().find(|s| s.id == updated.id) {
                    s.name = updated.name.clone();
                    s.updated_at = updated.updated_at;
                }
                if let Some(st) = self.session_status.as_mut() {
                    if st.session.id == updated.id {
                        st.session.name = updated.name.clone();
                        st.session.updated_at = updated.updated_at;
                    }
                }
                self.set_toast(format!("已重命名会话为 {}", updated.name), false, cx);
                self.refresh_active_data(false, cx);
            }
            Err(err) => {
                self.set_toast(format!("重命名会话失败: {err}"), true, cx);
            }
        }
    }

    pub fn rename_project(&mut self, repo_root: &str, new_name: String, cx: &mut Context<Self>) {
        let trimmed = new_name.trim().to_string();
        if trimmed.is_empty() {
            self.prefs.project_aliases.remove(repo_root);
        } else {
            self.prefs
                .project_aliases
                .insert(repo_root.to_string(), trimmed.clone());
        }
        self.save_prefs();
        self.set_toast("已更新项目名称", false, cx);
        cx.notify();
    }

    pub fn rename_project_group(
        &mut self,
        group_id: &str,
        new_name: String,
        cx: &mut Context<Self>,
    ) {
        let trimmed = new_name.trim().to_string();
        if trimmed.is_empty() {
            return;
        }
        if let Some(g) = self.prefs.project_groups.iter_mut().find(|g| g.id == group_id) {
            g.name = trimmed.clone();
            self.save_prefs();
            self.set_toast(format!("已重命名项目组为 {trimmed}"), false, cx);
            cx.notify();
        }
    }

    pub fn delete_project_group(&mut self, group_id: &str, cx: &mut Context<Self>) {
        self.prefs.project_groups.retain(|g| g.id != group_id);
        self.save_prefs();
        self.set_toast("已删除项目组，组内项目仍保留在列表中", false, cx);
        cx.notify();
    }

    #[allow(dead_code)]
    pub fn remove_project_path(&mut self, path: &str, cx: &mut Context<Self>) {
        self.prefs.pinned_projects.retain(|p| p != path);
        self.save_prefs();
        cx.notify();
    }

    pub fn submit_board_post(&mut self, cx: &mut Context<Self>) {
        if self.active_session_id.is_empty() {
            self.set_toast("请先选择或创建 Hive Session", true, cx);
            return;
        }
        let is_decision_type =
            self.post_type.eq_ignore_ascii_case("QUESTION")
                || self.post_type.eq_ignore_ascii_case("DECISION");
        let ask = if is_decision_type {
            self.post_ask_input.read(cx).text().trim().to_string()
        } else {
            String::new()
        };
        let options = if is_decision_type {
            parse_decision_options_input(self.post_options_input.read(cx).text())
        } else {
            Vec::new()
        };
        let raw_body = self.post_body_input.read(cx).text().trim().to_string();
        let body = if !raw_body.is_empty() {
            raw_body
        } else if !ask.is_empty() {
            ask.clone()
        } else {
            return;
        };
        let mentions: Vec<String> = self
            .post_mentions_input
            .read(cx)
            .text()
            .split([',', '，', ' '])
            .map(|s| s.trim().trim_start_matches('@').to_string())
            .filter(|s| !s.is_empty())
            .collect();
        let raw_title = self.post_title_input.read(cx).text().trim().to_string();
        let title = resolve_board_post_title(&raw_title, &body, &self.post_type);
        let lock_to = self
            .post_lock_input
            .read(cx)
            .text()
            .trim()
            .trim_start_matches('@')
            .to_string();

        let silent = self.post_silent || self.post_type.eq_ignore_ascii_case("PROGRESS");
        let has_decision_card = !ask.is_empty() || !options.is_empty();
        match self.daemon.post_board_full(
            &self.active_session_id,
            &self.post_type,
            mentions,
            &title,
            &body,
            &lock_to,
            silent,
            &ask,
            &options,
            "",
        ) {
            Ok(_) => {
                self.post_body_input.update(cx, |f, cx| f.clear(cx));
                self.post_title_input.update(cx, |f, cx| f.clear(cx));
                self.post_lock_input.update(cx, |f, cx| f.clear(cx));
                self.post_ask_input.update(cx, |f, cx| f.clear(cx));
                self.post_options_input.update(cx, |f, cx| f.clear(cx));
                self.post_silent = false;
                self.refresh_active_data(false, cx);
                self.set_toast(
                    board_post_sent_toast(has_decision_card, silent),
                    false,
                    cx,
                );
            }
            Err(err) => {
                self.set_toast(format!("发帖失败: {err}"), true, cx);
            }
        }
    }

    /// Submits a structured human decision (`board.answer`) for a decision card post and refreshes the board.
    pub fn answer_decision_card(
        &mut self,
        post_seq: i32,
        choice: String,
        cx: &mut Context<Self>,
    ) {
        if self.active_session_id.is_empty() {
            self.set_toast("请先选择或创建 Hive Session", true, cx);
            return;
        }
        let choice_trimmed = choice.trim().to_string();
        if choice_trimmed.is_empty() {
            return;
        }
        if self
            .board_posts
            .iter()
            .any(|p| p.seq == post_seq && p.is_decision_answered())
            || !self.answering_decision_seqs.insert(post_seq)
        {
            return;
        }
        let res =
            self.daemon
                .answer_decision(&self.active_session_id, post_seq, &choice_trimmed, "");
        self.answering_decision_seqs.remove(&post_seq);
        match res {
            Ok(_) => {
                self.refresh_active_data(false, cx);
                self.set_toast(
                    format!("已拍板决策 #{post_seq}：{choice_trimmed}"),
                    false,
                    cx,
                );
            }
            Err(err) => {
                self.set_toast(format!("提交决策失败: {err}"), true, cx);
            }
        }
    }

    pub fn open_diff_comment_editor(
        &mut self,
        file_path: String,
        side: String,
        line_no: usize,
        code_snippet: String,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        self.active_diff_comment_anchor = Some((file_path, side, line_no, code_snippet));
        self.diff_comment_input.update(cx, |f, cx| f.clear(cx));
        let fh = self.diff_comment_input.read(cx).focus_handle(cx);
        window.focus(&fh, cx);
        cx.notify();
    }

    pub fn commit_active_diff_comment(&mut self, cx: &mut Context<Self>) {
        let Some((file_path, side, line_no, code_snippet)) =
            self.active_diff_comment_anchor.clone()
        else {
            return;
        };
        let comment = self.diff_comment_input.read(cx).text().trim().to_string();
        if comment.is_empty() {
            self.set_toast("请输入审阅批注内容", true, cx);
            return;
        }
        if add_diff_line_comment(
            &mut self.diff_comments,
            &mut self.diff_comment_next_id,
            file_path,
            side,
            line_no,
            code_snippet,
            comment,
        )
        .is_some()
        {
            self.active_diff_comment_anchor = None;
            self.diff_comment_input.update(cx, |f, cx| f.clear(cx));
            cx.notify();
        }
    }

    pub fn cancel_active_diff_comment(&mut self, cx: &mut Context<Self>) {
        self.active_diff_comment_anchor = None;
        self.diff_comment_input.update(cx, |f, cx| f.clear(cx));
        cx.notify();
    }

    pub fn delete_diff_comment(&mut self, id: u64, cx: &mut Context<Self>) {
        if remove_diff_line_comment(&mut self.diff_comments, id) {
            cx.notify();
        }
    }

    pub fn clear_diff_comments(&mut self, cx: &mut Context<Self>) {
        self.diff_comments.clear();
        self.active_diff_comment_anchor = None;
        self.diff_comment_input.update(cx, |f, cx| f.clear(cx));
        cx.notify();
    }

    pub fn diff_review_candidates(&self) -> Vec<String> {
        let Some(st) = &self.session_status else {
            return Vec::new();
        };
        st.members
            .iter()
            .filter(|m| !m.is_retired() && !m.name.eq_ignore_ascii_case("human"))
            .map(|m| m.name.clone())
            .collect()
    }

    pub fn effective_diff_review_target(&self) -> String {
        let Some(st) = &self.session_status else {
            return String::new();
        };
        resolve_diff_review_target(
            &st.members,
            Some(&st.lease),
            &self.diff_review_target,
            &self.active_member_name,
        )
    }

    pub fn diff_review_target_can_hold_lock(&self, target: &str) -> bool {
        let Some(st) = &self.session_status else {
            return false;
        };
        let (lock_to, _) = resolve_diff_review_lock_params(&st.members, target);
        lock_to != "keep"
    }

    pub fn cycle_diff_review_target(&mut self, cx: &mut Context<Self>) {
        let candidates = self.diff_review_candidates();
        if candidates.len() <= 1 {
            return;
        }
        let current = self.effective_diff_review_target();
        let next_idx = candidates
            .iter()
            .position(|c| c == &current)
            .map(|i| (i + 1) % candidates.len())
            .unwrap_or(0);
        self.diff_review_target = candidates[next_idx].clone();
        cx.notify();
    }

    pub fn send_diff_review_comments(&mut self, cx: &mut Context<Self>) {
        if self.active_session_id.is_empty() {
            self.set_toast("请先选择活跃 Hive Session 后再发送审查批注", true, cx);
            return;
        }
        if self.diff_comments.is_empty() {
            return;
        }
        let target = self.effective_diff_review_target();
        if target.is_empty() {
            self.set_toast("当前会话暂无可派发的活跃角色", true, cx);
            return;
        }
        let body = format_diff_review_markdown(&self.diff_comments);
        if body.is_empty() {
            return;
        }
        let grouped = group_diff_comments_by_file(&self.diff_comments);
        let count = self.diff_comments.len();
        let title = if grouped.len() == 1 {
            let file = grouped.keys().next().cloned().unwrap_or_default();
            format!("Diff 审查批注：{file}（{count} 条）")
        } else {
            format!("Diff 审查批注：{} 个文件（{count} 条）", grouped.len())
        };
        let (lock_to, lock_repo) = self
            .session_status
            .as_ref()
            .map(|st| resolve_diff_review_lock_params(&st.members, &target))
            .unwrap_or_else(|| ("keep".to_string(), String::new()));
        let transferred_lock = lock_to != "keep";

        match self.daemon.post_board_review(
            &self.active_session_id,
            &target,
            &title,
            &body,
            &lock_to,
            &lock_repo,
        ) {
            Ok(_) => {
                self.diff_comments.clear();
                self.active_diff_comment_anchor = None;
                self.diff_comment_input.update(cx, |f, cx| f.clear(cx));
                self.refresh_active_data(false, cx);
                self.set_toast(
                    if transferred_lock {
                        format!("已发送 {count} 条 Diff 审查批注给 @{target} 并移交写锁")
                    } else {
                        format!("已发送 {count} 条 Diff 审查批注给 @{target}")
                    },
                    false,
                    cx,
                );
            }
            Err(err) => {
                self.set_toast(format!("发送 Diff 审查批注失败: {err}"), true, cx);
            }
        }
    }

    pub fn save_plan_changes(&mut self, cx: &mut Context<Self>) {
        let Some(st) = &self.session_status else {
            return;
        };
        let existing = st.session.parsed_plan();
        let title = self.plan_title_input.read(cx).text().trim().to_string();
        let line = self.plan_line_input.read(cx).text().trim().to_string();
        match self.daemon.update_plan(
            &self.active_session_id,
            &title,
            &line,
            existing.tasks,
            existing.threads,
        ) {
            Ok(_) => {
                self.board_plan_editing = false;
                self.refresh_active_data(true, cx);
                self.set_toast("全局计划 (PLAN) 已保存并广播全队", false, cx);
            }
            Err(err) => {
                self.set_toast(format!("保存全局计划失败: {err}"), true, cx);
            }
        }
    }

    pub fn transfer_lock_to(&mut self, member: &str, cx: &mut Context<Self>) {
        self.transfer_repo_lock_to("", member, cx);
    }

    pub fn transfer_repo_lock_to(&mut self, repo_root: &str, member: &str, cx: &mut Context<Self>) {
        if self.active_session_id.is_empty() {
            return;
        }
        let repo = repo_root.trim();
        match self.daemon.transfer_repo_lock(
            &self.active_session_id,
            repo,
            member,
            "Hive Desktop 手动移交写锁",
        ) {
            Ok(_) => {
                self.refresh_active_data(false, cx);
                let msg = if repo.is_empty() {
                    format!("代码写锁已移交至 @{member}")
                } else {
                    let short = Path::new(repo)
                        .file_name()
                        .map(|s| s.to_string_lossy().to_string())
                        .unwrap_or_else(|| repo.to_string());
                    format!("子仓 [{short}] 写锁已移交至 @{member}")
                };
                self.set_toast(msg, false, cx);
            }
            Err(err) => self.set_toast(format!("移交写锁失败: {err}"), true, cx),
        }
    }

    pub fn complete_plan_thread(
        &mut self,
        thread_id: &str,
        thread_name: &str,
        cx: &mut Context<Self>,
    ) {
        if self.active_session_id.is_empty() {
            self.set_toast("请先选择或创建 Hive Session", true, cx);
            return;
        }
        let tid = thread_id.trim();
        if tid.is_empty() {
            return;
        }
        let title = if thread_name.trim().is_empty() {
            format!("完成 DAG 线程 {tid}")
        } else {
            format!("完成 DAG 线程 {tid}：{}", thread_name.trim())
        };
        let body = format!("在桌面看板中一键标记 PLAN 线程 `{tid}` 完成并触发下游依赖解锁。");
        match self.daemon.post_board_full(
            &self.active_session_id,
            "PROGRESS",
            Vec::new(),
            &title,
            &body,
            "",
            true,
            "",
            &[],
            tid,
        ) {
            Ok(_) => {
                self.refresh_active_data(false, cx);
                self.set_toast(format!("已完成线程 {tid} 并自动解锁下游 DAG 依赖"), false, cx);
            }
            Err(err) => self.set_toast(format!("完成线程失败: {err}"), true, cx),
        }
    }

    pub fn add_plan_thread_from_form(&mut self, cx: &mut Context<Self>) {
        let Some(st) = &self.session_status else {
            self.set_toast("请先选择或创建 Hive Session", true, cx);
            return;
        };
        let existing = st.session.parsed_plan();
        let id_raw = self.plan_thread_id_input.read(cx).text().to_string();
        let name_raw = self.plan_thread_name_input.read(cx).text().to_string();
        let owner_raw = self.plan_thread_owner_input.read(cx).text().to_string();
        let deps_raw = self.plan_thread_deps_input.read(cx).text().to_string();
        let deliverable_raw = self
            .plan_thread_deliverable_input
            .read(cx)
            .text()
            .to_string();

        let new_thread = match build_plan_thread_from_form(
            &existing.threads,
            &id_raw,
            &name_raw,
            &owner_raw,
            &deps_raw,
            &deliverable_raw,
        ) {
            Ok(th) => th,
            Err(msg) => {
                self.set_toast(msg, true, cx);
                return;
            }
        };
        let created_id = new_thread.id.clone();
        let mut threads = existing.threads;
        threads.push(new_thread);

        let title_in = self.plan_title_input.read(cx).text().trim().to_string();
        let line_in = self.plan_line_input.read(cx).text().trim().to_string();
        let goal_title = if !title_in.is_empty() {
            title_in
        } else {
            existing.goal_title
        };
        let goal_line = if !line_in.is_empty() {
            line_in
        } else {
            existing.goal_line
        };

        match self.daemon.update_plan(
            &self.active_session_id,
            &goal_title,
            &goal_line,
            existing.tasks,
            threads,
        ) {
            Ok(_) => {
                self.plan_thread_id_input.update(cx, |f, cx| f.clear(cx));
                self.plan_thread_name_input.update(cx, |f, cx| f.clear(cx));
                self.plan_thread_owner_input.update(cx, |f, cx| f.clear(cx));
                self.plan_thread_deps_input.update(cx, |f, cx| f.clear(cx));
                self.plan_thread_deliverable_input
                    .update(cx, |f, cx| f.clear(cx));
                self.plan_add_thread_open = false;
                self.refresh_active_data(false, cx);
                self.set_toast(format!("已添加 DAG 线程 {created_id} 并保存 PLAN"), false, cx);
            }
            Err(err) => self.set_toast(format!("添加 DAG 线程失败: {err}"), true, cx),
        }
    }

    pub fn active_memory_repo_root(&self) -> String {
        if let Some(sess) = self.active_session() {
            if !sess.repo_root.trim().is_empty() {
                return sess.repo_root.clone();
            }
        }
        self.current_work_dir()
    }

    pub fn refresh_memory_and_souls_quiet(&mut self) {
        let sid = self.active_session_id.clone();
        let repo = self.active_memory_repo_root();
        if sid.is_empty() && repo.trim().is_empty() {
            self.memory_doc = None;
            self.atlas_doc = None;
            self.role_souls.clear();
            return;
        }
        if let Ok(doc) = self.daemon.read_memory(&sid, &repo) {
            self.memory_doc = Some(doc);
        } else if !repo.trim().is_empty() {
            let mem_path = Path::new(&repo).join(".hive").join("MEMORY.md");
            if let Ok(content) = std::fs::read_to_string(&mem_path) {
                let byte_size = content.len();
                self.memory_doc = Some(MemoryDocDto {
                    version: 0,
                    content,
                    path: mem_path.to_string_lossy().to_string(),
                    updated_at: 0,
                    byte_size,
                });
            }
        }
        if let Ok(adoc) = self.daemon.read_atlas(&sid, &repo) {
            self.atlas_doc = Some(adoc);
        } else if !repo.trim().is_empty() {
            let atlas_path = Path::new(&repo).join(".hive").join("ATLAS.md");
            if let Ok(content) = std::fs::read_to_string(&atlas_path) {
                let byte_size = content.len();
                self.atlas_doc = Some(AtlasDocDto {
                    exists: true,
                    level: "L0".to_string(),
                    content,
                    path: atlas_path.to_string_lossy().to_string(),
                    updated_at: 0,
                    byte_size,
                    source_project: String::new(),
                    building: false,
                });
            } else {
                self.atlas_doc = None;
            }
        }
        if let Ok(souls) = self.daemon.list_role_souls(&sid, &repo) {
            self.role_souls = souls;
        }
    }

    pub fn build_project_atlas(
        &mut self,
        explicit_repo: Option<String>,
        deep: bool,
        cx: &mut Context<Self>,
    ) {
        let repo = explicit_repo
            .map(|s| s.trim().to_string())
            .filter(|s| !s.is_empty())
            .unwrap_or_else(|| self.active_memory_repo_root());
        if repo.trim().is_empty() {
            self.set_toast("当前未绑定项目目录，无法生成拓扑图谱 (ATLAS.md)", true, cx);
            return;
        }
        let sub_repos: Vec<SubRepoSpec> = self
            .active_session()
            .filter(|s| paths_refer_same_dir(&s.repo_root, &repo))
            .map(|s| s.sub_repos.clone())
            .unwrap_or_default();
        self.set_toast(
            format!("正在生成项目拓扑图谱 ({})…", self.project_display_name(&repo)),
            false,
            cx,
        );
        let daemon = self.daemon.clone();
        let repo_bg = repo.clone();
        cx.spawn(async move |this, cx| {
            let res = cx
                .background_executor()
                .spawn(async move { daemon.build_atlas(&repo_bg, &sub_repos, deep, true) })
                .await;
            let _ = this.update(cx, |app, cx| match res {
                Ok(doc) => {
                    let lvl = if doc.level.trim().is_empty() {
                        "L0".to_string()
                    } else {
                        doc.level.clone()
                    };
                    let suffix = if doc.building {
                        " · 后台 L1 深度精炼进行中"
                    } else {
                        ""
                    };
                    let bytes = doc.byte_size;
                    if paths_refer_same_dir(&app.active_memory_repo_root(), &repo) {
                        app.atlas_doc = Some(doc);
                    }
                    app.set_toast(
                        format!("已生成项目拓扑图谱 ({lvl} · {bytes} B{suffix})"),
                        false,
                        cx,
                    );
                    cx.notify();
                }
                Err(err) => {
                    app.set_toast(format!("生成拓扑图谱失败: {err}"), true, cx);
                }
            });
        })
        .detach();
    }

    pub fn open_atlas_file_in_editor(
        &mut self,
        explicit_repo: Option<String>,
        cx: &mut Context<Self>,
    ) {
        let repo = explicit_repo
            .map(|s| s.trim().to_string())
            .filter(|s| !s.is_empty())
            .unwrap_or_else(|| self.active_memory_repo_root());
        if repo.trim().is_empty() {
            self.set_toast("当前未绑定项目目录，无法打开 ATLAS.md", true, cx);
            return;
        }
        let atlas_path = Path::new(&repo).join(".hive").join("ATLAS.md");
        if !atlas_path.is_file() {
            let sub_repos: Vec<SubRepoSpec> = self
                .active_session()
                .filter(|s| paths_refer_same_dir(&s.repo_root, &repo))
                .map(|s| s.sub_repos.clone())
                .unwrap_or_default();
            if let Ok(doc) = self.daemon.build_atlas(&repo, &sub_repos, false, false) {
                if paths_refer_same_dir(&self.active_memory_repo_root(), &repo) {
                    self.atlas_doc = Some(doc);
                }
            } else {
                self.set_toast("尚未生成 .hive/ATLAS.md，请先点击「生成拓扑图谱」", true, cx);
                return;
            }
        }
        self.refresh_memory_and_souls_quiet();
        self.open_file_tab(repo, ".hive/ATLAS.md".to_string(), cx);
    }

    pub fn refresh_memory_and_souls(&mut self, cx: &mut Context<Self>) {
        self.refresh_memory_and_souls_quiet();
        cx.notify();
    }

    pub fn append_quick_memory_note(&mut self, cx: &mut Context<Self>) {
        let summary = self.memory_append_input.read(cx).text().trim().to_string();
        if summary.is_empty() {
            self.set_toast("请先输入要记入项目记忆的经验内容", true, cx);
            return;
        }
        let sid = self.active_session_id.clone();
        let repo = self.active_memory_repo_root();
        if sid.is_empty() && repo.trim().is_empty() {
            self.set_toast("当前未绑定项目目录，无法写入记忆", true, cx);
            return;
        }
        match self
            .daemon
            .write_memory_append(&sid, &repo, "人工经验沉淀", &summary)
        {
            Ok(doc) => {
                let ver = doc.version;
                self.memory_doc = Some(doc);
                self.memory_append_input.update(cx, |f, cx| f.clear(cx));
                self.set_toast(format!("已追加至 .hive/MEMORY.md (v{ver})"), false, cx);
            }
            Err(err) => self.set_toast(format!("写入项目记忆失败: {err}"), true, cx),
        }
    }

    pub fn open_memory_file_in_editor(&mut self, cx: &mut Context<Self>) {
        let repo = self.active_memory_repo_root();
        if repo.trim().is_empty() {
            self.set_toast("当前未绑定项目目录，无法打开 MEMORY.md", true, cx);
            return;
        }
        let sid = self.active_session_id.clone();
        let mem_path = Path::new(&repo).join(".hive").join("MEMORY.md");
        if !mem_path.is_file() {
            let tpl = default_memory_template(&repo);
            if let Ok(doc) = self.daemon.write_memory_set(&sid, &repo, &tpl, 0) {
                self.memory_doc = Some(doc);
            } else {
                let hive_dir = Path::new(&repo).join(".hive");
                if let Err(err) = std::fs::create_dir_all(&hive_dir)
                    .and_then(|_| std::fs::write(&mem_path, &tpl))
                {
                    self.set_toast(format!("初始化 MEMORY.md 失败: {err}"), true, cx);
                    return;
                }
            }
        }
        self.refresh_memory_and_souls_quiet();
        self.open_file_tab(repo, ".hive/MEMORY.md".to_string(), cx);
    }

    pub fn open_role_soul_in_editor(
        &mut self,
        member_name: &str,
        member_role: &str,
        cx: &mut Context<Self>,
    ) {
        let repo = self.active_memory_repo_root();
        if repo.trim().is_empty() {
            self.set_toast("当前未绑定项目目录，无法打开角色 SOUL", true, cx);
            return;
        }
        let clean_name = member_name
            .trim()
            .trim_start_matches('@')
            .replace(['/', '\\'], "")
            .replace("..", "");
        if clean_name.is_empty() {
            return;
        }
        let sid = self.active_session_id.clone();
        let rel_path = format!(".hive/roles/{clean_name}.md");
        let abs_path = Path::new(&repo).join(&rel_path);
        let exists_via_rpc = self
            .daemon
            .read_role_soul(&sid, &repo, &clean_name)
            .map(|r| r.exists && !r.content.trim().is_empty())
            .unwrap_or(false);
        if !abs_path.is_file() && !exists_via_rpc {
            let tpl = default_role_soul_template(&clean_name, member_role);
            if let Err(rpc_err) = self.daemon.write_role_soul(&sid, &repo, &clean_name, &tpl) {
                let roles_dir = Path::new(&repo).join(".hive").join("roles");
                if let Err(fs_err) = std::fs::create_dir_all(&roles_dir)
                    .and_then(|_| std::fs::write(&abs_path, &tpl))
                {
                    self.set_toast(
                        format!("初始化角色 SOUL 失败: {rpc_err} / {fs_err}"),
                        true,
                        cx,
                    );
                    return;
                }
            }
        }
        self.refresh_memory_and_souls_quiet();
        self.open_file_tab(repo, rel_path, cx);
    }

    pub fn active_trigger_count(&self) -> usize {
        self.session_triggers
            .iter()
            .filter(|t| t.status.trim().eq_ignore_ascii_case("active"))
            .count()
    }

    pub fn refresh_session_triggers(&mut self, cx: &mut Context<Self>) {
        if self.active_session_id.is_empty() {
            self.session_triggers.clear();
            cx.notify();
            return;
        }
        if let Ok(trigs) = self.daemon.list_triggers(&self.active_session_id) {
            self.session_triggers = trigs;
        }
        cx.notify();
    }

    pub fn submit_new_trigger(&mut self, cx: &mut Context<Self>) {
        if self.active_session_id.is_empty() {
            self.set_toast("请先选择或创建 Hive Session", true, cx);
            return;
        }
        let expr = self.trigger_expr_input.read(cx).text().trim().to_string();
        if expr.is_empty() {
            self.set_toast("请输入条件命令或 Cron 表达式", true, cx);
            return;
        }
        let kind = if self.trigger_kind.eq_ignore_ascii_case("cron") {
            "cron"
        } else {
            "condition"
        };
        let wake = {
            let w = self.trigger_wake_member.trim().trim_start_matches('@');
            if w.is_empty() { "coord" } else { w }.to_string()
        };
        let prompt = self.trigger_prompt_input.read(cx).text().trim().to_string();
        let short_name: String = expr.chars().take(28).collect();
        let max_runs = if kind == "condition" { 1 } else { 0 };
        match self.daemon.add_trigger(
            &self.active_session_id,
            kind,
            &short_name,
            &expr,
            15,
            3600,
            &wake,
            &prompt,
            max_runs,
        ) {
            Ok(created) => {
                self.trigger_expr_input.update(cx, |f, cx| f.clear(cx));
                self.trigger_prompt_input.update(cx, |f, cx| f.clear(cx));
                self.refresh_session_triggers(cx);
                self.set_toast(
                    format!("已创建{}触发器 ({})", if kind == "cron" { "定时" } else { "条件" }, created.id),
                    false,
                    cx,
                );
            }
            Err(err) => self.set_toast(format!("创建触发器失败: {err}"), true, cx),
        }
    }

    pub fn cancel_session_trigger(&mut self, trigger_id: &str, cx: &mut Context<Self>) {
        if self.active_session_id.is_empty() || trigger_id.trim().is_empty() {
            return;
        }
        match self
            .daemon
            .cancel_trigger(&self.active_session_id, trigger_id)
        {
            Ok(_) => {
                self.refresh_session_triggers(cx);
                self.set_toast(format!("已取消触发器 {trigger_id}"), false, cx);
            }
            Err(err) => self.set_toast(format!("取消触发器失败: {err}"), true, cx),
        }
    }

    pub fn toggle_member_pause(&mut self, member: &Member, cx: &mut Context<Self>) {
        let (target_state, reason, msg) = if member.is_paused() {
            ("waiting", "manual_resume", format!("已恢复 @{} 自动唤醒", member.name))
        } else {
            ("hibernated", "manual_pause", format!("已暂停 @{} 自动唤醒", member.name))
        };
        match self
            .daemon
            .set_worker_state(&self.active_session_id, &member.name, target_state, reason)
        {
            Ok(_) => {
                self.refresh_active_data(false, cx);
                self.set_toast(msg, false, cx);
            }
            Err(err) => self.set_toast(format!("切换角色状态失败: {err}"), true, cx),
        }
    }

    pub fn remove_member(&mut self, member_name: &str, cx: &mut Context<Self>) {
        if member_name == "coord" {
            self.set_toast("@coord 受保护不可移除", true, cx);
            return;
        }
        match self
            .daemon
            .remove_worker(&self.active_session_id, member_name)
        {
            Ok(_) => {
                self.refresh_active_data(false, cx);
                self.set_toast(format!("已移除角色 @{member_name}"), false, cx);
            }
            Err(err) => self.set_toast(format!("移除角色失败: {err}"), true, cx),
        }
    }

    pub fn open_command_palette(
        &mut self,
        files_only: bool,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let p = self.palette;
        let placeholder = if files_only {
            "搜索当前工作区文件..."
        } else {
            "输入命令、Session、@成员、文件名或主题名..."
        };
        let query = cx.new(|cx| TextField::new(placeholder, p, cx));
        let fh = query.read(cx).focus_handle(cx);
        window.focus(&fh, cx);
        cx.subscribe_in(&query, window, |this, _, ev: &TextFieldEvent, window, cx| match ev {
            TextFieldEvent::Changed(_) => {
                if let Some(ModalState::CommandPalette { selected_idx, .. }) = &mut this.modal {
                    *selected_idx = 0;
                }
                cx.notify();
            }
            TextFieldEvent::Submit(_) => {
                let idx = match &this.modal {
                    Some(ModalState::CommandPalette { selected_idx, .. }) => *selected_idx,
                    _ => 0,
                };
                this.execute_command_palette_index(idx, window, cx);
            }
            TextFieldEvent::Escape => {
                this.close_modal(cx);
            }
        })
        .detach();
        self.open_modal(
            ModalState::CommandPalette {
                query,
                selected_idx: 0,
                files_only,
            },
            cx,
        );
    }

    pub fn open_create_project_modal(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        self.project_group_add_menu_id = None;
        self.pending_project_target_group_id = None;
        self.open_create_project_modal_for_group(None, window, cx);
    }

    pub fn open_create_project_modal_for_group(
        &mut self,
        target_group_id: Option<String>,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let p = self.palette;
        let default_parent = if !self.selected_project_root.is_empty() {
            Path::new(&self.selected_project_root)
                .parent()
                .map(|d| d.to_string_lossy().to_string())
                .unwrap_or_else(|| self.current_work_dir())
        } else {
            std::env::var("HOME")
                .map(|h| format!("{h}/Documents/git"))
                .unwrap_or_else(|_| "/tmp".to_string())
        };
        let name_input = cx.new(|cx| TextField::new("项目名称", p, cx));
        let parent_dir_input = cx.new(|cx| {
            TextField::new("父目录路径", p, cx).with_initial_value(default_parent.clone())
        });
        let sub_filter_input = cx.new(|cx| TextField::new("筛选子目录或 Git 仓库...", p, cx));
        let norm_parent = std::fs::canonicalize(&default_parent)
            .unwrap_or_else(|_| PathBuf::from(&default_parent))
            .to_string_lossy()
            .to_string();
        let sub_entries: Vec<SubRepoSelection> = self
            .daemon
            .scan_child_entries(&norm_parent)
            .into_iter()
            .map(|spec| SubRepoSelection {
                selected: false,
                isolate_write: false,
                spec,
            })
            .collect();
        let target_branch_input = cx.new(|cx| TextField::new("输入分支名称", p, cx));
        let wt = CreateProjectWorktreeState {
            tab_mode: CreateProjectTabMode::Standard,
            branch_mode: WorktreeBranchMode::NewBranch,
            target_branch_input,
            source_label: String::new(),
            rows: Vec::new(),
            init_submodules: false,
            link_shared: true,
            fetching: false,
            creating: false,
            status_note: String::new(),
            error_note: String::new(),
        };
        let fh = name_input.read(cx).focus_handle(cx);
        window.focus(&fh, cx);
        self.open_modal(
            ModalState::CreateProject {
                import_dir: None,
                target_group_id: target_group_id.clone(),
                name_input,
                parent_dir_input,
                init_git: false,
                scanned_dir: norm_parent,
                sub_entries,
                sub_filter_input,
                wt,
            },
            cx,
        );
        self.pending_project_target_group_id = target_group_id;
    }

    /// Collects Git repository directories belonging to an existing Hive project (either a standalone
    /// Git repo itself or all child Git repositories attached to a multi-repo project).
    pub fn collect_project_source_git_dirs(&self, project_root: &str) -> Vec<String> {
        let norm_root = std::fs::canonicalize(project_root)
            .unwrap_or_else(|_| PathBuf::from(project_root))
            .to_string_lossy()
            .to_string();
        let root_path = Path::new(&norm_root);
        if root_path.join(".git").exists() {
            return vec![norm_root];
        }
        let mut seen = HashSet::new();
        let mut out = Vec::new();
        fn push_if_dir(raw: &str, seen: &mut HashSet<String>, out: &mut Vec<String>) {
            let trimmed = raw.trim();
            if trimmed.is_empty() {
                return;
            }
            let p = std::fs::canonicalize(trimmed)
                .unwrap_or_else(|_| PathBuf::from(trimmed))
                .to_string_lossy()
                .to_string();
            if Path::new(&p).is_dir() && seen.insert(p.clone()) {
                out.push(p);
            }
        }

        if let Some(saved_subs) = self.prefs.project_sub_dirs.get(&norm_root) {
            for p in saved_subs {
                push_if_dir(p, &mut seen, &mut out);
            }
        }
        for s in &self.sessions {
            if paths_refer_same_dir(&s.repo_root, &norm_root) {
                for sr in s.valid_sub_repos() {
                    let p = if !sr.effective_path.trim().is_empty() {
                        sr.effective_path.as_str()
                    } else {
                        sr.path.as_str()
                    };
                    push_if_dir(p, &mut seen, &mut out);
                }
            }
        }
        if out.is_empty() {
            for entry in self.daemon.scan_child_entries(&norm_root) {
                if entry.is_git {
                    push_if_dir(&entry.path, &mut seen, &mut out);
                }
            }
        }
        out
    }

    /// Expands a chosen source directory (single Git repo or outer directory of child Git repos)
    /// into concrete repository directories.
    pub fn expand_worktree_source_dirs(&self, raw_dirs: &[String]) -> Vec<String> {
        let mut seen = HashSet::new();
        let mut out = Vec::new();
        for raw in raw_dirs {
            let trimmed = raw.trim();
            if trimmed.is_empty() {
                continue;
            }
            let norm = std::fs::canonicalize(trimmed)
                .unwrap_or_else(|_| PathBuf::from(trimmed))
                .to_string_lossy()
                .to_string();
            let p = Path::new(&norm);
            if !p.is_dir() {
                continue;
            }
            if p.join(".git").exists() {
                if seen.insert(norm.clone()) {
                    out.push(norm);
                }
                continue;
            }
            let children = self.daemon.scan_child_entries(&norm);
            let mut added_git = false;
            for ch in children {
                if ch.is_git {
                    let cn = std::fs::canonicalize(&ch.path)
                        .unwrap_or_else(|_| PathBuf::from(&ch.path))
                        .to_string_lossy()
                        .to_string();
                    if seen.insert(cn.clone()) {
                        out.push(cn);
                    }
                    added_git = true;
                }
            }
            if !added_git && seen.insert(norm.clone()) {
                out.push(norm);
            }
        }
        out
    }

    /// Asynchronously inspects local & remote branches for selected source repos inside the
    /// CreateProject Worktree modal without blocking UI rendering.
    pub fn load_worktree_sources_into_modal(
        &mut self,
        dirs: Vec<String>,
        label: String,
        append: bool,
        fetch_remote: bool,
        cx: &mut Context<Self>,
    ) {
        let expanded = self.expand_worktree_source_dirs(&dirs);
        if expanded.is_empty() {
            if let Some(ModalState::CreateProject { wt, .. }) = &mut self.modal {
                wt.error_note = "所选目录未包含有效的 Git 仓库".to_string();
                wt.fetching = false;
            }
            cx.notify();
            return;
        }

        if let Some(ModalState::CreateProject { wt, .. }) = &mut self.modal {
            wt.fetching = true;
            wt.error_note.clear();
            if !append && !label.is_empty() {
                wt.source_label = label.clone();
            }
            wt.status_note = if fetch_remote {
                format!("正在同步 {} 个源仓库的远端分支...", expanded.len())
            } else {
                format!("正在读取 {} 个源仓库的分支信息...", expanded.len())
            };
        }
        cx.notify();

        let daemon = self.daemon.clone();
        cx.spawn(async move |this, cx| {
            let res = cx
                .background_executor()
                .spawn(async move { daemon.inspect_repo_branches(&expanded, fetch_remote) })
                .await;
            let _ = this.update(cx, |app, cx| {
                if let Some(ModalState::CreateProject { wt, .. }) = &mut app.modal {
                    wt.fetching = false;
                    match res {
                        Ok(infos) => {
                            let existing_by_path: HashMap<String, WorktreeRepoRow> = wt
                                .rows
                                .iter()
                                .map(|r| (r.info.source_path.clone(), r.clone()))
                                .collect();
                            let mut next_rows = if append {
                                wt.rows.clone()
                            } else {
                                Vec::new()
                            };
                            for info in infos {
                                let key = info.source_path.clone();
                                if let Some(prev) = existing_by_path.get(&key) {
                                    let mut updated = WorktreeRepoRow::from_info(info);
                                    updated.selected = prev.selected;
                                    updated.reference_only = prev.reference_only;
                                    if !prev.base_ref.trim().is_empty() {
                                        updated.base_ref = prev.base_ref.clone();
                                    }
                                    if append {
                                        if let Some(slot) = next_rows
                                            .iter_mut()
                                            .find(|r| r.info.source_path == key)
                                        {
                                            *slot = updated;
                                        } else {
                                            next_rows.push(updated);
                                        }
                                    } else {
                                        next_rows.push(updated);
                                    }
                                } else {
                                    next_rows.push(WorktreeRepoRow::from_info(info));
                                }
                            }
                            let any_submodules = next_rows
                                .iter()
                                .any(|r| r.selected && r.info.has_submodules);
                            if !append && any_submodules {
                                wt.init_submodules = true;
                            }
                            let warn_count = next_rows
                                .iter()
                                .filter(|r| !r.info.fetch_warning.is_empty())
                                .count();
                            let git_count = next_rows.iter().filter(|r| r.info.is_git).count();
                            let remote_count =
                                next_rows.iter().filter(|r| r.info.has_remote).count();
                            wt.rows = next_rows;
                            wt.status_note = if warn_count > 0 {
                                format!(
                                    "已加载 {git_count} 个 Git 仓库（{remote_count} 个含远端，{warn_count} 个远端同步跳过/离线，可直接使用本地分支）"
                                )
                            } else if fetch_remote {
                                format!(
                                    "远端同步完成：已加载 {git_count} 个 Git 仓库（{remote_count} 个含远端）"
                                )
                            } else {
                                format!(
                                    "已加载 {git_count} 个 Git 仓库（{remote_count} 个含远端 · 默认以来源仓库当前分支为源分支）"
                                )
                            };
                        }
                        Err(err) => {
                            wt.error_note = format!("读取仓库分支失败: {err}");
                            wt.status_note.clear();
                        }
                    }
                }
                cx.notify();
            });
        })
        .detach();
    }

    /// Validates the Worktree modal, immediately closes the modal and inserts the new project
    /// into the sidebar (assigned to target_group_id if initiated from a project group), streams
    /// live per-repo progress in the center workspace pane, and automatically enters the newly
    /// created project's native Agent CLI terminal upon completion.
    pub fn submit_worktree_project_from_modal(
        &mut self,
        project_name: String,
        parent_dir: String,
        cx: &mut Context<Self>,
    ) {
        let name = project_name.trim().to_string();
        if name.is_empty()
            || name.contains('/')
            || name.contains('\\')
            || name == "."
            || name == ".."
        {
            if let Some(ModalState::CreateProject { wt, .. }) = &mut self.modal {
                wt.error_note = "请输入有效的项目名称".to_string();
            }
            cx.notify();
            return;
        }
        let parent = parent_dir.trim().to_string();
        if parent.is_empty() {
            if let Some(ModalState::CreateProject { wt, .. }) = &mut self.modal {
                wt.error_note = "请指定新项目的存放目录".to_string();
            }
            cx.notify();
            return;
        }

        let norm_parent = std::fs::canonicalize(&parent)
            .unwrap_or_else(|_| PathBuf::from(&parent));
        let planned_path = norm_parent.join(&name);
        if planned_path.exists() {
            let non_empty = !planned_path.is_dir()
                || std::fs::read_dir(&planned_path)
                    .map(|mut rd| rd.next().is_some())
                    .unwrap_or(true);
            if non_empty {
                if let Some(ModalState::CreateProject { wt, .. }) = &mut self.modal {
                    wt.error_note = format!(
                        "目标目录已存在且非空: {}",
                        planned_path.to_string_lossy()
                    );
                }
                cx.notify();
                return;
            }
        }
        let planned_root = planned_path.to_string_lossy().to_string();

        let (input, target_group_id, branch_label, items, source_label) = match &mut self.modal {
            Some(ModalState::CreateProject {
                target_group_id,
                wt,
                ..
            }) => {
                if wt.creating {
                    return;
                }
                let target_branch = wt.target_branch_input.read(cx).text().trim().to_string();
                let selected_rows: Vec<&WorktreeRepoRow> =
                    wt.rows.iter().filter(|r| r.selected).collect();
                if selected_rows.is_empty() {
                    wt.error_note = "请至少选择一个源仓库".to_string();
                    cx.notify();
                    return;
                }
                let has_worktree_repo = selected_rows
                    .iter()
                    .any(|r| r.info.is_git && !r.reference_only);
                if has_worktree_repo && target_branch.is_empty() {
                    wt.error_note = match wt.branch_mode {
                        WorktreeBranchMode::NewBranch => "请输入要创建的新分支名称".to_string(),
                        WorktreeBranchMode::CheckoutExisting => {
                            "请选择或输入要检出的已有分支名称".to_string()
                        }
                    };
                    cx.notify();
                    return;
                }

                let action_str = match wt.branch_mode {
                    WorktreeBranchMode::NewBranch => "new_branch",
                    WorktreeBranchMode::CheckoutExisting => "checkout",
                };
                let mut repos: Vec<RepoWorktreePlan> = Vec::with_capacity(selected_rows.len());
                let mut prov_items: Vec<RepoProvisionItem> =
                    Vec::with_capacity(selected_rows.len());
                for r in selected_rows {
                    let action = if !r.info.is_git || r.reference_only {
                        "reference".to_string()
                    } else {
                        action_str.to_string()
                    };
                    let base_ref = r.base_ref.trim().to_string();
                    repos.push(RepoWorktreePlan {
                        name: r.info.name.clone(),
                        source_path: r.info.source_path.clone(),
                        action: action.clone(),
                        base_ref: base_ref.clone(),
                        target_branch: target_branch.clone(),
                    });
                    let init_detail = if action == "reference" {
                        "等待关联原目录".to_string()
                    } else if action == "checkout" {
                        format!("等待检出分支 {target_branch}")
                    } else if base_ref.is_empty() {
                        format!("等待基于当前分支创建 {target_branch}")
                    } else {
                        format!("等待基于 {base_ref} 创建 {target_branch}")
                    };
                    prov_items.push(RepoProvisionItem {
                        name: r.info.name.clone(),
                        source_path: r.info.source_path.clone(),
                        action,
                        base_ref,
                        target_branch: target_branch.clone(),
                        stage: RepoProvisionStage::Pending,
                        detail: init_detail,
                    });
                }

                let gid = target_group_id
                    .clone()
                    .or_else(|| self.pending_project_target_group_id.clone());
                let inp = CreateWorktreeProjectInput {
                    project_name: name.clone(),
                    parent_dir: norm_parent.to_string_lossy().to_string(),
                    repos,
                    init_submodules: wt.init_submodules,
                    link_shared: wt.link_shared,
                    shared_dirs: Vec::new(),
                };
                (
                    inp,
                    gid,
                    target_branch,
                    prov_items,
                    wt.source_label.clone(),
                )
            }
            _ => return,
        };

        // Immediately close the modal and register the project in the sidebar & target group!
        self.modal = None;
        self.pending_project_target_group_id = None;
        if !self
            .prefs
            .pinned_projects
            .iter()
            .any(|p| paths_refer_same_dir(p, &planned_root))
        {
            self.prefs.pinned_projects.push(planned_root.clone());
        }
        self.prefs
            .hidden_projects
            .retain(|h| !paths_refer_same_dir(h, &planned_root));
        if let Some(ref gid) = target_group_id {
            if let Some(g) = self.prefs.project_groups.iter_mut().find(|g| g.id == *gid) {
                g.collapsed = false;
            }
            self.assign_project_to_group(&planned_root, Some(gid), cx);
        } else {
            self.assign_project_to_group(&planned_root, None, cx);
        }
        self.collapsed_projects
            .retain(|p| !paths_refer_same_dir(p, &planned_root));
        self.save_prefs();

        // Focus the newly creating project so the center stage renders the live progress view.
        if let Some(prev) = self.sub_stop.take() {
            prev.store(true, Ordering::Release);
        }
        self.selected_project_root = planned_root.clone();
        self.left_focus_is_project = true;
        self.active_session_id.clear();
        self.active_member_name.clear();
        self.plan_focused = false;
        self.clear_session_scoped_review_state(cx);
        self.session_status = None;

        self.creating_projects.insert(
            planned_root.clone(),
            CreatingWorktreeProject {
                project_root: planned_root.clone(),
                project_name: name.clone(),
                target_group_id: target_group_id.clone(),
                branch_label,
                init_submodules: input.init_submodules,
                link_shared: input.link_shared,
                items,
                logs: vec![format!("开始创建 Git Worktree 项目 {name}...")],
                finished: false,
                error: None,
                retry_input: input.clone(),
                retry_source_label: source_label,
            },
        );
        cx.notify();

        let daemon = self.daemon.clone();
        let events_buf: Arc<parking_lot::Mutex<Vec<WorktreeProgressEvent>>> =
            Arc::new(parking_lot::Mutex::new(Vec::new()));
        let events_bg = events_buf.clone();
        let done_flag = Arc::new(AtomicBool::new(false));
        let done_bg = done_flag.clone();
        let result_slot: Arc<
            parking_lot::Mutex<Option<anyhow::Result<crate::models::CreateWorktreeProjectResult>>>,
        > = Arc::new(parking_lot::Mutex::new(None));
        let result_bg = result_slot.clone();

        cx.background_executor()
            .spawn(async move {
                let res = daemon.create_worktree_project_streaming(&input, |ev| {
                    events_bg.lock().push(ev);
                });
                *result_bg.lock() = Some(res);
                done_bg.store(true, Ordering::Release);
            })
            .detach();

        let planned_key = planned_root.clone();
        let target_gid_done = target_group_id.clone();
        cx.spawn(async move |this, cx| {
            loop {
                let batch: Vec<WorktreeProgressEvent> = {
                    let mut guard = events_buf.lock();
                    std::mem::take(&mut *guard)
                };
                if !batch.is_empty() {
                    let key_ref = planned_key.clone();
                    let _ = this.update(cx, |app, cx| {
                        if let Some(cp) = app.creating_projects.get_mut(&key_ref) {
                            for ev in batch {
                                if !ev.message.trim().is_empty() {
                                    cp.logs.push(ev.message.clone());
                                    if cp.logs.len() > 80 {
                                        let drain_n = cp.logs.len() - 80;
                                        cp.logs.drain(..drain_n);
                                    }
                                }
                                let idx_opt = if ev.repo_index >= 0 {
                                    Some(ev.repo_index as usize)
                                } else {
                                    None
                                };
                                match ev.phase.as_str() {
                                    "repo_start" => {
                                        if let Some(idx) = idx_opt {
                                            if let Some(it) = cp.items.get_mut(idx) {
                                                it.stage = RepoProvisionStage::Running;
                                                it.detail = ev.message.clone();
                                            }
                                        }
                                    }
                                    "submodules" | "link_shared" | "atlas_sync" => {
                                        if let Some(idx) = idx_opt {
                                            if let Some(it) = cp.items.get_mut(idx) {
                                                it.stage = RepoProvisionStage::Running;
                                                it.detail = ev.message.clone();
                                            }
                                        }
                                    }
                                    "repo_done" => {
                                        if let Some(idx) = idx_opt {
                                            if let Some(it) = cp.items.get_mut(idx) {
                                                it.stage = RepoProvisionStage::Done;
                                                if !ev.branch.is_empty() {
                                                    it.target_branch = ev.branch.clone();
                                                }
                                                it.detail = ev.message.clone();
                                            }
                                        }
                                    }
                                    "rollback" => {
                                        if let Some(idx) = idx_opt {
                                            if let Some(it) = cp.items.get_mut(idx) {
                                                it.stage =
                                                    RepoProvisionStage::Failed(ev.message.clone());
                                                it.detail = ev.message.clone();
                                            }
                                        }
                                    }
                                    _ => {}
                                }
                            }
                            cx.notify();
                        }
                    });
                }

                if done_flag.load(Ordering::Acquire) {
                    let final_res = result_slot.lock().take();
                    if let Some(res) = final_res {
                        let key_ref = planned_key.clone();
                        let gid_ref = target_gid_done.clone();
                        let _ = this.update(cx, |app, cx| match res {
                            Ok(created) => {
                                app.creating_projects.remove(&key_ref);
                                // Align any symlink canonicalization difference between planned and actual path.
                                if created.project_root != key_ref {
                                    for p in &mut app.prefs.pinned_projects {
                                        if *p == key_ref {
                                            *p = created.project_root.clone();
                                        }
                                    }
                                    for g in &mut app.prefs.project_groups {
                                        for p in &mut g.projects {
                                            if *p == key_ref {
                                                *p = created.project_root.clone();
                                            }
                                        }
                                    }
                                }
                                if created.backfilled_source_atlas
                                    && !created.source_project_root.trim().is_empty()
                                {
                                    let bg_daemon = app.daemon.clone();
                                    let bg_src = created.source_project_root.clone();
                                    cx.background_executor()
                                        .spawn(async move {
                                            let _ = bg_daemon.build_atlas(&bg_src, &[], true, true);
                                        })
                                        .detach();
                                }
                                app.finalize_add_project_in_group(
                                    created.project_root,
                                    None,
                                    created.sub_repos,
                                    gid_ref,
                                    cx,
                                );
                            }
                            Err(err) => {
                                let err_msg = err.to_string();
                                if let Some(cp) = app.creating_projects.get_mut(&key_ref) {
                                    cp.finished = true;
                                    cp.error = Some(err_msg.clone());
                                    for it in &mut cp.items {
                                        if matches!(it.stage, RepoProvisionStage::Running) {
                                            it.stage = RepoProvisionStage::Failed(err_msg.clone());
                                        }
                                    }
                                    cp.logs.push(format!("创建失败（已自动回滚）: {err_msg}"));
                                }
                                app.set_toast(format!("Worktree 创建失败: {err_msg}"), true, cx);
                                cx.notify();
                            }
                        });
                    }
                    break;
                }

                cx.background_executor()
                    .timer(Duration::from_millis(35))
                    .await;
            }
        })
        .detach();
    }

    /// Removes a failed Worktree provisioning placeholder from the sidebar and workspace.
    pub fn dismiss_creating_worktree_project(&mut self, root: &str, cx: &mut Context<Self>) {
        self.creating_projects
            .retain(|k, v| !paths_refer_same_dir(k, root) && !paths_refer_same_dir(&v.project_root, root));
        self.prefs
            .pinned_projects
            .retain(|p| !paths_refer_same_dir(p, root));
        for g in &mut self.prefs.project_groups {
            g.projects.retain(|p| !paths_refer_same_dir(p, root));
        }
        if paths_refer_same_dir(&self.selected_project_root, root) {
            self.selected_project_root.clear();
        }
        self.save_prefs();
        cx.notify();
    }

    /// Re-opens the CreateProject Worktree modal prefilled with the previous failed plan so the
    /// user can adjust parameters and retry without re-selecting every repository.
    pub fn retry_creating_worktree_project(
        &mut self,
        root: &str,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let Some(cp) = self.creating_project_for_root(root).cloned() else {
            return;
        };
        self.dismiss_creating_worktree_project(root, cx);
        self.open_create_project_modal_for_group(cp.target_group_id.clone(), window, cx);
        let dirs: Vec<String> = cp
            .retry_input
            .repos
            .iter()
            .map(|r| r.source_path.clone())
            .collect();
        let branch_mode = if cp
            .retry_input
            .repos
            .iter()
            .any(|r| r.action == "checkout")
        {
            WorktreeBranchMode::CheckoutExisting
        } else {
            WorktreeBranchMode::NewBranch
        };
        if let Some(ModalState::CreateProject {
            name_input,
            parent_dir_input,
            wt,
            ..
        }) = &mut self.modal
        {
            name_input.update(cx, |f, cx| f.set_text(cp.project_name.clone(), cx));
            parent_dir_input.update(cx, |f, cx| f.set_text(cp.retry_input.parent_dir.clone(), cx));
            wt.tab_mode = CreateProjectTabMode::Worktree;
            wt.branch_mode = branch_mode;
            wt.init_submodules = cp.init_submodules;
            wt.link_shared = cp.link_shared;
            wt.target_branch_input
                .update(cx, |f, cx| f.set_text(cp.branch_label.clone(), cx));
            if let Some(err) = cp.error {
                wt.error_note = format!("上次尝试失败: {err}");
            }
        }
        if !dirs.is_empty() {
            self.load_worktree_sources_into_modal(dirs, cp.retry_source_label, false, false, cx);
        }
        cx.notify();
    }

    pub fn open_rename_session_modal(
        &mut self,
        session_id: String,
        current_name: String,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let p = self.palette;
        let cur = self
            .sessions
            .iter()
            .find(|s| s.id == session_id)
            .map(|s| s.name.clone())
            .filter(|s| !s.trim().is_empty())
            .unwrap_or(current_name);
        let name_input = cx.new(|cx| TextField::new("会话名称", p, cx).with_initial_value(cur));
        let fh = name_input.read(cx).focus_handle(cx);
        window.focus(&fh, cx);
        self.open_modal(
            ModalState::RenameSession {
                session_id,
                name_input,
            },
            cx,
        );
    }

    pub fn open_rename_project_modal(
        &mut self,
        repo_root: String,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let p = self.palette;
        let cur = self.project_display_name(&repo_root);
        let name_input = cx.new(|cx| TextField::new("项目名称", p, cx).with_initial_value(cur));
        let fh = name_input.read(cx).focus_handle(cx);
        window.focus(&fh, cx);
        self.open_modal(
            ModalState::RenameProject {
                repo_root,
                name_input,
            },
            cx,
        );
    }

    pub fn open_rename_project_group_modal(
        &mut self,
        group_id: String,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let p = self.palette;
        let cur = self
            .prefs
            .project_groups
            .iter()
            .find(|g| g.id == group_id)
            .map(|g| g.name.clone())
            .unwrap_or_default();
        let name_input =
            cx.new(|cx| TextField::new("项目组名称", p, cx).with_initial_value(cur));
        let fh = name_input.read(cx).focus_handle(cx);
        window.focus(&fh, cx);
        self.open_modal(
            ModalState::RenameProjectGroup {
                group_id,
                name_input,
            },
            cx,
        );
    }

    pub fn open_confirm_delete_project_modal(
        &mut self,
        repo_root: String,
        cx: &mut Context<Self>,
    ) {
        // 0ms fast structural scan (pure `.git` file header reads, zero git subprocesses)
        // so the confirmation modal appears instantaneously even for large multi-repo worktrees.
        let wt_info = detect_project_linked_worktrees_fast(&repo_root);
        let has_wt = wt_info.has_worktrees();
        let target_root = repo_root.clone();
        let bg_info = wt_info.clone();
        self.open_modal(
            ModalState::ConfirmDeleteProject {
                repo_root,
                clean_worktrees: false,
                wt_info,
                checking_dirty: has_wt,
            },
            cx,
        );
        if has_wt {
            cx.spawn(async move |this, cx| {
                let checked = cx
                    .background_executor()
                    .spawn(async move {
                        let mut info = bg_info;
                        populate_worktrees_dirty_parallel(&mut info);
                        info
                    })
                    .await;
                let _ = this.update(cx, |app, cx| {
                    if let Some(ModalState::ConfirmDeleteProject {
                        repo_root: open_root,
                        wt_info,
                        checking_dirty,
                        ..
                    }) = &mut app.modal
                    {
                        if paths_refer_same_dir(open_root, &target_root) {
                            *wt_info = checked;
                            *checking_dirty = false;
                            cx.notify();
                        }
                    }
                });
            })
            .detach();
        }
    }

    pub fn open_confirm_delete_session_modal(
        &mut self,
        session_id: String,
        session_name: String,
        cx: &mut Context<Self>,
    ) {
        self.open_modal(
            ModalState::ConfirmDeleteSession {
                session_id,
                session_name,
            },
            cx,
        );
    }

    pub fn open_archive_session_modal(
        &mut self,
        session_id: String,
        session_name: String,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        if session_id.trim().is_empty() {
            self.set_toast("请先选择一个要归档的 Hive Session", true, cx);
            return;
        }
        let p = self.palette;
        let note_input = cx.new(|cx| {
            TextField::new(
                "留空则自动汇总里程碑，或手写关键踩坑/结论记入 .hive/MEMORY.md",
                p,
                cx,
            )
        });
        let sid_sub = session_id.clone();
        let sname_sub = session_name.clone();
        cx.subscribe_in(&note_input, window, move |this, _, ev: &TextFieldEvent, _, cx| {
            match ev {
                TextFieldEvent::Submit(raw) => {
                    this.submit_archive_session(
                        sid_sub.clone(),
                        sname_sub.clone(),
                        raw.trim().to_string(),
                        cx,
                    );
                }
                TextFieldEvent::Escape => this.close_modal(cx),
                _ => {}
            }
        })
        .detach();
        let fh = note_input.read(cx).focus_handle(cx);
        window.focus(&fh, cx);
        self.open_modal(
            ModalState::ArchiveSession {
                session_id,
                session_name,
                note_input,
            },
            cx,
        );
    }

    pub fn submit_archive_session(
        &mut self,
        session_id: String,
        session_name: String,
        memory_note: String,
        cx: &mut Context<Self>,
    ) {
        match self
            .daemon
            .archive_session_with_note(&session_id, &memory_note)
        {
            Ok(_) => {
                self.close_modal(cx);
                self.refresh_active_data(false, cx);
                self.refresh_memory_and_souls_quiet();
                let label = if session_name.trim().is_empty() {
                    session_id
                } else {
                    session_name
                };
                self.set_toast(
                    format!("已归档会话「{label}」并沉淀记忆至 .hive/MEMORY.md"),
                    false,
                    cx,
                );
            }
            Err(err) => {
                self.set_toast(format!("归档会话失败: {err}"), true, cx);
            }
        }
    }

    pub fn open_confirm_remove_member_modal(
        &mut self,
        session_id: String,
        member_name: String,
        is_retired: bool,
        cx: &mut Context<Self>,
    ) {
        if member_name == "coord" {
            self.set_toast("@coord 受保护不可移除", true, cx);
            return;
        }
        self.open_modal(
            ModalState::ConfirmRemoveMember {
                session_id,
                member_name,
                is_retired,
            },
            cx,
        );
    }

    pub fn open_confirm_close_mounted_agent_modal(
        &mut self,
        session_id: String,
        tab_id: Option<u64>,
        saved_idx: usize,
        title: String,
        cx: &mut Context<Self>,
    ) {
        self.open_modal(
            ModalState::ConfirmCloseMountedAgent {
                session_id,
                tab_id,
                saved_idx,
                title,
            },
            cx,
        );
    }

    pub fn open_confirm_trash_fs_entry_modal(
        &mut self,
        root_dir: String,
        rel_path: String,
        is_dir: bool,
        cx: &mut Context<Self>,
    ) {
        self.open_modal(
            ModalState::ConfirmTrashFsEntry {
                root_dir,
                rel_path,
                is_dir,
            },
            cx,
        );
    }

    pub fn open_confirm_delete_quick_command_modal(
        &mut self,
        index: usize,
        label: String,
        cx: &mut Context<Self>,
    ) {
        self.open_modal(ModalState::ConfirmDeleteQuickCommand { index, label }, cx);
    }

    pub fn open_confirm_delete_project_group_modal(
        &mut self,
        group_id: String,
        cx: &mut Context<Self>,
    ) {
        let group_name = self
            .prefs
            .project_groups
            .iter()
            .find(|g| g.id == group_id)
            .map(|g| g.name.clone())
            .unwrap_or_else(|| "该项目组".to_string());
        self.open_modal(
            ModalState::ConfirmDeleteProjectGroup {
                group_id,
                group_name,
            },
            cx,
        );
    }

    pub fn build_new_session_role_row(
        &self,
        name: &str,
        role: &str,
        workspace: &str,
        driver: &str,
        model: &str,
        cx: &mut Context<Self>,
    ) -> NewSessionRoleRow {
        let p = self.palette;
        let clean_name = name.trim().trim_start_matches('@').to_string();
        let name_val = clean_name.clone();
        let model_val = model.trim().to_string();
        let drv = if driver.trim().is_empty() {
            self.preferred_installed_driver()
        } else {
            driver.trim().to_string()
        };
        let norm_role = match role.trim().to_ascii_lowercase().as_str() {
            "verifier" => "verifier".to_string(),
            "monitor" => "monitor".to_string(),
            _ => "worker".to_string(),
        };
        let norm_ws = if workspace.trim().is_empty() {
            if norm_role == "monitor" {
                "readonly".to_string()
            } else {
                "inherit".to_string()
            }
        } else {
            workspace.trim().to_string()
        };
        let name_input =
            cx.new(|cx| TextField::new("角色名", p, cx).with_initial_value(name_val));
        let model_input =
            cx.new(|cx| TextField::new("自定义模型名（留空默认）", p, cx).with_initial_value(model_val));
        NewSessionRoleRow {
            name_input,
            fixed_name: clean_name,
            role: norm_role,
            workspace: norm_ws,
            driver: drv,
            model_input,
        }
    }

    pub fn open_new_session_modal(
        &mut self,
        repo_root: String,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let p = self.palette;
        let name_input = cx.new(|cx| TextField::new("会话名称", p, cx));
        let model_input = cx.new(|cx| TextField::new("留空继承默认模型", p, cx));
        let target_branch_input = cx.new(|cx| TextField::new("输入新分支名称", p, cx));
        let default_driver = self.preferred_installed_driver();
        let norm_root = std::fs::canonicalize(&repo_root)
            .unwrap_or_else(|_| PathBuf::from(&repo_root))
            .to_string_lossy()
            .to_string();
        let saved_sub_paths: Vec<String> = self
            .prefs
            .project_sub_dirs
            .iter()
            .find(|(k, _)| paths_refer_same_dir(k, &norm_root))
            .map(|(_, v)| v.clone())
            .unwrap_or_default();

        let sub_repos: Vec<SubRepoSelection> = if Path::new(&norm_root).join(".git").exists() {
            Vec::new()
        } else {
            let mut scanned = self.daemon.scan_child_entries(&norm_root);
            // Merge any saved external/sibling sub-repos configured when this project was created.
            for sp in &saved_sub_paths {
                if scanned
                    .iter()
                    .any(|e| paths_refer_same_dir(&e.path, sp))
                {
                    continue;
                }
                let p_path = Path::new(sp);
                if !p_path.is_dir() {
                    continue;
                }
                let is_git = p_path.join(".git").exists();
                let base_branch = if is_git {
                    std::process::Command::new("git")
                        .args(["-C", sp, "rev-parse", "--abbrev-ref", "HEAD"])
                        .output()
                        .ok()
                        .filter(|o| o.status.success())
                        .map(|o| String::from_utf8_lossy(&o.stdout).trim().to_string())
                        .filter(|b| !b.is_empty() && b != "HEAD")
                        .unwrap_or_else(|| "main".to_string())
                } else {
                    String::new()
                };
                let name = p_path
                    .file_name()
                    .map(|s| s.to_string_lossy().to_string())
                    .unwrap_or_else(|| sp.clone());
                scanned.push(SubRepoSpec {
                    name,
                    path: sp.clone(),
                    is_git,
                    base_branch,
                    isolation_mode: "none".to_string(),
                    target_branch: String::new(),
                    effective_path: sp.clone(),
                });
            }
            if !saved_sub_paths.is_empty() {
                scanned
                    .into_iter()
                    .map(|spec| {
                        let sel = saved_sub_paths
                            .iter()
                            .any(|sp| paths_refer_same_dir(sp, &spec.path));
                        SubRepoSelection {
                            selected: sel,
                            isolate_write: false,
                            spec,
                        }
                    })
                    .collect()
            } else if scanned.len() >= 2 {
                let has_git = scanned.iter().any(|s| s.is_git);
                scanned
                    .into_iter()
                    .map(|spec| SubRepoSelection {
                        selected: if has_git { spec.is_git } else { true },
                        isolate_write: false,
                        spec,
                    })
                    .collect()
            } else {
                Vec::new()
            }
        };
        let templates = merge_team_templates_with_fallbacks(
            self.daemon.list_templates().unwrap_or_default(),
        );
        let fh = name_input.read(cx).focus_handle(cx);
        window.focus(&fh, cx);
        self.open_modal(
            ModalState::NewSession {
                repo_root,
                name_input,
                mode: "solo".to_string(),
                governance: "cooperative".to_string(),
                template_id: String::new(),
                custom_team: false,
                templates,
                driver: default_driver,
                model_input,
                role_rows: Vec::new(),
                editing_role_picker: None,
                sub_repos,
                enable_isolation: false,
                isolation_kind: "branch".to_string(),
                target_branch_input,
            },
            cx,
        );
    }

    pub fn open_add_worker_modal(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        if self.active_session_id.is_empty() {
            self.set_toast("请先创建或选择一个 Hive Session", true, cx);
            return;
        }
        let p = self.palette;
        let name_input = cx.new(|cx| TextField::new("角色名 (如 gpt / verifier)", p, cx));
        let model_input = cx.new(|cx| TextField::new("模型 (留空默认)", p, cx));
        let ext_path_input = cx.new(|cx| TextField::new("仅 external 模式需填外部路径", p, cx));
        let scope_path_input =
            cx.new(|cx| TextField::new("相对项目根的子目录（如 services/api 或 chapter-1）", p, cx));
        let peers = self.daemon.list_peers().unwrap_or_default();
        let sub_repos: Vec<String> = self
            .active_session()
            .map(|sess| {
                let mut names: Vec<String> = sess
                    .valid_sub_repos()
                    .into_iter()
                    .map(|sr| {
                        if !sr.name.trim().is_empty() {
                            sr.name.trim().to_string()
                        } else {
                            Path::new(sr.path.trim())
                                .file_name()
                                .map(|s| s.to_string_lossy().to_string())
                                .unwrap_or_else(|| sr.path.trim().to_string())
                        }
                    })
                    .filter(|n| !n.is_empty())
                    .collect();
                names.sort();
                names.dedup();
                names
            })
            .unwrap_or_default();
        let fh = name_input.read(cx).focus_handle(cx);
        window.focus(&fh, cx);
        self.open_modal(
            ModalState::AddWorker {
                name_input,
                role: "worker".to_string(),
                driver: "codex".to_string(),
                model_input,
                workspace_mode: "inherit".to_string(),
                ext_path_input,
                scope_path_input,
                lifecycle: "persistent".to_string(),
                primary_repo: String::new(),
                remote_peer: String::new(),
                peers,
                sub_repos,
            },
            cx,
        );
    }

    pub fn open_web_url_modal(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        let p = self.palette;
        let url_input = cx.new(|cx| {
            TextField::new("输入网址 (如 localhost:3000 / github.com)", p, cx)
                .with_initial_value("https://github.com")
        });
        let fh = url_input.read(cx).focus_handle(cx);
        window.focus(&fh, cx);
        cx.subscribe_in(&url_input, window, |this, _, ev: &TextFieldEvent, _, cx| match ev {
            TextFieldEvent::Submit(raw) => {
                let url = raw.trim().to_string();
                this.close_modal(cx);
                if !url.is_empty() {
                    let is_pdf = url.to_lowercase().ends_with(".pdf");
                    this.open_web_tab(url, None, is_pdf, cx);
                }
            }
            TextFieldEvent::Escape => this.close_modal(cx),
            _ => {}
        })
        .detach();
        self.open_modal(ModalState::OpenWebUrl { url_input }, cx);
    }

    fn is_any_text_input_or_terminal_focused(&self, window: &Window, cx: &Context<Self>) -> bool {
        let inputs = [
            &self.settings_search_input,
            &self.sidebar_search_input,
            &self.new_tab_search_input,
            &self.activity_search_input,
            &self.history_search_input,
            &self.file_filter_input,
            &self.commit_msg_input,
            &self.source_commit_msg_input,
            &self.post_mentions_input,
            &self.post_lock_input,
            &self.post_title_input,
            &self.post_body_input,
            &self.post_ask_input,
            &self.post_options_input,
            &self.plan_title_input,
            &self.plan_line_input,
            &self.memory_append_input,
            &self.trigger_expr_input,
            &self.trigger_prompt_input,
            &self.plan_thread_id_input,
            &self.plan_thread_name_input,
            &self.plan_thread_owner_input,
            &self.plan_thread_deps_input,
            &self.plan_thread_deliverable_input,
            &self.diff_comment_input,
            &self.find_query_input,
        ];
        if inputs
            .iter()
            .any(|f| f.read(cx).focus_handle(cx).is_focused(window))
            || self
                .repo_commit_inputs
                .values()
                .any(|f| f.read(cx).focus_handle(cx).is_focused(window))
        {
            return true;
        }
        let key = self.active_tab_key();
        if let Some(set) = self.session_tabs.get(&key) {
            for tab in &set.tabs {
                match &tab.kind {
                    TabKind::AgentCli {
                        terminal: Some(tv), ..
                    }
                    | TabKind::Shell { terminal: tv, .. } => {
                        if tv.read(cx).focus_handle(cx).is_focused(window) {
                            return true;
                        }
                    }
                    TabKind::FilePreview {
                        editor: Some(ed), ..
                    } => {
                        if ed.read(cx).focus_handle(cx).is_focused(window) {
                            return true;
                        }
                    }
                    TabKind::Web { url_input, .. } => {
                        if url_input.read(cx).focus_handle(cx).is_focused(window) {
                            return true;
                        }
                    }
                    _ => {}
                }
            }
        }
        false
    }

    fn on_global_key_down(
        &mut self,
        event: &KeyDownEvent,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let ks = &event.keystroke;
        let cmd = ks.modifiers.platform;
        let shift = ks.modifiers.shift;

        if !cmd && !ks.modifiers.control && crate::text_input::is_ime_composing_focused(window, cx) {
            return;
        }

        if (self.sidebar_drag.is_some() || self.tab_drag.is_some()) && ks.key == "escape" {
            self.sidebar_drag = None;
            self.tab_drag = None;
            cx.notify();
            cx.stop_propagation();
            return;
        }

        // Command palette keyboard navigation when open.
        if matches!(self.modal, Some(ModalState::CommandPalette { .. })) {
            let count = self.command_palette_items(cx).len();
            match ks.key.as_str() {
                "escape" => {
                    self.close_modal(cx);
                    cx.stop_propagation();
                    return;
                }
                "down" => {
                    if let Some(ModalState::CommandPalette { selected_idx, .. }) = &mut self.modal {
                        if count > 0 {
                            *selected_idx = (*selected_idx + 1) % count;
                        }
                    }
                    cx.notify();
                    cx.stop_propagation();
                    return;
                }
                "up" => {
                    if let Some(ModalState::CommandPalette { selected_idx, .. }) = &mut self.modal {
                        if count > 0 {
                            *selected_idx = if *selected_idx == 0 {
                                count - 1
                            } else {
                                *selected_idx - 1
                            };
                        }
                    }
                    cx.notify();
                    cx.stop_propagation();
                    return;
                }
                "enter" => {
                    let idx = match &self.modal {
                        Some(ModalState::CommandPalette { selected_idx, .. }) => *selected_idx,
                        _ => 0,
                    };
                    self.execute_command_palette_index(idx, window, cx);
                    cx.stop_propagation();
                    return;
                }
                _ => {}
            }
        } else if self.modal.is_some() && ks.key == "escape" {
            self.close_modal(cx);
            cx.stop_propagation();
            return;
        } else if self.modal.is_some() && ks.key == "enter" {
            enum RenameSubmit {
                Session(String, String),
                Project(String, String),
                Group(String, String),
            }
            let submit = match &self.modal {
                Some(ModalState::RenameSession {
                    session_id,
                    name_input,
                }) => Some(RenameSubmit::Session(
                    session_id.clone(),
                    name_input.read(cx).text().trim().to_string(),
                )),
                Some(ModalState::RenameProject {
                    repo_root,
                    name_input,
                }) => Some(RenameSubmit::Project(
                    repo_root.clone(),
                    name_input.read(cx).text().to_string(),
                )),
                Some(ModalState::RenameProjectGroup {
                    group_id,
                    name_input,
                }) => Some(RenameSubmit::Group(
                    group_id.clone(),
                    name_input.read(cx).text().trim().to_string(),
                )),
                _ => None,
            };
            if let Some(action) = submit {
                match action {
                    RenameSubmit::Session(sid, new_name) => {
                        if new_name.is_empty() {
                            self.set_toast("请输入会话名称", true, cx);
                        } else {
                            self.close_modal(cx);
                            self.rename_session(&sid, new_name, cx);
                        }
                    }
                    RenameSubmit::Project(root, new_name) => {
                        self.close_modal(cx);
                        self.rename_project(&root, new_name, cx);
                    }
                    RenameSubmit::Group(gid, new_name) => {
                        if new_name.is_empty() {
                            self.set_toast("请输入项目组名称", true, cx);
                        } else {
                            self.close_modal(cx);
                            self.rename_project_group(&gid, new_name, cx);
                        }
                    }
                }
                cx.stop_propagation();
                return;
            }
        } else if ks.key == "escape"
            && (self.terminal_link_popover.is_some()
                || self.new_tab_menu_open
                || self.context_menu.is_some()
                || self.resource_popover_open
                || self.ports_popover_open
                || self.quota_popover_open
                || self.hovered_attachment_card.is_some()
                || self.attachments_popover_tab.is_some())
        {
            self.terminal_link_popover = None;
            self.new_tab_menu_open = false;
            self.context_menu = None;
            self.resource_popover_open = false;
            self.ports_popover_open = false;
            self.quota_popover_open = false;
            self.hovered_attachment_card = None;
            self.attachments_popover_tab = None;
            self.focus_active_center_pane(window, cx);
            cx.notify();
            cx.stop_propagation();
            return;
        } else if self.modal.is_none()
            && !self.settings_open
            && !self.find_bar_open
            && !cmd
            && !ks.modifiers.control
            && !ks.modifiers.alt
            && ks.key == "enter"
            && !self.is_any_text_input_or_terminal_focused(window, cx)
        {
            let key = self.active_tab_key();
            let hib_tid = self
                .session_tabs
                .get(&key)
                .and_then(|s| s.active_tab())
                .map(|t| t.id)
                .filter(|tid| self.hibernated_tabs.contains(tid));
            if let Some(tid) = hib_tid {
                self.wake_hibernated_tab(tid, window, cx);
                cx.stop_propagation();
                return;
            }
            if !self.active_session_id.is_empty()
                && !self.active_member_name.is_empty()
                && !self.plan_focused
            {
                let sid = self.active_session_id.clone();
                let mname = self.active_member_name.clone();
                self.open_or_launch_member_terminal(sid, mname, window, cx);
                cx.stop_propagation();
                return;
            }
        }

        if cmd && ks.modifiers.alt && !ks.modifiers.control && ks.key == "t" {
            let drv = self.preferred_installed_driver();
            self.open_standalone_agent_tab(None, &drv, window, cx);
            cx.stop_propagation();
            return;
        }

        if cmd && !ks.modifiers.control && !ks.modifiers.alt {
            match ks.key.as_str() {
                "k" => {
                    self.open_command_palette(false, window, cx);
                    cx.stop_propagation();
                }
                "p" if !shift => {
                    self.open_command_palette(true, window, cx);
                    cx.stop_propagation();
                }
                "b" if shift => {
                    self.open_web_url_modal(window, cx);
                    cx.stop_propagation();
                }
                "b" | "l" => {
                    self.right_collapsed = !self.right_collapsed;
                    self.save_prefs();
                    cx.notify();
                    cx.stop_propagation();
                }
                "\\" => {
                    self.left_collapsed = !self.left_collapsed;
                    cx.notify();
                    cx.stop_propagation();
                }
                "w" => {
                    self.close_active_tab_in_window(window, cx);
                    cx.stop_propagation();
                }
                "s" => {
                    self.save_active_file_tab(cx);
                    cx.stop_propagation();
                }
                "t" => {
                    self.open_shell_tab(None, None, window, cx);
                    cx.stop_propagation();
                }
                "n" => {
                    let root = self.current_work_dir();
                    self.open_new_session_modal(root, window, cx);
                    cx.stop_propagation();
                }
                "o" => {
                    self.add_project_folder_dialog(cx);
                    cx.stop_propagation();
                }
                "d" => {
                    self.toggle_split_pane(cx);
                    cx.stop_propagation();
                }
                "f" => {
                    self.toggle_find_bar(window, cx);
                    cx.stop_propagation();
                }
                "," => {
                    if self.settings_open {
                        self.close_settings(cx);
                    } else {
                        self.open_settings(None, cx);
                    }
                    cx.stop_propagation();
                }
                "1" | "2" | "3" | "4" | "5" | "6" | "7" | "8" | "9" => {
                    if let Ok(n) = ks.key.parse::<usize>() {
                        if shift && n <= 5 {
                            if n == 5 {
                                self.toggle_ports_popover(cx);
                            } else {
                                let tab = match n {
                                    1 => RightInspectorTab::Explorer,
                                    2 => RightInspectorTab::SourceControl,
                                    3 => RightInspectorTab::AgentHistory,
                                    _ => RightInspectorTab::BoardPlan,
                                };
                                self.right_collapsed = false;
                                self.right_tab = tab;
                                if tab == RightInspectorTab::AgentHistory {
                                    self.refresh_agent_history_async(cx);
                                } else if tab == RightInspectorTab::SourceControl {
                                    self.refresh_git_context_now(cx);
                                }
                                self.save_prefs();
                                cx.notify();
                            }
                        } else if !shift {
                            self.activate_tab(n - 1, window, cx);
                        }
                        cx.stop_propagation();
                    }
                }
                _ => {}
            }
        }
    }

    fn on_mouse_move(
        &mut self,
        event: &MouseMoveEvent,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        if self.dragging_splitter.is_none() {
            if let Some(drag) = &mut self.tab_drag {
                match drag {
                    TabDragState::PendingPress {
                        tab_id,
                        source_is_secondary,
                        title,
                        down_pos,
                        latest_pos,
                        ..
                    } => {
                        let dx = f32::from(event.position.x) - f32::from(down_pos.x);
                        let dy = f32::from(event.position.y) - f32::from(down_pos.y);
                        if dx.hypot(dy) > 5.0 {
                            let tid = *tab_id;
                            let src_sec = *source_is_secondary;
                            let t_title = title.clone();
                            let drop_target = {
                                let hitboxes = self.tab_hitboxes.borrow();
                                compute_tab_drop_target_from_hitboxes(
                                    &hitboxes,
                                    tid,
                                    src_sec,
                                    event.position,
                                )
                            };
                            self.tab_drag = Some(TabDragState::ActiveDrag {
                                tab_id: tid,
                                source_is_secondary: src_sec,
                                title: t_title,
                                cursor_pos: event.position,
                                drop_target,
                            });
                            cx.notify();
                        } else {
                            *latest_pos = event.position;
                        }
                    }
                    TabDragState::ActiveDrag {
                        tab_id,
                        source_is_secondary,
                        cursor_pos,
                        drop_target,
                        ..
                    } => {
                        *cursor_pos = event.position;
                        let hitboxes = self.tab_hitboxes.borrow();
                        *drop_target = compute_tab_drop_target_from_hitboxes(
                            &hitboxes,
                            *tab_id,
                            *source_is_secondary,
                            event.position,
                        );
                        cx.notify();
                    }
                }
                return;
            }
            if let Some(drag) = &mut self.sidebar_drag {
                match drag {
                    SidebarDragState::PendingPress {
                        down_pos,
                        latest_pos,
                        ..
                    } => {
                        let dx = f32::from(event.position.x) - f32::from(down_pos.x);
                        let dy = f32::from(event.position.y) - f32::from(down_pos.y);
                        if dx.hypot(dy) > 18.0 {
                            self.sidebar_drag = None;
                        } else {
                            *latest_pos = event.position;
                        }
                    }
                    SidebarDragState::ActiveDrag {
                        scope,
                        item_id,
                        cursor_pos,
                        drop_target,
                        ..
                    } => {
                        *cursor_pos = event.position;
                        let hitboxes = self.sidebar_row_bounds.borrow();
                        *drop_target = compute_sidebar_drop_target_from_hitboxes(
                            &hitboxes,
                            scope,
                            item_id,
                            event.position,
                        );
                        cx.notify();
                    }
                }
                return;
            }
            let mut updated_preview = false;
            for st in self.preview_surfaces.values_mut() {
                if st.is_dragging {
                    let hit = {
                        let segs = st.segments.borrow();
                        hit_test_preview_segments(&segs, event.position)
                    };
                    if let Some(pos) = hit {
                        if st.head != Some(pos) {
                            st.head = Some(pos);
                            updated_preview = true;
                        }
                    }
                }
            }
            if updated_preview {
                cx.notify();
            }
            return;
        }
        let Some(splitter) = self.dragging_splitter else {
            return;
        };
        let win_w = f32::from(window.bounds().size.width);
        let x = f32::from(event.position.x);
        match splitter {
            DragSplitter::Left => {
                let right_reserved = if self.right_collapsed {
                    0.0
                } else {
                    self.right_width.max(crate::theme::MIN_RIGHT_INSPECTOR_WIDTH)
                };
                let max_left = (win_w
                    - APP_RAIL_WIDTH
                    - right_reserved
                    - crate::theme::MIN_CENTER_STAGE_WIDTH)
                    .max(crate::theme::MIN_LEFT_SIDEBAR_WIDTH);
                self.left_width = (x - APP_RAIL_WIDTH)
                    .clamp(crate::theme::MIN_LEFT_SIDEBAR_WIDTH, max_left);
            }
            DragSplitter::Right => {
                let left_reserved = if self.left_collapsed {
                    APP_RAIL_WIDTH
                } else {
                    APP_RAIL_WIDTH + self.left_width.max(crate::theme::MIN_LEFT_SIDEBAR_WIDTH)
                };
                let max_right = (win_w - left_reserved - crate::theme::MIN_CENTER_STAGE_WIDTH)
                    .max(crate::theme::MIN_RIGHT_INSPECTOR_WIDTH);
                self.right_width =
                    (win_w - x).clamp(crate::theme::MIN_RIGHT_INSPECTOR_WIDTH, max_right);
            }
            DragSplitter::CenterSplit => {
                let (eff_left_w, eff_right_w) = compute_effective_panel_widths(
                    win_w,
                    self.left_width,
                    self.left_collapsed,
                    self.right_width,
                    self.right_collapsed,
                );
                let left_offset = if self.left_collapsed {
                    APP_RAIL_WIDTH
                } else {
                    APP_RAIL_WIDTH + eff_left_w
                };
                let right_offset = if self.right_collapsed {
                    0.0
                } else {
                    eff_right_w
                };
                let center_w = (win_w - left_offset - right_offset)
                    .max(crate::theme::MIN_CENTER_STAGE_WIDTH);
                let min_ratio = (160.0 / center_w).clamp(0.10, 0.45);
                let ratio = ((x - left_offset) / center_w).clamp(min_ratio, 1.0 - min_ratio);
                let key = self.active_tab_key();
                if let Some(set) = self.session_tabs.get_mut(&key) {
                    set.split_ratio = ratio;
                }
            }
            DragSplitter::SourceControlWorktree => {
                if let Some(bounds) = *self.sc_split_container_bounds.borrow() {
                    let total_h = f32::from(bounds.size.height).max(240.0);
                    let min_ratio = (110.0 / total_h).clamp(0.16, 0.45);
                    let rel_y = f32::from(event.position.y) - f32::from(bounds.top());
                    self.prefs.sc_worktree_split_ratio =
                        (rel_y / total_h).clamp(min_ratio, 1.0 - min_ratio);
                }
            }
        }
        cx.notify();
    }

    fn on_mouse_up(
        &mut self,
        _event: &MouseUpEvent,
        _window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        if let Some(drag) = self.tab_drag.take() {
            if let TabDragState::ActiveDrag {
                tab_id,
                drop_target,
                ..
            } = drag
            {
                if let Some(target) = drop_target {
                    self.apply_tab_reorder(tab_id, target, cx);
                } else {
                    cx.notify();
                }
            }
            return;
        }
        if let Some(drag) = self.sidebar_drag.take() {
            match drag {
                SidebarDragState::PendingPress { click_action, .. } => {
                    self.execute_sidebar_click_action(click_action, cx);
                }
                SidebarDragState::ActiveDrag {
                    scope,
                    item_id,
                    drop_target,
                    ..
                } => {
                    if let Some((target_id, edge)) = drop_target {
                        self.apply_sidebar_reorder(&scope, &item_id, &target_id, edge, cx);
                    } else {
                        cx.notify();
                    }
                }
            }
            return;
        }
        let mut stopped_preview_drag = false;
        for st in self.preview_surfaces.values_mut() {
            if st.is_dragging {
                st.is_dragging = false;
                stopped_preview_drag = true;
            }
        }
        if self.dragging_splitter.take().is_some() {
            self.save_prefs();
            cx.notify();
        } else if stopped_preview_drag {
            cx.notify();
        }
    }
}

impl Focusable for WorkspaceApp {
    fn focus_handle(&self, _cx: &App) -> FocusHandle {
        self.focus_handle.clone()
    }
}

impl WorkspaceApp {
    fn active_focused_terminal(&self) -> Option<Entity<TerminalView>> {
        let key = self.active_tab_key();
        let set = self.session_tabs.get(&key)?;
        let extract = |idx: usize| -> Option<Entity<TerminalView>> {
            match set.tabs.get(idx).map(|t| &t.kind)? {
                TabKind::AgentCli {
                    terminal: Some(tv), ..
                }
                | TabKind::Shell { terminal: tv, .. } => Some(tv.clone()),
                _ => None,
            }
        };
        if set.focused_pane_is_secondary {
            if let Some(sec_idx) = set.resolved_split_right_index() {
                return extract(sec_idx);
            }
        }
        if let Some(pri_idx) = set.resolved_primary_index() {
            return extract(pri_idx);
        }
        set.tabs.get(set.active_index).and_then(|t| match &t.kind {
            TabKind::AgentCli {
                terminal: Some(tv), ..
            }
            | TabKind::Shell { terminal: tv, .. } => Some(tv.clone()),
            _ => None,
        })
    }

    pub fn trigger_check_for_updates(&mut self, user_initiated: bool, cx: &mut Context<Self>) {
        if self.update_busy {
            return;
        }
        if user_initiated {
            self.set_toast("正在检查 Hive 更新...", false, cx);
        }
        let current_ver = crate::updater::current_app_version().to_string();
        cx.spawn(async move |this, cx| {
            let res = cx
                .background_executor()
                .spawn(async move { crate::updater::check_for_updates(&current_ver) })
                .await;
            let _ = this.update(cx, |app, cx| match res {
                Ok(Some(upd)) => {
                    if user_initiated {
                        app.update_dismissed_tag = None;
                        app.set_toast(format!("发现新版本 Hive v{}", upd.version), false, cx);
                    }
                    app.available_update = Some(upd);
                    cx.notify();
                }
                Ok(None) => {
                    if user_initiated {
                        app.set_toast(
                            format!("当前已是最新版本 (v{})", crate::updater::current_app_version()),
                            false,
                            cx,
                        );
                    }
                }
                Err(err) => {
                    if user_initiated {
                        app.set_toast(format!("检查更新失败: {err}"), true, cx);
                    }
                }
            });
        })
        .detach();
    }

    pub fn apply_available_update(&mut self, cx: &mut Context<Self>) {
        if self.update_busy {
            return;
        }
        let Some(upd) = self.available_update.clone() else {
            return;
        };
        if upd.asset_url.is_none() {
            open_external_url(&upd.release_url);
            return;
        }
        let Some(target_app) = crate::updater::current_app_bundle_path() else {
            open_external_url(&upd.release_url);
            self.set_toast("当前非 .app 启动模式，已打开版本发布页", false, cx);
            return;
        };
        self.update_busy = true;
        self.set_toast(
            format!("正在后台下载并校验 Hive v{}（终端会话不会中断）...", upd.version),
            false,
            cx,
        );
        let hive_home = self.daemon.hive_home().to_path_buf();
        cx.spawn(async move |this, cx| {
            let stage_res = cx
                .background_executor()
                .spawn(async move { crate::updater::stage_macos_update(&hive_home, &upd) })
                .await;
            let _ = this.update(cx, |app, cx| match stage_res {
                Ok(staged_app) => {
                    app.reconcile_live_agent_tab_identities(cx);
                    app.persist_live_tab_snapshots(cx);
                    app.save_prefs();
                    match crate::updater::spawn_atomic_swap_and_relaunch(&staged_app, &target_app) {
                        Ok(()) => {
                            // Never kill hive-pty-host or hived: terminals & agent chats stay live!
                            app.webview_host.borrow_mut().destroy();
                            cx.quit();
                        }
                        Err(err) => {
                            app.update_busy = false;
                            app.set_toast(format!("启动热更新替换器失败: {err}"), true, cx);
                            cx.notify();
                        }
                    }
                }
                Err(err) => {
                    app.update_busy = false;
                    app.set_toast(format!("更新包校验失败: {err}"), true, cx);
                    cx.notify();
                }
            });
        })
        .detach();
    }

    fn render_update_card(
        &self,
        bottom_offset: f32,
        cx: &mut Context<Self>,
    ) -> Option<gpui::Stateful<gpui::Div>> {
        let upd = self.available_update.as_ref()?;
        if self.update_dismissed_tag.as_deref() == Some(upd.tag.as_str()) {
            return None;
        }
        let p = self.palette;
        let version = upd.version.clone();
        let tag = upd.tag.clone();
        let release_url = upd.release_url.clone();
        let busy = self.update_busy;

        Some(
            div()
                .id("lossless-update-card")
                .absolute()
                .right(px(14.0))
                .bottom(px(bottom_offset))
                .w(px(300.0))
                .p_3()
                .rounded(px(10.0))
                .bg(p.bg_elevated)
                .border_1()
                .border_color(p.border_strong)
                .shadow_lg()
                .occlude()
                .flex()
                .flex_col()
                .gap_2()
                .child(
                    div()
                        .text_size(crate::theme::ui_px(11.0))
                        .text_color(p.text_muted)
                        .child("更新期间，你的终端会话和智能体聊天不会中断。"),
                )
                .child(
                    div()
                        .flex()
                        .items_center()
                        .justify_between()
                        .gap_2()
                        .child(
                            div()
                                .flex()
                                .flex_col()
                                .gap(px(2.0))
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(12.5))
                                        .font_weight(gpui::FontWeight::SEMIBOLD)
                                        .text_color(p.text_primary)
                                        .child("可用更新"),
                                )
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(11.5))
                                        .text_color(p.text_secondary)
                                        .child(format!("Hive v{version} 已准备就绪")),
                                ),
                        )
                        .child(
                            div()
                                .id("update-card-dismiss")
                                .px_1p5()
                                .py(px(2.0))
                                .rounded(px(4.0))
                                .cursor(CursorStyle::PointingHand)
                                .text_size(crate::theme::ui_px(11.0))
                                .text_color(p.text_muted)
                                .hover(move |s| s.bg(p.bg_hover).text_color(p.text_primary))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(move |app, _, _, cx| {
                                        app.update_dismissed_tag = Some(tag.clone());
                                        cx.notify();
                                        cx.stop_propagation();
                                    }),
                                )
                                .child("稍后"),
                        ),
                )
                .child(
                    div()
                        .flex()
                        .items_center()
                        .justify_between()
                        .gap_2()
                        .child(
                            div()
                                .id("update-card-notes")
                                .cursor(CursorStyle::PointingHand)
                                .text_size(crate::theme::ui_px(11.5))
                                .text_color(p.accent)
                                .hover(move |s| s.underline())
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(move |_, _, _, cx| {
                                        open_external_url(&release_url);
                                        cx.stop_propagation();
                                    }),
                                )
                                .child("发行说明"),
                        )
                        .child(
                            div()
                                .id("update-card-apply")
                                .h(crate::theme::ui_button_h())
                                .px_4()
                                .rounded(px(6.0))
                                .flex()
                                .items_center()
                                .justify_center()
                                .cursor(CursorStyle::PointingHand)
                                .bg(if busy { p.bg_active } else { p.accent })
                                .text_color(if busy { p.text_muted } else { p.bg_canvas })
                                .text_size(crate::theme::ui_px(12.0))
                                .font_weight(gpui::FontWeight::SEMIBOLD)
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(move |app, _, _, cx| {
                                        if !busy {
                                            app.apply_available_update(cx);
                                        }
                                        cx.stop_propagation();
                                    }),
                                )
                                .child(if busy { "更新中..." } else { "更新" }),
                        ),
                ),
        )
    }
}

impl Render for WorkspaceApp {
    fn render(&mut self, window: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let now_window_active = window.is_window_active();
        let became_active = now_window_active && !self.window_is_active;
        let lost_active = !now_window_active && self.window_is_active;
        self.window_is_active = now_window_active;
        if became_active && !self.settings_open {
            self.mark_visible_active_tabs_read();
            self.notify_visible_terminals_window_active(true, cx);
        } else if lost_active {
            self.notify_visible_terminals_window_active(false, cx);
        }
        while let Some(route) = take_pending_notification_click() {
            self.handle_notification_click(route, window, cx);
        }
        if let Some((sid, mname)) = self.pending_auto_launch.take() {
            self.open_or_launch_member_terminal(sid, mname, window, cx);
        }
        if self.pending_focus_active_pane {
            self.pending_focus_active_pane = false;
            self.focus_active_center_pane(window, cx);
        }
        let p = self.palette;
        self.tab_hitboxes.borrow_mut().clear();

        // Immediately enforce on-demand wry Child WebView visibility invariants:
        // - If no web/PDF tab exists across all sessions -> 0 resident WebViews (destroy)
        // - If switching away from web/PDF tab OR any modal / Quick Commands popover is open -> set_visible(false)!
        let has_any_web = self.has_any_web_tabs();
        let active_web_url = self.active_web_tab_url();
        let overlay_active = self.modal.is_some()
            || self.quick_commands_open
            || self.settings_open
            || self.new_tab_menu_open
            || self.project_add_menu_open
            || self.project_group_add_menu_id.is_some()
            || self.context_menu.is_some()
            || self.terminal_link_popover.is_some()
            || self.attachments_popover_tab.is_some()
            || self.hovered_attachment_card.is_some()
            || self.find_bar_open
            || self.quota_popover_open
            || self.resource_popover_open
            || self.ports_popover_open
            || self.history_filter_dropdown_open;
        if !has_any_web {
            self.webview_host.borrow_mut().destroy();
        } else if overlay_active || active_web_url.is_none() {
            self.webview_host.borrow_mut().hide();
        }
        if !self.webview_host.borrow().is_visible() {
            restore_gpui_first_responder(window);
        }

        let show_statusbar = self.prefs.show_statusbar;
        let win_w = f32::from(window.bounds().size.width);
        let (eff_left_w, eff_right_w) = compute_effective_panel_widths(
            win_w,
            self.left_width,
            self.left_collapsed,
            self.right_width,
            self.right_collapsed,
        );
        let main_workspace_row: gpui::AnyElement = if self.settings_open {
            self.render_settings_view(window, cx).into_any_element()
        } else {
            let left_col_total_w = APP_RAIL_WIDTH + eff_left_w;
            div()
                .relative()
                .flex()
                .flex_1()
                .min_h_0()
                .w_full()
                .overflow_hidden()
                // Left Column: expanded shows full header + app_rail + left_sidebar;
                // collapsed keeps the leftmost 38px app_rail permanently visible below the 36px traffic-light cap.
                .child(if self.left_collapsed {
                    div()
                        .flex()
                        .flex_col()
                        .w(px(APP_RAIL_WIDTH))
                        .min_w(px(APP_RAIL_WIDTH))
                        .h_full()
                        .min_h_0()
                        .bg(p.bg_shell)
                        .overflow_hidden()
                        .child(
                            div()
                                .id("tb-left-rail-cap")
                                .w(px(APP_RAIL_WIDTH))
                                .h(px(TITLEBAR_HEIGHT))
                                .min_h(px(TITLEBAR_HEIGHT))
                                .bg(p.bg_shell)
                                .border_b_1()
                                .border_color(p.border_panel)
                                .window_control_area(gpui::WindowControlArea::Drag)
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|_, ev: &gpui::MouseDownEvent, window, _| {
                                        if ev.click_count == 2 {
                                            window.zoom_window();
                                        } else {
                                            window.start_window_move();
                                        }
                                    }),
                                ),
                        )
                        .child(
                            div()
                                .flex_1()
                                .min_h_0()
                                .w_full()
                                .overflow_hidden()
                                .child(self.render_app_rail(window, cx)),
                        )
                        .into_any_element()
                } else {
                    div()
                        .flex()
                        .flex_col()
                        .w(px(left_col_total_w))
                        .min_w(px(APP_RAIL_WIDTH + crate::theme::MIN_LEFT_SIDEBAR_WIDTH))
                        .h_full()
                        .min_h_0()
                        .bg(p.bg_shell)
                        .border_r_1()
                        .border_color(if self.dragging_splitter == Some(DragSplitter::Left) {
                            p.accent
                        } else {
                            p.border_panel
                        })
                        .overflow_hidden()
                        .child(self.render_left_column_header(window, cx))
                        .child(
                            div()
                                .flex()
                                .flex_1()
                                .min_h_0()
                                .w_full()
                                .overflow_hidden()
                                .child(self.render_app_rail(window, cx))
                                .child(self.render_left_sidebar(window, cx)),
                        )
                        .into_any_element()
                })
                // Center Column (starts at y = 0: single pane OR two full-height split pane columns
                // with independent 36px tab headers reaching y = 0!)
                .child(self.render_center_workspace_panes(window, cx))
                // Right Column (starts at y = 0: full-height 1px border on left + 36px inspector header + right inspector)
                .when(!self.right_collapsed, |this| {
                    this.child(
                        div()
                            .flex()
                            .flex_col()
                            .w(px(eff_right_w))
                            .min_w(px(crate::theme::MIN_RIGHT_INSPECTOR_WIDTH))
                            .h_full()
                            .min_h_0()
                            .bg(p.bg_shell)
                            .border_l_1()
                            .border_color(if self.dragging_splitter == Some(DragSplitter::Right) {
                                p.accent
                            } else {
                                p.border_panel
                            })
                            .overflow_hidden()
                            .child(self.render_right_column_header(window, cx))
                            .child(self.render_right_inspector(window, cx)),
                    )
                })
                // Zero-layout-width overlay drag hitboxes (6px wide, centered on the 1px borders)
                .when(!self.left_collapsed, |this| {
                    this.child(
                        div()
                            .id("left-splitter")
                            .absolute()
                            .top_0()
                            .bottom_0()
                            .left(px(left_col_total_w - 3.0))
                            .w(px(6.0))
                            .cursor(CursorStyle::ResizeLeftRight)
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.dragging_splitter = Some(DragSplitter::Left);
                                    cx.notify();
                                    cx.stop_propagation();
                                }),
                            ),
                    )
                })
                .when(!self.right_collapsed, |this| {
                    this.child(
                        div()
                            .id("right-splitter")
                            .absolute()
                            .top_0()
                            .bottom_0()
                            .right(px(eff_right_w - 3.0))
                            .w(px(6.0))
                            .cursor(CursorStyle::ResizeLeftRight)
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.dragging_splitter = Some(DragSplitter::Right);
                                    cx.notify();
                                    cx.stop_propagation();
                                }),
                            ),
                    )
                })
                .into_any_element()
        };

        let mut root = div()
            .relative()
            .flex()
            .flex_col()
            .size_full()
            .bg(p.bg_canvas)
            .text_color(p.text_primary)
            .font_family(SharedString::from(".SystemUIFont"))
            .text_size(crate::theme::ui_px(12.5))
            .track_focus(&self.focus_handle)
            .on_action(cx.listener(|app, _: &crate::QuitCompletely, _, cx| {
                app.request_quit_completely(cx);
                cx.stop_propagation();
            }))
            .on_action(cx.listener(|app, _: &crate::EditPaste, window, cx| {
                if let Some(tv) = app.active_focused_terminal() {
                    let fh = tv.read(cx).focus_handle(cx);
                    window.focus(&fh, cx);
                    tv.update(cx, |v, cx| v.paste_from_clipboard(cx));
                }
            }))
            .on_action(cx.listener(|app, _: &crate::EditCopy, window, cx| {
                if let Some(surface) = app.active_focused_preview_surface() {
                    if app.copy_preview_selection(surface, false, cx) {
                        return;
                    }
                }
                if let Some(tv) = app.active_focused_terminal() {
                    let fh = tv.read(cx).focus_handle(cx);
                    window.focus(&fh, cx);
                    tv.update(cx, |v, cx| v.copy_selection_to_clipboard(cx));
                }
            }))
            .on_action(cx.listener(|app, _: &crate::EditSelectAll, _window, cx| {
                if let Some(surface) = app.active_focused_preview_surface() {
                    app.select_all_preview(surface, cx);
                }
            }))
            .on_key_down(cx.listener(Self::on_global_key_down))
            .on_mouse_down(
                MouseButton::Left,
                cx.listener(|app, ev: &gpui::MouseDownEvent, window, _| {
                    // Any click on GPUI canvas outside a visible WKWebView restores AppKit
                    // firstResponder to GPUIView so terminals/editors/inputs never lose keystrokes.
                    let web_visible = app.webview_host.borrow().is_visible();
                    let in_web = web_visible
                        && app
                            .last_web_bounds
                            .borrow()
                            .is_some_and(|b| b.contains(&ev.position));
                    if !in_web {
                        app.webview_host.borrow().yield_focus_to_parent();
                        restore_gpui_first_responder(window);
                    }
                }),
            )
            .on_mouse_move(cx.listener(Self::on_mouse_move))
            .on_mouse_up(MouseButton::Left, cx.listener(Self::on_mouse_up))
            .child(main_workspace_row)
            .when(show_statusbar, |this| {
                this.child(self.render_statusbar(window, cx))
            });

        if self.resource_popover_open {
            root = root.child(self.render_resource_popover(cx));
        }
        if self.ports_popover_open {
            root = root.child(self.render_ports_popover(cx));
        }
        if self.quota_popover_open {
            root = root.child(self.render_quota_popover(cx));
        }

        // Toast feedback pill
        if let Some((msg, is_err)) = &self.toast {
            let toast_bottom = if show_statusbar {
                STATUSBAR_HEIGHT + 10.0
            } else {
                14.0
            };
            root = root.child(
                div()
                    .absolute()
                    .bottom(px(toast_bottom))
                    .left(px(APP_RAIL_WIDTH + 12.0))
                    .px_3()
                    .py_1p5()
                    .rounded(px(8.0))
                    .bg(if *is_err { p.danger_bg } else { p.bg_elevated })
                    .border_1()
                    .border_color(if *is_err { p.danger } else { p.border_strong })
                    .text_color(if *is_err { p.danger } else { p.text_primary })
                    .text_size(crate::theme::ui_px(12.0))
                    .shadow_md()
                    .child(msg.clone()),
            );
        }

        // Lossless in-app update banner (bottom-right above status bar)
        let update_bottom = if show_statusbar {
            STATUSBAR_HEIGHT + 12.0
        } else {
            14.0
        };
        if let Some(card) = self.render_update_card(update_bottom, cx) {
            root = root.child(card);
        }

        // Floating drag capsule when long-press reordering a sidebar item
        if let Some(SidebarDragState::ActiveDrag {
            scope,
            label,
            cursor_pos,
            drop_target,
            ..
        }) = &self.sidebar_drag
        {
            let scope_tag = match scope {
                SidebarReorderScope::ProjectGroups => "项目组排序",
                SidebarReorderScope::ProjectsInGroup { .. } => "组内项目排序",
                SidebarReorderScope::UngroupedProjects => "项目排序",
                SidebarReorderScope::SessionsInProject { .. } => "会话排序",
            };
            let drag_left = (f32::from(cursor_pos.x) + 14.0).min((win_w - 220.0).max(8.0));
            let drag_top = (f32::from(cursor_pos.y) + 10.0).max(8.0);
            root = root.child(
                div()
                    .absolute()
                    .left(px(drag_left))
                    .top(px(drag_top))
                    .max_w(px(210.0))
                    .px_2p5()
                    .py_1()
                    .rounded(px(6.0))
                    .bg(p.bg_elevated)
                    .border_1()
                    .border_color(if drop_target.is_some() {
                        p.accent
                    } else {
                        p.border_strong
                    })
                    .shadow_lg()
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(11.5))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(p.text_primary)
                            .truncate()
                            .child(label.clone()),
                    )
                    .child(
                        div()
                            .flex_shrink_0()
                            .px_1()
                            .rounded(px(3.0))
                            .bg(if drop_target.is_some() {
                                p.accent_bg
                            } else {
                                p.bg_shell_input
                            })
                            .text_size(crate::theme::ui_px(9.5))
                            .text_color(if drop_target.is_some() {
                                p.accent
                            } else {
                                p.text_muted
                            })
                            .child(scope_tag),
                    ),
            );
        }

        // Floating drag capsule when dragging a center pane tab to reorder
        if let Some(TabDragState::ActiveDrag {
            source_is_secondary,
            title,
            cursor_pos,
            drop_target,
            ..
        }) = &self.tab_drag
        {
            let tag_text = match drop_target {
                Some(t) if t.target_is_secondary != *source_is_secondary => "移至另一分屏",
                _ => "标签页排序",
            };
            let drag_left = (f32::from(cursor_pos.x) + 12.0).min((win_w - 220.0).max(8.0));
            let drag_top = (f32::from(cursor_pos.y) + 12.0).max(8.0);
            root = root.child(
                div()
                    .absolute()
                    .left(px(drag_left))
                    .top(px(drag_top))
                    .max_w(px(210.0))
                    .px_2p5()
                    .py_1()
                    .rounded(px(6.0))
                    .bg(p.bg_elevated)
                    .border_1()
                    .border_color(if drop_target.is_some() {
                        p.accent
                    } else {
                        p.border_strong
                    })
                    .shadow_lg()
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(11.5))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(p.text_primary)
                            .truncate()
                            .child(title.clone()),
                    )
                    .child(
                        div()
                            .flex_shrink_0()
                            .px_1()
                            .rounded(px(3.0))
                            .bg(if drop_target.is_some() {
                                p.accent_bg
                            } else {
                                p.bg_shell_input
                            })
                            .text_size(crate::theme::ui_px(9.5))
                            .text_color(if drop_target.is_some() {
                                p.accent
                            } else {
                                p.text_muted
                            })
                            .child(tag_text),
                    ),
            );
        }

        // Top-level modal overlay (Cmd+K command palette, dialogs, theme picker)
        if self.modal.is_some() {
            root = root.child(self.render_modal_overlay(window, cx));
        }

        root
    }
}

pub fn classify_board_post_category(post_type: &str) -> ActivityCategory {
    match post_type.trim().to_ascii_uppercase().as_str() {
        "BLOCKER" | "HUMAN_GATE" | "SYSTEM_ALERT" | "ERROR" => ActivityCategory::NeedsAttention,
        "DONE" | "TASK_DONE" | "SUMMARY" | "REPORT" | "RESULT" | "VERDICT" | "REVIEW_PASS" => {
            ActivityCategory::SessionCompleted
        }
        _ => ActivityCategory::BoardDynamic,
    }
}

#[cfg(target_os = "macos")]
static QUIT_CONFIRM_IN_FLIGHT: AtomicBool = AtomicBool::new(false);

/// Fallback confirmation path when the user triggers "完全退出…" from the macOS menu bar
/// after closing all visible workspace windows.
pub fn request_quit_completely_headless(hive_home: PathBuf, cx: &mut App) {
    #[cfg(target_os = "macos")]
    {
        if QUIT_CONFIRM_IN_FLIGHT.swap(true, Ordering::AcqRel) {
            return;
        }
        let prompt_task = cx.foreground_executor().spawn(async move {
            let confirmed = confirm_quit_completely_native_macos();
            QUIT_CONFIRM_IN_FLIGHT.store(false, Ordering::Release);
            confirmed
        });
        cx.spawn(async move |cx| {
            if prompt_task.await {
                crate::terminal::pty_host::kill_all_hosted_ptys(&hive_home);
                let mut prefs = DesktopPrefs::load(&hive_home);
                prefs.session_tabs.clear();
                prefs.save(&hive_home);
                let _ = std::fs::remove_dir_all(hive_home.join("tab-snapshots"));
                let _ = cx.update(|cx| cx.quit());
            }
        })
        .detach();
    }
    #[cfg(not(target_os = "macos"))]
    {
        let _ = hive_home;
        cx.quit();
    }
}

#[cfg(target_os = "macos")]
fn confirm_quit_completely_native_macos() -> bool {
    use std::ffi::{c_char, c_void};
    unsafe extern "C" {
        fn objc_getClass(name: *const c_char) -> *mut c_void;
        fn sel_registerName(name: *const c_char) -> *mut c_void;
        fn objc_msgSend();
        fn objc_autoreleasePoolPush() -> *mut c_void;
        fn objc_autoreleasePoolPop(pool: *mut c_void);
    }

    unsafe {
        let pool = objc_autoreleasePoolPush();
        let msg0: extern "C" fn(*mut c_void, *mut c_void) -> *mut c_void =
            std::mem::transmute(objc_msgSend as *const ());
        let msg_void0: extern "C" fn(*mut c_void, *mut c_void) =
            std::mem::transmute(objc_msgSend as *const ());
        let msg_void1: extern "C" fn(*mut c_void, *mut c_void, *mut c_void) =
            std::mem::transmute(objc_msgSend as *const ());
        let msg_void_usize: extern "C" fn(*mut c_void, *mut c_void, usize) =
            std::mem::transmute(objc_msgSend as *const ());
        let msg_void_bool: extern "C" fn(*mut c_void, *mut c_void, i8) =
            std::mem::transmute(objc_msgSend as *const ());
        let msg_bool_sel: extern "C" fn(*mut c_void, *mut c_void, *mut c_void) -> i8 =
            std::mem::transmute(objc_msgSend as *const ());
        let msg_obj1: extern "C" fn(*mut c_void, *mut c_void, *mut c_void) -> *mut c_void =
            std::mem::transmute(objc_msgSend as *const ());
        let msg_cstr: extern "C" fn(*mut c_void, *mut c_void, *const c_char) -> *mut c_void =
            std::mem::transmute(objc_msgSend as *const ());
        let msg_isize0: extern "C" fn(*mut c_void, *mut c_void) -> isize =
            std::mem::transmute(objc_msgSend as *const ());

        let alert_cls = objc_getClass(c"NSAlert".as_ptr());
        let ns_str_cls = objc_getClass(c"NSString".as_ptr());
        let ns_img_cls = objc_getClass(c"NSImage".as_ptr());
        let ns_app_cls = objc_getClass(c"NSApplication".as_ptr());
        let mut confirmed = false;

        if !alert_cls.is_null() && !ns_str_cls.is_null() {
            let allocd = msg0(alert_cls, sel_registerName(c"alloc".as_ptr()));
            let alert = msg0(allocd, sel_registerName(c"init".as_ptr()));
            if !alert.is_null() {
                let sel_utf8 = sel_registerName(c"stringWithUTF8String:".as_ptr());
                let mk_str = |s: &str| {
                    let c = sanitize_notif_cstr(s);
                    msg_cstr(ns_str_cls, sel_utf8, c.as_ptr())
                };

                // NSAlertStyleWarning = 0; set explicit NSCaution yellow warning triangle icon
                msg_void_usize(alert, sel_registerName(c"setAlertStyle:".as_ptr()), 0);
                if !ns_img_cls.is_null() {
                    let caution_name = mk_str("NSCaution");
                    let caution_img = msg_obj1(
                        ns_img_cls,
                        sel_registerName(c"imageNamed:".as_ptr()),
                        caution_name,
                    );
                    if !caution_img.is_null() {
                        msg_void1(alert, sel_registerName(c"setIcon:".as_ptr()), caution_img);
                    }
                }

                let title_ns = mk_str("停止所有终端会话并退出 Hive?");
                let body_ns = mk_str(
                    "Hive 会关闭所有终端标签页并停止其会话（包括在终端中运行的智能体），然后退出。普通退出会保留这些会话，以便 Hive 下次启动时重新连接。远程主机上的终端会话可能会在远程继续运行。未保存的终端工作将丢失，关闭的标签页在下次启动时不会恢复。\n此操作不可撤销",
                );
                msg_void1(alert, sel_registerName(c"setMessageText:".as_ptr()), title_ns);
                msg_void1(
                    alert,
                    sel_registerName(c"setInformativeText:".as_ptr()),
                    body_ns,
                );

                // First button -> right side (NSAlertFirstButtonReturn = 1000)
                let stop_btn_title = mk_str("停止并退出");
                let stop_btn = msg_obj1(
                    alert,
                    sel_registerName(c"addButtonWithTitle:".as_ptr()),
                    stop_btn_title,
                );
                if !stop_btn.is_null() {
                    // Mark destructive (when supported) & clear default Return key so accidental Enter won't quit
                    let sel_destructive = sel_registerName(c"setHasDestructiveAction:".as_ptr());
                    let sel_responds = sel_registerName(c"respondsToSelector:".as_ptr());
                    if msg_bool_sel(stop_btn, sel_responds, sel_destructive) != 0 {
                        msg_void_bool(stop_btn, sel_destructive, 1);
                    }
                    let empty_key = mk_str("");
                    msg_void1(
                        stop_btn,
                        sel_registerName(c"setKeyEquivalent:".as_ptr()),
                        empty_key,
                    );
                }

                // Second button -> left side (NSAlertSecondButtonReturn = 1001, Escape cancels)
                let cancel_btn_title = mk_str("取消");
                let cancel_btn = msg_obj1(
                    alert,
                    sel_registerName(c"addButtonWithTitle:".as_ptr()),
                    cancel_btn_title,
                );
                if !cancel_btn.is_null() {
                    let esc_key = mk_str("\x1b");
                    msg_void1(
                        cancel_btn,
                        sel_registerName(c"setKeyEquivalent:".as_ptr()),
                        esc_key,
                    );
                }

                if !ns_app_cls.is_null() {
                    let shared_app = msg0(ns_app_cls, sel_registerName(c"sharedApplication".as_ptr()));
                    if !shared_app.is_null() {
                        msg_void_bool(
                            shared_app,
                            sel_registerName(c"activateIgnoringOtherApps:".as_ptr()),
                            1,
                        );
                    }
                }

                let resp = msg_isize0(alert, sel_registerName(c"runModal".as_ptr()));
                confirmed = resp == 1000;
                msg_void0(alert, sel_registerName(c"release".as_ptr()));
            }
        }
        objc_autoreleasePoolPop(pool);
        confirmed
    }
}

/// Strips interior NUL bytes so strings passed to Objective-C C APIs never panic.
pub fn sanitize_notif_cstr(s: &str) -> std::ffi::CString {
    let cleaned: String = s.chars().filter(|&c| c != '\0').collect();
    std::ffi::CString::new(cleaned).unwrap_or_else(|_| std::ffi::CString::new("").unwrap())
}

/// Routing payload embedded into macOS system notifications so clicking a banner or
/// Notification Center item activates `Hive.app` and jumps directly to the originating
/// Hive Session and agent tab (even across app restarts).
#[derive(Debug, Clone, PartialEq, Eq, serde::Serialize, serde::Deserialize, Default)]
pub struct NotificationRoute {
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub session_id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub tab_id: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub member_name: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub tab_title: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub project_root: Option<String>,
    #[serde(default)]
    pub open_board: bool,
}

const NOTIF_ROUTE_PREFIX: &str = "hive-route:";

pub(crate) fn encode_notification_route(route: &NotificationRoute) -> String {
    match serde_json::to_string(route) {
        Ok(json) => format!("{NOTIF_ROUTE_PREFIX}{json}"),
        Err(_) => String::new(),
    }
}

pub(crate) fn decode_notification_route(raw: &str) -> Option<NotificationRoute> {
    let json = raw.trim().strip_prefix(NOTIF_ROUTE_PREFIX)?;
    serde_json::from_str(json).ok()
}

pub(crate) fn resolve_notification_tab_index(
    set: &SessionTabSet,
    route: &NotificationRoute,
) -> Option<usize> {
    if let Some(tid) = route.tab_id {
        if let Some(pos) = set.tabs.iter().position(|t| t.id == tid) {
            return Some(pos);
        }
    }
    if let Some(member) = route.member_name.as_deref().map(str::trim) {
        if !member.is_empty() {
            if let Some(pos) = set.tabs.iter().position(|t| {
                matches!(&t.kind, TabKind::AgentCli { member_name: m, .. } if m == member)
            }) {
                return Some(pos);
            }
        }
    }
    if let Some(title) = route.tab_title.as_deref().map(str::trim) {
        if !title.is_empty() {
            if let Some(pos) = set.tabs.iter().position(|t| t.title.trim() == title) {
                return Some(pos);
            }
        }
    }
    None
}

static PENDING_NOTIFICATION_CLICKS: std::sync::LazyLock<
    std::sync::Mutex<std::collections::VecDeque<NotificationRoute>>,
> = std::sync::LazyLock::new(|| std::sync::Mutex::new(std::collections::VecDeque::new()));

pub(crate) fn push_pending_notification_click(route: NotificationRoute) {
    if let Ok(mut q) = PENDING_NOTIFICATION_CLICKS.lock() {
        if q.len() >= 16 {
            q.pop_front();
        }
        q.push_back(route);
    }
}

pub(crate) fn has_pending_notification_clicks() -> bool {
    PENDING_NOTIFICATION_CLICKS
        .lock()
        .map(|q| !q.is_empty())
        .unwrap_or(false)
}

pub(crate) fn take_pending_notification_click() -> Option<NotificationRoute> {
    PENDING_NOTIFICATION_CLICKS
        .lock()
        .ok()
        .and_then(|mut q| q.pop_front())
}

#[cfg(target_os = "macos")]
mod macos_native_notif {
    use super::{
        NotificationRoute, decode_notification_route, encode_notification_route,
        push_pending_notification_click,
    };
    use block2::{DynBlock, RcBlock};
    use objc2::rc::Retained;
    use objc2::runtime::{AnyClass, AnyObject, Bool, NSObject, NSObjectProtocol, ProtocolObject};
    use objc2::{AnyThread, define_class, msg_send};
    use objc2_foundation::{NSBundle, NSError, NSString};
    use objc2_user_notifications::{
        UNAuthorizationOptions, UNAuthorizationStatus, UNMutableNotificationContent,
        UNNotification, UNNotificationPresentationOptions, UNNotificationRequest,
        UNNotificationResponse, UNNotificationSettings, UNNotificationSound,
        UNUserNotificationCenter, UNUserNotificationCenterDelegate,
    };
    use std::collections::HashMap;
    use std::ffi::c_void;
    use std::ptr::NonNull;
    use std::sync::{LazyLock, Mutex, Once};
    use std::sync::atomic::{AtomicBool, AtomicPtr, AtomicU64, Ordering};

    unsafe extern "C" {
        static _dispatch_main_q: c_void;
        fn dispatch_async_f(
            queue: *const c_void,
            context: *mut c_void,
            work: unsafe extern "C" fn(*mut c_void),
        );
        fn objc_autoreleasePoolPush() -> *mut c_void;
        fn objc_autoreleasePoolPop(pool: *mut c_void);
    }

    #[derive(Clone)]
    struct NotifPayload {
        title: String,
        subtitle: String,
        body: String,
        play_sound: bool,
        route: Option<NotificationRoute>,
    }

    static DELEGATE_ONCE: Once = Once::new();
    static DELEGATE_PTR: AtomicPtr<HiveUserNotificationDelegate> =
        AtomicPtr::new(std::ptr::null_mut());
    static AUTH_REQUESTED: AtomicBool = AtomicBool::new(false);
    static NOTIF_SEQ: AtomicU64 = AtomicU64::new(1);
    static ROUTE_BY_IDENT: LazyLock<Mutex<HashMap<String, NotificationRoute>>> =
        LazyLock::new(|| Mutex::new(HashMap::new()));

    unsafe extern "C" fn activate_app_on_main(_ctx: *mut c_void) {
        unsafe {
            let pool = objc_autoreleasePoolPush();
            if let Some(running_cls) = AnyClass::get(c"NSRunningApplication") {
                let current: *mut AnyObject = msg_send![running_cls, currentApplication];
                if !current.is_null() {
                    // NSApplicationActivateAllWindows (1 << 0) | NSApplicationActivateIgnoringOtherApps (1 << 1)
                    let _: Bool = msg_send![current, activateWithOptions: 3usize];
                }
            }
            if let Some(app_cls) = AnyClass::get(c"NSApplication") {
                let shared: *mut AnyObject = msg_send![app_cls, sharedApplication];
                if !shared.is_null() {
                    let nil: *mut AnyObject = std::ptr::null_mut();
                    let _: () = msg_send![shared, unhide: nil];
                    let _: () = msg_send![shared, activateIgnoringOtherApps: Bool::YES];
                    let windows: *mut AnyObject = msg_send![shared, windows];
                    if !windows.is_null() {
                        let count: usize = msg_send![windows, count];
                        for i in 0..count {
                            let win: *mut AnyObject = msg_send![windows, objectAtIndex: i];
                            if win.is_null() {
                                continue;
                            }
                            let can_main: Bool = msg_send![win, canBecomeMainWindow];
                            if !can_main.as_bool() {
                                continue;
                            }
                            let is_mini: Bool = msg_send![win, isMiniaturized];
                            if is_mini.as_bool() {
                                let _: () = msg_send![win, deminiaturize: nil];
                            }
                            let _: () = msg_send![win, orderFrontRegardless];
                            let _: () = msg_send![win, makeKeyAndOrderFront: nil];
                        }
                    }
                }
            }
            objc_autoreleasePoolPop(pool);
        }
    }

    define_class!(
        #[unsafe(super(NSObject))]
        #[ivars = ()]
        struct HiveUserNotificationDelegate;

        unsafe impl NSObjectProtocol for HiveUserNotificationDelegate {}

        unsafe impl UNUserNotificationCenterDelegate for HiveUserNotificationDelegate {
            #[unsafe(method(userNotificationCenter:willPresentNotification:withCompletionHandler:))]
            fn will_present(
                &self,
                _center: &UNUserNotificationCenter,
                _notification: &UNNotification,
                completion_handler: &DynBlock<dyn Fn(UNNotificationPresentationOptions)>,
            ) {
                // Always display native banner + Notification Center list + sound even while
                // Hive.app is the active foreground window.
                let opts = UNNotificationPresentationOptions::Banner
                    | UNNotificationPresentationOptions::List
                    | UNNotificationPresentationOptions::Sound;
                completion_handler.call((opts,));
            }

            #[unsafe(method(userNotificationCenter:didReceiveNotificationResponse:withCompletionHandler:))]
            fn did_receive_response(
                &self,
                _center: &UNUserNotificationCenter,
                response: &UNNotificationResponse,
                completion_handler: &DynBlock<dyn Fn()>,
            ) {
                let req = response.notification().request();
                let ident = req.identifier().to_string();
                let thread_id = req.content().threadIdentifier().to_string();
                let route = ROUTE_BY_IDENT
                    .lock()
                    .ok()
                    .and_then(|mut map| map.remove(&ident))
                    .or_else(|| decode_notification_route(&thread_id))
                    .unwrap_or_default();
                push_pending_notification_click(route);

                unsafe {
                    dispatch_async_f(
                        &raw const _dispatch_main_q as *const c_void,
                        std::ptr::null_mut(),
                        activate_app_on_main,
                    );
                }
                completion_handler.call(());
            }
        }
    );

    impl HiveUserNotificationDelegate {
        fn new() -> Retained<Self> {
            let this = Self::alloc().set_ivars(());
            unsafe { msg_send![super(this), init] }
        }
    }

    /// Guard: `UNUserNotificationCenter::currentNotificationCenter()` throws an
    /// `NSInternalInconsistencyException` (`bundleProxyForCurrentProcess is nil`) if called
    /// from an unpackaged raw CLI binary (e.g. `cargo test` / `cargo run`).
    pub(crate) fn is_running_in_macos_app_bundle() -> bool {
        let bundle = NSBundle::mainBundle();
        let path = bundle.bundlePath().to_string();
        let has_id = bundle
            .bundleIdentifier()
            .is_some_and(|id| !id.to_string().trim().is_empty());
        path.ends_with(".app") && has_id
    }

    fn request_authorization(center: &UNUserNotificationCenter) {
        let opts = UNAuthorizationOptions::Alert
            | UNAuthorizationOptions::Sound
            | UNAuthorizationOptions::Badge;
        let handler = RcBlock::new(|_granted: Bool, _err: *mut NSError| {});
        center.requestAuthorizationWithOptions_completionHandler(opts, &handler);
    }

    fn ensure_delegate_and_auth_on_main() -> Option<Retained<UNUserNotificationCenter>> {
        if !is_running_in_macos_app_bundle() {
            return None;
        }
        let center = UNUserNotificationCenter::currentNotificationCenter();
        DELEGATE_ONCE.call_once(|| {
            let delegate = HiveUserNotificationDelegate::new();
            // Intentionally keep a process-lifetime retain since `UNUserNotificationCenter.delegate` is weak.
            let raw = Retained::into_raw(delegate);
            DELEGATE_PTR.store(raw, Ordering::Release);
        });
        let ptr = DELEGATE_PTR.load(Ordering::Acquire);
        if !ptr.is_null() {
            let delegate_ref: &HiveUserNotificationDelegate = unsafe { &*ptr };
            let proto: &ProtocolObject<dyn UNUserNotificationCenterDelegate> =
                ProtocolObject::from_ref(delegate_ref);
            center.setDelegate(Some(proto));
        }
        if !AUTH_REQUESTED.swap(true, Ordering::AcqRel) {
            request_authorization(&center);
        }
        Some(center)
    }

    fn deliver_via_osascript_fallback(payload: NotifPayload) {
        std::thread::spawn(move || {
            let script = r#"on run argv
set t to item 1 of argv
set s to item 2 of argv
set b to item 3 of argv
if s is not "" then
    display notification b with title t subtitle s
else
    display notification b with title t
end if
end run"#;
            let _ = std::process::Command::new("/usr/bin/osascript")
                .arg("-e")
                .arg(script)
                .arg("--")
                .arg(&payload.title)
                .arg(&payload.subtitle)
                .arg(&payload.body)
                .stdin(std::process::Stdio::null())
                .stdout(std::process::Stdio::null())
                .stderr(std::process::Stdio::null())
                .status();

            if payload.play_sound {
                let sound_path = "/System/Library/Sounds/Glass.aiff";
                if std::path::Path::new(sound_path).is_file() {
                    let _ = std::process::Command::new("/usr/bin/afplay")
                        .arg(sound_path)
                        .stdin(std::process::Stdio::null())
                        .stdout(std::process::Stdio::null())
                        .stderr(std::process::Stdio::null())
                        .status();
                }
            }
        });
    }

    unsafe extern "C" fn init_delegate_work(_ctx: *mut c_void) {
        unsafe {
            let pool = objc_autoreleasePoolPush();
            let _ = ensure_delegate_and_auth_on_main();
            objc_autoreleasePoolPop(pool);
        }
    }

    fn enqueue_un_notification(center: &UNUserNotificationCenter, payload: NotifPayload) {
        let content = UNMutableNotificationContent::new();
        content.setTitle(&NSString::from_str(&payload.title));
        if !payload.subtitle.is_empty() {
            content.setSubtitle(&NSString::from_str(&payload.subtitle));
        }
        content.setBody(&NSString::from_str(&payload.body));
        if payload.play_sound {
            content.setSound(Some(&UNNotificationSound::defaultSound()));
        }
        let seq = NOTIF_SEQ.fetch_add(1, Ordering::Relaxed);
        let ident = format!(
            "hive-notif-{}-{}",
            chrono::Utc::now().timestamp_millis(),
            seq
        );
        if let Some(ref route) = payload.route {
            let encoded = encode_notification_route(route);
            if !encoded.is_empty() {
                content.setThreadIdentifier(&NSString::from_str(&encoded));
            }
            if let Ok(mut map) = ROUTE_BY_IDENT.lock() {
                if map.len() >= 256 {
                    map.clear();
                }
                map.insert(ident.clone(), route.clone());
            }
        }
        let req = UNNotificationRequest::requestWithIdentifier_content_trigger(
            &NSString::from_str(&ident),
            &content,
            None,
        );
        let fallback_payload = Mutex::new(Some(payload));
        let add_handler = RcBlock::new(move |err: *mut NSError| {
            if !err.is_null() {
                if let Some(p) = fallback_payload.lock().ok().and_then(|mut g| g.take()) {
                    deliver_via_osascript_fallback(p);
                }
            }
        });
        center.addNotificationRequest_withCompletionHandler(&req, Some(&add_handler));
    }

    unsafe extern "C" fn deliver_notif_work(ctx: *mut c_void) {
        if ctx.is_null() {
            return;
        }
        let payload = unsafe { *Box::from_raw(ctx as *mut NotifPayload) };
        unsafe {
            let pool = objc_autoreleasePoolPush();
            let Some(center) = ensure_delegate_and_auth_on_main() else {
                objc_autoreleasePoolPop(pool);
                deliver_via_osascript_fallback(payload);
                return;
            };

            let shared_payload = Mutex::new(Some(payload));
            let center_for_cb = center.clone();
            let settings_handler = RcBlock::new(move |settings_ptr: NonNull<UNNotificationSettings>| {
                let Some(payload) = shared_payload.lock().ok().and_then(|mut g| g.take()) else {
                    return;
                };
                let status = settings_ptr.as_ref().authorizationStatus();
                if status == UNAuthorizationStatus::Authorized
                    || status == UNAuthorizationStatus::Provisional
                {
                    enqueue_un_notification(&center_for_cb, payload);
                } else if status == UNAuthorizationStatus::NotDetermined {
                    let opts = UNAuthorizationOptions::Alert
                        | UNAuthorizationOptions::Sound
                        | UNAuthorizationOptions::Badge;
                    let pending_payload = Mutex::new(Some(payload));
                    let center_after_grant = center_for_cb.clone();
                    let grant_handler = RcBlock::new(move |granted: Bool, err: *mut NSError| {
                        let Some(p) = pending_payload.lock().ok().and_then(|mut g| g.take()) else {
                            return;
                        };
                        if granted.as_bool() && err.is_null() {
                            enqueue_un_notification(&center_after_grant, p);
                        } else {
                            deliver_via_osascript_fallback(p);
                        }
                    });
                    center_for_cb
                        .requestAuthorizationWithOptions_completionHandler(opts, &grant_handler);
                } else {
                    deliver_via_osascript_fallback(payload);
                }
            });
            center.getNotificationSettingsWithCompletionHandler(&settings_handler);
            objc_autoreleasePoolPop(pool);
        }
    }

    pub fn ensure_delegate() {
        if !is_running_in_macos_app_bundle() {
            return;
        }
        unsafe {
            dispatch_async_f(
                &raw const _dispatch_main_q as *const c_void,
                std::ptr::null_mut(),
                init_delegate_work,
            );
        }
    }

    pub fn deliver(
        title: String,
        subtitle: String,
        body: String,
        play_sound: bool,
        route: Option<NotificationRoute>,
    ) {
        let payload = NotifPayload {
            title,
            subtitle,
            body,
            play_sound,
            route,
        };
        if !is_running_in_macos_app_bundle() {
            deliver_via_osascript_fallback(payload);
            return;
        }
        let boxed = Box::new(payload);
        unsafe {
            dispatch_async_f(
                &raw const _dispatch_main_q as *const c_void,
                Box::into_raw(boxed) as *mut c_void,
                deliver_notif_work,
            );
        }
    }
}

pub fn ensure_macos_notification_delegate() {
    #[cfg(target_os = "macos")]
    macos_native_notif::ensure_delegate();
}

/// Formats a single-line Orca-style macOS notification title:
/// `{project_name}/{hive_session_name} - {agent_session_name} {status_suffix}`
/// (e.g. `skj-polymarket/main - @coord 已完成`, `skj-hive/main - Antigravity 等待确认`).
pub fn format_agent_notification_title(
    project_name: &str,
    hive_session_name: &str,
    agent_session_name: &str,
    status_suffix: &str,
) -> String {
    let proj = {
        let t = project_name.trim();
        if t.is_empty() { "Hive" } else { t }
    };
    let sess = {
        let t = hive_session_name.trim();
        if t.is_empty() { "default" } else { t }
    };
    let agent = {
        let t = agent_session_name.trim();
        if t.is_empty() { "Agent" } else { t }
    };
    let suffix = status_suffix.trim();
    if suffix.is_empty() {
        format!("{proj}/{sess} - {agent}")
    } else {
        format!("{proj}/{sess} - {agent} {suffix}")
    }
}

/// Dispatches a native macOS desktop notification via `UNUserNotificationCenter` (displaying
/// `Hive.app`'s own `AppIcon.icns`, showing banners even in the foreground, and activating Hive
/// and jumping to the target session/agent on click), with automatic fallback to `osascript` +
/// `afplay` when running outside an `.app` bundle, before authorization is granted, or if
/// `usernoted` rejects delivery.
pub fn send_macos_notification(
    title: &str,
    subtitle: &str,
    body: &str,
    play_sound: bool,
    route: Option<NotificationRoute>,
) {
    #[cfg(target_os = "macos")]
    {
        let title = title.trim().to_string();
        let subtitle = subtitle.trim().to_string();
        let body: String = body.trim().chars().take(180).collect();
        macos_native_notif::deliver(title, subtitle, body, play_sound, route);
    }
    #[cfg(not(target_os = "macos"))]
    {
        let _ = (title, subtitle, body, play_sound, route);
    }
}

pub fn format_relative_ts(ts: i64) -> String {
    if ts <= 0 {
        return "-".to_string();
    }
    use chrono::{Local, TimeZone};
    match Local.timestamp_opt(ts, 0).single() {
        Some(dt) => dt.format("%H:%M:%S").to_string(),
        None => "-".to_string(),
    }
}

/// Scans locally listening TCP ports (`lsof -nP -iTCP -sTCP:LISTEN -F pcn` on Unix).
pub fn scan_local_listening_ports() -> Vec<ListeningPort> {
    #[cfg(unix)]
    {
        let Ok(out) = std::process::Command::new("lsof")
            .args(["-nP", "-iTCP", "-sTCP:LISTEN", "-F", "pcn"])
            .output()
        else {
            return Vec::new();
        };
        if !out.status.success() {
            return Vec::new();
        }
        parse_lsof_listening_ports(&String::from_utf8_lossy(&out.stdout))
    }
    #[cfg(not(unix))]
    {
        Vec::new()
    }
}

pub fn parse_lsof_listening_ports(raw: &str) -> Vec<ListeningPort> {
    let mut ports = Vec::new();
    let mut seen = HashSet::new();
    let mut cur_pid: u32 = 0;
    let mut cur_proc = String::new();
    for line in raw.lines() {
        if let Some(rest) = line.strip_prefix('p') {
            cur_pid = rest.trim().parse().unwrap_or(0);
            cur_proc.clear();
        } else if let Some(rest) = line.strip_prefix('c') {
            cur_proc = rest.trim().to_string();
        } else if let Some(rest) = line.strip_prefix('n') {
            let addr = rest.trim();
            let port_part = addr
                .rsplit(':')
                .next()
                .and_then(|s| s.split_whitespace().next())
                .and_then(|s| s.parse::<u16>().ok());
            if let Some(port) = port_part {
                if seen.insert(port) {
                    ports.push(ListeningPort {
                        port,
                        pid: cur_pid,
                        process: if cur_proc.is_empty() {
                            "unknown".to_string()
                        } else {
                            cur_proc.clone()
                        },
                        addr: addr.to_string(),
                    });
                }
            }
        }
    }
    ports.sort_by_key(|p| p.port);
    ports
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum MemberSelectTabAction {
    KeepCurrent,
    ActivateExisting(usize),
    OpenWorkingStream,
}

#[derive(Debug, Clone)]
pub struct TabSnapshotForMemberSelect {
    pub agent_member: Option<String>,
    pub has_live_or_attached_pty: bool,
    pub is_hibernated: bool,
}

/// Decides how single-click `select_member` updates center tabs without disturbing active previews:
/// - Activates an existing `AgentCli` tab for `member_name` ONLY if it has a live/attached or
///   hibernated PTY (or the member is currently `working`).
/// - Opens a live-follow stream tab ONLY if the session has zero open tabs AND the member is `working`.
/// - Otherwise preserves the current center tab (`FilePreview` / `Diff` / `Web` / `Shell` / other live
///   terminals) and never force-inserts a blank `AgentCli { terminal: None }` landing card.
pub fn resolve_member_select_tab_action(
    tabs: &[TabSnapshotForMemberSelect],
    member_name: &str,
    is_working: bool,
) -> MemberSelectTabAction {
    if let Some(pos) = tabs.iter().position(|t| {
        t.agent_member.as_deref() == Some(member_name)
            && (t.has_live_or_attached_pty || t.is_hibernated || is_working)
    }) {
        return MemberSelectTabAction::ActivateExisting(pos);
    }
    if tabs.is_empty() && is_working {
        return MemberSelectTabAction::OpenWorkingStream;
    }
    MemberSelectTabAction::KeepCurrent
}

pub fn should_hibernate_idle_tab(
    is_protected: bool,
    is_working_member: bool,
    idle_for: Duration,
    sleep_mins: u32,
) -> bool {
    if sleep_mins == 0 || is_protected || is_working_member {
        return false;
    }
    idle_for >= Duration::from_secs(u64::from(sleep_mins) * 60)
}

/// Matches an unbound Agent CLI tab (live or restored from legacy prefs without `native_session_id`)
/// to its native provider conversation record using normalized driver, strict workspace directory
/// match, global uniqueness against already-bound IDs, and strict creation-time (`first_ts`)
/// proximity for live tabs (never fuzzy `last_ts` claiming, which could hijack an active older chat).
pub fn match_unbound_agent_tab_session_id(
    driver: &str,
    work_dir: &str,
    started_at: i64,
    title_hint: &str,
    allow_historical_fallback: bool,
    bound_ids: &HashSet<String>,
    history: &[AgentHistoryEntry],
) -> Option<AgentHistoryEntry> {
    let wd = work_dir.trim();
    let mut candidates: Vec<&AgentHistoryEntry> = history
        .iter()
        .filter(|e| {
            if !drivers_match(&e.driver, driver) {
                return false;
            }
            if bound_ids.contains(e.session_id.trim()) {
                return false;
            }
            if !wd.is_empty() && !e.workspace.trim().is_empty() {
                // Live unbound tab binding requires EXACT directory match (`paths_refer_same_dir`)
                // so a sub-repo or parent directory session can never leak across projects.
                let dir_ok = if allow_historical_fallback {
                    paths_refer_same_dir(&e.workspace, wd) || path_is_within_root(&e.workspace, wd)
                } else {
                    paths_refer_same_dir(&e.workspace, wd)
                };
                if !dir_ok {
                    return false;
                }
            } else if !wd.is_empty() && e.workspace.trim().is_empty() {
                return false;
            }
            if allow_historical_fallback {
                true
            } else {
                // Strictly require creation timestamp (`first_ts`) at or after tab launch!
                // Never match by `last_ts`, which would let a newly opened tab hijack an older
                // active conversation in the same directory.
                e.first_ts > 0 && e.first_ts >= started_at.saturating_sub(15)
            }
        })
        .collect();

    if candidates.is_empty() {
        return None;
    }

    if allow_historical_fallback {
        // Extract title suffix after `" · "` (e.g. `"Antigravity · /resume"` -> `"/resume"`)
        let hint_suffix = title_hint
            .split_once(" · ")
            .map(|(_, r)| r.trim().to_lowercase())
            .filter(|s| s.len() >= 3);
        if let Some(hint) = hint_suffix {
            if let Some(exact) = candidates.iter().find(|e| {
                e.session_id.to_lowercase().starts_with(&hint)
                    || e.title.to_lowercase().contains(&hint)
            }) {
                return Some((*exact).clone());
            }
        }
        candidates.sort_by(|a, b| b.last_ts.cmp(&a.last_ts));
        return candidates.first().map(|e| (*e).clone());
    }

    // Live binding: prefer the session created closest to `started_at`, tie-break by newest `last_ts`.
    candidates.sort_by(|a, b| {
        let a_ref = if a.first_ts > 0 { a.first_ts } else { a.last_ts };
        let b_ref = if b.first_ts > 0 { b.first_ts } else { b.last_ts };
        let a_dist = (a_ref - started_at).abs();
        let b_dist = (b_ref - started_at).abs();
        a_dist
            .cmp(&b_dist)
            .then_with(|| b.last_ts.cmp(&a.last_ts))
    });
    candidates.first().map(|e| (*e).clone())
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ResolvedTerminalPath {
    File { root_dir: String, rel_path: String },
    Directory(PathBuf),
}

fn expand_tilde_path(raw: &str) -> String {
    if let Some(rest) = raw.strip_prefix("~/") {
        if let Ok(home) = std::env::var("HOME") {
            if !home.trim().is_empty() {
                return format!("{}/{}", home.trim_end_matches('/'), rest);
            }
        }
    }
    raw.to_string()
}

/// Resolves a clicked terminal path (relative, `~/`, or absolute file/directory) against `work_dir`,
/// `repo_root`, and `extra_dirs`. Rejects relative `..` traversal outside workspace boundaries while
/// allowing explicit existing absolute local files (e.g. `/Volumes/.../REPORT.md`) and directories.
pub fn resolve_terminal_link_target(
    work_dir: &str,
    repo_root: &str,
    extra_dirs: &[String],
    raw_path: &str,
) -> Option<ResolvedTerminalPath> {
    let trimmed = raw_path.trim();
    if trimmed.is_empty() || trimmed.contains('\0') {
        return None;
    }
    let expanded = expand_tilde_path(trimmed);
    let mut roots: Vec<&str> = Vec::new();
    if !work_dir.trim().is_empty() {
        roots.push(work_dir.trim());
    }
    if !repo_root.trim().is_empty() && !roots.contains(&repo_root.trim()) {
        roots.push(repo_root.trim());
    }
    for d in extra_dirs {
        let dt = d.trim();
        if !dt.is_empty() && !roots.contains(&dt) {
            roots.push(dt);
        }
    }

    let is_abs = Path::new(&expanded).is_absolute();
    for root in &roots {
        let Ok(canon_root) = std::fs::canonicalize(Path::new(root)) else {
            continue;
        };
        let candidate_rel = if is_abs {
            let Ok(canon_target) = std::fs::canonicalize(&expanded) else {
                continue;
            };
            let Ok(stripped) = canon_target.strip_prefix(&canon_root) else {
                continue;
            };
            stripped
                .components()
                .map(|c| c.as_os_str().to_string_lossy())
                .collect::<Vec<_>>()
                .join("/")
        } else {
            expanded.trim_start_matches("./").to_string()
        };
        if candidate_rel.is_empty() && is_abs {
            return Some(ResolvedTerminalPath::Directory(canon_root));
        }
        if let Ok((abs_path, norm_rel)) =
            crate::fs_browser::resolve_safe_path(&canon_root, &candidate_rel)
        {
            if abs_path.is_file() {
                return Some(ResolvedTerminalPath::File {
                    root_dir: canon_root.to_string_lossy().to_string(),
                    rel_path: norm_rel,
                });
            }
            if abs_path.is_dir() {
                return Some(ResolvedTerminalPath::Directory(abs_path));
            }
        }
    }

    // For explicit local absolute paths (or expanded `~/` paths) outside the workspace roots,
    // allow opening real existing files (e.g. external report/log files) or directories directly.
    if is_abs {
        if let Ok(canon_target) = std::fs::canonicalize(&expanded) {
            if canon_target.is_file() {
                if let (Some(parent), Some(fname)) = (canon_target.parent(), canon_target.file_name())
                {
                    return Some(ResolvedTerminalPath::File {
                        root_dir: parent.to_string_lossy().to_string(),
                        rel_path: fname.to_string_lossy().to_string(),
                    });
                }
            } else if canon_target.is_dir() {
                return Some(ResolvedTerminalPath::Directory(canon_target));
            }
        }
    }
    None
}

/// Resolves a `path/to/file` link clicked inside a terminal against `work_dir` (and fallback `repo_root`).
/// Relative traversal (`..`) outside workspace roots is strictly rejected, while real existing absolute
/// files outside the workspace resolve to `(parent_dir, file_name)` for direct preview/editing.
#[allow(dead_code)]
pub fn resolve_terminal_link_path(
    work_dir: &str,
    repo_root: &str,
    raw_path: &str,
) -> Option<(String, String)> {
    match resolve_terminal_link_target(work_dir, repo_root, &[], raw_path) {
        Some(ResolvedTerminalPath::File { root_dir, rel_path }) => Some((root_dir, rel_path)),
        _ => None,
    }
}

pub fn recent_member_turn_events(
    events: &[TurnEvent],
    member_name: &str,
    max_count: usize,
) -> Vec<TurnEvent> {
    if max_count == 0 {
        return Vec::new();
    }
    let filtered: Vec<TurnEvent> = events
        .iter()
        .filter(|ev| ev.member_name.is_empty() || ev.member_name == member_name)
        .cloned()
        .collect();
    if filtered.len() <= max_count {
        filtered
    } else {
        filtered[filtered.len() - max_count..].to_vec()
    }
}

pub fn takeover_pending_key(session_id: &str, member_name: &str) -> String {
    format!("{session_id}:{member_name}")
}

pub fn sync_active_member_for_tab(
    active_member_name: &mut String,
    plan_focused: &mut bool,
    tab_member_name: &str,
) -> bool {
    let trimmed = tab_member_name.trim();
    if trimmed.is_empty() {
        return false;
    }
    let changed = active_member_name.as_str() != trimmed || *plan_focused;
    if changed {
        *active_member_name = trimmed.to_string();
        *plan_focused = false;
    }
    changed
}

pub fn should_restore_after_takeover(member: &Member) -> bool {
    member.state.trim().eq_ignore_ascii_case("hibernated")
        && member.state_reason.trim() == HUMAN_TAKEOVER_REASON
}

pub fn restore_waiting_if_human_takeover(
    daemon: &DaemonClient,
    session_id: &str,
    member_name: &str,
) -> bool {
    let Ok(st) = daemon.session_status(session_id) else {
        return false;
    };
    let Some(mem) = st.members.iter().find(|m| m.name == member_name) else {
        return false;
    };
    if !should_restore_after_takeover(mem) {
        return false;
    }
    daemon
        .set_worker_state(session_id, member_name, "waiting", "")
        .is_ok()
}

pub fn interrupt_and_wait_member_settled(
    daemon: &DaemonClient,
    session_id: &str,
    member_name: &str,
    timeout: Duration,
    poll_interval: Duration,
) -> anyhow::Result<(SessionStatus, Member)> {
    daemon.set_worker_state(session_id, member_name, "hibernated", HUMAN_TAKEOVER_REASON)?;

    let deadline = Instant::now() + timeout;
    let mut last_result: Option<(SessionStatus, Member)> = None;

    loop {
        if let Ok(st) = daemon.session_status(session_id) {
            if let Some(mem) = st.members.iter().find(|m| m.name == member_name).cloned() {
                let settled = !mem.state.trim().eq_ignore_ascii_case("working")
                    && mem.active_turn_id.trim().is_empty();
                last_result = Some((st, mem));
                if settled {
                    break;
                }
            }
        }
        if Instant::now() >= deadline {
            break;
        }
        std::thread::sleep(poll_interval);
    }

    if let Some(pair) = last_result {
        return Ok(pair);
    }
    let st = daemon.session_status(session_id)?;
    let mem = st
        .members
        .iter()
        .find(|m| m.name == member_name)
        .cloned()
        .ok_or_else(|| anyhow::anyhow!("未找到成员 @{member_name}"))?;
    Ok((st, mem))
}

pub fn wait_for_bridge_and_restore_waiting<F>(
    daemon: &DaemonClient,
    session_id: &str,
    member_name: &str,
    base_live_terminals: i32,
    is_alive: F,
    timeout: Duration,
    poll_interval: Duration,
) -> bool
where
    F: Fn() -> bool,
{
    let start = Instant::now();
    let deadline = start + timeout;

    while is_alive() {
        if let Ok(st) = daemon.session_status(session_id) {
            if let Some(mem) = st.members.iter().find(|m| m.name == member_name) {
                if !should_restore_after_takeover(mem) {
                    return false;
                }
                let bridge_ready = mem.live_terminals > base_live_terminals
                    || (mem.live_terminals > 0 && start.elapsed() >= Duration::from_millis(300));
                if bridge_ready {
                    return daemon
                        .set_worker_state(session_id, member_name, "waiting", "")
                        .is_ok();
                }
            }
        }
        if Instant::now() >= deadline {
            break;
        }
        std::thread::sleep(poll_interval);
    }
    // Guarded fallback: if the terminal exited before bridge registration or timed out,
    // restore `waiting` ONLY when still in `hibernated (human_takeover)` (never overrides manual_pause).
    restore_waiting_if_human_takeover(daemon, session_id, member_name)
}

/// Returns true only for roles allowed by the Hive kernel to hold a repository write lock (`worker` / `verifier`).
pub fn member_can_hold_write_lock(role: &str) -> bool {
    matches!(
        role.trim().to_ascii_lowercase().as_str(),
        "worker" | "verifier"
    )
}

/// Resolves the default or explicitly chosen target member for Diff line review dispatch.
/// Avoids defaulting to non-lockable roles (`coordinator`/`monitor`) when any active `worker`/`verifier` exists.
pub fn resolve_diff_review_target(
    members: &[Member],
    lease: Option<&WriteLease>,
    chosen: &str,
    active_member: &str,
) -> String {
    let candidates: Vec<&Member> = members
        .iter()
        .filter(|m| !m.is_retired() && !m.name.eq_ignore_ascii_case("human"))
        .collect();
    if candidates.is_empty() {
        return String::new();
    }
    let find_active = |name: &str| -> Option<&Member> {
        let needle = name.trim().trim_start_matches('@');
        if needle.is_empty() {
            return None;
        }
        candidates.iter().copied().find(|m| m.name == needle)
    };
    let is_lockable = |name: &str| -> bool {
        find_active(name).is_some_and(|m| member_can_hold_write_lock(&m.role))
    };

    // 1. Honor explicit user selection from the target chip if still active.
    if let Some(m) = find_active(chosen) {
        return m.name.clone();
    }
    // 2. Prefer currently focused member ONLY when it can legally hold a write lock.
    if is_lockable(active_member) {
        return find_active(active_member).unwrap().name.clone();
    }
    // 3. Prefer current lease holder if it is an active lockable member.
    if let Some(l) = lease {
        if is_lockable(&l.owner_member) {
            return find_active(&l.owner_member).unwrap().name.clone();
        }
    }
    // 4. First active worker, then first active verifier.
    if let Some(worker) = candidates
        .iter()
        .find(|m| m.role.eq_ignore_ascii_case("worker"))
    {
        return worker.name.clone();
    }
    if let Some(verifier) = candidates
        .iter()
        .find(|m| m.role.eq_ignore_ascii_case("verifier"))
    {
        return verifier.name.clone();
    }
    // 5. Final fallback (e.g. solo session with only @coord).
    candidates[0].name.clone()
}

/// Resolves `(lock_to, lock_repo)` for `board.post` when dispatching Diff review comments.
/// Lockable roles (`worker`/`verifier`) receive the lock (scoped to `primary_repo` when present);
/// non-lockable roles (`coordinator`/`monitor`) use `"keep"` so the backend never rejects with `LOCK_VIOLATION`.
pub fn resolve_diff_review_lock_params(members: &[Member], target: &str) -> (String, String) {
    let needle = target.trim().trim_start_matches('@');
    if let Some(m) = members
        .iter()
        .find(|m| !m.is_retired() && m.name == needle)
    {
        if member_can_hold_write_lock(&m.role) {
            return (m.name.clone(), m.primary_repo.trim().to_string());
        }
    }
    ("keep".to_string(), String::new())
}

/// Guarantees a non-empty board post title required by the Go backend when the user leaves the optional title blank.
pub fn resolve_board_post_title(raw_title: &str, body: &str, post_type: &str) -> String {
    let trimmed = raw_title.trim();
    if !trimmed.is_empty() {
        return trimmed.to_string();
    }
    if let Some(first_line) = body.lines().map(str::trim).find(|l| !l.is_empty()) {
        let mut chars = first_line.chars();
        let prefix: String = chars.by_ref().take(48).collect();
        if chars.next().is_some() {
            return format!("{prefix}…");
        }
        return prefix;
    }
    let kind = post_type.trim();
    if kind.is_empty() {
        "[HUMAN_STEER]".to_string()
    } else {
        format!("[{kind}]")
    }
}

/// Only `PROGRESS` defaults to silent mode; switching to any other post type resets `post_silent` to `false`.
pub(crate) fn default_post_silent_for_type(post_type: &str) -> bool {
    post_type.eq_ignore_ascii_case("PROGRESS")
}

/// Produces truthful user feedback for board post submissions, never claiming wake/external notification when silent.
pub(crate) fn board_post_sent_toast(has_decision_card: bool, silent: bool) -> &'static str {
    match (has_decision_card, silent) {
        (true, true) => "已静默发起决策卡（不触发唤醒与外部通知）",
        (true, false) => "已发起决策卡并通知相关角色",
        (false, true) => "已发送静默留言（不触发唤醒）",
        (false, false) => "已发送 @human 留言并通知相关角色",
    }
}

/// Parses comma / pipe / newline-separated decision option strings into structured `DecisionOption` items.
/// Supports marking recommended options via trailing `*`/`＊` or `(推荐)`/`（推荐）`/`[推荐]`/`【推荐】`/`(recommended)`.
pub fn parse_decision_options_input(raw: &str) -> Vec<DecisionOption> {
    let mut out = Vec::new();
    for segment in raw.split([',', '，', '|', '｜', '\n']) {
        let mut s = segment.trim().to_string();
        if s.is_empty() {
            continue;
        }
        let mut recommended = false;
        loop {
            let trimmed = s.trim();
            let lower = trimmed.to_ascii_lowercase();
            let stripped = if let Some(prefix) = trimmed.strip_suffix('*') {
                Some(prefix)
            } else if let Some(prefix) = trimmed.strip_suffix('＊') {
                Some(prefix)
            } else if let Some(prefix) = trimmed.strip_suffix("(推荐)") {
                Some(prefix)
            } else if let Some(prefix) = trimmed.strip_suffix("（推荐）") {
                Some(prefix)
            } else if let Some(prefix) = trimmed.strip_suffix("[推荐]") {
                Some(prefix)
            } else if let Some(prefix) = trimmed.strip_suffix("【推荐】") {
                Some(prefix)
            } else if lower.ends_with("(recommended)") {
                Some(&trimmed[..trimmed.len() - "(recommended)".len()])
            } else if lower.ends_with("（recommended）") {
                Some(&trimmed[..trimmed.len() - "（recommended）".len()])
            } else {
                None
            };
            if let Some(prefix) = stripped {
                recommended = true;
                s = prefix.trim().to_string();
            } else {
                s = trimmed.to_string();
                break;
            }
        }
        if s.is_empty() {
            continue;
        }
        let idx = out.len() + 1;
        out.push(DecisionOption {
            id: format!("opt_{idx}"),
            label: s,
            description: String::new(),
            recommended,
        });
    }
    out
}

/// Assembles and validates a new `PlanThread` from the right-inspector DAG form inputs.
pub fn build_plan_thread_from_form(
    existing: &[PlanThread],
    id_raw: &str,
    name_raw: &str,
    owner_raw: &str,
    deps_raw: &str,
    deliverable_raw: &str,
) -> Result<PlanThread, String> {
    let name = name_raw.trim().to_string();
    if name.is_empty() {
        return Err("请输入 DAG 线程名称".to_string());
    }
    let existing_ids: HashSet<String> = existing
        .iter()
        .map(|t| t.id.trim().to_ascii_lowercase())
        .filter(|s| !s.is_empty())
        .collect();
    let id = {
        let manual = id_raw.trim().to_string();
        if manual.is_empty() {
            let mut n = existing.len() + 1;
            loop {
                let cand = format!("t{n}");
                if !existing_ids.contains(&cand) {
                    break cand;
                }
                n += 1;
            }
        } else {
            if existing_ids.contains(&manual.to_ascii_lowercase()) {
                return Err(format!("线程 ID `{manual}` 已存在，请更换其他 ID"));
            }
            manual
        }
    };
    let owner = owner_raw.trim().trim_start_matches('@').to_string();
    let mut deps: Vec<String> = Vec::new();
    for part in deps_raw.split([',', '，', ' ']) {
        let d = part.trim();
        if d.is_empty() || d.eq_ignore_ascii_case(&id) {
            continue;
        }
        if !deps.iter().any(|x| x.eq_ignore_ascii_case(d)) {
            deps.push(d.to_string());
        }
    }
    let deliverable = deliverable_raw.trim().to_string();
    Ok(PlanThread {
        id,
        name,
        owner,
        status: "pending".to_string(),
        summary: String::new(),
        deps,
        deliverable,
        commit_sha: String::new(),
        post_seq: 0,
    })
}

/// Returns daemon templates if available, falling back to the 3 offline built-in templates when empty.
pub fn merge_team_templates_with_fallbacks(remote: Vec<TeamTemplateDto>) -> Vec<TeamTemplateDto> {
    if !remote.is_empty() {
        return remote;
    }
    TeamTemplateDto::builtin_fallbacks()
}

pub fn default_memory_template(repo_root: &str) -> String {
    let proj = Path::new(repo_root.trim())
        .file_name()
        .map(|s| s.to_string_lossy().to_string())
        .filter(|s| !s.is_empty())
        .unwrap_or_else(|| "项目".to_string());
    format!(
        "# {proj} 项目长期记忆 (MEMORY.md)\n\n## 关键架构约定与历史踩坑\n- 在此记录跨会话复用的构建命令、接口契约、常见坑位与设计裁决。\n"
    )
}

pub fn default_role_soul_template(member_name: &str, member_role: &str) -> String {
    let role_desc = match member_role.trim().to_ascii_lowercase().as_str() {
        "coordinator" => "协作总控官 (coordinator)",
        "verifier" => "独立审校官 (verifier)",
        "monitor" => "巡检观察员 (monitor)",
        _ => "研发执行官 (worker)",
    };
    format!(
        "# 角色灵魂：@{member_name} ({role_desc})\n\n## 核心职责\n- 明确本角色在项目中的主责模块、交付标准与质量门禁。\n\n## 行为红线\n- 严禁越权修改未分配范围的文件；所有结论须附真实命令与可复现证据。\n"
    )
}

/// Dynamically computes effective rendered `(left_width, right_width)` with minimum-width-only
/// constraints so panels can expand freely on wide screens while never crushing the center pane
/// below `MIN_CENTER_STAGE_WIDTH` when the OS window shrinks.
pub(crate) fn compute_effective_panel_widths(
    win_w: f32,
    left_w: f32,
    left_collapsed: bool,
    right_w: f32,
    right_collapsed: bool,
) -> (f32, f32) {
    let mut l = left_w.max(crate::theme::MIN_LEFT_SIDEBAR_WIDTH);
    let mut r = right_w.max(crate::theme::MIN_RIGHT_INSPECTOR_WIDTH);
    if win_w <= 0.0 {
        return (l, r);
    }
    let avail = (win_w - APP_RAIL_WIDTH - crate::theme::MIN_CENTER_STAGE_WIDTH).max(0.0);
    match (left_collapsed, right_collapsed) {
        (true, true) => (l, r),
        (true, false) => {
            r = r.min(avail.max(crate::theme::MIN_RIGHT_INSPECTOR_WIDTH));
            (l, r)
        }
        (false, true) => {
            l = l.min(avail.max(crate::theme::MIN_LEFT_SIDEBAR_WIDTH));
            (l, r)
        }
        (false, false) => {
            let overflow = (l + r) - avail;
            if overflow > 0.0 {
                let r_reducible = (r - crate::theme::MIN_RIGHT_INSPECTOR_WIDTH).max(0.0);
                let take_r = overflow.min(r_reducible);
                r -= take_r;
                let rem = overflow - take_r;
                if rem > 0.0 {
                    let l_reducible = (l - crate::theme::MIN_LEFT_SIDEBAR_WIDTH).max(0.0);
                    l -= rem.min(l_reducible);
                }
            }
            (l, r)
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_recent_member_turn_events_filters_and_keeps_tail() {
        let events = vec![
            TurnEvent {
                id: 1,
                member_name: "gpt".into(),
                kind: "thinking".into(),
                summary: "old-1".into(),
                ..Default::default()
            },
            TurnEvent {
                id: 2,
                member_name: "other".into(),
                kind: "tool_call".into(),
                summary: "skip-me".into(),
                ..Default::default()
            },
            TurnEvent {
                id: 3,
                member_name: "gpt".into(),
                kind: "tool_call".into(),
                summary: "mid-2".into(),
                ..Default::default()
            },
            TurnEvent {
                id: 4,
                member_name: "gpt".into(),
                kind: "tool_result".into(),
                summary: "new-3".into(),
                ..Default::default()
            },
        ];

        let got = recent_member_turn_events(&events, "gpt", 2);
        let summaries: Vec<&str> = got.iter().map(|e| e.summary.as_str()).collect();
        assert_eq!(summaries, vec!["mid-2", "new-3"]);
    }

    #[test]
    fn test_should_restore_after_takeover_guard() {
        let takeover = Member {
            name: "gpt".into(),
            state: "hibernated".into(),
            state_reason: HUMAN_TAKEOVER_REASON.into(),
            ..Default::default()
        };
        assert!(should_restore_after_takeover(&takeover));

        let manual_pause = Member {
            name: "gpt".into(),
            state: "hibernated".into(),
            state_reason: "manual_pause".into(),
            ..Default::default()
        };
        assert!(!should_restore_after_takeover(&manual_pause));

        let waiting = Member {
            name: "gpt".into(),
            state: "waiting".into(),
            state_reason: String::new(),
            ..Default::default()
        };
        assert!(!should_restore_after_takeover(&waiting));
    }

    #[cfg(unix)]
    #[test]
    fn test_interrupt_settle_and_restore_after_bridge_sequence() {
        use std::io::{BufRead, BufReader, Write};
        use std::os::unix::net::UnixListener;
        use std::sync::Mutex;

        let tmp = tempfile::tempdir().unwrap();
        let sock_path = tmp.path().join("hive.sock");
        let listener = UnixListener::bind(&sock_path).unwrap();

        #[derive(Default)]
        struct MockState {
            state: String,
            reason: String,
            active_turn_id: String,
            native_session_id: String,
            live_terminals: i32,
            status_polls_after_hibernate: usize,
            calls: Vec<(String, String, String)>,
        }

        let shared = Arc::new(Mutex::new(MockState {
            state: "working".into(),
            reason: String::new(),
            active_turn_id: "turn_99".into(),
            native_session_id: String::new(),
            live_terminals: 0,
            status_polls_after_hibernate: 0,
            calls: Vec::new(),
        }));
        let shared_srv = shared.clone();
        let stop_srv = Arc::new(AtomicBool::new(false));
        let stop_srv_bg = stop_srv.clone();
        listener.set_nonblocking(true).unwrap();

        let srv_handle = std::thread::spawn(move || {
            while !stop_srv_bg.load(Ordering::Relaxed) {
                match listener.accept() {
                    Ok((mut stream, _)) => {
                        let _ = stream.set_nonblocking(false);
                        let mut line = String::new();
                        let mut reader = BufReader::new(stream.try_clone().unwrap());
                        if reader.read_line(&mut line).unwrap_or(0) == 0 {
                            continue;
                        }
                        let req: serde_json::Value = serde_json::from_str(&line).unwrap();
                        let id = req["id"].as_str().unwrap_or("1").to_string();
                        let method = req["method"].as_str().unwrap_or("").to_string();
                        let mut st = shared_srv.lock().unwrap();
                        let resp = match method.as_str() {
                            "worker.state" => {
                                let new_state =
                                    req["params"]["state"].as_str().unwrap_or("").to_string();
                                let new_reason =
                                    req["params"]["reason"].as_str().unwrap_or("").to_string();
                                st.calls.push((method, new_state.clone(), new_reason.clone()));
                                st.state = new_state;
                                st.reason = new_reason;
                                serde_json::json!({ "id": id, "ok": true, "result": {} })
                            }
                            "session.status" => {
                                if st.state == "hibernated" {
                                    st.status_polls_after_hibernate += 1;
                                    // Simulate headless driver finishing & binding native_session_id on 2nd poll
                                    if st.status_polls_after_hibernate >= 2 {
                                        st.active_turn_id.clear();
                                        st.native_session_id = "codex-sess-fresh-777".into();
                                    }
                                    // Simulate terminal_bridge registering on 4th poll
                                    if st.status_polls_after_hibernate >= 4 {
                                        st.live_terminals = 1;
                                    }
                                }
                                serde_json::json!({
                                    "id": id,
                                    "ok": true,
                                    "result": {
                                        "session": { "id": "hs_takeover_1", "name": "demo", "repo_root": "/tmp" },
                                        "lease": { "session_id": "hs_takeover_1" },
                                        "members": [{
                                            "session_id": "hs_takeover_1",
                                            "name": "gpt",
                                            "role": "worker",
                                            "driver": "codex",
                                            "state": st.state,
                                            "state_reason": st.reason,
                                            "active_turn_id": st.active_turn_id,
                                            "native_session_id": st.native_session_id,
                                            "live_terminals": st.live_terminals
                                        }]
                                    }
                                })
                            }
                            _ => serde_json::json!({ "id": id, "ok": true, "result": {} }),
                        };
                        let mut out = serde_json::to_string(&resp).unwrap();
                        out.push('\n');
                        let _ = stream.write_all(out.as_bytes());
                        let _ = stream.flush();
                    }
                    Err(e) if e.kind() == std::io::ErrorKind::WouldBlock => {
                        std::thread::sleep(Duration::from_millis(5));
                    }
                    Err(_) => break,
                }
            }
        });

        let client = DaemonClient::new(tmp.path().to_path_buf());
        let (_st, mem) = interrupt_and_wait_member_settled(
            &client,
            "hs_takeover_1",
            "gpt",
            Duration::from_secs(2),
            Duration::from_millis(15),
        )
        .unwrap();
        assert_eq!(mem.state, "hibernated");
        assert_eq!(mem.state_reason, HUMAN_TAKEOVER_REASON);
        assert_eq!(mem.active_turn_id, "");
        assert_eq!(mem.native_session_id, "codex-sess-fresh-777");

        let restored = wait_for_bridge_and_restore_waiting(
            &client,
            "hs_takeover_1",
            "gpt",
            mem.live_terminals,
            || true,
            Duration::from_secs(2),
            Duration::from_millis(15),
        );
        assert!(restored, "expected worker.state restored to waiting after bridge registered");

        stop_srv.store(true, Ordering::Relaxed);
        let _ = srv_handle.join();

        let final_st = shared.lock().unwrap();
        assert_eq!(final_st.state, "waiting");
        assert_eq!(final_st.calls.len(), 2);
        assert_eq!(
            final_st.calls[0],
            (
                "worker.state".into(),
                "hibernated".into(),
                HUMAN_TAKEOVER_REASON.into()
            )
        );
        assert_eq!(
            final_st.calls[1],
            ("worker.state".into(), "waiting".into(), String::new())
        );
    }

    #[test]
    fn test_sync_active_member_for_tab_and_takeover_key() {
        let mut active = "coord".to_string();
        let mut plan_focused = true;
        assert!(sync_active_member_for_tab(&mut active, &mut plan_focused, "gpt"));
        assert_eq!(active, "gpt");
        assert!(!plan_focused);
        // Repeating the same member without plan_focused returns false (no redundant fetch).
        assert!(!sync_active_member_for_tab(&mut active, &mut plan_focused, "gpt"));
        // Switching to another member updates cleanly.
        assert!(sync_active_member_for_tab(
            &mut active,
            &mut plan_focused,
            "verifier"
        ));
        assert_eq!(active, "verifier");
        assert_eq!(takeover_pending_key("hs_1", "gpt"), "hs_1:gpt");
    }

    #[cfg(unix)]
    #[test]
    fn test_fast_exit_fallback_restores_human_takeover_but_preserves_manual_pause() {
        use std::io::{BufRead, BufReader, Write};
        use std::os::unix::net::UnixListener;
        use std::sync::Mutex;

        let tmp = tempfile::tempdir().unwrap();
        let sock_path = tmp.path().join("hive.sock");
        let listener = UnixListener::bind(&sock_path).unwrap();
        listener.set_nonblocking(true).unwrap();

        #[derive(Default)]
        struct St {
            state: String,
            reason: String,
            calls: Vec<(String, String)>,
        }
        let shared = Arc::new(Mutex::new(St {
            state: "hibernated".into(),
            reason: HUMAN_TAKEOVER_REASON.into(),
            calls: Vec::new(),
        }));
        let shared_srv = shared.clone();
        let stop = Arc::new(AtomicBool::new(false));
        let stop_bg = stop.clone();

        let srv = std::thread::spawn(move || {
            while !stop_bg.load(Ordering::Relaxed) {
                match listener.accept() {
                    Ok((mut stream, _)) => {
                        let _ = stream.set_nonblocking(false);
                        let mut line = String::new();
                        let mut reader = BufReader::new(stream.try_clone().unwrap());
                        if reader.read_line(&mut line).unwrap_or(0) == 0 {
                            continue;
                        }
                        let req: serde_json::Value = serde_json::from_str(&line).unwrap();
                        let id = req["id"].as_str().unwrap_or("1").to_string();
                        let method = req["method"].as_str().unwrap_or("");
                        let mut st = shared_srv.lock().unwrap();
                        let resp = match method {
                            "worker.state" => {
                                let ns = req["params"]["state"].as_str().unwrap_or("").to_string();
                                let nr = req["params"]["reason"].as_str().unwrap_or("").to_string();
                                st.calls.push((ns.clone(), nr.clone()));
                                st.state = ns;
                                st.reason = nr;
                                serde_json::json!({ "id": id, "ok": true, "result": {} })
                            }
                            "session.status" => serde_json::json!({
                                "id": id,
                                "ok": true,
                                "result": {
                                    "session": { "id": "hs_fb", "name": "fb", "repo_root": "/tmp" },
                                    "lease": { "session_id": "hs_fb" },
                                    "members": [{
                                        "session_id": "hs_fb",
                                        "name": "gpt",
                                        "role": "worker",
                                        "driver": "codex",
                                        "state": st.state,
                                        "state_reason": st.reason,
                                        "live_terminals": 0
                                    }]
                                }
                            }),
                            _ => serde_json::json!({ "id": id, "ok": true, "result": {} }),
                        };
                        let mut out = serde_json::to_string(&resp).unwrap();
                        out.push('\n');
                        let _ = stream.write_all(out.as_bytes());
                        let _ = stream.flush();
                    }
                    Err(e) if e.kind() == std::io::ErrorKind::WouldBlock => {
                        std::thread::sleep(Duration::from_millis(5));
                    }
                    Err(_) => break,
                }
            }
        });

        let client = DaemonClient::new(tmp.path().to_path_buf());
        // Case 1: Terminal exits immediately (`is_alive == false`) before bridge ever connects -> fallback restores waiting!
        let restored = wait_for_bridge_and_restore_waiting(
            &client,
            "hs_fb",
            "gpt",
            0,
            || false,
            Duration::from_secs(1),
            Duration::from_millis(10),
        );
        assert!(restored, "fast-exit terminal must fallback-restore human_takeover to waiting");
        assert_eq!(shared.lock().unwrap().state, "waiting");

        // Case 2: If state was changed to manual_pause, fallback MUST NOT override it.
        {
            let mut st = shared.lock().unwrap();
            st.state = "hibernated".into();
            st.reason = "manual_pause".into();
            st.calls.clear();
        }
        let restored_manual = restore_waiting_if_human_takeover(&client, "hs_fb", "gpt");
        assert!(!restored_manual);
        assert!(shared.lock().unwrap().calls.is_empty());
        assert_eq!(shared.lock().unwrap().state, "hibernated");

        stop.store(true, Ordering::Relaxed);
        let _ = srv.join();
    }

    #[test]
    fn test_should_hibernate_idle_tab_policy() {
        let long_idle = Duration::from_secs(45 * 60);
        let short_idle = Duration::from_secs(10 * 60);
        // sleep_mins == 0 disables auto-sleep
        assert!(!should_hibernate_idle_tab(false, false, long_idle, 0));
        // Active / split-visible (protected) tabs never hibernate
        assert!(!should_hibernate_idle_tab(true, false, long_idle, 30));
        // Working agent members never hibernate
        assert!(!should_hibernate_idle_tab(false, true, long_idle, 30));
        // Idle below threshold does not hibernate
        assert!(!should_hibernate_idle_tab(false, false, short_idle, 30));
        // Unprotected, non-working tab at or over threshold hibernates
        assert!(should_hibernate_idle_tab(
            false,
            false,
            Duration::from_secs(30 * 60),
            30
        ));
        assert!(should_hibernate_idle_tab(false, false, long_idle, 30));
    }

    #[test]
    fn test_resolve_terminal_link_path_boundary_security() {
        let tmp = tempfile::tempdir().unwrap();
        let work_dir = tmp.path().join("workspace");
        let outside_dir = tmp.path().join("outside");
        std::fs::create_dir_all(work_dir.join("src/nested")).unwrap();
        std::fs::create_dir_all(&outside_dir).unwrap();

        let target_file = work_dir.join("src/nested/main.rs");
        std::fs::write(&target_file, "fn main() {}\n").unwrap();
        let outside_file = outside_dir.join("secret.txt");
        std::fs::write(&outside_file, "secret\n").unwrap();

        let work_str = work_dir.to_string_lossy().to_string();
        let canon_work = std::fs::canonicalize(&work_dir)
            .unwrap()
            .to_string_lossy()
            .to_string();

        // Relative path inside workspace resolves cleanly
        let got_rel = resolve_terminal_link_path(&work_str, &work_str, "src/nested/main.rs");
        assert_eq!(got_rel, Some((canon_work.clone(), "src/nested/main.rs".into())));

        // ./ prefixed relative path resolves cleanly
        let got_dot = resolve_terminal_link_path(&work_str, &work_str, "./src/nested/main.rs");
        assert_eq!(got_dot, Some((canon_work.clone(), "src/nested/main.rs".into())));

        // Absolute path inside workspace resolves cleanly
        let got_abs = resolve_terminal_link_path(
            &work_str,
            &work_str,
            &target_file.to_string_lossy(),
        );
        assert_eq!(got_abs, Some((canon_work, "src/nested/main.rs".into())));

        // Traversal escape attempt must be rejected
        assert_eq!(
            resolve_terminal_link_path(&work_str, &work_str, "../outside/secret.txt"),
            None
        );
        assert_eq!(
            resolve_terminal_link_path(&work_str, &work_str, "../../etc/passwd"),
            None
        );

        // Explicit existing absolute file outside workspace resolves to `(parent_dir, file_name)`
        // so reports/logs outside the git repo can also be opened directly on click.
        let canon_outside = std::fs::canonicalize(&outside_dir)
            .unwrap()
            .to_string_lossy()
            .to_string();
        assert_eq!(
            resolve_terminal_link_path(&work_str, &work_str, &outside_file.to_string_lossy()),
            Some((canon_outside, "secret.txt".into()))
        );

        // Non-existent file or empty path returns None
        assert_eq!(
            resolve_terminal_link_path(&work_str, &work_str, "src/missing.rs"),
            None
        );
        assert_eq!(resolve_terminal_link_path(&work_str, &work_str, "   "), None);
    }

    #[test]
    fn test_resolve_member_select_tab_action_preserves_preview_and_handles_working_or_live_pty() {
        let preview_tab = TabSnapshotForMemberSelect {
            agent_member: None,
            has_live_or_attached_pty: false,
            is_hibernated: false,
        };
        let coord_live_tab = TabSnapshotForMemberSelect {
            agent_member: Some("coord".into()),
            has_live_or_attached_pty: true,
            is_hibernated: false,
        };
        let gpt_hibernated_tab = TabSnapshotForMemberSelect {
            agent_member: Some("gpt".into()),
            has_live_or_attached_pty: false,
            is_hibernated: true,
        };
        let verifier_blank_tab = TabSnapshotForMemberSelect {
            agent_member: Some("verifier".into()),
            has_live_or_attached_pty: false,
            is_hibernated: false,
        };

        // 1. Viewing FilePreview/Diff and clicking a waiting member with no PTY -> KeepCurrent
        assert_eq!(
            resolve_member_select_tab_action(&[preview_tab.clone()], "gpt", false),
            MemberSelectTabAction::KeepCurrent
        );

        // 2. Viewing FilePreview/Diff and clicking a member with a live PTY -> ActivateExisting
        assert_eq!(
            resolve_member_select_tab_action(
                &[preview_tab.clone(), coord_live_tab.clone()],
                "coord",
                false
            ),
            MemberSelectTabAction::ActivateExisting(1)
        );

        // 3. Viewing FilePreview/Diff and clicking a member with a hibernated PTY -> ActivateExisting
        assert_eq!(
            resolve_member_select_tab_action(
                &[preview_tab.clone(), gpt_hibernated_tab],
                "gpt",
                false
            ),
            MemberSelectTabAction::ActivateExisting(1)
        );

        // 4. Residual blank (unlaunched, non-hibernated, non-working) AgentCli tab does NOT hijack preview
        assert_eq!(
            resolve_member_select_tab_action(
                &[preview_tab.clone(), verifier_blank_tab.clone()],
                "verifier",
                false
            ),
            MemberSelectTabAction::KeepCurrent
        );

        // 5. Empty tab bar + working member -> OpenWorkingStream
        assert_eq!(
            resolve_member_select_tab_action(&[], "gpt", true),
            MemberSelectTabAction::OpenWorkingStream
        );

        // 6. Empty tab bar + waiting member -> KeepCurrent (no blank intro card inserted)
        assert_eq!(
            resolve_member_select_tab_action(&[], "gpt", false),
            MemberSelectTabAction::KeepCurrent
        );

        // 7. Existing preview + working member without tab -> KeepCurrent (preserve preview until double-click/Enter)
        assert_eq!(
            resolve_member_select_tab_action(&[preview_tab], "gpt", true),
            MemberSelectTabAction::KeepCurrent
        );
    }

    #[test]
    fn test_classify_board_post_category_mapping() {
        assert_eq!(
            classify_board_post_category("BLOCKER"),
            ActivityCategory::NeedsAttention
        );
        assert_eq!(
            classify_board_post_category("HUMAN_GATE"),
            ActivityCategory::NeedsAttention
        );
        assert_eq!(
            classify_board_post_category("SYSTEM_ALERT"),
            ActivityCategory::NeedsAttention
        );
        assert_eq!(
            classify_board_post_category("SUMMARY"),
            ActivityCategory::SessionCompleted
        );
        assert_eq!(
            classify_board_post_category("VERDICT"),
            ActivityCategory::SessionCompleted
        );
        assert_eq!(
            classify_board_post_category("STATUS"),
            ActivityCategory::BoardDynamic
        );
        assert_eq!(ActivityCategory::ALL.len(), 4);
    }

    #[test]
    fn test_session_local_right_split_and_auto_close_without_fallback() {
        let mut sess_a = SessionTabSet::default();
        sess_a.tabs.push(WorkspaceTab {
            id: 1,
            title: "@agy".into(),
            kind: TabKind::AgentCli {
                member_name: "agy".into(),
                terminal: None,
                native_session_id: None,
                started_at: 0,
            },
        });
        sess_a.tabs.push(WorkspaceTab {
            id: 2,
            title: "other.rs".into(),
            kind: TabKind::Diff {
                work_dir: "/tmp".into(),
                rel_path: "other.rs".into(),
                raw_diff: String::new(),
                lines: Vec::new(),
            },
        });
        sess_a.tabs.push(WorkspaceTab {
            id: 3,
            title: "opened.rs".into(),
            kind: TabKind::Diff {
                work_dir: "/tmp".into(),
                rel_path: "opened.rs".into(),
                raw_diff: String::new(),
                lines: Vec::new(),
            },
        });
        // Terminal stays on left (0), opened file on right (tab id 3 -> index 2)
        sess_a.active_index = 0;
        sess_a.split_right_tab_id = Some(3);
        assert_eq!(sess_a.resolved_split_right_index(), Some(2));

        // Another session B remains completely unaffected (local split state!)
        let mut sess_b = SessionTabSet::default();
        sess_b.tabs.push(WorkspaceTab {
            id: 10,
            title: "@coord".into(),
            kind: TabKind::AgentCli {
                member_name: "coord".into(),
                terminal: None,
                native_session_id: None,
                started_at: 0,
            },
        });
        sess_b.tabs.push(WorkspaceTab {
            id: 11,
            title: "readme.md".into(),
            kind: TabKind::Diff {
                work_dir: "/tmp".into(),
                rel_path: "readme.md".into(),
                raw_diff: String::new(),
                lines: Vec::new(),
            },
        });
        assert_eq!(sess_b.resolved_split_right_index(), None);

        // Closing the opened right-split file (id 3) auto-closes split even though 2 tabs remain (no fallback!)
        sess_a.tabs.remove(2);
        assert_eq!(sess_a.tabs.len(), 2);
        assert_eq!(sess_a.resolved_split_right_index(), None);
    }

    #[test]
    fn test_match_unbound_agent_tab_session_id_live_and_restart_fallback() {
        let history = vec![
            AgentHistoryEntry {
                driver: "agy".into(),
                session_id: "conv-other-proj".into(),
                title: "unrelated".into(),
                workspace: "/tmp/other".into(),
                project_name: "other".into(),
                first_ts: 1005,
                last_ts: 1020,
                turn_count: 2,
                ..Default::default()
            },
            AgentHistoryEntry {
                driver: "agy".into(),
                session_id: "conv-already-bound".into(),
                title: "old bound".into(),
                workspace: "/tmp/proj".into(),
                project_name: "proj".into(),
                first_ts: 1002,
                last_ts: 1050,
                turn_count: 4,
                ..Default::default()
            },
            AgentHistoryEntry {
                driver: "agy".into(),
                session_id: "conv-old-active-must-not-hijack".into(),
                title: "days-old active chat".into(),
                workspace: "/tmp/proj".into(),
                project_name: "proj".into(),
                first_ts: 100,
                last_ts: 1006,
                turn_count: 20,
                ..Default::default()
            },
            AgentHistoryEntry {
                driver: "agy".into(),
                session_id: "conv-subdir-must-not-leak".into(),
                title: "child dir chat".into(),
                workspace: "/tmp/proj/sub".into(),
                project_name: "sub".into(),
                first_ts: 1001,
                last_ts: 1008,
                turn_count: 1,
                ..Default::default()
            },
            AgentHistoryEntry {
                driver: "agy".into(),
                session_id: "conv-fresh-live".into(),
                title: "new chat".into(),
                workspace: "/tmp/proj".into(),
                project_name: "proj".into(),
                first_ts: 1004,
                last_ts: 1010,
                turn_count: 1,
                ..Default::default()
            },
            AgentHistoryEntry {
                driver: "agy".into(),
                session_id: "conv-legacy-resume".into(),
                title: "/resume previous task".into(),
                workspace: "/tmp/proj".into(),
                project_name: "proj".into(),
                first_ts: 500,
                last_ts: 800,
                turn_count: 6,
                ..Default::default()
            },
        ];

        let mut bound = HashSet::new();
        bound.insert("conv-already-bound".to_string());

        // Live binding ignores other project, already-bound, days-old active chat (despite fresh last_ts!),
        // and child subdirectory chat — binds ONLY the genuinely fresh conversation in exact work_dir.
        let live = match_unbound_agent_tab_session_id(
            "antigravity",
            "/tmp/proj",
            1000,
            "Antigravity",
            false,
            &bound,
            &history,
        )
        .expect("should bind live session");
        assert_eq!(live.session_id, "conv-fresh-live");

        // When no freshly-created conversation exists, live matching must return None (NEVER hijack old active chat).
        bound.insert("conv-fresh-live".to_string());
        let none_live = match_unbound_agent_tab_session_id(
            "antigravity",
            "/tmp/proj",
            1000,
            "Antigravity",
            false,
            &bound,
            &history,
        );
        assert!(none_live.is_none(), "must never hijack days-old active chat via last_ts");

        // Restart fallback for legacy tab `"Antigravity · /resume"` prefers matching title hint!
        let legacy = match_unbound_agent_tab_session_id(
            "agy",
            "/tmp/proj",
            0,
            "Antigravity · /resume",
            true,
            &bound,
            &history,
        )
        .expect("should recover legacy resumed session");
        assert_eq!(legacy.session_id, "conv-legacy-resume");
    }

    #[test]
    fn test_dual_pane_independent_tab_groups_and_notif_cstr_sanitize() {
        let mut set = SessionTabSet::default();
        for (id, title) in [(1, "@agy"), (2, "a.png"), (3, "b.rs")] {
            set.tabs.push(WorkspaceTab {
                id,
                title: title.into(),
                kind: TabKind::Diff {
                    work_dir: "/tmp".into(),
                    rel_path: title.into(),
                    raw_diff: String::new(),
                    lines: Vec::new(),
                },
            });
        }
        set.primary_active_tab_id = Some(1);
        set.assign_tab_to_secondary(2, false);
        set.assign_tab_to_secondary(3, true);
        assert_eq!(set.primary_tab_indices(), vec![0]);
        assert_eq!(set.secondary_tab_indices(), vec![1, 2]);
        assert_eq!(set.resolved_primary_index(), Some(0));
        assert_eq!(set.resolved_split_right_index(), Some(2));

        // Closing one right-pane tab switches right pane to remaining right-pane tab (id 2 -> idx 1).
        set.tabs.remove(2);
        set.secondary_tab_ids.remove(&3);
        set.split_right_tab_id = None;
        set.rebalance_pane_groups();
        assert_eq!(set.secondary_tab_indices(), vec![1]);
        assert_eq!(set.resolved_split_right_index(), Some(1));

        // Closing the last right-pane tab auto-collapses the right split pane.
        set.tabs.remove(1);
        set.secondary_tab_ids.remove(&2);
        set.split_right_tab_id = None;
        set.rebalance_pane_groups();
        assert!(set.secondary_tab_indices().is_empty());
        assert_eq!(set.resolved_split_right_index(), None);

        // NUL-byte sanitization for native macOS notification CString
        let clean = sanitize_notif_cstr("Hive\0通知\0测试");
        assert_eq!(clean.to_str().unwrap(), "Hive通知测试");
    }

    #[test]
    fn test_cmd_w_closes_right_split_preview_and_protects_left_terminal() {
        let mut set = SessionTabSet::default();
        set.tabs.push(WorkspaceTab {
            id: 1,
            title: "@agy".into(),
            kind: TabKind::AgentCli {
                member_name: "agy".into(),
                terminal: None,
                native_session_id: None,
                started_at: 0,
            },
        });
        set.tabs.push(WorkspaceTab {
            id: 2,
            title: "report.md".into(),
            kind: TabKind::Diff {
                work_dir: "/tmp".into(),
                rel_path: "report.md".into(),
                raw_diff: String::new(),
                lines: Vec::new(),
            },
        });
        set.primary_active_tab_id = Some(1);
        // Hyperlink opens right preview with secondary focus active
        set.assign_tab_to_secondary(2, true);
        assert_eq!(set.resolve_cmd_w_target_index(false), Some(1));

        // Even if user clicks back into left terminal while right preview stays open,
        // Cmd+W still closes the right preview tab instead of killing the left Agent CLI!
        set.focused_pane_is_secondary = false;
        set.rebalance_pane_groups();
        assert_eq!(set.resolve_cmd_w_target_index(false), Some(1));

        // Closing right preview collapses split back to left terminal
        set.tabs.remove(1);
        set.secondary_tab_ids.remove(&2);
        set.split_right_tab_id = None;
        set.rebalance_pane_groups();
        assert_eq!(set.resolved_split_right_index(), None);
        assert_eq!(set.resolve_cmd_w_target_index(false), Some(0));

        // When BOTH sides are terminals (e.g. split terminal right), Cmd+W strictly follows focused pane
        let mut two_terms = SessionTabSet::default();
        two_terms.tabs.push(WorkspaceTab {
            id: 10,
            title: "@agy".into(),
            kind: TabKind::AgentCli {
                member_name: "agy".into(),
                terminal: None,
                native_session_id: None,
                started_at: 0,
            },
        });
        two_terms.tabs.push(WorkspaceTab {
            id: 11,
            title: "@codex".into(),
            kind: TabKind::AgentCli {
                member_name: "codex".into(),
                terminal: None,
                native_session_id: None,
                started_at: 0,
            },
        });
        two_terms.primary_active_tab_id = Some(10);
        two_terms.assign_tab_to_secondary(11, false);
        assert_eq!(two_terms.resolve_cmd_w_target_index(false), Some(0));
        assert_eq!(two_terms.resolve_cmd_w_target_index(true), Some(1));
        two_terms.focused_pane_is_secondary = true;
        assert_eq!(two_terms.resolve_cmd_w_target_index(false), Some(1));
    }

    #[test]
    fn test_diff_review_target_lock_resolution_and_board_title_fallback() {
        let mk = |name: &str, role: &str, primary_repo: &str| Member {
            session_id: "hs_1".into(),
            name: name.into(),
            role: role.into(),
            driver: "codex".into(),
            workspace_mode: "worktree".into(),
            primary_repo: primary_repo.into(),
            state: "waiting".into(),
            ..Default::default()
        };

        let members = vec![
            mk("coord", "coordinator", ""),
            mk("mon", "monitor", ""),
            mk("py-worker", "worker", "backend-py"),
            mk("ver", "verifier", "ios-app"),
        ];
        let lease = WriteLease {
            session_id: "hs_1".into(),
            repo_root: "/repo/backend-py".into(),
            owner_member: "py-worker".into(),
            status: "active".into(),
            ..Default::default()
        };

        // When active_member is @coord (cannot hold write lock), default MUST skip @coord and select lockable worker.
        assert_eq!(
            resolve_diff_review_target(&members, Some(&lease), "", "coord"),
            "py-worker"
        );
        // When active_member is a lockable verifier, prefer active_member.
        assert_eq!(
            resolve_diff_review_target(&members, Some(&lease), "", "ver"),
            "ver"
        );
        // When user explicitly selected @coord via target chip, honor it, and lock_to MUST degrade to "keep"!
        assert_eq!(
            resolve_diff_review_target(&members, Some(&lease), "coord", "py-worker"),
            "coord"
        );
        assert_eq!(
            resolve_diff_review_lock_params(&members, "coord"),
            ("keep".to_string(), String::new())
        );
        assert_eq!(
            resolve_diff_review_lock_params(&members, "mon"),
            ("keep".to_string(), String::new())
        );
        // Lockable multi-repo worker carries both lock_to and lock_repo = primary_repo.
        assert_eq!(
            resolve_diff_review_lock_params(&members, "py-worker"),
            ("py-worker".to_string(), "backend-py".to_string())
        );
        // Solo session with only @coord falls back to @coord with lock_to="keep".
        let solo = vec![mk("coord", "coordinator", "")];
        assert_eq!(resolve_diff_review_target(&solo, None, "", "coord"), "coord");
        assert_eq!(
            resolve_diff_review_lock_params(&solo, "coord"),
            ("keep".to_string(), String::new())
        );

        // Optional board title fallback (prevents backend "post title is required").
        assert_eq!(
            resolve_board_post_title("显式标题", "正文第一行", "PROGRESS"),
            "显式标题"
        );
        assert_eq!(
            resolve_board_post_title("   ", "\n  正在跑全量回归测试  \n第二行", "PROGRESS"),
            "正在跑全量回归测试"
        );
        let long_cjk = "一二三四五六七八九十".repeat(6);
        let truncated = resolve_board_post_title("", &long_cjk, "HUMAN_STEER");
        assert!(truncated.ends_with('…'));
        assert_eq!(truncated.chars().count(), 49); // 48 chars + ellipsis
        assert_eq!(resolve_board_post_title("", "   \n  ", "PROGRESS"), "[PROGRESS]");
    }

    #[test]
    fn test_detect_project_linked_worktrees_protects_main_repo() {
        let tmp = tempfile::tempdir().unwrap();
        let main_repo = tmp.path().join("main-app");
        std::fs::create_dir_all(&main_repo).unwrap();
        for args in [
            vec!["init", "-b", "main"],
            vec!["config", "user.email", "t@example.com"],
            vec!["config", "user.name", "Tester"],
        ] {
            let st = std::process::Command::new("git")
                .args(&args)
                .current_dir(&main_repo)
                .status()
                .unwrap();
            assert!(st.success());
        }
        std::fs::write(main_repo.join("README.md"), "hi\n").unwrap();
        for args in [vec!["add", "."], vec!["commit", "-m", "init"]] {
            let st = std::process::Command::new("git")
                .args(&args)
                .current_dir(&main_repo)
                .status()
                .unwrap();
            assert!(st.success());
        }

        // Main repo (.git directory) must NEVER be detected as deletable linked worktree!
        let main_info = detect_project_linked_worktrees(main_repo.to_str().unwrap());
        assert!(!main_info.has_worktrees());

        // Single-repo linked worktree must be detected cleanly.
        let single_wt = tmp.path().join("single-wt");
        let st = std::process::Command::new("git")
            .args([
                "-C",
                main_repo.to_str().unwrap(),
                "worktree",
                "add",
                "-b",
                "feat/single",
                single_wt.to_str().unwrap(),
            ])
            .status()
            .unwrap();
        assert!(st.success());
        let single_info = detect_project_linked_worktrees(single_wt.to_str().unwrap());
        assert_eq!(single_info.entries.len(), 1);
        assert!(!single_info.is_outer_container);
        assert!(!single_info.entries[0].is_dirty);

        // Multi-repo outer folder containing one linked worktree + one plain main repo:
        // ONLY the linked worktree is listed; the main repo folder is strictly excluded.
        let multi_dir = tmp.path().join("multi-ws");
        std::fs::create_dir_all(&multi_dir).unwrap();
        let child_wt = multi_dir.join("app-wt");
        let st2 = std::process::Command::new("git")
            .args([
                "-C",
                main_repo.to_str().unwrap(),
                "worktree",
                "add",
                "-b",
                "feat/multi",
                child_wt.to_str().unwrap(),
            ])
            .status()
            .unwrap();
        assert!(st2.success());
        std::fs::write(child_wt.join("dirty.txt"), "uncommitted\n").unwrap();

        let child_main = multi_dir.join("nested-main");
        std::fs::create_dir_all(&child_main).unwrap();
        let _ = std::process::Command::new("git")
            .args(["init", "-b", "main"])
            .current_dir(&child_main)
            .status();

        let multi_info = detect_project_linked_worktrees(multi_dir.to_str().unwrap());
        assert!(multi_info.is_outer_container);
        assert_eq!(multi_info.entries.len(), 1);
        assert_eq!(multi_info.entries[0].name, "app-wt");
        assert!(multi_info.entries[0].is_dirty);

        // Cleanup removes only linked worktree and preserves nested-main (non-empty outer dir kept).
        let (removed, errs) = cleanup_linked_worktrees(multi_dir.to_str().unwrap(), &multi_info);
        assert_eq!(removed, 1);
        assert!(errs.is_empty());
        assert!(!child_wt.exists());
        assert!(child_main.exists());
    }

    #[test]
    fn test_parse_decision_options_input_markers_and_delimiters() {
        let opts = parse_decision_options_input("方案A*, 方案B | 方案C(推荐)，方案D（推荐）");
        assert_eq!(opts.len(), 4);
        assert_eq!(opts[0].id, "opt_1");
        assert_eq!(opts[0].label, "方案A");
        assert!(opts[0].recommended);

        assert_eq!(opts[1].id, "opt_2");
        assert_eq!(opts[1].label, "方案B");
        assert!(!opts[1].recommended);

        assert_eq!(opts[2].id, "opt_3");
        assert_eq!(opts[2].label, "方案C");
        assert!(opts[2].recommended);

        assert_eq!(opts[3].id, "opt_4");
        assert_eq!(opts[3].label, "方案D");
        assert!(opts[3].recommended);

        // Handles combined markers, English marker, fullwidth star, and blank entries cleanly.
        let opts2 = parse_decision_options_input(" , 灰度发布(Recommended)* | 全量发布＊ | ");
        assert_eq!(opts2.len(), 2);
        assert_eq!(opts2[0].label, "灰度发布");
        assert!(opts2[0].recommended);
        assert_eq!(opts2[1].label, "全量发布");
        assert!(opts2[1].recommended);

        assert!(parse_decision_options_input("   , | \n ").is_empty());
    }

    #[test]
    fn test_build_plan_thread_from_form_validation_and_deps_parsing() {
        let existing = vec![
            PlanThread {
                id: "t1".into(),
                name: "底座接口".into(),
                status: "done".into(),
                ..Default::default()
            },
            PlanThread {
                id: "t2".into(),
                name: "鉴权中间件".into(),
                status: "in_progress".into(),
                ..Default::default()
            },
        ];

        // Blank name rejected
        assert!(build_plan_thread_from_form(&existing, "", "   ", "coder", "", "").is_err());

        // Duplicate manual ID rejected (case-insensitive)
        assert!(build_plan_thread_from_form(&existing, "T1", "重复", "coder", "", "").is_err());

        // Auto ID generation + @owner trim + deps dedup & self-filter
        let th = build_plan_thread_from_form(
            &existing,
            "",
            "前端联调",
            " @frontend ",
            "t1, t2，t1 t3",
            "完成 UI 联调与单测",
        )
        .unwrap();
        assert_eq!(th.id, "t3");
        assert_eq!(th.name, "前端联调");
        assert_eq!(th.owner, "frontend");
        assert_eq!(th.status, "pending");
        assert_eq!(th.deps, vec!["t1", "t2"]);
        assert_eq!(th.deliverable, "完成 UI 联调与单测");
    }

    #[test]
    fn test_merge_team_templates_with_fallbacks() {
        let fallback = merge_team_templates_with_fallbacks(Vec::new());
        assert_eq!(fallback.len(), 4);
        assert!(fallback.iter().any(|t| t.id == "multirepo-cooperative"));
        assert!(fallback.iter().any(|t| t.id == "fullstack-redblue"));
        assert!(fallback.iter().any(|t| t.id == "writing-editorial"));
        assert!(fallback.iter().any(|t| t.id == "research-synthesis"));

        let custom = vec![TeamTemplateDto {
            id: "my-custom".into(),
            name: "自定义组".into(),
            mode: "team".into(),
            ..Default::default()
        }];
        let merged = merge_team_templates_with_fallbacks(custom);
        assert_eq!(merged.len(), 1);
        assert_eq!(merged[0].id, "my-custom");
    }

    #[test]
    fn test_post_silent_reset_and_decision_toast_semantics() {
        assert!(default_post_silent_for_type("PROGRESS"));
        assert!(default_post_silent_for_type("progress"));
        assert!(!default_post_silent_for_type("QUESTION"));
        assert!(!default_post_silent_for_type("DECISION"));
        assert!(!default_post_silent_for_type("HUMAN_STEER"));
        assert!(!default_post_silent_for_type("REVIEW"));

        assert_eq!(
            board_post_sent_toast(true, false),
            "已发起决策卡并通知相关角色"
        );
        assert_eq!(
            board_post_sent_toast(true, true),
            "已静默发起决策卡（不触发唤醒与外部通知）"
        );
        assert_eq!(
            board_post_sent_toast(false, true),
            "已发送静默留言（不触发唤醒）"
        );
        assert_eq!(
            board_post_sent_toast(false, false),
            "已发送 @human 留言并通知相关角色"
        );
    }

    #[test]
    fn test_compute_effective_panel_widths_unbounded_drag_and_min_guards() {
        // Wide 1728px display: right panel dragged freely to 900px must NOT be capped at 520px!
        let (l1, r1) = compute_effective_panel_widths(1728.0, 280.0, false, 900.0, false);
        assert_eq!(l1, 280.0);
        assert_eq!(r1, 900.0);
        assert!(1728.0 - APP_RAIL_WIDTH - l1 - r1 >= crate::theme::MIN_CENTER_STAGE_WIDTH);

        // Narrow 900px window: shrinks excess right/left width while preserving minimums & center >= 320px.
        let (l2, r2) = compute_effective_panel_widths(900.0, 320.0, false, 700.0, false);
        assert!(l2 >= crate::theme::MIN_LEFT_SIDEBAR_WIDTH);
        assert!(r2 >= crate::theme::MIN_RIGHT_INSPECTOR_WIDTH);
        assert!(900.0 - APP_RAIL_WIDTH - l2 - r2 >= crate::theme::MIN_CENTER_STAGE_WIDTH - 0.5);

        // Collapsed left rail frees extra width for wide right panel.
        let (_l3, r3) = compute_effective_panel_widths(1440.0, 280.0, true, 1020.0, false);
        assert_eq!(r3, 1020.0);
    }

    #[test]
    fn test_format_agent_notification_title_matches_project_session_agent_layout() {
        assert_eq!(
            format_agent_notification_title("skj-polymarket", "V14研发", "@coord", "已完成"),
            "skj-polymarket/V14研发 - @coord 已完成"
        );
        assert_eq!(
            format_agent_notification_title("skj-hive", "main", "Antigravity", "等待确认"),
            "skj-hive/main - Antigravity 等待确认"
        );
        assert_eq!(
            format_agent_notification_title("skj-hive", "main", "@gpt", ""),
            "skj-hive/main - @gpt"
        );
        assert_eq!(
            format_agent_notification_title("", "", "", "待处理"),
            "Hive/default - Agent 待处理"
        );
    }

    #[test]
    fn test_reorder_items_by_edge_before_after_and_noop() {
        let mut list = vec!["a", "b", "c", "d"];
        // Move "a" after "c" -> ["b", "c", "a", "d"]
        assert!(reorder_items_by_edge(
            &mut list,
            "a",
            "c",
            DropEdge::After,
            |s, id| *s == id,
        ));
        assert_eq!(list, vec!["b", "c", "a", "d"]);

        // Move "d" before "b" -> ["d", "b", "c", "a"]
        assert!(reorder_items_by_edge(
            &mut list,
            "d",
            "b",
            DropEdge::Before,
            |s, id| *s == id,
        ));
        assert_eq!(list, vec!["d", "b", "c", "a"]);

        // Adjacent no-op: "d" before "b" is already in place
        assert!(!reorder_items_by_edge(
            &mut list,
            "d",
            "b",
            DropEdge::Before,
            |s, id| *s == id,
        ));
        // Adjacent no-op: "b" after "d" is already in place
        assert!(!reorder_items_by_edge(
            &mut list,
            "b",
            "d",
            DropEdge::After,
            |s, id| *s == id,
        ));
        // Self target returns false
        assert!(!reorder_items_by_edge(
            &mut list,
            "c",
            "c",
            DropEdge::Before,
            |s, id| *s == id,
        ));
        assert_eq!(list, vec!["d", "b", "c", "a"]);
    }

    #[test]
    fn test_sidebar_drop_target_enforces_strict_same_scope_isolation() {
        let mk_box = |scope: SidebarReorderScope, id: &str, top: f32, height: f32| SidebarRowHitbox {
            scope,
            item_id: id.to_string(),
            bounds: Bounds::new(
                point(px(40.0), px(top)),
                gpui::size(px(220.0), px(height)),
            ),
        };
        let hitboxes = vec![
            mk_box(SidebarReorderScope::ProjectGroups, "g1", 80.0, 26.0),
            mk_box(
                SidebarReorderScope::ProjectsInGroup {
                    group_id: "g1".into(),
                },
                "/repo/a",
                110.0,
                28.0,
            ),
            mk_box(
                SidebarReorderScope::ProjectsInGroup {
                    group_id: "g1".into(),
                },
                "/repo/b",
                142.0,
                28.0,
            ),
            mk_box(
                SidebarReorderScope::SessionsInProject {
                    project_root: "/repo/a".into(),
                },
                "s1",
                174.0,
                34.0,
            ),
            mk_box(
                SidebarReorderScope::SessionsInProject {
                    project_root: "/repo/a".into(),
                },
                "s2",
                212.0,
                34.0,
            ),
            mk_box(SidebarReorderScope::ProjectGroups, "g2", 260.0, 26.0),
            mk_box(
                SidebarReorderScope::ProjectsInGroup {
                    group_id: "g2".into(),
                },
                "/repo/c",
                290.0,
                28.0,
            ),
            mk_box(SidebarReorderScope::UngroupedProjects, "/repo/u1", 340.0, 28.0),
            mk_box(SidebarReorderScope::UngroupedProjects, "/repo/u2", 372.0, 28.0),
        ];

        // Same-group project reorder succeeds (upper half -> Before, lower half -> After)
        let scope_g1 = SidebarReorderScope::ProjectsInGroup {
            group_id: "g1".into(),
        };
        assert_eq!(
            compute_sidebar_drop_target_from_hitboxes(
                &hitboxes,
                &scope_g1,
                "/repo/a",
                point(px(120.0), px(148.0)),
            ),
            Some(("/repo/b".to_string(), DropEdge::Before))
        );
        assert_eq!(
            compute_sidebar_drop_target_from_hitboxes(
                &hitboxes,
                &scope_g1,
                "/repo/a",
                point(px(120.0), px(164.0)),
            ),
            Some(("/repo/b".to_string(), DropEdge::After))
        );

        // Cross-group drag: dragging g1 project over g2 project or ungrouped project is rejected
        assert_eq!(
            compute_sidebar_drop_target_from_hitboxes(
                &hitboxes,
                &scope_g1,
                "/repo/a",
                point(px(120.0), px(300.0)),
            ),
            None
        );
        assert_eq!(
            compute_sidebar_drop_target_from_hitboxes(
                &hitboxes,
                &scope_g1,
                "/repo/a",
                point(px(120.0), px(350.0)),
            ),
            None
        );

        // Cross-level drag: dragging a Session over a ProjectGroup or another project is rejected
        let scope_sess_a = SidebarReorderScope::SessionsInProject {
            project_root: "/repo/a".into(),
        };
        assert_eq!(
            compute_sidebar_drop_target_from_hitboxes(
                &hitboxes,
                &scope_sess_a,
                "s1",
                point(px(120.0), px(90.0)),
            ),
            None
        );
        assert_eq!(
            compute_sidebar_drop_target_from_hitboxes(
                &hitboxes,
                &scope_sess_a,
                "s1",
                point(px(120.0), px(220.0)),
            ),
            Some(("s2".to_string(), DropEdge::Before))
        );

        // Single-item group cannot produce any drop target
        let scope_g2 = SidebarReorderScope::ProjectsInGroup {
            group_id: "g2".into(),
        };
        assert_eq!(
            compute_sidebar_drop_target_from_hitboxes(
                &hitboxes,
                &scope_g2,
                "/repo/c",
                point(px(120.0), px(300.0)),
            ),
            None
        );
    }

    #[test]
    fn test_session_id_resolution_helpers() {
        let mut lead = Member::default();
        lead.name = "agy".into();
        lead.role = "coordinator".into();
        lead.native_session_id = "  conv-uuid-1234  ".into();

        let mut worker = Member::default();
        worker.name = "builder".into();
        worker.role = "worker".into();
        worker.native_session_id = "   ".into();

        let members = vec![worker.clone(), lead.clone()];
        assert_eq!(
            find_member_native_session_id_in_slice(&members, "agy"),
            Some("conv-uuid-1234".to_string())
        );
        assert_eq!(
            find_member_native_session_id_in_slice(&members, "builder"),
            None
        );
        assert_eq!(select_solo_lead_member_name(&members), "agy");
        assert_eq!(select_solo_lead_member_name(&[]), "coord");

        let saved_tabs = vec![
            SavedTabDescriptor::Agent {
                member_name: "builder".into(),
                was_live: true,
                native_session_id: Some(" codex-sess-99 ".into()),
                pty_id: None,
            },
            SavedTabDescriptor::Shell {
                title: "Claude".into(),
                work_dir: "/repo".into(),
                agent_driver: Some("claude".into()),
                native_session_id: Some(" claude-uuid-77 ".into()),
                pty_id: None,
                tab_uid: None,
            },
            SavedTabDescriptor::Shell {
                title: "Empty".into(),
                work_dir: "/repo".into(),
                agent_driver: Some("agy".into()),
                native_session_id: Some("   ".into()),
                pty_id: None,
                tab_uid: None,
            },
        ];
        assert_eq!(
            find_saved_member_native_session_id(&saved_tabs, "builder"),
            Some("codex-sess-99".to_string())
        );
        assert_eq!(
            find_saved_member_native_session_id(&saved_tabs, "scout"),
            None
        );
        assert_eq!(
            find_saved_mounted_agent_native_session_id(&saved_tabs, 1),
            Some("claude-uuid-77".to_string())
        );
        assert_eq!(
            find_saved_mounted_agent_native_session_id(&saved_tabs, 2),
            None
        );
        assert_eq!(
            find_saved_mounted_agent_native_session_id(&saved_tabs, 99),
            None
        );
    }

    #[test]
    fn test_tab_drop_target_horizontal_before_after_and_noop() {
        let mk_hb = |tab_id: u64, is_secondary_pane: bool, left: f32, width: f32| TabHitbox {
            tab_id,
            is_secondary_pane,
            bounds: Bounds::new(
                point(px(left), px(6.0)),
                gpui::size(px(width), px(24.0)),
            ),
        };
        let hitboxes = vec![
            mk_hb(1, false, 100.0, 100.0), // [100, 200]
            mk_hb(2, false, 204.0, 100.0), // [204, 304]
            mk_hb(3, false, 308.0, 100.0), // [308, 408]
        ];

        // Drag tab 1 to right half of tab 2 -> After tab 2
        assert_eq!(
            compute_tab_drop_target_from_hitboxes(&hitboxes, 1, false, point(px(280.0), px(18.0))),
            Some(TabDropTarget {
                target_tab_id: 2,
                target_is_secondary: false,
                edge: DropEdge::After,
            })
        );

        // Drag tab 1 to left half of tab 2 -> no-op (tab 1 is already immediately before tab 2)
        assert_eq!(
            compute_tab_drop_target_from_hitboxes(&hitboxes, 1, false, point(px(220.0), px(18.0))),
            None
        );

        // Drag tab 3 past the left edge of tab 1 -> snaps to Before tab 1
        assert_eq!(
            compute_tab_drop_target_from_hitboxes(&hitboxes, 3, false, point(px(60.0), px(18.0))),
            Some(TabDropTarget {
                target_tab_id: 1,
                target_is_secondary: false,
                edge: DropEdge::Before,
            })
        );

        // Drag tab 1 past the right edge of tab 3 -> snaps to After tab 3
        assert_eq!(
            compute_tab_drop_target_from_hitboxes(&hitboxes, 1, false, point(px(460.0), px(18.0))),
            Some(TabDropTarget {
                target_tab_id: 3,
                target_is_secondary: false,
                edge: DropEdge::After,
            })
        );

        // Drag far below the tab strip -> cancels target
        assert_eq!(
            compute_tab_drop_target_from_hitboxes(&hitboxes, 1, false, point(px(350.0), px(140.0))),
            None
        );
    }

    #[test]
    fn test_tab_drop_target_across_split_panes() {
        let mk_hb = |tab_id: u64, is_secondary_pane: bool, left: f32, width: f32| TabHitbox {
            tab_id,
            is_secondary_pane,
            bounds: Bounds::new(
                point(px(left), px(6.0)),
                gpui::size(px(width), px(24.0)),
            ),
        };
        let hitboxes = vec![
            mk_hb(1, false, 100.0, 100.0),
            mk_hb(2, false, 204.0, 100.0),
            mk_hb(3, true, 620.0, 100.0),
        ];

        // Drag primary tab 1 onto secondary tab 3 (right half) -> cross-pane target allowed even if secondary has 1 tab
        assert_eq!(
            compute_tab_drop_target_from_hitboxes(&hitboxes, 1, false, point(px(690.0), px(18.0))),
            Some(TabDropTarget {
                target_tab_id: 3,
                target_is_secondary: true,
                edge: DropEdge::After,
            })
        );
    }

    #[test]
    fn test_reorder_session_tab_same_pane_and_cross_pane() {
        let mk_tab = |id: u64, title: &str| WorkspaceTab {
            id,
            title: title.to_string(),
            kind: TabKind::Diff {
                work_dir: "/repo".to_string(),
                rel_path: format!("{title}.rs"),
                raw_diff: String::new(),
                lines: Vec::new(),
            },
        };
        let mut set = SessionTabSet::default();
        set.tabs = vec![mk_tab(1, "a"), mk_tab(2, "b"), mk_tab(3, "c")];
        set.active_index = 0;
        set.primary_active_tab_id = Some(1);

        // Move tab 1 after tab 3 -> order becomes [2, 3, 1], active_index tracks tab 1 -> 2
        assert!(reorder_session_tab_in_set(
            &mut set,
            1,
            TabDropTarget {
                target_tab_id: 3,
                target_is_secondary: false,
                edge: DropEdge::After,
            }
        ));
        let ids: Vec<u64> = set.tabs.iter().map(|t| t.id).collect();
        assert_eq!(ids, vec![2, 3, 1]);
        assert_eq!(set.active_index, 2);
        assert_eq!(set.primary_active_tab_id, Some(1));

        // Open right split with tab 3, then drag tab 1 into secondary before tab 3
        set.secondary_tab_ids.insert(3);
        set.split_right_tab_id = Some(3);
        assert!(reorder_session_tab_in_set(
            &mut set,
            1,
            TabDropTarget {
                target_tab_id: 3,
                target_is_secondary: true,
                edge: DropEdge::Before,
            }
        ));
        assert!(set.secondary_tab_ids.contains(&1));
        assert!(set.secondary_tab_ids.contains(&3));
        assert_eq!(set.split_right_tab_id, Some(1));
        assert!(set.focused_pane_is_secondary);
        let sec_ids: Vec<u64> = set
            .secondary_tab_indices()
            .into_iter()
            .map(|i| set.tabs[i].id)
            .collect();
        assert_eq!(sec_ids, vec![1, 3]);
    }

    #[test]
    fn test_notification_route_encode_decode_and_tab_resolution() {
        let route = NotificationRoute {
            session_id: "hs_20261231_4afca2".to_string(),
            tab_id: Some(42),
            member_name: Some("coord".to_string()),
            tab_title: Some("@coord".to_string()),
            project_root: Some("/repo/loopi-cover".to_string()),
            open_board: true,
        };
        let encoded = encode_notification_route(&route);
        assert!(encoded.starts_with(NOTIF_ROUTE_PREFIX));
        assert_eq!(decode_notification_route(&encoded), Some(route.clone()));
        assert_eq!(decode_notification_route("not-a-hive-route"), None);

        // Verify pending notification click queue round-trip.
        push_pending_notification_click(route.clone());
        assert!(has_pending_notification_clicks());
        assert_eq!(take_pending_notification_click(), Some(route.clone()));

        // Verify tab resolution priority: tab_id -> member_name -> tab_title.
        let mut set = SessionTabSet::default();
        set.tabs.push(WorkspaceTab {
            id: 10,
            title: "@coord".to_string(),
            kind: TabKind::AgentCli {
                member_name: "coord".to_string(),
                terminal: None,
                native_session_id: None,
                started_at: 0,
            },
        });
        set.tabs.push(WorkspaceTab {
            id: 20,
            title: "Antigravity · 主控".to_string(),
            kind: TabKind::Diff {
                work_dir: "/repo".to_string(),
                rel_path: "a.rs".to_string(),
                raw_diff: String::new(),
                lines: Vec::new(),
            },
        });
        // 1. Exact tab_id match wins
        assert_eq!(
            resolve_notification_tab_index(
                &set,
                &NotificationRoute {
                    tab_id: Some(20),
                    member_name: Some("coord".to_string()),
                    ..Default::default()
                }
            ),
            Some(1)
        );
        // 2. Stale tab_id after restart falls back to member_name
        assert_eq!(
            resolve_notification_tab_index(
                &set,
                &NotificationRoute {
                    tab_id: Some(999),
                    member_name: Some("coord".to_string()),
                    ..Default::default()
                }
            ),
            Some(0)
        );
        // 3. Standalone mounted agent tab falls back to tab_title when tab_id changes after restart
        assert_eq!(
            resolve_notification_tab_index(
                &set,
                &NotificationRoute {
                    tab_id: Some(888),
                    member_name: None,
                    tab_title: Some("Antigravity · 主控".to_string()),
                    ..Default::default()
                }
            ),
            Some(1)
        );
    }
}

pub(crate) fn find_member_native_session_id_in_slice(
    members: &[Member],
    member_name: &str,
) -> Option<String> {
    members
        .iter()
        .find(|m| m.name == member_name)
        .map(|m| m.native_session_id.trim())
        .filter(|s| !s.is_empty())
        .map(ToOwned::to_owned)
}

pub(crate) fn find_saved_member_native_session_id(
    tabs: &[SavedTabDescriptor],
    member_name: &str,
) -> Option<String> {
    tabs.iter().find_map(|desc| match desc {
        SavedTabDescriptor::Agent {
            member_name: m,
            native_session_id: Some(nid),
            ..
        } if m == member_name => {
            let trimmed = nid.trim();
            (!trimmed.is_empty()).then(|| trimmed.to_string())
        }
        _ => None,
    })
}

pub(crate) fn find_saved_mounted_agent_native_session_id(
    tabs: &[SavedTabDescriptor],
    saved_idx: usize,
) -> Option<String> {
    match tabs.get(saved_idx) {
        Some(SavedTabDescriptor::Shell {
            native_session_id: Some(nid),
            ..
        }) => {
            let trimmed = nid.trim();
            (!trimmed.is_empty()).then(|| trimmed.to_string())
        }
        _ => None,
    }
}

pub(crate) fn select_solo_lead_member_name(members: &[Member]) -> String {
    members
        .iter()
        .find(|m| m.is_coord())
        .or_else(|| members.iter().find(|m| !m.is_retired() && !m.is_ephemeral()))
        .or_else(|| members.iter().find(|m| !m.is_retired()))
        .or_else(|| members.first())
        .map(|m| m.name.clone())
        .unwrap_or_else(|| "coord".to_string())
}
