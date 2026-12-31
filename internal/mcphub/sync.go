package mcphub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// DetectInstalledAgents returns the subset of SyncableAgents that either have a CLI binary
// on PATH or an existing user config directory on disk.
func DetectInstalledAgents(homeDir string, env func(string) string) []string {
	if env == nil {
		env = os.Getenv
	}
	var installed []string
	for _, agent := range SyncableAgents {
		if isAgentInstalled(agent, homeDir, env) {
			installed = append(installed, agent)
		}
	}
	return installed
}

func isAgentInstalled(agent, homeDir string, env func(string) string) bool {
	var bins []string
	var dirs []string
	xdg := xdgConfigHome(homeDir, env)
	switch normalizeAgentKey(agent) {
	case "claude":
		bins = []string{"claude"}
		dirs = []string{filepath.Join(homeDir, ".claude"), filepath.Join(homeDir, ".claude.json")}
	case "codex":
		bins = []string{"codex"}
		codexHome := strings.TrimSpace(env("CODEX_HOME"))
		if codexHome == "" {
			codexHome = filepath.Join(homeDir, ".codex")
		}
		dirs = []string{codexHome}
	case "agy":
		bins = []string{"agy"}
		dirs = []string{filepath.Join(homeDir, ".gemini", "antigravity-cli"), filepath.Join(homeDir, ".gemini", "antigravity")}
	case "gemini":
		bins = []string{"gemini"}
		dirs = []string{filepath.Join(homeDir, ".gemini", "settings.json")}
	case "cursor":
		bins = []string{"cursor-agent", "cursor"}
		dirs = []string{filepath.Join(homeDir, ".cursor")}
	case "opencode":
		bins = []string{"opencode"}
		dirs = []string{filepath.Join(xdg, "opencode")}
	case "copilot":
		bins = []string{"copilot"}
		dirs = []string{filepath.Join(homeDir, ".copilot")}
	}
	for _, b := range bins {
		if _, err := exec.LookPath(b); err == nil {
			return true
		}
	}
	for _, d := range dirs {
		if _, err := os.Stat(d); err == nil {
			return true
		}
	}
	return false
}

// primaryUserConfigTarget returns the canonical user-level config file where Hive syncs
// managed MCP servers for a given native AI CLI.
func primaryUserConfigTarget(agent, homeDir string, env func(string) string) (configTarget, error) {
	if env == nil {
		env = os.Getenv
	}
	xdg := xdgConfigHome(homeDir, env)
	switch normalizeAgentKey(agent) {
	case "claude":
		claudeCfgDir := strings.TrimSpace(env("CLAUDE_CONFIG_DIR"))
		path := filepath.Join(homeDir, ".claude.json")
		if claudeCfgDir != "" {
			path = filepath.Join(claudeCfgDir, ".claude.json")
		}
		return configTarget{Agent: "claude", Scope: "user", FilePath: path, Format: "json", KeyKind: "mcpServers"}, nil
	case "codex":
		codexHome := strings.TrimSpace(env("CODEX_HOME"))
		if codexHome == "" {
			codexHome = filepath.Join(homeDir, ".codex")
		}
		return configTarget{Agent: "codex", Scope: "user", FilePath: filepath.Join(codexHome, "config.toml"), Format: "toml", KeyKind: "mcp_servers"}, nil
	case "agy":
		geminiHome := strings.TrimSpace(env("GEMINI_HOME"))
		if geminiHome == "" {
			geminiHome = filepath.Join(homeDir, ".gemini")
		}
		// Prefer existing agy config file location; default to ~/.gemini/antigravity-cli/mcp_config.json
		candidates := []string{
			filepath.Join(geminiHome, "antigravity-cli", "mcp_config.json"),
			filepath.Join(geminiHome, "antigravity", "mcp_config.json"),
			filepath.Join(geminiHome, "config", "mcp_config.json"),
		}
		chosen := candidates[0]
		for _, c := range candidates {
			if _, err := os.Stat(c); err == nil {
				chosen = c
				break
			}
		}
		return configTarget{Agent: "agy", Scope: "user", FilePath: chosen, Format: "json", KeyKind: "mcpServers"}, nil
	case "gemini":
		geminiHome := strings.TrimSpace(env("GEMINI_HOME"))
		if geminiHome == "" {
			geminiHome = filepath.Join(homeDir, ".gemini")
		}
		return configTarget{Agent: "gemini", Scope: "user", FilePath: filepath.Join(geminiHome, "settings.json"), Format: "json", KeyKind: "mcpServers"}, nil
	case "cursor":
		cursorDir := strings.TrimSpace(env("CURSOR_CONFIG_DIR"))
		if cursorDir == "" {
			cursorDir = filepath.Join(homeDir, ".cursor")
		}
		return configTarget{Agent: "cursor", Scope: "user", FilePath: filepath.Join(cursorDir, "mcp.json"), Format: "json", KeyKind: "mcpServers"}, nil
	case "opencode":
		return configTarget{Agent: "opencode", Scope: "user", FilePath: filepath.Join(xdg, "opencode", "opencode.json"), Format: "jsonc", KeyKind: "opencode"}, nil
	case "copilot":
		copilotHome := strings.TrimSpace(env("COPILOT_HOME"))
		if copilotHome == "" {
			copilotHome = filepath.Join(homeDir, ".copilot")
		}
		return configTarget{Agent: "copilot", Scope: "user", FilePath: filepath.Join(copilotHome, "mcp-config.json"), Format: "json", KeyKind: "mcpServers"}, nil
	default:
		return configTarget{}, fmt.Errorf("unsupported sync target agent: %s", agent)
	}
}

