package mcphub

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Hub manages Hive's centralized MCP server catalog, local CLI auto-discovery, cross-CLI sync,
// shared stdio MCP process pool, and authenticated local HTTP proxy.
type Hub struct {
	hiveHome string
	homeDir  string
	hiveBin  string
	envFn    func(string) string

	mu      sync.RWMutex
	servers []ManagedServer

	proxyMu      sync.RWMutex
	proxyLn      net.Listener
	proxySrv     *http.Server
	proxyBaseURL string
	proxyToken   string

	sharedMu sync.Mutex
	shared   map[string]*sharedStdioProcess
}

// NewHub constructs an MCP Hub backed by `<hiveHome>/mcp-servers.json`.
func NewHub(hiveHome, hiveBin string) *Hub {
	homeDir, _ := os.UserHomeDir()
	if strings.TrimSpace(hiveBin) == "" {
		if exe, err := os.Executable(); err == nil && exe != "" {
			hiveBin = exe
		} else {
			hiveBin = "hive"
		}
	}
	h := &Hub{
		hiveHome: hiveHome,
		homeDir:  homeDir,
		hiveBin:  hiveBin,
		envFn:    os.Getenv,
		shared:   make(map[string]*sharedStdioProcess),
	}
	_ = h.loadLocked()
	return h
}

// SetHomeAndEnv overrides user home / env lookup (intended for isolated unit tests).
func (h *Hub) SetHomeAndEnv(homeDir string, envFn func(string) string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if homeDir != "" {
		h.homeDir = homeDir
	}
	if envFn != nil {
		h.envFn = envFn
	}
}

func (h *Hub) storePath() string {
	return filepath.Join(h.hiveHome, "mcp-servers.json")
}

func (h *Hub) loadLocked() error {
	data, err := os.ReadFile(h.storePath())
	if err != nil {
		if os.IsNotExist(err) {
			h.servers = nil
			return nil
		}
		return err
	}
	var sf storeFile
	if err := json.Unmarshal(data, &sf); err != nil {
		return err
	}
	h.servers = sf.Servers
	return nil
}

func (h *Hub) saveLocked() error {
	if err := os.MkdirAll(h.hiveHome, 0o755); err != nil {
		return err
	}
	sf := storeFile{Version: 1, Servers: h.servers}
	raw, err := json.MarshalIndent(sf, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := h.storePath() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, h.storePath())
}

// Start launches the local loopback authenticated HTTP MCP proxy on 127.0.0.1:0.
func (h *Hub) Start() error {
	h.proxyMu.Lock()
	defer h.proxyMu.Unlock()
	if h.proxyLn != nil {
		return nil
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("listen local MCP proxy: %w", err)
	}
	tokBytes := make([]byte, 32)
	_, _ = rand.Read(tokBytes)
	h.proxyToken = hex.EncodeToString(tokBytes)
	h.proxyLn = ln
	h.proxyBaseURL = "http://" + ln.Addr().String()
	srv := &http.Server{
		Handler:           http.HandlerFunc(h.handleProxyHTTP),
		ReadHeaderTimeout: 10 * time.Second,
	}
	h.proxySrv = srv
	go func() {
		_ = srv.Serve(ln)
	}()
	return nil
}

// Stop shuts down the local HTTP MCP proxy and terminates all hosted shared MCP child processes.
func (h *Hub) Stop() {
	h.proxyMu.Lock()
	srv := h.proxySrv
	ln := h.proxyLn
	h.proxySrv = nil
	h.proxyLn = nil
	h.proxyBaseURL = ""
	h.proxyMu.Unlock()

	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.Shutdown(ctx)
		cancel()
	}
	if ln != nil {
		_ = ln.Close()
	}

	h.sharedMu.Lock()
	procs := make([]*sharedStdioProcess, 0, len(h.shared))
	for id, proc := range h.shared {
		procs = append(procs, proc)
		delete(h.shared, id)
	}
	h.sharedMu.Unlock()
	for _, p := range procs {
		p.Stop()
	}
}

// ProxyInfo returns whether the local HTTP MCP proxy is active and its loopback base URL.
func (h *Hub) ProxyInfo() (bool, string) {
	h.proxyMu.RLock()
	defer h.proxyMu.RUnlock()
	return h.proxyLn != nil, h.proxyBaseURL
}

