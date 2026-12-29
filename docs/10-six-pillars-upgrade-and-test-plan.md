# Hive 六大架构升级设计与全量测试验收计划

> **文档状态**：波次 1 ~ 波次 4（开发总装 + 双红队独立验收 + 缺陷闭环复测）已全部完成，28/28 项验收矩阵 100% PASS（基准提交 `51d21fa` / `a701483`，兼容叠加最新 `main`）。
> **关联文档**：[`03-hive-v1-specification.md`](./03-hive-v1-specification.md) · [`04-hive-v2-architecture.md`](./04-hive-v2-architecture.md) · [`08-multi-repo-workspace-architecture.md`](./08-multi-repo-workspace-architecture.md)

---

## 1. 升级背景与总体架构

本次六大架构升级（Six Pillars Upgrade）在严守 Hive「本地微内核 `hived` + 一等公民 `Hive Session` 隔离 + 双端同构工作台（Go TUI & Rust GPUI）」核心信条的前提下，将系统能力从单仓代码红蓝协作全面演进为**原生多仓并行 + 非代码写作/研究团队 + 可执行 Task DAG + 跨会话有界项目记忆与角色灵魂 + 结构化人类决策卡与 Diff 行级直审 + 零 Token 轻量触发器与外部双向拍板桥 + 远端节点配对与六大一等无头驱动**。

```mermaid
flowchart TB
    subgraph Surfaces["双端交互面 & 外部通道"]
        GPUI["Rust GPUI 原生桌面端<br/>决策卡 / Diff 行级批注 / 多仓锁 / DAG 视图"]
        TUI["Go TUI & CLI (`hive`)<br/>1..9 快捷拍板 / decide / review-diff / memory / trigger / peer"]
        MCP["MCP stdio Server (14 Tools)<br/>LockedSessionID 四重防串台护栏"]
        EXT["外部通知与入站桥<br/>飞书卡片(HMAC) / Telegram / Webhook"]
    end

    subgraph Kernel["本地微内核 hived (`internal/daemon`)"]
        RPC["JSON-RPC Dispatcher<br/>session / board / lock / worker / memory / template / trigger / peer"]
        DAG["可执行轻量 Task DAG<br/>环检测 + 自动解锁唤醒"]
        SCHED["Event-Driven Scheduler<br/>SOUL/MEMORY 首轮注入 + 防注入硬围栏"]
        TRIG["Lightweight Trigger Engine<br/>Condition 探测 / Cron 巡检 (0 Token)"]
        GATE["双态 PATCH 门控 (`internal/gate`)<br/>多仓 Git 校验 & 写作文档指纹门控"]
    end

    subgraph Storage["持久化与记忆层"]
        DB[("SQLite WAL<br/>write_leases(session_id, repo_root)<br/>board_posts / session_triggers")]
        MEM["项目长期记忆 & 角色灵魂<br/>.hive/MEMORY.md (16KiB CAS)<br/>.hive/roles/<name>.md (SOUL)"]
        PEERS["远端节点配置<br/>~/.hive/peers.json (0600)"]
    end

    subgraph Runtimes["六大一等无头驱动 & 远端网关"]
        LOCAL["本地驱动<br/>agy / codex / claude / gemini / opencode / acp"]
        REMOTE["远端配对节点 (`hive serve`)<br/>Bearer Token + NDJSON 流式 /api/v1/turn/run"]
    end

    GPUI --> RPC
    TUI --> RPC
    MCP --> RPC
    EXT <--> RPC

    RPC --> GATE
    RPC --> DAG
    RPC --> DB
    RPC --> MEM
    RPC --> PEERS
    DAG --> SCHED
    TRIG --> DB
    TRIG --> SCHED
    SCHED --> MEM
    SCHED --> LOCAL
    SCHED --> REMOTE
```

---

## 2. 六大支柱详细设计与实现落点

### 支柱一：子仓粒度 `WriteLease` 与多仓 / 写作双态 `PATCH` 门控

- **SQLite 幂等 Schema 升级（`internal/store/sqlite.go`, `leases.go`, `sessions.go`, `members.go`, `board.go`）**：
  - `write_leases` 主键由 `PRIMARY KEY (session_id)` 幂等升级为复合主键 `PRIMARY KEY (session_id, repo_root)`；启动时通过 `PRAGMA table_info(write_leases)` 自动检测旧单列主键并在事务内无损重建迁移，同时完整保留 `idx_main_tree_exclusive`。
  - `members` 幂等新增 `primary_repo`、`remote_peer` 字段，并将 `driver` CHECK 放宽至 `('agy','codex','claude','gemini','opencode','acp')`。
  - `CreateSession` / `UpdateSessionSubRepos` 为主仓及每个 `SubRepos` 初始化独立写锁行；`ArchiveSession` 批量释放该 Session 全部子仓写锁。
  - `board.post` 校验与交锁按 `lock_repo`（留空回退作者 `primary_repo` 再回退 `sess.RepoRoot`）精准定位目标子仓锁，确保多仓成员并行提交不同仓库零锁冲突；新增 `lock.list` RPC 与 `lock.transfer(repo_root)`。
- **双态 `PATCH` 门控（`internal/gate/gitcheck.go`）**：
  - 新增 `ValidateMultiRepoPatchSubmission` 与 `ValidateWritingDeliverable`。
  - `team` Git 模式下支持单仓 `commit_sha` 与多仓 `commits: {repo: sha}` 逐仓 40 位 SHA 校验；
  - `writing` / `research` 模式下跳过强制 Git 提交门控，改为校验交付文档存在、非空、有效 UTF-8、无 `<<<<<<<` 冲突标记，并生成 `doc-sha256:<12hex>` 内容指纹作为 `commit_sha` 归档溯源。

### 支柱二：可执行轻量 Task DAG 与静默进展贴（Silent Status）

