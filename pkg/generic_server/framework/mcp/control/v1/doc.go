// Package v1 provides control-flow hosting utilities for MCP servers.
//
// It hosts the cross-cutting request/response assembly that business layers
// must not own: per-call context enrichment (HTTP headers, bearer token and
// protocol _meta to context), pluggable tool error encoding, successful result
// _meta enhancement, the initialize protocol version guard and, when
// configured, MCP 2025-11-25 URL mode elicitation secondary authentication.
// The extensions are mounted as a single SDK receiving middleware, so the
// five-layer pipeline keeps zero handler interception and zero handler
// wrapping: transport adapters only call EncodeToolError on pipeline errors.
//
// URL authentication keeps business endpoints SDK-free: they return
// NewURLAuthRequirement(...) and read the verified grant through
// URLAuthGrantFromContext. The middleware owns session binding, URL delivery
// (server-initiated elicitation/create with mode "url" or the JSON-RPC -32042
// error-retry flow), callback handling, polling, retries and error mapping
// through URLAuthCoordinator and a private SDK adapter. A nil Config.URLAuth
// preserves the legacy behavior byte-for-byte: no coordinator, no callback
// route, no elicitation and URLAuthRequirement is treated as an ordinary
// error.
//
// Successful results run A3 exactly once. Intermediate URL authentication
// frames are never enriched; A2 skips the authentication signal so the
// control flow can translate it, and subsequent failures are rendered through
// A2 (or the SDK built-in tool error frame when no encoder is configured).
package v1
