package frontend

import (
	"fmt"
	"math"
	"strings"

	"github.com/MichaelKinsy/PiG/extensions/sdk/tui"
)

// paletteTone maps upstream perf-graphics Tone names to palette hex colors.
func (p palette) tone(name string) string {
	switch name {
	case "text":
		return p.text
	case "muted":
		return p.muted
	case "dim":
		return p.dim
	case "accent":
		return p.accent
	case "success":
		return p.success
	case "warning":
		return p.warning
	case "error":
		return p.errorCol
	case "mdHeading":
		if p.mdHeading != "" {
			return p.mdHeading
		}
		return p.text
	default:
		return p.text
	}
}

func (p palette) paintTone(tone, text string) string {
	if text == "" {
		return ""
	}
	return fgHex(p.tone(tone)) + text + ansiReset
}

func (p palette) headingText(text string, tone string) string {
	if tone == "" {
		tone = "mdHeading"
	}
	return ansiBold + fgHex(p.tone(tone)) + text + ansiReset
}

// perfStats tracks per-reply output speed (tok/s) and cache hit stats matching upstream perf-stats.ts.
type perfStats struct {
	TimedReplies int
	Rates        []float64 // eligible output tok/s, oldest first (max 256)
	Peak         *float64
	TurnOutput   int
	TurnRate     *float64
	LastCacheHit *float64
}

const perfMaxRates = 256

func (ps *perfStats) recordRate(rate float64) {
	if math.IsNaN(rate) || math.IsInf(rate, 0) || rate <= 0 {
		return
	}
	ps.TimedReplies++
	ps.Rates = append(ps.Rates, rate)
	if len(ps.Rates) >= perfMaxRates*2 {
		ps.Rates = append([]float64(nil), ps.Rates[len(ps.Rates)-perfMaxRates:]...)
	}
	if ps.Peak == nil || rate > *ps.Peak {
		v := rate
		ps.Peak = &v
	}
	v := rate
	ps.TurnRate = &v
}

// formatRate formats tok/s: one decimal below 100, otherwise compact count (upstream perf-graphics.ts).
func formatRate(n *float64) string {
	if n == nil || math.IsNaN(*n) || math.IsInf(*n, 0) || *n < 0 {
		return "—"
	}
	tenth := math.Round(*n*10) / 10
	if tenth < 100 {
		return fmt.Sprintf("%.1f", tenth)
	}
	return formatCompactTokens(int(math.Round(*n)))
}

// formatCountdown formats m:ss, or h:mm:ss from one hour (upstream perf-graphics.ts).
func formatCountdown(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	total := ms / 1000
	s := total % 60
	if total < 3600 {
		return fmt.Sprintf("%d:%02d", total/60, s)
	}
	return fmt.Sprintf("%d:%02d:%02d", total/3600, (total%3600)/60, s)
}

// sidebarDuration formats elapsed ms: "Ns", "Nm Ns", "Nh Nm" (upstream sidebar-layout.ts).
func sidebarDuration(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	secs := ms / 1000
	if secs < 60 {
		return fmt.Sprintf("%ds", secs)
	}
	if secs < 3600 {
		return fmt.Sprintf("%dm %ds", secs/60, secs%60)
	}
	return fmt.Sprintf("%dh %dm", secs/3600, (secs%3600)/60)
}

// sidebarCost bounds money labels (upstream sidebar-layout.ts).
func sidebarCost(cost float64, known bool) string {
	if !known || math.IsNaN(cost) || math.IsInf(cost, 0) || cost < 0 {
		return "—"
	}
	if cost < 1_000_000 {
		return fmt.Sprintf("$%.2f", cost)
	}
	if cost >= 1e15 {
		return fmt.Sprintf("$%.1e", cost)
	}
	var unit float64
	var suffix string
	switch {
	case cost >= 1e12:
		unit, suffix = 1e12, "T"
	case cost >= 1e9:
		unit, suffix = 1e9, "B"
	default:
		unit, suffix = 1e6, "M"
	}
	return fmt.Sprintf("$%.1f%s", cost/unit, suffix)
}

