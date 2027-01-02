package config

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

const (
	RepoConfigFileName = ".hive.toml"
)

// Config represents the project-level .hive.toml or global ~/.hive/config.toml blueprint.
type Config struct {
	Version        int               `toml:"version" json:"version"`
	Swarm          SwarmConfig       `toml:"swarm" json:"swarm"`
	Coordinator    CoordinatorConfig `toml:"coordinator" json:"coordinator"`
	Limits         LimitsConfig      `toml:"limits" json:"limits"`
	Gates          GatesConfig       `toml:"gates" json:"gates"`
	Worktree       WorktreeConfig    `toml:"worktree" json:"worktree"`
	Charter        CharterConfig     `toml:"charter" json:"charter"`
	Notify         NotifyConfig      `toml:"notify" json:"notify"`
	RosterTemplate []MemberTemplate  `toml:"roster_template" json:"roster_template"`
}

// NotifyConfig configures outbound notifications (Feishu / Telegram / generic webhook)
// and optional inbound authenticated HTTP webhook bridge for remote human decisions.
type NotifyConfig struct {
	FeishuWebhookURL  string   `toml:"feishu_webhook_url" json:"feishu_webhook_url"`
	FeishuSecret      string   `toml:"feishu_secret" json:"feishu_secret"`
	TelegramBotToken  string   `toml:"telegram_bot_token" json:"telegram_bot_token"`
	TelegramChatID    string   `toml:"telegram_chat_id" json:"telegram_chat_id"`
	GenericWebhookURL string   `toml:"generic_webhook_url" json:"generic_webhook_url"`
	InboundListenAddr string   `toml:"inbound_listen_addr" json:"inbound_listen_addr"`
	InboundToken      string   `toml:"inbound_token" json:"inbound_token"`
	Events            []string `toml:"events" json:"events"`
}

// DefaultNotifyEvents returns a fresh copy of the default outbound notification event filter.
func DefaultNotifyEvents() []string {
	return []string{"human_gate", "circuit_breaker", "milestone", "decision_card"}
}

// HasOutbound reports whether at least one outbound notification channel is configured.
func (n NotifyConfig) HasOutbound() bool {
	if strings.TrimSpace(n.FeishuWebhookURL) != "" {
		return true
	}
	if strings.TrimSpace(n.TelegramBotToken) != "" && strings.TrimSpace(n.TelegramChatID) != "" {
		return true
	}
	if strings.TrimSpace(n.GenericWebhookURL) != "" {
		return true
	}
	return false
}

// AllowsEvent reports whether the given event kind is enabled in NotifyConfig.Events.
func (n NotifyConfig) AllowsEvent(event string) bool {
	target := strings.ToLower(strings.TrimSpace(event))
	if target == "" {
		return false
	}
	for _, ev := range n.Events {
		norm := strings.ToLower(strings.TrimSpace(ev))
		if norm == "*" || norm == "all" || norm == target {
			return true
		}
	}
	return false
}

type WorktreeConfig struct {
	SharedDirs []string `toml:"shared_dirs" json:"shared_dirs"`
}

type SwarmConfig struct {
	DefaultPhase   string `toml:"default_phase" json:"default_phase"`
	ExportMarkdown bool   `toml:"export_markdown" json:"export_markdown"`
}

type CoordinatorConfig struct {
	Driver string `toml:"driver" json:"driver"`
	Model  string `toml:"model" json:"model"`
}

type LimitsConfig struct {
	MaxTotalMembers          int    `toml:"max_total_members" json:"max_total_members"`
	MaxConcurrentTurns       int    `toml:"max_concurrent_turns" json:"max_concurrent_turns"`
	TurnTimeoutMins          int    `toml:"turn_timeout_mins" json:"turn_timeout_mins"`
	DefaultDynamicTTL        string `toml:"default_dynamic_ttl" json:"default_dynamic_ttl"`
	StallAlertMins           int    `toml:"stall_alert_mins" json:"stall_alert_mins"`
	MaxTurnFootprintMB       int    `toml:"max_turn_footprint_mb" json:"max_turn_footprint_mb"`
	MaxTurnRSSMB             int    `toml:"max_turn_rss_mb" json:"max_turn_rss_mb"` // 兼容旧配置字段，自动映射到 MaxTurnFootprintMB
	MaxTotalTurnsFootprintMB int    `toml:"max_total_turns_footprint_mb" json:"max_total_turns_footprint_mb"`
	MaxSystemSwapMB          int    `toml:"max_system_swap_mb" json:"max_system_swap_mb"`
	MinFreeDiskGB            int    `toml:"min_free_disk_gb" json:"min_free_disk_gb"`
	IdleTerminalSleepMins    int    `toml:"idle_terminal_sleep_mins" json:"idle_terminal_sleep_mins"`
}

// EffectiveMaxTurnFootprintMB returns the effective per-turn physical memory footprint limit (MiB),
// transparently honoring legacy MaxTurnRSSMB when populated directly in structs.
func (l LimitsConfig) EffectiveMaxTurnFootprintMB() int {
	if l.MaxTurnFootprintMB > 0 {
		return l.MaxTurnFootprintMB
	}
	if l.MaxTurnFootprintMB == 0 && l.MaxTurnRSSMB > 0 {
		return l.MaxTurnRSSMB
	}
	return l.MaxTurnFootprintMB
}

