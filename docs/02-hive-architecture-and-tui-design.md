# 02 · `hive` 总体架构、双面分离交互与功能边界设计

本文档定义 `Hive`（CLI 与伴生看板 `hive` + 本地全局微内核守护进程 `hived`）的定稿总体架构，重点确立两大核心原则：
1. **双面分离交互**：与 `@coord` 对话 **100% 复用原汁原味的官方 `agy` / `codex` CLI**，绝不重造聊天框；自研 TUI 专注做纯粹、高颜值的**伴生全景看板 `hive board`**；
2. **一等公民 `Hive Session` 严格隔离**：所有会话启动、角色编制、留言板、Worktree 与写锁均严格归属于独立的 `hive_session_id`，同仓库多任务并行或跨仓库协作绝不混合。

---

## 一、双面分离交互架构：原生 `@coord` CLI + 伴生 `hive board` 结构化看板

### 1. 为什么绝不重造 `@coord` 聊天框，同时又要做 `hive board` 看板？

- **为什么不能自己造 `@coord` 对话框**：`agy` 和 `codex` 原生界面已打磨出完整的 `/plan`、`/compact`、`/model`、`/review`、`/usage`、拖入图片识别、`@file` 模糊补全、多行中文输入法（IME）编辑与沙盒权限确认弹窗。自己造聊天壳子不仅体验必输原生，还被迫无休止桥接官方新命令。
- **为什么也不能只靠 `hive status` / `hive watch`**：多 Agent 并行协作时，人类需要像 Antigravity CLI 的 `/swarm board` 一样，随时一眼看清 `Coordinator / Worker / Verifier / Monitor` 的状态、公共留言板流向与每一个后台成员的结构化实时输出。
- **双面分离的工程红利**：把主对话交还原生 CLI 后，`hive board` 彻底卸下了“重造复杂多行中文聊天编辑器”的包袱，回归**纯粹的结构化监控与单键调度仪表盘**，既保留了 100% 原生交互体验，又彻底抛弃了 `aoe` 那种 `tmux` 伪终端套娃抓屏与 Live Mode。

### 2. 左右双屏黄金搭档原型（原生终端分屏，零 PTY 套娃）

人类可以在 Ghostty / iTerm2 / WezTerm / Kitty 中按习惯手动分屏（或使用 `hive up` 调用当前终端原生分屏 API 一键排好左右两窗——仅做窗口排版，绝不抓屏套娃）：

```text
┌─ 左屏 / Tab 1：100% 原生 agy 或 codex ──────────┐ ┌─ 右屏 / Tab 2：`hive board` 伴生看板 TUI ──────────────┐
│ (由 `hive new/coord` 注入 MCP+Skills 后 exec)   │ │ Session: hs_8f3a (5m-v5-paper) │ 🔒 verifier @ 17cc596│
│                                                 │ │ [1 Live Stream ●]  [2 Board #seq]  [3 Overview]  [S]切│
│ 原汁原味支持所有官方原生能力：                    │ │ ───────────────────────────────────────────────────── │
│ • /plan /model /compact /review /usage /credits │ │ MEMBERS (↑/↓ 切换)      │ LIVE OUTPUT: @verifier       │
│ • 拖图片、@file 补全、多行中文 IME、权限审批弹窗  │ │   ○ @coord   agy  wait  │ ● working · Turn #18 · 42s   │
│ • 原生自动识别 .agents/skills/ -> /hive-spawn 等 │ │   ⏸ @gpt     cdx  pause │ 💭 核验单侧 Up 补集镜像精度... │
│                                                 │ │ ▸ ● @verifier agy run  │ ▸ Edit adapters.py (+28 -9)  │
│ @coord: #350 15m 标定防线生效，请拍板 1 或 2：    │ │   ○ @monitor agy  idle  │ ▸ Bash pytest -q -> 29 pass  │
│   [1] 单侧 Up 常驻跑 15h (~3.3GB，推荐)          │ │ ─────────────────────── │ ▸ Post 准备发 #352 TELEMETRY  │
│   [2] 单侧 Up 常驻跑 48h (~10.6GB)               │ │ PLAN (by @coord)        │ RECENT (#350-#351):          │
│                                                 │ │  ✓ 51维特征同源对齐      │  #351 DECISION -> @verifier  │
│ > 1，顺便把 /compact 跑一下压缩上下文_            │ │  ● home-v1 15h 采跑     │  #350 TELEMETRY -> @coord    │
│                                                 │ │ ───────────────────────────────────────────────────── │
│ (后台 hive wait 零阻塞待命，里程碑一到自动醒来)   │ │ [p]休眠 [m]切模型 [l]切锁 [n]加人 [@]插话 [o]原生打开 │
└─────────────────────────────────────────────────┘ └───────────────────────────────────────────────────────┘
```

