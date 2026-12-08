package frontend

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
	"github.com/MichaelKinsy/PiG/extensions/sdk/tui"
	ternfe "github.com/MichaelKinsy/pigpen/piglets/pig-tern/frontend"
	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

const (
	slateBrandName    = "pig-slate"
	slateBrandVersion = "0.1.0"
)

// slateNativeFrontend wraps ternfe.FrontendWith so that:
//   - PIG_SLATE_STOCK_TUI=1 declines both native and ANSI (falling back to PiG's stock TUI).
//   - A nil Getenv on fe.Env (used by some unit tests) does not panic inside pig-tern's Open.
type slateNativeFrontend struct {
	inner fe.Frontend
}

func newSlateNativeFrontend() fe.Frontend {
	return slateNativeFrontend{
		inner: ternfe.FrontendWith(ternfe.Options{
			Brand: &ternfe.Brand{
				Name:    slateBrandName,
				Version: slateBrandVersion,
				Welcome: slateWelcomeNode,
			},
			ToolMapper:  slateToolMapper,
			ToolGrouper: slateToolGrouper(),
			SideRegion: &ternfe.SideRegion{
				Side:    ui.SideRight,
				Variant: ui.OverlayEdge,
				Size:    ui.SizeSM,
				Role:    "slate.sidebar",
				Head:    ui.T("pig-slate"),
				Nodes:   slateSideRegionNodes,
			},
			WorkingRenderer:     slateWorkingRenderer,
			TurnReceipt:         slateTurnReceipt,
			DockHeader:          &ternfe.DockHeader{Role: "slate.dock.header", Nodes: slateDockHeaderNodes},
			OverlayMapper:       slateOverlayMapper,
			ToastMapper:         slateToastMapper,
			AssistantTurnFooter: slateAssistantTurnFooter,
			FooterFilter:        slateFooterFilter,
			StructuredTranscript: fe.StructuredTranscriptOptions{
				Toasts:         true,
				AssistantTurns: true,
				FormCards:      true,
			},
		}),
	}
}

func (f slateNativeFrontend) Open(env fe.Env) (fe.Session, error) {
	if env.Getenv == nil {
		return nil, nil
	}
	if env.Getenv("PIG_SLATE_STOCK_TUI") == "1" {
		return nil, nil
	}
	return f.inner.Open(env)
}

// slateWelcomeNode builds pig-slate's native Tern welcome card replacing PiG's
// startup header lines.
func slateWelcomeNode(ctx ternfe.WelcomeContext) (tern.WireNode, bool) {
	name := strings.TrimSpace(ctx.Name)
	if name == "" {
		name = slateBrandName
	}
	head := name
	if v := strings.TrimSpace(ctx.Version); v != "" {
		head += " v" + strings.TrimPrefix(v, "v")
	}
	var children []tern.WireNode
	children = append(children, tern.WireNode{
		ID: ctx.ID + ".sub",
		K:  tern.KindText,
		P: map[string]any{
			"spans": []any{
				map[string]any{"t": "Slate workbench", "s": "muted"},
				map[string]any{"t": " · ", "s": "dim"},
				map[string]any{"t": "/slate", "s": "mono"},
				map[string]any{"t": " settings · ", "s": "dim"},
				map[string]any{"t": "/theme", "s": "mono"},
				map[string]any{"t": " 63 themes · ", "s": "dim"},
				map[string]any{"t": "/shortcuts", "s": "mono"},
				map[string]any{"t": " keys", "s": "dim"},
			},
		},
	})
	return tern.WireNode{
		ID: ctx.ID,
		K:  tern.KindCard,
		P: map[string]any{
			"role": "slate.welcome",
			"head": head,
		},
		C: children,
	}, true
}

