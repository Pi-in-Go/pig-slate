package pislate

import (
	"fmt"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

// Extension is the PiG Go extension entry point for pi-slate.
func Extension() *sdk.Extension {
	ext := sdk.New("pi-slate")
	s := newSlateState(ext)
	s.wire()
	return ext
}

type slateState struct {
	ext  *sdk.Extension
	mu   sync.Mutex
	diag *Diagnostics

	configPath string
	cfg        SlateConfig
	loadErr    string
	selected   []string // runtime surface ownership fixed until /reload

	sessionStartedAt time.Time
	turnStartedAt    time.Time
	lastTurnMs       *int64
	working          bool
	workingWord      string
	waveStartedAt    time.Time
	wordIdx          int
	sessionEpoch     uint64

	gitBranch  string
	cwd        string
	modelLabel string
	thinking   string
	ctxPercent *float64
	ctxTokens  *float64
	ctxWindow  *float64
	ctxEst     bool
	mcpCount   int
	mcpServers []string
	skills     []string
	prompts    []string
	theme      sdk.UITheme

	readGrouper       *ReadGrouper
	currentAsstID     string
	tokenRate         *TokenRateTracker
	thinkingFold      *ThinkingFoldTracker
	claudeTools       bool
	themeChangeSubbed bool
	gitBranchReq      uint64
	activeMCPCalls    map[string]string
	mcpCallsCount     map[string]int
	mcpErrors         map[string]string
	loadedSkills      map[string]bool
}

func newSlateState(ext *sdk.Extension) *slateState {
	return &slateState{
		ext:            ext,
		diag:           NewDiagnostics(),
		readGrouper:    NewReadGrouper(),
		tokenRate:      NewTokenRateTracker(nil),
		thinkingFold:   NewThinkingFoldTracker(nil),
		activeMCPCalls: make(map[string]string),
		mcpCallsCount:  make(map[string]int),
		mcpErrors:      make(map[string]string),
		loadedSkills:   make(map[string]bool),
	}
}
func (s *slateState) owns(surface string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return HasSurface(s.selected, surface)
}

func resolveAgentDir() (string, error) {
	return sdk.AgentDir()
}

func (s *slateState) resolveConfigPath(ctx sdk.Context) string {
	s.mu.Lock()
	if s.configPath != "" {
		p := s.configPath
		s.mu.Unlock()
		return p
	}
	s.mu.Unlock()

	agentDir, err := resolveAgentDir()
	if err != nil || agentDir == "" {
		return ""
	}
	p := filepath.Join(agentDir, "pi-slate.json")
	s.mu.Lock()
	s.configPath = p
	s.mu.Unlock()
	return p
}

func (s *slateState) loadInitialConfig(configPath string) {
	parsed := LoadConfig(configPath)
	s.mu.Lock()
	s.configPath = configPath
	s.cfg = parsed.Config
	s.loadErr = parsed.Error
	s.selected = append([]string(nil), parsed.Config.Surfaces...)
	s.mu.Unlock()
}

func (s *slateState) wire() {
	// Preload config from resolved agent dir so early registrations (tool-cards, shortcuts)
	// match onSessionStart's resolveAgentDir(&ctx).
	if earlyDir, err := resolveAgentDir(); err == nil && earlyDir != "" {
		s.loadInitialConfig(filepath.Join(earlyDir, "pi-slate.json"))
	}
	// Tool-cards surface: write snapshot + diff card, plus Claude Code tool renderer or read grouper.
	if s.owns("tool-cards") {
		InstallDiffTools(s.ext, sdk.HighlightCode)
		if s.cfg.ToolStyle != "default" {
			InstallClaudeToolStyle(s.ext)
			s.claudeTools = true
		} else {
			InstallReadToolRenderer(s.ext, s.readGrouper)
		}
	}

	// GitHub callouts Markdown transformer (assistant messages).
	s.ext.MarkdownTransformer(func(markdown string, info sdk.MarkdownTransformContext) string {
		s.mu.Lock()
		th := s.theme
		s.mu.Unlock()
		return DecorateCallouts(markdown, th, info.AvailableWidth)
	}, sdk.MarkdownTransformerOptions{MessageTypes: []string{"assistant"}})

	// Lifecycle hooks
	s.ext.OnSessionStart(func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.onSessionStart(ctx)
		return nil, nil
	})
	s.ext.OnEvent("agent_start", func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.mu.Lock()
		s.working = true
		s.turnStartedAt = time.Now()
		s.waveStartedAt = time.Now()
		word := WorkingWords[s.wordIdx%len(WorkingWords)]
		s.wordIdx++
		s.workingWord = word
		ownsEditor := HasSurface(s.selected, "editor")
		s.mu.Unlock()
		s.thinkingFold.Stop()
		if ownsEditor {
			ctx.SetWorkingMessage(ctx.UITheme().Italic(word))
		}
		return nil, nil
	})
	s.ext.OnEvent("agent_end", func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.thinkingFold.Stop()
		s.recordTurnEnd(time.Now())
		s.refreshState(ctx)
		return nil, nil
	})
	s.ext.OnEvent("message_start", func(ctx sdk.Context, data map[string]any) (any, error) {
		msg, _ := data["message"].(map[string]any)
		role, _ := msg["role"].(string)
		switch role {
		case "user":
			s.readGrouper.SeeOther()
		case "assistant":
			s.thinkingFold.Stop()
			s.mu.Lock()
			s.currentAsstID = fmt.Sprint(msg["timestamp"])
			track := HasSurface(s.selected, "editor") || HasSurface(s.selected, "sidebar")
			s.mu.Unlock()
			if track {
				s.tokenRate.StartMessage()
			}
		}
		return nil, nil
	})
	s.ext.OnEvent("message_update", func(ctx sdk.Context, data map[string]any) (any, error) {
		msg, _ := data["message"].(map[string]any)
		role, _ := msg["role"].(string)
		if role != "assistant" {
			return nil, nil
		}
		asstID := fmt.Sprint(msg["timestamp"])
		s.mu.Lock()
		s.currentAsstID = asstID
		ownsEditor := HasSurface(s.selected, "editor")
		track := ownsEditor || HasSurface(s.selected, "sidebar")
		s.mu.Unlock()
		if messageHasTextBlock(msg) {
			s.readGrouper.SeeText(asstID)
		}
		if track {
			s.tokenRate.ObservePartial(EstimateAssistantTokens(msg))
		}
		if ev, ok := data["assistantMessageEvent"].(map[string]any); ok {
			s.thinkingFold.Observe(ev, msg)
			if ownsEditor {
				s.syncWorkingThinkingMessage(ctx)
			}
		}
		return nil, nil
	})
	s.ext.OnEvent("message_end", func(ctx sdk.Context, data map[string]any) (any, error) {
		msg, _ := data["message"].(map[string]any)
		role, _ := msg["role"].(string)
		switch role {
		case "user":
			s.readGrouper.SeeOther()
		case "assistant":
			s.thinkingFold.Stop()
			if messageHasTextBlock(msg) {
				s.readGrouper.SeeText(fmt.Sprint(msg["timestamp"]))
			}
			s.mu.Lock()
			track := HasSurface(s.selected, "editor") || HasSurface(s.selected, "sidebar")
			s.mu.Unlock()
			if track {
				s.tokenRate.EndMessage()
			}
		}
		s.refreshResources(ctx)
		return nil, nil
	})
	s.ext.OnEvent("tool_call", func(_ sdk.Context, data map[string]any) (any, error) {
		if parent, _ := data["parentToolCallId"].(string); parent != "" {
			return nil, nil
		}
		toolName, _ := data["toolName"].(string)
		if toolName == "read" {
			callID, _ := data["toolCallId"].(string)
			input, _ := data["input"].(map[string]any)
			s.mu.Lock()
			asstID := s.currentAsstID
			s.mu.Unlock()
			s.readGrouper.SeeRead(ReadItemFromArgs(callID, input), asstID)
			return nil, nil
		}
		s.readGrouper.SeeOther()
		return nil, nil
	})
	s.ext.OnEvent("before_agent_start", func(ctx sdk.Context, data map[string]any) (any, error) {
		if prompt, _ := data["prompt"].(string); strings.HasPrefix(strings.TrimSpace(prompt), "/skill:") {
			fields := strings.Fields(strings.TrimSpace(prompt))
			if len(fields) > 0 {
				name := strings.TrimPrefix(fields[0], "/skill:")
				s.mu.Lock()
				s.loadedSkills[name] = true
				s.mu.Unlock()
			}
		}
		s.refreshResources(ctx)
		return nil, nil
	})
	s.ext.OnEvent("tool_execution_start", func(ctx sdk.Context, data map[string]any) (any, error) {
		callID, _ := data["toolCallId"].(string)
		toolName, _ := data["toolName"].(string)
		args, _ := data["args"].(map[string]any)
		if toolName == "read" && args != nil {
			p, _ := args["path"].(string)
			if strings.HasSuffix(strings.ToUpper(p), "SKILL.MD") {
				s.mu.Lock()
				s.loadedSkills[filepath.Base(filepath.Dir(p))] = true
				s.mu.Unlock()
			}
		}
		if strings.HasPrefix(toolName, "mcp__") {
			parts := strings.SplitN(strings.TrimPrefix(toolName, "mcp__"), "__", 2)
			if len(parts) > 0 && parts[0] != "" {
				s.mu.Lock()
				s.activeMCPCalls[callID] = parts[0]
				s.mcpCallsCount[parts[0]]++
				s.mu.Unlock()
			}
		}
		return nil, nil
	})
	s.ext.OnEvent("tool_execution_end", func(ctx sdk.Context, data map[string]any) (any, error) {
		callID, _ := data["toolCallId"].(string)
		isErr, _ := data["isError"].(bool)
		s.mu.Lock()
		if srv, ok := s.activeMCPCalls[callID]; ok {
			delete(s.activeMCPCalls, callID)
			if isErr {
				s.mcpErrors[srv] = "tool error"
			}
		}
		s.mu.Unlock()
		s.refreshResources(ctx)
		return nil, nil
	})
	s.ext.OnEvent("session_info_changed", func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.refreshState(ctx)
		return nil, nil
	})
	s.ext.OnEvent("agent_settled", func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.refreshResources(ctx)
		s.refreshState(ctx)
		return nil, nil
	})
	s.ext.OnEvent("resources_discover", func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.refreshResources(ctx)
		s.diag.Set("resource-refresh", "active", "Resources refreshed after discovery.")
		return nil, nil
	})
	s.ext.OnEvent("session_tree", func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.thinkingFold.Stop()
		s.mu.Lock()
		s.currentAsstID = ""
		s.mu.Unlock()
		if branch, err := ctx.GetBranch(); err == nil {
			ReplaySessionReads(s.readGrouper, branch)
		}
		s.refreshResources(ctx)
		s.refreshState(ctx)
		return nil, nil
	})
	s.ext.OnEvent("input", func(ctx sdk.Context, data map[string]any) (any, error) {
		if !s.owns("editor") || ctx.Mode() != "tui" {
			return nil, nil
		}
		text, _ := data["text"].(string)
		if !strings.Contains(text, "[image-") {
			return nil, nil
		}
		agentDir, err := resolveAgentDir()
		if err != nil || agentDir == "" {
			return nil, nil
		}
		store := LoadImagePlaceholderStore(agentDir)
		existing, _ := data["images"].([]any)
		newText, newImages, changed := TransformSubmittedImages(text, existing, store)
		if !changed {
			return map[string]any{"action": "continue"}, nil
		}
		return map[string]any{
			"action": "transform",
			"text":   newText,
			"images": newImages,
		}, nil
	})
	s.ext.OnEvent("model_select", func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.refreshState(ctx)
		return nil, nil
	})
	s.ext.OnEvent("thinking_level_select", func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.refreshState(ctx)
		return nil, nil
	})
	s.ext.OnEvent("turn_end", func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.refreshState(ctx)
		return nil, nil
	})
	s.ext.OnEvent("session_compact", func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.refreshState(ctx)
		return nil, nil
	})
	s.ext.OnSessionShutdown(func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.thinkingFold.Stop()
		s.tokenRate.Dispose()
		s.readGrouper.Reset()
		s.mu.Lock()
		s.sessionEpoch++
		s.working = false
		s.workingWord = ""
		s.currentAsstID = ""
		s.waveStartedAt = time.Time{}
		s.mu.Unlock()
		_ = ctx.SetHiddenThinkingLabel("")
		return nil, nil
	})
	// Commands
	s.ext.RegisterCommand("exit", sdk.CommandOptions{
		Description: "Quit Pi",
		Handler: func(ctx sdk.Context, _ string) error {
			ctx.Shutdown()
			return nil
		},
	})

	s.ext.RegisterCommand("theme", sdk.CommandOptions{
		Description: "Choose a theme with live preview",
		Handler: func(ctx sdk.Context, args string) error {
			trimmed := strings.TrimSpace(args)
			if trimmed != "" && trimmed != "slate" {
				ctx.Notify("Usage: /theme (Pi themes are also available in /settings)", "info")
				return nil
			}
			return s.runThemePicker(ctx)
		},
	})

	s.ext.RegisterCommand("logo", sdk.CommandOptions{
		Description: "Toggle the header logo, or set original/minimal",
		GetArgumentCompletions: func(prefix string) ([]sdk.AutocompleteItem, error) {
			matches := LogoArgumentCompletions(prefix)
			items := make([]sdk.AutocompleteItem, len(matches))
			for i, m := range matches {
				items[i] = sdk.AutocompleteItem{Value: m, Label: m}
			}
			return items, nil
		},
		Handler: func(ctx sdk.Context, args string) error {
			val, ok := ParseLogoArgs(args)
			if !ok {
				ctx.Notify(LogoUsage, "error")
				return nil
			}
			if val == "" {
				s.mu.Lock()
				cur := s.cfg.Logo
				s.mu.Unlock()
				if cur == "original" {
					val = "minimal"
				} else {
					val = "original"
				}
			}
			msg := "Header logo set to original"
			if val == "minimal" {
				msg = "Header logo set to minimal (classic white Pi)"
			}
			s.applyPatch(ctx, map[string]any{"logo": val}, msg)
			return nil
		},
	})

	s.ext.RegisterCommand("prompts", sdk.CommandOptions{
		Description: "Search and insert a prompt template into the composer",
		Handler: func(ctx sdk.Context, _ string) error {
			return s.runPromptPicker(ctx)
		},
	})

	s.ext.RegisterCommand("skills", sdk.CommandOptions{
		Description: "Pick a skill and insert its /command into the composer",
		Handler: func(ctx sdk.Context, _ string) error {
			return s.runSkillPicker(ctx)
		},
	})

	s.ext.RegisterCommand("shortcuts", sdk.CommandOptions{
		Description: "Assign keyboard shortcuts to Slate actions",
		Handler: func(ctx sdk.Context, _ string) error {
			return s.runShortcutsMenu(ctx)
		},
	})

	s.ext.RegisterCommand("slate", sdk.CommandOptions{
		Description: "Diagnostics, surfaces, density, composer metadata, sidebar, focused mode, PID display, effort border color, progress indicator, message length, theme, shortcuts, or report a bug",
		GetArgumentCompletions: func(prefix string) ([]sdk.AutocompleteItem, error) {
			matches := SlateArgumentCompletions(prefix)
			items := make([]sdk.AutocompleteItem, len(matches))
			for i, m := range matches {
				items[i] = sdk.AutocompleteItem{Value: m, Label: m}
			}
			return items, nil
		},
		Handler: func(ctx sdk.Context, args string) error {
			return s.handleSlateCommand(ctx, args)
		},
	})

	s.ext.RegisterCommand("dropin", sdk.CommandOptions{
		Description: "Show pig-slate drop-in status and PiG core capabilities",
		Handler: func(ctx sdk.Context, _ string) error {
			s.mu.Lock()
			sel := append([]string(nil), s.selected...)
			s.mu.Unlock()
			msg := fmt.Sprintf("pig-slate (pi-slate %s on PiG) · surfaces: %s · 63 Slate themes · /slate /theme /shortcuts /prompts /skills /logo /exit", SlateVersion, FormatSurfaces(sel))
			ctx.Notify(msg, "info")
			return nil
		},
	})

	// Register user-configured shortcuts from pi-slate.json if present.
	s.registerConfiguredShortcuts()
}

