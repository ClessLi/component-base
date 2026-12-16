# generic_server framework/mcp：类型安全的 MCP 分层框架

## 库定位与适用场景

`pkg/generic_server/framework/mcp` 提供 MCP（Model Context Protocol）服务端的
五个框架包：`endpoint/v1`（端点）、`middleware/v1`（服务中间件）、
`method_register/v1`（方法注册声明）、`transport/v1`（SDK 方法处理器适配）、
`control/v1`（控制流托管）。
设计参考 go-kit，用泛型固定「Wire 类型 ↔ 领域类型」的转换链路；协议面
（JSON-RPC 2.0、initialize 握手、能力协商、会话、Streamable HTTP 传输）
全部委托官方 SDK `github.com/modelcontextprotocol/go-sdk/mcp`（v1.4.1，
支持协议版本 2024-11-05 / 2025-03-26 / 2025-06-18 / 2025-11-25）。

适用场景：

- tools/call：SDK 反序列化并校验参数 → decode → endpoint → encode →
  SDK 填充 structured output，三段独立可测；
- resources/read、prompts/get：同构管线适配 SDK 资源/prompt 处理器；
- 业务只声明注册什么方法（tool/resource/prompt），重名检测等控制流程由
  框架统一执行，能力声明（capabilities）由 SDK 依已挂载方法集自动聚合。

传输范围：v1 仅支持 Streamable HTTP（单端点 POST/GET/DELETE）；stdio 不在
本期范围（与 generic server 的 serving 判空、端口模型冲突）。

## 安装与导入路径

```bash
go get github.com/ClessLi/component-base
```

```go
import (
epv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/endpoint/v1"
mwv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/middleware/v1"
mcpregisterv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/method_register/v1"
mcpcontrolv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/control/v1"
transportv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/transport/v1"
"github.com/modelcontextprotocol/go-sdk/mcp"
)
```

## 核心概念与分层架构

请求路径：五层自上而下，中间件层在构造期装饰服务工厂，运行期请求逐层穿过。
与 HTTP/gRPC 的差异仅在第 1 层：方法分发、会话与 SSE 由 SDK 托管，框架
只把五层管线适配为 SDK 处理器形态：

```mermaid
flowchart TB
    C[MCP 客户端] --> SDK["mcp.Server + StreamableHTTPHandler（SDK 托管握手/会话/分发）"]

    subgraph L1["第 1 层：传输层 transport/v1"]
        TH["NewToolHandler（tools/call）"]
        RH["NewResourceHandler（resources/read）"]
        PH["NewPromptHandler（prompts/get）"]
        TH --> D["Decoder: WireReq → DomainReq"]
        RH --> D
        PH --> D
    end

    subgraph L2["第 2 层：端点层 endpoint/v1"]
        E["Endpoint(ctx, DomainReq)"]
    end

    subgraph L3["第 3 层：中间件层 middleware/v1"]
        MW["具名中间件逐层装饰服务工厂（日志、methodlog 等）"]
    end

    subgraph L4["第 4 层：服务层"]
        S["Svc 业务实现"]
    end

    subgraph L5["第 5 层：存储层"]
        ST["Store（示例为内存实现）"]
    end

    SDK --> TH
    SDK --> RH
    SDK --> PH
    D --> E
    E --> MW
    MW --> S
    S --> ST
```

响应回程：服务层产出 DomainResp 后由 Encoder 编码为 Wire 类型交还 SDK：

- tool：返回 `(nil, out, nil)`，SDK 依 Out 类型推导 output schema 并填充
  `CallToolResult.StructuredContent` 与文本 Content；
- resource/prompt：Encoder 直接产出 SDK 结果类型
  （`*mcp.ReadResourceResult` / `*mcp.GetPromptResult`），处理器原样返回。

**Wire 类型即 SDK 类型**（对齐 gRPC 侧 pb 类型先例）：tool 的输入/输出为
带 json tag 的业务 struct（SDK 由此推导 schema），resource/prompt 的请求为
SDK `*mcp.ReadResourceRequest` / `*mcp.GetPromptRequest`；领域类型保持
SDK-free。

**错误语义分两类**（SDK 行为，源码已核实）：

| 处理器 | 普通错误去向 | 客户端观感 |
|--------|--------------|------------|
| tool（`NewToolHandler`） | SDK 打包为工具错误结果（`IsError=true`），非协议错误 | LLM 可观察并自我纠正 |
| resource/prompt | SDK 转为 JSON-RPC 协议错误 | 调用返回 error；资源不存在可用 `mcp.ResourceNotFoundError` |

配置 URL 二次认证（`Config.URLAuth`）后，endpoint 返回的
`URLAuthRequirement` 会被控制流中间件转换为 URL elicitation 或 JSON-RPC
`-32042` 协议错误（详见下文 URLAuth 章节），不再按普通工具错误处理。

## 关键类型与函数清单

### endpoint/v1/endpoint.go、middleware/v1/middleware.go

与 [framework/http](generic_server_framework_http.md)、
[framework/grpc](generic_server_framework_grpc.md) 同签名：

