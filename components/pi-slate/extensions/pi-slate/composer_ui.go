package pislate

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
	"github.com/MichaelKinsy/PiG/extensions/sdk/tui"
)

const (
	ComposerShelfLines      = 4
	FocusedThinkingMinWidth = 32
)

func ComposerPaddingX(density string) int {
	if density == "compact" {
		return 2
	}
	return 4
}

// InscribedBorder draws a single horizontal box edge with optional left and right labels.
func InscribedBorder(left, right string, width int, paint func(string) string, open, close string) string {
	if width <= 0 {
		return ""
	}
	if width == 1 {
		return paint(open)
	}
	if width == 2 {
		return paint(open + close)
	}
	leftText := left
	rightText := right
	const corners = 2
	const minFill = 1
	for corners+tui.VisibleWidth(leftText)+tui.VisibleWidth(rightText)+minFill > width && tui.VisibleWidth(rightText) > 0 {
		rightText = tui.TruncateToWidth(rightText, max(0, tui.VisibleWidth(rightText)-1), "", false)
	}
	for corners+tui.VisibleWidth(leftText)+tui.VisibleWidth(rightText)+minFill > width && tui.VisibleWidth(leftText) > 0 {
		leftText = tui.TruncateToWidth(leftText, max(0, tui.VisibleWidth(leftText)-1), "", false)
	}
	fill := max(minFill, width-corners-tui.VisibleWidth(leftText)-tui.VisibleWidth(rightText))
	return paint(open) + leftText + paint(strings.Repeat("─", fill)) + rightText + paint(close)
}

// ComposerStatusContextEdge renders the top border with working animation/status,
// overflow count, context resources, and optional PID.
func ComposerStatusContextEdge(resources string, width int, paint func(string) string, hiddenLines int, status string, rightSuffix string) string {
	if width <= 0 {
		return ""
	}
	if width == 1 {
		return paint("┌")
	}
	if width == 2 {
		return paint("┌┐")
	}
	innerWidth := width - 2
	more := ""
	if hiddenLines > 0 {
		more = paint(fmt.Sprintf(" ↑ %d more ", hiddenLines))
	}
	const minFill = 1
	prefix := paint("── ")
	suffix := ""
	if rightSuffix != "" {
		suffix = " " + rightSuffix + " "
	}
	statusReserve := 0
	if status != "" {
		statusReserve = 5
	}
	if tui.VisibleWidth(suffix)+minFill+statusReserve > innerWidth {
		suffix = ""
	}
	suffixWidth := tui.VisibleWidth(suffix)
	leftBudget := innerWidth - minFill - suffixWidth
	left := ""
	if status != "" {
		bodyBudget := max(0, leftBudget-tui.VisibleWidth(prefix)-1)
		body := tui.TruncateToWidth(status, bodyBudget, "", false)
		left = tui.TruncateToWidth(prefix+body+" ", leftBudget, "", false)
		if more != "" && tui.VisibleWidth(left)+tui.VisibleWidth(more) <= leftBudget {
			left += more
		}
	} else {
		left = tui.TruncateToWidth(more, leftBudget, "", false)
	}
	right := ""
	if resources != "" {
		right = tui.TruncateToWidth(" "+resources+" ", max(0, leftBudget-tui.VisibleWidth(left)), "", false)
	}
	fill := max(minFill, innerWidth-tui.VisibleWidth(left)-tui.VisibleWidth(right)-suffixWidth)
	return paint("┌") + left + paint(strings.Repeat("─", fill)) + right + suffix + paint("┐")
}

type ComposerLabelsInput struct {
	Project  string
	Branch   string
	Model    string
	Thinking string
	Tokens   string
	Footer   string // "standard" | "minimal"
	Focused  bool
}

func ComposerLabels(in ComposerLabelsInput, theme sdk.UITheme, width int) (string, string) {
	vis := FooterVisibility(width)
	if in.Focused {
		vis.ShowThinking = width >= FocusedThinkingMinWidth
	}
	proj := theme.Fg("accent", in.Project)
	branch := ""
	if vis.ShowBranch && in.Branch != "" {
		branch = theme.Fg("muted", " / "+in.Branch)
	}
	left := " " + proj + branch + " "
	if in.Footer == "minimal" {
		return left, ""
	}
	var parts []string
	if vis.ShowTokens && in.Tokens != "" {
		parts = append(parts, theme.Fg("muted", in.Tokens))
	}
	if vis.ShowModel && in.Model != "" {
		parts = append(parts, theme.Fg("muted", in.Model))
	}
	if vis.ShowThinking && in.Thinking != "" {
		parts = append(parts, theme.Fg("dim", in.Thinking))
	}
	if len(parts) == 0 {
		return left, ""
	}
	sep := theme.Fg("muted", " · ")
	return left, " " + strings.Join(parts, sep) + " "
}

// FrameRow wraps an interior line with │ left/right box borders.
func FrameRow(body string, width int, paint func(string) string) string {
	if width <= 0 {
		return ""
	}
	if width == 1 {
		return paint("│")
	}
	inner := max(0, width-2)
	text := body
	if tui.VisibleWidth(text) > inner {
		text = tui.TruncateToWidth(text, inner, "", false)
	}
	gap := max(0, inner-tui.VisibleWidth(text))
	return paint("│") + text + strings.Repeat(" ", gap) + paint("│")
}

type ComposerSnapshot struct {
	Project           string
	Branch            string
	Model             string
	Thinking          string
	ContextResources  string
	ContextTokens     string
	Footer            string
	Density           string
	Progress          string
	ShowPID           bool
	EffortBorderColor bool
	Focused           bool
	Working           bool
	WaveStartedAt     time.Time
	Theme             sdk.UITheme
	ComposerKeys      ComposerSelectionKeys
}

// ComposerSelectionKeys holds the active keybindings for composer-scoped actions.
type ComposerSelectionKeys struct {
	Configured bool
	Clear      []string
	Copy       []string
	SelectAll  []string
}

// DefaultComposerSelectionKeys returns upstream pi-slate 0.4.3's default composer keys
// (clear is unbound by default; Esc is left to PiG).
func DefaultComposerSelectionKeys() ComposerSelectionKeys {
	return ComposerSelectionKeys{
		Clear:     nil,
		Copy:      []string{"ctrl+c", "super+c", "ctrl+shift+c"},
		SelectAll: []string{"ctrl+a", "super+a", "ctrl+shift+a"},
	}
}

// IsComposerShortcutAction reports whether id is one of the composer-scoped shortcut actions.
func IsComposerShortcutAction(id string) bool {
	switch id {
	case "clear-prompt", "copy-prompt", "select-all":
		return true
	default:
		return false
	}
}

// EffectiveShortcutKeys returns the active chords for a shortcut action: explicit config
// string, empty slice when explicitly disabled (`false`/`"none"`/`""`), or for composer
// actions the upstream defaults minus any chords explicitly bound to another action.
func EffectiveShortcutKeys(shortcuts map[string]any, id string) []string {
	if shortcuts != nil {
		if raw, exists := shortcuts[id]; exists {
			switch v := raw.(type) {
			case bool:
				if !v {
					return nil
				}
			case string:
				norm := strings.ToLower(strings.TrimSpace(v))
				if norm == "" || norm == "none" {
					return nil
				}
				return []string{norm}
			}
		}
	}
	defs := DefaultComposerSelectionKeys()
	var defaults []string
	switch id {
	case "clear-prompt":
		defaults = defs.Clear
	case "copy-prompt":
		defaults = defs.Copy
	case "select-all":
		defaults = defs.SelectAll
	default:
		return nil
	}
	if len(defaults) == 0 {
		return nil
	}
	explicit := make(map[string]bool)
	for other, raw := range shortcuts {
		if other == id {
			continue
		}
		if s, ok := raw.(string); ok {
			norm := strings.ToLower(strings.TrimSpace(s))
			if norm != "" && norm != "none" {
				explicit[norm] = true
			}
		}
	}
	out := make([]string, 0, len(defaults))
	for _, k := range defaults {
		if !explicit[k] {
			out = append(out, k)
		}
	}
	return out
}

