# 模型协议契约

本文只定义模型通信协议的支持范围、请求与响应、结构化输出、流式事件及跨协议历史重放约束，不描述项目代码组织或业务流程。

## 支持范围

- 支持 OpenAI Chat Completions、OpenAI Responses 和 Anthropic Messages。
- 支持文本输入和输出、可选的严格 JSON Schema 输出、客户端 Function Calling、客户端驱动的延迟工具加载、可选 Usage，以及拒绝、截断和正常结束信号。
- 自定义 `stop_sequence` 命中属于正常结束，不等同于请求错误。
- 文本模式只消费响应正文；`annotations`、`citations` 等附加元数据不生成独立引用事件。
- 不支持多 choice、旧式 `function_call`、MCP、服务端工具、多模态输入或私有协议扩展。

## 结构化输出

未要求结构化输出时，不发送 JSON Schema 格式参数。要求结构化输出时，Schema 名称使用 1 至 64 字节的 ASCII 字母、数字、下划线或连字符，根 JSON Schema 的 `type` 必须为 `object`。具体 Schema 关键字是否可用，以目标协议及 Provider 的支持能力为准。

| 协议 | 请求参数 |
| --- | --- |
| OpenAI Chat Completions | `response_format: {type: "json_schema", json_schema: {name, schema, strict: true}}` |
| OpenAI Responses | `text: {format: {type: "json_schema", name, schema, strict: true}}` |
| Anthropic Messages | `output_config: {format: {type: "json_schema", schema}}`；与已设置的 `effort` 同时保留 |

结构化响应仍可能出现拒答、截断或无效内容；启用了 Schema 不等于响应一定满足 Schema。

## 流式响应与结束信号

- 按各协议定义的事件类型和字段结构解析流，不把不同协议的事件 Schema 混用。
- 区分正常结束、拒绝、截断和传输或协议错误；正常的停止序列不应转成错误。
- Usage 是可选数据；缺失 Usage 不影响正文消费，无效 Usage 不更新统计，也不使有效正文流失败。
- 工具请求必须使用结构化 Function Calling 数据，不把正文文本当作工具调用。

## 推理状态与续接

- **OpenAI Responses**：使用 `store: false`，通过 `reasoning.encrypted_content` 接收可重放的推理状态；只保留包含 `encrypted_content` 的 Reasoning Item。
- **Anthropic Messages**：保留签名 Thinking 和 `redacted_thinking` 原始载荷。Thinking 模式、预算与 Effort 依据请求配置，不按模型名称推断。
- **OpenAI Chat Completions**：不重放上述 opaque 推理状态。
- opaque 推理状态只有在 Provider、协议及 Model 标识均与原始响应匹配时才原样重放；来源不匹配时从本次请求中忽略，不转换成正文文本，也不跨协议迁移。
- Anthropic Thinking 续接缺少前导 Thinking 块时，仍按请求发送；是否接受或降级由目标 Provider 决定。
- 文本、工具请求和回执保持跨协议可转换；opaque 推理状态不作跨协议转换。

## 客户端延迟工具加载

延迟加载只暴露本次执行已授权的工具，不改变工具执行权限。`list_tools` 在所有协议中均为普通函数工具；`load_tools` 接收非空的 `names` 数组，成功回执以协议中立的 `LoadedTools` 记录加载事实。下一轮才允许调用新加载的工具；本次执行没有已授权延迟工具时，不发送发现、加载工具或延迟加载协议字段。

| 协议 | 声明与加载回执 |
| --- | --- |
| Anthropic Messages | 顶层 `tools` 发送初始工具与全部已授权延迟定义；成功加载回执编码为 `tool_result.content` 内的 `tool_reference` 块数组，每项使用 `tool_name` 引用工具。未加载或当前历史中仍有引用的工具带 `defer_loading: true`。使用 GA API，不发送 beta header；顶层 `cache_control: {type: "ephemeral"}` 推进自动缓存，延迟工具不设置块级缓存断点。 |
| OpenAI Responses | 顶层 `load_tools` 声明为 `{type: "tool_search", execution: "client", description, parameters}`；模型返回的 `tool_search_call` 使用 JSON 对象参数，归一为客户端 `load_tools` 调用。无状态重放时发送同一 `call_id` 的 `tool_search_call` 与 `tool_search_output`，后者以 `status: "completed"` 和 `tools` 数组交付已加载函数定义；空结果为 `[]`。未加载或当前历史搜索结果已交付的延迟定义不进入顶层 `tools`。 |
| OpenAI Chat Completions | 初始工具与统一已加载集合命中的延迟工具合并，按名称排序后作为普通 `function` 工具发送。 |

业务层只维护统一的已加载集合：活跃上下文中的 `Summary.LoadedTools` 与成功工具回执的 `LoadedTools` 取并集，再与本次 Run 已授权的延迟工具目录取交集。压缩生成的摘要持久化保存压缩前完整已加载集合，连续压缩、会话恢复及后续执行均保留该事实；重载后不再获准的工具不进入请求。初始定义与延迟定义在本次 Run 内固定。

Anthropic 与 OpenAI Responses 适配器在编码请求时记录实际生成的展开载体。Anthropic 历史中存在 `tool_reference` 的工具，顶层必须带 `defer_loading: true`；已加载但当前历史中没有对应引用的工具，顶层省略该延迟标记，作为常规工具直接发送。OpenAI Responses 历史中已有 `tool_search_output.tools` 交付定义的工具继续通过原生搜索结果展开；已加载但当前历史中没有对应交付项的工具，在顶层补充普通 `function` 定义。历史中仍有对应回执的工具保持原生延迟展开及工具前缀稳定；适配器不改变业务层的已加载集合与工具分类。

历史保持协议中立，适配器依据当前协议和本次 Run 的延迟目录重新编码，引用与搜索结果只包含该目录内的获准工具。没有已授权延迟工具时，历史 `load_tools` 按普通函数调用和回执重放。

仅支持客户端执行模式，OpenAI Responses 的 `execution: "server"` 不被接受；MCP 与服务端托管工具不在支持范围。请求直接使用上述官方协议，不按模型配置增加兼容开关。

## 工具调用 ID

- 各协议的工具请求及对应回执必须使用同一调用 ID。
- ID 为 1 至 64 字节的 ASCII 字母、数字、下划线或连字符时，可直接用于请求编码。
- 不满足目标协议格式的 ID 使用当前请求内无碰撞的映射值；请求及回执复用映射，历史中的原始 ID 保持不变。

## 官方协议参考

- [OpenAI Chat Completions](https://developers.openai.com/api/reference/resources/chat/subresources/completions)
- [OpenAI Responses 流式事件](https://developers.openai.com/api/reference/resources/responses/streaming-events)
- [OpenAI 结构化输出](https://developers.openai.com/api/docs/guides/structured-outputs)
- [OpenAI 客户端工具搜索](https://developers.openai.com/api/docs/guides/tools-tool-search)
- [Anthropic Messages 流式响应](https://platform.claude.com/docs/en/build-with-claude/streaming)
- [Anthropic 结构化输出](https://platform.claude.com/docs/en/build-with-claude/structured-outputs)
- [Anthropic 工具搜索](https://platform.claude.com/docs/en/agents-and-tools/tool-use/tool-search-tool)
- [Anthropic 提示词缓存](https://platform.claude.com/docs/en/build-with-claude/prompt-caching)
- [OpenAI 提示词缓存](https://developers.openai.com/api/docs/guides/prompt-caching)
