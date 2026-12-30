package tui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/wanyakun/hive/internal/bootstrap"
	"github.com/wanyakun/hive/internal/cockpit"
	"github.com/wanyakun/hive/internal/daemon"
	"github.com/wanyakun/hive/internal/fsview"
	"github.com/wanyakun/hive/internal/store"
	"github.com/wanyakun/hive/internal/worktree"
)

type sessionStatusCachedMsg struct {
	sessionID string
	status    store.SessionStatus
	err       error
}

type fileTreeLoadedMsg struct {
	root string
	tree *fsview.Tree
	err  error
}

type filePreviewLoadedMsg struct {
	root        string
	relPath     string
	mode        string // "file" | "diff"
	focusCenter bool
	preview     *fsview.FilePreview
	err         error
}

type projectsUpdatedMsg struct {
	projects []string
	addedDir string
	notice   string
	err      error
}

func (m *BoardModel) initWorkspaceDefaults() {
	if m.expandedProjects == nil {
		m.expandedProjects = make(map[string]bool)
	}
	if m.expandedSessions == nil {
		m.expandedSessions = make(map[string]bool)
	}
	if m.collapsedAbnormal == nil {
		m.collapsedAbnormal = make(map[string]bool)
	}
	if m.expandedRetired == nil {
		m.expandedRetired = make(map[string]bool)
	}
	if m.sessionStatuses == nil {
		m.sessionStatuses = make(map[string]store.SessionStatus)
	}
	if m.opts.WorkspaceMode {
		m.savedProjects = LoadSavedProjects()
		m.themeID = LoadSavedTheme()
		ApplyTheme(m.themeID)
		if root := normalizeProjectDir(m.opts.RepoRoot); root != "" {
			m.expandedProjects[root] = true
		}
		if m.sessionID != "" {
			m.expandedSessions[m.sessionID] = true
		}
		m.mode = viewSession
		m.showAllRepos = true
	} else {
		m.themeID = ActiveTheme().ID
	}
}

func (m *BoardModel) workspaceTreeNodes() []treeNode {
	return BuildWorkspaceTreeNodes(
		m.savedProjects,
		m.opts.RepoRoot,
		m.sessions,
		m.sessionStatuses,
		m.expandedProjects,
		m.expandedSessions,
		m.collapsedAbnormal,
		m.expandedRetired,
	)
}

func (m *BoardModel) toggleMemberGroup(sessionID, groupKind string) {
	if strings.TrimSpace(sessionID) == "" {
		return
	}
	if groupKind == "abnormal" {
		m.collapsedAbnormal[sessionID] = !m.collapsedAbnormal[sessionID]
		return
	}
	if groupKind == "retired" {
		m.expandedRetired[sessionID] = !m.expandedRetired[sessionID]
	}
}

func (m *BoardModel) setMemberGroupExpanded(sessionID, groupKind string, expanded bool) {
	if strings.TrimSpace(sessionID) == "" {
		return
	}
	if groupKind == "abnormal" {
		m.collapsedAbnormal[sessionID] = !expanded
		return
	}
	if groupKind == "retired" {
		m.expandedRetired[sessionID] = expanded
	}
}

func (m *BoardModel) reanchorSelectedMember(wasPlan, wasAdd bool, prevMemberName string) {
	switch {
	case wasPlan:
		m.selectedMember = len(m.status.Members) + 1
	case wasAdd:
		m.selectedMember = len(m.status.Members)
	case prevMemberName != "":
		found := -1
		for i := range m.status.Members {
			if m.status.Members[i].Name == prevMemberName {
				found = i
				break
			}
		}
		if found >= 0 {
			m.selectedMember = found
		} else if m.selectedMember >= len(m.status.Members) {
			m.selectedMember = maxInt(0, len(m.status.Members)-1)
		}
	default:
		if m.selectedMember > len(m.status.Members)+1 {
			m.selectedMember = maxInt(0, len(m.status.Members)-1)
		}
	}
}

func (m *BoardModel) selectedTreeNode() *treeNode {
	if !m.opts.WorkspaceMode {
		return nil
	}
	nodes := m.workspaceTreeNodes()
	if len(nodes) == 0 {
		return nil
	}
	if m.treeIdx < 0 {
		m.treeIdx = 0
	}
	if m.treeIdx >= len(nodes) {
		m.treeIdx = len(nodes) - 1
	}
	cp := nodes[m.treeIdx]
	return &cp
}

func (m *BoardModel) selectTreeNodeByKey(key string) bool {
	if key == "" {
		return false
	}
	nodes := m.workspaceTreeNodes()
	for i, n := range nodes {
		if n.stableKey() == key {
			m.treeIdx = i
			return true
		}
	}
	return false
}

func (m *BoardModel) syncTreeCursorToActiveSelection() {
	if !m.opts.WorkspaceMode {
		return
	}
	if m.sessionID != "" {
		if m.isPlanSelected() && m.selectTreeNodeByKey("plan:"+m.sessionID) {
			return
		}
		if m.isAddMemberSelected() && m.selectTreeNodeByKey("addmem:"+m.sessionID) {
			return
		}
		if cur := m.currentMember(); cur != nil && m.selectTreeNodeByKey("mem:"+m.sessionID+":"+cur.Name) {
			return
		}
		if m.selectTreeNodeByKey("sess:"+m.sessionID) {
			return
		}
	}
	nodes := m.workspaceTreeNodes()
	if m.treeIdx >= len(nodes) {
		m.treeIdx = maxInt(0, len(nodes)-1)
	}
}

func (m *BoardModel) activeProjectRoot() string {
	if node := m.selectedTreeNode(); node != nil && node.repoRoot != "" {
		return node.repoRoot
	}
	return m.effectiveRepoRoot()
}

