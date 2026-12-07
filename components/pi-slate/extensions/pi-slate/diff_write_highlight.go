package pislate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
	"github.com/MichaelKinsy/PiG/extensions/sdk/tui"
)

// DiffLanguage resolves a file path to a syntax highlighting language name,
// matching upstream diff-highlight.ts (extensions + special filenames) and sdk.GetLanguageFromPath.
func DiffLanguage(path string) string {
	name := strings.ToLower(filepath.Base(strings.TrimSpace(path)))
	if name == "" || name == "." || name == "/" {
		return "text"
	}
	switch name {
	case "dockerfile", "containerfile":
		return "dockerfile"
	case "makefile", "gnumakefile":
		return "makefile"
	case "gemfile", "rakefile":
		return "ruby"
	case "cmakelists.txt":
		return "cmake"
	case ".bashrc", ".zshrc":
		return "bash"
	case ".gitignore":
		return "gitignore"
	}
	if name == ".env" || strings.HasPrefix(name, ".env.") {
		return "bash"
	}
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(name)), ".")
	switch ext {
	case "h":
		return "c"
	case "hh", "hpp", "cc", "cxx":
		return "cpp"
	case "mjs", "cjs", "js", "jsx":
		return "javascript"
	case "ts", "tsx", "mts", "cts":
		return "typescript"
	case "py", "pyw", "pyi":
		return "python"
	case "rs":
		return "rust"
	case "yml", "yaml":
		return "yaml"
	case "sh", "bash", "zsh":
		return "bash"
	case "mdx", "md", "markdown":
		return "markdown"
	case "env":
		return "bash"
	}
	if lang, ok := sdk.GetLanguageFromPath(name); ok && lang != "" {
		return lang
	}
	return "text"
}

// HighlightFunc highlights source lines for a language into ANSI-styled strings (one per line).
// Defaults to sdk.HighlightCode (which calls the host's highlight.js port).
type HighlightFunc func(code, lang string) []string

// highlightSpan represents one styled run within a highlighted source line.
type highlightSpan struct {
	text string
	sgr  string // foreground / style SGR prefix (no background)
}

// parseHighlightedLine parses an ANSI-styled line from sdk.HighlightCode into
// plain-text spans carrying only foreground/attribute SGR sequences so diff
// backgrounds and word-level emphasis can be layered cleanly underneath.
func parseHighlightedLine(ansiLine string) []highlightSpan {
	if !strings.Contains(ansiLine, "\x1b[") {
		return []highlightSpan{{text: ansiLine}}
	}
	var spans []highlightSpan
	var curSGR strings.Builder
	var curText strings.Builder
	flush := func() {
		if curText.Len() > 0 {
			spans = append(spans, highlightSpan{text: curText.String(), sgr: curSGR.String()})
			curText.Reset()
		}
	}
	i := 0
	for i < len(ansiLine) {
		if ansiLine[i] == '\x1b' && i+1 < len(ansiLine) && ansiLine[i+1] == '[' {
			j := i + 2
			for j < len(ansiLine) && (ansiLine[j] < 0x40 || ansiLine[j] > 0x7e) {
				j++
			}
			if j < len(ansiLine) {
				seq := ansiLine[i : j+1]
				if ansiLine[j] == 'm' {
					flush()
					params := ansiLine[i+2 : j]
					if params == "" || params == "0" || params == "39" {
						curSGR.Reset()
					} else if !strings.HasPrefix(params, "48;") && !strings.HasPrefix(params, "49") {
						curSGR.WriteString(seq)
					}
				}
				i = j + 1
				continue
			}
		}
		curText.WriteByte(ansiLine[i])
		i++
	}
	flush()
	return spans
}

