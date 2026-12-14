---
stage: logic
scope: 使用结构化错误码的分层应用、跨层错误传播或一次操作产生主次多个失败的路径
triggers:
  - 设计结构化错误码协议、编写外部/OS/DB/协议适配层分类、跨层错误包装、出站脱敏、关闭次错或错误日志
  - 按入口/阶段造多套同义错误码、底层包粗码逼上层拆 os.ErrNotExist 重包、同层混返原生错与结构化错、中间层无条件 NewError 遮蔽内层码、errors.Join 污染主错链或边记日志边上抛
rule: 错误码只表达故障本质（What）而与阶段/入口（Where）解耦；底层一次分类且同层口径一致；中间层用 %w 透传不遮蔽内层码、主错优先且单点记日志；冻结契约投影与脱敏只在单一出口完成。
---

# 错误契约、What/Where 解耦与跨层单点处理

## 根本错因

跨层错误处理链上最常见的五类契约违约：
1. **错误码混入阶段/入口语义（What/Where 耦合）**：把“发生在哪一阶段/入口（启动/请求/运行/子步骤）”揉进本应只表达故障本质的错误码，为同一故障造出多套同义码（如 `storage.error` 与 `execution.storage_error`），逼迫整条链路做跨域改码与重包装；
2. **底层半成品包装与口径混杂**：适配层把缺失/冲突/损坏一并包成粗码，或同家族辅助函数混返原生错与结构化错，逼迫上层反拆 `os.ErrNotExist` 嵌套重包或复制 `errors.AsType` 放行梯子；
3. **中间层无条件重包遮蔽内层码**：Go `errors.As`/`errors.AsType` 与外层优先 `CodeOf` 只命中链上最外层结构化错，中间层用粗粒度 `NewError(..., err)` 补上下文或为附 `stage` 嵌套同类码，直接遮蔽精准内层码；
4. **主次错倒挂与错误链污染**：关闭/回滚次错覆盖主错，或用 `errors.Join`/双 `%w` 把诊断次错并入主错 `Unwrap` 链，导致上层 `errors.Is` 误命中次错分支；
5. **脱敏失守与重复日志**：出站参数泄露用户输入、密钥、上游正文或原始异常文本；底层/中间层既打错误日志又返回错误，导致同一次故障被多层重复告警。

## 适用边界

只判断错误码正交性（What/Where 解耦）及既定错误的分类、跨层包装、主次错保留、脱敏与单点日志。接口本身是否应收窄返回类型或由上游消化失败，先看[上游契约](../architecture/upstream-contract-narrowing.md)；调用方 `ctx.Err()` 归哪层转码及自派生局部超时隔离，见[取消边界](./cancellation-boundaries.md)。不把出口白名单复制到每个内部构造器。

## 审查要点

- **错误码只表达 What，与 Where 解耦**：稳定错误码保持正交，只描述故障本质（如 `not_found` / `conflict` / `corrupted` / `storage_error` / `config_invalid` / `upstream_error` / `timeout`），不按调用入口或执行阶段（启动/请求/运行/子阶段）派生多套同义码；“发生在哪（Where）”由外层响应信封、事件/终态载体（启动结果、运行终态事件、步骤记录）或单点日志字段表达，让底层一次分类后的错误沿 `%w` 保真透传至出口。**[EXCEPTION]** 仅当外部/跨端**已冻结契约**强制要求按入口/阶段区分错误码或携带阶段参数时，在**唯一协议出口**按显式白名单映射/增补，绝不在中间层散落改码套壳；新协议设计一律优先 What/Where 解耦。
- **底层适配一次完整分类**：在 OS/DB/协议最底适配边界一次区分所有已知类别（`not_found` / `conflict` / `corrupted` / 通用 I/O），不包粗码逼上层拆原始哨兵重包；遇持久化损坏时保留原文件不动以便诊断恢复。
- **同层错误形态统一**：同一层/子包辅助家族保持返回口径一致（全返原生/哨兵错由包出口统一转，或全返结构化错），不混返两类错误逼出重复 `errors.AsType` 放行梯子。
- **中间层禁无条件结构化重包（outer-wins 陷阱）**：编排与中间层仅用 `fmt.Errorf("...: %w", err)` 附诊断上下文，严禁无条件包粗粒度结构化错遮蔽精准内层码，也不为附阶段参数嵌套重复结构化错（如 `ErrTimeout -> ErrTimeout`）。
- **主错优先且隔离诊断次错（Go 核对 `%w` / `%v` / `errors.Join`）**：
  - 清理/关闭/回滚次错绝不覆盖主错；`%w` 与 `errors.Join` 会挂入 `Unwrap` 链改变 `errors.Is`/`errors.As` 匹配，`%v` 仅作诊断文本不进链。
  - 仅平级且无控制流冲突的聚合（如批量关闭、多观察钩子）可用 `errors.Join`；主次分明且次错可能命中哨兵（如 `context.Canceled`/`DeadlineExceeded`）或业务码时，主错用 `%w`、次错用 `%v`（或在产生边界记一次日志）。
