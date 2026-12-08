package frontend

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
	"github.com/MichaelKinsy/PiG/extensions/sdk/tui"
)

type sidebarFolds struct {
	MCP     bool `json:"mcp"`
	Skills  bool `json:"skills"`
	Prompts bool `json:"prompts"`
}

type sidebarMcpItem struct {
	Name    string
	Enabled *bool // nil = unknown
	Source  string
}

type sidebarSkillItem struct {
	Name   string
	Path   string
	Source string
	Loaded bool
}

type sidebarPromptItem struct {
	Name        string
	Source      string
	Description string
}

type sidebarResources struct {
	MCP      []sidebarMcpItem
	MCPError string
	Skills   []sidebarSkillItem
	Prompts  []sidebarPromptItem
}

type mcpServerActivity struct {
	Calls     int
	LastUsed  time.Time
	WarnUntil time.Time
	LastError string
	LastErrAt time.Time
}

type mcpActivityTracker struct {
	servers map[string]*mcpServerActivity
	active  map[string]string // toolCallID -> server name
}

const mcpWarnDuration = 60 * time.Second
const mcpHintDuration = 3 * time.Second

func newMcpActivityTracker() *mcpActivityTracker {
	return &mcpActivityTracker{
		servers: make(map[string]*mcpServerActivity),
		active:  make(map[string]string),
	}
}

func mcpServerFromToolName(name string) string {
	if !strings.HasPrefix(name, "mcp__") {
		return ""
	}
	rest := strings.TrimPrefix(name, "mcp__")
	if idx := strings.Index(rest, "__"); idx > 0 {
		return rest[:idx]
	}
	return rest
}

func (m *mcpActivityTracker) syncFromToolCards(nodes []treeNode, now time.Time) {
	seenActive := make(map[string]bool)
	for _, n := range nodes {
		tc, ok := n.node.(fe.ToolCard)
		if !ok {
			continue
		}
		srv := mcpServerFromToolName(tc.Name)
		if srv == "" {
			continue
		}
		if tc.Status == fe.ToolPending || tc.Status == fe.ToolRunning {
			m.active[n.id] = srv
			seenActive[n.id] = true
		} else {
			if _, wasActive := m.active[n.id]; wasActive {
				delete(m.active, n.id)
				st := m.servers[srv]
				if st == nil {
					st = &mcpServerActivity{}
					m.servers[srv] = st
				}
				st.Calls++
				st.LastUsed = now
				if tc.Status == fe.ToolError {
					st.WarnUntil = now.Add(mcpWarnDuration)
					errLine := strings.TrimSpace(tc.Output)
					if nl := strings.IndexByte(errLine, '\n'); nl >= 0 {
						errLine = errLine[:nl]
					}
					if errLine == "" {
						errLine = "error"
					}
					if len(errLine) > 200 {
						errLine = errLine[:200]
					}
					st.LastError = errLine
					st.LastErrAt = now
				} else {
					st.WarnUntil = time.Time{}
				}
			}
		}
	}
	for id := range m.active {
		if !seenActive[id] {
			delete(m.active, id)
		}
	}
}

func (m *mcpActivityTracker) isActive(server string) bool {
	norm := strings.ReplaceAll(server, "-", "_")
	for _, s := range m.active {
		if s == server || strings.ReplaceAll(s, "-", "_") == norm {
			return true
		}
	}
	return false
}

func (m *mcpActivityTracker) state(server string) *mcpServerActivity {
	if st, ok := m.servers[server]; ok {
		return st
	}
	norm := strings.ReplaceAll(server, "-", "_")
	for k, st := range m.servers {
		if strings.ReplaceAll(k, "-", "_") == norm {
			return st
		}
	}
	return nil
}

func mcpAge(d time.Duration) string {
	s := sidebarDuration(d.Milliseconds())
	if sp := strings.IndexByte(s, ' '); sp > 0 {
		return s[:sp]
	}
	return s
}

func mcpDetailsText(srv sidebarMcpItem, st *mcpServerActivity, now time.Time) string {
	enabledStr := "—"
	if srv.Enabled != nil {
		if *srv.Enabled {
			enabledStr = "enabled"
		} else {
			enabledStr = "disabled"
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s (configuration, not connection status)\n", enabledStr)
	fmt.Fprintf(&b, "Source: %s\n", srv.Source)
	if srv.Enabled == nil {
		b.WriteString("Enabled state could not be read from this declaration.\n")
	}
	if st == nil || st.LastUsed.IsZero() {
		b.WriteString("Last used: not this session\n")
	} else {
		fmt.Fprintf(&b, "Last used: %s ago\n", mcpAge(now.Sub(st.LastUsed)))
	}
	calls := 0
	if st != nil {
		calls = st.Calls
	}
	fmt.Fprintf(&b, "Calls this session: %d\n", calls)
	if st != nil && st.LastError != "" && !st.LastErrAt.IsZero() {
		fmt.Fprintf(&b, "Last error: %s (%s ago)\n", st.LastError, mcpAge(now.Sub(st.LastErrAt)))
	} else {
		b.WriteString("Last error: none\n")
	}
	b.WriteString("Slate does not validate MCP server configurations. Use /mcp for validation and live status.")
	return b.String()
}

// parseMcpFile parses a single mcp.json file without validating server schemas (upstream sidebar-mcp.ts).
func parseMcpFile(path string) (map[string]any, string) {
	fi, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ""
		}
		return nil, "MCP config unreadable"
	}
	if fi.IsDir() || fi.Size() > 1024*1024 {
		return nil, "MCP config unreadable"
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "MCP config unreadable"
	}
	text := strings.TrimPrefix(string(data), "\uFEFF")
	var raw map[string]any
	if err := json.Unmarshal([]byte(text), &raw); err != nil || raw == nil {
		return nil, "MCP config unreadable"
	}
	if v, exists := raw["mcpServers"]; exists {
		m, ok := v.(map[string]any)
		if !ok {
			return nil, "MCP config invalid"
		}
		return m, ""
	}
	return nil, ""
}

