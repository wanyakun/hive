package driver

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// DetectedAgentCLI describes an AI coding agent CLI detected on the local host along with
// its installation status, resolved path, and model presets for interactive UI selection.
type DetectedAgentCLI struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Binary       string   `json:"binary"`
	Path         string   `json:"path,omitempty"`
	Installed    bool     `json:"installed"`
	Supported    bool     `json:"supported"`
	DefaultModel string   `json:"default_model,omitempty"`
	Models       []string `json:"models,omitempty"`
}

type agentCLISpec struct {
	id        string
	name      string
	binary    string
	envVar    string
	supported bool
	models    []string
}

var knownAgentCLISpecs = []agentCLISpec{
	{
		id:        "agy",
		name:      "Antigravity",
		binary:    "agy",
		envVar:    "HIVE_AGY_BIN",
		supported: true,
		models: []string{
			"gemini-4-carbon-high",
			"gemini-4-neon-xhigh",
			"gemini-4-neon-high",
			"gemini-4-helium-high",
		},
	},
	{
		id:        "codex",
		name:      "OpenAI Codex",
		binary:    "codex",
		envVar:    "HIVE_CODEX_BIN",
		supported: true,
		models: []string{
			"gpt-5.4",
			"gpt-5.3-codex",
			"o3",
			"o4-mini",
		},
	},
	{
		id:        "claude",
		name:      "Claude Code",
		binary:    "claude",
		envVar:    "HIVE_CLAUDE_BIN",
		supported: true,
		models: []string{
			"opus",
			"sonnet",
			"haiku",
		},
	},
	{
		id:        "gemini",
		name:      "Gemini CLI",
		binary:    "gemini",
		envVar:    "HIVE_GEMINI_BIN",
		supported: true,
		models: []string{
			"gemini-2.5-pro",
			"gemini-2.5-flash",
			"gemini-2.5-flash-lite",
		},
	},
	{
		id:        "opencode",
		name:      "OpenCode",
		binary:    "opencode",
		envVar:    "HIVE_OPENCODE_BIN",
		supported: true,
		models: []string{
			"anthropic/claude-sonnet-4-5",
			"openai/gpt-5.4",
			"google/gemini-2.5-pro",
		},
	},
	{
		id:        "acp",
		name:      "ACP Agent",
		binary:    "acp-agent",
		envVar:    "HIVE_ACP_BIN",
		supported: true,
		models: []string{
			"default",
		},
	},
	{
		id:        "aider",
		name:      "Aider",
		binary:    "aider",
		supported: false,
	},
}

func commonCLISearchDirs(homeDir string) []string {
	var dirs []string
	if homeDir != "" {
		dirs = append(dirs,
			filepath.Join(homeDir, ".local", "bin"),
			filepath.Join(homeDir, ".cargo", "bin"),
			filepath.Join(homeDir, ".bun", "bin"),
		)
		if nvmBins, err := filepath.Glob(filepath.Join(homeDir, ".nvm", "versions", "node", "*", "bin")); err == nil && len(nvmBins) > 0 {
			sort.Sort(sort.Reverse(sort.StringSlice(nvmBins)))
			dirs = append(dirs, nvmBins...)
		}
	}
	dirs = append(dirs, "/opt/homebrew/bin", "/usr/local/bin")
	return dirs
}

func isExecutableFile(path string) bool {
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return false
	}
	return fi.Mode()&0o111 != 0
}

// ReadCodexDefaultModel reads `model = "..."` from `<homeDir>/.codex/config.toml` if present.
func ReadCodexDefaultModel(homeDir string) string {
	if strings.TrimSpace(homeDir) == "" {
		var err error
		homeDir, err = os.UserHomeDir()
		if err != nil {
			return ""
		}
	}
	raw, err := os.ReadFile(filepath.Join(homeDir, ".codex", "config.toml"))
	if err != nil {
		return ""
	}
	return parseSimpleTOMLTopLevelString(string(raw), "model")
}

func parseSimpleTOMLTopLevelString(content, key string) string {
	for _, line := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") {
			// Stop after top-level keys before entering sub-tables.
			break
		}
		eq := strings.IndexByte(trimmed, '=')
		if eq <= 0 {
			continue
		}
		k := strings.TrimSpace(trimmed[:eq])
		if k != key {
			continue
		}
		val := strings.TrimSpace(trimmed[eq+1:])
		if hash := strings.IndexByte(val, '#'); hash >= 0 {
			val = strings.TrimSpace(val[:hash])
		}
		val = strings.Trim(val, `"'`)
		return strings.TrimSpace(val)
	}
	return ""
}

