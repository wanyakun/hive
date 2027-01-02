use std::collections::{HashMap, HashSet};
use std::path::Path;

use gpui::{
    Context, CursorStyle, Entity, Focusable, FontWeight, Global, Hsla, IntoElement, MouseButton,
    MouseDownEvent, Rgba, SharedString, Window, anchored, canvas, deferred, div, point,
    prelude::*, px,
};

use crate::icons::{UiIcon, agent_brand_icon, spinner_frame_icon, ui_icon, ui_tooltip};
use crate::models::{Member, NavRailMode, Session, partition_members_by_tier};
use crate::terminal::InteractiveTurnPhase;
use crate::text_input::{TextField, TextFieldEvent};
use crate::theme::{ThemePalette, hex};
use crate::workspace::{
    ActivityCategory, ContextMenuKind, DropEdge, ModalState, RepoProvisionStage,
    SidebarClickAction, SidebarDragState, SidebarReorderScope, SidebarRowHitbox, TabKind,
    WorkspaceApp, sidebar_item_id_matches,
};

#[derive(Default)]
struct SidebarLocalState {
    creating_group: bool,
    group_name_input: Option<Entity<TextField>>,
}

impl Global for SidebarLocalState {}

impl WorkspaceApp {
    /// High-density, noise-free left sidebar:
    /// - Responds to `nav_rail`: Workspace tree / Inbox / Quick Commands
    /// - Workspace mode: top full-width search bar, `项目` header with single `+` menu,
    ///   collapsible `ProjectGroup`s, monochrome 2-letter project badges,
    ///   Session & Member cards with 2px active indicator & relative age,
    ///   3-tier member grouping (Normal -> Collapsible Abnormal -> Bottom Collapsed Retired),
    ///   NO permanent bottom-left `@coord 操作` panel (all member actions via right-click / hover `···` / `⌘K`).
    pub fn render_left_sidebar(
        &mut self,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) -> impl IntoElement {
        let p = self.palette;

        let body: gpui::AnyElement = match self.nav_rail {
            NavRailMode::Inbox => self.render_inbox_sidebar(window, cx).into_any_element(),
            NavRailMode::QuickCommands => self.render_quick_commands_sidebar(cx).into_any_element(),
            NavRailMode::Workspace | NavRailMode::Settings => {
                self.render_workspace_tree_sidebar(window, cx).into_any_element()
            }
        };

        div()
            .flex()
            .flex_col()
            .flex_1()
            .min_w(px(crate::theme::MIN_LEFT_SIDEBAR_WIDTH))
            .h_full()
            .bg(p.bg_shell)
            .child(body)
    }

