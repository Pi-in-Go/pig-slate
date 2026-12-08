package frontend

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
	"github.com/MichaelKinsy/PiG/extensions/sdk/tui"
	"github.com/MichaelKinsy/pigpen/piglets/pig-tern/frontend/terntest"
	"github.com/stencil-hq/tern-sdk/go/tern"
)

func TestTernNativeBrandWelcomeAndStructuredTranscript(t *testing.T) {
	host := terntest.NewHost(t)
	host.OpenReady(Frontend(), nil)

	// Startup header becomes pig-slate's branded welcome card.
	ops := host.ApplyOps(fe.Op{
		Kind:   fe.Insert,
		Region: fe.RegionMain,
		ID:     "header",
		Index:  0,
		Node: fe.Lines{
			Lines: []string{"  pig v0.9.0", "  ctrl+o expand · esc interrupt"},
			Click: &fe.Area{Row: 0, Column: 0, Rows: 2, Columns: 6},
		},
	})
	welcomes := terntest.NodesByRole(ops, "slate.welcome")
	if len(welcomes) != 1 {
		t.Fatalf("expected 1 slate.welcome node, got %d in %#v", len(welcomes), ops)
	}
	if welcomes[0]["k"] != tern.KindCard {
		t.Fatalf("welcome kind = %v, want %q", welcomes[0]["k"], tern.KindCard)
	}
	if got := terntest.StringProp(welcomes[0], "head"); !strings.Contains(got, "pig-slate") {
		t.Fatalf("welcome head = %q, want pig-slate brand", got)
	}

	// Structured transcript options are advertised through Or().
	st, ok := host.Session().(fe.StructuredTranscriptSession)
	if !ok {
		t.Fatalf("session %T does not implement StructuredTranscriptSession", host.Session())
	}
	opts := st.StructuredTranscript()
	if !opts.Toasts || !opts.AssistantTurns || !opts.FormCards {
		t.Fatalf("StructuredTranscript = %+v, want all true", opts)
	}

	// Toast, AssistantTurn, and FormCard render natively.
	ops = host.ApplyOps(
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "toast1",
			Index:  1,
			Node:   fe.Toast{Level: fe.ToastWarning, Text: "Config reloaded", Source: "pi-slate"},
		},
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "turn1",
			Index:  2,
			Node: fe.AssistantTurn{
				Parts: []fe.AssistantPart{
					{ID: "th", Thinking: &fe.Thinking{Text: "checking files"}},
					{ID: "md", Markdown: &fe.MarkdownText{Role: fe.RoleAssistant, Text: "All good."}},
				},
			},
		},
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "form1",
			Index:  3,
			Node: fe.FormCard{
				FormID: "f1",
				Title:  "Confirm action",
				Sections: []fe.FormSection{{
					Fields: []fe.FormField{{ID: "note", Label: "Note", Kind: "text"}},
				}},
			},
		},
	)
	if toasts := terntest.NodesByKind(ops, tern.KindToast); len(toasts) == 0 {
		t.Fatalf("expected native toast node in %#v", ops)
	}
	if turns := terntest.NodesByRole(ops, "pig.assistant"); len(turns) != 1 {
		t.Fatalf("expected native pig.assistant turn, got %d", len(turns))
	}
	if forms := terntest.NodesByRole(ops, "pig.form"); len(forms) != 1 {
		t.Fatalf("expected native pig.form card, got %d", len(forms))
	}
}

