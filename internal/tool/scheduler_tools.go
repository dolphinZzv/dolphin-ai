package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"dolphin/internal/i18n"
	"dolphin/internal/scheduler"
	"dolphin/internal/types"
)

// RegisterSchedulerTools registers builtin tools for cron task management.
func RegisterSchedulerTools(r *Registry, sched *scheduler.Scheduler) {
	schema := json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"schedule":{"type":"string","description":"Cron expression (e.g. */5 * * * *) or \"\" to delete. Only name provided without schedule/command/delay also deletes."},"command":{"type":"string","description":"Shell command to execute"},"input":{"type":"string","description":"Conversational input to send as a turn. Takes precedence over command."},"delay":{"type":"string","description":"One-shot duration like 5m, 30s, 1h. Mutually exclusive with schedule."}},"required":["name"]}`)
	listSchema := json.RawMessage(`{"type":"object"}`)

	r.RegisterBuiltin("cron_upsert", i18n.T("tool.cron_upsert_desc"), schema,
		func(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
			var req struct {
				Name     string `json:"name"`
				Schedule string `json:"schedule"`
				Command  string `json:"command"`
				Input    string `json:"input"`
				Delay    string `json:"delay"`
			}
			if err := json.Unmarshal(args, &req); err != nil {
				return &types.ToolResult{Content: "invalid args: " + err.Error(), IsError: true}, nil
			}

			// Delete: only name provided, either explicitly empty schedule/command
			// or no payload fields at all.
			if req.Schedule == "" && req.Command == "" && req.Input == "" && req.Delay == "" {
				if err := sched.DeleteByName(ctx, req.Name); err != nil {
					return &types.ToolResult{Content: "failed to delete: " + err.Error(), IsError: true}, nil
				}
				return &types.ToolResult{Content: fmt.Sprintf("task %q deleted", req.Name)}, nil
			}

			// One-shot: delay is set.
			if req.Delay != "" {
				t, err := sched.ScheduleOnce(ctx, req.Name, req.Delay, req.Command, req.Input)
				if err != nil {
					return &types.ToolResult{Content: "failed to schedule: " + err.Error(), IsError: true}, nil
				}
				fireAt := "-"
				if t.FireAt != nil {
					fireAt = t.FireAt.Format("2006-01-02 15:04:05")
				}
				return &types.ToolResult{Content: fmt.Sprintf("task %q scheduled (id: %s, fires at: %s)", t.Name, t.ID, fireAt)}, nil
			}

			// Recurring or fixed-time: schedule is set.
			t, created, err := sched.Upsert(ctx, req.Name, req.Schedule, req.Command, req.Input)
			if err != nil {
				return &types.ToolResult{Content: "failed: " + err.Error(), IsError: true}, nil
			}
			if created {
				return &types.ToolResult{Content: fmt.Sprintf("task %q created (id: %s)", t.Name, t.ID)}, nil
			}
			return &types.ToolResult{Content: fmt.Sprintf("task %q updated (id: %s)", t.Name, t.ID)}, nil
		})

	r.RegisterBuiltin("cron_list", i18n.T("tool.cron_list_desc"), listSchema,
		func(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
			tasks := sched.List()
			if len(tasks) == 0 {
				return &types.ToolResult{Content: "no scheduled tasks"}, nil
			}
			var sb strings.Builder
			for _, t := range tasks {
				status := t.LastStatus
				if status == "" {
					status = "pending"
				}
				lastRun := "-"
				if t.LastRunAt != nil {
					lastRun = t.LastRunAt.Format("2006-01-02 15:04:05")
				}
				enabled := "enabled"
				if !t.Enabled {
					enabled = "disabled"
				}
				fmt.Fprintf(&sb, "- %s (%s) [%s] schedule: %s, command: %s, last: %s, runs: %d\n",
					t.Name, t.ID, enabled, t.Schedule, t.Command, lastRun, t.RunCount)
				if t.LastStatus != "" {
					fmt.Fprintf(&sb, "  status: %s\n", status)
				}
			}
			return &types.ToolResult{Content: sb.String()}, nil
		})
}
