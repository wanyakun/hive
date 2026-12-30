# 工作区拓扑图谱（Workspace Atlas）、弹性会话连续谱与正交协作治理架构设计

> **文档状态**：已全量落地并通过 Go `-race`（全部 13 个包）与 Rust GPUI（114 项单测）双端验收（基准提交 `987e77d`）。  
> **关联文档**：[`04-hive-v2-architecture.md`](./04-hive-v2-architecture.md) · [`08-multi-repo-workspace-architecture.md`](./08-multi-repo-workspace-architecture.md) · [`10-six-pillars-upgrade-and-test-plan.md`](./10-six-pillars-upgrade-and-test-plan.md)

---

## 1. 通用问题抽象：多仓工作区与二元会话模型的六大系统性瓶颈

作为面向任意技术栈、任意组织形态（单 Git 仓、多仓复合工作区、纯非 Git 普通文件夹）的通用开源多智能体基础设施，Hive 在前序六大支柱落地后，在**超大规模复合工程**与**广谱非代码协同场景**中暴露出六个相互耦合的系统性瓶颈：

### 1.1 空间与上下文维度的三大瓶颈

1. **空间拓扑失明（Spatial Topology Blindness）**  
   单个子仓库内部通常具备局部自述与构建清单（`README.md`、`AGENTS.md`、`go.mod`、`Cargo.toml`、`package.json`、`pyproject.toml`、`build.gradle*`、`Package.swift` 等），但跨 $N$ 个关联仓库或混合目录的外层复合工作区缺乏描述「模块职责边界、依赖方向、共享契约与文档入口」的全局索引。每次新开会话都必须支付 $O(N)$ 的盲搜冷启动成本。
2. **派生工作区断代（Derived Worktree Severance）**  
   通过 `git worktree` 创建的分支隔离工作区仅检出各子仓受 Git 跟踪的源码，导致项目级非 Git 知识资产（记忆、拓扑索引、角色灵魂、`.hive.toml`）与本地工具链缓存（`.venv`、`venv`、`node_modules`、本地未跟踪 `.env*`）在派生目录中全部断联；而若直接向子仓写入引导文件，又会污染工作树 `git status`。
3. **单上下文熵增定律（Single-Context Entropy & $O(N)$ Bloat）**  
   跨多仓未知定位或大日志排查若由单一主对话线性吞入全部检索过程，上下文体积会迅速膨胀至 `200K~500K+` Tokens，进而诱发长思考流式超时（如 `5m0s` 断流重试）、注意力发散（无止境边缘考古）以及有损压缩后的失忆重读循环。

### 1.2 会话模型与协作治理维度的三大历史耦合

4. **`Solo` 在内核层被物理剥夺了调度权与回调通道**  
   传统 `solo` 模式将主交互智能体注册为普通 `worker`，`worker.spawn` / `worker.retire` / `session.plan_update` 全部受 `requireCoordinatorOrHuman` 硬拦截，且 `Solo` 交互终端默认关闭 `TerminalBridge` 唤醒桥，使其在面对跨多仓重检索任务时无法动态派生子 Worker 分担上下文压力。
5. **缺乏「即用即毁（Ephemeral）」短命生命周期与主动裂变契约**  
   既有 `worker.spawn` 派出的成员默认均为常驻形态，依赖主控事后手动退役才能释放 `max_total_members` 配额与写锁；同时首轮引导契约缺少“何时原地直办、何时并发派生临时探针”的通用启发式准则，导致 `Solo` 与 `Team` 均倾向于单线程硬扛。
6. **`Team` 模式将「多智能体分工」与「红蓝对抗 + Git Worktree」硬绑定**  
   早期团队模式源于高风险金融/工程红蓝对抗原型，默认强绑定 `enforce_lock_handoff = true`、强制交审交锁、禁止 `@coord` 碰文件及 Git 洁净提交校验；同时成员工作区模式仅支持 `readonly | inherit | worktree`，在**纯非 Git 普通文件夹项目**下请求隔离会静默失效退回根目录混写，缺少按子文件夹划界的一等原语。

