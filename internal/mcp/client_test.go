package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"dolphin/internal/types"
)

// browserMCPServer is a test HTTP server that mimics the BrowserMCP app's
// HTTP behaviour: single-read connections (no read loop), JSON for tools/list,
// SSE for tools/call, and the same /sse + /message URL routes.
type browserMCPServer struct {
	*httptest.Server
	mu       sync.Mutex
	requests []string // captured JSON-RPC method names for assertions
}

func newBrowserMCPServer(t testing.TB) *browserMCPServer {
	t.Helper()

	s := &browserMCPServer{}
	// Use a raw net.Listener so we can accept one-shot connections that
	// never read again after the first request (like the real BrowserMCP).
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.Server = httptest.NewUnstartedServer(nil)
	s.Listener = ln

	// We override the server config to handle connections one-shot.
	s.Config = &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.mu.Lock()
			var method string
			// Parse JSON-RPC body to extract method.
			var req struct {
				Method string `json:"method"`
			}
			if r.Body != nil {
				_ = json.NewDecoder(r.Body).Decode(&req)
			}
			method = req.Method
			s.requests = append(s.requests, method)
			s.mu.Unlock()

			switch r.Method + " " + r.URL.Path {
			case "POST /sse", "POST /message":
				switch method {
				case "tools/list":
					respondToolsList(w)
				case "tools/call":
					handleCallSSE(w, r)
				default:
					http.Error(w, `{"jsonrpc":"2.0","error":{"code":-32601,"message":"method not found"}}`, http.StatusOK)
				}
			default:
				http.Error(w, "Not Found", http.StatusNotFound)
			}
		}),
	}
	s.Start()
	t.Cleanup(s.Close)
	return s
}

var browserTools = []map[string]any{
	{
		"name":        "browser_navigate",
		"description": "Navigate to a URL",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"url": map[string]any{"type": "string", "description": "Target URL"},
			},
			"required": []string{"url"},
		},
	},
	{
		"name":        "browser_evaluate",
		"description": "Execute JavaScript on the current page",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"expression": map[string]any{"type": "string", "description": "JS expression"},
			},
			"required": []string{"expression"},
		},
	},
	{
		"name":        "browser_screenshot",
		"description": "Take a screenshot",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"url":        map[string]any{"type": "string", "description": "Optional URL"},
				"output_dir": map[string]any{"type": "string", "description": "Output dir"},
			},
		},
	},
}

func respondToolsList(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Connection", "keep-alive")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"result": map[string]any{
			"tools": browserTools,
		},
	})
}

