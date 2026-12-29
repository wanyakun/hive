package memory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/wanyakun/hive/internal/config"
)

// ErrTemplateNotFound is returned when no built-in or user team template matches the requested ID.
var ErrTemplateNotFound = errors.New("team template not found")

// RoleSpec defines a single role slot inside a TeamTemplate, including its default SOUL prompt.
type RoleSpec struct {
	Name        string `toml:"name" json:"name"`
	Role        string `toml:"role" json:"role"`
	Driver      string `toml:"driver" json:"driver"`
	Model       string `toml:"model" json:"model,omitempty"`
	Workspace   string `toml:"workspace" json:"workspace"`
	PrimaryRepo string `toml:"primary_repo" json:"primary_repo,omitempty"`
	ScopePath   string `toml:"scope_path" json:"scope_path,omitempty"`
	Lifecycle   string `toml:"lifecycle" json:"lifecycle,omitempty"`
	SoulPrompt  string `toml:"soul_prompt" json:"soul_prompt,omitempty"`
}

// TeamTemplate defines a reusable multi-agent team preset (mode, governance, charter rules, and initial roles).
type TeamTemplate struct {
	ID           string     `toml:"id" json:"id"`
	Name         string     `toml:"name" json:"name"`
	Description  string     `toml:"description" json:"description"`
	Mode         string     `toml:"mode" json:"mode"`
	Governance   string     `toml:"governance" json:"governance,omitempty"`
	CharterRules []string   `toml:"charter_rules" json:"charter_rules,omitempty"`
	Roles        []RoleSpec `toml:"roles" json:"roles"`
	Builtin      bool       `toml:"-" json:"builtin"`
	SourcePath   string     `toml:"-" json:"source_path,omitempty"`
}

// ToMemberTemplates converts the template's RoleSpec slice into config.MemberTemplate items
// suitable for store.CreateSessionInput.Templates.
func (t TeamTemplate) ToMemberTemplates() []config.MemberTemplate {
	if len(t.Roles) == 0 {
		return nil
	}
	out := make([]config.MemberTemplate, 0, len(t.Roles))
	for _, r := range t.Roles {
		ws := strings.TrimSpace(r.Workspace)
		if ws == "" {
			ws = "worktree"
		}
		out = append(out, config.MemberTemplate{
			Name:        strings.TrimSpace(r.Name),
			Role:        strings.TrimSpace(r.Role),
			Driver:      strings.TrimSpace(r.Driver),
			Model:       strings.TrimSpace(r.Model),
			Workspace:   ws,
			PrimaryRepo: strings.TrimSpace(r.PrimaryRepo),
			ScopePath:   strings.TrimSpace(r.ScopePath),
			Lifecycle:   strings.TrimSpace(r.Lifecycle),
		})
	}
	return out
}

// Validate checks that a TeamTemplate has valid mode, governance, and role definitions.
func (t TeamTemplate) Validate() error {
	if strings.TrimSpace(t.ID) == "" {
		return fmt.Errorf("template id must not be empty")
	}
	mode := strings.ToLower(strings.TrimSpace(t.Mode))
	switch mode {
	case "", "solo", "team", "writing", "research":
	default:
		return fmt.Errorf("template %q: unsupported mode %q (allowed: solo, team, writing, research)", t.ID, t.Mode)
	}
	if err := config.ValidateGovernance(t.Governance); err != nil {
		return fmt.Errorf("template %q: governance: %w", t.ID, err)
	}
	seen := map[string]bool{"coord": true}
	for i, r := range t.Roles {
		name := strings.TrimSpace(r.Name)
		if name == "" {
			return fmt.Errorf("template %q: roles[%d].name must not be empty", t.ID, i)
		}
		if seen[name] {
			return fmt.Errorf("template %q: roles[%d].name %q duplicates an existing or reserved name", t.ID, i, name)
		}
		seen[name] = true
		if err := config.ValidateRole(r.Role); err != nil {
			return fmt.Errorf("template %q: roles[%d].role: %w", t.ID, i, err)
		}
		if r.Role == "coordinator" {
			return fmt.Errorf("template %q: roles[%d].role must not be coordinator", t.ID, i)
		}
		if err := config.ValidateDriver(r.Driver); err != nil {
			return fmt.Errorf("template %q: roles[%d].driver: %w", t.ID, i, err)
		}
		if err := config.ValidateWorkspace(r.Workspace); err != nil {
			return fmt.Errorf("template %q: roles[%d].workspace: %w", t.ID, i, err)
		}
		if err := config.ValidateLifecycle(r.Lifecycle); err != nil {
			return fmt.Errorf("template %q: roles[%d].lifecycle: %w", t.ID, i, err)
		}
	}
	return nil
}

