## 模块 3 / 12：后端模型协议适配

已逐文件通读 24 个文件，以当前工作树为准，包括未提交的 `anthropic/encoder.go`。未修改仓库文件、未运行测试、未启动服务。

### `provider/`

- `backend/internal/provider/tool_call_ids.go:14–47` — 为分配映射，先遍历整段历史收集 ID，再遍历整段历史；同一合法 ID 在调用和回执处还会分别跑正则。全部调用点是 `anthropic/encoder.go:27`、`openai_chat/encoder.go:17`、`openai_responses/encoder.go:27`。一次收集首次出现顺序和原始 ID 集合，再按唯一 ID 分配；保留合法 ID 原样、调用与回执共用映射、替代值不碰撞。
- `backend/internal/provider/provider.go:99–116` — `ActiveTools` 每次克隆、建集合、重排。全部调用点是 `engine/modelcall/caller.go:381`、`engine/run/tools.go:212`、`openai_chat/provider.go:101`；有延迟工具的目录由 `engine/run/run_tools.go:19–41` 按名称准备，摘要和审核不带延迟工具。可线性归并两份有序目录，在同一未变请求的预算与 Chat 编码之间复用展开结果；不要把它当成 Anthropic/Responses 的实际 wire 工具列表。

### `router/router.go`、三个协议的 `provider.go`

- `backend/internal/provider/router/router.go:48–89`；`backend/internal/provider/anthropic/provider.go:17–76`、`backend/internal/provider/openai_chat/provider.go:13–68`、`backend/internal/provider/openai_responses/provider.go:15–73` — Router 是三个 `New` 的唯一调用方，`engine/modelcall/caller.go:443` 只消费 `provider.Provider`。每次尝试都构造三套同形适配器之一，再重复执行 POST、公共 Header、`Open`、`Start`。收窄具体适配器类型，共用已编码请求的 HTTP/SSE 流程；各协议继续拥有端点、授权头、版本头、请求 DTO 和解码器。不把重试移进适配器，也不删除发送前的取消检查或缺密钥错误。
- `backend/internal/provider/anthropic/provider.go:80–99,104–111` — Thinking 预算先按冻结的 `Mode` 校验，随后 `ReasoningLevel == "off"` 又把模式替换为 `disabled`；前面的校验可能拦住本来不发送预算的请求。`buildPayload` 仅由 `Stream:58` 调用，`engine/run/compression.go:152–158` 确实会缩小请求输出上限。先确定最终 Thinking 模式，再校验真正发送的预算；保留启用模式下的动态限额检查。
- `backend/internal/provider/openai_responses/provider.go:144–150` — 空输入兜底放在整份请求序列化之后。`buildPayload` 只由 `Stream:55` 调用；普通迭代、摘要、审核分别由 `engine/run/compression.go:22`、`context/compress.go:311,361–372`、`engine/approval/review.go:53–58,80–89` 提供非空系统提示，而 `encoder.go:20–26` 总会把它编码为输入项。当前生产链可去掉这个兜底；若保留适配器独立处理空上下文的能力，把检查提前到 Marshal 之前。

### `httpclient/http.go`、`streaming/`

- `backend/internal/provider/httpclient/http.go:71–98` — **优先修正公开错误边界。** `DecodeErrorResponse` 唯一调用方是 `streaming/stream.go:32`，它把非 2xx 响应原文拼进 `Error()`；三个解码器的远端错误事件也直接使用远端消息（`anthropic/decoder.go:53`、`openai_chat/protocol_chunk.go:64–69`、`openai_responses/decoder.go:79–81,478–482`）。这些错误会进入 `engine/modelcall/caller.go:150–155,248–250` 的实时通知和历史，以及 `engine/run/settle.go:142–145` 的结束说明；Wails 并不会再次脱敏这些字段。公开说明使用本地安全文案，保留 HTTP 状态（含 429）、读取上限和可诊断原因；读取失败分支保留错误链而不是 `%v` 转成文本。不能用已知推理值的字符串替换代替这条边界。
- `backend/internal/provider/streaming/stream.go:44–76` — 正常解码结束后显式 `Close`，退出时又 `defer Close`，取消回调还可能同时关闭。`Start` 只有三个协议 `provider.go:76 / :68 / :73` 调用；唯一流消费者 `engine/modelcall/caller.go:433–456` 提前退出时会取消并排空。统一响应体的关闭入口，保留取消时中断阻塞读取、发送终态前释放响应体，以及终态通知语义。
- `backend/internal/provider/streaming/stream.go:81–95` — `RedactError` 在同一次调用中两次取 `err.Error()`；调用方只有 `Start:68` 和 Anthropic、Responses 的 HTTP 失败分支。取一次原始展示文本，无敏感值时直接返回；保留 `Unwrap` 和现有脱敏行为。
- `backend/internal/provider/streaming/sse.go:17–21,80–83` — `SSEEvent.ID` 只写不读。`Next` 的三个消费者只读 `Type`、`Data`（`anthropic/decoder.go:36–49`、`openai_chat/decoder.go:29–40`、`openai_responses/decoder.go:58–70`），没有重连或 `Last-Event-ID` 路径。可忽略 `id` 内容；仍将该行计入帧上限，保留注释、多行 `data` 和 EOF 不提交未闭合帧的规则。
- `backend/internal/provider/streaming/sse.go:43–93` — 上述三个 `Next` 调用点还各自重复“检查取消 → 读帧 → 将终态前 EOF 归类为断流”。可把这段共同逻辑收进流读取入口；`[DONE]`、`message_stop`、Responses 终态仍由各自协议判定。

