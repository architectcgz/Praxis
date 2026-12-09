package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"praxis/core"
)

const waitSubagentTimeout = 30 * time.Second

var errSubagentWaitTimeout = errors.New("subagent wait timed out")

// SubagentInfo 描述当前主 Run 下单个活跃或已结束子代理的状态摘要。
type SubagentInfo struct {
	AgentID      string          `json:"agentId"`
	RunID        string          `json:"runId"`
	Name         string          `json:"name"`
	DefinitionID string          `json:"definitionId"`
	State        core.AgentState `json:"state"`
	Outcome      core.RunOutcome `json:"outcome,omitempty"`
	Active       bool            `json:"active"`
}

// SubagentDefinition 提供可委派子代理模板的身份摘要，不含完整指令正文。
type SubagentDefinition struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// SubagentAssignment 是主代理委派独立子任务时的结构化入参。
type SubagentAssignment struct {
	Name         string   `json:"name,omitempty"`
	DefinitionID string   `json:"definitionId,omitempty"`
	Task         string   `json:"task"`
	AllowedTools []string `json:"allowedTools"`
}

// SubagentStartedResult 返回新启动子代理的标识与模板信息。
type SubagentStartedResult struct {
	AgentID      string `json:"agentId"`
	RunID        string `json:"runId"`
	Name         string `json:"name,omitempty"`
	DefinitionID string `json:"definitionId,omitempty"`
}

// SubagentReport 是子代理向主代理直接交付的阶段性进展或终态汇报。
type SubagentReport struct {
	AgentID string          `json:"agentId"`
	Outcome core.RunOutcome `json:"outcome,omitempty"`
	Final   bool            `json:"final"`
	Text    string          `json:"text,omitempty"`
	Error   *core.Failure   `json:"error,omitempty"`
}

// SubagentRuntime 由运行期装配注入，每次调用仅凭 Environment 定位当前所属主 Run 的子代理组。
type SubagentRuntime interface {
	ListSubagents(env Environment) ([]SubagentInfo, error)
	ListSubagentDefinitions(env Environment) ([]SubagentDefinition, error)
	StartSubagent(ctx context.Context, env Environment, assignment SubagentAssignment) (SubagentStartedResult, error)
	WaitSubagents(ctx context.Context, env Environment, agentIDs []string, waitAll bool) ([]SubagentReport, error)
	CancelSubagent(env Environment, agentID string) error
	ReportToMain(ctx context.Context, env Environment, text string) error
}

type waitSubagentArguments struct {
	AgentIDs []string `json:"agentIds"`
	Mode     string   `json:"mode"`
}

type waitSubagentResult struct {
	Status   string           `json:"status"`
	Mode     string           `json:"mode"`
	AgentIDs []string         `json:"agentIds"`
	Reports  []SubagentReport `json:"reports"`
}

type cancelSubagentArguments struct {
	AgentID string `json:"agentId"`
}

type reportToMainArguments struct {
	Text string `json:"text"`
}

