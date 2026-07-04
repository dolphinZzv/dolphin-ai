package agentmesh

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"go.uber.org/zap"

	"dolphin/internal/config"
	"dolphin/internal/tool"
	"dolphin/internal/types"
)

func TestRegisterDelegateTool_covers_i18n(t *testing.T) {
	r := tool.NewRegistry()
	RegisterDelegateTool(r, nil)

	ctx := context.Background()
	defs, err := r.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range defs {
		if d.Name == "delegate_to_agent" {
			found = true
			if d.Description == "" {
				t.Error("delegate_to_agent has empty description")
			}
			break
		}
	}
	if !found {
		t.Fatal("delegate_to_agent not registered")
	}

	// Execute with nil mesh → error
	res, err := r.Execute(ctx, types.ToolCall{Name: "delegate_to_agent", Arguments: `{"task":"hello"}`})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Error("expected error from nil mesh")
	}
}

func TestRegisterSpawnTool_skips_nil_spawner(t *testing.T) {
	r := tool.NewRegistry()
	RegisterSpawnTool(r, nil)          // nil mesh → skip
	RegisterSpawnTool(r, &AgentMesh{}) // no spawner → skip

	ctx := context.Background()
	defs, _ := r.List(ctx)
	for _, d := range defs {
		if d.Name == "spawn_agent" {
			t.Error("spawn_agent should not register when spawner is nil")
		}
	}
}

func TestExecuteDelegate_disabled_mesh(t *testing.T) {
	mesh := &AgentMesh{}
	res, err := executeDelegate(context.Background(), mesh, json.RawMessage(`{"task":"hello"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Error("expected error from disabled mesh")
	}
	if res.Content != "agent mesh is disabled; cannot delegate" {
		t.Errorf("unexpected content: %q", res.Content)
	}
}

func TestExecuteDelegate_invalid_json(t *testing.T) {
	mesh := &AgentMesh{}
	res, err := executeDelegate(context.Background(), mesh, json.RawMessage(`bad`))
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Error("expected error for invalid JSON")
	}
}

func TestLoadFiles_covers_missing(t *testing.T) {
	files := loadFiles([]string{"/nonexistent/file.txt"})
	if len(files) != 1 || files[0].Mode != FileReference {
		t.Error("expected FileReference for missing file")
	}
}

func TestLoadFiles_covers_small(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "test.txt")
	if err := os.WriteFile(p, []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}
	files := loadFiles([]string{p})
	if len(files) != 1 || files[0].Mode != FileInline || files[0].Content != "hello" {
		t.Error("expected FileInline for small file")
	}
}

func TestExecuteDelegate_sync_through_registry(t *testing.T) {
	// Use the registered delegate_to_agent tool through a full RoundTrip.
	mock := NewMockA2AServer(StaticHandler(
		AgentCard{Name: "worker", Capabilities: []string{"build"}, Status: AgentRunning, MaxLoad: 5, ProtoVersion: 2},
		&DelegateResult{TaskID: "t1", Status: DelegateCompleted, Content: "done", Rounds: 1},
	))
	defer mock.Close()
	card := DefaultMockCard("worker", mock.Addr())
	card.Capabilities = []string{"build"}
	mesh, cleanup := NewTestAgentMesh(mock, "moderator", card)
	defer cleanup()

	regCard := card
	regCard.Addr = mock.Addr()
	mesh.Register(regCard)

	r := tool.NewRegistry()
	RegisterDelegateTool(r, mesh)

	ctx := WithParentSession(context.Background(), "test-session-1")
	res, err := r.Execute(ctx, types.ToolCall{
		Name:      "delegate_to_agent",
		Arguments: `{"task": "build the project", "capabilities": ["build"]}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.Content)
	}
	if res.Content != "done" {
		t.Errorf("expected 'done', got %q", res.Content)
	}
}

func TestExecuteDelegate_empty_task(t *testing.T) {
	mesh := &AgentMesh{}
	res, err := executeDelegate(context.Background(), mesh, json.RawMessage(`{"task":"  "}`))
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Error("expected error for empty task")
	}
}

func TestLoadFiles_covers_large(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "large.bin")
	if err := os.WriteFile(p, make([]byte, 200*1024), 0644); err != nil {
		t.Fatal(err)
	}
	files := loadFiles([]string{p})
	if len(files) != 1 || files[0].Mode != FileReference {
		t.Error("expected FileReference for large file")
	}
}

func TestRegisterSpawnTool_with_spawner(t *testing.T) {
	// Create a mesh with a Spawner so spawn_agent is registered.
	logger := zap.NewNop()
	cfg, _ := config.LoadConfig("testdata/minimal.yaml")
	if cfg == nil {
		cfg = config.LoadConfigFromMap(nil)
	}
	spawner := NewSpawner("", cfg, 1, logger)
	mesh := &AgentMesh{
		spawner: spawner,
		cfg:     AgentConfig{Enabled: true},
		logger:  logger,
	}
	r := tool.NewRegistry()
	RegisterSpawnTool(r, mesh)

	ctx := context.Background()
	defs, err := r.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range defs {
		if d.Name == "spawn_agent" {
			found = true
			if d.Description == "" {
				t.Error("spawn_agent has empty description")
			}
		}
	}
	if !found {
		t.Fatal("spawn_agent not registered when spawner is present")
	}

	// Invoke with full args to cover all parsing paths (timeout, name, etc).
	res, err := r.Execute(ctx, types.ToolCall{
		Name:      "spawn_agent",
		Arguments: `{"task":"test task","timeout":"10s","name":"helper-1","model":"gpt-4","max_rounds":5,"capabilities":["code"],"allowed_tools":["sh"],"denied_tools":["rm"]}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Log("spawn might have succeeded unexpectedly:", res.Content)
	}

	// Invalid JSON → error
	res2, err := r.Execute(ctx, types.ToolCall{Name: "spawn_agent", Arguments: `bad`})
	if err != nil {
		t.Fatal(err)
	}
	if !res2.IsError {
		t.Error("expected error for invalid JSON")
	}

	// Empty task → error
	res3, err := r.Execute(ctx, types.ToolCall{Name: "spawn_agent", Arguments: `{"task":"  "}`})
	if err != nil {
		t.Fatal(err)
	}
	if !res3.IsError {
		t.Error("expected error for empty task")
	}
}
