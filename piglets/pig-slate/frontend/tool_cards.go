package frontend

import (
	"fmt"
	"strings"

	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
	"github.com/MichaelKinsy/PiG/extensions/sdk/tui"
)

var claudeToolNames = map[string]string{
	"read":     "Read",
	"bash":     "Bash",
	"grep":     "Grep",
	"find":     "Find",
	"ls":       "Ls",
	"write":    "Write",
	"edit":     "Edit",
	"codemode": "Codemode",
	"recall":   "Recall",
}

func isClaudeStyledTool(name string) bool {
	_, ok := claudeToolNames[name]
	return ok
}

func claudeToolArgsSummary(name string, args map[string]any, header string) string {
	compact := func(v any) string {
		if v == nil {
			return ""
		}
		s := sanitizeTerminalLine(fmt.Sprint(v))
		if len(s) > 2048 {
			return s[:2048] + "…"
		}
		return s
	}
	getPath := func() string {
		if args != nil {
			if p, ok := args["file_path"].(string); ok && p != "" {
				return compact(p)
			}
			if p, ok := args["path"].(string); ok && p != "" {
				return compact(p)
			}
		}
		return sanitizeTerminalLine(strings.TrimSpace(strings.TrimPrefix(header, name+" ")))
	}
	switch name {
	case "read":
		base := getPath()
		if args != nil && (args["offset"] != nil || args["limit"] != nil) {
			off := any(1)
			if args["offset"] != nil {
				off = args["offset"]
			}
			base += ", offset=" + compact(off)
			if args["limit"] != nil {
				base += ", limit=" + compact(args["limit"])
			}
		}
		return base
	case "bash":
		if args != nil && args["command"] != nil {
			return compact(args["command"])
		}
		return sanitizeTerminalLine(strings.TrimSpace(strings.TrimPrefix(header, "$ ")))
	case "grep", "find":
		var parts []string
		if args != nil && args["pattern"] != nil {
			parts = append(parts, compact(args["pattern"]))
		}
		if p := getPath(); p != "" {
			parts = append(parts, p)
		}
		return strings.Join(parts, ", ")
	case "ls", "write", "edit":
		return getPath()
	case "codemode":
		if args != nil {
			if args["title"] != nil {
				return compact(args["title"])
			}
			if args["description"] != nil {
				return compact(args["description"])
			}
		}
		return "script"
	case "recall":
		if args != nil {
			for _, k := range []string{"query", "topic", "input"} {
				if args[k] != nil {
					return compact(args[k])
				}
			}
		}
		return ""
	default:
		return sanitizeTerminalLine(header)
	}
}

func countOutputLines(output string) (lines int, first string) {
	if output == "" {
		return 0, ""
	}
	norm := strings.ReplaceAll(output, "\r\n", "\n")
	if nl := strings.IndexByte(norm, '\n'); nl >= 0 {
		first = sanitizeTerminalLine(norm[:min(nl, 240)])
	} else {
		first = sanitizeTerminalLine(norm[:min(len(norm), 240)])
	}
	lines = strings.Count(norm, "\n")
	if !strings.HasSuffix(norm, "\n") {
		lines++
	}
	return lines, first
}

