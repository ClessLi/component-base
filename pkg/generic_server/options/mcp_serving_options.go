package options

import (
	"net/url"
	"strings"
	"time"

	"github.com/ClessLi/component-base/pkg/errors"
	mcpcontrolv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/control/v1"
	"github.com/ClessLi/component-base/pkg/generic_server/server"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/pflag"
)

// MCPURLAuthOptions carries the scalar URL authentication configuration that
// can be loaded from config files or command-line flags. Provider hooks stay
// on the application-owned control URLAuthConfig.
type MCPURLAuthOptions struct {
	Mode          mcpcontrolv1.URLAuthMode `json:"mode"                    mapstructure:"mode"`
	PublicBaseURL string                   `json:"public-base-url"         mapstructure:"public-base-url"`
	CallbackPath  string                   `json:"callback-path"          mapstructure:"callback-path"`
	WaitTimeout   time.Duration            `json:"wait-timeout"           mapstructure:"wait-timeout"`
	PollInterval  time.Duration            `json:"poll-interval"          mapstructure:"poll-interval"`
	StateTTL      time.Duration            `json:"state-ttl"              mapstructure:"state-ttl"`
	MaxAttempts   int                      `json:"max-attempts"           mapstructure:"max-attempts"`
}

// MCPStreamableHTTPOptions carries the scalar Streamable HTTP handler
// configuration that can be loaded from config files or command-line flags.
// Runtime hooks (Logger, EventStore, CrossOriginProtection) stay on the
// application-owned MCPServingInfo.StreamableHTTPOptions and are preserved by
// ApplyTo.
//
// The zero value keeps the SDK defaults: DNS rebinding (localhost) protection
// and cross-origin protection (Origin and Content-Type checks) stay enabled.
type MCPStreamableHTTPOptions struct {
	Stateless                  bool          `json:"stateless"                    mapstructure:"stateless"`
	JSONResponse               bool          `json:"json-response"                mapstructure:"json-response"`
	SessionTimeout             time.Duration `json:"session-timeout"              mapstructure:"session-timeout"`
	DisableLocalhostProtection bool          `json:"disable-localhost-protection" mapstructure:"disable-localhost-protection"`
}

// MCPServingOptions contains configuration for MCP serving.
type MCPServingOptions[Txp, Ep, Svc, Store any] struct {
	MCPPath                   string             `json:"mcp-path"                  mapstructure:"mcp-path"`
	SessionIdleTimeoutMinutes int                `json:"session-idle-timeout-minutes" mapstructure:"session-idle-timeout-minutes"`
	ServerName                string             `json:"server-name"               mapstructure:"server-name"`
	ServerVersion             string             `json:"server-version"            mapstructure:"server-version"`
	Instructions              string             `json:"instructions"             mapstructure:"instructions"`
	ProtocolVersions          []string           `json:"protocol-versions"        mapstructure:"protocol-versions"`
	URLAuth                   *MCPURLAuthOptions `json:"url-auth,omitempty"      mapstructure:"url-auth"`

	// StreamableHTTP carries scalar Streamable HTTP handler options that are
	// merged into MCPServingInfo.StreamableHTTPOptions. Nil keeps the SDK
	// defaults (DNS rebinding and cross-origin protections enabled).
	StreamableHTTP *MCPStreamableHTTPOptions `json:"streamable-http,omitempty" mapstructure:"streamable-http"`

	// urlAuthFlags capture command-line values without forcing URLAuth to be
	// enabled; syncURLAuthFlags merges them into URLAuth only when set.
	urlAuthFlags    MCPURLAuthOptions
	urlAuthModeFlag string

	// streamableHTTPFlags capture command-line values for StreamableHTTP;
	// syncStreamableHTTPFlags merges them only when set.
	streamableHTTPFlags MCPStreamableHTTPOptions
}

// NewMCPServingOptions creates a new MCPServingOptions object with default parameters.
func NewMCPServingOptions[Txp, Ep, Svc, Store any]() *MCPServingOptions[Txp, Ep, Svc, Store] {
	defaults := server.NewMCPServingInfo()

	return &MCPServingOptions[Txp, Ep, Svc, Store]{
		MCPPath:                   defaults.MCPPath,
		SessionIdleTimeoutMinutes: defaults.SessionIdleTimeoutM,
		ServerName:                "mcp-server",
		ServerVersion:             "v0.0.0",
	}
}

