package tui

import (
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"github.com/wanyakun/hive/internal/store"
)

// renderBoardBox renders the unified [2] Board view:
// - Master-Detail split (post list on top + live Markdown/Diff preview on bottom)
// - Expanded full-detail mode when user presses Enter while focused on right pane
func renderBoardBox(m *BoardModel, width, height int) string {
	innerW := m.surfaceInnerWidth(width)
	innerH := m.surfaceInnerHeight(height)
	focused := m.focusPane == focusRight

	if m.hasSimplifiedRightTabs() && m.isPlanSelected() {
		return renderPlanDetailBox(m, width, height, innerW, innerH, focused)
	}

	if len(m.posts) == 0 {
		emptyLines := []string{
			styleMuted.Render("当前 Hive Session 留言板为空。"),
			"",
			"• 按 " + styleFooterKey.Render("c") + " 打开右侧原生 @coord 分屏开始派单协作",
			"• 或按 " + styleFooterKey.Render("i") + " 直接向当前选中成员发送一条插话指令 (HUMAN_STEER)",
		}
		return m.renderSurface("[2] 协作留言板 (0)", focused, emptyLines, width, height)
	}

	post := m.currentPost()
	if m.boardExpanded && post != nil {
		return renderExpandedPostDetailBox(m, post, width, height, innerW, innerH, focused)
	}

	// Master-Detail split inside right box: top list (~40%) + divider (1) + bottom preview (~60%).
	listH := maxInt(3, innerH*40/100)
	if listH > innerH-4 {
		listH = maxInt(2, innerH/2)
	}
	previewH := innerH - listH - 1
	if previewH < 2 {
		previewH = 0
		listH = innerH
	}

	var rows []string
	// Display newest first for quick scanning.
	for i := len(m.posts) - 1; i >= 0; i-- {
		p := m.posts[i]
		visIdx := len(m.posts) - 1 - i
		selected := visIdx == m.selectedPost
		prefix := "  "
		if selected {
			prefix = "▸ "
		}
		mentions := ""
		if len(p.Mentions) > 0 {
			mentions = " -> @" + strings.Join(p.Mentions, ",@")
		}
		ts := time.Unix(p.CreatedAt, 0).Format("15:04")
		verdict := ""
		if p.Verdict != "" && p.Verdict != "IN_PROGRESS" {
			verdict = " (" + p.Verdict + ")"
		}
		var plainBadges []string
		var styledBadges []string
		if p.Silent {
			plainBadges = append(plainBadges, "[静默]")
			styledBadges = append(styledBadges, styleMuted.Render("[静默]"))
		}
		if strings.TrimSpace(p.UntrustedSource) != "" {
			plainBadges = append(plainBadges, "[外部]")
			styledBadges = append(styledBadges, styleWarn.Render("[外部]"))
		}
		if isDecisionPost(&p) {
			if strings.TrimSpace(p.AnsweredOption) == "" {
				plainBadges = append(plainBadges, "[待拍板]")
				styledBadges = append(styledBadges, styleWarn.Render("[待拍板]"))
			} else {
				plainBadges = append(plainBadges, "[已拍板]")
				styledBadges = append(styledBadges, styleOK.Render("[已拍板]"))
			}
		}
		badgePlainStr := ""
		if len(plainBadges) > 0 {
			badgePlainStr = " " + strings.Join(plainBadges, " ")
		}
		badgeStyledStr := ""
		if len(styledBadges) > 0 {
			badgeStyledStr = " " + strings.Join(styledBadges, " ")
		}
		if selected {
			plain := fmt.Sprintf("%s#%d %s [%s]%s @%s%s | %s%s",
				prefix, p.Seq, ts, strings.ToUpper(p.Type), badgePlainStr, p.Author, mentions, p.Title, verdict)
			rows = append(rows, renderHighlightRow(plain, innerW))
		} else {
			styled := fmt.Sprintf("  #%d %s %s%s @%s%s | %s%s",
				p.Seq, styleMuted.Render(ts), postTypeBadge(p.Type), badgeStyledStr, p.Author, mentions, p.Title, verdict)
			rows = append(rows, styled)
		}
	}

	start := 0
	if m.selectedPost >= listH {
		start = m.selectedPost - listH + 1
	}
	end := minInt(len(rows), start+listH)
	var allLines []string
	allLines = append(allLines, rows[start:end]...)
	for len(allLines) < listH {
		allLines = append(allLines, "")
	}

	if previewH > 0 && post != nil {
		allLines = append(allLines, styleDivider.Render(strings.Repeat("─", innerW)))
		previewLines := buildPostDetailLinesWithSubRepos(post, innerW, m.status.Session.SubRepos)
		if len(previewLines) > previewH {
			previewLines = previewLines[:previewH]
		}
		allLines = append(allLines, previewLines...)
	}

	title := fmt.Sprintf("[2] 协作留言板 (%d 条 · Enter 展开全文)", len(m.posts))
	if post != nil && isPendingDecisionPost(post) && len(post.Options) > 0 {
		maxKey := minInt(9, len(post.Options))
		if maxKey == 1 {
			title = fmt.Sprintf("[2] 协作留言板 (%d 条 · 按 1 拍板 · Enter 展开)", len(m.posts))
		} else {
			title = fmt.Sprintf("[2] 协作留言板 (%d 条 · 按 1..%d 拍板 · Enter 展开)", len(m.posts), maxKey)
		}
	}
	return m.renderSurface(title, focused, allLines, width, height)
}

