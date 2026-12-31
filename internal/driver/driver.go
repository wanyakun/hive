package driver

import (
	"context"
	"os"
	"strings"

	"github.com/wanyakun/hive/internal/store"
	"github.com/wanyakun/hive/internal/sysproc"
)

// NormalizedEvent is the unified structured stream event emitted by all headless drivers.
type NormalizedEvent struct {
	Kind      string // thinking | text | tool_call | tool_result | quota_halt | error
	Summary   string
	Detail    string
	TokensIn  int
	TokensOut int
}

// TurnRequest holds all isolated runtime inputs for a single headless agent turn.
type TurnRequest struct {
	SessionID   string
	SessionName string
	RepoRoot    string
	WorkDir     string
	ExtraDirs   []string
	SocketPath  string
	HiveHome    string
	TurnID      string
	Member      store.Member
	Prompt      string
	MCPServers  []map[string]any
}

// TurnHooks provides real-time callbacks during headless turn execution.
type TurnHooks struct {
	OnPID             func(pid int)
	OnNativeSessionID func(nativeID string)
	OnEvent           func(ev NormalizedEvent)
}

// TurnResult captures the final outcome of a single headless turn.
type TurnResult struct {
	NativeSessionID string
	TokensIn        int
	TokensOut       int
	QuotaHalted     bool
	QuotaReason     string
}

// Driver abstracts headless execution of heterogeneous AI CLIs (agy, codex, etc.).
type Driver interface {
	Name() string
	RunTurn(ctx context.Context, req TurnRequest, hooks TurnHooks) (*TurnResult, error)
}

var quotaPatterns = []string{
	"resource_exhausted",
	"rate_limit_exceeded",
	"usage_limit_reached",
	"insufficient_quota",
	"quota exceeded",
	"exceeded your current quota",
	"weekly limit",
	"out of credits",
	"http 429",
	"status 429",
	"status code 429",
	"429 too many requests",
}

// DetectQuotaError inspects error text or stderr for 429 / quota exhaustion signals.
func DetectQuotaError(text string) (bool, string) {
	lower := strings.ToLower(text)
	for _, pat := range quotaPatterns {
		if strings.Contains(lower, pat) {
			return true, strings.TrimSpace(truncateSummary(text, 240))
		}
	}
	return false, ""
}

func buildIsolatedEnv(req TurnRequest) []string {
	enrichedPath := sysproc.EnsureEnrichedProcessPath()
	env := os.Environ()
	overrides := map[string]string{
		"HIVE_SESSION_ID": req.SessionID,
		"HIVE_AGENT_NAME": req.Member.Name,
		"HIVE_AGENT":      req.Member.Name,
		"HIVE_TURN_ID":    req.TurnID,
	}
	if enrichedPath != "" {
		overrides["PATH"] = enrichedPath
	}
	if req.SocketPath != "" {
		overrides["HIVE_SOCKET"] = req.SocketPath
	}
	if req.HiveHome != "" {
		overrides["HIVE_HOME"] = req.HiveHome
	}
	if len(req.ExtraDirs) > 0 {
		overrides["HIVE_EXTRA_DIRS"] = strings.Join(req.ExtraDirs, string(os.PathListSeparator))
	}

	out := make([]string, 0, len(env)+len(overrides))
	for _, kv := range env {
		if idx := strings.IndexByte(kv, '='); idx > 0 {
			if _, replace := overrides[kv[:idx]]; replace {
				continue
			}
		}
		out = append(out, kv)
	}
	for k, v := range overrides {
		out = append(out, k+"="+v)
	}
	return out
}

func truncateSummary(s string, maxRunes int) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " "))
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "..."
}

func strField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func intField(m map[string]any, keys ...string) int {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			switch n := v.(type) {
			case float64:
				return int(n)
			case int:
				return n
			}
		}
	}
	return 0
}
