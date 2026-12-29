# Hive

**面向异构 AI CLI 的原生 GPU 加速多智能体工作台与 Session 隔离编排系统。**

[English](./README.md) | 简体中文

---

## 核心特性

现代软件研发常常在单仓库、Linked Worktree 与多仓库复合项目之间同时协同多个 AI 编程 CLI（**Antigravity `agy`**、**Claude Code `claude`**、**OpenAI `codex`**、**Gemini CLI** 等）。Hive 通过**原生 Rust GPUI 桌面端**（`Hive.app`）与**同构纯终端三列工作台**（`hive`）统一承载全部协作流程，底层共用单一零 CGO 轻量 Go 微内核守护进程（`hived`）。

- **0 Electron 原生 GPU 渲染**：采用 Rust `GPUI`（macOS Metal / Linux Vulkan / Windows DX12）+ `alacritty_terminal` + `syntect` 语法高亮 + 原生 `image` 解码。无 Electron 内存膨胀，平时 **0 常驻 WebView**（仅打开网页/PDF 标签时按需挂载局部 `wry` 子 WebView，关闭即销毁）。
- **100% 原生 Agent CLI 无损体验**：直接运行厂商官方 CLI，完整保留斜杠命令、`@file` 补全、中文 IME 跟随、CoreText 真等宽度量守卫、文本与截图剪贴板粘贴（`⌘V`）以及可点击的 `path:line:col` / URL 交互浮层。
- **更新与重启零中断（`hive-pty-host`）**：所有桌面端交互式 PTY 由独立脱离进程组的 `hive-pty-host` 守护进程托管，内置 512 KB 原始 ANSI 环形重放缓冲。在应用内升级或重启 `Hive.app` 期间，正在运行的终端与智能体对话持续存活，重启瞬间无缝重连回放现场；配合本机固定签名证书保留 macOS 文件夹授权不反复弹窗。
- **一等公民 `Hive Session` 隔离（0 强制建 Worktree）**：可直接打开任意普通文件夹、单 Git 仓、多仓外层目录或非主 Linked Worktree，**零强制建 Worktree**。同项目下支持多个逻辑隔离 Session，并可按需启用多角色协同治理（单写者写锁租约、`#seq` 留言板、全局 `PLAN` 与 `TerminalBridge` 无头/共驾双通道唤醒）。
- **原生多仓库复合项目**：在导入外层目录或新建项目时支持多选子仓库/目录，并自动通过各 CLI 原生 `--add-dir` 参数注入跨仓上下文。
- **一体化内置工程面板**：中列独立左右分屏（`⌘D`）、可编辑代码与 Markdown 视图（阅读 / 分栏 / 源码 + 快捷格式栏）、Unified / Side-by-Side 双模式 Git Diff、32 层按需展开文件树、完整 Git 源码控制（`Stage / Unstage / Discard / Commit / Fetch / Pull / Push`）、跨厂商本地智能体会话历史检视与周额度监控。

---

## 整体架构

```mermaid
flowchart LR
    subgraph Desktop["Hive Desktop (Rust GPUI)"]
        UI["GPUI Metal/GPU 主界面\n左栏项目会话树 · 中列多标签分屏 · 右栏检视器"]
        Term["alacritty_terminal 终端画布\nCJK 宽字符精确对齐 · 真等宽守卫"]
        Editor["内置代码/Markdown 编辑器 · Diff · 按需 wry WebView"]
        Upd["无损应用内热更新\nGitHub Releases + SHA256 + codesign"]
    end

    subgraph TerminalUI["Hive Terminal (Go BubbleTea)"]
        TUI["双端同构三列纯终端工作台\nhive / tmux -L hive"]
    end

    subgraph Daemons["独立常驻守护进程（更新/重启 GUI 不中断）"]
        PtyHost["hive-pty-host (~/.hive/pty-host.sock)\n脱离进程组托管 PTY + 512KB ANSI 环形重放"]
        Hived["hived (~/.hive/hive.sock)\nSQLite WAL · Session 隔离 · 写锁 · 留言板 · MCP"]
    end

    UI --> Term
    UI --> Editor
    Term <-->|二进制帧流| PtyHost
    UI <-->|Unix Socket JSON-RPC + 事件流| Hived
    TUI <-->|Unix Socket JSON-RPC| Hived
    PtyHost --> CLIs["官方原生 Agent CLI\n(agy / claude / codex / shell)"]
    Hived --> CLIs
```

---

## 安装与快速开始

### 方式一：从 GitHub Releases 下载正式版（推荐）