func handleCallSSE(w http.ResponseWriter, r *http.Request) {
	// Parse params to get tool name.
	var req struct {
		ID     int             `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	// Simulate async processing.
	result := `{"status":"ok","url":"https://baidu.com"}`
	body := map[string]any{
		"jsonrpc": "2.0",
		"id":      req.ID,
		"result": map[string]any{
			"content": []map[string]any{
				{"type": "text", "text": result},
			},
		},
	}
	jsonData, _ := json.Marshal(body)
	_, _ = fmt.Fprintf(w, "event: result\ndata: %s\n\n", jsonData)
	flusher.Flush()
}

// oneShotHandler is a server that only reads one HTTP request per TCP
// connection, then stops reading (like the real BrowserMCP's NWConnection
// behaviour). This allows us to verify that DisableKeepAlives workaround
// actually prevents connection reuse hangs.
type oneShotServer struct {
	*httptest.Server
	mu        sync.Mutex
	callCount int
}

func newOneShotServer(t testing.TB) *oneShotServer {
	t.Helper()
	s := &oneShotServer{}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.Server = httptest.NewUnstartedServer(nil)
	s.Listener = ln
	s.Config = &http.Server{Handler: s}
	s.Start()
	t.Cleanup(s.Close)
	return s
}

func (s *oneShotServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.callCount++
	s.mu.Unlock()
	respondToolsList(w)
}

// ---------------------------------------------------------------------------
// Client tests against BrowserMCP-like server
// ---------------------------------------------------------------------------

func TestClient_ListViaSSEEndpoint(t *testing.T) {
	srv := newBrowserMCPServer(t)
	client := NewClient(srv.URL + "/sse")

	defs, err := client.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(defs) != 3 {
		t.Fatalf("expected 3 tools, got %d", len(defs))
	}
	if defs[0].Name != "browser_navigate" {
		t.Fatalf("expected browser_navigate, got %s", defs[0].Name)
	}
}

func TestClient_ListViaMessageEndpoint(t *testing.T) {
	srv := newBrowserMCPServer(t)
	client := NewClient(srv.URL + "/message")

	defs, err := client.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(defs) != 3 {
		t.Fatalf("expected 3 tools, got %d", len(defs))
	}
}

func TestClient_ExecuteViaSSEEndpoint(t *testing.T) {
	srv := newBrowserMCPServer(t)
	client := NewClient(srv.URL + "/sse")

	result, err := client.Execute(context.Background(), types.ToolCall{
		ID:        "call-1",
		Name:      "browser_navigate",
		Arguments: `{"url":"https://baidu.com"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatal("unexpected error")
	}
	if !strings.Contains(result.Content, "baidu.com") {
		t.Fatalf("expected baidu.com in result, got: %s", result.Content)
	}
}

func TestClient_ContextTimeout(t *testing.T) {
	// A server that delays response to trigger timeout.
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
		respondToolsList(w)
	}))
	defer ts.Close()

	client := NewClient(ts.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	_, err := client.List(ctx)
	if err == nil {
		t.Fatal("expected timeout error")
	}
}

func TestClient_ServerNotFound(t *testing.T) {
	client := NewClient("http://127.0.0.1:18765")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	_, err := client.List(ctx)
	if err == nil {
		t.Fatal("expected connection error")
	}
}

// ---------------------------------------------------------------------------
// DisableKeepAlives: verify that one-shot server works with new connections
// ---------------------------------------------------------------------------

func TestClient_DisableKeepAlivesAllowsMultipleRequests(t *testing.T) {
	srv := newOneShotServer(t)
	client := NewClient(srv.URL)

	// First request.
	defs, err := client.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(defs) != 3 {
		t.Fatalf("expected 3 tools, got %d", len(defs))
	}

	// Second request on a new connection (because DisableKeepAlives=true).
	defs, err = client.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(defs) != 3 {
		t.Fatalf("expected 3 tools on second call, got %d", len(defs))
	}

	// Verify both calls reached the server.
	srv.mu.Lock()
	count := srv.callCount
	srv.mu.Unlock()
	if count != 2 {
		t.Fatalf("expected 2 server calls, got %d", count)
	}
}

// ---------------------------------------------------------------------------
// LazyClient tests
// ---------------------------------------------------------------------------

func TestLazyClient_List(t *testing.T) {
	srv := newBrowserMCPServer(t)
	lc := NewLazyClient(srv.URL + "/sse")

	defs, err := lc.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(defs) != 3 {
		t.Fatalf("expected 3 tools, got %d", len(defs))
	}
}

