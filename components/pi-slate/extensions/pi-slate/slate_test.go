package pislate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
	"github.com/MichaelKinsy/PiG/extensions/sdk/tui"
)

func TestParseConfigFreshAndLegacyAndMalformed(t *testing.T) {
	// ENOENT -> fresh defaults
	fresh := ParseConfig(nil)
	if fresh.Error != "" {
		t.Fatalf("unexpected error: %s", fresh.Error)
	}
	if FormatSurfaces(fresh.Config.Surfaces) != "editor sidebar tool-cards" {
		t.Fatalf("fresh surfaces = %q", FormatSurfaces(fresh.Config.Surfaces))
	}
	if !fresh.Config.Focused || fresh.Config.Density != "comfortable" || fresh.Config.ComposerMetadata != "standard" {
		t.Fatalf("unexpected fresh defaults: %+v", fresh.Config)
	}

	// Legacy file without surfaces -> migrates to all 6 surfaces
	legacy := `{"footer":"minimal","density":"compact","showPid":true,"progress":"snake","focused":false,"sidebarPercent":30,"messageLength":200}`
	p := ParseConfig(&legacy)
	if p.Error != "" {
		t.Fatalf("legacy error: %s", p.Error)
	}
	if len(p.Config.Surfaces) != len(AllSurfaces) {
		t.Fatalf("expected all 6 surfaces, got %v", p.Config.Surfaces)
	}
	if p.Config.ComposerMetadata != "minimal" || p.Config.Density != "compact" || !p.Config.ShowPID || p.Config.Progress != "snake" || p.Config.Focused {
		t.Fatalf("legacy fields mismatch: %+v", p.Config)
	}
	if p.Config.SidebarPercent == nil || *p.Config.SidebarPercent != 30 {
		t.Fatalf("sidebarPercent = %v", p.Config.SidebarPercent)
	}
	if p.Config.MessageLength == nil || *p.Config.MessageLength != 200 {
		t.Fatalf("messageLength = %v", p.Config.MessageLength)
	}

	// Malformed JSON preserves error and disables surfaces
	bad := `{not-json`
	m := ParseConfig(&bad)
	if m.Error == "" || len(m.Config.Surfaces) != 0 {
		t.Fatalf("expected parse error and empty surfaces, got %+v", m)
	}

	// Unknown surface rejected
	unk := `{"version":1,"surfaces":["editor","bogus"]}`
	u := ParseConfig(&unk)
	if u.Error == "" {
		t.Fatalf("expected error for unknown surface")
	}
}

func TestSaveConfigPatchAtomicAndPreservesUnknownKeys(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pi-slate.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"surfaces":["editor","sidebar"],"customUserKey":"keep-me"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, warn, err := SaveConfigPatch(path, map[string]any{
		"density":          "compact",
		"composerMetadata": "minimal",
		"progress":         "cylon-scanner",
	})
	if err != nil || warn != "" {
		t.Fatalf("SaveConfigPatch failed: err=%v warn=%q", err, warn)
	}
	if cfg.Density != "compact" || cfg.ComposerMetadata != "minimal" || cfg.Progress != "cylon-scanner" {
		t.Fatalf("unexpected saved config: %+v", cfg)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, `"customUserKey": "keep-me"`) || !strings.Contains(text, `"footer": "minimal"`) {
		t.Fatalf("expected unknown key and legacy footer mirror preserved:\n%s", text)
	}
}

