// Package frontend implements PiG's native Slate TUI frontend slot member (D91).
//
// It renders PiG's interactive session in pi-slate's full workbench layout:
//   - Alternate-screen (`?1049h`/`?1049l`) fullscreen rendering with full-viewport
//     theme background painting and row-level DEC 2026 synchronized diff updates.
//   - PiG v0.9.0 D91 ScreenSession and StructuredTranscriptSession (`Toast`,
//     `AssistantTurn`, `FormCard`).
//   - Live side-by-side right-hand Session Sidebar (when width >= 100 && rows >= 30
//     and not in focused mode): session identity, model/thinking, 1/8-block CONTEXT
//     bar, token/cache hit telemetry, turns/cost, and live workspace path.
//   - Transcript scrolling (PgUp/PgDn, Shift+Up/Down, End, SGR/X10 mouse wheel)
//     with `Jump to latest ↓` indicator and automatic reset on new user messages.
//   - Styled Markdown rendering (fenced code blocks with language header and
//     highlighting, headings, lists, blockquotes, inline bold/italic/code/links,
//     and Slate callouts), `ToolCard.Diff` colored +/- rendering, and `Ctrl+E`
//     toggle to expand/collapse consecutive tool call groups.
//   - Slate bordered composer frame (┌── ... ──┐ / │ › ... │ / └── ... ──┘) with
//     soft-wrapped multiline editing and exact UTF-16 cursor tracking, inscribed
//     project/branch/model/thinking/context labels, command/file autocomplete hints,
//     and animated progress indicator (waves, dna-helix, snake, cylon-scanner).
//
// Set PIG_SLATE_STOCK_TUI=1 to fall back to PiG's stock ANSI renderer while
// keeping the pi-slate extension active.
package frontend

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
	"github.com/MichaelKinsy/PiG/extensions/sdk/tui"
	ternfe "github.com/MichaelKinsy/pigpen/piglets/pig-tern/frontend"
)

// Frontend is the Piglet frontend slot factory registered at build time.
func Frontend() fe.Frontend {
	return ternfe.Or(newSlateNativeFrontend(), &slateFrontend{})
}

type slateFrontend struct{}

var queryTerminalSizeFn = queryTerminalSize

func (f *slateFrontend) Open(env fe.Env) (fe.Session, error) {
	if env.Getenv != nil && env.Getenv("PIG_SLATE_STOCK_TUI") == "1" {
		return nil, nil
	}

	_, isBufOut := env.Out.(*bytes.Buffer)
	cols := env.Columns
	rows := 30
	if !isBufOut {
		if c, r, ok := queryTerminalSizeFn(); ok {
			if c > 0 && cols <= 0 {
				cols = c
			}
			if r > 0 {
				rows = r
			}
		}
	}
	if cols <= 0 {
		cols = 80
	}
	noColor := env.Getenv != nil && env.Getenv("NO_COLOR") != ""
	s := &session{
		env:                  env,
		cols:                 cols,
		rows:                 rows,
		isBufOut:             isBufOut,
		noColor:              noColor,
		startedAt:            time.Now(),
		nowFn:                time.Now,
		pal:                  defaultPalette(),
		mainNodes:            make([]treeNode, 0, 24),
		dockNodes:            make([]treeNode, 0, 8),
		overlays:             make([]treeNode, 0, 2),
		thinkTimes:           make(map[string]time.Duration),
		thinkStart:           make(map[string]time.Time),
		turnReceipts:         make(map[string]turnReceipt),
		toolGroupExpandState: make(map[string]bool),
		mcpAct:               newMcpActivityTracker(),
		loadedSkills:         make(map[string]bool),
		imageStore:           make(map[string]string),
	}
	s.reloadPrefs()
	s.enterAltScreenLocked()
	s.stopResize = watchResize(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.closed || s.suspended || s.isBufOut {
			return
		}
		if c, r, ok := queryTerminalSizeFn(); ok {
			changed := c != s.cols || r != s.rows
			if c > 0 {
				s.cols = c
			}
			if r > 0 {
				s.rows = r
			}
			if changed && len(s.prevLines) > 0 {
				s.prevLines = nil
				_ = s.paintLocked()
			}
		}
	})
	return s, nil
}

type modelDisplayPrefs struct {
	StripPrefixes   []string
	ProviderAliases map[string]string
	ProviderSuffix  bool
}

type slatePrefs struct {
	Focused           bool
	SidebarPercent    *int
	Progress          string
	Density           string
	FooterMode        string
	ShowPID           bool
	EffortBorderColor bool
	MessageLimit      int // 0 = unlimited
	OwnsSidebar       bool
	OwnsTranscript    bool
	OwnsFooter        bool
	ToolStyle         string // "default" | "claudecode"
	ModelDisplay      modelDisplayPrefs
	SidebarSections   sidebarFolds
	Shortcuts         map[string]any
}

type palette struct {
	bg          string
	panel       string
	surface     string
	accent      string
	border      string
	borderMuted string
	text        string
	muted       string
	dim         string
	success     string
	warning     string
	errorCol    string
	selected    string
	link        string
	keyword     string
	codeText    string
	diffAdd     string
	diffDel     string
	// Extended theme tokens (56-token schema)
	mdHeading         string
	mdQuote           string
	mdQuoteBorder     string
	mdHr              string
	mdListBullet      string
	toolTitle         string
	toolOutput        string
	bashMode          string
	syntaxComment     string
	syntaxFunction    string
	syntaxString      string
	syntaxNumber      string
	syntaxType        string
	syntaxOperator    string
	syntaxPunctuation string
	thinkingOff       string
	thinkingMinimal   string
	thinkingLow       string
	thinkingMedium    string
	thinkingHigh      string
	thinkingXhigh     string
	thinkingMax       string
}

func mixHexColor(fg, bg string, alpha float64) string {
	r1, g1, b1 := parseHex(bg)
	r2, g2, b2 := parseHex(fg)
	mix := func(a, b int) int {
		return int(math.Round(float64(a) + float64(b-a)*alpha))
	}
	return fmt.Sprintf("#%02x%02x%02x", mix(r1, r2), mix(g1, g2), mix(b1, b2))
}

func populateEffortStops(p *palette) {
	if p.thinkingOff == "" {
		p.thinkingOff = mixHexColor(p.accent, p.border, 0.00)
	}
	if p.thinkingMinimal == "" {
		p.thinkingMinimal = mixHexColor(p.accent, p.border, 0.10)
	}
	if p.thinkingLow == "" {
		p.thinkingLow = mixHexColor(p.accent, p.border, 0.20)
	}
	if p.thinkingMedium == "" {
		p.thinkingMedium = mixHexColor(p.accent, p.border, 0.32)
	}
	if p.thinkingHigh == "" {
		p.thinkingHigh = mixHexColor(p.accent, p.border, 0.44)
	}
	if p.thinkingXhigh == "" {
		p.thinkingXhigh = mixHexColor(p.accent, p.border, 0.57)
	}
	if p.thinkingMax == "" {
		p.thinkingMax = mixHexColor(p.accent, p.border, 0.70)
	}
}

func (p palette) effortColor(level string) string {
	switch strings.ToLower(level) {
	case "off":
		return p.thinkingOff
	case "minimal":
		return p.thinkingMinimal
	case "low":
		return p.thinkingLow
	case "medium":
		return p.thinkingMedium
	case "high":
		return p.thinkingHigh
	case "xhigh":
		return p.thinkingXhigh
	case "max":
		return p.thinkingMax
	default:
		return p.border
	}
}

func defaultPalette() palette {
	p := palette{
		bg:                "",
		panel:             "#1f2335",
		accent:            "#7aa2f7",
		border:            "#3b4261",
		borderMuted:       "#3b4261",
		text:              "#c0caf5",
		muted:             "#9aa5ce",
		dim:               "#737aa2",
		success:           "#9ece6a",
		warning:           "#e0af68",
		errorCol:          "#f7768e",
		selected:          "#24283b",
		link:              "#7aa2f7",
		keyword:           "#bb9af7",
		codeText:          "#c0caf5",
		diffAdd:           "#9ece6a",
		diffDel:           "#f7768e",
		mdHeading:         "#c0caf5",
		mdQuote:           "#9aa5ce",
		mdQuoteBorder:     "#3b4261",
		mdHr:              "#3b4261",
		mdListBullet:      "#7aa2f7",
		toolTitle:         "#c0caf5",
		toolOutput:        "#9aa5ce",
		bashMode:          "#9ece6a",
		syntaxComment:     "#737aa2",
		syntaxFunction:    "#7aa2f7",
		syntaxString:      "#9ece6a",
		syntaxNumber:      "#ff9e64",
		syntaxType:        "#e0af68",
		syntaxOperator:    "#7dcfff",
		syntaxPunctuation: "#9aa5ce",
	}
	populateEffortStops(&p)
	return p
}

func lightPalette() palette {
	p := palette{
		bg:                "#eff1f5",
		panel:             "#e6e9ef",
		surface:           "#ccd0da",
		accent:            "#1e66f5",
		border:            "#acb0be",
		borderMuted:       "#acb0be",
		text:              "#4c4f69",
		muted:             "#6c6f85",
		dim:               "#8c8fa1",
		success:           "#40a02b",
		warning:           "#df8e1d",
		errorCol:          "#d20f39",
		selected:          "#ccd0da",
		link:              "#1e66f5",
		keyword:           "#8839ef",
		codeText:          "#4c4f69",
		diffAdd:           "#40a02b",
		diffDel:           "#d20f39",
		mdHeading:         "#4c4f69",
		mdQuote:           "#6c6f85",
		mdQuoteBorder:     "#acb0be",
		mdHr:              "#acb0be",
		mdListBullet:      "#1e66f5",
		toolTitle:         "#4c4f69",
		toolOutput:        "#6c6f85",
		bashMode:          "#40a02b",
		syntaxComment:     "#8c8fa1",
		syntaxFunction:    "#1e66f5",
		syntaxString:      "#40a02b",
		syntaxNumber:      "#fe640b",
		syntaxType:        "#df8e1d",
		syntaxOperator:    "#04a5e5",
		syntaxPunctuation: "#6c6f85",
	}
	populateEffortStops(&p)
	return p
}

func paletteFromTheme(t *fe.Theme) palette {
	p := defaultPalette()
	if t != nil && !t.Dark {
		p = lightPalette()
		p.bg = ""
	}
	if t == nil || len(t.Colors) == 0 {
		return p
	}
	pick := func(fallback string, keys ...string) string {
		for _, key := range keys {
			if v := t.Colors[key]; strings.HasPrefix(v, "#") && len(v) == 7 {
				return v
			}
		}
		return fallback
	}
	// Preserve terminal default background unless the theme explicitly sets pageBg
	// (matching upstream pi-slate's system/default theme behavior).
	p.bg = pick("", "pageBg")
	p.panel = pick(p.panel, "infoBg", "customMessageBg", "toolErrorBg")
	p.surface = pick(p.surface, "selectedBg", "searchMatchBg")
	p.accent = pick(p.accent, "accent")
	p.border = pick(p.border, "border")
	p.borderMuted = pick(p.border, "borderMuted", "border")
	p.text = pick(p.text, "text")
	p.muted = pick(p.muted, "muted")
	p.dim = pick(p.dim, "dim")
	p.success = pick(p.success, "success")
	p.warning = pick(p.warning, "warning")
	p.errorCol = pick(p.errorCol, "error")
	p.selected = pick(p.selected, "selectedBg", "searchMatchBg")
	p.link = pick(p.link, "mdLink", "accent")
	p.keyword = pick(p.keyword, "syntaxKeyword", "accent")
	p.codeText = pick(p.codeText, "mdCodeBlock", "text")
	p.diffAdd = pick(p.diffAdd, "toolDiffAdded", "success")
	p.diffDel = pick(p.diffDel, "toolDiffRemoved", "error")
	p.mdHeading = pick(p.text, "mdHeading", "text")
	p.mdQuote = pick(p.muted, "mdQuote", "muted")
	p.mdQuoteBorder = pick(p.border, "mdQuoteBorder", "border")
	p.mdHr = pick(p.border, "mdHr", "border")
	p.mdListBullet = pick(p.accent, "mdListBullet", "accent")
	p.toolTitle = pick(p.text, "toolTitle", "text")
	p.toolOutput = pick(p.muted, "toolOutput", "muted")
	p.bashMode = pick(p.success, "bashMode", "success")
	p.syntaxComment = pick(p.dim, "syntaxComment", "dim")
	p.syntaxFunction = pick(p.accent, "syntaxFunction", "accent")
	p.syntaxString = pick(p.success, "syntaxString", "success")
	p.syntaxNumber = pick(p.warning, "syntaxNumber", "warning")
	p.syntaxType = pick(p.warning, "syntaxType", "warning")
	p.syntaxOperator = pick(p.accent, "syntaxOperator", "accent")
	p.syntaxPunctuation = pick(p.muted, "syntaxPunctuation", "muted")
	p.thinkingOff = pick("", "thinkingOff")
	p.thinkingMinimal = pick("", "thinkingMinimal")
	p.thinkingLow = pick("", "thinkingLow")
	p.thinkingMedium = pick("", "thinkingMedium")
	p.thinkingHigh = pick("", "thinkingHigh")
	p.thinkingXhigh = pick("", "thinkingXhigh")
	p.thinkingMax = pick("", "thinkingMax")
	populateEffortStops(&p)
	return p
}

func fgHex(hex string) string {
	r, g, b := parseHex(hex)
	return fmt.Sprintf("\x1b[38;2;%d;%d;%dm", r, g, b)
}

func bgHex(hex string) string {
	if !strings.HasPrefix(hex, "#") || len(hex) != 7 {
		return ""
	}
	r, g, b := parseHex(hex)
	return fmt.Sprintf("\x1b[48;2;%d;%d;%dm", r, g, b)
}

func parseHex(h string) (int, int, int) {
	h = strings.TrimPrefix(h, "#")
	if len(h) != 6 {
		return 192, 202, 245
	}
	r, _ := strconv.ParseInt(h[0:2], 16, 32)
	g, _ := strconv.ParseInt(h[2:4], 16, 32)
	b, _ := strconv.ParseInt(h[4:6], 16, 32)
	return int(r), int(g), int(b)
}

const (
	ansiReset     = "\x1b[0m"
	ansiBold      = "\x1b[1m"
	ansiItalic    = "\x1b[3m"
	ansiUnderline = "\x1b[4m"
)

// paintRowOnBg paints line across the full cols width on the given background hex,
// ensuring internal ANSI resets restore bg instead of bleeding the terminal default.
func paintRowOnBg(line, bg string, cols int) string {
	if cols <= 0 {
		return ""
	}
	clipped := tui.TruncateToWidth(line, cols, "", false)
	w := tui.VisibleWidth(clipped)
	bgSeq := bgHex(bg)
	if bgSeq == "" {
		if w < cols {
			return clipped + strings.Repeat(" ", cols-w)
		}
		return clipped
	}
	if clipped == "" {
		return bgSeq + strings.Repeat(" ", cols) + ansiReset
	}
	body := strings.ReplaceAll(clipped, ansiReset, ansiReset+bgSeq)
	var b strings.Builder
	b.Grow(len(bgSeq) + len(body) + (cols - w) + 2*len(ansiReset) + len(bgSeq))
	b.WriteString(bgSeq)
	b.WriteString(body)
	if w < cols {
		b.WriteString(ansiReset)
		b.WriteString(bgSeq)
		b.WriteString(strings.Repeat(" ", cols-w))
	}
	b.WriteString(ansiReset)
	return b.String()
}

func padRightBg(s, bg string, width int) string {
	clipped := tui.TruncateToWidth(s, width, "", false)
	w := tui.VisibleWidth(clipped)
	if w >= width {
		return clipped
	}
	bgSeq := bgHex(bg)
	return clipped + bgSeq + strings.Repeat(" ", width-w) + ansiReset
}

type treeNode struct {
	id   string
	node fe.Node
}

type prefsCache struct {
	loaded  bool
	path    string
	exists  bool
	modTime time.Time
	size    int64
}

