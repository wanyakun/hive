use std::collections::{BTreeMap, HashSet};
use std::collections::hash_map::DefaultHasher;
use std::hash::{Hash, Hasher};
use std::path::{Path, PathBuf};
use std::sync::Arc;

use gpui::{
    ClipboardItem, Context, CursorStyle, Focusable, FontWeight, Hsla, IntoElement, MouseButton,
    MouseDownEvent, SharedString, Window, anchored, canvas, deferred, div, point, prelude::*, px,
    relative,
};

use crate::agent_catalog::{agent_display_name, build_agent_resume_command, discover_all_agents};
use crate::agent_history::{
    AgentHistoryEntry, HistoryGroupBy, HistoryScope, HistoryScopeContext,
    filter_agent_history_multi, history_entry_key, history_time_bucket, path_is_within_root,
    paths_refer_same_dir,
};
use crate::fs_browser::{
    FsTreeEntry, GitChangeItem, build_git_status_map, collapse_single_line, git_commit,
    git_discard_file, git_stage_all, git_stage_file, git_stage_paths, git_unstage_all,
    git_unstage_file, group_git_changed_files, join_abs_path, parent_dir_of, scan_listening_ports,
    split_dir_and_filename,
};
use crate::icons::{UiIcon, agent_brand_icon, ui_icon, ui_tooltip};
use crate::models::{BoardPost, DecisionOption, Session, WriteLease};
use crate::theme::ThemePalette;
use crate::workspace::left_sidebar::format_compact_age;
use crate::workspace::{
    ContextMenuKind, DragSplitter, RightInspectorTab, WorkspaceApp, format_relative_ts,
    parse_decision_options_input, recent_member_turn_events,
};

impl WorkspaceApp {
    /// Renders the 100% full-height single-view right inspector panel.
    /// Tab selection is driven exclusively by the icon group in the right column top header.
    pub fn render_right_inspector(
        &mut self,
        _window: &mut Window,
        cx: &mut Context<Self>,
    ) -> impl IntoElement {
        let p = self.palette;
        let panel: gpui::AnyElement = match self.right_tab {
            RightInspectorTab::Explorer => self.render_explorer_view(cx).into_any_element(),
            RightInspectorTab::SourceControl => {
                self.render_source_control_view(cx).into_any_element()
            }
            RightInspectorTab::AgentHistory => {
                self.render_agent_history_view(cx).into_any_element()
            }
            RightInspectorTab::BoardPlan => self.render_board_plan_view(cx).into_any_element(),
            RightInspectorTab::PortsLive => self.render_ports_live_view(cx).into_any_element(),
        };

        div()
            .flex()
            .flex_col()
            .w_full()
            .flex_1()
            .min_h_0()
            .bg(p.bg_sidebar)
            .overflow_hidden()
            .child(panel)
    }

    // ========================================================================
    // 1. Explorer (100% Full-Height Arbitrary-Depth On-Demand File Tree)
    // ========================================================================