// formatCompactTokens matches upstream layout.ts formatCompactTokenCount.
func formatCompactTokens(n int) string {
	if n < 0 {
		n = 0
	}
	if n < 1000 {
		return fmt.Sprintf("%d", n)
	}
	if int(math.Round(float64(n)/1000.0)) < 1000 {
		k := float64(n) / 1000.0
		if k >= 100 {
			return fmt.Sprintf("%dk", int(math.Round(k)))
		}
		v := math.Round(k*10) / 10
		if v == math.Trunc(v) {
			return fmt.Sprintf("%dk", int(v))
		}
		return fmt.Sprintf("%.1fk", v)
	}
	var unit float64
	var suffix string
	switch {
	case float64(n) >= 1e12:
		unit, suffix = 1e12, "T"
	case float64(n) >= 1e9:
		unit, suffix = 1e9, "B"
	default:
		unit, suffix = 1e6, "M"
	}
	v := float64(n) / unit
	if v >= 100 {
		return fmt.Sprintf("%d%s", int(math.Round(v)), suffix)
	}
	r := math.Round(v*10) / 10
	if r == math.Trunc(r) {
		return fmt.Sprintf("%d%s", int(r), suffix)
	}
	return fmt.Sprintf("%.1f%s", r, suffix)
}

// formatCacheHitPct formats a 0..1 cache hit rate matching upstream perf-graphics.ts.
func formatCacheHitPct(rate *float64) string {
	if rate == nil || math.IsNaN(*rate) || math.IsInf(*rate, 0) {
		return "—"
	}
	if *rate >= 1.0 {
		return "all cached"
	}
	v := math.Min(99.99, math.Round(*rate*10000)/100)
	if v == math.Trunc(v) {
		return fmt.Sprintf("%d%%", int(v))
	}
	return fmt.Sprintf("%g%%", v)
}

// stackedBar computes proportional integer cell widths summing to width (upstream perf-graphics.ts).
func stackedBar(parts []float64, width int) []int {
	out := make([]int, len(parts))
	if width <= 0 {
		return out
	}
	maxV := 0.0
	remaining := 0
	for _, v := range parts {
		if v > maxV {
			maxV = v
		}
		if v > 0 {
			remaining++
		}
	}
	if maxV <= 0 {
		return out
	}
	total := 0.0
	for _, v := range parts {
		if v > 0 {
			total += v / maxV
		}
	}
	minCell := 0
	if width >= remaining {
		minCell = 1
	}
	cumulative := 0.0
	boundary := 0
	for i, v := range parts {
		if v <= 0 {
			continue
		}
		remaining--
		cumulative += v / maxV
		rounded := int(math.Round(cumulative / total * float64(width)))
		next := max(boundary+minCell, min(width-remaining*minCell, rounded))
		out[i] = next - boundary
		boundary = next
	}
	return out
}

// speedSparkline renders zero-based ▁▂▃▄▅▆▇█ block bars (upstream perf-graphics.ts).
func speedSparkline(rates []float64, width, rows int) []string {
	if rows < 1 {
		rows = 1
	}
	out := make([]string, rows)
	if width <= 0 {
		return out
	}
	shown := rates
	if len(shown) > width {
		shown = shown[len(shown)-width:]
	}
	peak := 0.0
	for _, r := range shown {
		if r > peak {
			peak = r
		}
	}
	levels := make([]int, len(shown))
	for i, r := range shown {
		if peak > 0 {
			levels[i] = int(math.Round(r/peak*float64(rows*8-1))) + 1
		} else {
			levels[i] = 1
		}
	}
	blocks := []rune("▁▂▃▄▅▆▇█")
	pad := strings.Repeat(" ", max(0, width-len(levels)))
	for r := range rows {
		base := (rows - 1 - r) * 8
		var b strings.Builder
		b.WriteString(pad)
		for _, n := range levels {
			if n > base {
				idx := min(8, n-base) - 1
				b.WriteRune(blocks[idx])
			} else {
				b.WriteByte(' ')
			}
		}
		out[r] = b.String()
	}
	return out
}