// activeWorkspaceDir returns the real directory of the currently focused member/session/project
// (faithfully preserving external or managed Linked Worktree directories).
func (m *BoardModel) activeWorkspaceDir() string {
	if cur := m.currentMember(); cur != nil && strings.TrimSpace(cur.WorktreePath) != "" {
		return cur.WorktreePath
	}
	if node := m.selectedTreeNode(); node != nil {
		if node.member != nil && strings.TrimSpace(node.member.WorktreePath) != "" {
			return node.member.WorktreePath
		}
		if node.session != nil && strings.TrimSpace(node.session.RepoRoot) != "" {
			return node.session.RepoRoot
		}
		if strings.TrimSpace(node.repoRoot) != "" {
			return node.repoRoot
		}
	}
	if strings.TrimSpace(m.status.Session.RepoRoot) != "" {
		return m.status.Session.RepoRoot
	}
	return m.effectiveRepoRoot()
}

func (m *BoardModel) nextAvailableSessionNameForRepo(repoRoot string) string {
	base := ""
	isDifferentProject := strings.TrimSpace(repoRoot) != "" &&
		normalizeProjectDir(repoRoot) != normalizeProjectDir(m.effectiveRepoRoot())
	if !isDifferentProject && strings.TrimSpace(m.opts.DefaultName) != "" {
		base = strings.TrimSpace(m.opts.DefaultName)
	}
	if base == "" && strings.TrimSpace(repoRoot) != "" {
		base = worktree.DefaultSessionName(repoRoot)
	}
	if base == "" {
		base = strings.TrimSpace(m.opts.DefaultName)
	}
	if base == "" {
		base = "hive-session"
	}

	normRepo := normalizeProjectDir(repoRoot)
	used := map[string]bool{}
	for _, s := range m.sessions {
		if s.Status == "active" && (normRepo == "" || s.RepoRoot == "" || normalizeProjectDir(s.RepoRoot) == normRepo) {
			used[s.Name] = true
		}
	}
	if m.status.Session.ID != "" && m.status.Session.Status == "active" &&
		(normRepo == "" || m.status.Session.RepoRoot == "" || normalizeProjectDir(m.status.Session.RepoRoot) == normRepo) {
		used[m.status.Session.Name] = true
	}

	if !used[base] {
		return base
	}
	for i := 2; i < 1000; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if !used[cand] {
			return cand
		}
	}
	return fmt.Sprintf("%s-%d", base, time.Now().Unix()%10000)
}

func (m *BoardModel) createSessionForRepoCmd(repoRoot, name, coordDriver, coordModel string, openCoord bool) tea.Cmd {
	return m.createSessionWithOptionsCmd(repoRoot, name, "", "", "", coordDriver, coordModel, openCoord)
}

func (m *BoardModel) createSessionWithOptionsCmd(repoRoot, name, mode, governance, template, coordDriver, coordModel string, openCoord bool) tea.Cmd {
	targetRepo := strings.TrimSpace(repoRoot)
	if targetRepo == "" {
		targetRepo = m.effectiveRepoRoot()
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		var res store.CreateSessionResult
		err := m.client.Call(ctx, "session.create", daemon.CreateSessionParams{
			Name:        name,
			RepoRoot:    targetRepo,
			Mode:        strings.TrimSpace(mode),
			Governance:  strings.TrimSpace(governance),
			Template:    strings.TrimSpace(template),
			CoordDriver: coordDriver,
			CoordModel:  coordModel,
		}, &res)
		return sessionCreatedMsg{res: res, openCoord: openCoord, err: err}
	}
}

// switchActiveSessionInPlace performs a 0ms cross-project/cross-session switch inside the unified workspace
// without ever detaching or leaving the 3-column tmux cockpit.
func (m *BoardModel) switchActiveSessionInPlace(sid, preferredMember string) tea.Cmd {
	if strings.TrimSpace(sid) == "" {
		return nil
	}
	var cmds []tea.Cmd
	if sid != m.sessionID {
		m.sessionID = sid
		m.mode = viewSession
		m.posts = nil
		m.liveEvents = nil
		m.selectedPost = 0
		m.liveScroll = -1
		m.planScroll = 0
		m.gitScroll = 0
		m.gitFileIdx = 0
		m.boardExpanded = false
		m.inlineViewerOpen = false
		if cached, ok := m.sessionStatuses[sid]; ok {
			m.status = cached
			cp := cached.Session
			m.lastSession = &cp
		} else {
			if s := m.findSessionInList(sid); s != nil {
				cp := *s
				m.status = store.SessionStatus{Session: cp}
				m.lastSession = &cp
			}
		}
		cmds = append(cmds,
			m.loadSnapshotCmd(sid, false),
			m.startSubscriptionCmd(sid),
			m.startAutoSyncCmd(),
		)
	}

	if preferredMember != "" {
		for i, mem := range m.status.Members {
			if mem.Name == preferredMember {
				m.selectedMember = i
				break
			}
		}
		cmds = append(cmds, m.loadMemberEventsCmd(sid, preferredMember))
		cmds = append(cmds, m.loadGitContextCmd(preferredMember, m.activeTab == tabGit))
	} else {
		m.selectedMember = 0
		if cur := m.currentMember(); cur != nil {
			cmds = append(cmds, m.loadMemberEventsCmd(sid, cur.Name))
			cmds = append(cmds, m.loadGitContextCmd(cur.Name, m.activeTab == tabGit))
		} else {
			cmds = append(cmds, m.loadGitContextForDirCmd("", m.activeWorkspaceDir(), m.activeTab == tabGit))
		}
	}
	cmds = append(cmds, m.reloadFileTreeCmd())
	if c := m.publishCockpitFocusCmd(); c != nil {
		cmds = append(cmds, c)
	}
	m.syncTreeCursorToActiveSelection()
	return tea.Batch(cmds...)
}

