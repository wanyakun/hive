package bridge

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/store"
)

const (
	EventDecisionCard   = "decision_card"
	EventHumanGate      = "human_gate"
	EventCircuitBreaker = "circuit_breaker"
	EventMilestone      = "milestone"
	EventSystemAlert    = "system_alert"

	DefaultTelegramAPIBase = "https://api.telegram.org"
)

// NotificationEvent is the normalized outbound event payload delivered across Feishu, Telegram, and generic webhooks.
type NotificationEvent struct {
	Kind        string                 `json:"kind"`
	SessionID   string                 `json:"session_id"`
	SessionName string                 `json:"session_name"`
	PostSeq     int                    `json:"post_seq,omitempty"`
	PostType    string                 `json:"post_type,omitempty"`
	Author      string                 `json:"author,omitempty"`
	Title       string                 `json:"title"`
	Body        string                 `json:"body,omitempty"`
	Verdict     string                 `json:"verdict,omitempty"`
	Ask         string                 `json:"ask,omitempty"`
	Options     []store.DecisionOption `json:"options,omitempty"`
	ReplyHint   string                 `json:"reply_hint,omitempty"`
	Timestamp   int64                  `json:"timestamp"`
}

// NotifierOptions configures outbound HTTP delivery and test injection hooks.
type NotifierOptions struct {
	HTTPClient      *http.Client
	TelegramAPIBase string
	Now             func() time.Time
}

// Notifier dispatches structured Hive events to Feishu Custom Bot, Telegram Bot API, and generic HTTP webhooks.
type Notifier struct {
	client          *http.Client
	telegramAPIBase string
	now             func() time.Time
}