// EffectiveComposerKeys builds the active composer shortcut set from pi-slate.json shortcuts.
func EffectiveComposerKeys(shortcuts map[string]any) ComposerSelectionKeys {
	return ComposerSelectionKeys{
		Configured: true,
		Clear:      EffectiveShortcutKeys(shortcuts, "clear-prompt"),
		Copy:       EffectiveShortcutKeys(shortcuts, "copy-prompt"),
		SelectAll:  EffectiveShortcutKeys(shortcuts, "select-all"),
	}
}

func matchesAnyKey(data string, keys []string) bool {
	for _, k := range keys {
		if k != "" && tui.MatchesKey(data, k) {
			return true
		}
	}
	return false
}

const (
	fakeCursorStart = "\x1b_pi:fc\x07"
	fakeCursorEnd   = "\x1b_pi:/fc\x07"
)

// PaintSelectedContent strips Pi's fake-cursor APC markers before applying reverse-video
// selection so a mid-line caret does not terminate the select-all highlight early.
func PaintSelectedContent(line string) string {
	clean := strings.ReplaceAll(strings.ReplaceAll(line, fakeCursorStart, ""), fakeCursorEnd, "")
	return "\x1b[7m" + clean + "\x1b[27m"
}

// SlateComposer wraps PiG's stock sdk.Editor to draw Slate's bordered composer chrome,
// inscribed project/branch/model/thinking/context edges, embedded progress animation,
// and configurable composer shortcuts (select-all, copy-prompt, clear-prompt).
type SlateComposer struct {
	*sdk.Editor
	mu              sync.Mutex
	snapshot        func() ComposerSnapshot
	copyFn          func(string)
	selectionActive bool
	workingStatus   *sdk.EditorStatus
}

func NewSlateComposer(base *sdk.Editor, snapshot func() ComposerSnapshot, copyFn func(string)) *SlateComposer {
	return &SlateComposer{
		Editor:   base,
		snapshot: snapshot,
		copyFn:   copyFn,
	}
}

// EmbedWorkingStatus tells PiG's host to let Slate render working status in its top border.
func (c *SlateComposer) EmbedWorkingStatus() bool { return true }

// NativeAutocomplete tells PiG's host to keep its native `/` and `@` autocomplete popups
// while SlateComposer wraps the editor.
func (c *SlateComposer) NativeAutocomplete() bool { return true }

var _ sdk.EditorNativeAutocomplete = (*SlateComposer)(nil)

// SetWorkingStatusIndicator receives host working/retry/compaction status updates.
func (c *SlateComposer) SetWorkingStatusIndicator(status *sdk.EditorStatus) {
	c.mu.Lock()
	c.workingStatus = status
	c.mu.Unlock()
}

func (c *SlateComposer) activeKeys() ComposerSelectionKeys {
	if c.snapshot != nil {
		snap := c.snapshot()
		if snap.ComposerKeys.Configured || snap.ComposerKeys.Clear != nil || snap.ComposerKeys.Copy != nil || snap.ComposerKeys.SelectAll != nil {
			return snap.ComposerKeys
		}
	}
	return DefaultComposerSelectionKeys()
}

func (c *SlateComposer) HandleInput(data string) error {
	if tui.IsKeyRelease(data) {
		return nil
	}
	keys := c.activeKeys()
	c.mu.Lock()
	sel := c.selectionActive
	c.mu.Unlock()

	switch {
	case matchesAnyKey(data, keys.Clear):
		txt, err := c.Editor.GetText()
		if err == nil && txt != "" {
			c.mu.Lock()
			c.selectionActive = false
			c.mu.Unlock()
			return c.Editor.SetText("")
		}
	case matchesAnyKey(data, keys.SelectAll):
		txt, err := c.Editor.GetText()
		if err == nil && txt != "" {
			c.mu.Lock()
			c.selectionActive = true
			c.mu.Unlock()
			return nil
		}
	case matchesAnyKey(data, keys.Copy):
		txt, err := c.Editor.GetExpandedText()
		if err != nil {
			txt, _ = c.Editor.GetText()
		}
		if txt != "" {
			c.mu.Lock()
			c.selectionActive = false
			c.mu.Unlock()
			if c.copyFn != nil {
				c.copyFn(txt)
			}
			return nil
		}
	case tui.MatchesKey(data, tui.Key.Backspace) || tui.MatchesKey(data, tui.Key.Delete):
		if sel {
			c.mu.Lock()
			c.selectionActive = false
			c.mu.Unlock()
			return c.Editor.SetText("")
		}
	default:
		// Leave Esc and all other keys to PiG; just collapse any active select-all highlight.
		if sel {
			c.mu.Lock()
			c.selectionActive = false
			c.mu.Unlock()
		}
	}
	return c.Editor.HandleInput(data)
}

func (c *SlateComposer) HandleMouse(event sdk.EditorMouseEvent) error {
	return c.Editor.HandleMouse(event)
}

func (c *SlateComposer) Render(width int) ([]string, error) {
	if width <= 0 {
		return nil, nil
	}
	snap := c.snapshot()
	padX := ComposerPaddingX(snap.Density)
	innerW := max(1, width-2)
	raw, err := c.Editor.Render(innerW)
	if err != nil {
		return nil, err
	}

	paint := func(s string) string { return snap.Theme.Fg("border", s) }
	if snap.EffortBorderColor {
		paint = snap.Theme.GetThinkingBorderColor(snap.Thinking)
	}

	// Extract interior lines from base editor render (strip top/bottom stock rules).
	var body []string
	var autocomplete []string
	if len(raw) >= 2 {
		bottomIdx := len(raw) - 1
		for i := len(raw) - 1; i >= 1; i-- {
			plain := strings.TrimSpace(tui.StripTerminalSequences(raw[i]))
			if strings.HasPrefix(plain, "─") || strings.HasPrefix(plain, "└") || strings.HasPrefix(plain, "╰") {
				bottomIdx = i
				break
			}
		}
		body = raw[1:bottomIdx]
		if bottomIdx+1 < len(raw) {
			autocomplete = raw[bottomIdx+1:]
		}
	} else {
		body = raw
	}

	c.mu.Lock()
	sel := c.selectionActive
	ws := c.workingStatus
	c.mu.Unlock()

	// Top border with animated working indicator or status, context resources, optional PID.
	statusStr := ""
	if snap.Working && !snap.WaveStartedAt.IsZero() {
		tick := int(time.Since(snap.WaveStartedAt).Milliseconds() / WaveStepMs)
		statusStr = snap.Theme.Fg("accent", ProgressFrame(snap.Progress, tick, max(7, width/3)))
	} else if ws != nil && ws.Message != "" {
		statusStr = snap.Theme.Italic(snap.Theme.Fg("accent", ws.Message))
	}

	pidLabel := ""
	if snap.ShowPID {
		pidLabel = snap.Theme.Fg("dim", fmt.Sprintf("PID-%d", os.Getpid()))
	}
	resourcesStyled := ""
	if snap.ContextResources != "" {
		parts := strings.Split(snap.ContextResources, " · ")
		for i, p := range parts {
			parts[i] = snap.Theme.Fg("dim", p)
		}
		resourcesStyled = strings.Join(parts, snap.Theme.Fg("dim", " · "))
	}

	topBorder := ComposerStatusContextEdge(resourcesStyled, width, paint, 0, statusStr, pidLabel)

	leftLbl, rightLbl := ComposerLabels(ComposerLabelsInput{
		Project:  snap.Project,
		Branch:   snap.Branch,
		Model:    snap.Model,
		Thinking: snap.Thinking,
		Tokens:   snap.ContextTokens,
		Footer:   snap.Footer,
		Focused:  snap.Focused,
	}, snap.Theme, width)
	bottomBorder := InscribedBorder(leftLbl, rightLbl, width, paint, "└", "┘")

	out := make([]string, 0, max(ComposerShelfLines, len(body)+2)+len(autocomplete))
	out = append(out, topBorder)

	promptLead := padX >= 4
	for i, line := range body {
		rowBody := line
		if sel {
			rowBody = PaintSelectedContent(rowBody)
		}
		if promptLead && i == 0 {
			prefix := " › "
			avail := max(0, width-2-tui.VisibleWidth(prefix))
			trimmed := strings.TrimPrefix(rowBody, " ")
			if tui.VisibleWidth(trimmed) > avail {
				trimmed = tui.TruncateToWidth(trimmed, avail, "", false)
			}
			gap := max(0, avail-tui.VisibleWidth(trimmed))
			out = append(out, paint("│")+prefix+trimmed+strings.Repeat(" ", gap)+paint("│"))
		} else {
			out = append(out, FrameRow(rowBody, width, paint))
		}
	}
	for len(out)+1 < ComposerShelfLines {
		out = append(out, FrameRow("", width, paint))
	}
	out = append(out, bottomBorder)
	out = append(out, autocomplete...)
	return out, nil
}

