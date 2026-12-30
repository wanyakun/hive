package ptyhost

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/charmbracelet/x/term"
)

const (
	frameTagStdin  byte = 0x01
	frameTagResize byte = 0x02
	frameTagKill   byte = 0x03
	frameTagFocus  byte = 0x04
	frameTagStdout byte = 0x11
	frameTagExited byte = 0x12
)

var (
	sharedRegistryMu  sync.Mutex
	sharedViewportsMu sync.Mutex
)

// SharedPtyRegistryEntry mirrors desktop/hive-gpui `SharedPtyRegistryEntry` in `~/.hive/pty-registry.json`.
type SharedPtyRegistryEntry struct {
	LogicalKey string `json:"logical_key"`
	PtyID      string `json:"pty_id"`
	SessionID  string `json:"session_id,omitempty"`
	MemberName string `json:"member_name,omitempty"`
	Driver     string `json:"driver,omitempty"`
	Title      string `json:"title,omitempty"`
	WorkDir    string `json:"work_dir,omitempty"`
	ChildPID   uint32 `json:"child_pid,omitempty"`
	UpdatedAt  int64  `json:"updated_at,omitempty"`
}

type sharedRegistryFile struct {
	Version int                      `json:"version"`
	Entries []SharedPtyRegistryEntry `json:"entries"`
}

type hostRequest struct {
	Op         string      `json:"op"`
	LogicalKey string      `json:"logical_key,omitempty"`
	SessionID  string      `json:"session_id,omitempty"`
	MemberName string      `json:"member_name,omitempty"`
	Driver     string      `json:"driver,omitempty"`
	Title      string      `json:"title,omitempty"`
	WorkDir    string      `json:"work_dir,omitempty"`
	Argv       []string    `json:"argv,omitempty"`
	Env        [][2]string `json:"env,omitempty"`
	PtyID      string      `json:"pty_id,omitempty"`
	Cols       uint16      `json:"cols,omitempty"`
	Rows       uint16      `json:"rows,omitempty"`
}

type hostResponse struct {
	OK               bool                     `json:"ok"`
	Error            string                   `json:"error,omitempty"`
	ProtocolVersion  uint32                   `json:"protocol_version,omitempty"`
	PtyID            string                   `json:"pty_id,omitempty"`
	LogicalKey       string                   `json:"logical_key,omitempty"`
	ChildPID         uint32                   `json:"child_pid,omitempty"`
	Alive            bool                     `json:"alive,omitempty"`
	AttachedExisting bool                     `json:"attached_existing,omitempty"`
	ReplayLen        int                      `json:"replay_len,omitempty"`
	Count            int                      `json:"count,omitempty"`
	Entries          []SharedPtyRegistryEntry `json:"entries,omitempty"`
}

// AgentLogicalKey builds the canonical cross-client key for a Hive Session member CLI.
func AgentLogicalKey(sessionID, memberName string) string {
	return "agent:" + strings.TrimSpace(sessionID) + ":" + strings.TrimPrefix(strings.TrimSpace(memberName), "@")
}

// SharedHostSocketPath returns `<hive_home>/pty-host.sock`.
func SharedHostSocketPath(hiveHome string) string {
	return filepath.Join(hiveHome, "pty-host.sock")
}

// SharedRegistryPath returns `<hive_home>/pty-registry.json`.
func SharedRegistryPath(hiveHome string) string {
	return filepath.Join(hiveHome, "pty-registry.json")
}