- **轻量 DAG 校验与推进引擎（`internal/store/plan_dag.go`, `internal/daemon/server.go`）**：
  - `PlanThread` 扩展 `deps`、`deliverable`、`commit_sha`、`post_seq`。
  - `ValidatePlanDAG` 拦截未知依赖 ID 并执行 DFS 环检测，`session.plan_update` 强制拒收任何有环 DAG（返回 `INVALID_DAG`）。
  - 更新计划或通过 `board.post(complete_thread_id=...)` 声明完成线程后，`persistPlanAndUnlockDownstream` 调用 `ComputeReadyThreads` 自动把全部前置已完成的下游 `pending` 线程推进为 `in_progress`，持久化、广播 `plan` 事件、发解锁通知帖并调用 `scheduler.EnqueueMembers` 自动唤醒下游 Owner。
- **静默进展贴（`PROGRESS` / `silent`）**：
  - `board_posts` 扩展 `type` CHECK 包含 `'PROGRESS'`，新增 `silent` 列；`type == "PROGRESS"` 默认 `silent = true`。
  - 静默帖正常落库、广播至 UI 看板与导出 `BOARD.md`，但在 `Scheduler.NotifyPost`、`CoordWaker.WakeIfNeeded`、`notifyExternalBridgeIfNeeded` 及默认 `board.wait(wake_all=false)` 中一律静默跳过，避免高频进度汇报打断或唤醒其他 Agent 浪费 Token。

### 支柱三：角色灵魂模板（`SOUL.md`）、有界乐观锁项目记忆（`MEMORY.md`）与团队预设

- **有界乐观锁项目记忆库（`internal/memory/memory.go`）**：
  - 持久化路径 `<repoRoot>/.hive/MEMORY.md`，首行嵌入 `<!-- hive-memory-version: N -->` 乐观锁版本标记。
  - 硬容量上限 `MaxMemoryBytes = 16 KiB`、`MaxPromptMemoryBytes = 6 KiB`、`MaxSoulBytes = 6 KiB`。
  - `WriteMemory` 提供强 CAS 乐观锁语义（`expectedVersion >= 0` 不匹配返回 `ErrMemoryVersionConflict`，仅 `-1` 强制覆盖），配合路径互斥锁与临时文件 `Sync + os.Rename` 原子落盘；`AppendMemoryEntry` 按 `## [YYYY-MM-DD] <title> (<sessionID>)` 追加并在超 16 KiB 时从最旧条目滚动淘汰，严格保证 UTF-8 完好不截断多字节字符。
- **内置团队预设与 SOUL 模板（`internal/memory/templates.go`）**：
  - 内置 3 套开箱预设：`fullstack-redblue`（`team`）、`writing-editorial`（`writing`：`writer` / `fact-checker` / `humanizer`）与 `research-synthesis`（`research`：`researcher-a` / `researcher-b` / `synthesizer`），支持叠加合并 `~/.hive/templates/*.toml` 自定义模板。
  - `session.create(template=...)` / `hive new --template <id>` 自动填充模式与初始角色，并在 `<repoRoot>/.hive/roles/<name>.md` 落盘缺失的 SOUL 文件（不覆盖用户已有定制）。
- **首轮注入与归档沉淀闭环（`internal/driver/prompt.go`, `internal/daemon/scheduler.go`, `server.go`, `memory_handlers.go`）**：
  - `Scheduler.runMemberTurn` 自动加载 `memory.LoadMemberSoul` 与 `memory.PromptExcerpt(doc.Content)`；`BuildTurnPrompt` 仅在成员首轮（`NativeSessionID == ""`）按单块 6 KiB 上限注入 `SOUL` 与 `MEMORY`，次轮自动去重。
  - `session.archive(memory_note=...)` / `hive archive --remember "..."` 自动沉淀本轮关键经验至 `.hive/MEMORY.md`，实现跨 Session 知识延续；开放 `memory.read`、`memory.write`、`template.list` RPC、MCP 工具 `hive_memory_read`/`hive_memory_write` 与 CLI `hive memory` / `hive templates`。

### 支柱四：结构化人类决策卡（Ask + Options）与 Git Diff 行级审查直派

- **后端决策卡协议（`internal/store/board.go`, `internal/daemon/server.go`）**：
  - `BoardPost` 新增 `ask`、`options`（`DecisionOption{id, label, description, recommended}`）、`answered_option`、`answered_by_seq`、`untrusted_source`。
  - `board.answer` RPC（`AnswerDecisionPost`）支持 1-based 序号、Option ID 或 Label 匹配，原子回写原帖已拍板状态并生成一条 `HUMAN_STEER` 帖唤醒原提问者与 `@coord`，严防重复拍板。
- **三端交互全面对齐**：
  - **Rust GPUI 原生桌面端（`desktop/hive-gpui/src/*`）**：看板顶部展示多仓写锁分布条；全局 `PLAN` 展示 DAG 前置依赖 `← t1, t2`、产出物与短 SHA；帖子支持静默/外部来源徽章及结构化决策卡（可点击 `1.`/`2.` 选项按钮并高亮推荐项，已拍板切换只读绿色状态条）；Unified 与 Side-by-Side Diff 视图均支持行号追踪、行旁 `+` 内联批注输入条、批注气泡与顶栏目标 Worker 切换 + 一键 `发送 N 条批注并交锁`（`REVIEW / CHANGES_REQUESTED`）。
  - **Go 终端 TUI（`internal/tui/*`）**：留言板与展开详情渲染静默/外部来源/多仓锁/多仓 commits 与结构化决策卡；右栏 Board 焦点选中未决决策卡时支持数字键 `1..9` 一键调用 `board.answer` 拍板，非决策卡态 100% 保留原有 `1/2/3/4` 切页行为；左栏与 `PLAN` 展示 DAG 依赖与多仓写锁并严格遵循 CJK 宽字符安全截断。
  - **CLI 快捷命令（`cmd/hive/decide_review_cmds.go`）**：新增 `hive decide <seq> <choice> [--comment]` 与 `hive review-diff --to <worker> --comment "path:line:意见" [--lock-to <worker>]`。

