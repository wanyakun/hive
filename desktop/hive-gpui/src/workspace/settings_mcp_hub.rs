use std::collections::{BTreeMap, HashMap, HashSet};

use gpui::{
    Context, CursorStyle, Entity, Focusable, FontWeight, Global, IntoElement, MouseButton, Window,
    div, prelude::*, px,
};

use crate::icons::{agent_brand_icon, ui_tooltip};
use crate::models::{
    McpDiscoveredServerDto, McpInspectResultDto, McpManagedServerDto, McpOverviewDto,
    McpUpsertInput,
};
use crate::text_input::TextField;
use crate::theme::ThemePalette;
use crate::workspace::WorkspaceApp;

#[derive(Default)]
pub(super) struct McpHubUiState {
    pub overview: Option<McpOverviewDto>,
    pub loading: bool,
    pub syncing: bool,
    pub last_error: Option<String>,
    pub inspecting_keys: HashSet<String>,
    pub inspect_results: HashMap<String, McpInspectResultDto>,

    // Inline add / edit form state
    pub editor_open: bool,
    pub editing_id: Option<String>,
    pub editing_has_existing_secrets: bool,
    pub transport: String, // "stdio" | "http"
    pub shared_process: bool,
    pub normalize_agy: bool,
    pub disabled_agents: Vec<String>,
    pub name_input: Option<Entity<TextField>>,
    pub command_input: Option<Entity<TextField>>,
    pub args_input: Option<Entity<TextField>>,
    pub url_input: Option<Entity<TextField>>,
    pub secrets_input: Option<Entity<TextField>>,
}

impl Global for McpHubUiState {}

impl WorkspaceApp {
    pub(super) fn collect_mcp_scan_project_dirs(&self) -> Vec<String> {
        let mut seen = HashSet::new();
        let mut dirs = Vec::new();
        let mut push = |p: &str| {
            let trimmed = p.trim();
            if !trimmed.is_empty() && seen.insert(trimmed.to_string()) {
                dirs.push(trimmed.to_string());
            }
        };
        push(&self.selected_project_root);
        for p in &self.prefs.pinned_projects {
            push(p);
        }
        for grp in &self.prefs.project_groups {
            for p in &grp.projects {
                push(p);
            }
        }
        for sess in &self.sessions {
            push(&sess.repo_root);
        }
        dirs
    }

    pub(super) fn ensure_mcp_hub_loaded(&self, cx: &mut Context<Self>) {
        let need = {
            let st = cx.default_global::<McpHubUiState>();
            st.overview.is_none() && !st.loading
        };
        if need {
            self.trigger_mcp_hub_refresh(cx);
        }
    }

    pub(super) fn trigger_mcp_hub_refresh(&self, cx: &mut Context<Self>) {
        {
            let st = cx.default_global::<McpHubUiState>();
            st.loading = true;
            st.last_error = None;
        }
        let daemon = self.daemon.clone();
        let dirs = self.collect_mcp_scan_project_dirs();
        cx.spawn(async move |_this, cx| {
            let res = cx
                .background_executor()
                .spawn(async move { daemon.mcp_overview(&dirs) })
                .await;
            let _ = cx.update(|cx| {
                let st = cx.default_global::<McpHubUiState>();
                st.loading = false;
                match res {
                    Ok(ov) => {
                        st.overview = Some(ov);
                        st.last_error = None;
                    }
                    Err(e) => {
                        st.last_error = Some(format!("拉取 MCP 列表失败: {e}"));
                    }
                }
                cx.refresh_windows();
            });
        })
        .detach();
    }

    pub(super) fn open_mcp_hub_editor(
        &self,
        existing: Option<McpManagedServerDto>,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let pal = self.palette;
        let (
            editing_id,
            has_secrets,
            transport,
            shared_process,
            normalize_agy,
            disabled_agents,
            name_val,
            cmd_val,
            args_val,
            url_val,
        ) = if let Some(srv) = existing {
            let t = if srv.transport.eq_ignore_ascii_case("http") {
                "http".to_string()
            } else {
                "stdio".to_string()
            };
            (
                Some(srv.id),
                srv.has_secrets,
                t,
                srv.shared_process,
                srv.normalize_schema_for_agy,
                srv.disabled_agents,
                srv.name,
                srv.command,
                srv.args.join(" "),
                srv.url,
            )
        } else {
            (
                None,
                false,
                "stdio".to_string(),
                false,
                true,
                Vec::new(),
                String::new(),
                String::new(),
                String::new(),
                String::new(),
            )
        };

        let name_input =
            cx.new(|cx| TextField::new("MCP 名称 (如 github / postgres / linear)", pal, cx).with_initial_value(name_val));
        let command_input =
            cx.new(|cx| TextField::new("启动命令 (如 npx / uvx / node)", pal, cx).with_initial_value(cmd_val));
        let args_input = cx.new(|cx| {
            TextField::new("参数 (空格分隔，如 -y @modelcontextprotocol/server-github)", pal, cx)
                .with_initial_value(args_val)
        });
        let url_input = cx.new(|cx| {
            TextField::new("远端 MCP 服务地址 (如 https://mcp.example.com/mcp)", pal, cx)
                .with_initial_value(url_val)
        });
        let secrets_placeholder = if has_secrets {
            "留空保留已保存密钥；填入则覆盖 (KEY=VAL，分号或空格分隔)"
        } else {
            "可选环境变量/请求头 (如 API_KEY=xxx; TOKEN=yyy，隔离保存不写明文)"
        };
        let secrets_input = cx.new(|cx| TextField::new(secrets_placeholder, pal, cx));

        let focus_handle = name_input.read(cx).focus_handle(cx);
        window.focus(&focus_handle, cx);

        let st = cx.default_global::<McpHubUiState>();
        st.editor_open = true;
        st.editing_id = editing_id;
        st.editing_has_existing_secrets = has_secrets;
        st.transport = transport;
        st.shared_process = shared_process;
        st.normalize_agy = normalize_agy;
        st.disabled_agents = disabled_agents;
        st.name_input = Some(name_input);
        st.command_input = Some(command_input);
        st.args_input = Some(args_input);
        st.url_input = Some(url_input);
        st.secrets_input = Some(secrets_input);
        cx.notify();
    }

