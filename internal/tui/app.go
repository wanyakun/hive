package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/wanyakun/hive/internal/bootstrap"
	"github.com/wanyakun/hive/internal/cockpit"
	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/daemon"
	"github.com/wanyakun/hive/internal/driver"
	"github.com/wanyakun/hive/internal/fsview"
	"github.com/wanyakun/hive/internal/memory"
	"github.com/wanyakun/hive/internal/remote"
	"github.com/wanyakun/hive/internal/store"
	"github.com/wanyakun/hive/internal/worktree"
)

const (
	defaultRosterWidth = 38 // 团队角色左栏默认固定宽度（列）
	minRosterWidth     = 28
	maxRosterWidth     = 56
	minRightPaneWidth  = 20 // 右侧实时动态/留言板并排最小宽度（列）
	fixedHomeListWidth = 42 // Session 大厅左侧列表恒定宽度（列）
	minHomeDetailWidth = 28 // Session 大厅右侧详情并排最小宽度（列）
	autoSyncInterval   = 3 * time.Second
)

type storePostAlias = store.BoardPost
type storeMemberAlias = store.Member

type backendClient interface {
	Call(ctx context.Context, method string, params any, out any) error
	Subscribe(ctx context.Context, sessionID string, onEvent func(daemon.StreamEvent)) error
}

// BoardOptions configures initial startup behavior for the `hive` TUI control room.
type BoardOptions struct {
	InitialSessionID string
	RepoRoot         string
	DefaultName      string
	DefaultDriver    string
	DefaultModel     string
	StartMode        string // "home" (default) | "launchpad" | "picker"
	CockpitRole      string // "" (classic) | "left" | "right" | "center"
	PreferCockpit    bool   // when true in Home Lobby, entering/creating a session launches the 3-column cockpit by default
	WorkspaceMode    bool   // when true, uses zero-jump 3-level sidebar tree (Project -> Session -> Member & Plan)
	PopupModalKind   string // non-empty when launched inside a centered tmux display-popup via `hive _cockpit-modal`
	PopupRepoRoot    string // optional repo target for popup modal
	PopupMemberName  string // optional member target for popup modal
}

// ExitSummary carries session context back to the CLI so exiting `hive` prints helpful commands or hot-reloads.
type ExitSummary struct {
	LastSession       *store.Session
	RepoRoot          string
	ReloadRequested   bool
	ReloadSessionID   string
	CockpitSessionID  string
	CockpitStartCoord bool
}

type viewMode int

const (
	viewHome viewMode = iota
	viewSession
)

type focusArea int

const (
	focusLeft focusArea = iota
	focusRight
)

type rightTab int

const (
	tabLive rightTab = iota
	tabBoard
	tabGit
	tabFiles
)

type deleteTarget struct {
	kind string // "session" | "worker"
	id   string
	name string
}

// Tea message types.
type snapshotLoadedMsg struct {
	sessionID string
	status    store.SessionStatus
	posts     []store.BoardPost
	events    []store.TurnEvent
	openCoord bool
	err       error
}

type sessionsLoadedMsg struct {
	sessions   []store.Session
	openPicker bool
	err        error
}

type sessionCreatedMsg struct {
	res       store.CreateSessionResult
	openCoord bool
	err       error
}

type sessionDeletedMsg struct {
	sessionID string
	name      string
	err       error
}

type memberEventsLoadedMsg struct {
	memberName string
	events     []store.TurnEvent
	err        error
}

type gitCtxLoadedMsg struct {
	memberName string
	ctx        worktree.GitContext
}

type delProjDirtyLoadedMsg struct {
	repoRoot string
	info     worktree.ProjectWorktreeDeleteInfo
}

type streamEventMsg struct {
	ev daemon.StreamEvent
}

type autoSyncTickMsg struct {
	token int
}

type silentSyncLoadedMsg struct {
	sessionID   string
	memberName  string
	status      store.SessionStatus
	posts       []store.BoardPost
	hasPosts    bool
	events      []store.TurnEvent
	hasEvents   bool
	sessions    []store.Session
	hasSessions bool
	err         error
}

type actionResultMsg struct {
	notice string
	err    error
	reload bool
}

type decisionAnsweredMsg struct {
	postSeq int
	choice  string
	label   string
	res     daemon.AnswerDecisionResult
	err     error
}

type paneLaunchedMsg struct {
	target  string
	backend string
	layout  bootstrap.LaunchLayout
	result  string
	err     error
}

type attachFinishedMsg struct {
	memberName string
	isCoord    bool
	err        error
}

type peersLoadedMsg struct {
	peers     []remote.PeerConfig
	openModal bool
	err       error
}

type memoryLoadedMsg struct {
	doc      memory.MemoryDoc
	repoRoot string
	err      error
}

type atlasLoadedMsg struct {
	doc      memory.AtlasDoc
	repoRoot string
	err      error
}

type atlasBuiltMsg struct {
	doc      memory.AtlasDoc
	repoRoot string
	err      error
}

type triggersLoadedMsg struct {
	sessionID string
	triggers  []store.Trigger
	err       error
}

// BoardModel is the BubbleTea state machine for the `hive` Session Home Lobby & Session Control Room.
type BoardModel struct {
	client backendClient
	opts   BoardOptions

	mode         viewMode
	showAllRepos bool
	homeIdx      int

	sessionID      string
	lastSession    *store.Session
	status         store.SessionStatus
	posts          []store.BoardPost
	liveEvents     []store.TurnEvent
	sessions       []store.Session
	selectedMember int
	selectedPost   int
	focusPane      focusArea
	activeTab      rightTab
	boardExpanded  bool
	liveScroll     int // -1 means tail-follow
	detailScroll   int
	planScroll     int
	gitScroll      int
	gitCtx         worktree.GitContext
	rosterWidth    int
	width          int
	height         int
	notice         string
	noticeIsErr    bool
	noticeAt       time.Time

	confirmDel   *deleteTarget
	cmdBarActive bool
	cmdInput     textinput.Model

	modal               modalKind
	pickerIdx           int
	input               textinput.Model
	launchFocus         int
	launchNameInput     textinput.Model
	launchPresetIdx     int
	launchDriverIdx     int
	launchModelIdx      int
	launchModelInput    textinput.Model
	launchActionIdx     int
	launchAutoPrefilled string

	addFocus          int
	addRoleIdx        int
	addDriverIdx      int
	addModelIdx       int
	addWorkspaceIdx   int
	addLifecycleIdx   int
	addPrimaryRepoIdx int
	addRemotePeerIdx  int
	addPeerList       []remote.PeerConfig
	addPeersLoading   bool
	addNameInput      textinput.Model
	addModelInput     textinput.Model
	addPathInput      textinput.Model
	addScopePathInput textinput.Model
	addAutoPrefilled  string

	infoModalTitle     string
	infoModalLines     []string
	infoModalScroll    int
	infoModalKind      string // "memory" | "triggers" | "peers"
	infoModalRepoRoot  string
	infoModalMemExists bool

	archiveMemSessionID   string
	archiveMemSessionName string
	archiveMemInput       textinput.Model

	switchModelIdx    int
	switchModelCustom bool

	pathCandidates   []string
	pathCandidateIdx int
	pathInlineSuffix string

	detectedCLIs    []driver.DetectedAgentCLI
	cliScannerFn    func() []driver.DetectedAgentCLI
	popupLauncherFn func(tmuxSess, title string, wPct, hPct int, extraArgs ...string) error
	helpScroll      int
	leftActionHits  []hitRegion
	rightTabHits    []hitRegion

	memberMenuTarget string
	memberMenuItems  []memberMenuItem
	memberMenuIdx    int

	planFocus     int
	planGoalInput textinput.Model
	planLineInput textinput.Model

	exePath           string
	exeModTime        time.Time
	lastStatCheck     time.Time
	updateNotified    bool
	reloadRequested   bool
	reloadSessionID   string
	cockpitSessionID  string
	cockpitStartCoord bool
	cockpitFocusMod   time.Time
	ptyRegistryMod    time.Time

	subCh        chan daemon.StreamEvent
	subCancel    context.CancelFunc
	syncToken    int
	syncInFlight bool

	// Unified workspace state (3-level tree, file tree, center viewer, theme & quick palette)
	savedProjects         []string
	expandedProjects      map[string]bool
	initialProjectsSeeded bool
	expandedSessions      map[string]bool
	collapsedAbnormal     map[string]bool
	expandedRetired       map[string]bool
	sessionStatuses       map[string]store.SessionStatus
	treeIdx               int
	pulsePhase            bool
	quitConfirmFocus      int

	themeID          string
	themePrevID      string
	themePickerIdx   int
	launchTargetRepo string
	contextSessionID string
	contextRepoRoot  string

	centerMode         string // "" | "agent" | "shell" | "file" | "diff"
	previewRoot        string
	previewPath        string
	previewMode        string
	filePreview        *fsview.FilePreview
	filePreviewErr     string
	previewScroll      int
	previewMarkdownRaw bool
	inlineViewerOpen   bool

	gitFileIdx     int
	fileTree       *fsview.Tree
	fileTreeRoot   string
	fileTreeIdx    int
	fileTreeErr    string
	fileShowHidden bool

	paletteInput textinput.Model
	paletteItems []paletteItem
	paletteIdx   int
	paletteFiles []fsview.Entry

	// M4-Terminal: settings modal, high-density status bar telemetry & tmux idle sleep
	limitsCfg        config.LimitsConfig
	hostRes          hostResourceSnapshot
	settingsFocus    int
	settingsThemeIdx int
	settingsErr      string
	settingsInputs   [5]textinput.Model
	sleptPanes       map[string]time.Time
	paneLastActive   map[string]time.Time
	lastIdleSweepAt  time.Time
	idleSleepFn      func(tmuxSess string, opts cockpit.IdleSleepOptions) ([]cockpit.SleptPane, error)

	// Cockpit UX: focus indicator, release-click header buttons & stable tree cursor state
	paneFocused           bool
	handleHover           bool
	handleDragging        bool
	cursorShape           string
	dragStartX            int
	dragStartWidth        int
	lastResizeAt          time.Time
	// AddProject / Create Worktree Project modal state
	addProjWorktreeMode   bool
	addProjFocus          int // 0=sourceDir 1=projectName 2=parentDir 3=branchMode 4=targetBranch 5=baseRef 6=initSubmodules 7=linkShared
	addProjSrcInput       textinput.Model
	addProjNameInput      textinput.Model
	addProjParentInput    textinput.Model
	addProjBranchModeIdx  int // 0=new_branch 1=checkout
	addProjTargetInput    textinput.Model
	addProjBaseInput      textinput.Model
	addProjInitSubmodules bool
	addProjLinkShared     bool
	addProjCandidateIdx   int
	addProjBranchInfos    []worktree.RepoBranchInfo
	addProjBranchHint     string
	addProjBusy           bool

	// Instant delete-project confirmation modal state (0ms fast scan + async dirty check)
	delProjRoot     string
	delProjName     string
	delProjCleanWT  bool
	delProjWTInfo   worktree.ProjectWorktreeDeleteInfo
	delProjChecking bool
	delProjFocus    int // 0=cancel 1=confirm

	treeVisibleRowNode    []int
	treeCursorInitialized bool
	pressedLeftActionID   string
	leftSidebarCollapsed  bool
	rightSidebarCollapsed bool
	focusSlotFn           func(tmuxSess, slot string) error
	resizeColFn           func(tmuxSess, slot string, targetCols int) (int, error)
	toggleLeftFn          func(tmuxSess string) (string, error)
	toggleRightFn         func(tmuxSess string) (string, error)
	cursorWriteFn         func(seq string)
}

func NewBoardModel(client backendClient, initialSessionID string, openPickerOnStart bool) *BoardModel {
	mode := "home"
	if openPickerOnStart {
		mode = "picker"
	} else if initialSessionID != "" {
		mode = ""
	}
	return NewBoardModelWithOptions(client, BoardOptions{
		InitialSessionID: initialSessionID,
		StartMode:        mode,
	})
}

func NewBoardModelWithOptions(client backendClient, opts BoardOptions) *BoardModel {
	m := &BoardModel{
		client:      client,
		opts:        opts,
		sessionID:   opts.InitialSessionID,
		liveScroll:  -1,
		rosterWidth: defaultRosterWidth,
		width:       100,
		height:      30,
		paneFocused: opts.CockpitRole == "" || opts.CockpitRole == "left",
		cmdInput:    newTextInput("/new [名称] | /rm [名称] | /open [名称] | /coord | /quit"),
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		m.exePath = exe
		if fi, serr := os.Stat(exe); serr == nil {
			m.exeModTime = fi.ModTime()
		}
	}
	if opts.WorkspaceMode || opts.CockpitRole != "" {
		m.activeTab = tabFiles
	}
	m.initWorkspaceDefaults()
	m.initM4TerminalState()
	if m.isPopupMode() {
		m.openInitialPopupModal()
		return m
	}
	if opts.WorkspaceMode {
		return m
	}
	if opts.InitialSessionID != "" {
		m.mode = viewSession
		return m
	}

	m.mode = viewHome
	switch opts.StartMode {
	case "launchpad":
		m.openLaunchpadModal()
	case "picker":
		m.modal = modalSessionPicker
	}
	return m
}

func (m *BoardModel) Close() {
	m.resetCursorShape()
	m.stopSubscription()
}

func (m *BoardModel) stopSubscription() {
	if m.subCancel != nil {
		m.subCancel()
		m.subCancel = nil
	}
	m.subCh = nil
	m.syncToken++
	m.syncInFlight = false
}

func (m *BoardModel) ExitSummary() *ExitSummary {
	var last *store.Session
	if m.status.Session.ID != "" {
		cp := m.status.Session
		last = &cp
	} else if m.lastSession != nil {
		cp := *m.lastSession
		last = &cp
	} else if s := m.selectedHomeSession(); s != nil {
		cp := *s
		last = &cp
	}
	return &ExitSummary{
		LastSession:       last,
		RepoRoot:          m.effectiveRepoRoot(),
		ReloadRequested:   m.reloadRequested,
		ReloadSessionID:   m.reloadSessionID,
		CockpitSessionID:  m.cockpitSessionID,
		CockpitStartCoord: m.cockpitStartCoord,
	}
}

func (m *BoardModel) checkBinaryUpdated() {
	if m.updateNotified || m.exePath == "" || m.exeModTime.IsZero() {
		return
	}
	now := time.Now()
	if !m.lastStatCheck.IsZero() && now.Sub(m.lastStatCheck) < 2*time.Second {
		return
	}
	m.lastStatCheck = now
	if fi, err := os.Stat(m.exePath); err == nil && fi.ModTime().After(m.exeModTime) {
		m.updateNotified = true
		if m.notice == "" || !m.noticeIsErr {
			m.setNotice("⚡ 检测到 hive 新版本已安装，按 R (Shift+R) 一键原地热刷新界面", false)
		}
	}
}

func (m *BoardModel) requestReloadCmd() tea.Cmd {
	m.reloadRequested = true
	if m.mode == viewSession && m.sessionID != "" {
		m.reloadSessionID = m.sessionID
	}
	m.Close()
	return tea.Quit
}

func (m *BoardModel) effectiveRepoRoot() string {
	if strings.TrimSpace(m.opts.RepoRoot) != "" {
		return m.opts.RepoRoot
	}
	if strings.TrimSpace(m.status.Session.RepoRoot) != "" {
		return m.status.Session.RepoRoot
	}
	if cwd, err := os.Getwd(); err == nil {
		if root, rerr := worktree.ResolveRepoRoot(cwd); rerr == nil && root != "" {
			return root
		}
		return cwd
	}
	return ""
}

