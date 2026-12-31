use std::collections::HashSet;
use std::path::{Path, PathBuf};

use gpui::{
    Context, CursorStyle, Entity, EntityId, Focusable, FontWeight, Global, IntoElement,
    KeyDownEvent, MouseButton, SharedString, Window, div, prelude::*, px, rgba,
};

use crate::icons::{UiIcon, agent_brand_icon, ui_icon, ui_rich_tooltip, ui_tooltip};
use crate::models::{
    CreateProjectTabMode, Member, QuickCommand, SettingsCategory, SubRepoSpec, TemplateRoleDto,
    WorktreeBranchMatch, WorktreeBranchMode, WorktreeRepoRow, aggregate_candidate_branches,
};
use crate::text_input::{TextField, TextFieldEvent};
use crate::theme::ThemeId;
use crate::workspace::settings_view::{
    discover_installed_agent_clis, first_class_agent_clis, model_presets_for_driver,
};
use crate::workspace::{ModalState, RightInspectorTab, SubRepoSelection, WorkspaceApp};

#[derive(Default)]
struct ModalSubscribedFields {
    ids: HashSet<EntityId>,
}

impl Global for ModalSubscribedFields {}

fn ensure_notify_on_field_change(field: &Entity<TextField>, cx: &mut Context<WorkspaceApp>) {
    let id = field.entity_id();
    let should_sub = cx.default_global::<ModalSubscribedFields>().ids.insert(id);
    if should_sub {
        cx.subscribe(field, |_, _, ev: &TextFieldEvent, cx| {
            if matches!(ev, TextFieldEvent::Changed(_)) {
                cx.notify();
            }
        })
        .detach();
    }
}

#[derive(Clone)]
pub struct PaletteItem {
    pub category: &'static str,
    pub label: String,
    pub detail: String,
    pub action: PaletteAction,
}

#[derive(Clone)]
pub enum PaletteAction {
    SwitchSession(String),
    SelectMember { session_id: String, member: String },
    LaunchOrStopMember(String),
    TransferLockTo(String),
    TogglePauseMember(Member),
    SwitchModelMember { name: String, current_model: String },
    RenameMember(String),
    RemoveMember(String),
    OpenFile { root_dir: String, rel_path: String },
    #[allow(dead_code)]
    RunQuickCommand(QuickCommand),
    SwitchTheme(ThemeId),
    OpenSettings(Option<SettingsCategory>),
    OpenThemePickerModal,
    OpenShell,
    OpenWebModal,
    AddProjectFolder,
    NewSession,
    AddWorker,
    ArchiveCurrentSession,
    BuildProjectAtlas,
    OpenProjectAtlas,
    OpenBoardMemoryDrawer,
    OpenBoardTriggersDrawer,
    ToggleRightPanel,
    ToggleLeftPanel,
    ToggleSplitPane,
    ToggleFindBar,
    ToggleStatusBar,
    ToggleResourcePopover,
    TogglePortsPopover,
    SwitchRightTab(RightInspectorTab),
}

impl WorkspaceApp {
    pub fn command_palette_items(&self, cx: &Context<Self>) -> Vec<PaletteItem> {
        let (raw_query, files_only) = match &self.modal {
            Some(ModalState::CommandPalette {
                query, files_only, ..
            }) => (query.read(cx).text().trim().to_string(), *files_only),
            _ => return Vec::new(),
        };

        let mut items = Vec::new();
        let root_dir = self.git_context.work_dir.clone();

        let (prefix_mode, q) = if files_only {
            (':', raw_query.to_lowercase())
        } else if let Some(rest) = raw_query.strip_prefix('@') {
            ('@', rest.trim().to_lowercase())
        } else if let Some(rest) = raw_query.strip_prefix('#') {
            ('#', rest.trim().to_lowercase())
        } else if let Some(rest) = raw_query.strip_prefix(':') {
            (':', rest.trim().to_lowercase())
        } else if let Some(rest) = raw_query.strip_prefix('>') {
            ('>', rest.trim().to_lowercase())
        } else {
            (' ', raw_query.to_lowercase())
        };

        // Files
        if matches!(prefix_mode, ' ' | ':') {
            for f in &self.fs_entries {
                if f.is_dir {
                    continue;
                }
                items.push(PaletteItem {
                    category: "文件",
                    label: f.name.clone(),
                    detail: f.rel_path.clone(),
                    action: PaletteAction::OpenFile {
                        root_dir: root_dir.clone(),
                        rel_path: f.rel_path.clone(),
                    },
                });
            }
        }

        // Members & Active Member Controls (replacing the old bottom-left member panel)
        if matches!(prefix_mode, ' ' | '@') {
            if let Some(m) = self.active_member().cloned() {
                if !m.is_retired() {
                    items.push(PaletteItem {
                        category: "角色控制",
                        label: format!("启动 / 停止 @{} 原生终端", m.name),
                        detail: format!("{} · {}", m.driver, m.state),
                        action: PaletteAction::LaunchOrStopMember(m.name.clone()),
                    });
                    items.push(PaletteItem {
                        category: "角色控制",
                        label: format!("将代码写锁移交至 @{}", m.name),
                        detail: "lock.transfer".into(),
                        action: PaletteAction::TransferLockTo(m.name.clone()),
                    });
                    items.push(PaletteItem {
                        category: "角色控制",
                        label: if m.is_paused() {
                            format!("恢复 @{} 自动唤醒", m.name)
                        } else {
                            format!("暂停 @{} 自动唤醒", m.name)
                        },
                        detail: "worker.state".into(),
                        action: PaletteAction::TogglePauseMember(m.clone()),
                    });
                    items.push(PaletteItem {
                        category: "角色控制",
                        label: format!("切换 @{} 模型…", m.name),
                        detail: if m.model.is_empty() {
                            "当前: 默认模型".into()
                        } else {
                            format!("当前: {}", m.model)
                        },
                        action: PaletteAction::SwitchModelMember {
                            name: m.name.clone(),
                            current_model: m.model.clone(),
                        },
                    });
                    if !m.is_coord() {
                        items.push(PaletteItem {
                            category: "角色控制",
                            label: format!("重命名角色 @{}…", m.name),
                            detail: "worker.rename".into(),
                            action: PaletteAction::RenameMember(m.name.clone()),
                        });
                    }
                }
                if !m.is_coord() {
                    items.push(PaletteItem {
                        category: "角色控制",
                        label: format!("退役并移除角色 @{}", m.name),
                        detail: "worker.remove".into(),
                        action: PaletteAction::RemoveMember(m.name.clone()),
                    });
                }
            }

            if let Some(st) = &self.session_status {
                for m in &st.members {
                    items.push(PaletteItem {
                        category: "成员",
                        label: format!("@{}", m.name),
                        detail: format!("{} · {} · {}", m.role, m.driver, m.state),
                        action: PaletteAction::SelectMember {
                            session_id: st.session.id.clone(),
                            member: m.name.clone(),
                        },
                    });
                }
            }
        }

        // Sessions
        if matches!(prefix_mode, ' ' | '#') {
            for s in &self.sessions {
                items.push(PaletteItem {
                    category: "Session",
                    label: if s.name.is_empty() {
                        s.id.clone()
                    } else {
                        s.name.clone()
                    },
                    detail: format!("{} · {}", s.id, s.repo_root),
                    action: PaletteAction::SwitchSession(s.id.clone()),
                });
            }
        }

        // Quick Commands & Global Actions
        if matches!(prefix_mode, ' ' | '>') {
            items.push(PaletteItem {
                category: "设置",
                label: "打开设置中心 (⌘,)".into(),
                detail: "外观 / 终端 / 智能体与编排 / 通知与拍板桥 / 远端节点 / 技能与 MCP / 键盘快捷键".into(),
                action: PaletteAction::OpenSettings(None),
            });
            items.push(PaletteItem {
                category: "设置",
                label: "配置飞书 / Telegram 通知与拍板桥".into(),
                detail: "设置中心 · 飞书卡片 / Telegram / Webhook 推送与入站远程拍板监听".into(),
                action: PaletteAction::OpenSettings(Some(SettingsCategory::Notifications)),
            });
            items.push(PaletteItem {
                category: "设置",
                label: "管理远端配对节点 (Remote Peers)".into(),
                detail: "设置中心 · 配对远端 hive serve 节点、Ping 测速与分布式执行".into(),
                action: PaletteAction::OpenSettings(Some(SettingsCategory::RemotePeers)),
            });
            items.push(PaletteItem {
                category: "动作",
                label: "新建普通 Shell 终端 (⌘T)".into(),
                detail: format!("工作目录: {}", self.current_work_dir()),
                action: PaletteAction::OpenShell,
            });
            items.push(PaletteItem {
                category: "动作",
                label: "新建网页浏览 Tab (⌘⇧B)".into(),
                detail: "按需挂载局部 wry WebView".into(),
                action: PaletteAction::OpenWebModal,
            });
            items.push(PaletteItem {
                category: "动作",
                label: "+ 添加项目目录 (⌘O)".into(),
                detail: "打开已有文件夹作为项目".into(),
                action: PaletteAction::AddProjectFolder,
            });
            items.push(PaletteItem {
                category: "动作",
                label: "+ 新建会话 (⌘N)".into(),
                detail: self.current_work_dir(),
                action: PaletteAction::NewSession,
            });
            items.push(PaletteItem {
                category: "动作",
                label: "+ 添加团队角色 (Worker / Verifier)".into(),
                detail: "支持 inherit / readonly / external / worktree / 主责子仓 / 远端节点".into(),
                action: PaletteAction::AddWorker,
            });
            items.push(PaletteItem {
                category: "动作",
                label: "归档当前会话并沉淀记忆…".into(),
                detail: "session.archive · 自动汇总或手写沉淀至 .hive/MEMORY.md".into(),
                action: PaletteAction::ArchiveCurrentSession,
            });
            items.push(PaletteItem {
                category: "协作",
                label: "生成 / 刷新项目拓扑图谱与环境继承 (ATLAS.md)".into(),
                detail: "自动回填存量 Worktree 环境软链与外层引导，并执行 L0/L1 图谱更新".into(),
                action: PaletteAction::BuildProjectAtlas,
            });
            items.push(PaletteItem {
                category: "协作",
                label: "查看 / 编辑项目拓扑图谱 (.hive/ATLAS.md)".into(),
                detail: "在编辑器标签页打开项目模块拓扑与核心入口索引".into(),
                action: PaletteAction::OpenProjectAtlas,
            });
            items.push(PaletteItem {
                category: "协作",
                label: "打开项目记忆 (MEMORY.md) 与角色 SOUL".into(),
                detail: "右栏看板抽屉 · 查看/追加 .hive/MEMORY.md 与编辑 .hive/roles/*.md".into(),
                action: PaletteAction::OpenBoardMemoryDrawer,
            });
            items.push(PaletteItem {
                category: "协作",
                label: "打开当前会话触发器 (Triggers)".into(),
                detail: "右栏看板抽屉 · 条件等待 / 定时 Cron 触发器管理".into(),
                action: PaletteAction::OpenBoardTriggersDrawer,
            });
            items.push(PaletteItem {
                category: "视图",
                label: "开启 / 关闭左右分屏 (⌘D)".into(),
                detail: "中列并排对照双标签页".into(),
                action: PaletteAction::ToggleSplitPane,
            });
            items.push(PaletteItem {
                category: "视图",
                label: "打开 / 关闭页内查找 (⌘F)".into(),
                detail: "搜索终端、代码与 Diff 内容".into(),
                action: PaletteAction::ToggleFindBar,
            });
            items.push(PaletteItem {
                category: "视图",
                label: "折叠 / 展开左栏工作区树 (⌘\\)".into(),
                detail: "释放中列画布空间".into(),
                action: PaletteAction::ToggleLeftPanel,
            });
            items.push(PaletteItem {
                category: "视图",
                label: "折叠 / 展开右栏检视器 (⌘B)".into(),
                detail: "释放中列画布空间".into(),
                action: PaletteAction::ToggleRightPanel,
            });
            items.push(PaletteItem {
                category: "视图",
                label: "切换底部全局状态栏".into(),
                detail: "显示或隐藏底部 24px 状态栏".into(),
                action: PaletteAction::ToggleStatusBar,
            });
            items.push(PaletteItem {
                category: "检视器",
                label: "右栏切至文件资源管理器 (⇧⌘1)".into(),
                detail: "Explorer".into(),
                action: PaletteAction::SwitchRightTab(RightInspectorTab::Explorer),
            });
            items.push(PaletteItem {
                category: "检视器",
                label: "右栏切至源码控制 Git (⇧⌘2)".into(),
                detail: "Source Control".into(),
                action: PaletteAction::SwitchRightTab(RightInspectorTab::SourceControl),
            });
            items.push(PaletteItem {
                category: "检视器",
                label: "右栏切至智能体会话历史 (⇧⌘3)".into(),
                detail: "Agent History · 项目 / Session / 全部".into(),
                action: PaletteAction::SwitchRightTab(RightInspectorTab::AgentHistory),
            });
            items.push(PaletteItem {
                category: "检视器",
                label: "右栏切至协作看板与 PLAN (⇧⌘4)".into(),
                detail: "Board & PLAN".into(),
                action: PaletteAction::SwitchRightTab(RightInspectorTab::BoardPlan),
            });
            items.push(PaletteItem {
                category: "监控",
                label: "打开资源管理器 (CPU / 内存 / PTY / 清理)".into(),
                detail: "Resource Manager".into(),
                action: PaletteAction::ToggleResourcePopover,
            });
            items.push(PaletteItem {
                category: "监控",
                label: "查看工作区与智能体监听端口 (⇧⌘5)".into(),
                detail: "Workspace Ports".into(),
                action: PaletteAction::TogglePortsPopover,
            });

            items.push(PaletteItem {
                category: "外观",
                label: "快速选择配色主题弹窗".into(),
                detail: format!("当前: {}", self.prefs.theme.short_label()),
                action: PaletteAction::OpenThemePickerModal,
            });
            for &tid in ThemeId::ALL {
                items.push(PaletteItem {
                    category: "主题",
                    label: format!("切换主题: {}", tid.display_name()),
                    detail: format!("{} · UI + syntect + 16色终端实时同步", tid.short_label()),
                    action: PaletteAction::SwitchTheme(tid),
                });
            }
        }

        if !q.is_empty() {
            items.retain(|it| {
                it.label.to_lowercase().contains(&q)
                    || it.detail.to_lowercase().contains(&q)
                    || it.category.to_lowercase().contains(&q)
            });
        }

        items.truncate(36);
        items
    }

    pub fn execute_command_palette_index(
        &mut self,
        idx: usize,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let items = self.command_palette_items(cx);
        let Some(item) = items.into_iter().nth(idx) else {
            return;
        };
        self.close_modal(cx);
        match item.action {
            PaletteAction::SwitchSession(sid) => self.select_session(sid, cx),
            PaletteAction::SelectMember { session_id, member } => {
                self.select_member(session_id, member, cx);
            }
            PaletteAction::LaunchOrStopMember(name) => {
                self.launch_or_stop_agent_terminal(&name, window, cx);
            }
            PaletteAction::TransferLockTo(name) => self.transfer_lock_to(&name, cx),
            PaletteAction::TogglePauseMember(member) => self.toggle_member_pause(&member, cx),
            PaletteAction::SwitchModelMember {
                name,
                current_model,
            } => {
                let pal = self.palette;
                let input = cx.new(|cx| {
                    TextField::new("输入模型名 (留空默认)", pal, cx)
                        .with_initial_value(current_model)
                });
                let fh = input.read(cx).focus_handle(cx);
                window.focus(&fh, cx);
                self.open_modal(
                    ModalState::SwitchModel {
                        member_name: name,
                        model_input: input,
                    },
                    cx,
                );
            }
            PaletteAction::RenameMember(old) => {
                let pal = self.palette;
                let input = cx.new(|cx| {
                    TextField::new("输入新角色名", pal, cx).with_initial_value(old.clone())
                });
                let fh = input.read(cx).focus_handle(cx);
                window.focus(&fh, cx);
                self.open_modal(
                    ModalState::RenameWorker {
                        old_name: old,
                        new_name_input: input,
                    },
                    cx,
                );
            }
            PaletteAction::RemoveMember(name) => {
                let sid = self.active_session_id.clone();
                let is_ret = self
                    .session_status
                    .as_ref()
                    .and_then(|st| st.members.iter().find(|m| m.name == name))
                    .is_some_and(|m| m.is_retired());
                self.open_confirm_remove_member_modal(sid, name, is_ret, cx);
            }
            PaletteAction::OpenFile { root_dir, rel_path } => {
                self.open_file_tab(root_dir, rel_path, cx);
            }
            PaletteAction::RunQuickCommand(qc) => self.run_quick_command(&qc, window, cx),
            PaletteAction::SwitchTheme(tid) => self.set_theme(tid, window, cx),
            PaletteAction::OpenSettings(cat) => self.open_settings(cat, cx),
            PaletteAction::OpenThemePickerModal => self.open_modal(ModalState::ThemePicker, cx),
            PaletteAction::OpenShell => self.open_shell_tab(None, None, window, cx),
            PaletteAction::OpenWebModal => self.open_web_url_modal(window, cx),
            PaletteAction::AddProjectFolder => self.add_project_folder_dialog(cx),
            PaletteAction::NewSession => {
                let root = self.current_work_dir();
                self.open_new_session_modal(root, window, cx);
            }
            PaletteAction::AddWorker => self.open_add_worker_modal(window, cx),
            PaletteAction::ArchiveCurrentSession => {
                if let Some(sess) = self.active_session().cloned() {
                    let sname = if sess.name.trim().is_empty() {
                        sess.id.clone()
                    } else {
                        sess.name.clone()
                    };
                    self.open_archive_session_modal(sess.id, sname, window, cx);
                } else {
                    self.set_toast("当前没有可归档的活跃 Hive Session", true, cx);
                }
            }
            PaletteAction::BuildProjectAtlas => {
                self.build_project_atlas(None, true, cx);
            }
            PaletteAction::OpenProjectAtlas => {
                self.open_atlas_file_in_editor(None, cx);
            }
            PaletteAction::OpenBoardMemoryDrawer => {
                self.right_collapsed = false;
                self.right_tab = RightInspectorTab::BoardPlan;
                self.board_memory_drawer_open = true;
                self.board_triggers_drawer_open = false;
                self.refresh_memory_and_souls(cx);
                self.save_prefs();
                cx.notify();
            }
            PaletteAction::OpenBoardTriggersDrawer => {
                self.right_collapsed = false;
                self.right_tab = RightInspectorTab::BoardPlan;
                self.board_triggers_drawer_open = true;
                self.board_memory_drawer_open = false;
                self.refresh_session_triggers(cx);
                self.save_prefs();
                cx.notify();
            }
            PaletteAction::ToggleRightPanel => {
                self.right_collapsed = !self.right_collapsed;
                self.save_prefs();
                cx.notify();
            }
            PaletteAction::ToggleLeftPanel => {
                self.left_collapsed = !self.left_collapsed;
                cx.notify();
            }
            PaletteAction::ToggleSplitPane => self.toggle_split_pane(cx),
            PaletteAction::ToggleFindBar => self.toggle_find_bar(window, cx),
            PaletteAction::ToggleStatusBar => self.toggle_statusbar(cx),
            PaletteAction::ToggleResourcePopover => self.toggle_resource_popover(cx),
            PaletteAction::TogglePortsPopover => self.toggle_ports_popover(cx),
            PaletteAction::SwitchRightTab(tab) => {
                self.right_collapsed = false;
                self.right_tab = tab;
                if tab == RightInspectorTab::PortsLive {
                    self.refresh_listening_ports(cx);
                } else if tab == RightInspectorTab::SourceControl {
                    self.refresh_git_context_now(cx);
                } else if tab == RightInspectorTab::AgentHistory {
                    self.refresh_agent_history_async(cx);
                }
                self.save_prefs();
                cx.notify();
            }
        }
    }