func (m *BoardModel) fetchSessionStatusCmd(sid string) tea.Cmd {
	if strings.TrimSpace(sid) == "" {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		var st store.SessionStatus
		err := m.client.Call(ctx, "session.status", daemon.SessionIDParams{SessionID: sid}, &st)
		return sessionStatusCachedMsg{sessionID: sid, status: st, err: err}
	}
}

func (m *BoardModel) toggleSessionExpandedCmd(sid string) tea.Cmd {
	if strings.TrimSpace(sid) == "" {
		return nil
	}
	next := !m.expandedSessions[sid]
	m.expandedSessions[sid] = next
	if next {
		if _, ok := m.sessionStatuses[sid]; !ok {
			return m.fetchSessionStatusCmd(sid)
		}
	}
	return nil
}

// onTreeCursorChanged synchronizes active session, member, events, real Git context, file tree, and
// cross-pane tmux focus immediately whenever the user moves ↑/↓ across the 3-level sidebar tree.
func (m *BoardModel) onTreeCursorChanged() tea.Cmd {
	node := m.selectedTreeNode()
	if node == nil {
		return nil
	}
	var cmds []tea.Cmd

	switch node.kind {
	case nodeProject, nodeNewSession:
		if node.repoRoot != "" {
			cmds = append(cmds, m.loadGitContextForDirCmd("", node.repoRoot, m.activeTab == tabGit))
			cmds = append(cmds, m.loadFileTreeForDirCmd(node.repoRoot))
		}
		if c := m.publishCockpitFocusCmd(); c != nil {
			cmds = append(cmds, c)
		}
		return tea.Batch(cmds...)

	case nodeAddProject:
		return nil

	case nodeSession, nodeMemberGroup:
		if node.sessionID != "" && node.sessionID != m.sessionID {
			return m.switchActiveSessionInPlace(node.sessionID, "")
		}
		if c := m.publishCockpitFocusCmd(); c != nil {
			cmds = append(cmds, c)
		}
		return tea.Batch(cmds...)

	case nodeMember:
		if node.sessionID != "" && node.sessionID != m.sessionID {
			return m.switchActiveSessionInPlace(node.sessionID, node.memberName)
		}
		if m.selectedMember != node.memberIdx {
			m.selectedMember = node.memberIdx
			m.liveScroll = -1
			m.planScroll = 0
			m.gitScroll = 0
			m.gitFileIdx = 0
		}
		cmds = append(cmds,
			m.loadMemberEventsCmd(m.sessionID, node.memberName),
			m.loadGitContextCmd(node.memberName, m.activeTab == tabGit),
			m.reloadFileTreeCmd(),
		)
		if c := m.publishCockpitFocusCmd(); c != nil {
			cmds = append(cmds, c)
		}
		return tea.Batch(cmds...)

	case nodeAddMember:
		if node.sessionID != "" && node.sessionID != m.sessionID {
			cmds = append(cmds, m.switchActiveSessionInPlace(node.sessionID, ""))
		}
		m.selectedMember = len(m.status.Members)
		if !m.hasSimplifiedRightTabs() {
			m.activeTab = tabLive
		}
		m.boardExpanded = false
		if c := m.publishCockpitFocusCmd(); c != nil {
			cmds = append(cmds, c)
		}
		return tea.Batch(cmds...)

	case nodePlan:
		if node.sessionID != "" && node.sessionID != m.sessionID {
			cmds = append(cmds, m.switchActiveSessionInPlace(node.sessionID, ""))
		}
		m.selectPlanEntry()
		if c := m.publishCockpitFocusCmd(); c != nil {
			cmds = append(cmds, c)
		}
		return tea.Batch(cmds...)

	case nodeStandaloneAgent:
		if node.sessionID != "" && node.sessionID != m.sessionID {
			cmds = append(cmds, m.switchActiveSessionInPlace(node.sessionID, ""))
		}
		if c := m.publishCockpitFocusCmd(); c != nil {
			cmds = append(cmds, c)
		}
		if m.isCockpitLeft() && strings.TrimSpace(node.sharedPtyID) != "" && m.centerMode != "file" && m.centerMode != "diff" {
			tmuxSess := m.cockpitTmuxSession()
			pid := node.sharedPtyID
			wd := node.sharedWorkDir
			title := node.sharedTitle
			cmds = append(cmds, func() tea.Msg {
				_, _ = cockpit.SyncStandalonePTYInWorkspace("", tmuxSess, pid, wd, title)
				return nil
			})
		}
		return tea.Batch(cmds...)
	}
	return nil
}

