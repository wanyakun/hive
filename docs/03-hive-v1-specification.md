# 03 · `hive` V1（`v0.1.0`）详细工程设计规格书

> 本文档是 `Hive` 第一个可落地版本（**V1 / `v0.1.0`**）的完整工程蓝图，覆盖范围裁剪、一等公民 `Hive Session` 隔离与防串台机制、Go 工程结构、`.hive.toml` 模板、SQLite WAL 完整 DDL、本机实测核准的 `agy` / `codex` 无头驱动及原生 `@coord` 反向唤醒协议、MCP 工具契约、`hive board` 看板规格以及 4 步开发验收清单。

---

## 一、V1 设计目标与严格范围裁剪

### 1. V1 核心目标
交付**单个 Go 静态二进制 `hive`**（内置本地全局守护进程 `hived`、`hive new/resume/ls` Session 管理、`hive coord` 原生启动器、`hive board` 伴生看板 TUI、`hive mcp` stdio Server 及无头 CLI 命令），在零侵入业务代码仓的前提下，完整跑通：
- 同仓库多 `Hive Session` 或跨仓库严格隔离运转；
- 左屏 100% 原生 `agy` / `codex` 对话 `@coord` + 右屏 `hive board` 实时看全队结构化思考与工具输出；
- 后台无头 `agy` + `codex` 异构红蓝双签（含手动创建/中途 `adopt` + `@coord` 动态 `spawn/retire`）；
- PID 租约写锁、Git 洁净提交门控、`Fix-on-Review` 强制提醒、429 额度耗尽自动休眠切单核。

### 2. V1 In-Scope vs V1.1+ Deferred

| 模块 | **V1（`v0.1.0` 必做，追求极简可靠）** | **推迟至 V1.1+（避免首版过度设计）** |
|---|---|---|
| **无头执行协议** | **单轮按需无头子进程**（`agy --print --no-server --resume` 与 `codex exec / exec resume --json`），生命周期清晰、0 驻留泄漏 | 常驻长连接 `agy acp --stdio` / `codex app-server` 双向流控与工具级细粒度远程 Approve |
| **防卡死监控** | 内置 **L0 内核确定性看门狗**（0 Token 检测进程崩溃、Turn 超时、429 熔断休眠、未响应 `@mention` 滞留自动唤醒 `@coord`）；支持手动添加只读 `@monitor` 成员 | 默认内置定时唤醒的 L1 独立 LLM `@monitor` 巡检 Agent |
| **消息拓扑** | 每个 `Hive Session` 拥有独立的单一共享留言板（`seq` 从 `#1` 递增）+ `@mention` 精确路由 | 多级子频道（Channels）与跨 Session 消息联邦 |
| **部署与沙盒** | 本机单守护进程 `hived` + 宿主机官方 CLI 原生凭据与沙盒 + `git worktree` 隔离 | 跨机器远程 Daemon、Docker/Podman 容器镜像编排、Web/移动端面板 |

---

## 二、`Hive Session` 全生命周期与四重防串台规范

**核心铁律**：每一次 `hive` 协作任务都是一个独立的 **`Hive Session`**（全局唯一 `session_id`，如 `hs_20261224_8f3a`）。该 Session 下启动的 `@coord`、手动或自动创建的所有角色、留言板 `#1..#N`、Plan 计划、Worktree 目录与写锁租约均**严格归属当前 `session_id`，绝不与其他 Hive Session 混串**。

### 1. Hive Session 全生命周期命令

```bash
# 1. 初始化项目蓝图（每个仓库只需跑一次，生成 .hive.toml 与 .agents/skills/hive-*/）
hive init

# 2. 创建一个全新隔离的 Hive Session（自动生成唯一 hs_xxxx，实例化专属 @coord 与初始编制）
hive new --name 5m-v5-paper --coord agy
# （可选参数：--coord codex | --repo /path/to/repo | --empty 不实例化模板成员 | --split 自动左右分屏同时开 coord + board）

# 3. 列出当前仓库的所有 Hive Sessions（加 --all 列出本机全部仓库的 Sessions）
hive ls [--all]

# 4. 恢复进入某个已有的 Hive Session（左屏无损续接原 @coord 原生会话，可选 --split 同开该 Session 看板）
hive resume 5m-v5-paper        # 支持 session_id 前缀或 name 别名

# 5. 打开指定 Hive Session 的伴生结构化看板（不传 -s 且同仓有多活跃 Session 时弹出选择器）
hive board [-s 5m-v5-paper]

# 6. 归档或彻底销毁一个 Hive Session（严格按 session_id 级联停 Turn + 回收专属 worktree + 导出归档）
hive archive 5m-v5-paper       # 停掉在途任务、导出 BOARD.md、保留 SQLite 只读记录以便日后查看
hive rm 5m-v5-paper [--force]  # 级联清理该 Session 全部 worktree（若有未合并提交需 --force）并删除记录
```

