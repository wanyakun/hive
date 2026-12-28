# Hive V2 架构蓝图：三层正交领域模型、共驾唤醒内核与选项 A 混合原生双态工作台

> 本文档沉淀 `Hive` V2 演进的核心领域建模、传统工具痛点根治方案、共驾不打断自动唤醒 `TerminalBridge` 机制、双端同构零跳转左侧三层树，以及已拍板的 **选项 A 混合原生桌面端架构**（Rust `GPUI` + `alacritty_terminal` + `syntect`/`image` + `wry` 按需局部 Child WebView）与纯终端同构工作台（Go + BubbleTea + 私有隐藏 `tmux -L hive`）统一演进蓝图。
>
> 与本架构配套的功能对标矩阵与 UI 设计标准详见 [`07-full-feature-breakdown-and-alignment.md`](./07-full-feature-breakdown-and-alignment.md) 与 [`09-ui-design-system.md`](./09-ui-design-system.md)。

---

## 1. 背景与竞品痛点诊断（为什么我们自建 Hive V2）

在真实多 Agent 高密度协同场景（如同仓库下 `@coord` + `@gpt` + `@agy` + `@ops` 的长时并行研发与 15 小时无人值守实测）中，现有桌面工具（以重型 Electron AI 工作台为代表）暴露出四个根本性缺陷：

| 痛点 | 传统 Electron AI 桌面端现状 | Hive V2 的根治方案 |
| :--- | :--- | :--- |
| **① 强制创建 Worktree** | 项目创建工作区时强制新建 Git Worktree；普通非 Git 目录或单分支串行协作场景徒增磁盘拷贝与心智负担 | **Worktree 彻底可选且按角色粒度配置**：新建 Session **0 强制 Worktree**；支持打开任意普通目录、主 Git 仓或已有非主 Linked Worktree；每个角色独立四选一（`inherit` 原地目录 / `readonly` 只读 / `external` 绑定已有外部目录 / `worktree` 按需新建隔离分支） |
| **② 缺失 Session 隔离** | 以「文件夹/工作区」为顶层容器，同一目录并行推进多条研发课题时成员、状态与记录混杂 | **`Hive Session` 一等公民严格隔离**：同一项目目录下可创建、切换、归档、删除任意多个逻辑隔离的 Session，各自拥有独立成员名册、单一代码写锁（`write_lease`）、从 `#1` 递增的留言板、全局计划 `PLAN` 与按 Session 记忆的 Tab 集合 |
| **③ 非主 Linked Worktree 分支与目录名错指主库** | 直接打开一个非主 Linked Worktree 文件夹时，底层沿 `--git-common-dir` 跳回主仓库，右侧 Git 面板错显主库分支与主文件夹名 | **双路径严格分离 + 右栏跟随当前选中角色**：`ResolveWorktreeRoot` 使用 `git rev-parse --show-toplevel` 忠实保留真实工作树目录与分支；`InspectGitContext` 为每个角色真实工作目录独立探测，右栏 Git 面板实时跟随左栏选中角色并显式标注 `linked-worktree` |
| **④ 桌面端渲染过重或纯网页套壳缺陷** | Electron 捆绑完整 Chromium + Node.js（常驻内存动辄 800MB+）；全屏系统 WebView 套壳虽轻量，但易出现终端中文 IME 失焦、Alternate Screen 滚轮断层、Canvas 字体锯齿与白竖线伪影 | **已拍板选项 A（混合原生 Rust `GPUI` 架构）**：整窗主界面采用 Zed 同款 GPU 渲染框架 **Rust `GPUI`** + **`alacritty_terminal`** 原生终端引擎 + **`syntect`/`image`** 原生代码/Diff/图片渲染 + **`wry` 按需局部系统子 WebView**（平时 **0 WebView 驻留**，仅激活网页/PDF Tab 时挂载）；复用纯 Go 跨平台微内核 `hived` |

---

## 2. 三层正交领域模型与 Git 双路径契约

```mermaid
flowchart TD
    D["第一层：项目目录 (Project / Entry Directory)<br/>普通目录 / 主 Git 仓 / 已有非主 Linked Worktree<br/>忠实保留 git rev-parse --show-toplevel 与自身 HEAD 分支"]
    S1["第二层：Hive Session A<br/>独立留言板 · 独立全局计划 PLAN · 独立单一代码写锁<br/>（新建 Session 0 强制 Worktree）"]
    S2["第二层：Hive Session B<br/>同目录下可并存或归档多个隔离 Session"]
    M1["@coord (readonly)<br/>只读挂载入口目录，默认不自动抢占外部终端"]
    M2["@gpt (inherit)<br/>原地复用入口目录，靠单一写锁防互踩"]
    M3["@agy (external)<br/>直接绑定已有外部 Linked Worktree，保留真实分支且防误删"]
    M4["@coder (worktree · 可选)<br/>仅当显式需要并行改代码时按需自动创建托管 Worktree"]
    P1["📋 全局计划 (PLAN)<br/>结构化目标 / 阶段 / 线程清单，双端实时同步"]

    D --> S1
    D --> S2
    S1 --> M1
    S1 --> M2
    S1 --> M3
    S1 --> M4
    S1 --> P1
```

