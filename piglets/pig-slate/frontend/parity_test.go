package frontend

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
	"github.com/MichaelKinsy/PiG/extensions/sdk/tui"
)

func openTestSession(t *testing.T, cols, rows int, prefsJSON string, onEdit func(fe.Edit)) (*session, *bytes.Buffer, string) {
	t.Helper()
	agentDir := t.TempDir()
	t.Setenv("PIG_EXT_HOST_INFO", `{"agentDir":"`+agentDir+`"}`)
	t.Setenv("PIG_CODING_AGENT_DIR", agentDir)
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	if prefsJSON != "" {
		if err := os.WriteFile(filepath.Join(agentDir, "pi-slate.json"), []byte(prefsJSON), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	sess, err := Frontend().Open(fe.Env{
		Out:     &buf,
		Columns: cols,
		Edit:    onEdit,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	s := sess.(*session)
	s.rows = rows
	return s, &buf, agentDir
}

func TestParitySidebarSplitSectionsSparklinesCountdownAndInspector(t *testing.T) {
	s, _, agentDir := openTestSession(t, 120, 40, `{"focused": false, "surfaces": ["editor","sidebar","tool-cards"]}`, nil)

	// Seed global mcp.json, a skill, and a prompt template.
	if err := os.WriteFile(filepath.Join(agentDir, "mcp.json"), []byte(`{"mcpServers":{"github":{"command":"gh-mcp","enabled":true},"slack":{"command":"slack-mcp","enabled":false}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	skillDir := filepath.Join(agentDir, "skills", "deploy-app")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	skillPath := filepath.Join(skillDir, "SKILL.md")
	if err := os.WriteFile(skillPath, []byte("# Deploy\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	promptDir := filepath.Join(agentDir, "prompts")
	if err := os.MkdirAll(promptDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(promptDir, "review.md"), []byte("description: Code review checklist\nCheck everything."), 0o644); err != nil {
		t.Fatal(err)
	}

	s.sessionID = "a1b2c3d4-9999-8888"
	s.perf.recordRate(48.5)
	s.perf.recordRate(62.3)

	hitRate := 75.0
	if err := s.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Insert, Region: fe.RegionMain, ID: "u1", Index: 0, Node: fe.MarkdownText{Role: fe.RoleUser, Text: "check mcp"}},
			{Kind: fe.Insert, Region: fe.RegionMain, ID: "mc1", Index: 1, Node: fe.ToolCard{Name: "mcp__github__list_issues", Header: "mcp__github__list_issues", Status: fe.ToolRunning}},
			{Kind: fe.Insert, Region: fe.RegionMain, ID: "sk1", Index: 2, Node: fe.ToolCard{Name: "read", Arguments: map[string]any{"path": skillPath}, Status: fe.ToolDone}},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "work", Index: 0, Node: fe.Working{Kind: fe.WorkingAgent, Message: "Crafting", StartedAt: time.Now().Add(-5 * time.Second)}},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "ed", Index: 1, Node: fe.Editor{Text: "", Sendable: true}},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "footer", Index: 2, Node: fe.Footer{
				Cwd: "~/work", GitBranch: "main", SessionName: "Parity Run", Model: "claude-sonnet-5.5", ThinkingLevel: "medium",
				ContextUsage:         fe.ContextUsage{Percent: 25, Tokens: 50000, ContextWindow: 200000},
				UsageTotals:          fe.UsageTotals{Input: 2000, Output: 500, CacheRead: 6000, CacheWrite: 0, Cost: 0.45},
				LatestCacheHitRate:   &hitRate,
				LastTurnTokensPerSec: 62.3,
			}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	plain := tui.StripTerminalSequences(strings.Join(s.buildFrameLinesLocked(), "\n"))
	for _, want := range []string{"1 turn", "0:05", "$0.45", "Parity Run", "a1b2c3d4", "SPEED", "62.3", "CACHE", "75%", "› MCP · 1 Enabled", "› Skills · 1 Loaded", "› Prompts · 1"} {
		if !strings.Contains(plain, want) {
			t.Errorf("sidebar missing %q:\n%s", want, plain)
		}
	}

	// Find MCP heading hit and click it to expand MCP section (persists sidebarSections.mcp = true).
	sbW := s.sidebarWidthLocked()
	divider := s.cols - sbW
	mcpRow := -1
	for y, ln := range s.lastSidebarFrame.lines {
		if strings.Contains(tui.StripTerminalSequences(ln), "› MCP") {
			mcpRow = y
			break
		}
	}
	if mcpRow < 0 {
		t.Fatalf("could not locate MCP heading row in sidebar")
	}
	clickSGR := func(x, y int) string { return "\x1b[<0;" + itoa(x+1) + ";" + itoa(y+1) + "M" }
	if !s.HandleInput(clickSGR(divider+4, mcpRow)) {
		t.Fatalf("expected click on MCP section header to be handled")
	}
	expandedPlain := tui.StripTerminalSequences(strings.Join(s.buildFrameLinesLocked(), "\n"))
	if !strings.Contains(expandedPlain, "⌄ MCP") || !strings.Contains(expandedPlain, "github") || !strings.Contains(expandedPlain, "slack") {
		t.Fatalf("expected expanded MCP section with github & slack:\n%s", expandedPlain)
	}

	// Click github row to open sidebar detail inspector modal.
	ghRow := -1
	for y, ln := range s.lastSidebarFrame.lines {
		if strings.Contains(tui.StripTerminalSequences(ln), "github") {
			ghRow = y
			break
		}
	}
	if ghRow < 0 {
		t.Fatalf("could not locate github row")
	}
	if !s.HandleInput(clickSGR(divider+4, ghRow)) {
		t.Fatalf("expected click on github row to open inspector")
	}
	if s.inspector == nil || s.inspector.title != "github" {
		t.Fatalf("expected inspector modal for github, got %+v", s.inspector)
	}
	inspPlain := tui.StripTerminalSequences(strings.Join(s.buildFrameLinesLocked(), "\n"))
	if !strings.Contains(inspPlain, "github") || !strings.Contains(inspPlain, "Esc closes") {
		t.Fatalf("inspector modal not rendered:\n%s", inspPlain)
	}
	// Esc closes inspector.
	if !s.HandleInput("\x1b") || s.inspector != nil {
		t.Fatalf("expected Esc to close inspector modal")
	}
}

func TestParitySidebarMouseDragResizeAndGuide(t *testing.T) {
	s, _, agentDir := openTestSession(t, 120, 40, `{"focused": false}`, nil)
	if err := s.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "ed", Index: 0, Node: fe.Editor{Text: ""}},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "footer", Index: 1, Node: fe.Footer{Cwd: "~/work", Model: "claude-sonnet-5.5"}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	initialW := s.sidebarWidthLocked()
	divider := s.cols - initialW

	// Press on divider handle -> enters resize mode with guide at divider.
	if !s.HandleInput("\x1b[<0;" + itoa(divider+1) + ";10M") {
		t.Fatalf("expected press on divider to start resize")
	}
	if !s.resizingSidebar {
		t.Fatalf("expected resizingSidebar == true")
	}
	// Drag left by 12 cols -> widens sidebar and moves guide column.
	targetX := divider - 12
	if !s.HandleInput("\x1b[<32;" + itoa(targetX+1) + ";10M") {
		t.Fatalf("expected drag event to move resize guide")
	}
	if s.resizeGuideCol != targetX {
		t.Fatalf("expected resizeGuideCol=%d, got %d", targetX, s.resizeGuideCol)
	}
	guideFrame := strings.Join(s.buildFrameLinesLocked(), "\n")
	if !strings.Contains(guideFrame, fgHex(s.pal.accent)+"│") {
		t.Fatalf("expected accent ResizeGuide │ in frame during drag")
	}
	// Release -> commits width and persists sidebarPercent to pi-slate.json.
	if !s.HandleInput("\x1b[<0;" + itoa(targetX+1) + ";10m") {
		t.Fatalf("expected release to commit resize")
	}
	if s.resizingSidebar {
		t.Fatalf("expected resizingSidebar == false after release")
	}
	if newW := s.sidebarWidthLocked(); newW <= initialW {
		t.Fatalf("expected sidebar width to grow after left drag: initial=%d new=%d", initialW, newW)
	}
	data, err := os.ReadFile(filepath.Join(agentDir, "pi-slate.json"))
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["sidebarPercent"]; !ok {
		t.Fatalf("expected sidebarPercent persisted in pi-slate.json: %s", string(data))
	}
}

func TestParityComposerFrameOverflowEffortColorsModelDisplayAndFooterSuppress(t *testing.T) {
	prefs := `{
		"focused": false,
		"effortBorderColor": true,
		"surfaces": ["editor", "sidebar", "footer"],
		"modelDisplay": {
			"stripPrefixes": ["anthropic/"],
			"providerAliases": {"github-copilot": "copilot"},
			"providerSuffix": true
		}
	}`
	s, _, agentDir := openTestSession(t, 120, 24, prefs, nil)
	if err := os.WriteFile(filepath.Join(agentDir, "mcp.json"), []byte(`{"mcpServers":{"docs":{"command":"d","enabled":true},"db":{"command":"db","enabled":true}}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	longLines := make([]string, 14)
	for i := range longLines {
		longLines[i] = "line " + itoa(i+1)
	}
	longText := strings.Join(longLines, "\n")
	if err := s.Apply(fe.Frame{
		Theme: &fe.Theme{
			Name: "tokyo-night",
			Dark: true,
			Colors: map[string]string{
				"border":          "#3b4261",
				"accent":          "#7aa2f7",
				"thinkingOff":     "#3b4261",
				"thinkingMinimal": "#414c70",
				"thinkingLow":     "#48557f",
				"thinkingMedium":  "#4f6191",
				"thinkingHigh":    "#576ca3",
				"thinkingXhigh":   "#5f79b7",
				"thinkingMax":     "#6785ca",
			},
		},
		Ops: []fe.Op{
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "ed", Index: 0, Node: fe.Editor{Text: longText, Cursor: 0, Sendable: true}},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "footer", Index: 1, Node: fe.Footer{
				Cwd: "~/proj", GitBranch: "feat", Model: "anthropic/claude-sonnet-5.5", Provider: "github-copilot", ThinkingLevel: "xhigh",
				ContextUsage:         fe.ContextUsage{Percent: 18, Tokens: 18000, ContextWindow: 100000},
				LastTurnTokensPerSec: 44,
			}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	frameANSI := strings.Join(s.buildFrameLinesLocked(), "\n")
	plain := tui.StripTerminalSequences(frameANSI)
	// 7-stop effort color (thinkingXhigh = #5f79b7)
	if !strings.Contains(frameANSI, fgHex("#5f79b7")) {
		t.Errorf("expected thinkingXhigh effort border color #5f79b7 in composer frame")
	}
	// Overflow counter ↓ N more, focused-mode 2 mcp, live token rate ↑↓44, modelDisplay stripped + aliased
	for _, want := range []string{"↓ ", " more", "2 mcp", "↑↓44", "claude-sonnet-5.5 (copilot)"} {
		if !strings.Contains(plain, want) {
			t.Errorf("composer frame missing %q:\n%s", want, plain)
		}
	}
	// Footer surface owned -> host 2-line footer suppressed
	if strings.Contains(plain, "~/proj (feat)") {
		t.Errorf("expected host 2-line footer to be suppressed when 'footer' surface is owned:\n%s", plain)
	}
	// Wheel scroll down over composer -> increments editorScrollOffset and reveals ↑ N more
	if !s.HandleInput("\x1b[<65;10;" + itoa(s.editorDockStartRow+2) + "M") {
		t.Fatalf("expected wheel down over composer to scroll composer")
	}
	scrolledPlain := tui.StripTerminalSequences(strings.Join(s.buildFrameLinesLocked(), "\n"))
	if !strings.Contains(scrolledPlain, "↑ 1 more") {
		t.Errorf("expected '↑ 1 more' after composer wheel scroll:\n%s", scrolledPlain)
	}
}

func TestParityComposerSelectionAndImagePlaceholders(t *testing.T) {
	var edits []fe.Edit
	s, buf, agentDir := openTestSession(t, 120, 36, `{"focused": false, "shortcuts": {"clear-prompt": "ctrl+k"}}`, func(e fe.Edit) {
		edits = append(edits, e)
	})

	// Create a real temp PNG file for image placeholder testing.
	imgPath := filepath.Join(t.TempDir(), "shot.png")
	if err := os.WriteFile(imgPath, []byte("\x89PNG\r\n\x1a\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := s.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "ed", Index: 0, Node: fe.Editor{Text: "hello world", Cursor: 11, Sendable: true}},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "footer", Index: 1, Node: fe.Footer{Cwd: "~/work", Model: "claude-sonnet-5.5"}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Ctrl+A selects all -> renders reverse video around prompt text.
	if !s.HandleInput("\x01") || !s.editorSelected {
		t.Fatalf("expected Ctrl+A to activate whole-prompt selection")
	}
	selANSI := strings.Join(s.buildFrameLinesLocked(), "\n")
	if !strings.Contains(selANSI, "\x1b[7mh\x1b[27m") {
		t.Errorf("expected select-all reverse highlight on prompt characters")
	}

	// 2. Ctrl+C copies prompt via OSC 52 and shows "Copied" feedback without clearing.
	buf.Reset()
	if !s.HandleInput("\x03") {
		t.Fatalf("expected Ctrl+C to copy non-empty prompt")
	}
	if !strings.Contains(buf.String(), "\x1b]52;c;") {
		t.Errorf("expected OSC 52 clipboard sequence on Ctrl+C")
	}
	if !strings.Contains(tui.StripTerminalSequences(strings.Join(s.buildFrameLinesLocked(), "\n")), "Copied") {
		t.Errorf("expected 'Copied' feedback in composer top border")
	}

	// 3. Typing a character while selected replaces the entire prompt.
	if !s.HandleInput("x") {
		t.Fatalf("expected typing while selected to be handled")
	}
	if len(edits) != 1 || edits[0].From != 0 || edits[0].To != 11 || edits[0].Text != "x" {
		t.Fatalf("expected replace-on-type edit, got %+v", edits)
	}

	// 4. Configured clear-prompt shortcut (ctrl+k) clears prompt.
	if !s.HandleInput("\x0b") {
		t.Fatalf("expected ctrl+k clear-prompt shortcut to be handled")
	}
	if len(edits) != 2 || edits[1].Text != "" || edits[1].To != 11 {
		t.Fatalf("expected clear-prompt edit, got %+v", edits)
	}

	// 5. Bracketed paste of image path rewrites to [image-1] and persists pi-slate-images.json.
	if !s.HandleInput("\x1b[200~" + imgPath + "\x1b[201~") {
		t.Fatalf("expected bracketed paste of image path to be intercepted")
	}
	if len(edits) != 3 || edits[2].Text != "[image-1]" {
		t.Fatalf("expected [image-1] rewrite edit, got %+v", edits)
	}
	if _, err := os.Stat(filepath.Join(agentDir, "pi-slate-images.json")); err != nil {
		t.Fatalf("expected pi-slate-images.json persisted: %v", err)
	}

	// 6. Editor with [image-1] at caret start: highlights whole token + shows sidebar ImagePeek + atomic delete.
	if err := s.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Update, Region: fe.RegionDock, ID: "ed", Node: fe.Editor{Text: "look [image-1] here", Cursor: 5, Sendable: true}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	imgFrameANSI := strings.Join(s.buildFrameLinesLocked(), "\n")
	if !strings.Contains(imgFrameANSI, "\x1b[7m[\x1b[27m\x1b[7mi\x1b[27m") {
		t.Errorf("expected whole [image-1] token reverse-highlighted when caret is on '['")
	}
	imgPlain := tui.StripTerminalSequences(imgFrameANSI)
	if !strings.Contains(imgPlain, "Preview") || !strings.Contains(imgPlain, "shot.png") || !strings.Contains(imgPlain, "[copy]") {
		t.Errorf("expected sidebar ImagePeek shelf when caret is on [image-1]:\n%s", imgPlain)
	}

	// Forward delete at token start deletes whole [image-1] atomically.
	edits = nil
	if !s.HandleInput("\x1b[3~") {
		t.Fatalf("expected forward delete on [image-1] to be handled atomically")
	}
	if len(edits) != 1 || edits[0].From != 5 || edits[0].To != 14 || edits[0].Text != "" {
		t.Fatalf("expected atomic delete of [image-1] [5,14), got %+v", edits)
	}

	// Cursor placed inside [image-1] snaps out on Apply.
	edits = nil
	if err := s.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Update, Region: fe.RegionDock, ID: "ed", Node: fe.Editor{Text: "look [image-1] here", Cursor: 8, Sendable: true}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if len(edits) != 1 || edits[0].Cursor != 5 {
		t.Fatalf("expected interior cursor 8 to snap to token start 5, got %+v", edits)
	}
}

func TestParityClaudeToolStyleAndPersistentTurnReceipts(t *testing.T) {
	s, _, _ := openTestSession(t, 120, 40, `{"focused": true, "toolStyle": "claudecode"}`, nil)

	// Turn 1: working -> completed with bash + read tool calls.
	if err := s.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Insert, Region: fe.RegionMain, ID: "u1", Index: 0, Node: fe.MarkdownText{Role: fe.RoleUser, Text: "turn one"}},
			{Kind: fe.Insert, Region: fe.RegionMain, ID: "t1", Index: 1, Node: fe.ToolCard{
				Name: "bash", Arguments: map[string]any{"command": "echo hi", "timeout": 10}, Status: fe.ToolDone, Output: "hi\n", Elapsed: 420 * time.Millisecond,
			}},
			{Kind: fe.Insert, Region: fe.RegionMain, ID: "a1", Index: 2, Node: fe.AssistantTurn{Parts: []fe.AssistantPart{{Markdown: &fe.MarkdownText{Role: fe.RoleAssistant, Text: "first reply"}}}}},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "w1", Index: 0, Node: fe.Working{Kind: fe.WorkingAgent, StartedAt: time.Now().Add(-2 * time.Second)}},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "ed", Index: 1, Node: fe.Editor{Text: ""}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	// End turn 1.
	if err := s.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Remove, Region: fe.RegionDock, ID: "w1"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Turn 2: working -> completed.
	if err := s.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Insert, Region: fe.RegionMain, ID: "u2", Index: 3, Node: fe.MarkdownText{Role: fe.RoleUser, Text: "turn two"}},
			{Kind: fe.Insert, Region: fe.RegionMain, ID: "a2", Index: 4, Node: fe.AssistantTurn{Parts: []fe.AssistantPart{{Markdown: &fe.MarkdownText{Role: fe.RoleAssistant, Text: "second reply"}}}}},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "w2", Index: 0, Node: fe.Working{Kind: fe.WorkingAgent, StartedAt: time.Now().Add(-3 * time.Second)}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Remove, Region: fe.RegionDock, ID: "w2"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	plain := tui.StripTerminalSequences(strings.Join(s.buildFrameLinesLocked(), "\n"))
	// Claude Code tool card style for bash.
	if !strings.Contains(plain, "✓ Bash (echo hi)") || !strings.Contains(plain, "└ 1 line · timeout=10s · 420ms") {
		t.Errorf("expected Claude Code bash tool card in claudecode mode:\n%s", plain)
	}
	// Two persistent turn-completion receipts (one after turn 1, one after turn 2).
	if count := strings.Count(plain, "Worked for "); count != 2 {
		t.Errorf("expected 2 persistent 'Worked for' receipts across 2 turns, got %d:\n%s", count, plain)
	}
}

func TestParityPerGroupMouseClickToggle(t *testing.T) {
	s, _, _ := openTestSession(t, 120, 30, `{"focused": true, "toolStyle": "default"}`, nil)
	if err := s.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Insert, Region: fe.RegionMain, ID: "u1", Index: 0, Node: fe.MarkdownText{Role: fe.RoleUser, Text: "step 1"}},
			{Kind: fe.Insert, Region: fe.RegionMain, ID: "r1", Index: 1, Node: fe.ToolCard{Name: "read", Arguments: map[string]any{"path": "a.go"}, Status: fe.ToolDone}},
			{Kind: fe.Insert, Region: fe.RegionMain, ID: "r2", Index: 2, Node: fe.ToolCard{Name: "read", Arguments: map[string]any{"path": "b.go"}, Status: fe.ToolDone}},
			{Kind: fe.Insert, Region: fe.RegionMain, ID: "a1", Index: 3, Node: fe.AssistantTurn{Parts: []fe.AssistantPart{{Markdown: &fe.MarkdownText{Role: fe.RoleAssistant, Text: "mid"}}}}},
			{Kind: fe.Insert, Region: fe.RegionMain, ID: "r3", Index: 4, Node: fe.ToolCard{Name: "read", Arguments: map[string]any{"path": "c.go"}, Status: fe.ToolDone}},
			{Kind: fe.Insert, Region: fe.RegionMain, ID: "r4", Index: 5, Node: fe.ToolCard{Name: "read", Arguments: map[string]any{"path": "d.go"}, Status: fe.ToolDone}},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "ed", Index: 0, Node: fe.Editor{Text: ""}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	lines := s.buildFrameLinesLocked()
	if len(s.toolGroupHits) != 2 {
		t.Fatalf("expected 2 tool group hits, got %d", len(s.toolGroupHits))
	}
	firstRow := s.toolGroupHits[0].rowIdx - s.lastVisibleStart
	if firstRow < 0 || firstRow >= len(lines) {
		t.Fatalf("invalid firstRow %d", firstRow)
	}
	// Click only the first group header -> expands group 1 (a.go, b.go) while group 2 (c.go, d.go) stays collapsed.
	if !s.HandleInput("\x1b[<0;3;" + itoa(firstRow+1) + "M") {
		t.Fatalf("expected click on first group header to toggle it")
	}
	plain := tui.StripTerminalSequences(strings.Join(s.buildFrameLinesLocked(), "\n"))
	if !strings.Contains(plain, "a.go") || !strings.Contains(plain, "b.go") {
		t.Errorf("expected first group expanded:\n%s", plain)
	}
	if strings.Contains(plain, "c.go") || strings.Contains(plain, "d.go") {
		t.Errorf("expected second group to remain collapsed:\n%s", plain)
	}
}

func TestParitySelectorToastAndAutocompleteColumns(t *testing.T) {
	s, _, _ := openTestSession(t, 120, 40, `{"focused": true}`, nil)

	selLines := s.renderSelectorLocked(fe.Selector{
		Title:    "Slate",
		Selected: "0",
		Items: []fe.SelectorItem{
			{ID: "0", Label: "Surfaces"},
			{ID: "1", Label: "Report a bug"},
		},
	}, 120)
	selPlain := make([]string, len(selLines))
	for i, l := range selLines {
		selPlain[i] = tui.StripTerminalSequences(l)
	}
	if selPlain[0] != strings.Repeat("─", 120) || selPlain[len(selPlain)-1] != strings.Repeat("─", 120) {
		t.Errorf("expected full-width top/bottom rules, got top=%q bot=%q", selPlain[0], selPlain[len(selPlain)-1])
	}
	if selPlain[2] != " Slate" || selPlain[4] != " → Surfaces" || selPlain[5] != "   Report a bug" {
		t.Errorf("unexpected selector rows: %q", selPlain)
	}
	if selPlain[7] != " ↑↓ navigate  enter select  escape/ctrl+c cancel" {
		t.Errorf("unexpected selector hint row: %q", selPlain[7])
	}

	infoLines := s.renderToastLocked(fe.Toast{Level: fe.ToastInfo, Text: "Header logo set to original"}, 120)
	if len(infoLines) != 2 || infoLines[0] != "" || tui.StripTerminalSequences(infoLines[1]) != " Header logo set to original" || !strings.Contains(infoLines[1], "\x1b[2m") {
		t.Errorf("unexpected info toast: %#v", infoLines)
	}
	warnLines := s.renderToastLocked(fe.Toast{Level: fe.ToastWarning, Text: "Config invalid"}, 120)
	if len(warnLines) != 2 || tui.StripTerminalSequences(warnLines[1]) != " Warning: Config invalid" || !strings.Contains(warnLines[1], fgHex(s.pal.warning)) {
		t.Errorf("unexpected warning toast: %#v", warnLines)
	}
	errLines := s.renderToastLocked(fe.Toast{Level: fe.ToastError, Text: "Failed"}, 120)
	if len(errLines) != 2 || tui.StripTerminalSequences(errLines[1]) != " Error: Failed" || !strings.Contains(errLines[1], fgHex(s.pal.errorCol)) {
		t.Errorf("unexpected error toast: %#v", errLines)
	}

	acLines := s.renderAutocompleteLocked(&fe.Autocomplete{
		Kind:       fe.AutocompleteMention,
		IsMention:  true,
		Prefix:     "@no",
		Selected:   0,
		Total:      1,
		MaxVisible: 5,
		Items:      []fe.AutocompleteItem{{Value: "notes.txt", Label: "notes.txt", Description: "notes.txt"}},
	}, 120)
	if len(acLines) != 1 {
		t.Fatalf("expected 1 autocomplete line, got %d", len(acLines))
	}
	wantMention := "    → notes.txt                       notes.txt"
	if got := tui.StripTerminalSequences(acLines[0]); got != wantMention {
		t.Errorf("file_mention column mismatch:\n got: %q\nwant: %q", got, wantMention)
	}
}

func TestParityComposerPasteClickToggleAndExpandedCopy(t *testing.T) {
	var edits []fe.Edit
	s, buf, _ := openTestSession(t, 120, 40, `{"focused": true}`, func(e fe.Edit) {
		edits = append(edits, e)
	})
	pastes := map[int]string{1: "line1\nline2\nline3"}
	initial := "see [paste #1 +3 lines] here"
	if err := s.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "ed", Index: 0, Node: fe.Editor{
				Text:     initial,
				Cursor:   len(initial),
				Sendable: true,
				Pastes:   pastes,
			}},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "footer", Index: 1, Node: fe.Footer{Cwd: "~/work", Model: "claude-sonnet-5.5"}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Copy expands [paste #1 +3 lines] to the pasted body (OSC 52).
	buf.Reset()
	if !s.HandleInput("\x03") {
		t.Fatalf("expected Ctrl+C to copy prompt")
	}
	if got := expandPasteMarkers(initial, pastes); got != "see line1\nline2\nline3 here" {
		t.Fatalf("expandPasteMarkers = %q, want expanded body", got)
	}

	// Left-click inside [paste #1 +3 lines] expands it via env.Edit.
	clickRow := s.editorDockStartRow + 1
	clickCol := 4 + len("see [paste")
	clickSGR := "\x1b[<0;" + itoa(clickCol+1) + ";" + itoa(clickRow+1) + "M"
	if !s.HandleInput(clickSGR) {
		t.Fatalf("expected click on [paste #1] token to be handled")
	}
	if len(edits) != 1 || edits[0].Text != "line1\nline2\nline3" {
		t.Fatalf("expected paste expansion edit, got %+v", edits)
	}

	// Apply the expanded buffer and click again inside the revealed range to collapse back.
	expanded := "see line1\nline2\nline3 here"
	if err := s.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Update, Region: fe.RegionDock, ID: "ed", Node: fe.Editor{
				Text:     expanded,
				Cursor:   edits[0].Cursor,
				Sendable: true,
				Pastes:   pastes,
			}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	clickRow = s.editorDockStartRow + 1
	clickCol = 4 + len("see lin")
	clickSGR = "\x1b[<0;" + itoa(clickCol+1) + ";" + itoa(clickRow+1) + "M"
	if !s.HandleInput(clickSGR) {
		t.Fatalf("expected second click on revealed paste body to collapse it")
	}
	if len(edits) != 2 || edits[1].Text != "[paste #1 +3 lines]" {
		t.Fatalf("expected paste collapse edit back to token, got %+v", edits)
	}
}

func itoa(n int) string {
	return strconv.Itoa(n)
}