func dedupStrings(list []string) []string {
	seen := make(map[string]bool, len(list))
	out := make([]string, 0, len(list))
	for _, s := range list {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// ScanInstalledAgentCLIs detects locally installed Agent CLIs across PATH and common macOS/Linux user bin dirs.
func ScanInstalledAgentCLIs() []DetectedAgentCLI {
	homeDir, _ := os.UserHomeDir()
	return ScanInstalledAgentCLIsInDirs(commonCLISearchDirs(homeDir), exec.LookPath, homeDir)
}

// ScanInstalledAgentCLIsInDirs is the deterministic, testable core of ScanInstalledAgentCLIs.
func ScanInstalledAgentCLIsInDirs(extraDirs []string, lookupFn func(string) (string, error), homeDir string) []DetectedAgentCLI {
	codexDefault := ReadCodexDefaultModel(homeDir)
	out := make([]DetectedAgentCLI, 0, len(knownAgentCLISpecs))

	for _, spec := range knownAgentCLISpecs {
		resolved := ""
		if spec.envVar != "" {
			if envVal := strings.TrimSpace(os.Getenv(spec.envVar)); envVal != "" {
				resolved = envVal
			}
		}
		if resolved == "" && lookupFn != nil {
			if p, err := lookupFn(spec.binary); err == nil && strings.TrimSpace(p) != "" {
				resolved = p
			}
		}
		if resolved == "" {
			for _, dir := range extraDirs {
				cand := filepath.Join(dir, spec.binary)
				if isExecutableFile(cand) {
					resolved = cand
					break
				}
			}
		}

		models := append([]string{}, spec.models...)
		defModel := ""
		if spec.id == "codex" && codexDefault != "" {
			defModel = codexDefault
			models = dedupStrings(append([]string{codexDefault}, models...))
		}

		out = append(out, DetectedAgentCLI{
			ID:           spec.id,
			Name:         spec.name,
			Binary:       spec.binary,
			Path:         resolved,
			Installed:    resolved != "",
			Supported:    spec.supported,
			DefaultModel: defModel,
			Models:       models,
		})
	}
	return out
}

// ResolveDriverBinary resolves a driver binary via explicit env override, PATH, or common local bin dirs.
func ResolveDriverBinary(driverID, envVar string) string {
	if envVar != "" {
		if v := strings.TrimSpace(os.Getenv(envVar)); v != "" {
			return v
		}
	}
	bin := strings.TrimSpace(driverID)
	if bin == "" {
		return ""
	}
	for _, spec := range knownAgentCLISpecs {
		if spec.id == bin && spec.binary != "" {
			bin = spec.binary
			break
		}
	}
	if p, err := exec.LookPath(bin); err == nil && p != "" {
		return p
	}
	homeDir, _ := os.UserHomeDir()
	for _, dir := range commonCLISearchDirs(homeDir) {
		cand := filepath.Join(dir, bin)
		if isExecutableFile(cand) {
			return cand
		}
	}
	return bin
}

// NewDefaultDrivers returns all built-in first-class headless drivers keyed by canonical driver ID.
func NewDefaultDrivers() map[string]Driver {
	return map[string]Driver{
		"agy":      NewAgyDriver(),
		"codex":    NewCodexDriver(),
		"claude":   NewClaudeDriver(),
		"gemini":   NewGeminiDriver(),
		"opencode": NewOpenCodeDriver(),
		"acp":      NewACPDriver(),
	}
}

// SupportedAgentCLIs returns all first-class supported drivers (`agy`, `codex`, `claude`, `gemini`, `opencode`, `acp`)
// ordered with locally installed CLIs first while preserving canonical order.
func SupportedAgentCLIs() []DetectedAgentCLI {
	all := ScanInstalledAgentCLIs()
	var installed, missing []DetectedAgentCLI
	for _, c := range all {
		if !c.Supported {
			continue
		}
		if c.Installed {
			installed = append(installed, c)
		} else {
			missing = append(missing, c)
		}
	}
	return append(installed, missing...)
}

// ModelPresetsForDriver returns the ordered model presets for driverID (without the leading empty default sentinel).
func ModelPresetsForDriver(driverID string) ([]string, string) {
	id := strings.ToLower(strings.TrimSpace(driverID))
	for _, c := range ScanInstalledAgentCLIs() {
		if c.ID == id {
			return c.Models, c.DefaultModel
		}
	}
	return nil, ""
}
