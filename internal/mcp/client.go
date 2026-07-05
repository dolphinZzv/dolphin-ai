package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"dolphin/internal/types"
)

// ClientOption configures an MCP Client.
type ClientOption func(*Client)

// WithHeaders sets custom HTTP headers sent with every request.
func WithHeaders(headers map[string]string) ClientOption {
	return func(c *Client) {
		c.headers = headers
	}
}

// WithProtocolVersion sets the MCP protocol version. If empty, the client
// auto-negotiates starting from ProtocolVersion (2025-11-25).
func WithProtocolVersion(version string) ClientOption {
	return func(c *Client) {
		c.protocolVersion = version
		c.negotiated = version != ""
	}
}

// Client is an MCP Streamable HTTP client implementing JSON-RPC over HTTP
// with SSE streaming (MCP Streamable HTTP transport, spec 2025-11-25).
// Reference: https://spec.modelcontextprotocol.io/specification/2025-11-25/
type Client struct {
	baseURL         string
	sessionID       string
	protocolVersion string
	negotiated      bool
	stateless       bool
	lastEventID     string
	sseRetry        int // SSE retry interval (ms), updated on server-sent retry field
	http            *http.Client
	mu              sync.Mutex
	nextID          int
	onProgress      func(event string, data json.RawMessage)
	onNotify        func(notification jsonRPCNotification)
	headers         map[string]string
}

func NewClient(baseURL string, opts ...ClientOption) *Client {
	c := &Client{
		baseURL:         baseURL,
		http:            &http.Client{},
		protocolVersion: ProtocolVersion,
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// SetOnProgress sets a callback that receives intermediate SSE events
// (e.g. "progress" notifications) during long-running tool calls.
// The callback is called synchronously from the readSSE loop.
func (c *Client) SetOnProgress(fn func(event string, data json.RawMessage)) {
	c.onProgress = fn
}

// SetOnNotify sets a callback that receives server→client notifications
// delivered via the GET SSE stream. Use Connect to open the stream.
func (c *Client) SetOnNotify(fn func(notification jsonRPCNotification)) {
	c.onNotify = fn
}

// SetHeaders sets custom HTTP headers sent with every request.
func (c *Client) SetHeaders(headers map[string]string) {
	c.headers = headers
}

// ProtocolVersion returns the negotiated protocol version (set after first
// successful call). Returns the initial version if negotiation hasn't run.
func (c *Client) ProtocolVersion() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.protocolVersion
}

// LastEventID returns the last SSE event ID received, for use when
// reconnecting a GET stream.
func (c *Client) LastEventID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastEventID
}

// SessionID returns the current MCP session ID, or empty if stateless.
func (c *Client) SessionID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessionID
}

// SSERetry returns the SSE retry interval (in milliseconds) most recently
// sent by the server, or 0 if none was sent.
func (c *Client) SSERetry() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sseRetry
}