func (s *slateState) registerConfiguredShortcuts() {
	s.mu.Lock()
	sc := s.cfg.Shortcuts
	s.mu.Unlock()
	if len(sc) == 0 {
		return
	}
	actions := map[string]struct {
		label string
		fn    func(ctx sdk.Context) error
	}{
		"sidebar":       {"Toggle sidebar", func(ctx sdk.Context) error { return s.toggleFocused(ctx, nil) }},
		"theme":         {"Open theme picker", func(ctx sdk.Context) error { return s.runThemePicker(ctx) }},
		"prompts":       {"Open prompt picker", func(ctx sdk.Context) error { return s.runPromptPicker(ctx) }},
		"skills":        {"Pick a skill", func(ctx sdk.Context) error { return s.runSkillPicker(ctx) }},
		"pid":           {"Toggle PID display", func(ctx sdk.Context) error { return s.togglePID(ctx, nil) }},
		"effort-border": {"Toggle effort border color", func(ctx sdk.Context) error { return s.toggleEffortBorder(ctx, nil) }},
		"density":       {"Toggle composer density", func(ctx sdk.Context) error { return s.toggleDensity(ctx, "") }},
		"footer":        {"Toggle composer metadata", func(ctx sdk.Context) error { return s.toggleFooter(ctx, "") }},
	}
	for id, spec := range actions {
		rawKey, ok := sc[id].(string)
		if !ok || strings.TrimSpace(rawKey) == "" {
			continue
		}
		if isReservedShortcut(rawKey) {
			continue
		}
		fn := spec.fn
		s.ext.Shortcut(rawKey, spec.label, func(ctx sdk.Context) error {
			return fn(ctx)
		})
	}
}

