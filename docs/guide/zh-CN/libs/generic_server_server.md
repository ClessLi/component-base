# generic_server：通用服务端骨架（server / options / logger）

## 库定位与适用场景

`pkg/generic_server` 的 `server`、`options`、`logger` 三个包构成配置驱动的通用服务端：

- **server**：`GenericAPIServer`（gin HTTP/HTTPS）、`GenericGRPCServer`（gRPC）
  与 `GenericMCPServer`（MCP Streamable HTTP），统一生命周期
  （PrepareRun → Run → Close）、优雅停机、健康检查、（gRPC）RA 服务注册；
- **options**：命令行 flag / 配置文件 → Options →（Validate/Complete/ApplyTo）→ Config；
- **logger**：info/error 双通道日志初始化（目录创建 + [log/v1](log.md) Init + Flush）。

适用场景：以 [app](app.md) 骨架承载的服务进程，希望存储/服务/中间件/端点/传输各层
初始化顺序、健康检查与停机清理全部由框架控制，业务只实现 hooks。

## 安装与导入路径

```bash
go get github.com/ClessLi/component-base
```

```go
import (
genericserver "github.com/ClessLi/component-base/pkg/generic_server/server"
genericoptions "github.com/ClessLi/component-base/pkg/generic_server/options"
"github.com/ClessLi/component-base/pkg/generic_server/logger"
)
```

## 核心概念与生命周期

### 配置链路

```text
Options（flag/配置文件）→ Validate → Complete → ApplyTo
  → APIServerConfig / GRPCServerConfig / MCPServerConfig → Complete()
  → completed.NewAPIServer / NewGRPCServer / NewMCPServer(ctx, hooks)
  → PrepareRun() → Run()（阻塞）→ Close()（信号或手动）
```

### 业务 hooks（hooks.go）

| 接口                                            | 方法（按框架调用顺序）                                                                                                                                                                                                                                                 |
|-----------------------------------------------|-------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| `APIServerBizHooks[Svc, Store any]`           | `InitStore() (Store, error)` → `InitService(Store) (Svc, error)` → `RegisteredMiddlewares() (mwv1.Middlewares[Svc], error)` → `InitController(router *gin.Engine, svc Svc) error`；`Startup() error`（Run 时、监听前）；`Shutdown() error`（停机清理）                     |
| `GRPCServerBizHooks[Txp, Ep, Svc, Store any]` | `InitStore` → `InitService` → `RegisteredMiddlewares` → `InitEndpoints(svc Svc) (Ep, error)` → `InitTransport(eps Ep, chunkSize int) (Txp, error)` → `ServiceRegistrations(txp Txp) ([]svcregisterv1.ServiceRegistration, error)`；`Startup` / `Shutdown` 同上 |
| `MCPServerBizHooks[Txp, Ep, Svc, Store any]`  | `InitStore` → `InitService` → `RegisteredMiddlewares`（mcpmwv1）→ `InitEndpoints(svc Svc) (Ep, error)` → `InitTransport(eps Ep) (Txp, error)`（无 chunkSize 类注入）→ `MethodRegistrations(txp Txp) ([]mcpregisterv1.MethodRegistration, error)`；`Startup` / `Shutdown` 同上 |

hooks 各方法只委托本层构造器，不做跨层装配；初始化失败的层由框架 defer 调用
`Shutdown` 清理（要求 Shutdown 幂等）。

### 状态机（const.go）

`ServerStateCreated(0) → ServerStateRunning(1) → ServerStateClosing(2) → ServerStateStopped(3)`，
atomic CAS 迁移；`Close` 幂等可并发；Stopped 后可再次 `Run`（gRPC 每轮重建
grpc.Server，MCP 每轮重建 gin.Engine + mcp.Server）；Run 前收到停机信号
（`shutdownBeforeRun`）则拒绝启动。

## 关键类型与函数清单

### server/config.go、const.go

| 签名                                                                                                                                     | 说明                                                                                                                    |
|----------------------------------------------------------------------------------------------------------------------------------------|-----------------------------------------------------------------------------------------------------------------------|
| `const RecommendedHomeDir = ".component"` / `RecommendedEnvPrefix = "COMPONENT"`                                                       | 推荐配置目录与环境变量前缀                                                                                                         |
| `type CertKey struct { CertFile, KeyFile string }`                                                                                     | PEM 证书/私钥文件                                                                                                           |
| `type SecureServingInfo struct { BindAddress string; BindPort int; CertKey CertKey }` / `func (s *SecureServingInfo) Address() string` | TLS 监听配置                                                                                                              |
| `type InsecureServingInfo struct { BindAddress string; BindPort int }` / `func (i *InsecureServingInfo) Address() string`              | 明文监听配置                                                                                                                |
| `func LoadConfig(cfg string, defaultName string, homeDir string, envPrefix string)`                                                    | viper 读配置：指定文件优先，否则依次搜 `.`、`~/<homeDir>`、`/etc/component`；yaml；环境变量前缀 + `.`/`-`→`_` 替换；**读取失败仅 Warn 不退出**（与 app 骨架不同） |
| `ServerStateCreated/Running/Closing/Stopped int32`                                                                                     | 状态常量                                                                                                                  |

### server/http.go

