# Hive 六大架构升级设计与全量测试验收计划

> **文档状态**：波次 1 ~ 波次 3 已在主工作树 `main` 完成总装接线；28 项测试计划矩阵由独立 Verifier 逐项实测验收。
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
| 波次 3 | `integrator` | `internal/daemon/{protocol,server,scheduler}.go`, `internal/mcpserver/server.go`, `cmd/hive/{main,session_cmds,worker_cmds}.go`, `docs/10-*.md` | 全分支本地合流、Daemon/Scheduler/MCP(14 Tools)/CLI 总装接线、T-17 & T-18 集成测试与设计归档 |

---

## 4. 全量 28 项测试计划矩阵

> 说明：以下 28 项测试矩阵按 L1（单元测试与内核模块）、L2（跨包集成、竞态与交叉编译）、L3（TUI / Rust GPUI 桌面端与终审）分级编排，覆盖全部六大架构支柱与回归边界。

| 编号 | 层级 | 所属支柱 | 测试目标与核心断言 | 对应包 / 命令或用例入口 | 实测结果 |
|---|---|---|---|---|---|
| `T-01` | L1 | 支柱一 | `write_leases` 旧单列主键自动迁移至 `(session_id, repo_root)` 保留历史记录与 `idx_main_tree_exclusive`，多仓写锁 CRUD 准确 | `internal/store/multi_repo_lease_dag_test.go` | 待 Verifier 实测 |
| `T-02` | L1 | 支柱一 | 多仓角色按 `PrimaryRepo` 并行提交 `PATCH` 零写锁冲突；多仓 `commits` 逐仓校验 40 位 SHA；归档批量释放全部子仓锁 | `internal/store/multi_repo_lease_dag_test.go`, `internal/gate/writing_and_multirepo_test.go` | 待 Verifier 实测 |
| `T-03` | L1 | 支柱一 | `writing` / `research` 双态 `PATCH` 门控：校验文档存在、非空、UTF-8、无 `<<<<<<<` 标记、生成 `doc-sha256:<12hex>`，显式缺失/空文件拒绝 | `internal/gate/writing_and_multirepo_test.go` | 待 Verifier 实测 |
| `T-04` | L1 | 支柱二 | `ValidatePlanDAG` 拦截未知依赖 ID 与 DFS 环依赖（`INVALID_DAG`）；`ComputeReadyThreads` 精准输出就绪集合 | `internal/store/multi_repo_lease_dag_test.go` | 待 Verifier 实测 |
| `T-05` | L1 | 支柱二 | `board.post(complete_thread_id)` 与 `session.plan_update` 自动解锁下游 `pending -> in_progress`、广播 `plan` 事件并唤醒下游 Owner | `internal/daemon/dag_locks_decisions_test.go` | 待 Verifier 实测 |
| `T-06` | L1 | 支柱二 | 静默进展贴（`PROGRESS` 默认 `silent=true`）正常落库与广播，跳过 `Scheduler.NotifyPost`、`CoordWaker` 与默认 `board.wait` | `internal/daemon/dag_locks_decisions_test.go` | 待 Verifier 实测 |
| `T-07` | L1 | 支柱三 | 3 套内置模板 + `~/.hive/templates/*.toml` 合并；`LoadMemberSoul` 优先级与 6 KiB 截断；首轮注入 SOUL/MEMORY 与次轮去重 | `internal/memory/memory_test.go`, `internal/driver/prompt_memory_fence_test.go` | 待 Verifier 实测 |
| `T-08` | L1 | 支柱三 | `MEMORY.md` 12 并发 CAS 仅 1 胜出其余报 `ErrMemoryVersionConflict`；超 16 KiB 从最旧 `## [` 滚动淘汰且 UTF-8 零乱码、原子落盘 | `internal/memory/memory_test.go` | 待 Verifier 实测 |
| `T-09` | L1 | 支柱四 | 决策卡 `board.answer` 支持序号/ID/Label 匹配，原子回写 `answered_option`/`answered_by_seq`、防重复拍板并发布 `HUMAN_STEER` 唤醒 | `internal/store/multi_repo_lease_dag_test.go`, `internal/daemon/dag_locks_decisions_test.go` | 待 Verifier 实测 |
| `T-10` | L1 | 支柱五 | `FenceUntrustedContent` 转义多形态伪造围栏标签与 `>>>`/`<<<`，正文截断及 48 KiB 终极截断下外层围栏依然完整闭合 | `internal/driver/prompt_memory_fence_test.go` | 待 Verifier 实测 |
| `T-11` | L1 | 支柱五 | 纯 Go Cron 解析器（5 段 + `@every/@hourly/@daily`）精度校验与 `max_runs` 达上限自动 `fired` 停止 | `internal/trigger/trigger_test.go` | 待 Verifier 实测 |
| `T-12` | L1 | 支柱五 | Condition 探测失败低频轮询 -> 条件满足退出码 0 置 `fired` 唤醒；持续失败超时置 `expired` 并发 `SYSTEM_ALERT` 告警 | `internal/trigger/trigger_test.go`, `internal/daemon/trigger_bridge_handlers_test.go` | 待 Verifier 实测 |
| `T-13` | L1 | 支柱五 | 飞书（HMAC 签名卡片）/ Telegram / Generic Webhook 出站推送 + 入站无/错 Token 返回 `401`、正确 Token 远程 `/decide` 拍板与 `UntrustedSource` 入库 | `internal/bridge/bridge_test.go`, `internal/config/config_test.go`, `internal/daemon/trigger_bridge_handlers_test.go` | 待 Verifier 实测 |
| `T-14` | L1 | 支柱六 | `GeminiDriver` & `OpenCodeDriver` 参数生成、> 64 KiB 大 Prompt `stdin` 传参防 `ARG_MAX`、流式 JSON 解析与 429 配额识别 | `internal/driver/extra_drivers_test.go` | 待 Verifier 实测 |
| `T-15` | L1 | 支柱六 | `ACPDriver` 完整 `initialize -> session/new -> session/prompt` 状态机、`session/update` 实时事件、次轮 `session/load` 续接与 ctx 取消整树终止 | `internal/driver/extra_drivers_test.go` | 待 Verifier 实测 |
| `T-16` | L1 | 支柱六 | 远端网关 `peers.json` `0600` CRUD、常量时间 `401` 鉴权、`/api/v1/ping`、`/api/v1/rpc`、`/api/v1/turn/run` NDJSON 实时流式透传与 ctx 取消中断 | `internal/remote/remote_test.go`, `internal/daemon/peer_handlers_test.go` | 待 Verifier 实测 |
| `T-17` | L2 | 全栈 MCP | MCP 14 个工具全量注册与调用（含 `hive_memory_*` / `hive_wait_external` / `hive_trigger_*`），验证 `LockedSessionID` 跨会话越权全拦截 `PERMISSION_DENIED` | `internal/mcpserver/server_test.go` (`TestMCPMemoryAndTriggerToolsWithCrossSessionGuardrail`) | 待 Verifier 实测 |
| `T-18` | L2 | 支柱三/六 | 跨 Session 长期记忆闭环（Session A 模板建会话 + 归档 `MemoryNote` -> Session B Fake Driver 首轮 stdin 自动注入 MEMORY & SOUL、次轮不重复） | `internal/daemon/memory_archive_loop_test.go` (`TestSessionArchiveMemoryCarryoverAndSoulFirstTurnOnly`) | 待 Verifier 实测 |
| `T-19` | L2 | 支柱五/六 | Daemon 总装 RPC 全链路（`memory.*`/`template.list`/`trigger.*`/`peer.*`）、`Server.Start/Stop` 引擎托管与 `Scheduler -> RemotePeerDriver` 远端派单联调 | `internal/daemon/memory_archive_loop_test.go` (`TestSchedulerDispatchesRemotePeerMemberEndToEnd`) | 待 Verifier 实测 |
| `T-20` | L2 | CLI 总装 | CLI 子命令与标志零冲突：`new --template/--mode`、`archive --remember`、`memory`/`templates`/`trigger`/`decide`/`review-diff`/`serve`/`peer` | `cmd/hive/main_test.go`, `memory_cmds_test.go`, `trigger_decide_review_test.go`, `peer_serve_cmds_test.go` | 待 Verifier 实测 |
| `T-21` | L2 | 全局质量 | 全仓库 Go 竞态检测与静态检查：`go vet ./...` 与 `go test -race -count=1 ./...` 全部 100% 绿灯 | `go vet ./... && go test -race -count=1 ./...` | 待 Verifier 实测 |
| `T-22` | L2 | 兼容回归 | 既有单仓红蓝循环、工作树隔离、L0 熔断看门狗、Co-Pilot 共驾唤醒与旧版 JSON/SQLite 缺省字段反序列化 0 回归 | `internal/daemon/{daemon,runtime,resource_guard,spawn_argmax}_test.go` | 待 Verifier 实测 |
| `T-23` | L2 | 交付构建 | 6 架构零 CGO 交叉编译（`darwin/linux/windows` × `amd64/arm64`）与本地 `CGO_ENABLED=0 go build -o bin/hive ./cmd/hive` 全部通过 | 6 平台 `GOOS/GOARCH CGO_ENABLED=0 go build ./cmd/hive` | 待 Verifier 实测 |
| `T-24` | L3 | 支柱四 TUI | Go TUI 决策卡（待拍板/已拍板/静默/外部来源）渲染、`1..9` 快捷键直接触发 `board.answer`、非决策卡态切页兼容、DAG 与多仓锁 CJK 零越界 | `go test -race -count=1 ./internal/tui/...` (`internal/tui/decision_card_test.go`) | 待 Verifier 实测 |
| `T-25` | L3 | 支柱四 GPUI | Rust GPUI 模型双向兼容（`BoardPost`/`PlanThread`/`SessionStatus.leases`）、多仓锁条、DAG 依赖视图与决策卡交互状态机 | `desktop/hive-gpui/src/{models,daemon_client,workspace/*}.rs` | 待 Verifier 实测 |
| `T-26` | L3 | 支柱四 GPUI | Rust GPUI Unified & Side-by-Side Diff 行级批注（行号与路径追踪、`DiffLineComment` CRUD、`format_diff_review_markdown`、一键发 `REVIEW` 并交锁） | `desktop/hive-gpui/src/{models,workspace/center_stage}.rs` | 待 Verifier 实测 |
| `T-27` | L3 | 桌面端构建 | Rust GPUI Release 全量单元测试与编译：`cargo test --release` 与 `cargo build --release`（0 错误 0 警告） | `SDKROOT=... cargo test --release && cargo build --release --manifest-path desktop/hive-gpui/Cargo.toml` | 待 Verifier 实测 |
| `T-28` | L3 | 终审验收 | Verifier 逐项复核 28 项矩阵并回填实测结果；确认主工作树洁净、无遗留临时产物、严守未执行 `git push` | 全仓库 `git status` + 终审报告 | 待 Verifier 实测 |