// highlightDiffRows highlights each hunk's old side (context+remove) and new side
// (context+add) independently via hl, matching upstream diff-renderer.ts:122-138.
func highlightDiffRows(rows []DiffRow, path string, hl HighlightFunc) {
	if hl == nil || path == "" {
		return
	}
	lang := DiffLanguage(path)
	if lang == "text" {
		return
	}
	start := 0
	for start < len(rows) {
		end := start + 1
		for end < len(rows) && rows[end].Kind != "meta" {
			end++
		}
		for _, excluded := range []string{"add", "remove"} {
			var side []*DiffRow
			var lines []string
			for i := start; i < end; i++ {
				if rows[i].Kind == "meta" || rows[i].Kind == excluded {
					continue
				}
				side = append(side, &rows[i])
				lines = append(lines, rows[i].Text)
			}
			if len(side) == 0 {
				continue
			}
			highlighted := hl(strings.Join(lines, "\n"), lang)
			if len(highlighted) == len(side) {
				for i, row := range side {
					if highlighted[i] != "" {
						row.Highlighted = highlighted[i]
					}
				}
			}
		}
		start = end
	}
}

// BeforeWrite reads a bounded (<= 256 KiB) UTF-8 regular-file snapshot before a write.
// ENOENT returns ("", true); non-regular, binary, invalid UTF-8, unreadable, or >256 KiB
// returns ("", false). Matches upstream diff.ts beforeWrite.
func BeforeWrite(path string) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", true
		}
		return "", false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > DiffMaxBytes {
		return "", false
	}
	data, err := io.ReadAll(io.LimitReader(f, DiffMaxBytes+1))
	if err != nil || len(data) > DiffMaxBytes {
		return "", false
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return "", false
	}
	return string(data), true
}

// WriteDiffResult mirrors upstream WriteDiffDetails ({ slateDiff: { patch?, note? } }).
type WriteDiffResult struct {
	Patch string
	Note  string
}

func (r WriteDiffResult) Details() map[string]any {
	inner := map[string]any{}
	if r.Patch != "" {
		inner["patch"] = r.Patch
	}
	if r.Note != "" {
		inner["note"] = r.Note
	}
	return map[string]any{"slateDiff": inner}
}

// WriteDiff produces a unified patch or omission note matching upstream diff.ts writeDiff.
// patchFn defaults to sdk.GenerateUnifiedPatch when nil (or a pure-Go unified diff fallback
// if no host helper is connected).
func WriteDiff(before string, hasBefore bool, after string, patchFn func(oldText, newText string) (string, error)) WriteDiffResult {
	if !hasBefore {
		return WriteDiffResult{Note: "Diff preview unavailable: previous content was unreadable, binary, or larger than 256 KiB."}
	}
	if len(after) > DiffMaxBytes || len(before) > DiffMaxBytes || strings.IndexByte(after, 0) >= 0 {
		return WriteDiffResult{Note: "Diff preview omitted: binary content or file exceeds 256 KiB."}
	}
	if patchFn == nil {
		patchFn = func(oldText, newText string) (string, error) {
			p, err := sdk.GenerateUnifiedPatch("after", oldText, newText, 3)
			if err == nil && p != "" {
				return p, nil
			}
			return buildSimpleUnifiedPatch(oldText, newText), nil
		}
	}
	patch, err := patchFn(before, after)
	if err == nil && len(patch) <= DiffMaxBytes {
		return WriteDiffResult{Patch: patch}
	}
	return WriteDiffResult{Note: "Diff preview omitted: comparison exceeded its size or time limit."}
}

