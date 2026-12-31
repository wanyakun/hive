package mcphub

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/BurntSushi/toml"
)

type configTarget struct {
	Agent    string
	Scope    string // "user" | "project"
	FilePath string
	Format   string // "json" | "jsonc" | "toml"
	KeyKind  string // "mcpServers" | "mcp_servers" | "opencode" | "amp"
}

func normalizeAgentKey(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "antigravity", "agy", "antigravity-cli":
		return "agy"
	case "claude", "claude-code":
		return "claude"
	case "codex", "codex-cli":
		return "codex"
	case "gemini", "gemini-cli":
		return "gemini"
	case "cursor", "cursor-agent":
		return "cursor"
	case "opencode":
		return "opencode"
	case "copilot", "github-copilot":
		return "copilot"
	case "droid", "factory":
		return "droid"
	case "grok":
		return "grok"
	case "pi":
		return "pi"
	case "amp":
		return "amp"
	case "muse":
		return "muse"
	default:
		return s
	}
}

func pathWithinWorkspace(candidate, workspace string) bool {
	c := filepath.Clean(strings.TrimSpace(candidate))
	w := filepath.Clean(strings.TrimSpace(workspace))
	if c == "" || w == "" {
		return false
	}
	if rc, err := filepath.EvalSymlinks(c); err == nil {
		c = rc
	}
	if rw, err := filepath.EvalSymlinks(w); err == nil {
		w = rw
	}
	if runtime.GOOS == "windows" {
		c = strings.ToLower(c)
		w = strings.ToLower(w)
	}
	if c == w {
		return true
	}
	sep := string(filepath.Separator)
	if !strings.HasSuffix(w, sep) {
		w += sep
	}
	return strings.HasPrefix(c, w)
}

func xdgConfigHome(homeDir string, env func(string) string) string {
	if v := strings.TrimSpace(env("XDG_CONFIG_HOME")); v != "" {
		return v
	}
	return filepath.Join(homeDir, ".config")
}

