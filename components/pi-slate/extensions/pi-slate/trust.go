package pislate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Pi-in-Go/PiG/extensions/sdk"
)

const (
	// statusKeyProjectTrust carries the host's explicit project-trust decision
	// to the native Slate frontend via Footer.ExtensionStatuses so the sidebar
	// never reads project-local .pi/.pig files unless the project is trusted.
	statusKeyProjectTrust   = "pi-slate:trust"
	statusValProjectTrusted = "pi-slate:trust=trusted"
)

var (
	customFrontendCheckMu sync.RWMutex
	customFrontendCheckFn = func(ctx sdk.Context) bool {
		// PiG SDK v0.9.5 does not export ctx.HasCustomFrontend(). Use an
		// interface assertion so stock TUI fails safe (never leaking raw
		// pi-slate:trust=trusted onto stock TUI footers) while remaining
		// forward-compatible with hosts that expose HasCustomFrontend().
		if fe, ok := any(ctx).(interface{ HasCustomFrontend() bool }); ok {
			return fe.HasCustomFrontend()
		}
		return false
	}
)

func hasCustomFrontend(ctx sdk.Context) bool {
	customFrontendCheckMu.RLock()
	fn := customFrontendCheckFn
	customFrontendCheckMu.RUnlock()
	return fn(ctx)
}

func resolveTrustAgentDir() string {
	if dir, err := sdk.AgentDir(); err == nil && strings.TrimSpace(dir) != "" {
		return dir
	}
	if dir := strings.TrimSpace(os.Getenv("PIG_CODING_AGENT_DIR")); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".pig", "agent")
}

func canonicalTrustPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil && real != "" {
		return filepath.Clean(real)
	}
	return filepath.Clean(abs)
}

// hasExplicitProjectTrustDecision checks PiG's <agentDir>/trust.json (nearest
// ancestor decision wins) and <agentDir>/settings.json (`defaultProjectTrust:
// "always"`) for cwd. An undecided or explicitly refused project returns false.
func hasExplicitProjectTrustDecision(cwd, agentDir string) bool {
	if strings.TrimSpace(cwd) == "" || strings.TrimSpace(agentDir) == "" {
		return false
	}

	// 1. Check <agentDir>/trust.json (nearest ancestor decision wins).
	trustPath := filepath.Join(agentDir, "trust.json")
	if data, err := os.ReadFile(trustPath); err == nil {
		var store map[string]*bool
		if json.Unmarshal(data, &store) != nil {
			return false
		}
		if len(store) > 0 {
			cur := canonicalTrustPath(cwd)
			for {
				for k, v := range store {
					if v != nil && canonicalTrustPath(k) == cur {
						return *v
					}
				}
				parent := filepath.Dir(cur)
				if parent == cur {
					break
				}
				cur = parent
			}
		}
	} else if !os.IsNotExist(err) {
		return false
	}

	// 2. Check <agentDir>/settings.json for `defaultProjectTrust: "always"`.
	if data, err := os.ReadFile(filepath.Join(agentDir, "settings.json")); err == nil {
		var settings struct {
			DefaultProjectTrust string `json:"defaultProjectTrust"`
		}
		if json.Unmarshal(data, &settings) == nil {
			if strings.EqualFold(strings.TrimSpace(settings.DefaultProjectTrust), "always") {
				return true
			}
		}
	}

	return false
}

// isProjectExplicitlyTrusted queries PiG's project trust API
// (sdk.Context.IsProjectTrusted) AND verifies an explicit trust decision in
// PiG's trust store (<agentDir>/trust.json or `defaultProjectTrust: "always"`).
//
// On PiG SDK v0.9.5, ctx.IsProjectTrusted() can return true for an undecided
// project that contains `.pi/mcp.json` (when PiG only checks `.pig/`). Requiring
// an explicit stored trust decision ensures an undecided repo with `.pi/mcp.json`
// is NEVER trusted. Untrusted/refused projects or host errors fail closed.
func isProjectExplicitlyTrusted(ctx sdk.Context) bool {
	trusted, err := ctx.IsProjectTrusted()
	if err != nil || !trusted {
		return false
	}
	return hasExplicitProjectTrustDecision(ctx.Cwd(), resolveTrustAgentDir())
}

func publishTrustStatus(ctx sdk.Context, trusted bool) {
	// Publish the bridge status only when a custom frontend is attached in an
	// interactive TUI session. In print, JSON, RPC, or stock-TUI fallback
	// modes, emitting a status either writes an extension_ui_request frame
	// (RPC) or renders raw text in the stock TUI footer.
	if ctx.Mode() != "tui" || !ctx.HasUI() || !hasCustomFrontend(ctx) {
		return
	}
	if trusted {
		ctx.SetStatus(statusKeyProjectTrust, statusValProjectTrusted)
	} else {
		ctx.ClearStatus(statusKeyProjectTrust)
	}
}