func renderExpandedPostDetailBox(m *BoardModel, post *storePostAlias, width, height, innerW, innerH int, focused bool) string {
	var header []string
	silentBadge := ""
	if post.Silent {
		silentBadge = " " + styleMuted.Render("[静默]")
	}
	header = append(header, fmt.Sprintf("#%d %s%s %s", post.Seq, postTypeBadge(post.Type), silentBadge, styleSectionTitle.Render(post.Title)))
	mentions := "-"
	if len(post.Mentions) > 0 {
		mentions = "@" + strings.Join(post.Mentions, ", @")
	}
	meta := fmt.Sprintf("作者: @%s | 点名: %s | 写锁: @%s | 判定: %s | R%d | %s",
		post.Author, mentions, emptyOrDash(post.LockAfter), emptyOrDash(post.Verdict),
		post.ReviewRound, time.Unix(post.CreatedAt, 0).Format("01-02 15:04:05"))
	header = append(header, styleMuted.Render(meta))

	if src := strings.TrimSpace(post.UntrustedSource); src != "" {
		for _, wl := range wrapLine(fmt.Sprintf("⚠ [外部来源: %s]", src), innerW) {
			header = append(header, styleWarn.Render(wl))
		}
	}

	var subRepos []store.SubRepoSpec
	if m != nil {
		subRepos = m.status.Session.SubRepos
	}
	if repoLines := formatMultiRepoMetaLines(post, subRepos, innerW); len(repoLines) > 0 {
		for _, rl := range repoLines {
			header = append(header, styleMuted.Render(rl))
		}
	}
	if post.CommitSHA != "" && len(post.Commits) == 0 {
		header = append(header, styleMuted.Render("Commit: "+post.CommitSHA))
	}
	header = append(header, styleDivider.Render(strings.Repeat("─", innerW)))

	bodyHeight := innerH - len(header)
	if bodyHeight < 1 {
		bodyHeight = 1
	}

	var bodyLines []string
	if isDecisionPost(post) {
		bodyLines = append(bodyLines, buildDecisionCardLines(post, innerW)...)
		if strings.TrimSpace(post.Body) != "" {
			bodyLines = append(bodyLines, "")
			bodyLines = append(bodyLines, strings.Split(RenderMarkdown(post.Body, innerW), "\n")...)
		}
	} else {
		bodyLines = strings.Split(RenderMarkdown(post.Body, innerW), "\n")
	}

	start := m.detailScroll
	if start < 0 {
		start = 0
	}
	if len(bodyLines) > bodyHeight && start > len(bodyLines)-bodyHeight {
		start = len(bodyLines) - bodyHeight
	}
	if len(bodyLines) <= bodyHeight {
		start = 0
	}
	end := minInt(len(bodyLines), start+bodyHeight)
	out := append(header, bodyLines[start:end]...)

	title := fmt.Sprintf("帖子详情 #%d（↑/↓ 滚动 · Esc/Enter 返回列表）", post.Seq)
	if isPendingDecisionPost(post) && len(post.Options) > 0 {
		maxKey := minInt(9, len(post.Options))
		if maxKey == 1 {
			title = fmt.Sprintf("帖子详情 #%d（按 1 拍板 · ↑/↓ 滚动 · Esc 返回）", post.Seq)
		} else {
			title = fmt.Sprintf("帖子详情 #%d（按 1..%d 拍板 · ↑/↓ 滚动 · Esc 返回）", post.Seq, maxKey)
		}
	}
	return m.renderSurface(title, focused, out, width, height)
}