// buildDiscoveryTargets enumerates user-level and project-level MCP config files across 12 AI CLIs.
func buildDiscoveryTargets(homeDir string, projectDirs []string, env func(string) string) []configTarget {
	var out []configTarget
	seen := make(map[string]struct{})
	add := func(t configTarget) {
		if strings.TrimSpace(t.FilePath) == "" {
			return
		}
		clean := filepath.Clean(t.FilePath)
		dedup := t.Agent + "\x00" + clean
		if _, ok := seen[dedup]; ok {
			return
		}
		seen[dedup] = struct{}{}
		t.FilePath = clean
		out = append(out, t)
	}

	xdg := xdgConfigHome(homeDir, env)

	// 1. Claude Code
	claudeCfgDir := strings.TrimSpace(env("CLAUDE_CONFIG_DIR"))
	if claudeCfgDir != "" {
		add(configTarget{Agent: "claude", Scope: "user", FilePath: filepath.Join(claudeCfgDir, ".claude.json"), Format: "json", KeyKind: "mcpServers"})
		add(configTarget{Agent: "claude", Scope: "user", FilePath: filepath.Join(claudeCfgDir, ".config.json"), Format: "json", KeyKind: "mcpServers"})
	} else {
		add(configTarget{Agent: "claude", Scope: "user", FilePath: filepath.Join(homeDir, ".claude.json"), Format: "json", KeyKind: "mcpServers"})
	}

	// 2. Codex CLI
	codexHome := strings.TrimSpace(env("CODEX_HOME"))
	if codexHome == "" {
		codexHome = filepath.Join(homeDir, ".codex")
	}
	add(configTarget{Agent: "codex", Scope: "user", FilePath: filepath.Join(codexHome, "config.toml"), Format: "toml", KeyKind: "mcp_servers"})

	// 3. Antigravity (agy)
	geminiHome := strings.TrimSpace(env("GEMINI_HOME"))
	if geminiHome == "" {
		geminiHome = filepath.Join(homeDir, ".gemini")
	}
	add(configTarget{Agent: "agy", Scope: "user", FilePath: filepath.Join(geminiHome, "antigravity-cli", "mcp_config.json"), Format: "json", KeyKind: "mcpServers"})
	add(configTarget{Agent: "agy", Scope: "user", FilePath: filepath.Join(geminiHome, "antigravity", "mcp_config.json"), Format: "json", KeyKind: "mcpServers"})
	add(configTarget{Agent: "agy", Scope: "user", FilePath: filepath.Join(geminiHome, "config", "mcp_config.json"), Format: "json", KeyKind: "mcpServers"})

	// 4. Gemini CLI
	add(configTarget{Agent: "gemini", Scope: "user", FilePath: filepath.Join(geminiHome, "settings.json"), Format: "json", KeyKind: "mcpServers"})

	// 5. Cursor
	cursorDir := strings.TrimSpace(env("CURSOR_CONFIG_DIR"))
	if cursorDir == "" {
		cursorDir = filepath.Join(homeDir, ".cursor")
	}
	add(configTarget{Agent: "cursor", Scope: "user", FilePath: filepath.Join(cursorDir, "mcp.json"), Format: "json", KeyKind: "mcpServers"})

	// 6. GitHub Copilot CLI
	copilotHome := strings.TrimSpace(env("COPILOT_HOME"))
	if copilotHome == "" {
		copilotHome = filepath.Join(homeDir, ".copilot")
	}
	add(configTarget{Agent: "copilot", Scope: "user", FilePath: filepath.Join(copilotHome, "mcp-config.json"), Format: "json", KeyKind: "mcpServers"})

	// 7. OpenCode
	add(configTarget{Agent: "opencode", Scope: "user", FilePath: filepath.Join(xdg, "opencode", "opencode.json"), Format: "jsonc", KeyKind: "opencode"})
	add(configTarget{Agent: "opencode", Scope: "user", FilePath: filepath.Join(xdg, "opencode", "opencode.jsonc"), Format: "jsonc", KeyKind: "opencode"})

	// 8. Droid (Factory)
	factoryHome := strings.TrimSpace(env("FACTORY_HOME_OVERRIDE"))
	if factoryHome == "" {
		factoryHome = homeDir
	}
	add(configTarget{Agent: "droid", Scope: "user", FilePath: filepath.Join(factoryHome, ".factory", "mcp.json"), Format: "json", KeyKind: "mcpServers"})

	// 9. Grok
	grokHome := strings.TrimSpace(env("GROK_HOME"))
	if grokHome == "" {
		grokHome = filepath.Join(homeDir, ".grok")
	}
	add(configTarget{Agent: "grok", Scope: "user", FilePath: filepath.Join(grokHome, "config.toml"), Format: "toml", KeyKind: "mcp_servers"})

	// 10. Pi Coding Agent
	piDir := strings.TrimSpace(env("PI_CODING_AGENT_DIR"))
	if piDir == "" {
		piDir = filepath.Join(homeDir, ".pi", "agent")
	}
	add(configTarget{Agent: "pi", Scope: "user", FilePath: filepath.Join(piDir, "mcp.json"), Format: "json", KeyKind: "mcpServers"})

	// 11. Amp & 12. Muse
	add(configTarget{Agent: "amp", Scope: "user", FilePath: filepath.Join(xdg, "amp", "settings.json"), Format: "json", KeyKind: "amp"})
	add(configTarget{Agent: "muse", Scope: "user", FilePath: filepath.Join(xdg, "muse", "settings.json"), Format: "json", KeyKind: "mcpServers"})

	// Project-level config files across active workspaces
	for _, rawDir := range projectDirs {
		dir := strings.TrimSpace(rawDir)
		if dir == "" {
			continue
		}
		add(configTarget{Agent: "claude", Scope: "project", FilePath: filepath.Join(dir, ".mcp.json"), Format: "json", KeyKind: "mcpServers"})
		add(configTarget{Agent: "codex", Scope: "project", FilePath: filepath.Join(dir, ".codex", "config.toml"), Format: "toml", KeyKind: "mcp_servers"})
		add(configTarget{Agent: "gemini", Scope: "project", FilePath: filepath.Join(dir, ".gemini", "settings.json"), Format: "json", KeyKind: "mcpServers"})
		add(configTarget{Agent: "cursor", Scope: "project", FilePath: filepath.Join(dir, ".cursor", "mcp.json"), Format: "json", KeyKind: "mcpServers"})
		add(configTarget{Agent: "opencode", Scope: "project", FilePath: filepath.Join(dir, "opencode.json"), Format: "jsonc", KeyKind: "opencode"})
		add(configTarget{Agent: "opencode", Scope: "project", FilePath: filepath.Join(dir, "opencode.jsonc"), Format: "jsonc", KeyKind: "opencode"})
		add(configTarget{Agent: "opencode", Scope: "project", FilePath: filepath.Join(dir, ".opencode", "opencode.json"), Format: "jsonc", KeyKind: "opencode"})
		add(configTarget{Agent: "opencode", Scope: "project", FilePath: filepath.Join(dir, ".opencode", "opencode.jsonc"), Format: "jsonc", KeyKind: "opencode"})
		add(configTarget{Agent: "droid", Scope: "project", FilePath: filepath.Join(dir, ".factory", "mcp.json"), Format: "json", KeyKind: "mcpServers"})
		add(configTarget{Agent: "grok", Scope: "project", FilePath: filepath.Join(dir, ".grok", "config.toml"), Format: "toml", KeyKind: "mcp_servers"})
		add(configTarget{Agent: "pi", Scope: "project", FilePath: filepath.Join(dir, ".pi", "mcp.json"), Format: "json", KeyKind: "mcpServers"})
	}
	return out
}

