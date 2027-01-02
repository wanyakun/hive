use gpui::{Hsla, Rgba, WindowAppearance, hsla, rgba};
use serde::{Deserialize, Serialize};
use std::collections::BTreeMap;
use std::path::{Path, PathBuf};

use crate::models::{ProjectGroup, QuickCommand, SavedSessionTabs};

/// Minimum width constraints for workspace panels (no artificial maximum cap; upper bound adapts to window width).
pub const MIN_LEFT_SIDEBAR_WIDTH: f32 = 200.0;
pub const MIN_RIGHT_INSPECTOR_WIDTH: f32 = 260.0;
pub const MIN_CENTER_STAGE_WIDTH: f32 = 320.0;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize, Default)]
#[serde(rename_all = "kebab-case")]
pub enum ThemeId {
    #[default]
    System,
    HiveLight,
    HiveDark,
    TokyoNight,
    CatppuccinMocha,
    CatppuccinLatte,
    Nord,
    GruvboxDark,
    GruvboxLight,
}

impl ThemeId {
    pub const ALL: &'static [ThemeId] = &[
        ThemeId::System,
        ThemeId::HiveLight,
        ThemeId::HiveDark,
        ThemeId::TokyoNight,
        ThemeId::CatppuccinMocha,
        ThemeId::CatppuccinLatte,
        ThemeId::Nord,
        ThemeId::GruvboxDark,
        ThemeId::GruvboxLight,
    ];

    pub fn display_name(self) -> &'static str {
        match self {
            Self::System => "跟随系统 (System)",
            Self::HiveLight => "Hive 浅色 (Light)",
            Self::HiveDark => "Hive 深色 (Dark)",
            Self::TokyoNight => "Tokyo Night",
            Self::CatppuccinMocha => "Catppuccin Mocha",
            Self::CatppuccinLatte => "Catppuccin Latte",
            Self::Nord => "Nord",
            Self::GruvboxDark => "Gruvbox Dark",
            Self::GruvboxLight => "Gruvbox Light",
        }
    }

    #[allow(dead_code)]
    pub fn short_label(self) -> &'static str {
        match self {
            Self::System => "System",
            Self::HiveLight => "Hive Light",
            Self::HiveDark => "Hive Dark",
            Self::TokyoNight => "Tokyo Night",
            Self::CatppuccinMocha => "Mocha",
            Self::CatppuccinLatte => "Latte",
            Self::Nord => "Nord",
            Self::GruvboxDark => "Gruvbox",
            Self::GruvboxLight => "Gruvbox Lt",
        }
    }

    #[allow(dead_code)]
    pub fn next(self) -> Self {
        let idx = Self::ALL.iter().position(|t| *t == self).unwrap_or(0);
        Self::ALL[(idx + 1) % Self::ALL.len()]
    }

    pub fn resolve(self, appearance: WindowAppearance) -> ThemePalette {
        let effective = match self {
            Self::System => match appearance {
                WindowAppearance::Light | WindowAppearance::VibrantLight => Self::HiveLight,
                WindowAppearance::Dark | WindowAppearance::VibrantDark => Self::HiveDark,
            },
            other => other,
        };
        ThemePalette::for_concrete(effective)
    }
}

#[derive(Debug, Clone, Copy)]
#[allow(dead_code)]
pub struct ThemePalette {
    pub id: ThemeId,
    pub is_dark: bool,
    /// Outer shell frame: left column (rail + sidebar + header), 36px top headers, 24px status bar
    /// (Hive Light #f5f5f5, Hive Dark #2a2a2a matching Orca `--worktree-sidebar` / `--shell-frame`)
    pub bg_shell: Hsla,
    /// Inputs and inline cards resting directly on `bg_shell`
    /// (Hive Light #ffffff, Hive Dark #343434 matching Orca `bg-worktree-sidebar-foreground/5`)
    pub bg_shell_input: Hsla,
    /// Pointer hover highlight on `bg_shell` rows & controls
    /// (Hive Light #eaeaea, Hive Dark #353535 matching Orca `--worktree-sidebar-accent`)
    pub bg_shell_hover: Hsla,
    /// Active selection row / tab pill on `bg_shell`
    /// (Hive Light #e0e0e0, Hive Dark #424242)
    pub bg_shell_active: Hsla,
    /// Main non-terminal center canvas & recessed form inputs
    /// (Hive Light #ffffff, Hive Dark #121212 neutral Orca dark canvas without blue tint)
    pub bg_canvas: Hsla,
    /// Code editor surface (Hive Light #ffffff, Hive Dark #1e1e1e matching Orca `--editor-surface`)
    pub bg_editor: Hsla,
    /// Right inspector panel & secondary surfaces (Hive Light #f5f5f5, Hive Dark #171717 Orca `--sidebar`)
    pub bg_sidebar: Hsla,
    /// Elevated cards, popovers, modals
    pub bg_elevated: Hsla,
    /// Subtle hover highlight on `bg_sidebar` / `bg_elevated` / `bg_canvas`
    pub bg_hover: Hsla,
    /// Active selection row / button on `bg_sidebar` / `bg_elevated` / `bg_canvas`
    pub bg_active: Hsla,
    /// 1px hairline border for internal cards & rows (Hive Light #e5e5e5, Hive Dark #ffffff14)
    pub border: Hsla,
    /// Opaque 1px structural divider between outer shell columns, headers, statusbar, and split panes
    /// (Hive Light #e5e5e5, Hive Dark #3e3e42 matching Orca terminal/panel seam dividers)
    pub border_panel: Hsla,
    /// Stronger border for focused inputs / active panels
    pub border_strong: Hsla,
    /// Primary text
    pub text_primary: Hsla,
    /// Secondary text
    pub text_secondary: Hsla,
    /// Muted hints / metadata
    pub text_muted: Hsla,
    /// Primary brand accent
    pub accent: Hsla,
    /// Translucent accent chip fill
    pub accent_bg: Hsla,
    /// Semantic status colors
    pub success: Hsla,
    pub success_bg: Hsla,
    pub warning: Hsla,
    pub warning_bg: Hsla,
    pub danger: Hsla,
    pub danger_bg: Hsla,
    pub info: Hsla,
    pub info_bg: Hsla,
    #[allow(dead_code)]
    pub purple: Hsla,
    /// Diff highlights
    pub diff_add_bg: Hsla,
    pub diff_add_fg: Hsla,
    pub diff_del_bg: Hsla,
    pub diff_del_fg: Hsla,
    pub diff_hunk_bg: Hsla,
    /// Terminal specific palette (synchronized on theme hot-switch!)
    pub term_bg: Hsla,
    pub term_fg: Hsla,
    pub term_cursor: Hsla,
    pub term_selection: Hsla,
    pub ansi: [Hsla; 16],
    /// Syntect built-in theme name synchronized with this palette
    pub syntect_theme: &'static str,
}