func buildPostDetailLines(post *storePostAlias, innerW int) []string {
	return buildPostDetailLinesWithSubRepos(post, innerW, nil)
}

func buildPostDetailLinesWithSubRepos(post *storePostAlias, innerW int, subRepos []store.SubRepoSpec) []string {
	if post == nil {
		return nil
	}
	if innerW < 10 {
		innerW = 10
	}
	var out []string
	mentions := "-"
	if len(post.Mentions) > 0 {
		mentions = "@" + strings.Join(post.Mentions, ",@")
	}
	silentBadge := ""
	if post.Silent {
		silentBadge = " " + styleMuted.Render("[静默]")
	}
	meta := fmt.Sprintf("#%d %s%s @%s -> %s | 写锁:@%s | %s",
		post.Seq, postTypeBadge(post.Type), silentBadge, post.Author, mentions,
		emptyOrDash(post.LockAfter), time.Unix(post.CreatedAt, 0).Format("15:04:05"))
	out = append(out, truncateANSI(meta, innerW))

	if src := strings.TrimSpace(post.UntrustedSource); src != "" {
		for _, wl := range wrapLine(fmt.Sprintf("⚠ [外部来源: %s]", src), innerW) {
			out = append(out, styleWarn.Render(wl))
		}
	}

	if repoLines := formatMultiRepoMetaLines(post, subRepos, innerW); len(repoLines) > 0 {
		for _, rl := range repoLines {
			out = append(out, styleMuted.Render(rl))
		}
	}
	if post.CommitSHA != "" && len(post.Commits) == 0 {
		out = append(out, styleMuted.Render(truncateANSI("Commit: "+post.CommitSHA, innerW)))
	}

	if isDecisionPost(post) {
		out = append(out, buildDecisionCardLines(post, innerW)...)
		if strings.TrimSpace(post.Body) != "" {
			out = append(out, "")
			rendered := RenderMarkdown(post.Body, innerW)
			out = append(out, strings.Split(rendered, "\n")...)
		}
		return out
	}

	rendered := RenderMarkdown(post.Body, innerW)
	out = append(out, strings.Split(rendered, "\n")...)
	return out
}

func isDecisionPost(post *storePostAlias) bool {
	if post == nil {
		return false
	}
	return strings.TrimSpace(post.Ask) != "" || len(post.Options) > 0
}

func isPendingDecisionPost(post *storePostAlias) bool {
	if post == nil {
		return false
	}
	return isDecisionPost(post) && strings.TrimSpace(post.AnsweredOption) == ""
}