// buildAgentEntryPayload generates the exact config object to write into a native CLI's
// config file for a Hive-managed server, automatically choosing direct launch, `hive mcp-exec`
// (secret isolation), or `hive mcp-connect` (shared process / authenticated HTTP proxy / agy schema fix).
func buildAgentEntryPayload(srv ManagedServer, agent, hiveBin, hiveHome string) map[string]any {
	normAgent := normalizeAgentKey(agent)
	mode := srv.EffectiveDeliveryMode()

	// Always route through `hive mcp-connect` for shared processes, authenticated HTTP proxies,
	// or when targeting Antigravity with schema normalization enabled.
	useBridge := mode == "shared_proxy" || mode == "http_proxy" || (normAgent == "agy" && srv.NormalizeSchemaForAgy)
	useExec := !useBridge && mode == "exec_wrapper"

	baseEnv := map[string]string{
		"HIVE_MCP_MANAGED_ID": srv.ID,
	}
	if strings.TrimSpace(hiveHome) != "" {
		baseEnv["HIVE_HOME"] = hiveHome
	}

	if normAgent == "opencode" {
		if useBridge {
			return map[string]any{
				"type":        "local",
				"command":     []string{hiveBin, "mcp-connect", "--id", srv.ID, "--agent", normAgent},
				"environment": baseEnv,
				"enabled":     true,
			}
		}
		if useExec {
			return map[string]any{
				"type":        "local",
				"command":     []string{hiveBin, "mcp-exec", "--id", srv.ID, "--agent", normAgent},
				"environment": baseEnv,
				"enabled":     true,
			}
		}
		if srv.Transport == TransportHTTP {
			return map[string]any{
				"type":    "remote",
				"url":     srv.URL,
				"enabled": true,
			}
		}
		cmdSlice := append([]string{srv.Command}, srv.Args...)
		return map[string]any{
			"type":        "local",
			"command":     cmdSlice,
			"environment": baseEnv,
			"enabled":     true,
		}
	}

	// Standard JSON / TOML CLI schema (Claude, Codex, Agy, Gemini, Cursor, Copilot)
	if useBridge {
		return map[string]any{
			"command": hiveBin,
			"args":    []string{"mcp-connect", "--id", srv.ID, "--agent", normAgent},
			"env":     baseEnv,
		}
	}
	if useExec {
		return map[string]any{
			"command": hiveBin,
			"args":    []string{"mcp-exec", "--id", srv.ID, "--agent", normAgent},
			"env":     baseEnv,
		}
	}
	if srv.Transport == TransportHTTP {
		// Note: unauthenticated HTTP MCPs carry no secrets, so direct URL is safe.
		if normAgent == "agy" {
			return map[string]any{
				"serverUrl": srv.URL,
			}
		}
		return map[string]any{
			"url": srv.URL,
		}
	}
	return map[string]any{
		"command": srv.Command,
		"args":    append([]string(nil), srv.Args...),
		"env":     baseEnv,
	}
}

