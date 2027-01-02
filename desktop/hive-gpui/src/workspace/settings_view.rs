use std::collections::HashMap;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::OnceLock;

use gpui::{
    Context, CursorStyle, Entity, Focusable, FontWeight, Global, IntoElement, MouseButton,
    MouseDownEvent, SharedString, Window, WindowControlArea, div, prelude::*, px,
};

use crate::agent_catalog::{
    AGENT_SPECS, collect_all_cli_search_dirs, discover_all_agents, model_presets_for_agent,
};
use crate::icons::{UiIcon, agent_brand_icon, ui_icon, ui_tooltip};
use crate::models::{QuickCommand, SettingsCategory};
use crate::text_input::{TextField, TextFieldEvent};
use crate::theme::{AgentUserConfig, ThemeId, ThemePalette};
use crate::workspace::{ModalState, TITLEBAR_HEIGHT, WorkspaceApp, send_macos_notification};

#[path = "settings_notify_peers.rs"]
mod settings_notify_peers;
#[path = "settings_mcp_hub.rs"]
mod settings_mcp_hub;
#[path = "settings_network_privacy.rs"]
mod settings_network_privacy;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct DiscoveredAgentCli {
    pub name: &'static str,
    pub path: Option<String>,
    pub installed: bool,
    pub first_class: bool,
}

static DISCOVERED_CLIS_CACHE: OnceLock<Vec<DiscoveredAgentCli>> = OnceLock::new();

pub fn collect_agent_cli_search_dirs() -> Vec<PathBuf> {
    collect_all_cli_search_dirs()
}

/// Exact 6 first-class headless drivers accepted by `hived` (`config.ValidateDriver` & SQLite CHECK).
pub const HIVE_FIRST_CLASS_DRIVERS: &[&str] =
    &["agy", "codex", "claude", "gemini", "opencode", "acp"];

pub fn is_first_class_hive_driver(id: &str) -> bool {
    HIVE_FIRST_CLASS_DRIVERS.contains(&id)
}

pub fn sanitize_hive_driver(driver: &str) -> &str {
    let trimmed = driver.trim();
    if is_first_class_hive_driver(trimmed) {
        trimmed
    } else {
        "agy"
    }
}

/// Filters discovered agent CLIs down to the 6 backend-supported first-class drivers in canonical order.
pub fn first_class_agent_clis(discovered: &[DiscoveredAgentCli]) -> Vec<DiscoveredAgentCli> {
    HIVE_FIRST_CLASS_DRIVERS
        .iter()
        .filter_map(|id| discovered.iter().find(|c| c.name == *id).cloned())
        .collect()
}

pub fn discover_agent_clis_in_dirs(search_dirs: &[PathBuf]) -> Vec<DiscoveredAgentCli> {
    let mut result = Vec::new();
    for spec in AGENT_SPECS {
        let first_class = is_first_class_hive_driver(spec.id);
        let found = spec.detect_cmds.iter().find_map(|cmd| {
            search_dirs.iter().find_map(|dir| {
                let cand = dir.join(cmd);
                if cand.is_file() {
                    Some(cand.to_string_lossy().to_string())
                } else {
                    None
                }
            })
        });
        let installed = found.is_some();
        if first_class || installed {
            result.push(DiscoveredAgentCli {
                name: spec.id,
                path: found,
                installed,
                first_class,
            });
        }
    }
    result
}

/// Cached local discovery of installed Agent CLIs across the full 20-agent catalog.
pub fn discover_installed_agent_clis() -> &'static [DiscoveredAgentCli] {
    DISCOVERED_CLIS_CACHE.get_or_init(|| {
        let dirs = collect_agent_cli_search_dirs();
        discover_agent_clis_in_dirs(&dirs)
    })
}

fn read_codex_default_model() -> Option<String> {
    let home = std::env::var("HOME").ok()?;
    let raw = std::fs::read_to_string(PathBuf::from(home).join(".codex/config.toml")).ok()?;
    for line in raw.lines() {
        let clean = strip_toml_inline_comment(line).trim();
        if clean.starts_with('[') {
            break;
        }
        if let Some((k, v)) = clean.split_once('=') {
            if k.trim() == "model" {
                let m = unquote_toml_str(v);
                if !m.trim().is_empty() {
                    return Some(m);
                }
            }
        }
    }
    None
}