---

## 2. 总体目标架构：「三维正交上下文基座」×「1 条弹性会话轴 + 3 个正交解耦层」

核心设计原则：**打破 `Solo` 与 `Team` 的二元高墙，让两者共用同一套弹性多智能体微内核；将空间拓扑知识、协作治理制度、全介质目录隔离与成员生命周期彻底解耦为正交可组合原语。**

```mermaid
flowchart TB
    subgraph Context["三维正交上下文基座 (.hive/)"]
        ATLAS["ATLAS.md (空间拓扑 <= 8KiB)\nL0 瞬时扫描 (<200ms) + L1 后台语义精炼\n双入口: 项目菜单 + Worktree 自动回填继承"]
        MEM["MEMORY.md (时间演进 <= 16KiB)\n跨会话决策与踩坑沉淀 · CAS 乐观锁"]
        SOUL["roles/*.md (角色纪律 <= 6KiB)\n职责边界 + 自主分治阈值与收敛护栏"]
    end

    subgraph Entry["弹性会话连续谱 (Unified Session Continuum)"]
        SOLO["弹性单主控 (Elastic Solo)\n平时 1 个交互式 Lead Agent (零额外噪音)\n复杂跨区任务按需派生 Ephemeral 探针/帮手"]
        TEAM["多角色团队 (Roster Team)\n@coord + 常驻专员 + Task DAG\n同样支持随时派生 Ephemeral 临时探针"]
    end

    subgraph Gov["正交层 1 · 可插拔协作治理策略 (Governance)"]
        AUTO["autonomous (Solo 默认)\nLead 主导读写与汇总 · 临时子 Worker 交付即退役"]
        COOP["cooperative (Team 默认)\n非对抗并行分治 + Task DAG 自动解锁\n无强制红蓝交锁 · 互不重叠目录并发写入"]
        ADV["adversarial (红蓝对抗 · 按需启用)\n@coord 只读裁判 + 强制交审交锁\n独立 @verifier + Fix-on-Review + 5 轮熔断"]
        OPEN["open (自由研讨)\n零写锁门控 · 多视角并行调研与脑暴"]
    end

    subgraph Iso["正交层 2 · 全介质工作区隔离 (Workspace Scope)"]
        RO["readonly\n零拷贝只读探针区"]
        SDIR["scoped_dir (非 Git 一等原语)\n相对子目录隔离 + 层级路径前缀互斥锁\n支持纯普通文件夹与 Git/非 Git 混编"]
        INH["inherit\n共享主工作区 + 路径锁互斥"]
        WT["worktree / external\nGit 分支级 Linked Worktree 或外部目录"]
    end

    subgraph Life["正交层 3 · 生命周期与汇聚唤醒 (Lifecycle & Wake)"]
        EPH["ephemeral (即用即毁 · 20m TTL)\n交付 REPORT/PATCH 后自动退役\n即时释放锁与配额 · 保护未合入工作树"]
        PERS["persistent (常驻待命)\n跨多轮保留上下文 · waiting 态 0 进程"]
        BARRIER["Batch Wake Bridge (扇出收敛屏障)\n同批临时 Worker 全部收敛后一次性唤醒主控"]
    end

    Context --> Entry
    SOLO --> AUTO
    TEAM --> COOP
    TEAM --> ADV
    TEAM --> OPEN
    AUTO --> Iso
    COOP --> Iso
    ADV --> Iso
    OPEN --> Iso
    Iso --> Life
    EPH --> BARRIER
```

---

## 3. 空间拓扑与知识继承体系（Workspace Atlas & Heritage Protocol）

### 3.1 三维正交上下文模型

在 `internal/memory` 底座上，将项目级上下文严格拆分为三个职责正交、互不污染的维度：