    pub fn render_modal_overlay(
        &mut self,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) -> impl IntoElement {
        let p = self.palette;
        let win_w = f32::from(window.viewport_size().width).max(600.0);
        let win_h = f32::from(window.viewport_size().height).max(480.0);
        let backdrop_pt = (win_h * 0.06).clamp(24.0, 64.0);
        let modal_body_max_h = (win_h - backdrop_pt - 136.0).clamp(260.0, 740.0);
        let cp_with_tabs_body_max_h = (modal_body_max_h - 62.0).max(220.0);

        // Live-sync sub-folder / child Git repo candidates in unified CreateProject modal
        // whenever the user changes the directory or toggles `init_git`.
        let rescan_target: Option<String> = match &self.modal {
            Some(ModalState::CreateProject {
                import_dir: None,
                name_input,
                parent_dir_input,
                init_git,
                scanned_dir,
                wt,
                ..
            }) if wt.tab_mode == CreateProjectTabMode::Standard => {
                if *init_git {
                    if !scanned_dir.is_empty() {
                        Some(String::new())
                    } else {
                        None
                    }
                } else {
                    let parent_raw =
                        expand_tilde_path(parent_dir_input.read(cx).text().trim());
                    let proj_name = name_input.read(cx).text().trim().to_string();
                    let cand_path = if !proj_name.is_empty()
                        && !proj_name.contains('/')
                        && !proj_name.contains('\\')
                        && Path::new(&parent_raw).join(&proj_name).is_dir()
                    {
                        Path::new(&parent_raw).join(&proj_name)
                    } else {
                        PathBuf::from(&parent_raw)
                    };
                    let norm_cand = if cand_path.is_dir() {
                        std::fs::canonicalize(&cand_path)
                            .unwrap_or(cand_path)
                            .to_string_lossy()
                            .to_string()
                    } else {
                        String::new()
                    };
                    if norm_cand != *scanned_dir {
                        Some(norm_cand)
                    } else {
                        None
                    }
                }
            }
            _ => None,
        };
        if let Some(new_dir) = rescan_target {
            let new_entries: Vec<SubRepoSelection> = if new_dir.is_empty() {
                Vec::new()
            } else {
                self.daemon
                    .scan_child_entries(&new_dir)
                    .into_iter()
                    .map(|spec| SubRepoSelection {
                        selected: false,
                        isolate_write: false,
                        spec,
                    })
                    .collect()
            };
            if let Some(ModalState::CreateProject {
                scanned_dir,
                sub_entries,
                ..
            }) = &mut self.modal
            {
                *scanned_dir = new_dir;
                *sub_entries = new_entries;
            }
        }

        let card: gpui::AnyElement = match &self.modal {
            None => div().into_any_element(),
            Some(ModalState::CommandPalette {
                query,
                selected_idx,
                files_only,
            }) => {
                let query_ent = query.clone();
                let sel_idx = *selected_idx;
                let items = self.command_palette_items(cx);
                let title = if *files_only {
                    "快速打开工作区文件 (⌘P)"
                } else {
                    "全局快速搜索与命令面板 (⌘K) · 前缀: @成员 #会话 :文件 >命令"
                };

                let mut list = div()
                    .id("palette-items-scroll")
                    .flex()
                    .flex_col()
                    .max_h(px(360.0))
                    .overflow_y_scroll()
                    .p_1p5()
                    .gap_0p5();

                if items.is_empty() {
                    list = list.child(
                        div()
                            .p_4()
                            .text_size(crate::theme::ui_px(12.0))
                            .text_color(p.text_muted)
                            .child("无匹配结果"),
                    );
                } else {
                    for (i, it) in items.into_iter().enumerate() {
                        let active = i == sel_idx;
                        list = list.child(
                            div()
                                .id(("pal-item", i))
                                .flex()
                                .items_center()
                                .justify_between()
                                .gap_2()
                                .px_2p5()
                                .py_1p5()
                                .rounded(px(6.0))
                                .cursor(CursorStyle::PointingHand)
                                .bg(if active {
                                    p.accent_bg
                                } else {
                                    gpui::transparent_black()
                                })
                                .hover(move |s| s.bg(p.bg_hover))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(move |app, _, window, cx| {
                                        app.execute_command_palette_index(i, window, cx);
                                    }),
                                )
                                .child(
                                    div()
                                        .flex()
                                        .items_center()
                                        .gap_2()
                                        .flex_1()
                                        .min_w_0()
                                        .child(
                                            div()
                                                .px_1p5()
                                                .py(px(1.0))
                                                .rounded(px(4.0))
                                                .flex_shrink_0()
                                                .bg(p.bg_sidebar)
                                                .text_size(crate::theme::ui_px(9.5))
                                                .text_color(p.accent)
                                                .child(it.category),
                                        )
                                        .child(
                                            div()
                                                .min_w_0()
                                                .text_size(crate::theme::ui_px(12.0))
                                                .font_weight(FontWeight::MEDIUM)
                                                .text_color(p.text_primary)
                                                .truncate()
                                                .child(it.label),
                                        ),
                                )
                                .child(
                                    div()
                                        .max_w(px(200.0))
                                        .flex_shrink_0()
                                        .text_size(crate::theme::ui_px(10.5))
                                        .text_color(p.text_muted)
                                        .truncate()
                                        .child(it.detail),
                                ),
                        );
                    }
                }

                div()
                    .w(px(580.0))
                    .rounded(px(10.0))
                    .bg(p.bg_elevated)
                    .border_1()
                    .border_color(p.border_strong)
                    .shadow_lg()
                    .overflow_hidden()
                    .occlude()
                    .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
                    .child(
                        div()
                            .px_3()
                            .py_2()
                            .border_b_1()
                            .border_color(p.border)
                            .flex()
                            .flex_col()
                            .gap_1p5()
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(11.0))
                                    .text_color(p.text_muted)
                                    .child(title),
                            )
                            .child(query_ent),
                    )
                    .child(list)
                    .into_any_element()
            }

            Some(ModalState::ThemePicker) => {
                let cur = self.prefs.theme;
                let mut grid = div().flex().flex_col().gap_1().p_3();
                for (i, &tid) in ThemeId::ALL.iter().enumerate() {
                    let preview = tid.resolve(gpui::WindowAppearance::Dark);
                    let active = cur == tid;
                    grid = grid.child(
                        div()
                            .id(("theme-opt", i))
                            .flex()
                            .items_center()
                            .justify_between()
                            .px_3()
                            .py_2()
                            .rounded(px(7.0))
                            .cursor(CursorStyle::PointingHand)
                            .bg(if active { p.accent_bg } else { p.bg_sidebar })
                            .border_1()
                            .border_color(if active { p.accent } else { p.border })
                            .hover(move |s| s.bg(p.bg_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(move |app, _, window, cx| {
                                    app.set_theme(tid, window, cx);
                                }),
                            )
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(12.5))
                                    .font_weight(if active {
                                        FontWeight::SEMIBOLD
                                    } else {
                                        FontWeight::NORMAL
                                    })
                                    .text_color(p.text_primary)
                                    .child(tid.display_name()),
                            )
                            .child(
                                div()
                                    .flex()
                                    .items_center()
                                    .gap_1()
                                    .child(swatch(preview.bg_canvas, p.border_strong))
                                    .child(swatch(preview.bg_sidebar, p.border_strong))
                                    .child(swatch(preview.accent, p.border_strong))
                                    .child(swatch(preview.ansi[2], p.border_strong))
                                    .child(swatch(preview.ansi[3], p.border_strong)),
                            ),
                    );
                }

                modal_shell(
                    "选择配色主题（UI + syntect + 16色终端实时同步）",
                    420.0,
                    p,
                    cx,
                    grid,
                    div()
                        .id("theme-done")
                        .px_3()
                        .py_1()
                        .rounded(px(6.0))
                        .bg(p.accent)
                        .text_color(p.bg_canvas)
                        .cursor(CursorStyle::PointingHand)
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(|app, _, _, cx| app.close_modal(cx)),
                        )
                        .child("完成"),
                )
                .into_any_element()
            }

            Some(ModalState::CreateProject {
                import_dir,
                target_group_id,
                name_input,
                parent_dir_input,
                init_git,
                scanned_dir,
                sub_entries,
                sub_filter_input,
                wt,
            }) => {
                let is_import_mode = import_dir.is_some();
                let import_dir_owned = import_dir.clone();
                let target_group_name = target_group_id.as_ref().and_then(|gid| {
                    self.prefs
                        .project_groups
                        .iter()
                        .find(|g| g.id == *gid)
                        .map(|g| g.name.clone())
                });
                let name_in = name_input.clone();
                let parent_in = parent_dir_input.clone();
                let filter_in = sub_filter_input.clone();
                let do_git = *init_git;
                let scanned_label = scanned_dir.clone();
                let all_entries: Vec<SubRepoSelection> = sub_entries.clone();
                let wt_tab = wt.tab_mode;
                let wt_branch_mode = wt.branch_mode;
                let wt_target_in = wt.target_branch_input.clone();
                let wt_source_label = wt.source_label.clone();
                let wt_rows: Vec<WorktreeRepoRow> = wt.rows.clone();
                let wt_init_submodules = wt.init_submodules;
                let wt_link_shared = wt.link_shared;
                let wt_fetching = wt.fetching;
                let wt_creating = wt.creating;
                let wt_status_note = wt.status_note.clone();
                let wt_error_note = wt.error_note.clone();

                ensure_notify_on_field_change(&name_in, cx);
                ensure_notify_on_field_change(&parent_in, cx);
                ensure_notify_on_field_change(&filter_in, cx);
                ensure_notify_on_field_change(&wt_target_in, cx);

                let parent_raw = parent_in.read(cx).text().to_string();
                let name_raw = name_in.read(cx).text().trim().to_string();
                let filter_q = filter_in.read(cx).text().trim().to_lowercase();
                let target_branch_raw = wt_target_in.read(cx).text().trim().to_string();
                let fallback_dir = std::env::var("HOME").unwrap_or_else(|_| "/tmp".to_string());
                let dir_candidates = if is_import_mode && wt_tab == CreateProjectTabMode::Standard {
                    Vec::new()
                } else {
                    complete_directory_paths(&parent_raw, &fallback_dir, 5)
                };
                let parent_for_browse = parent_in.clone();

                let is_wt_mode = wt_tab == CreateProjectTabMode::Worktree;
                let existing_projects: Vec<(String, String)> = self
                    .project_groups()
                    .into_iter()
                    .map(|(root, _)| (self.project_display_name(&root), root))
                    .collect();

                let mut body = div()
                    .id("cp-body-scroll")
                    .flex()
                    .flex_col()
                    .gap_2()
                    .p_3()
                    .max_h(px(cp_with_tabs_body_max_h))
                    .overflow_y_scroll();

                // Top mode switcher pinned above the single scroll container:
                // Standard project creation/import vs Branch-based Git Worktree
                let default_src_for_switch = import_dir_owned
                    .clone()
                    .or_else(|| {
                        if !self.selected_project_root.is_empty() {
                            Some(self.selected_project_root.clone())
                        } else {
                            existing_projects.first().map(|(_, r)| r.clone())
                        }
                    });
                let parent_for_wt_switch = parent_in.clone();
                let name_for_wt_switch = name_in.clone();
                let mode_tabs = div()
                    .px_3()
                    .pt_2p5()
                    .pb_2()
                    .border_b_1()
                    .border_color(p.border)
                    .flex()
                    .flex_shrink_0()
                    .gap_2()
                        .child(
                            div()
                                .id("cp-tab-standard")
                                .flex_1()
                                .min_w_0()
                                .overflow_hidden()
                                .px_2p5()
                                .py_1p5()
                                .rounded(px(7.0))
                                .cursor(CursorStyle::PointingHand)
                                .bg(if !is_wt_mode {
                                    p.accent_bg
                                } else {
                                    p.bg_sidebar
                                })
                                .border_1()
                                .border_color(if !is_wt_mode { p.accent } else { p.border })
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|app, _, _, cx| {
                                        if let Some(ModalState::CreateProject { wt, .. }) =
                                            &mut app.modal
                                        {
                                            wt.tab_mode = CreateProjectTabMode::Standard;
                                            wt.error_note.clear();
                                        }
                                        cx.notify();
                                    }),
                                )
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(11.5))
                                        .font_weight(FontWeight::SEMIBOLD)
                                        .text_color(if !is_wt_mode {
                                            p.accent
                                        } else {
                                            p.text_primary
                                        })
                                        .child(if is_import_mode {
                                            "直接关联已有目录"
                                        } else {
                                            "常规新建 / 关联目录"
                                        }),
                                )
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(10.0))
                                        .text_color(p.text_muted)
                                        .child("原地使用已有目录与当前分支"),
                                ),
                        )
                        .child(
                            div()
                                .id("cp-tab-worktree")
                                .flex_1()
                                .min_w_0()
                                .overflow_hidden()
                                .px_2p5()
                                .py_1p5()
                                .rounded(px(7.0))
                                .cursor(CursorStyle::PointingHand)
                                .bg(if is_wt_mode {
                                    p.accent_bg
                                } else {
                                    p.bg_sidebar
                                })
                                .border_1()
                                .border_color(if is_wt_mode { p.accent } else { p.border })
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(move |app, _, _, cx| {
                                        let mut need_autoload = false;
                                        if let Some(ModalState::CreateProject {
                                            import_dir,
                                            wt,
                                            ..
                                        }) = &mut app.modal
                                        {
                                            wt.tab_mode = CreateProjectTabMode::Worktree;
                                            wt.error_note.clear();
                                            if wt.rows.is_empty() {
                                                need_autoload = true;
                                            }
                                            if let Some(imp) = import_dir.as_ref() {
                                                if let Some(par) = Path::new(imp).parent() {
                                                    let par_str =
                                                        par.to_string_lossy().to_string();
                                                    parent_for_wt_switch.update(cx, |f, cx| {
                                                        f.set_text(par_str, cx);
                                                    });
                                                }
                                                name_for_wt_switch.update(cx, |f, cx| {
                                                    f.set_text(String::new(), cx);
                                                });
                                            }
                                        }
                                        if need_autoload {
                                            if let Some(ref src_root) = default_src_for_switch {
                                                let dirs =
                                                    app.collect_project_source_git_dirs(src_root);
                                                let lbl = app.project_display_name(src_root);
                                                if !dirs.is_empty() {
                                                    app.load_worktree_sources_into_modal(
                                                        dirs, lbl, false, false, cx,
                                                    );
                                                }
                                            }
                                        }
                                        cx.notify();
                                    }),
                                )
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(11.5))
                                        .font_weight(FontWeight::SEMIBOLD)
                                        .text_color(if is_wt_mode {
                                            p.accent
                                        } else {
                                            p.text_primary
                                        })
                                        .child("基于分支新建 Worktree"),
                                )
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(10.0))
                                        .text_color(p.text_muted)
                                        .child("单仓/多仓按本地或远端分支建独立工作树"),
                                ),
                        );

                if is_wt_mode {
                    let field_h = crate::theme::ui_input_h();
                    let is_new_branch = wt_branch_mode == WorktreeBranchMode::NewBranch;
                    let selected_wt_repos: Vec<&WorktreeRepoRow> = wt_rows
                        .iter()
                        .filter(|r| r.selected && r.info.is_git && !r.reference_only)
                        .collect();
                    let selected_total = wt_rows.iter().filter(|r| r.selected).count();
                    let has_any_remote = wt_rows.iter().any(|r| r.info.has_remote);

                    // 1. Source repositories picker (reuse existing project / browse dir / append repo)
                    let mut src_box = div()
                        .flex_shrink_0()
                        .p_2p5()
                        .rounded(px(8.0))
                        .bg(p.bg_sidebar)
                        .border_1()
                        .border_color(p.border)
                        .flex()
                        .flex_col()
                        .gap_1p5()
                        .child(
                            div()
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
                                        .child(if wt_source_label.is_empty() {
                                            "1. 选择源仓库（单仓或多仓）".to_string()
                                        } else {
                                            format!("1. 源仓库 · {wt_source_label}")
                                        }),
                                )
                                .child(
                                    div()
                                        .flex()
                                        .items_center()
                                        .gap_1p5()
                                        .flex_shrink_0()
                                        .child(
                                            div()
                                                .id("wt-browse-src")
                                                .px_2()
                                                .py(px(2.5))
                                                .rounded(px(5.0))
                                                .bg(p.bg_canvas)
                                                .border_1()
                                                .border_color(p.border_strong)
                                                .text_size(crate::theme::ui_px(10.5))
                                                .text_color(p.text_primary)
                                                .cursor(CursorStyle::PointingHand)
                                                .hover(move |s| s.bg(p.bg_hover))
                                                .on_mouse_down(
                                                    MouseButton::Left,
                                                    cx.listener(|_, _, _, cx| {
                                                        let rx = cx.prompt_for_paths(
                                                            gpui::PathPromptOptions {
                                                                files: false,
                                                                directories: true,
                                                                multiple: false,
                                                                prompt: None,
                                                            },
                                                        );
                                                        cx.spawn(async move |this, cx| {
                                                            if let Ok(Ok(Some(paths))) = rx.await {
                                                                if let Some(dir) =
                                                                    paths.into_iter().next()
                                                                {
                                                                    let s = dir
                                                                        .to_string_lossy()
                                                                        .to_string();
                                                                    let lbl = dir
                                                                        .file_name()
                                                                        .map(|n| {
                                                                            n.to_string_lossy()
                                                                                .to_string()
                                                                        })
                                                                        .unwrap_or_else(|| {
                                                                            s.clone()
                                                                        });
                                                                    let _ =
                                                                        this.update(cx, |app, cx| {
                                                                            app.load_worktree_sources_into_modal(
                                                                                vec![s],
                                                                                lbl,
                                                                                false,
                                                                                false,
                                                                                cx,
                                                                            );
                                                                        });
                                                                }
                                                            }
                                                        })
                                                        .detach();
                                                    }),
                                                )
                                                .child("选择源目录"),
                                        )
                                        .child(
                                            div()
                                                .id("wt-append-repo")
                                                .px_2()
                                                .py(px(2.5))
                                                .rounded(px(5.0))
                                                .bg(p.bg_canvas)
                                                .border_1()
                                                .border_color(p.border_strong)
                                                .text_size(crate::theme::ui_px(10.5))
                                                .text_color(p.accent)
                                                .cursor(CursorStyle::PointingHand)
                                                .hover(move |s| s.bg(p.bg_hover))
                                                .on_mouse_down(
                                                    MouseButton::Left,
                                                    cx.listener(|_, _, _, cx| {
                                                        let rx = cx.prompt_for_paths(
                                                            gpui::PathPromptOptions {
                                                                files: false,
                                                                directories: true,
                                                                multiple: true,
                                                                prompt: None,
                                                            },
                                                        );
                                                        cx.spawn(async move |this, cx| {
                                                            if let Ok(Ok(Some(paths))) = rx.await {
                                                                let dirs: Vec<String> = paths
                                                                    .into_iter()
                                                                    .map(|d| {
                                                                        d.to_string_lossy()
                                                                            .to_string()
                                                                    })
                                                                    .collect();
                                                                if !dirs.is_empty() {
                                                                    let _ =
                                                                        this.update(cx, |app, cx| {
                                                                            app.load_worktree_sources_into_modal(
                                                                                dirs,
                                                                                String::new(),
                                                                                true,
                                                                                false,
                                                                                cx,
                                                                            );
                                                                        });
                                                                }
                                                            }
                                                        })
                                                        .detach();
                                                    }),
                                                )
                                                .child("+ 追加仓库"),
                                        ),
                                ),
                        );

                    if !existing_projects.is_empty() {
                        let mut pills = div().flex().flex_wrap().gap_1().items_center().child(
                            div()
                                .text_size(crate::theme::ui_px(10.0))
                                .text_color(p.text_muted)
                                .child("复用已有项目:"),
                        );
                        for (pi, (pname, proot)) in existing_projects.iter().take(8).enumerate() {
                            let is_cur = wt_source_label == *pname;
                            let root_click = proot.clone();
                            let name_click = pname.clone();
                            let par_in_click = parent_in.clone();
                            pills = pills.child(
                                div()
                                    .id(("wt-reuse-proj", pi))
                                    .px_2()
                                    .py(px(2.0))
                                    .rounded(px(5.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .bg(if is_cur { p.accent_bg } else { p.bg_canvas })
                                    .border_1()
                                    .border_color(if is_cur { p.accent } else { p.border })
                                    .text_size(crate::theme::ui_px(10.5))
                                    .text_color(if is_cur {
                                        p.accent
                                    } else {
                                        p.text_secondary
                                    })
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            let dirs =
                                                app.collect_project_source_git_dirs(&root_click);
                                            if let Some(par) = Path::new(&root_click).parent() {
                                                let par_s = par.to_string_lossy().to_string();
                                                par_in_click.update(cx, |f, cx| {
                                                    f.set_text(par_s, cx);
                                                });
                                            }
                                            app.load_worktree_sources_into_modal(
                                                dirs,
                                                name_click.clone(),
                                                false,
                                                false,
                                                cx,
                                            );
                                        }),
                                    )
                                    .child(pname.clone()),
                            );
                        }
                        src_box = src_box.child(pills);
                    }
                    body = body.child(src_box);

                    // 2. Branch action mode & Target Branch input (+ optional remote Fetch)
                    let mut branch_box = div()
                        .flex_shrink_0()
                        .p_2p5()
                        .rounded(px(8.0))
                        .bg(p.bg_sidebar)
                        .border_1()
                        .border_color(p.border)
                        .flex()
                        .flex_col()
                        .gap_1p5()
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
                                        .child(
                                            div()
                                                .id("wt-mode-new")
                                                .px_2p5()
                                                .py(px(3.0))
                                                .rounded(px(5.0))
                                                .cursor(CursorStyle::PointingHand)
                                                .bg(if is_new_branch {
                                                    p.accent_bg
                                                } else {
                                                    p.bg_canvas
                                                })
                                                .border_1()
                                                .border_color(if is_new_branch {
                                                    p.accent
                                                } else {
                                                    p.border
                                                })
                                                .text_size(crate::theme::ui_px(11.0))
                                                .text_color(if is_new_branch {
                                                    p.accent
                                                } else {
                                                    p.text_secondary
                                                })
                                                .on_mouse_down(
                                                    MouseButton::Left,
                                                    cx.listener(|app, _, _, cx| {
                                                        if let Some(ModalState::CreateProject {
                                                            wt,
                                                            ..
                                                        }) = &mut app.modal
                                                        {
                                                            wt.branch_mode =
                                                                WorktreeBranchMode::NewBranch;
                                                            wt.error_note.clear();
                                                        }
                                                        cx.notify();
                                                    }),
                                                )
                                                .child("基于源分支创建新分支"),
                                        )
                                        .child(
                                            div()
                                                .id("wt-mode-checkout")
                                                .px_2p5()
                                                .py(px(3.0))
                                                .rounded(px(5.0))
                                                .cursor(CursorStyle::PointingHand)
                                                .bg(if !is_new_branch {
                                                    p.accent_bg
                                                } else {
                                                    p.bg_canvas
                                                })
                                                .border_1()
                                                .border_color(if !is_new_branch {
                                                    p.accent
                                                } else {
                                                    p.border
                                                })
                                                .text_size(crate::theme::ui_px(11.0))
                                                .text_color(if !is_new_branch {
                                                    p.accent
                                                } else {
                                                    p.text_secondary
                                                })
                                                .on_mouse_down(
                                                    MouseButton::Left,
                                                    cx.listener(|app, _, _, cx| {
                                                        if let Some(ModalState::CreateProject {
                                                            wt,
                                                            ..
                                                        }) = &mut app.modal
                                                        {
                                                            wt.branch_mode = WorktreeBranchMode::CheckoutExisting;
                                                            wt.error_note.clear();
                                                        }
                                                        cx.notify();
                                                    }),
                                                )
                                                .child("检出已有分支 (本地/远端)"),
                                        ),
                                )
                                .when(has_any_remote && !wt_rows.is_empty(), |this| {
                                    let dirs_for_fetch: Vec<String> = wt_rows
                                        .iter()
                                        .map(|r| r.info.source_path.clone())
                                        .collect();
                                    let lbl_for_fetch = wt_source_label.clone();
                                    this.child(
                                        div()
                                            .id("wt-fetch-remote")
                                            .flex()
                                            .items_center()
                                            .gap_1()
                                            .px_2()
                                            .py(px(3.0))
                                            .rounded(px(5.0))
                                            .bg(p.bg_canvas)
                                            .border_1()
                                            .border_color(p.border_strong)
                                            .text_size(crate::theme::ui_px(10.5))
                                            .text_color(if wt_fetching {
                                                p.text_muted
                                            } else {
                                                p.accent
                                            })
                                            .cursor(CursorStyle::PointingHand)
                                            .hover(move |s| s.bg(p.bg_hover))
                                            .on_mouse_down(
                                                MouseButton::Left,
                                                cx.listener(move |app, _, _, cx| {
                                                    if !wt_fetching {
                                                        app.load_worktree_sources_into_modal(
                                                            dirs_for_fetch.clone(),
                                                            lbl_for_fetch.clone(),
                                                            false,
                                                            true,
                                                            cx,
                                                        );
                                                    }
                                                }),
                                            )
                                            .child(ui_icon(
                                                UiIcon::RefreshCw,
                                                11.0,
                                                if wt_fetching {
                                                    p.text_muted
                                                } else {
                                                    p.accent
                                                },
                                            ))
                                            .child(if wt_fetching {
                                                "同步中..."
                                            } else {
                                                "同步远端"
                                            }),
                                    )
                                }),
                        )
                        .child(field_label(
                            if is_new_branch {
                                "新分支名称"
                            } else {
                                "要检出的已有分支（支持本地或远端分支名）"
                            },
                            p,
                        ))
                        .child(wt_target_in.clone());

                    // Existing branch candidate picker in CheckoutExisting mode
                    if !is_new_branch && !wt_rows.is_empty() {
                        let q_lower = target_branch_raw.to_lowercase();
                        let candidates: Vec<(String, bool, usize)> =
                            aggregate_candidate_branches(&wt_rows)
                                .into_iter()
                                .filter(|(b, _, _)| {
                                    q_lower.is_empty() || b.to_lowercase().contains(&q_lower)
                                })
                                .take(12)
                                .collect();
                        if !candidates.is_empty() {
                            let mut cand_wrap = div().flex().flex_wrap().gap_1().pt_0p5();
                            for (ci, (bname, is_rem, hits)) in candidates.into_iter().enumerate() {
                                let is_picked = target_branch_raw == bname;
                                let b_set = bname.clone();
                                let tin = wt_target_in.clone();
                                let tag = if is_rem {
                                    format!("远端 · {hits}仓")
                                } else {
                                    format!("本地 · {hits}仓")
                                };
                                cand_wrap = cand_wrap.child(
                                    div()
                                        .id(("wt-branch-cand", ci))
                                        .flex()
                                        .items_center()
                                        .gap_1()
                                        .px_2()
                                        .py(px(2.0))
                                        .rounded(px(5.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .bg(if is_picked {
                                            p.accent_bg
                                        } else {
                                            p.bg_canvas
                                        })
                                        .border_1()
                                        .border_color(if is_picked {
                                            p.accent
                                        } else {
                                            p.border
                                        })
                                        .hover(move |s| s.bg(p.bg_hover))
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |_, _, _, cx| {
                                                tin.update(cx, |f, cx| {
                                                    f.set_text(b_set.clone(), cx);
                                                });
                                                cx.notify();
                                            }),
                                        )
                                        .child(
                                            div()
                                                .font_family(SharedString::from("Menlo"))
                                                .text_size(crate::theme::ui_px(10.5))
                                                .text_color(if is_picked {
                                                    p.accent
                                                } else {
                                                    p.text_primary
                                                })
                                                .child(bname),
                                        )
                                        .child(
                                            div()
                                                .text_size(crate::theme::ui_px(9.0))
                                                .text_color(p.text_muted)
                                                .child(tag),
                                        ),
                                );
                            }
                            branch_box = branch_box.child(cand_wrap);
                        }
                    }
                    body = body.child(branch_box);

                    // 3. New Project Name & Target Parent Dir
                    body = body
                        .child(field_label("新项目名称", p))
                        .child(name_in.clone())
                        .child(field_label("存放目录", p))
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .flex_shrink_0()
                                .gap_1p5()
                                .child(div().flex_1().min_w_0().child(parent_in.clone()))
                                .child(
                                    div()
                                        .id("wt-browse-parent")
                                        .flex()
                                        .items_center()
                                        .justify_center()
                                        .h(field_h)
                                        .min_h(field_h)
                                        .px_2p5()
                                        .rounded(px(6.0))
                                        .bg(p.bg_sidebar)
                                        .border_1()
                                        .border_color(p.border_strong)
                                        .text_size(crate::theme::ui_px(11.5))
                                        .text_color(p.text_primary)
                                        .cursor(CursorStyle::PointingHand)
                                        .hover(move |s| s.bg(p.bg_hover))
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |_, _, _, cx| {
                                                let target_field = parent_for_browse.clone();
                                                let rx = cx.prompt_for_paths(
                                                    gpui::PathPromptOptions {
                                                        files: false,
                                                        directories: true,
                                                        multiple: false,
                                                        prompt: None,
                                                    },
                                                );
                                                cx.spawn(async move |this, cx| {
                                                    if let Ok(Ok(Some(paths))) = rx.await {
                                                        if let Some(dir) = paths.into_iter().next() {
                                                            let s =
                                                                dir.to_string_lossy().to_string();
                                                            let _ = this.update(cx, |_, cx| {
                                                                target_field.update(cx, |f, cx| {
                                                                    f.set_text(s, cx);
                                                                });
                                                                cx.notify();
                                                            });
                                                        }
                                                    }
                                                })
                                                .detach();
                                            }),
                                        )
                                        .child("浏览"),
                                ),
                        );

                    if !name_raw.is_empty() && !parent_raw.trim().is_empty() {
                        let base_preview = format!(
                            "{}/{}",
                            crate::workspace::statusbar::compact_home_path(parent_raw.trim())
                                .trim_end_matches('/'),
                            name_raw
                        );
                        let preview_txt = if selected_total == 1 && selected_wt_repos.len() == 1 {
                            format!("目录结构（单仓 Worktree）: {base_preview}")
                        } else {
                            format!(
                                "目录结构（多仓 Worktree，子目录保持原仓库名）: {base_preview}/<仓库名>"
                            )
                        };
                        body = body.child(
                            div()
                                .text_size(crate::theme::ui_px(10.0))
                                .text_color(p.text_muted)
                                .truncate()
                                .child(preview_txt),
                        );
                    }

                    // 4. Per-repo list with customizable base ref (defaults to source repo's branch)
                    if !wt_rows.is_empty() {
                        let mut repo_box = div()
                            .flex_shrink_0()
                            .p_2p5()
                            .rounded(px(8.0))
                            .bg(p.bg_sidebar)
                            .border_1()
                            .border_color(p.border)
                            .flex()
                            .flex_col()
                            .gap_1p5()
                            .child(
                                div()
                                    .flex()
                                    .items_center()
                                    .justify_between()
                                    .child(
                                        div()
                                            .text_size(crate::theme::ui_px(11.5))
                                            .font_weight(FontWeight::SEMIBOLD)
                                            .text_color(p.text_primary)
                                            .child(format!(
                                                "仓库清单与源分支 (已选 {selected_total} / {})",
                                                wt_rows.len()
                                            )),
                                    )
                                    .child(
                                        div()
                                            .flex()
                                            .items_center()
                                            .gap_2()
                                            .text_size(crate::theme::ui_px(10.5))
                                            .child(
                                                div()
                                                    .id("wt-sel-all")
                                                    .text_color(p.accent)
                                                    .cursor(CursorStyle::PointingHand)
                                                    .on_mouse_down(
                                                        MouseButton::Left,
                                                        cx.listener(|app, _, _, cx| {
                                                            if let Some(ModalState::CreateProject {
                                                                wt,
                                                                ..
                                                            }) = &mut app.modal
                                                            {
                                                                for r in &mut wt.rows {
                                                                    r.selected = true;
                                                                }
                                                            }
                                                            cx.notify();
                                                        }),
                                                    )
                                                    .child("全选"),
                                            )
                                            .child(
                                                div()
                                                    .id("wt-sel-none")
                                                    .text_color(p.text_muted)
                                                    .cursor(CursorStyle::PointingHand)
                                                    .on_mouse_down(
                                                        MouseButton::Left,
                                                        cx.listener(|app, _, _, cx| {
                                                            if let Some(ModalState::CreateProject {
                                                                wt,
                                                                ..
                                                            }) = &mut app.modal
                                                            {
                                                                for r in &mut wt.rows {
                                                                    r.selected = false;
                                                                }
                                                            }
                                                            cx.notify();
                                                        }),
                                                    )
                                                    .child("清空"),
                                            ),
                                    ),
                            );

                        let mut list_col = div()
                            .id("wt-repo-list")
                            .flex()
                            .flex_col()
                            .gap_1();

                        for (ri, row) in wt_rows.iter().enumerate() {
                            let is_sel = row.selected;
                            let is_git = row.info.is_git;
                            let ref_only = row.reference_only;
                            let picking = row.picking_base;
                            let match_status = if !is_new_branch && is_git && !ref_only {
                                match row.match_target_branch(&target_branch_raw) {
                                    WorktreeBranchMatch::Empty => None,
                                    WorktreeBranchMatch::Local(_) => {
                                        Some(("本地已有", p.success))
                                    }
                                    WorktreeBranchMatch::LocalOccupied(_) => {
                                        Some(("已占用·将派生跟踪分支", p.warning))
                                    }
                                    WorktreeBranchMatch::Remote(_) => {
                                        Some(("远端已有·将自动跟踪", p.success))
                                    }
                                    WorktreeBranchMatch::NotFound => {
                                        Some(("无此分支·将基于源分支新建", p.warning))
                                    }
                                }
                            } else {
                                None
                            };

                            let mut row_card = div()
                                .flex()
                                .flex_col()
                                .gap_1()
                                .px_2()
                                .py_1p5()
                                .rounded(px(6.0))
                                .bg(if is_sel {
                                    p.bg_canvas
                                } else {
                                    gpui::transparent_black()
                                })
                                .border_1()
                                .border_color(if is_sel { p.border_strong } else { p.border })
                                .child(
                                    div()
                                        .flex()
                                        .items_center()
                                        .justify_between()
                                        .gap_1p5()
                                        .child(
                                            div()
                                                .id(("wt-row-toggle", ri))
                                                .flex()
                                                .items_center()
                                                .gap_1p5()
                                                .min_w_0()
                                                .flex_1()
                                                .cursor(CursorStyle::PointingHand)
                                                .on_mouse_down(
                                                    MouseButton::Left,
                                                    cx.listener(move |app, _, _, cx| {
                                                        if let Some(ModalState::CreateProject {
                                                            wt,
                                                            ..
                                                        }) = &mut app.modal
                                                        {
                                                            if let Some(r) = wt.rows.get_mut(ri) {
                                                                r.selected = !r.selected;
                                                            }
                                                        }
                                                        cx.notify();
                                                    }),
                                                )
                                                .child(
                                                    div()
                                                        .w(px(14.0))
                                                        .h(px(14.0))
                                                        .flex()
                                                        .items_center()
                                                        .justify_center()
                                                        .rounded(px(3.0))
                                                        .flex_shrink_0()
                                                        .border_1()
                                                        .border_color(if is_sel {
                                                            p.accent
                                                        } else {
                                                            p.border_strong
                                                        })
                                                        .bg(if is_sel {
                                                            p.accent
                                                        } else {
                                                            p.bg_sidebar
                                                        })
                                                        .when(is_sel, |this| {
                                                            this.child(ui_icon(
                                                                UiIcon::Check,
                                                                10.0,
                                                                p.bg_canvas,
                                                            ))
                                                        }),
                                                )
                                                .child(
                                                    div()
                                                        .text_size(crate::theme::ui_px(11.5))
                                                        .font_weight(FontWeight::MEDIUM)
                                                        .text_color(if is_sel {
                                                            p.text_primary
                                                        } else {
                                                            p.text_muted
                                                        })
                                                        .truncate()
                                                        .child(row.info.name.clone()),
                                                )
                                                .when(
                                                    is_git && !row.info.source_branch.is_empty(),
                                                    |this| {
                                                        this.child(
                                                            div()
                                                                .px_1()
                                                                .rounded(px(3.0))
                                                                .max_w(px(130.0))
                                                                .truncate()
                                                                .bg(p.bg_elevated)
                                                                .text_size(crate::theme::ui_px(9.0))
                                                                .text_color(p.text_muted)
                                                                .flex_shrink_0()
                                                                .child(format!(
                                                                    "当前: {}",
                                                                    row.info.source_branch
                                                                )),
                                                        )
                                                    },
                                                )
                                                .when(row.info.has_submodules, |this| {
                                                    this.child(
                                                        div()
                                                            .px_1()
                                                            .rounded(px(3.0))
                                                            .bg(p.bg_elevated)
                                                            .text_size(crate::theme::ui_px(9.0))
                                                            .text_color(p.text_secondary)
                                                            .flex_shrink_0()
                                                            .child("子模块"),
                                                    )
                                                }),
                                        )
                                        .child(
                                            div()
                                                .flex()
                                                .items_center()
                                                .gap_1()
                                                .flex_shrink_0()
                                                .when(is_sel && is_git && !ref_only, |this| {
                                                    this.child(
                                                        div()
                                                            .id(("wt-base-btn", ri))
                                                            .px_1p5()
                                                            .py(px(2.0))
                                                            .rounded(px(4.0))
                                                            .max_w(px(165.0))
                                                            .truncate()
                                                            .cursor(CursorStyle::PointingHand)
                                                            .bg(if picking {
                                                                p.accent_bg
                                                            } else {
                                                                p.bg_elevated
                                                            })
                                                            .border_1()
                                                            .border_color(if picking {
                                                                p.accent
                                                            } else {
                                                                p.border
                                                            })
                                                            .text_size(crate::theme::ui_px(9.5))
                                                            .text_color(p.accent)
                                                            .on_mouse_down(
                                                                MouseButton::Left,
                                                                cx.listener(move |app, _, _, cx| {
                                                                    if let Some(
                                                                        ModalState::CreateProject {
                                                                            wt,
                                                                            ..
                                                                        },
                                                                    ) = &mut app.modal
                                                                    {
                                                                        for (idx, item) in wt
                                                                            .rows
                                                                            .iter_mut()
                                                                            .enumerate()
                                                                        {
                                                                            if idx == ri {
                                                                                item.picking_base =
                                                                                    !item.picking_base;
                                                                            } else {
                                                                                item.picking_base =
                                                                                    false;
                                                                            }
                                                                        }
                                                                    }
                                                                    cx.notify();
                                                                }),
                                                            )
                                                            .child(format!(
                                                                "源分支: {} ▾",
                                                                if row.base_ref.is_empty() {
                                                                    "HEAD"
                                                                } else {
                                                                    row.base_ref.as_str()
                                                                }
                                                            )),
                                                    )
                                                })
                                                .when(is_sel && is_git, |this| {
                                                    this.child(
                                                        div()
                                                            .id(("wt-ref-toggle", ri))
                                                            .px_1p5()
                                                            .py(px(2.0))
                                                            .rounded(px(4.0))
                                                            .cursor(CursorStyle::PointingHand)
                                                            .bg(p.bg_elevated)
                                                            .border_1()
                                                            .border_color(p.border)
                                                            .text_size(crate::theme::ui_px(9.5))
                                                            .text_color(if ref_only {
                                                                p.text_muted
                                                            } else {
                                                                p.text_secondary
                                                            })
                                                            .on_mouse_down(
                                                                MouseButton::Left,
                                                                cx.listener(move |app, _, _, cx| {
                                                                    if let Some(
                                                                        ModalState::CreateProject {
                                                                            wt,
                                                                            ..
                                                                        },
                                                                    ) = &mut app.modal
                                                                    {
                                                                        if let Some(r) =
                                                                            wt.rows.get_mut(ri)
                                                                        {
                                                                            r.reference_only =
                                                                                !r.reference_only;
                                                                            r.picking_base = false;
                                                                        }
                                                                    }
                                                                    cx.notify();
                                                                }),
                                                            )
                                                            .child(if ref_only {
                                                                "仅关联原仓"
                                                            } else {
                                                                "建工作树"
                                                            }),
                                                    )
                                                }),
                                        ),
                                );

                            if let Some((status_txt, status_col)) = match_status {
                                row_card = row_card.child(
                                    div()
                                        .pl(px(20.0))
                                        .text_size(crate::theme::ui_px(9.5))
                                        .text_color(status_col)
                                        .child(status_txt),
                                );
                            }

                            // Inline expandable base branch picker for this repo (local + remote branches)
                            if is_sel && is_git && !ref_only && picking {
                                let base_cands = row.all_base_candidates();
                                let mut picker = div()
                                    .ml(px(18.0))
                                    .p_1p5()
                                    .rounded(px(5.0))
                                    .bg(p.bg_sidebar)
                                    .border_1()
                                    .border_color(p.border)
                                    .flex()
                                    .flex_wrap()
                                    .gap_1();
                                for (bi, (cand_br, is_rem)) in
                                    base_cands.into_iter().take(16).enumerate()
                                {
                                    let active_b = row.base_ref == cand_br;
                                    let chosen = cand_br.clone();
                                    picker = picker.child(
                                        div()
                                            .id(("wt-pick-base", ri * 100 + bi))
                                            .px_1p5()
                                            .py(px(2.0))
                                            .rounded(px(4.0))
                                            .cursor(CursorStyle::PointingHand)
                                            .bg(if active_b {
                                                p.accent_bg
                                            } else {
                                                p.bg_canvas
                                            })
                                            .border_1()
                                            .border_color(if active_b {
                                                p.accent
                                            } else {
                                                p.border
                                            })
                                            .text_size(crate::theme::ui_px(9.5))
                                            .text_color(if active_b {
                                                p.accent
                                            } else if is_rem {
                                                p.text_secondary
                                            } else {
                                                p.text_primary
                                            })
                                            .hover(move |s| s.bg(p.bg_hover))
                                            .on_mouse_down(
                                                MouseButton::Left,
                                                cx.listener(move |app, _, _, cx| {
                                                    if let Some(ModalState::CreateProject {
                                                        wt,
                                                        ..
                                                    }) = &mut app.modal
                                                    {
                                                        if let Some(r) = wt.rows.get_mut(ri) {
                                                            r.base_ref = chosen.clone();
                                                            r.picking_base = false;
                                                        }
                                                    }
                                                    cx.notify();
                                                }),
                                            )
                                            .child(if is_rem {
                                                format!("远端 {cand_br}")
                                            } else {
                                                cand_br
                                            }),
                                    );
                                }
                                row_card = row_card.child(picker);
                            }

                            list_col = list_col.child(row_card);
                        }
                        repo_box = repo_box.child(list_col);
                        body = body.child(repo_box);
                    } else {
                        body = body.child(
                            div()
                                .p_3()
                                .rounded(px(8.0))
                                .bg(p.bg_sidebar)
                                .border_1()
                                .border_color(p.border)
                                .text_size(crate::theme::ui_px(11.0))
                                .text_color(p.text_muted)
                                .child("请在上方复用已有项目，或点击「选择源目录 / + 追加仓库」加载 Git 仓库。支持纯本地无远端仓库与多仓自由组合。"),
                        );
                    }

                    // 5. Optional Submodule & Shared-dir checkboxes
                    body = body
                        .child(
                            div()
                                .flex()
                                .flex_wrap()
                                .items_center()
                                .gap_3()
                                .child(
                                    div()
                                        .id("wt-toggle-submodules")
                                        .flex()
                                        .items_center()
                                        .gap_1p5()
                                        .cursor(CursorStyle::PointingHand)
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(|app, _, _, cx| {
                                                if let Some(ModalState::CreateProject {
                                                    wt, ..
                                                }) = &mut app.modal
                                                {
                                                    wt.init_submodules = !wt.init_submodules;
                                                }
                                                cx.notify();
                                            }),
                                        )
                                        .child(
                                            div()
                                                .w(px(14.0))
                                                .h(px(14.0))
                                                .flex()
                                                .items_center()
                                                .justify_center()
                                                .rounded(px(3.0))
                                                .border_1()
                                                .border_color(if wt_init_submodules {
                                                    p.accent
                                                } else {
                                                    p.border_strong
                                                })
                                                .bg(if wt_init_submodules {
                                                    p.accent
                                                } else {
                                                    p.bg_canvas
                                                })
                                                .when(wt_init_submodules, |this| {
                                                    this.child(ui_icon(
                                                        UiIcon::Check,
                                                        10.0,
                                                        p.bg_canvas,
                                                    ))
                                                }),
                                        )
                                        .child(
                                            div()
                                                .text_size(crate::theme::ui_px(11.0))
                                                .text_color(p.text_primary)
                                                .child("自动初始化 Git 子模块"),
                                        ),
                                )
                                .child(
                                    div()
                                        .id("wt-toggle-shared")
                                        .flex()
                                        .items_center()
                                        .gap_1p5()
                                        .cursor(CursorStyle::PointingHand)
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(|app, _, _, cx| {
                                                if let Some(ModalState::CreateProject {
                                                    wt, ..
                                                }) = &mut app.modal
                                                {
                                                    wt.link_shared = !wt.link_shared;
                                                }
                                                cx.notify();
                                            }),
                                        )
                                        .child(
                                            div()
                                                .w(px(14.0))
                                                .h(px(14.0))
                                                .flex()
                                                .items_center()
                                                .justify_center()
                                                .rounded(px(3.0))
                                                .border_1()
                                                .border_color(if wt_link_shared {
                                                    p.accent
                                                } else {
                                                    p.border_strong
                                                })
                                                .bg(if wt_link_shared {
                                                    p.accent
                                                } else {
                                                    p.bg_canvas
                                                })
                                                .when(wt_link_shared, |this| {
                                                    this.child(ui_icon(
                                                        UiIcon::Check,
                                                        10.0,
                                                        p.bg_canvas,
                                                    ))
                                                }),
                                        )
                                        .child(
                                            div()
                                                .text_size(crate::theme::ui_px(11.0))
                                                .text_color(p.text_primary)
                                                .child("软链复用主仓依赖缓存 (.venv / node_modules)"),
                                        ),
                                ),
                        )
                        .when(!wt_status_note.is_empty(), |this| {
                            this.child(
                                div()
                                    .w_full()
                                    .min_w_0()
                                    .text_size(crate::theme::ui_px(10.5))
                                    .text_color(p.text_muted)
                                    .child(wt_status_note.clone()),
                            )
                        })
                        .when(!wt_error_note.is_empty(), |this| {
                            this.child(
                                div()
                                    .w_full()
                                    .min_w_0()
                                    .px_2p5()
                                    .py_1p5()
                                    .rounded(px(6.0))
                                    .bg(p.danger_bg)
                                    .border_1()
                                    .border_color(p.danger)
                                    .text_size(crate::theme::ui_px(11.0))
                                    .text_color(p.danger)
                                    .child(wt_error_note.clone()),
                            )
                        });
                } else {
                    body = body
                        .child(field_label(
                            if is_import_mode {
                                "项目显示名称"
                            } else {
                                "项目名称"
                            },
                            p,
                        ))
                        .child(name_in.clone());

                    if let Some(ref existing_dir) = import_dir_owned {
                        let field_h = crate::theme::ui_input_h();
                        body = body
                            .child(field_label("项目目录", p))
                            .child(
                                div()
                                    .flex()
                                    .items_center()
                                    .gap_1p5()
                                    .h(field_h)
                                    .min_h(field_h)
                                    .flex_shrink_0()
                                    .px_2p5()
                                    .rounded(px(6.0))
                                    .bg(p.bg_sidebar)
                                    .border_1()
                                    .border_color(p.border)
                                    .child(ui_icon(UiIcon::Folder, 13.0, p.text_muted))
                                    .child(
                                        div()
                                            .font_family(SharedString::from("Menlo"))
                                            .text_size(crate::theme::ui_px(11.5))
                                            .text_color(p.text_secondary)
                                            .truncate()
                                            .child(existing_dir.clone()),
                                    ),
                            );
                    } else {
                        let field_h = crate::theme::ui_input_h();
                        body = body
                            .child(field_label("所在目录", p))
                            .child(
                                div()
                                    .flex()
                                    .items_center()
                                    .flex_shrink_0()
                                    .gap_1p5()
                                    .child(div().flex_1().min_w_0().child(parent_in.clone()))
                                    .child(
                                        div()
                                            .id("cp-browse-parent")
                                            .flex()
                                            .items_center()
                                            .justify_center()
                                            .h(field_h)
                                            .min_h(field_h)
                                            .px_2p5()
                                            .rounded(px(6.0))
                                            .bg(p.bg_sidebar)
                                            .border_1()
                                            .border_color(p.border_strong)
                                            .text_size(crate::theme::ui_px(11.5))
                                            .text_color(p.text_primary)
                                            .cursor(CursorStyle::PointingHand)
                                            .hover(move |s| s.bg(p.bg_hover))
                                            .on_mouse_down(
                                                MouseButton::Left,
                                                cx.listener(move |_, _, _, cx| {
                                                    let target_field = parent_for_browse.clone();
                                                    let rx = cx.prompt_for_paths(
                                                        gpui::PathPromptOptions {
                                                            files: false,
                                                            directories: true,
                                                            multiple: false,
                                                            prompt: None,
                                                        },
                                                    );
                                                    cx.spawn(async move |this, cx| {
                                                        if let Ok(Ok(Some(paths))) = rx.await {
                                                            if let Some(dir) =
                                                                paths.into_iter().next()
                                                            {
                                                                let s = dir
                                                                    .to_string_lossy()
                                                                    .to_string();
                                                                let _ = this.update(cx, |_, cx| {
                                                                    target_field.update(
                                                                        cx,
                                                                        |f, cx| {
                                                                            f.set_text(s, cx);
                                                                        },
                                                                    );
                                                                    cx.notify();
                                                                });
                                                            }
                                                        }
                                                    })
                                                    .detach();
                                                }),
                                            )
                                            .child("浏览"),
                                    ),
                            );

                        if !dir_candidates.is_empty() {
                            let mut cand_list = div()
                                .id("cp-parent-cand")
                                .flex()
                                .flex_col()
                                .flex_shrink_0()
                                .rounded(px(6.0))
                                .bg(p.bg_sidebar)
                                .border_1()
                                .border_color(p.border)
                                .p_1()
                                .gap_0p5();
                            for (ci, cand) in dir_candidates.into_iter().enumerate() {
                                let cand_apply = cand.clone();
                                let p_click = parent_in.clone();
                                cand_list = cand_list.child(
                                    div()
                                        .id(("cp-cand", ci))
                                        .flex()
                                        .items_center()
                                        .gap_1p5()
                                        .px_2()
                                        .py(px(2.5))
                                        .rounded(px(4.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .hover(move |s| s.bg(p.bg_hover))
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |_, _, _, cx| {
                                                p_click.update(cx, |f, cx| {
                                                    f.set_text(cand_apply.clone(), cx)
                                                });
                                                cx.notify();
                                            }),
                                        )
                                        .child(ui_icon(UiIcon::Folder, 11.5, p.text_muted))
                                        .child(
                                            div()
                                                .font_family(SharedString::from("Menlo"))
                                                .text_size(crate::theme::ui_px(10.5))
                                                .text_color(p.text_primary)
                                                .truncate()
                                                .child(cand),
                                        ),
                                );
                            }
                            body = body.child(cand_list);
                        }

                        body = body.child(
                            div()
                                .id("cp-toggle-git")
                                .mt_1()
                                .flex()
                                .items_center()
                                .gap_2()
                                .cursor(CursorStyle::PointingHand)
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|app, _, _, cx| {
                                        if let Some(ModalState::CreateProject {
                                            init_git, ..
                                        }) = &mut app.modal
                                        {
                                            *init_git = !*init_git;
                                        }
                                        cx.notify();
                                    }),
                                )
                                .child(
                                    div()
                                        .w(px(15.0))
                                        .h(px(15.0))
                                        .flex()
                                        .items_center()
                                        .justify_center()
                                        .rounded(px(4.0))
                                        .border_1()
                                        .border_color(if do_git {
                                            p.accent
                                        } else {
                                            p.border_strong
                                        })
                                        .bg(if do_git { p.accent } else { p.bg_canvas })
                                        .when(do_git, |this| {
                                            this.child(ui_icon(UiIcon::Check, 11.0, p.bg_canvas))
                                        }),
                                )
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(12.0))
                                        .text_color(p.text_primary)
                                        .child("初始化 Git 仓库"),
                                ),
                        );
                    }

                    // Unified multi-select panel for child folders / sub-Git repositories
                    if !do_git && !all_entries.is_empty() {
                        let selected_count = all_entries.iter().filter(|e| e.selected).count();
                        let total_count = all_entries.len();
                        let has_git_any = all_entries.iter().any(|e| e.spec.is_git);
                        let fq_all = filter_q.clone();
                        let fq_git = filter_q.clone();

                        let mut sub_box = div()
                            .mt_1()
                            .flex_shrink_0()
                            .p_2p5()
                            .rounded(px(8.0))
                            .bg(p.bg_sidebar)
                            .border_1()
                            .border_color(p.border)
                            .flex()
                            .flex_col()
                            .gap_1p5()
                            .child(
                                div()
                                    .flex()
                                    .items_center()
                                    .justify_between()
                                    .gap_2()
                                    .child(
                                        div()
                                            .text_size(crate::theme::ui_px(11.5))
                                            .font_weight(FontWeight::SEMIBOLD)
                                            .text_color(p.text_primary)
                                            .child(format!(
                                                "关联子仓库 / 子目录 (已选 {selected_count} / {total_count})"
                                            )),
                                    )
                                    .child(
                                        div()
                                            .flex()
                                            .items_center()
                                            .gap_2()
                                            .text_size(crate::theme::ui_px(10.5))
                                            .child(
                                                div()
                                                    .id("cp-sub-all")
                                                    .text_color(p.accent)
                                                    .cursor(CursorStyle::PointingHand)
                                                    .on_mouse_down(
                                                        MouseButton::Left,
                                                        cx.listener(move |app, _, _, cx| {
                                                            if let Some(
                                                                ModalState::CreateProject {
                                                                    sub_entries,
                                                                    ..
                                                                },
                                                            ) = &mut app.modal
                                                            {
                                                                for item in sub_entries.iter_mut() {
                                                                    if fq_all.is_empty()
                                                                        || item
                                                                            .spec
                                                                            .name
                                                                            .to_lowercase()
                                                                            .contains(&fq_all)
                                                                    {
                                                                        item.selected = true;
                                                                    }
                                                                }
                                                            }
                                                            cx.notify();
                                                        }),
                                                    )
                                                    .child("全选"),
                                            )
                                            .when(has_git_any, |this| {
                                                this.child(
                                                    div()
                                                        .id("cp-sub-git-only")
                                                        .text_color(p.text_secondary)
                                                        .cursor(CursorStyle::PointingHand)
                                                        .on_mouse_down(
                                                            MouseButton::Left,
                                                            cx.listener(move |app, _, _, cx| {
                                                                if let Some(
                                                                    ModalState::CreateProject {
                                                                        sub_entries,
                                                                        ..
                                                                    },
                                                                ) = &mut app.modal
                                                                {
                                                                    for item in
                                                                        sub_entries.iter_mut()
                                                                    {
                                                                        if fq_git.is_empty()
                                                                            || item
                                                                                .spec
                                                                                .name
                                                                                .to_lowercase()
                                                                                .contains(&fq_git)
                                                                        {
                                                                            item.selected =
                                                                                item.spec.is_git;
                                                                        }
                                                                    }
                                                                }
                                                                cx.notify();
                                                            }),
                                                        )
                                                        .child("仅 Git 仓"),
                                                )
                                            })
                                            .child(
                                                div()
                                                    .id("cp-sub-none")
                                                    .text_color(p.text_muted)
                                                    .cursor(CursorStyle::PointingHand)
                                                    .on_mouse_down(
                                                        MouseButton::Left,
                                                        cx.listener(|app, _, _, cx| {
                                                            if let Some(
                                                                ModalState::CreateProject {
                                                                    sub_entries,
                                                                    ..
                                                                },
                                                            ) = &mut app.modal
                                                            {
                                                                for item in sub_entries.iter_mut() {
                                                                    item.selected = false;
                                                                }
                                                            }
                                                            cx.notify();
                                                        }),
                                                    )
                                                    .child("清空"),
                                            ),
                                    ),
                            );

                        if !is_import_mode && !scanned_label.is_empty() {
                            sub_box = sub_box.child(
                                div()
                                    .text_size(crate::theme::ui_px(10.0))
                                    .text_color(p.text_muted)
                                    .truncate()
                                    .child(format!(
                                        "可选勾选 {} 下的子仓库或子目录（留空则创建纯独立目录）",
                                        crate::workspace::statusbar::compact_home_path(
                                            &scanned_label
                                        )
                                    )),
                            );
                        }

                        if total_count > 5 {
                            sub_box = sub_box.child(
                                div()
                                    .flex()
                                    .items_center()
                                    .gap_1p5()
                                    .px_2()
                                    .py(px(3.0))
                                    .rounded(px(5.0))
                                    .bg(p.bg_canvas)
                                    .border_1()
                                    .border_color(p.border)
                                    .child(ui_icon(UiIcon::Search, 12.0, p.text_muted))
                                    .child(div().flex_1().min_w_0().child(filter_in)),
                            );
                        }

                        let mut rows_col = div()
                            .id("cp-sub-list")
                            .flex()
                            .flex_col()
                            .gap_1();

                        for (si, item) in all_entries.iter().enumerate() {
                            if !filter_q.is_empty()
                                && !item.spec.name.to_lowercase().contains(&filter_q)
                            {
                                continue;
                            }
                            let is_sel = item.selected;
                            let is_git = item.spec.is_git;
                            let badge_txt = if is_git {
                                format!("⎇ {}", item.spec.base_branch)
                            } else {
                                "目录".to_string()
                            };
                            rows_col = rows_col.child(
                                div()
                                    .id(("cp-sub-row", si))
                                    .flex()
                                    .items_center()
                                    .justify_between()
                                    .gap_1p5()
                                    .px_2()
                                    .py_1()
                                    .rounded(px(5.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .bg(if is_sel {
                                        p.bg_canvas
                                    } else {
                                        gpui::transparent_black()
                                    })
                                    .border_1()
                                    .border_color(if is_sel { p.border_strong } else { p.border })
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            if let Some(ModalState::CreateProject {
                                                sub_entries,
                                                ..
                                            }) = &mut app.modal
                                            {
                                                if let Some(t) = sub_entries.get_mut(si) {
                                                    t.selected = !t.selected;
                                                }
                                            }
                                            cx.notify();
                                        }),
                                    )
                                    .child(
                                        div()
                                            .flex()
                                            .items_center()
                                            .gap_1p5()
                                            .min_w_0()
                                            .flex_1()
                                            .child(
                                                div()
                                                    .w(px(14.0))
                                                    .h(px(14.0))
                                                    .flex()
                                                    .items_center()
                                                    .justify_center()
                                                    .rounded(px(3.0))
                                                    .flex_shrink_0()
                                                    .border_1()
                                                    .border_color(if is_sel {
                                                        p.accent
                                                    } else {
                                                        p.border_strong
                                                    })
                                                    .bg(if is_sel {
                                                        p.accent
                                                    } else {
                                                        p.bg_canvas
                                                    })
                                                    .when(is_sel, |this| {
                                                        this.child(ui_icon(
                                                            UiIcon::Check,
                                                            10.0,
                                                            p.bg_canvas,
                                                        ))
                                                    }),
                                            )
                                            .child(
                                                div()
                                                    .text_size(crate::theme::ui_px(11.5))
                                                    .text_color(if is_sel {
                                                        p.text_primary
                                                    } else {
                                                        p.text_secondary
                                                    })
                                                    .truncate()
                                                    .child(item.spec.name.clone()),
                                            ),
                                    )
                                    .child(
                                        div()
                                            .px_1()
                                            .rounded(px(3.0))
                                            .bg(p.bg_elevated)
                                            .text_size(crate::theme::ui_px(9.5))
                                            .text_color(if is_git {
                                                p.accent
                                            } else {
                                                p.text_muted
                                            })
                                            .flex_shrink_0()
                                            .child(badge_txt),
                                    ),
                            );
                        }
                        sub_box = sub_box.child(rows_col);
                        body = body.child(sub_box);
                    }
                }

                let modal_title = if is_wt_mode {
                    "新建项目 · Git Worktree"
                } else if is_import_mode {
                    "添加项目目录"
                } else {
                    "新建项目"
                };
                let submit_label = if is_wt_mode {
                    if wt_creating {
                        "创建中..."
                    } else {
                        "创建 Worktree 项目"
                    }
                } else if is_import_mode {
                    "添加项目"
                } else {
                    "创建项目"
                };
                let modal_w = if is_wt_mode { 620.0 } else { 520.0 };

                let cp_content = div()
                    .flex()
                    .flex_col()
                    .when_some(target_group_name, |this, gname| {
                        this.child(
                            div()
                                .px_3()
                                .pt_2()
                                .flex()
                                .items_center()
                                .min_w_0()
                                .gap_1p5()
                                .text_size(crate::theme::ui_px(11.0))
                                .text_color(p.text_muted)
                                .child(ui_icon(UiIcon::Folders, 12.0, p.accent))
                                .child(
                                    div()
                                        .flex_shrink_0()
                                        .child("创建后将自动归入项目组:"),
                                )
                                .child(
                                    div()
                                        .min_w_0()
                                        .truncate()
                                        .px_1p5()
                                        .py(px(1.0))
                                        .rounded(px(4.0))
                                        .bg(p.accent_bg)
                                        .text_color(p.accent)
                                        .font_weight(FontWeight::MEDIUM)
                                        .child(gname),
                                ),
                        )
                    })
                    .child(mode_tabs)
                    .child(body);

                modal_shell(
                    modal_title,
                    modal_w,
                    p,
                    cx,
                    cp_content,
                    div()
                        .id("cp-submit")
                        .px_3()
                        .py_1p5()
                        .rounded(px(6.0))
                        .bg(if wt_creating {
                            p.bg_active
                        } else {
                            p.accent
                        })
                        .text_color(if wt_creating {
                            p.text_muted
                        } else {
                            p.bg_canvas
                        })
                        .font_weight(FontWeight::SEMIBOLD)
                        .cursor(CursorStyle::PointingHand)
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                let name = name_in.read(cx).text().trim().to_string();
                                let parent_raw =
                                    expand_tilde_path(parent_in.read(cx).text().trim());
                                if is_wt_mode {
                                    app.submit_worktree_project_from_modal(name, parent_raw, cx);
                                    return;
                                }
                                let (import_opt, target_gid, should_git, selected_specs) = match &app.modal {
                                    Some(ModalState::CreateProject {
                                        import_dir,
                                        target_group_id,
                                        init_git,
                                        sub_entries,
                                        ..
                                    }) => {
                                        let specs: Vec<SubRepoSpec> = if *init_git {
                                            Vec::new()
                                        } else {
                                            sub_entries
                                                .iter()
                                                .filter(|s| s.selected)
                                                .map(|s| s.spec.clone())
                                                .collect()
                                        };
                                        (
                                            import_dir.clone(),
                                            target_group_id.clone(),
                                            *init_git,
                                            specs,
                                        )
                                    }
                                    _ => (None, None, false, Vec::new()),
                                };

                                if let Some(dir) = import_opt {
                                    let alias = if name.is_empty() { None } else { Some(name) };
                                    app.close_modal(cx);
                                    app.finalize_add_project_in_group(
                                        dir,
                                        alias,
                                        selected_specs,
                                        target_gid,
                                        cx,
                                    );
                                    return;
                                }

                                if name.is_empty()
                                    || name.contains('/')
                                    || name.contains('\\')
                                    || name == "."
                                    || name == ".."
                                {
                                    app.set_toast("请输入有效的项目名称", true, cx);
                                    return;
                                }
                                if parent_raw.trim().is_empty() {
                                    app.set_toast("请指定所在目录", true, cx);
                                    return;
                                }
                                let parent_path = PathBuf::from(&parent_raw);
                                let parent_same_name = !should_git
                                    && !selected_specs.is_empty()
                                    && parent_path
                                        .file_name()
                                        .is_some_and(|f| f.to_string_lossy() == name);
                                let target = if parent_same_name {
                                    parent_path
                                } else {
                                    parent_path.join(&name)
                                };
                                if let Err(err) = std::fs::create_dir_all(&target) {
                                    app.set_toast(format!("创建项目目录失败: {err}"), true, cx);
                                    return;
                                }
                                if should_git && !target.join(".git").exists() {
                                    let _ = std::process::Command::new("git")
                                        .args(["init", "-b", "main"])
                                        .current_dir(&target)
                                        .output();
                                }
                                let path_str = target.to_string_lossy().to_string();
                                app.close_modal(cx);
                                app.finalize_add_project_in_group(
                                    path_str,
                                    None,
                                    selected_specs,
                                    target_gid,
                                    cx,
                                );
                            }),
                        )
                        .child(submit_label),
                )
                .into_any_element()
            }

            Some(ModalState::RenameSession {
                session_id,
                name_input,
            }) => {
                let sid = session_id.clone();
                let inp = name_input.clone();
                modal_shell(
                    "重命名会话",
                    420.0,
                    p,
                    cx,
                    div()
                        .p_3()
                        .flex()
                        .flex_col()
                        .gap_2()
                        .child(field_label("会话名称", p))
                        .child(inp.clone())
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(11.0))
                                .text_color(p.text_muted)
                                .child("修改后将实时同步到桌面端与终端侧的 Hive Session 列表。"),
                        ),
                    div()
                        .id("rs-submit")
                        .px_3()
                        .py_1p5()
                        .rounded(px(6.0))
                        .bg(p.accent)
                        .text_color(p.bg_canvas)
                        .font_weight(FontWeight::SEMIBOLD)
                        .cursor(CursorStyle::PointingHand)
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                let new_name = inp.read(cx).text().trim().to_string();
                                if new_name.is_empty() {
                                    app.set_toast("请输入会话名称", true, cx);
                                    return;
                                }
                                app.close_modal(cx);
                                app.rename_session(&sid, new_name, cx);
                            }),
                        )
                        .child("保存"),
                )
                .into_any_element()
            }

            Some(ModalState::RenameProject {
                repo_root,
                name_input,
            }) => {
                let root = repo_root.clone();
                let inp = name_input.clone();
                modal_shell(
                    "重命名项目",
                    420.0,
                    p,
                    cx,
                    div()
                        .p_3()
                        .flex()
                        .flex_col()
                        .gap_2()
                        .child(field_label("项目名称", p))
                        .child(inp.clone())
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(11.0))
                                .text_color(p.text_muted)
                                .child("仅修改在 Hive 中的显示名称，不会改动磁盘上的文件夹名；留空则恢复默认名称。"),
                        ),
                    div()
                        .id("rp-submit")
                        .px_3()
                        .py_1p5()
                        .rounded(px(6.0))
                        .bg(p.accent)
                        .text_color(p.bg_canvas)
                        .font_weight(FontWeight::SEMIBOLD)
                        .cursor(CursorStyle::PointingHand)
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                let new_name = inp.read(cx).text().to_string();
                                app.close_modal(cx);
                                app.rename_project(&root, new_name, cx);
                            }),
                        )
                        .child("保存"),
                )
                .into_any_element()
            }

            Some(ModalState::RenameProjectGroup {
                group_id,
                name_input,
            }) => {
                let gid = group_id.clone();
                let inp = name_input.clone();
                modal_shell(
                    "重命名项目组",
                    420.0,
                    p,
                    cx,
                    div()
                        .p_3()
                        .flex()
                        .flex_col()
                        .gap_2()
                        .child(field_label("项目组名称", p))
                        .child(inp.clone()),
                    div()
                        .id("rpg-submit")
                        .px_3()
                        .py_1p5()
                        .rounded(px(6.0))
                        .bg(p.accent)
                        .text_color(p.bg_canvas)
                        .font_weight(FontWeight::SEMIBOLD)
                        .cursor(CursorStyle::PointingHand)
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                let new_name = inp.read(cx).text().trim().to_string();
                                if new_name.is_empty() {
                                    app.set_toast("请输入项目组名称", true, cx);
                                    return;
                                }
                                app.close_modal(cx);
                                app.rename_project_group(&gid, new_name, cx);
                            }),
                        )
                        .child("保存"),
                )
                .into_any_element()
            }

            Some(ModalState::ConfirmDeleteProject {
                repo_root,
                clean_worktrees,
                wt_info,
                checking_dirty,
            }) => {
                let root = repo_root.clone();
                let do_clean = *clean_worktrees;
                let info = wt_info.clone();
                let is_checking_dirty = *checking_dirty;
                let has_wt = info.has_worktrees();
                let dirty_cnt = info.dirty_count();
                let proj_name = self.project_display_name(&root);
                let open_terms = self.count_project_open_terminals(&root, cx);

                div()
                    .w(px(if has_wt { 470.0 } else { 430.0 }))
                    .p_5()
                    .rounded(px(12.0))
                    .bg(p.bg_elevated)
                    .border_1()
                    .border_color(p.border_strong)
                    .shadow_lg()
                    .overflow_hidden()
                    .flex()
                    .flex_col()
                    .gap_3()
                    .occlude()
                    .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
                    .child(
                        div()
                            .w_full()
                            .min_w_0()
                            .text_size(crate::theme::ui_px(15.5))
                            .font_weight(FontWeight::BOLD)
                            .text_color(p.text_primary)
                            .child(if has_wt {
                                "删除 Worktree 项目"
                            } else {
                                "删除项目"
                            }),
                    )
                    .child(
                        div()
                            .w_full()
                            .min_w_0()
                            .text_size(crate::theme::ui_px(13.0))
                            .line_height(px(20.0))
                            .text_color(p.text_secondary)
                            .child(if has_wt && do_clean {
                                format!(
                                    "将「{proj_name}」从 Hive 中移除，并同时清理下方本地 Git Worktree 目录。"
                                )
                            } else {
                                format!(
                                    "将「{proj_name}」从 Hive 中移除，文件仍保留在你的磁盘上。"
                                )
                            }),
                    )
                    .when(open_terms > 0, |this| {
                        this.child(
                            div()
                                .w_full()
                                .min_w_0()
                                .text_size(crate::theme::ui_px(12.5))
                                .font_weight(FontWeight::MEDIUM)
                                .text_color(p.text_primary)
                                .child(format!("此项目中打开的 {open_terms} 个终端将被关闭")),
                        )
                    })
                    .when(has_wt, |this| {
                        let mut pills = div().w_full().min_w_0().flex().flex_wrap().gap_1();
                        for ent in info.entries.iter().take(12) {
                            pills = pills.child(
                                div()
                                    .max_w_full()
                                    .truncate()
                                    .px_1p5()
                                    .py(px(1.5))
                                    .rounded(px(4.0))
                                    .bg(p.bg_canvas)
                                    .border_1()
                                    .border_color(if ent.is_dirty {
                                        p.warning
                                    } else {
                                        p.border
                                    })
                                    .font_family(SharedString::from("Menlo"))
                                    .text_size(crate::theme::ui_px(10.0))
                                    .text_color(if ent.is_dirty {
                                        p.warning
                                    } else {
                                        p.text_secondary
                                    })
                                    .child(if ent.is_dirty {
                                        format!("{} · 未提交", ent.name)
                                    } else {
                                        ent.name.clone()
                                    }),
                            );
                        }
                        this.child(
                            div()
                                .w_full()
                                .min_w_0()
                                .overflow_hidden()
                                .p_2p5()
                                .rounded(px(8.0))
                                .bg(p.bg_sidebar)
                                .border_1()
                                .border_color(if do_clean { p.danger } else { p.border })
                                .flex()
                                .flex_col()
                                .gap_2()
                                .child(
                                    div()
                                        .id("del-proj-toggle-wt")
                                        .w_full()
                                        .min_w_0()
                                        .flex()
                                        .items_start()
                                        .gap_2()
                                        .cursor(CursorStyle::PointingHand)
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(|app, _, _, cx| {
                                                if let Some(ModalState::ConfirmDeleteProject {
                                                    clean_worktrees,
                                                    ..
                                                }) = &mut app.modal
                                                {
                                                    *clean_worktrees = !*clean_worktrees;
                                                }
                                                cx.notify();
                                            }),
                                        )
                                        .child(
                                            div()
                                                .mt(px(2.0))
                                                .w(px(15.0))
                                                .h(px(15.0))
                                                .flex()
                                                .items_center()
                                                .justify_center()
                                                .rounded(px(4.0))
                                                .flex_shrink_0()
                                                .border_1()
                                                .border_color(if do_clean {
                                                    p.danger
                                                } else {
                                                    p.border_strong
                                                })
                                                .bg(if do_clean {
                                                    p.danger
                                                } else {
                                                    p.bg_canvas
                                                })
                                                .when(do_clean, |c| {
                                                    c.child(ui_icon(
                                                        UiIcon::Check,
                                                        11.0,
                                                        gpui::white(),
                                                    ))
                                                }),
                                        )
                                        .child(
                                            div()
                                                .flex()
                                                .flex_col()
                                                .flex_1()
                                                .min_w_0()
                                                .gap_0p5()
                                                .child(
                                                    div()
                                                        .w_full()
                                                        .min_w_0()
                                                        .line_height(px(16.0))
                                                        .text_size(crate::theme::ui_px(12.0))
                                                        .font_weight(FontWeight::SEMIBOLD)
                                                        .text_color(if do_clean {
                                                            p.danger
                                                        } else {
                                                            p.text_primary
                                                        })
                                                        .child(format!(
                                                            "同时清理本地 Git Worktree 目录（共 {} 个工作树）",
                                                            info.entries.len()
                                                        )),
                                                )
                                                .child(
                                                    div()
                                                        .w_full()
                                                        .min_w_0()
                                                        .line_height(px(16.0))
                                                        .text_size(crate::theme::ui_px(10.5))
                                                        .text_color(p.text_muted)
                                                        .child("仅删除 Linked Worktree 目录并执行 git worktree prune，源主仓库与分支安全保留"),
                                                ),
                                        ),
                                )
                                .child(pills)
                                .when(is_checking_dirty && dirty_cnt == 0, |w| {
                                    w.child(
                                        div()
                                            .w_full()
                                            .min_w_0()
                                            .line_height(px(16.0))
                                            .text_size(crate::theme::ui_px(10.5))
                                            .text_color(p.text_muted)
                                            .child("正在后台检测各工作树未提交状态..."),
                                    )
                                })
                                .when(dirty_cnt > 0, |w| {
                                    w.child(
                                        div()
                                            .w_full()
                                            .min_w_0()
                                            .line_height(px(16.0))
                                            .text_size(crate::theme::ui_px(11.0))
                                            .text_color(p.warning)
                                            .child(format!(
                                                "⚠ 检测到其中 {dirty_cnt} 个工作树存在未提交更改，勾选清理将永久丢弃这些未提交改动"
                                            )),
                                    )
                                }),
                        )
                    })
                    .child(
                        div()
                            .mt_2()
                            .flex()
                            .items_center()
                            .justify_end()
                            .gap_2()
                            .child(
                                div()
                                    .id("del-proj-cancel")
                                    .px_4()
                                    .py_1p5()
                                    .rounded(px(7.0))
                                    .bg(p.bg_sidebar)
                                    .border_1()
                                    .border_color(p.border_strong)
                                    .text_size(crate::theme::ui_px(12.5))
                                    .text_color(p.text_primary)
                                    .cursor(CursorStyle::PointingHand)
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| app.close_modal(cx)),
                                    )
                                    .child("取消"),
                            )
                            .child(
                                div()
                                    .id("del-proj-confirm")
                                    .px_4()
                                    .py_1p5()
                                    .rounded(px(7.0))
                                    .bg(p.danger)
                                    .text_size(crate::theme::ui_px(12.5))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .text_color(gpui::white())
                                    .cursor(CursorStyle::PointingHand)
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            app.close_modal(cx);
                                            app.confirm_remove_project(&root, do_clean, &info, cx);
                                        }),
                                    )
                                    .child(if has_wt && do_clean {
                                        "移除并清理 Worktree"
                                    } else if has_wt {
                                        "仅从列表移除"
                                    } else {
                                        "移除"
                                    }),
                            ),
                    )
                    .into_any_element()
            }

            Some(ModalState::ConfirmDeleteProjectGroup {
                group_id,
                group_name,
            }) => {
                let gid = group_id.clone();
                let gname = group_name.clone();
                div()
                    .w(px(420.0))
                    .p_5()
                    .rounded(px(12.0))
                    .bg(p.bg_elevated)
                    .border_1()
                    .border_color(p.border_strong)
                    .shadow_lg()
                    .overflow_hidden()
                    .occlude()
                    .flex()
                    .flex_col()
                    .gap_3()
                    .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
                    .child(
                        div()
                            .w_full()
                            .min_w_0()
                            .text_size(crate::theme::ui_px(15.5))
                            .font_weight(FontWeight::BOLD)
                            .text_color(p.text_primary)
                            .child("删除项目组"),
                    )
                    .child(
                        div()
                            .w_full()
                            .min_w_0()
                            .text_size(crate::theme::ui_px(13.0))
                            .line_height(px(20.0))
                            .text_color(p.text_secondary)
                            .child(format!(
                                "此操作仅移除项目组「{gname}」，组内项目仍会保留在顶层项目列表中。"
                            )),
                    )
                    .child(
                        div()
                            .mt_2()
                            .flex()
                            .items_center()
                            .justify_end()
                            .gap_2()
                            .child(
                                div()
                                    .id("del-pg-cancel")
                                    .px_4()
                                    .py_1p5()
                                    .rounded(px(7.0))
                                    .bg(p.bg_sidebar)
                                    .border_1()
                                    .border_color(p.border_strong)
                                    .text_size(crate::theme::ui_px(12.5))
                                    .text_color(p.text_primary)
                                    .cursor(CursorStyle::PointingHand)
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| app.close_modal(cx)),
                                    )
                                    .child("取消"),
                            )
                            .child(
                                div()
                                    .id("del-pg-confirm")
                                    .px_4()
                                    .py_1p5()
                                    .rounded(px(7.0))
                                    .bg(p.danger)
                                    .text_size(crate::theme::ui_px(12.5))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .text_color(gpui::white())
                                    .cursor(CursorStyle::PointingHand)
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            app.close_modal(cx);
                                            app.delete_project_group(&gid, cx);
                                        }),
                                    )
                                    .child("删除"),
                            ),
                    )
                    .into_any_element()
            }

            Some(ModalState::NewSession {
                repo_root,
                name_input,
                mode,
                governance,
                template_id,
                custom_team,
                templates,
                driver,
                model_input,
                role_rows,
                editing_role_picker,
                sub_repos,
                enable_isolation,
                isolation_kind,
                target_branch_input,
            }) => {
                let root = repo_root.clone();
                let name_in = name_input.clone();
                let model_in = model_input.clone();
                let branch_in = target_branch_input.clone();
                ensure_notify_on_field_change(&model_in, cx);
                ensure_notify_on_field_change(&branch_in, cx);
                let cur_mode = mode.clone();
                let cur_governance = governance.clone();
                let is_solo = cur_mode == "solo";
                let cur_template_id = template_id.clone();
                let is_custom_team = *custom_team;
                let tmpl_list = templates.clone();
                let cur_driver = driver.clone();
                let cur_model = model_in.read(cx).text().trim().to_string();
                let cur_role_rows = role_rows.clone();
                for rr in &cur_role_rows {
                    ensure_notify_on_field_change(&rr.name_input, cx);
                    ensure_notify_on_field_change(&rr.model_input, cx);
                }
                let cur_picker_slot = *editing_role_picker;
                let cur_iso_enabled = *enable_isolation;
                let cur_iso_kind = isolation_kind.clone();
                let sub_list: Vec<SubRepoSelection> = sub_repos.clone();
                let discovered = first_class_agent_clis(discover_installed_agent_clis());
                let presets = model_presets_for_driver(&cur_driver);

                let selected_sub_count = sub_list.iter().filter(|s| s.selected).count();
                let has_selected_git_sub = sub_list.iter().any(|s| s.selected && s.spec.is_git);
                let ns_modal_w = (win_w - 64.0).clamp(580.0, 680.0);

                let mode_choices: [(&'static str, &'static str, &'static str, &'static str, &'static str); 4] = [
                    (
                        "ns-mode-solo",
                        "solo",
                        "弹性单主控",
                        "纯净启动原生 CLI，不注入协调官噪音；复杂跨仓排查或并行子任务时可随时派生即用即毁临时探针。",
                        "纯净原生 CLI，遇跨仓检索或并行子项可按需派生即用即毁探针",
                    ),
                    (
                        "ns-mode-team",
                        "team",
                        "多智能体团队",
                        "启用 @coord 协调官、协作留言板、Task DAG 与多角色并发编排，默认协同分治，可按需开启红蓝对抗。",
                        "启用 @coord 协调官、留言板与 Task DAG，支持多角色协同或红蓝对抗",
                    ),
                    (
                        "ns-mode-writing",
                        "writing",
                        "写作编审",
                        "面向长文、技术方案与报告编创，免除 Git 洁净提交限制，自动核验 SHA-256 文档快照指纹。",
                        "面向文档与内容编创，免 Git 提交门控，自动校验 SHA-256 文档快照",
                    ),
                    (
                        "ns-mode-research",
                        "research",
                        "并行调研",
                        "多路独立取证与交叉反证避免确认偏差，免除 Git 提交门控，汇总输出结构化综合研报。",
                        "多路独立取证与交叉反证，汇总输出结构化研报",
                    ),
                ];

                let active_mode_hint = mode_choices
                    .iter()
                    .find(|(_, val, _, _, _)| *val == cur_mode.as_str())
                    .map(|(_, _, _, _, short)| *short)
                    .unwrap_or("纯净原生 CLI，按需派生即用即毁探针");

                let mode_row = div().flex().flex_shrink_0().gap_1p5().children(
                    mode_choices
                        .into_iter()
                        .map(|(id, val, title, tip_body, _)| {
                            let act = cur_mode == val;
                            div()
                                .id(id)
                                .flex_1()
                                .min_w_0()
                                .flex()
                                .items_center()
                                .justify_center()
                                .px_2p5()
                                .py_1p5()
                                .rounded(px(6.0))
                                .cursor(CursorStyle::PointingHand)
                                .bg(if act { p.accent_bg } else { p.bg_sidebar })
                                .border_1()
                                .border_color(if act { p.accent } else { p.border })
                                .hover(move |s| s.bg(if act { p.accent_bg } else { p.bg_hover }))
                                .tooltip(ui_rich_tooltip(title, val, tip_body, "", p))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(move |app, _, _, cx| {
                                        if let Some(ModalState::NewSession {
                                            mode,
                                            template_id,
                                            custom_team,
                                            templates,
                                            role_rows,
                                            editing_role_picker,
                                            ..
                                        }) = &mut app.modal
                                        {
                                            *mode = val.to_string();
                                            *editing_role_picker = None;
                                            if val == "solo" {
                                                template_id.clear();
                                                *custom_team = false;
                                                role_rows.clear();
                                            } else if !*custom_team && !template_id.is_empty() {
                                                let matches_mode = templates
                                                    .iter()
                                                    .find(|t| t.id == *template_id)
                                                    .map(|t| {
                                                        t.mode.trim().is_empty()
                                                            || t.mode.eq_ignore_ascii_case(val)
                                                    })
                                                    .unwrap_or(false);
                                                if !matches_mode {
                                                    template_id.clear();
                                                    role_rows.clear();
                                                }
                                            }
                                        }
                                        cx.notify();
                                    }),
                                )
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(11.5))
                                        .font_weight(if act {
                                            FontWeight::SEMIBOLD
                                        } else {
                                            FontWeight::MEDIUM
                                        })
                                        .text_color(if act { p.accent } else { p.text_primary })
                                        .truncate()
                                        .child(title),
                                )
                        }),
                );

                let mut body = div()
                    .id("ns-body-scroll")
                    .flex()
                    .flex_col()
                    .gap_2()
                    .p_3()
                    .max_h(px(modal_body_max_h))
                    .overflow_y_scroll()
                    // 1. Session Mode Switcher: single-row 4-way compact capsules + 1-line pure text summary
                    .child(field_label_with_help(
                        "ns-help-mode",
                        "会话模式",
                        "会话模式对照",
                        "· 弹性单主控 (solo)：纯净原生 CLI，按需派生即用即毁探针\n· 多智能体团队 (team)：@coord 协调官 + 留言板 + Task DAG\n· 写作编审 (writing)：免 Git 提交限制，校验 SHA-256 文档快照\n· 并行调研 (research)：多路独立取证交叉反证，输出综合研报",
                        p,
                    ))
                    .child(mode_row)
                    .child(active_selection_hint(active_mode_hint, p));

                // 2. Governance policy & unified "团队设置" (Team Setup: presets with free model selection + custom team)
                if !is_solo {
                    let gov_choices: [(&'static str, &'static str, &'static str, &'static str); 3] = [
                        (
                            "cooperative",
                            "协同分治 · 默认",
                            "非对抗并行分治：依托 Task DAG 自动解锁推进，互不重叠的子仓库或非 Git 普通子文件夹 (scoped_dir) 可 100% 并发修改。",
                            "并行分治无强制对抗，互不重叠子仓或普通子目录可并发修改",
                        ),
                        (
                            "adversarial",
                            "红蓝对抗",
                            "高可靠工程双签制衡：@coord 严守只读裁判，强制单写锁串行交审移交、独立 @verifier 审校与 Fix-on-Review 门控。",
                            "严格单写锁串行交审移交 + 独立 @verifier 审校与洁净提交门控",
                        ),
                        (
                            "open",
                            "自由研讨",
                            "关闭写锁移交与洁净树阻断，所有成员自由发帖与交叉评议，适合架构方案多视角 PK 与头脑风暴。",
                            "无写锁与洁净树阻断，适合架构脑暴与多视角并行调研",
                        ),
                    ];
                    let active_gov_hint = gov_choices
                        .iter()
                        .find(|(gval, _, _, _)| *gval == cur_governance.as_str())
                        .map(|(_, _, _, short)| *short)
                        .unwrap_or("并行分治无强制对抗，互不重叠子仓或普通子目录可并发修改");

                    let gov_row = div().flex().gap_1p5().flex_shrink_0().children(
                        gov_choices
                            .into_iter()
                            .enumerate()
                            .map(|(gi, (gval, gtitle, gtip, _))| {
                                let act = cur_governance == gval;
                                let g_set = gval.to_string();
                                div()
                                    .id(("ns-gov", gi))
                                    .flex_1()
                                    .min_w_0()
                                    .flex()
                                    .items_center()
                                    .justify_center()
                                    .px_2p5()
                                    .py_1p5()
                                    .rounded(px(6.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .bg(if act { p.accent_bg } else { p.bg_sidebar })
                                    .border_1()
                                    .border_color(if act { p.accent } else { p.border })
                                    .hover(move |s| {
                                        s.bg(if act { p.accent_bg } else { p.bg_hover })
                                    })
                                    .tooltip(ui_rich_tooltip(gtitle, gval, gtip, "", p))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            if let Some(ModalState::NewSession {
                                                governance, ..
                                            }) = &mut app.modal
                                            {
                                                *governance = g_set.clone();
                                            }
                                            cx.notify();
                                        }),
                                    )
                                    .child(
                                        div()
                                            .text_size(crate::theme::ui_px(11.0))
                                            .font_weight(if act {
                                                FontWeight::SEMIBOLD
                                            } else {
                                                FontWeight::MEDIUM
                                            })
                                            .text_color(if act { p.accent } else { p.text_primary })
                                            .truncate()
                                            .child(gtitle),
                                    )
                            }),
                    );

                    // Filter preset templates strictly by active session mode
                    let filtered_tmpls: Vec<&crate::models::TeamTemplateDto> = tmpl_list
                        .iter()
                        .filter(|t| {
                            t.mode.trim().is_empty()
                                || t.mode.eq_ignore_ascii_case(&cur_mode)
                        })
                        .collect();

                    let is_blank = !is_custom_team
                        && (cur_template_id.is_empty()
                            || !filtered_tmpls.iter().any(|t| t.id == cur_template_id));
                    let selected_tmpl = if is_blank || is_custom_team {
                        None
                    } else {
                        filtered_tmpls
                            .iter()
                            .copied()
                            .find(|t| t.id == cur_template_id)
                    };

                    let team_active_hint = if is_custom_team {
                        "自定义团队：自由增删角色并指定职责、智能体 CLI 与模型，@coord 固定负责统筹协调".to_string()
                    } else if let Some(t) = selected_tmpl {
                        let desc = t.description.trim();
                        if desc.is_empty() {
                            "预设固定角色职责，可在下方为每个角色自由切换智能体与模型".to_string()
                        } else {
                            desc.to_string()
                        }
                    } else {
                        "仅初始化 @coord 协调官，可在下方选择其智能体与模型，后续随时按需孵化角色".to_string()
                    };

                    let mut tmpl_pills = div().flex().flex_wrap().flex_shrink_0().gap_1p5().child(
                        div()
                            .id("ns-tmpl-blank")
                            .flex()
                            .items_center()
                            .gap_1()
                            .px_2p5()
                            .py_1p5()
                            .rounded(px(6.0))
                            .cursor(CursorStyle::PointingHand)
                            .bg(if is_blank { p.accent_bg } else { p.bg_sidebar })
                            .border_1()
                            .border_color(if is_blank { p.accent } else { p.border })
                            .hover(move |s| s.bg(if is_blank { p.accent_bg } else { p.bg_hover }))
                            .tooltip(ui_rich_tooltip(
                                "仅协调官",
                                "blank",
                                "不预设额外常驻成员，仅启动 @coord 协调官并按任务需要随时动态孵化临时或常驻角色。",
                                "初始阵容：@coord (协调官)",
                                p,
                            ))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    if let Some(ModalState::NewSession {
                                        template_id,
                                        custom_team,
                                        role_rows,
                                        editing_role_picker,
                                        ..
                                    }) = &mut app.modal
                                    {
                                        template_id.clear();
                                        *custom_team = false;
                                        role_rows.clear();
                                        *editing_role_picker = None;
                                    }
                                    cx.notify();
                                }),
                            )
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(11.0))
                                    .font_weight(if is_blank {
                                        FontWeight::SEMIBOLD
                                    } else {
                                        FontWeight::MEDIUM
                                    })
                                    .text_color(if is_blank { p.accent } else { p.text_primary })
                                    .child("仅协调官"),
                            ),
                    );

                    for (ti, tmpl) in filtered_tmpls.iter().enumerate() {
                        let is_sel = !is_blank && !is_custom_team && cur_template_id == tmpl.id;
                        let tid = tmpl.id.clone();
                        let tmode = tmpl.mode.clone();
                        let tgov = tmpl.governance.clone();
                        let troles = tmpl.roles.clone();
                        let display_name = if tmpl.name.trim().is_empty() {
                            tmpl.id.clone()
                        } else {
                            tmpl.name.trim().to_string()
                        };
                        let tip_badge = if !tmpl.governance.trim().is_empty() {
                            format!("{} · {}", tmpl.id, tmpl.governance.trim())
                        } else if !tmpl.mode.trim().is_empty() {
                            format!("{} · {}", tmpl.id, tmpl.mode.trim())
                        } else {
                            tmpl.id.clone()
                        };
                        let tip_body = if tmpl.description.trim().is_empty() {
                            format!("预设 {} 个固定角色，可在下方自由更改各角色使用的驱动与模型。", tmpl.roles.len())
                        } else {
                            tmpl.description.trim().to_string()
                        };
                        let mut roster_parts = vec!["@coord".to_string()];
                        for r in &tmpl.roles {
                            roster_parts.push(format!("@{} ({}/{})", r.name, r.role, r.driver));
                        }
                        let tip_footer = format!("默认阵容：{}", roster_parts.join(" · "));
                        let role_badge = format!("+{}", tmpl.roles.len());

                        tmpl_pills = tmpl_pills.child(
                            div()
                                .id(("ns-tmpl", ti))
                                .flex()
                                .items_center()
                                .gap_1()
                                .px_2p5()
                                .py_1p5()
                                .rounded(px(6.0))
                                .cursor(CursorStyle::PointingHand)
                                .bg(if is_sel { p.accent_bg } else { p.bg_sidebar })
                                .border_1()
                                .border_color(if is_sel { p.accent } else { p.border })
                                .hover(move |s| s.bg(if is_sel { p.accent_bg } else { p.bg_hover }))
                                .tooltip(ui_rich_tooltip(
                                    display_name.clone(),
                                    tip_badge,
                                    tip_body,
                                    tip_footer,
                                    p,
                                ))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(move |app, _, _, cx| {
                                        let built_rows: Vec<_> = troles
                                            .iter()
                                            .map(|r| {
                                                app.build_new_session_role_row(
                                                    &r.name,
                                                    &r.role,
                                                    &r.workspace,
                                                    &r.driver,
                                                    &r.model,
                                                    cx,
                                                )
                                            })
                                            .collect();
                                        if let Some(ModalState::NewSession {
                                            mode,
                                            governance,
                                            template_id,
                                            custom_team,
                                            role_rows,
                                            editing_role_picker,
                                            ..
                                        }) = &mut app.modal
                                        {
                                            *template_id = tid.clone();
                                            *custom_team = false;
                                            *role_rows = built_rows;
                                            *editing_role_picker = None;
                                            if !tmode.trim().is_empty() {
                                                *mode = tmode.clone();
                                            }
                                            if !tgov.trim().is_empty() {
                                                *governance = tgov.clone();
                                            }
                                        }
                                        cx.notify();
                                    }),
                                )
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(11.0))
                                        .font_weight(if is_sel {
                                            FontWeight::SEMIBOLD
                                        } else {
                                            FontWeight::MEDIUM
                                        })
                                        .text_color(if is_sel { p.accent } else { p.text_primary })
                                        .child(display_name),
                                )
                                .child(
                                    div()
                                        .px_1()
                                        .rounded(px(3.0))
                                        .bg(p.bg_elevated)
                                        .font_family(SharedString::from("Menlo"))
                                        .text_size(crate::theme::ui_px(9.5))
                                        .text_color(p.text_muted)
                                        .child(role_badge),
                                ),
                        );
                    }

                    // Custom Team pill
                    tmpl_pills = tmpl_pills.child(
                        div()
                            .id("ns-tmpl-custom")
                            .flex()
                            .items_center()
                            .gap_1()
                            .px_2p5()
                            .py_1p5()
                            .rounded(px(6.0))
                            .cursor(CursorStyle::PointingHand)
                            .bg(if is_custom_team { p.accent_bg } else { p.bg_sidebar })
                            .border_1()
                            .border_color(if is_custom_team { p.accent } else { p.border })
                            .hover(move |s| {
                                s.bg(if is_custom_team {
                                    p.accent_bg
                                } else {
                                    p.bg_hover
                                })
                            })
                            .tooltip(ui_rich_tooltip(
                                "自定义团队",
                                "custom",
                                "创建会话时自由增删多个自定义角色，独立配置每个角色的职责（开发/评审/巡检）、底层智能体与模型。",
                                "点击下方「+ 添加角色」扩展团队阵容",
                                p,
                            ))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    let need_seed = matches!(
                                        &app.modal,
                                        Some(ModalState::NewSession { role_rows, .. }) if role_rows.is_empty()
                                    );
                                    let seed_row = if need_seed {
                                        let pref = app.preferred_installed_driver();
                                        Some(app.build_new_session_role_row(
                                            "coder", "worker", "inherit", &pref, "", cx,
                                        ))
                                    } else {
                                        None
                                    };
                                    if let Some(ModalState::NewSession {
                                        template_id,
                                        custom_team,
                                        role_rows,
                                        editing_role_picker,
                                        ..
                                    }) = &mut app.modal
                                    {
                                        template_id.clear();
                                        *custom_team = true;
                                        *editing_role_picker = None;
                                        if let Some(r) = seed_row {
                                            role_rows.push(r);
                                        }
                                    }
                                    cx.notify();
                                }),
                            )
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(11.0))
                                    .font_weight(if is_custom_team {
                                        FontWeight::SEMIBOLD
                                    } else {
                                        FontWeight::MEDIUM
                                    })
                                    .text_color(if is_custom_team {
                                        p.accent
                                    } else {
                                        p.text_primary
                                    })
                                    .child("自定义团队"),
                            ),
                    );

                    // Helper closure to render the inline compact Driver + Model picker for a role slot
                    // slot == 0 => @coord, slot == idx + 1 => role_rows[idx]
                    let render_inline_picker =
                        |slot: usize,
                         slot_drv: &str,
                         slot_model_in: &Entity<TextField>,
                         cx: &mut Context<Self>| {
                            let slot_cur_model = slot_model_in.read(cx).text().trim().to_string();
                            let slot_presets = model_presets_for_driver(slot_drv);
                            let minp = slot_model_in.clone();
                            div()
                                .flex()
                                .flex_col()
                                .gap_1p5()
                                .p_2()
                                .mt_1()
                                .rounded(px(5.0))
                                .bg(p.bg_canvas)
                                .border_1()
                                .border_color(p.border_strong)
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
                                                .children(discovered.iter().enumerate().map(
                                                    |(di, cli)| {
                                                        let act = slot_drv == cli.name;
                                                        let d_str = cli.name.to_string();
                                                        let installed = cli.installed;
                                                        div()
                                                            .id(("ns-rp-drv", slot * 16 + di))
                                                            .flex()
                                                            .items_center()
                                                            .gap_1()
                                                            .px_2()
                                                            .py(px(2.5))
                                                            .rounded(px(4.0))
                                                            .cursor(CursorStyle::PointingHand)
                                                            .bg(if act {
                                                                p.accent_bg
                                                            } else {
                                                                p.bg_sidebar
                                                            })
                                                            .border_1()
                                                            .border_color(if act {
                                                                p.accent
                                                            } else {
                                                                p.border
                                                            })
                                                            .text_size(crate::theme::ui_px(10.5))
                                                            .text_color(if act {
                                                                p.accent
                                                            } else if installed {
                                                                p.text_primary
                                                            } else {
                                                                p.text_muted
                                                            })
                                                            .on_mouse_down(
                                                                MouseButton::Left,
                                                                cx.listener(
                                                                    move |app, _, _, cx| {
                                                                        if let Some(
                                                                            ModalState::NewSession {
                                                                                driver,
                                                                                model_input,
                                                                                role_rows,
                                                                                ..
                                                                            },
                                                                        ) = &mut app.modal
                                                                        {
                                                                            if slot == 0 {
                                                                                if *driver != d_str {
                                                                                    *driver =
                                                                                        d_str.clone();
                                                                                    model_input
                                                                                        .update(
                                                                                            cx,
                                                                                            |f, cx| {
                                                                                                f.clear(cx);
                                                                                            },
                                                                                        );
                                                                                }
                                                                            } else if let Some(rr) =
                                                                                role_rows
                                                                                    .get_mut(slot - 1)
                                                                            {
                                                                                if rr.driver != d_str
                                                                                {
                                                                                    rr.driver =
                                                                                        d_str.clone();
                                                                                    rr.model_input
                                                                                        .update(
                                                                                            cx,
                                                                                            |f, cx| {
                                                                                                f.clear(cx);
                                                                                            },
                                                                                        );
                                                                                }
                                                                            }
                                                                        }
                                                                        cx.notify();
                                                                    },
                                                                ),
                                                            )
                                                            .child(agent_brand_icon(
                                                                cli.name,
                                                                12.0,
                                                                if act {
                                                                    p.accent
                                                                } else {
                                                                    p.text_secondary
                                                                },
                                                            ))
                                                            .child(cli.name)
                                                    },
                                                )),
                                        )
                                        .child(
                                            div()
                                                .id(("ns-rp-done", slot))
                                                .flex_shrink_0()
                                                .px_2()
                                                .py(px(2.5))
                                                .rounded(px(4.0))
                                                .cursor(CursorStyle::PointingHand)
                                                .bg(p.bg_sidebar)
                                                .border_1()
                                                .border_color(p.border)
                                                .text_size(crate::theme::ui_px(10.0))
                                                .text_color(p.text_secondary)
                                                .hover(move |s| s.bg(p.bg_hover))
                                                .on_mouse_down(
                                                    MouseButton::Left,
                                                    cx.listener(|app, _, _, cx| {
                                                        if let Some(ModalState::NewSession {
                                                            editing_role_picker,
                                                            ..
                                                        }) = &mut app.modal
                                                        {
                                                            *editing_role_picker = None;
                                                        }
                                                        cx.notify();
                                                    }),
                                                )
                                                .child("收起"),
                                        ),
                                )
                                .child(
                                    div().flex().flex_wrap().gap_1().children(
                                        slot_presets.into_iter().enumerate().map(
                                            |(mi, (val, label))| {
                                                let is_sel = slot_cur_model == val;
                                                let val_set = val.clone();
                                                let m_field = minp.clone();
                                                div()
                                                    .id(("ns-rp-mp", slot * 32 + mi))
                                                    .px_2()
                                                    .py(px(2.0))
                                                    .rounded(px(4.0))
                                                    .cursor(CursorStyle::PointingHand)
                                                    .bg(if is_sel {
                                                        p.accent_bg
                                                    } else {
                                                        p.bg_sidebar
                                                    })
                                                    .border_1()
                                                    .border_color(if is_sel {
                                                        p.accent
                                                    } else {
                                                        p.border
                                                    })
                                                    .text_size(crate::theme::ui_px(10.0))
                                                    .text_color(if is_sel {
                                                        p.accent
                                                    } else {
                                                        p.text_secondary
                                                    })
                                                    .hover(move |s| s.bg(p.bg_hover))
                                                    .on_mouse_down(
                                                        MouseButton::Left,
                                                        cx.listener(move |app, _, _, cx| {
                                                            m_field.update(cx, |f, cx| {
                                                                f.set_text(val_set.clone(), cx);
                                                            });
                                                            if let Some(ModalState::NewSession {
                                                                editing_role_picker,
                                                                ..
                                                            }) = &mut app.modal
                                                            {
                                                                *editing_role_picker = None;
                                                            }
                                                            cx.notify();
                                                        }),
                                                    )
                                                    .child(label)
                                            },
                                        ),
                                    ),
                                )
                                .child(minp)
                        };

                    // Compact Role & Model Table (Row 0 = @coord, Rows 1..=N = preset or custom roles)
                    let coord_picker_open = cur_picker_slot == Some(0);
                    let coord_model_label = if cur_model.is_empty() {
                        "默认模型".to_string()
                    } else {
                        cur_model.clone()
                    };

                    let mut roster_box = div()
                        .flex()
                        .flex_col()
                        .flex_shrink_0()
                        .gap_1()
                        .p_2()
                        .rounded(px(7.0))
                        .bg(p.bg_sidebar)
                        .border_1()
                        .border_color(p.border)
                        // Fixed Row 0: @coord (coordinator)
                        .child(
                            div()
                                .flex()
                                .flex_col()
                                .px_2()
                                .py_1()
                                .rounded(px(5.0))
                                .bg(p.bg_elevated)
                                .border_1()
                                .border_color(if coord_picker_open {
                                    p.accent
                                } else {
                                    p.border
                                })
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
                                                .child(
                                                    div()
                                                        .font_family(SharedString::from("Menlo"))
                                                        .text_size(crate::theme::ui_px(11.0))
                                                        .font_weight(FontWeight::SEMIBOLD)
                                                        .text_color(p.text_primary)
                                                        .child("@coord"),
                                                )
                                                .child(
                                                    div()
                                                        .px_1p5()
                                                        .py(px(1.0))
                                                        .rounded(px(4.0))
                                                        .bg(p.accent_bg)
                                                        .text_size(crate::theme::ui_px(9.5))
                                                        .font_weight(FontWeight::MEDIUM)
                                                        .text_color(p.accent)
                                                        .child("协调官"),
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
                                                        .id("ns-coord-picker-btn")
                                                        .flex()
                                                        .items_center()
                                                        .gap_1p5()
                                                        .px_2()
                                                        .py(px(3.0))
                                                        .rounded(px(5.0))
                                                        .cursor(CursorStyle::PointingHand)
                                                        .bg(if coord_picker_open {
                                                            p.accent_bg
                                                        } else {
                                                            p.bg_sidebar
                                                        })
                                                        .border_1()
                                                        .border_color(if coord_picker_open {
                                                            p.accent
                                                        } else {
                                                            p.border
                                                        })
                                                        .hover(move |s| s.bg(p.bg_hover))
                                                        .on_mouse_down(
                                                            MouseButton::Left,
                                                            cx.listener(|app, _, _, cx| {
                                                                if let Some(
                                                                    ModalState::NewSession {
                                                                        editing_role_picker,
                                                                        ..
                                                                    },
                                                                ) = &mut app.modal
                                                                {
                                                                    *editing_role_picker =
                                                                        if *editing_role_picker
                                                                            == Some(0)
                                                                        {
                                                                            None
                                                                        } else {
                                                                            Some(0)
                                                                        };
                                                                }
                                                                cx.notify();
                                                            }),
                                                        )
                                                        .child(agent_brand_icon(
                                                            &cur_driver,
                                                            12.5,
                                                            p.text_secondary,
                                                        ))
                                                        .child(
                                                            div()
                                                                .text_size(crate::theme::ui_px(10.5))
                                                                .font_weight(FontWeight::MEDIUM)
                                                                .text_color(p.text_primary)
                                                                .child(cur_driver.clone()),
                                                        )
                                                        .child(
                                                            div()
                                                                .text_size(crate::theme::ui_px(10.0))
                                                                .text_color(p.text_muted)
                                                                .child("·"),
                                                        )
                                                        .child(
                                                            div()
                                                                .max_w(px(170.0))
                                                                .truncate()
                                                                .font_family(SharedString::from(
                                                                    "Menlo",
                                                                ))
                                                                .text_size(crate::theme::ui_px(10.0))
                                                                .text_color(if cur_model.is_empty() {
                                                                    p.text_muted
                                                                } else {
                                                                    p.accent
                                                                })
                                                                .child(coord_model_label),
                                                        )
                                                        .child(ui_icon(
                                                            UiIcon::ChevronDown,
                                                            11.0,
                                                            p.text_muted,
                                                        )),
                                                ),
                                        ),
                                )
                                .when(coord_picker_open, |el| {
                                    el.child(render_inline_picker(0, &cur_driver, &model_in, cx))
                                }),
                        );

                    // Member rows (preset fixed-role rows OR editable custom team rows)
                    for (ri, rr) in cur_role_rows.iter().enumerate() {
                        let slot = ri + 1;
                        let picker_open = cur_picker_slot == Some(slot);
                        let r_model = rr.model_input.read(cx).text().trim().to_string();
                        let r_model_label = if r_model.is_empty() {
                            "默认模型".to_string()
                        } else {
                            r_model.clone()
                        };
                        let role_cn = match rr.role.as_str() {
                            "verifier" => "评审",
                            "monitor" => "巡检",
                            _ => "开发",
                        };

                        let left_identity = if is_custom_team {
                            div()
                                .flex()
                                .items_center()
                                .gap_1p5()
                                .flex_1()
                                .min_w_0()
                                .child(
                                    div()
                                        .w(px(116.0))
                                        .flex_shrink_0()
                                        .child(rr.name_input.clone()),
                                )
                                .child(
                                    div().flex().items_center().gap_0p5().flex_shrink_0().children(
                                        [
                                            ("worker", "开发"),
                                            ("verifier", "评审"),
                                            ("monitor", "巡检"),
                                        ]
                                        .into_iter()
                                        .enumerate()
                                        .map(|(di, (rval, rlbl))| {
                                            let act = rr.role == rval;
                                            let rv = rval.to_string();
                                            div()
                                                .id(("ns-cr-role", ri * 8 + di))
                                                .px_1p5()
                                                .py(px(2.5))
                                                .rounded(px(4.0))
                                                .cursor(CursorStyle::PointingHand)
                                                .bg(if act {
                                                    p.accent_bg
                                                } else {
                                                    p.bg_sidebar
                                                })
                                                .border_1()
                                                .border_color(if act {
                                                    p.accent
                                                } else {
                                                    p.border
                                                })
                                                .text_size(crate::theme::ui_px(9.5))
                                                .text_color(if act {
                                                    p.accent
                                                } else {
                                                    p.text_muted
                                                })
                                                .on_mouse_down(
                                                    MouseButton::Left,
                                                    cx.listener(move |app, _, _, cx| {
                                                        if let Some(ModalState::NewSession {
                                                            role_rows,
                                                            ..
                                                        }) = &mut app.modal
                                                        {
                                                            if let Some(row) = role_rows.get_mut(ri)
                                                            {
                                                                row.role = rv.clone();
                                                                row.workspace = if rv == "monitor" {
                                                                    "readonly".to_string()
                                                                } else {
                                                                    "inherit".to_string()
                                                                };
                                                            }
                                                        }
                                                        cx.notify();
                                                    }),
                                                )
                                                .child(rlbl)
                                        }),
                                    ),
                                )
                        } else {
                            div()
                                .flex()
                                .items_center()
                                .gap_1p5()
                                .min_w_0()
                                .child(
                                    div()
                                        .font_family(SharedString::from("Menlo"))
                                        .text_size(crate::theme::ui_px(11.0))
                                        .font_weight(FontWeight::MEDIUM)
                                        .text_color(p.text_primary)
                                        .truncate()
                                        .child(format!("@{}", rr.fixed_name)),
                                )
                                .child(
                                    div()
                                        .px_1p5()
                                        .py(px(1.0))
                                        .rounded(px(4.0))
                                        .bg(p.bg_sidebar)
                                        .border_1()
                                        .border_color(p.border)
                                        .text_size(crate::theme::ui_px(9.5))
                                        .text_color(p.text_secondary)
                                        .child(role_cn),
                                )
                        };

                        roster_box = roster_box.child(
                            div()
                                .flex()
                                .flex_col()
                                .px_2()
                                .py_1()
                                .rounded(px(5.0))
                                .bg(p.bg_elevated)
                                .border_1()
                                .border_color(if picker_open { p.accent } else { p.border })
                                .child(
                                    div()
                                        .flex()
                                        .items_center()
                                        .justify_between()
                                        .gap_2()
                                        .child(left_identity)
                                        .child(
                                            div()
                                                .flex()
                                                .items_center()
                                                .gap_1()
                                                .flex_shrink_0()
                                                .child(
                                                    div()
                                                        .id(("ns-role-picker-btn", slot))
                                                        .flex()
                                                        .items_center()
                                                        .gap_1p5()
                                                        .px_2()
                                                        .py(px(3.0))
                                                        .rounded(px(5.0))
                                                        .cursor(CursorStyle::PointingHand)
                                                        .bg(if picker_open {
                                                            p.accent_bg
                                                        } else {
                                                            p.bg_sidebar
                                                        })
                                                        .border_1()
                                                        .border_color(if picker_open {
                                                            p.accent
                                                        } else {
                                                            p.border
                                                        })
                                                        .hover(move |s| s.bg(p.bg_hover))
                                                        .on_mouse_down(
                                                            MouseButton::Left,
                                                            cx.listener(move |app, _, _, cx| {
                                                                if let Some(
                                                                    ModalState::NewSession {
                                                                        editing_role_picker,
                                                                        ..
                                                                    },
                                                                ) = &mut app.modal
                                                                {
                                                                    *editing_role_picker =
                                                                        if *editing_role_picker
                                                                            == Some(slot)
                                                                        {
                                                                            None
                                                                        } else {
                                                                            Some(slot)
                                                                        };
                                                                }
                                                                cx.notify();
                                                            }),
                                                        )
                                                        .child(agent_brand_icon(
                                                            &rr.driver,
                                                            12.5,
                                                            p.text_secondary,
                                                        ))
                                                        .child(
                                                            div()
                                                                .text_size(crate::theme::ui_px(10.5))
                                                                .font_weight(FontWeight::MEDIUM)
                                                                .text_color(p.text_primary)
                                                                .child(rr.driver.clone()),
                                                        )
                                                        .child(
                                                            div()
                                                                .text_size(crate::theme::ui_px(10.0))
                                                                .text_color(p.text_muted)
                                                                .child("·"),
                                                        )
                                                        .child(
                                                            div()
                                                                .max_w(px(150.0))
                                                                .truncate()
                                                                .font_family(SharedString::from(
                                                                    "Menlo",
                                                                ))
                                                                .text_size(crate::theme::ui_px(10.0))
                                                                .text_color(if r_model.is_empty() {
                                                                    p.text_muted
                                                                } else {
                                                                    p.accent
                                                                })
                                                                .child(r_model_label),
                                                        )
                                                        .child(ui_icon(
                                                            UiIcon::ChevronDown,
                                                            11.0,
                                                            p.text_muted,
                                                        )),
                                                )
                                                .when(is_custom_team, |el| {
                                                    el.child(
                                                        div()
                                                            .id(("ns-cr-del", ri))
                                                            .w(px(20.0))
                                                            .h(px(20.0))
                                                            .flex()
                                                            .items_center()
                                                            .justify_center()
                                                            .rounded(px(4.0))
                                                            .cursor(CursorStyle::PointingHand)
                                                            .text_color(p.text_muted)
                                                            .hover(move |s| {
                                                                s.bg(p.danger_bg)
                                                                    .text_color(p.danger)
                                                            })
                                                            .on_mouse_down(
                                                                MouseButton::Left,
                                                                cx.listener(move |app, _, _, cx| {
                                                                    if let Some(
                                                                        ModalState::NewSession {
                                                                            role_rows,
                                                                            editing_role_picker,
                                                                            ..
                                                                        },
                                                                    ) = &mut app.modal
                                                                    {
                                                                        if ri < role_rows.len() {
                                                                            role_rows.remove(ri);
                                                                        }
                                                                        *editing_role_picker = None;
                                                                    }
                                                                    cx.notify();
                                                                }),
                                                            )
                                                            .child("×"),
                                                    )
                                                }),
                                        ),
                                )
                                .when(picker_open, |el| {
                                    el.child(render_inline_picker(
                                        slot,
                                        &rr.driver,
                                        &rr.model_input,
                                        cx,
                                    ))
                                }),
                        );
                    }

                    let team_header = div()
                        .flex()
                        .items_center()
                        .justify_between()
                        .gap_2()
                        .flex_shrink_0()
                        .child(field_label_with_help(
                            "ns-help-tmpl",
                            "团队设置",
                            "团队设置说明",
                            "· 仅协调官：仅初始化 @coord，后续随时动态孵化角色\n· 预设方案：角色职责固定，点击每行右侧可自由切换智能体 CLI 与模型\n· 自定义团队：支持添加多个自定义角色、职责与模型配置",
                            p,
                        ))
                        .when(is_custom_team, |el| {
                            el.child(
                                div()
                                    .id("ns-add-custom-role")
                                    .flex()
                                    .items_center()
                                    .gap_1()
                                    .px_2()
                                    .py(px(2.5))
                                    .rounded(px(5.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .bg(p.accent_bg)
                                    .border_1()
                                    .border_color(p.accent)
                                    .text_size(crate::theme::ui_px(10.5))
                                    .font_weight(FontWeight::MEDIUM)
                                    .text_color(p.accent)
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| {
                                            let next_idx = match &app.modal {
                                                Some(ModalState::NewSession {
                                                    role_rows, ..
                                                }) => role_rows.len() + 1,
                                                _ => 1,
                                            };
                                            let default_name = if next_idx == 1 {
                                                "coder".to_string()
                                            } else {
                                                format!("worker-{next_idx}")
                                            };
                                            let pref = app.preferred_installed_driver();
                                            let new_row = app.build_new_session_role_row(
                                                &default_name,
                                                "worker",
                                                "inherit",
                                                &pref,
                                                "",
                                                cx,
                                            );
                                            if let Some(ModalState::NewSession {
                                                role_rows,
                                                editing_role_picker,
                                                ..
                                            }) = &mut app.modal
                                            {
                                                role_rows.push(new_row);
                                                *editing_role_picker = None;
                                            }
                                            cx.notify();
                                        }),
                                    )
                                    .child("+ 添加角色"),
                            )
                        });

                    body = body
                        .child(field_label_with_help(
                            "ns-help-gov",
                            "协作治理机制",
                            "协作治理机制对照",
                            "· 协同分治 (cooperative)：默认推荐，并行分治无强制交锁对抗\n· 红蓝对抗 (adversarial)：@coord 只读裁判 + 强制交审交锁 + @verifier 门控\n· 自由研讨 (open)：零写锁与洁净树门控，适合调研与方案脑暴",
                            p,
                        ))
                        .child(gov_row)
                        .child(active_selection_hint(active_gov_hint, p))
                        .child(team_header)
                        .child(tmpl_pills)
                        .child(active_selection_hint(team_active_hint, p))
                        .child(roster_box);
                }

                body = body
                    .child(field_label("项目目录", p))
                    .child(
                        div()
                            .w_full()
                            .min_w_0()
                            .overflow_hidden()
                            .flex()
                            .items_center()
                            .gap_1p5()
                            .h(crate::theme::ui_input_h())
                            .min_h(crate::theme::ui_input_h())
                            .flex_shrink_0()
                            .px_2p5()
                            .rounded(px(6.0))
                            .bg(p.bg_sidebar)
                            .border_1()
                            .border_color(p.border)
                            .child(ui_icon(UiIcon::Folder, 13.0, p.text_muted))
                            .child(
                                div()
                                    .flex_1()
                                    .min_w_0()
                                    .font_family(SharedString::from("Menlo"))
                                    .text_size(crate::theme::ui_px(11.5))
                                    .text_color(p.text_secondary)
                                    .truncate()
                                    .child(root.clone()),
                            ),
                    )
                    .child(field_label("会话名称", p))
                    .child(name_in.clone());

                // Standalone Agent + Model pickers are ONLY shown in Solo mode;
                // in non-Solo modes @coord is already configured in Row 1 of「团队设置」above!
                if is_solo {
                    body = body
                        .child(field_label("智能体", p))
                        .child(
                            div()
                                .flex()
                                .flex_wrap()
                                .flex_shrink_0()
                                .gap_1p5()
                                .children(discovered.iter().enumerate().map(|(i, cli)| {
                                    let act = cur_driver == cli.name;
                                    let d_str = cli.name.to_string();
                                    let installed = cli.installed;
                                    div()
                                        .id(("ns-drv", i))
                                        .flex()
                                        .items_center()
                                        .gap_1()
                                        .px_2p5()
                                        .py_1()
                                        .rounded(px(5.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .bg(if act { p.accent_bg } else { p.bg_sidebar })
                                        .border_1()
                                        .border_color(if act { p.accent } else { p.border })
                                        .text_color(if act {
                                            p.accent
                                        } else if installed {
                                            p.text_primary
                                        } else {
                                            p.text_muted
                                        })
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, _, cx| {
                                                if let Some(ModalState::NewSession {
                                                    driver, ..
                                                }) = &mut app.modal
                                                {
                                                    *driver = d_str.clone();
                                                }
                                                cx.notify();
                                            }),
                                        )
                                        .child(agent_brand_icon(
                                            cli.name,
                                            13.0,
                                            if act { p.accent } else { p.text_secondary },
                                        ))
                                        .child(cli.name)
                                        .when(installed, |this| {
                                            this.child(
                                                div()
                                                    .text_size(crate::theme::ui_px(10.0))
                                                    .text_color(p.success)
                                                    .child("✓"),
                                            )
                                        })
                                })),
                        )
                        .child(field_label("模型", p))
                        .child(
                            div().flex().flex_wrap().flex_shrink_0().gap_1().children(
                                presets.into_iter().enumerate().map(|(i, (val, label))| {
                                    let is_sel = cur_model == val;
                                    let val_set = val.clone();
                                    let minp = model_in.clone();
                                    div()
                                        .id(("ns-mp", i))
                                        .px_2()
                                        .py(px(2.5))
                                        .rounded(px(5.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .bg(if is_sel { p.accent_bg } else { p.bg_sidebar })
                                        .border_1()
                                        .border_color(if is_sel { p.accent } else { p.border })
                                        .text_size(crate::theme::ui_px(10.5))
                                        .text_color(if is_sel {
                                            p.accent
                                        } else {
                                            p.text_secondary
                                        })
                                        .hover(move |s| s.bg(p.bg_hover))
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |_, _, _, cx| {
                                                minp.update(cx, |f, cx| {
                                                    f.set_text(val_set.clone(), cx);
                                                });
                                                cx.notify();
                                            }),
                                        )
                                        .child(label)
                                }),
                            ),
                        )
                        .child(model_in.clone());
                }

                // Multi-repo child folder / Git repo selector & optional batch branch/worktree isolation
                if !sub_list.is_empty() {
                    let mut sub_box = div()
                        .flex()
                        .flex_col()
                        .flex_shrink_0()
                        .gap_1p5()
                        .p_2()
                        .rounded(px(7.0))
                        .bg(p.bg_sidebar)
                        .border_1()
                        .border_color(p.border)
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .justify_between()
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(11.5))
                                        .font_weight(FontWeight::SEMIBOLD)
                                        .text_color(p.text_primary)
                                        .child(format!(
                                            "关联子仓库与目录 · 已选 {}/{}",
                                            selected_sub_count,
                                            sub_list.len()
                                        )),
                                )
                                .child(
                                    div()
                                        .flex()
                                        .items_center()
                                        .gap_1p5()
                                        .text_size(crate::theme::ui_px(10.5))
                                        .child(
                                            div()
                                                .id("ns-sub-all")
                                                .text_color(p.accent)
                                                .cursor(CursorStyle::PointingHand)
                                                .on_mouse_down(
                                                    MouseButton::Left,
                                                    cx.listener(|app, _, _, cx| {
                                                        if let Some(ModalState::NewSession {
                                                            sub_repos,
                                                            ..
                                                        }) = &mut app.modal
                                                        {
                                                            for item in sub_repos.iter_mut() {
                                                                item.selected = true;
                                                            }
                                                        }
                                                        cx.notify();
                                                    }),
                                                )
                                                .child("全选"),
                                        )
                                        .child(
                                            div()
                                                .id("ns-sub-git-only")
                                                .text_color(p.text_secondary)
                                                .cursor(CursorStyle::PointingHand)
                                                .on_mouse_down(
                                                    MouseButton::Left,
                                                    cx.listener(|app, _, _, cx| {
                                                        if let Some(ModalState::NewSession {
                                                            sub_repos,
                                                            ..
                                                        }) = &mut app.modal
                                                        {
                                                            for item in sub_repos.iter_mut() {
                                                                item.selected = item.spec.is_git;
                                                            }
                                                        }
                                                        cx.notify();
                                                    }),
                                                )
                                                .child("仅 Git 仓"),
                                        )
                                        .child(
                                            div()
                                                .id("ns-sub-none")
                                                .text_color(p.text_muted)
                                                .cursor(CursorStyle::PointingHand)
                                                .on_mouse_down(
                                                    MouseButton::Left,
                                                    cx.listener(|app, _, _, cx| {
                                                        if let Some(ModalState::NewSession {
                                                            sub_repos,
                                                            ..
                                                        }) = &mut app.modal
                                                        {
                                                            for item in sub_repos.iter_mut() {
                                                                item.selected = false;
                                                                item.isolate_write = false;
                                                            }
                                                        }
                                                        cx.notify();
                                                    }),
                                                )
                                                .child("清空"),
                                        ),
                                ),
                        );

                    let mut rows_col = div()
                        .id("ns-sub-list")
                        .flex()
                        .flex_col()
                        .gap_1();

                    for (si, item) in sub_list.iter().enumerate() {
                        let is_sel = item.selected;
                        let is_git = item.spec.is_git;
                        let is_iso = item.isolate_write;
                        let branch_txt = if is_git {
                            format!("⎇ {}", item.spec.base_branch)
                        } else {
                            "目录".to_string()
                        };
                        rows_col = rows_col.child(
                            div()
                                .flex()
                                .items_center()
                                .justify_between()
                                .gap_1p5()
                                .px_2()
                                .py_1()
                                .rounded(px(5.0))
                                .bg(if is_sel { p.bg_canvas } else { gpui::transparent_black() })
                                .border_1()
                                .border_color(if is_sel { p.border_strong } else { p.border })
                                .child(
                                    div()
                                        .id(("ns-sub-row", si))
                                        .flex()
                                        .items_center()
                                        .gap_1p5()
                                        .flex_1()
                                        .min_w_0()
                                        .cursor(CursorStyle::PointingHand)
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, _, cx| {
                                                if let Some(ModalState::NewSession {
                                                    sub_repos,
                                                    ..
                                                }) = &mut app.modal
                                                {
                                                    if let Some(target) = sub_repos.get_mut(si) {
                                                        target.selected = !target.selected;
                                                        if !target.selected {
                                                            target.isolate_write = false;
                                                        }
                                                    }
                                                }
                                                cx.notify();
                                            }),
                                        )
                                        .child(
                                            div()
                                                .w(px(14.0))
                                                .h(px(14.0))
                                                .flex()
                                                .items_center()
                                                .justify_center()
                                                .rounded(px(3.0))
                                                .border_1()
                                                .border_color(if is_sel {
                                                    p.accent
                                                } else {
                                                    p.border_strong
                                                })
                                                .bg(if is_sel { p.accent } else { p.bg_sidebar })
                                                .when(is_sel, |this| {
                                                    this.child(ui_icon(
                                                        UiIcon::Check,
                                                        10.0,
                                                        p.bg_canvas,
                                                    ))
                                                }),
                                        )
                                        .child(
                                            div()
                                                .text_size(crate::theme::ui_px(11.5))
                                                .text_color(if is_sel {
                                                    p.text_primary
                                                } else {
                                                    p.text_muted
                                                })
                                                .truncate()
                                                .child(item.spec.name.clone()),
                                        )
                                        .child(
                                            div()
                                                .px_1()
                                                .rounded(px(3.0))
                                                .max_w(px(140.0))
                                                .truncate()
                                                .bg(p.bg_elevated)
                                                .text_size(crate::theme::ui_px(9.5))
                                                .text_color(if is_git {
                                                    p.accent
                                                } else {
                                                    p.text_muted
                                                })
                                                .flex_shrink_0()
                                                .child(branch_txt),
                                        ),
                                )
                                .when(cur_iso_enabled && is_sel && is_git, |this| {
                                    this.child(
                                        div()
                                            .id(("ns-sub-iso", si))
                                            .px_1p5()
                                            .py(px(2.0))
                                            .rounded(px(4.0))
                                            .cursor(CursorStyle::PointingHand)
                                            .bg(if is_iso { p.accent_bg } else { p.bg_elevated })
                                            .border_1()
                                            .border_color(if is_iso { p.accent } else { p.border })
                                            .text_size(crate::theme::ui_px(10.0))
                                            .text_color(if is_iso {
                                                p.accent
                                            } else {
                                                p.text_muted
                                            })
                                            .on_mouse_down(
                                                MouseButton::Left,
                                                cx.listener(move |app, _, _, cx| {
                                                    if let Some(ModalState::NewSession {
                                                        sub_repos,
                                                        ..
                                                    }) = &mut app.modal
                                                    {
                                                        if let Some(t) = sub_repos.get_mut(si) {
                                                            t.isolate_write = !t.isolate_write;
                                                        }
                                                    }
                                                    cx.notify();
                                                }),
                                            )
                                            .child(if is_iso { "隔离改码" } else { "只读参考" }),
                                    )
                                }),
                        );
                    }
                    sub_box = sub_box.child(rows_col);

                    if has_selected_git_sub {
                        sub_box = sub_box.child(
                            div()
                                .id("ns-toggle-iso")
                                .pt_1()
                                .border_t_1()
                                .border_color(p.border)
                                .flex()
                                .items_center()
                                .gap_1p5()
                                .cursor(CursorStyle::PointingHand)
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|app, _, _, cx| {
                                        if let Some(ModalState::NewSession {
                                            enable_isolation,
                                            sub_repos,
                                            ..
                                        }) = &mut app.modal
                                        {
                                            *enable_isolation = !*enable_isolation;
                                            if *enable_isolation
                                                && !sub_repos.iter().any(|s| s.isolate_write)
                                            {
                                                for item in sub_repos.iter_mut() {
                                                    if item.selected && item.spec.is_git {
                                                        item.isolate_write = true;
                                                    }
                                                }
                                            }
                                        }
                                        cx.notify();
                                    }),
                                )
                                .child(
                                    div()
                                        .w(px(14.0))
                                        .h(px(14.0))
                                        .flex_shrink_0()
                                        .flex()
                                        .items_center()
                                        .justify_center()
                                        .rounded(px(3.0))
                                        .border_1()
                                        .border_color(if cur_iso_enabled {
                                            p.accent
                                        } else {
                                            p.border_strong
                                        })
                                        .bg(if cur_iso_enabled {
                                            p.accent
                                        } else {
                                            p.bg_canvas
                                        })
                                        .when(cur_iso_enabled, |this| {
                                            this.child(ui_icon(UiIcon::Check, 10.0, p.bg_canvas))
                                        }),
                                )
                                .child(
                                    div()
                                        .flex_1()
                                        .min_w_0()
                                        .text_size(crate::theme::ui_px(11.0))
                                        .text_color(p.text_primary)
                                        .child("大版本隔离开发：对勾选子仓库批量切分支或建联动 Worktree"),
                                ),
                        );

                        if cur_iso_enabled {
                            let is_branch = cur_iso_kind == "branch";
                            sub_box = sub_box
                                .child(
                                    div()
                                        .flex()
                                        .items_center()
                                        .gap_1p5()
                                        .child(
                                            div()
                                                .id("ns-iso-branch")
                                                .px_2()
                                                .py(px(3.0))
                                                .rounded(px(5.0))
                                                .cursor(CursorStyle::PointingHand)
                                                .bg(if is_branch {
                                                    p.accent_bg
                                                } else {
                                                    p.bg_canvas
                                                })
                                                .border_1()
                                                .border_color(if is_branch {
                                                    p.accent
                                                } else {
                                                    p.border
                                                })
                                                .text_size(crate::theme::ui_px(10.5))
                                                .text_color(if is_branch {
                                                    p.accent
                                                } else {
                                                    p.text_secondary
                                                })
                                                .on_mouse_down(
                                                    MouseButton::Left,
                                                    cx.listener(|app, _, _, cx| {
                                                        if let Some(ModalState::NewSession {
                                                            isolation_kind,
                                                            ..
                                                        }) = &mut app.modal
                                                        {
                                                            *isolation_kind = "branch".to_string();
                                                        }
                                                        cx.notify();
                                                    }),
                                                )
                                                .child("批量切同名分支"),
                                        )
                                        .child(
                                            div()
                                                .id("ns-iso-wt")
                                                .px_2()
                                                .py(px(3.0))
                                                .rounded(px(5.0))
                                                .cursor(CursorStyle::PointingHand)
                                                .bg(if !is_branch {
                                                    p.accent_bg
                                                } else {
                                                    p.bg_canvas
                                                })
                                                .border_1()
                                                .border_color(if !is_branch {
                                                    p.accent
                                                } else {
                                                    p.border
                                                })
                                                .text_size(crate::theme::ui_px(10.5))
                                                .text_color(if !is_branch {
                                                    p.accent
                                                } else {
                                                    p.text_secondary
                                                })
                                                .on_mouse_down(
                                                    MouseButton::Left,
                                                    cx.listener(|app, _, _, cx| {
                                                        if let Some(ModalState::NewSession {
                                                            isolation_kind,
                                                            ..
                                                        }) = &mut app.modal
                                                        {
                                                            *isolation_kind =
                                                                "worktree".to_string();
                                                        }
                                                        cx.notify();
                                                    }),
                                                )
                                                .child("批量建联动 Worktree"),
                                        ),
                                )
                                .child(branch_in.clone());
                        }
                    }

                    body = body.child(sub_box);
                }

                modal_shell(
                    "新建会话",
                    ns_modal_w,
                    p,
                    cx,
                    body,
                    div()
                        .id("ns-submit")
                        .px_3()
                        .py_1p5()
                        .rounded(px(6.0))
                        .bg(p.accent)
                        .text_color(p.bg_canvas)
                        .font_weight(FontWeight::SEMIBOLD)
                        .cursor(CursorStyle::PointingHand)
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                let name = name_in.read(cx).text().trim().to_string();
                                let model = model_in.read(cx).text().trim().to_string();
                                let target_branch = branch_in.read(cx).text().trim().to_string();
                                let (
                                    drv,
                                    sess_mode,
                                    chosen_gov,
                                    chosen_tmpl,
                                    chosen_subs,
                                    has_roster,
                                    roster_rows,
                                    is_custom,
                                ) = match &app.modal {
                                    Some(ModalState::NewSession {
                                        driver,
                                        mode,
                                        governance,
                                        template_id,
                                        custom_team,
                                        role_rows,
                                        sub_repos,
                                        enable_isolation,
                                        isolation_kind,
                                        ..
                                    }) => {
                                        let subs: Vec<SubRepoSpec> = sub_repos
                                            .iter()
                                            .filter(|s| s.selected)
                                            .map(|s| {
                                                let mut sp = s.spec.clone();
                                                if *enable_isolation
                                                    && s.isolate_write
                                                    && sp.is_git
                                                {
                                                    sp.isolation_mode = isolation_kind.clone();
                                                    sp.target_branch = target_branch.clone();
                                                } else {
                                                    sp.isolation_mode = "none".to_string();
                                                    sp.target_branch.clear();
                                                }
                                                sp
                                            })
                                            .collect();
                                        let (gov, tmpl, use_roster) = if mode == "solo" {
                                            ("autonomous".to_string(), String::new(), false)
                                        } else if *custom_team {
                                            (governance.clone(), String::new(), true)
                                        } else {
                                            (governance.clone(), template_id.clone(), true)
                                        };
                                        (
                                            driver.clone(),
                                            mode.clone(),
                                            gov,
                                            tmpl,
                                            subs,
                                            use_roster,
                                            role_rows.clone(),
                                            *custom_team,
                                        )
                                    }
                                    _ => (
                                        "agy".to_string(),
                                        "solo".to_string(),
                                        "autonomous".to_string(),
                                        String::new(),
                                        Vec::new(),
                                        false,
                                        Vec::new(),
                                        false,
                                    ),
                                };
                                let mut roster_members: Vec<TemplateRoleDto> = Vec::new();
                                if has_roster {
                                    let mut seen: HashSet<String> = HashSet::new();
                                    seen.insert("coord".to_string());
                                    seen.insert("human".to_string());
                                    seen.insert("system".to_string());
                                    for rr in &roster_rows {
                                        let raw_n = if is_custom {
                                            rr.name_input.read(cx).text().trim().to_string()
                                        } else {
                                            rr.fixed_name.clone()
                                        };
                                        let clean_n = raw_n.trim_start_matches('@').trim().to_string();
                                        if clean_n.is_empty()
                                            || !clean_n.chars().all(|c| {
                                                c.is_ascii_alphanumeric()
                                                    || matches!(c, '-' | '_' | '.')
                                            })
                                        {
                                            app.set_toast(
                                                "自定义角色名称仅支持字母、数字、-、_、. 且不能为空",
                                                true,
                                                cx,
                                            );
                                            return;
                                        }
                                        let lower_n = clean_n.to_ascii_lowercase();
                                        if !seen.insert(lower_n) {
                                            app.set_toast(
                                                format!("角色名 @{clean_n} 重复或为保留名称"),
                                                true,
                                                cx,
                                            );
                                            return;
                                        }
                                        let r_model =
                                            rr.model_input.read(cx).text().trim().to_string();
                                        roster_members.push(TemplateRoleDto {
                                            name: clean_n,
                                            role: rr.role.clone(),
                                            driver: rr.driver.clone(),
                                            model: r_model,
                                            workspace: rr.workspace.clone(),
                                            ..Default::default()
                                        });
                                    }
                                }
                                match app.daemon.create_session_with_roster(
                                    &name,
                                    &root,
                                    &drv,
                                    &model,
                                    &sess_mode,
                                    &chosen_gov,
                                    &chosen_tmpl,
                                    &roster_members,
                                    has_roster,
                                    &chosen_subs,
                                ) {
                                    Ok(res) => {
                                        app.close_modal(cx);
                                        if let Ok(list) = app.daemon.list_sessions() {
                                            app.sessions = list;
                                        }
                                        let sid = res.session.id.clone();
                                        let first_m = res
                                            .members
                                            .first()
                                            .map(|m| m.name.clone())
                                            .unwrap_or_else(|| drv.clone());
                                        app.select_session(sid.clone(), cx);
                                        if sess_mode == "solo" {
                                            app.pending_auto_launch = Some((sid.clone(), first_m));
                                        }
                                        app.set_toast(
                                            format!("已创建会话 {}", res.session.name),
                                            false,
                                            cx,
                                        );
                                    }
                                    Err(err) => app.set_toast(format!("创建失败: {err}"), true, cx),
                                }
                            }),
                        )
                        .child("创建会话"),
                )
                .into_any_element()
            }

            Some(ModalState::AddWorker {
                name_input,
                role,
                driver,
                model_input,
                workspace_mode,
                ext_path_input,
                scope_path_input,
                lifecycle,
                primary_repo,
                remote_peer,
                peers,
                sub_repos,
            }) => {
                let name_in = name_input.clone();
                let model_in = model_input.clone();
                let ext_in = ext_path_input.clone();
                let scope_in = scope_path_input.clone();
                ensure_notify_on_field_change(&model_in, cx);
                ensure_notify_on_field_change(&ext_in, cx);
                ensure_notify_on_field_change(&scope_in, cx);
                let cur_role = role.clone();
                let cur_drv = driver.clone();
                let cur_ws = workspace_mode.clone();
                let cur_lifecycle = lifecycle.clone();
                let cur_primary_repo = primary_repo.clone();
                let cur_remote_peer = remote_peer.clone();
                let peer_list = peers.clone();
                let sub_repo_list = sub_repos.clone();
                let cur_model = model_in.read(cx).text().trim().to_string();
                let discovered = first_class_agent_clis(discover_installed_agent_clis());
                let presets = model_presets_for_driver(&cur_drv);
                let is_external = cur_ws == "external";
                let is_scoped_dir = cur_ws == "scoped_dir";
                let ext_raw = ext_in.read(cx).text().to_string();
                let fallback_dir = self.current_work_dir();
                let dir_candidates = if is_external {
                    complete_directory_paths(&ext_raw, &fallback_dir, 6)
                } else {
                    Vec::new()
                };
                let first_cand_for_tab = dir_candidates.first().cloned();
                let ext_in_for_tab = ext_in.clone();

                let body = div()
                    .id("aw-body-scroll")
                    .flex()
                    .flex_col()
                    .gap_2()
                    .p_3()
                    .max_h(px(modal_body_max_h))
                    .overflow_y_scroll()
                    .child(field_label("角色名称", p))
                    .child(name_in.clone())
                    .child(field_label("角色职责 (Role)", p))
                    .child(
                        div().flex().flex_wrap().gap_1p5().children(
                            ["worker", "verifier", "monitor"]
                                .into_iter()
                                .enumerate()
                                .map(|(i, r)| {
                                    let act = cur_role == r;
                                    let r_s = r.to_string();
                                    div()
                                        .id(("aw-role", i))
                                        .px_2p5()
                                        .py_1()
                                        .rounded(px(5.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .bg(if act { p.accent_bg } else { p.bg_sidebar })
                                        .border_1()
                                        .border_color(if act { p.accent } else { p.border })
                                        .text_color(if act { p.accent } else { p.text_primary })
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, _, cx| {
                                                if let Some(ModalState::AddWorker { role, .. }) =
                                                    &mut app.modal
                                                {
                                                    *role = r_s.clone();
                                                }
                                                cx.notify();
                                            }),
                                        )
                                        .child(r)
                                }),
                        ),
                    )
                    .child(field_label("驱动 (Driver · 自动探测本机已安装 CLI)", p))
                    .child(
                        div().flex().flex_wrap().gap_1p5().children(
                            discovered.iter().enumerate().map(|(i, cli)| {
                                let act = cur_drv == cli.name;
                                let d_s = cli.name.to_string();
                                let installed = cli.installed;
                                div()
                                    .id(("aw-drv", i))
                                    .flex()
                                    .items_center()
                                    .gap_1()
                                    .px_2p5()
                                    .py_1()
                                    .rounded(px(5.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .bg(if act { p.accent_bg } else { p.bg_sidebar })
                                    .border_1()
                                    .border_color(if act { p.accent } else { p.border })
                                    .text_color(if act {
                                        p.accent
                                    } else if installed {
                                        p.text_primary
                                    } else {
                                        p.text_muted
                                    })
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            if let Some(ModalState::AddWorker { driver, .. }) =
                                                &mut app.modal
                                            {
                                                *driver = d_s.clone();
                                            }
                                            cx.notify();
                                        }),
                                    )
                                    .child(agent_brand_icon(
                                        cli.name,
                                        13.0,
                                        if act { p.accent } else { p.text_secondary },
                                    ))
                                    .child(cli.name)
                                    .when(installed, |this| {
                                        this.child(
                                            div()
                                                .text_size(crate::theme::ui_px(10.0))
                                                .text_color(p.success)
                                                .child("✓"),
                                        )
                                    })
                            }),
                        ),
                    )
                    .child(field_label("工作区模式 (支持非 Git 子目录隔离与按需 Worktree)", p))
                    .child(
                        div().flex().flex_wrap().gap_1p5().children(
                            [
                                ("inherit", "inherit 原地"),
                                ("scoped_dir", "scoped_dir 子目录隔离"),
                                ("readonly", "readonly 只读"),
                                ("external", "external 已有目录"),
                                ("worktree", "worktree 独立分支"),
                            ]
                            .into_iter()
                            .enumerate()
                            .map(|(i, (ws, ws_label))| {
                                let act = cur_ws == ws;
                                let ws_s = ws.to_string();
                                div()
                                    .id(("aw-ws", i))
                                    .px_2()
                                    .py_1()
                                    .rounded(px(5.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .bg(if act { p.accent_bg } else { p.bg_sidebar })
                                    .border_1()
                                    .border_color(if act { p.accent } else { p.border })
                                    .text_color(if act { p.accent } else { p.text_primary })
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            if let Some(ModalState::AddWorker {
                                                workspace_mode,
                                                ..
                                            }) = &mut app.modal
                                            {
                                                *workspace_mode = ws_s.clone();
                                            }
                                            cx.notify();
                                        }),
                                    )
                                    .child(ws_label)
                            }),
                        ),
                    )
                    .when(is_scoped_dir, |this| {
                        this.child(field_label(
                            "隔离相对子目录（相对项目根，非 Git 项目同样可用，如 services/api 或 chapter-1）",
                            p,
                        ))
                        .child(scope_in.clone())
                    })
                    .child(field_label("生命周期 (Lifecycle)", p))
                    .child(
                        div().flex().flex_wrap().gap_1p5().children(
                            [
                                ("persistent", "常驻待命 (persistent)"),
                                ("ephemeral", "即用即毁 (ephemeral ⚡)"),
                            ]
                            .into_iter()
                            .enumerate()
                            .map(|(i, (lc, lc_label))| {
                                let act = cur_lifecycle == lc;
                                let lc_s = lc.to_string();
                                div()
                                    .id(("aw-lc", i))
                                    .px_2()
                                    .py_1()
                                    .rounded(px(5.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .bg(if act { p.accent_bg } else { p.bg_sidebar })
                                    .border_1()
                                    .border_color(if act { p.accent } else { p.border })
                                    .text_color(if act { p.accent } else { p.text_primary })
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            if let Some(ModalState::AddWorker {
                                                lifecycle, ..
                                            }) = &mut app.modal
                                            {
                                                *lifecycle = lc_s.clone();
                                            }
                                            cx.notify();
                                        }),
                                    )
                                    .child(lc_label)
                            }),
                        ),
                    )
                    .when(is_external, |this| {
                        let mut ext_sec = div()
                            .flex()
                            .flex_col()
                            .gap_1()
                            .on_key_down(cx.listener(
                                move |_, ev: &KeyDownEvent, window, cx| {
                                    if crate::text_input::is_ime_composing_focused(window, cx) {
                                        return;
                                    }
                                    if ev.keystroke.key == "tab" {
                                        if let Some(cand) = &first_cand_for_tab {
                                            ext_in_for_tab.update(cx, |f, cx| {
                                                f.set_text(cand.clone(), cx);
                                            });
                                            cx.notify();
                                            cx.stop_propagation();
                                        }
                                    }
                                },
                            ))
                            .child(field_label(
                                "外部已有目录路径（支持 ~ 展开 · Tab 或点击候选自动补全）",
                                p,
                            ))
                            .child(ext_in.clone());

                        if !dir_candidates.is_empty() {
                            let mut cand_list = div()
                                .id("aw-ext-cand")
                                .flex()
                                .flex_col()
                                .flex_shrink_0()
                                .rounded(px(6.0))
                                .bg(p.bg_sidebar)
                                .border_1()
                                .border_color(p.border)
                                .p_1()
                                .gap_0p5();
                            for (ci, cand) in dir_candidates.into_iter().enumerate() {
                                let cand_apply = cand.clone();
                                let ext_click = ext_in.clone();
                                cand_list = cand_list.child(
                                    div()
                                        .id(("aw-ext-cand", ci))
                                        .flex()
                                        .items_center()
                                        .gap_1p5()
                                        .px_2()
                                        .py(px(3.0))
                                        .rounded(px(4.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .hover(move |s| s.bg(p.bg_hover))
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |_, _, window, cx| {
                                                ext_click.update(cx, |f, cx| {
                                                    f.set_text(cand_apply.clone(), cx);
                                                });
                                                let fh = ext_click.read(cx).focus_handle(cx);
                                                window.focus(&fh, cx);
                                                cx.notify();
                                            }),
                                        )
                                        .child(
                                            div()
                                                .text_size(crate::theme::ui_px(10.0))
                                                .text_color(p.accent)
                                                .child("📁"),
                                        )
                                        .child(
                                            div()
                                                .font_family(SharedString::from("Menlo"))
                                                .text_size(crate::theme::ui_px(10.5))
                                                .text_color(p.text_primary)
                                                .truncate()
                                                .child(cand),
                                        ),
                                );
                            }
                            ext_sec = ext_sec.child(cand_list);
                        }
                        this.child(ext_sec)
                    })
                    .when(!sub_repo_list.is_empty(), |this| {
                        let mut repo_chips = div().flex().flex_wrap().gap_1p5().child(
                            div()
                                .id("aw-repo-main")
                                .px_2()
                                .py_1()
                                .rounded(px(5.0))
                                .cursor(CursorStyle::PointingHand)
                                .bg(if cur_primary_repo.is_empty() {
                                    p.accent_bg
                                } else {
                                    p.bg_sidebar
                                })
                                .border_1()
                                .border_color(if cur_primary_repo.is_empty() {
                                    p.accent
                                } else {
                                    p.border
                                })
                                .text_size(crate::theme::ui_px(11.0))
                                .text_color(if cur_primary_repo.is_empty() {
                                    p.accent
                                } else {
                                    p.text_primary
                                })
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|app, _, _, cx| {
                                        if let Some(ModalState::AddWorker { primary_repo, .. }) =
                                            &mut app.modal
                                        {
                                            primary_repo.clear();
                                        }
                                        cx.notify();
                                    }),
                                )
                                .child("主工作区"),
                        );
                        for (ri, rname) in sub_repo_list.iter().enumerate() {
                            let act = cur_primary_repo == *rname;
                            let r_set = rname.clone();
                            repo_chips = repo_chips.child(
                                div()
                                    .id(("aw-repo", ri))
                                    .px_2()
                                    .py_1()
                                    .rounded(px(5.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .bg(if act { p.accent_bg } else { p.bg_sidebar })
                                    .border_1()
                                    .border_color(if act { p.accent } else { p.border })
                                    .text_size(crate::theme::ui_px(11.0))
                                    .text_color(if act { p.accent } else { p.text_primary })
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            if let Some(ModalState::AddWorker {
                                                primary_repo, ..
                                            }) = &mut app.modal
                                            {
                                                *primary_repo = r_set.clone();
                                            }
                                            cx.notify();
                                        }),
                                    )
                                    .child(rname.clone()),
                            );
                        }
                        this.child(field_label("主责子仓库（多仓独立写锁）", p))
                            .child(repo_chips)
                    })
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .justify_between()
                            .gap_2()
                            .child(field_label("执行节点（本机 / 远端配对节点）", p))
                            .child(
                                div()
                                    .id("aw-manage-remote-peers")
                                    .flex_shrink_0()
                                    .px_2()
                                    .py(px(2.0))
                                    .rounded(px(4.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .bg(p.bg_sidebar)
                                    .border_1()
                                    .border_color(p.border)
                                    .text_size(crate::theme::ui_px(10.5))
                                    .text_color(p.accent)
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .tooltip(ui_tooltip(
                                        "管理远端节点",
                                        "打开设置中心 → 远端节点 (Remote Peers)",
                                        p,
                                    ))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| {
                                            app.close_modal(cx);
                                            app.open_settings(
                                                Some(SettingsCategory::RemotePeers),
                                                cx,
                                            );
                                            cx.stop_propagation();
                                        }),
                                    )
                                    .child("⚙ 管理远端节点"),
                            ),
                    )
                    .child({
                        let mut peer_chips = div().flex().flex_wrap().gap_1p5().child(
                            div()
                                .id("aw-peer-local")
                                .px_2()
                                .py_1()
                                .rounded(px(5.0))
                                .cursor(CursorStyle::PointingHand)
                                .bg(if cur_remote_peer.is_empty() {
                                    p.accent_bg
                                } else {
                                    p.bg_sidebar
                                })
                                .border_1()
                                .border_color(if cur_remote_peer.is_empty() {
                                    p.accent
                                } else {
                                    p.border
                                })
                                .text_size(crate::theme::ui_px(11.0))
                                .text_color(if cur_remote_peer.is_empty() {
                                    p.accent
                                } else {
                                    p.text_primary
                                })
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|app, _, _, cx| {
                                        if let Some(ModalState::AddWorker { remote_peer, .. }) =
                                            &mut app.modal
                                        {
                                            remote_peer.clear();
                                        }
                                        cx.notify();
                                    }),
                                )
                                .child("本机 (Local)"),
                        );
                        for (pi, peer) in peer_list.iter().enumerate() {
                            let act = cur_remote_peer == peer.name;
                            let p_set = peer.name.clone();
                            let tip_url = peer.url.clone();
                            peer_chips = peer_chips.child(
                                div()
                                    .id(("aw-peer", pi))
                                    .px_2()
                                    .py_1()
                                    .rounded(px(5.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .bg(if act { p.accent_bg } else { p.bg_sidebar })
                                    .border_1()
                                    .border_color(if act { p.accent } else { p.border })
                                    .text_size(crate::theme::ui_px(11.0))
                                    .text_color(if act { p.accent } else { p.text_primary })
                                    .tooltip(ui_tooltip("远端节点", tip_url, p))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            if let Some(ModalState::AddWorker {
                                                remote_peer, ..
                                            }) = &mut app.modal
                                            {
                                                *remote_peer = p_set.clone();
                                            }
                                            cx.notify();
                                        }),
                                    )
                                    .child(peer.name.clone()),
                            );
                        }
                        div()
                            .flex()
                            .flex_col()
                            .gap_1()
                            .child(peer_chips)
                            .when(peer_list.is_empty(), |box_el| {
                                box_el.child(
                                    div()
                                        .text_size(crate::theme::ui_px(10.0))
                                        .text_color(p.text_muted)
                                        .child("可在 ⌘, 设置 → 远端节点 中配对"),
                                )
                            })
                    })
                    .child(field_label("模型（点选预设或自定义输入）", p))
                    .child(
                        div().flex().flex_wrap().gap_1().children(
                            presets.into_iter().enumerate().map(|(i, (val, label))| {
                                let is_sel = cur_model == val;
                                let val_set = val.clone();
                                let minp = model_in.clone();
                                div()
                                    .id(("aw-mp", i))
                                    .px_2()
                                    .py(px(2.5))
                                    .rounded(px(5.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .bg(if is_sel { p.accent_bg } else { p.bg_sidebar })
                                    .border_1()
                                    .border_color(if is_sel { p.accent } else { p.border })
                                    .text_size(crate::theme::ui_px(10.5))
                                    .text_color(if is_sel {
                                        p.accent
                                    } else {
                                        p.text_secondary
                                    })
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |_, _, _, cx| {
                                            minp.update(cx, |f, cx| {
                                                f.set_text(val_set.clone(), cx);
                                            });
                                            cx.notify();
                                        }),
                                    )
                                    .child(label)
                            }),
                        ),
                    )
                    .child(model_in.clone());

                modal_shell(
                    "添加团队角色",
                    520.0,
                    p,
                    cx,
                    body,
                    div()
                        .id("aw-submit")
                        .px_3()
                        .py_1p5()
                        .rounded(px(6.0))
                        .bg(p.accent)
                        .text_color(p.bg_canvas)
                        .font_weight(FontWeight::SEMIBOLD)
                        .cursor(CursorStyle::PointingHand)
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                let name = name_in.read(cx).text().trim().to_string();
                                let model = model_in.read(cx).text().trim().to_string();
                                let ext_p = expand_tilde_path(ext_in.read(cx).text().trim());
                                let scope_p = scope_in.read(cx).text().trim().to_string();
                                let (r, d, ws, lc, pri_repo, rem_peer) = match &app.modal {
                                    Some(ModalState::AddWorker {
                                        role,
                                        driver,
                                        workspace_mode,
                                        lifecycle,
                                        primary_repo,
                                        remote_peer,
                                        ..
                                    }) => (
                                        role.clone(),
                                        driver.clone(),
                                        workspace_mode.clone(),
                                        lifecycle.clone(),
                                        primary_repo.clone(),
                                        remote_peer.clone(),
                                    ),
                                    _ => return,
                                };
                                if name.is_empty() {
                                    app.set_toast("请输入角色名称", true, cx);
                                    return;
                                }
                                match app.daemon.add_worker_ext(
                                    &app.active_session_id,
                                    &name,
                                    &r,
                                    &d,
                                    &model,
                                    &ws,
                                    &ext_p,
                                    &pri_repo,
                                    &rem_peer,
                                    &lc,
                                    &scope_p,
                                ) {
                                    Ok(m) => {
                                        app.close_modal(cx);
                                        app.refresh_active_data(false, cx);
                                        app.set_toast(format!("已添加角色 @{}", m.name), false, cx);
                                    }
                                    Err(err) => app.set_toast(format!("添加失败: {err}"), true, cx),
                                }
                            }),
                        )
                        .child("确认添加"),
                )
                .into_any_element()
            }

            Some(ModalState::ArchiveSession {
                session_id,
                session_name,
                note_input,
            }) => {
                let sid = session_id.clone();
                let sname = session_name.clone();
                let note_in = note_input.clone();
                modal_shell(
                    "归档会话并沉淀记忆",
                    480.0,
                    p,
                    cx,
                    div()
                        .p_3()
                        .flex()
                        .flex_col()
                        .gap_2p5()
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(12.0))
                                .line_height(px(19.0))
                                .text_color(p.text_secondary)
                                .child(format!(
                                    "归档会话「{sname}」并将经验摘要写入项目 .hive/MEMORY.md，供后续会话自动继承。"
                                )),
                        )
                        .child(field_label("经验摘要（选填）", p))
                        .child(note_in.clone()),
                    div()
                        .id("archive-sess-submit")
                        .px_3()
                        .py_1p5()
                        .rounded(px(6.0))
                        .bg(p.accent)
                        .text_color(p.bg_canvas)
                        .font_weight(FontWeight::SEMIBOLD)
                        .cursor(CursorStyle::PointingHand)
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                let note = note_in.read(cx).text().trim().to_string();
                                app.submit_archive_session(sid.clone(), sname.clone(), note, cx);
                            }),
                        )
                        .child("归档并写入记忆"),
                )
                .into_any_element()
            }

            Some(ModalState::RenameWorker {
                old_name,
                new_name_input,
            }) => {
                let old = old_name.clone();
                let inp = new_name_input.clone();
                modal_shell(
                    &format!("重命名角色 @{old}"),
                    400.0,
                    p,
                    cx,
                    div()
                        .p_3()
                        .flex()
                        .flex_col()
                        .gap_2()
                        .child(field_label("新角色名称", p))
                        .child(inp.clone()),
                    div()
                        .id("rw-submit")
                        .px_3()
                        .py_1p5()
                        .rounded(px(6.0))
                        .bg(p.accent)
                        .text_color(p.bg_canvas)
                        .cursor(CursorStyle::PointingHand)
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                let new_name = inp.read(cx).text().trim().to_string();
                                if new_name.is_empty() {
                                    return;
                                }
                                match app.daemon.rename_worker(
                                    &app.active_session_id,
                                    &old,
                                    &new_name,
                                ) {
                                    Ok(_) => {
                                        app.active_member_name = new_name.clone();
                                        app.close_modal(cx);
                                        app.refresh_active_data(false, cx);
                                        app.set_toast(format!("已重命名为 @{new_name}"), false, cx);
                                    }
                                    Err(err) => app.set_toast(format!("改名失败: {err}"), true, cx),
                                }
                            }),
                        )
                        .child("保存名称"),
                )
                .into_any_element()
            }

            Some(ModalState::SwitchModel {
                member_name,
                model_input,
            }) => {
                let mname = member_name.clone();
                let inp = model_input.clone();
                ensure_notify_on_field_change(&inp, cx);
                let cur_model = inp.read(cx).text().trim().to_string();
                let member_driver = self
                    .session_status
                    .as_ref()
                    .and_then(|st| st.members.iter().find(|m| m.name == mname))
                    .map(|m| m.driver.clone())
                    .unwrap_or_else(|| "agy".to_string());
                let presets = model_presets_for_driver(&member_driver);

                modal_shell(
                    &format!("切换 @{mname} 模型 ({member_driver})"),
                    460.0,
                    p,
                    cx,
                    div()
                        .p_3()
                        .flex()
                        .flex_col()
                        .gap_2()
                        .child(field_label("点选推荐模型预设（联动当前角色驱动）", p))
                        .child(
                            div().flex().flex_wrap().gap_1().children(
                                presets.into_iter().enumerate().map(|(i, (val, label))| {
                                    let is_sel = cur_model == val;
                                    let val_set = val.clone();
                                    let minp = inp.clone();
                                    div()
                                        .id(("sm-mp", i))
                                        .px_2()
                                        .py(px(2.5))
                                        .rounded(px(5.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .bg(if is_sel { p.accent_bg } else { p.bg_sidebar })
                                        .border_1()
                                        .border_color(if is_sel { p.accent } else { p.border })
                                        .text_size(crate::theme::ui_px(10.5))
                                        .text_color(if is_sel {
                                            p.accent
                                        } else {
                                            p.text_secondary
                                        })
                                        .hover(move |s| s.bg(p.bg_hover))
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |_, _, _, cx| {
                                                minp.update(cx, |f, cx| {
                                                    f.set_text(val_set.clone(), cx);
                                                });
                                                cx.notify();
                                            }),
                                        )
                                        .child(label)
                                }),
                            ),
                        )
                        .child(field_label("目标模型名称（留空继承 CLI 默认模型）", p))
                        .child(inp.clone()),
                    div()
                        .id("sm-submit")
                        .px_3()
                        .py_1p5()
                        .rounded(px(6.0))
                        .bg(p.accent)
                        .text_color(p.bg_canvas)
                        .cursor(CursorStyle::PointingHand)
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                let model = inp.read(cx).text().trim().to_string();
                                match app.daemon.set_worker_model(
                                    &app.active_session_id,
                                    &mname,
                                    &model,
                                ) {
                                    Ok(_) => {
                                        app.close_modal(cx);
                                        app.refresh_active_data(false, cx);
                                        app.set_toast(format!("已更新 @{mname} 模型"), false, cx);
                                    }
                                    Err(err) => {
                                        app.set_toast(format!("切模型失败: {err}"), true, cx)
                                    }
                                }
                            }),
                        )
                        .child("保存模型"),
                )
                .into_any_element()
            }

            Some(ModalState::OpenWebUrl { url_input }) => {
                let inp = url_input.clone();
                modal_shell(
                    "新建按需局部网页浏览 Tab (wry Child WebView)",
                    480.0,
                    p,
                    cx,
                    div()
                        .p_3()
                        .flex()
                        .flex_col()
                        .gap_2()
                        .child(field_label(
                            "网址（支持 localhost / GitHub / Google / 本地 PDF）",
                            p,
                        ))
                        .child(inp.clone()),
                    div()
                        .id("ow-submit")
                        .px_3()
                        .py_1p5()
                        .rounded(px(6.0))
                        .bg(p.accent)
                        .text_color(p.bg_canvas)
                        .cursor(CursorStyle::PointingHand)
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                let url = inp.read(cx).text().trim().to_string();
                                app.close_modal(cx);
                                if !url.is_empty() {
                                    let is_pdf = url.to_lowercase().ends_with(".pdf");
                                    app.open_web_tab(url, None, is_pdf, cx);
                                }
                            }),
                        )
                        .child("打开网页 Tab"),
                )
                .into_any_element()
            }

            Some(ModalState::ConfirmRemoveMember {
                session_id: _,
                member_name,
                is_retired,
            }) => {
                let mname = member_name.clone();
                let retired = *is_retired;
                div()
                    .w(px(420.0))
                    .p_5()
                    .rounded(px(12.0))
                    .bg(p.bg_elevated)
                    .border_1()
                    .border_color(p.border_strong)
                    .shadow_lg()
                    .overflow_hidden()
                    .flex()
                    .flex_col()
                    .gap_3()
                    .occlude()
                    .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
                    .child(
                        div()
                            .w_full()
                            .min_w_0()
                            .text_size(crate::theme::ui_px(15.5))
                            .font_weight(FontWeight::BOLD)
                            .text_color(p.text_primary)
                            .child(if retired {
                                "移除已退役角色"
                            } else {
                                "退役并移除角色"
                            }),
                    )
                    .child(
                        div()
                            .w_full()
                            .min_w_0()
                            .text_size(crate::theme::ui_px(13.0))
                            .line_height(px(20.0))
                            .text_color(p.text_secondary)
                            .child(format!(
                                "确认从当前会话中移除角色 @{mname} 吗？不会删除项目源码目录。"
                            )),
                    )
                    .child(
                        div()
                            .mt_2()
                            .flex()
                            .items_center()
                            .justify_end()
                            .gap_2()
                            .child(
                                div()
                                    .id("del-mem-cancel")
                                    .px_4()
                                    .py_1p5()
                                    .rounded(px(7.0))
                                    .bg(p.bg_sidebar)
                                    .border_1()
                                    .border_color(p.border_strong)
                                    .text_size(crate::theme::ui_px(12.5))
                                    .text_color(p.text_primary)
                                    .cursor(CursorStyle::PointingHand)
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| app.close_modal(cx)),
                                    )
                                    .child("取消"),
                            )
                            .child(
                                div()
                                    .id("del-mem-confirm")
                                    .px_4()
                                    .py_1p5()
                                    .rounded(px(7.0))
                                    .bg(p.danger)
                                    .text_size(crate::theme::ui_px(12.5))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .text_color(gpui::white())
                                    .cursor(CursorStyle::PointingHand)
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            app.close_modal(cx);
                                            app.remove_member(&mname, cx);
                                        }),
                                    )
                                    .child("确认移除"),
                            ),
                    )
                    .into_any_element()
            }

            Some(ModalState::ConfirmCloseMountedAgent {
                session_id,
                tab_id,
                saved_idx,
                title,
            }) => {
                let sid = session_id.clone();
                let tid = *tab_id;
                let sidx = *saved_idx;
                let tname = title.clone();
                div()
                    .w(px(420.0))
                    .p_5()
                    .rounded(px(12.0))
                    .bg(p.bg_elevated)
                    .border_1()
                    .border_color(p.border_strong)
                    .shadow_lg()
                    .overflow_hidden()
                    .flex()
                    .flex_col()
                    .gap_3()
                    .occlude()
                    .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
                    .child(
                        div()
                            .w_full()
                            .min_w_0()
                            .text_size(crate::theme::ui_px(15.5))
                            .font_weight(FontWeight::BOLD)
                            .text_color(p.text_primary)
                            .child("移除智能体会话"),
                    )
                    .child(
                        div()
                            .w_full()
                            .min_w_0()
                            .text_size(crate::theme::ui_px(13.0))
                            .line_height(px(20.0))
                            .text_color(p.text_secondary)
                            .child(format!(
                                "确认关闭并移除智能体会话「{tname}」吗？其正在运行的终端进程将被终止（历史对话记录仍可从智能体会话历史中恢复）。"
                            )),
                    )
                    .child(
                        div()
                            .mt_2()
                            .flex()
                            .items_center()
                            .justify_end()
                            .gap_2()
                            .child(
                                div()
                                    .id("del-ma-cancel")
                                    .px_4()
                                    .py_1p5()
                                    .rounded(px(7.0))
                                    .bg(p.bg_sidebar)
                                    .border_1()
                                    .border_color(p.border_strong)
                                    .text_size(crate::theme::ui_px(12.5))
                                    .text_color(p.text_primary)
                                    .cursor(CursorStyle::PointingHand)
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| app.close_modal(cx)),
                                    )
                                    .child("取消"),
                            )
                            .child(
                                div()
                                    .id("del-ma-confirm")
                                    .px_4()
                                    .py_1p5()
                                    .rounded(px(7.0))
                                    .bg(p.danger)
                                    .text_size(crate::theme::ui_px(12.5))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .text_color(gpui::white())
                                    .cursor(CursorStyle::PointingHand)
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            app.close_modal(cx);
                                            app.close_mounted_agent_tab(sid.clone(), tid, sidx, cx);
                                        }),
                                    )
                                    .child("移除"),
                            ),
                    )
                    .into_any_element()
            }

            Some(ModalState::ConfirmTrashFsEntry {
                root_dir,
                rel_path,
                is_dir,
            }) => {
                let rd = root_dir.clone();
                let rp = rel_path.clone();
                let dir_flag = *is_dir;
                let target_name = Path::new(&rp)
                    .file_name()
                    .map(|s| s.to_string_lossy().to_string())
                    .unwrap_or_else(|| rp.clone());
                div()
                    .w(px(430.0))
                    .p_5()
                    .rounded(px(12.0))
                    .bg(p.bg_elevated)
                    .border_1()
                    .border_color(p.border_strong)
                    .shadow_lg()
                    .overflow_hidden()
                    .flex()
                    .flex_col()
                    .gap_3()
                    .occlude()
                    .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
                    .child(
                        div()
                            .w_full()
                            .min_w_0()
                            .text_size(crate::theme::ui_px(15.5))
                            .font_weight(FontWeight::BOLD)
                            .text_color(p.text_primary)
                            .child(if dir_flag {
                                "移至废纸篓（文件夹）"
                            } else {
                                "移至废纸篓"
                            }),
                    )
                    .child(
                        div()
                            .w_full()
                            .min_w_0()
                            .text_size(crate::theme::ui_px(13.0))
                            .line_height(px(20.0))
                            .text_color(p.text_secondary)
                            .child(if dir_flag {
                                format!("确认将「{target_name}」及其内部全部文件移至系统废纸篓吗？")
                            } else {
                                format!("确认将「{target_name}」移至系统废纸篓吗？")
                            }),
                    )
                    .child(
                        div()
                            .mt_2()
                            .flex()
                            .items_center()
                            .justify_end()
                            .gap_2()
                            .child(
                                div()
                                    .id("trash-fs-cancel")
                                    .px_4()
                                    .py_1p5()
                                    .rounded(px(7.0))
                                    .bg(p.bg_sidebar)
                                    .border_1()
                                    .border_color(p.border_strong)
                                    .text_size(crate::theme::ui_px(12.5))
                                    .text_color(p.text_primary)
                                    .cursor(CursorStyle::PointingHand)
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| app.close_modal(cx)),
                                    )
                                    .child("取消"),
                            )
                            .child(
                                div()
                                    .id("trash-fs-confirm")
                                    .px_4()
                                    .py_1p5()
                                    .rounded(px(7.0))
                                    .bg(p.danger)
                                    .text_size(crate::theme::ui_px(12.5))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .text_color(gpui::white())
                                    .cursor(CursorStyle::PointingHand)
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            app.close_modal(cx);
                                            app.move_fs_entry_to_trash(&rd, &rp, cx);
                                        }),
                                    )
                                    .child("移至废纸篓"),
                            ),
                    )
                    .into_any_element()
            }

            Some(ModalState::ConfirmDeleteQuickCommand { index, label }) => {
                let idx = *index;
                let lbl = label.clone();
                div()
                    .w(px(400.0))
                    .p_5()
                    .rounded(px(12.0))
                    .bg(p.bg_elevated)
                    .border_1()
                    .border_color(p.border_strong)
                    .shadow_lg()
                    .overflow_hidden()
                    .flex()
                    .flex_col()
                    .gap_3()
                    .occlude()
                    .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
                    .child(
                        div()
                            .w_full()
                            .min_w_0()
                            .text_size(crate::theme::ui_px(15.5))
                            .font_weight(FontWeight::BOLD)
                            .text_color(p.text_primary)
                            .child("删除快捷命令"),
                    )
                    .child(
                        div()
                            .w_full()
                            .min_w_0()
                            .text_size(crate::theme::ui_px(13.0))
                            .line_height(px(20.0))
                            .text_color(p.text_secondary)
                            .child(format!("确认删除快捷命令「{lbl}」吗？")),
                    )
                    .child(
                        div()
                            .mt_2()
                            .flex()
                            .items_center()
                            .justify_end()
                            .gap_2()
                            .child(
                                div()
                                    .id("del-qc-cancel")
                                    .px_4()
                                    .py_1p5()
                                    .rounded(px(7.0))
                                    .bg(p.bg_sidebar)
                                    .border_1()
                                    .border_color(p.border_strong)
                                    .text_size(crate::theme::ui_px(12.5))
                                    .text_color(p.text_primary)
                                    .cursor(CursorStyle::PointingHand)
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| app.close_modal(cx)),
                                    )
                                    .child("取消"),
                            )
                            .child(
                                div()
                                    .id("del-qc-confirm")
                                    .px_4()
                                    .py_1p5()
                                    .rounded(px(7.0))
                                    .bg(p.danger)
                                    .text_size(crate::theme::ui_px(12.5))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .text_color(gpui::white())
                                    .cursor(CursorStyle::PointingHand)
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            app.close_modal(cx);
                                            if idx < app.prefs.quick_commands.len() {
                                                app.prefs.quick_commands.remove(idx);
                                                app.save_prefs();
                                                app.set_toast("已删除快捷命令", false, cx);
                                                cx.notify();
                                            }
                                        }),
                                    )
                                    .child("删除"),
                            ),
                    )
                    .into_any_element()
            }

            Some(ModalState::ConfirmDeleteSession {
                session_id,
                session_name,
            }) => {
                let sid = session_id.clone();
                let sname = session_name.clone();
                let open_terms = self.count_session_open_terminals(&sid, cx);
                div()
                    .w(px(430.0))
                    .p_5()
                    .rounded(px(12.0))
                    .bg(p.bg_elevated)
                    .border_1()
                    .border_color(p.border_strong)
                    .shadow_lg()
                    .overflow_hidden()
                    .flex()
                    .flex_col()
                    .gap_3()
                    .occlude()
                    .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
                    .child(
                        div()
                            .w_full()
                            .min_w_0()
                            .text_size(crate::theme::ui_px(15.5))
                            .font_weight(FontWeight::BOLD)
                            .text_color(p.text_primary)
                            .child("删除会话"),
                    )
                    .child(
                        div()
                            .w_full()
                            .min_w_0()
                            .text_size(crate::theme::ui_px(13.0))
                            .line_height(px(20.0))
                            .text_color(p.text_secondary)
                            .child(format!(
                                "确认删除 Hive 会话「{sname}」吗？此操作不会删除您的项目目录或外部工作树文件。"
                            )),
                    )
                    .when(open_terms > 0, |this| {
                        this.child(
                            div()
                                .w_full()
                                .min_w_0()
                                .text_size(crate::theme::ui_px(12.5))
                                .font_weight(FontWeight::MEDIUM)
                                .text_color(p.text_primary)
                                .child(format!("此会话中打开的 {open_terms} 个终端将被关闭")),
                        )
                    })
                    .child(
                        div()
                            .mt_2()
                            .flex()
                            .items_center()
                            .justify_end()
                            .gap_2()
                            .child(
                                div()
                                    .id("del-sess-cancel")
                                    .px_4()
                                    .py_1p5()
                                    .rounded(px(7.0))
                                    .bg(p.bg_sidebar)
                                    .border_1()
                                    .border_color(p.border_strong)
                                    .text_size(crate::theme::ui_px(12.5))
                                    .text_color(p.text_primary)
                                    .cursor(CursorStyle::PointingHand)
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| app.close_modal(cx)),
                                    )
                                    .child("取消"),
                            )
                            .child(
                                div()
                                    .id("del-sess-confirm")
                                    .px_4()
                                    .py_1p5()
                                    .rounded(px(7.0))
                                    .bg(p.danger)
                                    .text_size(crate::theme::ui_px(12.5))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .text_color(gpui::white())
                                    .cursor(CursorStyle::PointingHand)
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            if let Some(set) = app.session_tabs.remove(&sid) {
                                                for tab in set.tabs {
                                                    match tab.kind {
                                                        crate::workspace::TabKind::AgentCli {
                                                            terminal: Some(tv),
                                                            ..
                                                        }
                                                        | crate::workspace::TabKind::Shell {
                                                            terminal: tv,
                                                            ..
                                                        } => {
                                                            tv.read(cx).session().close();
                                                        }
                                                        _ => {}
                                                    }
                                                    app.terminal_attachments.remove(&tab.id);
                                                }
                                            }
                                            app.prefs.session_tabs.remove(&sid);
                                            match app.daemon.delete_session(&sid) {
                                                Ok(_) => {
                                                    if app.active_session_id == sid {
                                                        app.active_session_id.clear();
                                                        app.active_member_name.clear();
                                                        app.session_status = None;
                                                    }
                                                    app.save_prefs();
                                                    app.close_modal(cx);
                                                    app.refresh_all(cx);
                                                    app.set_toast(
                                                        format!("已删除会话 {sname}"),
                                                        false,
                                                        cx,
                                                    );
                                                }
                                                Err(err) => app.set_toast(
                                                    format!("删除失败: {err}"),
                                                    true,
                                                    cx,
                                                ),
                                            }
                                        }),
                                    )
                                    .child("删除会话"),
                            ),
                    )
                    .into_any_element()
            }

            Some(ModalState::ConfirmQuitCompletely) => div()
                .w(px(350.0))
                .p_5()
                .rounded(px(16.0))
                .bg(p.bg_elevated)
                .border_1()
                .border_color(p.border_strong)
                .shadow_lg()
                .overflow_hidden()
                .occlude()
                .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
                .flex()
                .flex_col()
                .gap_3()
                .child(
                    div()
                        .w(px(44.0))
                        .h(px(44.0))
                        .rounded(px(12.0))
                        .bg(p.warning_bg)
                        .flex()
                        .items_center()
                        .justify_center()
                        .child(ui_icon(UiIcon::AlertTriangle, 24.0, p.warning)),
                )
                .child(
                    div()
                        .w_full()
                        .min_w_0()
                        .text_size(crate::theme::ui_px(14.5))
                        .font_weight(FontWeight::BOLD)
                        .text_color(p.text_primary)
                        .child("停止所有终端会话并退出 Hive?"),
                )
                .child(
                    div()
                        .w_full()
                        .min_w_0()
                        .line_height(px(18.0))
                        .text_size(crate::theme::ui_px(12.0))
                        .text_color(p.text_secondary)
                        .child("Hive 会关闭所有终端标签页并停止其会话（包括在终端中运行的智能体），然后退出。普通退出会保留这些会话，以便 Hive 下次启动时重新连接。远程主机上的终端会话可能会在远程继续运行。未保存的终端工作将丢失，关闭的标签页在下次启动时不会恢复。\n此操作不可撤销"),
                )
                .child(
                    div()
                        .pt_1()
                        .flex()
                        .items_center()
                        .gap_2p5()
                        .child(
                            div()
                                .id("quit-completely-cancel")
                                .flex_1()
                                .h(crate::theme::ui_button_h())
                                .rounded(px(999.0))
                                .bg(p.bg_active)
                                .border_1()
                                .border_color(p.border_strong)
                                .flex()
                                .items_center()
                                .justify_center()
                                .cursor(CursorStyle::PointingHand)
                                .text_size(crate::theme::ui_px(12.0))
                                .font_weight(FontWeight::MEDIUM)
                                .text_color(p.text_primary)
                                .hover(move |s| s.bg(p.bg_hover))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|app, _, _, cx| {
                                        app.close_modal(cx);
                                    }),
                                )
                                .child("取消"),
                        )
                        .child(
                            div()
                                .id("quit-completely-confirm")
                                .flex_1()
                                .h(crate::theme::ui_button_h())
                                .rounded(px(999.0))
                                .bg(p.bg_active)
                                .border_1()
                                .border_color(p.danger)
                                .flex()
                                .items_center()
                                .justify_center()
                                .cursor(CursorStyle::PointingHand)
                                .text_size(crate::theme::ui_px(12.0))
                                .font_weight(FontWeight::SEMIBOLD)
                                .text_color(p.danger)
                                .hover(move |s| s.bg(p.danger).text_color(p.bg_canvas))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(|app, _, _, cx| {
                                        app.quit_completely(cx);
                                    }),
                                )
                                .child("停止并退出"),
                        ),
                )
                .into_any_element(),

            Some(ModalState::CreateFsEntry {
                root_dir,
                parent_rel,
                is_dir,
                name_input,
            }) => {
                let rd = root_dir.clone();
                let pr = parent_rel.clone();
                let is_d = *is_dir;
                let inp = name_input.clone();
                let title = if is_d {
                    "新建文件夹"
                } else {
                    "新建文件"
                };
                let loc_hint = if pr.is_empty() {
                    "/ (工作区根目录)".to_string()
                } else {
                    format!("{pr}/")
                };
                modal_shell(
                    title,
                    430.0,
                    p,
                    cx,
                    div()
                        .p_3()
                        .flex()
                        .flex_col()
                        .gap_2()
                        .child(field_label("目标目录", p))
                        .child(
                            div()
                                .w_full()
                                .min_w_0()
                                .truncate()
                                .px_2()
                                .py_1()
                                .rounded(px(5.0))
                                .bg(p.bg_sidebar)
                                .font_family(SharedString::from("Menlo"))
                                .text_size(crate::theme::ui_px(11.0))
                                .text_color(p.text_muted)
                                .child(loc_hint),
                        )
                        .child(field_label(if is_d { "文件夹名称" } else { "文件名称" }, p))
                        .child(inp.clone()),
                    div()
                        .id("cfs-submit")
                        .px_3()
                        .py_1p5()
                        .rounded(px(6.0))
                        .bg(p.accent)
                        .text_color(p.bg_canvas)
                        .font_weight(FontWeight::SEMIBOLD)
                        .cursor(CursorStyle::PointingHand)
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                let name = inp.read(cx).text().trim().to_string();
                                if name.is_empty()
                                    || name.contains('/')
                                    || name.contains('\\')
                                    || name == "."
                                    || name == ".."
                                {
                                    app.set_toast("名称不合法（不可为空或包含路径分隔符）", true, cx);
                                    return;
                                }
                                let parent_dir = if pr.is_empty() {
                                    PathBuf::from(&rd)
                                } else {
                                    PathBuf::from(&rd).join(&pr)
                                };
                                let target = parent_dir.join(&name);
                                let canon_root = std::fs::canonicalize(&rd)
                                    .unwrap_or_else(|_| PathBuf::from(&rd));
                                let canon_parent = std::fs::canonicalize(&parent_dir)
                                    .unwrap_or(parent_dir);
                                if !canon_parent.starts_with(&canon_root) {
                                    app.set_toast("拒绝操作：越出工作区边界", true, cx);
                                    return;
                                }
                                let res = if is_d {
                                    std::fs::create_dir_all(&target)
                                } else {
                                    std::fs::OpenOptions::new()
                                        .create_new(true)
                                        .write(true)
                                        .open(&target)
                                        .map(|_| ())
                                };
                                match res {
                                    Ok(()) => {
                                        app.close_modal(cx);
                                        if !pr.is_empty() {
                                            app.expanded_dirs.insert(pr.clone());
                                        }
                                        app.refresh_git_context_now(cx);
                                        if !is_d {
                                            let new_rel = if pr.is_empty() {
                                                name.clone()
                                            } else {
                                                format!("{pr}/{name}")
                                            };
                                            app.open_file_tab(rd.clone(), new_rel, cx);
                                        }
                                        app.set_toast(format!("已创建: {name}"), false, cx);
                                    }
                                    Err(err) => app.set_toast(format!("创建失败: {err}"), true, cx),
                                }
                            }),
                        )
                        .child("创建"),
                )
                .into_any_element()
            }

            Some(ModalState::RenameFsEntry {
                root_dir,
                rel_path,
                name_input,
            }) => {
                let rd = root_dir.clone();
                let rp = rel_path.clone();
                let inp = name_input.clone();
                modal_shell(
                    "重命名文件 / 文件夹",
                    430.0,
                    p,
                    cx,
                    div()
                        .p_3()
                        .flex()
                        .flex_col()
                        .gap_2()
                        .child(field_label("当前相对路径", p))
                        .child(
                            div()
                                .w_full()
                                .min_w_0()
                                .truncate()
                                .px_2()
                                .py_1()
                                .rounded(px(5.0))
                                .bg(p.bg_sidebar)
                                .font_family(SharedString::from("Menlo"))
                                .text_size(crate::theme::ui_px(11.0))
                                .text_color(p.text_muted)
                                .child(rp.clone()),
                        )
                        .child(field_label("新名称", p))
                        .child(inp.clone()),
                    div()
                        .id("rfs-submit")
                        .px_3()
                        .py_1p5()
                        .rounded(px(6.0))
                        .bg(p.accent)
                        .text_color(p.bg_canvas)
                        .font_weight(FontWeight::SEMIBOLD)
                        .cursor(CursorStyle::PointingHand)
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                let new_name = inp.read(cx).text().trim().to_string();
                                if new_name.is_empty()
                                    || new_name.contains('/')
                                    || new_name.contains('\\')
                                    || new_name == "."
                                    || new_name == ".."
                                {
                                    app.set_toast("新名称不合法", true, cx);
                                    return;
                                }
                                let Ok((old_abs, _)) =
                                    crate::fs_browser::resolve_safe_path(Path::new(&rd), &rp)
                                else {
                                    app.set_toast("拒绝操作：原路径越出工作区边界", true, cx);
                                    return;
                                };
                                let Some(parent) = old_abs.parent() else {
                                    return;
                                };
                                let new_abs = parent.join(&new_name);
                                match std::fs::rename(&old_abs, &new_abs) {
                                    Ok(()) => {
                                        app.close_modal(cx);
                                        app.refresh_git_context_now(cx);
                                        app.set_toast(format!("已重命名为: {new_name}"), false, cx);
                                    }
                                    Err(err) => app.set_toast(format!("重命名失败: {err}"), true, cx),
                                }
                            }),
                        )
                        .child("确认重命名"),
                )
                .into_any_element()
            }

            Some(ModalState::AddQuickCommand {
                label_input,
                cmd_input,
            }) => {
                let l_in = label_input.clone();
                let c_in = cmd_input.clone();
                modal_shell(
                    "添加终端快捷命令 (Quick Command)",
                    440.0,
                    p,
                    cx,
                    div()
                        .p_3()
                        .flex()
                        .flex_col()
                        .gap_2()
                        .child(field_label("按钮名称", p))
                        .child(l_in.clone())
                        .child(field_label("执行命令", p))
                        .child(c_in.clone()),
                    div()
                        .id("aqc-submit")
                        .px_3()
                        .py_1p5()
                        .rounded(px(6.0))
                        .bg(p.accent)
                        .text_color(p.bg_canvas)
                        .cursor(CursorStyle::PointingHand)
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(move |app, _, _, cx| {
                                let label = l_in.read(cx).text().trim().to_string();
                                let command = c_in.read(cx).text().trim().to_string();
                                if !label.is_empty() && !command.is_empty() {
                                    app.prefs
                                        .quick_commands
                                        .push(QuickCommand { label, command });
                                    app.save_prefs();
                                    app.close_modal(cx);
                                    app.set_toast("已添加快捷命令", false, cx);
                                }
                            }),
                        )
                        .child("保存命令"),
                )
                .into_any_element()
            }
        };

        div()
            .id("modal-backdrop")
            .absolute()
            .inset_0()
            .flex()
            .items_start()
            .justify_center()
            .pt(px(backdrop_pt))
            .pb(px(24.0))
            .bg(rgba(0x00000077))
            .occlude()
            .on_mouse_down(
                MouseButton::Left,
                cx.listener(|app, _, _, cx| {
                    app.close_modal(cx);
                }),
            )
            .child(card)
    }
}