### 2. 四重防混串（Anti-Cross-Talk）强隔离机制

为确保哪怕**同一仓库同时运行 3 个 `active` Hive Session** 也绝不发生身份或数据串台，系统在 4 个层面实施硬隔离：

1. **无头 Worker 环境变量硬锁死**：
   - `hived` 拉起任何后台无头子进程时，均在其进程环境中注入：
     `HIVE_SESSION_ID=<sid>`、`HIVE_AGENT_NAME=<member>`、`HIVE_TURN_ID=<tid>`、`HIVE_SOCKET=~/.hive/hive.sock`；
   - `AgyDriver` 强制加 `--no-server`（独立内嵌 LS），确保其拉起的 `hive mcp` 100% 继承该子进程的环境变量；
   - `hive mcp` 检测到 `HIVE_SESSION_ID` 时，**强制将所有 RPC 锁死在该 `session_id` 与 `agent_name`**，请求参数中若试图跨 Session 读写直接返回 `PERMISSION_DENIED`。
2. **交互式原生 `@coord` 的 1:1 强绑定（破解 `agy` 共享 `agy server` 串台坑）**：
   - 交互式 `agy` 默认连接共享的 `agy server`，其托管的全局 `hive mcp` 进程可能跨多个窗口复用、看不到当前终端临时注入的 `HIVE_SESSION_ID`；
   - **根治方案**：`hive new` / `hive resume` 启动 `@coord` 时，在首轮签到提示词中携带本 Session 的 `session_id` 与一次性 `checkin_token`，要求 `@coord` 首步调用 `hive_checkin(session_id, agent="coord", checkin_token, native_session_id)`（读取 `$ANTIGRAVITY_CONVERSATION_ID` 或 `$CODEX_THREAD_ID`）；
   - `hived` 建立全局唯一的 **`native_session_id <-> (hive_session_id, "coord")`** 映射，且所有 MCP 工具均接受显式 `session_id` 参数；后续 `@coord` 调工具与后台挂 `hive wait --session <sid> --agent coord` 时均显式绑定 `<sid>`，100% 杜绝双开原生窗口互相串台。
3. **外部终端 CLI 的严格解析优先级（严禁盲猜）**：
   外部终端执行 `hive status`、`hive worker add`、`hive board` 等命令时，按以下确定性优先级定位目标 Session：
   - ① 显式标志 `-s / --session <id_or_name>`（最高优先级）；
   - ② 环境变量 `$HIVE_SESSION_ID`；
   - ③ 以当前目录对应的 Git 主仓库 `repo_root`（经 `git rev-parse --git-common-dir` 归一化，支持在任意 Worktree 子目录执行）查询 `status = 'active'` 的 Hive Sessions：
     - 恰好 **1 个** → 自动选中；
     - **`>= 2` 个** → 交互式终端直接弹出极简 Session Picker 请人类点选，非交互管道直接返回非零错误并提示使用 `-s <session>`，**绝不盲选造成串台**。
4. **物理目录与主工作树跨 Session 互斥保护**：
   - 所有隔离工作树固定放在 `~/.hive/worktrees/<session_id>/<member>`，分支名固定为 `hive/<session_slug>/<member>`，天然无碰撞；
   - `write_leases` 表维护部分唯一索引 `UNIQUE(repo_root) WHERE uses_main_tree = 1 AND status != 'released'`：同一物理仓库同一时刻**最多只有 1 个 `active` Hive Session 允许使用 `workspace = "inherit"` 写主工作树**；第二个并发 Session 创建写代码角色时自动引导/切换为 `worktree` 模式。

---

## 三、端到端用户旅程（4 步日常实战体验）

1. **初始化一次**：在业务仓库根目录运行 `hive init`，自动生成 `.hive.toml` 蓝图与 `.agents/skills/hive-{status,spawn,lock}/SKILL.md`，并检查本机是否已执行 `agy mcp add hive ...` / `codex mcp add hive ...`（未注册时提供一键安装命令）。
2. **启动专属 Session**：运行 `hive new --name 5m-v5 --coord agy`（或加 `--split` 一键调起左右分屏）：
   - **左屏**：瞬间 `exec` 进入 100% 原生 `agy`（或 `codex`），完成 `hive_checkin` 签到就位；
   - **右屏**：运行 `hive board -s 5m-v5`，清爽呈现当前 Session 的成员胶囊、Plan 进度与实时输出区。