    fn render_workspace_tree_sidebar(
        &mut self,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) -> gpui::Div {
        self.sidebar_row_bounds.borrow_mut().clear();
        let p = self.palette;
        let active_drag_info: Option<(SidebarReorderScope, String, Option<(String, DropEdge)>)> =
            match &self.sidebar_drag {
                Some(SidebarDragState::ActiveDrag {
                    scope,
                    item_id,
                    drop_target,
                    ..
                }) => Some((scope.clone(), item_id.clone(), drop_target.clone())),
                _ => None,
            };
        let query = self.sidebar_search_input.read(cx).text().trim().to_lowercase();
        let all_groups = self.project_groups();
        let all_project_names: Vec<(String, String)> = all_groups
            .iter()
            .map(|(root, _)| (root.clone(), self.project_display_name(root)))
            .collect();
        let project_badges = resolve_project_badge_map(&all_project_names, p.is_dark);
        let hidden_set: HashSet<String> = self.prefs.hidden_projects.iter().cloned().collect();
        let hidden_count = hidden_set.len();
        let show_hidden = self.show_hidden_projects;
        let project_add_menu_open = self.project_add_menu_open;
        let now_ts = chrono::Utc::now().timestamp();

        let (creating_group, group_input_opt) = {
            let st = cx.default_global::<SidebarLocalState>();
            (st.creating_group, st.group_name_input.clone())
        };

        // Top full-width live filter bar (single outer border, borderless inner TextField)
        let search_focused = self.sidebar_search_input.read(cx).is_focused(window);
        let search_bar = div()
            .px_2()
            .pt_2()
            .pb_1p5()
            .child(
                div()
                    .flex()
                    .items_center()
                    .h(crate::theme::ui_search_h())
                    .min_h(crate::theme::ui_search_h())
                    .flex_shrink_0()
                    .gap_1p5()
                    .px_2p5()
                    .rounded(px(6.0))
                    .bg(p.bg_shell_input)
                    .border_1()
                    .border_color(if search_focused { p.accent } else { p.border })
                    .child(ui_icon(UiIcon::Search, 13.0, p.text_muted))
                    .child(div().flex_1().min_w_0().child(self.sidebar_search_input.clone()))
                    .when(!query.is_empty(), |this| {
                        this.child(
                            div()
                                .id("sb-search-clear")
                                .w(px(18.0))
                                .h(px(18.0))
                                .flex()
                                .items_center()
                                .justify_center()
                                .rounded(px(3.0))
                                .cursor(CursorStyle::PointingHand)
                                .tooltip(ui_tooltip("清除搜索", "", p))
                                .hover(move |s| s.bg(p.bg_shell_hover))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|app, _, _, cx| {
                                        app.sidebar_search_input.update(cx, |f, cx| f.clear(cx));
                                        cx.notify();
                                    }),
                                )
                                .child(ui_icon(UiIcon::X, 11.5, p.text_muted)),
                        )
                    }),
            );

        // `项目` header row with Android Studio-style hover toolbar (`+ | ⌖  ↕  ><`):
        // right-side action buttons reveal when hovering `项目` row (or while `+` dropdown is open)
        // and hide cleanly when the pointer leaves.
        let projects_header = div()
            .id("projects-header-row")
            .group("projects-header-row")
            .relative()
            .flex()
            .items_center()
            .justify_between()
            .w_full()
            .min_h(px(26.0))
            .px_2p5()
            .py_1()
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(11.0))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(p.text_muted)
                            .child("项目"),
                    )
                    .when(hidden_count > 0 && show_hidden, |this| {
                        this.child(
                            div()
                                .px_1()
                                .rounded(px(3.0))
                                .bg(p.bg_shell_input)
                                .text_size(crate::theme::ui_px(9.5))
                                .text_color(p.text_muted)
                                .child(format!("含隐藏 {hidden_count}")),
                        )
                    }),
            )
            .child(
                // IMPORTANT: Use `.flex().invisible().group_hover(..., |s| s.visible())` instead of
                // `.hidden().group_hover(..., |s| s.flex())` so GPUI always prepaints children cleanly.
                div()
                    .flex()
                    .items_center()
                    .gap_0p5()
                    .when(!project_add_menu_open, |this| {
                        this.invisible()
                            .group_hover("projects-header-row", |s| s.visible())
                    })
                    .child(
                        div()
                            .relative()
                            .child(
                                div()
                                    .id("btn-projects-plus")
                                    .flex()
                                    .items_center()
                                    .justify_center()
                                    .w(px(20.0))
                                    .h(px(20.0))
                                    .rounded(px(4.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .tooltip(ui_tooltip("添加项目或新建项目组", "⌘O", p))
                                    .bg(if project_add_menu_open {
                                        p.bg_shell_active
                                    } else {
                                        gpui::transparent_black()
                                    })
                                    .hover(move |s| s.bg(p.bg_shell_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| {
                                            app.project_add_menu_open = !app.project_add_menu_open;
                                            app.project_group_add_menu_id = None;
                                            app.new_tab_menu_open = false;
                                            app.context_menu = None;
                                            if app.project_add_menu_open {
                                                app.webview_host.borrow_mut().hide();
                                            }
                                            cx.notify();
                                            cx.stop_propagation();
                                        }),
                                    )
                                    .child(ui_icon(
                                        UiIcon::Plus,
                                        13.0,
                                        if project_add_menu_open {
                                            p.text_primary
                                        } else {
                                            p.text_muted
                                        },
                                    )),
                            )
                            .when(project_add_menu_open, |this| {
                                this.child(
                                    deferred(
                                        anchored()
                                            .snap_to_window()
                                            .offset(point(px(-140.0), px(22.0)))
                                            .child(
                                                self.render_project_add_dropdown(hidden_count, cx),
                                            ),
                                    )
                                    .with_priority(25),
                                )
                            }),
                    )
                    .child(div().w(px(1.0)).h(px(12.0)).mx_0p5().bg(p.border_strong))
                    .child(
                        div()
                            .id("btn-projects-locate")
                            .flex()
                            .items_center()
                            .justify_center()
                            .w(px(20.0))
                            .h(px(20.0))
                            .rounded(px(4.0))
                            .cursor(CursorStyle::PointingHand)
                            .tooltip(ui_tooltip("定位当前打开的智能体会话", "", p))
                            .hover(move |s| s.bg(p.bg_shell_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.locate_active_agent_in_sidebar(cx);
                                    cx.stop_propagation();
                                }),
                            )
                            .child(ui_icon(UiIcon::LocateTarget, 13.0, p.text_muted)),
                    )
                    .child(
                        div()
                            .id("btn-projects-expand-all")
                            .flex()
                            .items_center()
                            .justify_center()
                            .w(px(20.0))
                            .h(px(20.0))
                            .rounded(px(4.0))
                            .cursor(CursorStyle::PointingHand)
                            .tooltip(ui_tooltip("展开全部项目与内部层级", "", p))
                            .hover(move |s| s.bg(p.bg_shell_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.expand_all_sidebar_tree(cx);
                                    cx.stop_propagation();
                                }),
                            )
                            .child(ui_icon(UiIcon::ChevronsUpDown, 13.0, p.text_muted)),
                    )
                    .child(
                        div()
                            .id("btn-projects-collapse-all")
                            .flex()
                            .items_center()
                            .justify_center()
                            .w(px(20.0))
                            .h(px(20.0))
                            .rounded(px(4.0))
                            .cursor(CursorStyle::PointingHand)
                            .tooltip(ui_tooltip("折叠全部项目与内部层级", "", p))
                            .hover(move |s| s.bg(p.bg_shell_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.collapse_all_sidebar_tree(cx);
                                    cx.stop_propagation();
                                }),
                            )
                            .child(ui_icon(UiIcon::ChevronsDownUp, 13.0, p.text_muted)),
                    ),
            );

        // Optional inline "Create Project Group" box
        let new_group_inline = if creating_group {
            let input_ent = group_input_opt.unwrap_or_else(|| {
                let pal = self.palette;
                let inp = cx.new(|cx| TextField::new("项目组名称", pal, cx));
                let fh = inp.read(cx).focus_handle(cx);
                window.focus(&fh, cx);
                cx.subscribe(&inp, |this, entity, ev: &TextFieldEvent, cx| match ev {
                    TextFieldEvent::Submit(text) => {
                        let name = text.trim().to_string();
                        if !name.is_empty() {
                            this.create_project_group(name, Vec::new(), cx);
                        }
                        entity.update(cx, |f, cx| f.clear(cx));
                        let st = cx.default_global::<SidebarLocalState>();
                        st.creating_group = false;
                        cx.notify();
                    }
                    TextFieldEvent::Escape => {
                        let st = cx.default_global::<SidebarLocalState>();
                        st.creating_group = false;
                        cx.notify();
                    }
                    _ => {}
                })
                .detach();
                let st = cx.default_global::<SidebarLocalState>();
                st.group_name_input = Some(inp.clone());
                inp
            });
            let inp_submit = input_ent.clone();
            Some(
                div()
                    .mx_2()
                    .mb_1p5()
                    .p_1p5()
                    .rounded(px(6.0))
                    .bg(p.bg_shell_input)
                    .border_1()
                    .border_color(p.border_strong)
                    .flex()
                    .items_center()
                    .gap_1()
                    .child(div().flex_1().min_w_0().child(input_ent))
                    .child(
                        div()
                            .id("btn-confirm-new-group")
                            .px_2()
                            .py_1()
                            .rounded(px(5.0))
                            .bg(p.accent)
                            .text_color(p.bg_canvas)
                            .text_size(crate::theme::ui_px(10.5))
                            .cursor(CursorStyle::PointingHand)
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(move |app, _, _, cx| {
                                    let name = inp_submit.read(cx).text().trim().to_string();
                                    if !name.is_empty() {
                                        app.create_project_group(name, Vec::new(), cx);
                                    }
                                    inp_submit.update(cx, |f, cx| f.clear(cx));
                                    cx.default_global::<SidebarLocalState>().creating_group = false;
                                    cx.notify();
                                }),
                            )
                            .child("建组"),
                    )
                    .child(
                        div()
                            .id("btn-cancel-new-group")
                            .px_1()
                            .py_1()
                            .rounded(px(4.0))
                            .text_size(crate::theme::ui_px(11.0))
                            .text_color(p.text_muted)
                            .cursor(CursorStyle::PointingHand)
                            .hover(move |s| s.bg(p.bg_shell_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|_, _, _, cx| {
                                    cx.default_global::<SidebarLocalState>().creating_group = false;
                                    cx.notify();
                                }),
                            )
                            .child("×"),
                    ),
            )
        } else {
            None
        };

        // Filter visible projects and organize into custom ProjectGroups + ungrouped
        let visible_projects: Vec<(String, Vec<Session>)> = all_groups
            .into_iter()
            .filter(|(root, _)| show_hidden || !hidden_set.contains(root))
            .filter(|(root, sessions)| self.project_matches_filter(root, sessions, &query))
            .collect();

        let mut tree_rows: Vec<gpui::AnyElement> = Vec::new();
        let mut best_locate: Option<(u8, usize)> = None;
        let mut push_row = |priority: u8, el: gpui::AnyElement| {
            let ix = tree_rows.len();
            if priority > 0 && best_locate.is_none_or(|(best_p, _)| priority > best_p) {
                best_locate = Some((priority, ix));
            }
            tree_rows.push(el);
        };

        if visible_projects.is_empty() && self.prefs.project_groups.is_empty() {
            push_row(
                0,
                div()
                    .mx_1()
                    .p_3()
                    .rounded(px(8.0))
                    .bg(p.bg_shell_input)
                    .border_1()
                    .border_color(p.border)
                    .text_size(crate::theme::ui_px(11.5))
                    .text_color(p.text_muted)
                    .child(if query.is_empty() {
                        "尚未添加项目。\n点击上方「+」新建项目或添加项目目录。"
                    } else {
                        "无匹配的项目、会话或成员。"
                    })
                    .into_any_element(),
            );
        }

        let mut grouped_roots: HashSet<String> = HashSet::new();
        let custom_groups = self.prefs.project_groups.clone();
        let mut proj_seq: usize = 0;

        // 1. Render custom collapsible ProjectGroups (e.g. `jdp项目组`)
        for (g_idx, grp) in custom_groups.into_iter().enumerate() {
            let grp_matches_name = !query.is_empty() && grp.name.to_lowercase().contains(&query);
            let mut members_in_group: Vec<(String, Vec<Session>)> = Vec::new();
            for p_root in &grp.projects {
                if let Some((root, sessions)) = visible_projects
                    .iter()
                    .find(|(r, _)| crate::agent_history::paths_refer_same_dir(r, p_root))
                {
                    if grouped_roots.insert(root.clone()) {
                        members_in_group.push((root.clone(), sessions.clone()));
                    }
                }
            }
            if !query.is_empty() && members_in_group.is_empty() && !grp_matches_name {
                continue;
            }

            let row_group_name = SharedString::from(format!("pgroup-row-{g_idx}"));
            let group_add_open =
                self.project_group_add_menu_id.as_deref() == Some(grp.id.as_str());
            let gid_toggle = grp.id.clone();
            let gid_drag = grp.id.clone();
            let gname_drag = grp.name.clone();
            let gid_add_btn = grp.id.clone();
            let gid_ctx_r = grp.id.clone();
            let gid_ctx_btn = grp.id.clone();
            let is_collapsed = grp.collapsed && query.is_empty();
            let count = members_in_group.len();
            let (is_drag_source, drop_edge) = active_drag_info
                .as_ref()
                .filter(|(s, _, _)| *s == SidebarReorderScope::ProjectGroups)
                .map(|(_, dragged_id, target)| {
                    let src = dragged_id == &grp.id;
                    let edge = target
                        .as_ref()
                        .filter(|(tid, _)| tid == &grp.id)
                        .map(|(_, e)| *e);
                    (src, edge)
                })
                .unwrap_or((false, None));
            let bounds_rc_grp = self.sidebar_row_bounds.clone();
            let probe_gid = grp.id.clone();

            push_row(
                0,
                div()
                    .id(("pgroup-row", g_idx))
                    .group(row_group_name.clone())
                    .relative()
                    .flex()
                    .items_center()
                    .justify_between()
                    .gap_0p5()
                    .px_1p5()
                    .py_1()
                    .mt_0p5()
                    .rounded(px(6.0))
                    .when(is_drag_source, |d| d.opacity(0.45))
                    .hover(move |s| s.bg(p.bg_shell_hover))
                    .on_mouse_down(
                        MouseButton::Right,
                        cx.listener(move |app, ev: &MouseDownEvent, _, cx| {
                            app.open_context_menu(
                                ContextMenuKind::ProjectGroup {
                                    group_id: gid_ctx_r.clone(),
                                },
                                f32::from(ev.position.x),
                                f32::from(ev.position.y),
                                cx,
                            );
                            cx.stop_propagation();
                        }),
                    )
                    .child(
                        div()
                            .absolute()
                            .inset_0()
                            .child(
                                canvas(
                                    move |bounds, _window, _cx| {
                                        bounds_rc_grp.borrow_mut().push(SidebarRowHitbox {
                                            scope: SidebarReorderScope::ProjectGroups,
                                            item_id: probe_gid.clone(),
                                            bounds,
                                        });
                                    },
                                    |_, _, _, _| (),
                                )
                                .size_full(),
                            ),
                    )
                    .when_some(drop_edge, |this, edge| {
                        this.child(
                            div()
                                .absolute()
                                .left(px(6.0))
                                .right(px(6.0))
                                .h(px(2.0))
                                .rounded(px(1.0))
                                .bg(p.accent)
                                .when(edge == DropEdge::Before, |d| d.top_0())
                                .when(edge == DropEdge::After, |d| d.bottom_0()),
                        )
                    })
                    .child(
                        div()
                            .id(("pgroup-hdr", g_idx))
                            .flex()
                            .items_center()
                            .gap_1p5()
                            .flex_1()
                            .min_w_0()
                            .cursor(CursorStyle::PointingHand)
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(move |app, ev: &MouseDownEvent, _, cx| {
                                    app.begin_sidebar_long_press(
                                        SidebarReorderScope::ProjectGroups,
                                        gid_drag.clone(),
                                        gname_drag.clone(),
                                        ev.position,
                                        SidebarClickAction::ToggleProjectGroup {
                                            group_id: gid_toggle.clone(),
                                        },
                                        cx,
                                    );
                                }),
                            )
                            .child(ui_icon(
                                if is_collapsed {
                                    UiIcon::ChevronRight
                                } else {
                                    UiIcon::ChevronDown
                                },
                                12.0,
                                p.text_muted,
                            ))
                            .child(ui_icon(UiIcon::Folders, 13.5, p.text_muted))
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(12.5))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .text_color(p.text_primary)
                                    .truncate()
                                    .child(grp.name.clone()),
                            )
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(10.0))
                                    .text_color(p.text_muted)
                                    .child(format!("{count}")),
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
                                    .relative()
                                    .when(!group_add_open, |this| {
                                        this.invisible()
                                            .group_hover(row_group_name.clone(), |s| s.visible())
                                    })
                                    .child(
                                        div()
                                            .id(("pgroup-add", g_idx))
                                            .w(px(18.0))
                                            .h(px(18.0))
                                            .flex()
                                            .items_center()
                                            .justify_center()
                                            .rounded(px(4.0))
                                            .cursor(CursorStyle::PointingHand)
                                            .tooltip(ui_tooltip("在此项目组下添加项目", "", p))
                                            .bg(if group_add_open {
                                                p.bg_shell_active
                                            } else {
                                                gpui::transparent_black()
                                            })
                                            .hover(move |s| s.bg(p.bg_shell_active))
                                            .on_mouse_down(
                                                MouseButton::Left,
                                                cx.listener(move |app, _, _, cx| {
                                                    if app.project_group_add_menu_id.as_deref()
                                                        == Some(gid_add_btn.as_str())
                                                    {
                                                        app.project_group_add_menu_id = None;
                                                    } else {
                                                        app.project_group_add_menu_id =
                                                            Some(gid_add_btn.clone());
                                                        app.webview_host.borrow_mut().hide();
                                                    }
                                                    app.project_add_menu_open = false;
                                                    app.new_tab_menu_open = false;
                                                    app.context_menu = None;
                                                    cx.notify();
                                                    cx.stop_propagation();
                                                }),
                                            )
                                            .child(ui_icon(
                                                UiIcon::Plus,
                                                12.5,
                                                if group_add_open {
                                                    p.text_primary
                                                } else {
                                                    p.text_muted
                                                },
                                            )),
                                    )
                                    .when(group_add_open, |this| {
                                        this.child(
                                            deferred(
                                                anchored()
                                                    .snap_to_window()
                                                    .offset(point(px(-148.0), px(22.0)))
                                                    .child(self.render_project_group_add_dropdown(
                                                        grp.id.clone(),
                                                        grp.name.clone(),
                                                        cx,
                                                    )),
                                            )
                                            .with_priority(25),
                                        )
                                    }),
                            )
                            .child(
                                div()
                                    .id(("pgroup-more", g_idx))
                                    .w(px(18.0))
                                    .h(px(18.0))
                                    .flex()
                                    .items_center()
                                    .justify_center()
                                    .rounded(px(4.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .tooltip(ui_tooltip("项目组操作菜单", "", p))
                                    .hover(move |s| s.bg(p.bg_shell_active))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, ev: &MouseDownEvent, _, cx| {
                                            app.open_context_menu(
                                                ContextMenuKind::ProjectGroup {
                                                    group_id: gid_ctx_btn.clone(),
                                                },
                                                f32::from(ev.position.x),
                                                f32::from(ev.position.y),
                                                cx,
                                            );
                                            cx.stop_propagation();
                                        }),
                                    )
                                    .child(ui_icon(UiIcon::MoreHorizontal, 12.5, p.text_muted)),
                            ),
                    )
                    .into_any_element(),
            );

            if !is_collapsed {
                if members_in_group.is_empty() {
                    push_row(
                        0,
                        div()
                            .ml_5()
                            .px_2()
                            .py_0p5()
                            .text_size(crate::theme::ui_px(10.5))
                            .text_color(p.text_muted)
                            .child("点击组右侧「+」新增项目，或右键已有项目归入此组")
                            .into_any_element(),
                    );
                } else {
                    for (root_path, proj_sessions) in members_in_group {
                        let idx = proj_seq;
                        proj_seq += 1;
                        let is_hidden_item = hidden_set.contains(&root_path);
                        for (prio, el) in self.render_project_block_rows(
                            idx,
                            root_path,
                            proj_sessions,
                            true,
                            is_hidden_item,
                            &project_badges,
                            &query,
                            now_ts,
                            SidebarReorderScope::ProjectsInGroup {
                                group_id: grp.id.clone(),
                            },
                            cx,
                        ) {
                            push_row(prio, el);
                        }
                    }
                }
            }
        }

        // 2. Render ungrouped projects directly at top level (no default pseudo "Home" group)
        let ungrouped: Vec<(String, Vec<Session>)> = visible_projects
            .into_iter()
            .filter(|(root_path, _)| !grouped_roots.contains(root_path))
            .collect();
        for (root_path, proj_sessions) in ungrouped {
            let idx = proj_seq;
            proj_seq += 1;
            let is_hidden_item = hidden_set.contains(&root_path);
            for (prio, el) in self.render_project_block_rows(
                idx,
                root_path,
                proj_sessions,
                false,
                is_hidden_item,
                &project_badges,
                &query,
                now_ts,
                SidebarReorderScope::UngroupedProjects,
                cx,
            ) {
                push_row(prio, el);
            }
        }

        if self.pending_locate_sidebar_target {
            self.pending_locate_sidebar_target = false;
            if let Some((_, target_ix)) = best_locate {
                self.left_tree_scroll_handle.scroll_to_item(target_ix);
            }
        }

        let tree_list = div()
            .id("left-tree-scroll")
            .track_scroll(&self.left_tree_scroll_handle)
            .flex()
            .flex_col()
            .flex_1()
            .min_h_0()
            .overflow_y_scroll()
            .px_1p5()
            .pb_3()
            .gap_0p5()
            .children(tree_rows);

        div()
            .flex()
            .flex_col()
            .size_full()
            .child(search_bar)
            .child(projects_header)
            .when_some(new_group_inline, |this, box_el| this.child(box_el))
            .child(tree_list)
    }

    #[allow(clippy::too_many_arguments)]
    fn render_project_block_rows(
        &self,
        proj_idx: usize,
        root_path: String,
        proj_sessions: Vec<Session>,
        indented: bool,
        is_hidden_item: bool,
        project_badges: &HashMap<String, (String, Hsla, Hsla, Hsla)>,
        query: &str,
        now_ts: i64,
        project_scope: SidebarReorderScope,
        cx: &mut Context<Self>,
    ) -> Vec<(u8, gpui::AnyElement)> {
        let p = self.palette;
        let active_drag_info: Option<(SidebarReorderScope, String, Option<(String, DropEdge)>)> =
            match &self.sidebar_drag {
                Some(SidebarDragState::ActiveDrag {
                    scope,
                    item_id,
                    drop_target,
                    ..
                }) => Some((scope.clone(), item_id.clone(), drop_target.clone())),
                _ => None,
            };
        let folder_name = self.project_display_name(&root_path);
        let is_selected_project =
            crate::agent_history::paths_refer_same_dir(&self.selected_project_root, &root_path);
        let is_project_focused = is_selected_project && self.left_focus_is_project;
        let is_collapsed = self.is_project_collapsed(&root_path) && query.is_empty();
        let creating_opt = self.creating_project_for_root(&root_path).cloned();
        let is_linked_wt = creating_opt.is_some()
            || Path::new(&root_path)
                .join(".git")
                .symlink_metadata()
                .map(|m| !m.is_dir())
                .unwrap_or(false);
        let (badge_letters, badge_bg, badge_fg, badge_border) = project_badges
            .get(&root_path)
            .cloned()
            .unwrap_or_else(|| {
                let letters = project_badge_letters(&folder_name);
                let (bg, fg, border) =
                    project_badge_style_for_slot(fnv1a_slot(&root_path), p.is_dark);
                (letters, bg, fg, border)
            });

        let active_sid = self.active_session_id.clone();
        let active_member = self.active_member_name.clone();
        let plan_focused = self.plan_focused;
        let status_opt = self.session_status.clone();

        let root_for_chevron = root_path.clone();
        let root_for_toggle = root_path.clone();
        let root_for_drag = root_path.clone();
        let label_for_proj_drag = folder_name.clone();
        let scope_for_proj_drag = project_scope.clone();
        let scope_for_proj_probe = project_scope.clone();
        let root_for_proj_probe = root_path.clone();
        let bounds_rc_proj = self.sidebar_row_bounds.clone();
        let root_for_ctx_r = root_path.clone();
        let root_for_ctx_btn = root_path.clone();

        let (proj_is_drag_source, proj_drop_edge) = active_drag_info
            .as_ref()
            .filter(|(s, _, _)| *s == project_scope)
            .map(|(s, dragged_id, target)| {
                let src = sidebar_item_id_matches(s, dragged_id, &root_path);
                let edge = target
                    .as_ref()
                    .filter(|(tid, _)| sidebar_item_id_matches(s, tid, &root_path))
                    .map(|(_, e)| *e);
                (src, edge)
            })
            .unwrap_or((false, None));

        let mut rows: Vec<(u8, gpui::AnyElement)> = Vec::new();
        let wrap_row = |el: gpui::AnyElement| -> gpui::AnyElement {
            if !indented && !is_hidden_item {
                el
            } else {
                div()
                    .w_full()
                    .when(indented, |d| d.pl_2p5())
                    .when(is_hidden_item, |d| d.opacity(0.55))
                    .child(el)
                    .into_any_element()
            }
        };

        // L1 Project Row (monochrome 2-letter badge + name + unified `···` menu + right-click menu)
        rows.push((
            if is_selected_project { 1 } else { 0 },
            wrap_row(
                div()
                    .id(("proj-row", proj_idx))
                    .relative()
                    .mt_0p5()
                    .flex()
                    .items_center()
                    .justify_between()
                    .gap_1()
                    .px_1p5()
                    .py_1()
                    .rounded(px(6.0))
                    .when(proj_is_drag_source, |d| d.opacity(0.45))
                    .bg(if is_project_focused {
                        p.bg_shell_active
                    } else if is_selected_project {
                        p.bg_shell_input
                    } else {
                        gpui::transparent_black()
                    })
                    .hover(move |s| s.bg(p.bg_shell_hover))
                    .on_mouse_down(
                        MouseButton::Right,
                        cx.listener(move |app, ev: &MouseDownEvent, _, cx| {
                            app.open_context_menu(
                                ContextMenuKind::Project {
                                    repo_root: root_for_ctx_r.clone(),
                                },
                                f32::from(ev.position.x),
                                f32::from(ev.position.y),
                                cx,
                            );
                            cx.stop_propagation();
                        }),
                    )
                    .child(
                        div()
                            .absolute()
                            .inset_0()
                            .child(
                                canvas(
                                    move |bounds, _window, _cx| {
                                        bounds_rc_proj.borrow_mut().push(SidebarRowHitbox {
                                            scope: scope_for_proj_probe.clone(),
                                            item_id: root_for_proj_probe.clone(),
                                            bounds,
                                        });
                                    },
                                    |_, _, _, _| (),
                                )
                                .size_full(),
                            ),
                    )
                    .when_some(proj_drop_edge, |this, edge| {
                        this.child(
                            div()
                                .absolute()
                                .left(px(6.0))
                                .right(px(6.0))
                                .h(px(2.0))
                                .rounded(px(1.0))
                                .bg(p.accent)
                                .when(edge == DropEdge::Before, |d| d.top_0())
                                .when(edge == DropEdge::After, |d| d.bottom_0()),
                        )
                    })
                    .child(
                        div()
                            .id(("proj-chevron", proj_idx))
                            .flex()
                            .items_center()
                            .justify_center()
                            .w(px(16.0))
                            .h(px(18.0))
                            .rounded(px(4.0))
                            .flex_shrink_0()
                            .cursor(CursorStyle::PointingHand)
                            .tooltip(ui_tooltip(
                                if is_collapsed { "展开项目" } else { "折叠项目" },
                                "",
                                p,
                            ))
                            .hover(move |s| s.bg(p.bg_shell_active))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(move |app, _, _, cx| {
                                    app.toggle_project_collapsed(&root_for_chevron, cx);
                                    cx.stop_propagation();
                                }),
                            )
                            .child(ui_icon(
                                if is_collapsed {
                                    UiIcon::ChevronRight
                                } else {
                                    UiIcon::ChevronDown
                                },
                                11.0,
                                p.text_muted,
                            )),
                    )
                    .child(
                        div()
                            .id(("proj-toggle", proj_idx))
                            .flex()
                            .items_center()
                            .gap_1p5()
                            .flex_1()
                            .min_w_0()
                            .cursor(CursorStyle::PointingHand)
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(move |app, ev: &MouseDownEvent, _, cx| {
                                    app.begin_sidebar_long_press(
                                        scope_for_proj_drag.clone(),
                                        root_for_drag.clone(),
                                        label_for_proj_drag.clone(),
                                        ev.position,
                                        SidebarClickAction::SelectProject {
                                            repo_root: root_for_toggle.clone(),
                                        },
                                        cx,
                                    );
                                }),
                            )
                            // Orca-style colorful 2-letter rounded monogram badge (WCAG >= 6.0:1 contrast)
                            .child(
                                div()
                                    .flex()
                                    .items_center()
                                    .justify_center()
                                    .w(px(20.0))
                                    .h(px(20.0))
                                    .rounded(px(5.0))
                                    .flex_shrink_0()
                                    .bg(badge_bg)
                                    .border_1()
                                    .border_color(badge_border)
                                    .text_color(badge_fg)
                                    .text_size(crate::theme::ui_px(9.5))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .child(badge_letters),
                            )
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(12.5))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .text_color(p.text_primary)
                                    .truncate()
                                    .child(folder_name),
                            )
                            .when(is_linked_wt, |this| {
                                this.child(
                                    div()
                                        .px_1()
                                        .rounded(px(3.0))
                                        .bg(p.accent_bg)
                                        .text_color(p.accent)
                                        .text_size(crate::theme::ui_px(9.0))
                                        .flex_shrink_0()
                                        .child("WT"),
                                )
                            })
                            .when_some(creating_opt.as_ref(), |this, cp| {
                                let done_cnt = cp
                                    .items
                                    .iter()
                                    .filter(|i| matches!(i.stage, RepoProvisionStage::Done))
                                    .count();
                                let has_err = cp.error.is_some();
                                this.child(
                                    div()
                                        .px_1()
                                        .rounded(px(3.0))
                                        .bg(if has_err { p.danger_bg } else { p.accent_bg })
                                        .text_color(if has_err { p.danger } else { p.accent })
                                        .text_size(crate::theme::ui_px(9.0))
                                        .font_weight(FontWeight::MEDIUM)
                                        .flex_shrink_0()
                                        .child(if has_err {
                                            "失败".to_string()
                                        } else {
                                            format!("创建中 {done_cnt}/{}", cp.items.len())
                                        }),
                                )
                            }),
                    )
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .gap_0p5()
                            .flex_shrink_0()
                            .child(
                                div()
                                    .id(("proj-more", proj_idx))
                                    .flex()
                                    .items_center()
                                    .justify_center()
                                    .w(px(18.0))
                                    .h(px(18.0))
                                    .rounded(px(4.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .tooltip(ui_tooltip("项目操作菜单", "", p))
                                    .hover(move |s| s.bg(p.bg_shell_active))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, ev: &MouseDownEvent, _, cx| {
                                            app.open_context_menu(
                                                ContextMenuKind::Project {
                                                    repo_root: root_for_ctx_btn.clone(),
                                                },
                                                f32::from(ev.position.x),
                                                f32::from(ev.position.y),
                                                cx,
                                            );
                                            cx.stop_propagation();
                                        }),
                                    )
                                    .child(ui_icon(UiIcon::MoreHorizontal, 12.5, p.text_muted)),
                            ),
                    )
                    .into_any_element(),
            ),
        ));

        if is_collapsed {
            return rows;
        }

        if proj_sessions.is_empty() {
            if let Some(cp) = creating_opt {
                let root_prov = root_path.clone();
                let done_cnt = cp
                    .items
                    .iter()
                    .filter(|i| matches!(i.stage, RepoProvisionStage::Done))
                    .count();
                let has_err = cp.error.is_some();
                rows.push((
                    0,
                    wrap_row(
                        div()
                            .id(("creating-proj-node", proj_idx))
                            .ml_5()
                            .px_2()
                            .py_1()
                            .rounded(px(5.0))
                            .cursor(CursorStyle::PointingHand)
                            .bg(if is_selected_project {
                                p.bg_shell_active
                            } else {
                                gpui::transparent_black()
                            })
                            .text_size(crate::theme::ui_px(11.0))
                            .text_color(if has_err { p.danger } else { p.accent })
                            .hover(move |s| s.bg(p.bg_shell_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(move |app, _, _, cx| {
                                    app.select_project_root(root_prov.clone(), cx);
                                }),
                            )
                            .child(if has_err {
                                "✕ 创建失败 · 点击查看详情".to_string()
                            } else {
                                format!("⟳ 正在初始化 Worktree ({done_cnt}/{})…", cp.items.len())
                            })
                            .into_any_element(),
                    ),
                ));
                return rows;
            }
            let root_empty = root_path.clone();
            rows.push((
                0,
                wrap_row(
                    div()
                        .id(("empty-proj-new", proj_idx))
                        .ml_5()
                        .px_2()
                        .py_1()
                        .rounded(px(5.0))
                        .cursor(CursorStyle::PointingHand)
                        .text_size(crate::theme::ui_px(11.0))
                        .text_color(p.text_muted)
                        .hover(move |s| s.bg(p.bg_shell_hover).text_color(p.accent))
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, window, cx| {
                                app.open_new_session_modal(root_empty.clone(), window, cx);
                            }),
                        )
                        .child("+ 新建 Session")
                        .into_any_element(),
                ),
            ));
            return rows;
        }

        // L2: Session cards under this project
        for (sess_idx, sess) in proj_sessions.into_iter().enumerate() {
            let is_active_sess = sess.id == active_sid;
            let sess_collapsed = self.collapsed_sessions.contains(&sess.id) && query.is_empty();
            let elem_key = proj_idx * 1000 + sess_idx;
            let sess_label = if sess.name.is_empty() {
                sess.id.clone()
            } else {
                sess.name.clone()
            };
            let phase_short = short_phase(&sess.phase);
            let age_text = format_compact_age(sess.updated_at.max(sess.created_at), now_ts);

            let has_working_pty = sess.working_count > 0
                || self
                    .session_tabs
                    .get(&sess.id)
                    .is_some_and(|set| {
                        set.tabs.iter().any(|tab| {
                            if self.hibernated_tabs.contains(&tab.id) {
                                return false;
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
                            tv_opt.is_some_and(|tv| {
                                let ts = tv.read(cx).session();
                                ts.is_alive()
                                    && ts.poll_agent_turn_snapshot().phase
                                        == InteractiveTurnPhase::Working
                            })
                        })
                    });
            let sess_spin_frame = self.spinner_frame;

            let sess_scope = SidebarReorderScope::SessionsInProject {
                project_root: root_path.clone(),
            };
            let (sess_is_drag_source, sess_drop_edge) = active_drag_info
                .as_ref()
                .filter(|(s, _, _)| *s == sess_scope)
                .map(|(_, dragged_id, target)| {
                    let src = dragged_id == &sess.id;
                    let edge = target
                        .as_ref()
                        .filter(|(tid, _)| tid == &sess.id)
                        .map(|(_, e)| *e);
                    (src, edge)
                })
                .unwrap_or((false, None));
            let bounds_rc_sess = self.sidebar_row_bounds.clone();
            let scope_for_sess_probe = sess_scope.clone();
            let sid_for_sess_probe = sess.id.clone();
            let scope_for_sess_drag = sess_scope;
            let sid_drag = sess.id.clone();
            let slabel_drag = sess_label.clone();

            let sid_toggle = sess.id.clone();
            let sid_select = sess.id.clone();
            let sid_ctx_r = sess.id.clone();
            let sname_ctx_r = sess_label.clone();
            let sid_ctx_btn = sess.id.clone();
            let sname_ctx_btn = sess_label.clone();

            rows.push((
                if is_active_sess { 2 } else { 0 },
                wrap_row(
                    div()
                        .id(("sess-card", elem_key))
                    .relative()
                    .ml_2()
                    .px_2()
                    .py_1()
                    .rounded(px(6.0))
                    .cursor(CursorStyle::PointingHand)
                    .when(sess_is_drag_source, |d| d.opacity(0.45))
                    .bg(if is_active_sess {
                        p.bg_shell_active
                    } else {
                        gpui::transparent_black()
                    })
                    .hover(move |s| {
                        s.bg(if is_active_sess {
                            p.bg_shell_active
                        } else {
                            p.bg_shell_hover
                        })
                    })
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(move |app, ev: &MouseDownEvent, _, cx| {
                            app.begin_sidebar_long_press(
                                scope_for_sess_drag.clone(),
                                sid_drag.clone(),
                                slabel_drag.clone(),
                                ev.position,
                                SidebarClickAction::SelectSession {
                                    session_id: sid_select.clone(),
                                },
                                cx,
                            );
                        }),
                    )
                    .on_mouse_down(
                        MouseButton::Right,
                        cx.listener(move |app, ev: &MouseDownEvent, _, cx| {
                            app.open_context_menu(
                                ContextMenuKind::Session {
                                    session_id: sid_ctx_r.clone(),
                                    session_name: sname_ctx_r.clone(),
                                },
                                f32::from(ev.position.x),
                                f32::from(ev.position.y),
                                cx,
                            );
                            cx.stop_propagation();
                        }),
                    )
                    .child(
                        div()
                            .absolute()
                            .inset_0()
                            .child(
                                canvas(
                                    move |bounds, _window, _cx| {
                                        bounds_rc_sess.borrow_mut().push(SidebarRowHitbox {
                                            scope: scope_for_sess_probe.clone(),
                                            item_id: sid_for_sess_probe.clone(),
                                            bounds,
                                        });
                                    },
                                    |_, _, _, _| (),
                                )
                                .size_full(),
                            ),
                    )
                    .when_some(sess_drop_edge, |this, edge| {
                        this.child(
                            div()
                                .absolute()
                                .left(px(6.0))
                                .right(px(6.0))
                                .h(px(2.0))
                                .rounded(px(1.0))
                                .bg(p.accent)
                                .when(edge == DropEdge::Before, |d| d.top_0())
                                .when(edge == DropEdge::After, |d| d.bottom_0()),
                        )
                    })
                    // 2px left active bar
                    .when(is_active_sess, |this| {
                        this.child(
                            div()
                                .absolute()
                                .left_0()
                                .top(px(5.0))
                                .bottom(px(5.0))
                                .w(px(2.0))
                                .rounded_r(px(2.0))
                                .bg(p.accent),
                        )
                    })
                    .flex()
                    .flex_col()
                    .gap(px(2.0))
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
                                            .id(("sess-chevron", elem_key))
                                            .flex()
                                            .items_center()
                                            .justify_center()
                                            .w(px(16.0))
                                            .h(px(18.0))
                                            .rounded(px(4.0))
                                            .flex_shrink_0()
                                            .cursor(CursorStyle::PointingHand)
                                            .tooltip(ui_tooltip(
                                                if sess_collapsed {
                                                    "展开会话"
                                                } else {
                                                    "折叠会话"
                                                },
                                                "",
                                                p,
                                            ))
                                            .hover(move |s| s.bg(p.bg_shell_hover))
                                            .on_mouse_down(
                                                MouseButton::Left,
                                                cx.listener(move |app, _, _, cx| {
                                                    if !app.collapsed_sessions.remove(&sid_toggle) {
                                                        app.collapsed_sessions
                                                            .insert(sid_toggle.clone());
                                                    }
                                                    app.save_prefs();
                                                    cx.notify();
                                                    cx.stop_propagation();
                                                }),
                                            )
                                            .child(ui_icon(
                                                if sess_collapsed {
                                                    UiIcon::ChevronRight
                                                } else {
                                                    UiIcon::ChevronDown
                                                },
                                                11.0,
                                                p.text_muted,
                                            )),
                                    )
                                    .child(ui_icon(
                                        UiIcon::Layers,
                                        11.5,
                                        if is_active_sess {
                                            p.text_primary
                                        } else {
                                            p.text_muted
                                        },
                                    ))
                                    .child(
                                        div()
                                            .text_size(crate::theme::ui_px(12.0))
                                            .font_weight(if is_active_sess {
                                                FontWeight::SEMIBOLD
                                            } else {
                                                FontWeight::MEDIUM
                                            })
                                            .text_color(if is_active_sess {
                                                p.text_primary
                                            } else {
                                                p.text_secondary
                                            })
                                            .truncate()
                                            .child(sess_label),
                                    ),
                            )
                            .child(
                                div()
                                    .flex()
                                    .items_center()
                                    .gap_1()
                                    .flex_shrink_0()
                                    .when(sess_collapsed && has_working_pty, |this| {
                                        this.child(
                                            div()
                                                .id(("sess-working-spin", elem_key))
                                                .flex()
                                                .items_center()
                                                .justify_center()
                                                .tooltip(ui_tooltip("会话运行中", "", p))
                                                .child(ui_icon(
                                                    spinner_frame_icon(sess_spin_frame),
                                                    11.0,
                                                    p.warning,
                                                )),
                                        )
                                    })
                                    .when(!age_text.is_empty(), |this| {
                                        this.child(
                                            div()
                                                .text_size(crate::theme::ui_px(9.5))
                                                .text_color(p.text_muted)
                                                .child(age_text),
                                        )
                                    })
                                    .child(
                                        div()
                                            .id(("sess-more", elem_key))
                                            .w(px(18.0))
                                            .h(px(18.0))
                                            .flex()
                                            .items_center()
                                            .justify_center()
                                            .rounded(px(3.0))
                                            .tooltip(ui_tooltip("Session 操作菜单", "", p))
                                            .hover(move |s| s.bg(p.bg_shell_hover))
                                            .on_mouse_down(
                                                MouseButton::Left,
                                                cx.listener(move |app, ev: &MouseDownEvent, _, cx| {
                                                    app.open_context_menu(
                                                        ContextMenuKind::Session {
                                                            session_id: sid_ctx_btn.clone(),
                                                            session_name: sname_ctx_btn.clone(),
                                                        },
                                                        f32::from(ev.position.x),
                                                        f32::from(ev.position.y),
                                                        cx,
                                                    );
                                                    cx.stop_propagation();
                                                }),
                                            )
                                            .child(ui_icon(UiIcon::MoreHorizontal, 12.0, p.text_muted)),
                                    ),
                            ),
                    )
                    .when(!(sess.is_solo() && sess.member_count <= 1), |this| {
                        this.child(
                            div()
                                .flex()
                                .items_center()
                                .justify_between()
                                .pl_3()
                                .text_size(crate::theme::ui_px(9.5))
                                .text_color(p.text_muted)
                                .child(
                                    div()
                                        .flex()
                                        .items_center()
                                        .gap_1p5()
                                        .child(
                                            div()
                                                .px_1()
                                                .rounded(px(3.0))
                                                .bg(p.bg_shell_input)
                                                .text_color(p.text_secondary)
                                                .child(phase_short),
                                        )
                                        .when(sess.working_count > 0, |this| {
                                            this.child(
                                                div()
                                                    .text_color(p.warning)
                                                    .child(format!("◉ {}", sess.working_count)),
                                            )
                                        }),
                                )
                                .when(!sess.lock_owner.is_empty(), |this| {
                                    this.child(
                                        div()
                                            .flex()
                                            .items_center()
                                            .gap_1()
                                            .text_color(p.text_muted)
                                            .truncate()
                                            .child(ui_icon(UiIcon::Lock, 10.5, p.text_muted))
                                            .child(format!("@{}", sess.lock_owner)),
                                    )
                                }),
                        )
                    })
                    .when_some(
                        {
                            let valid_subs = sess.valid_sub_repos();
                            if sess.is_solo() && !valid_subs.is_empty() {
                                let all_git = valid_subs.iter().all(|s| s.is_git);
                                Some(if all_git {
                                    format!("已关联 {} 个子仓库", valid_subs.len())
                                } else {
                                    format!("已关联 {} 个子仓库/目录", valid_subs.len())
                                })
                            } else {
                                None
                            }
                        },
                        |this, label| {
                            this.child(
                                div()
                                    .pl_3()
                                    .text_size(crate::theme::ui_px(9.5))
                                    .text_color(p.text_muted)
                                    .child(label),
                            )
                        },
                    )
                    .into_any_element(),
                ),
            ));

            // Collect standalone Agent CLI tabs mounted under this Hive Session (both live & persisted)
            struct MountedAgentRow {
                tab_id: Option<u64>,
                saved_idx: usize,
                title: String,
                driver: String,
                work_dir: String,
                is_alive: bool,
                started_at: i64,
            }
            let mounted_agents: Vec<MountedAgentRow> = if let Some(set) =
                self.session_tabs.get(&sess.id)
            {
                set.tabs
                    .iter()
                    .enumerate()
                    .filter_map(|(idx, tab)| match &tab.kind {
                        TabKind::Shell {
                            work_dir,
                            terminal,
                            agent_driver: Some(drv),
                            started_at,
                            ..
                        } => Some(MountedAgentRow {
                            tab_id: Some(tab.id),
                            saved_idx: idx,
                            title: tab.title.clone(),
                            driver: drv.clone(),
                            work_dir: work_dir.clone(),
                            is_alive: !self.hibernated_tabs.contains(&tab.id)
                                && terminal.read(cx).session().is_alive(),
                            started_at: *started_at,
                        }),
                        _ => None,
                    })
                    .collect()
            } else if let Some(saved) = self.prefs.session_tabs.get(&sess.id) {
                saved
                    .tabs
                    .iter()
                    .enumerate()
                    .filter_map(|(idx, desc)| match desc {
                        crate::models::SavedTabDescriptor::Shell {
                            title,
                            work_dir,
                            agent_driver: Some(drv),
                            native_session_id,
                            pty_id,
                            ..
                        } => {
                            let slot_seed = native_session_id
                                .as_deref()
                                .map(str::trim)
                                .filter(|s| !s.is_empty())
                                .unwrap_or(title.as_str());
                            let logical_key =
                                crate::terminal::pty_host::standalone_logical_key(
                                    &sess.id,
                                    drv,
                                    slot_seed,
                                );
                            let is_live_in_host = pty_id
                                .as_deref()
                                .filter(|pid| !pid.trim().is_empty())
                                .is_some_and(|pid| {
                                    self.shared_live_ptys.values().any(|e| e.pty_id == pid)
                                })
                                || self.shared_live_ptys.contains_key(&logical_key);
                            Some(MountedAgentRow {
                                tab_id: None,
                                saved_idx: idx,
                                title: title.clone(),
                                driver: drv.clone(),
                                work_dir: work_dir.clone(),
                                is_alive: is_live_in_host,
                                started_at: sess.updated_at.max(sess.created_at),
                            })
                        }
                        _ => None,
                    })
                    .collect()
            } else {
                Vec::new()
            };

            let active_standalone_tab_id: Option<u64> = if is_active_sess && !plan_focused {
                self.session_tabs
                    .get(&sess.id)
                    .and_then(|set| set.active_tab())
                    .and_then(|t| match &t.kind {
                        TabKind::Shell {
                            agent_driver: Some(_),
                            ..
                        } => Some(t.id),
                        _ => None,
                    })
            } else {
                None
            };

            // L3: 3-tier member grouping + mounted standalone Agent CLI tabs + PLAN
            // Render for ALL expanded sessions (never auto-collapsing other Hive Sessions on click).
            if !sess_collapsed {
                let members_slice: Option<&[Member]> = if is_active_sess {
                    status_opt
                        .as_ref()
                        .map(|st| st.members.as_slice())
                        .or_else(|| self.cached_session_members.get(&sess.id).map(Vec::as_slice))
                } else {
                    self.cached_session_members.get(&sess.id).map(Vec::as_slice)
                };

                if let Some(members) = members_slice {
                    let (normal_members, abnormal_members, retired_members) =
                        partition_members_by_tier(members);

                    let filter_member = |m: &Member| -> bool {
                        if query.is_empty() {
                            return true;
                        }
                        m.name.to_lowercase().contains(query)
                            || m.driver.to_lowercase().contains(query)
                            || m.model.to_lowercase().contains(query)
                            || m.branch_name.to_lowercase().contains(query)
                            || sess.name.to_lowercase().contains(query)
                            || root_path.to_lowercase().contains(query)
                    };

                    // ① Normal active members
                    for (m_idx, member) in normal_members.iter().enumerate() {
                        if !filter_member(member) {
                            continue;
                        }
                        let is_sel_m = is_active_sess
                            && !plan_focused
                            && active_standalone_tab_id.is_none()
                            && member.name == active_member;
                        rows.push((
                            if is_sel_m { 3 } else { 0 },
                            wrap_row(
                                self.render_member_card(
                                    elem_key * 1000 + m_idx,
                                    &sess,
                                    member,
                                    is_sel_m,
                                    now_ts,
                                    cx,
                                )
                                .into_any_element(),
                            ),
                        ));
                    }

                    // ①-b Mounted standalone Agent CLI tabs created via top `+`, Session menu, or History
                    for (ma_idx, ma) in mounted_agents.iter().enumerate() {
                        if !query.is_empty()
                            && !ma.title.to_lowercase().contains(query)
                            && !ma.driver.to_lowercase().contains(query)
                            && !sess.name.to_lowercase().contains(query)
                            && !root_path.to_lowercase().contains(query)
                        {
                            continue;
                        }
                        let is_sel_ma = is_active_sess
                            && ma.tab_id.is_some()
                            && ma.tab_id == active_standalone_tab_id;
                        rows.push((
                            if is_sel_ma { 3 } else { 0 },
                            wrap_row(
                                self.render_mounted_agent_card(
                                    elem_key * 1000 + 200 + ma_idx,
                                    &sess.id,
                                    ma.tab_id,
                                    ma.saved_idx,
                                    &ma.title,
                                    &ma.driver,
                                    &ma.work_dir,
                                    ma.is_alive,
                                    ma.started_at,
                                    now_ts,
                                    is_sel_ma,
                                    cx,
                                )
                                .into_any_element(),
                            ),
                        ));
                    }

                    // ② Abnormal collapsible group (expanded by default)
                    let abn_filtered: Vec<&Member> =
                        abnormal_members.iter().filter(|m| filter_member(m)).collect();
                    if !abn_filtered.is_empty() {
                        let abn_collapsed =
                            self.collapsed_abnormal_groups.contains(&sess.id) && query.is_empty();
                        let sid_abn = sess.id.clone();
                        let abn_count = abn_filtered.len();

                        rows.push((
                            0,
                            wrap_row(
                                div()
                                    .id(("mgrp-abn", elem_key))
                                    .ml_4()
                                    .mt_0p5()
                                    .px_2()
                                    .py(px(2.5))
                                    .rounded(px(5.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .bg(p.warning_bg)
                                    .hover(move |s| s.bg(p.bg_shell_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            if !app.collapsed_abnormal_groups.remove(&sid_abn) {
                                                app.collapsed_abnormal_groups
                                                    .insert(sid_abn.clone());
                                            }
                                            cx.notify();
                                        }),
                                    )
                                    .child(
                                        div()
                                            .flex()
                                            .items_center()
                                            .gap_1()
                                            .text_size(crate::theme::ui_px(11.0))
                                            .font_weight(FontWeight::SEMIBOLD)
                                            .text_color(p.warning)
                                            .child(ui_icon(
                                                if abn_collapsed {
                                                    UiIcon::ChevronRight
                                                } else {
                                                    UiIcon::ChevronDown
                                                },
                                                11.0,
                                                p.warning,
                                            ))
                                            .child(ui_icon(UiIcon::AlertTriangle, 12.0, p.warning))
                                            .child(format!("异常角色 ({abn_count})")),
                                    )
                                    .into_any_element(),
                            ),
                        ));

                        if !abn_collapsed {
                            for (m_idx, member) in abn_filtered.into_iter().enumerate() {
                                let is_sel_m = is_active_sess
                                    && !plan_focused
                                    && active_standalone_tab_id.is_none()
                                    && member.name == active_member;
                                rows.push((
                                    if is_sel_m { 3 } else { 0 },
                                    wrap_row(
                                        self.render_member_card(
                                            elem_key * 1000 + 300 + m_idx,
                                            &sess,
                                            member,
                                            is_sel_m,
                                            now_ts,
                                            cx,
                                        )
                                        .into_any_element(),
                                    ),
                                ));
                            }
                        }
                    }

                    // ③ Retired collapsible group (collapsed by default at bottom)
                    let ret_filtered: Vec<&Member> =
                        retired_members.iter().filter(|m| filter_member(m)).collect();
                    if !ret_filtered.is_empty() {
                        let ret_expanded =
                            self.expanded_retired_groups.contains(&sess.id) || !query.is_empty();
                        let sid_ret = sess.id.clone();
                        let ret_count = ret_filtered.len();

                        rows.push((
                            0,
                            wrap_row(
                                div()
                                    .id(("mgrp-ret", elem_key))
                                    .ml_4()
                                    .mt_0p5()
                                    .px_2()
                                    .py(px(2.5))
                                    .rounded(px(5.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .hover(move |s| s.bg(p.bg_shell_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            if !app.expanded_retired_groups.remove(&sid_ret) {
                                                app.expanded_retired_groups.insert(sid_ret.clone());
                                            }
                                            cx.notify();
                                        }),
                                    )
                                    .child(
                                        div()
                                            .flex()
                                            .items_center()
                                            .gap_1()
                                            .text_size(crate::theme::ui_px(11.0))
                                            .text_color(p.text_muted)
                                            .child(ui_icon(
                                                if ret_expanded {
                                                    UiIcon::ChevronDown
                                                } else {
                                                    UiIcon::ChevronRight
                                                },
                                                11.0,
                                                p.text_muted,
                                            ))
                                            .child(ui_icon(UiIcon::Archive, 12.0, p.text_muted))
                                            .child(format!("已退役 ({ret_count})")),
                                    )
                                    .into_any_element(),
                            ),
                        ));

                        if ret_expanded {
                            for (m_idx, member) in ret_filtered.into_iter().enumerate() {
                                let is_sel_m = is_active_sess
                                    && !plan_focused
                                    && active_standalone_tab_id.is_none()
                                    && member.name == active_member;
                                rows.push((
                                    if is_sel_m { 3 } else { 0 },
                                    wrap_row(
                                        self.render_member_card(
                                            elem_key * 1000 + 600 + m_idx,
                                            &sess,
                                            member,
                                            is_sel_m,
                                            now_ts,
                                            cx,
                                        )
                                        .into_any_element(),
                                    ),
                                ));
                            }
                        }
                    }

                    // ④ Compact Global Plan (PLAN) entry (only shown for multi-agent / team sessions)
                    let show_plan = !sess.is_solo()
                        || (normal_members.len() + abnormal_members.len()) > 1;
                    if show_plan {
                        let sid_plan = sess.id.clone();
                        let plan = if is_active_sess {
                            status_opt
                                .as_ref()
                                .map(|st| st.session.parsed_plan())
                                .unwrap_or_else(|| sess.parsed_plan())
                        } else {
                            sess.parsed_plan()
                        };
                        let is_sess_plan_focused = is_active_sess && plan_focused;
                        let plan_sub = if plan.goal_title.is_empty() {
                            "全局目标与进度".to_string()
                        } else {
                            plan.goal_title
                        };
                        rows.push((
                            if is_sess_plan_focused { 2 } else { 0 },
                            wrap_row(
                                div()
                                    .id(("plan-node", elem_key))
                                    .relative()
                                    .ml_4()
                                    .px_2()
                                    .py_1()
                                    .rounded(px(5.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .bg(if is_sess_plan_focused {
                                        p.bg_shell_active
                                    } else {
                                        gpui::transparent_black()
                                    })
                                    .hover(move |s| s.bg(p.bg_shell_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            app.select_plan_node(sid_plan.clone(), cx);
                                        }),
                                    )
                                    .when(is_sess_plan_focused, |this| {
                                        this.child(
                                            div()
                                                .absolute()
                                                .left_0()
                                                .top(px(4.0))
                                                .bottom(px(4.0))
                                                .w(px(2.0))
                                                .rounded_r(px(2.0))
                                                .bg(p.accent),
                                        )
                                    })
                                    .flex()
                                    .items_center()
                                    .justify_between()
                                    .gap_1()
                                    .child(
                                        div()
                                            .flex()
                                            .items_center()
                                            .gap_1p5()
                                            .min_w_0()
                                            .text_size(crate::theme::ui_px(11.5))
                                            .font_weight(FontWeight::MEDIUM)
                                            .text_color(p.text_secondary)
                                            .child(ui_icon(
                                                UiIcon::ClipboardList,
                                                12.5,
                                                p.text_muted,
                                            ))
                                            .child(div().truncate().child(plan_sub)),
                                    )
                                    .into_any_element(),
                            ),
                        ));
                    }
                } else if !mounted_agents.is_empty() {
                    for (ma_idx, ma) in mounted_agents.iter().enumerate() {
                        if !query.is_empty()
                            && !ma.title.to_lowercase().contains(query)
                            && !ma.driver.to_lowercase().contains(query)
                            && !sess.name.to_lowercase().contains(query)
                            && !root_path.to_lowercase().contains(query)
                        {
                            continue;
                        }
                        let is_sel_ma = is_active_sess
                            && ma.tab_id.is_some()
                            && ma.tab_id == active_standalone_tab_id;
                        rows.push((
                            if is_sel_ma { 3 } else { 0 },
                            wrap_row(
                                self.render_mounted_agent_card(
                                    elem_key * 1000 + 200 + ma_idx,
                                    &sess.id,
                                    ma.tab_id,
                                    ma.saved_idx,
                                    &ma.title,
                                    &ma.driver,
                                    &ma.work_dir,
                                    ma.is_alive,
                                    ma.started_at,
                                    now_ts,
                                    is_sel_ma,
                                    cx,
                                )
                                .into_any_element(),
                            ),
                        ));
                    }
                }
            }
        }

        rows
    }

    #[allow(clippy::too_many_arguments)]
    fn render_mounted_agent_card(
        &self,
        row_id: usize,
        session_id: &str,
        tab_id: Option<u64>,
        saved_idx: usize,
        title: &str,
        driver: &str,
        work_dir: &str,
        is_alive: bool,
        started_at: i64,
        now_ts: i64,
        is_sel: bool,
        cx: &mut Context<Self>,
    ) -> impl IntoElement {
        let p = self.palette;
        let sid_click = session_id.to_string();
        let sid_ctx_r = session_id.to_string();
        let sid_ctx_btn = session_id.to_string();
        let display_title = clean_mounted_agent_display_title(title);
        let title_ctx_r = display_title.clone();
        let title_ctx_btn = display_title.clone();
        let wd_ctx_r = work_dir.to_string();
        let wd_ctx_btn = work_dir.to_string();
        let age_str = format_compact_age(started_at, now_ts);
        let row_status = self.resolve_mounted_agent_visual_status(session_id, tab_id, is_alive, cx);
        let spin_frame = self.spinner_frame;

        div()
            .id(("mounted-agent-card", row_id))
            .relative()
            .ml(px(16.0))
            .px_2()
            .py(px(5.0))
            .rounded(px(6.0))
            .cursor(CursorStyle::PointingHand)
            .bg(if is_sel {
                p.accent_bg
            } else {
                gpui::transparent_black()
            })
            .hover(move |s| {
                s.bg(if is_sel {
                    p.accent_bg
                } else {
                    p.bg_shell_hover
                })
            })
            .on_mouse_down(
                MouseButton::Left,
                cx.listener(move |app, _, window, cx| {
                    app.focus_mounted_agent_tab(sid_click.clone(), tab_id, saved_idx, window, cx);
                }),
            )
            .on_mouse_down(
                MouseButton::Right,
                cx.listener(move |app, ev: &MouseDownEvent, _, cx| {
                    app.open_context_menu(
                        ContextMenuKind::MountedAgentTab {
                            session_id: sid_ctx_r.clone(),
                            tab_id,
                            saved_idx,
                            title: title_ctx_r.clone(),
                            work_dir: wd_ctx_r.clone(),
                        },
                        f32::from(ev.position.x),
                        f32::from(ev.position.y),
                        cx,
                    );
                    cx.stop_propagation();
                }),
            )
            .when(is_sel, |this| {
                this.child(
                    div()
                        .absolute()
                        .left_0()
                        .top(px(5.0))
                        .bottom(px(5.0))
                        .w(px(2.0))
                        .rounded_r(px(2.0))
                        .bg(p.accent),
                )
            })
            .flex()
            .items_center()
            .justify_between()
            .gap_1()
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .min_w_0()
                    .flex_1()
                    .child(render_agent_status_indicator(
                        ("ma-st", row_id),
                        row_status,
                        spin_frame,
                        &p,
                    ))
                    .child(agent_brand_icon(
                        driver,
                        13.5,
                        if is_sel {
                            p.text_primary
                        } else {
                            p.text_secondary
                        },
                    ))
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(12.0))
                            .font_weight(if is_sel {
                                FontWeight::SEMIBOLD
                            } else {
                                FontWeight::NORMAL
                            })
                            .text_color(p.text_primary)
                            .truncate()
                            .child(display_title),
                    ),
            )
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1()
                    .flex_shrink_0()
                    .when(!age_str.is_empty(), |this| {
                        this.child(
                            div()
                                .text_size(crate::theme::ui_px(9.0))
                                .text_color(p.text_muted)
                                .child(age_str),
                        )
                    })
                    .child(
                        div()
                            .id(("mounted-agent-more", row_id))
                            .w(px(18.0))
                            .h(px(18.0))
                            .flex()
                            .items_center()
                            .justify_center()
                            .rounded(px(3.0))
                            .tooltip(ui_tooltip("智能体会话操作菜单", "", p))
                            .hover(move |s| s.bg(p.bg_shell_active))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(move |app, ev: &MouseDownEvent, _, cx| {
                                    app.open_context_menu(
                                        ContextMenuKind::MountedAgentTab {
                                            session_id: sid_ctx_btn.clone(),
                                            tab_id,
                                            saved_idx,
                                            title: title_ctx_btn.clone(),
                                            work_dir: wd_ctx_btn.clone(),
                                        },
                                        f32::from(ev.position.x),
                                        f32::from(ev.position.y),
                                        cx,
                                    );
                                    cx.stop_propagation();
                                }),
                            )
                            .child(ui_icon(UiIcon::MoreHorizontal, 12.0, p.text_muted)),
                    ),
            )
    }

    #[allow(clippy::too_many_arguments)]
    fn render_member_card(
        &self,
        row_id: usize,
        sess: &Session,
        member: &Member,
        is_sel: bool,
        now_ts: i64,
        cx: &mut Context<Self>,
    ) -> impl IntoElement {
        let p = self.palette;
        let is_retired = member.is_retired();
        let is_abnormal = member.is_abnormal();
        let has_local_tty = self.is_member_local_pty_alive(&sess.id, &member.name, cx);
        let has_tty = !is_retired && (member.live_terminals > 0 || has_local_tty);
        let branch_badge = member_branch_label(member, sess);
        let row_status = self.resolve_member_visual_status(&sess.id, member, has_tty, cx);
        let spin_frame = self.spinner_frame;
        let age_ts = member.last_heartbeat_at.max(member.created_at);
        let age_str = format_compact_age(age_ts, now_ts);

        let sid_m = sess.id.clone();
        let mname = member.name.clone();
        let sid_ctx_r = sess.id.clone();
        let mname_ctx_r = member.name.clone();
        let sid_ctx_btn = sess.id.clone();
        let mname_ctx_btn = member.name.clone();

        let abnormal_reason = if is_abnormal {
            let reason = if !member.state_reason.trim().is_empty() {
                member.state_reason.trim()
            } else {
                member.state.trim()
            };
            if reason.is_empty() {
                None
            } else {
                Some(reason.to_string())
            }
        } else {
            None
        };
        let show_branch = !is_retired && !branch_badge.is_empty();
        let repo_badge = compact_repo_basename(&member.primary_repo);
        let scope_badge = compact_repo_basename(&member.scope_path);
        let peer_badge = member.remote_peer.trim().to_string();
        let show_repo = !is_retired && !repo_badge.is_empty();
        let show_scope = !is_retired && !scope_badge.is_empty();
        let show_ephemeral = !is_retired && member.is_ephemeral();
        let show_peer = !is_retired && !peer_badge.is_empty();
        let has_secondary_line =
            abnormal_reason.is_some() || show_branch || show_repo || show_scope || show_peer;

        let left_margin = if is_abnormal || is_retired {
            px(22.0)
        } else {
            px(16.0)
        };

        div()
            .id(("member-card", row_id))
            .relative()
            .ml(left_margin)
            .px_2()
            .py(px(5.0))
            .rounded(px(6.0))
            .cursor(CursorStyle::PointingHand)
            .when(is_retired, |this| this.opacity(0.58))
            .bg(if is_sel {
                p.accent_bg
            } else {
                gpui::transparent_black()
            })
            .hover(move |s| {
                s.bg(if is_sel {
                    p.accent_bg
                } else {
                    p.bg_shell_hover
                })
            })
            .on_mouse_down(
                MouseButton::Left,
                cx.listener(move |app, ev: &MouseDownEvent, window, cx| {
                    if ev.click_count >= 2 {
                        app.open_or_launch_member_terminal(
                            sid_m.clone(),
                            mname.clone(),
                            window,
                            cx,
                        );
                    } else {
                        app.select_member(sid_m.clone(), mname.clone(), cx);
                    }
                }),
            )
            .on_mouse_down(
                MouseButton::Right,
                cx.listener(move |app, ev: &MouseDownEvent, _, cx| {
                    app.select_member_only(sid_ctx_r.clone(), mname_ctx_r.clone(), cx);
                    app.open_context_menu(
                        ContextMenuKind::Member {
                            session_id: sid_ctx_r.clone(),
                            member_name: mname_ctx_r.clone(),
                        },
                        f32::from(ev.position.x),
                        f32::from(ev.position.y),
                        cx,
                    );
                    cx.stop_propagation();
                }),
            )
            // 2px left active bar
            .when(is_sel, |this| {
                this.child(
                    div()
                        .absolute()
                        .left_0()
                        .top(px(5.0))
                        .bottom(px(5.0))
                        .w(px(2.0))
                        .rounded_r(px(2.0))
                        .bg(p.accent),
                )
            })
            .flex()
            .flex_col()
            .gap(px(2.0))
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
                            .gap_1p5()
                            .min_w_0()
                            .flex_1()
                            .child(render_agent_status_indicator(
                                ("mem-st", row_id),
                                row_status,
                                spin_frame,
                                &p,
                            ))
                            .child(agent_brand_icon(
                                &member.driver,
                                13.5,
                                if is_retired {
                                    p.text_muted
                                } else if is_sel {
                                    p.text_primary
                                } else {
                                    p.text_secondary
                                },
                            ))
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(12.0))
                                    .font_weight(if is_sel {
                                        FontWeight::SEMIBOLD
                                    } else {
                                        FontWeight::NORMAL
                                    })
                                    .text_color(if is_retired {
                                        p.text_muted
                                    } else {
                                        p.text_primary
                                    })
                                    .truncate()
                                    .child(format!("@{}", member.name)),
                            )
                            .when(show_ephemeral, |el| {
                                el.child(
                                    div()
                                        .id(("mem-eph", row_id))
                                        .px_1()
                                        .rounded(px(3.0))
                                        .bg(p.warning_bg)
                                        .text_size(crate::theme::ui_px(9.0))
                                        .text_color(p.warning)
                                        .tooltip(ui_tooltip("即用即毁临时 Worker", "任务完成投递报告后自动退役释放配额", p))
                                        .child("⚡"),
                                )
                            }),
                    )
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .gap_1()
                            .flex_shrink_0()
                            .when(!age_str.is_empty(), |this| {
                                this.child(
                                    div()
                                        .text_size(crate::theme::ui_px(9.0))
                                        .text_color(p.text_muted)
                                        .child(age_str),
                                )
                            })
                            // Compact hover/inline `···` trigger replacing the old bottom action panel
                            .child(
                                div()
                                    .id(("member-more", row_id))
                                    .w(px(18.0))
                                    .h(px(18.0))
                                    .flex()
                                    .items_center()
                                    .justify_center()
                                    .rounded(px(3.0))
                                    .tooltip(ui_tooltip("角色操作菜单", "", p))
                                    .hover(move |s| s.bg(p.bg_shell_active))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, ev: &MouseDownEvent, _, cx| {
                                            app.select_member_only(
                                                sid_ctx_btn.clone(),
                                                mname_ctx_btn.clone(),
                                                cx,
                                            );
                                            app.open_context_menu(
                                                ContextMenuKind::Member {
                                                    session_id: sid_ctx_btn.clone(),
                                                    member_name: mname_ctx_btn.clone(),
                                                },
                                                f32::from(ev.position.x),
                                                f32::from(ev.position.y),
                                                cx,
                                            );
                                            cx.stop_propagation();
                                        }),
                                    )
                                    .child(ui_icon(UiIcon::MoreHorizontal, 12.0, p.text_muted)),
                            ),
                    ),
            )
            .when(has_secondary_line, |this| {
                this.child(
                    div()
                        .flex()
                        .flex_wrap()
                        .items_center()
                        .gap_1()
                        .pl(px(26.0))
                        .text_size(crate::theme::ui_px(9.5))
                        .text_color(if is_abnormal { p.warning } else { p.text_muted })
                        .when_some(abnormal_reason, |el, reason| {
                            el.child(div().truncate().child(reason))
                        })
                        .when(show_repo, |el| {
                            el.child(
                                div()
                                    .px_1()
                                    .rounded(px(3.0))
                                    .bg(p.info_bg)
                                    .font_family(gpui::SharedString::from("Menlo"))
                                    .text_size(crate::theme::ui_px(8.5))
                                    .text_color(p.info)
                                    .max_w(px(110.0))
                                    .truncate()
                                    .child(format!("[仓:{repo_badge}]")),
                            )
                        })
                        .when(show_scope, |el| {
                            el.child(
                                div()
                                    .px_1()
                                    .rounded(px(3.0))
                                    .bg(p.accent_bg)
                                    .font_family(gpui::SharedString::from("Menlo"))
                                    .text_size(crate::theme::ui_px(8.5))
                                    .text_color(p.accent)
                                    .max_w(px(110.0))
                                    .truncate()
                                    .child(format!("📁{scope_badge}")),
                            )
                        })
                        .when(show_peer, |el| {
                            el.child(
                                div()
                                    .px_1()
                                    .rounded(px(3.0))
                                    .bg(p.accent_bg)
                                    .font_family(gpui::SharedString::from("Menlo"))
                                    .text_size(crate::theme::ui_px(8.5))
                                    .text_color(p.accent)
                                    .max_w(px(110.0))
                                    .truncate()
                                    .child(format!("[远端:{peer_badge}]")),
                            )
                        })
                        .when(show_branch, |el| {
                            el.child(
                                div()
                                    .text_color(p.accent)
                                    .truncate()
                                    .child(format!("⎇ {branch_badge}")),
                            )
                        }),
                )
            })
    }

    fn render_project_group_add_dropdown(
        &self,
        group_id: String,
        group_name: String,
        cx: &mut Context<Self>,
    ) -> impl IntoElement {
        let p = self.palette;
        let gid_new = group_id.clone();
        let gid_add = group_id;

        div()
            .id("project-group-add-dropdown")
            .w(px(212.0))
            .p_1()
            .rounded(px(8.0))
            .bg(p.bg_elevated)
            .border_1()
            .border_color(p.border_strong)
            .shadow_lg()
            .flex()
            .flex_col()
            .gap_0p5()
            .occlude()
            .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
            .on_mouse_down_out(cx.listener(|app, _, _, cx| {
                if app.project_group_add_menu_id.is_some() {
                    app.project_group_add_menu_id = None;
                    cx.notify();
                }
            }))
            .child(
                div()
                    .px_2()
                    .py_1()
                    .text_size(crate::theme::ui_px(10.5))
                    .font_weight(FontWeight::SEMIBOLD)
                    .text_color(p.text_muted)
                    .truncate()
                    .child(format!("归入 · {group_name}")),
            )
            .child(sidebar_dropdown_item(
                "pgam-new-project",
                UiIcon::Plus,
                "新建项目",
                p.accent,
                p,
                cx.listener(move |app, _, window, cx| {
                    app.project_group_add_menu_id = None;
                    app.open_create_project_modal_for_group(Some(gid_new.clone()), window, cx);
                    cx.stop_propagation();
                }),
            ))
            .child(sidebar_dropdown_item(
                "pgam-add-folder",
                UiIcon::FolderPlus,
                "添加项目目录",
                p.text_primary,
                p,
                cx.listener(move |app, _, _, cx| {
                    app.project_group_add_menu_id = None;
                    app.add_project_folder_dialog_with_group(Some(gid_add.clone()), cx);
                    cx.stop_propagation();
                }),
            ))
    }

    fn render_project_add_dropdown(
        &self,
        hidden_count: usize,
        cx: &mut Context<Self>,
    ) -> impl IntoElement {
        let p = self.palette;
        let show_hidden = self.show_hidden_projects;
        let all_collapsed = !self.collapsed_projects.is_empty();

        div()
            .id("project-add-dropdown")
            .w(px(212.0))
            .p_1()
            .rounded(px(8.0))
            .bg(p.bg_elevated)
            .border_1()
            .border_color(p.border_strong)
            .shadow_lg()
            .flex()
            .flex_col()
            .gap_0p5()
            .occlude()
            .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
            .on_mouse_down_out(cx.listener(|app, _, _, cx| {
                if app.project_add_menu_open {
                    app.project_add_menu_open = false;
                    cx.notify();
                }
            }))
            .child(sidebar_dropdown_item(
                "pam-new-project",
                UiIcon::Plus,
                "新建项目",
                p.text_primary,
                p,
                cx.listener(|app, _, window, cx| {
                    app.project_add_menu_open = false;
                    app.open_create_project_modal(window, cx);
                    cx.stop_propagation();
                }),
            ))
            .child(sidebar_dropdown_item(
                "pam-add-folder",
                UiIcon::FolderPlus,
                "添加项目目录",
                p.text_primary,
                p,
                cx.listener(|app, _, _, cx| {
                    app.project_add_menu_open = false;
                    app.add_project_folder_dialog(cx);
                    cx.stop_propagation();
                }),
            ))
            .child(sidebar_dropdown_item(
                "pam-new-group",
                UiIcon::FolderTree,
                "新建项目组",
                p.text_primary,
                p,
                cx.listener(|app, _, _, cx| {
                    app.project_add_menu_open = false;
                    cx.default_global::<SidebarLocalState>().creating_group = true;
                    cx.notify();
                    cx.stop_propagation();
                }),
            ))
            .child(div().h(px(1.0)).my_0p5().bg(p.border))
            .child(sidebar_dropdown_item(
                "pam-toggle-all",
                if all_collapsed {
                    UiIcon::ChevronsUpDown
                } else {
                    UiIcon::ChevronsDownUp
                },
                if all_collapsed {
                    "展开全部项目"
                } else {
                    "折叠全部项目"
                },
                p.text_secondary,
                p,
                cx.listener(move |app, _, _, cx| {
                    app.project_add_menu_open = false;
                    if all_collapsed {
                        app.collapsed_projects.clear();
                        for g in &mut app.prefs.project_groups {
                            g.collapsed = false;
                        }
                    } else {
                        for (root, _) in app.project_groups() {
                            app.collapsed_projects.insert(root);
                        }
                        for g in &mut app.prefs.project_groups {
                            g.collapsed = true;
                        }
                    }
                    app.save_prefs();
                    cx.notify();
                    cx.stop_propagation();
                }),
            ))
            .when(hidden_count > 0, |this| {
                this.child(sidebar_dropdown_item(
                    "pam-toggle-hidden",
                    if show_hidden { UiIcon::EyeOff } else { UiIcon::Eye },
                    if show_hidden {
                        "隐藏已屏蔽项目"
                    } else {
                        "显示隐藏项目"
                    },
                    p.text_secondary,
                    p,
                    cx.listener(|app, _, _, cx| {
                        app.project_add_menu_open = false;
                        app.show_hidden_projects = !app.show_hidden_projects;
                        cx.notify();
                        cx.stop_propagation();
                    }),
                ))
                .child(sidebar_dropdown_item(
                    "pam-restore-hidden",
                    UiIcon::RotateCcw,
                    "恢复全部隐藏项目",
                    p.accent,
                    p,
                    cx.listener(|app, _, _, cx| {
                        app.project_add_menu_open = false;
                        app.prefs.hidden_projects.clear();
                        app.show_hidden_projects = false;
                        app.save_prefs();
                        app.set_toast("已恢复全部隐藏项目", false, cx);
                        cx.notify();
                        cx.stop_propagation();
                    }),
                ))
            })
    }

    fn render_inbox_sidebar(
        &self,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) -> gpui::Div {
        let p = self.palette;
        let now_ts = chrono::Utc::now().timestamp();
        let search_q = self.activity_search_input.read(cx).text().trim().to_lowercase();
        let search_focused = self.activity_search_input.read(cx).is_focused(window);
        let active_cat = self.activity_filter;
        let show_read = self.activity_show_read;

        let unread_total = self.activity_items.iter().filter(|it| it.unread).count();

        let filtered_items: Vec<&crate::workspace::ActivityItem> = self
            .activity_items
            .iter()
            .filter(|it| show_read || it.unread)
            .filter(|it| active_cat == ActivityCategory::All || it.category == active_cat)
            .filter(|it| {
                if search_q.is_empty() {
                    return true;
                }
                it.title.to_lowercase().contains(&search_q)
                    || it.summary.to_lowercase().contains(&search_q)
                    || it.member_name.to_lowercase().contains(&search_q)
                    || it.project_name.to_lowercase().contains(&search_q)
                    || it.session_name.to_lowercase().contains(&search_q)
            })
            .collect();

        // Top header bar with Bell title + 4 monochrome action buttons with tooltips
        let header = div()
            .flex()
            .items_center()
            .justify_between()
            .px_2p5()
            .py_2()
            .border_b_1()
            .border_color(p.border)
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_1p5()
                    .child(ui_icon(UiIcon::Bell, 13.5, p.text_primary))
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(12.5))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(p.text_primary)
                            .child("活动与通知"),
                    )
                    .when(unread_total > 0, |this| {
                        this.child(
                            div()
                                .px_1p5()
                                .py(px(1.0))
                                .rounded_full()
                                .bg(p.accent_bg)
                                .text_size(crate::theme::ui_px(9.5))
                                .font_weight(FontWeight::SEMIBOLD)
                                .text_color(p.accent)
                                .child(format!("{unread_total}")),
                        )
                    }),
            )
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap(px(2.0))
                    .child(
                        div()
                            .id("act-mark-all-read")
                            .w(px(22.0))
                            .h(px(22.0))
                            .flex()
                            .items_center()
                            .justify_center()
                            .rounded(px(4.0))
                            .cursor(CursorStyle::PointingHand)
                            .tooltip(ui_tooltip("全部标为已读", "", p))
                            .hover(move |s| s.bg(p.bg_shell_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.mark_all_activities_read(cx);
                                }),
                            )
                            .child(ui_icon(UiIcon::CheckCheck, 13.5, p.text_muted)),
                    )
                    .child(
                        div()
                            .id("act-toggle-show-read")
                            .w(px(22.0))
                            .h(px(22.0))
                            .flex()
                            .items_center()
                            .justify_center()
                            .rounded(px(4.0))
                            .cursor(CursorStyle::PointingHand)
                            .bg(if !show_read {
                                p.bg_shell_active
                            } else {
                                gpui::transparent_black()
                            })
                            .tooltip(ui_tooltip(
                                if show_read {
                                    "当前显示全部，点击仅看未读"
                                } else {
                                    "当前仅看未读，点击显示全部"
                                },
                                "",
                                p,
                            ))
                            .hover(move |s| s.bg(p.bg_shell_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.activity_show_read = !app.activity_show_read;
                                    cx.notify();
                                }),
                            )
                            .child(ui_icon(
                                if show_read { UiIcon::Eye } else { UiIcon::EyeOff },
                                13.0,
                                p.text_muted,
                            )),
                    )
                    .child(
                        div()
                            .id("act-clear-done")
                            .w(px(22.0))
                            .h(px(22.0))
                            .flex()
                            .items_center()
                            .justify_center()
                            .rounded(px(4.0))
                            .cursor(CursorStyle::PointingHand)
                            .tooltip(ui_tooltip("清理已读与已完成通知", "", p))
                            .hover(move |s| s.bg(p.bg_shell_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.clear_completed_activities(cx);
                                }),
                            )
                            .child(ui_icon(UiIcon::Trash, 12.5, p.text_muted)),
                    )
                    .child(
                        div()
                            .id("act-refresh")
                            .w(px(22.0))
                            .h(px(22.0))
                            .flex()
                            .items_center()
                            .justify_center()
                            .rounded(px(4.0))
                            .cursor(CursorStyle::PointingHand)
                            .tooltip(ui_tooltip("刷新通知与会话状态", "", p))
                            .hover(move |s| s.bg(p.bg_shell_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.refresh_all(cx);
                                }),
                            )
                            .child(ui_icon(UiIcon::RefreshCw, 12.5, p.text_muted)),
                    ),
            );

        // Search input + 4-category filter bar
        let search_bar = div()
            .px_2()
            .pt_2()
            .pb_1()
            .child(
                div()
                    .flex()
                    .items_center()
                    .h(crate::theme::ui_search_h())
                    .min_h(crate::theme::ui_search_h())
                    .flex_shrink_0()
                    .gap_1p5()
                    .px_2p5()
                    .rounded(px(6.0))
                    .bg(p.bg_shell_input)
                    .border_1()
                    .border_color(if search_focused { p.accent } else { p.border })
                    .child(ui_icon(UiIcon::Search, 12.5, p.text_muted))
                    .child(
                        div()
                            .flex_1()
                            .min_w_0()
                            .child(self.activity_search_input.clone()),
                    )
                    .when(!search_q.is_empty(), |this| {
                        this.child(
                            div()
                                .id("act-search-clear")
                                .w(px(16.0))
                                .h(px(16.0))
                                .flex()
                                .items_center()
                                .justify_center()
                                .rounded(px(3.0))
                                .cursor(CursorStyle::PointingHand)
                                .tooltip(ui_tooltip("清除搜索", "", p))
                                .hover(move |s| s.bg(p.bg_shell_hover))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|app, _, _, cx| {
                                        app.activity_search_input.update(cx, |f, cx| f.clear(cx));
                                        cx.notify();
                                    }),
                                )
                                .child(ui_icon(UiIcon::X, 11.0, p.text_muted)),
                        )
                    }),
            );

        let mut cat_bar = div()
            .flex()
            .flex_wrap()
            .items_center()
            .gap_1()
            .px_2()
            .pb_1p5()
            .border_b_1()
            .border_color(p.border);

        for (ci, &cat) in ActivityCategory::ALL.iter().enumerate() {
            let count = self
                .activity_items
                .iter()
                .filter(|it| (show_read || it.unread) && (cat == ActivityCategory::All || it.category == cat))
                .count();
            let is_sel = active_cat == cat;
            cat_bar = cat_bar.child(
                div()
                    .id(("act-cat", ci))
                    .flex()
                    .items_center()
                    .gap_1()
                    .px_1p5()
                    .py(px(2.5))
                    .rounded(px(5.0))
                    .cursor(CursorStyle::PointingHand)
                    .bg(if is_sel {
                        p.bg_shell_active
                    } else {
                        gpui::transparent_black()
                    })
                    .border_1()
                    .border_color(if is_sel {
                        p.border_strong
                    } else {
                        gpui::transparent_black()
                    })
                    .hover(move |s| {
                        s.bg(if is_sel {
                            p.bg_shell_active
                        } else {
                            p.bg_shell_hover
                        })
                    })
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(move |app, _, _, cx| {
                            app.activity_filter = cat;
                            cx.notify();
                        }),
                    )
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(11.0))
                            .font_weight(if is_sel {
                                FontWeight::SEMIBOLD
                            } else {
                                FontWeight::NORMAL
                            })
                            .text_color(if is_sel {
                                p.text_primary
                            } else {
                                p.text_secondary
                            })
                            .child(cat.label()),
                    )
                    .when(count > 0, |this| {
                        this.child(
                            div()
                                .text_size(crate::theme::ui_px(9.5))
                                .text_color(p.text_muted)
                                .child(format!("{count}")),
                        )
                    }),
            );
        }

        let mut list = div()
            .id("inbox-scroll")
            .flex()
            .flex_col()
            .flex_1()
            .min_h_0()
            .overflow_y_scroll()
            .px_2()
            .py_2()
            .gap_1p5();

        if filtered_items.is_empty() {
            list = list.child(
                div()
                    .p_3()
                    .rounded(px(6.0))
                    .bg(p.bg_shell_input)
                    .border_1()
                    .border_color(p.border)
                    .text_size(crate::theme::ui_px(11.5))
                    .text_color(p.text_muted)
                    .child("暂无匹配的动态或会话完成通知。智能体完成一轮对话或遇到异常时将自动汇总至此并发送系统通知。"),
            );
        } else {
            for (idx, item) in filtered_items.into_iter().enumerate() {
                let id_click = item.id.clone();
                let id_dismiss = item.id.clone();
                let age = format_compact_age(item.timestamp, now_ts);
                let (badge_bg, badge_fg) = match item.category {
                    ActivityCategory::SessionCompleted => (p.success_bg, p.success),
                    ActivityCategory::NeedsAttention => (p.warning_bg, p.warning),
                    _ => (p.info_bg, p.info),
                };
                let card_bg = if item.unread {
                    p.bg_shell_input
                } else {
                    p.bg_shell
                };
                let context_line = if item.session_name.is_empty() {
                    item.project_name.clone()
                } else {
                    format!("{} · {}", item.project_name, item.session_name)
                };

                list = list.child(
                    div()
                        .id(("act-item", idx))
                        .flex()
                        .flex_col()
                        .gap_1()
                        .p_2()
                        .rounded(px(7.0))
                        .bg(card_bg)
                        .border_1()
                        .border_color(if item.unread {
                            p.border_strong
                        } else {
                            p.border
                        })
                        .cursor(CursorStyle::PointingHand)
                        .hover(move |s| s.bg(p.bg_shell_hover).border_color(p.border_strong))
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, window, cx| {
                                app.activate_activity_item(&id_click, window, cx);
                            }),
                        )
                        // Top row: unread dot + official agent icon + @member + status badge + age + dismiss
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
                                        .when(item.unread, |this| {
                                            this.child(
                                                div()
                                                    .w(px(6.0))
                                                    .h(px(6.0))
                                                    .rounded_full()
                                                    .flex_shrink_0()
                                                    .bg(p.accent),
                                            )
                                        })
                                        .child(if item.driver.trim().is_empty() {
                                            ui_icon(
                                                UiIcon::MessageSquare,
                                                13.0,
                                                if item.unread {
                                                    p.text_primary
                                                } else {
                                                    p.text_muted
                                                },
                                            )
                                            .into_any_element()
                                        } else {
                                            agent_brand_icon(
                                                &item.driver,
                                                13.5,
                                                if item.unread {
                                                    p.text_primary
                                                } else {
                                                    p.text_muted
                                                },
                                            )
                                        })
                                        .child(
                                            div()
                                                .text_size(crate::theme::ui_px(11.5))
                                                .font_weight(FontWeight::SEMIBOLD)
                                                .text_color(p.text_primary)
                                                .truncate()
                                                .child(if item.member_name.is_empty() {
                                                    "Hive".to_string()
                                                } else {
                                                    format!("@{}", item.member_name)
                                                }),
                                        )
                                        .child(
                                            div()
                                                .px_1()
                                                .py(px(1.0))
                                                .rounded(px(4.0))
                                                .flex_shrink_0()
                                                .bg(badge_bg)
                                                .text_size(crate::theme::ui_px(9.5))
                                                .font_weight(FontWeight::MEDIUM)
                                                .text_color(badge_fg)
                                                .child(item.status_badge.clone()),
                                        ),
                                )
                                .child(
                                    div()
                                        .flex()
                                        .items_center()
                                        .gap_1()
                                        .flex_shrink_0()
                                        .when(!age.is_empty(), |this| {
                                            this.child(
                                                div()
                                                    .text_size(crate::theme::ui_px(9.5))
                                                    .text_color(p.text_muted)
                                                    .child(age),
                                            )
                                        })
                                        .child(
                                            div()
                                                .id(("act-dismiss", idx))
                                                .w(px(16.0))
                                                .h(px(16.0))
                                                .flex()
                                                .items_center()
                                                .justify_center()
                                                .rounded(px(3.0))
                                                .tooltip(ui_tooltip("移除此条通知", "", p))
                                                .hover(move |s| s.bg(p.bg_shell_active))
                                                .on_mouse_down(
                                                    MouseButton::Left,
                                                    cx.listener(move |app, _, _, cx| {
                                                        app.dismiss_activity(&id_dismiss, cx);
                                                        cx.stop_propagation();
                                                    }),
                                                )
                                                .child(ui_icon(UiIcon::X, 10.5, p.text_muted)),
                                        ),
                                ),
                        )
                        // Title + summary
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(11.5))
                                .font_weight(if item.unread {
                                    FontWeight::MEDIUM
                                } else {
                                    FontWeight::NORMAL
                                })
                                .text_color(if item.unread {
                                    p.text_primary
                                } else {
                                    p.text_secondary
                                })
                                .truncate()
                                .child(item.title.clone()),
                        )
                        .when(!item.summary.is_empty() && item.summary != item.title, |this| {
                            this.child(
                                div()
                                    .text_size(crate::theme::ui_px(10.5))
                                    .text_color(p.text_muted)
                                    .truncate()
                                    .child(item.summary.clone()),
                            )
                        })
                        // Bottom context line: Project · Session + open hint
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .justify_between()
                                .gap_1()
                                .pt_0p5()
                                .text_size(crate::theme::ui_px(10.0))
                                .text_color(p.text_muted)
                                .child(
                                    div()
                                        .flex()
                                        .items_center()
                                        .gap_1()
                                        .min_w_0()
                                        .flex_1()
                                        .child(ui_icon(UiIcon::Folder, 10.5, p.text_muted))
                                        .child(div().truncate().child(context_line)),
                                )
                                .child(
                                    div()
                                        .flex_shrink_0()
                                        .text_color(p.accent)
                                        .child("打开会话 ↗"),
                                ),
                        ),
                );
            }
        }

        div()
            .flex()
            .flex_col()
            .size_full()
            .child(header)
            .child(search_bar)
            .child(cat_bar)
            .child(list)
    }

    fn render_quick_commands_sidebar(&self, cx: &mut Context<Self>) -> gpui::Div {
        let p = self.palette;
        let cmds = self.prefs.quick_commands.clone();

        let mut list = div()
            .id("qc-sidebar-scroll")
            .flex()
            .flex_col()
            .flex_1()
            .min_h_0()
            .overflow_y_scroll()
            .px_2()
            .py_1p5()
            .gap_1();

        for (i, qc) in cmds.into_iter().enumerate() {
            let qc_run = qc.clone();
            list = list.child(
                div()
                    .id(("qcs-row", i))
                    .flex()
                    .items_center()
                    .justify_between()
                    .gap_1p5()
                    .p_2()
                    .rounded(px(6.0))
                    .bg(p.bg_shell_input)
                    .border_1()
                    .border_color(p.border)
                    .cursor(CursorStyle::PointingHand)
                    .hover(move |s| s.bg(p.bg_shell_hover))
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(move |app, _, window, cx| {
                            app.run_quick_command(&qc_run, window, cx);
                        }),
                    )
                    .child(
                        div()
                            .flex()
                            .flex_col()
                            .min_w_0()
                            .flex_1()
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(11.5))
                                    .font_weight(FontWeight::MEDIUM)
                                    .text_color(p.text_primary)
                                    .truncate()
                                    .child(format!("▷ {}", qc.label)),
                            )
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(10.0))
                                    .text_color(p.text_muted)
                                    .truncate()
                                    .child(qc.command),
                            ),
                    )
                    .child(
                        div()
                            .id(("qcs-del", i))
                            .px_1()
                            .rounded(px(4.0))
                            .text_size(crate::theme::ui_px(11.0))
                            .text_color(p.text_muted)
                            .hover(move |s| s.bg(p.danger_bg).text_color(p.danger))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(move |app, _, _, cx| {
                                    if let Some(qc) = app.prefs.quick_commands.get(i) {
                                        let lbl = qc.label.clone();
                                        app.open_confirm_delete_quick_command_modal(i, lbl, cx);
                                    }
                                    cx.stop_propagation();
                                }),
                            )
                            .child("×"),
                    ),
            );
        }

        div()
            .flex()
            .flex_col()
            .size_full()
            .child(
                div()
                    .flex()
                    .items_center()
                    .justify_between()
                    .px_2p5()
                    .py_2()
                    .border_b_1()
                    .border_color(p.border)
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(12.0))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(p.text_primary)
                            .child("快捷命令"),
                    )
                    .child(
                        div()
                            .id("qcs-add")
                            .px_1p5()
                            .py(px(2.0))
                            .rounded(px(4.0))
                            .bg(p.accent_bg)
                            .cursor(CursorStyle::PointingHand)
                            .text_size(crate::theme::ui_px(11.0))
                            .text_color(p.accent)
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, window, cx| {
                                    let pal = app.palette;
                                    let label_input = cx.new(|cx| {
                                        TextField::new("名称 (如 cargo test)", pal, cx)
                                    });
                                    let cmd_input = cx.new(|cx| {
                                        TextField::new("命令 (如 cargo test --all)", pal, cx)
                                    });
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
                            .child("+ 新增"),
                    ),
            )
            .child(list)
    }

    fn project_matches_filter(&self, root_path: &str, sessions: &[Session], query: &str) -> bool {
        if query.is_empty() {
            return true;
        }
        if root_path.to_lowercase().contains(query) {
            return true;
        }
        for s in sessions {
            if s.name.to_lowercase().contains(query)
                || s.id.to_lowercase().contains(query)
                || s.phase.to_lowercase().contains(query)
            {
                return true;
            }
            if s.id == self.active_session_id {
                if let Some(st) = &self.session_status {
                    if st.members.iter().any(|m| {
                        m.name.to_lowercase().contains(query)
                            || m.driver.to_lowercase().contains(query)
                            || m.branch_name.to_lowercase().contains(query)
                    }) {
                        return true;
                    }
                }
            }
        }
        false
    }

    pub(crate) fn is_member_local_pty_alive(
        &self,
        session_id: &str,
        member_name: &str,
        cx: &Context<Self>,
    ) -> bool {
        let local = self
            .session_tabs
            .get(session_id)
            .map(|set| {
                set.tabs.iter().any(|t| match &t.kind {
                    TabKind::AgentCli {
                        member_name: m,
                        terminal: Some(tv),
                        ..
                    } if m == member_name => {
                        !self.hibernated_tabs.contains(&t.id)
                            && tv.read(cx).session().is_alive()
                    }
                    _ => false,
                })
            })
            .unwrap_or(false);
        if local {
            return true;
        }
        let key = crate::terminal::pty_host::agent_logical_key(session_id, member_name);
        self.shared_live_ptys.contains_key(&key)
    }

    pub(crate) fn resolve_member_visual_status(
        &self,
        session_id: &str,
        member: &Member,
        has_tty: bool,
        cx: &Context<Self>,
    ) -> AgentVisualStatus {
        let (tab_phase, tab_unread) = self
            .session_tabs
            .get(session_id)
            .and_then(|set| {
                set.tabs.iter().find_map(|t| match &t.kind {
                    TabKind::AgentCli {
                        member_name: m,
                        terminal: Some(tv),
                        ..
                    } if m == &member.name => {
                        let phase = if self.hibernated_tabs.contains(&t.id) {
                            InteractiveTurnPhase::Idle
                        } else {
                            tv.read(cx).session().poll_agent_turn_snapshot().phase
                        };
                        Some((phase, self.unread_tab_ids.contains(&t.id)))
                    }
                    _ => None,
                })
            })
            .unwrap_or((InteractiveTurnPhase::Idle, false));
        let is_unread = tab_unread
            || self
                .unread_members
                .contains(&(session_id.to_string(), member.name.clone()));
        resolve_member_agent_visual_status(member, has_tty, tab_phase, is_unread)
    }

    pub(crate) fn resolve_mounted_agent_visual_status(
        &self,
        session_id: &str,
        tab_id: Option<u64>,
        is_alive: bool,
        cx: &Context<Self>,
    ) -> AgentVisualStatus {
        let Some(tid) = tab_id else {
            return if is_alive {
                AgentVisualStatus::LiveIdle
            } else {
                AgentVisualStatus::Idle
            };
        };
        let phase = self
            .session_tabs
            .get(session_id)
            .and_then(|set| set.tabs.iter().find(|t| t.id == tid))
            .and_then(|t| match &t.kind {
                TabKind::Shell { terminal, .. } if !self.hibernated_tabs.contains(&tid) => {
                    Some(terminal.read(cx).session().poll_agent_turn_snapshot().phase)
                }
                _ => None,
            })
            .unwrap_or(InteractiveTurnPhase::Idle);
        let is_unread = self.unread_tab_ids.contains(&tid);
        resolve_interactive_visual_status(is_alive, phase, is_unread)
    }
}

