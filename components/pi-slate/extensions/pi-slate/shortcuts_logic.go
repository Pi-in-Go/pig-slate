package pislate

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/MichaelKinsy/PiG/extensions/sdk/tui"
)

// isWindowsKeys mirrors upstream shortcuts.ts:
// process.platform === "win32" || (process.platform === "linux" && !!(process.env.WSL_DISTRO_NAME || process.env.WSL_INTEROP))
func isWindowsKeys() bool {
	return isWindowsKeysFor(runtime.GOOS, os.Getenv)
}

func isWindowsKeysFor(goos string, getenv func(string) string) bool {
	if goos == "windows" {
		return true
	}
	return goos == "linux" && (getenv("WSL_DISTRO_NAME") != "" || getenv("WSL_INTEROP") != "")
}

// ShortcutClassification mirrors upstream shortcuts.ts KeyClassification.
type ShortcutClassification struct {
	Kind        string   // "free" | "pi" | "moved" | "reserved" | "viewport" | "editor" | "global" | "editing" | "needs-modifier" | "unsupported"
	Key         string   // normalized key when Kind is "free", "pi", or "moved"
	Description string   // Pi binding description when Kind is "reserved" or "pi"
	Owners      []string // Slate action IDs when Kind is "moved"
}

func (c ShortcutClassification) Allowed() bool {
	return c.Kind == "free" || c.Kind == "pi" || c.Kind == "moved"
}

func (c ShortcutClassification) StatusText() string {
	switch c.Kind {
	case "free":
		return "Ready"
	case "pi":
		return "Replaces Pi's " + c.Description
	case "reserved":
		return "Reserved by Pi: " + c.Description
	case "viewport":
		return "Used by Pi's viewport"
	case "editor":
		return "Used by Slate's editor"
	case "global":
		return "Used by Pi"
	case "editing":
		return "Used for editing — add ctrl or alt"
	case "needs-modifier":
		return "Add Ctrl, Alt or Cmd/Win"
	case "unsupported":
		return "Not supported by Pi"
	case "moved":
		label := ""
		if len(c.Owners) > 0 {
			for _, a := range ShortcutActionSpecs {
				if a.ID == c.Owners[0] {
					label = a.Label
					break
				}
			}
		}
		return "Moved from " + label
	default:
		return "Not supported by Pi"
	}
}

var (
	shortcutModifiers = []string{"ctrl", "shift", "alt", "super"}
	shortcutSpecial   = map[string]string{
		"escape": "escape", "esc": "escape", "enter": "enter", "return": "enter",
		"tab": "tab", "space": "space", "backspace": "backspace", "delete": "delete",
		"insert": "insert", "clear": "clear", "home": "home", "end": "end",
		"pageup": "pageUp", "pagedown": "pageDown", "up": "up", "down": "down",
		"left": "left", "right": "right",
		"f1": "f1", "f2": "f2", "f3": "f3", "f4": "f4", "f5": "f5", "f6": "f6",
		"f7": "f7", "f8": "f8", "f9": "f9", "f10": "f10", "f11": "f11", "f12": "f12",
	}
	shortcutTerminalAliases = map[string]string{
		"return": "enter", "esc": "escape", "del": "delete", "ins": "insert",
		"pgup": "pageup", "pgdn": "pagedown",
		"ctrl+i": "tab", "ctrl+m": "enter", "ctrl+[": "escape",
	}
	reFunctionKey = regexp.MustCompile(`^f([1-9]|1[0-2])$`)
	reAlphaNum    = regexp.MustCompile(`^[a-z0-9]$`)
	shortcutSyms  = "`1234567890-=[]\\;'.,/~!@#$%^&*()_+{}|:\"<>?"
)

type parsedChord struct {
	base string
	mods []string
	key  string
}

func parseChordParts(value string, aliases bool) (parsedChord, bool) {
	chord := strings.ToLower(strings.TrimSpace(value))
	if chord == "" {
		return parsedChord{}, false
	}
	plus := chord == "+" || strings.HasSuffix(chord, "++")
	trimmed := chord
	if plus {
		trimmed = chord[:len(chord)-1]
	}
	rawParts := strings.Split(trimmed, "+")
	for i := range rawParts {
		rawParts[i] = strings.TrimSpace(rawParts[i])
	}
	part := rawParts[len(rawParts)-1]
	if plus {
		part = "+"
	}
	var base string
	if reAlphaNum.MatchString(part) || (len(part) == 1 && strings.Contains(shortcutSyms, part)) {
		base = part
	} else if sp, ok := shortcutSpecial[part]; ok {
		base = sp
	} else {
		return parsedChord{}, false
	}
	seenMods := make(map[string]bool, 4)
	for _, m := range rawParts[:len(rawParts)-1] {
		if aliases {
			switch m {
			case "cmd", "command", "win", "windows":
				m = "super"
			}
		}
		if !slices.Contains(shortcutModifiers, m) || seenMods[m] {
			return parsedChord{}, false
		}
		seenMods[m] = true
	}
	var mods []string
	for _, m := range shortcutModifiers {
		if seenMods[m] {
			mods = append(mods, m)
		}
	}
	parts := append(append([]string(nil), mods...), base)
	return parsedChord{base: base, mods: mods, key: strings.Join(parts, "+")}, true
}