    fn render_explorer_view(&self, cx: &mut Context<Self>) -> gpui::Div {
        let p = self.palette;
        let g = self.git_context.clone();
        let root_dir = if g.work_dir.is_empty() {
            self.current_work_dir()
        } else {
            g.work_dir.clone()
        };
        let folder_name = if !g.folder_name.is_empty() {
            g.folder_name.clone()
        } else {
            Path::new(&root_dir)
                .file_name()
                .map(|s| s.to_string_lossy().to_string())
                .unwrap_or_else(|| root_dir.clone())
        };

        let filter_raw = self.file_filter_input.read(cx).text().to_string();
        let has_filter = !filter_raw.trim().is_empty();
        let filter_active = self.explorer_search_open || has_filter;
        let (git_file_badges, dirty_dirs) = build_workspace_git_status_map(&root_dir, &g);
        let visible_entries: &[FsTreeEntry] = if has_filter {
            &self.fs_search_entries
        } else {
            &self.fs_entries
        };
        let any_expanded = !self.expanded_dirs.is_empty();

        // Single-row minimal worktree header (32px)
        let header = div()
            .flex()
            .items_center()
            .justify_between()
            .gap_1()
            .h(px(32.0))
            .min_h(px(32.0))
            .px_2p5()
            .border_b_1()
            .border_color(p.border)
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .flex_1()
                    .min_w_0()
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(12.5))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(p.text_primary)
                            .truncate()
                            .child(folder_name),
                    )
                    .when(g.is_linked_worktree, |this| {
                        this.child(
                            div()
                                .px_1()
                                .py(px(1.0))
                                .rounded(px(3.0))
                                .bg(p.bg_elevated)
                                .border_1()
                                .border_color(p.border)
                                .text_color(p.text_secondary)
                                .text_size(crate::theme::ui_px(9.5))
                                .font_weight(FontWeight::MEDIUM)
                                .child("WT"),
                        )
                    }),
            )
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap(px(2.0))
                    .child(header_svg_btn(
                        "exp-toggle-search",
                        UiIcon::Search,
                        "过滤工作区文件",
                        filter_active,
                        p,
                        cx.listener(|app, _, window, cx| {
                            app.explorer_search_open = !app.explorer_search_open;
                            if app.explorer_search_open {
                                let fh = app.file_filter_input.read(cx).focus_handle(cx);
                                window.focus(&fh, cx);
                            } else {
                                app.file_filter_input.update(cx, |f, cx| f.clear(cx));
                                app.rescan_explorer_entries(cx);
                            }
                            cx.notify();
                        }),
                    ))
                    .child(header_svg_btn(
                        "exp-collapse-all",
                        if any_expanded {
                            UiIcon::CollapseAll
                        } else {
                            UiIcon::ChevronsUpDown
                        },
                        if any_expanded {
                            "折叠全部目录"
                        } else {
                            "展开顶层目录"
                        },
                        false,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            if any_expanded {
                                app.collapse_all_explorer_dirs(cx);
                            } else {
                                app.expand_top_level_explorer_dirs(cx);
                            }
                        }),
                    ))
                    .child(header_svg_btn(
                        "exp-toggle-hidden",
                        if self.show_hidden_files {
                            UiIcon::Eye
                        } else {
                            UiIcon::EyeOff
                        },
                        if self.show_hidden_files {
                            "隐藏点文件"
                        } else {
                            "显示隐藏文件"
                        },
                        self.show_hidden_files,
                        p,
                        cx.listener(|app, _, _, cx| {
                            app.show_hidden_files = !app.show_hidden_files;
                            app.rescan_explorer_entries(cx);
                        }),
                    ))
                    .child(header_svg_btn(
                        "exp-refresh",
                        UiIcon::RefreshCw,
                        "刷新文件树与 Git 状态",
                        false,
                        p,
                        cx.listener(|app, _, _, cx| {
                            app.refresh_git_context_now(cx);
                            app.set_toast("已刷新文件树与 Git 状态", false, cx);
                        }),
                    )),
            );

        // Optional compact filter row (zero vertical cost when collapsed)
        let search_row = if filter_active {
            let match_count = visible_entries.iter().filter(|e| !e.is_dir).count();
            Some(
                div()
                    .flex()
                    .items_center()
                    .gap_1()
                    .px_2()
                    .py_1()
                    .border_b_1()
                    .border_color(p.border)
                    .bg(p.bg_elevated)
                    .child(ui_icon(UiIcon::Search, 12.5, p.text_muted))
                    .child(div().flex_1().min_w_0().child(self.file_filter_input.clone()))
                    .when(has_filter, |this| {
                        this.child(
                            div()
                                .text_size(crate::theme::ui_px(10.5))
                                .text_color(p.text_muted)
                                .child(format!("{match_count}")),
                        )
                    })
                    .child(
                        div()
                            .id("exp-clear-search")
                            .w(px(20.0))
                            .h(px(20.0))
                            .flex()
                            .items_center()
                            .justify_center()
                            .rounded(px(4.0))
                            .cursor(CursorStyle::PointingHand)
                            .hover(move |s| s.bg(p.bg_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.explorer_search_open = false;
                                    app.file_filter_input.update(cx, |f, cx| f.clear(cx));
                                    app.rescan_explorer_entries(cx);
                                }),
                            )
                            .child(ui_icon(UiIcon::X, 12.0, p.text_muted)),
                    ),
            )
        } else {
            None
        };

        let mut tree = div()
            .id("right-explorer-scroll")
            .flex()
            .flex_col()
            .flex_1()
            .min_h_0()
            .overflow_y_scroll()
            .px_1()
            .py_1()
            .gap(px(1.0));

        if visible_entries.is_empty() {
            let empty_hint = if has_filter {
                "没有匹配该过滤条件的文件"
            } else {
                "当前工作区目录为空"
            };
            tree = tree.child(
                div()
                    .px_3()
                    .py_4()
                    .text_size(crate::theme::ui_px(12.0))
                    .text_color(p.text_muted)
                    .child(empty_hint),
            );
        } else {
            for (idx, entry) in visible_entries.iter().enumerate() {
                let is_dir = entry.is_dir;
                let is_expanded = is_dir && (has_filter || self.expanded_dirs.contains(&entry.rel_path));
                let git_badge = if !is_dir {
                    git_file_badges.get(&entry.rel_path).copied()
                } else {
                    None
                };
                let dir_dirty = is_dir && dirty_dirs.contains(&entry.rel_path);

                let name_color = if let Some(gb) = git_badge {
                    gb.color(&p)
                } else if is_dir {
                    if dir_dirty {
                        p.text_primary
                    } else {
                        p.text_secondary
                    }
                } else {
                    p.text_primary
                };

                let row_group: SharedString = format!("exp-row-{idx}").into();
                let rd_open = root_dir.clone();
                let rp_open = entry.rel_path.clone();
                let rd_ctx = root_dir.clone();
                let rp_ctx = entry.rel_path.clone();
                let rd_term = root_dir.clone();
                let rp_term = entry.rel_path.clone();
                let rp_copy_rel = entry.rel_path.clone();
                let rd_copy_abs = root_dir.clone();
                let rp_copy_abs = entry.rel_path.clone();
                let rd_open_btn = root_dir.clone();
                let rp_open_btn = entry.rel_path.clone();

                // Build vertical indent guide rails
                let mut row = div()
                    .id(("exp-node", idx))
                    .group(row_group.clone())
                    .flex()
                    .items_center()
                    .w_full()
                    .h(px(24.0))
                    .min_h(px(24.0))
                    .pl_1()
                    .pr_1p5()
                    .rounded(px(4.0))
                    .cursor(CursorStyle::PointingHand)
                    .hover(move |s| s.bg(p.bg_hover))
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(move |app, _, _, cx| {
                            app.close_context_menu(cx);
                            if is_dir {
                                app.toggle_explorer_dir(rp_open.clone(), cx);
                            } else {
                                app.open_file_tab(rd_open.clone(), rp_open.clone(), cx);
                            }
                        }),
                    )
                    .on_mouse_down(
                        MouseButton::Right,
                        cx.listener(move |app, ev: &MouseDownEvent, _, cx| {
                            app.open_context_menu(
                                ContextMenuKind::File {
                                    root_dir: rd_ctx.clone(),
                                    rel_path: rp_ctx.clone(),
                                    is_dir,
                                },
                                f32::from(ev.position.x),
                                f32::from(ev.position.y),
                                cx,
                            );
                            cx.stop_propagation();
                        }),
                    );

                for _ in 0..entry.depth {
                    row = row.child(
                        div()
                            .w(px(12.0))
                            .h_full()
                            .flex()
                            .items_center()
                            .pl(px(5.0))
                            .child(div().w(px(1.0)).h_full().bg(p.border)),
                    );
                }

                // Pure monochrome vector icons for folders & files (zero colored badges)
                if is_dir {
                    row = row
                        .child(
                            div()
                                .w(px(14.0))
                                .flex()
                                .items_center()
                                .justify_center()
                                .child(ui_icon(
                                    if is_expanded {
                                        UiIcon::ChevronDown
                                    } else {
                                        UiIcon::ChevronRight
                                    },
                                    11.5,
                                    p.text_muted,
                                )),
                        )
                        .child(
                            div()
                                .w(px(16.0))
                                .mr(px(4.0))
                                .flex()
                                .items_center()
                                .justify_center()
                                .child(ui_icon(
                                    if is_expanded {
                                        UiIcon::FolderOpen
                                    } else {
                                        UiIcon::Folder
                                    },
                                    13.5,
                                    if dir_dirty {
                                        p.text_primary
                                    } else {
                                        p.text_muted
                                    },
                                )),
                        );
                } else {
                    let file_icon = monochrome_file_icon(&entry.ext);
                    row = row
                        .child(div().w(px(14.0)))
                        .child(
                            div()
                                .w(px(16.0))
                                .mr(px(4.0))
                                .flex()
                                .items_center()
                                .justify_center()
                                .child(ui_icon(file_icon, 13.5, p.text_muted)),
                        );
                }

                // Entry name
                row = row.child(
                    div()
                        .flex_1()
                        .min_w_0()
                        .text_size(crate::theme::ui_px(12.5))
                        .font_weight(if is_dir {
                            FontWeight::MEDIUM
                        } else {
                            FontWeight::NORMAL
                        })
                        .text_color(name_color)
                        .truncate()
                        .child(entry.name.clone()),
                );

                // Hover quick-action micro buttons: Open / Open in Terminal / Copy Rel / Copy Abs
                // IMPORTANT: Use `.flex().invisible().group_hover(..., |s| s.visible())` instead of
                // `.hidden().group_hover(..., |s| s.flex())`. Flipping `Display::None -> Display::Flex`
                // during paint skips child `prepaint()` and panics in GPUI (`must call prepaint before paint`).
                let hover_actions = div()
                    .flex()
                    .invisible()
                    .group_hover(row_group, |s| s.visible())
                    .items_center()
                    .gap(px(2.0))
                    .ml_1()
                    .when(!is_dir, |this| {
                        this.child(row_micro_btn(
                            ("exp-act-open", idx),
                            "↗",
                            "在中列打开文件预览",
                            p.text_secondary,
                            p,
                            cx.listener(move |app, _, _, cx| {
                                app.open_file_tab(rd_open_btn.clone(), rp_open_btn.clone(), cx);
                                cx.stop_propagation();
                            }),
                        ))
                    })
                    .child(row_micro_btn(
                        ("exp-act-term", idx),
                        ">_",
                        "在此目录打开 Shell 终端",
                        p.text_secondary,
                        p,
                        cx.listener(move |app, _, window, cx| {
                            let target_dir = parent_dir_of(&rd_term, &rp_term, is_dir);
                            app.open_shell_tab(Some(target_dir), None, window, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(row_micro_btn(
                        ("exp-act-rel", idx),
                        "cp",
                        "复制相对路径",
                        p.text_secondary,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            cx.write_to_clipboard(ClipboardItem::new_string(rp_copy_rel.clone()));
                            app.set_toast(format!("已复制相对路径: {rp_copy_rel}"), false, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(row_micro_btn(
                        ("exp-act-abs", idx),
                        "/",
                        "复制绝对路径",
                        p.text_secondary,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            let abs = join_abs_path(&rd_copy_abs, &rp_copy_abs);
                            cx.write_to_clipboard(ClipboardItem::new_string(abs.clone()));
                            app.set_toast(format!("已复制绝对路径: {abs}"), false, cx);
                            cx.stop_propagation();
                        }),
                    ));

                row = row.child(hover_actions);

                // Git status letter (M / U / D / A / R) or dirty folder dot
                if let Some(gb) = git_badge {
                    row = row.child(
                        div()
                            .ml_1()
                            .w(px(14.0))
                            .flex()
                            .justify_end()
                            .font_family(SharedString::from("Menlo"))
                            .text_size(crate::theme::ui_px(10.0))
                            .font_weight(FontWeight::BOLD)
                            .text_color(gb.color(&p))
                            .child(gb.short_label()),
                    );
                } else if dir_dirty {
                    row = row.child(
                        div()
                            .ml_1()
                            .w(px(5.0))
                            .h(px(5.0))
                            .rounded_full()
                            .bg(p.warning),
                    );
                }

                tree = tree.child(row);
            }
        }

        div()
            .flex()
            .flex_col()
            .size_full()
            .min_h_0()
            .child(header)
            .when_some(search_row, |this, s| this.child(s))
            .child(tree)
    }

    // ========================================================================
    // 2. Source Control (Single-Repo & Multi-Repo Worktree Stage / Commit / Sync)
    // ========================================================================

    fn render_source_control_view(&mut self, cx: &mut Context<Self>) -> gpui::Div {
        let p = self.palette;
        let current_ctx = self.git_context.clone();
        let Some(source_ctx) = self.source_git_context.clone() else {
            return self.render_source_control_pane(0, None, current_ctx, cx);
        };

        let ratio = self.prefs.sc_worktree_split_ratio.clamp(0.18, 0.82);
        let bounds_rc = self.sc_split_container_bounds.clone();
        let is_dragging = self.dragging_splitter == Some(DragSplitter::SourceControlWorktree);

        let top_pane = self.render_source_control_pane(
            1,
            Some(("主 Worktree", p.info_bg, p.info)),
            source_ctx,
            cx,
        );
        let bottom_pane = self.render_source_control_pane(
            0,
            Some(("当前 Worktree", p.accent_bg, p.accent)),
            current_ctx,
            cx,
        );

        let splitter = div()
            .id("sc-worktree-split-handle")
            .w_full()
            .h(px(6.0))
            .flex_shrink_0()
            .flex()
            .items_center()
            .justify_center()
            .bg(if is_dragging {
                p.accent_bg
            } else {
                p.bg_sidebar
            })
            .border_t_1()
            .border_b_1()
            .border_color(if is_dragging { p.accent } else { p.border })
            .cursor(CursorStyle::ResizeUpDown)
            .tooltip(ui_tooltip("上下拖动调整主 Worktree 与当前 Worktree 区域大小", "", p))
            .hover(move |s| s.bg(p.bg_hover).border_color(p.accent))
            .on_mouse_down(
                MouseButton::Left,
                cx.listener(|app, _, _, cx| {
                    app.dragging_splitter = Some(DragSplitter::SourceControlWorktree);
                    cx.notify();
                    cx.stop_propagation();
                }),
            )
            .child(
                div()
                    .w(px(32.0))
                    .h(px(2.0))
                    .rounded(px(1.0))
                    .bg(if is_dragging {
                        p.accent
                    } else {
                        p.border_strong
                    }),
            );

        div()
            .relative()
            .flex()
            .flex_col()
            .size_full()
            .min_h_0()
            .child(
                div()
                    .absolute()
                    .inset_0()
                    .child(
                        canvas(
                            move |bounds, _window, _cx| {
                                *bounds_rc.borrow_mut() = Some(bounds);
                            },
                            |_, _, _, _| (),
                        )
                        .size_full(),
                    ),
            )
            .child(
                div()
                    .flex()
                    .flex_col()
                    .w_full()
                    .h(relative(ratio))
                    .min_h(px(110.0))
                    .overflow_hidden()
                    .child(top_pane),
            )
            .child(splitter)
            .child(
                div()
                    .flex()
                    .flex_col()
                    .flex_1()
                    .min_h(px(110.0))
                    .w_full()
                    .overflow_hidden()
                    .child(bottom_pane),
            )
    }

    fn render_source_control_pane(
        &mut self,
        pane_idx: usize,
        role_badge: Option<(&'static str, Hsla, Hsla)>,
        g: crate::models::GitContext,
        cx: &mut Context<Self>,
    ) -> gpui::Div {
        let p = self.palette;
        let is_source_pane = pane_idx == 1;
        let work_dir = if g.work_dir.is_empty() {
            self.current_work_dir()
        } else {
            g.work_dir.clone()
        };
        let folder_name = if !g.folder_name.is_empty() {
            g.folder_name.clone()
        } else {
            Path::new(&work_dir)
                .file_name()
                .map(|s| s.to_string_lossy().to_string())
                .unwrap_or_else(|| work_dir.clone())
        };

        if g.is_multi_repo_view() {
            return self.render_multi_repo_source_control_view(
                pane_idx,
                role_badge,
                folder_name,
                g,
                cx,
            );
        }

        // Top 32px header faithfully reflecting true worktree folder + branch (never jumping to main repo!)
        let header = div()
            .flex()
            .items_center()
            .justify_between()
            .gap_1()
            .h(px(32.0))
            .min_h(px(32.0))
            .px_2p5()
            .border_b_1()
            .border_color(p.border)
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .flex_1()
                    .min_w_0()
                    .when_some(role_badge, |this, (label, bg, fg)| {
                        this.child(
                            div()
                                .flex_shrink_0()
                                .px_1()
                                .py(px(1.0))
                                .rounded(px(3.0))
                                .bg(bg)
                                .text_color(fg)
                                .text_size(crate::theme::ui_px(9.0))
                                .font_weight(FontWeight::SEMIBOLD)
                                .child(label),
                        )
                    })
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(12.0))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(p.text_primary)
                            .truncate()
                            .child(folder_name),
                    )
                    .when(g.is_linked_worktree && role_badge.is_none(), |this| {
                        this.child(
                            div()
                                .px_1()
                                .py(px(1.0))
                                .rounded(px(3.0))
                                .bg(p.accent_bg)
                                .text_color(p.accent)
                                .text_size(crate::theme::ui_px(9.0))
                                .font_weight(FontWeight::MEDIUM)
                                .child("linked-worktree"),
                        )
                    }),
            )
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap(px(2.0))
                    .when(g.is_git && !g.branch.is_empty(), |this| {
                        let wd_fetch = work_dir.clone();
                        let wd_pull = work_dir.clone();
                        let wd_push = work_dir.clone();
                        let busy = self.git_remote_busy.is_some();
                        this.child(
                            div()
                                .px_1p5()
                                .py(px(1.0))
                                .rounded(px(4.0))
                                .bg(p.success_bg)
                                .text_color(p.success)
                                .text_size(crate::theme::ui_px(10.0))
                                .font_weight(FontWeight::MEDIUM)
                                .truncate()
                                .max_w(px(96.0))
                                .child(format!("⎇ {}", g.branch)),
                        )
                        .child(header_svg_btn(
                            ("sc-git-fetch", pane_idx),
                            UiIcon::RotateCcw,
                            "拉取远端引用 (git fetch --prune)",
                            self.git_remote_busy.as_deref()
                                == Some(&format!("{work_dir}::fetch")),
                            p,
                            cx.listener(move |app, _, _, cx| {
                                if !busy {
                                    app.run_git_remote_async(wd_fetch.clone(), "fetch", cx);
                                }
                            }),
                        ))
                        .child(
                            div()
                                .id(("sc-git-pull", pane_idx))
                                .flex()
                                .items_center()
                                .gap(px(2.0))
                                .h(px(22.0))
                                .px_1()
                                .rounded(px(4.0))
                                .cursor(CursorStyle::PointingHand)
                                .tooltip(ui_tooltip("拉取并合并远端更新 (git pull)", "", p))
                                .hover(move |s| s.bg(p.bg_hover))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(move |app, _, _, cx| {
                                        if !busy {
                                            app.run_git_remote_async(wd_pull.clone(), "pull", cx);
                                        }
                                    }),
                                )
                                .child(ui_icon(
                                    UiIcon::ArrowDown,
                                    12.5,
                                    if g.behind_count > 0 {
                                        p.warning
                                    } else {
                                        p.text_muted
                                    },
                                ))
                                .when(g.behind_count > 0, |el| {
                                    el.child(
                                        div()
                                            .text_size(crate::theme::ui_px(9.5))
                                            .text_color(p.warning)
                                            .child(format!("{}", g.behind_count)),
                                    )
                                }),
                        )
                        .child(
                            div()
                                .id(("sc-git-push", pane_idx))
                                .flex()
                                .items_center()
                                .gap(px(2.0))
                                .h(px(22.0))
                                .px_1()
                                .rounded(px(4.0))
                                .cursor(CursorStyle::PointingHand)
                                .tooltip(ui_tooltip("推送本地提交到远端 (git push)", "", p))
                                .hover(move |s| s.bg(p.bg_hover))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(move |app, _, _, cx| {
                                        if !busy {
                                            app.run_git_remote_async(wd_push.clone(), "push", cx);
                                        }
                                    }),
                                )
                                .child(ui_icon(
                                    UiIcon::ArrowUp,
                                    12.5,
                                    if g.ahead_count > 0 {
                                        p.accent
                                    } else {
                                        p.text_muted
                                    },
                                ))
                                .when(g.ahead_count > 0, |el| {
                                    el.child(
                                        div()
                                            .text_size(crate::theme::ui_px(9.5))
                                            .text_color(p.accent)
                                            .child(format!("{}", g.ahead_count)),
                                    )
                                }),
                        )
                    })
                    .child(header_svg_btn(
                        ("sc-refresh", pane_idx),
                        UiIcon::RefreshCw,
                        "刷新源码控制状态",
                        false,
                        p,
                        cx.listener(|app, _, _, cx| {
                            app.pending_discard_path = None;
                            app.refresh_git_context_now(cx);
                            app.set_toast("已刷新源码控制状态", false, cx);
                        }),
                    )),
            );

        if !g.is_git {
            let wd_shell = work_dir.clone();
            return div()
                .flex()
                .flex_col()
                .size_full()
                .min_h_0()
                .child(header)
                .child(
                    div()
                        .flex()
                        .flex_col()
                        .gap_2()
                        .p_3()
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(12.0))
                                .font_weight(FontWeight::MEDIUM)
                                .text_color(p.text_secondary)
                                .child("当前目录尚未初始化 Git 仓库。"),
                        )
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(10.5))
                                .text_color(p.text_muted)
                                .child(work_dir),
                        )
                        .child(
                            div()
                                .id(("sc-nongit-shell", pane_idx))
                                .self_start()
                                .px_2p5()
                                .py_1()
                                .rounded(px(5.0))
                                .bg(p.bg_elevated)
                                .border_1()
                                .border_color(p.border)
                                .cursor(CursorStyle::PointingHand)
                                .text_size(crate::theme::ui_px(11.0))
                                .text_color(p.text_primary)
                                .hover(move |s| s.bg(p.bg_hover))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(move |app, _, window, cx| {
                                        app.open_shell_tab(
                                            Some(wd_shell.clone()),
                                            None,
                                            window,
                                            cx,
                                        );
                                    }),
                                )
                                .child(">_ 在此目录打开终端"),
                        ),
                );
        }

        let groups = group_git_changed_files(&g.changed_files);
        let staged_count = groups.staged.len();
        let unstaged_total = groups.unstaged.len() + groups.untracked.len();
        let wd_commit = work_dir.clone();
        let wd_stage_all_btn = work_dir.clone();
        let commit_input = if is_source_pane {
            self.source_commit_msg_input.clone()
        } else {
            self.commit_msg_input.clone()
        };
        let input_for_commit = commit_input.clone();

        // Compact commit composer at top of Source Control view
        let commit_box = div()
            .flex()
            .flex_col()
            .gap_1p5()
            .p_2()
            .border_b_1()
            .border_color(p.border)
            .bg(p.bg_elevated)
            .child(
                div()
                    .flex()
                    .items_center()
                    .justify_between()
                    .gap_1()
                    .text_size(crate::theme::ui_px(10.0))
                    .text_color(p.text_muted)
                    .child(
                        div()
                            .flex_1()
                            .min_w_0()
                            .truncate()
                            .child(format!("HEAD {} · {}", g.head_sha, g.head_subject)),
                    ),
            )
            .child(commit_input)
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .child(
                        div()
                            .id(("sc-commit-btn", pane_idx))
                            .flex_1()
                            .flex()
                            .items_center()
                            .justify_center()
                            .py_1()
                            .rounded(px(5.0))
                            .bg(if staged_count > 0 {
                                p.accent
                            } else {
                                p.bg_active
                            })
                            .text_color(if staged_count > 0 {
                                p.bg_canvas
                            } else {
                                p.text_muted
                            })
                            .text_size(crate::theme::ui_px(11.5))
                            .font_weight(FontWeight::SEMIBOLD)
                            .cursor(CursorStyle::PointingHand)
                            .hover(move |s| {
                                s.bg(if staged_count > 0 {
                                    p.accent
                                } else {
                                    p.bg_hover
                                })
                            })
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(move |app, _, _, cx| {
                                    app.run_git_commit_with_input_async(
                                        wd_commit.clone(),
                                        staged_count,
                                        input_for_commit.clone(),
                                        cx,
                                    );
                                }),
                            )
                            .child(if staged_count > 0 {
                                format!("提交 Commit ({staged_count})")
                            } else {
                                "提交 (Commit)".to_string()
                            }),
                    )
                    .when(unstaged_total > 0, |this| {
                        this.child(
                            div()
                                .id(("sc-quick-stage-all", pane_idx))
                                .px_2()
                                .py_1()
                                .rounded(px(5.0))
                                .bg(p.bg_sidebar)
                                .border_1()
                                .border_color(p.border)
                                .cursor(CursorStyle::PointingHand)
                                .text_size(crate::theme::ui_px(11.0))
                                .text_color(p.text_secondary)
                                .hover(move |s| s.bg(p.bg_hover).text_color(p.text_primary))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(move |app, _, _, cx| {
                                        app.run_git_stage_all_async(wd_stage_all_btn.clone(), cx);
                                    }),
                                )
                                .child("+ 全暂存"),
                        )
                    }),
            );

        // Full-height scrollable grouped file list: Staged / Changes / Untracked
        let mut list = div()
            .id(("right-sc-scroll", pane_idx))
            .flex()
            .flex_col()
            .flex_1()
            .min_h_0()
            .overflow_y_scroll()
            .p_1p5()
            .gap_2();

        let single_row_ns = pane_idx * 1_000;
        if groups.total_items() == 0 {
            list = list.child(
                div()
                    .flex()
                    .flex_col()
                    .gap_1()
                    .p_3()
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(12.0))
                            .font_weight(FontWeight::MEDIUM)
                            .text_color(p.success)
                            .child("✓ 工作区洁净，无未提交变更"),
                    )
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(10.5))
                            .text_color(p.text_muted)
                            .child(work_dir.clone()),
                    ),
            );
        } else {
            // Section 1: Staged
            if !groups.staged.is_empty() {
                let wd_unstage_all = work_dir.clone();
                let mut sec = div().flex().flex_col().gap(px(1.0)).child(sc_group_header(
                    "已暂存 (Staged)",
                    groups.staged.len(),
                    p.success,
                    ("sc-unstage-all", pane_idx),
                    "-",
                    "全部取消暂存",
                    p,
                    cx.listener(move |app, _, _, cx| {
                        app.run_git_unstage_all_async(wd_unstage_all.clone(), cx);
                    }),
                ));
                for (i, item) in groups.staged.iter().enumerate() {
                    sec = sec.child(self.render_sc_file_row(
                        single_row_ns,
                        "staged",
                        i,
                        &work_dir,
                        item,
                        true,
                        cx,
                    ));
                }
                list = list.child(sec);
            }

            // Section 2: Changes (unstaged tracked modifications/deletions)
            if !groups.unstaged.is_empty() {
                let wd_stage_changes = work_dir.clone();
                let change_paths: Vec<String> =
                    groups.unstaged.iter().map(|i| i.path.clone()).collect();
                let mut sec = div().flex().flex_col().gap(px(1.0)).child(sc_group_header(
                    "更改 (Changes)",
                    groups.unstaged.len(),
                    p.warning,
                    ("sc-stage-changes", pane_idx),
                    "+",
                    "暂存全部更改文件",
                    p,
                    cx.listener(move |app, _, _, cx| {
                        app.run_git_stage_files_async(
                            wd_stage_changes.clone(),
                            change_paths.clone(),
                            "已暂存全部更改文件",
                            cx,
                        );
                    }),
                ));
                for (i, item) in groups.unstaged.iter().enumerate() {
                    sec = sec.child(self.render_sc_file_row(
                        single_row_ns,
                        "changes",
                        i,
                        &work_dir,
                        item,
                        false,
                        cx,
                    ));
                }
                list = list.child(sec);
            }

            // Section 3: Untracked
            if !groups.untracked.is_empty() {
                let wd_stage_untracked = work_dir.clone();
                let untracked_paths: Vec<String> =
                    groups.untracked.iter().map(|i| i.path.clone()).collect();
                let mut sec = div().flex().flex_col().gap(px(1.0)).child(sc_group_header(
                    "未跟踪 (Untracked)",
                    groups.untracked.len(),
                    p.info,
                    ("sc-stage-untracked", pane_idx),
                    "+",
                    "暂存全部未跟踪文件",
                    p,
                    cx.listener(move |app, _, _, cx| {
                        app.run_git_stage_files_async(
                            wd_stage_untracked.clone(),
                            untracked_paths.clone(),
                            "已暂存全部未跟踪文件",
                            cx,
                        );
                    }),
                ));
                for (i, item) in groups.untracked.iter().enumerate() {
                    sec = sec.child(self.render_sc_file_row(
                        single_row_ns,
                        "untracked",
                        i,
                        &work_dir,
                        item,
                        false,
                        cx,
                    ));
                }
                list = list.child(sec);
            }
        }

        // Collapsible Recent Commits section (click any commit to view its Diff tab)
        if !g.recent_commits.is_empty() {
            let commits_collapsed = if is_source_pane {
                self.source_commits_collapsed
            } else {
                self.commits_collapsed
            };
            let mut commit_sec = div()
                .flex()
                .flex_col()
                .gap(px(2.0))
                .pt_2()
                .mt_1()
                .border_t_1()
                .border_color(p.border)
                .child(
                    div()
                        .id(("sc-commits-toggle", pane_idx))
                        .flex()
                        .items_center()
                        .justify_between()
                        .px_1p5()
                        .py(px(3.0))
                        .rounded(px(4.0))
                        .cursor(CursorStyle::PointingHand)
                        .tooltip(ui_tooltip("展开或折叠最近提交历史", "", p))
                        .hover(move |s| s.bg(p.bg_hover))
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                if is_source_pane {
                                    app.source_commits_collapsed = !app.source_commits_collapsed;
                                } else {
                                    app.commits_collapsed = !app.commits_collapsed;
                                }
                                cx.notify();
                            }),
                        )
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .gap_1()
                                .child(ui_icon(
                                    if commits_collapsed {
                                        UiIcon::ChevronRight
                                    } else {
                                        UiIcon::ChevronDown
                                    },
                                    11.0,
                                    p.text_muted,
                                ))
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(10.5))
                                        .font_weight(FontWeight::SEMIBOLD)
                                        .text_color(p.text_secondary)
                                        .child("最近提交"),
                                ),
                        )
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(9.5))
                                .text_color(p.text_muted)
                                .child(format!("{}", g.recent_commits.len())),
                        ),
                );
            if !commits_collapsed {
                for (ci, c) in g.recent_commits.iter().enumerate() {
                    let wd_c = work_dir.clone();
                    let sha_c = c.sha.clone();
                    let subj_c = c.subject.clone();
                    commit_sec = commit_sec.child(
                        div()
                            .id(("sc-commit-row", pane_idx * 10_000 + ci))
                            .flex()
                            .flex_col()
                            .gap(px(1.0))
                            .px_2()
                            .py_1()
                            .rounded(px(4.0))
                            .cursor(CursorStyle::PointingHand)
                            .tooltip(ui_tooltip("点击查看该 Commit 的完整变更 Diff", "", p))
                            .hover(move |s| s.bg(p.bg_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(move |app, _, _, cx| {
                                    app.open_commit_diff_tab(
                                        wd_c.clone(),
                                        sha_c.clone(),
                                        subj_c.clone(),
                                        cx,
                                    );
                                }),
                            )
                            .child(
                                div()
                                    .flex()
                                    .items_center()
                                    .justify_between()
                                    .gap_1()
                                    .child(
                                        div()
                                            .font_family(SharedString::from("Menlo"))
                                            .text_size(crate::theme::ui_px(10.0))
                                            .font_weight(FontWeight::SEMIBOLD)
                                            .text_color(p.accent)
                                            .child(c.sha.clone()),
                                    )
                                    .child(
                                        div()
                                            .text_size(crate::theme::ui_px(9.5))
                                            .text_color(p.text_muted)
                                            .truncate()
                                            .child(c.rel_time.clone()),
                                    ),
                            )
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(11.0))
                                    .text_color(p.text_primary)
                                    .truncate()
                                    .child(c.subject.clone()),
                            ),
                    );
                }
            }
            list = list.child(commit_sec);
        }

        div()
            .flex()
            .flex_col()
            .size_full()
            .min_h_0()
            .child(header)
            .child(commit_box)
            .child(list)
    }

    fn ensure_repo_commit_input(
        &mut self,
        repo_dir: &str,
        repo_name: &str,
        branch: &str,
        cx: &mut Context<Self>,
    ) -> gpui::Entity<crate::text_input::TextField> {
        if let Some(existing) = self.repo_commit_inputs.get(repo_dir) {
            return existing.clone();
        }
        let p = self.palette;
        let ph = if branch.is_empty() {
            format!("提交至 {repo_name}...")
        } else {
            format!("提交至 {repo_name} ({branch})...")
        };
        let ent = cx.new(|cx| crate::text_input::TextField::new(ph, p, cx));
        self.repo_commit_inputs
            .insert(repo_dir.to_string(), ent.clone());
        ent
    }

    fn render_multi_repo_source_control_view(
        &mut self,
        pane_idx: usize,
        role_badge: Option<(&'static str, Hsla, Hsla)>,
        folder_name: String,
        g: crate::models::GitContext,
        cx: &mut Context<Self>,
    ) -> gpui::Div {
        let p = self.palette;
        let repos = g.effective_repos();
        let total_repos = repos.len();
        let dirty_repo_count = repos.iter().filter(|r| r.dirty_total() > 0).count();
        let all_repo_dirs: Vec<String> = repos.iter().map(|r| r.work_dir.clone()).collect();
        let all_dirs_for_toggle = all_repo_dirs.clone();
        let any_expanded = repos.iter().any(|r| {
            let def_exp = r.dirty_total() > 0 || total_repos == 1;
            self.sc_repo_collapsed
                .get(&r.work_dir)
                .map(|c| !*c)
                .unwrap_or(def_exp)
        });
        let busy = self.git_remote_busy.is_some();

        let header = div()
            .flex()
            .items_center()
            .justify_between()
            .gap_1()
            .h(px(32.0))
            .min_h(px(32.0))
            .px_2p5()
            .border_b_1()
            .border_color(p.border)
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .flex_1()
                    .min_w_0()
                    .when_some(role_badge, |this, (label, bg, fg)| {
                        this.child(
                            div()
                                .flex_shrink_0()
                                .px_1()
                                .py(px(1.0))
                                .rounded(px(3.0))
                                .bg(bg)
                                .text_color(fg)
                                .text_size(crate::theme::ui_px(9.0))
                                .font_weight(FontWeight::SEMIBOLD)
                                .child(label),
                        )
                    })
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(12.0))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(p.text_primary)
                            .truncate()
                            .child(folder_name),
                    )
                    .child(
                        div()
                            .flex_shrink_0()
                            .px_1p5()
                            .py(px(1.0))
                            .rounded(px(4.0))
                            .bg(if dirty_repo_count > 0 {
                                p.warning_bg
                            } else {
                                p.bg_elevated
                            })
                            .border_1()
                            .border_color(if dirty_repo_count > 0 {
                                p.warning
                            } else {
                                p.border
                            })
                            .text_size(crate::theme::ui_px(9.5))
                            .font_weight(FontWeight::MEDIUM)
                            .text_color(if dirty_repo_count > 0 {
                                p.warning
                            } else {
                                p.text_secondary
                            })
                            .child(if dirty_repo_count > 0 {
                                format!("{dirty_repo_count}/{total_repos} 仓变更")
                            } else {
                                format!("{total_repos} 仓")
                            }),
                    ),
            )
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap(px(2.0))
                    .flex_shrink_0()
                    .child(header_svg_btn(
                        ("sc-multi-fetch-all", pane_idx),
                        UiIcon::RotateCcw,
                        "并行拉取全部子仓库远端引用 (git fetch --prune)",
                        self.git_remote_busy.as_deref() == Some("fetch-all"),
                        p,
                        cx.listener(move |app, _, _, cx| {
                            if !busy {
                                app.run_git_fetch_all_async(all_repo_dirs.clone(), cx);
                            }
                        }),
                    ))
                    .child(header_svg_btn(
                        ("sc-multi-toggle-all", pane_idx),
                        if any_expanded {
                            UiIcon::CollapseAll
                        } else {
                            UiIcon::ChevronsUpDown
                        },
                        if any_expanded {
                            "折叠全部子仓库"
                        } else {
                            "展开全部子仓库"
                        },
                        false,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            for d in &all_dirs_for_toggle {
                                app.sc_repo_collapsed.insert(d.clone(), any_expanded);
                            }
                            cx.notify();
                        }),
                    ))
                    .child(header_svg_btn(
                        ("sc-multi-refresh", pane_idx),
                        UiIcon::RefreshCw,
                        "刷新全部子仓库源码控制状态",
                        false,
                        p,
                        cx.listener(|app, _, _, cx| {
                            app.pending_discard_path = None;
                            app.refresh_git_context_now(cx);
                            app.set_toast("已刷新全部子仓库源码控制状态", false, cx);
                        }),
                    )),
            );

        let mut list = div()
            .id(("right-sc-scroll", pane_idx))
            .flex()
            .flex_col()
            .flex_1()
            .min_h_0()
            .overflow_y_scroll()
            .p_1p5()
            .gap_1p5();

        for (repo_idx, repo) in repos.into_iter().enumerate() {
            let id_base = pane_idx * 10_000 + repo_idx;
            let row_ns = pane_idx * 1_000 + repo_idx + 1;
            let repo_dir = repo.work_dir.clone();
            let repo_name = if repo.folder_name.is_empty() {
                Path::new(&repo_dir)
                    .file_name()
                    .map(|s| s.to_string_lossy().to_string())
                    .unwrap_or_else(|| repo_dir.clone())
            } else {
                repo.folder_name.clone()
            };
            let repo_dirty = repo.dirty_total();
            let default_expanded = repo_dirty > 0 || total_repos == 1;
            let is_expanded = self
                .sc_repo_collapsed
                .get(&repo_dir)
                .map(|c| !*c)
                .unwrap_or(default_expanded);

            let key_toggle = repo_dir.clone();
            let wd_fetch = repo_dir.clone();
            let wd_pull = repo_dir.clone();
            let wd_push = repo_dir.clone();
            let wd_shell = repo_dir.clone();
            let fetch_busy = self.git_remote_busy.as_deref() == Some(&format!("{repo_dir}::fetch"));

            let mut card = div()
                .w_full()
                .min_w_0()
                .overflow_hidden()
                .flex()
                .flex_col()
                .rounded(px(7.0))
                .bg(p.bg_canvas)
                .border_1()
                .border_color(if repo_dirty > 0 {
                    p.border_strong
                } else {
                    p.border
                })
                // Repo collapsible header bar
                .child(
                    div()
                        .id(("sc-repo-hdr", id_base))
                        .w_full()
                        .min_w_0()
                        .flex()
                        .items_center()
                        .justify_between()
                        .gap_1()
                        .h(px(30.0))
                        .px_2()
                        .bg(if is_expanded { p.bg_elevated } else { p.bg_canvas })
                        .cursor(CursorStyle::PointingHand)
                        .hover(move |s| s.bg(p.bg_hover))
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                let cur = app
                                    .sc_repo_collapsed
                                    .get(&key_toggle)
                                    .map(|c| !*c)
                                    .unwrap_or(default_expanded);
                                app.sc_repo_collapsed.insert(key_toggle.clone(), cur);
                                cx.notify();
                            }),
                        )
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .gap_1()
                                .flex_1()
                                .min_w_0()
                                .child(ui_icon(
                                    if is_expanded {
                                        UiIcon::ChevronDown
                                    } else {
                                        UiIcon::ChevronRight
                                    },
                                    11.0,
                                    p.text_muted,
                                ))
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(11.5))
                                        .font_weight(FontWeight::SEMIBOLD)
                                        .text_color(if repo_dirty > 0 {
                                            p.text_primary
                                        } else {
                                            p.text_secondary
                                        })
                                        .truncate()
                                        .child(repo_name.clone()),
                                )
                                .when(repo.is_linked_worktree, |this| {
                                    this.child(
                                        div()
                                            .flex_shrink_0()
                                            .px_1()
                                            .rounded(px(3.0))
                                            .bg(p.accent_bg)
                                            .text_size(crate::theme::ui_px(8.5))
                                            .font_weight(FontWeight::MEDIUM)
                                            .text_color(p.accent)
                                            .child("WT"),
                                    )
                                })
                                .when(!repo.branch.is_empty(), |this| {
                                    this.child(
                                        div()
                                            .px_1()
                                            .py(px(0.5))
                                            .rounded(px(3.0))
                                            .bg(p.success_bg)
                                            .text_color(p.success)
                                            .text_size(crate::theme::ui_px(9.5))
                                            .max_w(px(92.0))
                                            .truncate()
                                            .child(format!("⎇ {}", repo.branch)),
                                    )
                                }),
                        )
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .gap(px(3.0))
                                .flex_shrink_0()
                                .child(if repo_dirty > 0 {
                                    div()
                                        .px_1()
                                        .rounded(px(4.0))
                                        .bg(p.warning_bg)
                                        .text_size(crate::theme::ui_px(9.5))
                                        .font_weight(FontWeight::SEMIBOLD)
                                        .text_color(p.warning)
                                        .child(format!("{repo_dirty}"))
                                } else {
                                    div()
                                        .text_size(crate::theme::ui_px(10.0))
                                        .text_color(p.success)
                                        .child("✓")
                                })
                                .child(
                                    div()
                                        .id(("sc-repo-fetch", id_base))
                                        .w(px(18.0))
                                        .h(px(18.0))
                                        .flex()
                                        .items_center()
                                        .justify_center()
                                        .rounded(px(4.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .tooltip(ui_tooltip("拉取此仓库远端 (git fetch)", "", p))
                                        .hover(move |s| s.bg(p.bg_active))
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, _, cx| {
                                                if !busy {
                                                    app.run_git_remote_async(
                                                        wd_fetch.clone(),
                                                        "fetch",
                                                        cx,
                                                    );
                                                }
                                                cx.stop_propagation();
                                            }),
                                        )
                                        .child(ui_icon(
                                            UiIcon::RotateCcw,
                                            11.0,
                                            if fetch_busy { p.accent } else { p.text_muted },
                                        )),
                                )
                                .child(
                                    div()
                                        .id(("sc-repo-pull", id_base))
                                        .flex()
                                        .items_center()
                                        .h(px(18.0))
                                        .px(px(2.0))
                                        .rounded(px(4.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .tooltip(ui_tooltip("拉取并合并 (git pull)", "", p))
                                        .hover(move |s| s.bg(p.bg_active))
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, _, cx| {
                                                if !busy {
                                                    app.run_git_remote_async(
                                                        wd_pull.clone(),
                                                        "pull",
                                                        cx,
                                                    );
                                                }
                                                cx.stop_propagation();
                                            }),
                                        )
                                        .child(ui_icon(
                                            UiIcon::ArrowDown,
                                            11.0,
                                            if repo.behind_count > 0 {
                                                p.warning
                                            } else {
                                                p.text_muted
                                            },
                                        ))
                                        .when(repo.behind_count > 0, |el| {
                                            el.child(
                                                div()
                                                    .text_size(crate::theme::ui_px(9.0))
                                                    .text_color(p.warning)
                                                    .child(format!("{}", repo.behind_count)),
                                            )
                                        }),
                                )
                                .child(
                                    div()
                                        .id(("sc-repo-push", id_base))
                                        .flex()
                                        .items_center()
                                        .h(px(18.0))
                                        .px(px(2.0))
                                        .rounded(px(4.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .tooltip(ui_tooltip("推送此仓库 (git push)", "", p))
                                        .hover(move |s| s.bg(p.bg_active))
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, _, cx| {
                                                if !busy {
                                                    app.run_git_remote_async(
                                                        wd_push.clone(),
                                                        "push",
                                                        cx,
                                                    );
                                                }
                                                cx.stop_propagation();
                                            }),
                                        )
                                        .child(ui_icon(
                                            UiIcon::ArrowUp,
                                            11.0,
                                            if repo.ahead_count > 0 {
                                                p.accent
                                            } else {
                                                p.text_muted
                                            },
                                        ))
                                        .when(repo.ahead_count > 0, |el| {
                                            el.child(
                                                div()
                                                    .text_size(crate::theme::ui_px(9.0))
                                                    .text_color(p.accent)
                                                    .child(format!("{}", repo.ahead_count)),
                                            )
                                        }),
                                )
                                .child(
                                    div()
                                        .id(("sc-repo-shell", id_base))
                                        .w(px(18.0))
                                        .h(px(18.0))
                                        .flex()
                                        .items_center()
                                        .justify_center()
                                        .rounded(px(4.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .tooltip(ui_tooltip("在此子仓库打开 Shell 终端", "", p))
                                        .hover(move |s| s.bg(p.bg_active))
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, window, cx| {
                                                app.open_shell_tab(
                                                    Some(wd_shell.clone()),
                                                    None,
                                                    window,
                                                    cx,
                                                );
                                                cx.stop_propagation();
                                            }),
                                        )
                                        .child(ui_icon(UiIcon::Terminal, 11.0, p.text_muted)),
                                ),
                        ),
                );

            if is_expanded {
                let groups = group_git_changed_files(&repo.changed_files);
                let staged_count = groups.staged.len();
                let unstaged_total = groups.unstaged.len() + groups.untracked.len();
                let commit_input =
                    self.ensure_repo_commit_input(&repo_dir, &repo_name, &repo.branch, cx);
                let input_for_commit = commit_input.clone();
                let wd_commit = repo_dir.clone();
                let wd_stage_all = repo_dir.clone();

                let mut body = div()
                    .w_full()
                    .min_w_0()
                    .flex()
                    .flex_col()
                    .gap_1p5()
                    .p_2()
                    .border_t_1()
                    .border_color(p.border);

                // Per-repo HEAD + Commit composer
                body = body.child(
                    div()
                        .w_full()
                        .min_w_0()
                        .flex()
                        .flex_col()
                        .gap_1()
                        .when(!repo.head_sha.is_empty(), |this| {
                            this.child(
                                div()
                                    .w_full()
                                    .min_w_0()
                                    .truncate()
                                    .text_size(crate::theme::ui_px(10.0))
                                    .text_color(p.text_muted)
                                    .child(format!("HEAD {} · {}", repo.head_sha, repo.head_subject)),
                            )
                        })
                        .child(commit_input)
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .gap_1p5()
                                .child(
                                    div()
                                        .id(("sc-repo-commit-btn", id_base))
                                        .flex_1()
                                        .flex()
                                        .items_center()
                                        .justify_center()
                                        .py_1()
                                        .rounded(px(5.0))
                                        .bg(if staged_count > 0 {
                                            p.accent
                                        } else {
                                            p.bg_active
                                        })
                                        .text_color(if staged_count > 0 {
                                            p.bg_canvas
                                        } else {
                                            p.text_muted
                                        })
                                        .text_size(crate::theme::ui_px(11.0))
                                        .font_weight(FontWeight::SEMIBOLD)
                                        .cursor(CursorStyle::PointingHand)
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, _, cx| {
                                                app.run_git_commit_with_input_async(
                                                    wd_commit.clone(),
                                                    staged_count,
                                                    input_for_commit.clone(),
                                                    cx,
                                                );
                                            }),
                                        )
                                        .child(if staged_count > 0 {
                                            format!("提交 Commit ({staged_count})")
                                        } else {
                                            "提交 (Commit)".to_string()
                                        }),
                                )
                                .when(unstaged_total > 0, |this| {
                                    this.child(
                                        div()
                                            .id(("sc-repo-stage-all", id_base))
                                            .flex_shrink_0()
                                            .px_2()
                                            .py_1()
                                            .rounded(px(5.0))
                                            .bg(p.bg_sidebar)
                                            .border_1()
                                            .border_color(p.border)
                                            .cursor(CursorStyle::PointingHand)
                                            .text_size(crate::theme::ui_px(10.5))
                                            .text_color(p.text_secondary)
                                            .hover(move |s| {
                                                s.bg(p.bg_hover).text_color(p.text_primary)
                                            })
                                            .on_mouse_down(
                                                MouseButton::Left,
                                                cx.listener(move |app, _, _, cx| {
                                                    app.run_git_stage_all_async(
                                                        wd_stage_all.clone(),
                                                        cx,
                                                    );
                                                }),
                                            )
                                            .child("+ 全暂存"),
                                    )
                                }),
                        ),
                );

                if groups.total_items() == 0 {
                    body = body.child(
                        div()
                            .px_1()
                            .py_0p5()
                            .text_size(crate::theme::ui_px(11.0))
                            .text_color(p.success)
                            .child("✓ 工作区洁净，无未提交变更"),
                    );
                } else {
                    if !groups.staged.is_empty() {
                        let wd_unstage = repo_dir.clone();
                        let mut sec = div().flex().flex_col().gap(px(1.0)).child(sc_group_header(
                            "已暂存 (Staged)",
                            groups.staged.len(),
                            p.success,
                            ("sc-mr-unstage-all", id_base),
                            "-",
                            "全部取消暂存",
                            p,
                            cx.listener(move |app, _, _, cx| {
                                app.run_git_unstage_all_async(wd_unstage.clone(), cx);
                            }),
                        ));
                        for (i, item) in groups.staged.iter().enumerate() {
                            sec = sec.child(self.render_sc_file_row(
                                row_ns,
                                "staged",
                                i,
                                &repo_dir,
                                item,
                                true,
                                cx,
                            ));
                        }
                        body = body.child(sec);
                    }
                    if !groups.unstaged.is_empty() {
                        let wd_stg = repo_dir.clone();
                        let paths: Vec<String> =
                            groups.unstaged.iter().map(|i| i.path.clone()).collect();
                        let mut sec = div().flex().flex_col().gap(px(1.0)).child(sc_group_header(
                            "更改 (Changes)",
                            groups.unstaged.len(),
                            p.warning,
                            ("sc-mr-stage-chg", id_base),
                            "+",
                            "暂存全部更改文件",
                            p,
                            cx.listener(move |app, _, _, cx| {
                                app.run_git_stage_files_async(
                                    wd_stg.clone(),
                                    paths.clone(),
                                    "已暂存全部更改文件",
                                    cx,
                                );
                            }),
                        ));
                        for (i, item) in groups.unstaged.iter().enumerate() {
                            sec = sec.child(self.render_sc_file_row(
                                row_ns,
                                "changes",
                                i,
                                &repo_dir,
                                item,
                                false,
                                cx,
                            ));
                        }
                        body = body.child(sec);
                    }
                    if !groups.untracked.is_empty() {
                        let wd_unt = repo_dir.clone();
                        let paths: Vec<String> =
                            groups.untracked.iter().map(|i| i.path.clone()).collect();
                        let mut sec = div().flex().flex_col().gap(px(1.0)).child(sc_group_header(
                            "未跟踪 (Untracked)",
                            groups.untracked.len(),
                            p.info,
                            ("sc-mr-stage-unt", id_base),
                            "+",
                            "暂存全部未跟踪文件",
                            p,
                            cx.listener(move |app, _, _, cx| {
                                app.run_git_stage_files_async(
                                    wd_unt.clone(),
                                    paths.clone(),
                                    "已暂存全部未跟踪文件",
                                    cx,
                                );
                            }),
                        ));
                        for (i, item) in groups.untracked.iter().enumerate() {
                            sec = sec.child(self.render_sc_file_row(
                                row_ns,
                                "untracked",
                                i,
                                &repo_dir,
                                item,
                                false,
                                cx,
                            ));
                        }
                        body = body.child(sec);
                    }
                }

                // Per-repo collapsible recent commits
                if !repo.recent_commits.is_empty() {
                    let commits_open = self.sc_repo_commits_open.contains(&repo_dir);
                    let key_commits = repo_dir.clone();
                    let mut csec = div()
                        .flex()
                        .flex_col()
                        .gap(px(2.0))
                        .pt_1()
                        .border_t_1()
                        .border_color(p.border)
                        .child(
                            div()
                                .id(("sc-mr-commits-toggle", id_base))
                                .flex()
                                .items_center()
                                .justify_between()
                                .px_1()
                                .py(px(2.0))
                                .rounded(px(4.0))
                                .cursor(CursorStyle::PointingHand)
                                .hover(move |s| s.bg(p.bg_hover))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(move |app, _, _, cx| {
                                        if !app.sc_repo_commits_open.remove(&key_commits) {
                                            app.sc_repo_commits_open.insert(key_commits.clone());
                                        }
                                        cx.notify();
                                    }),
                                )
                                .child(
                                    div()
                                        .flex()
                                        .items_center()
                                        .gap_1()
                                        .child(ui_icon(
                                            if commits_open {
                                                UiIcon::ChevronDown
                                            } else {
                                                UiIcon::ChevronRight
                                            },
                                            10.5,
                                            p.text_muted,
                                        ))
                                        .child(
                                            div()
                                                .text_size(crate::theme::ui_px(10.0))
                                                .font_weight(FontWeight::MEDIUM)
                                                .text_color(p.text_secondary)
                                                .child("最近提交"),
                                        ),
                                )
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(9.5))
                                        .text_color(p.text_muted)
                                        .child(format!("{}", repo.recent_commits.len())),
                                ),
                        );
                    if commits_open {
                        for (ci, c) in repo.recent_commits.iter().take(8).enumerate() {
                            let wd_c = repo_dir.clone();
                            let sha_c = c.sha.clone();
                            let subj_c = c.subject.clone();
                            csec = csec.child(
                                div()
                                    .id(("sc-mr-commit-row", id_base * 100 + ci))
                                    .flex()
                                    .flex_col()
                                    .gap(px(1.0))
                                    .px_1p5()
                                    .py(px(2.5))
                                    .rounded(px(4.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            app.open_commit_diff_tab(
                                                wd_c.clone(),
                                                sha_c.clone(),
                                                subj_c.clone(),
                                                cx,
                                            );
                                        }),
                                    )
                                    .child(
                                        div()
                                            .flex()
                                            .items_center()
                                            .justify_between()
                                            .gap_1()
                                            .child(
                                                div()
                                                    .font_family(SharedString::from("Menlo"))
                                                    .text_size(crate::theme::ui_px(9.5))
                                                    .font_weight(FontWeight::SEMIBOLD)
                                                    .text_color(p.accent)
                                                    .child(c.sha.clone()),
                                            )
                                            .child(
                                                div()
                                                    .text_size(crate::theme::ui_px(9.0))
                                                    .text_color(p.text_muted)
                                                    .truncate()
                                                    .child(c.rel_time.clone()),
                                            ),
                                    )
                                    .child(
                                        div()
                                            .text_size(crate::theme::ui_px(10.5))
                                            .text_color(p.text_primary)
                                            .truncate()
                                            .child(c.subject.clone()),
                                    ),
                            );
                        }
                    }
                    body = body.child(csec);
                }

                card = card.child(body);
            }

            list = list.child(card);
        }

        div()
            .flex()
            .flex_col()
            .size_full()
            .min_h_0()
            .child(header)
            .child(list)
    }

    fn render_sc_file_row(
        &self,
        repo_idx: usize,
        section: &'static str,
        idx: usize,
        work_dir: &str,
        item: &GitChangeItem,
        is_staged: bool,
        cx: &mut Context<Self>,
    ) -> gpui::Div {
        let p = self.palette;
        let uid = repo_idx * 10_000 + idx;
        let badge_color = match item.badge.as_str() {
            "A" | "U" => p.success,
            "D" => p.danger,
            "R" | "C" => p.info,
            _ => p.warning,
        };

        let (file_name, dir_str) = split_dir_and_filename(&item.path);
        let file_name = file_name.to_string();
        let dir_part = (!dir_str.is_empty()).then(|| dir_str.to_string());

        let discard_token = format!(
            "{work_dir}::{}::{}",
            if item.is_untracked {
                "untracked"
            } else {
                "tracked"
            },
            item.path
        );
        let confirm_open = !is_staged && self.pending_discard_path.as_deref() == Some(&discard_token);

        let wd_diff = work_dir.to_string();
        let rel_diff = item.path.clone();
        let wd_action = work_dir.to_string();
        let rel_action = item.path.clone();
        let wd_discard = work_dir.to_string();
        let rel_discard = item.path.clone();
        let is_untracked = item.is_untracked;
        let token_for_ask = discard_token.clone();

        let main_row = div()
            .id((section, uid))
            .flex()
            .items_center()
            .gap_1()
            .h(px(26.0))
            .px_1p5()
            .rounded(px(4.0))
            .cursor(CursorStyle::PointingHand)
            .hover(move |s| s.bg(p.bg_hover))
            .on_mouse_down(
                MouseButton::Left,
                cx.listener(move |app, _, _, cx| {
                    app.open_diff_tab(wd_diff.clone(), rel_diff.clone(), cx);
                }),
            )
            .child(
                div()
                    .w(px(14.0))
                    .font_family(SharedString::from("Menlo"))
                    .text_size(crate::theme::ui_px(10.5))
                    .font_weight(FontWeight::BOLD)
                    .text_color(badge_color)
                    .child(item.badge.clone()),
            )
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1()
                    .flex_1()
                    .min_w_0()
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(11.5))
                            .text_color(p.text_primary)
                            .truncate()
                            .child(file_name),
                    )
                    .when_some(dir_part, |this, dir| {
                        this.child(
                            div()
                                .text_size(crate::theme::ui_px(10.0))
                                .text_color(p.text_muted)
                                .truncate()
                                .child(dir),
                        )
                    }),
            )
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap(px(2.0))
                    .when(!is_staged, |this| {
                        let ask_id = if is_untracked {
                            "sc-unt-ask-rm"
                        } else {
                            "sc-chg-ask-disc"
                        };
                        this.child(row_micro_btn(
                            (ask_id, uid),
                            "↺",
                            if is_untracked {
                                "删除未跟踪文件"
                            } else {
                                "放弃本地修改"
                            },
                            if confirm_open { p.danger } else { p.text_muted },
                            p,
                            cx.listener(move |app, _, _, cx| {
                                if app.pending_discard_path.as_deref() == Some(&token_for_ask) {
                                    app.pending_discard_path = None;
                                } else {
                                    app.pending_discard_path = Some(token_for_ask.clone());
                                }
                                cx.notify();
                                cx.stop_propagation();
                            }),
                        ))
                    })
                    .child(row_micro_btn(
                        (
                            if is_staged {
                                "sc-staged-unstage"
                            } else if is_untracked {
                                "sc-unt-stage"
                            } else {
                                "sc-chg-stage"
                            },
                            uid,
                        ),
                        if is_staged { "-" } else { "+" },
                        if is_staged {
                            "取消暂存此文件"
                        } else {
                            "暂存此文件"
                        },
                        if is_staged { p.warning } else { p.success },
                        p,
                        cx.listener(move |app, _, _, cx| {
                            if is_staged {
                                app.run_git_unstage_file_async(
                                    wd_action.clone(),
                                    rel_action.clone(),
                                    cx,
                                );
                            } else {
                                app.run_git_stage_file_async(
                                    wd_action.clone(),
                                    rel_action.clone(),
                                    cx,
                                );
                            }
                            cx.stop_propagation();
                        }),
                    )),
            );

        let mut wrapper = div().flex().flex_col().child(main_row);
        if confirm_open {
            let prompt_text = if is_untracked {
                "确认永久删除此未跟踪文件？"
            } else {
                "确认放弃更改？未保存修改将丢失"
            };
            wrapper = wrapper.child(
                div()
                    .flex()
                    .items_center()
                    .justify_between()
                    .gap_1()
                    .mx_1()
                    .mb_1()
                    .px_2()
                    .py_1()
                    .rounded(px(5.0))
                    .bg(p.danger_bg)
                    .border_1()
                    .border_color(p.danger)
                    .child(
                        div()
                            .flex_1()
                            .min_w_0()
                            .text_size(crate::theme::ui_px(10.5))
                            .text_color(p.danger)
                            .truncate()
                            .child(prompt_text),
                    )
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .gap_1()
                            .child(
                                div()
                                    .id((
                                        if is_untracked {
                                            "sc-confirm-rm"
                                        } else {
                                            "sc-confirm-disc"
                                        },
                                        uid,
                                    ))
                                    .px_1p5()
                                    .py(px(1.0))
                                    .rounded(px(4.0))
                                    .bg(p.danger)
                                    .text_color(p.bg_canvas)
                                    .text_size(crate::theme::ui_px(10.0))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .cursor(CursorStyle::PointingHand)
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            app.run_git_discard_file_async(
                                                wd_discard.clone(),
                                                rel_discard.clone(),
                                                is_untracked,
                                                cx,
                                            );
                                            cx.stop_propagation();
                                        }),
                                    )
                                    .child(if is_untracked { "确认删除" } else { "确认放弃" }),
                            )
                            .child(
                                div()
                                    .id((
                                        if is_untracked {
                                            "sc-cancel-rm"
                                        } else {
                                            "sc-cancel-disc"
                                        },
                                        uid,
                                    ))
                                    .px_1p5()
                                    .py(px(1.0))
                                    .rounded(px(4.0))
                                    .bg(p.bg_elevated)
                                    .text_color(p.text_secondary)
                                    .text_size(crate::theme::ui_px(10.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| {
                                            app.pending_discard_path = None;
                                            cx.notify();
                                            cx.stop_propagation();
                                        }),
                                    )
                                    .child("取消"),
                            ),
                    ),
            );
        }
        wrapper
    }

    fn run_git_stage_file_async(&mut self, work_dir: String, rel_path: String, cx: &mut Context<Self>) {
        cx.spawn(async move |this, cx| {
            let wd = PathBuf::from(&work_dir);
            let rel = rel_path.clone();
            let res = cx
                .background_executor()
                .spawn(async move { git_stage_file(&wd, &rel) })
                .await;
            let _ = this.update(cx, |app, cx| match res {
                Ok(()) => {
                    app.pending_discard_path = None;
                    app.refresh_git_context_now(cx);
                    app.set_toast(format!("已暂存: {rel_path}"), false, cx);
                }
                Err(err) => app.set_toast(format!("暂存失败: {err}"), true, cx),
            });
        })
        .detach();
    }

    fn run_git_stage_files_async(
        &mut self,
        work_dir: String,
        rel_paths: Vec<String>,
        ok_msg: &'static str,
        cx: &mut Context<Self>,
    ) {
        cx.spawn(async move |this, cx| {
            let wd = PathBuf::from(&work_dir);
            let res = cx
                .background_executor()
                .spawn(async move { git_stage_paths(&wd, &rel_paths) })
                .await;
            let _ = this.update(cx, |app, cx| match res {
                Ok(()) => {
                    app.pending_discard_path = None;
                    app.refresh_git_context_now(cx);
                    app.set_toast(ok_msg, false, cx);
                }
                Err(err) => app.set_toast(format!("批量暂存失败: {err}"), true, cx),
            });
        })
        .detach();
    }

    fn run_git_stage_all_async(&mut self, work_dir: String, cx: &mut Context<Self>) {
        cx.spawn(async move |this, cx| {
            let wd = PathBuf::from(&work_dir);
            let res = cx
                .background_executor()
                .spawn(async move { git_stage_all(&wd) })
                .await;
            let _ = this.update(cx, |app, cx| match res {
                Ok(()) => {
                    app.pending_discard_path = None;
                    app.refresh_git_context_now(cx);
                    app.set_toast("已暂存全部更改", false, cx);
                }
                Err(err) => app.set_toast(format!("全部暂存失败: {err}"), true, cx),
            });
        })
        .detach();
    }

    fn run_git_unstage_file_async(
        &mut self,
        work_dir: String,
        rel_path: String,
        cx: &mut Context<Self>,
    ) {
        cx.spawn(async move |this, cx| {
            let wd = PathBuf::from(&work_dir);
            let rel = rel_path.clone();
            let res = cx
                .background_executor()
                .spawn(async move { git_unstage_file(&wd, &rel) })
                .await;
            let _ = this.update(cx, |app, cx| match res {
                Ok(()) => {
                    app.refresh_git_context_now(cx);
                    app.set_toast(format!("已取消暂存: {rel_path}"), false, cx);
                }
                Err(err) => app.set_toast(format!("取消暂存失败: {err}"), true, cx),
            });
        })
        .detach();
    }

    fn run_git_unstage_all_async(&mut self, work_dir: String, cx: &mut Context<Self>) {
        cx.spawn(async move |this, cx| {
            let wd = PathBuf::from(&work_dir);
            let res = cx
                .background_executor()
                .spawn(async move { git_unstage_all(&wd) })
                .await;
            let _ = this.update(cx, |app, cx| match res {
                Ok(()) => {
                    app.refresh_git_context_now(cx);
                    app.set_toast("已取消暂存全部文件", false, cx);
                }
                Err(err) => app.set_toast(format!("全部取消暂存失败: {err}"), true, cx),
            });
        })
        .detach();
    }

    fn run_git_discard_file_async(
        &mut self,
        work_dir: String,
        rel_path: String,
        is_untracked: bool,
        cx: &mut Context<Self>,
    ) {
        self.pending_discard_path = None;
        cx.notify();
        cx.spawn(async move |this, cx| {
            let wd = PathBuf::from(&work_dir);
            let rel = rel_path.clone();
            let res = cx
                .background_executor()
                .spawn(async move { git_discard_file(&wd, &rel, is_untracked) })
                .await;
            let _ = this.update(cx, |app, cx| match res {
                Ok(()) => {
                    app.refresh_git_context_now(cx);
                    let verb = if is_untracked { "已删除" } else { "已放弃更改" };
                    app.set_toast(format!("{verb}: {rel_path}"), false, cx);
                }
                Err(err) => app.set_toast(format!("操作失败: {err}"), true, cx),
            });
        })
        .detach();
    }

    fn run_git_commit_with_input_async(
        &mut self,
        work_dir: String,
        staged_count: usize,
        input: gpui::Entity<crate::text_input::TextField>,
        cx: &mut Context<Self>,
    ) {
        if staged_count == 0 {
            self.set_toast("当前无已暂存文件，请先点击 + 暂存变更", true, cx);
            return;
        }
        let msg = input.read(cx).text().trim().to_string();
        if msg.is_empty() {
            self.set_toast("请先输入 Commit Message 提交说明", true, cx);
            return;
        }
        cx.spawn(async move |this, cx| {
            let wd = PathBuf::from(&work_dir);
            let res = cx
                .background_executor()
                .spawn(async move { git_commit(&wd, &msg) })
                .await;
            let _ = this.update(cx, |app, cx| match res {
                Ok(summary) => {
                    app.pending_discard_path = None;
                    input.update(cx, |f, cx| f.clear(cx));
                    app.refresh_git_context_now(cx);
                    app.set_toast(format!("提交成功: {summary}"), false, cx);
                }
                Err(err) => app.set_toast(format!("提交失败: {err}"), true, cx),
            });
        })
        .detach();
    }

    // ========================================================================
    // 3. Board & PLAN (Collapsible PLAN + Full-Height #seq Stream + @human)
    // ========================================================================

    fn render_board_plan_view(&self, cx: &mut Context<Self>) -> gpui::Div {
        let p = self.palette;
        let active_sess = self.active_session();
        let plan = active_sess.map(|s| s.parsed_plan()).unwrap_or_default();
        let lock_owner = self
            .session_status
            .as_ref()
            .map(|s| s.lease.owner_member.clone())
            .filter(|s| !s.is_empty())
            .or_else(|| {
                active_sess
                    .map(|s| s.lock_owner.clone())
                    .filter(|s| !s.is_empty())
            })
            .unwrap_or_else(|| "-".to_string());
        let active_leases: Vec<(String, String, String)> = self
            .session_status
            .as_ref()
            .map(|st| {
                st.leases
                    .iter()
                    .filter(|l| {
                        !l.status.eq_ignore_ascii_case("released")
                            && !l.repo_root.trim().is_empty()
                    })
                    .map(|l| {
                        let repo_root = l.repo_root.trim().to_string();
                        let repo = lease_short_repo_name(l, active_sess);
                        let owner = if l.owner_member.trim().is_empty() {
                            "-".to_string()
                        } else {
                            l.owner_member.trim().to_string()
                        };
                        (repo_root, repo, owner)
                    })
                    .collect()
            })
            .unwrap_or_default();
        let has_multi_leases = active_leases.len() > 1;
        let selected_lease_idx = if has_multi_leases {
            active_leases
                .iter()
                .position(|(root, _, _)| root == self.selected_lock_repo.trim())
                .unwrap_or(0)
        } else {
            0
        };
        let (selected_lease_root, selected_lease_short, selected_lease_owner) = if has_multi_leases {
            active_leases
                .get(selected_lease_idx)
                .cloned()
                .unwrap_or_else(|| (String::new(), String::new(), lock_owner.clone()))
        } else {
            (String::new(), String::new(), lock_owner.clone())
        };
        let multi_lease_summary = active_leases
            .iter()
            .map(|(_, repo, owner)| format!("{repo}: 🔒@{owner}"))
            .collect::<Vec<_>>()
            .join(" · ");
        let active_member_infos: Vec<(String, String)> = self
            .session_status
            .as_ref()
            .map(|st| {
                st.members
                    .iter()
                    .filter(|m| !m.is_retired())
                    .map(|m| (m.name.clone(), m.role.clone()))
                    .collect()
            })
            .unwrap_or_default();
        let active_members: Vec<String> = active_member_infos
            .iter()
            .map(|(n, _)| n.clone())
            .collect();
        let active_trig_count = self.active_trigger_count();
        let mem_open = self.board_memory_drawer_open;
        let trig_open = self.board_triggers_drawer_open;

        // Top 32px header + PLAN collapse toggle + Memory / Triggers capsule toggles + write-lock badge
        let header = div()
            .flex()
            .items_center()
            .justify_between()
            .gap_1()
            .h(px(32.0))
            .min_h(px(32.0))
            .px_2()
            .border_b_1()
            .border_color(p.border)
            .child(
                div()
                    .id("bp-toggle-plan-hdr")
                    .flex()
                    .items_center()
                    .gap_1()
                    .min_w_0()
                    .cursor(CursorStyle::PointingHand)
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(|app, _, _, cx| {
                            app.plan_card_collapsed = !app.plan_card_collapsed;
                            cx.notify();
                        }),
                    )
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(10.0))
                            .text_color(p.text_muted)
                            .child(if self.plan_card_collapsed { "▸" } else { "▾" }),
                    )
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(11.5))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(p.text_primary)
                            .truncate()
                            .child("看板"),
                    )
                    .child(
                        div()
                            .px_1()
                            .py(px(0.5))
                            .rounded(px(999.0))
                            .bg(p.bg_elevated)
                            .text_size(crate::theme::ui_px(9.0))
                            .text_color(p.text_muted)
                            .child(format!("{}", self.board_posts.len())),
                    ),
            )
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap(px(3.0))
                    .flex_shrink_0()
                    .child(
                        div()
                            .id("bp-toggle-memory-drawer")
                            .px_1p5()
                            .py(px(1.5))
                            .rounded(px(999.0))
                            .cursor(CursorStyle::PointingHand)
                            .bg(if mem_open { p.accent_bg } else { p.bg_sidebar })
                            .border_1()
                            .border_color(if mem_open { p.accent } else { p.border })
                            .text_size(crate::theme::ui_px(9.5))
                            .font_weight(if mem_open {
                                FontWeight::SEMIBOLD
                            } else {
                                FontWeight::MEDIUM
                            })
                            .text_color(if mem_open { p.accent } else { p.text_secondary })
                            .tooltip(ui_tooltip(
                                "项目记忆 & 角色 SOUL",
                                "查看/追加 .hive/MEMORY.md 与编辑 .hive/roles/*.md",
                                p,
                            ))
                            .hover(move |s| s.bg(p.bg_hover).text_color(p.text_primary))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.board_memory_drawer_open = !app.board_memory_drawer_open;
                                    if app.board_memory_drawer_open {
                                        app.board_triggers_drawer_open = false;
                                        app.refresh_memory_and_souls(cx);
                                    } else {
                                        cx.notify();
                                    }
                                }),
                            )
                            .child("记忆"),
                    )
                    .child(
                        div()
                            .id("bp-toggle-triggers-drawer")
                            .px_1p5()
                            .py(px(1.5))
                            .rounded(px(999.0))
                            .cursor(CursorStyle::PointingHand)
                            .bg(if trig_open { p.accent_bg } else { p.bg_sidebar })
                            .border_1()
                            .border_color(if trig_open {
                                p.accent
                            } else if active_trig_count > 0 {
                                p.info
                            } else {
                                p.border
                            })
                            .text_size(crate::theme::ui_px(9.5))
                            .font_weight(if trig_open || active_trig_count > 0 {
                                FontWeight::SEMIBOLD
                            } else {
                                FontWeight::MEDIUM
                            })
                            .text_color(if trig_open {
                                p.accent
                            } else if active_trig_count > 0 {
                                p.info
                            } else {
                                p.text_secondary
                            })
                            .tooltip(ui_tooltip(
                                "会话触发器 (Triggers)",
                                "管理当前 Session 的条件等待与定时 Cron 触发器",
                                p,
                            ))
                            .hover(move |s| s.bg(p.bg_hover).text_color(p.text_primary))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.board_triggers_drawer_open =
                                        !app.board_triggers_drawer_open;
                                    if app.board_triggers_drawer_open {
                                        app.board_memory_drawer_open = false;
                                        app.refresh_session_triggers(cx);
                                    } else {
                                        cx.notify();
                                    }
                                }),
                            )
                            .child(format!("触发器 ({active_trig_count})")),
                    )
                    .child(
                        div()
                            .id("bp-hdr-lock-badge")
                            .px_1p5()
                            .py(px(1.0))
                            .rounded(px(4.0))
                            .bg(p.warning_bg)
                            .text_color(p.warning)
                            .text_size(crate::theme::ui_px(9.5))
                            .font_weight(FontWeight::MEDIUM)
                            .when(has_multi_leases, |this| {
                                this.tooltip(ui_tooltip(
                                    "多仓子仓写锁分布",
                                    multi_lease_summary.clone(),
                                    p,
                                ))
                            })
                            .child(if has_multi_leases {
                                format!("🔒{}仓", active_leases.len())
                            } else {
                                format!("🔒@{lock_owner}")
                            }),
                    )
                    .child(header_icon_btn(
                        "bp-refresh",
                        "↻",
                        "刷新协作看板、记忆、触发器与全局计划",
                        false,
                        p,
                        cx.listener(|app, _, _, cx| {
                            app.refresh_active_data(false, cx);
                        }),
                    )),
            );

        // Compact multi-repo write-lock ribbon directly under top header when >1 sub-repo leases exist
        let multi_lease_bar = has_multi_leases.then(|| {
            let mut row = div()
                .flex()
                .flex_wrap()
                .items_center()
                .gap(px(4.0))
                .px_2p5()
                .py_1()
                .bg(p.bg_sidebar)
                .border_b_1()
                .border_color(p.border);
            for (idx, (repo_root, repo, owner)) in active_leases.iter().enumerate() {
                if idx > 0 {
                    row = row.child(
                        div()
                            .text_size(crate::theme::ui_px(9.5))
                            .text_color(p.text_muted)
                            .child("·"),
                    );
                }
                let is_sel_repo = idx == selected_lease_idx;
                let root_for_click = repo_root.clone();
                row = row.child(
                    div()
                        .id(("bp-multi-lease", idx))
                        .flex()
                        .items_center()
                        .gap(px(3.0))
                        .px_1p5()
                        .py(px(1.0))
                        .rounded(px(4.0))
                        .cursor(CursorStyle::PointingHand)
                        .bg(if is_sel_repo {
                            p.accent_bg
                        } else {
                            p.bg_elevated
                        })
                        .border_1()
                        .border_color(if is_sel_repo { p.accent } else { p.border })
                        .text_size(crate::theme::ui_px(9.5))
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                app.selected_lock_repo = root_for_click.clone();
                                app.plan_card_collapsed = false;
                                cx.notify();
                            }),
                        )
                        .child(
                            div()
                                .font_family(SharedString::from("Menlo"))
                                .text_color(p.text_secondary)
                                .child(format!("{repo}:")),
                        )
                        .child(
                            div()
                                .font_weight(FontWeight::MEDIUM)
                                .text_color(p.warning)
                                .child(format!("🔒@{owner}")),
                        ),
                );
            }
            row
        });

        // Memory & SOUL collapsible drawer
        let memory_drawer = mem_open.then(|| {
            let atlas_exists = self.atlas_doc.as_ref().map(|d| d.exists).unwrap_or(false);
            let atlas_level = self
                .atlas_doc
                .as_ref()
                .map(|d| d.level.trim().to_string())
                .filter(|s| !s.is_empty())
                .unwrap_or_else(|| if atlas_exists { "L0".into() } else { "未生成".into() });
            let atlas_bytes = self.atlas_doc.as_ref().map(|d| d.byte_size).unwrap_or(0);
            let atlas_building = self.atlas_doc.as_ref().map(|d| d.building).unwrap_or(false);
            let atlas_source = self
                .atlas_doc
                .as_ref()
                .map(|d| d.source_project.trim().to_string())
                .unwrap_or_default();

            let mem_ver = self.memory_doc.as_ref().map(|d| d.version).unwrap_or(0);
            let mem_bytes = self.memory_doc.as_ref().map(|d| d.byte_size).unwrap_or(0);
            let mem_content = self
                .memory_doc
                .as_ref()
                .map(|d| d.content.trim().to_string())
                .unwrap_or_default();
            let mem_preview = if mem_content.is_empty() {
                "暂无项目长期记忆。可在下方快速追加一条经验，或点击右侧打开 MEMORY.md 编辑。"
                    .to_string()
            } else {
                let lines: Vec<&str> = mem_content
                    .lines()
                    .map(str::trim_end)
                    .filter(|l| !l.trim().is_empty())
                    .collect();
                let start = lines.len().saturating_sub(6);
                let snippet = lines[start..].join("\n");
                if snippet.chars().count() > 360 {
                    let s: String = snippet.chars().take(360).collect();
                    format!("{s}…")
                } else {
                    snippet
                }
            };
            let near_cap = mem_bytes >= (16 * 1024 * 8) / 10;

            // Merge active session members with any existing role SOUL items
            let mut soul_targets: Vec<(String, String, bool)> = Vec::new();
            let mut seen_souls: HashSet<String> = HashSet::new();
            for (mname, mrole) in &active_member_infos {
                let exists = self
                    .role_souls
                    .iter()
                    .any(|s| s.name == *mname && s.exists);
                seen_souls.insert(mname.clone());
                soul_targets.push((mname.clone(), mrole.clone(), exists));
            }
            for item in &self.role_souls {
                if !item.name.trim().is_empty() && seen_souls.insert(item.name.clone()) {
                    soul_targets.push((item.name.clone(), item.role.clone(), item.exists));
                }
            }

            let mut soul_chips = div().flex().flex_wrap().items_center().gap(px(4.0));
            for (si, (sname, srole, sexists)) in soul_targets.into_iter().enumerate() {
                let n_click = sname.clone();
                let r_click = srole.clone();
                let tip_path = format!(".hive/roles/{sname}.md");
                soul_chips = soul_chips.child(
                    div()
                        .id(("bp-soul-chip", si))
                        .flex()
                        .items_center()
                        .gap(px(3.0))
                        .px_1p5()
                        .py(px(2.0))
                        .rounded(px(4.0))
                        .cursor(CursorStyle::PointingHand)
                        .bg(if sexists { p.success_bg } else { p.bg_sidebar })
                        .border_1()
                        .border_color(if sexists { p.success } else { p.border })
                        .text_size(crate::theme::ui_px(10.0))
                        .text_color(if sexists {
                            p.text_primary
                        } else {
                            p.text_secondary
                        })
                        .tooltip(ui_tooltip(
                            format!("编辑 @{sname} 角色灵魂 (SOUL)"),
                            format!("{tip_path}（不存在将自动初始化默认模板）"),
                            p,
                        ))
                        .hover(move |s| s.bg(p.bg_hover).border_color(p.accent))
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                app.open_role_soul_in_editor(&n_click, &r_click, cx);
                            }),
                        )
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(8.5))
                                .text_color(if sexists { p.success } else { p.text_muted })
                                .child(if sexists { "●" } else { "+" }),
                        )
                        .child(format!("@{sname}")),
                );
            }

            div()
                .id("bp-memory-drawer")
                .flex()
                .flex_col()
                .gap_1p5()
                .p_2()
                .max_h(px(360.0))
                .overflow_y_scroll()
                .bg(p.bg_elevated)
                .border_b_1()
                .border_color(p.border)
                .child(
                    div()
                        .flex()
                        .flex_col()
                        .gap_1()
                        .p_1p5()
                        .rounded(px(5.0))
                        .bg(p.bg_sidebar)
                        .border_1()
                        .border_color(p.border)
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
                                        .min_w_0()
                                        .child(
                                            div()
                                                .text_size(crate::theme::ui_px(10.5))
                                                .font_weight(FontWeight::SEMIBOLD)
                                                .text_color(p.text_primary)
                                                .child("🗺 拓扑图谱 (Atlas)"),
                                        )
                                        .child(
                                            div()
                                                .px_1()
                                                .rounded(px(3.0))
                                                .bg(if atlas_exists { p.success_bg } else { p.bg_elevated })
                                                .font_family(SharedString::from("Menlo"))
                                                .text_size(crate::theme::ui_px(9.0))
                                                .text_color(if atlas_exists { p.success } else { p.text_muted })
                                                .child(if atlas_building {
                                                    format!("{atlas_level} · L1精炼中")
                                                } else {
                                                    atlas_level.clone()
                                                }),
                                        )
                                        .when(atlas_exists, |el| {
                                            el.child(
                                                div()
                                                    .font_family(SharedString::from("Menlo"))
                                                    .text_size(crate::theme::ui_px(9.0))
                                                    .text_color(p.text_muted)
                                                    .child(format!("{atlas_bytes} B")),
                                            )
                                        }),
                                )
                                .child(
                                    div()
                                        .flex()
                                        .items_center()
                                        .gap_1()
                                        .child(
                                            div()
                                                .id("bp-build-atlas")
                                                .px_1p5()
                                                .py(px(2.0))
                                                .rounded(px(4.0))
                                                .cursor(CursorStyle::PointingHand)
                                                .bg(p.bg_elevated)
                                                .border_1()
                                                .border_color(p.border)
                                                .text_size(crate::theme::ui_px(9.5))
                                                .text_color(p.text_primary)
                                                .hover(move |s| s.bg(p.bg_hover).border_color(p.accent))
                                                .on_mouse_down(
                                                    MouseButton::Left,
                                                    cx.listener(|app, _, _, cx| {
                                                        app.build_project_atlas(None, true, cx);
                                                    }),
                                                )
                                                .child(if atlas_exists { "刷新" } else { "生成" }),
                                        )
                                        .child(
                                            div()
                                                .id("bp-open-atlas-editor")
                                                .px_1p5()
                                                .py(px(2.0))
                                                .rounded(px(4.0))
                                                .cursor(CursorStyle::PointingHand)
                                                .bg(p.accent_bg)
                                                .border_1()
                                                .border_color(p.accent)
                                                .text_size(crate::theme::ui_px(9.5))
                                                .font_weight(FontWeight::MEDIUM)
                                                .text_color(p.accent)
                                                .hover(move |s| s.bg(p.bg_hover))
                                                .on_mouse_down(
                                                    MouseButton::Left,
                                                    cx.listener(|app, _, _, cx| {
                                                        app.open_atlas_file_in_editor(None, cx);
                                                    }),
                                                )
                                                .child("ATLAS.md"),
                                        ),
                                ),
                        )
                        .when(!atlas_source.is_empty(), |el| {
                            el.child(
                                div()
                                    .text_size(crate::theme::ui_px(9.0))
                                    .text_color(p.text_muted)
                                    .truncate()
                                    .child(format!("继承源项目: {atlas_source}")),
                            )
                        }),
                )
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
                                .min_w_0()
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(10.5))
                                        .font_weight(FontWeight::SEMIBOLD)
                                        .text_color(p.text_primary)
                                        .child("记忆 & SOUL"),
                                )
                                .child(
                                    div()
                                        .px_1()
                                        .rounded(px(3.0))
                                        .bg(p.bg_sidebar)
                                        .font_family(SharedString::from("Menlo"))
                                        .text_size(crate::theme::ui_px(9.0))
                                        .text_color(p.accent)
                                        .child(format!("v{mem_ver}")),
                                )
                                .child(
                                    div()
                                        .font_family(SharedString::from("Menlo"))
                                        .text_size(crate::theme::ui_px(9.0))
                                        .text_color(if near_cap { p.warning } else { p.text_muted })
                                        .child(format!("{mem_bytes} B / 16 KiB")),
                                ),
                        )
                        .child(
                            div()
                                .id("bp-open-memory-editor")
                                .px_1p5()
                                .py(px(2.0))
                                .rounded(px(4.0))
                                .cursor(CursorStyle::PointingHand)
                                .bg(p.accent_bg)
                                .border_1()
                                .border_color(p.accent)
                                .text_size(crate::theme::ui_px(9.5))
                                .font_weight(FontWeight::MEDIUM)
                                .text_color(p.accent)
                                .hover(move |s| s.bg(p.bg_hover))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|app, _, _, cx| {
                                        app.open_memory_file_in_editor(cx);
                                    }),
                                )
                                .child("打开 MEMORY.md 编辑"),
                        ),
                )
                .child(
                    div()
                        .p_1p5()
                        .rounded(px(5.0))
                        .bg(p.bg_sidebar)
                        .border_1()
                        .border_color(p.border)
                        .text_size(crate::theme::ui_px(10.0))
                        .line_height(px(15.0))
                        .text_color(if mem_content.is_empty() {
                            p.text_muted
                        } else {
                            p.text_secondary
                        })
                        .child(mem_preview),
                )
                .child(
                    div()
                        .flex()
                        .items_center()
                        .gap_1()
                        .child(div().flex_1().min_w_0().child(self.memory_append_input.clone()))
                        .child(
                            div()
                                .id("bp-append-memory-btn")
                                .px_2()
                                .py(px(4.0))
                                .rounded(px(5.0))
                                .cursor(CursorStyle::PointingHand)
                                .bg(p.accent)
                                .text_color(p.bg_canvas)
                                .text_size(crate::theme::ui_px(10.0))
                                .font_weight(FontWeight::SEMIBOLD)
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|app, _, _, cx| {
                                        app.append_quick_memory_note(cx);
                                    }),
                                )
                                .child("+ 记入记忆"),
                        ),
                )
                .child(
                    div()
                        .pt_1()
                        .border_t_1()
                        .border_color(p.border)
                        .flex()
                        .flex_col()
                        .gap_1()
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(9.5))
                                .font_weight(FontWeight::MEDIUM)
                                .text_color(p.text_muted)
                                .child("角色 SOUL（点击在中列编辑器打开 .hive/roles/<member>.md，支持 ⌘S）"),
                        )
                        .child(soul_chips),
                )
        });

        // Triggers management collapsible drawer
        let triggers_drawer = trig_open.then(|| {
            let is_cron = self.trigger_kind.eq_ignore_ascii_case("cron");
            let cur_wake = if self.trigger_wake_member.trim().is_empty() {
                "coord".to_string()
            } else {
                self.trigger_wake_member.clone()
            };

            let mut wake_chips = div().flex().flex_wrap().items_center().gap(px(3.0));
            let wake_candidates: Vec<String> = if active_members.is_empty() {
                vec!["coord".to_string()]
            } else {
                active_members.clone()
            };
            for (wi, mname) in wake_candidates.iter().enumerate() {
                let act = cur_wake == *mname;
                let target = mname.clone();
                wake_chips = wake_chips.child(
                    div()
                        .id(("bp-trig-wake", wi))
                        .px_1p5()
                        .py(px(1.0))
                        .rounded(px(4.0))
                        .cursor(CursorStyle::PointingHand)
                        .bg(if act { p.accent_bg } else { p.bg_sidebar })
                        .border_1()
                        .border_color(if act { p.accent } else { p.border })
                        .text_size(crate::theme::ui_px(9.5))
                        .text_color(if act { p.accent } else { p.text_secondary })
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                app.trigger_wake_member = target.clone();
                                cx.notify();
                            }),
                        )
                        .child(format!("@{mname}")),
                );
            }

            let quick_presets: [(&str, &str); 3] = [
                ("@every 5m", "cron"),
                ("@hourly", "cron"),
                ("test -f ready.flag", "condition"),
            ];
            let mut preset_row = div().flex().flex_wrap().items_center().gap(px(4.0));
            for (qi, (expr_val, kind_val)) in quick_presets.into_iter().enumerate() {
                let expr_set = expr_val.to_string();
                let kind_set = kind_val.to_string();
                preset_row = preset_row.child(
                    div()
                        .id(("bp-trig-preset", qi))
                        .px_1p5()
                        .py(px(1.0))
                        .rounded(px(4.0))
                        .cursor(CursorStyle::PointingHand)
                        .bg(p.bg_sidebar)
                        .border_1()
                        .border_color(p.border)
                        .font_family(SharedString::from("Menlo"))
                        .text_size(crate::theme::ui_px(9.0))
                        .text_color(p.text_secondary)
                        .hover(move |s| s.bg(p.bg_hover).text_color(p.accent))
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                app.trigger_kind = kind_set.clone();
                                app.trigger_expr_input
                                    .update(cx, |f, cx| f.set_text(expr_set.clone(), cx));
                                cx.notify();
                            }),
                        )
                        .child(expr_val),
                );
            }

            let mut list_box = div().flex().flex_col().gap_1().pt_1().border_t_1().border_color(p.border);
            if self.session_triggers.is_empty() {
                list_box = list_box.child(
                    div()
                        .py_1()
                        .text_size(crate::theme::ui_px(10.0))
                        .text_color(p.text_muted)
                        .child("当前会话暂无触发器。可在上方创建条件等待或定时 Cron 触发器。"),
                );
            } else {
                for (ti, trig) in self.session_triggers.iter().enumerate() {
                    let is_active = trig.status.trim().eq_ignore_ascii_case("active");
                    let (st_bg, st_fg) = match trig.status.trim().to_ascii_lowercase().as_str() {
                        "active" => (p.success_bg, p.success),
                        "fired" => (p.accent_bg, p.accent),
                        "expired" => (p.warning_bg, p.warning),
                        _ => (p.bg_sidebar, p.text_muted),
                    };
                    let kind_label = if trig.kind.eq_ignore_ascii_case("cron") {
                        "Cron"
                    } else {
                        "条件"
                    };
                    let runs_text = if trig.max_runs > 0 {
                        format!("{}/{} 次", trig.run_count, trig.max_runs)
                    } else {
                        format!("已运行 {} 次", trig.run_count)
                    };
                    let tid_cancel = trig.id.clone();

                    list_box = list_box.child(
                        div()
                            .flex()
                            .flex_col()
                            .gap(px(2.0))
                            .p_1p5()
                            .rounded(px(5.0))
                            .bg(p.bg_sidebar)
                            .border_1()
                            .border_color(if is_active { p.border_strong } else { p.border })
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
                                            .min_w_0()
                                            .flex_1()
                                            .child(
                                                div()
                                                    .px_1()
                                                    .rounded(px(3.0))
                                                    .bg(p.info_bg)
                                                    .text_size(crate::theme::ui_px(8.5))
                                                    .font_weight(FontWeight::SEMIBOLD)
                                                    .text_color(p.info)
                                                    .child(kind_label),
                                            )
                                            .child(
                                                div()
                                                    .flex_1()
                                                    .min_w_0()
                                                    .font_family(SharedString::from("Menlo"))
                                                    .text_size(crate::theme::ui_px(10.0))
                                                    .text_color(p.text_primary)
                                                    .truncate()
                                                    .child(trig.expr.clone()),
                                            ),
                                    )
                                    .child(
                                        div()
                                            .flex()
                                            .items_center()
                                            .gap_1()
                                            .flex_shrink_0()
                                            .child(
                                                div()
                                                    .px_1()
                                                    .py(px(0.5))
                                                    .rounded(px(3.0))
                                                    .bg(st_bg)
                                                    .text_size(crate::theme::ui_px(8.5))
                                                    .font_weight(FontWeight::MEDIUM)
                                                    .text_color(st_fg)
                                                    .child(trig.status.clone()),
                                            )
                                            .when(is_active, |r| {
                                                r.child(
                                                    div()
                                                        .id(("bp-trig-cancel", ti))
                                                        .px_1p5()
                                                        .py(px(0.5))
                                                        .rounded(px(3.0))
                                                        .cursor(CursorStyle::PointingHand)
                                                        .bg(p.danger_bg)
                                                        .text_size(crate::theme::ui_px(9.0))
                                                        .font_weight(FontWeight::MEDIUM)
                                                        .text_color(p.danger)
                                                        .hover(move |s| s.opacity(0.85))
                                                        .on_mouse_down(
                                                            MouseButton::Left,
                                                            cx.listener(move |app, _, _, cx| {
                                                                app.cancel_session_trigger(
                                                                    &tid_cancel, cx,
                                                                );
                                                            }),
                                                        )
                                                        .child("取消"),
                                                )
                                            }),
                                    ),
                            )
                            .child(
                                div()
                                    .flex()
                                    .flex_wrap()
                                    .items_center()
                                    .gap_1p5()
                                    .text_size(crate::theme::ui_px(9.0))
                                    .text_color(p.text_muted)
                                    .child(
                                        div()
                                            .text_color(p.accent)
                                            .child(format!("→@{}", trig.wake_member)),
                                    )
                                    .child(runs_text)
                                    .when(!trig.last_result.trim().is_empty(), |r| {
                                        r.child(
                                            div()
                                                .truncate()
                                                .child(trig.last_result.trim().to_string()),
                                        )
                                    }),
                            ),
                    );
                }
            }

            div()
                .id("bp-triggers-drawer")
                .flex()
                .flex_col()
                .gap_1p5()
                .p_2()
                .max_h(px(360.0))
                .overflow_y_scroll()
                .bg(p.bg_elevated)
                .border_b_1()
                .border_color(p.border)
                .child(
                    div()
                        .flex()
                        .items_center()
                        .justify_between()
                        .gap_1()
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(10.5))
                                .font_weight(FontWeight::SEMIBOLD)
                                .text_color(p.text_primary)
                                .child("+ 新建触发器"),
                        )
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .gap(px(3.0))
                                .child(
                                    div()
                                        .id("bp-trig-kind-cond")
                                        .px_1p5()
                                        .py(px(1.5))
                                        .rounded(px(4.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .bg(if !is_cron { p.accent_bg } else { p.bg_sidebar })
                                        .border_1()
                                        .border_color(if !is_cron { p.accent } else { p.border })
                                        .text_size(crate::theme::ui_px(9.5))
                                        .text_color(if !is_cron {
                                            p.accent
                                        } else {
                                            p.text_secondary
                                        })
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(|app, _, _, cx| {
                                                app.trigger_kind = "condition".to_string();
                                                cx.notify();
                                            }),
                                        )
                                        .child("条件等待"),
                                )
                                .child(
                                    div()
                                        .id("bp-trig-kind-cron")
                                        .px_1p5()
                                        .py(px(1.5))
                                        .rounded(px(4.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .bg(if is_cron { p.accent_bg } else { p.bg_sidebar })
                                        .border_1()
                                        .border_color(if is_cron { p.accent } else { p.border })
                                        .text_size(crate::theme::ui_px(9.5))
                                        .text_color(if is_cron {
                                            p.accent
                                        } else {
                                            p.text_secondary
                                        })
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(|app, _, _, cx| {
                                                app.trigger_kind = "cron".to_string();
                                                cx.notify();
                                            }),
                                        )
                                        .child("定时 Cron"),
                                ),
                        ),
                )
                .child(self.trigger_expr_input.clone())
                .child(preset_row)
                .child(
                    div()
                        .flex()
                        .items_center()
                        .gap_1()
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(9.5))
                                .text_color(p.text_muted)
                                .flex_shrink_0()
                                .child("唤醒:"),
                        )
                        .child(wake_chips),
                )
                .child(
                    div()
                        .flex()
                        .items_center()
                        .gap_1()
                        .child(div().flex_1().min_w_0().child(self.trigger_prompt_input.clone()))
                        .child(
                            div()
                                .id("bp-trig-create-btn")
                                .px_2()
                                .py(px(4.0))
                                .rounded(px(5.0))
                                .cursor(CursorStyle::PointingHand)
                                .bg(p.accent)
                                .text_color(p.bg_canvas)
                                .text_size(crate::theme::ui_px(10.0))
                                .font_weight(FontWeight::SEMIBOLD)
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|app, _, _, cx| {
                                        app.submit_new_trigger(cx);
                                    }),
                                )
                                .child("创建"),
                        ),
                )
                .child(list_box)
        });

        // Collapsible compact PLAN & Write-Lock Card (read-first summary; click Edit for inputs)
        let plan_section = if self.plan_card_collapsed {
            let summary = if !plan.goal_title.trim().is_empty() {
                plan.goal_title.clone()
            } else {
                "点击展开查看全局 PLAN、写锁与 DAG 线程".to_string()
            };
            div()
                .id("bp-plan-collapsed-bar")
                .flex()
                .items_center()
                .justify_between()
                .gap_2()
                .px_2p5()
                .py_1()
                .bg(p.bg_elevated)
                .border_b_1()
                .border_color(p.border)
                .cursor(CursorStyle::PointingHand)
                .hover(move |s| s.bg(p.bg_hover))
                .on_mouse_down(
                    MouseButton::Left,
                    cx.listener(|app, _, _, cx| {
                        app.plan_card_collapsed = false;
                        cx.notify();
                    }),
                )
                .child(
                    div()
                        .flex_1()
                        .min_w_0()
                        .text_size(crate::theme::ui_px(11.0))
                        .text_color(p.text_secondary)
                        .truncate()
                        .child(format!("PLAN · {summary}")),
                )
                .child(
                    div()
                        .text_size(crate::theme::ui_px(10.0))
                        .text_color(p.accent)
                        .child("展开"),
                )
        } else {
            let plan_editing = self.board_plan_editing;
            let dag_expanded = self.board_dag_expanded || self.plan_add_thread_open;
            let mut card = div()
                .id("bp-plan-expanded-card")
                .flex()
                .flex_col()
                .gap_1p5()
                .px_2p5()
                .py_2()
                .max_h(px(if dag_expanded || plan_editing {
                    380.0
                } else {
                    210.0
                }))
                .overflow_y_scroll()
                .bg(p.bg_elevated)
                .border_b_1()
                .border_color(p.border)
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
                                .text_size(crate::theme::ui_px(10.5))
                                .font_weight(FontWeight::SEMIBOLD)
                                .text_color(p.text_secondary)
                                .child(ui_icon(UiIcon::ClipboardList, 12.0, p.accent))
                                .child("全局计划"),
                        )
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .gap_1()
                                .child(
                                    div()
                                        .id("bp-toggle-plan-edit")
                                        .px_1p5()
                                        .py(px(1.5))
                                        .rounded(px(4.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .bg(if plan_editing {
                                            p.accent_bg
                                        } else {
                                            p.bg_sidebar
                                        })
                                        .border_1()
                                        .border_color(if plan_editing {
                                            p.accent
                                        } else {
                                            p.border
                                        })
                                        .text_size(crate::theme::ui_px(9.5))
                                        .text_color(if plan_editing {
                                            p.accent
                                        } else {
                                            p.text_secondary
                                        })
                                        .hover(move |s| {
                                            s.bg(p.bg_hover).text_color(p.text_primary)
                                        })
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(|app, _, _, cx| {
                                                app.board_plan_editing = !app.board_plan_editing;
                                                cx.notify();
                                            }),
                                        )
                                        .child(if plan_editing { "取消编辑" } else { "编辑" }),
                                )
                                .child(
                                    div()
                                        .id("bp-collapse-plan-btn")
                                        .px_1p5()
                                        .py(px(1.5))
                                        .rounded(px(4.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .text_size(crate::theme::ui_px(9.5))
                                        .text_color(p.text_muted)
                                        .hover(move |s| {
                                            s.bg(p.bg_hover).text_color(p.text_primary)
                                        })
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(|app, _, _, cx| {
                                                app.plan_card_collapsed = true;
                                                cx.notify();
                                            }),
                                        )
                                        .child("收起 ▴"),
                                ),
                        ),
                );

            if plan_editing {
                card = card
                    .child(self.plan_title_input.clone())
                    .child(self.plan_line_input.clone())
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .justify_end()
                            .gap_1()
                            .child(
                                div()
                                    .id("btn-cancel-plan")
                                    .px_2()
                                    .py(px(3.0))
                                    .rounded(px(5.0))
                                    .bg(p.bg_sidebar)
                                    .border_1()
                                    .border_color(p.border)
                                    .text_color(p.text_secondary)
                                    .text_size(crate::theme::ui_px(10.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| {
                                            app.board_plan_editing = false;
                                            cx.notify();
                                        }),
                                    )
                                    .child("取消"),
                            )
                            .child(
                                div()
                                    .id("btn-save-plan")
                                    .px_2()
                                    .py(px(3.0))
                                    .rounded(px(5.0))
                                    .bg(p.accent)
                                    .text_color(p.bg_canvas)
                                    .text_size(crate::theme::ui_px(10.0))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .cursor(CursorStyle::PointingHand)
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| {
                                            app.save_plan_changes(cx);
                                        }),
                                    )
                                    .child("保存 PLAN"),
                            ),
                    );
            } else {
                let goal_title = plan.goal_title.trim().to_string();
                let goal_line = plan.goal_line.trim().to_string();
                if goal_title.is_empty() && goal_line.is_empty() {
                    card = card.child(
                        div()
                            .text_size(crate::theme::ui_px(11.0))
                            .text_color(p.text_muted)
                            .child("暂未设置全局目标标题，点击右上角「编辑」填写"),
                    );
                } else {
                    if !goal_title.is_empty() {
                        card = card.child(
                            div()
                                .text_size(crate::theme::ui_px(12.0))
                                .font_weight(FontWeight::SEMIBOLD)
                                .line_height(px(18.0))
                                .text_color(p.text_primary)
                                .child(goal_title),
                        );
                    }
                    if !goal_line.is_empty() {
                        card = card.child(
                            div()
                                .text_size(crate::theme::ui_px(11.0))
                                .line_height(px(17.0))
                                .text_color(p.text_secondary)
                                .child(goal_line),
                        );
                    }
                }
            }

            // Multi-repo target sub-repo selector + single-row compact write-lock transfer chips
            if !active_members.is_empty() {
                let mut lock_sec = div()
                    .flex()
                    .flex_col()
                    .gap_1()
                    .pt_1()
                    .border_t_1()
                    .border_color(p.border);

                if has_multi_leases {
                    let mut repo_sel_row = div()
                        .flex()
                        .flex_wrap()
                        .items_center()
                        .gap_1()
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(10.0))
                                .text_color(p.text_muted)
                                .child("目标子仓:"),
                        );
                    for (ri, (rroot, rshort, rowner)) in active_leases.iter().enumerate() {
                        let is_sel = ri == selected_lease_idx;
                        let r_set = rroot.clone();
                        repo_sel_row = repo_sel_row.child(
                            div()
                                .id(("bp-lock-repo-chip", ri))
                                .px_1p5()
                                .py(px(1.0))
                                .rounded(px(4.0))
                                .cursor(CursorStyle::PointingHand)
                                .bg(if is_sel { p.accent_bg } else { p.bg_sidebar })
                                .border_1()
                                .border_color(if is_sel { p.accent } else { p.border })
                                .font_family(SharedString::from("Menlo"))
                                .text_size(crate::theme::ui_px(9.5))
                                .text_color(if is_sel { p.accent } else { p.text_secondary })
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(move |app, _, _, cx| {
                                        app.selected_lock_repo = r_set.clone();
                                        cx.notify();
                                    }),
                                )
                                .child(format!("{rshort} (🔒@{rowner})")),
                        );
                    }
                    lock_sec = lock_sec.child(repo_sel_row);
                }

                let lock_label = if has_multi_leases {
                    format!("写锁 [{selected_lease_short}]:")
                } else {
                    "写锁:".to_string()
                };
                let mut lock_row = div()
                    .flex()
                    .flex_wrap()
                    .items_center()
                    .gap_1()
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(10.0))
                            .text_color(p.text_muted)
                            .child(lock_label),
                    );
                for (i, mname) in active_members.iter().enumerate() {
                    let is_holder = *mname == selected_lease_owner;
                    let target = mname.clone();
                    let target_repo = selected_lease_root.clone();
                    lock_row = lock_row.child(
                        div()
                            .id(("bp-lock-chip", i))
                            .px_1p5()
                            .py(px(1.0))
                            .rounded(px(4.0))
                            .bg(if is_holder {
                                p.warning_bg
                            } else {
                                p.bg_sidebar
                            })
                            .border_1()
                            .border_color(if is_holder { p.warning } else { p.border })
                            .cursor(CursorStyle::PointingHand)
                            .text_size(crate::theme::ui_px(10.0))
                            .text_color(if is_holder {
                                p.warning
                            } else {
                                p.text_secondary
                            })
                            .hover(move |s| s.bg(p.bg_hover).text_color(p.text_primary))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(move |app, _, _, cx| {
                                    if !is_holder {
                                        if has_multi_leases {
                                            app.transfer_repo_lock_to(&target_repo, &target, cx);
                                        } else {
                                            app.transfer_lock_to(&target, cx);
                                        }
                                    }
                                }),
                            )
                            .child(if is_holder {
                                format!("🔒 @{mname}")
                            } else {
                                format!("→ @{mname}")
                            }),
                    );
                }
                lock_sec = lock_sec.child(lock_row);
                card = card.child(lock_sec);
            }

            // Compact tasks/threads readout when present
            if !plan.tasks.is_empty() {
                let mut tasks_box = div()
                    .flex()
                    .flex_col()
                    .gap(px(3.0))
                    .pt_1()
                    .border_t_1()
                    .border_color(p.border);
                for (k, v) in plan.tasks {
                    tasks_box = tasks_box.child(
                        div()
                            .flex()
                            .items_start()
                            .gap_1()
                            .text_size(crate::theme::ui_px(10.5))
                            .child(
                                div()
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .text_color(p.accent)
                                    .child(format!("@{k}:")),
                            )
                            .child(
                                div()
                                    .flex_1()
                                    .min_w_0()
                                    .text_color(p.text_secondary)
                                    .child(v),
                            ),
                    );
                }
                card = card.child(tasks_box);
            }

            // Collapsible PLAN DAG threads accordion + "+ 添加线程" form
            {
                let thread_count = plan.threads.len();
                let done_count = plan
                    .threads
                    .iter()
                    .filter(|t| t.status.trim().eq_ignore_ascii_case("done"))
                    .count();
                let add_open = self.plan_add_thread_open;
                let mut th_box = div()
                    .flex()
                    .flex_col()
                    .gap(px(4.0))
                    .pt_1()
                    .border_t_1()
                    .border_color(p.border)
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .justify_between()
                            .gap_1()
                            .child(
                                div()
                                    .id("bp-toggle-dag-accordion")
                                    .flex()
                                    .items_center()
                                    .gap_1()
                                    .cursor(CursorStyle::PointingHand)
                                    .rounded(px(4.0))
                                    .px_1()
                                    .py(px(1.0))
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| {
                                            app.board_dag_expanded = !app.board_dag_expanded;
                                            cx.notify();
                                        }),
                                    )
                                    .child(
                                        div()
                                            .text_size(crate::theme::ui_px(9.5))
                                            .text_color(p.text_muted)
                                            .child(if dag_expanded { "▾" } else { "▸" }),
                                    )
                                    .child(
                                        div()
                                            .text_size(crate::theme::ui_px(10.0))
                                            .font_weight(FontWeight::SEMIBOLD)
                                            .text_color(p.text_secondary)
                                            .child(format!("DAG 线程 ({done_count}/{thread_count})")),
                                    )
                                    .when(thread_count > 0 && done_count == thread_count, |r| {
                                        r.child(
                                            div()
                                                .px_1()
                                                .py(px(0.5))
                                                .rounded(px(3.0))
                                                .bg(p.success_bg)
                                                .text_size(crate::theme::ui_px(8.5))
                                                .font_weight(FontWeight::MEDIUM)
                                                .text_color(p.success)
                                                .child("全部完成"),
                                        )
                                    }),
                            )
                            .child(
                                div()
                                    .id("bp-toggle-add-thread")
                                    .px_1p5()
                                    .py(px(1.0))
                                    .rounded(px(4.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .bg(if add_open { p.accent_bg } else { p.bg_sidebar })
                                    .border_1()
                                    .border_color(if add_open { p.accent } else { p.border })
                                    .text_size(crate::theme::ui_px(9.5))
                                    .text_color(if add_open { p.accent } else { p.text_secondary })
                                    .hover(move |s| s.bg(p.bg_hover).text_color(p.text_primary))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| {
                                            app.plan_add_thread_open = !app.plan_add_thread_open;
                                            if app.plan_add_thread_open {
                                                app.board_dag_expanded = true;
                                            }
                                            cx.notify();
                                        }),
                                    )
                                    .child(if add_open {
                                        "收起表单"
                                    } else {
                                        "+ 添加线程"
                                    }),
                            ),
                    );

                if dag_expanded {
                    for (th_idx, th) in plan.threads.into_iter().enumerate() {
                    let st_lower = th.status.trim().to_ascii_lowercase();
                    let can_complete =
                        !th.id.trim().is_empty() && matches!(st_lower.as_str(), "pending" | "in_progress" | "");
                    let (st_bg, st_fg) = match st_lower.as_str() {
                        "done" => (p.success_bg, p.success),
                        "in_progress" => (p.accent_bg, p.accent),
                        "blocked" => (p.danger_bg, p.danger),
                        _ => (p.bg_sidebar, p.text_muted),
                    };
                    let deps_str = if th.deps.is_empty() {
                        String::new()
                    } else {
                        format!("← {}", th.deps.join(", "))
                    };
                    let deliverable_summary = if !th.deliverable.trim().is_empty() {
                        th.deliverable.trim().to_string()
                    } else {
                        th.summary.trim().to_string()
                    };
                    let short_sha = compact_commit_ref(&th.commit_sha);
                    let has_meta_row = !deps_str.is_empty()
                        || !deliverable_summary.is_empty()
                        || !short_sha.is_empty()
                        || th.post_seq > 0;
                    let th_id_done = th.id.clone();
                    let th_name_done = th.name.clone();

                    let mut th_item = div().flex().flex_col().gap(px(2.0)).child(
                        div()
                            .flex()
                            .items_center()
                            .justify_between()
                            .gap_1()
                            .text_size(crate::theme::ui_px(10.5))
                            .child(
                                div()
                                    .flex()
                                    .items_center()
                                    .gap_1()
                                    .flex_1()
                                    .min_w_0()
                                    .when(!th.id.trim().is_empty(), |r| {
                                        r.child(
                                            div()
                                                .px_1()
                                                .rounded(px(3.0))
                                                .bg(p.bg_sidebar)
                                                .font_family(SharedString::from("Menlo"))
                                                .text_size(crate::theme::ui_px(9.0))
                                                .text_color(p.text_muted)
                                                .child(th.id.clone()),
                                        )
                                    })
                                    .child(
                                        div()
                                            .flex_1()
                                            .min_w_0()
                                            .text_color(p.text_primary)
                                            .truncate()
                                            .child(th.name),
                                    )
                                    .when(!th.owner.trim().is_empty(), |r| {
                                        r.child(
                                            div()
                                                .text_size(crate::theme::ui_px(9.5))
                                                .text_color(p.text_muted)
                                                .child(format!("@{}", th.owner.trim())),
                                        )
                                    }),
                            )
                            .child(
                                div()
                                    .flex()
                                    .items_center()
                                    .gap(px(3.0))
                                    .flex_shrink_0()
                                    .child(
                                        div()
                                            .px_1()
                                            .py(px(1.0))
                                            .rounded(px(3.0))
                                            .bg(st_bg)
                                            .text_size(crate::theme::ui_px(9.0))
                                            .font_weight(FontWeight::MEDIUM)
                                            .text_color(st_fg)
                                            .child(th.status),
                                    )
                                    .when(can_complete, |r| {
                                        r.child(
                                            div()
                                                .id(("bp-complete-thread", th_idx))
                                                .px_1p5()
                                                .py(px(0.5))
                                                .rounded(px(3.0))
                                                .cursor(CursorStyle::PointingHand)
                                                .bg(p.success_bg)
                                                .border_1()
                                                .border_color(p.success)
                                                .text_size(crate::theme::ui_px(9.5))
                                                .font_weight(FontWeight::BOLD)
                                                .text_color(p.success)
                                                .tooltip(ui_tooltip(
                                                    "一键完成线程并解锁下游 DAG",
                                                    format!("complete_thread_id={th_id_done}"),
                                                    p,
                                                ))
                                                .hover(move |s| s.opacity(0.85))
                                                .on_mouse_down(
                                                    MouseButton::Left,
                                                    cx.listener(move |app, _, _, cx| {
                                                        app.complete_plan_thread(
                                                            &th_id_done,
                                                            &th_name_done,
                                                            cx,
                                                        );
                                                    }),
                                                )
                                                .child("✓"),
                                        )
                                    }),
                            ),
                    );

                    if has_meta_row {
                        th_item = th_item.child(
                            div()
                                .flex()
                                .flex_wrap()
                                .items_center()
                                .gap_1()
                                .pl_1()
                                .when(!deps_str.is_empty(), |r| {
                                    r.child(
                                        div()
                                            .px_1()
                                            .py(px(0.5))
                                            .rounded(px(3.0))
                                            .bg(p.info_bg)
                                            .font_family(SharedString::from("Menlo"))
                                            .text_size(crate::theme::ui_px(9.0))
                                            .text_color(p.info)
                                            .child(deps_str),
                                    )
                                })
                                .when(!deliverable_summary.is_empty(), |r| {
                                    r.child(
                                        div()
                                            .flex_1()
                                            .min_w_0()
                                            .text_size(crate::theme::ui_px(9.5))
                                            .text_color(p.text_secondary)
                                            .truncate()
                                            .child(format!("产出: {deliverable_summary}")),
                                    )
                                })
                                .when(!short_sha.is_empty(), |r| {
                                    r.child(
                                        div()
                                            .px_1()
                                            .rounded(px(3.0))
                                            .bg(p.bg_sidebar)
                                            .font_family(SharedString::from("Menlo"))
                                            .text_size(crate::theme::ui_px(8.5))
                                            .text_color(p.text_muted)
                                            .child(short_sha),
                                    )
                                })
                                .when(th.post_seq > 0, |r| {
                                    r.child(
                                        div()
                                            .font_family(SharedString::from("Menlo"))
                                            .text_size(crate::theme::ui_px(9.0))
                                            .text_color(p.text_muted)
                                            .child(format!("#{}", th.post_seq)),
                                    )
                                }),
                        );
                    }
                    th_box = th_box.child(th_item);
                }
                }

                if add_open {
                    let mut owner_chips = div().flex().flex_wrap().items_center().gap(px(3.0));
                    for (oi, mname) in active_members.iter().take(6).enumerate() {
                        let m_set = mname.clone();
                        owner_chips = owner_chips.child(
                            div()
                                .id(("bp-dag-owner", oi))
                                .px_1()
                                .py(px(0.5))
                                .rounded(px(3.0))
                                .cursor(CursorStyle::PointingHand)
                                .bg(p.bg_canvas)
                                .border_1()
                                .border_color(p.border)
                                .text_size(crate::theme::ui_px(9.0))
                                .text_color(p.text_secondary)
                                .hover(move |s| s.border_color(p.accent).text_color(p.accent))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(move |app, _, _, cx| {
                                        app.plan_thread_owner_input
                                            .update(cx, |f, cx| f.set_text(m_set.clone(), cx));
                                        cx.notify();
                                    }),
                                )
                                .child(format!("@{mname}")),
                        );
                    }

                    th_box = th_box.child(
                        div()
                            .flex()
                            .flex_col()
                            .gap_1()
                            .p_1p5()
                            .mt_1()
                            .rounded(px(5.0))
                            .bg(p.bg_sidebar)
                            .border_1()
                            .border_color(p.border_strong)
                            .child(
                                div()
                                    .flex()
                                    .gap_1()
                                    .child(
                                        div()
                                            .w(px(92.0))
                                            .flex_shrink_0()
                                            .child(self.plan_thread_id_input.clone()),
                                    )
                                    .child(
                                        div()
                                            .flex_1()
                                            .min_w_0()
                                            .child(self.plan_thread_name_input.clone()),
                                    ),
                            )
                            .child(
                                div()
                                    .flex()
                                    .gap_1()
                                    .child(
                                        div()
                                            .flex_1()
                                            .min_w_0()
                                            .child(self.plan_thread_owner_input.clone()),
                                    )
                                    .child(
                                        div()
                                            .flex_1()
                                            .min_w_0()
                                            .child(self.plan_thread_deps_input.clone()),
                                    ),
                            )
                            .when(!active_members.is_empty(), |box_el| {
                                box_el.child(owner_chips)
                            })
                            .child(self.plan_thread_deliverable_input.clone())
                            .child(
                                div()
                                    .flex()
                                    .items_center()
                                    .justify_end()
                                    .gap_1()
                                    .child(
                                        div()
                                            .id("bp-dag-cancel")
                                            .px_2()
                                            .py(px(2.5))
                                            .rounded(px(4.0))
                                            .cursor(CursorStyle::PointingHand)
                                            .bg(p.bg_canvas)
                                            .border_1()
                                            .border_color(p.border)
                                            .text_size(crate::theme::ui_px(9.5))
                                            .text_color(p.text_secondary)
                                            .on_mouse_down(
                                                MouseButton::Left,
                                                cx.listener(|app, _, _, cx| {
                                                    app.plan_add_thread_open = false;
                                                    cx.notify();
                                                }),
                                            )
                                            .child("取消"),
                                    )
                                    .child(
                                        div()
                                            .id("bp-dag-submit")
                                            .px_2()
                                            .py(px(2.5))
                                            .rounded(px(4.0))
                                            .cursor(CursorStyle::PointingHand)
                                            .bg(p.accent)
                                            .text_size(crate::theme::ui_px(9.5))
                                            .font_weight(FontWeight::SEMIBOLD)
                                            .text_color(p.bg_canvas)
                                            .on_mouse_down(
                                                MouseButton::Left,
                                                cx.listener(|app, _, _, cx| {
                                                    app.add_plan_thread_from_form(cx);
                                                }),
                                            )
                                            .child("添加并保存"),
                                    ),
                            ),
                    );
                }

                card = card.child(th_box);
            }

            card
        };

        // Middle full-height `#seq` structured message stream
        let mut stream = div()
            .id("right-board-scroll")
            .flex()
            .flex_col()
            .flex_1()
            .min_h_0()
            .overflow_y_scroll()
            .p_2()
            .gap_1p5();

        if self.board_posts.is_empty() {
            stream = stream.child(
                div()
                    .p_3()
                    .text_size(crate::theme::ui_px(11.5))
                    .text_color(p.text_muted)
                    .child("留言板暂无记录。可在下方以 @human 身份发帖点名任意成员。"),
            );
        } else {
            for (p_idx, post) in self.board_posts.iter().rev().take(150).enumerate() {
                let (type_label, badge_bg, badge_color) = match post.post_type.as_str() {
                    "HUMAN_STEER" => ("指令", p.accent_bg, p.accent),
                    "BLOCKER" => ("阻塞", p.danger_bg, p.danger),
                    "CHANGES_REQUESTED" => ("退回修改", p.danger_bg, p.danger),
                    "SYSTEM_ALERT" => ("告警", p.danger_bg, p.danger),
                    "REVIEW" if post.verdict.eq_ignore_ascii_case("CHANGES_REQUESTED") => {
                        ("评审退回", p.danger_bg, p.danger)
                    }
                    "REVIEW" => ("评审", p.info_bg, p.info),
                    "APPROVAL" => ("通过", p.success_bg, p.success),
                    "PATCH" => ("补丁", p.success_bg, p.success),
                    "PROGRESS" => ("进展", p.bg_sidebar, p.text_muted),
                    "QUESTION" => ("提问", p.warning_bg, p.warning),
                    "DECISION" => ("决策", p.accent_bg, p.accent),
                    other => (other, p.info_bg, p.info),
                };
                let post_copy_payload = if post.title.trim().is_empty() {
                    post.body.clone()
                } else if post.body.trim().is_empty() {
                    post.title.clone()
                } else {
                    format!("{}\n\n{}", post.title.trim(), post.body)
                };
                let post_seq_copy = post.seq;
                let post_seq_fold = post.seq;
                let code_bg_inline = if p.is_dark { p.bg_canvas } else { p.bg_sidebar };
                let code_fg_inline = if p.is_dark { p.info } else { p.accent };

                // Cached O(1) native Markdown parsing for post.body
                let parsed_blocks: Option<Arc<Vec<crate::fs_browser::MarkdownBlock>>> =
                    if post.body.trim().is_empty() {
                        None
                    } else {
                        let mut hasher = DefaultHasher::new();
                        post.body.hash(&mut hasher);
                        let body_hash = hasher.finish();
                        let cached_opt = {
                            let cache = self.board_md_cache.borrow();
                            cache.get(&post.seq).and_then(|(tid, h, blocks)| {
                                (*tid == p.id && *h == body_hash).then(|| blocks.clone())
                            })
                        };
                        if let Some(blocks) = cached_opt {
                            Some(blocks)
                        } else {
                            let parsed = Arc::new(crate::fs_browser::parse_markdown_blocks(
                                &post.body, &p,
                            ));
                            self.board_md_cache
                                .borrow_mut()
                                .insert(post.seq, (p.id, body_hash, parsed.clone()));
                            Some(parsed)
                        }
                    };
                let total_blocks = parsed_blocks.as_ref().map(|b| b.len()).unwrap_or(0);
                let is_long_post = total_blocks > 10 || post.body.chars().count() > 900;
                let is_post_expanded = if !is_long_post {
                    true
                } else if p_idx < 3 {
                    !self.board_collapsed_posts.contains(&post.seq)
                } else {
                    self.board_expanded_posts.contains(&post.seq)
                };
                let body_md_view = parsed_blocks.as_ref().map(|blocks| {
                    let preview_len = if is_post_expanded {
                        blocks.len()
                    } else {
                        blocks.len().min(5)
                    };
                    crate::workspace::center_stage::render_compact_markdown_blocks(
                        &blocks[..preview_len],
                        &format!("bp-md-{}", post.seq),
                        &p,
                        post.silent,
                        cx,
                    )
                });
                let mentions_str = if post.mentions.is_empty() {
                    String::new()
                } else {
                    post.mentions
                        .iter()
                        .map(|m| format!("@{m}"))
                        .collect::<Vec<_>>()
                        .join(" ")
                };
                let author_for_reply = post.author.clone();
                let author_for_dec_reply = post.author.clone();
                let has_untrusted = !post.untrusted_source.trim().is_empty();
                let untrusted_src = post.untrusted_source.trim().to_string();
                let lock_badge_text = if post.lock_after.is_empty() {
                    String::new()
                } else if !post.lock_repo.trim().is_empty() {
                    format!("🔒[{}]→@{}", post.lock_repo.trim(), post.lock_after)
                } else {
                    format!("🔒→@{}", post.lock_after)
                };
                let has_decision = post.has_decision_card();
                let decision_answered = post.is_decision_answered();

                let decision_card = has_decision.then(|| {
                    let mut dec = div()
                        .flex()
                        .flex_col()
                        .gap_1p5()
                        .mt_1()
                        .p_2()
                        .rounded(px(6.0))
                        .bg(if decision_answered {
                            p.bg_sidebar
                        } else {
                            p.bg_canvas
                        })
                        .border_1()
                        .border_color(if decision_answered {
                            p.success
                        } else {
                            p.accent
                        });

                    dec = dec.child(
                        div()
                            .flex()
                            .items_center()
                            .justify_between()
                            .gap_1()
                            .child(
                                div()
                                    .px_1p5()
                                    .py(px(1.0))
                                    .rounded(px(4.0))
                                    .bg(if decision_answered {
                                        p.success_bg
                                    } else {
                                        p.accent_bg
                                    })
                                    .text_size(crate::theme::ui_px(9.0))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .text_color(if decision_answered {
                                        p.success
                                    } else {
                                        p.accent
                                    })
                                    .child(if decision_answered {
                                        "人类决策卡 · 已完成"
                                    } else {
                                        "⚡ 需要人类决策"
                                    }),
                            ),
                    );

                    if !post.ask.trim().is_empty() {
                        dec = dec.child(
                            div()
                                .text_size(crate::theme::ui_px(12.0))
                                .font_weight(FontWeight::SEMIBOLD)
                                .text_color(p.text_primary)
                                .child(post.ask.clone()),
                        );
                    }

                    if !decision_answered {
                        if !post.options.is_empty() {
                            let mut opts_box = div().flex().flex_col().gap_1();
                            for (opt_idx, opt) in post.options.iter().enumerate() {
                                let label = if !opt.label.trim().is_empty() {
                                    opt.label.trim().to_string()
                                } else if !opt.id.trim().is_empty() {
                                    opt.id.trim().to_string()
                                } else {
                                    format!("选项 {}", opt_idx + 1)
                                };
                                let choice_val = {
                                    let raw = opt.id_or_label();
                                    if raw.is_empty() {
                                        format!("{}", opt_idx + 1)
                                    } else {
                                        raw.to_string()
                                    }
                                };
                                let seq_for_click = post.seq;
                                let is_rec = opt.recommended;
                                let desc = opt.description.trim().to_string();

                                opts_box = opts_box.child(
                                    div()
                                        .id(SharedString::from(format!(
                                            "bp-dec-{}-opt-{}",
                                            post.seq, opt_idx
                                        )))
                                        .flex()
                                        .flex_col()
                                        .gap(px(2.0))
                                        .px_2()
                                        .py_1p5()
                                        .rounded(px(5.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .bg(if is_rec {
                                            p.accent_bg
                                        } else {
                                            p.bg_elevated
                                        })
                                        .border_1()
                                        .border_color(if is_rec {
                                            p.accent
                                        } else {
                                            p.border_strong
                                        })
                                        .hover(move |s| {
                                            s.bg(if is_rec { p.accent_bg } else { p.bg_hover })
                                                .border_color(p.accent)
                                        })
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, _, cx| {
                                                app.answer_decision_card(
                                                    seq_for_click,
                                                    choice_val.clone(),
                                                    cx,
                                                );
                                            }),
                                        )
                                        .child(
                                            div()
                                                .flex()
                                                .items_center()
                                                .justify_between()
                                                .gap_1p5()
                                                .child(
                                                    div()
                                                        .flex()
                                                        .items_center()
                                                        .gap_1()
                                                        .flex_1()
                                                        .min_w_0()
                                                        .child(
                                                            div()
                                                                .font_family(SharedString::from(
                                                                    "Menlo",
                                                                ))
                                                                .text_size(crate::theme::ui_px(
                                                                    10.5,
                                                                ))
                                                                .font_weight(FontWeight::BOLD)
                                                                .text_color(if is_rec {
                                                                    p.accent
                                                                } else {
                                                                    p.text_muted
                                                                })
                                                                .child(format!("{}.", opt_idx + 1)),
                                                        )
                                                        .child(
                                                            div()
                                                                .flex_1()
                                                                .min_w_0()
                                                                .text_size(crate::theme::ui_px(
                                                                    11.5,
                                                                ))
                                                                .font_weight(if is_rec {
                                                                    FontWeight::SEMIBOLD
                                                                } else {
                                                                    FontWeight::MEDIUM
                                                                })
                                                                .text_color(p.text_primary)
                                                                .child(label),
                                                        ),
                                                )
                                                .when(is_rec, |row| {
                                                    row.child(
                                                        div()
                                                            .px_1p5()
                                                            .py(px(1.0))
                                                            .rounded(px(4.0))
                                                            .bg(p.accent)
                                                            .text_color(p.bg_canvas)
                                                            .text_size(crate::theme::ui_px(9.0))
                                                            .font_weight(FontWeight::SEMIBOLD)
                                                            .child("推荐"),
                                                    )
                                                }),
                                        )
                                        .when(!desc.is_empty(), |btn| {
                                            btn.child(
                                                div()
                                                    .pl_3()
                                                    .text_size(crate::theme::ui_px(10.0))
                                                    .text_color(p.text_muted)
                                                    .child(desc),
                                            )
                                        }),
                                );
                            }
                            dec = dec.child(opts_box);
                        } else {
                            dec = dec.child(
                                div()
                                    .id(SharedString::from(format!("bp-dec-{}-reply", post.seq)))
                                    .px_2()
                                    .py_1()
                                    .rounded(px(4.0))
                                    .bg(p.bg_elevated)
                                    .border_1()
                                    .border_color(p.border)
                                    .cursor(CursorStyle::PointingHand)
                                    .text_size(crate::theme::ui_px(10.5))
                                    .text_color(p.accent)
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            app.append_board_mention(&author_for_dec_reply, cx);
                                        }),
                                    )
                                    .child(format!("点击在下方回复 @{} 拍板", post.author)),
                            );
                        }
                    } else {
                        let answered_label = resolve_answered_option_label(post);
                        let status_text = if post.answered_by_seq > 0 {
                            format!("✓ 已拍板：{} (#{})", answered_label, post.answered_by_seq)
                        } else {
                            format!("✓ 已拍板：{}", answered_label)
                        };
                        dec = dec.child(
                            div()
                                .px_2()
                                .py_1()
                                .rounded(px(5.0))
                                .bg(p.success_bg)
                                .border_1()
                                .border_color(p.success)
                                .text_size(crate::theme::ui_px(11.0))
                                .font_weight(FontWeight::SEMIBOLD)
                                .text_color(p.success)
                                .child(status_text),
                        );

                        if !post.options.is_empty() {
                            let mut disabled_opts = div().flex().flex_col().gap(px(3.0));
                            for (opt_idx, opt) in post.options.iter().enumerate() {
                                let is_chosen = option_matches_answer(opt, opt_idx, &post.answered_option);
                                let label = if !opt.label.trim().is_empty() {
                                    opt.label.trim().to_string()
                                } else {
                                    opt.id.trim().to_string()
                                };
                                disabled_opts = disabled_opts.child(
                                    div()
                                        .flex()
                                        .items_center()
                                        .justify_between()
                                        .gap_1()
                                        .px_2()
                                        .py(px(3.0))
                                        .rounded(px(4.0))
                                        .bg(if is_chosen {
                                            p.success_bg
                                        } else {
                                            p.bg_elevated
                                        })
                                        .border_1()
                                        .border_color(if is_chosen {
                                            p.success
                                        } else {
                                            p.border
                                        })
                                        .text_size(crate::theme::ui_px(10.5))
                                        .text_color(if is_chosen {
                                            p.success
                                        } else {
                                            p.text_muted
                                        })
                                        .child(format!(
                                            "{}. {}",
                                            opt_idx + 1,
                                            label
                                        ))
                                        .when(is_chosen, |r| {
                                            r.child(
                                                div()
                                                    .font_weight(FontWeight::BOLD)
                                                    .child("✓"),
                                            )
                                        }),
                                );
                            }
                            dec = dec.child(disabled_opts);
                        }
                    }

                    dec
                });

                stream = stream.child(
                    div()
                        .flex()
                        .flex_col()
                        .gap_1()
                        .p_2()
                        .rounded(px(6.0))
                        .bg(p.bg_elevated)
                        .border_1()
                        .border_color(if has_decision && !decision_answered {
                            p.accent
                        } else if has_untrusted {
                            p.warning
                        } else {
                            p.border
                        })
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .justify_between()
                                .gap_1()
                                .child(
                                    div()
                                        .flex()
                                        .flex_wrap()
                                        .items_center()
                                        .gap_1()
                                        .min_w_0()
                                        .child(
                                            div()
                                                .font_family(SharedString::from("Menlo"))
                                                .text_size(crate::theme::ui_px(10.0))
                                                .font_weight(FontWeight::BOLD)
                                                .text_color(p.text_muted)
                                                .child(format!("#{}", post.seq)),
                                        )
                                        .child(
                                            div()
                                                .id(("bp-reply-author", p_idx))
                                                .cursor(CursorStyle::PointingHand)
                                                .text_size(crate::theme::ui_px(11.5))
                                                .font_weight(FontWeight::SEMIBOLD)
                                                .text_color(p.text_primary)
                                                .hover(move |s| s.text_color(p.accent))
                                                .on_mouse_down(
                                                    MouseButton::Left,
                                                    cx.listener(move |app, _, _, cx| {
                                                        app.append_board_mention(
                                                            &author_for_reply,
                                                            cx,
                                                        );
                                                    }),
                                                )
                                                .child(format!("@{}", post.author)),
                                        )
                                        .child(
                                            div()
                                                .id(("board-post-type", p_idx))
                                                .px_1p5()
                                                .py(px(1.0))
                                                .rounded(px(4.0))
                                                .bg(badge_bg)
                                                .text_size(crate::theme::ui_px(9.0))
                                                .font_weight(FontWeight::SEMIBOLD)
                                                .text_color(badge_color)
                                                .tooltip(ui_tooltip(post.post_type.clone(), "", p))
                                                .child(type_label.to_string()),
                                        )
                                        .when(post.silent, |row| {
                                            row.child(
                                                div()
                                                    .px_1()
                                                    .py(px(1.0))
                                                    .rounded(px(3.0))
                                                    .bg(p.bg_sidebar)
                                                    .border_1()
                                                    .border_color(p.border)
                                                    .text_size(crate::theme::ui_px(8.5))
                                                    .text_color(p.text_muted)
                                                    .child("静默"),
                                            )
                                        })
                                        .when(has_untrusted, |row| {
                                            row.child(
                                                div()
                                                    .id(("bp-untrusted-badge", p_idx))
                                                    .px_1()
                                                    .py(px(1.0))
                                                    .rounded(px(3.0))
                                                    .bg(p.warning_bg)
                                                    .border_1()
                                                    .border_color(p.warning)
                                                    .text_size(crate::theme::ui_px(8.5))
                                                    .font_weight(FontWeight::SEMIBOLD)
                                                    .text_color(p.warning)
                                                    .tooltip(ui_tooltip(
                                                        "外部不可信来源内容",
                                                        format!("来源: {untrusted_src}"),
                                                        p,
                                                    ))
                                                    .child("⚠ 外部来源"),
                                            )
                                        }),
                                )
                                .child(
                                    div()
                                        .flex()
                                        .items_center()
                                        .gap_1()
                                        .flex_shrink_0()
                                        .child(
                                            div()
                                                .text_size(crate::theme::ui_px(9.5))
                                                .text_color(p.text_muted)
                                                .child(format_relative_ts(post.created_at)),
                                        )
                                        .child(
                                            div()
                                                .id(("bp-copy-post", p_idx))
                                                .w(px(18.0))
                                                .h(px(18.0))
                                                .flex()
                                                .items_center()
                                                .justify_center()
                                                .rounded(px(4.0))
                                                .cursor(CursorStyle::PointingHand)
                                                .tooltip(ui_tooltip("复制整帖 Markdown", "", p))
                                                .hover(move |s| s.bg(p.bg_hover))
                                                .on_mouse_down(
                                                    MouseButton::Left,
                                                    cx.listener(move |app, _, _, cx| {
                                                        cx.write_to_clipboard(
                                                            ClipboardItem::new_string(
                                                                post_copy_payload.clone(),
                                                            ),
                                                        );
                                                        app.set_toast(
                                                            format!("已复制 #{post_seq_copy} 内容"),
                                                            false,
                                                            cx,
                                                        );
                                                    }),
                                                )
                                                .child(ui_icon(UiIcon::Copy, 11.0, p.text_muted)),
                                        ),
                                ),
                        )
                        .when(
                            !mentions_str.is_empty()
                                || !lock_badge_text.is_empty()
                                || !post.commits.is_empty(),
                            |this| {
                                this.child(
                                    div()
                                        .flex()
                                        .flex_wrap()
                                        .items_center()
                                        .gap_1p5()
                                        .text_size(crate::theme::ui_px(10.0))
                                        .when(!mentions_str.is_empty(), |row| {
                                            row.child(div().text_color(p.accent).child(mentions_str))
                                        })
                                        .when(!lock_badge_text.is_empty(), |row| {
                                            row.child(
                                                div()
                                                    .text_color(p.warning)
                                                    .child(lock_badge_text),
                                            )
                                        })
                                        .children(post.commits.iter().map(|(repo, sha)| {
                                            div()
                                                .px_1()
                                                .rounded(px(3.0))
                                                .bg(p.bg_sidebar)
                                                .font_family(SharedString::from("Menlo"))
                                                .text_size(crate::theme::ui_px(9.0))
                                                .text_color(p.text_muted)
                                                .child(format!(
                                                    "{repo}:{}",
                                                    compact_commit_ref(sha)
                                                ))
                                        })),
                                )
                            },
                        )
                        .when(!post.title.is_empty(), |this| {
                            let parsed_title =
                                crate::fs_browser::parse_markdown_inline(&post.title);
                            this.child(
                                div()
                                    .text_size(crate::theme::ui_px(12.0))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .line_height(px(18.5))
                                    .text_color(p.text_primary)
                                    .child(
                                        crate::workspace::center_stage::render_md_inline_with_code_bg(
                                            &parsed_title,
                                            &format!("bp-title-{}", post.seq),
                                            &p,
                                            code_bg_inline,
                                            code_fg_inline,
                                        ),
                                    ),
                            )
                        })
                        .when_some(body_md_view, |this, md_el| this.child(md_el))
                        .when(is_long_post, |this| {
                            let is_latest_three = p_idx < 3;
                            this.child(
                                div()
                                    .id(("bp-fold-post", p_idx))
                                    .mt_0p5()
                                    .px_2()
                                    .py(px(3.0))
                                    .rounded(px(5.0))
                                    .bg(p.bg_sidebar)
                                    .border_1()
                                    .border_color(p.border)
                                    .cursor(CursorStyle::PointingHand)
                                    .flex()
                                    .items_center()
                                    .justify_center()
                                    .text_size(crate::theme::ui_px(10.0))
                                    .font_weight(FontWeight::MEDIUM)
                                    .text_color(p.accent)
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            if is_post_expanded {
                                                if is_latest_three {
                                                    app.board_collapsed_posts.insert(post_seq_fold);
                                                } else {
                                                    app.board_expanded_posts.remove(&post_seq_fold);
                                                }
                                            } else if is_latest_three {
                                                app.board_collapsed_posts.remove(&post_seq_fold);
                                            } else {
                                                app.board_expanded_posts.insert(post_seq_fold);
                                            }
                                            cx.notify();
                                        }),
                                    )
                                    .child(if is_post_expanded {
                                        "收起长帖 ▴".to_string()
                                    } else {
                                        format!("展开全文 (共 {total_blocks} 段 Markdown) ▾")
                                    }),
                            )
                        })
                        .when_some(decision_card, |this, dec| this.child(dec)),
                );
            }
        }

        // Compact bottom `@human` quick reply composer
        let cur_type = self.post_type.clone();
        let selected_mentions: Vec<String> = self
            .post_mentions_input
            .read(cx)
            .text()
            .split([',', '，', ' '])
            .map(|s| s.trim().trim_start_matches('@').to_string())
            .filter(|s| !s.is_empty())
            .collect();
        let mut mention_chips = div().flex().flex_wrap().items_center().gap(px(3.0));
        for (i, mname) in active_members.iter().take(6).enumerate() {
            let m = mname.clone();
            let is_selected = selected_mentions.iter().any(|x| x == mname);
            mention_chips = mention_chips.child(
                div()
                    .id(("bp-mention-chip", i))
                    .px_1p5()
                    .py(px(1.0))
                    .rounded(px(4.0))
                    .bg(if is_selected { p.accent_bg } else { p.bg_sidebar })
                    .border_1()
                    .border_color(if is_selected { p.accent } else { p.border })
                    .cursor(CursorStyle::PointingHand)
                    .text_size(crate::theme::ui_px(9.5))
                    .text_color(if is_selected {
                        p.accent
                    } else {
                        p.text_secondary
                    })
                    .hover(move |s| s.bg(p.bg_hover).text_color(p.accent))
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(move |app, _, _, cx| {
                            app.toggle_board_mention(&m, cx);
                        }),
                    )
                    .child(if is_selected {
                        format!("✓ @{mname}")
                    } else {
                        format!("@{mname}")
                    }),
            );
        }

        let show_decision_inputs =
            cur_type.eq_ignore_ascii_case("QUESTION") || cur_type.eq_ignore_ascii_case("DECISION");
        let parsed_preview_opts = if show_decision_inputs {
            parse_decision_options_input(self.post_options_input.read(cx).text())
        } else {
            Vec::new()
        };
        let has_advanced_values = !self.post_title_input.read(cx).text().trim().is_empty()
            || !self.post_lock_input.read(cx).text().trim().is_empty();
        let show_advanced_fields = self.board_composer_advanced || has_advanced_values;

        let composer = div()
            .flex()
            .flex_col()
            .gap_1()
            .p_2()
            .border_t_1()
            .border_color(p.border)
            .bg(p.bg_elevated)
            .child(
                div()
                    .flex()
                    .items_center()
                    .justify_between()
                    .gap_1()
                    .child(
                        div()
                            .flex()
                            .flex_wrap()
                            .items_center()
                            .gap(px(3.0))
                            .children(
                                [
                                    ("HUMAN_STEER", "指令"),
                                    ("PROGRESS", "进展"),
                                    ("QUESTION", "提问"),
                                    ("DECISION", "决策"),
                                    ("REVIEW", "评审"),
                                ]
                                .into_iter()
                                .enumerate()
                                .map(|(i, (kind, label))| {
                                    let active = cur_type == kind;
                                    let k = kind.to_string();
                                    div()
                                        .id(("post-type", i))
                                        .px_1p5()
                                        .py(px(2.0))
                                        .rounded(px(4.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .bg(if active { p.accent_bg } else { p.bg_sidebar })
                                        .border_1()
                                        .border_color(if active { p.accent } else { p.border })
                                        .text_color(if active { p.accent } else { p.text_muted })
                                        .text_size(crate::theme::ui_px(9.5))
                                        .font_weight(if active {
                                            FontWeight::SEMIBOLD
                                        } else {
                                            FontWeight::NORMAL
                                        })
                                        .tooltip(ui_tooltip(kind, "", p))
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, _, cx| {
                                                app.post_type = k.clone();
                                                app.post_silent =
                                                    crate::workspace::default_post_silent_for_type(
                                                        &k,
                                                    );
                                                cx.notify();
                                            }),
                                        )
                                        .child(label)
                                }),
                            )
                            .child(
                                div()
                                    .id("post-silent-toggle")
                                    .px_1p5()
                                    .py(px(2.0))
                                    .rounded(px(4.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .bg(if self.post_silent {
                                        p.bg_active
                                    } else {
                                        p.bg_sidebar
                                    })
                                    .border_1()
                                    .border_color(if self.post_silent {
                                        p.border_strong
                                    } else {
                                        p.border
                                    })
                                    .text_size(crate::theme::ui_px(9.5))
                                    .text_color(if self.post_silent {
                                        p.text_primary
                                    } else {
                                        p.text_muted
                                    })
                                    .tooltip(ui_tooltip(
                                        "静默发送：记录进展但不唤醒任何成员",
                                        "",
                                        p,
                                    ))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| {
                                            app.post_silent = !app.post_silent;
                                            cx.notify();
                                        }),
                                    )
                                    .child(if self.post_silent { "✓ 静默" } else { "静默" }),
                            ),
                    )
                    .child(
                        div()
                            .id("bp-composer-adv-toggle")
                            .px_1p5()
                            .py(px(2.0))
                            .rounded(px(4.0))
                            .flex_shrink_0()
                            .cursor(CursorStyle::PointingHand)
                            .bg(if show_advanced_fields {
                                p.accent_bg
                            } else {
                                p.bg_sidebar
                            })
                            .border_1()
                            .border_color(if show_advanced_fields {
                                p.accent
                            } else {
                                p.border
                            })
                            .text_size(crate::theme::ui_px(9.5))
                            .text_color(if show_advanced_fields {
                                p.accent
                            } else {
                                p.text_muted
                            })
                            .tooltip(ui_tooltip("展开或收起标题、手动对象与顺带交锁", "", p))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.board_composer_advanced = !app.board_composer_advanced;
                                    cx.notify();
                                }),
                            )
                            .child(if show_advanced_fields {
                                "高级 ▴"
                            } else {
                                "高级 ▾"
                            }),
                    ),
            )
            .when(!active_members.is_empty(), |this| this.child(mention_chips))
            .when(show_advanced_fields, |this| {
                this.child(
                    div()
                        .flex()
                        .gap_1()
                        .child(
                            div()
                                .flex_1()
                                .min_w_0()
                                .child(self.post_mentions_input.clone()),
                        )
                        .child(div().flex_1().min_w_0().child(self.post_lock_input.clone())),
                )
                .child(self.post_title_input.clone())
            })
            .when(show_decision_inputs, |this| {
                let preview_str = if parsed_preview_opts.is_empty() {
                    String::new()
                } else {
                    let parts: Vec<String> = parsed_preview_opts
                        .iter()
                        .enumerate()
                        .map(|(i, o)| {
                            if o.recommended {
                                format!("{}. {} ★推荐", i + 1, o.label)
                            } else {
                                format!("{}. {}", i + 1, o.label)
                            }
                        })
                        .collect();
                    format!("决策选项预览：{}", parts.join(" · "))
                };
                this.child(
                    div()
                        .flex()
                        .flex_col()
                        .gap_1()
                        .p_1p5()
                        .rounded(px(5.0))
                        .bg(p.bg_sidebar)
                        .border_1()
                        .border_color(p.accent)
                        .child(self.post_ask_input.clone())
                        .child(self.post_options_input.clone())
                        .when(!preview_str.is_empty(), |box_el| {
                            box_el.child(
                                div()
                                    .text_size(crate::theme::ui_px(9.5))
                                    .text_color(p.accent)
                                    .truncate()
                                    .child(preview_str),
                            )
                        }),
                )
            })
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .child(div().flex_1().min_w_0().child(self.post_body_input.clone()))
                    .child(
                        div()
                            .id("btn-send-board-post")
                            .px_2p5()
                            .py_1p5()
                            .rounded(px(6.0))
                            .bg(p.accent)
                            .text_color(p.bg_canvas)
                            .text_size(crate::theme::ui_px(11.0))
                            .font_weight(FontWeight::SEMIBOLD)
                            .cursor(CursorStyle::PointingHand)
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.submit_board_post(cx);
                                }),
                            )
                            .child("发送"),
                    ),
            );

        div()
            .flex()
            .flex_col()
            .size_full()
            .min_h_0()
            .child(header)
            .when_some(multi_lease_bar, |this, bar| this.child(bar))
            .when_some(memory_drawer, |this, drawer| this.child(drawer))
            .when_some(triggers_drawer, |this, drawer| this.child(drawer))
            .child(plan_section)
            .child(stream)
            .child(composer)
    }

    fn append_board_mention(&mut self, member: &str, cx: &mut Context<Self>) {
        let name = member.trim().trim_start_matches('@');
        if name.is_empty() || name == "human" {
            return;
        }
        let existing = self.post_mentions_input.read(cx).text().trim().to_string();
        let mut list: Vec<String> = existing
            .split([',', '，', ' '])
            .map(|s| s.trim().trim_start_matches('@').to_string())
            .filter(|s| !s.is_empty())
            .collect();
        if !list.iter().any(|x| x == name) {
            list.push(name.to_string());
        }
        let updated = list.join(",");
        self.post_mentions_input
            .update(cx, |f, cx| f.set_text(updated, cx));
        cx.notify();
    }

    fn toggle_board_mention(&mut self, member: &str, cx: &mut Context<Self>) {
        let name = member.trim().trim_start_matches('@');
        if name.is_empty() || name == "human" {
            return;
        }
        let existing = self.post_mentions_input.read(cx).text().trim().to_string();
        let mut list: Vec<String> = existing
            .split([',', '，', ' '])
            .map(|s| s.trim().trim_start_matches('@').to_string())
            .filter(|s| !s.is_empty())
            .collect();
        if let Some(pos) = list.iter().position(|x| x == name) {
            list.remove(pos);
        } else {
            list.push(name.to_string());
        }
        let updated = list.join(",");
        self.post_mentions_input
            .update(cx, |f, cx| f.set_text(updated, cx));
        cx.notify();
    }

    // ========================================================================
    // 4. Ports & Live (Async Local Listening Ports + Live `turn.events` Feed)
    // ========================================================================

    fn render_ports_live_view(&self, cx: &mut Context<Self>) -> gpui::Div {
        let p = self.palette;
        let ports = self.listening_ports.clone();

        // Top half: Local Listening Ports
        let ports_header = div()
            .flex()
            .items_center()
            .justify_between()
            .gap_1()
            .h(px(32.0))
            .min_h(px(32.0))
            .px_2p5()
            .border_b_1()
            .border_color(p.border)
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(12.0))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(p.text_primary)
                            .child("本地端口"),
                    )
                    .child(
                        div()
                            .px_1p5()
                            .py(px(1.0))
                            .rounded(px(999.0))
                            .bg(p.bg_elevated)
                            .text_size(crate::theme::ui_px(9.5))
                            .text_color(p.text_muted)
                            .child(format!("{}", ports.len())),
                    ),
            )
            .child(header_icon_btn(
                "ports-refresh",
                "↻",
                "重新扫描本机监听端口",
                false,
                p,
                cx.listener(|app, _, _, cx| {
                    app.refresh_ports_via_scanner_async(cx);
                }),
            ));

        let mut ports_list = div()
            .id("right-ports-scroll")
            .flex()
            .flex_col()
            .max_h(px(230.0))
            .min_h(px(72.0))
            .overflow_y_scroll()
            .p_1p5()
            .gap(px(2.0));

        if ports.is_empty() {
            ports_list = ports_list.child(
                div()
                    .flex()
                    .flex_col()
                    .items_start()
                    .gap_1p5()
                    .px_2()
                    .py_2p5()
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(11.0))
                            .text_color(p.text_muted)
                            .child("未检测到本地监听 TCP 端口。"),
                    )
                    .child(
                        div()
                            .id("ports-empty-scan")
                            .px_2()
                            .py(px(3.0))
                            .rounded(px(5.0))
                            .bg(p.bg_elevated)
                            .border_1()
                            .border_color(p.border)
                            .cursor(CursorStyle::PointingHand)
                            .text_size(crate::theme::ui_px(10.5))
                            .text_color(p.text_primary)
                            .hover(move |s| s.bg(p.bg_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.refresh_ports_via_scanner_async(cx);
                                }),
                            )
                            .child("↻ 立即扫描本机监听端口"),
                    ),
            );
        } else {
            for (idx, item) in ports.iter().enumerate() {
                let port_num = item.port;
                let proc_name = item.process.clone();
                let addr_str = item.addr.clone();
                let pid_num = item.pid;

                ports_list = ports_list.child(
                    div()
                        .id(("port-item", idx))
                        .flex()
                        .items_center()
                        .justify_between()
                        .gap_1p5()
                        .px_2()
                        .py_1()
                        .rounded(px(5.0))
                        .bg(p.bg_elevated)
                        .border_1()
                        .border_color(p.border)
                        .cursor(CursorStyle::PointingHand)
                        .hover(move |s| s.bg(p.bg_hover).border_color(p.border_strong))
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                let url = format!("http://localhost:{port_num}");
                                let title = format!("localhost:{port_num} · {proc_name}");
                                app.open_web_tab(url, Some(title), false, cx);
                            }),
                        )
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .gap_1p5()
                                .flex_1()
                                .min_w_0()
                                .child(
                                    div()
                                        .px_1p5()
                                        .py(px(1.0))
                                        .rounded(px(4.0))
                                        .bg(p.accent_bg)
                                        .font_family(SharedString::from("Menlo"))
                                        .text_size(crate::theme::ui_px(10.5))
                                        .font_weight(FontWeight::BOLD)
                                        .text_color(p.accent)
                                        .child(format!(":{port_num}")),
                                )
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(11.5))
                                        .font_weight(FontWeight::MEDIUM)
                                        .text_color(p.text_primary)
                                        .truncate()
                                        .child(item.process.clone()),
                                )
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(10.0))
                                        .text_color(p.text_muted)
                                        .truncate()
                                        .child(format!("{addr_str} · #{pid_num}")),
                                ),
                        )
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .gap(px(2.0))
                                .flex_shrink_0()
                                .child(
                                    div()
                                        .id(("port-copy", idx))
                                        .w(px(20.0))
                                        .h(px(20.0))
                                        .flex()
                                        .items_center()
                                        .justify_center()
                                        .rounded(px(4.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .tooltip(ui_tooltip("复制本地地址", "", p))
                                        .hover(move |s| s.bg(p.bg_active))
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, _, cx| {
                                                let url = format!("http://localhost:{port_num}");
                                                cx.write_to_clipboard(ClipboardItem::new_string(
                                                    url.clone(),
                                                ));
                                                app.set_toast(format!("已复制地址: {url}"), false, cx);
                                                cx.stop_propagation();
                                            }),
                                        )
                                        .child(ui_icon(UiIcon::Copy, 11.5, p.text_muted)),
                                )
                                .child(
                                    div()
                                        .id(("port-stop", idx))
                                        .w(px(20.0))
                                        .h(px(20.0))
                                        .flex()
                                        .items_center()
                                        .justify_center()
                                        .rounded(px(4.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .tooltip(ui_tooltip("停止监听进程 (SIGTERM)", "", p))
                                        .hover(move |s| s.bg(p.danger_bg))
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, _, cx| {
                                                app.stop_listening_port(pid_num, port_num, cx);
                                                cx.stop_propagation();
                                            }),
                                        )
                                        .child(ui_icon(UiIcon::Stop, 11.0, p.danger)),
                                ),
                        ),
                );
            }
        }

        // Bottom half: Live `turn.events` stream for active member
        let active_member = self.active_member_name.clone();
        let events = if active_member.is_empty() {
            self.turn_events.clone()
        } else {
            recent_member_turn_events(&self.turn_events, &active_member, 120)
        };

        let live_header = div()
            .flex()
            .items_center()
            .justify_between()
            .gap_1()
            .h(px(28.0))
            .min_h(px(28.0))
            .px_2p5()
            .border_y_1()
            .border_color(p.border)
            .bg(p.bg_elevated)
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .min_w_0()
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(11.5))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(p.text_primary)
                            .child("实时执行流"),
                    )
                    .when(!active_member.is_empty(), |this| {
                        this.child(
                            div()
                                .px_1()
                                .py(px(1.0))
                                .rounded(px(4.0))
                                .bg(p.bg_sidebar)
                                .text_size(crate::theme::ui_px(10.0))
                                .text_color(p.accent)
                                .truncate()
                                .child(format!("@{active_member}")),
                        )
                    })
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(9.5))
                            .text_color(p.text_muted)
                            .child(format!("{}", events.len())),
                    ),
            )
            .child(header_icon_btn(
                "live-refresh",
                "↻",
                "刷新实时执行流",
                false,
                p,
                cx.listener(|app, _, _, cx| {
                    app.refresh_active_data(false, cx);
                }),
            ));

        let mut live_list = div()
            .id("right-live-scroll")
            .flex()
            .flex_col()
            .flex_1()
            .min_h_0()
            .overflow_y_scroll()
            .p_1p5()
            .gap_1();

        if events.is_empty() {
            live_list = live_list.child(
                div()
                    .px_2()
                    .py_3()
                    .text_size(crate::theme::ui_px(11.0))
                    .text_color(p.text_muted)
                    .child("暂无实时执行事件，选中成员或派发任务后将实时流式推送。"),
            );
        } else {
            for ev in events.iter().rev().take(120) {
                let kind_color = match ev.kind.as_str() {
                    "terminal_wake" => p.success,
                    "error" | "failed" => p.danger,
                    "tool" | "tool_call" => p.info,
                    "tool_result" => p.success,
                    "thinking" => p.purple,
                    _ => p.accent,
                };
                let raw_text = if !ev.summary.trim().is_empty() {
                    ev.summary.as_str()
                } else {
                    ev.detail.as_str()
                };
                let collapsed_text = collapse_single_line(raw_text, 160);

                live_list = live_list.child(
                    div()
                        .flex()
                        .flex_col()
                        .gap(px(2.0))
                        .px_2()
                        .py_1p5()
                        .rounded(px(5.0))
                        .bg(p.bg_elevated)
                        .border_1()
                        .border_color(p.border)
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .justify_between()
                                .gap_1()
                                .text_size(crate::theme::ui_px(10.0))
                                .child(
                                    div()
                                        .flex()
                                        .items_center()
                                        .gap_1()
                                        .min_w_0()
                                        .child(
                                            div()
                                                .px_1()
                                                .rounded(px(3.0))
                                                .bg(p.bg_sidebar)
                                                .font_weight(FontWeight::MEDIUM)
                                                .text_color(kind_color)
                                                .child(ev.kind.clone()),
                                        )
                                        .when(!ev.member_name.is_empty(), |this| {
                                            this.child(
                                                div()
                                                    .text_color(p.text_secondary)
                                                    .truncate()
                                                    .child(format!("@{}", ev.member_name)),
                                            )
                                        }),
                                )
                                .child(
                                    div()
                                        .font_family(SharedString::from("Menlo"))
                                        .text_size(crate::theme::ui_px(9.5))
                                        .text_color(p.text_muted)
                                        .child(format_relative_ts(ev.created_at)),
                                ),
                        )
                        .when(!collapsed_text.is_empty(), |this| {
                            this.child(
                                div()
                                    .text_size(crate::theme::ui_px(11.0))
                                    .text_color(p.text_secondary)
                                    .child(collapsed_text),
                            )
                        }),
                );
            }
        }

        div()
            .flex()
            .flex_col()
            .size_full()
            .min_h_0()
            .child(ports_header)
            .child(ports_list)
            .child(live_header)
            .child(live_list)
    }

    fn refresh_ports_via_scanner_async(&mut self, cx: &mut Context<Self>) {
        cx.spawn(async move |this, cx| {
            let ports = cx
                .background_executor()
                .spawn(async move { scan_listening_ports() })
                .await;
            let count = ports.len();
            let _ = this.update(cx, |app, cx| {
                app.listening_ports = ports;
                app.set_toast(format!("已扫描本机监听端口: {count} 个"), false, cx);
                cx.notify();
            });
        })
        .detach();
    }

    // ========================================================================
    // 5. Agent History (会话 / 项目 / 全部 · Top-Right Filter Popover with Badge ·
    //    Dynamic GroupBy [按项目 only in 全部] · First Prompt + Latest Turn + Account)
    // ========================================================================

    fn render_agent_history_view(&self, cx: &mut Context<Self>) -> gpui::Div {
        let p = self.palette;
        let now_ts = chrono::Utc::now().timestamp();
        let active_project = if !self.selected_project_root.trim().is_empty() {
            self.selected_project_root.clone()
        } else if !self.git_context.work_dir.is_empty() {
            self.git_context.work_dir.clone()
        } else {
            self.current_work_dir()
        };

        // Strictly collect project-scoped associated dirs, Hive session IDs, and native session IDs
        // ONLY from Hive sessions whose `repo_root` matches `active_project`.
        let mut project_associated_dirs: Vec<String> = Vec::new();
        for (proj_key, dirs) in &self.prefs.project_sub_dirs {
            if paths_refer_same_dir(proj_key, &active_project) {
                for d in dirs {
                    if !d.trim().is_empty() && !project_associated_dirs.contains(d) {
                        project_associated_dirs.push(d.clone());
                    }
                }
            }
        }
        let mut project_hive_session_ids: HashSet<String> = HashSet::new();
        let mut project_native_ids: HashSet<String> = HashSet::new();
        let mut sibling_sessions_created_at: Vec<(String, i64)> = Vec::new();

        for sess in &self.sessions {
            if !paths_refer_same_dir(&sess.repo_root, &active_project) {
                continue;
            }
            project_hive_session_ids.insert(sess.id.clone());
            sibling_sessions_created_at.push((sess.id.clone(), sess.created_at));
            for d in sess.effective_extra_dirs(&active_project) {
                if !project_associated_dirs.contains(&d) {
                    project_associated_dirs.push(d);
                }
            }
            let members_slice: Option<&[crate::models::Member]> = self
                .session_status
                .as_ref()
                .filter(|st| st.session.id == sess.id)
                .map(|st| st.members.as_slice())
                .or_else(|| self.cached_session_members.get(&sess.id).map(Vec::as_slice));
            if let Some(members) = members_slice {
                for m in members {
                    let nid = m.native_session_id.trim();
                    if !nid.is_empty() {
                        project_native_ids.insert(nid.to_string());
                    }
                    let wt = m.worktree_path.trim();
                    if !wt.is_empty()
                        && !path_is_within_root(wt, &active_project)
                        && !project_associated_dirs.iter().any(|x| x == wt)
                    {
                        project_associated_dirs.push(wt.to_string());
                    }
                }
            }
            if let Some(resumed) = self.session_resumed_native_ids.get(&sess.id) {
                project_native_ids.extend(resumed.iter().cloned());
            }
        }

        // Strictly collect active Hive Session scope fields
        let active_sess_opt = self.active_session();
        let active_session_repo_root = active_sess_opt
            .map(|s| s.repo_root.clone())
            .unwrap_or_default();
        let active_session_created_at = active_sess_opt.map(|s| s.created_at).unwrap_or(0);
        let active_session_extra_dirs: Vec<String> = active_sess_opt
            .map(|s| s.effective_extra_dirs(&active_session_repo_root))
            .unwrap_or_default();

        let mut active_session_native_ids: HashSet<String> = HashSet::new();
        let mut active_session_isolated_dirs: Vec<String> = Vec::new();
        let mut active_session_unbound_drivers: HashSet<String> = HashSet::new();

        if let Some(active_sess) = active_sess_opt {
            for sr in active_sess.valid_sub_repos() {
                let eff = sr.effective_path.trim();
                let orig = sr.path.trim();
                if !eff.is_empty()
                    && !paths_refer_same_dir(eff, orig)
                    && !path_is_within_root(eff, &active_session_repo_root)
                    && !active_session_isolated_dirs.iter().any(|x| x == eff)
                {
                    active_session_isolated_dirs.push(eff.to_string());
                }
            }
            let active_members: Option<&[crate::models::Member]> = self
                .session_status
                .as_ref()
                .filter(|st| st.session.id == active_sess.id)
                .map(|st| st.members.as_slice())
                .or_else(|| {
                    self.cached_session_members
                        .get(&active_sess.id)
                        .map(Vec::as_slice)
                });
            if let Some(members) = active_members {
                for m in members {
                    let nid = m.native_session_id.trim();
                    if !nid.is_empty() {
                        active_session_native_ids.insert(nid.to_string());
                    } else if !m.is_retired() && !m.driver.trim().is_empty() {
                        active_session_unbound_drivers.insert(m.driver.trim().to_ascii_lowercase());
                    }
                    let wt = m.worktree_path.trim();
                    if !wt.is_empty()
                        && !paths_refer_same_dir(wt, &active_session_repo_root)
                        && !path_is_within_root(wt, &active_session_repo_root)
                        && !active_session_isolated_dirs.iter().any(|x| x == wt)
                    {
                        active_session_isolated_dirs.push(wt.to_string());
                    }
                }
            }
            if let Some(resumed) = self.session_resumed_native_ids.get(&active_sess.id) {
                active_session_native_ids.extend(resumed.iter().cloned());
            }
        }

        let scope_ctx = HistoryScopeContext {
            active_project_root: &active_project,
            project_associated_dirs: &project_associated_dirs,
            project_hive_session_ids: &project_hive_session_ids,
            project_native_ids: &project_native_ids,
            active_hive_session_id: &self.active_session_id,
            active_session_repo_root: &active_session_repo_root,
            active_session_extra_dirs: &active_session_extra_dirs,
            active_session_isolated_dirs: &active_session_isolated_dirs,
            active_session_native_ids: &active_session_native_ids,
            active_session_created_at,
            active_session_unbound_drivers: &active_session_unbound_drivers,
            sibling_sessions_created_at: &sibling_sessions_created_at,
        };
        let starred_set: HashSet<String> = self.prefs.starred_sessions.iter().cloned().collect();

        let search_raw = self.history_search_input.read(cx).text().to_string();
        let filtered = filter_agent_history_multi(
            &self.agent_history,
            self.history_scope,
            &self.history_selected_drivers,
            self.history_starred_only,
            self.history_hide_empty,
            &starred_set,
            &scope_ctx,
            &search_raw,
        );

        let total_filtered = filtered.len();
        let scope = self.history_scope;
        // `按项目` grouping only applies in `全部` tab; automatically fall back to `按时间` otherwise.
        let effective_group_by = if scope != HistoryScope::All
            && self.history_group_by == HistoryGroupBy::Project
        {
            HistoryGroupBy::Time
        } else {
            self.history_group_by
        };
        let dropdown_open = self.history_filter_dropdown_open;
        let selected_drivers = self.history_selected_drivers.clone();
        let starred_only = self.history_starred_only;
        let hide_empty = self.history_hide_empty;

        // Collect all auto-discovered installed agents + any driver observed in local history
        let home_dir = std::env::var("HOME")
            .map(PathBuf::from)
            .unwrap_or_else(|_| PathBuf::from("."));
        let mut available_drivers: Vec<(String, String, usize)> = Vec::new();
        let mut driver_counts: BTreeMap<String, usize> = BTreeMap::new();
        for e in &self.agent_history {
            *driver_counts
                .entry(e.driver.trim().to_ascii_lowercase())
                .or_insert(0) += 1;
        }
        let mut seen_drv: HashSet<String> = HashSet::new();
        for ag in discover_all_agents(&self.prefs, &home_dir) {
            if ag.installed || driver_counts.contains_key(ag.id) {
                let id_s = ag.id.to_string();
                if seen_drv.insert(id_s.clone()) {
                    let cnt = driver_counts.get(&id_s).copied().unwrap_or(0);
                    available_drivers.push((id_s, ag.display_name.to_string(), cnt));
                }
            }
        }
        for (drv_k, cnt) in &driver_counts {
            if seen_drv.insert(drv_k.clone()) {
                available_drivers.push((drv_k.clone(), agent_display_name(drv_k), *cnt));
            }
        }

        let active_filter_count =
            selected_drivers.len() + usize::from(starred_only) + usize::from(hide_empty);
        let all_driver_ids: Vec<String> = available_drivers.iter().map(|(id, _, _)| id.clone()).collect();

        // Top-right floating filter popover (anchored cleanly below the top-right filter button)
        let filter_popover = if dropdown_open {
            let mut pop = div()
                .id("ah-filter-popover")
                .w(px(236.0))
                .rounded(px(9.0))
                .bg(p.bg_elevated)
                .border_1()
                .border_color(p.border_strong)
                .shadow_lg()
                .overflow_hidden()
                .flex()
                .flex_col()
                .occlude()
                .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
                .on_mouse_down_out(cx.listener(|app, _, _, cx| {
                    if app.history_filter_dropdown_open {
                        app.history_filter_dropdown_open = false;
                        cx.notify();
                    }
                }))
                // Section 1: Agents header + 选择全部 / 清除
                .child(
                    div()
                        .flex()
                        .items_center()
                        .justify_between()
                        .px_3()
                        .pt_2p5()
                        .pb_1p5()
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(11.0))
                                .font_weight(FontWeight::SEMIBOLD)
                                .text_color(p.text_muted)
                                .child("智能体"),
                        )
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .gap_2()
                                .text_size(crate::theme::ui_px(11.0))
                                .child(
                                    div()
                                        .id("ah-pop-select-all")
                                        .text_color(p.text_secondary)
                                        .cursor(CursorStyle::PointingHand)
                                        .hover(move |s| s.text_color(p.text_primary))
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, _, cx| {
                                                app.history_selected_drivers =
                                                    all_driver_ids.iter().cloned().collect();
                                                cx.notify();
                                            }),
                                        )
                                        .child("选择全部"),
                                )
                                .child(
                                    div()
                                        .id("ah-pop-clear-drivers")
                                        .text_color(p.text_secondary)
                                        .cursor(CursorStyle::PointingHand)
                                        .hover(move |s| s.text_color(p.text_primary))
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(|app, _, _, cx| {
                                                app.history_selected_drivers.clear();
                                                cx.notify();
                                            }),
                                        )
                                        .child("清除"),
                                ),
                        ),
                );

            let mut drv_scroll = div()
                .id("ah-pop-drv-scroll")
                .flex()
                .flex_col()
                .max_h(px(260.0))
                .overflow_y_scroll()
                .px_1p5()
                .pb_1p5()
                .gap(px(1.0));

            for (di, (drv_id, drv_name, cnt)) in available_drivers.iter().enumerate() {
                let checked = selected_drivers.contains(drv_id);
                let id_toggle = drv_id.clone();
                drv_scroll = drv_scroll.child(
                    div()
                        .id(("ah-drv-chk", di))
                        .flex()
                        .items_center()
                        .justify_between()
                        .gap_1p5()
                        .px_2()
                        .py(px(4.5))
                        .rounded(px(5.0))
                        .cursor(CursorStyle::PointingHand)
                        .bg(if checked {
                            p.bg_active
                        } else {
                            gpui::transparent_black()
                        })
                        .hover(move |s| s.bg(p.bg_hover))
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                if !app.history_selected_drivers.remove(&id_toggle) {
                                    app.history_selected_drivers.insert(id_toggle.clone());
                                }
                                cx.notify();
                            }),
                        )
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .gap_2()
                                .min_w_0()
                                .child(
                                    div()
                                        .w(px(12.0))
                                        .flex()
                                        .items_center()
                                        .justify_center()
                                        .when(checked, |this| {
                                            this.child(ui_icon(UiIcon::Check, 11.5, p.text_primary))
                                        }),
                                )
                                .child(agent_brand_icon(drv_id, 14.5, p.text_primary))
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(12.0))
                                        .text_color(p.text_primary)
                                        .truncate()
                                        .child(drv_name.clone()),
                                ),
                        )
                        .when(*cnt > 0, |this| {
                            this.child(
                                div()
                                    .text_size(crate::theme::ui_px(10.0))
                                    .text_color(p.text_muted)
                                    .child(format!("{cnt}")),
                            )
                        }),
                );
            }
            pop = pop.child(drv_scroll);

            // Section 2: GroupBy (dynamic: `按项目` is ONLY shown in `全部` tab!)
            let group_options: Vec<(HistoryGroupBy, UiIcon, &'static str)> =
                if scope == HistoryScope::All {
                    vec![
                        (HistoryGroupBy::Time, UiIcon::History, "按时间"),
                        (HistoryGroupBy::Project, UiIcon::Folders, "按项目"),
                        (HistoryGroupBy::Driver, UiIcon::Cpu, "按智能体"),
                    ]
                } else {
                    vec![
                        (HistoryGroupBy::Time, UiIcon::History, "按时间"),
                        (HistoryGroupBy::Driver, UiIcon::Cpu, "按智能体"),
                    ]
                };

            let mut grp_sec = div()
                .flex()
                .flex_col()
                .border_t_1()
                .border_color(p.border)
                .px_1p5()
                .py_1p5()
                .gap(px(1.0))
                .child(
                    div()
                        .px_2()
                        .py(px(3.0))
                        .text_size(crate::theme::ui_px(10.5))
                        .font_weight(FontWeight::SEMIBOLD)
                        .text_color(p.text_muted)
                        .child("分组"),
                );

            for (gi, (gb, icon, label)) in group_options.into_iter().enumerate() {
                let is_sel = effective_group_by == gb;
                grp_sec = grp_sec.child(
                    div()
                        .id(("ah-grp-opt", gi))
                        .flex()
                        .items_center()
                        .gap_2()
                        .px_2()
                        .py(px(4.5))
                        .rounded(px(5.0))
                        .cursor(CursorStyle::PointingHand)
                        .bg(if is_sel {
                            p.bg_active
                        } else {
                            gpui::transparent_black()
                        })
                        .hover(move |s| s.bg(p.bg_hover))
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                app.history_group_by = gb;
                                cx.notify();
                            }),
                        )
                        .child(
                            div()
                                .w(px(12.0))
                                .flex()
                                .items_center()
                                .justify_center()
                                .when(is_sel, |this| {
                                    this.child(
                                        div()
                                            .w(px(5.0))
                                            .h(px(5.0))
                                            .rounded_full()
                                            .bg(p.text_primary),
                                    )
                                }),
                        )
                        .child(ui_icon(icon, 13.0, p.text_secondary))
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(12.0))
                                .text_color(p.text_primary)
                                .child(label),
                        ),
                );
            }
            pop = pop.child(grp_sec);

            // Section 3: Toggles (仅看已收藏 / 隐藏空会话)
            pop = pop
                .child(
                    div()
                        .flex()
                        .flex_col()
                        .border_t_1()
                        .border_color(p.border)
                        .px_1p5()
                        .py_1p5()
                        .gap(px(1.0))
                        .child(
                            div()
                                .id("ah-filter-starred-only")
                                .flex()
                                .items_center()
                                .gap_2()
                                .px_2()
                                .py(px(4.5))
                                .rounded(px(5.0))
                                .cursor(CursorStyle::PointingHand)
                                .hover(move |s| s.bg(p.bg_hover))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|app, _, _, cx| {
                                        app.history_starred_only = !app.history_starred_only;
                                        cx.notify();
                                    }),
                                )
                                .child(
                                    div()
                                        .w(px(12.0))
                                        .flex()
                                        .items_center()
                                        .justify_center()
                                        .when(starred_only, |this| {
                                            this.child(ui_icon(UiIcon::Check, 11.5, p.text_primary))
                                        }),
                                )
                                .child(ui_icon(
                                    if starred_only {
                                        UiIcon::StarFilled
                                    } else {
                                        UiIcon::Star
                                    },
                                    12.5,
                                    if starred_only { p.warning } else { p.text_muted },
                                ))
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(12.0))
                                        .text_color(p.text_primary)
                                        .child("仅看已收藏"),
                                ),
                        )
                        .child(
                            div()
                                .id("ah-filter-hide-empty")
                                .flex()
                                .items_center()
                                .gap_2()
                                .px_2()
                                .py(px(4.5))
                                .rounded(px(5.0))
                                .cursor(CursorStyle::PointingHand)
                                .hover(move |s| s.bg(p.bg_hover))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|app, _, _, cx| {
                                        app.history_hide_empty = !app.history_hide_empty;
                                        cx.notify();
                                    }),
                                )
                                .child(
                                    div()
                                        .w(px(12.0))
                                        .flex()
                                        .items_center()
                                        .justify_center()
                                        .when(hide_empty, |this| {
                                            this.child(ui_icon(UiIcon::Check, 11.5, p.text_primary))
                                        }),
                                )
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(12.0))
                                        .text_color(p.text_primary)
                                        .child("隐藏空会话"),
                                ),
                        ),
                )
                // Section 4: Reset view
                .child(
                    div()
                        .border_t_1()
                        .border_color(p.border)
                        .px_1p5()
                        .py_1p5()
                        .child(
                            div()
                                .id("ah-filter-reset")
                                .px_2()
                                .py(px(4.5))
                                .rounded(px(5.0))
                                .cursor(CursorStyle::PointingHand)
                                .text_size(crate::theme::ui_px(12.0))
                                .text_color(p.text_secondary)
                                .hover(move |s| s.bg(p.bg_hover).text_color(p.text_primary))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|app, _, _, cx| {
                                        app.history_selected_drivers.clear();
                                        app.history_starred_only = false;
                                        app.history_hide_empty = false;
                                        app.history_group_by = HistoryGroupBy::Time;
                                        app.history_filter_dropdown_open = false;
                                        cx.notify();
                                    }),
                                )
                                .child("重置视图"),
                        ),
                );
            Some(pop)
        } else {
            None
        };

        // Top 32px header: title left, [Filter icon + badge] [Refresh] on the right (strictly ABOVE sub-tabs!)
        let header = div()
            .relative()
            .flex()
            .items_center()
            .justify_between()
            .h(px(32.0))
            .min_h(px(32.0))
            .px_2p5()
            .border_b_1()
            .border_color(p.border)
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .child(ui_icon(UiIcon::History, 13.5, p.text_muted))
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(12.5))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(p.text_primary)
                            .child("智能体会话历史"),
                    ),
            )
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1()
                    .child(
                        div()
                            .relative()
                            .child(
                                div()
                                    .id("ah-filter-top-btn")
                                    .relative()
                                    .w(px(24.0))
                                    .h(px(22.0))
                                    .flex()
                                    .items_center()
                                    .justify_center()
                                    .rounded(px(4.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .tooltip(ui_tooltip("筛选智能体与分组视图", "", p))
                                    .bg(if dropdown_open || active_filter_count > 0 {
                                        p.bg_active
                                    } else {
                                        gpui::transparent_black()
                                    })
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| {
                                            app.history_filter_dropdown_open =
                                                !app.history_filter_dropdown_open;
                                            if app.history_filter_dropdown_open {
                                                app.webview_host.borrow_mut().hide();
                                            }
                                            cx.notify();
                                            cx.stop_propagation();
                                        }),
                                    )
                                    .child(ui_icon(
                                        UiIcon::Filter,
                                        13.5,
                                        if dropdown_open || active_filter_count > 0 {
                                            p.text_primary
                                        } else {
                                            p.text_muted
                                        },
                                    ))
                                    .when(active_filter_count > 0, |this| {
                                        this.child(
                                            div()
                                                .absolute()
                                                .top(px(-2.0))
                                                .right(px(-2.0))
                                                .min_w(px(13.0))
                                                .h(px(13.0))
                                                .px(px(3.0))
                                                .rounded_full()
                                                .bg(p.text_primary)
                                                .flex()
                                                .items_center()
                                                .justify_center()
                                                .text_size(crate::theme::ui_px(8.5))
                                                .font_weight(FontWeight::BOLD)
                                                .text_color(p.bg_canvas)
                                                .child(format!("{active_filter_count}")),
                                        )
                                    }),
                            )
                            .when_some(filter_popover, |this, pop| {
                                this.child(
                                    deferred(
                                        anchored()
                                            .snap_to_window()
                                            .offset(point(px(-212.0), px(26.0)))
                                            .child(pop),
                                    )
                                    .with_priority(35),
                                )
                            }),
                    )
                    .child(header_svg_btn(
                        "ah-refresh",
                        UiIcon::RefreshCw,
                        "刷新本地智能体会话历史",
                        self.agent_history_loading,
                        p,
                        cx.listener(|app, _, _, cx| {
                            app.refresh_agent_history_async(cx);
                            app.set_toast("正在刷新智能体会话历史...", false, cx);
                        }),
                    )),
            );

        // 3 sub-tabs strictly ordered: 会话 | 项目 | 全部
        let scope_tab = |id: &'static str, target: HistoryScope| {
            let active = scope == target;
            div()
                .id(id)
                .flex_1()
                .flex()
                .items_center()
                .justify_center()
                .py(px(4.0))
                .rounded(px(5.0))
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
                        app.history_scope = target;
                        if target != HistoryScope::All
                            && app.history_group_by == HistoryGroupBy::Project
                        {
                            app.history_group_by = HistoryGroupBy::Time;
                        }
                        cx.notify();
                    }),
                )
                .child(
                    div()
                        .text_size(crate::theme::ui_px(11.5))
                        .font_weight(if active {
                            FontWeight::SEMIBOLD
                        } else {
                            FontWeight::NORMAL
                        })
                        .text_color(if active {
                            p.text_primary
                        } else {
                            p.text_secondary
                        })
                        .child(target.label()),
                )
        };

        let scope_bar = div()
            .px_2()
            .pt_2()
            .pb_1p5()
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_0p5()
                    .p(px(2.0))
                    .rounded(px(6.0))
                    .bg(p.bg_canvas)
                    .border_1()
                    .border_color(p.border)
                    .child(scope_tab("ah-scope-session", HistoryScope::Session))
                    .child(scope_tab("ah-scope-project", HistoryScope::Project))
                    .child(scope_tab("ah-scope-all", HistoryScope::All)),
            );

        // Clean search bar + compact summary row (no redundant filter bar / group pills below)
        let controls = div()
            .flex()
            .flex_col()
            .gap_1p5()
            .px_2()
            .pb_1p5()
            .border_b_1()
            .border_color(p.border)
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .px_2()
                    .py(px(4.0))
                    .rounded(px(6.0))
                    .bg(p.bg_canvas)
                    .border_1()
                    .border_color(p.border)
                    .child(ui_icon(UiIcon::Search, 12.5, p.text_muted))
                    .child(
                        div()
                            .flex_1()
                            .min_w_0()
                            .child(self.history_search_input.clone()),
                    )
                    .when(!search_raw.trim().is_empty(), |this| {
                        this.child(
                            div()
                                .id("ah-search-clear")
                                .w(px(18.0))
                                .h(px(18.0))
                                .flex()
                                .items_center()
                                .justify_center()
                                .rounded(px(4.0))
                                .cursor(CursorStyle::PointingHand)
                                .tooltip(ui_tooltip("清除搜索", "", p))
                                .hover(move |s| s.bg(p.bg_hover))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|app, _, _, cx| {
                                        app.history_search_input.update(cx, |f, cx| f.clear(cx));
                                        cx.notify();
                                    }),
                                )
                                .child(ui_icon(UiIcon::X, 11.5, p.text_muted)),
                        )
                    }),
            )
            .child(
                div()
                    .flex()
                    .items_center()
                    .justify_between()
                    .px_0p5()
                    .text_size(crate::theme::ui_px(11.0))
                    .text_color(p.text_muted)
                    .child(format!("{total_filtered} 个会话"))
                    .child(effective_group_by.label()),
            );

        // Build grouped expandable session cards
        let mut list = div()
            .id("right-agent-history-scroll")
            .flex()
            .flex_col()
            .flex_1()
            .min_h_0()
            .overflow_y_scroll()
            .px_2()
            .py_2()
            .gap_2();

        if self.agent_history_loading && self.agent_history.is_empty() {
            list = list.child(
                div()
                    .p_4()
                    .text_size(crate::theme::ui_px(12.0))
                    .text_color(p.text_muted)
                    .child("正在扫描本地智能体会话历史..."),
            );
        } else if filtered.is_empty() {
            let empty_msg = match scope {
                HistoryScope::Session => "当前会话暂无已关联的本地智能体会话历史",
                HistoryScope::Project => "当前选中项目暂无匹配的智能体会话历史（可切至「全部」或调整右上角筛选）",
                HistoryScope::All => "未找到匹配的本地智能体会话历史",
            };
            list = list.child(
                div()
                    .p_3()
                    .rounded(px(6.0))
                    .bg(p.bg_elevated)
                    .border_1()
                    .border_color(p.border)
                    .text_size(crate::theme::ui_px(11.5))
                    .text_color(p.text_muted)
                    .child(empty_msg),
            );
        } else {
            let mut groups: Vec<(String, Vec<AgentHistoryEntry>)> = Vec::new();
            match effective_group_by {
                HistoryGroupBy::Time => {
                    let order = ["今天", "昨天", "近 7 天", "更早"];
                    let mut map: BTreeMap<usize, (&'static str, Vec<AgentHistoryEntry>)> =
                        BTreeMap::new();
                    for item in filtered {
                        let b = history_time_bucket(item.last_ts, now_ts);
                        let rank = order.iter().position(|&x| x == b).unwrap_or(3);
                        map.entry(rank)
                            .or_insert_with(|| (b, Vec::new()))
                            .1
                            .push(item.clone());
                    }
                    for (_, (lbl, vec)) in map {
                        groups.push((lbl.to_string(), vec));
                    }
                }
                HistoryGroupBy::Driver => {
                    let mut map: BTreeMap<String, Vec<AgentHistoryEntry>> = BTreeMap::new();
                    for item in filtered {
                        map.entry(agent_display_name(&item.driver))
                            .or_default()
                            .push(item.clone());
                    }
                    for (k, vec) in map {
                        groups.push((k, vec));
                    }
                }
                HistoryGroupBy::Project => {
                    let mut map: BTreeMap<String, Vec<AgentHistoryEntry>> = BTreeMap::new();
                    for item in filtered {
                        map.entry(item.project_name.clone())
                            .or_default()
                            .push(item.clone());
                    }
                    for (k, vec) in map {
                        groups.push((k, vec));
                    }
                }
            }

            let mut card_seq = 0usize;
            for (grp_label, items) in groups {
                let mut sec = div().flex().flex_col().gap_1().child(
                    div()
                        .flex()
                        .items_center()
                        .justify_between()
                        .px_1()
                        .text_size(crate::theme::ui_px(11.0))
                        .font_weight(FontWeight::SEMIBOLD)
                        .text_color(p.text_muted)
                        .child(grp_label)
                        .child(format!("{}", items.len())),
                );

                for entry in items {
                    let idx = card_seq;
                    card_seq += 1;
                    let entry_key = history_entry_key(&entry.driver, &entry.session_id);
                    let is_expanded = self.expanded_history_key.as_deref() == Some(&entry_key);
                    let is_starred = starred_set.contains(&entry_key);
                    let age = format_compact_age(entry.last_ts, now_ts);
                    let display_drv = agent_display_name(&entry.driver);

                    let entry_for_expand = entry.clone();
                    let mut card = div()
                        .flex()
                        .flex_col()
                        .rounded(px(7.0))
                        .bg(p.bg_elevated)
                        .border_1()
                        .border_color(if is_expanded { p.border_strong } else { p.border })
                        .overflow_hidden()
                        .child(
                            div()
                                .id(("ah-card", idx))
                                .flex()
                                .flex_col()
                                .gap_1()
                                .p_2p5()
                                .cursor(CursorStyle::PointingHand)
                                .hover(move |s| s.bg(p.bg_hover))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(move |app, _, _, cx| {
                                        app.toggle_expand_history_entry(&entry_for_expand, cx);
                                    }),
                                )
                                // Row 1: title + star + expand chevron
                                .child(
                                    div()
                                        .flex()
                                        .items_center()
                                        .justify_between()
                                        .gap_1p5()
                                        .child(
                                            div()
                                                .flex_1()
                                                .min_w_0()
                                                .text_size(crate::theme::ui_px(12.0))
                                                .font_weight(FontWeight::SEMIBOLD)
                                                .text_color(p.text_primary)
                                                .truncate()
                                                .child(entry.title.clone()),
                                        )
                                        .child(
                                            div()
                                                .flex()
                                                .items_center()
                                                .gap_1()
                                                .flex_shrink_0()
                                                .when(is_starred, |this| {
                                                    this.child(ui_icon(
                                                        UiIcon::StarFilled,
                                                        11.0,
                                                        p.warning,
                                                    ))
                                                })
                                                .child(ui_icon(
                                                    if is_expanded {
                                                        UiIcon::ChevronDown
                                                    } else {
                                                        UiIcon::ChevronRight
                                                    },
                                                    12.0,
                                                    p.text_muted,
                                                )),
                                        ),
                                )
                                // Row 2: official color logo + agent label + turns + age
                                .child(
                                    div()
                                        .flex()
                                        .items_center()
                                        .justify_between()
                                        .gap_1p5()
                                        .text_size(crate::theme::ui_px(10.5))
                                        .text_color(p.text_muted)
                                        .child(
                                            div()
                                                .flex()
                                                .items_center()
                                                .gap_1p5()
                                                .min_w_0()
                                                .flex_1()
                                                .child(agent_brand_icon(
                                                    &entry.driver,
                                                    13.5,
                                                    p.text_primary,
                                                ))
                                                .child(
                                                    div()
                                                        .text_color(p.text_secondary)
                                                        .flex_shrink_0()
                                                        .child(display_drv.clone()),
                                                )
                                                .when_some(
                                                    {
                                                        let sess_label = entry
                                                            .hive_session_id
                                                            .as_deref()
                                                            .filter(|sid| {
                                                                *sid != self.active_session_id
                                                            })
                                                            .and_then(|sid| {
                                                                self.sessions
                                                                    .iter()
                                                                    .find(|s| s.id == sid)
                                                                    .map(|s| s.name.clone())
                                                            });
                                                        if let Some(m) =
                                                            entry.hive_member_name.clone()
                                                        {
                                                            Some(match sess_label {
                                                                Some(sn) => format!("{sn}/@{m}"),
                                                                None => format!("@{m}"),
                                                            })
                                                        } else if entry.owner_kind.as_deref()
                                                            == Some("standalone_tab")
                                                        {
                                                            Some(match sess_label {
                                                                Some(sn) => {
                                                                    format!("{sn} · 独立标签")
                                                                }
                                                                None => "已绑标签".to_string(),
                                                            })
                                                        } else {
                                                            None
                                                        }
                                                    },
                                                    |this, badge_lbl| {
                                                        this.child(
                                                            div()
                                                                .px_1()
                                                                .rounded(px(3.0))
                                                                .bg(p.accent_bg)
                                                                .text_color(p.accent)
                                                                .flex_shrink_0()
                                                                .child(badge_lbl),
                                                        )
                                                    },
                                                )
                                                .child(
                                                    div()
                                                        .truncate()
                                                        .child(format!(
                                                            "{} 条消息 · {age}",
                                                            entry.turn_count
                                                        )),
                                                ),
                                        ),
                                ),
                        );

                    // Expanded detail panel matching reference layout:
                    // 1. Top capsule action row -> 2. 首次提示 -> 3. 最近轮次 (你 + 智能体) -> 4. 账户
                    if is_expanded {
                        let detail = self
                            .history_detail_cache
                            .get(&entry_key)
                            .cloned()
                            .unwrap_or_default();
                        let account_txt = if detail.account.trim().is_empty() {
                            "未知".to_string()
                        } else {
                            detail.account.clone()
                        };
                        let first_turn = if detail.first_user.trim().is_empty() {
                            entry.title.clone()
                        } else {
                            detail.first_user.clone()
                        };
                        let user_turn = if detail.latest_user.trim().is_empty() {
                            entry.title.clone()
                        } else {
                            detail.latest_user.clone()
                        };
                        let agent_turn = if detail.latest_agent.trim().is_empty() {
                            "（暂无智能体回复预览）".to_string()
                        } else {
                            detail.latest_agent.clone()
                        };

                        let key_star = entry_key.clone();
                        let first_copy = first_turn.clone();
                        let user_copy = user_turn.clone();
                        let agent_copy = agent_turn.clone();
                        let entry_resume_here = entry.clone();
                        let entry_resume_new = entry.clone();
                        let log_path_open = detail.log_path.clone();
                        let resume_cmd_copy = build_agent_resume_command(
                            &entry.driver,
                            &entry.session_id,
                            &self.prefs,
                            &home_dir,
                        );
                        let is_bound_to_other_tab = entry.owner_kind.as_deref()
                            == Some("standalone_tab")
                            && entry
                                .hive_session_id
                                .as_deref()
                                .is_some_and(|sid| !sid.is_empty() && sid != self.active_session_id);
                        let is_exclusively_bound =
                            entry.hive_member_name.is_some() || is_bound_to_other_tab;
                        let primary_btn_label = if let Some(m) = &entry.hive_member_name {
                            format!("跳转并唤醒 @{m}")
                        } else if is_bound_to_other_tab {
                            "跳转至归属会话".to_string()
                        } else {
                            "在当前会话中恢复".to_string()
                        };

                        card = card.child(
                            div()
                                .flex()
                                .flex_col()
                                .gap_2p5()
                                .px_2p5()
                                .py_2p5()
                                .border_t_1()
                                .border_color(p.border)
                                .bg(p.bg_sidebar)
                                // 1. Top capsule action bar
                                .child(
                                    div()
                                        .flex()
                                        .flex_wrap()
                                        .items_center()
                                        .gap_1p5()
                                        .child(
                                            div()
                                                .id(("ah-resume-here", idx))
                                                .flex()
                                                .items_center()
                                                .gap_1()
                                                .px_2p5()
                                                .py(px(4.5))
                                                .rounded(px(6.0))
                                                .bg(p.text_primary)
                                                .text_color(p.bg_canvas)
                                                .text_size(crate::theme::ui_px(11.0))
                                                .font_weight(FontWeight::SEMIBOLD)
                                                .cursor(CursorStyle::PointingHand)
                                                .tooltip(ui_tooltip(
                                                    "在当前终端窗口中原地恢复此会话",
                                                    "",
                                                    p,
                                                ))
                                                .on_mouse_down(
                                                    MouseButton::Left,
                                                    cx.listener(move |app, _, window, cx| {
                                                        app.resume_agent_history_entry(
                                                            entry_resume_here.clone(),
                                                            false,
                                                            window,
                                                            cx,
                                                        );
                                                        cx.stop_propagation();
                                                    }),
                                                )
                                                .child(ui_icon(UiIcon::Play, 11.0, p.bg_canvas))
                                                .child(primary_btn_label),
                                        )
                                        .when(!is_exclusively_bound, |this| {
                                            this.child(
                                                div()
                                                    .id(("ah-resume-new", idx))
                                                    .flex()
                                                    .items_center()
                                                    .gap_1()
                                                    .px_2()
                                                    .py(px(4.5))
                                                    .rounded(px(6.0))
                                                    .bg(p.bg_elevated)
                                                    .border_1()
                                                    .border_color(p.border_strong)
                                                    .text_size(crate::theme::ui_px(11.0))
                                                    .text_color(p.text_primary)
                                                    .cursor(CursorStyle::PointingHand)
                                                    .tooltip(ui_tooltip(
                                                        "在新标签页中恢复此会话",
                                                        "",
                                                        p,
                                                    ))
                                                    .hover(move |s| s.bg(p.bg_hover))
                                                    .on_mouse_down(
                                                        MouseButton::Left,
                                                        cx.listener(move |app, _, window, cx| {
                                                            app.resume_agent_history_entry(
                                                                entry_resume_new.clone(),
                                                                true,
                                                                window,
                                                                cx,
                                                            );
                                                            cx.stop_propagation();
                                                        }),
                                                    )
                                                    .child(ui_icon(
                                                        UiIcon::MessageSquare,
                                                        11.0,
                                                        p.text_secondary,
                                                    ))
                                                    .child("在新标签页中恢复"),
                                            )
                                        })
                                        .child(
                                            div()
                                                .id(("ah-star-btn", idx))
                                                .flex()
                                                .items_center()
                                                .gap_1()
                                                .px_2()
                                                .py(px(4.5))
                                                .rounded(px(6.0))
                                                .cursor(CursorStyle::PointingHand)
                                                .bg(if is_starred {
                                                    p.warning_bg
                                                } else {
                                                    p.bg_elevated
                                                })
                                                .border_1()
                                                .border_color(if is_starred {
                                                    p.warning
                                                } else {
                                                    p.border
                                                })
                                                .hover(move |s| s.bg(p.bg_hover))
                                                .on_mouse_down(
                                                    MouseButton::Left,
                                                    cx.listener(move |app, _, _, cx| {
                                                        app.toggle_star_history_entry(
                                                            key_star.clone(),
                                                            cx,
                                                        );
                                                        cx.stop_propagation();
                                                    }),
                                                )
                                                .child(ui_icon(
                                                    if is_starred {
                                                        UiIcon::StarFilled
                                                    } else {
                                                        UiIcon::Star
                                                    },
                                                    11.0,
                                                    if is_starred {
                                                        p.warning
                                                    } else {
                                                        p.text_muted
                                                    },
                                                ))
                                                .child(
                                                    div()
                                                        .text_size(crate::theme::ui_px(11.0))
                                                        .text_color(if is_starred {
                                                            p.warning
                                                        } else {
                                                            p.text_secondary
                                                        })
                                                        .child(if is_starred {
                                                            "已收藏"
                                                        } else {
                                                            "收藏"
                                                        }),
                                                ),
                                        )
                                        .child(
                                            div()
                                                .id(("ah-view-log", idx))
                                                .flex()
                                                .items_center()
                                                .gap_1()
                                                .px_2()
                                                .py(px(4.5))
                                                .rounded(px(6.0))
                                                .cursor(CursorStyle::PointingHand)
                                                .hover(move |s| s.bg(p.bg_hover))
                                                .tooltip(ui_tooltip(
                                                    if log_path_open.is_empty() {
                                                        "复制会话恢复命令"
                                                    } else {
                                                        "在中间标签页打开原始日志"
                                                    },
                                                    "",
                                                    p,
                                                ))
                                                .on_mouse_down(
                                                    MouseButton::Left,
                                                    cx.listener(move |app, _, _, cx| {
                                                        if !log_path_open.is_empty() {
                                                            let lp = PathBuf::from(&log_path_open);
                                                            if let (Some(parent), Some(fname)) =
                                                                (lp.parent(), lp.file_name())
                                                            {
                                                                app.open_file_tab(
                                                                    parent.to_string_lossy().to_string(),
                                                                    fname.to_string_lossy().to_string(),
                                                                    cx,
                                                                );
                                                                cx.stop_propagation();
                                                                return;
                                                            }
                                                        }
                                                        cx.write_to_clipboard(
                                                            ClipboardItem::new_string(
                                                                resume_cmd_copy.clone(),
                                                            ),
                                                        );
                                                        app.set_toast(
                                                            "已复制会话恢复命令",
                                                            false,
                                                            cx,
                                                        );
                                                        cx.stop_propagation();
                                                    }),
                                                )
                                                .child(ui_icon(
                                                    UiIcon::FileCode,
                                                    11.5,
                                                    p.text_muted,
                                                ))
                                                .child(
                                                    div()
                                                        .text_size(crate::theme::ui_px(11.0))
                                                        .text_color(p.text_secondary)
                                                        .child("查看日志"),
                                                ),
                                        ),
                                )
                                // 2. First Prompt section (`首次提示`)
                                .child(
                                    div()
                                        .flex()
                                        .flex_col()
                                        .gap_1()
                                        .child(
                                            div()
                                                .flex()
                                                .items_center()
                                                .gap_1()
                                                .text_size(crate::theme::ui_px(11.0))
                                                .font_weight(FontWeight::SEMIBOLD)
                                                .text_color(p.text_muted)
                                                .child(ui_icon(UiIcon::Edit, 11.0, p.text_muted))
                                                .child("首次提示"),
                                        )
                                        .child(
                                            div()
                                                .flex()
                                                .flex_col()
                                                .gap_1()
                                                .p_2()
                                                .rounded(px(6.0))
                                                .bg(p.bg_canvas)
                                                .border_1()
                                                .border_color(p.border)
                                                .child(
                                                    div()
                                                        .flex()
                                                        .items_center()
                                                        .justify_between()
                                                        .child(
                                                            div()
                                                                .text_size(crate::theme::ui_px(10.5))
                                                                .font_weight(FontWeight::MEDIUM)
                                                                .text_color(p.text_muted)
                                                                .child("你"),
                                                        )
                                                        .child(
                                                            div()
                                                                .id(("ah-cp-first", idx))
                                                                .flex()
                                                                .items_center()
                                                                .gap_1()
                                                                .px_1p5()
                                                                .py(px(1.5))
                                                                .rounded(px(4.0))
                                                                .cursor(CursorStyle::PointingHand)
                                                                .hover(move |s| s.bg(p.bg_hover))
                                                                .on_mouse_down(
                                                                    MouseButton::Left,
                                                                    cx.listener(
                                                                        move |app, _, _, cx| {
                                                                            cx.write_to_clipboard(
                                                                                ClipboardItem::new_string(
                                                                                    first_copy
                                                                                        .clone(),
                                                                                ),
                                                                            );
                                                                            app.set_toast(
                                                                                "已复制首次提示",
                                                                                false,
                                                                                cx,
                                                                            );
                                                                            cx.stop_propagation();
                                                                        },
                                                                    ),
                                                                )
                                                                .child(ui_icon(
                                                                    UiIcon::Copy,
                                                                    10.5,
                                                                    p.text_muted,
                                                                ))
                                                                .child(
                                                                    div()
                                                                        .text_size(crate::theme::ui_px(10.5))
                                                                        .text_color(
                                                                            p.text_secondary,
                                                                        )
                                                                        .child("复制"),
                                                                ),
                                                        ),
                                                )
                                                .child(
                                                    div()
                                                        .text_size(crate::theme::ui_px(11.5))
                                                        .text_color(p.text_primary)
                                                        .child(first_turn),
                                                ),
                                        ),
                                )
                                // 3. Latest Turn section (`最近轮次`: 你 + 智能体)
                                .child(
                                    div()
                                        .flex()
                                        .flex_col()
                                        .gap_1p5()
                                        .child(
                                            div()
                                                .flex()
                                                .items_center()
                                                .gap_1()
                                                .text_size(crate::theme::ui_px(11.0))
                                                .font_weight(FontWeight::SEMIBOLD)
                                                .text_color(p.text_muted)
                                                .child(ui_icon(
                                                    UiIcon::MessageSquare,
                                                    11.0,
                                                    p.text_muted,
                                                ))
                                                .child("最近轮次"),
                                        )
                                        // User turn box
                                        .child(
                                            div()
                                                .flex()
                                                .flex_col()
                                                .gap_1()
                                                .p_2()
                                                .rounded(px(6.0))
                                                .bg(p.bg_canvas)
                                                .border_1()
                                                .border_color(p.border)
                                                .child(
                                                    div()
                                                        .flex()
                                                        .items_center()
                                                        .justify_between()
                                                        .child(
                                                            div()
                                                                .text_size(crate::theme::ui_px(10.5))
                                                                .font_weight(FontWeight::MEDIUM)
                                                                .text_color(p.text_muted)
                                                                .child("你"),
                                                        )
                                                        .child(
                                                            div()
                                                                .id(("ah-cp-user", idx))
                                                                .flex()
                                                                .items_center()
                                                                .gap_1()
                                                                .px_1p5()
                                                                .py(px(1.5))
                                                                .rounded(px(4.0))
                                                                .cursor(CursorStyle::PointingHand)
                                                                .hover(move |s| s.bg(p.bg_hover))
                                                                .on_mouse_down(
                                                                    MouseButton::Left,
                                                                    cx.listener(
                                                                        move |app, _, _, cx| {
                                                                            cx.write_to_clipboard(
                                                                                ClipboardItem::new_string(
                                                                                    user_copy
                                                                                        .clone(),
                                                                                ),
                                                                            );
                                                                            app.set_toast(
                                                                                "已复制你的提问",
                                                                                false,
                                                                                cx,
                                                                            );
                                                                            cx.stop_propagation();
                                                                        },
                                                                    ),
                                                                )
                                                                .child(ui_icon(
                                                                    UiIcon::Copy,
                                                                    10.5,
                                                                    p.text_muted,
                                                                ))
                                                                .child(
                                                                    div()
                                                                        .text_size(crate::theme::ui_px(10.5))
                                                                        .text_color(
                                                                            p.text_secondary,
                                                                        )
                                                                        .child("复制"),
                                                                ),
                                                        ),
                                                )
                                                .child(
                                                    div()
                                                        .text_size(crate::theme::ui_px(11.5))
                                                        .text_color(p.text_primary)
                                                        .child(user_turn),
                                                ),
                                        )
                                        // Agent turn box
                                        .child(
                                            div()
                                                .flex()
                                                .flex_col()
                                                .gap_1()
                                                .p_2()
                                                .rounded(px(6.0))
                                                .bg(p.bg_canvas)
                                                .border_1()
                                                .border_color(p.border)
                                                .child(
                                                    div()
                                                        .flex()
                                                        .items_center()
                                                        .justify_between()
                                                        .child(
                                                            div()
                                                                .text_size(crate::theme::ui_px(10.5))
                                                                .font_weight(FontWeight::MEDIUM)
                                                                .text_color(p.text_muted)
                                                                .child("智能体"),
                                                        )
                                                        .child(
                                                            div()
                                                                .id(("ah-cp-agent", idx))
                                                                .flex()
                                                                .items_center()
                                                                .gap_1()
                                                                .px_1p5()
                                                                .py(px(1.5))
                                                                .rounded(px(4.0))
                                                                .cursor(CursorStyle::PointingHand)
                                                                .hover(move |s| s.bg(p.bg_hover))
                                                                .on_mouse_down(
                                                                    MouseButton::Left,
                                                                    cx.listener(
                                                                        move |app, _, _, cx| {
                                                                            cx.write_to_clipboard(
                                                                                ClipboardItem::new_string(
                                                                                    agent_copy
                                                                                        .clone(),
                                                                                ),
                                                                            );
                                                                            app.set_toast(
                                                                                "已复制智能体回复",
                                                                                false,
                                                                                cx,
                                                                            );
                                                                            cx.stop_propagation();
                                                                        },
                                                                    ),
                                                                )
                                                                .child(ui_icon(
                                                                    UiIcon::Copy,
                                                                    10.5,
                                                                    p.text_muted,
                                                                ))
                                                                .child(
                                                                    div()
                                                                        .text_size(crate::theme::ui_px(10.5))
                                                                        .text_color(
                                                                            p.text_secondary,
                                                                        )
                                                                        .child("复制"),
                                                                ),
                                                        ),
                                                )
                                                .child(
                                                    div()
                                                        .text_size(crate::theme::ui_px(11.5))
                                                        .text_color(p.text_secondary)
                                                        .child(agent_turn),
                                                ),
                                        ),
                                )
                                // 4. Account section (`账户`)
                                .child(
                                    div()
                                        .flex()
                                        .flex_col()
                                        .gap_0p5()
                                        .pt_0p5()
                                        .child(
                                            div()
                                                .text_size(crate::theme::ui_px(11.0))
                                                .font_weight(FontWeight::SEMIBOLD)
                                                .text_color(p.text_muted)
                                                .child("账户"),
                                        )
                                        .child(
                                            div()
                                                .text_size(crate::theme::ui_px(11.5))
                                                .text_color(p.text_primary)
                                                .truncate()
                                                .child(account_txt),
                                        ),
                                ),
                        );
                    }

                    sec = sec.child(card);
                }

                list = list.child(sec);
            }
        }

        div()
            .flex()
            .flex_col()
            .size_full()
            .min_h_0()
            .child(header)
            .child(scope_bar)
            .child(controls)
            .child(list)
    }
}