type turnReceipt struct {
	dur time.Duration
	at  time.Time
}

type toolGroupHit struct {
	rowIdx  int // index in transcript slice
	groupID string
}

type session struct {
	mu sync.Mutex

	env       fe.Env
	cols      int
	rows      int
	isBufOut  bool
	noColor   bool
	startedAt time.Time
	nowFn     func() time.Time
	pal       palette
	prefs     slatePrefs
	prefCache prefsCache
	prefReads int // test instrumentation for mtime/size cache verification

	mainNodes []treeNode
	dockNodes []treeNode
	overlays  []treeNode

	lastEditor   *fe.Editor
	footer       *fe.Footer
	working      *fe.Working
	workingStart time.Time
	lastTurnDur  time.Duration
	lastTurnAt   time.Time
	turns        int
	thinkStart   map[string]time.Time
	thinkTimes   map[string]time.Duration
	turnReceipts map[string]turnReceipt // keyed by last mainNode ID when a turn completed
	sessionID    string
	perf         perfStats
	lastPerfTPS  float64

	// Transcript scrolling and per-group tool expansion state.
	scrollOffset         int
	maxScroll            int
	lastTranscriptLen    int
	toolGroupsExpanded   bool
	toolGroupExpandState map[string]bool
	toolGroupHits        []toolGroupHit
	lastVisibleStart     int

	// Composer selection, scroll, image placeholders, copy feedback.
	editorSelected      bool
	editorScrollOffset  int
	editorDockStartRow  int
	editorDockHeight    int
	imageStore          map[string]string
	imagePeekPath       string
	imagePeekNum        string
	copiedFeedback      string
	copiedFeedbackUntil time.Time
	revealedPaste       *revealedPasteState
	revealedPasteText   string

	// Sidebar interactive state, resources, resize drag, inspector modal.
	resources        sidebarResources
	resourcesLoaded  bool
	resourcesCwd     string
	resourcesTrusted bool
	resourcesAt      time.Time
	loadedSkills     map[string]bool
	mcpAct           *mcpActivityTracker
	mcpHintServer    string
	mcpHintUntil     time.Time
	sbOffsetMCP      int
	sbOffsetSkills   int
	sbOffsetPrompts  int
	sbOffsetMiddle   int
	lastSidebarFrame sidebarFrame
	resizingSidebar  bool
	resizeStartX     int
	resizeStartW     int
	resizeGuideCol   int
	inspector        *sidebarInspectorModal

	// Fullscreen alternate-screen differential renderer state.
	prevLines   []string
	prevWidth   int
	prevHeight  int
	prevSBWidth int
	cursorRow   int // 1-based terminal row for hardware cursor; 0 = hidden
	cursorCol   int // 1-based terminal col for hardware cursor; 0 = hidden
	inAltScr    bool
	suspended   bool
	closed      bool
	stopResize  func()

	spinFrame   int
	spinRunning bool
	spinCancel  chan struct{}
}

// Compile-time interface checks for PiG v0.9.0 D91 ScreenSession and StructuredTranscriptSession.
var (
	_ fe.ScreenSession               = (*session)(nil)
	_ fe.StructuredTranscriptSession = (*session)(nil)
	_ fe.HardwareCursorSession       = (*session)(nil)
)

func (s *session) HardwareCursor() (row, col int, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.suspended || s.cursorRow <= 0 || s.cursorCol <= 0 {
		return 0, 0, false
	}
	return s.cursorRow - 1, s.cursorCol - 1, true
}

func (s *session) refreshTermSizeLocked() {
	if s.isBufOut {
		return
	}
	if c, r, ok := queryTerminalSizeFn(); ok {
		if c > 0 {
			s.cols = c
		}
		if r > 0 {
			s.rows = r
		}
	}
}

func (s *session) Screen() (fe.Screen, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.suspended {
		return fe.Screen{}, false
	}
	s.refreshTermSizeLocked()
	cols, rows := s.cols, s.rows
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	return fe.Screen{Columns: cols, Rows: rows}, true
}

func (s *session) StructuredTranscript() fe.StructuredTranscriptOptions {
	return fe.StructuredTranscriptOptions{
		Toasts:         true,
		AssistantTurns: true,
		FormCards:      false,
	}
}

func (s *session) mouseEnabledLocked() bool {
	return s.env.Getenv == nil || s.env.Getenv("PIG_SLATE_NO_MOUSE") != "1"
}

func (s *session) enterAltScreenLocked() {
	if s.inAltScr || s.env.Out == nil {
		return
	}
	seq := "\x1b[?1049h\x1b[?7l\x1b[2J\x1b[H"
	if s.mouseEnabledLocked() {
		seq += "\x1b[?1000h\x1b[?1006h"
	}
	_, _ = io.WriteString(s.env.Out, seq)
	s.inAltScr = true
}

func (s *session) leaveAltScreenLocked() {
	if !s.inAltScr || s.env.Out == nil {
		return
	}
	seq := ""
	if s.mouseEnabledLocked() {
		seq += "\x1b[?1006l\x1b[?1000l"
	}
	seq += "\x1b[?7h\x1b[?25h\x1b[?1049l"
	_, _ = io.WriteString(s.env.Out, seq)
	s.inAltScr = false
}

func defaultSlatePrefs() slatePrefs {
	return slatePrefs{
		Focused:        true, // Match upstream pi-slate fresh-install default (surfaces.ts:33).
		Progress:       "waves",
		Density:        "comfortable",
		FooterMode:     "standard",
		MessageLimit:   100,
		OwnsSidebar:    true,
		OwnsTranscript: false,
		OwnsFooter:     false,
		ToolStyle:      "default",
	}
}

func (s *session) resolveConfigPath() (string, error) {
	dir, err := sdk.AgentDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "pi-slate.json"), nil
}

// reloadPrefs reloads pi-slate.json only when the file's path, existence, ModTime,
// or Size changes, avoiding per-frame ReadFile + json.Unmarshal during streaming.
func (s *session) reloadPrefs() {
	cfgPath, err := s.resolveConfigPath()
	if err != nil || cfgPath == "" {
		if s.prefCache.loaded && s.prefCache.path == "" && !s.prefCache.exists {
			return
		}
		s.prefs = defaultSlatePrefs()
		s.prefCache = prefsCache{loaded: true, path: "", exists: false}
		return
	}

	fi, err := os.Stat(cfgPath)
	if err != nil {
		if s.prefCache.loaded && s.prefCache.path == cfgPath && !s.prefCache.exists {
			return
		}
		s.prefs = defaultSlatePrefs()
		s.prefCache = prefsCache{loaded: true, path: cfgPath, exists: false}
		return
	}

	if s.prefCache.loaded &&
		s.prefCache.path == cfgPath &&
		s.prefCache.exists &&
		s.prefCache.modTime.Equal(fi.ModTime()) &&
		s.prefCache.size == fi.Size() {
		return
	}

	p := defaultSlatePrefs()
	if data, err := os.ReadFile(cfgPath); err == nil {
		s.prefReads++
		var raw map[string]any
		if json.Unmarshal(data, &raw) == nil {
			if b, ok := raw["focused"].(bool); ok {
				p.Focused = b
			}
			if v, ok := raw["progress"].(string); ok && v != "" {
				p.Progress = v
			}
			if v, ok := raw["density"].(string); ok && v != "" {
				p.Density = v
			}
			if v, ok := raw["composerMetadata"].(string); ok && v != "" {
				p.FooterMode = v
			}
			if b, ok := raw["showPid"].(bool); ok {
				p.ShowPID = b
			}
			if b, ok := raw["effortBorderColor"].(bool); ok {
				p.EffortBorderColor = b
			}
			if v, ok := raw["sidebarPercent"].(float64); ok && v >= 0 && v <= 80 {
				iv := int(math.Round(v))
				p.SidebarPercent = &iv
			}
			if raw["messageLength"] == "all" {
				p.MessageLimit = 0
			} else if v, ok := raw["messageLength"].(float64); ok && v >= 1 && v <= 2000 {
				p.MessageLimit = int(math.Round(v))
			}
			if v, ok := raw["toolStyle"].(string); ok && (v == "default" || v == "claudecode") {
				p.ToolStyle = v
			}
			if md, ok := raw["modelDisplay"].(map[string]any); ok {
				if arr, ok := md["stripPrefixes"].([]any); ok {
					for _, item := range arr {
						if str, ok := item.(string); ok && str != "" {
							p.ModelDisplay.StripPrefixes = append(p.ModelDisplay.StripPrefixes, str)
						}
					}
				}
				if aliases, ok := md["providerAliases"].(map[string]any); ok {
					p.ModelDisplay.ProviderAliases = make(map[string]string, len(aliases))
					for k, v := range aliases {
						if str, ok := v.(string); ok {
							p.ModelDisplay.ProviderAliases[k] = str
						}
					}
				}
				if b, ok := md["providerSuffix"].(bool); ok {
					p.ModelDisplay.ProviderSuffix = b
				}
			}
			if ss, ok := raw["sidebarSections"].(map[string]any); ok {
				if b, ok := ss["mcp"].(bool); ok {
					p.SidebarSections.MCP = b
				}
				if b, ok := ss["skills"].(bool); ok {
					p.SidebarSections.Skills = b
				}
				if b, ok := ss["prompts"].(bool); ok {
					p.SidebarSections.Prompts = b
				}
			}
			if sc, ok := raw["shortcuts"].(map[string]any); ok {
				p.Shortcuts = sc
			}
			if arr, ok := raw["surfaces"].([]any); ok {
				p.OwnsSidebar = false
				p.OwnsTranscript = false
				p.OwnsFooter = false
				for _, item := range arr {
					if str, ok := item.(string); ok {
						switch str {
						case "sidebar":
							p.OwnsSidebar = true
						case "transcript":
							p.OwnsTranscript = true
						case "footer":
							p.OwnsFooter = true
						}
					}
				}
			}
		}
	}
	s.prefs = p
	s.prefCache = prefsCache{
		loaded:  true,
		path:    cfgPath,
		exists:  true,
		modTime: fi.ModTime(),
		size:    fi.Size(),
	}
}

func (s *session) sidebarWidthLocked() int {
	if !s.prefs.OwnsSidebar || s.prefs.Focused || s.cols < 100 || s.rows < 30 {
		return 0
	}
	const minW = 28
	const defaultMaxW = 40
	maxW := max(0, s.cols-32)
	var target int
	if s.prefs.SidebarPercent == nil {
		target = min(defaultMaxW, (s.cols*20)/100)
	} else if *s.prefs.SidebarPercent == 0 {
		target = minW
	} else {
		target = (s.cols * (*s.prefs.SidebarPercent)) / 100
	}
	return max(minW, min(maxW, target))
}

func (s *session) InputReady() {}

func (s *session) Columns() (main, dock int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.sidebarWidthLocked()
	if sb > 0 {
		w := max(32, s.cols-sb-1)
		return w, w
	}
	return s.cols, s.cols
}

func (s *session) findEditorLocked() (fe.Editor, bool) {
	for _, n := range s.dockNodes {
		if ed, ok := n.node.(fe.Editor); ok {
			return ed, true
		}
	}
	return fe.Editor{}, false
}

func (s *session) hasModalLocked() bool {
	if s.inspector != nil {
		return true
	}
	if len(s.overlays) > 0 {
		return true
	}
	for _, n := range s.dockNodes {
		switch n.node.(type) {
		case fe.Selector, fe.Settings:
			return true
		}
	}
	return false
}

func (s *session) formattedModelLabelLocked() string {
	if s.footer == nil {
		return ""
	}
	model := s.footer.Model
	if s.footer.Routed.Model != "" {
		model = s.footer.Routed.Model
	}
	if model == "" {
		return ""
	}
	stripping := true
	for stripping {
		stripping = false
		for _, pref := range s.prefs.ModelDisplay.StripPrefixes {
			if pref != "" && strings.HasPrefix(model, pref) && len(model) > len(pref) {
				model = model[len(pref):]
				stripping = true
			}
		}
	}
	if s.prefs.ModelDisplay.ProviderSuffix && s.footer.Provider != "" {
		prov := s.footer.Provider
		if alias, ok := s.prefs.ModelDisplay.ProviderAliases[prov]; ok && alias != "" {
			prov = alias
		}
		return model + " (" + prov + ")"
	}
	return model
}

func (s *session) HandleInput(data string) bool {
	if data == "" || tui.IsKeyRelease(data) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.suspended {
		return false
	}

	if s.inspector != nil {
		if me, ok := parseMouseEvent(data); ok {
			if me.kind == "wheel" {
				if s.inspector.scroll(-me.wheel) {
					_ = s.paintLocked()
				}
				return true
			}
			if me.kind == "press" && me.button == "left" {
				_, sr, sc, ow, oh := s.renderInspectorOverlayLocked(s.cols, s.rows)
				if me.y < sr || me.y >= sr+oh || me.x < sc || me.x >= sc+ow {
					s.inspector = nil
					_ = s.paintLocked()
				}
				return true
			}
			return true
		}
		switch {
		case tui.MatchesKey(data, tui.Key.Escape), tui.MatchesKey(data, tui.Key.Ctrl("c")), data == "q":
			s.inspector = nil
			_ = s.paintLocked()
		case tui.MatchesKey(data, tui.Key.Up):
			if s.inspector.scroll(-1) {
				_ = s.paintLocked()
			}
		case tui.MatchesKey(data, tui.Key.Down):
			if s.inspector.scroll(1) {
				_ = s.paintLocked()
			}
		case tui.MatchesKey(data, tui.Key.PageUp):
			if s.inspector.scroll(-max(1, s.inspector.height)) {
				_ = s.paintLocked()
			}
		case tui.MatchesKey(data, tui.Key.PageDown):
			if s.inspector.scroll(max(1, s.inspector.height)) {
				_ = s.paintLocked()
			}
		case tui.MatchesKey(data, tui.Key.Home):
			if s.inspector.scroll(-s.inspector.count) {
				_ = s.paintLocked()
			}
		case tui.MatchesKey(data, tui.Key.End):
			if s.inspector.scroll(s.inspector.count) {
				_ = s.paintLocked()
			}
		}
		return true
	}

	if s.hasModalLocked() {
		return false
	}

	if me, ok := parseMouseEvent(data); ok {
		if s.handleMouseEventLocked(me) {
			return true
		}
	}

	if s.handleComposerInputLocked(data) {
		return true
	}

	if tui.MatchesKey(data, tui.Key.Ctrl("e")) {
		ed, hasEd := s.findEditorLocked()
		if !hasEd || ed.Text == "" {
			s.toolGroupsExpanded = !s.toolGroupsExpanded
			clear(s.toolGroupExpandState)
			_ = s.paintLocked()
			return true
		}
	}

	if delta, jumpBottom, ok := s.parseScrollInputLocked(data); ok {
		if jumpBottom {
			s.scrollOffset = 0
		} else {
			s.scrollOffset += delta
			if s.scrollOffset < 0 {
				s.scrollOffset = 0
			}
			if s.scrollOffset > s.maxScroll {
				s.scrollOffset = s.maxScroll
			}
		}
		_ = s.paintLocked()
		return true
	}
	return false
}