### 支柱五：内核轻量触发器、外部双向拍板桥与防注入硬围栏

- **零 Token 轻量触发器引擎（`internal/trigger/`, `internal/store/triggers.go`, `internal/daemon/trigger_bridge_handlers.go`）**：
  - `cron.go` 实现零依赖纯 Go 5 段 Cron 与 `@every`/`@hourly`/`@daily`/`@weekly`/`@monthly`/`@yearly` 解析。
  - `engine.go` 随 `Server.Start` 启动、随 `Server.Stop` 优雅停止，后台低频扫描 `session_triggers`：
    - `condition` 类型跨平台（`sh -c` / `cmd /C`）带超时在仓库根目录探测，退出码 `0` 置 `fired` 发帖唤醒目标成员，失败超期置 `expired` 发 `SYSTEM_ALERT` 防止永久挂死；
    - `cron` 类型到点发帖唤醒并递增 `run_count`，达 `max_runs` 自动 `fired` 停止。
  - 全面接入 `trigger.add` / `trigger.list` / `trigger.cancel` RPC、CLI `hive trigger wait/cron/ls/cancel` 与 MCP `hive_wait_external` / `hive_trigger_cron` / `hive_trigger_list` / `hive_trigger_cancel`（均受 `LockedSessionID` 严格隔离保护）。
- **飞书 / Telegram / Webhook 双向拍板桥（`internal/config/config.go`, `internal/bridge/`）**：
  - `[notify]` 配置支持飞书 Custom Bot（含 `FeishuSecret` HMAC-SHA256 签名交互卡片）、Telegram Bot API 与 Generic Webhook；`board.post` 与 `postSystemAlert` 自动按事件类型（`decision_card` / `human_gate` / `circuit_breaker` / `milestone`）异步出站通知，跳过静默帖。
  - `InboundHandler` 强制常量时间校验 `Authorization: Bearer` / `X-Hive-Token`（缺/错 Token 一律 `401`），支持 JSON `action="decide"`、`/decide <sid> #<seq> <choice> [comment]` 文本指令远程拍板，以及 `action="event"` 强制写入 `UntrustedSource` 并唤醒成员。
- **防提示词注入硬围栏（`internal/driver/prompt.go`）**：
  - `FenceUntrustedContent` 对所有 `UntrustedSource != ""` 的外部帖子强制转义正文内伪造闭合/开启标签（含大小写/空白/零宽字符变体与 `>>>`/`<<<`），外层包裹不可执行安全警示及 `<<<UNTRUSTED_EXTERNAL_DATA` ... `UNTRUSTED_EXTERNAL_DATA>>>` 硬围栏，即使触发单帖 8 KiB 或总 Prompt 48 KiB 截断仍确保外层闭合标记完整不破损。

### 支柱六：远端 `hived` 配对网关与六大一等无头驱动

- **六大一等无头驱动（`internal/driver/`）**：
  - 新增 `GeminiDriver`（`gemini.go`，`-p "" --output-format stream-json`，`stdin` 传 Prompt 防 `ARG_MAX`）、`OpenCodeDriver`（`opencode.go`，`run --format json`）与标准 `ACPDriver`（`acp.go`，Agent Client Protocol JSON-RPC 2.0 NDJSON over stdio：`initialize -> session/new|session/load -> session/prompt` + 实时消费 `session/update`）。
  - `discovery.go` 提供 `NewDefaultDrivers()` 与 `HIVE_GEMINI_BIN`/`HIVE_OPENCODE_BIN`/`HIVE_ACP_BIN` 环境变量覆盖；`Scheduler` 默认注册全部 6 种驱动，进程组生命周期统一经 `internal/sysproc` 跨平台托管。
- **远端 `hived` 节点配对网关（`internal/remote/`, `internal/daemon/peer_handlers.go`, `cmd/hive/peer_serve_cmds.go`）**：
  - `peers.json` 以 `0600` 权限持久化远端节点配置；`Gateway` 实现常量时间 Bearer / `X-Hive-Token` 鉴权，提供 `GET /api/v1/ping`、`POST /api/v1/rpc`（透明转发主控留言板 RPC）与 `POST /api/v1/turn/run`（NDJSON + `http.Flusher` 实时流式推送事件、原生会话 ID 与结果，HTTP `ctx` 取消即整树终止远端进程）。
  - `RemotePeerDriver` 实现 `driver.Driver` 接口；`Scheduler.runMemberTurn` 检测到 `member.RemotePeer != ""` 时自动经 `Server.ResolveRemoteDriver` 透明派发到远端节点执行；CLI 开放 `hive serve` 与 `hive peer add/ls/ping/rm`。

---

## 3. 波次落实与分支合流记录