func TestTernNativeToolCards(t *testing.T) {
	host := terntest.NewHost(t)
	host.OpenReady(Frontend(), nil)

	ops := host.ApplyOps(
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "t-edit",
			Index:  0,
			Node: fe.ToolCard{
				Name:      "edit",
				Arguments: map[string]any{"path": "notes.txt"},
				Status:    fe.ToolDone,
				Diff:      &fe.Diff{Path: "notes.txt", Text: "@@ -1 +1 @@\n-old\n+new\n"},
			},
		},
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "t-bash",
			Index:  1,
			Node: fe.ToolCard{
				Name:      "bash",
				Arguments: map[string]any{"command": "echo hi", "timeout": 10},
				Status:    fe.ToolDone,
				Elapsed:   1500 * time.Millisecond,
				Output:    "hi\n",
			},
		},
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "t-read",
			Index:  2,
			Node: fe.ToolCard{
				Name:      "read",
				Arguments: map[string]any{"path": "main.go", "offset": 10, "limit": 5},
				Status:    fe.ToolDone,
				Output:    "line1\nline2\n",
			},
		},
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "t-grep",
			Index:  3,
			Node: fe.ToolCard{
				Name:      "grep",
				Arguments: map[string]any{"pattern": "TODO", "path": "src"},
				Status:    fe.ToolDone,
				Output:    "src/a.go:1:TODO\n",
			},
		},
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "t-ls",
			Index:  4,
			Node: fe.ToolCard{
				Name:      "ls",
				Arguments: map[string]any{"path": "."},
				Status:    fe.ToolDone,
				Output:    "README.md\nsrc/\nsrc/main.go\n",
			},
		},
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "t-recall",
			Index:  5,
			Node: fe.ToolCard{
				Name:      "recall",
				Arguments: map[string]any{"query": "auth flow"},
				Status:    fe.ToolDone,
				Output:    "## Auth\nUses OAuth2.",
			},
		},
	)

	// Edit card: tool[slate.tool.edit] with native diff child.
	editCard := terntest.NodeByID(ops, "n.t-edit")
	if editCard == nil || editCard["k"] != tern.KindTool || terntest.StringProp(editCard, "role") != "slate.tool.edit" ||
		terntest.StringProp(editCard, "title") != "Edit" || terntest.StringProp(editCard, "target") != "notes.txt" {
		t.Fatalf("edit card = %#v", editCard)
	}
	diffNode := terntest.NodeByID(ops, "n.t-edit.diff")
	if diffNode == nil || diffNode["k"] != tern.KindDiff || terntest.StringProp(diffNode, "path") != "notes.txt" {
		t.Fatalf("edit diff child = %#v", diffNode)
	}

	// Bash card: tool[slate.tool.bash] with command target and code output child.
	bashCard := terntest.NodeByID(ops, "n.t-bash")
	if bashCard == nil || bashCard["k"] != tern.KindTool || terntest.StringProp(bashCard, "role") != "slate.tool.bash" ||
		terntest.StringProp(bashCard, "title") != "Bash" || terntest.StringProp(bashCard, "target") != "echo hi" ||
		terntest.StringProp(bashCard, "targetKind") != "command" {
		t.Fatalf("bash card = %#v", bashCard)
	}
	bashOut := terntest.NodeByID(ops, "n.t-bash.out")
	if bashOut == nil || bashOut["k"] != tern.KindCode || terntest.StringProp(bashOut, "text") != "hi\n" {
		t.Fatalf("bash output child = %#v", bashOut)
	}

	// Read card: tool[slate.tool.read] with range-formatted target.
	readCard := terntest.NodeByID(ops, "n.t-read")
	if readCard == nil || terntest.StringProp(readCard, "role") != "slate.tool.read" ||
		terntest.StringProp(readCard, "target") != "main.go:10-14" {
		t.Fatalf("read card = %#v", readCard)
	}

	// Grep card: tool[slate.tool.grep] with pattern targetKind.
	grepCard := terntest.NodeByID(ops, "n.t-grep")
	if grepCard == nil || terntest.StringProp(grepCard, "role") != "slate.tool.grep" ||
		terntest.StringProp(grepCard, "targetKind") != "pattern" {
		t.Fatalf("grep card = %#v", grepCard)
	}

	// Ls card: delegates to pig-tern's native tree builder on success.
	lsTree := terntest.NodeByID(ops, "n.t-ls.tree")
	if lsTree == nil || lsTree["k"] != tern.KindTree {
		t.Fatalf("ls tree child = %#v", lsTree)
	}

	// Recall card: tool[slate.tool.recall] with markdown body.
	recallOut := terntest.NodeByID(ops, "n.t-recall.out")
	if recallOut == nil || recallOut["k"] != tern.KindMd {
		t.Fatalf("recall md child = %#v", recallOut)
	}
}