// --- Diagnostics & Modals (port of diagnostics.ts + theme-selector.ts + sidebar-inspector.ts) ---

type DiagnosticEntry struct {
	Feature string
	State   string // "active" | "fallback"
	Detail  string
}

type Diagnostics struct {
	mu      sync.Mutex
	entries map[string]DiagnosticEntry
}

func NewDiagnostics() *Diagnostics {
	return &Diagnostics{entries: make(map[string]DiagnosticEntry)}
}

func (d *Diagnostics) Reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	clear(d.entries)
}

func (d *Diagnostics) Set(feature, state, detail string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.entries[feature] = DiagnosticEntry{Feature: feature, State: state, Detail: detail}
}

func (d *Diagnostics) Report(piVersion string, surfaces []string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	keys := make([]string, 0, len(d.entries))
	for k := range d.entries {
		keys = append(keys, k)
	}
	// Deterministic sorted output
	for i := 0; i < len(keys); i++ {
		for j := i + 1; j < len(keys); j++ {
			if keys[j] < keys[i] {
				keys[i], keys[j] = keys[j], keys[i]
			}
		}
	}
	surfStr := "none"
	if len(surfaces) > 0 {
		surfStr = strings.Join(surfaces, ", ")
	}
	lines := []string{
		fmt.Sprintf("Slate %s · Pi %s (PiG Go port)", SlateVersion, piVersion),
		"Selected surfaces: " + surfStr,
		"",
		"Optional presentation features (not MCP/server health):",
	}
	if len(keys) == 0 {
		lines = append(lines, "No optional integrations selected or probed.")
	} else {
		for _, k := range keys {
			e := d.entries[k]
			lines = append(lines, fmt.Sprintf("%s: %s — %s", e.Feature, e.State, e.Detail))
		}
	}
	lines = append(lines,
		"",
		"Fallbacks preserve native behavior; no preferences are changed. /reload retries failed adapters.",
		"MCP is configuration-only in Slate. Use /mcp for validation and live connection status.",
	)
	return strings.Join(lines, "\n")
}

// --- Read-only Modal Inspector (port of sidebar-inspector.ts) ---

type TextInspectorComponent struct {
	title  string
	lines  []string
	offset int
	theme  func() sdk.UITheme
}

func NewTextInspector(title, body string, theme func() sdk.UITheme) *TextInspectorComponent {
	return &TextInspectorComponent{
		title: title,
		lines: strings.Split(body, "\n"),
		theme: theme,
	}
}

func (t *TextInspectorComponent) Render(width int) []string {
	if width <= 4 {
		return nil
	}
	th := t.theme()
	paint := func(s string) string { return th.Fg("border", s) }
	inner := width - 4
	out := []string{
		InscribedBorder(" "+th.Bold(th.Fg("accent", t.title))+" ", " "+th.Fg("dim", "Esc close · ↑↓ scroll")+" ", width, paint, "┌", "┐"),
	}
	maxVisible := 22
	if t.offset > max(0, len(t.lines)-maxVisible) {
		t.offset = max(0, len(t.lines)-maxVisible)
	}
	end := min(len(t.lines), t.offset+maxVisible)
	for _, ln := range t.lines[t.offset:end] {
		row := " " + tui.TruncateToWidth(ln, inner, "…", false)
		out = append(out, FrameRow(row, width, paint))
	}
	out = append(out, InscribedBorder("", "", width, paint, "└", "┘"))
	return out
}

func (t *TextInspectorComponent) HandleInput(data string) (sdk.RemoteComponentResult, error) {
	if tui.IsKeyRelease(data) {
		return sdk.RemoteComponentResult{}, nil
	}
	switch {
	case tui.MatchesKey(data, tui.Key.Escape), tui.MatchesKey(data, tui.Key.Ctrl("c")), tui.MatchesKey(data, tui.Key.Enter), data == "q", data == "Q":
		return sdk.RemoteComponentResult{Done: true}, nil
	case tui.MatchesKey(data, tui.Key.Up), data == "k":
		if t.offset > 0 {
			t.offset--
		}
	case tui.MatchesKey(data, tui.Key.Down), data == "j":
		if t.offset+1 < len(t.lines) {
			t.offset++
		}
	case tui.MatchesKey(data, tui.Key.PageUp):
		t.offset = max(0, t.offset-10)
	case tui.MatchesKey(data, tui.Key.PageDown):
		t.offset = min(max(0, len(t.lines)-1), t.offset+10)
	}
	return sdk.RemoteComponentResult{}, nil
}

// --- Interactive 2-Column Theme Picker with Live Preview (port of theme-selector.ts) ---

type ThemePickerComponent struct {
	choices  []ThemeChoice
	selected int
	variants []int
	right    bool
	errMsg   string
	theme    func() sdk.UITheme
	preview  func(name string) string
}

func NewThemePicker(initial string, theme func() sdk.UITheme, preview func(name string) string) *ThemePickerComponent {
	choices := SlateThemeChoices(initial)
	variants := make([]int, len(choices))
	selected := 0
	for i, c := range choices {
		for j, v := range c.Variants {
			if v.Name == initial {
				selected = i
				variants[i] = j
			}
		}
	}
	return &ThemePickerComponent{
		choices:  choices,
		selected: selected,
		variants: variants,
		theme:    theme,
		preview:  preview,
	}
}

func (p *ThemePickerComponent) currentVariant() *ThemeVariant {
	if p.selected < 0 || p.selected >= len(p.choices) {
		return nil
	}
	vs := p.choices[p.selected].Variants
	idx := p.variants[p.selected]
	if idx < 0 || idx >= len(vs) {
		return nil
	}
	return &vs[idx]
}

