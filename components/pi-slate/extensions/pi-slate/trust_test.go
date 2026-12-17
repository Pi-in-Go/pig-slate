package pislate

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Pi-in-Go/PiG/extensions/sdk"
)

// testTrustHost speaks the PiG extension protocol over net.Pipe so tests can
// drive Extension() end-to-end with a real sdk.Context answering
// isProjectTrusted (true/false) or an old host error.
type testTrustHost struct {
	t               *testing.T
	conn            net.Conn
	done            chan error
	trusted         bool
	oldHost         bool // rejects isProjectTrusted as unknown method
	eventHandlers   map[string]int
	statuses        map[string]string
	notifications   []string
	pendingCustomID string
	themeSets       []string // ui.setTheme requests, in order
	customOpened    int      // ui.custom overlays opened
}

func startTestTrustHost(t *testing.T, cwd string, trusted bool, oldHost bool) *testTrustHost {
	t.Helper()
	c1, c2 := net.Pipe()
	h := &testTrustHost{
		t:             t,
		conn:          c1,
		done:          make(chan error, 1),
		trusted:       trusted,
		oldHost:       oldHost,
		eventHandlers: make(map[string]int),
		statuses:      make(map[string]string),
	}

	go func() {
		h.done <- sdk.ServeFactory(c2, Extension)
	}()

	reg := h.readFrame()
	if reg["type"] != "register" {
		t.Fatalf("expected register frame, got %v", reg["type"])
	}
	if regObj, ok := reg["register"].(map[string]any); ok {
		if handlers, ok := regObj["handlers"].([]any); ok {
			for _, item := range handlers {
				if hm, ok := item.(map[string]any); ok {
					ev, _ := hm["event"].(string)
					if idNum, ok := hm["handler_id"].(float64); ok && ev != "" {
						h.eventHandlers[ev] = int(idNum)
					}
				}
			}
		}
	}
	h.writeFrame(map[string]any{
		"type": "ready",
		"ready": map[string]any{
			"cwd":   cwd,
			"mode":  "tui",
			"width": 100,
			"state": map[string]any{"hasUI": true, "frontend": true},
		},
	})
	return h
}

func (h *testTrustHost) close() {
	h.t.Helper()
	h.writeFrame(map[string]any{
		"type":     "shutdown",
		"shutdown": map[string]any{"reason": "test"},
	})
	select {
	case <-h.done:
	case <-time.After(5 * time.Second):
		_ = h.conn.Close()
		h.t.Fatalf("extension did not shut down cleanly")
	}
	_ = h.conn.Close()
}

func (h *testTrustHost) writeFrame(v map[string]any) {
	h.t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		h.t.Fatal(err)
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(raw)))
	if _, err := h.conn.Write(append(hdr[:], raw...)); err != nil {
		h.t.Fatal(err)
	}
}