func countDiffStats(diffText string) (added, removed int) {
	for _, row := range strings.Split(strings.ReplaceAll(diffText, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(row, "+++") || strings.HasPrefix(row, "---") || strings.HasPrefix(row, "@@") {
			continue
		}
		if strings.HasPrefix(row, "+") {
			added++
		} else if strings.HasPrefix(row, "-") {
			removed++
		}
	}
	return added, removed
}

// renderClaudeToolCardLocked renders a tool card in upstream tool-style.ts Claude Code style:
// `✓ Read (notes.txt)` + `└ 3 lines` (or DiffView preview for edit/write).
func (s *session) renderClaudeToolCardLocked(v fe.ToolCard, width int, forceOutput bool) []string {
	title, ok := claudeToolNames[v.Name]
	if !ok {
		return s.renderDefaultToolCardLocked(v, width, forceOutput)
	}
	argsText := claudeToolArgsSummary(v.Name, v.Arguments, v.Header)

	var glyph, color string
	switch v.Status {
	case fe.ToolError:
		glyph, color = "✗", s.pal.errorCol
	case fe.ToolRunning:
		frames := []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
		glyph = string(frames[s.spinFrame%len(frames)])
		color = s.pal.muted
	case fe.ToolPending:
		glyph, color = "·", s.pal.muted
	default:
		glyph, color = "✓", s.pal.success
	}
	titleCol := s.pal.toolTitle
	if titleCol == "" {
		titleCol = s.pal.text
	}
	head := fgHex(color) + glyph + ansiReset + " " +
		fgHex(titleCol) + ansiBold + title + ansiReset +
		fgHex(s.pal.muted) + " (" + argsText + ")" + ansiReset
	out := []string{tui.TruncateToWidth(head, width, "…", false)}

	// For edit/write with diff preview, preserve diff card even when collapsed (upstream tool-style.ts:176).
	if (v.Name == "edit" || v.Name == "write") && v.Status == fe.ToolDone {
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
	}

	if v.Expanded || forceOutput {
		if len(v.Result) > 0 {
			out = append(out, v.Result...)
			return out
		}
		if strings.TrimSpace(v.Output) != "" {
			lines := strings.Split(strings.TrimRight(strings.ReplaceAll(v.Output, "\r\n", "\n"), "\n"), "\n")
			limit := min(len(lines), 12)
			for _, ln := range lines[:limit] {
				out = append(out, fgHex(s.pal.dim)+"  │ "+fgHex(s.pal.muted)+tui.TruncateToWidth(sanitizeTerminalLine(ln), max(8, width-4), "…", false)+ansiReset)
			}
			if len(lines) > limit {
				out = append(out, fgHex(s.pal.dim)+fmt.Sprintf("  … (%d more lines)", len(lines)-limit)+ansiReset)
			}
			return out
		}
	}

	// Collapsed summary row: `└ <summary> [· timeout=Ns] [· Nms]`
	lineCount, first := countOutputLines(v.Output)
	var summary string
	switch {
	case v.Status == fe.ToolError:
		if first != "" {
			summary = first
		} else {
			summary = "Failed"
		}
	case v.Status == fe.ToolRunning:
		summary = "Running…"
	case v.Status == fe.ToolPending:
		summary = "Pending…"
	case v.Diff != nil && strings.TrimSpace(v.Diff.Text) != "":
		add, rem := countDiffStats(v.Diff.Text)
		suffix := claudeToolSuffix(v)
		line := fgHex(s.pal.muted) + "└ " + fgHex(s.pal.success) + fmt.Sprintf("+%d", add) + " " + fgHex(s.pal.errorCol) + fmt.Sprintf("-%d", rem) + fgHex(s.pal.muted) + suffix + ansiReset
		out = append(out, tui.TruncateToWidth(line, width, "…", false))
		return out
	case v.Name == "grep":
		if strings.HasPrefix(strings.ToLower(first), "no matches") || strings.HasPrefix(strings.ToLower(first), "no results") {
			summary = "No matches"
		} else {
			summary = pluralLines(lineCount)
		}
	case v.Name == "find":
		if strings.HasPrefix(strings.ToLower(first), "no files") {
			summary = first
		} else if lineCount == 1 {
			summary = "1 file"
		} else {
			summary = fmt.Sprintf("%d files", lineCount)
		}
	case v.Name == "ls":
		if strings.HasPrefix(strings.ToLower(first), "no entries") {
			summary = first
		} else if first == "(empty directory)" {
			summary = "0 entries"
		} else if lineCount == 1 {
			summary = "1 entry"
		} else {
			summary = fmt.Sprintf("%d entries", lineCount)
		}
	case v.Name == "edit" || v.Name == "write":
		if first != "" {
			summary = first
		} else {
			summary = "Done"
		}
	default:
		if len(v.Images) > 0 && lineCount == 0 {
			if len(v.Images) == 1 {
				summary = "image"
			} else {
				summary = fmt.Sprintf("%d images", len(v.Images))
			}
		} else {
			summary = pluralLines(lineCount)
		}
	}
	suffix := claudeToolSuffix(v)
	col := s.pal.muted
	if v.Status == fe.ToolError {
		col = s.pal.errorCol
	}
	out = append(out, tui.TruncateToWidth(fgHex(col)+"└ "+summary+suffix+ansiReset, width, "…", false))
	return out
}

func pluralLines(n int) string {
	if n == 1 {
		return "1 line"
	}
	return fmt.Sprintf("%d lines", n)
}

func claudeToolSuffix(v fe.ToolCard) string {
	var b strings.Builder
	if v.Name == "bash" && v.Arguments != nil && v.Arguments["timeout"] != nil {
		fmt.Fprintf(&b, " · timeout=%ss", sanitizeTerminalLine(fmt.Sprint(v.Arguments["timeout"])))
	}
	if v.Elapsed > 0 {
		fmt.Fprintf(&b, " · %dms", v.Elapsed.Milliseconds())
	}
	return b.String()
}

func formatReadItemArg(v fe.ToolCard) string {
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
	rng := ""
	if v.Arguments != nil && (v.Arguments["offset"] != nil || v.Arguments["limit"] != nil) {
		start := 1
		if o, ok := v.Arguments["offset"].(float64); ok {
			start = int(o)
		} else if o, ok := v.Arguments["offset"].(int); ok {
			start = o
		}
		if l, ok := v.Arguments["limit"].(float64); ok {
			rng = fmt.Sprintf(":%d-%d", start, start+int(l)-1)
		} else if l, ok := v.Arguments["limit"].(int); ok {
			rng = fmt.Sprintf(":%d-%d", start, start+l-1)
		} else {
			rng = fmt.Sprintf(":%d", start)
		}
	}
	return sanitizeTerminalLine(path) + rng
}