fn sidebar_dropdown_item(
    id: &'static str,
    icon: UiIcon,
    label: &'static str,
    fg: Hsla,
    p: ThemePalette,
    on_click: impl Fn(&gpui::MouseDownEvent, &mut Window, &mut gpui::App) + 'static,
) -> impl IntoElement {
    div()
        .id(id)
        .flex()
        .items_center()
        .gap_2()
        .px_2()
        .py_1p5()
        .rounded(px(5.0))
        .cursor(CursorStyle::PointingHand)
        .hover(move |s| s.bg(p.bg_hover))
        .on_mouse_down(MouseButton::Left, on_click)
        .child(ui_icon(icon, 14.0, p.text_muted))
        .child(div().text_size(crate::theme::ui_px(12.0)).text_color(fg).truncate().child(label))
}

fn short_phase(phase: &str) -> &'static str {
    match phase.to_uppercase().as_str() {
        "PLANNING" => "PLAN",
        "IMPLEMENTING" | "IMPL" => "IMPL",
        "REVIEWING" | "REVIEW" => "REV",
        "DONE" | "COMPLETED" => "DONE",
        "HUMAN_GATE" => "GATE",
        _ => "RUN",
    }
}

fn member_branch_label(member: &Member, sess: &Session) -> String {
    if !member.branch_name.trim().is_empty() {
        return member.branch_name.clone();
    }
    let dir = member.effective_work_dir(&sess.repo_root);
    if !dir.is_empty() && dir != sess.repo_root {
        return Path::new(&dir)
            .file_name()
            .map(|s| s.to_string_lossy().to_string())
            .unwrap_or_default();
    }
    String::new()
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum AgentVisualStatus {
    /// 回合执行中（动态旋转 Loading 圆环，琥珀黄）
    Working,
    /// 等待确认 / 权限审批 / 提问（橙色问号气泡）
    WaitingApproval,
    /// 回合执行完成 · 未阅读（翠绿色完成对勾圆标）
    DoneUnread,
    /// 回合执行完成 · 已阅读（柔和灰暗完成对勾圆标）
    DoneRead,
    /// 在线连接就绪 / 空闲交互终端（绿色实心圆点）
    LiveIdle,
    /// 未启动 / 已休眠 / 暂停（灰色空心圆环）
    Idle,
    /// 用户主动中断本轮执行（灰色停止圆标）
    Interrupted,
    /// 异常 / 失败（珊瑚红实心圆点）
    Error,
    /// 已退役（灰色短横线）
    Retired,
}

impl AgentVisualStatus {
    pub(crate) fn tooltip_label(self) -> &'static str {
        match self {
            Self::Working => "回合执行中",
            Self::WaitingApproval => "等待确认或输入",
            Self::DoneUnread => "回合执行完成 · 未阅读",
            Self::DoneRead => "回合执行完成 · 已阅读",
            Self::LiveIdle => "在线就绪",
            Self::Idle => "未启动 / 已休眠",
            Self::Interrupted => "本轮已中断",
            Self::Error => "执行异常",
            Self::Retired => "已退役",
        }
    }
}