func (s *slateState) onSessionStart(ctx sdk.Context) {
	cfgPath := s.resolveConfigPath(ctx)
	s.loadInitialConfig(cfgPath)
	// Themes are shipped verbatim via pi.themes / piglet.yaml themes: (no writes into user agent/themes).
	s.mu.Lock()
	s.sessionEpoch++
	s.sessionStartedAt = time.Now()
	s.turnStartedAt = time.Time{}
	s.lastTurnMs = nil
	s.currentAsstID = ""
	s.cwd = ctx.Cwd()
	s.theme = ctx.UITheme()
	loadErr := s.loadErr
	selected := append([]string(nil), s.selected...)
	claudeTools := s.claudeTools
	s.mu.Unlock()

	s.diag.Reset()
	if loadErr != "" {
		s.diag.Set("configuration", "fallback", "Slate surfaces disabled because pi-slate.json could not be read or parsed. File preserved; repair it and /reload.")
		ctx.Notify(loadErr, "warning")
	}
	if claudeTools {
		s.diag.Set("tool-style", "active", "Public tool renderer hook installed (Claude Code style + Slate diff cards).")
		s.diag.Set("tool-groups", "active", "Consecutive tool cards can be grouped.")
	}
	if HasSurface(selected, "tool-cards") {
		if tools, err := ctx.GetAllTools(); err == nil {
			expected := []string{"write"}
			if !claudeTools {
				expected = append(expected, "read")
			}
			var lost []string
			for _, name := range expected {
				for _, t := range tools {
					if t.Name == name && t.Source != "" && t.Source != "pi-slate" && !strings.Contains(t.Source, "pi-slate") {
						lost = append(lost, name)
						break
					}
				}
			}
			if len(lost) > 0 {
				s.diag.Set("tool-ownership", "fallback", fmt.Sprintf("Host registrations retained for %s; first registration wins.", strings.Join(lost, ", ")))
			} else {
				s.diag.Set("tool-ownership", "active", "Selected tool registrations are available.")
			}
		} else {
			s.diag.Set("tool-ownership", "fallback", "Host registrations retained; tool ownership could not be inspected.")
		}
	}
	if branch, err := ctx.GetBranch(); err == nil {
		ReplaySessionReads(s.readGrouper, branch)
	}

	s.refreshResources(ctx)
	s.refreshState(ctx)

	if HasSurface(selected, "header") {
		_ = ctx.SetHeaderRenderer(func(width int) []string {
			s.mu.Lock()
			cwd := s.cwd
			model := s.modelLabel
			thinking := s.thinking
			logo := s.cfg.Logo
			th := s.theme
			s.mu.Unlock()
			return RenderSlateHeader(width, cwd, SlateVersion, model, thinking, logo, th)
		})
		s.diag.Set("session-notices", "active", "Compact Slate header mounted; native notices retained.")
	}

	if HasSurface(selected, "footer") {
		// Match upstream SlateFooter: suppress host footer when 'footer' surface is owned.
		_ = ctx.SetFooter([]string{})
	}

	if HasSurface(selected, "editor") {
		_ = ctx.SetHiddenThinkingLabel("Thought")
		err := ctx.SetEditorComponent(func(base *sdk.Editor) sdk.EditorComponent {
			return NewSlateComposer(base, func() ComposerSnapshot {
				return s.composerSnapshot()
			}, func(text string) {
				if err := ctx.CopyToClipboard(text); err == nil {
					ctx.Notify("Copied prompt to clipboard", "info")
				}
			})
		})
		if err != nil {
			s.diag.Set("surface-host", "fallback", "Native editor retained; custom editor unavailable in current mode.")
		} else {
			s.diag.Set("surface-host", "active", "Delegated SlateComposer mounted with native autocomplete.")
		}
	}

	if HasSurface(selected, "sidebar") {
		s.diag.Set("sidebar", "active", "Dashboard available via `/slate sidebar` overlay and fused `pig-slate` native split-rail frontend.")
		s.diag.Set("sidebar-view", "active", "Split sidebar rail active in fused frontend.")
		s.diag.Set("dashboard", "active", "Sidebar session telemetry active.")
	}
	if HasSurface(selected, "transcript") {
		s.diag.Set("transcript", "active", "Display-only message window mounted in fused frontend.")
	}

	s.mu.Lock()
	needThemeSub := !s.themeChangeSubbed
	if needThemeSub {
		s.themeChangeSubbed = true
	}
	s.mu.Unlock()
	if needThemeSub {
		_, _ = ctx.OnThemeChange(func(ctx sdk.Context, theme sdk.UITheme) {
			s.mu.Lock()
			s.theme = theme
			s.mu.Unlock()
		})
		_ = ctx.AddAutocompleteProvider(func(_ sdk.Context, base *sdk.AutocompleteProvider) (*sdk.AutocompleteProvider, error) {
			return wrapSlateAutocomplete(base), nil
		})
	}
}

