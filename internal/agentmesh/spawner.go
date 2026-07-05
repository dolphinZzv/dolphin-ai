package agentmesh

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/rs/xid"
	"go.uber.org/zap"
	"gopkg.in/yaml.v3"

	"dolphin/internal/config"
)

// AgentSpec describes a child agent to spawn.
type AgentSpec struct {
	Name         string
	Capabilities []string
	Model        string            // empty = inherit parent
	Workspace    string            // empty = temp dir
	MaxRounds    int               // 0 = inherit
	AllowedTools []string
	DeniedTools  []string
	Env          map[string]string
	Timeout      time.Duration // spawn readiness timeout, default 10s
}

// AgentHandle is a reference to a spawned child process.
type AgentHandle struct {
	ID       string
	Spec     AgentSpec
	Card     AgentCard
	Cmd      *exec.Cmd
	WorkDir  string
	HealthCh chan AgentStatus
	waitDone chan struct{} // closed when cmd.Wait() returns
	mu       sync.Mutex
	status   AgentStatus
}

// Status returns the last known status of the spawned agent.
func (h *AgentHandle) Status() AgentStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.status
}

func (h *AgentHandle) setStatus(s AgentStatus) {
	h.mu.Lock()
	h.status = s
	h.mu.Unlock()
	select {
	case h.HealthCh <- s:
	default:
	}
}

// Spawner launches child Dolphin processes with dynamically-generated configs.
//
// Phase 2: it derives a child config.yaml from the parent's config (deep-copied
// + overridden), execs the dolphin binary, waits for the child to print its
// listen address on stdout, then registers the child with the AgentMesh.
type Spawner struct {
	binPath string          // dolphin binary path
	baseCfg *config.Config  // parent config (template)
	logger  *zap.Logger

	mu      sync.Mutex
	spawned map[string]*AgentHandle // id → handle
	max     int
}

// NewSpawner builds a Spawner. binPath empty → auto-detect via os.Executable.
func NewSpawner(binPath string, baseCfg *config.Config, max int, logger *zap.Logger) *Spawner {
	if logger == nil {
		logger = zap.NewNop()
	}
	if max <= 0 {
		max = 5
	}
	if binPath == "" {
		if exe, err := os.Executable(); err == nil {
			binPath = exe
		}
	}
	return &Spawner{
		binPath: binPath,
		baseCfg: baseCfg,
		logger:  logger,
		spawned: map[string]*AgentHandle{},
		max:     max,
	}
}

// SpawnAndDelegate spawns a child agent and delegates a task to it. The child
// is killed and cleaned up after the delegation completes (or times out).
func (m *AgentMesh) SpawnAndDelegate(ctx context.Context, spec AgentSpec, task string) (*DelegateResult, error) {
	if m.spawner == nil {
		return nil, &DelegateError{Code: ErrInternal, Message: "spawner not configured"}
	}
	handle, err := m.spawner.Spawn(ctx, spec)
	if err != nil {
		return nil, &DelegateError{Code: ErrInternal, Message: "spawn failed", Cause: err.Error()}
	}
	defer m.spawner.Kill(handle)

	// Register then delegate.
	m.Register(handle.Card)
	defer m.Deregister(handle.Card.Name)

	payload := DelegatePayload{
		Task:             task,
		ParentSessionID:  sessionIDFromCtx(ctx),
		DelegationDepth:  depthFromCtx(ctx) + 1,
		PreferredAgent:   handle.Card.Name,
		Timeout:          "0",
	}
	return m.Delegate(ctx, payload)
}