/// Returns `(model_value, chip_label)` presets dynamically linked to the selected Agent CLI driver.
pub fn model_presets_for_driver(driver: &str) -> Vec<(String, String)> {
    let norm = driver.trim().to_ascii_lowercase();
    let mut list = model_presets_for_agent(&norm);
    if norm == "codex" {
        if let Some(cfg_model) = read_codex_default_model() {
            if !list.iter().any(|(v, _)| v == &cfg_model) {
                list.insert(1, (cfg_model.clone(), format!("{cfg_model} (本机配置)")));
            }
        }
    }
    list
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct HiveConfigForm {
    pub driver: String,
    pub model: String,
    pub max_turn_footprint_mb: u32,
    pub max_total_turns_footprint_mb: u32,
    pub max_system_swap_mb: u32,
    pub min_free_disk_gb: u32,
    pub idle_terminal_sleep_mins: u32,
}

impl Default for HiveConfigForm {
    fn default() -> Self {
        Self {
            driver: "agy".to_string(),
            model: String::new(),
            max_turn_footprint_mb: 0,
            max_total_turns_footprint_mb: 0,
            max_system_swap_mb: 0,
            min_free_disk_gb: 0,
            idle_terminal_sleep_mins: 0,
        }
    }
}

#[derive(Debug, Clone, Default)]
struct McpProbeSnapshot {
    hive_path: Option<String>,
    agy_path: Option<String>,
    agy_mcp_registered: bool,
    codex_path: Option<String>,
    codex_mcp_registered: bool,
    checked_at: String,
}

#[derive(Default)]
struct SettingsLocalState {
    loaded_from: Option<PathBuf>,
    form: HiveConfigForm,
    model_input: Option<Entity<TextField>>,
    font_input: Option<Entity<TextField>>,
    agent_path_inputs: HashMap<String, Entity<TextField>>,
    agent_args_inputs: HashMap<String, Entity<TextField>>,
    agent_env_inputs: HashMap<String, Entity<TextField>>,
    mcp: Option<McpProbeSnapshot>,
    mcp_probing: bool,
}

impl Global for SettingsLocalState {}

impl WorkspaceApp {
    /// Standalone `⚙ 设置 (⌘,)` 6-category searchable settings page:
    /// Left sidebar: search input + 6 categories (Appearance / Terminal / Agents / QuickCommands / Skills&MCP / Shortcuts)
    /// Right pane: interactive controls synchronized with `DesktopPrefs` and `<HIVE_HOME>/config.toml`.
    pub fn render_settings_view(
        &mut self,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) -> impl IntoElement {
        let p = self.palette;
        let config_path = self.daemon.hive_home().join("config.toml");
        self.ensure_settings_loaded(&config_path, cx);

        let search_query = self.settings_search_input.read(cx).text().trim().to_lowercase();
        let active_cat = self.settings_category;

        // Trigger async non-blocking MCP probe & Hub overview the first time SkillsMcp is opened.
        if active_cat == SettingsCategory::SkillsMcp {
            let need_probe = {
                let st = cx.default_global::<SettingsLocalState>();
                st.mcp.is_none() && !st.mcp_probing
            };
            if need_probe {
                self.trigger_mcp_probe(cx);
            }
            self.ensure_mcp_hub_loaded(cx);
        }

        let categories: &[(SettingsCategory, UiIcon, &'static str, &'static str)] = &[
            (
                SettingsCategory::Appearance,
                UiIcon::Palette,
                "外观",
                "主题 配色 字体 字号 大小 缩放 侧边栏 终端 行高 字重 状态栏 隐藏文件 theme appearance dark light font size zoom",
            ),
            (
                SettingsCategory::Terminal,
                UiIcon::Terminal,
                "终端",
                "休眠 睡眠 保活 行为 terminal sleep idle keepalive",
            ),
            (
                SettingsCategory::Agents,
                UiIcon::Cpu,
                "智能体",
                "智能体 驱动 模型 权限 通知 内存 swap 磁盘 熔断 agy codex claude gemini opencode acp grok path config.toml",
            ),
            (
                SettingsCategory::NetworkProxy,
                UiIcon::Globe,
                "网络代理",
                "网络 代理 proxy http https socks no_proxy clash mihomo surge system voice 直连 系统代理",
            ),
            (
                SettingsCategory::PrivacyPermissions,
                UiIcon::Lock,
                "隐私与权限",
                "隐私 权限 麦克风 通知 本地网络 完全磁盘访问 辅助功能 录屏 自动化 摄像头 microphone privacy permissions tcc macos windows linux",
            ),
            (
                SettingsCategory::Notifications,
                UiIcon::Bell,
                "通知与拍板桥",
                "飞书 telegram webhook 通知 远程拍板 inbound feishu token 桥",
            ),
            (
                SettingsCategory::RemotePeers,
                UiIcon::Globe,
                "远端节点",
                "remote peer serve 远端 节点 服务器 配对 分布式",
            ),
            (
                SettingsCategory::SkillsMcp,
                UiIcon::Plug,
                "技能与 MCP",
                "mcp skills agy codex hive 检测 注册",
            ),
            (
                SettingsCategory::Shortcuts,
                UiIcon::Keyboard,
                "键盘快捷键",
                "快捷键 键位 shortcuts keymap cmd",
            ),
        ];

        let active_cat_label = categories
            .iter()
            .find(|(c, _, _, _)| *c == active_cat)
            .map(|(_, _, l, _)| *l)
            .unwrap_or("设置");

        let mut nav_list = div().flex().flex_col().gap_0p5().px_2().py_1p5();
        for (idx, &(cat, icon, label, keywords)) in categories.iter().enumerate() {
            let matched = search_query.is_empty()
                || label.to_lowercase().contains(&search_query)
                || keywords.to_lowercase().contains(&search_query);
            if !matched {
                continue;
            }
            let is_active = active_cat == cat;
            nav_list = nav_list.child(
                div()
                    .id(("set-cat", idx))
                    .relative()
                    .flex()
                    .items_center()
                    .gap_2()
                    .px_2p5()
                    .py_1p5()
                    .rounded(px(6.0))
                    .cursor(CursorStyle::PointingHand)
                    .bg(if is_active {
                        p.bg_active
                    } else {
                        gpui::transparent_black()
                    })
                    .hover(move |s| s.bg(if is_active { p.bg_active } else { p.bg_hover }))
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(move |app, _, _, cx| {
                            app.settings_category = cat;
                            cx.notify();
                        }),
                    )
                    .when(is_active, |this| {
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
                    .child(ui_icon(
                        icon,
                        15.0,
                        if is_active {
                            p.text_primary
                        } else {
                            p.text_muted
                        },
                    ))
                    .child(
                        div()
                            .text_size(crate::theme::ui_px(12.5))
                            .font_weight(if is_active {
                                FontWeight::SEMIBOLD
                            } else {
                                FontWeight::NORMAL
                            })
                            .text_color(if is_active {
                                p.text_primary
                            } else {
                                p.text_secondary
                            })
                            .child(label),
                    ),
            );
        }

        let content_panel: gpui::AnyElement = match active_cat {
            SettingsCategory::Appearance => self.render_settings_appearance(cx).into_any_element(),
            SettingsCategory::Terminal => self.render_settings_terminal(cx).into_any_element(),
            SettingsCategory::Agents => {
                self.render_settings_agents(&config_path, cx).into_any_element()
            }
            SettingsCategory::NetworkProxy => {
                self.render_settings_network_proxy(cx).into_any_element()
            }
            SettingsCategory::PrivacyPermissions => {
                self.render_settings_privacy_permissions(cx).into_any_element()
            }
            SettingsCategory::Notifications => {
                self.render_settings_notifications(cx).into_any_element()
            }
            SettingsCategory::RemotePeers => {
                self.render_settings_remote_peers(cx).into_any_element()
            }
            SettingsCategory::QuickCommands => {
                self.render_settings_quick_commands(cx).into_any_element()
            }
            SettingsCategory::SkillsMcp => self.render_settings_skills_mcp(cx).into_any_element(),
            SettingsCategory::Shortcuts => {
                self.render_settings_shortcuts(&search_query).into_any_element()
            }
        };

        div()
            .flex()
            .flex_1()
            .min_w_0()
            .min_h_0()
            .size_full()
            .bg(p.bg_canvas)
            // Left settings navigation column (240px, full-height vertical border reaching y = 0)
            .child(
                div()
                    .flex()
                    .flex_col()
                    .w(px(240.0))
                    .min_w(px(240.0))
                    .h_full()
                    .bg(p.bg_sidebar)
                    .border_r_1()
                    .border_color(p.border)
                    // Top 36px traffic-light-safe header with Back button
                    .child(
                        div()
                            .id("set-left-hdr")
                            .flex()
                            .items_center()
                            .justify_between()
                            .h(px(TITLEBAR_HEIGHT))
                            .min_h(px(TITLEBAR_HEIGHT))
                            .pl(px(76.0))
                            .pr_2p5()
                            .border_b_1()
                            .border_color(p.border)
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
                                    .child(ui_icon(UiIcon::Settings, 14.0, p.text_primary))
                                    .child(
                                        div()
                                            .text_size(crate::theme::ui_px(12.5))
                                            .font_weight(FontWeight::SEMIBOLD)
                                            .text_color(p.text_primary)
                                            .child("设置"),
                                    ),
                            )
                            .child(
                                div()
                                    .id("btn-settings-back")
                                    .flex()
                                    .items_center()
                                    .gap_1()
                                    .px_2()
                                    .py(px(3.0))
                                    .rounded(px(5.0))
                                    .bg(p.bg_elevated)
                                    .border_1()
                                    .border_color(p.border)
                                    .cursor(CursorStyle::PointingHand)
                                    .tooltip(ui_tooltip("返回工作区", "Esc", p))
                                    .text_size(crate::theme::ui_px(11.0))
                                    .text_color(p.text_secondary)
                                    .hover(move |s| s.bg(p.bg_hover).text_color(p.text_primary))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| {
                                            app.close_settings(cx);
                                            cx.stop_propagation();
                                        }),
                                    )
                                    .child(ui_icon(UiIcon::ArrowLeft, 12.0, p.text_secondary))
                                    .child("返回"),
                            ),
                    )
                    .child(
                        div()
                            .px_2()
                            .pt_2p5()
                            .pb_1()
                            .child({
                                let search_focused =
                                    self.settings_search_input.read(cx).is_focused(window);
                                div()
                                    .flex()
                                    .items_center()
                                    .h(crate::theme::ui_search_h())
                                    .min_h(crate::theme::ui_search_h())
                                    .flex_shrink_0()
                                    .gap_1p5()
                                    .px_2p5()
                                    .rounded(px(6.0))
                                    .bg(p.bg_canvas)
                                    .border_1()
                                    .border_color(if search_focused { p.accent } else { p.border })
                                    .child(ui_icon(UiIcon::Search, 13.0, p.text_muted))
                                    .child(
                                        div()
                                            .flex_1()
                                            .min_w_0()
                                            .child(self.settings_search_input.clone()),
                                    )
                            }),
                    )
                    .child(nav_list),
            )
            // Right settings column with aligned 36px top header + horizontally centered content!
            .child(
                div()
                    .flex()
                    .flex_col()
                    .flex_1()
                    .min_w_0()
                    .min_h_0()
                    .h_full()
                    .bg(p.bg_canvas)
                    .child(
                        div()
                            .id("set-right-hdr")
                            .flex()
                            .items_center()
                            .justify_between()
                            .h(px(TITLEBAR_HEIGHT))
                            .min_h(px(TITLEBAR_HEIGHT))
                            .px_4()
                            .bg(p.bg_sidebar)
                            .border_b_1()
                            .border_color(p.border)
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
                                    .text_size(crate::theme::ui_px(12.5))
                                    .font_weight(FontWeight::MEDIUM)
                                    .text_color(p.text_primary)
                                    .child(active_cat_label),
                            )
                            .child(
                                div()
                                    .id("btn-settings-close-top")
                                    .flex()
                                    .items_center()
                                    .justify_center()
                                    .w(px(24.0))
                                    .h(px(24.0))
                                    .rounded(px(5.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .hover(move |s| s.bg(p.bg_hover))
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(|app, _, _, cx| {
                                            app.close_settings(cx);
                                            cx.stop_propagation();
                                        }),
                                    )
                                    .child(ui_icon(UiIcon::X, 14.0, p.text_muted)),
                            ),
                    )
                    .child(
                        div()
                            .id("settings-content-scroll")
                            .flex()
                            .flex_col()
                            .items_center()
                            .flex_1()
                            .min_w_0()
                            .min_h_0()
                            .h_full()
                            .overflow_y_scroll()
                            .px_8()
                            .py_6()
                            .child(
                                div()
                                    .w_full()
                                    .min_w_0()
                                    .max_w(px(680.0))
                                    .child(content_panel),
                            ),
                    ),
            )
    }

    fn ensure_settings_loaded(&self, config_path: &Path, cx: &mut Context<Self>) {
        let need_init = {
            let st = cx.default_global::<SettingsLocalState>();
            st.loaded_from.as_deref() != Some(config_path)
        };
        if !need_init {
            return;
        }
        let form = load_hive_config_form(config_path);
        let pal = self.palette;
        let model_val = form.model.clone();
        let font_val = self.prefs.terminal_font_family.clone();
        let model_input = cx.new(|cx| {
            TextField::new("留空继承默认模型 (如 gemini-4-neon-high / gpt-5.4)", pal, cx)
                .with_initial_value(model_val)
        });
        cx.subscribe(&model_input, |_, _, ev: &TextFieldEvent, cx| {
            if matches!(ev, TextFieldEvent::Changed(_)) {
                cx.notify();
            }
        })
        .detach();
        let font_input = cx.new(|cx| {
            TextField::new("等宽字体名称 (如 Menlo / Monaco / JetBrains Mono)", pal, cx)
                .with_initial_value(font_val)
        });
        let st = cx.default_global::<SettingsLocalState>();
        st.loaded_from = Some(config_path.to_path_buf());
        st.form = form;
        st.model_input = Some(model_input);
        st.font_input = Some(font_input);
    }

    fn trigger_mcp_probe(&self, cx: &mut Context<Self>) {
        cx.default_global::<SettingsLocalState>().mcp_probing = true;
        cx.spawn(async move |_this, cx| {
            let snap = cx
                .background_executor()
                .spawn(async move { probe_local_cli_and_mcp() })
                .await;
            let _ = cx.update(|cx| {
                let st = cx.default_global::<SettingsLocalState>();
                st.mcp = Some(snap);
                st.mcp_probing = false;
                cx.refresh_windows();
            });
        })
        .detach();
    }

    fn render_settings_appearance(&self, cx: &mut Context<Self>) -> gpui::Div {
        let p = self.palette;
        let cur_theme = self.prefs.theme;
        let cur_ui_size = self.prefs.ui_font_size;
        let cur_font = self.prefs.terminal_font_family.clone();
        let cur_term_size = self.prefs.terminal_font_size;
        let cur_weight = self.prefs.terminal_font_weight;
        let cur_lh = self.prefs.terminal_line_height;
        let font_input = cx.default_global::<SettingsLocalState>().font_input.clone();

        let mut theme_cards = div().w_full().min_w_0().flex().flex_wrap().gap_2p5();
        for (idx, &tid) in ThemeId::ALL.iter().enumerate() {
            let preview = tid.resolve(gpui::WindowAppearance::Dark);
            let light_preview = tid.resolve(gpui::WindowAppearance::Light);
            let active = cur_theme == tid;
            theme_cards = theme_cards.child(
                div()
                    .id(("set-theme-card", idx))
                    .w(px(210.0))
                    .p_2p5()
                    .rounded(px(8.0))
                    .overflow_hidden()
                    .cursor(CursorStyle::PointingHand)
                    .bg(if active { p.accent_bg } else { p.bg_sidebar })
                    .border_1()
                    .border_color(if active { p.accent } else { p.border })
                    .hover(move |s| s.border_color(p.accent))
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(move |app, _, window, cx| {
                            app.set_theme(tid, window, cx);
                        }),
                    )
                    .flex()
                    .flex_col()
                    .gap_2()
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .justify_between()
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(12.0))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .text_color(p.text_primary)
                                    .child(tid.display_name()),
                            )
                            .when(active, |this| {
                                this.child(
                                    div()
                                        .px_1p5()
                                        .py(px(1.0))
                                        .rounded(px(4.0))
                                        .bg(p.accent)
                                        .text_color(p.bg_canvas)
                                        .text_size(crate::theme::ui_px(9.5))
                                        .child("当前"),
                                )
                            }),
                    )
                    // Visual mini-preview strip of canvas + sidebar + accent + terminal ANSI colors
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .gap_1()
                            .p_1p5()
                            .rounded(px(6.0))
                            .bg(if tid == ThemeId::System {
                                light_preview.bg_canvas
                            } else {
                                preview.bg_canvas
                            })
                            .border_1()
                            .border_color(preview.border_strong)
                            .child(color_chip(preview.bg_sidebar, preview.border_strong))
                            .child(color_chip(preview.bg_canvas, preview.border_strong))
                            .child(color_chip(preview.accent, preview.border_strong))
                            .child(color_chip(preview.ansi[1], preview.border_strong))
                            .child(color_chip(preview.ansi[2], preview.border_strong))
                            .child(color_chip(preview.ansi[3], preview.border_strong))
                            .child(color_chip(preview.ansi[4], preview.border_strong)),
                    ),
            );
        }

        let ui_presets: &[(f32, &'static str)] = &[
            (13.0, "紧凑 13px"),
            (14.0, "标准 14px (默认)"),
            (15.0, "舒适 15px"),
            (16.0, "大号 16px"),
        ];
        let ui_zoom_pct = ((cur_ui_size / 14.0) * 100.0).round() as i32;

        let mut preset_fonts: Vec<&'static str> =
            vec!["JetBrains Mono", "Menlo", "Monaco", "Courier New"];
        let user_font_dirs: Vec<std::path::PathBuf> = [
            Some(std::path::PathBuf::from("/Library/Fonts")),
            std::env::var("HOME")
                .ok()
                .map(|h| std::path::PathBuf::from(h).join("Library/Fonts")),
        ]
        .into_iter()
        .flatten()
        .collect();
        for (display, needle) in [
            ("Fira Code", "firacode"),
            ("MesloLGS NF", "meslolgs"),
            ("Cascadia Mono", "cascadia"),
        ] {
            let installed = user_font_dirs.iter().any(|dir| {
                std::fs::read_dir(dir)
                    .ok()
                    .into_iter()
                    .flatten()
                    .flatten()
                    .any(|e| {
                        e.file_name()
                            .to_string_lossy()
                            .to_ascii_lowercase()
                            .replace([' ', '-', '_'], "")
                            .contains(needle)
                    })
            });
            if installed || cur_font.eq_ignore_ascii_case(display) {
                preset_fonts.push(display);
            }
        }
        let mut font_chips = div().flex().flex_wrap().gap_1p5();
        for (i, &fname) in preset_fonts.iter().enumerate() {
            let active = cur_font.eq_ignore_ascii_case(fname);
            let f_str = fname.to_string();
            let font_input_sync = font_input.clone();
            font_chips = font_chips.child(
                div()
                    .id(("set-app-font-chip", i))
                    .px_2p5()
                    .py_1()
                    .rounded(px(5.0))
                    .cursor(CursorStyle::PointingHand)
                    .bg(if active { p.accent_bg } else { p.bg_canvas })
                    .border_1()
                    .border_color(if active { p.accent } else { p.border })
                    .text_size(crate::theme::ui_px(11.5))
                    .text_color(if active { p.accent } else { p.text_primary })
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(move |app, _, _, cx| {
                            app.prefs.terminal_font_family = f_str.clone();
                            app.apply_terminal_font_prefs(cx);
                            if let Some(inp) = &font_input_sync {
                                inp.update(cx, |f, cx| f.set_text(f_str.clone(), cx));
                            }
                            app.set_toast(format!("已切换终端字体: {f_str}"), false, cx);
                        }),
                    )
                    .child(fname),
            );
        }

        let weight_presets: &[(u16, &'static str)] = &[
            (400, "常规 400 (默认)"),
            (500, "适中 500"),
            (600, "加粗 600"),
        ];
        let lh_presets: &[(f32, &'static str)] = &[
            (1.15, "1.15 紧凑"),
            (1.25, "1.25 标准"),
            (1.35, "1.35 宽松"),
            (1.45, "1.45 舒适"),
        ];
        let preview_weight = match cur_weight {
            w if w < 450 => FontWeight::NORMAL,
            w if w >= 550 => FontWeight::SEMIBOLD,
            _ => FontWeight::MEDIUM,
        };

        div()
            .flex()
            .flex_col()
            .gap_5()
            .child(section_header(
                "外观、文字大小与终端视觉",
                "一站式配置主题配色、左右侧边栏与全局界面字号、中间原生智能体 CLI 字体外观及工作区显示。",
                p,
            ))
            // 1. Themes
            .child(theme_cards)
            // 2. Interface & sidebars text size
            .child(
                settings_card(
                    "界面与左右面板文字大小",
                    "同步调节左侧项目树、右侧文件与历史面板、顶部标签栏及设置页的全局文字大小（默认 14px · 100%）。",
                    p,
                )
                .child(
                    div()
                        .flex()
                        .items_center()
                        .justify_between()
                        .flex_wrap()
                        .gap_2()
                        .child(
                            div().flex().items_center().gap_1p5().flex_wrap().children(
                                ui_presets.iter().enumerate().map(|(i, &(sz, label))| {
                                    let active = (cur_ui_size - sz).abs() < 0.05;
                                    div()
                                        .id(("set-ui-size-pre", i))
                                        .px_2p5()
                                        .py_1()
                                        .rounded(px(5.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .bg(if active { p.accent_bg } else { p.bg_canvas })
                                        .border_1()
                                        .border_color(if active { p.accent } else { p.border })
                                        .text_size(crate::theme::ui_px(11.0))
                                        .text_color(if active {
                                            p.accent
                                        } else {
                                            p.text_secondary
                                        })
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, _, cx| {
                                                app.set_ui_font_size(sz, cx);
                                            }),
                                        )
                                        .child(label)
                                }),
                            ),
                        )
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .gap_1p5()
                                .child(stepper_btn(
                                    "set-ui-size-dec",
                                    "−",
                                    p,
                                    cx.listener(|app, _, _, cx| {
                                        app.set_ui_font_size(app.prefs.ui_font_size - 0.5, cx);
                                    }),
                                ))
                                .child(
                                    div()
                                        .min_w(px(84.0))
                                        .text_center()
                                        .text_size(crate::theme::ui_px(11.5))
                                        .font_weight(FontWeight::SEMIBOLD)
                                        .text_color(p.text_primary)
                                        .child(format!("{cur_ui_size:.1}px · {ui_zoom_pct}%")),
                                )
                                .child(stepper_btn(
                                    "set-ui-size-inc",
                                    "+",
                                    p,
                                    cx.listener(|app, _, _, cx| {
                                        app.set_ui_font_size(app.prefs.ui_font_size + 0.5, cx);
                                    }),
                                ))
                                .child(
                                    div()
                                        .id("set-ui-size-reset")
                                        .px_2()
                                        .py_1()
                                        .rounded(px(5.0))
                                        .bg(p.bg_canvas)
                                        .border_1()
                                        .border_color(p.border)
                                        .cursor(CursorStyle::PointingHand)
                                        .text_size(crate::theme::ui_px(10.5))
                                        .text_color(p.text_secondary)
                                        .hover(move |s| s.bg(p.bg_hover))
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(|app, _, _, cx| {
                                                app.set_ui_font_size(14.0, cx);
                                            }),
                                        )
                                        .child("重置"),
                                ),
                        ),
                ),
            )
            // 3. Agent CLI & Terminal font appearance (unified inside Appearance!)
            .child(
                settings_card(
                    "智能体 CLI 与终端字体外观",
                    "调整中间原生智能体 CLI 与 Shell 终端的等宽字体、字号（默认 14px）、字重与行高，所有已打开终端实时热生效。",
                    p,
                )
                .child(font_chips)
                .when_some(font_input.clone(), |this, inp| {
                    let inp_apply = inp.clone();
                    this.child(
                        div()
                            .w_full()
                            .min_w_0()
                            .flex()
                            .items_center()
                            .gap_2()
                            .pt_1()
                            .child(div().flex_1().min_w_0().child(inp))
                            .child(
                                div()
                                    .id("set-app-font-apply")
                                    .flex_shrink_0()
                                    .px_3()
                                    .py_1()
                                    .rounded(px(6.0))
                                    .bg(p.accent)
                                    .text_color(p.bg_canvas)
                                    .text_size(crate::theme::ui_px(11.5))
                                    .cursor(CursorStyle::PointingHand)
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            let f = inp_apply.read(cx).text().trim().to_string();
                                            if !f.is_empty() {
                                                app.prefs.terminal_font_family = f.clone();
                                                app.apply_terminal_font_prefs(cx);
                                                app.set_toast(
                                                    format!("已应用终端字体: {f}"),
                                                    false,
                                                    cx,
                                                );
                                            }
                                        }),
                                    )
                                    .child("应用字体"),
                            ),
                    )
                })
                .child(
                    div()
                        .pt_1p5()
                        .flex()
                        .items_center()
                        .justify_between()
                        .flex_wrap()
                        .gap_2()
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .gap_2()
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(11.5))
                                        .text_color(p.text_secondary)
                                        .child("终端字号"),
                                )
                                .child(stepper_btn(
                                    "set-fsize-dec",
                                    "−",
                                    p,
                                    cx.listener(|app, _, _, cx| {
                                        let next = (app.prefs.terminal_font_size - 1.0).max(10.0);
                                        app.set_terminal_font_size(next, cx);
                                    }),
                                ))
                                .child(
                                    div()
                                        .w(px(54.0))
                                        .text_center()
                                        .font_weight(FontWeight::SEMIBOLD)
                                        .text_color(p.text_primary)
                                        .child(format!("{:.0} px", cur_term_size)),
                                )
                                .child(stepper_btn(
                                    "set-fsize-inc",
                                    "+",
                                    p,
                                    cx.listener(|app, _, _, cx| {
                                        let next = (app.prefs.terminal_font_size + 1.0).min(24.0);
                                        app.set_terminal_font_size(next, cx);
                                    }),
                                )),
                        )
                        .child({
                            let font_input_reset = font_input.clone();
                            div()
                                .id("set-fsize-reset")
                                .px_2()
                                .py_1()
                                .rounded(px(5.0))
                                .bg(p.bg_canvas)
                                .border_1()
                                .border_color(p.border)
                                .cursor(CursorStyle::PointingHand)
                                .text_size(crate::theme::ui_px(10.5))
                                .text_color(p.text_secondary)
                                .hover(move |s| s.bg(p.bg_hover))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(move |app, _, _, cx| {
                                        app.prefs.terminal_font_family =
                                            "JetBrains Mono".to_string();
                                        app.prefs.terminal_font_size = 14.0;
                                        app.prefs.terminal_font_weight = 400;
                                        app.prefs.terminal_line_height = 1.25;
                                        app.apply_terminal_font_prefs(cx);
                                        if let Some(inp) = &font_input_reset {
                                            inp.update(cx, |f, cx| {
                                                f.set_text("JetBrains Mono".to_string(), cx)
                                            });
                                        }
                                    }),
                                )
                                .child("恢复默认 (JetBrains Mono 14px)")
                        }),
                )
                .child(
                    div()
                        .pt_1()
                        .flex()
                        .items_center()
                        .justify_between()
                        .flex_wrap()
                        .gap_2()
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .gap_1()
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(11.0))
                                        .text_color(p.text_muted)
                                        .mr_1()
                                        .child("字重"),
                                )
                                .children(weight_presets.iter().enumerate().map(|(i, &(w, lbl))| {
                                    let active = cur_weight == w;
                                    div()
                                        .id(("set-term-weight", i))
                                        .px_2()
                                        .py(px(3.0))
                                        .rounded(px(5.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .bg(if active { p.accent_bg } else { p.bg_canvas })
                                        .border_1()
                                        .border_color(if active { p.accent } else { p.border })
                                        .text_size(crate::theme::ui_px(10.5))
                                        .text_color(if active {
                                            p.accent
                                        } else {
                                            p.text_secondary
                                        })
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, _, cx| {
                                                app.prefs.terminal_font_weight = w;
                                                app.apply_terminal_font_prefs(cx);
                                            }),
                                        )
                                        .child(lbl)
                                })),
                        )
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .gap_1()
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(11.0))
                                        .text_color(p.text_muted)
                                        .mr_1()
                                        .child("行高"),
                                )
                                .children(lh_presets.iter().enumerate().map(|(i, &(lh, lbl))| {
                                    let active = (cur_lh - lh).abs() < 0.02;
                                    div()
                                        .id(("set-term-lh", i))
                                        .px_2()
                                        .py(px(3.0))
                                        .rounded(px(5.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .bg(if active { p.accent_bg } else { p.bg_canvas })
                                        .border_1()
                                        .border_color(if active { p.accent } else { p.border })
                                        .text_size(crate::theme::ui_px(10.5))
                                        .text_color(if active {
                                            p.accent
                                        } else {
                                            p.text_secondary
                                        })
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, _, cx| {
                                                app.prefs.terminal_line_height = lh;
                                                app.apply_terminal_font_prefs(cx);
                                            }),
                                        )
                                        .child(lbl)
                                })),
                        ),
                )
                .child(
                    div()
                        .mt_1()
                        .w_full()
                        .min_w_0()
                        .overflow_hidden()
                        .truncate()
                        .p_2p5()
                        .rounded(px(6.0))
                        .bg(p.term_bg)
                        .border_1()
                        .border_color(p.border_strong)
                        .font_family(SharedString::from(cur_font))
                        .font_weight(preview_weight)
                        .text_size(px(cur_term_size))
                        .text_color(p.term_fg)
                        .child("$ hive status --session hs_demo  # ◉ @coord ready · 中文对齐预览"),
                ),
            )
            // 4. Markdown reading width & code/source editor word-wrap settings
            .child(
                settings_card(
                    "编辑器与阅读视图",
                    "配置 Markdown 阅读模式的版心宽度（默认随中间面板自适应），以及代码和 Markdown 源码模式是否默认自动折行。",
                    p,
                )
                .child(
                    div()
                        .flex()
                        .flex_col()
                        .gap_1p5()
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(11.5))
                                .font_weight(FontWeight::MEDIUM)
                                .text_color(p.text_secondary)
                                .child("Markdown 阅读版心宽度"),
                        )
                        .child(
                            div().flex().items_center().gap_1p5().flex_wrap().children(
                                crate::theme::MarkdownContentWidth::ALL
                                    .iter()
                                    .enumerate()
                                    .map(|(i, &mode)| {
                                        let active = self.prefs.markdown_content_width == mode;
                                        div()
                                            .id(("set-md-width", i))
                                            .px_2p5()
                                            .py_1()
                                            .rounded(px(5.0))
                                            .cursor(CursorStyle::PointingHand)
                                            .bg(if active { p.accent_bg } else { p.bg_canvas })
                                            .border_1()
                                            .border_color(if active { p.accent } else { p.border })
                                            .text_size(crate::theme::ui_px(11.0))
                                            .text_color(if active {
                                                p.accent
                                            } else {
                                                p.text_secondary
                                            })
                                            .hover(move |s| s.border_color(p.accent))
                                            .on_mouse_down(
                                                MouseButton::Left,
                                                cx.listener(move |app, _, _, cx| {
                                                    app.set_markdown_content_width(mode, cx);
                                                }),
                                            )
                                            .child(mode.display_name())
                                    }),
                            ),
                        ),
                )
                .child(
                    div()
                        .pt_1p5()
                        .child(setting_toggle_row(
                            "set-toggle-editor-word-wrap",
                            "代码与 Markdown 源码自动折行（默认开启）",
                            "开启后长行随编辑器宽度自动折行且不出现多余横向滚动；关闭后单行展示且横向滚动严格限制至最长行末尾。",
                            self.prefs.editor_word_wrap,
                            p,
                            cx.listener(|app, _, _, cx| {
                                let next = !app.prefs.editor_word_wrap;
                                app.set_editor_word_wrap(next, cx);
                            }),
                        )),
                ),
            )
            // 5. Window, sidebars & status bar toggles
            .child(
                div()
                    .flex()
                    .flex_col()
                    .gap_2()
                    .child(setting_toggle_row(
                        "set-toggle-statusbar",
                        "显示底部全局状态栏 (24px)",
                        "实时展示 hived 连接态、活跃角色、Git 变更、本地监听端口与大模型周额度。",
                        self.prefs.show_statusbar,
                        p,
                        cx.listener(|app, _, _, cx| {
                            app.toggle_statusbar(cx);
                        }),
                    ))
                    .child(setting_toggle_row(
                        "set-toggle-hidden-files",
                        "文件资源管理器默认显示隐藏文件",
                        "在右栏 Explorer 文件树中显示以 `.` 开头的隐藏配置文件。",
                        self.show_hidden_files,
                        p,
                        cx.listener(|app, _, _, cx| {
                            app.show_hidden_files = !app.show_hidden_files;
                            app.refresh_git_context_now(cx);
                        }),
                    )),
            )
    }

    fn render_settings_terminal(&self, cx: &mut Context<Self>) -> gpui::Div {
        let p = self.palette;
        let cur_font = self.prefs.terminal_font_family.clone();
        let cur_size = self.prefs.terminal_font_size;
        let cur_weight = self.prefs.terminal_font_weight;
        let cur_lh = self.prefs.terminal_line_height;
        let cur_sleep = self.prefs.idle_terminal_sleep_mins;

        let sleep_presets: &[(u32, &'static str)] = &[
            (0, "常驻保活 (推荐)"),
            (30, "30 分钟"),
            (60, "60 分钟"),
            (120, "120 分钟"),
        ];

        div()
            .flex()
            .flex_col()
            .gap_5()
            .child(section_header(
                "终端行为与会话保活",
                "管理智能体 CLI 与 Shell 终端的运行期保活、空闲休眠回收及快捷交互策略。",
                p,
            ))
            // Quick link card pointing to unified Appearance typography settings
            .child(
                div()
                    .w_full()
                    .min_w_0()
                    .overflow_hidden()
                    .flex()
                    .items_center()
                    .justify_between()
                    .gap_3()
                    .p_3()
                    .rounded(px(8.0))
                    .bg(p.bg_sidebar)
                    .border_1()
                    .border_color(p.border)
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
                                    .text_size(crate::theme::ui_px(12.0))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .text_color(p.text_primary)
                                    .child("终端字体、字号与界面缩放已整合至「外观」设置"),
                            )
                            .child(
                                div()
                                    .w_full()
                                    .min_w_0()
                                    .text_size(crate::theme::ui_px(11.0))
                                    .text_color(p.text_muted)
                                    .child(format!(
                                        "当前终端：{cur_font} · {:.0}px · 字重 {cur_weight} · 行高 {cur_lh:.2}",
                                        cur_size
                                    )),
                            ),
                    )
                    .child(
                        div()
                            .id("set-term-goto-appearance")
                            .px_2p5()
                            .py_1()
                            .rounded(px(6.0))
                            .bg(p.accent_bg)
                            .border_1()
                            .border_color(p.accent)
                            .cursor(CursorStyle::PointingHand)
                            .text_size(crate::theme::ui_px(11.0))
                            .font_weight(FontWeight::MEDIUM)
                            .text_color(p.accent)
                            .flex_shrink_0()
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.settings_category = SettingsCategory::Appearance;
                                    cx.notify();
                                }),
                            )
                            .child("前往外观调整 →"),
                    ),
            )
            // Idle terminal auto-sleep
            .child(
                settings_card(
                    "空闲 Shell 终端休眠（分钟）",
                    "打开的智能体会话标签在运行期始终常驻保活以完整保留实时上下文与屏幕历史；普通 Shell 终端默认常驻（设为 0 即常驻保活），设为非 0 时后台空闲超时将保存屏幕历史快照后休眠。",
                    p,
                )
                .child(
                    div()
                        .flex()
                        .items_center()
                        .justify_between()
                        .flex_wrap()
                        .gap_2()
                        .child(
                            div().flex().flex_wrap().items_center().gap_1p5().children(
                                sleep_presets.iter().enumerate().map(|(i, &(mins, label))| {
                                    let active = cur_sleep == mins;
                                    div()
                                        .id(("set-sleep-pre", i))
                                        .px_2p5()
                                        .py_1()
                                        .rounded(px(5.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .bg(if active { p.accent_bg } else { p.bg_canvas })
                                        .border_1()
                                        .border_color(if active { p.accent } else { p.border })
                                        .text_size(crate::theme::ui_px(11.0))
                                        .text_color(if active {
                                            p.accent
                                        } else {
                                            p.text_secondary
                                        })
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, _, cx| {
                                                app.set_idle_terminal_sleep_mins(mins, cx);
                                                cx.default_global::<SettingsLocalState>()
                                                    .form
                                                    .idle_terminal_sleep_mins = mins;
                                            }),
                                        )
                                        .child(label)
                                }),
                            ),
                        )
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .gap_1p5()
                                .child(stepper_btn(
                                    "set-sleep-dec",
                                    "−5",
                                    p,
                                    cx.listener(|app, _, _, cx| {
                                        let next = app.prefs.idle_terminal_sleep_mins.saturating_sub(5);
                                        app.set_idle_terminal_sleep_mins(next, cx);
                                        cx.default_global::<SettingsLocalState>()
                                            .form
                                            .idle_terminal_sleep_mins = next;
                                    }),
                                ))
                                .child(
                                    div()
                                        .w(px(64.0))
                                        .text_center()
                                        .text_size(crate::theme::ui_px(11.5))
                                        .text_color(p.text_primary)
                                        .child(if cur_sleep == 0 {
                                            "常驻保活".to_string()
                                        } else {
                                            format!("{cur_sleep} 分钟")
                                        }),
                                )
                                .child(stepper_btn(
                                    "set-sleep-inc",
                                    "+5",
                                    p,
                                    cx.listener(|app, _, _, cx| {
                                        let next = (app.prefs.idle_terminal_sleep_mins + 5).min(240);
                                        app.set_idle_terminal_sleep_mins(next, cx);
                                        cx.default_global::<SettingsLocalState>()
                                            .form
                                            .idle_terminal_sleep_mins = next;
                                    }),
                                )),
                        ),
                ),
            )
    }

    fn render_settings_agents(&self, config_path: &Path, cx: &mut Context<Self>) -> gpui::Div {
        let p = self.palette;
        let home_dir = std::env::var("HOME")
            .map(PathBuf::from)
            .unwrap_or_else(|_| PathBuf::from("."));
        let all_agents = discover_all_agents(&self.prefs, &home_dir);
        let installed_agents: Vec<_> = all_agents.iter().filter(|a| a.installed).cloned().collect();
        let uninstalled_agents: Vec<_> =
            all_agents.iter().filter(|a| !a.installed).cloned().collect();

        let (form, model_input) = {
            let st = cx.default_global::<SettingsLocalState>();
            (st.form.clone(), st.model_input.clone())
        };
        let cfg_path_display = config_path.to_string_lossy().to_string();
        let cfg_path_save = config_path.to_path_buf();
        let cfg_path_reload = config_path.to_path_buf();
        let model_input_save = model_input.clone();

        let global_perm = self.prefs.global_agent_permission.clone();
        let enable_os_notif = self.prefs.enable_os_notifications;
        let enable_notif_sound = self.prefs.enable_notification_sound;
        let suppress_focused_notif = self.prefs.suppress_notifications_when_focused;
        let expanded_agent = self.expanded_agent_setting.clone();
        let show_uninstalled = self.show_uninstalled_agents;

        // Build per-agent interactive management list
        let mut installed_cards = div().flex().flex_col().gap_2();
        for (idx, ag) in installed_agents.iter().enumerate() {
            let aid = ag.id.to_string();
            let is_exp = expanded_agent.as_deref() == Some(ag.id);
            let is_enabled = ag.enabled;
            let path_display = ag
                .resolved_path
                .clone()
                .unwrap_or_else(|| ag.detect_cmd.to_string());
            let aid_toggle_enable = aid.clone();
            let aid_toggle_expand = aid.clone();

            let mut card = div()
                .w_full()
                .min_w_0()
                .flex()
                .flex_col()
                .rounded(px(7.0))
                .bg(p.bg_canvas)
                .border_1()
                .border_color(if is_exp { p.accent } else { p.border })
                .overflow_hidden()
                .child(
                    div()
                        .flex()
                        .items_center()
                        .justify_between()
                        .gap_2()
                        .px_3()
                        .py_2()
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .gap_2()
                                .min_w_0()
                                .flex_1()
                                .child(
                                    div()
                                        .w(px(28.0))
                                        .h(px(28.0))
                                        .rounded(px(6.0))
                                        .flex_shrink_0()
                                        .flex()
                                        .items_center()
                                        .justify_center()
                                        .bg(p.bg_sidebar)
                                        .border_1()
                                        .border_color(p.border)
                                        .child(agent_brand_icon(
                                            ag.id,
                                            17.0,
                                            if is_enabled {
                                                p.text_primary
                                            } else {
                                                p.text_muted
                                            },
                                        )),
                                )
                                .child(
                                    div()
                                        .flex()
                                        .flex_col()
                                        .min_w_0()
                                        .flex_1()
                                        .gap(px(2.0))
                                        .child(
                                            div()
                                                .flex()
                                                .flex_wrap()
                                                .items_center()
                                                .min_w_0()
                                                .gap_1p5()
                                                .child(
                                                    div()
                                                        .flex_shrink_0()
                                                        .text_size(crate::theme::ui_px(12.5))
                                                        .font_weight(FontWeight::SEMIBOLD)
                                                        .text_color(if is_enabled {
                                                            p.text_primary
                                                        } else {
                                                            p.text_muted
                                                        })
                                                        .child(ag.display_name),
                                                )
                                                .child(
                                                    div()
                                                        .flex_shrink_0()
                                                        .px_1()
                                                        .py(px(1.0))
                                                        .rounded(px(4.0))
                                                        .bg(p.bg_sidebar)
                                                        .font_family(SharedString::from("Menlo"))
                                                        .text_size(crate::theme::ui_px(9.5))
                                                        .text_color(p.text_secondary)
                                                        .child(ag.detect_cmd),
                                                )
                                                .when_some(ag.account.clone(), |this, acc| {
                                                    this.child(
                                                        div()
                                                            .min_w_0()
                                                            .max_w(px(220.0))
                                                            .px_1p5()
                                                            .py(px(1.0))
                                                            .rounded(px(4.0))
                                                            .bg(p.accent_bg)
                                                            .text_size(crate::theme::ui_px(9.5))
                                                            .text_color(p.accent)
                                                            .truncate()
                                                            .child(acc),
                                                    )
                                                }),
                                        )
                                        .child(
                                            div()
                                                .font_family(SharedString::from("Menlo"))
                                                .text_size(crate::theme::ui_px(10.0))
                                                .text_color(p.text_muted)
                                                .truncate()
                                                .child(path_display),
                                        ),
                                ),
                        )
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .gap_1p5()
                                .flex_shrink_0()
                                .child(
                                    div()
                                        .id(("set-ag-en", idx))
                                        .px_2()
                                        .py(px(3.0))
                                        .rounded(px(5.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .tooltip(ui_tooltip(
                                            if is_enabled {
                                                "点击禁用此智能体"
                                            } else {
                                                "点击启用此智能体"
                                            },
                                            "",
                                            p,
                                        ))
                                        .bg(if is_enabled {
                                            p.success_bg
                                        } else {
                                            p.bg_sidebar
                                        })
                                        .border_1()
                                        .border_color(if is_enabled {
                                            p.success
                                        } else {
                                            p.border
                                        })
                                        .text_size(crate::theme::ui_px(10.5))
                                        .text_color(if is_enabled {
                                            p.success
                                        } else {
                                            p.text_muted
                                        })
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, _, cx| {
                                                let entry = app
                                                    .prefs
                                                    .agent_configs
                                                    .entry(aid_toggle_enable.clone())
                                                    .or_default();
                                                entry.disabled = !entry.disabled;
                                                app.save_prefs();
                                                cx.notify();
                                            }),
                                        )
                                        .child(if is_enabled { "已启用" } else { "已禁用" }),
                                )
                                .child(
                                    div()
                                        .id(("set-ag-cfg", idx))
                                        .flex()
                                        .items_center()
                                        .gap_1()
                                        .px_2()
                                        .py(px(3.0))
                                        .rounded(px(5.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .tooltip(ui_tooltip(
                                            "展开配置专属路径、权限模式、启动参数与环境变量",
                                            "",
                                            p,
                                        ))
                                        .bg(if is_exp {
                                            p.bg_active
                                        } else {
                                            p.bg_sidebar
                                        })
                                        .border_1()
                                        .border_color(p.border)
                                        .hover(move |s| s.bg(p.bg_hover))
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, _, cx| {
                                                if app.expanded_agent_setting.as_deref()
                                                    == Some(&aid_toggle_expand)
                                                {
                                                    app.expanded_agent_setting = None;
                                                } else {
                                                    app.expanded_agent_setting =
                                                        Some(aid_toggle_expand.clone());
                                                }
                                                cx.notify();
                                            }),
                                        )
                                        .child(ui_icon(UiIcon::Sliders, 11.5, p.text_secondary))
                                        .child(
                                            div()
                                                .text_size(crate::theme::ui_px(10.5))
                                                .text_color(p.text_secondary)
                                                .child("配置"),
                                        ),
                                ),
                        ),
                );

            if is_exp {
                let (path_in, args_in, env_in) = {
                    let cur_cfg = ag.config.clone();
                    let (p_opt, a_opt, e_opt) = {
                        let st = cx.default_global::<SettingsLocalState>();
                        (
                            st.agent_path_inputs.get(&aid).cloned(),
                            st.agent_args_inputs.get(&aid).cloned(),
                            st.agent_env_inputs.get(&aid).cloned(),
                        )
                    };
                    let p_in = p_opt.unwrap_or_else(|| {
                        let val = cur_cfg.custom_path.clone();
                        cx.new(|cx| {
                            TextField::new("自定义二进制绝对路径（留空自动感应）", p, cx)
                                .with_initial_value(val)
                        })
                    });
                    let a_in = a_opt.unwrap_or_else(|| {
                        let val = cur_cfg.extra_args.clone();
                        cx.new(|cx| {
                            TextField::new("附加启动参数（如 --model ...）", p, cx)
                                .with_initial_value(val)
                        })
                    });
                    let e_in = e_opt.unwrap_or_else(|| {
                        let val = cur_cfg.env_vars.clone();
                        cx.new(|cx| {
                            TextField::new("环境变量覆盖（每行或空格 KEY=VALUE）", p, cx)
                                .with_initial_value(val)
                        })
                    });
                    let st_mut = cx.default_global::<SettingsLocalState>();
                    st_mut.agent_path_inputs.insert(aid.clone(), p_in.clone());
                    st_mut.agent_args_inputs.insert(aid.clone(), a_in.clone());
                    st_mut.agent_env_inputs.insert(aid.clone(), e_in.clone());
                    (p_in, a_in, e_in)
                };

                let cur_perm = ag.config.permission_mode.clone();
                let aid_save = aid.clone();
                let p_in_save = path_in.clone();
                let a_in_save = args_in.clone();
                let e_in_save = env_in.clone();
                let perm_opts: &[(&str, &str)] = &[
                    ("", "继承全局"),
                    ("ask", "默认询问"),
                    ("auto", "自动编辑"),
                    ("full", "完全自主"),
                ];

                card = card.child(
                    div()
                        .flex()
                        .flex_col()
                        .gap_2()
                        .p_3()
                        .border_t_1()
                        .border_color(p.border)
                        .bg(p.bg_sidebar)
                        .child(
                            div()
                                .flex()
                                .flex_col()
                                .gap_1()
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(11.0))
                                        .font_weight(FontWeight::MEDIUM)
                                        .text_color(p.text_secondary)
                                        .child("专属权限策略覆盖"),
                                )
                                .child(
                                    div().flex().flex_wrap().gap_1p5().children(
                                        perm_opts.iter().enumerate().map(|(pi, &(val, lbl))| {
                                            let act = cur_perm == val;
                                            let aid_p = aid.clone();
                                            let val_s = val.to_string();
                                            div()
                                                .id(("set-ag-perm", idx * 10 + pi))
                                                .px_2()
                                                .py(px(3.0))
                                                .rounded(px(5.0))
                                                .cursor(CursorStyle::PointingHand)
                                                .bg(if act { p.accent_bg } else { p.bg_canvas })
                                                .border_1()
                                                .border_color(if act { p.accent } else { p.border })
                                                .text_size(crate::theme::ui_px(10.5))
                                                .text_color(if act {
                                                    p.accent
                                                } else {
                                                    p.text_secondary
                                                })
                                                .on_mouse_down(
                                                    MouseButton::Left,
                                                    cx.listener(move |app, _, _, cx| {
                                                        app.prefs
                                                            .agent_configs
                                                            .entry(aid_p.clone())
                                                            .or_default()
                                                            .permission_mode = val_s.clone();
                                                        app.save_prefs();
                                                        cx.notify();
                                                    }),
                                                )
                                                .child(lbl)
                                        }),
                                    ),
                                ),
                        )
                        .child(
                            div()
                                .flex()
                                .flex_col()
                                .gap_1()
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(11.0))
                                        .text_color(p.text_secondary)
                                        .child("自定义可执行文件路径"),
                                )
                                .child(path_in),
                        )
                        .child(
                            div()
                                .flex()
                                .flex_col()
                                .gap_1()
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(11.0))
                                        .text_color(p.text_secondary)
                                        .child("附加启动参数"),
                                )
                                .child(args_in),
                        )
                        .child(
                            div()
                                .flex()
                                .flex_col()
                                .gap_1()
                                .child(
                                    div()
                                        .text_size(crate::theme::ui_px(11.0))
                                        .text_color(p.text_secondary)
                                        .child("环境变量 (KEY=VALUE)"),
                                )
                                .child(env_in),
                        )
                        .child(
                            div()
                                .flex()
                                .items_center()
                                .justify_end()
                                .child(
                                    div()
                                        .id(("set-ag-apply", idx))
                                        .px_2p5()
                                        .py_1()
                                        .rounded(px(5.0))
                                        .bg(p.accent)
                                        .text_color(p.bg_canvas)
                                        .text_size(crate::theme::ui_px(11.0))
                                        .font_weight(FontWeight::SEMIBOLD)
                                        .cursor(CursorStyle::PointingHand)
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, _, cx| {
                                                let cp = p_in_save.read(cx).text().trim().to_string();
                                                let ea = a_in_save.read(cx).text().trim().to_string();
                                                let ev = e_in_save.read(cx).text().trim().to_string();
                                                let entry = app
                                                    .prefs
                                                    .agent_configs
                                                    .entry(aid_save.clone())
                                                    .or_insert_with(AgentUserConfig::default);
                                                entry.custom_path = cp;
                                                entry.extra_args = ea;
                                                entry.env_vars = ev;
                                                app.save_prefs();
                                                app.set_toast(
                                                    format!("已保存 {aid_save} 智能体配置"),
                                                    false,
                                                    cx,
                                                );
                                                cx.notify();
                                            }),
                                        )
                                        .child("保存智能体配置"),
                                ),
                        ),
                );
            }

            installed_cards = installed_cards.child(card);
        }

        // Collapsible uninstalled agents catalog
        let mut uninstalled_section = div()
            .flex()
            .flex_col()
            .gap_1p5()
            .child(
                div()
                    .id("set-toggle-uninstalled-agents")
                    .w_full()
                    .min_w_0()
                    .overflow_hidden()
                    .flex()
                    .items_center()
                    .justify_between()
                    .gap_2()
                    .px_2p5()
                    .py_1p5()
                    .rounded(px(6.0))
                    .bg(p.bg_canvas)
                    .border_1()
                    .border_color(p.border)
                    .cursor(CursorStyle::PointingHand)
                    .hover(move |s| s.bg(p.bg_hover))
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(|app, _, _, cx| {
                            app.show_uninstalled_agents = !app.show_uninstalled_agents;
                            cx.notify();
                        }),
                    )
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .flex_1()
                            .min_w_0()
                            .gap_1p5()
                            .child(ui_icon(
                                if show_uninstalled {
                                    UiIcon::ChevronDown
                                } else {
                                    UiIcon::ChevronRight
                                },
                                12.0,
                                p.text_muted,
                            ))
                            .child(
                                div()
                                    .min_w_0()
                                    .truncate()
                                    .text_size(crate::theme::ui_px(11.5))
                                    .font_weight(FontWeight::MEDIUM)
                                    .text_color(p.text_secondary)
                                    .child(format!(
                                        "其他受支持的智能体目录（未安装 {} 个）",
                                        uninstalled_agents.len()
                                    )),
                            ),
                    )
                    .child(
                        div()
                            .flex_shrink_0()
                            .text_size(crate::theme::ui_px(10.5))
                            .text_color(p.text_muted)
                            .child(if show_uninstalled { "收起" } else { "展开查看" }),
                    ),
            );

        if show_uninstalled {
            let mut grid = div().flex().flex_wrap().gap_1p5();
            for ag in &uninstalled_agents {
                grid = grid.child(
                    div()
                        .flex()
                        .items_center()
                        .gap_1p5()
                        .px_2p5()
                        .py_1p5()
                        .rounded(px(6.0))
                        .bg(p.bg_canvas)
                        .border_1()
                        .border_color(p.border)
                        .child(agent_brand_icon(ag.id, 14.0, p.text_muted))
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(11.5))
                                .text_color(p.text_secondary)
                                .child(ag.display_name),
                        )
                        .child(
                            div()
                                .font_family(SharedString::from("Menlo"))
                                .text_size(crate::theme::ui_px(9.5))
                                .text_color(p.text_muted)
                                .child(ag.detect_cmd),
                        ),
                );
            }
            uninstalled_section = uninstalled_section.child(grid);
        }

        div()
            .flex()
            .flex_col()
            .gap_4()
            .child(section_header(
                "智能体设置",
                "自动感应本机全部已安装的大模型 CLI，精细管理权限策略、账号、启动参数、桌面通知与 L0 宿主兜底熔断阈值。",
                p,
            ))
            // 1. Auto-discovery environment summary + Rescan PATH
            .child(
                div()
                    .w_full()
                    .min_w_0()
                    .overflow_hidden()
                    .flex()
                    .items_center()
                    .justify_between()
                    .gap_2()
                    .px_3()
                    .py_2()
                    .rounded(px(7.0))
                    .bg(p.bg_sidebar)
                    .border_1()
                    .border_color(p.border)
                    .child(
                        div()
                            .flex()
                            .flex_col()
                            .flex_1()
                            .min_w_0()
                            .gap(px(2.0))
                            .child(
                                div()
                                    .w_full()
                                    .min_w_0()
                                    .text_size(crate::theme::ui_px(12.0))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .text_color(p.text_primary)
                                    .child(format!(
                                        "本机已自动感应 {} / {} 个大模型智能体 CLI",
                                        installed_agents.len(),
                                        AGENT_SPECS.len()
                                    )),
                            )
                            .child(
                                div()
                                    .w_full()
                                    .min_w_0()
                                    .truncate()
                                    .font_family(SharedString::from("Menlo"))
                                    .text_size(crate::theme::ui_px(10.5))
                                    .text_color(p.text_muted)
                                    .child(format!("全局编排配置: {cfg_path_display}")),
                            ),
                    )
                    .child(
                        div()
                            .id("set-ag-rescan")
                            .flex_shrink_0()
                            .flex()
                            .items_center()
                            .gap_1()
                            .px_2p5()
                            .py_1()
                            .rounded(px(5.0))
                            .bg(p.bg_canvas)
                            .border_1()
                            .border_color(p.border_strong)
                            .cursor(CursorStyle::PointingHand)
                            .tooltip(ui_tooltip("重新扫描本机 PATH 与大模型额度", "", p))
                            .hover(move |s| s.bg(p.bg_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.refresh_llm_quotas_async(cx);
                                    app.refresh_agent_history_async(cx);
                                    app.set_toast("已重新扫描本机智能体 CLI 与额度", false, cx);
                                    cx.notify();
                                }),
                            )
                            .child(ui_icon(UiIcon::RefreshCw, 12.0, p.text_secondary))
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(11.0))
                                    .text_color(p.text_primary)
                                    .child("重新扫描"),
                            ),
                    ),
            )
            // 2. Installed Agents per-agent management cards
            .child(
                settings_card(
                    "已安装的智能体",
                    "自动检测本机可执行路径与登录账户；可逐项启用/禁用，或展开配置专属权限、自定义路径、附加参数与环境变量。",
                    p,
                )
                .child(installed_cards)
                .child(uninstalled_section),
            )
            // 3. Global default agent, model, permission policy & OS notifications
            .child({
                let presets = model_presets_for_driver(&form.driver);
                let cur_model_txt = model_input
                    .as_ref()
                    .map(|i| i.read(cx).text().trim().to_string())
                    .unwrap_or_else(|| form.model.clone());
                let global_perm_opts: &[(&str, &str)] = &[
                    ("", "默认询问 (Ask)"),
                    ("auto", "自动编辑 (Auto Edit)"),
                    ("full", "完全自主 (Full Auto)"),
                ];

                settings_card(
                    "默认智能体、权限策略与桌面通知",
                    "设置新建 Session 的默认驱动（6 大一等驱动）与模型、全局默认权限策略以及智能体会话完成时的系统原生通知。",
                    p,
                )
                .child(
                    div().flex().flex_wrap().items_center().gap_1p5().children(
                        HIVE_FIRST_CLASS_DRIVERS.iter().enumerate().map(|(i, &drv_id)| {
                            let agent_info = all_agents.iter().find(|a| a.id == drv_id);
                            let display_name = agent_info
                                .map(|a| a.display_name)
                                .or_else(|| {
                                    AGENT_SPECS
                                        .iter()
                                        .find(|s| s.id == drv_id)
                                        .map(|s| s.display_name)
                                })
                                .unwrap_or(drv_id);
                            let installed = agent_info.is_some_and(|a| a.installed);
                            let active = form.driver == drv_id;
                            let drv_s = drv_id.to_string();
                            let tip_desc = if installed {
                                format!("驱动 ID: {drv_id} · 本机已安装")
                            } else {
                                format!("驱动 ID: {drv_id} · 本机 PATH 未检测到（可配置自定义路径或经远端节点调度）")
                            };
                            div()
                                .id(("set-drv", i))
                                .flex()
                                .items_center()
                                .gap_1()
                                .px_2p5()
                                .py_1()
                                .rounded(px(5.0))
                                .cursor(CursorStyle::PointingHand)
                                .bg(if active { p.accent_bg } else { p.bg_canvas })
                                .border_1()
                                .border_color(if active { p.accent } else { p.border })
                                .text_color(if active {
                                    p.accent
                                } else if installed {
                                    p.text_primary
                                } else {
                                    p.text_secondary
                                })
                                .text_size(crate::theme::ui_px(11.5))
                                .tooltip(ui_tooltip(display_name, tip_desc, p))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(move |_, _, _, cx| {
                                        cx.default_global::<SettingsLocalState>().form.driver =
                                            drv_s.clone();
                                        cx.notify();
                                    }),
                                )
                                .child(agent_brand_icon(
                                    drv_id,
                                    13.5,
                                    if active { p.accent } else { p.text_secondary },
                                ))
                                .child(display_name)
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
                .child(
                    div().flex().flex_wrap().items_center().gap_1p5().children(
                        presets.into_iter().enumerate().map(|(i, (val, label))| {
                            let is_sel = cur_model_txt == val;
                            let val_apply = val.clone();
                            let minp = model_input.clone();
                            div()
                                .id(("set-model-preset", i))
                                .px_2()
                                .py(px(3.0))
                                .rounded(px(5.0))
                                .cursor(CursorStyle::PointingHand)
                                .bg(if is_sel { p.accent_bg } else { p.bg_canvas })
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
                                        cx.default_global::<SettingsLocalState>().form.model =
                                            val_apply.clone();
                                        if let Some(inp) = &minp {
                                            inp.update(cx, |f, cx| {
                                                f.set_text(val_apply.clone(), cx);
                                            });
                                        }
                                        cx.notify();
                                    }),
                                )
                                .child(label)
                        }),
                    ),
                )
                .when_some(model_input, |this, inp| this.child(inp))
                // Global permission strategy
                .child(
                    div()
                        .flex()
                        .flex_col()
                        .gap_1()
                        .pt_2()
                        .border_t_1()
                        .border_color(p.border)
                        .child(
                            div()
                                .text_size(crate::theme::ui_px(11.5))
                                .font_weight(FontWeight::MEDIUM)
                                .text_color(p.text_secondary)
                                .child("全局默认权限模式"),
                        )
                        .child(
                            div().flex().flex_wrap().gap_1p5().children(
                                global_perm_opts.iter().enumerate().map(|(pi, &(val, lbl))| {
                                    let act = global_perm == val;
                                    let val_s = val.to_string();
                                    div()
                                        .id(("set-gperm", pi))
                                        .px_2p5()
                                        .py_1()
                                        .rounded(px(5.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .bg(if act { p.accent_bg } else { p.bg_canvas })
                                        .border_1()
                                        .border_color(if act { p.accent } else { p.border })
                                        .text_size(crate::theme::ui_px(11.0))
                                        .text_color(if act { p.accent } else { p.text_secondary })
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, _, cx| {
                                                app.prefs.global_agent_permission = val_s.clone();
                                                app.save_prefs();
                                                cx.notify();
                                            }),
                                        )
                                        .child(lbl)
                                }),
                            ),
                        ),
                )
                // System OS desktop notification controls
                .child(
                    div()
                        .w_full()
                        .min_w_0()
                        .flex()
                        .flex_wrap()
                        .items_center()
                        .justify_between()
                        .gap_2()
                        .pt_2()
                        .border_t_1()
                        .border_color(p.border)
                        .child(
                            div()
                                .flex()
                                .flex_wrap()
                                .items_center()
                                .gap_2()
                                .child(
                                    div()
                                        .id("set-toggle-os-notif")
                                        .flex()
                                        .items_center()
                                        .gap_1()
                                        .px_2p5()
                                        .py_1()
                                        .rounded(px(5.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .bg(if enable_os_notif {
                                            p.success_bg
                                        } else {
                                            p.bg_canvas
                                        })
                                        .border_1()
                                        .border_color(if enable_os_notif {
                                            p.success
                                        } else {
                                            p.border
                                        })
                                        .text_size(crate::theme::ui_px(11.0))
                                        .text_color(if enable_os_notif {
                                            p.success
                                        } else {
                                            p.text_muted
                                        })
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(|app, _, _, cx| {
                                                app.prefs.enable_os_notifications =
                                                    !app.prefs.enable_os_notifications;
                                                app.save_prefs();
                                                cx.notify();
                                            }),
                                        )
                                        .child(ui_icon(
                                            UiIcon::Bell,
                                            12.0,
                                            if enable_os_notif {
                                                p.success
                                            } else {
                                                p.text_muted
                                            },
                                        ))
                                        .child(if enable_os_notif {
                                            "系统桌面通知: 已开启"
                                        } else {
                                            "系统桌面通知: 已关闭"
                                        }),
                                )
                                .child(
                                    div()
                                        .id("set-toggle-notif-sound")
                                        .px_2()
                                        .py_1()
                                        .rounded(px(5.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .bg(if enable_notif_sound {
                                            p.accent_bg
                                        } else {
                                            p.bg_canvas
                                        })
                                        .border_1()
                                        .border_color(if enable_notif_sound {
                                            p.accent
                                        } else {
                                            p.border
                                        })
                                        .text_size(crate::theme::ui_px(11.0))
                                        .text_color(if enable_notif_sound {
                                            p.accent
                                        } else {
                                            p.text_muted
                                        })
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(|app, _, _, cx| {
                                                app.prefs.enable_notification_sound =
                                                    !app.prefs.enable_notification_sound;
                                                app.save_prefs();
                                                cx.notify();
                                            }),
                                        )
                                        .child(if enable_notif_sound {
                                            "提示音: 开"
                                        } else {
                                            "提示音: 静音"
                                        }),
                                )
                                .child(
                                    div()
                                        .id("set-toggle-notif-suppress-focused")
                                        .px_2()
                                        .py_1()
                                        .rounded(px(5.0))
                                        .cursor(CursorStyle::PointingHand)
                                        .tooltip(ui_tooltip(
                                            "焦点面板免打扰（对齐 Orca suppressWhenFocused）",
                                            "窗口处于前台且正在查看该智能体终端面板时，自动抑制冗余系统横幅与提示音",
                                            p,
                                        ))
                                        .bg(if suppress_focused_notif {
                                            p.accent_bg
                                        } else {
                                            p.bg_canvas
                                        })
                                        .border_1()
                                        .border_color(if suppress_focused_notif {
                                            p.accent
                                        } else {
                                            p.border
                                        })
                                        .text_size(crate::theme::ui_px(11.0))
                                        .text_color(if suppress_focused_notif {
                                            p.accent
                                        } else {
                                            p.text_muted
                                        })
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(|app, _, _, cx| {
                                                app.prefs.suppress_notifications_when_focused =
                                                    !app.prefs.suppress_notifications_when_focused;
                                                app.save_prefs();
                                                cx.notify();
                                            }),
                                        )
                                        .child(if suppress_focused_notif {
                                            "焦点面板免打扰: 开"
                                        } else {
                                            "焦点面板免打扰: 关"
                                        }),
                                ),
                        )
                        .child(
                            div()
                                .id("set-test-os-notif")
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
                                    cx.listener(|app, _, _, cx| {
                                        let (proj_name, sess_name, agent_label) = app
                                            .sessions
                                            .iter()
                                            .find(|s| s.id == app.active_session_id)
                                            .map(|s| {
                                                let pn = app.project_display_name(&s.repo_root);
                                                let sn = if s.name.trim().is_empty() {
                                                    s.id.clone()
                                                } else {
                                                    s.name.clone()
                                                };
                                                let ag = if !app.active_member_name.trim().is_empty()
                                                {
                                                    app.resolve_member_agent_session_label(
                                                        &s.id,
                                                        &app.active_member_name,
                                                    )
                                                } else {
                                                    "@coord".to_string()
                                                };
                                                (pn, sn, ag)
                                            })
                                            .unwrap_or_else(|| {
                                                (
                                                    "skj-hive".to_string(),
                                                    "main".to_string(),
                                                    "@coord".to_string(),
                                                )
                                            });
                                        let notif_title =
                                            crate::workspace::format_agent_notification_title(
                                                &proj_name,
                                                &sess_name,
                                                &agent_label,
                                                "已完成",
                                            );
                                        let route = if !app.active_session_id.is_empty() {
                                            Some(crate::workspace::NotificationRoute {
                                                session_id: app.active_session_id.clone(),
                                                member_name: (!app.active_member_name.is_empty())
                                                    .then(|| app.active_member_name.clone()),
                                                ..Default::default()
                                            })
                                        } else {
                                            None
                                        };
                                        send_macos_notification(
                                            &notif_title,
                                            "",
                                            "桌面通知通道正常：点击此系统通知即可唤起 Hive 并跳转至对应智能体会话。",
                                            app.prefs.enable_notification_sound,
                                            route,
                                        );
                                        app.set_toast("已发送 macOS 系统测试通知", false, cx);
                                    }),
                                )
                                .child("发送测试通知"),
                        ),
                )
            })
            // 4. L0 host resource guard thresholds
            .child(
                settings_card(
                    "宿主兜底资源熔断阈值（[limits]）",
                    "默认全为 0（不限 / 已关闭）；低内存环境可按需调高阈值以防无头子进程占满内存或系统盘。",
                    p,
                )
                .child(threshold_row(
                    "thr-turn-fp",
                    "单 Turn 物理足迹上限 (max_turn_footprint_mb)",
                    if form.max_turn_footprint_mb == 0 {
                        "不限 (0 / 已关闭)".to_string()
                    } else {
                        format!(
                            "{} MiB ({:.1} GiB)",
                            form.max_turn_footprint_mb,
                            form.max_turn_footprint_mb as f32 / 1024.0
                        )
                    },
                    p,
                    cx.listener(|_, _, _, cx| {
                        let v = &mut cx.default_global::<SettingsLocalState>().form.max_turn_footprint_mb;
                        *v = v.saturating_sub(1024);
                        cx.notify();
                    }),
                    cx.listener(|_, _, _, cx| {
                        let v = &mut cx.default_global::<SettingsLocalState>().form.max_turn_footprint_mb;
                        *v = (*v + 1024).min(65536);
                        cx.notify();
                    }),
                ))
                .child(threshold_row(
                    "thr-total-fp",
                    "全机并发 Turn 汇总上限 (max_total_turns_footprint_mb)",
                    if form.max_total_turns_footprint_mb == 0 {
                        "不限 (0 / 已关闭)".to_string()
                    } else {
                        format!(
                            "{} MiB ({:.1} GiB)",
                            form.max_total_turns_footprint_mb,
                            form.max_total_turns_footprint_mb as f32 / 1024.0
                        )
                    },
                    p,
                    cx.listener(|_, _, _, cx| {
                        let v = &mut cx.default_global::<SettingsLocalState>().form.max_total_turns_footprint_mb;
                        *v = v.saturating_sub(1024);
                        cx.notify();
                    }),
                    cx.listener(|_, _, _, cx| {
                        let v = &mut cx.default_global::<SettingsLocalState>().form.max_total_turns_footprint_mb;
                        *v = (*v + 1024).min(131072);
                        cx.notify();
                    }),
                ))
                .child(threshold_row(
                    "thr-swap",
                    "全机 Swap 压力熔断阈值 (max_system_swap_mb)",
                    if form.max_system_swap_mb == 0 {
                        "不限 (0 / 已关闭)".to_string()
                    } else {
                        format!(
                            "{} MiB ({:.1} GiB)",
                            form.max_system_swap_mb,
                            form.max_system_swap_mb as f32 / 1024.0
                        )
                    },
                    p,
                    cx.listener(|_, _, _, cx| {
                        let v = &mut cx.default_global::<SettingsLocalState>().form.max_system_swap_mb;
                        *v = v.saturating_sub(1024);
                        cx.notify();
                    }),
                    cx.listener(|_, _, _, cx| {
                        let v = &mut cx.default_global::<SettingsLocalState>().form.max_system_swap_mb;
                        *v = (*v + 1024).min(65536);
                        cx.notify();
                    }),
                ))
                .child(threshold_row(
                    "thr-disk",
                    "系统盘最低安全余量 (min_free_disk_gb)",
                    if form.min_free_disk_gb == 0 {
                        "不限 (0 / 已关闭)".to_string()
                    } else {
                        format!("{} GiB", form.min_free_disk_gb)
                    },
                    p,
                    cx.listener(|_, _, _, cx| {
                        let v = &mut cx.default_global::<SettingsLocalState>().form.min_free_disk_gb;
                        *v = v.saturating_sub(2);
                        cx.notify();
                    }),
                    cx.listener(|_, _, _, cx| {
                        let v = &mut cx.default_global::<SettingsLocalState>().form.min_free_disk_gb;
                        *v = (*v + 2).min(100);
                        cx.notify();
                    }),
                ))
                .child(
                    div()
                        .w_full()
                        .min_w_0()
                        .flex()
                        .flex_wrap()
                        .items_center()
                        .justify_end()
                        .gap_2()
                        .pt_2()
                        .child(
                            div()
                                .id("btn-cfg-reload")
                                .px_3()
                                .py_1p5()
                                .rounded(px(6.0))
                                .bg(p.bg_canvas)
                                .border_1()
                                .border_color(p.border_strong)
                                .cursor(CursorStyle::PointingHand)
                                .text_size(crate::theme::ui_px(11.5))
                                .text_color(p.text_secondary)
                                .hover(move |s| s.bg(p.bg_hover))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(move |app, _, _, cx| {
                                        let loaded = load_hive_config_form(&cfg_path_reload);
                                        let model_val = loaded.model.clone();
                                        let st = cx.default_global::<SettingsLocalState>();
                                        st.form = loaded;
                                        if let Some(inp) = st.model_input.clone() {
                                            inp.update(cx, |f, cx| f.set_text(model_val, cx));
                                        }
                                        app.set_toast("已重新加载 config.toml", false, cx);
                                        cx.notify();
                                    }),
                                )
                                .child("↻ 重新读取"),
                        )
                        .child(
                            div()
                                .id("btn-cfg-save")
                                .px_3()
                                .py_1p5()
                                .rounded(px(6.0))
                                .bg(p.accent)
                                .text_color(p.bg_canvas)
                                .font_weight(FontWeight::SEMIBOLD)
                                .cursor(CursorStyle::PointingHand)
                                .text_size(crate::theme::ui_px(11.5))
                                .on_mouse_down(
                                    MouseButton::Left,
                                    cx.listener(move |app, _, _, cx| {
                                        let model_txt = model_input_save
                                            .as_ref()
                                            .map(|i| i.read(cx).text().trim().to_string())
                                            .unwrap_or_default();
                                        let mut to_save =
                                            cx.default_global::<SettingsLocalState>().form.clone();
                                        to_save.model = model_txt;
                                        to_save.idle_terminal_sleep_mins =
                                            app.prefs.idle_terminal_sleep_mins;
                                        match save_hive_config_form(&cfg_path_save, &to_save) {
                                            Ok(()) => {
                                                cx.default_global::<SettingsLocalState>().form =
                                                    to_save;
                                                app.set_toast(
                                                    format!(
                                                        "已保存至 {}",
                                                        cfg_path_save.display()
                                                    ),
                                                    false,
                                                    cx,
                                                );
                                            }
                                            Err(err) => {
                                                app.set_toast(
                                                    format!("保存 config.toml 失败: {err}"),
                                                    true,
                                                    cx,
                                                );
                                            }
                                        }
                                    }),
                                )
                                .child("保存至 config.toml"),
                        ),
                ),
            )
    }

    fn render_settings_quick_commands(&self, cx: &mut Context<Self>) -> gpui::Div {
        let p = self.palette;
        let cmds = self.prefs.quick_commands.clone();

        let mut list = div().flex().flex_col().gap_1p5();
        for (i, qc) in cmds.iter().enumerate() {
            let qc_run = qc.clone();
            let total = cmds.len();
            list = list.child(
                div()
                    .w_full()
                    .min_w_0()
                    .overflow_hidden()
                    .flex()
                    .items_center()
                    .justify_between()
                    .gap_2()
                    .p_2p5()
                    .rounded(px(7.0))
                    .bg(p.bg_sidebar)
                    .border_1()
                    .border_color(p.border)
                    .child(
                        div()
                            .flex()
                            .flex_col()
                            .min_w_0()
                            .flex_1()
                            .gap_0p5()
                            .child(
                                div()
                                    .text_size(crate::theme::ui_px(12.0))
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .text_color(p.text_primary)
                                    .child(qc.label.clone()),
                            )
                            .child(
                                div()
                                    .font_family(SharedString::from("Menlo"))
                                    .text_size(crate::theme::ui_px(11.0))
                                    .text_color(p.text_muted)
                                    .truncate()
                                    .child(qc.command.clone()),
                            ),
                    )
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .flex_shrink_0()
                            .gap_1()
                            .child(
                                div()
                                    .id(("set-qc-run", i))
                                    .px_2()
                                    .py_1()
                                    .rounded(px(5.0))
                                    .bg(p.accent_bg)
                                    .text_color(p.accent)
                                    .text_size(crate::theme::ui_px(11.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, window, cx| {
                                            app.close_settings(cx);
                                            app.run_quick_command(&qc_run, window, cx);
                                        }),
                                    )
                                    .child("▶ 执行"),
                            )
                            .when(i > 0, |this| {
                                this.child(
                                    div()
                                        .id(("set-qc-up", i))
                                        .px_1p5()
                                        .py_1()
                                        .rounded(px(5.0))
                                        .bg(p.bg_canvas)
                                        .border_1()
                                        .border_color(p.border)
                                        .text_size(crate::theme::ui_px(10.5))
                                        .text_color(p.text_secondary)
                                        .cursor(CursorStyle::PointingHand)
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, _, cx| {
                                                if i > 0 && i < app.prefs.quick_commands.len() {
                                                    app.prefs.quick_commands.swap(i - 1, i);
                                                    app.save_prefs();
                                                    cx.notify();
                                                }
                                            }),
                                        )
                                        .child("↑"),
                                )
                            })
                            .when(i + 1 < total, |this| {
                                this.child(
                                    div()
                                        .id(("set-qc-down", i))
                                        .px_1p5()
                                        .py_1()
                                        .rounded(px(5.0))
                                        .bg(p.bg_canvas)
                                        .border_1()
                                        .border_color(p.border)
                                        .text_size(crate::theme::ui_px(10.5))
                                        .text_color(p.text_secondary)
                                        .cursor(CursorStyle::PointingHand)
                                        .on_mouse_down(
                                            MouseButton::Left,
                                            cx.listener(move |app, _, _, cx| {
                                                if i + 1 < app.prefs.quick_commands.len() {
                                                    app.prefs.quick_commands.swap(i, i + 1);
                                                    app.save_prefs();
                                                    cx.notify();
                                                }
                                            }),
                                        )
                                        .child("↓"),
                                )
                            })
                            .child(
                                div()
                                    .id(("set-qc-del", i))
                                    .px_2()
                                    .py_1()
                                    .rounded(px(5.0))
                                    .bg(p.danger_bg)
                                    .text_color(p.danger)
                                    .text_size(crate::theme::ui_px(11.0))
                                    .cursor(CursorStyle::PointingHand)
                                    .on_mouse_down(
                                        MouseButton::Left,
                                        cx.listener(move |app, _, _, cx| {
                                            if let Some(qc) = app.prefs.quick_commands.get(i) {
                                                let lbl = qc.label.clone();
                                                app.open_confirm_delete_quick_command_modal(
                                                    i, lbl, cx,
                                                );
                                            }
                                        }),
                                    )
                                    .child("删除"),
                            ),
                    ),
            );
        }

        div()
            .flex()
            .flex_col()
            .gap_4()
            .child(section_header(
                "快捷命令 (Quick Commands)",
                "可视化管理一键派发到当前工作树 Shell 的高频命令。",
                p,
            ))
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_2()
                    .child(
                        div()
                            .id("set-qc-add")
                            .px_3()
                            .py_1p5()
                            .rounded(px(6.0))
                            .bg(p.accent)
                            .text_color(p.bg_canvas)
                            .text_size(crate::theme::ui_px(11.5))
                            .font_weight(FontWeight::SEMIBOLD)
                            .cursor(CursorStyle::PointingHand)
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, window, cx| {
                                    let pal = app.palette;
                                    let label_input = cx.new(|cx| {
                                        TextField::new("命令名称 (如 cargo test)", pal, cx)
                                    });
                                    let cmd_input = cx.new(|cx| {
                                        TextField::new("执行命令 (如 cargo test --all)", pal, cx)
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
                            .child("+ 新增快捷命令"),
                    )
                    .child(
                        div()
                            .id("set-qc-defaults")
                            .px_3()
                            .py_1p5()
                            .rounded(px(6.0))
                            .bg(p.bg_sidebar)
                            .border_1()
                            .border_color(p.border_strong)
                            .text_color(p.text_secondary)
                            .text_size(crate::theme::ui_px(11.5))
                            .cursor(CursorStyle::PointingHand)
                            .hover(move |s| s.bg(p.bg_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.prefs.quick_commands = QuickCommand::defaults();
                                    app.save_prefs();
                                    app.set_toast("已恢复默认快捷命令", false, cx);
                                    cx.notify();
                                }),
                            )
                            .child("恢复默认"),
                    ),
            )
            .child(list)
    }

    fn render_settings_skills_mcp(&self, cx: &mut Context<Self>) -> gpui::Div {
        let p = self.palette;
        let (mcp_opt, probing) = {
            let st = cx.default_global::<SettingsLocalState>();
            (st.mcp.clone(), st.mcp_probing)
        };

        let status_body = match mcp_opt {
            None => div()
                .p_4()
                .rounded(px(8.0))
                .bg(p.bg_sidebar)
                .border_1()
                .border_color(p.border)
                .text_size(crate::theme::ui_px(12.0))
                .text_color(p.text_muted)
                .child(if probing {
                    "正在后台检测本机 hive / agy / codex 与 MCP 注册状态..."
                } else {
                    "点击下方按钮开始检测本机 CLI 与 Hive MCP 注册状态。"
                }),
            Some(snap) => div()
                .flex()
                .flex_col()
                .gap_2()
                .child(mcp_status_row(
                    "hive CLI",
                    snap.hive_path.is_some(),
                    snap.hive_path
                        .clone()
                        .unwrap_or_else(|| "未在 PATH 中检测到 hive".into()),
                    if snap.hive_path.is_some() { "已就绪" } else { "未找到" },
                    p,
                ))
                .child(mcp_status_row(
                    "agy CLI · hive MCP",
                    snap.agy_mcp_registered,
                    snap.agy_path
                        .clone()
                        .unwrap_or_else(|| "未检测到 agy 命令".into()),
                    if snap.agy_mcp_registered {
                        "MCP 已注册"
                    } else if snap.agy_path.is_some() {
                        "未注册 MCP"
                    } else {
                        "未安装"
                    },
                    p,
                ))
                .child(mcp_status_row(
                    "codex CLI · hive MCP",
                    snap.codex_mcp_registered,
                    snap.codex_path
                        .clone()
                        .unwrap_or_else(|| "未检测到 codex 命令".into()),
                    if snap.codex_mcp_registered {
                        "MCP 已注册"
                    } else if snap.codex_path.is_some() {
                        "未注册 MCP"
                    } else {
                        "未安装"
                    },
                    p,
                ))
                .child(
                    div()
                        .text_size(crate::theme::ui_px(10.5))
                        .text_color(p.text_muted)
                        .child(format!("上次检测时间: {}", snap.checked_at)),
                ),
        };

        div()
            .flex()
            .flex_col()
            .gap_5()
            .child(section_header(
                "MCP 统一探测、托管与代理中心",
                "自动探测本机 12 种 AI CLI 已安装的 MCP，支持一键导入托管、跨 CLI 同步、密钥隔离 (mcp-exec) 与 hived 共享进程/认证头代理 (mcp-connect)。",
                p,
            ))
            .child(self.render_mcp_hub_section(cx))
            .child(div().h(px(1.0)).w_full().bg(p.border))
            .child(section_header(
                "Hive 多智能体协作 MCP 注册状态",
                "检测本机 agy / codex CLI 与 `hive mcp` 注册情况，保障多智能体看板与写锁协作工具链可用。",
                p,
            ))
            .child(status_body)
            .child(
                div()
                    .flex()
                    .flex_wrap()
                    .items_center()
                    .gap_2()
                    .child(
                        div()
                            .id("set-mcp-recheck")
                            .px_3()
                            .py_1p5()
                            .rounded(px(6.0))
                            .bg(p.bg_sidebar)
                            .border_1()
                            .border_color(p.border_strong)
                            .text_color(p.text_primary)
                            .text_size(crate::theme::ui_px(11.5))
                            .cursor(CursorStyle::PointingHand)
                            .hover(move |s| s.bg(p.bg_hover))
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.trigger_mcp_probe(cx);
                                }),
                            )
                            .child(if probing { "检测中..." } else { "↻ 重新检测" }),
                    )
                    .child(
                        div()
                            .id("set-mcp-install")
                            .px_3()
                            .py_1p5()
                            .rounded(px(6.0))
                            .bg(p.accent)
                            .text_color(p.bg_canvas)
                            .text_size(crate::theme::ui_px(11.5))
                            .font_weight(FontWeight::SEMIBOLD)
                            .cursor(CursorStyle::PointingHand)
                            .on_mouse_down(
                                MouseButton::Left,
                                cx.listener(|app, _, _, cx| {
                                    app.set_toast("正在执行 hive mcp-install 注册 MCP...", false, cx);
                                    cx.spawn(async move |this, cx| {
                                        let ok = cx
                                            .background_executor()
                                            .spawn(async move {
                                                Command::new("hive")
                                                    .arg("mcp-install")
                                                    .output()
                                                    .map(|o| o.status.success())
                                                    .unwrap_or(false)
                                            })
                                            .await;
                                        let _ = this.update(cx, |app, cx| {
                                            if ok {
                                                app.set_toast("Hive MCP 注册命令执行完成", false, cx);
                                            } else {
                                                app.set_toast(
                                                    "请在终端执行 `hive mcp-install` 完成注册",
                                                    true,
                                                    cx,
                                                );
                                            }
                                            app.trigger_mcp_probe(cx);
                                        });
                                    })
                                    .detach();
                                }),
                            )
                            .child("⚡ 一键执行 hive mcp-install"),
                    ),
            )
    }

    fn render_settings_shortcuts(&self, query: &str) -> gpui::Div {
        let p = self.palette;
        let groups: &[(&'static str, &[(&'static str, &'static str)])] = &[
            (
                "全局与导航",
                &[
                    ("打开全局快速搜索与命令面板", "⌘K"),
                    ("快速打开工作区文件", "⌘P"),
                    ("打开 / 关闭独立设置页", "⌘,"),
                    ("添加项目目录 (0 强制 Worktree)", "⌘O"),
                    ("新建 Hive Session", "⌘N"),
                ],
            ),
            (
                "中列标签页与分屏",
                &[
                    ("新建 Shell 终端标签", "⌘T"),
                    ("新建按需网页 / PDF 标签", "⇧⌘B"),
                    ("关闭当前标签页", "⌘W"),
                    ("切换至第 1~9 个标签页", "⌘1 ~ ⌘9"),
                    ("开启 / 关闭左右分屏", "⌘D"),
                    ("页内查找（终端 / 代码 / Diff）", "⌘F"),
                ],
            ),
            (
                "侧栏与右栏检视器",
                &[
                    ("折叠 / 展开左栏工作区树", "⌘\\"),
                    ("折叠 / 展开右栏检视器", "⌘B"),
                    ("切至右栏 Explorer（文件树）", "⇧⌘1"),
                    ("切至右栏 Source Control（Git）", "⇧⌘2"),
                    ("切至右栏 Agent History（智能体会话历史）", "⇧⌘3"),
                    ("切至右栏 Board & PLAN（看板）", "⇧⌘4"),
                    ("切至右栏 Ports & Live（端口与动态）", "⇧⌘5"),
                ],
            ),
            (
                "编辑与系统窗口",
                &[
                    ("撤销 / 重做", "⌘Z / ⇧⌘Z"),
                    ("剪切 / 拷贝 / 粘贴 / 全选", "⌘X / ⌘C / ⌘V / ⌘A"),
                    ("双击顶栏空白处缩放窗口", "双击顶栏"),
                    ("最小化 / 进入全屏", "⌘M / ⌃⌘F"),
                    ("隐藏 Hive", "⌘H"),
                    ("退出 Hive", "⌘Q"),
                    ("完全退出…", "⌥⌘Q"),
                ],
            ),
        ];

        let mut body = div()
            .flex()
            .flex_col()
            .gap_4()
            .child(section_header(
                "键盘快捷键一览",
                "与原生 macOS 六大系统菜单及高频工作台肌肉记忆保持一致。",
                p,
            ));

        for (title, rows) in groups {
            let filtered: Vec<(&str, &str)> = rows
                .iter()
                .copied()
                .filter(|(desc, keys)| {
                    query.is_empty()
                        || desc.to_lowercase().contains(query)
                        || keys.to_lowercase().contains(query)
                        || title.to_lowercase().contains(query)
                })
                .collect();
            if filtered.is_empty() {
                continue;
            }
            let mut card = div()
                .flex()
                .flex_col()
                .rounded(px(8.0))
                .bg(p.bg_sidebar)
                .border_1()
                .border_color(p.border)
                .overflow_hidden()
                .child(
                    div()
                        .px_3()
                        .py_1p5()
                        .border_b_1()
                        .border_color(p.border)
                        .text_size(crate::theme::ui_px(11.0))
                        .font_weight(FontWeight::SEMIBOLD)
                        .text_color(p.text_muted)
                        .child(*title),
                );

            for (desc, keys) in filtered {
                card = card.child(
                    div()
                        .w_full()
                        .min_w_0()
                        .flex()
                        .items_center()
                        .justify_between()
                        .gap_3()
                        .px_3()
                        .py_2()
                        .border_b_1()
                        .border_color(p.border)
                        .child(
                            div()
                                .flex_1()
                                .min_w_0()
                                .text_size(crate::theme::ui_px(12.0))
                                .text_color(p.text_primary)
                                .child(desc),
                        )
                        .child(
                            div()
                                .flex_shrink_0()
                                .px_2()
                                .py(px(2.0))
                                .rounded(px(4.0))
                                .bg(p.bg_canvas)
                                .border_1()
                                .border_color(p.border_strong)
                                .font_family(SharedString::from("Menlo"))
                                .text_size(crate::theme::ui_px(11.0))
                                .text_color(p.text_secondary)
                                .child(keys),
                        ),
                );
            }
            body = body.child(card);
        }
        body
    }
}