// recordTurnEnd applies upstream's agent_end bookkeeping: the working indicator
// stops, the turn timer is folded into lastTurnMs (only when a turn was
// actually started, so a stray agent_end never clobbers the previous value) and
// the wave clock resets. lastTurnMs feeds SidebarSnapshot.LastTurnMs for the
// /slate sidebar overlay; the fused frontend tracks and renders its own
// persistent "Worked for Ns" turn-completion receipt (ui:turn-completion).
func (s *slateState) recordTurnEnd(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.working = false
	s.workingWord = ""
	if !s.turnStartedAt.IsZero() {
		ms := now.Sub(s.turnStartedAt).Milliseconds()
		if ms < 0 {
			ms = 0
		}
		s.lastTurnMs = &ms
		s.turnStartedAt = time.Time{}
	}
	s.waveStartedAt = time.Time{}
}

func messageHasTextBlock(msg map[string]any) bool {
	if msg == nil {
		return false
	}
	content, _ := msg["content"].([]any)
	for _, raw := range content {
		part, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if part["type"] == "text" {
			if txt, _ := part["text"].(string); txt != "" {
				return true
			}
		}
	}
	return false
}

func (s *slateState) syncWorkingThinkingMessage(ctx sdk.Context) {
	elapsed := s.thinkingFold.ElapsedMs()
	if elapsed == nil {
		return
	}
	s.mu.Lock()
	word := s.workingWord
	s.mu.Unlock()
	if word == "" {
		word = WorkingWords[0]
	}
	var ratePtr *float64
	if r := s.tokenRate.Rate(); r > 0 {
		ratePtr = &r
	}
	text := FormatLiveThinking(word, *elapsed, ratePtr)
	ctx.SetWorkingMessage(ctx.UITheme().Italic(text))
}

func (s *slateState) refreshResources(ctx sdk.Context) {
	var skills, prompts []string
	if cmds, err := ctx.GetCommands(); err == nil {
		for _, c := range cmds {
			switch c.Source {
			case "skill":
				skills = append(skills, strings.TrimPrefix(c.Name, "skill:"))
			case "prompt":
				prompts = append(prompts, c.Name)
			}
		}
		s.diag.Set("command-catalog", "active", "Public command and skill catalog available.")
	} else {
		s.diag.Set("command-catalog", "fallback", "Previous command catalog retained; the host catalog could not be read.")
	}
	var regMCP []string
	if servers, err := ctx.GetMcpServers(); err == nil {
		for _, sv := range servers {
			regMCP = append(regMCP, sv.Name)
		}
	}
	trusted := isProjectExplicitlyTrusted(ctx)
	agentDir, _ := resolveAgentDir()
	mcpNames, mcpErr := ResolveMCPConfigSnapshot(agentDir, ctx.Cwd(), trusted, regMCP)
	publishTrustStatus(ctx, trusted)
	if mcpErr != "" {
		s.diag.Set("mcp-catalog", "fallback", mcpErr+". Check global mcp.json and trusted .pi/mcp.json; use /mcp for validation.")
	} else {
		s.diag.Set("mcp-catalog", "active", "Read-only configured state; Pi owns validation and connections.")
	}
	s.mu.Lock()
	s.skills = skills
	s.prompts = prompts
	s.mcpServers = mcpNames
	s.mcpCount = len(mcpNames)
	s.mu.Unlock()
}

func (s *slateState) refreshState(ctx sdk.Context) {
	var modelLabel, thinking string
	if m, err := ctx.GetModelInfo(); err == nil && m != nil {
		s.mu.Lock()
		md := s.cfg.ModelDisplay
		s.mu.Unlock()
		modelLabel = ModelStatusLabel(m.ID, m.Name, m.Provider, md)
	}
	if th, err := ctx.GetThinkingLevel(); err == nil {
		thinking = th
	}
	var pct, toks, win *float64
	if cu, err := ctx.GetContextUsage(); err == nil && cu != nil {
		if cu.Percent != nil {
			v := *cu.Percent
			pct = &v
		}
		if cu.Tokens != nil {
			v := float64(*cu.Tokens)
			toks = &v
		}
		if cu.ContextWindow > 0 {
			v := float64(cu.ContextWindow)
			win = &v
		}
	}
	mcpCount := 0
	if servers, err := ctx.GetMcpServers(); err == nil {
		mcpCount = len(servers)
	}

	cwd := ctx.Cwd()
	s.mu.Lock()
	s.cwd = cwd
	s.theme = ctx.UITheme()
	if modelLabel != "" {
		s.modelLabel = modelLabel
	}
	if thinking != "" {
		s.thinking = thinking
	}
	s.ctxPercent = pct
	s.ctxTokens = toks
	s.ctxWindow = win
	s.mcpCount = mcpCount
	s.gitBranchReq++
	reqID := s.gitBranchReq
	s.mu.Unlock()

	// Resolve git branch asynchronously with --no-optional-locks so slow/locked repos
	// never stall the session event loop.
	go func() {
		res, err := ctx.ExecWithOptions("git", []string{"--no-optional-locks", "rev-parse", "--abbrev-ref", "HEAD"}, sdk.ExecOptions{Cwd: cwd, Timeout: 400})
		branch := ""
		if err == nil && res != nil && res.ExitCode == 0 {
			branch = strings.TrimSpace(res.Stdout)
		}
		s.mu.Lock()
		if s.gitBranchReq == reqID {
			s.gitBranch = branch
		}
		s.mu.Unlock()
	}()
}

func (s *slateState) composerSnapshot() ComposerSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	proj := filepath.Base(s.cwd)
	if proj == "" || proj == "." {
		proj = s.cwd
	}
	return ComposerSnapshot{
		Project:           proj,
		Branch:            s.gitBranch,
		Model:             s.modelLabel,
		Thinking:          s.thinking,
		ContextResources:  FormatFocusedContextResources(s.ctxPercent, s.ctxEst, s.mcpCount),
		ContextTokens:     FormatFocusedContextTokens(s.ctxPercent, nil, s.ctxWindow),
		Footer:            s.cfg.ComposerMetadata,
		Density:           s.cfg.Density,
		Progress:          s.cfg.Progress,
		ShowPID:           s.cfg.ShowPID,
		EffortBorderColor: s.cfg.EffortBorderColor,
		Focused:           s.cfg.Focused,
		Working:           s.working,
		WaveStartedAt:     s.waveStartedAt,
		Theme:             s.theme,
		ComposerKeys:      EffectiveComposerKeys(s.cfg.Shortcuts),
	}
}