### 2.1 Git 双路径解析契约（`internal/worktree`）
- **`ResolveWorktreeRoot(dir)`**：优先调用 `git rev-parse --show-toplevel` 并结合 `EvalSymlinks` 规范化路径。若 `dir` 位于非主 Linked Worktree（例如 `acme-workspace-wt`，其 `.git` 为指向主库 `.git/worktrees/...` 的普通文件），忠实返回 `acme-workspace-wt` 自身路径而非主库；若 `dir` 为普通非 Git 目录，零报错直接返回规范化绝对路径。
- **`ResolveGitCommonDir(dir)` / `ResolveMainRepoRoot(dir)`**：仅用于底层共享 Git 对象库识别（如共享软链过滤、防止跨工作树分支冲突或兼容旧 Session 定位），**严禁覆盖 UI 展示的文件夹名与分支名**。
- **`InspectGitContext(dir, includeDiff)`**：直接探测目标目录，输出结构化实时快照（`WorkDir`、`FolderName`、`IsGit`、`IsLinkedWorktree`、`CommonRepoRoot`、`Branch`、`HeadSHA`、`HeadSubject`、`StagedCount`、`ModifiedCount`、`UntrackedCount`、`ChangedFiles`、`DiffText`）。右栏展示的 Git 工作区卡、变更列表与文件树永远实时跟随左栏当前选中角色的真实工作目录切换。

---

## 3. 已拍板整体架构（选项 A：混合原生桌面端 + 同构纯终端工作台 + Go 微内核 `hived`）

### 3.1 技术选型决策对比（为什么拍板选项 A）

| 维度 | Electron 重壳路线 | 全屏系统 WebView + WASM 终端（旧 M3 过渡原型） | **选项 A：Rust `GPUI` + `alacritty_terminal` + `wry` 局部 WebView（已拍板）** |
| :--- | :--- | :--- | :--- |
| **主界面渲染** | Chromium DOM + Node.js | 系统 `WKWebView` / `WebView2` / `WebKitGTK` | **Rust `GPUI` 原生 GPU 渲染**（macOS Metal / Linux Vulkan / Windows DX12），120Hz 零卡顿 |
| **终端引擎与中文 IME** | `xterm.js` + `node-pty` | `libghostty-vt` WASM + Canvas | **`alacritty_terminal` 原生状态机 + GPUI GPU 字形网格**；原生 macOS IME、SGR 滚轮与触控板丝滑滚动，彻底根治失焦与白竖线伪影 |
| **代码 / Diff / 图片预览** | Monaco Editor + DOM | 轻量 Web 渲染 | **100% Rust 原生**：`syntect` 语法高亮与红绿 Diff、原生 Markdown 排版、`image` GPU 图片缩放 |
| **网页浏览 & PDF 预览** | 内嵌 `WebContentsView` | `iframe`（受 `X-Frame-Options` 严重受限） | **`wry` 按需局部系统 Child WebView**：仅激活网页/PDF Tab 时按内容区矩形挂载，无跨域/iframe 限制；平时 **0 WebView 驻留**；切 Tab 或开弹窗立隐防遮挡 |
| **常驻内存与体积** | 800MB+ 内存 / 200MB+ 包体 | ~60MB 内存 / `< 1MB` 外壳 | **极低常驻内存（无内置 Chromium）+ 单原生二进制 + 完整跨平台能力（macOS/Windows/Linux）** |
| **后端兼容性** | 独立 Node 后台 | 复用 `hived` + `internal/desktop` | **100% 复用 Go 微内核 `hived` 与本地 Token 鉴权 HTTP/WS 网关**，与纯终端版共享同一份状态 |

> **过渡原型保留策略**：`internal/desktop/` 中既有 HTTP/WS 网关与 `desktop/frontend`（旧 M3 过渡原型）继续保留，作为无 GPU 环境/浏览器远端访问的降级兜底，同时升级 `internal/desktop/server.go` 补充只读防目录穿越的文件 API（`/api/fs/tree`、`/api/fs/read`）为新桌面端供数；`bin/Hive.app` 打包目标正式切换为编译 `desktop/hive-gpui/` 原生 Rust `GPUI` 二进制。