| 签名                                                                                                                                                                                                                                              | 说明                                                                |
|-------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|-------------------------------------------------------------------|
| `type APIServerConfig[Svc, Store any] struct { SecureServing; InsecureServing; Middlewares []string; Healthz bool; EnableProfiling bool; EnableMetrics bool; Mode string; HealthCheckPath string; PingTimeout, ShutdownTimeout time.Duration }` | HTTP 服务配置                                                         |
| `func NewAPIServerConfig[Svc, Store any]() *APIServerConfig[Svc, Store]`                                                                                                                                                                        | 默认：Healthz/EnableProfiling/EnableMetrics=true，Middlewares=[]，其余零值 |
| `func (c *APIServerConfig[Svc, Store]) Complete() CompletedAPIServerConfig[Svc, Store]`                                                                                                                                                         | 直通包装（不补默认值，默认值靠 Options.Complete）                                 |
| `func (c CompletedAPIServerConfig[Svc, Store]) NewAPIServer(ctx context.Context, bizHooks APIServerBizHooks[Svc, Store]) *GenericAPIServer[Svc, Store]`                                                                                         | hooks/ctx 为 nil 直接 Panicf；Mode 非空时 gin.SetMode                    |
| `func (s *GenericAPIServer[Svc, Store]) PrepareRun() PreparedGenericAPIServer`                                                                                                                                                                  | initRouter（gin.Default）→ initBiz → initLifecycle；失败 Panicf        |
| `type PreparedGenericAPIServer interface { Run() error; Close() error }`                                                                                                                                                                        | 就绪服务器                                                             |
| `func (s *GenericAPIServer[Svc, Store]) Close() error`                                                                                                                                                                                          | 幂等优雅停机                                                            |

initBiz 顺序：Store → Service → 中间件（内置 `gin.Recovery()` + 按名安装自定义）→
metrics（ginprometheus，`id`/`name` 路径参数归一为 `{id}`/`{name}`）→
healthz（`GET HealthCheckPath` 返回 `{"status":"ok"}`）→ profiling（**TODO 未实现**）→
`GET /version`（marmotedu version.Get）→ InitController。

Run/run：Startup hook → 启动 insecure HTTP（启动后 ping 健康检查：5s 客户端超时、
1s→8s 指数退避重试，超过 PingTimeout 失败并关停）→ 启动 secure HTTPS
（**无 ping**，源码 TODO）→ errgroup.Wait 阻塞。

Close：并行 `http.Server.Shutdown`（ShutdownTimeout 上限）→ cancel 内部 ctx →
hooks.Shutdown；错误聚合为 `errors.NewAggregate`。

### server/grpc.go

| 签名                                                                                                                                                                                                                                                                     | 说明                                                             |
|------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|----------------------------------------------------------------|
| `type RAInfo struct { Host string; Port int }`                                                                                                                                                                                                                         | RA（注册中心）地址                                                     |
| `type GRPCServingInfo struct { ChunkSize int; RecvTimeoutM int }` / `func NewGRPCServingInfo() *GRPCServingInfo`                                                                                                                                                       | 默认 ChunkSize=1024、RecvTimeoutM=1（分钟）                           |
| `type GRPCServerConfig[Txp, Ep, Svc, Store any] struct { Namespace string; SecureServing; InsecureServing; RA *RAInfo; GRPCServing *GRPCServingInfo; Middlewares []string; Healthz, EnableProfiling, EnableMetrics bool; PingTimeout, ShutdownTimeout time.Duration }` | gRPC 服务配置（携带 Txp/Ep 以支持流式构建）                                   |
| `func NewGRPCServerConfig[Txp, Ep, Svc, Store any]() *GRPCServerConfig[Txp, Ep, Svc, Store]`                                                                                                                                                                           | 默认：Healthz/Profiling/Metrics=true，Ping/Shutdown=30s            |
| `func (c *GRPCServerConfig[Txp, Ep, Svc, Store]) Complete() CompletedGRPCServerConfig[Txp, Ep, Svc, Store]`                                                                                                                                                            | 补 GRPCServing 默认值与 Ping/Shutdown=30s                           |
| `func (c CompletedGRPCServerConfig[Txp, Ep, Svc, Store]) NewGRPCServer(ctx context.Context, bizHooks GRPCServerBizHooks[Txp, Ep, Svc, Store]) *GenericGRPCServer[Txp, Ep, Svc, Store]`                                                                                 | 流式构建方法（与 HTTP 的 NewAPIServer 对齐）；hooks/ctx nil → Panicf        |
| `func (s *GenericGRPCServer[Txp, Ep, Svc, Store]) PrepareRun() PreparedGenericGRPCServer`                                                                                                                                                                              | 无任何 serving → Panicf；installRAClient → initBiz → initLifecycle |
| `func (s *GenericGRPCServer[Txp, Ep, Svc, Store]) Close() error`                                                                                                                                                                                                       | 幂等：先 RA 摘流 → GracefulStop（超时强制 Stop）→ cancel → hooks.Shutdown  |

- **RA 注册**：`RAInfo` 非空且 Host/Port 有值时经 skirnir
  `discover.NewKitConsulRegistryClient` 连接 Consul；实例 ID 为
  `<服务名>-<uuid>`；每个服务对 insecure/secure 两个 serving 分别注册；
  注册/反注册失败仅 Warn。
