package sysproc

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// NetworkProxyPrefs mirrors DesktopPrefs.network_proxy in `~/.hive/ui-prefs.json` so both the
// Rust desktop app and Go `hived` headless workers share a single source of truth.
type NetworkProxyPrefs struct {
	Mode                string `json:"mode"`
	ProxyURL            string `json:"proxy_url"`
	BypassRules         string `json:"bypass_rules"`
	InjectIntoTerminals *bool  `json:"inject_into_terminals,omitempty"`
}

type uiPrefsProxyDoc struct {
	NetworkProxy *NetworkProxyPrefs          `json:"network_proxy"`
	AgentConfigs map[string]uiAgentEnvConfig `json:"agent_configs"`
}

type uiAgentEnvConfig struct {
	EnvVars string `json:"env_vars"`
}

// SystemProxySnapshot holds the cross-platform OS proxy settings detected dynamically.
type SystemProxySnapshot struct {
	HTTPProxy  string
	HTTPSProxy string
	AllProxy   string
	NoProxy    []string
	PACURL     string
}

func (s SystemProxySnapshot) HasAny() bool {
	return s.HTTPProxy != "" || s.HTTPSProxy != "" || s.AllProxy != ""
}

// ResolvedProxyEnv represents the effective proxy environment mutation for a child process.
type ResolvedProxyEnv struct {
	ClearAll bool
	Vars     map[string]string
}

var (
	sysProxyCacheMu sync.Mutex
	sysProxyCached  SystemProxySnapshot
	sysProxyFetched time.Time
)

const sysProxyCacheTTL = 3 * time.Second

// LoadHiveProxyAndAgentEnv reads `~/.hive/ui-prefs.json` (when present) to obtain the unified
// network proxy settings and optional per-driver `env_vars`.
func LoadHiveProxyAndAgentEnv(hiveHome, driver string) (NetworkProxyPrefs, map[string]string) {
	prefs := NetworkProxyPrefs{Mode: "auto"}
	agentEnv := make(map[string]string)

	home := strings.TrimSpace(hiveHome)
	if home == "" {
		if uHome, err := os.UserHomeDir(); err == nil && uHome != "" {
			home = filepath.Join(uHome, ".hive")
		}
	}
	if home == "" {
		return prefs, agentEnv
	}

	raw, err := os.ReadFile(filepath.Join(home, "ui-prefs.json"))
	if err != nil {
		return prefs, agentEnv
	}
	var doc uiPrefsProxyDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return prefs, agentEnv
	}
	if doc.NetworkProxy != nil {
		prefs = *doc.NetworkProxy
		if strings.TrimSpace(prefs.Mode) == "" {
			prefs.Mode = "auto"
		}
	}
	if drv := strings.ToLower(strings.TrimSpace(driver)); drv != "" && doc.AgentConfigs != nil {
		if cfg, ok := doc.AgentConfigs[drv]; ok {
			for k, v := range ParseAgentEnvVars(cfg.EnvVars) {
				agentEnv[k] = v
			}
		}
	}
	return prefs, agentEnv
}

// ParseAgentEnvVars parses newline-separated `KEY=VALUE` entries (ignoring comments/blank lines).
func ParseAgentEnvVars(raw string) map[string]string {
	out := make(map[string]string)
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		idx := strings.IndexByte(line, '=')
		if idx <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:idx])
		v := strings.TrimSpace(line[idx+1:])
		if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
			v = v[1 : len(v)-1]
		}
		if k != "" {
			out[k] = v
		}
	}
	return out
}

// NormalizeProxyURL validates and normalizes a proxy URL (bare host:port defaults to http://).
func NormalizeProxyURL(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 2048 {
		return "", false
	}
	if strings.ContainsAny(trimmed, " \t\r\n") {
		return "", false
	}
	cand := trimmed
	if !strings.Contains(cand, "://") {
		cand = "http://" + cand
	}
	u, err := url.Parse(cand)
	if err != nil || u.Hostname() == "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "http", "https", "socks", "socks4", "socks5", "socks5h":
	default:
		return "", false
	}
	var b strings.Builder
	b.WriteString(scheme)
	b.WriteString("://")
	if u.User != nil {
		b.WriteString(u.User.String())
		b.WriteByte('@')
	}
	b.WriteString(u.Host)
	return b.String(), true
}