| 签名 | 说明 |
|------|------|
| `type Endpoint[DomainReq, DomainResp any] func(ctx context.Context, request DomainReq) (response DomainResp, err error)` | 端点函数 |
| `type Middleware[Svc any] func(factory Svc) Svc` | 服务工厂装饰器 |
| `type Middlewares[Svc any] map[string]Middleware[Svc]` | 具名中间件注册表 |

### transport/v1（decoder.go、encoder.go、tool_handler.go、resource_handler.go、prompt_handler.go）

| 签名 | 说明 |
|------|------|
| `type Decoder[WireReq, DomainReq any] func(ctx context.Context, r WireReq) (DomainReq, error)` | Wire 请求 → 领域请求 |
| `type Encoder[DomainResp, WireResp any] func(ctx context.Context, r DomainResp) (WireResp, error)` | 领域响应 → Wire 响应 |
| `func NewToolHandler[WireReq, DomainReq, DomainResp, WireResp any](ep epv1.Endpoint[DomainReq, DomainResp], decoder Decoder[WireReq, DomainReq], encoder Encoder[DomainResp, WireResp]) mcp.ToolHandlerFor[WireReq, WireResp]` | tools/call 适配器；返回 nil CallToolResult 让 SDK 填充内容；管线错误额外经 `control.EncodeToolError` 交给控制流中间件（识别 `URLAuthRequirement` 或由编码器渲染错误帧；未配置时为 no-op） |
| `func NewResourceHandler[DomainReq, DomainResp any](ep epv1.Endpoint[DomainReq, DomainResp], decoder Decoder[*mcp.ReadResourceRequest, DomainReq], encoder Encoder[DomainResp, *mcp.ReadResourceResult]) mcp.ResourceHandler` | resources/read 适配器 |
| `func NewPromptHandler[DomainReq, DomainResp any](ep epv1.Endpoint[DomainReq, DomainResp], decoder Decoder[*mcp.GetPromptRequest, DomainReq], encoder Encoder[DomainResp, *mcp.GetPromptResult]) mcp.PromptHandler` | prompts/get 适配器 |

三个适配器管线各段出错均 `errors.Wrap` 后返回（tool 侧成为工具错误，
resource/prompt 侧成为协议错误）；tool 管线出错时返回零值 WireResp。tool 侧
错误帧可由服务端级 `ToolErrorEncoder` 替换（见下文控制流托管扩展）。

### method_register/v1/method_register.go

| 签名 | 说明 |
|------|------|
| `type CapabilityKind int`（`KindTool` / `KindResource` / `KindPrompt`） | 能力类别标记 |
| `type MethodRegister func(server *mcp.Server)` | 底层注册契约，由 generic server 消费，业务不应手工构造 |
| `type MethodRegistration struct { Name string; Kind CapabilityKind; Metadata MethodMetadata; Register func(server *mcp.Server) }` | 业务声明：方法名（tool 名 / resource URI / prompt 名）+ 声明式元数据 + 仅挂载实现的注册函数 |
| `type MethodMetadata struct { Disabled bool; Group string; Labels map[string]string; Visibility string }` | 声明式注册期属性：Disabled 仅为标记，框架不隐式裁剪（需配置过滤器，如 `func(r MethodRegistration) bool { return !r.Metadata.Disabled }`）；Group/Labels/Visibility 为开放取值，供过滤器使用 |
| `func (r MethodRegistration) WithMetadata(metadata MethodMetadata) MethodRegistration` | 返回携带元数据的副本，不改动原声明 |
| `type MethodFilter func(MethodRegistration) bool`（true=保留）/ `func ApplyFilters(registrations []MethodRegistration, filters ...MethodFilter) []MethodRegistration` | 声明式裁剪：按序应用（首个拒绝即裁剪），忽略 nil 过滤器，空列表原样保留，存活声明保持相对顺序 |
| `func NewToolRegistration[In, Out any](name string, tool *mcp.Tool, handler mcp.ToolHandlerFor[In, Out]) MethodRegistration` | 由工具定义与类型化处理器构造声明（内部 `mcp.AddTool`） |
| `func NewResourceRegistration(name string, resource *mcp.Resource, handler mcp.ResourceHandler) MethodRegistration` | 资源声明，name 为资源 URI |
| `func NewPromptRegistration(name string, prompt *mcp.Prompt, handler mcp.PromptHandler) MethodRegistration` | prompt 声明 |
| `func GenerateMethodRegisters(registrations ...MethodRegistration) map[string]MethodRegister` | 统一控制流程：空名/nil Register 跳过；**重名 panic**（`logV1.Panicf`，区别于 gRPC 的静默覆盖：SDK 对同名方法静默替换，会掩盖业务声明 bug） |

能力声明（tools/resources/prompts capabilities）由 SDK 依已挂载方法集自动
聚合（SDK 行为，源码与端到端测试已核实），注册函数不得触碰 capabilities
或会话。被 `ApplyFilters` 裁掉的方法不会挂载：`tools/list` 不可见，
`tools/call` 由 SDK 返回协议错误（工具未知），错误不落入业务 handler。

## 控制流托管扩展（control/v1）

