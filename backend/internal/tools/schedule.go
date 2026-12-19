package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"praxis/core"
	"praxis/internal/proactive"
)

// ScheduleManager 是定时任务工具消费的最小持久化调度接口。
type ScheduleManager interface {
	Create(ctx context.Context, input proactive.CreateInput) (proactive.Schedule, error)
	List(ctx context.Context) ([]proactive.Schedule, error)
	Delete(ctx context.Context, idOrName string) (proactive.Schedule, error)
}

type scheduleCreateArgs struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	CronExpr string `json:"cronExpr,omitempty"`
	RunAt    string `json:"runAt,omitempty"`
	Delay    string `json:"delay,omitempty"`
	Timezone string `json:"timezone,omitempty"`
	Prompt   string `json:"prompt"`
}

type scheduleListArgs struct{}

type scheduleDeleteArgs struct {
	IDOrName string `json:"idOrName"`
}

var (
	scheduleCreateSchema = json.RawMessage(`{
		"type": "object",
		"properties": {
			"name": {
				"type": "string",
				"description": "Short unique human-readable name for this reminder or recurring task."
			},
			"kind": {
				"type": "string",
				"enum": ["once", "cron"],
				"description": "'once' for a one-time reminder, or 'cron' for a recurring schedule."
			},
			"cronExpr": {
				"type": "string",
				"description": "Standard 5-field cron expression (minute hour day month weekday), required when kind='cron' (e.g. '30 8 * * *' for daily 08:30)."
			},
			"runAt": {
				"type": "string",
				"description": "Target local date-time ('YYYY-MM-DD HH:MM') or RFC3339 timestamp for kind='once'."
			},
			"delay": {
				"type": "string",
				"description": "Relative duration for kind='once' (e.g. '15m', '2h'), alternative to runAt."
			},
			"timezone": {
				"type": "string",
				"description": "Optional IANA timezone (e.g. 'Asia/Shanghai'); defaults to configured local timezone."
			},
			"prompt": {
				"type": "string",
				"description": "Instruction executed when the schedule triggers (what to remind, summarize, or check)."
			}
		},
		"required": ["name", "kind", "prompt"],
		"additionalProperties": false
	}`)

	scheduleListSchema = json.RawMessage(`{
		"type": "object",
		"properties": {},
		"additionalProperties": false
	}`)

	scheduleDeleteSchema = json.RawMessage(`{
		"type": "object",
		"properties": {
			"idOrName": {
				"type": "string",
				"description": "Schedule ID or exact name to cancel and delete."
			}
		},
		"required": ["idOrName"],
		"additionalProperties": false
	}`)
)

// NewScheduleTools 构造主代理专用的持久化定时提醒与周期任务管理工具集。
func NewScheduleTools(mgr ScheduleManager) []Tool {
	return []Tool{
		newScheduleCreateTool(mgr),
		newScheduleListTool(mgr),
		newScheduleDeleteTool(mgr),
	}
}

