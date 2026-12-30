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
	ClientID     string `json:"client_id"`
	PID          uint32 `json:"pid"`
	Cols         uint16 `json:"cols"`
	Rows         uint16 `json:"rows"`
	Focused      bool   `json:"focused"`
	WindowActive bool   `json:"window_active,omitempty"`
	Inactive     bool   `json:"inactive,omitempty"`
	UpdatedAtMs  int64  `json:"updated_at_ms"`
}

// SharedPtyViewportRecord tracks all live attached clients and the authoritative Active-Owner PTY dimensions.
type SharedPtyViewportRecord struct {
	PtyCols       uint16                    `json:"pty_cols"`
	PtyRows       uint16                    `json:"pty_rows"`
	OwnerClientID string                    `json:"owner_client_id,omitempty"`
	OwnerResizeMs int64                     `json:"owner_resize_ms,omitempty"`
	Clients       []SharedPtyClientViewport `json:"clients"`
}

// SharedViewportSnapshot summarizes the current Active-Owner viewport coordination state for a client.
type SharedViewportSnapshot struct {
	EffCols                int
	EffRows                int
	OwnerClientID          string
	OwnerResizeMs          int64
	IsOwner                bool
	AnyDesktopWindowActive bool
	PeerCount              int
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

// computeEffectiveViewportOwner matches Rust `compute_effective_viewport_owner`:
// 1. Existing `OwnerClientID` if still live in the active (`!Inactive`) pool;
// 2. Focused active client (most recently updated);
// 3. OS-foreground `WindowActive` client (most recently updated);
// 4. Most recently updated active client.
func computeEffectiveViewportOwner(rec SharedPtyViewportRecord) (ownerID string, effCols, effRows uint16, ok bool) {
	valid := make([]SharedPtyClientViewport, 0, len(rec.Clients))
	active := make([]SharedPtyClientViewport, 0, len(rec.Clients))
	for _, c := range rec.Clients {
		if strings.TrimSpace(c.ClientID) == "" || c.Cols < 20 || c.Rows < 6 {
			continue
		}
		valid = append(valid, c)
		if !c.Inactive {
			active = append(active, c)
		}
	}
	if len(valid) == 0 {
		return "", 0, 0, false
	}
	pool := active
	if len(pool) == 0 {
		pool = valid
	}

	curOwner := strings.TrimSpace(rec.OwnerClientID)
	if curOwner != "" {
		for _, c := range pool {
			if c.ClientID == curOwner {
				return c.ClientID, c.Cols, c.Rows, true
			}
		}
	}
	if best, found := pickNewestViewport(pool, func(c SharedPtyClientViewport) bool { return c.Focused }); found {
		return best.ClientID, best.Cols, best.Rows, true
	}
	if best, found := pickNewestViewport(pool, func(c SharedPtyClientViewport) bool { return c.WindowActive }); found {
		return best.ClientID, best.Cols, best.Rows, true
	}
	if best, found := pickNewestViewport(pool, func(SharedPtyClientViewport) bool { return true }); found {
		return best.ClientID, best.Cols, best.Rows, true
	}
	return "", 0, 0, false
}

func pickNewestViewport(pool []SharedPtyClientViewport, pred func(SharedPtyClientViewport) bool) (SharedPtyClientViewport, bool) {
	var best SharedPtyClientViewport
	found := false
	for _, c := range pool {
		if !pred(c) {
			continue
		}
		if !found || c.UpdatedAtMs >= best.UpdatedAtMs {
			best = c
			found = true
		}
	}
	return best, found
}

func summarizeViewportSnapshot(rec SharedPtyViewportRecord, clientID string, fallbackCols, fallbackRows uint16) SharedViewportSnapshot {
	peerCount := 0
	anyDesktopWinActive := false
	for _, c := range rec.Clients {
		if !c.Inactive && strings.HasPrefix(c.ClientID, "desktop:") && c.WindowActive {
			anyDesktopWinActive = true
		}
		if c.ClientID == clientID || c.Inactive {
			continue
		}
		peerCount++
	}
	ownerID, ec, er, ok := computeEffectiveViewportOwner(rec)
	if !ok {
		ownerID = clientID
		ec, er = fallbackCols, fallbackRows
	}
	return SharedViewportSnapshot{
		EffCols:                int(ec),
		EffRows:                int(er),
		OwnerClientID:          ownerID,
		OwnerResizeMs:          rec.OwnerResizeMs,
		IsOwner:                ownerID == "" || ownerID == clientID,
		AnyDesktopWindowActive: anyDesktopWinActive,
		PeerCount:              peerCount,
	}
}

func pruneDeadViewportClientsLocked(vf *sharedViewportFile) bool {
	changed := false
	nowMs := time.Now().UnixMilli()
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
			if ownerID, mc, mr, ok := computeEffectiveViewportOwner(rec); ok {
				rec.OwnerClientID = ownerID
				if rec.PtyCols != mc || rec.PtyRows != mr {
					rec.PtyCols = mc
					rec.PtyRows = mr
					rec.OwnerResizeMs = nowMs
				}
			} else {
				rec.OwnerClientID = ""
			}
			vf.Ptys[ptyID] = rec
		}
	}
	return changed
}