- **initBiz**：Store → Service → 中间件 → metrics/profiling（**均 TODO 未实现**）→
  InitEndpoints → InitTransport(eps, ChunkSize) → ServiceRegistrations →
  [GenerateServiceRegisters](generic_server_framework_grpc.md)。
- **run**：Startup → buildServers（每轮新建 grpc.Server，TLS 证书每轮重载）→
  registerServices（health 服务 + 业务服务 + RA）→ 同步 `net.Listen`（端口冲突立即
  报错）→ `healthSvr.Resume()` → Serve → ping（用
  [client-sdk/grpc_health](client_sdk_grpc_health.md) 逐服务检查 SERVING，
  1s→8s 退避，PingTimeout 上限；无已注册服务时回退检查整体状态 `""`）。
- **ReceiveTimeout**：`RecvTimeoutM` 分钟转 `time.Duration` 存于服务器字段，
  当前源码未见消费点（待确认）。

### server/mcp.go

| 签名 | 说明 |
|------|------|
| `type MCPServingInfo struct { MCPPath string; SessionIdleTimeoutM int; Instructions string; ProtocolVersions []string; StreamableHTTPOptions *mcp.StreamableHTTPOptions }` / `func NewMCPServingInfo() *MCPServingInfo` | 默认 MCPPath=`/mcp`、SessionIdleTimeoutM=1（分钟）；Instructions 映射 SDK `ServerOptions.Instructions`（空=无）；ProtocolVersions 收窄 initialize 接受的协议版本（空=接受 SDK 全部支持版本）；StreamableHTTPOptions 透传 SDK Streamable HTTP handler 选项（默认 nil 保留 SDK 默认 DNS rebinding 与跨源保护；非 nil 零值同样保持保护开启，仅显式 `DisableLocalhostProtection=true` 才关闭 localhost 保护，运行期钩子 `Logger`/`EventStore`/`CrossOriginProtection` 可在代码中设置） |
| `type HTTPTimeouts struct { Read, Write, Idle, ReadHeader time.Duration }` | net/http 四个超时；零值保持 net/http 默认行为 |
| `type ExtraRouteRegistrar interface { Register(router *gin.Engine) error }` | 业务旁路路由注册钩子（stats/admin 等），在框架路由之后执行；路径冲突仍由 gin panic，属业务注册责任 |
| `type MCPImplementationInfo struct { Name, Version string }` | initialize 响应的 serverInfo |
| `type MCPServerConfig[Txp, Ep, Svc, Store any] struct { SecureServing; InsecureServing; MCPServing *MCPServingInfo; ServerInfo MCPImplementationInfo; Middlewares []string; Healthz, EnableProfiling, EnableMetrics bool; PingTimeout, ShutdownTimeout time.Duration; RequestCtxEnrichers []mcpcontrolv1.RequestCtxEnricher; ToolErrorEncoder mcpcontrolv1.ToolErrorEncoder; ResultMetaEnhancers []mcpcontrolv1.ResultMetaEnhancer; URLAuth *mcpcontrolv1.URLAuthConfig; MethodFilters []mcpregisterv1.MethodFilter; ExtraRoutes []ExtraRouteRegistrar; HTTPTimeouts HTTPTimeouts; ReceiveMiddlewares []mcp.Middleware }` | MCP 服务配置（**无 RA 字段**：MCP 客户端不走 Consul 发现）；全部新字段零值兼容（`URLAuth==nil` 时不启用 URL 认证） |
| `func NewMCPServerConfig[Txp, Ep, Svc, Store any]() *MCPServerConfig[Txp, Ep, Svc, Store]` | 默认：Healthz/Profiling/Metrics=true，Ping/Shutdown=30s |
| `func (c *MCPServerConfig[Txp, Ep, Svc, Store]) Complete() CompletedMCPServerConfig[Txp, Ep, Svc, Store]` | 补 MCPServing/ServerInfo（`mcp-server`/`v0.0.0`）与 Ping/Shutdown=30s；`URLAuth` 非空时补默认值（Mode=`auto`、CallbackPath=`MCPPath + "/auth/callback"`、WaitTimeout=5m、PollInterval=2s、StateTTL=10m、MaxAttempts=2、MaxPendingPerSession=4） |
| `func (c CompletedMCPServerConfig[Txp, Ep, Svc, Store]) NewMCPServer(ctx context.Context, bizHooks MCPServerBizHooks[Txp, Ep, Svc, Store]) *GenericMCPServer[Txp, Ep, Svc, Store]` | 流式构建方法；hooks/ctx nil → Panicf |
| `func (s *GenericMCPServer[Txp, Ep, Svc, Store]) PrepareRun() PreparedGenericMCPServer` | 无任何 serving → Panicf；initBiz → initLifecycle |
| `func (s *GenericMCPServer[Txp, Ep, Svc, Store]) Close() error` | 幂等：先关闭 URLAuth coordinator（唤醒等待者、停止轮询/清理器）→ 逐会话 `CloseSession` 后关 SDK 会话（终止 SSE）→ HTTP Shutdown（超时强制 Close）→ cancel → hooks.Shutdown |

