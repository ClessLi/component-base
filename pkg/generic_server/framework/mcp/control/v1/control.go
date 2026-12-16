package v1

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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
// req.Params.Meta. The SDK does not expose the raw *http.Request.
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

	// URLAuth enables URL mode elicitation secondary authentication for
	// tools/call. Nil preserves the legacy behavior byte-for-byte.
	URLAuth *URLAuthConfig
}

// Empty reports whether no extension is configured.
func (c *Config) Empty() bool {
	if c == nil {
		return true
	}
	return len(c.RequestCtxEnrichers) == 0 &&
		c.ToolErrorEncoder == nil &&
		len(c.ResultMetaEnhancers) == 0 &&
		len(c.ProtocolVersions) == 0 &&
		c.URLAuth == nil
}

// callState is the per-request state injected by the receiving middleware. The
// transport adapter stores the encoded tool error result here so the middleware
// can replace the SDK built-in error frame after the handler chain returns.
type callState struct {
	config             *Config
	toolErrorResult    *mcp.CallToolResult
	urlAuthRequirement *URLAuthRequirement
	urlAuthAttempts    int
	urlAuthGrant       *URLAuthGrant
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
	if state == nil || state.config == nil {
		return
	}
	if state.config.URLAuth != nil {
		var requirement *URLAuthRequirement
		if errors.As(err, &requirement) && requirement != nil {
			state.urlAuthRequirement = cloneURLAuthRequirement(requirement)
			return
		}
	}
	if state.config.ToolErrorEncoder == nil {
		return
	}
	if result := state.config.ToolErrorEncoder(ctx, req, err); result != nil {
		state.toolErrorResult = result
	}
}

func cloneURLAuthRequirement(requirement *URLAuthRequirement) *URLAuthRequirement {
	if requirement == nil {
		return nil
	}
	out := *requirement
	out.Metadata = cloneStringMap(requirement.Metadata)
	return &out
}

// MiddlewareOption configures optional control-flow middleware collaborators.
type MiddlewareOption func(*middlewareOptions)

type middlewareOptions struct {
	coordinator *URLAuthCoordinator
	adapter     sdkElicitationAdapter
}

// WithURLAuthCoordinator attaches the coordinator owning URL authentication
// transactions for the current server run cycle.
func WithURLAuthCoordinator(coordinator *URLAuthCoordinator) MiddlewareOption {
	return func(opts *middlewareOptions) {
		opts.coordinator = coordinator
	}
}

// withElicitationAdapter overrides the SDK elicitation adapter. Tests use it to
// exercise the control flow without a real MCP session.
func withElicitationAdapter(adapter sdkElicitationAdapter) MiddlewareOption {
	return func(opts *middlewareOptions) {
		opts.adapter = adapter
	}
}

// NewReceivingMiddleware builds the SDK receiving middleware owning the
// control-flow extensions: context enrichment (A1), tool error encoding (A2),
// successful result _meta enhancement (A3), the initialize protocol version
// guard and, when configured, URL mode elicitation secondary authentication.
// Only tools/call and initialize are intercepted; every other method passes
// through untouched.
func NewReceivingMiddleware(config *Config, opts ...MiddlewareOption) mcp.Middleware {
	options := middlewareOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(&options)
		}
	}
	if options.adapter == nil {
		options.adapter = newSDKElicitationAdapter()
	}

	var configErr error
	if config != nil && config.URLAuth != nil && options.coordinator == nil {
		configErr = errors.New("mcp control: URLAuth is configured without a URLAuthCoordinator")
	}

	var urlAuth *urlAuthMiddleware
	if configErr == nil && config != nil && config.URLAuth != nil {
		urlAuth = &urlAuthMiddleware{
			config:      config,
			cfg:         options.coordinator.Config(),
			coordinator: options.coordinator,
			adapter:     options.adapter,
		}
	}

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

			if configErr != nil {
				return nil, configErr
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

			if urlAuth == nil {
				result, err := next(ctx, method, req)
				if err != nil {
					return nil, err
				}
				if state.toolErrorResult != nil {
					return state.toolErrorResult, nil
				}
				return applyResultMeta(ctx, config, callReq, result), nil
			}

			return urlAuth.handleToolCall(ctx, method, req, callReq, state, next)
		}
	}
}