func (h *Hub) getOrCreateSharedProcess(srv ManagedServer) *sharedStdioProcess {
	h.sharedMu.Lock()
	defer h.sharedMu.Unlock()
	if existing, ok := h.shared[srv.ID]; ok {
		return existing
	}
	proc := newSharedStdioProcess(srv)
	h.shared[srv.ID] = proc
	return proc
}

func (h *Hub) stopSharedProcess(id string) {
	h.sharedMu.Lock()
	proc, ok := h.shared[id]
	if ok {
		delete(h.shared, id)
	}
	h.sharedMu.Unlock()
	if ok && proc != nil {
		proc.Stop()
	}
}

// RestartSharedProcess terminates any running shared child for `id` so the next request spawns fresh.
func (h *Hub) RestartSharedProcess(ctx context.Context, id string) (SharedProcessStatus, error) {
	srv, ok := h.GetByID(id)
	if !ok {
		return SharedProcessStatus{}, fmt.Errorf("未找到托管 MCP: %s", id)
	}
	if srv.Transport != TransportStdio || !srv.SharedProcess {
		return SharedProcessStatus{}, errors.New("仅开启「共享进程」的 stdio MCP 支持重启共享进程")
	}
	h.stopSharedProcess(id)
	proc := h.getOrCreateSharedProcess(srv)
	if err := proc.ensureStarted(ctx); err != nil {
		return proc.Status(), err
	}
	return proc.Status(), nil
}

// ListManaged returns a copy of all managed MCP servers.
func (h *Hub) ListManaged() []ManagedServer {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]ManagedServer, len(h.servers))
	copy(out, h.servers)
	return out
}

// GetByID looks up a managed MCP server by ID or name.
func (h *Hub) GetByID(idOrName string) (ManagedServer, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	key := strings.TrimSpace(idOrName)
	for _, s := range h.servers {
		if s.ID == key || strings.EqualFold(s.Name, key) {
			return s, true
		}
	}
	return ManagedServer{}, false
}

// Overview returns the complete snapshot for the desktop MCP management center.
func (h *Hub) Overview(projectDirs []string) OverviewResponse {
	h.mu.RLock()
	managedCopy := make([]ManagedServer, len(h.servers))
	copy(managedCopy, h.servers)
	homeDir := h.homeDir
	envFn := h.envFn
	h.mu.RUnlock()

	proxyRunning, proxyURL := h.ProxyInfo()
	discovered := DiscoverLocalServers(homeDir, projectDirs, managedCopy, envFn)
	installed := DetectInstalledAgents(homeDir, envFn)

	h.sharedMu.Lock()
	runtimeMap := make(map[string]SharedProcessStatus, len(h.shared))
	var sharedList []SharedProcessStatus
	for id, proc := range h.shared {
		st := proc.Status()
		runtimeMap[id] = st
		sharedList = append(sharedList, st)
	}
	h.sharedMu.Unlock()
	sort.Slice(sharedList, func(i, j int) bool { return sharedList[i].ServerName < sharedList[j].ServerName })

	views := make([]ManagedServerView, 0, len(managedCopy))
	for _, s := range managedCopy {
		var rt *SharedProcessStatus
		if st, ok := runtimeMap[s.ID]; ok {
			stCopy := st
			rt = &stCopy
		}
		views = append(views, s.toView(rt))
	}
	sort.Slice(views, func(i, j int) bool {
		return strings.ToLower(views[i].Name) < strings.ToLower(views[j].Name)
	})

	return OverviewResponse{
		ProxyRunning:    proxyRunning,
		ProxyBaseURL:    proxyURL,
		SyncableAgents:  append([]string(nil), SyncableAgents...),
		InstalledAgents: installed,
		Managed:         views,
		Discovered:      discovered,
		SharedProcesses: sharedList,
		ScannedAt:       nowUnix(),
	}
}

func (s ManagedServer) toView(rt *SharedProcessStatus) ManagedServerView {
	return ManagedServerView{
		ID:                    s.ID,
		Name:                  s.Name,
		Transport:             s.Transport,
		Command:               s.Command,
		Args:                  append([]string(nil), s.Args...),
		EnvKeys:               sortedKeys(s.Env),
		HasSecrets:            len(s.Env) > 0 || len(s.Headers) > 0,
		URL:                   s.URL,
		HeaderKeys:            sortedKeys(s.Headers),
		Enabled:               s.Enabled,
		DisabledAgents:        append([]string(nil), s.DisabledAgents...),
		Workspaces:            append([]string(nil), s.Workspaces...),
		SharedProcess:         s.SharedProcess,
		NormalizeSchemaForAgy: s.NormalizeSchemaForAgy,
		DeliveryMode:          s.EffectiveDeliveryMode(),
		SourceHint:            s.SourceHint,
		SharedRuntime:         rt,
		CreatedAt:             s.CreatedAt,
		UpdatedAt:             s.UpdatedAt,
	}
}