`control/v1` 承载跨切面的请求/响应装配，业务侧零 handler 拦截、零 handler
包装。请求上下文增强（A1）、工具错误编码（A2）、成功结果 `_meta` 增强（A3）、
initialize 协议版本守卫与可选的 URL elicitation 二次认证（URLAuth）均以
**单个** SDK receiving middleware 挂载（`mcp.Server.AddReceivingMiddleware`），
仅拦截 `tools/call` 与 `initialize`，其余方法原样透传。

| 签名 | 说明 |
|------|------|
| `type RequestCtxEnricher func(ctx context.Context, req *mcp.CallToolRequest) (context.Context, error)` | A1：调用前按注册顺序增强 ctx，任一失败即短路 |
| `type ToolErrorEncoder func(ctx context.Context, req *mcp.CallToolRequest, err error) *mcp.CallToolResult` | A2：渲染管线错误帧；返回 nil 回退 SDK 默认帧 |
| `type ResultMetaEnhancer func(ctx context.Context, req *mcp.CallToolRequest, res *mcp.CallToolResult) *mcp.CallToolResult` | A3：成功结果附加 `_meta`，仅对 `IsError=false` 生效 |
| `type Config struct { RequestCtxEnrichers []RequestCtxEnricher; ToolErrorEncoder ToolErrorEncoder; ResultMetaEnhancers []ResultMetaEnhancer; ProtocolVersions []string; URLAuth *URLAuthConfig }` / `func (c *Config) Empty() bool` | 单个服务器的扩展配置；零值即 `Empty()`，不挂载中间件；`URLAuth==nil` 时行为与旧版本字节级一致 |
| `type MiddlewareOption func(*middlewareOptions)` / `func WithURLAuthCoordinator(coordinator *URLAuthCoordinator) MiddlewareOption` | 中间件装配选项；通过 `WithURLAuthCoordinator` 注入当前 run cycle 的 URL 认证协调器 |
| `func NewReceivingMiddleware(config *Config, opts ...MiddlewareOption) mcp.Middleware` | 构建控制流中间件；旧调用 `NewReceivingMiddleware(config)` 源码兼容；配置了 `URLAuth` 但未提供协调器时，`tools/call` 返回配置错误 |
| `func EncodeToolError(ctx context.Context, req *mcp.CallToolRequest, err error)` | A2 挂载点，由 transport 适配器错误路径调用；启用 URLAuth 且 `err`（含 `errors.Wrap` 链）命中 `*URLAuthRequirement` 时暂存认证需求并跳过 A2；否则走 `ToolErrorEncoder`；无中间件状态/无编码器时 no-op |

### tools/call 执行顺序

1. middleware 建立每请求状态（A2 结果暂存槽 + URL 认证需求/重试计数/授权槽）并注入 ctx；
2. 按注册顺序执行 A1 enricher 一次，返回的 ctx 依次传递；任一返回 error 即短路，
   SDK 将其转为 JSON-RPC 协议错误（不进入 A2 编码器）；
3. 进入尝试循环（启用 URLAuth 时最多 `MaxAttempts` 次，否则等价 1 次），调用处理器链
   （transport 适配器 → endpoint → 服务 → 存储）；
4. 处理器返回后（无认证需求）：暂存槽有 A2 结果则用它替换 SDK 默认错误帧；否则对成功
   `*mcp.CallToolResult` 按顺序执行 A3 一次；
5. 命中认证需求时由 URLAuth 控制流处理（见下文 URLAuth 章节）：按模式发起 URL
   elicitation 或返回 `-32042`，取得 grant 并 `ApplyGrant` 后带新 ctx 重试；拒绝/取消/
   超时/关闭/超限等经 A2 编码（未配置编码器时回退 SDK 默认工具错误帧）；最终成功仅执行
   一次 A3；
6. `Content`/`StructuredContent` 不被框架改写：A2 帧完全由编码器决定，
   A3 只合并 `_meta`。

### A2 实现机制

typed tool handler 返回普通 error 时，SDK 会构造
`CallToolResult{IsError:true, Content:[text]}` 且没有注册钩子；若 handler 直接
返回自定义结果，SDK 会用自身错误帧覆盖或用零值 Out 填充
`structuredContent`。因此 `transport/v1.NewToolHandler` 在 decode/endpoint/
encode 三条错误路径上调用 `EncodeToolError`，把编码结果写入 middleware 注入
的暂存槽，再由 middleware 在处理器链返回后替换默认帧：既保留
`IsError`/`Content`/`Meta` 语义，又避免 `structuredContent` 污染。未注册编码器
时为 no-op，输出与旧版本字节级一致。启用 URLAuth 时，`EncodeToolError` 先从
错误链识别 `*URLAuthRequirement`（命中则只暂存需求、不调用编码器），避免认证
信号被 A2 吞掉；认证流程之后产生的失败错误仍按常规 A2 编码。

### A3 `_meta` 合并规则

- enhancer 返回同一实例：原地修改直接生效（推荐写法）；
- 返回新实例：仅合并其 `Meta`，`Content`/`StructuredContent` 永不替换；
- 返回 nil：保留上一结果；
- 多个 enhancer 按序执行，同名键 last-write-wins。

### initialize 协议版本守卫