var bigDigitFont = map[rune][3]string{
	'0': {"█▀█", "█ █", "▀▀▀"},
	'1': {"▀█ ", " █ ", "▀▀▀"},
	'2': {"▀▀█", "█▀▀", "▀▀▀"},
	'3': {"▀▀█", " ▀█", "▀▀▀"},
	'4': {"█ █", "▀▀█", "  ▀"},
	'5': {"█▀▀", "▀▀█", "▀▀▀"},
	'6': {"█▀▀", "█▀█", "▀▀▀"},
	'7': {"▀▀█", "  █", "  ▀"},
	'8': {"█▀█", "█▀█", "▀▀▀"},
	'9': {"█▀█", "▀▀█", "▀▀▀"},
	'.': {" ", " ", "▀"},
	'k': {"█ ▄", "██ ", "█ ▀"},
	' ': {"  ", "  ", "  "},
}

func bigDigits(text string) ([3]string, bool) {
	var rows [3][]string
	for _, r := range text {
		g, ok := bigDigitFont[r]
		if !ok {
			return [3]string{}, false
		}
		for i := range 3 {
			rows[i] = append(rows[i], g[i])
		}
	}
	return [3]string{
		strings.Join(rows[0], " "),
		strings.Join(rows[1], " "),
		strings.Join(rows[2], " "),
	}, true
}

func perfBaseline(inner int, p palette) string {
	return p.paintTone("dim", strings.Repeat("─", max(0, inner)))
}

func cacheBarRow(inner int, cacheRead, cacheWrite, uncached int, hasInput bool, p palette) string {
	if !hasInput {
		return perfBaseline(inner, p)
	}
	segs := stackedBar([]float64{float64(cacheRead), float64(cacheWrite + uncached)}, inner)
	r, other := segs[0], segs[1]
	if r == 0 && other == 0 {
		return perfBaseline(inner, p)
	}
	return p.paintTone("accent", strings.Repeat("━", r)) + p.paintTone("muted", strings.Repeat("━", other))
}

func sidebarPerfColumns(inner int) (speedW, cacheW int, ok bool) {
	const perfMinCol = 11
	w := (inner - 1) / 2
	if w < perfMinCol {
		return 0, 0, false
	}
	return w, w, true
}

func cardStatRow(p palette, label string, pad int, value string, muted bool) string {
	padded := label
	for len(padded) < pad {
		padded += " "
	}
	tone := "text"
	if muted || value == "—" {
		tone = "muted"
	}
	return p.paintTone("dim", padded) + p.paintTone(tone, value)
}