func (p *ThemePickerComponent) Render(width int) []string {
	if width < 16 {
		return nil
	}
	th := p.theme()
	cur := p.choices[p.selected]
	title := cur.Label
	if cur.Family != "" {
		title = cur.Family + " " + cur.Label
	}
	// Tiny-terminal compact fallback matching theme-selector.ts.
	if width < 48 {
		v := p.currentVariant()
		vLabel := ""
		if v != nil {
			vLabel = v.Label
		}
		lines := []string{
			tui.TruncateToWidth(th.Fg("muted", "Slate themes"), width, "…", true),
			tui.TruncateToWidth(th.Bold(th.Fg("accent", title))+" · "+vLabel, width, "…", true),
		}
		if p.errMsg != "" {
			lines = append(lines, tui.TruncateToWidth(th.Fg("error", p.errMsg), width, "…", true))
		}
		lines = append(lines, tui.TruncateToWidth(th.Fg("dim", "↑↓ Theme · → Palette · Enter Apply · Esc Cancel"), width, "…", true))
		return lines
	}
	paint := func(s string) string { return th.Fg("border", s) }
	inner := width - 4
	leftW := (inner - 3) * 48 / 100
	if leftW < 18 {
		leftW = 18
	}
	rightW := max(12, inner-3-leftW)
	const bodyRows = 15

	// Build sectioned left rows matching theme-selector.ts + panel-focus.ts.
	type leftEntry struct {
		section string
		idx     int // -1 for section header
	}
	var entries []leftEntry
	lastSec := ""
	selectedRow := 0
	for i, c := range p.choices {
		if c.Section != "" && c.Section != lastSec {
			entries = append(entries, leftEntry{section: c.Section, idx: -1})
			lastSec = c.Section
		}
		if i == p.selected {
			selectedRow = len(entries)
		}
		entries = append(entries, leftEntry{idx: i})
	}
	leftSlots := bodyRows - 1
	lStart := max(0, min(selectedRow-leftSlots/2, len(entries)-leftSlots))
	lEnd := min(len(entries), lStart+leftSlots)
	leftLines := make([]string, 0, bodyRows)
	leftHdr := fmt.Sprintf("Themes %d/%d", p.selected+1, len(p.choices))
	leftLines = append(leftLines, tui.TruncateToWidth(th.Fg("muted", leftHdr), leftW, "…", true))
	showValues := leftW >= 36
	const valW = 16
	for i := lStart; i < lEnd; i++ {
		e := entries[i]
		if e.idx < 0 {
			leftLines = append(leftLines, tui.TruncateToWidth(th.Fg("muted", "── "+e.section), leftW, "…", true))
			continue
		}
		c := p.choices[e.idx]
		sel := e.idx == p.selected
		marker := "  "
		if sel {
			marker = "› "
		}
		val := "—"
		if vi := p.variants[e.idx]; vi >= 0 && vi < len(c.Variants) {
			val = c.Variants[vi].Label
		}
		rowText := c.Label
		if showValues {
			avail := max(4, leftW-2-valW-1)
			lblFit := tui.TruncateToWidth(c.Label, avail, "…", false)
			valFit := tui.TruncateToWidth(val, valW, "…", false)
			gap := max(1, leftW-2-tui.VisibleWidth(lblFit)-tui.VisibleWidth(valFit))
			valStyled := valFit
			if !sel {
				valStyled = th.Fg("muted", valFit)
			}
			rowText = lblFit + strings.Repeat(" ", gap) + valStyled
		}
		cell := tui.TruncateToWidth(marker+rowText, leftW, "…", true)
		if sel && !p.right {
			cell = th.Bold(th.Fg("text", cell))
		} else if sel {
			cell = th.Fg("text", cell)
		}
		leftLines = append(leftLines, cell)
	}
	for len(leftLines) < bodyRows {
		leftLines = append(leftLines, strings.Repeat(" ", leftW))
	}

	// Build right pane: title, blank line, "Palettes N/M", variant rows.
	rightLines := make([]string, 0, bodyRows)
	rightLines = append(rightLines, tui.TruncateToWidth(th.Bold(th.Fg("accent", title)), rightW, "…", true))
	rightLines = append(rightLines, strings.Repeat(" ", rightW))
	vIdx := p.variants[p.selected]
	rightLines = append(rightLines, tui.TruncateToWidth(th.Fg("muted", fmt.Sprintf("Palettes %d/%d", vIdx+1, len(cur.Variants))), rightW, "…", true))
	vSlots := bodyRows - 3
	vStart := max(0, min(vIdx-vSlots/2, len(cur.Variants)-vSlots))
	vEnd := min(len(cur.Variants), vStart+vSlots)
	for vi := vStart; vi < vEnd; vi++ {
		v := cur.Variants[vi]
		sel := vi == vIdx
		swatch := th.Fg("muted", "▒▒▒▒")
		if v.Color != "" {
			swatch = AnsiColor(v.Color, false) + "████" + ansiReset
		}
		marker := "  "
		if sel {
			marker = "› "
		}
		lbl := v.Label
		if sel && p.right {
			lbl = th.Bold(th.Fg("text", lbl))
		} else if sel {
			lbl = th.Fg("dim", lbl)
		}
		cell := marker + swatch + " " + lbl
		if v.Color != "" && rightW >= 32 {
			hexStr := th.Fg("dim", v.Color)
			gap := max(1, rightW-tui.VisibleWidth(cell)-tui.VisibleWidth(hexStr))
			cell += strings.Repeat(" ", gap) + hexStr
		}
		rightLines = append(rightLines, tui.TruncateToWidth(cell, rightW, "…", true))
	}
	for len(rightLines) < bodyRows {
		rightLines = append(rightLines, strings.Repeat(" ", rightW))
	}

	hint := " ↑↓  Move    →  Palettes    Esc  Close"
	if p.right {
		hint = " ↑↓  Move    Enter  Save    ←  Back"
	}
	footerMsg := ""
	if p.errMsg != "" {
		footerMsg = th.Fg("error", "✕ "+p.errMsg)
	}

	frameRow := func(content string) string {
		return paint("│ ") + tui.TruncateToWidth(content, inner, "…", true) + paint(" │")
	}
	out := make([]string, 0, bodyRows+7)
	out = append(out, paint("╭"+strings.Repeat("─", width-2)+"╮"))
	out = append(out, frameRow(th.Bold("Slate themes")))
	out = append(out, frameRow(""))
	for r := range bodyRows {
		out = append(out, frameRow(leftLines[r]+paint(" │ ")+rightLines[r]))
	}
	out = append(out, frameRow(""))
	out = append(out, frameRow(th.Fg("dim", hint)))
	out = append(out, frameRow(footerMsg))
	out = append(out, paint("╰"+strings.Repeat("─", width-2)+"╯"))
	return out
}

