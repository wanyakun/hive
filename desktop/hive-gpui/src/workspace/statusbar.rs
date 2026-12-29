use std::path::Path;

use gpui::{
    Context, CursorStyle, FontWeight, IntoElement, MouseButton, SharedString, Window, div,
    prelude::*, px, relative,
};

use crate::icons::{UiIcon, agent_brand_icon, ui_icon, ui_tooltip};
use crate::workspace::{
    RightInspectorTab, STATUSBAR_HEIGHT, TabKind, WorkspaceApp, format_relative_ts,
};

impl WorkspaceApp {
    /// Bottom 24px high-density global status bar:
    /// Left: `● hived` connection state + active/working member summary + write lock holder
    /// Center: Active Tab / member `Model · Worktree Path · Git Branch · Session ID`
    /// Right: Git change counters (`+~?`) + listening ports + live terminals + LLM used quota indicator.
    pub fn render_statusbar(
        &mut self,
        _window: &mut Window,
        cx: &mut Context<Self>,
    ) -> impl IntoElement {
        let p = self.palette;

        // Left segment stats
        let (active_members, working_members) = self
            .session_status
            .as_ref()
            .map(|st| {
                let active = st.members.iter().filter(|m| !m.is_retired()).count();
                let working = st
                    .members
                    .iter()
                    .filter(|m| !m.is_retired() && m.state.eq_ignore_ascii_case("working"))
                    .count();
                (active, working)
            })
            .unwrap_or((0, 0));

        let lock_owner = self
            .session_status
            .as_ref()
            .map(|s| s.lease.owner_member.trim().to_string())
            .filter(|s| !s.is_empty())
            .or_else(|| {
                self.active_session()
                    .map(|s| s.lock_owner.trim().to_string())
                    .filter(|s| !s.is_empty())
            });

        // Center segment: Model · Worktree Path · Git Branch · Session ID
        let active_tab_key = self.active_tab_key();
        let active_tab = self
            .session_tabs
            .get(&active_tab_key)
            .and_then(|s| s.active_tab());

        let model_label = match active_tab.map(|t| &t.kind) {
            Some(TabKind::AgentCli { member_name, .. }) => self
                .session_status
                .as_ref()
                .and_then(|st| st.members.iter().find(|m| &m.name == member_name))
                .map(format_member_driver_model)
                .unwrap_or_else(|| format!("@{member_name}")),
            Some(TabKind::Shell {
                agent_driver: Some(drv),
                ..
            }) => crate::agent_catalog::agent_display_name(drv),
            Some(TabKind::Shell {
                agent_driver: None, ..
            }) => "Shell".to_string(),
            Some(TabKind::FilePreview { rel_path, .. }) => format!("File · {rel_path}"),
            Some(TabKind::Diff { rel_path, .. }) => format!("Diff · {rel_path}"),
            Some(TabKind::Web { is_pdf, .. }) => {
                if *is_pdf {
                    "PDF".to_string()
                } else {
                    "Web".to_string()
                }
            }
            None => self
                .active_member()
                .map(format_member_driver_model)
                .unwrap_or_else(|| "Idle".to_string()),
        };

        let raw_work_dir = match active_tab.map(|t| &t.kind) {
            Some(TabKind::Shell { work_dir, .. }) if !work_dir.is_empty() => work_dir.clone(),
            Some(TabKind::Diff { work_dir, .. }) if !work_dir.is_empty() => work_dir.clone(),
            Some(TabKind::FilePreview { root_dir, .. }) if !root_dir.is_empty() => root_dir.clone(),
            _ => {
                if !self.git_context.work_dir.is_empty() {
                    self.git_context.work_dir.clone()
                } else {
                    self.current_work_dir()
                }
            }
        };
        let display_path = compact_home_path(&raw_work_dir);

        let git_branch = if self.git_context.is_git && !self.git_context.branch.is_empty() {
            if self.git_context.sub_repos.is_empty() {
                self.git_context.branch.clone()
            } else {
                format!(
                    "{} (+{}仓)",
                    self.git_context.branch,
                    self.git_context.sub_repos.len()
                )
            }
        } else if !self.git_context.sub_repos.is_empty() {
            let unique_branches: std::collections::HashSet<&str> = self
                .git_context
                .sub_repos
                .iter()
                .map(|r| r.branch.as_str())
                .filter(|b| !b.is_empty())
                .collect();
            if unique_branches.len() == 1 {
                let b = unique_branches.into_iter().next().unwrap_or("");
                format!("{b} ({}仓)", self.git_context.sub_repos.len())
            } else {
                format!("多仓 ({})", self.git_context.sub_repos.len())
            }
        } else {
            "-".to_string()
        };

        let session_label = if !self.active_session_id.is_empty() {
            self.active_session_id.clone()
        } else {
            "-".to_string()
        };

        let center_summary = format!(
            "{model_label}  ·  {display_path}  ·  Git {git_branch}  ·  {session_label}"
        );

        // Right segment stats
        let (staged, modified, untracked, ahead, behind) = self.git_context.aggregated_counts();
        let port_count = self.listening_ports.len();
        let term_count = self
            .session_tabs
            .get(&active_tab_key)
            .map(|set| {
                set.tabs
                    .iter()
                    .filter(|t| {
                        matches!(
                            &t.kind,
                            TabKind::Shell { .. }
                                | TabKind::AgentCli {
                                    terminal: Some(_),
                                    ..
                                }
                        )
                    })
                    .count()
            })
            .unwrap_or(0);
        let hibernated_count = self.hibernated_tabs.len();

        // Always display the 3 core models with official brand icons + used percentage:
        // Antigravity, Codex, Claude Code
        let find_pct = |id: &str| -> Option<u8> {
            self.llm_quota
                .providers
                .iter()
                .find(|pq| pq.id == id)
                .and_then(|pq| pq.primary_used_pct)
        };
        let core_quotas: [(&'static str, &'static str, Option<u8>); 3] = [
            ("Antigravity", "agy", find_pct("agy")),
            ("Codex", "codex", find_pct("codex")),
            ("Claude Code", "claude", find_pct("claude")),
        ];
        let quota_open = self.quota_popover_open;
        let quota_loading = self.llm_quota.loading;
        let fmt_pct = |opt: Option<u8>| {
            opt.map(|v| format!("{v}%"))
                .unwrap_or_else(|| "--".to_string())
        };
        let quota_tip = format!(
            "大模型已用周额度 · Antigravity {} · Codex {} · Claude Code {}（点击展开详情）",
            fmt_pct(core_quotas[0].2),
            fmt_pct(core_quotas[1].2),
            fmt_pct(core_quotas[2].2),
        );

        div()
            .flex()
            .items_center()
            .justify_between()
            .gap_3()
            .w_full()
            .h(px(STATUSBAR_HEIGHT))
            .min_h(px(STATUSBAR_HEIGHT))
            .px_2p5()
            .bg(p.bg_sidebar)
            .border_t_1()
            .border_color(p.border)
            .text_size(crate::theme::ui_px(11.0))
            .text_color(p.text_muted)
            // Left: daemon connection + active members + run status + write lock
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_2()
                    .flex_shrink_0()
                    .child(
                        div()
                            .id("sb-daemon")
                            .flex()
                            .items_center()
                            .gap_1()
                            .px_1()
                            .rounded(px(3.0))
                            .cursor(CursorStyle::PointingHand)
                            .tooltip(ui_tooltip("点击刷新 hived 守护进程与协作状态", "", p))
                            .hover(move |s| s.bg(p.bg_hover).text_color(p.text_primary))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.refresh_all(cx);
                                    app.set_toast("已刷新 hived 连接与会话状态", false, cx);
                                }),
                            )
                            .child(
                                div()
                                    .w(px(6.0))
                                    .h(px(6.0))
                                    .rounded_full()
                                    .bg(if self.daemon_online {
                                        p.success
                                    } else {
                                        p.danger
                                    }),
                            )
                            .child(
                                div()
                                    .text_color(if self.daemon_online {
                                        p.text_secondary
                                    } else {
                                        p.danger
                                    })
                                    .child(if self.daemon_online {
                                        "hived"
                                    } else {
                                        "hived 离线"
                                    }),
                            ),
                    )
                    .child(
                        div()
                            .text_color(p.text_muted)
                            .child(format!("活跃 {active_members}")),
                    )
                    .when(working_members > 0, |this| {
                        this.child(
                            div()
                                .text_color(p.warning)
                                .child(format!("运行中 {working_members}")),
                        )
                    })
                    .when_some(lock_owner, |this, owner| {
                        this.child(
                            div()
                                .id("sb-lock-jump")
                                .flex()
                                .items_center()
                                .gap_1()
                                .px_1()
                                .rounded(px(3.0))
                                .cursor(CursorStyle::PointingHand)
                                .tooltip(ui_tooltip("当前代码写锁归属，点击查看看板与交锁", "", p))
                                .text_color(p.text_secondary)
                                .hover(move |s| s.bg(p.bg_hover).text_color(p.text_primary))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|app, _, _, cx| {
                                        app.right_collapsed = false;
                                        app.right_tab = RightInspectorTab::BoardPlan;
                                        app.save_prefs();
                                        cx.notify();
                                    }),
                                )
                                .child(ui_icon(UiIcon::Lock, 11.5, p.text_muted))
                                .child(format!("@{owner}")),
                        )
                    }),
            )
            // Center: Model · Worktree Path · Git Branch · Session ID
            .child(
                div()
                    .flex_1()
                    .min_w_0()
                    .flex()
                    .items_center()
                    .justify_center()
                    .child(
                        div()
                            .font_family(SharedString::from("Menlo"))
                            .text_size(crate::theme::ui_px(10.5))
                            .text_color(p.text_secondary)
                            .truncate()
                            .child(center_summary),
                    ),
            )
            // Right: Git changes (+~?) + Ports N + Terminals N + LLM Quota
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_2()
                    .flex_shrink_0()
                    .when(self.git_context.has_any_git(), |this| {
                        this.child(
                            div()
                                .id("sb-git-jump")
                                .flex()
                                .items_center()
                                .gap_1()
                                .px_1()
                                .rounded(px(3.0))
                                .cursor(CursorStyle::PointingHand)
                                .tooltip(ui_tooltip("源码控制变更与同步状态", "⇧⌘2", p))
                                .hover(move |s| s.bg(p.bg_hover))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|app, _, _, cx| {
                                        app.right_collapsed = false;
                                        app.right_tab = RightInspectorTab::SourceControl;
                                        app.refresh_git_context_now(cx);
                                        app.save_prefs();
                                        cx.notify();
                                    }),
                                )
                                .when(ahead > 0, |this| {
                                    this.child(
                                        div()
                                            .text_color(p.accent)
                                            .child(format!("↑{ahead}")),
                                    )
                                })
                                .when(behind > 0, |this| {
                                    this.child(
                                        div()
                                            .text_color(p.warning)
                                            .child(format!("↓{behind}")),
                                    )
                                })
                                .child(
                                    div()
                                        .text_color(if staged > 0 { p.success } else { p.text_muted })
                                        .child(format!("+{staged}")),
                                )
                                .child(
                                    div()
                                        .text_color(if modified > 0 {
                                            p.warning
                                        } else {
                                            p.text_muted
                                        })
                                        .child(format!("~{modified}")),
                                )
                                .child(
                                    div()
                                        .text_color(if untracked > 0 {
                                            p.info
                                        } else {
                                            p.text_muted
                                        })
                                        .child(format!("?{untracked}")),
                                ),
                        )
                    })
                    .child(
                        div()
                            .id("sb-ports-jump")
                            .flex()
                            .items_center()
                            .gap_1()
                            .px_1()
                            .rounded(px(3.0))
                            .cursor(CursorStyle::PointingHand)
                            .tooltip(ui_tooltip("查看本机监听端口与实时动态", "⇧⌘5", p))
                            .text_color(if port_count > 0 {
                                p.text_secondary
                            } else {
                                p.text_muted
                            })
                            .hover(move |s| s.bg(p.bg_hover).text_color(p.text_primary))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.right_collapsed = false;
                                    app.right_tab = RightInspectorTab::PortsLive;
                                    app.refresh_listening_ports(cx);
                                    app.save_prefs();
                                    cx.notify();
                                }),
                            )
                            .child(ui_icon(UiIcon::Plug, 12.0, p.text_muted))
                            .child(format!("{port_count}")),
                    )
                    .child(
                        div()
                            .id("sb-terms-jump")
                            .flex()
                            .items_center()
                            .gap_1()
                            .px_1()
                            .rounded(px(3.0))
                            .cursor(CursorStyle::PointingHand)
                            .tooltip(ui_tooltip("打开或聚焦 Shell 终端", "⌘T", p))
                            .text_color(p.text_secondary)
                            .hover(move |s| s.bg(p.bg_hover).text_color(p.text_primary))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, window, cx| {
                                    let key = app.active_tab_key();
                                    let existing_shell = app.session_tabs.get(&key).and_then(|s| {
                                        s.tabs
                                            .iter()
                                            .position(|t| matches!(t.kind, TabKind::Shell { .. }))
                                    });
                                    if let Some(idx) = existing_shell {
                                        app.activate_tab(idx, window, cx);
                                    } else {
                                        app.open_shell_tab(None, None, window, cx);
                                    }
                                }),
                            )
                            .child(ui_icon(UiIcon::Terminal, 12.0, p.text_muted))
                            .child(format!("{term_count}"))
                            .when(hibernated_count > 0, |this| {
                                this.child(ui_icon(UiIcon::Moon, 11.0, p.text_muted))
                                    .child(format!("{hibernated_count}"))
                            }),
                    )
                    .child(div().w(px(1.0)).h(px(12.0)).bg(p.border_strong))
                    // LLM used quota indicator: Antigravity / Codex / Claude Code official icons + %
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .gap_0p5()
                            .child({
                                let mut strip = div()
                                    .id("sb-llm-quota")
                                    .flex()
                                    .items_center()
                                    .gap_1p5()
                                    .px_1p5()
                                    .py(px(1.0))
                                    .rounded(px(4.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .tooltip(ui_tooltip(quota_tip, "", p))
                                    .bg(if quota_open {
                                        p.bg_active
                                    } else {
                                        gpui::transparent_black()
                                    })
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| {
                                            app.quota_popover_open = !app.quota_popover_open;
                                            if app.quota_popover_open {
                                                app.webview_host.borrow_mut().hide();
                                                if app.llm_quota.providers.is_empty() {
                                                    app.refresh_llm_quotas_async(cx);
                                                }
                                            }
                                            cx.notify();
                                            cx.stop_propagation();
                                        }),
                                    )
                                    .child(
                                        div()
                                            .text_color(p.text_muted)
                                            .child(if quota_loading { "额度…" } else { "已用" }),
                                    );
                                for (_name, drv_id, pct_opt) in core_quotas {
                                    let (txt, fg) = match pct_opt {
                                        Some(pct) => {
                                            let c = if pct >= 90 {
                                                p.danger
                                            } else if pct >= 75 {
                                                p.warning
                                            } else {
                                                p.text_secondary
                                            };
                                            (format!("{pct}%"), c)
                                        }
                                        None => ("--".to_string(), p.text_muted),
                                    };
                                    strip = strip.child(
                                        div()
                                            .flex()
                                            .items_center()
                                            .gap(px(3.0))
                                            .child(agent_brand_icon(
                                                drv_id,
                                                13.0,
                                                if pct_opt.is_some() {
                                                    p.text_primary
                                                } else {
                                                    p.text_muted
                                                },
                                            ))
                                            .child(div().text_color(fg).child(txt)),
                                    );
                                }
                                strip
                            })
                            .child(
                                div()
                                    .id("sb-llm-quota-refresh")
                                    .flex()
                                    .items_center()
                                    .justify_center()
                                    .w(px(18.0))
                                    .h(px(18.0))
                                    .rounded(px(4.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .tooltip(ui_tooltip("立即刷新大模型额度", "", p))
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| {
                                            app.refresh_llm_quotas_async(cx);
                                            cx.stop_propagation();
                                        }),
                                    )
                                    .child(ui_icon(UiIcon::RefreshCw, 11.0, p.text_muted)),
                            ),
                    ),
            )
    }

    /// Bottom-right floating popover displaying detailed LLM quota progress bars per provider/window.
    pub fn render_quota_popover(&self, cx: &mut Context<Self>) -> impl IntoElement {
        let p = self.palette;
        let updated_label = if self.llm_quota.updated_at > 0 {
            format!("更新于 {}", format_relative_ts(self.llm_quota.updated_at))
        } else if self.llm_quota.loading {
            "正在查询…".to_string()
        } else {
            "尚未查询".to_string()
        };

        let mut body = div().flex().flex_col().gap_2p5();
        if self.llm_quota.providers.is_empty() {
            body = body.child(
                div()
                    .py_2()
                    .text_size(crate::theme::ui_px(12.0))
                    .text_color(p.text_muted)
                    .child(if self.llm_quota.loading {
                        "正在查询本地已安装的模型额度..."
                    } else {
                        "未检测到本地大模型 CLI（agy / codex / claude）"
                    }),
            );
        } else {
            for prov in &self.llm_quota.providers {
                let mut card = div()
                    .flex()
                    .flex_col()
                    .gap_1p5()
                    .p_2p5()
                    .rounded(px(6.0))
                    .bg(p.bg_sidebar)
                    .border_1()
                    .border_color(p.border)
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
                                    .gap_1p5()
                                    .min_w_0()
                                    .child(agent_brand_icon(prov.id, 15.0, p.text_primary))
                                    .child(
                                        div()
                                            .text_size(crate::theme::ui_px(12.0))
                                            .font_weight(FontWeight::SEMIBOLD)
                                            .text_color(p.text_primary)
                                            .child(prov.name),
                                    ),
                            )
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(10.5))
                                    .text_color(p.text_muted)
                                    .truncate()
                                    .child(if !prov.account.is_empty() {
                                        prov.account.clone()
                                    } else {
                                        prov.note.clone()
                                    }),
                            ),
                    )
                    .when(!prov.account.is_empty() && !prov.note.is_empty(), |this| {
                        this.child(
                            div()
                                .text_size(crate::theme::ui_px(10.0))
                                .text_color(p.text_muted)
                                .child(prov.note.clone()),
                        )
                    });

                if prov.windows.is_empty() {
                    card = card.child(
                        div()
                            .text_size(crate::theme::ui_px(11.0))
                            .text_color(p.text_muted)
                            .child("暂无窗口配额详情"),
                    );
                } else {
                    for win in &prov.windows {
                        let pct_int = win.used_pct.round().clamp(0.0, 100.0) as u8;
                        let ratio = (win.used_pct / 100.0).clamp(0.0, 1.0);
                        let bar_color = if pct_int >= 85 {
                            p.danger
                        } else if pct_int >= 65 {
                            p.warning
                        } else {
                            p.accent
                        };
                        let pct_color = if pct_int >= 85 {
                            p.danger
                        } else if pct_int >= 65 {
                            p.warning
                        } else {
                            p.text_primary
                        };

                        card = card.child(
                            div()
                                .flex()
                                .flex_col()
                                .gap_1()
                                .child(
                                    div()
                                        .flex()
                                        .items_center()
                                        .justify_between()
                                        .text_size(crate::theme::ui_px(11.0))
                                        .child(
                                            div()
                                                .text_color(p.text_secondary)
                                                .child(win.label.clone()),
                                        )
                                        .child(
                                            div()
                                                .flex()
                                                .items_center()
                                                .gap_1p5()
                                                .when(!win.reset_at.is_empty(), |this| {
                                                    this.child(
                                                        div()
                                                            .text_size(crate::theme::ui_px(10.0))
                                                            .text_color(p.text_muted)
                                                            .child(win.reset_at.clone()),
                                                    )
                                                })
                                                .child(
                                                    div()
                                                        .font_weight(FontWeight::SEMIBOLD)
                                                        .text_color(pct_color)
                                                        .child(format!("{pct_int}%")),
                                                ),
                                        ),
                                )
                                .child(
                                    div()
                                        .w_full()
                                        .h(px(5.0))
                                        .rounded_full()
                                        .bg(p.bg_active)
                                        .overflow_hidden()
                                        .child(
                                            div()
                                                .h_full()
                                                .w(relative(ratio))
                                                .rounded_full()
                                                .bg(bar_color),
                                        ),
                                ),
                        );
                    }
                }

                body = body.child(card);
            }
        }

        div()
            .id("llm-quota-popover")
            .absolute()
            .bottom(px(STATUSBAR_HEIGHT + 8.0))
            .right(px(10.0))
            .w(px(320.0))
            .p_3()
            .rounded(px(8.0))
            .bg(p.bg_elevated)
            .border_1()
            .border_color(p.border_strong)
            .shadow_lg()
            .flex()
            .flex_col()
            .gap_2p5()
            .occlude()
            .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
            .on_mouse_down_out(cx.listener(|app, _, _, cx| {
                if app.quota_popover_open {
                    app.quota_popover_open = false;
                    cx.notify();
                }
            }))
            .child(
                div()
                    .flex()
                    .items_center()
                    .justify_between()
                    .pb_1p5()
                    .border_b_1()
                    .border_color(p.border)
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .gap_1p5()
                            .child(ui_icon(UiIcon::Gauge, 14.0, p.text_primary))
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(12.5))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .text_color(p.text_primary)
                                    .child("大模型已用额度（周额度）"),
                            ),
                    )
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .gap_1p5()
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(10.5))
                                    .text_color(p.text_muted)
                                    .child(updated_label),
                            )
                            .child(
                                div()
                                    .id("quota-pop-refresh")
                                    .w(px(20.0))
                                    .h(px(20.0))
                                    .flex()
                                    .items_center()
                                    .justify_center()
                                    .rounded(px(4.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .tooltip(ui_tooltip("刷新额度", "", p))
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| {
                                            app.refresh_llm_quotas_async(cx);
                                            cx.stop_propagation();
                                        }),
                                    )
                                    .child(ui_icon(UiIcon::RefreshCw, 12.0, p.text_muted)),
                            )
                            .child(
                                div()
                                    .id("quota-pop-close")
                                    .w(px(20.0))
                                    .h(px(20.0))
                                    .flex()
                                    .items_center()
                                    .justify_center()
                                    .rounded(px(4.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .tooltip(ui_tooltip("关闭额度详情", "", p))
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| {
                                            app.quota_popover_open = false;
                                            cx.notify();
                                            cx.stop_propagation();
                                        }),
                                    )
                                    .child(ui_icon(UiIcon::X, 12.5, p.text_muted)),
                            ),
                    ),
            )
            .child(body)
    }
}

fn format_member_driver_model(m: &crate::models::Member) -> String {
    let drv = if m.driver.trim().is_empty() {
        "agent"
    } else {
        m.driver.trim()
    };
    if m.model.trim().is_empty() {
        format!("Model {drv}")
    } else {
        format!("Model {} ({drv})", m.model.trim())
    }
}

pub fn compact_home_path(path: &str) -> String {
    let trimmed = path.trim();
    if trimmed.is_empty() {
        return "-".to_string();
    }
    if let Ok(home) = std::env::var("HOME") {
        if !home.is_empty() && trimmed.starts_with(&home) {
            let rest = &trimmed[home.len()..];
            if rest.is_empty() {
                return "~".to_string();
            }
            if rest.starts_with('/') {
                return format!("~{rest}");
            }
        }
    }
    Path::new(trimmed).to_string_lossy().to_string()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_compact_home_path_handles_empty_and_normal() {
        assert_eq!(compact_home_path(""), "-");
        assert_eq!(
            compact_home_path("/Volumes/ExternalSSD/workspace"),
            "/Volumes/ExternalSSD/workspace"
        );
    }
}