func TestTernNativeSidebarAutocompleteAndWorkingStop(t *testing.T) {
	host := terntest.NewHost(t)
	host.OpenReady(Frontend(), nil)

	// Insert editor with autocomplete, interruptible working row, and footer (137 cols >= 100 triggers sidebar).
	ops := host.ApplyOps(
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionDock,
			ID:     "working",
			Index:  0,
			Node:   fe.Working{Message: "Thinking…", Interruptible: true},
		},
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionDock,
			ID:     "editor",
			Index:  1,
			Node: fe.Editor{
				Text:     "/sl",
				Cursor:   3,
				Sendable: true,
				Autocomplete: &fe.Autocomplete{
					Prefix:   "/sl",
					Selected: 0,
					Total:    1,
					Items: []fe.AutocompleteItem{
						{Value: "/slate", Label: "/slate", Description: "Open Slate settings"},
					},
				},
			},
		},
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionDock,
			ID:     "footer",
			Index:  2,
			Node: fe.Footer{
				SessionName:   "Refactor",
				Cwd:           "~/demo",
				GitBranch:     "main",
				Model:         "claude-sonnet-4",
				ThinkingLevel: "high",
				ContextUsage:  fe.ContextUsage{Percent: 42, Tokens: 42000, ContextWindow: 100000},
				UsageTotals:   fe.UsageTotals{Input: 1000, Output: 500, CacheRead: 800, Cost: 0.12},
			},
		},
	)

	// Side region overlay docked on right with kv, meter, and stats.
	side := terntest.NodeByID(ops, "layer.side")
	if side == nil || side["k"] != tern.KindOverlay ||
		terntest.StringProp(side, "side") != "right" ||
		terntest.StringProp(side, "role") != "slate.sidebar" {
		t.Fatalf("side region overlay = %#v", side)
	}
	if kv := terntest.NodeByID(ops, "layer.side.session"); kv == nil || kv["k"] != tern.KindKV {
		t.Fatalf("sidebar session kv = %#v", kv)
	}
	if meter := terntest.NodeByID(ops, "layer.side.context"); meter == nil || meter["k"] != tern.KindMeter {
		t.Fatalf("sidebar context meter = %#v", meter)
	}
	if stats := terntest.NodeByID(ops, "layer.side.usage"); stats == nil || stats["k"] != tern.KindStats {
		t.Fatalf("sidebar usage stats = %#v", stats)
	}

	// Native autocomplete overlay list.
	if ac := terntest.NodesByRole(ops, "pig.autocomplete"); len(ac) != 1 {
		t.Fatalf("expected 1 pig.autocomplete overlay, got %d", len(ac))
	}

	// Interruptible working row exposes a Stop button that calls Env.Interrupt.
	stopBtn := terntest.NodeByID(ops, "dock.working.stop")
	if stopBtn == nil || stopBtn["k"] != tern.KindButton {
		t.Fatalf("expected dock.working.stop button, got %#v", stopBtn)
	}
	host.Event(`{"ev":"action","sf":"pig","id":"dock.working.stop","act":"click"}`)
	host.Eventually("working Stop button to invoke Env.Interrupt", func() bool {
		return host.Interrupts() == 1
	})
}