func isProcessAlive(pid uint32) bool {
	if pid == 0 {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	err := syscall.Kill(int(pid), 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func writeRegistryAtomicLocked(hiveHome string, entries []SharedPtyRegistryEntry) {
	if strings.TrimSpace(hiveHome) == "" {
		return
	}
	_ = os.MkdirAll(hiveHome, 0o755)
	payload, err := json.MarshalIndent(sharedRegistryFile{
		Version: 1,
		Entries: entries,
	}, "", "  ")
	if err != nil {
		return
	}
	tmp := filepath.Join(hiveHome, fmt.Sprintf(".pty-registry.%d.%d.tmp", os.Getpid(), time.Now().UnixNano()))
	if err := os.WriteFile(tmp, payload, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, SharedRegistryPath(hiveHome))
}

func readRegistryRawLocked(hiveHome string) []SharedPtyRegistryEntry {
	raw, err := os.ReadFile(SharedRegistryPath(hiveHome))
	if err != nil || len(raw) == 0 {
		return nil
	}
	var wrapped sharedRegistryFile
	if err := json.Unmarshal(raw, &wrapped); err == nil && wrapped.Entries != nil {
		return wrapped.Entries
	}
	var list []SharedPtyRegistryEntry
	if err := json.Unmarshal(raw, &list); err == nil {
		return list
	}
	return nil
}

// LoadLiveSharedRegistry reads `~/.hive/pty-registry.json` and prunes dead child PIDs.
func LoadLiveSharedRegistry(hiveHome string) []SharedPtyRegistryEntry {
	sharedRegistryMu.Lock()
	defer sharedRegistryMu.Unlock()
	raw := readRegistryRawLocked(hiveHome)
	if len(raw) == 0 {
		return nil
	}
	live := make([]SharedPtyRegistryEntry, 0, len(raw))
	for _, e := range raw {
		if strings.TrimSpace(e.PtyID) == "" {
			continue
		}
		if e.ChildPID > 0 && !isProcessAlive(e.ChildPID) {
			continue
		}
		live = append(live, e)
	}
	if len(live) != len(raw) {
		writeRegistryAtomicLocked(hiveHome, live)
	}
	return live
}

// UpsertSharedRegistryEntry atomically inserts or replaces a shared PTY entry.
func UpsertSharedRegistryEntry(hiveHome string, entry SharedPtyRegistryEntry) {
	if strings.TrimSpace(entry.PtyID) == "" || strings.TrimSpace(entry.LogicalKey) == "" {
		return
	}
	if entry.UpdatedAt <= 0 {
		entry.UpdatedAt = time.Now().Unix()
	}
	sharedRegistryMu.Lock()
	defer sharedRegistryMu.Unlock()
	raw := readRegistryRawLocked(hiveHome)
	next := make([]SharedPtyRegistryEntry, 0, len(raw)+1)
	for _, e := range raw {
		if strings.TrimSpace(e.PtyID) == "" {
			continue
		}
		if e.ChildPID > 0 && !isProcessAlive(e.ChildPID) {
			continue
		}
		if e.PtyID == entry.PtyID || e.LogicalKey == entry.LogicalKey {
			continue
		}
		next = append(next, e)
	}
	next = append(next, entry)
	writeRegistryAtomicLocked(hiveHome, next)
}

// RemoveSharedRegistryByPtyID removes a closed PTY entry from `~/.hive/pty-registry.json`.
func RemoveSharedRegistryByPtyID(hiveHome, ptyID string) {
	if strings.TrimSpace(ptyID) == "" {
		return
	}
	sharedRegistryMu.Lock()
	defer sharedRegistryMu.Unlock()
	raw := readRegistryRawLocked(hiveHome)
	next := make([]SharedPtyRegistryEntry, 0, len(raw))
	changed := false
	for _, e := range raw {
		if e.PtyID == ptyID {
			changed = true
			continue
		}
		next = append(next, e)
	}
	if changed {
		writeRegistryAtomicLocked(hiveHome, next)
	}
	removeViewportByPtyID(hiveHome, ptyID)
}

// SharedPtyClientViewport mirrors Rust `pty_host::SharedPtyClientViewport` in `~/.hive/pty-viewports.json`.
type SharedPtyClientViewport struct {
	ClientID    string `json:"client_id"`
	PID         uint32 `json:"pid"`
	Cols        uint16 `json:"cols"`
	Rows        uint16 `json:"rows"`
	Focused     bool   `json:"focused"`
	Inactive    bool   `json:"inactive,omitempty"`
	UpdatedAtMs int64  `json:"updated_at_ms"`
}

// SharedPtyViewportRecord tracks all live attached clients and the effective PTY dimensions.
type SharedPtyViewportRecord struct {
	PtyCols uint16                    `json:"pty_cols"`
	PtyRows uint16                    `json:"pty_rows"`
	Clients []SharedPtyClientViewport `json:"clients"`
}

type sharedViewportFile struct {
	Version uint32                             `json:"version"`
	Ptys    map[string]SharedPtyViewportRecord `json:"ptys"`
}

// SharedViewportsPath returns `~/.hive/pty-viewports.json`.
func SharedViewportsPath(hiveHome string) string {
	return filepath.Join(hiveHome, "pty-viewports.json")
}

func readViewportsRawLocked(hiveHome string) sharedViewportFile {
	raw, err := os.ReadFile(SharedViewportsPath(hiveHome))
	if err != nil || len(raw) == 0 {
		return sharedViewportFile{Version: 1, Ptys: make(map[string]SharedPtyViewportRecord)}
	}
	var vf sharedViewportFile
	if err := json.Unmarshal(raw, &vf); err != nil {
		return sharedViewportFile{Version: 1, Ptys: make(map[string]SharedPtyViewportRecord)}
	}
	if vf.Version == 0 {
		vf.Version = 1
	}
	if vf.Ptys == nil {
		vf.Ptys = make(map[string]SharedPtyViewportRecord)
	}
	return vf
}

func writeViewportsAtomicLocked(hiveHome string, vf sharedViewportFile) {
	if err := os.MkdirAll(hiveHome, 0o755); err != nil {
		return
	}
	if vf.Version == 0 {
		vf.Version = 1
	}
	if vf.Ptys == nil {
		vf.Ptys = make(map[string]SharedPtyViewportRecord)
	}
	payload, err := json.MarshalIndent(vf, "", "  ")
	if err != nil {
		return
	}
	tmp := filepath.Join(hiveHome, fmt.Sprintf(".pty-viewports.%d.%d.tmp", os.Getpid(), time.Now().UnixNano()))
	if err := os.WriteFile(tmp, payload, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, SharedViewportsPath(hiveHome))
}

// computeEffectiveViewportClients matches Rust `compute_effective_viewport_size`:
// - Active visible `terminal:*` clients dictate BOTH `effCols` and `effRows` so resizing Desktop
//   windows sends zero SIGWINCH and never causes Terminal flicker or blank margins, while Desktop
//   reflows display rows at constant native font size.
// - When no active `terminal:*` client is attached/visible, active Desktop clients dictate both.
func computeEffectiveViewportClients(clients []SharedPtyClientViewport) (uint16, uint16, bool) {
	valid := make([]SharedPtyClientViewport, 0, len(clients))
	active := make([]SharedPtyClientViewport, 0, len(clients))
	for _, c := range clients {
		if c.Cols < 20 || c.Rows < 6 {
			continue
		}
		valid = append(valid, c)
		if !c.Inactive {
			active = append(active, c)
		}
	}
	if len(valid) == 0 {
		return 0, 0, false
	}
	pool := active
	if len(pool) == 0 {
		pool = valid
	}
	var termMinC, termMinR, allMinC, allMinR uint16
	hasTerm := false
	hasAll := false
	for _, c := range pool {
		if !hasAll {
			allMinC, allMinR = c.Cols, c.Rows
			hasAll = true
		} else {
			if c.Cols < allMinC {
				allMinC = c.Cols
			}
			if c.Rows < allMinR {
				allMinR = c.Rows
			}
		}
		if strings.HasPrefix(c.ClientID, "terminal:") {
			if !hasTerm {
				termMinC, termMinR = c.Cols, c.Rows
				hasTerm = true
			} else {
				if c.Cols < termMinC {
					termMinC = c.Cols
				}
				if c.Rows < termMinR {
					termMinR = c.Rows
				}
			}
		}
	}
	if !hasAll {
		return 0, 0, false
	}
	if hasTerm {
		return termMinC, termMinR, true
	}
	return allMinC, allMinR, true
}

func pruneDeadViewportClientsLocked(vf *sharedViewportFile) bool {
	changed := false
	for ptyID, rec := range vf.Ptys {
		live := make([]SharedPtyClientViewport, 0, len(rec.Clients))
		for _, c := range rec.Clients {
			if strings.TrimSpace(c.ClientID) == "" || c.Cols < 20 || c.Rows < 6 {
				changed = true
				continue
			}
			if c.PID > 0 && !isProcessAlive(c.PID) {
				changed = true
				continue
			}
			live = append(live, c)
		}
		if len(live) != len(rec.Clients) {
			rec.Clients = live
			if mc, mr, ok := computeEffectiveViewportClients(live); ok {
				rec.PtyCols = mc
				rec.PtyRows = mr
			}
			vf.Ptys[ptyID] = rec
		}
	}
	return changed
}

// SyncSharedViewportClient records this terminal client's physical viewport and visibility into
// `~/.hive/pty-viewports.json` and returns the authoritative `(effCols, effRows)` across all
// active live clients (with active terminals authoritative for column width).
func SyncSharedViewportClient(
	hiveHome, ptyID, clientID string,
	pid uint32,
	physCols, physRows int,
	claimFocus *bool,
	inactive bool,
) (effCols, effRows int) {
	c16 := clampU16(physCols, 20, 400)
	r16 := clampU16(physRows, 6, 200)
	cleanPty := strings.TrimSpace(ptyID)
	cleanClient := strings.TrimSpace(clientID)
	if cleanPty == "" || cleanClient == "" {
		return int(c16), int(r16)
	}

	sharedViewportsMu.Lock()
	defer sharedViewportsMu.Unlock()

	vf := readViewportsRawLocked(hiveHome)
	changed := pruneDeadViewportClientsLocked(&vf)
	rec := vf.Ptys[cleanPty]

	if claimFocus != nil && *claimFocus && !inactive {
		for i := range rec.Clients {
			if rec.Clients[i].ClientID != cleanClient && rec.Clients[i].Focused {
				rec.Clients[i].Focused = false
				changed = true
			}
		}
	}

	foundIdx := -1
	for i := range rec.Clients {
		if rec.Clients[i].ClientID == cleanClient {
			foundIdx = i
			break
		}
	}
	nowMs := time.Now().UnixMilli()
	if foundIdx >= 0 {
		cur := rec.Clients[foundIdx]
		nextFocused := cur.Focused
		if inactive {
			nextFocused = false
		} else if claimFocus != nil {
			nextFocused = *claimFocus
		}
		if cur.PID != pid || cur.Cols != c16 || cur.Rows != r16 || cur.Focused != nextFocused || cur.Inactive != inactive {
			rec.Clients[foundIdx] = SharedPtyClientViewport{
				ClientID:    cleanClient,
				PID:         pid,
				Cols:        c16,
				Rows:        r16,
				Focused:     nextFocused,
				Inactive:    inactive,
				UpdatedAtMs: nowMs,
			}
			changed = true
		}
	} else {
		initFocused := false
		if !inactive && claimFocus != nil {
			initFocused = *claimFocus
		}
		rec.Clients = append(rec.Clients, SharedPtyClientViewport{
			ClientID:    cleanClient,
			PID:         pid,
			Cols:        c16,
			Rows:        r16,
			Focused:     initFocused,
			Inactive:    inactive,
			UpdatedAtMs: nowMs,
		})
		changed = true
	}

	effC, effR, ok := computeEffectiveViewportClients(rec.Clients)
	if !ok {
		effC, effR = c16, r16
	}
	if rec.PtyCols != effC || rec.PtyRows != effR {
		rec.PtyCols = effC
		rec.PtyRows = effR
		changed = true
	}
	vf.Ptys[cleanPty] = rec
	if changed {
		writeViewportsAtomicLocked(hiveHome, vf)
	}
	return int(effC), int(effR)
}

// UnregisterSharedViewportClient removes a detaching terminal client from `~/.hive/pty-viewports.json`
// and recomputes `pty_cols / pty_rows` for any remaining live clients.
func UnregisterSharedViewportClient(hiveHome, ptyID, clientID string) {
	cleanPty := strings.TrimSpace(ptyID)
	cleanClient := strings.TrimSpace(clientID)
	if cleanPty == "" || cleanClient == "" {
		return
	}
	sharedViewportsMu.Lock()
	defer sharedViewportsMu.Unlock()

	vf := readViewportsRawLocked(hiveHome)
	changed := pruneDeadViewportClientsLocked(&vf)
	if rec, ok := vf.Ptys[cleanPty]; ok {
		kept := make([]SharedPtyClientViewport, 0, len(rec.Clients))
		for _, c := range rec.Clients {
			if c.ClientID == cleanClient {
				changed = true
				continue
			}
			kept = append(kept, c)
		}
		rec.Clients = kept
		if mc, mr, hasLive := computeEffectiveViewportClients(kept); hasLive {
			if rec.PtyCols != mc || rec.PtyRows != mr {
				rec.PtyCols = mc
				rec.PtyRows = mr
				changed = true
			}
		}
		vf.Ptys[cleanPty] = rec
	}
	if changed {
		writeViewportsAtomicLocked(hiveHome, vf)
	}
}

func isTmuxPaneActivelyVisible(tmuxPane string) bool {
	pane := strings.TrimSpace(tmuxPane)
	if pane == "" {
		return true
	}
	cmd := exec.Command("tmux", "-L", "hive", "display-message", "-p", "-t", pane, "#{window_name}\t#{session_attached}")
	cleanEnv := make([]string, 0, len(os.Environ()))
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "TMUX=") || strings.HasPrefix(kv, "TMUX_PANE=") {
			continue
		}
		cleanEnv = append(cleanEnv, kv)
	}
	cmd.Env = cleanEnv
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	parts := strings.Split(strings.TrimSpace(string(out)), "\t")
	if len(parts) < 2 {
		return false
	}
	winName := strings.TrimSpace(parts[0])
	attached, _ := strconv.Atoi(strings.TrimSpace(parts[1]))
	return attached > 0 && winName == "main"
}

func removeViewportByPtyID(hiveHome, ptyID string) {
	cleanPty := strings.TrimSpace(ptyID)
	if cleanPty == "" {
		return
	}
	sharedViewportsMu.Lock()
	defer sharedViewportsMu.Unlock()

	vf := readViewportsRawLocked(hiveHome)
	if _, ok := vf.Ptys[cleanPty]; ok {
		delete(vf.Ptys, cleanPty)
		writeViewportsAtomicLocked(hiveHome, vf)
	}
}

func writeHostFrame(w io.Writer, tag byte, payload []byte) error {
	var hdr [5]byte
	hdr[0] = tag
	binary.LittleEndian.PutUint32(hdr[1:5], uint32(len(payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(payload) > 0 {
		if _, err := w.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

func readHostFrame(r io.Reader) (byte, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	tag := hdr[0]
	n := binary.LittleEndian.Uint32(hdr[1:5])
	if n > 16*1024*1024 {
		return 0, nil, fmt.Errorf("pty-host frame too large: %d", n)
	}
	var payload []byte
	if n > 0 {
		payload = make([]byte, n)
		if _, err := io.ReadFull(r, payload); err != nil {
			return 0, nil, err
		}
	}
	return tag, payload, nil
}

func sendResizeFrame(w io.Writer, cols, rows int) error {
	var payload [4]byte
	binary.LittleEndian.PutUint16(payload[0:2], clampU16(cols, 20, 400))
	binary.LittleEndian.PutUint16(payload[2:4], clampU16(rows, 6, 200))
	return writeHostFrame(w, frameTagResize, payload[:])
}

func sendFocusFrame(w io.Writer, cols, rows int) error {
	var payload [4]byte
	binary.LittleEndian.PutUint16(payload[0:2], clampU16(cols, 20, 400))
	binary.LittleEndian.PutUint16(payload[2:4], clampU16(rows, 6, 200))
	return writeHostFrame(w, frameTagFocus, payload[:])
}

func clampU16(v, lo, hi int) uint16 {
	if v < lo {
		v = lo
	}
	if v > hi {
		v = hi
	}
	return uint16(v)
}

// PingSharedHost probes `<hive_home>/pty-host.sock` and returns hosted PTY count.
func PingSharedHost(hiveHome string) (int, error) {
	sock := SharedHostSocketPath(hiveHome)
	conn, err := net.DialTimeout("unix", sock, 400*time.Millisecond)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(500 * time.Millisecond))

	raw, _ := json.Marshal(hostRequest{Op: "ping"})
	if _, err := conn.Write(append(raw, '\n')); err != nil {
		return 0, err
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return 0, err
	}
	var resp hostResponse
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &resp); err != nil {
		return 0, err
	}
	if !resp.OK {
		return 0, errors.New(resp.Error)
	}
	return resp.Count, nil
}

// findSharedHostBinary locates a local binary supporting `--pty-host --hive-home <dir>`.
func findSharedHostBinary(hiveHome string) string {
	candidates := []string{
		filepath.Join(hiveHome, "bin", "hive-pty-host"),
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, filepath.Join(home, "Applications", "Hive.app", "Contents", "MacOS", "HiveDesktop"))
	}
	candidates = append(candidates, "/Applications/Hive.app/Contents/MacOS/HiveDesktop")
	for _, p := range candidates {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}

// EnsureSharedHostRunning checks if `hive-pty-host` is reachable, launching it cleanly in the
// background if an installed binary exists on disk. Never kills an already-running host.
func EnsureSharedHostRunning(hiveHome string) (string, error) {
	if runtime.GOOS == "windows" {
		return "", errors.New("shared pty-host unsupported on windows")
	}
	if _, err := PingSharedHost(hiveHome); err == nil {
		return SharedHostSocketPath(hiveHome), nil
	}
	bin := findSharedHostBinary(hiveHome)
	if bin == "" {
		return "", errors.New("hive-pty-host binary not installed")
	}
	_ = os.MkdirAll(hiveHome, 0o755)
	cmd := exec.Command(bin, "--pty-host", "--hive-home", hiveHome)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	_ = cmd.Process.Release()
	for i := 0; i < 40; i++ {
		if _, err := PingSharedHost(hiveHome); err == nil {
			return SharedHostSocketPath(hiveHome), nil
		}
		time.Sleep(35 * time.Millisecond)
	}
	return "", errors.New("timed out waiting for hive-pty-host")
}

// ListSharedPTYSessions returns all live shared PTY entries by merging v2 `list` and `~/.hive/pty-registry.json`.
func ListSharedPTYSessions(hiveHome string) []SharedPtyRegistryEntry {
	byID := make(map[string]SharedPtyRegistryEntry)
	for _, e := range LoadLiveSharedRegistry(hiveHome) {
		byID[e.PtyID] = e
	}

	sock := SharedHostSocketPath(hiveHome)
	if conn, err := net.DialTimeout("unix", sock, 250*time.Millisecond); err == nil {
		_ = conn.SetDeadline(time.Now().Add(400 * time.Millisecond))
		raw, _ := json.Marshal(hostRequest{Op: "list"})
		if _, werr := conn.Write(append(raw, '\n')); werr == nil {
			if line, rerr := bufio.NewReader(conn).ReadString('\n'); rerr == nil {
				var resp hostResponse
				if json.Unmarshal([]byte(strings.TrimSpace(line)), &resp) == nil && resp.OK {
					for _, e := range resp.Entries {
						if strings.TrimSpace(e.PtyID) != "" && (e.ChildPID == 0 || isProcessAlive(e.ChildPID)) {
							byID[e.PtyID] = e
						}
					}
				}
			}
		}
		_ = conn.Close()
	}

	out := make([]SharedPtyRegistryEntry, 0, len(byID))
	for _, e := range byID {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt != out[j].UpdatedAt {
			return out[i].UpdatedAt > out[j].UpdatedAt
		}
		return out[i].PtyID < out[j].PtyID
	})
	return out
}

// KillSharedPTY explicitly terminates a hosted PTY process by `pty_id` and removes its registry entry.
func KillSharedPTY(hiveHome, ptyID string) {
	RemoveSharedRegistryByPtyID(hiveHome, ptyID)
	sock := SharedHostSocketPath(hiveHome)
	conn, err := net.DialTimeout("unix", sock, 400*time.Millisecond)
	if err != nil {
		return
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(600 * time.Millisecond))
	raw, _ := json.Marshal(hostRequest{Op: "kill", PtyID: ptyID})
	_, _ = conn.Write(append(raw, '\n'))
	_, _ = bufio.NewReader(conn).ReadString('\n')
}

// SharedConnection represents an active streaming connection to a shared `hive-pty-host` PTY.
type SharedConnection struct {
	PtyID            string
	LogicalKey       string
	ChildPID         uint32
	Alive            bool
	AttachedExisting bool
	Replay           []byte

	conn    net.Conn
	reader  *bufio.Reader
	writeMu sync.Mutex
}

func handshakeSharedHost(sock string, req hostRequest) (*SharedConnection, error) {
	conn, err := net.DialTimeout("unix", sock, 2*time.Second)
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(4 * time.Second))

	raw, err := json.Marshal(req)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if _, err := conn.Write(append(raw, '\n')); err != nil {
		_ = conn.Close()
		return nil, err
	}

	br := bufio.NewReaderSize(conn, 64*1024)
	line, err := br.ReadString('\n')
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	var resp hostResponse
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &resp); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("invalid pty-host response: %w", err)
	}
	if !resp.OK {
		_ = conn.Close()
		return nil, fmt.Errorf("pty-host rejected: %s", resp.Error)
	}

	var replay []byte
	if resp.ReplayLen > 0 {
		replay = make([]byte, resp.ReplayLen)
		if _, err := io.ReadFull(br, replay); err != nil {
			_ = conn.Close()
			return nil, err
		}
	}
	_ = conn.SetDeadline(time.Time{})

	return &SharedConnection{
		PtyID:            resp.PtyID,
		LogicalKey:       resp.LogicalKey,
		ChildPID:         resp.ChildPID,
		Alive:            resp.Alive,
		AttachedExisting: resp.AttachedExisting,
		Replay:           replay,
		conn:             conn,
		reader:           br,
	}, nil
}