配置 `ProtocolVersions` 后，`initialize` 请求的 `params.protocolVersion` 不在
集合内即返回协议错误（客户端连接失败）。go-sdk v1.4.1 的协商表为 2024-11-05 /
2025-03-26 / 2025-06-18 / 2025-11-25，本集合**只能收窄不能扩张**；空集合接受
SDK 全部支持版本。SDK 升级扩大协商表属于依赖升级的预期影响，需要严格旧版本
集合时请显式配置白名单。启用 URLAuth 时仅在实际 `tools/call` 调用点校验客户端
`elicitation.url` 能力与协商版本，不新增服务端 capability，也不因开启功能拒绝
无关方法的旧客户端。

### 装配示例

```go
cfg := genericserver.NewMCPServerConfig[Factory, Endpoints, ServiceFactory, StoreFactory]()
cfg.RequestCtxEnrichers = []mcpcontrolv1.RequestCtxEnricher{
	func(ctx context.Context, req *mcp.CallToolRequest) (context.Context, error) {
		token := req.Extra.Header.Get("Authorization") // Extra 由 Streamable HTTP 逐请求填充
		return context.WithValue(ctx, tokenKey{}, token), nil
	},
}
cfg.ToolErrorEncoder = func(_ context.Context, _ *mcp.CallToolRequest, err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Meta:    mcp.Meta{"code": "InternalError"},
		Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
		IsError: true,
	}
}
cfg.ResultMetaEnhancers = []mcpcontrolv1.ResultMetaEnhancer{addElapsedMeta}
cfg.MCPServing.ProtocolVersions = []string{"2025-06-18"}
```

全部字段的配置链（`MCPServerConfig` / `MCPServingOptions` / flag）见
[generic_server/server](generic_server_server.md)。

### 边界与限制

- A1 输入是 `*mcp.CallToolRequest`：可读 `Extra.Header`、`Extra.TokenInfo`、
  `Params.Meta`；SDK v1.4.1 不暴露原始 `*http.Request`（`Extra` 另有
  `CloseSSEStream`）；
- A2 依赖「SDK 先构造默认错误帧、middleware 覆盖」的机制，SDK 大版本升级
  时需复核；
- 协议版本只能收窄，扩张需 SDK 支持；
- 业务 `ReceiveMiddlewares` 挂在控制流中间件外层（先鉴权、后增强 ctx、可观测
  已编码/增强的最终结果以及 `-32042` 错误），二者顺序由 generic server 装配保证；
- 启用 URLAuth 需要显式提供 `URLAuthCoordinator`（generic server 在每轮 run
  cycle 自动创建）；`URLAuthRequirement` 仅在 `URLAuth != nil` 时被控制流识别，
  否则按普通 error 处理；
- Streamable HTTP handler 选项经 `MCPServingInfo.StreamableHTTPOptions` 透传给
  SDK；默认（nil 或零值）保持 SDK 的 DNS rebinding 与跨源保护开启，
  `stateless=true` 与 URLAuth 的 `server-request` 模式不兼容。

## URL elicitation 二次认证（control/v1.URLAuth）

面向 MCP 2025-11-25 URL mode elicitation 的二次认证：工具业务只返回
`URLAuthRequirement`，框架托管能力探测、会话绑定、URL 下发、等待、回调/轮询、
重试与错误帧映射；业务不接触 SDK 类型与会话。本期仅覆盖 `tools/call`，
2026-07-28 MRTR 不纳入范围。

### 业务接入契约（SDK-free）

| 签名 | 说明 |
|------|------|
| `type URLAuthRequirement struct { Scope, Message string; Metadata map[string]string }` / `func (e *URLAuthRequirement) Error() string` / `func NewURLAuthRequirement(scope, message string) error` | 业务 endpoint/service 在未授权时返回该错误（可经 `errors.Wrap` 包装）；启用 URLAuth 时由控制流转换，不再作为普通工具错误 |
| `type URLAuthGrant struct { Subject string; Scopes []string; ExpiresAt time.Time; Claims map[string]any }` | 应用 `Complete`/`Poll` 在服务器端验证并换取的授权结果；框架校验必含所需 scope 且未过期 |
| `func URLAuthGrantFromContext(ctx context.Context) (*URLAuthGrant, bool)` | 重试工具调用时从 ctx 读取授权（默认 `ApplyGrant` 行为）；未授权返回 false |
| `type URLAuthMode string`（`URLAuthModeAuto` / `URLAuthModeServerRequest` / `URLAuthModeErrorRetry`） | 投递模式常量 |
| `type URLAuthTransaction struct { ElicitationID, SessionID, Scope, State, CallbackURL, Description string; Metadata map[string]string; ExpiresAt time.Time; URL string }` | 传给应用钩子的事务快照（只读，不可持有或修改） |
| `type URLAuthCallback struct { Query url.Values; Header http.Header }` | 传给 `Complete` 的回调数据，不暴露传输层请求对象 |
| sentinel errors：`ErrURLAuthDeclined` / `ErrURLAuthCancelled` / `ErrURLAuthTimeout` / `ErrURLAuthExpired` / `ErrURLAuthClosed` / `ErrURLAuthFailed` / `ErrURLAuthPendingLimit` / `ErrURLAuthAttempts` | 控制流失败类别；`ToolErrorEncoder` 可用 `errors.Is` 区分 |