func (m *BoardModel) nextAvailableSessionName() string {
	base := strings.TrimSpace(m.opts.DefaultName)
	if base == "" {
		if root := m.effectiveRepoRoot(); root != "" {
			base = worktree.DefaultSessionName(root)
		}
	}
	if base == "" {
		base = "hive-session"
	}

	repoRoot := m.effectiveRepoRoot()
	used := map[string]bool{}
	for _, s := range m.sessions {
		if s.Status == "active" && (repoRoot == "" || s.RepoRoot == "" || s.RepoRoot == repoRoot) {
			used[s.Name] = true
		}
	}
	if m.status.Session.ID != "" && m.status.Session.Status == "active" &&
		(repoRoot == "" || m.status.Session.RepoRoot == "" || m.status.Session.RepoRoot == repoRoot) {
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

func (m *BoardModel) nextAvailableMemberName(base string) string {
	base = strings.TrimSpace(strings.TrimPrefix(base, "@"))
	if base == "" {
		base = "coder"
	}
	used := map[string]bool{"coord": true}
	for _, mem := range m.status.Members {
		used[mem.Name] = true
	}
	if !used[base] {
		return base
	}
	for i := 2; i < 100; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if !used[cand] {
			return cand
		}
	}
	return fmt.Sprintf("%s-%d", base, time.Now().Unix()%1000)
}

func (m *BoardModel) setNotice(msg string, isErr bool) {
	m.notice = msg
	m.noticeIsErr = isErr
	m.noticeAt = time.Now()
}

func (m *BoardModel) openInitialPopupModal() {
	switch strings.ToLower(strings.TrimSpace(m.opts.PopupModalKind)) {
	case "add-project":
		m.openAddProjectModal()
	case "new-session":
		m.openLaunchpadModalForRepo(m.opts.PopupRepoRoot)
	case "add-worker":
		m.openAddWorkerModal()
	case "switch-model":
		m.modal = modalSwitchModel
		m.openSwitchModelModal()
	case "settings":
		m.openSettingsModal()
	case "palette":
		m.openQuickPaletteModal()
	default:
		m.openHelpModal()
	}
}

func (m *BoardModel) Init() tea.Cmd {
	if m.isPopupMode() {
		cmds := []tea.Cmd{textinput.Blink}
		kind := strings.ToLower(strings.TrimSpace(m.opts.PopupModalKind))
		if kind == "new-session" || kind == "add-worker" || kind == "switch-model" || kind == "palette" {
			cmds = append(cmds, m.loadSessionsCmd(false))
			if m.sessionID != "" {
				cmds = append(cmds, m.loadSnapshotCmd(m.sessionID, false))
			}
		}
		if kind == "add-worker" {
			cmds = append(cmds, m.loadPeersCmd(false))
		}
		return tea.Batch(cmds...)
	}
	if m.opts.WorkspaceMode {
		var cmds []tea.Cmd
		cmds = append(cmds, m.loadSessionsCmd(false))
		if m.sessionID != "" {
			cmds = append(cmds,
				m.loadSnapshotCmd(m.sessionID, false),
				m.startSubscriptionCmd(m.sessionID),
				m.startAutoSyncCmd(),
			)
		} else if root := m.activeWorkspaceDir(); root != "" {
			cmds = append(cmds,
				m.loadGitContextForDirCmd("", root, true),
				m.loadFileTreeForDirCmd(root),
			)
		}
		if m.isCockpitLeft() || m.isCockpitRight() || m.isCockpitCenter() {
			cmds = append(cmds, cockpitPollTickCmd())
		}
		if m.isCockpitCenter() {
			if st, mt, err := cockpit.ReadWorkspaceFocus(); err == nil && strings.TrimSpace(st.PreviewPath) != "" {
				m.cockpitFocusMod = mt
				mode := st.PreviewMode
				if mode != "diff" {
					mode = "file"
				}
				root := st.PreviewRoot
				if strings.TrimSpace(root) == "" {
					root = m.activeWorkspaceDir()
				}
				m.previewRoot = root
				m.previewPath = st.PreviewPath
				m.previewMode = mode
				if st.CenterMode == "file" || st.CenterMode == "diff" {
					m.centerMode = st.CenterMode
				} else {
					m.centerMode = mode
				}
				cmds = append(cmds, m.loadFilePreviewCmd(root, st.PreviewPath, mode))
			}
		}
		cmds = append(cmds, m.sampleHostResourcesCmd())
		return tea.Batch(cmds...)
	}
	if m.mode == viewSession && m.sessionID != "" {
		cmds := []tea.Cmd{
			m.loadSnapshotCmd(m.sessionID, false),
			m.startSubscriptionCmd(m.sessionID),
			m.startAutoSyncCmd(),
			m.loadSessionsCmd(false),
			m.sampleHostResourcesCmd(),
		}
		if m.isCockpitRight() || m.isCockpitCenter() {
			cmds = append(cmds, cockpitPollTickCmd())
		}
		return tea.Batch(cmds...)
	}
	if m.modal == modalLaunchpad {
		return tea.Batch(textinput.Blink, m.loadSessionsCmd(false))
	}
	if m.modal == modalSessionPicker {
		return m.loadSessionsCmd(true)
	}
	return m.loadSessionsCmd(false)
}

func (m *BoardModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		if msg.Width > 0 {
			m.width = msg.Width
		}
		if msg.Height > 0 {
			m.height = msg.Height
		}
		return m, nil

	case tea.FocusMsg:
		m.paneFocused = true
		return m, nil

	case tea.BlurMsg:
		m.paneFocused = false
		m.handleHover = false
		m.handleDragging = false
		m.pressedLeftActionID = ""
		m.resetCursorShape()
		return m, nil

	case tea.MouseMsg:
		return m, m.handleMouseMsg(msg)

	case delayedLeftActionMsg:
		switch msg.id {
		case "add":
			return m, m.openAddProjectAction()
		case "settings":
			return m, m.openSettingsAction()
		case "help":
			return m, m.openHelpAction()
		}
		return m, nil

	case sidebarToggledMsg:
		if msg.err != nil {
			m.setNotice("切换侧栏失败: "+msg.err.Error(), true)
			return m, nil
		}
		if msg.side == "left" {
			m.leftSidebarCollapsed = msg.result == "hidden"
			if msg.result == "hidden" {
				m.setNotice("已折叠左栏（按 Option+[ 或点击右栏顶栏 [◧] 恢复）", false)
			} else if msg.result == "shown" {
				m.setNotice("已展开左栏", false)
			}
		} else {
			m.rightSidebarCollapsed = msg.result == "hidden"
			if msg.result == "hidden" {
				m.setNotice("已折叠右栏（按 ] / z / Option+] 或点击左栏顶栏 [◨] 恢复）", false)
			} else if msg.result == "shown" {
				m.setNotice("已展开右栏", false)
			}
		}
		return m, nil

	case cockpitFocusWrittenMsg:
		if msg.modTime.After(m.cockpitFocusMod) {
			m.cockpitFocusMod = msg.modTime
		}
		return m, nil

	case popupClosedRefreshMsg:
		m.savedProjects = LoadSavedProjects()
		m.themeID = ApplyTheme(LoadSavedTheme()).ID
		if cfg, err := config.LoadRepoConfig(m.effectiveRepoRoot()); err == nil && cfg != nil {
			m.limitsCfg = cfg.Limits
		}
		var cmds []tea.Cmd
		cmds = append(cmds, m.loadSessionsCmd(false))
		if m.sessionID != "" {
			cmds = append(cmds, m.loadSnapshotCmd(m.sessionID, false))
		}
		cmds = append(cmds, m.reloadFileTreeCmd(), m.reloadActiveGitCmd(m.activeTab == tabGit))
		return m, tea.Batch(cmds...)

	case sessionCreatedMsg:
		if msg.err != nil {
			m.setNotice("创建 Session 失败: "+msg.err.Error(), true)
			m.openLaunchpadModalForRepo(m.launchTargetRepo)
			return m, nil
		}
		if m.isPopupMode() {
			m.touchWorkspaceFocusAfterPopup(msg.res.Session.ID, msg.res.Session.RepoRoot)
			m.Close()
			return m, tea.Quit
		}
		if m.opts.PreferCockpit && m.opts.CockpitRole == "" && !m.opts.WorkspaceMode {
			cp := msg.res.Session
			m.lastSession = &cp
			m.cockpitSessionID = msg.res.Session.ID
			m.cockpitStartCoord = msg.openCoord
			m.Close()
			return m, tea.Quit
		}
		m.mode = viewSession
		m.sessionID = msg.res.Session.ID
		cp := msg.res.Session
		m.lastSession = &cp
		st := store.SessionStatus{
			Session: msg.res.Session,
			Lease:   msg.res.Lease,
			Members: SortMembersForDisplay(msg.res.Members),
		}
		m.status = st
		m.sessionStatuses[msg.res.Session.ID] = st
		if normRepo := normalizeProjectDir(msg.res.Session.RepoRoot); normRepo != "" {
			m.expandedProjects[normRepo] = true
		}
		m.expandedSessions[msg.res.Session.ID] = true
		m.posts = nil
		m.liveEvents = nil
		m.selectedMember = 0
		m.selectedPost = 0
		m.focusPane = focusLeft
		if m.hasSimplifiedRightTabs() {
			m.activeTab = tabFiles
		} else {
			m.activeTab = tabLive
		}
		m.boardExpanded = false
		m.setNotice(fmt.Sprintf("已创建 %s — 选中 @coord 按 Enter 激活原生对话", msg.res.Session.Name), false)
		cmds := []tea.Cmd{
			m.loadSnapshotCmd(msg.res.Session.ID, msg.openCoord),
			m.startSubscriptionCmd(msg.res.Session.ID),
			m.startAutoSyncCmd(),
			m.loadSessionsCmd(false),
		}
		if c := m.publishCockpitFocusCmd(); c != nil {
			cmds = append(cmds, c)
		}
		return m, tea.Batch(cmds...)

	case sessionDeletedMsg:
		if msg.err != nil {
			m.setNotice(fmt.Sprintf("删除 %s 失败: %v（如需忽略未提交/未合并改动，请按 d 后按 f 强制删除）", msg.name, msg.err), true)
			return m, nil
		}
		m.setNotice(fmt.Sprintf("已删除 Session %s (%s) 及隔离工作树", msg.name, msg.sessionID), false)
		delete(m.sessionStatuses, msg.sessionID)
		delete(m.expandedSessions, msg.sessionID)
		if m.sessionID == msg.sessionID {
			m.stopSubscription()
			m.sessionID = ""
			m.status = store.SessionStatus{}
			m.posts = nil
			m.liveEvents = nil
			if !m.opts.WorkspaceMode {
				m.mode = viewHome
			}
		}
		if m.lastSession != nil && m.lastSession.ID == msg.sessionID {
			m.lastSession = nil
		}
		return m, m.loadSessionsCmd(false)

	case snapshotLoadedMsg:
		if msg.err != nil {
			m.setNotice("加载失败: "+msg.err.Error(), true)
			return m, nil
		}
		if msg.sessionID != "" && m.sessionID != "" && msg.sessionID != m.sessionID {
			return m, nil
		}
		sameSession := m.sessionID != "" && m.sessionID == msg.status.Session.ID
		hadMembers := sameSession && len(m.status.Members) > 0
		wasPlan := hadMembers && m.isPlanSelected()
		wasAdd := hadMembers && m.isAddMemberSelected()
		prevMemberName := ""
		if hadMembers {
			if cur := m.currentMember(); cur != nil {
				prevMemberName = cur.Name
			}
		}
		prevTreeKey := ""
		if m.opts.WorkspaceMode && m.treeCursorInitialized {
			if n := m.selectedTreeNode(); n != nil {
				prevTreeKey = n.stableKey()
			}
		}

		msg.status.Members = SortMembersForDisplay(msg.status.Members)
		m.mode = viewSession
		m.sessionID = msg.status.Session.ID
		cp := msg.status.Session
		m.lastSession = &cp
		m.status = msg.status
		m.sessionStatuses[msg.status.Session.ID] = msg.status
		if !sameSession {
			if normRepo := normalizeProjectDir(msg.status.Session.RepoRoot); normRepo != "" {
				m.expandedProjects[normRepo] = true
			}
			m.expandedSessions[msg.status.Session.ID] = true
		}
		m.posts = msg.posts
		m.liveEvents = msg.events
		if hadMembers {
			m.reanchorSelectedMember(wasPlan, wasAdd, prevMemberName)
		} else if m.selectedMember > len(m.status.Members)+1 {
			m.selectedMember = maxInt(0, len(m.status.Members)-1)
		}
		if m.selectedPost >= len(m.posts) {
			m.selectedPost = 0
		}
		if prevTreeKey != "" && m.selectTreeNodeByKey(prevTreeKey) {
			// Preserved exact tree focus node across reload.
		} else {
			m.syncTreeCursorToActiveSelection()
		}
		if m.opts.WorkspaceMode && len(m.workspaceTreeNodes()) > 0 {
			m.treeCursorInitialized = true
		}
		var follow []tea.Cmd
		if cur := m.currentMember(); cur != nil {
			follow = append(follow, m.loadGitContextCmd(cur.Name, m.activeTab == tabGit))
		} else {
			follow = append(follow, m.loadGitContextCmd("", m.activeTab == tabGit))
		}
		if m.fileTree == nil || m.fileTreeRoot != m.activeWorkspaceDir() {
			follow = append(follow, m.reloadFileTreeCmd())
		}
		if msg.openCoord {
			follow = append(follow, m.openCoordWithLayoutCmd(bootstrap.LayoutSplit, false))
		}
		if m.isPopupMode() {
			kind := strings.ToLower(strings.TrimSpace(m.opts.PopupModalKind))
			if kind == "switch-model" {
				if target := strings.TrimSpace(m.opts.PopupMemberName); target != "" {
					for i, mem := range m.status.Members {
						if mem.Name == target {
							m.selectedMember = i
							break
						}
					}
				}
				m.openSwitchModelModal()
			} else if kind == "palette" {
				m.rebuildPaletteItems()
			} else if kind == "add-worker" {
				m.maybeRefreshAutoMemberName()
			}
		}
		return m, tea.Batch(follow...)

	case sessionStatusCachedMsg:
		if msg.err == nil && msg.sessionID != "" {
			msg.status.Members = SortMembersForDisplay(msg.status.Members)
			m.sessionStatuses[msg.sessionID] = msg.status
			if msg.sessionID == m.sessionID {
				hadMembers := len(m.status.Members) > 0
				wasPlan := hadMembers && m.isPlanSelected()
				wasAdd := hadMembers && m.isAddMemberSelected()
				prevMemberName := ""
				if hadMembers {
					if cur := m.currentMember(); cur != nil {
						prevMemberName = cur.Name
					}
				}
				prevTreeKey := ""
				if m.opts.WorkspaceMode && m.treeCursorInitialized {
					if n := m.selectedTreeNode(); n != nil {
						prevTreeKey = n.stableKey()
					}
				}
				m.status = msg.status
				if hadMembers {
					m.reanchorSelectedMember(wasPlan, wasAdd, prevMemberName)
				}
				if prevTreeKey != "" {
					m.selectTreeNodeByKey(prevTreeKey)
				}
			}
		}
		return m, nil

	case fileTreeLoadedMsg:
		if msg.err != nil {
			m.fileTreeErr = msg.err.Error()
			return m, nil
		}
		m.fileTreeErr = ""
		m.fileTreeRoot = msg.root
		m.fileTree = msg.tree
		m.fileTreeIdx = 0
		if cmd := m.maybeAutoSelectDefaultCenterPreview(); cmd != nil {
			return m, cmd
		}
		return m, nil

	case filePreviewLoadedMsg:
		if msg.err != nil {
			m.filePreviewErr = msg.err.Error()
			m.filePreview = nil
			return m, nil
		}
		m.filePreviewErr = ""
		m.previewRoot = msg.root
		m.previewPath = msg.relPath
		m.previewMode = msg.mode
		m.centerMode = msg.mode
		m.filePreview = msg.preview
		m.previewScroll = 0
		return m, nil

	case addProjBranchesLoadedMsg:
		m.addProjBusy = false
		if msg.err != nil {
			m.addProjBranchHint = "同步失败: " + msg.err.Error()
			return m, nil
		}
		m.addProjBranchInfos = msg.infos
		m.addProjCandidateIdx = 0
		m.addProjBranchHint = summarizeRepoBranchInfos(msg.infos)
		return m, nil

	case delProjDirtyLoadedMsg:
		if m.modal == modalConfirmDeleteProject && normalizeProjectDir(m.delProjRoot) == normalizeProjectDir(msg.repoRoot) {
			m.delProjWTInfo = msg.info
			m.delProjChecking = false
		}
		return m, nil

	case peersLoadedMsg:
		m.addPeersLoading = false
		if msg.err == nil {
			m.addPeerList = msg.peers
			if m.addRemotePeerIdx > len(m.addPeerList) {
				m.addRemotePeerIdx = 0
			}
		}
		if msg.openModal {
			if msg.err != nil {
				m.setNotice("读取远端配对节点失败: "+msg.err.Error(), true)
				return m, nil
			}
			m.openPeersInfoModal(msg.peers)
		}
		return m, nil

	case memoryLoadedMsg:
		if msg.err != nil {
			m.setNotice("读取项目长期记忆失败: "+msg.err.Error(), true)
			return m, nil
		}
		m.openMemoryInfoModal(msg.doc, msg.repoRoot)
		return m, nil

	case atlasLoadedMsg:
		if msg.err != nil {
			m.setNotice("读取项目拓扑图谱失败: "+msg.err.Error(), true)
			return m, nil
		}
		m.openAtlasInfoModal(msg.doc, msg.repoRoot)
		return m, nil

	case atlasBuiltMsg:
		if msg.err != nil {
			m.setNotice("生成项目拓扑图谱失败: "+msg.err.Error(), true)
			return m, nil
		}
		lvl := msg.doc.Level
		if lvl == "" {
			lvl = "L0"
		}
		extra := ""
		if msg.doc.Building {
			extra = " · 后台 L1 深度精炼进行中"
		}
		m.setNotice(fmt.Sprintf("已生成项目拓扑图谱 (%s · %d B%s)", lvl, msg.doc.ByteSize, extra), false)
		return m, nil

	case triggersLoadedMsg:
		if msg.err != nil {
			m.setNotice("读取自动触发器失败: "+msg.err.Error(), true)
			return m, nil
		}
		m.openTriggersInfoModal(msg.sessionID, msg.triggers)
		return m, nil

	case projectsUpdatedMsg:
		m.addProjBusy = false
		if msg.err != nil {
			m.setNotice("项目目录操作失败: "+msg.err.Error(), true)
			return m, nil
		}
		m.savedProjects = msg.projects
		if msg.addedDir != "" {
			m.expandedProjects[msg.addedDir] = true
			m.selectTreeNodeByKey("proj:" + msg.addedDir)
		}
		if msg.notice != "" {
			m.setNotice(msg.notice, false)
		}
		if m.isPopupMode() {
			m.touchWorkspaceFocusAfterPopup("", msg.addedDir)
			m.Close()
			return m, tea.Quit
		}
		return m, m.onTreeCursorChanged()

	case gitCtxLoadedMsg:
		if cur := m.currentMember(); cur == nil || msg.memberName == "" || cur.Name == msg.memberName {
			m.gitCtx = msg.ctx
		}
		if cmd := m.maybeAutoSelectDefaultCenterPreview(); cmd != nil {
			return m, cmd
		}
		return m, nil

	case hostResourcesLoadedMsg:
		m.hostRes = msg.snap
		return m, nil

	case idlePanesSleptMsg:
		if len(msg.slept) > 0 {
			if m.sleptPanes == nil {
				m.sleptPanes = make(map[string]time.Time)
			}
			var names []string
			for _, sp := range msg.slept {
				m.sleptPanes[memberPaneKey(sp.SessionID, sp.MemberName)] = msg.at
				names = append(names, "@"+sp.MemberName)
			}
			m.setNotice(fmt.Sprintf("💤 已休眠 %d 个空闲终端释放内存 (%s · 按 Enter 秒级 --resume 恢复)",
				len(msg.slept), strings.Join(names, ", ")), false)
		}
		return m, nil

	case settingsSavedMsg:
		if msg.err != nil {
			m.setNotice("保存设置失败: "+msg.err.Error(), true)
			return m, nil
		}
		m.limitsCfg = msg.limits
		m.themeID = ApplyTheme(msg.themeID).ID
		m.setNotice(fmt.Sprintf("已保存设置：主题 %s · 单Turn %dM · Swap %dM · 磁盘 %dG · 休眠 %dm",
			ThemeByID(m.themeID).Name, msg.limits.MaxTurnFootprintMB, msg.limits.MaxSystemSwapMB,
			msg.limits.MinFreeDiskGB, msg.limits.IdleTerminalSleepMins), false)
		if m.isPopupMode() {
			m.touchWorkspaceFocusAfterPopup("", "")
			m.Close()
			return m, tea.Quit
		}
		return m, nil

	case cockpitFocusTickMsg:
		return m, m.applyExternalFocusTick()

	case sessionsLoadedMsg:
		if msg.err != nil {
			m.setNotice("加载 Session 列表失败: "+msg.err.Error(), true)
			return m, nil
		}
		prevTreeKey := ""
		if m.opts.WorkspaceMode && m.treeCursorInitialized {
			if n := m.selectedTreeNode(); n != nil {
				prevTreeKey = n.stableKey()
			}
		}
		m.sessions = msg.sessions
		if m.homeIdx > len(m.sessions) {
			m.homeIdx = len(m.sessions)
		}
		if len(m.sessions) == 0 {
			m.homeIdx = 0 // Highlight "+ 新建第一个 Hive Session..."
		}
		m.pickerIdx = 0
		for i, s := range m.sessions {
			if s.ID == m.sessionID {
				m.pickerIdx = i
				m.homeIdx = i
				break
			}
		}
		if m.modal == modalLaunchpad && m.launchNameInput.Value() == m.launchAutoPrefilled {
			fresh := m.nextAvailableSessionName()
			m.launchNameInput.SetValue(fresh)
			m.launchNameInput.CursorEnd()
			m.launchAutoPrefilled = fresh
		}
		if msg.openPicker {
			m.modal = modalSessionPicker
		}
		if m.isPopupMode() && strings.EqualFold(strings.TrimSpace(m.opts.PopupModalKind), "palette") {
			m.rebuildPaletteItems()
		}
		if m.opts.WorkspaceMode {
			var prefetch []tea.Cmd
			if !m.initialProjectsSeeded {
				m.initialProjectsSeeded = true
				hasAnyExpanded := false
				for _, exp := range m.expandedProjects {
					if exp {
						hasAnyExpanded = true
						break
					}
				}
				if !hasAnyExpanded {
					seedRepo := ""
					if m.sessionID != "" {
						if s := m.findSessionInList(m.sessionID); s != nil {
							seedRepo = normalizeProjectDir(s.RepoRoot)
						}
					}
					if seedRepo == "" {
						for _, s := range m.sessions {
							if s.Status == "active" {
								if nr := normalizeProjectDir(s.RepoRoot); nr != "" {
									seedRepo = nr
									break
								}
							}
						}
					}
					if seedRepo != "" {
						m.expandedProjects[seedRepo] = true
					}
				}
			}
			for _, s := range m.sessions {
				if m.expandedSessions[s.ID] {
					if _, ok := m.sessionStatuses[s.ID]; !ok {
						prefetch = append(prefetch, m.fetchSessionStatusCmd(s.ID))
					}
				}
			}
			if prevTreeKey != "" && m.selectTreeNodeByKey(prevTreeKey) {
				// Preserve exact cursor node (Project / Session / Retired group / +Add / +NewSession).
			} else {
				m.syncTreeCursorToActiveSelection()
			}
			if len(m.workspaceTreeNodes()) > 0 {
				m.treeCursorInitialized = true
			}
			if len(prefetch) > 0 {
				return m, tea.Batch(prefetch...)
			}
		}
		return m, nil

	case memberEventsLoadedMsg:
		if msg.err != nil {
			m.setNotice("读取事件流失败: "+msg.err.Error(), true)
			return m, nil
		}
		if cur := m.currentMember(); cur != nil && cur.Name == msg.memberName {
			m.liveEvents = msg.events
			m.liveScroll = -1
		}
		return m, nil

	case streamEventMsg:
		ev := msg.ev
		var cmds []tea.Cmd
		if m.mode == viewSession && ev.SessionID == m.sessionID {
			if ev.Kind == "resync" {
				cmds = append(cmds, m.silentSyncCmd(m.sessionID))
			} else {
				m.applyStreamEvent(ev)
			}
		}
		if m.subCh != nil {
			cmds = append(cmds, waitStreamEventCmd(m.subCh))
		}
		return m, tea.Batch(cmds...)

	case autoSyncTickMsg:
		if msg.token != m.syncToken || m.mode != viewSession || m.sessionID == "" {
			return m, nil
		}
		m.pulsePhase = !m.pulsePhase
		m.checkBinaryUpdated()
		nextTick := autoSyncTickCmd(msg.token)
		var tickCmds []tea.Cmd
		tickCmds = append(tickCmds, nextTick, m.sampleHostResourcesCmd())
		now := time.Now()
		if (m.isCockpitLeft() || m.opts.WorkspaceMode) &&
			(m.lastIdleSweepAt.IsZero() || now.Sub(m.lastIdleSweepAt) >= 30*time.Second) {
			m.lastIdleSweepAt = now
			if sweepCmd := m.reapIdleTmuxPanesCmd(now); sweepCmd != nil {
				tickCmds = append(tickCmds, sweepCmd)
			}
		}
		if m.syncInFlight {
			return m, tea.Batch(tickCmds...)
		}
		m.syncInFlight = true
		tickCmds = append(tickCmds, m.silentSyncCmd(m.sessionID))
		return m, tea.Batch(tickCmds...)

	case silentSyncLoadedMsg:
		m.syncInFlight = false
		if msg.err != nil {
			return m, nil
		}
		if m.mode != viewSession || m.sessionID == "" || msg.sessionID != m.sessionID {
			return m, nil
		}
		m.applySilentSync(msg)
		return m, nil

	case paneLaunchedMsg:
		if msg.err != nil {
			m.setNotice(fmt.Sprintf("分屏打开 %s 失败: %v（如需当前窗口直接打开请按 O）", msg.target, msg.err), true)
			return m, nil
		}
		switchHint := "按 ⌘[ 切回看板，按 z 暂时隐藏右侧分屏"
		if msg.layout == bootstrap.LayoutTab {
			switchHint = "按 Ctrl+Tab 或 ⌘1/⌘2 切回看板"
		} else if msg.backend == "tmux" {
			switchHint = "按 Ctrl-b ←/→ 切回看板，按 z 暂时隐藏右侧分屏"
		}
		var detail string
		switch msg.result {
		case "focused":
			detail = fmt.Sprintf("已切换聚焦至运行中的 %s", msg.target)
		case "replaced_split":
			detail = fmt.Sprintf("已在右侧分屏原位切换至 %s（旧角色分屏已收起）", msg.target)
		case "stacked_split":
			detail = fmt.Sprintf("已在右侧下方分屏打开 %s（上方 @coord 保持运行）", msg.target)
		case "created_tab":
			detail = fmt.Sprintf("已在新 Tab 打开 %s", msg.target)
		default:
			if msg.layout == bootstrap.LayoutTab {
				detail = fmt.Sprintf("已在新 Tab 打开 %s", msg.target)
			} else {
				detail = fmt.Sprintf("已在右侧分屏打开 %s", msg.target)
			}
		}
		m.setNotice(fmt.Sprintf("%s（%s）", detail, switchHint), false)
		return m, nil

	case actionResultMsg:
		if msg.err != nil {
			m.setNotice("操作失败: "+msg.err.Error(), true)
		} else if msg.notice != "" {
			m.setNotice(msg.notice, false)
		}
		if m.isPopupMode() && msg.err == nil {
			m.touchWorkspaceFocusAfterPopup("", "")
			m.Close()
			return m, tea.Quit
		}
		if msg.reload {
			if m.mode == viewSession && m.sessionID != "" {
				return m, tea.Batch(m.loadSnapshotCmd(m.sessionID, false), m.loadSessionsCmd(false))
			}
			return m, m.loadSessionsCmd(false)
		}
		return m, nil

	case decisionAnsweredMsg:
		if msg.err != nil {
			m.setNotice(fmt.Sprintf("决策卡 #%d 拍板失败: %v", msg.postSeq, msg.err), true)
			return m, nil
		}
		if msg.res.QuestionPost.Seq > 0 {
			m.upsertPostPreservingSelection(msg.res.QuestionPost)
		}
		if msg.res.AnswerPost.Seq > 0 {
			m.upsertPostPreservingSelection(msg.res.AnswerPost)
			if msg.res.AnswerPost.Seq > m.status.Session.LatestSeq {
				m.status.Session.LatestSeq = msg.res.AnswerPost.Seq
			}
		}
		if msg.res.Lease.SessionID != "" {
			m.applyLeaseUpdate(msg.res.Lease)
		}
		if msg.res.AnswerPost.Seq > 0 {
			m.setNotice(fmt.Sprintf("✓ 已对决策卡 #%d 拍板: [%s] %s (#%d)", msg.postSeq, msg.choice, msg.label, msg.res.AnswerPost.Seq), false)
		} else {
			m.setNotice(fmt.Sprintf("✓ 已对决策卡 #%d 拍板: [%s] %s", msg.postSeq, msg.choice, msg.label), false)
		}
		if m.mode == viewSession && m.sessionID != "" {
			return m, tea.Batch(m.loadSnapshotCmd(m.sessionID, false), m.loadSessionsCmd(false))
		}
		return m, nil

	case attachFinishedMsg:
		if msg.isCoord {
			if msg.err != nil {
				m.setNotice(fmt.Sprintf("原生 @coord 退出（%v）", msg.err), true)
			} else {
				m.setNotice("已从原生 @coord 返回主控台", false)
			}
			if m.sessionID != "" {
				return m, m.loadSnapshotCmd(m.sessionID, false)
			}
			return m, nil
		}
		if msg.err != nil {
			m.setNotice(fmt.Sprintf("接管 @%s 结束（%v）", msg.memberName, msg.err), true)
		} else {
			m.setNotice(fmt.Sprintf("已退出 @%s 接管，归还 hived 托管", msg.memberName), false)
		}
		return m, m.finishAttachCmd(msg.memberName)

	case tea.KeyMsg:
		m.checkBinaryUpdated()
		if m.confirmDel != nil {
			return m, m.handleConfirmDeleteKey(msg)
		}
		if m.cmdBarActive {
			return m, m.handleCommandBarKey(msg)
		}
		if m.modal != modalNone {
			return m, m.updateModal(msg)
		}
		if m.mode == viewHome {
			return m, m.handleHomeKey(msg)
		}
		return m, m.handleSessionKey(msg)
	}

	return m, nil
}