func (h *testTrustHost) readFrame() map[string]any {
	h.t.Helper()
	var hdr [4]byte
	if _, err := io.ReadFull(h.conn, hdr[:]); err != nil {
		h.t.Fatalf("read frame header: %v", err)
	}
	size := binary.BigEndian.Uint32(hdr[:])
	buf := make([]byte, size)
	if _, err := io.ReadFull(h.conn, buf); err != nil {
		h.t.Fatalf("read frame body: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(buf, &m); err != nil {
		h.t.Fatalf("unmarshal frame: %v", err)
	}
	return m
}

func (h *testTrustHost) sendEvent(event string, data map[string]any) {
	h.t.Helper()
	handlerID, ok := h.eventHandlers[event]
	if !ok {
		h.t.Fatalf("no registered handler for event %q (have %v)", event, h.eventHandlers)
	}
	reqID := "ev-" + event
	h.writeFrame(map[string]any{
		"type": "request",
		"id":   reqID,
		"request": map[string]any{
			"method":     "event",
			"event":      event,
			"handler_id": handlerID,
			"args":       data,
		},
	})
	h.pumpUntilResponse(reqID)
}

func (h *testTrustHost) sendCommand(name, args string) {
	h.t.Helper()
	reqID := "cmd-" + name
	h.writeFrame(map[string]any{
		"type": "request",
		"id":   reqID,
		"request": map[string]any{
			"method": "command",
			"tool":   name,
			"args":   args,
		},
	})
	h.pumpUntilResponse(reqID)
}

func (h *testTrustHost) pumpUntilResponse(reqID string) {
	h.t.Helper()
	for {
		f := h.readFrame()
		switch f["type"] {
		case "notify":
			if n, ok := f["notify"].(map[string]any); ok {
				switch n["method"] {
				case "notify", "ui.notify":
					if args, ok := n["args"].(map[string]any); ok {
						if msg, ok := args["message"].(string); ok {
							h.notifications = append(h.notifications, msg)
						}
					}
				case "setStatus", "ui.setStatus":
					if args, ok := n["args"].(map[string]any); ok {
						if k, ok := args["key"].(string); ok {
							if v, exists := args["text"]; exists {
								h.statuses[k], _ = v.(string)
							} else {
								delete(h.statuses, k)
							}
						}
					}
				case "ui.custom.render":
					if args, ok := n["args"].(map[string]any); ok {
						if lines, ok := args["lines"].([]any); ok {
							for _, ln := range lines {
								if s, ok := ln.(string); ok {
									h.notifications = append(h.notifications, s)
								}
							}
						}
					}
					if h.pendingCustomID != "" {
						h.writeFrame(map[string]any{
							"type":        "call_result",
							"id":          h.pendingCustomID,
							"call_result": map[string]any{"result": map[string]any{"ok": true}},
						})
						h.pendingCustomID = ""
					}
				}
			}
		case "call":
			callID, _ := f["id"].(string)
			callObj, _ := f["call"].(map[string]any)
			method, _ := callObj["method"].(string)
			var result any = map[string]any{}
			var callErr map[string]any
			switch method {
			case "ui.notify":
				if args, ok := callObj["args"].(map[string]any); ok {
					if msg, ok := args["message"].(string); ok {
						h.notifications = append(h.notifications, msg)
					}
				}
			case "ui.setStatus":
				if args, ok := callObj["args"].(map[string]any); ok {
					if k, ok := args["key"].(string); ok {
						if v, exists := args["text"]; exists {
							h.statuses[k], _ = v.(string)
						} else {
							delete(h.statuses, k)
						}
					}
				}
			case "ui.setTheme":
				if args, ok := callObj["args"].(map[string]any); ok {
					if name, ok := args["theme"].(string); ok {
						h.themeSets = append(h.themeSets, name)
					}
				}
				result = map[string]any{"success": true}
			case "isProjectTrusted":
				if h.oldHost {
					callErr = map[string]any{"code": "unknown_method", "message": "unknown host method: isProjectTrusted"}
				} else {
					result = map[string]any{"trusted": h.trusted}
				}
			case "getCommands":
				result = map[string]any{"commands": []any{}}
			case "getMcpServers":
				result = map[string]any{"servers": []any{}}
			case "getAllTools":
				result = map[string]any{"tools": []any{}}
			case "getBranch":
				result = map[string]any{"entries": []any{}}
			case "getSessionId":
				result = map[string]any{"sessionId": "test-session"}
			case "getSessionName":
				result = map[string]any{"sessionName": nil}
			case "getModelInfo":
				result = map[string]any{"model": nil}
			case "getThinkingLevel":
				result = map[string]any{"level": "off"}
			case "getContextUsage":
				result = map[string]any{"usage": nil}
			case "getTheme":
				result = map[string]any{"theme": map[string]any{"name": "dark"}}
			case "ui.custom":
				h.customOpened++
				h.pendingCustomID = callID
				continue
			}
			cr := map[string]any{"result": result}
			if callErr != nil {
				cr = map[string]any{"error": callErr}
			}
			h.writeFrame(map[string]any{
				"type":        "call_result",
				"id":          callID,
				"call_result": cr,
			})
		case "response":
			if f["id"] == reqID {
				return
			}
		}
	}
}

func TestProjectTrustGatesProjectMCPConfigAndTrustStatus(t *testing.T) {
	makeRepo := func(t *testing.T) string {
		t.Helper()
		repo := t.TempDir()
		if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(repo, ".pi"), 0o755); err != nil {
			t.Fatal(err)
		}
		// Malformed project .pi/mcp.json triggers a diagnostics fallback only if
		// the extension actually attempts to read it.
		if err := os.WriteFile(filepath.Join(repo, ".pi", "mcp.json"), []byte("not-json"), 0o644); err != nil {
			t.Fatal(err)
		}
		return repo
	}

	cases := []struct {
		name         string
		hostTrusted  bool
		trustFileVal *bool // nil = undecided (no entry in trust.json)
		defaultTrust string
		oldHost      bool
		wantTrusted  bool
	}{
		{name: "trusted reads project .pi/mcp.json and publishes trust status", hostTrusted: true, trustFileVal: new(true), wantTrusted: true},
		{name: "defaultProjectTrust always reads project .pi/mcp.json", hostTrusted: true, defaultTrust: "always", wantTrusted: true},
		{name: "refused skips project .pi/mcp.json and clears trust status", hostTrusted: false, trustFileVal: new(false), wantTrusted: false},
		{name: "undecided skips project .pi/mcp.json even if host IsProjectTrusted is true", hostTrusted: true, trustFileVal: nil, wantTrusted: false},
		{name: "explicit false in trust.json overrides defaultProjectTrust always", hostTrusted: true, trustFileVal: new(false), defaultTrust: "always", wantTrusted: false},
		{name: "old host without isProjectTrusted is not trusted", hostTrusted: true, trustFileVal: new(true), oldHost: true, wantTrusted: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := makeRepo(t)
			home := t.TempDir()
			agentDir := filepath.Join(home, ".pig", "agent")
			if err := os.MkdirAll(agentDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if tc.trustFileVal != nil {
				rawTrust, err := json.Marshal(map[string]bool{repo: *tc.trustFileVal})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(agentDir, "trust.json"), rawTrust, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.defaultTrust != "" {
				rawSettings, err := json.Marshal(map[string]string{"defaultProjectTrust": tc.defaultTrust})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), rawSettings, 0o600); err != nil {
					t.Fatal(err)
				}
			}

			t.Setenv("HOME", home)
			t.Setenv("PIG_CODING_AGENT_DIR", "")
			t.Setenv("PI_CODING_AGENT_DIR", "")
			t.Setenv("PIG_EXT_HOST_INFO", "")

			customFrontendCheckMu.Lock()
			prevFE := customFrontendCheckFn
			customFrontendCheckFn = func(sdk.Context) bool { return true }
			customFrontendCheckMu.Unlock()
			t.Cleanup(func() {
				customFrontendCheckMu.Lock()
				customFrontendCheckFn = prevFE
				customFrontendCheckMu.Unlock()
			})

			h := startTestTrustHost(t, repo, tc.hostTrusted, tc.oldHost)
			defer h.close()

			h.sendEvent(sdk.EventSessionStart, map[string]any{})
			h.sendCommand("slate", "diagnostics")

			gotStatus := h.statuses[statusKeyProjectTrust]
			if tc.wantTrusted {
				if gotStatus != statusValProjectTrusted {
					t.Fatalf("status[%q] = %q, want %q", statusKeyProjectTrust, gotStatus, statusValProjectTrusted)
				}
			} else {
				if gotStatus != "" {
					t.Fatalf("status[%q] = %q, want empty when untrusted", statusKeyProjectTrust, gotStatus)
				}
			}

			diagText := strings.Join(h.notifications, "\n")
			sawProjectReadErr := strings.Contains(diagText, "MCP config unreadable")
			if tc.wantTrusted && !sawProjectReadErr {
				t.Fatalf("trusted project should have read malformed .pi/mcp.json; diagnostics=%q", diagText)
			}
			if !tc.wantTrusted && sawProjectReadErr {
				t.Fatalf("untrusted/undecided project must not read .pi/mcp.json; diagnostics=%q", diagText)
			}
		})
	}
}