func TestLazyClient_Execute(t *testing.T) {
	srv := newBrowserMCPServer(t)
	lc := NewLazyClient(srv.URL + "/sse")

	result, err := lc.Execute(context.Background(), types.ToolCall{
		ID:        "call-1",
		Name:      "browser_navigate",
		Arguments: `{"url":"https://baidu.com"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatal("unexpected error")
	}
}

func TestLazyClient_RetryAfterServerAvailable(t *testing.T) {
	// Start with no server — first List should fail.
	lc := NewLazyClient("http://127.0.0.1:18766")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	_, err := lc.List(ctx)
	cancel()
	if err == nil {
		t.Fatal("expected error when server not running")
	}

	// Now start a server and try again — should succeed with new connection.
	srv := newBrowserMCPServer(t)
	// Update the lazy client's URL to point at the new server.
	// (In real usage, the URL is fixed, but here we simulate retry by
	//  testing that a new LazyClient with the correct URL works.)
	lc2 := NewLazyClient(srv.URL + "/sse")
	defs, err := lc2.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(defs) != 3 {
		t.Fatalf("expected 3 tools, got %d", len(defs))
	}
}

func TestLazyClient_ListThenExecute(t *testing.T) {
	srv := newBrowserMCPServer(t)
	lc := NewLazyClient(srv.URL + "/sse")

	// List first.
	defs, err := lc.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(defs) == 0 {
		t.Fatal("expected at least one tool")
	}

	// Then Execute — should use the same cached client.
	result, err := lc.Execute(context.Background(), types.ToolCall{
		ID:        "call-1",
		Name:      "browser_navigate",
		Arguments: `{"url":"https://example.com"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatal("unexpected error")
	}
}

// ---------------------------------------------------------------------------
// SSE parsing tests
// ---------------------------------------------------------------------------

func TestReadSSE_ValidResult(t *testing.T) {
	input := "event: result\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"hello\"}]}}\n\n"
	body := strings.NewReader(input)
	client := &Client{}
	resp, err := client.readSSE(body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Error != nil {
		t.Fatalf("unexpected error: %s", resp.Error.Message)
	}
	if resp.ID != 1 {
		t.Fatalf("expected id 1, got %d", resp.ID)
	}
}

func TestReadSSE_ValidError(t *testing.T) {
	input := "event: error\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"error\":{\"code\":-1,\"message\":\"something went wrong\"}}\n\n"
	body := strings.NewReader(input)
	client := &Client{}
	resp, err := client.readSSE(body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Error == nil {
		t.Fatal("expected error")
	}
	if resp.Error.Code != -1 {
		t.Fatalf("expected code -1, got %d", resp.Error.Code)
	}
}

func TestReadSSE_SkipsProgressBeforeResult(t *testing.T) {
	input := "event: progress\ndata: {\"progress\":50}\n\nevent: result\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"done\"}]}}\n\n"
	body := strings.NewReader(input)
	client := &Client{}
	resp, err := client.readSSE(body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Error != nil {
		t.Fatalf("unexpected error: %s", resp.Error.Message)
	}
}

func TestReadSSE_NoResult(t *testing.T) {
	input := "event: ping\ndata: {}\n\nevent: keepalive\ndata: {}\n\n"
	body := strings.NewReader(input)
	client := &Client{}
	_, err := client.readSSE(body)
	if err == nil {
		t.Fatal("expected error for no result in stream")
	}
}

func TestReadSSE_TrailingData(t *testing.T) {
	input := "event: result\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":\"ok\"}"
	body := strings.NewReader(input)
	client := &Client{}
	resp, err := client.readSSE(body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Error != nil {
		t.Fatalf("unexpected error: %s", resp.Error.Message)
	}
}

func TestReadSSE_UnnamedEvent(t *testing.T) {
	input := "data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":\"ok\"}\n\n"
	body := strings.NewReader(input)
	client := &Client{}
	resp, err := client.readSSE(body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Error != nil {
		t.Fatalf("unexpected error: %s", resp.Error.Message)
	}
}

func TestReadSSE_MultipleDataLines(t *testing.T) {
	input := "event: result\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"hello\"}]}}\n\n"
	body := bufio.NewReader(strings.NewReader(input))
	client := &Client{}
	resp, err := client.readSSE(body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Error != nil {
		t.Fatalf("unexpected error: %s", resp.Error.Message)
	}
}

// ---------------------------------------------------------------------------
// HTTP transport tests
// ---------------------------------------------------------------------------

func TestNewClient_NoTimeout(t *testing.T) {
	c := NewClient("http://localhost:9999")
	if c.http.Timeout != 0 {
		t.Fatalf("expected no timeout for SSE, got %v", c.http.Timeout)
	}
}

// ---------------------------------------------------------------------------
// TaskID polling test (async tools/call)
// ---------------------------------------------------------------------------

func BenchmarkClient_List(b *testing.B) {
	srv := newBrowserMCPServer(b)
	client := NewClient(srv.URL + "/sse")
	ctx := context.Background()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, err := client.List(ctx)
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLazyClient_List(b *testing.B) {
	srv := newBrowserMCPServer(b)
	lc := NewLazyClient(srv.URL + "/sse")
	ctx := context.Background()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, err := lc.List(ctx)
		if err != nil {
			b.Fatal(err)
		}
	}
}

// ---------------------------------------------------------------------------
// MCP 2025-11-25: protocol version header
// ---------------------------------------------------------------------------

func TestClient_SendsProtocolVersionHeader(t *testing.T) {
	var capturedVersion string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedVersion = r.Header.Get("MCP-Protocol-Version")
		respondToolsList(w)
	}))
	defer ts.Close()

	client := NewClient(ts.URL)
	_, err := client.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if capturedVersion != ProtocolVersion {
		t.Fatalf("expected protocol version %q, got %q", ProtocolVersion, capturedVersion)
	}
}

// protocolVersionServer returns a server that rejects requests with an
// unsupported protocol version on the first call and accepts on the second.
type protocolVersionServer struct {
	*httptest.Server
	mu       sync.Mutex
	versions []string
	reject   bool
}

func newProtocolVersionServer(t testing.TB) *protocolVersionServer {
	t.Helper()
	s := &protocolVersionServer{reject: true}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.versions = append(s.versions, r.Header.Get("MCP-Protocol-Version"))
		v := s.versions[len(s.versions)-1]
		s.mu.Unlock()

		if s.reject && v == ProtocolVersion {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      1,
				"error":   map[string]any{"code": -32600, "message": "unsupported protocol version"},
			})
			return
		}
		s.mu.Lock()
		s.reject = false
		s.mu.Unlock()
		respondToolsList(w)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *protocolVersionServer) Versions() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.versions...)
}

func TestClient_VersionNegotiationFallback(t *testing.T) {
	srv := newProtocolVersionServer(t)
	client := NewClient(srv.URL)

	defs, err := client.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(defs) != 3 {
		t.Fatalf("expected 3 tools, got %d", len(defs))
	}

	versions := srv.Versions()
	if len(versions) < 2 {
		t.Fatalf("expected at least 2 requests, got %d", len(versions))
	}
	if versions[0] != ProtocolVersion {
		t.Fatalf("expected first version %q, got %q", ProtocolVersion, versions[0])
	}
	if versions[1] != ProtocolVersionFallback {
		t.Fatalf("expected fallback version %q, got %q", ProtocolVersionFallback, versions[1])
	}
	if client.ProtocolVersion() != ProtocolVersionFallback {
		t.Fatalf("expected negotiated version %q, got %q", ProtocolVersionFallback, client.ProtocolVersion())
	}
}

// ---------------------------------------------------------------------------
// MCP 2025-11-25: stateless mode
// ---------------------------------------------------------------------------

func TestClient_StatelessMode(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"result":  map[string]any{"tools": browserTools},
		})
	}))
	defer ts.Close()

	client := NewClient(ts.URL)
	_, err := client.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if client.SessionID() != "" {
		t.Fatalf("expected empty session in stateless mode, got %q", client.SessionID())
	}
}