type rawDiscoveredEntry struct {
	Name      string
	Transport string
	Command   string
	Args      []string
	Env       map[string]string
	URL       string
	Headers   map[string]string
	Disabled  bool
	Source    DiscoveredSource
}

// isHiveManagedBridgeEntry detects MCP entries written by Hive's own sync layer so they
// are not surfaced again as unmanaged external servers.
func isHiveManagedBridgeEntry(e rawDiscoveredEntry) bool {
	if e.Env != nil && strings.TrimSpace(e.Env["HIVE_MCP_MANAGED_ID"]) != "" {
		return true
	}
	for _, a := range e.Args {
		if a == "mcp-exec" || a == "mcp-connect" {
			return true
		}
	}
	return false
}

// stripJSONC strips // line comments, /* */ block comments, and trailing commas while
// preserving string literals (including URLs like https://...).
func stripJSONC(src string) string {
	var b strings.Builder
	b.Grow(len(src))
	inStr := false
	escaped := false
	n := len(src)
	for i := 0; i < n; i++ {
		ch := src[i]
		if inStr {
			b.WriteByte(ch)
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inStr = false
			}
			continue
		}
		if ch == '"' {
			inStr = true
			b.WriteByte(ch)
			continue
		}
		if ch == '/' && i+1 < n && src[i+1] == '/' {
			i += 2
			for i < n && src[i] != '\n' {
				i++
			}
			if i < n {
				b.WriteByte('\n')
			}
			continue
		}
		if ch == '/' && i+1 < n && src[i+1] == '*' {
			i += 2
			for i+1 < n && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			i++
			continue
		}
		b.WriteByte(ch)
	}
	// Remove trailing commas before } or ] outside strings.
	clean := b.String()
	var out strings.Builder
	out.Grow(len(clean))
	inStr = false
	escaped = false
	for i := 0; i < len(clean); i++ {
		ch := clean[i]
		if inStr {
			out.WriteByte(ch)
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inStr = false
			}
			continue
		}
		if ch == '"' {
			inStr = true
			out.WriteByte(ch)
			continue
		}
		if ch == ',' {
			j := i + 1
			for j < len(clean) && (clean[j] == ' ' || clean[j] == '\t' || clean[j] == '\r' || clean[j] == '\n') {
				j++
			}
			if j < len(clean) && (clean[j] == '}' || clean[j] == ']') {
				continue
			}
		}
		out.WriteByte(ch)
	}
	return out.String()
}