#[inline]
pub fn hex(v: u32) -> Hsla {
    Rgba {
        r: ((v >> 16) & 0xff) as f32 / 255.0,
        g: ((v >> 8) & 0xff) as f32 / 255.0,
        b: (v & 0xff) as f32 / 255.0,
        a: 1.0,
    }
    .into()
}

#[inline]
pub fn hex_a(v: u32) -> Hsla {
    rgba(v).into()
}

impl ThemePalette {
    pub fn for_concrete(id: ThemeId) -> Self {
        match id {
            ThemeId::HiveLight | ThemeId::System => Self {
                id: ThemeId::HiveLight,
                is_dark: false,
                bg_shell: hex(0xf5f5f5),
                bg_shell_input: hex(0xffffff),
                bg_shell_hover: hex(0xeaeaea),
                bg_shell_active: hex(0xe0e0e0),
                bg_canvas: hex(0xffffff),
                bg_editor: hex(0xffffff),
                bg_sidebar: hex(0xf5f5f5),
                bg_elevated: hex(0xffffff),
                bg_hover: hex(0xf0f0f0),
                bg_active: hex(0xeaeaea),
                border: hex(0xe5e5e5),
                border_panel: hex(0xe5e5e5),
                border_strong: hex(0xd4d4d8),
                text_primary: hex(0x0a0a0a),
                text_secondary: hex(0x525252),
                text_muted: hex(0x696969),
                accent: hex(0x007acc),
                accent_bg: hex_a(0x007acc1a),
                success: hex(0x147638),
                success_bg: hex_a(0x1476381a),
                warning: hex(0xca8a04),
                warning_bg: hex_a(0xca8a041a),
                danger: hex(0xe40014),
                danger_bg: hex_a(0xe400141a),
                info: hex(0x3b82f6),
                info_bg: hex_a(0x3b82f61a),
                purple: hex(0x7c3aed),
                diff_add_bg: hex_a(0x587c0c21),
                diff_add_fg: hex(0x587c0c),
                diff_del_bg: hex_a(0xad07071c),
                diff_del_fg: hex(0xad0707),
                diff_hunk_bg: hex_a(0x007acc14),
                term_bg: hex(0xffffff),
                term_fg: hex(0x2e3434),
                term_cursor: hex(0x2e3434),
                term_selection: hex_a(0xaccef788),
                ansi: [
                    hex(0x2e3436),
                    hex(0xcc0000),
                    hex(0x4e9a06),
                    hex(0x8e7700),
                    hex(0x3465a4),
                    hex(0x75507b),
                    hex(0x05727e),
                    hex(0x6a6a6a),
                    hex(0x555753),
                    hex(0xef2929),
                    hex(0x1b7a1b),
                    hex(0x6d5a00),
                    hex(0x204a87),
                    hex(0xad7fa8),
                    hex(0x034b50),
                    hex(0x3d3d3d),
                ],
                syntect_theme: "InspiredGitHub",
            },
            ThemeId::HiveDark => Self {
                id: ThemeId::HiveDark,
                is_dark: true,
                bg_shell: hex(0x2a2a2a),
                bg_shell_input: hex(0x343434),
                bg_shell_hover: hex(0x353535),
                bg_shell_active: hex(0x424242),
                bg_canvas: hex(0x121212),
                bg_editor: hex(0x1e1e1e),
                bg_sidebar: hex(0x171717),
                bg_elevated: hex(0x1f1f23),
                bg_hover: hex(0x262626),
                bg_active: hex(0x353535),
                border: hex_a(0xffffff14),
                border_panel: hex(0x3e3e42),
                border_strong: hex_a(0xffffff26),
                text_primary: hex(0xf0f0f0),
                text_secondary: hex(0xc5c8c6),
                text_muted: hex(0xacacac),
                accent: hex(0x61afef),
                accent_bg: hex_a(0x61afef26),
                success: hex(0x98c379),
                success_bg: hex_a(0x98c37924),
                warning: hex(0xf0c674),
                warning_bg: hex_a(0xf0c67424),
                danger: hex(0xe06c75),
                danger_bg: hex_a(0xe06c7524),
                info: hex(0x7aa6da),
                info_bg: hex_a(0x7aa6da24),
                purple: hex(0xc397d8),
                diff_add_bg: hex_a(0x98c37924),
                diff_add_fg: hex(0x98c379),
                diff_del_bg: hex_a(0xe06c7526),
                diff_del_fg: hex(0xe06c75),
                diff_hunk_bg: hex_a(0x61afef20),
                term_bg: hex(0x282c34),
                term_fg: hex(0xffffff),
                term_cursor: hex(0xffffff),
                term_selection: hex_a(0x52627a8c),
                ansi: [
                    hex(0x1d1f21),
                    hex(0xcc6666),
                    hex(0xb5bd68),
                    hex(0xf0c674),
                    hex(0x81a2be),
                    hex(0xb294bb),
                    hex(0x8abeb7),
                    hex(0xc5c8c6),
                    hex(0x666666),
                    hex(0xd54e53),
                    hex(0xb9ca4a),
                    hex(0xe7c547),
                    hex(0x7aa6da),
                    hex(0xc397d8),
                    hex(0x70c0b1),
                    hex(0xeaeaea),
                ],
                syntect_theme: "base16-ocean.dark",
            },
            ThemeId::TokyoNight => Self {
                id: ThemeId::TokyoNight,
                is_dark: true,
                bg_shell: hex(0x16161e),
                bg_shell_input: hex(0x24283b),
                bg_shell_hover: hex(0x292e42),
                bg_shell_active: hex(0x33467c),
                bg_canvas: hex(0x1a1b26),
                bg_editor: hex(0x1a1b26),
                bg_sidebar: hex(0x16161e),
                bg_elevated: hex(0x24283b),
                bg_hover: hex(0x292e42),
                bg_active: hex(0x33467c),
                border: hex(0x292e42),
                border_panel: hex(0x292e42),
                border_strong: hex(0x3b4261),
                text_primary: hex(0xc0caf5),
                text_secondary: hex(0x9aa5ce),
                text_muted: hex(0x565f89),
                accent: hex(0x7aa2f7),
                accent_bg: hex_a(0x7aa2f724),
                success: hex(0x9ece6a),
                success_bg: hex_a(0x9ece6a24),
                warning: hex(0xe0af68),
                warning_bg: hex_a(0xe0af6824),
                danger: hex(0xf7768e),
                danger_bg: hex_a(0xf7768e24),
                info: hex(0x7dcfff),
                info_bg: hex_a(0x7dcfff24),
                purple: hex(0xbb9af7),
                diff_add_bg: hex_a(0x9ece6a24),
                diff_add_fg: hex(0x9ece6a),
                diff_del_bg: hex_a(0xf7768e24),
                diff_del_fg: hex(0xf7768e),
                diff_hunk_bg: hex_a(0x7aa2f724),
                term_bg: hex(0x1a1b26),
                term_fg: hex(0xc0caf5),
                term_cursor: hex(0x7aa2f7),
                term_selection: hex_a(0x33467c99),
                ansi: [
                    hex(0x15161e),
                    hex(0xf7768e),
                    hex(0x9ece6a),
                    hex(0xe0af68),
                    hex(0x7aa2f7),
                    hex(0xbb9af7),
                    hex(0x7dcfff),
                    hex(0xa9b1d6),
                    hex(0x414868),
                    hex(0xf7768e),
                    hex(0x9ece6a),
                    hex(0xe0af68),
                    hex(0x7aa2f7),
                    hex(0xbb9af7),
                    hex(0x7dcfff),
                    hex(0xc0caf5),
                ],
                syntect_theme: "base16-ocean.dark",
            },
            ThemeId::CatppuccinMocha => Self {
                id: ThemeId::CatppuccinMocha,
                is_dark: true,
                bg_shell: hex(0x181825),
                bg_shell_input: hex(0x313244),
                bg_shell_hover: hex(0x313244),
                bg_shell_active: hex(0x45475a),
                bg_canvas: hex(0x1e1e2e),
                bg_editor: hex(0x1e1e2e),
                bg_sidebar: hex(0x181825),
                bg_elevated: hex(0x313244),
                bg_hover: hex(0x313244),
                bg_active: hex(0x45475a),
                border: hex(0x313244),
                border_panel: hex(0x313244),
                border_strong: hex(0x585b70),
                text_primary: hex(0xcdd6f4),
                text_secondary: hex(0xa6adc8),
                text_muted: hex(0x6c7086),
                accent: hex(0x89b4fa),
                accent_bg: hex_a(0x89b4fa24),
                success: hex(0xa6e3a1),
                success_bg: hex_a(0xa6e3a124),
                warning: hex(0xf9e2af),
                warning_bg: hex_a(0xf9e2af24),
                danger: hex(0xf38ba8),
                danger_bg: hex_a(0xf38ba824),
                info: hex(0x89dceb),
                info_bg: hex_a(0x89dceb24),
                purple: hex(0xcba6f7),
                diff_add_bg: hex_a(0xa6e3a124),
                diff_add_fg: hex(0xa6e3a1),
                diff_del_bg: hex_a(0xf38ba824),
                diff_del_fg: hex(0xf38ba8),
                diff_hunk_bg: hex_a(0x89b4fa24),
                term_bg: hex(0x1e1e2e),
                term_fg: hex(0xcdd6f4),
                term_cursor: hex(0xf5e0dc),
                term_selection: hex_a(0x585b7088),
                ansi: [
                    hex(0x45475a),
                    hex(0xf38ba8),
                    hex(0xa6e3a1),
                    hex(0xf9e2af),
                    hex(0x89b4fa),
                    hex(0xf5c2e7),
                    hex(0x94e2d5),
                    hex(0xbac2de),
                    hex(0x585b70),
                    hex(0xf38ba8),
                    hex(0xa6e3a1),
                    hex(0xf9e2af),
                    hex(0x89b4fa),
                    hex(0xf5c2e7),
                    hex(0x94e2d5),
                    hex(0xa6adc8),
                ],
                syntect_theme: "base16-mocha.dark",
            },
            ThemeId::CatppuccinLatte => Self {
                id: ThemeId::CatppuccinLatte,
                is_dark: false,
                bg_shell: hex(0xe6e9ef),
                bg_shell_input: hex(0xeff1f5),
                bg_shell_hover: hex(0xdce0e8),
                bg_shell_active: hex(0xccd0da),
                bg_canvas: hex(0xeff1f5),
                bg_editor: hex(0xeff1f5),
                bg_sidebar: hex(0xe6e9ef),
                bg_elevated: hex(0xffffff),
                bg_hover: hex(0xdce0e8),
                bg_active: hex(0xccd0da),
                border: hex(0xccd0da),
                border_panel: hex(0xccd0da),
                border_strong: hex(0xbcc0cc),
                text_primary: hex(0x4c4f69),
                text_secondary: hex(0x5c5f77),
                text_muted: hex(0x8c8fa1),
                accent: hex(0x1e66f5),
                accent_bg: hex_a(0x1e66f51c),
                success: hex(0x40a02b),
                success_bg: hex_a(0x40a02b1c),
                warning: hex(0xdf8e1d),
                warning_bg: hex_a(0xdf8e1d1c),
                danger: hex(0xd20f39),
                danger_bg: hex_a(0xd20f391c),
                info: hex(0x04a5e5),
                info_bg: hex_a(0x04a5e51c),
                purple: hex(0x8839ef),
                diff_add_bg: hex_a(0x40a02b1f),
                diff_add_fg: hex(0x40a02b),
                diff_del_bg: hex_a(0xd20f391f),
                diff_del_fg: hex(0xd20f39),
                diff_hunk_bg: hex_a(0x1e66f51a),
                term_bg: hex(0xeff1f5),
                term_fg: hex(0x4c4f69),
                term_cursor: hex(0xdc8a78),
                term_selection: hex_a(0xacb0be66),
                ansi: [
                    hex(0x5c5f77),
                    hex(0xd20f39),
                    hex(0x40a02b),
                    hex(0xdf8e1d),
                    hex(0x1e66f5),
                    hex(0xea76cb),
                    hex(0x179299),
                    hex(0xacb0be),
                    hex(0x6c6f85),
                    hex(0xd20f39),
                    hex(0x40a02b),
                    hex(0xdf8e1d),
                    hex(0x1e66f5),
                    hex(0xea76cb),
                    hex(0x179299),
                    hex(0xbcc0cc),
                ],
                syntect_theme: "Solarized (light)",
            },
            ThemeId::Nord => Self {
                id: ThemeId::Nord,
                is_dark: true,
                bg_shell: hex(0x272c36),
                bg_shell_input: hex(0x3b4252),
                bg_shell_hover: hex(0x434c5e),
                bg_shell_active: hex(0x4c566a),
                bg_canvas: hex(0x2e3440),
                bg_editor: hex(0x2e3440),
                bg_sidebar: hex(0x272c36),
                bg_elevated: hex(0x3b4252),
                bg_hover: hex(0x434c5e),
                bg_active: hex(0x4c566a),
                border: hex(0x3b4252),
                border_panel: hex(0x3b4252),
                border_strong: hex(0x4c566a),
                text_primary: hex(0xeceff4),
                text_secondary: hex(0xd8dee9),
                text_muted: hex(0x8892a4),
                accent: hex(0x88c0d0),
                accent_bg: hex_a(0x88c0d024),
                success: hex(0xa3be8c),
                success_bg: hex_a(0xa3be8c24),
                warning: hex(0xebcb8b),
                warning_bg: hex_a(0xebcb8b24),
                danger: hex(0xbf616a),
                danger_bg: hex_a(0xbf616a24),
                info: hex(0x81a1c1),
                info_bg: hex_a(0x81a1c124),
                purple: hex(0xb48ead),
                diff_add_bg: hex_a(0xa3be8c26),
                diff_add_fg: hex(0xa3be8c),
                diff_del_bg: hex_a(0xbf616a26),
                diff_del_fg: hex(0xbf616a),
                diff_hunk_bg: hex_a(0x81a1c126),
                term_bg: hex(0x2e3440),
                term_fg: hex(0xd8dee9),
                term_cursor: hex(0x88c0d0),
                term_selection: hex_a(0x4c566a99),
                ansi: [
                    hex(0x3b4252),
                    hex(0xbf616a),
                    hex(0xa3be8c),
                    hex(0xebcb8b),
                    hex(0x81a1c1),
                    hex(0xb48ead),
                    hex(0x88c0d0),
                    hex(0xe5e9f0),
                    hex(0x4c566a),
                    hex(0xbf616a),
                    hex(0xa3be8c),
                    hex(0xebcb8b),
                    hex(0x81a1c1),
                    hex(0xb48ead),
                    hex(0x8fbcbb),
                    hex(0xeceff4),
                ],
                syntect_theme: "base16-ocean.dark",
            },
            ThemeId::GruvboxDark => Self {
                id: ThemeId::GruvboxDark,
                is_dark: true,
                bg_shell: hex(0x1d2021),
                bg_shell_input: hex(0x3c3836),
                bg_shell_hover: hex(0x3c3836),
                bg_shell_active: hex(0x504945),
                bg_canvas: hex(0x282828),
                bg_editor: hex(0x282828),
                bg_sidebar: hex(0x1d2021),
                bg_elevated: hex(0x3c3836),
                bg_hover: hex(0x3c3836),
                bg_active: hex(0x504945),
                border: hex(0x3c3836),
                border_panel: hex(0x3c3836),
                border_strong: hex(0x665c54),
                text_primary: hex(0xebdbb2),
                text_secondary: hex(0xd5c4a1),
                text_muted: hex(0x928374),
                accent: hex(0xfe8019),
                accent_bg: hex_a(0xfe801924),
                success: hex(0xb8bb26),
                success_bg: hex_a(0xb8bb2624),
                warning: hex(0xfabd2f),
                warning_bg: hex_a(0xfabd2f24),
                danger: hex(0xfb4934),
                danger_bg: hex_a(0xfb493424),
                info: hex(0x83a598),
                info_bg: hex_a(0x83a59824),
                purple: hex(0xd3869b),
                diff_add_bg: hex_a(0xb8bb2626),
                diff_add_fg: hex(0xb8bb26),
                diff_del_bg: hex_a(0xfb493426),
                diff_del_fg: hex(0xfb4934),
                diff_hunk_bg: hex_a(0x83a59826),
                term_bg: hex(0x282828),
                term_fg: hex(0xebdbb2),
                term_cursor: hex(0xfe8019),
                term_selection: hex_a(0x504945aa),
                ansi: [
                    hex(0x282828),
                    hex(0xcc241d),
                    hex(0x98971a),
                    hex(0xd79921),
                    hex(0x458588),
                    hex(0xb16286),
                    hex(0x689d6a),
                    hex(0xa89984),
                    hex(0x928374),
                    hex(0xfb4934),
                    hex(0xb8bb26),
                    hex(0xfabd2f),
                    hex(0x83a598),
                    hex(0xd3869b),
                    hex(0x8ec07c),
                    hex(0xebdbb2),
                ],
                syntect_theme: "base16-eighties.dark",
            },
            ThemeId::GruvboxLight => Self {
                id: ThemeId::GruvboxLight,
                is_dark: false,
                bg_shell: hex(0xf2e5bc),
                bg_shell_input: hex(0xfbf1c7),
                bg_shell_hover: hex(0xebdbb2),
                bg_shell_active: hex(0xd5c4a1),
                bg_canvas: hex(0xfbf1c7),
                bg_editor: hex(0xfbf1c7),
                bg_sidebar: hex(0xf2e5bc),
                bg_elevated: hex(0xf9f5d7),
                bg_hover: hex(0xebdbb2),
                bg_active: hex(0xd5c4a1),
                border: hex(0xd5c4a1),
                border_panel: hex(0xd5c4a1),
                border_strong: hex(0xbdae93),
                text_primary: hex(0x3c3836),
                text_secondary: hex(0x504945),
                text_muted: hex(0x7c6f64),
                accent: hex(0xaf3a03),
                accent_bg: hex_a(0xaf3a031c),
                success: hex(0x79740e),
                success_bg: hex_a(0x79740e1c),
                warning: hex(0xb57614),
                warning_bg: hex_a(0xb576141c),
                danger: hex(0x9d0006),
                danger_bg: hex_a(0x9d00061c),
                info: hex(0x076678),
                info_bg: hex_a(0x0766781c),
                purple: hex(0x8f3f71),
                diff_add_bg: hex_a(0x79740e20),
                diff_add_fg: hex(0x79740e),
                diff_del_bg: hex_a(0x9d000620),
                diff_del_fg: hex(0x9d0006),
                diff_hunk_bg: hex_a(0x0766781e),
                term_bg: hex(0xfbf1c7),
                term_fg: hex(0x3c3836),
                term_cursor: hex(0xaf3a03),
                term_selection: hex_a(0xd5c4a188),
                ansi: [
                    hex(0x3c3836),
                    hex(0xcc241d),
                    hex(0x98971a),
                    hex(0xd79921),
                    hex(0x458588),
                    hex(0xb16286),
                    hex(0x689d6a),
                    hex(0x7c6f64),
                    hex(0x928374),
                    hex(0x9d0006),
                    hex(0x79740e),
                    hex(0xb57614),
                    hex(0x076678),
                    hex(0x8f3f71),
                    hex(0x427b58),
                    hex(0x282828),
                ],
                syntect_theme: "Solarized (light)",
            },
        }
    }

