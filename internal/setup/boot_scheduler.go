package setup

import (
	"context"
	"time"

	"github.com/google/uuid"

	"dolphin/internal/agentio"
	"dolphin/internal/command"
	"dolphin/internal/scheduler"
	"dolphin/internal/tool"
)

type SchedulerBootstrapper struct{}

func (b *SchedulerBootstrapper) Name() string { return "scheduler" }
func (b *SchedulerBootstrapper) Index() int   { return 80 }
func (b *SchedulerBootstrapper) Bootstrap(ctx context.Context, c *Context) error {
	if c.Scheduler != nil {
		return nil
	}
	schedDir := c.Config.GetString("session.dir") + "/scheduler"
	c.Scheduler = scheduler.New(schedDir, c.Logger, c.Brain)
	if c.AgentIO != nil {
		c.Scheduler.SetInputSender(func(ctx context.Context, input string) {
			turn := &agentio.Turn{
				TurnID:    uuid.NewString(),
				Input:     input,
				EnqueuedAt: time.Now(),
			}
			c.AgentIO.SendTurn(ctx, turn)
		})
	}
	tool.RegisterSchedulerTools(c.ToolReg, c.Scheduler)
	command.RegisterScheduler(c.CmdReg, c.Scheduler)
	return nil
}
