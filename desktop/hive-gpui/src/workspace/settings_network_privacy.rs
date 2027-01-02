use gpui::{
    Context, CursorStyle, Entity, FontWeight, Global, MouseButton, div, prelude::*, px,
};

use crate::icons::{UiIcon, ui_icon};
use crate::network_proxy::{
    NetworkProxyMode, ProxySource, ResolvedProxy, normalize_proxy_url, resolve_network_proxy,
};
use crate::os_permissions::{
    OsPermissionsSnapshot, PermissionStatus, collect_os_permissions, open_os_permission_settings,
    request_os_permission,
};
use crate::text_input::{TextField, TextFieldEvent};
use crate::workspace::WorkspaceApp;

use super::{section_header, settings_card};

#[derive(Default)]
pub(super) struct NetworkPrivacySettingsState {
    pub proxy_url_input: Option<Entity<TextField>>,
    pub bypass_rules_input: Option<Entity<TextField>>,
    pub proxy_validation_err: Option<String>,
    pub resolved_proxy: Option<ResolvedProxy>,
    pub proxy_probing: bool,
    pub permissions: Option<OsPermissionsSnapshot>,
    pub permissions_probing: bool,
    pub pty_restarting: bool,
}

impl Global for NetworkPrivacySettingsState {}

impl WorkspaceApp {
    pub(super) fn ensure_network_proxy_state(&mut self, cx: &mut Context<Self>) {
        let p = self.palette;
        let cur_url = self.prefs.network_proxy.proxy_url.clone();
        let cur_bypass = self.prefs.network_proxy.bypass_rules.clone();

        let (need_inputs, need_probe) = {
            let st = cx.default_global::<NetworkPrivacySettingsState>();
            (
                st.proxy_url_input.is_none() || st.bypass_rules_input.is_none(),
                st.resolved_proxy.is_none() && !st.proxy_probing,
            )
        };

        if need_inputs {
            let url_inp = cx.new(|cx| {
                let mut f = TextField::new(
                    "http://127.0.0.1:7897 或 socks5://127.0.0.1:7898",
                    p,
                    cx,
                );
                f.set_text(cur_url.clone(), cx);
                f
            });
            let bypass_inp = cx.new(|cx| {
                let mut f = TextField::new(
                    "127.0.0.1, localhost, *.internal（逗号/分号分隔）",
                    p,
                    cx,
                );
                f.set_text(cur_bypass.clone(), cx);
                f
            });

            cx.subscribe(&url_inp, |app, _, ev: &TextFieldEvent, cx| {
                if matches!(ev, TextFieldEvent::Submit(_)) {
                    app.commit_network_proxy_inputs(cx);
                }
            })
            .detach();
            cx.subscribe(&bypass_inp, |app, _, ev: &TextFieldEvent, cx| {
                if matches!(ev, TextFieldEvent::Submit(_)) {
                    app.commit_network_proxy_inputs(cx);
                }
            })
            .detach();

            let st = cx.default_global::<NetworkPrivacySettingsState>();
            st.proxy_url_input = Some(url_inp);
            st.bypass_rules_input = Some(bypass_inp);
        }

        if need_probe {
            self.trigger_network_proxy_probe(false, cx);
        }
    }

    pub(super) fn trigger_network_proxy_probe(&mut self, force_refresh: bool, cx: &mut Context<Self>) {
        let proxy_prefs = self.prefs.network_proxy.clone();
        {
            let st = cx.default_global::<NetworkPrivacySettingsState>();
            st.proxy_probing = true;
        }
        cx.notify();

        let bg = cx.background_executor().clone();
        cx.spawn(async move |this, cx| {
            let resolved = bg
                .spawn(async move { resolve_network_proxy(&proxy_prefs, force_refresh) })
                .await;
            let _ = this.update(cx, |_, cx| {
                let st = cx.default_global::<NetworkPrivacySettingsState>();
                st.proxy_probing = false;
                st.resolved_proxy = Some(resolved);
                cx.notify();
            });
        })
        .detach();
    }

