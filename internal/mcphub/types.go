package mcphub

import "time"

// TransportKind identifies how an MCP server is reached.
const (
	TransportStdio = "stdio"
	TransportHTTP  = "http"
)

// SupportedAgentSpecs lists the primary AI CLIs that Hive can discover from and sync into.
var SyncableAgents = []string{"claude", "codex", "agy", "gemini", "cursor", "opencode", "copilot"}

// ManagedServer is a Hive-managed MCP server entry stored in <HIVE_HOME>/mcp-servers.json.
// Sensitive Env and Headers values stay inside HIVE_HOME (0600) and are never leaked in
// plaintext into external agent config files; instead Hive injects `hive mcp-exec` or
// routes through the local hived authenticated HTTP proxy.
type ManagedServer struct {
	ID                    string            `json:"id"`
	Name                  string            `json:"name"`
	Transport             string            `json:"transport"` // "stdio" | "http"
	Command               string            `json:"command,omitempty"`
	Args                  []string          `json:"args,omitempty"`
	Env                   map[string]string `json:"env,omitempty"`
	URL                   string            `json:"url,omitempty"`
	Headers               map[string]string `json:"headers,omitempty"`
	Enabled               bool              `json:"enabled"`
	DisabledAgents        []string          `json:"disabled_agents,omitempty"`
	Workspaces            []string          `json:"workspaces,omitempty"`
	SharedProcess         bool              `json:"shared_process,omitempty"`
	NormalizeSchemaForAgy bool              `json:"normalize_schema_for_agy,omitempty"`
	SourceHint            string            `json:"source_hint,omitempty"`
	CreatedAt             int64             `json:"created_at"`
	UpdatedAt             int64             `json:"updated_at"`
}

// ManagedServerView is the sanitized DTO returned to the UI (secrets masked to key names,
// enriched with live shared-process status and effective delivery mode).
type ManagedServerView struct {
	ID                    string               `json:"id"`
	Name                  string               `json:"name"`
	Transport             string               `json:"transport"`
	Command               string               `json:"command,omitempty"`
	Args                  []string             `json:"args,omitempty"`
	EnvKeys               []string             `json:"env_keys,omitempty"`
	HasSecrets            bool                 `json:"has_secrets"`
	URL                   string               `json:"url,omitempty"`
	HeaderKeys            []string             `json:"header_keys,omitempty"`
	Enabled               bool                 `json:"enabled"`
	DisabledAgents        []string             `json:"disabled_agents,omitempty"`
	Workspaces            []string             `json:"workspaces,omitempty"`
	SharedProcess         bool                 `json:"shared_process"`
	NormalizeSchemaForAgy bool                 `json:"normalize_schema_for_agy"`
	DeliveryMode          string               `json:"delivery_mode"` // "direct" | "exec_wrapper" | "shared_proxy" | "http_proxy"
	SourceHint            string               `json:"source_hint,omitempty"`
	SharedRuntime         *SharedProcessStatus `json:"shared_runtime,omitempty"`
	CreatedAt             int64                `json:"created_at"`
	UpdatedAt             int64                `json:"updated_at"`
}

// DiscoveredSource tracks which agent config file defined a discovered MCP server.
type DiscoveredSource struct {
	Agent    string `json:"agent"`
	Scope    string `json:"scope"` // "user" | "project"
	FilePath string `json:"file_path"`
	Disabled bool   `json:"disabled,omitempty"`
}

// DiscoveredServer represents an MCP server auto-discovered from local AI CLI config files.
type DiscoveredServer struct {
	Key            string             `json:"key"`
	Name           string             `json:"name"`
	Transport      string             `json:"transport"`
	Command        string             `json:"command,omitempty"`
	Args           []string           `json:"args,omitempty"`
	Env            map[string]string  `json:"-"`
	EnvKeys        []string           `json:"env_keys,omitempty"`
	URL            string             `json:"url,omitempty"`
	Headers        map[string]string  `json:"-"`
	HeaderKeys     []string           `json:"header_keys,omitempty"`
	Sources        []DiscoveredSource `json:"sources"`
	AlreadyManaged bool               `json:"already_managed"`
	ManagedID      string             `json:"managed_id,omitempty"`
}

// SharedProcessStatus describes a live shared stdio MCP process hosted by hived.
type SharedProcessStatus struct {
	ServerID     string `json:"server_id"`
	ServerName   string `json:"server_name"`
	Running      bool   `json:"running"`
	PID          int    `json:"pid,omitempty"`
	StartedAt    int64  `json:"started_at,omitempty"`
	RequestCount int64  `json:"request_count"`
	LastError    string `json:"last_error,omitempty"`
}