// CanonicalShortcutKey folds terminal aliases (Ctrl+I -> tab, Esc -> escape, etc.).
func CanonicalShortcutKey(key string) (string, bool) {
	low := strings.ToLower(strings.TrimSpace(key))
	if aliased, ok := shortcutTerminalAliases[low]; ok {
		low = aliased
	}
	ch, ok := parseChordParts(low, true)
	if !ok {
		return "", false
	}
	return ch.key, true
}

func sameShortcutKey(a, b string) bool {
	ca, oka := CanonicalShortcutKey(a)
	cb, okb := CanonicalShortcutKey(b)
	if !oka || !okb {
		return false
	}
	return ca == cb
}

type piBindingEntry struct {
	id          string
	description string
	keys        []string
	reserved    bool
	viewport    bool
}

func defaultPiBindingsFor(goos string, getenv func(string) string) []piBindingEntry {
	win := isWindowsKeysFor(goos, getenv)
	cycleBack := "ctrl+shift+p"
	followUp := "alt+enter"
	altSearch := "alt+f"
	altPrev := "alt+up"
	altNext := "alt+down"
	if win {
		cycleBack = "alt+p"
		followUp = "ctrl+q"
		altSearch = "ctrl+f"
		altPrev = "ctrl+up"
		altNext = "ctrl+down"
	}
	suspendKeys := []string{"ctrl+z"}
	if goos == "windows" {
		suspendKeys = nil
	}
	return []piBindingEntry{
		{id: "app.interrupt", description: "Interrupt", keys: []string{"escape"}, reserved: true},
		{id: "app.clear", description: "Clear", keys: []string{"ctrl+c"}, reserved: true},
		{id: "app.exit", description: "Exit", keys: []string{"ctrl+d"}, reserved: true},
		{id: "app.suspend", description: "Suspend", keys: suspendKeys, reserved: true},
		{id: "app.thinking.cycle", description: "Cycle thinking level", keys: []string{"shift+tab"}, reserved: true},
		{id: "app.model.cycleForward", description: "Cycle model forward", keys: []string{"ctrl+p"}, reserved: true},
		{id: "app.model.cycleBackward", description: "Cycle model backward", keys: []string{cycleBack}, reserved: true},
		{id: "app.model.select", description: "Select model", keys: []string{"ctrl+l"}, reserved: true},
		{id: "app.tools.expand", description: "Expand tools", keys: []string{"ctrl+o"}, reserved: true},
		{id: "app.thinking.toggle", description: "Toggle thinking", keys: []string{"ctrl+t"}, reserved: true},
		{id: "app.editor.external", description: "External editor", keys: []string{"ctrl+g"}, reserved: true},
		{id: "app.message.copy", description: "Copy last message", keys: []string{"ctrl+x"}, reserved: true},
		{id: "app.message.followUp", description: "Follow up", keys: []string{followUp}, reserved: true},
		{id: "tui.input.submit", description: "Submit", keys: []string{"enter"}, reserved: true},
		{id: "tui.select.confirm", description: "Confirm", keys: []string{"enter"}, reserved: true},
		{id: "tui.select.cancel", description: "Cancel", keys: []string{"escape"}, reserved: true},
		{id: "tui.input.copy", description: "Copy", keys: []string{"ctrl+c"}, reserved: true},
		{id: "tui.editor.deleteToLineEnd", description: "Delete to line end", keys: []string{"ctrl+k"}, reserved: true},
		{id: "tui.altScreen.search", description: "Search", keys: []string{altSearch}, viewport: true},
		{id: "tui.altScreen.previousPrompt", description: "Previous prompt", keys: []string{altPrev}, viewport: true},
		{id: "tui.altScreen.nextPrompt", description: "Next prompt", keys: []string{altNext}, viewport: true},
	}
}

func isEditingBaseKey(base string) bool {
	if reFunctionKey.MatchString(base) {
		return false
	}
	_, ok := shortcutSpecial[strings.ToLower(base)]
	return ok
}