    pub(super) fn submit_mcp_hub_editor(&mut self, cx: &mut Context<Self>) {
        let (
            editing_id,
            has_existing_secrets,
            transport,
            shared_process,
            normalize_agy,
            disabled_agents,
            name_field,
            cmd_field,
            args_field,
            url_field,
            sec_field,
        ) = {
            let st = cx.default_global::<McpHubUiState>();
            (
                st.editing_id.clone().unwrap_or_default(),
                st.editing_has_existing_secrets,
                if st.transport == "http" {
                    "http".to_string()
                } else {
                    "stdio".to_string()
                },
                st.shared_process,
                st.normalize_agy,
                st.disabled_agents.clone(),
                st.name_input.clone(),
                st.command_input.clone(),
                st.args_input.clone(),
                st.url_input.clone(),
                st.secrets_input.clone(),
            )
        };
        let read_field = |f: Option<Entity<TextField>>| -> String {
            f.map(|e| e.read(cx).text().trim().to_string())
                .unwrap_or_default()
        };
        let name = read_field(name_field);
        let command = read_field(cmd_field);
        let args_raw = read_field(args_field);
        let url = read_field(url_field);
        let secrets_raw = read_field(sec_field);

        if name.is_empty() {
            self.set_toast("请填写 MCP 名称", true, cx);
            return;
        }
        if transport == "stdio" && command.is_empty() {
            self.set_toast("stdio 类型必须填写启动命令 (command)", true, cx);
            return;
        }
        if transport == "http" && url.is_empty() {
            self.set_toast("http 类型必须填写服务 URL", true, cx);
            return;
        }

        let kv = parse_mcp_kv_pairs(&secrets_raw);
        let keep_secrets = has_existing_secrets && kv.is_empty();
        let req = McpUpsertInput {
            id: editing_id,
            name: name.clone(),
            transport: transport.clone(),
            command: if transport == "stdio" {
                command
            } else {
                String::new()
            },
            args: if transport == "stdio" {
                parse_mcp_args(&args_raw)
            } else {
                Vec::new()
            },
            env: if transport == "stdio" {
                kv.clone()
            } else {
                BTreeMap::new()
            },
            keep_existing_env: transport == "stdio" && keep_secrets,
            url: if transport == "http" {
                url
            } else {
                String::new()
            },
            headers: if transport == "http" {
                kv
            } else {
                BTreeMap::new()
            },
            keep_existing_headers: transport == "http" && keep_secrets,
            enabled: Some(true),
            disabled_agents,
            shared_process: Some(transport == "stdio" && shared_process),
            normalize_schema_for_agy: Some(normalize_agy),
        };

        let daemon = self.daemon.clone();
        cx.spawn(async move |this, cx| {
            let res = cx
                .background_executor()
                .spawn(async move { daemon.mcp_upsert(&req) })
                .await;
            let _ = this.update(cx, |app, cx| match res {
                Ok(saved) => {
                    cx.default_global::<McpHubUiState>().editor_open = false;
                    app.set_toast(
                        format!(
                            "已保存托管 MCP「{}」（点击「同步到全部 CLI」生效到各智能体）",
                            saved.name
                        ),
                        false,
                        cx,
                    );
                    app.trigger_mcp_hub_refresh(cx);
                }
                Err(e) => {
                    app.set_toast(format!("保存托管 MCP 失败: {e}"), true, cx);
                }
            });
        })
        .detach();
    }

    pub(super) fn toggle_mcp_hub_enabled(&self, id: String, enabled: bool, cx: &mut Context<Self>) {
        let daemon = self.daemon.clone();
        cx.spawn(async move |this, cx| {
            let res = cx
                .background_executor()
                .spawn(async move { daemon.mcp_toggle_enabled(&id, enabled) })
                .await;
            let _ = this.update(cx, |app, cx| match res {
                Ok(srv) => {
                    app.set_toast(
                        format!(
                            "托管 MCP「{}」已{}",
                            srv.name,
                            if srv.enabled { "启用" } else { "停用" }
                        ),
                        false,
                        cx,
                    );
                    app.trigger_mcp_hub_refresh(cx);
                }
                Err(e) => app.set_toast(format!("切换状态失败: {e}"), true, cx),
            });
        })
        .detach();
    }

    pub(super) fn toggle_mcp_hub_agent(
        &self,
        id: String,
        agent: String,
        enabled: bool,
        cx: &mut Context<Self>,
    ) {
        let daemon = self.daemon.clone();
        let agent_label = agent.clone();
        cx.spawn(async move |this, cx| {
            let res = cx
                .background_executor()
                .spawn(async move { daemon.mcp_toggle_agent(&id, &agent, enabled) })
                .await;
            let _ = this.update(cx, |app, cx| match res {
                Ok(srv) => {
                    app.set_toast(
                        format!(
                            "「{}」已对 {} {}",
                            srv.name,
                            agent_label,
                            if enabled { "开启" } else { "关闭" }
                        ),
                        false,
                        cx,
                    );
                    app.trigger_mcp_hub_refresh(cx);
                }
                Err(e) => app.set_toast(format!("切换智能体开关失败: {e}"), true, cx),
            });
        })
        .detach();
    }

    pub(super) fn toggle_mcp_hub_shared(&self, id: String, shared: bool, cx: &mut Context<Self>) {
        let daemon = self.daemon.clone();
        cx.spawn(async move |this, cx| {
            let res = cx
                .background_executor()
                .spawn(async move { daemon.mcp_toggle_shared(&id, shared) })
                .await;
            let _ = this.update(cx, |app, cx| match res {
                Ok(srv) => {
                    app.set_toast(
                        format!(
                            "「{}」已{}共享进程代理模式（请同步至 CLI 生效）",
                            srv.name,
                            if srv.shared_process { "开启" } else { "关闭" }
                        ),
                        false,
                        cx,
                    );
                    app.trigger_mcp_hub_refresh(cx);
                }
                Err(e) => app.set_toast(format!("切换共享进程失败: {e}"), true, cx),
            });
        })
        .detach();
    }

    pub(super) fn delete_mcp_hub_server(&self, id: String, name: String, cx: &mut Context<Self>) {
        let daemon = self.daemon.clone();
        cx.spawn(async move |this, cx| {
            let res = cx
                .background_executor()
                .spawn(async move { daemon.mcp_delete(&id) })
                .await;
            let _ = this.update(cx, |app, cx| match res {
                Ok(()) => {
                    app.set_toast(format!("已移除托管 MCP「{name}」"), false, cx);
                    app.trigger_mcp_hub_refresh(cx);
                }
                Err(e) => app.set_toast(format!("删除托管 MCP 失败: {e}"), true, cx),
            });
        })
        .detach();
    }