func normalizeBypassList(raw string) []string {
	var out []string
	seen := make(map[string]struct{})
	add := func(v string) {
		low := strings.ToLower(v)
		if _, ok := seen[low]; ok {
			return
		}
		seen[low] = struct{}{}
		out = append(out, v)
	}
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '\r' || r == ' ' || r == '\t'
	})
	for _, tok := range fields {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		if strings.EqualFold(tok, "<local>") {
			add("127.0.0.1")
			add("localhost")
			add("::1")
			continue
		}
		if strings.HasPrefix(tok, "*.") {
			tok = "." + strings.TrimPrefix(tok, "*.")
		}
		add(tok)
	}
	return out
}

func mergeNoProxy(lists ...[]string) string {
	var out []string
	seen := make(map[string]struct{})
	add := func(v string) {
		low := strings.ToLower(v)
		if _, ok := seen[low]; ok {
			return
		}
		seen[low] = struct{}{}
		out = append(out, v)
	}
	add("127.0.0.1")
	add("localhost")
	add("::1")
	for _, list := range lists {
		for _, item := range list {
			for _, cleaned := range normalizeBypassList(item) {
				add(cleaned)
			}
		}
	}
	return strings.Join(out, ",")
}

// DetectSystemProxy probes the active OS proxy settings with a short 3s cache.
func DetectSystemProxy() SystemProxySnapshot {
	sysProxyCacheMu.Lock()
	if !sysProxyFetched.IsZero() && time.Since(sysProxyFetched) < sysProxyCacheTTL {
		snap := sysProxyCached
		sysProxyCacheMu.Unlock()
		return snap
	}
	sysProxyCacheMu.Unlock()

	var snap SystemProxySnapshot
	switch runtime.GOOS {
	case "darwin":
		snap = probeMacOSScutilProxy()
	case "windows":
		snap = probeWindowsRegistryProxy()
	case "linux":
		snap = probeLinuxDesktopProxy()
	}

	sysProxyCacheMu.Lock()
	sysProxyCached = snap
	sysProxyFetched = time.Now()
	sysProxyCacheMu.Unlock()
	return snap
}

func probeMacOSScutilProxy() SystemProxySnapshot {
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/sbin/scutil", "--proxy")
	out, err := cmd.Output()
	if err != nil {
		return SystemProxySnapshot{}
	}
	return ParseMacOSScutilProxy(string(out))
}

// ParseMacOSScutilProxy parses `scutil --proxy` output into a SystemProxySnapshot.
func ParseMacOSScutilProxy(raw string) SystemProxySnapshot {
	kv := make(map[string]string)
	var exceptions []string
	inExceptions := false
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if inExceptions {
			if trimmed == "}" {
				inExceptions = false
				continue
			}
			if idx := strings.IndexByte(trimmed, ':'); idx >= 0 {
				v := strings.TrimSpace(trimmed[idx+1:])
				if v != "" {
					exceptions = append(exceptions, v)
				}
			}
			continue
		}
		if strings.HasPrefix(trimmed, "ExceptionsList") && strings.Contains(trimmed, "{") {
			inExceptions = true
			continue
		}
		if idx := strings.IndexByte(trimmed, ':'); idx > 0 {
			kv[strings.TrimSpace(trimmed[:idx])] = strings.TrimSpace(trimmed[idx+1:])
		}
	}

	enabled := func(key string) bool { return kv[key] == "1" }
	makeURL := func(scheme, hostKey, portKey string) string {
		host := strings.TrimSpace(kv[hostKey])
		if host == "" {
			return ""
		}
		if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
			host = "[" + host + "]"
		}
		port := strings.TrimSpace(kv[portKey])
		if port != "" && port != "0" {
			return scheme + "://" + host + ":" + port
		}
		return scheme + "://" + host
	}

	var httpP, httpsP, socksP, pac string
	if enabled("HTTPEnable") {
		httpP = makeURL("http", "HTTPProxy", "HTTPPort")
	}
	if enabled("HTTPSEnable") {
		httpsP = makeURL("http", "HTTPSProxy", "HTTPSPort")
	}
	if enabled("SOCKSEnable") {
		socksP = makeURL("socks5", "SOCKSProxy", "SOCKSPort")
	}
	if enabled("ProxyAutoConfigEnable") {
		pac = strings.TrimSpace(kv["ProxyAutoConfigURLString"])
	}

	effHTTP := firstNonEmpty(httpP, httpsP)
	effHTTPS := firstNonEmpty(httpsP, httpP)
	effAll := firstNonEmpty(socksP, effHTTPS, effHTTP)
	return SystemProxySnapshot{
		HTTPProxy:  effHTTP,
		HTTPSProxy: effHTTPS,
		AllProxy:   effAll,
		NoProxy:    exceptions,
		PACURL:     pac,
	}
}