| 维度 | 文件路径 | 核心回答的问题 | 磁盘上限 | 首轮注入上限 | 更新与并发机制 |
| --- | --- | --- | --- | --- | --- |
| **空间维度（工作区拓扑图谱）** | `.hive/ATLAS.md` | *“工作区里有什么？边界与入口在哪？”* | `8 KiB`（UTF-8 安全截断） | `4 KiB`（`PromptAtlasExcerpt`） | L0 静态重建 / L1 语义精炼 / 手动编辑；穿透软链原子落盘 |
| **时间维度（跨会话长期记忆）** | `.hive/MEMORY.md` | *“过去沉淀了哪些决策与踩坑红线？”* | `16 KiB`（滚动淘汰） | `6 KiB`（`PromptExcerpt`） | CAS 乐观锁版本号 `hive-memory-version` |
| **角色维度（灵魂与收敛纪律）** | `.hive/roles/<name>.md` | *“当前角色如何行动与何时止损？”* | `6 KiB` | `6 KiB` | 模板自动初始化 + 支持双端编辑器定制 |

### 3.2 `Workspace Atlas` 两级生成引擎与双入口生命周期

为兼顾**瞬时可用性（绝不阻塞建项目弹窗）**与**跨仓语义深度**，采用两级生成引擎与双入口触发闭环：

1. **两级生成引擎（通用、跨语言、兼容非 Git）**：
   - **L0 确定性静态扫描（`BuildL0Atlas`，0 Token，`< 200ms`，纯 Go 并发）**：自动并行扫描项目根及所有直接子目录/子仓，识别多语言工程清单（`go.mod`、`Cargo.toml`、`package.json`、`pyproject.toml`、`requirements.txt`、`pom.xml`、`build.gradle*`、`Package.swift`、`*.xcodeproj`、`Makefile` 等）、Git 分支状态、顶层目录结构、规范与文档入口（`AGENTS.md`、`CLAUDE.md`、`README.md`、`docs/*`）及本地运行环境标记，立即产出结构化拓扑骨架并记录 `atlas.meta.json`。对于无 `.git` 的纯普通文件夹项目，同样忠实索引各功能子目录。
   - **L1 跨仓语义提炼（`atlas.build(deep=true, async=true)`）**：由 `hived` 在后台去重调度（同目录并发请求自动合并），基于 L0 骨架调用默认 CLI 驱动只读抽样，补充“模块间依赖方向、核心接口契约与构建/测试速查”，升级回写 `.hive/ATLAS.md` 并将 `atlas.meta.json` 的 `level` 提升为 `"L1"`。

2. **双入口触发与自动回填闭环**：
   - **入口一：存量项目显式入口**  
     覆盖任意已存在的单仓、多仓或普通文件夹项目：通过 `Hive.app` 左栏项目右键菜单、`⌘K` 命令面板、右栏「🧠 记忆」抽屉顶部 Atlas 卡片，或 Go TUI 项目菜单 / `Ctrl+K` 及 CLI `hive project atlas build [--deep]` / `show` 一键生成、刷新或编辑。
   - **入口二：新建 Worktree 项目时的源项目自动补齐与派生继承**  
     在 `worktree.CreateWorktreeProject` 流水线末尾新增 `atlas_sync` 阶段：
     - **源项目已有 `ATLAS.md`**：派生项目直接软链共享，0 延迟、0 重复计算；
     - **源项目尚无 `ATLAS.md`（存量老项目首次派生）**：同步在源项目生成 L0 骨架（`< 200ms`）并立即软链给派生项目，同时由 `hived` / 桌面端在后台非阻塞触发源项目 L1 深度语义精炼；完成后源项目及当前/未来所有派生 Worktree 自动同步获得 L1 图谱。

### 3.3 派生工作区零污染继承协议（Workspace Heritage Protocol）

由 `internal/worktree/heritage.go`（`ApplyWorkspaceHeritage`）统一执行，确保新派生 Worktree 开箱即用且 **100% 不污染子仓 `git status`**：

