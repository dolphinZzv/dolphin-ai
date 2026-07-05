package mcp

import (
	"context"
	"sync"
	"time"

	"dolphin/internal/types"
)

// ClientExecutor mirrors tool.Executor — any *Client or *StdioClient satisfies it.
type ClientExecutor interface {
	List(ctx context.Context) ([]types.ToolDef, error)
	Execute(ctx context.Context, call types.ToolCall) (*types.ToolResult, error)
}

// Connector creates and initialises an MCP client, returning the live client
// and the cached tool list. It is called once from a background goroutine.
type Connector func(ctx context.Context) (ClientExecutor, []types.ToolDef, error)

type asyncState int

const (
	asyncIdle asyncState = iota
	asyncConnecting
	asyncConnected
	asyncFailed
)

// AsyncClient registers immediately but connects to the MCP server in a
// background goroutine. List returns an empty slice until the connection
// succeeds; Execute returns an error until the real client is available.
//
// By default, connection failure is permanent (state = asyncFailed). Call
// SetReconnect to enable automatic retry with exponential backoff.
type AsyncClient struct {
	mu        sync.Mutex
	state     asyncState
	cached    []types.ToolDef
	real      ClientExecutor
	connector Connector
	onConnect func(count int)
	onNotify  func(notification jsonRPCNotification)

	// Reconnection settings.
	reconnect            bool
	maxReconnectAttempts int           // 0 = unlimited, default 3
	reconnectBackoff     time.Duration // initial backoff, default 1s
	maxReconnectBackoff  time.Duration // cap, default 30s
	attempts             int

	// Last-Event-ID for resume after reconnect.
	lastEventID string
}

// AsyncClientOption configures an AsyncClient.
type AsyncClientOption func(*AsyncClient)

// WithReconnect enables automatic reconnection with exponential backoff.
// maxAttempts: maximum reconnection attempts (0 = unlimited).
// initialBackoff: starting backoff duration (default 1s).
// maxBackoff: backoff cap (default 30s).
func WithReconnect(maxAttempts int, initialBackoff, maxBackoff time.Duration) AsyncClientOption {
	return func(a *AsyncClient) {
		a.reconnect = true
		a.maxReconnectAttempts = maxAttempts
		a.reconnectBackoff = initialBackoff
		a.maxReconnectBackoff = maxBackoff
	}
}

// WithLastEventID sets the initial Last-Event-ID for stream resume.
func WithLastEventID(id string) AsyncClientOption {
	return func(a *AsyncClient) {
		a.lastEventID = id
	}
}

// NewAsyncClient creates the client and starts a background goroutine that
// calls connector. Use SetOnConnect to receive a notification when the
// connection succeeds (useful for logging).
func NewAsyncClient(connector Connector, opts ...AsyncClientOption) *AsyncClient {
	a := &AsyncClient{
		state:                asyncIdle,
		connector:            connector,
		maxReconnectAttempts: 3,
		reconnectBackoff:     1 * time.Second,
		maxReconnectBackoff:  30 * time.Second,
	}
	for _, opt := range opts {
		opt(a)
	}
	go a.connect()
	return a
}

// SetOnConnect registers a callback that fires once the MCP server connects
// successfully. If the client has already connected the callback is invoked
// immediately under the mutex. The argument is the number of tools discovered.
func (a *AsyncClient) SetOnConnect(fn func(count int)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.onConnect = fn
	if a.state == asyncConnected {
		fn(len(a.cached))
	}
}

// SetOnNotify registers a callback for server→client notifications.
// If the underlying client supports notification delivery (e.g. via
// GET SSE stream), notifications are forwarded here.
func (a *AsyncClient) SetOnNotify(fn func(notification jsonRPCNotification)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.onNotify = fn
}

// LastEventID returns the last SSE event ID received. Can be used when
// creating a new AsyncClient to resume from where the previous one left off.
func (a *AsyncClient) LastEventID() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastEventID
}

// List returns the cached tool definitions if the connection has succeeded,
// or an empty slice otherwise. It never blocks.
func (a *AsyncClient) List(ctx context.Context) ([]types.ToolDef, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state == asyncConnected {
		cp := make([]types.ToolDef, len(a.cached))
		copy(cp, a.cached)
		return cp, nil
	}
	return nil, nil
}

// Execute delegates to the real client if connected, otherwise returns an
// error result so the caller sees a clear failure rather than a silent no-op.
func (a *AsyncClient) Execute(ctx context.Context, call types.ToolCall) (*types.ToolResult, error) {
	a.mu.Lock()
	real := a.real
	a.mu.Unlock()

	if real != nil {
		return real.Execute(ctx, call)
	}
	return &types.ToolResult{
		ToolCallID: call.ID,
		Content:    "mcp server not connected yet",
		IsError:    true,
	}, nil
}

// State returns the current asyncState for inspection in tests.
func (a *AsyncClient) State() asyncState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state
}

// connect is the background goroutine entry point. It attempts the connection
// and, if reconnection is enabled, retries with exponential backoff.
func (a *AsyncClient) connect() {
	a.mu.Lock()
	a.state = asyncConnecting
	connector := a.connector
	a.mu.Unlock()

	for {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		real, defs, err := connector(ctx)
		cancel()

		a.mu.Lock()
		if err == nil {
			a.state = asyncConnected
			a.real = real
			a.cached = defs
			a.attempts = 0

			// Propagate notify callback to underlying client if it supports it.
			if a.onNotify != nil {
				if c, ok := real.(*Client); ok {
					c.SetOnNotify(a.onNotify)
				}
			}

			a.mu.Unlock()

			if a.onConnect != nil {
				a.onConnect(len(defs))
			}
			return
		}

		// Connection failed.
		if !a.reconnect {
			a.state = asyncFailed
			a.mu.Unlock()
			return
		}

		a.attempts++
		if a.maxReconnectAttempts > 0 && a.attempts > a.maxReconnectAttempts {
			a.state = asyncFailed
			a.mu.Unlock()
			return
		}

		a.state = asyncConnecting
		a.mu.Unlock()

		// Exponential backoff: backoff * 2^(attempts-1), capped at max.
		delay := a.reconnectBackoff * time.Duration(int64(1)<<(a.attempts-1))
		delay = min(delay, a.maxReconnectBackoff)
		time.Sleep(delay)
	}
}