func probeWindowsRegistryProxy() SystemProxySnapshot {
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, "reg", "query", `HKCU\Software\Microsoft\Windows\CurrentVersion\Internet Settings`)
	out, err := cmd.Output()
	if err != nil {
		return SystemProxySnapshot{}
	}
	return ParseWindowsRegProxy(string(out))
}

// ParseWindowsRegProxy parses `reg query ...\Internet Settings` output.
func ParseWindowsRegProxy(raw string) SystemProxySnapshot {
	var enabled bool
	var server, override, pac string

	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 3 {
			continue
		}
		name := strings.ToLower(fields[0])
		val := strings.Join(fields[2:], " ")
		switch name {
		case "proxyenable":
			enabled = val == "0x1" || val == "1"
		case "proxyserver":
			server = val
		case "proxyoverride":
			override = val
		case "autoconfigurl":
			pac = val
		}
	}

	snap := SystemProxySnapshot{PACURL: pac}
	if !enabled || strings.TrimSpace(server) == "" {
		return snap
	}
	if strings.Contains(server, "=") {
		for _, entry := range strings.Split(server, ";") {
			entry = strings.TrimSpace(entry)
			idx := strings.IndexByte(entry, '=')
			if idx <= 0 {
				continue
			}
			proto := strings.ToLower(strings.TrimSpace(entry[:idx]))
			addr := strings.TrimSpace(entry[idx+1:])
			switch proto {
			case "http":
				if u, ok := NormalizeProxyURL(addr); ok {
					snap.HTTPProxy = u
				}
			case "https":
				if u, ok := NormalizeProxyURL(addr); ok {
					snap.HTTPSProxy = u
				}
			case "socks", "socks5":
				if !strings.Contains(addr, "://") {
					addr = "socks5://" + addr
				}
				if u, ok := NormalizeProxyURL(addr); ok {
					snap.AllProxy = u
				}
			}
		}
	} else if u, ok := NormalizeProxyURL(server); ok {
		snap.HTTPProxy = u
		snap.HTTPSProxy = u
		snap.AllProxy = u
	}

	snap.HTTPProxy = firstNonEmpty(snap.HTTPProxy, snap.HTTPSProxy)
	snap.HTTPSProxy = firstNonEmpty(snap.HTTPSProxy, snap.HTTPProxy)
	snap.AllProxy = firstNonEmpty(snap.AllProxy, snap.HTTPSProxy, snap.HTTPProxy)
	if override != "" {
		snap.NoProxy = normalizeBypassList(override)
	}
	return snap
}

func probeLinuxDesktopProxy() SystemProxySnapshot {
	if snap := probeLinuxGnomeProxy(); snap.HasAny() || snap.PACURL != "" {
		return snap
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if raw, err := os.ReadFile(filepath.Join(home, ".config", "kioslaverc")); err == nil {
			return ParseLinuxKDEKioslaverc(string(raw))
		}
	}
	return SystemProxySnapshot{}
}