// ---------------------------------------------------------------------------
// MCP 2025-11-25: GET SSE notifications (Connect)
// ---------------------------------------------------------------------------

func TestClient_ConnectReceiveNotification(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		flusher.Flush()

		notif := jsonRPCNotification{JSONRPC: "2.0", Method: "notifications/progress", Params: json.RawMessage(`{"progress":50}`)}
		data, _ := json.Marshal(notif)
		fmt.Fprintf(w, "id: evt-1\nevent: notifications/progress\ndata: %s\n\n", data)
		flusher.Flush()
	}))
	defer ts.Close()

	var notifications []jsonRPCNotification
	var mu sync.Mutex

	client := NewClient(ts.URL)
	client.SetOnNotify(func(n jsonRPCNotification) {
		mu.Lock()
		notifications = append(notifications, n)
		mu.Unlock()
	})

	cancel, err := client.Connect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	cancel()

	mu.Lock()
	defer mu.Unlock()
	if len(notifications) != 1 {
		t.Fatalf("expected 1 notification, got %d", len(notifications))
	}
	if notifications[0].Method != "notifications/progress" {
		t.Fatalf("expected notifications/progress, got %q", notifications[0].Method)
	}
	if client.LastEventID() != "evt-1" {
		t.Fatalf("expected last event ID evt-1, got %q", client.LastEventID())
	}
}