// slateToolMapper maps Slate's core tools to native TSP kinds and Slate's
// upstream titles, targets, diff/output stats, and bodies.
func slateToolMapper(id string, tool fe.ToolCard) (ternfe.ToolPresentation, bool) {
	switch tool.Name {
	case "edit", "write":
		target := slateToolPathArg(tool)
		pres := ternfe.ToolPresentation{
			Kind:       tern.KindTool,
			Role:       "slate.tool." + tool.Name,
			Title:      claudeToolNames[tool.Name],
			Target:     target,
			TargetKind: "path",
		}
		if tool.Diff != nil && strings.TrimSpace(tool.Diff.Text) != "" {
			add, rem := countDiffStats(tool.Diff.Text)
			pres.Meta = []any{fmt.Sprintf("+%d -%d", add, rem)}
			diffPath := tool.Diff.Path
			if diffPath == "" {
				diffPath = target
			}
			pres.Body = []tern.WireNode{
				{
					ID: id + ".diff",
					K:  tern.KindDiff,
					P: map[string]any{
						"text": tool.Diff.Text,
						"path": diffPath,
					},
				},
			}
			return pres, true
		}
		if strings.TrimSpace(tool.Output) != "" {
			pres.Body = []tern.WireNode{
				{
					ID: id + ".out",
					K:  tern.KindCode,
					P: map[string]any{
						"text": tool.Output,
						"lang": "text",
					},
				},
			}
		}
		return pres, true

	case "bash":
		cmd := claudeToolArgsSummary("bash", tool.Arguments, tool.Header)
		var meta []any
		if tool.Arguments != nil && tool.Arguments["timeout"] != nil {
			meta = append(meta, fmt.Sprintf("timeout=%ss", sanitizeTerminalLine(fmt.Sprint(tool.Arguments["timeout"]))))
		}
		if tool.Status == fe.ToolDone || tool.Status == fe.ToolError || tool.Status == fe.ToolCancelled {
			if tool.Elapsed > 0 {
				meta = append(meta, formatShellDuration(tool.Elapsed))
			}
		}
		var body []tern.WireNode
		if strings.TrimSpace(tool.Output) != "" {
			body = []tern.WireNode{
				{
					ID: id + ".out",
					K:  tern.KindCode,
					P: map[string]any{
						"text": tool.Output,
						"lang": "text",
					},
				},
			}
		}
		return ternfe.ToolPresentation{
			Kind:       tern.KindTool,
			Role:       "slate.tool.bash",
			Title:      "Bash",
			Target:     cmd,
			TargetKind: "command",
			Meta:       meta,
			Body:       body,
		}, true

	case "read":
		target := formatReadItemArg(tool)
		var meta []any
		if lines, _ := countOutputLines(tool.Output); lines > 0 {
			meta = append(meta, pluralLines(lines))
		}
		var body []tern.WireNode
		if strings.TrimSpace(tool.Output) != "" {
			body = []tern.WireNode{
				{
					ID: id + ".out",
					K:  tern.KindCode,
					P: map[string]any{
						"text": tool.Output,
						"lang": "text",
					},
				},
			}
		}
		return ternfe.ToolPresentation{
			Kind:       tern.KindTool,
			Role:       "slate.tool.read",
			Title:      "Read",
			Target:     target,
			TargetKind: "path",
			Meta:       meta,
			Body:       body,
		}, true

	case "grep":
		target := claudeToolArgsSummary("grep", tool.Arguments, tool.Header)
		var meta []any
		if lines, first := countOutputLines(tool.Output); lines > 0 {
			low := strings.ToLower(first)
			if strings.HasPrefix(low, "no matches") || strings.HasPrefix(low, "no results") {
				meta = append(meta, "No matches")
			} else {
				meta = append(meta, pluralLines(lines))
			}
		}
		var body []tern.WireNode
		if strings.TrimSpace(tool.Output) != "" {
			body = []tern.WireNode{
				{
					ID: id + ".out",
					K:  tern.KindCode,
					P: map[string]any{
						"text": tool.Output,
						"lang": "text",
					},
				},
			}
		}
		return ternfe.ToolPresentation{
			Kind:       tern.KindTool,
			Role:       "slate.tool.grep",
			Title:      "Grep",
			Target:     target,
			TargetKind: "pattern",
			Meta:       meta,
			Body:       body,
		}, true

	case "find", "ls":
		// Defer to pig-tern's built-in tree builder when ls/find succeeds with a file listing,
		// otherwise present with Slate's Claude-style title and target.
		if tool.Status == fe.ToolDone && strings.TrimSpace(tool.Output) != "" {
			return ternfe.ToolPresentation{}, false
		}
		target := claudeToolArgsSummary(tool.Name, tool.Arguments, tool.Header)
		targetKind := "path"
		if tool.Name == "find" {
			targetKind = "pattern"
		}
		return ternfe.ToolPresentation{
			Kind:       tern.KindTool,
			Role:       "slate.tool." + tool.Name,
			Title:      claudeToolNames[tool.Name],
			Target:     target,
			TargetKind: targetKind,
		}, true

	case "codemode":
		target := claudeToolArgsSummary("codemode", tool.Arguments, tool.Header)
		var body []tern.WireNode
		if strings.TrimSpace(tool.Output) != "" {
			body = []tern.WireNode{
				{
					ID: id + ".out",
					K:  tern.KindCode,
					P: map[string]any{
						"text": tool.Output,
						"lang": "text",
					},
				},
			}
		}
		return ternfe.ToolPresentation{
			Kind:       tern.KindTool,
			Role:       "slate.tool.codemode",
			Title:      "Codemode",
			Target:     target,
			TargetKind: "text",
			Body:       body,
		}, true

	case "recall":
		target := claudeToolArgsSummary("recall", tool.Arguments, tool.Header)
		var body []tern.WireNode
		if strings.TrimSpace(tool.Output) != "" {
			body = []tern.WireNode{
				{
					ID: id + ".out",
					K:  tern.KindMd,
					P: map[string]any{
						"text": tool.Output,
					},
				},
			}
		}
		return ternfe.ToolPresentation{
			Kind:       tern.KindTool,
			Role:       "slate.tool.recall",
			Title:      "Recall",
			Target:     target,
			TargetKind: "query",
			Body:       body,
		}, true

	default:
		return ternfe.ToolPresentation{}, false
	}
}

