# Core 模型接入

[Core API](core-api.md#basics) · [模型网关设计](../03-runtime/model-gateway.md) · [用量与价格](core-ledger.md)

只调用模型时，使用 `core.NewModel`。需要会话历史、工具授权、子任务和逐次用量时，使用 `app.Open`。下文的 Go 代码块按顺序放在同一个文件中可以编译。调用 HTTP 模型时使用宿主提供的远程模型 ID 和凭据。

## 发一条消息

```go
package examples

import (
    "context"
    "encoding/json"
    "fmt"

    "github.com/superquail/quailharness/app"
    "github.com/superquail/quailharness/core"
)

func ask(ctx context.Context, modelID, token string) (string, error) {
    m, err := core.NewModel(core.ModelConfig{
        Protocol: "anthropic", RemoteID: modelID, APIKey: token,
        MaxOutputTokens: 1024,
    })
    if err != nil { return "", err }
    reply, err := m.Chat(ctx, "请用一句话解释依赖注入。")
    if err != nil { return "", err }
    return reply.Text, nil
}
```

| `ModelConfig.Protocol` | 地址和认证 | 输出限制 |
|---|---|---|
| `mock` | 完全离线。用 `RemoteID: "demo"` 即可 | 回显输入或提出 `echo` 调用 |
| `openai` | 默认使用 `https://api.openai.com/v1/chat/completions`。提供令牌时使用 Bearer 认证 | 正数作为 `max_completion_tokens` 发送，零值省略 |
| `openai-compatible`、`openai-chat`、`openai-chat-completions` | 显式填写 `Endpoint`，可填服务基址、带版本的基址或完整端点 | 默认同 `openai`。`ModelConfig.ChatMaxTokens` 为真时使用 `max_tokens`，DeepSeek 预设自动启用 |
| `anthropic`、`anthropic-messages` | 默认使用 `https://api.anthropic.com/v1/messages` 和 `anthropic-version: 2023-06-01`。提供令牌时发送 `x-api-key` | `MaxOutputTokens` 映射到 `max_tokens`，零值使用 4096 |
| `gemini`、`google-gemini` | 默认基址为 `https://generativelanguage.googleapis.com/v1beta`。自动拼接模型名称和 `generateContent` 或 `streamGenerateContent` 操作。提供令牌时发送 `x-goog-api-key` | 正数作为 `generationConfig.maxOutputTokens` 发送，零值省略 |
| `ollama` | 默认使用 `http://127.0.0.1:11434/api/chat`。本机服务通常不需要令牌。提供令牌时使用 Bearer 认证 | 正数作为 `options.num_predict` 发送，零值省略 |

`RemoteID` 必填。负输出限制返回 `core.ErrInvalid`。`APIKey` 为空时不发送认证头。独立客户端仅提供 `CredentialRef` 无法解析凭据，会返回 `core.ErrDenied`。`HTTPClient` 可指定自有超时和传输层。适配器不跟随重定向。普通请求、非流式调用和显式关闭思考的请求保留默认两分钟总时限。

推理流由 `ModelConfig.WithReasoningIdle` 从发起请求开始计算空闲时间，适用于启用思考等级或使用已声明推理能力的模型默认等级的请求。每次收到非空推理内容、正文或工具参数增量，重新计时 240 秒。心跳、空增量和单独的用量统计不续期。App 的 Responses 适配器使用同一规则。`ModelConfig.DefaultHTTPTimeout` 用于标记内置客户端的总时限，推理流只在本次请求中移除这一时限，仍遵守宿主显式设置的 HTTP 超时和上层上下文期限。空闲到期直接终止请求，返回 `core.ErrReasoningIdle`，可通过 `errors.Is(err, context.DeadlineExceeded)` 识别，不自动重发。

## 思考等级与公开思考内容

`ModelConfig.ReasoningLevels` 保存模型明确支持的档位。`Request.ReasoningEffort` 留空沿用提供商默认值，只有模型支持 `none` 时才能显式关闭。内置客户端在发送前同时核对模型声明与协议，不能编码的档位返回 `core.ErrUnsupported`。`core.SupportsReasoningLevel(protocol, level)` 只检查协议，模型实例的 `SupportsReasoningEffort(level)` 还会检查声明。

OpenAI Chat 兼容接口和 Responses 接受模型声明的扩展档位，例如 `max`、`ultra` 和 `persistent`。档位标识长度为 1 至 64 个 ASCII 字符，以字母或数字开头，其余字符还可包含 `.`、`_` 和 `-`。`default`、`unknown` 和 `invalid` 是保留值。导入时按声明顺序去重，标准档位统一为小写，自定义标识保留大小写。没有声明档位时不会推测支持的等级。

| 协议 | 请求字段 |
|---|---|
| [OpenAI Chat Completions](https://developers.openai.com/api/reference/resources/chat/subresources/completions/methods/create) 与兼容接口 | `reasoning_effort` |
| [OpenAI Responses](https://developers.openai.com/api/docs/guides/reasoning)（App 适配器） | `reasoning.effort` |
| [Anthropic Messages](https://platform.claude.com/docs/en/build-with-claude/effort) | `output_config.effort`，关闭时用 `thinking.type=disabled` |
| [Gemini](https://ai.google.dev/gemini-api/docs/thinking) | `generationConfig.thinkingConfig.thinkingLevel`，保留同级的输出上限 |
| [Ollama](https://docs.ollama.com/capabilities/thinking) | `think` 使用模型声明的档位字符串，关闭时发送布尔值 `false` |

`Request.IncludeReasoningSummary` 开启公开内容展示。模型返回的可见文本通过 `Delta.Kind == "reasoning_summary"` 逐段送出，最终值在 `Reply.ReasoningSummary`。两者的 `ReasoningKind` 为 `thinking` 时展示「思考」，空值展示「思考摘要」。正文、工具参数、签名和密文均与展示内容分开。关闭思考、没有可见内容或上游只返回用量时，不生成占位文本。上游一次返回完整 JSON 时直接使用最终值。

| 协议 | 展示来源与请求约束 |
|---|---|
| Chat Completions | 读取 `delta.reasoning_content` 或 `message.reasoning_content`，兼容网关的字符串 `reasoning`。两字段均无可见文字时，读取网关 `reasoning_details` 中 `reasoning.summary` 和 `reasoning.text` 的文字，忽略加密与签名数据。支持读取 [DeepSeek 的模型档位](https://api-docs.deepseek.com/zh-cn/api/list-models/) `effort.supported_levels` |
| Responses | 具有推理能力或声明了档位时请求 `reasoning.summary=auto`。只接收 `response.reasoning_summary_text.delta`、`.done` 的增量补全及完成回执中 `reasoning.summary` 的 `summary_text` |
| Anthropic Messages | 读取 `thinking` 块和 `thinking_delta`。支持自适应思考的 Claude 请求公开摘要，旧版 Claude 在输出预算允许时设置固定思考预算。`redacted_thinking` 和签名仅用于续接 |
| Gemini | 模型声明支持推理时发送 `thinkingConfig.includeThoughts=true`，提取 `thought=true` 的文本摘要 |
| Ollama | 读取 `message.thinking`，与 `message.content` 分开 |

App 的 OpenAI 预设连接官方地址且模型已声明推理能力或档位时使用 Responses，其他自定义地址遵循连接协议。Responses 统计输入时从 `input_tokens` 中扣除 `input_tokens_details.cached_tokens`，将后者单列为缓存读取。请求不依赖提供商保存历史，工具回填带上[原始加密推理项](https://developers.openai.com/api/docs/guides/function-calling)。

项目主会话按 `RunID` 和 `TurnID` 替换 `model.reasoning.preview` 的累积快照。实时快照只保留最多 1 MiB 的完整分片前缀。模型调用成功后另存完整的 `model.reasoning` 事件，`SessionActivity` 按相同标识返回历史。预览不会重放，也不写进会话正文。模型 HTTP 响应仍受 16 MiB 上限约束。

[DeepSeek 思考模式](https://api-docs.deepseek.com/zh-cn/guides/thinking_mode/)在请求带有工具时需要回传之前的 `reasoning_content`，即使该轮没有实际调用工具。App 用独立记录保存已提交回复的 `Reply.ChatReplay()`，按会话与运行取回，删除会话时清理。`Message.WithChatReplay` 只附加与原始回复匹配的记录，发送前还会检查连接身份。Core 在内存中用 `TurnMessages` 保留该信息，外部宿主若需重启恢复，应单独保存该记录。展示摘要、裁剪过的预览和压缩交接均不能用于回传。

## 流式预览并回填工具结果

用 `m.Stream` 接收临时增量。只在请求成功返回后处理 `reply.Calls`。下面的 `echo` 只返回 JSON 参数，无外部副作用。产品工具应经过宿主授权、参数校验和执行。每次 `Continue` 必须一次性提交所有调用的结果。宿主可按完成顺序传入，Core 会恢复模型声明的顺序。

```go
func streamEcho(ctx context.Context, m *core.Model) (core.Reply, error) {
    req := core.Request{
        Messages: []core.Message{{Role: "user", Text: "调用 echo，内容为 hello。"}},
        Tools: []core.ToolDef{{
            Ref: core.ToolRef{Name: "echo", Version: "1"},
            Description: "Return the JSON arguments unchanged.",
            Schema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`),
        }},
    }
    for step := 0; step < 4; step++ {
        reply, err := m.Stream(ctx, req, func(d core.Delta) error {
            if d.Kind == "text" { fmt.Print(d.Text) }
            return ctx.Err()
        })
        if err != nil { return reply, err }
        if len(reply.Calls) == 0 { return reply, nil }

        var results []core.ToolOutput
        for _, call := range reply.Calls {
            if call.Tool != req.Tools[0].Ref { return core.Reply{}, core.ErrDenied }
            results = append(results, core.ToolOutput{
                CallID: call.CallID, Data: call.Args,
            })
        }
        req, err = reply.Continue(results...)
        if err != nil { return core.Reply{}, err }
    }
    return core.Reply{}, core.ErrLimit
}
```

使用 `m.Generate(ctx, req)` 可跳过增量回调。两种方式都返回 `core.Reply`。`StopReason` 为 `stop` 或 `tool_calls`，`Parts` 按内容顺序排列。流式工具参数分片位于 `Delta{Kind: "tool_args"}`，用 `CallID` 区分调用。`Delta.Index` 在 Anthropic 中表示内容块序号，在 Chat Completions、Gemini 和 Ollama 中表示调用序号。中间 JSON 可能不完整。回填失败结果时使用 `core.ToolOutput{CallID: call.CallID, Data: json.RawMessage("null"), Failed: true}`。

Anthropic 将同批工具结果放进同一条用户消息。受协议名称限制的工具在发送前生成稳定别名，返回的 `call.Tool` 恢复为原始名称和版本。未提供的工具、重复的调用 ID、损坏的参数、结束原因与内容不符均不可执行。未支持的专有内容块返回 `core.ErrUnsupported`。当前只支持客户端工具，无服务端工具。

工具等待期间，`Reply.ProtocolState()` 和 `Request.WithProtocol` 保留提供商要求的续接数据。Chat Completions 与 Ollama 回传原字段，Anthropic 保留完整思考块及签名，Gemini 保留各部分的签名。Responses 适配器通过 `Reply.WithResponseReasoning` 和 `Request.ResponseReasoning` 按调用位置传递 `ResponseReasoning` 中的加密内容。持有这类数据的执行帧只能交给原模型连接，数据不进入公开事件。

## 使用 Gemini 或本地 Ollama

向以下函数传入目标模型的远程 ID。Gemini 可以包含前缀 `models/`。Ollama 可以使用本机已安装模型的标签。只有确认对应模型支持工具时才调用 `streamEcho`，只需要文本时也可直接调用 `m.Chat(ctx, "你好")`。

```go
func geminiEcho(ctx context.Context, modelID, token string) (core.Reply, error) {
    m, err := core.NewModel(core.ModelConfig{
        Protocol: "gemini", RemoteID: modelID, APIKey: token, MaxOutputTokens: 1024,
    })
    if err != nil { return core.Reply{}, err }
    return streamEcho(ctx, m)
}

func ollamaEcho(ctx context.Context, installedModel string) (core.Reply, error) {
    m, err := core.NewModel(core.ModelConfig{
        Protocol: "ollama", RemoteID: installedModel, MaxOutputTokens: 1024,
    })
    if err != nil { return core.Reply{}, err }
    return streamEcho(ctx, m)
}
```

Gemini 使用 SSE，Ollama 使用逐行 JSON。两者都等待明确的结束信号。供应商未给调用 ID 时，Core 分配本地 ID 供 `Continue` 配对，发送工具结果时恢复供应商要求的格式。Gemini 把工具结果封装进 `functionResponse`，Ollama 为每个结果发送一条带 `tool_name` 的工具消息。

Gemini 返回工具签名时，`Continue` 保留与原始消息绑定的私有签名。应直接使用返回的请求。转为 JSON 后再读回会丢失私有续接信息。更换模型、供应商连接、凭据或修改已签名的消息将返回 `core.ErrDenied`。托管运行将签名保留在执行帧内，在 SQLite 重新打开后可以继续等待审批并回填。签名不会出现在公开消息或事件中。

Gemini 的普通输入量扣除缓存读取量，输出量包含供应商报告的思考 Token。Ollama 记录 `prompt_eval_count` 和 `eval_count`。未返回价格且未配置[价格表](core-ledger.md)时，费用维持未知。

## 发图片

独立客户端必须显式开启视觉能力。`Ref` 可以传 JPEG、PNG、GIF、WebP 的 `data:image/...;base64,...`。Anthropic 和 Chat Completions 也可传允许外发的 HTTPS 图片地址。Gemini 和 Ollama 只接收内联图片。托管会话使用已授权的制品引用，Core 在发送前读取图片。

```go
func inspectImage(ctx context.Context, modelID, token, imageRef string) (core.Reply, error) {
    m, err := core.NewModel(core.ModelConfig{
        Protocol: "anthropic", RemoteID: modelID, APIKey: token, Vision: true,
    })
    if err != nil { return core.Reply{}, err }
    if !m.SupportsVision() { return core.Reply{}, core.ErrUnsupported }
    return m.Generate(ctx, core.Request{Messages: []core.Message{{
        Role: "user",
        Parts: []core.Part{
            {Kind: "text", Text: "图中有哪些字段？"},
            {Kind: "image", Ref: imageRef},
        },
    }}})
}
```

## 将连接保存给会话使用

选择 [App 内置提供商或 Magpie](app-providers.md) 时可直接使用预设。下面用 `CredentialFunc` 读取凭据并将选定模型绑定到一个工作区。`dataDir` 非空时配置可跨进程复用。调用方负责安全提供 `lookup`。再次更新已保存的供应商时传回原 `Provider.ID`。

```go
func configure(ctx context.Context, dataDir, scope, remoteID string, lookup app.CredentialFunc) (core.ModelInfo, error) {
    e, err := app.Open(ctx, app.Config{DataDir: dataDir, Credentials: lookup})
    if err != nil { return core.ModelInfo{}, err }
    defer e.Close()
    service := e.Models()
    provider, err := service.SaveProvider(ctx, app.Provider{
        Name: "项目模型", Protocol: "anthropic", CredentialRef: "project/model-key",
    })
    if err != nil { return core.ModelInfo{}, err }
    candidates, err := service.Discover(ctx, provider.ID)
    if err != nil { return core.ModelInfo{}, err }
    for _, candidate := range candidates {
        if candidate.RemoteID != remoteID { continue }
        saved, err := service.Save(ctx, candidate)
        if err != nil { return core.ModelInfo{}, err }
        _, err = service.Bind(ctx, app.Binding{
            Scope: scope, Purpose: "chat", ModelID: saved.ID,
        })
        if err != nil { return core.ModelInfo{}, err }
        return service.Get(ctx, saved.ID)
    }
    return core.ModelInfo{}, core.ErrNotFound
}
```

`Discover` 查询模型目录，不改变绑定。没有目录的服务可直接用 `service.Save(ctx, core.ModelInfo{ProviderID: provider.ID, RemoteID: remoteID})`。仅在已验证视觉能力时将 `"vision"` 加入 `Capabilities`。绑定后重开同一数据目录的引擎，传相同的凭据查询函数，再调用 `e.Sessions().Create(ctx, app.SessionConfig{Scope: scope})` 即可使用该模型。运行中切换见 [Models 服务](app-runtime.md#models)。

将 `configure` 中的供应商协议改为 `gemini` 时，目录查询会自动翻页并排除明确不支持生成的模型。使用 `ollama` 时，目录来自本机的 `/api/tags`。不需要认证的本地服务可省略 `CredentialRef`。

## 收到错误后可以使用什么

| 情况 | 处理方式 |
|---|---|
| 返回流中断、回调错误或取消 | 丢弃执行建议和预览文本。保留已收到的 `Usage` 及 `RemoteRequestID`，未完成的流可能只有部分用量 |
| 输出被截断 | 返回 `core.ErrLimit`。重新确认预算和生成上限后再发起新请求 |
| 拒答或请求了未提供的工具 | 返回 `core.ErrDenied`。检查工具授权和模型响应 |
| 供应商 HTTP 错误 | 适配器返回状态码，避免回显响应正文。不会替换凭据或自动改用另一模型 |
| 硬性费用或 Token 上限 | 内置 HTTP 客户端没有可信上界。需使用有上界估算能力的客户端，参见[计费示例](core-ledger.md) |

本地回归测试使用 `httptest` 模拟响应，覆盖多轮、流式、取消、模型目录、凭据、图片和计费。尚未使用真实账号联调。协议字段可对照 [Anthropic Messages](https://platform.claude.com/docs/en/api/messages/create)、[流事件](https://platform.claude.com/docs/en/build-with-claude/streaming)、[模型目录](https://platform.claude.com/docs/en/api/models/list) 和 [OpenAI 缓存用量](https://developers.openai.com/api/docs/guides/prompt-caching)。