    pub(super) fn import_mcp_hub_discovered(
        &self,
        key: String,
        name: String,
        move_entry: bool,
        cx: &mut Context<Self>,
    ) {
        let daemon = self.daemon.clone();
        let dirs = self.collect_mcp_scan_project_dirs();
        cx.spawn(async move |this, cx| {
            let res = cx
                .background_executor()
                .spawn(async move { daemon.mcp_import(&key, move_entry, &dirs) })
                .await;
            let _ = this.update(cx, |app, cx| match res {
                Ok(srv) => {
                    let action = if move_entry { "迁移" } else { "复制" };
                    app.set_toast(
                        format!(
                            "已{action}「{}」到 Hive 统一托管（可点击「同步到全部 CLI」分发）",
                            srv.name
                        ),
                        false,
                        cx,
                    );
                    app.trigger_mcp_hub_refresh(cx);
                }
                Err(e) => app.set_toast(format!("导入「{name}」失败: {e}"), true, cx),
            });
        })
        .detach();
    }

    pub(super) fn sync_mcp_hub_agents(&self, agents: Vec<String>, cx: &mut Context<Self>) {
        cx.default_global::<McpHubUiState>().syncing = true;
        cx.notify();
        let daemon = self.daemon.clone();
        cx.spawn(async move |this, cx| {
            let res = cx
                .background_executor()
                .spawn(async move { daemon.mcp_sync(&agents) })
                .await;
            let _ = this.update(cx, |app, cx| {
                cx.default_global::<McpHubUiState>().syncing = false;
                match res {
                    Ok(list) => {
                        let mut ok_cnt = 0usize;
                        let mut err_msgs = Vec::new();
                        let mut added = 0usize;
                        let mut updated = 0usize;
                        let mut removed = 0usize;
                        for r in &list {
                            if !r.error.is_empty() {
                                err_msgs.push(format!("{}: {}", r.agent, r.error));
                            } else {
                                ok_cnt += 1;
                                added += r.added.len();
                                updated += r.updated.len();
                                removed += r.removed.len();
                            }
                        }
                        if err_msgs.is_empty() {
                            app.set_toast(
                                format!(
                                    "已同步至 {ok_cnt} 个本机 CLI（新增 {added} / 更新 {updated} / 清理 {removed}）"
                                ),
                                false,
                                cx,
                            );
                        } else {
                            app.set_toast(
                                format!("部分同步失败: {}", err_msgs.join("; ")),
                                true,
                                cx,
                            );
                        }
                        app.trigger_mcp_hub_refresh(cx);
                    }
                    Err(e) => {
                        app.set_toast(format!("同步 MCP 到 CLI 失败: {e}"), true, cx);
                    }
                }
            });
        })
        .detach();
    }

    pub(super) fn inspect_mcp_hub_server(
        &self,
        cache_key: String,
        id: Option<String>,
        discovered_key: Option<String>,
        cx: &mut Context<Self>,
    ) {
        cx.default_global::<McpHubUiState>()
            .inspecting_keys
            .insert(cache_key.clone());
        cx.notify();
        let daemon = self.daemon.clone();
        let dirs = self.collect_mcp_scan_project_dirs();
        cx.spawn(async move |this, cx| {
            let res = cx
                .background_executor()
                .spawn(async move {
                    daemon.mcp_inspect(id.as_deref(), discovered_key.as_deref(), &dirs)
                })
                .await;
            let _ = this.update(cx, |app, cx| {
                let st = cx.default_global::<McpHubUiState>();
                st.inspecting_keys.remove(&cache_key);
                match res {
                    Ok(report) => {
                        let msg = if report.ok {
                            format!(
                                "「{}」连通成功：发现 {} 个工具 ({}ms)",
                                report.name,
                                report.tools.len(),
                                report.latency_ms
                            )
                        } else {
                            format!("「{}」探测失败: {}", report.name, report.error)
                        };
                        let is_err = !report.ok;
                        st.inspect_results.insert(cache_key, report);
                        app.set_toast(msg, is_err, cx);
                        app.trigger_mcp_hub_refresh(cx);
                    }
                    Err(e) => {
                        app.set_toast(format!("探测 MCP 失败: {e}"), true, cx);
                    }
                }
                cx.notify();
            });
        })
        .detach();
    }

    pub(super) fn restart_mcp_hub_shared_process(
        &self,
        id: String,
        name: String,
        cx: &mut Context<Self>,
    ) {
        let daemon = self.daemon.clone();
        cx.spawn(async move |this, cx| {
            let res = cx
                .background_executor()
                .spawn(async move { daemon.mcp_restart_shared(&id) })
                .await;
            let _ = this.update(cx, |app, cx| match res {
                Ok(st) => {
                    app.set_toast(
                        format!("已重启「{name}」共享进程 (PID={})", st.pid),
                        false,
                        cx,
                    );
                    app.trigger_mcp_hub_refresh(cx);
                }
                Err(e) => app.set_toast(format!("重启共享进程失败: {e}"), true, cx),
            });
        })
        .detach();
    }