3. **对话派单与全自动红蓝闭环**：
   - 你在左屏直接用自然语言跟 `@coord` 布置任务（随时可用原生 `/plan`、`/compact`、拖图）；
   - `@coord` 调用 `hive_plan_update` 写入全局目标，调用 `hive_worker_spawn` 动态加人或直接向 `@gpt` 发 `[DECISION]` 派单，并在末尾后台挂起 `hive wait --session hs_xxx --agent coord`；
   - 后台 `hived` 无头拉起 `@gpt`（Codex）写代码并提交本地 Commit 交锁 → 自动唤醒 `@verifier`（AGY）红队复审 → 右屏 `hive board` 实时滚动两者结构化 Thinking / Bash / Edit 卡片；
   - 双签完成或触及 `HUMAN_GATE` 时，`hived` 推流唤醒左屏原生 `@coord` 输出四段式中文简报，你直接回复「1」或「2」拍板。
4. **弹性管控与干净收官**：
   - 若 `@gpt` 撞 Weekly Quota 429，`hived` 秒级将其标为 `hibernated` 并告警 `@coord`（也可在右屏按 `p` 手动休眠、`l` 切锁给 `@verifier` 单核推进、`o` 开新 Tab 用原生 `codex resume` 深聊）；
   - 任务全部合并收尾后，执行 `hive archive 5m-v5` 或 `hive rm 5m-v5`，一键级联清场，不留一丝垃圾分支与僵尸进程。

---

## 四、Go 单二进制工程目录结构

```text
hive/
├── go.mod                            # module github.com/wanyakun/hive (Go 1.23+)
├── cmd/
│   └── hive/
│       └── main.go                   # 单二进制入口：所有子命令均由此分发（含内置 daemon 模式）
├── internal/
│   ├── config/
│   │   ├── config.go                 # 加载全局 ~/.hive/config.toml 与项目 .hive.toml
│   │   └── validate.go               # 护栏参数与角色模板校验
│   ├── store/
│   │   ├── sqlite.go                 # SQLite (WAL) 初始化、连接池与幂等 Schema 迁移 (modernc.org/sqlite)
│   │   ├── sessions.go               # hive_sessions CRUD 与按 repo_root 活跃查询
│   │   ├── members.go                # members 状态机、native_session_id 1:1 映射与游标更新
│   │   ├── board.go                  # 按 (session_id, seq) 原子发帖与增量读取
│   │   ├── leases.go                 # write_leases 租约写锁与同仓主树互斥事务
│   │   └── turns.go                  # turns 与 turn_events 持久化与裁剪
│   ├── daemon/
│   │   ├── server.go                 # hived Unix Socket JSON-RPC + NDJSON Pub/Sub 服务
│   │   ├── client.go                 # CLI / TUI / MCP 共用的 Socket 客户端（含按需自动拉起 hived）
│   │   ├── scheduler.go              # 按 session_id 路由 @mention、并发上限控制、按需拉起无头 Turn
│   │   ├── coord_wake.go             # 原生 @coord 双通道反向唤醒器（UDS wait 推送 & codex queue）
│   │   ├── watchdog.go               # L0 零 Token 看门狗（进程存活、Turn 超时、429 休眠、滞留告警）
│   │   └── exporter.go               # 可选异步渲染只读 ~/.hive/archives/<sid>/BOARD.md
│   ├── gate/
│   │   ├── policy.go                 # 交审即交锁、@coord 禁持锁、Fix-on-Review 轮次、5 轮熔断校验
│   │   └── gitcheck.go               # git rev-parse 校验 SHA、git status 洁净检查、pre_patch_cmd 钩子
│   ├── driver/
│   │   ├── driver.go                 # RuntimeDriver 接口与归一化 HiveEvent 结构定义
│   │   ├── agy.go                    # Antigravity CLI 无头驱动 (stream-json 解析 + --no-server)
│   │   ├── codex.go                  # OpenAI Codex CLI 无头驱动 (exec --json 解析 + stdin 投递)
│   │   └── prompt.go                 # 首轮角色宪章 + 增量未读帖 + Fix-on-Review 载荷组装器
│   ├── worktree/
│   │   └── manager.go                # git-common-dir 定位、worktree add/remove、未合并 Commit 安全检查
│   ├── mcpserver/
│   │   └── server.go                 # 标准 MCP stdio JSON-RPC Server（8 个工具 + 四重防串台校验）
│   ├── bootstrap/
│   │   ├── init_repo.go              # hive init 生成 .hive.toml 与 .agents/skills/hive-*/SKILL.md
│   │   ├── launcher.go               # hive new/resume/coord 薄启动器与系统 exec 交权
│   │   └── split.go                  # 可选 hive up --split 终端原生分屏适配 (Ghostty/iTerm2/WezTerm/tmux)
│   └── tui/
│       ├── app.go                    # hive board 主 Model (bubbletea)
│       ├── styles.go                 # lipgloss 现代无重框极简配色与胶囊样式
│       ├── pane_roster.go            # 左栏：成员状态胶囊 + Plan 进度树
│       ├── pane_live.go              # 右栏 Tab 1：选中成员结构化 Thinking/Tool/Diff 实时流
│       ├── pane_board.go             # 右栏 Tab 2/3：公共留言板列表与 glamour Markdown 详情
│       └── modals.go                 # 极简浮层：Session 切换(S)、加人(n)、切模型(m)、单行 Steer(@)
└── docs/                             # 本架构与规格文档目录
```

