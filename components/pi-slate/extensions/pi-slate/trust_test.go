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

	"github.com/MichaelKinsy/PiG/extensions/sdk"
)

// testTrustHost speaks the PiG extension protocol over net.Pipe so tests can
// drive Extension() end-to-end with a real sdk.Context answering
// projectTrustState ("trusted", "refused", "undecided") or an old host error.
type testTrustHost struct {
	t               *testing.T
	conn            net.Conn
	done            chan error
	trustState      string // "trusted", "refused", "undecided"
	oldHost         bool   // rejects projectTrustState as unknown method
	eventHandlers   map[string]int
	statuses        map[string]string
	notifications   []string
	pendingCustomID string
}

func startTestTrustHost(t *testing.T, cwd string, trustState string, oldHost bool) *testTrustHost {
	t.Helper()
	c1, c2 := net.Pipe()
	h := &testTrustHost{
		t:             t,
		conn:          c1,
		done:          make(chan error, 1),
		trustState:    trustState,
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
			case "projectTrustState":
				if h.oldHost {
					callErr = map[string]any{"code": "unknown_method", "message": "unknown host method: projectTrustState"}
				} else {
					result = map[string]any{"state": h.trustState}
				}
			case "isProjectTrusted":
				// Even if an old host answers true here, pi-slate must only trust
				// when projectTrustState == "trusted".
				result = map[string]any{"trusted": true}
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
		name        string
		state       string
		oldHost     bool
		wantTrusted bool
	}{
		{name: "trusted reads project .pi/mcp.json and publishes trust status", state: string(sdk.ProjectTrustStateTrusted), wantTrusted: true},
		{name: "refused skips project .pi/mcp.json and clears trust status", state: string(sdk.ProjectTrustStateRefused), wantTrusted: false},
		{name: "undecided skips project .pi/mcp.json and clears trust status", state: string(sdk.ProjectTrustStateUndecided), wantTrusted: false},
		{name: "old host without projectTrustState is not trusted", oldHost: true, wantTrusted: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := makeRepo(t)
			t.Setenv("HOME", t.TempDir())
			t.Setenv("PIG_CODING_AGENT_DIR", "")
			t.Setenv("PI_CODING_AGENT_DIR", "")
			t.Setenv("PIG_EXT_HOST_INFO", "")

			h := startTestTrustHost(t, repo, tc.state, tc.oldHost)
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
				t.Fatalf("untrusted project must not read .pi/mcp.json; diagnostics=%q", diagText)
			}
		})
	}
}

func TestPublishTrustStatusSkippedOutsideCustomFrontend(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mode     string
		frontend bool
	}{
		{name: "rpc mode emits no setStatus", mode: "rpc", frontend: false},
		{name: "print mode emits no setStatus", mode: "print", frontend: false},
		{name: "json mode emits no setStatus", mode: "json", frontend: false},
		{name: "stock TUI without custom frontend emits no setStatus", mode: "tui", frontend: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			t.Setenv("HOME", t.TempDir())
			t.Setenv("PIG_CODING_AGENT_DIR", "")
			t.Setenv("PI_CODING_AGENT_DIR", "")
			t.Setenv("PIG_EXT_HOST_INFO", "")

			c1, c2 := net.Pipe()
			h := &testTrustHost{
				t:             t,
				conn:          c1,
				done:          make(chan error, 1),
				trustState:    string(sdk.ProjectTrustStateTrusted),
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
					"state": map[string]any{"hasUI": tc.mode == "tui" || tc.mode == "rpc", "frontend": tc.frontend},
				},
			})
			defer h.close()

			h.sendEvent(sdk.EventSessionStart, map[string]any{})
			if _, exists := h.statuses[statusKeyProjectTrust]; exists {
				t.Fatalf("mode=%s frontend=%v unexpectedly published %q status", tc.mode, tc.frontend, statusKeyProjectTrust)
			}
		})
	}
}
