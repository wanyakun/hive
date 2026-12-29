package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/wanyakun/hive/internal/driver"
	"github.com/wanyakun/hive/internal/remote"
)

var (
	peerHTTPClientMu sync.RWMutex
	peerHTTPClient   *http.Client
)

func setPeerHTTPClient(hc *http.Client) {
	peerHTTPClientMu.Lock()
	peerHTTPClient = hc
	peerHTTPClientMu.Unlock()
}

func currentPeerHTTPClient() *http.Client {
	peerHTTPClientMu.RLock()
	hc := peerHTTPClient
	peerHTTPClientMu.RUnlock()
	return hc
}

// PeerAddParams is the RPC payload for "peer.add".
type PeerAddParams struct {
	Name           string `json:"name"`
	URL            string `json:"url"`
	Token          string `json:"token"`
	DefaultWorkDir string `json:"default_work_dir,omitempty"`
}

// PeerNameParams is the RPC payload for "peer.ping" and "peer.remove".
type PeerNameParams struct {
	Name string `json:"name"`
}

// PeerPingResult is returned by RPC method "peer.ping".
type PeerPingResult struct {
	Name      string   `json:"name"`
	URL       string   `json:"url"`
	OK        bool     `json:"ok"`
	Hostname  string   `json:"hostname"`
	Drivers   []string `json:"drivers"`
	Version   string   `json:"version"`
	LatencyMS int64    `json:"latency_ms"`
}

// DispatchPeerRPC handles peer.* RPC methods and reports whether the method was matched.
// Integrators can invoke this cleanly from Server.dispatch or wire each handlePeer* directly.
func (s *Server) DispatchPeerRPC(ctx context.Context, req RPCRequest) (RPCResponse, bool) {
	switch req.Method {
	case "peer.add":
		return s.handlePeerAdd(ctx, req), true
	case "peer.list":
		return s.handlePeerList(ctx, req), true
	case "peer.ping":
		return s.handlePeerPing(ctx, req), true
	case "peer.remove":
		return s.handlePeerRemove(ctx, req), true
	default:
		return RPCResponse{}, false
	}
}

func (s *Server) handlePeerAdd(_ context.Context, req RPCRequest) RPCResponse {
	var p PeerAddParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return badParams(req.ID, err)
	}
	peer, err := remote.UpsertPeer(s.paths.Root, remote.PeerConfig{
		Name:           p.Name,
		URL:            p.URL,
		Token:          p.Token,
		DefaultWorkDir: p.DefaultWorkDir,
	})
	if err != nil {
		return peerErrResp(req.ID, err)
	}
	return okResp(req.ID, peer)
}

func (s *Server) handlePeerList(_ context.Context, req RPCRequest) RPCResponse {
	peers, err := remote.LoadPeers(s.paths.Root)
	if err != nil {
		return peerErrResp(req.ID, err)
	}
	return okResp(req.ID, peers)
}

func (s *Server) handlePeerPing(ctx context.Context, req RPCRequest) RPCResponse {
	var p PeerNameParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return badParams(req.ID, err)
	}
	name := strings.TrimSpace(p.Name)
	if name == "" {
		return badParams(req.ID, fmt.Errorf("peer name is required"))
	}
	peer, err := remote.GetPeer(s.paths.Root, name)
	if err != nil {
		return peerErrResp(req.ID, err)
	}
	pingCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		pingCtx, cancel = context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
	}
	start := time.Now()
	cli := remote.NewClient(peer)
	if hc := currentPeerHTTPClient(); hc != nil {
		cli.WithHTTPClient(hc)
	}
	pong, err := cli.Ping(pingCtx)
	if err != nil {
		return peerErrResp(req.ID, err)
	}
	return okResp(req.ID, PeerPingResult{
		Name:      peer.Name,
		URL:       peer.URL,
		OK:        pong.OK,
		Hostname:  pong.Hostname,
		Drivers:   pong.Drivers,
		Version:   pong.Version,
		LatencyMS: time.Since(start).Milliseconds(),
	})
}

func (s *Server) handlePeerRemove(_ context.Context, req RPCRequest) RPCResponse {
	var p PeerNameParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return badParams(req.ID, err)
	}
	name := strings.TrimSpace(p.Name)
	if name == "" {
		return badParams(req.ID, fmt.Errorf("peer name is required"))
	}
	if err := remote.RemovePeer(s.paths.Root, name); err != nil {
		return peerErrResp(req.ID, err)
	}
	return okResp(req.ID, map[string]any{
		"removed": true,
		"name":    name,
	})
}

// ResolveRemoteDriver looks up peerName in <HIVE_HOME>/peers.json and returns a driver.Driver
// that transparently streams headless turns to that paired remote hived node.
func (s *Server) ResolveRemoteDriver(peerName, driverName string) (driver.Driver, error) {
	peer, err := remote.GetPeer(s.paths.Root, peerName)
	if err != nil {
		return nil, err
	}
	drv := remote.NewRemotePeerDriver(peer, driverName)
	if hc := currentPeerHTTPClient(); hc != nil {
		drv.Client.WithHTTPClient(hc)
	}
	return drv, nil
}

// DispatchRPC executes a single Hive JSON-RPC request through this Server (including peer.* methods).
func (s *Server) DispatchRPC(ctx context.Context, req RPCRequest) RPCResponse {
	if resp, handled := s.DispatchPeerRPC(ctx, req); handled {
		return resp
	}
	return s.dispatch(ctx, req)
}

// NewRemoteGateway constructs an authenticated remote.Gateway backed directly by this Server's
// RPC dispatcher and default headless driver registry.
func (s *Server) NewRemoteGateway(token, version, defaultWorkDir string, drivers map[string]driver.Driver) *remote.Gateway {
	return remote.NewGateway(remote.GatewayOptions{
		Token:          token,
		Version:        version,
		DefaultWorkDir: defaultWorkDir,
		Drivers:        drivers,
		RPCHandler: func(ctx context.Context, req remote.RPCRequest) remote.RPCResponse {
			localResp := s.DispatchRPC(ctx, RPCRequest{
				ID:     req.ID,
				Method: req.Method,
				Params: req.Params,
			})
			out := remote.RPCResponse{
				ID:     localResp.ID,
				OK:     localResp.OK,
				Result: localResp.Result,
			}
			if localResp.Error != nil {
				out.Error = &remote.RPCError{
					Code:       localResp.Error.Code,
					Message:    localResp.Error.Message,
					Candidates: localResp.Error.Candidates,
				}
			}
			return out
		},
	})
}

func peerErrResp(id string, err error) RPCResponse {
	code := "INTERNAL_ERROR"
	switch {
	case errors.Is(err, remote.ErrPeerNotFound):
		code = "PEER_NOT_FOUND"
	case errors.Is(err, remote.ErrInvalidPeer):
		code = "BAD_PARAMS"
	case errors.Is(err, remote.ErrUnauthorized):
		code = "UNAUTHORIZED"
	}
	return RPCResponse{
		ID:    id,
		OK:    false,
		Error: &RPCError{Code: code, Message: err.Error()},
	}
}
