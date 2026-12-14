# generic_server framework/mcp：类型安全的 MCP 分层框架

## 库定位与适用场景

`pkg/generic_server/framework/mcp` 提供 MCP（Model Context Protocol）服务端的
四个分层契约包：`endpoint/v1`（端点）、`middleware/v1`（服务中间件）、
`method_register/v1`（方法注册声明）、`transport/v1`（SDK 方法处理器适配）。
设计参考 go-kit，用泛型固定「Wire 类型 ↔ 领域类型」的转换链路；协议面
（JSON-RPC 2.0、initialize 握手、能力协商、会话、Streamable HTTP 传输）
全部委托官方 SDK `github.com/modelcontextprotocol/go-sdk/mcp`（v1.0.0）。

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
| `func NewToolHandler[WireReq, DomainReq, DomainResp, WireResp any](ep epv1.Endpoint[DomainReq, DomainResp], decoder Decoder[WireReq, DomainReq], encoder Encoder[DomainResp, WireResp]) mcp.ToolHandlerFor[WireReq, WireResp]` | tools/call 适配器；返回 nil CallToolResult 让 SDK 填充内容 |
| `func NewResourceHandler[DomainReq, DomainResp any](ep epv1.Endpoint[DomainReq, DomainResp], decoder Decoder[*mcp.ReadResourceRequest, DomainReq], encoder Encoder[DomainResp, *mcp.ReadResourceResult]) mcp.ResourceHandler` | resources/read 适配器 |
| `func NewPromptHandler[DomainReq, DomainResp any](ep epv1.Endpoint[DomainReq, DomainResp], decoder Decoder[*mcp.GetPromptRequest, DomainReq], encoder Encoder[DomainResp, *mcp.GetPromptResult]) mcp.PromptHandler` | prompts/get 适配器 |

三个适配器管线各段出错均 `errors.Wrap` 后返回（tool 侧成为工具错误，
resource/prompt 侧成为协议错误）；tool 管线出错时返回零值 WireResp。

### method_register/v1/method_register.go

| 签名 | 说明 |
|------|------|
| `type CapabilityKind int`（`KindTool` / `KindResource` / `KindPrompt`） | 能力类别标记 |
| `type MethodRegister func(server *mcp.Server)` | 底层注册契约，由 generic server 消费，业务不应手工构造 |
| `type MethodRegistration struct { Name string; Kind CapabilityKind; Register func(server *mcp.Server) }` | 业务声明：方法名（tool 名 / resource URI / prompt 名）+ 仅挂载实现的注册函数 |
| `func NewToolRegistration[In, Out any](name string, tool *mcp.Tool, handler mcp.ToolHandlerFor[In, Out]) MethodRegistration` | 由工具定义与类型化处理器构造声明（内部 `mcp.AddTool`） |
| `func NewResourceRegistration(name string, resource *mcp.Resource, handler mcp.ResourceHandler) MethodRegistration` | 资源声明，name 为资源 URI |
| `func NewPromptRegistration(name string, prompt *mcp.Prompt, handler mcp.PromptHandler) MethodRegistration` | prompt 声明 |
| `func GenerateMethodRegisters(registrations ...MethodRegistration) map[string]MethodRegister` | 统一控制流程：空名/nil Register 跳过；**重名 panic**（`logV1.Panicf`，区别于 gRPC 的静默覆盖：SDK 对同名方法静默替换，会掩盖业务声明 bug） |

能力声明（tools/resources/prompts capabilities）由 SDK 依已挂载方法集自动
聚合（SDK 行为，源码与端到端测试已核实），注册函数不得触碰 capabilities
或会话。

## 配置项说明

框架本身无 Options 结构。会话保活间隔由
[generic_server/server](generic_server_server.md) 从 `MCPServing.SessionIdleTimeoutM`
（默认 1 分钟，flag `--mcp.session-idle-timeout`）映射到 SDK
`ServerOptions.KeepAlive`：服务端按该间隔 ping 各会话，对端不响应即关闭
会话；0 禁用保活检查。传输层无 chunkSize 类注入，`InitTransport(eps)`
保持极简。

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
中声明。

## 与其他库的协作关系

- **[generic_server/server](generic_server_server.md)**：消费
  `Middlewares[Svc]`、`MCPServerBizHooks.InitEndpoints/InitTransport/MethodRegistrations`；
  注册控制流程归框架，业务 hooks 不得自行操作 capabilities/会话。
- **[methodlog](methodlog.md)**：示例服务中间件做方法级日志；MCP 上下文无
  gRPC/HTTP peer 元数据，不使用 FieldExtractor。
- **[errors](errors.md)**：管线各段错误经 `errors.Wrap` 包装后交还 SDK。
- **官方 go-sdk**（`github.com/modelcontextprotocol/go-sdk/mcp` v1.0.0）：
  JSON-RPC/握手/会话/SSE/schema 推导全部在 SDK 内；框架与 SDK 的边界即
  `mcp.ToolHandlerFor` / `mcp.ResourceHandler` / `mcp.PromptHandler` 三个
  函数形态。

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
4. **会话由 SDK 托管**：框架不建独立 session 包；停机时 generic server
   先遍历 `Server.Sessions()` 逐个 `Close()` 终止常驻 SSE 流，再
   `http.Server.Shutdown`（详见 server 篇）。
5. **通知依赖 SDK 自动机制**：listChanged 等由 SDK 发送；业务自定义通知
   发送 API 未暴露（后置里程碑）。
6. **schema 由 wire struct 推导**：`mcp.AddTool` 对无法推导 schema 的
   In/Out 类型会 panic（SDK 行为）；wire struct 字段需可 JSON 序列化。
7. **协议演进（待确认）**：2026-07-28 无状态规范细节与 go-sdk 支持时间线
   尚未在本环境经官方渠道核实，当前基线为 SDK v1.0.0 稳定支持的
   2025-06-18/2025-11-25；无状态迁移作为后续里程碑跟踪。
8. **测试**：`go test ./pkg/generic_server/framework/mcp/... ./examples/mcpserver/...`
   （由使用者自行执行）。