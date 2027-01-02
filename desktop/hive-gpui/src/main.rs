mod agent_catalog;
mod agent_history;
mod brand_logos;
mod code_editor;
mod daemon_client;
mod fs_browser;
mod icons;
mod llm_quota;
mod models;
mod network_proxy;
mod os_permissions;
mod syntax_ext;
mod terminal;
mod text_input;
mod theme;
mod updater;
mod webview_host;
mod workspace;

use gpui::{
    App, Bounds, Context, KeyBinding, Menu, MenuItem, OsAction, SystemMenuType, TitlebarOptions,
    Window, WindowBounds, WindowOptions, actions, point, prelude::*, px, size,
};
use gpui_platform::application;

use crate::daemon_client::{DaemonClient, resolve_hive_home};
use crate::models::SettingsCategory;
use crate::theme::ThemeId;
use crate::workspace::WorkspaceApp;

actions!(
    hive_desktop,
    [
        AboutHive,
        CheckForUpdates,
        OpenSettings,
        OpenAppearanceSettings,
        HideApp,
        Quit,
        QuitCompletely,
        AddProjectFolder,
        NewSession,
        NewAgentTab,
        NewShellTab,
        NewWebTab,
        SaveActiveFile,
        CloseActiveTab,
        EditUndo,
        EditRedo,
        EditCut,
        EditCopy,
        EditPaste,
        EditSelectAll,
        OpenCommandPalette,
        ToggleLeftSidebar,
        ToggleRightSidebar,
        ToggleStatusBar,
        ToggleFindBar,
        ToggleSplitPane,
        CycleTheme,
        MinimizeWindow,
        ZoomWindow,
        ToggleFullScreen,
        BringAllToFront,
        ShowShortcuts,
    ]
);

struct CliArgs {
    hive_home: Option<String>,
    session_id: Option<String>,
    member_name: Option<String>,
}

fn parse_cli_args() -> CliArgs {
    let args: Vec<String> = std::env::args().collect();
    let mut hive_home = None;
    let mut session_id = None;
    let mut member_name = None;
    let mut i = 1;
    while i < args.len() {
        let cur = args[i].as_str();
        match cur {
            "--hive-home" if i + 1 < args.len() => {
                hive_home = Some(args[i + 1].clone());
                i += 2;
                continue;
            }
            "--session" | "-s" if i + 1 < args.len() => {
                session_id = Some(args[i + 1].clone());
                i += 2;
                continue;
            }
            "--member" | "-m" if i + 1 < args.len() => {
                member_name = Some(args[i + 1].trim_start_matches('@').to_string());
                i += 2;
                continue;
            }
            "--url" if i + 1 < args.len() => {
                // Backward-compatible URL parameter from `hive desktop`: extract `?session=...` if present.
                if let Ok(parsed) = url::Url::parse(&args[i + 1]) {
                    for (k, v) in parsed.query_pairs() {
                        if k == "session" && !v.is_empty() && session_id.is_none() {
                            session_id = Some(v.into_owned());
                        }
                    }
                }
                i += 2;
                continue;
            }
            _ => {
                if let Some(v) = cur.strip_prefix("--hive-home=") {
                    hive_home = Some(v.to_string());
                } else if let Some(v) = cur.strip_prefix("--session=") {
                    session_id = Some(v.to_string());
                }
            }
        }
        i += 1;
    }
    CliArgs {
        hive_home,
        session_id,
        member_name,
    }
}

struct StderrLogger;
impl log::Log for StderrLogger {
    fn enabled(&self, metadata: &log::Metadata) -> bool {
        metadata.level() <= log::Level::Warn
    }
    fn log(&self, record: &log::Record) {
        if self.enabled(record.metadata()) {
            eprintln!("[{} {}] {}", record.level(), record.target(), record.args());
        }
    }
    fn flush(&self) {}
}
static LOGGER: StderrLogger = StderrLogger;

fn with_workspace_or_else<F, E>(cx: &mut App, f: F, fallback: E)
where
    F: FnOnce(&mut WorkspaceApp, &mut Window, &mut Context<WorkspaceApp>) + 'static,
    E: FnOnce(&mut App) + 'static,
{
    // `cx.on_action` is invoked while `Window::dispatch_action` holds the active window on
    // `window_update_stack` (taken out of `cx.windows`). Deferring by one effect tick runs
    // immediately after the window is returned to `cx.windows` so `h.update` always succeeds.
    cx.defer(move |cx| {
        let handle = cx
            .active_window()
            .and_then(|w| w.downcast::<WorkspaceApp>())
            .or_else(|| {
                cx.windows()
                    .into_iter()
                    .find_map(|w| w.downcast::<WorkspaceApp>())
            });
        if let Some(h) = handle {
            if h.update(cx, f).is_err() {
                fallback(cx);
            }
        } else {
            fallback(cx);
        }
    });
}

fn with_workspace<F>(cx: &mut App, f: F)
where
    F: FnOnce(&mut WorkspaceApp, &mut Window, &mut Context<WorkspaceApp>) + 'static,
{
    with_workspace_or_else(cx, f, |_| {});
}