// Spawn starts a child process and waits for it to report its listen address.
func (s *Spawner) Spawn(ctx context.Context, spec AgentSpec) (*AgentHandle, error) {
	s.mu.Lock()
	if len(s.spawned) >= s.max {
		s.mu.Unlock()
		return nil, fmt.Errorf("spawner: max_spawned (%d) reached", s.max)
	}
	s.mu.Unlock()

	if spec.Name == "" {
		spec.Name = "spawned-" + xid.New().String()
	}
	if spec.Workspace == "" {
		spec.Workspace = filepath.Join(os.TempDir(), "dolphin-spawn", spec.Name)
	}
	if err := os.MkdirAll(spec.Workspace, 0o755); err != nil {
		return nil, fmt.Errorf("spawner: mkdir: %w", err)
	}
	cfgPath, err := s.generateConfig(spec)
	if err != nil {
		return nil, err
	}

	readTimeout := spec.Timeout
	if readTimeout <= 0 {
		readTimeout = 30 * time.Second
	}

	// The child process must outlive Spawn() — rctx is only for the
	// readListenAddr deadline. Using exec.CommandContext(rctx) would kill
	// the child when Spawn returns and rctx is cancelled.
	cmd := exec.CommandContext(ctx, s.binPath, "--config", cfgPath) //nolint:gosec // binPath and cfgPath are controlled by the spawner
	cmd.Dir = spec.Workspace // isolate CWD so CLAUDE.md / AGENTS.md won't leak from parent
	cmd.Env = append(os.Environ(), envSlice(spec.Env)...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("spawner: stdout pipe: %w", err)
	}
	var stderrBuf syncBuffer
	cmd.Stderr = &stderrBuf
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("spawner: start: %w", err)
	}

	rctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	listenAddr, err := readListenAddr(stdout, rctx)
	if err != nil {
		_ = cmd.Process.Kill()
		stderr := strings.TrimSpace(stderrBuf.String())
		if stderr != "" {
			return nil, fmt.Errorf("spawner: child did not report listen addr: %w\nchild stderr: %s", err, stderr)
		}
		return nil, fmt.Errorf("spawner: child did not report listen addr: %w", err)
	}

	card := AgentCard{
		Name:         spec.Name,
		Addr:         listenAddr,
		Capabilities: spec.Capabilities,
		Status:       AgentRunning,
		MaxLoad:      1,
		ProtoVersion: localProto,
	}
	handle := &AgentHandle{
		ID:       xid.New().String(),
		Spec:     spec,
		Card:     card,
		Cmd:      cmd,
		WorkDir:  spec.Workspace,
		HealthCh: make(chan AgentStatus, 4),
	}
	handle.setStatus(AgentRunning)

	s.mu.Lock()
	s.spawned[handle.ID] = handle
	s.mu.Unlock()

	// Reap the process when it exits. Only this goroutine may call
	// cmd.Wait(); Kill() waits on waitDone instead of calling Wait
	// again, because concurrent Wait calls on the same Cmd race.
	handle.waitDone = make(chan struct{})
	go func() {
		defer close(handle.waitDone)
		_ = cmd.Wait()
		handle.setStatus(AgentStopped)
	}()
	return handle, nil
}

// Kill sends SIGTERM, waits a grace period, then SIGKILL. It removes the
// temporary work directory.
func (s *Spawner) Kill(h *AgentHandle) error {
	if h == nil || h.Cmd == nil || h.Cmd.Process == nil {
		return nil
	}
	// Force-kill the child process tree. exec.CommandContext already sends
	// a kill signal when the context is done; this ensures cleanup.
	_ = h.Cmd.Process.Kill()
	select {
	case <-h.waitDone:
	case <-time.After(3 * time.Second):
	}
	s.mu.Lock()
	delete(s.spawned, h.ID)
	s.mu.Unlock()
	if h.WorkDir != "" {
		_ = os.RemoveAll(h.WorkDir)
	}
	return nil
}

// Spawned returns the current set of live spawned handles.
func (s *Spawner) Spawned() []*AgentHandle {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*AgentHandle, 0, len(s.spawned))
	for _, h := range s.spawned {
		out = append(out, h)
	}
	return out
}

// generateConfig writes a child config.yaml derived from the parent config
// with the spec's overrides applied, and returns its path.
func (s *Spawner) generateConfig(spec AgentSpec) (string, error) {
	// Build a nested YAML-friendly config by extracting the LLM provider
	// sections from the parent, then layering child-specific overrides.
	// We use nested maps (not flat dot-notation keys) so viper reads them
	// correctly.
	cfg := s.buildBaseConfig(spec)

	// ── child overrides: disable all transports except A2A ──
	setNested(cfg, []string{"agent", "name"}, spec.Name)
	setNested(cfg, []string{"agent", "workspace"}, spec.Workspace)
	setNested(cfg, []string{"agent", "pool_size"}, 1)
	setNested(cfg, []string{"session", "dir"}, filepath.Join(spec.Workspace, "sessions"))
	setNested(cfg, []string{"log", "file"}, filepath.Join(spec.Workspace, "dolphin.log"))
	setNested(cfg, []string{"log", "compress"}, false)
	setNested(cfg, []string{"tui", "enabled"}, false)
	setNested(cfg, []string{"panda", "enabled"}, false)
	setNested(cfg, []string{"dingtalk", "enabled"}, false)
	setNested(cfg, []string{"wework", "enabled"}, false)
	setNested(cfg, []string{"stdio", "enabled"}, false)
	setNested(cfg, []string{"prometheus", "enabled"}, false)
	setNested(cfg, []string{"pprof", "enabled"}, false)
	setNested(cfg, []string{"otel", "enabled"}, false)
	setNested(cfg, []string{"agents", "enabled"}, true)
	setNested(cfg, []string{"agents", "spawner", "enabled"}, false)
	setNested(cfg, []string{"a2a", "enabled"}, true)
	setNested(cfg, []string{"a2a", "addr"}, "127.0.0.1:0")
	if _, ok := cfg["a2a"].(map[string]any); !ok {
		cfg["a2a"] = map[string]any{}
	}
	cfg["a2a"].(map[string]any)["name"] = spec.Name

	if spec.Model != "" {
		setNested(cfg, []string{"llm", "use"}, spec.Model)
	}
	if spec.MaxRounds > 0 {
		setNested(cfg, []string{"agent", "max_rounds"}, spec.MaxRounds)
	}

	// Set workmode to yolo so shell and other tools auto-execute without
	// interactive permission prompts (A2A transport has no interactive UI).
	setNested(cfg, []string{"agent", "workmode"}, "yolo")

	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return "", fmt.Errorf("spawner: marshal config: %w", err)
	}
	cfgPath := filepath.Join(spec.Workspace, "config.json")
	if err := os.WriteFile(cfgPath, data, 0o600); err != nil {
		return "", fmt.Errorf("spawner: write config: %w", err)
	}
	return cfgPath, nil
}