func newScheduleCreateTool(mgr ScheduleManager) Tool {
	return Function[scheduleCreateArgs]{
		Name: ToolNameScheduleCreate,
		Description: "Create a persistent one-time reminder or recurring 5-field cron job " +
			"that proactively wakes up and messages the user.",
		InputSchema:       scheduleCreateSchema,
		InputSchemaObject: decodeStaticSchemaObject(scheduleCreateSchema),
		Role:              core.AgentRolePrimary,
		IsReadOnly:        false,
		SkipApproval:      true,
		InitiallyExposed:  true,
		AllowDelegation:   false,
		PrepareArguments: func(args scheduleCreateArgs, _ Environment) (scheduleCreateArgs, *CallError) {
			args.Name = strings.TrimSpace(args.Name)
			args.Kind = strings.ToLower(strings.TrimSpace(args.Kind))
			args.Prompt = strings.TrimSpace(args.Prompt)
			if args.Name == "" {
				return args, invalidToolCallError("name", "required", "Schedule name is required.", nil)
			}
			if args.Kind != "once" && args.Kind != "cron" {
				return args, invalidToolCallError("kind", "invalid", "Kind must be 'once' or 'cron'.", nil)
			}
			if args.Prompt == "" {
				return args, invalidToolCallError("prompt", "required", "Prompt is required.", nil)
			}
			if args.Kind == "cron" && strings.TrimSpace(args.CronExpr) == "" {
				return args, invalidToolCallError("cronExpr", "required", "cronExpr is required when kind is 'cron'.", nil)
			}
			if args.Kind == "once" && strings.TrimSpace(args.RunAt) == "" && strings.TrimSpace(args.Delay) == "" {
				return args, invalidToolCallError("runAt", "required", "Either runAt or delay is required when kind is 'once'.", nil)
			}
			return args, nil
		},
		Execute: func(ctx context.Context, args scheduleCreateArgs, _ Environment) ToolResult {
			sched, err := mgr.Create(ctx, proactive.CreateInput{
				Name:     args.Name,
				Kind:     args.Kind,
				CronExpr: args.CronExpr,
				RunAt:    args.RunAt,
				Delay:    args.Delay,
				Timezone: args.Timezone,
				Prompt:   args.Prompt,
			})
			if err != nil {
				if errors.Is(err, core.ErrConflict) {
					return toolExecutionFailedResult("A schedule with that name already exists.", err)
				}
				return toolExecutionFailedResult("Failed to create schedule: "+err.Error(), err)
			}
			return jsonResult(sched)
		},
	}
}

func newScheduleListTool(mgr ScheduleManager) Tool {
	return Function[scheduleListArgs]{
		Name:              ToolNameScheduleList,
		Description:       "List all persisted one-time reminders and recurring cron schedules.",
		InputSchema:       scheduleListSchema,
		InputSchemaObject: decodeStaticSchemaObject(scheduleListSchema),
		Role:              core.AgentRolePrimary,
		IsReadOnly:        true,
		SkipApproval:      true,
		InitiallyExposed:  true,
		AllowDelegation:   false,
		Execute: func(ctx context.Context, _ scheduleListArgs, _ Environment) ToolResult {
			items, err := mgr.List(ctx)
			if err != nil {
				return toolExecutionFailedResult("Failed to list schedules.", err)
			}
			return jsonResult(struct {
				Schedules []proactive.Schedule `json:"schedules"`
			}{
				Schedules: items,
			})
		},
	}
}

func newScheduleDeleteTool(mgr ScheduleManager) Tool {
	return Function[scheduleDeleteArgs]{
		Name:              ToolNameScheduleDelete,
		Description:       "Cancel and permanently delete a scheduled reminder or cron job by ID or exact name.",
		InputSchema:       scheduleDeleteSchema,
		InputSchemaObject: decodeStaticSchemaObject(scheduleDeleteSchema),
		Role:              core.AgentRolePrimary,
		IsReadOnly:        false,
		SkipApproval:      true,
		InitiallyExposed:  true,
		AllowDelegation:   false,
		PrepareArguments: func(args scheduleDeleteArgs, _ Environment) (scheduleDeleteArgs, *CallError) {
			args.IDOrName = strings.TrimSpace(args.IDOrName)
			if args.IDOrName == "" {
				return args, invalidToolCallError("idOrName", "required", "Schedule idOrName is required.", nil)
			}
			return args, nil
		},
		Execute: func(ctx context.Context, args scheduleDeleteArgs, _ Environment) ToolResult {
			deleted, err := mgr.Delete(ctx, args.IDOrName)
			if err != nil {
				if errors.Is(err, core.ErrNotFound) {
					return toolExecutionFailedResult("Schedule not found.", err)
				}
				return toolExecutionFailedResult("Failed to delete schedule.", err)
			}
			return jsonResult(struct {
				Deleted bool               `json:"deleted"`
				Item    proactive.Schedule `json:"item"`
			}{
				Deleted: true,
				Item:    deleted,
			})
		},
	}
}