func (s *session) handleMouseEventLocked(me mouseEvent) bool {
	sbW := s.sidebarWidthLocked()
	divider := s.cols - sbW

	if s.resizingSidebar {
		switch me.kind {
		case "drag":
			col := s.resizeGuideColLocked(me.x)
			if col != s.resizeGuideCol {
				s.resizeGuideCol = col
				_ = s.paintLocked()
			}
			return true
		case "release":
			nextW := s.resizeWidthFromPointerLocked(me.x)
			s.resizingSidebar = false
			s.resizeGuideCol = -1
			if nextW > 0 && nextW != s.resizeStartW {
				pct := sidebarPercentFromColumns(s.cols, nextW)
				s.prefs.SidebarPercent = pct
				if pct == nil {
					s.persistSidebarPrefPatchLocked(map[string]any{"sidebarPercent": nil})
				} else {
					s.persistSidebarPrefPatchLocked(map[string]any{"sidebarPercent": *pct})
				}
			}
			_ = s.paintLocked()
			return true
		default:
			return true
		}
	}

	if sbW > 0 && me.kind == "press" && me.button == "left" && me.x >= divider-1 && me.x <= divider+1 {
		s.resizingSidebar = true
		s.resizeStartX = me.x
		s.resizeStartW = sbW
		s.resizeGuideCol = s.resizeGuideColLocked(me.x)
		_ = s.paintLocked()
		return true
	}

	if sbW > 0 && me.x >= divider {
		localX := me.x - divider
		if me.kind == "wheel" {
			delta := -me.wheel
			if delta > 0 {
				delta = 1
			} else if delta < 0 {
				delta = -1
			}
			for _, lr := range s.lastSidebarFrame.listRows {
				if lr.y == me.y {
					switch lr.list {
					case "mcp":
						next := sidebarListOffset(s.sbOffsetMCP+delta, len(s.resources.MCP), 5)
						if next != s.sbOffsetMCP {
							s.sbOffsetMCP = next
							_ = s.paintLocked()
							return true
						}
					case "skills":
						next := sidebarListOffset(s.sbOffsetSkills+delta, len(s.resources.Skills), 3)
						if next != s.sbOffsetSkills {
							s.sbOffsetSkills = next
							_ = s.paintLocked()
							return true
						}
					case "prompts":
						next := sidebarListOffset(s.sbOffsetPrompts+delta, len(s.resources.Prompts), 3)
						if next != s.sbOffsetPrompts {
							s.sbOffsetPrompts = next
							_ = s.paintLocked()
							return true
						}
					}
				}
			}
			if me.y >= s.lastSidebarFrame.midStart && me.y < s.lastSidebarFrame.midStart+s.lastSidebarFrame.midHeight {
				next := sidebarListOffset(s.sbOffsetMiddle+delta, s.lastSidebarFrame.midRows, s.lastSidebarFrame.midHeight)
				if next != s.sbOffsetMiddle {
					s.sbOffsetMiddle = next
					_ = s.paintLocked()
				}
				return true
			}
			return true
		}
		if me.kind == "press" && me.button == "left" {
			for _, h := range s.lastSidebarFrame.hits {
				if h.y == me.y && localX >= h.x0 && localX < h.x1 {
					h.action()
					_ = s.paintLocked()
					return true
				}
			}
			return true
		}
		return false
	}

	if me.kind == "wheel" && s.editorDockHeight > 0 && me.y >= s.editorDockStartRow && me.y < s.editorDockStartRow+s.editorDockHeight {
		step := -1
		if me.wheel < 0 {
			step = 1
		}
		next := s.editorScrollOffset + step
		if next < 0 {
			next = 0
		}
		if next != s.editorScrollOffset {
			s.editorScrollOffset = next
			_ = s.paintLocked()
			return true
		}
	}

	if me.kind == "press" && me.button == "left" {
		tRow := s.lastVisibleStart + me.y
		for _, hit := range s.toolGroupHits {
			if hit.rowIdx == tRow {
				cur := s.isToolGroupExpandedLocked(hit.groupID)
				s.toolGroupExpandState[hit.groupID] = !cur
				_ = s.paintLocked()
				return true
			}
		}
	}
	if me.kind == "press" && me.button == "left" && s.editorDockHeight > 0 && me.y >= s.editorDockStartRow && me.y < s.editorDockStartRow+s.editorDockHeight {
		if s.handleComposerClickLocked(me.x, me.y) {
			return true
		}
	}

	return false
}

func (s *session) isToolGroupExpandedLocked(groupID string) bool {
	if v, ok := s.toolGroupExpandState[groupID]; ok {
		return v
	}
	return s.toolGroupsExpanded
}

// Positive delta scrolls UP (into history); negative delta scrolls DOWN (toward latest).
func (s *session) parseScrollInputLocked(data string) (delta int, jumpBottom bool, ok bool) {
	halfPage := s.rows / 2
	if halfPage < 1 {
		halfPage = 1
	}
	editorEmpty := true
	if ed, hasEd := s.findEditorLocked(); hasEd && ed.Text != "" {
		editorEmpty = false
	}

	switch {
	case tui.MatchesKey(data, tui.Key.PageUp), tui.MatchesKey(data, tui.Key.Shift(tui.Key.Up)):
		return halfPage, false, true
	case tui.MatchesKey(data, tui.Key.PageDown), tui.MatchesKey(data, tui.Key.Shift(tui.Key.Down)):
		return -halfPage, false, true
	case tui.MatchesKey(data, tui.Key.End):
		if editorEmpty && s.scrollOffset > 0 {
			return 0, true, true
		}
		return 0, false, false
	}

	// SGR mouse wheel: \x1b[<64;x;yM (wheel up) / \x1b[<65;x;yM (wheel down).
	if strings.HasPrefix(data, "\x1b[<") && (strings.HasSuffix(data, "M") || strings.HasSuffix(data, "m")) {
		body := data[3 : len(data)-1]
		if semi := strings.IndexByte(body, ';'); semi > 0 {
			switch body[:semi] {
			case "64":
				return 3, false, true
			case "65":
				return -3, false, true
			}
		}
	}

	// Legacy X10 mouse wheel: \x1b[M<cb><cx><cy> where cb=96 (wheel up) or 97 (wheel down).
	if len(data) == 6 && strings.HasPrefix(data, "\x1b[M") {
		switch data[3] {
		case 96:
			return 3, false, true
		case 97:
			return -3, false, true
		}
	}
	return 0, false, false
}

func (s *session) Suspend() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopSpinnerLocked()
	s.suspended = true
	s.leaveAltScreenLocked()
	s.prevLines = nil
}

func (s *session) Resume() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.suspended = false
	s.refreshTermSizeLocked()
	s.prevLines = nil
	s.enterAltScreenLocked()
	if s.working != nil {
		s.startSpinnerLocked()
	}
	_ = s.paintLocked()
}

func (s *session) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	s.stopSpinnerLocked()
	if s.stopResize != nil {
		s.stopResize()
		s.stopResize = nil
	}
	s.leaveAltScreenLocked()
	s.prevLines = nil
	return nil
}

func (s *session) Apply(frame fe.Frame) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.refreshTermSizeLocked()
	if frame.Theme != nil {
		s.pal = paletteFromTheme(frame.Theme)
	}
	s.reloadPrefs()

	wasWorking := s.working != nil
	for _, op := range frame.Ops {
		switch op.Region {
		case fe.RegionMain:
			s.mainNodes = applyOp(s.mainNodes, op)
			if op.Kind == fe.Insert {
				if md, ok := op.Node.(fe.MarkdownText); ok && md.Role == fe.RoleUser {
					s.scrollOffset = 0
				}
			}
			if op.Kind != fe.Remove {
				if th, ok := op.Node.(fe.Thinking); ok {
					s.trackThinkingLocked(op.ID, th)
				} else if turn, ok := op.Node.(fe.AssistantTurn); ok {
					for _, part := range turn.Parts {
						if part.Thinking != nil {
							id := part.ID
							if id == "" {
								id = op.ID
							}
							s.trackThinkingLocked(id, *part.Thinking)
						}
					}
				}
			}
		case fe.RegionDock:
			s.dockNodes = applyOp(s.dockNodes, op)
		case fe.RegionOverlay:
			s.overlays = applyOp(s.overlays, op)
		}
	}

	var nextWorking *fe.Working
	var curEditor *fe.Editor
	for _, n := range s.dockNodes {
		switch v := n.node.(type) {
		case fe.Editor:
			vc := v
			curEditor = &vc
			s.lastEditor = &vc
		case fe.Footer:
			vc := v
			s.footer = &vc
		case fe.Working:
			vc := v
			nextWorking = &vc
		}
	}
	if curEditor != nil {
		if curEditor.Text == "" {
			s.editorSelected = false
			s.editorScrollOffset = 0
		}
		if s.env.Edit != nil && strings.Contains(curEditor.Text, "[image") {
			if snapped, changed := snapCursorOutOfImageToken(curEditor.Text, curEditor.Cursor); changed {
				s.env.Edit(fe.Edit{From: snapped, To: snapped, Cursor: snapped, Len: utf16Len(curEditor.Text)})
			}
		}
		s.updateImagePeekLocked(*curEditor)
	}
	hasCapturingOverlay := false
	for _, ov := range s.overlays {
		if o, ok := ov.node.(fe.Overlay); ok && !o.NonCapturing && !o.Fullscreen {
			hasCapturingOverlay = true
			break
		}
	}
	if nextWorking != nil {
		s.working = nextWorking
	} else if !hasCapturingOverlay {
		s.working = nil
	}

	turns := 0
	now := time.Now()
	for _, n := range s.mainNodes {
		switch v := n.node.(type) {
		case fe.MarkdownText:
			if v.Role == fe.RoleUser {
				turns++
			}
		case fe.ToolCard:
			if v.Name == "read" && v.Status == fe.ToolDone && v.Arguments != nil {
				if p, ok := v.Arguments["path"].(string); ok && filepath.Base(p) == "SKILL.md" {
					if abs, err := filepath.Abs(p); err == nil {
						s.loadedSkills[abs] = true
					}
					s.loadedSkills[filepath.Base(filepath.Dir(p))] = true
				}
			}
		}
	}
	s.turns = turns
	if s.mcpAct != nil {
		s.mcpAct.syncFromToolCards(s.mainNodes, now)
	}
	if s.footer != nil {
		if s.footer.LastTurnTokensPerSec > 0 && s.footer.LastTurnTokensPerSec != s.lastPerfTPS {
			s.lastPerfTPS = s.footer.LastTurnTokensPerSec
			s.perf.recordRate(s.footer.LastTurnTokensPerSec)
		}
		cwd := s.footer.Cwd
		if strings.HasPrefix(cwd, "~/") {
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				cwd = filepath.Join(home, cwd[2:])
			}
		}
		projectTrusted := footerHasProjectTrust(s.footer)
		if !s.resourcesLoaded || s.resourcesCwd != cwd || s.resourcesTrusted != projectTrusted || now.Sub(s.resourcesAt) > 5*time.Second {
			agentDir, _ := sdk.AgentDir()
			s.resources = loadSidebarResources(agentDir, cwd, projectTrusted, s.loadedSkills)
			s.resourcesLoaded = true
			s.resourcesCwd = cwd
			s.resourcesTrusted = projectTrusted
			s.resourcesAt = now
		}
	}

	if s.working != nil && !wasWorking {
		if s.workingStart.IsZero() {
			if !s.working.StartedAt.IsZero() {
				s.workingStart = s.working.StartedAt
			} else {
				s.workingStart = now
			}
		}
		s.startSpinnerLocked()
	} else if s.working == nil && wasWorking {
		if !s.workingStart.IsZero() {
			s.lastTurnDur = time.Since(s.workingStart)
			s.lastTurnAt = now
			s.workingStart = time.Time{}
			if len(s.mainNodes) > 0 {
				anchorID := s.mainNodes[len(s.mainNodes)-1].id
				if anchorID != "" {
					s.turnReceipts[anchorID] = turnReceipt{dur: s.lastTurnDur, at: s.lastTurnAt}
				}
			}
		}
		s.stopSpinnerLocked()
	}

	if s.suspended {
		return nil
	}
	return s.paintLocked()
}

func (s *session) trackThinkingLocked(id string, th fe.Thinking) {
	if th.Streaming {
		if _, exists := s.thinkStart[id]; !exists {
			s.thinkStart[id] = time.Now()
		}
	} else if st, exists := s.thinkStart[id]; exists {
		s.thinkTimes[id] = time.Since(st)
		delete(s.thinkStart, id)
	}
}

func applyOp(nodes []treeNode, op fe.Op) []treeNode {
	switch op.Kind {
	case fe.Insert:
		idx := max(0, min(op.Index, len(nodes)))
		nodes = append(nodes, treeNode{})
		copy(nodes[idx+1:], nodes[idx:])
		nodes[idx] = treeNode{id: op.ID, node: op.Node}
		return nodes
	case fe.Update:
		for i := range nodes {
			if nodes[i].id == op.ID {
				nodes[i].node = op.Node
				return nodes
			}
		}
		return append(nodes, treeNode{id: op.ID, node: op.Node})
	case fe.Remove:
		for i := range nodes {
			if nodes[i].id == op.ID {
				return append(nodes[:i], nodes[i+1:]...)
			}
		}
	}
	return nodes
}

func (s *session) startSpinnerLocked() {
	if s.spinRunning {
		return
	}
	s.spinRunning = true
	cancel := make(chan struct{})
	s.spinCancel = cancel
	go func() {
		ticker := time.NewTicker(120 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-cancel:
				return
			case <-ticker.C:
				s.mu.Lock()
				if s.closed || s.suspended || !s.spinRunning {
					s.mu.Unlock()
					return
				}
				s.spinFrame++
				_ = s.paintLocked()
				s.mu.Unlock()
			}
		}
	}()
}

func (s *session) stopSpinnerLocked() {
	if !s.spinRunning {
		return
	}
	s.spinRunning = false
	if s.spinCancel != nil {
		close(s.spinCancel)
		s.spinCancel = nil
	}
}

func (s *session) isPiGStartupNoiseToast(toast fe.Toast) bool {
	text := strings.TrimSpace(toast.Text)
	if text == "" && len(toast.Lines) > 0 {
		text = strings.TrimSpace(tui.StripTerminalSequences(strings.Join(toast.Lines, "\n")))
	}
	if strings.HasPrefix(text, "Piglet ") && strings.Contains(text, " hid ") {
		return true
	}
	return false
}

func (s *session) isPiGStartupBannerLines(lines []string) bool {
	joined := tui.StripTerminalSequences(strings.Join(lines, "\n"))
	if strings.Contains(joined, "Piglet ") && strings.Contains(joined, " hid ") {
		return true
	}
	for _, raw := range lines {
		t := strings.TrimSpace(tui.StripTerminalSequences(raw))
		if t == "" {
			continue
		}
		switch t {
		case "[Context]", "[Skills]", "[Prompts]", "[Themes]":
			return true
		}
		break
	}
	return false
}