    pub fn ansi_256_color(&self, idx: u8) -> Hsla {
        if idx < 16 {
            return self.ansi[idx as usize];
        }
        if idx < 232 {
            let n = idx - 16;
            let r_i = n / 36;
            let g_i = (n % 36) / 6;
            let b_i = n % 6;
            let level = |v: u8| -> f32 {
                if v == 0 {
                    0.0
                } else {
                    (55.0 + v as f32 * 40.0) / 255.0
                }
            };
            return Rgba {
                r: level(r_i),
                g: level(g_i),
                b: level(b_i),
                a: 1.0,
            }
            .into();
        }
        let gray = (8.0 + (idx - 232) as f32 * 10.0) / 255.0;
        Rgba {
            r: gray,
            g: gray,
            b: gray,
            a: 1.0,
        }
        .into()
    }

    pub fn dim_color(color: Hsla) -> Hsla {
        hsla(color.h, color.s, color.l, color.a * 0.65)
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq, Default)]
pub struct AgentUserConfig {
    #[serde(default)]
    pub disabled: bool,
    #[serde(default)]
    pub custom_path: String,
    #[serde(default)]
    pub permission_mode: String,
    #[serde(default)]
    pub extra_args: String,
    #[serde(default)]
    pub env_vars: String,
}

#[derive(Debug, Clone, Copy, Serialize, Deserialize, PartialEq, Eq, Default)]
#[serde(rename_all = "kebab-case")]
pub enum MarkdownContentWidth {
    #[default]
    Fluid,
    Wide,
    Standard,
    Compact,
}

