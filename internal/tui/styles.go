package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

var (
	colorPrimary = lipgloss.AdaptiveColor{Light: "#0F766E", Dark: "#2DD4BF"}
	colorAccent  = lipgloss.AdaptiveColor{Light: "#1D4ED8", Dark: "#60A5FA"}
	colorMuted   = lipgloss.AdaptiveColor{Light: "#6B7280", Dark: "#9CA3AF"}
	colorSubtle  = lipgloss.AdaptiveColor{Light: "#CBD5E1", Dark: "#334155"}
	colorWarn    = lipgloss.AdaptiveColor{Light: "#B45309", Dark: "#FBBF24"}
	colorDanger  = lipgloss.AdaptiveColor{Light: "#B91C1C", Dark: "#F87171"}
	colorSuccess = lipgloss.AdaptiveColor{Light: "#15803D", Dark: "#4ADE80"}

	styleBrand = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#0B1120")).
			Background(colorPrimary).
			Padding(0, 1)

	styleHeaderMeta = lipgloss.NewStyle().
			Foreground(lipgloss.AdaptiveColor{Light: "#111827", Dark: "#E5E7EB"})

	styleTabActive = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#0B1120")).
			Background(colorPrimary).
			Padding(0, 1)

	styleTabInactive = lipgloss.NewStyle().
				Foreground(colorMuted).
				Padding(0, 1)

	styleSectionTitle = lipgloss.NewStyle().
				Bold(true).
				Foreground(colorAccent)

	styleBorderFocused = lipgloss.NewStyle().Foreground(colorPrimary)
	styleBorderMuted   = lipgloss.NewStyle().Foreground(colorSubtle)
	styleTitleFocused  = lipgloss.NewStyle().Bold(true).Foreground(colorPrimary)
	styleTitleMuted    = lipgloss.NewStyle().Bold(true).Foreground(colorMuted)

	styleDivider = lipgloss.NewStyle().
			Foreground(colorSubtle)

	styleSelectedRow = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.AdaptiveColor{Light: "#0F172A", Dark: "#F8FAFC"}).
				Background(lipgloss.AdaptiveColor{Light: "#DBEAFE", Dark: "#1E3A5F"})

	styleButtonActive = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("#0B1120")).
				Background(colorPrimary).
				Padding(0, 1)

	styleButtonInactive = lipgloss.NewStyle().
				Foreground(colorMuted).
				Background(lipgloss.AdaptiveColor{Light: "#E5E7EB", Dark: "#1F2937"}).
				Padding(0, 1)

	styleRadioActive   = lipgloss.NewStyle().Bold(true).Foreground(colorPrimary)
	styleRadioInactive = lipgloss.NewStyle().Foreground(colorMuted)

	styleMuted = lipgloss.NewStyle().Foreground(colorMuted)
	styleWarn  = lipgloss.NewStyle().Foreground(colorWarn)
	styleError = lipgloss.NewStyle().Foreground(colorDanger)
	styleOK    = lipgloss.NewStyle().Foreground(colorSuccess)

	styleFooterKey = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorPrimary)

	styleMDHeading = lipgloss.NewStyle().Bold(true).Foreground(colorAccent)
	styleMDQuote   = lipgloss.NewStyle().Foreground(colorMuted).Italic(true)
	styleMDCode    = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "#7C2D12", Dark: "#FDBA74"})
	styleDiffAdd   = lipgloss.NewStyle().Foreground(colorSuccess)
	styleDiffDel   = lipgloss.NewStyle().Foreground(colorDanger)
	styleDiffHunk  = lipgloss.NewStyle().Foreground(colorPrimary)
)

func stateBadge(state string) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "working":
		return styleOK.Render("● 运行中")
	case "waiting":
		return styleMuted.Render("○ 待命")
	case "hibernated", "paused":
		return styleWarn.Render("⏸ 暂停")
	case "attached":
		return lipgloss.NewStyle().Foreground(colorAccent).Render("⚡ 接管中")
	case "blocked", "needs_human":
		return styleWarn.Render("▲ 待人工")
	case "failed", "error":
		return styleError.Render("✗ 异常")
	case "killed", "retired":
		return styleMuted.Render("⊘ 已退役")
	default:
		return styleMuted.Render("· " + state)
	}
}

func postTypeBadge(postType string) string {
	switch strings.ToUpper(postType) {
	case "PATCH":
		return lipgloss.NewStyle().Bold(true).Foreground(colorAccent).Render("[PATCH]")
	case "REVIEW":
		return lipgloss.NewStyle().Bold(true).Foreground(colorPrimary).Render("[REVIEW]")
	case "DECISION":
		return lipgloss.NewStyle().Bold(true).Foreground(colorSuccess).Render("[DECISION]")
	case "QUESTION":
		return lipgloss.NewStyle().Bold(true).Foreground(colorWarn).Render("[QUESTION]")
	case "PROGRESS":
		return styleMuted.Render("[PROGRESS]")
	case "SYSTEM_ALERT":
		return lipgloss.NewStyle().Bold(true).Foreground(colorDanger).Render("[ALERT]")
	case "HUMAN_STEER":
		return lipgloss.NewStyle().Bold(true).Foreground(colorWarn).Render("[STEER]")
	default:
		return styleMuted.Render("[" + postType + "]")
	}
}

// RenderMarkdown renders board post Markdown and inline Git diffs cleanly within width visible columns.
func RenderMarkdown(text string, width int) string {
	if width < 16 {
		width = 16
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var out []string
	inCode := false
	isDiff := false

	for _, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if strings.HasPrefix(trimmed, "```") {
			if !inCode {
				inCode = true
				lang := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(trimmed, "```")))
				isDiff = lang == "diff" || lang == "patch"
				out = append(out, styleDivider.Render(truncateANSI("─── "+lang+" ───", width)))
			} else {
				inCode = false
				isDiff = false
				out = append(out, styleDivider.Render(truncateANSI("──────────", width)))
			}
			continue
		}

		if inCode {
			wrapped := wrapLine(raw, maxInt(8, width-2))
			for _, wl := range wrapped {
				switch {
				case isDiff && strings.HasPrefix(wl, "+") && !strings.HasPrefix(wl, "+++"):
					out = append(out, "  "+styleDiffAdd.Render(wl))
				case isDiff && strings.HasPrefix(wl, "-") && !strings.HasPrefix(wl, "---"):
					out = append(out, "  "+styleDiffDel.Render(wl))
				case isDiff && strings.HasPrefix(wl, "@@"):
					out = append(out, "  "+styleDiffHunk.Render(wl))
				default:
					out = append(out, "  "+styleMDCode.Render(wl))
				}
			}
			continue
		}

		if strings.HasPrefix(trimmed, "#") {
			heading := strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
			for _, wl := range wrapLine(heading, width) {
				out = append(out, styleMDHeading.Render(wl))
			}
			continue
		}
		if strings.HasPrefix(trimmed, ">") {
			quote := strings.TrimSpace(strings.TrimPrefix(trimmed, ">"))
			for _, wl := range wrapLine(quote, maxInt(8, width-2)) {
				out = append(out, styleMDQuote.Render("│ "+wl))
			}
			continue
		}
		for _, wl := range wrapLine(raw, width) {
			out = append(out, wl)
		}
	}
	return strings.Join(out, "\n")
}

func wrapLine(s string, maxCols int) []string {
	return wrapTextANSI(s, maxCols)
}

func truncateCols(s string, maxCols int) string {
	return truncateANSI(s, maxCols)
}