fn section_header(title: &'static str, subtitle: &'static str, p: ThemePalette) -> gpui::Div {
    div()
        .w_full()
        .min_w_0()
        .flex()
        .flex_col()
        .gap_1()
        .child(
            div()
                .w_full()
                .min_w_0()
                .text_size(crate::theme::ui_px(15.0))
                .font_weight(FontWeight::SEMIBOLD)
                .text_color(p.text_primary)
                .child(title),
        )
        .child(
            div()
                .w_full()
                .min_w_0()
                .line_height(px(18.0))
                .text_size(crate::theme::ui_px(12.0))
                .text_color(p.text_muted)
                .child(subtitle),
        )
}

fn settings_card(title: &'static str, desc: &'static str, p: ThemePalette) -> gpui::Div {
    div()
        .w_full()
        .min_w_0()
        .overflow_hidden()
        .flex()
        .flex_col()
        .gap_2p5()
        .p_3p5()
        .rounded(px(8.0))
        .bg(p.bg_sidebar)
        .border_1()
        .border_color(p.border)
        .child(
            div()
                .w_full()
                .min_w_0()
                .flex()
                .flex_col()
                .gap_0p5()
                .child(
                    div()
                        .w_full()
                        .min_w_0()
                        .text_size(crate::theme::ui_px(13.0))
                        .font_weight(FontWeight::SEMIBOLD)
                        .text_color(p.text_primary)
                        .child(title),
                )
                .child(
                    div()
                        .w_full()
                        .min_w_0()
                        .line_height(px(18.0))
                        .text_size(crate::theme::ui_px(12.0))
                        .text_color(p.text_muted)
                        .child(desc),
                ),
        )
}