最小业务代码（见 [examples/mcpserver/service.go](../../../../examples/mcpserver/service.go) 的 `SecureEcho`）：

```go
grant, ok := mcpcontrolv1.URLAuthGrantFromContext(ctx)
if !ok {
	return "", mcpcontrolv1.NewURLAuthRequirement("secure:echo", "please authenticate in the browser")
}
return "secure echo: " + message + " (subject: " + grant.Subject + ")", nil
```

### URLAuthConfig 与默认值

| 字段 | 默认值 | 说明 |
|------|--------|------|
| `Mode` | `auto` | `auto`：客户端声明 `elicitation.url` 时走 `server-request`，否则协商版本 ≥ 2025-11-25 时走 `error-retry`，均不支持则降级为普通工具错误；`server-request`：服务端发起 URL 模式 `elicitation/create` 并等待；`error-retry`：返回 JSON-RPC `-32042`，客户端完成浏览器流程后在同一会话重试 `tools/call` |
| `PublicBaseURL` | 空 | 外部可达的绝对基础 URL；配置 `Complete` 时必填（http 仅允许显式 `AllowInsecureLoopback` 的 loopback），不得含 query/fragment |
| `CallbackPath` | `MCPPath + "/auth/callback"`（control 层默认 `/mcp/auth/callback`） | 框架自有回调路由，须以 `/` 开头、干净路径、不含 `?#`、不能等于 `MCPPath` |
| `WaitTimeout` | `5m` | `server-request` 等待认证完成的时长上限 |
| `PollInterval` | `2s` | 调用 `Poll` 钩子的间隔 |
| `StateTTL` | `10m` | 事务与回调 state 的生命周期上限 |
| `MaxAttempts` | `2` | `tools/call` 管线最大尝试次数（含首次） |
| `MaxPendingPerSession` | `4` | 每会话并发 pending 事务上限，超出返回 `ErrURLAuthPendingLimit` |
| `AllowInsecureLoopback` | `false` | 显式开发配置：允许 loopback 主机使用 http URL |
| `AllowedHosts` | 空 | 可选 host allowlist，同时约束 `PublicBaseURL`/`BuildURL`/回调 URL |
| `BuildURL(ctx, tx) (string, error)` | **必填** | 生成 IdP 授权 URL；`tx` 提供 `ElicitationID/SessionID/Scope/State/CallbackURL/Description/Metadata/ExpiresAt`，provider 应把 `State` 绑定回 `CallbackURL` |
| `Complete(ctx, tx, cb) (*URLAuthGrant, error)` | 与 `Poll` 至少一个 | 回调到达时在服务器端校验 state 绑定与一次性 code 并换取 grant |
| `Poll(ctx, tx) (*URLAuthGrant, bool, error)` | 与 `Complete` 至少一个 | 轮询 provider 是否完成，bool 表示完成 |
| `ApplyGrant(ctx, req, grant) (context.Context, error)` | 默认写入 ctx 供 `URLAuthGrantFromContext` 读取 | 可选扩展（如映射外部主体到 ctx） |
| `ValidateURL(*url.URL) error` | nil | 在框架默认 URL 校验之后追加 provider 自定义校验 |

框架默认 URL 校验：仅 https（显式 `AllowInsecureLoopback` 且主机为 loopback 时允许 http）、
拒绝 userinfo/非 http(s) scheme/控制字符/超长（>2048）/缺失 host，可选 host allowlist；
URL 不得携带认证 token/密钥。配置校验失败（缺少 `BuildURL`、`Complete`/`Poll` 均缺失、
非法 mode/时间参数/回调路径、配置 `Complete` 但缺合法 `PublicBaseURL`）由
`NewURLAuthCoordinator` 返回 error。

### Coordinator 与回调路由

| 签名 | 说明 |
|------|------|
| `func NewURLAuthCoordinator(cfg *URLAuthConfig) (*URLAuthCoordinator, error)` | 校验并规范化配置（返回副本，不修改入参），创建事务/授权缓存与后台清理器 |
| `func (c *URLAuthCoordinator) Config() URLAuthConfig` | 返回规范化后的配置副本 |
| `func (c *URLAuthCoordinator) CallbackHandler() http.Handler` | 回调处理器，支持 GET/POST；校验 state/TTL/绑定，调用 `Complete` 服务端换取 grant，原子完成任务，写授权缓存并尽力发送 completion 通知；响应固定成功页（`Cache-Control: no-store`，不回显 query 中的 state/code）；其他方法 405，未知/过期/已消费 state 返回 404/410/400 等 |
| `func (c *URLAuthCoordinator) Close()` | 停机：取消根 ctx、终止未完成事务为 `ErrURLAuthClosed`、唤醒所有等待者并清理 map |
| `func (c *URLAuthCoordinator) CloseSession(sessionID string)` | 清理指定会话的授权缓存并终止其未完成事务 |

- 事务状态：`pending → elicited → awaiting_callback → verifying → completed` 或
  `declined/cancelled/expired/failed`；
