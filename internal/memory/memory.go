package memory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// MaxMemoryBytes caps the total on-disk size of <repoRoot>/.hive/MEMORY.md (16 KiB, including version header).
	MaxMemoryBytes = 16 * 1024
	// MaxPromptMemoryBytes caps the MEMORY.md excerpt injected on a member's first turn (6 KiB).
	MaxPromptMemoryBytes = 6 * 1024
	// MaxSoulBytes caps the SOUL.md content loaded per member role (6 KiB).
	MaxSoulBytes = 6 * 1024
)

// ErrMemoryVersionConflict is returned by WriteMemory when expectedVersion does not match the current on-disk version.
var ErrMemoryVersionConflict = errors.New("memory version conflict")

// MemoryDoc represents the versioned project memory document persisted at <repoRoot>/.hive/MEMORY.md.
type MemoryDoc struct {
	Version   int    `json:"version"`
	Content   string `json:"content"`
	Path      string `json:"path"`
	UpdatedAt int64  `json:"updated_at"`
	ByteSize  int    `json:"byte_size"`
}

var (
	memoryVersionHeaderRe = regexp.MustCompile(`^<!--\s*hive-memory-version:\s*(\d+)\s*-->$`)

	pathLocksMu sync.Mutex
	pathLocks   = make(map[string]*sync.Mutex)

	// nowFunc allows deterministic clock overrides inside unit tests.
	nowFunc = time.Now
)

// MemoryPath returns the canonical path <repoRoot>/.hive/MEMORY.md.
func MemoryPath(repoRoot string) string {
	return filepath.Join(filepath.Clean(strings.TrimSpace(repoRoot)), ".hive", "MEMORY.md")
}

func pathLock(targetPath string) *sync.Mutex {
	key := canonicalLockKey(targetPath)
	pathLocksMu.Lock()
	defer pathLocksMu.Unlock()
	mu, ok := pathLocks[key]
	if !ok {
		mu = &sync.Mutex{}
		pathLocks[key] = mu
	}
	return mu
}

func canonicalLockKey(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved)
	}
	parent := filepath.Dir(abs)
	if resolvedParent, err := filepath.EvalSymlinks(parent); err == nil {
		return filepath.Clean(filepath.Join(resolvedParent, filepath.Base(abs)))
	}
	grandParent := filepath.Dir(parent)
	if resolvedGrand, err := filepath.EvalSymlinks(grandParent); err == nil {
		return filepath.Clean(filepath.Join(resolvedGrand, filepath.Base(parent), filepath.Base(abs)))
	}
	return filepath.Clean(abs)
}

// ReadMemory reads <repoRoot>/.hive/MEMORY.md and parses its optimistic-lock version header.
// If the file does not exist yet, it returns Version=0, Content="", ByteSize=0 with nil error.
func ReadMemory(repoRoot string) (*MemoryDoc, error) {
	if strings.TrimSpace(repoRoot) == "" {
		return nil, fmt.Errorf("repoRoot must not be empty")
	}
	memPath := MemoryPath(repoRoot)
	mu := pathLock(memPath)
	mu.Lock()
	defer mu.Unlock()
	return readMemoryLocked(memPath)
}

func readMemoryLocked(memPath string) (*MemoryDoc, error) {
	data, err := os.ReadFile(memPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &MemoryDoc{
				Version:   0,
				Content:   "",
				Path:      memPath,
				UpdatedAt: 0,
				ByteSize:  0,
			}, nil
		}
		return nil, fmt.Errorf("read memory %s: %w", memPath, err)
	}
	var updatedAt int64
	if info, serr := os.Stat(memPath); serr == nil {
		updatedAt = info.ModTime().Unix()
	}
	ver, body := parseMemoryRaw(string(data))
	return &MemoryDoc{
		Version:   ver,
		Content:   body,
		Path:      memPath,
		UpdatedAt: updatedAt,
		ByteSize:  len(data),
	}, nil
}

// WriteMemory persists content to <repoRoot>/.hive/MEMORY.md using strict optimistic concurrency control
// and atomic temp-file rename while bounding total file size to <= MaxMemoryBytes (16 KiB).
//
// Strict expectedVersion semantics:
//   - expectedVersion < 0 (e.g. -1): force overwrite unconditionally regardless of current version.
//   - expectedVersion == 0: create-only; succeeds only when MEMORY.md does not exist yet (current Version == 0),
//     otherwise returns ErrMemoryVersionConflict.
//   - expectedVersion > 0: compare-and-swap; succeeds only when expectedVersion == current Version,
//     otherwise returns ErrMemoryVersionConflict.
func WriteMemory(repoRoot, content string, expectedVersion int) (*MemoryDoc, error) {
	if strings.TrimSpace(repoRoot) == "" {
		return nil, fmt.Errorf("repoRoot must not be empty")
	}
	memPath := MemoryPath(repoRoot)
	mu := pathLock(memPath)
	mu.Lock()
	defer mu.Unlock()

	cur, err := readMemoryLocked(memPath)
	if err != nil {
		return nil, err
	}
	if expectedVersion >= 0 && expectedVersion != cur.Version {
		return nil, fmt.Errorf("%w: expected version %d, current version %d", ErrMemoryVersionConflict, expectedVersion, cur.Version)
	}

	nextVersion := cur.Version + 1
	normalized := normalizeMemoryBody(content)
	return writeMemoryVersionLocked(memPath, nextVersion, normalized)
}