// InspectSharedViewportClient reads `~/.hive/pty-viewports.json` and returns the current
// Active-Owner viewport snapshot for `clientID` without mutating the record (except dead-PID pruning).
func InspectSharedViewportClient(hiveHome, ptyID, clientID string, fallbackCols, fallbackRows int) SharedViewportSnapshot {
	c16 := clampU16(fallbackCols, 20, 400)
	r16 := clampU16(fallbackRows, 6, 200)
	cleanPty := strings.TrimSpace(ptyID)
	cleanClient := strings.TrimSpace(clientID)
	if cleanPty == "" {
		return SharedViewportSnapshot{
			EffCols:       int(c16),
			EffRows:       int(r16),
			OwnerClientID: cleanClient,
			IsOwner:       true,
		}
	}
	sharedViewportsMu.Lock()
	defer sharedViewportsMu.Unlock()

	vf := readViewportsRawLocked(hiveHome)
	pruned := pruneDeadViewportClientsLocked(&vf)
	rec, ok := vf.Ptys[cleanPty]
	if pruned {
		writeViewportsAtomicLocked(hiveHome, vf)
	}
	if !ok {
		return SharedViewportSnapshot{
			EffCols:       int(c16),
			EffRows:       int(r16),
			OwnerClientID: cleanClient,
			IsOwner:       true,
		}
	}
	return summarizeViewportSnapshot(rec, cleanClient, c16, r16)
}