func (s *session) buildFrameLinesLocked() []string {
	cols := s.cols
	if cols <= 0 {
		cols = 80
	}
	viewH := s.rows
	if viewH <= 0 {
		viewH = 30
	}

	// Fullscreen overlays take over the whole viewport directly.
	for _, ov := range s.overlays {
		if o, ok := ov.node.(fe.Overlay); ok && o.Fullscreen && len(o.Lines) > 0 {
			return o.Lines
		}
	}

	sbW := s.sidebarWidthLocked()
	mainW := cols
	if sbW > 0 {
		mainW = max(32, cols-sbW-1)
	}

	leftLines := s.renderMainAndDockLocked(mainW, viewH)
	var finalLines []string
	if sbW > 0 {
		sbLines := s.renderSidebarLocked(sbW, viewH)
		finalLines = make([]string, viewH)
		for i := range viewH {
			l := ""
			if i < len(leftLines) {
				l = leftLines[i]
			}
			r := ""
			if i < len(sbLines) {
				r = sbLines[i]
			}
			lFit := tui.TruncateToWidth(l, mainW, "", true)
			rFit := tui.TruncateToWidth(r, sbW, "", true)
			finalLines[i] = lFit + " " + rFit
		}
	} else {
		finalLines = leftLines
	}

	if len(finalLines) > viewH {
		finalLines = finalLines[len(finalLines)-viewH:]
	}
	for len(finalLines) < viewH {
		finalLines = append(finalLines, "")
	}

	// Composite overlays directly onto the visible viewport rows so interactive
	// modals (/theme, /prompts, /slate diagnostics, /slate sidebar) are always visible.
	for _, ov := range s.overlays {
		o, ok := ov.node.(fe.Overlay)
		if !ok || len(o.Lines) == 0 {
			continue
		}
		ovH := min(len(o.Lines), viewH)
		// Compute visible overlay width from actual rendered lines so a narrower
		// o.Width hint never clips the right border (┐/│/┘) or corrupts the sidebar.
		ovW := 0
		for _, ln := range o.Lines[:ovH] {
			if w := tui.VisibleWidth(ln); w > ovW {
				ovW = w
			}
		}
		if ovW <= 0 {
			ovW = o.Width
		}
		ovW = min(ovW, cols)
		startRow := max(0, (viewH-ovH)/2)
		startCol := max(0, (cols-ovW)/2)
		switch o.Anchor {
		case "top-right":
			startRow = 0
			startCol = max(0, cols-ovW)
		case "top-left":
			startRow = 0
			startCol = 0
		case "top-center":
			startRow = 0
		case "bottom-center":
			startRow = max(0, viewH-ovH)
		case "bottom-right":
			startRow = max(0, viewH-ovH)
			startCol = max(0, cols-ovW)
		}
		if o.Backdrop == fe.OverlayBackdropOpaque {
			for r := range finalLines {
				finalLines[r] = ""
			}
		} else if o.Backdrop == fe.OverlayBackdropDim {
			for r := range finalLines {
				if finalLines[r] != "" {
					finalLines[r] = "\x1b[2m" + tui.StripTerminalSequences(finalLines[r]) + ansiReset
				}
			}
		}
		for i := range ovH {
			r := startRow + i
			if r < 0 || r >= len(finalLines) {
				continue
			}
			bgLine := finalLines[r]
			leftPart := ""
			if startCol > 0 {
				leftPart = tui.TruncateToWidth(bgLine, startCol, "", true)
			}
			ovRow := tui.TruncateToWidth(o.Lines[i], ovW, "", true)
			rightStart := startCol + ovW
			rightPart := ""
			if rightStart < cols {
				rightPart = tui.SliceByColumn(bgLine, rightStart, cols-rightStart, false)
			}
			finalLines[r] = leftPart + ansiReset + ovRow + ansiReset + rightPart
		}
	}

	// Live 1-column ResizeGuide overlay while dragging the sidebar divider (upstream sidebar.ts ResizeGuide).
	if s.resizingSidebar && s.resizeGuideCol >= 0 && s.resizeGuideCol < cols {
		guide := fgHex(s.pal.accent) + "│" + ansiReset
		for r := range finalLines {
			bgLine := finalLines[r]
			leftPart := ""
			if s.resizeGuideCol > 0 {
				leftPart = tui.TruncateToWidth(bgLine, s.resizeGuideCol, "", true)
			}
			rightPart := ""
			if s.resizeGuideCol+1 < cols {
				rightPart = tui.SliceByColumn(bgLine, s.resizeGuideCol+1, cols-s.resizeGuideCol-1, false)
			}
			finalLines[r] = leftPart + ansiReset + guide + ansiReset + rightPart
		}
	}

	// Sidebar detail inspector modal (upstream sidebar-inspector.ts).
	if s.inspector != nil {
		ovLines, startRow, startCol, ovW, ovH := s.renderInspectorOverlayLocked(cols, viewH)
		for r := range finalLines {
			if finalLines[r] != "" {
				finalLines[r] = "\x1b[2m" + tui.StripTerminalSequences(finalLines[r]) + ansiReset
			}
		}
		for i := range ovH {
			r := startRow + i
			if r < 0 || r >= len(finalLines) {
				continue
			}
			bgLine := finalLines[r]
			leftPart := ""
			if startCol > 0 {
				leftPart = tui.TruncateToWidth(bgLine, startCol, "", true)
			}
			ovRow := tui.TruncateToWidth(ovLines[i], ovW, "", true)
			rightStart := startCol + ovW
			rightPart := ""
			if rightStart < cols {
				rightPart = tui.SliceByColumn(bgLine, rightStart, cols-rightStart, false)
			}
			finalLines[r] = leftPart + ansiReset + ovRow + ansiReset + rightPart
		}
	}

	return finalLines
}

func (s *session) paintLocked() error {
	if s.env.Out == nil {
		return nil
	}
	cols := s.cols
	if cols <= 0 {
		cols = 80
	}
	rows := s.rows
	if rows <= 0 {
		rows = 24
	}

	s.enterAltScreenLocked()

	sbW := s.sidebarWidthLocked()
	next := s.buildFrameLinesLocked()
	if len(next) > rows {
		next = next[len(next)-rows:]
	}
	for len(next) < rows {
		next = append(next, "")
	}
	painted := make([]string, rows)
	for i, line := range next {
		if s.noColor {
			painted[i] = paintRowOnBg(tui.StripTerminalSequences(line), "", cols)
		} else {
			painted[i] = paintRowOnBg(line, s.pal.bg, cols)
		}
	}

	fullRedraw := len(s.prevLines) != rows || s.prevWidth != cols || s.prevHeight != rows || s.prevSBWidth != sbW
	if !fullRedraw && slicesEqual(painted, s.prevLines) {
		return nil
	}

	var b strings.Builder
	b.WriteString("\x1b[?2026h\x1b[?25l")
	if fullRedraw {
		b.WriteString("\x1b[2J\x1b[H")
		for i, line := range painted {
			if i > 0 {
				b.WriteString("\r\n")
			}
			b.WriteString(line)
		}
	} else {
		for i, line := range painted {
			if s.prevLines[i] == line {
				continue
			}
			fmt.Fprintf(&b, "\x1b[%d;1H", i+1)
			b.WriteString(line)
		}
	}
	if s.cursorRow > 0 && s.cursorCol > 0 && s.cursorRow <= rows && s.cursorCol <= cols {
		fmt.Fprintf(&b, "\x1b[%d;%dH\x1b[?25h", s.cursorRow, s.cursorCol)
	} else {
		b.WriteString("\x1b[?25l")
	}
	b.WriteString("\x1b[?2026l")

	if _, err := io.WriteString(s.env.Out, b.String()); err != nil {
		return err
	}
	s.prevLines = append(s.prevLines[:0], painted...)
	s.prevWidth = cols
	s.prevHeight = rows
	s.prevSBWidth = sbW
	return nil
}

func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (s *session) renderMainAndDockLocked(width, viewH int) []string {
	var transcript []string
	s.toolGroupHits = s.toolGroupHits[:0]
	nodes := s.mainNodes
	if s.prefs.OwnsTranscript && s.prefs.MessageLimit > 0 && len(nodes) > s.prefs.MessageLimit {
		hidden := len(nodes) - s.prefs.MessageLimit
		transcript = append(transcript, fgHex(s.pal.dim)+fmt.Sprintf("… %d earlier messages hidden (/slate message-length all to show)", hidden)+ansiReset)
		nodes = nodes[len(nodes)-s.prefs.MessageLimit:]
	}

	// Render transcript with consecutive tool-card grouping, per-block Thought duration,
	// structured D91 AssistantTurn/Toast/FormCard, and styled Markdown.
	appendBlank := func(count int) {
		trailing := 0
		for j := len(transcript) - 1; j >= 0 && transcript[j] == ""; j-- {
			trailing++
		}
		for trailing < count {
			transcript = append(transcript, "")
			trailing++
		}
	}
	lastKind := "" // "user" | "assistant" | "tool-default" | "tool-self" | ""
	for i := 0; i < len(nodes); i++ {
		n := nodes[i]
		switch v := n.node.(type) {
		case fe.Lines:
			if s.isPiGStartupBannerLines(v.Lines) {
				continue
			}
			transcript = append(transcript, v.Lines...)
		case fe.Toast:
			if s.isPiGStartupNoiseToast(v) {
				continue
			}
			transcript = append(transcript, s.renderToastLocked(v, width)...)
		case fe.FormCard:
			transcript = append(transcript, s.renderFormCardLocked(v, width)...)
		case fe.AssistantTurn:
			turnLines := s.renderAssistantTurnLocked(n.id, v, max(4, width-1))
			if len(turnLines) > 0 {
				if len(transcript) > 0 {
					if lastKind == "tool-self" {
						appendBlank(1)
					} else {
						appendBlank(2)
					}
				}
				for _, ln := range turnLines {
					if ln == "" {
						transcript = append(transcript, "")
					} else {
						transcript = append(transcript, " "+ln)
					}
				}
				lastKind = "assistant"
			}
		case fe.MarkdownText:
			if v.Role == fe.RoleUser {
				if len(transcript) > 0 {
					appendBlank(2)
				}
				for _, wl := range wrapPlain(sanitizeMultilineText(v.Text), max(4, width-1)) {
					transcript = append(transcript, " "+s.renderInlineMarkdownLocked(wl))
				}
				lastKind = "user"
			} else if strings.TrimSpace(v.Text) != "" {
				if len(transcript) > 0 {
					if lastKind == "tool-self" {
						appendBlank(1)
					} else {
						appendBlank(2)
					}
				}
				for _, ln := range s.renderMarkdownBodyLocked(v.Text, max(4, width-1)) {
					if ln == "" {
						transcript = append(transcript, "")
					} else {
						transcript = append(transcript, " "+ln)
					}
				}
				lastKind = "assistant"
			}
		case fe.Thinking:
			transcript = append(transcript, s.renderThinkingLocked(n.id, v, width)...)
		case fe.ToolCard:
			// Upstream ToolExecutionComponent: Spacer(1) + Box(1,1) for default-shell
			// tools (bash, edit, write) vs Spacer(1) + Container (no Box paddingY)
			// for self-rendered tools (read, or all tools in claudecode style).
			isSelf := v.Name == "read" || s.prefs.ToolStyle == "claudecode"
			if len(transcript) > 0 {
				blanks := 2
				if !isSelf && (lastKind == "user" || lastKind == "tool-default") {
					blanks = 3
				}
				appendBlank(blanks)
			}
			if !v.Expanded && v.Diff == nil {
				group := []fe.ToolCard{v}
				groupID := n.id
				endIdx := i
				allReads := v.Name == "read"
				for probe := i + 1; probe < len(nodes); probe++ {
					switch pn := nodes[probe].node.(type) {
					case fe.ToolCard:
						if pn.Expanded || pn.Diff != nil {
							probe = len(nodes)
							continue
						}
						group = append(group, pn)
						if pn.Name != "read" {
							allReads = false
						}
						endIdx = probe
					case fe.AssistantTurn:
						if isEmptyToolOnlyAssistantTurn(pn) {
							continue
						}
						probe = len(nodes)
					case fe.MarkdownText:
						if pn.Role == fe.RoleAssistant && strings.TrimSpace(pn.Text) == "" {
							continue
						}
						probe = len(nodes)
					default:
						probe = len(nodes)
					}
				}
				if len(group) > 1 {
					expanded := s.isToolGroupExpandedLocked(groupID)
					s.toolGroupHits = append(s.toolGroupHits, toolGroupHit{rowIdx: len(transcript), groupID: groupID})
					if allReads && s.prefs.ToolStyle != "claudecode" {
						// Upstream read.ts ReadGrouper: collapse consecutive reads to `read N files`.
						transcript = append(transcript, fgHex(s.pal.text)+ansiBold+"read"+ansiReset+fgHex(s.pal.accent)+fmt.Sprintf(" %d files", len(group))+ansiReset)
						if expanded {
							for _, tc := range group {
								transcript = append(transcript, fgHex(s.pal.muted)+"  "+formatReadItemArg(tc)+ansiReset)
							}
						}
					} else if expanded {
						transcript = append(transcript, fgHex(s.pal.muted)+fmt.Sprintf("▾ %d tool calls (ctrl+e collapse)", len(group))+ansiReset)
						for _, tc := range group {
							transcript = append(transcript, s.renderSingleToolCardLocked(tc, width, true)...)
						}
					} else if s.prefs.ToolStyle == "claudecode" {
						// Upstream tool-groups.ts summary header + tree guides.
						failed := 0
						running := false
						for _, tc := range group {
							if tc.Status == fe.ToolError {
								failed++
							}
							if tc.Status == fe.ToolPending || tc.Status == fe.ToolRunning {
								running = true
							}
						}
						mark := "✓"
						markCol := s.pal.success
						stateLbl := "Done"
						if failed > 0 {
							mark, markCol = "✗", s.pal.errorCol
						} else if running {
							mark, markCol, stateLbl = "◌", s.pal.accent, "Running"
						}
						counts := fmt.Sprintf("%d tool calls", len(group))
						if failed > 0 {
							counts += fmt.Sprintf(" · %d failed", failed)
						}
						transcript = append(transcript, fgHex(markCol)+mark+ansiReset+" "+ansiBold+stateLbl+ansiReset+" "+fgHex(s.pal.muted)+"("+counts+")"+ansiReset+" "+fgHex(s.pal.dim)+"(ctrl+e expand)"+ansiReset)
						for k, tc := range group {
							firstGuide := "├─ "
							restGuide := "│  "
							if k == len(group)-1 {
								firstGuide = "└─ "
								restGuide = "   "
							}
							cardLines := s.renderClaudeToolCardLocked(tc, max(8, width-3), false)
							for ci, cl := range cardLines {
								g := restGuide
								if ci == 0 {
									g = firstGuide
								}
								transcript = append(transcript, fgHex(s.pal.dim)+g+ansiReset+cl)
							}
						}
					} else {
						transcript = append(transcript, fgHex(s.pal.muted)+fmt.Sprintf("▸ %d tool calls (ctrl+e expand)", len(group))+ansiReset)
						for k, tc := range group {
							branch := "├"
							if k == len(group)-1 {
								branch = "└"
							}
							glyph, col := toolStatusGlyph(tc.Status, s.pal)
							transcript = append(transcript, fgHex(s.pal.dim)+" "+branch+" "+fgHex(col)+glyph+" "+fgHex(s.pal.text)+tui.TruncateToWidth(sanitizeTerminalLine(tc.Header), max(10, width-6), "…", false)+ansiReset)
						}
					}
					lastKind = "tool-self"
					i = endIdx
					// Emit persistent receipt if anchored to the last node of this group.
					if rc, ok := s.turnReceipts[nodes[endIdx].id]; ok {
						appendBlank(1)
						transcript = append(transcript, "\x1b[2m"+fmt.Sprintf("Worked for %s • %s", sidebarDuration(rc.dur.Milliseconds()), rc.at.Format("15:04"))+ansiReset)
					}
					continue
				}
			}
			transcript = append(transcript, s.renderSingleToolCardLocked(v, width, false)...)
			if isSelf {
				lastKind = "tool-self"
			} else {
				lastKind = "tool-default"
			}
		}
		// Emit persistent turn-completion receipt anchored to this node (upstream turn-completion.ts).
		if rc, ok := s.turnReceipts[n.id]; ok {
			if len(transcript) > 0 {
				appendBlank(1)
			}
			transcript = append(transcript, "\x1b[2m"+fmt.Sprintf("Worked for %s • %s", sidebarDuration(rc.dur.Milliseconds()), rc.at.Format("15:04"))+ansiReset)
		}
	}

	// Fallback receipt when last turn completed on an empty/unanchored transcript.
	if s.working == nil && !s.lastTurnAt.IsZero() && s.lastTurnDur > 0 && len(s.turnReceipts) == 0 {
		if len(transcript) > 0 {
			appendBlank(1)
		}
		transcript = append(transcript, "\x1b[2m"+fmt.Sprintf("Worked for %s • %s", sidebarDuration(s.lastTurnDur.Milliseconds()), s.lastTurnAt.Format("15:04"))+ansiReset)
	}
	// Render dock in exact order: above-editor lines, editor/selector/settings,
	// and dock.below (slash-command / @-file autocomplete popup + widgets).
	// When a capturing overlay replaces the editor with raw host dock lines (stock
	// 4-line footer), render Slate's cached bordered composer instead.
	hasEditor := false
	hasDockBelow := false
	var activeAC *fe.Autocomplete
	for _, n := range s.dockNodes {
		switch v := n.node.(type) {
		case fe.Editor:
			hasEditor = true
			if v.Autocomplete != nil {
				activeAC = v.Autocomplete
				hasDockBelow = true
			}
		case fe.Lines:
			if n.id == "dock.below" && len(v.Lines) > 0 {
				hasDockBelow = true
			}
		}
	}
	capturingOverlay := false
	for _, ov := range s.overlays {
		if o, ok := ov.node.(fe.Overlay); ok && !o.NonCapturing && !o.Fullscreen {
			capturingOverlay = true
			break
		}
	}
	suppressStockDock := !hasEditor && capturingOverlay && s.lastEditor != nil
	var dockLines []string
	editorDockOffset := -1
	editorCursorRelRow := -1
	editorCursorRelCol := -1
	for _, n := range s.dockNodes {
		switch v := n.node.(type) {
		case fe.Lines:
			if suppressStockDock {
				continue
			}
			if n.id == "dock.below" && activeAC != nil {
				continue // rendered structurally from Editor.Autocomplete below
			}
			if len(v.Lines) > 0 {
				if n.id == "dock.below" {
					for _, ln := range v.Lines {
						dockLines = append(dockLines, "    "+ln)
					}
				} else {
					dockLines = append(dockLines, v.Lines...)
				}
			}
		case fe.Editor:
			editorDockOffset = len(dockLines)
			edLines, cRow, cCol := s.renderEditorWithCursorLocked(v, width, hasDockBelow)
			editorCursorRelRow = cRow
			editorCursorRelCol = cCol
			dockLines = append(dockLines, edLines...)
			if v.Autocomplete != nil {
				dockLines = append(dockLines, s.renderAutocompleteLocked(v.Autocomplete, width)...)
			}
		case fe.Selector:
			dockLines = append(dockLines, s.renderSelectorLocked(v, width)...)
		case fe.Settings:
			dockLines = append(dockLines, s.renderSettingsLocked(v, width)...)
		}
	}
	if suppressStockDock {
		dockLines = append(dockLines, s.renderEditorLocked(*s.lastEditor, width)...)
	}
	// Render the 2-line host footer below the composer/popup when the sidebar is hidden
	// and 'footer' surface is not owned (matching upstream SlateFooter suppression).
	if s.sidebarWidthLocked() == 0 && s.footer != nil && !s.prefs.OwnsFooter {
		dockLines = append(dockLines, s.renderHostFooterLocked(*s.footer, width)...)
	}
	// Anchor scrollOffset when new transcript lines arrive while scrolled up.
	if s.scrollOffset > 0 && len(transcript) > s.lastTranscriptLen {
		s.scrollOffset += len(transcript) - s.lastTranscriptLen
	}
	s.lastTranscriptLen = len(transcript)

	transcriptBudget := viewH - len(dockLines)
	if transcriptBudget < 0 {
		transcriptBudget = 0
	}
	showJump := s.scrollOffset > 0 && transcriptBudget >= 2
	effectiveBudget := transcriptBudget
	if showJump {
		effectiveBudget = transcriptBudget - 1
	}
	s.maxScroll = len(transcript) - effectiveBudget
	if s.maxScroll < 0 {
		s.maxScroll = 0
	}
	if s.scrollOffset > s.maxScroll {
		s.scrollOffset = s.maxScroll
	}
	if s.scrollOffset < 0 {
		s.scrollOffset = 0
	}
	// Re-check showJump in case scrollOffset clamped to 0.
	if s.scrollOffset == 0 && showJump {
		showJump = false
		effectiveBudget = transcriptBudget
		s.maxScroll = max(0, len(transcript)-effectiveBudget)
	}

	var visibleTranscript []string
	s.lastVisibleStart = 0
	if effectiveBudget > 0 {
		if len(transcript) > effectiveBudget {
			end := len(transcript) - s.scrollOffset
			if end > len(transcript) {
				end = len(transcript)
			}
			start := end - effectiveBudget
			if start < 0 {
				start = 0
				end = min(effectiveBudget, len(transcript))
			}
			s.lastVisibleStart = start
			visibleTranscript = transcript[start:end]
		} else {
			visibleTranscript = transcript
		}
	}
	out := make([]string, 0, viewH)
	out = append(out, visibleTranscript...)
	for len(out) < effectiveBudget {
		out = append(out, "")
	}
	if showJump {
		jumpLabel := fgHex(s.pal.accent) + "Jump to latest ↓" + ansiReset
		jw := tui.VisibleWidth(jumpLabel)
		pad := max(0, width-jw)
		out = append(out, strings.Repeat(" ", pad)+jumpLabel)
	}
	dockStartRow := len(out)
	out = append(out, dockLines...)
	if editorDockOffset >= 0 {
		s.editorDockStartRow = dockStartRow + editorDockOffset
		s.editorDockHeight = len(dockLines) - editorDockOffset
	} else {
		s.editorDockStartRow = 0
		s.editorDockHeight = 0
	}
	if editorDockOffset >= 0 && editorCursorRelRow >= 0 && editorCursorRelCol >= 0 && !s.hasModalLocked() {
		s.cursorRow = dockStartRow + editorDockOffset + editorCursorRelRow + 1
		s.cursorCol = editorCursorRelCol + 1
	} else {
		s.cursorRow = 0
		s.cursorCol = 0
	}
	return out
}