| 波次 | 角色 / 模块 | 覆盖文件边界 | 关键产物 |
|---|---|---|---|
| 波次 1 | `core-dag-locks` | `internal/store/*`, `internal/gate/*`, `internal/daemon/*`, `internal/mcpserver/*`, `cmd/hive/*` | 统一幂等 SQLite Schema、子仓写锁、写作/多仓门控、Task DAG、静默帖、决策卡与 `session_triggers` CRUD |
| 波次 1 | `ui-decisions-diff` | `desktop/hive-gpui/src/*` | Rust GPUI 决策卡交互、多仓锁条、DAG 视图、Unified/Side-by-Side Diff 行级批注一键发 REVIEW 并交锁 |
| 波次 2 | `tui-decisions` | `internal/tui/*` | Go TUI 决策卡渲染、`1..9` 快捷拍板、静默/外部来源标识、多仓锁与 DAG 依赖宽字符安全渲染 |
| 波次 2 | `memory-templates` | `internal/memory/*`, `internal/driver/prompt.go`, `internal/daemon/memory_handlers.go`, `cmd/hive/memory_cmds.go` | 有界 CAS `MEMORY.md`、内置 3 预设与 `SOUL.md`、首轮注入与次轮去重、防注入硬围栏 |
| 波次 2 | `triggers-bridge` | `internal/config/*`, `internal/trigger/*`, `internal/bridge/*`, `internal/daemon/trigger_bridge_handlers.go`, `cmd/hive/trigger_cmds.go`, `decide_review_cmds.go` | 轻量 Cron/Condition 引擎、飞书/Telegram/Webhook 双向拍板桥、`hive trigger`/`decide`/`review-diff` |
| 波次 2 | `remote-drivers` | `internal/driver/{gemini,opencode,acp,discovery}.go`, `internal/remote/*`, `internal/daemon/peer_handlers.go`, `cmd/hive/peer_serve_cmds.go` | `gemini`/`opencode`/`acp` 三大驱动、远端配对 HTTP 网关、`RemotePeerDriver`、`hive serve`/`peer` |
| 波次 3 | `integrator` | `internal/daemon/{protocol,server,scheduler}.go`, `internal/mcpserver/server.go`, `cmd/hive/{main,session_cmds,worker_cmds}.go`, `internal/store/triggers.go`, `internal/trigger/engine.go`, `docs/10-*.md` | 全分支本地合流、Daemon/Scheduler/MCP(14 Tools)/CLI 总装接线、触发器取消竞态修复、T-17 & T-18 集成测试与设计归档（`51d21fa`） |
| 波次 4 | `verifier-backend` + `verifier-ui` + `integrator` | 独立红队只读审计、`/tmp/` 真实 `bin/hive` 黑盒实测、GPUI 4 项契约/边界缺陷与提交纯净度修复（`a701483`） | 28/28 验收项全绿（后端与黑盒 25/25 PASS，双端 UI 与跨端契约 3/3 PASS，红队 5 项发现全部闭环） |

---

## 4. 全量 28 项测试验收矩阵（28/28 PASS）

> 说明：以下 28 项矩阵覆盖 L1（内核单元测试）、L2（跨包 MCP/记忆/调度集成）、L3（真实 `bin/hive` 黑盒全链路 + Go TUI + Rust GPUI 桌面端）与 L4（全仓 `-race` 回归与 6 平台零 CGO 交叉编译），全部由独立红队验收官 `verifier-backend`（T-01~T-23, T-27, T-28）与 `verifier-ui`（T-24~T-26 + 跨端契约审计）真实执行通过。