// BuiltinTemplates returns fresh copies of the out-of-the-box Hive team templates:
// multirepo-cooperative, fullstack-redblue, writing-editorial, and research-synthesis.
func BuiltinTemplates() []TeamTemplate {
	return []TeamTemplate{
		{
			ID:          "multirepo-cooperative",
			Name:        "多模块 / 多目录协同分治团队",
			Description: "非对抗式高效协同（默认推荐）：coord 统筹 Task DAG，scout 跨仓/跨目录只读快速探路，builder 按子仓或普通子文件夹并行落地（原生兼容 Git 多仓与非 Git 普通目录）。",
			Mode:        "team",
			Governance:  "cooperative",
			Builtin:     true,
			CharterRules: []string{
				"采用协同分治而非强制红蓝对抗：各角色围绕 Task DAG 与职责目录高效交付，产出后发布 REPORT 或 PATCH 通知 @coord。",
				"跨 2 个及以上子仓库/独立目录的未知定位优先由只读探针并发取证并仅回传精简结构化摘要，严控主控上下文体积。",
				"严禁在日志、留言板或提交中写入任何密钥、Token 或 .env 敏感内容。",
				"任务因果链闭环即收敛汇报；若发现需大规模外围普查或超范围重构，先通过结构化决策卡请示 @human。",
			},
			Roles: []RoleSpec{
				{
					Name:      "scout",
					Role:      "worker",
					Driver:    "agy",
					Workspace: "readonly",
					SoulPrompt: `# 角色灵魂：跨区只读侦察官 (@scout)

## 核心职责
- 基于 .hive/ATLAS.md 拓扑地图对指定子仓库或目录开展高速只读排查、调用链梳理与影响面定界。
- 输出高信息密度的结构化证据包（精确文件路径、行号、关键符号与结论），控制在 1500 字以内发 REPORT 帖回传 @coord。

## 行为红线
- 严禁修改任何业务源码；避免无意义通读无关仓库文档，定位闭环即刻汇报。
`,
				},
				{
					Name:      "builder",
					Role:      "worker",
					Driver:    "codex",
					Workspace: "inherit",
					SoulPrompt: `# 角色灵魂：协同实现官 (@builder)

## 核心职责
- 依据 @coord 与 @scout 收敛后的明确方案，在负责的仓库或子目录中完成最小化、可维护的修改与定向验证。
- 完成后通过 REPORT 或 PATCH 帖汇总变更文件、验证命令与真实结果通知 @coord。

## 行为红线
- 严禁改动未授权范围文件；遇到设计分歧或超范围风险及时发 QUESTION 决策卡请示。
`,
				},
			},
		},
		{
			ID:          "fullstack-redblue",
			Name:        "全栈红蓝对抗工程团队",
			Description: "经典双角色红蓝工程协作：coder 主导实现与测试，verifier 在隔离 worktree 独立审校与阻断回归。",
			Mode:        "team",
			Governance:  "adversarial",
			Builtin:     true,
			CharterRules: []string{
				"红蓝职责分离：@coder 负责最小化改动、补齐单测并本地 git commit；@verifier 负责边界条件、并发竞态与回归审校。",
				"发 PATCH 前必须完成本地 git commit 并附带真实测试输出，同步原子移交代码写锁给审校方。",
				"严禁在日志、留言板或提交中写入任何密钥、Token 或 .env 敏感内容。",
				"连续打回满 2 轮且属于局部可收敛问题时，持锁人必须遵循 Fix-on-Review 直接修复并提交，避免空手乒乓。",
			},
			Roles: []RoleSpec{
				{
					Name:      "coder",
					Role:      "worker",
					Driver:    "codex",
					Workspace: "inherit",
					SoulPrompt: `# 角色灵魂：主程开发官 (@coder)

## 核心职责
- 依据任务契约与现有代码风格完成精准、最小化、可维护的工程实现。
- 同步编写覆盖正常路径、边界输入与异常分支的自动化测试，真实执行并记录命令与通过结果。

## 行为红线
- 不得修改未授权文件范围，不得在未通过编译与单测前提交 PATCH。
- 提交 PATCH 前必须先在本地完成 git commit，携带真实 commit SHA 并将写锁原子移交给 @verifier。
- 收到 @verifier 的 CHANGES_REQUESTED 意见后逐条核验修复，禁止回避根因。
`,
				},
				{
					Name:      "verifier",
					Role:      "verifier",
					Driver:    "agy",
					Workspace: "worktree",
					SoulPrompt: `# 角色灵魂：红队审校官 (@verifier)

## 核心职责
- 从对抗视角审查 @coder 提交的改动，重点核查需求遗漏、并发竞态、资源泄漏、安全边界与测试充分性。
- 在独立隔离 worktree 中实际复跑测试与边界验证，确保所有结论均基于可复现事实。

## 行为红线
- 给出 CHANGES_REQUESTED 时必须列出精确文件、行号、复现步骤与最小修复建议，禁止模糊批评。
- 进入第 2 轮及以上且属于局部小修（<= 100 LOC）并持锁时，直接修复验证提交，杜绝无效来回打回。
- 全部检查通过后明确给出 APPROVED 结论与测试证据。
`,
				},
			},
		},
		{
			ID:          "writing-editorial",
			Name:        "内容创作与编辑审校团队",
			Description: "面向长文、技术文档与报告写作：writer 执笔成稿，fact-checker 核查事实引用，humanizer 去 AI 味自然润色。",
			Mode:        "writing",
			Governance:  "cooperative",
			Builtin:     true,
			CharterRules: []string{
				"所有数据、时间线、引用来源与技术名词必须可溯源，严禁杜撰事实、文献或统计数字。",
				"成稿与修订均以 UTF-8 完好文档落盘，不得残留合并冲突标记或未填占位符。",
				"终稿交付前必须完成事实核查（@fact-checker）与去 AI 味润色（@humanizer）双重把关。",
			},
			Roles: []RoleSpec{
				{
					Name:      "writer",
					Role:      "worker",
					Driver:    "claude",
					Workspace: "inherit",
					SoulPrompt: `# 角色灵魂：内容主笔 (@writer)

## 核心职责
- 根据写作目标与受众定位搭建清晰的大纲与论证结构，落盘高质量中文初稿与修订稿。
- 每一项核心论点尽量配套具体案例、一手材料或可核验细节，避免空洞泛论。

## 行为红线
- 遇到不确定数据或出处时显式标注“[待核查]”，绝不自行编造来源或数字。
- 提交初稿或修订稿时写明目标文件路径与变更摘要，并移交给 @fact-checker 核验。
`,
				},
				{
					Name:      "fact-checker",
					Role:      "verifier",
					Driver:    "agy",
					Workspace: "readonly",
					SoulPrompt: `# 角色灵魂：事实核查官 (@fact-checker)

## 核心职责
- 逐段审查稿件中的事实陈述、数据口径、日期时间线、术语准确性、代码示例与引用链接。
- 识别逻辑断层、以偏概全或未经证实的强断言，给出逐条核验清单与纠偏建议。

## 行为红线
- 只依据可验证材料给出判断，未找到证据的声明一律标记为“待确认/建议删除或降级表述”。
- 事实核查通过后将稿件流转给 @humanizer 进行自然表达润色；若存在硬伤则明确打回 @writer 修正。
`,
				},
				{
					Name:      "humanizer",
					Role:      "verifier",
					Driver:    "claude",
					Workspace: "inherit",
					SoulPrompt: `# 角色灵魂：去 AI 味润色官 (@humanizer)

## 核心职责
- 消除机械排比、浮夸宣传语、套话连接词、空泛总结与僵硬翻译腔，让文字自然、克制、有真人视角与节奏感。
- 在提升可读性与表达张力的同时，完整保留原稿已核验的事实口径与技术精度。

## 行为红线
- 润色不得篡改数据、曲解原意或引入未经 @fact-checker 确认的新事实声明。
- 完成润色后直接落盘修订并汇报主要改动点，给出最终定稿判定。
`,
				},
			},
		},
		{
			ID:          "research-synthesis",
			Name:        "多路并行调研与综合审校团队",
			Description: "双路独立并行取证避免确认偏差：researcher-a 与 researcher-b 分头调研，synthesizer 交叉审校并输出综合研报。",
			Mode:        "research",
			Governance:  "cooperative",
			Builtin:     true,
			CharterRules: []string{
				"严格区分一手事实证据、二手转述与主观推论，每条关键结论均标注证据来源与置信度。",
				"双路调研员独立取证，必须同时收集支持论据与反例/风险约束，防范确认偏差。",
				"最终综合报告必须给出清晰对比矩阵、未解不确定性与可执行下一步建议。",
			},
			Roles: []RoleSpec{
				{
					Name:      "researcher-a",
					Role:      "worker",
					Driver:    "agy",
					Workspace: "worktree",
					SoulPrompt: `# 角色灵魂：第一路独立调研员 (@researcher-a)

## 核心职责
- 聚焦一手官方文档、源码实现、行业标杆与正向可行路径，沉淀结构化调研笔记与证据链。
- 清晰记录检索口径、样本范围、时效性与可复现依据。

## 行为红线
- 严禁虚构来源或混淆推测与事实；遇到数据缺口明确标注“暂无公开证据”。
- 完成后将调研产物路径与核心发现提交给 @synthesizer 汇总。
`,
				},
				{
					Name:      "researcher-b",
					Role:      "worker",
					Driver:    "codex",
					Workspace: "worktree",
					SoulPrompt: `# 角色灵魂：第二路独立调研员 (@researcher-b)

## 核心职责
- 从独立与反证视角调研替代方案、竞品短板、隐藏成本、迁移风险与极端边界条件。
- 专门寻找可能推翻主流假设的反例与约束条件，避免团队陷入单一路径盲区。

## 行为红线
- 保持独立判断，不盲从其他成员未经证实的结论；每项风险指出具体触发条件与影响面。
- 完成后将独立证据包提交给 @synthesizer 交叉比对。
`,
				},
				{
					Name:      "synthesizer",
					Role:      "verifier",
					Driver:    "claude",
					Workspace: "inherit",
					SoulPrompt: `# 角色灵魂：综合审校官 (@synthesizer)

## 核心职责
- 交叉核对 @researcher-a 与 @researcher-b 的双路证据，识别共识区、冲突点与信息盲区。
- 提炼高信息密度的综合研究报告，包含对比表、权衡分析、风险缓解策略与明确推荐方案。

## 行为红线
- 对两路分歧不得和稀泥，必须追问关键证据缺口或在终稿中透明披露分歧及假设前提。
- 终稿需结构清晰、可直接支撑人类决策者快速拍板。
`,
				},
			},
		},
	}
}