func probeLinuxGnomeProxy() SystemProxySnapshot {
	gget := func(schema, key string) string {
		ctx, cancel := context.WithTimeout(context.Background(), 1000*time.Millisecond)
		defer cancel()
		out, err := exec.CommandContext(ctx, "gsettings", "get", schema, key).Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	mode := strings.Trim(gget("org.gnome.system.proxy", "mode"), "'\"")
	if mode == "auto" {
		return SystemProxySnapshot{
			PACURL: strings.Trim(gget("org.gnome.system.proxy", "autoconfig-url"), "'\""),
		}
	}
	if mode != "manual" {
		return SystemProxySnapshot{}
	}
	endpoint := func(sub, scheme string) string {
		schema := "org.gnome.system.proxy." + sub
		host := strings.Trim(gget(schema, "host"), "'\"")
		if host == "" {
			return ""
		}
		port, _ := strconv.Atoi(strings.TrimSpace(gget(schema, "port")))
		if port > 0 {
			return scheme + "://" + host + ":" + strconv.Itoa(port)
		}
		return scheme + "://" + host
	}
	httpP := endpoint("http", "http")
	httpsP := endpoint("https", "http")
	socksP := endpoint("socks", "socks5")
	rawIgnore := gget("org.gnome.system.proxy", "ignore-hosts")
	rawIgnore = strings.TrimSpace(strings.TrimPrefix(rawIgnore, "@as"))
	rawIgnore = strings.Trim(rawIgnore, "[]")
	var noProxy []string
	for _, item := range strings.Split(rawIgnore, ",") {
		s := strings.Trim(strings.TrimSpace(item), "'\"")
		if s != "" {
			noProxy = append(noProxy, s)
		}
	}
	effHTTP := firstNonEmpty(httpP, httpsP)
	effHTTPS := firstNonEmpty(httpsP, httpP)
	effAll := firstNonEmpty(socksP, effHTTPS, effHTTP)
	return SystemProxySnapshot{
		HTTPProxy:  effHTTP,
		HTTPSProxy: effHTTPS,
		AllProxy:   effAll,
		NoProxy:    noProxy,
	}
}

// ParseLinuxKDEKioslaverc parses `~/.config/kioslaverc` `[Proxy Settings]`.
func ParseLinuxKDEKioslaverc(raw string) SystemProxySnapshot {
	inSection := false
	proxyType := 0
	var httpRaw, httpsRaw, socksRaw, noProxyRaw, pacRaw string
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			inSection = strings.EqualFold(trimmed, "[Proxy Settings]")
			continue
		}
		if !inSection {
			continue
		}
		idx := strings.IndexByte(trimmed, '=')
		if idx <= 0 {
			continue
		}
		k := strings.TrimSpace(trimmed[:idx])
		v := strings.TrimSpace(trimmed[idx+1:])
		switch k {
		case "ProxyType":
			proxyType, _ = strconv.Atoi(v)
		case "httpProxy":
			httpRaw = v
		case "httpsProxy":
			httpsRaw = v
		case "socksProxy":
			socksRaw = v
		case "NoProxyFor":
			noProxyRaw = v
		case "Proxy Config Script":
			pacRaw = v
		}
	}
	if proxyType == 2 && pacRaw != "" {
		return SystemProxySnapshot{PACURL: pacRaw}
	}
	if proxyType != 1 {
		return SystemProxySnapshot{}
	}
	parseAddr := func(val, defaultScheme string) string {
		val = strings.TrimSpace(val)
		if val == "" {
			return ""
		}
		if idx := strings.LastIndexByte(val, ' '); idx > 0 {
			portPart := strings.TrimSpace(val[idx+1:])
			if _, err := strconv.Atoi(portPart); err == nil {
				val = strings.TrimSpace(val[:idx]) + ":" + portPart
			}
		}
		if !strings.Contains(val, "://") {
			val = defaultScheme + "://" + val
		}
		u, ok := NormalizeProxyURL(val)
		if !ok {
			return ""
		}
		return u
	}
	httpP := parseAddr(httpRaw, "http")
	httpsP := parseAddr(httpsRaw, "http")
	socksP := parseAddr(socksRaw, "socks5")
	effHTTP := firstNonEmpty(httpP, httpsP)
	effHTTPS := firstNonEmpty(httpsP, httpP)
	effAll := firstNonEmpty(socksP, effHTTPS, effHTTP)
	return SystemProxySnapshot{
		HTTPProxy:  effHTTP,
		HTTPSProxy: effHTTPS,
		AllProxy:   effAll,
		NoProxy:    normalizeBypassList(noProxyRaw),
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func isProxyKey(k string) bool {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "http_proxy", "https_proxy", "all_proxy", "no_proxy":
		return true
	default:
		return false
	}
}