fn setting_toggle_row(
    id: &'static str,
    title: &'static str,
    desc: &'static str,
    checked: bool,
    p: ThemePalette,
    on_click: impl Fn(&gpui::MouseDownEvent, &mut Window, &mut gpui::App) + 'static,
) -> impl IntoElement {
    div()
        .id(id)
        .w_full()
        .min_w_0()
        .overflow_hidden()
        .flex()
        .items_center()
        .justify_between()
        .gap_3()
        .p_3()
        .rounded(px(8.0))
        .bg(p.bg_sidebar)
        .border_1()
        .border_color(p.border)
        .cursor(CursorStyle::PointingHand)
        .hover(move |s| s.bg(p.bg_hover))
        .on_mouse_down(MouseButton::Left, on_click)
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
                        .text_size(crate::theme::ui_px(13.0))
                        .font_weight(FontWeight::MEDIUM)
                        .text_color(p.text_primary)
                        .child(title),
                )
                .child(
                    div()
                        .w_full()
                        .min_w_0()
                        .line_height(px(18.0))
                        .text_size(crate::theme::ui_px(12.0))
                        .text_color(p.text_muted)
                        .child(desc),
                ),
        )
        .child(
            div()
                .flex_shrink_0()
                .px_2()
                .py(px(3.0))
                .rounded(px(999.0))
                .bg(if checked { p.accent } else { p.bg_canvas })
                .border_1()
                .border_color(if checked { p.accent } else { p.border_strong })
                .text_size(crate::theme::ui_px(10.5))
                .font_weight(FontWeight::SEMIBOLD)
                .text_color(if checked { p.bg_canvas } else { p.text_muted })
                .child(if checked { "已开启" } else { "已关闭" }),
        )
}

