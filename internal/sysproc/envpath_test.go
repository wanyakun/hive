package sysproc

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestExtractMarkedPathIgnoresBannerNoise(t *testing.T) {
	raw := "Welcome to zsh!\nSome plugin notice\n__HIVE_PATH_START__/Users/test/.nvm/versions/node/v22.21.1/bin:/opt/homebrew/bin:/usr/bin__HIVE_PATH_END__\nbye\n"
	got, ok := ExtractMarkedPath(raw)
	if !ok {
		t.Fatal("expected ExtractMarkedPath to succeed")
	}
	want := "/Users/test/.nvm/versions/node/v22.21.1/bin:/opt/homebrew/bin:/usr/bin"
	if got != want {
		t.Fatalf("ExtractMarkedPath = %q, want %q", got, want)
	}

	if _, ok := ExtractMarkedPath("no markers here"); ok {
		t.Fatal("expected ExtractMarkedPath to fail without markers")
	}
}

func TestMergeEnrichedPathPartsPrioritizesLoginShellAndNvmFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix path merge test")
	}

	home := t.TempDir()
	localBin := filepath.Join(home, ".local", "bin")
	nvmOld := filepath.Join(home, ".nvm", "versions", "node", "v20.11.0", "bin")
	nvmNew := filepath.Join(home, ".nvm", "versions", "node", "v22.21.1", "bin")
	customLoginBin := filepath.Join(home, "custom-login-bin")
	for _, d := range []string{localBin, nvmOld, nvmNew, customLoginBin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	merged := MergeEnrichedPathParts(
		customLoginBin+string(os.PathListSeparator)+nvmOld,
		"/usr/bin:/bin",
		home,
	)
	parts := filepath.SplitList(merged)
	indexOf := func(target string) int {
		for i, p := range parts {
			if p == target {
				return i
			}
		}
		return -1
	}

	if idx := indexOf(customLoginBin); idx != 0 {
		t.Fatalf("expected login-shell dir first, got idx=%d in %q", idx, merged)
	}
	if indexOf(nvmOld) < 0 || indexOf(nvmNew) < 0 || indexOf(localBin) < 0 {
		t.Fatalf("expected nvm and .local/bin dirs in merged PATH: %q", merged)
	}
	if indexOf(nvmOld) > indexOf(nvmNew) {
		t.Fatalf("expected active login-shell nvm version before fallback scan: %q", merged)
	}

	// Verify descending NVM order when login-shell PATH is empty (e.g. timed out or missing .zshrc).
	fallbackOnly := MergeEnrichedPathParts("", "/usr/bin:/bin", home)
	fbParts := filepath.SplitList(fallbackOnly)
	fbIdx := func(target string) int {
		for i, p := range fbParts {
			if p == target {
				return i
			}
		}
		return -1
	}
	if fbIdx(nvmNew) < 0 || fbIdx(nvmOld) < 0 || fbIdx(nvmNew) > fbIdx(nvmOld) {
		t.Fatalf("expected newest NVM bin before older NVM bin in fallback PATH: %q", fallbackOnly)
	}
	if !strings.Contains(fallbackOnly, "/usr/bin") {
		t.Fatalf("expected /usr/bin preserved in fallback PATH: %q", fallbackOnly)
	}
}

func TestEnsureEnrichedProcessPathPopulatesNonEmptyPath(t *testing.T) {
	got := EnsureEnrichedProcessPath()
	if strings.TrimSpace(got) == "" {
		t.Fatal("expected non-empty enriched PATH")
	}
	if runtime.GOOS != "windows" && !strings.Contains(os.Getenv("PATH"), "/usr/bin") {
		t.Fatalf("expected process PATH to retain /usr/bin, got %q", os.Getenv("PATH"))
	}
}

func TestExtractMarkedLoginEnvExtractsPathAndAllowedProxiesOnly(t *testing.T) {
	raw := "banner line\n__HIVE_PATH_START__/opt/homebrew/bin:/usr/bin__HIVE_PATH_END__" +
		"__HIVE_PROXY_START__\n" +
		"HTTP_PROXY=http://127.0.0.1:7890\n" +
		"HTTPS_PROXY=http://127.0.0.1:7890\n" +
		"ALL_PROXY=socks5://127.0.0.1:7890\n" +
		"NO_PROXY=localhost,127.0.0.1\n" +
		"http_proxy=\n" +
		"SECRET_TOKEN=must-not-be-captured\n" +
		"__HIVE_PROXY_END__\n"
	pathVal, proxies, ok := ExtractMarkedLoginEnv(raw)
	if !ok {
		t.Fatal("expected ExtractMarkedLoginEnv to succeed")
	}
	if pathVal != "/opt/homebrew/bin:/usr/bin" {
		t.Fatalf("unexpected pathVal: %q", pathVal)
	}
	if proxies["HTTPS_PROXY"] != "http://127.0.0.1:7890" || proxies["ALL_PROXY"] != "socks5://127.0.0.1:7890" {
		t.Fatalf("unexpected proxies: %+v", proxies)
	}
	if _, leaked := proxies["SECRET_TOKEN"]; leaked {
		t.Fatalf("unexpected non-proxy var captured: %+v", proxies)
	}
	if _, empty := proxies["http_proxy"]; empty {
		t.Fatalf("expected empty proxy value to be omitted: %+v", proxies)
	}
}