| 编号 | 层级 | 所属支柱 | 测试目标与核心断言 | 对应包 / 命令或用例入口 | 实测结果与证据 |
|---|---|---|---|---|---|
| `T-01` | L1 | 支柱一 | `write_leases` 旧单列主键幂等迁移至 `(session_id, repo_root)` 保留历史记录与 `idx_main_tree_exclusive`，多仓写锁 CRUD 准确 | `internal/store/multi_repo_lease_dag_test.go` | **PASS** — `TestLegacySchemaMigrationIdempotent` (0.28s)、`TestMultiRepoWriteLeasesParallelAndIsolation` (0.12s) |
| `T-02` | L1 | 支柱一 | 多仓角色按 `PrimaryRepo` 并行提交 `PATCH` 零写锁冲突；多仓 `commits` 逐仓校验 40 位 SHA；归档批量释放全部子仓锁 | `internal/store/multi_repo_lease_dag_test.go`, `internal/gate/writing_and_multirepo_test.go` | **PASS** — `TestMultiRepoWriteLeasesParallelAndIsolation` (0.12s)、`TestMultiRepoGitPatchSubmissionGates` (1.19s) |
| `T-03` | L1 | 支柱一 | `writing` / `research` 双态 `PATCH` 门控：校验文档存在、非空、UTF-8、无 `<<<<<<<` 标记、生成 `doc-sha256:<12hex>`，显式缺失/空文件拒绝 | `internal/gate/writing_and_multirepo_test.go` | **PASS** — `TestWritingAndResearchDeliverableGates` (0.00s) |
| `T-04` | L1 | 支柱二 | `ValidatePlanDAG` 拦截未知依赖 ID 与 DFS 环依赖（`INVALID_DAG`）；`ComputeReadyThreads` 精准输出就绪集合 | `internal/store/multi_repo_lease_dag_test.go` | **PASS** — `TestPlanDAGValidationAndComputeReady` (0.00s) |
| `T-05` | L1 | 支柱二 | `board.post(complete_thread_id)` 与 `session.plan_update` 自动解锁下游 `pending -> in_progress`、广播 `plan` 事件并唤醒下游 Owner | `internal/daemon/dag_locks_decisions_test.go` | **PASS** — `TestPlanDAGCycleRejectAndAutoUnlockWake` (0.50s) |
| `T-06` | L1 | 支柱二 | 静默进展贴（`PROGRESS` 默认 `silent=true`）正常落库与广播，跳过 `Scheduler.NotifyPost`、`CoordWaker` 与默认 `board.wait` | `internal/daemon/dag_locks_decisions_test.go` | **PASS** — `TestSilentProgressPostDoesNotWakeAnyConsumer` (1.26s) |
| `T-07` | L1 | 支柱三 | 3 套内置模板 + `~/.hive/templates/*.toml` 合并；`LoadMemberSoul` 优先级与 6 KiB 截断；首轮注入 SOUL/MEMORY 与次轮去重 | `internal/memory/memory_test.go`, `internal/driver/prompt_memory_fence_test.go` | **PASS** — `TestBuiltinAndCustomTemplatesAndRoleSoulLoading` (0.02s)、`TestBuildTurnPromptSoulAndMemoryFirstTurnOnlyAndBounded` (0.00s) |
| `T-08` | L1 | 支柱三 | `MEMORY.md` 12 并发 CAS 仅 1 胜出其余报 `ErrMemoryVersionConflict`；超 16 KiB 从最旧 `## [` 滚动淘汰且 UTF-8 零乱码、原子落盘 | `internal/memory/memory_test.go` | **PASS** — `TestMemoryReadMissingAndStrictOptimisticLocking` (0.03s)、`TestMemoryConcurrentOptimisticLockConflict` (0.02s)、`TestMemoryAppendRollingEvictionKeepsNewestAndValidUTF8` (0.23s) |
| `T-09` | L1 | 支柱四 | 决策卡 `board.answer` 支持序号/ID/Label 匹配，原子回写 `answered_option`/`answered_by_seq`、防重复拍板并发布 `HUMAN_STEER` 唤醒 | `internal/store/multi_repo_lease_dag_test.go`, `internal/daemon/dag_locks_decisions_test.go` | **PASS** — `TestDecisionCardAnswerAtomic` (0.09s)、`TestDecisionCardAnswerRPCAndMultiRepoWritingEndToEnd` (0.65s) |
| `T-10` | L1 | 支柱五 | `FenceUntrustedContent` 转义多形态伪造围栏标签与 `>>>`/`<<<`，正文截断及 48 KiB 终极截断下外层围栏依然完整闭合 | `internal/driver/prompt_memory_fence_test.go` | **PASS** — `TestFenceUntrustedContentEscapesSpoofedDelimiters` (0.00s)、`TestBuildTurnPromptFencesUntrustedPostEvenUnderTruncation` (0.03s) |
| `T-11` | L1 | 支柱五 | 纯 Go Cron 解析器（5 段 + `@every/@hourly/@daily`）精度校验与 `max_runs` 达上限自动 `fired` 停止 | `internal/trigger/trigger_test.go` | **PASS** — `TestNextCronTimeExpressionsAndPrecision` (13 subtests, 0.00s)、`TestCronTriggerMaxRunsAutoStop` (0.11s) |
| `T-12` | L1 | 支柱五 | Condition 探测失败低频轮询 -> 条件满足退出码 0 置 `fired` 唤醒；持续失败超时置 `expired` 并发 `SYSTEM_ALERT` 告警 | `internal/trigger/trigger_test.go`, `internal/daemon/trigger_bridge_handlers_test.go` | **PASS** — `TestConditionTriggerWaitFireAndTimeoutExpire` (0.45s)、`TestEngineBackgroundStartStopWithFastTick` (0.18s)、`TestDaemonTriggerHandlersAndEngineWakeAndExpire` (0.35s) |
| `T-13` | L1 | 支柱五 | 飞书（HMAC 签名卡片）/ Telegram / Generic Webhook 出站推送 + 入站无/错 Token 返回 `401`、正确 Token 远程 `/decide` 拍板与 `UntrustedSource` 入库 | `internal/bridge/bridge_test.go`, `internal/config/config_test.go`, `internal/daemon/trigger_bridge_handlers_test.go` | **PASS** — `TestNotifierFeishuTelegramAndGenericWebhook` (0.01s)、`TestNotifierRespectsEventFilter` (0.00s)、`TestInboundWebhookAuthDecideAndUntrustedEvent` (0.01s)、`TestNotifyConfigDefaultsLayeredMergeAndValidation` (0.01s)、`TestDaemonBridgeInboundDecisionAndUntrustedEventAndOutboundNotify` (0.31s) |
| `T-14` | L1 | 支柱六 | `GeminiDriver` & `OpenCodeDriver` 参数生成、> 64 KiB 大 Prompt `stdin` 传参防 `ARG_MAX`、流式 JSON 解析与 429 配额识别 | `internal/driver/extra_drivers_test.go` | **PASS** — `TestDiscoverySupportsGeminiOpenCodeACPAndEnvOverrides` (0.00s)、`TestT14_GeminiAndOpenCodeDrivers` (4 subtests, 0.79s) |
| `T-15` | L1 | 支柱六 | `ACPDriver` 完整 `initialize -> session/new -> session/prompt` 状态机、`session/update` 实时事件、次轮 `session/load` 续接与 ctx 取消整树终止 | `internal/driver/extra_drivers_test.go` | **PASS** — `TestT15_ACPDriverProtocolStateMachineAndCancellation` (4 subtests, 0.80s) |
| `T-16` | L1 | 支柱六 | 远端网关 `peers.json` `0600` CRUD、常量时间 `401` 鉴权、`/api/v1/ping`、`/api/v1/rpc`、`/api/v1/turn/run` NDJSON 实时流式透传与 ctx 取消中断 | `internal/remote/remote_test.go`, `internal/daemon/peer_handlers_test.go` | **PASS** — `TestPeersStoreCRUDNormalizationAndPermissions` (0.01s)、`TestT16_GatewayAuthPingRPCStreamingAndCancel` (6 subtests, 0.72s)、`TestDaemonPeerHandlersAndRemoteGatewayBridge` (0.03s) |
| `T-17` | L2 | 全栈 MCP | MCP 14 个工具全量注册与调用（含 `hive_memory_*` / `hive_wait_external` / `hive_trigger_*`），验证 `LockedSessionID` 跨会话越权全拦截 `PERMISSION_DENIED` | `internal/mcpserver/server_test.go` | **PASS** — `TestMCPToolsAndFourLayerAntiCrossTalk` (0.42s)、`TestMCPExtendedToolsDAGSilentDecisionAndMultiRepo` (0.77s)、`TestMCPMemoryAndTriggerToolsWithCrossSessionGuardrail` (0.97s) |
| `T-18` | L2 | 支柱三/六 | 跨 Session 长期记忆闭环（Session A 模板建会话 + 归档 `MemoryNote` -> Session B Fake Driver 首轮 stdin 自动注入 MEMORY & SOUL、次轮去重）及远端调度联调 | `internal/daemon/memory_archive_loop_test.go`, `memory_handlers_test.go` | **PASS** — `TestSessionArchiveMemoryCarryoverAndSoulFirstTurnOnly` (0.55s)、`TestSchedulerDispatchesRemotePeerMemberEndToEnd` (0.32s)、`TestSessionCreateInvalidTemplateReturnsError` (0.06s)、`TestMemoryAndTemplateDaemonHandlers` (0.36s) |
| `T-19` | L3 | 支柱一黑盒 | 真实 `bin/hive` 多仓双子仓（`backend-repo` + `ios-repo`）并存：`@py`/`@ios` 双进程并发发 `PATCH` 零冲突、双锁独立流转；越权改锁/忘交锁报 `LOCK_VIOLATION`、脏树报 `PATCH_GATE_FAILED` | `/tmp/hive-e2e-*` 隔离黑盒实测 | **PASS** — 并发双子仓 `PATCH` (`8fc6331d` / `ac67b750`) 写锁独立流转至 `py-rev`/`ios-rev`，3 类负向门控全部准确拦截 |
| `T-20` | L3 | 支柱一/三黑盒 | 非 Git 目录执行 `bin/hive new --template writing-editorial` 自动落盘 `.hive/roles/*.md` 与 `mode=writing`；`draft.md` 免 Git 生成 `doc-sha256:...`；缺/空/冲突标记拒发 | `/tmp/hive-e2e-*` 隔离黑盒实测 | **PASS** — 生成 `doc-sha256:87e2319009a5` 并流转写锁至 `@fact-checker`；缺失/空文件/`<<<<<<< HEAD` 全部报 `PATCH_GATE_FAILED` |
| `T-21` | L3 | 支柱二/三/四黑盒 | 真实 `bin/hive` 验证：有环 DAG 拒收（`INVALID_DAG`）、`PROGRESS`/`--silent` 静默不唤醒、`--complete-thread` 解锁下游、`hive decide` 拍板回写及防重、`hive archive --remember` 落盘 `MEMORY.md` 递增版本 | `/tmp/hive-e2e-*` 隔离黑盒实测 | **PASS** — 全链路实测通过：`t1=done -> t2=in_progress`、决策卡 #5 -> `HUMAN_STEER` #6、`.hive/MEMORY.md` `v1 -> v2` |
| `T-22` | L3 | 支柱五黑盒 | `bin/hive trigger wait` 探测 `ready.flag`（未建前保持 `active`，`touch` 后自动 `fired` 发帖唤醒）；真实 `curl` 实测入站桥无/错 Token `401`、Bearer `/decide` `200` 拍板、`X-Hive-Token` 恶意注入 `event` `200` 且标注 `untrusted_source` | `/tmp/hive-e2e-*` 隔离黑盒 + `curl` 实测 | **PASS** — 触发器自动置 `fired` 发帖 `#1`；入站桥 `401/401/200/200` 与 `untrusted_source="feishu:external_bot"` 全绿 |
| `T-23` | L3 | 支柱六黑盒 | 主控 `hived` + 远端 `bin/hive serve` + 可执行 Mock ACP Agent 脚本：`hive peer add/ping` 0ms 连通 6 驱动，`--driver acp --peer remote-node` 跨进程流式 Turn 1 (`session/new`) + Turn 2 (`session/load`) | `/tmp/hive-e2e-*` 双节点跨进程实测 | **PASS** — `peers.json` `0600`；Turn 1 收到 6 条实时 `turn.events` (`in=321 out=123`) 并绑定 `NativeSessionID="acp-remote-sess-999"`；Turn 2 `session/load` 续接成功 |
| `T-24` | L3 | 支柱四 TUI | Go TUI 决策卡（待拍板/已拍板/静默/外部来源）渲染、`1..9` 快捷键直接触发 `board.answer`、非决策卡态切页兼容、DAG 与多仓锁 CJK 宽字符零越界 | `go test -race -count=1 -v ./internal/tui/...` | **PASS** — 32/32 PASS（3.476s，0 竞态），含 `decision_card_test.go` 全部 4 项用例 |
| `T-25` | L3 | 支柱四 GPUI | Rust GPUI 模型双向兼容、多仓锁条、DAG 依赖视图、决策卡交互状态机、Unified & Side-by-Side Diff 行级批注、跨端 JSON 契约对账与红队修复复测 | `SDKROOT=... cargo test --release --manifest-path desktop/hive-gpui/Cargo.toml` | **PASS** — 88/88 PASS（0.95s，0 警告），含 `lock_repo` 契约、目标角色写锁降级、空标题兜底、`in_hunk` 与 `\ No newline` 配对全部单测 |
| `T-26` | L3 | 桌面端构建 | Rust GPUI 原生桌面端完整 Release 编译与二进制产物核验（0 编译错误、0 警告） | `SDKROOT=... cargo build --release --manifest-path desktop/hive-gpui/Cargo.toml` | **PASS** — 0 错误 0 警告，成功产出 `desktop/hive-gpui/target/release/hive-desktop` (17M) |
| `T-27` | L4 | 全局质量 | 全仓库 Go 静态检查与竞态回归：`go vet ./...` 与 `go test -race -count=1 -v ./...`（18 个包含历史单仓红蓝循环、工作树、L0 熔断看门狗与共驾唤醒） | `go vet ./... && go test -race -count=1 -v ./...` | **PASS** — `go vet` 0 警告；18/18 Go 包全绿（23s，0 数据竞态，0 历史回归） |
| `T-28` | L4 | 交付构建 | 6 平台零 CGO 交叉编译（`darwin/linux/windows` × `arm64/amd64`）与本地 `bin/hive` 二进制构建 | `CGO_ENABLED=0 go build -o bin/hive ./cmd/hive && make build-all` | **PASS** — `bin/hive` (19M) + 6 平台产物全部生成非空（13M~14M） |

