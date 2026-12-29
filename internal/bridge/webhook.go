package bridge

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

const maxInboundBodyBytes = 1 << 20 // 1 MiB

// DecideAction represents a remote decision reply sent through the inbound webhook bridge.
type DecideAction struct {
	SessionID string `json:"session_id"`
	PostSeq   int    `json:"post_seq"`
	Choice    string `json:"choice"`
	Comment   string `json:"comment,omitempty"`
	Actor     string `json:"actor,omitempty"`
	Source    string `json:"source,omitempty"`
}

// UntrustedEventAction represents an external webhook event injected into a Hive Session board.
// UntrustedSource is always populated and propagated so prompt fencing protects downstream agents.
type UntrustedEventAction struct {
	SessionID       string   `json:"session_id"`
	Source          string   `json:"source"`
	Mention         string   `json:"mention,omitempty"`
	Mentions        []string `json:"mentions,omitempty"`
	Title           string   `json:"title"`
	Body            string   `json:"body"`
	UntrustedSource string   `json:"untrusted_source"`
}

// InboundCallbacks binds validated webhook actions to daemon board/scheduler operations.
type InboundCallbacks struct {
	AnswerDecision     func(ctx context.Context, act DecideAction) (any, error)
	PostUntrustedEvent func(ctx context.Context, act UntrustedEventAction) (any, error)
}

// InboundHandler is an authenticated standard http.Handler for bidirectional decision & external event callbacks.
type InboundHandler struct {
	token string
	cb    InboundCallbacks
}

// NewInboundHandler constructs an InboundHandler requiring a non-empty shared secret token.
func NewInboundHandler(token string, cb InboundCallbacks) *InboundHandler {
	return &InboundHandler{
		token: strings.TrimSpace(token),
		cb:    cb,
	}
}

// ServeHTTP authenticates incoming requests in constant time and routes decide/event/text payloads.
func (h *InboundHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.authorize(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"ok":    false,
			"error": "unauthorized",
		})
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{
			"ok":    false,
			"error": "method not allowed",
		})
		return
	}

	raw, err := io.ReadAll(io.LimitReader(r.Body, maxInboundBodyBytes+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "read body failed"})
		return
	}
	if len(raw) > maxInboundBodyBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"ok": false, "error": "payload too large"})
		return
	}

	var payload inboundPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": fmt.Sprintf("invalid json: %v", err)})
		return
	}

	action := strings.ToLower(strings.TrimSpace(payload.Action))
	if action == "" {
		// Detect Feishu / Telegram / generic text command payloads automatically.
		if textCmd := payload.extractTextCommand(); textCmd != "" {
			act, matched, parseErr := ParseDecideTextCommand(textCmd)
			if parseErr != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": parseErr.Error()})
				return
			}
			if matched {
				if payload.Source != "" {
					act.Source = strings.TrimSpace(payload.Source)
				}
				h.handleDecide(w, r.Context(), act)
				return
			}
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "missing action or /decide text command"})
		return
	}

	switch action {
	case "decide":
		act := DecideAction{
			SessionID: strings.TrimSpace(payload.SessionID),
			PostSeq:   payload.PostSeq,
			Choice:    strings.TrimSpace(payload.Choice),
			Comment:   strings.TrimSpace(payload.Comment),
			Actor:     strings.TrimPrefix(strings.TrimSpace(payload.Actor), "@"),
			Source:    strings.TrimSpace(payload.Source),
		}
		if act.Actor == "" {
			act.Actor = "human"
		}
		h.handleDecide(w, r.Context(), act)

	case "event":
		untrusted := strings.TrimSpace(payload.Source)
		if untrusted == "" {
			untrusted = strings.TrimSpace(payload.UntrustedSource)
		}
		if untrusted == "" {
			untrusted = "webhook:external"
		}
		mentions := normalizeMentions(payload.Mention, payload.Mentions)
		if len(mentions) == 0 {
			mentions = []string{"coord"}
		}
		title := strings.TrimSpace(payload.Title)
		body := strings.TrimSpace(payload.Body)
		if title == "" && body != "" {
			title = fmt.Sprintf("外部事件 (%s)", untrusted)
		}
		act := UntrustedEventAction{
			SessionID:       strings.TrimSpace(payload.SessionID),
			Source:          untrusted,
			Mention:         mentions[0],
			Mentions:        mentions,
			Title:           title,
			Body:            body,
			UntrustedSource: untrusted,
		}
		h.handleEvent(w, r.Context(), act)

	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": fmt.Sprintf("unsupported action %q", action),
		})
	}
}

func (h *InboundHandler) authorize(r *http.Request) bool {
	if h.token == "" {
		// Fail closed whenever no inbound token is configured.
		return false
	}
	provided := extractAuthToken(r)
	if provided == "" {
		return false
	}
	if len(provided) != len(h.token) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(h.token)) == 1
}

func extractAuthToken(r *http.Request) string {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	if tok := strings.TrimSpace(r.Header.Get("X-Hive-Token")); tok != "" {
		return tok
	}
	return ""
}

func (h *InboundHandler) handleDecide(w http.ResponseWriter, ctx context.Context, act DecideAction) {
	if act.SessionID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "session_id is required"})
		return
	}
	if act.PostSeq <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "post_seq must be > 0"})
		return
	}
	if act.Choice == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "choice is required"})
		return
	}
	if h.cb.AnswerDecision == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]any{"ok": false, "error": "decide callback not configured"})
		return
	}
	res, err := h.cb.AnswerDecision(ctx, act)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"action": "decide",
		"result": res,
	})
}

