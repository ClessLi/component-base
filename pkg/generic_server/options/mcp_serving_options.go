package options

import (
	"strings"

	"github.com/ClessLi/component-base/pkg/errors"
	"github.com/ClessLi/component-base/pkg/generic_server/server"

	"github.com/spf13/pflag"
)

// MCPServingOptions contains configuration for MCP serving.
type MCPServingOptions[Txp, Ep, Svc, Store any] struct {
	MCPPath                   string   `json:"mcp-path"                  mapstructure:"mcp-path"`
	SessionIdleTimeoutMinutes int      `json:"session-idle-timeout-minutes" mapstructure:"session-idle-timeout-minutes"`
	ServerName                string   `json:"server-name"               mapstructure:"server-name"`
	ServerVersion             string   `json:"server-version"            mapstructure:"server-version"`
	Instructions              string   `json:"instructions"             mapstructure:"instructions"`
	ProtocolVersions          []string `json:"protocol-versions"        mapstructure:"protocol-versions"`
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
}

// Validate validates the MCP serving options.
func (m *MCPServingOptions[Txp, Ep, Svc, Store]) Validate() []error {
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

	return errs
}

// Complete fills in default values for unset fields.
func (m *MCPServingOptions[Txp, Ep, Svc, Store]) Complete() error {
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
	return nil
}

// ApplyTo applies the MCP serving options to the MCP server config.
func (m *MCPServingOptions[Txp, Ep, Svc, Store]) ApplyTo(c *server.MCPServerConfig[Txp, Ep, Svc, Store]) error {
	c.MCPServing = &server.MCPServingInfo{
		MCPPath:             m.MCPPath,
		SessionIdleTimeoutM: m.SessionIdleTimeoutMinutes,
		Instructions:        m.Instructions,
		ProtocolVersions:    m.ProtocolVersions,
	}
	c.ServerInfo = server.MCPImplementationInfo{
		Name:    m.ServerName,
		Version: m.ServerVersion,
	}

	return nil
}