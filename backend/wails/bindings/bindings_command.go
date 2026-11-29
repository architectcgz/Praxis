package bindings

import (
	"praxis/internal/identity"
	"praxis/internal/model"
	sessionservice "praxis/internal/service/session"
	"praxis/wails/validation"
	"strings"
)

type CommandBindings struct{ host Host }

type StartRunRequest struct {
	SubmissionID   string `json:"submissionId" validate:"id"`
	SessionID      string `json:"sessionId" validate:"session_id"`
	Prompt         string `json:"prompt" validate:"run_prompt"`
	ProviderID     string `json:"providerId" validate:"required,config_id"`
	ModelID        string `json:"modelId" validate:"required,id"`
	ReasoningLevel string `json:"reasoningLevel" validate:"omitempty,id"`
}

type StartRunResponse struct {
	RunID string `json:"runId"`
}

type StopRunRequest struct {
	SessionID string `json:"sessionId" validate:"session_id"`
	RunID     string `json:"runId" validate:"id"`
}

type ToolDecisionRequest struct {
	SessionID string `json:"sessionId" validate:"session_id"`
	AgentID   string `json:"agentId" validate:"agent_id"`
	RunID     string `json:"runId" validate:"id"`
	CallID    string `json:"callId" validate:"id"`
}

type ToolApproval struct {
	ToolDecisionRequest
	Name        string `json:"name"`
	RuleID      string `json:"ruleId"`
	Arguments   string `json:"arguments"`
	Action      string `json:"action"`
	RiskVerdict string `json:"riskVerdict"`
	RiskReason  string `json:"riskReason"`
}

type ToolCancelRequest struct {
	SessionID string `json:"sessionId" validate:"session_id"`
	AgentID   string `json:"agentId" validate:"agent_id"`
	RunID     string `json:"runId" validate:"id"`
	CallID    string `json:"callId" validate:"id"`
}

// StartRun 以本次提交的模型选择启动一次执行，已有主执行时直接拒绝。
func (b *CommandBindings) StartRun(wire StartRunRequest) (StartRunResponse, error) {
	wire.Prompt = strings.TrimSpace(wire.Prompt)
	wire.ProviderID = strings.TrimSpace(wire.ProviderID)
	wire.ModelID = strings.TrimSpace(wire.ModelID)
	wire.ReasoningLevel = strings.TrimSpace(wire.ReasoningLevel)
	if err := validation.Struct(wire); err != nil {
		return StartRunResponse{}, publicInputError(b.host, "CommandBindings.StartRun.request", err)
	}
	ctx, services, err := b.host.BindingContext()
	if err != nil {
		return StartRunResponse{}, err
	}
	runID, err := services.Sessions.StartRun(ctx, sessionservice.StartRunInput{
		SubmissionID: identity.TaskID(wire.SubmissionID),
		SessionID:    identity.SessionID(wire.SessionID),
		Prompt:       wire.Prompt,
		ModelChoice: model.Choice{
			ProviderID:     wire.ProviderID,
			ModelID:        wire.ModelID,
			ReasoningLevel: wire.ReasoningLevel,
		},
	})
	if err != nil {
		return StartRunResponse{}, publicError(b.host, "CommandBindings.StartRun", err)
	}
	return StartRunResponse{RunID: runID.String()}, nil
}

func (b *CommandBindings) StopRun(wire StopRunRequest) error {
	if err := validation.Struct(wire); err != nil {
		return publicInputError(b.host, "CommandBindings.StopRun.request", err)
	}
	ctx, services, err := b.host.BindingContext()
	if err != nil {
		return err
	}
	return publicError(b.host, "CommandBindings.StopRun", services.Sessions.StopRun(ctx, identity.SessionID(wire.SessionID), identity.RunID(wire.RunID)))
}

func publicToolApprovals(values []sessionservice.ToolApproval) []ToolApproval {
	result := make([]ToolApproval, 0, len(values))
	for _, value := range values {
		review := value.Review
		result = append(result, ToolApproval{
			ToolDecisionRequest: ToolDecisionRequest{
				SessionID: value.Call.SessionID.String(),
				AgentID:   value.Call.AgentID.String(),
				RunID:     value.Call.RunID.String(),
				CallID:    value.Call.CallID,
			},
			Name:        string(value.Call.Name),
			Arguments:   string(value.Arguments),
			RuleID:      value.Decision.RuleID,
			Action:      string(value.Decision.Action),
			RiskVerdict: string(review.Assessment.Verdict),
			RiskReason:  review.Assessment.Reason,
		})
	}
	return result
}

func (b *CommandBindings) ApproveToolCall(wire ToolDecisionRequest) error {
	return b.decideToolCall(wire, true)
}

func (b *CommandBindings) DenyToolCall(wire ToolDecisionRequest) error {
	return b.decideToolCall(wire, false)
}

func (b *CommandBindings) decideToolCall(wire ToolDecisionRequest, approve bool) error {
	if err := validation.Struct(wire); err != nil {
		return publicInputError(b.host, "CommandBindings.ToolDecision.request", err)
	}
	ctx, services, err := b.host.BindingContext()
	if err != nil {
		return err
	}

	params := sessionservice.ToolDecision{
		SessionID: identity.SessionID(wire.SessionID),
		AgentID:   identity.AgentID(wire.AgentID),
		RunID:     identity.RunID(wire.RunID),
		CallID:    wire.CallID,
	}
	if approve {
		err = services.Sessions.ApproveToolCall(ctx, params)
	} else {
		err = services.Sessions.DenyToolCall(ctx, params)
	}
	if err != nil {
		return publicError(b.host, "CommandBindings.ToolDecision", err)
	}
	return nil
}

func (b *CommandBindings) StopToolCall(wire ToolCancelRequest) error {
	if err := validation.Struct(wire); err != nil {
		return publicInputError(b.host, "CommandBindings.StopToolCall.request", err)
	}
	ctx, services, err := b.host.BindingContext()
	if err != nil {
		return err
	}
	request := sessionservice.ToolControl{
		SessionID: identity.SessionID(wire.SessionID),
		AgentID:   identity.AgentID(wire.AgentID),
		RunID:     identity.RunID(wire.RunID),
		CallID:    wire.CallID,
	}
	return publicError(b.host, "CommandBindings.StopToolCall", services.Sessions.StopToolCall(ctx, request))
}