func (h *InboundHandler) handleEvent(w http.ResponseWriter, ctx context.Context, act UntrustedEventAction) {
	if act.SessionID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "session_id is required"})
		return
	}
	if act.Title == "" && act.Body == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "title or body is required"})
		return
	}
	if act.UntrustedSource == "" {
		act.UntrustedSource = "webhook:external"
	}
	if h.cb.PostUntrustedEvent == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]any{"ok": false, "error": "event callback not configured"})
		return
	}
	res, err := h.cb.PostUntrustedEvent(ctx, act)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"action":           "event",
		"untrusted_source": act.UntrustedSource,
		"result":           res,
	})
}

// ParseDecideTextCommand parses chat reply commands in the form:
//
//	/decide <session_id> #<seq> <choice> [optional comment...]
//	/decide <session_id> <seq> <choice> [optional comment...]
//
// Leading bot @mentions (e.g. "@hivebot /decide ...") are safely stripped.
func ParseDecideTextCommand(raw string) (DecideAction, bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return DecideAction{}, false, nil
	}
	// Strip optional leading bot mentions (common in Feishu/Telegram group replies).
	for strings.HasPrefix(trimmed, "@") {
		sp := strings.IndexAny(trimmed, " \t\n")
		if sp < 0 {
			return DecideAction{}, false, nil
		}
		trimmed = strings.TrimSpace(trimmed[sp+1:])
	}

	lower := strings.ToLower(trimmed)
	if !strings.HasPrefix(lower, "/decide") {
		return DecideAction{}, false, nil
	}
	if len(trimmed) > len("/decide") && !isASCIIWhitespace(trimmed[len("/decide")]) {
		return DecideAction{}, false, nil
	}

	rest := strings.TrimSpace(trimmed[len("/decide"):])
	fields := strings.Fields(rest)
	if len(fields) < 3 {
		return DecideAction{}, true, fmt.Errorf("invalid /decide command: expected `/decide <session_id> #<seq> <choice> [comment]`")
	}

	sid := strings.TrimSpace(fields[0])
	seqStr := strings.TrimPrefix(strings.TrimSpace(fields[1]), "#")
	seq, err := strconv.Atoi(seqStr)
	if err != nil || seq <= 0 {
		return DecideAction{}, true, fmt.Errorf("invalid post seq %q in /decide command", fields[1])
	}
	choice := strings.TrimSpace(fields[2])
	if choice == "" {
		return DecideAction{}, true, fmt.Errorf("missing choice in /decide command")
	}

	comment := ""
	if len(fields) > 3 {
		// Preserve original spacing in the trailing comment after the 3rd token.
		comment = extractTrailingComment(rest, 3)
	}

	return DecideAction{
		SessionID: sid,
		PostSeq:   seq,
		Choice:    choice,
		Comment:   comment,
		Actor:     "human",
	}, true, nil
}

func extractTrailingComment(s string, skipTokens int) string {
	i := 0
	n := len(s)
	for tok := 0; tok < skipTokens; tok++ {
		for i < n && isASCIIWhitespace(s[i]) {
			i++
		}
		for i < n && !isASCIIWhitespace(s[i]) {
			i++
		}
	}
	return strings.TrimSpace(s[i:])
}

func isASCIIWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

type inboundPayload struct {
	Action          string   `json:"action"`
	SessionID       string   `json:"session_id"`
	PostSeq         int      `json:"post_seq"`
	Choice          string   `json:"choice"`
	Comment         string   `json:"comment"`
	Actor           string   `json:"actor"`
	Source          string   `json:"source"`
	UntrustedSource string   `json:"untrusted_source"`
	Mention         string   `json:"mention"`
	Mentions        []string `json:"mentions"`
	Title           string   `json:"title"`
	Body            string   `json:"body"`
	Text            string   `json:"text"`

	// Telegram Bot webhook shape: {"message": {"text": "/decide ..."}}
	Message *struct {
		Text string `json:"text"`
	} `json:"message,omitempty"`

	// Feishu event v2 shape: {"event": {"message": {"content": "{\"text\":\"/decide ...\"}"}}}
	Event *struct {
		Message *struct {
			Content string `json:"content"`
		} `json:"message,omitempty"`
	} `json:"event,omitempty"`
}

func (p inboundPayload) extractTextCommand() string {
	if s := strings.TrimSpace(p.Text); s != "" {
		return s
	}
	if p.Message != nil && strings.TrimSpace(p.Message.Text) != "" {
		return strings.TrimSpace(p.Message.Text)
	}
	if p.Event != nil && p.Event.Message != nil && strings.TrimSpace(p.Event.Message.Content) != "" {
		raw := strings.TrimSpace(p.Event.Message.Content)
		var inner struct {
			Text string `json:"text"`
		}
		if json.Unmarshal([]byte(raw), &inner) == nil && strings.TrimSpace(inner.Text) != "" {
			return strings.TrimSpace(inner.Text)
		}
		return raw
	}
	return ""
}

func normalizeMentions(single string, list []string) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(raw string) {
		for _, part := range strings.Split(raw, ",") {
			name := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(part), "@"))
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			out = append(out, name)
		}
	}
	add(single)
	for _, item := range list {
		add(item)
	}
	return out
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