// AppendMemoryEntry appends a dated section "## [YYYY-MM-DD] <title> (<sessionID>)" to <repoRoot>/.hive/MEMORY.md.
// When the resulting file would exceed MaxMemoryBytes (16 KiB), oldest "## [" sections are automatically
// evicted first so the newest knowledge stays intact with valid UTF-8 and total size <= 16 KiB.
func AppendMemoryEntry(repoRoot, sessionID, title, summary string) (*MemoryDoc, error) {
	if strings.TrimSpace(repoRoot) == "" {
		return nil, fmt.Errorf("repoRoot must not be empty")
	}
	memPath := MemoryPath(repoRoot)
	mu := pathLock(memPath)
	mu.Lock()
	defer mu.Unlock()

	cur, err := readMemoryLocked(memPath)
	if err != nil {
		return nil, err
	}

	entry := formatMemoryEntry(nowFunc(), sessionID, title, summary)
	var combined string
	if strings.TrimSpace(cur.Content) == "" {
		combined = entry
	} else {
		combined = strings.TrimRight(cur.Content, "\n") + "\n\n" + entry
	}

	nextVersion := cur.Version + 1
	return writeMemoryVersionLocked(memPath, nextVersion, combined)
}

func formatMemoryEntry(now time.Time, sessionID, title, summary string) string {
	cleanTitle := singleLineClean(title)
	if cleanTitle == "" {
		cleanTitle = "经验沉淀"
	}
	cleanSession := singleLineClean(sessionID)
	dateStr := now.Format("2006-01-02")

	var headerLine string
	if cleanSession != "" {
		headerLine = fmt.Sprintf("## [%s] %s (%s)", dateStr, cleanTitle, cleanSession)
	} else {
		headerLine = fmt.Sprintf("## [%s] %s", dateStr, cleanTitle)
	}

	cleanSummary := normalizeMemoryBody(summary)
	cleanSummary = strings.Trim(cleanSummary, "\n")
	if cleanSummary == "" {
		return headerLine + "\n"
	}
	return headerLine + "\n\n" + cleanSummary + "\n"
}

func writeMemoryVersionLocked(memPath string, nextVersion int, body string) (*MemoryDoc, error) {
	finalBytes, boundedBody := serializeBoundedMemory(nextVersion, body, MaxMemoryBytes)
	if err := atomicWriteFile(memPath, finalBytes, 0o644); err != nil {
		return nil, err
	}
	updatedAt := nowFunc().Unix()
	if info, serr := os.Stat(memPath); serr == nil {
		updatedAt = info.ModTime().Unix()
	}
	return &MemoryDoc{
		Version:   nextVersion,
		Content:   boundedBody,
		Path:      memPath,
		UpdatedAt: updatedAt,
		ByteSize:  len(finalBytes),
	}, nil
}

func serializeBoundedMemory(version int, body string, maxTotalBytes int) ([]byte, string) {
	header := fmt.Sprintf("<!-- hive-memory-version: %d -->\n", version)
	bodyBudget := maxTotalBytes - len(header)
	if bodyBudget < 0 {
		bodyBudget = 0
	}
	bounded := boundMemoryContent(body, bodyBudget)
	raw := header + bounded
	if len(raw) > maxTotalBytes {
		bounded = TruncateUTF8Bytes(bounded, bodyBudget)
		raw = header + bounded
	}
	return []byte(raw), bounded
}

func parseMemoryRaw(raw string) (int, string) {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	if normalized == "" {
		return 0, ""
	}
	firstLine := normalized
	rest := ""
	if idx := strings.IndexByte(normalized, '\n'); idx >= 0 {
		firstLine = normalized[:idx]
		rest = normalized[idx+1:]
	}
	if m := memoryVersionHeaderRe.FindStringSubmatch(strings.TrimSpace(firstLine)); len(m) == 2 {
		ver, err := strconv.Atoi(m[1])
		if err != nil || ver < 0 {
			ver = 0
		}
		return ver, rest
	}
	// Hand-edited non-empty MEMORY.md without header is treated as version 1 so optimistic locking still protects it.
	if strings.TrimSpace(normalized) == "" {
		return 0, ""
	}
	return 1, normalized
}

func normalizeMemoryBody(content string) string {
	s := strings.ReplaceAll(content, "\r\n", "\n")
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	// Strip an accidentally included leading version header to prevent stacked comments.
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		if memoryVersionHeaderRe.MatchString(strings.TrimSpace(s[:idx])) {
			s = s[idx+1:]
		}
	} else if memoryVersionHeaderRe.MatchString(strings.TrimSpace(s)) {
		s = ""
	}
	return s
}

