package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/wanyakun/hive/internal/mcphub"
	"github.com/wanyakun/hive/internal/sysproc"
)

// newMCPExecCmd launches a Hive-managed stdio MCP server after fetching its secret env vars
// at runtime from hived (`mcp.connect`), keeping plaintext secrets out of agent config files.
func newMCPExecCmd() *cobra.Command {
	var (
		serverID string
		agent    string
		cwd      string
	)
	cmd := &cobra.Command{
		Use:    "mcp-exec",
		Short:  "向 hived 鉴权获取受保护环境变量并原地拉起托管 MCP 子进程",
		Hidden: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(serverID) == "" {
				return errors.New("缺少 --id 参数")
			}
			if strings.TrimSpace(cwd) == "" {
				cwd, _ = os.Getwd()
			}
			client, err := ensureClient(cmd.Context())
			if err != nil {
				return err
			}
			var conn mcphub.ConnectResponse
			if err := client.Call(cmd.Context(), "mcp.connect", mcphub.ConnectRequest{
				ID:        serverID,
				Agent:     agent,
				Workspace: cwd,
			}, &conn); err != nil {
				return err
			}
			if !conn.On {
				return fmt.Errorf("托管 MCP 未启用: %s", conn.Reason)
			}
			if conn.Mode != "exec" || strings.TrimSpace(conn.Command) == "" {
				return fmt.Errorf("MCP %q 当前模式为 %s，请使用 `hive mcp-connect` 连接", conn.Name, conn.Mode)
			}
			return execManagedStdioProcess(conn)
		},
	}
	cmd.Flags().StringVar(&serverID, "id", "", "托管 MCP Server ID")
	cmd.Flags().StringVar(&agent, "agent", "", "调用方原生智能体标识 (claude/codex/agy/...)")
	cmd.Flags().StringVar(&cwd, "cwd", "", "当前工作区目录")
	return cmd
}

// newMCPConnectCmd bridges stdio JSON-RPC 2.0 from a native AI CLI to hived's local
// authenticated HTTP proxy (shared process pool / secret-header remote relay) or applies
// Antigravity schema normalization over a local stdio MCP server.
func newMCPConnectCmd() *cobra.Command {
	var (
		serverID string
		agent    string
		cwd      string
	)
	cmd := &cobra.Command{
		Use:    "mcp-connect",
		Short:  "以标准 stdio JSON-RPC 2.0 桥接至 hived 本地托管代理或共享 MCP 进程",
		Hidden: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(serverID) == "" {
				return errors.New("缺少 --id 参数")
			}
			if strings.TrimSpace(cwd) == "" {
				cwd, _ = os.Getwd()
			}
			sigCtx, stopSig := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stopSig()

			client, err := ensureClient(sigCtx)
			if err != nil {
				return err
			}
			var conn mcphub.ConnectResponse
			if err := client.Call(sigCtx, "mcp.connect", mcphub.ConnectRequest{
				ID:        serverID,
				Agent:     agent,
				Workspace: cwd,
			}, &conn); err != nil {
				return err
			}
			if !conn.On {
				return fmt.Errorf("托管 MCP 未启用: %s", conn.Reason)
			}

			if conn.Mode == "exec" {
				if !conn.NormalizeSchemaForAgy {
					return execManagedStdioProcess(conn)
				}
				return runNormalizingStdioBridge(sigCtx, conn)
			}

			return runHTTPToStdioBridge(sigCtx, conn)
		},
	}
	cmd.Flags().StringVar(&serverID, "id", "", "托管 MCP Server ID")
	cmd.Flags().StringVar(&agent, "agent", "", "调用方原生智能体标识")
	cmd.Flags().StringVar(&cwd, "cwd", "", "当前工作区目录")
	return cmd
}

