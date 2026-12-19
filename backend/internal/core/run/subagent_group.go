package run

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"praxis/core"
	"praxis/internal/core/session"
	"praxis/internal/platform"
	"praxis/internal/tools"
)

// parentRun 冻结 SubagentGroup 所需的主任务只读上下文与最小委派校验入口，避免持有可变 *Run 形成循环引用。
type parentRun struct {
	deps               runDeps
	agents             core.AgentDefinitions
	ctx                context.Context
	id                 string
	sess               *session.Session
	agentID            string
	model              core.ModelConfig
	validateDelegation func([]string) ([]tools.Tool, *tools.CallError)
}

// SubagentGroup 只服务本次主任务；工具执行器在返回前排空全部调用，因此关组时没有在途的派发。
type SubagentGroup struct {
	parent  parentRun
	mu      sync.Mutex
	closed  bool
	active  int
	slots   map[string]*subagentSlot
	order   []string
	reports []tools.SubagentReport
	signal  chan struct{}
}

type subagentSlot struct {
	info   tools.SubagentInfo
	run    *Run
	cancel context.CancelCauseFunc
	done   chan struct{}
}

func newSubagentGroup(parent parentRun) *SubagentGroup {
	return &SubagentGroup{
		parent: parent,
		slots:  make(map[string]*subagentSlot),
		signal: make(chan struct{}),
	}
}

func (g *SubagentGroup) ListSubagentDefinitions() []tools.SubagentDefinition {
	defs := g.parent.agents.Delegatable()
	result := make([]tools.SubagentDefinition, 0, len(defs))
	for _, def := range defs {
		result = append(result, tools.SubagentDefinition{
			ID:          def.ID,
			Name:        def.Name,
			Description: def.Description,
		})
	}
	return result
}

func (g *SubagentGroup) ListSubagents() []tools.SubagentInfo {
	g.mu.Lock()
	defer g.mu.Unlock()
	result := make([]tools.SubagentInfo, 0, len(g.order))
	for _, id := range g.order {
		result = append(result, g.slots[id].info)
	}
	return result
}

func (g *SubagentGroup) snapshots() []ActiveRun {
	g.mu.Lock()
	defer g.mu.Unlock()
	result := make([]ActiveRun, 0, g.active)
	for _, id := range g.order {
		if slot := g.slots[id]; slot.info.Active {
			result = append(result, slot.run.snapshot())
		}
	}
	return result
}

func (g *SubagentGroup) StartSubagent(
	ctx context.Context, callID string, a tools.SubagentAssignment,
) (tools.SubagentStartedResult, error) {
	parent := g.parent
	definition := parent.agents.Delegate()
	if a.DefinitionID != "" {
		var ok bool
		definition, ok = parent.agents.DelegatableByID(a.DefinitionID)
		if !ok {
			return tools.SubagentStartedResult{}, core.NewError(
				core.ErrInvalidToolCall,
				map[string]any{
					core.ErrParamField:  "definitionId",
					core.ErrParamReason: "invalid",
				},
				fmt.Errorf("subagent definition %q is not delegatable", a.DefinitionID),
			)
		}
	}
	authorized, callErr := parent.validateDelegation(a.AllowedTools)
	if callErr != nil {
		return tools.SubagentStartedResult{}, callErr
	}
	if err := ctx.Err(); err != nil {
		return tools.SubagentStartedResult{}, err
	}
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return tools.SubagentStartedResult{}, core.NewError(
			core.ErrToolNotAvailable,
			nil,
			errors.New("subagent group is closed"),
		)
	}
	if g.active >= maxActiveSubagents {
		g.mu.Unlock()
		return tools.SubagentStartedResult{}, core.NewError(
			core.ErrToolNotAvailable,
			nil,
			fmt.Errorf("active subagent limit %d reached", maxActiveSubagents),
		)
	}
	g.active++
	g.mu.Unlock()

	name := strings.TrimSpace(a.Name)
	if name == "" {
		name = definition.Name
	}
	now := time.Now().UTC()
	header := core.NewHistoryHeader(core.AgentRoleSubagent, name, definition.ID, parent.agentID, now)
	directive := core.NewMessageEntry(now, core.Message{
		Role:    core.MessageRoleUser,
		Origin:  core.MessageOriginDirective,
		Content: []core.ContentBlock{core.NewTextBlock(a.Task)},
	})
	id := platform.NewSubagentID()
	agent, first, err := parent.sess.RegisterSubagent(ctx, id, header, directive)
	if err != nil {
		g.mu.Lock()
		g.active--
		g.mu.Unlock()
		return tools.SubagentStartedResult{}, err
	}
	// 工具调用结束不会取消子任务，只有主任务或该子任务自己的停止信号能取消它。
	child, cancel := context.WithCancelCause(parent.ctx)
	r := &Run{
		deps:         parent.deps,
		ctx:          child,
		id:           platform.NewRunID(),
		sess:         parent.sess,
		agent:        agent,
		model:        parent.model,
		instructions: definition.Instructions,
	}
	r.bindTools(authorized, g)
	r.startClock()
	slot := &subagentSlot{
		info: tools.SubagentInfo{
			AgentID:      id,
			RunID:        r.id,
			Name:         name,
			DefinitionID: definition.ID,
			State:        core.AgentExecuting,
			Active:       true,
		},
		run:    r,
		cancel: cancel,
		done:   make(chan struct{}),
	}
	g.mu.Lock()
	g.slots[id] = slot
	g.order = append(g.order, id)
	g.mu.Unlock()
	r.emit("", core.SubagentStarted{
		Name:           name,
		DefinitionID:   definition.ID,
		CreatedAt:      now,
		ParentAgentID:  parent.agentID,
		ParentRunID:    parent.id,
		CallID:         callID,
		InitialHistory: []core.HistoryEntry{first},
	})
	go g.execute(slot)
	return tools.SubagentStartedResult{
		AgentID:      id,
		RunID:        r.id,
		Name:         name,
		DefinitionID: definition.ID,
	}, nil
}

