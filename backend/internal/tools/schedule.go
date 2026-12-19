package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"praxis/core"
	"praxis/internal/toolcore"
)

// ScheduleCreateInput 描述由 schedule_create 工具在准备阶段校验通过的定时任务创建请求。
type ScheduleCreateInput struct {
	Name           string
	Kind           core.ScheduleKind
	CronExpr       string
	RunAt          string
	Delay          string
	Timezone       string
	Prompt         string
	AgentID        string
	TargetRoomID   string
	ApprovalPolicy core.ScheduleApprovalPolicy
}

// ScheduleService 是定时任务工具消费的最小调度服务接口，与 internal/proactive 彻底解耦。
type ScheduleService interface {
	Create(ctx context.Context, input ScheduleCreateInput) (core.Schedule, error)
	List(ctx context.Context) ([]core.Schedule, error)
	Delete(ctx context.Context, idOrName string) (core.Schedule, error)
}

type scheduleCreateArgs struct {
	Name           string `json:"name"`
	Kind           string `json:"kind"`
	CronExpr       string `json:"cronExpr,omitempty"`
	RunAt          string `json:"runAt,omitempty"`
	Delay          string `json:"delay,omitempty"`
	Timezone       string `json:"timezone,omitempty"`
	Prompt         string `json:"prompt"`
	ApprovalPolicy string `json:"approvalPolicy,omitempty"`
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
      "description": "'once' for a one-time reminder, or 'cron' for a 5-field recurring schedule."
    },
    "cronExpr": {
      "type": "string",
      "description": "5-field cron expression (minute hour day month weekday), required when kind='cron'."
    },
    "runAt": {
      "type": "string",
      "description": "Target local date-time ('YYYY-MM-DD HH:MM') or RFC3339 timestamp for kind='once'."
    },
    "delay": {
      "type": "string",
      "description": "Relative Go duration for kind='once' (e.g. '15m', '2h'), alternative to runAt."
    },
    "timezone": {
      "type": "string",
      "description": "Optional IANA timezone (e.g. 'Asia/Shanghai'); defaults to configured local timezone."
    },
    "prompt": {
      "type": "string",
      "description": "Instruction executed when the schedule fires."
    },
    "approvalPolicy": {
      "type": "string",
      "enum": ["readonly", "allowlist", "bypass"],
      "description": "Optional unattended tool approval policy (defaults to configured defaultSchedulePolicy)."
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
      "description": "Schedule ID or exact name to delete."
    }
  },
  "required": ["idOrName"],
  "additionalProperties": false
}`)
)

// NewScheduleTools 构造定时提醒与周期任务管理工具集（直接基于 core.Schedule，不依赖 internal/proactive）。
func NewScheduleTools(svc ScheduleService) []toolcore.Tool {
	return []toolcore.Tool{
		newScheduleCreateTool(svc),
		newScheduleListTool(svc),
		newScheduleDeleteTool(svc),
	}
}

func newScheduleCreateTool(svc ScheduleService) toolcore.Tool {
	return toolcore.Function[scheduleCreateArgs]{
		Name: ToolNameScheduleCreate,
		Description: "Create a persistent one-time reminder or recurring 5-field cron job " +
			"that proactively wakes up and delivers results to the active room.",
		InputSchema:  scheduleCreateSchema,
		ReadOnly:     false,
		SkipApproval: true,
		ValidateArgs: func(
			_ context.Context,
			_ toolcore.Environment,
			args scheduleCreateArgs,
		) (scheduleCreateArgs, error) {
			args.Name = strings.TrimSpace(args.Name)
			args.Kind = strings.ToLower(strings.TrimSpace(args.Kind))
			args.CronExpr = strings.TrimSpace(args.CronExpr)
			args.RunAt = strings.TrimSpace(args.RunAt)
			args.Delay = strings.TrimSpace(args.Delay)
			args.Timezone = strings.TrimSpace(args.Timezone)
			args.Prompt = strings.TrimSpace(args.Prompt)
			args.ApprovalPolicy = strings.ToLower(strings.TrimSpace(args.ApprovalPolicy))

			if args.Name == "" || strings.ContainsFunc(args.Name, unicode.IsControl) {
				return args, core.NewError(
					core.ErrInvalidInput,
					"定时任务名称不能为空且不能包含控制字符。",
					errors.New("schedule name is required and must not contain control chars"),
				)
			}
			kind := core.ScheduleKind(args.Kind)
			if !kind.Valid() {
				return args, core.NewError(
					core.ErrInvalidInput,
					"定时任务类型 kind 仅支持 once 或 cron。",
					fmt.Errorf("invalid schedule kind %q", args.Kind),
				)
			}
			if args.Prompt == "" {
				return args, core.NewError(
					core.ErrInvalidInput,
					"定时任务触发指令 prompt 不能为空。",
					errors.New("schedule prompt is required"),
				)
			}
			if args.Timezone != "" {
				if _, err := time.LoadLocation(args.Timezone); err != nil {
					return args, core.NewError(
						core.ErrInvalidInput,
						fmt.Sprintf("时区 %q 无效，请使用标准 IANA 时区名称（如 Asia/Shanghai）。", args.Timezone),
						fmt.Errorf("invalid timezone %q: %w", args.Timezone, err),
					)
				}
			}
			if args.ApprovalPolicy != "" && !core.ScheduleApprovalPolicy(args.ApprovalPolicy).Valid() {
				return args, core.NewError(
					core.ErrInvalidInput,
					"approvalPolicy 仅支持 readonly、allowlist 或 bypass。",
					fmt.Errorf("invalid approvalPolicy %q", args.ApprovalPolicy),
				)
			}

			switch kind {
			case core.ScheduleCron:
				if len(strings.Fields(args.CronExpr)) != 5 {
					return args, core.NewError(
						core.ErrInvalidInput,
						"cron 类型任务必须提供标准 5 段 cronExpr（分 时 日 月 周）。",
						fmt.Errorf("invalid 5-field cronExpr %q", args.CronExpr),
					)
				}
			case core.ScheduleOnce:
				if args.RunAt == "" && args.Delay == "" {
					return args, core.NewError(
						core.ErrInvalidInput,
						"once 类型任务必须提供 runAt 或 delay 参数。",
						errors.New("once schedule requires runAt or delay"),
					)
				}
				if args.RunAt != "" && args.Delay != "" {
					return args, core.NewError(
						core.ErrInvalidInput,
						"once 类型任务不能同时指定 runAt 与 delay。",
						errors.New("once schedule cannot combine runAt and delay"),
					)
				}
				if args.Delay != "" {
					d, err := time.ParseDuration(args.Delay)
					if err != nil || d <= 0 {
						return args, core.NewError(
							core.ErrInvalidInput,
							"delay 必须是大于 0 的合法时长（如 15m、2h）。",
							fmt.Errorf("invalid schedule delay %q", args.Delay),
						)
					}
				}
				if args.RunAt != "" {
					if err := validateRunAtFormat(args.RunAt); err != nil {
						return args, err
					}
				}
			}
			return args, nil
		},
		Execute: func(
			ctx context.Context,
			env toolcore.Environment,
			args scheduleCreateArgs,
		) (toolcore.ToolResult, error) {
			if svc == nil {
				return toolcore.ToolResult{}, core.NewError(
					core.ErrInternal,
					"定时任务调度服务未初始化。",
					errors.New("schedule service is nil"),
				)
			}
			sched, err := svc.Create(ctx, ScheduleCreateInput{
				Name:           args.Name,
				Kind:           core.ScheduleKind(args.Kind),
				CronExpr:       args.CronExpr,
				RunAt:          args.RunAt,
				Delay:          args.Delay,
				Timezone:       args.Timezone,
				Prompt:         args.Prompt,
				AgentID:        env.AgentID,
				TargetRoomID:   env.RoomID,
				ApprovalPolicy: core.ScheduleApprovalPolicy(args.ApprovalPolicy),
			})
			if err != nil {
				return toolcore.ToolResult{}, normalizeScheduleErr("创建定时任务失败。", err)
			}
			return jsonResult(sched)
		},
	}
}

func newScheduleListTool(svc ScheduleService) toolcore.Tool {
	return toolcore.Function[scheduleListArgs]{
		Name:         ToolNameScheduleList,
		Description:  "List all persisted one-time reminders and recurring cron schedules.",
		InputSchema:  scheduleListSchema,
		ReadOnly:     true,
		SkipApproval: true,
		Execute: func(ctx context.Context, _ toolcore.Environment, _ scheduleListArgs) (toolcore.ToolResult, error) {
			if svc == nil {
				return toolcore.ToolResult{}, core.NewError(
					core.ErrInternal,
					"定时任务调度服务未初始化。",
					errors.New("schedule service is nil"),
				)
			}
			items, err := svc.List(ctx)
			if err != nil {
				return toolcore.ToolResult{}, normalizeScheduleErr("查询定时任务列表失败。", err)
			}
			if items == nil {
				items = []core.Schedule{}
			}
			return jsonResult(struct {
				Schedules []core.Schedule `json:"schedules"`
			}{
				Schedules: items,
			})
		},
	}
}

func newScheduleDeleteTool(svc ScheduleService) toolcore.Tool {
	return toolcore.Function[scheduleDeleteArgs]{
		Name:         ToolNameScheduleDelete,
		Description:  "Cancel and permanently delete a scheduled reminder or cron job by ID or exact name.",
		InputSchema:  scheduleDeleteSchema,
		ReadOnly:     false,
		SkipApproval: true,
		ValidateArgs: func(
			_ context.Context,
			_ toolcore.Environment,
			args scheduleDeleteArgs,
		) (scheduleDeleteArgs, error) {
			args.IDOrName = strings.TrimSpace(args.IDOrName)
			if args.IDOrName == "" {
				return args, core.NewError(
					core.ErrInvalidInput,
					"请提供要删除的定时任务 ID 或名称。",
					errors.New("schedule idOrName is required"),
				)
			}
			return args, nil
		},
		Execute: func(
			ctx context.Context,
			_ toolcore.Environment,
			args scheduleDeleteArgs,
		) (toolcore.ToolResult, error) {
			if svc == nil {
				return toolcore.ToolResult{}, core.NewError(
					core.ErrInternal,
					"定时任务调度服务未初始化。",
					errors.New("schedule service is nil"),
				)
			}
			deleted, err := svc.Delete(ctx, args.IDOrName)
			if err != nil {
				return toolcore.ToolResult{}, normalizeScheduleErr("删除定时任务失败。", err)
			}
			return jsonResult(struct {
				Deleted bool          `json:"deleted"`
				Item    core.Schedule `json:"item"`
			}{
				Deleted: true,
				Item:    deleted,
			})
		},
	}
}

func validateRunAtFormat(raw string) error {
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04", "2006-01-02 15:04:05"} {
		if _, err := time.Parse(layout, raw); err == nil {
			return nil
		}
	}
	return core.NewError(
		core.ErrInvalidInput,
		"runAt 格式必须为 RFC3339 或 'YYYY-MM-DD HH:MM'。",
		fmt.Errorf("invalid runAt format %q", raw),
	)
}

func normalizeScheduleErr(fallbackMsg string, err error) error {
	if err == nil {
		return nil
	}
	if appErr, ok := errors.AsType[*core.AppError](err); ok {
		return appErr
	}
	return core.WrapError(core.ErrorKindOf(err), fallbackMsg, err)
}
