# Hive UI Design System & Visual Standards

> This document defines the official visual language, responsive typography tokens, component geometry, color semantics, and interaction invariants for **Hive Desktop** (`desktop/hive-gpui`) and **Hive TUI** (`internal/tui`). All new UI surfaces must follow these tokens rather than hardcoding ad-hoc pixel sizes or colors.

---

## 1. Responsive Typography Scale (`ui_px`)

All desktop UI text sizes dynamically scale with the user's Appearance preference (`DesktopPrefs.ui_font_size`, range `12.0px` – `18.0px`, default `14.0px`).

```rust
// Defined in desktop/hive-gpui/src/theme.rs
let scale = active_ui_font_size() / 12.2;
ui_px(legacy_px) = ((legacy_px * scale) * 2.0).round() * 0.5
```

| Role | Token Call | Default (`14px` UI) | Compact (`13px` UI) | Comfortable (`16px` UI) | Weight | Color Token |
| :--- | :--- | :---: | :---: | :---: | :--- | :--- |
| **Modal / Page Heading** | `ui_px(15.0)` | `17.0 px` | `16.0 px` | `19.5 px` | `BOLD` (700) | `text_primary` |
| **Section / Card Title** | `ui_px(13.0)` | `15.0 px` | `14.0 px` | `17.0 px` | `SEMIBOLD` (600) | `text_primary` |
| **Body / Form Input Text** | `ui_px(12.2)` | `14.0 px` | `13.0 px` | `16.0 px` | `NORMAL` (400) | `text_primary` |
| **Navigation / Menu / Button** | `ui_px(11.5–12.0)` | `13.0–14.0 px` | `12.5–13.0 px` | `15.0–15.5 px` | `MEDIUM` (500) | `text_primary` / `text_secondary` |
| **Form Field Label / Hint** | `ui_px(11.0)` | `12.5 px` | `11.5 px` | `14.5 px` | `MEDIUM` (500) | `text_secondary` / `text_muted` |
| **Badge / Shortcut / Meta** | `ui_px(9.5–10.5)` | `11.0–12.0 px` | `10.0–11.0 px` | `12.5–14.0 px` | `MEDIUM` (500) | `text_muted` / semantic |

