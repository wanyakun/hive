package fsview

import (
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	DefaultMaxEntriesPerDir = 200
)

// Entry represents a single file or directory node in a lazy workspace file tree.
type Entry struct {
	Name      string
	RelPath   string // Always slash-separated relative to workspace root
	AbsPath   string
	IsDir     bool
	IsSymlink bool
	Size      int64
	ModTime   time.Time
	Depth     int
	Expanded  bool
	Truncated bool // Set on synthetic truncation sentinel row if directory exceeded MaxEntries
}

// ListOptions controls filtering and limits when listing a directory.
type ListOptions struct {
	ShowHidden  bool // Include dotfiles like .env (important project dotfiles like .hive.toml are still shown unless ignored)
	ShowIgnored bool // Include default-ignored noise directories (.git, node_modules, target, etc.)
	MaxEntries  int  // Maximum entries returned per directory (defaults to DefaultMaxEntriesPerDir)
}

// ListDir lazily lists direct children of root/relDir with path-traversal and symlink-escape protection.
func ListDir(root, relDir string, opts ListOptions) ([]Entry, bool, error) {
	realRoot, err := CanonicalRoot(root)
	if err != nil {
		return nil, false, err
	}
	targetAbs, normRel, err := SafeResolvePath(realRoot, relDir)
	if err != nil {
		return nil, false, err
	}
	dirEntries, err := os.ReadDir(targetAbs)
	if err != nil {
		return nil, false, err
	}

	maxEntries := opts.MaxEntries
	if maxEntries <= 0 {
		maxEntries = DefaultMaxEntriesPerDir
	}

	var dirs []Entry
	var files []Entry
	for _, de := range dirEntries {
		name := de.Name()
		if !opts.ShowIgnored && IsDefaultIgnored(name) {
			continue
		}
		if !opts.ShowHidden && strings.HasPrefix(name, ".") && !isUsefulProjectDotfile(name) {
			continue
		}

		childRel := name
		if normRel != "" {
			childRel = path.Join(normRel, name)
		}
		// Ensure symlinks escaping workspace root are never exposed in tree listing.
		resolvedAbs, _, safeErr := SafeResolvePath(realRoot, childRel)
		if safeErr != nil {
			continue
		}

		info, infoErr := os.Stat(resolvedAbs)
		if infoErr != nil {
			// Skip broken symlinks silently.
			continue
		}
		isSym := de.Type()&os.ModeSymlink != 0
		ent := Entry{
			Name:      name,
			RelPath:   childRel,
			AbsPath:   resolvedAbs,
			IsDir:     info.IsDir(),
			IsSymlink: isSym,
			Size:      info.Size(),
			ModTime:   info.ModTime(),
		}
		if ent.IsDir {
			dirs = append(dirs, ent)
		} else {
			files = append(files, ent)
		}
	}

	sortEntries(dirs)
	sortEntries(files)

	combined := make([]Entry, 0, len(dirs)+len(files))
	combined = append(combined, dirs...)
	combined = append(combined, files...)

	truncated := false
	if len(combined) > maxEntries {
		combined = combined[:maxEntries]
		truncated = true
	}
	return combined, truncated, nil
}

func isUsefulProjectDotfile(name string) bool {
	switch name {
	case ".hive.toml", ".gitignore", ".github", ".agents", ".claude", ".editorconfig", ".goreleaser.yaml":
		return true
	}
	return false
}

func sortEntries(items []Entry) {
	sort.Slice(items, func(i, j int) bool {
		li := strings.ToLower(items[i].Name)
		lj := strings.ToLower(items[j].Name)
		if li != lj {
			return li < lj
		}
		return items[i].Name < items[j].Name
	})
}

// Tree maintains a lazy-loaded, collapsible workspace directory tree for TUI/desktop browsing.
type Tree struct {
	root      string
	opts      ListOptions
	expanded  map[string]bool
	children  map[string][]Entry
	truncated map[string]bool
}

// NewTree initializes a lazy directory tree rooted at root and loads only the top-level directory.
func NewTree(root string, opts ListOptions) (*Tree, error) {
	realRoot, err := CanonicalRoot(root)
	if err != nil {
		return nil, err
	}
	t := &Tree{
		root:      realRoot,
		opts:      opts,
		expanded:  map[string]bool{"": true},
		children:  make(map[string][]Entry),
		truncated: make(map[string]bool),
	}
	if err := t.loadDir(""); err != nil {
		return nil, err
	}
	return t, nil
}

// Root returns the canonical absolute root path of the tree.
func (t *Tree) Root() string {
	if t == nil {
		return ""
	}
	return t.root
}