// ToolSummary is a single MCP tool discovered via `tools/list`.
type ToolSummary struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// InspectResult holds the result of a live `initialize` + `tools/list` probe.
type InspectResult struct {
	Name       string        `json:"name"`
	Transport  string        `json:"transport"`
	OK         bool          `json:"ok"`
	LatencyMs  int64         `json:"latency_ms"`
	ServerInfo string        `json:"server_info,omitempty"`
	Tools      []ToolSummary `json:"tools,omitempty"`
	Error      string        `json:"error,omitempty"`
}

// OverviewResponse is returned by RPC `mcp.overview`.
type OverviewResponse struct {
	ProxyRunning    bool                 `json:"proxy_running"`
	ProxyBaseURL    string               `json:"proxy_base_url,omitempty"`
	SyncableAgents  []string             `json:"syncable_agents"`
	InstalledAgents []string             `json:"installed_agents"`
	Managed         []ManagedServerView  `json:"managed"`
	Discovered      []DiscoveredServer   `json:"discovered"`
	SharedProcesses []SharedProcessStatus `json:"shared_processes,omitempty"`
	ScannedAt       int64                `json:"scanned_at"`
}

// ConnectRequest is sent by `hive mcp-exec` / `hive mcp-connect` to hived.
type ConnectRequest struct {
	ID        string `json:"id"`
	Agent     string `json:"agent"`
	Workspace string `json:"workspace,omitempty"`
}

// ConnectResponse tells the CLI bridge how to connect to the requested managed MCP server.
type ConnectResponse struct {
	On                    bool              `json:"on"`
	Reason                string            `json:"reason,omitempty"`
	Mode                  string            `json:"mode,omitempty"` // "exec" | "proxy_http" | "direct_http"
	Name                  string            `json:"name,omitempty"`
	Command               string            `json:"command,omitempty"`
	Args                  []string          `json:"args,omitempty"`
	Env                   map[string]string `json:"env,omitempty"`
	URL                   string            `json:"url,omitempty"`
	Headers               map[string]string `json:"headers,omitempty"`
	NormalizeSchemaForAgy bool              `json:"normalize_schema_for_agy,omitempty"`
}

// SyncResult summarizes syncing Hive-managed MCP servers into one target agent config file.
type SyncResult struct {
	Agent    string   `json:"agent"`
	FilePath string   `json:"file_path"`
	Added    []string `json:"added,omitempty"`
	Updated  []string `json:"updated,omitempty"`
	Removed  []string `json:"removed,omitempty"`
	Skipped  bool     `json:"skipped,omitempty"`
	Error    string   `json:"error,omitempty"`
}

// UpsertRequest creates or updates a managed MCP server.
type UpsertRequest struct {
	ID                    string            `json:"id,omitempty"`
	Name                  string            `json:"name"`
	Transport             string            `json:"transport"`
	Command               string            `json:"command,omitempty"`
	Args                  []string          `json:"args,omitempty"`
	Env                   map[string]string `json:"env,omitempty"`
	KeepExistingEnv       bool              `json:"keep_existing_env,omitempty"`
	URL                   string            `json:"url,omitempty"`
	Headers               map[string]string `json:"headers,omitempty"`
	KeepExistingHeaders   bool              `json:"keep_existing_headers,omitempty"`
	Enabled               *bool             `json:"enabled,omitempty"`
	DisabledAgents        []string          `json:"disabled_agents,omitempty"`
	Workspaces            []string          `json:"workspaces,omitempty"`
	SharedProcess         *bool             `json:"shared_process,omitempty"`
	NormalizeSchemaForAgy *bool             `json:"normalize_schema_for_agy,omitempty"`
	SourceHint            string            `json:"source_hint,omitempty"`
}

// EffectiveDeliveryMode computes how Hive delivers a managed server to native agents.
func (s *ManagedServer) EffectiveDeliveryMode() string {
	if s.Transport == TransportHTTP {
		if len(s.Headers) > 0 {
			return "http_proxy"
		}
		return "direct"
	}
	if s.SharedProcess {
		return "shared_proxy"
	}
	if len(s.Env) > 0 {
		return "exec_wrapper"
	}
	return "direct"
}

// IsEnabledFor reports whether this managed server is enabled for the given agent and workspace.
func (s *ManagedServer) IsEnabledFor(agent, workspace string) bool {
	if !s.Enabled {
		return false
	}
	normAgent := normalizeAgentKey(agent)
	for _, off := range s.DisabledAgents {
		if normalizeAgentKey(off) == normAgent && normAgent != "" {
			return false
		}
	}
	if len(s.Workspaces) == 0 {
		return true
	}
	if workspace == "" {
		return false
	}
	for _, ws := range s.Workspaces {
		if pathWithinWorkspace(workspace, ws) {
			return true
		}
	}
	return false
}

type storeFile struct {
	Version int             `json:"version"`
	Servers []ManagedServer `json:"servers"`
}

func nowUnix() int64 {
	return time.Now().Unix()
}
