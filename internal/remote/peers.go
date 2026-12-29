package remote

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	// ErrPeerNotFound is returned when a named remote peer does not exist in peers.json.
	ErrPeerNotFound = errors.New("remote peer not found")
	// ErrInvalidPeer is returned when a remote peer configuration fails validation.
	ErrInvalidPeer = errors.New("invalid remote peer config")
)

var peersFileMu sync.Mutex

// PeerConfig describes a paired remote hived node persisted in <HIVE_HOME>/peers.json.
type PeerConfig struct {
	Name           string `json:"name"`
	URL            string `json:"url"`
	Token          string `json:"token"`
	DefaultWorkDir string `json:"default_work_dir,omitempty"`
	AddedAt        int64  `json:"added_at"`
}

// PeersFilePath returns the canonical path to <HIVE_HOME>/peers.json.
func PeersFilePath(hiveHome string) string {
	return filepath.Join(filepath.Clean(strings.TrimSpace(hiveHome)), "peers.json")
}

// NormalizePeerURL validates and normalizes a peer base URL by trimming whitespace and trailing slashes.
func NormalizePeerURL(raw string) (string, error) {
	u := strings.TrimSpace(raw)
	u = strings.TrimRight(u, "/")
	if u == "" {
		return "", fmt.Errorf("%w: url must not be empty", ErrInvalidPeer)
	}
	parsed, err := url.Parse(u)
	if err != nil {
		return "", fmt.Errorf("%w: invalid url %q: %v", ErrInvalidPeer, raw, err)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("%w: url scheme must be http or https, got %q", ErrInvalidPeer, parsed.Scheme)
	}
	if strings.TrimSpace(parsed.Host) == "" {
		return "", fmt.Errorf("%w: url host must not be empty", ErrInvalidPeer)
	}
	return strings.TrimRight(parsed.String(), "/"), nil
}

func validatePeerName(name string) (string, error) {
	n := strings.TrimSpace(name)
	if n == "" {
		return "", fmt.Errorf("%w: peer name must not be empty", ErrInvalidPeer)
	}
	if strings.ContainsAny(n, " \t\r\n/\\:") {
		return "", fmt.Errorf("%w: peer name %q contains illegal characters", ErrInvalidPeer, n)
	}
	return n, nil
}

// LoadPeers reads all paired remote peers from <hiveHome>/peers.json.
// Returns an empty slice (not an error) when peers.json does not exist yet.
func LoadPeers(hiveHome string) ([]PeerConfig, error) {
	peersFileMu.Lock()
	defer peersFileMu.Unlock()
	return loadPeersLocked(hiveHome)
}

func loadPeersLocked(hiveHome string) ([]PeerConfig, error) {
	if strings.TrimSpace(hiveHome) == "" {
		return nil, fmt.Errorf("%w: hiveHome must not be empty", ErrInvalidPeer)
	}
	path := PeersFilePath(hiveHome)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return []PeerConfig{}, nil
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return []PeerConfig{}, nil
	}

	var peers []PeerConfig
	if trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &peers); err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
	} else {
		var wrapper struct {
			Peers []PeerConfig `json:"peers"`
		}
		if err := json.Unmarshal(trimmed, &wrapper); err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
		peers = wrapper.Peers
	}

	for i := range peers {
		peers[i].Name = strings.TrimSpace(peers[i].Name)
		if norm, err := NormalizePeerURL(peers[i].URL); err == nil {
			peers[i].URL = norm
		} else {
			peers[i].URL = strings.TrimRight(strings.TrimSpace(peers[i].URL), "/")
		}
		peers[i].Token = strings.TrimSpace(peers[i].Token)
		peers[i].DefaultWorkDir = strings.TrimSpace(peers[i].DefaultWorkDir)
	}
	sort.Slice(peers, func(i, j int) bool { return peers[i].Name < peers[j].Name })
	return peers, nil
}

// SavePeers atomically writes peers into <hiveHome>/peers.json with strict 0600 permissions.
func SavePeers(hiveHome string, peers []PeerConfig) error {
	peersFileMu.Lock()
	defer peersFileMu.Unlock()
	return savePeersLocked(hiveHome, peers)
}