func (m *BoardModel) handleConfirmDeleteKey(msg tea.KeyMsg) tea.Cmd {
	target := m.confirmDel
	switch msg.String() {
	case "y", "Y", "enter":
		m.confirmDel = nil
		if target.kind == "session" {
			return m.deleteSessionCmd(target.id, target.name, false)
		}
		return m.removeWorkerCmd(target.name, false)
	case "f", "F":
		m.confirmDel = nil
		if target.kind == "session" {
			return m.deleteSessionCmd(target.id, target.name, true)
		}
		return m.removeWorkerCmd(target.name, true)
	case "n", "N", "esc", "q":
		m.confirmDel = nil
		m.setNotice("已取消删除", false)
		return nil
	case "ctrl+c":
		m.Close()
		return tea.Quit
	}
	return nil
}

func (m *BoardModel) openCommandBar(initial string) {
	m.cmdBarActive = true
	m.cmdInput = newTextInput("/new [名] | /open [名] | /rm [名] [-f] | /coord | /quit")
	m.cmdInput.Width = maxInt(24, m.width-14)
	m.cmdInput.SetValue(initial)
	m.cmdInput.CursorEnd()
	m.cmdInput.Focus()
}

func (m *BoardModel) handleCommandBarKey(msg tea.KeyMsg) tea.Cmd {
	switch msg.String() {
	case "ctrl+c":
		m.Close()
		return tea.Quit
	case "esc":
		m.cmdBarActive = false
		return nil
	case "enter":
		raw := strings.TrimSpace(m.cmdInput.Value())
		m.cmdBarActive = false
		if raw == "" {
			return nil
		}
		return m.executeCommandBar(raw)
	}
	var cmd tea.Cmd
	m.cmdInput, cmd = m.cmdInput.Update(msg)
	return cmd
}

