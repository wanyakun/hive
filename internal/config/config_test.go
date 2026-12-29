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