// NewSubagentTools 构造全部 6 个动词开头的系统内置主子协作工具，启动装配期创建一次并只读共享。
func NewSubagentTools(host SubagentRuntime) []Tool {
	return []Tool{
		Function[struct{}]{
			Name:             ToolNameListSubagents,
			Role:             core.AgentRolePrimary,
			InitiallyExposed: true,
			IsReadOnly:       true,
			SkipApproval:     true,
			Description:      "查看当前主任务下所有活跃及已结束子代理的状态摘要（agentId、runId、name、definitionId、state、outcome 与 active）。",
			InputSchema:      []byte(`{"type":"object","properties":{},"additionalProperties":false}`),
			Execute: func(_ context.Context, _ struct{}, env Environment) (ToolResult, error) {
				items, err := host.ListSubagents(env)
				if items == nil {
					items = []SubagentInfo{}
				}
				return encodeSubagentResult(map[string][]SubagentInfo{"subagents": items}, err)
			},
		},
		Function[SubagentAssignment]{
			Name:             ToolNameStartSubagent,
			Role:             core.AgentRolePrimary,
			InitiallyExposed: true,
			SkipApproval:     true,
			Description: "异步委派一个上下文隔离的最小权限只读子代理执行明确子任务。" +
				"definitionId 可选（默认 delegate，可用 list_subagent_definitions 查看模板）；" +
				"allowedTools 必须显式指定授权给子代理的只读免审批可委派工具（无需工具时传空数组）。" +
				"子代理生命周期严格绑定当前主任务，主任务结束或停止时所有活跃子代理都会同步取消并收尾。",
			InputSchema: []byte(
				`{"type":"object","properties":{` +
					`"name":{"type":"string","description":"可选的子代理展示名称"},` +
					`"definitionId":{"type":"string","description":"可选的角色定义 ID，省略时默认 delegate"},` +
					`"task":{"type":"string","description":"清晰完整的子任务目标说明"},` +
					`"allowedTools":{"type":"array","items":{"type":"string"},"description":"授权给子代理的只读免审批工具名称列表"}` +
					`},"required":["task","allowedTools"],"additionalProperties":false}`,
			),
			PrepareArguments: prepareStartSubagentArguments,
			Execute: func(ctx context.Context, args SubagentAssignment, env Environment) (ToolResult, error) {
				return encodeSubagentResult(host.StartSubagent(ctx, env, args))
			},
		},
		Function[waitSubagentArguments]{
			Name:             ToolNameWaitSubagent,
			Role:             core.AgentRolePrimary,
			InitiallyExposed: true,
			SkipApproval:     true,
			Description: fmt.Sprintf(
				"等待指定子代理返回阶段性进展或终态汇报。mode 为 any 时收到新汇报或全部结束即返回，为 all 时等待全部目标结束。"+
					"单次最多等待 %d 秒；返回 timed_out 仅表示本次等待到期，不会取消仍在运行的子代理。",
				waitSubagentTimeout/time.Second,
			),
			InputSchema: []byte(
				`{"type":"object","properties":{` +
					`"agentIds":{"type":"array","minItems":1,"items":{"type":"string"},` +
					`"description":"要等待的子代理 agentId 列表"},` +
					`"mode":{"type":"string","enum":["any","all"],"description":"等待模式：any 或 all"}` +
					`},"required":["agentIds","mode"],"additionalProperties":false}`,
			),
			PrepareArguments: prepareWaitSubagentArguments,
			Execute: func(ctx context.Context, args waitSubagentArguments, env Environment) (ToolResult, error) {
				return waitForSubagents(ctx, host, env, args)
			},
		},
		Function[struct{}]{
			Name:         ToolNameListSubagentDefinitions,
			Role:         core.AgentRolePrimary,
			IsReadOnly:   true,
			SkipApproval: true,
			Description:  "列出可委派的子代理角色定义模板摘要（id、name 与可选 description，不含完整指令），供 start_subagent 的 definitionId 选用。",
			InputSchema:  []byte(`{"type":"object","properties":{},"additionalProperties":false}`),
			Execute: func(_ context.Context, _ struct{}, env Environment) (ToolResult, error) {
				definitions, err := host.ListSubagentDefinitions(env)
				if definitions == nil {
					definitions = []SubagentDefinition{}
				}
				return encodeSubagentResult(map[string][]SubagentDefinition{"definitions": definitions}, err)
			},
		},
		Function[cancelSubagentArguments]{
			Name:         ToolNameCancelSubagent,
			Role:         core.AgentRolePrimary,
			SkipApproval: true,
			Description:  "取消当前主任务下不再需要的活跃子代理；若需调整子任务方向，应先取消再重新委派。",
			InputSchema: []byte(
				`{"type":"object","properties":{` +
					`"agentId":{"type":"string","description":"目标子代理 agentId"}` +
					`},"required":["agentId"],"additionalProperties":false}`,
			),
			PrepareArguments: func(args cancelSubagentArguments, _ Environment) (cancelSubagentArguments, error) {
				if strings.TrimSpace(args.AgentID) == "" {
					return args, invalidToolCallError(
						"agentId",
						"required",
						errors.New("cancel_subagent requires agentId"),
					)
				}
				return args, nil
			},
			Execute: func(_ context.Context, args cancelSubagentArguments, env Environment) (ToolResult, error) {
				err := host.CancelSubagent(env, args.AgentID)
				return encodeSubagentResult(map[string]string{
					"status":  "cancel_requested",
					"agentId": args.AgentID,
				}, err)
			},
		},
		Function[reportToMainArguments]{
			Name:             ToolNameReportToMain,
			Role:             core.AgentRoleSubagent,
			InitiallyExposed: true,
			SkipApproval:     true,
			Description:      "向主代理提交阶段性纯文本进展，供主代理通过 wait_subagent 接收。任务正常完成、失败或被取消时系统自动回流终态结论，无需重复汇报。",
			InputSchema: []byte(
				`{"type":"object","properties":{` +
					`"text":{"type":"string","description":"阶段性进展纯文本正文"}` +
					`},"required":["text"],"additionalProperties":false}`,
			),
			PrepareArguments: func(args reportToMainArguments, _ Environment) (reportToMainArguments, error) {
				if strings.TrimSpace(args.Text) == "" {
					return args, invalidToolCallError("text", "required", errors.New("report_to_main requires text"))
				}
				return args, nil
			},
			Execute: func(ctx context.Context, args reportToMainArguments, env Environment) (ToolResult, error) {
				err := host.ReportToMain(ctx, env, args.Text)
				return encodeSubagentResult(map[string]string{"status": "accepted"}, err)
			},
		},
	}
}

