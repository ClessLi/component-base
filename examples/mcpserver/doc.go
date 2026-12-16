// Copyright 2024 ClessLi. All rights reserved.
// Use of this source code is governed by a MIT style
// license that can be found in the LICENSE file.

// Package mcpserver demonstrates how to build a self-contained MCP server on
// top of component-base's generic MCP server (pkg/generic_server/server) and
// the five-layer MCP framework (pkg/generic_server/framework/mcp). The
// structure mirrors the grpcserver example; the official MCP Go SDK
// (github.com/modelcontextprotocol/go-sdk/mcp) owns the JSON-RPC handling,
// initialize handshake, capability negotiation and sessions over the
// Streamable HTTP transport.
//
// Five-layer architecture (based on go-kit):
//
//	Transport layer  transport.go / decoder.go / encoder.go              -- SDK method handlers, codecs
//	Endpoint layer   endpoint.go                                         -- Endpoint[DomainReq, DomainResp]
//	Middleware layer middleware.go                                       -- Middlewares[ServiceFactory]
//	Service layer    service.go                                          -- ServiceFactory / DemoService
//	Store layer      store.go                                            -- StoreFactory / DemoStore (in-memory)
//
// Assembly and lifecycle:
//
//	Options -> CreateConfigFromOptions -> MCPServerConfig
//	        -> NewServer(ctx, cfg): cfg.Complete().NewMCPServer(ctx, hooks)
//	        -> GenericMCPServer -> PrepareRun() -> Run()
//
// bizHooks implements MCPServerBizHooks[Factory, DemoEndpoints, ServiceFactory, StoreFactory];
// each method only delegates to its own layer constructor. The call order is
// InitStore -> InitService -> RegisteredMiddlewares -> InitEndpoints ->
// InitTransport -> MethodRegistrations -> Startup -> Shutdown, with all five
// layers initialized under the generic server's control. MethodRegistrations
// receives the initialized transport layer and delegates to register.go's
// NewMethodRegistrations, which declares method name + definition + handler.
// The registration control flow (duplicate detection, mounting order) is
// owned by the framework's mcpregisterv1.GenerateMethodRegisters; capability
// advertisement (tools/resources/prompts) is derived by the SDK from the
// mounted method set.
//
// The demo covers three MCP capability shapes:
//   - echo tool (tools/call): the SDK unmarshals arguments into EchoRequest and
//     derives input/output schemas from the wire structs; the handler runs the
//     decode -> endpoint -> encode pipeline and returns structured output.
//   - greeting resource (resources/read): the decoder maps the resource URI to
//     a storage key and the encoder packs the payload into resource contents.
//   - secure_echo tool (tools/call with URL elicitation secondary auth): the
//     service returns URLAuthRequirement until a verified grant is present in
//     the call context; control/v1 drives the 2025-11-25 URL mode elicitation
//     (or -32042 error-retry) flow, the in-memory provider in urlauth.go serves
//     the /demo/auth page through ExtraRoutes and exchanges a one-time code on
//     the framework callback route /mcp/auth/callback.
//
// Wire types are SDK types at the transport boundary (mirroring the gRPC
// example's use of pb types); domain types stay SDK-free.
//
// # Reusing this example in a business project
//
//  1. Copy this directory and rename the package; no code generation is needed
//     (the SDK derives tool schemas from the wire structs' json tags).
//  2. Replace the business implementations layer by layer (keep each layer's
//     Factory/interface contracts and file layout):
//     store.go      replace the in-memory impl with real storage (MySQL/Redis, etc.);
//     service.go    replace with business service logic;
//     middleware.go add/remove named middlewares as needed (keys match Options.Middlewares);
//     endpoint.go / decoder.go / encoder.go / transport.go
//     one endpoint/codec/handler set per tool/resource/prompt;
//     register.go   declare NewToolRegistration / NewResourceRegistration /
//     NewPromptRegistration per method (name + definition + handler).
//  3. Keep unchanged: the hooks.go delegation pattern (each Init only calls its
//     own layer constructor, no cross-layer assembly) and server.go's
//     Options -> Config -> NewServer assembly chain. The registration control
//     flow is owned by the framework's mcpregisterv1.GenerateMethodRegisters
//     (duplicate names panic); business code must never touch capabilities or
//     sessions by hand.
//  4. Naming conventions: each layer entry point is XxxFactory; registration
//     names must match the tool name / resource URI / prompt name carried by
//     the definition, and must be unique across the method set.
//
// # Running the server
//
//	func main() {
//	    if err := mcpserver.Run(mcpserver.NewOptions()); err != nil {
//	        log.Fatal(err)
//	    }
//	}
//
// It listens on 127.0.0.1:8082 (insecure) by default and serves MCP at the
// single Streamable HTTP endpoint /mcp (POST/GET/DELETE), plus the /healthz
// and /version side routes. Scalar Streamable HTTP handler options (stateless,
// JSON response, idle session timeout, localhost protection opt-out) are set
// through MCPServingOptions.StreamableHTTP; the example configures only
// SessionTimeout, keeping the SDK DNS rebinding and cross-origin protections
// enabled. URL authentication is enabled by default in the options (auto
// mode), adding the /demo/auth demo login page and the framework callback
// route /mcp/auth/callback. See mcpserver_test.go for SDK client call examples
// (including the raw-HTTP protection checks) and urlauth_test.go for the
// end-to-end secure_echo flow.
//
// # Testing
//
//	go test ./examples/mcpserver/...
package mcpserver