// SyncSharedViewportClientEx records this client's physical viewport, foreground state, and optional
// ownership claim into `~/.hive/pty-viewports.json` BEFORE sending `FRAME_RESIZE`, returning the
// authoritative Active-Owner snapshot.
func SyncSharedViewportClientEx(
	hiveHome, ptyID, clientID string,
	pid uint32,
	physCols, physRows int,
	claimOwner *bool,
	windowActive *bool,
	inactive bool,
) SharedViewportSnapshot {
	c16 := clampU16(physCols, 20, 400)
	r16 := clampU16(physRows, 6, 200)
	cleanPty := strings.TrimSpace(ptyID)
	cleanClient := strings.TrimSpace(clientID)
	if cleanPty == "" || cleanClient == "" {
		return SharedViewportSnapshot{
			EffCols:       int(c16),
			EffRows:       int(r16),
			OwnerClientID: cleanClient,
			IsOwner:       true,
		}
	}

	sharedViewportsMu.Lock()
	defer sharedViewportsMu.Unlock()

	vf := readViewportsRawLocked(hiveHome)
	changed := pruneDeadViewportClientsLocked(&vf)
	rec := vf.Ptys[cleanPty]
	nowMs := time.Now().UnixMilli()

	if claimOwner != nil && *claimOwner && !inactive {
		if rec.OwnerClientID != cleanClient {
			rec.OwnerClientID = cleanClient
			changed = true
		}
		for i := range rec.Clients {
			if rec.Clients[i].ClientID != cleanClient && rec.Clients[i].Focused {
				rec.Clients[i].Focused = false
				changed = true
			}
		}
	} else if inactive && rec.OwnerClientID == cleanClient {
		rec.OwnerClientID = ""
		changed = true
	}

	foundIdx := -1
	for i := range rec.Clients {
		if rec.Clients[i].ClientID == cleanClient {
			foundIdx = i
			break
		}
	}
	if foundIdx >= 0 {
		cur := rec.Clients[foundIdx]
		nextFocused := cur.Focused
		if inactive {
			nextFocused = false
		} else if claimOwner != nil {
			nextFocused = *claimOwner
		}
		nextWinActive := cur.WindowActive
		if inactive {
			nextWinActive = false
		} else if windowActive != nil {
			nextWinActive = *windowActive
		}
		if cur.PID != pid || cur.Cols != c16 || cur.Rows != r16 || cur.Focused != nextFocused || cur.WindowActive != nextWinActive || cur.Inactive != inactive {
			rec.Clients[foundIdx] = SharedPtyClientViewport{
				ClientID:     cleanClient,
				PID:          pid,
				Cols:         c16,
				Rows:         r16,
				Focused:      nextFocused,
				WindowActive: nextWinActive,
				Inactive:     inactive,
				UpdatedAtMs:  nowMs,
			}
			changed = true
		}
	} else {
		initFocused := !inactive && claimOwner != nil && *claimOwner
		initWinActive := !inactive && windowActive != nil && *windowActive
		rec.Clients = append(rec.Clients, SharedPtyClientViewport{
			ClientID:     cleanClient,
			PID:          pid,
			Cols:         c16,
			Rows:         r16,
			Focused:      initFocused,
			WindowActive: initWinActive,
			Inactive:     inactive,
			UpdatedAtMs:  nowMs,
		})
		changed = true
	}

	if ownerID, effC, effR, ok := computeEffectiveViewportOwner(rec); ok {
		if rec.OwnerClientID != ownerID {
			rec.OwnerClientID = ownerID
			changed = true
		}
		if rec.PtyCols != effC || rec.PtyRows != effR {
			rec.PtyCols = effC
			rec.PtyRows = effR
			rec.OwnerResizeMs = nowMs
			changed = true
		}
	} else {
		rec.PtyCols = c16
		rec.PtyRows = r16
		rec.OwnerResizeMs = nowMs
		changed = true
	}
	vf.Ptys[cleanPty] = rec
	if changed {
		writeViewportsAtomicLocked(hiveHome, vf)
	}
	return summarizeViewportSnapshot(rec, cleanClient, c16, r16)
}

// SyncSharedViewportClient is a backward-compatible wrapper around SyncSharedViewportClientEx.
func SyncSharedViewportClient(
	hiveHome, ptyID, clientID string,
	pid uint32,
	physCols, physRows int,
	claimFocus *bool,
	inactive bool,
) (effCols, effRows int) {
	snap := SyncSharedViewportClientEx(hiveHome, ptyID, clientID, pid, physCols, physRows, claimFocus, nil, inactive)
	return snap.EffCols, snap.EffRows
}

// UnregisterSharedViewportClient removes a detaching terminal client from `~/.hive/pty-viewports.json`
// and recomputes `owner_client_id / pty_cols / pty_rows` for any remaining live clients.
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
	nowMs := time.Now().UnixMilli()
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
		if rec.OwnerClientID == cleanClient {
			rec.OwnerClientID = ""
		}
		if ownerID, mc, mr, hasLive := computeEffectiveViewportOwner(rec); hasLive {
			rec.OwnerClientID = ownerID
			if rec.PtyCols != mc || rec.PtyRows != mr {
				rec.PtyCols = mc
				rec.PtyRows = mr
				rec.OwnerResizeMs = nowMs
				changed = true
			}
		}
		vf.Ptys[cleanPty] = rec
	}
	if changed {
		writeViewportsAtomicLocked(hiveHome, vf)
	}
}

