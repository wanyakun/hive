package bootstrap

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/wanyakun/hive/internal/config"
)

type InitResult struct {
	RepoRoot     string   `json:"repo_root"`
	CreatedFiles []string `json:"created_files"`
	SkippedFiles []string `json:"skipped_files"`
}

var skillTemplates = map[string]string{
	"hive-status": `---
name: hive-status
description: 查看当前 Hive Session 的全局态势、写锁归属、成员状态与最近留言板动态。
---

# 查看当前 Hive Session 态势

调用 ` + "`hive_status`" + `（或执行 ` + "`hive status`" + `），以精简中文向用户汇报：
1. 当前 Hive Session ID、名称、阶段（phase）与判定（verdict）；
2. 当前代码写锁持有人与主工作树归属；
3. 各成员（@coord / Worker / Verifier / Monitor）实时状态与已读游标；
4. 最近 3–5 条留言板关键动态。
`,
	"hive-spawn": `---
name: hive-spawn
description: 在当前 Hive Session 内按需动态孵化一个新的 Worker / Verifier 成员。
---

# 动态孵化 Hive Worker

当需要将任务切片并行推进，或需要异构红队复审时：
1. 默认不限制成员数与并发数（由 L0 内存/Swap/磁盘护栏自动兜底）；仅当项目 ` + "`.hive.toml`" + ` 显式设置了正数 ` + "`max_total_members`" + ` 时受其约束；
2. 明确为新成员分配 ` + "`readonly`" + ` 或隔离 ` + "`worktree`" + ` 工作区（动态成员严禁直接修改主工作树）；
3. 调用 ` + "`hive_worker_spawn`" + `（或引导人类运行 ` + "`hive worker add`" + `），提供清晰的 ` + "`brief`" + ` 与合理的 ` + "`ttl`" + `；
4. 任务完成后及时调用 ` + "`hive_worker_retire`" + ` 回收临时 Worktree。
`,
	"hive-lock": `---
name: hive-lock
description: 检查当前 Hive Session 的代码写锁状态，或在开发/评审成员间执行防死锁调拨与角色休眠。
---

# 管理当前 Hive Session 写锁与休眠

1. 先调用 ` + "`hive_status`" + ` 确认当前 ` + "`write_lease.owner_member`" + ` 与各成员状态；
2. 若出现写锁粘滞、连续 2 轮乒乓未交锁或某方额度耗尽需要休眠，由 ` + "`@coord`" + ` 调用 ` + "`hive_lock_transfer`" + ` 在 ` + "`worker <-> verifier`" + ` 之间原子调拨写锁（严禁将写锁赋予 ` + "`coord`" + ` 或 ` + "`monitor`" + `）；
3. 若需暂停某个额度紧张的成员，可提示用户执行 ` + "`hive worker pause <name>`" + `（或在 ` + "`hive board`" + ` 中按 ` + "`p`" + ` 键），后续发帖严禁再 ` + "`@mention`" + ` 该成员。
`,
}

// InitRepo creates optional repo-local .hive.toml (and optionally local .agents/skills when withLocalSkills is true).
func InitRepo(repoRoot string, force bool) (*InitResult, error) {
	return InitRepoWithOptions(repoRoot, force, false)
}

// InitRepoWithOptions writes repo-local .hive.toml and optionally local skill templates.
func InitRepoWithOptions(repoRoot string, force bool, withLocalSkills bool) (*InitResult, error) {
	res := &InitResult{RepoRoot: repoRoot}

	writeIfNeeded := func(relPath, content string) error {
		abs := filepath.Join(repoRoot, relPath)
		if !force {
			if _, err := os.Stat(abs); err == nil {
				res.SkippedFiles = append(res.SkippedFiles, relPath)
				return nil
			}
		}
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", filepath.Dir(abs), err)
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", abs, err)
		}
		res.CreatedFiles = append(res.CreatedFiles, relPath)
		return nil
	}

	if err := writeIfNeeded(config.RepoConfigFileName, config.RenderDefaultTOML()); err != nil {
		return nil, err
	}
	if withLocalSkills {
		for _, skillName := range []string{"hive-status", "hive-spawn", "hive-lock"} {
			rel := filepath.Join(".agents", "skills", skillName, "SKILL.md")
			if err := writeIfNeeded(rel, skillTemplates[skillName]); err != nil {
				return nil, err
			}
		}
	}
	return res, nil
}