fn field_label(text: &'static str, p: crate::theme::ThemePalette) -> gpui::Div {
    div()
        .flex_shrink_0()
        .text_size(crate::theme::ui_px(11.0))
        .font_weight(FontWeight::MEDIUM)
        .text_color(p.text_secondary)
        .child(text)
}

fn field_label_with_help(
    id: &'static str,
    text: &'static str,
    help_title: &'static str,
    help_body: &'static str,
    p: crate::theme::ThemePalette,
) -> gpui::Div {
    div()
        .flex()
        .items_center()
        .gap_1()
        .flex_shrink_0()
        .child(field_label(text, p))
        .child(
            div()
                .id(id)
                .w(px(16.0))
                .h(px(16.0))
                .flex()
                .items_center()
                .justify_center()
                .rounded(px(4.0))
                .cursor(CursorStyle::PointingHand)
                .hover(move |s| s.bg(p.bg_hover))
                .tooltip(ui_rich_tooltip(help_title, "", help_body, "", p))
                .child(ui_icon(UiIcon::MessageCircleQuestion, 12.0, p.text_muted)),
        )
}

fn active_selection_hint(text: impl Into<SharedString>, p: crate::theme::ThemePalette) -> gpui::Div {
    div()
        .flex_shrink_0()
        .px_0p5()
        .text_size(crate::theme::ui_px(10.0))
        .line_height(px(14.5))
        .text_color(p.text_muted)
        .child(text.into())
}

