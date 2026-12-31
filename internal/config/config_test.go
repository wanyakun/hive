package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLimitsDefaultsLegacyAliasAndSaveRoundTrip(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HIVE_HOME", home)

	cfg := DefaultConfig()
	if cfg.Limits.MaxTotalMembers != 0 ||
		cfg.Limits.MaxConcurrentTurns != 0 ||
		cfg.Limits.MaxTurnFootprintMB != 6144 ||
		cfg.Limits.MaxTotalTurnsFootprintMB != 10240 ||
		cfg.Limits.MaxSystemSwapMB != 12288 ||
		cfg.Limits.MinFreeDiskGB != 8 ||
		cfg.Limits.IdleTerminalSleepMins != 30 {
		t.Fatalf("unexpected default limits: %+v", cfg.Limits)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("default unlimited limits (0/0) should validate: %v", err)
	}
	badOne := DefaultConfig()
	badOne.Limits.MaxTotalMembers = 1
	if err := badOne.Validate(); err == nil {
		t.Fatalf("expected max_total_members=1 to fail validation")
	}
	badNeg := DefaultConfig()
	badNeg.Limits.MaxConcurrentTurns = -1
	if err := badNeg.Validate(); err == nil {
		t.Fatalf("expected max_concurrent_turns=-1 to fail validation")
	}

	// Verify legacy max_turn_rss_mb maps cleanly to MaxTurnFootprintMB.
	repo := t.TempDir()
	legacyTOML := "version = 1\n[limits]\nmax_turn_rss_mb = 4096\n"
	if err := os.WriteFile(filepath.Join(repo, ".hive.toml"), []byte(legacyTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadRepoConfig(repo)
	if err != nil {
		t.Fatalf("LoadRepoConfig(legacy): %v", err)
	}
	if loaded.Limits.MaxTurnFootprintMB != 4096 || loaded.Limits.EffectiveMaxTurnFootprintMB() != 4096 {
		t.Fatalf("expected legacy max_turn_rss_mb=4096 mapped to MaxTurnFootprintMB, got %+v", loaded.Limits)
	}

	// Verify explicit max_turn_footprint_mb takes precedence over max_turn_rss_mb.
	bothTOML := "version = 1\n[limits]\nmax_turn_rss_mb = 4096\nmax_turn_footprint_mb = 2048\n"
	if err := os.WriteFile(filepath.Join(repo, ".hive.toml"), []byte(bothTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	loadedBoth, err := LoadRepoConfig(repo)
	if err != nil {
		t.Fatalf("LoadRepoConfig(both): %v", err)
	}
	if loadedBoth.Limits.MaxTurnFootprintMB != 2048 {
		t.Fatalf("expected explicit max_turn_footprint_mb=2048 to win, got %+v", loadedBoth.Limits)
	}

	// Verify SaveGlobalResourceLimits persists cleanly while preserving other sections.
	customGlobal := "version = 1\n\n[coordinator]\ndriver = \"codex\"\n\n[limits]\nmax_concurrent_turns = 3\n\n[charter]\nrules = [\"keep-me\"]\n"
	globalPath := filepath.Join(home, "config.toml")
	if err := os.WriteFile(globalPath, []byte(customGlobal), 0o600); err != nil {
		t.Fatal(err)
	}
	updated := LimitsConfig{
		MaxTurnFootprintMB:       5120,
		MaxTotalTurnsFootprintMB: 9216,
		MaxSystemSwapMB:          10240,
		MinFreeDiskGB:            12,
		IdleTerminalSleepMins:    45,
	}
	if err := SaveGlobalResourceLimits(updated); err != nil {
		t.Fatalf("SaveGlobalResourceLimits: %v", err)
	}
	reloaded, err := LoadRepoConfig("")
	if err != nil {
		t.Fatalf("LoadRepoConfig(global): %v", err)
	}
	if reloaded.Coordinator.Driver != "codex" || len(reloaded.Charter.Rules) != 1 || reloaded.Charter.Rules[0] != "keep-me" {
		t.Fatalf("other sections should be preserved: %+v", reloaded)
	}
	if reloaded.Limits.MaxTurnFootprintMB != 5120 ||
		reloaded.Limits.MaxTotalTurnsFootprintMB != 9216 ||
		reloaded.Limits.MaxSystemSwapMB != 10240 ||
		reloaded.Limits.MinFreeDiskGB != 12 ||
		reloaded.Limits.IdleTerminalSleepMins != 45 ||
		reloaded.Limits.MaxConcurrentTurns != 3 {
		t.Fatalf("unexpected reloaded global limits: %+v", reloaded.Limits)
	}

	rawAfter, _ := os.ReadFile(globalPath)
	if !strings.Contains(string(rawAfter), "max_turn_footprint_mb = 5120") {
		t.Fatalf("expected max_turn_footprint_mb in config.toml:\n%s", string(rawAfter))
	}
}

func TestValidateDriverAllowsExtendedDrivers(t *testing.T) {
	for _, d := range []string{"agy", "codex", "claude", "gemini", "opencode", "acp"} {
		if err := ValidateDriver(d); err != nil {
			t.Fatalf("expected driver %q to be valid, got %v", d, err)
		}
	}
	if err := ValidateDriver("unknown-cli"); err == nil {
		t.Fatalf("expected unsupported driver to fail validation")
	}
}

func TestNotifyConfigDefaultsLayeredMergeAndValidation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HIVE_HOME", home)

	def := DefaultConfig()
	wantEvents := []string{"human_gate", "circuit_breaker", "milestone", "decision_card"}
	if len(def.Notify.Events) != len(wantEvents) {
		t.Fatalf("unexpected default notify events: %+v", def.Notify.Events)
	}
	for i, w := range wantEvents {
		if def.Notify.Events[i] != w {
			t.Fatalf("default notify events[%d] = %q, want %q", i, def.Notify.Events[i], w)
		}
	}
	if def.Notify.HasOutbound() {
		t.Fatalf("default config should not have outbound enabled")
	}
	if !def.Notify.AllowsEvent("decision_card") || def.Notify.AllowsEvent("unknown_event") {
		t.Fatalf("unexpected AllowsEvent behavior on default config")
	}

	// RenderDefaultTOML must remain cleanly parseable and backwards compatible.
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, RepoConfigFileName), []byte(RenderDefaultTOML()), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRepoConfig(repo); err != nil {
		t.Fatalf("LoadRepoConfig(RenderDefaultTOML): %v", err)
	}

	// Layered merge: global ~/.hive/config.toml sets Feishu + inbound, repo .hive.toml adds Telegram and narrows events.
	globalTOML := `
version = 1
[notify]
feishu_webhook_url = "https://open.feishu.cn/open-apis/bot/v2/hook/abc"
feishu_secret = "sec-123"
inbound_listen_addr = "127.0.0.1:9478"
inbound_token = "tok-xyz"
`
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(globalTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	repoTOML := `
version = 1
[notify]
telegram_bot_token = "12345:AA-test"
telegram_chat_id = "-100999"
generic_webhook_url = "http://127.0.0.1:8888/hook"
events = ["decision_card", "circuit_breaker"]
`
	if err := os.WriteFile(filepath.Join(repo, RepoConfigFileName), []byte(repoTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	merged, err := LoadRepoConfig(repo)
	if err != nil {
		t.Fatalf("LoadRepoConfig(merged): %v", err)
	}
	if merged.Notify.FeishuWebhookURL != "https://open.feishu.cn/open-apis/bot/v2/hook/abc" ||
		merged.Notify.FeishuSecret != "sec-123" ||
		merged.Notify.TelegramBotToken != "12345:AA-test" ||
		merged.Notify.TelegramChatID != "-100999" ||
		merged.Notify.GenericWebhookURL != "http://127.0.0.1:8888/hook" ||
		merged.Notify.InboundListenAddr != "127.0.0.1:9478" ||
		merged.Notify.InboundToken != "tok-xyz" {
		t.Fatalf("unexpected merged notify config: %+v", merged.Notify)
	}
	if !merged.Notify.HasOutbound() {
		t.Fatalf("expected merged config HasOutbound() == true")
	}
	if !merged.Notify.AllowsEvent("decision_card") || merged.Notify.AllowsEvent("milestone") {
		t.Fatalf("expected repo events override to apply, got %+v", merged.Notify.Events)
	}

	// Validation errors on invalid URL or listen address.
	badURL := "version = 1\n[notify]\nfeishu_webhook_url = \"ftp://bad.example.com\"\n"
	if err := os.WriteFile(filepath.Join(repo, RepoConfigFileName), []byte(badURL), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRepoConfig(repo); err == nil {
		t.Fatalf("expected validation error for non-http feishu_webhook_url")
	}

	badAddr := "version = 1\n[notify]\ninbound_listen_addr = \"not-a-host-port\"\n"
	if err := os.WriteFile(filepath.Join(repo, RepoConfigFileName), []byte(badAddr), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRepoConfig(repo); err == nil {
		t.Fatalf("expected validation error for invalid inbound_listen_addr")
	}
}

func TestSaveGlobalNotifyConfigPreservesCommentsSectionsAndValidates(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HIVE_HOME", home)
	globalPath := filepath.Join(home, "config.toml")

	// 1. First save when config.toml does not exist yet -> initializes from default template and inserts [notify].
	initial := NotifyConfig{
		FeishuWebhookURL:  "https://open.feishu.cn/open-apis/bot/v2/hook/init#frag",
		FeishuSecret:      "sec#123\"quoted",
		TelegramBotToken:  "1001:AA-bot",
		TelegramChatID:    "-100888",
		GenericWebhookURL: "http://127.0.0.1:9999/hook",
		InboundListenAddr: "127.0.0.1:9478",
		InboundToken:      "tok-initial",
		Events:            []string{"decision_card", "circuit_breaker"},
	}
	if err := SaveGlobalNotifyConfig(initial); err != nil {
		t.Fatalf("SaveGlobalNotifyConfig(create): %v", err)
	}

	raw1, err := os.ReadFile(globalPath)
	if err != nil {
		t.Fatalf("read generated config.toml: %v", err)
	}
	if !strings.Contains(string(raw1), "# 可选：双向人类拍板桥配置") || !strings.Contains(string(raw1), "[limits]") {
		t.Fatalf("expected default comments and [limits] section preserved:\n%s", string(raw1))
	}

	loaded1, err := LoadGlobalConfig(globalPath)
	if err != nil {
		t.Fatalf("LoadGlobalConfig(1): %v", err)
	}
	if loaded1.Notify.FeishuWebhookURL != initial.FeishuWebhookURL ||
		loaded1.Notify.FeishuSecret != initial.FeishuSecret ||
		loaded1.Notify.TelegramBotToken != initial.TelegramBotToken ||
		loaded1.Notify.TelegramChatID != initial.TelegramChatID ||
		loaded1.Notify.GenericWebhookURL != initial.GenericWebhookURL ||
		loaded1.Notify.InboundListenAddr != initial.InboundListenAddr ||
		loaded1.Notify.InboundToken != initial.InboundToken {
		t.Fatalf("round-trip mismatch after initial save: got %+v want %+v", loaded1.Notify, initial)
	}
	if len(loaded1.Notify.Events) != 2 || loaded1.Notify.Events[0] != "decision_card" || loaded1.Notify.Events[1] != "circuit_breaker" {
		t.Fatalf("unexpected events after initial save: %+v", loaded1.Notify.Events)
	}

	// 2. Updating an existing file with custom sections, inline comments, and multi-line events array preserves everything cleanly.
	customCfg := `# 全局顶部自定义注释
version = 1

[coordinator]
driver = "codex" # 保留协调官行尾注释

[notify]
# notify 段内说明注释
feishu_webhook_url = "https://old.example.com/hook" # 飞书旧注释
events = [
  "human_gate",
  "milestone",
] # 多行事件注释

[charter]
# 红线注释
rules = ["custom-rule-keep"]
`
	customPath := filepath.Join(t.TempDir(), "custom-config.toml")
	if err := os.WriteFile(customPath, []byte(customCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	updated := NotifyConfig{
		FeishuWebhookURL:  "https://open.feishu.cn/open-apis/bot/v2/hook/updated",
		FeishuSecret:      "new-secret",
		TelegramBotToken:  "2002:BB-bot",
		TelegramChatID:    "-200777",
		GenericWebhookURL: "https://hooks.example.com/hive",
		InboundListenAddr: "127.0.0.1:9480",
		InboundToken:      "tok-updated",
		Events:            []string{"human_gate", "decision_card", "milestone"},
	}
	if err := saveNotifyConfigToPath(customPath, updated); err != nil {
		t.Fatalf("saveNotifyConfigToPath(update): %v", err)
	}

	raw2, err := os.ReadFile(customPath)
	if err != nil {
		t.Fatal(err)
	}
	text2 := string(raw2)
	for _, mustKeep := range []string{
		"# 全局顶部自定义注释",
		"# 保留协调官行尾注释",
		"# notify 段内说明注释",
		"# 飞书旧注释",
		"# 多行事件注释",
		"# 红线注释",
		`rules = ["custom-rule-keep"]`,
	} {
		if !strings.Contains(text2, mustKeep) {
			t.Fatalf("expected %q to be preserved in updated config.toml:\n%s", mustKeep, text2)
		}
	}

	loaded2, err := LoadGlobalConfig(customPath)
	if err != nil {
		t.Fatalf("LoadGlobalConfig(custom): %v", err)
	}
	if loaded2.Coordinator.Driver != "codex" || len(loaded2.Charter.Rules) != 1 || loaded2.Charter.Rules[0] != "custom-rule-keep" {
		t.Fatalf("other sections mutated unexpectedly: %+v", loaded2)
	}
	if loaded2.Notify.FeishuWebhookURL != updated.FeishuWebhookURL ||
		loaded2.Notify.InboundListenAddr != "127.0.0.1:9480" ||
		loaded2.Notify.InboundToken != "tok-updated" ||
		len(loaded2.Notify.Events) != 3 {
		t.Fatalf("updated notify values mismatch: %+v", loaded2.Notify)
	}

	// 3. Explicit empty Events slice disables all events, while nil Events falls back to defaults.
	emptyEv := updated
	emptyEv.Events = []string{}
	if err := saveNotifyConfigToPath(customPath, emptyEv); err != nil {
		t.Fatalf("saveNotifyConfigToPath(empty events): %v", err)
	}
	loadedEmpty, err := LoadGlobalConfig(customPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(loadedEmpty.Notify.Events) != 0 {
		t.Fatalf("expected explicit empty events to stay empty, got %+v", loadedEmpty.Notify.Events)
	}

	nilEv := updated
	nilEv.Events = nil
	if err := saveNotifyConfigToPath(customPath, nilEv); err != nil {
		t.Fatalf("saveNotifyConfigToPath(nil events): %v", err)
	}
	loadedNil, err := LoadGlobalConfig(customPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(loadedNil.Notify.Events) != len(DefaultNotifyEvents()) {
		t.Fatalf("expected nil events to fall back to defaults, got %+v", loadedNil.Notify.Events)
	}

	// 4. Invalid notify configs must be rejected without modifying the existing file on disk.
	beforeInvalid, _ := os.ReadFile(customPath)
	for name, bad := range map[string]NotifyConfig{
		"bad_feishu_url":  {FeishuWebhookURL: "ftp://invalid.local/hook"},
		"bad_generic_url": {GenericWebhookURL: "not-a-url"},
		"bad_listen_addr": {InboundListenAddr: "missing-port"},
		"empty_event":     {Events: []string{"milestone", "  "}},
	} {
		if err := saveNotifyConfigToPath(customPath, bad); err == nil {
			t.Fatalf("expected saveNotifyConfigToPath(%s) to fail validation", name)
		}
	}
	afterInvalid, _ := os.ReadFile(customPath)
	if string(beforeInvalid) != string(afterInvalid) {
		t.Fatalf("failed validation must not mutate existing config file on disk")
	}
}