    pub(super) fn render_mcp_hub_section(&self, cx: &mut Context<Self>) -> gpui::Div {
        let p = self.palette;
        let (
            overview_opt,
            loading,
            syncing,
            last_error,
            inspecting_keys,
            inspect_results,
            editor_open,
            editing_id,
            transport,
            shared_process,
            normalize_agy,
            name_input,
            command_input,
            args_input,
            url_input,
            secrets_input,
        ) = {
            let st = cx.default_global::<McpHubUiState>();
            (
                st.overview.clone(),
                st.loading,
                st.syncing,
                st.last_error.clone(),
                st.inspecting_keys.clone(),
                st.inspect_results.clone(),
                st.editor_open,
                st.editing_id.clone(),
                st.transport.clone(),
                st.shared_process,
                st.normalize_agy,
                st.name_input.clone(),
                st.command_input.clone(),
                st.args_input.clone(),
                st.url_input.clone(),
                st.secrets_input.clone(),
            )
        };

        let mut root = div().flex().flex_col().gap_4();

        // Top summary + action bar
        let (proxy_running, proxy_url, managed_cnt, discovered_cnt, shared_running_cnt, installed_agents, syncable_agents) =
            match &overview_opt {
                Some(ov) => (
                    ov.proxy_running,
                    ov.proxy_base_url.clone(),
                    ov.managed.len(),
                    ov.discovered.len(),
                    ov.shared_processes.iter().filter(|s| s.running).count(),
                    ov.installed_agents.clone(),
                    if ov.syncable_agents.is_empty() {
                        vec![
                            "claude".into(),
                            "codex".into(),
                            "agy".into(),
                            "gemini".into(),
                            "cursor".into(),
                            "opencode".into(),
                            "copilot".into(),
                        ]
                    } else {
                        ov.syncable_agents.clone()
                    },
                ),
                None => (
                    false,
                    String::new(),
                    0,
                    0,
                    0,
                    Vec::new(),
                    vec![
                        "claude".into(),
                        "codex".into(),
                        "agy".into(),
                        "gemini".into(),
                        "cursor".into(),
                        "opencode".into(),
                        "copilot".into(),
                    ],
                ),
            };

        let summary_bar = div()
            .flex()
            .flex_col()
            .gap_2p5()
            .p_3()
            .rounded(px(8.0))
            .bg(p.bg_sidebar)
            .border_1()
            .border_color(p.border)
            .child(
                div()
                    .flex()
                    .flex_wrap()
                    .items_center()
                    .justify_between()
                    .gap_2()
                    .child(
                        div()
                            .flex()
                            .flex_wrap()
                            .items_center()
                            .gap_2()
                            .child(
                                div()
                                    .px_2()
                                    .py_0p5()
                                    .rounded(px(4.0))
                                    .bg(if proxy_running {
                                        p.success_bg
                                    } else {
                                        p.warning_bg
                                    })
                                    .text_size(crate::theme::ui_px(10.5))
                                    .font_weight(FontWeight::MEDIUM)
                                    .text_color(if proxy_running {
                                        p.success
                                    } else {
                                        p.warning
                                    })
                                    .child(if proxy_running {
                                        format!("● 本地代理就绪 ({proxy_url})")
                                    } else {
                                        "○ 本地代理未就绪（需重启新版 hived）".to_string()
                                    }),
                            )
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(11.0))
                                    .text_color(p.text_secondary)
                                    .child(format!(
                                        "托管 {managed_cnt} · 本机探测 {discovered_cnt} · 共享进程运行中 {shared_running_cnt}"
                                    )),
                            ),
                    )
                    .child(
                        div()
                            .flex()
                            .flex_wrap()
                            .items_center()
                            .gap_1p5()
                            .child(
                                div()
                                    .id("mcp-hub-refresh")
                                    .px_2p5()
                                    .py_1()
                                    .rounded(px(5.0))
                                    .bg(p.bg_elevated)
                                    .border_1()
                                    .border_color(p.border_strong)
                                    .text_size(crate::theme::ui_px(11.0))
                                    .text_color(p.text_primary)
                                    .cursor(CursorStyle::PointingHand)
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| {
                                            app.trigger_mcp_hub_refresh(cx);
                                        }),
                                    )
                                    .child(if loading { "探测中..." } else { "↻ 重新探测" }),
                            )
                            .child(
                                div()
                                    .id("mcp-hub-sync-all")
                                    .px_2p5()
                                    .py_1()
                                    .rounded(px(5.0))
                                    .bg(p.bg_elevated)
                                    .border_1()
                                    .border_color(p.border_strong)
                                    .text_size(crate::theme::ui_px(11.0))
                                    .text_color(p.accent)
                                    .cursor(CursorStyle::PointingHand)
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .tooltip(ui_tooltip(
                                        "同步托管 MCP 到本机已安装 CLI",
                                        "普通项直连，含密钥项自动注入 hive mcp-exec，共享进程/认证远端项自动注入 hive mcp-connect 代理",
                                        p,
                                    ))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| {
                                            app.sync_mcp_hub_agents(Vec::new(), cx);
                                        }),
                                    )
                                    .child(if syncing {
                                        "同步中..."
                                    } else {
                                        "⇅ 同步到全部 CLI"
                                    }),
                            )
                            .child(
                                div()
                                    .id("mcp-hub-add-btn")
                                    .px_2p5()
                                    .py_1()
                                    .rounded(px(5.0))
                                    .bg(p.accent)
                                    .text_size(crate::theme::ui_px(11.0))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .text_color(p.bg_canvas)
                                    .cursor(CursorStyle::PointingHand)
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, window, cx| {
                                            app.open_mcp_hub_editor(None, window, cx);
                                        }),
                                    )
                                    .child("＋ 新增托管 MCP"),
                            ),
                    ),
            )
            .when(!installed_agents.is_empty(), |this| {
                this.child(
                    div()
                        .text_size(crate::theme::ui_px(10.5))
                        .text_color(p.text_muted)
                        .child(format!(
                            "已检测本机可同步 CLI：{}（由原生智能体调用，密钥隔离与共享进程由 hived 本地代理透明托管）",
                            installed_agents.join(" · ")
                        )),
                )
            })
            .when_some(last_error, |this, err| {
                this.child(
                    div()
                        .text_size(crate::theme::ui_px(11.0))
                        .text_color(p.danger)
                        .child(err),
                )
            });

        root = root.child(summary_bar);

        // Inline Add / Edit Managed MCP Form
        if editor_open {
            let is_http = transport == "http";
            let form_title = if editing_id.is_some() {
                "编辑 Hive 托管 MCP"
            } else {
                "新增 Hive 托管 MCP"
            };
            let mut form_card = div()
                .flex()
                .flex_col()
                .gap_2p5()
                .p_3()
                .rounded(px(8.0))
                .bg(p.bg_elevated)
                .border_1()
                .border_color(p.accent)
                .child(
                    div()
                        .flex()
                        .items_center()
                        .justify_between()
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(12.5))
                                .font_weight(FontWeight::SEMIBOLD)
                                .text_color(p.text_primary)
                                .child(form_title),
                        )
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .gap_1()
                                .child(transport_pill(
                                    "mcp-form-t-stdio",
                                    "stdio 本地命令",
                                    !is_http,
                                    p,
                                    cx.listener(|_, _, _, cx| {
                                        cx.default_global::<McpHubUiState>().transport =
                                            "stdio".into();
                                        cx.notify();
                                    }),
                                ))
                                .child(transport_pill(
                                    "mcp-form-t-http",
                                    "http 远端服务",
                                    is_http,
                                    p,
                                    cx.listener(|_, _, _, cx| {
                                        let st = cx.default_global::<McpHubUiState>();
                                        st.transport = "http".into();
                                        st.shared_process = false;
                                        cx.notify();
                                    }),
                                )),
                        ),
                );

            if let Some(f) = name_input {
                form_card = form_card.child(labeled_field("名称", f, p));
            }
            if is_http {
                if let Some(f) = url_input {
                    form_card = form_card.child(labeled_field("服务 URL", f, p));
                }
                if let Some(f) = secrets_input {
                    form_card = form_card.child(labeled_field(
                        "受保护 HTTP Headers（hived 服务端代理注入，不写明文给 CLI）",
                        f,
                        p,
                    ));
                }
            } else {
                if let Some(f) = command_input {
                    form_card = form_card.child(labeled_field("启动命令 (command)", f, p));
                }
                if let Some(f) = args_input {
                    form_card = form_card.child(labeled_field("启动参数 (args)", f, p));
                }
                if let Some(f) = secrets_input {
                    form_card = form_card.child(labeled_field(
                        "受保护环境变量 (env，通过 hive mcp-exec 隔离注入)",
                        f,
                        p,
                    ));
                }
            }

            let toggles = div()
                .flex()
                .flex_wrap()
                .items_center()
                .gap_2()
                .when(!is_http, |this| {
                    this.child(option_chip(
                        "mcp-form-shared",
                        if shared_process {
                            "☑ 共享进程模式（多 Agent 复用同一 hived 托管进程）"
                        } else {
                            "☐ 共享进程模式（多 Agent 复用同一 hived 托管进程）"
                        },
                        shared_process,
                        p,
                        cx.listener(|_, _, _, cx| {
                            let st = cx.default_global::<McpHubUiState>();
                            st.shared_process = !st.shared_process;
                            cx.notify();
                        }),
                    ))
                })
                .child(option_chip(
                    "mcp-form-agy-norm",
                    if normalize_agy {
                        "☑ 自动修补 Antigravity (agy) array Schema 兼容"
                    } else {
                        "☐ 自动修补 Antigravity (agy) array Schema 兼容"
                    },
                    normalize_agy,
                    p,
                    cx.listener(|_, _, _, cx| {
                        let st = cx.default_global::<McpHubUiState>();
                        st.normalize_agy = !st.normalize_agy;
                        cx.notify();
                    }),
                ));

            form_card = form_card.child(toggles).child(
                div()
                    .flex()
                    .items_center()
                    .justify_end()
                    .gap_2()
                    .child(
                        div()
                            .id("mcp-form-cancel")
                            .px_3()
                            .py_1()
                            .rounded(px(5.0))
                            .bg(p.bg_sidebar)
                            .border_1()
                            .border_color(p.border_strong)
                            .text_size(crate::theme::ui_px(11.5))
                            .text_color(p.text_secondary)
                            .cursor(CursorStyle::PointingHand)
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|_, _, _, cx| {
                                    cx.default_global::<McpHubUiState>().editor_open = false;
                                    cx.notify();
                                }),
                            )
                            .child("取消"),
                    )
                    .child(
                        div()
                            .id("mcp-form-save")
                            .px_3()
                            .py_1()
                            .rounded(px(5.0))
                            .bg(p.accent)
                            .text_size(crate::theme::ui_px(11.5))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(p.bg_canvas)
                            .cursor(CursorStyle::PointingHand)
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.submit_mcp_hub_editor(cx);
                                }),
                            )
                            .child("保存托管配置"),
                    ),
            );
            root = root.child(form_card);
        }

        // Section A: Hive Managed MCP Servers
        let managed_list = overview_opt
            .as_ref()
            .map(|o| o.managed.clone())
            .unwrap_or_default();
        let mut managed_section = div().flex().flex_col().gap_2().child(
            div()
                .flex()
                .items_center()
                .justify_between()
                .child(
                    div()
                        .text_size(crate::theme::ui_px(12.5))
                        .font_weight(FontWeight::SEMIBOLD)
                        .text_color(p.text_primary)
                        .child(format!("Hive 统一托管 MCP ({})", managed_list.len())),
                )
                .child(
                    div()
                        .text_size(crate::theme::ui_px(10.5))
                        .text_color(p.text_muted)
                        .child("支持按智能体粒度开关、密钥隔离与 hived 共享进程复用"),
                ),
        );

        if managed_list.is_empty() {
            managed_section = managed_section.child(
                div()
                    .p_3()
                    .rounded(px(8.0))
                    .bg(p.bg_sidebar)
                    .border_1()
                    .border_color(p.border)
                    .text_size(crate::theme::ui_px(11.5))
                    .text_color(p.text_muted)
                    .child("暂无 Hive 托管 MCP。可从下方「本机自动探测到的 MCP」一键导入托管，或点击右上角「＋ 新增托管 MCP」。"),
            );
        } else {
            for (idx, srv) in managed_list.into_iter().enumerate() {
                let cache_key = format!("managed:{}", srv.id);
                let is_inspecting = inspecting_keys.contains(&cache_key);
                let inspect_res = inspect_results.get(&cache_key).cloned();
                managed_section = managed_section.child(self.render_managed_mcp_card(
                    idx,
                    srv,
                    &syncable_agents,
                    is_inspecting,
                    inspect_res,
                    cx,
                ));
            }
        }
        root = root.child(managed_section);

        // Section B: Auto-Discovered Local MCP Servers (12 AI CLIs)
        let discovered_list = overview_opt
            .as_ref()
            .map(|o| o.discovered.clone())
            .unwrap_or_default();
        let mut discovered_section = div().flex().flex_col().gap_2().child(
            div()
                .flex()
                .items_center()
                .justify_between()
                .child(
                    div()
                        .text_size(crate::theme::ui_px(12.5))
                        .font_weight(FontWeight::SEMIBOLD)
                        .text_color(p.text_primary)
                        .child(format!(
                            "本机自动探测到的外部 MCP ({})",
                            discovered_list.len()
                        )),
                )
                .child(
                    div()
                        .text_size(crate::theme::ui_px(10.5))
                        .text_color(p.text_muted)
                        .child("自动扫描 Claude / Codex / Agy / Gemini / Cursor / OpenCode / Copilot 等全局与项目配置"),
                ),
        );

        if discovered_list.is_empty() {
            discovered_section = discovered_section.child(
                div()
                    .p_3()
                    .rounded(px(8.0))
                    .bg(p.bg_sidebar)
                    .border_1()
                    .border_color(p.border)
                    .text_size(crate::theme::ui_px(11.5))
                    .text_color(p.text_muted)
                    .child(if loading {
                        "正在并发扫描本机各 AI CLI 配置文件..."
                    } else {
                        "未在常见 AI CLI 配置文件中探测到其他外部 MCP 服务。"
                    }),
            );
        } else {
            for (idx, srv) in discovered_list.into_iter().enumerate() {
                let cache_key = format!("disc:{}", srv.key);
                let is_inspecting = inspecting_keys.contains(&cache_key);
                let inspect_res = inspect_results.get(&cache_key).cloned();
                discovered_section = discovered_section.child(self.render_discovered_mcp_card(
                    idx,
                    srv,
                    is_inspecting,
                    inspect_res,
                    cx,
                ));
            }
        }
        root = root.child(discovered_section);

        root
    }

    fn render_managed_mcp_card(
        &self,
        idx: usize,
        srv: McpManagedServerDto,
        syncable_agents: &[String],
        is_inspecting: bool,
        inspect_res: Option<McpInspectResultDto>,
        cx: &mut Context<Self>,
    ) -> impl IntoElement {
        let p = self.palette;
        let delivery_label = delivery_mode_badge_label(&srv.delivery_mode);
        let endpoint_summary = if srv.transport == "http" {
            srv.url.clone()
        } else if srv.args.is_empty() {
            srv.command.clone()
        } else {
            format!("{} {}", srv.command, srv.args.join(" "))
        };

        let id_toggle = srv.id.clone();
        let next_enabled = !srv.enabled;
        let id_shared = srv.id.clone();
        let next_shared = !srv.shared_process;
        let id_inspect = srv.id.clone();
        let cache_key = format!("managed:{}", srv.id);
        let id_restart = srv.id.clone();
        let name_restart = srv.name.clone();
        let srv_edit = srv.clone();
        let id_del = srv.id.clone();
        let name_del = srv.name.clone();

        let shared_running_text = srv.shared_runtime.as_ref().and_then(|rt| {
            if rt.running {
                Some(format!("● 运行中 PID {} · {} 次调用", rt.pid, rt.request_count))
            } else if !rt.last_error.is_empty() {
                Some(format!("⚠ 异常: {}", rt.last_error))
            } else {
                None
            }
        });

        let disabled_set: HashSet<String> = srv
            .disabled_agents
            .iter()
            .map(|a| a.to_lowercase())
            .collect();

        let mut agent_chips = div().flex().flex_wrap().items_center().gap_1();
        for (a_idx, agent) in syncable_agents.iter().enumerate() {
            let enabled_for_agent = !disabled_set.contains(&agent.to_lowercase());
            let id_a = srv.id.clone();
            let agent_name = agent.clone();
            agent_chips = agent_chips.child(
                div()
                    .id(("mcp-m-ag", idx * 32 + a_idx))
                    .flex()
                    .items_center()
                    .gap_1()
                    .px_1p5()
                    .py_0p5()
                    .rounded(px(4.0))
                    .border_1()
                    .border_color(if enabled_for_agent {
                        p.accent
                    } else {
                        p.border
                    })
                    .bg(if enabled_for_agent {
                        p.accent_bg
                    } else {
                        p.bg_canvas
                    })
                    .cursor(CursorStyle::PointingHand)
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(move |app, _, _, cx| {
                            app.toggle_mcp_hub_agent(
                                id_a.clone(),
                                agent_name.clone(),
                                !enabled_for_agent,
                                cx,
                            );
                        }),
                    )
                    .child(agent_brand_icon(
                        agent,
                        11.0,
                        if enabled_for_agent {
                            p.text_primary
                        } else {
                            p.text_muted
                        },
                    ))
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(10.0))
                            .text_color(if enabled_for_agent {
                                p.text_primary
                            } else {
                                p.text_muted
                            })
                            .child(agent.clone()),
                    ),
            );
        }

        let mut card = div()
            .id(("mcp-managed-card", idx))
            .flex()
            .flex_col()
            .gap_2()
            .p_3()
            .rounded(px(8.0))
            .bg(p.bg_sidebar)
            .border_1()
            .border_color(if srv.enabled { p.border_strong } else { p.border })
            .when(!srv.enabled, |this| this.opacity(0.68))
            .child(
                div()
                    .flex()
                    .flex_wrap()
                    .items_center()
                    .justify_between()
                    .gap_2()
                    .child(
                        div()
                            .flex()
                            .flex_wrap()
                            .items_center()
                            .gap_1p5()
                            .min_w_0()
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(12.5))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .text_color(p.text_primary)
                                    .child(srv.name.clone()),
                            )
                            .child(small_badge(&srv.transport, p.info, p.info_bg))
                            .child(small_badge(
                                delivery_label,
                                if srv.delivery_mode == "shared_proxy"
                                    || srv.delivery_mode == "http_proxy"
                                {
                                    p.accent
                                } else {
                                    p.text_secondary
                                },
                                p.bg_elevated,
                            ))
                            .when(srv.has_secrets, |this| {
                                let keys = if srv.transport == "http" {
                                    srv.header_keys.join(", ")
                                } else {
                                    srv.env_keys.join(", ")
                                };
                                this.child(small_badge(
                                    &format!("🔒 {keys}"),
                                    p.warning,
                                    p.warning_bg,
                                ))
                            })
                            .when_some(shared_running_text, |this, txt| {
                                this.child(small_badge(&txt, p.success, p.success_bg))
                            }),
                    )
                    .child(
                        div()
                            .flex()
                            .flex_wrap()
                            .items_center()
                            .gap_1()
                            .child(action_btn(
                                ("mcp-m-en", idx),
                                if srv.enabled { "已启用" } else { "已停用" },
                                if srv.enabled { p.success } else { p.text_muted },
                                p,
                                cx.listener(move |app, _, _, cx| {
                                    app.toggle_mcp_hub_enabled(id_toggle.clone(), next_enabled, cx);
                                }),
                            ))
                            .when(srv.transport == "stdio", |this| {
                                this.child(action_btn(
                                    ("mcp-m-sh", idx),
                                    if srv.shared_process {
                                        "共享进程: 开"
                                    } else {
                                        "共享进程: 关"
                                    },
                                    if srv.shared_process {
                                        p.accent
                                    } else {
                                        p.text_secondary
                                    },
                                    p,
                                    cx.listener(move |app, _, _, cx| {
                                        app.toggle_mcp_hub_shared(
                                            id_shared.clone(),
                                            next_shared,
                                            cx,
                                        );
                                    }),
                                ))
                            })
                            .child(action_btn(
                                ("mcp-m-insp", idx),
                                if is_inspecting {
                                    "探测中..."
                                } else {
                                    "测试工具"
                                },
                                p.text_primary,
                                p,
                                cx.listener(move |app, _, _, cx| {
                                    app.inspect_mcp_hub_server(
                                        cache_key.clone(),
                                        Some(id_inspect.clone()),
                                        None,
                                        cx,
                                    );
                                }),
                            ))
                            .when(srv.shared_process && srv.enabled, |this| {
                                this.child(action_btn(
                                    ("mcp-m-rst", idx),
                                    "重启进程",
                                    p.warning,
                                    p,
                                    cx.listener(move |app, _, _, cx| {
                                        app.restart_mcp_hub_shared_process(
                                            id_restart.clone(),
                                            name_restart.clone(),
                                            cx,
                                        );
                                    }),
                                ))
                            })
                            .child(action_btn(
                                ("mcp-m-edit", idx),
                                "编辑",
                                p.text_secondary,
                                p,
                                cx.listener(move |app, _, window, cx| {
                                    app.open_mcp_hub_editor(Some(srv_edit.clone()), window, cx);
                                }),
                            ))
                            .child(action_btn(
                                ("mcp-m-del", idx),
                                "删除",
                                p.danger,
                                p,
                                cx.listener(move |app, _, _, cx| {
                                    app.delete_mcp_hub_server(
                                        id_del.clone(),
                                        name_del.clone(),
                                        cx,
                                    );
                                }),
                            )),
                    ),
            )
            .child(
                div()
                    .text_size(crate::theme::ui_px(11.0))
                    .text_color(p.text_muted)
                    .truncate()
                    .child(endpoint_summary),
            )
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_2()
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(10.0))
                            .text_color(p.text_muted)
                            .child("启用智能体:"),
                    )
                    .child(agent_chips),
            );

        if let Some(res) = inspect_res {
            card = card.child(render_inspect_result_panel(&res, p));
        }
        card
    }

    fn render_discovered_mcp_card(
        &self,
        idx: usize,
        srv: McpDiscoveredServerDto,
        is_inspecting: bool,
        inspect_res: Option<McpInspectResultDto>,
        cx: &mut Context<Self>,
    ) -> impl IntoElement {
        let p = self.palette;
        let endpoint_summary = if srv.transport == "http" {
            srv.url.clone()
        } else if srv.args.is_empty() {
            srv.command.clone()
        } else {
            format!("{} {}", srv.command, srv.args.join(" "))
        };
        let files_hint = srv
            .sources
            .iter()
            .map(|s| format!("{} ({}): {}", s.agent, s.scope, s.file_path))
            .collect::<Vec<_>>()
            .join(" | ");

        let key_copy = srv.key.clone();
        let name_copy = srv.name.clone();
        let key_move = srv.key.clone();
        let name_move = srv.name.clone();
        let key_insp = srv.key.clone();
        let cache_key = format!("disc:{}", srv.key);

        let mut source_badges = div().flex().flex_wrap().items_center().gap_1();
        for src in &srv.sources {
            source_badges = source_badges.child(
                div()
                    .flex()
                    .items_center()
                    .gap_1()
                    .px_1p5()
                    .py_0p5()
                    .rounded(px(4.0))
                    .bg(p.bg_elevated)
                    .border_1()
                    .border_color(p.border)
                    .child(agent_brand_icon(&src.agent, 11.0, p.text_secondary))
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(10.0))
                            .text_color(p.text_secondary)
                            .child(format!("{}·{}", src.agent, src.scope)),
                    ),
            );
        }

        let mut card = div()
            .id(("mcp-disc-card", idx))
            .flex()
            .flex_col()
            .gap_1p5()
            .p_3()
            .rounded(px(8.0))
            .bg(p.bg_sidebar)
            .border_1()
            .border_color(p.border)
            .child(
                div()
                    .flex()
                    .flex_wrap()
                    .items_center()
                    .justify_between()
                    .gap_2()
                    .child(
                        div()
                            .flex()
                            .flex_wrap()
                            .items_center()
                            .gap_1p5()
                            .min_w_0()
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(12.0))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .text_color(p.text_primary)
                                    .child(srv.name.clone()),
                            )
                            .child(small_badge(&srv.transport, p.info, p.info_bg))
                            .child(source_badges)
                            .when(srv.already_managed, |this| {
                                this.child(small_badge("已纳管", p.success, p.success_bg))
                            }),
                    )
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .gap_1()
                            .child(action_btn(
                                ("mcp-d-insp", idx),
                                if is_inspecting {
                                    "探测中..."
                                } else {
                                    "测试工具"
                                },
                                p.text_secondary,
                                p,
                                cx.listener(move |app, _, _, cx| {
                                    app.inspect_mcp_hub_server(
                                        cache_key.clone(),
                                        None,
                                        Some(key_insp.clone()),
                                        cx,
                                    );
                                }),
                            ))
                            .when(!srv.already_managed, |this| {
                                this.child(action_btn(
                                    ("mcp-d-copy", idx),
                                    "复制托管",
                                    p.accent,
                                    p,
                                    cx.listener(move |app, _, _, cx| {
                                        app.import_mcp_hub_discovered(
                                            key_copy.clone(),
                                            name_copy.clone(),
                                            false,
                                            cx,
                                        );
                                    }),
                                ))
                                .child(action_btn(
                                    ("mcp-d-move", idx),
                                    "迁移托管",
                                    p.warning,
                                    p,
                                    cx.listener(move |app, _, _, cx| {
                                        app.import_mcp_hub_discovered(
                                            key_move.clone(),
                                            name_move.clone(),
                                            true,
                                            cx,
                                        );
                                    }),
                                ))
                            }),
                    ),
            )
            .child(
                div()
                    .text_size(crate::theme::ui_px(11.0))
                    .text_color(p.text_secondary)
                    .truncate()
                    .child(endpoint_summary),
            )
            .child(
                div()
                    .text_size(crate::theme::ui_px(10.0))
                    .text_color(p.text_muted)
                    .truncate()
                    .child(files_hint),
            );

        if let Some(res) = inspect_res {
            card = card.child(render_inspect_result_panel(&res, p));
        }
        card
    }
}