impl MarkdownContentWidth {
    pub const ALL: &'static [MarkdownContentWidth] = &[
        MarkdownContentWidth::Fluid,
        MarkdownContentWidth::Wide,
        MarkdownContentWidth::Standard,
        MarkdownContentWidth::Compact,
    ];

    pub fn display_name(self) -> &'static str {
        match self {
            MarkdownContentWidth::Fluid => "自适应面板 (默认)",
            MarkdownContentWidth::Wide => "宽版 (1080px)",
            MarkdownContentWidth::Standard => "标准 (860px)",
            MarkdownContentWidth::Compact => "紧凑 (720px)",
        }
    }

    pub fn max_width_px(self) -> Option<f32> {
        match self {
            MarkdownContentWidth::Fluid => None,
            MarkdownContentWidth::Wide => Some(1080.0),
            MarkdownContentWidth::Standard => Some(860.0),
            MarkdownContentWidth::Compact => Some(720.0),
        }
    }
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct DesktopPrefs {
    #[serde(default, rename = "theme_id", alias = "theme")]
    pub theme: ThemeId,
    #[serde(default = "default_left_width")]
    pub left_width: f32,
    #[serde(default = "default_right_width")]
    pub right_width: f32,
    #[serde(default)]
    pub right_collapsed: bool,
    #[serde(default = "default_sc_worktree_split_ratio")]
    pub sc_worktree_split_ratio: f32,
    #[serde(default, rename = "projects", alias = "pinned_projects")]
    pub pinned_projects: Vec<String>,
    #[serde(default = "QuickCommand::defaults")]
    pub quick_commands: Vec<QuickCommand>,
    #[serde(default)]
    pub session_tabs: BTreeMap<String, SavedSessionTabs>,
    #[serde(default)]
    pub last_session_id: String,
    #[serde(default)]
    pub last_selected_project_root: String,
    #[serde(default = "default_terminal_font_size")]
    pub terminal_font_size: f32,
    #[serde(default = "default_terminal_font_family")]
    pub terminal_font_family: String,
    #[serde(default = "default_terminal_font_weight")]
    pub terminal_font_weight: u16,
    #[serde(default = "default_terminal_line_height")]
    pub terminal_line_height: f32,
    #[serde(default = "default_ui_font_size")]
    pub ui_font_size: f32,
    #[serde(default)]
    pub typography_policy_v2: bool,
    #[serde(default)]
    pub typography_policy_v3: bool,
    #[serde(default)]
    pub typography_policy_v4: bool,
    #[serde(default = "default_idle_terminal_sleep_mins")]
    pub idle_terminal_sleep_mins: u32,
    #[serde(default)]
    pub idle_sleep_policy_v2: bool,
    #[serde(default)]
    pub project_groups: Vec<ProjectGroup>,
    #[serde(default)]
    pub project_session_orders: BTreeMap<String, Vec<String>>,
    #[serde(default)]
    pub project_aliases: BTreeMap<String, String>,
    #[serde(default)]
    pub collapsed_projects: Vec<String>,
    #[serde(default)]
    pub collapsed_sessions: Vec<String>,
    #[serde(default)]
    pub project_sub_dirs: BTreeMap<String, Vec<String>>,
    #[serde(default)]
    pub hidden_projects: Vec<String>,
    #[serde(default = "default_show_statusbar")]
    pub show_statusbar: bool,
    #[serde(default)]
    pub global_agent_permission: String,
    #[serde(default)]
    pub agent_configs: BTreeMap<String, AgentUserConfig>,
    #[serde(default)]
    pub starred_sessions: Vec<String>,
    #[serde(default)]
    pub pinned_tabs: Vec<String>,
    #[serde(default = "default_true")]
    pub enable_os_notifications: bool,
    #[serde(default = "default_true")]
    pub enable_notification_sound: bool,
    #[serde(default = "default_true")]
    pub suppress_notifications_when_focused: bool,
    #[serde(default)]
    pub markdown_content_width: MarkdownContentWidth,
    #[serde(default = "default_true")]
    pub editor_word_wrap: bool,
    #[serde(default)]
    pub network_proxy: crate::network_proxy::NetworkProxyPrefs,
}

