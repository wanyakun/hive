package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/wanyakun/hive/internal/memory"
	"github.com/wanyakun/hive/internal/store"
	"github.com/wanyakun/hive/internal/worktree"
)

var (
	errInvalidSoulTarget = errors.New("invalid soul target")
	validSoulTargetRe    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
)

// SoulListParams defines parameters for the `soul.list` RPC.
type SoulListParams struct {
	SessionID string `json:"session_id,omitempty"`
	RepoRoot  string `json:"repo_root,omitempty"`
}

// RoleSoulItem describes a member or role SOUL file under <repoRoot>/.hive/roles/*.md.
type RoleSoulItem struct {
	Name    string `json:"name"`
	Role    string `json:"role"`
	Path    string `json:"path"`
	Exists  bool   `json:"exists"`
	Preview string `json:"preview"`
}

// SoulListResult is the response payload for `soul.list`.
type SoulListResult struct {
	RepoRoot string         `json:"repo_root"`
	RolesDir string         `json:"roles_dir"`
	Items    []RoleSoulItem `json:"items"`
}

// SoulReadParams defines parameters for the `soul.read` RPC.
type SoulReadParams struct {
	SessionID string `json:"session_id,omitempty"`
	RepoRoot  string `json:"repo_root,omitempty"`
	Target    string `json:"target"`
}

// SoulReadResult is the response payload for `soul.read`.
type SoulReadResult struct {
	Target  string `json:"target"`
	Path    string `json:"path"`
	Exists  bool   `json:"exists"`
	Content string `json:"content"`
}

// SoulWriteParams defines parameters for the `soul.write` RPC.
type SoulWriteParams struct {
	SessionID string `json:"session_id,omitempty"`
	RepoRoot  string `json:"repo_root,omitempty"`
	Target    string `json:"target"`
	Content   string `json:"content"`
}

// SoulWriteResult is the response payload for `soul.write`.
type SoulWriteResult struct {
	Target    string `json:"target"`
	Path      string `json:"path"`
	ByteSize  int    `json:"byte_size"`
	Truncated bool   `json:"truncated,omitempty"`
}

// MemoryReadParams defines parameters for the `memory.read` RPC.
type MemoryReadParams struct {
	SessionID string `json:"session_id,omitempty"`
	RepoRoot  string `json:"repo_root,omitempty"`
}

// MemoryWriteParams defines parameters for the `memory.write` RPC.
// When Mode == "append", Title + Summary (or Content) are appended via memory.AppendMemoryEntry.
// Otherwise, Content is persisted via memory.WriteMemory using ExpectedVersion optimistic locking
// (nil defaults to 0 create-only; pass -1 to force overwrite).
type MemoryWriteParams struct {
	SessionID       string `json:"session_id,omitempty"`
	RepoRoot        string `json:"repo_root,omitempty"`
	Content         string `json:"content,omitempty"`
	ExpectedVersion *int   `json:"expected_version,omitempty"`
	Mode            string `json:"mode,omitempty"` // "" | "set" | "append"
	Title           string `json:"title,omitempty"`
	Summary         string `json:"summary,omitempty"`
}

// HandleMemoryRPC dispatches memory and template RPC methods (`memory.read`, `memory.write`, `template.list`)
// so server.go can wire them cleanly with a single call.
func (s *Server) HandleMemoryRPC(ctx context.Context, req RPCRequest) (RPCResponse, bool) {
	switch req.Method {
	case "memory.read":
		doc, err := s.handleMemoryRead(ctx, req.Params)
		if err != nil {
			return memoryErrResp(req.ID, err), true
		}
		return okResp(req.ID, doc), true

	case "memory.write":
		doc, err := s.handleMemoryWrite(ctx, req.Params)
		if err != nil {
			return memoryErrResp(req.ID, err), true
		}
		return okResp(req.ID, doc), true

	case "template.list":
		list, err := s.handleTemplateList(ctx)
		if err != nil {
			return memoryErrResp(req.ID, err), true
		}
		return okResp(req.ID, list), true

	case "soul.list":
		res, err := s.handleSoulList(ctx, req.Params)
		if err != nil {
			return memoryErrResp(req.ID, err), true
		}
		return okResp(req.ID, res), true

	case "soul.read":
		res, err := s.handleSoulRead(ctx, req.Params)
		if err != nil {
			return memoryErrResp(req.ID, err), true
		}
		return okResp(req.ID, res), true

	case "soul.write":
		res, err := s.handleSoulWrite(ctx, req.Params)
		if err != nil {
			return memoryErrResp(req.ID, err), true
		}
		return okResp(req.ID, res), true

	default:
		return RPCResponse{}, false
	}
}

