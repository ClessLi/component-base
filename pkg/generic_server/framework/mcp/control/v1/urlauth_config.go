package v1

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// URL authentication defaults.
const (
	DefaultURLAuthCallbackPath      = "/mcp/auth/callback"
	DefaultURLAuthWaitTimeout       = 5 * time.Minute
	DefaultURLAuthPollInterval      = 2 * time.Second
	DefaultURLAuthStateTTL          = 10 * time.Minute
	DefaultURLAuthMaxAttempts       = 2
	DefaultURLAuthMaxPendingPerSess = 4
	maxURLAuthURLLength             = 2048
)

// URLAuthConfig configures URL mode elicitation secondary authentication for
// tools/call. After a business endpoint returns *URLAuthRequirement the
// framework owns URL delivery, session binding, waiting, retrying and error
// mapping; the hooks below only build the provider URL and verify grants.
type URLAuthConfig struct {
	// Mode selects the delivery strategy. Empty defaults to "auto".
	Mode URLAuthMode

	// PublicBaseURL is the externally reachable absolute base URL used to
	// assemble the callback URL handed to BuildURL. Required when Complete is
	// configured.
	PublicBaseURL string

	// CallbackPath is the framework-owned callback route. Empty defaults to
	// MCPPath + "/auth/callback" (or "/mcp/auth/callback" in control/v1).
	CallbackPath string

	// WaitTimeout bounds how long a server-request call waits for completion.
	WaitTimeout time.Duration

	// PollInterval is the interval between provider Poll calls.
	PollInterval time.Duration

	// StateTTL bounds the lifetime of a transaction and its callback state.
	StateTTL time.Duration

	// MaxAttempts is the maximum number of tools/call pipeline attempts.
	MaxAttempts int

	// MaxPendingPerSession caps concurrent pending transactions per session.
	MaxPendingPerSession int

	// AllowInsecureLoopback permits http URLs for loopback hosts only. It is
	// intended for explicit local development configurations.
	AllowInsecureLoopback bool

	// AllowedHosts optionally restricts authentication URLs to this host list.
	AllowedHosts []string

	// BuildURL builds the provider authentication URL for the transaction.
	// Required. The transaction exposes State and CallbackURL so the provider
	// can bind the flow back to the framework callback route.
	BuildURL func(ctx context.Context, tx URLAuthTransaction) (string, error)

	// Complete verifies the callback on the server side and exchanges it for
	// a grant. At least one of Complete and Poll is required.
	Complete func(ctx context.Context, tx URLAuthTransaction, cb URLAuthCallback) (*URLAuthGrant, error)

	// Poll checks the provider for an out-of-band completion. The boolean
	// reports whether the flow completed. At least one of Complete and Poll is
	// required.
	Poll func(ctx context.Context, tx URLAuthTransaction) (*URLAuthGrant, bool, error)

	// ApplyGrant attaches the grant to the retried tool context. Nil defaults
	// to attaching it for URLAuthGrantFromContext.
	ApplyGrant func(ctx context.Context, req *mcp.CallToolRequest, grant *URLAuthGrant) (context.Context, error)

	// ValidateURL optionally adds provider-specific URL validation after the
	// framework default checks (https only, no userinfo, host allowlist).
	ValidateURL func(*url.URL) error
}