func tmuxCleanEnv() []string {
	cleanEnv := make([]string, 0, len(os.Environ()))
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "TMUX=") || strings.HasPrefix(kv, "TMUX_PANE=") {
			continue
		}
		cleanEnv = append(cleanEnv, kv)
	}
	return cleanEnv
}

// inspectTmuxPaneState reports whether `tmuxPane` is actively visible in the `main` window of an
// attached tmux session AND whether any attached tmux client currently holds OS window focus
// (`focused` in `#{client_flags}`).
func inspectTmuxPaneState(tmuxPane string) (visible bool, clientFocused bool) {
	pane := strings.TrimSpace(tmuxPane)
	if pane == "" {
		return true, true
	}
	env := tmuxCleanEnv()
	cmd := exec.Command("tmux", "-L", "hive", "display-message", "-p", "-t", pane, "#{window_name}\t#{session_attached}\t#{session_name}")
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return false, false
	}
	parts := strings.Split(strings.TrimSpace(string(out)), "\t")
	if len(parts) < 2 {
		return false, false
	}
	winName := strings.TrimSpace(parts[0])
	attached, _ := strconv.Atoi(strings.TrimSpace(parts[1]))
	if attached <= 0 || winName != "main" {
		return false, false
	}
	sessName := ""
	if len(parts) >= 3 {
		sessName = strings.TrimSpace(parts[2])
	}
	args := []string{"-L", "hive", "list-clients", "-F", "#{client_flags}"}
	if sessName != "" {
		args = []string{"-L", "hive", "list-clients", "-t", sessName, "-F", "#{client_flags}"}
	}
	lcmd := exec.Command("tmux", args...)
	lcmd.Env = env
	if lout, lerr := lcmd.Output(); lerr == nil {
		for _, line := range strings.Split(string(lout), "\n") {
			for _, tok := range strings.Split(strings.TrimSpace(line), ",") {
				if strings.TrimSpace(tok) == "focused" {
					return true, true
				}
			}
		}
	}
	return true, false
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

const peerResizeMuteWindowMs int64 = 450

// terminalOutputGate manages Terminal's dual-mode output pipeline:
// - When Terminal is the Active-Owner (`isOwner == true`): writes raw PTY `FRAME_STDOUT` directly
//   to `stdout` at 0ms latency (100% native full-width TTY).
// - When Desktop is the Active-Owner (`isOwner == false`): feeds `FRAME_STDOUT` into an exact
//   `(effCols, effRows)` in-memory `passiveVTE`. During Desktop's 450ms resize-mute window
//   (`nowMs - ownerResizeMs < 450`), writes ZERO bytes to `stdout` (zero Terminal flicker!).
//   Outside resize windows, coalesced `RenderDiff` updates only changed rows cleanly wrapped onto
//   Terminal's physical `(physCols, physRows)` pane with zero duplicated cursor-up lines.
type terminalOutputGate struct {
	mu            sync.Mutex
	hiveHome      string
	ptyID         string
	clientID      string
	vpPath        string
	stdout        io.Writer
	vte           *passiveVTE
	isOwner       bool
	ownerResizeMs int64
	effCols       int
	effRows       int
	physCols      int
	physRows      int
	passiveDirty  bool
	lastVpMod     time.Time
}

func newTerminalOutputGate(
	hiveHome, ptyID, clientID string,
	stdout io.Writer,
	initSnap SharedViewportSnapshot,
	physCols, physRows int,
) *terminalOutputGate {
	vpPath := SharedViewportsPath(hiveHome)
	var mod time.Time
	if fi, err := os.Stat(vpPath); err == nil {
		mod = fi.ModTime()
	}
	return &terminalOutputGate{
		hiveHome:      hiveHome,
		ptyID:         ptyID,
		clientID:      clientID,
		vpPath:        vpPath,
		stdout:        stdout,
		vte:           newPassiveVTE(initSnap.EffCols, initSnap.EffRows),
		isOwner:       initSnap.IsOwner,
		ownerResizeMs: initSnap.OwnerResizeMs,
		effCols:       initSnap.EffCols,
		effRows:       initSnap.EffRows,
		physCols:      clampInt(physCols, 20, 400),
		physRows:      clampInt(physRows, 6, 200),
		lastVpMod:     mod,
	}
}