- **SDK 边界**：官方 go-sdk（`github.com/modelcontextprotocol/go-sdk/mcp` v1.4.1）
  托管 JSON-RPC、initialize 握手、能力协商与会话；框架只管生命周期。
  `SessionIdleTimeoutM` 映射 SDK `ServerOptions.KeepAlive`：按间隔 ping
  会话，对端不响应即关闭；0 禁用。Streamable HTTP 安全默认值由 SDK 提供并
  默认开启：loopback 监听 + 非 loopback Host 返回 403（DNS rebinding 保护）、
  跨源 Origin 返回 403、POST `Content-Type` 必须严格等于 `application/json`
  （含 `; charset=utf-8` 返回 415）；仅显式设置
  `StreamableHTTPOptions.DisableLocalhostProtection=true` 才关闭 localhost 保护，
  跨源保护无法经 `StreamableHTTPOptions` 关闭（SDK 仅提供临时
  `MCPGODEBUG=disablecrossoriginprotection=1`，计划 v1.6.0 移除），如需信任
  额外来源可在代码中自定义 `CrossOriginProtection`。
- **initBiz**：Store → Service → 中间件 → InitEndpoints → InitTransport(eps) →
  MethodRegistrations → `mcpregisterv1.ApplyFilters(registrations, MethodFilters...)`
  → [GenerateMethodRegisters](generic_server_framework_mcp.md)。过滤器在生成注册表前
  裁剪声明，被裁方法不挂载（list 不可见、call 为协议错误）。
- **run**：Startup → buildServers（每轮新建 gin.Engine + mcp.Server；
  `mcp.NewServer` 传入 `ServerOptions{KeepAlive: SessionIdleTimeout,
  Instructions}`；若 `controlConfig.URLAuth` 非空则创建
  `URLAuthCoordinator`（校验失败、CallbackPath 等于 MCPPath 或
  `HTTPTimeouts.Write > 0 && Write < WaitTimeout` 且模式非 `error-retry` 时
  返回 error 并关闭 coordinator），先装
  [control/v1 控制流中间件](generic_server_framework_mcp.md)（内层，仅配置了扩展时，
  配置 URLAuth 时附加 `WithURLAuthCoordinator(coordinator)`），
  再装 `ReceiveMiddlewares`（外层，注册顺序执行：可先鉴权、后增强 ctx、观测
  已编码/增强的最终结果以及 `-32042` 错误）；`mcp.NewStreamableHTTPHandler` 的
  第二个参数传入 `MCPServing.StreamableHTTPOptions`（nil 保留 SDK 默认的 DNS
  rebinding/跨源保护），getServer 闭包经互斥锁读当前 server，经 `gin.WrapH`
  挂 `router.Any(MCPPath)`；配置了 URLAuth
  时在 MCPPath 之后、ExtraRoutes 之前注册
  `router.Any(CallbackPath, gin.WrapH(coordinator.CallbackHandler()))`；healthz/version
  旁路同 HTTP；最后依次执行 `ExtraRoutes[].Register(router)`，返回 error 时
  包装上抛（并关闭新建的 coordinator）；metrics 的 ginprometheus 实例在 NewMCPServer 一次性创建，每轮仅
  `Use(router)` 挂载，避免重复注册导致重启后指标静默失效）→
  registerMethods → 启动 insecure/secure HTTP（`newHTTPServer` 应用
  `HTTPTimeouts` 四个超时）→ ping → errgroup.Wait。
- **ping**：照搬 HTTP 的 `GET /healthz` 旁路（5s 客户端超时、1s→8s 指数退避、
  0.0.0.0→127.0.0.1 替换），且仅在 Healthz 开启时执行（镜像 grpc.go 门控，
  关闭 healthz 时跳过 ping）；MCP 协议级 ping 需先 initialize 建会话，未采用；
  secure 侧无 ping（源码 TODO，与 HTTP 现状一致）。
- **close**：先 `shutdownURLAuthCoordinator()` 关闭 coordinator（唤醒等待中
  `tools/call`、停止轮询/清理器）→ 遍历 `mcpServer.Sessions()` 对每个 session
  先 `CloseSession(session.ID())` 再 `session.Close()` 终止常驻 SSE 流（否则
  `http.Server.Shutdown` 会挂到超时）→ 并行 Shutdown（ShutdownTimeout 上限，
  超时强制 `Close()`，采用 gRPC 式兜底而非 HTTP 式仅记错误）→ cancel →
  hooks.Shutdown。run 失败路径的 cleanupRunState 同样先关闭 coordinator、再关
  会话、最后停 HTTP（强制 Close 不会关闭 SDK 会话，不先关会泄漏）。coordinator
  受 `s.mu` 保护，每轮 run cycle 重建；未配置时上述步骤为空操作。

### options/（7 文件）

所有 Options 均实现 `AddFlags(*pflag.FlagSet)`、`Validate() []error`、
`Complete() error`、`ApplyTo(...)`（Serving 类为 `ApplyToAPIConfig` 方法；
应用到 gRPC/MCP config 时为包级泛型函数 `ApplyInsecureServingToGRPCConfig` /
`ApplySecureServingToGRPCConfig` / `ApplyInsecureServingToMCPConfig` /
`ApplySecureServingToMCPConfig`，Txp/Ep 从 config 实参推导）。

