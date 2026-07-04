package tui

import (
	"context"
	"os"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"go.uber.org/zap"

	"dolphin/internal/agentio"
	"dolphin/internal/common"
	"dolphin/internal/limit"
	"dolphin/internal/memory"
	"dolphin/internal/tool"
	"dolphin/internal/transport"
	"dolphin/internal/types"
)

func init() {
	transport.Register("tui", func(ctx context.Context, cfg map[string]any) (transport.IO, error) {
		modelName, _ := cfg["model"].(string)
		showTools := false
		if v, ok := cfg["show_tools"].(bool); ok {
			showTools = v
		}
		showThinking := false
		if v, ok := cfg["show_thinking"].(bool); ok {
			showThinking = v
		}
		showSideStatus := true
		if v, ok := cfg["show_side_status"].(bool); ok {
			showSideStatus = v
		}
		workmode, _ := cfg["workmode"].(string)
		poolSize, _ := cfg["pool_size"].(int)
		toolParallelism, _ := cfg["tool_parallelism"].(int)
		temperature, _ := cfg["temperature"].(float64)
		var tempFor func(string) float64
		if f, ok := cfg["temp_for"].(func(string) float64); ok {
			tempFor = f
		}
		var reasoningEffortFor func(string) string
		if f, ok := cfg["reasoning_effort_for"].(func(string) string); ok {
			reasoningEffortFor = f
		}
		var thinkingFor func(string) bool
		if f, ok := cfg["thinking_for"].(func(string) bool); ok {
			thinkingFor = f
		}
		reasoningEffort, _ := cfg["reasoning_effort"].(string)
		thinking, _ := cfg["thinking"].(bool)
		var logger *zap.Logger
		if l, ok := cfg["logger"].(*zap.Logger); ok {
			logger = l
		}
		var toolReg *tool.Registry
		if tr, ok := cfg["tool_registry"].(*tool.Registry); ok {
			toolReg = tr
		}
		compMaxTokens, _ := cfg["compaction.max_tokens"].(int)
		var getCompletions func(string) []string
		if f, ok := cfg["get_completions"].(func(string) []string); ok {
			getCompletions = f
		}
		tui := NewTUI(modelName, showTools, showThinking, showSideStatus, workmode, poolSize, toolParallelism, temperature, tempFor, reasoningEffort, reasoningEffortFor, thinking, thinkingFor, compMaxTokens, logger, toolReg)
		tui.getCompletions = getCompletions
		if m, ok := cfg["memory"].(memory.Memory); ok {
			tui.memory = m
		}
		if v, ok := cfg["history_auto_restore"].(bool); ok {
			tui.historyAutoRestore = v
		}
		// Apply the user's TUI theme (active name + named palettes) from
		// config.yaml's tui.theme. Falls back to the built-in default theme.
		themeConfig, _ := cfg["theme"].(map[string]any)
		tui.themeConfig = themeConfig
		applyTheme(strVal(themeConfig, "active"), themeConfig)
		return tui, nil
	})
}

type TUI struct {
	*transport.SessionHolder
	id                 string
	program            *tea.Program
	pendingAgentIO     *agentio.AgentIO
	priority           bool
	msgChan            chan userInput
	permCh             chan string
	ctx                context.Context
	cancel             context.CancelFunc
	mu                 sync.Mutex
	agentName          string
	modelName          string
	username           string
	showTools          bool
	showThinking       bool
	showSideStatus     bool
	workmode           string
	version            string
	poolSize           int
	toolParallelism    int
	getCompletions     func(string) []string
	temperature        float64
	tempFor            func(string) float64
	reasoningEffort    string
	reasoningEffortFor func(string) string
	thinking           bool
	thinkingFor        func(string) bool
	compMaxTokens      int
	themeConfig        map[string]any
	limiter            *limit.Limiter
	logger             *zap.Logger
	toolReg            *tool.Registry
	memory             memory.Memory
	historyAutoRestore bool
}

func NewTUI(modelName string, showTools, showThinking, showSideStatus bool, workmode string, poolSize, toolParallelism int, temperature float64, tempFor func(string) float64, reasoningEffort string, reasoningEffortFor func(string) string, thinking bool, thinkingFor func(string) bool, compMaxTokens int, logger *zap.Logger, toolReg *tool.Registry) *TUI {
	ctx, cancel := context.WithCancel(context.Background())
	username := os.Getenv("USER")
	return &TUI{
		SessionHolder:      transport.NewSessionHolder(nil),
		id:                 "tui",
		msgChan:            make(chan userInput, 1),
		ctx:                ctx,
		cancel:             cancel,
		agentName:          "Dolphin",
		modelName:          modelName,
		username:           username,
		version:            common.Version,
		showTools:          showTools,
		showThinking:       showThinking,
		showSideStatus:     showSideStatus,
		workmode:           workmode,
		poolSize:           poolSize,
		toolParallelism:    toolParallelism,
		temperature:        temperature,
		tempFor:            tempFor,
		reasoningEffort:    reasoningEffort,
		reasoningEffortFor: reasoningEffortFor,
		thinking:           thinking,
		thinkingFor:        thinkingFor,
		compMaxTokens:      compMaxTokens,
		logger:             logger,
		toolReg:            toolReg,
	}
}