func applyResultMeta(ctx context.Context, config *Config, callReq *mcp.CallToolRequest, result mcp.Result) mcp.Result {
	callResult, ok := result.(*mcp.CallToolResult)
	if !ok || callResult == nil || callResult.IsError {
		return result
	}
	for _, enhance := range config.ResultMetaEnhancers {
		callResult = mergeMeta(callResult, enhance(ctx, callReq, callResult))
	}
	return callResult
}

type urlAuthMiddleware struct {
	config      *Config
	cfg         URLAuthConfig
	coordinator *URLAuthCoordinator
	adapter     sdkElicitationAdapter
}

func (m *urlAuthMiddleware) handleToolCall(
	ctx context.Context,
	method string,
	req mcp.Request,
	callReq *mcp.CallToolRequest,
	state *callState,
	next mcp.MethodHandler,
) (mcp.Result, error) {
	maxAttempts := m.cfg.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 1
	}
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		state.toolErrorResult = nil
		state.urlAuthRequirement = nil
		state.urlAuthAttempts = attempt

		result, err := next(ctx, method, req)
		if err != nil {
			return nil, err
		}

		if requirement := state.urlAuthRequirement; requirement != nil {
			state.urlAuthRequirement = nil
			nextCtx, retry, encoded, protocolErr := m.handleRequirement(ctx, req, callReq, state, requirement, attempt)
			if protocolErr != nil {
				return nil, protocolErr
			}
			if retry {
				ctx = nextCtx
				continue
			}
			return encoded, nil
		}
		if state.toolErrorResult != nil {
			return state.toolErrorResult, nil
		}
		return applyResultMeta(ctx, m.config, callReq, result), nil
	}
	return m.encodeFailure(ctx, callReq, fmt.Errorf("%w: maximum attempts (%d) reached", ErrURLAuthAttempts, maxAttempts)), nil
}

func (m *urlAuthMiddleware) handleRequirement(
	ctx context.Context,
	req mcp.Request,
	callReq *mcp.CallToolRequest,
	state *callState,
	requirement *URLAuthRequirement,
	attempt int,
) (context.Context, bool, *mcp.CallToolResult, error) {
	if attempt >= m.cfg.MaxAttempts {
		return ctx, false, m.encodeFailure(ctx, callReq,
			fmt.Errorf("%w: maximum attempts (%d) reached", ErrURLAuthAttempts, m.cfg.MaxAttempts)), nil
	}
	sessionID, ok := m.adapter.SessionID(req)
	if !ok || sessionID == "" {
		return ctx, false, m.encodeFailure(ctx, callReq,
			fmt.Errorf("%w: tools/call requires an MCP session", ErrURLAuthFailed)), nil
	}
	if grant, elicitationID, ok := m.coordinator.grantFor(sessionID, requirement.Scope); ok {
		return m.applyGrant(ctx, req, callReq, state, grant, elicitationID)
	}

	mode, supported := resolveURLAuthDelivery(
		m.cfg.Mode,
		m.adapter.SupportsURLElicitation(req),
		m.adapter.NegotiatedProtocolVersion(req),
	)
	if !supported {
		return ctx, false, m.encodeFailure(ctx, callReq,
			fmt.Errorf("%w: %w", ErrURLAuthFailed, requirement)), nil
	}

	fingerprint := urlAuthFingerprint(callReq)
	tx, err := m.coordinator.challenge(ctx, sessionID, requirement, fingerprint)
	if err != nil {
		return ctx, false, m.encodeFailure(ctx, callReq, err), nil
	}

	if grant, elicitationID, ok := m.coordinator.grantFor(sessionID, requirement.Scope); ok {
		if elicitationID != tx.ElicitationID {
			m.coordinator.abort(tx, urlAuthTxFailed, ErrURLAuthExpired)
		}
		return m.applyGrant(ctx, req, callReq, state, grant, elicitationID)
	}

	switch mode {
	case URLAuthModeErrorRetry:
		descriptor := URLAuthDescriptor{
			ElicitationID: tx.ElicitationID,
			Scope:         tx.Scope,
			Message:       tx.Description,
			URL:           tx.URL,
			Metadata:      cloneStringMap(tx.Metadata),
		}
		if err := m.adapter.URLElicitationRequired([]URLAuthDescriptor{descriptor}); err != nil {
			return ctx, false, nil, err
		}
		return ctx, false, nil, errors.New("mcp control: URLElicitationRequired returned nil")
	case URLAuthModeServerRequest:
		return m.handleServerRequest(ctx, req, callReq, state, tx)
	default:
		return ctx, false, m.encodeFailure(ctx, callReq,
			fmt.Errorf("%w: unsupported URL authentication mode %q", ErrURLAuthFailed, mode)), nil
	}
}