func slateToolPathArg(tool fe.ToolCard) string {
	if tool.Arguments != nil {
		if p, ok := tool.Arguments["file_path"].(string); ok && p != "" {
			return sanitizeTerminalLine(p)
		}
		if p, ok := tool.Arguments["path"].(string); ok && p != "" {
			return sanitizeTerminalLine(p)
		}
	}
	if tool.Diff != nil && tool.Diff.Path != "" {
		return sanitizeTerminalLine(tool.Diff.Path)
	}
	return sanitizeTerminalLine(strings.TrimSpace(strings.TrimPrefix(tool.Header, tool.Name+" ")))
}

// slateSideRegionNodes builds Slate's right-hand session sidebar elements for
// Tern's layer region when the pane is wide enough (>= 100 cols) and footer
// telemetry is available.
func slateSideRegionNodes(ctx ternfe.SideRegionContext) []tern.Element {
	if !ctx.HasFooter || ctx.Cols < 100 {
		return nil
	}
	f := ctx.Footer

	model := f.Model
	if f.Routed.Model != "" {
		model = f.Routed.Model
	}
	if model == "" {
		model = "—"
	}
	thinking := f.ThinkingLevel
	if f.Routed.ThinkingLevel != "" {
		thinking = f.Routed.ThinkingLevel
	}
	if thinking == "" {
		thinking = "—"
	}

	var pairs []ui.Pair
	if name := strings.TrimSpace(f.SessionName); name != "" {
		pairs = append(pairs, ui.Pair{K: ui.T("Session"), V: ui.Spans(ui.Span{T: name, S: "accent"})})
	}
	pairs = append(pairs, ui.Pair{K: ui.T("Model"), V: ui.T(model)})
	pairs = append(pairs, ui.Pair{K: ui.T("Thinking"), V: ui.T(thinking)})
	if cwd := strings.TrimSpace(f.Cwd); cwd != "" {
		loc := cwd
		if br := strings.TrimSpace(f.GitBranch); br != "" {
			loc += " (" + br + ")"
		}
		pairs = append(pairs, ui.Pair{K: ui.T("Workspace"), V: ui.Spans(ui.Span{T: loc, S: "mono"})})
	}
	if ctx.Working {
		pairs = append(pairs, ui.Pair{K: ui.T("Status"), V: ui.Spans(ui.Span{T: "working", S: "warning"})})
	}

	els := []tern.Element{
		ui.KV{
			Common: ui.Common{Key: "session", Role: "slate.sidebar.session"},
			Items:  pairs,
		},
	}

	// Context meter.
	if !f.ContextUsage.Unknown {
		pct := f.ContextUsage.Percent
		frac := math.Max(0, math.Min(1, pct/100.0))
		val := frac
		warnAt, badAt := 0.70, 0.90
		label := fmt.Sprintf("%d%%", int(math.Round(pct)))
		total := fmt.Sprintf("%s/%s", formatCompactTokens(f.ContextUsage.Tokens), formatCompactTokens(f.ContextUsage.ContextWindow))
		els = append(els, ui.Meter{
			Common:     ui.Common{Key: "context", Role: "slate.sidebar.context"},
			Value:      &val,
			Style:      ui.MeterBlocks,
			Steps:      10,
			Thresholds: &ui.Thresholds{Warn: &warnAt, Bad: &badAt},
			Label:      ui.T("CONTEXT " + label),
			Total:      ui.T(total),
		})
	}

	// Usage stats (tokens, cache hit share, cost).
	uncached := f.UsageTotals.Input
	cacheRead := f.UsageTotals.CacheRead
	cacheWrite := f.UsageTotals.CacheWrite
	inTok := uncached + cacheRead + cacheWrite
	totalTok := inTok + f.UsageTotals.Output

	var stats []ui.Stat
	if totalTok > 0 {
		stats = append(stats, ui.Stat{
			Label: ui.T("Tokens"),
			Value: ui.T(formatCompactTokens(totalTok)),
			Sub:   ui.T(fmt.Sprintf("%s in · %s out", formatCompactTokens(inTok), formatCompactTokens(f.UsageTotals.Output))),
		})
	}
	if f.LatestCacheHitRate != nil {
		stats = append(stats, ui.Stat{
			Label: ui.T("Cache"),
			Value: ui.T(fmt.Sprintf("%d%%", int(math.Round(*f.LatestCacheHitRate)))),
			Sub:   ui.T(formatCompactTokens(cacheRead) + " read"),
		})
	} else if inTok > 0 {
		hit := float64(cacheRead) / float64(inTok) * 100.0
		stats = append(stats, ui.Stat{
			Label: ui.T("Cache"),
			Value: ui.T(fmt.Sprintf("%d%%", int(math.Round(hit)))),
			Sub:   ui.T(formatCompactTokens(cacheRead) + " read"),
		})
	}
	if f.UsageTotals.Cost > 0 || !f.UsingSubscription {
		stats = append(stats, ui.Stat{
			Label: ui.T("Cost"),
			Value: ui.T(sidebarCost(f.UsageTotals.Cost, true)),
		})
	}
	if len(stats) > 0 {
		els = append(els, ui.Stats{
			Common: ui.Common{Key: "usage", Role: "slate.sidebar.usage"},
			Items:  stats,
		})
	}

	cwd := strings.TrimSpace(f.Cwd)
	if strings.HasPrefix(cwd, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			cwd = filepath.Join(home, cwd[2:])
		}
	}
	agentDir, _ := sdk.AgentDir()
	res := loadSidebarResources(agentDir, cwd, footerHasProjectTrust(&f), nil)
	var resPairs []ui.Pair
	if len(res.MCP) > 0 {
		names := make([]string, 0, len(res.MCP))
		for _, m := range res.MCP {
			names = append(names, m.Name)
		}
		resPairs = append(resPairs, ui.Pair{K: ui.T("MCP"), V: ui.T(strings.Join(names, ", "))})
	}
	if len(res.Skills) > 0 {
		names := make([]string, 0, len(res.Skills))
		for _, sk := range res.Skills {
			names = append(names, sk.Name)
		}
		resPairs = append(resPairs, ui.Pair{K: ui.T("Skills"), V: ui.T(strings.Join(names, ", "))})
	}
	if len(res.Prompts) > 0 {
		names := make([]string, 0, len(res.Prompts))
		for _, pr := range res.Prompts {
			names = append(names, pr.Name)
		}
		resPairs = append(resPairs, ui.Pair{K: ui.T("Prompts"), V: ui.T(strings.Join(names, ", "))})
	}
	if len(resPairs) > 0 {
		els = append(els, ui.KV{
			Common: ui.Common{Key: "resources", Role: "slate.sidebar.resources"},
			Items:  resPairs,
		})
	}

	return els
}