func (p *ThemePickerComponent) HandleInput(data string) (sdk.RemoteComponentResult, error) {
	if tui.IsKeyRelease(data) {
		return sdk.RemoteComponentResult{}, nil
	}
	switch {
	case tui.MatchesKey(data, tui.Key.Escape), tui.MatchesKey(data, tui.Key.Ctrl("c")):
		if p.right {
			p.right = false
			return sdk.RemoteComponentResult{}, nil
		}
		return sdk.RemoteComponentResult{Done: true, Value: ""}, nil
	case tui.MatchesKey(data, tui.Key.Left), data == "h":
		p.right = false
	case tui.MatchesKey(data, tui.Key.Right), data == "l", tui.MatchesKey(data, tui.Key.Tab):
		if len(p.choices[p.selected].Variants) > 1 {
			p.right = !p.right || tui.MatchesKey(data, tui.Key.Right) || data == "l"
		}
	case tui.MatchesKey(data, tui.Key.Up), data == "k":
		if !p.right {
			p.selected = (p.selected - 1 + len(p.choices)) % len(p.choices)
		} else {
			vs := p.choices[p.selected].Variants
			if len(vs) > 1 {
				p.variants[p.selected] = (p.variants[p.selected] - 1 + len(vs)) % len(vs)
			}
		}
		if v := p.currentVariant(); v != nil && p.preview != nil {
			p.errMsg = p.preview(v.Name)
		}
	case tui.MatchesKey(data, tui.Key.Down), data == "j":
		if !p.right {
			p.selected = (p.selected + 1) % len(p.choices)
		} else {
			vs := p.choices[p.selected].Variants
			if len(vs) > 1 {
				p.variants[p.selected] = (p.variants[p.selected] + 1) % len(vs)
			}
		}
		if v := p.currentVariant(); v != nil && p.preview != nil {
			p.errMsg = p.preview(v.Name)
		}
	case tui.MatchesKey(data, tui.Key.Enter):
		if !p.right && len(p.choices[p.selected].Variants) > 1 {
			p.right = true
			return sdk.RemoteComponentResult{}, nil
		}
		if v := p.currentVariant(); v != nil && p.errMsg == "" {
			return sdk.RemoteComponentResult{Done: true, Value: v.Name}, nil
		}
	}
	return sdk.RemoteComponentResult{}, nil
}

// --- Prompt Template Picker Overlay (port of prompts.ts) ---

type PromptItem struct {
	Name        string
	Description string
	Content     string
}

type PromptPickerComponent struct {
	items    []PromptItem
	filtered []PromptItem
	query    string
	selected int
	theme    func() sdk.UITheme
}

func NewPromptPicker(items []PromptItem, theme func() sdk.UITheme) *PromptPickerComponent {
	p := &PromptPickerComponent{items: items, theme: theme}
	p.applyFilter()
	return p
}

func (p *PromptPickerComponent) applyFilter() {
	q := strings.ToLower(strings.TrimSpace(p.query))
	p.filtered = p.filtered[:0]
	for _, it := range p.items {
		if q == "" || strings.Contains(strings.ToLower(it.Name), q) || strings.Contains(strings.ToLower(it.Description), q) {
			p.filtered = append(p.filtered, it)
		}
	}
	if p.selected >= len(p.filtered) {
		p.selected = max(0, len(p.filtered)-1)
	}
}

func (p *PromptPickerComponent) Render(width int) []string {
	if width < 16 {
		return nil
	}
	th := p.theme()
	paint := func(s string) string { return th.Fg("border", s) }
	out := []string{
		InscribedBorder(" "+th.Bold(th.Fg("accent", "Prompts"))+" ", " "+th.Fg("dim", fmt.Sprintf("%d/%d", len(p.filtered), len(p.items)))+" ", width, paint, "┌", "┐"),
		FrameRow(" "+th.Fg("muted", "Filter: ")+p.query+th.Fg("accent", "▏"), width, paint),
	}
	maxVisible := 12
	if len(p.filtered) == 0 {
		out = append(out, FrameRow(" "+th.Fg("dim", "No matching prompt templates"), width, paint))
	} else {
		start := 0
		if p.selected >= maxVisible {
			start = p.selected - maxVisible + 1
		}
		end := min(len(p.filtered), start+maxVisible)
		for i := start; i < end; i++ {
			it := p.filtered[i]
			prefix := "  "
			name := it.Name
			if i == p.selected {
				prefix = "› "
				name = th.Bold(th.Fg("accent", it.Name))
			} else {
				name = th.Fg("text", it.Name)
			}
			desc := ""
			if it.Description != "" {
				desc = "  " + th.Fg("dim", it.Description)
			}
			out = append(out, FrameRow(" "+prefix+name+desc, width, paint))
		}
	}
	out = append(out, InscribedBorder(" "+th.Fg("dim", "↑↓ Select · Enter Insert · Esc Close")+" ", "", width, paint, "└", "┘"))
	return out
}

func (p *PromptPickerComponent) HandleInput(data string) (sdk.RemoteComponentResult, error) {
	if tui.IsKeyRelease(data) {
		return sdk.RemoteComponentResult{}, nil
	}
	switch {
	case tui.MatchesKey(data, tui.Key.Escape), tui.MatchesKey(data, tui.Key.Ctrl("c")):
		return sdk.RemoteComponentResult{Done: true, Value: ""}, nil
	case tui.MatchesKey(data, tui.Key.Up):
		if len(p.filtered) > 0 {
			p.selected = (p.selected - 1 + len(p.filtered)) % len(p.filtered)
		}
	case tui.MatchesKey(data, tui.Key.Down):
		if len(p.filtered) > 0 {
			p.selected = (p.selected + 1) % len(p.filtered)
		}
	case tui.MatchesKey(data, tui.Key.Enter):
		if p.selected >= 0 && p.selected < len(p.filtered) {
			return sdk.RemoteComponentResult{Done: true, Value: p.filtered[p.selected].Content}, nil
		}
		return sdk.RemoteComponentResult{Done: true, Value: ""}, nil
	case tui.MatchesKey(data, tui.Key.Backspace):
		rs := []rune(p.query)
		if len(rs) > 0 {
			p.query = string(rs[:len(rs)-1])
			p.applyFilter()
		}
	default:
		if ch, ok := tui.DecodePrintableKey(data); ok {
			p.query += ch
			p.applyFilter()
		} else if len(data) == 1 && data[0] >= 0x20 && data[0] < 0x7f {
			p.query += data
			p.applyFilter()
		}
	}
	return sdk.RemoteComponentResult{}, nil
}

// --- Sidebar Telemetry & Dashboard Overlay (port of sidebar-data.ts + perf-stats.ts + sidebar.ts) ---

type SidebarSnapshot struct {
	SessionID     string
	SessionName   string
	CWD           string
	Model         string
	Thinking      string
	Tokens        *float64
	Percent       *float64
	ContextWindow *float64
	Estimated     bool
	Turns         int
	Messages      int
	InputTokens   float64
	OutputTokens  float64
	CacheRead     float64
	CacheWrite    float64
	Cost          float64
	HasUsage      bool
	LastTurnMs    *int64
	StartedAt     time.Time
	Skills        []string
	Prompts       []string
	MCPServers    []string
}