func (m *BoardModel) handleWorkspaceTreeKey(msg tea.KeyMsg) (bool, tea.Cmd) {
	if !m.opts.WorkspaceMode || (m.focusPane != focusLeft && !m.isCockpitLeft()) {
		return false, nil
	}
	nodes := m.workspaceTreeNodes()
	if len(nodes) == 0 {
		return false, nil
	}
	if m.treeIdx >= len(nodes) {
		m.treeIdx = len(nodes) - 1
	}
	curNode := nodes[m.treeIdx]

	switch msg.String() {
	case "up", "k":
		if m.treeIdx > 0 {
			m.treeIdx--
			m.treeCursorInitialized = true
			return true, m.onTreeCursorChanged()
		}
		return true, nil

	case "down", "j":
		if m.treeIdx < len(nodes)-1 {
			m.treeIdx++
			m.treeCursorInitialized = true
			return true, m.onTreeCursorChanged()
		}
		return true, nil

	case "right", "l":
		switch curNode.kind {
		case nodeProject:
			if !m.expandedProjects[curNode.repoRoot] {
				m.expandedProjects[curNode.repoRoot] = true
				return true, nil
			}
			if !m.isCockpitLeft() && m.treeIdx+1 < len(nodes) {
				m.treeIdx++
				m.treeCursorInitialized = true
				return true, m.onTreeCursorChanged()
			}
			return true, nil
		case nodeSession:
			if !m.expandedSessions[curNode.sessionID] {
				m.expandedSessions[curNode.sessionID] = true
				if _, ok := m.sessionStatuses[curNode.sessionID]; !ok {
					return true, m.fetchSessionStatusCmd(curNode.sessionID)
				}
				return true, nil
			}
			if !m.isCockpitLeft() && m.treeIdx+1 < len(nodes) {
				m.treeIdx++
				m.treeCursorInitialized = true
				return true, m.onTreeCursorChanged()
			}
			return true, nil
		case nodeMemberGroup:
			if !curNode.expanded {
				m.setMemberGroupExpanded(curNode.sessionID, curNode.groupKind, true)
				return true, nil
			}
			if !m.isCockpitLeft() && m.treeIdx+1 < len(nodes) {
				m.treeIdx++
				m.treeCursorInitialized = true
				return true, m.onTreeCursorChanged()
			}
			return true, nil
		default:
			if m.isCockpitLeft() {
				// Bare → never jumps into center native CLI; use Shift+←/→ or F1-F3 symmetrically.
				return true, nil
			}
			m.focusPane = focusRight
			return true, nil
		}

	case "left", "h":
		switch curNode.kind {
		case nodeProject:
			if m.expandedProjects[curNode.repoRoot] {
				m.expandedProjects[curNode.repoRoot] = false
				return true, nil
			}
			return true, nil
		case nodeSession:
			if m.expandedSessions[curNode.sessionID] {
				m.expandedSessions[curNode.sessionID] = false
				return true, nil
			}
			m.selectTreeNodeByKey("proj:" + curNode.repoRoot)
			return true, m.onTreeCursorChanged()
		case nodeMemberGroup:
			if curNode.expanded {
				m.setMemberGroupExpanded(curNode.sessionID, curNode.groupKind, false)
				return true, nil
			}
			m.selectTreeNodeByKey("sess:" + curNode.sessionID)
			return true, m.onTreeCursorChanged()
		case nodeNewSession:
			m.selectTreeNodeByKey("proj:" + curNode.repoRoot)
			return true, m.onTreeCursorChanged()
		case nodeMember:
			if curNode.groupKind != "" {
				m.selectTreeNodeByKey("mgrp:" + curNode.sessionID + ":" + curNode.groupKind)
				return true, m.onTreeCursorChanged()
			}
			m.selectTreeNodeByKey("sess:" + curNode.sessionID)
			return true, m.onTreeCursorChanged()
		case nodeAddMember, nodePlan, nodeStandaloneAgent:
			m.selectTreeNodeByKey("sess:" + curNode.sessionID)
			return true, m.onTreeCursorChanged()
		}
		return true, nil

	case "enter":
		switch curNode.kind {
		case nodeProject:
			m.expandedProjects[curNode.repoRoot] = !m.expandedProjects[curNode.repoRoot]
			return true, nil
		case nodeSession:
			if !m.expandedSessions[curNode.sessionID] {
				m.expandedSessions[curNode.sessionID] = true
				cmds := []tea.Cmd{m.switchActiveSessionInPlace(curNode.sessionID, "")}
				if _, ok := m.sessionStatuses[curNode.sessionID]; !ok {
					cmds = append(cmds, m.fetchSessionStatusCmd(curNode.sessionID))
				}
				return true, tea.Batch(cmds...)
			}
			// Already expanded: jump into its @coord or open session menu.
			if m.selectTreeNodeByKey("mem:" + curNode.sessionID + ":coord") {
				return true, m.onTreeCursorChanged()
			}
			m.openSessionMenuModal(curNode)
			return true, nil
		case nodeMemberGroup:
			m.toggleMemberGroup(curNode.sessionID, curNode.groupKind)
			return true, nil
		case nodeMember:
			if curNode.sessionID != m.sessionID {
				m.switchActiveSessionInPlace(curNode.sessionID, curNode.memberName)
			}
			if curNode.member != nil && isRetiredMember(*curNode.member) {
				m.openMemberMenuModal()
				return true, nil
			}
			if m.isCockpitLeft() && curNode.member != nil {
				m.centerMode = "agent"
				return true, m.openMemberWithLayoutCmd(*curNode.member, bootstrap.LayoutSplit, false)
			}
			m.openMemberMenuModal()
			return true, nil
		case nodeStandaloneAgent:
			if curNode.sessionID != "" && curNode.sessionID != m.sessionID {
				m.switchActiveSessionInPlace(curNode.sessionID, "")
			}
			if m.isCockpitLeft() && strings.TrimSpace(curNode.sharedPtyID) != "" {
				m.centerMode = "agent"
				exe, err := os.Executable()
				if err != nil {
					exe = "hive"
				}
				tmuxSess := m.cockpitTmuxSession()
				ptyID := curNode.sharedPtyID
				workDir := curNode.sharedWorkDir
				title := curNode.sharedTitle
				m.setNotice("正在中列同屏接入共享会话: "+title, false)
				return true, func() tea.Msg {
					_, aerr := cockpit.ActivateStandalonePTYInWorkspace(exe, tmuxSess, ptyID, workDir, title)
					return actionResultMsg{err: aerr}
				}
			}
			return true, nil
		case nodeAddMember:
			if curNode.sessionID != "" && curNode.sessionID != m.sessionID {
				m.switchActiveSessionInPlace(curNode.sessionID, "")
			}
			return true, m.openAddWorkerAction()
		case nodePlan:
			if curNode.sessionID != "" && curNode.sessionID != m.sessionID {
				m.switchActiveSessionInPlace(curNode.sessionID, "")
			}
			m.openEditPlanModal()
			return true, nil
		case nodeNewSession:
			return true, m.openLaunchpadAction(curNode.repoRoot)
		case nodeAddProject:
			return true, m.openAddProjectAction()
		}
		return true, nil

	case " ", ".":
		switch curNode.kind {
		case nodeMemberGroup:
			m.toggleMemberGroup(curNode.sessionID, curNode.groupKind)
		case nodeMember:
			if curNode.sessionID != "" && curNode.sessionID != m.sessionID {
				m.switchActiveSessionInPlace(curNode.sessionID, curNode.memberName)
			}
			m.openMemberMenuModal()
		case nodeSession:
			m.openSessionMenuModal(curNode)
		case nodeProject:
			m.openProjectMenuModal(curNode)
		}
		return true, nil

	case "n":
		if curNode.kind == nodeProject || curNode.kind == nodeNewSession || curNode.kind == nodeAddProject {
			targetRepo := curNode.repoRoot
			if targetRepo == "" {
				targetRepo = m.activeProjectRoot()
			}
			return true, m.openLaunchpadAction(targetRepo)
		}
		if m.sessionID != "" {
			return true, m.openAddWorkerAction()
		}
		return true, m.openLaunchpadAction(m.activeProjectRoot())

	case "N":
		return true, m.openLaunchpadAction(m.activeProjectRoot())

	case "d", "x":
		if curNode.kind == nodeProject && curNode.repoRoot != "" {
			return true, m.openConfirmDeleteProjectModal(curNode.repoRoot)
		}
		if curNode.kind == nodeSession && curNode.session != nil {
			m.confirmDel = &deleteTarget{kind: "session", id: curNode.sessionID, name: curNode.session.Name}
			return true, nil
		}
		if curNode.kind == nodeMember && curNode.member != nil && curNode.member.Role != "coordinator" {
			m.confirmDel = &deleteTarget{kind: "worker", id: curNode.sessionID, name: curNode.memberName}
			return true, nil
		}
		return false, nil
	}
	return false, nil
}