// newMCPHubCmd provides CLI inspection and sync commands for Hive's MCP Hub.
func newMCPHubCmd() *cobra.Command {
	hubCmd := &cobra.Command{
		Use:   "mcp-hub",
		Short: "管理 Hive MCP 统一探测、托管、跨 CLI 同步与共享进程代理",
	}

	listCmd := &cobra.Command{
		Use:   "list",
		Short: "列出托管 MCP 与本机自动探测到的外部 MCP",
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := ensureClient(cmd.Context())
			if err != nil {
				return err
			}
			cwd, _ := os.Getwd()
			var ov mcphub.OverviewResponse
			if err := client.Call(cmd.Context(), "mcp.overview", map[string]any{
				"project_dirs": []string{cwd},
			}, &ov); err != nil {
				return err
			}
			if flagJSON {
				return printJSON(ov)
			}
			fmt.Printf("本地代理: running=%v %s\n", ov.ProxyRunning, ov.ProxyBaseURL)
			fmt.Printf("托管 MCP (%d):\n", len(ov.Managed))
			for _, m := range ov.Managed {
				fmt.Printf("  - %s [%s | %s | enabled=%v | shared=%v]\n", m.Name, m.Transport, m.DeliveryMode, m.Enabled, m.SharedProcess)
			}
			fmt.Printf("本机探测到的外部 MCP (%d):\n", len(ov.Discovered))
			for _, d := range ov.Discovered {
				var srcs []string
				for _, s := range d.Sources {
					srcs = append(srcs, s.Agent)
				}
				fmt.Printf("  - %s [%s] sources=%s managed=%v\n", d.Name, d.Transport, strings.Join(srcs, ","), d.AlreadyManaged)
			}
			return nil
		},
	}

	var syncAgents []string
	syncCmd := &cobra.Command{
		Use:   "sync",
		Short: "将 Hive 托管 MCP 同步到指定或全部已安装 AI CLI",
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := ensureClient(cmd.Context())
			if err != nil {
				return err
			}
			var res struct {
				Results []mcphub.SyncResult `json:"results"`
			}
			if err := client.Call(cmd.Context(), "mcp.sync", map[string]any{
				"agents": syncAgents,
			}, &res); err != nil {
				return err
			}
			if flagJSON {
				return printJSON(res)
			}
			for _, r := range res.Results {
				if r.Error != "" {
					fmt.Printf("✗ %s (%s): %s\n", r.Agent, r.FilePath, r.Error)
				} else if r.Skipped {
					fmt.Printf("- %s: 无需变更\n", r.Agent)
				} else {
					fmt.Printf("✓ %s (%s): +%d ~%d -%d\n", r.Agent, r.FilePath, len(r.Added), len(r.Updated), len(r.Removed))
				}
			}
			return nil
		},
	}
	syncCmd.Flags().StringSliceVar(&syncAgents, "agent", nil, "目标 AI CLI 列表（默认同步全部已安装 CLI）")

	hubCmd.AddCommand(listCmd, syncCmd)
	return hubCmd
}

func execManagedStdioProcess(conn mcphub.ConnectResponse) error {
	enrichedPath := sysproc.EnsureEnrichedProcessPath()
	binPath, err := exec.LookPath(conn.Command)
	if err != nil {
		binPath = conn.Command
	}
	envMap := make(map[string]string)
	for _, kv := range os.Environ() {
		if idx := strings.IndexByte(kv, '='); idx > 0 {
			envMap[kv[:idx]] = kv[idx+1:]
		}
	}
	if enrichedPath != "" {
		envMap["PATH"] = enrichedPath
	}
	for k, v := range conn.Env {
		if strings.TrimSpace(k) != "" {
			envMap[k] = v
		}
	}
	envSlice := make([]string, 0, len(envMap))
	for k, v := range envMap {
		envSlice = append(envSlice, k+"="+v)
	}

	argv := append([]string{conn.Command}, conn.Args...)
	if err := sysproc.ExecReplace(binPath, argv, envSlice); err == nil {
		return nil
	}

	// Fallback for platforms where ExecReplace is unsupported (e.g. Windows).
	c := exec.Command(binPath, conn.Args...)
	c.Env = envSlice
	c.Stdin = os.Stdin
	c.Stdout = os.Stdout
	c.Stderr = os.Stderr
	return c.Run()
}

