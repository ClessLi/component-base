// Copyright 2024 ClessLi. All rights reserved.
// Use of this source code is governed by a MIT style
// license that can be found in the LICENSE file.

package mcpserver

import (
	mcptransportv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/transport/v1"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Factory is the transport-layer factory producing SDK method handlers that
// can be registered onto an mcp.Server. It mirrors bifrost's transport/v1.Factory.
// Adaptation point: add one method per tool/resource/prompt when the project grows.
type Factory interface {
	Echo() mcp.ToolHandlerFor[EchoRequest, EchoResponse]
	SecureEcho() mcp.ToolHandlerFor[EchoRequest, EchoResponse]
	Greeting() mcp.ResourceHandler
}

type transport struct {
	eps DemoEndpoints
}

// Compile-time check that transport satisfies the factory contract.
var _ Factory = (*transport)(nil)

// NewFactory creates the transport factory from the endpoint set. Unlike the
// gRPC example there is no extra injection (e.g. chunkSize): MCP handlers are
// plain decoder -> endpoint -> encoder pipelines.
func NewFactory(eps DemoEndpoints) Factory {
	return &transport{eps: eps}
}

// Echo adapts the echo endpoint to an SDK typed tool handler (tools/call).
func (t *transport) Echo() mcp.ToolHandlerFor[EchoRequest, EchoResponse] {
	return mcptransportv1.NewToolHandler[EchoRequest, string, string, EchoResponse](
		t.eps.Echo(),
		decodeEchoRequest,
		encodeEchoResponse,
	)
}

// SecureEcho adapts the protected echo endpoint to an SDK typed tool handler.
// Its authentication requirement is reported by the domain endpoint and handled
// by the framework control-flow middleware.
func (t *transport) SecureEcho() mcp.ToolHandlerFor[EchoRequest, EchoResponse] {
	return mcptransportv1.NewToolHandler[EchoRequest, string, string, EchoResponse](
		t.eps.SecureEcho(),
		decodeEchoRequest,
		encodeEchoResponse,
	)
}

// Greeting adapts the read endpoint to an SDK resource handler (resources/read).
func (t *transport) Greeting() mcp.ResourceHandler {
	return mcptransportv1.NewResourceHandler[string, []byte](
		t.eps.Read(),
		decodeReadResourceRequest,
		encodeReadResourceResult,
	)
}