func (m *BoardModel) executeCommandBar(raw string) tea.Cmd {
	if !strings.HasPrefix(raw, "/") {
		if m.mode == viewSession && m.sessionID != "" {
			target := "coord"
			if cur := m.currentMember(); cur != nil {
				target = cur.Name
			}
			body := raw
			if strings.HasPrefix(raw, "@") {
				parts := strings.SplitN(raw[1:], " ", 2)
				if len(parts) == 2 && strings.TrimSpace(parts[0]) != "" {
					target = strings.TrimSpace(parts[0])
					body = strings.TrimSpace(parts[1])
				}
			}
			return m.sendSteerCmd(target, body)
		}
		m.setNotice("大厅命令请以 / 开头，例如 /new my-task、/rm my-task、/open my-task", true)
		return nil
	}

	fields := strings.Fields(raw)
	cmdName := strings.ToLower(fields[0])
	args := fields[1:]

	switch cmdName {
	case "/q", "/quit", "/exit":
		m.Close()
		return tea.Quit

	case "/quit-all", "/stop-all":
		m.openConfirmQuitAllModal()
		return nil

	case "/home", "/sessions", "/ls":
		return m.returnToHomeCmd()

	case "/all":
		m.showAllRepos = !m.showAllRepos
		return m.loadSessionsCmd(false)

	case "/new":
		name := m.nextAvailableSessionName()
		drv := m.opts.DefaultDriver
		if drv == "" {
			drv = "agy"
		}
		if len(args) >= 1 {
			name = args[0]
		}
		if len(args) >= 2 {
			drv = strings.ToLower(args[1])
		}
		return m.createSessionCmd(name, drv, "", false)

	case "/open":
		if len(args) == 0 {
			if s := m.selectedHomeSession(); s != nil {
				return m.enterSessionCmd(s.ID, false)
			}
			m.setNotice("用法: /open <session_name_or_id>", true)
			return nil
		}
		if s := m.findSessionInList(args[0]); s != nil {
			return m.enterSessionCmd(s.ID, false)
		}
		return m.enterSessionCmd(args[0], false)

	case "/rm", "/delete", "/rm-session":
		force := false
		var targetArg string
		for _, a := range args {
			if a == "-f" || a == "--force" {
				force = true
			} else if targetArg == "" {
				targetArg = a
			}
		}
		if targetArg != "" {
			if s := m.findSessionInList(targetArg); s != nil {
				return m.deleteSessionCmd(s.ID, s.Name, force)
			}
			return m.deleteSessionCmd(targetArg, targetArg, force)
		}
		if m.mode == viewSession && m.sessionID != "" {
			return m.deleteSessionCmd(m.sessionID, m.status.Session.Name, force)
		}
		if s := m.selectedHomeSession(); s != nil {
			return m.deleteSessionCmd(s.ID, s.Name, force)
		}
		m.setNotice("未选中可删除的 Session，用法: /rm <session> [-f]", true)
		return nil

	case "/archive":
		if len(args) >= 1 {
			if s := m.findSessionInList(args[0]); s != nil {
				return m.archiveSessionCmd(s.ID, s.Name)
			}
			return m.archiveSessionCmd(args[0], args[0])
		}
		if m.mode == viewSession && m.sessionID != "" {
			return m.archiveSessionCmd(m.sessionID, m.status.Session.Name)
		}
		if s := m.selectedHomeSession(); s != nil {
			return m.archiveSessionCmd(s.ID, s.Name)
		}
		m.setNotice("未选中可归档的 Session", true)
		return nil

	case "/coord":
		if m.mode == viewHome {
			if s := m.selectedHomeSession(); s != nil {
				return m.enterSessionCmd(s.ID, true)
			}
			m.setNotice("请先选择一个 Session 再打开 @coord", true)
			return nil
		}
		return m.openCoordWithLayoutCmd(bootstrap.LayoutSplit, false)

	case "/tab":
		if m.mode != viewSession || m.sessionID == "" {
			m.setNotice("请先进入某个 Session 后使用 /tab [角色]", true)
			return nil
		}
		if len(args) >= 1 {
			if mem := m.findMemberByName(args[0]); mem != nil {
				return m.openMemberWithLayoutCmd(*mem, bootstrap.LayoutTab, false)
			}
			m.setNotice(fmt.Sprintf("未找到角色 @%s", strings.TrimPrefix(args[0], "@")), true)
			return nil
		}
		if cur := m.currentMember(); cur != nil {
			return m.openMemberWithLayoutCmd(*cur, bootstrap.LayoutTab, false)
		}
		return m.openCoordWithLayoutCmd(bootstrap.LayoutTab, false)

	case "/zoom":
		return m.toggleSplitZoomCmd()

	case "/close":
		if m.mode != viewSession || m.sessionID == "" {
			m.setNotice("请先进入某个 Session 后使用 /close [角色]", true)
			return nil
		}
		if len(args) >= 1 {
			if mem := m.findMemberByName(args[0]); mem != nil {
				return m.closeMemberPaneCmd(*mem)
			}
			m.setNotice(fmt.Sprintf("未找到角色 @%s", strings.TrimPrefix(args[0], "@")), true)
			return nil
		}
		return m.closeCurrentMemberPaneCmd()

	case "/add":
		if m.mode != viewSession || m.sessionID == "" {
			m.setNotice("请先进入某个 Session 后使用 /add <name> [agy|codex|claude|gemini|opencode|acp] [worker|verifier|monitor]", true)
			return nil
		}
		if len(args) < 1 {
			return m.openAddWorkerModal()
		}
		name := strings.TrimPrefix(args[0], "@")
		drv, role, ws := "codex", "worker", "worktree"
		if len(args) >= 2 {
			drv = args[1]
		}
		if len(args) >= 3 {
			role = args[2]
		}
		if len(args) >= 4 {
			ws = args[3]
		}
		return m.addWorkerCmd(name, role, drv, ws, "")

	case "/rm-worker":
		if m.mode != viewSession || m.sessionID == "" || len(args) < 1 {
			m.setNotice("用法: /rm-worker <name> [-f]", true)
			return nil
		}
		force := len(args) >= 2 && (args[1] == "-f" || args[1] == "--force")
		return m.removeWorkerCmd(strings.TrimPrefix(args[0], "@"), force)

	case "/lock":
		if m.mode != viewSession || m.sessionID == "" || len(args) < 1 {
			m.setNotice("用法: /lock <member>", true)
			return nil
		}
		return m.transferLockCmd(strings.TrimPrefix(args[0], "@"))

	case "/pause":
		if m.mode != viewSession || m.sessionID == "" || len(args) < 1 {
			m.setNotice("用法: /pause <member>", true)
			return nil
		}
		return m.setMemberStateCmd(strings.TrimPrefix(args[0], "@"), "hibernated", "manual_pause_cmd")

	case "/resume":
		if m.mode != viewSession || m.sessionID == "" || len(args) < 1 {
			m.setNotice("用法: /resume <member>", true)
			return nil
		}
		return m.setMemberStateCmd(strings.TrimPrefix(args[0], "@"), "waiting", "")

	case "/model":
		if m.mode != viewSession || m.sessionID == "" || len(args) < 1 {
			m.setNotice("用法: /model <member> [model]", true)
			return nil
		}
		model := ""
		if len(args) >= 2 {
			model = args[1]
		}
		return m.switchModelCmd(strings.TrimPrefix(args[0], "@"), model)

	case "/rename", "/mv":
		if m.mode != viewSession || m.sessionID == "" {
			m.setNotice("请先进入某个 Session 后使用 /rename <旧名> <新名>", true)
			return nil
		}
		if len(args) == 1 {
			cur := m.currentMember()
			if cur == nil || cur.Role == "coordinator" {
				m.setNotice("用法: /rename <旧名> <新名>（或先选中非 @coord 角色再输 /rename <新名>）", true)
				return nil
			}
			return m.renameMemberCmd(cur.Name, args[0])
		}
		if len(args) >= 2 {
			return m.renameMemberCmd(args[0], args[1])
		}
		m.setNotice("用法: /rename <旧名> <新名>", true)
		return nil

	case "/plan":
		if m.mode != viewSession || m.sessionID == "" {
			m.setNotice("请先进入某个 Session 后使用 /plan [目标标题]", true)
			return nil
		}
		if len(args) == 0 {
			m.selectPlanEntry()
			return nil
		}
		cur := m.parseCurrentPlan()
		return m.updatePlanCmd(strings.Join(args, " "), cur.GoalLine)

	case "/reload":
		return m.requestReloadCmd()

	case "/cockpit", "/3col":
		return m.requestCockpitCmd()

	case "/theme":
		if len(args) == 0 {
			m.openThemePickerModal()
			return nil
		}
		return m.applyAndPersistThemeCmd(args[0])

	case "/settings", "/config":
		return m.openSettingsAction()

	case "/help":
		return m.openHelpAction()

	case "/shell":
		return m.activateShellInCenterCmd()

	case "/file":
		if len(args) == 0 {
			return m.toggleCenterFileViewerCmd()
		}
		return m.openFilePreviewCmd(m.activeWorkspaceDir(), args[0], "file", true)

	case "/diff":
		if len(args) == 0 {
			return m.toggleCenterFileViewerCmd()
		}
		return m.openFilePreviewCmd(m.activeWorkspaceDir(), args[0], "diff", true)

	case "/add-project", "/project":
		if len(args) == 0 {
			return m.openAddProjectAction()
		}
		return m.addProjectDirCmd(strings.Join(args, " "))

	case "/palette", "/jump":
		return m.openPaletteAction()

	case "/memory", "/mem":
		return m.loadMemoryForViewerCmd()

	case "/triggers", "/trigger":
		return m.loadTriggersForViewerCmd()

	case "/peers", "/peer":
		return m.loadPeersCmd(true)

	case "/archive-memory", "/archive-mem":
		if m.sessionID == "" {
			m.setNotice("请先进入一个活跃 Session 后再归档沉淀记忆", true)
			return nil
		}
		if len(args) > 0 {
			return m.archiveSessionWithMemoryCmd(m.sessionID, m.status.Session.Name, strings.Join(args, " "))
		}
		m.openArchiveMemoryModal(m.sessionID, m.status.Session.Name)
		return nil

	default:
		m.setNotice(fmt.Sprintf("未知命令 %q（可用: /new /open /rm /memory /triggers /peers /archive-memory /help /settings /theme /shell /file /diff /add-project /palette /coord /cockpit /zoom /close /rename /plan /add /lock /pause /quit）", cmdName), true)
		return nil
	}
}

func (m *BoardModel) findSessionInList(selector string) *store.Session {
	for i := range m.sessions {
		s := &m.sessions[i]
		if s.ID == selector || s.Name == selector || strings.HasPrefix(s.ID, selector) {
			return s
		}
	}
	return nil
}

func (m *BoardModel) handleHomeKey(msg tea.KeyMsg) tea.Cmd {
	maxIdx := len(m.sessions) // last row is "+ 新建 Hive Session..."
	switch msg.String() {
	case "q", "ctrl+c":
		m.Close()
		return tea.Quit
	case "up", "k":
		if m.homeIdx > 0 {
			m.homeIdx--
		}
		return nil
	case "down", "j":
		if m.homeIdx < maxIdx {
			m.homeIdx++
		}
		return nil
	case "enter":
		if m.isHomeCreateSelected() {
			m.openLaunchpadModal()
			return nil
		}
		if s := m.selectedHomeSession(); s != nil {
			return m.enterSessionCmd(s.ID, false)
		}
		m.openLaunchpadModal()
		return nil
	case "c", "C":
		if s := m.selectedHomeSession(); s != nil {
			return m.enterSessionCmd(s.ID, true)
		}
		m.openLaunchpadModal()
		return nil
	case "m":
		if s := m.selectedHomeSession(); s != nil {
			m.cockpitSessionID = s.ID
			m.cockpitStartCoord = false
			m.Close()
			return tea.Quit
		}
		m.setNotice("请先选择一个 Session 再进入三列工作台", false)
		return nil
	case "b":
		if s := m.selectedHomeSession(); s != nil {
			prev := m.opts.PreferCockpit
			m.opts.PreferCockpit = false
			cmd := m.enterSessionCmd(s.ID, false)
			m.opts.PreferCockpit = prev
			return cmd
		}
		return nil
	case "D":
		sid := ""
		if s := m.selectedHomeSession(); s != nil {
			sid = s.ID
		}
		return m.launchDesktopCmd(sid)
	case "n", "N":
		m.openLaunchpadModal()
		return nil
	case "d", "x", "backspace":
		if s := m.selectedHomeSession(); s != nil {
			m.confirmDel = &deleteTarget{kind: "session", id: s.ID, name: s.Name}
		} else {
			m.setNotice("请先将光标移到某个已有 Session 上再删除", false)
		}
		return nil
	case "A":
		if s := m.selectedHomeSession(); s != nil {
			return m.archiveSessionCmd(s.ID, s.Name)
		}
		return nil
	case "a":
		m.showAllRepos = !m.showAllRepos
		m.homeIdx = 0
		return m.loadSessionsCmd(false)
	case "/":
		m.openCommandBar("/")
		return nil
	case "ctrl+,", ",":
		return m.openSettingsAction()
	case "?":
		return m.openHelpAction()
	case "r":
		m.setNotice("正在刷新 Session 列表...", false)
		return m.loadSessionsCmd(false)
	case "R":
		return m.requestReloadCmd()
	}
	return nil
}