fn color_chip(color: gpui::Hsla, border: gpui::Hsla) -> gpui::Div {
    div()
        .w(px(18.0))
        .h(px(12.0))
        .rounded(px(3.0))
        .bg(color)
        .border_1()
        .border_color(border)
}

fn stepper_btn(
    id: &'static str,
    label: &'static str,
    p: ThemePalette,
    on_click: impl Fn(&gpui::MouseDownEvent, &mut Window, &mut gpui::App) + 'static,
) -> impl IntoElement {
    div()
        .id(id)
        .flex()
        .items_center()
        .justify_center()
        .min_w(px(28.0))
        .h(px(26.0))
        .px_2()
        .rounded(px(5.0))
        .bg(p.bg_canvas)
        .border_1()
        .border_color(p.border_strong)
        .cursor(CursorStyle::PointingHand)
        .text_size(crate::theme::ui_px(12.0))
        .text_color(p.text_primary)
        .hover(move |s| s.bg(p.bg_hover))
        .on_mouse_down(MouseButton::Left, on_click)
        .child(label)
}

fn threshold_row(
    id_prefix: &'static str,
    label: &'static str,
    value_text: String,
    p: ThemePalette,
    on_dec: impl Fn(&gpui::MouseDownEvent, &mut Window, &mut gpui::App) + 'static,
    on_inc: impl Fn(&gpui::MouseDownEvent, &mut Window, &mut gpui::App) + 'static,
) -> impl IntoElement {
    div()
        .w_full()
        .min_w_0()
        .flex()
        .items_center()
        .justify_between()
        .gap_2()
        .py_1()
        .border_b_1()
        .border_color(p.border)
        .child(
            div()
                .flex_1()
                .min_w_0()
                .text_size(crate::theme::ui_px(11.5))
                .text_color(p.text_primary)
                .child(label),
        )
        .child(
            div()
                .flex()
                .items_center()
                .flex_shrink_0()
                .gap_1p5()
                .child(
                    div()
                        .id((id_prefix, 0usize))
                        .px_2()
                        .py_0p5()
                        .rounded(px(4.0))
                        .bg(p.bg_canvas)
                        .border_1()
                        .border_color(p.border_strong)
                        .cursor(CursorStyle::PointingHand)
                        .text_color(p.text_primary)
                        .hover(move |s| s.bg(p.bg_hover))
                        .on_mouse_down(MouseButton::Left, on_dec)
                        .child("−"),
                )
                .child(
                    div()
                        .min_w(px(120.0))
                        .text_center()
                        .font_family(SharedString::from("Menlo"))
                        .text_size(crate::theme::ui_px(11.0))
                        .text_color(p.text_secondary)
                        .child(value_text),
                )
                .child(
                    div()
                        .id((id_prefix, 1usize))
                        .px_2()
                        .py_0p5()
                        .rounded(px(4.0))
                        .bg(p.bg_canvas)
                        .border_1()
                        .border_color(p.border_strong)
                        .cursor(CursorStyle::PointingHand)
                        .text_color(p.text_primary)
                        .hover(move |s| s.bg(p.bg_hover))
                        .on_mouse_down(MouseButton::Left, on_inc)
                        .child("+"),
                ),
        )
}