---

## 5. 独立红队审计与缺陷闭环记录

在波次 4 独立红队验收中，共捕获并 100% 闭环以下缺陷（全部经复测确认归零）：

1. **触发器并发取消 TOCTOU 竞态（总装 L2 `-race` 捕获，`51d21fa` 修复）**：`store.UpdateTriggerState` 增加 `WHERE id = ? AND status = 'active'` 原子守卫，`trigger.Engine` 在并发取消竞态下跳过 `OnFired`/`OnExpired` 回调，防止在途探测将已 `cancelled` 触发器覆盖回 `active`。
2. **GPUI Diff 行级批注默认目标与多仓 `lock_repo` 缺陷（#30 P0，`a701483` 修复）**：`resolve_diff_review_target` 默认避开不可持锁角色（`coordinator`/`monitor`）；`resolve_diff_review_lock_params` 对 `worker`/`verifier` 透传 `lock_to=target` + `lock_repo=primary_repo`，对不可持锁角色自动降级 `lock_to="keep"` 并同步调整按钮与 Toast 文案。
3. **GPUI 看板发帖器非法类型与空标题拒收（#30 P0，`a701483` 修复）**：发帖类型按钮修正为后端合法集合 `["HUMAN_STEER", "PROGRESS", "QUESTION", "DECISION", "REVIEW"]`；`resolve_board_post_title` 为留空的可选标题自动生成正文首行截断（48 字符）或 `[post_type]` 兜底。
4. **GPUI 全路径切会话残留 `diff_comments`（#30 P1，`a701483` 修复）**：抽取 `clear_session_scoped_review_state` 统一接入全部 6 处会话切换/清空入口，杜绝跨会话串帖。
5. **GPUI Diff 解析 `\ No newline at end of file` / 扩展头与非 hunk 假行号（#30 P1，`a701483` 修复）**：`parse_diff_lines` 将 `\ ` 及全部 Git 扩展头归为 `Meta`；Unified 与 Side-by-Side 均引入 `in_hunk` 边界守卫，Side-by-Side 跨 `\ No newline` 保持 Del/Add 配对不断裂。
6. **并发主工作树提交纯净度修正（#35 阻断，`a701483` 修正）**：剔除误暂存的外部未完成 `daemon_client.rs` hunk，保留外部工作树原样，在独立 `git archive a701483` 快照下复测 `cargo build --release` 0 警告且 `cargo test --release` 88/88 PASS。

