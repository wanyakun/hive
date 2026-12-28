package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/wanyakun/hive/internal/cockpit"
	"github.com/wanyakun/hive/internal/config"
)

// Theme defines a complete terminal color theme shared across Hive Terminal and Hive Desktop.
type Theme struct {
	ID           string
	Name         string
	IsLight      bool
	Primary      string
	Accent       string
	Muted        string
	Border       string
	ActiveBorder string
	SidebarBg    string
	CanvasBg     string
	PopupBg      string
	Warn         string
	Danger       string
	Success      string
	Unread       string
	Text         string
	SelectedFg   string
	SelectedBg   string
	BadgeFg      string
	ButtonIdleBg string
	CodeInline   string
}

var builtinThemes = []Theme{
	{
		ID:           "hive-dark",
		Name:         "Hive Dark",
		IsLight:      false,
		Primary:      "#3794FF",
		Accent:       "#60A5FA",
		Muted:        "#ACACAC",
		Border:       "#2A2A2E",
		ActiveBorder: "#3F3F46",
		SidebarBg:    "#18181A",
		CanvasBg:     "#0F0F10",
		PopupBg:      "#1C1C1F",
		Warn:         "#FACC15",
		Danger:       "#FF6568",
		Success:      "#86EFAC",
		Unread:       "#60A5FA",
		Text:         "#F0F0F0",
		SelectedFg:   "#FFFFFF",
		SelectedBg:   "#2E2E32",
		BadgeFg:      "#0A0A0A",
		ButtonIdleBg: "#262629",
		CodeInline:   "#FDBA74",
	},
	{
		ID:           "hive-light",
		Name:         "Hive Light",
		IsLight:      true,
		Primary:      "#007ACC",
		Accent:       "#1D4ED8",
		Muted:        "#696969",
		Border:       "#E4E4E7",
		ActiveBorder: "#D4D4D8",
		SidebarBg:    "#F4F4F5",
		CanvasBg:     "#FFFFFF",
		PopupBg:      "#FFFFFF",
		Warn:         "#CA8A04",
		Danger:       "#E40014",
		Success:      "#147638",
		Unread:       "#3B82F6",
		Text:         "#0A0A0A",
		SelectedFg:   "#0A0A0A",
		SelectedBg:   "#E4E4E7",
		BadgeFg:      "#FFFFFF",
		ButtonIdleBg: "#ECECEF",
		CodeInline:   "#895503",
	},
	{
		ID:           "tokyo-night",
		Name:         "Tokyo Night",
		IsLight:      false,
		Primary:      "#7AA2F7",
		Accent:       "#BB9AF7",
		Muted:        "#565F89",
		Border:       "#292E42",
		ActiveBorder: "#3B4261",
		SidebarBg:    "#16161E",
		CanvasBg:     "#1A1B26",
		PopupBg:      "#1F2335",
		Warn:         "#E0AF68",
		Danger:       "#F7768E",
		Success:      "#9ECE6A",
		Unread:       "#7DCFFF",
		Text:         "#C0CAF5",
		SelectedFg:   "#C0CAF5",
		SelectedBg:   "#33467C",
		BadgeFg:      "#1A1B26",
		ButtonIdleBg: "#24283B",
		CodeInline:   "#FF9E64",
	},
	{
		ID:           "catppuccin-mocha",
		Name:         "Catppuccin Mocha",
		IsLight:      false,
		Primary:      "#89B4FA",
		Accent:       "#CBA6F7",
		Muted:        "#6C7086",
		Border:       "#313244",
		ActiveBorder: "#45475A",
		SidebarBg:    "#181825",
		CanvasBg:     "#1E1E2E",
		PopupBg:      "#24273A",
		Warn:         "#F9E2AF",
		Danger:       "#F38BA8",
		Success:      "#A6E3A1",
		Unread:       "#74C7EC",
		Text:         "#CDD6F4",
		SelectedFg:   "#CDD6F4",
		SelectedBg:   "#45475A",
		BadgeFg:      "#1E1E2E",
		ButtonIdleBg: "#313244",
		CodeInline:   "#FAB387",
	},
	{
		ID:           "catppuccin-latte",
		Name:         "Catppuccin Latte",
		IsLight:      true,
		Primary:      "#1E66F5",
		Accent:       "#8839EF",
		Muted:        "#6C6F85",
		Border:       "#CCD0DA",
		ActiveBorder: "#BCC0CC",
		SidebarBg:    "#E6E9EF",
		CanvasBg:     "#EFF1F5",
		PopupBg:      "#FFFFFF",
		Warn:         "#DF8E1D",
		Danger:       "#D20F39",
		Success:      "#40A02B",
		Unread:       "#209FB5",
		Text:         "#4C4F69",
		SelectedFg:   "#4C4F69",
		SelectedBg:   "#DCE0E8",
		BadgeFg:      "#EFF1F5",
		ButtonIdleBg: "#DCE0E8",
		CodeInline:   "#FE640B",
	},
	{
		ID:           "nord",
		Name:         "Nord",
		IsLight:      false,
		Primary:      "#88C0D0",
		Accent:       "#81A1C1",
		Muted:        "#616E88",
		Border:       "#3B4252",
		ActiveBorder: "#4C566A",
		SidebarBg:    "#242933",
		CanvasBg:     "#2E3440",
		PopupBg:      "#3B4252",
		Warn:         "#EBCB8B",
		Danger:       "#BF616A",
		Success:      "#A3BE8C",
		Unread:       "#88C0D0",
		Text:         "#D8DEE9",
		SelectedFg:   "#ECEFF4",
		SelectedBg:   "#434C5E",
		BadgeFg:      "#2E3440",
		ButtonIdleBg: "#3B4252",
		CodeInline:   "#D08770",
	},
	{
		ID:           "gruvbox-dark",
		Name:         "Gruvbox Dark",
		IsLight:      false,
		Primary:      "#FABD2F",
		Accent:       "#8EC07C",
		Muted:        "#928374",
		Border:       "#3C3836",
		ActiveBorder: "#504945",
		SidebarBg:    "#1D2021",
		CanvasBg:     "#282828",
		PopupBg:      "#32302F",
		Warn:         "#FE8019",
		Danger:       "#FB4934",
		Success:      "#B8BB26",
		Unread:       "#83A598",
		Text:         "#EBDBB2",
		SelectedFg:   "#FBF1C7",
		SelectedBg:   "#504945",
		BadgeFg:      "#282828",
		ButtonIdleBg: "#3C3836",
		CodeInline:   "#D3869B",
	},
	{
		ID:           "gruvbox-light",
		Name:         "Gruvbox Light",
		IsLight:      true,
		Primary:      "#458588",
		Accent:       "#B57614",
		Muted:        "#7C6F64",
		Border:       "#D5C4A1",
		ActiveBorder: "#BDAE93",
		SidebarBg:    "#F2E5BC",
		CanvasBg:     "#FBF1C7",
		PopupBg:      "#FBF1C7",
		Warn:         "#AF3A03",
		Danger:       "#9D0006",
		Success:      "#79740E",
		Unread:       "#076678",
		Text:         "#3C3836",
		SelectedFg:   "#282828",
		SelectedBg:   "#EBDBB2",
		BadgeFg:      "#FBF1C7",
		ButtonIdleBg: "#EBDBB2",
		CodeInline:   "#8F3F71",
	},
}