fn build_app_menus() -> Vec<Menu> {
    vec![
        Menu {
            name: "Hive".into(),
            items: vec![
                MenuItem::action("关于 Hive", AboutHive),
                MenuItem::action("检查更新…", CheckForUpdates),
                MenuItem::separator(),
                MenuItem::action("设置…", OpenSettings),
                MenuItem::separator(),
                MenuItem::os_submenu("服务", SystemMenuType::Services),
                MenuItem::separator(),
                MenuItem::action("隐藏 Hive", HideApp),
                MenuItem::separator(),
                MenuItem::action("完全退出…", QuitCompletely),
                MenuItem::action("退出 Hive", Quit),
            ],
            disabled: false,
        },
        Menu {
            name: "文件".into(),
            items: vec![
                MenuItem::action("添加项目…", AddProjectFolder),
                MenuItem::action("新建会话…", NewSession),
                MenuItem::separator(),
                MenuItem::action("新建智能体会话", NewAgentTab),
                MenuItem::action("新建终端", NewShellTab),
                MenuItem::action("新建网页标签…", NewWebTab),
                MenuItem::separator(),
                MenuItem::action("保存文件", SaveActiveFile),
                MenuItem::action("关闭标签页", CloseActiveTab),
            ],
            disabled: false,
        },
        Menu {
            name: "编辑".into(),
            items: vec![
                MenuItem::os_action("撤销", EditUndo, OsAction::Undo),
                MenuItem::os_action("重做", EditRedo, OsAction::Redo),
                MenuItem::separator(),
                MenuItem::os_action("剪切", EditCut, OsAction::Cut),
                MenuItem::os_action("拷贝", EditCopy, OsAction::Copy),
                MenuItem::os_action("粘贴", EditPaste, OsAction::Paste),
                MenuItem::os_action("全选", EditSelectAll, OsAction::SelectAll),
            ],
            disabled: false,
        },
        Menu {
            name: "查看".into(),
            items: vec![
                MenuItem::action("命令面板…", OpenCommandPalette),
                MenuItem::separator(),
                MenuItem::action("切换左侧栏", ToggleLeftSidebar),
                MenuItem::action("切换右侧栏", ToggleRightSidebar),
                MenuItem::action("切换状态栏", ToggleStatusBar),
                MenuItem::separator(),
                MenuItem::action("查找", ToggleFindBar),
                MenuItem::action("左右分屏", ToggleSplitPane),
                MenuItem::separator(),
                MenuItem::action("切换主题", CycleTheme),
                MenuItem::action("外观设置…", OpenAppearanceSettings),
            ],
            disabled: false,
        },
        Menu {
            name: "窗口".into(),
            items: vec![
                MenuItem::action("最小化", MinimizeWindow),
                MenuItem::action("缩放", ZoomWindow),
                MenuItem::separator(),
                MenuItem::action("进入全屏", ToggleFullScreen),
                MenuItem::separator(),
                MenuItem::action("前置全部窗口", BringAllToFront),
            ],
            disabled: false,
        },
        Menu {
            name: "帮助".into(),
            items: vec![
                MenuItem::action("键盘快捷键", ShowShortcuts),
                MenuItem::separator(),
                MenuItem::action("关于 Hive", AboutHive),
            ],
            disabled: false,
        },
    ]
}

