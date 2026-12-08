package pislate

import "github.com/MichaelKinsy/PiG/extensions/sdk"

const (
	// statusKeyProjectTrust carries the host's explicit project-trust decision
	// to the native Slate frontend via Footer.ExtensionStatuses so the sidebar
	// never reads project-local .pi/.pig files unless the project is trusted.
	statusKeyProjectTrust   = "pi-slate:trust"
	statusValProjectTrusted = "pi-slate:trust=trusted"
)

// isProjectExplicitlyTrusted queries PiG's three-state project trust API
// (sdk.Context.ProjectTrustState, D668) and returns true only when the host
// explicitly reports ProjectTrustStateTrusted ("trusted").
//
// ProjectTrustStateRefused, ProjectTrustStateUndecided, any unknown state, or
// any host/transport error (including older hosts that do not implement
// projectTrustState) are treated as not trusted.
func isProjectExplicitlyTrusted(ctx sdk.Context) bool {
	state, err := ctx.ProjectTrustState()
	if err != nil {
		return false
	}
	return state == sdk.ProjectTrustStateTrusted
}

func publishTrustStatus(ctx sdk.Context, trusted bool) {
	// Publish the bridge status only when our frontend is attached in an
	// interactive TUI session. In print, JSON, RPC, or stock-TUI fallback
	// modes, emitting a status either writes an extension_ui_request frame
	// (RPC) or renders raw text in the stock footer.
	if ctx.Mode() != "tui" || !ctx.HasCustomFrontend() {
		return
	}
	if trusted {
		ctx.SetStatus(statusKeyProjectTrust, statusValProjectTrusted)
	} else {
		ctx.ClearStatus(statusKeyProjectTrust)
	}
}
