package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/wanyakun/hive/internal/mcphub"
)

// MCPHub returns the daemon's MCP Hub instance (guaranteed non-nil after NewServer).
func (s *Server) MCPHub() *mcphub.Hub {
	return s.mcpHub
}

func (s *Server) collectKnownProjectDirs(ctx context.Context, explicit []string) []string {
	seen := make(map[string]struct{})
	var out []string
	push := func(p string) {
		t := strings.TrimSpace(p)
		if t == "" {
			return
		}
		if _, ok := seen[t]; ok {
			return
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	for _, p := range explicit {
		push(p)
	}
	if sessions, err := s.store.ListSessions(ctx, "", false); err == nil {
		for _, sess := range sessions {
			push(sess.RepoRoot)
		}
	}
	return out
}

// DispatchMCPRPC routes all `mcp.*` RPC methods handled by hived's MCP Hub.
func (s *Server) DispatchMCPRPC(ctx context.Context, req RPCRequest) (RPCResponse, bool) {
	if !strings.HasPrefix(req.Method, "mcp.") {
		return RPCResponse{}, false
	}
	if s.mcpHub == nil {
		return RPCResponse{
			ID:    req.ID,
			OK:    false,
			Error: &RPCError{Code: "MCP_HUB_UNAVAILABLE", Message: "MCP Hub 未初始化"},
		}, true
	}

	switch req.Method {
	case "mcp.overview":
		var p struct {
			ProjectDirs []string `json:"project_dirs"`
		}
		if len(req.Params) > 0 {
			_ = json.Unmarshal(req.Params, &p)
		}
		dirs := s.collectKnownProjectDirs(ctx, p.ProjectDirs)
		return okResp(req.ID, s.mcpHub.Overview(dirs)), true

	case "mcp.upsert":
		var p mcphub.UpsertRequest
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(req.ID, err), true
		}
		view, err := s.mcpHub.Upsert(p)
		if err != nil {
			return errResp(req.ID, err), true
		}
		return okResp(req.ID, map[string]any{"server": view}), true

	case "mcp.delete":
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(req.ID, err), true
		}
		if err := s.mcpHub.Delete(p.ID); err != nil {
			return errResp(req.ID, err), true
		}
		return okResp(req.ID, map[string]any{"deleted": p.ID}), true

	case "mcp.toggle_enabled":
		var p struct {
			ID      string `json:"id"`
			Enabled bool   `json:"enabled"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(req.ID, err), true
		}
		view, err := s.mcpHub.SetEnabled(p.ID, p.Enabled)
		if err != nil {
			return errResp(req.ID, err), true
		}
		return okResp(req.ID, map[string]any{"server": view}), true

	case "mcp.toggle_agent":
		var p struct {
			ID      string `json:"id"`
			Agent   string `json:"agent"`
			Enabled bool   `json:"enabled"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(req.ID, err), true
		}
		view, err := s.mcpHub.SetAgentEnabled(p.ID, p.Agent, p.Enabled)
		if err != nil {
			return errResp(req.ID, err), true
		}
		return okResp(req.ID, map[string]any{"server": view}), true

	case "mcp.toggle_shared":
		var p struct {
			ID     string `json:"id"`
			Shared bool   `json:"shared"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(req.ID, err), true
		}
		view, err := s.mcpHub.SetSharedProcess(p.ID, p.Shared)
		if err != nil {
			return errResp(req.ID, err), true
		}
		return okResp(req.ID, map[string]any{"server": view}), true

	case "mcp.import":
		var p struct {
			Key         string   `json:"key"`
			Move        bool     `json:"move"`
			ProjectDirs []string `json:"project_dirs"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(req.ID, err), true
		}
		dirs := s.collectKnownProjectDirs(ctx, p.ProjectDirs)
		view, err := s.mcpHub.ImportDiscovered(p.Key, p.Move, dirs)
		if err != nil {
			return errResp(req.ID, err), true
		}
		return okResp(req.ID, map[string]any{"server": view}), true

	case "mcp.sync":
		var p struct {
			Agents []string `json:"agents"`
		}
		if len(req.Params) > 0 {
			_ = json.Unmarshal(req.Params, &p)
		}
		results := s.mcpHub.SyncAgents(p.Agents)
		return okResp(req.ID, map[string]any{"results": results}), true

	case "mcp.connect":
		var p mcphub.ConnectRequest
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(req.ID, err), true
		}
		return okResp(req.ID, s.mcpHub.Connect(p)), true

	case "mcp.inspect":
		var p struct {
			ID            string   `json:"id"`
			DiscoveredKey string   `json:"discovered_key"`
			ProjectDirs   []string `json:"project_dirs"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(req.ID, err), true
		}
		dirs := s.collectKnownProjectDirs(ctx, p.ProjectDirs)
		res, err := s.mcpHub.Inspect(ctx, p.ID, p.DiscoveredKey, dirs)
		if err != nil {
			return errResp(req.ID, err), true
		}
		return okResp(req.ID, res), true

	case "mcp.restart_shared":
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(req.ID, err), true
		}
		st, err := s.mcpHub.RestartSharedProcess(ctx, p.ID)
		if err != nil {
			return errResp(req.ID, err), true
		}
		return okResp(req.ID, st), true

	default:
		return RPCResponse{
			ID:    req.ID,
			OK:    false,
			Error: &RPCError{Code: "UNKNOWN_METHOD", Message: fmt.Sprintf("unknown method %q", req.Method)},
		}, true
	}
}