func buildDecisionCardLines(post *storePostAlias, innerW int) []string {
	if !isDecisionPost(post) {
		return nil
	}
	if innerW < 14 {
		innerW = 14
	}
	answered := strings.TrimSpace(post.AnsweredOption) != ""
	rail := styleWarn.Render("┃ ")
	if answered {
		rail = styleOK.Render("┃ ")
	}
	contentW := maxInt(8, innerW-2)

	var out []string
	if answered {
		out = append(out, styleOK.Bold(true).Render(truncateANSI("┃ ✓ 决策卡 · 已拍板", innerW)))
	} else {
		out = append(out, styleWarn.Bold(true).Render(truncateANSI("┃ ⚡ 决策卡 · 待拍板", innerW)))
	}

	if ask := strings.TrimSpace(post.Ask); ask != "" {
		askStyle := lipgloss.NewStyle().Bold(true)
		for _, wl := range wrapLine(ask, contentW) {
			out = append(out, rail+askStyle.Render(wl))
		}
	}

	if answered {
		ans := strings.TrimSpace(post.AnsweredOption)
		verdictLine := fmt.Sprintf("✓ 已拍板: %s", ans)
		if post.AnsweredBySeq > 0 {
			verdictLine = fmt.Sprintf("✓ 已拍板: %s (#%d)", ans, post.AnsweredBySeq)
		}
		verdictStyle := styleOK.Bold(true)
		for _, wl := range wrapLine(verdictLine, contentW) {
			out = append(out, rail+verdictStyle.Render(wl))
		}
		for idx, opt := range post.Options {
			label := decisionOptionDisplayLabel(opt, idx)
			chosen := decisionOptionMatchesAnswer(opt, idx, ans)
			prefix := "· "
			if chosen {
				prefix = "✓ "
			}
			lineText := fmt.Sprintf("%s[%d] %s", prefix, idx+1, label)
			if opt.Recommended {
				lineText = fmt.Sprintf("%s[%d] ★ %s (推荐)", prefix, idx+1, label)
			}
			optLines := wrapDecisionOptionText(lineText, contentW)
			for li, wl := range optLines {
				indent := "  "
				if li > 0 {
					indent = "    "
				}
				if chosen {
					out = append(out, truncateANSI(rail+indent+styleOK.Render(wl), innerW))
				} else {
					out = append(out, truncateANSI(rail+indent+styleMuted.Render(wl), innerW))
				}
			}
		}
		return out
	}

	for idx, opt := range post.Options {
		label := decisionOptionDisplayLabel(opt, idx)
		lineText := fmt.Sprintf("[%d] %s", idx+1, label)
		if opt.Recommended {
			lineText = fmt.Sprintf("[%d] ★ %s (推荐)", idx+1, label)
		}
		if desc := strings.TrimSpace(opt.Description); desc != "" {
			lineText += " — " + desc
		}
		optLines := wrapDecisionOptionText(lineText, contentW)
		for li, wl := range optLines {
			indent := "  "
			if li > 0 {
				indent = "    "
			}
			if opt.Recommended {
				out = append(out, truncateANSI(rail+indent+styleFooterKey.Render(wl), innerW))
			} else {
				out = append(out, truncateANSI(rail+indent+styleHeaderMeta.Render(wl), innerW))
			}
		}
	}

	if len(post.Options) > 0 {
		maxKey := minInt(9, len(post.Options))
		hint := fmt.Sprintf("按数字键 1..%d 直接拍板", maxKey)
		if maxKey == 1 {
			hint = "按数字键 1 直接拍板"
		}
		hintW := maxInt(6, contentW-2)
		for _, wl := range wrapLine(hint, hintW) {
			out = append(out, truncateANSI(rail+"  "+styleWarn.Render(wl), innerW))
		}
	}
	return out
}

func wrapDecisionOptionText(text string, contentW int) []string {
	firstW := maxInt(6, contentW-2)
	if visWidth(text) <= firstW {
		return []string{text}
	}
	return wrapLine(text, maxInt(6, contentW-4))
}

func decisionOptionDisplayLabel(opt store.DecisionOption, idx int) string {
	if s := strings.TrimSpace(opt.Label); s != "" {
		return s
	}
	if s := strings.TrimSpace(opt.ID); s != "" {
		return s
	}
	return fmt.Sprintf("选项 %d", idx+1)
}