func envMapToPairs(m map[string]string) [][2]string {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		if strings.TrimSpace(k) != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	out := make([][2]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, [2]string{k, m[k]})
	}
	return out
}

// SpawnOrAttachOptions configures connecting to (or spawning) a shared PTY in `hive-pty-host`.
type SpawnOrAttachOptions struct {
	HiveHome   string
	LogicalKey string
	SessionID  string
	MemberName string
	Driver     string
	Title      string
	WorkDir    string
	Argv       []string
	ExtraEnv   map[string]string
	Cols       int
	Rows       int
}

// SpawnOrAttachShared connects to an existing shared PTY by `LogicalKey` or spawns a new one.
// Automatically falls back to v1 `attach` / `spawn` + `~/.hive/pty-registry.json` when talking to
// an already-running v1 `hive-pty-host` daemon.
func SpawnOrAttachShared(opts SpawnOrAttachOptions) (*SharedConnection, error) {
	sock, err := EnsureSharedHostRunning(opts.HiveHome)
	if err != nil {
		return nil, err
	}
	cols := clampU16(opts.Cols, 20, 400)
	rows := clampU16(opts.Rows, 6, 200)
	envPairs := envMapToPairs(opts.ExtraEnv)

	v2Req := hostRequest{
		Op:         "spawn_or_attach",
		LogicalKey: strings.TrimSpace(opts.LogicalKey),
		SessionID:  strings.TrimSpace(opts.SessionID),
		MemberName: strings.TrimSpace(opts.MemberName),
		Driver:     strings.TrimSpace(opts.Driver),
		Title:      opts.Title,
		WorkDir:    opts.WorkDir,
		Argv:       opts.Argv,
		Env:        envPairs,
		Cols:       cols,
		Rows:       rows,
	}
	sc, err := handshakeSharedHost(sock, v2Req)
	if err == nil {
		if sc.LogicalKey == "" {
			sc.LogicalKey = opts.LogicalKey
		}
		UpsertSharedRegistryEntry(opts.HiveHome, SharedPtyRegistryEntry{
			LogicalKey: opts.LogicalKey,
			PtyID:      sc.PtyID,
			SessionID:  opts.SessionID,
			MemberName: opts.MemberName,
			Driver:     opts.Driver,
			Title:      opts.Title,
			WorkDir:    opts.WorkDir,
			ChildPID:   sc.ChildPID,
			UpdatedAt:  time.Now().Unix(),
		})
		return sc, nil
	}

	msg := err.Error()
	if !strings.Contains(msg, "unknown variant") && !strings.Contains(msg, "invalid request") {
		return nil, err
	}

	// V1 host compatibility path: look up live registry entry and reuse via native v1 `attach`.
	if strings.TrimSpace(opts.LogicalKey) != "" {
		for _, existing := range LoadLiveSharedRegistry(opts.HiveHome) {
			if existing.LogicalKey == opts.LogicalKey {
				att, aerr := AttachSharedByID(opts.HiveHome, existing.PtyID, opts.Cols, opts.Rows)
				if aerr == nil && att.Alive {
					att.LogicalKey = opts.LogicalKey
					att.AttachedExisting = true
					existing.ChildPID = att.ChildPID
					existing.UpdatedAt = time.Now().Unix()
					UpsertSharedRegistryEntry(opts.HiveHome, existing)
					return att, nil
				}
				if att != nil {
					_ = att.Close()
				}
				RemoveSharedRegistryByPtyID(opts.HiveHome, existing.PtyID)
			}
		}
	}

	v1Spawn := hostRequest{
		Op:      "spawn",
		Title:   opts.Title,
		WorkDir: opts.WorkDir,
		Argv:    opts.Argv,
		Env:     envPairs,
		Cols:    cols,
		Rows:    rows,
	}
	sc, err = handshakeSharedHost(sock, v1Spawn)
	if err != nil {
		return nil, err
	}
	sc.LogicalKey = opts.LogicalKey
	sc.AttachedExisting = false
	UpsertSharedRegistryEntry(opts.HiveHome, SharedPtyRegistryEntry{
		LogicalKey: opts.LogicalKey,
		PtyID:      sc.PtyID,
		SessionID:  opts.SessionID,
		MemberName: opts.MemberName,
		Driver:     opts.Driver,
		Title:      opts.Title,
		WorkDir:    opts.WorkDir,
		ChildPID:   sc.ChildPID,
		UpdatedAt:  time.Now().Unix(),
	})
	return sc, nil
}