---

## 五、项目蓝图配置文件 `.hive.toml` 规范

`.hive.toml` 放在业务仓库根目录，定义**新建 `Hive Session` 时的默认蓝图、护栏上限与治理门控**（不含任何敏感密钥）：

```toml
version = 1

[swarm]
default_phase = "PLANNING"
export_markdown = true                 # 后台异步导出只读 BOARD.md 至 ~/.hive/archives/<sid>/

[coordinator]
driver = "agy"                         # 默认原生协调官 CLI："agy" | "codex"
model = ""                             # 可选：留空继承 CLI 默认模型，或指定如 "gemini-4-neon-high" / "gpt-5.4"

[limits]
max_total_members = 6                  # 单个 Hive Session 最大成员总数（含 coord）
max_concurrent_turns = 3               # 单个 Hive Session 最大同时 working 的无头进程数
turn_timeout_mins = 45                 # 单轮无头 Turn 超时熔断时间
default_dynamic_ttl = "2h"             # @coord 动态 spawn Worker 的默认回收 TTL
stall_alert_mins = 10                  # L0 看门狗：未响应 @mention 超过该时长告警 @coord

[gates]
enforce_lock_handoff = true            # 强制交审即交锁（PATCH / CHANGES_REQUESTED 点名对方必交锁）
require_clean_git_on_patch = true      # 发 PATCH 必须携带有效本地 commit SHA 且受保护路径洁净
protected_paths = ["src", "tests"]     # 洁净提交检查范围
pre_patch_cmd = ""                     # 可选前置校验命令，如 ".venv/bin/ruff check src tests"
fix_on_review_after_rounds = 2         # 连续打回满 2 轮自动注入 [MANDATORY FIX-ON-REVIEW]
fix_on_review_max_loc = 100            # 协议提示的小修 LOC 阈值
escalate_after_rounds = 5              # 连续 5 轮未收敛自动挂 HUMAN_GATE

[charter]
# 新建或动态孵化成员首轮自动注入的项目级硬红线
rules = [
  "全程使用简体中文汇报，所有模拟指标显式标注“模拟”。",
  "严禁向留言板、日志或 Git 提交写入任何密钥或 .env 内容。",
  "未经 @human 明确批准，严禁执行生产发布或远端实盘操作。"
]

# 新建 Hive Session 时默认实例化的成员编制模板（可通过 hive new --empty 跳过）
[[roster_template]]
name = "gpt"
role = "worker"                        # worker | verifier | monitor
driver = "codex"
model = "gpt-5.4"                      # 留空则继承该 CLI 默认模型
workspace = "inherit"                  # 第一个 active Session 独占主树；并发 Session 自动降级为 worktree

[[roster_template]]
name = "verifier"
role = "verifier"
driver = "agy"
model = "gemini-4-neon-high"
workspace = "worktree"
```

---

## 六、SQLite (WAL) 完整 DDL Schema（`~/.hive/hive.db`）

数据库开启 `PRAGMA journal_mode=WAL; PRAGMA foreign_keys=ON; PRAGMA busy_timeout=5000;`：