// buildBaseConfig creates a minimal nested config map, copying only the LLM
// sections from the parent so the child has the same model credentials.
func (s *Spawner) buildBaseConfig(spec AgentSpec) map[string]any {
	cfg := map[string]any{
		"lang": "zh",
		"agent": map[string]any{
			"name":      spec.Name,
			"workspace": spec.Workspace,
			"pool_size": 1,
		},
		"session": map[string]any{
			"type": "wal",
			"dir":  filepath.Join(spec.Workspace, "sessions"),
		},
		"log": map[string]any{
			"level":    "info",
			"file":     filepath.Join(spec.Workspace, "dolphin.log"),
			"compress": false,
		},
		"tool": map[string]any{
			"timeout": "30s",
		},
		"mcp_servers": s.readParentMCPServers(),
	}

	// Extract the LLM section from the parent YAML config file.
	if parentLLM := s.readParentLLM(); len(parentLLM) > 0 {
		cfg["llm"] = parentLLM
	}
	return cfg
}

// readParentMCPServers reads the parent config.yaml and returns the
// mcp_servers list so the child has the same tools (shell, web_search, etc.).
func (s *Spawner) readParentMCPServers() []any {
	data, err := os.ReadFile("config.yaml")
	if err != nil {
		return nil
	}
	var parent map[string]any
	if err := yaml.Unmarshal(data, &parent); err != nil {
		return nil
	}
	if servers, ok := parent["mcp_servers"].([]any); ok {
		return servers
	}
	return nil
}

// readParentLLM reads the parent config.yaml and returns the llm: block.
func (s *Spawner) readParentLLM() map[string]any {
	data, err := os.ReadFile("config.yaml")
	if err != nil {
		return nil
	}
	var parent map[string]any
	if err := yaml.Unmarshal(data, &parent); err != nil {
		return nil
	}
	if llm, ok := parent["llm"].(map[string]any); ok {
		return llm
	}
	return nil
}

// setNested writes val into m following path segments, creating intermediate
// maps as needed.
func setNested(m map[string]any, path []string, val any) {
	if len(path) == 0 || val == nil {
		return
	}
	for i := 0; i < len(path)-1; i++ {
		child, ok := m[path[i]].(map[string]any)
		if !ok {
			child = map[string]any{}
			m[path[i]] = child
		}
		m = child
	}
	m[path[len(path)-1]] = val
}

// readListenAddr scans the child's stdout for a JSON line reporting its
// listen address: {"listen_addr": ":58472", "pid": 12345}.
func readListenAddr(r interface{ Read(p []byte) (int, error) }, ctx context.Context) (string, error) {
	// Line-buffered read with deadline via ctx.
	type result struct {
		addr string
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		buf := make([]byte, 0, 4096)
		tmp := make([]byte, 1024)
		for {
			n, err := r.Read(tmp)
			if n > 0 {
				buf = append(buf, tmp[:n]...)
				// scan complete lines
				for {
					nl := strings.IndexByte(string(buf), '\n')
					if nl < 0 {
						break
					}
					line := string(buf[:nl])
					buf = buf[nl+1:]
					var msg map[string]any
					if json.Unmarshal([]byte(line), &msg) == nil {
						if addr, ok := msg["listen_addr"].(string); ok && addr != "" {
							ch <- result{addr: addr}
							return
						}
					}
				}
			}
			if err != nil {
				ch <- result{err: err}
				return
			}
		}
	}()
	select {
	case res := <-ch:
		return res.addr, res.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func envSlice(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	return out
}

// syncBuffer is a concurrency-safe buffer that implements io.Writer.
// exec.Cmd writes to its Stderr writer from a background goroutine, so
// reading the accumulated output requires synchronization.
type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