fn monochrome_file_icon(ext: &str) -> UiIcon {
    match ext {
        ".png" | ".jpg" | ".jpeg" | ".webp" | ".gif" | ".bmp" | ".svg" | ".ico" => UiIcon::Image,
        ".md" | ".markdown" | ".mdx" | ".txt" | ".log" | ".pdf" => UiIcon::FileText,
        _ => UiIcon::FileCode,
    }
}

fn header_svg_btn(
    id: impl Into<gpui::ElementId>,
    icon: UiIcon,
    tooltip: &'static str,
    active: bool,
    p: ThemePalette,
    on_click: impl Fn(&MouseDownEvent, &mut Window, &mut gpui::App) + 'static,
) -> impl IntoElement {
    let icon_color = if active {
        p.text_primary
    } else {
        p.text_muted
    };
    div()
        .id(id)
        .w(px(22.0))
        .h(px(22.0))
        .flex()
        .items_center()
        .justify_center()
        .rounded(px(4.0))
        .cursor(CursorStyle::PointingHand)
        .tooltip(ui_tooltip(tooltip, "", p))
        .bg(if active {
            p.bg_active
        } else {
            gpui::transparent_black()
        })
        .hover(move |s| s.bg(p.bg_hover))
        .on_mouse_down(MouseButton::Left, on_click)
        .child(ui_icon(icon, 14.0, icon_color))
}