1. **知识软链共享与溯源**：
   - 写入 `.hive/origin.json` 记录 `source_project` 与 `created_at`；
   - 将源项目的 `.hive/ATLAS.md` 与 `.hive/MEMORY.md`（缺失时自动初始化空文件防悬空软链）以符号链接映射至派生目录 `.hive/`，且 `WriteAtlas` / `WriteMemory` 写入时自动穿透符号链接更新真实目标，保证软链不断裂、经验双向互通；
   - 复制源项目的 `.hive/roles/*.md` 与 `.hive.toml` 至派生目录。
2. **本地依赖缓存与未跟踪环境文件继承**：
   - 新建 Worktree 项目在 Go TUI 与 Rust GPUI 界面默认勾选 `link_shared = true`，默认共享目录集升级为跨语言通用集合 `[".venv", "venv", "node_modules"]`；
   - `LinkGitIgnoredEnvFiles` 自动探测源仓库中被 Git 忽略（`git check-ignore -q` 验证通过）的本地环境文件（`.env`、`.env.local`、`.env.development`、`.env.test`、`.env.preview`、`.env.prod`、`.env.production`）并建立软链，绝不触碰受 Git 跟踪的模板文件（如 `.env.example`）。
3. **零 Git 污染铁律（Local `info/exclude`）**：
   - 通过 `git rev-parse --git-path info/exclude`（天然兼容普通 `.git/` 目录与 Linked Worktree 的公共 gitdir）幂等写入 `.hive/` 与实际软链的共享缓存目录规则（如 `/.venv`、`/venv`、`/node_modules`，解决 `.gitignore` 尾斜杠目录规则不匹配软链文件的问题），**绝不修改仓库被跟踪的 `.gitignore`**。
4. **Solo 与 Team 双模统一入口 & 容器安全清理**：
   - **Team 无头模式**：`Scheduler.runMemberTurn` 首轮按序注入 `ATLAS (<= 4KiB) + MEMORY (<= 6KiB) + SOUL (<= 6KiB)`；
   - **Solo 原生交互模式**：对多仓外层非 Git 容器目录自动生成轻量 `AGENTS.md`（指向 `.hive/ATLAS.md`、`.hive/MEMORY.md` 及弹性并行分治准则），同时向所有交互终端注入 `HIVE_ATLAS_PATH` 与 `HIVE_GOVERNANCE` 环境变量，使原生 CLI 启动首轮即可感知全局拓扑；
   - **删除容器安全回收**：`CleanupLinkedWorktrees`（Go 与 Rust 双端一致）在删空多仓外层容器时，仅识别并清理 Hive 自动生成的遗产条目（`.hive` 标准元文件、带 Hive 固定标题头的外层 `AGENTS.md` 及伴随 `origin.json` 复制的 `.hive.toml`），严禁误删用户自建文件。

---

## 4. 弹性会话连续谱与即用即毁调度（Elastic Solo & Ephemeral Lifecycle）

### 4.1 复合主控身份（`Session.IsLeadMember`）

消除 `Solo` 与 `Team` 在内核调度权限上的割裂，统一抽象为会话主控判定：

```text
IsLeadMember(session, member) :=
    member.Role == "coordinator"
    OR (session.IsSolo() AND member.CreatedBy == "human" AND !member.IsEphemeral())
```

- **权限释放与纵深防护**：`worker.spawn`、`worker.retire`、`session.plan_update` 统一采用 `requireLeadOrCoordinatorOrHuman` 校验。`Solo` 主智能体既可直接原地读写代码，又可在需要时调用 MCP `hive_worker_spawn` 并发派出子 Worker；同时**严禁下属 Worker 递归二次派生**（保持 `PERMISSION_DENIED` 防无限裂变失控）。
- **平时零侵入**：简单单点任务不触发任何额外子进程或看板打扰，保持与纯净原生 CLI 完全一致的响应速度。

### 4.2 `lifecycle = "ephemeral"` 即用即毁状态机