func TestTernNonTernAndOptOuts(t *testing.T) {
	front := Frontend()

	// Outside Tern, Frontend opens Slate's ANSI session directly.
	var buf bytes.Buffer
	tmpAgent := t.TempDir()
	nonTernHost := terntest.NewHost(t)
	env := nonTernHost.NonTernEnv(map[string]string{"PIG_CODING_AGENT_DIR": tmpAgent})
	env.Out = &buf
	env.Columns = 100
	sess, err := front.Open(env)
	if err != nil || sess == nil {
		t.Fatalf("expected ANSI session outside Tern, got (%v, %v)", sess, err)
	}
	if _, ok := sess.(*session); !ok {
		t.Fatalf("outside Tern expected *session (ANSI), got %T", sess)
	}
	_ = sess.Close()

	// Inside Tern with PIG_TUI_NATIVE=0, native declines and Slate ANSI opens.
	buf.Reset()
	optOutHost := terntest.NewHost(t)
	optOutEnv := optOutHost.Env(map[string]string{
		"PIG_TUI_NATIVE":       "0",
		"PIG_CODING_AGENT_DIR": tmpAgent,
	})
	optOutEnv.Out = &buf
	optOutEnv.Columns = 100
	sess, err = front.Open(optOutEnv)
	if err != nil || sess == nil {
		t.Fatalf("expected ANSI session under PIG_TUI_NATIVE=0, got (%v, %v)", sess, err)
	}
	if _, ok := sess.(*session); !ok {
		t.Fatalf("under PIG_TUI_NATIVE=0 expected *session (ANSI), got %T", sess)
	}
	_ = sess.Close()

	// Inside Tern with PIG_SLATE_STOCK_TUI=1, both native and Slate ANSI decline (stock PiG TUI).
	stockHost := terntest.NewHost(t)
	sess, err = front.Open(stockHost.Env(map[string]string{"PIG_SLATE_STOCK_TUI": "1"}))
	if err != nil || sess != nil {
		t.Fatalf("under PIG_SLATE_STOCK_TUI=1 in Tern expected (nil, nil), got (%v, %v)", sess, err)
	}
}

func TestTernMidRunFallbackHandsOverToANSI(t *testing.T) {
	host := terntest.NewHost(t)
	tmpAgent := t.TempDir()
	host.OpenReady(Frontend(), map[string]string{"PIG_CODING_AGENT_DIR": tmpAgent})

	// Apply a frame natively while Tern is connected.
	_ = host.ApplyOps(
		fe.Op{Kind: fe.Insert, Region: fe.RegionMain, ID: "u1", Index: 0, Node: fe.MarkdownText{Role: fe.RoleUser, Text: "hello fallback"}},
		fe.Op{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Text: "draft", Sendable: true}},
	)
	host.Out().Take()

	// Simulate Tern closing the surface mid-run ("gone" on surface "pig").
	host.Event(`{"ev":"gone","ids":["pig"]}`)

	// Wait until the next owner-loop Apply switches to Slate's ANSI session and paints the replayed frame.
	host.Eventually("mid-run ANSI fallback output", func() bool {
		_ = host.Session().Apply(fe.Frame{
			Ops: []fe.Op{{
				Kind:   fe.Update,
				Region: fe.RegionDock,
				ID:     "editor",
				Node:   fe.Editor{Text: "draft after fallback", Sendable: true},
			}},
		})
		plain := tui.StripTerminalSequences(host.Out().Peek())
		return strings.Contains(plain, "hello fallback") && strings.Contains(plain, "draft after fallback")
	})

	// Original Env.Fallback must not have fired because Slate's ANSI fallback took over cleanly.
	if fbs := host.Fallbacks(); len(fbs) != 0 {
		t.Fatalf("unexpected outer Env.Fallback calls: %v", fbs)
	}
}