func (s *slateState) savePatch(cfgPath string, patch map[string]any) (SlateConfig, string, error) {
	// Match upstream index.ts saveConfig: merge directly onto LoadConfig(cfgPath).Raw
	// without flipping focused or mutating surfaces on a fresh install.
	return SaveConfigPatch(cfgPath, patch)
}

func (s *slateState) applyPatch(ctx sdk.Context, patch map[string]any, message string) {
	cfgPath := s.resolveConfigPath(ctx)
	next, warning, err := s.savePatch(cfgPath, patch)
	if err != nil {
		ctx.Notify(fmt.Sprintf("Could not save Slate settings: %v", err), "error")
		return
	}
	if warning != "" {
		ctx.Notify(warning, "warning")
		return
	}
	s.mu.Lock()
	s.cfg = next
	s.mu.Unlock()
	ctx.Notify(message, "info")
}

func (s *slateState) toggleFocused(ctx sdk.Context, val *bool) error {
	s.mu.Lock()
	on := !s.cfg.Focused
	s.mu.Unlock()
	if val != nil {
		on = *val
	}
	msg := "Focused mode off"
	if on {
		msg = "Focused mode on"
	}
	s.applyPatch(ctx, map[string]any{"focused": on}, msg)
	return nil
}

func (s *slateState) togglePID(ctx sdk.Context, val *bool) error {
	s.mu.Lock()
	on := !s.cfg.ShowPID
	s.mu.Unlock()
	if val != nil {
		on = *val
	}
	msg := "PID display off"
	if on {
		msg = "PID display on"
	}
	s.applyPatch(ctx, map[string]any{"showPid": on}, msg)
	return nil
}

func (s *slateState) toggleEffortBorder(ctx sdk.Context, val *bool) error {
	s.mu.Lock()
	on := !s.cfg.EffortBorderColor
	s.mu.Unlock()
	if val != nil {
		on = *val
	}
	msg := "Effort border color off"
	if on {
		msg = "Effort border color on"
	}
	s.applyPatch(ctx, map[string]any{"effortBorderColor": on}, msg)
	return nil
}

func (s *slateState) toggleDensity(ctx sdk.Context, val string) error {
	if val == "" {
		s.mu.Lock()
		cur := s.cfg.Density
		s.mu.Unlock()
		if cur == "compact" {
			val = "comfortable"
		} else {
			val = "compact"
		}
	}
	s.applyPatch(ctx, map[string]any{"density": val}, "Density set to "+val)
	return nil
}

func (s *slateState) toggleFooter(ctx sdk.Context, val string) error {
	if val == "" {
		s.mu.Lock()
		cur := s.cfg.ComposerMetadata
		s.mu.Unlock()
		if cur == "minimal" {
			val = "standard"
		} else {
			val = "minimal"
		}
	}
	s.applyPatch(ctx, map[string]any{"composerMetadata": val}, "Composer metadata set to "+val)
	return nil
}

func (s *slateState) runThemePicker(ctx sdk.Context) error {
	initial := ctx.UITheme().Name
	if initial == "" {
		initial = SlateNativeTheme
	}
	picker := NewThemePicker(initial, func() sdk.UITheme { return ctx.UITheme() }, func(name string) string {
		ok, errMsg := ctx.SetTheme(name)
		if !ok {
			if errMsg == "" {
				return fmt.Sprintf("Could not load %s (run /reload to load newly installed Slate themes)", name)
			}
			return errMsg
		}
		return ""
	})
	res, err := ctx.Custom(picker, sdk.RemoteOverlayOptions{
		Title:   "Slate themes",
		Overlay: true,
		OverlayOptions: &sdk.OverlayOptions{
			Anchor: "center",
			Width:  sdk.OverlayCells(88),
		},
	})
	if err != nil {
		// Fallback to ctx.Select in non-overlay/RPC modes.
		var opts []string
		for _, n := range AllShippedThemeNames() {
			opts = append(opts, WithCurrent(n, n == initial))
		}
		choice, ok, serr := ctx.Select("Theme", opts)
		if serr != nil || !ok {
			return nil
		}
		if chosen, ok := choice.(string); ok {
			name := WithoutCurrent(chosen)
			if applied, errMsg := ctx.SetTheme(name); applied {
				ctx.Notify("Theme set to "+name, "info")
			} else {
				ctx.Notify(nonEmptyOr(errMsg, "Could not load "+name), "error")
			}
		}
		return nil
	}
	chosen, _ := res.(string)
	if chosen == "" {
		_, _ = ctx.SetTheme(initial)
		return nil
	}
	if ok, errMsg := ctx.SetTheme(chosen); !ok {
		ctx.Notify(nonEmptyOr(errMsg, "Could not load "+chosen), "error")
		return nil
	}
	label := chosen
	if chosen == SlateNativeTheme {
		label = "system default"
	}
	ctx.Notify("Theme set to "+label, "info")
	return nil
}

func (s *slateState) runPromptPicker(ctx sdk.Context) error {
	s.mu.Lock()
	owner := s.sessionEpoch
	s.mu.Unlock()
	cmds, err := ctx.GetCommands()
	if err != nil {
		ctx.Notify("Could not read prompt templates", "warning")
		return nil
	}
	var items []PromptItem
	skipped := 0
	for _, cmd := range cmds {
		if cmd.Source != "prompt" {
			continue
		}
		if cmd.SourceInfo.Path == "" {
			items = append(items, PromptItem{Name: cmd.Name, Description: cmd.Description, Content: "/" + cmd.Name})
			continue
		}
		d, body, rerr := ReadPromptFile(cmd.SourceInfo.Path)
		if rerr != nil {
			skipped++
			continue
		}
		desc := cmd.Description
		if desc == "" {
			desc = d
		}
		content := body
		if content == "" {
			content = "/" + cmd.Name
		}
		items = append(items, PromptItem{Name: cmd.Name, Description: desc, Content: content})
	}
	s.mu.Lock()
	stale := s.sessionEpoch != owner
	s.mu.Unlock()
	if stale {
		return nil
	}
	if skipped > 0 {
		plural := "s"
		if skipped == 1 {
			plural = ""
		}
		ctx.Notify(fmt.Sprintf("Skipped %d unreadable prompt template%s.", skipped, plural), "warning")
	}
	if len(items) == 0 {
		ctx.Notify("No readable prompt templates. Add templates and run /reload.", "info")
		return nil
	}
	picker := NewPromptPicker(items, func() sdk.UITheme { return ctx.UITheme() })
	res, err := ctx.Custom(picker, sdk.RemoteOverlayOptions{
		Title:   "Prompts",
		Overlay: true,
		OverlayOptions: &sdk.OverlayOptions{
			Anchor: "center",
			Width:  sdk.OverlayCells(60),
		},
	})
	if err != nil {
		names := make([]string, len(items))
		for i, it := range items {
			names[i] = it.Name
		}
		choice, ok, _ := ctx.Select("Prompts", names)
		if ok {
			if sname, ok := choice.(string); ok {
				for _, it := range items {
					if it.Name == sname {
						ctx.PasteToEditor(it.Content)
						break
					}
				}
			}
		}
		return nil
	}
	s.mu.Lock()
	stale = s.sessionEpoch != owner
	s.mu.Unlock()
	if stale {
		return nil
	}
	if text, ok := res.(string); ok && text != "" {
		ctx.PasteToEditor(text)
	}
	return nil
}

