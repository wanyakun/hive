package remote

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wanyakun/hive/internal/driver"
	"github.com/wanyakun/hive/internal/store"
	"github.com/wanyakun/hive/internal/sysproc"
)

type pipeAddr string

func (a pipeAddr) Network() string { return "pipe" }
func (a pipeAddr) String() string  { return string(a) }

type pipeListener struct {
	ch        chan net.Conn
	closed    chan struct{}
	closeOnce sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{
		ch:     make(chan net.Conn, 16),
		closed: make(chan struct{}),
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.closeOnce.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr("in-memory-http") }

func (l *pipeListener) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	c1, c2 := net.Pipe()
	select {
	case l.ch <- c2:
		return c1, nil
	case <-l.closed:
		_ = c1.Close()
		_ = c2.Close()
		return nil, net.ErrClosed
	case <-ctx.Done():
		_ = c1.Close()
		_ = c2.Close()
		return nil, ctx.Err()
	}
}

type testHTTPServer struct {
	URL    string
	client *http.Client
	close  func()
}

func (s *testHTTPServer) Client() *http.Client { return s.client }
func (s *testHTTPServer) Close()               { s.close() }

// startTestHTTPServer starts a real http.Server over loopback TCP when allowed by the OS,
// and falls back transparently to an in-memory net.Pipe() http.Server when running inside
// a zero-network sandbox (preserving full HTTP/1.1 framing, http.Flusher, and ctx cancel).
func startTestHTTPServer(t *testing.T, handler http.Handler) *testHTTPServer {
	t.Helper()
	ts := httptest.NewServer(handler)
	conn, err := net.DialTimeout("tcp", ts.Listener.Addr().String(), 200*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		return &testHTTPServer{
			URL:    ts.URL,
			client: ts.Client(),
			close:  ts.Close,
		}
	}
	ts.Close()

	ln := newPipeListener()
	httpSrv := &http.Server{Handler: handler}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = httpSrv.Serve(ln)
	}()
	tr := &http.Transport{
		DialContext: ln.DialContext,
	}
	return &testHTTPServer{
		URL:    "http://hive-peer.local",
		client: &http.Client{Transport: tr},
		close: func() {
			tr.CloseIdleConnections()
			_ = httpSrv.Close()
			_ = ln.Close()
			<-done
		},
	}
}

type fakeStreamingDriver struct {
	name string
	run  func(ctx context.Context, req driver.TurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error)
}

func (f *fakeStreamingDriver) Name() string { return f.name }
func (f *fakeStreamingDriver) RunTurn(ctx context.Context, req driver.TurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error) {
	return f.run(ctx, req, hooks)
}

const remoteFakeACPSource = `package main

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
	"time"
)

type reqFrame struct {
	JSONRPC string          ` + "`json:\"jsonrpc\"`" + `
	ID      json.RawMessage ` + "`json:\"id\"`" + `
	Method  string          ` + "`json:\"method\"`" + `
	Params  json.RawMessage ` + "`json:\"params\"`" + `
}

func main() {
	hang := os.Getenv("HIVE_REMOTE_ACP_HANG") == "1"
	scanner := bufio.NewScanner(os.Stdin)
	enc := json.NewEncoder(os.Stdout)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req reqFrame
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": 1}})
		case "session/new":
			_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"sessionId": "remote-acp-77"}})
		case "session/prompt":
			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": "remote-acp-77",
					"update": map[string]any{
						"sessionUpdate": "agent_thought_chunk",
						"content":       map[string]any{"type": "text", "text": "远端节点正在分析代码"},
					},
				},
			})
			if hang {
				time.Sleep(30 * time.Second)
				return
			}
			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": "remote-acp-77",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "远端 ACP 节点执行成功"},
					},
				},
			})
			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"stopReason": "end_turn", "usage": map[string]any{"inputTokens": 600, "outputTokens": 180}},
			})
		}
	}
}
`

