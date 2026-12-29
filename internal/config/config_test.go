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
	if cfg.Limits.MaxConcurrentTurns != 3 ||
		cfg.Limits.MaxTurnFootprintMB != 6144 ||
		cfg.Limits.MaxTotalTurnsFootprintMB != 10240 ||
		cfg.Limits.MaxSystemSwapMB != 12288 ||
		cfg.Limits.MinFreeDiskGB != 8 ||
		cfg.Limits.IdleTerminalSleepMins != 30 {
		t.Fatalf("unexpected default limits: %+v", cfg.Limits)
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