// AddFlags adds command-line flags for MCPServingOptions.
func (m *MCPServingOptions[Txp, Ep, Svc, Store]) AddFlags(fs *pflag.FlagSet) {
	fs.StringVar(&m.MCPPath, "mcp.path", m.MCPPath,
		"The Streamable HTTP endpoint path serving MCP requests (POST/GET/DELETE).")

	fs.IntVar(&m.SessionIdleTimeoutMinutes, "mcp.session-idle-timeout", m.SessionIdleTimeoutMinutes,
		"Set the session keepalive interval. The unit is per minute. "+
			"Sessions whose peer fails to respond to keepalive pings are closed. 0 disables keepalive checks.")

	fs.StringVar(&m.ServerName, "mcp.server-name", m.ServerName,
		"The server implementation name advertised in the MCP initialize response.")

	fs.StringVar(&m.ServerVersion, "mcp.server-version", m.ServerVersion,
		"The server implementation version advertised in the MCP initialize response.")

	fs.StringVar(&m.Instructions, "mcp.instructions", m.Instructions,
		"Optional guidance text carried by the MCP initialize response. Empty omits the field.")

	fs.StringSliceVar(&m.ProtocolVersions, "mcp.protocol-versions", m.ProtocolVersions,
		"Optional protocol version allowlist for the initialize handshake, e.g. 2025-06-18. "+
			"The set can only narrow the versions supported by the MCP SDK; empty accepts all of them.")

	fs.StringVar(&m.urlAuthModeFlag, "mcp.url-auth.mode", "",
		"URL authentication delivery mode: auto, server-request or error-retry.")
	fs.StringVar(&m.urlAuthFlags.PublicBaseURL, "mcp.url-auth.public-base-url", "",
		"Externally reachable absolute base URL used to assemble the URL auth callback URL.")
	fs.StringVar(&m.urlAuthFlags.CallbackPath, "mcp.url-auth.callback-path", "",
		"Framework-owned callback path; defaults to <mcp.path>/auth/callback.")
	fs.DurationVar(&m.urlAuthFlags.WaitTimeout, "mcp.url-auth.wait-timeout", 0,
		"Maximum time a server-request tools/call waits for URL authentication completion.")
	fs.DurationVar(&m.urlAuthFlags.PollInterval, "mcp.url-auth.poll-interval", 0,
		"Interval between provider Poll calls while waiting for URL authentication.")
	fs.DurationVar(&m.urlAuthFlags.StateTTL, "mcp.url-auth.state-ttl", 0,
		"Lifetime of a URL authentication transaction and its callback state.")
	fs.IntVar(&m.urlAuthFlags.MaxAttempts, "mcp.url-auth.max-attempts", 0,
		"Maximum tools/call pipeline attempts when URL authentication is required.")

	fs.BoolVar(&m.streamableHTTPFlags.Stateless, "mcp.streamable-http.stateless", false,
		"Serve Streamable HTTP without sessions. Stateless mode rejects server-to-client requests.")
	fs.BoolVar(&m.streamableHTTPFlags.JSONResponse, "mcp.streamable-http.json-response", false,
		"Return application/json instead of text/event-stream for single-message Streamable HTTP POST responses.")
	fs.DurationVar(&m.streamableHTTPFlags.SessionTimeout, "mcp.streamable-http.session-timeout", 0,
		"Idle timeout after which Streamable HTTP sessions are closed automatically. 0 disables it.")
	fs.BoolVar(&m.streamableHTTPFlags.DisableLocalhostProtection, "mcp.streamable-http.disable-localhost-protection", false,
		"Disable the SDK DNS rebinding (localhost Host) protection. Keep it enabled unless you understand the security implications.")
}

func (m *MCPServingOptions[Txp, Ep, Svc, Store]) syncStreamableHTTPFlags() {
	flags := m.streamableHTTPFlags
	if !flags.Stateless && !flags.JSONResponse && flags.SessionTimeout == 0 && !flags.DisableLocalhostProtection {
		return
	}
	if m.StreamableHTTP == nil {
		m.StreamableHTTP = &MCPStreamableHTTPOptions{}
	}
	if flags.Stateless {
		m.StreamableHTTP.Stateless = true
	}
	if flags.JSONResponse {
		m.StreamableHTTP.JSONResponse = true
	}
	if flags.SessionTimeout != 0 {
		m.StreamableHTTP.SessionTimeout = flags.SessionTimeout
	}
	if flags.DisableLocalhostProtection {
		m.StreamableHTTP.DisableLocalhostProtection = true
	}
}

