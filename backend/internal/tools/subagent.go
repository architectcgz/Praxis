package tools

import (
	"context"
	"errors"
	"fmt"
	"praxis/internal/errorcode"
	"praxis/internal/identity"
	"time"
)

const waitTimeout = 30 * time.Second

var errWaitTimeout = errors.New("subagent wait timed out")

// SubagentDefinition 仅提供身份选择所需的摘要，不包含完整指令。
type SubagentDefinition struct {
	ID          identity.AgentDefinitionID `json:"id"`
	Name        string                     `json:"name"`
	Description string                     `json:"description,omitempty"`
}

type SubagentAssignment struct {
	DefinitionID identity.AgentDefinitionID `json:"definitionId,omitempty"`
	Task         string                     `json:"task"`
	AllowedTools []ToolName                 `json:"allowedTools"`
}

type SubagentIDs struct {
	AgentID identity.AgentID `json:"agentId"`
	RunID   identity.RunID   `json:"runId"`
}

// SubagentReceipt 只交付报告引用，正文由父 Run 另行接纳。
type SubagentReceipt struct {
	ReportID identity.ReportID `json:"reportId"`
	AgentID  identity.AgentID  `json:"agentId"`
	Outcome  string            `json:"outcome"`
	Final    bool              `json:"final"`
}

// SubagentRuntime 由装配层绑定会话级协作能力，每次调用只凭 Environment 定位所属执行。
type SubagentRuntime interface {
	ListSubagentDefinitions(Environment) ([]SubagentDefinition, error)
	StartSubagent(context.Context, Environment, SubagentAssignment) (SubagentIDs, error)
	WaitSubagents(context.Context, Environment, []identity.AgentID, bool) ([]SubagentReceipt, error)
	SendToSubagent(context.Context, Environment, identity.AgentID, string) (identity.EntryID, error)
	CancelSubagent(Environment, identity.AgentID) error
	ReportToParent(context.Context, Environment, string) error
}

type waitArguments struct {
	IDs  []identity.AgentID `json:"ids"`
	Mode string             `json:"mode"`
}

type waitResult struct {
	Status   string             `json:"status"`
	Mode     string             `json:"mode"`
	AgentIDs []identity.AgentID `json:"agentIds"`
	Reports  []SubagentReceipt  `json:"reports"`
}

type sendArguments struct {
	ID      identity.AgentID `json:"id"`
	Message string           `json:"message"`
}

type cancelArguments struct {
	ID identity.AgentID `json:"id"`
}

type reportArguments struct {
	Message string `json:"message"`
}