pub(crate) fn resolve_interactive_visual_status(
    is_alive: bool,
    turn_phase: InteractiveTurnPhase,
    is_unread: bool,
) -> AgentVisualStatus {
    if !is_alive {
        return if is_unread {
            AgentVisualStatus::DoneUnread
        } else {
            AgentVisualStatus::Idle
        };
    }
    match turn_phase {
        InteractiveTurnPhase::Working => AgentVisualStatus::Working,
        InteractiveTurnPhase::WaitingApproval => AgentVisualStatus::WaitingApproval,
        InteractiveTurnPhase::Done => {
            if is_unread {
                AgentVisualStatus::DoneUnread
            } else {
                AgentVisualStatus::DoneRead
            }
        }
        InteractiveTurnPhase::Interrupted => AgentVisualStatus::Interrupted,
        InteractiveTurnPhase::Idle => {
            if is_unread {
                AgentVisualStatus::DoneUnread
            } else {
                AgentVisualStatus::LiveIdle
            }
        }
    }
}

pub(crate) fn resolve_member_agent_visual_status(
    member: &Member,
    has_tty: bool,
    turn_phase: InteractiveTurnPhase,
    is_unread: bool,
) -> AgentVisualStatus {
    if member.is_retired() {
        return AgentVisualStatus::Retired;
    }
    let state_lower = member.state.trim().to_ascii_lowercase();
    if member.is_abnormal() {
        return match state_lower.as_str() {
            "blocked" | "needs_human" => AgentVisualStatus::WaitingApproval,
            _ => AgentVisualStatus::Error,
        };
    }
    if matches!(state_lower.as_str(), "working" | "running")
        || turn_phase == InteractiveTurnPhase::Working
    {
        return AgentVisualStatus::Working;
    }
    if turn_phase == InteractiveTurnPhase::WaitingApproval {
        return AgentVisualStatus::WaitingApproval;
    }
    if is_unread {
        return AgentVisualStatus::DoneUnread;
    }
    if turn_phase == InteractiveTurnPhase::Done || state_lower == "done" {
        return AgentVisualStatus::DoneRead;
    }
    if turn_phase == InteractiveTurnPhase::Interrupted {
        return AgentVisualStatus::Interrupted;
    }
    if matches!(state_lower.as_str(), "hibernated" | "paused" | "offline") {
        return AgentVisualStatus::Idle;
    }
    if has_tty {
        AgentVisualStatus::LiveIdle
    } else {
        AgentVisualStatus::Idle
    }
}