为 `members` 表及 `worker.add` / `worker.spawn` / `hive_worker_spawn` 新增 `lifecycle`（`"persistent"` | `"ephemeral"`；`Solo` 模式下 `spawn` 默认即为 `"ephemeral"` 并绑定 `20m` TTL）：

1. **交付即自动退役（Auto-Retire on Deliverable）**：当 `ephemeral` Worker 完成本轮无头执行（状态码 `0`）且在本轮内投递了至少一条非静默有效交付帖（`REPORT` / `PATCH` / `DECISION` / `TELEMETRY` / `REVIEW`）且无未答复 `QUESTION` 时，`Scheduler.maybeAutoRetireEphemeral` 自动将其退役（`state = "killed", state_reason = "auto_retired"`），无需主控再多调一次 `hive_worker_retire`。
2. **未合入产出安全保护**：若自动退役目标持有托管 Git Worktree 且存在未提交脏文件或未合入提交，内核绝不强删磁盘，而是将其置为 `hibernated (ephemeral_pending_merge)` 并向看板广播提醒主控审阅合并。
3. **配额槽位与锁即时归还**：`MaxTotalMembers` 配额统计与 `session.member_count` 均排除 `killed` / `retired` 成员，且退役时同步清理该成员占有的路径写锁。单个长会话可连续派生数十批次临时探针而永不耗尽成员上限。

### 4.3 批次汇聚唤醒桥（Batch Wake Bridge / Fan-Out Barrier）

打通 `Solo` 主交互终端（`Hive.app` PTY 与 CLI `hive up`）的 `TerminalBridge` 唤醒通道，并内置扇出收敛屏障：

- **扇出收敛**：当主控单轮并发派生 $K$ 个 `ephemeral` Worker 时，各 Worker 投递非紧急 `REPORT`/`PATCH` 期间不会逐个触发提前打断；`notifySessionLeadIfReady` 将非紧急临时 Worker 汇报统一推迟至 `notifySessionLeadAfterEphemeralSettle`，待 `HasActiveEphemeralWorkers` 归零（整批全部退役收敛）后，向主控终端发送**唯一一次聚合唤醒提示**，令主控一次性调用 `hive_read` 吸收全部结论。
- **紧急直通与防双唤醒**：若任一临时 Worker 发出 `QUESTION`、`SYSTEM_ALERT` 或 `@human` 阻断，立即穿透屏障唤醒；同时通过 `activeWaiters` 追踪避免在阻塞 `board.wait` 期间向交互终端重复注入唤醒文本，并完整保留 Codex 反向唤醒队列通道。

### 4.4 薄控制面、启发式裂变契约与轻量课题会话范式

在 `AGENTS.md` 入口、`BuildCoordBootstrapPrompt` 及桌面端 `@coord` 引导词中固化通用的 **《弹性并行分治准则》** 与 **《有界探索止损准则》**：

- **单点直办**：局部明确任务（单目录且预计检索 `<= 5` 个文件）直接原地完成；
- **跨区只读扇出（Map）**：涉及跨 2 个及以上子仓/独立子目录的未知定位、大日志/长文档排查，主动通过 `hive_worker_spawn(workspace_mode="readonly", lifecycle="ephemeral")` 并发派探针，要求每份 `REPORT` 仅回传带 `path:line` 证据的精简结构化结论，将主控上下文稳控在低熵区间；
- **并行分片落盘（Reduce）**：多模块/多目录互不重叠的修改任务，按 `primary_repo` 或 `scoped_dir` 派生独立 Worker 并行执行；
- **有界探索止损（Bounded Scope Escalation）**：直接因果链跨仓必追，但涉及大规模外围普查、长历史提交考古或超预期重构前，必须通过决策卡（`Ask + Options`）向人类请示范围升级；
- **持久分支工作区 × 轻量课题 Session**：推荐以一个持久分支 Worktree 项目承载整个迭代周期，每个独立课题在同项目下秒开轻量 `Hive Session`——借由共享 `ATLAS.md + MEMORY.md` 实现零冷启动，借由会话边界实现单课题上下文清零。