| 类型（文件）                                                                                                 | 构造器                                                             |
|--------------------------------------------------------------------------------------------------------|-----------------------------------------------------------------|
| `APIServerRunOptions[Svc, Store]` / `GRPCServerRunOptions[Txp, Ep, Svc, Store]` / `MCPServerRunOptions[Txp, Ep, Svc, Store]`（server_run_options.go） | `NewAPIServerRunOptions` / `NewGRPCServerRunOptions` / `NewMCPServerRunOptions` |
| `InsecureServingOptions[Svc, Store]`（insecure_serving_options.go，另有 `Addr() string`）                   | `NewInsecureServingOptions`                                     |
| `SecureServingOptions[Svc, Store]`（secure_serving_options.go，含 `CertKey`/`GeneratableKeyCert`）         | `NewSecureServingOptions`                                       |
| `GRPCServingOptions[Txp, Ep, Svc, Store]`（grpc_serving_options.go）                                     | `NewGRPCServingOptions`                                         |
| `MCPServingOptions[Txp, Ep, Svc, Store]`（mcp_serving_options.go）                                       | `NewMCPServingOptions`                                          |
| `MCPURLAuthOptions`（mcp_serving_options.go，嵌套于 `MCPServingOptions.URLAuth`）                         | 零值结构；仅当 `MCPServingOptions.URLAuth != nil` 时启用 URL 认证 |
| `MCPStreamableHTTPOptions`（mcp_serving_options.go，嵌套于 `MCPServingOptions.StreamableHTTP`）           | 零值结构；默认 `StreamableHTTP==nil`，映射 `MCPServingInfo.StreamableHTTPOptions`；零值不关闭任何保护 |
| `RAOptions[Txp, Ep, Svc, Store]`（ra_options.go）                                                        | `NewRAOptions`                                                  |
| `LoggerOptions`（logger_options.go，非泛型；另有 `WithProjectName`/`WithLogBaseDir` 链式方法）                      | `NewLoggerOptions` / `NewLoggerOptionsWithProject(projectName)` |

### logger/（config.go、logger.go）

| 签名                                                                                           | 说明                                                                            |
|----------------------------------------------------------------------------------------------|-------------------------------------------------------------------------------|
| `type Config struct { InfoLogOpts, ErrLogOpts *logV1.Options }` / `func NewConfig() *Config` | 双通道配置，默认各取 `logV1.NewOptions()`                                               |
| `func (c *Config) Complete() CompletedConfig`                                                | 直通包装                                                                          |
| `func (c CompletedConfig) NewLogger() (*Logger, error)`                                      | 构造延迟初始化的 Logger                                                               |
| `func (l *Logger) Init() error`                                                              | 创建输出目录（跳过 stdout/stderr，MkdirAll 0755）→ `logV1.Init(InfoLogOpts, ErrLogOpts)` |
| `func (l *Logger) Flush()`                                                                   | `logV1.Flush()`，进程退出前调用                                                       |

## 配置项与默认值

### APIServerRunOptions（flag 前缀 `server.`）

| flag                         | 类型        | 默认值        | 校验                         |
|------------------------------|-----------|------------|----------------------------|
| `--server.mode`              | string    | `debug`    | debug/test/prod 之一（空串合法）   |
| `--server.healthz`           | bool      | `true`     | 开启时 health-check-path 不得为空 |
| `--server.health-check-path` | string    | `/healthz` | 非空时必须以 `/` 开头              |
| `--server.ping-timeout`      | duration  | `30s`      | ≥0                         |
| `--server.shutdown-timeout`  | duration  | `30s`      | ≥0                         |
| `--server.middlewares`       | string 数组 | `[]`       | 名字必须在注册表中，否则初始化报错          |

### GRPCServerRunOptions

同上但无 mode/health-check-path；`--server.middlewares` 为 StringSlice（逗号分隔）。

### MCPServerRunOptions

同 GRPCServerRunOptions：`--server.healthz`（默认 true）、
`--server.middlewares`（StringSlice）、`--server.ping-timeout` /
`--server.shutdown-timeout`（默认 30s，校验 ≥0），另加四个 HTTP 超时 flag：

| flag                            | 默认值 | 校验 | 映射 |
|---------------------------------|-----|----|----|
| `--server.http-read-timeout`        | `0` | ≥0 | `MCPServerConfig.HTTPTimeouts.Read`（`http.Server.ReadTimeout`） |
| `--server.http-write-timeout`       | `0` | ≥0 | `.Write`（`http.Server.WriteTimeout`） |
| `--server.http-idle-timeout`        | `0` | ≥0 | `.Idle`（`http.Server.IdleTimeout`） |
| `--server.http-read-header-timeout` | `0` | ≥0 | `.ReadHeader`（`http.Server.ReadHeaderTimeout`） |

0 保持 net/http 默认行为（向后兼容）。

### InsecureServingOptions / SecureServingOptions

| flag                                                       | 默认值                      | 说明                                                |
|------------------------------------------------------------|--------------------------|---------------------------------------------------|
| `--insecure.bind-address`                                  | `0.0.0.0`                | Complete 时补空值                                     |
| `--insecure.bind-port`                                     | `8080`                   | 0=禁用；范围 1-65535                                   |
| `--secure.bind-address`                                    | `0.0.0.0`                | 同上                                                |
| `--secure.bind-port`                                       | `0`（默认禁用 TLS）            | 0=禁用；启用后校验证书配置                                    |
| `--secure.tls.cert-file` / `--secure.tls.private-key-file` | `""`                     | 显式证书/私钥                                           |
| `--secure.tls.cert-dir`                                    | `/var/run/eir/apiserver` | 未显式给证书时必填                                         |
| `--secure.tls.pair-name`                                   | `eir-apiserver`          | 未显式给证书时必填；Complete 拼出 `<cert-dir>/<pair-name>.crt |.key` |