fn default_true() -> bool {
    true
}

fn default_left_width() -> f32 {
    280.0
}

fn default_right_width() -> f32 {
    350.0
}

fn default_sc_worktree_split_ratio() -> f32 {
    0.46
}

fn default_terminal_font_size() -> f32 {
    14.0
}

fn default_terminal_font_family() -> String {
    "JetBrains Mono".to_string()
}

fn default_terminal_font_weight() -> u16 {
    400
}

fn default_terminal_line_height() -> f32 {
    1.25
}

fn default_ui_font_size() -> f32 {
    14.0
}

static ACTIVE_UI_FONT_SIZE_BITS: std::sync::atomic::AtomicU32 =
    std::sync::atomic::AtomicU32::new(14.0f32.to_bits());

pub fn set_active_ui_font_size(size: f32) {
    let clamped = size.clamp(12.0, 18.0);
    ACTIVE_UI_FONT_SIZE_BITS.store(clamped.to_bits(), std::sync::atomic::Ordering::Relaxed);
}

pub fn active_ui_font_size() -> f32 {
    f32::from_bits(ACTIVE_UI_FONT_SIZE_BITS.load(std::sync::atomic::Ordering::Relaxed))
        .clamp(12.0, 18.0)
}

/// Scales legacy UI pixel font sizes proportionally to `active_ui_font_size()` (default 14.0px
/// maps legacy 12.2px body items -> 14.0px, 11.5px -> 13.0px, 10.5px -> 12.0px, 9.5px -> 11.0px),
/// snapping to 0.5px increments for crisp Retina glyph rendering.
pub fn ui_px(legacy_px: f32) -> gpui::Pixels {
    let scale = active_ui_font_size() / 12.2;
    gpui::px(((legacy_px * scale) * 2.0).round() * 0.5)
}