- **出口白名单脱敏**：出站稳定错误码对齐项目协议，参数仅允许白名单安全字段（严禁用户输入原文、密钥、上游正文或原始异常文本）。
- **单点记日志（Handle errors once）**：每条错误只处理一次——要么在吞掉/降级/顶层出口处记日志，要么包装上下文上抛；严禁底层或中间层记完错误日志又返回给外层再次记录。

## 正反例对照

### 例 1：白名单脱敏参数 + 主错误优先并保留关闭次错

前提：`Write` 失败时对外契约主错明确为 `ErrStorageError`；`Close` 同为底层文件 I/O 次错，仅用于诊断留痕，不能覆盖 `Write` 主错。

**[BAD] 出站参数泄露原始异常文本与用户输入，且 `Close` 次错覆盖写盘主错**

```go
func writeRecord(path string, userInput string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return NewError(ErrStorageError, map[string]any{"raw": err.Error(), "input": userInput}, err)
	}
	_, err = f.Write(data)
	if closeErr := f.Close(); closeErr != nil {
		return closeErr // 吞掉了可能更关键的 Write 主错
	}
	return err
}
```

**[GOOD] 出站参数仅携带脱敏白名单键，主错保留在 `%w` 链、关闭次错以 `%v` 留痕不覆盖主错**

```go
func writeRecord(path string, resource string, data []byte) (err error) {
	f, openErr := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if openErr != nil {
		return NewError(ErrStorageError, map[string]any{ErrParamResource: resource}, openErr)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			if err == nil {
				err = NewError(ErrStorageError, map[string]any{ErrParamResource: resource}, closeErr)
			} else {
				err = fmt.Errorf("%w (close failed: %v)", err, closeErr)
			}
		}
	}()
	if _, writeErr := f.Write(data); writeErr != nil {
		return NewError(ErrStorageError, map[string]any{ErrParamResource: resource}, writeErr)
	}
	return nil
}
```

### 例 2（Go）：主次错与控制流哨兵错（如 `context.Canceled`）并存时隔离错误链

前提：外层 `ctx` 取消触发收尾落盘，但落盘发生磁盘 I/O 故障；按契约存储故障为主错，原取消原因仅保留诊断上下文，上游存在 `errors.Is(err, context.Canceled)` 分支。

**[BAD] 用 `errors.Join` 把取消错并入主错链，导致上游按 `errors.Is` 误判为纯取消并吞掉存储故障**

```go
func persistInterrupted(writeErr error, cancelErr error) error {
	storageErr := NewError(ErrStorageError, nil, writeErr)
	return errors.Join(storageErr, cancelErr) // errors.Is(err, context.Canceled) 为 true！
}

// 上游调用方
if errors.Is(err, context.Canceled) {
	return ctx.Err() // 误命中，storageErr 被静默丢弃
}
```

**[GOOD] 主错用 `%w` 保持错误链契约，次错用 `%v` 保留完整日志上下文，不污染上游分支**

