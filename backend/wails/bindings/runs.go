package bindings

import (
	"context"

	"praxis/sdk"
)

// RunBindings 提供用户输入提交、Run 精确停止与主代理审批裁决的桌面绑定。
type RunBindings struct {
	runtime runtimeAccess
}

// SubmitUserInput 向已打开且启用项目下的会话提交主任务用户输入，仅返回 RunID 回执。
func (b *RunBindings) SubmitUserInput(
	ctx context.Context,
	req sdk.SubmitUserInputRequest,
) (sdk.SubmitResult, error) {
	app, err := b.runtime.readyApp()
	if err != nil {
		return sdk.SubmitResult{}, err
	}
	result, err := app.SubmitUserInput(ctx, req)
	if err != nil {
		return sdk.SubmitResult{}, wrapBindingError(err)
	}
	return result, nil
}

// CompactSession 在已打开且启用项目下的空闲会话中主动压缩主代理上下文并落盘摘要。
func (b *RunBindings) CompactSession(
	ctx context.Context,
	req sdk.CompactSessionRequest,
) (sdk.CompactResult, error) {
	app, err := b.runtime.readyApp()
	if err != nil {
		return sdk.CompactResult{}, err
	}
	result, err := app.CompactSession(ctx, req)
	if err != nil {
		return sdk.CompactResult{}, wrapBindingError(err)
	}
	return result, nil
}

// StopRun 按项目、会话、Agent 与 RunID 精确取消提交或请求停止运行，不等待结算完成。
func (b *RunBindings) StopRun(
	ctx context.Context,
	projectID string,
	sessionID string,
	agentID string,
	runID string,
) error {
	app, err := b.runtime.readyApp()
	if err != nil {
		return err
	}
	if err := app.StopRun(ctx, projectID, sessionID, agentID, runID); err != nil {
		return wrapBindingError(err)
	}
	return nil
}

// ResolveApproval 对主代理当前挂起的工具审批单执行单次批准或拒绝裁决。
func (b *RunBindings) ResolveApproval(ctx context.Context, decision sdk.ApprovalDecision) error {
	app, err := b.runtime.readyApp()
	if err != nil {
		return err
	}
	if err := app.ResolveApproval(ctx, decision); err != nil {
		return wrapBindingError(err)
	}
	return nil
}