fn render_inspect_result_panel(res: &McpInspectResultDto, p: ThemePalette) -> gpui::Div {
    let mut panel = div()
        .mt_1()
        .p_2()
        .rounded(px(6.0))
        .bg(p.bg_canvas)
        .border_1()
        .border_color(if res.ok { p.success } else { p.danger })
        .flex()
        .flex_col()
        .gap_1();

    if !res.ok {
        return panel.child(
            div()
                .text_size(crate::theme::ui_px(11.0))
                .text_color(p.danger)
                .child(format!("✗ 探测失败 ({}ms): {}", res.latency_ms, res.error)),
        );
    }

    let header = if res.server_info.is_empty() {
        format!(
            "✓ 连通正常 ({}ms) · 共发现 {} 个工具",
            res.latency_ms,
            res.tools.len()
        )
    } else {
        format!(
            "✓ {} ({}ms) · 共发现 {} 个工具",
            res.server_info,
            res.latency_ms,
            res.tools.len()
        )
    };
    panel = panel.child(
        div()
            .text_size(crate::theme::ui_px(11.0))
            .font_weight(FontWeight::MEDIUM)
            .text_color(p.success)
            .child(header),
    );

    if !res.tools.is_empty() {
        let mut chips = div().flex().flex_wrap().gap_1();
        for tool in res.tools.iter().take(24) {
            chips = chips.child(
                div()
                    .px_1p5()
                    .py_0p5()
                    .rounded(px(4.0))
                    .bg(p.bg_elevated)
                    .border_1()
                    .border_color(p.border)
                    .text_size(crate::theme::ui_px(10.0))
                    .text_color(p.text_primary)
                    .child(tool.name.clone()),
            );
        }
        if res.tools.len() > 24 {
            chips = chips.child(
                div()
                    .text_size(crate::theme::ui_px(10.0))
                    .text_color(p.text_muted)
                    .child(format!("… 其余 {} 个工具", res.tools.len() - 24)),
            );
        }
        panel = panel.child(chips);
    }
    panel
}