```go
func persistInterrupted(writeErr error, cancelErr error) error {
	storageErr := NewError(ErrStorageError, nil, writeErr)
	return fmt.Errorf("%w (during: %v)", storageErr, cancelErr)
}

// 上游调用方
// errors.Is(err, ErrStorageError) == true
// errors.Is(err, context.Canceled) == false -> 不会误伤取消分支，日志仍完整包含 cancelErr 文本
```

**[EXCEPTION] 真正平级的多错聚合适用 `errors.Join`**

如依次执行多个只读观察钩子并汇总失败，或 `CloseAll` 关闭多个句柄且调用方不按子错做冲突的控制流分支时，各子错地位平等，使用 `errors.Join(errs...)` 合理。

### 例 3（Go）：适配边界一次完整分类且同层返回口径统一，消除上层拆包重包与放行梯子

前提：文件存储适配器负责将 OS 错误映射为结构化 `*AppError`；同一协议解码子包中的辅助函数由包出口 `Complete` 统一调用。

**[BAD] 适配层把所有 OS 错一锅包成 `ErrStorageError` 逼上层拆 `os.ErrNotExist` 嵌套重包；解码辅助混返原生错与 `*AppError` 逼出重复 `AsType` 梯子**

```go
// 错误 1：底层半成品包装，缺失/冲突/损坏全部抹成 ErrStorageError
func openRecordFile(path string) (*os.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, NewError(ErrStorageError, nil, err)
	}
	return f, nil
}

// 上层被迫穿透 *AppError 反查 os.ErrNotExist，并嵌套出 ErrNotFound -> ErrStorageError
func loadRecord(path string) (Record, error) {
	f, err := openRecordFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Record{}, NewError(ErrNotFound, nil, err)
		}
		return Record{}, err
	}
	defer f.Close()
	return parseRecord(f)
}

// 错误 2：同层解码函数混返原生 error 与 *AppError，每个调用方都得复制 AsType 放行梯子
func decodePayload(raw []byte) (Payload, error) {
	var env wireEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return Payload{}, err // 原生 json 错误
	}
	if env.UpstreamErr != nil {
		return Payload{}, NewError(ErrUpstreamFailed, nil, errors.New(env.UpstreamErr.Type)) // 已是 *AppError
	}
	if env.Content == "" {
		return Payload{}, errors.New("empty content") // 又是原生 error
	}
	return Payload{Text: env.Content}, nil
}

func (p *Protocol) Complete(raw []byte) (Payload, error) {
	payload, err := decodePayload(raw)
	if err != nil {
		if _, ok := errors.AsType[*AppError](err); ok { // 被迫重复放行
			return Payload{}, err
		}
		return Payload{}, NewError(ErrContractViolation, nil, err)
	}
	return payload, nil
}
```

**[GOOD] 适配边界一次区分全部已知类别；同层解码家族统一返回口径（全结构化或全原生并在单一出口转换）**

```go
// 正确 1：在最贴近 OS 边界一次完整分类（缺失 / 非普通文件损坏 / 通用 I/O），上层直接消费
func openRecordFile(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, NewError(ErrNotFound, nil, err)
		}
		return nil, NewError(ErrStorageError, nil, err)
	}
	if !info.Mode().IsRegular() {
		return nil, NewError(ErrStorageCorrupted, nil, fmt.Errorf("non-regular file: %s", info.Mode()))
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, NewError(ErrNotFound, nil, err)
		}
		return nil, NewError(ErrStorageError, nil, err)
	}
	return f, nil
}

// 上层直接消费完整分类结果，不再拆包 os.ErrNotExist 或二次嵌套 *AppError
func loadRecord(path string) (Record, error) {
	f, err := openRecordFile(path)
	if err != nil {
		return Record{}, err
	}
	defer f.Close()
	return parseRecord(f)
}

// 排他创建同理：在适配边界直接把 os.ErrExist 映射为 ErrConflict
func createRecordFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, NewError(ErrConflict, nil, err)
		}
		return nil, NewError(ErrStorageError, nil, err)
	}
	return f, nil
}

// 正确 2：同一解码边界统一返回结构化 *AppError，调用方零 AsType 放行梯子
// （或全家族统一返回原生/哨兵错，仅在 Complete 出口一次性映射，二者择一但禁止混用）
func decodePayload(raw []byte) (Payload, error) {
	var env wireEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return Payload{}, NewError(ErrContractViolation, nil, err)
	}
	if env.UpstreamErr != nil {
		return Payload{}, NewError(ErrUpstreamFailed, nil, errors.New(env.UpstreamErr.Type))
	}
	if env.Content == "" {
		return Payload{}, NewError(ErrContractViolation, nil, errors.New("empty content"))
	}
	return Payload{Text: env.Content}, nil
}

func (p *Protocol) Complete(raw []byte) (Payload, error) {
	return decodePayload(raw)
}
```

