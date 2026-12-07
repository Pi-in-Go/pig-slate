package pislate

import (
	"encoding/base64"
	"encoding/json"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	TokenRateWindowMs     = 5000
	TokenRateMinElapsedMs = 250
)

type tokenSample struct {
	t      int64
	tokens float64
}

// EstimateAssistantTokens mirrors upstream token-rate.ts estimateAssistantTokens.
func EstimateAssistantTokens(message map[string]any) float64 {
	if message == nil {
		return 0
	}
	content, ok := message["content"].([]any)
	if !ok {
		return 0
	}
	chars := 0
	for _, raw := range content {
		block, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		switch block["type"] {
		case "text":
			if s, ok := block["text"].(string); ok {
				chars += len(s)
			}
		case "thinking":
			if s, ok := block["thinking"].(string); ok {
				chars += len(s)
			}
		}
	}
	return float64(chars) / 4.0
}

// TokenRateTracker tracks live streaming token throughput over a 5s window (port of token-rate.ts).
type TokenRateTracker struct {
	mu                sync.Mutex
	samples           []tokenSample
	lastPartialTokens float64
	streaming         bool
	lastRate          float64
	activeNow         int64
	lastWall          *int64
	now               func() int64
	onChange          func()
}

func NewTokenRateTracker(now func() int64) *TokenRateTracker {
	if now == nil {
		now = func() int64 { return time.Now().UnixMilli() }
	}
	return &TokenRateTracker{now: now}
}

func (tr *TokenRateTracker) SetOnChange(fn func()) {
	tr.mu.Lock()
	tr.onChange = fn
	tr.mu.Unlock()
}

func (tr *TokenRateTracker) StartMessage() {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.lastPartialTokens = 0
	tr.samples = nil
	tr.activeNow = 0
	tr.streaming = true
	w := tr.now()
	tr.lastWall = &w
}

func (tr *TokenRateTracker) ObservePartial(tokens float64) {
	tr.mu.Lock()
	if !tr.streaming {
		tr.lastPartialTokens = 0
		tr.samples = nil
		tr.activeNow = 0
		tr.streaming = true
		w := tr.now()
		tr.lastWall = &w
	}
	next := 0.0
	if !math.IsNaN(tokens) && !math.IsInf(tokens, 0) && tokens > 0 {
		next = tokens
	}
	delta := max(0, next-tr.lastPartialTokens)
	tr.lastPartialTokens = next
	if delta <= 0 {
		tr.mu.Unlock()
		return
	}
	tr.syncClockLocked()
	tr.samples = append(tr.samples, tokenSample{t: tr.activeNow, tokens: delta})
	tr.pruneLocked()
	tr.lastRate = tr.liveRateLocked(TokenRateMinElapsedMs)
	cb := tr.onChange
	tr.mu.Unlock()
	if cb != nil {
		cb()
	}
}

func (tr *TokenRateTracker) EndMessage() {
	tr.mu.Lock()
	if tr.streaming {
		tr.syncClockLocked()
		tr.pruneLocked()
		if len(tr.samples) > 0 {
			tr.lastRate = tr.liveRateLocked(1)
		}
	}
	tr.lastPartialTokens = 0
	tr.streaming = false
	tr.lastWall = nil
	cb := tr.onChange
	tr.mu.Unlock()
	if cb != nil {
		cb()
	}
}

func (tr *TokenRateTracker) Rate() float64 {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if !tr.streaming {
		return tr.lastRate
	}
	tr.syncClockLocked()
	tr.pruneLocked()
	if len(tr.samples) == 0 {
		return tr.lastRate
	}
	tr.lastRate = tr.liveRateLocked(TokenRateMinElapsedMs)
	return tr.lastRate
}

func (tr *TokenRateTracker) Dispose() {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.samples = nil
	tr.lastPartialTokens = 0
	tr.streaming = false
	tr.lastRate = 0
	tr.activeNow = 0
	tr.lastWall = nil
	tr.onChange = nil
}

func (tr *TokenRateTracker) liveRateLocked(minElapsedMs int64) float64 {
	if len(tr.samples) == 0 {
		return 0
	}
	var total float64
	for _, s := range tr.samples {
		total += s.tokens
	}
	elapsed := tr.activeNow - tr.samples[0].t
	if elapsed < minElapsedMs {
		elapsed = minElapsedMs
	}
	if elapsed > TokenRateWindowMs {
		elapsed = TokenRateWindowMs
	}
	return total / (float64(elapsed) / 1000.0)
}

func (tr *TokenRateTracker) syncClockLocked() {
	wall := tr.now()
	if tr.streaming && tr.lastWall != nil {
		if wall > *tr.lastWall {
			tr.activeNow += wall - *tr.lastWall
		}
	}
	tr.lastWall = &wall
}

func (tr *TokenRateTracker) pruneLocked() {
	cutoff := tr.activeNow - TokenRateWindowMs
	idx := 0
	for idx < len(tr.samples) && tr.samples[idx].t < cutoff {
		idx++
	}
	if idx > 0 {
		tr.samples = tr.samples[idx:]
	}
}

// ThinkingFoldTracker tracks active thinking block elapsed time (port of thinking-fold.ts).
type ThinkingFoldTracker struct {
	mu           sync.Mutex
	startedAt    *int64
	pausedAt     *int64
	contentIndex *int
	now          func() int64
	onChange     func()
}