func runNormalizingStdioBridge(ctx context.Context, conn mcphub.ConnectResponse) error {
	enrichedPath := sysproc.EnsureEnrichedProcessPath()
	c := exec.CommandContext(ctx, conn.Command, conn.Args...)
	envMap := make(map[string]string)
	for _, kv := range os.Environ() {
		if idx := strings.IndexByte(kv, '='); idx > 0 {
			envMap[kv[:idx]] = kv[idx+1:]
		}
	}
	if enrichedPath != "" {
		envMap["PATH"] = enrichedPath
	}
	for k, v := range conn.Env {
		envMap[k] = v
	}
	envSlice := make([]string, 0, len(envMap))
	for k, v := range envMap {
		envSlice = append(envSlice, k+"="+v)
	}
	c.Env = envSlice
	c.Stdin = os.Stdin
	c.Stderr = os.Stderr
	stdout, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	if err := c.Start(); err != nil {
		return err
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := mcphub.NormalizeJSONRPCResponseForAgy(scanner.Bytes())
		_, _ = os.Stdout.Write(line)
		_, _ = os.Stdout.Write([]byte{'\n'})
	}
	return c.Wait()
}

func runHTTPToStdioBridge(ctx context.Context, conn mcphub.ConnectResponse) error {
	httpClient := &http.Client{Timeout: 95 * time.Second}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	sessionID := ""

	for scanner.Scan() {
		if ctx.Err() != nil {
			return nil
		}
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			continue
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, conn.URL, bytes.NewReader(raw))
		if err != nil {
			writeBridgeError(raw, err)
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if sessionID != "" {
			req.Header.Set("Mcp-Session-Id", sessionID)
		}
		for k, v := range conn.Headers {
			req.Header.Set(k, v)
		}

		resp, err := httpClient.Do(req)
		if err != nil {
			writeBridgeError(raw, err)
			continue
		}
		if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
			sessionID = sid
		}
		if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent {
			_ = resp.Body.Close()
			continue
		}

		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
		_ = resp.Body.Close()
		if readErr != nil {
			writeBridgeError(raw, readErr)
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			writeBridgeError(raw, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body))))
			continue
		}

		if strings.Contains(ct, "text/event-stream") {
			sseScanner := bufio.NewScanner(bytes.NewReader(body))
			for sseScanner.Scan() {
				line := strings.TrimSpace(sseScanner.Text())
				if strings.HasPrefix(line, "data:") {
					payload := bytes.TrimSpace([]byte(strings.TrimPrefix(line, "data:")))
					if len(payload) > 0 && payload[0] == '{' {
						if conn.NormalizeSchemaForAgy {
							payload = mcphub.NormalizeJSONRPCResponseForAgy(payload)
						}
						_, _ = os.Stdout.Write(payload)
						_, _ = os.Stdout.Write([]byte{'\n'})
					}
				}
			}
			continue
		}

		trimmed := bytes.TrimSpace(body)
		if len(trimmed) > 0 {
			if conn.NormalizeSchemaForAgy {
				trimmed = mcphub.NormalizeJSONRPCResponseForAgy(trimmed)
			}
			_, _ = os.Stdout.Write(trimmed)
			_, _ = os.Stdout.Write([]byte{'\n'})
		}
	}
	return scanner.Err()
}

func writeBridgeError(rawReq []byte, callErr error) {
	var parsed struct {
		ID json.RawMessage `json:"id"`
	}
	_ = json.Unmarshal(rawReq, &parsed)
	if len(parsed.ID) == 0 || bytes.Equal(bytes.TrimSpace(parsed.ID), []byte("null")) {
		return
	}
	errResp := map[string]any{
		"jsonrpc": "2.0",
		"id":      parsed.ID,
		"error": map[string]any{
			"code":    -32000,
			"message": callErr.Error(),
		},
	}
	if b, err := json.Marshal(errResp); err == nil {
		_, _ = os.Stdout.Write(b)
		_, _ = os.Stdout.Write([]byte{'\n'})
	}
}