func entryHasHiveMarker(v any) (string, bool) {
	m := asStringMap(v)
	if len(m) == 0 {
		return "", false
	}
	for _, key := range []string{"env", "environment"} {
		if em := asStringMap(m[key]); len(em) > 0 {
			if id := asString(em["HIVE_MCP_MANAGED_ID"]); id != "" {
				return id, true
			}
		}
	}
	args := extractStringSlice(m["args"])
	for i, a := range args {
		if a == "mcp-exec" || a == "mcp-connect" {
			for j := i + 1; j+1 < len(args); j++ {
				if args[j] == "--id" {
					return args[j+1], true
				}
			}
			return "", true
		}
	}
	return "", false
}

// SyncManagedToAgent reconciles all Hive-managed MCP servers into a single native AI CLI's
// user config file without clobbering unrelated user settings or non-Hive MCP entries.
func SyncManagedToAgent(agent string, managed []ManagedServer, homeDir, hiveBin, hiveHome string, env func(string) string) SyncResult {
	normAgent := normalizeAgentKey(agent)
	target, err := primaryUserConfigTarget(normAgent, homeDir, env)
	res := SyncResult{Agent: normAgent, FilePath: target.FilePath}
	if err != nil {
		res.Error = err.Error()
		return res
	}

	if strings.TrimSpace(hiveBin) == "" {
		hiveBin = "hive"
	}

	// Filter servers that should be synced to this agent (global user-level sync includes
	// enabled servers not disabled for this agent; workspace-scoped servers still register
	// via bridge/exec so runtime workspace check enforces scoping accurately).
	desired := make(map[string]ManagedServer)
	for _, srv := range managed {
		if !srv.Enabled {
			continue
		}
		disabledForAgent := false
		for _, off := range srv.DisabledAgents {
			if normalizeAgentKey(off) == normAgent {
				disabledForAgent = true
				break
			}
		}
		if disabledForAgent {
			continue
		}
		desired[srv.Name] = srv
	}

	// Load existing file preserving all unrelated top-level keys.
	root := make(map[string]any)
	rawBytes, readErr := os.ReadFile(target.FilePath)
	if readErr == nil && len(bytes.TrimSpace(rawBytes)) > 0 {
		switch target.Format {
		case "toml":
			if _, err := toml.Decode(string(rawBytes), &root); err != nil {
				res.Error = fmt.Sprintf("解析 %s 失败: %v", target.FilePath, err)
				return res
			}
		case "jsonc":
			if err := json.Unmarshal([]byte(stripJSONC(string(rawBytes))), &root); err != nil {
				res.Error = fmt.Sprintf("解析 %s 失败: %v", target.FilePath, err)
				return res
			}
		default:
			if err := json.Unmarshal(rawBytes, &root); err != nil {
				res.Error = fmt.Sprintf("解析 %s 失败: %v", target.FilePath, err)
				return res
			}
		}
	} else if len(desired) == 0 {
		// Nothing to sync and file does not exist yet -> leave untouched.
		res.Skipped = true
		return res
	}

	sectionKey := "mcpServers"
	if target.KeyKind == "mcp_servers" {
		sectionKey = "mcp_servers"
	} else if target.KeyKind == "opencode" {
		sectionKey = "mcp"
	}

	serversMap := asStringMap(root[sectionKey])
	if serversMap == nil {
		serversMap = make(map[string]any)
	}

	changed := false

	// 1. Remove stale Hive-managed entries that were deleted or disabled for this agent.
	for existingName, existingVal := range serversMap {
		if _, isManaged := entryHasHiveMarker(existingVal); isManaged {
			if _, stillWanted := desired[existingName]; !stillWanted {
				delete(serversMap, existingName)
				res.Removed = append(res.Removed, existingName)
				changed = true
			}
		}
	}

	// 2. Upsert desired Hive-managed entries (never overwrite a non-Hive entry of different shape
	// unless user explicitly migrated/managed the same name in Hive).
	desiredNames := make([]string, 0, len(desired))
	for name := range desired {
		desiredNames = append(desiredNames, name)
	}
	sort.Strings(desiredNames)

	for _, name := range desiredNames {
		srv := desired[name]
		payload := buildAgentEntryPayload(srv, normAgent, hiveBin, hiveHome)
		prev, existed := serversMap[name]
		if !existed {
			serversMap[name] = payload
			res.Added = append(res.Added, name)
			changed = true
			continue
		}
		prevJSON, _ := json.Marshal(prev)
		nextJSON, _ := json.Marshal(payload)
		if !bytes.Equal(prevJSON, nextJSON) {
			serversMap[name] = payload
			res.Updated = append(res.Updated, name)
			changed = true
		}
	}

	if !changed {
		return res
	}

	root[sectionKey] = serversMap
	if err := writeConfigAtomically(target.FilePath, target.Format, root); err != nil {
		res.Error = err.Error()
		return res
	}
	sort.Strings(res.Removed)
	return res
}