### 3. 原生 `@coord` 的无感融入与双通道反向唤醒桥

- **薄启动器交权（`hive new` / `hive resume` / `hive coord`）**：
  `< 50ms` 内拉起后台 `hived`，向当前项目注入 `hive mcp` 与 `.agents/skills/hive-*/SKILL.md`（`agy` 与 `codex` 均原生自动扫描 `.agents/skills/` 映射为原生斜杠命令），随后直接系统 `exec` 移交终端给官方 `agy` 或 `codex`。
- **后台里程碑反向唤醒原生 `@coord`（双通道零轮询）**：
  - **`agy` 做 `@coord`（Reactive Wakeup 通道）**：`@coord` 每次派单收尾时挂一个后台命令 `hive wait --session <sid> --agent coord`（`WaitMsBeforeAsync: 500`），阻塞在 `hived` 的 Unix Socket 上（0 CPU / 0 Token，**完全不阻塞你在左屏原生输入框随时打字或敲 `/...` 命令**）。一旦后台 Worker 产生里程碑事件，`hived` 推流并令 `hive wait` `exit 0`，触发 `agy` 原生后台任务完成回调瞬间唤醒 `@coord` 汇报。
  - **`codex` 做 `@coord`（`codex queue --resume` 直推通道）**：`hived` 记录了 `@coord` 绑定的 `coord_thread_id`；里程碑触发的同一毫秒，`hived` 直接执行 `codex queue --thread <coord_thread_id> --message "[HIVE <sid> #seq] 请调用 hive_read 汇总汇报" --resume`，零轮询直推唤醒原生 `codex` 会话（不向命令行拼接外部未转义正文，杜绝注入风险）。

---

## 二、全局单守护进程 `hived` 与一等公民 `Hive Session` 严格隔离模型

### 1. 为什么采用「全局微内核 `hived` + 独立 `Hive Session` 命名空间」？

如果把状态库简单绑定为“每个仓库一个单一 Swarm”，一旦在同一仓库同时推进两个课题（例如在 `acme-workspace` 里同时做 `feat-engine-v2` 和 `feat-analytics`，或保留历史 Session 随时恢复），成员名、留言板序号、`git worktree` 和写锁都会发生严重混串。

因此 `hive` 将 **`Hive Session`（`hive_session_id`，如 `hs_20261224_8f3a`）** 定义为系统最高级别的根隔离单元，由本机唯一轻量守护进程 `hived`（`~/.hive/hive.db` + `~/.hive/hive.sock`）统一托管：