    pub(super) fn commit_network_proxy_inputs(&mut self, cx: &mut Context<Self>) {
        let (url_entity, bypass_entity) = {
            let st = cx.default_global::<NetworkPrivacySettingsState>();
            (st.proxy_url_input.clone(), st.bypass_rules_input.clone())
        };
        let url_raw = url_entity
            .as_ref()
            .map(|e| e.read(cx).text().to_string())
            .unwrap_or_default();
        let bypass_raw = bypass_entity
            .as_ref()
            .map(|e| e.read(cx).text().to_string())
            .unwrap_or_default();

        match normalize_proxy_url(&url_raw) {
            Ok(normalized) => {
                self.prefs.network_proxy.proxy_url = normalized.clone();
                self.prefs.network_proxy.bypass_rules = bypass_raw.trim().to_string();
                self.save_prefs();
                let url_entity = {
                    let st = cx.default_global::<NetworkPrivacySettingsState>();
                    st.proxy_validation_err = None;
                    st.proxy_url_input.clone()
                };
                if let Some(ent) = url_entity {
                    ent.update(cx, |f, cx| f.set_text(normalized, cx));
                }
                self.trigger_network_proxy_probe(true, cx);
                self.set_toast("网络代理配置已保存，新建会话与终端将自动生效", false, cx);
            }
            Err(err) => {
                let st = cx.default_global::<NetworkPrivacySettingsState>();
                st.proxy_validation_err = Some(err.clone());
                cx.notify();
                self.set_toast(err, true, cx);
            }
        }
    }

    pub(super) fn ensure_os_permissions_loaded(&mut self, cx: &mut Context<Self>) {
        let need_probe = {
            let st = cx.default_global::<NetworkPrivacySettingsState>();
            st.permissions.is_none() && !st.permissions_probing
        };
        if need_probe {
            self.trigger_os_permissions_probe(cx);
        }
    }

    pub(super) fn trigger_os_permissions_probe(&mut self, cx: &mut Context<Self>) {
        let hive_home = self.daemon.hive_home().to_path_buf();
        {
            let st = cx.default_global::<NetworkPrivacySettingsState>();
            st.permissions_probing = true;
        }
        cx.notify();

        let bg = cx.background_executor().clone();
        cx.spawn(async move |this, cx| {
            let snap = bg
                .spawn(async move { collect_os_permissions(&hive_home) })
                .await;
            let _ = this.update(cx, |_, cx| {
                let st = cx.default_global::<NetworkPrivacySettingsState>();
                st.permissions_probing = false;
                st.permissions = Some(snap);
                cx.notify();
            });
        })
        .detach();
    }

