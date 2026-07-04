package setup

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"go.uber.org/zap"

	"dolphin/internal/command"
	"dolphin/internal/config"
	appctx "dolphin/internal/context"
	"dolphin/internal/mcp"
	"dolphin/internal/skill"
	"dolphin/internal/tool"
	"dolphin/internal/types"
)

type ToolsBootstrapper struct{}

func (b *ToolsBootstrapper) Name() string { return "tools" }
func (b *ToolsBootstrapper) Index() int   { return 60 }
func (b *ToolsBootstrapper) Bootstrap(ctx context.Context, c *Context) error {
	if c.ToolReg != nil {
		return nil
	}

	c.ToolReg = tool.NewRegistry()
	loadMCPServers(c.Config, c.ToolReg, c.Logger)

	// Suggest tool: always available so the LLM can recommend follow-ups.
	// The handler blocks until the user responds (TUI), then returns the
	// user's text as the tool result so the LLM can continue.
	// Supports: text input, single select (options), multi select (options+multi).
	suggestSchema := json.RawMessage(`{"type":"object","properties":{"text":{"type":"string","description":"A follow-up prompt to show the user"},"options":{"type":"array","items":{"type":"string"},"description":"Optional choice options for single/multi select"},"multi":{"type":"boolean","description":"Set true for multi-select mode"}},"required":["text"]}`)
	c.ToolReg.RegisterBuiltin("suggest", "Suggest a follow-up question or action for the user to take next", suggestSchema, func(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
		var req struct {
			Text    string   `json:"text"`
			Options []string `json:"options"`
			Multi   bool     `json:"multi"`
		}
		if err := json.Unmarshal(args, &req); err != nil {
			return &types.ToolResult{Content: "invalid args: " + err.Error(), IsError: true}, nil
		}
		if req.Text == "" {
			return &types.ToolResult{Content: "text is required", IsError: true}, nil
		}
		if tool.SuggestResponder != nil {
			ch := make(chan string, 1)
			tool.SuggestResponder(req.Text, req.Options, req.Multi, ch)
			select {
			case resp := <-ch:
				return &types.ToolResult{Content: resp}, nil
			case <-ctx.Done():
				return &types.ToolResult{Content: "", IsError: true}, nil
			}
		}
		return &types.ToolResult{Content: req.Text}, nil
	})

	catalogEntries, _ := loadCatalogFromConfig(c.Config)
	catalog := tool.NewCatalog(catalogEntries)
	metaDescs := map[string]string{
		"mcp_search": "搜索 MCP 服务器，返回匹配结果列表",
		"mcp_load":   "通过 URL 加载 MCP 服务器并建立连接",
	}
	for name, mt := range tool.MetaHandler(catalog, c.ToolReg) {
		desc := metaDescs[name]
		if desc == "" {
			desc = name
		}
		c.ToolReg.RegisterBuiltin(name, desc, mt.Schema, mt.Handler)
	}

	skillStore, err := skill.NewFileStore(c.Config.GetString("brain.dir") + "/skills")
	if err != nil {
		return err
	}
	c.SkillStore = skillStore
	c.CmdReg = command.NewRegistry(c.SessionMgr, c.SignalBus)
	tool.RegisterSkillTools(c.ToolReg, tool.SkillAdapter{Store: c.SkillStore})
	tool.RegisterSessionTools(c.ToolReg, c.SessionMgr)

	command.RegisterLang(c.CmdReg)
	command.RegisterMCP(c.CmdReg, c.ToolReg)
	command.RegisterSkills(c.CmdReg, c.SkillStore)
	command.RegisterModels(c.CmdReg, c.LLMProvider)
	command.RegisterQueue(c.CmdReg)
	command.RegisterLimit(c.CmdReg, c.Limit)
	command.RegisterSessionStatus(c.CmdReg, c.SessionMgr, c.Mem, c.Config.GetString("session.mode"), c.LLMProvider)
	command.RegisterContext(c.CmdReg, func() *appctx.Registry {
		return c.ContextReg
	})
	command.RegisterConfig(c.CmdReg)
	command.RegisterBrain(c.CmdReg, c.Brain)
	command.RegisterCompaction(
		c.CmdReg,
		c.LLMProvider,
		c.Mem,
		c.Config.GetInt("compaction.max_tokens"),
		c.Config.GetInt("compaction.keep_rounds"),
		c.Config.GetInt("compaction.summary_max_tokens"),
		c.Config.GetInt("compaction.token_ratio"),
		c.Config.GetString("compaction.model"),
		c.EventBus,
		c.Logger,
		c.SessionMgr,
	)

	return nil
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func loadMCPServers(cfg *config.Config, reg *tool.Registry, logger *zap.Logger) {
	builtinHandlers := tool.BuiltinMCPHandlers(nil)
	builtinDescs := tool.BuiltinMCPDescriptions()
	builtinSchemas := tool.BuiltinMCPSchemas()

	for i := 0; ; i++ {
		prefix := "mcp_servers." + strconv.Itoa(i)
		name := cfg.GetString(prefix + ".name")
		if name == "" {
			break
		}

		if !cfg.GetBool(prefix + ".enabled") {
			continue
		}

		mtype := cfg.GetString(prefix + ".type")

		if mtype == "builtin" {
			shellDef := readShellDefaults(cfg, prefix)
			if name == "shell" && shellDef.IsRemote() {
				logger.Info("shell SSH config loaded",
					zap.String("host", shellDef.Host),
					zap.String("user", shellDef.User),
				)
			}
			handler, ok := builtinHandlers[name]
			if ok {
				// Wrap shell handler with SSH defaults when host is configured.
				if name == "shell" && shellDef.IsRemote() {
					handler = tool.ShellWithDefaults(nil, shellDef)
				}
				desc := builtinDescs[name] + shellDef.DescSuffix()
				reg.RegisterBuiltin(name, desc, builtinSchemas[name], handler)
				logger.Info("registered builtin MCP server", zap.String("name", name))
				continue
			}
			// Allow shell-<name> aliases: each gets its own tool with pre-configured SSH.
			if strings.HasPrefix(name, "shell-") && shellDef.IsRemote() {
				handler := tool.ShellWithDefaults(nil, shellDef)
				desc := builtinDescs["shell"] + shellDef.DescSuffix()
				reg.RegisterBuiltin(name, desc, builtinSchemas["shell"], handler)
				logger.Info("registered builtin MCP server (remote shell)", zap.String("name", name))
				continue
			}
			logger.Warn("unknown builtin MCP server", zap.String("name", name))
			continue
		}

		switch mtype {
		case "url", "http":
			url := cfg.GetString(prefix + ".url")
			headers := cfg.GetStringMap(prefix + ".headers")
			if url == "" {
				logger.Warn("mcp server missing url", zap.String("name", name))
				continue
			}
			ac := mcp.NewAsyncClient(func(ctx context.Context) (mcp.ClientExecutor, []types.ToolDef, error) {
				client := mcp.NewClient(url)
				if len(headers) > 0 {
					client.SetHeaders(headers)
				}
				defs, err := client.List(ctx)
				if err != nil {
					return nil, nil, err
				}
				return client, defs, nil
			})
			ac.SetOnConnect(func(count int) {
				logger.Info("async MCP server connected",
					zap.String("name", name),
					zap.String("url", url),
					zap.Int("tools", count),
				)
			})
			reg.AddNamedSource(name, ac)
			logger.Info("registered async MCP server (url)",
				zap.String("name", name),
				zap.String("url", url),
			)

		case "stdio":
			cmd := cfg.GetString(prefix + ".command")
			if cmd == "" {
				logger.Warn("mcp server missing command", zap.String("name", name))
				continue
			}
			var args []string
			for j := 0; ; j++ {
				a := cfg.GetString(prefix + ".args." + strconv.Itoa(j))
				if a == "" {
					break
				}
				args = append(args, a)
			}
			ac := mcp.NewAsyncClient(func(ctx context.Context) (mcp.ClientExecutor, []types.ToolDef, error) {
				client, err := mcp.NewStdioClient(ctx, cmd, args)
				if err != nil {
					return nil, nil, err
				}
				defs, err := client.List(ctx)
				if err != nil {
					client.Close()
					return nil, nil, err
				}
				return client, defs, nil
			})
			ac.SetOnConnect(func(count int) {
				logger.Info("async stdio MCP server connected",
					zap.String("name", name),
					zap.String("command", cmd),
					zap.Int("tools", count),
				)
			})
			reg.AddNamedSource(name, ac)
			logger.Info("registered async stdio MCP server",
				zap.String("name", name),
				zap.String("command", cmd),
			)
		}
	}
}

// readShellDefaults extracts SSH connection parameters from MCP server config.
func readShellDefaults(cfg *config.Config, prefix string) tool.ShellDefaults {
	return tool.ShellDefaults{
		Host:     cfg.GetString(prefix + ".host"),
		User:     cfg.GetString(prefix + ".user"),
		Key:      cfg.GetString(prefix + ".key"),
		Password: cfg.GetString(prefix + ".password"),
		Port:     cfg.GetInt(prefix + ".port"),
	}
}

// readShellDefaultsFromServers scans mcp_servers for the named entry and
// returns its SSH defaults. Used by bootstrappers that need to look up a
// specific server without iterating the full list.
func readShellDefaultsFromServers(cfg *config.Config, targetName string) tool.ShellDefaults {
	for i := 0; ; i++ {
		prefix := "mcp_servers." + strconv.Itoa(i)
		name := cfg.GetString(prefix + ".name")
		if name == "" {
			break
		}
		if name == targetName {
			return readShellDefaults(cfg, prefix)
		}
	}
	return tool.ShellDefaults{}
}

func loadCatalogFromConfig(cfg *config.Config) ([]tool.CatalogEntry, error) {
	var entries []tool.CatalogEntry
	for i := 0; ; i++ {
		name := cfg.GetString("mcp_catalog." + strconv.Itoa(i) + ".name")
		if name == "" {
			break
		}
		entries = append(entries, tool.CatalogEntry{
			Name:        name,
			Description: cfg.GetString("mcp_catalog." + strconv.Itoa(i) + ".description"),
			URL:         cfg.GetString("mcp_catalog." + strconv.Itoa(i) + ".url"),
		})
	}
	return entries, nil
}

func configListOrString(cfg *config.Config, key string) string {
	if v := cfg.GetString(key); v != "" {
		return v
	}
	var parts []string
	for i := 0; ; i++ {
		v := cfg.GetString(key + "." + strconv.Itoa(i))
		if v == "" {
			break
		}
		parts = append(parts, v)
	}
	if len(parts) == 0 {
		return ""
	}
	result := parts[0]
	for _, p := range parts[1:] {
		result += "," + p
	}
	return result
}
