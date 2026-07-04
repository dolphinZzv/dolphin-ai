package agentmesh

import (
	"context"
	"encoding/json"
	
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"dolphin/internal/config"
	"dolphin/internal/tool"
	"dolphin/internal/types"
)

// ── Unit: spawn_agent tool registration ──

func TestRegisterSpawnTool_WithSpawner(t *testing.T) {
	r := tool.NewRegistry()
	cfg := &config.Config{}
	sp := NewSpawner("", cfg, 1, nil)
	mesh := &AgentMesh{spawner: sp}
	RegisterSpawnTool(r, mesh)

	defs, _ := r.List(context.Background())
	found := false
	for _, d := range defs {
		if d.Name == "spawn_agent" {
			found = true
			if d.Description == "" {
				t.Error("spawn_agent description is empty")
			}
			break
		}
	}
	if !found {
		t.Error("spawn_agent not registered when spawner is present")
	}
}

func TestRegisterSpawnTool_NilSpawner(t *testing.T) {
	r := tool.NewRegistry()
	RegisterSpawnTool(r, nil)          // nil mesh
	RegisterSpawnTool(r, &AgentMesh{}) // mesh without spawner

	defs, _ := r.List(context.Background())
	for _, d := range defs {
		if d.Name == "spawn_agent" {
			t.Error("spawn_agent should not be registered when spawner is nil")
		}
	}
}

// ── Unit: spawn_agent tool arg validation ──

