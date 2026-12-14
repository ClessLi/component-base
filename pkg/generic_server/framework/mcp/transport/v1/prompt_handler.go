package v1

import (
	"context"

	"github.com/ClessLi/component-base/pkg/errors"
	epv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/endpoint/v1"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// NewPromptHandler adapts the five-layer pipeline to an SDK prompt handler
// for prompts/get. The wire request is the SDK *mcp.GetPromptRequest (carrying
// the prompt name and template arguments in Params); the decoder converts it
// to the domain request, the endpoint processes it, and the encoder builds the
// SDK *mcp.GetPromptResult (messages) from the domain response.
//
// Errors are returned as regular errors, which the SDK turns into JSON-RPC
// protocol errors.
func NewPromptHandler[DomainReq, DomainResp any](
	ep epv1.Endpoint[DomainReq, DomainResp],
	decoder Decoder[*mcp.GetPromptRequest, DomainReq],
	encoder Encoder[DomainResp, *mcp.GetPromptResult],
) mcp.PromptHandler {
	return func(ctx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		domainReq, err := decoder(ctx, req)
		if err != nil {
			return nil, errors.Wrap(err, "failed to decode prompt request")
		}

		domainResp, err := ep(ctx, domainReq)
		if err != nil {
			return nil, errors.Wrap(err, "prompt endpoint failed")
		}

		out, err := encoder(ctx, domainResp)
		if err != nil {
			return nil, errors.Wrap(err, "failed to encode prompt result")
		}

		return out, nil
	}
}