/// Standard form input / read-only field height (34.5px at default 14px UI scale).
pub fn ui_input_h() -> gpui::Pixels {
    ui_px(30.0)
}

/// Compact top search bar height (32.0px at default 14px UI scale).
pub fn ui_search_h() -> gpui::Pixels {
    ui_px(28.0)
}

/// Standard primary / secondary modal button height (32.0px at default 14px UI scale).
pub fn ui_button_h() -> gpui::Pixels {
    ui_px(28.0)
}

fn default_idle_terminal_sleep_mins() -> u32 {
    0
}

fn default_show_statusbar() -> bool {
    true
}

impl Default for DesktopPrefs {
    fn default() -> Self {
        Self {
            theme: ThemeId::System,
            left_width: default_left_width(),
            right_width: default_right_width(),
            right_collapsed: false,
            sc_worktree_split_ratio: default_sc_worktree_split_ratio(),
            pinned_projects: Vec::new(),
            quick_commands: QuickCommand::defaults(),
            session_tabs: BTreeMap::new(),
            last_session_id: String::new(),
            last_selected_project_root: String::new(),
            terminal_font_size: default_terminal_font_size(),
            terminal_font_family: default_terminal_font_family(),
            terminal_font_weight: default_terminal_font_weight(),
            terminal_line_height: default_terminal_line_height(),
            ui_font_size: default_ui_font_size(),
            typography_policy_v2: true,
            typography_policy_v3: true,
            typography_policy_v4: true,
            idle_terminal_sleep_mins: default_idle_terminal_sleep_mins(),
            idle_sleep_policy_v2: true,
            project_groups: Vec::new(),
            project_session_orders: BTreeMap::new(),
            project_aliases: BTreeMap::new(),
            collapsed_projects: Vec::new(),
            collapsed_sessions: Vec::new(),
            project_sub_dirs: BTreeMap::new(),
            hidden_projects: Vec::new(),
            show_statusbar: default_show_statusbar(),
            global_agent_permission: String::new(),
            agent_configs: BTreeMap::new(),
            starred_sessions: Vec::new(),
            pinned_tabs: Vec::new(),
            enable_os_notifications: true,
            enable_notification_sound: true,
            suppress_notifications_when_focused: true,
            markdown_content_width: MarkdownContentWidth::Fluid,
            editor_word_wrap: true,
            network_proxy: crate::network_proxy::NetworkProxyPrefs::default(),
        }
    }
}

impl DesktopPrefs {
    pub fn prefs_path(hive_home: &Path) -> PathBuf {
        hive_home.join("ui-prefs.json")
    }

