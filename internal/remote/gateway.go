package remote

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/wanyakun/hive/internal/driver"
	"github.com/wanyakun/hive/internal/store"
	"github.com/wanyakun/hive/internal/sysproc"
)

const maxGatewayBodyBytes = 16 * 1024 * 1024 // 16 MiB

// RPCRequest mirrors daemon.RPCRequest on the HTTP gateway wire format.
type RPCRequest struct {
	ID     string          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// RPCResponse mirrors daemon.RPCResponse on the HTTP gateway wire format.
type RPCResponse struct {
	ID     string          `json:"id"`
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *RPCError       `json:"error,omitempty"`
}

// RPCError mirrors daemon.RPCError on the HTTP gateway wire format.
type RPCError struct {
	Code       string          `json:"code"`
	Message    string          `json:"message"`
	Candidates []store.Session `json:"candidates,omitempty"`
}

// PingResponse is returned by GET /api/v1/ping.
type PingResponse struct {
	OK       bool     `json:"ok"`
	Hostname string   `json:"hostname"`
	Drivers  []string `json:"drivers"`
	Version  string   `json:"version"`
}

// RemoteTurnRequest is sent to POST /api/v1/turn/run to dispatch a headless turn on a remote peer.
type RemoteTurnRequest struct {
	Driver        string       `json:"driver"`
	Model         string       `json:"model,omitempty"`
	WorkDir       string       `json:"work_dir,omitempty"`
	Prompt        string       `json:"prompt"`
	SessionID     string       `json:"session_id"`
	SessionName   string       `json:"session_name,omitempty"`
	RepoRoot      string       `json:"repo_root,omitempty"`
	TurnID        string       `json:"turn_id,omitempty"`
	Member        store.Member `json:"member"`
	CallbackURL   string       `json:"callback_url,omitempty"`
	CallbackToken string       `json:"callback_token,omitempty"`
}

// TurnStreamFrame is a single NDJSON line emitted by POST /api/v1/turn/run.
type TurnStreamFrame struct {
	Type            string                  `json:"type"` // "event" | "native_session" | "result"
	Event           *driver.NormalizedEvent `json:"event,omitempty"`
	NativeSessionID string                  `json:"native_session_id,omitempty"`
	Result          *driver.TurnResult      `json:"result,omitempty"`
	Error           string                  `json:"error,omitempty"`
}

// RPCHandlerFunc handles forwarded Hive JSON-RPC calls arriving at POST /api/v1/rpc.
type RPCHandlerFunc func(ctx context.Context, req RPCRequest) RPCResponse

// GatewayOptions configures a remote Hive HTTP Gateway.
type GatewayOptions struct {
	Token          string
	Version        string
	DefaultWorkDir string
	Drivers        map[string]driver.Driver
	RPCHandler     RPCHandlerFunc
}

// Gateway exposes authenticated HTTP endpoints for remote hived peer pairing,
// JSON-RPC board forwarding, and live NDJSON headless turn streaming.
type Gateway struct {
	token          string
	version        string
	defaultWorkDir string
	drivers        map[string]driver.Driver
	rpcHandler     RPCHandlerFunc
	mux            *http.ServeMux
}

// NewGateway constructs a ready-to-serve Gateway implementing http.Handler.
func NewGateway(opts GatewayOptions) *Gateway {
	drvMap := make(map[string]driver.Driver)
	if opts.Drivers != nil {
		for k, v := range opts.Drivers {
			if strings.TrimSpace(k) != "" && v != nil {
				drvMap[strings.TrimSpace(k)] = v
			}
		}
	} else {
		drvMap = driver.NewDefaultDrivers()
	}

	ver := strings.TrimSpace(opts.Version)
	if ver == "" {
		ver = "v0.2.0"
	}

	g := &Gateway{
		token:          strings.TrimSpace(opts.Token),
		version:        ver,
		defaultWorkDir: strings.TrimSpace(opts.DefaultWorkDir),
		drivers:        drvMap,
		rpcHandler:     opts.RPCHandler,
		mux:            http.NewServeMux(),
	}
	g.mux.HandleFunc("/api/v1/ping", g.handlePing)
	g.mux.HandleFunc("/api/v1/rpc", g.handleRPC)
	g.mux.HandleFunc("/api/v1/turn/run", g.handleTurnRun)
	return g
}

// Drivers returns the sorted list of driver names registered on this gateway.
func (g *Gateway) Drivers() []string {
	names := make([]string, 0, len(g.drivers))
	for k := range g.drivers {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// ServeHTTP enforces mandatory constant-time Bearer / X-Hive-Token authentication on all endpoints.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !g.authorize(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"ok":    false,
			"error": "unauthorized",
		})
		return
	}
	g.mux.ServeHTTP(w, r)
}

func (g *Gateway) authorize(r *http.Request) bool {
	if g.token == "" {
		return false
	}
	provided := extractRequestToken(r)
	if provided == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(g.token)) == 1
}

