// Package v1 provides control-flow hosting utilities for MCP servers.
//
// It hosts the cross-cutting request/response assembly that business layers
// must not own: per-call context enrichment (HTTP headers, bearer token and
// protocol _meta to context), pluggable tool error encoding, successful result
// _meta enhancement and the initialize protocol version guard. The extensions
// are mounted as a single SDK receiving middleware, so the five-layer pipeline
// keeps zero handler interception and zero handler wrapping: transport
// adapters only call EncodeToolError on pipeline errors.
package v1