// ResolveProxyEnv computes the proxy environment variables to apply to a subprocess based on
// Hive's `NetworkProxyPrefs`, existing base environment, and live OS system proxy settings.
func ResolveProxyEnv(prefs NetworkProxyPrefs, baseEnv []string, sysProxy SystemProxySnapshot) ResolvedProxyEnv {
	mode := strings.ToLower(strings.TrimSpace(prefs.Mode))
	switch mode {
	case "direct":
		return ResolvedProxyEnv{ClearAll: true}
	case "custom":
		u, ok := NormalizeProxyURL(prefs.ProxyURL)
		if !ok {
			return ResolvedProxyEnv{}
		}
		noProxy := mergeNoProxy(normalizeBypassList(prefs.BypassRules))
		return ResolvedProxyEnv{
			Vars: buildProxyMap(u, u, u, noProxy),
		}
	default: // "auto"
		if hasInheritedProxy(baseEnv) {
			return ResolvedProxyEnv{}
		}
		if !sysProxy.HasAny() {
			return ResolvedProxyEnv{}
		}
		noProxy := mergeNoProxy(sysProxy.NoProxy, normalizeBypassList(prefs.BypassRules))
		return ResolvedProxyEnv{
			Vars: buildProxyMap(sysProxy.HTTPProxy, sysProxy.HTTPSProxy, sysProxy.AllProxy, noProxy),
		}
	}
}

func hasInheritedProxy(env []string) bool {
	for _, kv := range env {
		idx := strings.IndexByte(kv, '=')
		if idx <= 0 {
			continue
		}
		k := strings.ToLower(kv[:idx])
		v := strings.TrimSpace(kv[idx+1:])
		if v != "" && (k == "http_proxy" || k == "https_proxy" || k == "all_proxy") {
			return true
		}
	}
	return false
}

func buildProxyMap(httpP, httpsP, allP, noProxy string) map[string]string {
	vars := make(map[string]string, 8)
	setDual := func(upper, lower, val string) {
		if val == "" {
			return
		}
		vars[upper] = val
		if runtime.GOOS != "windows" {
			vars[lower] = val
		}
	}
	setDual("HTTP_PROXY", "http_proxy", httpP)
	setDual("HTTPS_PROXY", "https_proxy", httpsP)
	setDual("ALL_PROXY", "all_proxy", allP)
	setDual("NO_PROXY", "no_proxy", noProxy)
	return vars
}

// ApplyProxyAndAgentEnv applies Hive's unified 4-layer environment precedence onto `baseEnv`:
// 1. Existing base env
// 2. Hive network proxy (`auto` / `custom` / `direct`)
// 3. Per-agent `env_vars` from `~/.hive/ui-prefs.json`
// 4. Hive runtime overrides (`runtimeOverrides`)
func ApplyProxyAndAgentEnv(
	baseEnv []string,
	proxyEnv ResolvedProxyEnv,
	agentEnv map[string]string,
	runtimeOverrides map[string]string,
) []string {
	overrides := make(map[string]string, len(proxyEnv.Vars)+len(agentEnv)+len(runtimeOverrides))
	for k, v := range proxyEnv.Vars {
		overrides[k] = v
	}
	for k, v := range agentEnv {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if isProxyKey(k) {
			overrides[strings.ToUpper(k)] = v
			if runtime.GOOS != "windows" {
				overrides[strings.ToLower(k)] = v
			}
		} else {
			overrides[k] = v
		}
	}
	for k, v := range runtimeOverrides {
		overrides[k] = v
	}

	dropKey := func(k string) bool {
		if proxyEnv.ClearAll && isProxyKey(k) {
			return true
		}
		if runtime.GOOS == "windows" {
			for ok := range overrides {
				if strings.EqualFold(ok, k) {
					return true
				}
			}
			return false
		}
		_, replace := overrides[k]
		return replace
	}

	out := make([]string, 0, len(baseEnv)+len(overrides))
	for _, kv := range baseEnv {
		if idx := strings.IndexByte(kv, '='); idx > 0 {
			if dropKey(kv[:idx]) {
				continue
			}
		}
		out = append(out, kv)
	}
	for k, v := range overrides {
		if proxyEnv.ClearAll && isProxyKey(k) && strings.TrimSpace(v) == "" {
			continue
		}
		out = append(out, k+"="+v)
	}
	return out
}