### GRPCServingOptions / RAOptions

| flag                     | 默认值         | 校验                        |
|--------------------------|-------------|---------------------------|
| `--grpc.chunksize`       | `1024`      | ≥100                      |
| `--grpc.receive-timeout` | `1`（分钟）     | >0                        |
| `--ra.host`              | `""`（禁用 RA） | 非空时 port 必须 1-65535       |
| `--ra.port`              | `0`         | ApplyTo 时 port=0 → RA=nil |

### MCPServingOptions（flag 前缀 `mcp.`）

| flag                         | 默认值          | 校验/说明                                    |
|------------------------------|--------------|------------------------------------------|
| `--mcp.path`                 | `/mcp`       | 非空时必须以 `/` 开头；Streamable HTTP 单端点        |
| `--mcp.session-idle-timeout` | `1`（分钟）      | ≥0；映射 SDK KeepAlive，0 禁用保活检查；Complete 不覆盖显式 0 |
| `--mcp.server-name`          | `mcp-server` | 非空；initialize 响应的 serverInfo.name         |
| `--mcp.server-version`       | `v0.0.0`     | Complete 补空值；serverInfo.version           |
| `--mcp.instructions`         | `""`        | 可选；映射 SDK `ServerOptions.Instructions`，空=不发送 |
| `--mcp.protocol-versions`    | `[]`         | StringSlice；每个条目非空；空=接受 SDK 全部支持版本（只能收窄） |
| `--mcp.streamable-http.stateless` | `false` | bool；无会话模式，拒绝 server→client 请求（与 URLAuth 不兼容） |
| `--mcp.streamable-http.json-response` | `false` | bool；单消息 POST 返回 `application/json` 而非 `text/event-stream` |
| `--mcp.streamable-http.session-timeout` | `0` | duration；≥0；会话空闲自动关闭时长，0 禁用（区别于 KeepAlive 保活间隔） |
| `--mcp.streamable-http.disable-localhost-protection` | `false` | bool；仅显式 true 关闭 SDK DNS rebinding（localhost Host）保护，默认保持开启 |
| `--mcp.url-auth.mode`        | 空（Complete 后 `auto`） | `auto` / `server-request` / `error-retry` |
| `--mcp.url-auth.public-base-url` | 空 | 非空时须为绝对 http/https URL；配置 `Complete` 钩子时 coordinator 要求必填 |
| `--mcp.url-auth.callback-path` | 空（Complete 后 `<mcp.path>/auth/callback`） | 以 `/` 开头且不等于 `/`、不含 `?#`、不能等于 `--mcp.path` |
| `--mcp.url-auth.wait-timeout` | 0（Complete 后 `5m`） | ≥0；`server-request` 等待认证完成时长上限 |
| `--mcp.url-auth.poll-interval` | 0（Complete 后 `2s`） | ≥0；轮询 `Poll` 间隔 |
| `--mcp.url-auth.state-ttl` | 0（Complete 后 `10m`） | ≥0；事务与回调 state 生命周期 |
| `--mcp.url-auth.max-attempts` | 0（Complete 后 `2`） | ≥0；`tools/call` 最大尝试次数 |

`MCPURLAuthOptions` 可经 JSON/mapstructure（`url-auth`）或上述 flag 启用；默认
`URLAuth==nil` 不启用 URL 认证，`Validate`/`Complete` 不校验也不补默认值。
`ApplyTo` 未启用时不触碰 `c.URLAuth`；启用时仅合并非零标量，保留应用在
`c.URLAuth` 上已设置的 provider 钩子（`BuildURL`/`Complete`/`Poll`/`ApplyGrant`/
`ValidateURL`）与安全字段（`AllowInsecureLoopback`/`AllowedHosts`）。密钥与
provider 逻辑由应用回调侧管理，不进框架 options。示例见
[examples/mcpserver/server.go](../../../../examples/mcpserver/server.go) 与
[urlauth.go](../../../../examples/mcpserver/urlauth.go)（内存授权页经 ExtraRoutes
挂载，真实 SDK 端到端测试见 [urlauth_test.go](../../../../examples/mcpserver/urlauth_test.go)）。

`MCPStreamableHTTPOptions` 可经 JSON/mapstructure（`streamable-http`）或上述
`--mcp.streamable-http.*` flag 配置，默认 `StreamableHTTP==nil`；`ApplyTo` 未配置时
不触碰 `c.MCPServing.StreamableHTTPOptions`，配置时仅合并为 true 的 bool 与非零
`SessionTimeout`，并保留应用在 `c.MCPServing.StreamableHTTPOptions` 上预设的 SDK
钩子（`Logger`/`EventStore`/`CrossOriginProtection`）。零值不会关闭 DNS rebinding
或跨源保护：`DisableLocalhostProtection` 默认 false，`CrossOriginProtection` 保持
nil（SDK 自动装配默认跨源保护）；跨源保护（Origin 校验与 POST
`Content-Type == "application/json"` 校验）在 go-sdk v1.4.1 中无法通过该结构体关闭。
示例见 [examples/mcpserver/server.go](../../../../examples/mcpserver/server.go)
（仅配置 `SessionTimeout`，保留默认保护）与
[examples/mcpserver/mcpserver_test.go](../../../../examples/mcpserver/mcpserver_test.go)
的 `StreamableHTTPProtections` 子测试。