func (m *MCPServingOptions[Txp, Ep, Svc, Store]) syncURLAuthFlags() {
	flags := m.urlAuthFlags
	mode := m.urlAuthModeFlag
	if mode == "" && flags.PublicBaseURL == "" && flags.CallbackPath == "" &&
		flags.WaitTimeout == 0 && flags.PollInterval == 0 && flags.StateTTL == 0 && flags.MaxAttempts == 0 {
		return
	}
	if m.URLAuth == nil {
		m.URLAuth = &MCPURLAuthOptions{}
	}
	if mode != "" {
		m.URLAuth.Mode = mcpcontrolv1.URLAuthMode(mode)
	}
	if flags.PublicBaseURL != "" {
		m.URLAuth.PublicBaseURL = flags.PublicBaseURL
	}
	if flags.CallbackPath != "" {
		m.URLAuth.CallbackPath = flags.CallbackPath
	}
	if flags.WaitTimeout != 0 {
		m.URLAuth.WaitTimeout = flags.WaitTimeout
	}
	if flags.PollInterval != 0 {
		m.URLAuth.PollInterval = flags.PollInterval
	}
	if flags.StateTTL != 0 {
		m.URLAuth.StateTTL = flags.StateTTL
	}
	if flags.MaxAttempts != 0 {
		m.URLAuth.MaxAttempts = flags.MaxAttempts
	}
}

// Validate validates the MCP serving options.
func (m *MCPServingOptions[Txp, Ep, Svc, Store]) Validate() []error {
	m.syncStreamableHTTPFlags()
	m.syncURLAuthFlags()
	errs := make([]error, 0)

	if m.MCPPath != "" && !strings.HasPrefix(m.MCPPath, "/") {
		errs = append(errs, errors.Errorf("--mcp.path %q: must start with '/'", m.MCPPath))
	}

	if m.SessionIdleTimeoutMinutes < 0 {
		errs = append(errs, errors.Errorf("--mcp.session-idle-timeout %d must be greater than or equal to 0.", m.SessionIdleTimeoutMinutes))
	}

	if m.ServerName == "" {
		errs = append(errs, errors.New("--mcp.server-name: must not be empty"))
	}

	for _, version := range m.ProtocolVersions {
		if version == "" {
			errs = append(errs, errors.New("--mcp.protocol-versions: entries must not be empty"))
		}
	}

	if m.StreamableHTTP != nil && m.StreamableHTTP.SessionTimeout < 0 {
		errs = append(errs, errors.Errorf("--mcp.streamable-http.session-timeout %s must be greater than or equal to 0", m.StreamableHTTP.SessionTimeout))
	}

	if m.URLAuth != nil {
		switch m.URLAuth.Mode {
		case "", mcpcontrolv1.URLAuthModeAuto, mcpcontrolv1.URLAuthModeServerRequest, mcpcontrolv1.URLAuthModeErrorRetry:
		default:
			errs = append(errs, errors.Errorf("--mcp.url-auth.mode %q: must be auto, server-request or error-retry", m.URLAuth.Mode))
		}
		if m.URLAuth.WaitTimeout < 0 {
			errs = append(errs, errors.Errorf("--mcp.url-auth.wait-timeout %s must be greater than or equal to 0", m.URLAuth.WaitTimeout))
		}
		if m.URLAuth.PollInterval < 0 {
			errs = append(errs, errors.Errorf("--mcp.url-auth.poll-interval %s must be greater than or equal to 0", m.URLAuth.PollInterval))
		}
		if m.URLAuth.StateTTL < 0 {
			errs = append(errs, errors.Errorf("--mcp.url-auth.state-ttl %s must be greater than or equal to 0", m.URLAuth.StateTTL))
		}
		if m.URLAuth.MaxAttempts < 0 {
			errs = append(errs, errors.Errorf("--mcp.url-auth.max-attempts %d must be greater than or equal to 0", m.URLAuth.MaxAttempts))
		}
		if m.URLAuth.CallbackPath != "" {
			if !strings.HasPrefix(m.URLAuth.CallbackPath, "/") || m.URLAuth.CallbackPath == "/" {
				errs = append(errs, errors.Errorf("--mcp.url-auth.callback-path %q: must be an absolute path other than '/' ", m.URLAuth.CallbackPath))
			}
			if strings.ContainsAny(m.URLAuth.CallbackPath, "?#") {
				errs = append(errs, errors.Errorf("--mcp.url-auth.callback-path %q: must not contain a query or fragment", m.URLAuth.CallbackPath))
			}
			if m.MCPPath != "" && m.URLAuth.CallbackPath == m.MCPPath {
				errs = append(errs, errors.Errorf("--mcp.url-auth.callback-path %q must differ from --mcp.path", m.URLAuth.CallbackPath))
			}
		}
		if m.URLAuth.PublicBaseURL != "" {
			parsed, err := url.Parse(m.URLAuth.PublicBaseURL)
			if err != nil || !parsed.IsAbs() || parsed.Host == "" {
				errs = append(errs, errors.Errorf("--mcp.url-auth.public-base-url %q: must be an absolute URL", m.URLAuth.PublicBaseURL))
			} else if scheme := strings.ToLower(parsed.Scheme); scheme != "https" && scheme != "http" {
				errs = append(errs, errors.Errorf("--mcp.url-auth.public-base-url %q: scheme must be http or https", m.URLAuth.PublicBaseURL))
			}
		}
	}

	return errs
}