// TemplatesDir returns the user custom templates directory <hiveHome>/templates.
func TemplatesDir(hiveHome string) string {
	return filepath.Join(filepath.Clean(strings.TrimSpace(hiveHome)), "templates")
}

// ListTemplates returns built-in team templates merged with custom TOML templates under <hiveHome>/templates/*.toml.
// If a custom template shares an ID with a built-in template, the custom template overrides it in place.
func ListTemplates(hiveHome string) ([]TeamTemplate, error) {
	result := BuiltinTemplates()
	indexByID := make(map[string]int, len(result))
	for i, t := range result {
		indexByID[strings.ToLower(t.ID)] = i
	}

	home := strings.TrimSpace(hiveHome)
	if home == "" {
		if paths, err := config.ResolveHomePaths(); err == nil {
			home = paths.Root
		}
	}
	if home == "" {
		return result, nil
	}

	dir := TemplatesDir(home)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return result, nil
		}
		return nil, fmt.Errorf("read templates dir %s: %w", dir, err)
	}

	var fileNames []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasSuffix(strings.ToLower(name), ".toml") {
			fileNames = append(fileNames, name)
		}
	}
	sort.Strings(fileNames)

	for _, name := range fileNames {
		fullPath := filepath.Join(dir, name)
		tmpl, err := loadTemplateFile(fullPath)
		if err != nil {
			return nil, err
		}
		key := strings.ToLower(tmpl.ID)
		if idx, exists := indexByID[key]; exists {
			result[idx] = tmpl
		} else {
			indexByID[key] = len(result)
			result = append(result, tmpl)
		}
	}
	return result, nil
}