```sql
-- 1. 一等公民 Hive Session 表
CREATE TABLE IF NOT EXISTS hive_sessions (
    id           TEXT PRIMARY KEY,                  -- 例: hs_20261224_8f3a
    name         TEXT NOT NULL,                     -- 人类可读别名，同 repo 下 active 唯一
    repo_root    TEXT NOT NULL,                     -- 归一化后的主仓库绝对路径
    phase        TEXT NOT NULL DEFAULT 'INIT',
    verdict      TEXT NOT NULL DEFAULT 'IN_PROGRESS',
    plan_json    TEXT NOT NULL DEFAULT '{}',        -- {goal, tasks, threads}
    status       TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'archived')),
    created_at   INTEGER NOT NULL,
    updated_at   INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_sessions_active_name
    ON hive_sessions(repo_root, name) WHERE status = 'active';
CREATE INDEX IF NOT EXISTS idx_sessions_repo_status
    ON hive_sessions(repo_root, status);

-- 2. 成员名册表（严格按 session_id 分区隔离）
CREATE TABLE IF NOT EXISTS members (
    session_id         TEXT NOT NULL REFERENCES hive_sessions(id) ON DELETE CASCADE,
    name               TEXT NOT NULL,               -- 本 Session 内唯一，如 coord / gpt / verifier
    role               TEXT NOT NULL CHECK (role IN ('coordinator', 'worker', 'verifier', 'monitor')),
    driver             TEXT NOT NULL CHECK (driver IN ('agy', 'codex')),
    model              TEXT NOT NULL DEFAULT '',
    native_session_id  TEXT UNIQUE,                 -- 全局唯一，实现 1:1 防串台反查
    checkin_token      TEXT,                        -- @coord 首次原生签到一次性令牌
    workspace_mode     TEXT NOT NULL CHECK (workspace_mode IN ('readonly', 'inherit', 'worktree')),
    worktree_path      TEXT NOT NULL DEFAULT '',
    branch_name        TEXT NOT NULL DEFAULT '',
    state              TEXT NOT NULL DEFAULT 'waiting'
                       CHECK (state IN ('waiting', 'working', 'hibernated', 'attached', 'failed', 'killed')),
    state_reason       TEXT NOT NULL DEFAULT '',
    last_read_seq      INTEGER NOT NULL DEFAULT 0,
    active_turn_id     TEXT NOT NULL DEFAULT '',
    active_turn_pid    INTEGER NOT NULL DEFAULT 0,
    created_by         TEXT NOT NULL DEFAULT 'human' CHECK (created_by IN ('human', 'coord', 'template')),
    ttl_expires_at     INTEGER,                     -- 动态成员自动回收时间戳，NULL 表示常驻
    last_heartbeat_at  INTEGER NOT NULL,
    created_at         INTEGER NOT NULL,
    PRIMARY KEY (session_id, name)
);

-- 3. 共享留言板表（每个 Hive Session 独立从 seq = 1 递增）
CREATE TABLE IF NOT EXISTS board_posts (
    session_id    TEXT NOT NULL REFERENCES hive_sessions(id) ON DELETE CASCADE,
    seq           INTEGER NOT NULL,
    author        TEXT NOT NULL,
    mentions_json TEXT NOT NULL DEFAULT '[]',       -- JSON 数组 ["verifier", "coord"]
    type          TEXT NOT NULL CHECK (type IN (
                      'BRIEF', 'PATCH', 'REVIEW', 'TELEMETRY',
                      'DECISION', 'QUESTION', 'HUMAN_STEER', 'SYSTEM_ALERT'
                  )),
    title         TEXT NOT NULL,
    body          TEXT NOT NULL,
    verdict       TEXT NOT NULL DEFAULT '',
    commit_sha    TEXT NOT NULL DEFAULT '',
    lock_after    TEXT NOT NULL DEFAULT '',
    review_round  INTEGER NOT NULL DEFAULT 1,
    created_at    INTEGER NOT NULL,
    PRIMARY KEY (session_id, seq)
);

-- 4. 租约写锁与同仓主树互斥保护表
CREATE TABLE IF NOT EXISTS write_leases (
    session_id     TEXT PRIMARY KEY REFERENCES hive_sessions(id) ON DELETE CASCADE,
    repo_root      TEXT NOT NULL,
    uses_main_tree INTEGER NOT NULL DEFAULT 0 CHECK (uses_main_tree IN (0, 1)),
    owner_member   TEXT NOT NULL DEFAULT '',        -- 严禁为 'coord' 或 'monitor'
    holder_pid     INTEGER NOT NULL DEFAULT 0,
    status         TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'stale_alert', 'released')),
    updated_at     INTEGER NOT NULL
);
-- 物理防踩踏硬约束：同一物理主仓库最多只能有 1 个未释放的 Session 占有主工作树写权
CREATE UNIQUE INDEX IF NOT EXISTS idx_main_tree_exclusive
    ON write_leases(repo_root) WHERE uses_main_tree = 1 AND status != 'released';

-- 5. 无头 Turn 执行账本
CREATE TABLE IF NOT EXISTS turns (
    id            TEXT PRIMARY KEY,                 -- 例: trn_01J...
    session_id    TEXT NOT NULL REFERENCES hive_sessions(id) ON DELETE CASCADE,
    member_name   TEXT NOT NULL,
    trigger_seq   INTEGER NOT NULL DEFAULT 0,
    driver        TEXT NOT NULL,
    model         TEXT NOT NULL DEFAULT '',
    pid           INTEGER NOT NULL DEFAULT 0,
    status        TEXT NOT NULL CHECK (status IN ('running', 'ok', 'error', 'timeout', 'quota_halted', 'cancelled')),
    tokens_in     INTEGER NOT NULL DEFAULT 0,
    tokens_out    INTEGER NOT NULL DEFAULT 0,
    error_msg     TEXT NOT NULL DEFAULT '',
    started_at    INTEGER NOT NULL,
    finished_at   INTEGER
);
CREATE INDEX IF NOT EXISTS idx_turns_session_member ON turns(session_id, member_name, started_at DESC);

-- 6. 归一化结构化事件流（支撑 hive board 实时渲染与离线回溯）
CREATE TABLE IF NOT EXISTS turn_events (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id   TEXT NOT NULL REFERENCES hive_sessions(id) ON DELETE CASCADE,
    turn_id      TEXT NOT NULL REFERENCES turns(id) ON DELETE CASCADE,
    member_name  TEXT NOT NULL,
    kind         TEXT NOT NULL CHECK (kind IN (
                     'turn_start', 'thinking', 'text', 'tool_call',
                     'tool_result', 'quota_halt', 'error', 'turn_end'
                 )),
    summary      TEXT NOT NULL DEFAULT '',          -- 一行折叠摘要，如 "Bash: pytest -q"
    detail       TEXT NOT NULL DEFAULT '',          -- 展开详情（Markdown / Diff / 输出片段）
    created_at   INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_events_session_member ON turn_events(session_id, member_name, id DESC);
```