// slateFooterFilter strips pi-slate's internal project-trust bridge status from
// Footer.ExtensionStatuses before pig-tern renders the bottom status strip.
// Hook contexts (SideRegionContext) still receive the unfiltered Footer.
func slateFooterFilter(f fe.Footer) fe.Footer {
	if len(f.ExtensionStatuses) == 0 {
		return f
	}
	cleaned := make([]string, 0, len(f.ExtensionStatuses))
	for _, raw := range f.ExtensionStatuses {
		plain := strings.TrimSpace(tui.StripTerminalSequences(raw))
		if plain == statusValProjectTrusted || strings.HasPrefix(plain, "pi-slate:trust=") {
			continue
		}
		if plain != "" {
			cleaned = append(cleaned, raw)
		}
	}
	f.ExtensionStatuses = cleaned
	return f
}

// slateToolGrouper folds consecutive non-expanded, non-diff tool calls into a
// single collapsible Slate group node, matching frontend.go:1851-1958 and
// upstream extensions/pi-slate/read-group.ts:16-60 / tool-groups.ts:61-83.
// Consecutive read-only runs render as "Read · N files"; mixed runs render as
// "Done" / "Running" / "Failed" with "N tool calls".
func slateToolGrouper() *ternfe.ToolGrouper {
	return &ternfe.ToolGrouper{
		Match: func(tool fe.ToolCard) (string, bool) {
			if tool.Expanded || tool.Diff != nil {
				return "", false
			}
			if tool.Name == "read" {
				return "read", true
			}
			return "tool", true
		},
		MinRun: 2,
		Build: func(leaderID, key string, entries []ternfe.ToolGroupEntry) (tern.WireNode, bool) {
			if len(entries) < 2 {
				return tern.WireNode{}, false
			}
			failed := 0
			running := false
			body := make([]tern.WireNode, 0, len(entries))
			for i, e := range entries {
				switch e.Tool.Status {
				case fe.ToolError:
					failed++
				case fe.ToolPending, fe.ToolRunning:
					running = true
				}
				var spans []any
				if key == "read" {
					spans = []any{
						map[string]any{"t": "Read", "s": "accent"},
						map[string]any{"t": " " + formatReadItemArg(e.Tool), "s": "mono"},
					}
				} else {
					label := claudeToolNames[e.Tool.Name]
					if label == "" {
						label = e.Tool.Name
					}
					arg := claudeToolArgsSummary(e.Tool.Name, e.Tool.Arguments, e.Tool.Header)
					spans = []any{map[string]any{"t": label, "s": "accent"}}
					if arg != "" {
						spans = append(spans, map[string]any{"t": " " + arg, "s": "mono"})
					}
				}
				body = append(body, tern.WireNode{
					ID: fmt.Sprintf("%s.m%d", leaderID, i),
					K:  tern.KindText,
					P:  map[string]any{"spans": spans},
				})
			}

			status := string(fe.ToolDone)
			badge := map[string]any{"text": "done", "tone": "success"}
			if failed > 0 {
				status = string(fe.ToolError)
				badge = map[string]any{"text": fmt.Sprintf("%d failed", failed), "tone": "error"}
			} else if running {
				status = string(fe.ToolRunning)
				badge = map[string]any{"text": "running", "tone": "info"}
			}

			role := "slate.group.tools"
			name := "tool"
			title := "Done"
			if running && failed == 0 {
				title = "Running"
			} else if failed > 0 {
				title = "Failed"
			}
			target := fmt.Sprintf("%d tool calls", len(entries))
			if failed > 0 {
				target += fmt.Sprintf(" · %d failed", failed)
			}
			if key == "read" {
				role = "slate.group.read"
				name = "read"
				title = "Read"
				target = fmt.Sprintf("%d files", len(entries))
			}

			return tern.WireNode{
				ID: leaderID,
				K:  tern.KindTool,
				P: map[string]any{
					"role":        role,
					"name":        name,
					"title":       title,
					"target":      target,
					"targetKind":  "text",
					"status":      status,
					"badges":      []any{badge},
					"collapsible": true,
					"collapsed":   true,
				},
				C: body,
			}, true
		},
	}
}