func (t *TUI) ID() string               { return t.id }
func (t *TUI) Context() string          { return "" }
func (t *TUI) Tools() []common.ToolDesc { return nil }
func (t *TUI) Flush() error {
	if t.program != nil {
		t.program.Send(flushMsg{})
	}
	return nil
}

func (t *TUI) Capability() transport.Capability {
	return transport.Capability{
		Interactive:        true,
		Streamable:         true,
		NestRead:           true,
		RenderTextMarkdown: "markdown",
	}
}

func (t *TUI) Start(_ context.Context) error {
	m := newModel()
	m.msgChan = t.msgChan
	m.username = t.username
	m.agentName = t.agentName
	m.modelName = t.modelName
	m.showTools = t.showTools
	m.showThinking = t.showThinking
	m.showSideStatus = t.showSideStatus
	m.workmode = t.workmode
	m.poolSize = t.poolSize
	m.temperature = t.temperature
	m.tempFor = t.tempFor
	m.reasoningEffort = t.reasoningEffort
	m.reasoningEffortFor = t.reasoningEffortFor
	m.thinkingEnabled = t.thinking
	m.thinkingFor = t.thinkingFor
	m.compMaxTokens = int64(t.compMaxTokens)
	m.getCompletions = t.getCompletions
	m.version = t.version
	m.toolParallelism = t.toolParallelism
	m.themeConfig = t.themeConfig

	// Set up callbacks for model → TUI communication.
	m.setPriority = func() {
		t.mu.Lock()
		t.priority = true
		t.mu.Unlock()
	}
	m.shutdown = t.cancel

	// Wire suggest responder so the suggest tool blocks for user input.
	tool.SuggestResponder = func(text string, options []string, multi bool, ch chan string) {
		t.program.Send(suggestRequestMsg{text: text, options: options, multi: multi, ch: ch})
	}

	t.program = tea.NewProgram(m, tea.WithContext(t.ctx), tea.WithoutSignalHandler())

	// Start the event loop first — Send() blocks until Run() consumes.
	go func() {
		_, err := t.program.Run()
		if err != nil && t.logger != nil {
			t.logger.Error("tui program exited with error", zap.Error(err))
		}
	}()

	// Now that Run() is consuming, it's safe to send deferred messages.
	t.mu.Lock()
	if t.pendingAgentIO != nil {
		t.program.Send(setAgentIOMsg{a: t.pendingAgentIO})
		t.pendingAgentIO = nil
	}
	t.mu.Unlock()

	// Restore conversation history from the active session so the TUI
	// shows the previous conversation immediately on restart.
	// Gated by tui.history_auto_restore (config.yaml, default false).
	if t.historyAutoRestore && t.memory != nil {
		s := t.Session()
		if s == nil {
			t.logger.Info("history restore: no active session")
		} else if msgs, err := t.memory.Read(t.ctx, s.ID, -maxHistoryRestore, 0); err != nil {
			t.logger.Warn("history restore: read error", zap.String("session", s.ID), zap.Error(err))
		} else if len(msgs) == 0 {
			t.logger.Info("history restore: empty", zap.String("session", s.ID))
		} else {
			entries := messagesToEntries(msgs, t.showTools, t.showThinking)
			t.logger.Info("history restore: loaded", zap.String("session", s.ID), zap.Int("msgs", len(msgs)), zap.Int("entries", len(entries)))
			if len(entries) > 0 {
				t.program.Send(historyMsg{entries: entries})
			}
		}
	}

	return nil
}

func (t *TUI) Read(ctx context.Context) (transport.Input, error) {
	select {
	case in := <-t.msgChan:
		t.syncSession()
		return transport.Input{Text: in.text, Parts: in.parts}, nil
	case <-ctx.Done():
		return transport.Input{}, ctx.Err()
	case <-t.ctx.Done():
		return transport.Input{}, t.ctx.Err()
	}
}

func (t *TUI) SetAgentIO(a *agentio.AgentIO) {
	t.mu.Lock()
	t.pendingAgentIO = a
	t.mu.Unlock()
	if t.program != nil {
		t.program.Send(setAgentIOMsg{a: a})
	}
}