// NewNotifier creates a Notifier with sensible defaults and injectable HTTP client / Telegram base URL.
func NewNotifier(opts NotifierOptions) *Notifier {
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	tgBase := strings.TrimRight(strings.TrimSpace(opts.TelegramAPIBase), "/")
	if tgBase == "" {
		tgBase = DefaultTelegramAPIBase
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Notifier{
		client:          client,
		telegramAPIBase: tgBase,
		now:             nowFn,
	}
}

// ComputeFeishuSign computes the standard Feishu Custom Bot HMAC-SHA256 signature for (timestamp, secret).
func ComputeFeishuSign(secret string, timestamp int64) string {
	stringToSign := fmt.Sprintf("%d\n%s", timestamp, secret)
	mac := hmac.New(sha256.New, []byte(stringToSign))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// ClassifyPostEvent classifies a BoardPost into a NotifyConfig event kind, or returns "" if it should not notify externally.
func ClassifyPostEvent(post *store.BoardPost) string {
	if post == nil || post.Silent {
		return ""
	}
	if strings.TrimSpace(post.Ask) != "" || len(post.Options) > 0 {
		return EventDecisionCard
	}

	verdictUpper := strings.ToUpper(strings.TrimSpace(post.Verdict))
	titleLower := strings.ToLower(post.Title)
	isCircuitBreaker := strings.Contains(titleLower, "熔断") ||
		strings.Contains(titleLower, "circuit") ||
		strings.Contains(titleLower, "oom") ||
		strings.Contains(titleLower, "swap") ||
		strings.Contains(titleLower, "磁盘") ||
		strings.Contains(titleLower, "超时")

	if post.Type == "SYSTEM_ALERT" {
		if verdictUpper == "ESCALATE_TO_HUMAN" || isCircuitBreaker {
			return EventCircuitBreaker
		}
		return EventCircuitBreaker
	}

	if verdictUpper == "READY_FOR_HUMAN_GATE" || verdictUpper == "ESCALATE_TO_HUMAN" || mentionsHuman(post.Mentions) {
		if isCircuitBreaker {
			return EventCircuitBreaker
		}
		return EventHumanGate
	}

	if post.Type == "DECISION" ||
		verdictUpper == "APPROVED" ||
		verdictUpper == "APPROVED_FOR_ISOLATED_DRY_RUN" ||
		verdictUpper == "READY_FOR_COORD_APPROVAL" {
		return EventMilestone
	}

	return ""
}

func mentionsHuman(mentions []string) bool {
	for _, m := range mentions {
		if strings.EqualFold(strings.TrimSpace(m), "human") {
			return true
		}
	}
	return false
}

// BuildPostEvent converts a Session + BoardPost into a normalized NotificationEvent.
func BuildPostEvent(sess *store.Session, post *store.BoardPost, kind string) NotificationEvent {
	ev := NotificationEvent{
		Kind: kind,
	}
	if sess != nil {
		ev.SessionID = sess.ID
		ev.SessionName = sess.Name
	}
	if post != nil {
		if ev.SessionID == "" {
			ev.SessionID = post.SessionID
		}
		ev.PostSeq = post.Seq
		ev.PostType = post.Type
		ev.Author = post.Author
		ev.Title = post.Title
		ev.Body = post.Body
		ev.Verdict = post.Verdict
		ev.Ask = post.Ask
		ev.Options = post.Options
		ev.Timestamp = post.CreatedAt
	}
	return ev
}

// NotifyDecisionCard dispatches a structured Ask+Options human decision card notification.
func (n *Notifier) NotifyDecisionCard(ctx context.Context, cfg config.NotifyConfig, sess *store.Session, post *store.BoardPost) error {
	return n.DispatchEvent(ctx, cfg, BuildPostEvent(sess, post, EventDecisionCard))
}

// NotifySystemAlert dispatches a circuit breaker / watchdog / trigger timeout system alert notification.
func (n *Notifier) NotifySystemAlert(ctx context.Context, cfg config.NotifyConfig, sess *store.Session, post *store.BoardPost) error {
	return n.DispatchEvent(ctx, cfg, BuildPostEvent(sess, post, EventCircuitBreaker))
}

// NotifyMilestone dispatches a milestone / approval / decision completion notification.
func (n *Notifier) NotifyMilestone(ctx context.Context, cfg config.NotifyConfig, sess *store.Session, post *store.BoardPost) error {
	return n.DispatchEvent(ctx, cfg, BuildPostEvent(sess, post, EventMilestone))
}

// DispatchEvent sends ev to all configured outbound channels when cfg.AllowsEvent(ev.Kind) is true.
func (n *Notifier) DispatchEvent(ctx context.Context, cfg config.NotifyConfig, ev NotificationEvent) error {
	if !cfg.HasOutbound() || !cfg.AllowsEvent(ev.Kind) {
		return nil
	}
	if ev.Timestamp <= 0 {
		ev.Timestamp = n.now().Unix()
	}
	if strings.TrimSpace(ev.ReplyHint) == "" && ev.PostSeq > 0 && (strings.TrimSpace(ev.Ask) != "" || len(ev.Options) > 0) {
		ev.ReplyHint = fmt.Sprintf("/decide %s #%d <choice> [comment]", ev.SessionID, ev.PostSeq)
	}

	var errs []error
	if url := strings.TrimSpace(cfg.FeishuWebhookURL); url != "" {
		if err := n.sendFeishu(ctx, url, strings.TrimSpace(cfg.FeishuSecret), ev); err != nil {
			errs = append(errs, fmt.Errorf("feishu notify: %w", err))
		}
	}
	if token, chatID := strings.TrimSpace(cfg.TelegramBotToken), strings.TrimSpace(cfg.TelegramChatID); token != "" && chatID != "" {
		if err := n.sendTelegram(ctx, token, chatID, ev); err != nil {
			errs = append(errs, fmt.Errorf("telegram notify: %w", err))
		}
	}
	if url := strings.TrimSpace(cfg.GenericWebhookURL); url != "" {
		if err := n.sendGenericWebhook(ctx, url, ev); err != nil {
			errs = append(errs, fmt.Errorf("generic webhook notify: %w", err))
		}
	}
	return errors.Join(errs...)
}

func (n *Notifier) sendFeishu(ctx context.Context, webhookURL, secret string, ev NotificationEvent) error {
	headerTemplate := "blue"
	headerPrefix := "[Hive]"
	switch ev.Kind {
	case EventDecisionCard:
		headerTemplate = "orange"
		headerPrefix = "[Hive 决策拍板]"
	case EventHumanGate:
		headerTemplate = "orange"
		headerPrefix = "[Hive 人工审批]"
	case EventCircuitBreaker, EventSystemAlert:
		headerTemplate = "red"
		headerPrefix = "[Hive 熔断告警]"
	case EventMilestone:
		headerTemplate = "green"
		headerPrefix = "[Hive 里程碑]"
	}

	headerTitle := fmt.Sprintf("%s %s", headerPrefix, firstNonEmpty(ev.Ask, ev.Title, ev.Kind))
	mdContent := formatFeishuCardMarkdown(ev)

	payload := map[string]any{
		"msg_type": "interactive",
		"card": map[string]any{
			"config": map[string]any{
				"wide_screen_mode": true,
			},
			"header": map[string]any{
				"template": headerTemplate,
				"title": map[string]any{
					"tag":     "plain_text",
					"content": headerTitle,
				},
			},
			"elements": []any{
				map[string]any{
					"tag":     "markdown",
					"content": mdContent,
				},
			},
		},
	}

	if secret != "" {
		ts := n.now().Unix()
		payload["timestamp"] = strconv.FormatInt(ts, 10)
		payload["sign"] = ComputeFeishuSign(secret, ts)
	}

	respBody, err := n.postJSON(ctx, webhookURL, payload, nil)
	if err != nil {
		return err
	}
	// Check Feishu application-level error code when JSON body is present.
	if len(bytes.TrimSpace(respBody)) > 0 {
		var feishuResp struct {
			Code       int    `json:"code"`
			Msg        string `json:"msg"`
			StatusCode int    `json:"StatusCode"`
			StatusMsg  string `json:"StatusMessage"`
		}
		if json.Unmarshal(respBody, &feishuResp) == nil {
			if feishuResp.Code != 0 {
				return fmt.Errorf("feishu api code=%d msg=%s", feishuResp.Code, feishuResp.Msg)
			}
			if feishuResp.StatusCode != 0 {
				return fmt.Errorf("feishu api status=%d msg=%s", feishuResp.StatusCode, feishuResp.StatusMsg)
			}
		}
	}
	return nil
}

func (n *Notifier) sendTelegram(ctx context.Context, botToken, chatID string, ev NotificationEvent) error {
	endpoint := fmt.Sprintf("%s/bot%s/sendMessage", n.telegramAPIBase, botToken)
	payload := map[string]any{
		"chat_id":                  chatID,
		"text":                     formatTelegramText(ev),
		"disable_web_page_preview": true,
	}
	_, err := n.postJSON(ctx, endpoint, payload, nil)
	return err
}

func (n *Notifier) sendGenericWebhook(ctx context.Context, webhookURL string, ev NotificationEvent) error {
	headers := map[string]string{
		"X-Hive-Event": ev.Kind,
	}
	_, err := n.postJSON(ctx, webhookURL, ev, headers)
	return err
}

func (n *Notifier) postJSON(ctx context.Context, url string, payload any, headers map[string]string) ([]byte, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", "hive-bridge/1.0")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := n.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return respBytes, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}
	return respBytes, nil
}

func formatFeishuCardMarkdown(ev NotificationEvent) string {
	var lines []string
	sessLabel := ev.SessionID
	if ev.SessionName != "" {
		sessLabel = fmt.Sprintf("%s (`%s`)", ev.SessionName, ev.SessionID)
	}
	headerMeta := fmt.Sprintf("**Session**: %s", sessLabel)
	if ev.PostSeq > 0 {
		headerMeta += fmt.Sprintf(" · **楼层**: `#%d`", ev.PostSeq)
	}
	if ev.Author != "" {
		headerMeta += fmt.Sprintf(" · **发起人**: `@%s`", ev.Author)
	}
	lines = append(lines, headerMeta)

	if ev.Title != "" {
		lines = append(lines, fmt.Sprintf("**标题**: %s", ev.Title))
	}
	if ev.Verdict != "" {
		lines = append(lines, fmt.Sprintf("**判定**: `%s`", ev.Verdict))
	}
	if strings.TrimSpace(ev.Ask) != "" {
		lines = append(lines, fmt.Sprintf("**待拍板问题**: %s", strings.TrimSpace(ev.Ask)))
	}
	if len(ev.Options) > 0 {
		lines = append(lines, "**可选方案**:")
		for idx, opt := range ev.Options {
			rec := ""
			if opt.Recommended {
				rec = " **[推荐]**"
			}
			desc := ""
			if strings.TrimSpace(opt.Description) != "" {
				desc = " — " + strings.TrimSpace(opt.Description)
			}
			lines = append(lines, fmt.Sprintf("%d. `%s` %s%s%s", idx+1, opt.ID, opt.Label, rec, desc))
		}
	}
	if body := truncateText(strings.TrimSpace(ev.Body), 1000); body != "" {
		lines = append(lines, "---", body)
	}
	if ev.ReplyHint != "" {
		lines = append(lines, fmt.Sprintf("**远程回复指令**: `%s`", ev.ReplyHint))
	}
	if ev.PostSeq > 0 && (strings.TrimSpace(ev.Ask) != "" || len(ev.Options) > 0) {
		lines = append(lines, fmt.Sprintf("**CLI 拍板**: `hive decide -s %s %d <选项>`", ev.SessionID, ev.PostSeq))
	}
	return strings.Join(lines, "\n")
}

func formatTelegramText(ev NotificationEvent) string {
	var lines []string
	prefix := "[Hive]"
	switch ev.Kind {
	case EventDecisionCard:
		prefix = "[Hive 决策拍板]"
	case EventHumanGate:
		prefix = "[Hive 人工审批]"
	case EventCircuitBreaker, EventSystemAlert:
		prefix = "[Hive 熔断告警]"
	case EventMilestone:
		prefix = "[Hive 里程碑]"
	}
	lines = append(lines, fmt.Sprintf("%s %s", prefix, firstNonEmpty(ev.Ask, ev.Title, ev.Kind)))

	meta := fmt.Sprintf("Session: %s (%s)", firstNonEmpty(ev.SessionName, ev.SessionID), ev.SessionID)
	if ev.PostSeq > 0 {
		meta += fmt.Sprintf(" | #%d", ev.PostSeq)
	}
	if ev.Author != "" {
		meta += fmt.Sprintf(" | @%s", ev.Author)
	}
	lines = append(lines, meta)

	if ev.Title != "" && ev.Title != ev.Ask {
		lines = append(lines, "标题: "+ev.Title)
	}
	if ev.Verdict != "" {
		lines = append(lines, "判定: "+ev.Verdict)
	}
	if strings.TrimSpace(ev.Ask) != "" {
		lines = append(lines, "问题: "+strings.TrimSpace(ev.Ask))
	}
	if len(ev.Options) > 0 {
		lines = append(lines, "选项:")
		for idx, opt := range ev.Options {
			rec := ""
			if opt.Recommended {
				rec = " [推荐]"
			}
			desc := ""
			if strings.TrimSpace(opt.Description) != "" {
				desc = " - " + strings.TrimSpace(opt.Description)
			}
			lines = append(lines, fmt.Sprintf("  %d. (%s) %s%s%s", idx+1, opt.ID, opt.Label, rec, desc))
		}
	}
	if body := truncateText(strings.TrimSpace(ev.Body), 800); body != "" {
		lines = append(lines, "", body)
	}
	if ev.ReplyHint != "" {
		lines = append(lines, "", "回复拍板: "+ev.ReplyHint)
	}
	return strings.Join(lines, "\n")
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func truncateText(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "...[truncated]"
}