fn header_icon_btn(
    id: &'static str,
    glyph: &'static str,
    tooltip: &'static str,
    active: bool,
    p: ThemePalette,
    on_click: impl Fn(&MouseDownEvent, &mut Window, &mut gpui::App) + 'static,
) -> impl IntoElement {
    div()
        .id(id)
        .w(px(22.0))
        .h(px(22.0))
        .flex()
        .items_center()
        .justify_center()
        .rounded(px(4.0))
        .cursor(CursorStyle::PointingHand)
        .tooltip(ui_tooltip(tooltip, "", p))
        .bg(if active {
            p.accent_bg
        } else {
            gpui::transparent_black()
        })
        .text_size(crate::theme::ui_px(11.0))
        .text_color(if active { p.accent } else { p.text_muted })
        .hover(move |s| s.bg(p.bg_hover).text_color(p.text_primary))
        .on_mouse_down(MouseButton::Left, on_click)
        .child(glyph)
}

fn row_micro_btn(
    id: (&'static str, usize),
    glyph: &'static str,
    tooltip: &'static str,
    color: gpui::Hsla,
    p: ThemePalette,
    on_click: impl Fn(&MouseDownEvent, &mut Window, &mut gpui::App) + 'static,
) -> impl IntoElement {
    div()
        .id(id)
        .px_1()
        .h(px(18.0))
        .flex()
        .items_center()
        .justify_center()
        .rounded(px(3.0))
        .cursor(CursorStyle::PointingHand)
        .tooltip(ui_tooltip(tooltip, "", p))
        .font_family(SharedString::from("Menlo"))
        .text_size(crate::theme::ui_px(9.5))
        .font_weight(FontWeight::MEDIUM)
        .text_color(color)
        .hover(move |s| s.bg(p.bg_active).text_color(p.text_primary))
        .on_mouse_down(MouseButton::Left, on_click)
        .child(glyph)
}

fn build_workspace_git_status_map(
    root_dir: &str,
    g: &crate::models::GitContext,
) -> (
    std::collections::HashMap<String, crate::fs_browser::GitBadgeKind>,
    HashSet<String>,
) {
    if g.sub_repos.is_empty() {
        return build_git_status_map(&g.changed_files);
    }
    let canon_root = std::fs::canonicalize(root_dir).unwrap_or_else(|_| PathBuf::from(root_dir));
    let mut combined: Vec<crate::models::GitFileStatus> = g.changed_files.clone();
    for sub in &g.sub_repos {
        let sub_path = std::fs::canonicalize(&sub.work_dir)
            .unwrap_or_else(|_| PathBuf::from(&sub.work_dir));
        let Ok(rel_sub) = sub_path.strip_prefix(&canon_root) else {
            continue;
        };
        let sub_prefix = rel_sub
            .components()
            .map(|c| c.as_os_str().to_string_lossy())
            .collect::<Vec<_>>()
            .join("/");
        if sub_prefix.is_empty() {
            continue;
        }
        for f in &sub.changed_files {
            let norm_f = crate::fs_browser::normalize_git_status_path(&f.path);
            if norm_f.is_empty() {
                continue;
            }
            combined.push(crate::models::GitFileStatus {
                code: f.code.clone(),
                path: format!("{sub_prefix}/{norm_f}"),
            });
        }
    }
    build_git_status_map(&combined)
}

#[allow(clippy::too_many_arguments)]
fn sc_group_header(
    title: &'static str,
    count: usize,
    accent: gpui::Hsla,
    btn_id: impl Into<gpui::ElementId>,
    btn_glyph: &'static str,
    btn_tooltip: &'static str,
    p: ThemePalette,
    on_group_action: impl Fn(&MouseDownEvent, &mut Window, &mut gpui::App) + 'static,
) -> impl IntoElement {
    div()
        .flex()
        .items_center()
        .justify_between()
        .px_1p5()
        .py(px(3.0))
        .child(
            div()
                .flex()
                .items_center()
                .gap_1p5()
                .child(
                    div()
                        .text_size(crate::theme::ui_px(10.5))
                        .font_weight(FontWeight::SEMIBOLD)
                        .text_color(p.text_secondary)
                        .child(title),
                )
                .child(
                    div()
                        .px_1()
                        .rounded(px(999.0))
                        .bg(p.bg_elevated)
                        .text_size(crate::theme::ui_px(9.5))
                        .font_weight(FontWeight::SEMIBOLD)
                        .text_color(accent)
                        .child(format!("{count}")),
                ),
        )
        .child(
            div()
                .id(btn_id)
                .w(px(20.0))
                .h(px(20.0))
                .flex()
                .items_center()
                .justify_center()
                .rounded(px(4.0))
                .cursor(CursorStyle::PointingHand)
                .tooltip(ui_tooltip(btn_tooltip, "", p))
                .font_family(SharedString::from("Menlo"))
                .text_size(crate::theme::ui_px(12.0))
                .font_weight(FontWeight::BOLD)
                .text_color(p.text_secondary)
                .hover(move |s| s.bg(p.bg_hover).text_color(p.text_primary))
                .on_mouse_down(MouseButton::Left, on_group_action)
                .child(btn_glyph),
        )
}

fn lease_short_repo_name(lease: &WriteLease, session: Option<&Session>) -> String {
    let norm = lease.repo_root.trim().trim_end_matches('/');
    if let Some(sess) = session {
        for sr in &sess.sub_repos {
            let p1 = sr.path.trim().trim_end_matches('/');
            let p2 = sr.effective_path.trim().trim_end_matches('/');
            if (!p1.is_empty() && p1 == norm) || (!p2.is_empty() && p2 == norm) {
                if !sr.name.trim().is_empty() {
                    return sr.name.trim().to_string();
                }
            }
        }
    }
    if norm.is_empty() {
        "repo".to_string()
    } else {
        Path::new(norm)
            .file_name()
            .map(|s| s.to_string_lossy().to_string())
            .unwrap_or_else(|| norm.to_string())
    }
}

fn compact_commit_ref(raw: &str) -> String {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return String::new();
    }
    if trimmed.starts_with("doc-sha256:") {
        return trimmed.chars().take(18).collect();
    }
    if trimmed.len() > 7 {
        trimmed.chars().take(7).collect()
    } else {
        trimmed.to_string()
    }
}