// Shell terminal activation in center column rooted at current member's real worktree directory.
func (m *BoardModel) activateShellInCenterCmd() tea.Cmd {
	workDir := m.activeWorkspaceDir()
	memberName := ""
	if cur := m.currentMember(); cur != nil {
		memberName = cur.Name
	}
	return m.activateShellForDirCmd(workDir, memberName)
}

func (m *BoardModel) activateShellForDirCmd(workDir, memberName string) tea.Cmd {
	if strings.TrimSpace(workDir) == "" {
		if cwd, err := os.Getwd(); err == nil {
			workDir = cwd
		}
	}
	m.centerMode = "shell"
	if m.isCockpitLeft() || m.isCockpitRight() || m.isCockpitCenter() {
		tmuxSess := m.cockpitTmuxSession()
		sid := m.sessionID
		st := m.buildCurrentFocusState()
		wsMode := m.opts.WorkspaceMode
		m.setNotice(fmt.Sprintf("正在中列打开交互 Shell (%s)...", filepath.Base(workDir)), false)
		return func() tea.Msg {
			if wsMode {
				_ = cockpit.WriteWorkspaceFocus(st)
			}
			_, err := cockpit.ActivateShellInWorkspace(tmuxSess, sid, workDir, memberName)
			return actionResultMsg{
				notice: fmt.Sprintf("已在中间列打开 Shell 终端（目录: %s · 按 F1 切左栏 / F3 切右栏）", workDir),
				err:    err,
			}
		}
	}
	m.setNotice(fmt.Sprintf("Shell 目录: %s（在三列工作台按 T 可直接在中列启动持久 Shell）", workDir), false)
	return nil
}

func (m *BoardModel) toggleCenterFileViewerCmd() tea.Cmd {
	// If a preview file is already loaded, jump straight to center viewer.
	if m.previewPath != "" && m.previewRoot != "" {
		mode := m.previewMode
		if mode == "" {
			mode = "file"
		}
		return m.openFilePreviewCmd(m.previewRoot, m.previewPath, mode, true)
	}
	// If git has changed files (including across multi-repo sub-repositories), preview the selected changed file's diff immediately!
	if flatFiles := flattenGitChangedFiles(m.gitCtx); len(flatFiles) > 0 {
		idx := m.gitFileIdx
		if idx < 0 || idx >= len(flatFiles) {
			idx = 0
		}
		return m.openFilePreviewCmd(flatFiles[idx].WorkDir, flatFiles[idx].Path, "diff", true)
	}
	// Otherwise switch to [4]文件 tab so user can pick a file.
	m.activeTab = tabFiles
	m.focusPane = focusRight
	m.setNotice("已切至 [4]文件树：按 Enter 在中列打开带行号语法高亮源码", false)
	return m.reloadFileTreeCmd()
}

func (m *BoardModel) openFilePreviewCmd(root, relPath, mode string, focusCenter bool) tea.Cmd {
	if strings.TrimSpace(root) == "" {
		root = m.activeWorkspaceDir()
	}
	if mode != "diff" {
		mode = "file"
	}
	m.centerMode = mode
	m.previewRoot = root
	m.previewPath = relPath
	m.previewMode = mode
	m.previewScroll = 0
	m.filePreviewErr = ""

	if m.isCockpitLeft() || m.isCockpitRight() {
		// Publish preview target to workspace_focus.json and swap _cockpit-center into the center slot!
		st := m.buildCurrentFocusState()
		wsMode := m.opts.WorkspaceMode
		tmuxSess := m.cockpitTmuxSession()
		return func() tea.Msg {
			if wsMode {
				_ = cockpit.WriteWorkspaceFocus(st)
			} else if st.SessionID != "" {
				_ = cockpit.WriteFocusState(st)
			}
			_, err := cockpit.ShowCenterViewerInWorkspace(tmuxSess, focusCenter)
			if err != nil {
				return actionResultMsg{err: err}
			}
			label := "源码高亮"
			if mode == "diff" {
				label = "红绿 Diff"
			}
			return actionResultMsg{notice: fmt.Sprintf("已在中列打开 %s (%s)", relPath, label)}
		}
	}

	// Standalone 2-col or _cockpit-center pane loads file directly.
	if !m.isCockpitCenter() {
		m.inlineViewerOpen = true
		m.focusPane = focusRight
	}
	return m.loadFilePreviewCmd(root, relPath, mode)
}