### Monospace & Terminal Typography
- **Default Terminal Font**: `JetBrains Mono` (bundled SIL OFL 1.1 variable TTF matching Ghostty's default typeface; `14.0 px`, weight `400 Regular`, line-height `1.25x`), customizable in **Settings → Appearance** (`10–24 px`, weight `400/500/600`, line-height `1.10–1.60x`). On macOS, Hive registers in-memory `AppleFontSmoothing = 0` before GPUI starts to match Ghostty's `font-thicken = false` crisp grayscale rasterization without synthetic stem dilation, and binds the window & `CAMetalLayer` to standard `sRGB` (`kCGColorSpaceSRGB`) for exact ColorSync fidelity with Orca and Ghostty.
- **True Monospace Metric Guard**: The GPU terminal canvas validates `|advance("MMMMMMMM") - advance("iiiiiiii")| <= 0.5px` at prepaint time. Missing or private font names that CoreText would map to proportional typefaces automatically fall back to verified fixed-pitch families (`JetBrains Mono` → `Menlo` → `Monaco` → `Courier New`).
- **Code Editor & Path Chips**: Code editor defaults to `JetBrains Mono` Regular (`400`) with `Menlo` / `PingFang SC` fallbacks; compact path chips use `Menlo` / `JetBrains Mono` at `ui_px(11.0–12.0)`.

---

## 2. Component Sizing & Anti-Shrink Invariants

Every form control and interactive row scales proportionally via `theme.rs` sizing tokens and **must** carry `.flex_shrink_0()` inside scrollable vertical containers (`flex_col + overflow_y_scroll`) so Taffy flexbox never compresses inputs or buttons when modal content exceeds viewport height.

| Component | Token / Formula | Default (`14px` UI) | Padding / Radius | Border & Focus |
| :--- | :--- | :---: | :--- | :--- |
| **Standard Text Input (`TextField`)** | `ui_input_h()` (`ui_px(30.0)`) | **`34.5 px`** | `px_2p5` (10px), `rounded(6px)` | `border_strong` → `accent` on focus |
| **Read-Only Path / Info Input** | `ui_input_h()` (`ui_px(30.0)`) | **`34.5 px`** | `px_2p5` (10px), `rounded(6px)` | `bg_sidebar`, `border`, leading `Folder` icon |
| **Compact Search Bar** | `ui_search_h()` (`ui_px(28.0)`) | **`32.0 px`** | `px_2p5` (10px), `rounded(6px)` | Single outer border (`border` → `accent`), borderless inner `TextField` |
| **Modal Primary / Secondary Button** | `ui_button_h()` (`ui_px(28.0)`) | **`32.0 px`** | `px_3`–`px_4`, `rounded(6px)` | Primary: `bg(accent)` + `text(bg_canvas)`; Secondary: `bg(bg_sidebar)` + `border` |
| **Toolbar / Segmented Pill Button** | `h(24–26 px)` | `24–26 px` | `px_2`, `rounded(4–5px)` | Active: `bg(bg_active)` or `accent_bg` + `border(accent)` |
| **Compact Icon Button** | `20×20` / `24×24 px` | `20–24 px` | `rounded(4px)` | Transparent → `bg_hover` on hover, mandatory hover `ui_tooltip` |
| **Top Tab & Column Header** | `TITLEBAR_HEIGHT` | `36.0 px` | `px_2p5` | Full-height `y = 0` column borders with zero black gaps |
| **Bottom Status Bar** | `STATUSBAR_HEIGHT` | `24.0 px` | `px_2p5` | `bg_shell`, top `1px` `border_panel` |

---

## 3. Color Hierarchy & Highlight Semantics

All surfaces read strictly from `ThemePalette` (`System`, `Hive Light`, `Hive Dark`, `Tokyo Night`, `Catppuccin Mocha`, `Catppuccin Latte`, `Nord`, `Gruvbox Dark`, `Gruvbox Light`) so theme switching updates UI chrome, syntax highlighting (`syntect`), and 16-color ANSI terminals atomically.

### Surface Elevation Ladder
| Token | Role | Hive Dark (Orca Shell + Ghostty Terminal) | Hive Light |
| :--- | :--- | :--- | :--- |
| `bg_shell` | Left column (rail + sidebar + header), 36px top headers, 24px status bar | `#2a2a2a` (Orca `--worktree-sidebar` / `--shell-frame`) | `#f5f5f5` |
| `bg_shell_input` | Search inputs & inline cards on `bg_shell` | `#343434` (Orca `5%` foreground on `#2a2a2a`) | `#ffffff` |
| `bg_shell_hover` | Hover highlight on `bg_shell` rows & header buttons | `#353535` (Orca `--worktree-sidebar-accent`) | `#eaeaea` |
| `bg_shell_active` | Active tab pill & selected row on `bg_shell` | `#424242` | `#e0e0e0` |
| `bg_canvas` | Non-terminal center canvas (Markdown / Diff / Empty), recessed modal/sidebar inputs | `#121212` (neutral Orca dark) | `#ffffff` |
| `bg_editor` | Code editor surface | `#1e1e1e` (Orca `--editor-surface`) | `#ffffff` |
| `term_bg` | Interactive & Agent CLI terminal canvas | `#282c34` (Orca `Ghostty Default Style Dark` / Ghostty) | `#ffffff` |
| `bg_sidebar` | Right inspector body, read-only fields, editor gutter | `#171717` (Orca `--sidebar`) | `#f5f5f5` |
| `bg_elevated` | Modals, context menus, dropdown popovers, floating cards | `#1f1f23` (Orca `--panel-surface`) | `#ffffff` |
| `bg_hover` | Pointer hover background on right inspector & popovers | `#262626` (Orca `--sidebar-accent`) | `#f0f0f0` |
| `bg_active` | Active selection on right inspector & popovers | `#353535` | `#eaeaea` |

### Text & Border Contrast
| Token | Role | Hive Dark (Ghostty Center + Orca Sidebars) | Hive Light |
| :--- | :--- | :--- | :--- |
| `text_primary` | Primary labels, active items, input text | `#f0f0f0` (`term_fg: #ffffff`) | `#0a0a0a` |
| `text_secondary` | Secondary labels, inactive tabs, descriptions | `#c5c8c6` | `#525252` |
| `text_muted` | Placeholders, timestamps, metadata, subtle icons | `#acacac` | `#696969` |
| `border` | Internal 1px hairlines for cards & rows inside a surface | `#ffffff14` | `#e5e5e5` |
| `border_panel` | Opaque 1px structural dividers between outer columns, headers, statusbar, and split panes | `#3e3e42` (Orca terminal/panel seam) | `#e5e5e5` |
| `border_strong` | Input resting borders, popover frames, active pills | `#ffffff26` | `#d4d4d8` |

### Accent & Semantic States
| Token | Paired Fill | Semantic Usage |
| :--- | :--- | :--- |
| `accent` (`#61afef` / `#007acc`) | `accent_bg` | Focused inputs, active selection badges, primary CTA buttons, hovered links |
| `success` (`#98c379` / `#147638`) | `success_bg` | Online daemon, verified checks, installed CLI agents, passing states |
| `warning` (`#f0c674` / `#ca8a04`) | `warning_bg` | Running indicator, background execution, quota thresholds, dirty workspace warnings |
| `danger` (`#e06c75` / `#e40014`) | `danger_bg` | Destructive confirmations, errors, failed turns, offline alerts |
| `info` (`#7aa6da` / `#3b82f6`) | `info_bg` | Terminal link highlights & underlines, activity notifications, informational callouts |

---

## 4. Icons, Overlays & Interaction Invariants

1. **Monochrome Icon Discipline**: All navigation, toolbar, sidebar, and menu icons use crisp monochrome vector SVGs (`icons::ui_icon`) at consistent sizes (`12–13.5 px` inside buttons/menus, `14–16 px` in navigation rails). Official full-color brand logos (`icons::agent_brand_icon`) are reserved exclusively for AI agent provider marks (Antigravity, Claude, Codex, Gemini, etc.).
2. **Overlay Occlusion (Zero Scroll/Hover Bleed-Through)**: Every modal backdrop, modal card, dropdown menu, context menu, and floating popover **must** attach `.occlude()` (`HitboxBehavior::BlockMouse`) so pointer hover, clicks, and trackpad scroll events never bleed through into underlying GPU terminals or code editors.
3. **WebView Layering Safety**: Any modal, dropdown, or search overlay automatically hides the on-demand native child WebView (`webview_host.hide()`) so native OS views never occlude GPUI overlays.
4. **Hover Tooltips**: Every icon-only button must provide a concise `ui_tooltip(title, shortcut_hint, palette)` explaining its purpose and keyboard shortcut.

---

## 5. Sidebar Role & Agent Session Row Specification

Every role row (`@coord`, `@agy`, etc.) and mounted standalone Agent session row in the left sidebar strictly adheres to a unified single-line anatomy so status indicators, official brand logos, and titles align vertically across the entire tree:

```text
[12×12 Status Slot]  [13.5px Official Agent Logo]  [Role / Session Name]      [Compact Age]  [···]
```

### Leading Status Indicator Semantics (Always Placed Left of the Agent Logo)
| State | Desktop Indicator (`12×12` slot) | Terminal Glyph | Dark Color | Light Color | Meaning & Transition |
| :--- | :--- | :---: | :---: | :---: | :--- |
| **回合执行中 (`Working`)** | `11.5px` 8-frame clockwise rotating ring spinner (`Spinner0..7`, `24%` track + `105°` arc) | `◐ ◓ ◑ ◒` | `#eab308` (`warning`) | `#ca8a04` (`warning`) | Turn actively thinking / streaming / running tools |
| **等待确认 / 提问 (`WaitingApproval`)** | `11.5px` question bubble (`MessageCircleQuestion`) | `?` | `#fb923c` | `#ea580c` | CLI awaits permission approval, choice, or human answer; triggers notification |
| **回合执行完成 · 未阅读 (`DoneUnread`)** | `11.5px` check-circle (`CircleCheck`) | `✓` | `#34d399` | `#059669` | Turn completed while user was on another tab/session or window in background |
| **回合执行完成 · 已阅读 (`DoneRead`)** | `11.5px` muted check-circle (`CircleCheck`) | `✓` | `text_muted` (`78%`) | `text_muted` (`78%`) | Completed turn already viewed/focused by the user |
| **在线就绪 (`LiveIdle`)** | `6×6px` solid circle | `●` | `#86efac` (`success`) | `#147638` (`success`) | Interactive CLI attached and ready at prompt |
| **未启动 / 已休眠 (`Idle`)** | `6×6px` `1px` hollow ring | `○` | `text_muted` (`65%`) | `text_muted` (`65%`) | Not launched, hibernated, or paused |
| **本轮已中断 (`Interrupted`)** | `11.5px` stop-circle (`CircleStop`) | `■` | `text_muted` | `text_muted` | User cancelled turn with `Esc` / `Ctrl+C` (never fires completion alert) |
| **执行异常 (`Error`)** | `6×6px` solid circle | `●` | `#ff6568` (`danger`) | `#e40014` (`danger`) | Execution error or failed process |
| **已退役 (`Retired`)** | `6×2px` horizontal dash + row `opacity(0.58)` | `─` | `text_muted` | `text_muted` | Archived/retired role |

### Clean Row Invariants
1. **No Project-Row `+` Clutter**: Project rows (`L1`) expose only a single trailing `[···]` action trigger; session creation and project operations live cleanly inside the unified project menu.
2. **No Right-Side Status Clutter**: Never render `TTY` pills, lock icons, pause glyphs, or duplicate status dots next to the compact timestamp on role/agent rows. Only `[Compact Age]` and `[···]` appear on the trailing edge.
3. **No Duplicate Provider Subtitle**: Because the official provider logo is already rendered inline, **never** display a secondary subtitle line repeating provider names such as `agy`, `codex`, `claude`, or `gemini`.
4. **Optional Context Line Only**: Normal role rows and all standalone Agent session rows stay strictly single-line. A compact secondary line (aligned under the title text) is rendered **only** when displaying an actionable error reason or an isolated multi-agent worktree branch (`⎇ branch`).