type GatesConfig struct {
	EnforceLockHandoff     bool     `toml:"enforce_lock_handoff" json:"enforce_lock_handoff"`
	RequireCleanGitOnPatch bool     `toml:"require_clean_git_on_patch" json:"require_clean_git_on_patch"`
	ProtectedPaths         []string `toml:"protected_paths" json:"protected_paths"`
	PrePatchCmd            string   `toml:"pre_patch_cmd" json:"pre_patch_cmd"`
	FixOnReviewAfterRounds int      `toml:"fix_on_review_after_rounds" json:"fix_on_review_after_rounds"`
	FixOnReviewMaxLOC      int      `toml:"fix_on_review_max_loc" json:"fix_on_review_max_loc"`
	EscalateAfterRounds    int      `toml:"escalate_after_rounds" json:"escalate_after_rounds"`
}

type CharterConfig struct {
	Rules []string `toml:"rules" json:"rules"`
}

type MemberTemplate struct {
	Name        string `toml:"name" json:"name"`
	Role        string `toml:"role" json:"role"`
	Driver      string `toml:"driver" json:"driver"`
	Model       string `toml:"model" json:"model"`
	Workspace   string `toml:"workspace" json:"workspace"`
	PrimaryRepo string `toml:"primary_repo,omitempty" json:"primary_repo,omitempty"`
	ScopePath   string `toml:"scope_path,omitempty" json:"scope_path,omitempty"`
	Lifecycle   string `toml:"lifecycle,omitempty" json:"lifecycle,omitempty"`
}

// HomePaths holds all resolved paths under HIVE_HOME (default ~/.hive).
type HomePaths struct {
	Root             string
	GlobalConfigPath string
	StatePath        string
	DBPath           string
	SocketPath       string
	PIDPath          string
	WorktreesDir     string
	ArchivesDir      string
}

// ResolveHomePaths resolves HIVE_HOME (or ~/.hive) and derives runtime paths.
func ResolveHomePaths() (HomePaths, error) {
	root := strings.TrimSpace(os.Getenv("HIVE_HOME"))
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return HomePaths{}, fmt.Errorf("resolve user home dir: %w", err)
		}
		root = filepath.Join(home, ".hive")
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return HomePaths{}, fmt.Errorf("resolve absolute HIVE_HOME: %w", err)
	}
	return HomePathsFromRoot(absRoot), nil
}

// HomePathsFromRoot builds HomePaths from an explicit root directory.
func HomePathsFromRoot(root string) HomePaths {
	clean := filepath.Clean(root)
	return HomePaths{
		Root:             clean,
		GlobalConfigPath: filepath.Join(clean, "config.toml"),
		StatePath:        filepath.Join(clean, "state.json"),
		DBPath:           filepath.Join(clean, "hive.db"),
		SocketPath:       filepath.Join(clean, "hive.sock"),
		PIDPath:          filepath.Join(clean, "hived.pid"),
		WorktreesDir:     filepath.Join(clean, "worktrees"),
		ArchivesDir:      filepath.Join(clean, "archives"),
	}
}

// DefaultConfig returns sensible defaults for Hive workspace orchestration and L0 resource safety.
func DefaultConfig() *Config {
	return &Config{
		Version: 1,
		Swarm: SwarmConfig{
			DefaultPhase:   "PLANNING",
			ExportMarkdown: true,
		},
		Coordinator: CoordinatorConfig{
			Driver: "agy",
			Model:  "",
		},
		Limits: LimitsConfig{
			MaxTotalMembers:          0,     // 0 = 不限制成员总数，由 L0 资源护栏兜底
			MaxConcurrentTurns:       0,     // 0 = 不限制并发 Turn 数，由 L0 内存/Swap/磁盘护栏兜底
			TurnTimeoutMins:          45,
			DefaultDynamicTTL:        "2h",
			StallAlertMins:           10,
			MaxTurnFootprintMB:       0,  // 0 = 默认关闭，按需配置单 Turn 后代树物理足迹上限（MiB）
			MaxTurnRSSMB:             0,  // 兼容旧字段镜像
			MaxTotalTurnsFootprintMB: 0,  // 0 = 默认关闭，按需配置全机活跃无头 Turn 汇总物理足迹上限（MiB）
			MaxSystemSwapMB:          0,  // 0 = 默认关闭，按需配置全机 Swap 压力熔断上限（MiB）
			MinFreeDiskGB:            0,  // 0 = 默认关闭，按需配置系统盘最低安全余量（GiB）
			IdleTerminalSleepMins:    30, // 30 分钟空闲交互终端自动休眠
		},
		Gates: GatesConfig{
			EnforceLockHandoff:     true,
			RequireCleanGitOnPatch: true,
			ProtectedPaths:         []string{"src", "tests"},
			PrePatchCmd:            "",
			FixOnReviewAfterRounds: 2,
			FixOnReviewMaxLOC:      100,
			EscalateAfterRounds:    5,
		},
		Worktree: WorktreeConfig{
			SharedDirs: []string{".venv", "venv", "node_modules"},
		},
		Charter: CharterConfig{
			Rules: []string{
				"全程使用简体中文汇报，所有模拟指标显式标注“模拟”。",
				"严禁向留言板、日志或 Git 提交写入任何密钥或 .env 内容。",
				"未经 @human 明确批准，严禁执行生产发布或远端实盘操作。",
			},
		},
		Notify: NotifyConfig{
			Events: DefaultNotifyEvents(),
		},
		// 默认新建 Hive Session 仅创建 @coord 一个角色；其他角色在需要时由 @coord 自动创建或由用户手动添加。
		RosterTemplate: nil,
	}
}

