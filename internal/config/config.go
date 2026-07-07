package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config provides dot-notation access to configuration values.
type Config struct {
	values       map[string]any
	configPath   string // path to the config file (empty when loaded from map)
	configFormat string // "yaml" or "json"
}

func LoadConfig(path string) (*Config, error) {
	cfg := defaultConfig()
	cfg.configPath = path

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("config: read %s: %w", path, err)
	}
	var raw map[string]any
	switch ext := filepath.Ext(path); ext {
	case ".json":
		cfg.configFormat = "json"
		if err := json.Unmarshal(data, &raw); err != nil {
			return nil, fmt.Errorf("config: parse %s: %w", path, err)
		}
	default:
		cfg.configFormat = "yaml"
		if err := yaml.Unmarshal(data, &raw); err != nil {
			return nil, fmt.Errorf("config: parse %s: %w", path, err)
		}
	}
	for k, v := range flatten(raw, "") {
		cfg.values[k] = v
	}
	cfg.applyEnvOverrides()
	return cfg, nil
}

func LoadConfigFromMap(values map[string]any) *Config {
	return &Config{values: values}
}

// defaultConfig returns a Config populated with sensible defaults.
func defaultConfig() *Config {
	return &Config{
		values: map[string]any{
			"log.level":                 "info",
			"log.max_size":              100,
			"log.max_backups":           30,
			"log.max_age":               30,
			"log.compress":              true,
			"log.rotate_interval":       "0",
			"tool.timeout":              "30s",
			"agent.name":                "Dolphin",
			"agent.workspace":           ".",
			"agent.workmode":            "default",
			"agent.max_rounds":          100,
			"agent.buffer_size":         1024,
			"permission.file":           "permissions.json",
			"session.window":            40,
			"session.dir":               ".dolphin/sessions",
			"brain.dir":                 ".dolphin/brain",
			"session.dump_dir":          ".dolphin/dumps",
			"session.mode":              "per_transport",
			"agent.pool_size":           1,
			"agent.tool_parallelism":    1,
			"agent.turn_timeout":        "120s",
			"agent.session_gc_interval": "300s",
			"workflow.step_timeout":     "300s",
			"llm.max_tokens":            4096,
			"llm.max_retries":           3,
			"llm.timeout":               "120s",
			// Context compaction: summarize oldest messages when the
			// estimated token count exceeds compaction.max_tokens,
			// keeping the most recent keep_rounds rounds verbatim.
			"compaction.enabled":            true,
			"compaction.max_tokens":         60000,
			"compaction.keep_rounds":        6,
			"compaction.model":              "",
			"compaction.summary_max_tokens": 512,
			"compaction.token_ratio":        4,

			// Dream — offline self-editing system.
			"dream.enabled":                        true,
			"dream.idle_minutes":                   20,
			"dream.exit_idle_minutes":              2,
			"dream.auto_apply":                     true,
			"dream.min_sessions":                   2,
			"dream.min_user_messages":              8,
			"dream.max_consecutive_empty":          3,
			"dream.min_impact_threshold":           0.5,
			"dream.file_cooldown_dreams":           5,
			"dream.max_edits_per_dream":            10,
			"dream.calibration_window":             10,
			"dream.calibration_min_step":           0.05,
			"dream.calibration_confidence_floor":   0.3,
			"dream.calibration_confidence_ceiling": 0.95,
			"dream.reflect_model":                  "",
			"dream.max_reflect_tokens":             2048},
	}
}

// DetectLang attempts to detect the system language from environment variables.
// Returns "en" as fallback if detection fails.
func DetectLang() string {
	lang := os.Getenv("LANG")
	if lang == "" {
		lang = os.Getenv("LC_ALL")
	}
	if lang == "" {
		lang = os.Getenv("LC_MESSAGES")
	}
	if lang == "" {
		return "en"
	}

	// Parse locale string: "zh_CN.UTF-8" → "zh", "en_US.UTF-8" → "en", "ja_JP" → "ja"
	if idx := strings.Index(lang, "_"); idx > 0 {
		return lang[:idx]
	}
	if idx := strings.Index(lang, "."); idx > 0 {
		return lang[:idx]
	}
	return lang
}