func (m *BoardModel) handleSessionKey(msg tea.KeyMsg) tea.Cmd {
	switch msg.String() {
	case "ctrl+c":
		m.Close()
		return tea.Quit
	case "ctrl+k":
		return m.openPaletteAction()
	case "ctrl+t":
		m.openThemePickerModal()
		return nil
	case "ctrl+,", ",":
		return m.openSettingsAction()
	case "?":
		return m.openHelpAction()
	case "+", "ctrl+o":
		return m.openAddProjectAction()
	case "T":
		return m.activateShellInCenterCmd()
	case "f":
		return m.toggleCenterFileViewerCmd()
	}

	if handled, cmd := m.handleCenterViewerKey(msg); handled {
		return cmd
	}
	if handled, cmd := m.handleWorkspaceTreeKey(msg); handled {
		return cmd
	}
	if handled, cmd := m.handleFilesTabKey(msg); handled {
		return cmd
	}
	if handled, cmd := m.handleBoardDecisionShortcut(msg); handled {
		return cmd
	}

	switch msg.String() {
	case "Q":
		m.openConfirmQuitAllModal()
		return nil

	case "q":
		if m.isCockpitLeft() {
			if m.opts.WorkspaceMode {
				tmuxSess := m.cockpitTmuxSession()
				return func() tea.Msg {
					_ = cockpit.WriteExitIntent(cockpit.WorkspaceTmuxSession, "quit")
					_ = cockpit.DetachWorkspace(tmuxSess)
					return nil
				}
			}
			if m.sessionID != "" {
				sid := m.sessionID
				return func() tea.Msg {
					_ = cockpit.WriteExitIntent(sid, "quit")
					_ = cockpit.DetachClient(sid)
					return nil
				}
			}
		}
		// Esc returns to Home Lobby; q quits directly.
		m.Close()
		return tea.Quit

	case "esc":
		if m.activeTab == tabBoard && m.boardExpanded {
			m.boardExpanded = false
			m.detailScroll = 0
			return nil
		}
		if m.opts.WorkspaceMode {
			// Zero-jump workspace: never bounce back to legacy Home Lobby on Esc.
			if !m.isCockpitRight() && !m.isCockpitCenter() && m.focusPane == focusRight {
				m.focusPane = focusLeft
			}
			return nil
		}
		if m.isCockpitLeft() && m.sessionID != "" {
			sid := m.sessionID
			return func() tea.Msg {
				_ = cockpit.WriteExitIntent(sid, "home")
				_ = cockpit.DetachClient(sid)
				return nil
			}
		}
		if m.isCockpitRight() || m.isCockpitCenter() {
			return nil
		}
		return m.returnToHomeCmd()

	case "m":
		if m.isCockpitLeft() {
			if m.currentMember() != nil {
				m.openMemberMenuModal()
			}
			return nil
		}
		if !m.isCockpitRight() && !m.isCockpitCenter() {
			return m.requestCockpitCmd()
		}
		return nil

	case " ", ".":
		if m.isCockpitLeft() && m.focusPane == focusLeft && m.currentMember() != nil {
			m.openMemberMenuModal()
		}
		return nil

	case "D":
		return m.launchDesktopCmd(m.sessionID)

	case "left", "h":
		if m.isCockpitMode() {
			return nil
		}
		m.focusPane = focusLeft
		return nil

	case "right":
		if m.isCockpitMode() {
			return nil
		}
		m.focusPane = focusRight
		return nil

	case "tab":
		m.boardExpanded = false
		if m.hasSimplifiedRightTabs() {
			switch m.activeTab {
			case tabFiles:
				m.activeTab = tabGit
				return m.reloadActiveGitCmd(true)
			case tabGit:
				m.activeTab = tabBoard
				return nil
			default:
				m.activeTab = tabFiles
				return m.reloadFileTreeCmd()
			}
		}
		switch m.activeTab {
		case tabLive:
			m.activeTab = tabBoard
		case tabBoard:
			m.activeTab = tabGit
			return m.reloadActiveGitCmd(true)
		case tabGit:
			m.activeTab = tabFiles
			return m.reloadFileTreeCmd()
		default:
			m.activeTab = tabLive
		}
		return nil

	case "1":
		if m.hasSimplifiedRightTabs() {
			m.activeTab = tabFiles
			m.boardExpanded = false
			m.inlineViewerOpen = false
			m.focusPane = focusRight
			return m.reloadFileTreeCmd()
		}
		m.activeTab = tabLive
		m.boardExpanded = false
		m.inlineViewerOpen = false
		return nil

	case "2":
		if m.hasSimplifiedRightTabs() {
			m.activeTab = tabGit
			m.boardExpanded = false
			m.inlineViewerOpen = false
			m.gitScroll = 0
			m.gitFileIdx = 0
			m.focusPane = focusRight
			return m.reloadActiveGitCmd(true)
		}
		m.activeTab = tabBoard
		m.boardExpanded = false
		m.inlineViewerOpen = false
		m.focusPane = focusRight
		return nil

	case "3":
		if m.hasSimplifiedRightTabs() {
			m.activeTab = tabBoard
			m.boardExpanded = false
			m.inlineViewerOpen = false
			m.focusPane = focusRight
			return nil
		}
		m.activeTab = tabGit
		m.boardExpanded = false
		m.inlineViewerOpen = false
		m.gitScroll = 0
		m.gitFileIdx = 0
		m.focusPane = focusRight
		return m.reloadActiveGitCmd(true)

	case "4":
		if m.hasSimplifiedRightTabs() {
			return nil
		}
		m.activeTab = tabFiles
		m.boardExpanded = false
		m.inlineViewerOpen = false
		m.focusPane = focusRight
		return m.reloadFileTreeCmd()

	case "p":
		m.selectPlanEntry()
		return m.publishCockpitFocusCmd()

	case "[":
		if m.isCockpitMode() {
			return m.toggleLeftSidebarCmd()
		}
		curW := m.effectiveRosterWidth()
		if curW > minRosterWidth {
			m.rosterWidth = maxInt(minRosterWidth, curW-2)
		}
		m.setNotice(fmt.Sprintf("左侧团队面板宽度: %d 列（按 [ / ] 可微调，拖动分屏保持固定）", m.effectiveRosterWidth()), false)
		return nil

	case "]":
		if m.isCockpitMode() {
			return m.toggleSplitZoomCmd()
		}
		curW := m.effectiveRosterWidth()
		if curW < maxRosterWidth {
			m.rosterWidth = minInt(maxRosterWidth, curW+2)
		}
		m.setNotice(fmt.Sprintf("左侧团队面板宽度: %d 列（按 [ / ] 可微调，拖动分屏保持固定）", m.effectiveRosterWidth()), false)
		return nil

	case "up", "k":
		if m.focusPane == focusLeft {
			if m.selectedMember > 0 {
				m.selectedMember--
				m.liveScroll = -1
				m.planScroll = 0
				m.gitScroll = 0
				var cmds []tea.Cmd
				if cur := m.currentMember(); cur != nil {
					cmds = append(cmds, m.loadMemberEventsCmd(m.sessionID, cur.Name))
					cmds = append(cmds, m.loadGitContextCmd(cur.Name, m.activeTab == tabGit))
				}
				if c := m.publishCockpitFocusCmd(); c != nil {
					cmds = append(cmds, c)
				}
				return tea.Batch(cmds...)
			}
			return nil
		}
		if m.activeTab == tabBoard {
			if m.boardExpanded {
				if m.detailScroll > 0 {
					m.detailScroll--
				}
			} else if m.selectedPost > 0 {
				m.selectedPost--
				m.detailScroll = 0
			}
			return nil
		}
		if m.activeTab == tabGit {
			flatFiles := flattenGitChangedFiles(m.gitCtx)
			if len(flatFiles) > 0 && m.gitFileIdx > 0 {
				m.gitFileIdx--
				return nil
			}
			if m.gitScroll > 0 {
				m.gitScroll--
			}
			return nil
		}
		if m.isPlanSelected() {
			if m.planScroll > 0 {
				m.planScroll--
			}
			return nil
		}
		// tabLive scroll up
		if m.liveScroll < 0 {
			m.liveScroll = maxInt(0, len(m.liveEvents)-10)
		} else if m.liveScroll > 0 {
			m.liveScroll--
		}
		return nil

	case "down", "j":
		if m.focusPane == focusLeft {
			maxIdx := len(m.status.Members) + 1 // N="+ 添加角色...", N+1="📋 全局计划 (PLAN)"
			if m.selectedMember < maxIdx {
				m.selectedMember++
				m.liveScroll = -1
				m.planScroll = 0
				m.gitScroll = 0
				var cmds []tea.Cmd
				if m.isPlanSelected() || m.isAddMemberSelected() {
					if m.hasSimplifiedRightTabs() {
						if m.isPlanSelected() {
							m.activeTab = tabBoard
						}
					} else {
						m.activeTab = tabLive
					}
					m.boardExpanded = false
					if c := m.publishCockpitFocusCmd(); c != nil {
						cmds = append(cmds, c)
					}
					return tea.Batch(cmds...)
				}
				if cur := m.currentMember(); cur != nil {
					cmds = append(cmds, m.loadMemberEventsCmd(m.sessionID, cur.Name))
					cmds = append(cmds, m.loadGitContextCmd(cur.Name, m.activeTab == tabGit))
				}
				if c := m.publishCockpitFocusCmd(); c != nil {
					cmds = append(cmds, c)
				}
				return tea.Batch(cmds...)
			}
			return nil
		}
		if m.activeTab == tabBoard {
			if m.boardExpanded {
				m.detailScroll++
			} else if m.selectedPost < len(m.posts)-1 {
				m.selectedPost++
				m.detailScroll = 0
			}
			return nil
		}
		if m.activeTab == tabGit {
			flatFiles := flattenGitChangedFiles(m.gitCtx)
			if len(flatFiles) > 0 && m.gitFileIdx < len(flatFiles)-1 {
				m.gitFileIdx++
				return nil
			}
			m.gitScroll++
			return nil
		}
		if m.isPlanSelected() {
			m.planScroll++
			return nil
		}
		// tabLive scroll down
		if m.liveScroll >= 0 {
			m.liveScroll++
		}
		return nil

	case "enter":
		if m.focusPane == focusLeft {
			if m.isAddMemberSelected() {
				return m.openAddWorkerModal()
			}
			if m.isPlanSelected() {
				m.openEditPlanModal()
				return nil
			}
			cur := m.currentMember()
			if cur == nil {
				return nil
			}
			// In the 3-column cockpit left roster, Enter directly opens/focuses the selected member's native CLI in the center column!
			if m.isCockpitLeft() {
				return m.openMemberWithLayoutCmd(*cur, bootstrap.LayoutSplit, false)
			}
			m.openMemberMenuModal()
			return nil
		}
		if m.isPlanSelected() && (m.activeTab == tabLive || (m.hasSimplifiedRightTabs() && m.activeTab == tabBoard)) {
			m.openEditPlanModal()
			return nil
		}
		// Right pane Enter: toggle expanded post detail when in Board tab, or open Diff in center when in Git tab.
		if m.activeTab == tabGit {
			flatFiles := flattenGitChangedFiles(m.gitCtx)
			if len(flatFiles) > 0 {
				idx := m.gitFileIdx
				if idx < 0 || idx >= len(flatFiles) {
					idx = 0
				}
				return m.openFilePreviewCmd(flatFiles[idx].WorkDir, flatFiles[idx].Path, "diff", true)
			}
		}
		if m.activeTab == tabBoard && len(m.posts) > 0 {
			m.boardExpanded = !m.boardExpanded
			m.detailScroll = 0
		}
		return nil

	case "v":
		if (m.focusPane == focusRight || m.isCockpitRight()) && m.activeTab == tabGit {
			flatFiles := flattenGitChangedFiles(m.gitCtx)
			if len(flatFiles) > 0 {
				idx := m.gitFileIdx
				if idx < 0 || idx >= len(flatFiles) {
					idx = 0
				}
				return m.openFilePreviewCmd(flatFiles[idx].WorkDir, flatFiles[idx].Path, "file", true)
			}
		}
		return nil

	case "o":
		if m.isAddMemberSelected() {
			return m.openAddWorkerModal()
		}
		return m.attachCurrentMemberWithLayoutCmd(bootstrap.LayoutSplit, false)

	case "t":
		if m.isAddMemberSelected() {
			return m.openAddWorkerModal()
		}
		return m.attachCurrentMemberWithLayoutCmd(bootstrap.LayoutTab, false)

	case "c", "C":
		return m.openCoordWithLayoutCmd(bootstrap.LayoutSplit, false)

	case "z", "Z":
		return m.toggleSplitZoomCmd()

	case "w":
		return m.closeCurrentMemberPaneCmd()

	case "O":
		return m.attachCurrentMemberWithLayoutCmd(bootstrap.LayoutSplit, true)

	case "n":
		if m.sessionID != "" {
			return m.openAddWorkerAction()
		}
		return nil

	case "i", "@":
		if m.sessionID != "" {
			m.openQuickSteerModal()
		}
		return nil

	case "/":
		m.openCommandBar("/")
		return nil

	case "r":
		if m.sessionID != "" {
			m.setNotice("正在刷新...", false)
			return m.loadSnapshotCmd(m.sessionID, false)
		}
		return nil

	case "R":
		return m.requestReloadCmd()
	}
	return nil
}

func (m *BoardModel) applyStreamEvent(ev daemon.StreamEvent) {
	switch ev.Kind {
	case "post":
		if ev.Post != nil {
			m.upsertPostPreservingSelection(*ev.Post)
			if ev.Post.Seq > m.status.Session.LatestSeq {
				m.status.Session.LatestSeq = ev.Post.Seq
			}
			if ev.Post.Verdict != "" {
				m.status.Session.Verdict = ev.Post.Verdict
			}
		}
		if ev.Lease != nil {
			m.applyLeaseUpdate(*ev.Lease)
		}
		if ev.Summary != "" {
			m.setNotice(ev.Summary, false)
		}

	case "lock":
		if ev.Lease != nil {
			m.applyLeaseUpdate(*ev.Lease)
		}
		if ev.Summary != "" {
			m.setNotice(ev.Summary, false)
		}

	case "plan":
		if ev.PlanJSON != "" {
			m.status.Session.PlanJSON = ev.PlanJSON
		}
		if ev.Summary != "" {
			m.setNotice(ev.Summary, false)
		}

	case "member":
		if ev.Member != nil {
			hadMembers := len(m.status.Members) > 0
			wasPlan := hadMembers && m.isPlanSelected()
			wasAdd := hadMembers && m.isAddMemberSelected()
			prevMemberName := ""
			if hadMembers {
				if cur := m.currentMember(); cur != nil {
					prevMemberName = cur.Name
					if ev.OldMemberName != "" && prevMemberName == ev.OldMemberName {
						prevMemberName = ev.Member.Name
					}
				}
			}
			prevTreeKey := ""
			if m.opts.WorkspaceMode && m.treeCursorInitialized {
				if n := m.selectedTreeNode(); n != nil {
					prevTreeKey = n.stableKey()
					if ev.OldMemberName != "" && prevTreeKey == "mem:"+m.sessionID+":"+ev.OldMemberName {
						prevTreeKey = "mem:" + m.sessionID + ":" + ev.Member.Name
					}
				}
			}

			updated := false
			for i := range m.status.Members {
				if m.status.Members[i].Name == ev.Member.Name || (ev.OldMemberName != "" && m.status.Members[i].Name == ev.OldMemberName) {
					m.status.Members[i] = *ev.Member
					updated = true
					break
				}
			}
			if !updated {
				m.status.Members = append(m.status.Members, *ev.Member)
			}
			m.status.Members = SortMembersForDisplay(m.status.Members)
			if m.sessionID != "" {
				m.sessionStatuses[m.sessionID] = m.status
			}
			if hadMembers {
				m.reanchorSelectedMember(wasPlan, wasAdd, prevMemberName)
			}
			if prevTreeKey != "" {
				m.selectTreeNodeByKey(prevTreeKey)
			}
		}
		if ev.Lease != nil {
			m.applyLeaseUpdate(*ev.Lease)
			if m.sessionID != "" {
				m.sessionStatuses[m.sessionID] = m.status
			}
		}
		if ev.Summary != "" {
			m.setNotice(ev.Summary, false)
		}

	case "turn_event":
		if cur := m.currentMember(); cur != nil && cur.Name == ev.MemberName {
			m.liveEvents = append(m.liveEvents, store.TurnEvent{
				SessionID:  ev.SessionID,
				TurnID:     ev.TurnID,
				MemberName: ev.MemberName,
				Kind:       ev.EventKind,
				Summary:    ev.Summary,
				Detail:     ev.Detail,
				CreatedAt:  ev.TS,
			})
			if len(m.liveEvents) > 300 {
				m.liveEvents = m.liveEvents[len(m.liveEvents)-300:]
			}
		}
	}
}

