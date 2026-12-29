package tui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/ptyhost"
	"github.com/wanyakun/hive/internal/store"
	"github.com/wanyakun/hive/internal/worktree"
)

func normalizeProjectDir(dir string) string {
	s := strings.TrimSpace(dir)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "~/") || s == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			if s == "~" {
				s = home
			} else {
				s = filepath.Join(home, s[2:])
			}
		}
	}
	if norm, err := worktree.NormalizePath(s); err == nil && norm != "" {
		return norm
	}
	if abs, err := filepath.Abs(s); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(s)
}

func isLinkedWorktreeDir(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	return worktree.DetectProjectLinkedWorktreesFast(dir).HasWorktrees()
}

// LoadSavedProjects reads user-pinned project directories from <HIVE_HOME>/ui-prefs.json (0 forced Worktree).
func LoadSavedProjects() []string {
	m := readUIPrefsMap()
	rawList, ok := m["projects"].([]any)
	if !ok {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	for _, item := range rawList {
		d, ok := item.(string)
		if !ok {
			continue
		}
		nd := normalizeProjectDir(d)
		if nd == "" || seen[nd] {
			continue
		}
		seen[nd] = true
		out = append(out, nd)
	}
	return out
}

func writeSavedProjects(dirs []string) error {
	m := readUIPrefsMap()
	m["projects"] = dirs
	return writeUIPrefsMap(m)
}

// AddProjectDir validates that dir is an existing directory (Git repo, linked worktree, or plain folder)
// and appends it to ~/.hive/projects.json without creating any Git worktree.
func AddProjectDir(dir string) (string, []string, error) {
	norm := normalizeProjectDir(dir)
	if norm == "" {
		return "", nil, fmt.Errorf("项目路径不能为空")
	}
	fi, err := os.Stat(norm)
	if err != nil {
		return "", nil, fmt.Errorf("目录不存在: %s", norm)
	}
	if !fi.IsDir() {
		return "", nil, fmt.Errorf("路径不是目录: %s", norm)
	}
	// Resolve true worktree root if inside a git tree (preserving linked worktree folder faithfully),
	// otherwise keep the plain directory as-is (zero forced git/worktree).
	if wtRoot, werr := worktree.ResolveWorktreeRoot(norm); werr == nil && wtRoot != "" {
		norm = wtRoot
	}
	cur := LoadSavedProjects()
	for _, existing := range cur {
		if existing == norm {
			return norm, cur, nil
		}
	}
	next := append(cur, norm)
	if err := writeSavedProjects(next); err != nil {
		return "", nil, err
	}
	return norm, next, nil
}

// RemoveProjectDir unpins dir from ~/.hive/projects.json without touching files on disk.
func RemoveProjectDir(dir string) ([]string, error) {
	norm := normalizeProjectDir(dir)
	cur := LoadSavedProjects()
	var next []string
	for _, existing := range cur {
		if existing != norm {
			next = append(next, existing)
		}
	}
	if err := writeSavedProjects(next); err != nil {
		return nil, err
	}
	return next, nil
}

type treeNodeKind int

const (
	nodeProject treeNodeKind = iota
	nodeSession
	nodeMemberGroup
	nodeMember
	nodeStandaloneAgent
	nodeAddMember
	nodePlan
	nodeNewSession
	nodeAddProject
)

// treeNode is a flattened row in the 3-level left sidebar tree:
// Project Directory -> Hive Session -> Team Members (Normal / Standalone / Abnormal / Retired) & Global Plan (PLAN).
type treeNode struct {
	kind             treeNodeKind
	repoRoot         string
	projectName      string
	isLinkedWorktree bool
	sessionID        string
	session          *store.Session
	groupKind        string // "abnormal" | "retired" (on nodeMemberGroup and its child nodeMember rows)
	memberCount      int    // member count for nodeMemberGroup
	memberName       string
	memberIdx        int
	member           *store.Member
	hasSharedTTY     bool
	sharedPtyID      string
	sharedDriver     string
	sharedTitle      string
	sharedWorkDir    string
	sharedUpdatedAt  int64
	leaseOwner       string
	hasWriteLock     bool
	multiLeaseTag    string
	planGoal         string
	sessionCount     int
	activeCount      int
	unreadCount      int
	expanded         bool
}

func (n treeNode) stableKey() string {
	switch n.kind {
	case nodeProject:
		return "proj:" + n.repoRoot
	case nodeSession:
		return "sess:" + n.sessionID
	case nodeMemberGroup:
		return "mgrp:" + n.sessionID + ":" + n.groupKind
	case nodeMember:
		return "mem:" + n.sessionID + ":" + n.memberName
	case nodeStandaloneAgent:
		return "spty:" + n.sessionID + ":" + n.sharedPtyID
	case nodeAddMember:
		return "addmem:" + n.sessionID
	case nodePlan:
		return "plan:" + n.sessionID
	case nodeNewSession:
		return "newsess:" + n.repoRoot
	case nodeAddProject:
		return "addproj"
	default:
		return ""
	}
}

type projectGroup struct {
	repoRoot    string
	name        string
	sessions    []store.Session
	activeCount int
	latestTS    int64
	isCurrent   bool
}

// BuildWorkspaceTreeNodes builds the deterministic flattened 3-level collapsible tree nodes,
// partitioning each expanded Session's members into Normal -> Abnormal (default expanded) -> Retired (default collapsed).
func BuildWorkspaceTreeNodes(
	savedProjects []string,
	currentRepoRoot string,
	sessions []store.Session,
	statuses map[string]store.SessionStatus,
	expandedProjects map[string]bool,
	expandedSessions map[string]bool,
	collapsedAbnormal map[string]bool,
	expandedRetired map[string]bool,
) []treeNode {
	normCurrent := normalizeProjectDir(currentRepoRoot)
	groupsByRoot := make(map[string]*projectGroup)
	ensureGroup := func(root string) *projectGroup {
		nr := normalizeProjectDir(root)
		if nr == "" {
			nr = "(未指定目录)"
		}
		if g, ok := groupsByRoot[nr]; ok {
			return g
		}
		name := filepath.Base(nr)
		if name == "" || name == "." || name == "/" {
			name = nr
		}
		g := &projectGroup{
			repoRoot:  nr,
			name:      name,
			isCurrent: normCurrent != "" && nr == normCurrent,
		}
		groupsByRoot[nr] = g
		return g
	}

	if normCurrent != "" {
		ensureGroup(normCurrent)
	}
	for _, p := range savedProjects {
		if strings.TrimSpace(p) != "" {
			ensureGroup(p)
		}
	}
	for _, s := range sessions {
		g := ensureGroup(s.RepoRoot)
		g.sessions = append(g.sessions, s)
		if s.Status == "active" {
			g.activeCount++
		}
		if s.UpdatedAt > g.latestTS {
			g.latestTS = s.UpdatedAt
		}
	}

	groups := make([]*projectGroup, 0, len(groupsByRoot))
	for _, g := range groupsByRoot {
		sort.Slice(g.sessions, func(i, j int) bool {
			ai := g.sessions[i].Status == "active"
			aj := g.sessions[j].Status == "active"
			if ai != aj {
				return ai
			}
			if g.sessions[i].UpdatedAt != g.sessions[j].UpdatedAt {
				return g.sessions[i].UpdatedAt > g.sessions[j].UpdatedAt
			}
			return g.sessions[i].Name < g.sessions[j].Name
		})
		groups = append(groups, g)
	}
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].isCurrent != groups[j].isCurrent {
			return groups[i].isCurrent
		}
		if (groups[i].activeCount > 0) != (groups[j].activeCount > 0) {
			return groups[i].activeCount > 0
		}
		if groups[i].latestTS != groups[j].latestTS {
			return groups[i].latestTS > groups[j].latestTS
		}
		return strings.ToLower(groups[i].name) < strings.ToLower(groups[j].name)
	})

	sharedByAgentKey := make(map[string]ptyhost.SharedPtyRegistryEntry)
	standaloneBySession := make(map[string][]ptyhost.SharedPtyRegistryEntry)
	if paths, perr := config.ResolveHomePaths(); perr == nil {
		for _, e := range ptyhost.LoadLiveSharedRegistry(paths.Root) {
			if strings.HasPrefix(e.LogicalKey, "agent:") {
				sharedByAgentKey[e.LogicalKey] = e
			} else if strings.HasPrefix(e.LogicalKey, "standalone:") && strings.TrimSpace(e.SessionID) != "" {
				standaloneBySession[e.SessionID] = append(standaloneBySession[e.SessionID], e)
			}
		}
	}

	var nodes []treeNode
	for _, g := range groups {
		pExp := expandedProjects[g.repoRoot]
		nodes = append(nodes, treeNode{
			kind:             nodeProject,
			repoRoot:         g.repoRoot,
			projectName:      g.name,
			isLinkedWorktree: isLinkedWorktreeDir(g.repoRoot),
			sessionCount:     len(g.sessions),
			activeCount:      g.activeCount,
			expanded:         pExp,
		})
		if !pExp {
			continue
		}
		for i := range g.sessions {
			sess := g.sessions[i]
			sessCopy := sess
			sExp := expandedSessions[sess.ID]
			st, hasStatus := statuses[sess.ID]
			sessUnread := 0
			if hasStatus {
				latest := st.Session.LatestSeq
				if sess.LatestSeq > latest {
					latest = sess.LatestSeq
				}
				for _, m := range st.Members {
					if isRetiredMember(m) {
						continue
					}
					if latest > m.LastReadSeq {
						sessUnread += latest - m.LastReadSeq
					}
				}
			}
			sessLeaseTag := ""
			if hasStatus && len(st.Leases) > 1 {
				var held []string
				for _, l := range st.Leases {
					if strings.TrimSpace(l.OwnerMember) != "" && l.Status != "released" {
						held = append(held, resolveLeaseRepoName(l, st.Session)+":@"+l.OwnerMember)
					}
				}
				if len(held) > 0 {
					sessLeaseTag = " 🔒" + strings.Join(held, ",")
				} else {
					sessLeaseTag = fmt.Sprintf(" 🔓多仓(%d)", len(st.Leases))
				}
			}
			nodes = append(nodes, treeNode{
				kind:          nodeSession,
				repoRoot:      g.repoRoot,
				projectName:   g.name,
				sessionID:     sess.ID,
				session:       &sessCopy,
				leaseOwner:    sess.LockOwner,
				multiLeaseTag: sessLeaseTag,
				unreadCount:   sessUnread,
				expanded:      sExp,
			})
			if !sExp {
				continue
			}

			leaseOwner := sess.LockOwner
			if hasStatus && st.Lease.OwnerMember != "" {
				leaseOwner = st.Lease.OwnerMember
			}
			if hasStatus {
				latest := st.Session.LatestSeq
				if sess.LatestSeq > latest {
					latest = sess.LatestSeq
				}
				type indexedMember struct {
					idx int
					mem store.Member
				}
				var normalMems, abnormalMems, retiredMems []indexedMember
				for mi := range st.Members {
					im := indexedMember{idx: mi, mem: st.Members[mi]}
					switch memberDisplayTier(im.mem) {
					case tierAbnormal:
						abnormalMems = append(abnormalMems, im)
					case tierRetired:
						retiredMems = append(retiredMems, im)
					default:
						normalMems = append(normalMems, im)
					}
				}
				sort.SliceStable(normalMems, func(i, j int) bool {
					return memberDisplayLess(normalMems[i].mem, normalMems[j].mem)
				})
				sort.SliceStable(abnormalMems, func(i, j int) bool {
					return memberDisplayLess(abnormalMems[i].mem, abnormalMems[j].mem)
				})
				sort.SliceStable(retiredMems, func(i, j int) bool {
					return memberDisplayLess(retiredMems[i].mem, retiredMems[j].mem)
				})

				appendMemberNode := func(im indexedMember, groupKind string) {
					memCopy := im.mem
					memUnread := 0
					if !isRetiredMember(memCopy) && latest > memCopy.LastReadSeq {
						memUnread = latest - memCopy.LastReadSeq
					}
					_, sharedLive := sharedByAgentKey[ptyhost.AgentLogicalKey(sess.ID, memCopy.Name)]
					nodes = append(nodes, treeNode{
						kind:         nodeMember,
						repoRoot:     g.repoRoot,
						projectName:  g.name,
						sessionID:    sess.ID,
						session:      &sessCopy,
						groupKind:    groupKind,
						memberName:   memCopy.Name,
						memberIdx:    im.idx,
						member:       &memCopy,
						hasSharedTTY: sharedLive,
						leaseOwner:   leaseOwner,
						hasWriteLock: memberHasAnyWriteLock(st, memCopy.Name),
						unreadCount:  memUnread,
					})
				}

				// 1. Normal active members
				for _, im := range normalMems {
					appendMemberNode(im, "")
				}

				// 1-b. Standalone shared Agent CLI tabs created under this Hive Session (e.g. from Desktop `+`)
				for _, sp := range standaloneBySession[sess.ID] {
					title := strings.TrimSpace(sp.Title)
					if title == "" {
						title = strings.TrimSpace(sp.Driver)
					}
					if title == "" {
						title = "Agent"
					}
					wd := strings.TrimSpace(sp.WorkDir)
					if wd == "" {
						wd = sess.RepoRoot
					}
					nodes = append(nodes, treeNode{
						kind:            nodeStandaloneAgent,
						repoRoot:        g.repoRoot,
						projectName:     g.name,
						sessionID:       sess.ID,
						session:         &sessCopy,
						hasSharedTTY:    true,
						sharedPtyID:     sp.PtyID,
						sharedDriver:    sp.Driver,
						sharedTitle:     title,
						sharedWorkDir:   wd,
						sharedUpdatedAt: sp.UpdatedAt,
					})
				}

				// 2. Abnormal members group (default expanded unless collapsedAbnormal[sess.ID])
				if len(abnormalMems) > 0 {
					abnExpanded := !collapsedAbnormal[sess.ID]
					nodes = append(nodes, treeNode{
						kind:        nodeMemberGroup,
						repoRoot:    g.repoRoot,
						projectName: g.name,
						sessionID:   sess.ID,
						session:     &sessCopy,
						groupKind:   "abnormal",
						memberCount: len(abnormalMems),
						expanded:    abnExpanded,
					})
					if abnExpanded {
						for _, im := range abnormalMems {
							appendMemberNode(im, "abnormal")
						}
					}
				}

				// 3. Retired members group (default collapsed unless expandedRetired[sess.ID])
				if len(retiredMems) > 0 {
					retExpanded := expandedRetired[sess.ID]
					nodes = append(nodes, treeNode{
						kind:        nodeMemberGroup,
						repoRoot:    g.repoRoot,
						projectName: g.name,
						sessionID:   sess.ID,
						session:     &sessCopy,
						groupKind:   "retired",
						memberCount: len(retiredMems),
						expanded:    retExpanded,
					})
					if retExpanded {
						for _, im := range retiredMems {
							appendMemberNode(im, "retired")
						}
					}
				}
			}
			nodes = append(nodes, treeNode{
				kind:        nodeAddMember,
				repoRoot:    g.repoRoot,
				projectName: g.name,
				sessionID:   sess.ID,
				session:     &sessCopy,
			})

			var planGoal string
			planRaw := sess.PlanJSON
			if hasStatus && st.Session.PlanJSON != "" {
				planRaw = st.Session.PlanJSON
			}
			if strings.TrimSpace(planRaw) != "" && planRaw != "{}" {
				var spec store.PlanSpec
				if err := json.Unmarshal([]byte(planRaw), &spec); err == nil {
					planGoal = spec.GoalTitle
				}
			}
			nodes = append(nodes, treeNode{
				kind:        nodePlan,
				repoRoot:    g.repoRoot,
				projectName: g.name,
				sessionID:   sess.ID,
				session:     &sessCopy,
				planGoal:    planGoal,
			})
		}
		nodes = append(nodes, treeNode{
			kind:        nodeNewSession,
			repoRoot:    g.repoRoot,
			projectName: g.name,
		})
	}

	return nodes
}
