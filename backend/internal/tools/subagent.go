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

// SubagentRuntime 是绑定到单个主 Run 子代理组的运行期句柄，供主子协作工具查询、派发、等待、取消与回传进展。
type SubagentRuntime interface {
	ListSubagents() []SubagentInfo
	ListSubagentDefinitions() []SubagentDefinition
	StartSubagent(ctx context.Context, callID string, assignment SubagentAssignment) (SubagentStartedResult, error)
	WaitSubagents(ctx context.Context, agentIDs []string, waitAll bool) ([]SubagentReport, error)
	CancelSubagent(agentID string) bool
	ReportToMain(ctx context.Context, agentID, runID, text string) error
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

type subagentToolSpec struct {
	definition      ToolDefinition
	role            core.AgentRole
	exposeInitially bool
}

var (
	specListSubagents = subagentToolSpec{
		definition: ToolDefinition{
			Name: ToolNameListSubagents,
			Description: "List status summaries of all active and finished subagents in the current main run " +
				"(agentId, runId, name, definitionId, state, outcome, and active).",
			InputSchema: []byte(`{"type":"object","properties":{},"additionalProperties":false}`),
		},
		role:            core.AgentRolePrimary,
		exposeInitially: true,
	}
	specStartSubagent = subagentToolSpec{
		definition: ToolDefinition{
			Name: ToolNameStartSubagent,
			Description: "Asynchronously start an isolated, least-privilege read-only subagent for a focused task. " +
				"definitionId is optional (defaults to delegate; use list_subagent_definitions to inspect options). " +
				"allowedTools must explicitly list authorized read-only, approval-free delegatable tools " +
				"(or [] for none). " +
				"Subagents are bound to the current main run and are canceled when the main run ends or stops.",
			InputSchema: []byte(
				`{"type":"object","properties":{` +
					`"name":{"type":"string","description":"Optional display name for the subagent"},` +
					`"definitionId":{"type":"string",` +
					`"description":"Optional role definition ID; defaults to delegate"},` +
					`"task":{"type":"string",` +
					`"description":"Clear, self-contained description of the delegated task"},` +
					`"allowedTools":{"type":"array","items":{"type":"string"},` +
					`"description":"Authorized read-only, approval-free tools granted to the subagent"}` +
					`},"required":["task","allowedTools"],"additionalProperties":false}`,
			),
		},
		role:            core.AgentRolePrimary,
		exposeInitially: true,
	}
	specWaitSubagent = subagentToolSpec{
		definition: ToolDefinition{
			Name: ToolNameWaitSubagent,
			Description: fmt.Sprintf(
				"Wait for specified subagents to deliver progress or final reports. "+
					"mode=any returns on the first new report or once all finish; "+
					"mode=all waits until all targets finish. "+
					"Each call waits at most %d seconds; timed_out only ends this wait "+
					"and does not cancel running subagents.",
				waitSubagentTimeout/time.Second,
			),
			InputSchema: []byte(
				`{"type":"object","properties":{` +
					`"agentIds":{"type":"array","minItems":1,"items":{"type":"string"},` +
					`"description":"List of target subagent agentIds to wait for"},` +
					`"mode":{"type":"string","enum":["any","all"],"description":"Wait mode: any or all"}` +
					`},"required":["agentIds","mode"],"additionalProperties":false}`,
			),
		},
		role:            core.AgentRolePrimary,
		exposeInitially: true,
	}
	specListSubagentDefinitions = subagentToolSpec{
		definition: ToolDefinition{
			Name: ToolNameListSubagentDefinitions,
			Description: "List delegatable subagent role definition summaries (id, name, and optional description, " +
				"without full instructions) for choosing start_subagent definitionId.",
			InputSchema: []byte(`{"type":"object","properties":{},"additionalProperties":false}`),
		},
		role: core.AgentRolePrimary,
	}
	specCancelSubagent = subagentToolSpec{
		definition: ToolDefinition{
			Name: ToolNameCancelSubagent,
			Description: "Cancel an active subagent in the current main run that is no longer needed; " +
				"to change direction, cancel first and start a new subagent.",
			InputSchema: []byte(
				`{"type":"object","properties":{` +
					`"agentId":{"type":"string","description":"Target subagent agentId"}` +
					`},"required":["agentId"],"additionalProperties":false}`,
			),
		},
		role: core.AgentRolePrimary,
	}
	specReportToMain = subagentToolSpec{
		definition: ToolDefinition{
			Name: ToolNameReportToMain,
			Description: "Send an intermediate plain-text progress report to the main agent for wait_subagent. " +
				"Final outcomes on completion, failure, or cancellation are reported automatically; do not duplicate.",
			InputSchema: []byte(
				`{"type":"object","properties":{` +
					`"text":{"type":"string","description":"Plain-text intermediate progress update"}` +
					`},"required":["text"],"additionalProperties":false}`,
			),
		},
		role:            core.AgentRoleSubagent,
		exposeInitially: true,
	}
	subagentToolSpecs = [...]subagentToolSpec{
		specListSubagents,
		specStartSubagent,
		specWaitSubagent,
		specListSubagentDefinitions,
		specCancelSubagent,
		specReportToMain,
	}
)

// SubagentDescriptors 返回适用于指定角色的主子协作工具只读描述符；role 为空时返回全部 6 个描述符。
func SubagentDescriptors(role core.AgentRole) []ToolDescriptor {
	descriptors := make([]ToolDescriptor, 0, len(subagentToolSpecs))
	for _, spec := range subagentToolSpecs {
		if role != "" && spec.role != role {
			continue
		}
		descriptors = append(descriptors, ToolDescriptor{
			Definition:      spec.definition,
			ExposeInitially: spec.exposeInitially,
		})
	}
	return descriptors
}

// NewSubagentTools 构造绑定到指定 SubagentRuntime 的全部 6 个主子协作工具。
func NewSubagentTools(host SubagentRuntime) []Tool {
	return []Tool{
		Function[struct{}]{
			Name:             specListSubagents.definition.Name,
			Description:      specListSubagents.definition.Description,
			InputSchema:      specListSubagents.definition.InputSchema,
			Role:             specListSubagents.role,
			InitiallyExposed: specListSubagents.exposeInitially,
			IsReadOnly:       true,
			SkipApproval:     true,
			Execute: func(_ context.Context, _ struct{}, _ Environment) ToolResult {
				return jsonResult(map[string][]SubagentInfo{"subagents": host.ListSubagents()})
			},
		},
		Function[SubagentAssignment]{
			Name:             specStartSubagent.definition.Name,
			Description:      specStartSubagent.definition.Description,
			InputSchema:      specStartSubagent.definition.InputSchema,
			Role:             specStartSubagent.role,
			InitiallyExposed: specStartSubagent.exposeInitially,
			SkipApproval:     true,
			PrepareArguments: prepareStartSubagentArguments,
			Execute: func(ctx context.Context, args SubagentAssignment, env Environment) ToolResult {
				return startSubagent(ctx, host, env.CallID, args)
			},
		},
		Function[waitSubagentArguments]{
			Name:             specWaitSubagent.definition.Name,
			Description:      specWaitSubagent.definition.Description,
			InputSchema:      specWaitSubagent.definition.InputSchema,
			Role:             specWaitSubagent.role,
			InitiallyExposed: specWaitSubagent.exposeInitially,
			SkipApproval:     true,
			PrepareArguments: prepareWaitSubagentArguments,
			Execute: func(ctx context.Context, args waitSubagentArguments, _ Environment) ToolResult {
				return waitForSubagents(ctx, host, args)
			},
		},
		Function[struct{}]{
			Name:             specListSubagentDefinitions.definition.Name,
			Description:      specListSubagentDefinitions.definition.Description,
			InputSchema:      specListSubagentDefinitions.definition.InputSchema,
			Role:             specListSubagentDefinitions.role,
			InitiallyExposed: specListSubagentDefinitions.exposeInitially,
			IsReadOnly:       true,
			SkipApproval:     true,
			Execute: func(_ context.Context, _ struct{}, _ Environment) ToolResult {
				return jsonResult(map[string][]SubagentDefinition{
					"definitions": host.ListSubagentDefinitions(),
				})
			},
		},
		Function[cancelSubagentArguments]{
			Name:             specCancelSubagent.definition.Name,
			Description:      specCancelSubagent.definition.Description,
			InputSchema:      specCancelSubagent.definition.InputSchema,
			Role:             specCancelSubagent.role,
			InitiallyExposed: specCancelSubagent.exposeInitially,
			SkipApproval:     true,
			PrepareArguments: func(args cancelSubagentArguments, _ Environment) (cancelSubagentArguments, *CallError) {
				if strings.TrimSpace(args.AgentID) == "" {
					return args, invalidToolCallError(
						"agentId",
						"required",
						"cancel_subagent requires agentId.",
						nil,
					)
				}
				return args, nil
			},
			Execute: func(_ context.Context, args cancelSubagentArguments, _ Environment) ToolResult {
				if !host.CancelSubagent(args.AgentID) {
					return toolExecutionFailedResult(
						"The target subagent is not active or was not found. "+
							"Use list_subagents to inspect subagent states.",
						core.ErrNotFound,
					)
				}
				return jsonResult(map[string]string{
					"status":  "cancel_requested",
					"agentId": args.AgentID,
				})
			},
		},
		Function[reportToMainArguments]{
			Name:             specReportToMain.definition.Name,
			Description:      specReportToMain.definition.Description,
			InputSchema:      specReportToMain.definition.InputSchema,
			Role:             specReportToMain.role,
			InitiallyExposed: specReportToMain.exposeInitially,
			SkipApproval:     true,
			PrepareArguments: func(args reportToMainArguments, _ Environment) (reportToMainArguments, *CallError) {
				if strings.TrimSpace(args.Text) == "" {
					return args, invalidToolCallError("text", "required", "report_to_main requires text.", nil)
				}
				return args, nil
			},
			Execute: func(ctx context.Context, args reportToMainArguments, env Environment) ToolResult {
				if err := host.ReportToMain(ctx, env.AgentID, env.RunID, args.Text); err != nil {
					if ctxErr := ctx.Err(); ctxErr != nil {
						return NewToolInterrupted(core.ToolInterruptCanceled, toolCanceledMessage, ctxErr)
					}
					if errors.Is(err, core.ErrToolNotAvailable) {
						return toolNotAvailableError(
							"",
							"Reporting to the main agent is no longer available.",
							err,
						).Result()
					}
					return toolExecutionFailedResult(
						"Failed to deliver the progress report to the main agent.",
						err,
					)
				}
				return jsonResult(map[string]string{"status": "accepted"})
			},
		},
	}
}

func prepareStartSubagentArguments(args SubagentAssignment, _ Environment) (SubagentAssignment, *CallError) {
	if strings.TrimSpace(args.Task) == "" {
		return args, invalidToolCallError("task", "required", "start_subagent requires task.", nil)
	}
	if args.AllowedTools == nil {
		return args, invalidToolCallError(
			"allowedTools",
			"required",
			"start_subagent requires an allowedTools array.",
			nil,
		)
	}
	for _, name := range args.AllowedTools {
		if strings.TrimSpace(name) == "" {
			return args, invalidToolCallError(
				"allowedTools",
				"invalid",
				"allowedTools must not contain empty tool names.",
				nil,
			)
		}
	}
	return args, nil
}

func prepareWaitSubagentArguments(args waitSubagentArguments, _ Environment) (waitSubagentArguments, *CallError) {
	if len(args.AgentIDs) == 0 {
		return args, invalidToolCallError(
			"agentIds",
			"empty",
			"wait_subagent requires at least one agentId.",
			nil,
		)
	}
	for _, agentID := range args.AgentIDs {
		if strings.TrimSpace(agentID) == "" {
			return args, invalidToolCallError("agentIds", "invalid", "agentIds must not contain empty values.", nil)
		}
	}
	if args.Mode != "any" && args.Mode != "all" {
		return args, invalidToolCallError("mode", "invalid", "wait_subagent mode must be 'any' or 'all'.", nil)
	}
	return args, nil
}

// startSubagent 启动隔离的只读子代理；外层取消按取消返回，注册历史等运行期故障归为可恢复的 tool_execution_failed。
func startSubagent(
	ctx context.Context,
	host SubagentRuntime,
	callID string,
	args SubagentAssignment,
) ToolResult {
	started, err := host.StartSubagent(ctx, callID, args)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return NewToolInterrupted(core.ToolInterruptCanceled, toolCanceledMessage, ctxErr)
		}
		if callErr, ok := errors.AsType[*CallError](err); ok {
			return callErr.Result()
		}
		if errors.Is(err, core.ErrInvalidToolCall) {
			return invalidToolCallError(
				"definitionId",
				"invalid",
				"The requested subagent definition is invalid or not delegatable. "+
					"Use list_subagent_definitions to inspect available definitions.",
				err,
			).Result()
		}
		if errors.Is(err, core.ErrToolNotAvailable) {
			return toolNotAvailableError(
				"",
				"Cannot start another subagent right now. "+
					"Wait for or cancel an active subagent before starting a new one.",
				err,
			).Result()
		}
		// 注册子代理历史失败等底层错误归为可恢复工具失败，保留诊断 cause，不影响同批其他调用。
		return toolExecutionFailedResult("Failed to start the subagent.", err)
	}
	return jsonResult(started)
}