func decisionOptionMatchesAnswer(opt store.DecisionOption, idx int, answered string) bool {
	ans := strings.TrimSpace(answered)
	if ans == "" {
		return false
	}
	if strings.EqualFold(ans, strings.TrimSpace(opt.ID)) && strings.TrimSpace(opt.ID) != "" {
		return true
	}
	if strings.EqualFold(ans, strings.TrimSpace(opt.Label)) && strings.TrimSpace(opt.Label) != "" {
		return true
	}
	if n, err := strconv.Atoi(ans); err == nil && n == idx+1 {
		return true
	}
	return false
}

func compactRepoLabel(repo string, subRepos []store.SubRepoSpec) string {
	r := strings.TrimSpace(repo)
	if r == "" {
		return ""
	}
	cleanR := strings.TrimRight(filepath.Clean(r), "/\\")
	for _, sr := range subRepos {
		name := strings.TrimSpace(sr.Name)
		if name == "" {
			continue
		}
		if strings.EqualFold(r, name) {
			return name
		}
		if p := strings.TrimSpace(sr.Path); p != "" && strings.TrimRight(filepath.Clean(p), "/\\") == cleanR {
			return name
		}
		if ep := strings.TrimSpace(sr.EffectivePath); ep != "" && strings.TrimRight(filepath.Clean(ep), "/\\") == cleanR {
			return name
		}
	}
	if strings.ContainsAny(r, "/\\") {
		base := filepath.Base(cleanR)
		if base != "" && base != "." && base != string(filepath.Separator) {
			return base
		}
	}
	return r
}

func shortCommitSHA(sha string) string {
	s := strings.TrimSpace(sha)
	if len(s) > 12 {
		return s[:8]
	}
	return s
}

func formatMultiRepoMetaLines(post *storePostAlias, subRepos []store.SubRepoSpec, innerW int) []string {
	if post == nil {
		return nil
	}
	if innerW < 10 {
		innerW = 10
	}
	lockSeg := ""
	if lr := strings.TrimSpace(post.LockRepo); lr != "" {
		lockSeg = "子仓写锁: " + compactRepoLabel(lr, subRepos)
	}
	var commitItems []string
	if len(post.Commits) > 0 {
		keys := make([]string, 0, len(post.Commits))
		for k := range post.Commits {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			sha := shortCommitSHA(post.Commits[k])
			if sha == "" {
				continue
			}
			label := compactRepoLabel(k, subRepos)
			if label == "" {
				label = k
			}
			commitItems = append(commitItems, label+"="+sha)
		}
	}
	commitSeg := ""
	if len(commitItems) > 0 {
		commitSeg = "多仓提交: " + strings.Join(commitItems, ", ")
	}
	if lockSeg == "" && commitSeg == "" {
		return nil
	}
	if lockSeg != "" && commitSeg != "" {
		combined := lockSeg + " │ " + commitSeg
		if visWidth(combined) <= innerW {
			return []string{combined}
		}
	}

	var out []string
	if lockSeg != "" {
		out = append(out, wrapLine(lockSeg, innerW)...)
	}
	if len(commitItems) > 0 {
		if visWidth(commitSeg) <= innerW {
			out = append(out, commitSeg)
		} else {
			cur := "多仓提交: "
			for i, item := range commitItems {
				sep := ""
				if i > 0 && cur != "  " {
					sep = ", "
				}
				cand := cur + sep + item
				if visWidth(cand) <= innerW {
					cur = cand
					continue
				}
				if cur != "多仓提交: " && cur != "  " {
					out = append(out, truncateANSI(cur, innerW))
					cur = "  " + item
				} else {
					for _, wl := range wrapLine(cur+item, innerW) {
						out = append(out, wl)
					}
					cur = "  "
				}
			}
			if cur != "多仓提交: " && cur != "  " {
				out = append(out, wrapLine(cur, innerW)...)
			}
		}
	}
	return out
}