fn register_keybindings_and_menus(cx: &mut App, daemon: DaemonClient) {
    // Bind shortcuts BEFORE calling `set_menus` so macOS renders native menu key equivalents.
    cx.bind_keys([
        KeyBinding::new("cmd-,", OpenSettings, None),
        KeyBinding::new("cmd-h", HideApp, None),
        KeyBinding::new("cmd-q", Quit, None),
        KeyBinding::new("alt-cmd-q", QuitCompletely, None),
        KeyBinding::new("cmd-o", AddProjectFolder, None),
        KeyBinding::new("cmd-n", NewSession, None),
        KeyBinding::new("alt-cmd-t", NewAgentTab, None),
        KeyBinding::new("cmd-t", NewShellTab, None),
        KeyBinding::new("shift-cmd-b", NewWebTab, None),
        KeyBinding::new("cmd-s", SaveActiveFile, None),
        KeyBinding::new("cmd-w", CloseActiveTab, None),
        KeyBinding::new("cmd-z", EditUndo, None),
        KeyBinding::new("shift-cmd-z", EditRedo, None),
        KeyBinding::new("cmd-x", EditCut, None),
        KeyBinding::new("cmd-c", EditCopy, None),
        KeyBinding::new("cmd-v", EditPaste, None),
        KeyBinding::new("cmd-a", EditSelectAll, None),
        KeyBinding::new("cmd-k", OpenCommandPalette, None),
        KeyBinding::new("cmd-\\", ToggleLeftSidebar, None),
        KeyBinding::new("cmd-b", ToggleRightSidebar, None),
        KeyBinding::new("cmd-f", ToggleFindBar, None),
        KeyBinding::new("cmd-d", ToggleSplitPane, None),
        KeyBinding::new("cmd-m", MinimizeWindow, None),
        KeyBinding::new("ctrl-cmd-f", ToggleFullScreen, None),
    ]);

    cx.on_action(|_: &AboutHive, cx| {
        with_workspace(cx, |app, _, cx| {
            app.set_toast(
                format!(
                    "Hive Desktop v{} · 原生协作工作台（HIVE_HOME: {}）",
                    crate::updater::current_app_version(),
                    app.daemon.hive_home().display()
                ),
                false,
                cx,
            );
        });
    });

    cx.on_action(|_: &CheckForUpdates, cx| {
        with_workspace(cx, |app, _, cx| {
            app.trigger_check_for_updates(true, cx);
        });
    });

    cx.on_action(|_: &OpenSettings, cx| {
        with_workspace(cx, |app, _, cx| {
            if app.settings_open {
                app.close_settings(cx);
            } else {
                app.open_settings(None, cx);
            }
        });
    });

    cx.on_action(|_: &OpenAppearanceSettings, cx| {
        with_workspace(cx, |app, _, cx| {
            app.open_settings(Some(SettingsCategory::Appearance), cx);
        });
    });

    cx.on_action(|_: &HideApp, cx| cx.hide());

    cx.on_action(|_: &Quit, cx| {
        with_workspace_or_else(
            cx,
            |app, _, cx| {
                app.reconcile_live_agent_tab_identities(cx);
                app.persist_live_tab_snapshots(cx);
                app.save_prefs();
                cx.quit();
            },
            |cx| cx.quit(),
        );
    });

    let hive_home_for_quit = daemon.hive_home().to_path_buf();
    cx.on_action(move |_: &QuitCompletely, cx| {
        let hive_home = hive_home_for_quit.clone();
        with_workspace_or_else(
            cx,
            |app, _, cx| {
                app.request_quit_completely(cx);
            },
            move |cx| {
                crate::workspace::request_quit_completely_headless(hive_home, cx);
            },
        );
    });

    cx.on_action(|_: &AddProjectFolder, cx| {
        with_workspace(cx, |app, _, cx| {
            app.add_project_folder_dialog(cx);
        });
    });

    cx.on_action(|_: &NewSession, cx| {
        with_workspace(cx, |app, window, cx| {
            let root = app.current_work_dir();
            app.open_new_session_modal(root, window, cx);
        });
    });

    cx.on_action(|_: &NewAgentTab, cx| {
        with_workspace(cx, |app, window, cx| {
            let drv = app.preferred_installed_driver();
            app.open_standalone_agent_tab(None, &drv, window, cx);
        });
    });

    cx.on_action(|_: &NewShellTab, cx| {
        with_workspace(cx, |app, window, cx| {
            app.open_shell_tab(None, None, window, cx);
        });
    });

    cx.on_action(|_: &NewWebTab, cx| {
        with_workspace(cx, |app, window, cx| {
            app.open_web_url_modal(window, cx);
        });
    });

    cx.on_action(|_: &SaveActiveFile, cx| {
        with_workspace(cx, |app, _, cx| {
            app.save_active_file_tab(cx);
        });
    });

    cx.on_action(|_: &CloseActiveTab, cx| {
        with_workspace(cx, |app, window, cx| {
            app.close_active_tab_in_window(window, cx);
        });
    });

    // NOTE: EditUndo / EditRedo / EditCut / EditCopy / EditPaste / EditSelectAll are handled
    // directly by the focused TerminalView / TextField / CodeEditorView (via element `.on_action`),
    // with a WorkspaceApp root fallback for EditPaste/EditCopy when focus sits on the window shell.
    // Do NOT register swallowing global `cx.on_action` handlers here or they will hijack Cmd+V/C/X/A/Z!

    cx.on_action(|_: &OpenCommandPalette, cx| {
        with_workspace(cx, |app, window, cx| {
            app.open_command_palette(false, window, cx);
        });
    });

    cx.on_action(|_: &ToggleLeftSidebar, cx| {
        with_workspace(cx, |app, _, cx| {
            app.left_collapsed = !app.left_collapsed;
            cx.notify();
        });
    });

    cx.on_action(|_: &ToggleRightSidebar, cx| {
        with_workspace(cx, |app, _, cx| {
            app.right_collapsed = !app.right_collapsed;
            app.save_prefs();
            cx.notify();
        });
    });

    cx.on_action(|_: &ToggleStatusBar, cx| {
        with_workspace(cx, |app, _, cx| {
            app.toggle_statusbar(cx);
        });
    });

    cx.on_action(|_: &ToggleFindBar, cx| {
        with_workspace(cx, |app, window, cx| {
            app.toggle_find_bar(window, cx);
        });
    });

    cx.on_action(|_: &ToggleSplitPane, cx| {
        with_workspace(cx, |app, _, cx| {
            app.toggle_split_pane(cx);
        });
    });

    cx.on_action(|_: &CycleTheme, cx| {
        with_workspace(cx, |app, window, cx| {
            let next: ThemeId = app.prefs.theme.next();
            app.set_theme(next, window, cx);
        });
    });

    cx.on_action(|_: &MinimizeWindow, cx| {
        with_workspace(cx, |_, window, _| {
            window.minimize_window();
        });
    });

    cx.on_action(|_: &ZoomWindow, cx| {
        with_workspace(cx, |_, window, _| {
            window.zoom_window();
        });
    });

    cx.on_action(|_: &ToggleFullScreen, cx| {
        with_workspace(cx, |_, window, _| {
            window.toggle_fullscreen();
        });
    });

    cx.on_action(|_: &BringAllToFront, cx| {
        cx.activate(true);
    });

    cx.on_action(|_: &ShowShortcuts, cx| {
        with_workspace(cx, |app, _, cx| {
            app.open_settings(Some(SettingsCategory::Shortcuts), cx);
        });
    });

    cx.set_menus(build_app_menus());
    #[cfg(target_os = "macos")]
    configure_macos_native_window_menu();
}