**[EXCEPTION]** 刻意保持领域无关的底层共享原语包（如通用路径安全检查包统一返回 `ErrPathNotFound`、`ErrSymlinkNotAllowed`、`ErrPathOutsideRoot` 等哨兵错）由各业务域自行映射为领域错误码是合理设计——前提是该包内所有函数保持一致的哨兵/原生返回口径，不中途混入半成品结构化错。

### 例 4（Go）：What 与 Where 解耦且中间层用 `%w` 透传，消除同义错误码与外层遮蔽

前提：`CodeOf(err)` 通过 `errors.AsType[*AppError](err)` 按链从外向内查找，**最外层 `*AppError` 会覆盖内层错误码**；存储层已完整分类为 `ErrStorageCorrupted`、`ErrConflict`、`ErrStorageError` 等正交本质码（What）。

**[BAD] 把阶段/入口（Where）揉进错误码造出多套同义码；中间层无条件改码/重包遮蔽内层精准码，或为附 `stage` 嵌套同类码**

```go
// 错误 1：为运行期另造 ErrRunStorageError 并无条件重包，外层直接遮蔽存储层精准的 ErrStorageCorrupted / ErrConflict
func (o *Orchestrator) commitStep(ctx context.Context, entry Entry) error {
	if err := o.store.Append(ctx, entry); err != nil {
		return NewError(ErrRunStorageError, nil, err) // CodeOf(err) 恒命中外层 ErrRunStorageError！
	}
	return nil
}

// 错误 2：为表达 Where（stage）把已有 ErrTimeout 再套一层 ErrTimeout
func (o *Orchestrator) runSummary(ctx context.Context) error {
	if err := o.callModel(ctx); err != nil {
		if CodeOf(err) == ErrTimeout {
			return NewError(ErrTimeout, map[string]any{"stage": "summary"}, err) // ErrTimeout -> ErrTimeout 嵌套
		}
		return err
	}
	return nil
}
```

**[GOOD] 错误码只表达正交的 What，中间层仅用 `%w` 附诊断前缀保真透传；Where 由外层事件/响应信封与单点日志承载**

```go
type Failure struct {
	Code   ErrorCode
	Params map[string]any
}

type RunFailedEvent struct {
	RunID   string
	Stage   string  // Where：由外层事件/响应信封承载阶段与入口，不塞进错误码命名
	Failure Failure // What：原样透出底层一次分类的正交本质码
}

// 正确 1：中间层只附诊断前缀，完整保留底层 ErrStorageCorrupted / ErrConflict / ErrStorageError
func (o *Orchestrator) commitStep(ctx context.Context, entry Entry) error {
	if err := o.store.Append(ctx, entry); err != nil {
		return fmt.Errorf("commit step %s: %w", entry.ID, err)
	}
	return nil
}

// 正确 2：中间层不因阶段改码或嵌套 ErrTimeout，直接沿 %w 保真上抛
func (o *Orchestrator) runSummary(ctx context.Context) error {
	if err := o.callModel(ctx); err != nil {
		return fmt.Errorf("run summary: %w", err)
	}
	return nil
}

// 正确 3：单一出口提取正交 What 码，并由外层事件信封与日志字段表达 Where（无需跨域同义码映射）
func (o *Orchestrator) finishWithError(runID string, stage string, err error) RunFailedEvent {
	failure := Failure{Code: ErrInternal}
	if appErr, ok := errors.AsType[*AppError](err); ok {
		failure = Failure{
			Code:   appErr.Code,
			Params: maps.Clone(appErr.Params),
		}
	}
	slog.Error("run failed", "runId", runID, "stage", stage, "code", failure.Code, "err", err)
	return RunFailedEvent{
		RunID:   runID,
		Stage:   stage,
		Failure: failure,
	}
}
```