func (s *session) renderThinkingLocked(id string, v fe.Thinking, width int) []string {
	if v.Hidden {
		lbl := "Thought"
		if d, ok := s.thinkTimes[id]; ok && d >= time.Second {
			lbl = fmt.Sprintf("Thought for %ds", int(d.Seconds()))
		} else if v.Streaming {
			lbl = "Thinking…"
		}
		return []string{ansiItalic + fgHex(s.pal.dim) + lbl + ansiReset}
	}
	if strings.TrimSpace(v.Text) == "" {
		return nil
	}
	var out []string
	for _, ln := range wrapPlain(v.Text, max(4, width-2)) {
		out = append(out, fgHex(s.pal.dim)+"│ "+ansiItalic+ln+ansiReset)
	}
	return out
}

func (s *session) renderAssistantTurnLocked(turnID string, turn fe.AssistantTurn, width int) []string {
	var out []string
	for idx, part := range turn.Parts {
		if part.Thinking != nil {
			pid := part.ID
			if pid == "" {
				pid = fmt.Sprintf("%s.th.%d", turnID, idx)
			}
			out = append(out, s.renderThinkingLocked(pid, *part.Thinking, width)...)
		}
		if part.Markdown != nil && strings.TrimSpace(part.Markdown.Text) != "" {
			out = append(out, s.renderMarkdownBodyLocked(part.Markdown.Text, width)...)
		}
	}
	if len(turn.TerminalError) > 0 {
		for _, el := range turn.TerminalError {
			out = append(out, fgHex(s.pal.errorCol)+tui.TruncateToWidth(el, width, "…", false)+ansiReset)
		}
	}
	return out
}

func (s *session) renderToastLocked(toast fe.Toast, width int) []string {
	if width < 4 {
		width = 4
	}
	text := strings.TrimSpace(toast.Text)
	if text == "" && len(toast.Lines) > 0 {
		var clean []string
		for _, l := range toast.Lines {
			if c := strings.TrimSpace(tui.StripTerminalSequences(l)); c != "" {
				clean = append(clean, c)
			}
		}
		text = strings.Join(clean, "\n")
	}
	if text == "" {
		return nil
	}
	// Match upstream Pi interactive-mode.js showStatus / showWarning / showError:
	// Spacer(1) + 1-space-padded plain text row in dim / warning / error color.
	var prefix, colorSeq string
	switch toast.Level {
	case fe.ToastWarning:
		if !strings.HasPrefix(text, "Warning: ") {
			prefix = "Warning: "
		}
		colorSeq = fgHex(s.pal.warning)
	case fe.ToastError:
		if !strings.HasPrefix(text, "Error: ") {
			prefix = "Error: "
		}
		colorSeq = fgHex(s.pal.errorCol)
	default:
		colorSeq = "\x1b[2m"
	}
	wrapped := wrapPlain(sanitizeMultilineText(prefix+text), max(4, width-1))
	out := make([]string, 0, len(wrapped)+1)
	out = append(out, "")
	for _, wl := range wrapped {
		out = append(out, " "+colorSeq+wl+ansiReset)
	}
	return out
}

func (s *session) renderFormCardLocked(card fe.FormCard, width int) []string {
	if width < 12 {
		width = 12
	}
	innerW := max(6, width-2)
	bar := fgHex(s.pal.accent) + bgHex(s.pal.panel) + "│" + ansiReset
	row := func(content string) string {
		return bar + bgHex(s.pal.panel) + " " + ansiReset + padRightBg(content, s.pal.panel, innerW)
	}
	title := card.Title
	if title == "" {
		title = "Form"
	}
	out := []string{
		row(ansiBold + fgHex(s.pal.accent) + bgHex(s.pal.panel) + "? " + fgHex(s.pal.text) + title + ansiReset),
	}
	for _, sec := range card.Sections {
		if sec.Title != "" {
			out = append(out, row(ansiBold+fgHex(s.pal.muted)+bgHex(s.pal.panel)+sec.Title+ansiReset))
		}
		for _, f := range sec.Fields {
			if f.Label != "" {
				out = append(out, row(fgHex(s.pal.text)+bgHex(s.pal.panel)+f.Label+ansiReset))
			}
			for _, opt := range f.Options {
				lbl := "  · " + opt.Label
				if opt.Description != "" {
					lbl += " — " + opt.Description
				}
				out = append(out, row(fgHex(s.pal.muted)+bgHex(s.pal.panel)+tui.TruncateToWidth(lbl, innerW, "…", false)+ansiReset))
			}
		}
	}
	return out
}

func (s *session) renderSingleToolCardLocked(v fe.ToolCard, width int, forceOutput bool) []string {
	if s.prefs.ToolStyle == "claudecode" && isClaudeStyledTool(v.Name) {
		return s.renderClaudeToolCardLocked(v, width, forceOutput)
	}
	return s.renderDefaultToolCardLocked(v, width, forceOutput)
}

func (s *session) renderDefaultToolCardLocked(v fe.ToolCard, width int, forceOutput bool) []string {
	switch v.Name {
	case "read":
		path := ""
		if v.Arguments != nil {
			if p, ok := v.Arguments["path"].(string); ok && p != "" {
				path = p
			} else if p, ok := v.Arguments["file_path"].(string); ok && p != "" {
				path = p
			}
		}
		if path == "" {
			path = strings.TrimSpace(strings.TrimPrefix(v.Header, "read "))
		}
		if v.Status == fe.ToolError {
			out := []string{fgHex(s.pal.errorCol) + ansiBold + "read" + ansiReset + fgHex(s.pal.accent) + " " + sanitizeTerminalLine(path) + ansiReset}
			if strings.TrimSpace(v.Output) != "" {
				out = append(out, fgHex(s.pal.errorCol)+sanitizeTerminalLine(strings.TrimSpace(v.Output))+ansiReset)
			}
			return out
		}
		out := []string{fgHex(s.pal.text) + ansiBold + "read" + ansiReset + fgHex(s.pal.accent) + " " + sanitizeTerminalLine(path) + ansiReset}
		if (v.Expanded || forceOutput) && strings.TrimSpace(v.Output) != "" {
			lines := strings.Split(strings.TrimRight(strings.ReplaceAll(v.Output, "\r\n", "\n"), "\n"), "\n")
			limit := min(len(lines), 12)
			for _, ln := range lines[:limit] {
				out = append(out, fgHex(s.pal.dim)+"  │ "+fgHex(s.pal.muted)+tui.TruncateToWidth(sanitizeTerminalLine(ln), max(8, width-4), "…", false)+ansiReset)
			}
			if len(lines) > limit {
				out = append(out, fgHex(s.pal.dim)+fmt.Sprintf("  … (%d more lines)", len(lines)-limit)+ansiReset)
			}
		}
		return out
	case "edit", "write":
		path := ""
		if v.Arguments != nil {
			if p, ok := v.Arguments["path"].(string); ok && p != "" {
				path = p
			} else if p, ok := v.Arguments["file_path"].(string); ok && p != "" {
				path = p
			}
		}
		if path == "" {
			path = strings.TrimSpace(strings.TrimPrefix(v.Header, v.Name+" "))
		}
		out := []string{
			" " + fgHex(s.pal.text) + ansiBold + v.Name + " " + ansiReset + fgHex(s.pal.accent) + sanitizeTerminalLine(path) + ansiReset,
		}
		if len(v.Result) > 0 {
			for _, ln := range v.Result {
				out = append(out, " "+ln)
			}
			return out
		}
		if v.Diff != nil && strings.TrimSpace(v.Diff.Text) != "" {
			out = append(out, s.renderToolDiffLocked(v.Diff, width)...)
			return out
		}
		return out
	case "bash":
		cmd := ""
		if v.Arguments != nil {
			if c, ok := v.Arguments["command"].(string); ok && c != "" {
				cmd = c
			}
		}
		if cmd == "" {
			cmd = strings.TrimSpace(strings.TrimPrefix(v.Header, "$ "))
		}
		out := []string{" " + ansiBold + "$ " + sanitizeTerminalLine(cmd) + ansiReset}
		if strings.TrimSpace(v.Output) != "" {
			out = append(out, "")
			lines := strings.Split(strings.TrimRight(strings.ReplaceAll(v.Output, "\r\n", "\n"), "\n"), "\n")
			limit := min(len(lines), 12)
			for _, ln := range lines[:limit] {
				out = append(out, " \x1b[2m"+tui.TruncateToWidth(sanitizeTerminalLine(ln), max(8, width-2), "…", false)+ansiReset)
			}
			if len(lines) > limit {
				out = append(out, " \x1b[2m"+fmt.Sprintf("… (%d more lines)", len(lines)-limit)+ansiReset)
			}
		}
		if v.Status == fe.ToolDone || v.Status == fe.ToolError || v.Status == fe.ToolCancelled {
			out = append(out, "", " \x1b[2m"+formatShellDuration(v.Elapsed)+ansiReset)
		}
		return out
	}

	glyph, col := toolStatusGlyph(v.Status, s.pal)
	out := []string{
		fgHex(col) + glyph + " " + fgHex(s.pal.text) + tui.TruncateToWidth(v.Header, max(10, width-4), "…", false) + ansiReset,
	}
	if len(v.Result) > 0 {
		out = append(out, v.Result...)
		return out
	}
	if v.Diff != nil && strings.TrimSpace(v.Diff.Text) != "" {
		out = append(out, s.renderToolDiffLocked(v.Diff, width)...)
		return out
	}
	if (v.Expanded || forceOutput) && strings.TrimSpace(v.Output) != "" {
		lines := strings.Split(strings.TrimRight(strings.ReplaceAll(v.Output, "\r\n", "\n"), "\n"), "\n")
		limit := min(len(lines), 12)
		for _, ln := range lines[:limit] {
			clean := sanitizeTerminalLine(ln)
			out = append(out, fgHex(s.pal.dim)+"  │ "+fgHex(s.pal.muted)+tui.TruncateToWidth(clean, max(8, width-4), "…", false)+ansiReset)
		}
		if len(lines) > limit {
			out = append(out, fgHex(s.pal.dim)+fmt.Sprintf("  … (%d more lines)", len(lines)-limit)+ansiReset)
		}
	}
	return out
}

// formatShellDuration matches Pi's renderers/bash.js formatDuration + "Took " label
// (rendered unconditionally on every completed bash tool call when startedAt !== undefined).
func formatShellDuration(d time.Duration) string {
	secs := d.Seconds()
	if secs < 0 {
		secs = 0
	}
	if secs < 60 {
		return fmt.Sprintf("Took %.1fs", secs)
	}
	total := int(secs)
	mins := total / 60
	rem := total % 60
	if mins < 60 {
		return fmt.Sprintf("Took %dm %ds", mins, rem)
	}
	return fmt.Sprintf("Took %dh %dm %ds", mins/60, mins%60, rem)
}