func (m *BoardModel) applySilentSync(msg silentSyncLoadedMsg) {
	hadMembers := len(m.status.Members) > 0
	wasPlan := hadMembers && m.isPlanSelected()
	wasAdd := hadMembers && m.isAddMemberSelected()
	prevMemberName := ""
	if hadMembers {
		if cur := m.currentMember(); cur != nil {
			prevMemberName = cur.Name
		}
	}
	prevTreeKey := ""
	if m.opts.WorkspaceMode && m.treeCursorInitialized {
		if n := m.selectedTreeNode(); n != nil {
			prevTreeKey = n.stableKey()
		}
	}

	msg.status.Members = SortMembersForDisplay(msg.status.Members)
	m.status = msg.status
	if msg.sessionID != "" {
		m.sessionStatuses[msg.sessionID] = msg.status
	}
	cp := msg.status.Session
	m.lastSession = &cp

	if hadMembers {
		m.reanchorSelectedMember(wasPlan, wasAdd, prevMemberName)
	}

	if msg.hasSessions {
		m.sessions = msg.sessions
	}
	if prevTreeKey != "" {
		m.selectTreeNodeByKey(prevTreeKey)
	}
	if msg.hasPosts {
		m.replacePostsPreservingSelection(msg.posts)
	}
	if msg.hasEvents && msg.memberName != "" {
		if cur := m.currentMember(); cur != nil && cur.Name == msg.memberName {
			m.liveEvents = msg.events
			if m.liveScroll >= len(m.liveEvents) {
				if len(m.liveEvents) == 0 {
					m.liveScroll = -1
				} else {
					m.liveScroll = len(m.liveEvents) - 1
				}
			}
		}
	}
}

func (m *BoardModel) replacePostsPreservingSelection(newPosts []store.BoardPost) {
	var anchorSeq int
	if (m.selectedPost > 0 || m.boardExpanded) && len(m.posts) > 0 {
		if cur := m.currentPost(); cur != nil {
			anchorSeq = cur.Seq
		}
	}
	m.posts = newPosts
	if len(m.posts) == 0 {
		m.selectedPost = 0
		m.boardExpanded = false
		m.detailScroll = 0
		return
	}
	if anchorSeq > 0 {
		for i := range m.posts {
			if m.posts[i].Seq == anchorSeq {
				m.selectedPost = len(m.posts) - 1 - i
				return
			}
		}
	}
	if m.selectedPost >= len(m.posts) {
		m.selectedPost = len(m.posts) - 1
	}
	if m.selectedPost < 0 {
		m.selectedPost = 0
	}
}

func (m *BoardModel) upsertPostPreservingSelection(post store.BoardPost) {
	for i := range m.posts {
		if m.posts[i].Seq == post.Seq {
			m.posts[i] = post
			return
		}
	}
	var anchorSeq int
	if (m.selectedPost > 0 || m.boardExpanded) && len(m.posts) > 0 {
		if cur := m.currentPost(); cur != nil {
			anchorSeq = cur.Seq
		}
	}
	inserted := false
	for i := range m.posts {
		if post.Seq < m.posts[i].Seq {
			m.posts = append(m.posts[:i], append([]store.BoardPost{post}, m.posts[i:]...)...)
			inserted = true
			break
		}
	}
	if !inserted {
		m.posts = append(m.posts, post)
	}
	if anchorSeq > 0 {
		for i := range m.posts {
			if m.posts[i].Seq == anchorSeq {
				m.selectedPost = len(m.posts) - 1 - i
				return
			}
		}
	}
}

func (m *BoardModel) View() string {
	w := m.width
	h := m.height
	if w <= 0 {
		w = 100
	}
	if h <= 0 {
		h = 30
	}
	// Never inflate width/height above real terminal dimensions; only guard degenerate zero/tiny sizes.
	if w < 20 {
		w = 20
	}
	if h < 10 {
		h = 10
	}

	if m.confirmDel != nil {
		return clampFrame(m.renderConfirmDelModal(w, h), w, h)
	}
	if m.modal != modalNone {
		return clampFrame(m.renderModal(w, h), w, h)
	}
	if m.mode == viewHome {
		return m.renderHomeView(w, h)
	}
	if m.isCockpitLeft() {
		return m.renderCockpitLeftView(w, h)
	}
	if m.isCockpitRight() {
		return m.renderCockpitRightView(w, h)
	}
	if m.isCockpitCenter() {
		return m.renderCockpitCenterPlaceholderView(w, h)
	}

	headerLines := m.renderSessionHeaderLines(w)
	footerLines := m.renderBottomBarLines(w, false)
	if h >= 14 {
		footerLines = append([]string{m.renderCompactStatusBarLine(w)}, footerLines...)
	}
	bodyH := h - len(headerLines) - len(footerLines)
	if bodyH < 6 {
		bodyH = 6
	}

	renderLeft := func(lw, lh int) string {
		if m.opts.WorkspaceMode {
			return renderWorkspaceTreeBox(m, lw, lh)
		}
		return renderRosterBox(m, lw, lh)
	}

	var bodyStr string
	wantLeft := m.effectiveRosterWidth()
	if w >= wantLeft+1+minRightPaneWidth {
		leftW := wantLeft
		rightW := w - leftW - 1
		leftBox := renderLeft(leftW, bodyH)
		rightBox := m.renderRightBox(rightW, bodyH)
		bodyStr = joinColumnsExact(leftBox, rightBox, leftW, rightW, 1, bodyH)
	} else if w >= minRosterWidth+1+minRightPaneWidth {
		leftW := w - minRightPaneWidth - 1
		rightW := minRightPaneWidth
		leftBox := renderLeft(leftW, bodyH)
		rightBox := m.renderRightBox(rightW, bodyH)
		bodyStr = joinColumnsExact(leftBox, rightBox, leftW, rightW, 1, bodyH)
	} else {
		// Extreme narrow fallback (< 49 cols): stack roster cleanly above Live/Board.
		topH := maxInt(6, bodyH*38/100)
		if topH > bodyH-5 {
			topH = maxInt(4, bodyH/2)
		}
		botH := bodyH - topH
		topBox := renderLeft(w, topH)
		botBox := m.renderRightBox(w, botH)
		bodyStr = topBox + "\n" + botBox
	}

	var frame []string
	frame = append(frame, headerLines...)
	frame = append(frame, strings.Split(bodyStr, "\n")...)
	frame = append(frame, footerLines...)
	return clampFrame(strings.Join(frame, "\n"), w, h)
}

func (m *BoardModel) hasSimplifiedRightTabs() bool {
	return m.opts.WorkspaceMode || m.isCockpitMode()
}

func (m *BoardModel) renderRightBox(width, height int) string {
	if m.inlineViewerOpen && !m.isCockpitRight() && !m.isCockpitCenter() {
		return renderCenterCodeViewerBox(m, width, height)
	}
	switch m.activeTab {
	case tabBoard:
		return renderBoardBox(m, width, height)
	case tabGit:
		return renderGitBox(m, width, height)
	case tabFiles:
		return renderFilesBox(m, width, height)
	default:
		if m.hasSimplifiedRightTabs() {
			return renderFilesBox(m, width, height)
		}
		return renderLiveBox(m, width, height)
	}
}

func (m *BoardModel) renderSessionHeaderLines(width int) []string {
	working, activeTotal := activeMemberCounts(m.status.Members)
	sessLabel := m.sessionID
	if m.status.Session.Name != "" {
		sessLabel = m.status.Session.Name
		if width >= 90 {
			sessLabel = fmt.Sprintf("%s (%s)", m.status.Session.Name, m.status.Session.ID)
		}
	}
	if sessLabel == "" {
		sessLabel = "(未选择)"
	}

	lockStr := formatMultiRepoLeaseSummaryHeader(m.status, maxInt(14, width/3))

	line1 := fmt.Sprintf("%s %s  %s  %s  %s",
		styleBrand.Render("HIVE"),
		styleHeaderMeta.Render(sessLabel),
		styleMuted.Render("["+emptyOrDash(m.status.Session.Phase)+"]"),
		lockStr,
		styleMuted.Render(fmt.Sprintf("● %d/%d", working, activeTotal)),
	)

	liveTab := styleTabInactive.Render("[1] 实时动态")
	boardTab := styleTabInactive.Render(fmt.Sprintf("[2] 留言板(%d)", len(m.posts)))
	gitLabel := "[3] Git"
	if m.gitCtx.IsGit && m.gitCtx.Branch != "" {
		gitLabel = fmt.Sprintf("[3] Git(⎇%s)", truncateANSI(m.gitCtx.Branch, 16))
	}
	gitTab := styleTabInactive.Render(gitLabel)
	filesTab := styleTabInactive.Render("[4] 文件")
	switch m.activeTab {
	case tabLive:
		liveTab = styleTabActive.Render("[1] 实时动态")
	case tabBoard:
		boardTab = styleTabActive.Render(fmt.Sprintf("[2] 留言板(%d)", len(m.posts)))
	case tabGit:
		gitTab = styleTabActive.Render(gitLabel)
	case tabFiles:
		filesTab = styleTabActive.Render("[4] 文件")
	}

	noticePart := ""
	if m.notice != "" {
		if m.noticeIsErr {
			noticePart = "  " + styleError.Render("✗ "+m.notice)
		} else {
			noticePart = "  " + styleOK.Render("· "+m.notice)
		}
	}
	line2 := liveTab + " " + boardTab + " " + gitTab + " " + filesTab + noticePart

	return []string{
		padRightANSI(line1, width),
		padRightANSI(line2, width),
	}
}

func (m *BoardModel) effectiveRosterWidth() int {
	if m.rosterWidth < minRosterWidth {
		return defaultRosterWidth
	}
	if m.rosterWidth > maxRosterWidth {
		return maxRosterWidth
	}
	return m.rosterWidth
}

func (m *BoardModel) currentMember() *store.Member {
	if m.selectedMember < 0 || m.selectedMember >= len(m.status.Members) {
		return nil
	}
	return &m.status.Members[m.selectedMember]
}

func (m *BoardModel) isAddMemberSelected() bool {
	return m.selectedMember == len(m.status.Members)
}

func (m *BoardModel) isPlanSelected() bool {
	return m.selectedMember == len(m.status.Members)+1
}

func (m *BoardModel) selectPlanEntry() {
	m.selectedMember = len(m.status.Members) + 1
	if m.hasSimplifiedRightTabs() {
		m.activeTab = tabBoard
	} else {
		m.activeTab = tabLive
	}
	m.boardExpanded = false
	m.planScroll = 0
}

func (m *BoardModel) parseCurrentPlan() store.PlanSpec {
	var spec store.PlanSpec
	if raw := strings.TrimSpace(m.status.Session.PlanJSON); raw != "" && raw != "{}" {
		_ = json.Unmarshal([]byte(raw), &spec)
	}
	return spec
}

func (m *BoardModel) currentPost() *store.BoardPost {
	if len(m.posts) == 0 {
		return nil
	}
	idx := len(m.posts) - 1 - m.selectedPost
	if idx < 0 || idx >= len(m.posts) {
		idx = len(m.posts) - 1
	}
	return &m.posts[idx]
}

func (m *BoardModel) returnToHomeCmd() tea.Cmd {
	if m.status.Session.ID != "" {
		cp := m.status.Session
		m.lastSession = &cp
	}
	m.stopSubscription()
	m.mode = viewHome
	m.modal = modalNone
	m.confirmDel = nil
	m.boardExpanded = false
	return m.loadSessionsCmd(false)
}

func (m *BoardModel) enterSessionCmd(sid string, openCoord bool) tea.Cmd {
	if m.opts.PreferCockpit && m.opts.CockpitRole == "" {
		m.cockpitSessionID = sid
		m.cockpitStartCoord = openCoord
		m.Close()
		return tea.Quit
	}
	m.mode = viewSession
	m.sessionID = sid
	m.selectedMember = 0
	m.selectedPost = 0
	m.focusPane = focusLeft
	if m.hasSimplifiedRightTabs() {
		m.activeTab = tabFiles
	} else {
		m.activeTab = tabLive
	}
	m.boardExpanded = false
	m.liveScroll = -1
	m.detailScroll = 0
	m.liveEvents = nil
	m.posts = nil
	m.setNotice("已进入 Session "+sid, false)
	return tea.Batch(
		m.loadSnapshotCmd(sid, openCoord),
		m.startSubscriptionCmd(sid),
		m.startAutoSyncCmd(),
	)
}

func (m *BoardModel) createSessionCmd(name, coordDriver, coordModel string, openCoord bool) tea.Cmd {
	repoRoot := m.effectiveRepoRoot()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		var res store.CreateSessionResult
		err := m.client.Call(ctx, "session.create", daemon.CreateSessionParams{
			Name:        name,
			RepoRoot:    repoRoot,
			CoordDriver: coordDriver,
			CoordModel:  coordModel,
		}, &res)
		return sessionCreatedMsg{res: res, openCoord: openCoord, err: err}
	}
}

func (m *BoardModel) deleteSessionCmd(sid, name string, force bool) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := m.client.Call(ctx, "session.delete", daemon.SessionIDParams{
			SessionID: sid,
			Force:     force,
		}, nil)
		return sessionDeletedMsg{sessionID: sid, name: name, err: err}
	}
}

func (m *BoardModel) archiveSessionCmd(sid, name string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := m.client.Call(ctx, "session.archive", daemon.SessionIDParams{SessionID: sid}, nil)
		return actionResultMsg{notice: fmt.Sprintf("已归档 Session %s (%s)", name, sid), err: err, reload: true}
	}
}

type archiveSessionWithMemoryParams struct {
	SessionID  string `json:"session_id"`
	MemoryNote string `json:"memory_note"`
}

func (m *BoardModel) archiveSessionWithMemoryCmd(sid, name, note string) tea.Cmd {
	if strings.TrimSpace(sid) == "" {
		m.setNotice("请先选择要归档的 Session", true)
		return nil
	}
	cleanNote := strings.TrimSpace(note)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var res map[string]any
		err := m.client.Call(ctx, "session.archive", archiveSessionWithMemoryParams{
			SessionID:  sid,
			MemoryNote: cleanNote,
		}, &res)
		notice := fmt.Sprintf("已归档 Session %s (%s) 并沉淀长期记忆至 .hive/MEMORY.md", name, sid)
		if ver, ok := res["memory_version"]; ok && ver != nil {
			notice = fmt.Sprintf("已归档 Session %s (%s) 并沉淀记忆至 .hive/MEMORY.md (v%v)", name, sid, ver)
		}
		return actionResultMsg{notice: notice, err: err, reload: true}
	}
}

func (m *BoardModel) loadPeersCmd(openModal bool) tea.Cmd {
	if m.client == nil {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		var peers []remote.PeerConfig
		err := m.client.Call(ctx, "peer.list", nil, &peers)
		return peersLoadedMsg{peers: peers, openModal: openModal, err: err}
	}
}

func (m *BoardModel) loadMemoryForViewerCmd() tea.Cmd {
	if m.client == nil {
		return nil
	}
	sid := m.sessionID
	repoRoot := m.activeProjectRoot()
	if strings.TrimSpace(sid) == "" && strings.TrimSpace(repoRoot) == "" {
		m.setNotice("当前未关联项目目录或 Session，无法读取 .hive/MEMORY.md", true)
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		var doc memory.MemoryDoc
		err := m.client.Call(ctx, "memory.read", daemon.MemoryReadParams{
			SessionID: sid,
			RepoRoot:  repoRoot,
		}, &doc)
		return memoryLoadedMsg{doc: doc, repoRoot: repoRoot, err: err}
	}
}