func (g *SubagentGroup) execute(slot *subagentSlot) {
	defer close(slot.done)
	r := slot.run
	r.emit("", core.RunStarted{StartedAt: r.startedAt})
	outcome, failure := r.execute()
	slot.cancel(errExecutionCancelled)
	g.mu.Lock()
	slot.info.Active = false
	slot.info.Outcome = outcome
	switch outcome {
	case core.RunOutcomeCompleted:
		slot.info.State = core.AgentIdle
	case core.RunOutcomeInterrupted:
		slot.info.State = core.AgentInterrupted
	case core.RunOutcomeFailed:
		slot.info.State = core.AgentFailed
	}
	g.active--
	slot.run = nil
	g.reportLocked(tools.SubagentReport{
		AgentID: slot.info.AgentID,
		Final:   true,
		Outcome: outcome,
		Text:    r.finalText,
		Error:   failure,
	})
	g.mu.Unlock()
	r.emit("", core.SubagentReleased{})
}

func (g *SubagentGroup) CancelSubagent(agentID string) bool {
	return g.cancel(agentID, "", errExecutionCancelled)
}

func (g *SubagentGroup) stop(id, runID string, cause error) error {
	if !g.cancel(id, runID, cause) {
		return core.NewError(
			core.ErrNotFound,
			map[string]any{core.ErrParamResource: "agent"},
			fmt.Errorf("active subagent %q run %q not found", id, runID),
		)
	}
	return nil
}

func (g *SubagentGroup) cancel(id, runID string, cause error) bool {
	g.mu.Lock()
	slot := g.slots[id]
	if slot == nil || !slot.info.Active || (runID != "" && slot.info.RunID != runID) {
		g.mu.Unlock()
		return false
	}
	g.mu.Unlock()
	slot.cancel(cause)
	return true
}

func (g *SubagentGroup) ReportToMain(ctx context.Context, agentID, runID, text string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	slot := g.slots[agentID]
	if g.closed || slot == nil || !slot.info.Active || slot.info.RunID != runID {
		return core.NewError(
			core.ErrToolNotAvailable,
			nil,
			fmt.Errorf("subagent %q run %q cannot report to main", agentID, runID),
		)
	}
	g.reportLocked(tools.SubagentReport{AgentID: agentID, Text: text})
	return nil
}

func (g *SubagentGroup) reportLocked(report tools.SubagentReport) {
	g.reports = append(g.reports, report)
	close(g.signal)
	g.signal = make(chan struct{})
}

// WaitSubagents 只在整次等待满足时取走报告。超时保留已到达的部分，多个等待者不能重复消费。
func (g *SubagentGroup) WaitSubagents(
	ctx context.Context, ids []string, all bool,
) ([]tools.SubagentReport, error) {
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		g.mu.Lock()
		reports, ready, err := g.takeReportsLocked(wanted, all)
		signal := g.signal
		g.mu.Unlock()
		if ready || err != nil {
			return reports, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-signal:
		}
	}
}

func (g *SubagentGroup) takeReportsLocked(wanted map[string]bool, all bool) ([]tools.SubagentReport, bool, error) {
	// 以当前槽位 Active 作为是否仍在运行的唯一判据，避免非终态进展或历史终态报告误判运行中任务已结束。
	hasActive := false
	for id := range wanted {
		slot := g.slots[id]
		if slot == nil {
			return nil, false, core.NewError(
				core.ErrInvalidToolCall,
				map[string]any{
					core.ErrParamField:  "agentIds",
					core.ErrParamReason: "invalid",
				},
				fmt.Errorf("subagent %q not found in current run", id),
			)
		}
		if slot.info.Active {
			hasActive = true
		}
	}
	var result []tools.SubagentReport
	for _, report := range g.reports {
		if wanted[report.AgentID] {
			result = append(result, report)
		}
	}
	if hasActive && (all || len(result) == 0) {
		return nil, false, nil
	}
	g.reports = slices.DeleteFunc(g.reports, func(r tools.SubagentReport) bool { return wanted[r.AgentID] })
	return result, true, nil
}

// CloseAndWait 连已结算但还在投递释放事件的子任务也要等完，确保主终态是最后一个任务终态。
func (g *SubagentGroup) CloseAndWait() {
	g.mu.Lock()
	g.closed = true
	slots := make([]*subagentSlot, 0, len(g.slots))
	for _, slot := range g.slots {
		slots = append(slots, slot)
	}
	g.mu.Unlock()
	for _, slot := range slots {
		slot.cancel(errExecutionCancelled)
	}
	for _, slot := range slots {
		<-slot.done
	}
}