func configuredMcpEnabled(raw any) *bool {
	m, ok := raw.(map[string]any)
	if !ok || m == nil {
		return nil
	}
	if v, exists := m["enabled"]; exists {
		b, ok := v.(bool)
		if !ok {
			return nil
		}
		return &b
	}
	t := true
	return &t
}

const statusValProjectTrusted = "pi-slate:trust=trusted"

// footerHasProjectTrust reports whether the pi-slate extension published an
// explicit trusted project status from sdk.Context.ProjectTrustState().
func footerHasProjectTrust(f *fe.Footer) bool {
	if f == nil {
		return false
	}
	for _, st := range f.ExtensionStatuses {
		if strings.TrimSpace(tui.StripTerminalSequences(st)) == statusValProjectTrusted {
			return true
		}
	}
	return false
}

// loadSidebarResources discovers MCP servers, skills, and prompts from agentDir
// and (when projectTrusted is true) project-local .pi/.pig directories under cwd.
func loadSidebarResources(agentDir, cwd string, projectTrusted bool, loadedSkills map[string]bool) sidebarResources {
	var res sidebarResources

	// 1. MCP servers: global (<agentDir>/mcp.json) + project (<cwd>/.pi/mcp.json and <cwd>/.pig/mcp.json)
	files := make(map[string]struct {
		cfg    any
		source string
	})
	var mcpErr string
	if agentDir != "" {
		gServers, gErr := parseMcpFile(filepath.Join(agentDir, "mcp.json"))
		if gErr != "" {
			mcpErr = gErr
		}
		for k, v := range gServers {
			files[k] = struct {
				cfg    any
				source string
			}{cfg: v, source: "global"}
		}
	}
	if projectTrusted && cwd != "" {
		for _, rel := range []string{filepath.Join(".pi", "mcp.json"), filepath.Join(".pig", "mcp.json")} {
			pServers, pErr := parseMcpFile(filepath.Join(cwd, rel))
			if pErr != "" {
				mcpErr = pErr
			}
			for k, v := range pServers {
				merged := v
				if base, exists := files[k]; exists {
					bm, bok := base.cfg.(map[string]any)
					em, eok := v.(map[string]any)
					if bok && eok && em["command"] == nil && em["url"] == nil && em["type"] == nil {
						m := make(map[string]any, len(bm)+len(em))
						for bk, bv := range bm {
							m[bk] = bv
						}
						for ek, ev := range em {
							m[ek] = ev
						}
						merged = m
					}
				}
				files[k] = struct {
					cfg    any
					source string
				}{cfg: merged, source: "project"}
			}
		}
	}
	for name, entry := range files {
		res.MCP = append(res.MCP, sidebarMcpItem{
			Name:    sanitizeTerminalLine(name),
			Enabled: configuredMcpEnabled(entry.cfg),
			Source:  entry.source,
		})
	}
	sort.Slice(res.MCP, func(i, j int) bool { return res.MCP[i].Name < res.MCP[j].Name })
	res.MCPError = mcpErr

	// 2. Skills: scan <agentDir>/skills and <cwd>/{.pi,.pig}/skills for */SKILL.md
	seenSkills := make(map[string]bool)
	scanSkills := func(dir, source string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			skillPath := filepath.Join(dir, e.Name(), "SKILL.md")
			if fi, err := os.Stat(skillPath); err == nil && !fi.IsDir() {
				abs, _ := filepath.Abs(skillPath)
				if abs == "" {
					abs = skillPath
				}
				if seenSkills[abs] {
					continue
				}
				seenSkills[abs] = true
				res.Skills = append(res.Skills, sidebarSkillItem{
					Name:   sanitizeTerminalLine(e.Name()),
					Path:   abs,
					Source: source,
					Loaded: loadedSkills[abs] || loadedSkills[e.Name()],
				})
			}
		}
	}
	if agentDir != "" {
		scanSkills(filepath.Join(agentDir, "skills"), "user")
	}
	if projectTrusted && cwd != "" {
		scanSkills(filepath.Join(cwd, ".pi", "skills"), "project")
		scanSkills(filepath.Join(cwd, ".pig", "skills"), "project")
	}
	sort.Slice(res.Skills, func(i, j int) bool { return res.Skills[i].Name < res.Skills[j].Name })

	// 3. Prompts: scan <agentDir>/prompts and <cwd>/{.pi,.pig}/prompts for *.md
	seenPrompts := make(map[string]bool)
	scanPrompts := func(dir, source string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
				continue
			}
			name := strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
			if seenPrompts[name] {
				continue
			}
			seenPrompts[name] = true
			desc := ""
			if raw, err := os.ReadFile(filepath.Join(dir, e.Name())); err == nil {
				for _, ln := range strings.Split(string(raw), "\n") {
					t := strings.TrimSpace(ln)
					if t == "" || strings.HasPrefix(t, "---") {
						continue
					}
					if strings.HasPrefix(t, "description:") {
						desc = strings.TrimSpace(strings.TrimPrefix(t, "description:"))
						break
					}
					if desc == "" {
						desc = strings.TrimLeft(t, "# ")
						break
					}
				}
			}
			res.Prompts = append(res.Prompts, sidebarPromptItem{
				Name:        sanitizeTerminalLine(name),
				Source:      source,
				Description: sanitizeTerminalLine(desc),
			})
		}
	}
	if agentDir != "" {
		scanPrompts(filepath.Join(agentDir, "prompts"), "user")
	}
	if projectTrusted && cwd != "" {
		scanPrompts(filepath.Join(cwd, ".pi", "prompts"), "project")
		scanPrompts(filepath.Join(cwd, ".pig", "prompts"), "project")
	}
	sort.Slice(res.Prompts, func(i, j int) bool { return res.Prompts[i].Name < res.Prompts[j].Name })

	return res
}

