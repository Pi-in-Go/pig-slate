package frontend

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
	"github.com/MichaelKinsy/PiG/extensions/sdk/tui"
)

var (
	reImageToken      = regexp.MustCompile(`\[image[ -](\d+)\]`)
	reImageExt        = regexp.MustCompile(`(?i)\.(?:png|jpe?g|webp|gif)$`)
	rePasteToken      = regexp.MustCompile(`\[paste #(\d+)(?: \+\d+ lines| \d+ chars)?\]`)
	reEmbeddedImgPath = regexp.MustCompile(`(?i)(?:"((?:file://|/|~/)[^"]+\.(?:png|jpe?g|webp|gif))"|'((?:file://|/|~/)[^']+\.(?:png|jpe?g|webp|gif))'|((?:file://|/|~/)(?:\\ |[^\s"'` + "`" + `])+\.(?:png|jpe?g|webp|gif)))`)
)

type imageLocationMeta struct {
	name      string
	directory string
	kind      string
	source    string
}

func mimeTypeForImagePath(p string) string {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	default:
		return "image/png"
	}
}

func formatImageLocation(filePath, num string) imageLocationMeta {
	rawName := filepath.Base(filePath)
	dir := filepath.Dir(filePath)
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(dir, home) {
		dir = "~" + strings.TrimPrefix(dir, home)
	}
	kind := strings.ToUpper(strings.TrimPrefix(mimeTypeForImagePath(filePath), "image/"))
	isClip := strings.HasPrefix(rawName, "pi-clipboard-")
	name := rawName
	source := "File"
	if isClip {
		if num == "" {
			num = "1"
		}
		name = "image-" + num + filepath.Ext(rawName)
		source = "Clipboard"
	}
	return imageLocationMeta{name: name, directory: dir, kind: kind, source: source}
}

func isReadableImageFile(p string) bool {
	if !reImageExt.MatchString(p) {
		return false
	}
	fi, err := os.Stat(p)
	if err != nil || fi.IsDir() {
		return false
	}
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

func resolveImagePathCandidate(raw string) string {
	v := strings.TrimSpace(raw)
	if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'') || (v[0] == '`' && v[len(v)-1] == '`')) {
		v = v[1 : len(v)-1]
	}
	if strings.HasPrefix(strings.ToLower(v), "file://") {
		if u, err := url.Parse(v); err == nil && u.Path != "" {
			if isReadableImageFile(u.Path) {
				return u.Path
			}
		}
		return ""
	}
	if strings.HasPrefix(v, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			v = filepath.Join(home, v[2:])
		}
	}
	if strings.HasPrefix(v, "/") && isReadableImageFile(v) {
		return v
	}
	unesc := strings.ReplaceAll(v, `\ `, " ")
	if strings.HasPrefix(unesc, "/") && isReadableImageFile(unesc) {
		return unesc
	}
	if strings.Contains(unesc, "%") {
		if dec, err := url.PathUnescape(unesc); err == nil && dec != unesc && strings.HasPrefix(dec, "/") && isReadableImageFile(dec) {
			return dec
		}
	}
	return ""
}

func nextImageNumber(text string) int {
	maxN := 0
	for _, m := range reImageToken.FindAllStringSubmatch(text, -1) {
		if n, err := strconv.Atoi(m[1]); err == nil && n > maxN {
			maxN = n
		}
	}
	return maxN + 1
}

// rewriteImagePathsInText replaces readable image file paths with [image-N] tokens and updates store.
func rewriteImagePathsInText(text string, store map[string]string) (string, bool) {
	if text == "" {
		return text, false
	}
	nextN := nextImageNumber(text)
	assign := func(p string) string {
		for k, v := range store {
			if v == p {
				return fmt.Sprintf("[image-%s]", k)
			}
		}
		num := strconv.Itoa(nextN)
		nextN++
		store[num] = p
		return fmt.Sprintf("[image-%s]", num)
	}
	if single := resolveImagePathCandidate(text); single != "" {
		tok := assign(single)
		return tok, tok != text
	}
	changed := false
	out := reEmbeddedImgPath.ReplaceAllStringFunc(text, func(full string) string {
		p := resolveImagePathCandidate(full)
		if p == "" {
			return full
		}
		changed = true
		return assign(p)
	})
	return out, changed
}