func (m *BoardModel) loadFilePreviewCmd(root, relPath, mode string) tea.Cmd {
	return func() tea.Msg {
		var (
			prev *fsview.FilePreview
			err  error
		)
		if mode == "diff" {
			prev, err = fsview.ReadFileDiff(root, relPath, fsview.DefaultMaxFileLines)
		} else {
			prev, err = fsview.ReadFile(root, relPath, fsview.ReadOptions{})
		}
		return filePreviewLoadedMsg{
			root:    root,
			relPath: relPath,
			mode:    mode,
			preview: prev,
			err:     err,
		}
	}
}

func (m *BoardModel) reloadFileTreeCmd() tea.Cmd {
	return m.loadFileTreeForDirCmd(m.activeWorkspaceDir())
}

func (m *BoardModel) loadFileTreeForDirCmd(dir string) tea.Cmd {
	target := strings.TrimSpace(dir)
	if target == "" {
		return nil
	}
	showHidden := m.fileShowHidden
	return func() tea.Msg {
		tr, err := fsview.NewTree(target, fsview.ListOptions{
			ShowHidden: showHidden,
		})
		return fileTreeLoadedMsg{root: target, tree: tr, err: err}
	}
}

func (m *BoardModel) reloadActiveGitCmd(includeDiff bool) tea.Cmd {
	if cur := m.currentMember(); cur != nil {
		return m.loadGitContextCmd(cur.Name, includeDiff)
	}
	return m.loadGitContextForDirCmd("", m.activeWorkspaceDir(), includeDiff)
}

func (m *BoardModel) loadGitContextForDirCmd(memberName, targetDir string, includeDiff bool) tea.Cmd {
	sid := m.sessionID
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		var gc worktree.GitContext
		err := m.client.Call(ctx, "git.context", daemon.GitContextParams{
			SessionID:   sid,
			MemberName:  memberName,
			Dir:         targetDir,
			IncludeDiff: includeDiff,
		}, &gc)
		if err != nil && strings.TrimSpace(targetDir) != "" {
			gc = worktree.InspectGitContext(targetDir, includeDiff)
		}
		return gitCtxLoadedMsg{memberName: memberName, ctx: gc}
	}
}

func (m *BoardModel) applyAndPersistThemeCmd(themeID string) tea.Cmd {
	th := ApplyTheme(themeID)
	m.themeID = th.ID
	m.setNotice("已切换配色主题: "+th.Name, false)
	wsMode := m.opts.WorkspaceMode
	st := m.buildCurrentFocusState()
	inCockpit := m.isCockpitLeft() || m.isCockpitRight() || m.isCockpitCenter()
	tmuxSess := m.cockpitTmuxSession()
	pal := CockpitPaletteForTheme(th)
	return func() tea.Msg {
		_ = SaveThemePreference(th.ID)
		if inCockpit {
			if wsMode {
				_ = cockpit.WriteWorkspaceFocus(st)
			} else if st.SessionID != "" {
				_ = cockpit.WriteFocusState(st)
			}
			_ = cockpit.ApplyCockpitThemePalette(tmuxSess, pal)
		}
		return nil
	}
}

type addProjBranchesLoadedMsg struct {
	infos []worktree.RepoBranchInfo
	err   error
}

func summarizeRepoBranchInfos(infos []worktree.RepoBranchInfo) string {
	if len(infos) == 0 {
		return "未发现 Git 仓库"
	}
	var parts []string
	for _, info := range infos {
		if !info.IsGit {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s(%s)", info.Name, info.SourceBranch))
	}
	if len(parts) == 0 {
		return "目标目录下无 Git 仓库"
	}
	return fmt.Sprintf("发现 %d 个仓库: %s", len(parts), strings.Join(parts, ", "))
}

func (m *BoardModel) inspectAddProjBranchesCmd(rawSrc string, fetchRemote bool) tea.Cmd {
	return func() tea.Msg {
		expanded := worktree.ExpandSourceRepoDirs([]string{expandUserHomePath(rawSrc)})
		infos, err := worktree.InspectRepoBranches(expanded, fetchRemote)
		return addProjBranchesLoadedMsg{infos: infos, err: err}
	}
}

func (m *BoardModel) createWorktreeProjectCmd(rawSrc, name, rawParent, action, targetBranch, baseRef string, initSubmodules, linkShared bool) tea.Cmd {
	client := m.client
	defaultDrv := strings.TrimSpace(m.opts.DefaultDriver)
	if defaultDrv == "" {
		defaultDrv = "agy"
	}
	defaultModel := strings.TrimSpace(m.opts.DefaultModel)
	return func() tea.Msg {
		srcPath := expandUserHomePath(rawSrc)
		parentPath := expandUserHomePath(rawParent)
		expanded := worktree.ExpandSourceRepoDirs([]string{srcPath})
		if len(expanded) == 0 {
			return projectsUpdatedMsg{err: fmt.Errorf("源目录 %s 下未找到有效仓库", srcPath)}
		}
		plans := make([]worktree.RepoWorktreePlan, 0, len(expanded))
		for _, d := range expanded {
			plans = append(plans, worktree.RepoWorktreePlan{
				SourcePath:   d,
				Action:       action,
				BaseRef:      baseRef,
				TargetBranch: targetBranch,
			})
		}
		res, err := worktree.CreateWorktreeProject(worktree.CreateWorktreeProjectInput{
			ProjectName:    name,
			ParentDir:      parentPath,
			Repos:          plans,
			InitSubmodules: initSubmodules,
			LinkShared:     linkShared,
		})
		if err != nil {
			return projectsUpdatedMsg{err: err}
		}
		norm, list, aerr := AddProjectDir(res.ProjectRoot)
		if aerr != nil {
			return projectsUpdatedMsg{err: aerr}
		}
		// Automatically initialize a default solo Session with SubRepos attached when hived is reachable.
		if client != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			var created store.CreateSessionResult
			_ = client.Call(ctx, "session.create", daemon.CreateSessionParams{
				Name:        filepath.Base(norm),
				RepoRoot:    norm,
				CoordDriver: defaultDrv,
				CoordModel:  defaultModel,
				Mode:        "solo",
				Governance:  "autonomous",
				SubRepos:    res.SubRepos,
			}, &created)
			cancel()
			if res.BackfilledSourceAtlas && strings.TrimSpace(res.SourceProjectRoot) != "" {
				bgCtx, bgCancel := context.WithTimeout(context.Background(), 4*time.Second)
				_ = client.Call(bgCtx, "atlas.build", daemon.AtlasBuildParams{
					RepoRoot: res.SourceProjectRoot,
					Deep:     true,
					Async:    true,
				}, nil)
				bgCancel()
			}
		}
		notice := fmt.Sprintf("已创建 Worktree 项目 %s（分支 %s · %d 仓）", filepath.Base(norm), targetBranch, len(expanded))
		if res.BackfilledSourceAtlas {
			notice += " · 已自动补齐并继承源项目 Atlas"
		}
		return projectsUpdatedMsg{
			projects: list,
			addedDir: norm,
			notice:   notice,
		}
	}
}