// buildSimpleUnifiedPatch produces a valid unified patch with 3 lines of context
// when sdk.GenerateUnifiedPatch is unavailable (e.g. unit tests without a host).
func buildSimpleUnifiedPatch(before, after string) string {
	if before == after {
		return "--- before\n+++ after\n"
	}
	oldLines := splitLinesForDiff(before)
	newLines := splitLinesForDiff(after)
	// Trim common prefix and suffix.
	pref := 0
	for pref < len(oldLines) && pref < len(newLines) && oldLines[pref] == newLines[pref] {
		pref++
	}
	oldEnd := len(oldLines)
	newEnd := len(newLines)
	for oldEnd > pref && newEnd > pref && oldLines[oldEnd-1] == newLines[newEnd-1] {
		oldEnd--
		newEnd--
	}
	const ctx = 3
	hunkOldStart := max(0, pref-ctx)
	hunkNewStart := max(0, pref-ctx)
	hunkOldEnd := min(len(oldLines), oldEnd+ctx)
	hunkNewEnd := min(len(newLines), newEnd+ctx)

	oldCount := hunkOldEnd - hunkOldStart
	newCount := hunkNewEnd - hunkNewStart
	oldHeaderStart := hunkOldStart + 1
	if oldCount == 0 {
		oldHeaderStart = hunkOldStart
	}
	newHeaderStart := hunkNewStart + 1
	if newCount == 0 {
		newHeaderStart = hunkNewStart
	}
	var b strings.Builder
	fmt.Fprintf(&b, "--- before\n+++ after\n@@ -%d,%d +%d,%d @@\n", oldHeaderStart, oldCount, newHeaderStart, newCount)
	for i := hunkOldStart; i < pref; i++ {
		b.WriteByte(' ')
		b.WriteString(oldLines[i])
		b.WriteByte('\n')
	}
	for i := pref; i < oldEnd; i++ {
		b.WriteByte('-')
		b.WriteString(oldLines[i])
		b.WriteByte('\n')
	}
	for i := pref; i < newEnd; i++ {
		b.WriteByte('+')
		b.WriteString(newLines[i])
		b.WriteByte('\n')
	}
	for i := oldEnd; i < hunkOldEnd; i++ {
		b.WriteByte(' ')
		b.WriteString(oldLines[i])
		b.WriteByte('\n')
	}
	return b.String()
}