func memoryErrResp(id string, err error) RPCResponse {
	if errors.Is(err, errInvalidSoulTarget) {
		return badParams(id, err)
	}
	if errors.Is(err, memory.ErrMemoryVersionConflict) {
		return RPCResponse{
			ID:    id,
			OK:    false,
			Error: &RPCError{Code: "MEMORY_VERSION_CONFLICT", Message: err.Error()},
		}
	}
	if errors.Is(err, memory.ErrTemplateNotFound) {
		return RPCResponse{
			ID:    id,
			OK:    false,
			Error: &RPCError{Code: "TEMPLATE_NOT_FOUND", Message: err.Error()},
		}
	}
	var synErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &synErr) || errors.As(err, &typeErr) {
		return badParams(id, err)
	}
	return errResp(id, err)
}

func (s *Server) resolveMemoryRepoRoot(ctx context.Context, sessionID, repoRoot string) (string, string, error) {
	sid := strings.TrimSpace(sessionID)
	root := strings.TrimSpace(repoRoot)
	if sid != "" {
		sess, err := s.store.GetSession(ctx, sid)
		if err != nil {
			return "", "", err
		}
		if root == "" {
			root = sess.RepoRoot
		}
	}
	if root == "" {
		return "", "", fmt.Errorf("session_id or repo_root is required")
	}
	resolved, err := worktree.ResolveRepoRoot(root)
	if err != nil {
		return "", "", err
	}
	return resolved, sid, nil
}

// handleMemoryRead handles `memory.read` RPC payloads and returns the repository's MemoryDoc.
func (s *Server) handleMemoryRead(ctx context.Context, raw json.RawMessage) (*memory.MemoryDoc, error) {
	var p MemoryReadParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
	}
	repoRoot, _, err := s.resolveMemoryRepoRoot(ctx, p.SessionID, p.RepoRoot)
	if err != nil {
		return nil, err
	}
	return memory.ReadMemory(repoRoot)
}

// handleMemoryWrite handles `memory.write` RPC payloads for both optimistic-lock full writes (`set`)
// and bounded rolling appends (`append`).
func (s *Server) handleMemoryWrite(ctx context.Context, raw json.RawMessage) (*memory.MemoryDoc, error) {
	var p MemoryWriteParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
	}
	repoRoot, sid, err := s.resolveMemoryRepoRoot(ctx, p.SessionID, p.RepoRoot)
	if err != nil {
		return nil, err
	}

	mode := strings.ToLower(strings.TrimSpace(p.Mode))
	switch mode {
	case "append":
		summary := strings.TrimSpace(p.Summary)
		if summary == "" {
			summary = strings.TrimSpace(p.Content)
		}
		if summary == "" && strings.TrimSpace(p.Title) == "" {
			return nil, fmt.Errorf("append mode requires non-empty title or summary")
		}
		return memory.AppendMemoryEntry(repoRoot, sid, p.Title, summary)
	case "", "set":
		expectedVersion := 0
		if p.ExpectedVersion != nil {
			expectedVersion = *p.ExpectedVersion
		}
		return memory.WriteMemory(repoRoot, p.Content, expectedVersion)
	default:
		return nil, fmt.Errorf("unsupported memory write mode %q (allowed: set, append)", p.Mode)
	}
}

// handleTemplateList returns built-in and ~/.hive/templates/*.toml custom team templates.
func (s *Server) handleTemplateList(ctx context.Context) ([]memory.TeamTemplate, error) {
	_ = ctx
	return memory.ListTemplates(s.paths.Root)
}