// normalizeURLAuthConfig applies defaults and validates the configuration. It
// returns a copy so the caller's struct is never mutated.
func normalizeURLAuthConfig(cfg *URLAuthConfig) (URLAuthConfig, error) {
	if cfg == nil {
		return URLAuthConfig{}, errors.New("mcp url auth config must not be nil")
	}
	out := *cfg
	out.AllowedHosts = append([]string(nil), cfg.AllowedHosts...)

	if out.Mode == "" {
		out.Mode = URLAuthModeAuto
	}
	if !out.Mode.valid() {
		return URLAuthConfig{}, fmt.Errorf("mcp url auth mode %q is invalid", out.Mode)
	}

	if out.CallbackPath == "" {
		out.CallbackPath = DefaultURLAuthCallbackPath
	}
	if err := validateURLAuthCallbackPath(out.CallbackPath); err != nil {
		return URLAuthConfig{}, err
	}

	if out.WaitTimeout == 0 {
		out.WaitTimeout = DefaultURLAuthWaitTimeout
	}
	if out.WaitTimeout < 0 {
		return URLAuthConfig{}, fmt.Errorf("mcp url auth wait timeout must be positive, got %s", out.WaitTimeout)
	}

	if out.PollInterval == 0 {
		out.PollInterval = DefaultURLAuthPollInterval
	}
	if out.PollInterval < 0 {
		return URLAuthConfig{}, fmt.Errorf("mcp url auth poll interval must be positive, got %s", out.PollInterval)
	}

	if out.StateTTL == 0 {
		out.StateTTL = DefaultURLAuthStateTTL
	}
	if out.StateTTL < 0 {
		return URLAuthConfig{}, fmt.Errorf("mcp url auth state TTL must be positive, got %s", out.StateTTL)
	}

	if out.MaxAttempts == 0 {
		out.MaxAttempts = DefaultURLAuthMaxAttempts
	}
	if out.MaxAttempts < 0 {
		return URLAuthConfig{}, fmt.Errorf("mcp url auth max attempts must be positive, got %d", out.MaxAttempts)
	}

	if out.MaxPendingPerSession == 0 {
		out.MaxPendingPerSession = DefaultURLAuthMaxPendingPerSess
	}
	if out.MaxPendingPerSession < 0 {
		return URLAuthConfig{}, fmt.Errorf("mcp url auth max pending per session must be positive, got %d", out.MaxPendingPerSession)
	}

	if out.BuildURL == nil {
		return URLAuthConfig{}, errors.New("mcp url auth BuildURL hook is required")
	}
	if out.Complete == nil && out.Poll == nil {
		return URLAuthConfig{}, errors.New("mcp url auth requires Complete or Poll hook")
	}

	if out.Complete != nil {
		if strings.TrimSpace(out.PublicBaseURL) == "" {
			return URLAuthConfig{}, errors.New("mcp url auth PublicBaseURL is required when Complete is configured")
		}
		base, err := validateURLAuthURL(out.PublicBaseURL, out.AllowInsecureLoopback, out.AllowedHosts)
		if err != nil {
			return URLAuthConfig{}, fmt.Errorf("mcp url auth PublicBaseURL is invalid: %w", err)
		}
		if base.RawQuery != "" || base.Fragment != "" {
			return URLAuthConfig{}, errors.New("mcp url auth PublicBaseURL must not contain a query or fragment")
		}
	}

	if out.ApplyGrant == nil {
		out.ApplyGrant = defaultURLAuthApplyGrant
	}

	return out, nil
}

func defaultURLAuthApplyGrant(ctx context.Context, _ *mcp.CallToolRequest, grant *URLAuthGrant) (context.Context, error) {
	if grant == nil {
		return ctx, nil
	}
	return withURLAuthGrant(ctx, grant), nil
}

func validateURLAuthCallbackPath(callbackPath string) error {
	if callbackPath == "" {
		return errors.New("mcp url auth callback path must not be empty")
	}
	if !strings.HasPrefix(callbackPath, "/") {
		return fmt.Errorf("mcp url auth callback path %q must start with '/'", callbackPath)
	}
	if callbackPath == "/" {
		return errors.New("mcp url auth callback path must not be '/'")
	}
	if strings.ContainsAny(callbackPath, "?#") {
		return fmt.Errorf("mcp url auth callback path %q must not contain a query or fragment", callbackPath)
	}
	if strings.ContainsFunc(callbackPath, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return fmt.Errorf("mcp url auth callback path %q must not contain control characters", callbackPath)
	}
	if path.Clean(callbackPath) != callbackPath {
		return fmt.Errorf("mcp url auth callback path %q must be a clean path", callbackPath)
	}
	return nil
}