func (s *session) renderAutocompleteLocked(ac *fe.Autocomplete, width int) []string {
	if ac == nil || ac.Total <= 0 || len(ac.Items) == 0 {
		return nil
	}
	start := max(0, ac.FirstVisible)
	maxVis := ac.MaxVisible
	if maxVis <= 0 {
		maxVis = 5
	}
	end := min(len(ac.Items), min(ac.Total, start+maxVis))

	// Match upstream pi-tui SelectList.getPrimaryColumnWidth() + editor.js SLASH_COMMAND_SELECT_LIST_LAYOUT:
	// - Slash commands ("/" prefix): min=12, max=32, widest(label)+2 clamped to [12, 32]
	// - File mentions / other: default fixed column width = 32 (DEFAULT_PRIMARY_COLUMN_WIDTH)
	const (
		defaultPrimaryColW = 32
		primaryColGap      = 2
		minDescWidth       = 10
	)
	isSlash := ac.IsSlash || ac.Kind == fe.AutocompleteSlash || strings.HasPrefix(ac.Prefix, "/")
	primaryColW := defaultPrimaryColW
	if isSlash {
		widest := 0
		for _, it := range ac.Items {
			lbl := it.Label
			if lbl == "" {
				lbl = it.Value
			}
			if w := tui.VisibleWidth(lbl) + primaryColGap; w > widest {
				widest = w
			}
		}
		primaryColW = max(12, min(32, widest))
	}
	const indent = "    "
	listW := max(1, width-len(indent))
	out := make([]string, 0, (end-start)+1)
	for i := start; i < end; i++ {
		it := ac.Items[i]
		lbl := it.Label
		if lbl == "" {
			lbl = it.Value
		}
		isSel := i == ac.Selected
		prefix := "  "
		if isSel {
			prefix = "→ "
		}
		desc := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(it.Description, "\r", " "), "\n", " "))
		var row string
		if desc != "" && listW > 40 {
			effColW := max(1, min(primaryColW, listW-2-4))
			maxPrimaryW := max(1, effColW-primaryColGap)
			truncLbl := tui.TruncateToWidth(lbl, maxPrimaryW, "", false)
			truncW := tui.VisibleWidth(truncLbl)
			spacing := strings.Repeat(" ", max(1, effColW-truncW))
			descStart := 2 + truncW + len(spacing)
			remW := listW - descStart - 2
			if remW > minDescWidth {
				truncDesc := tui.TruncateToWidth(sanitizeTerminalLine(desc), remW, "", false)
				if isSel {
					row = fgHex(s.pal.accent) + prefix + truncLbl + spacing + truncDesc + ansiReset
				} else {
					row = prefix + truncLbl + "\x1b[2m" + spacing + truncDesc + ansiReset
				}
			}
		}
		if row == "" {
			truncLbl := tui.TruncateToWidth(lbl, max(1, listW-4), "", false)
			if isSel {
				row = fgHex(s.pal.accent) + prefix + truncLbl + ansiReset
			} else {
				row = prefix + truncLbl
			}
		}
		out = append(out, tui.TruncateToWidth(indent+row, width, "", false))
	}
	if ac.Total > maxVis {
		out = append(out, indent+"\x1b[2m"+fmt.Sprintf("  (%d/%d)", ac.Selected+1, ac.Total)+ansiReset)
	}
	return out
}

func (s *session) renderHostFooterLocked(f fe.Footer, width int) []string {
	line1 := f.Cwd
	if f.GitBranch != "" {
		line1 += " (" + f.GitBranch + ")"
	}
	if f.SessionName != "" {
		line1 += " • " + f.SessionName
	}
	var leftParts []string
	if f.UsageTotals.Input > 0 {
		leftParts = append(leftParts, "↑"+compactCount(f.UsageTotals.Input))
	}
	if f.UsageTotals.Output > 0 {
		leftParts = append(leftParts, "↓"+compactCount(f.UsageTotals.Output))
	}
	if f.UsageTotals.CacheRead > 0 {
		leftParts = append(leftParts, "R"+compactCount(f.UsageTotals.CacheRead))
	}
	if f.UsageTotals.CacheWrite > 0 {
		leftParts = append(leftParts, "W"+compactCount(f.UsageTotals.CacheWrite))
	}
	if f.LatestCacheHitRate != nil {
		leftParts = append(leftParts, fmt.Sprintf("CH%.1f%%", *f.LatestCacheHitRate))
	}
	cost := fmt.Sprintf("$%.3f", f.UsageTotals.Cost)
	if f.UsingSubscription {
		cost += " (sub)"
	}
	leftParts = append(leftParts, cost)
	if !f.ContextUsage.Unknown && f.ContextUsage.ContextWindow > 0 {
		ctxStr := fmt.Sprintf("%.1f%%/%s", f.ContextUsage.Percent, compactCount(f.ContextUsage.ContextWindow))
		if f.AutoCompact {
			ctxStr += " (auto)"
		}
		leftParts = append(leftParts, ctxStr)
	}
	left := strings.Join(leftParts, " ")
	right := f.Model
	if f.ThinkingLevel != "" {
		right += " • " + f.ThinkingLevel
	}
	line2 := pairCols(left, right, width)
	return []string{
		fgHex(s.pal.dim) + tui.TruncateToWidth(line1, width, "…", false) + ansiReset,
		fgHex(s.pal.dim) + tui.TruncateToWidth(line2, width, "…", false) + ansiReset,
	}
}

func (s *session) renderToolDiffLocked(diff *fe.Diff, width int) []string {
	innerW := max(8, width-4)
	bar := fgHex(s.pal.border) + bgHex(s.pal.panel) + "│" + ansiReset
	row := func(content string) string {
		return "  " + bar + bgHex(s.pal.panel) + " " + ansiReset + padRightBg(content, s.pal.panel, innerW)
	}
	var out []string
	if diff.Path != "" {
		out = append(out, row(fgHex(s.pal.muted)+bgHex(s.pal.panel)+ansiBold+diff.Path+ansiReset))
	}
	for _, raw := range strings.Split(strings.TrimRight(strings.ReplaceAll(diff.Text, "\r\n", "\n"), "\n"), "\n") {
		clean := sanitizeTerminalLine(raw)
		clipped := tui.TruncateToWidth(clean, innerW, "…", false)
		switch {
		case strings.HasPrefix(clean, "+++") || strings.HasPrefix(clean, "---"):
			out = append(out, row(fgHex(s.pal.dim)+bgHex(s.pal.panel)+clipped+ansiReset))
		case strings.HasPrefix(clean, "@@"):
			out = append(out, row(fgHex(s.pal.accent)+bgHex(s.pal.panel)+clipped+ansiReset))
		case strings.HasPrefix(clean, "+"):
			out = append(out, row(fgHex(s.pal.diffAdd)+bgHex(s.pal.panel)+clipped+ansiReset))
		case strings.HasPrefix(clean, "-"):
			out = append(out, row(fgHex(s.pal.diffDel)+bgHex(s.pal.panel)+clipped+ansiReset))
		default:
			out = append(out, row(fgHex(s.pal.muted)+bgHex(s.pal.panel)+clipped+ansiReset))
		}
	}
	return out
}

var reCalloutHeader = regexp.MustCompile(`(?i)^>\s*\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\]\s*$`)

// renderMarkdownBodyLocked renders assistant Markdown with fenced code blocks on
// a tinted surface with language header, ATX headings, lists, blockquotes,
// GitHub/Slate callouts, horizontal rules, and inline bold/italic/code/links.
func (s *session) renderMarkdownBodyLocked(text string, width int) []string {
	if width < 4 {
		width = 4
	}
	rawLines := strings.Split(text, "\n")
	out := make([]string, 0, len(rawLines))
	inFence := false
	fenceLang := ""
	var codeBuf []string

	flushCode := func() {
		bg := s.pal.panel
		bar := fgHex(s.pal.border) + bgHex(bg) + "│" + ansiReset
		innerW := max(4, width-2)
		if fenceLang != "" {
			hdr := fgHex(s.pal.muted) + bgHex(bg) + fenceLang + ansiReset
			out = append(out, bar+bgHex(bg)+" "+ansiReset+padRightBg(hdr, bg, innerW))
		}
		for _, cl := range codeBuf {
			clean := sanitizeTerminalLine(cl)
			for _, wl := range wrapPlain(clean, innerW) {
				styled := s.highlightCodeLineLocked(wl, bg)
				out = append(out, bar+bgHex(bg)+" "+ansiReset+padRightBg(styled, bg, innerW))
			}
		}
		codeBuf = codeBuf[:0]
	}

	for i := 0; i < len(rawLines); i++ {
		raw := rawLines[i]
		trimmed := strings.TrimSpace(raw)
		if strings.HasPrefix(trimmed, "```") {
			if !inFence {
				inFence = true
				fenceLang = strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
				codeBuf = codeBuf[:0]
			} else {
				flushCode()
				inFence = false
				fenceLang = ""
			}
			continue
		}
		if inFence {
			codeBuf = append(codeBuf, raw)
			continue
		}
		if trimmed == "" {
			out = append(out, "")
			continue
		}
		// Pre-styled ANSI lines (e.g. callouts already decorated by pi-slate's MarkdownTransformer):
		// allow only safe SGR (\x1b[...m) sequences; escape all other ESC/control sequences.
		if strings.Contains(raw, "\x1b[") {
			safe := sanitizeAllowSGR(raw)
			out = append(out, tui.WrapTextWithAnsi(safe, width)...)
			continue
		}
		raw = sanitizeTerminalLine(raw)
		trimmed = strings.TrimSpace(raw)
		// GitHub / Slate callouts: > [!NOTE], > [!TIP], > [!IMPORTANT], > [!WARNING], > [!CAUTION].
		if cm := reCalloutHeader.FindStringSubmatch(trimmed); cm != nil {
			kind := strings.ToUpper(cm[1])
			col := s.calloutColor(kind)
			label := strings.ToUpper(kind[:1]) + strings.ToLower(kind[1:])
			rail := fgHex(col) + "│" + ansiReset
			out = append(out, rail+" "+ansiBold+fgHex(col)+label+ansiReset)
			for i+1 < len(rawLines) {
				nextTrim := strings.TrimSpace(rawLines[i+1])
				if !strings.HasPrefix(nextTrim, ">") || reCalloutHeader.MatchString(nextTrim) {
					break
				}
				i++
				body := strings.TrimSpace(strings.TrimPrefix(nextTrim, ">"))
				if body == "" {
					out = append(out, rail)
					continue
				}
				for _, wl := range wrapPlain(body, max(4, width-2)) {
					out = append(out, rail+" "+s.renderInlineMarkdownLocked(wl))
				}
			}
			continue
		}
		// Horizontal rules.
		if trimmed == "---" || trimmed == "***" || trimmed == "___" {
			out = append(out, fgHex(s.pal.mdHr)+strings.Repeat("─", min(width, 60))+ansiReset)
			continue
		}
		// ATX headings.
		if strings.HasPrefix(trimmed, "### ") {
			h := strings.TrimSpace(strings.TrimPrefix(trimmed, "### "))
			for _, wl := range wrapPlain(h, width) {
				out = append(out, ansiBold+fgHex(s.pal.text)+wl+ansiReset)
			}
			continue
		}
		if strings.HasPrefix(trimmed, "## ") {
			h := strings.TrimSpace(strings.TrimPrefix(trimmed, "## "))
			for _, wl := range wrapPlain(h, width) {
				out = append(out, ansiBold+fgHex(s.pal.accent)+wl+ansiReset)
			}
			continue
		}
		if strings.HasPrefix(trimmed, "# ") {
			h := strings.TrimSpace(strings.TrimPrefix(trimmed, "# "))
			for _, wl := range wrapPlain(h, width) {
				out = append(out, ansiBold+ansiUnderline+fgHex(s.pal.accent)+wl+ansiReset)
			}
			continue
		}
		// Blockquotes.
		if strings.HasPrefix(trimmed, "> ") || trimmed == ">" {
			q := strings.TrimSpace(strings.TrimPrefix(trimmed, ">"))
			for _, wl := range wrapPlain(q, max(4, width-2)) {
				out = append(out, fgHex(s.pal.mdQuoteBorder)+"│"+ansiReset+" "+fgHex(s.pal.mdQuote)+ansiItalic+wl+ansiReset)
			}
			continue
		}
		// Unordered bullet lists.
		if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") {
			indent := min(8, len(raw)-len(strings.TrimLeft(raw, " ")))
			lead := strings.Repeat(" ", indent)
			body := trimmed[2:]
			avail := max(4, width-indent-2)
			for idx, wl := range wrapPlain(body, avail) {
				if idx == 0 {
					out = append(out, lead+fgHex(s.pal.mdListBullet)+"•"+ansiReset+" "+s.renderInlineMarkdownLocked(wl))
				} else {
					out = append(out, lead+"  "+s.renderInlineMarkdownLocked(wl))
				}
			}
			continue
		}
		// Ordered lists (`1. item`).
		if dot := strings.Index(trimmed, ". "); dot > 0 && dot <= 3 {
			allDigits := true
			for _, r := range trimmed[:dot] {
				if r < '0' || r > '9' {
					allDigits = false
					break
				}
			}
			if allDigits {
				numPrefix := trimmed[:dot+2]
				body := trimmed[dot+2:]
				avail := max(4, width-len(numPrefix))
				pad := strings.Repeat(" ", len(numPrefix))
				for idx, wl := range wrapPlain(body, avail) {
					if idx == 0 {
						out = append(out, fgHex(s.pal.muted)+numPrefix+ansiReset+s.renderInlineMarkdownLocked(wl))
					} else {
						out = append(out, pad+s.renderInlineMarkdownLocked(wl))
					}
				}
				continue
			}
		}
		// Normal paragraph text with inline formatting.
		for _, wl := range wrapPlain(raw, width) {
			out = append(out, s.renderInlineMarkdownLocked(wl))
		}
	}
	if inFence && len(codeBuf) > 0 {
		flushCode()
	}
	return out
}

func (s *session) calloutColor(kind string) string {
	switch kind {
	case "TIP":
		return s.pal.success
	case "IMPORTANT":
		return s.pal.keyword
	case "WARNING":
		return s.pal.warning
	case "CAUTION":
		return s.pal.errorCol
	default:
		return s.pal.accent
	}
}

func (s *session) highlightCodeLineLocked(line, bg string) string {
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "--") {
		return fgHex(s.pal.syntaxComment) + bgHex(bg) + ansiItalic + line + ansiReset
	}
	var b strings.Builder
	base := fgHex(s.pal.codeText) + bgHex(bg)
	b.WriteString(base)
	for i := 0; i < len(line); {
		ch := line[i]
		if ch == '"' || ch == '\'' || ch == '`' {
			quote := ch
			j := i + 1
			for j < len(line) {
				if line[j] == '\\' && j+1 < len(line) {
					j += 2
					continue
				}
				if line[j] == quote {
					j++
					break
				}
				j++
			}
			b.WriteString(fgHex(s.pal.syntaxString) + bgHex(bg) + line[i:j] + base)
			i = j
			continue
		}
		if ch >= '0' && ch <= '9' {
			j := i + 1
			for j < len(line) && ((line[j] >= '0' && line[j] <= '9') || line[j] == '.' || line[j] == 'x' || line[j] == 'X' || (line[j] >= 'a' && line[j] <= 'f') || (line[j] >= 'A' && line[j] <= 'F')) {
				j++
			}
			b.WriteString(fgHex(s.pal.syntaxNumber) + bgHex(bg) + line[i:j] + base)
			i = j
			continue
		}
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_' {
			j := i + 1
			for j < len(line) && ((line[j] >= 'a' && line[j] <= 'z') || (line[j] >= 'A' && line[j] <= 'Z') || (line[j] >= '0' && line[j] <= '9') || line[j] == '_') {
				j++
			}
			word := line[i:j]
			if isCodeKeyword(word) {
				b.WriteString(fgHex(s.pal.keyword) + bgHex(bg) + word + base)
			} else if j < len(line) && line[j] == '(' {
				b.WriteString(fgHex(s.pal.syntaxFunction) + bgHex(bg) + word + base)
			} else if len(word) > 0 && word[0] >= 'A' && word[0] <= 'Z' {
				b.WriteString(fgHex(s.pal.syntaxType) + bgHex(bg) + word + base)
			} else {
				b.WriteString(word)
			}
			i = j
			continue
		}
		b.WriteByte(ch)
		i++
	}
	b.WriteString(ansiReset)
	return b.String()
}