func parseConfigTarget(t configTarget) []rawDiscoveredEntry {
	data, err := os.ReadFile(t.FilePath)
	if err != nil || len(data) == 0 {
		return nil
	}

	var root map[string]any
	switch t.Format {
	case "toml":
		if _, err := toml.Decode(string(data), &root); err != nil {
			return nil
		}
	case "jsonc":
		if err := json.Unmarshal([]byte(stripJSONC(string(data))), &root); err != nil {
			return nil
		}
	default:
		if err := json.Unmarshal(data, &root); err != nil {
			return nil
		}
	}

	var rawMap map[string]any
	switch t.KeyKind {
	case "mcp_servers":
		rawMap = asStringMap(root["mcp_servers"])
		if len(rawMap) == 0 {
			rawMap = asStringMap(root["mcpServers"])
		}
	case "opencode":
		rawMap = asStringMap(root["mcp"])
		if len(rawMap) == 0 {
			rawMap = asStringMap(root["mcpServers"])
		}
	case "amp":
		rawMap = asStringMap(root["amp.mcpServers"])
		if len(rawMap) == 0 {
			rawMap = asStringMap(root["mcpServers"])
		}
	default:
		rawMap = asStringMap(root["mcpServers"])
		if len(rawMap) == 0 {
			rawMap = asStringMap(root["mcp_servers"])
		}
	}

	var entries []rawDiscoveredEntry
	appendFromMap := func(m map[string]any, scopeOverride string) {
		for name, val := range m {
			obj := asStringMap(val)
			if len(obj) == 0 {
				continue
			}
			entry, ok := parseSingleServerMap(name, obj, t)
			if !ok {
				continue
			}
			if scopeOverride != "" {
				entry.Source.Scope = scopeOverride
			}
			entries = append(entries, entry)
		}
	}

	appendFromMap(rawMap, "")

	// Claude ~/.claude.json also stores per-project MCP servers under `projects[<path>].mcpServers`.
	if t.Agent == "claude" && t.Scope == "user" {
		if projs := asStringMap(root["projects"]); len(projs) > 0 {
			for _, pval := range projs {
				pobj := asStringMap(pval)
				if pmcp := asStringMap(pobj["mcpServers"]); len(pmcp) > 0 {
					appendFromMap(pmcp, "project")
				}
			}
		}
	}

	return entries
}

func parseSingleServerMap(name string, obj map[string]any, t configTarget) (rawDiscoveredEntry, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return rawDiscoveredEntry{}, false
	}
	var e rawDiscoveredEntry
	e.Name = name
	e.Source = DiscoveredSource{
		Agent:    t.Agent,
		Scope:    t.Scope,
		FilePath: t.FilePath,
	}

	// Disabled / enabled flags across different CLIs
	if b, ok := obj["disabled"].(bool); ok && b {
		e.Disabled = true
	}
	if b, ok := obj["enabled"].(bool); ok && !b {
		e.Disabled = true
	}

	// URL-based (HTTP / SSE / Streamable HTTP)
	urlVal := firstNonEmptyString(
		asString(obj["url"]),
		asString(obj["httpUrl"]),
		asString(obj["serverUrl"]),
		asString(obj["endpoint"]),
	)
	if urlVal != "" {
		e.Transport = TransportHTTP
		e.URL = urlVal
		headers := extractStringMap(obj["headers"])
		if len(headers) == 0 {
			headers = extractStringMap(obj["http_headers"])
		}
		if len(headers) > 0 {
			e.Headers = headers
		}
		return e, true
	}

	// Command-based (stdio) — supports `command: string` or OpenCode `command: [cmd, arg1, ...]`
	switch cmdRaw := obj["command"].(type) {
	case string:
		e.Command = strings.TrimSpace(cmdRaw)
		e.Args = extractStringSlice(obj["args"])
	case []any:
		parts := extractStringSlice(cmdRaw)
		if len(parts) > 0 {
			e.Command = strings.TrimSpace(parts[0])
			if len(parts) > 1 {
				e.Args = append(e.Args, parts[1:]...)
			}
		}
		e.Args = append(e.Args, extractStringSlice(obj["args"])...)
	}
	if e.Command == "" {
		return rawDiscoveredEntry{}, false
	}
	e.Transport = TransportStdio
	envMap := extractStringMap(obj["env"])
	if len(envMap) == 0 {
		envMap = extractStringMap(obj["environment"])
	}
	if len(envMap) > 0 {
		e.Env = envMap
	}
	return e, true
}

func asStringMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asString(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func firstNonEmptyString(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func extractStringSlice(v any) []string {
	switch arr := v.(type) {
	case []string:
		out := make([]string, 0, len(arr))
		for _, s := range arr {
			out = append(out, s)
		}
		return out
	case []any:
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func extractStringMap(v any) map[string]string {
	m := asStringMap(v)
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, val := range m {
		if s, ok := val.(string); ok {
			out[k] = s
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func discoveredServerKey(e rawDiscoveredEntry) string {
	h := sha256.New()
	_, _ = h.Write([]byte(strings.ToLower(e.Name)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(e.Transport))
	_, _ = h.Write([]byte{0})
	if e.Transport == TransportHTTP {
		_, _ = h.Write([]byte(e.URL))
	} else {
		_, _ = h.Write([]byte(e.Command))
		for _, a := range e.Args {
			_, _ = h.Write([]byte{0})
			_, _ = h.Write([]byte(a))
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// DiscoverLocalServers concurrently scans all known local AI CLI config files and aggregates
// discovered MCP servers while marking entries already managed by Hive.
func DiscoverLocalServers(homeDir string, projectDirs []string, managed []ManagedServer, env func(string) string) []DiscoveredServer {
	if env == nil {
		env = os.Getenv
	}
	targets := buildDiscoveryTargets(homeDir, projectDirs, env)

	results := make([][]rawDiscoveredEntry, len(targets))
	var wg sync.WaitGroup
	for i, tgt := range targets {
		wg.Add(1)
		go func(idx int, ct configTarget) {
			defer wg.Done()
			results[idx] = parseConfigTarget(ct)
		}(i, tgt)
	}
	wg.Wait()

	managedByName := make(map[string]string, len(managed))
	for _, m := range managed {
		managedByName[strings.ToLower(strings.TrimSpace(m.Name))] = m.ID
	}

	byKey := make(map[string]*DiscoveredServer)
	var order []string
	for _, batch := range results {
		for _, e := range batch {
			if isHiveManagedBridgeEntry(e) {
				continue
			}
			key := discoveredServerKey(e)
			existing, ok := byKey[key]
			if !ok {
				ds := &DiscoveredServer{
					Key:        key,
					Name:       e.Name,
					Transport:  e.Transport,
					Command:    e.Command,
					Args:       append([]string(nil), e.Args...),
					Env:        cloneMap(e.Env),
					EnvKeys:    sortedKeys(e.Env),
					URL:        e.URL,
					Headers:    cloneMap(e.Headers),
					HeaderKeys: sortedKeys(e.Headers),
					Sources:    []DiscoveredSource{e.Source},
				}
				if mid, ok := managedByName[strings.ToLower(strings.TrimSpace(e.Name))]; ok {
					ds.AlreadyManaged = true
					ds.ManagedID = mid
				}
				byKey[key] = ds
				order = append(order, key)
				continue
			}
			// Merge additional sources and fill missing env/headers if discovered elsewhere.
			dupSource := false
			for _, src := range existing.Sources {
				if src.Agent == e.Source.Agent && src.FilePath == e.Source.FilePath {
					dupSource = true
					break
				}
			}
			if !dupSource {
				existing.Sources = append(existing.Sources, e.Source)
			}
			if len(e.Env) > 0 {
				if existing.Env == nil {
					existing.Env = make(map[string]string)
				}
				for k, v := range e.Env {
					if _, has := existing.Env[k]; !has {
						existing.Env[k] = v
					}
				}
				existing.EnvKeys = sortedKeys(existing.Env)
			}
			if len(e.Headers) > 0 {
				if existing.Headers == nil {
					existing.Headers = make(map[string]string)
				}
				for k, v := range e.Headers {
					if _, has := existing.Headers[k]; !has {
						existing.Headers[k] = v
					}
				}
				existing.HeaderKeys = sortedKeys(existing.Headers)
			}
		}
	}

	out := make([]DiscoveredServer, 0, len(order))
	for _, k := range order {
		out = append(out, *byKey[k])
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].AlreadyManaged != out[j].AlreadyManaged {
			return !out[i].AlreadyManaged
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

func cloneMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