type sidebarHit struct {
	y      int
	x0, x1 int // 0-based columns relative to sidebar left edge
	action func()
}

type sidebarListRow struct {
	y    int
	list string // "mcp" | "skills" | "prompts"
}

type sidebarFrame struct {
	lines     []string
	hits      []sidebarHit
	listRows  []sidebarListRow
	midStart  int
	midHeight int
	midRows   int
	imgStart  int
	imgHeight int
	imgPath   string
}

type sidebarInspectorModal struct {
	title  string
	text   string
	offset int
	height int
	count  int
}

func (m *sidebarInspectorModal) scroll(delta int) bool {
	maxOff := max(0, m.count-max(1, m.height))
	next := max(0, min(m.offset+delta, maxOff))
	if next == m.offset {
		return false
	}
	m.offset = next
	return true
}

// renderInspectorOverlay renders upstream sidebar-dialog.ts / sidebar-inspector.ts modal.
func (s *session) renderInspectorOverlayLocked(cols, rows int) ([]string, int, int, int, int) {
	m := s.inspector
	if m == nil {
		return nil, 0, 0, 0, 0
	}
	ovW := max(28, min(cols, (cols*80)/100))
	totalBudget := max(1, min(27, int(math.Floor(float64(rows)*0.85))))
	hasHeading := totalBudget >= 2
	hasFooter := totalBudget >= 3
	hasRule := totalBudget >= 4
	bodyH := totalBudget
	if hasHeading {
		bodyH--
	}
	if hasFooter {
		bodyH--
	}
	if hasRule {
		bodyH--
	}
	if bodyH < 1 {
		bodyH = 1
	}

	bodyW := max(1, ovW-4)
	var wrapped []string
	for _, raw := range strings.Split(m.text, "\n") {
		clean := sanitizeTerminalLine(raw)
		if len(clean) > 2000 {
			clean = clean[:2000]
		}
		wrapped = append(wrapped, wrapPlain(clean, bodyW)...)
	}
	m.height = bodyH
	m.count = len(wrapped)
	maxOff := max(0, m.count-bodyH)
	if m.offset > maxOff {
		m.offset = maxOff
	}

	var out []string
	if hasHeading {
		out = append(out, s.pal.paintTone("mdHeading", tui.TruncateToWidth(" "+sanitizeTerminalLine(m.title), ovW, "…", true)))
	}
	if hasRule {
		out = append(out, s.pal.paintTone("dim", strings.Repeat("─", ovW)))
	}
	for i := range bodyH {
		ln := ""
		if m.offset+i < len(wrapped) {
			ln = wrapped[m.offset+i]
		}
		out = append(out, s.pal.paintTone("text", tui.TruncateToWidth(" "+ln, ovW, "…", true)))
	}
	if hasFooter {
		out = append(out, s.pal.paintTone("dim", tui.TruncateToWidth(" ↑↓ / wheel scroll · Esc closes · read-only", ovW, "…", true)))
	}
	ovH := len(out)
	startRow := max(0, (rows-ovH)/2)
	startCol := max(0, (cols-ovW)/2)
	return out, startRow, startCol, ovW, ovH
}