```text
Global hived (~/.hive/hive.db · SQLite WAL + ~/.hive/hive.sock · Unix Domain Socket)
 │
 ├── Hive Session A: id="hs_8f3a"  name="feat-engine-v2" repo="/.../acme-workspace" [active]
 │    ├── @coord     (agy,   native_id="conv-111", readonly)
 │    ├── @gpt       (codex, native_id="thrd-222", inherit · 独占该 repo 主工作树)
 │    ├── @verifier  (agy,   native_id="conv-333", worktree="~/.hive/worktrees/hs_8f3a/verifier")
 │    ├── Board      #1 .. #351  (仅归属 hs_8f3a，seq 从 1 独立递增)
 │    ├── Plan       Goal & Threads (仅归属 hs_8f3a)
 │    └── Lock       本 Session 独立写锁流转 (gpt <-> verifier)
 │
 └── Hive Session B: id="hs_c49d"  name="feat-analytics" repo="/.../acme-workspace" [active]
      ├── @coord     (codex, native_id="thrd-444", readonly)
      ├── @gpt       (codex, native_id="thrd-555", worktree="~/.hive/worktrees/hs_c49d/gpt")
      ├── @verifier  (agy,   native_id="conv-666", worktree="~/.hive/worktrees/hs_c49d/verifier")
      ├── Board      #1 .. #18   (与 hs_8f3a 100% 物理与逻辑隔离！)
      └── Lock       本 Session 独立写锁流转 (均在独立 worktree，不碰主工作树)
```

### 2. 同仓库多 Session 并发的物理防踩踏保护

- **逻辑隔离**：不同 Hive Session 可以使用相同的成员名（都有 `@gpt`、`@verifier`），各自的 `#seq`、留言、Plan、Token 遥测、Worktree 路径（`~/.hive/worktrees/<session_id>/<member>`）与分支名（`hive/<session_slug>/<member>`）均按 `session_id` 严格隔离，关闭或删除 Session 时按 `session_id` 级联清理，绝不影响其他 Session。
- **物理主工作树互斥（Repo Main-Tree Guard）**：同一物理仓库目录 `repo_root` 在同一时刻**至多允许 1 个 `active` Hive Session 挂载 `workspace = "inherit"`（直接改主工作树）**；当同仓库创建第 2 个并发 `active` Session 时，`hived` 底层唯一索引自动拦下重复的 `inherit` 申请并强制/引导其使用独立 `worktree` 或 `readonly`，彻底杜绝两个 Session 在同一个主目录改代码互相覆盖。

---

## 三、系统五层架构与四大一等角色

```text
┌───────────────────────────────────────────────────────────────────────────────────┐
│ L1 · 多模态交互接入层 (Multi-Surface Clients)                                       │
│   ├─ `hive new / resume / coord` : 薄启动器，注入 MCP+Skills 后 exec 移交原生 CLI   │
│   ├─ `hive board [-s <sid>]`     : 伴生结构化看板 TUI（零聊天框，零 PTY 抓屏）       │
│   ├─ `hive <subcmd> [-s <sid>]`  : 极简无头 Unix CLI（全支持 --json，方便自动化）    │
│   └─ `hive mcp`                  : 标准 MCP stdio Server（强绑定 session_id+agent） │
└────────────────────────────────────────▲──────────────────────────────────────────┘
                                         │ Unix Domain Socket (`~/.hive/hive.sock`)
┌────────────────────────────────────────▼──────────────────────────────────────────┐
│ L2 · 编排与治理微内核 (`hived` 全局单守护进程 + SQLite WAL `~/.hive/hive.db`)         │
│   ├─ Session Registry : 多 Hive Session 隔离路由、四重防串台校验、级联生命周期管理   │
│   ├─ Event Bus        : 按 session_id 分片的 Pub/Sub，实时推送 TUI + 里程碑降噪唤醒 │
│   ├─ Lease Lock & Gate: PID 租约锁 + 同仓主树互斥 + Git 洁净提交 + Fix-on-Review    │
│   ├─ L0 Watchdog      : 0 Token 监控进程存活、Turn 超时、429 熔断休眠、死锁滞留告警  │
│   └─ Snapshot Export  : 可选导出当前 Session 只读归档 `~/.hive/archives/<sid>/`     │
├───────────────────────────────────────────────────────────────────────────────────┤
│ L3 · 四大一等角色模型 (均严格归属单个 Hive Session)                                 │
│   Coordinator (@coord) │ Worker (@gpt / @agy-*) │ Verifier (@verifier) │ Monitor  │
└───────────────▲───────────────────────────────────────────────▲───────────────────┘
                │ stdio JSONL (无头按需单轮执行)                   │ git worktree / status
┌───────────────▼───────────────────────────┐ ┌─────────────────▼───────────────────┐
│ L4 · 异构无头驱动层 (Headless Drivers)      │ │ L5 · 工作区隔离层 (Workspace Mgr)    │
│   ├─ AgyDriver  : `agy -p --no-server     │ │   ├─ readonly  (只读审计/禁持锁)      │
│   │                --output-format        │ │   ├─ inherit   (主工作树，跨Session互斥)│
│   │                stream-json`           │ │   └─ worktree  (~/.hive/worktrees/  │
│   ├─ CodexDriver: `codex exec --json` /   │ │                 <sid>/<member>)     │
│   │               `codex exec resume`     │ │                                     │
│   └─ Extensible : ClaudeDriver 等预留接口   │ │                                     │
└───────────────────────────────────────────┘ └─────────────────────────────────────┘
```

