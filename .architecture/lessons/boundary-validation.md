---
archived: true
archived_to: [code-guardrails, code-style]
---

# 校验设计：先找不可信边界，再定归属

## 核心思考方式

做校验设计时，**第一问不是“这个模块该校验什么”，而是“不可信数据从哪里进入可信域”**。

先把整个系统所有不可信入口一次性画清，让每个边界各自只做一次校验与规范化；数据一旦越过边界进入内部可信区，后续调用链直接消费强类型或已规范化产物，不再层层设防。

## 两类检查正交分离

1. **静态格式 / 协议校验（只放不可信边界）**
   - 典型入口：外部宿主入参、本地配置文件、磁盘反序列化、第三方 HTTP/SSE 响应、模型生成的业务输出（工具参数 / 结构化判定）、真实 OS 副作用执行前（路径/符号链接逃逸检查）。
   - 原则：**一次校验、一次规范化、解析产物直接复用**，不在下游丢弃重解析。
2. **动态业务前置条件（归对应状态所有者）**
   - 典型场景：对象是否仍可用、并发忙碌冲突、配额与资源窗口上限、审批单是否已被消费或取消、扩展钩子改写后的二次非空检查。
   - 原则：谁掌握这份可变状态，谁在准入点或锁内检查，不与入口格式校验混在一层。

## 常见反模式

- **校验乱层**：把上层业务内容校验塞进下层纯执行模块（例如在模型请求层挂业务校验回调），导致职责耦合。
- **防御性重复校验**：跨多层反复 `TrimSpace`、反复判空、对内部代码自己构造的结构体或常量做格式校验。
- **把“无状态校验”和“运行时异常收敛”混为一谈**：纯执行层不做业务内容校验，但网络错误、流中断、上游重试等传输期异常应由它直接收敛处理，而不是无条件上抛给上层业务。

## 正反案例对照

### 案例 1：下层模型请求层不应挂载上层业务校验回调

**[BAD] 校验乱层：在底层请求执行器注入业务校验回调并混入传输重试**

```go
type Call struct {
	Provider Provider
	Request  Request
	Validate func(Response) error // 业务内容校验塞进底层纯执行层
}

// 风险审核把 JSON 判定解析挂在 Validate 回调里，靠闭包副作用带回结果
var assessment RiskAssessment
resp, err := caller.Do(ctx, Call{
	Request: req,
	Validate: func(r Response) error {
		if r.StopReason != StopCompleted && r.StopReason != StopSequence {
			return errors.New("risk review did not complete normally")
		}
		parsed, parseErr := parseRiskAssessment(r.Text(), policy.MaxReasonBytes)
		if parseErr != nil {
			return parseErr
		}
		assessment = parsed
		return nil
	},
})

// Caller.doAttempt 在流收尾后调用业务回调，又将其包装为供应商错误触发重试
if err == nil && call.Validate != nil {
	err = call.Validate(response)
}
if err != nil {
	return response, WrapModelError(err)
}
```

**[GOOD] 传输重试与业务内容校验正交分离**

```go
// 底层 modelcall 零业务校验，只收敛单次调用与传输层可重试故障（网络/EOF/408/429/5xx）
resp, err := modelcall.Retry(ctx, retryPolicy, func(attemptCtx context.Context, retryCount int) (modelcall.Response, error) {
	return client.Complete(attemptCtx, req)
})
if err != nil {
	return RiskReview{}, err
}

// 上层风险审核在自身“模型输出不可信边界”完成业务停止原因与 JSON 结构解析
if resp.StopReason != StopCompleted && resp.StopReason != StopSequence {
	return RiskReview{}, NewError(ErrExecutionContractError, nil, errors.New("risk review did not complete normally"))
}
assessment, err := parseRiskAssessment(resp.Text, policy.MaxReasonBytes)
if err != nil {
	return RiskReview{}, NewError(ErrExecutionContractError, nil, err)
}
return RiskReview{Assessment: assessment}, nil
```

### 案例 2：内部可信原语不应重复清洗入参或静默回退默认值

**[BAD] 防御性重复校验：内部日志构造器把上游已装配参数当成不可信输入**

```go
func OpenLogger(path string, opts LogOptions) (*Logger, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" || strings.ContainsAny(trimmed, "\x00\r\n") {
		return nil, NewError(ErrStorageError, nil, errors.New("log file path is invalid"))
	}
	cleaned := filepath.Clean(trimmed)
	if err := os.MkdirAll(filepath.Dir(cleaned), 0o700); err != nil {
		return nil, NewError(ErrStorageError, nil, err)
	}
	file, size, err := openLogFile(cleaned, os.O_CREATE|os.O_APPEND|os.O_WRONLY)
	if err != nil {
		return nil, NewError(ErrStorageError, nil, err)
	}
	if opts.MaxFileBytes <= 0 {
		opts.MaxFileBytes = defaultMaxLogFileBytes
	}
	if opts.MaxBackups <= 0 {
		opts.MaxBackups = defaultMaxLogBackups
	}
	// ...
}
```