func waitForSubagents(
	ctx context.Context,
	host SubagentRuntime,
	args waitSubagentArguments,
) ToolResult {
	waitCtx, cancel := context.WithTimeoutCause(ctx, waitSubagentTimeout, errSubagentWaitTimeout)
	defer cancel()

	reports, err := host.WaitSubagents(waitCtx, args.AgentIDs, args.Mode == "all")
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return NewToolInterrupted(core.ToolInterruptCanceled, toolCanceledMessage, ctxErr)
		}
		if errors.Is(err, context.DeadlineExceeded) && errors.Is(context.Cause(waitCtx), errSubagentWaitTimeout) {
			// 单次 30s 等待超时属于正常业务状态，不取消子代理，也不返回错误码。
			return jsonResult(waitSubagentResult{
				Status:   "timed_out",
				Mode:     args.Mode,
				AgentIDs: args.AgentIDs,
				Reports:  []SubagentReport{},
			})
		}
		if errors.Is(err, core.ErrInvalidToolCall) {
			return invalidToolCallError(
				"agentIds",
				"invalid",
				"One or more requested subagent IDs were not found in this run. "+
					"Use list_subagents to inspect active and finished subagents.",
				err,
			).Result()
		}
		return toolExecutionFailedResult("Failed to wait for subagents.", err)
	}
	if reports == nil {
		reports = []SubagentReport{}
	}
	return jsonResult(waitSubagentResult{
		Status:   "ready",
		Mode:     args.Mode,
		AgentIDs: args.AgentIDs,
		Reports:  reports,
	})
}