func isCodeKeyword(w string) bool {
	switch w {
	case "func", "return", "if", "else", "for", "range", "switch", "case", "type", "struct", "interface", "package", "import", "var", "const", "defer", "go", "select",
		"function", "let", "async", "await", "export", "from", "class", "new", "try", "catch", "throw",
		"def", "elif", "while", "with", "as", "in", "not", "and", "or", "True", "False", "None",
		"true", "false", "null", "nil":
		return true
	default:
		return false
	}
}

func (s *session) renderInlineMarkdownLocked(line string) string {
	var b strings.Builder
	baseFg := fgHex(s.pal.text)
	b.WriteString(baseFg)
	for i := 0; i < len(line); {
		// Inline code: `code`
		if line[i] == '`' {
			if end := strings.IndexByte(line[i+1:], '`'); end >= 0 {
				code := line[i+1 : i+1+end]
				b.WriteString(fgHex(s.pal.accent) + code + ansiReset + baseFg)
				i += end + 2
				continue
			}
		}
		// Bold: **text**
		if i+1 < len(line) && line[i] == '*' && line[i+1] == '*' {
			if end := strings.Index(line[i+2:], "**"); end >= 0 {
				b.WriteString(ansiBold + line[i+2:i+2+end] + ansiReset + baseFg)
				i += end + 4
				continue
			}
		}
		// Italic: *text*
		if line[i] == '*' && (i+1 >= len(line) || line[i+1] != '*') {
			if end := strings.IndexByte(line[i+1:], '*'); end > 0 {
				b.WriteString(ansiItalic + line[i+1:i+1+end] + ansiReset + baseFg)
				i += end + 2
				continue
			}
		}
		// Link: [label](url)
		if line[i] == '[' {
			if closeBracket := strings.IndexByte(line[i+1:], ']'); closeBracket > 0 {
				after := i + 1 + closeBracket + 1
				if after < len(line) && line[after] == '(' {
					if closeParen := strings.IndexByte(line[after+1:], ')'); closeParen > 0 {
						label := line[i+1 : i+1+closeBracket]
						url := line[after+1 : after+1+closeParen]
						b.WriteString(ansiUnderline + fgHex(s.pal.link) + label + ansiReset + fgHex(s.pal.dim) + " (" + url + ")" + ansiReset + baseFg)
						i = after + 1 + closeParen + 1
						continue
					}
				}
			}
		}
		b.WriteByte(line[i])
		i++
	}
	b.WriteString(ansiReset)
	return b.String()
}

func wrapPlain(text string, maxCols int) []string {
	if maxCols <= 0 {
		maxCols = 1
	}
	rawLines := strings.Split(text, "\n")
	out := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		if line == "" {
			out = append(out, "")
			continue
		}
		out = append(out, tui.WrapTextWithAnsi(line, maxCols)...)
	}
	return out
}

func toolStatusGlyph(st fe.ToolStatus, p palette) (string, string) {
	switch st {
	case fe.ToolDone:
		return "✓", p.success
	case fe.ToolError, fe.ToolCancelled:
		return "✗", p.errorCol
	case fe.ToolRunning:
		return "⠋", p.accent
	default:
		return "·", p.muted
	}
}

func utf16OffsetToByteOffset(text string, utf16Off int) int {
	if utf16Off <= 0 {
		return 0
	}
	u := 0
	for i, r := range text {
		if u >= utf16Off {
			return i
		}
		u += utf16.RuneLen(r)
	}
	return len(text)
}

// renderWrappedEditorLines soft-wraps multiline text to contentWidth with exact
// UTF-16 inverse-video cursor tracking across wrapped rows and caps height to maxRows.
func renderWrappedEditorLines(text string, cursorUTF16, contentWidth, maxRows int, textHex string) []string {
	lines, _, _ := renderWrappedEditorLinesWithCursor(text, cursorUTF16, contentWidth, maxRows, textHex)
	return lines
}

func renderWrappedEditorLinesWithCursor(text string, cursorUTF16, contentWidth, maxRows int, textHex string) ([]string, int, int) {
	if contentWidth < 1 {
		contentWidth = 1
	}
	if maxRows < 1 {
		maxRows = 6
	}
	byteOff := utf16OffsetToByteOffset(text, cursorUTF16)

	type cell struct {
		ch     string
		cursor bool
	}
	var rows [][]cell
	curRow := make([]cell, 0, contentWidth)
	curW := 0
	cursorRow := 0
	cursorCol := 0
	placedCursor := false

	flush := func() {
		rows = append(rows, curRow)
		curRow = make([]cell, 0, contentWidth)
		curW = 0
	}

	for i := 0; i < len(text); {
		r, sz := utf8.DecodeRuneInString(text[i:])
		isCur := i == byteOff
		if r == '\n' {
			if isCur {
				if curW+1 > contentWidth && curW > 0 {
					flush()
				}
				cursorRow = len(rows)
				cursorCol = curW
				curRow = append(curRow, cell{ch: " ", cursor: true})
				placedCursor = true
			}
			flush()
			i += sz
			continue
		}
		if r == '\r' {
			i += sz
			continue
		}
		disp := string(r)
		if r == '\t' {
			disp = "    "
		} else if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
			disp = fmt.Sprintf("\\x%02x", r)
		}
		rw := tui.VisibleWidth(disp)
		if rw <= 0 {
			rw = 1
		}
		if curW+rw > contentWidth && curW > 0 {
			flush()
		}
		if isCur {
			cursorRow = len(rows)
			cursorCol = curW
			placedCursor = true
		}
		curRow = append(curRow, cell{ch: disp, cursor: isCur})
		curW += rw
		i += sz
	}
	if !placedCursor {
		if curW+1 > contentWidth && curW > 0 {
			flush()
		}
		cursorRow = len(rows)
		cursorCol = curW
		curRow = append(curRow, cell{ch: " ", cursor: true})
	}
	rows = append(rows, curRow)

	start := 0
	if len(rows) > maxRows {
		start = cursorRow - maxRows + 1
		if start < 0 {
			start = 0
		}
		if start+maxRows > len(rows) {
			start = len(rows) - maxRows
		}
		rows = rows[start : start+maxRows]
	}

	fg := fgHex(textHex)
	out := make([]string, 0, len(rows))
	for _, rc := range rows {
		var b strings.Builder
		b.WriteString(fg)
		for _, c := range rc {
			if c.cursor {
				b.WriteString("\x1b[7m")
				b.WriteString(c.ch)
				b.WriteString("\x1b[27m")
			} else {
				b.WriteString(c.ch)
			}
		}
		b.WriteString(ansiReset)
		out = append(out, b.String())
	}
	return out, cursorRow - start, cursorCol
}

func (s *session) renderEditorLocked(ed fe.Editor, width int) []string {
	lines, _, _ := s.renderEditorWithCursorLocked(ed, width, false)
	return lines
}

func (s *session) renderEditorWithCursorLocked(ed fe.Editor, width int, compactForPopup bool) ([]string, int, int) {
	borderHex := s.pal.border
	if strings.HasPrefix(ed.Text, "!") && s.pal.bashMode != "" {
		borderHex = s.pal.bashMode
	} else if s.prefs.EffortBorderColor && s.footer != nil {
		borderHex = s.pal.effortColor(s.footer.ThinkingLevel)
	}
	paint := func(t string) string { return fgHex(borderHex) + t + ansiReset }

	inner := max(1, width-2)
	contentW := max(1, inner-3) // 3-cell prefix: " › " or "   "
	maxRows := max(4, s.rows/3)
	var wrapped []string
	curRow := 1
	curCol := 4 // "│ › " = 4 columns (0-based col 4)
	hiddenAbove := 0
	hiddenBelow := 0

	if ed.Text != "" {
		var wCurRow, wCurCol int
		wrapped, wCurRow, wCurCol, hiddenAbove, hiddenBelow = s.renderWrappedEditorWindowLocked(ed.Text, ed.Cursor, contentW, maxRows)
		curRow = 1 + wCurRow
		curCol = 4 + wCurCol
	}

	status := ""
	if s.working != nil {
		status = fgHex(s.pal.accent) + waveProgress(s.prefs.Progress, s.spinFrame, max(7, width/3)) + ansiReset
		if msg := strings.TrimSpace(tui.StripTerminalSequences(s.working.Message)); msg != "" {
			status += " " + fgHex(s.pal.dim) + msg + ansiReset
		}
	} else if s.copiedFeedback != "" && s.nowFn != nil && s.nowFn().Before(s.copiedFeedbackUntil) {
		status = fgHex(s.pal.success) + s.copiedFeedback + ansiReset
	}

	topLeft := ""
	if status != "" {
		topLeft = " " + status + " "
	}
	if hiddenAbove > 0 {
		moreUp := paint(fmt.Sprintf(" ↑ %d more ", hiddenAbove))
		if topLeft != "" {
			topLeft += moreUp
		} else {
			topLeft = moreUp
		}
	}

	resParts := make([]string, 0, 3)
	if s.footer != nil && !s.footer.ContextUsage.Unknown {
		resParts = append(resParts, fgHex(s.pal.dim)+fmt.Sprintf("ctx %d%%", int(math.Round(s.footer.ContextUsage.Percent)))+ansiReset)
	}
	// Focused mode: show enabled MCP server count (upstream formatFocusedContextResources).
	if s.sidebarWidthLocked() == 0 {
		enabledMCP := 0
		for _, m := range s.resources.MCP {
			if m.Enabled != nil && *m.Enabled {
				enabledMCP++
			}
		}
		if enabledMCP > 0 {
			resParts = append(resParts, fgHex(s.pal.dim)+fmt.Sprintf("%d mcp", enabledMCP)+ansiReset)
		}
	}
	if s.prefs.ShowPID {
		resParts = append(resParts, fgHex(s.pal.dim)+fmt.Sprintf("PID-%d", os.Getpid())+ansiReset)
	}
	topRight := ""
	if len(resParts) > 0 {
		topRight = " " + strings.Join(resParts, fgHex(s.pal.dim)+" · "+ansiReset) + " "
	}
	top := borderLine(topLeft, topRight, width, paint, "┌", "┐")

	proj := "slate"
	branch := ""
	model := s.formattedModelLabelLocked()
	thinking := ""
	if s.footer != nil {
		if s.footer.Cwd != "" {
			proj = filepath.Base(s.footer.Cwd)
		}
		branch = s.footer.GitBranch
		thinking = s.footer.ThinkingLevel
	}
	left := ""
	if hiddenBelow > 0 {
		left = paint(fmt.Sprintf(" ↓ %d more ", hiddenBelow))
	}
	left += " " + fgHex(s.pal.accent) + proj + ansiReset
	if branch != "" && width >= 42 {
		left += fgHex(s.pal.muted) + " / " + branch + ansiReset
	}
	left += " "

	right := ""
	if s.prefs.FooterMode != "minimal" && model != "" && width >= 66 {
		var rParts []string
		// Show token rate in bottom border when sidebar is hidden in non-focused mode (upstream composer.ts:533).
		if s.sidebarWidthLocked() == 0 && !s.prefs.Focused && s.footer != nil && s.footer.LastTurnTokensPerSec > 0 && width >= 110 {
			rParts = append(rParts, fgHex(s.pal.muted)+fmt.Sprintf("↑↓%s", formatCompactTokens(int(math.Round(s.footer.LastTurnTokensPerSec))))+ansiReset)
		}
		rParts = append(rParts, fgHex(s.pal.muted)+model+ansiReset)
		if thinking != "" && width >= 80 {
			rParts = append(rParts, fgHex(s.pal.dim)+thinking+ansiReset)
		}
		right = " " + strings.Join(rParts, fgHex(s.pal.muted)+" · "+ansiReset) + " "
	}
	bottom := borderLine(left, right, width, paint, "└", "┘")

	out := []string{top}
	if ed.Text == "" {
		placeholder := ed.Placeholder
		firstLine := " " + fgHex(s.pal.accent) + "›" + ansiReset + " \x1b[7m \x1b[27m"
		if placeholder != "" {
			firstLine += fgHex(s.pal.dim) + placeholder + ansiReset
		}
		out = append(out, paint("│")+tui.TruncateToWidth(firstLine, inner, "", true)+paint("│"))
	} else {
		for i, ln := range wrapped {
			prefix := "   "
			if i == 0 {
				prefix = " " + fgHex(s.pal.accent) + "›" + ansiReset + " "
			}
			out = append(out, paint("│")+tui.TruncateToWidth(prefix+ln, inner, "", true)+paint("│"))
		}
	}
	minShelf := 4
	if s.prefs.Density == "compact" || compactForPopup {
		minShelf = 3
	}
	for len(out)+1 < minShelf {
		out = append(out, paint("│")+strings.Repeat(" ", inner)+paint("│"))
	}
	out = append(out, bottom)
	return out, curRow, curCol
}

// renderWrappedEditorWindowLocked wraps editor text, supports select-all reverse highlight,
// caret [image-N] whole-token highlight, and wheel scroll offset with hiddenAbove/hiddenBelow counts.
func (s *session) renderWrappedEditorWindowLocked(text string, cursorUTF16, contentWidth, maxRows int) ([]string, int, int, int, int) {
	if contentWidth < 1 {
		contentWidth = 1
	}
	if maxRows < 1 {
		maxRows = 6
	}
	byteOff := utf16OffsetToByteOffset(text, cursorUTF16)

	// Check if caret sits at the '[' of an [image-N] token (whole-token highlight).
	tokStart, tokEnd := -1, -1
	if !s.editorSelected {
		for _, tok := range findImageTokens(text) {
			if byteOff == tok.startByte {
				tokStart, tokEnd = tok.startByte, tok.endByte
				break
			}
		}
	}

	type cell struct {
		ch      string
		cursor  bool
		reverse bool
	}
	var rows [][]cell
	curRow := make([]cell, 0, contentWidth)
	curW := 0
	cursorRow := 0
	cursorCol := 0
	placedCursor := false

	flush := func() {
		rows = append(rows, curRow)
		curRow = make([]cell, 0, contentWidth)
		curW = 0
	}

	for i := 0; i < len(text); {
		r, sz := utf8.DecodeRuneInString(text[i:])
		isCur := i == byteOff
		inTok := tokStart >= 0 && i >= tokStart && i < tokEnd
		if r == '\n' {
			if isCur {
				if curW+1 > contentWidth && curW > 0 {
					flush()
				}
				cursorRow = len(rows)
				cursorCol = curW
				curRow = append(curRow, cell{ch: " ", cursor: true})
				placedCursor = true
			}
			flush()
			i += sz
			continue
		}
		if r == '\r' {
			i += sz
			continue
		}
		disp := string(r)
		if r == '\t' {
			disp = "    "
		} else if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
			disp = fmt.Sprintf("\\x%02x", r)
		}
		rw := tui.VisibleWidth(disp)
		if rw <= 0 {
			rw = 1
		}
		if curW+rw > contentWidth && curW > 0 {
			flush()
		}
		if isCur {
			cursorRow = len(rows)
			cursorCol = curW
			placedCursor = true
		}
		curRow = append(curRow, cell{ch: disp, cursor: isCur, reverse: s.editorSelected || inTok})
		curW += rw
		i += sz
	}
	if !placedCursor {
		if curW+1 > contentWidth && curW > 0 {
			flush()
		}
		cursorRow = len(rows)
		cursorCol = curW
		curRow = append(curRow, cell{ch: " ", cursor: true})
	}
	rows = append(rows, curRow)

	totalRows := len(rows)
	start := 0
	if totalRows > maxRows {
		maxOff := totalRows - maxRows
		if s.editorScrollOffset > maxOff {
			s.editorScrollOffset = maxOff
		}
		if s.editorScrollOffset > 0 {
			start = s.editorScrollOffset
		} else {
			start = cursorRow - maxRows + 1
			if start < 0 {
				start = 0
			}
			if start > maxOff {
				start = maxOff
			}
		}
		rows = rows[start : start+maxRows]
	} else {
		s.editorScrollOffset = 0
	}
	hiddenAbove := start
	hiddenBelow := max(0, totalRows-(start+len(rows)))

	fg := fgHex(s.pal.text)
	out := make([]string, 0, len(rows))
	for _, rc := range rows {
		var b strings.Builder
		b.WriteString(fg)
		for _, c := range rc {
			if c.reverse || (c.cursor && !s.editorSelected) {
				b.WriteString("\x1b[7m")
				b.WriteString(c.ch)
				b.WriteString("\x1b[27m")
			} else {
				b.WriteString(c.ch)
			}
		}
		b.WriteString(ansiReset)
		out = append(out, b.String())
	}
	relCurRow := max(0, min(len(rows)-1, cursorRow-start))
	return out, relCurRow, cursorCol, hiddenAbove, hiddenBelow
}