func (g *terminalOutputGate) AppWantsFocusEvents() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.vte.AppWantsFocusEvents()
}

func (g *terminalOutputGate) IsOwner() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.isOwner
}

func (g *terminalOutputGate) syncViewportOnMtimeLocked() {
	if g.vpPath == "" || g.ptyID == "" {
		return
	}
	fi, err := os.Stat(g.vpPath)
	if err != nil {
		return
	}
	mt := fi.ModTime()
	if mt.Equal(g.lastVpMod) {
		return
	}
	g.lastVpMod = mt
	snap := InspectSharedViewportClient(g.hiveHome, g.ptyID, g.clientID, g.physCols, g.physRows)
	g.applySnapshotLocked(snap)
}

func (g *terminalOutputGate) applySnapshotLocked(snap SharedViewportSnapshot) {
	if snap.EffCols >= 20 && snap.EffRows >= 6 && (snap.EffCols != g.effCols || snap.EffRows != g.effRows) {
		g.effCols = snap.EffCols
		g.effRows = snap.EffRows
		g.vte.Resize(g.effCols, g.effRows)
	}
	if !snap.IsOwner && g.isOwner {
		g.vte.InvalidateRenderCache()
		g.passiveDirty = false
	}
	g.isOwner = snap.IsOwner
	g.ownerResizeMs = snap.OwnerResizeMs
}

func (g *terminalOutputGate) UpdateViewportSnapshot(snap SharedViewportSnapshot, physCols, physRows int, didSendResize bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	wasOwner := g.isOwner
	g.physCols = clampInt(physCols, 20, 400)
	g.physRows = clampInt(physRows, 6, 200)
	if fi, err := os.Stat(g.vpPath); err == nil {
		g.lastVpMod = fi.ModTime()
	}
	g.applySnapshotLocked(snap)
	if snap.IsOwner && !wasOwner {
		g.vte.InvalidateRenderCache()
		g.passiveDirty = false
		if !didSendResize {
			// Same geometry as Desktop so no SIGWINCH redraw is coming: push one clean snapshot.
			if frame := g.vte.RenderDiff(g.physCols, g.physRows, true); len(frame) > 0 {
				_, _ = g.stdout.Write(frame)
			}
		}
	}
}

