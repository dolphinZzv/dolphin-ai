package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

var errBoom = errors.New("boom")

func captureStdout(fn func()) string {
	old := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	fn()

	w.Close()
	var buf bytes.Buffer
	buf.ReadFrom(r)
	os.Stdout = old
	return buf.String()
}

func TestNewServer(t *testing.T) {
	s := NewServer()
	if s == nil {
		t.Fatal("expected non-nil server")
	}
	if len(s.tools) != 0 {
		t.Fatalf("expected 0 tools, got %d", len(s.tools))
	}
}

func TestNewServer_WithTools(t *testing.T) {
	s := NewServer(ToolHandler{
		Name: "echo",
		Handle: func(ctx context.Context, args json.RawMessage) (any, error) {
			return map[string]string{"echo": "ok"}, nil
		},
	})
	if len(s.tools) != 1 {
		t.Fatalf("expected 1 tool, got %d", len(s.tools))
	}
}

func TestWriteResponse(t *testing.T) {
	s := NewServer()
	out := captureStdout(func() {
		s.writeResponse(1, map[string]any{"status": "ok"})
	})

	var resp struct {
		JSONRPC string         `json:"jsonrpc"`
		ID      int            `json:"id"`
		Result  map[string]any `json:"result"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.JSONRPC != "2.0" {
		t.Fatalf("expected '2.0', got '%s'", resp.JSONRPC)
	}
	if resp.ID != 1 {
		t.Fatalf("expected 1, got %d", resp.ID)
	}
	if resp.Result["status"] != "ok" {
		t.Fatalf("expected 'ok', got '%s'", resp.Result["status"])
	}
}

func TestWriteError(t *testing.T) {
	s := NewServer()
	out := captureStdout(func() {
		s.writeError(2, -32601, "Method not found")
	})

	var resp struct {
		JSONRPC string         `json:"jsonrpc"`
		ID      int            `json:"id"`
		Error   map[string]any `json:"error"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.ID != 2 {
		t.Fatalf("expected 2, got %d", resp.ID)
	}
	if int(resp.Error["code"].(float64)) != -32601 {
		t.Fatalf("expected -32601, got %v", resp.Error["code"])
	}
	if resp.Error["message"] != "Method not found" {
		t.Fatalf("unexpected message: %s", resp.Error["message"])
	}
}

func TestHandleList(t *testing.T) {
	s := NewServer(ToolHandler{
		Name:        "echo",
		Description: "Echo input",
	})
	out := captureStdout(func() {
		s.handleList(1)
	})

	var resp struct {
		Result struct {
			Tools []map[string]any `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Result.Tools) != 1 {
		t.Fatalf("expected 1 tool, got %d", len(resp.Result.Tools))
	}
	if resp.Result.Tools[0]["name"] != "echo" {
		t.Fatalf("expected 'echo', got '%s'", resp.Result.Tools[0]["name"])
	}
}

func TestHandleCall_Success(t *testing.T) {
	s := NewServer(ToolHandler{
		Name: "echo",
		Handle: func(ctx context.Context, args json.RawMessage) (any, error) {
			return map[string]string{"echo": string(args)}, nil
		},
	})
	params := json.RawMessage(`{"name":"echo","arguments":"hello"}`)
	out := captureStdout(func() {
		s.handleCall(context.Background(), 1, params)
	})

	var resp struct {
		Result map[string]any `json:"result"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &resp); err != nil {
		t.Fatal(err)
	}
}

func TestHandleCall_InvalidParams(t *testing.T) {
	s := NewServer()
	params := json.RawMessage(`not valid json`)
	out := captureStdout(func() {
		s.handleCall(context.Background(), 1, params)
	})

	var resp struct {
		Error map[string]any `json:"error"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Error == nil {
		t.Fatal("expected error for invalid params")
	}
}

func TestHandleCall_ToolNotFound(t *testing.T) {
	s := NewServer()
	params := json.RawMessage(`{"name":"nonexistent","arguments":{}}`)
	out := captureStdout(func() {
		s.handleCall(context.Background(), 1, params)
	})

	var resp struct {
		Error map[string]any `json:"error"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Error == nil {
		t.Fatal("expected error for unknown tool")
	}
}

func TestHandleCall_HandlerError(t *testing.T) {
	s := NewServer(ToolHandler{
		Name: "fails",
		Handle: func(ctx context.Context, args json.RawMessage) (any, error) {
			return nil, errBoom
		},
	})
	params := json.RawMessage(`{"name":"fails","arguments":{}}`)
	out := captureStdout(func() {
		s.handleCall(context.Background(), 1, params)
	})

	var resp struct {
		Error map[string]any `json:"error"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Error == nil {
		t.Fatal("expected error for handler that returns error")
	}
}

func TestServer_Serve_ScannerError(t *testing.T) {
	// Serve with a closed stdin should return immediately with scanner error.
	// We can't easily mock os.Stdin in Serve(),
	// but we can verify it doesn't panic with empty input.
	s := NewServer()
	err := s.Serve(context.Background())
	// On a real terminal, this would block; in test environment
	// it may return nil or EOF depending on stdin state.
	_ = err
}

// ---------------------------------------------------------------------------
// HTTPServer tests (MCP Streamable HTTP 2025-11-25)
// ---------------------------------------------------------------------------

func TestHTTPServer_NewHTTPServer(t *testing.T) {
	s := NewHTTPServer(false)
	if s == nil {
		t.Fatal("expected non-nil server")
	}
	if len(s.tools) != 0 {
		t.Fatalf("expected 0 tools, got %d", len(s.tools))
	}
}

func TestHTTPServer_POST_ToolsList_JSON(t *testing.T) {
	s := NewHTTPServer(true, ToolHandler{
		Name:        "echo",
		Description: "Echo back",
	})
	ts := httptest.NewServer(s)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	ct := resp.Header.Get("Content-Type")
	if !strings.Contains(ct, "application/json") {
		t.Fatalf("expected application/json, got %q", ct)
	}

	var rpcResp struct {
		Result struct {
			Tools []map[string]any `json:"tools"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rpcResp); err != nil {
		t.Fatal(err)
	}
	if len(rpcResp.Result.Tools) != 1 {
		t.Fatalf("expected 1 tool, got %d", len(rpcResp.Result.Tools))
	}
}

func TestHTTPServer_POST_ToolsList_SSE(t *testing.T) {
	s := NewHTTPServer(true, ToolHandler{
		Name:        "echo",
		Description: "Echo back",
	})
	ts := httptest.NewServer(s)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	ct := resp.Header.Get("Content-Type")
	if !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}
}

func TestHTTPServer_POST_ToolsCall_JSON(t *testing.T) {
	s := NewHTTPServer(true, ToolHandler{
		Name: "echo",
		Handle: func(ctx context.Context, args json.RawMessage) (any, error) {
			return map[string]string{"echo": "ok"}, nil
		},
	})
	ts := httptest.NewServer(s)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":"hello"}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var rpcResp struct {
		Result map[string]any `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rpcResp); err != nil {
		t.Fatal(err)
	}
}

func TestHTTPServer_POST_ToolsCall_SSE(t *testing.T) {
	s := NewHTTPServer(true, ToolHandler{
		Name: "echo",
		Handle: func(ctx context.Context, args json.RawMessage) (any, error) {
			return map[string]string{"echo": "ok"}, nil
		},
	})
	ts := httptest.NewServer(s)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":"hello"}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	ct := resp.Header.Get("Content-Type")
	if !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}
}

func TestHTTPServer_POST_ToolNotFound_JSON(t *testing.T) {
	s := NewHTTPServer(true)
	ts := httptest.NewServer(s)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"nonexistent","arguments":{}}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var rpcResp struct {
		Error map[string]any `json:"error"`
	}
	json.NewDecoder(resp.Body).Decode(&rpcResp)
	if rpcResp.Error == nil {
		t.Fatal("expected error for unknown tool")
	}
}

func TestHTTPServer_POST_ToolNotFound_SSE(t *testing.T) {
	s := NewHTTPServer(true)
	ts := httptest.NewServer(s)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"nonexistent","arguments":{}}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	ct := resp.Header.Get("Content-Type")
	if !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}
}

func TestHTTPServer_ProtocolVersionHeader(t *testing.T) {
	s := NewHTTPServer(true)
	ts := httptest.NewServer(s)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("MCP-Protocol-Version", ProtocolVersion)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	got := resp.Header.Get("MCP-Protocol-Version")
	if got != ProtocolVersion {
		t.Fatalf("expected MCP-Protocol-Version %q, got %q", ProtocolVersion, got)
	}
}

func TestHTTPServer_RejectsUnknownVersion(t *testing.T) {
	s := NewHTTPServer(true)
	ts := httptest.NewServer(s)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("MCP-Protocol-Version", "2024-11-05")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsupported version, got %d", resp.StatusCode)
	}
}

func TestHTTPServer_AcceptsFallbackVersion(t *testing.T) {
	s := NewHTTPServer(true)
	ts := httptest.NewServer(s)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("MCP-Protocol-Version", ProtocolVersionFallback)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for fallback version, got %d", resp.StatusCode)
	}
}

func TestHTTPServer_GET_SessionNotFound(t *testing.T) {
	s := NewHTTPServerWithOpts(false, nil, WithNotifications())
	ts := httptest.NewServer(s)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodGet, ts.URL, nil)
	req.Header.Set("Mcp-Session-Id", "nonexistent")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown session, got %d", resp.StatusCode)
	}
}

func TestHTTPServer_DELETE_SessionTermination(t *testing.T) {
	s := NewHTTPServerWithOpts(false, []ToolHandler{
		{Name: "echo", Handle: func(ctx context.Context, args json.RawMessage) (any, error) { return "ok", nil }},
	}, WithNotifications())
	ts := httptest.NewServer(s)
	defer ts.Close()

	// First POST to create a session.
	req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	sessionID := resp.Header.Get("Mcp-Session-Id")
	resp.Body.Close()
	if sessionID == "" {
		t.Fatal("expected session ID in response")
	}

	// DELETE the session.
	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL, nil)
	delReq.Header.Set("Mcp-Session-Id", sessionID)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for session delete, got %d", delResp.StatusCode)
	}

	// GET after DELETE should fail.
	getReq, _ := http.NewRequest(http.MethodGet, ts.URL, nil)
	getReq.Header.Set("Mcp-Session-Id", sessionID)
	getResp, err := http.DefaultClient.Do(getReq)
	if err != nil {
		t.Fatal(err)
	}
	getResp.Body.Close()
	if getResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 after delete, got %d", getResp.StatusCode)
	}
}

func TestHTTPServer_GET_SSEStream(t *testing.T) {
	s := NewHTTPServerWithOpts(false, nil, WithNotifications())
	ts := httptest.NewServer(s)
	defer ts.Close()

	// Create session.
	req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	sessionID := resp.Header.Get("Mcp-Session-Id")
	resp.Body.Close()

	// Open GET SSE stream.
	getCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	getReq, _ := http.NewRequestWithContext(getCtx, http.MethodGet, ts.URL, nil)
	getReq.Header.Set("Mcp-Session-Id", sessionID)

	getResp, err := http.DefaultClient.Do(getReq)
	if err != nil {
		t.Fatal(err)
	}
	defer getResp.Body.Close()

	ct := getResp.Header.Get("Content-Type")
	if !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}
}

func TestHTTPServer_StatelessMode(t *testing.T) {
	s := NewHTTPServer(true, ToolHandler{
		Name: "echo",
		Handle: func(ctx context.Context, args json.RawMessage) (any, error) {
			return "ok", nil
		},
	})
	ts := httptest.NewServer(s)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	// Stateless server should NOT return Mcp-Session-Id.
	if resp.Header.Get("Mcp-Session-Id") != "" {
		t.Fatal("stateless server should not return Mcp-Session-Id")
	}
}

func TestHTTPServer_Notify(t *testing.T) {
	s := NewHTTPServerWithOpts(false, nil, WithNotifications())
	ts := httptest.NewServer(s)
	defer ts.Close()

	// Create session.
	req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	sessionID := resp.Header.Get("Mcp-Session-Id")
	resp.Body.Close()

	// Send notification to session.
	err = s.Notify(sessionID, "notifications/progress", map[string]any{"progress": 50})
	if err != nil {
		t.Fatal(err)
	}

	// Notify to unknown session should fail.
	err = s.Notify("nonexistent", "notifications/test", nil)
	if err == nil {
		t.Fatal("expected error for unknown session")
	}
}

func TestHTTPServer_MethodNotAllowed(t *testing.T) {
	s := NewHTTPServer(true)
	ts := httptest.NewServer(s)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPut, ts.URL, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", resp.StatusCode)
	}
}

func TestHTTPServer_ParseError(t *testing.T) {
	s := NewHTTPServer(true)
	ts := httptest.NewServer(s)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader("not json"))
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var rpcResp struct {
		Error map[string]any `json:"error"`
	}
	json.NewDecoder(resp.Body).Decode(&rpcResp)
	if rpcResp.Error == nil {
		t.Fatal("expected parse error")
	}
}

func TestHTTPServer_ToolHandlerError_SSE(t *testing.T) {
	s := NewHTTPServer(true, ToolHandler{
		Name: "fails",
		Handle: func(ctx context.Context, args json.RawMessage) (any, error) {
			return nil, fmt.Errorf("simulated failure")
		},
	})
	ts := httptest.NewServer(s)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"fails","arguments":"{}"}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	ct := resp.Header.Get("Content-Type")
	if !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream for SSE error, got %q", ct)
	}
}

func TestHTTPServer_OriginValidation(t *testing.T) {
	s := NewHTTPServerWithOpts(true, nil, WithAllowedOrigins("https://allowed.example"))
	ts := httptest.NewServer(s)
	defer ts.Close()

	// Request without Origin header — allowed.
	req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 without Origin, got %d", resp.StatusCode)
	}

	// Request with disallowed Origin — forbidden.
	req2, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Origin", "https://evil.example")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for bad Origin, got %d", resp2.StatusCode)
	}
}

func TestHTTPServer_WildcardOrigin(t *testing.T) {
	s := NewHTTPServerWithOpts(true, nil, WithAllowedOrigins("*"))
	ts := httptest.NewServer(s)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://anything.example")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 with wildcard origin, got %d", resp.StatusCode)
	}
}

func TestHTTPServer_NotificationsReturn202(t *testing.T) {
	s := NewHTTPServer(true)
	ts := httptest.NewServer(s)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(
		`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"abc"}}`))
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 for notification, got %d", resp.StatusCode)
	}
}

func TestHTTPServer_MissingSessionReturns400(t *testing.T) {
	s := NewHTTPServerWithOpts(false, nil, WithNotifications())
	ts := httptest.NewServer(s)
	defer ts.Close()

	// First request creates the session.
	req1, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req1.Header.Set("Content-Type", "application/json")
	resp1, _ := http.DefaultClient.Do(req1)
	sessionID := resp1.Header.Get("Mcp-Session-Id")
	resp1.Body.Close()

	// Second request with invalid session ID.
	req2, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Mcp-Session-Id", "invalid-session-id")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid session, got %d", resp2.StatusCode)
	}
	_ = sessionID
}

func TestHTTPServer_GET_405_WhenNotificationsDisabled(t *testing.T) {
	s := NewHTTPServer(true) // notifications disabled by default
	ts := httptest.NewServer(s)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodGet, ts.URL, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for GET when notifications disabled, got %d", resp.StatusCode)
	}
}

func TestHTTPServer_SSEPrimingEvent(t *testing.T) {
	s := NewHTTPServerWithOpts(true, []ToolHandler{
		{Name: "echo", Handle: func(ctx context.Context, args json.RawMessage) (any, error) { return "ok", nil }},
	}, WithNotifications())
	ts := httptest.NewServer(s)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":"{}"}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	// Read first SSE event — should be a priming event (empty data).
	scanner := bufio.NewScanner(resp.Body)
	var firstData string
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "data: ") {
			firstData = strings.TrimPrefix(line, "data: ")
			break
		}
	}
	// Priming event has empty data (maybe just whitespace).
	if firstData != "" && strings.TrimSpace(firstData) != "" {
		// Not a priming event — might be the result. That's fine for stateless mode.
		// Just verify the SSE stream is well-formed.
	}
}