func (m *BoardModel) deleteProjectWithOptionsCmd(repoRoot string, cleanWT bool, wtInfo worktree.ProjectWorktreeDeleteInfo) tea.Cmd {
	norm := normalizeProjectDir(repoRoot)
	client := m.client
	var matchingSIDs []string
	for _, s := range m.sessions {
		if normalizeProjectDir(s.RepoRoot) == norm {
			matchingSIDs = append(matchingSIDs, s.ID)
		}
	}
	return func() tea.Msg {
		if client != nil {
			for _, sid := range matchingSIDs {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = client.Call(ctx, "session.delete", daemon.SessionIDParams{
					SessionID: sid,
					Force:     true,
				}, nil)
				cancel()
			}
		}
		list, err := RemoveProjectDir(norm)
		if err != nil {
			return projectsUpdatedMsg{err: err}
		}
		notice := fmt.Sprintf("已从项目列表移除 %s（磁盘文件未改动）", filepath.Base(norm))
		if cleanWT && wtInfo.HasWorktrees() {
			removed, errs := worktree.CleanupLinkedWorktrees(norm, wtInfo)
			if len(errs) == 0 {
				notice = fmt.Sprintf("已移除项目 %s 并清理 %d 个本地 Worktree", filepath.Base(norm), removed)
			} else {
				notice = fmt.Sprintf("已移除项目 %s（清理 %d 个，异常: %s）", filepath.Base(norm), removed, strings.Join(errs, "; "))
			}
		}
		return projectsUpdatedMsg{
			projects: list,
			notice:   notice,
		}
	}
}

func expandUserHomePath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "~" || strings.HasPrefix(s, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if s == "~" {
				return home
			}
			return filepath.Join(home, s[2:])
		}
	}
	return s
}

func (m *BoardModel) addProjectDirCmd(rawDir string) tea.Cmd {
	return func() tea.Msg {
		norm, list, err := AddProjectDir(rawDir)
		if err != nil {
			return projectsUpdatedMsg{err: err}
		}
		return projectsUpdatedMsg{
			projects: list,
			addedDir: norm,
			notice:   fmt.Sprintf("已添加项目目录 %s（0 强制 Worktree · 按 n 新建 Session）", filepath.Base(norm)),
		}
	}
}

func (m *BoardModel) removeProjectDirCmd(dir string) tea.Cmd {
	return func() tea.Msg {
		list, err := RemoveProjectDir(dir)
		if err != nil {
			return projectsUpdatedMsg{err: err}
		}
		return projectsUpdatedMsg{
			projects: list,
			notice:   fmt.Sprintf("已从项目列表移除 %s（磁盘文件未改动）", filepath.Base(dir)),
		}
	}
}

