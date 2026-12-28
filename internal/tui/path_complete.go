package tui

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func collapseHomePrefix(path, homeDir string) string {
	clean := filepath.Clean(path)
	if homeDir != "" {
		cleanHome := filepath.Clean(homeDir)
		if clean == cleanHome {
			return "~"
		}
		if strings.HasPrefix(clean, cleanHome+string(filepath.Separator)) {
			return "~" + clean[len(cleanHome):]
		}
	}
	return clean
}

func expandHomePrefix(raw, homeDir string) string {
	s := strings.TrimSpace(raw)
	if s == "" || homeDir == "" {
		return s
	}
	if s == "~" {
		return homeDir
	}
	if strings.HasPrefix(s, "~/") {
		// Preserve trailing "/" or "/." without filepath.Join cleaning them away.
		return strings.TrimRight(homeDir, string(filepath.Separator)) + string(filepath.Separator) + s[2:]
	}
	return s
}

// CompleteDirectoryPaths returns up to `limit` matching existing directories on disk for `rawInput`
// along with a dim inline suffix suggestion (accepted via Right arrow at end of input).
func CompleteDirectoryPaths(rawInput, currentWorkDir, homeDir string, limit int) (candidates []string, inlineSuffix string) {
	if limit <= 0 {
		limit = 8
	}
	if strings.TrimSpace(homeDir) == "" {
		homeDir, _ = os.UserHomeDir()
	}

	raw := strings.TrimSpace(rawInput)
	useTilde := raw == "" || strings.HasPrefix(raw, "~")

	// Empty input: offer curated existing starting directories (parent of cwd, cwd, ~/Documents/git, /Volumes, etc.).
	if raw == "" {
		var seeds []string
		if strings.TrimSpace(currentWorkDir) != "" {
			cleanCwd := filepath.Clean(currentWorkDir)
			parent := filepath.Dir(cleanCwd)
			if parent != "" && parent != cleanCwd {
				seeds = append(seeds, parent)
			}
			seeds = append(seeds, cleanCwd)
		}
		if homeDir != "" {
			seeds = append(seeds,
				filepath.Join(homeDir, "Documents", "git"),
				filepath.Join(homeDir, "Documents"),
				filepath.Join(homeDir, "Projects"),
				filepath.Join(homeDir, "Desktop"),
			)
		}
		seeds = append(seeds, "/Volumes")
		if homeDir != "" {
			seeds = append(seeds, homeDir)
		}

		seen := make(map[string]bool)
		for _, s := range seeds {
			if len(candidates) >= limit {
				break
			}
			fi, err := os.Stat(s)
			if err != nil || !fi.IsDir() {
				continue
			}
			disp := collapseHomePrefix(s, homeDir)
			if seen[disp] {
				continue
			}
			seen[disp] = true
			candidates = append(candidates, disp)
		}
		return candidates, ""
	}

	expanded := expandHomePrefix(raw, homeDir)
	hasTrailingSlash := strings.HasSuffix(raw, "/") || strings.HasSuffix(raw, string(filepath.Separator))

	var searchDir, prefix string
	if hasTrailingSlash {
		searchDir = filepath.Clean(expanded)
		prefix = ""
	} else if raw == "~" {
		searchDir = homeDir
		prefix = ""
	} else if sepIdx := strings.LastIndexAny(expanded, "/\\"); sepIdx >= 0 {
		dirPart := expanded[:sepIdx]
		if dirPart == "" {
			dirPart = string(filepath.Separator)
		}
		searchDir = filepath.Clean(dirPart)
		prefix = expanded[sepIdx+1:]
	} else {
		searchDir = "."
		prefix = expanded
	}

	entries, err := os.ReadDir(searchDir)
	if err != nil {
		return nil, ""
	}

	lowerPrefix := strings.ToLower(prefix)
	showHidden := strings.HasPrefix(prefix, ".")
	var matched []string
	for _, ent := range entries {
		name := ent.Name()
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		isDir := ent.IsDir()
		if !isDir && ent.Type()&os.ModeSymlink != 0 {
			if fi, serr := os.Stat(filepath.Join(searchDir, name)); serr == nil && fi.IsDir() {
				isDir = true
			}
		}
		if !isDir {
			continue
		}
		if lowerPrefix != "" && !strings.HasPrefix(strings.ToLower(name), lowerPrefix) {
			continue
		}
		full := filepath.Join(searchDir, name)
		if useTilde {
			matched = append(matched, collapseHomePrefix(full, homeDir))
		} else {
			matched = append(matched, full)
		}
	}
	sort.Slice(matched, func(i, j int) bool {
		return strings.ToLower(matched[i]) < strings.ToLower(matched[j])
	})
	if len(matched) > limit {
		matched = matched[:limit]
	}

	if len(matched) > 0 {
		first := matched[0]
		if len(first) > len(raw) && strings.HasPrefix(strings.ToLower(first), strings.ToLower(raw)) {
			inlineSuffix = first[len(raw):]
		}
	}
	return matched, inlineSuffix
}

// ApplyPathCompletion formats a selected directory candidate into the input field, optionally
// appending "/" so pressing Tab immediately drills down into subdirectories.
func ApplyPathCompletion(candidate string, addTrailingSlash bool) string {
	s := strings.TrimSpace(candidate)
	if s == "" {
		return ""
	}
	if addTrailingSlash && !strings.HasSuffix(s, "/") {
		return s + "/"
	}
	return s
}