// DefaultTestTemplates returns a standard 2-member red/blue roster template for multi-agent integration tests.
func DefaultTestTemplates() []MemberTemplate {
	return []MemberTemplate{
		{
			Name:      "gpt",
			Role:      "worker",
			Driver:    "codex",
			Model:     "",
			Workspace: "inherit",
		},
		{
			Name:      "verifier",
			Role:      "verifier",
			Driver:    "agy",
			Model:     "",
			Workspace: "worktree",
		},
	}
}

// LoadRepoConfig resolves configuration in 3 transparent layers:
// 1. Built-in DefaultConfig()
// 2. Global ~/.hive/config.toml (if present)
// 3. Optional repo-local <repoRoot>/.hive.toml (if present)
func LoadRepoConfig(repoRoot string) (*Config, error) {
	cfg := DefaultConfig()
	if paths, err := ResolveHomePaths(); err == nil && paths.GlobalConfigPath != "" {
		if err := applyTOMLFile(cfg, paths.GlobalConfigPath); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(repoRoot) != "" {
		if err := applyTOMLFile(cfg, filepath.Join(repoRoot, RepoConfigFileName)); err != nil {
			return nil, err
		}
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	return cfg, nil
}

// LoadGlobalConfig loads DefaultConfig merged with the specified global config.toml path
// (or ~/.hive/config.toml when cfgPath is empty) and validates the result.
func LoadGlobalConfig(cfgPath string) (*Config, error) {
	cfg := DefaultConfig()
	target := strings.TrimSpace(cfgPath)
	if target == "" {
		if paths, err := ResolveHomePaths(); err == nil {
			target = paths.GlobalConfigPath
		}
	}
	if target != "" {
		if err := applyTOMLFile(cfg, target); err != nil {
			return nil, err
		}
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	return cfg, nil
}

func applyTOMLFile(cfg *Config, cfgPath string) error {
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read %s: %w", cfgPath, err)
	}
	return applyTOMLData(cfg, data, cfgPath)
}

func applyTOMLData(cfg *Config, data []byte, source string) error {
	var parsed Config
	meta, err := toml.Decode(string(data), &parsed)
	if err != nil {
		return fmt.Errorf("parse %s: %w", source, err)
	}

	if meta.IsDefined("version") {
		cfg.Version = parsed.Version
	}
	if meta.IsDefined("swarm", "default_phase") && parsed.Swarm.DefaultPhase != "" {
		cfg.Swarm.DefaultPhase = parsed.Swarm.DefaultPhase
	}
	if meta.IsDefined("swarm", "export_markdown") {
		cfg.Swarm.ExportMarkdown = parsed.Swarm.ExportMarkdown
	}
	if meta.IsDefined("coordinator", "driver") && parsed.Coordinator.Driver != "" {
		cfg.Coordinator.Driver = parsed.Coordinator.Driver
	}
	if meta.IsDefined("coordinator", "model") {
		cfg.Coordinator.Model = parsed.Coordinator.Model
	}
	if meta.IsDefined("limits", "max_total_members") {
		cfg.Limits.MaxTotalMembers = parsed.Limits.MaxTotalMembers
	}
	if meta.IsDefined("limits", "max_concurrent_turns") {
		cfg.Limits.MaxConcurrentTurns = parsed.Limits.MaxConcurrentTurns
	}
	if meta.IsDefined("limits", "turn_timeout_mins") {
		cfg.Limits.TurnTimeoutMins = parsed.Limits.TurnTimeoutMins
	}
	if meta.IsDefined("limits", "default_dynamic_ttl") && parsed.Limits.DefaultDynamicTTL != "" {
		cfg.Limits.DefaultDynamicTTL = parsed.Limits.DefaultDynamicTTL
	}
	if meta.IsDefined("limits", "stall_alert_mins") {
		cfg.Limits.StallAlertMins = parsed.Limits.StallAlertMins
	}
	if meta.IsDefined("limits", "max_turn_footprint_mb") {
		cfg.Limits.MaxTurnFootprintMB = parsed.Limits.MaxTurnFootprintMB
		cfg.Limits.MaxTurnRSSMB = parsed.Limits.MaxTurnFootprintMB
	} else if meta.IsDefined("limits", "max_turn_rss_mb") {
		cfg.Limits.MaxTurnFootprintMB = parsed.Limits.MaxTurnRSSMB
		cfg.Limits.MaxTurnRSSMB = parsed.Limits.MaxTurnRSSMB
	}
	if meta.IsDefined("limits", "max_total_turns_footprint_mb") {
		cfg.Limits.MaxTotalTurnsFootprintMB = parsed.Limits.MaxTotalTurnsFootprintMB
	}
	if meta.IsDefined("limits", "max_system_swap_mb") {
		cfg.Limits.MaxSystemSwapMB = parsed.Limits.MaxSystemSwapMB
	}
	if meta.IsDefined("limits", "min_free_disk_gb") {
		cfg.Limits.MinFreeDiskGB = parsed.Limits.MinFreeDiskGB
	}
	if meta.IsDefined("limits", "idle_terminal_sleep_mins") {
		cfg.Limits.IdleTerminalSleepMins = parsed.Limits.IdleTerminalSleepMins
	}
	if meta.IsDefined("gates", "enforce_lock_handoff") {
		cfg.Gates.EnforceLockHandoff = parsed.Gates.EnforceLockHandoff
	}
	if meta.IsDefined("gates", "require_clean_git_on_patch") {
		cfg.Gates.RequireCleanGitOnPatch = parsed.Gates.RequireCleanGitOnPatch
	}
	if meta.IsDefined("gates", "protected_paths") {
		cfg.Gates.ProtectedPaths = parsed.Gates.ProtectedPaths
	}
	if meta.IsDefined("gates", "pre_patch_cmd") {
		cfg.Gates.PrePatchCmd = parsed.Gates.PrePatchCmd
	}
	if meta.IsDefined("gates", "fix_on_review_after_rounds") {
		cfg.Gates.FixOnReviewAfterRounds = parsed.Gates.FixOnReviewAfterRounds
	}
	if meta.IsDefined("gates", "fix_on_review_max_loc") {
		cfg.Gates.FixOnReviewMaxLOC = parsed.Gates.FixOnReviewMaxLOC
	}
	if meta.IsDefined("gates", "escalate_after_rounds") {
		cfg.Gates.EscalateAfterRounds = parsed.Gates.EscalateAfterRounds
	}
	if meta.IsDefined("worktree", "shared_dirs") {
		cfg.Worktree.SharedDirs = parsed.Worktree.SharedDirs
	}
	if meta.IsDefined("charter", "rules") {
		cfg.Charter.Rules = parsed.Charter.Rules
	}
	if meta.IsDefined("notify", "feishu_webhook_url") {
		cfg.Notify.FeishuWebhookURL = strings.TrimSpace(parsed.Notify.FeishuWebhookURL)
	}
	if meta.IsDefined("notify", "feishu_secret") {
		cfg.Notify.FeishuSecret = strings.TrimSpace(parsed.Notify.FeishuSecret)
	}
	if meta.IsDefined("notify", "telegram_bot_token") {
		cfg.Notify.TelegramBotToken = strings.TrimSpace(parsed.Notify.TelegramBotToken)
	}
	if meta.IsDefined("notify", "telegram_chat_id") {
		cfg.Notify.TelegramChatID = strings.TrimSpace(parsed.Notify.TelegramChatID)
	}
	if meta.IsDefined("notify", "generic_webhook_url") {
		cfg.Notify.GenericWebhookURL = strings.TrimSpace(parsed.Notify.GenericWebhookURL)
	}
	if meta.IsDefined("notify", "inbound_listen_addr") {
		cfg.Notify.InboundListenAddr = strings.TrimSpace(parsed.Notify.InboundListenAddr)
	}
	if meta.IsDefined("notify", "inbound_token") {
		cfg.Notify.InboundToken = strings.TrimSpace(parsed.Notify.InboundToken)
	}
	if meta.IsDefined("notify", "events") {
		cfg.Notify.Events = parsed.Notify.Events
	}
	if meta.IsDefined("roster_template") {
		cfg.RosterTemplate = parsed.RosterTemplate
	}
	return nil
}

// SaveGlobalResourceLimits atomically persists L0 resource guard thresholds and idle sleep setting
// into ~/.hive/config.toml (preserving comments and all other TOML sections).
func SaveGlobalResourceLimits(limits LimitsConfig) error {
	if limits.MaxTurnFootprintMB < 0 || limits.MaxTotalTurnsFootprintMB < 0 ||
		limits.MaxSystemSwapMB < 0 || limits.MinFreeDiskGB < 0 || limits.IdleTerminalSleepMins < 0 {
		return fmt.Errorf("resource guard limits must be >= 0")
	}
	paths, err := ResolveHomePaths()
	if err != nil {
		return err
	}
	return saveResourceLimitsToPath(paths.GlobalConfigPath, limits)
}

func saveResourceLimitsToPath(cfgPath string, limits LimitsConfig) error {
	var raw string
	if data, err := os.ReadFile(cfgPath); err == nil {
		raw = string(data)
	} else if os.IsNotExist(err) {
		raw = RenderDefaultTOML()
	} else {
		return fmt.Errorf("read %s: %w", cfgPath, err)
	}

	updates := []struct {
		key     string
		val     string
		comment string
	}{
		{"max_turn_footprint_mb", strconv.Itoa(limits.MaxTurnFootprintMB), "L0 单 Turn 物理足迹熔断上限（MiB）"},
		{"max_total_turns_footprint_mb", strconv.Itoa(limits.MaxTotalTurnsFootprintMB), "L0 全机活跃无头 Turn 汇总物理足迹上限（MiB）"},
		{"max_system_swap_mb", strconv.Itoa(limits.MaxSystemSwapMB), "L0 全机 Swap 压力熔断上限（MiB）"},
		{"min_free_disk_gb", strconv.Itoa(limits.MinFreeDiskGB), "L0 系统盘最低安全剩余空间（GiB）"},
		{"idle_terminal_sleep_mins", strconv.Itoa(limits.IdleTerminalSleepMins), "交互终端空闲自动休眠时长（分钟，0=关闭）"},
	}
	updateMap := make(map[string]string, len(updates))
	for _, u := range updates {
		updateMap[u.key] = u.val
	}

	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	inLimits := false
	foundLimitsSection := false
	limitsEndIdx := len(lines)
	writtenKeys := make(map[string]bool)

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && !strings.HasPrefix(trimmed, "#") {
			if inLimits {
				limitsEndIdx = i
				inLimits = false
			}
			if trimmed == "[limits]" {
				inLimits = true
				foundLimitsSection = true
			}
			continue
		}
		if !inLimits || trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		val, ok := updateMap[key]
		if !ok {
			continue
		}
		commentSuffix := ""
		if hashIdx := strings.IndexByte(line[eq+1:], '#'); hashIdx >= 0 {
			commentSuffix = " " + strings.TrimSpace(line[eq+1+hashIdx:])
		}
		lines[i] = fmt.Sprintf("%s = %s%s", key, val, commentSuffix)
		writtenKeys[key] = true
	}

	var missingLines []string
	for _, u := range updates {
		if !writtenKeys[u.key] {
			missingLines = append(missingLines, fmt.Sprintf("%s = %s # %s", u.key, u.val, u.comment))
		}
	}

	if len(missingLines) > 0 {
		if foundLimitsSection {
			// Insert missing keys right before the next section header (skipping trailing blank lines).
			insertAt := limitsEndIdx
			for insertAt > 0 && strings.TrimSpace(lines[insertAt-1]) == "" {
				insertAt--
			}
			head := append([]string{}, lines[:insertAt]...)
			tail := append([]string{}, lines[insertAt:]...)
			lines = append(append(head, missingLines...), tail...)
		} else {
			if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) != "" {
				lines = append(lines, "")
			}
			lines = append(lines, "[limits]")
			lines = append(lines, missingLines...)
		}
	}

	out := strings.Join(lines, "\n")
	if !strings.HasSuffix(out, "\n") {
		out += "\n"
	}

	// Verify generated TOML parses cleanly before touching disk.
	var check Config
	if _, err := toml.Decode(out, &check); err != nil {
		return fmt.Errorf("validate updated config.toml: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d.tmp", cfgPath, time.Now().UnixNano())
	if err := os.WriteFile(tmp, []byte(out), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, cfgPath)
}

// SaveGlobalNotifyConfig atomically persists outbound notification channels and inbound webhook bridge
// settings into ~/.hive/config.toml (preserving comments and all other TOML sections).
func SaveGlobalNotifyConfig(notify NotifyConfig) error {
	paths, err := ResolveHomePaths()
	if err != nil {
		return err
	}
	return saveNotifyConfigToPath(paths.GlobalConfigPath, notify)
}

// SaveNotifyConfigToPath atomically persists NotifyConfig into an explicit TOML config file path.
func SaveNotifyConfigToPath(cfgPath string, notify NotifyConfig) error {
	return saveNotifyConfigToPath(cfgPath, notify)
}

func normalizeNotifyConfig(notify NotifyConfig) NotifyConfig {
	norm := NotifyConfig{
		FeishuWebhookURL:  strings.TrimSpace(notify.FeishuWebhookURL),
		FeishuSecret:      strings.TrimSpace(notify.FeishuSecret),
		TelegramBotToken:  strings.TrimSpace(notify.TelegramBotToken),
		TelegramChatID:    strings.TrimSpace(notify.TelegramChatID),
		GenericWebhookURL: strings.TrimSpace(notify.GenericWebhookURL),
		InboundListenAddr: strings.TrimSpace(notify.InboundListenAddr),
		InboundToken:      strings.TrimSpace(notify.InboundToken),
	}
	if notify.Events == nil {
		norm.Events = DefaultNotifyEvents()
	} else {
		norm.Events = make([]string, len(notify.Events))
		for i, ev := range notify.Events {
			norm.Events[i] = strings.TrimSpace(ev)
		}
	}
	return norm
}

func formatTOMLStringArray(vals []string) string {
	quoted := make([]string, len(vals))
	for i, v := range vals {
		quoted[i] = strconv.Quote(v)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

// extractTOMLInlineComment returns any trailing `# ...` comment located outside quoted strings
// and bracketed expressions on the right-hand side of a TOML assignment.
func extractTOMLInlineComment(rhs string) string {
	inDouble := false
	inSingle := false
	escaped := false
	for i := 0; i < len(rhs); i++ {
		ch := rhs[i]
		if inDouble {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if ch == '\'' {
				inSingle = false
			}
			continue
		}
		switch ch {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case '#':
			return " " + strings.TrimSpace(rhs[i:])
		}
	}
	return ""
}

// tomlBracketDelta computes net '[' minus ']' balance outside quotes and comments on a TOML line.
func tomlBracketDelta(s string) int {
	inDouble := false
	inSingle := false
	escaped := false
	delta := 0
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inDouble {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if ch == '\'' {
				inSingle = false
			}
			continue
		}
		switch ch {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case '#':
			return delta
		case '[':
			delta++
		case ']':
			delta--
		}
	}
	return delta
}

func saveNotifyConfigToPath(cfgPath string, notify NotifyConfig) error {
	norm := normalizeNotifyConfig(notify)
	if err := validateNotifyConfig(norm); err != nil {
		return err
	}

	var raw string
	if data, err := os.ReadFile(cfgPath); err == nil {
		raw = string(data)
	} else if os.IsNotExist(err) {
		raw = RenderDefaultTOML()
	} else {
		return fmt.Errorf("read %s: %w", cfgPath, err)
	}

	updates := []struct {
		key     string
		val     string
		comment string
	}{
		{"feishu_webhook_url", strconv.Quote(norm.FeishuWebhookURL), "飞书自定义机器人 Webhook URL"},
		{"feishu_secret", strconv.Quote(norm.FeishuSecret), "飞书自定义机器人签名密钥（可选）"},
		{"telegram_bot_token", strconv.Quote(norm.TelegramBotToken), "Telegram Bot Token"},
		{"telegram_chat_id", strconv.Quote(norm.TelegramChatID), "Telegram 目标 Chat ID"},
		{"generic_webhook_url", strconv.Quote(norm.GenericWebhookURL), "通用 Webhook 推送 URL"},
		{"inbound_listen_addr", strconv.Quote(norm.InboundListenAddr), "入站拍板桥监听地址（如 127.0.0.1:9478）"},
		{"inbound_token", strconv.Quote(norm.InboundToken), "入站拍板桥鉴权 Bearer Token"},
		{"events", formatTOMLStringArray(norm.Events), "触发外发通知的事件类型列表"},
	}
	updateMap := make(map[string]string, len(updates))
	for _, u := range updates {
		updateMap[u.key] = u.val
	}

	srcLines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	outLines := make([]string, 0, len(srcLines)+len(updates)+2)

	inNotify := false
	foundNotifySection := false
	notifyEndIdx := -1
	writtenKeys := make(map[string]bool)

	for i := 0; i < len(srcLines); i++ {
		line := srcLines[i]
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && !strings.HasPrefix(trimmed, "#") {
			if inNotify {
				notifyEndIdx = len(outLines)
				inNotify = false
			}
			if trimmed == "[notify]" {
				inNotify = true
				foundNotifySection = true
			}
			outLines = append(outLines, line)
			continue
		}
		if !inNotify || trimmed == "" || strings.HasPrefix(trimmed, "#") {
			outLines = append(outLines, line)
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			outLines = append(outLines, line)
			continue
		}
		key := strings.TrimSpace(line[:eq])
		val, ok := updateMap[key]
		if !ok {
			outLines = append(outLines, line)
			continue
		}

		// Handle multi-line array values (e.g. `events = [\n  ...\n]`) without leaving stray lines.
		rhs := line[eq+1:]
		bracketDepth := tomlBracketDelta(rhs)
		lastLineForComment := rhs
		for bracketDepth > 0 && i+1 < len(srcLines) {
			i++
			nextLine := srcLines[i]
			bracketDepth += tomlBracketDelta(nextLine)
			lastLineForComment = nextLine
		}

		if writtenKeys[key] {
			// Drop duplicate occurrences of the same key within [notify].
			continue
		}
		commentSuffix := extractTOMLInlineComment(lastLineForComment)
		outLines = append(outLines, fmt.Sprintf("%s = %s%s", key, val, commentSuffix))
		writtenKeys[key] = true
	}

	if inNotify {
		notifyEndIdx = len(outLines)
	}

	var missingLines []string
	for _, u := range updates {
		if !writtenKeys[u.key] {
			missingLines = append(missingLines, fmt.Sprintf("%s = %s # %s", u.key, u.val, u.comment))
		}
	}

	if len(missingLines) > 0 {
		if foundNotifySection && notifyEndIdx >= 0 {
			insertAt := notifyEndIdx
			for insertAt > 0 && strings.TrimSpace(outLines[insertAt-1]) == "" {
				insertAt--
			}
			head := append([]string{}, outLines[:insertAt]...)
			tail := append([]string{}, outLines[insertAt:]...)
			outLines = append(append(head, missingLines...), tail...)
		} else {
			for len(outLines) > 0 && strings.TrimSpace(outLines[len(outLines)-1]) == "" {
				outLines = outLines[:len(outLines)-1]
			}
			if len(outLines) > 0 {
				outLines = append(outLines, "")
			}
			outLines = append(outLines, "[notify]")
			outLines = append(outLines, missingLines...)
		}
	}

	out := strings.Join(outLines, "\n")
	if !strings.HasSuffix(out, "\n") {
		out += "\n"
	}

	// Verify generated TOML parses cleanly and passes full Config.Validate() before touching disk.
	checkCfg := DefaultConfig()
	if err := applyTOMLData(checkCfg, []byte(out), cfgPath); err != nil {
		return fmt.Errorf("validate updated config.toml: %w", err)
	}
	if err := checkCfg.Validate(); err != nil {
		return fmt.Errorf("validate updated config.toml: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d.tmp", cfgPath, time.Now().UnixNano())
	if err := os.WriteFile(tmp, []byte(out), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, cfgPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// Validate checks configuration invariants.
func (c *Config) Validate() error {
	if err := ValidateDriver(c.Coordinator.Driver); err != nil {
		return fmt.Errorf("coordinator.driver: %w", err)
	}
	if c.Limits.MaxTotalMembers < 0 || c.Limits.MaxTotalMembers == 1 {
		return fmt.Errorf("limits.max_total_members must be 0 (unlimited) or >= 2")
	}
	if c.Limits.MaxConcurrentTurns < 0 {
		return fmt.Errorf("limits.max_concurrent_turns must be >= 0 (0 = unlimited)")
	}
	if c.Limits.MaxTurnFootprintMB < 0 {
		return fmt.Errorf("limits.max_turn_footprint_mb must be >= 0")
	}
	if c.Limits.MaxTurnRSSMB < 0 {
		return fmt.Errorf("limits.max_turn_rss_mb must be >= 0")
	}
	if c.Limits.MaxTotalTurnsFootprintMB < 0 {
		return fmt.Errorf("limits.max_total_turns_footprint_mb must be >= 0")
	}
	if c.Limits.MaxSystemSwapMB < 0 {
		return fmt.Errorf("limits.max_system_swap_mb must be >= 0")
	}
	if c.Limits.MinFreeDiskGB < 0 {
		return fmt.Errorf("limits.min_free_disk_gb must be >= 0")
	}
	if c.Limits.IdleTerminalSleepMins < 0 {
		return fmt.Errorf("limits.idle_terminal_sleep_mins must be >= 0")
	}
	if c.Limits.DefaultDynamicTTL != "" {
		if _, err := time.ParseDuration(c.Limits.DefaultDynamicTTL); err != nil {
			return fmt.Errorf("limits.default_dynamic_ttl: %w", err)
		}
	}
	if err := validateNotifyConfig(c.Notify); err != nil {
		return err
	}
	seen := map[string]bool{"coord": true}
	for i, m := range c.RosterTemplate {
		if strings.TrimSpace(m.Name) == "" {
			return fmt.Errorf("roster_template[%d].name must not be empty", i)
		}
		if seen[m.Name] {
			return fmt.Errorf("roster_template[%d].name %q duplicates an existing or reserved name", i, m.Name)
		}
		seen[m.Name] = true
		if err := ValidateRole(m.Role); err != nil {
			return fmt.Errorf("roster_template[%d].role: %w", i, err)
		}
		if m.Role == "coordinator" {
			return fmt.Errorf("roster_template[%d].role must not be coordinator", i)
		}
		if err := ValidateDriver(m.Driver); err != nil {
			return fmt.Errorf("roster_template[%d].driver: %w", i, err)
		}
		if err := ValidateWorkspace(m.Workspace); err != nil {
			return fmt.Errorf("roster_template[%d].workspace: %w", i, err)
		}
		if err := ValidateLifecycle(m.Lifecycle); err != nil {
			return fmt.Errorf("roster_template[%d].lifecycle: %w", i, err)
		}
	}
	return nil
}

// ValidateNotifyConfig checks NotifyConfig invariants (webhook URL schemes, listen address, events).
func ValidateNotifyConfig(n NotifyConfig) error {
	return validateNotifyConfig(n)
}

func validateNotifyConfig(n NotifyConfig) error {
	if u := strings.TrimSpace(n.FeishuWebhookURL); u != "" {
		if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
			return fmt.Errorf("notify.feishu_webhook_url must start with http:// or https://")
		}
	}
	if u := strings.TrimSpace(n.GenericWebhookURL); u != "" {
		if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
			return fmt.Errorf("notify.generic_webhook_url must start with http:// or https://")
		}
	}
	if addr := strings.TrimSpace(n.InboundListenAddr); addr != "" {
		if _, _, err := net.SplitHostPort(addr); err != nil {
			return fmt.Errorf("notify.inbound_listen_addr: %w", err)
		}
	}
	for i, ev := range n.Events {
		if strings.TrimSpace(ev) == "" {
			return fmt.Errorf("notify.events[%d] must not be empty", i)
		}
	}
	return nil
}

func ValidateDriver(d string) error {
	switch d {
	case "agy", "codex", "claude", "gemini", "opencode", "acp":
		return nil
	default:
		return fmt.Errorf("unsupported driver %q (allowed: agy, codex, claude, gemini, opencode, acp)", d)
	}
}

func ValidateRole(r string) error {
	switch r {
	case "coordinator", "worker", "verifier", "monitor":
		return nil
	default:
		return fmt.Errorf("unsupported role %q (allowed: coordinator, worker, verifier, monitor)", r)
	}
}

func ValidateWorkspace(w string) error {
	switch w {
	case "readonly", "inherit", "worktree", "scoped_dir", "external":
		return nil
	default:
		return fmt.Errorf("unsupported workspace %q (allowed: readonly, inherit, worktree, scoped_dir, external)", w)
	}
}

func ValidateGovernance(g string) error {
	switch strings.ToLower(strings.TrimSpace(g)) {
	case "", "autonomous", "cooperative", "adversarial", "open":
		return nil
	default:
		return fmt.Errorf("unsupported governance %q (allowed: autonomous, cooperative, adversarial, open)", g)
	}
}

func ValidateLifecycle(l string) error {
	switch strings.ToLower(strings.TrimSpace(l)) {
	case "", "persistent", "ephemeral":
		return nil
	default:
		return fmt.Errorf("unsupported lifecycle %q (allowed: persistent, ephemeral)", l)
	}
}

// RenderDefaultTOML renders a well-commented default .hive.toml file.
func RenderDefaultTOML() string {
	return `version = 1

[swarm]
default_phase = "PLANNING"
export_markdown = true                 # 后台异步导出只读 BOARD.md 至 ~/.hive/archives/<sid>/

[coordinator]
driver = "agy"                         # 默认原生协调官 CLI："agy" | "codex"
model = ""                             # 可选：留空继承 CLI 默认模型，或指定如 "gemini-4-neon-high" / "gpt-5.4"

[limits]
max_total_members = 0                  # 单个 Hive Session 最大成员总数（0=不限制，由 L0 资源护栏兜底；>0 时需 >= 2）
max_concurrent_turns = 0               # 单个 Hive Session 最大同时 working 的无头进程数（0=不限制，由 L0 内存/Swap/磁盘护栏兜底）
turn_timeout_mins = 45                 # 单轮无头 Turn 超时熔断时间
default_dynamic_ttl = "2h"             # @coord 动态 spawn Worker 的默认回收 TTL
stall_alert_mins = 10                  # L0 看门狗：未响应 @mention 超过该时长告警 @coord
max_turn_footprint_mb = 0              # L0 单 Turn 熔断：单轮后代树物理内存足迹上限（0=默认关闭，按需开启）
max_total_turns_footprint_mb = 0       # L0 全局汇总熔断：全机活跃无头 Turn 汇总物理足迹上限（0=默认关闭，按需开启）
max_system_swap_mb = 0                 # L0 Swap 压力熔断：全机 Swap 用量上限（0=默认关闭，按需开启）
min_free_disk_gb = 0                   # L0 磁盘防 Swap 熔断：系统盘最低剩余空间（0=默认关闭，按需开启）
idle_terminal_sleep_mins = 30          # 交互终端空闲自动休眠时长（默认 30 分钟，0=关闭）

[gates]
enforce_lock_handoff = true            # 强制交审即交锁（PATCH / CHANGES_REQUESTED 点名对方必交锁）
require_clean_git_on_patch = true      # 发 PATCH 必须携带有效本地 commit SHA 且受保护路径洁净
protected_paths = ["src", "tests"]     # 洁净提交检查范围
pre_patch_cmd = ""                     # 可选前置校验命令，如 ".venv/bin/ruff check src tests"
fix_on_review_after_rounds = 2         # 连续打回满 2 轮自动注入 [MANDATORY FIX-ON-REVIEW]
fix_on_review_max_loc = 100            # 协议提示的小修 LOC 阈值
escalate_after_rounds = 5              # 连续 5 轮未收敛自动挂 HUMAN_GATE

[worktree]
# 创建隔离 git worktree 时自动软链主仓库中的依赖/缓存目录（零重复安装，不污染主仓）
shared_dirs = [".venv", "venv", "node_modules"]

[charter]
# 新建或动态孵化成员首轮自动注入的项目级硬红线
rules = [
  "全程使用简体中文汇报，所有模拟指标显式标注“模拟”。",
  "严禁向留言板、日志或 Git 提交写入任何密钥或 .env 内容。",
  "未经 @human 明确批准，严禁执行生产发布或远端实盘操作。"
]

# 可选：双向人类拍板桥配置（飞书 / Telegram / Generic Webhook）
# [notify]
# feishu_webhook_url = ""
# feishu_secret = ""
# telegram_bot_token = ""
# telegram_chat_id = ""
# generic_webhook_url = ""
# inbound_listen_addr = "127.0.0.1:9478"
# inbound_token = ""
# events = ["human_gate", "circuit_breaker", "milestone", "decision_card"]

# 默认新建 Hive Session 仅创建 @coord 一个角色；
# 其他角色（worker / verifier / monitor）在需要时由 @coord 调用 hive_worker_spawn 动态创建，或在界面按 n 手动添加。
# 如需为某些项目固定预置成员，可取消下方示例注释：
#
# [[roster_template]]
# name = "gpt"
# role = "worker"                      # worker | verifier | monitor
# driver = "codex"
# model = ""                           # 留空则继承该 CLI 默认模型
# workspace = "inherit"                # 第一个 active Session 独占主树；并发 Session 自动降级为 worktree
#
# [[roster_template]]
# name = "verifier"
# role = "verifier"
# driver = "agy"
# model = ""                           # 可选：如 "gemini-4-neon-high"
# workspace = "worktree"
`
}