---

## 七、异构驱动精确进程契约与原生 `@coord` 反向唤醒协议

以下所有命令标志均已在本机实测 `agy` 与 `codex` 二进制验证核准：

### 1. `AgyDriver`（Antigravity CLI）
- **无头首轮启动**（`cmd.Dir = member.WorkDir`，环境变量注入 `HIVE_SESSION_ID` / `HIVE_AGENT_NAME` / `HIVE_TURN_ID`）：
  ```bash
  agy --print --no-server --output-format stream-json --mode auto [--model <model>]
  ```
  - **为什么必加 `--no-server`**：为无头 Turn 启动隔离的内嵌 LS，确保 `hive mcp` 100% 继承本子进程的 `HIVE_SESSION_ID` 与 `HIVE_AGENT_NAME`，且 Turn 结束后干净退出不污染共享 `agy server`；
  - **载荷投递**：通过 `stdin` 管道写入（首轮含角色宪章 + `brief` + 未读帖，续轮仅含增量未读帖与门控状态）后关闭 `stdin`，零 Shell 转义风险；
  - **Session 捕获**：解析 `stdout` NDJSON 事件流首帧提取 `conversation_id` 写入 `members.native_session_id`。
- **无头后续唤醒与模型热切**：
  ```bash
  agy --print --no-server --resume <conversation_id> --output-format stream-json --mode auto [--model <new_model>]
  ```
- **原生交互接管（`hive open <member>` / `hive coord`）**：
  ```bash
  agy --resume <conversation_id> [--model <model>]
  # 首次新建 @coord：
  agy --prompt-interactive "<签到指令：调用 hive_checkin(session_id, token)>" [--model <model>]
  ```

### 2. `CodexDriver`（OpenAI Codex CLI）
- **无头首轮启动**（`cmd.Dir = member.WorkDir`，`stdin` 喂入载荷）：
  ```bash
  codex exec --json -C <workdir> -s <read-only|workspace-write> [-m <model>] -
  ```
  - 末尾 `-` 显式声明从 `stdin` 读取 Prompt；解析 `stdout` JSONL 提取 `thread_id` 写入 `members.native_session_id`。
- **无头后续唤醒与模型热切**：
  ```bash
  codex exec resume --json [-m <new_model>] <thread_id> -
  ```
- **原生交互接管（`hive open <member>` / `hive coord`）**：
  ```bash
  codex resume --include-non-interactive -C <workdir> [-m <model>] <thread_id>
  ```
  - **关键避坑参数**：必须带 **`--include-non-interactive`**，确保最初由 `codex exec` 无头创建的会话也能被原生交互 TUI 无缝打开。

### 3. 原生 `@coord` 双通道反向唤醒精确时序
- **`@coord` 驱动为 `agy`**：
  1. `@coord` 每次派单收尾时在后台执行 `hive wait --session <sid> --agent coord`；
  2. `hive wait` 经 `~/.hive/hive.sock` 订阅本 `<sid>` 的里程碑事件（`REVIEW / TELEMETRY / DECISION / SYSTEM_ALERT / HUMAN_STEER` 或显式点名 `coord`/`human`），阻塞期间 0 CPU / 0 Token；
  3. 事件命中时 `hived` 返回简洁结构化摘要并令 `hive wait` `exit 0` → `agy` 原生后台任务回调瞬间唤醒 `@coord` 向人类输出四段式汇报。
- **`@coord` 驱动为 `codex`**：
  1. `hived` 检测到 `<sid>` 里程碑命中且 `@coord` 绑定了 `native_session_id = <coord_thread_id>`；
  2. `hived` 立即以 `exec.Command("codex", "queue", "--thread", coordThreadID, "--message", safeConstMsg, "--resume")` 直推唤醒；
  3. `safeConstMsg` 仅含脱敏序号模板（如 `"[HIVE hs_8f3a] 收到里程碑事件 #352，请调用 hive_read 审阅并向用户汇报"`），**绝不拼接外部帖子正文**，彻底防注入。

