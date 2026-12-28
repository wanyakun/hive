# 01 · 前序范式深度复盘与架构取舍

本文系统复盘 `Hive`（`hive`）立项前所对标的三大真实参考范式，提炼各自经受过实战检验的核心精华与工程天花板，作为 `hive` 总体架构设计的直接依据：

1. **实战自研原型**：早期跨异构 AI 文件级 Swarm 原型（跨度约 40 小时、750+ 步长时协作验证）；
2. **闭源标杆参考**：Google Antigravity CLI（`agy`）内置 `/swarm` 模式；
3. **开源工具参考**：[Agent of Empires (`aoe`)](https://github.com/agent-of-empires/agent-of-empires) 终端多 Agent 管理器。

---

## 一、实战复盘：早期文件级异构 Swarm 原型

### 1. 五方角色拓扑与权责分层

这套文件级协作机制通过共享目录 `docs/collab/` 实现了 **OpenAI Codex CLI（GPT 6.3 Astra）** 与 **Antigravity CLI（Gemini）** 跨生态协作，将角色严格拆为五层：

```text
                  ┌──────────────────────────┐
                  │   @human（人类终极闸门）    │
                  │ 只看四段式简报 / 关键拍板   │
                  └────────────▲─────────────┘
                               │ 自然语言对话（浓缩汇报 / 1或2拍板）
                  ┌────────────▼─────────────┐
                  │  @coord（AGY CLI 会话）   │
                  │ 只读协调官 / 守门员 / 调度器 │
                  └─────▲──────────────▲─────┘
       里程碑聚合唤醒/派单 │              │ 里程碑聚合唤醒/派单
          ┌─────────────▼──┐        ┌──▼─────────────┐
          │ @gpt (Codex)   │◄──────►│ @agy (AGY CLI) │
          │ 主刀工程 & 红队  │ 高频直连 │ 红队审计 & 建模 │
          └────────────────┘ 交叉双签 └────────────────┘
                                    ┌────────────────┐
                                    │ @agy-ops (AGY) │
                                    │ 远端只读巡检哨兵 │
                                    └────────────────┘
```

- **`@human`**：项目负责人与真钱/配额终极闸门，从高频技术往返中彻底解放，仅对战略方向、外部额度解冻与实盘开关做拍板。
- **`@coord`**：用户专属协调官与里程碑简报官。**严格只读**（绝不改业务代码、绝不操作 Git、永不持有代码写锁），固定以「结论 → 关键数据 → 共识/分歧 → 是否需要拍板」四段式向 `@human` 汇报。
- **`@gpt`（Codex CLI）与 `@agy`（Antigravity CLI）**：互为主刀与独立红队复审官（Peer Red-Team）。通过主仓 + 独立 `git worktree` 物理隔离并发研究，涉及主仓修改时严格遵守单写者互斥锁。
- **`@agy-ops`**：可选的远端只读监控哨兵，无巡检任务时长期休眠零消耗。

### 2. 控制面与数据面分离的文件总线

- **极小控制面 `state.json`（仅约 `2.3 KB`）**：保存全局递增序号 `seq`、当前阶段 `phase`、唯一写锁归属 `write_lock_owner`、待处理点名列表 `pending_mentions`、以及名册成员的 `last_read_seq` / `last_heartbeat`。所有写操作由 `swarm_board.py` 通过 **`fcntl.flock` 排他文件锁 + 临时文件 `os.replace`** 原子落盘。
- **增量消息流 `board.jsonl` + 分类 Markdown 视图**：`BOARD.md`、`PATCH_LOG.md`、`REVIEWS.md`、`LIVE_MONITOR.md` 供人类随时围观；Agent 仅按各自的 `last_read_seq` 游标增量拉取新帖（单帖超 4,000 字自动截断），完整报告与逐笔账本落盘到外部研究目录并附 SHA-256 指纹。即便留言板累积超 `1.2 MB`（350+ 帖），也不会撑爆上下文窗口。

### 3. 异构 CLI 唤醒机制的实战真相

实战排查（Session Step 187–196 与 `#286`）清晰暴露了两大 CLI 宿主生命周期的根本差异：

| 维度 | Antigravity CLI（`@coord`、`@agy`） | OpenAI Codex CLI（`@gpt`） |
|---|---|---|
| **宿主回调机制** | 原生支持后台任务退出自动注入 `<SYSTEM_MESSAGE>` 触发新一轮模型回合 | **无后台子进程退出唤醒机制**，进程退出后对话停留在输入提示符不会自醒 |
| **当时唤醒方案** | 单次退出版 `board_wait.py`（macOS `kqueue` `KQ_FILTER_VNODE` + `stat` 兜底，等待期间 0 LLM Token） | 持久外部守护脚本 `gpt_watch.py` 每 15s 轮询 `state.json`，命中后调用 `codex queue --thread $CODEX_THREAD_ID --message <固定常量> --resume` |
| **降噪与防注入** | `--agent coord` 支持**里程碑聚合唤醒**，静默过滤心跳与开发碎帖，只在被点名或出现 `REVIEW/TELEMETRY/DECISION` 及门控 `verdict` 时唤醒 | `gpt_watch.py` **绝不把留言板正文拼进命令行**，仅发送硬编码常量提醒词，让 `@gpt` 醒来后自行执行 `read`，彻底杜绝提示词/Shell 注入 |

### 4. `@coord` 展现的五大高阶指挥职能

早期文件级原型的实战证明，协调官绝不是“摘要传话筒”，而是具备领域判断力的只读总监：
1. **预注册冻结 + 异构红蓝逐笔双签**：强制先锁死 `PREREGISTERED_SPEC.json`（SHA-256）并物理封锁 Holdout，红队确认零歧义后才授权唯一一次揭盲，再由异构模型独立逐笔复算（误差 `< 1e-11`）。异构互补先后拦下 XRP 量纲 Bug、`200ms` 栅格伪影、`83¢` 亚式公式偏差、正向冲击买反 `Down`、`0ms` 到单死区以及过半场次提前切场等致命问题。
2. **稀缺资源分段配额与单方锁**：发现 `pmdata.dev` `HEAD` 探测触发 `302` 同样扣 72 额度后，当场立下永久禁 `HEAD` 铁律；对 650 新额度实行 Stage 2A（144）→ Stage 2B（432，留 74 备用）分段解冻，且指定唯一单方单线程拉数、全员只读复用。
3. **分钟级现场排障与故障秒切**：`#278` 首包 429 后 1 分钟脱敏查出 `.env` 存在 4 行同名 Key、`load_key()` 误读第 37 行旧 Key，立即发 `#279` 将执行权切给在线持锁的 `@agy` 破局；夜间 `@agy` 断线近 5 小时自动触发卡顿告警。
4. **独立架构裁判**：`#350` 实测 CLOB WS 无压缩导致双侧 48h 流量达 `18.25 GB` 时，`@coord` 从交易微结构否决了 `@agy` 的“按需动态 `subscribe`”方案（`484ms` RTT 会丢首穿并毁掉前 3 秒盘口历史特征），拍板「单侧 `Up` 常驻 + `1-p` 精确补集还原 `Down` 20 档 + 15 小时高波连跑（`~3.3 GB`）」。
5. **弹性单角色零消耗休眠**：`#348` 当 `@gpt` Weekly 额度濒临耗尽时，通过「停 `gpt_watch.py` + 严禁 `--mention gpt` + 原子切锁给 `@agy`」实现 `@gpt` 100% 零唤醒休眠，团队无缝降级为 `@coord + @agy` 推进。

### 5. 暴露的退化痛点与 `17cc596` 四项制度进化

在主仓开发 `paper_v5` 阶段（`#336`–`#347`），团队曾短暂退化为「`@agy` 连续 4 轮精准定位 15～60 行 Bug，但每次写说明书踢回给 `@gpt` 改」的乒乓传球。根因有三：① `@gpt` 发 `PATCH` 漏交写锁；② 代码停留在脏工作树未打本地 Commit；③ 旧版 `swarm_board.py` 禁掉了 `@coord` 调锁权限。

随后在 Commit `17cc596` 固化为 4 条 CLI 级硬门控：
1. **强制交审即交锁**：发 `PATCH`（或 `REVIEW` + `CHANGES_REQUESTED`）点名对方开发者时，未同步 `--lock-to <对方>` 直接报错拒发（单角色休眠仅点名 `coord` 时放行 `keep`）；
2. **交棒前必打本地 Commit**：发 `PATCH` 必须携带有效 `--commit <SHA>` 且 `src/`、`tests/` 零未提交脏改动；
3. **`Fix-on-Review` 硬触发线**：局部 Bug/公式/测试缺口 `<= 100` 行或同一任务被打回满 2 轮，持锁评审方必须当场直接修完并 Commit 交回；
4. **`@coord` 防死锁写锁调度权**：允许 `@coord` 在 `gpt <-> agy` 间调拨写锁，但仍硬性封死 `--lock-to coord`。

### 6. 纯扁平文件模式的四道硬天花板

虽然治理机制非常成熟，但将其产品化为通用 CLI 时，纯文件协议暴露了 4 个结构性瓶颈：
1. **无法自动孵化或复活 Worker**：缺进程编排层，Worker 崩溃或需要临时加人分片赛马时，`@coord` 只能求人类去手动开终端粘 Prompt；
2. **唤醒胶水脆弱且侵入业务仓**：每个项目要复制 `swarm_board.py`、`board_wait.py`、`gpt_watch.py` 进仓库，脚本异常退出或漏传 `--agent` 即静默断联；
3. **无进程租约绑定（崩溃即死锁）**：`flock` 仅保护写入瞬间，无法感知持锁进程已 `SIGKILL` 死亡；
4. **Shell 拼接易发转义事故**：Agent 在终端里手拼 `--body "..."` 极易因 Markdown 反引号（如 `` `de48070` ``）触发 `zsh` 命令替换报错（实战 Step 67 曾真实触发）。

---

## 二、参照系二：Antigravity CLI（`agy`）原生 `/swarm` 模式剖析

### 核心精华（`hive` 必须继承并复刻）
1. **四类清晰的一等角色**：`Coordinator`（主控导演）、`Worker`（并行切片执行者）、`Verifier`（独立对抗验收官）、`Monitor`（防卡死巡检员）。
2. **极简高效的生命周期状态机与编排原语**：
   - 成员状态分为 `waiting`（在板上零成本休眠）、`working`（执行当前 Turn）、`stopped`（重启后卸载，被点名即自动复活恢复上下文）、`killed`（永久销毁并清理独立工作区）；
   - 一等工具原语支持 `add`（含 `brief`、`model`、`fork` 派生上下文、`workspace: inherit|share|branch`、`tasks` 分片批量创建）、`status`、`model`（额度耗尽原地热切模型且不丢历史）、`kill`。
3. **Overview 结构化视图（`plan.json`）与 `swarm_monitor` 防卡死协议**：
   - Coordinator 维护极简 `plan.json`（总目标 `goal`、成员职责 `tasks`、按交付结果分组的 `threads`），前端据此自动渲染全局进度；
   - `swarm_monitor` 定时检查是否出现“除自己外全员 `waiting/stopped` 且任务未 `[done]`”（如结果发帖漏写 `@coordinator`、某次 `@mention` 未获响应、成员间循环等待），仅用一条精确引用 `#seq` 的点名帖破除死锁，且带防刷屏退避与空闲自动休眠机制。
4. **最受人类欢迎的终端交互范式**：
   - 启动即直接与 **Coordinator** 对话；
   - 按 **`Alt+S` / `/swarm board`** 一键切入干净的全景 Swarm Board，实时查看 Overview、共享留言板与各成员（Worker / Verifier / Monitor）的状态与轨迹；
   - 在输入框里直接敲 **`@verifier <指令>`** 即可随时对特定子角色精准转向，无需切换终端窗口。

### 核心局限（为什么需要自研 `hive`）
- **生态封闭**：只能调度 Antigravity 宿主内部会话，无法把 OpenAI `codex`、`claude` 等异构 CLI 编入同一个 Swarm 团队做跨模型红蓝对抗；
- **缺少领域治理硬门控**：无单写者租约锁、无 `PATCH` 前置 Git 洁净提交校验、无 `Fix-on-Review` 强制流转与单角色配额休眠策略。

---

## 三、参照系三：Agent of Empires（`aoe`）剖析

### 值得吸收的底层工程骨架
- **多 Agent 宿主抽象与注册表**：用统一配置文件管理 `codex`、`claude`、`gemini`、`agy` 等不同 CLI 工具的启动命令与恢复参数；
- **本地常驻 Daemon + 分层配置**：全局配置 + Profile + 项目级 `.toml` 覆盖；
- **自动化 `git worktree` 生命周期联动**：创建会话时自动开新分支与隔离目录，删除会话时联动检查并清理 Worktree；
- **死会话自动复活（Revive on Send）与向 ACP 协议演进**：`aoe` 后期新增的 `aoe acp` 证明了行业共识——基于 **Agent Client Protocol（结构化 JSON-RPC stdio）** 管理 Worker，远比刮终端字符流可靠（支持结构化 `prompt / approve / cancel / tail / switch-agent`）。

### 坚决抛弃的架构糟粕
- **`tmux` 伪终端套娃与 Live Mode**：`aoe` 初代把交互式 Agent TUI 塞进隐藏 `tmux` 窗格，再用 `tmux pipe-pane` 抓原始 ANSI 字节流模拟虚拟终端（`vt_live`）并强行拼进外层 Ratatui 盒框界面。这种「TUI 套 TUI」必然导致边框重叠、折行错乱、快捷键打架（`Ctrl+b d`）、正则猜状态脆弱，以及 10 个常驻 TUI 进程白占内存。
- **缺少 Coordinator 主对话轴心**：`aoe` 把多会话平铺成监控墙，逼着人类频繁进 Live Mode 充当人肉复制粘贴协调员；且叠加了 `sounds`、`theme`、`cityhall` 等大量与核心编排无关的臃肿外围命令。

---

## 四、三套参照系横向对比与 `hive` 演进定位

| 评估维度 | 早期文件级原型 | Antigravity 原生 `/swarm` | `aoe` (Agent of Empires) | **`Hive` (`hive` 目标架构)** |
|---|---|---|---|---|
| **异构模型协作** | 支持（人工胶水接入 `agy`+`codex`） | 仅同宿主 `agy` | 支持多 CLI | **原生异构无头驱动（`agy` + `codex` + 扩展）** |
| **执行底座** | 手工开多窗口 + 轮询脚本 | 宿主内嵌进程 | 常驻 `tmux` PTY + 后期补 `acp` | **本地微内核 `hived` + 按需无头 Turn（零 `tmux`）** |
| **通信与状态存储** | `state.json` + `board.jsonl` + `flock` | 宿主内部黑板 | Daemon + PTY 抓屏 / ACP 流 | **SQLite (WAL) + Unix Domain Socket 事件总线 + MCP** |
| **Worker 孵化能力** | 仅人工手动开窗 | AI 自动 `add/model/kill` | 偏人工 `aoe add` + Worktree | **人类手动（含中途 `adopt`）+ `@coord` 受控自动孵化** |
| **防死锁与治理门控** | **极强（单写锁/洁净提交/双签/Fix-on-Review）** | `swarm_monitor` 巡检，无写锁门控 | 无业务治理语义 | **PID 租约写锁 + Git 硬门控 + L0/L1 `@monitor` 双保险** |
| **人类交互体验** | 单窗口找 `@coord` + 手动查文件 | **主对话 + `Alt+S` 全景 Board + `@member` 转向** | 丑陋套娃 TUI + Live Mode | **类 `agy` 结构化事件 TUI（零 PTY 套娃）+ 无头 CLI** |
| **空闲资源开销** | 监听进程常驻，多窗口 TUI 占内存 | 零 Token 休眠 | 多个常驻 `tmux` + Agent TUI | **`waiting` = 0 进程、0 内存、0 Token** |