### LoggerOptions（flag 前缀 `log.`）

| flag                                                                                             | 默认值                       |
|--------------------------------------------------------------------------------------------------|---------------------------|
| `--log.log-base-dir`                                                                             | `logs`                    |
| `--log.info-level` / `--log.error-level`                                                         | `info` / `warn`（zap 级别文本） |
| `--log.format`                                                                                   | `console`（或 `json`）       |
| `--log.info-output-paths`                                                                        | `[logs/info.log]`         |
| `--log.error-output-paths`                                                                       | `[logs/error.log]`        |
| `--log.inner-error-output-paths`                                                                 | `[stderr]`（zap 内部错误输出）    |
| `--log.disable-caller` / `--log.disable-stacktrace` / `--log.enable-color` / `--log.development` | 均 `false`                 |

`NewLoggerOptionsWithProject("my-service")` 把默认路径改为
`logs/my-service.log` / `logs/my-service_error.log`；`WithProjectName` 只改项目名
不改已设路径，但 `Complete` 在路径为空时会按项目名补默认文件名。
ApplyTo 后 info 通道 Name=项目名、ErrorOutputPaths=inner-error 路径；
error 通道 ErrorOutputPaths=nil。

## 最小可运行示例（HTTP）

改写自 [examples/apiserver/server.go](../../../../examples/apiserver/server.go)：

```go
opts := &Options{
APIServerRunOptions:    genericoptions.NewAPIServerRunOptions[ServiceFactory, StoreFactory](),
InsecureServingOptions: genericoptions.NewInsecureServingOptions[ServiceFactory, StoreFactory](),
}
opts.APIServerRunOptions.Middlewares = []string{"logging"}

// Validate → Complete → ApplyTo
cfg := genericserver.NewAPIServerConfig[ServiceFactory, StoreFactory]()
// ...（各 opts.Validate()/Complete()/ApplyTo(cfg)，见示例源码）

ctx, cancel := context.WithCancel(context.Background())
defer cancel()

srv := cfg.Complete().NewAPIServer(ctx, NewBizHooks()) // hooks 实现 APIServerBizHooks
if err := srv.PrepareRun().Run(); err != nil {
// 启动失败或异常退出
}
```

## 进阶示例（gRPC + RA + 日志）

改写自 [examples/grpcserver/server.go](../../../../examples/grpcserver/server.go)：

```go
runOpts := genericoptions.NewGRPCServerRunOptions[Factory, DemoEndpoints, ServiceFactory, StoreFactory]()
runOpts.Middlewares = []string{"logging"}
servingOpts := genericoptions.NewGRPCServingOptions[Factory, DemoEndpoints, ServiceFactory, StoreFactory]()
insecureOpts := genericoptions.NewInsecureServingOptions[ServiceFactory, StoreFactory]()
insecureOpts.BindAddress, insecureOpts.BindPort = "127.0.0.1", 8081

cfg := genericserver.NewGRPCServerConfig[Factory, DemoEndpoints, ServiceFactory, StoreFactory]()
// runOpts/servingOpts 依次 Validate/Complete/ApplyTo；
// insecure 用 genericoptions.ApplyInsecureServingToGRPCConfig(insecureOpts, cfg)

srv := cfg.Complete().NewGRPCServer(ctx, NewBizHooks()) // hooks 实现 GRPCServerBizHooks[Factory, DemoEndpoints, ...]
if err := srv.PrepareRun().Run(); err != nil {
// ...
}
```

日志初始化（app 启动早期）：

```go
logOpts := genericoptions.NewLoggerOptionsWithProject("my-service")
logConf := logger.NewConfig()
_ = logOpts.ApplyTo(logConf)
lg, _ := logConf.Complete().NewLogger()
if err := lg.Init(); err != nil {
// ...
}
defer lg.Flush()
```

完整 hooks 实现参考 [examples/apiserver/hooks.go](../../../../examples/apiserver/hooks.go)
与 [examples/grpcserver/hooks.go](../../../../examples/grpcserver/hooks.go)
（逐方法委托本层构造器 + `var _` 编译期接口断言）。

## 与其他库的协作关系

- **[app](app.md)**：Options 经 app 的 flag/viper 体系绑定；examples 以库形式组装，
  业务项目通常再包一层 app.NewApp。
- **[framework/http](generic_server_framework_http.md) /
  [framework/grpc](generic_server_framework_grpc.md) /
  [framework/mcp](generic_server_framework_mcp.md)**：hooks 消费其契约类型；
  gRPC/MCP 注册控制流程分别由 service_register / method_register 包执行。
- **[log/v1](log.md) / [methodlog](methodlog.md)**：logger 包封装双通道 Init；
  框架自身日志全部走 log/v1 全局。