### 三个协议的 JSON 解码入口

- `backend/internal/provider/anthropic/protocol.go:70–84`、`backend/internal/provider/openai_chat/protocol_chunk.go:58–72,100–167`、`backend/internal/provider/openai_responses/protocol.go:136–150` — 三份 `decodeObject` 逻辑相同；Chat 的 chunk 和三个自定义 `UnmarshalJSON` 已建字段映射，又交给它重建；Anthropic 的事件/块/增量分派与 Responses 的事件/item/part 分派也分别对同一对象做“头部一次、具体类型一次”的字段扫描（`anthropic/protocol_events.go:95–134`、`protocol_blocks.go:43–82,119–144`；`openai_responses/protocol_events.go:167–177,313–316`、`protocol_items.go:67–113,160–184`）。共用对象字段读取和必填检查，已解出的映射直接传给分派与校验。保留各协议独立 DTO、拒绝必填字段缺失或 `null`、已知字段类型检查，以及对未知附加字段的兼容。

### `anthropic/`

- `backend/internal/provider/anthropic/protocol_blocks.go:16–20,37–40,70–83,87–116` — `Raw` 为所有块再解一份对象，只在 `decoder.go:152–165` 的 Thinking/Redacted Thinking 路径使用。`deltaType()` 从未调用，`deltaHeader.Type`、`Citation` 和文本块 `Citations` 也没有后续消费；增量靠具体类型分派。仅为推理块保留原始扩展字段；增量保留类型分派和必要字段校验，不保存未消费的元数据。`tool_use.input` 在 `:72` 已解成对象，可顺手记录是否为空，供 `decoder.go:121–128` 做占位冲突检查，不再解第二遍。
- `backend/internal/provider/anthropic/protocol_events.go:48–56,72–80` — `message_start.message.content` 唯一消费者在 `decoder.go:55`，只检查它必须为空；当前却先把非空数组的每项解成 `contentBlockUnion`，再拒绝整条事件。只需验证必填、非空值的数组形状及长度，不必分派其元素。
- `backend/internal/provider/anthropic/decoder.go:29–30,64–69,91–99,171–227` — 块索引必须连续追加，却用 map 并重查同一个索引是否存在；首个 `message_delta` 已确认所有块关闭，此后不允许再加块，后续 delta 和 `message_stop` 又扫描一遍。文本块的 `block.Text += delta.Text` 也没有后续读者，初始正文和增量均已直接发出。改用有序块列表，复用第一次关闭确认和已映射的停止原因，删掉正文累积；保留外部索引检查、缺失停止原因错误、签名校验和工具终态后释放。
- `backend/internal/provider/anthropic/encoder.go:64–149`、`backend/internal/provider/anthropic/protocol.go:43–46` — 当前工作树已移除普通用户块的二次分类扫描；剩余开销是把新构造的块逐个 Marshal 成 `RawMessage`，再由 `provider.go:143` 编码整份请求。`encodeEntry` 仅由 `encodeContext:56` 调用。可让新块保持类型化、由请求统一编码，opaque 载荷继续用 `RawMessage`；保留相邻同角色合并、回执优先排序和历史载荷报错定位。不能把当前对持久化 raw 的解析当成已验证数据直接删掉。
- `backend/internal/provider/anthropic/encoder.go:152–171`、`backend/internal/provider/openai_responses/encoder.go:152–170` — 两个 `sensitiveStateValues` 的全部调用都在各自 `Stream` 的 HTTP 失败或 SSE 启动分支（Anthropic `provider.go:74,76`；Responses `provider.go:70,73`）。两者都会另扫整段历史、解析本次未重放的状态，且直接解引用 `State`，绕过编码时的 `CanReplayReasoningState`。在选择并校验实际重放载荷时生成脱敏值，两条失败路径共用；保留来源三元组绑定和 HTTP/SSE 两条路径的脱敏。

### `openai_chat/`

