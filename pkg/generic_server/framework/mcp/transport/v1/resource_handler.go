package v1

import (
	"context"

	"github.com/ClessLi/component-base/pkg/errors"
	epv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/endpoint/v1"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// NewResourceHandler adapts the five-layer pipeline to an SDK resource handler
// for resources/read. The wire request is the SDK *mcp.ReadResourceRequest
// (carrying the resource URI in Params); the decoder converts it to the domain
// request, the endpoint processes it, and the encoder builds the SDK
// *mcp.ReadResourceResult (contents) from the domain response.
//
// Errors are returned as regular errors, which the SDK turns into JSON-RPC
// protocol errors. Use mcp.ResourceNotFoundError in the decoder or endpoint
// when the requested URI does not exist.
func NewResourceHandler[DomainReq, DomainResp any](
	ep epv1.Endpoint[DomainReq, DomainResp],
	decoder Decoder[*mcp.ReadResourceRequest, DomainReq],
	encoder Encoder[DomainResp, *mcp.ReadResourceResult],
) mcp.ResourceHandler {
	return func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		domainReq, err := decoder(ctx, req)
		if err != nil {
			return nil, errors.Wrap(err, "failed to decode resource request")
		}

		domainResp, err := ep(ctx, domainReq)
		if err != nil {
			return nil, errors.Wrap(err, "resource endpoint failed")
		}

		out, err := encoder(ctx, domainResp)
		if err != nil {
			return nil, errors.Wrap(err, "failed to encode resource result")
		}

		return out, nil
	}
}