fn mcp_status_row(
    title: &'static str,
    ok: bool,
    detail: String,
    badge: &'static str,
    p: ThemePalette,
) -> impl IntoElement {
    div()
        .w_full()
        .min_w_0()
        .overflow_hidden()
        .flex()
        .items_center()
        .justify_between()
        .gap_2()
        .p_3()
        .rounded(px(8.0))
        .bg(p.bg_sidebar)
        .border_1()
        .border_color(p.border)
        .child(
            div()
                .flex()
                .flex_col()
                .flex_1()
                .min_w_0()
                .gap_0p5()
                .child(
                    div()
                        .text_size(crate::theme::ui_px(12.0))
                        .font_weight(FontWeight::SEMIBOLD)
                        .text_color(p.text_primary)
                        .child(title),
                )
                .child(
                    div()
                        .font_family(SharedString::from("Menlo"))
                        .text_size(crate::theme::ui_px(10.5))
                        .text_color(p.text_muted)
                        .truncate()
                        .child(detail),
                ),
        )
        .child(
            div()
                .flex_shrink_0()
                .px_2()
                .py(px(2.0))
                .rounded(px(999.0))
                .bg(if ok { p.success_bg } else { p.warning_bg })
                .text_color(if ok { p.success } else { p.warning })
                .text_size(crate::theme::ui_px(10.5))
                .font_weight(FontWeight::SEMIBOLD)
                .child(badge),
        )
}