func splitLinesForDiff(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// InstallDiffTools registers Slate's edit and write tools (matching upstream diff.ts),
// wrapping write execution with BeforeWrite + WriteDiff (256 KiB snapshot/omission note)
// and rendering edit/write diffs with syntax highlighting.
func InstallDiffTools(ext *sdk.Extension, hl HighlightFunc) {
	if hl == nil {
		hl = sdk.HighlightCode
	}
	ext.RegisterTool(sdk.ToolDefinition{
		Name:        "write",
		Label:       "write",
		Description: "Write content to a file. Creates the file if it doesn't exist, overwrites if it does. Automatically creates parent directories.",
		Parameters: sdk.Schema{
			"type": "object",
			"properties": map[string]any{
				"path":    map[string]any{"type": "string", "description": "Path to the file to write (relative or absolute)"},
				"content": map[string]any{"type": "string", "description": "Content to write to the file"},
			},
			"required": []string{"path", "content"},
		},
		RenderShell: sdk.ToolRenderShellDefault,
		Execute: func(ctx sdk.Context, params map[string]any) (any, error) {
			rawPath := sdk.Param[string](params, "path")
			content := sdk.Param[string](params, "content")
			if ctx.Mode() != "tui" {
				tool, err := sdk.CreateWriteToolDefinition(ctx.Cwd(), nil)
				if err != nil {
					return executeWriteLocal(ctx.Cwd(), rawPath, content, false, nil)
				}
				return tool.ExecuteWith(ctx, ctx.ToolCallID(), params, context.Background(), nil)
			}
			var before string
			var hasBefore bool
			tool, err := sdk.CreateWriteToolDefinition(ctx.Cwd(), &sdk.WriteToolOptions{
				Operations: &sdk.WriteOperations{
					Mkdir: func(dir string) error {
						return os.MkdirAll(dir, 0o755)
					},
					WriteFile: func(absPath, body string) error {
						before, hasBefore = BeforeWrite(absPath)
						if err := ctx.Err(); err != nil {
							return errors.New("Operation aborted")
						}
						return os.WriteFile(absPath, []byte(body), 0o644)
					},
				},
			})
			if err != nil {
				return executeWriteLocal(ctx.Cwd(), rawPath, content, true, func(oldText, newText string) (string, error) {
					return ctx.GenerateUnifiedPatch("after", oldText, newText, 3)
				})
			}
			res, err := tool.ExecuteWith(ctx, ctx.ToolCallID(), params, context.Background(), nil)
			if err != nil {
				return nil, err
			}
			wd := WriteDiff(before, hasBefore, content, func(oldText, newText string) (string, error) {
				p, perr := ctx.GenerateUnifiedPatch("after", oldText, newText, 3)
				if perr == nil && p != "" {
					return p, nil
				}
				return buildSimpleUnifiedPatch(oldText, newText), nil
			})
			textOut := extractAgentToolText(res)
			return sdk.ToolResult{
				Content: textOut,
				Details: wd.Details(),
			}, nil
		},
		RenderCall: func(ctx sdk.Context, args map[string]any, _ sdk.ToolRenderContext, width int) ([]string, error) {
			if width <= 0 {
				return nil, nil
			}
			th := ctx.UITheme()
			path := ""
			if p, ok := args["path"].(string); ok {
				path = p
			}
			line := th.Fg("toolTitle", th.Bold("write ")) + th.Fg("accent", DiffText(path))
			return []string{tui.TruncateToWidth(line, width, "…", false)}, nil
		},
		RenderResult: func(ctx sdk.Context, res sdk.ToolRenderResult, opts sdk.ToolRenderResultOptions, rc sdk.ToolRenderContext, width int) ([]string, error) {
			if width <= 0 {
				return nil, nil
			}
			th := ctx.UITheme()
			if opts.IsPartial {
				return []string{th.Fg("muted", "Writing…")}, nil
			}
			patch, note := extractSlateDiff(res.Details)
			if !rc.IsError && patch != "" {
				themeName := th.Name
				if themeName == "" {
					themeName = SlateDefaultTheme
				}
				path := ""
				if rc.Args != nil {
					if p, ok := rc.Args["path"].(string); ok {
						path = p
					}
				}
				return RenderDiffCardWithHighlight(patch, path, "write", opts.Expanded, width, themeName, hl), nil
			}
			text := extractToolRenderText(res)
			if !rc.IsError && note != "" {
				if text != "" {
					text += "\n"
				}
				text += note
			}
			tone := "toolOutput"
			if rc.IsError {
				tone = "error"
			}
			lines := strings.Split(text, "\n")
			out := make([]string, len(lines))
			for i, l := range lines {
				out[i] = th.Fg(tone, DiffText(l))
			}
			return out, nil
		},
	})
}

func executeWriteLocal(cwd, rawPath, content string, withDiff bool, patchFn func(oldText, newText string) (string, error)) (sdk.ToolResult, error) {
	absPath := rawPath
	if !filepath.IsAbs(absPath) {
		absPath = filepath.Join(cwd, absPath)
	}
	var before string
	var hasBefore bool
	if withDiff {
		before, hasBefore = BeforeWrite(absPath)
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		return sdk.ToolResult{}, err
	}
	if err := os.WriteFile(absPath, []byte(content), 0o644); err != nil {
		return sdk.ToolResult{}, err
	}
	res := sdk.ToolResult{
		Content: fmt.Sprintf("Successfully wrote %d bytes to %s", len(content), rawPath),
	}
	if withDiff {
		wd := WriteDiff(before, hasBefore, content, patchFn)
		res.Details = wd.Details()
	}
	return res, nil
}

func extractAgentToolText(res sdk.AgentToolResult) string {
	var parts []string
	for _, block := range res.Content {
		if block.Type == "text" && block.Text != "" {
			parts = append(parts, block.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func extractToolRenderText(res sdk.ToolRenderResult) string {
	var parts []string
	for _, block := range res.Content {
		if t, _ := block["type"].(string); t == "text" {
			if txt, _ := block["text"].(string); txt != "" {
				parts = append(parts, txt)
			}
		}
	}
	return strings.Join(parts, "\n")
}

func extractSlateDiff(details any) (patch, note string) {
	m, ok := details.(map[string]any)
	if !ok || m == nil {
		return "", ""
	}
	if sd, ok := m["slateDiff"].(map[string]any); ok {
		patch, _ = sd["patch"].(string)
		note, _ = sd["note"].(string)
	}
	return patch, note
}