func generateServerID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "mcp_" + hex.EncodeToString(b)
}

// Upsert creates or updates a managed MCP server and restarts its shared process if config changed.
func (h *Hub) Upsert(req UpsertRequest) (ManagedServerView, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return ManagedServerView{}, errors.New("MCP 名称不能为空")
	}
	transport := strings.ToLower(strings.TrimSpace(req.Transport))
	if transport == "" {
		if strings.TrimSpace(req.URL) != "" {
			transport = TransportHTTP
		} else {
			transport = TransportStdio
		}
	}
	if transport != TransportStdio && transport != TransportHTTP {
		return ManagedServerView{}, fmt.Errorf("不支持的传输类型: %s", transport)
	}
	if transport == TransportStdio && strings.TrimSpace(req.Command) == "" {
		return ManagedServerView{}, errors.New("stdio 类型 MCP 必须填写启动命令 (command)")
	}
	if transport == TransportHTTP && strings.TrimSpace(req.URL) == "" {
		return ManagedServerView{}, errors.New("http 类型 MCP 必须填写服务地址 (url)")
	}

	h.mu.Lock()
	now := nowUnix()
	idx := -1
	for i, s := range h.servers {
		if req.ID != "" && s.ID == req.ID {
			idx = i
			break
		}
	}
	// Enforce unique name across distinct IDs.
	for i, s := range h.servers {
		if i != idx && strings.EqualFold(s.Name, name) {
			h.mu.Unlock()
			return ManagedServerView{}, fmt.Errorf("已存在同名托管 MCP: %s", name)
		}
	}

	var prev ManagedServer
	isEdit := idx >= 0
	if isEdit {
		prev = h.servers[idx]
	}

	srv := ManagedServer{
		ID:                    prev.ID,
		Name:                  name,
		Transport:             transport,
		Command:               strings.TrimSpace(req.Command),
		Args:                  append([]string(nil), req.Args...),
		URL:                   strings.TrimSpace(req.URL),
		Enabled:               true,
		DisabledAgents:        normalizeAgentList(req.DisabledAgents),
		Workspaces:            cleanStringList(req.Workspaces),
		SharedProcess:         prev.SharedProcess,
		NormalizeSchemaForAgy: true,
		SourceHint:            strings.TrimSpace(req.SourceHint),
		CreatedAt:             prev.CreatedAt,
		UpdatedAt:             now,
	}
	if !isEdit {
		srv.ID = generateServerID()
		srv.CreatedAt = now
	}
	if req.Enabled != nil {
		srv.Enabled = *req.Enabled
	} else if isEdit {
		srv.Enabled = prev.Enabled
	}
	if req.SharedProcess != nil {
		srv.SharedProcess = *req.SharedProcess && transport == TransportStdio
	} else if transport != TransportStdio {
		srv.SharedProcess = false
	}
	if req.NormalizeSchemaForAgy != nil {
		srv.NormalizeSchemaForAgy = *req.NormalizeSchemaForAgy
	} else if isEdit {
		srv.NormalizeSchemaForAgy = prev.NormalizeSchemaForAgy
	}
	if srv.SourceHint == "" && isEdit {
		srv.SourceHint = prev.SourceHint
	}

	if transport == TransportStdio {
		srv.URL = ""
		if req.KeepExistingEnv && len(req.Env) == 0 && isEdit {
			srv.Env = cloneMap(prev.Env)
		} else {
			srv.Env = cleanStringMap(req.Env)
		}
	} else {
		srv.Command = ""
		srv.Args = nil
		if req.KeepExistingHeaders && len(req.Headers) == 0 && isEdit {
			srv.Headers = cloneMap(prev.Headers)
		} else {
			srv.Headers = cleanStringMap(req.Headers)
		}
	}

	if isEdit {
		h.servers[idx] = srv
	} else {
		h.servers = append(h.servers, srv)
	}
	err := h.saveLocked()
	h.mu.Unlock()
	if err != nil {
		return ManagedServerView{}, err
	}

	// Stop old shared process if config was edited or shared process was turned off.
	if isEdit {
		h.stopSharedProcess(srv.ID)
	}
	return srv.toView(nil), nil
}