### 3.2 系统分层全景图

```text
====================================================================================================
  双态同构前端层（零跳转左中右三栏结构 · 共享同一套 hived 状态机、主题语义与快捷键哲学）
  ┌──────────────────────────────────────────────┐  ┌──────────────────────────────────────────────┐
  │ 形态一：纯终端同构三列工作台 `hive`             │  │ 形态二：选项 A 混合原生桌面端 `Hive Desktop`   │
  │ Go 1.23 + BubbleTea + Lipgloss + `fsview`    │  │ Rust `GPUI` (Metal/Vulkan/DX) 整窗原生渲染    │
  │ 私有隐藏 `tmux -L hive` 单会话 `hive_workspace`│  │ • 左栏: 零跳转三层折叠树 + 状态灯/锁/TTY徽章   │
  │ • 左栏: 项目➔Session➔角色&PLAN三层折叠树      │  │ • 中列: 多类型 Tab 工作台                      │
  │ • 中列: 原生CLI / Shell(T) / 文件&Diff高亮(f) │  │   ├─ Agent CLI (`alacritty_terminal` GPU)     │
  │ • 右栏: 真Git卡 + 动态/留言/Git/文件4页签     │  │   ├─ 普通 Shell + Quick Commands              │
  │ • 面板: `Ctrl+K`/`/` 快速面板 + 5套热切主题   │  │   ├─ 文件/代码/Diff/MD/图 (`syntect`/`image`) │
  │ 适用：终端重度用户、远程 SSH、无桌面环境       │  │   └─ 网页/PDF (`wry` 按需局部 Child WebView)  │
  └──────────────────────┬───────────────────────┘  │ • 右栏: 真Git卡 + 动态/留言/Git/文件/计划5页签 │
                         │                          │ • 面板: `⌘K` 全局命令面板 + 9套主题热切换      │
                         │                          └──────────────────────┬───────────────────────┘
                         │ 本地 NDJSON RPC / StreamEvent                   │ 本地 HTTP/WS (Token鉴权) + 直连 IPC
                         │ • Unix: ~/.hive/hive.sock (UDS)                 │ • ~/.hive/desktop.json (127.0.0.1:0)
                         │ • Win:  ~/.hive/hive.endpoint                   │ • /api/fs/tree & /api/fs/read (只读沙箱)
=========================▼=================================================▼========================
  统一微内核守护进程 `hived`（Go 单二进制，`CGO_ENABLED=0` 交叉编译 6 大平台架构）
  ┌────────────────┬────────────────┬──────────────────┬────────────────┬──────────────────────────┐
  │ SQLite WAL状态机│ Git双路径探针   │ 事件驱动调度器     │ 共驾唤醒桥      │ 跨平台持久 PTY + MCP服务  │
  │ Session/锁/板/ │ ResolveWorktree│ 门控/配额暂停/    │ TerminalBridge │ POSIX PTY + Win ConPTY   │
  │ Plan/TurnEvent │ InspectGitCtx  │ 无头单轮执行(B)   │ 面向连接注册(A) │ 64KB 环形回放 + 双向注入  │
  └────────────────┴────────────────┴──────────────────┴────────────────┴──────────────────────────┘
====================================================================================================
```

### 3.3 `wry` 按需局部系统子 WebView 生命周期与防遮挡门控

为确保桌面端既能自由浏览任意网页（`localhost` 预览、GitHub PR、技术文档、Google 搜索，完全突破 `iframe` 的 `X-Frame-Options`/`CSP` 限制）和高清预览本地 `.pdf`，又不退化为全屏 WebView 套壳，遵循四条硬约束：

1. **0 驻留原则**：应用启动后或未打开任何网页/PDF Tab 时，进程内 **0 `wry` WebView 实例**，不分配任何 WebKit/WebView2 渲染子进程。
2. **按需局部挂载**：仅当用户在中间工作区新建并激活「网页浏览 Tab」或「PDF 预览 Tab」时，在中间内容画布的精确逻辑矩形（扣除顶栏 `36px`、左栏宽、右栏宽、Tab 条 `32px` 与 GPUI 原生地址工具栏高度）创建或绑定原生子 `WebView`（macOS `WKWebView` / Windows `WebView2` / Linux `WebKitGTK`），并在窗口缩放、侧栏拖拽调宽或折叠时实时同步 `set_bounds`。
3. **顶层浮层防遮挡门控（Z-Order Guard）**：原生操作系统 Child WebView 位于 GPU 画布之上，若不显式隐藏会遮挡 GPUI 绘制的弹出层。因此每当发生以下任一状态迁移，宿主必须立即调用 `webview.set_visible(false)`：
   - 中间工作区切换至 Agent CLI / Shell / 代码 / Diff / Markdown / 图片等非网页 Tab；
   - 打开任意 GPUI 模态弹窗或浮层（`⌘K` 全局命令面板、Quick Commands 菜单、新建 Session/成员对话框、设置面板、左栏右键上下文菜单）；
   - 切换 Session 且目标 Session 当前激活 Tab 非网页/PDF。
   当浮层全部关闭且当前激活 Tab 仍为网页/PDF 时，立即重算矩形并恢复 `set_visible(true)`。