// SubagentTools 只在启动装配时创建一次，工具实例不持有单次 Run 的状态。
func SubagentTools(runtime SubagentRuntime) []Tool {
	return []Tool{
		Function[struct{}]{
			Name:               "list_agents",
			Role:               MainAgent,
			Description:        "列出可委派的 Agent 定义摘要，包含 id、name 和可选的 description，不包含完整指令。选择 id 后可通过 subagent_start 的 definitionId 指定子代理身份。",
			InputSchema:        []byte(`{"type":"object","properties":{},"additionalProperties":false}`),
			IsReadOnly:         true,
			SkipApproval:       true,
			DisallowDelegation: true,
			Execute: func(_ context.Context, _ struct{}, env Environment) (ToolResult, error) {
				definitions, err := runtime.ListSubagentDefinitions(env)
				return encodeSubagentResult(map[string][]SubagentDefinition{"agents": definitions}, err)
			},
		},
		Function[SubagentAssignment]{
			Name:               "subagent_start",
			Role:               MainAgent,
			Description:        "异步委派一个完整子任务。definitionId 可选，可通过 list_agents 查看可委派的 Agent 定义，省略时默认使用 delegate。allowedTools 必须显式指定要授权给子代理的工具，工具须在 list_tools 中标记为可委派。无需授权工具时传空数组。子代理由当前会话持有，本次主执行结束不会取消它；需要等待时可调用 subagent_wait。子任务结束后系统自动交付终态报告，会话空闲时可启动主执行接收报告。",
			InputSchema:        []byte(`{"type":"object","properties":{"definitionId":{"type":"string","description":"可选的 Agent 定义 ID，通过 list_agents 查看，省略时默认使用 delegate"},"task":{"type":"string"},"allowedTools":{"type":"array","items":{"type":"string"}}},"required":["task","allowedTools"],"additionalProperties":false}`),
			SkipApproval:       true,
			DisallowDelegation: true,
			PrepareArguments: func(args SubagentAssignment) (SubagentAssignment, error) {
				if args.Task == "" || args.AllowedTools == nil {
					return args, errors.New("task and allowedTools are required")
				}
				return args, nil
			},
			Execute: func(ctx context.Context, args SubagentAssignment, env Environment) (ToolResult, error) {
				return encodeSubagentResult(runtime.StartSubagent(ctx, env, args))
			},
		},
		Function[waitArguments]{
			Name:               "subagent_wait",
			Role:               MainAgent,
			Description:        fmt.Sprintf("等待指定子代理。any 收到新报告或目标全部结束时返回，all 等待目标全部结束。每次最多等待 %d 秒。ready 返回报告引用，正文在后续上下文中提供。timed_out 表示本次等待到期，尚未结束的子代理继续运行。", waitTimeout/time.Second),
			InputSchema:        []byte(`{"type":"object","properties":{"ids":{"type":"array","minItems":1,"items":{"type":"string"}},"mode":{"type":"string","enum":["any","all"]}},"required":["ids","mode"],"additionalProperties":false}`),
			SkipApproval:       true,
			DisallowDelegation: true,
			PrepareArguments: func(args waitArguments) (waitArguments, error) {
				if len(args.IDs) == 0 {
					return args, errors.New("at least one subagent is required")
				}
				if args.Mode != "any" && args.Mode != "all" {
					return args, errors.New("mode must be any or all")
				}
				return args, nil
			},
			Execute: func(ctx context.Context, args waitArguments, env Environment) (ToolResult, error) {
				return waitForSubagents(ctx, runtime, env, args)
			},
		},
		Function[sendArguments]{
			Name:               "send_to_subagent",
			Role:               MainAgent,
			Description:        "向当前会话仍在运行的子代理补充指令，不改变其工具授权。",
			InputSchema:        []byte(`{"type":"object","properties":{"id":{"type":"string"},"message":{"type":"string"}},"required":["id","message"],"additionalProperties":false}`),
			SkipApproval:       true,
			DisallowDelegation: true,
			PrepareArguments: func(args sendArguments) (sendArguments, error) {
				if args.ID == "" || args.Message == "" {
					return args, errors.New("subagent ID and instruction text are required")
				}
				return args, nil
			},
			Execute: func(ctx context.Context, args sendArguments, env Environment) (ToolResult, error) {
				id, err := runtime.SendToSubagent(ctx, env, args.ID, args.Message)
				return encodeSubagentResult(map[string]string{"status": "accepted", "messageId": id.String()}, err)
			},
		},
		Function[cancelArguments]{
			Name:               "subagent_cancel",
			Role:               MainAgent,
			Description:        "取消当前会话的指定子代理。返回只表示取消已接收，不影响其他执行。",
			InputSchema:        []byte(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"],"additionalProperties":false}`),
			SkipApproval:       true,
			DisallowDelegation: true,
			PrepareArguments: func(args cancelArguments) (cancelArguments, error) {
				if args.ID == "" {
					return args, errors.New("subagent ID is required")
				}
				return args, nil
			},
			Execute: func(_ context.Context, args cancelArguments, env Environment) (ToolResult, error) {
				return encodeSubagentResult(map[string]string{"status": "cancel_requested"}, runtime.CancelSubagent(env, args.ID))
			},
		},
		Function[reportArguments]{
			Name:               "report_to_parent",
			InitiallyExposed:   true,
			Role:               Subagent,
			Description:        "向主代理提交有意义的纯文本进展，由主执行的后续回合接收。任务正常结束、失败或被停止时，系统自动交付终态报告，不需要额外调用本工具。",
			InputSchema:        []byte(`{"type":"object","properties":{"message":{"type":"string"}},"required":["message"],"additionalProperties":false}`),
			SkipApproval:       true,
			DisallowDelegation: true,
			PrepareArguments: func(args reportArguments) (reportArguments, error) {
				if args.Message == "" {
					return args, errors.New("report text is required")
				}
				return args, nil
			},
			Execute: func(ctx context.Context, args reportArguments, env Environment) (ToolResult, error) {
				return encodeSubagentResult(map[string]string{"status": "accepted"}, runtime.ReportToParent(ctx, env, args.Message))
			},
		},
	}
}

func waitForSubagents(ctx context.Context, runtime SubagentRuntime, env Environment, args waitArguments) (ToolResult, error) {
	waitCtx, cancel := context.WithTimeoutCause(ctx, waitTimeout, errWaitTimeout)
	defer cancel()
	reports, err := runtime.WaitSubagents(waitCtx, env, args.IDs, args.Mode == "all")
	result := waitResult{
		Status:   "ready",
		Mode:     args.Mode,
		AgentIDs: args.IDs,
		Reports:  reports,
	}
	if errors.Is(err, context.DeadlineExceeded) && errors.Is(context.Cause(waitCtx), errWaitTimeout) {
		if err := ctx.Err(); err != nil {
			return ToolResult{}, err
		}
		result.Status = "timed_out"
		result.Reports = []SubagentReceipt{}
		return JSONResult(result, nil)
	}
	return encodeSubagentResult(result, err)
}

func encodeSubagentResult(value any, err error) (ToolResult, error) {
	if err != nil && !errors.Is(err, errorcode.ErrStorage) && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		return NewToolError("native_tool_failed", err.Error()), nil
	}
	return JSONResult(value, err)
}
