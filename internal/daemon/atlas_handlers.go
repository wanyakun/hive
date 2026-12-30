package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/driver"
	"github.com/wanyakun/hive/internal/memory"
	"github.com/wanyakun/hive/internal/store"
	"github.com/wanyakun/hive/internal/worktree"
)

// AtlasReadParams defines parameters for the `atlas.read` RPC.
type AtlasReadParams struct {
	SessionID string `json:"session_id,omitempty"`
	RepoRoot  string `json:"repo_root,omitempty"`
}

// AtlasWriteParams defines parameters for the `atlas.write` RPC.
type AtlasWriteParams struct {
	SessionID string `json:"session_id,omitempty"`
	RepoRoot  string `json:"repo_root,omitempty"`
	Content   string `json:"content"`
	Level     string `json:"level,omitempty"`
}

// AtlasBuildParams defines parameters for the `atlas.build` RPC.
type AtlasBuildParams struct {
	SessionID string              `json:"session_id,omitempty"`
	RepoRoot  string              `json:"repo_root,omitempty"`
	SubRepos  []store.SubRepoSpec `json:"sub_repos,omitempty"`
	Deep      bool                `json:"deep,omitempty"`
	Async     bool                `json:"async,omitempty"`
}

// HandleAtlasRPC dispatches `atlas.read`, `atlas.write`, and `atlas.build`.
func (s *Server) HandleAtlasRPC(ctx context.Context, req RPCRequest) (RPCResponse, bool) {
	switch req.Method {
	case "atlas.read":
		doc, err := s.handleAtlasRead(ctx, req.Params)
		if err != nil {
			return errResp(req.ID, err), true
		}
		return okResp(req.ID, doc), true

	case "atlas.write":
		doc, err := s.handleAtlasWrite(ctx, req.Params)
		if err != nil {
			return errResp(req.ID, err), true
		}
		return okResp(req.ID, doc), true

	case "atlas.build":
		doc, err := s.handleAtlasBuild(ctx, req.Params)
		if err != nil {
			return errResp(req.ID, err), true
		}
		return okResp(req.ID, doc), true

	default:
		return RPCResponse{}, false
	}
}

func (s *Server) resolveAtlasTarget(ctx context.Context, sessionID, repoRoot string) (string, string, []store.SubRepoSpec, error) {
	sid := strings.TrimSpace(sessionID)
	root := strings.TrimSpace(repoRoot)
	var subRepos []store.SubRepoSpec
	if sid != "" {
		sess, err := s.store.GetSession(ctx, sid)
		if err != nil {
			return "", "", nil, err
		}
		if root == "" {
			root = sess.RepoRoot
		}
		subRepos = sess.SubRepos
	}
	if root == "" {
		return "", "", nil, fmt.Errorf("session_id or repo_root is required")
	}
	resolved, err := worktree.ResolveRepoRoot(root)
	if err != nil {
		return "", "", nil, err
	}
	return resolved, sid, subRepos, nil
}

func (s *Server) isAtlasBuilding(root string) bool {
	key := filepath.Clean(strings.TrimSpace(root))
	s.atlasMu.Lock()
	defer s.atlasMu.Unlock()
	return s.atlasBuilding[key]
}

func (s *Server) handleAtlasRead(ctx context.Context, raw json.RawMessage) (*memory.AtlasDoc, error) {
	var p AtlasReadParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
	}
	repoRoot, _, _, err := s.resolveAtlasTarget(ctx, p.SessionID, p.RepoRoot)
	if err != nil {
		return nil, err
	}
	doc, err := memory.ReadAtlas(repoRoot)
	if err != nil {
		return nil, err
	}
	doc.Building = s.isAtlasBuilding(repoRoot)
	if !doc.Building && doc.SourceProject != "" {
		doc.Building = s.isAtlasBuilding(doc.SourceProject)
	}
	return doc, nil
}

func (s *Server) handleAtlasWrite(ctx context.Context, raw json.RawMessage) (*memory.AtlasDoc, error) {
	var p AtlasWriteParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
	}
	repoRoot, _, _, err := s.resolveAtlasTarget(ctx, p.SessionID, p.RepoRoot)
	if err != nil {
		return nil, err
	}
	lvl := strings.TrimSpace(p.Level)
	if lvl == "" {
		lvl = "custom"
	}
	return memory.WriteAtlas(repoRoot, p.Content, lvl)
}

