use std::path::{Path, PathBuf};

use gpui::{
    ClipboardItem, Context, CursorStyle, Focusable, FontWeight, IntoElement, MouseButton,
    MouseDownEvent, SharedString, Window, WindowControlArea, anchored, canvas, deferred, div,
    point, prelude::*, px,
};

use crate::agent_catalog::{agent_display_name, discover_all_agents};
use crate::fs_browser::{FilePreviewContent, scan_file_tree_for_search};
use crate::icons::{UiIcon, agent_brand_icon, spinner_frame_icon, ui_icon, ui_tooltip};
use crate::models::SettingsCategory;
use crate::terminal::TerminalLinkTarget;
use crate::text_input::TextField;
use crate::theme::hex;
use crate::webview_host::open_external_url;
use crate::workspace::left_sidebar::AgentVisualStatus;
use crate::workspace::{
    ContextMenuKind, DropEdge, ModalState, ResolvedTerminalPath, RightInspectorTab, TITLEBAR_HEIGHT,
    TabDragState, TabHitbox, TabKind, TerminalLinkPopoverState, WorkspaceApp,
};

impl WorkspaceApp {
    /// Left column 36px top header (starts at y = 0, spans above app_rail + left_sidebar):
    /// macOS traffic-light safe zone + minimal brand title + draggable double-click zoom spacer
    /// + left-sidebar collapse icon button.
    pub fn render_left_column_header(
        &mut self,
        _window: &mut Window,
        cx: &mut Context<Self>,
    ) -> impl IntoElement {
        let p = self.palette;
        div()
            .id("tb-left-col-hdr")
            .flex()
            .items_center()
            .justify_between()
            .w_full()
            .h(px(TITLEBAR_HEIGHT))
            .min_h(px(TITLEBAR_HEIGHT))
            .pl(px(76.0)) // macOS native traffic-light safe zone
            .pr(px(8.0))
            .bg(p.bg_shell)
            .border_b_1()
            .border_color(p.border_panel)
            .window_control_area(WindowControlArea::Drag)
            .on_mouse_down(
                MouseButton::Left,
                cx.listener(|_, ev: &MouseDownEvent, window, _| {
                    if ev.click_count == 2 {
                        window.zoom_window();
                    } else {
                        window.start_window_move();
                    }
                }),
            )
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .min_w_0()
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(12.5))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(p.text_primary)
                            .child("Hive"),
                    ),
            )
            .child(titlebar_icon_btn(
                "tb-toggle-left",
                UiIcon::PanelLeft,
                "折叠左侧工作区栏",
                "⌘\\",
                false,
                false,
                p,
                cx.listener(|app, _, _, cx| {
                    app.left_collapsed = !app.left_collapsed;
                    cx.notify();
                    cx.stop_propagation();
                }),
            ))
    }

    /// Renders a 36px top tab header (starting at y = 0) for either the LEFT primary pane group
    /// (`is_secondary_pane = false`) or the RIGHT split pane group (`is_secondary_pane = true`).
    /// When split view is active, each pane owns its own independent tab list and `+` menu button!
    pub fn render_pane_tab_header(
        &mut self,
        is_secondary_pane: bool,
        is_split_open: bool,
        _window: &mut Window,
        cx: &mut Context<Self>,
    ) -> gpui::Div {
        let p = self.palette;
        let tab_key = self.active_tab_key();
        let hibernated = self.hibernated_tabs.clone();
        let left_collapsed = self.left_collapsed;
        let right_collapsed = self.right_collapsed;

        let spin_frame = self.spinner_frame;
        let tab_summaries: Vec<(
            usize,
            u64,
            String,
            Option<String>,
            UiIcon,
            Option<AgentVisualStatus>,
            bool,
            bool,
            bool,
            bool,
        )> = self
            .session_tabs
            .get(&tab_key)
            .map(|set| {
                let pane_indices = if is_secondary_pane {
                    set.secondary_tab_indices()
                } else {
                    set.primary_tab_indices()
                };
                let pane_active_idx = if is_secondary_pane {
                    set.resolved_split_right_index()
                } else {
                    set.resolved_primary_index()
                };
                pane_indices
                    .into_iter()
                    .filter_map(|i| {
                        let t = set.tabs.get(i)?;
                        let is_hib = hibernated.contains(&t.id);
                        let is_pinned = self.pinned_tab_ids.contains(&t.id);
                        let is_dirty = matches!(
                            &t.kind,
                            TabKind::FilePreview { is_dirty: true, .. }
                        );
                        let mut brand_drv: Option<String> = None;
                        let mut agent_status: Option<AgentVisualStatus> = None;
                        let icon = if is_hib {
                            UiIcon::Moon
                        } else {
                            match &t.kind {
                                TabKind::AgentCli {
                                    member_name,
                                    terminal,
                                    ..
                                } => {
                                    let mem_opt = self
                                        .session_status
                                        .as_ref()
                                        .and_then(|st| {
                                            st.members.iter().find(|m| &m.name == member_name)
                                        });
                                    let drv = mem_opt
                                        .map(|m| m.driver.as_str())
                                        .unwrap_or("agy");
                                    brand_drv = Some(drv.to_string());
                                    let alive = terminal
                                        .as_ref()
                                        .is_some_and(|tv| tv.read(cx).session().is_alive());
                                    if let Some(m) = mem_opt {
                                        agent_status = Some(self.resolve_member_visual_status(
                                            &tab_key,
                                            m,
                                            alive || m.live_terminals > 0,
                                            cx,
                                        ));
                                    } else {
                                        agent_status = Some(
                                            self.resolve_mounted_agent_visual_status(
                                                &tab_key,
                                                Some(t.id),
                                                alive,
                                                cx,
                                            ),
                                        );
                                    }
                                    UiIcon::Terminal
                                }
                                TabKind::Shell {
                                    agent_driver,
                                    terminal,
                                    ..
                                } => {
                                    if let Some(drv) = agent_driver {
                                        brand_drv = Some(drv.clone());
                                        let alive = terminal.read(cx).session().is_alive();
                                        agent_status = Some(
                                            self.resolve_mounted_agent_visual_status(
                                                &tab_key,
                                                Some(t.id),
                                                alive,
                                                cx,
                                            ),
                                        );
                                    } else if t.title.starts_with("Antigravity · ") {
                                        brand_drv = Some("agy".to_string());
                                    } else if t.title.starts_with("Codex · ") {
                                        brand_drv = Some("codex".to_string());
                                    } else if t.title.starts_with("Claude Code · ") {
                                        brand_drv = Some("claude".to_string());
                                    } else if t.title.starts_with("Grok · ") {
                                        brand_drv = Some("grok".to_string());
                                    }
                                    UiIcon::Terminal
                                }
                                TabKind::FilePreview { content, .. } => match content {
                                    FilePreviewContent::Image { .. } => UiIcon::Image,
                                    FilePreviewContent::Markdown { .. } => UiIcon::BookOpen,
                                    _ => UiIcon::FileCode,
                                },
                                TabKind::Diff { .. } => UiIcon::GitBranch,
                                TabKind::Web { url, is_pdf, .. } => {
                                    if *is_pdf {
                                        UiIcon::FileText
                                    } else if crate::webview_host::media_kind_for_url(url).is_some()
                                    {
                                        UiIcon::Play
                                    } else {
                                        UiIcon::Globe
                                    }
                                }
                            }
                        };
                        Some((
                            i,
                            t.id,
                            t.title.clone(),
                            brand_drv,
                            icon,
                            agent_status,
                            pane_active_idx == Some(i),
                            is_hib,
                            is_pinned,
                            is_dirty,
                        ))
                    })
                    .collect()
            })
            .unwrap_or_default();

        let strip_id = if is_secondary_pane {
            "titlebar-tabs-strip-secondary"
        } else {
            "titlebar-tabs-strip-primary"
        };
        let mut tabs_strip = div()
            .id(strip_id)
            .flex()
            .items_center()
            .gap_1()
            .min_w_0()
            .overflow_x_scroll();

        let active_tab_drag = match &self.tab_drag {
            Some(TabDragState::ActiveDrag {
                tab_id,
                drop_target,
                ..
            }) => Some((*tab_id, *drop_target)),
            _ => None,
        };

        for (
            idx,
            tab_id,
            title,
            brand_drv,
            icon,
            agent_status,
            active,
            is_hib,
            is_pinned,
            is_dirty,
        ) in tab_summaries
        {
            let is_dragging_this = active_tab_drag.is_some_and(|(tid, _)| tid == tab_id);
            let tab_drop_edge = active_tab_drag.and_then(|(_, dt)| {
                dt.filter(|t| t.target_tab_id == tab_id && t.target_is_secondary == is_secondary_pane)
                    .map(|t| t.edge)
            });
            let tab_hitboxes_rc = self.tab_hitboxes.clone();
            let drag_title = title.clone();
            let tab_status_badge: Option<gpui::AnyElement> = match agent_status {
                Some(AgentVisualStatus::Working) => Some(
                    ui_icon(spinner_frame_icon(spin_frame), 11.0, p.warning).into_any_element(),
                ),
                Some(AgentVisualStatus::WaitingApproval) => Some(
                    ui_icon(
                        UiIcon::MessageCircleQuestion,
                        11.0,
                        if p.is_dark { hex(0xfb923c) } else { hex(0xea580c) },
                    )
                    .into_any_element(),
                ),
                Some(AgentVisualStatus::DoneUnread) => Some(
                    ui_icon(
                        UiIcon::CircleCheck,
                        11.0,
                        if p.is_dark { hex(0x34d399) } else { hex(0x059669) },
                    )
                    .into_any_element(),
                ),
                Some(AgentVisualStatus::Error) => Some(
                    div()
                        .w(px(6.0))
                        .h(px(6.0))
                        .rounded_full()
                        .flex_shrink_0()
                        .bg(p.danger)
                        .into_any_element(),
                ),
                _ => None,
            };
            tabs_strip = tabs_strip.child(
                div()
                    .id(("tb-tab", tab_id))
                    .relative()
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .h(px(24.0))
                    .px_2()
                    .rounded(px(6.0))
                    .cursor(if is_dragging_this {
                        CursorStyle::ClosedHand
                    } else {
                        CursorStyle::PointingHand
                    })
                    .flex_shrink_0()
                    .tooltip(ui_tooltip(title.clone(), "拖动排序 · 右键管理 · 中键关闭", p))
                    .when(is_dragging_this, |this| this.opacity(0.45))
                    .bg(if active {
                        p.bg_shell_active
                    } else {
                        gpui::transparent_black()
                    })
                    .border_1()
                    .border_color(if is_dragging_this {
                        p.accent
                    } else if active {
                        p.border_strong
                    } else {
                        gpui::transparent_black()
                    })
                    .hover(move |s| {
                        s.bg(if active {
                            p.bg_shell_active
                        } else {
                            p.bg_shell_hover
                        })
                    })
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(move |app, ev: &MouseDownEvent, window, cx| {
                            if is_hib {
                                app.activate_tab(idx, window, cx);
                                app.wake_hibernated_tab(tab_id, window, cx);
                            } else {
                                app.activate_tab(idx, window, cx);
                            }
                            app.begin_tab_drag_press(
                                tab_id,
                                is_secondary_pane,
                                drag_title.clone(),
                                ev.position,
                                cx,
                            );
                            cx.stop_propagation();
                        }),
                    )
                    .on_mouse_down(
                        MouseButton::Middle,
                        cx.listener(move |app, _, _, cx| {
                            app.close_tab_at(idx, cx);
                            cx.stop_propagation();
                        }),
                    )
                    .on_mouse_down(
                        MouseButton::Right,
                        cx.listener(move |app, ev: &MouseDownEvent, _, cx| {
                            app.open_context_menu(
                                ContextMenuKind::Tab {
                                    tab_index: idx,
                                    tab_id,
                                },
                                f32::from(ev.position.x),
                                f32::from(ev.position.y),
                                cx,
                            );
                            cx.stop_propagation();
                        }),
                    )
                    .child(
                        div().absolute().inset_0().child(
                            canvas(
                                move |bounds, _window, _cx| {
                                    tab_hitboxes_rc.borrow_mut().push(TabHitbox {
                                        tab_id,
                                        is_secondary_pane,
                                        bounds,
                                    });
                                },
                                |_, _, _, _| (),
                            )
                            .size_full(),
                        ),
                    )
                    .when_some(tab_drop_edge, |this, edge| {
                        this.child(
                            div()
                                .absolute()
                                .top(px(2.0))
                                .bottom(px(2.0))
                                .w(px(2.5))
                                .rounded(px(1.5))
                                .bg(p.accent)
                                .when(edge == DropEdge::Before, |d| d.left_0())
                                .when(edge == DropEdge::After, |d| d.right_0()),
                        )
                    })
                    .when_some(tab_status_badge, |this, badge| this.child(badge))
                    .child(if let Some(drv) = brand_drv {
                        agent_brand_icon(
                            &drv,
                            13.5,
                            if active { p.text_primary } else { p.text_muted },
                        )
                    } else {
                        ui_icon(
                            icon,
                            13.0,
                            if active { p.text_primary } else { p.text_muted },
                        )
                        .into_any_element()
                    })
                    .child(
                        div()
                            .max_w(px(156.0))
                            .truncate()
                            .text_size(crate::theme::ui_px(12.0))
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
                            .child(title),
                    )
                    .when(is_dirty, |this| {
                        this.child(
                            div()
                                .w(px(6.0))
                                .h(px(6.0))
                                .rounded_full()
                                .flex_shrink_0()
                                .bg(p.accent),
                        )
                    })
                    .when(is_pinned, |this| {
                        this.child(ui_icon(UiIcon::Pin, 10.5, p.accent))
                    })
                    .when(!is_pinned, |this| {
                        this.child(
                            div()
                                .id(("tb-tab-close", tab_id))
                                .flex()
                                .items_center()
                                .justify_center()
                                .w(px(16.0))
                                .h(px(16.0))
                                .rounded(px(4.0))
                                .tooltip(ui_tooltip("关闭标签页", "⌘W", p))
                                .hover(move |s| s.bg(p.bg_shell_hover))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(move |app, _, _, cx| {
                                        app.close_tab_at(idx, cx);
                                        cx.stop_propagation();
                                    }),
                                )
                                .child(ui_icon(UiIcon::X, 11.0, p.text_muted)),
                        )
                    }),
            );
        }

        let menu_open_here =
            self.new_tab_menu_open && self.new_tab_target_secondary == is_secondary_pane;
        let plus_btn_id = if is_secondary_pane {
            "tb-new-tab-plus-secondary"
        } else {
            "tb-new-tab-plus-primary"
        };
        let plus_btn = div()
            .relative()
            .flex_shrink_0()
            .child(
                div()
                    .id(plus_btn_id)
                    .flex()
                    .items_center()
                    .justify_center()
                    .w(px(24.0))
                    .h(px(24.0))
                    .rounded(px(5.0))
                    .cursor(CursorStyle::PointingHand)
                    .tooltip(ui_tooltip("新建智能体会话 / 标签页 / 快速搜索", "⌥⌘T", p))
                    .bg(if menu_open_here {
                        p.bg_shell_active
                    } else {
                        gpui::transparent_black()
                    })
                    .hover(move |s| s.bg(p.bg_shell_hover))
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(move |app, _, window, cx| {
                            let same_pane = app.new_tab_target_secondary == is_secondary_pane;
                            if app.new_tab_menu_open && same_pane {
                                app.new_tab_menu_open = false;
                            } else {
                                app.new_tab_target_secondary = is_secondary_pane;
                                app.new_tab_menu_open = true;
                            }
                            app.project_add_menu_open = false;
                            app.project_group_add_menu_id = None;
                            app.context_menu = None;
                            app.terminal_link_popover = None;
                            app.attachments_popover_tab = None;
                            if app.new_tab_menu_open {
                                app.webview_host.borrow_mut().hide();
                                app.new_tab_search_input.update(cx, |f, cx| f.clear(cx));
                                let fh = app.new_tab_search_input.read(cx).focus_handle(cx);
                                window.focus(&fh, cx);
                            } else {
                                app.focus_active_center_pane(window, cx);
                            }
                            cx.notify();
                            cx.stop_propagation();
                        }),
                    )
                    .child(ui_icon(
                        UiIcon::Plus,
                        14.0,
                        if menu_open_here {
                            p.text_primary
                        } else {
                            p.text_muted
                        },
                    )),
            )
            .when(menu_open_here, |this| {
                this.child(
                    deferred(
                        anchored()
                            .snap_to_window()
                            .offset(point(px(0.0), px(28.0)))
                            .child(self.render_new_tab_dropdown(cx)),
                    )
                    .with_priority(25),
                )
            });

        let context_overlay = if !is_secondary_pane {
            self.context_menu.clone().map(|cm| {
                deferred(
                    anchored()
                        .position(point(px(cm.x), px(cm.y)))
                        .snap_to_window()
                        .child(self.render_global_context_menu(cm.kind, cx)),
                )
                .with_priority(40)
            })
        } else {
            None
        };

        let link_popover_overlay = if !is_secondary_pane {
            self.terminal_link_popover.clone().map(|lp| {
                deferred(
                    anchored()
                        .position(point(px(lp.x), px(lp.y)))
                        .snap_to_window()
                        .child(self.render_terminal_link_popover(lp, cx)),
                )
                .with_priority(45)
            })
        } else {
            None
        };

        let show_left_restore = !is_secondary_pane && left_collapsed;
        let show_right_restore = right_collapsed && (!is_split_open || is_secondary_pane);
        let spacer_id = if is_secondary_pane {
            "tb-drag-spacer-secondary"
        } else {
            "tb-drag-spacer-primary"
        };

        div()
            .relative()
            .flex()
            .items_center()
            .w_full()
            .h(px(TITLEBAR_HEIGHT))
            .min_h(px(TITLEBAR_HEIGHT))
            .pl(if show_left_restore {
                px((78.0 - crate::workspace::APP_RAIL_WIDTH).max(8.0))
            } else {
                px(8.0)
            })
            .pr(px(8.0))
            .bg(p.bg_shell)
            .border_b_1()
            .border_color(p.border_panel)
            .when(show_left_restore, |this| {
                this.child(
                    div()
                        .flex()
                        .items_center()
                        .gap_1()
                        .pr_1p5()
                        .flex_shrink_0()
                        .child(titlebar_icon_btn(
                            "tb-restore-left",
                            UiIcon::PanelLeft,
                            "展开左侧工作区栏",
                            "⌘\\",
                            false,
                            false,
                            p,
                            cx.listener(|app, _, _, cx| {
                                app.left_collapsed = false;
                                cx.notify();
                                cx.stop_propagation();
                            }),
                        )),
                )
            })
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1()
                    .min_w_0()
                    .h_full()
                    .child(tabs_strip)
                    .child(plus_btn),
            )
            // Draggable empty spacer supporting double-click window maximize/zoom
            .child(
                div()
                    .id(spacer_id)
                    .flex_1()
                    .min_w(px(20.0))
                    .h_full()
                    .window_control_area(WindowControlArea::Drag)
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(|_, ev: &MouseDownEvent, window, _| {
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
                    .flex()
                    .items_center()
                    .gap_0p5()
                    .flex_shrink_0()
                    .when(!is_split_open, |this| {
                        this.child(titlebar_icon_btn(
                            "tb-split-pane-icon",
                            UiIcon::SplitPane,
                            "开启左右分屏",
                            "⌘D",
                            false,
                            false,
                            p,
                            cx.listener(|app, _, _, cx| {
                                app.toggle_split_pane(cx);
                                cx.stop_propagation();
                            }),
                        ))
                    })
                    .when(is_secondary_pane, |this| {
                        this.child(titlebar_icon_btn(
                            "tb-close-secondary-pane",
                            UiIcon::SplitPane,
                            "收起右侧分屏面板",
                            "⌘D",
                            true,
                            false,
                            p,
                            cx.listener(|app, _, window, cx| {
                                app.close_split_right_pane_or_tab(window, cx);
                                cx.stop_propagation();
                            }),
                        ))
                    })
                    .when(show_right_restore, |this| {
                        this.child(div().w(px(1.0)).h(px(14.0)).mx_0p5().bg(p.border_strong))
                            .child(titlebar_icon_btn(
                                if is_secondary_pane {
                                    "tb-restore-right-sec"
                                } else {
                                    "tb-restore-right"
                                },
                                UiIcon::PanelRight,
                                "展开右侧检视器",
                                "⌘B",
                                false,
                                false,
                                p,
                                cx.listener(|app, _, _, cx| {
                                    app.right_collapsed = false;
                                    app.save_prefs();
                                    cx.notify();
                                    cx.stop_propagation();
                                }),
                            ))
                    }),
            )
            .when_some(context_overlay, |this, overlay| this.child(overlay))
            .when_some(link_popover_overlay, |this, overlay| this.child(overlay))
    }

    /// Right column 36px top header (starts at y = 0, directly above right inspector):
    /// 4 monochrome vector inspector icons (Explorer / Git / AgentHistory / Board) +
    /// draggable zoom spacer + collapse-right button.
    pub fn render_right_column_header(
        &mut self,
        _window: &mut Window,
        cx: &mut Context<Self>,
    ) -> impl IntoElement {
        let p = self.palette;
        let git_dirty = self.git_context.dirty_total();
        let right_tab = self.right_tab;

        div()
            .id("tb-right-col-hdr")
            .flex()
            .items_center()
            .justify_between()
            .w_full()
            .h(px(TITLEBAR_HEIGHT))
            .min_h(px(TITLEBAR_HEIGHT))
            .px(px(8.0))
            .bg(p.bg_shell)
            .border_b_1()
            .border_color(p.border_panel)
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_0p5()
                    .flex_shrink_0()
                    .child(titlebar_icon_btn(
                        "tb-ri-explorer",
                        UiIcon::Folder,
                        "文件资源管理器",
                        "⇧⌘1",
                        right_tab == RightInspectorTab::Explorer,
                        false,
                        p,
                        cx.listener(|app, _, _, cx| {
                            app.set_right_inspector_tab(RightInspectorTab::Explorer, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(titlebar_icon_btn(
                        "tb-ri-git",
                        UiIcon::GitBranch,
                        "源码控制 (Git)",
                        "⇧⌘2",
                        right_tab == RightInspectorTab::SourceControl,
                        git_dirty > 0,
                        p,
                        cx.listener(|app, _, _, cx| {
                            app.set_right_inspector_tab(RightInspectorTab::SourceControl, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(titlebar_icon_btn(
                        "tb-ri-history",
                        UiIcon::History,
                        "智能体会话历史",
                        "⇧⌘3",
                        right_tab == RightInspectorTab::AgentHistory,
                        false,
                        p,
                        cx.listener(|app, _, _, cx| {
                            app.set_right_inspector_tab(RightInspectorTab::AgentHistory, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(titlebar_icon_btn(
                        "tb-ri-board",
                        UiIcon::MessageSquare,
                        "协作看板与全局计划",
                        "⇧⌘4",
                        right_tab == RightInspectorTab::BoardPlan,
                        false,
                        p,
                        cx.listener(|app, _, _, cx| {
                            app.set_right_inspector_tab(RightInspectorTab::BoardPlan, cx);
                            cx.stop_propagation();
                        }),
                    )),
            )
            .child(
                div()
                    .id("tb-right-drag-spacer")
                    .flex_1()
                    .min_w(px(12.0))
                    .h_full()
                    .window_control_area(WindowControlArea::Drag)
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(|_, ev: &MouseDownEvent, window, _| {
                            if ev.click_count == 2 {
                                window.zoom_window();
                            } else {
                                window.start_window_move();
                            }
                        }),
                    ),
            )
            .child(titlebar_icon_btn(
                "tb-ri-toggle",
                UiIcon::PanelRight,
                "折叠右侧检视器",
                "⌘B",
                false,
                false,
                p,
                cx.listener(|app, _, _, cx| {
                    app.right_collapsed = true;
                    app.save_prefs();
                    cx.notify();
                    cx.stop_propagation();
                }),
            ))
    }

    fn render_new_tab_dropdown(&self, cx: &mut Context<Self>) -> impl IntoElement {
        let p = self.palette;
        let query = self.new_tab_search_input.read(cx).text().trim().to_string();
        let q_lower = query.to_lowercase();
        let home_dir = std::env::var("HOME")
            .map(PathBuf::from)
            .unwrap_or_else(|_| PathBuf::from("."));
        let installed_agents: Vec<_> = discover_all_agents(&self.prefs, &home_dir)
            .into_iter()
            .filter(|a| a.installed && a.enabled)
            .collect();
        let split_is_open = self.is_current_split_open();

        // Row 1: Borderless live search box
        let search_header = div()
            .flex()
            .items_center()
            .px_3()
            .py_2()
            .border_b_1()
            .border_color(p.border)
            .child(div().flex_1().min_w_0().child(self.new_tab_search_input.clone()));

        // Row 2: Quick action icon toolbar (Terminal / Web / File / SplitPane ... Settings)
        let toolbar_row = div()
            .flex()
            .items_center()
            .justify_between()
            .px_2p5()
            .py_1p5()
            .border_b_1()
            .border_color(p.border)
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .child(new_tab_toolbar_btn(
                        "ntm-tb-shell",
                        UiIcon::Terminal,
                        "新建 Shell 终端",
                        "⌘T",
                        false,
                        p,
                        cx.listener(|app, _, window, cx| {
                            app.new_tab_menu_open = false;
                            app.open_shell_tab(None, None, window, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(new_tab_toolbar_btn(
                        "ntm-tb-web",
                        UiIcon::Globe,
                        "新建网页 / PDF 标签页",
                        "⇧⌘B",
                        false,
                        p,
                        cx.listener(|app, _, window, cx| {
                            app.new_tab_menu_open = false;
                            app.open_web_url_modal(window, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(new_tab_toolbar_btn(
                        "ntm-tb-file",
                        UiIcon::FileText,
                        "快速打开文件…",
                        "⌘P",
                        false,
                        p,
                        cx.listener(|app, _, window, cx| {
                            app.new_tab_menu_open = false;
                            app.open_command_palette(true, window, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(new_tab_toolbar_btn(
                        "ntm-tb-split",
                        UiIcon::SplitPane,
                        if split_is_open {
                            "关闭左右分屏"
                        } else {
                            "切换左右分屏"
                        },
                        "⌘D",
                        split_is_open,
                        p,
                        cx.listener(|app, _, _, cx| {
                            app.new_tab_menu_open = false;
                            app.toggle_split_pane(cx);
                            cx.stop_propagation();
                        }),
                    )),
            )
            .child(new_tab_toolbar_btn(
                "ntm-tb-settings",
                UiIcon::Settings,
                "打开设置中心",
                "⌘,",
                false,
                p,
                cx.listener(|app, _, _, cx| {
                    app.new_tab_menu_open = false;
                    app.open_settings(None, cx);
                    cx.stop_propagation();
                }),
            ));

        // Row 3: Dynamic agent launchers (default) or live multi-source search results
        let mut body_list = div()
            .id("new-tab-dropdown-scroll")
            .flex()
            .flex_col()
            .gap_0p5()
            .p_1p5()
            .max_h(px(320.0))
            .overflow_y_scroll();

        let filtered_agents: Vec<_> = installed_agents
            .iter()
            .filter(|a| {
                q_lower.is_empty()
                    || a.display_name.to_lowercase().contains(&q_lower)
                    || a.id.to_lowercase().contains(&q_lower)
                    || a.detect_cmd.to_lowercase().contains(&q_lower)
            })
            .collect();

        if !q_lower.is_empty() {
            let looks_like_url = q_lower.starts_with("http://")
                || q_lower.starts_with("https://")
                || q_lower.starts_with("localhost:")
                || q_lower.starts_with("127.0.0.1:")
                || (!query.contains(' ')
                    && (q_lower.ends_with(".com")
                        || q_lower.ends_with(".org")
                        || q_lower.ends_with(".io")
                        || q_lower.ends_with(".dev")
                        || q_lower.ends_with(".ai")));
            if looks_like_url {
                let u_open = query.clone();
                body_list = body_list.child(popover_menu_row_dyn(
                    "ntm-search-open-url",
                    UiIcon::Globe,
                    format!("打开网页: {query}"),
                    "Enter",
                    p.accent,
                    p,
                    cx.listener(move |app, _, _, cx| {
                        app.new_tab_menu_open = false;
                        let is_pdf = u_open.to_lowercase().ends_with(".pdf");
                        app.open_web_tab(u_open.clone(), None, is_pdf, cx);
                        cx.stop_propagation();
                    }),
                ));
            }
        }

        let mut total_items = 0usize;

        for (ai, agent) in filtered_agents.iter().enumerate() {
            total_items += 1;
            let drv = agent.id;
            let is_primary = ai == 0 && q_lower.is_empty();
            body_list = body_list.child(
                div()
                    .id(("ntm-agent-row", ai))
                    .flex()
                    .items_center()
                    .justify_between()
                    .gap_2()
                    .px_2p5()
                    .py_1p5()
                    .rounded(px(6.0))
                    .cursor(CursorStyle::PointingHand)
                    .hover(move |s| s.bg(p.bg_hover))
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(move |app, _, window, cx| {
                            app.new_tab_menu_open = false;
                            app.open_standalone_agent_tab(None, drv, window, cx);
                            cx.stop_propagation();
                        }),
                    )
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .gap_2p5()
                            .min_w_0()
                            .child(agent_brand_icon(agent.id, 16.0, p.text_primary))
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(13.0))
                                    .font_weight(FontWeight::MEDIUM)
                                    .text_color(p.text_primary)
                                    .truncate()
                                    .child(agent.display_name),
                            ),
                    )
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .gap_1p5()
                            .flex_shrink_0()
                            .when(is_primary, |this| {
                                this.child(
                                    div()
                                        .text_size(crate::theme::ui_px(11.0))
                                        .text_color(p.text_muted)
                                        .child("⌥⌘T"),
                                )
                            })
                            .child(ui_icon(UiIcon::ChevronRight, 13.0, p.text_muted)),
                    ),
            );
        }

        // Live search across open tabs, history, and workspace files when query is non-empty
        if !q_lower.is_empty() {
            let key = self.active_tab_key();
            let matching_tabs: Vec<(usize, String)> = self
                .session_tabs
                .get(&key)
                .map(|set| {
                    set.tabs
                        .iter()
                        .enumerate()
                        .filter(|(_, t)| t.title.to_lowercase().contains(&q_lower))
                        .map(|(i, t)| (i, t.title.clone()))
                        .take(5)
                        .collect()
                })
                .unwrap_or_default();
            if !matching_tabs.is_empty() {
                body_list = body_list.child(
                    div()
                        .px_2p5()
                        .pt_1p5()
                        .pb_0p5()
                        .text_size(crate::theme::ui_px(10.5))
                        .text_color(p.text_muted)
                        .child("打开的标签页"),
                );
                for (ti, (tab_idx, tab_title)) in matching_tabs.into_iter().enumerate() {
                    total_items += 1;
                    body_list = body_list.child(popover_menu_row_dyn(
                        ("ntm-srch-tab", ti),
                        UiIcon::Layers,
                        tab_title,
                        "",
                        p.text_primary,
                        p,
                        cx.listener(move |app, _, window, cx| {
                            app.new_tab_menu_open = false;
                            app.activate_tab(tab_idx, window, cx);
                            cx.stop_propagation();
                        }),
                    ));
                }
            }

            let matching_hist: Vec<_> = self
                .agent_history
                .iter()
                .filter(|e| {
                    e.title.to_lowercase().contains(&q_lower)
                        || e.project_name.to_lowercase().contains(&q_lower)
                        || e.session_id.to_lowercase().contains(&q_lower)
                })
                .take(5)
                .cloned()
                .collect();
            if !matching_hist.is_empty() {
                body_list = body_list.child(
                    div()
                        .px_2p5()
                        .pt_1p5()
                        .pb_0p5()
                        .text_size(crate::theme::ui_px(10.5))
                        .text_color(p.text_muted)
                        .child("智能体历史记录"),
                );
                for (hi, entry) in matching_hist.into_iter().enumerate() {
                    total_items += 1;
                    let label = if entry.title.trim().is_empty() {
                        format!("{} · {}", agent_display_name(&entry.driver), entry.session_id)
                    } else {
                        entry.title.clone()
                    };
                    let drv_owned = entry.driver.clone();
                    let entry_click = entry.clone();
                    body_list = body_list.child(
                        div()
                            .id(("ntm-srch-hist", hi))
                            .flex()
                            .items_center()
                            .gap_2()
                            .px_2p5()
                            .py_1()
                            .rounded(px(5.0))
                            .cursor(CursorStyle::PointingHand)
                            .hover(move |s| s.bg(p.bg_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(move |app, _, window, cx| {
                                    app.new_tab_menu_open = false;
                                    app.resume_agent_history_entry(
                                        entry_click.clone(),
                                        false,
                                        window,
                                        cx,
                                    );
                                    cx.stop_propagation();
                                }),
                            )
                            .child(agent_brand_icon(&drv_owned, 14.0, p.text_secondary))
                            .child(
                                div()
                                    .flex_1()
                                    .min_w_0()
                                    .text_size(crate::theme::ui_px(12.0))
                                    .text_color(p.text_primary)
                                    .truncate()
                                    .child(label),
                            ),
                    );
                }
            }

            let work_dir = self.current_work_dir();
            let matching_files: Vec<String> =
                scan_file_tree_for_search(Path::new(&work_dir), &query, self.show_hidden_files)
                    .into_iter()
                    .filter(|e| !e.is_dir)
                    .map(|e| e.rel_path)
                    .take(6)
                    .collect();
            if !matching_files.is_empty() {
                body_list = body_list.child(
                    div()
                        .px_2p5()
                        .pt_1p5()
                        .pb_0p5()
                        .text_size(crate::theme::ui_px(10.5))
                        .text_color(p.text_muted)
                        .child("工作区文件"),
                );
                for (fi, rel_path) in matching_files.into_iter().enumerate() {
                    total_items += 1;
                    let wd = work_dir.clone();
                    let rp = rel_path.clone();
                    body_list = body_list.child(popover_menu_row_dyn(
                        ("ntm-srch-file", fi),
                        UiIcon::FileCode,
                        rel_path,
                        "",
                        p.text_primary,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.new_tab_menu_open = false;
                            app.open_file_tab(wd.clone(), rp.clone(), cx);
                            cx.stop_propagation();
                        }),
                    ));
                }
            }
        }

        if total_items == 0 {
            body_list = body_list.child(
                div()
                    .px_3()
                    .py_3()
                    .text_size(crate::theme::ui_px(12.0))
                    .text_color(p.text_muted)
                    .child(if q_lower.is_empty() {
                        "未检测到已启用的智能体 CLI，请点击下方配置"
                    } else {
                        "无匹配项"
                    }),
            );
        }

        // Row 4: Footer Agent Settings entry
        let footer = div()
            .p_1p5()
            .border_t_1()
            .border_color(p.border)
            .child(
                div()
                    .id("ntm-agent-settings")
                    .flex()
                    .items_center()
                    .gap_2p5()
                    .px_2p5()
                    .py_1p5()
                    .rounded(px(6.0))
                    .cursor(CursorStyle::PointingHand)
                    .hover(move |s| s.bg(p.bg_hover))
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(|app, _, _, cx| {
                            app.new_tab_menu_open = false;
                            app.open_settings(Some(SettingsCategory::Agents), cx);
                            cx.stop_propagation();
                        }),
                    )
                    .child(ui_icon(UiIcon::Settings, 14.5, p.text_muted))
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(12.5))
                            .text_color(p.text_secondary)
                            .child("智能体设置..."),
                    ),
            );

        div()
            .id("new-tab-dropdown-menu")
            .w(px(308.0))
            .rounded(px(10.0))
            .bg(p.bg_elevated)
            .border_1()
            .border_color(p.border_strong)
            .shadow_lg()
            .flex()
            .flex_col()
            .overflow_hidden()
            .occlude()
            .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
            .on_mouse_down_out(cx.listener(|app, _, window, cx| {
                if app.new_tab_menu_open {
                    app.new_tab_menu_open = false;
                    app.focus_active_center_pane(window, cx);
                    cx.notify();
                }
            }))
            .child(search_header)
            .child(toolbar_row)
            .child(body_list)
            .child(footer)
    }

    /// Anchored popover menu displayed when plain-clicking any hyperlink/file path inside a terminal.
    fn render_terminal_link_popover(
        &self,
        lp: TerminalLinkPopoverState,
        cx: &mut Context<Self>,
    ) -> impl IntoElement {
        let p = self.palette;
        let display_uri = lp.target.display_uri(&lp.work_dir);
        let copy_value = match &lp.target {
            TerminalLinkTarget::Url(u) => u.clone(),
            TerminalLinkTarget::File { .. } => display_uri.clone(),
        };

        let header = div()
            .flex()
            .items_start()
            .justify_between()
            .gap_2()
            .px_3()
            .py_2()
            .border_b_1()
            .border_color(p.border)
            .child(
                div()
                    .flex_1()
                    .min_w_0()
                    .font_family(SharedString::from("Menlo"))
                    .text_size(crate::theme::ui_px(11.5))
                    .line_height(px(16.0))
                    .text_color(p.text_secondary)
                    .child(truncate_two_line_uri(&display_uri, 74)),
            )
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1()
                    .flex_shrink_0()
                    .child({
                        let cv = copy_value.clone();
                        div()
                            .id("tlp-copy-btn")
                            .flex()
                            .items_center()
                            .justify_center()
                            .w(px(24.0))
                            .h(px(24.0))
                            .rounded(px(5.0))
                            .cursor(CursorStyle::PointingHand)
                            .tooltip(ui_tooltip("复制链接 / 路径", "", p))
                            .hover(move |s| s.bg(p.bg_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(move |app, _, _, cx| {
                                    cx.write_to_clipboard(ClipboardItem::new_string(cv.clone()));
                                    app.close_terminal_link_popover(cx);
                                    app.set_toast("已复制到剪贴板", false, cx);
                                    cx.stop_propagation();
                                }),
                            )
                            .child(ui_icon(UiIcon::Copy, 13.5, p.text_secondary))
                    })
                    .child(
                        div()
                            .id("tlp-settings-btn")
                            .flex()
                            .items_center()
                            .justify_center()
                            .w(px(24.0))
                            .h(px(24.0))
                            .rounded(px(5.0))
                            .cursor(CursorStyle::PointingHand)
                            .tooltip(ui_tooltip("终端设置", "", p))
                            .hover(move |s| s.bg(p.bg_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.terminal_link_popover = None;
                                    app.open_settings(Some(SettingsCategory::Terminal), cx);
                                    cx.stop_propagation();
                                }),
                            )
                            .child(ui_icon(UiIcon::Settings, 13.5, p.text_secondary)),
                    ),
            );

        let mut actions = div().flex().flex_col().gap_0p5().p_1p5();
        let src_tid = lp.source_term_tab_id;

        match &lp.target {
            TerminalLinkTarget::Url(url) => {
                let u_split = url.clone();
                let u_ext = url.clone();
                let u_tab = url.clone();
                let u_copy = url.clone();
                actions = actions
                    .child(link_popover_action_row(
                        "tlp-url-split",
                        None,
                        "打开链接",
                        &["⌘", "Click"],
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.terminal_link_popover = None;
                            app.open_web_from_terminal(src_tid, u_split.clone(), true, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(link_popover_action_row(
                        "tlp-url-default",
                        None,
                        "用默认应用打开",
                        &["⇧", "⌘", "Click"],
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.close_terminal_link_popover(cx);
                            open_external_url(&u_ext);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(link_popover_action_row(
                        "tlp-url-newtab",
                        None,
                        "在新标签页中打开",
                        &[],
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.terminal_link_popover = None;
                            app.open_web_from_terminal(src_tid, u_tab.clone(), false, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(link_popover_action_row(
                        "tlp-url-copy",
                        Some(UiIcon::Copy),
                        "复制链接地址",
                        &[],
                        p,
                        cx.listener(move |app, _, _, cx| {
                            cx.write_to_clipboard(ClipboardItem::new_string(u_copy.clone()));
                            app.close_terminal_link_popover(cx);
                            app.set_toast("已复制链接地址", false, cx);
                            cx.stop_propagation();
                        }),
                    ));
            }
            TerminalLinkTarget::File {
                raw_path, line, ..
            } => {
                let resolved = self.resolve_terminal_link_for_popover(&lp.work_dir, raw_path);
                let line_opt = *line;
                match resolved {
                    Some(ResolvedTerminalPath::File { root_dir, rel_path }) => {
                        let abs_path = Path::new(&root_dir)
                            .join(&rel_path)
                            .to_string_lossy()
                            .to_string();
                        let rd_split = root_dir.clone();
                        let rp_split = rel_path.clone();
                        let abs_default = abs_path.clone();
                        let rd_tab = root_dir.clone();
                        let rp_tab = rel_path.clone();
                        let abs_finder = abs_path;

                        actions = actions
                            .child(link_popover_action_row(
                                "tlp-file-split",
                                None,
                                "打开文件",
                                &["⌘", "Click"],
                                p,
                                cx.listener(move |app, _, _, cx| {
                                    app.terminal_link_popover = None;
                                    app.open_file_from_terminal(
                                        src_tid,
                                        rd_split.clone(),
                                        rp_split.clone(),
                                        line_opt,
                                        true,
                                        cx,
                                    );
                                    cx.stop_propagation();
                                }),
                            ))
                            .child(link_popover_action_row(
                                "tlp-file-default",
                                None,
                                "用默认应用打开",
                                &["⇧", "⌘", "Click"],
                                p,
                                cx.listener(move |app, _, _, cx| {
                                    app.close_terminal_link_popover(cx);
                                    app.open_with_default_app(&abs_default, cx);
                                    cx.stop_propagation();
                                }),
                            ))
                            .child(link_popover_action_row(
                                "tlp-file-newtab",
                                None,
                                "在新标签页中打开",
                                &[],
                                p,
                                cx.listener(move |app, _, _, cx| {
                                    app.terminal_link_popover = None;
                                    app.open_file_from_terminal(
                                        src_tid,
                                        rd_tab.clone(),
                                        rp_tab.clone(),
                                        line_opt,
                                        false,
                                        cx,
                                    );
                                    cx.stop_propagation();
                                }),
                            ))
                            .child(link_popover_action_row(
                                "tlp-file-finder",
                                Some(UiIcon::ExternalLink),
                                "在 Finder 中显示",
                                &[],
                                p,
                                cx.listener(move |app, _, _, cx| {
                                    app.close_terminal_link_popover(cx);
                                    app.reveal_in_finder(&abs_finder, cx);
                                    cx.stop_propagation();
                                }),
                            ));
                    }
                    Some(ResolvedTerminalPath::Directory(abs_dir)) => {
                        let dir_str = abs_dir.to_string_lossy().to_string();
                        let dir_exp = abs_dir.clone();
                        let dir_default = dir_str.clone();
                        let dir_shell = dir_str.clone();
                        let dir_finder = dir_str;

                        actions = actions
                            .child(link_popover_action_row(
                                "tlp-dir-explorer",
                                None,
                                "在文件树中定位",
                                &["⌘", "Click"],
                                p,
                                cx.listener(move |app, _, _, cx| {
                                    app.close_terminal_link_popover(cx);
                                    app.locate_directory_in_explorer(dir_exp.clone(), cx);
                                    cx.stop_propagation();
                                }),
                            ))
                            .child(link_popover_action_row(
                                "tlp-dir-default",
                                None,
                                "用默认应用打开",
                                &["⇧", "⌘", "Click"],
                                p,
                                cx.listener(move |app, _, _, cx| {
                                    app.close_terminal_link_popover(cx);
                                    app.open_with_default_app(&dir_default, cx);
                                    cx.stop_propagation();
                                }),
                            ))
                            .child(link_popover_action_row(
                                "tlp-dir-shell",
                                None,
                                "在新终端中打开目录",
                                &[],
                                p,
                                cx.listener(move |app, _, window, cx| {
                                    app.terminal_link_popover = None;
                                    app.open_shell_tab(Some(dir_shell.clone()), None, window, cx);
                                    cx.stop_propagation();
                                }),
                            ))
                            .child(link_popover_action_row(
                                "tlp-dir-finder",
                                Some(UiIcon::ExternalLink),
                                "在 Finder 中显示",
                                &[],
                                p,
                                cx.listener(move |app, _, _, cx| {
                                    app.close_terminal_link_popover(cx);
                                    app.reveal_in_finder(&dir_finder, cx);
                                    cx.stop_propagation();
                                }),
                            ));
                    }
                    None => {
                        let raw_copy = raw_path.clone();
                        actions = actions
                            .child(
                                div()
                                    .px_2p5()
                                    .py_1()
                                    .text_size(crate::theme::ui_px(11.5))
                                    .text_color(p.text_muted)
                                    .child("本地未找到该路径对应的文件或目录"),
                            )
                            .child(link_popover_action_row(
                                "tlp-missing-copy",
                                Some(UiIcon::Copy),
                                "复制原始路径",
                                &[],
                                p,
                                cx.listener(move |app, _, _, cx| {
                                    cx.write_to_clipboard(ClipboardItem::new_string(
                                        raw_copy.clone(),
                                    ));
                                    app.close_terminal_link_popover(cx);
                                    app.set_toast("已复制路径", false, cx);
                                    cx.stop_propagation();
                                }),
                            ));
                    }
                }
            }
        }

        div()
            .id("terminal-link-popover")
            .w(px(344.0))
            .rounded(px(10.0))
            .bg(p.bg_elevated)
            .border_1()
            .border_color(p.border_strong)
            .shadow_lg()
            .flex()
            .flex_col()
            .overflow_hidden()
            .occlude()
            .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
            .on_mouse_down_out(cx.listener(|app, _, window, cx| {
                if app.terminal_link_popover.take().is_some() {
                    app.focus_active_center_pane(window, cx);
                    cx.notify();
                }
            }))
            .child(header)
            .child(actions)
    }

    /// Global deferred right-click context menu shared by left sidebar (Member / Session / Project)
    /// and right inspector (File).
    fn render_global_context_menu(
        &self,
        kind: ContextMenuKind,
        cx: &mut Context<Self>,
    ) -> impl IntoElement {
        let p = self.palette;
        let mut menu = div()
            .id("global-context-menu")
            .min_w(px(214.0))
            .max_w(px(268.0))
            .p_1()
            .rounded(px(8.0))
            .bg(p.bg_elevated)
            .border_1()
            .border_color(p.border_strong)
            .shadow_lg()
            .occlude()
            .flex()
            .flex_col()
            .gap_0p5()
            .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
            .on_mouse_down_out(cx.listener(|app, _, _, cx| {
                if app.context_menu.is_some() {
                    app.close_context_menu(cx);
                }
            }));

        match kind {
            ContextMenuKind::Member {
                session_id,
                member_name,
            } => {
                let member_opt = self
                    .session_status
                    .as_ref()
                    .filter(|st| st.session.id == session_id)
                    .and_then(|st| st.members.iter().find(|m| m.name == member_name))
                    .or_else(|| {
                        self.cached_session_members
                            .get(&session_id)
                            .and_then(|ms| ms.iter().find(|m| m.name == member_name))
                    })
                    .cloned();
                let is_coord = member_opt
                    .as_ref()
                    .map(|m| m.is_coord())
                    .unwrap_or(member_name == "coord");
                let is_retired = member_opt.as_ref().map(|m| m.is_retired()).unwrap_or(false);
                let is_paused = member_opt.as_ref().map(|m| m.is_paused()).unwrap_or(false);
                let is_working = member_opt
                    .as_ref()
                    .map(|m| !m.is_coord() && m.state.eq_ignore_ascii_case("working"))
                    .unwrap_or(false);
                let is_running = self
                    .session_tabs
                    .get(&session_id)
                    .map(|set| {
                        set.tabs.iter().any(|t| match &t.kind {
                            TabKind::AgentCli {
                                member_name: m,
                                terminal: Some(tv),
                                ..
                            } if m == &member_name => tv.read(cx).session().is_alive(),
                            _ => false,
                        })
                    })
                    .unwrap_or(false);

                let work_dir = member_opt
                    .as_ref()
                    .map(|m| {
                        let root = self
                            .active_session()
                            .map(|s| s.repo_root.as_str())
                            .unwrap_or("");
                        m.effective_work_dir(root)
                    })
                    .unwrap_or_else(|| self.current_work_dir());

                menu = menu.child(
                    div()
                        .px_2()
                        .py_1()
                        .text_size(crate::theme::ui_px(11.0))
                        .font_weight(FontWeight::SEMIBOLD)
                        .text_color(p.text_muted)
                        .child(format!("@{member_name} 角色操作")),
                );

                if !is_retired {
                    let m_launch = member_name.clone();
                    menu = menu.child(popover_menu_row(
                        "ctx-m-pty",
                        if is_running { UiIcon::Stop } else { UiIcon::Play },
                        if is_running {
                            "停止原生终端"
                        } else {
                            "启动 / 聚焦原生终端"
                        },
                        "",
                        if is_running { p.danger } else { p.accent },
                        p,
                        cx.listener(move |app, _, window, cx| {
                            app.close_context_menu(cx);
                            app.launch_or_stop_agent_terminal(&m_launch, window, cx);
                            cx.stop_propagation();
                        }),
                    ));

                    if is_working && !is_running {
                        let m_takeover = member_name.clone();
                        menu = menu.child(popover_menu_row(
                            "ctx-m-takeover",
                            UiIcon::Zap,
                            "中断无头轮次并接管",
                            "",
                            p.warning,
                            p,
                            cx.listener(move |app, _, window, cx| {
                                app.close_context_menu(cx);
                                app.interrupt_and_launch_agent_terminal(&m_takeover, window, cx);
                                cx.stop_propagation();
                            }),
                        ));
                    }

                    let wd_shell = work_dir.clone();
                    menu = menu.child(popover_menu_row(
                        "ctx-m-shell",
                        UiIcon::Terminal,
                        "在工作树目录打开 Shell",
                        "",
                        p.text_primary,
                        p,
                        cx.listener(move |app, _, window, cx| {
                            app.close_context_menu(cx);
                            app.open_shell_tab(Some(wd_shell.clone()), None, window, cx);
                            cx.stop_propagation();
                        }),
                    ));

                    menu = menu.child(div().h(px(1.0)).my_0p5().bg(p.border));

                    let m_lock = member_name.clone();
                    menu = menu.child(popover_menu_row(
                        "ctx-m-lock",
                        UiIcon::Lock,
                        "移交代码写锁",
                        "",
                        p.text_primary,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.close_context_menu(cx);
                            app.transfer_lock_to(&m_lock, cx);
                            cx.stop_propagation();
                        }),
                    ));

                    if let Some(m_pause) = member_opt.clone() {
                        menu = menu.child(popover_menu_row(
                            "ctx-m-pause",
                            if is_paused { UiIcon::Play } else { UiIcon::Pause },
                            if is_paused {
                                "恢复自动唤醒"
                            } else {
                                "暂停自动唤醒"
                            },
                            "",
                            if is_paused { p.success } else { p.warning },
                            p,
                            cx.listener(move |app, _, _, cx| {
                                app.close_context_menu(cx);
                                app.toggle_member_pause(&m_pause, cx);
                                cx.stop_propagation();
                            }),
                        ));
                    }

                    let m_model_name = member_name.clone();
                    let cur_model = member_opt
                        .as_ref()
                        .map(|m| m.model.clone())
                        .unwrap_or_default();
                    menu = menu.child(popover_menu_row(
                        "ctx-m-model",
                        UiIcon::Cpu,
                        "切换模型…",
                        "",
                        p.text_primary,
                        p,
                        cx.listener(move |app, _, window, cx| {
                            app.close_context_menu(cx);
                            let pal = app.palette;
                            let cur = cur_model.clone();
                            let input = cx.new(|cx| {
                                TextField::new("输入模型名 (留空默认)", pal, cx)
                                    .with_initial_value(cur)
                            });
                            let fh = input.read(cx).focus_handle(cx);
                            window.focus(&fh, cx);
                            app.open_modal(
                                ModalState::SwitchModel {
                                    member_name: m_model_name.clone(),
                                    model_input: input,
                                },
                                cx,
                            );
                            cx.stop_propagation();
                        }),
                    ));

                    if !is_coord {
                        let m_rename = member_name.clone();
                        menu = menu.child(popover_menu_row(
                            "ctx-m-rename",
                            UiIcon::Edit,
                            "重命名角色…",
                            "",
                            p.text_primary,
                            p,
                            cx.listener(move |app, _, window, cx| {
                                app.close_context_menu(cx);
                                let pal = app.palette;
                                let old = m_rename.clone();
                                let input = cx.new(|cx| {
                                    TextField::new("输入新角色名", pal, cx)
                                        .with_initial_value(old.clone())
                                });
                                let fh = input.read(cx).focus_handle(cx);
                                window.focus(&fh, cx);
                                app.open_modal(
                                    ModalState::RenameWorker {
                                        old_name: old,
                                        new_name_input: input,
                                    },
                                    cx,
                                );
                                cx.stop_propagation();
                            }),
                        ));
                    }
                }

                let sid_copy = session_id.clone();
                let m_copy = member_name.clone();
                menu = menu.child(popover_menu_row(
                    "ctx-m-copy-sid",
                    UiIcon::Copy,
                    "复制会话 ID",
                    "",
                    p.text_secondary,
                    p,
                    cx.listener(move |app, _, _, cx| {
                        app.close_context_menu(cx);
                        app.copy_member_native_session_id(sid_copy.clone(), m_copy.clone(), cx);
                        cx.stop_propagation();
                    }),
                ));

                if !is_coord {
                    let m_remove = member_name.clone();
                    menu = menu
                        .child(div().h(px(1.0)).my_0p5().bg(p.border))
                        .child(popover_menu_row(
                            "ctx-m-remove",
                            UiIcon::Trash,
                            if is_retired {
                                "移除已退役记录…"
                            } else {
                                "退役并移除角色…"
                            },
                            "",
                            p.danger,
                            p,
                            cx.listener(move |app, _, _, cx| {
                                app.close_context_menu(cx);
                                let sid = app.active_session_id.clone();
                                app.open_confirm_remove_member_modal(
                                    sid,
                                    m_remove.clone(),
                                    is_retired,
                                    cx,
                                );
                                cx.stop_propagation();
                            }),
                        ));
                }
            }

            ContextMenuKind::Session {
                session_id,
                session_name,
            } => {
                let sid_shell = session_id.clone();
                let sid_add = session_id.clone();
                let sid_plan = session_id.clone();
                let sid_rename = session_id.clone();
                let sname_rename = session_name.clone();
                let sid_copy = session_id.clone();
                let sid_copy_native = session_id.clone();
                let solo_lead_member = self.resolve_solo_lead_member_name(&session_id);
                let sid_archive = session_id.clone();
                let sname_archive = session_name.clone();
                let sid_del = session_id.clone();
                let sname_del = session_name.clone();
                let home_dir = std::env::var("HOME")
                    .map(PathBuf::from)
                    .unwrap_or_else(|_| PathBuf::from("."));
                let installed_agents: Vec<_> = discover_all_agents(&self.prefs, &home_dir)
                    .into_iter()
                    .filter(|a| a.installed && a.enabled)
                    .take(8)
                    .collect();

                menu = menu.child(
                    div()
                        .px_2()
                        .py_1()
                        .text_size(crate::theme::ui_px(11.0))
                        .font_weight(FontWeight::SEMIBOLD)
                        .text_color(p.text_muted)
                        .truncate()
                        .child(format!("会话 · {session_name}")),
                );

                if !installed_agents.is_empty() {
                    menu = menu.child(
                        div()
                            .px_2()
                            .py_0p5()
                            .text_size(crate::theme::ui_px(10.0))
                            .text_color(p.text_muted)
                            .child("新建智能体会话"),
                    );
                    for (ai, agent) in installed_agents.into_iter().enumerate() {
                        let sid_agent = session_id.clone();
                        let drv = agent.id;
                        menu = menu.child(
                            div()
                                .id(("ctx-s-agent", ai))
                                .flex()
                                .items_center()
                                .justify_between()
                                .gap_2()
                                .px_2()
                                .py_1p5()
                                .rounded(px(5.0))
                                .cursor(CursorStyle::PointingHand)
                                .hover(move |s| s.bg(p.bg_hover))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(move |app, _, window, cx| {
                                        app.context_menu = None;
                                        app.open_standalone_agent_tab(
                                            Some(sid_agent.clone()),
                                            drv,
                                            window,
                                            cx,
                                        );
                                        cx.stop_propagation();
                                    }),
                                )
                                .child(
                                    div()
                                        .flex()
                                        .items_center()
                                        .gap_2()
                                        .min_w_0()
                                        .child(agent_brand_icon(agent.id, 14.0, p.text_primary))
                                        .child(
                                            div()
                                                .text_size(crate::theme::ui_px(12.0))
                                                .text_color(p.text_primary)
                                                .truncate()
                                                .child(format!("新建 {} 会话", agent.display_name)),
                                        ),
                                )
                                .child(ui_icon(UiIcon::Plus, 12.0, p.text_muted)),
                        );
                    }
                    menu = menu.child(div().h(px(1.0)).my_0p5().bg(p.border));
                }

                menu = menu
                    .child(popover_menu_row(
                        "ctx-s-shell",
                        UiIcon::Terminal,
                        "新建 Shell 终端",
                        "⌘T",
                        p.text_primary,
                        p,
                        cx.listener(move |app, _, window, cx| {
                            app.context_menu = None;
                            app.select_session(sid_shell.clone(), cx);
                            app.open_shell_tab(None, None, window, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(popover_menu_row(
                        "ctx-s-add-worker",
                        UiIcon::Plus,
                        "添加团队协作角色…",
                        "",
                        p.accent,
                        p,
                        cx.listener(move |app, _, window, cx| {
                            app.context_menu = None;
                            app.select_session(sid_add.clone(), cx);
                            app.open_add_worker_modal(window, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(popover_menu_row(
                        "ctx-s-plan",
                        UiIcon::ClipboardList,
                        "打开全局计划 (PLAN)",
                        "",
                        p.text_primary,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.close_context_menu(cx);
                            app.select_plan_node(sid_plan.clone(), cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(popover_menu_row(
                        "ctx-s-rename",
                        UiIcon::Edit,
                        "重命名会话…",
                        "",
                        p.text_primary,
                        p,
                        cx.listener(move |app, _, window, cx| {
                            app.close_context_menu(cx);
                            app.open_rename_session_modal(
                                sid_rename.clone(),
                                sname_rename.clone(),
                                window,
                                cx,
                            );
                            cx.stop_propagation();
                        }),
                    ))
                    .child(popover_menu_row(
                        "ctx-s-copy-id",
                        UiIcon::Copy,
                        "复制会话 ID",
                        "",
                        p.text_secondary,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.close_context_menu(cx);
                            app.copy_hive_session_id(&sid_copy, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .when_some(solo_lead_member, |this, lead_name| {
                        this.child(popover_menu_row(
                            "ctx-s-copy-native-id",
                            UiIcon::Copy,
                            "复制原生智能体会话 ID",
                            "",
                            p.text_secondary,
                            p,
                            cx.listener(move |app, _, _, cx| {
                                app.close_context_menu(cx);
                                app.copy_member_native_session_id(
                                    sid_copy_native.clone(),
                                    lead_name.clone(),
                                    cx,
                                );
                                cx.stop_propagation();
                            }),
                        ))
                    })
                    .child(popover_menu_row(
                        "ctx-s-archive",
                        UiIcon::Archive,
                        "归档会话并沉淀记忆…",
                        "",
                        p.text_primary,
                        p,
                        cx.listener(move |app, _, window, cx| {
                            app.close_context_menu(cx);
                            app.open_archive_session_modal(
                                sid_archive.clone(),
                                sname_archive.clone(),
                                window,
                                cx,
                            );
                            cx.stop_propagation();
                        }),
                    ))
                    .child(div().h(px(1.0)).my_0p5().bg(p.border))
                    .child(popover_menu_row(
                        "ctx-s-delete",
                        UiIcon::Trash,
                        "删除会话…",
                        "",
                        p.danger,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.close_context_menu(cx);
                            app.open_confirm_delete_session_modal(
                                sid_del.clone(),
                                sname_del.clone(),
                                cx,
                            );
                            cx.stop_propagation();
                        }),
                    ));
            }

            ContextMenuKind::MountedAgentTab {
                session_id,
                tab_id,
                saved_idx,
                title,
                work_dir,
            } => {
                let sid_focus = session_id.clone();
                let sid_copy = session_id.clone();
                let sid_close = session_id.clone();
                let wd_shell = work_dir.clone();
                menu = menu
                    .child(
                        div()
                            .px_2()
                            .py_1()
                            .text_size(crate::theme::ui_px(11.0))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(p.text_muted)
                            .truncate()
                            .child(format!("智能体会话 · {title}")),
                    )
                    .child(popover_menu_row(
                        "ctx-ma-focus",
                        UiIcon::Play,
                        "切换到该智能体会话",
                        "",
                        p.accent,
                        p,
                        cx.listener(move |app, _, window, cx| {
                            app.close_context_menu(cx);
                            app.focus_mounted_agent_tab(
                                sid_focus.clone(),
                                tab_id,
                                saved_idx,
                                window,
                                cx,
                            );
                            cx.stop_propagation();
                        }),
                    ))
                    .child(popover_menu_row(
                        "ctx-ma-shell",
                        UiIcon::Terminal,
                        "在此目录打开 Shell",
                        "",
                        p.text_primary,
                        p,
                        cx.listener(move |app, _, window, cx| {
                            app.close_context_menu(cx);
                            let dir = if wd_shell.trim().is_empty() {
                                None
                            } else {
                                Some(wd_shell.clone())
                            };
                            app.open_shell_tab(dir, None, window, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(popover_menu_row(
                        "ctx-ma-copy-sid",
                        UiIcon::Copy,
                        "复制会话 ID",
                        "",
                        p.text_secondary,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.close_context_menu(cx);
                            app.copy_mounted_agent_native_session_id(
                                sid_copy.clone(),
                                tab_id,
                                saved_idx,
                                cx,
                            );
                            cx.stop_propagation();
                        }),
                    ))
                    .child(div().h(px(1.0)).my_0p5().bg(p.border))
                    .child(popover_menu_row(
                        "ctx-ma-close",
                        UiIcon::Trash,
                        "移除智能体会话…",
                        "⌘W",
                        p.danger,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.close_context_menu(cx);
                            app.open_confirm_close_mounted_agent_modal(
                                sid_close.clone(),
                                tab_id,
                                saved_idx,
                                title.clone(),
                                cx,
                            );
                            cx.stop_propagation();
                        }),
                    ));
            }

            ContextMenuKind::ProjectGroup { group_id } => {
                let grp_name = self
                    .prefs
                    .project_groups
                    .iter()
                    .find(|g| g.id == group_id)
                    .map(|g| g.name.clone())
                    .unwrap_or_else(|| "项目组".to_string());
                let gid_new = group_id.clone();
                let gid_add = group_id.clone();
                let gid_ren = group_id.clone();
                let gid_del = group_id.clone();

                menu = menu
                    .child(
                        div()
                            .px_2()
                            .py_1()
                            .text_size(crate::theme::ui_px(11.0))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(p.text_muted)
                            .truncate()
                            .child(format!("项目组 · {grp_name}")),
                    )
                    .child(popover_menu_row(
                        "ctx-pg-new-proj",
                        UiIcon::Plus,
                        "新建项目",
                        "",
                        p.accent,
                        p,
                        cx.listener(move |app, _, window, cx| {
                            app.close_context_menu(cx);
                            app.open_create_project_modal_for_group(Some(gid_new.clone()), window, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(popover_menu_row(
                        "ctx-pg-add-folder",
                        UiIcon::FolderPlus,
                        "从文件夹添加项目目录",
                        "",
                        p.text_primary,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.close_context_menu(cx);
                            app.add_project_folder_dialog_with_group(Some(gid_add.clone()), cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(div().h(px(1.0)).my_0p5().bg(p.border))
                    .child(popover_menu_row(
                        "ctx-pg-rename",
                        UiIcon::Edit,
                        "重命名项目组",
                        "",
                        p.text_primary,
                        p,
                        cx.listener(move |app, _, window, cx| {
                            app.close_context_menu(cx);
                            app.open_rename_project_group_modal(gid_ren.clone(), window, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(div().h(px(1.0)).my_0p5().bg(p.border))
                    .child(popover_menu_row(
                        "ctx-pg-delete",
                        UiIcon::Trash,
                        "删除项目组",
                        "",
                        p.danger,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.close_context_menu(cx);
                            app.open_confirm_delete_project_group_modal(gid_del.clone(), cx);
                            cx.stop_propagation();
                        }),
                    ));
            }

            ContextMenuKind::Project { repo_root } => {
                let folder = self.project_display_name(&repo_root);
                let root_new = repo_root.clone();
                let root_atlas_build = repo_root.clone();
                let root_atlas_open = repo_root.clone();
                let root_shell = repo_root.clone();
                let root_rename = repo_root.clone();
                let root_hide = repo_root.clone();
                let root_rm = repo_root.clone();
                let is_hidden = self.prefs.hidden_projects.iter().any(|h| h == &repo_root);
                let groups = self.prefs.project_groups.clone();

                menu = menu
                    .child(
                        div()
                            .px_2()
                            .py_1()
                            .text_size(crate::theme::ui_px(11.0))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(p.text_muted)
                            .truncate()
                            .child(format!("项目 · {folder}")),
                    )
                    .child(popover_menu_row(
                        "ctx-p-new-sess",
                        UiIcon::Plus,
                        "新建会话",
                        "",
                        p.accent,
                        p,
                        cx.listener(move |app, _, window, cx| {
                            app.close_context_menu(cx);
                            app.open_new_session_modal(root_new.clone(), window, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(popover_menu_row(
                        "ctx-p-atlas-build",
                        UiIcon::RefreshCw,
                        "生成 / 刷新拓扑图谱与环境继承 (Atlas)",
                        "",
                        p.accent,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.close_context_menu(cx);
                            app.build_project_atlas(Some(root_atlas_build.clone()), true, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(popover_menu_row(
                        "ctx-p-atlas-open",
                        UiIcon::FileText,
                        "查看 / 编辑拓扑图谱 (ATLAS.md)",
                        "",
                        p.text_primary,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.close_context_menu(cx);
                            app.open_atlas_file_in_editor(Some(root_atlas_open.clone()), cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(popover_menu_row(
                        "ctx-p-shell",
                        UiIcon::Terminal,
                        "在此目录打开终端",
                        "",
                        p.text_primary,
                        p,
                        cx.listener(move |app, _, window, cx| {
                            app.close_context_menu(cx);
                            app.open_shell_tab(Some(root_shell.clone()), None, window, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(popover_menu_row(
                        "ctx-p-rename",
                        UiIcon::Edit,
                        "重命名项目",
                        "",
                        p.text_primary,
                        p,
                        cx.listener(move |app, _, window, cx| {
                            app.close_context_menu(cx);
                            app.open_rename_project_modal(root_rename.clone(), window, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child({
                        let root_finder = repo_root.clone();
                        popover_menu_row(
                            "ctx-p-finder",
                            UiIcon::ExternalLink,
                            "在 Finder 中显示",
                            "",
                            p.text_secondary,
                            p,
                            cx.listener(move |app, _, _, cx| {
                                app.close_context_menu(cx);
                                app.reveal_in_finder(&root_finder, cx);
                                cx.stop_propagation();
                            }),
                        )
                    })
                    .child({
                        let root_copy = repo_root.clone();
                        popover_menu_row(
                            "ctx-p-copy",
                            UiIcon::Copy,
                            "复制项目路径",
                            "",
                            p.text_secondary,
                            p,
                            cx.listener(move |app, _, _, cx| {
                                app.close_context_menu(cx);
                                cx.write_to_clipboard(ClipboardItem::new_string(
                                    root_copy.clone(),
                                ));
                                app.set_toast(format!("已复制项目路径: {root_copy}"), false, cx);
                                cx.stop_propagation();
                            }),
                        )
                    });

                if !groups.is_empty() {
                    menu = menu
                        .child(div().h(px(1.0)).my_0p5().bg(p.border))
                        .child(
                            div()
                                .px_2()
                                .py_0p5()
                                .text_size(crate::theme::ui_px(10.5))
                                .text_color(p.text_muted)
                                .child("移动到项目组"),
                        );
                    for (gi, grp) in groups.into_iter().enumerate() {
                        let in_grp = grp.projects.iter().any(|x| {
                            crate::agent_history::paths_refer_same_dir(x, &repo_root)
                        });
                        let r_assign = repo_root.clone();
                        let gid = grp.id.clone();
                        menu = menu.child(popover_menu_row_dyn(
                            ("ctx-p-grp", gi),
                            if in_grp {
                                UiIcon::Check
                            } else {
                                UiIcon::FolderTree
                            },
                            grp.name,
                            "",
                            if in_grp { p.accent } else { p.text_secondary },
                            p,
                            cx.listener(move |app, _, _, cx| {
                                app.close_context_menu(cx);
                                if in_grp {
                                    app.assign_project_to_group(&r_assign, None, cx);
                                } else {
                                    app.assign_project_to_group(&r_assign, Some(&gid), cx);
                                }
                                cx.stop_propagation();
                            }),
                        ));
                    }
                }

                menu = menu
                    .child(div().h(px(1.0)).my_0p5().bg(p.border))
                    .child(popover_menu_row(
                        "ctx-p-hide",
                        if is_hidden {
                            UiIcon::Eye
                        } else {
                            UiIcon::EyeOff
                        },
                        if is_hidden {
                            "取消隐藏项目"
                        } else {
                            "隐藏该项目"
                        },
                        "",
                        p.text_secondary,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.close_context_menu(cx);
                            app.toggle_hide_project(&root_hide, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(popover_menu_row(
                        "ctx-p-rm",
                        UiIcon::Trash,
                        "删除项目",
                        "",
                        p.danger,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.close_context_menu(cx);
                            app.open_confirm_delete_project_modal(root_rm.clone(), cx);
                            cx.stop_propagation();
                        }),
                    ));
            }

            ContextMenuKind::File {
                root_dir,
                rel_path,
                is_dir,
            } => {
                let abs_path = Path::new(&root_dir).join(&rel_path);
                let shell_dir = if is_dir {
                    abs_path.to_string_lossy().to_string()
                } else {
                    abs_path
                        .parent()
                        .map(|d| d.to_string_lossy().to_string())
                        .unwrap_or_else(|| root_dir.clone())
                };
                let abs_str = abs_path.to_string_lossy().to_string();
                let rel_copy = rel_path.clone();

                menu = menu.child(
                    div()
                        .px_2()
                        .py_1()
                        .text_size(crate::theme::ui_px(11.0))
                        .font_weight(FontWeight::SEMIBOLD)
                        .text_color(p.text_muted)
                        .truncate()
                        .child(rel_path.clone()),
                );

                if !is_dir {
                    let rd_open = root_dir.clone();
                    let rp_open = rel_path.clone();
                    menu = menu.child(popover_menu_row(
                        "ctx-f-open",
                        UiIcon::ExternalLink,
                        "在中列打开预览",
                        "",
                        p.accent,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.close_context_menu(cx);
                            app.open_file_tab(rd_open.clone(), rp_open.clone(), cx);
                            cx.stop_propagation();
                        }),
                    ));
                }

                let parent_rel = if is_dir {
                    rel_path.clone()
                } else {
                    Path::new(&rel_path)
                        .parent()
                        .map(|d| d.to_string_lossy().to_string())
                        .unwrap_or_default()
                };
                let rd_nf = root_dir.clone();
                let pr_nf = parent_rel.clone();
                let rd_nd = root_dir.clone();
                let pr_nd = parent_rel.clone();
                let rd_ren = root_dir.clone();
                let rp_ren = rel_path.clone();
                let abs_finder = abs_str.clone();
                let rd_trash = root_dir.clone();
                let rp_trash = rel_path.clone();

                menu = menu
                    .child(popover_menu_row(
                        "ctx-f-shell",
                        UiIcon::Terminal,
                        "在终端打开所在目录",
                        "",
                        p.text_primary,
                        p,
                        cx.listener(move |app, _, window, cx| {
                            app.close_context_menu(cx);
                            app.open_shell_tab(Some(shell_dir.clone()), None, window, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(popover_menu_row(
                        "ctx-f-new-file",
                        UiIcon::FileText,
                        "新建文件…",
                        "",
                        p.text_primary,
                        p,
                        cx.listener(move |app, _, window, cx| {
                            app.close_context_menu(cx);
                            let pal = app.palette;
                            let name_input = cx.new(|cx| TextField::new("输入文件名 (如 notes.md)", pal, cx));
                            let fh = name_input.read(cx).focus_handle(cx);
                            window.focus(&fh, cx);
                            app.open_modal(
                                ModalState::CreateFsEntry {
                                    root_dir: rd_nf.clone(),
                                    parent_rel: pr_nf.clone(),
                                    is_dir: false,
                                    name_input,
                                },
                                cx,
                            );
                            cx.stop_propagation();
                        }),
                    ))
                    .child(popover_menu_row(
                        "ctx-f-new-dir",
                        UiIcon::FolderPlus,
                        "新建文件夹…",
                        "",
                        p.text_primary,
                        p,
                        cx.listener(move |app, _, window, cx| {
                            app.close_context_menu(cx);
                            let pal = app.palette;
                            let name_input = cx.new(|cx| TextField::new("输入文件夹名", pal, cx));
                            let fh = name_input.read(cx).focus_handle(cx);
                            window.focus(&fh, cx);
                            app.open_modal(
                                ModalState::CreateFsEntry {
                                    root_dir: rd_nd.clone(),
                                    parent_rel: pr_nd.clone(),
                                    is_dir: true,
                                    name_input,
                                },
                                cx,
                            );
                            cx.stop_propagation();
                        }),
                    ))
                    .child(popover_menu_row(
                        "ctx-f-rename",
                        UiIcon::Edit,
                        "重命名…",
                        "",
                        p.text_primary,
                        p,
                        cx.listener(move |app, _, window, cx| {
                            app.close_context_menu(cx);
                            let pal = app.palette;
                            let cur_name = Path::new(&rp_ren)
                                .file_name()
                                .map(|s| s.to_string_lossy().to_string())
                                .unwrap_or_else(|| rp_ren.clone());
                            let name_input = cx.new(|cx| {
                                TextField::new("输入新名称", pal, cx).with_initial_value(cur_name)
                            });
                            let fh = name_input.read(cx).focus_handle(cx);
                            window.focus(&fh, cx);
                            app.open_modal(
                                ModalState::RenameFsEntry {
                                    root_dir: rd_ren.clone(),
                                    rel_path: rp_ren.clone(),
                                    name_input,
                                },
                                cx,
                            );
                            cx.stop_propagation();
                        }),
                    ))
                    .child(div().h(px(1.0)).my_0p5().bg(p.border))
                    .child(popover_menu_row(
                        "ctx-f-finder",
                        UiIcon::ExternalLink,
                        "在 Finder 中显示",
                        "",
                        p.text_secondary,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.close_context_menu(cx);
                            app.reveal_in_finder(&abs_finder, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(popover_menu_row(
                        "ctx-f-copy-rel",
                        UiIcon::Copy,
                        "复制相对路径",
                        "",
                        p.text_secondary,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.close_context_menu(cx);
                            cx.write_to_clipboard(ClipboardItem::new_string(rel_copy.clone()));
                            app.set_toast(format!("已复制相对路径: {rel_copy}"), false, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(popover_menu_row(
                        "ctx-f-copy-abs",
                        UiIcon::Copy,
                        "复制绝对路径",
                        "",
                        p.text_secondary,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.close_context_menu(cx);
                            cx.write_to_clipboard(ClipboardItem::new_string(abs_str.clone()));
                            app.set_toast(format!("已复制绝对路径: {abs_str}"), false, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(div().h(px(1.0)).my_0p5().bg(p.border))
                    .child(popover_menu_row(
                        "ctx-f-trash",
                        UiIcon::Trash,
                        "移至废纸篓…",
                        "",
                        p.danger,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.close_context_menu(cx);
                            app.open_confirm_trash_fs_entry_modal(
                                rd_trash.clone(),
                                rp_trash.clone(),
                                is_dir,
                                cx,
                            );
                            cx.stop_propagation();
                        }),
                    ));
            }

            ContextMenuKind::Tab { tab_index, tab_id } => {
                let is_pinned = self.pinned_tab_ids.contains(&tab_id);
                let key = self.active_tab_key();
                let copy_path_opt = self
                    .session_tabs
                    .get(&key)
                    .and_then(|s| s.tabs.get(tab_index))
                    .and_then(|t| match &t.kind {
                        TabKind::FilePreview {
                            root_dir, rel_path, ..
                        } => Some(Path::new(root_dir).join(rel_path).to_string_lossy().to_string()),
                        TabKind::Diff {
                            work_dir, rel_path, ..
                        } if !rel_path.starts_with("commit:") => {
                            Some(Path::new(work_dir).join(rel_path).to_string_lossy().to_string())
                        }
                        TabKind::Shell { work_dir, .. } => Some(work_dir.clone()),
                        _ => None,
                    });

                let copy_sid_target: Option<(String, Option<String>, Option<u64>, usize)> = self
                    .session_tabs
                    .get(&key)
                    .and_then(|s| s.tabs.get(tab_index))
                    .and_then(|t| match &t.kind {
                        TabKind::AgentCli { member_name, .. } => {
                            Some((key.clone(), Some(member_name.clone()), None, tab_index))
                        }
                        TabKind::Shell {
                            agent_driver: Some(_),
                            ..
                        } => Some((key.clone(), None, Some(t.id), tab_index)),
                        _ => None,
                    });

                menu = menu
                    .child(popover_menu_row(
                        "ctx-t-pin",
                        UiIcon::Pin,
                        if is_pinned {
                            "取消固定标签页"
                        } else {
                            "固定标签页"
                        },
                        "",
                        if is_pinned { p.accent } else { p.text_primary },
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.close_context_menu(cx);
                            app.toggle_pin_tab(tab_id, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(popover_menu_row(
                        "ctx-t-split",
                        UiIcon::SplitPane,
                        "在右侧分屏打开",
                        "⌘D",
                        p.text_primary,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.close_context_menu(cx);
                            app.open_tab_in_split(tab_index, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .when_some(copy_path_opt, |this, path_copy| {
                        this.child(popover_menu_row(
                            "ctx-t-copy-path",
                            UiIcon::Copy,
                            "复制关联路径",
                            "",
                            p.text_secondary,
                            p,
                            cx.listener(move |app, _, _, cx| {
                                app.close_context_menu(cx);
                                cx.write_to_clipboard(ClipboardItem::new_string(
                                    path_copy.clone(),
                                ));
                                app.set_toast(format!("已复制路径: {path_copy}"), false, cx);
                                cx.stop_propagation();
                            }),
                        ))
                    })
                    .when_some(copy_sid_target, |this, (sid, member_opt, tid_opt, idx)| {
                        this.child(popover_menu_row(
                            "ctx-t-copy-sid",
                            UiIcon::Copy,
                            "复制会话 ID",
                            "",
                            p.text_secondary,
                            p,
                            cx.listener(move |app, _, _, cx| {
                                app.close_context_menu(cx);
                                if let Some(member_name) = member_opt.clone() {
                                    app.copy_member_native_session_id(
                                        sid.clone(),
                                        member_name,
                                        cx,
                                    );
                                } else {
                                    app.copy_mounted_agent_native_session_id(
                                        sid.clone(),
                                        tid_opt,
                                        idx,
                                        cx,
                                    );
                                }
                                cx.stop_propagation();
                            }),
                        ))
                    })
                    .child(div().h(px(1.0)).my_0p5().bg(p.border))
                    .child(popover_menu_row(
                        "ctx-t-close-others",
                        UiIcon::X,
                        "关闭其他标签页",
                        "",
                        p.text_secondary,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.close_context_menu(cx);
                            app.close_other_tabs(tab_index, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(popover_menu_row(
                        "ctx-t-close-right",
                        UiIcon::X,
                        "关闭右侧标签页",
                        "",
                        p.text_secondary,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.close_context_menu(cx);
                            app.close_tabs_to_right(tab_index, cx);
                            cx.stop_propagation();
                        }),
                    ))
                    .child(popover_menu_row(
                        "ctx-t-close",
                        UiIcon::Trash,
                        "关闭当前标签页",
                        "⌘W",
                        p.danger,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.close_context_menu(cx);
                            app.force_close_tab_at(tab_index, cx);
                            cx.stop_propagation();
                        }),
                    ));
            }

            ContextMenuKind::PreviewSelection {
                surface,
                has_selection,
                full_text,
            } => {
                if has_selection {
                    menu = menu.child(popover_menu_row(
                        "ctx-prev-copy",
                        UiIcon::Copy,
                        "复制选中内容",
                        "⌘C",
                        p.text_primary,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.close_context_menu(cx);
                            app.copy_preview_selection(surface, true, cx);
                            cx.stop_propagation();
                        }),
                    ));
                }
                menu = menu.child(popover_menu_row(
                    "ctx-prev-sel-all",
                    UiIcon::FileText,
                    "全选当前文档",
                    "⌘A",
                    p.text_primary,
                    p,
                    cx.listener(move |app, _, _, cx| {
                        app.close_context_menu(cx);
                        app.select_all_preview(surface, cx);
                        cx.stop_propagation();
                    }),
                ));
                if let Some(raw_all) = full_text {
                    menu = menu.child(popover_menu_row(
                        "ctx-prev-copy-all",
                        UiIcon::Copy,
                        "复制全文源码",
                        "",
                        p.text_secondary,
                        p,
                        cx.listener(move |app, _, _, cx| {
                            app.close_context_menu(cx);
                            cx.write_to_clipboard(ClipboardItem::new_string(raw_all.clone()));
                            app.set_toast("已复制全文内容", false, cx);
                            cx.stop_propagation();
                        }),
                    ));
                }
            }
        }

        menu
    }
}

#[allow(clippy::too_many_arguments)]
fn titlebar_icon_btn(
    id: &'static str,
    icon: UiIcon,
    tooltip_title: &'static str,
    tooltip_shortcut: &'static str,
    active: bool,
    dot_badge: bool,
    p: crate::theme::ThemePalette,
    on_click: impl Fn(&gpui::MouseDownEvent, &mut Window, &mut gpui::App) + 'static,
) -> impl IntoElement {
    let icon_color = if active {
        p.text_primary
    } else {
        p.text_muted
    };
    div()
        .id(id)
        .relative()
        .flex()
        .items_center()
        .justify_center()
        .w(px(26.0))
        .h(px(24.0))
        .rounded(px(5.0))
        .cursor(CursorStyle::PointingHand)
        .tooltip(ui_tooltip(tooltip_title, tooltip_shortcut, p))
        .bg(if active {
            p.bg_shell_active
        } else {
            gpui::transparent_black()
        })
        .hover(move |s| s.bg(p.bg_shell_hover))
        .on_mouse_down(MouseButton::Left, on_click)
        .child(ui_icon(icon, 15.0, icon_color))
        .when(dot_badge, |this| {
            this.child(
                div()
                    .absolute()
                    .top(px(3.0))
                    .right(px(3.0))
                    .w(px(5.0))
                    .h(px(5.0))
                    .rounded_full()
                    .bg(p.warning),
            )
        })
}

fn popover_menu_row(
    id: &'static str,
    icon: UiIcon,
    label: &'static str,
    shortcut: &'static str,
    fg: gpui::Hsla,
    p: crate::theme::ThemePalette,
    on_click: impl Fn(&gpui::MouseDownEvent, &mut Window, &mut gpui::App) + 'static,
) -> impl IntoElement {
    popover_menu_row_dyn(id, icon, label.to_string(), shortcut, fg, p, on_click)
}

fn popover_menu_row_dyn(
    id: impl Into<gpui::ElementId>,
    icon: UiIcon,
    label: String,
    shortcut: &'static str,
    fg: gpui::Hsla,
    p: crate::theme::ThemePalette,
    on_click: impl Fn(&gpui::MouseDownEvent, &mut Window, &mut gpui::App) + 'static,
) -> impl IntoElement {
    div()
        .id(id)
        .flex()
        .items_center()
        .justify_between()
        .gap_2()
        .px_2()
        .py_1p5()
        .rounded(px(5.0))
        .cursor(CursorStyle::PointingHand)
        .hover(move |s| s.bg(p.bg_hover))
        .on_mouse_down(MouseButton::Left, on_click)
        .child(
            div()
                .flex()
                .items_center()
                .gap_2()
                .min_w_0()
                .child(ui_icon(icon, 14.0, p.text_muted))
                .child(
                    div()
                        .text_size(crate::theme::ui_px(12.0))
                        .text_color(fg)
                        .truncate()
                        .child(label),
                ),
        )
        .when(!shortcut.is_empty(), |this| {
            this.child(
                div()
                    .text_size(crate::theme::ui_px(10.5))
                    .text_color(p.text_muted)
                    .child(shortcut),
            )
        })
}

fn new_tab_toolbar_btn(
    id: &'static str,
    icon: UiIcon,
    tooltip_title: &'static str,
    tooltip_shortcut: &'static str,
    active: bool,
    p: crate::theme::ThemePalette,
    on_click: impl Fn(&gpui::MouseDownEvent, &mut Window, &mut gpui::App) + 'static,
) -> impl IntoElement {
    div()
        .id(id)
        .flex()
        .items_center()
        .justify_center()
        .w(px(28.0))
        .h(px(28.0))
        .rounded(px(6.0))
        .cursor(CursorStyle::PointingHand)
        .tooltip(ui_tooltip(tooltip_title, tooltip_shortcut, p))
        .bg(if active {
            p.bg_active
        } else {
            gpui::transparent_black()
        })
        .hover(move |s| s.bg(p.bg_hover))
        .on_mouse_down(MouseButton::Left, on_click)
        .child(ui_icon(
            icon,
            15.5,
            if active {
                p.text_primary
            } else {
                p.text_secondary
            },
        ))
}

fn link_popover_action_row(
    id: &'static str,
    leading_icon: Option<UiIcon>,
    label: &'static str,
    keycaps: &'static [&'static str],
    p: crate::theme::ThemePalette,
    on_click: impl Fn(&gpui::MouseDownEvent, &mut Window, &mut gpui::App) + 'static,
) -> impl IntoElement {
    let mut row = div()
        .id(id)
        .flex()
        .items_center()
        .justify_between()
        .gap_2()
        .px_2p5()
        .py_1p5()
        .rounded(px(6.0))
        .cursor(CursorStyle::PointingHand)
        .hover(move |s| s.bg(p.bg_hover))
        .on_mouse_down(MouseButton::Left, on_click)
        .child(
            div()
                .flex()
                .items_center()
                .gap_2()
                .min_w_0()
                .when_some(leading_icon, |this, ic| {
                    this.child(ui_icon(ic, 14.0, p.text_secondary))
                })
                .child(
                    div()
                        .text_size(crate::theme::ui_px(13.0))
                        .text_color(p.text_primary)
                        .truncate()
                        .child(label),
                ),
        );

    if !keycaps.is_empty() {
        let mut caps = div().flex().items_center().gap_1().flex_shrink_0();
        for &cap in keycaps {
            caps = caps.child(
                div()
                    .px_1p5()
                    .py(px(1.5))
                    .rounded(px(4.0))
                    .bg(p.bg_sidebar)
                    .border_1()
                    .border_color(p.border_strong)
                    .text_size(crate::theme::ui_px(10.5))
                    .font_weight(FontWeight::MEDIUM)
                    .text_color(p.text_secondary)
                    .child(cap),
            );
        }
        row = row.child(caps);
    }

    row
}

fn truncate_two_line_uri(uri: &str, max_chars: usize) -> String {
    let count = uri.chars().count();
    if count <= max_chars {
        return uri.to_string();
    }
    let prefix: String = uri.chars().take(max_chars.saturating_sub(3)).collect();
    format!("{prefix}...")
}