// slateWorkingRenderer draws Slate's working row with spinner, elapsed timer,
// and interruptible Stop button wired to Env.Interrupt (matching
// frontend.go:3065-3069 and upstream working-wave.ts / working-words.ts).
func slateWorkingRenderer(ctx ternfe.WorkingContext) (tern.Element, bool) {
	msg := strings.TrimSpace(tui.StripTerminalSequences(ctx.Working.Message))
	if msg == "" {
		msg = "Working"
	}
	tone := ui.Tone("")
	if ctx.Working.Kind == fe.WorkingRetry {
		tone = ui.ToneWarning
	}
	children := []tern.Element{
		ui.Spinner{
			Common: ui.Common{Key: "spin", Role: "slate.working.spinner", Tone: tone},
			Style:  ui.SpinnerBraille,
			Label:  ui.T(msg),
		},
	}
	if !ctx.StartedAt.IsZero() {
		children = append(children, ui.Elapsed{
			Common: ui.Common{Key: "elapsed", Role: "slate.working.elapsed"},
			Format: ui.ElapsedShort,
		})
	}
	if ctx.Interrupt != nil {
		interrupt := ctx.Interrupt
		children = append(children, ui.Button{
			Common: ui.Common{
				Key:     "stop",
				Role:    "slate.working.stop",
				Tone:    ui.ToneError,
				Title:   "Stop (esc)",
				OnClick: func(*tern.Action) { interrupt() },
			},
			Text:    "Stop",
			Keys:    []string{"escape"},
			Variant: ui.ButtonQuiet,
			Size:    ui.SizeSM,
		})
	}
	return ui.Row{
		Common:   ui.Common{Key: ctx.ID, Role: "slate.working"},
		Align:    ui.AlignCenter,
		Gap:      ui.GapSM,
		Children: children,
	}, true
}

