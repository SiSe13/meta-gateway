# 接入

Balbo 对下游暴露 OpenAI 与 Anthropic 兼容协议。多数客户端只需要改两处：**API Base URL** 指向网关，**API Key** 填管理后台颁发的下游令牌。

| 客户端类别 | Base URL | 传输协议 | 鉴权填法 |
| --- | --- | --- | --- |
| Cursor / VS Code / Cherry Studio | `http://<网关>:4100/v1` | OpenAI 兼容 | 下游令牌 |
| Claude Code 等原生客户端 | `http://<网关>:4100/v1` | Anthropic Messages | 下游令牌 |
| Open WebUI / LibreChat | `http://<网关>:4100/v1` | OpenAI 兼容 | 下游令牌 |

## 最小可用请求

```bash
curl http://localhost:4100/v1/chat/completions \
  -H "Authorization: Bearer <你的下游令牌>" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "deepseek-v4-flash",
    "messages": [{"role": "user", "content": "Hello!"}]
  }'
```

```python
from openai import OpenAI

client = OpenAI(base_url="http://localhost:4100/v1", api_key="<你的下游令牌>")

response = client.chat.completions.create(
    model="deepseek-v4-flash",
    messages=[{"role": "user", "content": "Hello!"}],
)
print(response.choices[0].message.content)
```

## 本节内容

| 页面 | 内容 |
| --- | --- |
| [鉴权与下游令牌](./auth) | 令牌、作用域（scopes）、配额与限流如何影响接入 |
| [流式与 SSE 语义](./streaming) | 保活帧、超时、断流处理与取消 |
| [协议兼容矩阵](./compatibility) | 输入、上游、输出协议转换范围与能力边界 |
| [图像生成与编辑](./image-editing) | 生成 / 编辑协议、体积上限、非幂等不重试 |
| 下游端点全表 | 见[参考 / 公开接口](/reference/)（由代码生成） |
| 错误语义与错误码 | 见[参考 / 错误码](/reference/)（由代码生成） |

## 三条容易踩的边界

1. **未登记的 `/v1` 路径会被原样透传**，但只接受路径闭集白名单（每段仅 `[A-Za-z0-9_-]` 与 `.`，最多 8 段）。query 不参与上游 URL 构造，所以不会被透传。
2. **生成类端点默认不做故障转移重试。** 图像、音频、视频、音乐与 `responses` 都属此类——上游可能已经计费，重放等于第二次扣费。带 `Idempotency-Key` 时音频 / 视频 / `responses` 会重试，**图像始终不会**；图像只有运行时开关 `IMAGES_FAILOVER_ENABLED`（默认关，控制台可热切换）能为「生成前的拒绝」重新打开重试，`IMAGES_FAILOVER_INCLUDE_AMBIGUOUS` 可进一步放行 5xx，`IMAGES_FAILOVER_INCLUDE_UNCERTAIN` 则连 504 / 超时 / 断流 / 空响应一起重发（三者默认全关；控制台把三档合并为一个开关，打开时的确认框里选择范围，环境变量可按档独立设置）。完整矩阵见[流式与 SSE 语义](./streaming#重试与幂等)。
3. **`/v1/responses` 可以在同一渠道自动转为 Chat。** 网关先试原生接口；收到 `404`/`405`，或收到明确指出 `input` 不匹配 `ResponseInput` 的解码 `400` 时，会尝试把请求转为 `chat/completions`，再把回答或事件流转回 Responses。这个 `400` 只对本次输入有效，不会把渠道标记成不支持 Responses。跨渠道条件见[重试与幂等](./streaming#重试与幂等)。

### 按模型和渠道设置上游协议

在「模型」中选中模型，打开「路由成员」对应行的「…」菜单，选择「上游协议」。也可以通过「批量选择」勾选当前分组中的多个成员后统一设置。同一渠道的不同模型可以分别配置。多个别名或分组映射到同一渠道的同一上游模型时共用设置。旧版「Responses 直转 Chat」名单中的模型沿用 Chat，手动改为「自动」即可取消。

默认「自动」沿用渠道原有逻辑。OpenAI 兼容渠道优先使用原生 Responses，自动回退时 `404`/`405` 的结果按渠道和上游模型缓存 10 分钟。普通 `400` 不会触发自动转换重发。

指定 Responses、Chat 或 Messages 后，网关直接使用对应的 `/v1/responses`、`/v1/chat/completions` 或 `/v1/messages`，再按客户端请求的协议返回回答或事件流。例如客户端请求 `/v1/responses`，成员选择 Messages 时，网关会向上游发送 `/v1/messages`，客户端仍收到 Responses。转换仅适用于这三个对话接口，具体字段限制见[协议转换兼容范围](./compatibility)。

### Responses 客户端的两个例外

Codex、Cursor 这类客户端默认走 Responses API。接到只有 chat/completions 的渠道上时：

| 请求内容 | 行为 |
| --- | --- |
| 普通对话 + function 工具（含 Codex 的 `exec_command` 等） | **可用**：正常转换 |
| `POST /v1/responses/compact` | **原生透传**：仅支持提供该端点的 Responses 上游；上游错误原样返回，不改走 Chat 或其它渠道 |
| 服务端工具（`web_search`、`file_search`、`mcp`、`namespace` 等） | **转换时丢弃**，并在响应头 `X-Meta-Dropped-Tools` 里列出（例：`web_search,namespace:multi_agent_v1`）；日志也记一行。模型只是不会用那个工具，对话照常 |
| `previous_response_id` / `conversation` / `background: true` | **拒绝（501）**：这些状态存在上游，网关无法重建，只有原生 Responses 上游能服务 |
| `tool_choice` 强制指定一个被丢弃的工具 | **拒绝（501）**：不能向上游要一个它没有的工具 |

> [!TIP]
> 看到 `X-Meta-Dropped-Tools` 就说明这个渠道的上游不支持 Responses 的服务端工具。要让这些工具真正生效，需要把模型路由到有**原生 `/v1/responses`** 的上游；否则客户端只能拿到不带搜索的对话。
