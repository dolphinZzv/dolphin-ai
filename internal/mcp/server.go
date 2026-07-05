package mcp

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ToolHandler implements a single MCP tool.
type ToolHandler struct {
	Name        string
	Description string
	Schema      json.RawMessage
	Handle      func(ctx context.Context, args json.RawMessage) (any, error)
}

// Server runs MCP protocol over stdin/stdout.
type Server struct {
	tools []ToolHandler
}

func NewServer(tools ...ToolHandler) *Server {
	return &Server{tools: tools}
}

func (s *Server) Serve(ctx context.Context) error {
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}

		var req struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      int             `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			continue
		}

		switch req.Method {
		case "tools/list":
			s.handleList(req.ID)
		case "tools/call":
			s.handleCall(ctx, req.ID, req.Params)
		}
	}
	return sc.Err()
}

func (s *Server) handleList(id int) {
	tools := make([]map[string]any, len(s.tools))
	for i, t := range s.tools {
		tools[i] = map[string]any{
			"name":        t.Name,
			"description": t.Description,
			"inputSchema": t.Schema,
		}
	}
	s.writeResponse(id, map[string]any{"tools": tools})
}

func (s *Server) handleCall(ctx context.Context, id int, params json.RawMessage) {
	var req struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &req); err != nil {
		s.writeError(id, -32602, "Invalid params: "+err.Error())
		return
	}

	for _, t := range s.tools {
		if t.Name == req.Name {
			result, err := t.Handle(ctx, req.Arguments)
			if err != nil {
				s.writeError(id, -32000, err.Error())
				return
			}
			data, _ := json.Marshal(result)
			s.writeResponse(id, map[string]any{"content": string(data)})
			return
		}
	}

	s.writeError(id, -32601, "Tool not found: "+req.Name)
}

func (s *Server) writeResponse(id int, result map[string]any) {
	resp := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	}
	data, _ := json.Marshal(resp)
	fmt.Fprintln(os.Stdout, string(data))
}

func (s *Server) writeError(id int, code int, message string) {
	resp := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]any{
			"code":    code,
			"message": message,
		},
	}
	data, _ := json.Marshal(resp)
	fmt.Fprintln(os.Stdout, string(data))
}

// ---------------------------------------------------------------------------
// HTTPServer — MCP Streamable HTTP transport (spec 2025-11-25)
// ---------------------------------------------------------------------------

// sseEvent is a recorded SSE event in a session's stream history, used for
// Last-Event-ID replay on reconnect.
type sseEvent struct {
	id   string
	data []byte // full "event: X\ndata: Y\n\n" payload
}

// sessionState holds per-session state for a connected MCP client.
type sessionState struct {
	createdAt   time.Time
	notifyCh    chan jsonRPCNotification
	streamID    string // per-session stream identifier for event ID scoping
	events      []sseEvent
	eventsMu    sync.Mutex
}

// HTTPServerOption configures an HTTPServer.
type HTTPServerOption func(*HTTPServer)

// WithNotifications enables the GET SSE stream for server→client notifications.
// When disabled (default), GET returns 405 Method Not Allowed.
func WithNotifications() HTTPServerOption {
	return func(s *HTTPServer) {
		s.notifications = true
	}
}

// WithAllowedOrigins sets the allowed Origin values for DNS rebinding protection.
// Use "*" to allow all origins. Default is to allow localhost origins.
func WithAllowedOrigins(origins ...string) HTTPServerOption {
	return func(s *HTTPServer) {
		s.allowedOrigins = origins
	}
}

// WithSSERetry sets the SSE retry interval (in milliseconds) sent to clients
// before closing a connection. Default is 3000ms.
func WithSSERetry(ms int) HTTPServerOption {
	return func(s *HTTPServer) {
		s.sseRetry = ms
	}
}

// WithStreamHistory sets the maximum number of SSE events kept per session for
// Last-Event-ID replay. Default is 64. Set to 0 to disable replay.
func WithStreamHistory(max int) HTTPServerOption {
	return func(s *HTTPServer) {
		s.streamHistory = max
	}
}

// HTTPServer implements the MCP Streamable HTTP transport as an http.Handler.
// It supports POST (JSON-RPC calls), GET (SSE notification stream), and
// DELETE (session termination).
type HTTPServer struct {
	mu             sync.Mutex
	tools          []ToolHandler
	sessions       map[string]*sessionState
	stateless      bool
	notifications  bool
	allowedOrigins []string
	sseRetry       int
	streamHistory  int
	eventSeq       atomic.Int64
}

// NewHTTPServer creates an HTTP MCP server. If stateless is true, the server
// will not issue session IDs and each request is independent.
func NewHTTPServer(stateless bool, tools ...ToolHandler) *HTTPServer {
	return NewHTTPServerWithOpts(stateless, tools)
}

// NewHTTPServerWithOpts creates an HTTP MCP server with options.
func NewHTTPServerWithOpts(stateless bool, tools []ToolHandler, opts ...HTTPServerOption) *HTTPServer {
	s := &HTTPServer{
		tools:          tools,
		sessions:       make(map[string]*sessionState),
		stateless:      stateless,
		sseRetry:       3000,
		streamHistory:  64,
		allowedOrigins: []string{"http://localhost", "http://127.0.0.1", "https://localhost"},
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// ServeHTTP implements http.Handler. It routes requests based on HTTP method:
//
//	POST   — JSON-RPC calls (tools/list, tools/call); returns JSON or SSE
//	GET    — opens an SSE stream for server→client notifications (if enabled)
//	DELETE — terminates the session identified by Mcp-Session-Id
func (s *HTTPServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Origin validation for DNS rebinding protection (spec MUST).
	if !s.allowOrigin(r) {
		s.writeHTTPStatusError(w, http.StatusForbidden, -32000, "invalid origin")
		return
	}

	// Validate protocol version.
	clientVersion := r.Header.Get("MCP-Protocol-Version")
	if clientVersion != "" && clientVersion != ProtocolVersion && clientVersion != ProtocolVersionFallback {
		s.writeHTTPStatusError(w, http.StatusBadRequest, -32600, "unsupported protocol version: "+clientVersion)
		return
	}
	w.Header().Set("MCP-Protocol-Version", ProtocolVersion)

	switch r.Method {
	case http.MethodPost:
		s.handlePost(w, r)
	case http.MethodGet:
		if !s.notifications {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		s.handleGet(w, r)
	case http.MethodDelete:
		s.handleDelete(w, r)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// handlePost processes a JSON-RPC request. It returns JSON or SSE based on
// the client's Accept header. Notifications and responses (no id) return 202.
func (s *HTTPServer) handlePost(w http.ResponseWriter, r *http.Request) {
	sessionID := r.Header.Get("Mcp-Session-Id")

	// Get or create session.
	ss := s.getSession(sessionID)
	if ss == nil {
		if s.stateless {
			// Stateless: proceed without session.
		} else if sessionID == "" {
			// Stateful, first request — create session.
			sessionID = newSessionID()
			ss = s.newSession()
			s.mu.Lock()
			s.sessions[sessionID] = ss
			s.mu.Unlock()
			w.Header().Set("Mcp-Session-Id", sessionID)
		} else {
			// Stateful, unknown session — reject (spec SHOULD 400).
			s.writeHTTPStatusError(w, http.StatusBadRequest, -32001, "invalid session id")
			return
		}
	}

	var req struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      *int            `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.writeHTTPStatusError(w, http.StatusOK, -32700, "Parse error: "+err.Error())
		return
	}
	r.Body.Close()

	// Notifications and responses have no id → return 202 Accepted (spec MUST).
	if req.ID == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	id := *req.ID

	accept := r.Header.Get("Accept")
	useSSE := strings.Contains(accept, "text/event-stream")

	switch req.Method {
	case "tools/list":
		if useSSE {
			s.writeSSEResponse(w, id, s.buildListResult(), ss)
		} else {
			s.writeJSONResponse(w, id, s.buildListResult())
		}
	case "tools/call":
		var callReq struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &callReq); err != nil {
			s.writeHTTPStatusError(w, http.StatusOK, -32602, "Invalid params: "+err.Error())
			return
		}
		if useSSE {
			s.handleCallSSE(w, id, callReq.Name, callReq.Arguments, r.Context(), ss)
		} else {
			s.handleCallJSON(w, id, callReq.Name, callReq.Arguments, r.Context())
		}
	default:
		s.writeHTTPStatusError(w, http.StatusOK, -32601, "Method not found: "+req.Method)
	}
}