// Complete fills in default values for unset fields.
func (m *MCPServingOptions[Txp, Ep, Svc, Store]) Complete() error {
	m.syncStreamableHTTPFlags()
	m.syncURLAuthFlags()
	defaults := server.NewMCPServingInfo()
	if m.MCPPath == "" {
		m.MCPPath = defaults.MCPPath
	}
	// SessionIdleTimeoutMinutes: 0 is a valid value (disables keepalive
	// checks), so it must not be overwritten here; the default comes from
	// NewMCPServingOptions.
	if m.ServerName == "" {
		m.ServerName = "mcp-server"
	}
	if m.ServerVersion == "" {
		m.ServerVersion = "v0.0.0"
	}
	if m.URLAuth != nil {
		if m.URLAuth.Mode == "" {
			m.URLAuth.Mode = mcpcontrolv1.URLAuthModeAuto
		}
		if m.URLAuth.CallbackPath == "" {
			m.URLAuth.CallbackPath = strings.TrimRight(m.MCPPath, "/") + "/auth/callback"
		}
		if m.URLAuth.WaitTimeout == 0 {
			m.URLAuth.WaitTimeout = mcpcontrolv1.DefaultURLAuthWaitTimeout
		}
		if m.URLAuth.PollInterval == 0 {
			m.URLAuth.PollInterval = mcpcontrolv1.DefaultURLAuthPollInterval
		}
		if m.URLAuth.StateTTL == 0 {
			m.URLAuth.StateTTL = mcpcontrolv1.DefaultURLAuthStateTTL
		}
		if m.URLAuth.MaxAttempts == 0 {
			m.URLAuth.MaxAttempts = mcpcontrolv1.DefaultURLAuthMaxAttempts
		}
	}
	return nil
}

// ApplyTo applies the MCP serving options to the MCP server config.
func (m *MCPServingOptions[Txp, Ep, Svc, Store]) ApplyTo(c *server.MCPServerConfig[Txp, Ep, Svc, Store]) error {
	m.syncStreamableHTTPFlags()
	m.syncURLAuthFlags()

	// Preserve application-set SDK Streamable HTTP options (hooks such as
	// Logger, EventStore and CrossOriginProtection) across the serving info
	// rebuild below, then merge the scalar options on top.
	var streamableHTTPOptions *mcp.StreamableHTTPOptions
	if c.MCPServing != nil {
		streamableHTTPOptions = c.MCPServing.StreamableHTTPOptions
	}
	if m.StreamableHTTP != nil {
		if streamableHTTPOptions == nil {
			streamableHTTPOptions = &mcp.StreamableHTTPOptions{}
		}
		if m.StreamableHTTP.Stateless {
			streamableHTTPOptions.Stateless = true
		}
		if m.StreamableHTTP.JSONResponse {
			streamableHTTPOptions.JSONResponse = true
		}
		if m.StreamableHTTP.SessionTimeout != 0 {
			streamableHTTPOptions.SessionTimeout = m.StreamableHTTP.SessionTimeout
		}
		if m.StreamableHTTP.DisableLocalhostProtection {
			streamableHTTPOptions.DisableLocalhostProtection = true
		}
	}

	c.MCPServing = &server.MCPServingInfo{
		MCPPath:               m.MCPPath,
		SessionIdleTimeoutM:   m.SessionIdleTimeoutMinutes,
		Instructions:          m.Instructions,
		ProtocolVersions:      m.ProtocolVersions,
		StreamableHTTPOptions: streamableHTTPOptions,
	}
	c.ServerInfo = server.MCPImplementationInfo{
		Name:    m.ServerName,
		Version: m.ServerVersion,
	}

	if m.URLAuth != nil {
		if c.URLAuth == nil {
			c.URLAuth = &mcpcontrolv1.URLAuthConfig{}
		}
		if m.URLAuth.Mode != "" {
			c.URLAuth.Mode = m.URLAuth.Mode
		}
		if m.URLAuth.PublicBaseURL != "" {
			c.URLAuth.PublicBaseURL = m.URLAuth.PublicBaseURL
		}
		if m.URLAuth.CallbackPath != "" {
			c.URLAuth.CallbackPath = m.URLAuth.CallbackPath
		}
		if m.URLAuth.WaitTimeout != 0 {
			c.URLAuth.WaitTimeout = m.URLAuth.WaitTimeout
		}
		if m.URLAuth.PollInterval != 0 {
			c.URLAuth.PollInterval = m.URLAuth.PollInterval
		}
		if m.URLAuth.StateTTL != 0 {
			c.URLAuth.StateTTL = m.URLAuth.StateTTL
		}
		if m.URLAuth.MaxAttempts != 0 {
			c.URLAuth.MaxAttempts = m.URLAuth.MaxAttempts
		}
	}

	return nil
}