fn labeled_field(label: &str, field: Entity<TextField>, p: ThemePalette) -> gpui::Div {
    div()
        .flex()
        .flex_col()
        .gap_1()
        .child(
            div()
                .text_size(crate::theme::ui_px(10.5))
                .text_color(p.text_secondary)
                .child(label.to_string()),
        )
        .child(
            div()
                .px_2()
                .py_1()
                .rounded(px(5.0))
                .bg(p.bg_shell_input)
                .border_1()
                .border_color(p.border_strong)
                .child(field),
        )
}

fn transport_pill<F>(
    id: &'static str,
    label: &'static str,
    active: bool,
    p: ThemePalette,
    on_click: F,
) -> impl IntoElement
where
    F: Fn(&gpui::MouseDownEvent, &mut Window, &mut gpui::App) + 'static,
{
    div()
        .id(id)
        .px_2()
        .py_0p5()
        .rounded(px(4.0))
        .border_1()
        .border_color(if active { p.accent } else { p.border })
        .bg(if active { p.accent_bg } else { p.bg_sidebar })
        .text_size(crate::theme::ui_px(10.5))
        .text_color(if active { p.accent } else { p.text_secondary })
        .cursor(CursorStyle::PointingHand)
        .on_mouse_down(MouseButton::Left, on_click)
        .child(label)
}