func FormatSidebarDashboard(s SidebarSnapshot) string {
	idShort := s.SessionID
	if len(idShort) > 8 {
		idShort = idShort[:8]
	}
	if idShort == "" {
		idShort = "—"
	}
	wallMs := time.Since(s.StartedAt).Milliseconds()
	lines := []string{
		fmt.Sprintf("Session %s · PID %d", idShort, os.Getpid()),
		fmt.Sprintf("Title: %s", nonEmptyOr(s.SessionName, "—")),
		fmt.Sprintf("Model: %s · %s", nonEmptyOr(s.Model, "no model"), nonEmptyOr(s.Thinking, "—")),
		fmt.Sprintf("Context: %s / %s (%s)", FormatCompactTokenCount(s.Tokens), FormatCompactTokenCount(s.ContextWindow), FormatPercent(s.Percent)),
		fmt.Sprintf("Wall time: %s · Last turn: %s", SidebarDuration(&wallMs), SidebarDuration(s.LastTurnMs)),
		fmt.Sprintf("Turns: %d · Messages: %d", s.Turns, s.Messages),
	}
	if s.HasUsage {
		in := s.InputTokens + s.CacheRead + s.CacheWrite
		out := s.OutputTokens
		tot := in + out
		hit := "—"
		if in > 0 {
			hit = fmt.Sprintf("%.1f%%", (s.CacheRead/in)*100)
		}
		lines = append(lines,
			"",
			"Active-branch usage:",
			fmt.Sprintf("  Input: %s · Output: %s · Total: %s", FormatCompactTokenCount(&in), FormatCompactTokenCount(&out), FormatCompactTokenCount(&tot)),
			fmt.Sprintf("  Cache read: %s · Cache write: %s · Hit: %s", FormatCompactTokenCount(&s.CacheRead), FormatCompactTokenCount(&s.CacheWrite), hit),
			fmt.Sprintf("  Cost: %s", SidebarCost(&s.Cost)),
		)
	}
	lines = append(lines,
		"",
		fmt.Sprintf("MCP Servers (%d): %s", len(s.MCPServers), listOrNone(s.MCPServers)),
		fmt.Sprintf("Skills (%d): %s", len(s.Skills), listOrNone(s.Skills)),
		fmt.Sprintf("Prompts (%d): %s", len(s.Prompts), listOrNone(s.Prompts)),
		"",
		"Workspace: "+CompactPath(s.CWD, os.Getenv("HOME")),
	)
	return strings.Join(lines, "\n")
}

func nonEmptyOr(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

func listOrNone(items []string) string {
	if len(items) == 0 {
		return "none"
	}
	if len(items) > 8 {
		return strings.Join(items[:8], ", ") + fmt.Sprintf(" (+%d more)", len(items)-8)
	}
	return strings.Join(items, ", ")
}

// ComputeBranchStats summarizes turns, messages, and token usage across branch entries.
func ComputeBranchStats(entries []sdk.BranchEntry) (turns, messages int, inTok, outTok, cacheRead, cacheWrite, cost float64, hasUsage bool) {
	seen := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if entry.ID != "" {
			if _, ok := seen[entry.ID]; ok {
				continue
			}
			seen[entry.ID] = struct{}{}
		}
		if entry.Type != "message" {
			continue
		}
		if entry.Role == "user" {
			turns++
			messages++
		} else if entry.Role == "assistant" {
			messages++
		}
		if entry.Usage != nil {
			hasUsage = true
			if entry.Usage.Input > 0 {
				inTok += float64(entry.Usage.Input)
			}
			if entry.Usage.Output > 0 {
				outTok += float64(entry.Usage.Output)
			}
			if entry.Usage.CacheRead > 0 {
				cacheRead += float64(entry.Usage.CacheRead)
			}
			if entry.Usage.CacheWrite > 0 {
				cacheWrite += float64(entry.Usage.CacheWrite)
			}
		}
	}
	return
}

// ReadPromptFile parses optional YAML frontmatter description and returns body text.
func ReadPromptFile(path string) (string, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	text := string(data)
	desc := ""
	if strings.HasPrefix(text, "---\n") {
		if end := strings.Index(text[4:], "\n---\n"); end >= 0 {
			fm := text[4 : 4+end]
			for _, ln := range strings.Split(fm, "\n") {
				if strings.HasPrefix(strings.TrimSpace(ln), "description:") {
					desc = strings.Trim(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ln), "description:")), `"'`)
				}
			}
			text = strings.TrimLeft(text[4+end+5:], "\n")
		}
	}
	if desc == "" {
		base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		desc = base
	}
	return desc, strings.TrimSpace(text), nil
}

// --- Interactive 2-Pane Shortcuts Panel (port of shortcuts-panel.ts) ---

type ShortcutActionSpec struct {
	ID      string
	Section string
	Label   string
	Detail  string
	Command string
}

var ShortcutActionSpecs = []ShortcutActionSpec{
	{ID: "sidebar", Section: "Layout", Label: "Toggle sidebar", Detail: "Shows or hides the sidebar.", Command: "/slate focused"},
	{ID: "prompts", Section: "Pickers", Label: "Prompt picker", Detail: "Opens the prompt picker.", Command: "/prompts"},
	{ID: "theme", Section: "Pickers", Label: "Theme picker", Detail: "Opens the theme picker.", Command: "/theme"},
	{ID: "pid", Section: "Display", Label: "Process ID", Detail: "Shows or hides the process ID.", Command: "/slate pid"},
	{ID: "effort-border", Section: "Display", Label: "Effort border", Detail: "Colors the composer border by effort.", Command: "/slate effort-border"},
	{ID: "density", Section: "Display", Label: "Spacing", Detail: "Switches comfortable or compact spacing.", Command: "/slate density"},
	{ID: "footer", Section: "Display", Label: "Composer details", Detail: "Switches standard or minimal composer details.", Command: "/slate footer"},
	{ID: "clear-prompt", Section: "Composer", Label: "Clear prompt", Detail: "Clears the prompt."},
	{ID: "copy-prompt", Section: "Composer", Label: "Copy prompt", Detail: "Copies the prompt."},
	{ID: "select-all", Section: "Composer", Label: "Select all", Detail: "Selects the prompt."},
}

func FormatShortcutLabel(key string) string {
	if key == "" {
		return ""
	}
	parts := strings.Split(strings.ToLower(strings.TrimSpace(key)), "+")
	for i, p := range parts {
		switch p {
		case "super":
			parts[i] = "Cmd/Win"
		default:
			if len(p) > 0 {
				parts[i] = strings.ToUpper(p[:1]) + p[1:]
			}
		}
	}
	return strings.Join(parts, "+")
}

type ShortcutsPanelComponent struct {
	bindings   map[string]any
	initial    map[string]any
	selected   int
	right      bool
	optionIdx  int // 0 = Record shortcut, 1 = Remove shortcut
	recording  bool
	removing   bool
	removeTok  string
	removeLbl  string
	saved      bool
	errMsg     string
	ownsEditor bool
	moved      map[string]ShortcutClassification
	theme      func() sdk.UITheme
	onSave     func(previous, next map[string]any) string
}

func NewShortcutsPanel(initial map[string]any, theme func() sdk.UITheme, onSave func(next map[string]any) string) *ShortcutsPanelComponent {
	return NewShortcutsPanelWithOptions(initial, true, theme, func(_, next map[string]any) string {
		if onSave != nil {
			return onSave(next)
		}
		return ""
	})
}

func NewShortcutsPanelWithOptions(initial map[string]any, ownsEditor bool, theme func() sdk.UITheme, onSave func(previous, next map[string]any) string) *ShortcutsPanelComponent {
	cp := make(map[string]any, len(initial))
	initCp := make(map[string]any, len(initial))
	for k, v := range initial {
		cp[k] = v
		initCp[k] = v
	}
	return &ShortcutsPanelComponent{
		bindings:   cp,
		initial:    initCp,
		ownsEditor: ownsEditor,
		moved:      make(map[string]ShortcutClassification),
		theme:      theme,
		onSave:     onSave,
	}
}

func (p *ShortcutsPanelComponent) currentKey(id string) string {
	if IsComposerShortcutAction(id) {
		if eff := EffectiveShortcutKeys(p.bindings, id); len(eff) > 0 {
			return eff[0]
		}
		return ""
	}
	if v, ok := p.bindings[id].(string); ok {
		return v
	}
	return ""
}

func (p *ShortcutsPanelComponent) actionDisabled(id string) bool {
	return (id == "prompts" || IsComposerShortcutAction(id)) && !p.ownsEditor
}