func extractRequestToken(r *http.Request) string {
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); auth != "" {
		if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
			return strings.TrimSpace(auth[7:])
		}
	}
	if tok := strings.TrimSpace(r.Header.Get("X-Hive-Token")); tok != "" {
		return tok
	}
	return ""
}

func (g *Gateway) handlePing(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{
			"ok":    false,
			"error": "method not allowed",
		})
		return
	}
	hostname, _ := os.Hostname()
	writeJSON(w, http.StatusOK, PingResponse{
		OK:       true,
		Hostname: hostname,
		Drivers:  g.Drivers(),
		Version:  g.version,
	})
}

func (g *Gateway) handleRPC(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{
			"ok":    false,
			"error": "method not allowed",
		})
		return
	}
	defer r.Body.Close()

	var req RPCRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, maxGatewayBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, RPCResponse{
			OK:    false,
			Error: &RPCError{Code: "INVALID_JSON", Message: err.Error()},
		})
		return
	}
	if g.rpcHandler == nil {
		writeJSON(w, http.StatusNotImplemented, RPCResponse{
			ID:    req.ID,
			OK:    false,
			Error: &RPCError{Code: "RPC_UNAVAILABLE", Message: "rpc handler is not configured on this gateway"},
		})
		return
	}
	resp := g.rpcHandler(r.Context(), req)
	if resp.ID == "" {
		resp.ID = req.ID
	}
	writeJSON(w, http.StatusOK, resp)
}

func (g *Gateway) handleTurnRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{
			"ok":    false,
			"error": "method not allowed",
		})
		return
	}

	var req RemoteTurnRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, maxGatewayBodyBytes))
	if err := dec.Decode(&req); err != nil {
		_ = r.Body.Close()
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": fmt.Sprintf("invalid turn request json: %v", err),
		})
		return
	}
	// Fully drain and close r.Body so Go's net/http server immediately begins
	// monitoring client connection closure and cancels r.Context() promptly.
	_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 4096))
	_ = r.Body.Close()

	drvName := strings.TrimSpace(req.Driver)
	if drvName == "" {
		drvName = strings.TrimSpace(req.Member.Driver)
	}
	drv, ok := g.drivers[drvName]
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": fmt.Sprintf("unsupported remote driver %q (available: %s)", drvName, strings.Join(g.Drivers(), ", ")),
		})
		return
	}

	workDir := strings.TrimSpace(req.WorkDir)
	if workDir == "" {
		workDir = g.defaultWorkDir
	}
	if workDir == "" {
		workDir = strings.TrimSpace(req.RepoRoot)
	}

	member := req.Member
	if strings.TrimSpace(req.Model) != "" {
		member.Model = strings.TrimSpace(req.Model)
	}
	if drvName != "" {
		member.Driver = drvName
	}

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		flusher.Flush()
	}

	var writeMu sync.Mutex
	enc := json.NewEncoder(w)
	emitFrame := func(frame TurnStreamFrame) {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = enc.Encode(frame)
		if flusher != nil {
			flusher.Flush()
		}
	}

	turnCtx, cancelTurn := context.WithCancel(r.Context())
	defer cancelTurn()

	var activePID atomic.Int64
	turnDone := make(chan struct{})
	cancelWatchDone := make(chan struct{})
	go func() {
		defer close(cancelWatchDone)
		select {
		case <-r.Context().Done():
			cancelTurn()
			if pid := int(activePID.Load()); pid > 0 {
				_ = sysproc.KillProcessTree(pid)
			}
		case <-turnDone:
		}
	}()

	turnReq := driver.TurnRequest{
		SessionID:   req.SessionID,
		SessionName: req.SessionName,
		RepoRoot:    req.RepoRoot,
		WorkDir:     workDir,
		TurnID:      req.TurnID,
		Member:      member,
		Prompt:      req.Prompt,
	}

	res, runErr := drv.RunTurn(turnCtx, turnReq, driver.TurnHooks{
		OnPID: func(pid int) {
			activePID.Store(int64(pid))
			if r.Context().Err() != nil && pid > 0 {
				_ = sysproc.KillProcessTree(pid)
			}
		},
		OnNativeSessionID: func(nativeID string) {
			emitFrame(TurnStreamFrame{
				Type:            "native_session",
				NativeSessionID: nativeID,
			})
		},
		OnEvent: func(ev driver.NormalizedEvent) {
			evCopy := ev
			emitFrame(TurnStreamFrame{
				Type:  "event",
				Event: &evCopy,
			})
		},
	})

	close(turnDone)
	<-cancelWatchDone

	finalFrame := TurnStreamFrame{
		Type:   "result",
		Result: res,
	}
	if runErr != nil {
		finalFrame.Error = runErr.Error()
	}
	emitFrame(finalFrame)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