// RootName returns the display basename of the root directory.
func (t *Tree) RootName() string {
	if t == nil || t.root == "" {
		return ""
	}
	return filepath.Base(t.root)
}

func (t *Tree) loadDir(relDir string) error {
	items, trunc, err := ListDir(t.root, relDir, t.opts)
	if err != nil {
		return err
	}
	t.children[relDir] = items
	t.truncated[relDir] = trunc
	return nil
}

// Expand lazily loads and expands relDir.
func (t *Tree) Expand(relDir string) error {
	if t == nil {
		return ErrInvalidRoot
	}
	if _, _, err := SafeResolvePath(t.root, relDir); err != nil {
		return err
	}
	if _, loaded := t.children[relDir]; !loaded {
		if err := t.loadDir(relDir); err != nil {
			return err
		}
	}
	t.expanded[relDir] = true
	return nil
}

// Collapse collapses relDir without discarding cached entries (Refresh clears cache).
func (t *Tree) Collapse(relDir string) {
	if t == nil || relDir == "" {
		return
	}
	delete(t.expanded, relDir)
}

// Toggle expands relDir if collapsed or collapses it if expanded. Returns new expanded state.
func (t *Tree) Toggle(relDir string) (bool, error) {
	if t == nil {
		return false, ErrInvalidRoot
	}
	if t.expanded[relDir] {
		t.Collapse(relDir)
		return false, nil
	}
	if err := t.Expand(relDir); err != nil {
		return false, err
	}
	return true, nil
}

// IsExpanded reports whether relDir is currently expanded.
func (t *Tree) IsExpanded(relDir string) bool {
	return t != nil && t.expanded[relDir]
}

// Refresh reloads the root and all currently expanded directories from disk.
func (t *Tree) Refresh() error {
	if t == nil {
		return ErrInvalidRoot
	}
	t.children = make(map[string][]Entry)
	t.truncated = make(map[string]bool)
	if err := t.loadDir(""); err != nil {
		return err
	}
	for rel := range t.expanded {
		if rel == "" {
			continue
		}
		if err := t.loadDir(rel); err != nil {
			delete(t.expanded, rel)
		}
	}
	return nil
}

// VisibleRows returns the flattened list of currently visible entries in depth-first order.
func (t *Tree) VisibleRows() []Entry {
	if t == nil {
		return nil
	}
	var out []Entry
	t.appendVisible("", 0, &out)
	return out
}

func (t *Tree) appendVisible(relDir string, depth int, out *[]Entry) {
	items := t.children[relDir]
	for _, it := range items {
		row := it
		row.Depth = depth
		row.Expanded = it.IsDir && t.expanded[it.RelPath]
		*out = append(*out, row)
		if row.Expanded {
			t.appendVisible(it.RelPath, depth+1, out)
		}
	}
	if t.truncated[relDir] {
		*out = append(*out, Entry{
			Name:      "… (更多文件已折叠)",
			RelPath:   relDir,
			Depth:     depth,
			Truncated: true,
		})
	}
}

// SearchFiles performs a bounded, traversal-safe substring/fuzzy search of workspace files for quick-open palettes.
func SearchFiles(root, query string, maxResults int) ([]Entry, error) {
	realRoot, err := CanonicalRoot(root)
	if err != nil {
		return nil, err
	}
	if maxResults <= 0 {
		maxResults = 25
	}
	q := strings.ToLower(strings.TrimSpace(query))

	var matches []Entry
	visited := 0
	const maxVisited = 2500

	var walk func(relDir string)
	walk = func(relDir string) {
		if len(matches) >= maxResults || visited >= maxVisited {
			return
		}
		items, _, lerr := ListDir(realRoot, relDir, ListOptions{MaxEntries: 300})
		if lerr != nil {
			return
		}
		for _, it := range items {
			visited++
			if visited > maxVisited || len(matches) >= maxResults {
				return
			}
			if it.IsDir {
				walk(it.RelPath)
				continue
			}
			if q == "" || fuzzyMatchPath(strings.ToLower(it.RelPath), q) {
				matches = append(matches, it)
			}
		}
	}
	walk("")
	return matches, nil
}

func fuzzyMatchPath(candidate, query string) bool {
	if strings.Contains(candidate, query) {
		return true
	}
	// Ordered subsequence match for quick jump (e.g. "mgo" -> "cmd/hive/main.go").
	qi := 0
	for ci := 0; ci < len(candidate) && qi < len(query); ci++ {
		if candidate[ci] == query[qi] {
			qi++
		}
	}
	return qi == len(query)
}
