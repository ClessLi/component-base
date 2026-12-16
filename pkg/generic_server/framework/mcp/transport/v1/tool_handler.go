package v1

import (
	"context"

	"github.com/ClessLi/component-base/pkg/errors"
	mcpcontrolv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/control/v1"
	epv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/endpoint/v1"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// NewToolHandler adapts the five-layer pipeline to an SDK typed tool handler
// for tools/call. The SDK unmarshals and validates the call arguments into
// WireReq before invoking the returned handler; the decoder converts WireReq
// to the domain request, the endpoint processes it, and the encoder converts
// the domain response back to the wire output.
//
// The returned handler yields a nil CallToolResult so the SDK populates the
// result content from the structured output. Errors are returned as regular
// errors, which the SDK packs into a tool error result (IsError=true) instead
// of a protocol error, so the client LLM can observe and self-correct.
//
// Each pipeline error is additionally offered to the framework control-flow
// middleware via control.EncodeToolError: when a server-level ToolErrorEncoder
// is configured, its result replaces the SDK built-in error frame without
// changing this handler shape (zero business-side wrapping). The same call is
// how control/v1 recognizes a wrapped URLAuthRequirement returned by the
// endpoint, so URL mode elicitation authentication also needs no handler
// wrapping on the business side.
func NewToolHandler[WireReq, DomainReq, DomainResp, WireResp any](
	ep epv1.Endpoint[DomainReq, DomainResp],
	decoder Decoder[WireReq, DomainReq],
	encoder Encoder[DomainResp, WireResp],
) mcp.ToolHandlerFor[WireReq, WireResp] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in WireReq) (*mcp.CallToolResult, WireResp, error) {
		var zero WireResp

		domainReq, err := decoder(ctx, in)
		if err != nil {
			err = errors.Wrap(err, "failed to decode tool request")
			mcpcontrolv1.EncodeToolError(ctx, req, err)
			return nil, zero, err
		}

		domainResp, err := ep(ctx, domainReq)
		if err != nil {
			err = errors.Wrap(err, "tool endpoint failed")
			mcpcontrolv1.EncodeToolError(ctx, req, err)
			return nil, zero, err
		}

		out, err := encoder(ctx, domainResp)
		if err != nil {
			err = errors.Wrap(err, "failed to encode tool response")
			mcpcontrolv1.EncodeToolError(ctx, req, err)
			return nil, zero, err
		}

		return nil, out, nil
	}
}