    pub fn load(hive_home: &Path) -> Self {
        let path = Self::prefs_path(hive_home);
        let Ok(raw) = std::fs::read_to_string(&path) else {
            return Self::default();
        };
        let mut prefs: Self = serde_json::from_str(&raw).unwrap_or_default();
        prefs.left_width = prefs.left_width.clamp(MIN_LEFT_SIDEBAR_WIDTH, 4096.0);
        prefs.right_width = prefs.right_width.clamp(MIN_RIGHT_INSPECTOR_WIDTH, 4096.0);
        prefs.sc_worktree_split_ratio = prefs.sc_worktree_split_ratio.clamp(0.18, 0.82);
        prefs.terminal_font_size = prefs.terminal_font_size.clamp(10.0, 24.0);
        prefs.ui_font_size = prefs.ui_font_size.clamp(12.0, 18.0);
        prefs.terminal_font_weight = match prefs.terminal_font_weight {
            400 | 500 | 600 => prefs.terminal_font_weight,
            w if w < 450 => 400,
            w if w >= 550 => 600,
            _ => 500,
        };
        prefs.terminal_line_height = prefs.terminal_line_height.clamp(1.10, 1.60);
        if prefs.terminal_font_family.trim().is_empty() {
            prefs.terminal_font_family = default_terminal_font_family();
        }
        if prefs.quick_commands.is_empty() {
            prefs.quick_commands = QuickCommand::defaults();
        }
        let mut migrated = false;
        // Migrate legacy default (30 min auto-kill) to keep-alive (0) so open Agent sessions
        // stay resident and never silently lose screen state or spawn fresh blank sessions.
        if !prefs.idle_sleep_policy_v2 {
            if prefs.idle_terminal_sleep_mins == 30 {
                prefs.idle_terminal_sleep_mins = 0;
            }
            prefs.idle_sleep_policy_v2 = true;
            migrated = true;
        }
        // Migrate untouched legacy typography defaults (Menlo 13px) to crisp Menlo 14px + 500 weight
        // and 14px base UI text scale while preserving any custom user-chosen font/size.
        if !prefs.typography_policy_v2 {
            if (prefs.terminal_font_size - 13.0).abs() < 0.01 {
                prefs.terminal_font_size = default_terminal_font_size();
            }
            prefs.typography_policy_v2 = true;
            migrated = true;
        }
        // Migrate non-public macOS "SF Mono" (which CoreText silently falls back to proportional
        // Helvetica) back to bundled monospace "JetBrains Mono" while preserving 14px scale.
        if !prefs.typography_policy_v3 {
            if prefs.terminal_font_family.trim().eq_ignore_ascii_case("SF Mono") {
                prefs.terminal_font_family = default_terminal_font_family();
            }
            prefs.typography_policy_v3 = true;
            migrated = true;
        }
        // Migrate untouched legacy Menlo + 500 Medium defaults to Ghostty-matched JetBrains Mono
        // Regular (400) so terminal text is crisp instead of overly thick, while preserving any
        // explicitly customized font family or weight.
        if !prefs.typography_policy_v4 {
            if prefs.terminal_font_family.trim().eq_ignore_ascii_case("Menlo") {
                prefs.terminal_font_family = default_terminal_font_family();
            }
            if prefs.terminal_font_weight == 500 {
                prefs.terminal_font_weight = default_terminal_font_weight();
            }
            prefs.typography_policy_v4 = true;
            migrated = true;
        }
        if migrated {
            prefs.save(hive_home);
        }
        set_active_ui_font_size(prefs.ui_font_size);
        prefs
    }

