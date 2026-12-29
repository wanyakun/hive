package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/wanyakun/hive/internal/daemon"
	"github.com/wanyakun/hive/internal/driver"
	"github.com/wanyakun/hive/internal/remote"
)

func newServeCmd() *cobra.Command {
	var (
		listenAddr string
		token      string
		workDir    string
	)
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "启动远端配对 HTTP 网关（供跨机器 Hive 节点调度无头 Turn 与透明转发 RPC）",
		RunE: func(cmd *cobra.Command, args []string) error {
			sigCtx, stopSig := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stopSig()

			secret := strings.TrimSpace(token)
			if secret == "" {
				secret = strings.TrimSpace(os.Getenv("HIVE_SERVE_TOKEN"))
			}
			generated := false
			if secret == "" {
				var buf [24]byte
				if _, err := rand.Read(buf[:]); err != nil {
					return fmt.Errorf("生成随机鉴权 Token 失败: %w", err)
				}
				secret = hex.EncodeToString(buf[:])
				generated = true
			}

			client, err := ensureClient(sigCtx)
			if err != nil {
				return err
			}

			gw := remote.NewGateway(remote.GatewayOptions{
				Token:          secret,
				Version:        Version,
				DefaultWorkDir: strings.TrimSpace(workDir),
				Drivers:        driver.NewDefaultDrivers(),
				RPCHandler:     makeLocalDaemonRPCForwarder(client),
			})

			ln, err := net.Listen("tcp", listenAddr)
			if err != nil {
				return fmt.Errorf("监听 %s 失败: %w", listenAddr, err)
			}
			actualAddr := ln.Addr().String()

			httpSrv := &http.Server{
				Handler:           gw,
				ReadHeaderTimeout: 10 * time.Second,
			}

			serveErrCh := make(chan error, 1)
			go func() {
				if err := httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
					serveErrCh <- err
					return
				}
				serveErrCh <- nil
			}()

			hostname, _ := os.Hostname()
			if flagJSON {
				payload := map[string]any{
					"listening": actualAddr,
					"hostname":  hostname,
					"version":   Version,
					"drivers":   gw.Drivers(),
				}
				if generated {
					payload["generated_token"] = secret
				}
				_ = printJSON(payload)
			} else {
				fmt.Fprintf(os.Stderr, "Hive Remote Gateway 已启动：http://%s（主机=%s, 版本=%s）\n", actualAddr, hostname, Version)
				fmt.Fprintf(os.Stderr, "  可用驱动: %s\n", strings.Join(gw.Drivers(), ", "))
				if strings.TrimSpace(workDir) != "" {
					fmt.Fprintf(os.Stderr, "  默认目录: %s\n", strings.TrimSpace(workDir))
				}
				if generated {
					fmt.Fprintf(os.Stderr, "  自动生成 Token（请妥善保管）: %s\n", secret)
				}
				fmt.Fprintln(os.Stderr, "  按 Ctrl+C 优雅停止网关。")
			}

			select {
			case err := <-serveErrCh:
				return err
			case <-sigCtx.Done():
				shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = httpSrv.Shutdown(shutdownCtx)
				return <-serveErrCh
			}
		},
	}

	cmd.Flags().StringVar(&listenAddr, "listen", "127.0.0.1:9477", "HTTP 网关监听地址（host:port）")
	cmd.Flags().StringVar(&token, "token", "", "Bearer 鉴权密钥（默认读取 HIVE_SERVE_TOKEN，留空则自动生成随机密钥）")
	cmd.Flags().StringVar(&workDir, "workdir", "", "远端 Turn 执行的默认工作目录")
	return cmd
}

func makeLocalDaemonRPCForwarder(client *daemon.Client) remote.RPCHandlerFunc {
	return func(ctx context.Context, req remote.RPCRequest) remote.RPCResponse {
		method := strings.TrimSpace(req.Method)
		if method == "" {
			return remote.RPCResponse{
				ID:    req.ID,
				OK:    false,
				Error: &remote.RPCError{Code: "BAD_PARAMS", Message: "method is required"},
			}
		}
		if method == "daemon.stop" {
			return remote.RPCResponse{
				ID:    req.ID,
				OK:    false,
				Error: &remote.RPCError{Code: "PERMISSION_DENIED", Message: "remote RPC is not allowed to stop local hived"},
			}
		}
		var params any
		if len(req.Params) > 0 {
			params = req.Params
		}
		var rawResult json.RawMessage
		if err := client.Call(ctx, method, params, &rawResult); err != nil {
			code, msg := parseDaemonCallError(err)
			return remote.RPCResponse{
				ID:    req.ID,
				OK:    false,
				Error: &remote.RPCError{Code: code, Message: msg},
			}
		}
		return remote.RPCResponse{
			ID:     req.ID,
			OK:     true,
			Result: rawResult,
		}
	}
}