// Validate checks required configuration fields and returns an error if any are missing.
func (c *Config) Validate() error {
	if c.GetString("llm.use") == "" {
		return fmt.Errorf("config: missing llm.use")
	}
	return nil
}

// Get returns the raw value for a key, or nil if not set.
func (c *Config) Get(key string) any {
	if c.values == nil {
		return nil
	}
	return c.values[key]
}

func (c *Config) GetString(key string) string {
	v, ok := c.values[key]
	if !ok {
		return ""
	}
	s, _ := v.(string)
	return s
}

// GetStringMap returns all values under the given dot-notation prefix.
// For prefix "a.b", keys "a.b.c" → {"c": value}. Only single-level keys.
func (c *Config) GetStringMap(prefix string) map[string]string {
	result := make(map[string]string)
	prefix += "."
	for _, key := range c.Keys() {
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		suffix := strings.TrimPrefix(key, prefix)
		if strings.Contains(suffix, ".") {
			continue
		}
		if val := c.GetString(key); val != "" {
			result[suffix] = val
		}
	}
	return result
}

func (c *Config) GetInt(key string) int {
	v, ok := c.values[key]
	if !ok {
		return 0
	}
	switch val := v.(type) {
	case int:
		return val
	case float64:
		return int(val)
	case string:
		n, err := strconv.Atoi(val)
		if err == nil {
			return n
		}
		return int(parseHumanCount(val))
	}
	return 0
}

// parseHumanCount parses a human-readable count string like "1k", "2.5m", "3b".
// Supports suffixes: k (thousand), m (million), b (billion), t (trillion).
// Returns 0 for unparseable input.
func parseHumanCount(s string) int64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	// Strip suffix and determine multiplier.
	mult := int64(1)
	last := s[len(s)-1]
	switch last {
	case 'k', 'K':
		mult = 1_000
		s = s[:len(s)-1]
	case 'm', 'M':
		mult = 1_000_000
		s = s[:len(s)-1]
	case 'b', 'B':
		mult = 1_000_000_000
		s = s[:len(s)-1]
	case 't', 'T':
		mult = 1_000_000_000_000
		s = s[:len(s)-1]
	}
	// Try integer first.
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n * mult
	}
	// Try float (e.g. "1.5k").
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return int64(math.Round(f * float64(mult)))
	}
	return 0
}

func (c *Config) GetFloat(key string) float64 {
	v, ok := c.values[key]
	if !ok {
		return 0
	}
	switch val := v.(type) {
	case float64:
		return val
	case int:
		return float64(val)
	case string:
		f, _ := strconv.ParseFloat(val, 64)
		return f
	}
	return 0
}

func (c *Config) GetBool(key string) bool {
	v, ok := c.values[key]
	if !ok {
		return false
	}
	b, _ := v.(bool)
	return b
}

func (c *Config) GetDuration(key string) time.Duration {
	v, ok := c.values[key]
	if !ok {
		return 0
	}
	switch val := v.(type) {
	case time.Duration:
		return val
	case string:
		d, _ := time.ParseDuration(val)
		return d
	case int:
		return time.Duration(val) * time.Second
	case float64:
		return time.Duration(val) * time.Second
	}
	return 0
}

func (c *Config) Keys() []string {
	keys := make([]string, 0, len(c.values))
	for k := range c.values {
		keys = append(keys, k)
	}
	return keys
}

func (c *Config) Set(key string, value any) {
	if c.values == nil {
		c.values = make(map[string]any)
	}
	c.values[key] = value
}

// flatten converts a nested YAML map into dot-notation keys.
func flatten(data map[string]any, prefix string) map[string]any {
	result := make(map[string]any)
	for key, val := range data {
		fullKey := key
		if prefix != "" {
			fullKey = prefix + "." + key
		}
		switch v := val.(type) {
		case map[string]any:
			result[fullKey] = v
			for k, vv := range flatten(v, fullKey) {
				result[k] = vv
			}
		case []any:
			// Store arrays as indexed subkeys
			for i, item := range v {
				ik := fullKey + "." + strconv.Itoa(i)
				switch iv := item.(type) {
				case map[string]any:
					for k, vv := range flatten(iv, ik) {
						result[k] = vv
					}
				default:
					result[ik] = iv
				}
			}
		default:
			result[fullKey] = v
		}
	}
	return result
}