// renderPerfRows renders side-by-side SPEED and CACHE cards (or stacked when narrow),
// matching upstream perf-graphics.ts perfRows().
func renderPerfRows(inner int, tier string, ps perfStats, cacheRead, cacheWrite, uncached, total int, cacheHit *float64, p palette) []string {
	hasInput := total > 0 || cacheRead > 0 || cacheWrite > 0 || uncached > 0
	var lastRate *float64
	if len(ps.Rates) > 0 {
		v := ps.Rates[len(ps.Rates)-1]
		lastRate = &v
	}
	digits := formatRate(lastRate)
	rateEmpty := digits == "—"

	hitText := formatCacheHitPct(cacheHit)
	var hitStyled string
	if cacheHit == nil {
		hitStyled = p.paintTone("muted", "—% hit")
	} else if *cacheHit >= 1.0 {
		hitStyled = p.paintTone("text", hitText)
	} else {
		hitStyled = p.paintTone("text", hitText) + p.paintTone("dim", " hit")
	}

	readStr := "—"
	newStr := "—"
	if hasInput {
		readStr = formatCompactTokens(cacheRead)
		newStr = formatCompactTokens(uncached)
	}

	if sw, cw, ok := sidebarPerfColumns(inner); ok {
		// Side-by-side SPEED and CACHE cards (5 rows).
		rateTone := "text"
		unitTone := "dim"
		if rateEmpty {
			rateTone, unitTone = "muted", "muted"
		}
		var spark string
		if rateEmpty {
			spark = perfBaseline(sw, p)
		} else {
			spark = p.paintTone("accent", speedSparkline(ps.Rates, sw, 1)[0])
		}
		speedCard := []string{
			p.headingText("SPEED", "mdHeading"),
			p.paintTone(rateTone, digits) + p.paintTone(unitTone, " tok/s"),
			spark,
			cardStatRow(p, "avg", 5, formatRate(ps.TurnRate), false),
			cardStatRow(p, "peak", 5, formatRate(ps.Peak), false),
		}
		cacheCard := []string{
			p.headingText("CACHE", "mdHeading"),
			hitStyled,
			cacheBarRow(cw, cacheRead, cacheWrite, uncached, hasInput, p),
			cardStatRow(p, "read", 6, readStr, !hasInput),
			cardStatRow(p, "new", 6, newStr, !hasInput),
		}
		out := make([]string, len(speedCard))
		for i := range speedCard {
			l := tui.TruncateToWidth(speedCard[i], sw, "…", false)
			r := tui.TruncateToWidth(cacheCard[i], cw, "…", false)
			lw := tui.VisibleWidth(l)
			out[i] = l + strings.Repeat(" ", max(0, sw-lw)) + " " + r
		}
		return out
	}

	// Narrow stacked layout: SPEED then blank then CACHE.
	rateTone := "text"
	unitTone := "dim"
	if rateEmpty {
		rateTone, unitTone = "muted", "muted"
	}
	rateLabel := p.paintTone(rateTone, digits) + p.paintTone(unitTone, " tok/s")
	var out []string
	if tier == "full" && inner >= 19 {
		if bd, ok := bigDigits(digits); ok && tui.VisibleWidth(bd[0])+len(" tok/s") <= inner {
			out = append(out,
				pairCols(p.headingText("SPEED", "mdHeading"), p.paintTone("dim", "last timed reply"), inner),
				p.paintTone("text", bd[0]),
				p.paintTone("text", bd[1])+" "+p.paintTone("dim", "tok/s"),
				p.paintTone("text", bd[2]),
			)
			if inner >= 22 {
				if rateEmpty {
					out = append(out, "", perfBaseline(inner, p))
				} else {
					for _, g := range speedSparkline(ps.Rates, inner, 2) {
						out = append(out, p.paintTone("accent", g))
					}
				}
			}
		} else {
			out = append(out, pairCols(p.headingText("SPEED", "mdHeading"), rateLabel, inner))
			if rateEmpty {
				out = append(out, perfBaseline(inner, p))
			} else {
				out = append(out, p.paintTone("accent", speedSparkline(ps.Rates, inner, 1)[0]))
			}
		}
	} else {
		out = append(out, pairCols(p.headingText("SPEED", "mdHeading"), rateLabel, inner))
		if rateEmpty {
			out = append(out, perfBaseline(inner, p))
		} else {
			out = append(out, p.paintTone("accent", speedSparkline(ps.Rates, inner, 1)[0]))
		}
	}
	avgVal := formatRate(ps.TurnRate)
	peakVal := formatRate(ps.Peak)
	out = append(out,
		p.paintTone("dim", "avg ")+p.paintTone(valueTone(avgVal), avgVal)+p.paintTone("dim", " · peak ")+p.paintTone(valueTone(peakVal), peakVal),
		"",
		pairCols(p.headingText("CACHE", "mdHeading"), hitStyled, inner),
		cacheBarRow(inner, cacheRead, cacheWrite, uncached, hasInput, p),
		p.paintTone("dim", "read ")+p.paintTone(valueTone(readStr), readStr)+p.paintTone("dim", " · new ")+p.paintTone(valueTone(newStr), newStr),
	)
	return out
}

func valueTone(v string) string {
	if v == "—" {
		return "muted"
	}
	return "text"
}

// trioCols lays out left, centered middle, and right columns with 1-cell breathing room (upstream sidebar.ts trio).
func trioCols(left, middle, right string, width int) string {
	if middle == "" {
		return pairCols(left, right, width)
	}
	lw := tui.VisibleWidth(left)
	mw := tui.VisibleWidth(middle)
	rw := tui.VisibleWidth(right)
	minStart := lw
	if lw > 0 {
		minStart++
	}
	maxStart := width - rw - mw
	if rw > 0 {
		maxStart--
	}
	if maxStart < minStart {
		comb := middle
		if right != "" {
			comb += " " + right
		}
		return pairCols(left, comb, width)
	}
	start := max(minStart, min((width-mw)/2, maxStart))
	end := start + mw
	return left + strings.Repeat(" ", start-lw) + middle + strings.Repeat(" ", max(0, width-rw-end)) + right
}
