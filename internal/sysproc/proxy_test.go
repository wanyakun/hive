package sysproc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseMacOSScutilProxy(t *testing.T) {
	raw := `
<dictionary> {
  ExceptionsList : <array> {
    0 : *.local
    1 : 169.254/16
  }
  HTTPEnable : 1
  HTTPPort : 7897
  HTTPProxy : 127.0.0.1
  HTTPSEnable : 1
  HTTPSPort : 7897
  HTTPSProxy : 127.0.0.1
  SOCKSEnable : 1
  SOCKSPort : 7898
  SOCKSProxy : 127.0.0.1
}
`
	snap := ParseMacOSScutilProxy(raw)
	if snap.HTTPProxy != "http://127.0.0.1:7897" {
		t.Fatalf("unexpected HTTPProxy: %q", snap.HTTPProxy)
	}
	if snap.HTTPSProxy != "http://127.0.0.1:7897" {
		t.Fatalf("unexpected HTTPSProxy: %q", snap.HTTPSProxy)
	}
	if snap.AllProxy != "socks5://127.0.0.1:7898" {
		t.Fatalf("unexpected AllProxy: %q", snap.AllProxy)
	}
	if len(snap.NoProxy) != 2 {
		t.Fatalf("unexpected NoProxy: %v", snap.NoProxy)
	}
}

func TestParseWindowsRegProxy(t *testing.T) {
	raw := `
HKEY_CURRENT_USER\Software\Microsoft\Windows\CurrentVersion\Internet Settings
    ProxyEnable    REG_DWORD    0x1
    ProxyServer    REG_SZ    http=127.0.0.1:7897;https=127.0.0.1:7897;socks=127.0.0.1:7898
    ProxyOverride    REG_SZ    *.corp.local;<local>
`
	snap := ParseWindowsRegProxy(raw)
	if snap.HTTPProxy != "http://127.0.0.1:7897" || snap.AllProxy != "socks5://127.0.0.1:7898" {
		t.Fatalf("unexpected windows proxy: %+v", snap)
	}
	noProxy := mergeNoProxy(snap.NoProxy)
	if !strings.Contains(noProxy, ".corp.local") || !strings.Contains(noProxy, "127.0.0.1") {
		t.Fatalf("unexpected windows noProxy: %q", noProxy)
	}
}

func TestParseLinuxKDEKioslaverc(t *testing.T) {
	raw := `
[Proxy Settings]
ProxyType=1
httpProxy=http://127.0.0.1 7897
httpsProxy=http://127.0.0.1 7897
NoProxyFor=localhost,*.internal
`
	snap := ParseLinuxKDEKioslaverc(raw)
	if snap.HTTPProxy != "http://127.0.0.1:7897" || snap.HTTPSProxy != "http://127.0.0.1:7897" {
		t.Fatalf("unexpected KDE proxy: %+v", snap)
	}
}

func TestApplyProxyAndAgentEnvPrecedence(t *testing.T) {
	base := []string{"PATH=/usr/bin", "HTTPS_PROXY=http://old:1"}
	direct := ResolveProxyEnv(NetworkProxyPrefs{Mode: "direct"}, base, SystemProxySnapshot{})
	cleared := ApplyProxyAndAgentEnv(base, direct, nil, map[string]string{"HIVE_SESSION_ID": "hs_1"})
	for _, kv := range cleared {
		if strings.HasPrefix(strings.ToUpper(kv), "HTTPS_PROXY=") {
			t.Fatalf("expected direct mode to remove HTTPS_PROXY, got %q", kv)
		}
	}

	custom := ResolveProxyEnv(NetworkProxyPrefs{
		Mode:        "custom",
		ProxyURL:    "127.0.0.1:7897",
		BypassRules: "*.internal",
	}, nil, SystemProxySnapshot{})
	merged := ApplyProxyAndAgentEnv(
		[]string{"PATH=/usr/bin"},
		custom,
		map[string]string{"HTTPS_PROXY": "http://127.0.0.1:9999", "FOO": "bar"},
		map[string]string{"HIVE_SESSION_ID": "hs_2"},
	)
	envMap := make(map[string]string)
	for _, kv := range merged {
		if idx := strings.IndexByte(kv, '='); idx > 0 {
			envMap[kv[:idx]] = kv[idx+1:]
		}
	}
	if envMap["HTTPS_PROXY"] != "http://127.0.0.1:9999" {
		t.Fatalf("expected agent env to override global proxy, got %q", envMap["HTTPS_PROXY"])
	}
	if envMap["HTTP_PROXY"] != "http://127.0.0.1:7897" {
		t.Fatalf("expected HTTP_PROXY from custom proxy, got %q", envMap["HTTP_PROXY"])
	}
	if envMap["FOO"] != "bar" || envMap["HIVE_SESSION_ID"] != "hs_2" {
		t.Fatalf("unexpected merged env: %+v", envMap)
	}
}

func TestLoadHiveProxyAndAgentEnvFromUIPrefs(t *testing.T) {
	dir := t.TempDir()
	doc := `{
  "network_proxy": {
    "mode": "custom",
    "proxy_url": "http://127.0.0.1:7897",
    "bypass_rules": "10.0.0.0/8"
  },
  "agent_configs": {
    "agy": {
      "env_vars": "FOO=bar\n# comment\nexport BAZ='qux'"
    }
  }
}`
	if err := os.WriteFile(filepath.Join(dir, "ui-prefs.json"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	prefs, agentEnv := LoadHiveProxyAndAgentEnv(dir, "agy")
	if prefs.Mode != "custom" || prefs.ProxyURL != "http://127.0.0.1:7897" {
		t.Fatalf("unexpected prefs: %+v", prefs)
	}
	if agentEnv["FOO"] != "bar" || agentEnv["BAZ"] != "qux" {
		t.Fatalf("unexpected agentEnv: %+v", agentEnv)
	}
}