// handleGet opens an SSE stream for server→client notifications.
func (s *HTTPServer) handleGet(w http.ResponseWriter, r *http.Request) {
	sessionID := r.Header.Get("Mcp-Session-Id")
	lastEventID := r.Header.Get("Last-Event-ID")

	ss := s.getSession(sessionID)
	if ss == nil {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	// Send initial priming event with empty data (spec SHOULD).
	primeID := s.nextEventID(ss)
	fmt.Fprintf(w, "id: %s\ndata: \n\n", primeID)
	flusher.Flush()

	// Replay events after lastEventID (spec: Last-Event-ID resume).
	if lastEventID != "" && s.streamHistory > 0 {
		ss.eventsMu.Lock()
		for _, ev := range ss.events {
			if ev.id > lastEventID {
				w.Write(ev.data)
				flusher.Flush()
			}
		}
		ss.eventsMu.Unlock()
	}

	// Send retry field so client knows reconnection interval.
	fmt.Fprintf(w, "retry: %d\n\n", s.sseRetry)
	flusher.Flush()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case notif, ok := <-ss.notifyCh:
			if !ok {
				return
			}
			evID := s.nextEventID(ss)
			data, _ := json.Marshal(notif)
			payload := fmt.Sprintf("id: %s\nevent: %s\ndata: %s\n\n", evID, notif.Method, data)
			w.Write([]byte(payload))
			flusher.Flush()
			s.recordEvent(ss, evID, payload)
		}
	}
}