func (s *session) sessionDetailsTextLocked() string {
	id := s.sessionShortIDLocked()
	if id == "" {
		id = "—"
	}
	title := "—"
	model := "—"
	thinking := "—"
	cwd := "—"
	ctxStr := "— / —"
	inTok, outTok, cacheRead, cacheWrite, uncached, totalTok := 0, 0, 0, 0, 0, 0
	costStr := "—"
	var cacheHit *float64
	if s.footer != nil {
		if s.footer.SessionName != "" {
			title = s.footer.SessionName
		}
		model = s.formattedModelLabelLocked()
		if model == "" {
			model = "—"
		}
		if s.footer.ThinkingLevel != "" {
			thinking = s.footer.ThinkingLevel
		}
		if s.footer.Cwd != "" {
			cwd = s.footer.Cwd
		}
		if !s.footer.ContextUsage.Unknown {
			ctxStr = fmt.Sprintf("%s / %s", formatCompactTokens(s.footer.ContextUsage.Tokens), formatCompactTokens(s.footer.ContextUsage.ContextWindow))
		}
		uncached = s.footer.UsageTotals.Input
		cacheRead = s.footer.UsageTotals.CacheRead
		cacheWrite = s.footer.UsageTotals.CacheWrite
		inTok = uncached + cacheRead + cacheWrite
		outTok = s.footer.UsageTotals.Output
		totalTok = inTok + outTok
		if !s.footer.UsingSubscription || s.footer.UsageTotals.Cost > 0 {
			costStr = fmt.Sprintf("$%.2f", s.footer.UsageTotals.Cost)
		}
		if s.footer.LatestCacheHitRate != nil {
			v := *s.footer.LatestCacheHitRate / 100.0
			cacheHit = &v
		} else if inTok > 0 {
			v := float64(cacheRead) / float64(inTok)
			cacheHit = &v
		}
	}
	wall := "—"
	if !s.startedAt.IsZero() {
		wall = sidebarDuration(time.Since(s.startedAt).Milliseconds())
	}
	lastTurn := "—"
	if s.lastTurnDur > 0 {
		lastTurn = sidebarDuration(s.lastTurnDur.Milliseconds())
	}
	var lastRate *float64
	if len(s.perf.Rates) > 0 {
		v := s.perf.Rates[len(s.perf.Rates)-1]
		lastRate = &v
	}
	lines := []string{
		fmt.Sprintf("Session %s · PID %d", id, os.Getpid()),
		fmt.Sprintf("Title: %s", title),
		fmt.Sprintf("Model: %s · %s", model, thinking),
		fmt.Sprintf("Context: %s", ctxStr),
		fmt.Sprintf("Wall time (this runtime): %s", wall),
		fmt.Sprintf("Last turn: %s", lastTurn),
		fmt.Sprintf("Turns: %d", s.turns),
		"Active-branch usage:",
		fmt.Sprintf("Input (uncached + cache read + cache write): %s", formatCompactTokens(inTok)),
		fmt.Sprintf("Output: %s · Total: %s", formatCompactTokens(outTok), formatCompactTokens(totalTok)),
		fmt.Sprintf("Cache read: %s · Cache write: %s", formatCompactTokens(cacheRead), formatCompactTokens(cacheWrite)),
		fmt.Sprintf("Uncached input: %s · Cache-hit share: %s", formatCompactTokens(uncached), formatCacheHitPct(cacheHit)),
		fmt.Sprintf("Cost: %s", costStr),
		cwd,
		"",
		"Speed & cache",
		"Speed is output tokens ÷ Pi's recorded provider-stream duration, not total turn time.",
		"Replies with less than 32 output tokens, less than 300 ms, or missing timing are excluded from speed.",
		"The composer's live rate is an estimate (visible text ÷ 4) and is marked ~.",
		fmt.Sprintf("Timed replies: %d · last timed reply: %s tok/s · peak: %s tok/s · this turn: %s tok/s",
			s.perf.TimedReplies, formatRate(lastRate), formatRate(s.perf.Peak), formatRate(s.perf.TurnRate)),
		fmt.Sprintf("Cache hit %% = cache read ÷ (uncached + cache read + cache write); latest request %s.", formatCacheHitPct(cacheHit)),
	}
	return strings.Join(lines, "\n")
}

func (s *session) sessionShortIDLocked() string {
	if s.sessionID != "" {
		if len(s.sessionID) > 8 {
			return s.sessionID[:8]
		}
		return s.sessionID
	}
	return ""
}

// persistSidebarPrefPatch atomically updates a key in pi-slate.json without clobbering other fields.
func (s *session) persistSidebarPrefPatchLocked(patch map[string]any) {
	cfgPath, err := s.resolveConfigPath()
	if err != nil || cfgPath == "" {
		return
	}
	raw := make(map[string]any)
	if data, err := os.ReadFile(cfgPath); err == nil {
		_ = json.Unmarshal(data, &raw)
	}
	for k, v := range patch {
		if v == nil {
			delete(raw, k)
		} else {
			raw[k] = v
		}
	}
	out, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return
	}
	out = append(out, '\n')
	_ = os.MkdirAll(filepath.Dir(cfgPath), 0o755)
	tmp := fmt.Sprintf("%s.%d.tmp", cfgPath, os.Getpid())
	if err := os.WriteFile(tmp, out, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, cfgPath)
	s.prefCache.loaded = false
	s.reloadPrefs()
}

func (s *session) toggleSidebarSectionLocked(section string) {
	switch section {
	case "mcp":
		s.prefs.SidebarSections.MCP = !s.prefs.SidebarSections.MCP
	case "skills":
		s.prefs.SidebarSections.Skills = !s.prefs.SidebarSections.Skills
	case "prompts":
		s.prefs.SidebarSections.Prompts = !s.prefs.SidebarSections.Prompts
	default:
		return
	}
	s.persistSidebarPrefPatchLocked(map[string]any{
		"sidebarSections": map[string]bool{
			"mcp":     s.prefs.SidebarSections.MCP,
			"skills":  s.prefs.SidebarSections.Skills,
			"prompts": s.prefs.SidebarSections.Prompts,
		},
	})
}

func (s *session) openSidebarInspectorLocked(title, text string) {
	s.inspector = &sidebarInspectorModal{title: title, text: text}
}

func sidebarSlots(height, headerRows int, hasImage bool, gaps int) (frame, header, middle, image int) {
	if height < 0 {
		height = 0
	}
	if height >= 12 {
		frame = 2
	}
	avail := height - frame
	previewMin := 0
	if hasImage {
		previewMin = 4
	}
	middleMin := min(6, avail)
	headerWant := headerRows
	if hasImage {
		headerWant = max(headerRows-gaps, min(headerRows, avail-middleMin-previewMin))
	}
	header = min(headerWant, avail)
	body := avail - header
	spare := max(0, body-middleMin)
	imageWant := 0
	if hasImage {
		imageWant = min(10, max(previewMin, height/5))
	}
	image = min(imageWant, spare)
	middle = body - image
	return
}

func sidebarListOffset(offset, count, visible int) int {
	maxOff := max(0, count-max(1, visible))
	return max(0, min(offset, maxOff))
}