func resolveLeaseRepoName(lease store.WriteLease, sess store.Session) string {
	if name := compactRepoLabel(lease.RepoRoot, sess.SubRepos); name != "" {
		return name
	}
	if name := compactRepoLabel(sess.RepoRoot, sess.SubRepos); name != "" {
		return name
	}
	return "主仓"
}

func memberHasAnyWriteLock(status store.SessionStatus, memberName string) bool {
	if strings.TrimSpace(memberName) == "" {
		return false
	}
	if len(status.Leases) > 0 {
		for _, l := range status.Leases {
			if l.OwnerMember == memberName && l.Status != "released" {
				return true
			}
		}
		return false
	}
	return status.Lease.OwnerMember == memberName && status.Lease.Status != "released"
}

func formatThreadDeps(deps []string) string {
	if len(deps) == 0 {
		return ""
	}
	clean := make([]string, 0, len(deps))
	for _, d := range deps {
		if t := strings.TrimSpace(d); t != "" {
			clean = append(clean, t)
		}
	}
	if len(clean) == 0 {
		return ""
	}
	return "← " + strings.Join(clean, ",")
}

func planHasDAGDeps(threads []store.PlanThread) bool {
	for _, th := range threads {
		if formatThreadDeps(th.Deps) != "" {
			return true
		}
	}
	return false
}

func formatMultiRepoLeaseSummaryHeader(status store.SessionStatus, maxCols int) string {
	if len(status.Leases) <= 1 {
		if status.Lease.OwnerMember == "" {
			return styleMuted.Render("🔓无锁")
		}
		if status.Lease.Status == "stale_alert" {
			return styleError.Render("⚠🔒@" + status.Lease.OwnerMember)
		}
		return styleWarn.Render("🔒@" + status.Lease.OwnerMember)
	}
	var held []string
	hasStale := false
	for _, l := range status.Leases {
		if strings.TrimSpace(l.OwnerMember) == "" || l.Status == "released" {
			continue
		}
		repo := resolveLeaseRepoName(l, status.Session)
		if l.Status == "stale_alert" {
			hasStale = true
			held = append(held, "⚠"+repo+":@"+l.OwnerMember)
		} else {
			held = append(held, repo+":@"+l.OwnerMember)
		}
	}
	if len(held) == 0 {
		return styleMuted.Render(truncateANSI(fmt.Sprintf("🔓多仓(%d)无锁", len(status.Leases)), maxCols))
	}
	raw := "🔒" + strings.Join(held, ",")
	if maxCols > 0 {
		raw = truncateANSI(raw, maxCols)
	}
	if hasStale {
		return styleError.Render(raw)
	}
	return styleWarn.Render(raw)
}

func formatMultiRepoLeaseRows(status store.SessionStatus, innerW int) []string {
	if len(status.Leases) <= 1 {
		return nil
	}
	if innerW < 10 {
		innerW = 10
	}
	rows := make([]string, 0, len(status.Leases))
	for _, l := range status.Leases {
		repo := resolveLeaseRepoName(l, status.Session)
		ownerPlain := "无锁"
		ownerStyled := styleMuted.Render(ownerPlain)
		if strings.TrimSpace(l.OwnerMember) != "" && l.Status != "released" {
			if l.Status == "stale_alert" {
				ownerPlain = "⚠@" + l.OwnerMember
				ownerStyled = styleError.Render(ownerPlain)
			} else {
				ownerPlain = "@" + l.OwnerMember
				ownerStyled = styleWarn.Render(ownerPlain)
			}
		}
		maxRepoW := innerW - 4 - visWidth(ownerPlain)
		if maxRepoW < 4 {
			maxRepoW = 4
		}
		repoShown := truncateANSI(repo, maxRepoW)
		line := "  " + styleHeaderMeta.Render(repoShown) + styleMuted.Render(": ") + ownerStyled
		rows = append(rows, truncateANSI(line, innerW))
	}
	return rows
}

func emptyOrDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}