// handleDelete terminates a session.
func (s *HTTPServer) handleDelete(w http.ResponseWriter, r *http.Request) {
	sessionID := r.Header.Get("Mcp-Session-Id")
	if sessionID == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	s.mu.Lock()
	ss, ok := s.sessions[sessionID]
	if ok {
		close(ss.notifyCh)
		delete(s.sessions, sessionID)
	}
	s.mu.Unlock()

	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// handleCallJSON executes a tool and returns the result as JSON.
func (s *HTTPServer) handleCallJSON(w http.ResponseWriter, id int, name string, args json.RawMessage, ctx context.Context) {
	for _, t := range s.tools {
		if t.Name == name {
			result, err := t.Handle(ctx, args)
			if err != nil {
				s.writeHTTPStatusError(w, http.StatusOK, -32000, err.Error())
				return
			}
			data, _ := json.Marshal(result)
			s.writeJSONResponse(w, id, map[string]any{"content": string(data)})
			return
		}
	}
	s.writeHTTPStatusError(w, http.StatusOK, -32601, "Tool not found: "+name)
}

// handleCallSSE executes a tool and streams the result as SSE.
func (s *HTTPServer) handleCallSSE(w http.ResponseWriter, id int, name string, args json.RawMessage, ctx context.Context, ss *sessionState) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		s.writeHTTPStatusError(w, http.StatusOK, -32603, "streaming not supported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)

	// Send initial priming event.
	primeID := s.nextEventID(ss)
	fmt.Fprintf(w, "id: %s\ndata: \n\n", primeID)
	flusher.Flush()

	for _, t := range s.tools {
		if t.Name == name {
			result, err := t.Handle(ctx, args)
			if err != nil {
				errorBody := map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"error": map[string]any{
						"code":    -32000,
						"message": err.Error(),
					},
				}
				jsonData, _ := json.Marshal(errorBody)
				evID := s.nextEventID(ss)
				payload := fmt.Sprintf("id: %s\nevent: error\ndata: %s\n\n", evID, jsonData)
				w.Write([]byte(payload))
				flusher.Flush()
				s.recordEvent(ss, evID, payload)
				return
			}
			data, _ := json.Marshal(result)
			respBody := map[string]any{
				"jsonrpc": "2.0",
				"id":      id,
				"result": map[string]any{
					"content": string(data),
				},
			}
			jsonData, _ := json.Marshal(respBody)
			evID := s.nextEventID(ss)
			payload := fmt.Sprintf("id: %s\nevent: result\ndata: %s\n\n", evID, jsonData)
			w.Write([]byte(payload))
			flusher.Flush()
			s.recordEvent(ss, evID, payload)
			return
		}
	}

	errorBody := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]any{
			"code":    -32601,
			"message": "Tool not found: " + name,
		},
	}
	jsonData, _ := json.Marshal(errorBody)
	evID := s.nextEventID(ss)
	payload := fmt.Sprintf("id: %s\nevent: error\ndata: %s\n\n", evID, jsonData)
	w.Write([]byte(payload))
	flusher.Flush()
	s.recordEvent(ss, evID, payload)
}