// AttachSharedByID attaches directly to an existing hosted PTY by its `pty_id`.
func AttachSharedByID(hiveHome, ptyID string, cols, rows int) (*SharedConnection, error) {
	sock := SharedHostSocketPath(hiveHome)
	if _, err := os.Stat(sock); err != nil {
		return nil, err
	}
	sc, err := handshakeSharedHost(sock, hostRequest{
		Op:    "attach",
		PtyID: strings.TrimSpace(ptyID),
		Cols:  clampU16(cols, 20, 400),
		Rows:  clampU16(rows, 6, 200),
	})
	if err != nil {
		return nil, err
	}
	sc.AttachedExisting = true
	return sc, nil
}

func (c *SharedConnection) WriteStdin(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return writeHostFrame(c.conn, frameTagStdin, data)
}

func (c *SharedConnection) Resize(cols, rows int) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return sendResizeFrame(c.conn, cols, rows)
}

func (c *SharedConnection) ClaimFocus(cols, rows int) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := sendFocusFrame(c.conn, cols, rows); err != nil {
		return err
	}
	return sendResizeFrame(c.conn, cols, rows)
}

func (c *SharedConnection) ReadFrame() (byte, []byte, error) {
	return readHostFrame(c.reader)
}

// Close detaches this client from the shared PTY without killing the hosted process.
func (c *SharedConnection) Close() error {
	return c.conn.Close()
}