// CockpitPaletteForTheme converts a TUI Theme into the corresponding tmux cockpit surface palette.
func CockpitPaletteForTheme(th Theme) cockpit.CockpitPalette {
	return cockpit.CockpitPalette{
		SidebarBg:      th.SidebarBg,
		CanvasBg:       th.CanvasBg,
		PopupBg:        th.PopupBg,
		TextFg:         th.Text,
		BorderFg:       th.Border,
		ActiveBorderFg: th.ActiveBorder,
	}
}

var activeThemeID = "hive-dark"

// AllThemes returns all built-in TUI themes in display order.
func AllThemes() []Theme {
	out := make([]Theme, len(builtinThemes))
	copy(out, builtinThemes)
	return out
}

// ThemeByID looks up a theme by ID or legacy alias (case-insensitive), falling back to Hive Dark.
func ThemeByID(id string) Theme {
	q := strings.ToLower(strings.TrimSpace(id))
	switch q {
	case "catppuccin", "mocha":
		q = "catppuccin-mocha"
	case "latte":
		q = "catppuccin-latte"
	case "gruvbox":
		q = "gruvbox-dark"
	case "dark", "system":
		q = "hive-dark"
	case "light":
		q = "hive-light"
	}
	for _, th := range builtinThemes {
		if th.ID == q || strings.ToLower(th.Name) == q {
			return th
		}
	}
	return builtinThemes[0]
}

// ActiveTheme returns the currently applied TUI Theme.
func ActiveTheme() Theme {
	return ThemeByID(activeThemeID)
}

// NextThemeID returns the next theme ID in rotation after cur.
func NextThemeID(cur string) string {
	resolved := ThemeByID(cur).ID
	for i, th := range builtinThemes {
		if th.ID == resolved {
			return builtinThemes[(i+1)%len(builtinThemes)].ID
		}
	}
	return builtinThemes[0].ID
}