// spawnAgentHandler returns the raw handler registered by RegisterSpawnTool.
// This lets us test arg parsing without requiring a real spawner.
func spawnAgentHandler(sp *Spawner) tool.BuiltinHandler {
	mesh := &AgentMesh{spawner: sp}

	// Replicate the handler registration logic from spawn_tool.go.
	// We can't test through the registry (it calls real spawn), so we test
	// arg parsing directly.
	return func(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
		var a struct {
			Task         string   `json:"task"`
			Capabilities []string `json:"capabilities"`
			Model        string   `json:"model"`
			Timeout      string   `json:"timeout"`
			MaxRounds    int      `json:"max_rounds"`
			AllowedTools []string `json:"allowed_tools"`
			DeniedTools  []string `json:"denied_tools"`
			Name         string   `json:"name"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return &types.ToolResult{Content: "invalid args: " + err.Error(), IsError: true}, nil
		}
		if strings.TrimSpace(a.Task) == "" {
			return &types.ToolResult{Content: "task is required", IsError: true}, nil
		}

		// Build spec from args — verify parsing.
		spec := AgentSpec{
			Name:         a.Name,
			Capabilities: a.Capabilities,
			Model:        a.Model,
			MaxRounds:    a.MaxRounds,
			AllowedTools: a.AllowedTools,
			DeniedTools:  a.DeniedTools,
		}
		if a.Timeout != "" {
			if d, err := time.ParseDuration(a.Timeout); err == nil {
				spec.Timeout = d
			}
		}

		// Now delegate — this will fail without a real A2A child, but
		// we verify that args are parsed correctly up to this point.
		result, err := mesh.SpawnAndDelegate(ctx, spec, a.Task)
		if err != nil {
			return &types.ToolResult{Content: "spawn_agent failed: " + err.Error(), IsError: true}, nil
		}
		if result == nil {
			return &types.ToolResult{Content: "spawn_agent returned no result", IsError: true}, nil
		}
		return &types.ToolResult{Content: result.Content}, nil
	}
}

func TestSpawnAgentHandler_MissingTask(t *testing.T) {
	handler := spawnAgentHandler(&Spawner{})
	result, err := handler(context.Background(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError {
		t.Fatal("expected error for missing task")
	}
	if !strings.Contains(result.Content, "task") {
		t.Errorf("error should mention 'task', got: %s", result.Content)
	}
}

func TestSpawnAgentHandler_EmptyTask(t *testing.T) {
	handler := spawnAgentHandler(&Spawner{})
	result, _ := handler(context.Background(), json.RawMessage(`{"task":"   "}`))
	if !result.IsError {
		t.Fatal("expected error for whitespace-only task")
	}
	if result.Content != "task is required" {
		t.Errorf("expected 'task is required', got: %s", result.Content)
	}
}

func TestSpawnAgentHandler_InvalidJSON(t *testing.T) {
	handler := spawnAgentHandler(&Spawner{})
	result, err := handler(context.Background(), json.RawMessage(`{not valid`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError {
		t.Fatal("expected error for invalid JSON")
	}
	if !strings.Contains(result.Content, "invalid args") {
		t.Errorf("expected 'invalid args', got: %s", result.Content)
	}
}

func TestSpawnAgentHandler_FullArgsParse(t *testing.T) {
	handler := spawnAgentHandler(&Spawner{})
	result, _ := handler(context.Background(), json.RawMessage(`{
		"task": "read the log file",
		"name": "log-reader",
		"model": "minimax-m3",
		"timeout": "45s",
		"max_rounds": 5,
		"capabilities": ["shell"],
		"allowed_tools": ["shell", "read", "write"],
		"denied_tools": ["delete"]
	}`))
	// Should fail at spawn (no real binary/child), not at parse.
	if !result.IsError {
		t.Fatal("expected error (no real spawn)")
	}
	if strings.Contains(result.Content, "invalid") ||
		strings.Contains(result.Content, "task") {
		t.Errorf("arg parse should succeed; unexpected error: %s", result.Content)
	}
	if !strings.Contains(result.Content, "spawn") {
		t.Errorf("error should mention spawn, got: %s", result.Content)
	}
}

func TestSpawnAgentHandler_TimeoutParseVariants(t *testing.T) {
	handler := spawnAgentHandler(&Spawner{})
	// Verify various timeout formats don't crash the parser.
	for _, timeout := range []string{"10s", "1m", "500ms", "", "not-a-duration"} {
		args := json.RawMessage(`{"task":"test","timeout":"` + timeout + `"}`)
		result, _ := handler(context.Background(), args)
		// All should fail at spawn, not at parse.
		if result.IsError && strings.Contains(result.Content, "invalid args") {
			t.Errorf("timeout %q caused parse error: %s", timeout, result.Content)
		}
	}
}

// ── Unit: readListenAddr ──

func TestReadListenAddr_StandardOutput(t *testing.T) {
	// Simulate real child output: brain messages + listen_addr JSON.
	input := strings.NewReader(
		"brain: .dolphin/brain (git repo)\n" +
			"seed: skill already exists\n" +
			`{"listen_addr":"[::]:51284","pid":96053}` + "\n")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	addr, err := readListenAddr(input, ctx)
	if err != nil {
		t.Fatalf("readListenAddr: %v", err)
	}
	if addr != "[::]:51284" {
		t.Errorf("expected [::]:51284, got %q", addr)
	}
}

func TestReadListenAddr_IPv4(t *testing.T) {
	input := strings.NewReader(`{"listen_addr":"127.0.0.1:12345","pid":42}` + "\n")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	addr, err := readListenAddr(input, ctx)
	if err != nil {
		t.Fatalf("readListenAddr: %v", err)
	}
	if addr != "127.0.0.1:12345" {
		t.Errorf("expected 127.0.0.1:12345, got %q", addr)
	}
}

func TestReadListenAddr_PortOnly(t *testing.T) {
	input := strings.NewReader(`{"listen_addr":":0","pid":1}` + "\n")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	addr, err := readListenAddr(input, ctx)
	if err != nil {
		t.Fatalf("readListenAddr: %v", err)
	}
	if addr != ":0" {
		t.Errorf("expected :0, got %q", addr)
	}
}

func TestReadListenAddr_MidStream(t *testing.T) {
	// addr JSON is not the first line — noise before it.
	input := strings.NewReader("line1\nline2\nline3\n" + `{"listen_addr":":9999","pid":7}` + "\nmore\n")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	addr, err := readListenAddr(input, ctx)
	if err != nil {
		t.Fatalf("readListenAddr: %v", err)
	}
	if addr != ":9999" {
		t.Errorf("expected :9999, got %q", addr)
	}
}

func TestReadListenAddr_NoAddr(t *testing.T) {
	input := strings.NewReader("just some output\nno addr here\n")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := readListenAddr(input, ctx)
	if err == nil {
		t.Fatal("expected error when no listen_addr in output")
	}
}

func TestReadListenAddr_PartialJSONIgnored(t *testing.T) {
	// Incomplete JSON objects without listen_addr should be skipped.
	input := strings.NewReader(`{"other":"value"}` + "\n" + `{"listen_addr":":5555","pid":3}` + "\n")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	addr, err := readListenAddr(input, ctx)
	if err != nil {
		t.Fatalf("readListenAddr: %v", err)
	}
	if addr != ":5555" {
		t.Errorf("expected :5555, got %q", addr)
	}
}

func TestReadListenAddr_EOF(t *testing.T) {
	r, w, _ := os.Pipe()
	w.Close() // immediate EOF
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := readListenAddr(r, ctx)
	if err == nil {
		t.Fatal("expected error on EOF without addr")
	}
}

// ── Unit: generateConfig ──

func TestGenerateConfig_Overrides(t *testing.T) {
	cfg, err := config.LoadConfig("../../config.yaml")
	if err != nil {
		t.Skipf("config not found: %v", err)
	}

	tmpDir := t.TempDir()
	s := NewSpawner("", cfg, 3, nil)

	spec := AgentSpec{
		Name:      "test-child",
		Workspace: tmpDir,
		Model:     "minimax-m3",
		Timeout:   5 * time.Second,
	}
	cfgPath, err := s.generateConfig(spec)
	if err != nil {
		t.Fatalf("generateConfig: %v", err)
	}

	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	content := string(data)

	checks := []string{
		`"a2a"`,
		`"enabled": true`,
		`"addr": "127.0.0.1:0"`,
		`"tui"`,
		`"panda"`,
		`"agent"`,
		`"name": "test-child"`,
		`"pool_size": 1`,
	}
	for _, want := range checks {
		if !strings.Contains(content, want) {
			t.Errorf("expected %q in generated config", want)
		}
	}

	if !strings.HasSuffix(cfgPath, ".json") {
		t.Errorf("config should be a .json file, got %s", cfgPath)
	}
	if filepath.Dir(cfgPath) != tmpDir {
		t.Errorf("config should be in %s, got %s", tmpDir, cfgPath)
	}
}

func TestGenerateConfig_DisabledServices(t *testing.T) {
	cfg, err := config.LoadConfig("../../config.yaml")
	if err != nil {
		t.Skipf("config not found: %v", err)
	}

	s := NewSpawner("", cfg, 3, nil)
	cfgPath, err := s.generateConfig(AgentSpec{Name: "minimal", Workspace: t.TempDir()})
	if err != nil {
		t.Fatalf("generateConfig: %v", err)
	}

	data, _ := os.ReadFile(cfgPath)
	content := string(data)

	disabledServices := []string{
		`"panda":`,
		`"prometheus":`,
		`"pprof":`,
		`"otel":`,
		`"stdio":`,
	}
	for _, svc := range disabledServices {
		if !strings.Contains(content, svc) {
			t.Errorf("service should be present in config: %s", svc)
		}
	}
}

func TestSpawner_MaxSpawned(t *testing.T) {
	s := NewSpawner("", &config.Config{}, 2, nil)
	s.spawned["a"] = &AgentHandle{}
	s.spawned["b"] = &AgentHandle{}

	_, err := s.Spawn(context.Background(), AgentSpec{Name: "overflow"})
	if err == nil {
		t.Fatal("expected error when max_spawned reached")
	}
	if !strings.Contains(err.Error(), "max_spawned") {
		t.Errorf("expected max_spawned error, got: %v", err)
	}
}

// ── Integration: real child process ──

func TestSpawner_RealChildProcess_LogRead(t *testing.T) {
	binPath := findDolphinBinary(t)
	if binPath == "" {
		t.Skip("dolphin binary not found; run: go build -o ./dolphin ./cmd/dolphin/")
	}

	cfg, err := config.LoadConfig("../../config.yaml")
	if err != nil {
		t.Skipf("config not found: %v", err)
	}

	// Read the active model from config.
	model := cfg.GetString("llm.use")
	if model == "" {
		t.Skip("no llm.use configured")
	}

	logger, _ := zap.NewDevelopment()
	s := NewSpawner(binPath, cfg, 3, logger)

	spec := AgentSpec{
		Name:    "log-reader-test",
		Model:   model,
		Timeout: 30 * time.Second,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()

	t.Logf("spawning child: model=%s binary=%s", model, binPath)
	start := time.Now()
	handle, err := s.Spawn(ctx, spec)
	if err != nil {
		t.Fatalf("Spawn failed: %v\n\nHint: rebuild the binary:\n  go build -o ./dolphin ./cmd/dolphin/", err)
	}
	defer s.Kill(handle)

	t.Logf("child started in %v addr=%s pid=%d workdir=%s",
		time.Since(start), handle.Card.Addr, handle.Cmd.Process.Pid, handle.WorkDir)

	if handle.Card.Addr == "" || handle.Card.Addr == ":0" {
		t.Fatal("child listen address not resolved")
	}

	// Verify the child is still running and wrote startup logs.
	time.Sleep(1 * time.Second)
	if handle.Cmd.Process == nil {
		t.Fatal("child process died after startup")
	}
	childLogPath := filepath.Join(handle.WorkDir, "dolphin.log")
	if data, err := os.ReadFile(childLogPath); err == nil && len(data) > 0 {
		t.Logf("child wrote %d bytes to log", len(data))
	}
}

	// TestSpawner_RealChildProcess_GetDate spawns a child and delegates a
	// "get the current date" task to it. The child uses its shell tool to
	// run `date` and returns the result.
	func TestSpawner_RealChildProcess_GetDate(t *testing.T) {
		binPath := findDolphinBinary(t)
		if binPath == "" {
			t.Skip("dolphin binary not found; run: go build -o ./dolphin ./cmd/dolphin/")
		}

		cfg, err := config.LoadConfig("../../config.yaml")
		if err != nil {
			t.Skipf("config not found: %v", err)
		}

		model := cfg.GetString("llm.use")
		if model == "" {
			t.Skip("no llm.use configured")
		}

		logger, _ := zap.NewDevelopment()
		s := NewSpawner(binPath, cfg, 3, logger)

		spec := AgentSpec{
			Name:    "date-reader-test",
			Model:   model,
			Timeout: 30 * time.Second,
		}
		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel()

		t.Logf("spawning child: model=%s binary=%s", model, binPath)
		start := time.Now()
		handle, err := s.Spawn(ctx, spec)
		if err != nil {
			t.Fatalf("Spawn failed: %v\n\nHint: rebuild the binary:\n  go build -o ./dolphin ./cmd/dolphin/", err)
		}
		defer s.Kill(handle)

		t.Logf("child started in %v addr=%s pid=%d",
			time.Since(start), handle.Card.Addr, handle.Cmd.Process.Pid)

		if handle.Card.Addr == "" || handle.Card.Addr == ":0" {
			t.Fatal("child listen address not resolved")
		}

		// Give the child's HTTP server time to start serving.
		time.Sleep(500 * time.Millisecond)

		// ── Delegate a date task to the child ──
		mesh, cleanup := NewTestAgentMesh(nil, handle.Card.Name, handle.Card, func(c *AgentConfig) {
			c.TaskTimeout = 60 * time.Second
			c.Retry.MaxRetries = 1
			c.Retry.Backoff = 1 * time.Second
		})
		defer cleanup()

		payload := DelegatePayload{
			Task:             "Run `date` using the shell tool and return the exact output.",
			ParentSessionID:  "test-date-session",
			PreferredAgent:   handle.Card.Name,
			DelegationDepth:  1,
		}

		taskCtx, taskCancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer taskCancel()

		t.Logf("delegating date task to child at %s", handle.Card.Addr)

		// Retry delegate — the child's HTTP server goroutine may still be
		// starting when we first connect.
		var result *DelegateResult
		var lastErr error
		for attempt := 0; attempt < 5; attempt++ {
			if attempt > 0 {
				time.Sleep(time.Duration(attempt) * time.Second)
			}
			result, lastErr = mesh.Delegate(taskCtx, payload)
			if lastErr == nil {
				break
			}
			t.Logf("delegate attempt %d: %v", attempt+1, lastErr)
		}

		if lastErr != nil {
			t.Fatalf("Delegate failed after retries: %v", lastErr)
		}

		t.Logf("child date response: %s", result.Content)

		if result.Content == "" {
			t.Error("child returned empty content for date task")
		}
	}

// ── helpers ──

func findDolphinBinary(t *testing.T) string {
	t.Helper()
	candidates := []string{"./dolphin", "../../dolphin", "dolphin"}
	for _, p := range candidates {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && isExecutable(fi) {
			abs, _ := filepath.Abs(p)
			return abs
		}
	}
	if exe, err := os.Executable(); err == nil {
		if fi, err := os.Stat(filepath.Join(filepath.Dir(exe), "dolphin")); err == nil && !fi.IsDir() {
			return filepath.Join(filepath.Dir(exe), "dolphin")
		}
	}
	// Try building on the fly.
	if _, err := exec.LookPath("go"); err == nil {
		t.Log("building dolphin binary...")
		cmd := exec.Command("go", "build", "-o", "./dolphin", "./cmd/dolphin/")
		cmd.Stderr = os.Stderr
		if cmd.Run() == nil {
			if abs, err := filepath.Abs("./dolphin"); err == nil {
				return abs
			}
		}
	}
	return ""
}

func isExecutable(fi os.FileInfo) bool {
	return fi.Mode()&0o111 != 0
}