### 四大一等角色权责（单 Hive Session 内）

| 角色 | 默认命名 | 写锁权限 | 运行形态与职责 |
|---|---|---|---|
| **Coordinator** | `@coord` | **永不持锁（只读）** | 运行在左屏**原生 `agy` / `codex` CLI**；维护本 Session 的 `plan`、面向人类做四段式里程碑汇报、防死锁调拨写锁、在护栏内按需动态孵化/回收 Worker。 |
| **Worker** | `@gpt` / `@agy-*` | 主仓持锁或独立 `worktree` | 后台无头按需运行（`waiting = 0 进程`）；承担核心实现、策略实验或分片并发赛马。 |
| **Verifier** | `@verifier` | 接收交审写锁（支持 `Fix-on-Review`） | 后台无头按需运行；推荐采用与主刀异构的模型做对抗红队复审，连续打回满 2 轮或局部 `<=100` 行问题必须当场直接修完 Commit 交回。 |
| **Monitor** | `@monitor` | **严禁持锁（只读）** | **双层防卡死**：**L0 层**由 `hived` 内核 0 Token 定时扫描崩溃/超时/429/未读滞留；**L1 层**（可选添加）借鉴 `agy` `swarm_monitor`，仅在“全员 `waiting` 且目标未 `[done]`”时唤醒轻量模型分析 `#seq` 精准点名破局。 |

---

## 四、自动 + 手动管控 Worker Session 与成员状态机

### 1. 成员统一状态机（严格作用域于当前 `session_id`）

```text
           [add / spawn / adopt]
                     │
                     ▼
  ┌────────────── waiting (0 进程 / 0 Token) ◄────────────────────┐
  │                  │   ▲                                        │
  │ [pause /         │   │ [无头 Turn exit 0]                      │ [退出原生 CLI]
  │  429 自动熔断]    │   │                                        │
  ▼                  ▼   │                                        │
hibernated ◄───► working (无头子进程运行中) ──[崩溃/超时]──► failed  │
(硬拦截一切唤醒)      │                                            │
                     └───[按 o / hive open]──────────────► attached (原生 CLI 直连)
                     │
                     ▼ [retire / TTL / Session 关闭]
                   killed (归档事件 + 安全清理 worktree)
```