fn option_chip<F>(
    id: &'static str,
    label: &'static str,
    active: bool,
    p: ThemePalette,
    on_click: F,
) -> impl IntoElement
where
    F: Fn(&gpui::MouseDownEvent, &mut Window, &mut gpui::App) + 'static,
{
    div()
        .id(id)
        .px_2()
        .py_1()
        .rounded(px(5.0))
        .border_1()
        .border_color(if active { p.accent } else { p.border })
        .bg(if active { p.accent_bg } else { p.bg_sidebar })
        .text_size(crate::theme::ui_px(11.0))
        .text_color(if active { p.text_primary } else { p.text_secondary })
        .cursor(CursorStyle::PointingHand)
        .on_mouse_down(MouseButton::Left, on_click)
        .child(label)
}

fn small_badge(label: &str, fg: gpui::Hsla, bg: gpui::Hsla) -> gpui::Div {
    div()
        .px_1p5()
        .py_0p5()
        .rounded(px(4.0))
        .bg(bg)
        .text_size(crate::theme::ui_px(10.0))
        .font_weight(FontWeight::MEDIUM)
        .text_color(fg)
        .child(label.to_string())
}

fn action_btn<F>(
    id: (&'static str, usize),
    label: &'static str,
    fg: gpui::Hsla,
    p: ThemePalette,
    on_click: F,
) -> impl IntoElement
where
    F: Fn(&gpui::MouseDownEvent, &mut Window, &mut gpui::App) + 'static,
{
    div()
        .id(id)
        .px_2()
        .py_0p5()
        .rounded(px(4.0))
        .bg(p.bg_elevated)
        .border_1()
        .border_color(p.border)
        .text_size(crate::theme::ui_px(10.5))
        .text_color(fg)
        .cursor(CursorStyle::PointingHand)
        .hover(move |s| s.bg(p.bg_hover))
        .on_mouse_down(MouseButton::Left, on_click)
        .child(label)
}

pub(crate) fn delivery_mode_badge_label(mode: &str) -> &'static str {
    match mode {
        "shared_proxy" => "共享进程代理",
        "http_proxy" => "认证头代理中继",
        "exec_wrapper" => "密钥隔离 exec",
        _ => "原生直连",
    }
}