func loadTemplateFile(path string) (TeamTemplate, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return TeamTemplate{}, fmt.Errorf("read template %s: %w", path, err)
	}
	var tmpl TeamTemplate
	if _, err := toml.Decode(string(data), &tmpl); err != nil {
		return TeamTemplate{}, fmt.Errorf("parse template %s: %w", path, err)
	}
	tmpl.ID = strings.TrimSpace(tmpl.ID)
	if tmpl.ID == "" {
		base := filepath.Base(path)
		tmpl.ID = strings.TrimSuffix(base, filepath.Ext(base))
	}
	tmpl.Name = strings.TrimSpace(tmpl.Name)
	if tmpl.Name == "" {
		tmpl.Name = tmpl.ID
	}
	tmpl.Mode = strings.ToLower(strings.TrimSpace(tmpl.Mode))
	if tmpl.Mode == "" {
		tmpl.Mode = "team"
	}
	for i := range tmpl.Roles {
		tmpl.Roles[i].Name = strings.TrimPrefix(strings.TrimSpace(tmpl.Roles[i].Name), "@")
		tmpl.Roles[i].Role = strings.TrimSpace(tmpl.Roles[i].Role)
		if tmpl.Roles[i].Role == "" {
			tmpl.Roles[i].Role = "worker"
		}
		tmpl.Roles[i].Driver = strings.TrimSpace(tmpl.Roles[i].Driver)
		if tmpl.Roles[i].Driver == "" {
			tmpl.Roles[i].Driver = "codex"
		}
		tmpl.Roles[i].Workspace = strings.TrimSpace(tmpl.Roles[i].Workspace)
		if tmpl.Roles[i].Workspace == "" {
			tmpl.Roles[i].Workspace = "worktree"
		}
	}
	tmpl.Builtin = false
	tmpl.SourcePath = path
	if err := tmpl.Validate(); err != nil {
		return TeamTemplate{}, fmt.Errorf("invalid template %s: %w", path, err)
	}
	return tmpl, nil
}