    pub fn save(&self, hive_home: &Path) {
        let _ = std::fs::create_dir_all(hive_home);
        let path = Self::prefs_path(hive_home);
        let tmp = hive_home.join(format!("ui-prefs.tmp.{}", std::process::id()));
        if let Ok(json) = serde_json::to_string_pretty(self) {
            if std::fs::write(&tmp, json).is_ok() {
                #[cfg(unix)]
                {
                    use std::os::unix::fs::PermissionsExt;
                    let _ = std::fs::set_permissions(&tmp, std::fs::Permissions::from_mode(0o600));
                }
                let _ = std::fs::rename(&tmp, &path);
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_hive_light_and_dark_tokens_and_system_resolution() {
        let light = ThemeId::System.resolve(WindowAppearance::Light);
        assert_eq!(light.id, ThemeId::HiveLight);
        assert!(!light.is_dark);
        assert_eq!(light.bg_shell, hex(0xf5f5f5));
        assert_eq!(light.bg_canvas, hex(0xffffff));
        assert_eq!(light.bg_editor, hex(0xffffff));
        assert_eq!(light.bg_sidebar, hex(0xf5f5f5));
        assert_eq!(light.border, hex(0xe5e5e5));
        assert_eq!(light.border_panel, hex(0xe5e5e5));
        assert_eq!(light.term_bg, hex(0xffffff));

        let dark = ThemeId::System.resolve(WindowAppearance::Dark);
        assert_eq!(dark.id, ThemeId::HiveDark);
        assert!(dark.is_dark);
        assert_eq!(dark.bg_shell, hex(0x2a2a2a));
        assert_eq!(dark.bg_shell_input, hex(0x343434));
        assert_eq!(dark.bg_shell_hover, hex(0x353535));
        assert_eq!(dark.bg_shell_active, hex(0x424242));
        assert_eq!(dark.bg_canvas, hex(0x121212));
        assert_eq!(dark.bg_editor, hex(0x1e1e1e));
        assert_eq!(dark.bg_sidebar, hex(0x171717));
        assert_eq!(dark.border_panel, hex(0x3e3e42));
        assert_eq!(dark.term_bg, hex(0x282c34));
        assert_eq!(dark.term_fg, hex(0xffffff));

        let roundtrip_dark: ThemeId = serde_json::from_str("\"hive-dark\"").unwrap();
        let roundtrip_light: ThemeId = serde_json::from_str("\"hive-light\"").unwrap();
        assert_eq!(roundtrip_dark, ThemeId::HiveDark);
        assert_eq!(roundtrip_light, ThemeId::HiveLight);
    }

    #[test]
    fn test_all_themes_have_valid_ansi_and_syntect_mapping() {
        for &theme_id in ThemeId::ALL {
            let p = theme_id.resolve(WindowAppearance::Dark);
            assert!(!p.syntect_theme.is_empty());
            // Verify 256-color lookup never panics
            for idx in 0..=255u8 {
                let _ = p.ansi_256_color(idx);
            }
        }
    }

    #[test]
    fn test_prefs_persistence_roundtrip() {
        let tmp = tempfile::tempdir().unwrap();
        let mut prefs = DesktopPrefs::default();
        prefs.theme = ThemeId::TokyoNight;
        prefs.left_width = 300.0;
        prefs.right_width = 860.0;
        prefs.right_collapsed = true;
        prefs.pinned_projects.push("/tmp/my-repo".into());
        prefs.project_session_orders.insert(
            "/tmp/my-repo".into(),
            vec!["hs_beta".into(), "hs_alpha".into()],
        );
        prefs.save(tmp.path());

        let loaded = DesktopPrefs::load(tmp.path());
        assert_eq!(loaded.theme, ThemeId::TokyoNight);
        assert_eq!(loaded.left_width, 300.0);
        assert_eq!(loaded.right_width, 860.0);
        assert!(loaded.right_collapsed);
        assert_eq!(loaded.pinned_projects, vec!["/tmp/my-repo".to_string()]);
        assert_eq!(
            loaded.project_session_orders.get("/tmp/my-repo"),
            Some(&vec!["hs_beta".to_string(), "hs_alpha".to_string()])
        );

        // Verify JSON keys match docs/05 + TUI shared schema (`theme_id` and `projects`).
        let raw = std::fs::read_to_string(DesktopPrefs::prefs_path(tmp.path())).unwrap();
        assert!(raw.contains("\"theme_id\""));
        assert!(raw.contains("\"projects\""));
    }

    #[test]
    fn test_per_session_tab_memory_roundtrip() {
        use crate::models::SavedTabDescriptor;

        let tmp = tempfile::tempdir().unwrap();
        let mut prefs = DesktopPrefs::default();
        prefs.session_tabs.insert(
            "hs_alpha".into(),
            SavedSessionTabs {
                tabs: vec![
                    SavedTabDescriptor::Agent {
                        member_name: "coord".into(),
                        was_live: true,
                        native_session_id: Some("conv-coord-1".into()),
                        pty_id: None,
                    },
                    SavedTabDescriptor::File {
                        root_dir: "/tmp/repo".into(),
                        rel_path: "README.md".into(),
                    },
                ],
                active_index: 1,
                active_member_name: "coord".into(),
                plan_focused: false,
            },
        );
        prefs.session_tabs.insert(
            "hs_beta".into(),
            SavedSessionTabs {
                tabs: vec![SavedTabDescriptor::Web {
                    title: "GitHub".into(),
                    url: "https://github.com".into(),
                    is_pdf: false,
                }],
                active_index: 0,
                active_member_name: String::new(),
                plan_focused: true,
            },
        );
        prefs.save(tmp.path());

        let loaded = DesktopPrefs::load(tmp.path());
        assert_eq!(loaded.session_tabs.len(), 2);
        assert_eq!(loaded.session_tabs["hs_alpha"].active_index, 1);
        assert_eq!(loaded.session_tabs["hs_alpha"].active_member_name, "coord");
        assert!(!loaded.session_tabs["hs_alpha"].plan_focused);
        assert_eq!(loaded.session_tabs["hs_alpha"].tabs.len(), 2);
        assert_eq!(loaded.session_tabs["hs_beta"].tabs.len(), 1);
        assert!(loaded.session_tabs["hs_beta"].plan_focused);
    }

    #[test]
    fn test_legacy_idle_sleep_30_migrates_to_keep_alive_zero() {
        let tmp = tempfile::tempdir().unwrap();
        let path = DesktopPrefs::prefs_path(tmp.path());
        std::fs::write(
            &path,
            r#"{"theme_id":"hive-dark","idle_terminal_sleep_mins":30}"#,
        )
        .unwrap();
        let loaded = DesktopPrefs::load(tmp.path());
        assert_eq!(loaded.idle_terminal_sleep_mins, 0);
        assert!(loaded.idle_sleep_policy_v2);

        // Explicit custom value saved after migration is preserved.
        let mut custom = loaded;
        custom.idle_terminal_sleep_mins = 45;
        custom.save(tmp.path());
        let reloaded = DesktopPrefs::load(tmp.path());
        assert_eq!(reloaded.idle_terminal_sleep_mins, 45);
    }

    #[test]
    fn test_typography_v2_migration_and_ui_px_scaling() {
        let tmp = tempfile::tempdir().unwrap();
        let path = DesktopPrefs::prefs_path(tmp.path());
        std::fs::write(
            &path,
            r#"{"theme_id":"hive-dark","terminal_font_size":13.0,"terminal_font_family":"SF Mono"}"#,
        )
        .unwrap();
        let loaded = DesktopPrefs::load(tmp.path());
        assert_eq!(loaded.terminal_font_size, 14.0);
        assert_eq!(loaded.terminal_font_family, "JetBrains Mono");
        assert_eq!(loaded.terminal_font_weight, 400);
        assert_eq!(loaded.ui_font_size, 14.0);
        assert!(loaded.typography_policy_v2);
        assert!(loaded.typography_policy_v3);
        assert!(loaded.typography_policy_v4);

        // Legacy untouched Menlo + 500 Medium migrates to JetBrains Mono + 400 Regular.
        std::fs::write(
            &path,
            r#"{"theme_id":"hive-dark","terminal_font_size":14.0,"terminal_font_family":"Menlo","terminal_font_weight":500,"typography_policy_v2":true,"typography_policy_v3":true}"#,
        )
        .unwrap();
        let migrated_v4 = DesktopPrefs::load(tmp.path());
        assert_eq!(migrated_v4.terminal_font_family, "JetBrains Mono");
        assert_eq!(migrated_v4.terminal_font_weight, 400);
        assert!(migrated_v4.typography_policy_v4);

        // Explicitly customized font & weight are preserved after v4 migration.
        let mut custom = migrated_v4;
        custom.terminal_font_family = "Monaco".to_string();
        custom.terminal_font_weight = 600;
        custom.save(tmp.path());
        let reloaded = DesktopPrefs::load(tmp.path());
        assert_eq!(reloaded.terminal_font_family, "Monaco");
        assert_eq!(reloaded.terminal_font_weight, 600);

        // Verify proportional UI scaling at default 14px and custom 16px
        set_active_ui_font_size(14.0);
        assert_eq!(f32::from(ui_px(12.2)), 14.0);
        assert_eq!(f32::from(ui_px(10.5)), 12.0);
        set_active_ui_font_size(16.0);
        assert_eq!(f32::from(ui_px(12.2)), 16.0);
        set_active_ui_font_size(14.0);
    }
}