// Delete removes a managed MCP server and stops any hosted shared process for it.
func (h *Hub) Delete(id string) error {
	h.mu.Lock()
	idx := -1
	for i, s := range h.servers {
		if s.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		h.mu.Unlock()
		return fmt.Errorf("未找到托管 MCP: %s", id)
	}
	h.servers = append(h.servers[:idx], h.servers[idx+1:]...)
	err := h.saveLocked()
	h.mu.Unlock()
	h.stopSharedProcess(id)
	return err
}

// SetEnabled toggles a managed server globally.
func (h *Hub) SetEnabled(id string, enabled bool) (ManagedServerView, error) {
	h.mu.Lock()
	idx := -1
	for i, s := range h.servers {
		if s.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		h.mu.Unlock()
		return ManagedServerView{}, fmt.Errorf("未找到托管 MCP: %s", id)
	}
	h.servers[idx].Enabled = enabled
	h.servers[idx].UpdatedAt = nowUnix()
	srv := h.servers[idx]
	err := h.saveLocked()
	h.mu.Unlock()
	if err != nil {
		return ManagedServerView{}, err
	}
	if !enabled {
		h.stopSharedProcess(id)
	}
	return srv.toView(nil), nil
}

// SetAgentEnabled toggles a managed server for a specific native AI CLI.
func (h *Hub) SetAgentEnabled(id, agent string, enabled bool) (ManagedServerView, error) {
	norm := normalizeAgentKey(agent)
	if norm == "" {
		return ManagedServerView{}, errors.New("agent 不能为空")
	}
	h.mu.Lock()
	idx := -1
	for i, s := range h.servers {
		if s.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		h.mu.Unlock()
		return ManagedServerView{}, fmt.Errorf("未找到托管 MCP: %s", id)
	}
	cur := h.servers[idx].DisabledAgents
	next := make([]string, 0, len(cur)+1)
	for _, a := range cur {
		if normalizeAgentKey(a) != norm {
			next = append(next, normalizeAgentKey(a))
		}
	}
	if !enabled {
		next = append(next, norm)
	}
	sort.Strings(next)
	h.servers[idx].DisabledAgents = next
	h.servers[idx].UpdatedAt = nowUnix()
	srv := h.servers[idx]
	err := h.saveLocked()
	h.mu.Unlock()
	if err != nil {
		return ManagedServerView{}, err
	}
	return srv.toView(nil), nil
}

// SetSharedProcess toggles shared-process hosting for a managed stdio MCP server.
func (h *Hub) SetSharedProcess(id string, shared bool) (ManagedServerView, error) {
	h.mu.Lock()
	idx := -1
	for i, s := range h.servers {
		if s.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		h.mu.Unlock()
		return ManagedServerView{}, fmt.Errorf("未找到托管 MCP: %s", id)
	}
	if h.servers[idx].Transport != TransportStdio {
		h.mu.Unlock()
		return ManagedServerView{}, errors.New("仅本地命令型 (stdio) MCP 支持共享进程模式")
	}
	h.servers[idx].SharedProcess = shared
	h.servers[idx].UpdatedAt = nowUnix()
	srv := h.servers[idx]
	err := h.saveLocked()
	h.mu.Unlock()
	if err != nil {
		return ManagedServerView{}, err
	}
	if !shared {
		h.stopSharedProcess(id)
	}
	return srv.toView(nil), nil
}

// ImportDiscovered imports (copy or move) a locally discovered MCP server into Hive unified management.
func (h *Hub) ImportDiscovered(key string, move bool, projectDirs []string) (ManagedServerView, error) {
	h.mu.RLock()
	managedCopy := make([]ManagedServer, len(h.servers))
	copy(managedCopy, h.servers)
	homeDir := h.homeDir
	envFn := h.envFn
	h.mu.RUnlock()

	discovered := DiscoverLocalServers(homeDir, projectDirs, managedCopy, envFn)
	var target *DiscoveredServer
	for i := range discovered {
		if discovered[i].Key == key {
			target = &discovered[i]
			break
		}
	}
	if target == nil {
		return ManagedServerView{}, fmt.Errorf("未找到待导入的本机 MCP（请刷新探测列表后重试）: %s", key)
	}

	sourceHint := ""
	if len(target.Sources) > 0 {
		agents := make([]string, 0, len(target.Sources))
		for _, src := range target.Sources {
			agents = append(agents, src.Agent)
		}
		sourceHint = strings.Join(uniqueStrings(agents), ",")
	}
	enabled := true
	normAgy := true
	view, err := h.Upsert(UpsertRequest{
		Name:                  target.Name,
		Transport:             target.Transport,
		Command:               target.Command,
		Args:                  target.Args,
		Env:                   target.Env,
		URL:                   target.URL,
		Headers:               target.Headers,
		Enabled:               &enabled,
		NormalizeSchemaForAgy: &normAgy,
		SourceHint:            sourceHint,
	})
	if err != nil {
		return ManagedServerView{}, err
	}

	if move {
		for _, src := range target.Sources {
			_ = RemoveEntryFromSourceFile(src, target.Name)
		}
	}
	return view, nil
}

