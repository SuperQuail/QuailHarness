# App 内置提供商与 Magpie

[托管运行库](app-runtime.md#models) · [模型接口](core-models.md) · [网关设计](../03-runtime/model-gateway.md) · [离线测试](../../app/presets_test.go)

当指定 `DataDir` 时，已保存的提供商、模型和绑定使用[本地 SQLite WAL](local-sessions.md)。多进程共享配置，查询走只读连接池。静态内置模板随程序提供，凭据仍由宿主解析。

## 在已有 App 中选择模型

`app.BuiltinProviders()` 返回 16 个独立的连接模板，不读本机凭据、不联网、不自动保存。按 ID 可用 `app.BuiltinProvider("magpie")`。首次使用时保存所选模板。以后调用 `e.Models().Providers(ctx)` 读取已有配置，避免用默认值覆盖自定义地址。第二个账号使用另一个 ID 和 Name，保留 Preset。

下面的函数用于首次配置。调用方从目录中选定真实的远端 ID，不能把展示名称作为请求 ID。若需要先展示候选项，可把 `Discover` 与 `Save` 分成两个用户操作。

```go
package example

import (
    "context"

    "github.com/superquail/quailharness/app"
    "github.com/superquail/quailharness/core"
)

func connectMagpie(ctx context.Context, e *app.Engine, scope, remoteID string) error {
    models := e.Models()
    p, err := models.SaveProvider(ctx, app.Provider{Preset: "magpie"})
    if err != nil { return err }
    items, err := models.Discover(ctx, p.ID)
    if err != nil { return err }
    for _, item := range items {
        if item.RemoteID != remoteID { continue }
        saved, err := models.Save(ctx, item)
        if err != nil { return err }
        _, err = models.Bind(ctx, app.Binding{
            Scope: scope, Purpose: "chat", ModelID: saved.ID,
        })
        return err
    }
    return core.ErrNotFound
}

func ask(ctx context.Context, e *app.Engine, scope, text string) (app.RunResult, error) {
    session, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: scope})
    if err != nil { return app.RunResult{}, err }
    return session.Chat(ctx, text)
}
```

使用 `app.Open(ctx, app.Config{})` 可在内存中试用，退出时关闭 Engine。设置 `DataDir` 可保留连接、模型、作用域绑定及会话。绑定决定同一 Scope 后续新建会话的默认模型，既有会话保持原模型。目录不可用的服务可手动保存 `core.ModelInfo{ProviderID: p.ID, RemoteID: remoteID}`。

### 审批模型

自动审批的 AI Reviewer 使用独立用途绑定 `app.PurposeApproval`（值 `"approval"`），不复用 `chat` 绑定。全局默认取 `Scope == ""` 的 approval 绑定：

```go
_, err := e.Models().Bind(ctx, app.Binding{Scope: "", Purpose: app.PurposeApproval, ModelID: "m1"})
```

会话用 `s.SetApprovalModel(ctx, "m2", app.Expect(n))` 覆盖，空串清除，分叉继承；写入前校验模型存在。解析顺序为会话 `app.SessionInfo.ApprovalModelID` → 全局 approval 绑定 → 无；没有配置、模型不可用或评审失败得到 `AUTO_REVIEW_FAILED`，不回退 `chat` 绑定、主对话模型或任何辅助模型。绑定只保存模型 ID，凭据仍按 provider 的 `CredentialRef` 解析。审批调用不随主运行的 `ModelSwitch`，用量记入该次审批评审的 `Usage`，不占主运行预算。

桌面端在「设置 → 通用 → 工具模型」选择标题生成模型。未选择时按首条消息在本地截取标题。此选择与工具调用能力、摘要模型和审批模型相互独立。完整规则见[审批评审](../03-runtime/approval-review.md)。

宿主可以用 `app.Config.ApprovalModelID` 提供当前的全局审批绑定：设置后它取代存储里的全局 approval 绑定（返回空串即视为未配置），会话级 `ApprovalModelID` 仍然优先。桌面工作台用它把设置「访问模式 → 审批模型」接进评审。

## 连接模板

| Preset | 默认行为 |
| --- | --- |
| `magpie` | 本机 `http://127.0.0.1:3425/v1`，按发现结果区分 Chat Completions 和 Responses |
| `chatgpt-subscription` | 通过系统浏览器完成 SIWC 授权，按所选 ChatGPT 账号与工作区获取对话模型，使用套餐额度调用 Responses |
| `openai` | 连接官方 `https://api.openai.com/v1` 且已声明推理能力或档位时使用 Responses，以便接收思考摘要。其他模型和自定义地址沿用 Chat Completions |
| `anthropic`、`gemini` | 分别使用 Core 的 Messages 和 generateContent |
| `ollama` | 本机 `http://127.0.0.1:11434/api`，原生 tags 和 chat |
| `aihubmix`、`deepseek`、`moonshot`、`zai-coding-plan`、`openrouter`、`volcengine` | 使用各自的 OpenAI 兼容 API 基址，模型清单由提供商返回 |
| `kimi-coding-plan` | 通过兼容接口查询目录，按 Anthropic Messages 发送 |
| `opencode-go` | 按模型系列选择 Chat Completions、Messages、Gemini 或 Responses，请求带会话标识摘要 |
| `azure` | 需填写 [Azure OpenAI v1 基址](https://learn.microsoft.com/en-us/azure/ai-foundry/openai/latest)，如 `https://<resource>.openai.azure.com/openai/v1`。使用 Bearer 凭据和部署名 |
| `cloudflare-ai-gateway` | 需填写 [Cloudflare REST 基址](https://developers.cloudflare.com/ai-gateway/usage/rest-api/)，如 `https://api.cloudflare.com/client/v4/accounts/<account_id>/ai/v1`，使用 Bearer 凭据 |

## 提供商适配器

[Go 注册表](../../app/provider_adapter.go)决定内置顺序和各连接支持的功能。`Provider.Adapter()` 按预设选择 `ProviderAdapter`，由 `Descriptor()` 声明模板、登录方式、相对位置、模型类型与协议，`Transport()` 限制出站请求，`NewModel()` 构建模型。非标准目录可实现 `CatalogDecoder`，App 与桌面端共用 `DecodeCatalog()`。普通 API Key 连接共用 `apiAdapter`。增加同类提供商只需在注册表增加模板。若需要新的授权流程，在宿主实现并注册 [loginAdapter](../../internal/settings/provider_login.go)，由宿主负责浏览器、凭据保护和刷新并发控制。

`Provider.CheckPreset()` 校验预设、协议和固定资源地址。普通连接可覆盖 Endpoint，使用 `app.NewProviderModel(cfg, preset, route)` 解析协议。`Provider.ModelHTTPClient` 拒绝重定向，`X-Magpie-Drawers` 限定于 Magpie 的目录请求，`X-OpenCode-Session` 限定于 OpenCode Go。`Provider.CatalogRoute` 只持久化 Magpie 的 Responses 路由提示。密钥通过 `app.Config.Credentials` 按 `Provider.CredentialRef` 读取。无引用的本地服务不发认证头，引用无法解析时返回 `core.ErrDenied`。

## 提供商的网络连接

登录换码、公钥验证、令牌刷新与撤销、模型发现和推理使用[同一套 HTTP 代理规则](../../internal/providerhttp/)。语音、向量请求和模型能力索引更新也遵守这些规则。调用方指定的 `http.RoundTripper` 优先。默认客户端让 `localhost` 和回环 IP 直连，按目标协议选用 `HTTP_PROXY` 或 `HTTPS_PROXY`，并遵守 `NO_PROXY`。

Windows 上，未为目标协议指定环境变量代理时，应用通过 WinHTTP 读取当前用户的手动代理和例外列表。`NO_PROXY` 对系统代理也有效。切换代理后，下一次请求使用新配置，已开始的流式响应继续使用原连接。未配置代理或命中例外时直连。代理连接失败会报错，避免绕过代理重试。此处不执行 PAC 脚本或 WPAD 自动发现。系统浏览器继续使用自己的网络设置。

## ChatGPT Subscription

桌面宿主按 [Sign in with ChatGPT 开源方案](https://developers.openai.com/siwc/token-sharing-open-source)办理登录。`settingsGet` 下发 `presets`，包含 `auth`、`loginLabel`、`loginHint`、`after` 和 `chatOnly`。`settingsSignIn` 和 `settingsSignOut` 接收 `preset`、`providerID` 和 `version`，返回新设置快照。`signedIn` 表示身份已验证，`configured` 表示可使用模型。未授予套餐权限时只能重新授权或退出。`settingsSave` 不能写入订阅密钥。

首次登录在本机生成持久的宿主标识，监听临时 IPv4 回环端口，使用系统浏览器完成动态注册和 PKCE 授权。宿主校验回调状态、ID 令牌签名、签发方、受众、有效期、随机数与账号身份。登录、续期、撤销、目录及推理 HTTP 请求均使用 `QuailHarness`。Windows 使用 DPAPI 保存账号注册信息及令牌，其他系统仅保留在进程内。刷新时串行轮换凭据，暂时性失败保留原会话。退出会停用连接、清除关联的默认选择和令牌，并尝试撤销远程授权，保留模型和再次登录所需的注册信息。

[订阅适配器](../../app/chatgpt.go)只允许 `GET /v1/models` 和 `POST /v1/responses` 访问 OpenAI 官方 API。只导入 `visibility=list` 的 `models[].slug`，按服务端顺序展示。推理始终开启流式传输和 `store=false`，通过命名空间发送函数工具和回执。最大输出仅用于本地预算。未收到 `response.completed` 时不确认成功。宿主调用 `Provider.Adapter().NewModel(cfg, credentials)` 时将稳定账号引用写入 `cfg.CredentialRef`，由凭据提供器在每次请求前提供当前授权，不填 `cfg.APIKey`。订阅不可用时不会切换到平台 API Key。

## Magpie 的目录与路由

[Magpie 网关](https://usemagpie.ai/docs/start)需由宿主提前运行。远程网关要明确选择 Magpie 模板并设置服务地址和凭据引用。App 也识别 OpenAI 兼容协议下的本机回环地址 3425 端口。普通远端连接不会因名称相似或密钥前缀收到 Magpie 专有请求头。

- 仅目录请求 `GET /v1/models` 附带 `X-Magpie-Drawers: 1`。相同 ID 保留第一条聊天记录，绘图条目只补充图像输出标记。纯绘图条目不加入聊天候选。图像输出与视觉输入分开判断。
- `Discover` 刷新候选，不改变当前绑定。使用 `e.Models().Catalog(ctx, p.ID)` 读取 Magpie 最近一次成功的目录、时间、标签、原始 ID、接口、上下文和输出上限、推理等级与服务层级。失败保留旧快照，变更连接配置会清除旧快照。缺失的数值用零表示未知。展示优先使用 `magpie_label`。保存模型时记录目录报告的上下文窗口和最大输出上限，用于自动压缩阈值与输出预留。`app.Config.ContextWindow` 可补充未知窗口或收紧已知窗口。目录提示不会提高用量上限或启用收费选项。
- `Save` 固定所选模型的协议。网关明确列出 Responses 而未列出 Chat Completions 时选 Responses。两者都提供时，GPT、o 系列和 Codex 等优先用 Responses，GPT-OSS 保留 Chat。未声明或路由组走 Chat，由网关按需翻译。远端返回的端点只用于判断协议，不能更改目标主机。刷新不会切换已保存的协议，重选时再次保存模型。
- `Provider.ReasoningLevels(id, route, declared)` 按实际协议筛选模型声明的思考等级。保存 Magpie 或 DeepSeek 预设模型时同时记录有效档位。桌面目录使用 `reasoningLevels`，默认模型的选择保存在 `preferences.reasoningEffort`。切换模型时不受支持的档位回到模型默认值。协议字段见[思考等级与公开思考内容](core-models.md#思考等级与公开思考内容)。
- Responses 支持完整回复和 SSE 增量正文，关闭服务端存储请求选项，支持文本、公开推理摘要、已解析图片、函数工具及回执、用量和缓存计数。协议失败不会换端点重发。工具权限、审批与执行仍走既有运行库。

实现参照 [Alma 预设](https://github.com/yetone/alma/blob/ffd0e5582181b2c25b0d8188d705ff0a19fac1bd/desktop-native/internal/app/settings_providers.go)、[网关提示](https://github.com/yetone/alma/blob/ffd0e5582181b2c25b0d8188d705ff0a19fac1bd/electron/gateway-model-hints.ts) 与 [OpenCode Go 适配](https://github.com/yetone/alma/blob/ffd0e5582181b2c25b0d8188d705ff0a19fac1bd/electron/opencode-go-provider.ts)。函数调用结构见 [Responses 工具调用](https://developers.openai.com/api/docs/guides/function-calling)。默认测试通过本地模拟网关执行，不需要提供商账号。
