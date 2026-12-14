// Package v1 provides generic MCP transport layer utilities.
//
// It defines the Decoder and Encoder contracts with generic type constraints
// for building type-safe MCP method handlers on top of the official MCP Go SDK
// (github.com/modelcontextprotocol/go-sdk/mcp). The SDK owns the JSON-RPC 2.0
// wire handling, the initialize handshake, capability negotiation and session
// management over the Streamable HTTP transport; this package only adapts the
// five-layer pipeline (decoder -> endpoint -> encoder) to SDK handler shapes.
//
// Wire types are SDK types (e.g. the typed tool input/output structs), mirroring
// the gRPC framework's use of protobuf types at the transport boundary. Domain
// types stay SDK-free.
package v1