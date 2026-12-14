package v1

import (
	"context"
	"fmt"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MCP method names intercepted by the control-flow middleware. The SDK keeps
// its method table private, so the two names are duplicated here.
const (
	methodToolsCall  = "tools/call"
	methodInitialize = "initialize"
)

// RequestCtxEnricher enriches the per-call context before a tools/call request
// is dispatched to the five-layer pipeline. Enrichers run in registration
// order; the returned context is passed to the decoder, endpoint and encoder.
//
// Transport metadata is exposed through the request: HTTP headers and bearer
// token info live in req.Extra, and the protocol _meta lives in
// req.Params.Meta. The raw *http.Request is not available with SDK v1.0.0.
type RequestCtxEnricher func(ctx context.Context, req *mcp.CallToolRequest) (context.Context, error)

// ToolErrorEncoder renders a tools/call pipeline error into a CallToolResult.
// The framework replaces the SDK built-in error frame with the returned result,
// so IsError/Content/Meta semantics stay owned by the encoder. A nil result
// falls back to the SDK built-in frame (IsError=true with the error text as
// content), which is the behavior when no encoder is configured.
type ToolErrorEncoder func(ctx context.Context, req *mcp.CallToolRequest, err error) *mcp.CallToolResult

// ResultMetaEnhancer appends cross-cutting keys to a successful tools/call
// result. Enhancers only run when IsError is false. When an enhancer returns a
// different instance, only its Meta keys are merged into the canonical result
// (last write wins); Content and StructuredContent are never replaced, so the
// serialized main fields stay unchanged.
type ResultMetaEnhancer func(ctx context.Context, req *mcp.CallToolRequest, res *mcp.CallToolResult) *mcp.CallToolResult

// Config carries the control-flow extensions mounted on one MCP server. All
// fields are optional: a zero Config preserves the legacy behavior.
type Config struct {
	// RequestCtxEnrichers run in order before tools/call dispatch.
	RequestCtxEnrichers []RequestCtxEnricher

	// ToolErrorEncoder replaces the SDK built-in tool error frame.
	ToolErrorEncoder ToolErrorEncoder

	// ResultMetaEnhancers run in order on successful tool results.
	ResultMetaEnhancers []ResultMetaEnhancer

	// ProtocolVersions narrows the accepted initialize protocol versions. An
	// empty set accepts every version supported by the SDK; the set can only
	// narrow the SDK negotiation table, never widen it.
	ProtocolVersions []string
}

// Empty reports whether no extension is configured.
func (c *Config) Empty() bool {
	if c == nil {
		return true
	}
	return len(c.RequestCtxEnrichers) == 0 &&
		c.ToolErrorEncoder == nil &&
		len(c.ResultMetaEnhancers) == 0 &&
		len(c.ProtocolVersions) == 0
}

// callState is the per-request state injected by the receiving middleware. The
// transport adapter stores the encoded tool error result here so the middleware
// can replace the SDK built-in error frame after the handler chain returns.
type callState struct {
	config          *Config
	toolErrorResult *mcp.CallToolResult
}

type callStateKey struct{}

// stateFromContext returns the per-request state, or nil when the control-flow
// middleware is not mounted.
func stateFromContext(ctx context.Context) *callState {
	state, _ := ctx.Value(callStateKey{}).(*callState)
	return state
}

// EncodeToolError runs the configured ToolErrorEncoder and stashes its result
// for the control-flow middleware. The transport tool adapter calls it on every
// pipeline error; it is a no-op when no encoder is configured.
func EncodeToolError(ctx context.Context, req *mcp.CallToolRequest, err error) {
	state := stateFromContext(ctx)
	if state == nil || state.config == nil || state.config.ToolErrorEncoder == nil {
		return
	}
	if result := state.config.ToolErrorEncoder(ctx, req, err); result != nil {
		state.toolErrorResult = result
	}
}

// NewReceivingMiddleware builds the SDK receiving middleware owning the
// control-flow extensions: context enrichment (A1), tool error encoding (A2),
// successful result _meta enhancement (A3) and the initialize protocol version
// guard. Only tools/call and initialize are intercepted; every other method
// passes through untouched.
func NewReceivingMiddleware(config *Config) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if config.Empty() {
				return next(ctx, method, req)
			}

			switch method {
			case methodInitialize:
				if err := checkProtocolVersion(config, req); err != nil {
					return nil, err
				}
				return next(ctx, method, req)
			case methodToolsCall:
			default:
				return next(ctx, method, req)
			}

			callReq, ok := req.(*mcp.CallToolRequest)
			if !ok {
				return next(ctx, method, req)
			}

			state := &callState{config: config}
			ctx = context.WithValue(ctx, callStateKey{}, state)

			for _, enrich := range config.RequestCtxEnrichers {
				enriched, err := enrich(ctx, callReq)
				if err != nil {
					return nil, fmt.Errorf("mcp request context enricher failed: %w", err)
				}
				ctx = enriched
			}

			result, err := next(ctx, method, req)
			if err != nil {
				return nil, err
			}
			if state.toolErrorResult != nil {
				return state.toolErrorResult, nil
			}

			callResult, ok := result.(*mcp.CallToolResult)
			if !ok || callResult == nil || callResult.IsError {
				return result, nil
			}
			for _, enhance := range config.ResultMetaEnhancers {
				callResult = mergeMeta(callResult, enhance(ctx, callReq, callResult))
			}
			return callResult, nil
		}
	}
}

// checkProtocolVersion rejects initialize requests whose protocol version is
// outside the configured set. The SDK owns the negotiation table, so the set
// can only narrow the accepted versions, never widen them.
func checkProtocolVersion(config *Config, req mcp.Request) error {
	if len(config.ProtocolVersions) == 0 {
		return nil
	}
	params, ok := req.GetParams().(*mcp.InitializeParams)
	if !ok || params == nil {
		return nil
	}
	if slices.Contains(config.ProtocolVersions, params.ProtocolVersion) {
		return nil
	}
	return fmt.Errorf("unsupported MCP protocol version %q (supported: %v)",
		params.ProtocolVersion, config.ProtocolVersions)
}

// mergeMeta merges the enhancer output into the canonical result. A nil or
// same-instance return keeps the canonical result (in-place mutation already
// applied); a different instance contributes only its Meta keys, last write
// wins, so Content and StructuredContent are never replaced.
func mergeMeta(current, enhanced *mcp.CallToolResult) *mcp.CallToolResult {
	if enhanced == nil || enhanced == current {
		return current
	}
	if len(enhanced.Meta) == 0 {
		return current
	}
	if current.Meta == nil {
		current.Meta = make(mcp.Meta, len(enhanced.Meta))
	}
	for key, value := range enhanced.Meta {
		current.Meta[key] = value
	}
	return current
}