**[GOOD] 路径与选项规范化归属启动装配边界，内部原语直接消费可信参数**

```go
func OpenLogger(path string, opts LogOptions) (*Logger, error) {
	// 仅保留真实 OS 副作用安全检查（如拒绝符号链接并原子打开目标文件）
	file, size, err := openLogFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY)
	if err != nil {
		return nil, NewError(ErrStorageError, nil, err)
	}
	sink := &rotatingFile{
		path:          path,
		maxFileBytes:  opts.MaxFileBytes,
		maxBackups:    opts.MaxBackups,
		maxEntryBytes: opts.MaxEntryBytes,
		file:          file,
		size:          size,
	}
	// ...
}
```

### 案例 3：不要丢弃刚构造的类型信息再反序列化重解析

**[BAD] 对内部自己编码出的 JSON 块二次 `Unmarshal` 分类**

```go
// 第一遍：把已知强类型块序列化为 json.RawMessage
case ToolResultBlock:
	raw, err := json.Marshal(requestToolResultBlock{Type: "tool_result", ToolUseID: ids[block.CallID]})
	messages = appendBlock(messages, "user", raw)

// 第二遍：把刚自己编码的 raw 重新反序列化，只为找出哪些是 tool_result
for _, raw := range message.Content {
	var header blockHeader
	if err := json.Unmarshal(raw, &header); err != nil {
		return anthropicContext{}, err
	}
	if header.Type == "tool_result" {
		results = append(results, raw)
	} else {
		others = append(others, raw)
	}
}
```

**[GOOD] 一次识别、直接复用类型标记；仅对外部不透明持久化载荷保留解析**

```go
var content, toolResults []json.RawMessage
appendBlock := func(blockRole string, raw json.RawMessage, toolResult bool) {
	if blockRole != role {
		flushMessage()
		role = blockRole
	}
	if toolResult {
		toolResults = append(toolResults, raw)
	} else {
		content = append(content, raw)
	}
}

// 内部强类型块直接传递 toolResult=true，零二次反序列化
case ToolResultBlock:
	raw, err := json.Marshal(requestToolResultBlock{Type: "tool_result", ToolUseID: ids[block.CallID]})
	appendBlock("user", raw, true)

// 仅对外部持久化保存的不透明原始载荷做头部识别
case ReasoningStateBlock:
	if messageRole == "user" && state.Payload != nil {
		var header blockHeader
		if err := json.Unmarshal(state.Payload, &header); err != nil {
			return err
		}
		toolResult = header.Type == "tool_result"
	}
	appendBlock(messageRole, state.Payload, toolResult)
```

### 案例 4：静态格式校验留守边界，动态业务前置条件归状态所有者

**[BAD] 在外部请求标签和内部状态层重复平行维护格式枚举**

```go
// 入口校验层手写平行字符串白名单，与领域枚举脱节；同时下游又重复判空与格式重检
type SetSessionApprovalModeRequest struct {
	SessionID string  `json:"sessionId" validate:"session_id"`
	Mode      *string `json:"mode" validate:"omitempty,oneof=ask auto yolo"`
}
```

**[GOOD] 边界统一复用单一领域格式规则，服务层只检查运行期可变状态**

```go
// 入口边界唯一一次格式校验（复用领域 ApprovalMode.Valid，区分 nil 与非法值）
type SetSessionApprovalModeRequest struct {
	SessionID string  `json:"sessionId" validate:"session_id"`
	Mode      *string `json:"mode" validate:"omitnil,approval_mode"`
}

// 内部状态所有者（Service）信任格式，只负责依赖可变状态的动态前置条件
func (s *Service) CreateSession(ctx context.Context, input CreateInput) (SessionInfo, error) {
	if existing, err := s.sessions.Get(ctx, input.SessionID); err == nil {
		if existing.ProjectID != input.ProjectID {
			return SessionInfo{}, ErrRequestConflict
		}
		return existing, nil
	} else if !errors.Is(err, ErrNotFound) {
		return SessionInfo{}, err
	}
	project, err := s.projects.Get(ctx, input.ProjectID)
	if err != nil {
		return SessionInfo{}, err
	}
	if project.State != ProjectActive {
		return SessionInfo{}, ErrRequestConflict
	}
	// ...
}
```