    pub(super) fn render_settings_network_proxy(&mut self, cx: &mut Context<Self>) -> gpui::Div {
        self.ensure_network_proxy_state(cx);
        let p = self.palette;
        let mode = self.prefs.network_proxy.mode;
        let inject_terminals = self.prefs.network_proxy.inject_into_terminals;

        let (url_input, bypass_input, validation_err, resolved, probing) = {
            let st = cx.default_global::<NetworkPrivacySettingsState>();
            (
                st.proxy_url_input.clone(),
                st.bypass_rules_input.clone(),
                st.proxy_validation_err.clone(),
                st.resolved_proxy.clone(),
                st.proxy_probing,
            )
        };

        let (status_badge, status_color, status_detail) = match &resolved {
            Some(r) => {
                let color = match r.source {
                    ProxySource::Custom
                    | ProxySource::InheritedEnv
                    | ProxySource::SystemMacos
                    | ProxySource::SystemWindows
                    | ProxySource::SystemLinuxGnome
                    | ProxySource::SystemLinuxKde => p.success,
                    ProxySource::InvalidCustom => p.danger,
                    ProxySource::SystemPacOnly => p.warning,
                    ProxySource::Direct | ProxySource::None => p.text_muted,
                };
                let detail = if let Some(ref err) = r.error {
                    err.clone()
                } else if let Some(url) = r.summary_url() {
                    if r.no_proxy.is_empty() {
                        format!("当前代理：{url}")
                    } else {
                        format!("当前代理：{url}  ·  NO_PROXY：{}", r.no_proxy)
                    }
                } else if let Some(ref pac) = r.pac_url {
                    format!(
                        "检测到系统 PAC 脚本（{pac}）。多数 CLI 不解析 PAC，如需代理建议切换为「自定义代理」填写具体地址（如 http://127.0.0.1:7897）或开启代理软件 TUN 模式。"
                    )
                } else if r.source == ProxySource::Direct {
                    "已强制清空子进程代理环境变量（HTTP_PROXY / HTTPS_PROXY / ALL_PROXY / NO_PROXY）。".to_string()
                } else {
                    "当前无系统代理与继承代理，新建会话与终端将直接联网。".to_string()
                };
                (r.source.label(), color, detail)
            }
            None => (
                if probing { "检测中..." } else { "等待检测" },
                p.text_muted,
                "正在探测当前系统的网络代理设置...".to_string(),
            ),
        };

        div()
            .flex()
            .flex_col()
            .gap_4()
            .child(section_header(
                "网络代理",
                "统一管理 Hive 会话智能体（@coord / 成员）、独立 Agent 标签页、Headless Worker 与内置终端的网络代理，跨 macOS / Windows / Linux 自动生效。",
                p,
            ))
            // 1. Live detected proxy status card
            .child(
                settings_card(
                    "当前生效状态",
                    "每次新建会话、Agent 或终端时动态计算，切换代理软件或修改设置后无需重启 Hive 或 PTY 服务。",
                    p,
                )
                .child(
                    div()
                        .flex()
                        .items_center()
                        .justify_between()
                        .gap_3()
                        .px_3()
                        .py_2()
                        .rounded(px(6.0))
                        .bg(p.bg_canvas)
                        .border_1()
                        .border_color(p.border)
                        .child(
                            div()
                                .flex()
                                .flex_col()
                                .gap_1()
                                .min_w_0()
                                .flex_1()
                                .child(
                                    div()
                                        .flex()
                                        .items_center()
                                        .gap_2()
                                        .child(
                                            div()
                                                .size(px(7.0))
                                                .rounded(px(4.0))
                                                .bg(status_color),
                                        )
                                        .child(
                                            div()
                                                .text_size(crate::theme::ui_px(12.0))
                                                .font_weight(FontWeight::SEMIBOLD)
                                                .text_color(p.text_primary)
                                                .child(status_badge),
                                        ),
                                )
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(11.0))
                                        .text_color(p.text_secondary)
                                        .child(status_detail),
                                ),
                        )
                        .child(
                            div()
                                .id("set-net-refresh")
                                .flex()
                                .items_center()
                                .gap_1p5()
                                .px_2p5()
                                .py_1()
                                .rounded(px(5.0))
                                .bg(p.bg_sidebar)
                                .border_1()
                                .border_color(p.border_strong)
                                .cursor(CursorStyle::PointingHand)
                                .text_size(crate::theme::ui_px(11.5))
                                .text_color(p.text_primary)
                                .hover(move |s| s.bg(p.bg_hover))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|app, _, _, cx| {
                                        app.trigger_network_proxy_probe(true, cx);
                                    }),
                                )
                                .child(ui_icon(UiIcon::RefreshCw, 12.0, p.text_secondary))
                                .child(if probing { "检测中..." } else { "刷新检测" }),
                        ),
                ),
            )
            // 2. Proxy mode selector + inputs
            .child({
                let mut card = settings_card(
                    "代理模式与地址",
                    "默认「自动」会自动读取 macOS 系统代理（scutil）、Windows 注册表代理或 Linux GNOME/KDE 桌面代理，无需手动配置。",
                    p,
                );

                // Segmented mode pills
                let mut mode_row = div().flex().flex_wrap().items_center().gap_2();
                for (idx, &m) in NetworkProxyMode::ALL.iter().enumerate() {
                    let active = mode == m;
                    mode_row = mode_row.child(
                        div()
                            .id(("set-net-mode", idx))
                            .px_3()
                            .py_1p5()
                            .rounded(px(6.0))
                            .cursor(CursorStyle::PointingHand)
                            .bg(if active { p.accent_bg } else { p.bg_canvas })
                            .border_1()
                            .border_color(if active { p.accent } else { p.border })
                            .text_size(crate::theme::ui_px(12.0))
                            .font_weight(if active {
                                FontWeight::SEMIBOLD
                            } else {
                                FontWeight::NORMAL
                            })
                            .text_color(if active { p.accent } else { p.text_secondary })
                            .hover(move |s| {
                                if active {
                                    s
                                } else {
                                    s.bg(p.bg_hover).text_color(p.text_primary)
                                }
                            })
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(move |app, _, _, cx| {
                                    app.prefs.network_proxy.mode = m;
                                    app.save_prefs();
                                    app.trigger_network_proxy_probe(true, cx);
                                }),
                            )
                            .child(m.display_name()),
                    );
                }
                card = card.child(mode_row);

                // Custom URL field (shown in Custom mode)
                if mode == NetworkProxyMode::Custom
                    && let Some(ref url_inp) = url_input
                {
                    card = card.child(
                        div()
                            .flex()
                            .flex_col()
                            .gap_1()
                            .pt_1()
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(11.5))
                                    .font_weight(FontWeight::MEDIUM)
                                    .text_color(p.text_secondary)
                                    .child("代理服务器地址（支持 http / https / socks4 / socks5 / socks5h）"),
                            )
                            .child(url_inp.clone())
                            .when_some(validation_err, |this, err| {
                                this.child(
                                    div()
                                        .text_size(crate::theme::ui_px(11.0))
                                        .text_color(p.danger)
                                        .child(err),
                                )
                            }),
                    );
                }

                // Bypass rules field (shown in Auto & Custom modes)
                if mode != NetworkProxyMode::Direct
                    && let Some(ref bypass_inp) = bypass_input
                {
                    card = card.child(
                        div()
                            .flex()
                            .flex_col()
                            .gap_1()
                            .pt_1()
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(11.5))
                                    .font_weight(FontWeight::MEDIUM)
                                    .text_color(p.text_secondary)
                                    .child("附加绕过规则 NO_PROXY（可选，始终自动保留 127.0.0.1, localhost, ::1）"),
                            )
                            .child(bypass_inp.clone()),
                    );
                }

                // Save button when inputs are shown
                if mode != NetworkProxyMode::Direct {
                    card = card.child(
                        div()
                            .flex()
                            .items_center()
                            .justify_between()
                            .pt_1()
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(11.0))
                                    .text_color(p.text_muted)
                                    .child("保存后同步生效于桌面端 PTY 与后台 hived Headless Worker。"),
                            )
                            .child(
                                div()
                                    .id("set-net-save")
                                    .px_3()
                                    .py_1()
                                    .rounded(px(5.0))
                                    .bg(p.accent)
                                    .cursor(CursorStyle::PointingHand)
                                    .text_size(crate::theme::ui_px(11.5))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .text_color(gpui::white())
                                    .hover(move |s| s.opacity(0.9))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| {
                                            app.commit_network_proxy_inputs(cx);
                                        }),
                                    )
                                    .child("保存代理配置"),
                            ),
                    );
                }

                card
            })
            // 3. Scope & precedence options
            .child(
                settings_card(
                    "作用范围与优先级",
                    "优先级从高到低：单个智能体「环境变量覆盖」 > Hive 全局网络代理 > 系统代理 / 进程继承环境。",
                    p,
                )
                .child(
                    div()
                        .flex()
                        .items_center()
                        .justify_between()
                        .gap_3()
                        .child(
                            div()
                                .flex()
                                .flex_col()
                                .gap_0p5()
                                .min_w_0()
                                .flex_1()
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(12.0))
                                        .font_weight(FontWeight::MEDIUM)
                                        .text_color(p.text_primary)
                                        .child("同步注入到内置普通终端"),
                                )
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(11.0))
                                        .text_color(p.text_muted)
                                        .child("开启后新建内置 Shell 终端也会带上相同代理变量；你在终端内执行 proxy() / unproxy() 仍可随时覆盖。"),
                                ),
                        )
                        .child(
                            div()
                                .id("set-net-inject-shell")
                                .px_2p5()
                                .py_1()
                                .rounded(px(5.0))
                                .cursor(CursorStyle::PointingHand)
                                .bg(if inject_terminals {
                                    p.accent_bg
                                } else {
                                    p.bg_canvas
                                })
                                .border_1()
                                .border_color(if inject_terminals {
                                    p.accent
                                } else {
                                    p.border
                                })
                                .text_size(crate::theme::ui_px(11.5))
                                .text_color(if inject_terminals {
                                    p.accent
                                } else {
                                    p.text_muted
                                })
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|app, _, _, cx| {
                                        app.prefs.network_proxy.inject_into_terminals =
                                            !app.prefs.network_proxy.inject_into_terminals;
                                        app.save_prefs();
                                        cx.notify();
                                    }),
                                )
                                .child(if inject_terminals { "已开启" } else { "已关闭" }),
                        ),
                )
                .child(
                    div()
                        .pt_1()
                        .text_size(crate::theme::ui_px(11.0))
                        .text_color(p.text_muted)
                        .child("提示：若个别语音/实时通信后端使用纯 UDP（WebRTC 裸 UDP）而非 HTTP/2 或 gRPC，环境变量代理无法转发裸 UDP，此时建议配合代理软件 TUN 模式使用。"),
                ),
            )
    }

    pub(super) fn render_settings_privacy_permissions(
        &mut self,
        cx: &mut Context<Self>,
    ) -> gpui::Div {
        self.ensure_os_permissions_loaded(cx);
        let p = self.palette;

        let (snap_opt, probing, restarting) = {
            let st = cx.default_global::<NetworkPrivacySettingsState>();
            (
                st.permissions.clone(),
                st.permissions_probing,
                st.pty_restarting,
            )
        };

        let mut root = div().flex().flex_col().gap_4().child(section_header(
            "隐私与权限",
            "查看并管理当前操作系统授予 Hive 及终端子进程（如 agy Voice、自动化脚本、通知）的设备与系统权限。",
            p,
        ));

        let Some(snap) = snap_opt else {
            return root.child(
                settings_card("权限检测", "正在读取当前操作系统的权限与设备状态...", p),
            );
        };

        // macOS PTY host attribution warning banner (when hive-pty-host predates current Hive.app)
        if let Some(ref warn_msg) = snap.pty_host_warning {
            root = root.child(
                div()
                    .w_full()
                    .flex()
                    .items_start()
                    .justify_between()
                    .gap_3()
                    .p_3()
                    .rounded(px(8.0))
                    .bg(p.warning_bg)
                    .border_1()
                    .border_color(gpui::hsla(p.warning.h, p.warning.s, p.warning.l, 0.45))
                    .child(
                        div()
                            .flex()
                            .items_start()
                            .gap_2()
                            .min_w_0()
                            .flex_1()
                            .child(ui_icon(UiIcon::AlertTriangle, 16.0, p.warning))
                            .child(
                                div()
                                    .flex()
                                    .flex_col()
                                    .gap_1()
                                    .min_w_0()
                                    .child(
                                        div()
                                            .text_size(crate::theme::ui_px(12.0))
                                            .font_weight(FontWeight::SEMIBOLD)
                                            .text_color(p.text_primary)
                                            .child("终端权限归因可能需要刷新"),
                                    )
                                    .child(
                                        div()
                                            .text_size(crate::theme::ui_px(11.0))
                                            .text_color(p.text_secondary)
                                            .child(warn_msg.clone()),
                                    ),
                            ),
                    )
                    .child(
                        div()
                            .id("set-priv-restart-pty")
                            .px_2p5()
                            .py_1()
                            .rounded(px(5.0))
                            .bg(p.bg_canvas)
                            .border_1()
                            .border_color(p.warning)
                            .cursor(CursorStyle::PointingHand)
                            .text_size(crate::theme::ui_px(11.5))
                            .font_weight(FontWeight::MEDIUM)
                            .text_color(p.text_primary)
                            .hover(move |s| s.bg(p.bg_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    let hive_home = app.daemon.hive_home().to_path_buf();
                                    {
                                        let st = cx.default_global::<NetworkPrivacySettingsState>();
                                        if st.pty_restarting {
                                            return;
                                        }
                                        st.pty_restarting = true;
                                    }
                                    cx.notify();
                                    let bg = cx.background_executor().clone();
                                    cx.spawn(async move |this, cx| {
                                        let res = bg
                                            .spawn(async move {
                                                crate::terminal::pty_host::restart_pty_host(
                                                    &hive_home,
                                                )
                                                .map_err(|e| e.to_string())
                                            })
                                            .await;
                                        let _ = this.update(cx, |app, cx| {
                                            let st = cx
                                                .default_global::<NetworkPrivacySettingsState>();
                                            st.pty_restarting = false;
                                            match res {
                                                Ok(()) => {
                                                    app.set_toast(
                                                        "已重启 PTY 服务，权限归因已更新为当前 Hive.app",
                                                        false,
                                                        cx,
                                                    );
                                                    app.trigger_os_permissions_probe(cx);
                                                }
                                                Err(err) => {
                                                    app.set_toast(
                                                        format!("重启 PTY 服务失败: {err}"),
                                                        true,
                                                        cx,
                                                    );
                                                }
                                            }
                                            cx.notify();
                                        });
                                    })
                                    .detach();
                                }),
                            )
                            .child(if restarting {
                                "重启中..."
                            } else {
                                "重启 PTY 服务"
                            }),
                    ),
            );
        }

        // Main permission list card
        let mut card = settings_card(
            "系统权限与设备能力",
            snap.platform_summary,
            p,
        )
        .child(
            div()
                .flex()
                .items_center()
                .justify_between()
                .pb_1()
                .child(
                    div()
                        .text_size(crate::theme::ui_px(11.0))
                        .font_weight(FontWeight::MEDIUM)
                        .text_color(p.text_muted)
                        .child(format!("当前平台：{}", snap.platform_name)),
                )
                .child(
                    div()
                        .id("set-priv-refresh")
                        .flex()
                        .items_center()
                        .gap_1p5()
                        .px_2p5()
                        .py_1()
                        .rounded(px(5.0))
                        .bg(p.bg_canvas)
                        .border_1()
                        .border_color(p.border_strong)
                        .cursor(CursorStyle::PointingHand)
                        .text_size(crate::theme::ui_px(11.5))
                        .text_color(p.text_primary)
                        .hover(move |s| s.bg(p.bg_hover))
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(|app, _, _, cx| {
                                app.trigger_os_permissions_probe(cx);
                            }),
                        )
                        .child(ui_icon(UiIcon::RefreshCw, 12.0, p.text_secondary))
                        .child(if probing { "刷新中..." } else { "刷新状态" }),
                ),
        );

        for (idx, item) in snap.items.iter().enumerate() {
            let badge_color = if item.status.is_positive() {
                p.success
            } else if item.status.is_negative() {
                p.danger
            } else if item.status == PermissionStatus::NotDetermined {
                p.warning
            } else {
                p.text_muted
            };
            let perm_id = item.id;

            let mut actions = div().flex().items_center().gap_1p5().flex_shrink_0();
            if let Some(action_label) = item.action_label {
                actions = actions.child(
                    div()
                        .id(("set-priv-req", idx))
                        .px_2p5()
                        .py_1()
                        .rounded(px(5.0))
                        .bg(if item.status.is_positive() {
                            p.bg_canvas
                        } else {
                            p.accent_bg
                        })
                        .border_1()
                        .border_color(if item.status.is_positive() {
                            p.border
                        } else {
                            p.accent
                        })
                        .cursor(CursorStyle::PointingHand)
                        .text_size(crate::theme::ui_px(11.0))
                        .font_weight(FontWeight::MEDIUM)
                        .text_color(if item.status.is_positive() {
                            p.text_secondary
                        } else {
                            p.accent
                        })
                        .hover(move |s| s.bg(p.bg_hover))
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                match request_os_permission(perm_id) {
                                    Ok(msg) => app.set_toast(msg, false, cx),
                                    Err(err) => app.set_toast(err, true, cx),
                                }
                                // Schedule a delayed refresh so user sees updated TCC status quickly.
                                let bg = cx.background_executor().clone();
                                cx.spawn(async move |this, cx| {
                                    bg.timer(std::time::Duration::from_millis(1200)).await;
                                    let _ = this.update(cx, |app, cx| {
                                        app.trigger_os_permissions_probe(cx);
                                    });
                                })
                                .detach();
                            }),
                        )
                        .child(action_label),
                );
            }
            if item.can_open_settings {
                actions = actions.child(
                    div()
                        .id(("set-priv-open", idx))
                        .flex()
                        .items_center()
                        .gap_1()
                        .px_2()
                        .py_1()
                        .rounded(px(5.0))
                        .bg(p.bg_canvas)
                        .border_1()
                        .border_color(p.border_strong)
                        .cursor(CursorStyle::PointingHand)
                        .text_size(crate::theme::ui_px(11.0))
                        .text_color(p.text_secondary)
                        .hover(move |s| s.bg(p.bg_hover).text_color(p.text_primary))
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                match open_os_permission_settings(perm_id) {
                                    Ok(msg) => app.set_toast(msg, false, cx),
                                    Err(err) => app.set_toast(err, true, cx),
                                }
                            }),
                        )
                        .child(ui_icon(UiIcon::ExternalLink, 11.0, p.text_muted))
                        .child("系统设置"),
                );
            }

            card = card.child(
                div()
                    .w_full()
                    .flex()
                    .items_center()
                    .justify_between()
                    .gap_3()
                    .px_3()
                    .py_2p5()
                    .rounded(px(6.0))
                    .bg(p.bg_canvas)
                    .border_1()
                    .border_color(p.border)
                    .child(
                        div()
                            .flex()
                            .flex_col()
                            .gap_1()
                            .min_w_0()
                            .flex_1()
                            .child(
                                div()
                                    .flex()
                                    .items_center()
                                    .gap_2()
                                    .child(
                                        div()
                                            .text_size(crate::theme::ui_px(12.0))
                                            .font_weight(FontWeight::SEMIBOLD)
                                            .text_color(p.text_primary)
                                            .child(item.label),
                                    )
                                    .child(
                                        div()
                                            .px_1p5()
                                            .py(px(1.0))
                                            .rounded(px(4.0))
                                            .bg(gpui::hsla(
                                                badge_color.h,
                                                badge_color.s,
                                                badge_color.l,
                                                0.14,
                                            ))
                                            .border_1()
                                            .border_color(gpui::hsla(
                                                badge_color.h,
                                                badge_color.s,
                                                badge_color.l,
                                                0.35,
                                            ))
                                            .text_size(crate::theme::ui_px(10.0))
                                            .font_weight(FontWeight::MEDIUM)
                                            .text_color(badge_color)
                                            .child(item.status.label()),
                                    ),
                            )
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(11.0))
                                    .text_color(p.text_secondary)
                                    .child(item.description),
                            )
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(10.5))
                                    .text_color(p.text_muted)
                                    .child(item.detail.clone()),
                            ),
                    )
                    .child(actions),
            );
        }

        root.child(card)
    }
}
