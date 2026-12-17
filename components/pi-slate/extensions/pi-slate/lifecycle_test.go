package pislate

import (
	"strings"
	"testing"
	"time"

	"github.com/Pi-in-Go/PiG/extensions/sdk"
)

// TestAgentEndRecordsLastTurnMsAndResetsClocks pins upstream's agent_end
// bookkeeping (index.ts:740): lastTurnMs is recorded from the turn timer,
// the timers/working indicator reset, a stray agent_end keeps the previous
// value, the next turn overwrites it, and a new session clears it.
func TestAgentEndRecordsLastTurnMsAndResetsClocks(t *testing.T) {
	t.Setenv("PIG_CODING_AGENT_DIR", t.TempDir())
	st := newSlateState(sdk.New("pi-slate"))

	start := time.Unix(1_700_000_000, 0)
	st.mu.Lock()
	st.working = true
	st.workingWord = "Pondering"
	st.turnStartedAt = start
	st.waveStartedAt = start
	st.mu.Unlock()

	st.recordTurnEnd(start.Add(2500 * time.Millisecond))

	st.mu.Lock()
	if st.working || st.workingWord != "" || !st.turnStartedAt.IsZero() || !st.waveStartedAt.IsZero() {
		t.Fatalf("agent_end must stop working state and clocks: working=%v word=%q turn=%v wave=%v", st.working, st.workingWord, st.turnStartedAt, st.waveStartedAt)
	}
	if st.lastTurnMs == nil || *st.lastTurnMs != 2500 {
		t.Fatalf("lastTurnMs = %v, want 2500", st.lastTurnMs)
	}
	// The sidebar dashboard reads this value ("Last turn: 2s").
	if got := SidebarDuration(st.lastTurnMs); got != "2s" {
		t.Fatalf("SidebarDuration(lastTurnMs) = %q, want 2s", got)
	}
	st.mu.Unlock()

	// A stray agent_end (no agent_start) must not clobber the recorded value.
	st.recordTurnEnd(start.Add(time.Hour))
	st.mu.Lock()
	if st.lastTurnMs == nil || *st.lastTurnMs != 2500 {
		t.Fatalf("stray agent_end changed lastTurnMs to %v", st.lastTurnMs)
	}
	// The next turn overwrites it.
	st.turnStartedAt = start
	st.mu.Unlock()
	st.recordTurnEnd(start.Add(40 * time.Millisecond))
	st.mu.Lock()
	if st.lastTurnMs == nil || *st.lastTurnMs != 40 {
		t.Fatalf("second turn lastTurnMs = %v, want 40", st.lastTurnMs)
	}
	// Clock skew never produces a negative duration.
	st.turnStartedAt = start
	st.mu.Unlock()
	st.recordTurnEnd(start.Add(-time.Second))
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.lastTurnMs == nil || *st.lastTurnMs != 0 {
		t.Fatalf("skewed lastTurnMs = %v, want 0", st.lastTurnMs)
	}
}

// TestAgentEndEventDrivesHostLifecycle drives agent_start/agent_end through the
// real extension over the wire protocol; both handlers must complete (state
// refresh included) without wedging the host.
func TestAgentEndEventDrivesHostLifecycle(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PIG_CODING_AGENT_DIR", "")
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("PIG_EXT_HOST_INFO", "")
	h := startTestTrustHost(t, t.TempDir(), false, false)
	defer h.close()

	h.sendEvent(sdk.EventSessionStart, map[string]any{})
	h.sendEvent("agent_start", map[string]any{})
	h.sendEvent("agent_end", map[string]any{})
	h.sendEvent("agent_start", map[string]any{})
	h.sendEvent("agent_end", map[string]any{})
}

// TestThemeCommandArgumentsAndPersistenceSemantics covers /theme (index.ts:1101):
// only the bare form and the 'slate' argument open the picker; anything else
// prints usage and never touches the host theme; dismissing the picker restores
// the theme that was active when it opened (live preview is not persisted).
// Persistence of a confirmed choice is delegated to the host's ui.setTheme
// (the user-directory fallback copy is DESIGNED_OUT: themes ship via piglet.yaml).
func TestThemeCommandArgumentsAndPersistenceSemantics(t *testing.T) {
	setup := func(t *testing.T) *testTrustHost {
		t.Helper()
		t.Setenv("HOME", t.TempDir())
		t.Setenv("PIG_CODING_AGENT_DIR", "")
		t.Setenv("PI_CODING_AGENT_DIR", "")
		t.Setenv("PIG_EXT_HOST_INFO", "")
		h := startTestTrustHost(t, t.TempDir(), false, false)
		h.sendEvent(sdk.EventSessionStart, map[string]any{})
		return h
	}

	t.Run("unknown argument prints usage and changes nothing", func(t *testing.T) {
		h := setup(t)
		defer h.close()
		h.sendCommand("theme", "bogus")
		if h.customOpened != 0 || len(h.themeSets) != 0 {
			t.Fatalf("usage path opened picker (%d) or set themes %v", h.customOpened, h.themeSets)
		}
		if !strings.Contains(strings.Join(h.notifications, "\n"), "Usage: /theme") {
			t.Fatalf("expected usage notification, got %v", h.notifications)
		}
	})

	for _, args := range []string{"", "slate", "  slate  "} {
		args := args
		t.Run("picker opens for "+strings.TrimSpace("arg "+args), func(t *testing.T) {
			h := setup(t)
			defer h.close()
			h.sendCommand("theme", args)
			if h.customOpened != 1 {
				t.Fatalf("expected exactly one picker overlay, got %d", h.customOpened)
			}
			if strings.Contains(strings.Join(h.notifications, "\n"), "Usage: /theme") {
				t.Fatalf("valid /theme %q printed usage: %v", args, h.notifications)
			}
			// The fake host dismisses the overlay without a selection: the
			// previously active theme must be restored, nothing else applied.
			if len(h.themeSets) != 1 || h.themeSets[0] != SlateNativeTheme {
				t.Fatalf("dismiss must restore the initial theme only, got %v", h.themeSets)
			}
		})
	}
}