---

## 5. 正交协作治理与全介质目录隔离（Orthogonal Governance & Non-Git `scoped_dir`）

### 5.1 可插拔治理策略矩阵（`hive_sessions.governance`）

将协作制度从 `mode` 与隐式红蓝假设中解耦为独立的一等属性 `governance`：

| `governance` | 典型定位与默认归属 | 写锁移交与门控规则 | `@coord` / Lead 写权限 | 适用场景 |
| --- | --- | --- | --- | --- |
| **`autonomous`** | `Solo` 会话默认 | 主控主导读写与汇总；无强制红蓝交锁；支持 `scoped_dir` 并发写锁防踩踏 | Lead 可直接读写并调度临时 Worker | 日常单主控开发、跨仓排障、按需扇出探针 |
| **`cooperative`** | `Team` 会话默认（含新内置模板 `multirepo-cooperative`） | 关闭 `enforce_lock_handoff` 与强制 `Fix-on-Review`；依托 Task DAG 与子仓/子目录分片并行推进 | 允许 `@coord` 持锁执行轻量整合收尾 | 80% 常规多模块开发、非 Git 多目录分工、文档/内容协作 |
| **`adversarial`** | 高可靠红蓝双签（如 `fullstack-redblue`） | 强启用单写锁串行移交、独立 `@verifier` 审校、`PATCH` 洁净提交校验与 `Fix-on-Review` | `@coord` 严禁持写锁，严格保持中立裁判 | 核心交易/风控代码、高风险底层架构、安全审计 |
| **`open`** | 自由研讨 / 智囊团 | 无写锁交锁与洁净树阻断，成员自由发帖与交叉评议 | 无锁限制 | 架构方案多视角 PK、并行调研、头脑风暴 |
| **`""`（历史空值）** | 存量老数据库会话向后兼容 | 沿用仓库 `.hive.toml` 中原有 `enforce_lock_handoff` 与门控配置 | 保持历史行为 100% 不变 | 平滑升级既有 `~/.hive/hive.db` 零破坏 |

### 5.2 非 Git 一等工作区 `scoped_dir` 与层级路径作用域锁（Hierarchical Path Lease）

让纯普通文件夹项目（如产品文档、研究资料、多章节写作、数据流水线或 Git/非 Git 混编工程）享有与多 Git 仓同等强度的并发隔离：

1. **新增一等工作区模式 `workspace_mode = "scoped_dir"` + `scope_path`**：
   - `ResolveScopePath(projectRoot, scopePath)` 严格校验并标准化相对子目录路径，硬阻断 `..` 路径越界或逃逸出项目根目录；若子目录尚不存在，由内核自动创建；
   - **非 Git 自动平滑降级**：在非 Git 目录下请求 `workspace_mode = "worktree"` 时，内核不再静默失效退回根目录，而是自动降级为 `scoped_dir` 并分配独立隔离目录 `.hive/workspaces/<session>/<member>`。
2. **层级路径作用域锁（Hierarchical Path Lease）**：
   - 直接复用并泛化既有 `write_leases(session_id, repo_root)` 表，将每个 `scoped_dir` 成员的绝对隔离目录登记为独立租约键；
   - **前缀重叠冲突检测算法（`checkHierarchicalScopeConflictTx`）**：
     - 互不相交的子目录（如 `/proj/part-a` 与 `/proj/part-b`）**零冲突、100% 并行写入**；
     - 相同目录或父子/祖先包含关系（如 `/proj/part-a` 与 `/proj/part-a/sub` 或 `/proj`）在非 `open` 治理模式下立即返回 `LOCK_VIOLATION` 互斥拦截，彻底杜绝并发写覆盖。