func (t *TUI) IsPriority() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.priority
}

func (t *TUI) ResetPriority() {
	t.mu.Lock()
	t.priority = false
	t.mu.Unlock()
}

func (t *TUI) SetLimiter(l *limit.Limiter) {
	t.limiter = l
}

func (t *TUI) syncSession() {
	s := t.Session()
	if s == nil || t.program == nil {
		return
	}
	t.program.Send(sessionMsg{id: s.ID})
	input, _ := s.Get("input_tokens").(int)
	output, _ := s.Get("output_tokens").(int)
	rounds, _ := s.Get("rounds").(int)

	toolCalls, _ := s.Get("tool_calls").(int)
	msg := usageMsg{inputTokens: input, outputTokens: output, rounds: rounds, toolCalls: toolCalls, compMaxTokens: int64(t.compMaxTokens)}

	if t.limiter != nil {
		cfg := t.limiter.Config()
		store := t.limiter.Store()
		msg.hardReqs = limit.ReadHardLimit(cfg, "llm.limit.max_requests")
		msg.hardTokens = limit.ReadHardLimit(cfg, "llm.limit.max_total_tokens")
		msg.softReqs = limit.ReadSoftLimit(cfg, "llm.limit.max_requests")
		msg.softTokens = limit.ReadSoftLimit(cfg, "llm.limit.max_total_tokens")
		msg.reqs, _ = store.Get("llm.requests")
		msg.tokens, _ = store.Get("llm.total_tokens")
	}

	t.program.Send(msg)

	// Also send MCP tool count for the status bar.
	if t.toolReg != nil && t.program != nil {
		ctx, cancel := context.WithTimeout(t.ctx, 2*time.Second)
		defs, err := t.toolReg.List(ctx)
		cancel()
		if err == nil {
			t.program.Send(mcpCountMsg{count: len(defs)})
		}
	}
}

var _ transport.IO = (*TUI)(nil)

func (t *TUI) Write(_ context.Context, text string) error {
	if t.program != nil {
		t.program.Send(contentMsg{text: text})
	}
	return nil
}

func (t *TUI) WriteThinking(_ context.Context, text string) error {
	if t.program != nil {
		t.program.Send(thinkingMsg{text: text})
	}
	return nil
}

func (t *TUI) WriteToolCall(_ context.Context, call types.ToolCall) error {
	if t.program != nil {
		t.program.Send(toolCallMsg{call: call})
	}
	return nil
}

func (t *TUI) WriteToolResult(_ context.Context, result types.ToolResult) error {
	if t.program != nil {
		t.program.Send(toolResultMsg{result: result})
	}
	return nil
}

func (t *TUI) Error(_ context.Context, err error) error {
	if t.program != nil {
		t.program.Send(errorMsg{text: err.Error()})
	}
	return nil
}

func (t *TUI) NotifyModelChange(name string) {
	if t.program != nil {
		t.program.Send(modelChangeMsg{name: name})
	}
}

func (t *TUI) NotifySessionID(id string) {
	if t.program != nil {
		t.program.Send(sessionMsg{id: id})
	}
}

func (t *TUI) Close() error {
	t.cancel()
	if t.program != nil {
		t.program.Send(tea.Quit())
	}
	return nil
}

func (t *TUI) RequestPermission(ctx context.Context, prompt string) (transport.PermissionResult, error) {
	ch := make(chan string, 1)
	t.mu.Lock()
	t.permCh = ch
	t.mu.Unlock()

	if t.program != nil {
		t.program.Send(permRequestMsg{prompt: prompt, ch: ch})
	}

	var reply string
	select {
	case reply = <-ch:
	case <-t.ctx.Done():
		t.mu.Lock()
		t.permCh = nil
		t.mu.Unlock()
		return transport.PermissionDenied, t.ctx.Err()
	case <-ctx.Done():
		t.mu.Lock()
		t.permCh = nil
		t.mu.Unlock()
		return transport.PermissionDenied, ctx.Err()
	}

	t.mu.Lock()
	t.permCh = nil
	t.mu.Unlock()

	switch reply {
	case "once":
		return transport.PermissionOnce, nil
	case "always":
		return transport.PermissionAlways, nil
	case "abort":
		return transport.PermissionAbort, nil
	default:
		return transport.PermissionDenied, nil
	}
}

// Confirm asks the user a yes/no question by reusing the permission dialog
// (y/a → yes, n/esc/abort → no).
func (t *TUI) Confirm(ctx context.Context, prompt string) (bool, error) {
	res, err := t.RequestPermission(ctx, prompt)
	if err != nil {
		return false, err
	}
	return res == transport.PermissionOnce || res == transport.PermissionAlways, nil
}