func (g *terminalOutputGate) FeedReplay(replay []byte) {
	if len(replay) == 0 {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.vte.Feed(replay)
	if g.isOwner {
		_, _ = g.stdout.Write(replay)
	} else {
		if frame := g.vte.RenderDiff(g.physCols, g.physRows, true); len(frame) > 0 {
			_, _ = g.stdout.Write(frame)
		}
	}
}

func (g *terminalOutputGate) HandleStdout(payload []byte, nowMs int64) {
	if len(payload) == 0 {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.syncViewportOnMtimeLocked()
	g.vte.Feed(payload)
	if g.isOwner {
		_, _ = g.stdout.Write(payload)
		g.passiveDirty = false
		return
	}
	// Passive Terminal mode: mute Desktop's SIGWINCH resize redraw burst completely (0 bytes!).
	if g.ownerResizeMs > 0 && nowMs-g.ownerResizeMs < peerResizeMuteWindowMs {
		return
	}
	g.passiveDirty = true
}

func (g *terminalOutputGate) FlushPassiveIfDirty(physCols, physRows int, nowMs int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.syncViewportOnMtimeLocked()
	g.physCols = clampInt(physCols, 20, 400)
	g.physRows = clampInt(physRows, 6, 200)
	if g.isOwner || !g.passiveDirty {
		return
	}
	if g.ownerResizeMs > 0 && nowMs-g.ownerResizeMs < peerResizeMuteWindowMs {
		g.passiveDirty = false
		return
	}
	if frame := g.vte.RenderDiff(g.physCols, g.physRows, false); len(frame) > 0 {
		_, _ = g.stdout.Write(frame)
	}
	g.passiveDirty = false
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
	tmuxPaneEnv := strings.TrimSpace(os.Getenv("TMUX_PANE"))

	preKnownPtyID := strings.TrimSpace(attachPtyID)
	if preKnownPtyID == "" && strings.TrimSpace(opts.LogicalKey) != "" {
		for _, e := range LoadLiveSharedRegistry(opts.HiveHome) {
			if e.LogicalKey == opts.LogicalKey && strings.TrimSpace(e.PtyID) != "" {
				preKnownPtyID = strings.TrimSpace(e.PtyID)
				break
			}
		}
	}

	initVisible, initTmuxFocused := inspectTmuxPaneState(tmuxPaneEnv)
	initInactive := !initVisible

	initSnap := SharedViewportSnapshot{
		EffCols:       physCols,
		EffRows:       physRows,
		OwnerClientID: clientID,
		IsOwner:       true,
	}
	if preKnownPtyID != "" {
		preSnap := InspectSharedViewportClient(opts.HiveHome, preKnownPtyID, clientID, physCols, physRows)
		var claimPtr *bool
		if initVisible && (initTmuxFocused || !preSnap.AnyDesktopWindowActive) {
			t := true
			claimPtr = &t
		}
		winPtr := initTmuxFocused
		initSnap = SyncSharedViewportClientEx(
			opts.HiveHome, preKnownPtyID, clientID, selfPID, physCols, physRows, claimPtr, &winPtr, initInactive,
		)
	}
	opts.Cols = initSnap.EffCols
	opts.Rows = initSnap.EffRows

	var (
		sc  *SharedConnection
		err error
	)
	if strings.TrimSpace(attachPtyID) != "" {
		sc, err = AttachSharedByID(opts.HiveHome, attachPtyID, initSnap.EffCols, initSnap.EffRows)
	} else {
		sc, err = SpawnOrAttachShared(opts)
	}
	if err != nil {
		if preKnownPtyID != "" {
			UnregisterSharedViewportClient(opts.HiveHome, preKnownPtyID, clientID)
		}
		return err
	}

	oldState, rawErr := term.MakeRaw(inFd)
	if rawErr == nil {
		// Enable XTerm Focus Reporting (?1004h) so Ghostty/tmux delivers 0ms `\x1b[I` / `\x1b[O`
		// focus transitions cleanly (always restored to ?1004l on exit).
		_, _ = os.Stdout.Write([]byte("\x1b[?1004h"))
	}
	defer func() {
		if rawErr == nil {
			_, _ = os.Stdout.Write([]byte("\x1b[?1004l\x1b[?25h"))
			_ = term.Restore(inFd, oldState)
		}
		UnregisterSharedViewportClient(opts.HiveHome, sc.PtyID, clientID)
		_ = sc.Close()
	}()

	if preKnownPtyID != "" && preKnownPtyID != sc.PtyID {
		UnregisterSharedViewportClient(opts.HiveHome, preKnownPtyID, clientID)
	}
	{
		preSnap := InspectSharedViewportClient(opts.HiveHome, sc.PtyID, clientID, physCols, physRows)
		var claimPtr *bool
		if initVisible && (initTmuxFocused || !preSnap.AnyDesktopWindowActive) {
			t := true
			claimPtr = &t
		}
		winPtr := initTmuxFocused
		synced := SyncSharedViewportClientEx(
			opts.HiveHome, sc.PtyID, clientID, selfPID, physCols, physRows, claimPtr, &winPtr, initInactive,
		)
		if synced.IsOwner && (synced.EffCols != initSnap.EffCols || synced.EffRows != initSnap.EffRows) {
			_ = sc.Resize(synced.EffCols, synced.EffRows)
		}
		initSnap = synced
	}

	var curEffCols, curEffRows atomic.Int32
	curEffCols.Store(int32(initSnap.EffCols))
	curEffRows.Store(int32(initSnap.EffRows))

	gate := newTerminalOutputGate(opts.HiveHome, sc.PtyID, clientID, os.Stdout, initSnap, physCols, physRows)

	readPhysSize := func() (int, int) {
		if tw, th, serr := term.GetSize(outFd); serr == nil && tw > 0 && th > 0 {
			return tw, th
		}
		return physCols, physRows
	}

	applyViewportSync := func(claimOwner *bool, winActive *bool, inactive bool, sendFocusFrame bool) SharedViewportSnapshot {
		w, h := readPhysSize()
		// Sync `~/.hive/pty-viewports.json` FIRST so Desktop observes `owner_resize_ms` before SIGWINCH.
		snap := SyncSharedViewportClientEx(opts.HiveHome, sc.PtyID, clientID, selfPID, w, h, claimOwner, winActive, inactive)
		prevC := int(curEffCols.Load())
		prevR := int(curEffRows.Load())
		didSendResize := false
		if snap.IsOwner {
			if sendFocusFrame {
				_ = sc.ClaimFocus(snap.EffCols, snap.EffRows)
				didSendResize = (snap.EffCols != prevC || snap.EffRows != prevR)
			} else if snap.EffCols != prevC || snap.EffRows != prevR {
				_ = sc.Resize(snap.EffCols, snap.EffRows)
				didSendResize = true
			}
		}
		curEffCols.Store(int32(snap.EffCols))
		curEffRows.Store(int32(snap.EffRows))
		gate.UpdateViewportSnapshot(snap, w, h, didSendResize)
		return snap
	}

	if tmuxPaneEnv != "" && strings.TrimSpace(sc.PtyID) != "" {
		paneID := tmuxPaneEnv
		ptyID := strings.TrimSpace(sc.PtyID)
		go func() {
			cmd := exec.Command("tmux", "-L", "hive", "set-option", "-p", "-t", paneID, "@hive_pty_id", ptyID)
			cmd.Env = tmuxCleanEnv()
			_ = cmd.Run()
		}()
	}

	gate.FeedReplay(sc.Replay)

	sess := &SharedSession{
		conn:   sc,
		doneCh: make(chan struct{}),
	}
	sess.alive.Store(sc.Alive)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Pump remote STDOUT frames through `terminalOutputGate` (native pass-through when Owner,
	// zero-flicker passive VTE mirror + 450ms peer-resize mute when Desktop is Owner).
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
					gate.HandleStdout(payload, time.Now().UnixMilli())
				}
			case frameTagExited:
				return
			}
		}
	}()

	var curInactive atomic.Bool
	curInactive.Store(initInactive)
	var curTmuxFocused atomic.Bool
	curTmuxFocused.Store(initTmuxFocused)

	// Pump local stdin while strictly filtering Focus-Out (`\x1b[O`) and automatic terminal query
	// replies so switching away from Ghostty NEVER steals ownership back from Desktop!
	var lastFocusClaim atomic.Int64
	go func() {
		buf := make([]byte, 4096)
		for {
			n, rerr := os.Stdin.Read(buf)
			if n > 0 {
				raw := buf[:n]
				forward, humanInput, focusIn, focusOut, onlyAutoReply :=
					classifyTerminalStdinChunk(raw, gate.AppWantsFocusEvents())

				if focusOut && !focusIn && !humanInput {
					curTmuxFocused.Store(false)
					winFalse := false
					applyViewportSync(nil, &winFalse, curInactive.Load(), false)
				} else if focusIn && !curInactive.Load() {
					curTmuxFocused.Store(true)
					claimTrue := true
					winTrue := true
					lastFocusClaim.Store(time.Now().UnixNano())
					applyViewportSync(&claimTrue, &winTrue, false, true)
				} else if humanInput {
					nowNs := time.Now().UnixNano()
					sess.lastUserInput.Store(nowNs)
					curTmuxFocused.Store(true)
					prevClaim := lastFocusClaim.Load()
					if !gate.IsOwner() || prevClaim == 0 || nowNs-prevClaim > int64(1500*time.Millisecond) {
						lastFocusClaim.Store(nowNs)
						claimTrue := true
						winTrue := true
						applyViewportSync(&claimTrue, &winTrue, false, true)
					}
				}

				if len(forward) > 0 {
					// Never inject automatic terminal DSR/DA/OSC replies while passive!
					if onlyAutoReply && !gate.IsOwner() {
						continue
					}
					if werr := sc.WriteStdin(forward); werr != nil {
						return
					}
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	// Debounce Terminal SIGWINCH by 90ms so dragging Ghostty's border emits one clean resize.
	resizeTriggerCh := make(chan struct{}, 1)
	go watchTerminalResize(runCtx, func() {
		select {
		case resizeTriggerCh <- struct{}{}:
		default:
		}
	})
	go func() {
		var timer *time.Timer
		var timerC <-chan time.Time
		for {
			select {
			case <-runCtx.Done():
				if timer != nil {
					timer.Stop()
				}
				return
			case <-resizeTriggerCh:
				if timer == nil {
					timer = time.NewTimer(90 * time.Millisecond)
				} else {
					if !timer.Stop() {
						select {
						case <-timer.C:
						default:
						}
					}
					timer.Reset(90 * time.Millisecond)
				}
				timerC = timer.C
			case <-timerC:
				timerC = nil
				visible, tmuxFocused := inspectTmuxPaneState(tmuxPaneEnv)
				inactive := !visible
				curInactive.Store(inactive)
				curTmuxFocused.Store(tmuxFocused)
				w, h := readPhysSize()
				curSnap := InspectSharedViewportClient(opts.HiveHome, sc.PtyID, clientID, w, h)
				var claimPtr *bool
				if visible && (tmuxFocused || !curSnap.AnyDesktopWindowActive) {
					t := true
					claimPtr = &t
				}
				winPtr := tmuxFocused
				applyViewportSync(claimPtr, &winPtr, inactive, claimPtr != nil)
			}
		}
	}()

	// Coalesced 80ms passive VTE renderer + 400ms tmux client focus & viewport reconciliation.
	go func() {
		vpPath := SharedViewportsPath(opts.HiveHome)
		var lastMod time.Time
		if fi, serr := os.Stat(vpPath); serr == nil {
			lastMod = fi.ModTime()
		}
		ticker := time.NewTicker(80 * time.Millisecond)
		defer ticker.Stop()
		ticks := 0
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				ticks++
				w, h := readPhysSize()
				gate.FlushPassiveIfDirty(w, h, time.Now().UnixMilli())

				if tmuxPaneEnv != "" && ticks%5 == 0 {
					visible, tmuxFocused := inspectTmuxPaneState(tmuxPaneEnv)
					inactive := !visible
					prevInactive := curInactive.Swap(inactive)
					prevFocused := curTmuxFocused.Swap(tmuxFocused)
					if inactive != prevInactive || tmuxFocused != prevFocused {
						var claimPtr *bool
						if visible && tmuxFocused && !prevFocused {
							t := true
							claimPtr = &t
						}
						winPtr := tmuxFocused
						applyViewportSync(claimPtr, &winPtr, inactive, claimPtr != nil)
					}
				}
				if ticks%3 == 0 {
					if fi, serr := os.Stat(vpPath); serr == nil {
						mt := fi.ModTime()
						if !mt.Equal(lastMod) {
							lastMod = mt
							snap := InspectSharedViewportClient(opts.HiveHome, sc.PtyID, clientID, w, h)
							curEffCols.Store(int32(snap.EffCols))
							curEffRows.Store(int32(snap.EffRows))
							gate.UpdateViewportSnapshot(snap, w, h, false)
						}
					}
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