fn swatch(color: gpui::Hsla, border: gpui::Hsla) -> gpui::Div {
    div()
        .w(px(14.0))
        .h(px(14.0))
        .rounded(px(3.0))
        .bg(color)
        .border_1()
        .border_color(border)
}

fn modal_shell(
    title: &str,
    width: f32,
    p: crate::theme::ThemePalette,
    cx: &mut Context<WorkspaceApp>,
    body: impl IntoElement,
    primary_btn: impl IntoElement,
) -> gpui::Div {
    div()
        .w(px(width))
        .rounded(px(10.0))
        .bg(p.bg_elevated)
        .border_1()
        .border_color(p.border_strong)
        .shadow_lg()
        .overflow_hidden()
        .occlude()
        .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
        .child(
            div()
                .flex()
                .items_center()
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
                        .truncate()
                        .text_size(crate::theme::ui_px(13.0))
                        .font_weight(FontWeight::SEMIBOLD)
                        .text_color(p.text_primary)
                        .child(title.to_string()),
                )
                .child(
                    div()
                        .id("modal-close-x")
                        .flex_shrink_0()
                        .px_1p5()
                        .rounded(px(4.0))
                        .cursor(CursorStyle::PointingHand)
                        .tooltip(ui_tooltip("关闭弹窗", "Esc", p))
                        .text_color(p.text_muted)
                        .hover(move |s| s.bg(p.bg_hover))
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(|app, _, _, cx| app.close_modal(cx)),
                        )
                        .child("×"),
                ),
        )
        .child(body)
        .child(
            div()
                .flex()
                .items_center()
                .justify_end()
                .gap_2()
                .px_3()
                .py_2()
                .border_t_1()
                .border_color(p.border)
                .child(
                    div()
                        .id("modal-cancel")
                        .flex()
                        .items_center()
                        .justify_center()
                        .h(crate::theme::ui_button_h())
                        .px_3()
                        .rounded(px(6.0))
                        .bg(p.bg_sidebar)
                        .border_1()
                        .border_color(p.border)
                        .text_color(p.text_secondary)
                        .cursor(CursorStyle::PointingHand)
                        .on_mouse_down(
                            MouseButton::Left,
                            cx.listener(|app, _, _, cx| app.close_modal(cx)),
                        )
                        .child("取消"),
                )
                .child(primary_btn),
        )
}