func prepareStartSubagentArguments(args SubagentAssignment, _ Environment) (SubagentAssignment, error) {
	if strings.TrimSpace(args.Task) == "" {
		return args, invalidToolCallError("task", "required", errors.New("start_subagent requires task"))
	}
	if args.AllowedTools == nil {
		return args, invalidToolCallError(
			"allowedTools",
			"required",
			errors.New("start_subagent requires allowedTools array"),
		)
	}
	for _, name := range args.AllowedTools {
		if strings.TrimSpace(name) == "" {
			return args, invalidToolCallError(
				"allowedTools",
				"invalid",
				errors.New("allowedTools contains empty tool name"),
			)
		}
	}
	return args, nil
}

func prepareWaitSubagentArguments(args waitSubagentArguments, _ Environment) (waitSubagentArguments, error) {
	if len(args.AgentIDs) == 0 {
		return args, invalidToolCallError(
			"agentIds",
			"empty",
			errors.New("wait_subagent requires at least one agentId"),
		)
	}
	for _, agentID := range args.AgentIDs {
		if strings.TrimSpace(agentID) == "" {
			return args, invalidToolCallError("agentIds", "invalid", errors.New("agentIds contains empty value"))
		}
	}
	if args.Mode != "any" && args.Mode != "all" {
		return args, invalidToolCallError("mode", "invalid", errors.New("wait_subagent mode must be any or all"))
	}
	return args, nil
}

func waitForSubagents(
	ctx context.Context,
	host SubagentRuntime,
	env Environment,
	args waitSubagentArguments,
) (ToolResult, error) {
	waitCtx, cancel := context.WithTimeoutCause(ctx, waitSubagentTimeout, errSubagentWaitTimeout)
	defer cancel()

	reports, err := host.WaitSubagents(waitCtx, env, args.AgentIDs, args.Mode == "all")
	if errors.Is(err, context.DeadlineExceeded) && errors.Is(context.Cause(waitCtx), errSubagentWaitTimeout) {
		if ctx.Err() != nil {
			return ToolResult{}, ctx.Err()
		}
		// 单次 30s 等待超时属于正常业务状态，不取消子代理，也不返回错误码。
		return JSONResult(waitSubagentResult{
			Status:   "timed_out",
			Mode:     args.Mode,
			AgentIDs: args.AgentIDs,
			Reports:  []SubagentReport{},
		}, nil)
	}
	if reports == nil {
		reports = []SubagentReport{}
	}
	return encodeSubagentResult(waitSubagentResult{
		Status:   "ready",
		Mode:     args.Mode,
		AgentIDs: args.AgentIDs,
		Reports:  reports,
	}, err)
}

func encodeSubagentResult(value any, err error) (ToolResult, error) {
	if err == nil {
		return JSONResult(value, nil)
	}
	if errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, core.ErrStorageError) ||
		errors.Is(err, core.ErrExecutionStorageError) {
		return ToolResult{}, err
	}
	if coreErr, ok := errors.AsType[*core.Error](err); ok && coreErr != nil {
		switch coreErr.Code {
		case core.ErrInvalidToolCall,
			core.ErrToolNotAvailable,
			core.ErrToolExecutionFailed,
			core.ErrToolTimeout,
			core.ErrToolInterrupted,
			core.ErrToolOutputSaveFailed:
			return ToolResult{}, coreErr
		}
	}
	return ToolResult{}, toolExecutionFailedError("", err)
}