3. **Git 与非 Git 混编交付校验自适应**：
   - `gate.ValidateMultiRepoPatchSubmission` 针对成员实际工作目录动态判定：仅当目标路径是 Git 仓库且治理模式要求严格 Git 校验（`adversarial` 或历史严格配置）时校验洁净树与 Commit SHA；在 `cooperative` / `autonomous` / `open` 或非 Git `scoped_dir` 目录上自动豁免 Git 门控，支持零报错并行交付 `PATCH` 与 `REPORT`。

---

## 6. 双端交互形态、协议契约与工程落点索引

### 6.1 双端交互一致性（`Hive.app` Rust GPUI & `hive` Go TUI）

| 交互触点 | Rust GPUI 桌面端 (`Hive.app`) | Go 终端工作台 (`hive` TUI) & CLI |
| --- | --- | --- |
| **Workspace Atlas 管理** | 项目右键菜单、`⌘K` 命令面板、右栏「🧠 记忆」抽屉顶部卡片（展示 `L0`/`L1`/字节数/构建中状态 + 刷新 & 内置编辑器打开 `.hive/ATLAS.md`） | 项目菜单（`Space`）、`Ctrl+K` 命令面板、`modalInfoViewer`（`r` 刷新 / `e` 预览）；CLI `hive project atlas build [--deep]` / `show` |
| **Worktree 建项目继承** | 默认勾选 `link_shared = true`，流式展示 `atlas_sync` 阶段，并在补齐源项目 L0 后后台自动触发 L1 语义精炼 | `openAddProjectModal` 默认 `addProjLinkShared = true`，创建后展示源项目 Atlas 补齐提示并异步触发 L1 |
| **新建 Session 治理选择** | 「弹性单主控 (solo)」卡片 + 非 solo 态展示 3 选 1 **协作治理机制**（`cooperative` / `adversarial` / `open`）并与模板卡片联动（含 `multirepo-cooperative`） | Launchpad 6 项预设涵盖 `cooperative`、`multirepo-cooperative`、`adversarial`、`writing`、`research` 与 `弹性单主控 (solo)`；CLI `hive new --governance` |
| **添加成员与侧栏标识** | 支持 `scoped_dir 子目录隔离` + 相对子目录输入框 + `persistent/ephemeral` 生命周期；左栏成员行展示 `⚡`（即用即毁）与 `📁<子目录>` 微标 | `AddWorker` 支持 `scoped_dir` + 相对子目录输入与 `persistent/ephemeral` 单选；CLI `hive worker add --workspace scoped_dir --scope-path ... --lifecycle ephemeral` |

### 6.2 协议扩展与核心代码落点

- **SQLite 幂等迁移（`internal/store/sqlite.go`）**：
  - `hive_sessions` 新增 `governance TEXT NOT NULL DEFAULT ''`；
  - `members` 新增 `lifecycle TEXT NOT NULL DEFAULT 'persistent'`、`scope_path TEXT NOT NULL DEFAULT ''`，放宽 `workspace_mode`（新增 `scoped_dir`、`external`）、`state`（新增 `retired`）与 `role`（新增 `lead`）CHECK 约束；
  - `board_posts` 放宽 `type` CHECK 约束新增 `'REPORT'`。
- **Daemon RPC & MCP 工具**：
  - RPC 新增 `atlas.read`、`atlas.write`、`atlas.build`（构建前自动执行 `BackfillExistingWorkspaceHeritage` 回填存量 Worktree `.venv`/`.env*` 软链与外层 `AGENTS.md`/`CLAUDE.md`）；`session.create` 新增 `governance` 并在新建会话前自动补齐存量项目缺失的 L0 `ATLAS.md`、外层引导与环境软链；`worker.add` / `worker.spawn` 新增 `lifecycle`、`scope_path` 与同步汇聚参数 `wait` / `wait_timeout_secs`；无头驱动（`agy`/`codex`/`claude`）全面透传 `ExtraDirs`（`--add-dir`）；
  - MCP 工具数由 14 扩充至 16：新增 `hive_atlas_read`、`hive_atlas_build`，`hive_post` 支持 `REPORT`，`hive_worker_spawn` 支持 `lifecycle`、`scope_path`、`scoped_dir` 与 `wait=true` 同步返回 `deliverables`，且 MCP stdio 服务端支持并发派发并行 `tools/call`。
  - L0 扫描增强二级子目录工程栈识别（如 `perf-ios/perf-ios/*.xcodeproj`、`server/package.json`）、本地虚拟环境测试命令（`.venv/bin/pytest`）与 `scripts/*.sh` 测试脚本提取；外层 `AGENTS.md`/`CLAUDE.md` 内置硬性「反温水煮青蛙」熔断阈值与「宿主原生 `invoke_subagent` + `hive_worker_spawn(wait=true)`」双层弹性探针策略。
