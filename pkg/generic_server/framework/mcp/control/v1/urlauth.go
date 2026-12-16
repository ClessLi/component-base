package v1

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"
)

const (
	// defaultURLAuthMessage is used when a requirement carries no message.
	defaultURLAuthMessage = "Authentication required."

	// urlAuthMinRetryProtocolVersion is the first MCP protocol version that
	// defines the -32042 URL elicitation required error.
	urlAuthMinRetryProtocolVersion = "2025-11-25"
)

// Sentinel errors returned by the URL authentication coordinator. Control-flow
// error mapping relies on errors.Is so business hooks keep surfacing distinct
// failure categories to ToolErrorEncoder.
var (
	ErrURLAuthDeclined     = errors.New("URL authentication declined")
	ErrURLAuthCancelled    = errors.New("URL authentication cancelled")
	ErrURLAuthTimeout      = errors.New("URL authentication timed out")
	ErrURLAuthExpired      = errors.New("URL authentication expired")
	ErrURLAuthClosed       = errors.New("URL authentication closed")
	ErrURLAuthFailed       = errors.New("URL authentication failed")
	ErrURLAuthPendingLimit = errors.New("too many pending URL authentication requests")
	ErrURLAuthAttempts     = errors.New("URL authentication attempts exceeded")
)

// URLAuthRequirement is the business contract returned by tool endpoints to
// signal that the caller must complete an out-of-band URL authentication flow
// before the call can proceed. Business layers stop at returning an error:
// SDK types, sessions, URLs, waits and retries stay owned by control/v1.
type URLAuthRequirement struct {
	// Scope identifies the authorization scope granted by the flow.
	Scope string

	// Message is the human-readable prompt shown to the user.
	Message string

	// Metadata carries optional non-secret application context.
	Metadata map[string]string
}

// Error implements error.
func (e *URLAuthRequirement) Error() string {
	if e == nil {
		return defaultURLAuthMessage
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Scope != "" {
		return "URL authentication required for scope " + e.Scope
	}
	return defaultURLAuthMessage
}

// NewURLAuthRequirement builds the error a business endpoint returns when URL
// authentication is required for scope.
func NewURLAuthRequirement(scope, message string) error {
	return &URLAuthRequirement{Scope: scope, Message: message}
}

// URLAuthGrant is the verified authorization result produced by the
// application's Complete/Poll hooks and attached to the retried tool context.
type URLAuthGrant struct {
	Subject   string
	Scopes    []string
	ExpiresAt time.Time
	Claims    map[string]any
}

type urlAuthGrantContextKey struct{}

// withURLAuthGrant attaches the grant to the tool context.
func withURLAuthGrant(ctx context.Context, grant *URLAuthGrant) context.Context {
	return context.WithValue(ctx, urlAuthGrantContextKey{}, grant)
}

// URLAuthGrantFromContext returns the verified grant attached by ApplyGrant.
// Business endpoints only depend on this accessor, never on SDK details.
func URLAuthGrantFromContext(ctx context.Context) (*URLAuthGrant, bool) {
	if ctx == nil {
		return nil, false
	}
	grant, ok := ctx.Value(urlAuthGrantContextKey{}).(*URLAuthGrant)
	return grant, ok && grant != nil
}

// URLAuthMode selects how the framework presents the URL authentication flow.
type URLAuthMode string

const (
	// URLAuthModeAuto prefers the server-initiated elicitation request when
	// the client advertises URL elicitation support, falls back to the
	// -32042 error-retry flow when the negotiated protocol supports it, and
	// degrades to an ordinary tool error otherwise.
	URLAuthModeAuto URLAuthMode = "auto"

	// URLAuthModeServerRequest sends elicitation/create with mode "url" over
	// the active MCP session and waits for the browser callback or polling.
	URLAuthModeServerRequest URLAuthMode = "server-request"

	// URLAuthModeErrorRetry returns JSON-RPC error -32042 with the URL
	// elicitation descriptors and relies on the client retrying tools/call
	// after the out-of-band flow completes.
	URLAuthModeErrorRetry URLAuthMode = "error-retry"
)

func (m URLAuthMode) valid() bool {
	return m == URLAuthModeAuto || m == URLAuthModeServerRequest || m == URLAuthModeErrorRetry
}

// URLAuthDescriptor is the SDK-free description of one URL elicitation used to
// build the -32042 error data.
type URLAuthDescriptor struct {
	ElicitationID string
	Scope         string
	Message       string
	URL           string
	Metadata      map[string]string
}

// URLAuthTransaction is the framework-owned state associated with one URL
// authentication flow. Application hooks receive a snapshot of it and must not
// retain or mutate it.
type URLAuthTransaction struct {
	ElicitationID string
	SessionID     string
	Scope         string
	State         string
	CallbackURL   string
	Description   string
	Metadata      map[string]string
	ExpiresAt     time.Time
	URL           string
}

// URLAuthCallback carries the callback request data handed to Complete without
// exposing transport-specific request objects to application hooks.
type URLAuthCallback struct {
	Query  url.Values
	Header http.Header
}