- 以 `(sessionID, scope, 参数指纹)` 复用未过期 pending 事务，避免并发重复下发同一 URL；
- 256-bit 随机 state 一次性且绑定 session/scope/args/TTL；回调与轮询经原子 CAS 竞争
  终态，先完成者生效，回调早于 `await` 的完成态也可被等待者立即观察到；
- 授权按 `(sessionID, scope)` 缓存（默认绑定当前 MCP 会话，跨会话/重连需重新认证）；
- 事务/grant map 加锁，但不在持锁期间调用 SDK `Elicit`、HTTP 回调或 `Complete`/`Poll`。

### 关键时序

```text
tools/call -> 业务 ReceiveMiddlewares -> control:
  state + ctx，A1 执行一次
  loop 1..MaxAttempts:
    next -> decoder/endpoint/encoder -> endpoint 返回 URLAuthRequirement
    transport Wrap + EncodeToolError -> 识别需求并暂存，跳过 A2
    (无需求: 正常 A2/A3 返回)
    能力检查: 不支持则 A2/SDK 默认工具错误返回
    命中 (session, scope) 缓存 grant -> ApplyGrant -> 重试 next
    coordinator.challenge(session, scope, 指纹) + BuildURL + 默认 URL 校验
    server-request:
      ElicitURL(mode:"url", message, url, elicitationId)
      decline/cancel/异常 -> Abort -> A2 工具错误
      accept -> markAwaiting -> await(Complete 回调或 Poll，WaitTimeout)
        完成 -> 验证 grant -> 缓存 -> 尽力 NotifyComplete -> ApplyGrant 重试 next
        拒绝/取消/超时/过期/会话关闭/验证失败 -> Abort -> A2 工具错误
    error-retry:
      返回 adapter 构造的 JSON-RPC -32042（data.elicitations），不执行 A2/A3
      客户端打开 URL，回调完成认证后在同会话重试 tools/call：
      pending -> 复用事务再返回 -32042；已有 grant -> ApplyGrant 重试成功
浏览器回调: GET/POST CallbackPath?state=... -> 校验 state/TTL/绑定 -> Complete ->
  原子完成事务 -> 写 grant -> 通知 -> 固定成功页(no-store)
```

- 失败/拒绝/超时映射为上述 sentinel error，供 `ToolErrorEncoder` 用 `errors.Is` 区分；
  未配置 `ToolErrorEncoder` 时输出 SDK 默认样式的 `CallToolResult{IsError:true}`；
- `error-retry` 仅对协商版本 ≥ 2025-11-25 的客户端生效；`server-request` 要求客户端在
  initialize 中声明 `elicitation.url`（go-sdk 客户端需显式设置
  `Capabilities.Elicitation.URL`；v1.4.1 客户端默认协商 2025-06-18，需显式协商
  2025-11-25 才走 `error-retry`）；
- 客户端未声明能力或版本不足时：`auto` 降级为普通工具错误，`server-request`/`error-retry`
  按不支持处理；
- go-sdk v1.4.1 未提供服务端 `notifications/elicitation/complete` 公开发送 API，
  控制层通过私有 SDK adapter 尽力发送、不支持时忽略，不影响授权结果；客户端也不会
  自动处理 `-32042` 重试。

### 装配与示例要点

- 应用实现 `URLAuthConfig` 的 provider 钩子（`BuildURL`，以及 `Complete`/`Poll` 至少一个），
  标量字段可交给 `MCPServingOptions.URLAuth` / `--mcp.url-auth.*` 合并；
  `ApplyTo` 只合并标量并保留应用已设置的钩子与安全字段（详见
  [generic_server_server](generic_server_server.md)）；
- generic server 在每轮 run cycle 创建 coordinator，挂载
  `NewReceivingMiddleware(..., WithURLAuthCoordinator(coordinator))`，并在 `MCPPath`
  路由之后、`ExtraRoutes` 之前注册 `CallbackPath` 回调路由；未配置时不创建 coordinator、
  不注册回调路由；
- 完整可运行示例见 [examples/mcpserver/urlauth.go](../../../../examples/mcpserver/urlauth.go)
  与 [examples/mcpserver/urlauth_test.go](../../../../examples/mcpserver/urlauth_test.go)
  （内存 provider + ExtraRoutes 授权页 + 真实 SDK 端到端回调流程）。

### 边界与限制（URLAuth）

- 仅支持有状态的 Streamable HTTP 会话：`server-request` 依赖会话向客户端发送请求，
  stateless 模式不适用；
- `server-request` 在等待期间占用 POST SSE 连接，受 `HTTPTimeouts.Write`/代理/客户端
  超时影响；generic server 在 `Write > 0 && Write < WaitTimeout` 且非 `error-retry`
  模式时直接报配置错误。长浏览器流程优先使用 `error-retry` 或将写超时设为 0；
- 回调路由与 coordinator 随每个 run cycle 创建/关闭；停机时先 `Close()` 唤醒等待者，
  再逐会话 `CloseSession` + `Close`；
- 业务接入只需返回 `NewURLAuthRequirement(...)`（及可选读取 grant），不感知 SDK 细节。