// SyncAgents synchronizes all managed MCP servers to the requested agents (or all installed agents if empty).
func (h *Hub) SyncAgents(agents []string) []SyncResult {
	h.mu.RLock()
	managedCopy := make([]ManagedServer, len(h.servers))
	copy(managedCopy, h.servers)
	homeDir := h.homeDir
	hiveBin := h.hiveBin
	hiveHome := h.hiveHome
	envFn := h.envFn
	h.mu.RUnlock()

	targets := normalizeAgentList(agents)
	if len(targets) == 0 {
		targets = DetectInstalledAgents(homeDir, envFn)
	}
	results := make([]SyncResult, 0, len(targets))
	for _, agent := range targets {
		results = append(results, SyncManagedToAgent(agent, managedCopy, homeDir, hiveBin, hiveHome, envFn))
	}
	return results
}

// Connect resolves runtime connection parameters for `hive mcp-exec` or `hive mcp-connect`.
func (h *Hub) Connect(req ConnectRequest) ConnectResponse {
	srv, ok := h.GetByID(req.ID)
	if !ok {
		return ConnectResponse{On: false, Reason: fmt.Sprintf("托管 MCP %q 不存在", req.ID)}
	}
	if !srv.IsEnabledFor(req.Agent, req.Workspace) {
		return ConnectResponse{On: false, Reason: fmt.Sprintf("MCP %q 当前对 %s 或工作区已关闭", srv.Name, req.Agent)}
	}

	normAgent := normalizeAgentKey(req.Agent)
	normalizeAgy := normAgent == "agy" && srv.NormalizeSchemaForAgy
	proxyRunning, proxyBase := h.ProxyInfo()
	h.proxyMu.RLock()
	tok := h.proxyToken
	h.proxyMu.RUnlock()

	if srv.Transport == TransportHTTP {
		if len(srv.Headers) > 0 || normalizeAgy {
			if !proxyRunning {
				if err := h.Start(); err == nil {
					proxyRunning, proxyBase = h.ProxyInfo()
					h.proxyMu.RLock()
					tok = h.proxyToken
					h.proxyMu.RUnlock()
				}
			}
			if !proxyRunning {
				return ConnectResponse{On: false, Reason: "hived 本地 MCP 代理未启动"}
			}
			u := fmt.Sprintf("%s/mcp/remote/%s", proxyBase, srv.ID)
			if normalizeAgy {
				u += "?normalize=agy"
			}
			return ConnectResponse{
				On:                    true,
				Mode:                  "proxy_http",
				Name:                  srv.Name,
				URL:                   u,
				Headers:               map[string]string{"Authorization": "Bearer " + tok},
				NormalizeSchemaForAgy: normalizeAgy,
			}
		}
		return ConnectResponse{
			On:   true,
			Mode: "direct_http",
			Name: srv.Name,
			URL:  srv.URL,
		}
	}

	// Stdio server: either shared process via hived HTTP proxy, or direct/exec launch.
	if srv.SharedProcess || normalizeAgy {
		if !proxyRunning {
			if err := h.Start(); err == nil {
				proxyRunning, proxyBase = h.ProxyInfo()
				h.proxyMu.RLock()
				tok = h.proxyToken
				h.proxyMu.RUnlock()
			}
		}
		if srv.SharedProcess && proxyRunning {
			u := fmt.Sprintf("%s/mcp/shared/%s", proxyBase, srv.ID)
			if normalizeAgy {
				u += "?normalize=agy"
			}
			return ConnectResponse{
				On:                    true,
				Mode:                  "proxy_http",
				Name:                  srv.Name,
				URL:                   u,
				Headers:               map[string]string{"Authorization": "Bearer " + tok},
				NormalizeSchemaForAgy: normalizeAgy,
			}
		}
	}

	return ConnectResponse{
		On:                    true,
		Mode:                  "exec",
		Name:                  srv.Name,
		Command:               srv.Command,
		Args:                  append([]string(nil), srv.Args...),
		Env:                   cloneMap(srv.Env),
		NormalizeSchemaForAgy: normalizeAgy,
	}
}