func (s *Server) handleAtlasBuild(ctx context.Context, raw json.RawMessage) (*memory.AtlasDoc, error) {
	var p AtlasBuildParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
	}
	repoRoot, sid, sessSubs, err := s.resolveAtlasTarget(ctx, p.SessionID, p.RepoRoot)
	if err != nil {
		return nil, err
	}
	subRepos := p.SubRepos
	if len(subRepos) == 0 {
		subRepos = sessSubs
	}

	// Step 0: Idempotently backfill legacy worktree shared caches (.venv, venv, node_modules, .env*)
	// and outer AGENTS.md / CLAUDE.md entry before L0 scan so newly linked runtimes appear immediately.
	cfg, cfgErr := config.LoadRepoConfig(repoRoot)
	if cfgErr != nil {
		cfg = config.DefaultConfig()
	}
	_, _ = worktree.BackfillExistingWorkspaceHeritage(repoRoot, subRepos, cfg.Worktree.SharedDirs)

	// Step 1: Always materialize/refresh L0 deterministic structural atlas immediately (< 200ms).
	doc, err := memory.BuildL0Atlas(repoRoot, subRepos)
	if err != nil {
		return nil, err
	}

	// Step 2: Optional L1 semantic cross-repo enrichment (non-blocking when async=true).
	if p.Deep {
		if p.Async {
			started := s.triggerBackgroundAtlasEnrich(repoRoot, sid, subRepos)
			doc.Building = started || s.isAtlasBuilding(repoRoot)
		} else {
			if enriched, eerr := s.runAtlasL1Enrich(ctx, repoRoot, subRepos); eerr == nil && enriched != nil {
				doc = enriched
			}
		}
	}
	return doc, nil
}

func (s *Server) triggerBackgroundAtlasEnrich(projectRoot, sessionID string, subRepos []store.SubRepoSpec) bool {
	key := filepath.Clean(strings.TrimSpace(projectRoot))
	if key == "" {
		return false
	}
	s.atlasMu.Lock()
	if s.atlasBuilding == nil {
		s.atlasBuilding = make(map[string]bool)
	}
	if s.atlasBuilding[key] {
		s.atlasMu.Unlock()
		return false
	}
	s.atlasBuilding[key] = true
	s.atlasMu.Unlock()

	if sessionID != "" {
		s.hub.Publish(StreamEvent{
			SessionID: sessionID,
			Kind:      "atlas",
			TS:        time.Now().Unix(),
			Summary:   "正在后台异步提炼项目 L1 语义拓扑图谱 (ATLAS.md)...",
		})
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer func() {
			s.atlasMu.Lock()
			delete(s.atlasBuilding, key)
			s.atlasMu.Unlock()
		}()
		enrichCtx, cancel := context.WithTimeout(s.baseCtx(), 4*time.Minute)
		defer cancel()
		doc, err := s.runAtlasL1Enrich(enrichCtx, key, subRepos)
		if sessionID != "" {
			if err == nil && doc != nil {
				s.hub.Publish(StreamEvent{
					SessionID: sessionID,
					Kind:      "atlas",
					TS:        time.Now().Unix(),
					Summary:   fmt.Sprintf("工作区拓扑图谱已升级为 %s (%d B)", doc.Level, doc.ByteSize),
				})
			} else {
				errNote := ""
				if err != nil {
					msg := strings.TrimSpace(err.Error())
					if len(msg) > 80 {
						msg = msg[:80] + "..."
					}
					errNote = ": " + msg
				}
				s.hub.Publish(StreamEvent{
					SessionID: sessionID,
					Kind:      "atlas",
					TS:        time.Now().Unix(),
					Summary:   "已保留 L0 确定性拓扑图谱（L1 语义增强跳过" + errNote + "）",
				})
			}
		}
	}()
	return true
}