// persistImageStoreLocked atomically writes <agentDir>/pi-slate-images.json for extension input transform.
func (s *session) persistImageStoreLocked() {
	if len(s.imageStore) == 0 {
		return
	}
	cfgPath, err := s.resolveConfigPath()
	if err != nil || cfgPath == "" {
		return
	}
	imgPath := filepath.Join(filepath.Dir(cfgPath), "pi-slate-images.json")
	data, err := json.MarshalIndent(s.imageStore, "", "  ")
	if err != nil {
		return
	}
	data = append(data, '\n')
	_ = os.MkdirAll(filepath.Dir(imgPath), 0o755)
	tmp := fmt.Sprintf("%s.%d.tmp", imgPath, os.Getpid())
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, imgPath)
}

type tokenRange struct {
	startByte int
	endByte   int
	startU16  int
	endU16    int
	num       string
	token     string
}

func byteOffsetToUTF16(text string, byteOff int) int {
	if byteOff <= 0 {
		return 0
	}
	if byteOff > len(text) {
		byteOff = len(text)
	}
	u := 0
	for i, r := range text {
		if i >= byteOff {
			break
		}
		u += utf16.RuneLen(r)
	}
	return u
}

func findImageTokens(text string) []tokenRange {
	idxs := reImageToken.FindAllStringSubmatchIndex(text, -1)
	if len(idxs) == 0 {
		return nil
	}
	out := make([]tokenRange, 0, len(idxs))
	for _, m := range idxs {
		out = append(out, tokenRange{
			startByte: m[0],
			endByte:   m[1],
			startU16:  byteOffsetToUTF16(text, m[0]),
			endU16:    byteOffsetToUTF16(text, m[1]),
			num:       text[m[2]:m[3]],
			token:     text[m[0]:m[1]],
		})
	}
	return out
}

// imageTokenEnclosing returns the token whose strict interior holds cursorU16.
func imageTokenEnclosing(text string, cursorU16 int) *tokenRange {
	for _, tok := range findImageTokens(text) {
		if cursorU16 > tok.startU16 && cursorU16 < tok.endU16 {
			t := tok
			return &t
		}
	}
	return nil
}

// imageTokenCovering returns the token under cursorU16 including boundaries [start, end].
func imageTokenCovering(text string, cursorU16 int) *tokenRange {
	for _, tok := range findImageTokens(text) {
		if cursorU16 >= tok.startU16 && cursorU16 <= tok.endU16 {
			t := tok
			return &t
		}
	}
	return nil
}

// snapCursorOutOfImageToken returns the nearest token boundary if cursorU16 is strictly inside a token.
func snapCursorOutOfImageToken(text string, cursorU16 int) (int, bool) {
	tok := imageTokenEnclosing(text, cursorU16)
	if tok == nil {
		return cursorU16, false
	}
	toStart := cursorU16 - tok.startU16
	toEnd := tok.endU16 - cursorU16
	if toStart <= toEnd {
		return tok.startU16, true
	}
	return tok.endU16, true
}