func (p *ShortcutsPanelComponent) classificationFor(id string) (ShortcutClassification, bool) {
	if p.actionDisabled(id) {
		return ShortcutClassification{}, false
	}
	key := p.currentKey(id)
	if key == "" {
		return ShortcutClassification{}, false
	}
	if mv, ok := p.moved[id]; ok {
		return mv, true
	}
	res := ClassifyShortcutKey(key, id, p.bindings, p.ownsEditor)
	if res.Kind == "pi" && IsComposerShortcutAction(id) {
		if _, has := p.bindings[id]; !has {
			return ShortcutClassification{Kind: "free", Key: res.Key}, true
		}
	}
	return res, true
}

func (p *ShortcutsPanelComponent) Render(width int) []string {
	if width < 16 {
		return nil
	}
	th := p.theme()
	// Tiny-terminal compact fallback matching shortcuts-panel.ts.
	if width < 48 {
		act := ShortcutActionSpecs[p.selected]
		bound := p.currentKey(act.ID)
		keyText := "Not set"
		if bound != "" {
			keyText = FormatShortcutLabel(bound)
		}
		lines := []string{
			tui.TruncateToWidth(th.Fg("muted", "Slate shortcuts"), width, "…", true),
			tui.TruncateToWidth(th.Bold(th.Fg("accent", act.Label))+" · "+keyText, width, "…", true),
		}
		if p.recording {
			lines = append(lines, tui.TruncateToWidth(th.Fg("warning", "◌ Press a key…"), width, "…", true))
		} else if p.removing && bound != "" {
			lines = append(lines, tui.TruncateToWidth(th.Fg("warning", fmt.Sprintf("▲ Press %s again to remove %s", p.removeLbl, FormatShortcutLabel(bound))), width, "…", true))
		} else if p.errMsg != "" {
			lines = append(lines, tui.TruncateToWidth(th.Fg("error", "✕ "+p.errMsg), width, "…", true))
		} else if p.saved {
			lines = append(lines, tui.TruncateToWidth(th.Fg("success", "✓ Saved — applies when you close"), width, "…", true))
		}
		lines = append(lines, tui.TruncateToWidth(th.Fg("dim", "↑↓ Move · Enter Open · Esc Close"), width, "…", true))
		return lines
	}
	paint := func(s string) string { return th.Fg("border", s) }
	inner := width - 4
	leftW := (inner - 3) * 48 / 100
	if leftW < 18 {
		leftW = 18
	}
	rightW := max(12, inner-3-leftW)
	const bodyRows = 15

	// Build sectioned left list matching shortcuts-panel.ts.
	type entry struct {
		section string
		idx     int // -1 for section header
	}
	var entries []entry
	lastSec := ""
	selectedRow := 0
	for i, a := range ShortcutActionSpecs {
		if a.Section != "" && a.Section != lastSec {
			entries = append(entries, entry{section: a.Section, idx: -1})
			lastSec = a.Section
		}
		if i == p.selected {
			selectedRow = len(entries)
		}
		entries = append(entries, entry{idx: i})
	}
	keyW := 8
	for _, a := range ShortcutActionSpecs {
		if k := p.currentKey(a.ID); k != "" {
			if w := tui.VisibleWidth(FormatShortcutLabel(k)) + 2; w > keyW {
				keyW = w
			}
		}
	}
	leftSlots := bodyRows - 1
	lStart := max(0, min(selectedRow-leftSlots/2, len(entries)-leftSlots))
	lEnd := min(len(entries), lStart+leftSlots)
	leftLines := make([]string, 0, bodyRows)
	leftLines = append(leftLines, tui.TruncateToWidth(th.Fg("muted", fmt.Sprintf("Actions %d/%d", p.selected+1, len(ShortcutActionSpecs))), leftW, "…", true))
	for i := lStart; i < lEnd; i++ {
		e := entries[i]
		if e.idx < 0 {
			leftLines = append(leftLines, tui.TruncateToWidth(th.Fg("muted", "── "+e.section), leftW, "…", true))
			continue
		}
		a := ShortcutActionSpecs[e.idx]
		sel := e.idx == p.selected
		marker := "  "
		if sel {
			marker = "› "
		}
		bound := p.currentKey(a.ID)
		kTxt := th.Fg("muted", "—")
		if sel && p.recording {
			kTxt = th.Fg("warning", "●")
		} else if bound != "" {
			lbl := FormatShortcutLabel(bound)
			if !sel {
				kTxt = th.Fg("accent", lbl)
			} else {
				kTxt = lbl
			}
		}
		avail := max(4, leftW-2-keyW-1)
		lblFit := tui.TruncateToWidth(a.Label, avail, "…", false)
		gap := max(1, leftW-2-tui.VisibleWidth(lblFit)-tui.VisibleWidth(kTxt)-1)
		row := tui.TruncateToWidth(marker+lblFit+strings.Repeat(" ", gap)+kTxt+" ", leftW, "…", true)
		if sel && !p.right {
			row = th.Bold(th.Fg("text", row))
		} else if sel {
			row = th.Fg("text", row)
		}
		leftLines = append(leftLines, row)
	}
	for len(leftLines) < bodyRows {
		leftLines = append(leftLines, strings.Repeat(" ", leftW))
	}

	// Build right detail pane matching shortcuts-panel.ts.
	act := ShortcutActionSpecs[p.selected]
	bound := p.currentKey(act.ID)
	chip := th.Fg("muted", "Not set")
	if p.recording {
		chip = th.Fg("warning", "Press a key…")
	} else if bound != "" {
		chip = th.Bold(th.Fg("accent", FormatShortcutLabel(bound)))
	}
	rightLines := make([]string, 0, bodyRows)
	rightLines = append(rightLines, tui.TruncateToWidth(th.Bold(th.Fg("accent", act.Label)), rightW, "…", true))
	rightLines = append(rightLines, tui.TruncateToWidth(th.Fg("text", act.Detail), rightW, "…", true))
	rightLines = append(rightLines, strings.Repeat(" ", rightW))
	if act.Command != "" {
		rightLines = append(rightLines, tui.TruncateToWidth(th.Fg("dim", act.Command), rightW, "…", true))
	} else {
		rightLines = append(rightLines, strings.Repeat(" ", rightW))
	}
	rightLines = append(rightLines, strings.Repeat(" ", rightW))
	rightLines = append(rightLines, tui.TruncateToWidth("Shortcut  "+chip, rightW, "…", true))

	recMarker := "› "
	remMarker := "  "
	if bound != "" && p.optionIdx == 1 {
		recMarker = "  "
		remMarker = "› "
	}
	recRow := recMarker + "Record shortcut"
	if p.right && p.optionIdx == 0 {
		recRow = th.Bold(th.Fg("text", recRow))
	}
	rightLines = append(rightLines, tui.TruncateToWidth(recRow, rightW, "…", true))
	if bound != "" {
		remRow := remMarker + "Remove shortcut"
		if p.right && p.optionIdx == 1 {
			remRow = th.Bold(th.Fg("text", remRow))
		}
		rightLines = append(rightLines, tui.TruncateToWidth(remRow, rightW, "…", true))
	} else {
		rightLines = append(rightLines, strings.Repeat(" ", rightW))
	}

	var statusLine string
	switch {
	case p.removing && bound != "":
		statusLine = "  " + th.Fg("warning", fmt.Sprintf("▲ Press %s again to remove %s", p.removeLbl, FormatShortcutLabel(bound)))
	case p.recording:
		cancelHint := "Esc cancels"
		if runtime.GOOS == "darwin" {
			cancelHint += " · F-keys may need fn"
		}
		statusLine = "  " + th.Fg("dim", cancelHint)
	case p.actionDisabled(act.ID):
		statusLine = "  " + th.Fg("error", "✕ Needs the editor surface")
	default:
		if cls, ok := p.classificationFor(act.ID); ok {
			switch cls.Kind {
			case "free":
				statusLine = "  " + th.Fg("success", "● "+cls.StatusText())
			case "pi":
				statusLine = "  " + th.Fg("warning", "▲ "+cls.StatusText())
			case "moved":
				statusLine = "  " + th.Fg("accent", "↺ "+cls.StatusText())
			default:
				statusLine = "  " + th.Fg("error", "✕ "+cls.StatusText())
			}
		} else {
			statusLine = "  " + th.Fg("muted", "○ Not set")
		}
	}
	rightLines = append(rightLines, tui.TruncateToWidth(statusLine, rightW, "…", true))
	for len(rightLines) < bodyRows {
		rightLines = append(rightLines, strings.Repeat(" ", rightW))
	}

	hint := " ↑↓  Move    →  Open    Esc  Close"
	if p.recording {
		hint = " Esc  Cancel"
	} else if p.removing {
		hint = fmt.Sprintf(" %s  Confirm    Esc  Cancel", p.removeLbl)
	} else if p.right {
		hint = " ↑↓  Move    Enter  Select    ←  Back"
	}
	footerMsg := ""
	if p.errMsg != "" {
		footerMsg = th.Fg("error", "✕ "+p.errMsg)
	} else if p.saved {
		footerMsg = th.Fg("success", "✓ Saved — applies when you close")
	}
	borderPaint := paint
	if p.recording {
		borderPaint = func(s string) string { return th.Fg("accent", s) }
	}
	frameRow := func(content string) string {
		return borderPaint("│ ") + tui.TruncateToWidth(content, inner, "…", true) + borderPaint(" │")
	}
	out := make([]string, 0, bodyRows+7)
	out = append(out, borderPaint("╭"+strings.Repeat("─", width-2)+"╮"))
	out = append(out, frameRow(th.Bold("Slate shortcuts")))
	out = append(out, frameRow(""))
	for r := range bodyRows {
		out = append(out, frameRow(leftLines[r]+paint(" │ ")+rightLines[r]))
	}
	out = append(out, frameRow(""))
	out = append(out, frameRow(th.Fg("dim", hint)))
	out = append(out, frameRow(footerMsg))
	out = append(out, borderPaint("╰"+strings.Repeat("─", width-2)+"╯"))
	return out
}