// validateURLAuthURL applies the framework default URL safety checks.
func validateURLAuthURL(raw string, allowInsecureLoopback bool, allowedHosts []string) (*url.URL, error) {
	if raw == "" {
		return nil, errors.New("authentication URL is empty")
	}
	if len(raw) > maxURLAuthURLLength {
		return nil, fmt.Errorf("authentication URL length %d exceeds %d", len(raw), maxURLAuthURLLength)
	}
	if strings.ContainsFunc(raw, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return nil, errors.New("authentication URL contains control characters")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("authentication URL cannot be parsed: %w", err)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "https" && scheme != "http" {
		return nil, fmt.Errorf("authentication URL scheme %q is not allowed", parsed.Scheme)
	}
	if parsed.User != nil {
		return nil, errors.New("authentication URL must not contain userinfo")
	}
	host := parsed.Hostname()
	if parsed.Host == "" || host == "" {
		return nil, errors.New("authentication URL must include a host")
	}
	if scheme == "http" {
		if !allowInsecureLoopback || !isLoopbackHost(host) {
			return nil, errors.New("insecure http authentication URL is only allowed for loopback hosts when explicitly enabled")
		}
	}
	if len(allowedHosts) > 0 {
		normalized := strings.ToLower(host)
		allowed := false
		for _, entry := range allowedHosts {
			if strings.ToLower(strings.TrimSpace(entry)) == normalized {
				allowed = true
				break
			}
		}
		if !allowed {
			return nil, fmt.Errorf("authentication URL host %q is not in the allowed hosts list", host)
		}
	}
	return parsed, nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// validateURLAuthGrant checks provider output before it is cached and attached
// to the retried tool context.
func validateURLAuthGrant(tx URLAuthTransaction, grant *URLAuthGrant) (*URLAuthGrant, error) {
	if grant == nil {
		return nil, errors.New("authentication provider returned no grant")
	}
	out := *grant
	out.Scopes = append([]string(nil), grant.Scopes...)
	if len(out.Scopes) == 0 {
		if tx.Scope != "" {
			out.Scopes = []string{tx.Scope}
		}
	} else if tx.Scope != "" && !slices.Contains(out.Scopes, tx.Scope) {
		return nil, fmt.Errorf("grant scopes %v do not include required scope %q", out.Scopes, tx.Scope)
	}
	if !out.ExpiresAt.IsZero() && !time.Now().Before(out.ExpiresAt) {
		return nil, errors.New("authentication grant is already expired")
	}
	return &out, nil
}

// resolveURLAuthDelivery picks the delivery mode for the current client. It
// reports false when the client cannot use any configured mode and the
// framework should degrade to an ordinary tool error.
func resolveURLAuthDelivery(mode URLAuthMode, supportsURLElicitation bool, protocolVersion string) (URLAuthMode, bool) {
	switch mode {
	case URLAuthModeAuto:
		if supportsURLElicitation {
			return URLAuthModeServerRequest, true
		}
		if protocolVersionAtLeast(protocolVersion, urlAuthMinRetryProtocolVersion) {
			return URLAuthModeErrorRetry, true
		}
		return "", false
	case URLAuthModeServerRequest:
		if supportsURLElicitation {
			return URLAuthModeServerRequest, true
		}
		return "", false
	case URLAuthModeErrorRetry:
		if protocolVersionAtLeast(protocolVersion, urlAuthMinRetryProtocolVersion) {
			return URLAuthModeErrorRetry, true
		}
		return "", false
	default:
		return "", false
	}
}

// protocolVersionAtLeast compares ISO date style MCP protocol versions. The
// caller normalizes unknown versions to the SDK latest supported version.
func protocolVersionAtLeast(version, minimum string) bool {
	return version != "" && version >= minimum
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