---

## 6. `Hive.app` 桌面端与 `hive` 终端 TUI 六大功能可视化操作指南

> 本节汇总六大架构升级能力在 **`Hive.app`（Rust GPUI 桌面端）** 与 **`hive`（Go 终端 TUI）** 中的完整可视化配置、触发与查看入口，覆盖全流程零命令行门槛操作。

### 总览速查表

| 架构支柱 | `Hive.app` 桌面端入口 | `hive` 终端 TUI 入口 | 底层 RPC / 存储 |
|---|---|---|---|
| **1. 子仓写锁与写作/多仓门控** | `+ 新建会话 (⌘N)` 选模式（`solo`/`team`/`writing`/`research`）；`+ 添加角色` 选「主责子仓库」；左栏成员显示 `[仓:<name>]`；右栏看板顶部展示多仓锁条，`PLAN` 卡片按子仓芯片调拨写锁 | 新建 Session 弹窗 `←/→` 切模板/模式；添加成员弹窗选「主责子仓」；左栏与 `PLAN` 展示多仓写锁与多仓 commits | `session.create` / `worker.add(primary_repo)` / `lock.list` / `lock.transfer(repo_root)` |
| **2. Task DAG 与静默进展** | 右栏「看板 & PLAN」展开 `PLAN`：查看 `← t1,t2` 依赖、点击未完成线程右侧 **`✓`** 一键完成并解锁下游、展开 **`+ 添加 DAG 线程`** 表单；发帖选 `PROGRESS` 静默上报 | 右栏 Board / `PLAN` 展示 DAG 依赖标记 `← t1,t2` 与 `[静默]` 徽章 | `session.plan_update` / `board.post(complete_thread_id, silent)` |
| **3. 团队预设、长期记忆与角色 SOUL** | `+ 新建会话 (⌘N)` 选择团队预设模板并预览阵容；右栏看板顶栏点 **`记忆`** 抽屉（查看版本/体积、单行 `+ 记入记忆`、打开 `.hive/MEMORY.md` 与各角色 `SOUL` 芯片至编辑器 `⌘S` 保存）；Session 右键菜单或 `⌘K` 选「归档当前会话并沉淀记忆…」 | 新建 Session 弹窗 `←/→` 切换 5 套模板/模式；`Ctrl+K` 或 `/memory` 查看 `.hive/MEMORY.md`；Session 菜单 / `Ctrl+K` / `/archive-memory` 归档并沉淀记忆 | `template.list` / `memory.read` / `memory.write` / `soul.list` / `soul.read` / `soul.write` / `session.archive(memory_note)` |
| **4. 决策卡与 Diff 行级直审** | 右栏看板发帖选 `QUESTION`/`DECISION` 自动展开 `Ask + Options`（末尾加 `*` 标推荐）；卡片上直接点选项按钮拍板；中列 Git Diff（Unified / Side-by-Side）行旁点 `+` 批注，顶栏一键「发送 N 条批注并交锁」 | 右栏 Board 选中未决决策卡直接按数字键 **`1..9`** 拍板；展开详情完整展示选项与已拍板状态 | `board.post(ask, options)` / `board.answer` / `hive review-diff` |
| **5. 轻量触发器与双向拍板桥** | 右栏看板顶栏点 **`触发器 (N)`** 抽屉（支持条件等待/定时 Cron 新建、快捷芯片填充与取消）；`⌘,` 设置 → **「通知与拍板桥」**（或 `⌘K` 搜「通知与拍板桥」）配置飞书/Telegram/Webhook/入站监听并热生效、一键发送测试通知 | `Ctrl+K` 或 `/triggers` 打开可滚动触发器列表弹窗 | `trigger.list` / `trigger.add` / `trigger.cancel` / `notify.get_config` / `notify.save_config` / `notify.test` |
| **6. 远端节点与六大一等驱动** | `⌘,` 设置 → **「智能体与编排」** 探测全部 6 大驱动（`agy`/`codex`/`claude`/`gemini`/`opencode`/`acp`）；`⌘,` 设置 → **「远端节点」**（或 `⌘K` 搜「远端节点」 / `+ 添加角色` 弹窗点 **`⚙ 管理远端节点`**）添加节点、Ping 测速、移除与复制 `hive serve` 启动命令；`+ 添加角色` 选执行节点，左栏展示 `[远端:<peer>]` | 新建 Session 与添加成员弹窗支持全部 6 大驱动；添加成员弹窗可选已配对「执行节点 (`RemotePeer`)」；`Ctrl+K` 或 `/peers` 查看远端节点列表 | `peer.list` / `peer.add` / `peer.ping` / `peer.remove` / `worker.add(remote_peer)` |