func (m *BoardModel) loadAtlasForViewerCmd(explicitRepo string) tea.Cmd {
	repoRoot := strings.TrimSpace(explicitRepo)
	if repoRoot == "" {
		repoRoot = m.activeProjectRoot()
	}
	if repoRoot == "" {
		m.setNotice("当前未关联项目目录，无法读取 .hive/ATLAS.md", true)
		return nil
	}
	return func() tea.Msg {
		if m.client != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			var doc memory.AtlasDoc
			err := m.client.Call(ctx, "atlas.read", daemon.AtlasReadParams{
				SessionID: m.sessionID,
				RepoRoot:  repoRoot,
			}, &doc)
			if err == nil {
				return atlasLoadedMsg{doc: doc, repoRoot: repoRoot}
			}
		}
		doc, err := memory.ReadAtlas(repoRoot)
		var val memory.AtlasDoc
		if doc != nil {
			val = *doc
		}
		return atlasLoadedMsg{doc: val, repoRoot: repoRoot, err: err}
	}
}

func (m *BoardModel) buildAtlasCmd(explicitRepo string, deep bool) tea.Cmd {
	repoRoot := strings.TrimSpace(explicitRepo)
	if repoRoot == "" {
		repoRoot = m.activeProjectRoot()
	}
	if repoRoot == "" {
		m.setNotice("当前未关联项目目录，无法生成 .hive/ATLAS.md", true)
		return nil
	}
	subRepos := m.status.Session.SubRepos
	if normalizeProjectDir(repoRoot) != normalizeProjectDir(m.status.Session.RepoRoot) {
		subRepos = nil
	}
	m.setNotice("正在生成项目拓扑图谱 (L0 静态扫描 + 异步 L1 精炼)...", false)
	return func() tea.Msg {
		if m.client != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			var doc memory.AtlasDoc
			err := m.client.Call(ctx, "atlas.build", daemon.AtlasBuildParams{
				RepoRoot: repoRoot,
				SubRepos: subRepos,
				Deep:     deep,
				Async:    true,
			}, &doc)
			if err == nil {
				return atlasBuiltMsg{doc: doc, repoRoot: repoRoot}
			}
		}
		doc, err := memory.BuildL0Atlas(repoRoot, subRepos)
		var val memory.AtlasDoc
		if doc != nil {
			val = *doc
		}
		return atlasBuiltMsg{doc: val, repoRoot: repoRoot, err: err}
	}
}

func (m *BoardModel) loadTriggersForViewerCmd() tea.Cmd {
	if m.client == nil {
		return nil
	}
	sid := m.sessionID
	if strings.TrimSpace(sid) == "" {
		m.setNotice("请先进入一个活跃 Session 再查看自动触发器", true)
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		var list []store.Trigger
		err := m.client.Call(ctx, "trigger.list", daemon.TriggerListParams{
			SessionID: sid,
		}, &list)
		return triggersLoadedMsg{sessionID: sid, triggers: list, err: err}
	}
}

func (m *BoardModel) removeWorkerCmd(memberName string, force bool) tea.Cmd {
	sid := m.sessionID
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := m.client.Call(ctx, "worker.remove", daemon.RemoveWorkerParams{
			SessionID: sid,
			Name:      memberName,
			Force:     force,
		}, nil)
		return actionResultMsg{notice: fmt.Sprintf("已移除成员 @%s", memberName), err: err, reload: true}
	}
}

func (m *BoardModel) openCoordCmd(forceInPlace bool) tea.Cmd {
	return m.openCoordWithLayoutCmd(bootstrap.LayoutSplit, forceInPlace)
}

func (m *BoardModel) openCoordWithLayoutCmd(layout bootstrap.LaunchLayout, forceInPlace bool) tea.Cmd {
	if m.sessionID == "" {
		return nil
	}
	var coord *store.Member
	for i := range m.status.Members {
		if m.status.Session.IsLeadMember(&m.status.Members[i]) {
			coord = &m.status.Members[i]
			break
		}
	}
	if coord == nil {
		m.setNotice("当前 Session 未找到主控成员", true)
		return nil
	}
	if m.isCockpitLeft() && layout == bootstrap.LayoutSplit && !forceInPlace {
		return m.openMemberWithLayoutCmd(*coord, layout, forceInPlace)
	}

	if !forceInPlace {
		exe, err := os.Executable()
		if err != nil {
			exe = "hive"
		}
		marker := "hive-coord:" + m.sessionID
		extraEnv := map[string]string{
			"HIVE_SESSION_ID": m.sessionID,
			"HIVE_AGENT_NAME": coord.Name,
			"HIVE_AGENT":      coord.Name,
			"HIVE_GOVERNANCE": m.status.Session.EffectiveGovernance(false),
			"HIVE_ATLAS_PATH": memory.AtlasPath(m.status.Session.RepoRoot),
		}
		plan := bootstrap.PlanPaneOrTabWithEnv(
			[]string{exe, "coord", "-s", m.sessionID},
			m.status.Session.RepoRoot,
			marker,
			layout,
			extraEnv,
		)
		if !plan.Supported {
			m.setNotice(plan.ManualGuide+"（或按 O 在当前窗口进入）", false)
			return nil
		}
		m.setNotice("正在打开原生分屏 @"+coord.Name+"...", false)
		return func() tea.Msg {
			res, launchErr := bootstrap.LaunchPaneOrTab(plan)
			return paneLaunchedMsg{
				target:  "@" + coord.Name,
				backend: plan.Backend,
				layout:  layout,
				result:  res,
				err:     launchErr,
			}
		}
	}

	// Explicit in-place open requested by user (O).
	argv, workDir, err := bootstrap.BuildCoordCommand(m.status.Session, *coord)
	if err != nil {
		m.setNotice(err.Error(), true)
		return nil
	}
	binPath, err := exec.LookPath(argv[0])
	if err != nil {
		m.setNotice(fmt.Sprintf("未找到原生 CLI %q，请确认已在 PATH 中", argv[0]), true)
		return nil
	}
	cmd := exec.Command(binPath, argv[1:]...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	cmd.Env = append(os.Environ(),
		"HIVE_SESSION_ID="+m.sessionID,
		"HIVE_AGENT_NAME="+coord.Name,
		"HIVE_AGENT="+coord.Name,
		"HIVE_GOVERNANCE="+m.status.Session.EffectiveGovernance(false),
		"HIVE_ATLAS_PATH="+memory.AtlasPath(m.status.Session.RepoRoot),
	)
	return tea.ExecProcess(cmd, func(execErr error) tea.Msg {
		return attachFinishedMsg{memberName: coord.Name, isCoord: true, err: execErr}
	})
}

func (m *BoardModel) startSubscriptionCmd(sid string) tea.Cmd {
	m.stopSubscription()
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan daemon.StreamEvent, 64)
	m.subCancel = cancel
	m.subCh = ch
	go func() {
		_ = m.client.Subscribe(ctx, sid, func(ev daemon.StreamEvent) {
			select {
			case ch <- ev:
			default:
			}
		})
	}()
	return waitStreamEventCmd(ch)
}

func waitStreamEventCmd(ch <-chan daemon.StreamEvent) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return nil
		}
		return streamEventMsg{ev: ev}
	}
}

func (m *BoardModel) startAutoSyncCmd() tea.Cmd {
	m.syncToken++
	m.syncInFlight = false
	return autoSyncTickCmd(m.syncToken)
}

func autoSyncTickCmd(token int) tea.Cmd {
	return tea.Tick(autoSyncInterval, func(time.Time) tea.Msg {
		return autoSyncTickMsg{token: token}
	})
}

func (m *BoardModel) silentSyncCmd(sid string) tea.Cmd {
	memberName := ""
	if cur := m.currentMember(); cur != nil {
		memberName = cur.Name
	}
	includeSessions := m.opts.WorkspaceMode
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()

		var st store.SessionStatus
		if err := m.client.Call(ctx, "session.status", daemon.SessionIDParams{SessionID: sid}, &st); err != nil {
			return silentSyncLoadedMsg{sessionID: sid, err: err}
		}

		var posts []store.BoardPost
		postsErr := m.client.Call(ctx, "board.read", daemon.ReadParams{
			SessionID: sid,
			SinceSeq:  0,
			Limit:     500,
			FullBody:  true,
		}, &posts)

		targetMember := memberName
		if targetMember == "" && len(st.Members) > 0 {
			targetMember = st.Members[0].Name
		}
		var events []store.TurnEvent
		var hasEvents bool
		if targetMember != "" {
			if err := m.client.Call(ctx, "turn.events", daemon.ListTurnEventsParams{
				SessionID:  sid,
				MemberName: targetMember,
				Limit:      120,
			}, &events); err == nil {
				hasEvents = true
			}
		}

		var sessions []store.Session
		var hasSessions bool
		if includeSessions {
			if err := m.client.Call(ctx, "session.list", daemon.ListSessionsParams{
				IncludeAll: true,
			}, &sessions); err == nil {
				hasSessions = true
			}
		}

		return silentSyncLoadedMsg{
			sessionID:   sid,
			memberName:  targetMember,
			status:      st,
			posts:       posts,
			hasPosts:    postsErr == nil,
			events:      events,
			hasEvents:   hasEvents,
			sessions:    sessions,
			hasSessions: hasSessions,
		}
	}
}

func (m *BoardModel) loadSnapshotCmd(sid string, openCoord bool) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var st store.SessionStatus
		if err := m.client.Call(ctx, "session.status", daemon.SessionIDParams{SessionID: sid}, &st); err != nil {
			return snapshotLoadedMsg{sessionID: sid, err: err}
		}
		var posts []store.BoardPost
		_ = m.client.Call(ctx, "board.read", daemon.ReadParams{
			SessionID: sid,
			SinceSeq:  0,
			Limit:     500,
			FullBody:  true,
		}, &posts)

		var events []store.TurnEvent
		if len(st.Members) > 0 {
			idx := m.selectedMember
			if idx < 0 || idx >= len(st.Members) {
				idx = 0
			}
			_ = m.client.Call(ctx, "turn.events", daemon.ListTurnEventsParams{
				SessionID:  sid,
				MemberName: st.Members[idx].Name,
				Limit:      120,
			}, &events)
		}
		return snapshotLoadedMsg{sessionID: sid, status: st, posts: posts, events: events, openCoord: openCoord}
	}
}

func (m *BoardModel) loadMemberEventsCmd(sid, memberName string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var events []store.TurnEvent
		err := m.client.Call(ctx, "turn.events", daemon.ListTurnEventsParams{
			SessionID:  sid,
			MemberName: memberName,
			Limit:      120,
		}, &events)
		return memberEventsLoadedMsg{memberName: memberName, events: events, err: err}
	}
}

func (m *BoardModel) loadSessionsCmd(openPicker bool) tea.Cmd {
	repoRoot := m.effectiveRepoRoot()
	includeAll := m.opts.WorkspaceMode || m.showAllRepos || openPicker || repoRoot == ""
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var list []store.Session
		err := m.client.Call(ctx, "session.list", daemon.ListSessionsParams{
			RepoRoot:   repoRoot,
			IncludeAll: includeAll,
		}, &list)
		return sessionsLoadedMsg{sessions: list, openPicker: openPicker, err: err}
	}
}

func (m *BoardModel) togglePauseCmd(mem *store.Member) tea.Cmd {
	targetState := "hibernated"
	reason := "manual_pause_tui"
	if mem.State == "hibernated" || mem.State == "failed" {
		targetState = "waiting"
		reason = ""
	}
	return m.setMemberStateCmd(mem.Name, targetState, reason)
}

func (m *BoardModel) setMemberStateCmd(name, targetState, reason string) tea.Cmd {
	sid := m.sessionID
	msgText := fmt.Sprintf("已将 @%s 状态置为 %s", name, targetState)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := m.client.Call(ctx, "worker.state", daemon.WorkerStateParams{
			SessionID: sid,
			Name:      name,
			State:     targetState,
			Reason:    reason,
		}, nil)
		return actionResultMsg{notice: msgText, err: err, reload: true}
	}
}

func (m *BoardModel) transferLockCmd(target string) tea.Cmd {
	sid := m.sessionID
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := m.client.Call(ctx, "lock.transfer", daemon.TransferLockParams{
			SessionID: sid,
			Actor:     "human",
			ToMember:  target,
			Reason:    "manual transfer via hive board",
		}, nil)
		return actionResultMsg{notice: fmt.Sprintf("已将写锁切至 @%s", target), err: err, reload: true}
	}
}

func (m *BoardModel) switchModelCmd(memberName, model string) tea.Cmd {
	sid := m.sessionID
	label := model
	if label == "" {
		label = "CLI 默认"
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := m.client.Call(ctx, "worker.model", daemon.WorkerModelParams{
			SessionID: sid,
			Name:      memberName,
			Model:     model,
		}, nil)
		return actionResultMsg{notice: fmt.Sprintf("已将 @%s 模型切为 %s", memberName, label), err: err, reload: true}
	}
}

func (m *BoardModel) renameMemberCmd(oldName, newName string) tea.Cmd {
	sid := m.sessionID
	oldClean := strings.TrimPrefix(strings.TrimSpace(oldName), "@")
	newClean := strings.TrimPrefix(strings.TrimSpace(newName), "@")
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := m.client.Call(ctx, "worker.rename", daemon.RenameWorkerParams{
			SessionID: sid,
			OldName:   oldClean,
			NewName:   newClean,
		}, nil)
		return actionResultMsg{
			notice: fmt.Sprintf("已将角色 @%s 重命名为 @%s（原生会话与写锁已无缝保留）", oldClean, newClean),
			err:    err,
			reload: true,
		}
	}
}

func (m *BoardModel) updatePlanCmd(goalTitle, goalLine string) tea.Cmd {
	sid := m.sessionID
	cur := m.parseCurrentPlan()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := m.client.Call(ctx, "session.plan_update", daemon.PlanUpdateParams{
			SessionID: sid,
			Actor:     "human",
			GoalTitle: strings.TrimSpace(goalTitle),
			GoalLine:  strings.TrimSpace(goalLine),
			Tasks:     cur.Tasks,
			Threads:   cur.Threads,
		}, nil)
		return actionResultMsg{
			notice: "已更新当前 Session 的全局计划 (PLAN)",
			err:    err,
			reload: true,
		}
	}
}

func (m *BoardModel) handleBoardDecisionShortcut(msg tea.KeyMsg) (bool, tea.Cmd) {
	key := msg.String()
	if len(key) != 1 || key[0] < '1' || key[0] > '9' {
		return false, nil
	}
	if m.isCockpitLeft() || m.isCockpitCenter() || m.inlineViewerOpen {
		return false, nil
	}
	if m.focusPane != focusRight && !m.isCockpitRight() {
		return false, nil
	}
	if m.activeTab != tabBoard || m.sessionID == "" {
		return false, nil
	}
	post := m.currentPost()
	if post == nil || len(post.Options) == 0 || strings.TrimSpace(post.AnsweredOption) != "" {
		return false, nil
	}
	idx := int(key[0] - '0')
	if idx < 1 || idx > len(post.Options) {
		return false, nil
	}
	return true, m.answerDecisionCmd(post, idx)
}

func (m *BoardModel) answerDecisionCmd(post *store.BoardPost, optionIdx int) tea.Cmd {
	if m.sessionID == "" || post == nil || optionIdx < 1 || optionIdx > len(post.Options) {
		return nil
	}
	sid := m.sessionID
	postSeq := post.Seq
	choice := fmt.Sprintf("%d", optionIdx)
	label := decisionOptionDisplayLabel(post.Options[optionIdx-1], optionIdx-1)
	m.setNotice(fmt.Sprintf("正在对决策卡 #%d 拍板 [%s] %s...", postSeq, choice, label), false)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var res daemon.AnswerDecisionResult
		err := m.client.Call(ctx, "board.answer", daemon.AnswerDecisionParams{
			SessionID: sid,
			PostSeq:   postSeq,
			Actor:     "human",
			Choice:    choice,
		}, &res)
		return decisionAnsweredMsg{
			postSeq: postSeq,
			choice:  choice,
			label:   label,
			res:     res,
			err:     err,
		}
	}
}