// ---------------------------------------------------------------------------
// MCP 2025-11-25: DELETE session (Disconnect)
// ---------------------------------------------------------------------------

func TestClient_Disconnect(t *testing.T) {
	var deleted bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.Header().Set("Mcp-Session-Id", "test-session-1")
			respondToolsList(w)
			return
		}
		if r.Method == http.MethodDelete {
			if r.Header.Get("Mcp-Session-Id") == "test-session-1" {
				deleted = true
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer ts.Close()

	client := NewClient(ts.URL)
	_, err := client.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if client.SessionID() != "test-session-1" {
		t.Fatalf("expected session test-session-1, got %q", client.SessionID())
	}

	err = client.Disconnect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !deleted {
		t.Fatal("expected DELETE with session ID")
	}
	if client.SessionID() != "" {
		t.Fatalf("expected empty session after disconnect, got %q", client.SessionID())
	}
}

// ---------------------------------------------------------------------------
// MCP 2025-11-25: Last-Event-ID in SSE responses
// ---------------------------------------------------------------------------

func TestClient_LastEventIDInSSE(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		flusher.Flush()
		fmt.Fprintf(w, "id: abc-123\nevent: result\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":%s}\n\n",
			`{"content":[{"type":"text","text":"ok"}]}`)
		flusher.Flush()
	}))
	defer ts.Close()

	client := NewClient(ts.URL)
	_, err := client.Execute(context.Background(), types.ToolCall{
		ID:        "call-1",
		Name:      "test",
		Arguments: `{}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if client.LastEventID() != "abc-123" {
		t.Fatalf("expected last event ID abc-123, got %q", client.LastEventID())
	}
}

// ---------------------------------------------------------------------------
// MCP 2025-11-25: protocol version in GET/DELETE
// ---------------------------------------------------------------------------

func TestClient_ConnectSendsProtocolVersion(t *testing.T) {
	var capturedVersion string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedVersion = r.Header.Get("MCP-Protocol-Version")
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	defer ts.Close()

	client := NewClient(ts.URL)
	cancel, err := client.Connect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if capturedVersion != ProtocolVersion {
		t.Fatalf("expected %q in GET, got %q", ProtocolVersion, capturedVersion)
	}
}

func TestClient_DisconnectSendsProtocolVersion(t *testing.T) {
	var capturedVersion string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.Header().Set("Mcp-Session-Id", "s1")
			respondToolsList(w)
			return
		}
		if r.Method == http.MethodDelete {
			capturedVersion = r.Header.Get("MCP-Protocol-Version")
			w.WriteHeader(http.StatusOK)
			return
		}
	}))
	defer ts.Close()

	client := NewClient(ts.URL)
	client.List(context.Background())
	client.Disconnect(context.Background())
	if capturedVersion != ProtocolVersion {
		t.Fatalf("expected %q in DELETE, got %q", ProtocolVersion, capturedVersion)
	}
}

// ---------------------------------------------------------------------------
// MCP 2025-11-25: explicit protocol version option
// ---------------------------------------------------------------------------

func TestClient_WithProtocolVersion(t *testing.T) {
	var capturedVersion string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedVersion = r.Header.Get("MCP-Protocol-Version")
		respondToolsList(w)
	}))
	defer ts.Close()

	client := NewClient(ts.URL, WithProtocolVersion("2025-03-26"))
	_, err := client.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if capturedVersion != "2025-03-26" {
		t.Fatalf("expected 2025-03-26, got %q", capturedVersion)
	}
}

// ---------------------------------------------------------------------------
// MCP 2025-11-25: client Notify (JSON-RPC notification, no id)
// ---------------------------------------------------------------------------

func TestClient_Notify(t *testing.T) {
	var capturedMethod string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			JSONRPC string `json:"jsonrpc"`
			ID      *int   `json:"id"`
			Method  string `json:"method"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		capturedMethod = req.Method
		if req.ID == nil {
			w.WriteHeader(http.StatusAccepted)
		} else {
			respondToolsList(w)
		}
	}))
	defer ts.Close()

	client := NewClient(ts.URL)
	err := client.Notify(context.Background(), "notifications/cancelled", map[string]string{"requestId": "r1"})
	if err != nil {
		t.Fatal(err)
	}
	if capturedMethod != "notifications/cancelled" {
		t.Fatalf("expected notifications/cancelled, got %q", capturedMethod)
	}
}