func (s *Server) runAtlasL1Enrich(ctx context.Context, projectRoot string, subRepos []store.SubRepoSpec) (*memory.AtlasDoc, error) {
	if s.scheduler == nil {
		return nil, fmt.Errorf("scheduler not initialized")
	}
	cfg, err := config.LoadRepoConfig(projectRoot)
	if err != nil {
		cfg = config.DefaultConfig()
	}
	drvName := strings.TrimSpace(cfg.Coordinator.Driver)
	if drvName == "" {
		drvName = "agy"
	}
	s.scheduler.mu.Lock()
	drv := s.scheduler.drivers[drvName]
	s.scheduler.mu.Unlock()
	if drv == nil {
		return nil, fmt.Errorf("driver %q unavailable for L1 atlas enrichment", drvName)
	}

	l0Doc, err := memory.ReadAtlas(projectRoot)
	if err != nil || !l0Doc.Exists {
		l0Doc, err = memory.BuildL0Atlas(projectRoot, subRepos)
		if err != nil {
			return nil, err
		}
	}

	// Ensure root exists and is a readable directory before invoking any CLI.
	if st, serr := os.Stat(projectRoot); serr != nil || !st.IsDir() {
		return nil, fmt.Errorf("invalid projectRoot: %s", projectRoot)
	}

	prompt := fmt.Sprintf(`你正在执行一次性只读架构索引任务，为当前工作区提炼高密度的 **L1 跨模块拓扑图谱**（总长度严格控制在 6 KiB 以内）。
硬性约束：禁止修改任何文件；最多只抽样读取 <= 8 个 README / AGENTS / 工程清单文件，严禁翻阅业务源码与 git log，请快速直接输出最终 Markdown 正文：

要求输出结构：
1. 标题必须为 `+"`# Workspace Atlas (L1 · 语义拓扑图谱)`"+`
2. 保留各子仓/目录核心职责表格（用一句话精准概括每个仓库/目录负责什么、不负责什么）
3. 补充「跨仓/跨目录依赖与共享契约」小节（梳理数据流、接口边界或构建/测试联动关系）
4. 保留各模块常用构建/测试入口（含本地 .venv / scripts/*.sh）与规范文档指针（AGENTS.md / CLAUDE.md）
5. 保留「多仓 / 多目录弹性协作建议」与反温水煮青蛙熔断规则

--- 当前 L0 静态拓扑骨架 ---
%s
`, l0Doc.Content)

	var extraDirs []string
	seenExtra := map[string]bool{filepath.Clean(projectRoot): true}
	addExtra := func(p string) {
		cp := filepath.Clean(strings.TrimSpace(p))
		if cp == "" || seenExtra[cp] {
			return
		}
		if st, serr := os.Stat(cp); serr == nil && st.IsDir() {
			seenExtra[cp] = true
			extraDirs = append(extraDirs, cp)
		}
	}
	for _, sr := range subRepos {
		if strings.TrimSpace(sr.EffectivePath) != "" {
			addExtra(sr.EffectivePath)
		} else {
			addExtra(sr.Path)
		}
	}
	if len(extraDirs) == 0 && !worktree.HasGitDir(projectRoot) {
		if entries, rerr := os.ReadDir(projectRoot); rerr == nil {
			for _, ent := range entries {
				name := ent.Name()
				if name == "" || strings.HasPrefix(name, ".") || !ent.IsDir() {
					continue
				}
				addExtra(filepath.Join(projectRoot, name))
			}
		}
	}

	var textChunks []string
	_, runErr := drv.RunTurn(ctx, driver.TurnRequest{
		SessionID:   "atlas-l1",
		SessionName: "atlas-l1",
		RepoRoot:    projectRoot,
		WorkDir:     projectRoot,
		ExtraDirs:   extraDirs,
		SocketPath:  s.paths.SocketPath,
		HiveHome:    s.paths.Root,
		TurnID:      fmt.Sprintf("atlas_%d", time.Now().UnixNano()),
		Member: store.Member{
			Name:          "atlas-indexer",
			Role:          "worker",
			Driver:        drvName,
			Model:         cfg.Coordinator.Model,
			WorkspaceMode: "readonly",
		},
		Prompt: prompt,
	}, driver.TurnHooks{
		OnEvent: func(ev driver.NormalizedEvent) {
			if ev.Kind == "text" {
				txt := strings.TrimSpace(ev.Detail)
				if txt == "" {
					txt = strings.TrimSpace(ev.Summary)
				}
				if txt != "" {
					textChunks = append(textChunks, txt)
				}
			}
		},
	})
	if runErr != nil {
		return nil, runErr
	}
	candidate := strings.TrimSpace(strings.Join(textChunks, "\n"))
	if idx := strings.Index(candidate, "# Workspace Atlas"); idx >= 0 {
		candidate = strings.TrimSpace(candidate[idx:])
	}
	if len(candidate) < 120 || !strings.HasPrefix(candidate, "# ") {
		return nil, fmt.Errorf("L1 atlas output did not produce valid markdown document")
	}
	return memory.WriteAtlas(projectRoot, candidate, "L1")
}