pub(crate) fn parse_mcp_args(raw: &str) -> Vec<String> {
    let mut out = Vec::new();
    let mut cur = String::new();
    let mut in_quote: Option<char> = None;
    for ch in raw.chars() {
        if let Some(q) = in_quote {
            if ch == q {
                in_quote = None;
            } else {
                cur.push(ch);
            }
            continue;
        }
        match ch {
            '"' | '\'' => in_quote = Some(ch),
            c if c.is_whitespace() => {
                if !cur.is_empty() {
                    out.push(std::mem::take(&mut cur));
                }
            }
            c => cur.push(c),
        }
    }
    if !cur.is_empty() {
        out.push(cur);
    }
    out
}

pub(crate) fn parse_mcp_kv_pairs(raw: &str) -> BTreeMap<String, String> {
    let mut out = BTreeMap::new();
    for part in raw.split(|c| c == '\n' || c == ';') {
        let trimmed = part.trim();
        if trimmed.is_empty() {
            continue;
        }
        if let Some((k, v)) = trimmed.split_once('=') {
            let key = k.trim();
            if !key.is_empty() {
                out.insert(key.to_string(), v.trim().to_string());
            }
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_parse_mcp_args_and_kv_pairs() {
        assert_eq!(
            parse_mcp_args(r#"-y "@modelcontextprotocol/server-github" --flag 'hello world'"#),
            vec![
                "-y",
                "@modelcontextprotocol/server-github",
                "--flag",
                "hello world"
            ]
        );
        let kv = parse_mcp_kv_pairs("GITHUB_TOKEN=ghp_123; Authorization=Bearer abc=def\nEMPTY=");
        assert_eq!(kv.get("GITHUB_TOKEN").map(String::as_str), Some("ghp_123"));
        assert_eq!(
            kv.get("Authorization").map(String::as_str),
            Some("Bearer abc=def")
        );
        assert_eq!(kv.get("EMPTY").map(String::as_str), Some(""));
        assert_eq!(delivery_mode_badge_label("shared_proxy"), "共享进程代理");
        assert_eq!(delivery_mode_badge_label("exec_wrapper"), "密钥隔离 exec");
        assert_eq!(delivery_mode_badge_label("http_proxy"), "认证头代理中继");
        assert_eq!(delivery_mode_badge_label("direct"), "原生直连");
    }
}
