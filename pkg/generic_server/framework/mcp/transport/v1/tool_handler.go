package v1

import (
	"context"

	"github.com/ClessLi/component-base/pkg/errors"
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
func NewToolHandler[WireReq, DomainReq, DomainResp, WireResp any](
	ep epv1.Endpoint[DomainReq, DomainResp],
	decoder Decoder[WireReq, DomainReq],
	encoder Encoder[DomainResp, WireResp],
) mcp.ToolHandlerFor[WireReq, WireResp] {
	return func(ctx context.Context, _ *mcp.CallToolRequest, in WireReq) (*mcp.CallToolResult, WireResp, error) {
		var zero WireResp

		domainReq, err := decoder(ctx, in)
		if err != nil {
			return nil, zero, errors.Wrap(err, "failed to decode tool request")
		}

		domainResp, err := ep(ctx, domainReq)
		if err != nil {
			return nil, zero, errors.Wrap(err, "tool endpoint failed")
		}

		out, err := encoder(ctx, domainResp)
		if err != nil {
			return nil, zero, errors.Wrap(err, "failed to encode tool response")
		}

		return nil, out, nil
	}
}