func singleLineClean(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return strings.TrimSpace(s)
}

// PromptExcerpt returns a UTF-8-safe bounded slice of project memory (<= MaxPromptMemoryBytes, 6 KiB),
// favoring the newest "## [" entries or tail content when truncation is required.
func PromptExcerpt(content string) string {
	return boundMemoryContent(normalizeMemoryBody(content), MaxPromptMemoryBytes)
}

// boundMemoryContent guarantees UTF-8 validity and len(result) <= maxBytes.
// When "## [" entries exist, oldest entries are evicted first to preserve the newest memory entries intact.
func boundMemoryContent(content string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if !utf8.ValidString(content) {
		content = strings.ToValidUTF8(content, "")
	}
	if len(content) <= maxBytes {
		return content
	}

	preamble, entries := splitMemorySections(content)
	if len(entries) > 0 {
		// Evict oldest "## [" entries one by one while keeping preamble when it fits.
		for start := 0; start < len(entries); start++ {
			cand := joinMemorySections(preamble, entries[start:])
			if len(cand) <= maxBytes {
				return cand
			}
		}
		// If preamble + newest entry still overflows, drop preamble so newest entry survives intact.
		for start := 0; start < len(entries); start++ {
			cand := joinMemorySections("", entries[start:])
			if len(cand) <= maxBytes {
				return cand
			}
		}
		// Even the single newest entry exceeds maxBytes: preserve its header line and keep UTF-8-safe tail of its body.
		latest := entries[len(entries)-1]
		return boundSingleEntry(latest, maxBytes)
	}

	// Unstructured content without "## [" entries: keep UTF-8-safe tail (newest content).
	const marker = "[... 较早记忆已裁剪 ...]\n"
	if maxBytes > len(marker)+64 {
		tail := KeepUTF8TailBytes(content, maxBytes-len(marker))
		return marker + tail
	}
	return KeepUTF8TailBytes(content, maxBytes)
}

func splitMemorySections(content string) (string, []string) {
	lines := strings.SplitAfter(content, "\n")
	var preambleBuf strings.Builder
	var entries []string
	var curEntry strings.Builder
	inEntries := false

	for _, line := range lines {
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "## [") {
			if inEntries {
				entries = append(entries, strings.TrimRight(curEntry.String(), "\n"))
				curEntry.Reset()
			}
			inEntries = true
			curEntry.WriteString(line)
			continue
		}
		if inEntries {
			curEntry.WriteString(line)
		} else {
			preambleBuf.WriteString(line)
		}
	}
	if inEntries {
		entries = append(entries, strings.TrimRight(curEntry.String(), "\n"))
	}
	return strings.TrimRight(preambleBuf.String(), "\n"), entries
}

func joinMemorySections(preamble string, entries []string) string {
	var parts []string
	if strings.TrimSpace(preamble) != "" {
		parts = append(parts, strings.TrimRight(preamble, "\n"))
	}
	for _, e := range entries {
		if strings.TrimSpace(e) != "" {
			parts = append(parts, strings.TrimRight(e, "\n"))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "\n\n") + "\n"
}

func boundSingleEntry(entry string, maxBytes int) string {
	entry = strings.TrimRight(entry, "\n") + "\n"
	if len(entry) <= maxBytes {
		return entry
	}
	firstLine := entry
	rest := ""
	if idx := strings.IndexByte(entry, '\n'); idx >= 0 {
		firstLine = entry[:idx+1]
		rest = entry[idx+1:]
	}
	const notice = "\n[... 单条记忆超限，已保留最新尾部 ...]\n"
	if len(firstLine)+len(notice)+16 < maxBytes {
		tailBudget := maxBytes - len(firstLine) - len(notice) - 1
		tail := strings.TrimLeft(KeepUTF8TailBytes(strings.TrimRight(rest, "\n"), tailBudget), "\n")
		out := firstLine + notice + tail + "\n"
		if len(out) <= maxBytes {
			return out
		}
	}
	return KeepUTF8TailBytes(entry, maxBytes)
}

// TruncateUTF8Bytes truncates s to at most maxBytes bytes without splitting any multi-byte UTF-8 rune.
func TruncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	if len(s) <= maxBytes {
		return s
	}
	lastValid := 0
	for idx := range s {
		if idx > maxBytes {
			break
		}
		lastValid = idx
	}
	return s[:lastValid]
}

// KeepUTF8TailBytes retains the trailing slice of s of at most maxBytes bytes on a clean UTF-8 rune boundary.
func KeepUTF8TailBytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	if len(s) <= maxBytes {
		return s
	}
	start := len(s) - maxBytes
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}

func atomicWriteFile(dst string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(dst)+".*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file %s: %w", tmpPath, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp file %s: %w", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file %s: %w", tmpPath, err)
	}
	if err := os.Chmod(tmpPath, perm); err != nil {
		return fmt.Errorf("chmod temp file %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return fmt.Errorf("rename %s -> %s: %w", tmpPath, dst, err)
	}
	cleanup = false
	return nil
}
