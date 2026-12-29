package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/wanyakun/hive/internal/memory"
	"github.com/wanyakun/hive/internal/store"
	"github.com/wanyakun/hive/internal/worktree"
)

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

	default:
		return RPCResponse{}, false
	}
}

func memoryErrResp(id string, err error) RPCResponse {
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