fn install_panic_hook(hive_home: &std::path::Path) {
    let log_path = hive_home.join("desktop-panic.log");
    std::panic::set_hook(Box::new(move |info| {
        let payload = if let Some(s) = info.payload().downcast_ref::<&str>() {
            (*s).to_string()
        } else if let Some(s) = info.payload().downcast_ref::<String>() {
            s.clone()
        } else {
            "unknown panic payload".to_string()
        };
        let loc = info
            .location()
            .map(|l| format!("{}:{}:{}", l.file(), l.line(), l.column()))
            .unwrap_or_else(|| "<unknown location>".to_string());
        let ts = std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .map(|d| d.as_secs())
            .unwrap_or(0);
        let bt = std::backtrace::Backtrace::force_capture();
        let entry = format!(
            "=== HiveDesktop panic ts={ts} ===\nlocation: {loc}\npayload: {payload}\nbacktrace:\n{bt}\n\n"
        );
        eprintln!("{entry}");
        if let Some(parent) = log_path.parent() {
            let _ = std::fs::create_dir_all(parent);
        }
        if let Ok(mut f) = std::fs::OpenOptions::new()
            .create(true)
            .append(true)
            .open(&log_path)
        {
            use std::io::Write;
            let _ = f.write_all(entry.as_bytes());
            let _ = f.flush();
        }
    }));
}

const EMBEDDED_JETBRAINS_MONO_REGULAR: &[u8] =
    include_bytes!("../../assets/fonts/JetBrainsMono-Variable.ttf");
const EMBEDDED_JETBRAINS_MONO_ITALIC: &[u8] =
    include_bytes!("../../assets/fonts/JetBrainsMono-Italic-Variable.ttf");

#[cfg(target_os = "macos")]
#[link(name = "CoreFoundation", kind = "framework")]
unsafe extern "C" {
    fn CFURLCreateFromFileSystemRepresentation(
        allocator: *const std::ffi::c_void,
        buffer: *const u8,
        buf_len: isize,
        is_directory: u8,
    ) -> *const std::ffi::c_void;
    fn CFRelease(cf: *const std::ffi::c_void);
}

#[cfg(target_os = "macos")]
#[link(name = "CoreGraphics", kind = "framework")]
unsafe extern "C" {
    static kCGColorSpaceSRGB: *const std::ffi::c_void;
    fn CGColorSpaceCreateWithName(name: *const std::ffi::c_void) -> *mut std::ffi::c_void;
    fn CGColorSpaceRelease(space: *mut std::ffi::c_void);
}

#[cfg(target_os = "macos")]
#[link(name = "CoreText", kind = "framework")]
unsafe extern "C" {
    fn CTFontManagerRegisterFontsForURL(
        font_url: *const std::ffi::c_void,
        scope: u32,
        error: *mut *const std::ffi::c_void,
    ) -> bool;
}

/// Registers in-memory process default `AppleFontSmoothing = 0` in `NSRegistrationDomain`
/// BEFORE GPUI initializes `AppleTextSystem`'s `OnceLock` preference cache.
///
/// This disables macOS CoreGraphics synthetic Level-4 glyph stem dilation on dark backgrounds
/// so `JetBrains Mono Regular (400)` renders with the exact crisp stroke weight of Ghostty
/// (`font-thicken = false`), without modifying any on-disk user defaults (and still allowing
/// explicit `defaults write com.wanyakun.hive.desktop AppleFontSmoothing ...` overrides).
#[cfg(target_os = "macos")]
fn disable_macos_synthetic_font_dilation() {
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
        let msg0: unsafe extern "C" fn(*mut c_void, *mut c_void) -> *mut c_void =
            std::mem::transmute(objc_msgSend as *const ());
        let msg_cstr: unsafe extern "C" fn(*mut c_void, *mut c_void, *const c_char) -> *mut c_void =
            std::mem::transmute(objc_msgSend as *const ());
        let msg_isize: unsafe extern "C" fn(*mut c_void, *mut c_void, isize) -> *mut c_void =
            std::mem::transmute(objc_msgSend as *const ());
        let msg2_pp: unsafe extern "C" fn(
            *mut c_void,
            *mut c_void,
            *mut c_void,
            *mut c_void,
        ) -> *mut c_void = std::mem::transmute(objc_msgSend as *const ());
        let msg_void1: unsafe extern "C" fn(*mut c_void, *mut c_void, *mut c_void) =
            std::mem::transmute(objc_msgSend as *const ());

        let defaults_cls = objc_getClass(c"NSUserDefaults".as_ptr());
        let number_cls = objc_getClass(c"NSNumber".as_ptr());
        let string_cls = objc_getClass(c"NSString".as_ptr());
        let dict_cls = objc_getClass(c"NSDictionary".as_ptr());
        if !defaults_cls.is_null()
            && !number_cls.is_null()
            && !string_cls.is_null()
            && !dict_cls.is_null()
        {
            let std_defaults = msg0(
                defaults_cls,
                sel_registerName(c"standardUserDefaults".as_ptr()),
            );
            let key = msg_cstr(
                string_cls,
                sel_registerName(c"stringWithUTF8String:".as_ptr()),
                c"AppleFontSmoothing".as_ptr(),
            );
            let zero = msg_isize(
                number_cls,
                sel_registerName(c"numberWithInteger:".as_ptr()),
                0,
            );
            if !std_defaults.is_null() && !key.is_null() && !zero.is_null() {
                let reg_dict = msg2_pp(
                    dict_cls,
                    sel_registerName(c"dictionaryWithObject:forKey:".as_ptr()),
                    zero,
                    key,
                );
                if !reg_dict.is_null() {
                    msg_void1(
                        std_defaults,
                        sel_registerName(c"registerDefaults:".as_ptr()),
                        reg_dict,
                    );
                }
            }
        }
        objc_autoreleasePoolPop(pool);
    }
}