### 4. 统一归一化事件结构 `HiveEvent`（UDS Pub/Sub 帧）
```json
{
  "session_id": "hs_20261224_8f3a",
  "turn_id": "trn_01JXYZ...",
  "member": "verifier",
  "kind": "tool_call",
  "ts": 1798112400,
  "summary": "Bash: .venv/bin/pytest tests/test_paper_v5.py -q",
  "detail": "29 passed in 0.14s",
  "tokens_in": 12400,
  "tokens_out": 860
}
```

---

## 八、V1 MCP 工具契约（8 个工具）与原生 `.agents/skills/`

### 1. `hive mcp` 暴露的 8 个核心工具

| 工具名 | 允许调用角色 | 核心参数 | 内核前置门控与行为 |
|---|---|---|---|
| `hive_checkin` | `coord`（原生首启） | `session_id`, `agent`, `checkin_token`, `native_session_id?` | 校验令牌，完成原生会话 ID 与当前 `Hive Session` 的 1:1 强绑定。 |
| `hive_status` | 全员 | `session_id?` | 返回当前 Session 态势、写锁租约状态、成员名册实时状态与最近 5 条摘要。 |
| `hive_read` | 全员 | `session_id?`, `agent?`, `since_seq?`, `limit?`, `mark_read?` | 按 `session_id` 增量读取未读帖（单帖超 4,000 字截断），原子推进 `last_read_seq`。 |
| `hive_post` | 全员 | `type`, `mentions[]`, `title`, `body`, `lock_to?`, `verdict?`, `commit_sha?`, `session_id?`, `agent?` | 强制执行：① `PATCH` 校验 Git SHA 与洁净工作树 + 可选 `pre_patch_cmd`；② 点名开发/评审对端时强制交锁；③ `coord`/`monitor` 禁抢锁；④ 自动递增本 Session `seq` 与 `review_round` 并触发路由唤醒。 |
| `hive_plan_update` | 仅 `coord` | `goal_title`, `goal_line`, `tasks{}`, `threads[]` | 更新 `hive_sessions.plan_json` 并实时广播给 `hive board` Overview。 |
| `hive_lock_transfer` | `coord` 或当前持锁人 | `to_member`, `reason` | 在 `worker <-> verifier` 间防死锁调拨写锁；硬性拒绝 `to_member == "coord"` 或 `monitor`。 |
| `hive_worker_spawn` | 仅 `coord` | `name`, `role`, `driver`, `model?`, `workspace`, `brief`, `ttl?` | 执行四道护栏：① 校验成员数与并发上限；② 仅允许 `readonly` 或 `worktree`；③ 自动创建 Worktree 与注入项目宪章；④ 发布首个 `[BRIEF]` 并唤醒执行。 |
| `hive_worker_retire` | 仅 `coord` | `name`, `clean_worktree?` | 拒绝销毁 `coord`；校验目标 Worktree 无未合并 Commit 后标为 `killed` 并清理分支目录。 |

### 2. `hive init` 自动生成的 `.agents/skills/`（零代码融入原生斜杠命令）
- `.agents/skills/hive-status/SKILL.md`（原生触发 `/hive-status`）：调用 `hive_status` 输出精简当前 Session 态势表；
- `.agents/skills/hive-spawn/SKILL.md`（原生触发 `/hive-spawn`）：引导 `@coord` 按护栏调用 `hive_worker_spawn` 孵化新角色；
- `.agents/skills/hive-lock/SKILL.md`（原生触发 `/hive-lock`）：引导 `@coord` 检查锁状态并安全调拨写锁或休眠指定角色。

---

## 九、`hive board` 伴生看板规格与 V1 四步实施清单

### 1. `hive board` 界面分区与快捷键表
- **顶部态势条**：当前 `session_id (name)`、所在 `repo`、`phase`、写锁持有人与最新 Commit、`working / total` 计数；
- **左侧栏（28% 宽）**：当前 Session 成员列表（实时状态灯 `● working / ○ waiting / ⏸ hibernated / ✗ failed` + 驱动 + 当前工具简报）与 `@coord` 维护的 `Plan Threads`；
- **右侧栏（72% 宽）**：三 Tab 可切换——`[1] Member Live Stream`（选中成员的实时结构化 Thinking / Tool 折叠卡片 / Diff）、`[2] Board Feed`（本 Session `#1..#N` 留言板流）、`[3] Post Detail`（`glamour` 渲染选中帖完整 Markdown）；
- **单键操控映射**：