// SharedSession wraps an active interactive SharedConnection with typing-guard wake injection.
type SharedSession struct {
	conn          *SharedConnection
	doneCh        chan struct{}
	alive         atomic.Bool
	lastUserInput atomic.Int64
	injectMu      sync.Mutex
}

func (s *SharedSession) PtyID() string {
	return s.conn.PtyID
}

func (s *SharedSession) PID() int {
	return int(s.conn.ChildPID)
}

func (s *SharedSession) AttachedExisting() bool {
	return s.conn.AttachedExisting
}

func (s *SharedSession) LastUserInputAt() time.Time {
	ns := s.lastUserInput.Load()
	if ns <= 0 {
		return time.Time{}
	}
	return time.Unix(0, ns)
}

func (s *SharedSession) InjectWakePrompt(ctx context.Context, prompt string, typingGuard time.Duration) error {
	clean := strings.TrimSpace(strings.NewReplacer("\r", " ", "\n", " ").Replace(prompt))
	if clean == "" {
		return nil
	}
	if typingGuard > 0 {
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			if !s.alive.Load() {
				return errors.New("shared pty session exited")
			}
			last := s.LastUserInputAt()
			if last.IsZero() || time.Since(last) >= typingGuard {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-s.doneCh:
				return errors.New("shared pty exited during typing guard")
			case <-ticker.C:
			}
		}
	}

	s.injectMu.Lock()
	defer s.injectMu.Unlock()
	if !s.alive.Load() {
		return errors.New("shared pty session exited")
	}
	if err := s.conn.WriteStdin([]byte(clean)); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.doneCh:
		return errors.New("shared pty exited before submit")
	case <-time.After(120 * time.Millisecond):
	}
	return s.conn.WriteStdin([]byte("\r"))
}

