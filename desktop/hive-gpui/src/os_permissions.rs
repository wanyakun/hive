use std::path::Path;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
#[allow(dead_code)]
pub enum PermissionStatus {
    Granted,
    NotDetermined,
    Denied,
    Restricted,
    PromptRequired,
    Ready,
    Unavailable,
}

impl PermissionStatus {
    pub fn label(self) -> &'static str {
        match self {
            PermissionStatus::Granted => "已授权",
            PermissionStatus::NotDetermined => "未授权",
            PermissionStatus::Denied => "已拒绝",
            PermissionStatus::Restricted => "系统受限",
            PermissionStatus::PromptRequired => "按需触发",
            PermissionStatus::Ready => "已就绪",
            PermissionStatus::Unavailable => "不可用",
        }
    }

    pub fn is_positive(self) -> bool {
        matches!(self, PermissionStatus::Granted | PermissionStatus::Ready)
    }

    pub fn is_negative(self) -> bool {
        matches!(
            self,
            PermissionStatus::Denied | PermissionStatus::Restricted | PermissionStatus::Unavailable
        )
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct OsPermissionItem {
    pub id: &'static str,
    pub label: &'static str,
    pub description: &'static str,
    pub status: PermissionStatus,
    pub detail: String,
    pub action_label: Option<&'static str>,
    pub can_open_settings: bool,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct OsPermissionsSnapshot {
    pub platform_name: &'static str,
    pub platform_summary: &'static str,
    pub items: Vec<OsPermissionItem>,
    pub pty_host_warning: Option<String>,
}

pub fn collect_os_permissions(hive_home: &Path) -> OsPermissionsSnapshot {
    #[cfg(target_os = "macos")]
    {
        return macos::collect_permissions(hive_home);
    }
    #[cfg(target_os = "windows")]
    {
        let _ = hive_home;
        return windows::collect_permissions();
    }
    #[cfg(target_os = "linux")]
    {
        let _ = hive_home;
        return linux::collect_permissions();
    }
    #[allow(unreachable_code)]
    {
        let _ = hive_home;
        OsPermissionsSnapshot {
            platform_name: std::env::consts::OS,
            platform_summary: "当前平台暂无需额外系统权限配置。",
            items: Vec::new(),
            pty_host_warning: None,
        }
    }
}

/// Triggers an OS authorization prompt (when supported) or opens the corresponding system settings page.
pub fn request_os_permission(id: &str) -> Result<String, String> {
    #[cfg(target_os = "macos")]
    {
        return macos::request_permission(id);
    }
    #[cfg(target_os = "windows")]
    {
        return windows::open_permission_settings(id);
    }
    #[cfg(target_os = "linux")]
    {
        return linux::request_or_guide(id);
    }
    #[allow(unreachable_code)]
    {
        let _ = id;
        Err("当前平台暂不支持自动请求该权限".to_string())
    }
}

/// Directly opens the OS Settings pane for the given permission id.
pub fn open_os_permission_settings(id: &str) -> Result<String, String> {
    #[cfg(target_os = "macos")]
    {
        return macos::open_settings(id);
    }
    #[cfg(target_os = "windows")]
    {
        return windows::open_permission_settings(id);
    }
    #[cfg(target_os = "linux")]
    {
        return linux::request_or_guide(id);
    }
    #[allow(unreachable_code)]
    {
        let _ = id;
        Err("当前平台暂不支持跳转系统设置".to_string())
    }
}

#[cfg(target_os = "macos")]
mod macos {
    use super::{OsPermissionItem, OsPermissionsSnapshot, PermissionStatus};
    use crate::terminal::pty_host::{PtyHostAttributionHealth, check_pty_host_attribution_health};
    use block2::RcBlock;
    use objc2::msg_send;
    use objc2::runtime::{AnyClass, Bool};
    use objc2_foundation::{NSBundle, NSString};
    use objc2_user_notifications::{
        UNAuthorizationOptions, UNAuthorizationStatus, UNNotificationSettings,
        UNUserNotificationCenter,
    };
    use std::ffi::c_void;
    use std::net::UdpSocket;
    use std::path::Path;
    use std::process::{Command, Stdio};
    use std::sync::mpsc;
    use std::time::Duration;

    const BUNDLE_ID: &str = "com.wanyakun.hive.desktop";

    #[link(name = "AVFoundation", kind = "framework")]
    unsafe extern "C" {}

    #[link(name = "CoreGraphics", kind = "framework")]
    unsafe extern "C" {
        fn CGPreflightScreenCaptureAccess() -> bool;
        fn CGRequestScreenCaptureAccess() -> bool;
    }

    #[link(name = "ApplicationServices", kind = "framework")]
    unsafe extern "C" {
        fn AXIsProcessTrusted() -> bool;
        fn AXIsProcessTrustedWithOptions(options: *const c_void) -> bool;
        static kAXTrustedCheckOptionPrompt: *const c_void;
    }

    #[link(name = "CoreFoundation", kind = "framework")]
    unsafe extern "C" {
        static kCFBooleanTrue: *const c_void;
        fn CFDictionaryCreate(
            allocator: *const c_void,
            keys: *const *const c_void,
            values: *const *const c_void,
            num_values: isize,
            key_callbacks: *const c_void,
            value_callbacks: *const c_void,
        ) -> *const c_void;
        fn CFRelease(cf: *const c_void);
    }

    fn is_bundled_macos_app() -> bool {
        let bundle = NSBundle::mainBundle();
        let has_id = bundle.bundleIdentifier().is_some();
        let is_app = bundle
            .bundleURL()
            .path()
            .map(|p| p.to_string().ends_with(".app"))
            .unwrap_or(false);
        has_id && is_app
    }

    fn query_notification_status() -> (PermissionStatus, String) {
        if !is_bundled_macos_app() {
            return (
                PermissionStatus::Unavailable,
                "当前以裸二进制方式运行，请通过 Hive.app 启动以启用 macOS 原生通知权限。".to_string(),
            );
        }
        let center = UNUserNotificationCenter::currentNotificationCenter();
        let (tx, rx) = mpsc::channel::<isize>();
        let block = RcBlock::new(move |settings: std::ptr::NonNull<UNNotificationSettings>| {
            let status = unsafe { settings.as_ref().authorizationStatus() };
            let _ = tx.send(status.0);
        });
        center.getNotificationSettingsWithCompletionHandler(&block);
        match rx.recv_timeout(Duration::from_millis(1200)) {
            Ok(code) if code == UNAuthorizationStatus::Authorized.0 => (
                PermissionStatus::Granted,
                "允许横幅、提醒与点击通知直达对应智能体会话。".to_string(),
            ),
            Ok(code) if code == UNAuthorizationStatus::Provisional.0 => (
                PermissionStatus::Granted,
                "临时静默通知已开启，可在系统设置中升级为横幅提醒。".to_string(),
            ),
            Ok(code) if code == UNAuthorizationStatus::Denied.0 => (
                PermissionStatus::Denied,
                "已在系统设置中关闭 Hive 通知，请前往「系统设置 → 通知 → Hive」重新开启。".to_string(),
            ),
            Ok(code) if code == UNAuthorizationStatus::NotDetermined.0 => (
                PermissionStatus::NotDetermined,
                "尚未请求系统通知授权，点击「请求权限」即可触发系统弹窗。".to_string(),
            ),
            _ => (
                PermissionStatus::PromptRequired,
                "点击「请求权限」或前往系统设置检查 Hive 通知开关。".to_string(),
            ),
        }
    }

    fn query_av_media_status(fourcc: &str) -> PermissionStatus {
        let Some(cls) = AnyClass::get(c"AVCaptureDevice") else {
            return PermissionStatus::Unavailable;
        };
        let media_type = NSString::from_str(fourcc);
        let code: isize = unsafe { msg_send![cls, authorizationStatusForMediaType: &*media_type] };
        match code {
            0 => PermissionStatus::NotDetermined,
            1 => PermissionStatus::Restricted,
            2 => PermissionStatus::Denied,
            3 => PermissionStatus::Granted,
            _ => PermissionStatus::PromptRequired,
        }
    }

    fn request_av_media_access(fourcc: &str) -> Result<String, String> {
        let status = query_av_media_status(fourcc);
        if status == PermissionStatus::Granted {
            return Ok("该权限已授权".to_string());
        }
        if matches!(status, PermissionStatus::Denied | PermissionStatus::Restricted) {
            let id = if fourcc == "soun" {
                "microphone"
            } else {
                "camera"
            };
            let _ = open_settings(id);
            return Ok("系统此前已拒绝该权限，已为你打开「系统设置 → 隐私与安全性」".to_string());
        }
        let Some(cls) = AnyClass::get(c"AVCaptureDevice") else {
            return Err("无法加载 AVFoundation 框架".to_string());
        };
        let media_type = NSString::from_str(fourcc);
        let block = RcBlock::new(|_granted: Bool| {});
        unsafe {
            let _: () = msg_send![
                cls,
                requestAccessForMediaType: &*media_type,
                completionHandler: &*block
            ];
        }
        Ok("已触发 macOS 系统授权弹窗，请在弹窗中点击「允许」后刷新状态".to_string())
    }

    fn query_accessibility_trusted() -> bool {
        unsafe { AXIsProcessTrusted() }
    }

    fn prompt_accessibility() -> bool {
        unsafe {
            let keys = [kAXTrustedCheckOptionPrompt];
            let vals = [kCFBooleanTrue];
            let dict = CFDictionaryCreate(
                std::ptr::null(),
                keys.as_ptr(),
                vals.as_ptr(),
                1,
                std::ptr::null(),
                std::ptr::null(),
            );
            let trusted = AXIsProcessTrustedWithOptions(dict);
            if !dict.is_null() {
                CFRelease(dict);
            }
            trusted
        }
    }

    fn query_screen_recording_granted() -> bool {
        unsafe { CGPreflightScreenCaptureAccess() }
    }

    fn query_full_disk_access_granted() -> bool {
        std::fs::File::open("/Library/Application Support/com.apple.TCC/TCC.db").is_ok()
    }

    fn trigger_automation_prompt() {
        let _ = Command::new("/usr/bin/osascript")
            .args(["-e", "tell application \"System Events\" to return 1"])
            .stdin(Stdio::null())
            .stdout(Stdio::null())
            .stderr(Stdio::null())
            .spawn();
    }

    fn trigger_local_network_prompt() {
        if let Ok(sock) = UdpSocket::bind("0.0.0.0:0") {
            let _ = sock.send_to(&[0u8], "224.0.0.251:5353");
        }
    }

    fn settings_url_for(id: &str) -> &'static str {
        match id {
            "notifications" => {
                "x-apple.systempreferences:com.apple.Notifications-Settings.extension?id=com.wanyakun.hive.desktop"
            }
            "microphone" => {
                "x-apple.systempreferences:com.apple.preference.security?Privacy_Microphone"
            }
            "camera" => "x-apple.systempreferences:com.apple.preference.security?Privacy_Camera",
            "screen" => {
                "x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture"
            }
            "accessibility" => {
                "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility"
            }
            "full-disk-access" => {
                "x-apple.systempreferences:com.apple.preference.security?Privacy_AllFiles"
            }
            "automation" => {
                "x-apple.systempreferences:com.apple.preference.security?Privacy_Automation"
            }
            "local-network" => {
                "x-apple.systempreferences:com.apple.settings.PrivacySecurity.extension?Privacy_LocalNetwork"
            }
            _ => "x-apple.systempreferences:com.apple.settings.PrivacySecurity.extension",
        }
    }

    pub fn open_settings(id: &str) -> Result<String, String> {
        let url = settings_url_for(id);
        let _ = BUNDLE_ID;
        Command::new("/usr/bin/open")
            .arg(url)
            .stdin(Stdio::null())
            .stdout(Stdio::null())
            .stderr(Stdio::null())
            .spawn()
            .map_err(|e| format!("打开系统设置失败: {e}"))?;
        Ok("已打开 macOS「系统设置」对应页面".to_string())
    }

    pub fn request_permission(id: &str) -> Result<String, String> {
        match id {
            "notifications" => {
                if !is_bundled_macos_app() {
                    return open_settings(id);
                }
                let (st, _) = query_notification_status();
                if st == PermissionStatus::Denied {
                    let _ = open_settings(id);
                    return Ok("通知权限此前已被关闭，已打开系统通知设置页面".to_string());
                }
                let center = UNUserNotificationCenter::currentNotificationCenter();
                let opts = UNAuthorizationOptions::Alert
                    | UNAuthorizationOptions::Sound
                    | UNAuthorizationOptions::Badge;
                let block = RcBlock::new(|_granted: Bool, _err: *mut objc2_foundation::NSError| {});
                center.requestAuthorizationWithOptions_completionHandler(opts, &block);
                Ok("已请求 macOS 通知权限，请在系统弹窗中允许".to_string())
            }
            "microphone" => request_av_media_access("soun"),
            "camera" => request_av_media_access("vide"),
            "accessibility" => {
                if prompt_accessibility() {
                    Ok("辅助功能权限已授权".to_string())
                } else {
                    let _ = open_settings(id);
                    Ok("已触发辅助功能提示并打开系统设置，请勾选 Hive".to_string())
                }
            }
            "screen" => {
                if query_screen_recording_granted() {
                    Ok("录屏权限已授权".to_string())
                } else {
                    unsafe {
                        let _ = CGRequestScreenCaptureAccess();
                    }
                    let _ = open_settings(id);
                    Ok("已触发录屏权限请求并打开系统设置，授权后需重启 Hive".to_string())
                }
            }
            "full-disk-access" => open_settings(id),
            "automation" => {
                trigger_automation_prompt();
                Ok("已发送 Apple Events 探测请求；若未弹窗可点击「系统设置」检查 Hive".to_string())
            }
            "local-network" => {
                trigger_local_network_prompt();
                Ok("已发送本地网络探测包；若未出现系统弹窗可点击「系统设置」勾选 Hive".to_string())
            }
            _ => open_settings(id),
        }
    }

    pub fn collect_permissions(hive_home: &Path) -> OsPermissionsSnapshot {
        let (notif_status, notif_detail) = query_notification_status();
        let mic_status = query_av_media_status("soun");
        let cam_status = query_av_media_status("vide");
        let screen_status = if query_screen_recording_granted() {
            PermissionStatus::Granted
        } else {
            PermissionStatus::NotDetermined
        };
        let ax_status = if query_accessibility_trusted() {
            PermissionStatus::Granted
        } else {
            PermissionStatus::NotDetermined
        };
        let fda_status = if query_full_disk_access_granted() {
            PermissionStatus::Granted
        } else {
            PermissionStatus::NotDetermined
        };

        let pty_host_warning = match check_pty_host_attribution_health(hive_home) {
            PtyHostAttributionHealth::StaleBinary { pid, reason } => Some(format!(
                "检测到后台常驻 PTY 服务 (PID {pid}) 来自旧版 Hive 安装（{reason}），可能导致新授予的麦克风/磁盘/自动化权限无法传递给终端内 Agent。建议点击右侧按钮重启 PTY 服务（会关闭当前运行中的终端标签页）。"
            )),
            PtyHostAttributionHealth::Healthy { .. } | PtyHostAttributionHealth::NotRunning => None,
        };

        let items = vec![
            OsPermissionItem {
                id: "microphone",
                label: "麦克风 (Microphone)",
                description: "供 agy Voice 语音对话、音频录制、Whisper/sox/ffmpeg 等终端语音工具使用。",
                status: mic_status,
                detail: if mic_status == PermissionStatus::Granted {
                    "已授权，终端内运行的 agy Voice 可继承 Hive 麦克风权限。".to_string()
                } else {
                    "agy Voice 语音交互必需；未授权时可能连接成功但无声。".to_string()
                },
                action_label: Some("请求权限"),
                can_open_settings: true,
            },
            OsPermissionItem {
                id: "notifications",
                label: "系统通知 (Notifications)",
                description: "用于智能体完成任务、等待人工决策或触发器命中时推送桌面通知并支持点击跳转。",
                status: notif_status,
                detail: notif_detail,
                action_label: Some("请求权限"),
                can_open_settings: true,
            },
            OsPermissionItem {
                id: "local-network",
                label: "本地网络 (Local Network)",
                description: "允许终端与 Agent 访问局域网开发服务、真机调试端口或 mDNS 设备。macOS 不公开该权限查询状态。",
                status: PermissionStatus::PromptRequired,
                detail: "点击「触发探测」主动唤起系统弹窗，或直接前往系统设置勾选 Hive。".to_string(),
                action_label: Some("触发探测"),
                can_open_settings: true,
            },
            OsPermissionItem {
                id: "full-disk-access",
                label: "完全磁盘访问 (Full Disk Access)",
                description: "终端与 Agent 读取桌面、文稿、外置磁盘或其他应用数据时继承 Hive 权限，授权后可大幅减少重复弹窗。",
                status: fda_status,
                detail: if fda_status == PermissionStatus::Granted {
                    "已具备完全磁盘访问权限。".to_string()
                } else {
                    "系统不支持自动弹窗，请点击「系统设置」手动勾选 Hive 并重启。".to_string()
                },
                action_label: None,
                can_open_settings: true,
            },
            OsPermissionItem {
                id: "accessibility",
                label: "辅助功能 (Accessibility)",
                description: "供终端内 GUI 自动化脚本、窗口控制与按键模拟工具使用。",
                status: ax_status,
                detail: if ax_status == PermissionStatus::Granted {
                    "已授权辅助功能。".to_string()
                } else {
                    "按需开启；如使用自动化脚本控制其他 App 可点击请求。".to_string()
                },
                action_label: Some("请求权限"),
                can_open_settings: true,
            },
            OsPermissionItem {
                id: "screen",
                label: "录屏与系统录音 (Screen Recording)",
                description: "供终端内截图、视觉自动化与界面检查工具使用。",
                status: screen_status,
                detail: if screen_status == PermissionStatus::Granted {
                    "已授权录屏权限。".to_string()
                } else {
                    "按需开启；授权后需重启 Hive 生效。".to_string()
                },
                action_label: Some("请求权限"),
                can_open_settings: true,
            },
            OsPermissionItem {
                id: "automation",
                label: "自动化 (Automation / Apple Events)",
                description: "供 osascript 等脚本控制其他本地 macOS 应用。macOS 不公开该权限查询状态。",
                status: PermissionStatus::PromptRequired,
                detail: "点击「触发弹窗」向 System Events 发送探测请求。".to_string(),
                action_label: Some("触发弹窗"),
                can_open_settings: true,
            },
            OsPermissionItem {
                id: "camera",
                label: "摄像头 (Camera)",
                description: "供本地 WebView 调试或终端摄像头工具使用。",
                status: cam_status,
                detail: if cam_status == PermissionStatus::Granted {
                    "已授权摄像头权限。".to_string()
                } else {
                    "按需开启。".to_string()
                },
                action_label: Some("请求权限"),
                can_open_settings: true,
            },
        ];

        OsPermissionsSnapshot {
            platform_name: "macOS",
            platform_summary: "终端与 Agent CLI 子进程会继承 Hive.app 的 macOS TCC 隐私权限。建议至少授予「麦克风」与「系统通知」权限。",
            items,
            pty_host_warning,
        }
    }
}

#[cfg(target_os = "windows")]
mod windows {
    use super::{OsPermissionItem, OsPermissionsSnapshot, PermissionStatus};
    use std::process::{Command, Stdio};

    fn query_consent_store(capability: &str) -> (PermissionStatus, String) {
        let base_key = format!(
            r"HKCU\Software\Microsoft\Windows\CurrentVersion\CapabilityAccessManager\ConsentStore\{capability}"
        );
        let non_packaged_key = format!(r"{base_key}\NonPackaged");

        let read_val = |key: &str| -> Option<String> {
            let out = Command::new("reg")
                .args(["query", key, "/v", "Value"])
                .stdin(Stdio::null())
                .stderr(Stdio::null())
                .output()
                .ok()?;
            if !out.status.success() {
                return None;
            }
            let txt = String::from_utf8_lossy(&out.stdout);
            for line in txt.lines() {
                let parts: Vec<&str> = line.split_whitespace().collect();
                if parts.len() >= 3 && parts[0].eq_ignore_ascii_case("Value") {
                    return Some(parts[2..].join(" "));
                }
            }
            None
        };

        let global_val = read_val(&base_key);
        let desktop_val = read_val(&non_packaged_key);
        if global_val
            .as_deref()
            .map(|v| v.eq_ignore_ascii_case("Deny"))
            .unwrap_or(false)
        {
            return (
                PermissionStatus::Denied,
                "Windows 系统级开关已关闭，请前往「设置 → 隐私和安全性」开启。".to_string(),
            );
        }
        if desktop_val
            .as_deref()
            .map(|v| v.eq_ignore_ascii_case("Deny"))
            .unwrap_or(false)
        {
            return (
                PermissionStatus::Denied,
                "「允许桌面应用访问」已关闭，请在 Windows 隐私设置中重新开启。".to_string(),
            );
        }
        if desktop_val
            .as_deref()
            .map(|v| v.eq_ignore_ascii_case("Allow"))
            .unwrap_or(false)
            || global_val
                .as_deref()
                .map(|v| v.eq_ignore_ascii_case("Allow"))
                .unwrap_or(false)
        {
            return (
                PermissionStatus::Granted,
                "已允许桌面应用访问。".to_string(),
            );
        }
        (
            PermissionStatus::Ready,
            "未检测到限制；如遇异常可点击「系统设置」检查隐私开关。".to_string(),
        )
    }

    pub fn open_permission_settings(id: &str) -> Result<String, String> {
        let uri = match id {
            "microphone" => "ms-settings:privacy-microphone",
            "camera" => "ms-settings:privacy-webcam",
            "notifications" => "ms-settings:notifications",
            "local-network" => "ms-settings:network-status",
            _ => "ms-settings:privacy",
        };
        Command::new("cmd")
            .args(["/C", "start", "", uri])
            .stdin(Stdio::null())
            .stdout(Stdio::null())
            .stderr(Stdio::null())
            .spawn()
            .map_err(|e| format!("打开 Windows 设置失败: {e}"))?;
        Ok(format!("已打开 Windows 设置 ({uri})"))
    }

    pub fn collect_permissions() -> OsPermissionsSnapshot {
        let (mic_status, mic_detail) = query_consent_store("microphone");
        let (cam_status, cam_detail) = query_consent_store("webcam");

        let items = vec![
            OsPermissionItem {
                id: "microphone",
                label: "麦克风（桌面应用权限）",
                description: "供 agy Voice 语音交互及终端内音频工具访问麦克风。",
                status: mic_status,
                detail: mic_detail,
                action_label: None,
                can_open_settings: true,
            },
            OsPermissionItem {
                id: "notifications",
                label: "系统通知",
                description: "用于智能体任务完成或触发器事件时推送 Windows 桌面通知。",
                status: PermissionStatus::Ready,
                detail: "可在 Windows「设置 → 系统 → 通知」中管理通知横幅与专注助手。".to_string(),
                action_label: None,
                can_open_settings: true,
            },
            OsPermissionItem {
                id: "camera",
                label: "摄像头（桌面应用权限）",
                description: "供本地 WebView 调试或终端视频采集工具访问摄像头。",
                status: cam_status,
                detail: cam_detail,
                action_label: None,
                can_open_settings: true,
            },
            OsPermissionItem {
                id: "local-network",
                label: "网络与防火墙",
                description: "如终端工具访问局域网服务受限，请检查 Windows Defender 防火墙入站/出站规则。",
                status: PermissionStatus::Ready,
                detail: "桌面应用默认允许出站访问。".to_string(),
                action_label: None,
                can_open_settings: true,
            },
        ];

        OsPermissionsSnapshot {
            platform_name: "Windows",
            platform_summary: "Windows 桌面应用通过「隐私和安全性 → 允许桌面应用访问」统一控制设备权限，无需逐个进程单独弹窗。",
            items,
            pty_host_warning: None,
        }
    }
}

#[cfg(target_os = "linux")]
mod linux {
    use super::{OsPermissionItem, OsPermissionsSnapshot, PermissionStatus};
    use std::path::PathBuf;
    use std::process::{Command, Stdio};

    fn check_audio_stack() -> (PermissionStatus, String) {
        if let Ok(xdg) = std::env::var("XDG_RUNTIME_DIR") {
            let dir = PathBuf::from(&xdg);
            if dir.join("pipewire-0").exists() {
                return (
                    PermissionStatus::Ready,
                    "检测到 PipeWire 音频服务在线，终端语音工具可直接访问麦克风。".to_string(),
                );
            }
            if dir.join("pulse/native").exists() {
                return (
                    PermissionStatus::Ready,
                    "检测到 PulseAudio 音频服务在线，终端语音工具可直接访问麦克风。".to_string(),
                );
            }
        }
        if let Ok(out) = Command::new("pactl")
            .arg("info")
            .stdin(Stdio::null())
            .stderr(Stdio::null())
            .output()
            && out.status.success()
        {
            return (
                PermissionStatus::Ready,
                "pactl 检测音频服务正常。".to_string(),
            );
        }
        (
            PermissionStatus::Unavailable,
            "未检测到 PipeWire/PulseAudio 服务，请确认音频守护进程已启动且当前用户在 audio 组。".to_string(),
        )
    }

    fn check_notifications_stack() -> (PermissionStatus, String) {
        let has_dbus = std::env::var("DBUS_SESSION_BUS_ADDRESS")
            .map(|s| !s.trim().is_empty())
            .unwrap_or(false)
            || std::env::var("XDG_RUNTIME_DIR")
                .map(|d| PathBuf::from(d).join("bus").exists())
                .unwrap_or(false);
        let has_notify_send = Command::new("which")
            .arg("notify-send")
            .stdin(Stdio::null())
            .stdout(Stdio::null())
            .stderr(Stdio::null())
            .status()
            .map(|s| s.success())
            .unwrap_or(false);
        if has_dbus && has_notify_send {
            (
                PermissionStatus::Ready,
                "D-Bus 会话总线与 notify-send 均已就绪。".to_string(),
            )
        } else if has_dbus {
            (
                PermissionStatus::Ready,
                "D-Bus 会话总线已就绪（建议安装 libnotify / notify-send 以增强兼容性）。".to_string(),
            )
        } else {
            (
                PermissionStatus::Unavailable,
                "未检测到桌面 D-Bus 会话总线，无头环境下将无法弹出桌面通知。".to_string(),
            )
        }
    }

    fn check_display_session() -> (PermissionStatus, String) {
        if std::env::var("WAYLAND_DISPLAY")
            .map(|s| !s.trim().is_empty())
            .unwrap_or(false)
        {
            (
                PermissionStatus::PromptRequired,
                "当前运行在 Wayland 会话：截图与屏幕共享由 xdg-desktop-portal 按次授权。".to_string(),
            )
        } else if std::env::var("DISPLAY")
            .map(|s| !s.trim().is_empty())
            .unwrap_or(false)
        {
            (
                PermissionStatus::Ready,
                "当前运行在 X11 会话：桌面截图与剪贴板默认可用。".to_string(),
            )
        } else {
            (
                PermissionStatus::Unavailable,
                "未检测到 Wayland/X11 图形会话环境变量。".to_string(),
            )
        }
    }

    pub fn request_or_guide(id: &str) -> Result<String, String> {
        let msg = match id {
            "microphone" => "Linux 麦克风由 PipeWire/PulseAudio 控制，可使用 pavucontrol 或系统声音设置选择输入设备。",
            "notifications" => "Linux 通知由桌面环境（GNOME/KDE/dunst/mako）管理，请确保已启动通知守护进程。",
            "screen" => "Wayland 下需安装 xdg-desktop-portal 及对应桌面后端，并在截图/共享时点击允许。",
            _ => "Linux 遵循标准 POSIX 与桌面 Portal 权限模型。",
        };
        Ok(msg.to_string())
    }

    pub fn collect_permissions() -> OsPermissionsSnapshot {
        let (mic_status, mic_detail) = check_audio_stack();
        let (notif_status, notif_detail) = check_notifications_stack();
        let (screen_status, screen_detail) = check_display_session();

        let items = vec![
            OsPermissionItem {
                id: "microphone",
                label: "音频输入 / 麦克风 (PipeWire / PulseAudio)",
                description: "供 agy Voice 语音对话及终端录音工具使用。",
                status: mic_status,
                detail: mic_detail,
                action_label: None,
                can_open_settings: false,
            },
            OsPermissionItem {
                id: "notifications",
                label: "桌面通知服务 (D-Bus / libnotify)",
                description: "用于智能体任务完成与触发器提醒。",
                status: notif_status,
                detail: notif_detail,
                action_label: None,
                can_open_settings: false,
            },
            OsPermissionItem {
                id: "screen",
                label: "图形会话与屏幕共享 (Wayland / X11)",
                description: "检测当前图形会话类型及屏幕采集/剪贴板能力。",
                status: screen_status,
                detail: screen_detail,
                action_label: None,
                can_open_settings: false,
            },
        ];

        OsPermissionsSnapshot {
            platform_name: "Linux",
            platform_summary: "Linux 无集中式 TCC 权限弹窗，设备与桌面能力由 PipeWire/PulseAudio、D-Bus 与 xdg-desktop-portal 提供。",
            items,
            pty_host_warning: None,
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_collect_os_permissions_returns_platform_items() {
        let tmp = tempfile::tempdir().unwrap();
        let snap = collect_os_permissions(tmp.path());
        assert!(!snap.platform_name.is_empty());
        assert!(!snap.items.is_empty());
        assert!(snap.items.iter().any(|i| i.id == "microphone"));
        assert!(snap.items.iter().any(|i| i.id == "notifications"));
    }
}