## 配置项说明

框架本身无 Options 结构。以下配置均经
[generic_server/server](generic_server_server.md) 的配置链注入：

- `MCPServing.SessionIdleTimeoutM`（默认 1 分钟，flag `--mcp.session-idle-timeout`）
  映射 SDK `ServerOptions.KeepAlive`：服务端按该间隔 ping 各会话，对端不响应
  即关闭；0 禁用保活检查；
- `MCPServing.Instructions`（flag `--mcp.instructions`）映射
  `ServerOptions.Instructions`；
- `MCPServing.ProtocolVersions`（flag `--mcp.protocol-versions`）交给 control/v1
  收窄 initialize 接受版本；
- `MCPServing.StreamableHTTPOptions`（`*mcp.StreamableHTTPOptions`）整包透传给
  `mcp.NewStreamableHTTPHandler`：nil 或零值保持 SDK 默认的 DNS rebinding 保护
  （loopback 监听 + 非 loopback Host 返回 403）与跨源保护（Origin 返回 403、
  POST `Content-Type` 须严格等于 `application/json`）；标量字段可经
  `MCPServingOptions.StreamableHTTP`（`stateless`/`json-response`/
  `session-timeout`/`disable-localhost-protection`）与
  `--mcp.streamable-http.*` 映射，`ApplyTo` 仅合并标量并保留应用预设的
  `Logger`/`EventStore`/`CrossOriginProtection` 钩子；仅显式
  `DisableLocalhostProtection=true` 才关闭 localhost 保护，跨源保护无法经该
  options 关闭，信任来源通过自定义 `CrossOriginProtection`（`AddTrustedOrigin`）
  设置；示例见 [examples/mcpserver/server.go](../../../../examples/mcpserver/server.go)
  （仅配置 `SessionTimeout`，保留默认保护）；
- `MCPServerConfig` 的 A1/A2/A3 字段（`RequestCtxEnrichers`、
  `ToolErrorEncoder`、`ResultMetaEnhancers`）交给 control/v1 中间件，无 flag；
- `MCPServerConfig.URLAuth`（`*URLAuthConfig`）承载 URL 二次认证：provider 钩子与
  安全字段由应用在代码中设置，标量字段可经 `MCPServingOptions.URLAuth` 与
  `--mcp.url-auth.*`（mode/public-base-url/callback-path/wait-timeout/poll-interval/
  state-ttl/max-attempts）映射；`ApplyTo` 仅合并标量并保留应用钩子。

传输层无 chunkSize 类注入，`InitTransport(eps)` 保持极简；Streamable HTTP handler
选项统一经 `MCPServing.StreamableHTTPOptions` 透传。

## 最小可运行示例（echo 工具）

改写自 [examples/mcpserver/transport.go](../../../../examples/mcpserver/transport.go)：

```go
// Wire 类型：SDK 由此推导 input/output schema
type EchoRequest struct {
Message string `json:"message"`
}
type EchoResponse struct {
Reply string `json:"reply"`
}

// 组装（类型链路：EchoRequest → string → string → EchoResponse）
echoHandler := transportv1.NewToolHandler[EchoRequest, string, string, EchoResponse](
eps.Echo(), // Endpoint[string, string]
func (_ context.Context, r EchoRequest) (string, error) { return r.Message, nil },
func (_ context.Context, reply string) (EchoResponse, error) { return EchoResponse{Reply: reply}, nil },
)
```

## 进阶示例

### 资源处理器（真实示例）

改写自 [examples/mcpserver/transport.go](../../../../examples/mcpserver/transport.go)：

```go
greetingHandler := transportv1.NewResourceHandler[string, []byte](
eps.Read(),                 // Endpoint[string, []byte]
decodeReadResourceRequest,  // *mcp.ReadResourceRequest → 存储 key（剥离 URI scheme）
encodeReadResourceResult,   // []byte → *mcp.ReadResourceResult（text content）
)
```

### 方法注册声明（真实示例）

改写自 [examples/mcpserver/register.go](../../../../examples/mcpserver/register.go)：

```go
func NewMethodRegistrations(txp Factory) []mcpregisterv1.MethodRegistration {
return []mcpregisterv1.MethodRegistration{
mcpregisterv1.NewToolRegistration("echo",
&mcp.Tool{Name: "echo", Description: "echo the message back to the caller"},
txp.Echo()),
mcpregisterv1.NewResourceRegistration("demo://greeting",
&mcp.Resource{Name: "greeting", URI: "demo://greeting", MIMEType: "text/plain"},
txp.Greeting()),
}
}
```

声明交给 generic server 后由 `GenerateMethodRegisters` 统一执行重名检测
与挂载；SDK 自动聚合出 tools/resources capabilities 并在 initialize 响应
中声明。受保护工具 `secure_echo`（[examples/mcpserver/register.go](../../../../examples/mcpserver/register.go)）
使用同一 `NewToolRegistration` 注册，其 endpoint 在未授权时返回
`URLAuthRequirement`，授权流程由框架托管（见 URLAuth 章节）。

## 与其他库的协作关系