// RemoveEntryFromSourceFile removes a specific named MCP entry from an external agent config
// file (used when migrating/moving a discovered MCP server into Hive unified management).
func RemoveEntryFromSourceFile(source DiscoveredSource, serverName string) error {
	rawBytes, err := os.ReadFile(source.FilePath)
	if err != nil {
		return err
	}
	format := "json"
	if strings.HasSuffix(strings.ToLower(source.FilePath), ".toml") {
		format = "toml"
	} else if strings.HasSuffix(strings.ToLower(source.FilePath), ".jsonc") {
		format = "jsonc"
	}
	root := make(map[string]any)
	switch format {
	case "toml":
		if _, err := toml.Decode(string(rawBytes), &root); err != nil {
			return err
		}
	case "jsonc":
		if err := json.Unmarshal([]byte(stripJSONC(string(rawBytes))), &root); err != nil {
			return err
		}
	default:
		if err := json.Unmarshal(rawBytes, &root); err != nil {
			return err
		}
	}

	removed := false
	for _, key := range []string{"mcpServers", "mcp_servers", "mcp", "amp.mcpServers"} {
		if m := asStringMap(root[key]); len(m) > 0 {
			if _, ok := m[serverName]; ok {
				delete(m, serverName)
				root[key] = m
				removed = true
			}
		}
	}
	if !removed {
		return nil
	}
	return writeConfigAtomically(source.FilePath, format, root)
}

func writeConfigAtomically(filePath, format string, root map[string]any) error {
	if err := os.MkdirAll(filepath.Dir(filePath), 0o755); err != nil {
		return fmt.Errorf("创建配置目录失败: %w", err)
	}
	var out []byte
	var err error
	if format == "toml" {
		var buf bytes.Buffer
		enc := toml.NewEncoder(&buf)
		if err = enc.Encode(root); err != nil {
			return fmt.Errorf("编码 TOML 失败: %w", err)
		}
		out = buf.Bytes()
	} else {
		out, err = json.MarshalIndent(root, "", "  ")
		if err != nil {
			return fmt.Errorf("编码 JSON 失败: %w", err)
		}
		out = append(out, '\n')
	}
	tmp := filePath + ".hive-tmp"
	if err := os.WriteFile(tmp, out, 0o600); err != nil {
		return fmt.Errorf("写入临时配置失败: %w", err)
	}
	if err := os.Rename(tmp, filePath); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("替换配置文件失败: %w", err)
	}
	return nil
}
