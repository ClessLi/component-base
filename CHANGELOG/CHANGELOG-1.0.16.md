<a name="v1.0.16"></a>

## [v1.0.16] - 2026-12-14

### Features

- **generic_server:** add the MCP (Model Context Protocol) server framework as the third protocol form alongside
  HTTP and gRPC, reusing the five-layer abstraction and lifecycle skeleton (162e913)
    - framework/mcp: `endpoint/v1` and `middleware/v1` contracts with signatures identical to their HTTP/gRPC
      counterparts; `transport/v1` adapters `NewToolHandler` / `NewResourceHandler` / `NewPromptHandler` wiring the
      decoder → endpoint → encoder pipeline onto the official go-sdk handler types; `method_register/v1`
      declarative tool/resource/prompt registrations with duplicate-name panic detection
    - Error semantics follow the MCP specification: tool endpoint failures surface as `IsError` tool results,
      while resource/prompt endpoint failures become JSON-RPC protocol errors (use `mcp.ResourceNotFoundError`
      for unknown URIs)
    - server/mcp.go: `GenericMCPServer` over Streamable HTTP built on `modelcontextprotocol/go-sdk` v1.0.0, with
      the fluent `cfg.Complete().NewMCPServer(ctx, hooks)` assembly chain, CAS state machine and idempotent
      `Close`; SDK-managed sessions with keepalive mapping (`SessionIdleTimeoutMinutes=0` disables keepalive);
      session-first shutdown on both the graceful and run-failure paths so standing SSE streams never block
      `http.Server.Shutdown`; one-time metrics collector registration so metrics survive server restarts;
      healthz-gated startup ping mirroring the gRPC server
    - options: add `MCPServingOptions` (`mcp.path` / `mcp.session-idle-timeout` / `mcp.server-name` /
      `mcp.server-version`) and `MCPServerRunOptions`; append the package-level generic
      `ApplyInsecureServingToMCPConfig` / `ApplySecureServingToMCPConfig` helpers to the shared serving options;
      `Complete` preserves an explicit zero `SessionIdleTimeoutMinutes` instead of overwriting it with the default
    - examples/mcpserver: five-layer reference example serving an `echo` tool and a `demo://greeting` resource,
      with end-to-end tests covering initialize/list/call, tool-error propagation and resource reads; adapter
      unit tests and a session-cleanup regression test for the run-failure path ship alongside
    - Dependencies (2610fbf): introduce `github.com/modelcontextprotocol/go-sdk` v1.0.0 as a direct dependency,
      pulling in indirect `jsonschema-go` v0.3.0 and `uritemplate/v3` v3.0.2; no existing dependency versions are
      upgraded
    - aed2326 also adds the zh-CN framework guide `generic_server_framework_mcp.md` and registers the MCP
      framework and mcpserver example in the server guide and libs/examples indexes

All changes are additive: the existing HTTP/gRPC servers, hooks and options are untouched, so upgrading from
v1.0.15 requires no migration.

[v1.0.16]: https://github.com/ClessLi/component-base/compare/v1.0.15...v1.0.16