/// Registers the top-level `"窗口"` `NSMenu` as `NSApp.windowsMenu` and wires standard
/// AppKit First-Responder selectors (`performMiniaturize:`, `performZoom:`, `toggleFullScreen:`,
/// `arrangeInFront:`) so macOS automatically populates multi-display `"Move to <Display>"` /
/// `"移到“xxx”"`, native Window Tiling, and the open-windows list.
#[cfg(target_os = "macos")]
fn configure_macos_native_window_menu() {
    use std::ffi::{CStr, c_char, c_void};

    unsafe extern "C" {
        fn objc_getClass(name: *const c_char) -> *mut c_void;
        fn sel_registerName(name: *const c_char) -> *mut c_void;
        fn objc_msgSend();
        fn objc_autoreleasePoolPush() -> *mut c_void;
        fn objc_autoreleasePoolPop(pool: *mut c_void);
    }

    unsafe {
        let pool = objc_autoreleasePoolPush();
        let msg0: unsafe extern "C" fn(*mut c_void, *mut c_void) -> *mut c_void =
            std::mem::transmute(objc_msgSend as *const ());
        let msg_ret_isize: unsafe extern "C" fn(*mut c_void, *mut c_void) -> isize =
            std::mem::transmute(objc_msgSend as *const ());
        let msg_isize: unsafe extern "C" fn(*mut c_void, *mut c_void, isize) -> *mut c_void =
            std::mem::transmute(objc_msgSend as *const ());
        let msg_ret_cstr: unsafe extern "C" fn(*mut c_void, *mut c_void) -> *const c_char =
            std::mem::transmute(objc_msgSend as *const ());
        let msg_void1: unsafe extern "C" fn(*mut c_void, *mut c_void, *mut c_void) =
            std::mem::transmute(objc_msgSend as *const ());

        let app_cls = objc_getClass(c"NSApplication".as_ptr());
        if !app_cls.is_null() {
            let ns_app = msg0(app_cls, sel_registerName(c"sharedApplication".as_ptr()));
            if !ns_app.is_null() {
                let main_menu = msg0(ns_app, sel_registerName(c"mainMenu".as_ptr()));
                if !main_menu.is_null() {
                    let sel_count = sel_registerName(c"numberOfItems".as_ptr());
                    let sel_item_at = sel_registerName(c"itemAtIndex:".as_ptr());
                    let sel_title = sel_registerName(c"title".as_ptr());
                    let sel_utf8 = sel_registerName(c"UTF8String".as_ptr());
                    let sel_submenu = sel_registerName(c"submenu".as_ptr());
                    let sel_set_target = sel_registerName(c"setTarget:".as_ptr());
                    let sel_set_action = sel_registerName(c"setAction:".as_ptr());

                    let top_count = msg_ret_isize(main_menu, sel_count);
                    let mut found_window_menu: *mut c_void = std::ptr::null_mut();
                    for idx in 0..top_count {
                        let item = msg_isize(main_menu, sel_item_at, idx);
                        if item.is_null() {
                            continue;
                        }
                        let title_ns = msg0(item, sel_title);
                        if title_ns.is_null() {
                            continue;
                        }
                        let cstr_ptr = msg_ret_cstr(title_ns, sel_utf8);
                        if cstr_ptr.is_null() {
                            continue;
                        }
                        if let Ok(title) = CStr::from_ptr(cstr_ptr).to_str() {
                            if title == "窗口" || title == "Window" {
                                found_window_menu = msg0(item, sel_submenu);
                                break;
                            }
                        }
                    }

                    if !found_window_menu.is_null() {
                        let sub_count = msg_ret_isize(found_window_menu, sel_count);
                        for idx in 0..sub_count {
                            let item = msg_isize(found_window_menu, sel_item_at, idx);
                            if item.is_null() {
                                continue;
                            }
                            let title_ns = msg0(item, sel_title);
                            if title_ns.is_null() {
                                continue;
                            }
                            let cstr_ptr = msg_ret_cstr(title_ns, sel_utf8);
                            if cstr_ptr.is_null() {
                                continue;
                            }
                            let Ok(title) = CStr::from_ptr(cstr_ptr).to_str() else {
                                continue;
                            };
                            let std_sel = match title {
                                "最小化" | "Minimize" => {
                                    Some(sel_registerName(c"performMiniaturize:".as_ptr()))
                                }
                                "缩放" | "Zoom" => {
                                    Some(sel_registerName(c"performZoom:".as_ptr()))
                                }
                                "进入全屏" | "Enter Full Screen" => {
                                    Some(sel_registerName(c"toggleFullScreen:".as_ptr()))
                                }
                                "前置全部窗口" | "Bring All to Front" => {
                                    Some(sel_registerName(c"arrangeInFront:".as_ptr()))
                                }
                                _ => None,
                            };
                            if let Some(sel) = std_sel {
                                msg_void1(item, sel_set_target, std::ptr::null_mut());
                                msg_void1(item, sel_set_action, sel);
                            }
                        }
                        msg_void1(
                            ns_app,
                            sel_registerName(c"setWindowsMenu:".as_ptr()),
                            found_window_menu,
                        );
                    }
                }
            }
        }
        objc_autoreleasePoolPop(pool);
    }
}