// buildSidebarFrameLocked renders the full split-pane right sidebar matching upstream sidebar.ts.
func (s *session) buildSidebarFrameLocked(width, height int) sidebarFrame {
	paintBorder := func(t string) string { return fgHex(s.pal.border) + t + ansiReset }
	inner := max(0, width-4)
	now := time.Now()

	decorate := func(text string) string {
		if width <= 0 {
			return ""
		}
		if width == 1 {
			return paintBorder("│")
		}
		body := tui.TruncateToWidth(text, inner, "…", false)
		gap := max(0, inner-tui.VisibleWidth(body))
		leftSp := ""
		if width >= 3 {
			leftSp = " "
		}
		rightSp := ""
		if width >= 4 {
			rightSp = " "
		}
		return paintBorder("│") + leftSp + body + strings.Repeat(" ", gap) + rightSp + paintBorder("│")
	}
	divLine := func(junc string) string {
		if width <= 0 {
			return ""
		}
		if width == 1 {
			return paintBorder(junc)
		}
		right := "┤"
		if junc == "┌" {
			right = "┐"
		} else if junc == "└" {
			right = "┘"
		}
		return paintBorder(junc + strings.Repeat("─", max(0, width-2)) + right)
	}

	type sbRow struct {
		divider bool
		gap     bool
		text    string
		action  func()
		list    string
		extra   []struct {
			x0, x1 int
			action func()
		}
	}

	// Gather live session data.
	model := s.formattedModelLabelLocked()
	if model == "" {
		model = "—"
	}
	thinking := "—"
	sessionTitle := ""
	pct := 0.0
	hasPct := false
	ctxTokens := 0
	ctxWindow := 0
	inTok, cacheRead, cacheWrite, uncached, totalTok := 0, 0, 0, 0, 0
	var cacheHit *float64
	costLabel := "—"
	if s.footer != nil {
		if s.footer.Routed.ThinkingLevel != "" {
			thinking = s.footer.Routed.ThinkingLevel
		} else if s.footer.ThinkingLevel != "" {
			thinking = s.footer.ThinkingLevel
		}
		sessionTitle = s.footer.SessionName
		if !s.footer.ContextUsage.Unknown {
			pct = s.footer.ContextUsage.Percent
			ctxTokens = s.footer.ContextUsage.Tokens
			ctxWindow = s.footer.ContextUsage.ContextWindow
			hasPct = true
		}
		uncached = s.footer.UsageTotals.Input
		cacheRead = s.footer.UsageTotals.CacheRead
		cacheWrite = s.footer.UsageTotals.CacheWrite
		inTok = uncached + cacheRead + cacheWrite
		totalTok = inTok + s.footer.UsageTotals.Output
		if !s.footer.UsingSubscription {
			costLabel = sidebarCost(s.footer.UsageTotals.Cost, true)
		} else if s.footer.UsageTotals.Cost > 0 {
			costLabel = sidebarCost(s.footer.UsageTotals.Cost, true)
		}
		if s.footer.LatestCacheHitRate != nil {
			v := *s.footer.LatestCacheHitRate / 100.0
			cacheHit = &v
		} else if inTok > 0 {
			v := float64(cacheRead) / float64(inTok)
			cacheHit = &v
		}
	}

	// Row 1: turns | live countdown or "last Ns" | cost
	turnLbl := fmt.Sprintf("%d turns", s.turns)
	if s.turns == 1 {
		turnLbl = "1 turn"
	}
	leftStatus := s.pal.paintTone("muted", turnLbl)
	timingText := ""
	timingTone := "dim"
	if s.working != nil && !s.workingStart.IsZero() {
		timingText = formatCountdown(time.Since(s.workingStart).Milliseconds())
		timingTone = "warning"
	} else if s.lastTurnDur > 0 {
		timingText = "last " + sidebarDuration(s.lastTurnDur.Milliseconds())
	}
	timing := ""
	compactTiming := ""
	if timingText != "" {
		timing = s.pal.paintTone(timingTone, timingText)
		compactTiming = s.pal.paintTone(timingTone, strings.TrimPrefix(timingText, "last "))
	}
	costTone := "text"
	if costLabel == "—" {
		costTone = "muted"
	}
	spend := s.pal.paintTone(costTone, costLabel)
	midStatus := timing
	if tui.VisibleWidth(leftStatus)+tui.VisibleWidth(timing)+tui.VisibleWidth(spend)+2 > inner {
		midStatus = compactTiming
	}
	statusRow := sbRow{text: trioCols(leftStatus, midStatus, spend, inner)}

	// Row 2: session title + short ID (click-to-copy)
	shortID := s.sessionShortIDLocked()
	if shortID == "" {
		shortID = "—"
	}
	idW := tui.VisibleWidth(shortID)
	showID := inner >= idW+13
	titleText := "Session"
	titleTone := "mdHeading"
	if sessionTitle != "" {
		titleText = sessionTitle
		titleTone = "accent"
	}
	rightID := ""
	if showID {
		rightID = s.pal.paintTone("dim", shortID)
	}
	identRow := sbRow{
		text: pairCols(s.pal.headingText(titleText, titleTone), rightID, inner),
	}
	if sessionTitle != "" {
		copied := sessionTitle
		identRow.action = func() { s.copyToClipboardWithFeedbackLocked(copied) }
	}
	if showID && s.sessionID != "" {
		fullID := s.sessionID
		identRow.extra = append(identRow.extra, struct {
			x0, x1 int
			action func()
		}{x0: max(0, inner-idW), x1: inner, action: func() { s.copyToClipboardWithFeedbackLocked(fullID) }})
	}

	// Row 3: model + thinking
	modelRow := sbRow{
		text: pairCols(s.pal.paintTone("text", sanitizeTerminalLine(model)), s.pal.paintTone("dim", sanitizeTerminalLine(thinking)), inner),
	}

	// Context rows (click opens Branch usage inspector)
	inspectBranch := func() {
		s.openSidebarInspectorLocked("Branch usage", s.sessionDetailsTextLocked())
	}
	pctStr := "—"
	pctTone := "muted"
	if hasPct {
		pctStr = fmt.Sprintf("%d%%", int(math.Round(pct)))
		pctTone = "text"
	}
	ctxFigs := fmt.Sprintf("%s/%s", formatCompactTokens(ctxTokens), formatCompactTokens(ctxWindow))
	if !hasPct {
		ctxFigs = "—/—"
	}
	ctxHead := pairCols(
		s.pal.headingText("CONTEXT", "mdHeading"),
		s.pal.paintTone(pctTone, pctStr)+"  "+s.pal.paintTone("dim", ctxFigs),
		inner,
	)
	ctxRows := []sbRow{
		{text: ctxHead, action: inspectBranch},
		{text: contextBar(inner, pct, hasPct, s.pal), action: inspectBranch},
	}

	// SPEED & CACHE rows
	tier := "compact"
	if height >= 44 {
		tier = "full"
	}
	perfLines := renderPerfRows(inner, tier, s.perf, cacheRead, cacheWrite, uncached, totalTok, cacheHit, s.pal)
	var perfSbRows []sbRow
	for _, pl := range perfLines {
		if pl == "" {
			perfSbRows = append(perfSbRows, sbRow{gap: true})
		} else {
			perfSbRows = append(perfSbRows, sbRow{text: pl, action: inspectBranch})
		}
	}

	header := []sbRow{statusRow, identRow, modelRow, {gap: true}}
	header = append(header, ctxRows...)
	header = append(header, sbRow{gap: true})
	header = append(header, perfSbRows...)
	header = append(header, sbRow{divider: true})

	// Middle: collapsible MCP / Skills / Prompts sections
	var middle []sbRow
	resHeading := func(label, count string, failed int) string {
		h := s.pal.headingText(label, "mdHeading") + s.pal.paintTone("muted", " · "+count)
		if failed > 0 {
			w := "Error"
			if failed > 1 {
				w = "Errors"
			}
			h += s.pal.paintTone("error", fmt.Sprintf(" · %d %s", failed, w))
		}
		return h
	}

	enabledMCP := 0
	unknownMCP := 0
	for _, m := range s.resources.MCP {
		if m.Enabled == nil {
			unknownMCP++
		} else if *m.Enabled {
			enabledMCP++
		}
	}
	mcpErrors := 0
	if s.resources.MCPError != "" {
		mcpErrors = 1
	}
	mcpCountLbl := fmt.Sprintf("%d Enabled", enabledMCP)
	if (unknownMCP > 0 && unknownMCP == len(s.resources.MCP)) || (mcpErrors == 0 && unknownMCP > 0) {
		mcpCountLbl = "—"
	}
	mcpChev := "›"
	if s.prefs.SidebarSections.MCP {
		mcpChev = "⌄"
	}
	middle = append(middle, sbRow{
		text:   resHeading(mcpChev+" MCP", mcpCountLbl, mcpErrors),
		action: func() { s.toggleSidebarSectionLocked("mcp") },
	})
	if s.prefs.SidebarSections.MCP {
		items := s.resources.MCP
		const vis = 5
		s.sbOffsetMCP = sidebarListOffset(s.sbOffsetMCP, len(items), vis)
		if len(items) == 0 {
			middle = append(middle, sbRow{text: s.pal.paintTone("dim", "none"), list: "mcp"})
		} else {
			spinFrames := []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
			end := min(len(items), s.sbOffsetMCP+vis)
			for i := s.sbOffsetMCP; i < end; i++ {
				srv := items[i]
				active := s.mcpAct.isActive(srv.Name)
				st := s.mcpAct.state(srv.Name)
				warn := st != nil && !st.WarnUntil.IsZero() && now.Before(st.WarnUntil)
				statusStr := ""
				if active {
					ch := string(spinFrames[(now.UnixMilli()/80)%int64(len(spinFrames))])
					statusStr = s.pal.paintTone("accent", ch) + " "
				} else if warn {
					statusStr = s.pal.paintTone("warning", "!") + " "
				}
				glyph := "—"
				tone := "dim"
				if srv.Enabled != nil {
					if *srv.Enabled {
						glyph = "●"
						tone = "muted"
					} else {
						glyph = "○"
					}
				}
				room := max(0, inner-tui.VisibleWidth(glyph)-1-tui.VisibleWidth(statusStr))
				hint := ""
				if s.mcpHintServer == srv.Name && now.Before(s.mcpHintUntil) {
					usedHint := "not used yet"
					if st != nil && !st.LastUsed.IsZero() {
						usedHint = "used " + mcpAge(now.Sub(st.LastUsed)) + " ago"
					}
					if tui.VisibleWidth(srv.Name)+1+tui.VisibleWidth(usedHint) <= room {
						hint = usedHint
					}
				}
				nameFit := tui.TruncateToWidth(srv.Name, room, "…", false)
				left := s.pal.paintTone(tone, glyph+" ") + statusStr + s.pal.paintTone(tone, nameFit)
				rowText := left
				if hint != "" {
					rowText = pairCols(left, s.pal.paintTone("dim", hint), inner)
				}
				srvCopy := srv
				middle = append(middle, sbRow{
					text: rowText,
					list: "mcp",
					action: func() {
						at := time.Now()
						s.mcpHintServer = srvCopy.Name
						s.mcpHintUntil = at.Add(mcpHintDuration)
						s.openSidebarInspectorLocked(srvCopy.Name, mcpDetailsText(srvCopy, s.mcpAct.state(srvCopy.Name), at))
					},
				})
			}
		}
	}

	loadedSkills := 0
	for _, sk := range s.resources.Skills {
		if sk.Loaded {
			loadedSkills++
		}
	}
	skChev := "›"
	if s.prefs.SidebarSections.Skills {
		skChev = "⌄"
	}
	middle = append(middle, sbRow{text: ""}, sbRow{
		text:   resHeading(skChev+" Skills", fmt.Sprintf("%d Loaded", loadedSkills), 0),
		action: func() { s.toggleSidebarSectionLocked("skills") },
	})
	if s.prefs.SidebarSections.Skills {
		items := s.resources.Skills
		const vis = 3
		s.sbOffsetSkills = sidebarListOffset(s.sbOffsetSkills, len(items), vis)
		if len(items) == 0 {
			middle = append(middle, sbRow{text: s.pal.paintTone("dim", "No skill catalog available"), list: "skills"})
		} else {
			end := min(len(items), s.sbOffsetSkills+vis)
			for i := s.sbOffsetSkills; i < end; i++ {
				sk := items[i]
				glyph := "○"
				tone := "dim"
				if sk.Loaded {
					glyph = "●"
					tone = "muted"
				}
				skCopy := sk
				middle = append(middle, sbRow{
					text: s.pal.paintTone(tone, glyph+" "+sk.Name),
					list: "skills",
					action: func() {
						st := "Available; instructions not observed loaded"
						if skCopy.Loaded {
							st = "Instructions observed loaded on this branch"
						}
						s.openSidebarInspectorLocked(skCopy.Name, fmt.Sprintf("%s\nSource: %s\n%s", st, skCopy.Source, skCopy.Path))
					},
				})
			}
		}
	}

	prChev := "›"
	if s.prefs.SidebarSections.Prompts {
		prChev = "⌄"
	}
	middle = append(middle, sbRow{text: ""}, sbRow{
		text:   resHeading(prChev+" Prompts", fmt.Sprintf("%d", len(s.resources.Prompts)), 0),
		action: func() { s.toggleSidebarSectionLocked("prompts") },
	})
	if s.prefs.SidebarSections.Prompts {
		items := s.resources.Prompts
		const vis = 3
		s.sbOffsetPrompts = sidebarListOffset(s.sbOffsetPrompts, len(items), vis)
		if len(items) == 0 {
			middle = append(middle, sbRow{text: s.pal.paintTone("dim", "none"), list: "prompts"})
		} else {
			end := min(len(items), s.sbOffsetPrompts+vis)
			for i := s.sbOffsetPrompts; i < end; i++ {
				pr := items[i]
				prCopy := pr
				middle = append(middle, sbRow{
					text: s.pal.paintTone("muted", pr.Name),
					list: "prompts",
					action: func() {
						desc := prCopy.Description
						if desc == "" {
							desc = "No description"
						}
						s.openSidebarInspectorLocked(prCopy.Name, fmt.Sprintf("%s\nSource: %s\nInvoke as /%s", desc, prCopy.Source, prCopy.Name))
					},
				})
			}
		}
	}

	// Image preview shelf when caret is on an [image-N] token.
	hasImage := s.imagePeekPath != ""
	gaps := 0
	for _, r := range header {
		if r.gap || r.divider {
			gaps++
		}
	}
	slotFrame, slotHeader, slotMiddle, slotImage := sidebarSlots(height, len(header), hasImage, gaps)
	dropGaps := len(header) - slotHeader

	frame := sidebarFrame{}
	addRow := func(r sbRow) {
		y := len(frame.lines)
		if r.divider {
			frame.lines = append(frame.lines, divLine("├"))
		} else {
			frame.lines = append(frame.lines, decorate(r.text))
		}
		if inner > 0 {
			for _, ex := range r.extra {
				frame.hits = append(frame.hits, sidebarHit{y: y, x0: 2 + ex.x0, x1: 2 + ex.x1, action: ex.action})
			}
			if r.action != nil {
				frame.hits = append(frame.hits, sidebarHit{y: y, x0: 2, x1: width - 2, action: r.action})
			}
		}
		if r.list != "" {
			frame.listRows = append(frame.listRows, sidebarListRow{y: y, list: r.list})
		}
	}

	if slotFrame > 0 {
		frame.lines = append(frame.lines, divLine("┌"))
	}
	addedHeader := 0
	for _, r := range header {
		if addedHeader >= slotHeader {
			break
		}
		if (r.gap || r.divider) && dropGaps > 0 {
			dropGaps--
			continue
		}
		addRow(r)
		addedHeader++
	}

	frame.midStart = len(frame.lines)
	frame.midHeight = slotMiddle
	frame.midRows = len(middle)
	s.sbOffsetMiddle = sidebarListOffset(s.sbOffsetMiddle, len(middle), slotMiddle)
	for i := range slotMiddle {
		if s.sbOffsetMiddle+i < len(middle) {
			addRow(middle[s.sbOffsetMiddle+i])
		} else {
			addRow(sbRow{})
		}
	}

	frame.imgStart = len(frame.lines)
	frame.imgHeight = slotImage
	frame.imgPath = s.imagePeekPath
	if slotImage > 0 && hasImage {
		frame.lines = append(frame.lines, decorate(s.pal.headingText("Preview", "mdHeading")))
		if slotImage >= 2 {
			bodyH := max(0, slotImage-2)
			meta := formatImageLocation(s.imagePeekPath, s.imagePeekNum)
			infoRows := []string{
				s.pal.paintTone("text", meta.name),
				s.pal.paintTone("dim", meta.kind+" · "+meta.source),
				s.pal.paintTone("dim", meta.directory),
			}
			for i := range bodyH {
				if i < len(infoRows) {
					frame.lines = append(frame.lines, decorate(infoRows[i]))
				} else {
					frame.lines = append(frame.lines, decorate(""))
				}
			}
			actionsY := len(frame.lines)
			imgPath := s.imagePeekPath
			actionsText := "[copy]"
			if inner >= len("[open] [copy]") {
				actionsText = "[open] [copy]"
				frame.hits = append(frame.hits,
					sidebarHit{y: actionsY, x0: 2, x1: 8, action: func() { s.copyToClipboardWithFeedbackLocked(imgPath) }},
					sidebarHit{y: actionsY, x0: 9, x1: 15, action: func() { s.copyToClipboardWithFeedbackLocked(imgPath) }},
				)
			} else if inner >= len("[copy]") {
				frame.hits = append(frame.hits,
					sidebarHit{y: actionsY, x0: 2, x1: 8, action: func() { s.copyToClipboardWithFeedbackLocked(imgPath) }},
				)
			}
			frame.lines = append(frame.lines, decorate(s.pal.paintTone("muted", actionsText)))
		}
	}

	if slotFrame > 0 {
		frame.lines = append(frame.lines, divLine("└"))
	}
	if len(frame.lines) > height {
		frame.lines = frame.lines[:height]
	}
	return frame
}