fn find_in_path(bin: &str) -> Option<String> {
    for dir in collect_agent_cli_search_dirs() {
        let candidate = dir.join(bin);
        if candidate.is_file() {
            return Some(candidate.to_string_lossy().to_string());
        }
    }
    None
}

fn check_cli_mcp_registered(bin_path: &str) -> bool {
    let Ok(out) = Command::new(bin_path).args(["mcp", "list"]).output() else {
        return false;
    };
    let combined = format!(
        "{}\n{}",
        String::from_utf8_lossy(&out.stdout),
        String::from_utf8_lossy(&out.stderr)
    );
    combined.to_lowercase().contains("hive")
}

fn probe_local_cli_and_mcp() -> McpProbeSnapshot {
    let hive_path = find_in_path("hive");
    let agy_path = find_in_path("agy");
    let codex_path = find_in_path("codex");
    let agy_mcp_registered = agy_path
        .as_deref()
        .map(check_cli_mcp_registered)
        .unwrap_or(false);
    let codex_mcp_registered = codex_path
        .as_deref()
        .map(check_cli_mcp_registered)
        .unwrap_or(false);
    let checked_at = chrono::Local::now().format("%H:%M:%S").to_string();
    McpProbeSnapshot {
        hive_path,
        agy_path,
        agy_mcp_registered,
        codex_path,
        codex_mcp_registered,
        checked_at,
    }
}