func TestTernNativeFooterFilterHidesTrustStatusAndSidebarLoadsTrustedProjectEntries(t *testing.T) {
	agentDir := t.TempDir()
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".pi", "skills", "proj-skill"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".pi", "mcp.json"), []byte(`{"mcpServers":{"projSrv":{"command":"p","enabled":true}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".pi", "skills", "proj-skill", "SKILL.md"), []byte("# Skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	host := terntest.NewHost(t)
	host.OpenReady(Frontend(), map[string]string{
		"PIG_CODING_AGENT_DIR": agentDir,
		"PI_CODING_AGENT_DIR":  agentDir,
	})

	ops := host.ApplyOps(
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionDock,
			ID:     "footer",
			Index:  0,
			Node: fe.Footer{
				Cwd:               repo,
				Model:             "claude-sonnet-4",
				ExtensionStatuses: []string{statusValProjectTrusted, "visible-status"},
			},
		},
	)

	// Status strip must not contain the internal trust bridge token, while keeping other statuses.
	rawJSON, err := json.Marshal(ops)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawJSON), statusValProjectTrusted) || strings.Contains(string(rawJSON), "pi-slate:trust") {
		t.Fatalf("Tern output leaked internal trust status token:\n%s", string(rawJSON))
	}
	if !strings.Contains(string(rawJSON), "visible-status") {
		t.Fatalf("Tern output dropped unrelated extension status:\n%s", string(rawJSON))
	}

	// Side region still receives unfiltered Footer and loads trusted project entries.
	resNode := terntest.NodeByID(ops, "layer.side.resources")
	if resNode == nil {
		t.Fatalf("expected layer.side.resources node for trusted project, ops=%s", string(rawJSON))
	}
	resJSON, _ := json.Marshal(resNode)
	if !strings.Contains(string(resJSON), "projSrv") || !strings.Contains(string(resJSON), "proj-skill") {
		t.Fatalf("expected trusted project MCP & skill in Tern sidebar, got %s", string(resJSON))
	}
}

func TestTernNativeToolGrouperReadAndMixedRuns(t *testing.T) {
	host := terntest.NewHost(t)
	host.OpenReady(Frontend(), nil)

	// Consecutive read cards fold into a single collapsible "Read · 2 files" group.
	ops := host.ApplyOps(
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "r1",
			Index:  0,
			Node: fe.ToolCard{
				Name:      "read",
				Arguments: map[string]any{"path": "a.go", "offset": 1, "limit": 10},
				Status:    fe.ToolDone,
				Output:    "package a\n",
			},
		},
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "r2",
			Index:  1,
			Node: fe.ToolCard{
				Name:      "read",
				Arguments: map[string]any{"path": "b.go"},
				Status:    fe.ToolDone,
				Output:    "package b\n",
			},
		},
	)
	readGroups := terntest.NodesByRole(ops, "slate.group.read")
	if len(readGroups) != 1 {
		t.Fatalf("expected 1 slate.group.read node, got %d in %#v", len(readGroups), ops)
	}
	if terntest.StringProp(readGroups[0], "title") != "Read" || terntest.StringProp(readGroups[0], "target") != "2 files" {
		t.Fatalf("read group = %#v", readGroups[0])
	}

	// Consecutive non-read non-diff tool cards fold into a "slate.group.tools" node.
	ops = host.ApplyOps(
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "m1",
			Index:  2,
			Node: fe.ToolCard{
				Name:      "bash",
				Arguments: map[string]any{"command": "echo 1"},
				Status:    fe.ToolDone,
				Output:    "1\n",
			},
		},
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "m2",
			Index:  3,
			Node: fe.ToolCard{
				Name:      "grep",
				Arguments: map[string]any{"pattern": "foo", "path": "src"},
				Status:    fe.ToolError,
				Output:    "err\n",
			},
		},
	)
	toolGroups := terntest.NodesByRole(ops, "slate.group.tools")
	if len(toolGroups) != 1 {
		t.Fatalf("expected 1 slate.group.tools node, got %d in %#v", len(toolGroups), ops)
	}
	if terntest.StringProp(toolGroups[0], "title") != "Failed" ||
		!strings.Contains(terntest.StringProp(toolGroups[0], "target"), "2 tool calls") ||
		!strings.Contains(terntest.StringProp(toolGroups[0], "target"), "1 failed") {
		t.Fatalf("mixed tool group = %#v", toolGroups[0])
	}
}

func TestTernNativeWorkingReceiptDockHeaderAndAssistantFooter(t *testing.T) {
	host := terntest.NewHost(t)
	host.OpenReady(Frontend(), nil)

	started := time.Now().Add(-5 * time.Second)
	ops := host.ApplyOps(
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionDock,
			ID:     "working",
			Index:  0,
			Node: fe.Working{
				Message:       "Weaving changes",
				Interruptible: true,
				StartedAt:     started,
			},
		},
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionDock,
			ID:     "editor",
			Index:  1,
			Node:   fe.Editor{Sendable: true},
		},
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionDock,
			ID:     "footer",
			Index:  2,
			Node: fe.Footer{
				Cwd:           "/work/demo-app",
				GitBranch:     "main",
				Model:         "claude-sonnet-4",
				ThinkingLevel: "high",
				ContextUsage:  fe.ContextUsage{Percent: 35, Tokens: 35000, ContextWindow: 100000},
			},
		},
	)

	// WorkingRenderer emits slate.working row with spinner, elapsed, and wired Stop button.
	if rows := terntest.NodesByRole(ops, "slate.working"); len(rows) != 1 {
		t.Fatalf("expected 1 slate.working row, got %d in %#v", len(rows), ops)
	}
	if el := terntest.NodesByRole(ops, "slate.working.elapsed"); len(el) != 1 {
		t.Fatalf("expected 1 slate.working.elapsed node, got %d", len(el))
	}
	stopBtn := terntest.NodeByID(ops, "dock.working.stop")
	if stopBtn == nil || terntest.StringProp(stopBtn, "role") != "slate.working.stop" {
		t.Fatalf("expected slate.working.stop button, got %#v", stopBtn)
	}
	host.Event(`{"ev":"action","sf":"pig","id":"dock.working.stop","act":"click"}`)
	host.Eventually("slate working Stop button invokes Env.Interrupt", func() bool {
		return host.Interrupts() == 1
	})

	// DockHeader emits composer-top metadata strip (project / branch · ctx % · model · thinking).
	metaNodes := terntest.NodesByRole(ops, "slate.dock.meta")
	if len(metaNodes) != 1 {
		t.Fatalf("expected 1 slate.dock.meta node, got %d in %#v", len(metaNodes), ops)
	}
	metaJSON, _ := json.Marshal(metaNodes[0])
	for _, want := range []string{"demo-app", "main", "ctx 35%", "claude-sonnet-4", "high"} {
		if !strings.Contains(string(metaJSON), want) {
			t.Fatalf("slate.dock.meta missing %q in %s", want, string(metaJSON))
		}
	}

	// Settled AssistantTurn with TurnUsage.Duration gets slate.turn.footer ("Worked for 4s").
	turnOps := host.ApplyOps(fe.Op{
		Kind:   fe.Insert,
		Region: fe.RegionMain,
		ID:     "asst1",
		Index:  0,
		Node: fe.AssistantTurn{
			Parts: []fe.AssistantPart{
				{ID: "md", Markdown: &fe.MarkdownText{Role: fe.RoleAssistant, Text: "Done."}},
			},
			TurnUsage: &fe.TurnUsage{Duration: 4 * time.Second},
		},
	})
	footerNodes := terntest.NodesByRole(turnOps, "slate.turn.footer")
	if len(footerNodes) != 1 {
		t.Fatalf("expected 1 slate.turn.footer node, got %d in %#v", len(footerNodes), turnOps)
	}
	footerJSON, _ := json.Marshal(footerNodes[0])
	if !strings.Contains(string(footerJSON), "Worked for 4s") {
		t.Fatalf("slate.turn.footer = %s, want Worked for 4s", string(footerJSON))
	}

	// Removing Working transitions to idle and renders slate.receipt in the dock.
	ended := started.Add(12 * time.Second)
	receiptOps := host.ApplyOps(
		fe.Op{
			Kind:   fe.Update,
			Region: fe.RegionDock,
			ID:     "footer",
			Node: fe.Footer{
				Cwd:             "/work/demo-app",
				Model:           "claude-sonnet-4",
				LastTurnEndedAt: ended,
			},
		},
		fe.Op{
			Kind:   fe.Remove,
			Region: fe.RegionDock,
			ID:     "working",
		},
	)
	receipts := terntest.NodesByRole(receiptOps, "slate.receipt")
	if len(receipts) != 1 {
		t.Fatalf("expected 1 slate.receipt node, got %d in %#v", len(receipts), receiptOps)
	}
	receiptJSON, _ := json.Marshal(receipts[0])
	if !strings.Contains(string(receiptJSON), "Worked for 12s • "+ended.Format("15:04")) {
		t.Fatalf("slate.receipt = %s, want Worked for 12s • %s", string(receiptJSON), ended.Format("15:04"))
	}
	if ignored := host.IgnoredActions(); len(ignored) != 0 {
		t.Fatalf("unexpected ignored actions: %+v", ignored)
	}
}

func TestTernNativeToastMapperSuppressesStartupNoise(t *testing.T) {
	host := terntest.NewHost(t)
	host.OpenReady(Frontend(), nil)

	ops := host.ApplyOps(
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "noise",
			Index:  0,
			Node:   fe.Toast{Level: fe.ToastInfo, Text: "Piglet pig-slate hid 2 stock commands"},
		},
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "real",
			Index:  1,
			Node:   fe.Toast{Level: fe.ToastInfo, Text: "Theme set to catppuccin-mocha"},
		},
	)
	noise := terntest.NodeByID(ops, "n.noise")
	if noise == nil || noise["k"] != tern.KindSpacer {
		t.Fatalf("startup noise toast should map to hidden spacer, got %#v", noise)
	}
	if hidden, _ := terntest.Prop(noise, "hidden"); hidden != true {
		t.Fatalf("startup noise spacer hidden = %v, want true", hidden)
	}
	realToast := terntest.NodeByID(ops, "n.real")
	if realToast == nil || realToast["k"] != tern.KindToast || terntest.StringProp(realToast, "text") != "Theme set to catppuccin-mocha" {
		t.Fatalf("real toast = %#v", realToast)
	}
}

func TestTernNativeOverlayMapperButtonsAndNoIgnoredActions(t *testing.T) {
	host := terntest.NewHost(t)
	host.OpenReady(Frontend(), nil)

	// Mount a capturing non-View overlay (e.g. /theme or /shortcuts modal).
	ops := host.ApplyOps(fe.Op{
		Kind:   fe.Insert,
		Region: fe.RegionOverlay,
		ID:     "overlay.theme",
		Index:  0,
		Node: fe.Overlay{
			Lines: []string{"Slate themes", "  catppuccin-mocha"},
		},
	})
	cards := terntest.NodesByRole(ops, "slate.overlay")
	if len(cards) != 1 || cards[0]["k"] != tern.KindCard {
		t.Fatalf("expected 1 slate.overlay card, got %#v", cards)
	}
	confirmBtn := terntest.NodesByRole(ops, "slate.overlay.confirm")
	closeBtn := terntest.NodesByRole(ops, "slate.overlay.close")
	if len(confirmBtn) != 1 || len(closeBtn) != 1 {
		t.Fatalf("expected confirm & close buttons, got confirm=%d close=%d", len(confirmBtn), len(closeBtn))
	}
	confirmID, _ := confirmBtn[0]["id"].(string)
	closeID, _ := closeBtn[0]["id"].(string)

	// Clicking Confirm and Close forwards real Env.Act(Choose/Dismiss) with zero ignored actions.
	host.Event(`{"ev":"action","sf":"pig","id":"` + confirmID + `","act":"click"}`)
	host.Event(`{"ev":"action","sf":"pig","id":"` + closeID + `","act":"click"}`)
	host.Eventually("overlay Confirm and Close actions delivered", func() bool {
		return len(host.Actions()) == 2
	})
	actions := host.Actions()
	if actions[0].Node != "overlay.theme" || actions[0].Kind != fe.Choose || actions[0].Item != "" {
		t.Fatalf("confirm action = %+v, want Choose on overlay.theme", actions[0])
	}
	if actions[1].Node != "overlay.theme" || actions[1].Kind != fe.Dismiss {
		t.Fatalf("close action = %+v, want Dismiss on overlay.theme", actions[1])
	}
	if ignored := host.IgnoredActions(); len(ignored) != 0 {
		t.Fatalf("expected no ignored actions, got %+v", ignored)
	}
}