// ClassifyShortcutKey mirrors upstream shortcuts.ts classifyKey, including Windows/WSL
// reserved key overrides, composer overrides ("Replaces Pi"), and moving from another Slate action.
func ClassifyShortcutKey(value, actionID string, draft map[string]any, ownsEditor bool) ShortcutClassification {
	return classifyShortcutKeyFor(value, actionID, draft, ownsEditor, runtime.GOOS, os.Getenv)
}

func classifyShortcutKeyFor(value, actionID string, draft map[string]any, ownsEditor bool, goos string, getenv func(string) string) ShortcutClassification {
	chord, ok := parseChordParts(value, true)
	if !ok {
		return ShortcutClassification{Kind: "unsupported"}
	}
	hasNonShiftMod := false
	for _, m := range chord.mods {
		if m != "shift" {
			hasNonShiftMod = true
			break
		}
	}
	if !hasNonShiftMod && !reFunctionKey.MatchString(chord.base) {
		if len(chord.base) > 1 {
			return ShortcutClassification{Kind: "editing"}
		}
		return ShortcutClassification{Kind: "needs-modifier"}
	}
	if sameShortcutKey(chord.key, "ctrl+shift+d") {
		return ShortcutClassification{Kind: "global"}
	}
	composer := actionID != "" && IsComposerShortcutAction(actionID)
	bindings := defaultPiBindingsFor(goos, getenv)
	var matched []piBindingEntry
	for _, b := range bindings {
		for _, k := range b.keys {
			if sameShortcutKey(chord.key, k) {
				matched = append(matched, b)
				break
			}
		}
	}
	for _, b := range matched {
		if b.reserved && !composer {
			return ShortcutClassification{Kind: "reserved", Description: b.description}
		}
	}
	if isEditingBaseKey(chord.base) && len(chord.mods) == 0 {
		return ShortcutClassification{Kind: "editing"}
	}
	for _, b := range matched {
		if b.viewport {
			return ShortcutClassification{Kind: "viewport"}
		}
	}
	owners := shortcutOwners(chord.key, actionID, draft, ownsEditor)
	if len(owners) > 0 {
		return ShortcutClassification{Kind: "moved", Key: chord.key, Owners: owners}
	}
	if len(matched) > 0 {
		return ShortcutClassification{Kind: "pi", Key: chord.key, Description: matched[0].description}
	}
	return ShortcutClassification{Kind: "free", Key: chord.key}
}

func shortcutOwners(key, actionID string, draft map[string]any, ownsEditor bool) []string {
	if draft == nil {
		return nil
	}
	var explicit []string
	for _, a := range ShortcutActionSpecs {
		if a.ID == actionID {
			continue
		}
		if bound, ok := draft[a.ID].(string); ok && bound != "" && sameShortcutKey(key, bound) {
			explicit = append(explicit, a.ID)
		}
	}
	if len(explicit) > 0 {
		return explicit
	}
	if actionID != "" {
		if own, ok := draft[actionID].(string); ok && own != "" && sameShortcutKey(key, own) {
			return nil
		}
	}
	if !ownsEditor {
		return nil
	}
	var defaults []string
	for _, a := range ShortcutActionSpecs {
		if a.ID == actionID || !IsComposerShortcutAction(a.ID) {
			continue
		}
		if _, hasExplicit := draft[a.ID]; hasExplicit {
			continue
		}
		for _, bound := range EffectiveShortcutKeys(draft, a.ID) {
			if sameShortcutKey(key, bound) {
				defaults = append(defaults, a.ID)
				break
			}
		}
	}
	return defaults
}