- `backend/internal/provider/openai_chat/protocol_chunk.go:11–20,51–56` — `ServiceTier`、`SystemFingerprint`、`Obfuscation` 和错误的 `Code`、`Param` 无消费者；`decodeChunk` 唯一调用方 `decoder.go:75` 只消费身份、choice、Usage 或错误类型和说明。可不把未使用的可选元数据解进 DTO；保留 `object`、`created`、`model` 等实际参与校验的字段，以及错误对象的必填检查。
- `backend/internal/provider/openai_chat/decoder.go:23–24,41–65,79–100,134–136` — 首片仅用于比较 ID，却持有整份 chunk；终态工具索引先排序，再要求恰为 `0..len(calls)-1`；普通 choice 还会把已知为空的 Usage 传给解码器。直接保存 ID，按连续下标先验证所有调用再按序发出，只在合法 Usage 尾帧解码统计。`finish_reason` 也可在 `protocol_chunk.go:87–89` 首次校验时保留映射结果，`[DONE]` 处只检查是否收到终态；保留乱序分片组装、缺号/重复 ID 检查和 `[DONE]` 门槛。
- `backend/internal/provider/openai_chat/encoder.go:17–25,28–68` — `chatMessagesFromContext` 唯一调用方为 `encodeContext:19`；每个 Entry 先积一份消息切片，再立即拷入最终切片。让它直接追加到请求消息列表，保持正文与工具回执的拆分顺序。不移除恢复历史仍需要的角色检查，也不改变 Chat 不重放 opaque 状态的约束。

### `openai_responses/`

- `backend/internal/provider/openai_responses/protocol.go:83–95`、`backend/internal/provider/openai_responses/protocol_events.go:93–162` — `responseSnapshot.ParallelToolCalls`、`ToolChoice`、`Tools`，以及数个增量的 `Obfuscation` 和流错误的 `Param` 只被解码，没有消费者，也不参与现有必填校验。快照只经五种生命周期事件进入 `decoder.go:85–148`；增量和错误事件在同一个 Decode 中处理。可忽略这些可选元数据；保留 `created_at`、`status`、`output` 等实际校验的 wire 字段和用于诊断的错误码。
- `backend/internal/provider/openai_responses/protocol_items.go:12–16,130,154–157` — 所有输出 item 都 `bytes.Clone`，但原始字节只在 `decoder.go:539,552–560` 用于有加密内容的推理 item；正文、函数和搜索项只用已解码的值。仅为可续传推理项保留原文，仍以 `output_item.done` 为准，并保持当前缺少该事件时的终态快照处理。`responseSummaryText.partText()` 也无调用：摘要在 `decoder.go:115–119,353–356` 直接读字段，`responsePart` 的联合分派没有摘要分支。只删该方法，保留摘要 Schema。
- `backend/internal/provider/openai_responses/decoder.go:156–169,373–379,429–442,523–535,577–591` — 同一工具搜索 arguments 在 item 解码（`protocol_items.go:117–121`）、完成、终态比对、预检和发出时反复解对象并压缩。每个收到的快照只校验并保存一次压缩结果，后续比较和发出直接复用。保留 added 阶段允许尚未给参数、完成时必须是 JSON 对象，以及跨快照一致性；`encoder.go:79–83` 的历史重放是另一条边界，不能一起删。
- `backend/internal/provider/openai_responses/decoder.go:216–231,381–399` — 每个 part 增量都遍历已登记的全部 parts 以发现同索引类型冲突；`finishItem` 又对已存在的 part 先校验快照前缀，再由 `updatePart` 重新校验。`partItem` 仅由 `addPart`、`textPart`、`closePart` 调用，`finishItem` 仅由 item done 和终态补全调用。用「索引空间 + 索引」直接定位并记录类型；完成时先计算并验证有序后缀，再发出，保留整项一致性检查和 `summary_index` 的独立空间。
- `backend/internal/provider/openai_responses/decoder.go:40,85–90,177–189,320–342,373–375,429–441` — 首个快照之后只用它的 `ID`；`addItem` 的两个索引来源分别是已过 wire 非负检查的 added 事件和 `range response.Output`；完成阶段还重查两份已被固定为 `assistant` 的角色和已被固定为 `client` 的执行模式。只保存响应 ID，移除这些内部重检；保留入口缺失/负索引检查、重复索引、跨事件 ID 与调用参数一致性，以及禁止服务端工具搜索。
- `backend/internal/provider/openai_responses/decoder.go:484–494,501–543,595–636` — `mapStopReason` 只有两处调用：`incomplete` 路径传入的 `Refused` 不被读取，`completed` 路径固定传 `false`，因为拒答已提前返回。完成分支直接根据 `seenCalls` 是否为空返回结束原因，也无需另计 `toolCount`；不完整分支只映射其原因。保留拒答优先、截断、内容过滤及未知原因报错。
- `backend/internal/provider/openai_responses/encoder.go:17–35,38–58,136–149` — 系统提示和每条历史 item 先分别序列化，最后由 `provider.go:144` 再扫描并编码整个请求；每个 Entry 还先构造局部 item 切片再追加。全部调用链是 `Stream → buildPayload → encodeContext → responseItems`。直接向最终请求追加类型化 item，仅 opaque 推理采用 `RawMessage`；保留原始顺序、`tool_search_output.tools` 的空数组、失败搜索参数的兼容处理和来源匹配。

确认干净、无实质清理项：`backend/internal/provider/streaming/usage.go`、`backend/internal/provider/openai_chat/protocol.go`。`httpclient.StreamTransport.CloseIdleConnections` 不算死代码：`bootstrap/configuration.go:122` 调用的标准库 `http.Client.CloseIdleConnections` 会通过接口转发给它。