func (m *BoardModel) handleCenterViewerKey(msg tea.KeyMsg) (bool, tea.Cmd) {
	if !m.isCockpitCenter() && !m.inlineViewerOpen {
		return false, nil
	}
	pageStep := maxInt(6, m.height-10)
	switch msg.String() {
	case "up", "k":
		if m.isPlanSelected() && !m.inlineViewerOpen && m.centerMode != "file" && m.centerMode != "diff" {
			if m.planScroll > 0 {
				m.planScroll--
			}
			return true, nil
		}
		if m.previewScroll > 0 {
			m.previewScroll--
		}
		return true, nil
	case "down", "j":
		if m.isPlanSelected() && !m.inlineViewerOpen && m.centerMode != "file" && m.centerMode != "diff" {
			m.planScroll++
			return true, nil
		}
		m.previewScroll++
		return true, nil
	case "pgup", "ctrl+u":
		m.previewScroll = maxInt(0, m.previewScroll-pageStep)
		return true, nil
	case "pgdown", "ctrl+d":
		m.previewScroll += pageStep
		return true, nil
	case "g":
		m.previewScroll = 0
		return true, nil
	case "G":
		if m.filePreview != nil {
			m.previewScroll = maxInt(0, len(m.filePreview.Lines)-1)
		}
		return true, nil
	case "d":
		if m.previewPath != "" && m.previewRoot != "" {
			nextMode := "diff"
			if m.centerMode == "diff" || m.previewMode == "diff" {
				nextMode = "file"
			}
			m.centerMode = nextMode
			m.previewMode = nextMode
			m.previewScroll = 0
			return true, m.loadFilePreviewCmd(m.previewRoot, m.previewPath, nextMode)
		}
		return true, nil
	case "m":
		if m.filePreview != nil && m.filePreview.Language == "markdown" {
			m.previewMarkdownRaw = !m.previewMarkdownRaw
			m.previewScroll = 0
		}
		return true, nil
	case "v":
		if m.filePreview != nil && m.filePreview.AbsPath != "" {
			_ = exec.Command("/usr/bin/qlmanage", "-p", m.filePreview.AbsPath).Start()
		}
		return true, nil
	case "o":
		if m.filePreview != nil && m.filePreview.AbsPath != "" {
			_ = exec.Command("/usr/bin/open", m.filePreview.AbsPath).Start()
		}
		return true, nil
	case "r":
		if m.previewPath != "" && m.previewRoot != "" {
			return true, m.loadFilePreviewCmd(m.previewRoot, m.previewPath, m.previewMode)
		}
		return true, nil
	case "a":
		if m.isCockpitCenter() {
			if cur := m.currentMember(); cur != nil {
				m.centerMode = "agent"
				exe, err := os.Executable()
				if err != nil {
					exe = "hive"
				}
				tmuxSess := m.cockpitTmuxSession()
				sid := m.sessionID
				workDir := m.activeWorkspaceDir()
				memName := cur.Name
				isCoord := cur.Role == "coordinator"
				return true, func() tea.Msg {
					_, aerr := cockpit.ActivateMemberInWorkspace(exe, tmuxSess, sid, workDir, memName, isCoord)
					return actionResultMsg{err: aerr}
				}
			}
		}
		m.inlineViewerOpen = false
		return true, nil
	case "esc":
		if m.inlineViewerOpen {
			m.inlineViewerOpen = false
			return true, nil
		}
		m.centerMode = "agent"
		m.previewPath = ""
		m.filePreview = nil
		m.filePreviewErr = ""
		m.previewScroll = 0
		return true, m.publishCockpitFocusCmd()
	case "enter":
		if m.isCockpitCenter() && m.centerMode != "file" && m.centerMode != "diff" {
			if cur := m.currentMember(); cur != nil {
				exe, err := os.Executable()
				if err != nil {
					exe = "hive"
				}
				tmuxSess := m.cockpitTmuxSession()
				sid := m.sessionID
				workDir := m.activeWorkspaceDir()
				memName := cur.Name
				isCoord := cur.Role == "coordinator"
				return true, func() tea.Msg {
					_, aerr := cockpit.ActivateMemberInWorkspace(exe, tmuxSess, sid, workDir, memName, isCoord)
					return actionResultMsg{err: aerr}
				}
			}
		}
		return false, nil
	}
	return false, nil
}

func (m *BoardModel) handleFilesTabKey(msg tea.KeyMsg) (bool, tea.Cmd) {
	if m.activeTab != tabFiles || (m.focusPane != focusRight && !m.isCockpitRight()) {
		return false, nil
	}
	if m.fileTree == nil {
		if msg.String() == "r" {
			return true, m.reloadFileTreeCmd()
		}
		return false, nil
	}
	rows := m.fileTree.VisibleRows()
	switch msg.String() {
	case "up", "k":
		if m.fileTreeIdx > 0 {
			m.fileTreeIdx--
		}
		return true, nil
	case "down", "j":
		if m.fileTreeIdx < len(rows)-1 {
			m.fileTreeIdx++
		}
		return true, nil
	case "right", "l":
		if m.fileTreeIdx >= 0 && m.fileTreeIdx < len(rows) && rows[m.fileTreeIdx].IsDir {
			_ = m.fileTree.Expand(rows[m.fileTreeIdx].RelPath)
		}
		return true, nil
	case "left", "h":
		if m.fileTreeIdx >= 0 && m.fileTreeIdx < len(rows) {
			ent := rows[m.fileTreeIdx]
			if ent.IsDir && ent.Expanded {
				m.fileTree.Collapse(ent.RelPath)
				return true, nil
			}
			parentRel := filepath.ToSlash(filepath.Dir(ent.RelPath))
			if parentRel != "." && parentRel != "" {
				for i, r := range rows {
					if r.RelPath == parentRel {
						m.fileTreeIdx = i
						return true, nil
					}
				}
			}
		}
		if !m.isCockpitRight() {
			m.focusPane = focusLeft
		}
		return true, nil
	case "enter":
		if m.fileTreeIdx >= 0 && m.fileTreeIdx < len(rows) {
			ent := rows[m.fileTreeIdx]
			if ent.Truncated {
				return true, nil
			}
			if ent.IsDir {
				_, _ = m.fileTree.Toggle(ent.RelPath)
				return true, nil
			}
			return true, m.openFilePreviewCmd(m.fileTree.Root(), ent.RelPath, "file", true)
		}
		return true, nil
	case "d":
		if m.fileTreeIdx >= 0 && m.fileTreeIdx < len(rows) && !rows[m.fileTreeIdx].IsDir && !rows[m.fileTreeIdx].Truncated {
			return true, m.openFilePreviewCmd(m.fileTree.Root(), rows[m.fileTreeIdx].RelPath, "diff", true)
		}
		return true, nil
	case "H":
		m.fileShowHidden = !m.fileShowHidden
		return true, m.reloadFileTreeCmd()
	case "r":
		return true, m.reloadFileTreeCmd()
	}
	return false, nil
}