pub fn expand_tilde_path(raw: &str) -> String {
    let trimmed = raw.trim();
    if trimmed == "~" {
        return std::env::var("HOME").unwrap_or_else(|_| trimmed.to_string());
    }
    if let Some(rest) = trimmed.strip_prefix("~/") {
        if let Ok(home) = std::env::var("HOME") {
            return format!("{}/{rest}", home.trim_end_matches('/'));
        }
    }
    trimmed.to_string()
}

/// Real-time filesystem directory path autocomplete supporting `~` expansion,
/// common starting points on empty input, prefix matching, and trailing `/` drill-down.
pub fn complete_directory_paths(raw_input: &str, fallback_root: &str, max_items: usize) -> Vec<String> {
    if max_items == 0 {
        return Vec::new();
    }
    let trimmed = raw_input.trim();
    if trimmed.is_empty() {
        let mut seeds = Vec::new();
        if !fallback_root.trim().is_empty() {
            let p = Path::new(fallback_root.trim());
            if let Some(parent) = p.parent() {
                if parent.is_dir() {
                    seeds.push(format!("{}/", parent.to_string_lossy().trim_end_matches('/')));
                }
            }
            if p.is_dir() {
                seeds.push(format!("{}/", p.to_string_lossy().trim_end_matches('/')));
            }
        }
        if let Ok(home) = std::env::var("HOME") {
            for rel in ["Documents/git", "Projects", ""] {
                let cand = if rel.is_empty() {
                    PathBuf::from(&home)
                } else {
                    PathBuf::from(&home).join(rel)
                };
                if cand.is_dir() {
                    let s = format!("{}/", cand.to_string_lossy().trim_end_matches('/'));
                    if !seeds.contains(&s) {
                        seeds.push(s);
                    }
                }
            }
        }
        if Path::new("/Volumes").is_dir() {
            let s = "/Volumes/".to_string();
            if !seeds.contains(&s) {
                seeds.push(s);
            }
        }
        seeds.truncate(max_items);
        return seeds;
    }

    let expanded = expand_tilde_path(trimmed);
    let (search_dir, prefix) = if expanded.ends_with('/') {
        (PathBuf::from(&expanded), String::new())
    } else if let Some(slash_idx) = expanded.rfind('/') {
        let dir_part = if slash_idx == 0 {
            "/"
        } else {
            &expanded[..slash_idx]
        };
        (
            PathBuf::from(dir_part),
            expanded[slash_idx + 1..].to_string(),
        )
    } else {
        (PathBuf::from("."), expanded)
    };

    let Ok(rd) = std::fs::read_dir(&search_dir) else {
        return Vec::new();
    };
    let want_hidden = prefix.starts_with('.');
    let prefix_lower = prefix.to_ascii_lowercase();
    let mut matches: Vec<String> = rd
        .flatten()
        .filter_map(|entry| {
            let path = entry.path();
            if !path.is_dir() {
                return None;
            }
            let fname = entry.file_name().to_string_lossy().to_string();
            if !want_hidden && fname.starts_with('.') {
                return None;
            }
            if !prefix_lower.is_empty() && !fname.to_ascii_lowercase().starts_with(&prefix_lower) {
                return None;
            }
            Some(format!(
                "{}/",
                path.to_string_lossy().trim_end_matches('/')
            ))
        })
        .collect();
    matches.sort();
    matches.truncate(max_items);
    matches
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_complete_directory_paths_expands_tilde_and_filters_subdirs() {
        let tmp = tempfile::tempdir().unwrap();
        let root = tmp.path();
        std::fs::create_dir_all(root.join("alpha-service")).unwrap();
        std::fs::create_dir_all(root.join("Alpha-Web")).unwrap();
        std::fs::create_dir_all(root.join("beta-core")).unwrap();
        std::fs::create_dir_all(root.join(".hidden-dir")).unwrap();
        std::fs::write(root.join("alpha-file.txt"), "not a dir").unwrap();

        // Listing subdirectories when trailing slash is present (hides dot-dirs & ignores files)
        let trailing = format!("{}/", root.to_string_lossy());
        let all = complete_directory_paths(&trailing, "", 8);
        assert_eq!(all.len(), 3);
        assert!(all.iter().all(|p| p.ends_with('/')));
        assert!(all.iter().all(|p| !p.contains(".hidden-dir")));
        assert!(all.iter().all(|p| !p.contains("alpha-file.txt")));

        // Case-insensitive prefix filter
        let pref = format!("{}/alp", root.to_string_lossy());
        let filtered = complete_directory_paths(&pref, "", 8);
        assert_eq!(filtered.len(), 2);

        // Explicit leading dot shows hidden directories
        let dot = format!("{}/.", root.to_string_lossy());
        let hidden = complete_directory_paths(&dot, "", 8);
        assert_eq!(hidden.len(), 1);
        assert!(hidden[0].contains(".hidden-dir/"));
    }
}