### 分场景操作指引

1. **创建团队 / 写作 / 调研会话并加载预设阵容**
   - **`Hive.app`**：按 `⌘N` 或点击左栏 `+ 新建会话` → 选择模式卡片（`标准原生 (solo)` / `研发团队 (team)` / `写作编审 (writing)` / `并行调研 (research)`）→ 非 `solo` 时点选「团队预设模板」（如 `fullstack-redblue`、`writing-editorial`、`research-synthesis`）预览初始角色阵容并创建。
   - **`hive` TUI**：打开新建 Session 弹窗 → 移至「团队模板」行按 `←/→` 切换 5 套预设（驱动行支持 6 大一等驱动），`Enter` 创建。
2. **多仓分工、DAG 推进与 Diff 行级直审**
   - **子仓与远端分配**：在 `+ 添加角色` 弹窗中为角色指定「主责子仓库」与「执行节点」（本机或远端节点），左栏成员行实时显示 `[仓:<name>]` 与 `[远端:<peer>]`。
   - **按仓调拨写锁 & DAG 管理**：打开右栏「看板 & PLAN」（`⇧⌘4`）→ 展开 `PLAN` 卡片 → 多仓会话先选目标子仓芯片再点成员调拨写锁；点击未完成线程右侧 **`✓`** 即可自动完成并触发下游 DAG 解锁；点击 **`+ 添加 DAG 线程`** 可在线追加依赖线程。
   - **行级 Diff 审查**：中列打开变更文件 Diff（支持 Unified / Side-by-Side）→ 悬停代码行点击 `+` 录入批注 → 顶部选择目标成员后一键发送 `REVIEW` 批注并交锁。
3. **跨会话记忆（`MEMORY.md`）与角色灵魂（`SOUL`）可视化维护**
   - **查看与编辑**：在 `Hive.app` 右栏看板顶栏点击 **`记忆`** 胶囊（或 `⌘K` 搜索「项目记忆」）→ 查看当前版本 `vN` 与体积（上限 `16 KiB`），可直接输入单行经验点 **`+ 记入记忆`**，或点击打开 `.hive/MEMORY.md` 及任意成员 `SOUL` 芯片（`.hive/roles/<name>.md`）到中列编辑器 `⌘S` 保存。
   - **归档沉淀**：在左栏/顶栏 Session 右键菜单、`⌘K`（`Hive.app`）或 `Ctrl+K` / `/archive-memory`（TUI）选择「归档当前会话并沉淀记忆…」，留空将自动汇总本轮里程碑，也可手写踩坑结论自动写入 `.hive/MEMORY.md`。
4. **人类决策卡发起与远程双向拍板**
   - **发起与拍板**：在 `Hive.app` 看板底部发帖栏切至 `QUESTION` 或 `DECISION` → 填写 `Ask` 与候选选项（逗号或 `|` 分隔，末尾 `*` 标记推荐项）发布；在 `Hive.app` 直接点击卡片选项按钮，或在 TUI 看板选中决策卡按数字键 `1..9` 即可拍板。
   - **配置飞书 / Telegram / Webhook 通知与入站远程拍板**：打开 `⌘,` 设置 → **「通知与拍板桥」**（或 `⌘K` 搜「通知与拍板桥」）→ 填入渠道凭据、入站监听地址（如 `127.0.0.1:9480`）与鉴权 Token（可点击「随机生成 Token」）、勾选推送事件 → 点击 **「保存并热生效」**（`hived` 立即原子落盘并热重载监听端口，绿色状态灯亮起）→ 点击 **「发送测试通知」** 现场验通。
5. **零 Token 自动触发器（条件等待 & 定时 Cron）**
   - 在 `Hive.app` 右栏看板顶栏点击 **`触发器 (N)`**（或 `⌘K` 搜「触发器」）→ 切换「条件等待」或「定时 Cron」，点选快捷表达式芯片（`@every 5m` / `@hourly` / `test -f ready.flag`）并选定唤醒目标成员与提示词即可创建；活跃项可随时点「取消」。
   - 在 TUI 按 `Ctrl+K` 选择「查看当前会话自动触发器 (Triggers)」或输入 `/triggers` 查看实时运行状态与次数。
6. **配对远端 `hive serve` 节点并派发六大驱动**
   - 远端宿主机运行 `hive serve --listen 0.0.0.0:9477 --token <密钥>`（可在设置页底部一键复制启动命令）。
   - 在 `Hive.app` 打开 `⌘,` 设置 → **「远端节点」**（或 `+ 添加角色` 弹窗点击 **`⚙ 管理远端节点`** / `⌘K` 搜「远端节点」）→ 填写节点别名、网关 URL、Bearer Token 与默认工作目录并添加 → 点击 **「Ping 测速」** 实时验证延迟与可用驱动（含 `agy`/`codex`/`claude`/`gemini`/`opencode`/`acp`）→ 添加角色时直接选中该远端节点即可透明远程执行。
