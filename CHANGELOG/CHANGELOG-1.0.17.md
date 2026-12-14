<a name="v1.0.17"></a>

## [v1.0.17] - 2026-12-14

### Features

- **generic_server:** add MCP control-flow hosting extensions, exposing all cross-cutting
  request/response assembly through the existing configuration chain while keeping the legacy
  pipeline byte-for-byte unchanged when unused (a8f9241, e8e6a68, f215af5, 6c0a659)
    - framework/mcp/control/v1: a single SDK receiving middleware hosting per-call request
      context enrichers (A1), the pluggable tool error encoder (A2), successful result `_meta`
      enhancers (A3) and the initialize protocol version guard; only `tools/call` and
      `initialize` are intercepted, and a zero-value `Config` mounts nothing
    - control/v1 A1 reads transport metadata from the SDK request (`Extra.Header`,
      `Extra.TokenInfo` and `Params.Meta`); the raw `*http.Request` is not exposed by
      go-sdk v1.0.0, and the protocol version set can only narrow the SDK negotiation table
    - transport/v1: `NewToolHandler` reports every decode/endpoint/encode failure through
      `control.EncodeToolError`, so a configured `ToolErrorEncoder` replaces the SDK built-in
      error frame without changing the handler shape; the encoder result owns
      `IsError`/`Content`/`Meta` and never sets `structuredContent`, while a nil result (or no
      encoder) keeps the default frame unchanged
    - method_register/v1: `MethodRegistration` gains `MethodMetadata`
      (`Disabled`/`Group`/`Labels`/`Visibility`) and `WithMetadata`; `MethodFilter` and
      `ApplyFilters` prune declarations before registration with nil filters ignored and
      declaration order preserved; `Disabled` is a pure marker and requires a filter to take
      effect (C9)
    - server/mcp.go: `MCPServerConfig` gains `RequestCtxEnrichers`, `ToolErrorEncoder`,
      `ResultMetaEnhancers`, `MethodFilters`, `ExtraRoutes`, `HTTPTimeouts` and
      `ReceiveMiddlewares`; `MCPServingInfo` gains `Instructions` and `ProtocolVersions`; the
      control middleware mounts inside business receiving middlewares (auth first, then context
      enrichment, observing the final encoded/enhanced result), business extra routes register
      after framework-owned routes, and `HTTPTimeouts` map to the read/write/idle/read-header
      `net/http` server fields (B5/B6/B7)
    - options: add `--mcp.instructions`, `--mcp.protocol-versions` and
      `--server.http-{read,write,idle,read-header}-timeout` flags through the existing options
      chain; zero values keep the previous behavior and existing YAML keys and flags keep
      working
    - `bd29b88` documents control/v1 (execution order, `_meta` merge rules and protocol version
      guard) in the zh-CN framework guide, updates the server guide and flag reference, and
      registers the new capabilities in the libs index and root README
    - unit tests cover the middleware semantics (enricher ordering, error frame replacement,
      `_meta` merge rules, protocol version rejection, metadata copying and filter
      combinations), and end-to-end integration tests cover A1/A2/A3, extra routes, initialize
      options, method filters, zero-config compatibility and HTTP timeouts

All changes are additive and no JSON-RPC frame changes when the extensions are unused, so
upgrading from v1.0.16 requires no migration. Stability: **Stable** for every extension point
(interface shapes are frozen).

[v1.0.17]: https://github.com/ClessLi/component-base/compare/v1.0.16...v1.0.17