/// Ensures the newly created `NSWindow` participates in `NSApp.windowsMenu` (including
/// macOS multi-display `"Move to <Display>"` and window-list synchronization).
#[cfg(target_os = "macos")]
fn register_window_with_macos_windows_menu(window: &Window) {
    use raw_window_handle::{HasWindowHandle, RawWindowHandle};
    use std::ffi::{c_char, c_void};

    unsafe extern "C" {
        fn objc_getClass(name: *const c_char) -> *mut c_void;
        fn sel_registerName(name: *const c_char) -> *mut c_void;
        fn objc_msgSend();
        fn objc_autoreleasePoolPush() -> *mut c_void;
        fn objc_autoreleasePoolPop(pool: *mut c_void);
    }

    let Ok(handle) = HasWindowHandle::window_handle(window) else {
        return;
    };
    let RawWindowHandle::AppKit(appkit) = handle.as_raw() else {
        return;
    };
    let ns_view = appkit.ns_view.as_ptr();
    if ns_view.is_null() {
        return;
    }

    unsafe {
        let pool = objc_autoreleasePoolPush();
        let msg0: unsafe extern "C" fn(*mut c_void, *mut c_void) -> *mut c_void =
            std::mem::transmute(objc_msgSend as *const ());
        let msg_void_bool: unsafe extern "C" fn(*mut c_void, *mut c_void, bool) =
            std::mem::transmute(objc_msgSend as *const ());

        let app_cls = objc_getClass(c"NSApplication".as_ptr());
        if !app_cls.is_null() {
            let ns_app = msg0(app_cls, sel_registerName(c"sharedApplication".as_ptr()));
            if !ns_app.is_null() {
                let win_menu = msg0(ns_app, sel_registerName(c"windowsMenu".as_ptr()));
                if win_menu.is_null() {
                    configure_macos_native_window_menu();
                }
            }
        }

        let ns_window = msg0(ns_view, sel_registerName(c"window".as_ptr()));
        if !ns_window.is_null() {
            msg_void_bool(
                ns_window,
                sel_registerName(c"setExcludedFromWindowsMenu:".as_ptr()),
                false,
            );
        }
        objc_autoreleasePoolPop(pool);
    }
}