// Notify sends a notification to a specific session.
func (s *HTTPServer) Notify(sessionID string, method string, params any) error {
	s.mu.Lock()
	ss, ok := s.sessions[sessionID]
	s.mu.Unlock()
	if !ok {
		return fmt.Errorf("mcp: session %q not found", sessionID)
	}
	paramsJSON, _ := json.Marshal(params)
	select {
	case ss.notifyCh <- jsonRPCNotification{
		JSONRPC: "2.0",
		Method:  method,
		Params:  paramsJSON,
	}:
		return nil
	default:
		return fmt.Errorf("mcp: session %q notification buffer full", sessionID)
	}
}

// buildListResult builds the tools/list response payload.
func (s *HTTPServer) buildListResult() map[string]any {
	tools := make([]map[string]any, len(s.tools))
	for i, t := range s.tools {
		tools[i] = map[string]any{
			"name":        t.Name,
			"description": t.Description,
			"inputSchema": t.Schema,
		}
	}
	return map[string]any{"tools": tools}
}

// writeJSONResponse writes a JSON-RPC result as application/json.
func (s *HTTPServer) writeJSONResponse(w http.ResponseWriter, id int, result map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	resp := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	}
	json.NewEncoder(w).Encode(resp)
}

// writeSSEResponse writes a JSON-RPC result as a single SSE event with id.
func (s *HTTPServer) writeSSEResponse(w http.ResponseWriter, id int, result map[string]any, ss *sessionState) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		s.writeJSONResponse(w, id, result)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)

	// Priming event.
	primeID := s.nextEventID(ss)
	fmt.Fprintf(w, "id: %s\ndata: \n\n", primeID)
	flusher.Flush()

	// Result event.
	resp := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	}
	jsonData, _ := json.Marshal(resp)
	evID := s.nextEventID(ss)
	payload := fmt.Sprintf("id: %s\nevent: result\ndata: %s\n\n", evID, jsonData)
	w.Write([]byte(payload))
	flusher.Flush()
	s.recordEvent(ss, evID, payload)
}

// writeHTTPStatusError writes an HTTP error with optional JSON-RPC error body.
// If id is 0, the error has no id (parse error).
func (s *HTTPServer) writeHTTPStatusError(w http.ResponseWriter, httpStatus int, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(httpStatus)
	resp := map[string]any{
		"jsonrpc": "2.0",
		"id":      nil,
		"error": map[string]any{
			"code":    code,
			"message": message,
		},
	}
	json.NewEncoder(w).Encode(resp)
}

// allowOrigin checks the request Origin header against allowed origins.
func (s *HTTPServer) allowOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true // same-origin requests have no Origin header
	}
	if len(s.allowedOrigins) == 0 {
		return true
	}
	for _, allowed := range s.allowedOrigins {
		if allowed == "*" || allowed == origin {
			return true
		}
	}
	return false
}

// nextEventID generates a globally-unique, per-stream event ID.
// In stateless mode (nil ss), a generic prefix is used.
func (s *HTTPServer) nextEventID(ss *sessionState) string {
	seq := s.eventSeq.Add(1)
	if ss == nil {
		return fmt.Sprintf("evt-%d", seq)
	}
	return fmt.Sprintf("%s-%d", ss.streamID, seq)
}

// recordEvent appends an event to the session's stream history for replay.
// No-op in stateless mode or when streamHistory is disabled.
func (s *HTTPServer) recordEvent(ss *sessionState, evID string, payload string) {
	if ss == nil || s.streamHistory <= 0 {
		return
	}
	ss.eventsMu.Lock()
	defer ss.eventsMu.Unlock()
	ss.events = append(ss.events, sseEvent{id: evID, data: []byte(payload)})
	if len(ss.events) > s.streamHistory {
		ss.events = ss.events[len(ss.events)-s.streamHistory:]
	}
}

// getSession returns the session state for the given ID, or nil if not found
// or if the server is stateless.
func (s *HTTPServer) getSession(id string) *sessionState {
	if id == "" || s.stateless {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[id]
}

// newSession creates a new session state with a buffered notification channel.
func (s *HTTPServer) newSession() *sessionState {
	return &sessionState{
		createdAt: time.Now(),
		notifyCh:  make(chan jsonRPCNotification, 32),
		streamID:  newStreamID(),
	}
}

// newSessionID generates a cryptographically random session ID (spec SHOULD).
func newSessionID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// newStreamID generates a random stream identifier scoped to a session.
func newStreamID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}