// RunSharedInteractive attaches the current interactive TTY transparently to a shared `hive-pty-host`
// PTY session (either by spawning/attaching via `LogicalKey`, or attaching directly via `AttachPtyID`).
// Disconnecting/closing the terminal pane detaches cleanly without killing the shared process so
// Hive Desktop or another terminal keeps running uninterrupted.
func RunSharedInteractive(
	ctx context.Context,
	opts SpawnOrAttachOptions,
	attachPtyID string,
	onReady func(*SharedSession),
) error {
	inFd := os.Stdin.Fd()
	outFd := os.Stdout.Fd()

	physCols, physRows := opts.Cols, opts.Rows
	if w, h, err := term.GetSize(outFd); err == nil && w > 0 && h > 0 {
		physCols, physRows = w, h
	}
	if physCols <= 0 {
		physCols = 110
	}
	if physRows <= 0 {
		physRows = 32
	}

	clientID := fmt.Sprintf("terminal:%d:%d", os.Getpid(), time.Now().UnixNano())
	selfPID := uint32(os.Getpid())

	preKnownPtyID := strings.TrimSpace(attachPtyID)
	if preKnownPtyID == "" && strings.TrimSpace(opts.LogicalKey) != "" {
		for _, e := range LoadLiveSharedRegistry(opts.HiveHome) {
			if e.LogicalKey == opts.LogicalKey && strings.TrimSpace(e.PtyID) != "" {
				preKnownPtyID = strings.TrimSpace(e.PtyID)
				break
			}
		}
	}

	effCols, effRows := physCols, physRows
	if preKnownPtyID != "" {
		effCols, effRows = SyncSharedViewportClient(
			opts.HiveHome, preKnownPtyID, clientID, selfPID, physCols, physRows, nil, false,
		)
	}
	opts.Cols = effCols
	opts.Rows = effRows

	var (
		sc  *SharedConnection
		err error
	)
	if strings.TrimSpace(attachPtyID) != "" {
		sc, err = AttachSharedByID(opts.HiveHome, attachPtyID, effCols, effRows)
	} else {
		sc, err = SpawnOrAttachShared(opts)
	}
	if err != nil {
		if preKnownPtyID != "" {
			UnregisterSharedViewportClient(opts.HiveHome, preKnownPtyID, clientID)
		}
		return err
	}
	var decawmDisabled atomic.Bool
	defer func() {
		if decawmDisabled.Swap(false) {
			_, _ = os.Stdout.Write([]byte("\x1b[?7h"))
		}
		UnregisterSharedViewportClient(opts.HiveHome, sc.PtyID, clientID)
		_ = sc.Close()
	}()

	if preKnownPtyID != "" && preKnownPtyID != sc.PtyID {
		UnregisterSharedViewportClient(opts.HiveHome, preKnownPtyID, clientID)
	}
	if syncedC, syncedR := SyncSharedViewportClient(
		opts.HiveHome, sc.PtyID, clientID, selfPID, physCols, physRows, nil, false,
	); syncedC != effCols || syncedR != effRows {
		effCols, effRows = syncedC, syncedR
		_ = sc.Resize(effCols, effRows)
	}

	var curEffCols, curEffRows atomic.Int32
	curEffCols.Store(int32(effCols))
	curEffRows.Store(int32(effRows))
	tmuxPaneEnv := strings.TrimSpace(os.Getenv("TMUX_PANE"))

	applyEffectiveResize := func(claimFocus *bool, inactive bool) (int, int) {
		w, h := physCols, physRows
		if tw, th, serr := term.GetSize(outFd); serr == nil && tw > 0 && th > 0 {
			w, h = tw, th
		}
		ec, er := SyncSharedViewportClient(opts.HiveHome, sc.PtyID, clientID, selfPID, w, h, claimFocus, inactive)
		// If this terminal pane is hidden/detached (`inactive`) and Desktop is wider than our
		// hidden pane (`ec > w`), suppress DECAWM auto-wrap so hidden tmux panes never accumulate
		// soft-wrapped duplicate spinner lines; restore DECAWM immediately once active again.
		wantNoWrap := inactive && ec > w
		if wantNoWrap && !decawmDisabled.Swap(true) {
			_, _ = os.Stdout.Write([]byte("\x1b[?7l"))
		} else if !wantNoWrap && decawmDisabled.Swap(false) {
			_, _ = os.Stdout.Write([]byte("\x1b[?7h"))
		}
		prevC := int(curEffCols.Load())
		prevR := int(curEffRows.Load())
		if ec != prevC || er != prevR {
			curEffCols.Store(int32(ec))
			curEffRows.Store(int32(er))
			_ = sc.Resize(ec, er)
		}
		return ec, er
	}

	if tmuxPane := strings.TrimSpace(os.Getenv("TMUX_PANE")); tmuxPane != "" && strings.TrimSpace(sc.PtyID) != "" {
		paneID := tmuxPane
		ptyID := strings.TrimSpace(sc.PtyID)
		go func() {
			cmd := exec.Command("tmux", "-L", "hive", "set-option", "-p", "-t", paneID, "@hive_pty_id", ptyID)
			cleanEnv := make([]string, 0, len(os.Environ()))
			for _, kv := range os.Environ() {
				if strings.HasPrefix(kv, "TMUX=") || strings.HasPrefix(kv, "TMUX_PANE=") {
					continue
				}
				cleanEnv = append(cleanEnv, kv)
			}
			cmd.Env = cleanEnv
			_ = cmd.Run()
		}()
	}

	oldState, rawErr := term.MakeRaw(inFd)
	if rawErr == nil {
		defer func() { _ = term.Restore(inFd, oldState) }()
	}

	if len(sc.Replay) > 0 {
		_, _ = os.Stdout.Write(sc.Replay)
	}

	sess := &SharedSession{
		conn:   sc,
		doneCh: make(chan struct{}),
	}
	sess.alive.Store(sc.Alive)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Pump remote STDOUT frames directly to local stdout.
	var exitErr error
	go func() {
		defer close(sess.doneCh)
		defer sess.alive.Store(false)
		for {
			tag, payload, rerr := sc.ReadFrame()
			if rerr != nil {
				if rerr != io.EOF && runCtx.Err() == nil {
					exitErr = rerr
				}
				return
			}
			switch tag {
			case frameTagStdout:
				if len(payload) > 0 {
					_, _ = os.Stdout.Write(payload)
				}
			case frameTagExited:
				return
			}
		}
	}()

	// Pump local human stdin to shared PTY while claiming focus using the smallest common
	// `(effCols, effRows)` envelope across all attached clients (never overriding a narrower peer).
	var lastFocusClaim atomic.Int64
	go func() {
		buf := make([]byte, 4096)
		for {
			n, rerr := os.Stdin.Read(buf)
			if n > 0 {
				nowNs := time.Now().UnixNano()
				sess.lastUserInput.Store(nowNs)
				prevClaim := lastFocusClaim.Load()
				if prevClaim == 0 || nowNs-prevClaim > int64(1500*time.Millisecond) {
					lastFocusClaim.Store(nowNs)
					claimTrue := true
					ec, er := applyEffectiveResize(&claimTrue, false)
					_ = sc.ClaimFocus(ec, er)
				}
				if werr := sc.WriteStdin(buf[:n]); werr != nil {
					return
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	// Forward local SIGWINCH resize events through the shared viewport coordinator.
	var curInactive atomic.Bool
	go watchTerminalResize(runCtx, func() {
		inactive := false
		if tmuxPaneEnv != "" {
			inactive = !isTmuxPaneActivelyVisible(tmuxPaneEnv)
		}
		curInactive.Store(inactive)
		_, _ = applyEffectiveResize(nil, inactive)
	})

	// Watch `~/.hive/pty-viewports.json` mtime (250ms) and tmux pane visibility (1.25s) so
	// switching away or detaching Terminal releases Desktop back to its native font/width,
	// while returning to Terminal immediately reclaims 100% full Terminal width.
	go func() {
		vpPath := SharedViewportsPath(opts.HiveHome)
		var lastMod time.Time
		if fi, serr := os.Stat(vpPath); serr == nil {
			lastMod = fi.ModTime()
		}
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		ticks := 0
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				ticks++
				needSync := false
				if tmuxPaneEnv != "" && ticks%5 == 0 {
					inactive := !isTmuxPaneActivelyVisible(tmuxPaneEnv)
					if inactive != curInactive.Swap(inactive) {
						needSync = true
					}
				}
				if fi, serr := os.Stat(vpPath); serr == nil {
					mt := fi.ModTime()
					if !mt.Equal(lastMod) {
						lastMod = mt
						needSync = true
					}
				}
				if needSync {
					_, _ = applyEffectiveResize(nil, curInactive.Load())
				}
			}
		}
	}()

	if onReady != nil {
		onReady(sess)
	}

	select {
	case <-sess.doneCh:
	case <-ctx.Done():
		_ = sc.Close()
		<-sess.doneCh
	}
	cancel()
	return exitErr
}
