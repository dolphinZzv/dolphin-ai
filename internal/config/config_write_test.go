package config

import (
	"os"
	"testing"
)

func TestWriteYAMLTools_PreservesComments(t *testing.T) {
	in := []byte(`# Top-level comment
mcp_servers:
  # This is the chick server
  - name: chick
    url: http://example.com/mcp
    headers:
      Authorization: "Bearer xxx"
  # builtin tools
  - name: builtin
    type: builtin
    tools:
      - name: shell
        enabled: true
`)

	c := &Config{configFormat: "yaml", configPath: "/tmp/test_writemcp_comment.yaml"}
	defer os.Remove(c.configPath)
	os.WriteFile(c.configPath, in, 0600)

	tools := []MCPToolEntry{
		{Name: "chick_search", Enabled: true},
		{Name: "chick_noisy", Enabled: false},
	}
	if err := c.WriteMCPServerTools("chick", tools); err != nil {
		t.Fatal(err)
	}

	out, err := os.ReadFile(c.configPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Output with comments:\n%s", string(out))

	// Comments must survive.
	if !contains(string(out), "Top-level comment") {
		t.Error("top-level comment was stripped")
	}
	if !contains(string(out), "This is the chick server") {
		t.Error("chick comment was stripped")
	}
	if !contains(string(out), "builtin tools") {
		t.Error("builtin comment was stripped")
	}
}

func TestWriteYAMLTools_Format(t *testing.T) {
	in := []byte(`mcp_servers:
  - name: builtin
    type: builtin
    tools:
      - name: web_search
        enabled: true
  - name: chick
    url: http://example.com/mcp
    headers:
      Authorization: "Bearer xxx"
`)

	c := &Config{configFormat: "yaml", configPath: "/tmp/test_writemcp.yaml"}
	defer os.Remove(c.configPath)

	// Write input to temp file.
	os.WriteFile(c.configPath, in, 0600)

	tools := []MCPToolEntry{
		{Name: "chick_search", Enabled: true},
		{Name: "chick_analyze", Enabled: true},
	}
	if err := c.WriteMCPServerTools("chick", tools); err != nil {
		t.Fatal(err)
	}

	out, err := os.ReadFile(c.configPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Output:\n%s", string(out))

	// Verify it contains the tools.
	if !contains(string(out), "chick_search") {
		t.Error("output missing chick_search")
	}
	if !contains(string(out), "chick_analyze") {
		t.Error("output missing chick_analyze")
	}
	if !contains(string(out), "enabled: true") {
		t.Error("output missing enabled")
	}
}

func TestWriteJSONTools_Format(t *testing.T) {
	in := []byte(`{"mcp_servers":[{"name":"chick","url":"http://example.com/mcp"}]}`)

	c := &Config{configFormat: "json", configPath: "/tmp/test_writemcp.json"}
	defer os.Remove(c.configPath)

	os.WriteFile(c.configPath, in, 0600)

	tools := []MCPToolEntry{
		{Name: "chick_search", Enabled: true},
		{Name: "chick_analyze", Enabled: false},
	}
	if err := c.WriteMCPServerTools("chick", tools); err != nil {
		t.Fatal(err)
	}

	out, err := os.ReadFile(c.configPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Output:\n%s", string(out))

	if !contains(string(out), "chick_search") {
		t.Error("output missing chick_search")
	}
	if !contains(string(out), `"enabled": true`) {
		t.Error("output missing enabled")
	}
}

func TestWriteMCPServerTools_NotFound(t *testing.T) {
	c := &Config{configFormat: "yaml", configPath: "/tmp/test_nonexist.yaml"}
	defer os.Remove(c.configPath)

	os.WriteFile(c.configPath, []byte(`mcp_servers: []`), 0600)

	err := c.WriteMCPServerTools("nonexistent", []MCPToolEntry{{Name: "t", Enabled: true}})
	if err == nil {
		t.Fatal("expected error for missing server entry")
	}
}

func TestWriteMCPServerTools_NoConfigPath(t *testing.T) {
	c := &Config{} // no configPath
	err := c.WriteMCPServerTools("test", []MCPToolEntry{{Name: "t", Enabled: true}})
	if err != nil {
		t.Fatalf("expected no-op, got: %v", err)
	}
}

func TestWriteMCPServerTools_EmptyTools(t *testing.T) {
	c := &Config{configPath: "/tmp/test.yaml"}
	err := c.WriteMCPServerTools("test", nil)
	if err != nil {
		t.Fatalf("expected no-op for empty tools, got: %v", err)
	}
}

func TestWriteYAMLTools_MergePreservesExistingFields(t *testing.T) {
	// An existing config where the user manually set enabled:false and
	// added SSH fields on a tool. Write-back must not overwrite these.
	in := []byte(`mcp_servers:
  - name: builtin
    type: builtin
    tools:
      - name: shell
        enabled: false
        host: 192.168.1.1
        user: jingdor
      - name: web_search
        enabled: true
`)

	c := &Config{configFormat: "yaml", configPath: "/tmp/test_writemcp_merge.yaml"}
	defer os.Remove(c.configPath)
	os.WriteFile(c.configPath, in, 0600)

	// Simulate: server now also has a new "foo" tool + "shell" still exists.
	tools := []MCPToolEntry{
		{Name: "shell", Enabled: true},      // ← should NOT overwrite enabled:false + SSH
		{Name: "web_search", Enabled: true}, // ← already enabled:true, unchanged
		{Name: "new_tool", Enabled: true},   // ← new, should be added
	}
	if err := c.WriteMCPServerTools("builtin", tools); err != nil {
		t.Fatal(err)
	}

	out, err := os.ReadFile(c.configPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Output (merge):\n%s", string(out))

	// shell must keep enabled: false and SSH fields.
	if !contains(string(out), "enabled: false") {
		t.Error("shell enabled:false was overwritten to true")
	}
	if !contains(string(out), "host: 192.168.1.1") {
		t.Error("shell SSH host was lost")
	}
	if !contains(string(out), "user: jingdor") {
		t.Error("shell SSH user was lost")
	}

	// web_search must stay.
	if !contains(string(out), "web_search") {
		t.Error("web_search was lost")
	}

	// New tool must be added with enabled:true.
	if !contains(string(out), "new_tool") {
		t.Error("new_tool was not added")
	}
}

func contains(s, substr string) bool {
	return len(s) > 0 && len(substr) > 0 && len(s) >= len(substr) && searchStr(s, substr)
}

func searchStr(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}