// ApplyTheme rebuilds all lipgloss styles cleanly for theme id and returns the applied Theme.
func ApplyTheme(id string) Theme {
	th := ThemeByID(id)
	activeThemeID = th.ID

	cPrimary := lipgloss.Color(th.Primary)
	cAccent := lipgloss.Color(th.Accent)
	cMuted := lipgloss.Color(th.Muted)
	cBorder := lipgloss.Color(th.Border)
	cWarn := lipgloss.Color(th.Warn)
	cDanger := lipgloss.Color(th.Danger)
	cSuccess := lipgloss.Color(th.Success)
	cText := lipgloss.Color(th.Text)
	cSelFg := lipgloss.Color(th.SelectedFg)
	cSelBg := lipgloss.Color(th.SelectedBg)
	cBadgeFg := lipgloss.Color(th.BadgeFg)
	cBtnIdleBg := lipgloss.Color(th.ButtonIdleBg)
	cCode := lipgloss.Color(th.CodeInline)

	colorPrimary = lipgloss.AdaptiveColor{Light: th.Primary, Dark: th.Primary}
	colorAccent = lipgloss.AdaptiveColor{Light: th.Accent, Dark: th.Accent}
	colorMuted = lipgloss.AdaptiveColor{Light: th.Muted, Dark: th.Muted}
	colorSubtle = lipgloss.AdaptiveColor{Light: th.Border, Dark: th.Border}
	colorWarn = lipgloss.AdaptiveColor{Light: th.Warn, Dark: th.Warn}
	colorDanger = lipgloss.AdaptiveColor{Light: th.Danger, Dark: th.Danger}
	colorSuccess = lipgloss.AdaptiveColor{Light: th.Success, Dark: th.Success}

	styleBrand = lipgloss.NewStyle().Bold(true).Foreground(cBadgeFg).Background(cPrimary).Padding(0, 1)
	styleHeaderMeta = lipgloss.NewStyle().Foreground(cText)
	styleTabActive = lipgloss.NewStyle().Bold(true).Foreground(cBadgeFg).Background(cPrimary).Padding(0, 1)
	styleTabInactive = lipgloss.NewStyle().Foreground(cMuted).Padding(0, 1)
	styleSectionTitle = lipgloss.NewStyle().Bold(true).Foreground(cAccent)
	styleBorderFocused = lipgloss.NewStyle().Foreground(cPrimary)
	styleBorderMuted = lipgloss.NewStyle().Foreground(cBorder)
	styleTitleFocused = lipgloss.NewStyle().Bold(true).Foreground(cPrimary)
	styleTitleMuted = lipgloss.NewStyle().Bold(true).Foreground(cMuted)
	styleDivider = lipgloss.NewStyle().Foreground(cBorder)
	styleSelectedRow = lipgloss.NewStyle().Bold(true).Foreground(cSelFg).Background(cSelBg)
	styleButtonActive = lipgloss.NewStyle().Bold(true).Foreground(cBadgeFg).Background(cPrimary).Padding(0, 1)
	styleButtonInactive = lipgloss.NewStyle().Foreground(cMuted).Background(cBtnIdleBg).Padding(0, 1)
	styleRadioActive = lipgloss.NewStyle().Bold(true).Foreground(cPrimary)
	styleRadioInactive = lipgloss.NewStyle().Foreground(cMuted)
	styleMuted = lipgloss.NewStyle().Foreground(cMuted)
	styleWarn = lipgloss.NewStyle().Foreground(cWarn)
	styleError = lipgloss.NewStyle().Foreground(cDanger)
	styleOK = lipgloss.NewStyle().Foreground(cSuccess)
	styleFooterKey = lipgloss.NewStyle().Bold(true).Foreground(cPrimary)
	styleMDHeading = lipgloss.NewStyle().Bold(true).Foreground(cAccent)
	styleMDQuote = lipgloss.NewStyle().Foreground(cMuted).Italic(true)
	styleMDCode = lipgloss.NewStyle().Foreground(cCode)
	styleDiffAdd = lipgloss.NewStyle().Foreground(cSuccess)
	styleDiffDel = lipgloss.NewStyle().Foreground(cDanger)
	styleDiffHunk = lipgloss.NewStyle().Foreground(cPrimary)

	return th
}

// uiPrefsPath returns <HIVE_HOME>/ui-prefs.json shared between Hive Desktop and Hive Terminal.
func uiPrefsPath() (string, error) {
	paths, err := config.ResolveHomePaths()
	if err != nil {
		return "", err
	}
	return filepath.Join(paths.Root, "ui-prefs.json"), nil
}

func readUIPrefsMap() map[string]any {
	out := make(map[string]any)
	p, err := uiPrefsPath()
	if err != nil {
		return out
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return out
	}
	_ = json.Unmarshal(raw, &out)
	return out
}

func writeUIPrefsMap(m map[string]any) error {
	p, err := uiPrefsPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// LoadSavedTheme loads the persisted theme_id from <HIVE_HOME>/ui-prefs.json (defaults to "hive-dark").
func LoadSavedTheme() string {
	m := readUIPrefsMap()
	if raw, ok := m["theme_id"].(string); ok && strings.TrimSpace(raw) != "" {
		return ThemeByID(raw).ID
	}
	return "hive-dark"
}

// SaveThemePreference persists theme_id into <HIVE_HOME>/ui-prefs.json while preserving desktop/project keys.
func SaveThemePreference(id string) error {
	m := readUIPrefsMap()
	m["theme_id"] = ThemeByID(id).ID
	return writeUIPrefsMap(m)
}

// SaveIdleSleepPreference persists idle_terminal_sleep_mins into <HIVE_HOME>/ui-prefs.json
// so Hive Terminal and Hive Desktop share the same idle terminal sleep threshold.
func SaveIdleSleepPreference(mins int) error {
	if mins < 0 {
		mins = 0
	}
	m := readUIPrefsMap()
	m["idle_terminal_sleep_mins"] = mins
	return writeUIPrefsMap(m)
}
