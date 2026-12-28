# 08 · 多仓库复合项目与跨仓 Session 组织架构设计

> 状态：**架构方案待确认（已验证本机 CLI 多目录原生能力）**  
> 适用范围：`hived` 守护进程 + 终端 TUI (`hive`) + 原生桌面端 (`Hive.app`)

---

## 一、核心痛点：为什么“会话绑死在单一工作树”在全栈多仓场景下极其难用？

真实业务项目往往不是单个 Git 仓库，而是由多个独立仓库协同构成（例如：2 个 Python 后端 + Android 端 + iOS 端 + Web 前端 + uni-app 端，共 6 个独立仓库）。

传统桌面工具将领域模型写死为 `项目组 -> 单 Git 仓库 -> 强制 Worktree -> 会话`，导致两个无解的痛点：
1. **被迫创建“假父目录”**：把多个仓库手工塞进一个非 Git 外层目录才能在一个会话里跨端协作，结果右侧 Git 面板因外层不是仓库而直接失效，无法统一查看各端分支、脏文件与 Push 状态；
2. **或者会话碎片化**：在 6 个独立单仓项目里分别开 6 个会话，改一个全栈接口字段要在 6 个窗口之间人工复制粘贴上下文，丧失多智能体协同价值。

---

## 二、Hive 的四层原生多仓领域模型（兼容单仓极简 + 原生支持多仓复合）

**核心原则**：「项目组」管业务归类，**「项目 (Project)」本身原生支持由 `1..N` 个文件夹/Git 仓库组成**；**`Hive Session` 建立在「项目」之上，而非绑死在单一 Worktree 上**。

```text
L0 项目组 (ProjectGroup · 可选归类，如「核心产品」「平台研发」)
 └── L1 项目 (Project · 包含 1..N 个 Root 目录/Git 仓库)
      ├── [单仓模式 roots.len() == 1] 零额外心智负担，与当前体验完全一致
      └── [多仓复合模式 roots.len() >= 2] 例：「acme-fullstack」
           ├── api-gateway      (Python 后端 1 · primary)
           ├── media-engine     (Python 后端 2)
           ├── mobile-android   (Android 端)
           ├── mobile-ios       (iOS 端)
           ├── web-portal       (H5 前端)
           └── mini-app         (小程序/跨端)
           └── L2 Hive Session (如「feat-v2-联调」，可勾选本次涉及的子仓库，0 强制建 Worktree)
                └── L3 团队角色 (@coord / @py-backend / @ios-dev / @android-dev / @fe-dev)
```

### 1. L1 项目（`Project`）：单仓与多仓无缝升级
- **单目录添加**：照常「+ 添加文件夹」即创建单仓项目，零多余层级。
- **单仓一键升级多仓**：任意项目右键 **「+ 添加关联仓库/文件夹到此项目…」**，或在新建项目时直接多选多个目录并起一个业务项目名（如 `acme-fullstack`）。
- **主目录标记 (`primary`)**：默认第 1 个仓库为主目录，可随时切换，决定 `cwd` 与默认上下文。

### 2. L2 Hive Session：建立在项目之上，Worktree 彻底可选
- **模式 A（默认 · 0 强制 Worktree）**：直接在各子仓库当前目录与分支上创建跨仓 Session，不额外复制目录、不打断你当前的 IDE/Xcode/Android Studio 工程路径。
- **模式 B（按需可选 · 勾选子仓联动分支/Worktree）**：仅当你做大版本隔离并行开发时，可在新建 Session 弹窗里勾选需要隔离的那几个仓库，一键为它们批量创建同名特性分支或受管联动 Worktree，未勾选仓库保持原目录只读参考。

### 3. L3 团队角色与底层 CLI `--add-dir` 原生打通（已实测验证）
我们已在当前机器实测验证，三大主力 CLI **原生支持多目录工作区参数**：
- **Antigravity (`agy`)**：`--add-dir <dir>`（可重复传入多个仓库目录）
- **Codex (`codex`)**：`-C <primary_dir> --add-dir <dir2> --add-dir <dir3>...`（沙盒内原生支持多目录读写）
- **Claude Code (`claude`)**：`--add-dir <dir2> <dir3>...`（自动加载各仓规则并授权跨仓读写）

基于此，Hive 的多角色分工自然分为两种：
- **全栈/协调官角色（如 `@coord`）**：主工作目录为项目 `primary` 目录，其余所有关联仓库自动通过 `--add-dir` 注入，一个原生智能体会话即可同时读两个 Python 后端并统筹移动端与前端。
- **按端专员角色（如 `@py-dev`、`@ios-dev`、`@android-dev`）**：创建角色时可选**「主责仓库 (Primary Repo)」**（其余仓库作为只读上下文参考），既能看全栈协议，又不会越界误改其他端代码。
- **按仓库粒度的写锁 (`WriteLease` per `repo_root`)**：写锁从“全 Session 一把大锁”演进为“按具体 `repo_root` 独立持锁”——`@ios-dev` 改 `mobile-ios` 与 `@py-dev` 改 `media-engine` **真正零锁冲突并行执行**，仅在两个角色同时写同一个仓库时才互斥流转。

---

## 三、界面与终端同构体验设计

| 模块 | 单仓项目 (`roots == 1`) | 多仓复合项目 (`roots >= 2`) |
| --- | --- | --- |
| **左栏项目树** | 项目名 + Session + 角色 | 项目名（带仓库数角标 `6 仓`）+ 可折叠「关联仓库清单」微行 + Session + 角色（角色副标题标注其主责仓库） |
| **右栏文件树 (`Explorer`)** | 单根文件树 | **多根文件树 (Multi-root Tree)**：顶层并列展开全部关联仓库，各自右侧显示当前分支与脏文件圆点；`⌘P` 快速找文件自动跨全部关联仓库检索并带仓库前缀 |
| **右栏源码控制 (`Source Control`)** | 单仓变更与提交 | **按子仓库分组的折叠卡片**：每个仓库独立显示 `⎇ branch ↑ahead ↓behind`、独立 `Stage / Unstage / Commit / Pull / Push` 与最近提交历史，彻底告别“假父目录无 Git 状态” |
| **中列新建终端 (`+ Shell`)** | 直接在项目目录打开 | 默认在当前角色主责仓库打开，点击 `+` 下拉或右键任意子仓库可一键切目标仓库目录开终端 |
| **终端 TUI (`hive`)** | 完全一致 | 与桌面端共享 `<HIVE_HOME>` 下的复合项目元数据，CLI 与 TUI 同等支持跨仓 `--add-dir` 调度与多仓写锁 |

---

## 四、分阶段落地路径（待确认后立即实施）

1. **阶段 M1（数据与守护进程底座）**：在 `hived` SQLite `sessions` / `session_roots` 表与 `projects.json` 中支持 `roots: []ProjectRoot`、`member.primary_root`、按 `repo_root` 粒度的 `WriteLease` 以及 `agy`/`codex`/`claude` 驱动自动拼装 `--add-dir`；
2. **阶段 M2（桌面端多仓 UI 闭环）**：左栏支持创建/编辑多仓复合项目与追加关联目录；右栏 `Explorer` 升级为多根文件树、`Source Control` 升级为分仓库分组 Git 控制；
3. **阶段 M3（终端 TUI 同步对齐）**：`hive` 终端工作台与 `hive session create --add-dir` 同步接入同一套多仓模型。