func (m *urlAuthMiddleware) handleServerRequest(
	ctx context.Context,
	req mcp.Request,
	callReq *mcp.CallToolRequest,
	state *callState,
	tx URLAuthTransaction,
) (context.Context, bool, *mcp.CallToolResult, error) {
	if m.coordinator.claimElicitation(tx.ElicitationID) {
		action, err := m.adapter.ElicitURL(ctx, req, tx)
		if err != nil {
			wrapped := fmt.Errorf("%w: %v", ErrURLAuthFailed, err)
			m.coordinator.abort(tx, urlAuthTxFailed, wrapped)
			return ctx, false, m.encodeFailure(ctx, callReq, wrapped), nil
		}
		switch action {
		case elicitationAccept:
			m.coordinator.markAwaiting(tx.ElicitationID)
		case elicitationDecline:
			m.coordinator.abort(tx, urlAuthTxDeclined, ErrURLAuthDeclined)
			return ctx, false, m.encodeFailure(ctx, callReq, ErrURLAuthDeclined), nil
		case elicitationCancel:
			m.coordinator.abort(tx, urlAuthTxCancelled, ErrURLAuthCancelled)
			return ctx, false, m.encodeFailure(ctx, callReq, ErrURLAuthCancelled), nil
		default:
			wrapped := fmt.Errorf("%w: unexpected elicitation action %q", ErrURLAuthFailed, action)
			m.coordinator.abort(tx, urlAuthTxFailed, wrapped)
			return ctx, false, m.encodeFailure(ctx, callReq, wrapped), nil
		}
	}

	grant, err := m.coordinator.await(ctx, tx)
	if err != nil {
		m.coordinator.abort(tx, urlAuthTxFailed, err)
		return ctx, false, m.encodeFailure(ctx, callReq, err), nil
	}
	if grant == nil {
		err := fmt.Errorf("%w: URL authentication completed without a grant", ErrURLAuthFailed)
		m.coordinator.abort(tx, urlAuthTxFailed, err)
		return ctx, false, m.encodeFailure(ctx, callReq, err), nil
	}
	return m.applyGrant(ctx, req, callReq, state, grant, tx.ElicitationID)
}

func (m *urlAuthMiddleware) applyGrant(
	ctx context.Context,
	req mcp.Request,
	callReq *mcp.CallToolRequest,
	state *callState,
	grant *URLAuthGrant,
	elicitationID string,
) (context.Context, bool, *mcp.CallToolResult, error) {
	if elicitationID != "" && m.coordinator.claimCompletion(elicitationID) {
		_ = m.adapter.NotifyElicitationComplete(ctx, req, elicitationID)
	}
	applyGrant := m.cfg.ApplyGrant
	if applyGrant == nil {
		applyGrant = defaultURLAuthApplyGrant
	}
	nextCtx, err := applyGrant(ctx, callReq, grant)
	if err != nil {
		wrapped := fmt.Errorf("%w: apply grant failed: %v", ErrURLAuthFailed, err)
		return ctx, false, m.encodeFailure(ctx, callReq, wrapped), nil
	}
	if nextCtx == nil {
		nextCtx = ctx
	}
	if stateFromContext(nextCtx) != state {
		nextCtx = context.WithValue(nextCtx, callStateKey{}, state)
	}
	state.urlAuthGrant = grant
	return nextCtx, true, nil, nil
}

func (m *urlAuthMiddleware) encodeFailure(ctx context.Context, callReq *mcp.CallToolRequest, err error) *mcp.CallToolResult {
	if m.config.ToolErrorEncoder != nil {
		if result := m.config.ToolErrorEncoder(ctx, callReq, err); result != nil {
			return result
		}
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
		IsError: true,
	}
}

func urlAuthFingerprint(req *mcp.CallToolRequest) string {
	name := ""
	args := ""
	if req != nil && req.Params != nil {
		name = req.Params.Name
		args = canonicalJSONArguments(req.Params.Arguments)
	}
	sum := sha256.Sum256([]byte(name + "\x00" + args))
	return hex.EncodeToString(sum[:])
}

func canonicalJSONArguments(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return string(trimmed)
	}
	canonical, err := json.Marshal(value)
	if err != nil {
		return string(trimmed)
	}
	return string(canonical)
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
