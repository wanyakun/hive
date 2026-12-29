package remote

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/wanyakun/hive/internal/driver"
)

// ErrUnauthorized is returned when a remote gateway rejects the bearer token with HTTP 401.
var ErrUnauthorized = errors.New("remote peer unauthorized (HTTP 401)")

// Client talks to a paired remote Hive Gateway over HTTP/HTTPS.
type Client struct {
	peer       PeerConfig
	httpClient *http.Client
}

// NewClient constructs a Client for peer.
func NewClient(peer PeerConfig) *Client {
	if norm, err := NormalizePeerURL(peer.URL); err == nil {
		peer.URL = norm
	} else {
		peer.URL = strings.TrimRight(strings.TrimSpace(peer.URL), "/")
	}
	peer.Token = strings.TrimSpace(peer.Token)
	return &Client{
		peer:       peer,
		httpClient: &http.Client{},
	}
}

// WithHTTPClient overrides the underlying *http.Client (useful for custom transports or tests).
func (c *Client) WithHTTPClient(hc *http.Client) *Client {
	if hc != nil {
		c.httpClient = hc
	}
	return c
}

func (c *Client) setAuth(req *http.Request) {
	if c.peer.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.peer.Token)
	}
}

// Ping probes GET /api/v1/ping on the paired remote node.
func (c *Client) Ping(ctx context.Context) (*PingResponse, error) {
	endpoint := c.peer.URL + "/api/v1/ping"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("build ping request: %w", err)
	}
	c.setAuth(httpReq)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("ping remote peer %s: %w", c.peer.URL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("%w: %s", ErrUnauthorized, c.peer.URL)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("remote ping HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var out PingResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode ping response: %w", err)
	}
	return &out, nil
}

// CallRPC forwards a Hive JSON-RPC request to POST /api/v1/rpc on the remote gateway.
func (c *Client) CallRPC(ctx context.Context, req RPCRequest) (*RPCResponse, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("marshal rpc request: %w", err)
	}
	endpoint := c.peer.URL + "/api/v1/rpc"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("build rpc request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	c.setAuth(httpReq)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("call remote rpc %s: %w", req.Method, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("%w: %s", ErrUnauthorized, c.peer.URL)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("remote rpc HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var out RPCResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode rpc response: %w", err)
	}
	return &out, nil
}

// RunTurnStream dispatches req to POST /api/v1/turn/run and streams real-time NDJSON frames
// back into hooks until the final result frame arrives or ctx is cancelled.
func (c *Client) RunTurnStream(ctx context.Context, req RemoteTurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("marshal remote turn request: %w", err)
	}
	endpoint := c.peer.URL + "/api/v1/turn/run"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("build remote turn request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/x-ndjson")
	c.setAuth(httpReq)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("dispatch remote turn to %s: %w", c.peer.URL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("%w: %s", ErrUnauthorized, c.peer.URL)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("remote turn HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	res := &driver.TurnResult{
		NativeSessionID: strings.TrimSpace(req.Member.NativeSessionID),
	}
	var finalErr string
	gotFinal := false

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var frame TurnStreamFrame
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			continue
		}
		switch frame.Type {
		case "native_session":
			if sid := strings.TrimSpace(frame.NativeSessionID); sid != "" {
				res.NativeSessionID = sid
				if hooks.OnNativeSessionID != nil {
					hooks.OnNativeSessionID(sid)
				}
			}
		case "event":
			if frame.Event != nil && hooks.OnEvent != nil {
				hooks.OnEvent(*frame.Event)
			}
		case "result":
			gotFinal = true
			if frame.Result != nil {
				prevSID := res.NativeSessionID
				copied := *frame.Result
				if copied.NativeSessionID == "" {
					copied.NativeSessionID = prevSID
				}
				res = &copied
			}
			finalErr = strings.TrimSpace(frame.Error)
		}
	}
	scanErr := scanner.Err()

	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if scanErr != nil {
		return res, fmt.Errorf("read remote turn stream: %w", scanErr)
	}
	if !gotFinal {
		return res, fmt.Errorf("remote turn stream ended without result frame")
	}
	if finalErr != "" {
		return res, errors.New(finalErr)
	}
	return res, nil
}