/// Parses key fields from `<HIVE_HOME>/config.toml` without requiring an external TOML crate.
pub fn parse_hive_config_toml(raw: &str) -> HiveConfigForm {
    let mut form = HiveConfigForm::default();
    let mut section = String::new();
    let mut has_footprint_key = false;

    for raw_line in raw.lines() {
        let no_comment = strip_toml_inline_comment(raw_line).trim();
        if no_comment.is_empty() {
            continue;
        }
        if no_comment.starts_with('[') && no_comment.ends_with(']') {
            section = no_comment[1..no_comment.len() - 1].trim().to_string();
            continue;
        }
        let Some((k, v)) = no_comment.split_once('=') else {
            continue;
        };
        let key = k.trim();
        let val = v.trim();
        match (section.as_str(), key) {
            ("coordinator", "driver") => {
                let s = unquote_toml_str(val);
                if matches!(
                    s.as_str(),
                    "agy" | "codex" | "claude" | "gemini" | "opencode" | "acp"
                ) {
                    form.driver = s;
                }
            }
            ("coordinator", "model") => {
                form.model = unquote_toml_str(val);
            }
            ("limits", "max_turn_footprint_mb") => {
                if let Ok(n) = val.parse::<u32>() {
                    form.max_turn_footprint_mb = n;
                    has_footprint_key = true;
                }
            }
            ("limits", "max_turn_rss_mb") if !has_footprint_key => {
                if let Ok(n) = val.parse::<u32>() {
                    form.max_turn_footprint_mb = n;
                }
            }
            ("limits", "max_total_turns_footprint_mb") => {
                if let Ok(n) = val.parse::<u32>() {
                    form.max_total_turns_footprint_mb = n;
                }
            }
            ("limits", "max_system_swap_mb") => {
                if let Ok(n) = val.parse::<u32>() {
                    form.max_system_swap_mb = n;
                }
            }
            ("limits", "min_free_disk_gb") => {
                if let Ok(n) = val.parse::<u32>() {
                    form.min_free_disk_gb = n;
                }
            }
            ("limits", "idle_terminal_sleep_mins") => {
                if let Ok(n) = val.parse::<u32>() {
                    form.idle_terminal_sleep_mins = n;
                }
            }
            _ => {}
        }
    }
    form
}

pub fn load_hive_config_form(path: &Path) -> HiveConfigForm {
    match std::fs::read_to_string(path) {
        Ok(raw) => parse_hive_config_toml(&raw),
        Err(_) => HiveConfigForm::default(),
    }
}

/// Losslessly updates `[coordinator]` and `[limits]` keys in `<HIVE_HOME>/config.toml`
/// while preserving all comments and unrelated sections (`[gates]`, `[worktree]`, `[charter]`, etc.).
pub fn upsert_hive_config_toml(existing: &str, form: &HiveConfigForm) -> String {
    let mut content = existing.to_string();
    let safe_driver = sanitize_hive_driver(&form.driver);
    content = upsert_toml_key(
        &content,
        "coordinator",
        "driver",
        &format!("\"{}\"", escape_toml_str(safe_driver)),
    );
    content = upsert_toml_key(
        &content,
        "coordinator",
        "model",
        &format!("\"{}\"", escape_toml_str(&form.model)),
    );
    content = upsert_toml_key(
        &content,
        "limits",
        "max_turn_footprint_mb",
        &form.max_turn_footprint_mb.to_string(),
    );
    content = upsert_toml_key(
        &content,
        "limits",
        "max_total_turns_footprint_mb",
        &form.max_total_turns_footprint_mb.to_string(),
    );
    content = upsert_toml_key(
        &content,
        "limits",
        "max_system_swap_mb",
        &form.max_system_swap_mb.to_string(),
    );
    content = upsert_toml_key(
        &content,
        "limits",
        "min_free_disk_gb",
        &form.min_free_disk_gb.to_string(),
    );
    content = upsert_toml_key(
        &content,
        "limits",
        "idle_terminal_sleep_mins",
        &form.idle_terminal_sleep_mins.to_string(),
    );
    if !content.ends_with('\n') {
        content.push('\n');
    }
    content
}

pub fn save_hive_config_form(path: &Path, form: &HiveConfigForm) -> std::io::Result<()> {
    if let Some(parent) = path.parent() {
        std::fs::create_dir_all(parent)?;
    }
    let existing = std::fs::read_to_string(path).unwrap_or_else(|_| "version = 1\n".to_string());
    let updated = upsert_hive_config_toml(&existing, form);
    let tmp = path.with_extension(format!("toml.tmp.{}", std::process::id()));
    std::fs::write(&tmp, updated)?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let _ = std::fs::set_permissions(&tmp, std::fs::Permissions::from_mode(0o600));
    }
    std::fs::rename(&tmp, path)
}

fn upsert_toml_key(raw: &str, target_section: &str, key: &str, formatted_value: &str) -> String {
    let mut lines: Vec<String> = raw.lines().map(|l| l.to_string()).collect();
    let mut current_section = String::new();
    let mut section_start: Option<usize> = None;
    let mut section_end: Option<usize> = None;

    for (idx, line) in lines.iter().enumerate() {
        let trimmed = strip_toml_inline_comment(line).trim();
        if trimmed.starts_with('[') && trimmed.ends_with(']') {
            let sec = trimmed[1..trimmed.len() - 1].trim();
            if section_start.is_some() && section_end.is_none() {
                section_end = Some(idx);
            }
            current_section = sec.to_string();
            if sec == target_section && section_start.is_none() {
                section_start = Some(idx);
            }
            continue;
        }
        if current_section == target_section {
            if let Some((lhs, _)) = trimmed.split_once('=') {
                if lhs.trim() == key {
                    lines[idx] = format!("{key} = {formatted_value}");
                    return lines.join("\n");
                }
            }
        }
    }

    if let Some(_start) = section_start {
        let insert_at = section_end.unwrap_or(lines.len());
        lines.insert(insert_at, format!("{key} = {formatted_value}"));
    } else {
        if !lines.is_empty() && !lines.last().map(|l| l.is_empty()).unwrap_or(true) {
            lines.push(String::new());
        }
        lines.push(format!("[{target_section}]"));
        lines.push(format!("{key} = {formatted_value}"));
    }
    lines.join("\n")
}

fn strip_toml_inline_comment(line: &str) -> &str {
    let mut in_quotes = false;
    let mut escaped = false;
    for (idx, ch) in line.char_indices() {
        if escaped {
            escaped = false;
            continue;
        }
        match ch {
            '\\' if in_quotes => escaped = true,
            '"' => in_quotes = !in_quotes,
            '#' if !in_quotes => return &line[..idx],
            _ => {}
        }
    }
    line
}

fn unquote_toml_str(v: &str) -> String {
    let t = v.trim();
    if t.len() >= 2 && t.starts_with('"') && t.ends_with('"') {
        t[1..t.len() - 1]
            .replace("\\\"", "\"")
            .replace("\\\\", "\\")
    } else {
        t.to_string()
    }
}

fn escape_toml_str(v: &str) -> String {
    v.replace('\\', "\\\\").replace('"', "\\\"")
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_hive_config_toml_load_and_upsert_preserves_other_sections() {
        let sample = r#"version = 1

[coordinator]
driver = "codex"
model = "gpt-5.4"

[limits]
max_concurrent_turns = 3
max_turn_footprint_mb = 4096
min_free_disk_gb = 10

[gates]
enforce_lock_handoff = true
protected_paths = ["src", "tests"]
"#;

        let parsed = parse_hive_config_toml(sample);
        assert_eq!(parsed.driver, "codex");
        assert_eq!(parsed.model, "gpt-5.4");
        assert_eq!(parsed.max_turn_footprint_mb, 4096);
        assert_eq!(parsed.min_free_disk_gb, 10);
        // Unspecified fields default to 0 (disabled / unlimited)
        assert_eq!(parsed.max_total_turns_footprint_mb, 0);
        assert_eq!(parsed.max_system_swap_mb, 0);

        let mut updated_form = parsed;
        updated_form.driver = "agy".into();
        updated_form.max_turn_footprint_mb = 6144;
        updated_form.max_total_turns_footprint_mb = 12288;
        updated_form.max_system_swap_mb = 14336;
        updated_form.min_free_disk_gb = 8;

        let out = upsert_hive_config_toml(sample, &updated_form);
        // Preserves unrelated sections and fields
        assert!(out.contains("[gates]"));
        assert!(out.contains("enforce_lock_handoff = true"));
        assert!(out.contains("max_concurrent_turns = 3"));

        // Re-parse verifies roundtrip fidelity
        let reparsed = parse_hive_config_toml(&out);
        assert_eq!(reparsed, updated_form);
    }

    #[test]
    fn test_hive_config_save_roundtrip_on_disk() {
        let tmp = tempfile::tempdir().unwrap();
        let cfg = tmp.path().join("config.toml");
        let form = HiveConfigForm {
            driver: "codex".into(),
            model: "gpt-5.4".into(),
            max_turn_footprint_mb: 8192,
            max_total_turns_footprint_mb: 16384,
            max_system_swap_mb: 10240,
            min_free_disk_gb: 12,
            idle_terminal_sleep_mins: 45,
        };
        save_hive_config_form(&cfg, &form).unwrap();
        let loaded = load_hive_config_form(&cfg);
        assert_eq!(loaded, form);
    }

    #[test]
    fn test_discover_agent_clis_and_model_presets() {
        let tmp = tempfile::tempdir().unwrap();
        let bin_dir = tmp.path().join("bin");
        std::fs::create_dir_all(&bin_dir).unwrap();
        std::fs::write(bin_dir.join("agy"), "#!/bin/sh\n").unwrap();
        std::fs::write(bin_dir.join("claude"), "#!/bin/sh\n").unwrap();
        std::fs::write(bin_dir.join("gemini"), "#!/bin/sh\n").unwrap();
        std::fs::write(bin_dir.join("acp-agent"), "#!/bin/sh\n").unwrap();

        let clis = discover_agent_clis_in_dirs(&[bin_dir]);
        let agy = clis.iter().find(|c| c.name == "agy").unwrap();
        assert!(agy.installed && agy.first_class);
        let claude = clis.iter().find(|c| c.name == "claude").unwrap();
        assert!(claude.installed && claude.first_class);
        let codex = clis.iter().find(|c| c.name == "codex").unwrap();
        assert!(!codex.installed && codex.first_class);
        let gemini = clis.iter().find(|c| c.name == "gemini").unwrap();
        assert!(gemini.installed && gemini.first_class);
        let opencode = clis.iter().find(|c| c.name == "opencode").unwrap();
        assert!(!opencode.installed && opencode.first_class);
        let acp = clis.iter().find(|c| c.name == "acp").unwrap();
        assert!(acp.installed && acp.first_class);
        // Uninstalled non-first-class CLI should not clutter the list
        assert!(clis.iter().all(|c| c.name != "aider"));
        assert!(clis.iter().all(|c| c.name != "grok"));

        let agy_presets = model_presets_for_driver("agy");
        assert!(agy_presets.iter().any(|(v, _)| v == "gemini-4-neon-xhigh"));
        let codex_presets = model_presets_for_driver("codex");
        assert!(codex_presets.iter().any(|(v, _)| v == "gpt-5.4"));
        let claude_presets = model_presets_for_driver("claude");
        assert!(claude_presets.iter().any(|(v, _)| v == "opus"));
        assert!(claude_presets.iter().any(|(v, _)| v == "sonnet"));
        assert!(claude_presets.iter().any(|(v, _)| v == "haiku"));
        let gemini_presets = model_presets_for_driver("gemini");
        assert!(gemini_presets.iter().any(|(v, _)| v == "gemini-2.5-pro"));
        let opencode_presets = model_presets_for_driver("opencode");
        assert!(opencode_presets.len() >= 3);
        let acp_presets = model_presets_for_driver("acp");
        assert!(acp_presets.iter().any(|(v, _)| v == "default"));

        // Verify claude & acp drivers parse and persist in config.toml
        let parsed = parse_hive_config_toml("[coordinator]\ndriver = \"claude\"\nmodel = \"opus\"\n");
        assert_eq!(parsed.driver, "claude");
        assert_eq!(parsed.model, "opus");
        let parsed_acp =
            parse_hive_config_toml("[coordinator]\ndriver = \"acp\"\nmodel = \"default\"\n");
        assert_eq!(parsed_acp.driver, "acp");
        assert_eq!(parsed_acp.model, "default");

        // Verify first_class_agent_clis excludes non-first-class installed CLIs (e.g. aider/cursor)
        // so modals and settings never pass invalid drivers to hived ValidateDriver.
        let bin_dir2 = tmp.path().join("bin2");
        std::fs::create_dir_all(&bin_dir2).unwrap();
        std::fs::write(bin_dir2.join("aider"), "#!/bin/sh\n").unwrap();
        std::fs::write(bin_dir2.join("cursor-agent"), "#!/bin/sh\n").unwrap();
        std::fs::write(bin_dir2.join("gemini"), "#!/bin/sh\n").unwrap();
        let all_discovered = discover_agent_clis_in_dirs(&[bin_dir2]);
        assert!(all_discovered.iter().any(|c| c.name == "aider"));
        let fc = first_class_agent_clis(&all_discovered);
        let fc_ids: Vec<&str> = fc.iter().map(|c| c.name).collect();
        assert_eq!(fc_ids, HIVE_FIRST_CLASS_DRIVERS);
        assert!(fc.iter().find(|c| c.name == "gemini").unwrap().installed);
        assert!(!fc.iter().find(|c| c.name == "opencode").unwrap().installed);

        // Verify upsert_hive_config_toml sanitizes non-first-class drivers while preserving valid ones.
        let mut bad_form = HiveConfigForm::default();
        bad_form.driver = "cursor".to_string();
        let rendered_bad = upsert_hive_config_toml("version = 1\n", &bad_form);
        assert!(rendered_bad.contains("driver = \"agy\""));
        let mut ok_form = HiveConfigForm::default();
        ok_form.driver = "opencode".to_string();
        let rendered_ok = upsert_hive_config_toml("version = 1\n", &ok_form);
        assert!(rendered_ok.contains("driver = \"opencode\""));
    }
}