- **核心源码模块索引**：
  - 领域模型、迁移、路径锁与门控：`internal/config/config.go`、`internal/store/{models,sqlite,sessions,members,leases,board}.go`、`internal/gate/gitcheck.go`
  - Atlas 引擎、模板与 Worktree 继承：`internal/memory/{atlas,templates}.go`、`internal/worktree/{heritage,project_worktree}.go`、`internal/daemon/atlas_handlers.go`
  - 弹性调度、提示词、MCP 与 CLI：`internal/daemon/{protocol,server,scheduler,memory_handlers}.go`、`internal/driver/{driver,agy,codex,claude,prompt}.go`、`internal/mcpserver/server.go`、`cmd/hive/{project,session,worker,runtime}_cmds.go`
  - 双端界面：`internal/tui/{app,modals,workspace}.go`、`desktop/hive-gpui/src/{models,daemon_client}.rs`、`desktop/hive-gpui/src/terminal/pty_session.rs`、`desktop/hive-gpui/src/workspace/{mod,modals,titlebar,right_inspector,left_sidebar}.rs`

### 6.3 自动化验收测试矩阵

| 测试套件 | 核心验证覆盖点 | 状态 |
| --- | --- | --- |
| `internal/memory/atlas_test.go` | 多语言混合 Git 仓与纯非 Git 普通文件夹 L0 扫描速度、二级目录 `Swift/Apple` / `.venv/bin/pytest` / `scripts/*.sh` 识别、8 KiB / 4 KiB UTF-8 安全裁剪、穿透软链更新、`.git/info/exclude` 零脏状态 | PASS (`-race`) |
| `internal/worktree/heritage_test.go` | 新建与存量派生 Worktree 自动反推源项目、回填 `ATLAS.md`/`MEMORY.md`/`.venv`/`venv`/`node_modules`/git-ignored `.env.local`、生成/升级外层 `AGENTS.md` + `CLAUDE.md`（不覆盖用户自建文件）、全部子工作树 `git status` 洁净与容器安全清理 | PASS (`-race`) |
| `internal/store/governance_scoped_test.go` | 纯非 Git 项目并行 disjoint `scoped_dir` 零冲突、父子重叠目录 `ErrLockViolation`、路径越界拦截、`adversarial` vs `cooperative` vs `open` 门控差异 | PASS (`-race`) |
| `internal/daemon/elastic_solo_ephemeral_test.go` | `Solo` 主控派生 `readonly` + `scoped_dir` 临时探针、下属二次 spawn `PERMISSION_DENIED`、`REPORT` 自动退役释放 `MaxTotalMembers` 配额槽位、Batch Wake Bridge 严格仅唤醒主控 1 次 | PASS (`-race`) |
| `internal/mcpserver/server_test.go` | 四层防串台鉴权、并发 MCP `Serve()` 同时派发多个 `hive_worker_spawn(wait=true)` 并行执行、自动退役与同步返回 `deliverables` | PASS (`-race`) |
| `desktop/hive-gpui` 单元测试 | `AtlasDocDto`、`Session.governance`、`Member.lifecycle`/`scope_path`、`CreateWorktreeProjectResult`、4 套内置模板及桌面 UI 渲染与字体策略 | PASS (`release`) |