// slateTurnReceipt renders Slate's post-turn receipt ("Worked for Ns • HH:MM")
// in the dock once idle, matching frontend.go:1972 and upstream
// extensions/pi-slate/turn-completion.ts:16.
func slateTurnReceipt(ctx ternfe.TurnReceiptContext) (tern.Element, bool) {
	if ctx.Duration <= 0 && ctx.EndedAt.IsZero() {
		return nil, false
	}
	durText := sidebarDuration(ctx.Duration.Milliseconds())
	label := "Worked for " + durText
	if !ctx.EndedAt.IsZero() {
		label += " • " + ctx.EndedAt.Format("15:04")
	}
	return ui.Text{
		Common: ui.Common{Key: "receipt", Role: "slate.receipt"},
		Spans:  []ui.Span{{T: label, S: "dim"}},
	}, true
}

// slateDockHeaderNodes renders Slate's composer-top metadata strip above the
// native editor: workspace/branch, context usage %, and model/thinking when
// footer telemetry is available (matching frontend.go:3087-3145).
func slateDockHeaderNodes(ctx ternfe.DockHeaderContext) []tern.Element {
	if !ctx.HasFooter {
		return nil
	}
	f := ctx.Footer
	var spans []ui.Span
	addSep := func() {
		if len(spans) > 0 {
			spans = append(spans, ui.Span{T: " · ", S: "dim"})
		}
	}
	if cwd := strings.TrimSpace(f.Cwd); cwd != "" {
		proj := filepath.Base(cwd)
		if proj != "" && proj != "." && proj != string(filepath.Separator) {
			spans = append(spans, ui.Span{T: proj, S: "accent"})
			if br := strings.TrimSpace(f.GitBranch); br != "" {
				spans = append(spans, ui.Span{T: " / " + br, S: "muted"})
			}
		}
	}
	if !f.ContextUsage.Unknown && f.ContextUsage.ContextWindow > 0 {
		addSep()
		spans = append(spans, ui.Span{
			T: fmt.Sprintf("ctx %d%%", int(math.Round(f.ContextUsage.Percent))),
			S: "dim",
		})
	}
	model := strings.TrimSpace(f.Model)
	if strings.TrimSpace(f.Routed.Model) != "" {
		model = strings.TrimSpace(f.Routed.Model)
	}
	if model != "" {
		addSep()
		spans = append(spans, ui.Span{T: model, S: "muted"})
	}
	thinking := strings.TrimSpace(f.ThinkingLevel)
	if strings.TrimSpace(f.Routed.ThinkingLevel) != "" {
		thinking = strings.TrimSpace(f.Routed.ThinkingLevel)
	}
	if thinking != "" {
		addSep()
		spans = append(spans, ui.Span{T: thinking, S: "dim"})
	}
	if len(spans) == 0 {
		return nil
	}
	return []tern.Element{
		ui.Text{
			Common: ui.Common{Key: "meta", Role: "slate.dock.meta"},
			Spans:  spans,
		},
	}
}