func buildRemoteFakeACP(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	if err := os.WriteFile(src, []byte(remoteFakeACPSource), 0o600); err != nil {
		t.Fatalf("write fake remote acp source: %v", err)
	}
	binName := "fake-remote-acp"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	bin := filepath.Join(dir, binName)
	out, err := exec.Command("go", "build", "-o", bin, src).CombinedOutput()
	if err != nil {
		t.Fatalf("build fake remote acp: %v\n%s", err, string(out))
	}
	return bin
}

func TestPeersStoreCRUDNormalizationAndPermissions(t *testing.T) {
	home := t.TempDir()

	// Non-existent peers.json returns empty list.
	initial, err := LoadPeers(home)
	if err != nil {
		t.Fatalf("LoadPeers on empty home failed: %v", err)
	}
	if len(initial) != 0 {
		t.Fatalf("expected 0 peers, got %+v", initial)
	}

	// Invalid peer configs must be rejected.
	if _, err := UpsertPeer(home, PeerConfig{Name: "bad", URL: "ftp://host", Token: "tok"}); !errors.Is(err, ErrInvalidPeer) {
		t.Fatalf("expected ErrInvalidPeer for ftp url, got %v", err)
	}
	if _, err := UpsertPeer(home, PeerConfig{Name: "bad", URL: "http://127.0.0.1:9477", Token: ""}); !errors.Is(err, ErrInvalidPeer) {
		t.Fatalf("expected ErrInvalidPeer for empty token, got %v", err)
	}

	// Upsert normalizes trailing slashes and persists with 0600 permissions.
	saved, err := UpsertPeer(home, PeerConfig{
		Name:           "gpu-box",
		URL:            "http://10.0.0.8:9477///",
		Token:          "tok-secret-1",
		DefaultWorkDir: "/srv/repo",
	})
	if err != nil {
		t.Fatalf("UpsertPeer failed: %v", err)
	}
	if saved.URL != "http://10.0.0.8:9477" || saved.AddedAt <= 0 {
		t.Fatalf("unexpected saved peer: %+v", saved)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(PeersFilePath(home))
		if err != nil {
			t.Fatalf("stat peers.json: %v", err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("expected peers.json mode 0600, got %o", fi.Mode().Perm())
		}
	}

	// Add second peer and update first peer.
	if _, err := UpsertPeer(home, PeerConfig{Name: "arm-node", URL: "https://arm.local:9477/", Token: "tok-2"}); err != nil {
		t.Fatalf("UpsertPeer arm-node: %v", err)
	}
	if _, err := UpsertPeer(home, PeerConfig{Name: "gpu-box", URL: "http://10.0.0.9:9477/", Token: "tok-secret-new", DefaultWorkDir: "/srv/v2"}); err != nil {
		t.Fatalf("UpsertPeer update: %v", err)
	}

	all, err := LoadPeers(home)
	if err != nil || len(all) != 2 || all[0].Name != "arm-node" || all[1].Name != "gpu-box" {
		t.Fatalf("unexpected sorted peers list: %+v err=%v", all, err)
	}

	got, err := GetPeer(home, "gpu-box")
	if err != nil || got.URL != "http://10.0.0.9:9477" || got.Token != "tok-secret-new" {
		t.Fatalf("GetPeer mismatch: %+v err=%v", got, err)
	}

	if err := RemovePeer(home, "gpu-box"); err != nil {
		t.Fatalf("RemovePeer failed: %v", err)
	}
	if _, err := GetPeer(home, "gpu-box"); !errors.Is(err, ErrPeerNotFound) {
		t.Fatalf("expected ErrPeerNotFound after remove, got %v", err)
	}
	if err := RemovePeer(home, "missing"); !errors.Is(err, ErrPeerNotFound) {
		t.Fatalf("expected ErrPeerNotFound on unknown peer, got %v", err)
	}
}

func TestT16_GatewayAuthPingRPCStreamingAndCancel(t *testing.T) {
	const secret = "hive-peer-secret-token-2026"
	fakeACPBin := buildRemoteFakeACP(t)

	// Gate for proving real-time streaming (event 1 MUST reach client before driver finishes).
	releaseStep2 := make(chan struct{})
	cancelObserved := make(chan struct{}, 1)

	var rpcMu sync.Mutex
	var capturedRPC RPCRequest

	gw := NewGateway(GatewayOptions{
		Token:          secret,
		Version:        "v0.2.0-test",
		DefaultWorkDir: t.TempDir(),
		Drivers: map[string]driver.Driver{
			"acp": &driver.ACPDriver{BinPath: fakeACPBin},
			"stream-fake": &fakeStreamingDriver{
				name: "stream-fake",
				run: func(ctx context.Context, req driver.TurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error) {
					if hooks.OnNativeSessionID != nil {
						hooks.OnNativeSessionID("remote-sess-live-1")
					}
					if hooks.OnEvent != nil {
						hooks.OnEvent(driver.NormalizedEvent{
							Kind:    "thinking",
							Summary: "💭 第一帧实时流事件",
							Detail:  "step-1:" + req.Prompt,
						})
					}
					select {
					case <-releaseStep2:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
					if hooks.OnEvent != nil {
						hooks.OnEvent(driver.NormalizedEvent{
							Kind:    "text",
							Summary: "第二帧完成事件",
							Detail:  "done",
						})
					}
					return &driver.TurnResult{
						NativeSessionID: "remote-sess-live-1",
						TokensIn:        321,
						TokensOut:       123,
					}, nil
				},
			},
			"slow-fake": &fakeStreamingDriver{
				name: "slow-fake",
				run: func(ctx context.Context, req driver.TurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error) {
					if hooks.OnEvent != nil {
						hooks.OnEvent(driver.NormalizedEvent{Kind: "thinking", Summary: "开始长任务"})
					}
					<-ctx.Done()
					select {
					case cancelObserved <- struct{}{}:
					default:
					}
					return nil, ctx.Err()
				},
			},
		},
		RPCHandler: func(ctx context.Context, req RPCRequest) RPCResponse {
			rpcMu.Lock()
			capturedRPC = req
			rpcMu.Unlock()
			payload, _ := json.Marshal(map[string]any{"echo_method": req.Method, "seq": 7})
			return RPCResponse{ID: req.ID, OK: true, Result: payload}
		},
	})

	srv := startTestHTTPServer(t, gw)
	defer srv.Close()

	t.Run("Auth401AndHeaderVariants", func(t *testing.T) {
		// 1. Missing token -> 401 on all endpoints.
		for _, ep := range []struct{ method, path string }{
			{http.MethodGet, "/api/v1/ping"},
			{http.MethodPost, "/api/v1/rpc"},
			{http.MethodPost, "/api/v1/turn/run"},
		} {
			req, _ := http.NewRequest(ep.method, srv.URL+ep.path, strings.NewReader(`{}`))
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatalf("request %s %s: %v", ep.method, ep.path, err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("%s %s without token: got %d, want 401", ep.method, ep.path, resp.StatusCode)
			}
		}

		// 2. Wrong token -> 401.
		badClient := NewClient(PeerConfig{Name: "bad", URL: srv.URL, Token: "wrong-token"}).WithHTTPClient(srv.Client())
		if _, err := badClient.Ping(context.Background()); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("expected ErrUnauthorized for wrong token, got %v", err)
		}

		// 3. X-Hive-Token header works too.
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/ping", nil)
		req.Header.Set("X-Hive-Token", secret)
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("X-Hive-Token ping: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("X-Hive-Token ping: got %d, want 200", resp.StatusCode)
		}

		// 4. Empty gateway token must ALWAYS deny.
		emptyGW := NewGateway(GatewayOptions{Token: ""})
		rec := httptest.NewRecorder()
		emptyReq := httptest.NewRequest(http.MethodGet, "/api/v1/ping", nil)
		emptyReq.Header.Set("Authorization", "Bearer ")
		emptyGW.ServeHTTP(rec, emptyReq)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("empty gateway token must return 401, got %d", rec.Code)
		}
	})

	peer := PeerConfig{
		Name:           "remote-lab",
		URL:            srv.URL + "/",
		Token:          secret,
		DefaultWorkDir: t.TempDir(),
	}
	cli := NewClient(peer).WithHTTPClient(srv.Client())

	t.Run("PingAndRPCForwarding", func(t *testing.T) {
		pong, err := cli.Ping(context.Background())
		if err != nil {
			t.Fatalf("Client.Ping failed: %v", err)
		}
		if !pong.OK || pong.Version != "v0.2.0-test" || pong.Hostname == "" || len(pong.Drivers) != 3 {
			t.Fatalf("unexpected PingResponse: %+v", pong)
		}

		rawParams, _ := json.Marshal(map[string]any{"session_id": "hs_remote", "title": "hello"})
		rpcResp, err := cli.CallRPC(context.Background(), RPCRequest{
			ID:     "rpc-1",
			Method: "board.post",
			Params: rawParams,
		})
		if err != nil {
			t.Fatalf("Client.CallRPC failed: %v", err)
		}
		if !rpcResp.OK || rpcResp.ID != "rpc-1" {
			t.Fatalf("unexpected RPCResponse: %+v", rpcResp)
		}
		rpcMu.Lock()
		gotReq := capturedRPC
		rpcMu.Unlock()
		if gotReq.Method != "board.post" || gotReq.ID != "rpc-1" {
			t.Fatalf("unexpected forwarded RPCRequest: %+v", gotReq)
		}
	})

	t.Run("RealTimeStreamingBeforeTurnCompletion", func(t *testing.T) {
		rdrv := NewRemotePeerDriver(peer, "stream-fake")
		rdrv.Client = cli
		if rdrv.Name() != "remote:remote-lab/stream-fake" {
			t.Fatalf("unexpected RemotePeerDriver.Name(): %q", rdrv.Name())
		}

		var gotSID string
		var events []driver.NormalizedEvent
		var mu sync.Mutex
		released := false

		res, err := rdrv.RunTurn(context.Background(), driver.TurnRequest{
			SessionID: "hs_stream_1",
			WorkDir:   t.TempDir(),
			TurnID:    "trn_stream_1",
			Member:    store.Member{Name: "rworker", Driver: "stream-fake"},
			Prompt:    "stream-now",
		}, driver.TurnHooks{
			OnNativeSessionID: func(id string) {
				mu.Lock()
				gotSID = id
				mu.Unlock()
			},
			OnEvent: func(ev driver.NormalizedEvent) {
				mu.Lock()
				events = append(events, ev)
				shouldRelease := !released && ev.Kind == "thinking"
				if shouldRelease {
					released = true
				}
				mu.Unlock()
				if shouldRelease {
					// Releasing the remote driver ONLY after client receives frame 1 proves real-time HTTP flushing.
					close(releaseStep2)
				}
			},
		})
		if err != nil {
			t.Fatalf("RemotePeerDriver.RunTurn failed: %v", err)
		}
		if gotSID != "remote-sess-live-1" || res.NativeSessionID != "remote-sess-live-1" {
			t.Fatalf("unexpected native session id: gotSID=%q res=%+v", gotSID, res)
		}
		if res.TokensIn != 321 || res.TokensOut != 123 {
			t.Fatalf("unexpected tokens: %+v", res)
		}
		if len(events) != 2 || events[0].Kind != "thinking" || events[1].Kind != "text" {
			t.Fatalf("unexpected streamed events: %+v", events)
		}
	})

	t.Run("EndToEndRemoteACPDriver", func(t *testing.T) {
		t.Setenv("HIVE_REMOTE_ACP_HANG", "0")
		rdrv := NewRemotePeerDriver(peer, "acp")
		rdrv.Client = cli

		var gotSID string
		var events []driver.NormalizedEvent
		res, err := rdrv.RunTurn(context.Background(), driver.TurnRequest{
			SessionID: "hs_remote_acp",
			WorkDir:   t.TempDir(),
			TurnID:    "trn_remote_acp",
			Member:    store.Member{Name: "remote-acp", Driver: "acp"},
			Prompt:    "run remote acp",
		}, driver.TurnHooks{
			OnNativeSessionID: func(id string) { gotSID = id },
			OnEvent:           func(ev driver.NormalizedEvent) { events = append(events, ev) },
		})
		if err != nil {
			t.Fatalf("remote ACP turn failed: %v", err)
		}
		if gotSID != "remote-acp-77" || res.NativeSessionID != "remote-acp-77" {
			t.Fatalf("unexpected remote ACP session id: %q / %+v", gotSID, res)
		}
		if res.TokensIn != 600 || res.TokensOut != 180 {
			t.Fatalf("unexpected remote ACP tokens: %+v", res)
		}
		if len(events) != 2 || events[0].Kind != "thinking" || events[1].Kind != "text" {
			t.Fatalf("unexpected remote ACP events: %+v", events)
		}
	})

	t.Run("ClientContextCancelAbortsRemoteDriverImmediately", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		rdrv := NewRemotePeerDriver(peer, "slow-fake")
		rdrv.Client = cli

		startedCh := make(chan struct{}, 1)
		errCh := make(chan error, 1)
		go func() {
			_, err := rdrv.RunTurn(ctx, driver.TurnRequest{
				SessionID: "hs_cancel_1",
				TurnID:    "trn_cancel_1",
				Member:    store.Member{Name: "rworker", Driver: "slow-fake"},
				Prompt:    "hang forever",
			}, driver.TurnHooks{
				OnEvent: func(ev driver.NormalizedEvent) {
					select {
					case startedCh <- struct{}{}:
					default:
					}
				},
			})
			errCh <- err
		}()

		select {
		case <-startedCh:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for first event from slow remote turn")
		}

		cancel()

		select {
		case err := <-errCh:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled from client, got %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("client RunTurn did not return after cancel")
		}

		select {
		case <-cancelObserved:
		case <-time.After(5 * time.Second):
			t.Fatal("remote gateway did not cancel remote turnCtx promptly after HTTP disconnect")
		}
	})

	t.Run("ClientContextCancelKillsRemoteACPSubprocess", func(t *testing.T) {
		t.Setenv("HIVE_REMOTE_ACP_HANG", "1")
		var remotePID int
		var pidMu sync.Mutex

		// Wrap ACPDriver to capture the remote child PID so we can assert it dies on client cancel.
		acpInner := &driver.ACPDriver{BinPath: fakeACPBin}
		cancelGW := NewGateway(GatewayOptions{
			Token: secret,
			Drivers: map[string]driver.Driver{
				"acp": &fakeStreamingDriver{
					name: "acp",
					run: func(ctx context.Context, req driver.TurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error) {
						origOnPID := hooks.OnPID
						hooks.OnPID = func(pid int) {
							pidMu.Lock()
							remotePID = pid
							pidMu.Unlock()
							if origOnPID != nil {
								origOnPID(pid)
							}
						}
						return acpInner.RunTurn(ctx, req, hooks)
					},
				},
			},
		})
		cancelSrv := startTestHTTPServer(t, cancelGW)
		defer cancelSrv.Close()

		cPeer := PeerConfig{Name: "kill-test", URL: cancelSrv.URL, Token: secret, DefaultWorkDir: t.TempDir()}
		rdrv := NewRemotePeerDriver(cPeer, "acp")
		rdrv.Client = NewClient(cPeer).WithHTTPClient(cancelSrv.Client())

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		gotEvent := make(chan struct{}, 1)
		done := make(chan error, 1)
		go func() {
			_, err := rdrv.RunTurn(ctx, driver.TurnRequest{
				SessionID: "hs_kill_acp",
				TurnID:    "trn_kill_acp",
				Member:    store.Member{Name: "r-acp", Driver: "acp"},
				Prompt:    "sleep forever",
			}, driver.TurnHooks{
				OnEvent: func(ev driver.NormalizedEvent) {
					select {
					case gotEvent <- struct{}{}:
					default:
					}
				},
			})
			done <- err
		}()

		select {
		case <-gotEvent:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for remote ACP first event")
		}

		cancel()

		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled, got %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("remote ACP turn did not abort after cancel")
		}

		pidMu.Lock()
		pid := remotePID
		pidMu.Unlock()
		if pid <= 0 {
			t.Fatal("expected remote ACP subprocess PID to be recorded")
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) && sysproc.IsPIDAlive(pid) {
			time.Sleep(30 * time.Millisecond)
		}
		if sysproc.IsPIDAlive(pid) {
			t.Fatalf("expected remote ACP subprocess PID %d to be killed on HTTP cancel", pid)
		}
	})
}