/// Explicitly binds the GPUI window's `CAMetalLayer` and `NSWindow` to standard `sRGB`
/// (`kCGColorSpaceSRGB` / `NSColorSpace.sRGBColorSpace`) so hex colors (`#2a2a2a`, `#282c34`,
/// `#171717`, `#121212`) undergo Quartz ColorSync matching identically to Electron (Orca)
/// and Ghostty (`macos-colorspace = srgb`) on Display P3 screens.
#[cfg(target_os = "macos")]
fn configure_window_srgb_colorspace(window: &Window) {
    use raw_window_handle::{HasWindowHandle, RawWindowHandle};
    use std::ffi::{c_char, c_void};

    unsafe extern "C" {
        fn objc_getClass(name: *const c_char) -> *mut c_void;
        fn sel_registerName(name: *const c_char) -> *mut c_void;
        fn objc_msgSend();
        fn objc_autoreleasePoolPush() -> *mut c_void;
        fn objc_autoreleasePoolPop(pool: *mut c_void);
    }

    let Ok(handle) = HasWindowHandle::window_handle(window) else {
        return;
    };
    let RawWindowHandle::AppKit(appkit) = handle.as_raw() else {
        return;
    };
    let ns_view = appkit.ns_view.as_ptr();
    if ns_view.is_null() {
        return;
    }

    unsafe {
        let pool = objc_autoreleasePoolPush();
        let msg0: unsafe extern "C" fn(*mut c_void, *mut c_void) -> *mut c_void =
            std::mem::transmute(objc_msgSend as *const ());
        let msg_bool1: unsafe extern "C" fn(*mut c_void, *mut c_void, *mut c_void) -> bool =
            std::mem::transmute(objc_msgSend as *const ());
        let msg_void1: unsafe extern "C" fn(*mut c_void, *mut c_void, *mut c_void) =
            std::mem::transmute(objc_msgSend as *const ());

        let layer = msg0(ns_view, sel_registerName(c"layer".as_ptr()));
        let sel_set_colorspace = sel_registerName(c"setColorspace:".as_ptr());
        if !layer.is_null()
            && msg_bool1(
                layer,
                sel_registerName(c"respondsToSelector:".as_ptr()),
                sel_set_colorspace,
            )
        {
            let srgb_cs = CGColorSpaceCreateWithName(kCGColorSpaceSRGB);
            if !srgb_cs.is_null() {
                msg_void1(layer, sel_set_colorspace, srgb_cs);
                CGColorSpaceRelease(srgb_cs);
            }
        }

        let ns_window = msg0(ns_view, sel_registerName(c"window".as_ptr()));
        let color_space_cls = objc_getClass(c"NSColorSpace".as_ptr());
        if !ns_window.is_null() && !color_space_cls.is_null() {
            let srgb_ns = msg0(
                color_space_cls,
                sel_registerName(c"sRGBColorSpace".as_ptr()),
            );
            if !srgb_ns.is_null() {
                msg_void1(
                    ns_window,
                    sel_registerName(c"setColorSpace:".as_ptr()),
                    srgb_ns,
                );
            }
        }
        objc_autoreleasePoolPop(pool);
    }
}

#[cfg(target_os = "macos")]
fn register_coretext_font_file(path: &std::path::Path) -> bool {
    use std::os::unix::ffi::OsStrExt;
    let bytes = path.as_os_str().as_bytes();
    if bytes.is_empty() {
        return false;
    }
    const K_CT_FONT_MANAGER_SCOPE_PROCESS: u32 = 1;
    unsafe {
        let url = CFURLCreateFromFileSystemRepresentation(
            std::ptr::null(),
            bytes.as_ptr(),
            bytes.len() as isize,
            0,
        );
        if url.is_null() {
            return false;
        }
        let mut err: *const std::ffi::c_void = std::ptr::null();
        let ok = CTFontManagerRegisterFontsForURL(url, K_CT_FONT_MANAGER_SCOPE_PROCESS, &mut err);
        if !err.is_null() {
            CFRelease(err);
        }
        CFRelease(url);
        ok
    }
}

/// Registers the bundled Ghostty-matched JetBrains Mono variable fonts (SIL OFL 1.1) so
/// every weight axis (Regular 400 / Medium 500 / SemiBold 600 / Bold 700 + Italic) resolves
/// cleanly in both `Hive.app` bundles and raw `cargo run` builds.
fn register_embedded_fonts(cx: &mut App, hive_home: &std::path::Path) {
    #[cfg(target_os = "macos")]
    {
        let bundled_fonts_dir = std::env::current_exe()
            .ok()
            .and_then(|exe| exe.parent().map(|p| p.join("../Resources/Fonts")));
        let fonts = [
            ("JetBrainsMono-Variable.ttf", EMBEDDED_JETBRAINS_MONO_REGULAR),
            ("JetBrainsMono-Italic-Variable.ttf", EMBEDDED_JETBRAINS_MONO_ITALIC),
        ];
        let mut coretext_ready = true;
        for (filename, data) in fonts {
            let bundled_path = bundled_fonts_dir.as_ref().map(|d| d.join(filename));
            let font_path = if let Some(bp) = bundled_path.filter(|p| p.is_file()) {
                bp
            } else {
                let cache_dir = hive_home.join("fonts");
                let _ = std::fs::create_dir_all(&cache_dir);
                let target = cache_dir.join(filename);
                let needs_write = std::fs::metadata(&target)
                    .map(|m| m.len() != data.len() as u64)
                    .unwrap_or(true);
                if needs_write {
                    let _ = std::fs::write(&target, data);
                }
                target
            };
            if font_path.is_file() {
                // Note: if Info.plist `ATSApplicationFontsPath` already registered the font,
                // `CTFontManagerRegisterFontsForURL` returns false with AlreadyRegistered;
                // the font is already active in CoreText's process scope either way.
                let _ = register_coretext_font_file(&font_path);
            } else {
                coretext_ready = false;
            }
        }
        // On macOS, avoid inserting variable TTFs into GPUI's `memory_source` when CoreText
        // URL registration succeeded, because `memory_source` only exposes one default static
        // face per CGFont and would shadow CoreText's full variable weight axis.
        if !coretext_ready {
            let _ = cx.text_system().add_fonts(vec![
                std::borrow::Cow::Borrowed(EMBEDDED_JETBRAINS_MONO_REGULAR),
                std::borrow::Cow::Borrowed(EMBEDDED_JETBRAINS_MONO_ITALIC),
            ]);
        }
    }

    #[cfg(not(target_os = "macos"))]
    {
        let _ = hive_home;
        let _ = cx.text_system().add_fonts(vec![
            std::borrow::Cow::Borrowed(EMBEDDED_JETBRAINS_MONO_REGULAR),
            std::borrow::Cow::Borrowed(EMBEDDED_JETBRAINS_MONO_ITALIC),
        ]);
    }
}