func (s *session) renderSelectorLocked(sel fe.Selector, width int) []string {
	// Match upstream Pi ExtensionSelectorComponent (extension-selector.js):
	// Full-width top/bottom rules, blank spacer, bold accent title, blank spacer,
	// items with ` → ` / `   `, blank spacer, dim key hint row, blank spacer, rule.
	rule := fgHex(s.pal.border) + strings.Repeat("─", max(1, width)) + ansiReset
	title := sel.Title
	if title == "" {
		title = "Select"
	}
	out := []string{
		rule,
		"",
		" " + ansiBold + fgHex(s.pal.accent) + sanitizeTerminalLine(title) + ansiReset,
	}

	if len(sel.Tabs) > 0 {
		var tb strings.Builder
		tb.WriteString(" ")
		for idx, tab := range sel.Tabs {
			if idx > 0 {
				tb.WriteString(fgHex(s.pal.dim) + " · " + ansiReset)
			}
			lbl := sanitizeTerminalLine(tab.Label)
			if tab.ID == sel.Tab {
				tb.WriteString(bgHex(s.pal.selected) + ansiBold + fgHex(s.pal.accent) + " " + lbl + " " + ansiReset)
			} else {
				tb.WriteString(fgHex(s.pal.muted) + lbl + ansiReset)
			}
		}
		out = append(out, "", tui.TruncateToWidth(tb.String(), width, "…", false))
	}

	if sel.Description != "" {
		out = append(out, "")
		for _, wl := range wrapPlain(sanitizeMultilineText(sel.Description), max(4, width-2)) {
			out = append(out, " "+fgHex(s.pal.text)+wl+ansiReset)
		}
	}

	out = append(out, "")

	if sel.Searchable {
		qRow := " " + fgHex(s.pal.accent) + "› " + ansiReset + fgHex(s.pal.text) + sanitizeTerminalLine(sel.Query) + "\x1b[7m \x1b[27m" + ansiReset
		out = append(out, tui.TruncateToWidth(qRow, width, "", false))
	}

	if sel.Confirm != "" {
		for _, wl := range wrapPlain(sanitizeMultilineText(sel.Confirm), max(4, width-2)) {
			out = append(out, " "+ansiBold+fgHex(s.pal.warning)+wl+ansiReset)
		}
		out = append(out, " "+fgHex(s.pal.dim)+"Enter yes · Esc no"+ansiReset)
	}

	if sel.Loading {
		out = append(out, " "+fgHex(s.pal.accent)+"⠋ "+fgHex(s.pal.muted)+"Loading…"+ansiReset)
	}

	maxVis := max(4, s.rows-len(out)-7)
	selIdx := 0
	for i, it := range sel.Items {
		if it.ID == sel.Selected {
			selIdx = i
			break
		}
	}
	start := 0
	if len(sel.Items) > maxVis {
		start = max(0, min(len(sel.Items)-maxVis, selIdx-maxVis/2))
	}
	end := min(len(sel.Items), start+maxVis)

	if start > 0 {
		out = append(out, fgHex(s.pal.dim)+fmt.Sprintf("   ↑ %d more", start)+ansiReset)
	}
	for i := start; i < end; i++ {
		it := sel.Items[i]
		active := it.ID == sel.Selected
		indent := strings.Repeat("  ", it.Depth)
		mark := ""
		if it.Checked {
			mark = "✓ "
		}
		label := indent + mark + sanitizeTerminalLine(it.Label)
		if it.Detail != "" {
			label += "  " + sanitizeTerminalLine(it.Detail)
		}
		var row string
		if active {
			row = " " + fgHex(s.pal.accent) + "→ " + label + ansiReset
		} else {
			row = "   " + fgHex(s.pal.text) + label + ansiReset
		}
		out = append(out, tui.TruncateToWidth(row, width, "…", false))
	}
	if end < len(sel.Items) {
		out = append(out, fgHex(s.pal.dim)+fmt.Sprintf("   ↓ %d more", len(sel.Items)-end)+ansiReset)
	}
	if sel.Status != "" {
		out = append(out, " "+fgHex(s.pal.muted)+sanitizeTerminalLine(sel.Status)+ansiReset)
	}

	var hint string
	switch {
	case sel.Confirm != "":
		hint = " \x1b[2menter confirm\x1b[0m  \x1b[2mescape/ctrl+c cancel\x1b[0m"
	case len(sel.Tabs) > 0:
		hint = " \x1b[2mtab switch\x1b[0m  \x1b[2m↑↓ navigate\x1b[0m  \x1b[2menter select\x1b[0m  \x1b[2mescape/ctrl+c cancel\x1b[0m"
	default:
		hint = " \x1b[2m↑↓ navigate\x1b[0m  \x1b[2menter select\x1b[0m  \x1b[2mescape/ctrl+c cancel\x1b[0m"
	}
	out = append(out, "", hint, "", rule)
	return out
}

func (s *session) renderSettingsLocked(st fe.Settings, width int) []string {
	paint := func(t string) string { return fgHex(s.pal.border) + t + ansiReset }
	inner := max(4, width-2)
	out := []string{borderLine(" "+fgHex(s.pal.accent)+"Settings"+ansiReset+" ", "", width, paint, "┌", "┐")}
	if st.Searchable {
		qRow := " " + fgHex(s.pal.accent) + "› " + ansiReset + fgHex(s.pal.text) + sanitizeTerminalLine(st.Query) + "\x1b[7m \x1b[27m" + ansiReset
		out = append(out, paint("│")+tui.TruncateToWidth(qRow, inner, "", true)+paint("│"))
	}
	maxVis := max(4, min(14, s.rows-len(out)-5))
	selIdx := 0
	for i, it := range st.Items {
		if it.ID == st.Selected {
			selIdx = i
			break
		}
	}
	start := 0
	if len(st.Items) > maxVis {
		start = max(0, min(len(st.Items)-maxVis, selIdx-maxVis/2))
	}
	end := min(len(st.Items), start+maxVis)
	if start > 0 {
		upHint := fmt.Sprintf("  ↑ %d more", start)
		out = append(out, paint("│")+tui.TruncateToWidth(fgHex(s.pal.dim)+upHint+ansiReset, inner, "…", true)+paint("│"))
	}
	for i := start; i < end; i++ {
		it := st.Items[i]
		active := it.ID == st.Selected
		val := sanitizeTerminalLine(it.Value)
		if it.Submenu {
			val += " ›"
		}
		prefix := "  "
		if active {
			prefix = "› "
		}
		left := prefix + sanitizeTerminalLine(it.Label)
		right := val + " "
		line := pairCols(left, right, inner)
		var row string
		if active {
			row = bgHex(s.pal.selected) + ansiBold + fgHex(s.pal.accent) + tui.TruncateToWidth(line, inner, "…", true) + ansiReset
		} else {
			row = fgHex(s.pal.text) + tui.TruncateToWidth(line, inner, "…", true) + ansiReset
		}
		out = append(out, paint("│")+row+paint("│"))
	}
	if end < len(st.Items) {
		dnHint := fmt.Sprintf("  ↓ %d more", len(st.Items)-end)
		out = append(out, paint("│")+tui.TruncateToWidth(fgHex(s.pal.dim)+dnHint+ansiReset, inner, "…", true)+paint("│"))
	}
	hint := fmt.Sprintf(" ↑↓ navigate · Enter cycle/open · Esc close (%d/%d) ", selIdx+1, max(1, len(st.Items)))
	out = append(out, borderLine(fgHex(s.pal.dim)+hint+ansiReset, "", width, paint, "└", "┘"))
	return out
}

// renderSidebarLocked draws pi-slate's right-hand live session rail with 1/8-block CONTEXT bar,
// SPEED & CACHE sparklines, live turn countdown / last Ns, collapsible MCP/Skills/Prompts sections,
// click-to-inspect details, and image preview shelf.
func (s *session) renderSidebarLocked(width, height int) []string {
	frame := s.buildSidebarFrameLocked(width, height)
	s.lastSidebarFrame = frame
	return frame.lines
}

func compactCount(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return strconv.Itoa(n)
	}
}

var eighths = []string{"", "▏", "▎", "▍", "▌", "▋", "▊", "▉"}

func contextBar(width int, pct float64, known bool, p palette) string {
	if width <= 0 {
		return ""
	}
	if !known || pct <= 0 {
		return fgHex(p.dim) + strings.Repeat("░", width) + ansiReset
	}
	clamped := max(0.0, min(100.0, pct))
	units := int(math.Round((clamped / 100.0) * float64(width*8)))
	if units == 0 {
		units = 1
	}
	full := units / 8
	rem := units % 8
	tone := p.accent
	if clamped >= 85 {
		tone = p.errorCol
	} else if clamped >= 70 {
		tone = p.warning
	}
	var b strings.Builder
	b.WriteString(fgHex(tone))
	b.WriteString(strings.Repeat("█", min(full, width)))
	filled := min(full, width)
	if rem > 0 && filled < width {
		b.WriteString(eighths[rem])
		filled++
	}
	b.WriteString(fgHex(p.dim))
	if filled < width {
		b.WriteString(strings.Repeat("░", width-filled))
	}
	b.WriteString(ansiReset)
	return b.String()
}

func pairCols(left, right string, width int) string {
	lw := tui.VisibleWidth(left)
	rw := tui.VisibleWidth(right)
	if lw+rw+1 > width {
		left = tui.TruncateToWidth(left, max(0, width-rw-1), "…", false)
		lw = tui.VisibleWidth(left)
	}
	gap := max(1, width-lw-rw)
	return left + strings.Repeat(" ", gap) + right
}

func borderLine(left, right string, width int, paint func(string) string, open, close string) string {
	if width <= 0 {
		return ""
	}
	if width == 1 {
		return paint(open)
	}
	if width == 2 {
		return paint(open + close)
	}
	avail := width - 2
	lw := tui.VisibleWidth(left)
	rw := tui.VisibleWidth(right)
	if lw+rw > avail {
		// Prioritize preserving left label up to avail, then right if space remains,
		// always leaving room for closing border glyph.
		if lw >= avail {
			left = tui.TruncateToWidth(left, avail, "", false)
			right = ""
		} else {
			right = tui.TruncateToWidth(right, avail-lw, "", false)
		}
		lw = tui.VisibleWidth(left)
		rw = tui.VisibleWidth(right)
	}
	fill := avail - lw - rw
	if fill < 0 {
		fill = 0
	}
	return paint(open) + left + paint(strings.Repeat("─", fill)) + right + paint(close)
}

func waveProgress(style string, tick, width int) string {
	if tick < 0 {
		tick = 0
	}
	switch style {
	case "dna-helix":
		const (
			columns = 7
			pitch   = 6.0
			k       = (2 * math.Pi) / pitch
			groove  = 0.64 * math.Pi
			cross   = 0.75
			crest   = 0.45
		)
		a := float64(tick%8) * ((2 * math.Pi) / 8.0)
		var b strings.Builder
		for col := range columns {
			lead := k*(float64(col)+0.5) - a
			trail := lead - groove
			lh, ld := math.Cos(lead), -math.Sin(lead)
			th, td := math.Cos(trail), -math.Sin(trail)
			if math.Abs(lh-th) < cross {
				b.WriteRune('╳')
				continue
			}
			h := th
			if ld >= td {
				h = lh
			}
			if h > crest {
				b.WriteRune('▔')
			} else if h < -crest {
				b.WriteRune('▁')
			} else {
				b.WriteByte('\\')
			}
		}
		return b.String()
	case "snake":
		scale := []string{"-", "~", "*", "'", "*", "~", "-", ".", ",", "_", ","}
		w := max(3, min(24, width))
		step := (tick % 1056) / 2
		headCol := (step / 2) % w
		shift := step % len(scale)
		bodyLen := max(2, w-5)
		var b strings.Builder
		b.Grow(w)
		for col := range w {
			d := (((headCol - col) % w) + w) % w
			switch {
			case d > bodyLen:
				b.WriteByte(' ')
			case d == 0:
				b.WriteByte('>')
			case d == 1:
				b.WriteByte('@')
			default:
				b.WriteString(scale[(d-2+shift)%len(scale)])
			}
		}
		return b.String()
	case "cylon-scanner":
		w := max(4, min(12, width))
		inner := w - 2
		period := max(1, 2*(inner-2))
		step := tick % period
		at := step
		if step > inner-2 {
			at = period - step
		}
		return "[" + strings.Repeat(" ", at) + "==" + strings.Repeat(" ", max(0, inner-2-at)) + "]"
	default:
		blocks := []rune("▁▂▃▄▅▆▇█")
		step := tick % 8
		var b strings.Builder
		for x := range 7 {
			idx := int(math.Round(3.5 + 3.5*math.Sin(float64(x-step)*math.Pi/4.0)))
			b.WriteRune(blocks[max(0, min(7, idx))])
		}
		return b.String()
	}
}

// sanitizeTerminalLine replaces tabs with 4 spaces and escapes C0/C1 control bytes
// (including ESC) so untrusted tool output, diffs, and code blocks cannot corrupt the frame.
func sanitizeTerminalLine(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\t':
			b.WriteString("    ")
		case r == '\r':
			continue
		case r < 0x20 || (r >= 0x7f && r <= 0x9f):
			fmt.Fprintf(&b, "\\x%02x", r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// isEmptyToolOnlyAssistantTurn reports whether an AssistantTurn contains no visible
// assistant prose, thinking text, or terminal error (e.g. a tool-call-only turn).
func isEmptyToolOnlyAssistantTurn(turn fe.AssistantTurn) bool {
	if len(turn.TerminalError) > 0 {
		return false
	}
	for _, p := range turn.Parts {
		if p.Markdown != nil && strings.TrimSpace(p.Markdown.Text) != "" {
			return false
		}
		if p.Thinking != nil && (p.Thinking.Hidden || strings.TrimSpace(p.Thinking.Text) != "") {
			return false
		}
	}
	return true
}

// sanitizeMultilineText sanitizes each line of multi-line text while preserving '\n'.
func sanitizeMultilineText(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i, ln := range lines {
		lines[i] = sanitizeTerminalLine(ln)
	}
	return strings.Join(lines, "\n")
}

// sanitizeAllowSGR preserves standard SGR (\x1b[...m) styling sequences while escaping
// all other ESC sequences (OSC, CSI cursor/erase/title, etc.) and C0/C1 control bytes.
func sanitizeAllowSGR(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '\x1b' {
			if i+1 < len(s) && s[i+1] == '[' {
				j := i + 2
				for j < len(s) && ((s[j] >= '0' && s[j] <= '9') || s[j] == ';') {
					j++
				}
				if j < len(s) && s[j] == 'm' {
					b.WriteString(s[i : j+1])
					i = j + 1
					continue
				}
			}
			b.WriteString("\\x1b")
			i++
			continue
		}
		r, sz := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == '\t':
			b.WriteString("    ")
		case r == '\r':
		case r < 0x20 || (r >= 0x7f && r <= 0x9f):
			fmt.Fprintf(&b, "\\x%02x", r)
		default:
			b.WriteRune(r)
		}
		i += sz
	}
	return b.String()
}