### 2. 手动管控 + `@coord` 自动孵化四道硬护栏
- **人类手动控制**：通过 CLI（`hive worker add / adopt / pause / resume / model / rm`）或 `hive board` 单键（`n / p / m / l / @ / o`）随时介入；支持 **`adopt`** 将外部已聊了一半的 `agy`/`codex` 原生会话无损纳管进指定 Hive Session。
- **`@coord` 动态自动创建**：通过 `hive_worker_spawn / hive_worker_retire` MCP 工具按需拉起分片并发 Worker 或配额耗尽替补，同时受 `hived` 内核强制校验的 **4 道硬护栏** 保护：
  1. **并发与总数上限**：受 `.hive.toml` `max_total_members` 与 `max_concurrent_turns` 硬限，超限转 `HUMAN_GATE`；
  2. **权限单调递减**：动态创建的 Worker 仅允许 `readonly` 或 `worktree`，严禁自动获取主目录 `inherit` 写锁或越权沙盒；
  3. **项目红线宪章自动注入**：新 Worker 首轮自动由 `hived` 拼接 `.hive.toml` 中的红线与工具契约；
  4. **TTL 自动回收**：必须绑定 `ttl`（如 `2h`），到期或所属 Session 归档时自动级联清理 Worktree。

---

## 五、功能边界表（In-Scope vs Out-of-Scope）

| 维度 | **In-Scope（`hive` 核心必做）** | **Out-of-Scope（坚决砍掉 / 交还原生工具）** |
|---|---|---|
| **交互与界面** | 薄启动器 `exec` 移交原生 `agy`/`codex` 对话 `@coord`；纯粹结构化伴生看板 `hive board`（支持多 Session 切换）；无头 CLI（`--json`） | **坚决不重造 `@coord` 聊天框**、**不做**原生 `/...` 命令桥接、**不做** `tmux` PTY 抓屏套娃与 `aoe` Live Mode、**不做**主题/音效/移动端 Web 隧道 |
| **Session 与隔离** | 一等公民 `Hive Session` 全生命周期、四重防串台身份路由、按 `session_id` 隔离的 `#1..#N` 留言板与 `~/.hive/worktrees/<sid>/<member>`、同仓主树互斥保护 | **不做**隐式跨 Session 共享成员或混合留言板 |
| **异构执行引擎** | `agy` / `codex` 无头按需拉起、原生 `session_id` 续接、JSONL 归一化事件流、热切模型、429/崩溃秒级熔断、双通道反向唤醒原生 `@coord` | **不自研** LLM API 调用、工具沙盒、文件编辑器或账号登录系统——100% 复用官方 `agy`/`codex` 二进制与本地凭据 |
| **协作治理内核** | PID 租约写锁、交审即交锁、Git 洁净提交校验、`Fix-on-Review` 轮次追踪、里程碑聚合降噪、L0 看门狗与动态 Spawn 护栏 | **不在内核硬编码特定业务指标**（业务测试与校验一律通过 `.hive.toml` 钩子配置注入） |

---

## 六、技术栈定稿评估

将 `@coord` 聊天界面交还给官方原生 CLI、让自研 TUI 专注做**伴生结构化看板 `hive board`** 后，**Go 单二进制**成为毫无短板的最优解：

- **技术栈**：`Go 1.23+` + `cobra`（CLI）+ `modernc.org/sqlite`（零 CGO 纯 Go SQLite WAL）+ `Charmbracelet`（`bubbletea` + `lipgloss` + `glamour` 现代无重框流式看板与 Markdown 高亮）+ 标准库 `net`（Unix Socket）/`os/exec`（无头子进程管道管理）。
- **核心优势**：
  1. 彻底避开了 Go TUI 唯一的痛点（复杂多行中文 IME 聊天输入框）；
  2. 一个静态单二进制内置 `hived`、`hive coord`、`hive board`、`hive mcp` 和全部无头管理命令，零 Node/Python 运行时依赖；
  3. 表现层与 `hived` 严格通过 Unix Socket JSON-RPC + Pub/Sub 解耦，未来扩展新驱动（如 `ClaudeDriver`）或新视图层无需改动微内核架构。

完整的 V1 工程实现细节（SQLite 完整 DDL、`.hive.toml` 规范、实测命令参数、MCP 工具 Schema 与开发验收步骤）见 [03-hive-v1-specification.md](./03-hive-v1-specification.md)。