// atomicImageDelete computes a fe.Edit that removes an entire [image-N] token if touched by backspace/delete.
func atomicImageDelete(text string, cursorU16 int, forward bool) (fe.Edit, bool) {
	for _, tok := range findImageTokens(text) {
		touches := false
		if forward {
			touches = cursorU16 >= tok.startU16 && cursorU16 < tok.endU16
		} else {
			touches = cursorU16 > tok.startU16 && cursorU16 <= tok.endU16
		}
		if touches {
			return fe.Edit{
				From:   tok.startU16,
				To:     tok.endU16,
				Text:   "",
				Cursor: tok.startU16,
				Len:    utf16Len(text),
			}, true
		}
	}
	return fe.Edit{}, false
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// updateImagePeekLocked updates the sidebar image preview shelf based on editor cursor.
func (s *session) updateImagePeekLocked(ed fe.Editor) {
	if ed.Text == "" {
		s.imagePeekPath = ""
		s.imagePeekNum = ""
		return
	}
	if tok := imageTokenCovering(ed.Text, ed.Cursor); tok != nil {
		if p, ok := s.imageStore[tok.num]; ok && p != "" {
			s.imagePeekPath = p
			s.imagePeekNum = tok.num
			return
		}
	}
	s.imagePeekPath = ""
	s.imagePeekNum = ""
}

// copyToClipboardWithFeedbackLocked emits OSC 52 clipboard copy and shows brief feedback.
func (s *session) copyToClipboardWithFeedbackLocked(text string) {
	if text == "" {
		return
	}
	if s.env.Out != nil {
		encoded := base64.StdEncoding.EncodeToString([]byte(text))
		_, _ = io.WriteString(s.env.Out, "\x1b]52;c;"+encoded+"\x07")
	}
	s.copiedFeedback = "Copied"
	s.copiedFeedbackUntil = s.nowFn().Add(2 * 1e9) // 2s
}

// Configured composer shortcuts matching upstream composer-selection.ts.
func (s *session) composerShortcutKeysLocked() (clearKeys, copyKeys, selectAllKeys []string) {
	copyKeys = []string{"ctrl+c", "super+c", "ctrl+shift+c"}
	selectAllKeys = []string{"ctrl+a", "super+a", "ctrl+shift+a"}
	if s.prefs.Shortcuts == nil {
		return nil, copyKeys, selectAllKeys
	}
	apply := func(id string, def []string) []string {
		raw, exists := s.prefs.Shortcuts[id]
		if !exists {
			return def
		}
		if b, ok := raw.(bool); ok && !b {
			return nil
		}
		if str, ok := raw.(string); ok && strings.TrimSpace(str) != "" {
			return []string{strings.TrimSpace(str)}
		}
		return def
	}
	return apply("clear-prompt", nil), apply("copy-prompt", copyKeys), apply("select-all", selectAllKeys)
}

func matchesAnyKey(data string, keys []string) bool {
	for _, k := range keys {
		if tui.MatchesKey(data, k) {
			return true
		}
	}
	return false
}

func isPrintableReplaceInput(data string) bool {
	if data == "" {
		return false
	}
	if strings.Contains(data, "\x1b[200~") {
		return true
	}
	if tui.MatchesKey(data, "shift+enter") || tui.MatchesKey(data, "ctrl+j") {
		return true
	}
	for i := 0; i < len(data); i++ {
		if data[i] < 0x20 || data[i] == 0x7f {
			return false
		}
	}
	return utf8.ValidString(data)
}

// handleComposerInputLocked handles composer selection, image placeholders, and paste-token preview
// in the default native frontend via env.Edit / env.Undo.
func (s *session) handleComposerInputLocked(data string) bool {
	ed, hasEd := s.findEditorLocked()
	if !hasEd {
		s.editorSelected = false
		return false
	}

	// Bracketed paste: intercept image paths and replace selection if active.
	if strings.HasPrefix(data, "\x1b[200~") && strings.HasSuffix(data, "\x1b[201~") && s.env.Edit != nil {
		pasted := data[len("\x1b[200~") : len(data)-len("\x1b[201~")]
		if s.imageStore == nil {
			s.imageStore = make(map[string]string)
		}
		rewritten, changed := rewriteImagePathsInText(pasted, s.imageStore)
		if changed {
			s.persistImageStoreLocked()
			from, to := ed.Cursor, ed.Cursor
			if s.editorSelected {
				from, to = 0, utf16Len(ed.Text)
				s.editorSelected = false
			}
			s.env.Edit(fe.Edit{
				From:   from,
				To:     to,
				Text:   rewritten,
				Cursor: from + utf16Len(rewritten),
				Len:    utf16Len(ed.Text),
			})
			_ = s.paintLocked()
			return true
		}
		if s.editorSelected {
			s.editorSelected = false
			s.env.Edit(fe.Edit{
				From:   0,
				To:     utf16Len(ed.Text),
				Text:   pasted,
				Cursor: utf16Len(pasted),
				Len:    utf16Len(ed.Text),
			})
			_ = s.paintLocked()
			return true
		}
		return false
	}

	clearKeys, copyKeys, selectAllKeys := s.composerShortcutKeysLocked()

	// Clear prompt shortcut.
	if matchesAnyKey(data, clearKeys) {
		if ed.Text != "" && s.env.Edit != nil {
			s.editorSelected = false
			s.env.Edit(fe.Edit{From: 0, To: utf16Len(ed.Text), Text: "", Cursor: 0, Len: utf16Len(ed.Text)})
			_ = s.paintLocked()
			return true
		}
		return false
	}

	// Select-all shortcut.
	if matchesAnyKey(data, selectAllKeys) {
		if ed.Text != "" {
			s.editorSelected = true
			_ = s.paintLocked()
			return true
		}
		return false
	}

	// Copy-prompt shortcut (never lets Ctrl+C wipe a non-empty prompt).
	if matchesAnyKey(data, copyKeys) && ed.Text != "" {
		s.copyToClipboardWithFeedbackLocked(expandPasteMarkers(ed.Text, ed.Pastes))
		_ = s.paintLocked()
		return true
	}

	// Active whole-prompt selection handling: delete, replace-on-type, or collapse on navigation.
	if s.editorSelected {
		if tui.MatchesKey(data, tui.Key.Backspace) || tui.MatchesKey(data, tui.Key.Delete) ||
			tui.MatchesKey(data, "shift+backspace") || tui.MatchesKey(data, "shift+delete") {
			s.editorSelected = false
			if s.env.Edit != nil {
				s.env.Edit(fe.Edit{From: 0, To: utf16Len(ed.Text), Text: "", Cursor: 0, Len: utf16Len(ed.Text)})
			}
			_ = s.paintLocked()
			return true
		}
		if isPrintableReplaceInput(data) && s.env.Edit != nil {
			s.editorSelected = false
			ins := data
			if tui.MatchesKey(data, "shift+enter") || tui.MatchesKey(data, "ctrl+j") {
				ins = "\n"
			}
			s.env.Edit(fe.Edit{From: 0, To: utf16Len(ed.Text), Text: ins, Cursor: utf16Len(ins), Len: utf16Len(ed.Text)})
			_ = s.paintLocked()
			return true
		}
		// Any other key (arrows, Esc, Enter) collapses selection and lets host handle it.
		s.editorSelected = false
		_ = s.paintLocked()
		if tui.MatchesKey(data, tui.Key.Escape) {
			return true
		}
		return false
	}

	// Image placeholder atomic delete and cursor jump/snap.
	if ed.Text != "" && s.env.Edit != nil && strings.Contains(ed.Text, "[image") {
		if tui.MatchesKey(data, tui.Key.Backspace) || tui.MatchesKey(data, "shift+backspace") {
			if edit, ok := atomicImageDelete(ed.Text, ed.Cursor, false); ok {
				s.env.Edit(edit)
				return true
			}
		}
		if tui.MatchesKey(data, tui.Key.Delete) || tui.MatchesKey(data, "shift+delete") {
			if edit, ok := atomicImageDelete(ed.Text, ed.Cursor, true); ok {
				s.env.Edit(edit)
				return true
			}
		}
		if tui.MatchesKey(data, tui.Key.Right) {
			if tok := imageTokenCovering(ed.Text, ed.Cursor); tok != nil && ed.Cursor == tok.startU16 {
				s.env.Edit(fe.Edit{From: tok.endU16, To: tok.endU16, Cursor: tok.endU16, Len: utf16Len(ed.Text)})
				return true
			}
		}
		if tui.MatchesKey(data, tui.Key.Left) {
			if tok := imageTokenCovering(ed.Text, ed.Cursor); tok != nil && ed.Cursor == tok.endU16 {
				s.env.Edit(fe.Edit{From: tok.startU16, To: tok.startU16, Cursor: tok.startU16, Len: utf16Len(ed.Text)})
				return true
			}
		}
	}

	return false
}

// revealedPasteState tracks a single expanded [paste #N] body in the composer
// so a second click on the revealed range collapses it back to its token
// (upstream composer-selection.ts:122-257).
type revealedPasteState struct {
	id       int
	token    string
	body     string
	startU16 int
	endU16   int
}

// expandPasteMarkers expands [paste #N ...] tokens using ed.Pastes when copying
// the prompt, matching upstream editor.getExpandedText() (composer-selection.ts:226).
func expandPasteMarkers(text string, pastes map[int]string) string {
	if len(pastes) == 0 || !strings.Contains(text, "[paste #") {
		return text
	}
	return rePasteToken.ReplaceAllStringFunc(text, func(tok string) string {
		m := rePasteToken.FindStringSubmatch(tok)
		if len(m) != 2 {
			return tok
		}
		id, err := strconv.Atoi(m[1])
		if err != nil {
			return tok
		}
		if body, ok := pastes[id]; ok {
			return body
		}
		return tok
	})
}

// handleComposerClickLocked handles left-clicks inside the composer box:
// clears whole-prompt selection and toggles collapsed [paste #N] expansion
// via fe.Editor.Pastes and env.Edit (upstream composer-selection.ts:234-325).
func (s *session) handleComposerClickLocked(x, y int) bool {
	ed, hasEd := s.findEditorLocked()
	if !hasEd || s.env.Edit == nil {
		return false
	}
	if s.editorSelected {
		s.editorSelected = false
		_ = s.paintLocked()
	}
	// Determine clicked character offset inside the composer content area.
	// Layout: row 0 is top border, rows 1..N are content ("│ › " = 4 cols).
	relRow := y - s.editorDockStartRow - 1
	if relRow < 0 {
		return false
	}
	sbW := s.sidebarWidthLocked()
	mainW := s.cols - sbW
	if mainW < 10 {
		mainW = s.cols
	}
	contentW := max(1, mainW-6) // │ + 3-col prefix + content + │
	relCol := x - 4
	if relCol < 0 {
		relCol = 0
	}

	clickU16, ok := composerClickOffsetUTF16(ed.Text, contentW, s.editorScrollOffset+relRow, relCol)
	if !ok {
		return false
	}

	// Ranges are only valid for the exact buffer that produced them. Never collapse edited text.
	if s.revealedPaste != nil && s.revealedPasteText != ed.Text {
		s.revealedPaste = nil
		s.revealedPasteText = ""
	}
	if rp := s.revealedPaste; rp != nil && clickU16 >= rp.startU16 && clickU16 <= rp.endU16 {
		s.revealedPaste = nil
		s.revealedPasteText = ""
		s.env.Edit(fe.Edit{
			From:   rp.startU16,
			To:     rp.endU16,
			Text:   rp.token,
			Cursor: rp.startU16 + utf16Len(rp.token),
			Len:    utf16Len(ed.Text),
		})
		return true
	}

	if len(ed.Pastes) == 0 || !strings.Contains(ed.Text, "[paste #") {
		return false
	}
	for _, loc := range rePasteToken.FindAllStringSubmatchIndex(ed.Text, -1) {
		if len(loc) < 4 {
			continue
		}
		startU16 := utf16Len(ed.Text[:loc[0]])
		endU16 := utf16Len(ed.Text[:loc[1]])
		if clickU16 < startU16 || clickU16 > endU16 {
			continue
		}
		id, err := strconv.Atoi(ed.Text[loc[2]:loc[3]])
		if err != nil {
			continue
		}
		body, exists := ed.Pastes[id]
		if !exists {
			continue
		}
		token := ed.Text[loc[0]:loc[1]]
		nextText := ed.Text[:loc[0]] + body + ed.Text[loc[1]:]
		s.revealedPaste = &revealedPasteState{
			id:       id,
			token:    token,
			body:     body,
			startU16: startU16,
			endU16:   startU16 + utf16Len(body),
		}
		s.revealedPasteText = nextText
		s.env.Edit(fe.Edit{
			From:   startU16,
			To:     endU16,
			Text:   body,
			Cursor: startU16 + utf16Len(body),
			Len:    utf16Len(ed.Text),
		})
		return true
	}
	return false
}

// composerClickOffsetUTF16 maps a visual (row, col) in the soft-wrapped editor
// text to a UTF-16 offset in text.
func composerClickOffsetUTF16(text string, contentW, targetRow, targetCol int) (int, bool) {
	if contentW < 1 || targetRow < 0 {
		return 0, false
	}
	row := 0
	col := 0
	u16 := 0
	for _, r := range text {
		if row == targetRow && col >= targetCol {
			return u16, true
		}
		if r == '\n' {
			if row == targetRow {
				return u16, true
			}
			row++
			col = 0
			u16++
			continue
		}
		rw := tui.VisibleWidth(string(r))
		if rw <= 0 {
			rw = 1
		}
		if col+rw > contentW && col > 0 {
			if row == targetRow {
				return u16, true
			}
			row++
			col = 0
		}
		if row == targetRow && col <= targetCol && targetCol < col+rw {
			return u16, true
		}
		col += rw
		u16 += utf16.RuneLen(r)
	}
	if row == targetRow {
		return u16, true
	}
	return 0, false
}