// applyEnvOverrides applies DOLPHIN_ prefixed env vars over config values.
// DOLPHIN_LLM_USE → key "llm.use"
// Case-insensitive matching preserves the original casing of existing keys
// (e.g. DOLPHIN_OTEL_HEADERS_AUTHORIZATION matches otel.headers.Authorization).
func (c *Config) applyEnvOverrides() {
	if c.values == nil {
		return
	}

	// Build a case-insensitive lookup of existing keys.
	ci := make(map[string]string, len(c.values))
	for k := range c.values {
		ci[strings.ToLower(k)] = k
	}

	for _, env := range os.Environ() {
		if !strings.HasPrefix(env, "DOLPHIN_") {
			continue
		}
		eqIdx := strings.IndexByte(env, '=')
		if eqIdx < 0 {
			continue
		}
		envKey := env[:eqIdx]
		envVal := env[eqIdx+1:]

		dotKey := strings.ToLower(strings.TrimPrefix(envKey, "DOLPHIN_"))
		dotKey = strings.ReplaceAll(dotKey, "_", ".")

		// Preserve original casing if key already exists.
		if orig, ok := ci[dotKey]; ok {
			c.values[orig] = envVal
		} else {
			c.values[dotKey] = envVal
		}
	}
}

// MCPToolEntry is a simplified tool description for config file write-back.
type MCPToolEntry struct {
	Name    string `yaml:"name" json:"name"`
	Enabled bool   `yaml:"enabled" json:"enabled"`
}

// WriteMCPServerTools writes the discovered tool list for an MCP server back
// to the config file. If configPath is empty (loaded from map), this is a no-op.
func (c *Config) WriteMCPServerTools(serverName string, tools []MCPToolEntry) error {
	if c.configPath == "" || len(tools) == 0 {
		return nil
	}

	data, err := os.ReadFile(c.configPath)
	if err != nil {
		return fmt.Errorf("config: read %s: %w", c.configPath, err)
	}

	switch c.configFormat {
	case "json":
		return c.writeJSONTools(data, serverName, tools)
	default:
		return c.writeYAMLTools(data, serverName, tools)
	}
}