func validateSoulTarget(target string) (string, error) {
	raw := strings.TrimSpace(target)
	clean := strings.TrimSpace(strings.TrimPrefix(raw, "@"))
	if clean == "" {
		return "", fmt.Errorf("%w: target 不能为空", errInvalidSoulTarget)
	}
	if strings.ContainsAny(clean, `/\`+"\x00") ||
		strings.Contains(clean, "..") ||
		clean == "." ||
		strings.HasSuffix(strings.ToLower(clean), ".md") ||
		!validSoulTargetRe.MatchString(clean) {
		return "", fmt.Errorf("%w: 非法角色/成员名 %q（仅允许字母/数字开头，包含字母、数字、点、下划线或连字符，严禁路径分隔符或 ..）", errInvalidSoulTarget, target)
	}
	return clean, nil
}

func resolveSafeSoulFilePath(repoRoot, target string) (string, string, error) {
	clean, err := validateSoulTarget(target)
	if err != nil {
		return "", "", err
	}
	rolesDir := filepath.Clean(memory.RolesDir(repoRoot))
	soulPath, err := memory.RoleSoulPath(repoRoot, clean)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", errInvalidSoulTarget, err)
	}
	soulPath = filepath.Clean(soulPath)
	rel, err := filepath.Rel(rolesDir, soulPath)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || strings.ContainsAny(rel, `/\`) {
		return "", "", fmt.Errorf("%w: 路径越界拦截 %q", errInvalidSoulTarget, target)
	}
	return clean, soulPath, nil
}

func buildSoulPreview(data []byte) string {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	if !utf8.ValidString(text) {
		text = strings.ToValidUTF8(text, "")
	}
	var parts []string
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#"))
		if trimmed == "" {
			continue
		}
		parts = append(parts, trimmed)
		if len(parts) >= 2 {
			break
		}
	}
	joined := strings.Join(parts, " · ")
	if len(joined) > 160 {
		return strings.TrimSpace(memory.TruncateUTF8Bytes(joined, 157)) + "..."
	}
	return joined
}

func readSoulPreview(path string) (bool, string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return false, ""
	}
	return true, buildSoulPreview(data)
}

func inferRoleFromFileName(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "coord", "coordinator":
		return "coordinator"
	case "worker", "verifier", "monitor":
		return strings.ToLower(strings.TrimSpace(name))
	default:
		return ""
	}
}

// handleSoulList handles the `soul.list` RPC by merging current session members with `<repoRoot>/.hive/roles/*.md`.
func (s *Server) handleSoulList(ctx context.Context, raw json.RawMessage) (*SoulListResult, error) {
	var p SoulListParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
	}
	repoRoot, sid, err := s.resolveMemoryRepoRoot(ctx, p.SessionID, p.RepoRoot)
	if err != nil {
		return nil, err
	}
	rolesDir := filepath.Clean(memory.RolesDir(repoRoot))
	items := make([]RoleSoulItem, 0)
	seen := make(map[string]bool)

	if sid != "" {
		if members, merr := s.store.ListMembers(ctx, sid); merr == nil {
			for _, m := range members {
				if m.State == "killed" {
					continue
				}
				clean, soulPath, perr := resolveSafeSoulFilePath(repoRoot, m.Name)
				if perr != nil || seen[clean] {
					continue
				}
				seen[clean] = true
				exists, preview := readSoulPreview(soulPath)
				items = append(items, RoleSoulItem{
					Name:    clean,
					Role:    m.Role,
					Path:    soulPath,
					Exists:  exists,
					Preview: preview,
				})
			}
		}
	}

	if entries, rerr := os.ReadDir(rolesDir); rerr == nil {
		var extraNames []string
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			fname := ent.Name()
			if strings.HasPrefix(fname, ".") || !strings.HasSuffix(strings.ToLower(fname), ".md") {
				continue
			}
			base := fname[:len(fname)-3]
			clean, _, perr := resolveSafeSoulFilePath(repoRoot, base)
			if perr != nil || seen[clean] {
				continue
			}
			seen[clean] = true
			extraNames = append(extraNames, clean)
		}
		sort.Strings(extraNames)
		for _, name := range extraNames {
			_, soulPath, perr := resolveSafeSoulFilePath(repoRoot, name)
			if perr != nil {
				continue
			}
			exists, preview := readSoulPreview(soulPath)
			items = append(items, RoleSoulItem{
				Name:    name,
				Role:    inferRoleFromFileName(name),
				Path:    soulPath,
				Exists:  exists,
				Preview: preview,
			})
		}
	} else if !errors.Is(rerr, os.ErrNotExist) {
		return nil, fmt.Errorf("read roles dir %s: %w", rolesDir, rerr)
	}

	return &SoulListResult{
		RepoRoot: repoRoot,
		RolesDir: rolesDir,
		Items:    items,
	}, nil
}

// handleSoulRead handles the `soul.read` RPC.
func (s *Server) handleSoulRead(ctx context.Context, raw json.RawMessage) (*SoulReadResult, error) {
	var p SoulReadParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
	}
	repoRoot, _, err := s.resolveMemoryRepoRoot(ctx, p.SessionID, p.RepoRoot)
	if err != nil {
		return nil, err
	}
	clean, soulPath, err := resolveSafeSoulFilePath(repoRoot, p.Target)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(soulPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &SoulReadResult{
				Target:  clean,
				Path:    soulPath,
				Exists:  false,
				Content: "",
			}, nil
		}
		return nil, fmt.Errorf("read soul %s: %w", soulPath, err)
	}
	content := strings.ReplaceAll(string(data), "\r\n", "\n")
	if !utf8.ValidString(content) {
		content = strings.ToValidUTF8(content, "")
	}
	return &SoulReadResult{
		Target:  clean,
		Path:    soulPath,
		Exists:  true,
		Content: content,
	}, nil
}

// handleSoulWrite handles the `soul.write` RPC with strict path-traversal rejection,
// UTF-8 safe 6 KiB (`memory.MaxSoulBytes`) bounding, and atomic temp-file rename.
func (s *Server) handleSoulWrite(ctx context.Context, raw json.RawMessage) (*SoulWriteResult, error) {
	var p SoulWriteParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
	}
	repoRoot, _, err := s.resolveMemoryRepoRoot(ctx, p.SessionID, p.RepoRoot)
	if err != nil {
		return nil, err
	}
	clean, soulPath, err := resolveSafeSoulFilePath(repoRoot, p.Target)
	if err != nil {
		return nil, err
	}

	content := strings.ReplaceAll(p.Content, "\r\n", "\n")
	if !utf8.ValidString(content) {
		content = strings.ToValidUTF8(content, "")
	}
	truncated := false
	if len(content) > memory.MaxSoulBytes {
		content = memory.TruncateUTF8Bytes(content, memory.MaxSoulBytes)
		truncated = true
	}
	data := []byte(content)

	dir := filepath.Dir(soulPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(soulPath)+".*.tmp")
	if err != nil {
		return nil, fmt.Errorf("create temp soul file: %w", err)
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
		return nil, fmt.Errorf("write temp soul file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("sync temp soul file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("close temp soul file: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		return nil, fmt.Errorf("chmod temp soul file: %w", err)
	}
	if err := os.Rename(tmpPath, soulPath); err != nil {
		return nil, fmt.Errorf("rename soul file: %w", err)
	}
	cleanup = false

	return &SoulWriteResult{
		Target:    clean,
		Path:      soulPath,
		ByteSize:  len(data),
		Truncated: truncated,
	}, nil
}

// ResolveSessionTemplate looks up a built-in or user custom TeamTemplate by ID under hiveHome.
func ResolveSessionTemplate(hiveHome, templateID string) (*memory.TeamTemplate, error) {
	return memory.GetTemplate(hiveHome, templateID)
}

// applyTemplateToCreateSession resolves templateID, populates mode and initial roster templates onto in,
// and seeds missing <repoRoot>/.hive/roles/<name>.md SOUL files without overwriting existing customizations.
func (s *Server) applyTemplateToCreateSession(
	ctx context.Context,
	repoRoot string,
	templateID string,
	in *store.CreateSessionInput,
) (*memory.TeamTemplate, error) {
	_ = ctx
	if strings.TrimSpace(templateID) == "" {
		return nil, nil
	}
	tmpl, err := ResolveSessionTemplate(s.paths.Root, templateID)
	if err != nil {
		return nil, err
	}
	if in != nil {
		if strings.TrimSpace(in.Mode) == "" && strings.TrimSpace(tmpl.Mode) != "" {
			in.Mode = tmpl.Mode
		}
		if strings.TrimSpace(in.Governance) == "" && strings.TrimSpace(tmpl.Governance) != "" {
			in.Governance = tmpl.Governance
		}
		if !in.Empty && len(tmpl.Roles) > 0 {
			in.Templates = tmpl.ToMemberTemplates()
		}
	}
	if strings.TrimSpace(repoRoot) != "" {
		for _, r := range tmpl.Roles {
			if strings.TrimSpace(r.SoulPrompt) == "" {
				continue
			}
			if werr := memory.WriteRoleSoulIfMissing(repoRoot, r.Name, r.SoulPrompt); werr != nil {
				return nil, fmt.Errorf("seed role soul for @%s: %w", r.Name, werr)
			}
		}
	}
	return tmpl, nil
}

// AppendArchiveMemory appends a session archive note into <repoRoot>/.hive/MEMORY.md.
func AppendArchiveMemory(repoRoot, sessionID, note string) (*memory.MemoryDoc, error) {
	if strings.TrimSpace(repoRoot) == "" {
		return nil, fmt.Errorf("repoRoot must not be empty")
	}
	resolved, err := worktree.ResolveRepoRoot(repoRoot)
	if err != nil {
		return nil, err
	}
	summary := strings.TrimSpace(note)
	if summary == "" {
		summary = "会话已归档，关键上下文已同步至归档看板。"
	}
	title := "Session 归档沉淀"
	return memory.AppendMemoryEntry(resolved, strings.TrimSpace(sessionID), title, summary)
}

// appendArchiveMemory builds a concise Chinese archive summary for sessionID (when note is empty)
// and appends it into the session repository's bounded MEMORY.md.
func (s *Server) appendArchiveMemory(ctx context.Context, sessionID, note string) (*memory.MemoryDoc, error) {
	sess, err := s.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	summary := strings.TrimSpace(note)
	if summary == "" {
		summary = s.buildSessionArchiveNote(ctx, sess)
	}
	title := fmt.Sprintf("Session 归档：%s", sess.Name)
	return memory.AppendMemoryEntry(sess.RepoRoot, sess.ID, title, summary)
}

func (s *Server) buildSessionArchiveNote(ctx context.Context, sess *store.Session) string {
	var b strings.Builder
	fmt.Fprintf(&b, "- 阶段 / 判定：`%s` / `%s`（模式：`%s`）", sess.Phase, sess.Verdict, sess.Mode)
	posts, err := s.store.ReadPosts(ctx, store.ReadPostsInput{
		SessionID: sess.ID,
		SinceSeq:  0,
		FullBody:  false,
	})
	if err != nil || len(posts) == 0 {
		return b.String()
	}

	// Pick up to the last 3 non-silent milestone posts (DECISION / REVIEW / PATCH / TELEMETRY).
	var highlights []store.BoardPost
	for i := len(posts) - 1; i >= 0 && len(highlights) < 3; i-- {
		p := posts[i]
		if p.Silent {
			continue
		}
		highlights = append(highlights, p)
	}
	for i := len(highlights) - 1; i >= 0; i-- {
		p := highlights[i]
		fmt.Fprintf(&b, "\n- `#%d [%s] @%s`: %s", p.Seq, p.Type, p.Author, strings.TrimSpace(p.Title))
		if p.CommitSHA != "" {
			fmt.Fprintf(&b, "（commit `%s`）", p.CommitSHA)
		}
	}
	return b.String()
}
