# 协议转换兼容范围

本文说明网关当前代码实际执行的协议转换。矩阵描述的是网关能映射的字段，不代表各上游都实现了相同能力；具体渠道仍可能拒绝其不支持的模型参数或功能。

## 转换路径

“输入协议”是客户端发给网关的协议，“上游协议”是渠道实际收到的协议，“输出协议”是网关返回客户端的协议。除标明原生透传的路径外，转换可能经过 OpenAI Chat Completions 形态的中间格式；Responses 与 Messages 之间另有直转路径。

当前下游入口支持 OpenAI Chat、Responses 与 Anthropic Messages；Gemini 是上游渠道协议，不提供 Gemini 原生 `/v1beta/models/...` 下游入口。

| 输入协议 | 上游协议与路径 | 输出协议 | 已实现的转换与主要边界 |
| --- | --- | --- | --- |
| OpenAI Chat | OpenAI 兼容渠道：原路径与正文透传 | OpenAI Chat | 网关不重塑 Chat 正文或响应。上游路径、模型别名等仍受路由配置影响。 |
| OpenAI Chat | 指定 Responses | OpenAI Chat | 将消息转换为 Responses 输入，将文本、函数调用、用量及流式事件映回 Chat。 |
| OpenAI Chat | Anthropic Messages：`/v1/messages` | OpenAI Chat | 映射常用采样参数、文本、function 工具声明、工具调用与工具结果；Anthropic 的文本块会被合并为文本，图像等非文本内容不完整保留。 |
| OpenAI Chat | Gemini `generateContent` | OpenAI Chat | 转换文本消息、系统指令、温度、top-p、最大输出 token、停止序列；另支持 OpenAI 形态的 embeddings 请求。Chat 工具声明与工具结果不支持；多模态内容不会完整映射。流式只覆盖 Chat。 |
| Anthropic Messages | OpenAI Chat Completions | Anthropic Messages | 将文本和 function 工具声明、`tool_use`、`tool_result` 转为 Chat 形态，再把回答和流式事件映回 Messages。图像、思考签名、引用等没有完整的 Chat 对应语义。 |
| Anthropic Messages | Anthropic Messages：原生路径 | Anthropic Messages | 正文、响应和事件流透传；原生 `messages/count_tokens` 请求交给上游处理，不做本地 token 计数。 |
| Anthropic Messages | 指定 Responses | Anthropic Messages | 经 Chat 中间格式转换文本、函数工具及事件流，受两段转换的共同限制。 |
| Responses | OpenAI Responses | Responses | 原生端点优先透传。仅在自动模式下，上游明确不提供该端点时才可回退到 Chat。 |
| Responses | OpenAI Chat Completions | Responses | 将文本、URL 图片、function 工具及文本工具结果映射到 Chat，并把回答、function 调用和流式事件映回 Responses。 |
| Responses | 指定 Messages | Responses | 直接转换 Responses 与 Messages；同一轮并行工具调用及工具结果合并到同一个消息轮次。保留文本、图片与 function 工具主路径，不具备原生 Responses 的存储状态语义。 |

自动模式下，Responses 请求仅支持 OpenAI 兼容渠道。对于只提供 `/v1/messages` 的模型，请在路由成员上指定 Messages。

`POST /v1/responses/compact` 仅做原生 Responses 透传：网关将原始请求发给同一路由的上游 `/v1/responses/compact`，并保留上游成功响应或错误状态与正文。该接口不转换为 Chat，也不做跨渠道重试，因为压缩依赖该上游的 Responses 会话语义。

OpenAI Responses 到 Chat 的转换会丢弃 Chat 无对应项的服务端工具，并通过 `X-Meta-Dropped-Tools` 报告名称；若 `tool_choice` 强制指定被丢弃的工具，请求会被拒绝。Responses 的 `previous_response_id`、`conversation`、`background: true`、`item_reference` 和上游文件 ID 依赖上游状态，不能转成 Chat；需使用原生 Responses 上游。URL 形式的 `input_image` 可转为 Chat 的图片 URL，但文件 ID 不能；下游若经 Anthropic 或 Gemini 再转一次，图像也没有完整保留保证。

输入转换只认识适配器明确实现的字段。未列出的 Responses 字段不会自动获得 Chat 等价语义；例如文本格式只映射 JSON object / JSON schema，其它格式可能被省略。Chat Responses 回转换会合成 `response` 与输出项 ID，不代表上游原生 Responses 对象。Chat 流结束时会生成 Responses 终止事件，但不会完整保留 Chat 的结束原因；原生 Responses 透传则保留上游协议自身的事件。

## 能力边界

| 能力 | 原生同协议透传 | 经 Chat 转换 |
| --- | --- | --- |
| Function 工具调用 | 由上游协议决定 | OpenAI 与 Anthropic 之间映射 function 定义、调用和结果；Responses 可映射 function 工具。Gemini 转换拒绝工具声明与工具结果。 |
| Responses 服务端工具（如搜索、MCP） | 仅原生 Responses 上游 | 不转换；非强制选择时会丢弃并在 `X-Meta-Dropped-Tools` 报告，强制选择被丢弃工具时拒绝。 |
| Responses 续接、会话、后台任务 | 原生 Responses 上游处理 | 不支持；不能换成另一上游账号或伪造存储状态。 |
| 文件引用 | 原生协议按上游能力处理 | Responses 的 `file_id` / `item_reference` 不转成 Chat；Anthropic 图片块与工具结果中的非文本内容也没有完整映射。 |
| 图片与多模态 | 原生协议或专用图片端点按各自契约处理 | Responses URL 图片只映射到 Chat 图片 URL；Anthropic、Gemini 的 Chat 转换以文本为主，不保证图片或其它多模态内容保留。 |
| 流式结束原因 | 原生透传 | Anthropic 的 `max_tokens` / `tool_use` 映射为 Chat 的 `length` / `tool_calls`；Gemini 已知结束原因映射为 Chat 的 `stop` / `length` / `content_filter`。Chat 转 Responses 流不保留完整结束原因。 |

Responses 的原生端点探测和回退行为、以及带状态输入的拒绝条件，详见[接入说明](./index#responses-客户端的两个例外)与[重试与幂等](./streaming#重试与幂等)。图片生成和编辑是独立端点，不由上述 Chat 转换矩阵定义，详见[图像生成与编辑](./image-editing)。

## 未注册的协议对

协议注册表只为已登记的协议对提供专用正文、响应和 SSE 转换。未登记对在注册表回退中只尝试改写 JSON 正文里的 `model` 字段；其余正文、路径、响应和流都原样透传。**这不是协议转换保证**，请求仍可能被上游拒绝。

部分请求会由运行时组合下游协议段与上游适配器。组合路径的能力是各段能力的交集，例如 Anthropic 输入经 Gemini 时，仍会受 Chat 中间格式和 Gemini 适配器的限制。增加或修改协议能力时，应同时更新注册表、适配器边界测试和本文矩阵。