func parseDaemonCallError(err error) (string, string) {
	if err == nil {
		return "", ""
	}
	msg := err.Error()
	if strings.HasPrefix(msg, "[") {
		if end := strings.IndexByte(msg, ']'); end > 1 {
			return msg[1:end], strings.TrimSpace(msg[end+1:])
		}
	}
	return "RPC_ERROR", msg
}

func newPeerCmd() *cobra.Command {
	peerCmd := &cobra.Command{
		Use:   "peer",
		Short: "管理已配对的远端 Hive 节点（add / ls / ping / rm）",
	}

	peerCmd.AddCommand(
		newPeerAddCmd(),
		newPeerListCmd(),
		newPeerPingCmd(),
		newPeerRemoveCmd(),
	)
	return peerCmd
}

func newPeerAddCmd() *cobra.Command {
	var (
		peerURL string
		token   string
		workDir string
	)
	cmd := &cobra.Command{
		Use:   "add <name>",
		Short: "添加或更新一个远端 Hive 节点配置",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			secret := strings.TrimSpace(token)
			if secret == "" {
				secret = strings.TrimSpace(os.Getenv("HIVE_PEER_TOKEN"))
			}
			if strings.TrimSpace(peerURL) == "" {
				return fmt.Errorf("请通过 --url 指定远端网关地址（例如 http://10.0.0.8:9477）")
			}
			if secret == "" {
				return fmt.Errorf("请通过 --token 或环境变量 HIVE_PEER_TOKEN 指定远端鉴权密钥")
			}
			client, err := ensureClient(ctx)
			if err != nil {
				return err
			}
			var saved remote.PeerConfig
			if err := client.Call(ctx, "peer.add", daemon.PeerAddParams{
				Name:           strings.TrimSpace(args[0]),
				URL:            strings.TrimSpace(peerURL),
				Token:          secret,
				DefaultWorkDir: strings.TrimSpace(workDir),
			}, &saved); err != nil {
				return err
			}
			if flagJSON {
				return printJSON(saved)
			}
			fmt.Printf("已保存远端节点 %s（URL=%s, 默认目录=%s）\n",
				saved.Name, saved.URL, emptyDash(saved.DefaultWorkDir))
			return nil
		},
	}

	cmd.Flags().StringVar(&peerURL, "url", "", "远端 Hive 网关基础 URL（例如 http://127.0.0.1:9477）")
	cmd.Flags().StringVar(&token, "token", "", "远端网关 Bearer Token（也可通过 HIVE_PEER_TOKEN 提供）")
	cmd.Flags().StringVar(&workDir, "workdir", "", "可选：该远端节点默认执行工作目录")
	return cmd
}

func newPeerListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "列出所有已配对的远端 Hive 节点",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := ensureClient(ctx)
			if err != nil {
				return err
			}
			var peers []remote.PeerConfig
			if err := client.Call(ctx, "peer.list", nil, &peers); err != nil {
				return err
			}
			if flagJSON {
				return printJSON(peers)
			}
			if len(peers) == 0 {
				fmt.Println("当前尚未配对任何远端节点（可使用 `hive peer add <name> --url <url> --token <secret>` 添加）。")
				return nil
			}
			tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tURL\tDEFAULT_WORKDIR\tTOKEN\tADDED_AT")
			for _, p := range peers {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
					p.Name, p.URL, emptyDash(p.DefaultWorkDir), maskPeerToken(p.Token), formatTS(p.AddedAt))
			}
			_ = tw.Flush()
			return nil
		},
	}
}

func newPeerPingCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ping <name>",
		Short: "探测指定远端 Hive 节点的连通性与可用驱动列表",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 12*time.Second)
			defer cancel()
			client, err := ensureClient(ctx)
			if err != nil {
				return err
			}
			var res daemon.PeerPingResult
			if err := client.Call(ctx, "peer.ping", daemon.PeerNameParams{
				Name: strings.TrimSpace(args[0]),
			}, &res); err != nil {
				return err
			}
			if flagJSON {
				return printJSON(res)
			}
			fmt.Printf("✓ 远端节点 %s (%s) 连通：%dms\n  主机: %s\n  版本: %s\n  驱动: %s\n",
				res.Name, res.URL, res.LatencyMS, emptyDash(res.Hostname), emptyDash(res.Version), strings.Join(res.Drivers, ", "))
			return nil
		},
	}
}

func newPeerRemoveCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "rm <name>",
		Aliases: []string{"remove", "delete"},
		Short:   "移除指定的远端 Hive 节点配对配置",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := ensureClient(ctx)
			if err != nil {
				return err
			}
			name := strings.TrimSpace(args[0])
			var res map[string]any
			if err := client.Call(ctx, "peer.remove", daemon.PeerNameParams{Name: name}, &res); err != nil {
				return err
			}
			if flagJSON {
				return printJSON(res)
			}
			fmt.Printf("已移除远端节点 %s。\n", name)
			return nil
		},
	}
}

func maskPeerToken(tok string) string {
	t := strings.TrimSpace(tok)
	if t == "" {
		return "-"
	}
	if len(t) <= 4 {
		return "****"
	}
	return "***" + t[len(t)-4:]
}