func (p *ShortcutsPanelComponent) applyBindings(next map[string]any, moved *ShortcutClassification, actID string) bool {
	if p.onSave != nil {
		if errMsg := p.onSave(p.bindings, next); errMsg != "" {
			p.errMsg = errMsg
			return false
		}
	}
	p.bindings = next
	delete(p.moved, actID)
	if moved != nil {
		p.moved[actID] = *moved
	}
	p.saved = true
	p.errMsg = ""
	return true
}

func (p *ShortcutsPanelComponent) HandleInput(data string) (sdk.RemoteComponentResult, error) {
	if tui.IsKeyRelease(data) {
		return sdk.RemoteComponentResult{}, nil
	}
	act := ShortcutActionSpecs[p.selected]
	if p.recording {
		if tui.MatchesKey(data, tui.Key.Escape) {
			p.recording = false
			p.errMsg = ""
			return sdk.RemoteComponentResult{}, nil
		}
		keyName := parseRecordedKeyName(data)
		cls := ClassifyShortcutKey(keyName, act.ID, p.bindings, p.ownsEditor)
		if !cls.Allowed() {
			p.errMsg = cls.StatusText()
			p.recording = false
			return sdk.RemoteComponentResult{}, nil
		}
		next := make(map[string]any, len(p.bindings)+len(cls.Owners)+1)
		for k, v := range p.bindings {
			next[k] = v
		}
		next[act.ID] = cls.Key
		var moved *ShortcutClassification
		if cls.Kind == "moved" {
			for _, owner := range cls.Owners {
				next[owner] = false
			}
			c := cls
			moved = &c
		}
		p.recording = false
		p.applyBindings(next, moved, act.ID)
		return sdk.RemoteComponentResult{}, nil
	}
	if p.removing {
		tok := normalizeKeyDataForRemoval(data)
		if tok != "" && tok == p.removeTok {
			p.removing = false
			p.removeTok = ""
			p.removeLbl = ""
			next := make(map[string]any, len(p.bindings)+1)
			for k, v := range p.bindings {
				next[k] = v
			}
			if IsComposerShortcutAction(act.ID) {
				next[act.ID] = false
			} else {
				delete(next, act.ID)
			}
			if p.applyBindings(next, nil, act.ID) {
				p.optionIdx = 0
			}
			return sdk.RemoteComponentResult{}, nil
		}
		p.removing = false
		p.removeTok = ""
		p.removeLbl = ""
		if tui.MatchesKey(data, tui.Key.Escape) {
			return sdk.RemoteComponentResult{}, nil
		}
		return sdk.RemoteComponentResult{}, nil
	}
	switch {
	case tui.MatchesKey(data, tui.Key.Escape), tui.MatchesKey(data, tui.Key.Ctrl("c")):
		if p.right && !tui.MatchesKey(data, tui.Key.Ctrl("c")) {
			p.right = false
			p.optionIdx = 0
			return sdk.RemoteComponentResult{}, nil
		}
		return sdk.RemoteComponentResult{Done: true, Value: p.saved}, nil
	case tui.MatchesKey(data, tui.Key.Left), data == "h":
		p.right = false
		p.optionIdx = 0
	case tui.MatchesKey(data, tui.Key.Right), data == "l":
		p.right = true
		p.optionIdx = 0
	case tui.MatchesKey(data, tui.Key.Up), data == "k":
		if !p.right {
			p.selected = (p.selected - 1 + len(ShortcutActionSpecs)) % len(ShortcutActionSpecs)
			p.optionIdx = 0
		} else if p.currentKey(act.ID) != "" {
			p.optionIdx = (p.optionIdx + 1) % 2
		}
	case tui.MatchesKey(data, tui.Key.Down), data == "j":
		if !p.right {
			p.selected = (p.selected + 1) % len(ShortcutActionSpecs)
			p.optionIdx = 0
		} else if p.currentKey(act.ID) != "" {
			p.optionIdx = (p.optionIdx + 1) % 2
		}
	case tui.MatchesKey(data, tui.Key.Backspace), tui.MatchesKey(data, tui.Key.Delete):
		if p.currentKey(act.ID) != "" {
			tok := normalizeKeyDataForRemoval(data)
			p.removing = true
			p.removeTok = tok
			p.removeLbl = removalKeyLabel(tok)
			p.errMsg = ""
		}
	case tui.MatchesKey(data, tui.Key.Enter):
		if !p.right {
			p.right = true
			p.optionIdx = 0
			return sdk.RemoteComponentResult{}, nil
		}
		if p.optionIdx == 1 && p.currentKey(act.ID) != "" {
			tok := normalizeKeyDataForRemoval(data)
			p.removing = true
			p.removeTok = tok
			p.removeLbl = removalKeyLabel(tok)
			p.errMsg = ""
			return sdk.RemoteComponentResult{}, nil
		}
		if !p.actionDisabled(act.ID) {
			p.recording = true
			p.errMsg = ""
		}
	}
	return sdk.RemoteComponentResult{}, nil
}

func parseRecordedKeyName(data string) string {
	if k, ok := tui.ParseKey(data); ok && k != "" {
		return strings.ToLower(string(k))
	}
	return ""
}