直接前往 [GitHub Releases](https://github.com/wanyakun/hive/releases/latest) 下载带 SHA-256 校验清单（`checksums.txt`）的官方预编译正式版：

- **macOS 桌面端（`Hive.app`，Apple Silicon）**：下载 `Hive-Desktop-<version>-macos-arm64.dmg`，双击打开后将 **Hive** 拖入 `/Applications`（或 `~/Applications`）。
  - *首次打开提示*：若因未做 Apple 公证触发 macOS 安全拦截，右键 `Hive.app` 选择**打开**，或在终端执行一次解除隔离即可：
    ```bash
    xattr -dr com.apple.quarantine /Applications/Hive.app
    ```
  - 安装完成后，后续新版可直接在桌面端菜单 **Hive → 检查更新…** 一键无损热更新（依赖 `hive-pty-host` 保持运行中的终端与 Agent 对话零中断）。
- **多平台预编译 `hive` CLI（`darwin` / `linux` / `windows`，含 `arm64` 与 `amd64`）**：下载对应平台的 `hive_<version>_<os>_<arch>.tar.gz`（Windows 为 `.zip`），解压后执行 `./hive install`。

### 方式二：一行命令快速安装

一键从最新 GitHub Release 安装 `hive` CLI 与守护进程 `hived`：
```bash
curl -fsSL https://raw.githubusercontent.com/wanyakun/hive/main/scripts/install.sh | sh
```

在 macOS 上同时安装 `hive` CLI 与原生桌面端 `~/Applications/Hive.app`：
```bash
curl -fsSL https://raw.githubusercontent.com/wanyakun/hive/main/scripts/install.sh | sh -s -- --desktop
```

在任意仓库或目录启动工作台：
```bash
hive           # 启动终端三列工作台
hive desktop   # 在 Hive.app 桌面端打开当前项目
hive doctor    # 检查 CLI、hived、tmux 及已安装的 Agent CLI
```

### 方式三：从源码编译构建（开发者）

需要 **Go 1.23+**（若构建 macOS 桌面端还需 **Rust stable** 与 Xcode 命令行工具）：

```bash
git clone https://github.com/wanyakun/hive.git
cd hive

# 1. 编译安装 hive CLI 与 hived
make install
hive doctor

# 2. 编译安装原生 macOS 桌面端（Hive.app）
bash scripts/build-macos-app.sh
ditto bin/Hive.app ~/Applications/Hive.app
open ~/Applications/Hive.app
```

> **本机固定签名证书**：`scripts/build-macos-app.sh` 在本机开发构建时会自动调用 `scripts/ensure-macos-signing-cert.sh`，在登录钥匙串生成或复用持久签名身份 `Hive Local Code Signing`，确保后续重编与无损热更新时 macOS 文件夹权限（TCC）不丢失、不重弹授权框。

#### 发版节奏与维护者发布说明

日常提交推送至 `main` 分支仅触发 CI 单元测试与编译校验，**不会自动发版**。正式 GitHub Release（`.github/workflows/release.yml`）仅在以下两种方式下触发：

1. **每周四定时自动发版**：每周四 **17:00（北京时间 / UTC 09:00）**自动检查 `main` 自上一个 `v*` 标签以来是否有新提交；若有新提交则自动递增补丁版本号并打 Tag，完成 6 平台 CLI、macOS `.dmg` / `.zip` 与 `checksums.txt` 构建发布；若本周无新提交则自动跳过、绝不空发版本。
2. **按需手动发版**：在 GitHub **Actions → Release → Run workflow** 中按需选择 `patch` / `minor` / `major`（或填写明确版本号 `vX.Y.Z`）立即发版，也可在本地推送新的 `v*` 标签触发：

```bash
git tag -a v0.3.1 -m "Release v0.3.1"
git push origin v0.3.1
```

---

## 常用快捷键（桌面端）

| 快捷键 | 功能说明 |
| :--- | :--- |
| `⌘K` | 全局命令面板（快速切 Session、标签、主题与动作） |
| `⌘P` | 当前工作区文件快速打开 |
| `⌘T` | 新建 Shell 终端标签 |
| `⌘D` | 开启/切换中列左右分屏 |
| `⌘W` | 关闭当前焦点标签（右侧预览聚焦时优先关预览、保护左侧终端） |
| `⌘F` | 页内查找（支持终端回滚缓冲、代码、Markdown、Diff） |
| `⌘S` | 保存当前正在编辑的代码或 Markdown 文件 |
| `⌘C` / `⌘V` | 拷贝 / 粘贴任意文本或剪贴板截图至终端与编辑器 |
| `⌘,` | 打开设置中心（外观字号、9 套主题、智能体配置、缓存管理） |
| `⌘Q` / `⌥⌘Q` | 普通退出（保留会话与托管终端） / 完全退出（清理桌面端打开的所有 PTY） |

---

## 设计与架构文档

- [文档总索引](./docs/README.md)
- [Hive UI 设计标准与视觉规范](./docs/09-ui-design-system.md)
- [多仓库复合项目与跨仓 Session 组织架构](./docs/08-multi-repo-workspace-architecture.md)
- [全量原子级功能拆分与双端对标矩阵](./docs/07-full-feature-breakdown-and-alignment.md)
- [Hive V2 架构蓝图](./docs/04-hive-v2-architecture.md)
- [参与贡献指南](./CONTRIBUTING.md)

---

## 开源协议

本项目基于 Apache License 2.0 协议开源，详见 [LICENSE](./LICENSE)。