func (s *slateState) runSkillPicker(ctx sdk.Context) error {
	s.mu.Lock()
	owner := s.sessionEpoch
	s.mu.Unlock()
	cmds, err := ctx.GetCommands()
	if err != nil {
		ctx.Notify("Could not read skills", "warning")
		return nil
	}
	var items []PromptItem
	skipped := 0
	for _, cmd := range cmds {
		if cmd.Source != "skill" {
			continue
		}
		desc := cmd.Description
		content := ""
		if cmd.SourceInfo.Path != "" {
			d, body, rerr := ReadPromptFile(cmd.SourceInfo.Path)
			if rerr != nil {
				skipped++
				continue
			}
			if desc == "" {
				desc = d
			}
			content = body
		}
		items = append(items, PromptItem{Name: cmd.Name, Description: desc, Content: content})
	}
	s.mu.Lock()
	stale := s.sessionEpoch != owner
	s.mu.Unlock()
	if stale {
		return nil
	}
	if skipped > 0 {
		plural := "s"
		if skipped == 1 {
			plural = ""
		}
		ctx.Notify(fmt.Sprintf("Skipped %d unreadable skill%s.", skipped, plural), "warning")
	}
	if len(items) == 0 {
		ctx.Notify("No readable skills. Add skills and run /reload.", "info")
		return nil
	}
	sort.Slice(items, func(i, j int) bool {
		return strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name)
	})
	labels := make([]string, len(items))
	labelToName := make(map[string]string, len(items))
	for i, it := range items {
		lbl := it.Name
		if it.Description != "" {
			lbl = it.Name + " — " + SidebarText(it.Description, 60)
		}
		labels[i] = lbl
		labelToName[lbl] = it.Name
	}
	choice, ok, _ := ctx.Select("Skills", labels)
	if !ok {
		return nil
	}
	s.mu.Lock()
	stale = s.sessionEpoch != owner
	s.mu.Unlock()
	if stale {
		return nil
	}
	if picked, ok := choice.(string); ok {
		if name := labelToName[picked]; name != "" {
			ctx.PasteToEditor("/" + name + " ")
		}
	}
	return nil
}

func (s *slateState) runShortcutsMenu(ctx sdk.Context) error {
	cfgPath := s.resolveConfigPath(ctx)
	s.mu.Lock()
	owner := s.sessionEpoch
	ownsEditor := HasSurface(s.selected, "editor")
	s.mu.Unlock()
	cur := LoadConfig(cfgPath).Config.Shortcuts
	panel := NewShortcutsPanelWithOptions(cur, ownsEditor, func() sdk.UITheme { return ctx.UITheme() }, func(previous, next map[string]any) string {
		s.mu.Lock()
		stale := s.sessionEpoch != owner
		s.mu.Unlock()
		if stale {
			return "The session changed. Reopen /shortcuts."
		}
		if cfgPath == "" {
			return "Could not resolve Slate settings path"
		}
		cfg, warn, err := SaveConfigPatchFunc(cfgPath, func(raw map[string]any) (map[string]any, string) {
			merged, errMsg := MergeShortcuts(raw["shortcuts"], previous, next)
			if errMsg != "" {
				return nil, errMsg
			}
			return map[string]any{"shortcuts": merged}, ""
		})
		if err != nil {
			return fmt.Sprintf("Could not save Slate settings: %v", err)
		}
		if warn != "" {
			return warn
		}
		s.mu.Lock()
		s.cfg = cfg
		s.mu.Unlock()
		return ""
	})
	res, err := ctx.Custom(panel, sdk.RemoteOverlayOptions{
		Title:   "Slate shortcuts",
		Overlay: true,
		OverlayOptions: &sdk.OverlayOptions{
			Anchor: "center",
			Width:  sdk.OverlayCells(88),
		},
	})
	if err == nil {
		if saved, ok := res.(bool); ok && saved {
			s.mu.Lock()
			stillOwner := s.sessionEpoch == owner
			s.mu.Unlock()
			if stillOwner {
				_ = ctx.WaitForIdle()
				_ = ctx.Reload()
			}
		}
		return nil
	}
	opts := make([]string, len(ShortcutActionSpecs))
	for i, a := range ShortcutActionSpecs {
		k := "(unbound)"
		if IsComposerShortcutAction(a.ID) {
			if eff := EffectiveShortcutKeys(cur, a.ID); len(eff) > 0 {
				k = eff[0]
			}
		} else if cur != nil {
			if v, ok := cur[a.ID].(string); ok && v != "" {
				k = v
			}
		}
		opts[i] = fmt.Sprintf("%s — %s", a.Label, k)
	}
	picked, ok, serr := ctx.Select("Slate Shortcuts (changes require /reload)", opts)
	if serr != nil || !ok {
		return nil
	}
	ps, _ := picked.(string)
	for i, opt := range opts {
		if opt == ps {
			keyVal, ok, _ := ctx.Input("Key chord for "+ShortcutActionSpecs[i].Label+" (blank to clear, e.g. f8 or alt+c)", "")
			if !ok {
				return nil
			}
			ks := strings.TrimSpace(fmt.Sprint(keyVal))
			nextMap := map[string]any{}
			for k, v := range cur {
				nextMap[k] = v
			}
			if ks == "" {
				if IsComposerShortcutAction(ShortcutActionSpecs[i].ID) {
					nextMap[ShortcutActionSpecs[i].ID] = false
				} else {
					delete(nextMap, ShortcutActionSpecs[i].ID)
				}
			} else if isReservedShortcutForAction(ShortcutActionSpecs[i].ID, ks) {
				ctx.Notify(fmt.Sprintf("Shortcut %q is reserved by PiG; choose another key (e.g. f8 or ctrl+shift+s).", ks), "warning")
				return nil
			} else {
				nextMap[ShortcutActionSpecs[i].ID] = strings.ToLower(ks)
			}
			s.applyPatch(ctx, map[string]any{"shortcuts": nextMap}, fmt.Sprintf("Shortcut %s saved. Run /reload to apply.", ShortcutActionSpecs[i].ID))
			return nil
		}
	}
	return nil
}

func wrapSlateAutocomplete(base *sdk.AutocompleteProvider) *sdk.AutocompleteProvider {
	if base == nil {
		return nil
	}
	return base
}