func (c *Config) writeYAMLTools(data []byte, serverName string, tools []MCPToolEntry) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("config: parse yaml: %w", err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return fmt.Errorf("config: not a YAML document")
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return fmt.Errorf("config: root is not a mapping")
	}

	// Find mcp_servers key.
	serversIdx := -1
	for i := 0; i < len(root.Content); i += 2 {
		if root.Content[i].Value == "mcp_servers" {
			serversIdx = i + 1 // the value node
			break
		}
	}
	if serversIdx < 0 || root.Content[serversIdx].Kind != yaml.SequenceNode {
		return fmt.Errorf("config: mcp_servers not found or not a sequence")
	}
	serversSeq := root.Content[serversIdx]

	// Find the matching server entry.
	found := false
	for _, entry := range serversSeq.Content {
		if entry.Kind != yaml.MappingNode {
			continue
		}
		entryName := ""
		var toolsIdx int
		for j := 0; j < len(entry.Content); j += 2 {
			if entry.Content[j].Value == "name" {
				entryName = entry.Content[j+1].Value
			}
			if entry.Content[j].Value == "tools" {
				toolsIdx = j + 1
			}
		}
		if entryName != serverName {
			continue
		}
		found = true

		// Build a name→existing-node index from any already-configured tools.
		// Existing entries keep all their fields (enabled, host, user, etc.).
		type existingTool struct {
			node          *yaml.Node // the full mapping node
			enabled       bool       // cached for merge logic
		}
		existing := make(map[string]existingTool)
		if toolsIdx > 0 {
			for _, tn := range entry.Content[toolsIdx].Content {
				if tn.Kind != yaml.MappingNode {
					continue
				}
				var tname string
				var enabled bool
				for k := 0; k < len(tn.Content); k += 2 {
					if tn.Content[k].Value == "name" {
						tname = tn.Content[k+1].Value
					}
					if tn.Content[k].Value == "enabled" {
						enabled = tn.Content[k+1].Value == "true"
					}
				}
				if tname != "" {
					existing[tname] = existingTool{node: tn, enabled: enabled}
				}
			}
		}

		// Build the merged tools list: keep existing entries as-is, add
		// newly-discovered tools with enabled=true.
		added := make(map[string]bool)
		toolsNode := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for _, t := range tools {
			if e, ok := existing[t.Name]; ok {
				toolsNode.Content = append(toolsNode.Content, e.node)
				added[t.Name] = true
				// If the new entry says disabled but existing says enabled
				// (or vice versa), trust the existing config — the user
				// may have edited it manually.
				_ = e.enabled
			} else {
				toolsNode.Content = append(toolsNode.Content, &yaml.Node{
					Kind: yaml.MappingNode,
					Tag:  "!!map",
					Content: []*yaml.Node{
						{Kind: yaml.ScalarNode, Tag: "!!str", Value: "name"},
						{Kind: yaml.ScalarNode, Tag: "!!str", Value: t.Name},
						{Kind: yaml.ScalarNode, Tag: "!!str", Value: "enabled"},
						{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"},
					},
				})
			}
		}

		// Append any existing tools that are no longer returned by the
		// server (stale entries). They stay in the config so the user can
		// see them and manually clean up if desired.
		for name, e := range existing {
			if !added[name] {
				toolsNode.Content = append(toolsNode.Content, e.node)
			}
		}

		if toolsIdx > 0 {
			entry.Content[toolsIdx] = toolsNode
		} else {
			entry.Content = append(entry.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "tools"},
				toolsNode,
			)
		}
		break
	}
	if !found {
		return fmt.Errorf("config: mcp_servers entry %q not found", serverName)
	}

	// Marshal back preserving structure, comments, and style.
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return fmt.Errorf("config: marshal yaml: %w", err)
	}
	enc.Close()

	out := buf.Bytes()
	// Strip the "---\n" document start marker that yaml.Node adds.
	out = bytes.TrimPrefix(out, []byte("---\n"))

	if err := os.WriteFile(c.configPath, out, 0600); err != nil {
		return fmt.Errorf("config: write %s: %w", c.configPath, err)
	}
	return nil
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func (c *Config) writeJSONTools(data []byte, serverName string, tools []MCPToolEntry) error {
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("config: parse json: %w", err)
	}
	servers, ok := doc["mcp_servers"].([]any)
	if !ok {
		return fmt.Errorf("config: mcp_servers is not a list")
	}
	for i, s := range servers {
		entry, ok := s.(map[string]any)
		if !ok {
			continue
		}
		if name, _ := entry["name"].(string); name != serverName {
			continue
		}

		// Build name→existing-entry index to merge rather than replace.
		existing := make(map[string]map[string]any)
		if rawTools, ok := entry["tools"].([]any); ok {
			for _, t := range rawTools {
				if tm, ok := t.(map[string]any); ok {
					if name, ok := tm["name"].(string); ok {
						existing[name] = tm
					}
				}
			}
		}

		// Build merged list: keep existing entries, add new ones.
		added := make(map[string]bool)
		toolList := make([]any, 0, len(tools)+len(existing))
		for _, t := range tools {
			if e, ok := existing[t.Name]; ok {
				toolList = append(toolList, e)
				added[t.Name] = true
			} else {
				toolList = append(toolList, map[string]any{
					"name":    t.Name,
					"enabled": true,
				})
			}
		}
		for name, e := range existing {
			if !added[name] {
				toolList = append(toolList, e)
			}
		}

		entry["tools"] = toolList
		servers[i] = entry
		doc["mcp_servers"] = servers
		out, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return fmt.Errorf("config: marshal json: %w", err)
		}
		if err := os.WriteFile(c.configPath, out, 0600); err != nil {
			return fmt.Errorf("config: write %s: %w", c.configPath, err)
		}
		return nil
	}
	return fmt.Errorf("config: mcp_servers entry %q not found", serverName)
}