// MergeShortcuts mirrors upstream shortcuts.ts mergeShortcuts for multi-session merge safety:
// refuses divergent edits to the same action and detects cross-session key conflicts.
func MergeShortcuts(diskRaw any, initial, draft map[string]any) (map[string]any, string) {
	raw := map[string]any{}
	if m, ok := diskRaw.(map[string]any); ok {
		for k, v := range m {
			raw[k] = v
		}
	}
	refuse := func(reason string) (map[string]any, string) {
		return nil, fmt.Sprintf("Shortcuts not saved: %s. Reopen /shortcuts.", reason)
	}
	var changed []string
	for _, a := range ShortcutActionSpecs {
		iv, iok := initial[a.ID]
		dv, dok := draft[a.ID]
		if iok == dok && iv == dv {
			continue
		}
		if !IsComposerShortcutAction(a.ID) {
			is, _ := iv.(string)
			ds, _ := dv.(string)
			if is == ds {
				continue
			}
		}
		changed = append(changed, a.ID)
	}
	for _, id := range changed {
		curVal, curOK := raw[id]
		initVal, initOK := initial[id]
		wantVal, wantOK := draft[id]
		var sameCurInit, sameCurWant bool
		if IsComposerShortcutAction(id) {
			sameCurInit = curOK == initOK && curVal == initVal
			sameCurWant = curOK == wantOK && curVal == wantVal
		} else {
			cs, _ := curVal.(string)
			is, _ := initVal.(string)
			ws, _ := wantVal.(string)
			sameCurInit = cs == is
			sameCurWant = cs == ws
		}
		if !sameCurInit && !sameCurWant {
			label := id
			for _, a := range ShortcutActionSpecs {
				if a.ID == id {
					label = a.Label
					break
				}
			}
			return refuse(label + " changed in another session")
		}
		if !wantOK {
			delete(raw, id)
		} else {
			raw[id] = wantVal
		}
	}
	// Check for cross-action key collisions after merge.
	for _, a := range ShortcutActionSpecs {
		ks, ok := raw[a.ID].(string)
		if !ok || ks == "" {
			continue
		}
		for _, b := range ShortcutActionSpecs {
			if b.ID == a.ID {
				continue
			}
			bs, ok := raw[b.ID].(string)
			if !ok || bs == "" {
				continue
			}
			if sameShortcutKey(ks, bs) {
				if slices.Contains(changed, a.ID) {
					return refuse(fmt.Sprintf("%s is now used by %s", FormatShortcutLabel(ks), b.Label))
				}
				return refuse(fmt.Sprintf("%s is now used by %s", FormatShortcutLabel(bs), a.Label))
			}
		}
	}
	return raw, ""
}

func extractMCPServerKeys(text string) []string {
	var obj map[string]any
	if err := json.Unmarshal([]byte(text), &obj); err != nil {
		return nil
	}
	servers, ok := obj["mcpServers"].(map[string]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(servers))
	for k := range servers {
		if k != "" {
			out = append(out, k)
		}
	}
	return out
}

// isReservedShortcut checks whether key is reserved for a global (non-composer) Slate shortcut,
// respecting Windows/WSL platform bindings.
func isReservedShortcut(key string) bool {
	c := ClassifyShortcutKey(key, "", nil, true)
	return !c.Allowed()
}

func isReservedShortcutForAction(id, key string) bool {
	c := ClassifyShortcutKey(key, id, nil, true)
	return !c.Allowed()
}

func normalizeKeyDataForRemoval(data string) string {
	if tui.MatchesKey(data, tui.Key.Enter) {
		return "enter"
	}
	if tui.MatchesKey(data, tui.Key.Space) {
		return "space"
	}
	if tui.MatchesKey(data, tui.Key.Tab) {
		return "tab"
	}
	if tui.MatchesKey(data, tui.Key.Backspace) {
		return "backspace"
	}
	if tui.MatchesKey(data, tui.Key.Delete) {
		return "delete"
	}
	return parseRecordedKeyName(data)
}

func removalKeyLabel(token string) string {
	if token == "delete" {
		return "Del"
	}
	return FormatShortcutLabel(token)
}

// ResolveMCPConfigSnapshot reads global ~/.pi/agent/mcp.json and (when trusted)
// project <cwd>/.pi/mcp.json, merging with extension-registered MCP servers.
// Matches upstream sidebar-mcp.ts.
func ResolveMCPConfigSnapshot(agentDir, cwd string, trusted bool, registered []string) ([]string, string) {
	names := make(map[string]bool)
	var errMsg string
	readFile := func(p string) {
		data, err := os.ReadFile(p)
		if err != nil {
			if !os.IsNotExist(err) && errMsg == "" {
				errMsg = "MCP config unreadable"
			}
			return
		}
		text := strings.TrimPrefix(string(data), "\uFEFF")
		if !strings.Contains(text, "{") {
			if errMsg == "" {
				errMsg = "MCP config unreadable"
			}
			return
		}
		// Lightweight parse: only extract top-level mcpServers keys.
		for _, name := range extractMCPServerKeys(text) {
			names[name] = true
		}
	}
	if agentDir != "" {
		readFile(filepath.Join(agentDir, "mcp.json"))
	}
	if trusted && cwd != "" {
		readFile(filepath.Join(cwd, ".pi", "mcp.json"))
	}
	for _, r := range registered {
		if r != "" {
			names[r] = true
		}
	}
	out := make([]string, 0, len(names))
	for k := range names {
		out = append(out, k)
	}
	slices.Sort(out)
	return out, errMsg
}