func (s *slateState) showSidebarOverlay(ctx sdk.Context) error {
	s.refreshState(ctx)
	sid, _ := ctx.GetSessionID()
	snamePtr, _ := ctx.GetSessionName()
	sname := ""
	if snamePtr != nil {
		sname = *snamePtr
	}
	branch, _ := ctx.GetBranch()
	turns, msgs, inTok, outTok, cRead, cWrite, cost, hasUsage := ComputeBranchStats(branch)
	var skills, prompts, mcpNames []string
	if cmds, err := ctx.GetCommands(); err == nil {
		for _, c := range cmds {
			switch c.Source {
			case "skill":
				skills = append(skills, strings.TrimPrefix(c.Name, "skill:"))
			case "prompt":
				prompts = append(prompts, c.Name)
			}
		}
	}
	if servers, err := ctx.GetMcpServers(); err == nil {
		for _, sv := range servers {
			mcpNames = append(mcpNames, sv.Name)
		}
	}
	s.mu.Lock()
	snap := SidebarSnapshot{
		SessionID:     sid,
		SessionName:   sname,
		CWD:           s.cwd,
		Model:         s.modelLabel,
		Thinking:      s.thinking,
		Tokens:        s.ctxTokens,
		Percent:       s.ctxPercent,
		ContextWindow: s.ctxWindow,
		Estimated:     s.ctxEst,
		Turns:         turns,
		Messages:      msgs,
		InputTokens:   inTok,
		OutputTokens:  outTok,
		CacheRead:     cRead,
		CacheWrite:    cWrite,
		Cost:          cost,
		HasUsage:      hasUsage,
		LastTurnMs:    s.lastTurnMs,
		StartedAt:     s.sessionStartedAt,
		Skills:        skills,
		Prompts:       prompts,
		MCPServers:    mcpNames,
	}
	s.mu.Unlock()
	body := FormatSidebarDashboard(snap)
	insp := NewTextInspector("Slate Sidebar", body, func() sdk.UITheme { return ctx.UITheme() })
	if _, err := ctx.Custom(insp, sdk.RemoteOverlayOptions{
		Title:   "Slate Sidebar",
		Overlay: true,
		OverlayOptions: &sdk.OverlayOptions{
			Anchor: "top-right",
		},
	}); err != nil {
		ctx.Notify(body, "info")
	}
	return nil
}