// slateOverlayMapper maps capturing non-View overlays (such as /theme, /prompts,
// /shortcuts, /slate diagnostics) to a native Tern card with real Confirm (Enter)
// and Close (Esc) buttons wired to OverlayContext.Confirm / OverlayContext.Dismiss.
func slateOverlayMapper(ctx ternfe.OverlayContext) (tern.Element, bool) {
	if ctx.Overlay.NonCapturing {
		return nil, false
	}
	bodyLines := make([]string, 0, len(ctx.Overlay.Lines))
	for _, raw := range ctx.Overlay.Lines {
		bodyLines = append(bodyLines, tui.StripTerminalSequences(raw))
	}
	bodyText := strings.TrimSpace(strings.Join(bodyLines, "\n"))
	var children []tern.Element
	if bodyText != "" {
		children = append(children, ui.Code{
			Common: ui.Common{Key: "body", Role: "slate.overlay.body"},
			Lang:   "text",
			Text:   bodyText,
		})
	}
	var buttons []tern.Element
	if ctx.Confirm != nil {
		confirm := ctx.Confirm
		buttons = append(buttons, ui.Button{
			Common: ui.Common{
				Key:     "confirm",
				Role:    "slate.overlay.confirm",
				Tone:    ui.ToneAccent,
				OnClick: func(*tern.Action) { confirm() },
			},
			Text: "Confirm",
		})
	}
	if ctx.Dismiss != nil {
		dismiss := ctx.Dismiss
		buttons = append(buttons, ui.Button{
			Common: ui.Common{
				Key:     "close",
				Role:    "slate.overlay.close",
				OnClick: func(*tern.Action) { dismiss() },
			},
			Text:    "Close",
			Variant: ui.ButtonQuiet,
		})
	}
	if len(buttons) > 0 {
		children = append(children, ui.Row{
			Common:   ui.Common{Key: "actions", Role: "slate.overlay.actions"},
			Children: buttons,
		})
	}
	return ui.Card{
		Common:   ui.Common{Key: ctx.ID, Role: "slate.overlay"},
		Children: children,
	}, true
}

// slateToastMapper suppresses PiG's internal piglet-hid startup noise toasts
// (matching session.isPiGStartupNoiseToast in frontend.go:1471-1480) and lets
// all other toasts render with pig-tern's built-in KindToast.
func slateToastMapper(id string, toast fe.Toast) (tern.WireNode, bool) {
	text := strings.TrimSpace(tui.StripTerminalSequences(toast.Text))
	if text == "" && len(toast.Lines) > 0 {
		text = strings.TrimSpace(tui.StripTerminalSequences(strings.Join(toast.Lines, "\n")))
	}
	if strings.HasPrefix(text, "Piglet ") && strings.Contains(text, " hid ") {
		return tern.WireNode{
			ID: id,
			K:  tern.KindSpacer,
			P:  map[string]any{"hidden": true},
		}, true
	}
	return tern.WireNode{}, false
}

// slateAssistantTurnFooter appends Slate's subtle per-turn receipt ("Worked for Ns")
// to settled assistant turns in RegionMain when TurnUsage.Duration is recorded,
// matching frontend.go:1968-1973 and upstream turn-completion.ts:16.
func slateAssistantTurnFooter(ctx ternfe.AssistantTurnContext) (tern.WireNode, bool) {
	if ctx.Turn.Streaming || ctx.Turn.TurnUsage == nil || ctx.Turn.TurnUsage.Duration <= 0 {
		return tern.WireNode{}, false
	}
	label := "Worked for " + sidebarDuration(ctx.Turn.TurnUsage.Duration.Milliseconds())
	return tern.WireNode{
		ID: ctx.ID + ".footer",
		K:  tern.KindText,
		P: map[string]any{
			"role":  "slate.turn.footer",
			"spans": []any{map[string]any{"t": label, "s": "dim"}},
		},
	}, true
}
