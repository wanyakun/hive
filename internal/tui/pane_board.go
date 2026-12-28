package tui

import (
	"fmt"
	"strings"
	"time"
)

// renderBoardBox renders the unified [2] Board view:
// - Master-Detail split (post list on top + live Markdown/Diff preview on bottom)
// - Expanded full-detail mode when user presses Enter while focused on right pane
func renderBoardBox(m *BoardModel, width, height int) string {
	innerW := m.surfaceInnerWidth(width)
	innerH := m.surfaceInnerHeight(height)
	focused := m.focusPane == focusRight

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
		if selected {
			plain := fmt.Sprintf("%s#%d %s [%s] @%s%s | %s%s",
				prefix, p.Seq, ts, strings.ToUpper(p.Type), p.Author, mentions, p.Title, verdict)
			rows = append(rows, renderHighlightRow(plain, innerW))
		} else {
			styled := fmt.Sprintf("  #%d %s %s @%s%s | %s%s",
				p.Seq, styleMuted.Render(ts), postTypeBadge(p.Type), p.Author, mentions, p.Title, verdict)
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
		previewLines := buildPostDetailLines(post, innerW)
		if len(previewLines) > previewH {
			previewLines = previewLines[:previewH]
		}
		allLines = append(allLines, previewLines...)
	}

	title := fmt.Sprintf("[2] 协作留言板 (%d 条 · Enter 展开全文)", len(m.posts))
	return m.renderSurface(title, focused, allLines, width, height)
}

func renderExpandedPostDetailBox(m *BoardModel, post *storePostAlias, width, height, innerW, innerH int, focused bool) string {
	var header []string
	header = append(header, fmt.Sprintf("#%d %s %s", post.Seq, postTypeBadge(post.Type), styleSectionTitle.Render(post.Title)))
	mentions := "-"
	if len(post.Mentions) > 0 {
		mentions = "@" + strings.Join(post.Mentions, ", @")
	}
	meta := fmt.Sprintf("作者: @%s | 点名: %s | 写锁: @%s | 判定: %s | R%d | %s",
		post.Author, mentions, emptyOrDash(post.LockAfter), emptyOrDash(post.Verdict),
		post.ReviewRound, time.Unix(post.CreatedAt, 0).Format("01-02 15:04:05"))
	header = append(header, styleMuted.Render(meta))
	if post.CommitSHA != "" {
		header = append(header, styleMuted.Render("Commit: "+post.CommitSHA))
	}
	header = append(header, styleDivider.Render(strings.Repeat("─", innerW)))

	bodyHeight := innerH - len(header)
	if bodyHeight < 1 {
		bodyHeight = 1
	}

	bodyLines := strings.Split(RenderMarkdown(post.Body, innerW), "\n")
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
	return m.renderSurface(title, focused, out, width, height)
}

func buildPostDetailLines(post *storePostAlias, innerW int) []string {
	var out []string
	mentions := "-"
	if len(post.Mentions) > 0 {
		mentions = "@" + strings.Join(post.Mentions, ",@")
	}
	meta := fmt.Sprintf("#%d %s @%s -> %s | 写锁:@%s | %s",
		post.Seq, postTypeBadge(post.Type), post.Author, mentions,
		emptyOrDash(post.LockAfter), time.Unix(post.CreatedAt, 0).Format("15:04:05"))
	out = append(out, meta)
	if post.CommitSHA != "" {
		out = append(out, styleMuted.Render("Commit: "+post.CommitSHA))
	}
	rendered := RenderMarkdown(post.Body, innerW)
	out = append(out, strings.Split(rendered, "\n")...)
	return out
}

func emptyOrDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}
