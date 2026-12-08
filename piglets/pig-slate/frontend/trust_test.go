package frontend

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
)

func TestSidebarProjectResourcesGatedByProjectTrust(t *testing.T) {
	t.Setenv("PIG_CODING_AGENT_DIR", "")
	t.Setenv("PI_CODING_AGENT_DIR", "")

	agentDir := t.TempDir()
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".pi", "skills", "proj-skill"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".pi", "prompts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "mcp.json"), []byte(`{"mcpServers":{"globalSrv":{"command":"g","enabled":true}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".pi", "mcp.json"), []byte(`{"mcpServers":{"projSrv":{"command":"p","enabled":true}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".pi", "skills", "proj-skill", "SKILL.md"), []byte("# Proj Skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".pi", "prompts", "proj-prompt.md"), []byte("description: Project prompt\nBody.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Untrusted (no trust status published on footer): only global resources load.
	untrusted := loadSidebarResources(agentDir, repo, footerHasProjectTrust(&fe.Footer{}), nil)
	if len(untrusted.MCP) != 1 || untrusted.MCP[0].Name != "globalSrv" {
		t.Fatalf("untrusted MCP = %+v, want only globalSrv", untrusted.MCP)
	}
	if len(untrusted.Skills) != 0 {
		t.Fatalf("untrusted Skills = %+v, want empty", untrusted.Skills)
	}
	if len(untrusted.Prompts) != 0 {
		t.Fatalf("untrusted Prompts = %+v, want empty", untrusted.Prompts)
	}

	// Trusted (extension published statusValProjectTrusted): project resources load.
	trustedFooter := &fe.Footer{ExtensionStatuses: []string{statusValProjectTrusted}}
	trusted := loadSidebarResources(agentDir, repo, footerHasProjectTrust(trustedFooter), nil)
	if len(trusted.MCP) != 2 {
		t.Fatalf("trusted MCP = %+v, want globalSrv and projSrv", trusted.MCP)
	}
	if len(trusted.Skills) != 1 || trusted.Skills[0].Name != "proj-skill" {
		t.Fatalf("trusted Skills = %+v, want proj-skill", trusted.Skills)
	}
	if len(trusted.Prompts) != 1 || trusted.Prompts[0].Name != "proj-prompt" {
		t.Fatalf("trusted Prompts = %+v, want proj-prompt", trusted.Prompts)
	}
}

func TestANSIFooterDoesNotRenderTrustStatusToken(t *testing.T) {
	s, _, _ := openTestSession(t, 120, 40, `{"focused": true}`, nil)
	f := fe.Footer{
		Cwd:               "~/work",
		GitBranch:         "main",
		Model:             "claude-sonnet-5.5",
		ThinkingLevel:     "medium",
		ExtensionStatuses: []string{statusValProjectTrusted, "other-status"},
	}
	if err := s.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "ed", Index: 0, Node: fe.Editor{Text: "", Sendable: true}},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "footer", Index: 1, Node: f},
		},
	}); err != nil {
		t.Fatal(err)
	}
	frame := strings.Join(s.buildFrameLinesLocked(), "\n")
	if strings.Contains(frame, statusValProjectTrusted) || strings.Contains(frame, "pi-slate:trust") {
		t.Fatalf("ANSI frame leaked internal trust status token:\n%s", frame)
	}
	footerLines := strings.Join(s.renderHostFooterLocked(f, 120), "\n")
	if strings.Contains(footerLines, statusValProjectTrusted) || strings.Contains(footerLines, "pi-slate:trust") {
		t.Fatalf("ANSI host footer leaked internal trust status token:\n%s", footerLines)
	}
}