pub(crate) fn render_agent_status_indicator(
    id: (&'static str, usize),
    status: AgentVisualStatus,
    spinner_frame: usize,
    p: &ThemePalette,
) -> gpui::Stateful<gpui::Div> {
    let approval_color = if p.is_dark { hex(0xfb923c) } else { hex(0xea580c) };
    let done_unread_color = if p.is_dark { hex(0x34d399) } else { hex(0x059669) };
    let done_read_color = p.text_muted.opacity(0.78);
    let slot = div()
        .id(id)
        .w(px(12.0))
        .h(px(12.0))
        .flex()
        .items_center()
        .justify_center()
        .flex_shrink_0()
        .tooltip(ui_tooltip(status.tooltip_label(), "", *p));

    match status {
        AgentVisualStatus::Working => {
            slot.child(ui_icon(spinner_frame_icon(spinner_frame), 11.5, p.warning))
        }
        AgentVisualStatus::WaitingApproval => {
            slot.child(ui_icon(UiIcon::MessageCircleQuestion, 11.5, approval_color))
        }
        AgentVisualStatus::DoneUnread => {
            slot.child(ui_icon(UiIcon::CircleCheck, 11.5, done_unread_color))
        }
        AgentVisualStatus::DoneRead => {
            slot.child(ui_icon(UiIcon::CircleCheck, 11.5, done_read_color))
        }
        AgentVisualStatus::LiveIdle => {
            slot.child(div().w(px(6.0)).h(px(6.0)).rounded_full().bg(p.success))
        }
        AgentVisualStatus::Idle => slot.child(
            div()
                .w(px(6.0))
                .h(px(6.0))
                .rounded_full()
                .border_1()
                .border_color(p.text_muted.opacity(0.65)),
        ),
        AgentVisualStatus::Interrupted => {
            slot.child(ui_icon(UiIcon::CircleStop, 11.5, p.text_muted))
        }
        AgentVisualStatus::Error => {
            slot.child(div().w(px(6.0)).h(px(6.0)).rounded_full().bg(p.danger))
        }
        AgentVisualStatus::Retired => {
            slot.child(div().w(px(6.0)).h(px(2.0)).rounded_full().bg(p.text_muted))
        }
    }
}

fn clean_mounted_agent_display_title(title: &str) -> String {
    let trimmed = title.trim();
    const BRAND_PREFIXES: &[&str] = &[
        "Antigravity · ",
        "Claude Code · ",
        "Claude · ",
        "Codex · ",
        "Gemini CLI · ",
        "Gemini · ",
        "Cursor · ",
        "Aider · ",
        "Grok · ",
        "OpenCode · ",
    ];
    for prefix in BRAND_PREFIXES {
        if let Some(rest) = trimmed.strip_prefix(prefix) {
            let clean = rest.trim();
            if !clean.is_empty() {
                return clean.to_string();
            }
        }
    }
    trimmed.to_string()
}

/// Orca-inspired vibrant jewel-tone project monogram palette (violet -> pink -> red -> orange -> amber -> emerald -> teal -> blue -> cyan).
const ORCA_PROJECT_BADGE_PALETTE: &[u32] = &[
    0x8b5cf6, // Violet
    0xec4899, // Pink
    0xef4444, // Red
    0xf97316, // Orange
    0xeab308, // Amber
    0x22c55e, // Emerald
    0x14b8a6, // Teal
    0x3b82f6, // Blue
    0x06b6d4, // Cyan
];

fn fnv1a_slot(key: &str) -> usize {
    let mut hash: u32 = 0x811c9dc5;
    for b in key.as_bytes() {
        hash ^= *b as u32;
        hash = hash.wrapping_mul(16_777_619);
    }
    (hash as usize) % ORCA_PROJECT_BADGE_PALETTE.len()
}

fn srgb_relative_luminance(rgb: [u8; 3]) -> f64 {
    let lin = |c: u8| -> f64 {
        let v = c as f64 / 255.0;
        if v <= 0.03928 {
            v / 12.92
        } else {
            ((v + 0.055) / 1.055).powf(2.4)
        }
    };
    0.2126 * lin(rgb[0]) + 0.7152 * lin(rgb[1]) + 0.0722 * lin(rgb[2])
}

fn wcag_contrast_ratio(a: [u8; 3], b: [u8; 3]) -> f64 {
    let la = srgb_relative_luminance(a);
    let lb = srgb_relative_luminance(b);
    let (hi, lo) = if la >= lb { (la, lb) } else { (lb, la) };
    (hi + 0.05) / (lo + 0.05)
}

fn mix_rgb(base: [u8; 3], target: [u8; 3], t: f64) -> [u8; 3] {
    [
        (base[0] as f64 + (target[0] as f64 - base[0] as f64) * t)
            .round()
            .clamp(0.0, 255.0) as u8,
        (base[1] as f64 + (target[1] as f64 - base[1] as f64) * t)
            .round()
            .clamp(0.0, 255.0) as u8,
        (base[2] as f64 + (target[2] as f64 - base[2] as f64) * t)
            .round()
            .clamp(0.0, 255.0) as u8,
    ]
}

fn rgb_alpha_to_hsla(rgb: [u8; 3], alpha: f32) -> Hsla {
    Rgba {
        r: rgb[0] as f32 / 255.0,
        g: rgb[1] as f32 / 255.0,
        b: rgb[2] as f32 / 255.0,
        a: alpha,
    }
    .into()
}

/// Computes Orca-style `(bg, fg, border)` and raw `(composited_bg_rgb, fg_rgb)` guaranteeing
/// WCAG contrast >= 6.0:1 against the sidebar surface (`#171717` dark / `#f5f5f5` light).
fn orca_badge_rgb_and_hsla(base_hex: u32, is_dark: bool) -> ((Hsla, Hsla, Hsla), ([u8; 3], [u8; 3])) {
    let base = [
        ((base_hex >> 16) & 0xff) as u8,
        ((base_hex >> 8) & 0xff) as u8,
        (base_hex & 0xff) as u8,
    ];
    let target = if is_dark { [255, 255, 255] } else { [0, 0, 0] };
    let surface = if is_dark { [23, 23, 23] } else { [245, 245, 245] };
    let bg_alpha: f64 = if is_dark { 0.20 } else { 0.16 };
    let border_alpha: f32 = if is_dark { 0.32 } else { 0.26 };

    let base_luma = srgb_relative_luminance(base);
    let tint_rgb = if (is_dark && base_luma < 0.06) || (!is_dark && base_luma > 0.85) {
        mix_rgb(base, target, 0.55)
    } else {
        base
    };
    let composited_bg = mix_rgb(surface, tint_rgb, bg_alpha);

    let mut mix_t = 0.55_f64;
    let mut fg_rgb = mix_rgb(base, target, mix_t);
    while mix_t < 1.0 && wcag_contrast_ratio(fg_rgb, composited_bg) < 6.0 {
        mix_t = (mix_t + 0.05).min(1.0);
        fg_rgb = mix_rgb(base, target, mix_t);
    }

    let bg = rgb_alpha_to_hsla(tint_rgb, bg_alpha as f32);
    let fg = rgb_alpha_to_hsla(fg_rgb, 1.0);
    let border = rgb_alpha_to_hsla(tint_rgb, border_alpha);
    ((bg, fg, border), (composited_bg, fg_rgb))
}

pub fn project_badge_style_for_slot(slot: usize, is_dark: bool) -> (Hsla, Hsla, Hsla) {
    let hex_color = ORCA_PROJECT_BADGE_PALETTE[slot % ORCA_PROJECT_BADGE_PALETTE.len()];
    orca_badge_rgb_and_hsla(hex_color, is_dark).0
}

fn split_monogram_words(folder_name: &str) -> Vec<Vec<char>> {
    const STOP_WORDS: &[&str] = &[
        "the", "a", "an", "of", "and", "js", "ts", "jsx", "tsx", "py", "rb", "rs", "go", "io",
        "com", "org", "net", "dev", "git", "app",
    ];
    let mut raw_words: Vec<String> = Vec::new();
    let mut cur = String::new();
    let mut prev: Option<char> = None;

    for ch in folder_name.chars() {
        if !ch.is_alphanumeric() {
            if !cur.is_empty() {
                raw_words.push(std::mem::take(&mut cur));
            }
            prev = None;
            continue;
        }
        if let Some(p) = prev {
            let camel_break = (p.is_lowercase() || p.is_ascii_digit()) && ch.is_uppercase();
            let digit_break =
                (p.is_alphabetic() && ch.is_ascii_digit()) || (p.is_ascii_digit() && ch.is_alphabetic());
            if (camel_break || digit_break) && !cur.is_empty() {
                raw_words.push(std::mem::take(&mut cur));
            }
        }
        cur.push(ch);
        prev = Some(ch);
    }
    if !cur.is_empty() {
        raw_words.push(cur);
    }

    let filtered: Vec<String> = raw_words
        .iter()
        .filter(|w| !STOP_WORDS.contains(&w.to_ascii_lowercase().as_str()))
        .cloned()
        .collect();
    let chosen = if filtered.is_empty() {
        raw_words
    } else {
        filtered
    };
    chosen
        .into_iter()
        .map(|w| w.chars().flat_map(|c| c.to_uppercase()).collect::<Vec<char>>())
        .filter(|v| !v.is_empty())
        .collect()
}

fn is_non_latin_letter(c: char) -> bool {
    !c.is_ascii() && c.is_alphabetic()
}

fn monogram_candidates(folder_name: &str) -> Vec<String> {
    let words = split_monogram_words(folder_name);
    if words.is_empty() {
        return vec!["HV".to_string()];
    }
    let first_word = &words[0];
    let first_char = first_word[0];
    if is_non_latin_letter(first_char) {
        return vec![first_char.to_string()];
    }

    let mut cands: Vec<String> = Vec::new();
    let mut push_unique = |s: String| {
        if !s.is_empty() && !cands.contains(&s) {
            cands.push(s);
        }
    };

    // 1. Multi-word initials (first + each subsequent word initial)
    for w in words.iter().skip(1) {
        if !is_non_latin_letter(w[0]) {
            push_unique(format!("{}{}", first_char, w[0]));
        }
    }
    // 2. First two chars of first word
    if first_word.len() >= 2 && !is_non_latin_letter(first_word[1]) {
        push_unique(format!("{}{}", first_char, first_word[1]));
    }
    // 3. First char + consonant in first word
    for &c in first_word.iter().skip(1) {
        if c.is_ascii_alphabetic() && !matches!(c, 'A' | 'E' | 'I' | 'O' | 'U' | 'Y') {
            push_unique(format!("{first_char}{c}"));
        }
    }
    // 4. First char + any subsequent char in first word
    for &c in first_word.iter().skip(1) {
        if !is_non_latin_letter(c) {
            push_unique(format!("{first_char}{c}"));
        }
    }
    // 5. Subsequent word two-letter prefix
    for w in words.iter().skip(1) {
        if w.len() >= 2 && !is_non_latin_letter(w[0]) && !is_non_latin_letter(w[1]) {
            push_unique(format!("{}{}", w[0], w[1]));
        }
    }
    push_unique(project_badge_letters(folder_name));
    cands
}

/// Assigns collision-free Orca-style 2-letter monograms and distinct jewel-tone colors across all projects.
pub fn resolve_project_badge_map(
    projects: &[(String, String)],
    is_dark: bool,
) -> HashMap<String, (String, Hsla, Hsla, Hsla)> {
    let mut sorted: Vec<(&String, &String)> = projects.iter().map(|(r, n)| (r, n)).collect();
    sorted.sort_by(|a, b| a.0.cmp(b.0));

    let mut used_letters: HashSet<String> = HashSet::new();
    let mut out = HashMap::with_capacity(sorted.len());

    for (idx, (root, display_name)) in sorted.into_iter().enumerate() {
        let cands = monogram_candidates(display_name);
        let letters = cands
            .iter()
            .find(|c| !used_letters.contains(c.as_str()))
            .cloned()
            .unwrap_or_else(|| cands.into_iter().next().unwrap_or_else(|| "HV".to_string()));
        used_letters.insert(letters.clone());
        let (bg, fg, border) = project_badge_style_for_slot(idx, is_dark);
        out.insert(root.clone(), (letters, bg, fg, border));
    }
    out
}

/// Generates a deterministic 2-letter uppercase project badge (e.g. `hive-core` -> `HC`, `acme-web` -> `AW`).
pub fn project_badge_letters(folder_name: &str) -> String {
    let tokens: Vec<&str> = folder_name
        .split(|c: char| !c.is_alphanumeric())
        .filter(|s| !s.is_empty())
        .collect();
    if tokens.len() >= 2 {
        let a = tokens[0].chars().next().unwrap_or('H');
        let b = tokens[1].chars().next().unwrap_or('V');
        return format!("{}{}", a.to_ascii_uppercase(), b.to_ascii_uppercase());
    }
    let chars: Vec<char> = folder_name
        .chars()
        .filter(|c| c.is_alphanumeric())
        .collect();
    match chars.len() {
        0 => "HV".to_string(),
        1 => format!("{}{}", chars[0].to_ascii_uppercase(), chars[0].to_ascii_uppercase()),
        _ => format!(
            "{}{}",
            chars[0].to_ascii_uppercase(),
            chars[1].to_ascii_uppercase()
        ),
    }
}

/// Orca-inspired colorful badge fill & WCAG-checked foreground for a standalone project path.
pub fn project_badge_colors(path: &str, is_dark: bool) -> (Hsla, Hsla) {
    let (bg, fg, _border) = project_badge_style_for_slot(fnv1a_slot(path), is_dark);
    (bg, fg)
}

/// Formats compact relative age (`刚刚`, `5分钟`, `19小时`, `3天`).
pub fn format_compact_age(ts: i64, now_ts: i64) -> String {
    if ts <= 0 {
        return String::new();
    }
    let diff = (now_ts - ts).max(0);
    if diff < 60 {
        "刚刚".to_string()
    } else if diff < 3600 {
        format!("{}分钟", diff / 60)
    } else if diff < 86_400 {
        format!("{}小时", diff / 3600)
    } else {
        format!("{}天", diff / 86_400)
    }
}

/// Extracts a compact basename for member `primary_repo` sidebar badges.
pub fn compact_repo_basename(raw: &str) -> String {
    let trimmed = raw.trim().trim_end_matches(['/', '\\']);
    if trimmed.is_empty() {
        return String::new();
    }
    Path::new(trimmed)
        .file_name()
        .map(|s| s.to_string_lossy().to_string())
        .filter(|s| !s.is_empty())
        .unwrap_or_else(|| trimmed.to_string())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_compact_repo_basename() {
        assert_eq!(compact_repo_basename(""), "");
        assert_eq!(compact_repo_basename("   "), "");
        assert_eq!(compact_repo_basename("api-py"), "api-py");
        assert_eq!(compact_repo_basename("/Users/dev/ws/api-py/"), "api-py");
    }

    #[test]
    fn test_project_badge_letters_and_deterministic_color() {
        assert_eq!(project_badge_letters("hive-core"), "HC");
        assert_eq!(project_badge_letters("acme-web"), "AW");
        assert_eq!(project_badge_letters("demo_root"), "DR");
        assert_eq!(project_badge_letters("hive"), "HI");
        assert_eq!(project_badge_letters(""), "HV");

        let c1 = project_badge_colors("/tmp/hive-core", true);
        let c2 = project_badge_colors("/tmp/hive-core", true);
        assert_eq!(c1.0, c2.0);
        assert_eq!(c1.1, c2.1);

        // Verify every Orca badge palette slot satisfies WCAG >= 6.0:1 contrast in dark & light modes.
        for &hex_color in ORCA_PROJECT_BADGE_PALETTE {
            for is_dark in [true, false] {
                let (_, (bg_rgb, fg_rgb)) = orca_badge_rgb_and_hsla(hex_color, is_dark);
                let ratio = wcag_contrast_ratio(fg_rgb, bg_rgb);
                assert!(
                    ratio >= 6.0,
                    "badge #{hex_color:06x} (is_dark={is_dark}) contrast {ratio:.2} < 6.0"
                );
            }
        }

        // Verify sibling projects with colliding initials get unique monograms and distinct colors.
        let projects = vec![
            ("/ws/skj-server".to_string(), "skj-server".to_string()),
            ("/ws/skj-sketchlex".to_string(), "skj-sketchlex".to_string()),
            ("/ws/loopi-cover".to_string(), "loopi-cover".to_string()),
        ];
        let map = resolve_project_badge_map(&projects, true);
        let a = map.get("/ws/skj-server").unwrap();
        let b = map.get("/ws/skj-sketchlex").unwrap();
        let c = map.get("/ws/loopi-cover").unwrap();
        assert_ne!(a.0, b.0, "colliding sibling monograms must disambiguate");
        assert_ne!(a.1, b.1, "sibling projects must receive distinct colors");
        assert_ne!(b.1, c.1);
        assert_eq!(c.0, "LC");
    }

    #[test]
    fn test_format_compact_age() {
        let now = 1_700_000_000;
        assert_eq!(format_compact_age(0, now), "");
        assert_eq!(format_compact_age(now - 20, now), "刚刚");
        assert_eq!(format_compact_age(now - 300, now), "5分钟");
        assert_eq!(format_compact_age(now - 19 * 3600, now), "19小时");
        assert_eq!(format_compact_age(now - 3 * 86_400, now), "3天");
    }

    #[test]
    fn test_agent_visual_status_resolution() {
        assert_eq!(
            resolve_interactive_visual_status(true, InteractiveTurnPhase::Working, false),
            AgentVisualStatus::Working
        );
        assert_eq!(
            resolve_interactive_visual_status(true, InteractiveTurnPhase::WaitingApproval, false),
            AgentVisualStatus::WaitingApproval
        );
        assert_eq!(
            resolve_interactive_visual_status(true, InteractiveTurnPhase::Done, true),
            AgentVisualStatus::DoneUnread
        );
        assert_eq!(
            resolve_interactive_visual_status(true, InteractiveTurnPhase::Done, false),
            AgentVisualStatus::DoneRead
        );
        assert_eq!(
            resolve_interactive_visual_status(true, InteractiveTurnPhase::Interrupted, false),
            AgentVisualStatus::Interrupted
        );
        assert_eq!(
            resolve_interactive_visual_status(true, InteractiveTurnPhase::Idle, false),
            AgentVisualStatus::LiveIdle
        );
        assert_eq!(
            resolve_interactive_visual_status(false, InteractiveTurnPhase::Idle, false),
            AgentVisualStatus::Idle
        );

        let mut m: Member = serde_json::from_str(
            r#"{"session_id":"s1","name":"agy","role":"coordinator","driver":"agy","state":"waiting","live_terminals":1}"#,
        )
        .unwrap();
        assert_eq!(
            resolve_member_agent_visual_status(&m, true, InteractiveTurnPhase::Working, false),
            AgentVisualStatus::Working
        );
        assert_eq!(
            resolve_member_agent_visual_status(&m, true, InteractiveTurnPhase::Done, true),
            AgentVisualStatus::DoneUnread
        );
        assert_eq!(
            resolve_member_agent_visual_status(&m, true, InteractiveTurnPhase::Done, false),
            AgentVisualStatus::DoneRead
        );
        m.state = "blocked".into();
        assert_eq!(
            resolve_member_agent_visual_status(&m, true, InteractiveTurnPhase::Idle, false),
            AgentVisualStatus::WaitingApproval
        );
        m.state = "failed".into();
        assert_eq!(
            resolve_member_agent_visual_status(&m, true, InteractiveTurnPhase::Idle, false),
            AgentVisualStatus::Error
        );
        m.state = "retired".into();
        assert_eq!(
            resolve_member_agent_visual_status(&m, false, InteractiveTurnPhase::Idle, false),
            AgentVisualStatus::Retired
        );
    }
}