fn option_matches_answer(opt: &DecisionOption, opt_idx: usize, answered: &str) -> bool {
    let ans = answered.trim();
    if ans.is_empty() {
        return false;
    }
    if !opt.id.trim().is_empty() && opt.id.trim().eq_ignore_ascii_case(ans) {
        return true;
    }
    if !opt.label.trim().is_empty() && opt.label.trim().eq_ignore_ascii_case(ans) {
        return true;
    }
    ans.parse::<usize>().ok() == Some(opt_idx + 1)
}

fn resolve_answered_option_label(post: &BoardPost) -> String {
    let ans = post.answered_option.trim();
    for (idx, opt) in post.options.iter().enumerate() {
        if option_matches_answer(opt, idx, ans) {
            if !opt.label.trim().is_empty() {
                return opt.label.trim().to_string();
            }
            if !opt.id.trim().is_empty() {
                return opt.id.trim().to_string();
            }
        }
    }
    ans.to_string()
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::models::SubRepoSpec;

    #[test]
    fn test_lease_short_repo_name_prefers_sub_repo_spec_and_falls_back_to_basename() {
        let sess = Session {
            repo_root: "/tmp/workspace".into(),
            sub_repos: vec![SubRepoSpec {
                name: "api-py".into(),
                path: "/tmp/workspace/backend-service".into(),
                effective_path: "/tmp/workspace/backend-service-wt".into(),
                is_git: true,
                ..Default::default()
            }],
            ..Default::default()
        };
        let l1 = WriteLease {
            repo_root: "/tmp/workspace/backend-service-wt/".into(),
            owner_member: "py".into(),
            ..Default::default()
        };
        assert_eq!(lease_short_repo_name(&l1, Some(&sess)), "api-py");

        let l2 = WriteLease {
            repo_root: "/tmp/workspace/ios".into(),
            owner_member: "ios".into(),
            ..Default::default()
        };
        assert_eq!(lease_short_repo_name(&l2, Some(&sess)), "ios");
    }

    #[test]
    fn test_resolve_answered_option_label_matches_id_label_and_ordinal() {
        let mut post = BoardPost {
            ask: "选择方案？".into(),
            options: vec![
                DecisionOption {
                    id: "opt_a".into(),
                    label: "保守灰度".into(),
                    description: String::new(),
                    recommended: true,
                },
                DecisionOption {
                    id: "opt_b".into(),
                    label: "直接全量".into(),
                    description: String::new(),
                    recommended: false,
                },
            ],
            answered_option: "opt_a".into(),
            ..Default::default()
        };
        assert_eq!(resolve_answered_option_label(&post), "保守灰度");

        post.answered_option = "2".into();
        assert_eq!(resolve_answered_option_label(&post), "直接全量");

        post.answered_option = "自定义方案".into();
        assert_eq!(resolve_answered_option_label(&post), "自定义方案");
    }
}