**[EXCEPTION]**
1. **已冻结的外部/跨端协议**：若既有外部契约强制要求按入口/阶段区分错误码（如把 `ErrConfigInvalid` 投影为 `ErrRunProviderError`、把 `ErrStorageError` 投影为 `ErrRunStorageError`）或在错误参数中附带 `stage`，只在**单一协议出口**用显式白名单映射并克隆增补参数（如下），绝不在中间各层散落改码包装或嵌套 `*AppError`；新协议设计一律优先 What/Where 解耦。

```go
// 仅在冻结契约的单一协议出口做显式白名单投影，不污染内部各中间层
func projectFrozenRunFailure(stage string, err error) Failure {
	appErr, ok := errors.AsType[*AppError](err)
	if !ok {
		var params map[string]any
		if stage != "" {
			params = map[string]any{"stage": stage}
		}
		return Failure{
			Code:   ErrRunFailed,
			Params: params,
		}
	}
	code := appErr.Code
	switch code {
	case ErrConfigInvalid:
		code = ErrRunProviderError
	case ErrStorageError:
		code = ErrRunStorageError
	}
	params := maps.Clone(appErr.Params)
	if stage != "" && params["stage"] == nil {
		if params == nil {
			params = map[string]any{}
		}
		params["stage"] = stage
	}
	return Failure{
		Code:   code,
		Params: params,
	}
}
```

2. **主错显式升级**：若收尾故障本身上升为更高优先级的主错（例如在记录模型失败时落盘发生磁盘故障，按契约存储失败必须替代原模型错成为主错），则按例 2 以主错 `%w` + 原错 `%v` 显式升级，不属于无条件重包。

### 例 5（Go）：单点记日志（Handle errors once），禁止底层边记日志边上抛

前提：顶层入口 `handleShutdown` 是错误处理终点（向宿主/进程收口且不再向上游日志层抛错）；内部阶段函数通过返回值向入口报告失败。

**[BAD] 下层 `shutdownServices` 记完错误日志又把同一错误返回，外层 `handleShutdown` 再次记日志，一次故障触发重复告警**

```go
func (a *App) shutdownServices(ctx context.Context) error {
	if err := a.coordinator.Shutdown(ctx); err != nil {
		slog.Error("shutdown coordinator failed", "err", err) // 记了日志却未消化错误
		return err
	}
	return nil
}

func (a *App) handleShutdown(ctx context.Context) {
	if err := a.shutdownServices(ctx); err != nil {
		slog.Error("app shutdown failed", "err", err) // 同一故障被重复记录
	}
}
```

**[GOOD] 下层只用 `%w` 附上下文并向上返回，由顶层边界单点记录一次完整错误日志并收口**

```go
func (a *App) shutdownServices(ctx context.Context) error {
	if err := a.coordinator.Shutdown(ctx); err != nil {
		return fmt.Errorf("shutdown coordinator: %w", err)
	}
	return nil
}

// 顶层唯一处理边界：记录一次完整错误链日志后收口（RPC/HTTP 协议出口同理，记一次日志后仅返回脱敏错误响应）
func (a *App) handleShutdown(ctx context.Context) {
	if err := a.shutdownServices(ctx); err != nil {
		slog.Error("app shutdown failed", "code", CodeOf(err), "err", err)
	}
}
```

**[EXCEPTION]** 当本层明确**消化并吸收**了错误（例如降级返回默认值、忽略非关键缓存写入失败、丢弃次要清理错），或在无错误返回通道的独立后台 goroutine 中运行，本层就是唯一处理点，必须在此记一次日志。