| 按键 | 动作 | 说明 |
|---|---|---|
| `↑/↓` 或 `j/k` | 切换成员 / 滚动列表 | 实时联动右侧 `Live Stream` 视图 |
| `1` / `2` / `3` / `Tab` | 切换右侧面板 | `Live Stream` / `Board Feed` / `Post Detail` |
| `S` | **切换 Hive Session** | 弹出本机活跃 Session 列表，一键切换看板监控的目标 Session |
| `p` | 休眠 / 唤醒选中成员 | `waiting <-> hibernated`（零唤醒零额度消耗，自动释放/告警写锁） |
| `m` | 原地热切模型 | 弹出模型输入/选择框，下一轮 Turn 无损继承原 `native_session_id` |
| `l` | 强切写锁 | 防死锁将本 Session 写锁调拨给选中成员（拒绝锁给 `coord`/`monitor`） |
| `n` | 手动新增成员 | 轻量表单创建新 Worker/Verifier（选 `agy`/`codex`、角色、工作区模式） |
| `@` | 单行 Quick Steer | 向当前选中成员发一条 `[HUMAN_STEER]` 定向指令并立即入队唤醒 |
| `o` | 原生终端接管 | 在新终端 Tab/窗口拉起原生 `agy -r <id>` 或 `codex resume <id>`，退出自动归还托管 |
| `q` | 退出看板 | 仅关闭当前 TUI 视图，后台 `hived` 与左屏原生 `@coord` 零受影响 |

### 2. V1 完整 CLI 命令树
```text
hive init                              # 初始化 .hive.toml 与 .agents/skills/hive-*/
hive new [--name --coord --split]      # 新建隔离 Hive Session 并 exec 原生 @coord
hive ls [--all] [--json]               # 列出当前仓库（或全局）Hive Sessions
hive resume [<sid_or_name>] [--split]  # 恢复指定 Hive Session
hive archive / rm <sid_or_name>        # 归档或级联销毁 Hive Session 与 Worktrees
hive coord [-s <sid>]                  # 进入指定 Session 的原生 @coord 对话
hive board [-s <sid>]                  # 启动伴生结构化看板 TUI
hive up [-s <sid>]                     # 一键原生分屏同时打开左 @coord + 右 hive board
hive worker add|adopt|pause|resume|model|rm [-s <sid>]
hive status | watch | post | read | lock | wait | open [-s <sid>] [--json]
hive mcp                               # 内置 MCP stdio Server（供 agy/codex 调用）
hive daemon start|status|stop          # 管理全局后台 hived（通常由客户端按需自启）
```

### 3. V1 四步工程实施与验收清单（Step 1 ~ Step 4）

- **Step 1 · 存储隔离内核与基础 CLI（`store` + `worktree` + `daemon` 基础 RPC）**
  - 完成 `go.mod` 初始化、SQLite WAL 建表与迁移、`hive_sessions` 多 Session 隔离 CRUD、同仓 `uses_main_tree` 唯一索引验证；
  - 完成 `hived` Unix Socket 服务与客户端自动拉起、`hive init / new / ls / archive / rm / status / post / read / wait`；
  - **验收标准**：单元测试覆盖「同仓库并发 2 个 Hive Session 各自从 `#1` 递增、互不串台、第 2 个 Session 申请 `inherit` 被拒绝、删除 Session 级联清场」。
- **Step 2 · 异构无头双驱 + MCP Server + 原生 `@coord` 反向唤醒**
  - 完成 `hive mcp`（8 个工具 + 四重防串台校验）、`AgyDriver`（`--print --no-server --output-format stream-json`）与 `CodexDriver`（`exec / exec resume --json`）事件流归一化解析；
  - 完成 `hive coord` 薄启动器 `exec` 交权与双通道反向唤醒（`agy` 的 `hive wait` UDS 回调、`codex` 的 `codex queue --resume`）；
  - **验收标准**：在测试仓库不打开 TUI 的情况下，原生 `agy` `@coord` 发帖 `@gpt` → `hived` 自动无头拉起 Codex 改代码发帖 `@verifier` → 自动无头拉起 AGY 复审 → 自动唤醒左屏原生 `@coord` 汇报。
- **Step 3 · 治理硬门控 + L0 看门狗 + 动态 Spawn 护栏**
  - 落地 PID 租约写锁、交审即交锁、`PATCH` 前置 Git 洁净提交与 SHA 校验、2 轮打回自动注入 `[MANDATORY FIX-ON-REVIEW]`、5 轮熔断；
  - 落地 `hive_worker_spawn / retire` 四道硬护栏与 L0 看门狗（进程异常/超时/429 自动休眠告警）；
  - **验收标准**：故障注入单测验证脏工作树发 `PATCH` 被拦截、子进程被 `kill -9` 后租约标 `stale_alert` 并告警 `@coord`、模拟 429 自动切 `hibernated`、动态 Spawn 超上限被拦截。
- **Step 4 · `hive board` 伴生结构化 TUI 与分屏打磨**
  - 基于 `bubbletea` + `lipgloss` + `glamour` 实现 `hive board` 三栏结构化实时看板与全部单键操控（含 `S` 键跨 Session 切换与 `o` 键原生直连）；
  - 适配 `hive up` 一键分屏启动，完成真实项目端到端联调并产出 `v0.1.0` 本地二进制。
