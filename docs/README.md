# Hive 架构与设计文档索引

> **项目定位**：Hive（本地微内核守护进程 `hived` + 纯终端三列同构工作台 `hive` + 原生 Rust `GPUI` 桌面端 `Hive Desktop`）是一套**以独立 `Hive Session` 为隔离边界、0 强制 Worktree、面向跨异构 AI CLI（Antigravity `agy` / Claude Code `claude` / OpenAI `codex` 及可扩展驱动）的本地原生多智能体工作台与编排引擎**。

---

## 核心设计信条

1. **双端同构零跳转工作台 + 原生 CLI 零损体验**
   日常与任意 Agent 的交互 **100% 运行在原汁原味的官方原生 CLI 中**（完整保留原生斜杠命令、`@file` 补全、中文 IME、剪贴板粘贴/截图、沙盒审批与终端流能力），坚决不重造阉割版聊天框。纯终端版 `hive`（Go + BubbleTea + 私有隐藏 `tmux -L hive`）与原生桌面端 `Hive Desktop`（**Rust `GPUI` + `alacritty_terminal` + `hive-pty-host` 持久终端宿主 + `syntect`/`image` + 按需局部 `wry` WebView**）共享同一套「左栏零跳转三层树 ➔ 中列多类型工作台 ➔ 右栏全高检视器」结构，跨项目、跨 Session 原地秒切不断线。
2. **一等公民 `Hive Session` 严格隔离 + 0 强制 Worktree + 原生多仓库项目**
   支持直接打开任意普通文件夹、单 Git 仓、多仓外层工作区或非主 Linked Worktree，新建 Session **零强制建 Worktree**；同一项目下可并存任意多个逻辑隔离的 `Hive Session`，并支持将多个关联仓库/子目录通过 `--add-dir` 原生注入同一智能体会话。
3. **共驾不打断自动唤醒（`TerminalBridge`）+ 更新零中断（`hive-pty-host`）**
   采用面向连接的 `worker.terminal_bridge` 双通道调度：交互终端在线时自动保护人工输入，关闭终端后无缝回退按需无头单轮执行（空闲 0 进程、0 内存、0 Token）。桌面端所有交互终端由独立脱离进程组的 `hive-pty-host` 托管，应用热更新或重启 GUI 期间终端进程与智能体对话持续存活、重连瞬间回放 512KB 实时 ANSI 现场。
4. **正交可插拔协作治理 + 全介质层级路径锁**
   将协作治理制度从 `Team` 模式中彻底解耦为可插拔策略（默认轻快的 `cooperative` 协同分治，按需一键启用 `adversarial` 异构红蓝制衡、`autonomous` 自主主从或 `open` 自由研讨）；提供 `scoped_dir` 与层级路径前缀互斥锁，使多 Git 仓与纯非 Git 普通文件夹项目均享有防写覆盖并发保护，并内置 `Workspace Atlas` 两级拓扑图谱与 `ephemeral` 即用即毁弹性调度。
5. **原生高性能视觉与设计体系**
   建立统一响应式排版与组件尺寸规范（见 [`09-ui-design-system.md`](./09-ui-design-system.md)），内置 9 套精调明暗语义主题（System / Hive Light / Hive Dark / Tokyo Night / Catppuccin Mocha / Catppuccin Latte / Nord / Gruvbox Dark / Gruvbox Light），以 0 Electron、平时 0 WebView 驻留的原生 Metal/Vulkan/DX12 GPU 架构运行。

---

## 文档导航

| 编号 | 文档 | 核心内容 |
|---|---|---|
| `01` | [前序范式深度复盘与架构取舍](./01-prior-art-and-paradigm-analysis.md) | 复盘早期文件级异构 Swarm 原型、原生 `/swarm` 模式与开源多 Agent 终端管理器架构；明确「取什么、砍什么」及代际对比矩阵。 |
| `02` | [`hive` 总体架构、双面分离交互与功能边界设计](./02-hive-architecture-and-tui-design.md) | 详述双面分离范式、全局单守护进程 `hived` + 一等公民 `Hive Session` 隔离树、四大一等角色模型、双通道反向唤醒桥与技术栈评估。 |
| `03` | [`hive` V1（`v0.1.0`）详细工程设计规格书](./03-hive-v1-specification.md) | V1 完整工程蓝图：`Hive Session` 全生命周期与四重防串台规范、Go 工程目录、`.hive.toml` 模板、SQLite WAL 完整 DDL、无头驱动命令契约与 MCP 工具规格。 |
| `04` | [`hive` V2 三层正交领域模型、共驾唤醒内核与原生双态工作台](./04-hive-v2-architecture.md) | 记录混合原生桌面架构（Rust `GPUI` + `alacritty_terminal` + `syntect`/`image` + 按需局部 `wry` WebView）、共驾不打断自动唤醒 `TerminalBridge` 协议与双端同构三层树演进路线。 |
| `07` | [全量原子级功能拆分与双端对标规范](./07-full-feature-breakdown-and-alignment.md) | 覆盖 10 大功能域、72 项原子交互与视觉细目，系统追踪桌面端与终端端功能对齐状态与演进路线。 |
| `08` | [多仓库复合项目与跨仓 Session 组织架构设计](./08-multi-repo-workspace-architecture.md) | 阐述四层原生多仓领域模型、按需勾选子仓隔离策略、`--add-dir` 多目录 CLI 打通以及按仓库粒度写锁设计。 |
| `09` | [Hive UI 设计标准与视觉规范](./09-ui-design-system.md) | 定义桌面端响应式字号缩放 `ui_px`、输入框/按钮抗挤压高度 Token、色阶语义、单色矢量图标纪律、浮层遮挡隔离与左侧角色/会话行前置状态点规范。 |
| `10` | [Hive 六大架构升级设计与全量测试验收计划](./10-six-pillars-upgrade-and-test-plan.md) | 完整归档子仓粒度写锁与双态门控、轻量 Task DAG 与静默进展贴、SOUL/MEMORY 有界记忆与模板预设、结构化决策卡与 Diff 行级审查、轻量触发器与外部拍板桥、远端配对网关与六大无头驱动的架构落点及 28 项测试矩阵。 |
| `11` | [工作区拓扑图谱（Workspace Atlas）、弹性会话连续谱与正交协作治理架构设计](./11-workspace-atlas-and-elastic-governance-architecture.md) | 系统阐述三维正交上下文基座（`ATLAS.md × MEMORY.md × SOUL.md`）、`Workspace Atlas` L0/L1 双入口引擎与零污染 Worktree 继承协议、弹性 `Solo` 主控与 `ephemeral` 即用即毁自动退役及批次汇聚唤醒桥、可插拔 `governance` 治理矩阵与非 Git `scoped_dir` 层级路径锁架构及验收矩阵。 |