// Notify sends a JSON-RPC notification (no id, no response expected) to the
// server. Returns nil if the server accepted it (HTTP 202).
func (c *Client) Notify(ctx context.Context, method string, params any) error {
	c.mu.Lock()
	protocolVersion := c.protocolVersion
	sessionID := c.sessionID
	stateless := c.stateless
	c.mu.Unlock()

	n := jsonRPCNotification{JSONRPC: "2.0", Method: method}
	if params != nil {
		data, _ := json.Marshal(params)
		n.Params = data
	}
	body, err := json.Marshal(n)
	if err != nil {
		return fmt.Errorf("mcp: notify marshal: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("mcp: notify request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("MCP-Protocol-Version", protocolVersion)
	if !stateless && sessionID != "" {
		httpReq.Header.Set("Mcp-Session-Id", sessionID)
	}
	for k, v := range c.headers {
		httpReq.Header.Set(k, v)
	}

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return fmt.Errorf("mcp: notify http: %w", err)
	}
	resp.Body.Close()

	if resp.StatusCode == http.StatusAccepted {
		return nil
	}
	return fmt.Errorf("mcp: notify http status %d", resp.StatusCode)
}

func (c *Client) List(ctx context.Context) ([]types.ToolDef, error) {
	resp, err := c.call(ctx, "tools/list", nil)
	if err != nil {
		return nil, err
	}
	if resp.Error != nil {
		return nil, fmt.Errorf("mcp: %s (code %d)", resp.Error.Message, resp.Error.Code)
	}

	var result struct {
		Tools []struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			InputSchema json.RawMessage `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("mcp: unmarshal tools: %w", err)
	}

	defs := make([]types.ToolDef, 0, len(result.Tools))
	for _, t := range result.Tools {
		defs = append(defs, types.ToolDef{
			Name:        t.Name,
			Description: t.Description,
			Schema:      t.InputSchema,
		})
	}
	return defs, nil
}

func (c *Client) Execute(ctx context.Context, call types.ToolCall) (*types.ToolResult, error) {
	var args any
	if call.Arguments != "" {
		if err := json.Unmarshal([]byte(call.Arguments), &args); err != nil {
			return nil, fmt.Errorf("mcp: parse arguments: %w", err)
		}
	}

	resp, err := c.call(ctx, "tools/call", map[string]any{
		"name":      call.Name,
		"arguments": args,
	})
	if err != nil {
		return nil, err
	}
	if resp.Error != nil {
		return &types.ToolResult{
			ToolCallID: call.ID,
			Content:    fmt.Sprintf("mcp error: %s", resp.Error.Message),
			IsError:    true,
		}, nil
	}

	return &types.ToolResult{
		ToolCallID: call.ID,
		Content:    string(resp.Result),
	}, nil
}

// Connect opens a GET SSE stream for server→client notifications.
// The stream is read in a background goroutine; notifications are delivered
// via the callback registered with SetOnNotify. Returns a cancel function
// that closes the stream.
func (c *Client) Connect(ctx context.Context) (context.CancelFunc, error) {
	c.mu.Lock()
	baseURL := c.baseURL
	sessionID := c.sessionID
	lastEventID := c.lastEventID
	protocolVersion := c.protocolVersion
	c.mu.Unlock()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL, nil)
	if err != nil {
		return nil, fmt.Errorf("mcp: connect request: %w", err)
	}
	httpReq.Header.Set("Accept", "text/event-stream")
	httpReq.Header.Set("MCP-Protocol-Version", protocolVersion)
	if sessionID != "" {
		httpReq.Header.Set("Mcp-Session-Id", sessionID)
	}
	if lastEventID != "" {
		httpReq.Header.Set("Last-Event-ID", lastEventID)
	}
	for k, v := range c.headers {
		httpReq.Header.Set(k, v)
	}

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("mcp: connect http: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("mcp: connect http status %d", resp.StatusCode)
	}

	ctx, cancel := context.WithCancel(ctx)
	go c.readNotifyStream(ctx, resp.Body)
	return cancel, nil
}

// Disconnect sends DELETE to terminate the MCP session.
func (c *Client) Disconnect(ctx context.Context) error {
	c.mu.Lock()
	baseURL := c.baseURL
	sessionID := c.sessionID
	protocolVersion := c.protocolVersion
	c.mu.Unlock()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodDelete, baseURL, nil)
	if err != nil {
		return fmt.Errorf("mcp: disconnect request: %w", err)
	}
	httpReq.Header.Set("MCP-Protocol-Version", protocolVersion)
	if sessionID != "" {
		httpReq.Header.Set("Mcp-Session-Id", sessionID)
	}
	for k, v := range c.headers {
		httpReq.Header.Set(k, v)
	}

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return fmt.Errorf("mcp: disconnect http: %w", err)
	}
	resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("mcp: disconnect http status %d", resp.StatusCode)
	}

	c.mu.Lock()
	c.sessionID = ""
	c.mu.Unlock()
	return nil
}

// call sends a JSON-RPC request via the Streamable HTTP transport.
// It handles both application/json and text/event-stream responses.
func (c *Client) call(ctx context.Context, method string, params any) (*jsonRPCResponse, error) {
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	protocolVersion := c.protocolVersion
	sessionID := c.sessionID
	stateless := c.stateless
	c.mu.Unlock()

	reqBody := jsonRPCRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	}

	data, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("mcp: marshal: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL, bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("mcp: request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json, text/event-stream")
	httpReq.Header.Set("MCP-Protocol-Version", protocolVersion)
	if !stateless && sessionID != "" {
		httpReq.Header.Set("Mcp-Session-Id", sessionID)
	}
	for k, v := range c.headers {
		httpReq.Header.Set(k, v)
	}

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("mcp: http: %w", err)
	}
	defer resp.Body.Close()

	// Track session ID from response. If absent and this is the first call,
	// mark the client as stateless.
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		c.mu.Lock()
		c.sessionID = sid
		c.stateless = false
		c.mu.Unlock()
	} else if method == "tools/list" {
		c.mu.Lock()
		if c.sessionID == "" {
			c.stateless = true
		}
		c.mu.Unlock()
	}

	// Mark protocol version as negotiated after first successful response.
	c.mu.Lock()
	if !c.negotiated && resp.StatusCode == http.StatusOK {
		c.negotiated = true
	}
	c.mu.Unlock()

	contentType := resp.Header.Get("Content-Type")

	// SSE streaming response.
	if strings.HasPrefix(contentType, "text/event-stream") {
		return c.readSSE(resp.Body)
	}

	// Standard JSON response.
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("mcp: read: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		// 404 means session expired — clear session so next call
		// starts fresh (spec MUST reinitialize).
		if resp.StatusCode == http.StatusNotFound {
			c.mu.Lock()
			if c.sessionID != "" {
				c.sessionID = ""
				c.stateless = false
			}
			c.mu.Unlock()
		}
		// Check if the server rejected our protocol version.
		if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusNotAcceptable {
			if c.tryFallback(body) {
				// Retry with fallback version.
				c.mu.Lock()
				c.protocolVersion = ProtocolVersionFallback
				c.negotiated = true
				retryID := c.nextID
				c.nextID++
				c.mu.Unlock()

				retryBody := jsonRPCRequest{JSONRPC: "2.0", ID: retryID, Method: method, Params: params}
				data, _ = json.Marshal(retryBody)
				return c.retryCall(ctx, data)
			}
		}
		return nil, fmt.Errorf("mcp: http status %d: %s", resp.StatusCode, string(body))
	}

	var rpcResp jsonRPCResponse
	if err := json.Unmarshal(body, &rpcResp); err != nil {
		return nil, fmt.Errorf("mcp: unmarshal: %w", err)
	}
	return &rpcResp, nil
}

// tryFallback checks whether the error response indicates an unsupported
// protocol version that can be resolved by downgrading.
func (c *Client) tryFallback(body []byte) bool {
	if c.negotiated {
		return false
	}
	// Heuristic: body mentions "protocol" or "version" and we aren't already
	// on the fallback version.
	c.mu.Lock()
	current := c.protocolVersion
	c.mu.Unlock()
	if current == ProtocolVersionFallback {
		return false
	}
	lower := strings.ToLower(string(body))
	return strings.Contains(lower, "protocol") || strings.Contains(lower, "version") ||
		strings.Contains(lower, "unsupported")
}

// retryCall re-sends a request with the fallback protocol version. It does
// not attempt further fallbacks.
func (c *Client) retryCall(ctx context.Context, body []byte) (*jsonRPCResponse, error) {
	c.mu.Lock()
	protocolVersion := c.protocolVersion
	sessionID := c.sessionID
	stateless := c.stateless
	c.mu.Unlock()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("mcp: retry request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json, text/event-stream")
	httpReq.Header.Set("MCP-Protocol-Version", protocolVersion)
	if !stateless && sessionID != "" {
		httpReq.Header.Set("Mcp-Session-Id", sessionID)
	}
	for k, v := range c.headers {
		httpReq.Header.Set(k, v)
	}

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("mcp: retry http: %w", err)
	}
	defer resp.Body.Close()

	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		c.mu.Lock()
		c.sessionID = sid
		c.stateless = false
		c.mu.Unlock()
	}

	contentType := resp.Header.Get("Content-Type")
	if strings.HasPrefix(contentType, "text/event-stream") {
		return c.readSSE(resp.Body)
	}

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("mcp: retry read: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusNotFound {
			c.mu.Lock()
			c.sessionID = ""
			c.stateless = false
			c.mu.Unlock()
		}
		return nil, fmt.Errorf("mcp: retry http status %d: %s", resp.StatusCode, string(bodyBytes))
	}
	var rpcResp jsonRPCResponse
	if err := json.Unmarshal(bodyBytes, &rpcResp); err != nil {
		return nil, fmt.Errorf("mcp: retry unmarshal: %w", err)
	}
	return &rpcResp, nil
}

// readNotifyStream reads SSE events from a GET stream and delivers
// server→client notifications via the onNotify callback.
func (c *Client) readNotifyStream(ctx context.Context, body io.ReadCloser) {
	defer body.Close()

	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	var eventID, event, data string

	for scanner.Scan() {
		select {
		case <-ctx.Done():
			return
		default:
		}

		line := scanner.Text()

		switch {
		case strings.HasPrefix(line, "id: "):
			eventID = strings.TrimPrefix(line, "id: ")
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = strings.TrimPrefix(line, "data: ")
		case strings.HasPrefix(line, "retry: "):
			retryStr := strings.TrimPrefix(line, "retry: ")
			if ms, err := parseInt(retryStr); err == nil {
				c.mu.Lock()
				c.sseRetry = ms
				c.mu.Unlock()
			}
		case line == "":
			if data == "" {
				continue
			}
			if eventID != "" {
				c.mu.Lock()
				c.lastEventID = eventID
				c.mu.Unlock()
			}
			// Deliver notification if it's not a result/error event.
			if event != "result" && event != "error" && c.onNotify != nil {
				var notif jsonRPCNotification
				if err := json.Unmarshal([]byte(data), &notif); err == nil && notif.Method != "" {
					c.onNotify(notif)
				}
			}
			eventID = ""
			event = ""
			data = ""
		}
	}
	// Scanner errors in a notify stream are non-fatal; the stream may have
	// been closed by the server or the context cancelled.
	_ = scanner.Err()
}

// readSSE parses a text/event-stream response and extracts the final
// JSON-RPC response from the stream. Intermediate events (e.g. progress
// notifications) are forwarded to the Client's onProgress callback.
func (c *Client) readSSE(body io.Reader) (*jsonRPCResponse, error) {
	scanner := bufio.NewScanner(body)
	// SSE streams can leave long-lived connections open; increase buffer.
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var eventID, event, data string

	for scanner.Scan() {
		line := scanner.Text()

		switch {
		case strings.HasPrefix(line, "id: "):
			eventID = strings.TrimPrefix(line, "id: ")
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = strings.TrimPrefix(line, "data: ")
		case strings.HasPrefix(line, "retry: "):
			retryStr := strings.TrimPrefix(line, "retry: ")
			if ms, err := parseInt(retryStr); err == nil {
				c.mu.Lock()
				c.sseRetry = ms
				c.mu.Unlock()
			}
		case line == "":
			// Empty line delimits an event.
			if data == "" {
				continue
			}
			if eventID != "" {
				c.mu.Lock()
				c.lastEventID = eventID
				c.mu.Unlock()
			}
			// Return on result or error event.
			if event == "result" || event == "error" || event == "" {
				var rpcResp jsonRPCResponse
				if err := json.Unmarshal([]byte(data), &rpcResp); err != nil {
					eventID = ""
					event = ""
					data = ""
					continue
				}
				return &rpcResp, nil
			}
			// Forward intermediate events (e.g. progress notifications).
			if c.onProgress != nil && data != "" {
				c.onProgress(event, json.RawMessage(data))
			}
			eventID = ""
			event = ""
			data = ""
		}
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("mcp: sse read: %w", err)
	}

	// Handle trailing data without trailing newline.
	if data != "" {
		var rpcResp jsonRPCResponse
		if err := json.Unmarshal([]byte(data), &rpcResp); err == nil {
			return &rpcResp, nil
		}
	}

	return nil, fmt.Errorf("mcp: no result in SSE stream")
}

// parseInt parses an integer from a string, used for SSE retry fields.
func parseInt(s string) (int, error) {
	var n int
	for _, c := range strings.TrimSpace(s) {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("not an integer: %q", s)
		}
		n = n*10 + int(c-'0')
	}
	return n, nil
}

// LazyClient defers connection to the first List/Execute call, allowing MCP
// server sources to be registered at boot time even if the server isn't
// running yet. Each call creates the real Client on demand.
type LazyClient struct {
	url     string
	headers map[string]string
	client  *Client
	mu      sync.Mutex
}

func NewLazyClient(url string) *LazyClient {
	return &LazyClient{url: url}
}

// SetHeaders sets custom HTTP headers for the lazy client.
// Must be called before the first List/Execute call.
func (l *LazyClient) SetHeaders(headers map[string]string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.headers = headers
	if l.client != nil {
		l.client.headers = headers
	}
}

func (l *LazyClient) List(ctx context.Context) ([]types.ToolDef, error) {
	return l.getClient().List(ctx)
}

func (l *LazyClient) Execute(ctx context.Context, call types.ToolCall) (*types.ToolResult, error) {
	return l.getClient().Execute(ctx, call)
}

func (l *LazyClient) getClient() *Client {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.client == nil {
		l.client = NewClient(l.url)
		l.client.headers = l.headers
	}
	return l.client
}