func TestSaveConfigPatchPreservesModeAndSymlinkTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real-slate.json")
	if err := os.WriteFile(target, []byte(`{"version":1,"surfaces":["editor"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "pi-slate.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, warn, err := SaveConfigPatch(link, map[string]any{"density": "compact"}); err != nil || warn != "" {
		t.Fatalf("SaveConfigPatch failed: err=%v warn=%q", err, warn)
	}
	linfo, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if linfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected %s to remain a symlink", link)
	}
	tinfo, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if got := tinfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("expected mode 0600 preserved, got %04o", got)
	}
}

func TestParseSlateArgsAndCompletions(t *testing.T) {
	cases := []struct {
		in   string
		ok   bool
		kind string
	}{
		{"", true, "menu"},
		{"diagnostics", true, "diagnostics"},
		{"surfaces full", true, "surfaces"},
		{"surfaces none", true, "surfaces"},
		{"surfaces set editor tool-cards", true, "surfaces"},
		{"surfaces set bogus", false, ""},
		{"density compact", true, "density"},
		{"footer minimal", true, "footer"},
		{"width 35%", true, "width"},
		{"width 99%", false, ""},
		{"focused on", true, "focused"},
		{"pid off", true, "pid"},
		{"effort-border on", true, "effort-border"},
		{"progress dna-helix", true, "progress"},
		{"progress bogus", false, ""},
		{"message-length all", true, "message-length"},
		{"message-length 150", true, "message-length"},
		{"theme", true, "theme-menu"},
		{"bug", true, "bug"},
	}
	for _, tc := range cases {
		got := ParseSlateArgs(tc.in)
		if got.OK != tc.ok || (tc.ok && got.Kind != tc.kind) {
			t.Errorf("ParseSlateArgs(%q) = {OK:%v Kind:%q}, want {OK:%v Kind:%q}", tc.in, got.OK, got.Kind, tc.ok, tc.kind)
		}
	}

	comps := SlateArgumentCompletions("surfaces set editor ")
	if len(comps) != 5 {
		t.Fatalf("expected 5 remaining surface completions, got %v", comps)
	}
	for _, c := range comps {
		if strings.HasSuffix(c, " editor") {
			t.Fatalf("duplicate surface suggested: %q", c)
		}
	}
}

func TestWorkingAnimationsDeterministicAndBounded(t *testing.T) {
	if WaveFrame(0) != WaveFrame(WavePeriod) || tui.VisibleWidth(WaveFrame(3)) != 7 {
		t.Fatalf("wave periodicity/width failed: f0=%q fP=%q", WaveFrame(0), WaveFrame(WavePeriod))
	}
	if HelixFrame(0) != HelixFrame(HelixPeriod) || tui.VisibleWidth(HelixFrame(2)) != 7 {
		t.Fatalf("helix periodicity/width failed: f0=%q fP=%q", HelixFrame(0), HelixFrame(HelixPeriod))
	}
	c0 := CylonFrame(0, 12)
	if c0 != "[==        ]" || CylonFrame(0, 12) != CylonFrame(CylonPeriod, 12) {
		t.Fatalf("cylon frame mismatch: %q", c0)
	}
	s0 := SnakeFrame(0, 20)
	if tui.VisibleWidth(s0) != 20 || !strings.Contains(s0, "@") || !strings.Contains(s0, ">") {
		t.Fatalf("snake frame mismatch: %q", s0)
	}
}

func TestAll63ShippedThemeFilesMatchCatalog(t *testing.T) {
	names := AllShippedThemeNames()
	if len(names) != 63 {
		t.Fatalf("expected 63 shipped themes, got %d", len(names))
	}
	themesDir := filepath.Join("..", "..", "themes")
	for _, name := range names {
		p := filepath.Join(themesDir, name+".json")
		if _, err := os.Stat(p); err != nil {
			t.Errorf("missing theme JSON file %s: %v", p, err)
		}
	}
	choices := SlateThemeChoices("catppuccin-mocha-lavender")
	if len(choices) != 7 { // System + 4 Catppuccin flavors + Tokyo Night + Black Metal
		t.Fatalf("expected 7 theme families, got %d", len(choices))
	}
}

func TestRenderSlateHeaderAndCallouts(t *testing.T) {
	var th sdk.UITheme
	rows := RenderSlateHeader(80, "/Users/dev/my-project", SlateVersion, "claude-sonnet-4", "high", "minimal", th)
	if len(rows) != 3 {
		t.Fatalf("expected 3 header rows, got %d", len(rows))
	}
	for i, row := range rows {
		if !strings.HasPrefix(row, " ") {
			t.Fatalf("row %d missing 1-cell leading inset: %q", i, row)
		}
		if got := tui.VisibleWidth(row); got != 80 {
			t.Fatalf("row %d visible width = %d, want 80", i, got)
		}
	}
	plain0 := tui.StripTerminalSequences(rows[0])
	prefix, _, ok := strings.Cut(plain0, "Pi Agent v"+SlateVersion)
	if !ok || tui.VisibleWidth(prefix) != 6 {
		t.Fatalf("expected inset header title at visible col 6, got col %d in %q", tui.VisibleWidth(prefix), plain0)
	}
	joined := tui.StripTerminalSequences(strings.Join(rows, "\n"))
	if !strings.Contains(joined, "Pi Agent v0.4.3") || !strings.Contains(joined, "~/my-project") || !strings.Contains(joined, "claude-sonnet-4 · high") {
		t.Fatalf("unexpected header content:\n%s", joined)
	}

	// Narrow fallback (<12 cols) also keeps the 1-cell leading inset and exact width.
	for _, w := range []int{1, 8, 11, 12} {
		narrow := RenderSlateHeader(w, "/Users/dev/my-project", SlateVersion, "claude-sonnet-4", "high", "minimal", th)
		if len(narrow) != 3 {
			t.Fatalf("width=%d: expected 3 rows, got %d", w, len(narrow))
		}
		for i, row := range narrow {
			if !strings.HasPrefix(row, " ") || tui.VisibleWidth(row) != w {
				t.Fatalf("width=%d row %d: inset/width mismatch: len=%d row=%q", w, i, tui.VisibleWidth(row), row)
			}
		}
	}

	md := "> [!NOTE]\n> Important **detail** here.\n\n```md\n> [!WARNING]\n> inside fence\n```"
	out := DecorateCallouts(md, th, 80)
	if !strings.Contains(out, "│ **Note**") || !strings.Contains(out, "│ Important **detail** here.") {
		t.Fatalf("callout not decorated:\n%s", out)
	}
	if !strings.Contains(out, "> [!WARNING]") {
		t.Fatalf("fenced callout must not be rewritten:\n%s", out)
	}
}

func TestHeaderLogoRespectsNoColor(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	if got := PaintLogo("█", true); got != "█" {
		t.Fatalf("PaintLogo emitted ANSI under NO_COLOR: %q", got)
	}
	top, bot := PiLogoLines(true)
	if strings.Contains(top, "\x1b[") || strings.Contains(bot, "\x1b[") {
		t.Fatalf("PiLogoLines emitted ANSI under NO_COLOR: %q / %q", top, bot)
	}
	if got := PiWordmark(); got != "Pi" {
		t.Fatalf("PiWordmark emitted ANSI under NO_COLOR: %q", got)
	}
}

func TestRenderDiffCardSplitAndUnifiedAndReadGrouper(t *testing.T) {
	patch := "--- a/foo.go\n+++ b/foo.go\n@@ -1,3 +1,3 @@\n package main\n-var x = 1\n+var x = 2\n func main() {}\n"
	splitLines := RenderDiffCard(patch, "edit", false, 120, "tokyo-night")
	if len(splitLines) < 4 {
		t.Fatalf("expected split diff lines, got %d", len(splitLines))
	}
	head := tui.StripTerminalSequences(splitLines[0])
	if !strings.Contains(head, "diff · split · +1 -1") {
		t.Fatalf("unexpected split header: %q", head)
	}
	for i, ln := range splitLines {
		if w := tui.VisibleWidth(ln); w != 120 {
			t.Fatalf("split line %d width = %d, want 120", i, w)
		}
	}

	uniLines := RenderDiffCard(patch, "edit", false, 80, "catppuccin-mocha-lavender")
	if !strings.Contains(tui.StripTerminalSequences(uniLines[0]), "diff · unified · +1 -1") {
		t.Fatalf("unexpected unified header: %q", tui.StripTerminalSequences(uniLines[0]))
	}

	g := NewReadGrouper()
	g.SeeRead(ReadItem{ID: "r1", Path: "a.go"}, "m1")
	grp := g.SeeRead(ReadItem{ID: "r2", Path: "b.go", Range: ":1-20"}, "m1")
	if ReadCallText(grp, ReadItem{}) != "read 2 files" {
		t.Fatalf("unexpected grouped read text: %q", ReadCallText(grp, ReadItem{}))
	}
	lines := ReadResultLines(grp, true)
	if len(lines) != 2 || lines[1] != "  b.go:1-20" {
		t.Fatalf("unexpected read result lines: %v", lines)
	}
}

func TestThemePickerAndPromptPickerAndInspectorInteraction(t *testing.T) {
	var th sdk.UITheme
	var previewed []string
	tp := NewThemePicker("tokyo-night", func() sdk.UITheme { return th }, func(name string) string {
		previewed = append(previewed, name)
		return ""
	})
	lines := tp.Render(80)
	if len(lines) < 6 {
		t.Fatalf("expected rendered theme picker rows, got %d", len(lines))
	}
	res, err := tp.HandleInput("\x1b[B") // Down -> Black Metal
	if err != nil || res.Done {
		t.Fatalf("unexpected result on Down: %+v %v", res, err)
	}
	if len(previewed) != 1 || previewed[0] != "black-metal" {
		t.Fatalf("expected live preview of black-metal, got %v", previewed)
	}
	res, err = tp.HandleInput("\r") // Confirm single-variant Black Metal
	if err != nil || !res.Done || res.Value != "black-metal" {
		t.Fatalf("expected confirm black-metal, got %+v %v", res, err)
	}

	pp := NewPromptPicker([]PromptItem{
		{Name: "review", Description: "Code review", Content: "Review this PR"},
		{Name: "tests", Description: "Write unit tests", Content: "Add tests"},
	}, func() sdk.UITheme { return th })
	_, _ = pp.HandleInput("t")
	_, _ = pp.HandleInput("e")
	res, _ = pp.HandleInput("\r")
	if !res.Done || res.Value != "Add tests" {
		t.Fatalf("prompt picker filter+select failed: %+v", res)
	}

	insp := NewTextInspector("Slate diagnostics", "line 1\nline 2", func() sdk.UITheme { return th })
	if len(insp.Render(60)) < 4 {
		t.Fatalf("inspector failed to render")
	}
	res, _ = insp.HandleInput("\x1b")
	if !res.Done {
		t.Fatalf("inspector Esc did not close")
	}
}

func TestMenusHandleKittyCSIuKeys(t *testing.T) {
	var th sdk.UITheme
	tp := NewThemePicker("tokyo-night", func() sdk.UITheme { return th }, func(string) string { return "" })
	// Kitty CSI-u Down (\x1b[1;1B) -> Black Metal, then Kitty CSI-u Enter (\x1b[13u)
	res, err := tp.HandleInput("\x1b[1;1B")
	if err != nil || res.Done {
		t.Fatalf("Kitty Down failed: %+v %v", res, err)
	}
	// Key release must be ignored
	res, err = tp.HandleInput("\x1b[13;1:3u")
	if err != nil || res.Done {
		t.Fatalf("Kitty key release should be ignored: %+v %v", res, err)
	}
	res, err = tp.HandleInput("\x1b[13u")
	if err != nil || !res.Done || res.Value != "black-metal" {
		t.Fatalf("Kitty Enter confirm failed: %+v %v", res, err)
	}

	insp := NewTextInspector("Slate diagnostics", "line 1\nline 2", func() sdk.UITheme { return th })
	res, err = insp.HandleInput("\x1b[27u") // Kitty Escape
	if err != nil || !res.Done {
		t.Fatalf("Kitty Escape did not close inspector: %+v %v", res, err)
	}
}

func TestExtensionFactoryRegistersAllCommands(t *testing.T) {
	t.Setenv("PIG_EXT_HOST_INFO", `{"agentDir":"`+filepath.ToSlash(t.TempDir())+`"}`)
	ext := Extension()
	if ext == nil {
		t.Fatal("Extension() returned nil")
	}
}

func TestFreshInstallFirstSavePreservesSidebarAndTranscript(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PIG_CODING_AGENT_DIR", dir)
	cfgPath := filepath.Join(dir, "pi-slate.json")
	ext := sdk.New("pi-slate")
	st := newSlateState(ext)
	next, warning, err := st.savePatch(cfgPath, map[string]any{"density": "compact"})
	if err != nil || warning != "" {
		t.Fatalf("savePatch failed: warning=%q err=%v", warning, err)
	}
	if next.Focused {
		t.Fatalf("expected fresh first save to preserve focused=false (sidebar visible), got focused=true")
	}
	if !HasSurface(next.Surfaces, "transcript") {
		t.Fatalf("expected fresh first save to keep transcript surface, got %v", next.Surfaces)
	}
	if next.Density != "compact" {
		t.Fatalf("expected density=compact, got %q", next.Density)
	}
}

func TestReservedShortcutGuard(t *testing.T) {
	for _, blocked := range []string{"ctrl+p", "CTRL+T", "ctrl+c", "ctrl+d", "escape", "tab", ""} {
		if !isReservedShortcut(blocked) {
			t.Errorf("expected %q to be rejected as reserved shortcut", blocked)
		}
	}
	for _, allowed := range []string{"f8", "ctrl+shift+s", "alt+shift+t"} {
		if isReservedShortcut(allowed) {
			t.Errorf("expected %q to be allowed as user shortcut", allowed)
		}
	}
	// Composer-scoped actions may bind ctrl+a / ctrl+c / alt+c (pi-slate 0.4.3).
	if isReservedShortcutForAction("copy-prompt", "ctrl+c") {
		t.Errorf("copy-prompt should allow ctrl+c")
	}
	if isReservedShortcutForAction("select-all", "ctrl+a") {
		t.Errorf("select-all should allow ctrl+a")
	}
	if isReservedShortcutForAction("clear-prompt", "alt+c") {
		t.Errorf("clear-prompt should allow alt+c")
	}
	if !isReservedShortcutForAction("sidebar", "ctrl+c") {
		t.Errorf("non-composer action sidebar should still reject ctrl+c")
	}
}

func TestEffectiveComposerShortcutKeys(t *testing.T) {
	// Defaults: clear-prompt unbound, copy-prompt & select-all have defaults.
	if got := EffectiveShortcutKeys(nil, "clear-prompt"); len(got) != 0 {
		t.Fatalf("expected clear-prompt unbound by default, got %v", got)
	}
	if got := EffectiveShortcutKeys(nil, "copy-prompt"); len(got) != 3 || got[0] != "ctrl+c" {
		t.Fatalf("unexpected default copy-prompt keys: %v", got)
	}
	if got := EffectiveShortcutKeys(nil, "select-all"); len(got) != 3 || got[0] != "ctrl+a" {
		t.Fatalf("unexpected default select-all keys: %v", got)
	}
	// Explicit false or "none" disables composer defaults.
	if got := EffectiveShortcutKeys(map[string]any{"select-all": false}, "select-all"); len(got) != 0 {
		t.Fatalf("expected select-all=false to disable defaults, got %v", got)
	}
	if got := EffectiveShortcutKeys(map[string]any{"copy-prompt": "none"}, "copy-prompt"); len(got) != 0 {
		t.Fatalf("expected copy-prompt=none to disable defaults, got %v", got)
	}
	// Explicit binding on another action drops that chord from composer defaults.
	got := EffectiveShortcutKeys(map[string]any{"theme": "ctrl+a"}, "select-all")
	if len(got) != 2 || got[0] != "super+a" || got[1] != "ctrl+shift+a" {
		t.Fatalf("expected ctrl+a removed from select-all defaults, got %v", got)
	}
	// Custom clear-prompt chord resolves cleanly.
	if got := EffectiveShortcutKeys(map[string]any{"clear-prompt": "Alt+C"}, "clear-prompt"); len(got) != 1 || got[0] != "alt+c" {
		t.Fatalf("expected clear-prompt=[alt+c], got %v", got)
	}
}

func TestPaintSelectedContentStripsFakeCaretMarkers(t *testing.T) {
	caret := "\x1b_pi:c\x07\x1b_pi:fc\x07T\x1b_pi:/fc\x07"
	got := PaintSelectedContent("hello " + caret + " world")
	if strings.Contains(got, "\x1b_pi:fc\x07") || strings.Contains(got, "\x1b_pi:/fc\x07") {
		t.Fatalf("fake cursor markers must be stripped before reverse-video wrap: %q", got)
	}
	if !strings.HasPrefix(got, "\x1b[7m") || !strings.HasSuffix(got, "\x1b[27m") || !strings.Contains(got, "T world") {
		t.Fatalf("unexpected painted selection: %q", got)
	}
}

func TestPatchRowsPreservesInHunkDashesPlusesAndBlankContextLines(t *testing.T) {
	patch := strings.Join([]string{
		"--- a/doc.md",
		"+++ b/doc.md",
		"@@ -1,5 +1,5 @@",
		" title",
		"--- old hr",
		"+++ new hr",
		"",
		" footer",
		"",
	}, "\n")
	rows := PatchRows(patch)
	var sawRemoveHR, sawAddHR, sawBlankCtx bool
	for _, r := range rows {
		if r.Kind == "remove" && r.Text == "-- old hr" {
			sawRemoveHR = true
		}
		if r.Kind == "add" && r.Text == "++ new hr" {
			sawAddHR = true
		}
		if r.Kind == "context" && r.Text == "" {
			sawBlankCtx = true
		}
	}
	if !sawRemoveHR || !sawAddHR || !sawBlankCtx {
		t.Fatalf("PatchRows dropped in-hunk lines: removeHR=%v addHR=%v blankCtx=%v rows=%+v", sawRemoveHR, sawAddHR, sawBlankCtx, rows)
	}
}
