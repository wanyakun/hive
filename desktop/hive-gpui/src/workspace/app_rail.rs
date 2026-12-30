use gpui::{Context, CursorStyle, IntoElement, MouseButton, Window, div, prelude::*, px};

use crate::icons::{UiIcon, ui_icon, ui_tooltip};
use crate::models::NavRailMode;
use crate::workspace::{APP_RAIL_WIDTH, WorkspaceApp};

impl WorkspaceApp {
    /// Leftmost 38px vertical activity rail with uniform 16px monochrome vector icons:
    /// Top: Workspace / Inbox (with unread & abnormal badge) / Quick Commands;
    /// Bottom-left corner: Settings (`⌘,`) icon button only.
    pub fn render_app_rail(
        &mut self,
        _window: &mut Window,
        cx: &mut Context<Self>,
    ) -> impl IntoElement {
        let p = self.palette;
        let active_mode = if self.settings_open {
            Some(NavRailMode::Settings)
        } else if self.left_collapsed {
            None
        } else {
            Some(self.nav_rail)
        };

        let inbox_badge_count = self.compute_inbox_badge_count();

        div()
            .flex()
            .flex_col()
            .items_center()
            .justify_between()
            .w(px(APP_RAIL_WIDTH))
            .min_w(px(APP_RAIL_WIDTH))
            .h_full()
            .py_1p5()
            .bg(p.bg_shell)
            .border_r_1()
            .border_color(p.border_panel)
            // Top section: Workspace & Activity Inbox
            .child(
                div()
                    .flex()
                    .flex_col()
                    .items_center()
                    .gap_1()
                    .w_full()
                    .child(rail_icon_button(
                        "rail-workspace",
                        UiIcon::FolderTree,
                        "工作区",
                        "⌘1",
                        active_mode == Some(NavRailMode::Workspace),
                        0,
                        p,
                        cx.listener(|app, _, _, cx| {
                            app.set_nav_rail(NavRailMode::Workspace, cx);
                        }),
                    ))
                    .child(rail_icon_button(
                        "rail-inbox",
                        UiIcon::Bell,
                        "活动与通知",
                        "⌘2",
                        active_mode == Some(NavRailMode::Inbox),
                        inbox_badge_count,
                        p,
                        cx.listener(|app, _, _, cx| {
                            app.set_nav_rail(NavRailMode::Inbox, cx);
                        }),
                    )),
            )
            // Bottom-left corner: Settings icon button ONLY (⌘,)
            .child(
                div()
                    .flex()
                    .flex_col()
                    .items_center()
                    .w_full()
                    .child(rail_icon_button(
                        "rail-settings",
                        UiIcon::Settings,
                        "设置",
                        "⌘,",
                        active_mode == Some(NavRailMode::Settings),
                        0,
                        p,
                        cx.listener(|app, _, _, cx| {
                            if app.settings_open {
                                app.close_settings(cx);
                            } else {
                                app.open_settings(None, cx);
                            }
                        }),
                    )),
            )
    }

    pub fn compute_inbox_badge_count(&self) -> usize {
        let unread_activity = self.activity_items.iter().filter(|it| it.unread).count();
        if unread_activity > 0 || self.member_states_seeded {
            return unread_activity;
        }
        let mut count = 0usize;
        if let Some(st) = &self.session_status {
            for m in &st.members {
                if !m.is_retired() && m.is_abnormal() {
                    count += 1;
                }
            }
        }
        count
    }
}

#[allow(clippy::too_many_arguments)]
fn rail_icon_button(
    id: &'static str,
    icon: UiIcon,
    tooltip_title: &'static str,
    tooltip_shortcut: &'static str,
    active: bool,
    badge_count: usize,
    p: crate::theme::ThemePalette,
    on_click: impl Fn(&gpui::MouseDownEvent, &mut Window, &mut gpui::App) + 'static,
) -> impl IntoElement {
    let icon_color = if active { p.text_primary } else { p.text_muted };
    div()
        .id(id)
        .relative()
        .flex()
        .items_center()
        .justify_center()
        .w_full()
        .h(px(34.0))
        .cursor(CursorStyle::PointingHand)
        .tooltip(ui_tooltip(tooltip_title, tooltip_shortcut, p))
        .on_mouse_down(MouseButton::Left, on_click)
        // Left 2px active accent indicator bar
        .when(active, |this| {
            this.child(
                div()
                    .absolute()
                    .left_0()
                    .top(px(7.0))
                    .w(px(2.0))
                    .h(px(20.0))
                    .rounded_r(px(2.0))
                    .bg(p.accent),
            )
        })
        .child(
            div()
                .relative()
                .flex()
                .items_center()
                .justify_center()
                .w(px(28.0))
                .h(px(28.0))
                .rounded(px(6.0))
                .bg(if active {
                    p.bg_shell_active
                } else {
                    gpui::transparent_black()
                })
                .hover(move |s| s.bg(p.bg_shell_hover))
                .child(ui_icon(icon, 16.0, icon_color))
                .when(badge_count > 0, |this| {
                    this.child(
                        div()
                            .absolute()
                            .top(px(2.0))
                            .right(px(2.0))
                            .w(px(6.0))
                            .h(px(6.0))
                            .rounded_full()
                            .bg(p.info),
                    )
                }),
        )
}