// GetTemplate looks up a single team template by ID from built-in and <hiveHome>/templates/*.toml.
func GetTemplate(hiveHome, id string) (*TeamTemplate, error) {
	needle := strings.TrimSpace(id)
	if needle == "" {
		return nil, fmt.Errorf("%w: empty template id", ErrTemplateNotFound)
	}
	list, err := ListTemplates(hiveHome)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].ID == needle {
			cp := list[i]
			return &cp, nil
		}
	}
	for i := range list {
		if strings.EqualFold(list[i].ID, needle) {
			cp := list[i]
			return &cp, nil
		}
	}
	return nil, fmt.Errorf("%w: %q", ErrTemplateNotFound, needle)
}

// RolesDir returns <repoRoot>/.hive/roles.
func RolesDir(repoRoot string) string {
	return filepath.Join(filepath.Clean(strings.TrimSpace(repoRoot)), ".hive", "roles")
}

func sanitizeRoleKey(name string) (string, error) {
	clean := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(name), "@"))
	if clean == "" {
		return "", fmt.Errorf("role or member name must not be empty")
	}
	if strings.ContainsAny(clean, `/\`) || strings.Contains(clean, "..") || clean == "." {
		return "", fmt.Errorf("invalid role/member name %q", name)
	}
	return clean, nil
}

// RoleSoulPath returns <repoRoot>/.hive/roles/<memberName>.md after validating against path traversal.
func RoleSoulPath(repoRoot, memberName string) (string, error) {
	if strings.TrimSpace(repoRoot) == "" {
		return "", fmt.Errorf("repoRoot must not be empty")
	}
	key, err := sanitizeRoleKey(memberName)
	if err != nil {
		return "", err
	}
	return filepath.Join(RolesDir(repoRoot), key+".md"), nil
}

// LoadMemberSoul loads a member's SOUL prompt by probing:
//  1. <repoRoot>/.hive/roles/<memberName>.md
//  2. <repoRoot>/.hive/roles/<role>.md
//
// Returns "" if neither exists or is empty. Returned text is UTF-8-safely bounded to <= MaxSoulBytes (6 KiB).
func LoadMemberSoul(repoRoot, memberName, role string) string {
	if strings.TrimSpace(repoRoot) == "" {
		return ""
	}
	var candidates []string
	if mKey, err := sanitizeRoleKey(memberName); err == nil {
		candidates = append(candidates, mKey)
	}
	if rKey, err := sanitizeRoleKey(role); err == nil {
		if len(candidates) == 0 || candidates[0] != rKey {
			candidates = append(candidates, rKey)
		}
	}
	for _, key := range candidates {
		path := filepath.Join(RolesDir(repoRoot), key+".md")
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		text := strings.TrimSpace(strings.ReplaceAll(string(data), "\r\n", "\n"))
		if text == "" {
			continue
		}
		return truncateSoulBytes(text, MaxSoulBytes)
	}
	return ""
}

func truncateSoulBytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	const suffix = "\n[... SOUL 已按 6 KiB 安全上限截断 ...]"
	if maxBytes <= len(suffix) {
		return TruncateUTF8Bytes(s, maxBytes)
	}
	return strings.TrimRight(TruncateUTF8Bytes(s, maxBytes-len(suffix)), "\r\n") + suffix
}

// WriteRoleSoulIfMissing persists <repoRoot>/.hive/roles/<memberName>.md only when the file does not already exist,
// preserving any user-customized SOUL prompt.
func WriteRoleSoulIfMissing(repoRoot, memberName, soulContent string) error {
	if strings.TrimSpace(soulContent) == "" {
		return nil
	}
	dst, err := RoleSoulPath(repoRoot, memberName)
	if err != nil {
		return err
	}
	mu := pathLock(dst)
	mu.Lock()
	defer mu.Unlock()

	if _, err := os.Stat(dst); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat soul %s: %w", dst, err)
	}

	normalized := strings.ReplaceAll(soulContent, "\r\n", "\n")
	if !strings.HasSuffix(normalized, "\n") {
		normalized += "\n"
	}
	return atomicWriteFile(dst, []byte(normalized), 0o644)
}