- **[generic_server/server](generic_server_server.md)**：消费
  `Middlewares[Svc]`、`MCPServerBizHooks.InitEndpoints/InitTransport/MethodRegistrations`；
  注册控制流程归框架，业务 hooks 不得自行操作 capabilities/会话。
- **[methodlog](methodlog.md)**：示例服务中间件做方法级日志；MCP 上下文无
  gRPC/HTTP peer 元数据，不使用 FieldExtractor。
- **[errors](errors.md)**：管线各段错误经 `errors.Wrap` 包装后交还 SDK。
- **官方 go-sdk**（`github.com/modelcontextprotocol/go-sdk/mcp` v1.4.1）：
  JSON-RPC/握手/会话/SSE/schema 推导全部在 SDK 内；框架与 SDK 的边界即
  `mcp.ToolHandlerFor` / `mcp.ResourceHandler` / `mcp.PromptHandler` 三个
  函数形态，URL elicitation（`elicitation.url`、URL 模式 `elicitation/create`、
  `-32042` 错误、completion 通知）统一封装在 control/v1 私有 adapter 中。

## 注意事项、限制与常见问题

1. **仅 Streamable HTTP**：stdio 传输未纳入（generic server 要求 serving
   信息与端口模型）；MCP 客户端经 `mcp.StreamableClientTransport{Endpoint}`
   连接 `/mcp` 单端点。
2. **重名注册 panic**：`GenerateMethodRegisters` 检测到重复 Name 直接
   `logV1.Panicf`；Name 必须与 tool 名 / resource URI / prompt 名一致且
   全局唯一。
3. **tool 错误 ≠ 协议错误**：endpoint/decoder/encoder 的普通错误成为
   `IsError=true` 的工具结果（客户端 `CallTool` 不返回 error）；未知工具
   名、参数 schema 校验失败才是协议错误。resource/prompt 的普通错误则
   一律为协议错误。
4. **扩展点只挂在框架中间件**：A1/A2/A3、协议版本守卫与 URL 二次认证由
   `control/v1.NewReceivingMiddleware` 统一承载，`transport/v1` 只在错误
   路径调用 `EncodeToolError`；业务不需要（也不应）自行包装 handler，只需
   返回 `URLAuthRequirement` 并用 `URLAuthGrantFromContext` 读取授权。
5. **A1 拿不到原始 HTTP 请求**：SDK v1.4.1 仅暴露 `RequestExtra`
   （header/token/CloseSSEStream）与 `Params.Meta`；需要 query/URI 等其余
   信息时须在 header 中传递。
6. **被裁剪方法不可见**：`ApplyFilters` 裁掉的方法不挂载，`tools/list` 不
   可见、`tools/call` 返回 SDK 原生“工具未知”协议错误，不新增错误码。
7. **会话由 SDK 托管**：框架不建独立 session 包；停机时 generic server
   先关闭 URLAuth coordinator 唤醒等待者，再遍历 `Server.Sessions()` 逐个
   先 `CloseSession(session.ID())` 再 `Close()` 终止常驻 SSE 流，最后
   `http.Server.Shutdown`（详见 server 篇）。
8. **通知依赖 SDK 自动机制**：listChanged 等由 SDK 发送；业务自定义通知
   发送 API 未暴露（后置里程碑）。
9. **schema 由 wire struct 推导**：`mcp.AddTool` 对无法推导 schema 的
   In/Out 类型会 panic（SDK 行为）；wire struct 字段需可 JSON 序列化。
10. **协议基线与演进**：当前依赖 go-sdk v1.4.1，协商表为 2024-11-05 /
    2025-03-26 / 2025-06-18 / 2025-11-25；SDK 客户端默认协议版本为
    2025-06-18，服务端按客户端 initialize 请求协商（客户端发送 2025-11-25
    时服务端接受）。URL elicitation 二次认证面向 2025-11-25 URL mode
    elicitation（`elicitation.url`、mode `"url"`、`-32042`）；2026-07-28
    MRTR 不纳入本期。SDK v1.4.1 未暴露服务端
    `notifications/elicitation/complete` 公开 API，框架 adapter 在可用时
    尽力发送、不可用时忽略；客户端亦不会自动处理 `-32042` 重试。
11. **测试**：`go test ./pkg/generic_server/framework/mcp/... ./examples/mcpserver/...`
   （由使用者自行执行）。
12. **Streamable HTTP 默认保护开启**：go-sdk v1.4.1 默认启用 DNS rebinding
   保护（loopback 监听 + 非 loopback Host 403）、跨源保护（Origin 403）及 POST
   `Content-Type == "application/json"` 校验（含 charset 返回 415）；
   `MCPServing.StreamableHTTPOptions` 为 nil 或零值时保护保持开启，标量可经
   `MCPServingOptions.StreamableHTTP` / `--mcp.streamable-http.*` 配置且
   `ApplyTo` 保留应用预设的 `Logger`/`EventStore`/`CrossOriginProtection`；仅
   显式 `DisableLocalhostProtection=true` 关闭 localhost 保护，跨源保护无法经
   该 options 关闭（信任来源用自定义 `CrossOriginProtection`），细节见
   [generic_server_server](generic_server_server.md)。