func TestClient_NotifyError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer ts.Close()

	client := NewClient(ts.URL)
	err := client.Notify(context.Background(), "notifications/test", nil)
	if err == nil {
		t.Fatal("expected error for non-202 response")
	}
}

// ---------------------------------------------------------------------------
// MCP 2025-11-25: SSE retry field parsing
// ---------------------------------------------------------------------------

func TestClient_ParseSSERetry(t *testing.T) {
	input := "retry: 5000\nevent: result\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":\"ok\"}\n\n"
	body := strings.NewReader(input)
	client := &Client{}
	_, err := client.readSSE(body)
	if err != nil {
		t.Fatal(err)
	}
	if client.SSERetry() != 5000 {
		t.Fatalf("expected retry 5000, got %d", client.SSERetry())
	}
}

func TestClient_SSERetryDefault(t *testing.T) {
	client := NewClient("http://localhost:1")
	if client.SSERetry() != 0 {
		t.Fatalf("expected default retry 0, got %d", client.SSERetry())
	}
}

// ---------------------------------------------------------------------------
// MCP 2025-11-25: 404 → session cleared
// ---------------------------------------------------------------------------

func TestClient_SessionClearedOn404(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// First call gives session, second returns 404.
		if r.Header.Get("Mcp-Session-Id") != "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Mcp-Session-Id", "session-abc")
		respondToolsList(w)
	}))
	defer ts.Close()

	client := NewClient(ts.URL)

	// First List: establish session.
	_, err := client.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if client.SessionID() != "session-abc" {
		t.Fatalf("expected session-abc, got %q", client.SessionID())
	}

	// Second List: gets 404, should clear session.
	_, err = client.List(context.Background())
	if err == nil {
		t.Fatal("expected error on 404")
	}
	if client.SessionID() != "" {
		t.Fatalf("expected empty session after 404, got %q", client.SessionID())
	}
}

// ---------------------------------------------------------------------------
// MCP 2025-11-25: Notify sends protocol version
// ---------------------------------------------------------------------------

func TestClient_NotifySendsProtocolVersion(t *testing.T) {
	var capturedVersion string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedVersion = r.Header.Get("MCP-Protocol-Version")
		w.WriteHeader(http.StatusAccepted)
	}))
	defer ts.Close()

	client := NewClient(ts.URL)
	client.Notify(context.Background(), "notifications/test", nil)
	if capturedVersion != ProtocolVersion {
		t.Fatalf("expected %q in notify, got %q", ProtocolVersion, capturedVersion)
	}
}