func savePeersLocked(hiveHome string, peers []PeerConfig) error {
	if strings.TrimSpace(hiveHome) == "" {
		return fmt.Errorf("%w: hiveHome must not be empty", ErrInvalidPeer)
	}
	cleanHome := filepath.Clean(strings.TrimSpace(hiveHome))
	if err := os.MkdirAll(cleanHome, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", cleanHome, err)
	}

	normalized := make([]PeerConfig, 0, len(peers))
	seen := make(map[string]bool, len(peers))
	for _, p := range peers {
		name, err := validatePeerName(p.Name)
		if err != nil {
			return err
		}
		if seen[name] {
			return fmt.Errorf("%w: duplicate peer name %q", ErrInvalidPeer, name)
		}
		seen[name] = true

		u, err := NormalizePeerURL(p.URL)
		if err != nil {
			return err
		}
		tok := strings.TrimSpace(p.Token)
		if tok == "" {
			return fmt.Errorf("%w: token must not be empty for peer %q", ErrInvalidPeer, name)
		}
		addedAt := p.AddedAt
		if addedAt <= 0 {
			addedAt = time.Now().Unix()
		}
		normalized = append(normalized, PeerConfig{
			Name:           name,
			URL:            u,
			Token:          tok,
			DefaultWorkDir: strings.TrimSpace(p.DefaultWorkDir),
			AddedAt:        addedAt,
		})
	}
	sort.Slice(normalized, func(i, j int) bool { return normalized[i].Name < normalized[j].Name })

	raw, err := json.MarshalIndent(normalized, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal peers: %w", err)
	}
	raw = append(raw, '\n')

	target := PeersFilePath(cleanHome)
	tmpFile, err := os.CreateTemp(cleanHome, "peers-*.json.tmp")
	if err != nil {
		return fmt.Errorf("create temp peers file: %w", err)
	}
	tmpPath := tmpFile.Name()
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("chmod temp peers file: %w", err)
	}
	if _, err := tmpFile.Write(raw); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("write temp peers file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close temp peers file: %w", err)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("rename peers file: %w", err)
	}
	_ = os.Chmod(target, 0o600)
	return nil
}

// UpsertPeer inserts or updates a named remote peer in <hiveHome>/peers.json.
func UpsertPeer(hiveHome string, peer PeerConfig) (PeerConfig, error) {
	peersFileMu.Lock()
	defer peersFileMu.Unlock()

	name, err := validatePeerName(peer.Name)
	if err != nil {
		return PeerConfig{}, err
	}
	normURL, err := NormalizePeerURL(peer.URL)
	if err != nil {
		return PeerConfig{}, err
	}
	tok := strings.TrimSpace(peer.Token)
	if tok == "" {
		return PeerConfig{}, fmt.Errorf("%w: token must not be empty", ErrInvalidPeer)
	}
	addedAt := peer.AddedAt
	if addedAt <= 0 {
		addedAt = time.Now().Unix()
	}

	next := PeerConfig{
		Name:           name,
		URL:            normURL,
		Token:          tok,
		DefaultWorkDir: strings.TrimSpace(peer.DefaultWorkDir),
		AddedAt:        addedAt,
	}

	peers, err := loadPeersLocked(hiveHome)
	if err != nil {
		return PeerConfig{}, err
	}
	replaced := false
	for i := range peers {
		if peers[i].Name == name {
			peers[i] = next
			replaced = true
			break
		}
	}
	if !replaced {
		peers = append(peers, next)
	}
	if err := savePeersLocked(hiveHome, peers); err != nil {
		return PeerConfig{}, err
	}
	return next, nil
}

// GetPeer retrieves a named remote peer from <hiveHome>/peers.json.
func GetPeer(hiveHome, name string) (PeerConfig, error) {
	peersFileMu.Lock()
	defer peersFileMu.Unlock()

	target := strings.TrimSpace(name)
	if target == "" {
		return PeerConfig{}, ErrPeerNotFound
	}
	peers, err := loadPeersLocked(hiveHome)
	if err != nil {
		return PeerConfig{}, err
	}
	for _, p := range peers {
		if p.Name == target {
			return p, nil
		}
	}
	return PeerConfig{}, fmt.Errorf("%w: %s", ErrPeerNotFound, target)
}

// RemovePeer deletes a named remote peer from <hiveHome>/peers.json.
func RemovePeer(hiveHome, name string) error {
	peersFileMu.Lock()
	defer peersFileMu.Unlock()

	target := strings.TrimSpace(name)
	if target == "" {
		return ErrPeerNotFound
	}
	peers, err := loadPeersLocked(hiveHome)
	if err != nil {
		return err
	}
	out := make([]PeerConfig, 0, len(peers))
	found := false
	for _, p := range peers {
		if p.Name == target {
			found = true
			continue
		}
		out = append(out, p)
	}
	if !found {
		return fmt.Errorf("%w: %s", ErrPeerNotFound, target)
	}
	return savePeersLocked(hiveHome, out)
}