4. **即关即毁**：关闭最后一个网页/PDF Tab 时同步销毁底层 `wry` 实例，内存回落至纯 GPU 原生基线。

---

## 4. 共驾不打断自动唤醒架构（`TerminalBridge`）

传统多 Agent 终端管理器一旦人工接管（attach）某个成员的交互式终端，往往会写入静态 `attached` 锁导致后台调度停摆，或者强杀前台进程触发无头执行造成脑裂。Hive V2 通过 `internal/daemon/termbridge.go` + `scheduler.go` + `ptyhost/manager.go` 实现**面向连接的双通道共驾唤醒机制**。

```mermaid
sequenceDiagram
    participant Board as hived 留言板 & Scheduler
    participant Bridge as hived TerminalBridge<br/>(内存动态连接表)
    participant Host as 终端宿主<br/>(Hive Desktop / hive open / cockpit)
    participant PTY as 原生 Agent CLI PTY<br/>(agy / codex)

    Host->>Bridge: 建立长连接 RPC worker.terminal_bridge(session_id, member, source, pid)
    Bridge-->>Host: ACK OK，LiveTerminals +1，广播 StreamEvent(member) ➔ 双端亮起 [TTY] 徽章

    Note over Board: 新帖子 @agy 到达（且 @agy 非 hibernated/killed）
    Board->>Bridge: HasLiveTerminal(session_id, "agy") ?
    alt Channel A：共驾在线终端直投 (LiveTerminals > 0)
        Board->>Bridge: DispatchWake(TerminalWakeEvent{trigger_seq, prompt})
        Bridge-->>Host: 投递给最新挂载的终端连接（倒序单投，防重复注入）
        Host->>PTY: InjectWakePrompt(prompt, typingGuard=10s)
        Note over Host,PTY: ① 轮询 LastUserInputAt，确保人工停敲满 10s<br/>② Phase 1: 写入单行清洗后提示词<br/>③ 等待 120ms（防 TUI 误判为粘贴换行）<br/>④ Phase 2: 写入 CR (\r) 触发原生提交
        Board->>Board: 写入 turn_event(terminal_wake) 实时同步右栏动态
    else Channel B：无在线终端回退 (LiveTerminals == 0)
        Board->>Board: 按并发上限拉起无头单轮执行 (agy/codex headless turn)
    end

    Note over Host,Bridge: 用户关闭终端或进程异常退出
    Host--xBridge: Socket EOF (<1ms 探测)
    Bridge->>Bridge: defer unregister() 立即清理，LiveTerminals 归零，零僵尸锁
    Note over Board: 下次任务无缝回退至 Channel B 无头执行
```

### 4.1 关键工程约束（已于代码内核落地）
1. **面向连接自动反注册**：`TerminalBridge` 以 `sessionID:memberName` 维护内存活跃连接切片，伴随专用读协程探测 Socket EOF；进程崩溃或终端关闭在 `<1ms` 内自动注销，彻底消灭静态 `attached` 残留锁。
2. **断线自愈重连**：客户端统一经 `RunTerminalWakeBridge`（`400ms` 重试间隔）维持桥接，即使 `hived` 热重启也能无感恢复在线共驾注册；并通过单调递增 `lastSeq` 去重防止同一任务被重复注入。
3. **10 秒人工打字防抢焦 + 两段式提交**：`ptyhost.Session.InjectWakePrompt` 持续检查 `LastUserInputAt`，仅在人类停止敲击满 `10s`（`typingGuard`）后才加锁注入；发送时将提示词清洗为单行，先写正文、停顿 `120ms` 再写 `\r`，保证现代 TUI（`agy`/`codex`）准确提交而非当作多行粘贴。
4. **人工暂停最高优先级**：当人类显式暂停某成员（`paused` 归一化为 `hibernated`）时，无论其是否存在活跃共驾终端，调度器一律拦截自动唤醒（仅允许人类直接在终端内与其手动对话），直至人工点击恢复（`waiting`）。
5. **外部 `@coord` 非侵入原则**：`@coord` 不注册无头自动调度，桌面端中列对 `@coord` 默认采用「按需点击启动终端」策略，绝不自动启动新进程抢占用户外部已运行的原生 `@coord` 会话。