func TestPublishTrustStatusSkippedOutsideCustomFrontend(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mode     string
		hasUI    bool
		frontend bool
	}{
		{name: "rpc mode emits no setStatus", mode: "rpc", hasUI: true, frontend: false},
		{name: "print mode emits no setStatus", mode: "print", hasUI: false, frontend: false},
		{name: "json mode emits no setStatus", mode: "json", hasUI: false, frontend: false},
		{name: "headless TUI without UI emits no setStatus", mode: "tui", hasUI: false, frontend: false},
		{name: "stock TUI without custom frontend emits no setStatus", mode: "tui", hasUI: true, frontend: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			home := t.TempDir()
			agentDir := filepath.Join(home, ".pig", "agent")
			if err := os.MkdirAll(agentDir, 0o755); err != nil {
				t.Fatal(err)
			}
			rawTrust, _ := json.Marshal(map[string]bool{repo: true})
			if err := os.WriteFile(filepath.Join(agentDir, "trust.json"), rawTrust, 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			t.Setenv("PIG_CODING_AGENT_DIR", "")
			t.Setenv("PI_CODING_AGENT_DIR", "")
			t.Setenv("PIG_EXT_HOST_INFO", "")

			c1, c2 := net.Pipe()
			h := &testTrustHost{
				t:             t,
				conn:          c1,
				done:          make(chan error, 1),
				trusted:       true,
				eventHandlers: make(map[string]int),
				statuses:      make(map[string]string),
			}
			go func() { h.done <- sdk.ServeFactory(c2, Extension) }()
			reg := h.readFrame()
			if regObj, ok := reg["register"].(map[string]any); ok {
				if handlers, ok := regObj["handlers"].([]any); ok {
					for _, item := range handlers {
						if hm, ok := item.(map[string]any); ok {
							ev, _ := hm["event"].(string)
							if idNum, ok := hm["handler_id"].(float64); ok && ev != "" {
								h.eventHandlers[ev] = int(idNum)
							}
						}
					}
				}
			}
			h.writeFrame(map[string]any{
				"type": "ready",
				"ready": map[string]any{
					"cwd":   repo,
					"mode":  tc.mode,
					"width": 100,
					"state": map[string]any{"hasUI": tc.hasUI, "frontend": tc.frontend},
				},
			})
			defer h.close()

			h.sendEvent(sdk.EventSessionStart, map[string]any{})
			if _, exists := h.statuses[statusKeyProjectTrust]; exists {
				t.Fatalf("mode=%s hasUI=%v frontend=%v unexpectedly published %q status", tc.mode, tc.hasUI, tc.frontend, statusKeyProjectTrust)
			}
		})
	}
}