fn main() {
    crate::agent_catalog::bootstrap_gui_process_path();
    let _ = log::set_logger(&LOGGER);
    log::set_max_level(log::LevelFilter::Warn);

    // Out-of-process headless PTY host mode: survives GUI exits & hot updates with zero GUI overhead.
    if std::env::args().any(|a| a == "--pty-host") {
        let cli = parse_cli_args();
        let hive_home = resolve_hive_home(cli.hive_home.as_deref());
        if let Err(err) = crate::terminal::pty_host::run_pty_host_server(&hive_home) {
            eprintln!("hive-pty-host error: {err:#}");
            std::process::exit(1);
        }
        return;
    }

    let cli = parse_cli_args();
    let hive_home = resolve_hive_home(cli.hive_home.as_deref());
    install_panic_hook(&hive_home);
    let daemon = DaemonClient::new(hive_home.clone());

    #[cfg(target_os = "macos")]
    disable_macos_synthetic_font_dilation();

    application().run(move |cx: &mut App| {
        crate::workspace::ensure_macos_notification_delegate();
        register_embedded_fonts(cx, &hive_home);
        register_keybindings_and_menus(cx, daemon.clone());

        let bounds = Bounds::centered(None, size(px(1440.0), px(900.0)), cx);
        let options = WindowOptions {
            window_bounds: Some(WindowBounds::Windowed(bounds)),
            window_min_size: Some(size(px(960.0), px(620.0))),
            titlebar: Some(TitlebarOptions {
                title: Some("Hive".into()),
                appears_transparent: true,
                traffic_light_position: Some(point(px(12.0), px(11.0))),
            }),
            app_owns_titlebar_drag: true,
            ..Default::default()
        };

        let daemon_clone = daemon.clone();
        let initial_session = cli.session_id.clone();
        let initial_member = cli.member_name.clone();

        cx.open_window(options, move |window, cx| {
            #[cfg(target_os = "macos")]
            {
                configure_window_srgb_colorspace(window);
                register_window_with_macos_windows_menu(window);
            }
            let view = cx.new(|cx| {
                WorkspaceApp::new(daemon_clone, initial_session, initial_member, window, cx)
            });
            let view_for_close = view.clone();
            window.on_window_should_close(cx, move |_window, cx| {
                view_for_close.update(cx, |app, cx| {
                    app.reconcile_live_agent_tab_identities(cx);
                    app.persist_live_tab_snapshots(cx);
                    app.save_prefs();
                });
                true
            });
            view
        })
        .detach_and_log_err(cx);

        cx.activate(true);
    });
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_six_native_macos_menus_registered() {
        let menus = build_app_menus();
        let names: Vec<&str> = menus.iter().map(|m| m.name.as_ref()).collect();
        assert_eq!(names, vec!["Hive", "文件", "编辑", "查看", "窗口", "帮助"]);

        // Verify concise Quit & Quit Completely menu labels (never stops shared hived).
        let hive_labels: Vec<&str> = menus[0]
            .items
            .iter()
            .filter_map(|it| match it {
                MenuItem::Action { name, .. } => Some(name.as_ref()),
                _ => None,
            })
            .collect();
        assert!(hive_labels.contains(&"退出 Hive"));
        assert!(hive_labels.contains(&"完全退出…"));
        assert!(hive_labels.iter().all(|l| !l.contains("守护进程")));
        assert_eq!(
            hive_labels.last().copied(),
            Some("退出 Hive"),
            "Quit Hive must stay at the very bottom of the app menu"
        );
        assert_eq!(
            hive_labels.get(hive_labels.len().saturating_sub(2)).copied(),
            Some("完全退出…"),
            "Quit Completely should appear immediately above Quit Hive"
        );

        // Verify Edit menu includes all 6 standard OS actions.
        let edit_menu = &menus[2];
        let os_actions: Vec<OsAction> = edit_menu
            .items
            .iter()
            .filter_map(|it| match it {
                MenuItem::Action { os_action, .. } => *os_action,
                _ => None,
            })
            .collect();
        assert!(
            os_actions
                == vec![
                    OsAction::Undo,
                    OsAction::Redo,
                    OsAction::Cut,
                    OsAction::Copy,
                    OsAction::Paste,
                    OsAction::SelectAll,
                ]
        );

        // Verify Window menu contains the standard macOS Window items so AppKit injects Move to Display.
        let window_labels: Vec<&str> = menus[4]
            .items
            .iter()
            .filter_map(|it| match it {
                MenuItem::Action { name, .. } => Some(name.as_ref()),
                _ => None,
            })
            .collect();
        assert_eq!(
            window_labels,
            vec!["最小化", "缩放", "进入全屏", "前置全部窗口"]
        );
    }
}