---

## 5. 双端同构零跳转左侧三层树与中右栏协同

为彻底消除 V1/早期原型「先进入大厅 ➔ 选中某个 Session 跳转进入工作台 ➔ 退出回大厅切换项目」的割裂感，纯终端版 `hive` 与桌面端 `Hive Desktop` 强制落地**同构零跳转三栏信息架构**：

1. **左栏：零跳转三层折叠树（Project ➔ Session ➔ Member & PLAN）**
   - 统一调用 `session.list(IncludeAll: true)` 按项目入口目录（`repo_root`）分组聚合；
   - 第一层展示已添加的项目目录（支持 `+ 添加项目目录`，普通文件夹/主仓/Linked Worktree 均 0 强制建 Worktree）；
   - 第二层展示该项目下的全部 `Hive Session`（支持原地新建/归档/删除）；
   - 第三层展开当前或任意 Session 下的团队成员（呼吸状态灯、`🔒` 写锁、`[TTY]` 共驾标记、真实分支名）与 `📋 全局计划 (PLAN)`；
   - **原地秒切**：光标或鼠标跨项目、跨 Session 选中任意成员时，中列与右栏就地无闪屏切换，不退出应用、不销毁后台运行中的终端。
2. **纯终端版零跳转底座升级（`internal/cockpit`）**
   - 敲 `hive` 一步直入左中右三列工作台，私有隐藏 `tmux -L hive` 升级为**单一工作台会话 `hive_workspace`**（不再按单个 `session_id` 拆分独立 tmux session）；
   - 所有跨项目/跨 Session 的成员原生 CLI、普通 Shell（`T`）均作为 `hive_workspace` 下的隐藏后台窗格持久化保活，切换时经 `swap-pane -d` `<5ms` 原地置换中列；内置文件/代码高亮/Diff 预览（`f` 或右栏文件回车）直接在中列轻量展示，零跳出体验。
3. **桌面端按 Session 记忆多 Tab 工作台（`desktop/hive-gpui`）**
   - 中列支持 4 类原生/按需 Tab（Agent CLI、普通 Shell + Quick Commands、原生代码/Diff/Markdown/图片预览、`wry` 网页/PDF 预览）；
   - 每个 `Hive Session` 独立持久化并记忆各自打开的 Tab 集合与激活 Tab，跨 Session 切换瞬间还原现场；
   - 左/右栏宽与折叠态、主题选择均持久化落盘，与纯终端版共享统一的交互心智与快捷键映射（完整规范见 [`docs/07`](./07-full-feature-breakdown-and-alignment.md) 与 [`docs/09`](./09-ui-design-system.md)）。

---

## 6. 演进里程碑总览（M1 → M4）

| 里程碑 | 核心目标 | 关键交付与状态 |
| :--- | :--- | :--- |
| **M1** | Git 双路径根治 + 三列终端原型 | `ResolveWorktreeRoot` / `InspectGitContext`、`external` 模式、右栏 Git 面板、初始 `hive cockpit` 私有 tmux 三列 |
| **M2** | 跨六架构无 CGO 微内核 + 持久 PTY + 共驾唤醒 | `internal/sysproc` 六架构交叉编译、`internal/ptyhost`（POSIX + ConPTY + 64KB 环形回放）、`TerminalBridge` 共驾不打断唤醒 |
| **M3** | 本地 Desktop 网关 + 降级 Web 原型 | `internal/desktop` 本地 Token 鉴权 HTTP/WS 网关、`desktop.json`、Universal 外壳原型（现保留作降级兼容层） |
| **M4（当前架构）** | **选项 A 混合原生 `GPUI` 桌面端 + 双端零跳转同构体验** | ① `desktop/hive-gpui`（Rust `GPUI` + `alacritty_terminal` + `hive-pty-host` 持久宿主 + `syntect`/`image` + `wry` 局部 WebView，产物 `bin/Hive.app`）；② 纯终端 `hive` 升级单一 `hive_workspace` 零跳转三层树 + `internal/fsview` 内置代码/Diff 预览 + 4 页签右栏 + 多主题与 `Ctrl+K` 面板；③ 完整落地 [`07-full-feature-breakdown-and-alignment.md`](./07-full-feature-breakdown-and-alignment.md) 与 [`09-ui-design-system.md`](./09-ui-design-system.md) |