// Inspect probes either a managed server (by ID) or a discovered external server (by key).
func (h *Hub) Inspect(ctx context.Context, id, discoveredKey string, projectDirs []string) (InspectResult, error) {
	if strings.TrimSpace(id) != "" {
		srv, ok := h.GetByID(id)
		if !ok {
			return InspectResult{}, fmt.Errorf("未找到托管 MCP: %s", id)
		}
		return h.InspectServer(ctx, srv), nil
	}
	if strings.TrimSpace(discoveredKey) == "" {
		return InspectResult{}, errors.New("请提供 id 或 discovered_key")
	}

	h.mu.RLock()
	managedCopy := make([]ManagedServer, len(h.servers))
	copy(managedCopy, h.servers)
	homeDir := h.homeDir
	envFn := h.envFn
	h.mu.RUnlock()

	for _, ds := range DiscoverLocalServers(homeDir, projectDirs, managedCopy, envFn) {
		if ds.Key == discoveredKey {
			return h.InspectServer(ctx, ManagedServer{
				Name:      ds.Name,
				Transport: ds.Transport,
				Command:   ds.Command,
				Args:      ds.Args,
				Env:       ds.Env,
				URL:       ds.URL,
				Headers:   ds.Headers,
			}), nil
		}
	}
	return InspectResult{}, fmt.Errorf("未找到对应本机发现的 MCP: %s", discoveredKey)
}

// BuildACPMCPServers builds the ACP `session/new` `mcpServers` array for a headless ACP worker
// so headless team workers automatically receive Hive-managed MCP servers enabled for their agent.
func (h *Hub) BuildACPMCPServers(agent, workspace string) []map[string]any {
	h.mu.RLock()
	managedCopy := make([]ManagedServer, len(h.servers))
	copy(managedCopy, h.servers)
	hiveBin := h.hiveBin
	hiveHome := h.hiveHome
	h.mu.RUnlock()

	normAgent := normalizeAgentKey(agent)
	out := make([]map[string]any, 0)
	for _, srv := range managedCopy {
		if !srv.IsEnabledFor(normAgent, workspace) {
			continue
		}
		mode := srv.EffectiveDeliveryMode()
		useBridge := mode == "shared_proxy" || mode == "http_proxy" || (normAgent == "agy" && srv.NormalizeSchemaForAgy)
		useExec := !useBridge && mode == "exec_wrapper"

		if useBridge {
			out = append(out, map[string]any{
				"name":    srv.Name,
				"command": hiveBin,
				"args":    []string{"mcp-connect", "--id", srv.ID, "--agent", normAgent, "--cwd", workspace},
				"env": []map[string]string{
					{"name": "HIVE_HOME", "value": hiveHome},
				},
			})
		} else if useExec {
			out = append(out, map[string]any{
				"name":    srv.Name,
				"command": hiveBin,
				"args":    []string{"mcp-exec", "--id", srv.ID, "--agent", normAgent, "--cwd", workspace},
				"env": []map[string]string{
					{"name": "HIVE_HOME", "value": hiveHome},
				},
			})
		} else if srv.Transport == TransportStdio {
			out = append(out, map[string]any{
				"name":    srv.Name,
				"command": srv.Command,
				"args":    append([]string(nil), srv.Args...),
				"env":     []map[string]string{},
			})
		}
	}
	return out
}

func normalizeAgentList(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		n := normalizeAgentKey(raw)
		if n == "" {
			continue
		}
		if _, dup := seen[n]; !dup {
			seen[n] = struct{}{}
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

func cleanStringList(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		t := strings.TrimSpace(s)
		if t == "" {
			continue
		}
		if _, dup := seen[t]; !dup {
			seen[t] = struct{}{}
			out = append(out, t)
		}
	}
	return out
}

func cleanStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		tk := strings.TrimSpace(k)
		if tk != "" {
			out[tk] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func uniqueStrings(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}