- **[core](core.md)**：healthz/version 端点用 `core.WriteResponse`。
- **[errors](errors.md)**：校验错误聚合 `NewAggregate`；停机错误聚合返回。
- **[client-sdk/grpc_health](client_sdk_grpc_health.md)**：gRPC 启动 ping 客户端。
- 外部依赖：gin、go-gin-prometheus、marmotedu/iam shutdown（POSIX 信号）、
  marmotedu/component-base（homedir/version）、skirnir discover（Consul RA）、
  satori/go.uuid、errgroup、modelcontextprotocol/go-sdk（MCP 协议面）。

## 注意事项、限制与常见问题

1. **PrepareRun 失败即 panic**：initBiz/initLifecycle/RA 安装失败均 `logV1.Panicf`，
   不返回 error；`NewAPIServer`/`NewGRPCServer` 对 nil ctx/hooks 同样 panic。
2. **HTTP 默认值依赖 Options.Complete**：`APIServerConfig.Complete()` 是直通包装，
   直接手工构造 Config 而不经过 Options 时 Ping/ShutdownTimeout 为 0
   （ping 立即超时、Shutdown 无等待），务必设置。
3. **未实现能力（源码 TODO）**：HTTP/gRPC 的 profiling、gRPC 的 metrics 拦截器与
   内置 recovery 拦截器、HTTPS 的启动 ping、hooks 的 Uninstall 系列均未实现；
   `EnableProfiling`/`EnableMetrics`（gRPC）开关当前无实际效果。
4. **证书不自动生成**：`--secure.tls.cert-file` 帮助文本称可自动生成证书，但
   `Complete` 仅拼接 `<cert-dir>/<pair-name>.crt|.key` 路径，文件需预先存在，
   否则启动时加载失败。
5. **LoadConfig 与 app 行为不同**：配置文件缺失仅 Warn；app 骨架则 exit(1)。
6. **gRPC 停机顺序**：先 RA 反注册摘流，再 GracefulStop（ShutdownTimeout 后强制
   Stop，防长流挂死），最后 cancel ctx 与 hooks.Shutdown。
7. **RA 注册失败不阻断启动**：仅 Warn；服务仍正常监听。
8. **Namespace 字段未消费**：`GRPCServerConfig.Namespace` 当前源码未见使用（待确认）。
9. **ReceiveTimeout 未消费**：见上文 grpc.go 小节（待确认）。
10. **MCP 停机顺序**：先关闭 URLAuth coordinator 唤醒等待中调用，再逐会话
    `CloseSession` 后关 SDK 会话终止常驻 SSE 流，再 HTTP Shutdown
    （超时强制 Close），最后 cancel ctx 与 hooks.Shutdown；run 失败路径的
    cleanupRunState 同样先关 coordinator/会话再停 HTTP，但 cancel 提前至最前
    以尽快终止依赖 goroutine；MCP 无 RA 摘流步骤。
11. **MCP 无 RA/profiling**：MCP 配置不含 RA 字段；profiling 与 HTTP/gRPC
    一样为 TODO 未实现。
12. **MCP 扩展配置零值兼容**：未配置 RequestCtxEnrichers/ToolErrorEncoder/
    ResultMetaEnhancers/ProtocolVersions/URLAuth 时不安装 control 中间件、
    `EncodeToolError` 为 no-op，JSON-RPC 帧与旧版本字节级一致；配置 URLAuth
    时每轮 run cycle 创建 URLAuthCoordinator 并注册回调路由，停机先关闭
    coordinator；A2 依赖「SDK 先构造默认错误帧、middleware 覆盖」机制，SDK
    大版本升级需复核。
13. **ExtraRoutes 路径冲突**：业务注册与 `/mcp`、`/healthz`、`/version` 重复时
    由 gin panic，属业务注册责任；`Register` 返回 error 会被包装上抛、阻断启动。
14. **测试**：`go test -race ./pkg/generic_server/... ./examples/apiserver/... ./examples/grpcserver/... ./examples/mcpserver/...`
    （由使用者自行执行）。
15. **MCP URL 认证约束**：`server-request` 依赖有状态会话并占用 POST SSE，
    `HTTPTimeouts.Write > 0 && Write < WaitTimeout` 且模式非 `error-retry` 时
    `buildServers` 直接报配置错误；`CallbackPath` 等于 `MCPPath` 报错；回调路由
    注册在 `ExtraRoutes` 之前，业务 `ExtraRoutes` 不应占用同一路径。裸
    `control/v1` 调用若配置了 `URLAuth` 却未通过 `WithURLAuthCoordinator` 提供
    协调器，会在 `tools/call` 返回配置错误（generic server 自动装配）。
16. **MCP Streamable HTTP 默认安全策略**：go-sdk v1.4.1 默认启用 DNS rebinding
    保护（loopback 监听 + 非 loopback Host 返回 403）、跨源保护（Origin 返回 403）
    及 POST `Content-Type` 精确匹配 `application/json`（含 `; charset=utf-8` 返回 415）；
    `MCPServingInfo.StreamableHTTPOptions` 为 nil 或零值时保护保持开启，仅显式
    `DisableLocalhostProtection=true`（或 `--mcp.streamable-http.disable-localhost-protection`）
    关闭 localhost 保护；反向代理保留外部 Host、浏览器跨源或带 charset 的客户端需评估配置。