func (m *BoardModel) applyLeaseUpdate(lease store.WriteLease) {
	if len(m.status.Leases) > 0 {
		updated := false
		for i := range m.status.Leases {
			if m.status.Leases[i].RepoRoot == lease.RepoRoot || (lease.RepoRoot == "" && m.status.Leases[i].RepoRoot == m.status.Session.RepoRoot) {
				m.status.Leases[i] = lease
				updated = true
				break
			}
		}
		if !updated && strings.TrimSpace(lease.RepoRoot) != "" {
			m.status.Leases = append(m.status.Leases, lease)
		}
	}
	if lease.RepoRoot == "" || m.status.Lease.RepoRoot == "" || lease.RepoRoot == m.status.Lease.RepoRoot || lease.RepoRoot == m.status.Session.RepoRoot {
		m.status.Lease = lease
	}
}

func (m *BoardModel) sendSteerCmd(target, text string) tea.Cmd {
	sid := m.sessionID
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := m.client.Call(ctx, "board.post", daemon.PostParams{
			SessionID: sid,
			Author:    "human",
			Mentions:  []string{target},
			Type:      "HUMAN_STEER",
			Title:     fmt.Sprintf("人工插话 -> @%s", target),
			Body:      text,
			LockTo:    "keep",
		}, nil)
		return actionResultMsg{notice: fmt.Sprintf("已向 @%s 发送插话指令", target), err: err, reload: true}
	}
}

func (m *BoardModel) addWorkerCmd(name, role, drv, ws, model string) tea.Cmd {
	return m.addWorkerWithPathCmd(name, role, drv, ws, model, "")
}

func (m *BoardModel) addWorkerWithPathCmd(name, role, drv, ws, model, extPath string) tea.Cmd {
	return m.addWorkerWithOptionsCmd(name, role, drv, ws, model, extPath, "", "")
}

func (m *BoardModel) addWorkerWithOptionsCmd(name, role, drv, ws, model, extPath, primaryRepo, remotePeer string) tea.Cmd {
	return m.addWorkerFullCmd(name, role, drv, ws, model, extPath, primaryRepo, remotePeer, "", "")
}

func (m *BoardModel) addWorkerFullCmd(name, role, drv, ws, model, extPath, primaryRepo, remotePeer, lifecycle, scopePath string) tea.Cmd {
	sid := m.sessionID
	if role == "" {
		role = "worker"
	}
	if drv == "" {
		drv = "codex"
	}
	if ws == "" {
		ws = "inherit"
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := m.client.Call(ctx, "worker.add", daemon.AddWorkerParams{
			SessionID:     sid,
			Name:          name,
			Role:          role,
			Driver:        drv,
			Model:         model,
			WorkspaceMode: ws,
			WorktreePath:  strings.TrimSpace(extPath),
			ScopePath:     strings.TrimSpace(scopePath),
			Lifecycle:     strings.TrimSpace(lifecycle),
			CreatedBy:     "human",
			PrimaryRepo:   strings.TrimSpace(primaryRepo),
			RemotePeer:    strings.TrimSpace(remotePeer),
		}, nil)
		return actionResultMsg{notice: fmt.Sprintf("已添加成员 @%s (%s/%s)", name, role, drv), err: err, reload: true}
	}
}

func (m *BoardModel) loadGitContextCmd(memberName string, includeDiff bool) tea.Cmd {
	sid := m.sessionID
	targetDir := m.status.Session.RepoRoot
	if memberName != "" {
		if mem := m.findMemberByName(memberName); mem != nil && strings.TrimSpace(mem.WorktreePath) != "" {
			targetDir = mem.WorktreePath
		}
	}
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
			// Seamless fallback when connected to an older pre-M1 hived daemon without restarting it.
			gc = worktree.InspectGitContext(targetDir, includeDiff)
		}
		return gitCtxLoadedMsg{memberName: memberName, ctx: gc}
	}
}

func (m *BoardModel) requestCockpitCmd() tea.Cmd {
	sid := m.sessionID
	if sid == "" {
		if s := m.selectedHomeSession(); s != nil {
			sid = s.ID
		}
	}
	if sid == "" {
		m.setNotice("请先选择或创建一个 Hive Session 再进入三列工作台", true)
		return nil
	}
	m.cockpitSessionID = sid
	m.Close()
	return tea.Quit
}

func (m *BoardModel) findMemberByName(name string) *store.Member {
	target := strings.TrimPrefix(strings.TrimSpace(name), "@")
	for i := range m.status.Members {
		if m.status.Members[i].Name == target {
			return &m.status.Members[i]
		}
	}
	return nil
}

func (m *BoardModel) attachCurrentMemberCmd(forceInPlace bool) tea.Cmd {
	return m.attachCurrentMemberWithLayoutCmd(bootstrap.LayoutSplit, forceInPlace)
}

func (m *BoardModel) attachCurrentMemberWithLayoutCmd(layout bootstrap.LaunchLayout, forceInPlace bool) tea.Cmd {
	mem := m.currentMember()
	if mem == nil {
		return nil
	}
	return m.openMemberWithLayoutCmd(*mem, layout, forceInPlace)
}

func (m *BoardModel) openMemberWithLayoutCmd(mem store.Member, layout bootstrap.LaunchLayout, forceInPlace bool) tea.Cmd {
	wasSlept := m.markMemberPaneActive(m.sessionID, mem.Name, time.Now())
	isWorkingWorker := mem.Role != "coordinator" && strings.EqualFold(strings.TrimSpace(mem.State), "working")
	if m.isCockpitLeft() && layout == bootstrap.LayoutSplit && !forceInPlace {
		exe, err := os.Executable()
		if err != nil {
			exe = "hive"
		}
		sid := m.sessionID
		tmuxSess := m.cockpitTmuxSession()
		workDir := m.status.Session.RepoRoot
		if mem.WorktreePath != "" {
			workDir = mem.WorktreePath
		}
		m.centerMode = "agent"
		st := m.buildCurrentFocusState()
		wsMode := m.opts.WorkspaceMode
		doneNotice := fmt.Sprintf("已在中间列激活 @%s 原生 CLI（按 F1/Alt+← 或鼠标点击返回左栏）", mem.Name)
		if wasSlept {
			doneNotice = fmt.Sprintf("已秒级无损唤醒 @%s（--resume 续接原会话）", mem.Name)
			m.setNotice(doneNotice, false)
		} else if isWorkingWorker {
			doneNotice = fmt.Sprintf("已在中间列打开 @%s（实时跟随无头执行，结束后自动切入原生 CLI）", mem.Name)
			m.setNotice(doneNotice, false)
		} else {
			m.setNotice("正在中列唤起 @"+mem.Name+" 原生 CLI...", false)
		}
		return func() tea.Msg {
			if wsMode {
				_ = cockpit.WriteWorkspaceFocus(st)
			}
			_, aerr := cockpit.ActivateMemberInWorkspace(exe, tmuxSess, sid, workDir, mem.Name, mem.Role == "coordinator")
			return actionResultMsg{
				notice: doneNotice,
				err:    aerr,
				reload: true,
			}
		}
	}
	if mem.Role == "coordinator" {
		return m.openCoordWithLayoutCmd(layout, forceInPlace)
	}
	if !forceInPlace {
		exe, err := os.Executable()
		if err != nil {
			exe = "hive"
		}
		marker := fmt.Sprintf("hive-open:%s:%s", m.sessionID, mem.Name)
		extraEnv := map[string]string{
			"HIVE_SESSION_ID": m.sessionID,
			"HIVE_AGENT_NAME": mem.Name,
			"HIVE_AGENT":      mem.Name,
			"HIVE_GOVERNANCE": m.status.Session.EffectiveGovernance(false),
			"HIVE_ATLAS_PATH": memory.AtlasPath(m.status.Session.RepoRoot),
		}
		plan := bootstrap.PlanPaneOrTabWithEnv(
			[]string{exe, "open", "-s", m.sessionID, mem.Name},
			m.status.Session.RepoRoot,
			marker,
			layout,
			extraEnv,
		)
		if !plan.Supported {
			m.setNotice(plan.ManualGuide, false)
			return nil
		}
		targetName := "@" + mem.Name
		if isWorkingWorker {
			if layout == bootstrap.LayoutTab {
				m.setNotice("正在新 Tab 打开 "+targetName+"（实时跟随无头执行，结束后自动切入原生 CLI）...", false)
			} else {
				m.setNotice("正在右侧分屏打开 "+targetName+"（实时跟随无头执行，结束后自动切入原生 CLI）...", false)
			}
		} else if layout == bootstrap.LayoutTab {
			m.setNotice("正在新 Tab 打开 "+targetName+" 原生会话...", false)
		} else {
			m.setNotice("正在右侧分屏切换至 "+targetName+" 原生会话...", false)
		}
		return func() tea.Msg {
			res, launchErr := bootstrap.LaunchPaneOrTab(plan)
			return paneLaunchedMsg{
				target:  targetName,
				backend: plan.Backend,
				layout:  layout,
				result:  res,
				err:     launchErr,
			}
		}
	}
	argv, workDir, err := bootstrap.BuildAttachCommand(m.status.Session, mem)
	if err != nil {
		m.setNotice(err.Error(), true)
		return nil
	}
	binPath, err := exec.LookPath(argv[0])
	if err != nil {
		m.setNotice(fmt.Sprintf("未找到可执行文件 %q", argv[0]), true)
		return nil
	}
	cmd := exec.Command(binPath, argv[1:]...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	memberName := mem.Name
	return tea.ExecProcess(cmd, func(execErr error) tea.Msg {
		return attachFinishedMsg{memberName: memberName, err: execErr}
	})
}

type sidebarToggledMsg struct {
	side   string // "left" | "right"
	result string // "hidden" | "shown" | ...
	err    error
}

func (m *BoardModel) toggleLeftSidebarCmd() tea.Cmd {
	if !m.isCockpitMode() || (!m.opts.WorkspaceMode && m.sessionID == "") {
		return nil
	}
	tmuxSess := m.cockpitTmuxSession()
	fn := m.toggleLeftFn
	if fn == nil {
		fn = cockpit.ToggleLeftSidebarInSession
	}
	return func() tea.Msg {
		res, err := fn(tmuxSess)
		return sidebarToggledMsg{side: "left", result: res, err: err}
	}
}

func (m *BoardModel) toggleSplitZoomCmd() tea.Cmd {
	if (m.isCockpitLeft() || m.isCockpitRight() || m.isCockpitCenter()) && (m.opts.WorkspaceMode || m.sessionID != "") {
		tmuxSess := m.cockpitTmuxSession()
		fn := m.toggleRightFn
		if fn == nil {
			fn = cockpit.ToggleRightInspectorInSession
		}
		return func() tea.Msg {
			res, err := fn(tmuxSess)
			return sidebarToggledMsg{side: "right", result: res, err: err}
		}
	}
	plan := bootstrap.PlanToggleSplitZoom()
	if !plan.Supported {
		m.setNotice(plan.ManualGuide, false)
		return nil
	}
	m.setNotice("正在切换右侧分屏隐藏/展开...", false)
	return func() tea.Msg {
		res, err := bootstrap.LaunchPaneOrTab(plan)
		if err != nil {
			return actionResultMsg{err: err}
		}
		if res == "no_split" {
			return actionResultMsg{notice: "当前未检测到右侧分屏（选中角色按 Enter 或 o 可打开）"}
		}
		return actionResultMsg{notice: "已切换右侧分屏隐藏/展开（后台原生会话保持运行，再按 z 恢复）"}
	}
}

func (m *BoardModel) closeCurrentMemberPaneCmd() tea.Cmd {
	mem := m.currentMember()
	if mem == nil {
		m.setNotice("请先在左侧选中要关闭分屏的角色", false)
		return nil
	}
	return m.closeMemberPaneCmd(*mem)
}

func (m *BoardModel) closeMemberPaneCmd(mem store.Member) tea.Cmd {
	if m.sessionID == "" {
		return nil
	}
	if m.isCockpitLeft() {
		sid := m.sessionID
		tmuxSess := m.cockpitTmuxSession()
		kind := "agent"
		if m.centerMode == "shell" {
			kind = "shell"
		}
		return func() tea.Msg {
			res, err := cockpit.CloseCenterPaneInWorkspace(tmuxSess, sid, mem.Name, kind)
			if err != nil {
				return actionResultMsg{err: err}
			}
			if res == "closed" {
				return actionResultMsg{
					notice: fmt.Sprintf("已关闭中列 @%s 交互终端（上下文已保留，后台自动唤醒保持开启）", mem.Name),
					reload: true,
				}
			}
			return actionResultMsg{notice: fmt.Sprintf("@%s 当前未在中列打开交互终端", mem.Name)}
		}
	}
	marker := fmt.Sprintf("hive-open:%s:%s", m.sessionID, mem.Name)
	if mem.Role == "coordinator" {
		marker = "hive-coord:" + m.sessionID
	}
	plan := bootstrap.PlanCloseCompanion(marker)
	if !plan.Supported {
		m.setNotice(plan.ManualGuide, false)
		return nil
	}
	m.setNotice(fmt.Sprintf("正在关闭 @%s 的伴生分屏...", mem.Name), false)
	return func() tea.Msg {
		res, err := bootstrap.LaunchPaneOrTab(plan)
		if err != nil {
			return actionResultMsg{err: err}
		}
		if res == "closed" {
			return actionResultMsg{
				notice: fmt.Sprintf("已关闭 @%s 的伴生分屏（会话记录已保存在本地，下次打开自动续接）", mem.Name),
				reload: mem.Role != "coordinator",
			}
		}
		return actionResultMsg{
			notice: fmt.Sprintf("未发现已打开的 @%s 伴生分屏（如需暂时收起整个右侧区域请按 z）", mem.Name),
			reload: mem.Role != "coordinator",
		}
	}
}

func (m *BoardModel) launchDesktopCmd(sid string) tea.Cmd {
	m.setNotice("正在打开 Hive Desktop 原生桌面工作台...", false)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		hiveExe, err := os.Executable()
		if err != nil || strings.TrimSpace(hiveExe) == "" {
			hiveExe = "hive"
		}
		args := []string{"desktop"}
		if strings.TrimSpace(sid) != "" {
			args = append(args, "--session", sid)
		}
		cmd := exec.CommandContext(ctx, hiveExe, args...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			msg := strings.TrimSpace(string(out))
			if msg != "" {
				return actionResultMsg{err: fmt.Errorf("%s", msg)}
			}
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			notice: "已打开 Hive Desktop 原生桌面工作台（后台会话保持运行）",
		}
	}
}

func (m *BoardModel) finishAttachCmd(memberName string) tea.Cmd {
	return func() tea.Msg {
		return actionResultMsg{reload: true}
	}
}

// RunBoard runs the interactive `hive board` BubbleTea program until the user exits (without stopping hived).
func RunBoard(ctx context.Context, client *daemon.Client, initialSessionID string, openPickerOnStart bool) error {
	mode := "home"
	if openPickerOnStart {
		mode = "picker"
	} else if initialSessionID != "" {
		mode = ""
	}
	_, err := RunConsole(ctx, client, BoardOptions{
		InitialSessionID: initialSessionID,
		StartMode:        mode,
	})
	return err
}

// RunBoardWithOptions starts the `hive` TUI control room with explicit startup options.
func RunBoardWithOptions(ctx context.Context, client *daemon.Client, opts BoardOptions) error {
	_, err := RunConsole(ctx, client, opts)
	return err
}

// RunConsole runs the full `hive` console and returns the exit summary for terminal printing after exit.
func RunConsole(ctx context.Context, client *daemon.Client, opts BoardOptions) (*ExitSummary, error) {
	model := NewBoardModelWithOptions(client, opts)
	defer model.Close()
	p := tea.NewProgram(
		model,
		tea.WithAltScreen(),
		tea.WithReportFocus(),
		tea.WithMouseAllMotion(),
		tea.WithContext(ctx),
	)
	_, err := p.Run()
	return model.ExitSummary(), err
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
