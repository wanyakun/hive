package daemon

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/driver"
	"github.com/wanyakun/hive/internal/remote"
	"github.com/wanyakun/hive/internal/store"
)

type daemonPipeAddr string

func (a daemonPipeAddr) Network() string { return "pipe" }
func (a daemonPipeAddr) String() string  { return string(a) }

type daemonPipeListener struct {
	ch        chan net.Conn
	closed    chan struct{}
	closeOnce sync.Once
}

func (l *daemonPipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *daemonPipeListener) Close() error {
	l.closeOnce.Do(func() { close(l.closed) })
	return nil
}

func (l *daemonPipeListener) Addr() net.Addr { return daemonPipeAddr("daemon-pipe") }

func (l *daemonPipeListener) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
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

func startDaemonTestGatewayServer(t *testing.T, handler http.Handler) (string, *http.Client, func()) {
	t.Helper()
	ts := httptest.NewServer(handler)
	conn, err := net.DialTimeout("tcp", ts.Listener.Addr().String(), 200*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		return ts.URL, ts.Client(), ts.Close
	}
	ts.Close()

	ln := &daemonPipeListener{ch: make(chan net.Conn, 16), closed: make(chan struct{})}
	srv := &http.Server{Handler: handler}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(ln)
	}()
	tr := &http.Transport{DialContext: ln.DialContext}
	return "http://daemon-peer.local", &http.Client{Transport: tr}, func() {
		tr.CloseIdleConnections()
		_ = srv.Close()
		_ = ln.Close()
		<-done
	}
}

func TestDaemonPeerHandlersAndRemoteGatewayBridge(t *testing.T) {
	paths := config.HomePathsFromRoot(t.TempDir())
	st, err := store.Open(paths.DBPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	srv := NewServer(paths, st)
	srv.SetAutoDispatch(false)

	// Start a gateway backed directly by srv.NewRemoteGateway.
	const tok = "daemon-gw-secret"
	gw := srv.NewRemoteGateway(tok, "v0.2.0-daemon-test", t.TempDir(), driver.NewDefaultDrivers())
	baseURL, httpClient, closeSrv := startDaemonTestGatewayServer(t, gw)
	defer closeSrv()

	setPeerHTTPClient(httpClient)
	t.Cleanup(func() { setPeerHTTPClient(nil) })

	ctx := context.Background()

	// 1. peer.add
	addParams, _ := json.Marshal(PeerAddParams{
		Name:           "gpu-1",
		URL:            baseURL + "/",
		Token:          tok,
		DefaultWorkDir: "/srv/work",
	})
	addResp, handled := srv.DispatchPeerRPC(ctx, RPCRequest{ID: "1", Method: "peer.add", Params: addParams})
	if !handled || !addResp.OK {
		t.Fatalf("peer.add failed: handled=%v resp=%+v", handled, addResp)
	}
	var added remote.PeerConfig
	if err := json.Unmarshal(addResp.Result, &added); err != nil {
		t.Fatalf("decode added peer: %v", err)
	}
	if added.Name != "gpu-1" || added.URL != baseURL {
		t.Fatalf("unexpected added peer: %+v", added)
	}

	// 2. peer.list
	listResp, handled := srv.DispatchPeerRPC(ctx, RPCRequest{ID: "2", Method: "peer.list"})
	if !handled || !listResp.OK {
		t.Fatalf("peer.list failed: %+v", listResp)
	}
	var list []remote.PeerConfig
	if err := json.Unmarshal(listResp.Result, &list); err != nil || len(list) != 1 {
		t.Fatalf("unexpected peer.list result: %+v err=%v", list, err)
	}

	// 3. peer.ping against live gateway
	pingParams, _ := json.Marshal(PeerNameParams{Name: "gpu-1"})
	pingResp, handled := srv.DispatchPeerRPC(ctx, RPCRequest{ID: "3", Method: "peer.ping", Params: pingParams})
	if !handled || !pingResp.OK {
		t.Fatalf("peer.ping failed: %+v", pingResp)
	}
	var pingRes PeerPingResult
	if err := json.Unmarshal(pingResp.Result, &pingRes); err != nil {
		t.Fatalf("decode peer.ping: %v", err)
	}
	if !pingRes.OK || pingRes.Name != "gpu-1" || pingRes.Version != "v0.2.0-daemon-test" || len(pingRes.Drivers) < 6 {
		t.Fatalf("unexpected PeerPingResult: %+v", pingRes)
	}

	// 4. Remote /api/v1/rpc forwarding into daemon.Server (`daemon.ping`).
	rcli := remote.NewClient(added).WithHTTPClient(httpClient)
	rpcResp, err := rcli.CallRPC(ctx, remote.RPCRequest{ID: "r1", Method: "daemon.ping"})
	if err != nil || !rpcResp.OK {
		t.Fatalf("remote daemon.ping via gateway failed: resp=%+v err=%v", rpcResp, err)
	}

	// 5. ResolveRemoteDriver returns a valid driver.Driver.
	rdrv, err := srv.ResolveRemoteDriver("gpu-1", "acp")
	if err != nil || rdrv == nil || rdrv.Name() != "remote:gpu-1/acp" {
		t.Fatalf("ResolveRemoteDriver unexpected: drv=%v err=%v", rdrv, err)
	}

	// 6. peer.remove + verify PEER_NOT_FOUND afterwards.
	rmResp, handled := srv.DispatchPeerRPC(ctx, RPCRequest{ID: "4", Method: "peer.remove", Params: pingParams})
	if !handled || !rmResp.OK {
		t.Fatalf("peer.remove failed: %+v", rmResp)
	}
	missResp, _ := srv.DispatchPeerRPC(ctx, RPCRequest{ID: "5", Method: "peer.ping", Params: pingParams})
	if missResp.OK || missResp.Error == nil || missResp.Error.Code != "PEER_NOT_FOUND" {
		t.Fatalf("expected PEER_NOT_FOUND after remove, got %+v", missResp)
	}
}
