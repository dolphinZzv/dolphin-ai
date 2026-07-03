package command

import (
	"context"
	"sort"
	"time"

	"github.com/spf13/cobra"

	"dolphin/internal/i18n"
	"dolphin/internal/tool"
	"dolphin/internal/types"
)

// mcpManager is the subset of tool.Registry that the /mcp command needs.
type mcpManager interface {
	List(ctx context.Context) ([]types.ToolDef, error)
	ListBySource(ctx context.Context) (builtins []types.ToolDef, sources []tool.SourceWithTools, err error)
	ListActiveSources(ctx context.Context) []tool.SourceInfo
	DisableSource(name string) error
	EnableSource(name string) error
}

// RegisterMCP registers the /mcp command.
func RegisterMCP(r *Registry, mgr mcpManager) {
	mcpCmd := WithI18nShort(&cobra.Command{
		Use: "mcp",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 3*time.Second)
			defer cancel()

			builtins, sources, err := mgr.ListBySource(ctx)
			if err != nil {
				return err
			}
			total := len(builtins)
			for _, s := range sources {
				total += len(s.Tools)
			}
			if total == 0 {
				cmd.Println(i18n.T("command.mcp_none"))
				return nil
			}

			isMarkdown := RenderModeFrom(cmd) == "markdown"

			renderGroup := func(name string, count int, tools []types.ToolDef) {
				if isMarkdown {
					cmd.Printf("### %s (%d)\n\n", name, count)
					for _, t := range tools {
						cmd.Printf("- **%s**: %s\n", t.Name, t.Description)
					}
					cmd.Println()
				} else {
					cmd.Printf("\n  [%s] (%d)\n", name, count)
					for _, t := range tools {
						cmd.Printf("  %s — %s\n", t.Name, t.Description)
					}
				}
			}

			if isMarkdown {
				cmd.Printf("**%s (%d)**\n\n", i18n.T("command.mcp_loaded"), total)
			} else {
				cmd.Printf("%s (%d)\n", i18n.T("command.mcp_loaded"), total)
			}

			// Builtin tools group.
			if len(builtins) > 0 {
				renderGroup("builtin", len(builtins), builtins)
			}

			// External source groups.
			sort.Slice(sources, func(i, j int) bool {
				return sources[i].Name < sources[j].Name
			})
			for _, src := range sources {
				renderGroup(src.Name, len(src.Tools), src.Tools)
			}

			// Show source status.
			activeSources := mgr.ListActiveSources(ctx)
			if len(activeSources) > 0 {
				if isMarkdown {
					cmd.Printf("### %s\n\n", i18n.T("command.mcp_sources"))
					for _, s := range activeSources {
						status := i18n.T("command.mcp_enabled")
						if !s.Enabled {
							status = i18n.T("command.mcp_disabled")
						}
						cmd.Printf("- **%s**: %s\n", s.Name, status)
					}
				} else {
					cmd.Printf("\n%s\n", i18n.T("command.mcp_sources"))
					for _, s := range activeSources {
						status := i18n.T("command.mcp_enabled")
						if !s.Enabled {
							status = i18n.T("command.mcp_disabled")
						}
						cmd.Printf("  %s — %s\n", s.Name, status)
					}
				}
			}

			return nil
		},
	}, "command.mcp_list_desc")

	mcpCmd.AddCommand(WithI18nShort(&cobra.Command{
		Use:  "disable [source]",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := mgr.DisableSource(args[0]); err != nil {
				cmd.Printf(i18n.T("command.mcp_source_not_found"), args[0])
				return nil
			}
			cmd.Printf(i18n.T("command.mcp_disabled_source"), args[0])
			return nil
		},
	}, "command.mcp_disable_cmd"))

	mcpCmd.AddCommand(WithI18nShort(&cobra.Command{
		Use:  "enable [source]",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := mgr.EnableSource(args[0]); err != nil {
				cmd.Printf(i18n.T("command.mcp_source_not_found"), args[0])
				return nil
			}
			cmd.Printf(i18n.T("command.mcp_enabled_source"), args[0])
			return nil
		},
	}, "command.mcp_enable_cmd"))

	r.Register(mcpCmd)
}