func (s *slateState) handleSlateCommand(ctx sdk.Context, args string) error {
	if strings.TrimSpace(strings.ToLower(args)) == "sidebar" {
		return s.showSidebarOverlay(ctx)
	}
	parsed := ParseSlateArgs(args)
	if !parsed.OK {
		ctx.Notify(SlateUsage, "error")
		return nil
	}
	kind := parsed.Kind
	if kind == "menu" {
		choice, ok, err := ctx.Select("Slate", []string{
			"Surfaces", "Density", "Composer metadata", "Sidebar width", "Focused",
			"PID display", "Effort border color", "Progress indicator", "Message length",
			"Theme", "Shortcuts", "Diagnostics", "Report a bug",
		})
		if err != nil || !ok {
			return nil
		}
		switch choice {
		case "Shortcuts":
			return s.runShortcutsMenu(ctx)
		case "Sidebar dashboard":
			return s.showSidebarOverlay(ctx)
		case "Surfaces":
			s.mu.Lock()
			cur := FormatSurfaces(s.cfg.Surfaces)
			s.mu.Unlock()
			in, ok, _ := ctx.Input("Surfaces (names separated by spaces, full, or none; reload required)", cur)
			if !ok {
				return nil
			}
			txt := strings.TrimSpace(fmt.Sprint(in))
			if txt == "" {
				return nil
			}
			sub := "surfaces set " + txt
			if txt == "full" || txt == "none" {
				sub = "surfaces " + txt
			}
			p := ParseSlateArgs(sub)
			if !p.OK || !p.HasSurfaces {
				ctx.Notify(SlateUsage, "error")
				return nil
			}
			s.applyPatch(ctx, map[string]any{"surfaces": toAnySlice(p.Surfaces)}, fmt.Sprintf("Slate surfaces saved: %s. Run /reload (reload required).", FormatSurfaces(p.Surfaces)))
			return nil
		case "Density":
			kind = "density"
		case "Composer metadata":
			kind = "footer"
		case "Sidebar width":
			kind = "width-menu"
		case "Focused":
			kind = "focused"
		case "PID display":
			kind = "pid"
		case "Effort border color":
			kind = "effort-border"
		case "Progress indicator":
			kind = "progress"
		case "Message length":
			kind = "message-length-menu"
		case "Theme":
			kind = "theme-menu"
		case "Diagnostics":
			kind = "diagnostics"
		case "Report a bug":
			kind = "bug"
		default:
			return nil
		}
	}

	switch kind {
	case "diagnostics":
		s.mu.Lock()
		sel := append([]string(nil), s.selected...)
		s.mu.Unlock()
		piVer, err := sdk.Version()
		if err != nil || piVer == "" {
			piVer = "unknown"
		}
		report := s.diag.Report(piVer, sel)
		insp := NewTextInspector("Slate diagnostics", report, func() sdk.UITheme { return ctx.UITheme() })
		if _, err := ctx.Custom(insp, sdk.RemoteOverlayOptions{Overlay: true, OverlayOptions: &sdk.OverlayOptions{Anchor: "center"}}); err != nil {
			ctx.Notify(report, "info")
		}
	case "surfaces":
		if !parsed.HasSurfaces {
			s.mu.Lock()
			saved := FormatSurfaces(s.cfg.Surfaces)
			active := FormatSurfaces(s.selected)
			s.mu.Unlock()
			ctx.Notify(fmt.Sprintf("Slate surfaces: %s. Active: %s. Use /slate surfaces set <names>, full, or none; changes require /reload.", saved, active), "info")
			return nil
		}
		s.applyPatch(ctx, map[string]any{"surfaces": toAnySlice(parsed.Surfaces)}, fmt.Sprintf("Slate surfaces saved: %s. Run /reload (reload required).", FormatSurfaces(parsed.Surfaces)))
	case "density":
		val := parsed.Density
		if val == "" {
			s.mu.Lock()
			cur := s.cfg.Density
			s.mu.Unlock()
			picked, ok, _ := ctx.Select("Density", []string{
				WithCurrent("Comfortable", cur == "comfortable"),
				WithCurrent("Compact", cur == "compact"),
			})
			if !ok {
				return nil
			}
			val = strings.ToLower(WithoutCurrent(fmt.Sprint(picked)))
		}
		return s.toggleDensity(ctx, val)
	case "footer":
		val := parsed.Footer
		if val == "" {
			s.mu.Lock()
			cur := s.cfg.ComposerMetadata
			s.mu.Unlock()
			picked, ok, _ := ctx.Select("Composer metadata", []string{
				WithCurrent("Standard", cur == "standard"),
				WithCurrent("Minimal", cur == "minimal"),
			})
			if !ok {
				return nil
			}
			val = strings.ToLower(WithoutCurrent(fmt.Sprint(picked)))
		}
		return s.toggleFooter(ctx, val)
	case "progress":
		val := parsed.Progress
		if val == "" {
			s.mu.Lock()
			cur := s.cfg.Progress
			s.mu.Unlock()
			opts := make([]string, len(ProgressStyles))
			for i, st := range ProgressStyles {
				opts[i] = WithCurrent(ProgressLabels[st], cur == st)
			}
			picked, ok, _ := ctx.Select("Progress indicator", opts)
			if !ok {
				return nil
			}
			lbl := WithoutCurrent(fmt.Sprint(picked))
			for _, st := range ProgressStyles {
				if ProgressLabels[st] == lbl {
					val = st
					break
				}
			}
		}
		if val != "" {
			s.applyPatch(ctx, map[string]any{"progress": val}, "Progress indicator set to "+ProgressLabels[val])
		}
	case "focused":
		return s.toggleFocused(ctx, parsed.BoolVal)
	case "pid":
		return s.togglePID(ctx, parsed.BoolVal)
	case "effort-border":
		return s.toggleEffortBorder(ctx, parsed.BoolVal)
	case "width":
		var patchVal any
		if parsed.Width != nil {
			patchVal = *parsed.Width
		}
		s.applyPatch(ctx, map[string]any{"sidebarPercent": patchVal, "focused": false}, WidthMessage(parsed.Width))
	case "width-menu":
		s.mu.Lock()
		cur := s.cfg.SidebarPercent
		s.mu.Unlock()
		customLabel := "Custom…"
		isCustom := cur != nil && *cur != SidebarPercentNarrow && *cur != SidebarPercentMedium && *cur != SidebarPercentWide
		if isCustom {
			customLabel = fmt.Sprintf("Custom (%d%%)", *cur)
		}
		opts := []string{
			WithCurrent("Default (20%, up to 40 columns)", cur == nil),
			WithCurrent("Narrow (minimum)", cur != nil && *cur == SidebarPercentNarrow),
			WithCurrent("Medium (30%)", cur != nil && *cur == SidebarPercentMedium),
			WithCurrent("Wide (40%)", cur != nil && *cur == SidebarPercentWide),
			WithCurrent(customLabel, isCustom),
		}
		picked, ok, _ := ctx.Select("Sidebar width", opts)
		if !ok {
			return nil
		}
		k := WithoutCurrent(fmt.Sprint(picked))
		var p *int
		switch k {
		case "Narrow (minimum)":
			v := SidebarPercentNarrow
			p = &v
		case "Medium (30%)":
			v := SidebarPercentMedium
			p = &v
		case "Wide (40%)":
			v := SidebarPercentWide
			p = &v
		case customLabel:
			def := "30"
			if cur != nil && *cur > 0 {
				def = fmt.Sprintf("%d", *cur)
			}
			typed, ok, _ := ctx.Input("Sidebar percent", def)
			if !ok {
				return nil
			}
			parsedPct, valid := ParseSidebarWidthArg(strings.TrimSpace(fmt.Sprint(typed)))
			if !valid || parsedPct == nil {
				ctx.Notify(SlateUsage, "error")
				return nil
			}
			p = parsedPct
		}
		var patchVal any
		if p != nil {
			patchVal = *p
		}
		s.applyPatch(ctx, map[string]any{"sidebarPercent": patchVal, "focused": false}, WidthMessage(p))
	case "message-length":
		var patchVal any
		if parsed.MessageLengthAll {
			patchVal = "all"
		} else if parsed.MessageLength != nil {
			patchVal = *parsed.MessageLength
		}
		s.applyPatch(ctx, map[string]any{"messageLength": patchVal}, MessageLengthMessage(parsed.MessageLength, parsed.MessageLengthAll))
	case "message-length-menu":
		s.mu.Lock()
		cur := s.cfg.MessageLength
		curAll := s.cfg.MessageLengthAll
		s.mu.Unlock()
		customLabel := "Custom…"
		isCustom := !curAll && cur != nil && *cur != MessageLengthDefault && *cur != MessageLengthShort && *cur != MessageLengthLong
		if isCustom {
			customLabel = fmt.Sprintf("Custom (%d)", *cur)
		}
		opts := []string{
			WithCurrent(fmt.Sprintf("Default (%d)", MessageLengthDefault), !curAll && (cur == nil || *cur == MessageLengthDefault)),
			WithCurrent(fmt.Sprintf("%d", MessageLengthShort), !curAll && cur != nil && *cur == MessageLengthShort),
			WithCurrent(fmt.Sprintf("%d", MessageLengthLong), !curAll && cur != nil && *cur == MessageLengthLong),
			WithCurrent("All", curAll),
			WithCurrent(customLabel, isCustom),
		}
		picked, ok, _ := ctx.Select("Message length", opts)
		if !ok {
			return nil
		}
		k := WithoutCurrent(fmt.Sprint(picked))
		switch k {
		case fmt.Sprintf("Default (%d)", MessageLengthDefault):
			s.applyPatch(ctx, map[string]any{"messageLength": nil}, MessageLengthMessage(nil, false))
		case fmt.Sprintf("%d", MessageLengthShort):
			n := MessageLengthShort
			s.applyPatch(ctx, map[string]any{"messageLength": n}, MessageLengthMessage(&n, false))
		case fmt.Sprintf("%d", MessageLengthLong):
			n := MessageLengthLong
			s.applyPatch(ctx, map[string]any{"messageLength": n}, MessageLengthMessage(&n, false))
		case "All":
			s.applyPatch(ctx, map[string]any{"messageLength": "all"}, MessageLengthMessage(nil, true))
		case customLabel:
			def := fmt.Sprintf("%d", MessageLengthDefault)
			if cur != nil {
				def = fmt.Sprintf("%d", *cur)
			}
			typed, ok, _ := ctx.Input("Visible messages", def)
			if !ok {
				return nil
			}
			val, all, valid := ParseMessageLengthArg(strings.TrimSpace(fmt.Sprint(typed)))
			if !valid {
				ctx.Notify(SlateUsage, "error")
				return nil
			}
			var pv any
			if all {
				pv = "all"
			} else if val != nil {
				pv = *val
			}
			s.applyPatch(ctx, map[string]any{"messageLength": pv}, MessageLengthMessage(val, all))
		}
	case "theme-menu":
		return s.runThemePicker(ctx)
	case "style":
		val := parsed.SidebarStyle
		if val == "" {
			s.mu.Lock()
			cur := s.cfg.SidebarStyle
			if cur == "" {
				cur = "default"
			}
			s.mu.Unlock()
			picked, ok, _ := ctx.Select("Sidebar style", []string{
				WithCurrent("Default", cur == "default"),
				WithCurrent("Compact", cur == "compact"),
			})
			if !ok {
				return nil
			}
			val = strings.ToLower(WithoutCurrent(fmt.Sprint(picked)))
		}
		s.applyPatch(ctx, map[string]any{"sidebarStyle": val}, "Sidebar style set to "+val)
	case "token-details":
		s.mu.Lock()
		next := !s.cfg.SidebarTokenDetails
		s.mu.Unlock()
		if parsed.BoolVal != nil {
			next = *parsed.BoolVal
		}
		label := "off"
		if next {
			label = "on"
		}
		s.applyPatch(ctx, map[string]any{"sidebarTokenDetails": next}, "Sidebar token details "+label)
	case "session-label":
		val := parsed.SessionLabel
		if val == "" {
			s.mu.Lock()
			cur := s.cfg.SessionLabel
			if cur == "" {
				cur = "id"
			}
			s.mu.Unlock()
			picked, ok, _ := ctx.Select("Session label", []string{
				WithCurrent("ID", cur == "id"),
				WithCurrent("Name", cur == "name"),
				WithCurrent("Off", cur == "off"),
			})
			if !ok {
				return nil
			}
			val = strings.ToLower(WithoutCurrent(fmt.Sprint(picked)))
		}
		s.applyPatch(ctx, map[string]any{"sessionLabel": val}, "Session label set to "+val)
	case "bug":
		cmd, cmdArgs := platformOpenArgs(SlateIssuesURL)
		if res, err := ctx.ExecWithOptions(cmd, cmdArgs, sdk.ExecOptions{Timeout: 5000}); err != nil || res == nil || res.ExitCode != 0 {
			ctx.Notify("Open "+SlateIssuesURL, "error")
		}
	}
	return nil
}

func platformOpenArgs(target string) (string, []string) {
	switch runtime.GOOS {
	case "darwin":
		return "open", []string{target}
	case "windows":
		return "cmd", []string{"/c", "start", "", target}
	default:
		return "xdg-open", []string{target}
	}
}