func NewThinkingFoldTracker(now func() int64) *ThinkingFoldTracker {
	if now == nil {
		now = func() int64 { return time.Now().UnixMilli() }
	}
	return &ThinkingFoldTracker{now: now}
}

func (tf *ThinkingFoldTracker) SetOnChange(fn func()) {
	tf.mu.Lock()
	tf.onChange = fn
	tf.mu.Unlock()
}

func (tf *ThinkingFoldTracker) ElapsedMs() *int64 {
	tf.mu.Lock()
	defer tf.mu.Unlock()
	if tf.startedAt == nil || tf.pausedAt != nil {
		return nil
	}
	ms := max(int64(0), tf.now()-*tf.startedAt)
	return &ms
}

func (tf *ThinkingFoldTracker) Observe(event map[string]any, message map[string]any) {
	if event == nil {
		tf.Stop()
		return
	}
	evType, _ := event["type"].(string)
	if evType == "" {
		tf.Stop()
		return
	}
	tf.mu.Lock()
	var cb func()
	switch evType {
	case "thinking_start":
		idx, ok := intFromAny(event["contentIndex"])
		if !ok || idx < 0 {
			tf.startedAt = nil
			tf.pausedAt = nil
			tf.contentIndex = nil
		} else {
			now := tf.now()
			tf.startedAt = &now
			tf.pausedAt = nil
			tf.contentIndex = &idx
			cb = tf.onChange
		}
	case "thinking_delta":
		idx, ok := intFromAny(event["contentIndex"])
		if !ok || tf.contentIndex == nil || *tf.contentIndex != idx {
			tf.startedAt = nil
			tf.pausedAt = nil
			tf.contentIndex = nil
		} else if tf.pausedAt != nil && tf.startedAt != nil {
			pausedMs := max(int64(0), tf.now()-*tf.pausedAt)
			ns := *tf.startedAt + pausedMs
			tf.startedAt = &ns
			tf.pausedAt = nil
			cb = tf.onChange
		}
	case "thinking_end":
		wasActive := tf.startedAt != nil && tf.pausedAt == nil
		tf.startedAt = nil
		tf.pausedAt = nil
		tf.contentIndex = nil
		if wasActive {
			cb = tf.onChange
		}
	case "text_start", "text_delta", "text_end", "toolcall_start", "toolcall_delta", "toolcall_end":
		if tf.startedAt != nil && tf.pausedAt == nil {
			now := tf.now()
			tf.pausedAt = &now
			cb = tf.onChange
		}
	default:
		wasActive := tf.startedAt != nil && tf.pausedAt == nil
		tf.startedAt = nil
		tf.pausedAt = nil
		tf.contentIndex = nil
		if wasActive {
			cb = tf.onChange
		}
	}
	tf.mu.Unlock()
	if cb != nil {
		cb()
	}
}

func (tf *ThinkingFoldTracker) Stop() {
	tf.mu.Lock()
	wasActive := tf.startedAt != nil && tf.pausedAt == nil
	tf.startedAt = nil
	tf.pausedAt = nil
	tf.contentIndex = nil
	cb := tf.onChange
	tf.mu.Unlock()
	if wasActive && cb != nil {
		cb()
	}
}

func intFromAny(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case float64:
		if n == math.Trunc(n) {
			return int(n), true
		}
	}
	return 0, false
}

// --- Image Placeholder Submission Transform (port of image-placeholders.ts event:input) ---

var reImagePlaceholder = regexp.MustCompile(`\[image-(\d+)\]`)

// TransformSubmittedImages resolves [image-N] placeholders in submitted text using
// the image path map (from <agentDir>/pi-slate-images.json) and returns the transformed
// text plus any new image attachment maps ({type:"image", data, mimeType}).
func TransformSubmittedImages(text string, existingImages []any, store map[string]string) (string, []any, bool) {
	if len(store) == 0 || !strings.Contains(text, "[image-") {
		return text, existingImages, false
	}
	images := append([]any(nil), existingImages...)
	changed := false
	seen := map[string]bool{}
	out := reImagePlaceholder.ReplaceAllStringFunc(text, func(tok string) string {
		m := reImagePlaceholder.FindStringSubmatch(tok)
		if len(m) != 2 {
			return tok
		}
		path, ok := store[m[1]]
		if !ok || path == "" {
			return tok
		}
		if !seen[m[1]] {
			data, err := os.ReadFile(path)
			if err != nil || len(data) == 0 {
				return tok
			}
			mimeType := detectImageMime(path, data)
			if mimeType == "" {
				return tok
			}
			images = append(images, map[string]any{
				"type":     "image",
				"data":     base64.StdEncoding.EncodeToString(data),
				"mimeType": mimeType,
			})
			seen[m[1]] = true
		}
		changed = true
		return ""
	})
	if !changed {
		return text, existingImages, false
	}
	return strings.TrimSpace(out), images, true
}

func detectImageMime(path string, data []byte) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	}
	detected := http.DetectContentType(data)
	if strings.HasPrefix(detected, "image/") {
		return detected
	}
	return ""
}

// LoadImagePlaceholderStore reads <agentDir>/pi-slate-images.json written by the frontend.
func LoadImagePlaceholderStore(agentDir string) map[string]string {
	if agentDir == "" {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(agentDir, "pi-slate-images.json"))
	if err != nil {
		return nil
	}
	var store map[string]string
	if err := json.Unmarshal(data, &store); err != nil {
		return nil
	}
	return store
}