// Mouse event parsing (SGR \x1b[<cb;cx;cyM/m and X10 \x1b[M<cb><cx><cy>).
type mouseEvent struct {
	kind   string // "press" | "release" | "drag" | "wheel"
	button string // "left" | "middle" | "right" | ""
	x, y   int    // 0-based screen coordinates
	wheel  int    // +3 up, -3 down
}

func parseMouseEvent(data string) (mouseEvent, bool) {
	if strings.HasPrefix(data, "\x1b[<") && len(data) >= 6 {
		last := data[len(data)-1]
		if last != 'M' && last != 'm' {
			return mouseEvent{}, false
		}
		parts := strings.Split(data[3:len(data)-1], ";")
		if len(parts) != 3 {
			return mouseEvent{}, false
		}
		var cb, cx, cy int
		if _, err := fmt.Sscanf(parts[0], "%d", &cb); err != nil {
			return mouseEvent{}, false
		}
		if _, err := fmt.Sscanf(parts[1], "%d", &cx); err != nil {
			return mouseEvent{}, false
		}
		if _, err := fmt.Sscanf(parts[2], "%d", &cy); err != nil {
			return mouseEvent{}, false
		}
		x := max(0, cx-1)
		y := max(0, cy-1)
		if cb == 64 {
			return mouseEvent{kind: "wheel", x: x, y: y, wheel: 3}, true
		}
		if cb == 65 {
			return mouseEvent{kind: "wheel", x: x, y: y, wheel: -3}, true
		}
		btnCode := cb & 3
		btn := ""
		switch btnCode {
		case 0:
			btn = "left"
		case 1:
			btn = "middle"
		case 2:
			btn = "right"
		}
		if last == 'm' {
			return mouseEvent{kind: "release", button: btn, x: x, y: y}, true
		}
		if cb&32 != 0 {
			return mouseEvent{kind: "drag", button: btn, x: x, y: y}, true
		}
		return mouseEvent{kind: "press", button: btn, x: x, y: y}, true
	}
	if len(data) == 6 && strings.HasPrefix(data, "\x1b[M") {
		cb := int(data[3]) - 32
		x := max(0, int(data[4])-33)
		y := max(0, int(data[5])-33)
		if cb == 64 {
			return mouseEvent{kind: "wheel", x: x, y: y, wheel: 3}, true
		}
		if cb == 65 {
			return mouseEvent{kind: "wheel", x: x, y: y, wheel: -3}, true
		}
		if cb&3 == 3 {
			return mouseEvent{kind: "release", button: "left", x: x, y: y}, true
		}
		if cb&32 != 0 {
			return mouseEvent{kind: "drag", button: "left", x: x, y: y}, true
		}
		if cb&3 == 0 {
			return mouseEvent{kind: "press", button: "left", x: x, y: y}, true
		}
	}
	return mouseEvent{}, false
}

// Sidebar resize helpers matching upstream layout.ts.
func clampSidebarColumns(totalWidth, columns int) int {
	if totalWidth < 60 {
		return 0
	}
	maxW := max(0, totalWidth-32)
	return max(28, min(maxW, columns))
}

func sidebarPercentFromColumns(totalWidth, columns int) *int {
	if totalWidth < 1 {
		return nil
	}
	fallback := clampSidebarColumns(totalWidth, min(40, (totalWidth*20)/100))
	if columns <= 28 && fallback > 28 {
		z := 0
		return &z
	}
	if clampSidebarColumns(totalWidth, columns) == fallback {
		return nil
	}
	pct := max(1, min(80, int(math.Round(float64(columns)/float64(totalWidth)*100))))
	return &pct
}

func (s *session) resizeWidthFromPointerLocked(screenX int) int {
	return clampSidebarColumns(s.cols, s.resizeStartW+s.resizeStartX-screenX)
}

func (s *session) resizeGuideColLocked(screenX int) int {
	w := s.resizeWidthFromPointerLocked(screenX)
	return max(0, s.cols-w)
}
