package options

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	mcpcontrolv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/control/v1"
	genericserver "github.com/ClessLi/component-base/pkg/generic_server/server"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/pflag"
)

func TestMCPServingOptionsURLAuthDisabledByDefault(t *testing.T) {
	opts := NewMCPServingOptions[any, any, any, any]()
	if opts.URLAuth != nil {
		t.Fatalf("expected URLAuth to be nil by default, got %+v", opts.URLAuth)
	}
	if errs := opts.Validate(); len(errs) != 0 {
		t.Fatalf("expected no validation errors, got %v", errs)
	}
	if err := opts.Complete(); err != nil {
		t.Fatalf("Complete failed: %v", err)
	}
	if opts.URLAuth != nil {
		t.Fatalf("Complete must not enable URLAuth, got %+v", opts.URLAuth)
	}

	// ApplyTo must not create or touch c.URLAuth when options are disabled.
	cfg := genericserver.NewMCPServerConfig[any, any, any, any]()
	if err := opts.ApplyTo(cfg); err != nil {
		t.Fatalf("ApplyTo failed: %v", err)
	}
	if cfg.URLAuth != nil {
		t.Fatalf("expected ApplyTo to keep c.URLAuth nil, got %+v", cfg.URLAuth)
	}

	// A pre-configured application URLAuth must stay untouched as well.
	appCfg := &mcpcontrolv1.URLAuthConfig{
		Mode:          mcpcontrolv1.URLAuthModeServerRequest,
		PublicBaseURL: "https://app.example.com",
		WaitTimeout:   42 * time.Second,
		BuildURL: func(context.Context, mcpcontrolv1.URLAuthTransaction) (string, error) {
			return "https://auth.example/login", nil
		},
		Complete: func(context.Context, mcpcontrolv1.URLAuthTransaction, mcpcontrolv1.URLAuthCallback) (*mcpcontrolv1.URLAuthGrant, error) {
			return &mcpcontrolv1.URLAuthGrant{Subject: "app-user"}, nil
		},
	}
	cfgWithAuth := genericserver.NewMCPServerConfig[any, any, any, any]()
	cfgWithAuth.URLAuth = appCfg
	if err := opts.ApplyTo(cfgWithAuth); err != nil {
		t.Fatalf("ApplyTo failed: %v", err)
	}
	if cfgWithAuth.URLAuth != appCfg {
		t.Fatal("expected ApplyTo to preserve the application URLAuth config pointer")
	}
	if cfgWithAuth.URLAuth.Mode != mcpcontrolv1.URLAuthModeServerRequest ||
		cfgWithAuth.URLAuth.PublicBaseURL != "https://app.example.com" ||
		cfgWithAuth.URLAuth.WaitTimeout != 42*time.Second ||
		cfgWithAuth.URLAuth.BuildURL == nil ||
		cfgWithAuth.URLAuth.Complete == nil {
		t.Fatalf("expected ApplyTo to leave the application URLAuth config untouched, got %+v", cfgWithAuth.URLAuth)
	}
}

func TestMCPServingOptionsURLAuthFlagsAndDefaults(t *testing.T) {
	opts := NewMCPServingOptions[any, any, any, any]()
	fs := pflag.NewFlagSet("mcp", pflag.ContinueOnError)
	opts.AddFlags(fs)
	err := fs.Parse([]string{
		"--mcp.path=/custom-mcp",
		"--mcp.url-auth.mode=error-retry",
		"--mcp.url-auth.public-base-url=https://mcp.example.com",
		"--mcp.url-auth.callback-path=/custom-mcp/callback",
		"--mcp.url-auth.wait-timeout=15s",
		"--mcp.url-auth.poll-interval=250ms",
		"--mcp.url-auth.state-ttl=2m",
		"--mcp.url-auth.max-attempts=3",
	})
	if err != nil {
		t.Fatalf("failed to parse flags: %v", err)
	}

	if errs := opts.Validate(); len(errs) != 0 {
		t.Fatalf("expected valid flags, got %v", errs)
	}
	if opts.URLAuth == nil {
		t.Fatal("expected URL auth flags to enable URLAuth")
	}
	if opts.URLAuth.Mode != mcpcontrolv1.URLAuthModeErrorRetry ||
		opts.URLAuth.PublicBaseURL != "https://mcp.example.com" ||
		opts.URLAuth.CallbackPath != "/custom-mcp/callback" ||
		opts.URLAuth.WaitTimeout != 15*time.Second ||
		opts.URLAuth.PollInterval != 250*time.Millisecond ||
		opts.URLAuth.StateTTL != 2*time.Minute ||
		opts.URLAuth.MaxAttempts != 3 {
		t.Fatalf("unexpected URLAuth options after flags: %+v", opts.URLAuth)
	}
	if err := opts.Complete(); err != nil {
		t.Fatalf("Complete failed: %v", err)
	}

	// Complete fills defaults for missing scalar fields and derives the
	// callback path from the MCP path.
	defaults := NewMCPServingOptions[any, any, any, any]()
	defaults.URLAuth = &MCPURLAuthOptions{}
	if errs := defaults.Validate(); len(errs) != 0 {
		t.Fatalf("expected empty URLAuth options to validate, got %v", errs)
	}
	if err := defaults.Complete(); err != nil {
		t.Fatalf("Complete failed: %v", err)
	}
	if defaults.URLAuth.Mode != mcpcontrolv1.URLAuthModeAuto ||
		defaults.URLAuth.CallbackPath != "/mcp/auth/callback" ||
		defaults.URLAuth.WaitTimeout != mcpcontrolv1.DefaultURLAuthWaitTimeout ||
		defaults.URLAuth.PollInterval != mcpcontrolv1.DefaultURLAuthPollInterval ||
		defaults.URLAuth.StateTTL != mcpcontrolv1.DefaultURLAuthStateTTL ||
		defaults.URLAuth.MaxAttempts != mcpcontrolv1.DefaultURLAuthMaxAttempts {
		t.Fatalf("unexpected URLAuth defaults: %+v", defaults.URLAuth)
	}
}

func TestMCPServingOptionsURLAuthValidation(t *testing.T) {
	tests := []struct {
		name        string
		configure   func(*MCPServingOptions[any, any, any, any])
		wantMessage string
	}{
		{
			name: "invalid mode",
			configure: func(o *MCPServingOptions[any, any, any, any]) {
				o.URLAuth = &MCPURLAuthOptions{Mode: "bogus"}
			},
			wantMessage: "must be auto, server-request or error-retry",
		},
		{
			name: "negative wait timeout",
			configure: func(o *MCPServingOptions[any, any, any, any]) {
				o.URLAuth = &MCPURLAuthOptions{WaitTimeout: -time.Second}
			},
			wantMessage: "wait-timeout",
		},
		{
			name: "negative poll interval",
			configure: func(o *MCPServingOptions[any, any, any, any]) {
				o.URLAuth = &MCPURLAuthOptions{PollInterval: -time.Second}
			},
			wantMessage: "poll-interval",
		},
		{
			name: "negative state TTL",
			configure: func(o *MCPServingOptions[any, any, any, any]) {
				o.URLAuth = &MCPURLAuthOptions{StateTTL: -time.Second}
			},
			wantMessage: "state-ttl",
		},
		{
			name: "negative max attempts",
			configure: func(o *MCPServingOptions[any, any, any, any]) {
				o.URLAuth = &MCPURLAuthOptions{MaxAttempts: -1}
			},
			wantMessage: "max-attempts",
		},
		{
			name: "callback path root",
			configure: func(o *MCPServingOptions[any, any, any, any]) {
				o.URLAuth = &MCPURLAuthOptions{CallbackPath: "/"}
			},
			wantMessage: "callback-path",
		},
		{
			name: "callback path with query",
			configure: func(o *MCPServingOptions[any, any, any, any]) {
				o.URLAuth = &MCPURLAuthOptions{CallbackPath: "/mcp/callback?x=1"}
			},
			wantMessage: "must not contain a query or fragment",
		},
		{
			name: "callback path equals MCP path",
			configure: func(o *MCPServingOptions[any, any, any, any]) {
				o.URLAuth = &MCPURLAuthOptions{CallbackPath: "/mcp"}
			},
			wantMessage: "must differ from --mcp.path",
		},
		{
			name: "public base URL not absolute",
			configure: func(o *MCPServingOptions[any, any, any, any]) {
				o.URLAuth = &MCPURLAuthOptions{PublicBaseURL: "mcp.example.com"}
			},
			wantMessage: "must be an absolute URL",
		},
		{
			name: "public base URL unsupported scheme",
			configure: func(o *MCPServingOptions[any, any, any, any]) {
				o.URLAuth = &MCPURLAuthOptions{PublicBaseURL: "ftp://mcp.example.com"}
			},
			wantMessage: "scheme must be http or https",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			opts := NewMCPServingOptions[any, any, any, any]()
			test.configure(opts)
			errs := opts.Validate()
			if len(errs) == 0 {
				t.Fatal("expected a validation error, got none")
			}
			found := false
			for _, err := range errs {
				if err != nil && strings.Contains(err.Error(), test.wantMessage) {
					found = true
				}
			}
			if !found {
				t.Fatalf("expected an error containing %q, got %v", test.wantMessage, errs)
			}
		})
	}
}

func TestMCPServingOptionsURLAuthApplyToPreservesHooks(t *testing.T) {
	buildURL := func(context.Context, mcpcontrolv1.URLAuthTransaction) (string, error) {
		return "https://auth.example/login", nil
	}
	complete := func(context.Context, mcpcontrolv1.URLAuthTransaction, mcpcontrolv1.URLAuthCallback) (*mcpcontrolv1.URLAuthGrant, error) {
		return &mcpcontrolv1.URLAuthGrant{Subject: "app-user"}, nil
	}
	poll := func(context.Context, mcpcontrolv1.URLAuthTransaction) (*mcpcontrolv1.URLAuthGrant, bool, error) {
		return nil, false, nil
	}

	opts := NewMCPServingOptions[any, any, any, any]()
	opts.URLAuth = &MCPURLAuthOptions{
		Mode:          mcpcontrolv1.URLAuthModeAuto,
		PublicBaseURL: "https://mcp.example.com",
		CallbackPath:  "/mcp/callback",
		WaitTimeout:   12 * time.Second,
		PollInterval:  time.Second,
		StateTTL:      3 * time.Minute,
		MaxAttempts:   4,
	}

	cfg := genericserver.NewMCPServerConfig[any, any, any, any]()
	cfg.URLAuth = &mcpcontrolv1.URLAuthConfig{
		AllowInsecureLoopback: true,
		AllowedHosts:          []string{"auth.example", "mcp.example.com"},
		BuildURL:              buildURL,
		Complete:              complete,
		Poll:                  poll,
		ApplyGrant: func(ctx context.Context, _ *mcp.CallToolRequest, grant *mcpcontrolv1.URLAuthGrant) (context.Context, error) {
			return ctx, nil
		},
	}

	if err := opts.ApplyTo(cfg); err != nil {
		t.Fatalf("ApplyTo failed: %v", err)
	}
	if cfg.URLAuth == nil {
		t.Fatal("expected ApplyTo to configure c.URLAuth")
	}
	if cfg.URLAuth.BuildURL == nil || cfg.URLAuth.Complete == nil || cfg.URLAuth.Poll == nil ||
		cfg.URLAuth.ApplyGrant == nil || !cfg.URLAuth.AllowInsecureLoopback ||
		len(cfg.URLAuth.AllowedHosts) != 2 {
		t.Fatalf("expected application hooks and security settings to be preserved: %+v", cfg.URLAuth)
	}
	if cfg.URLAuth.Mode != mcpcontrolv1.URLAuthModeAuto ||
		cfg.URLAuth.PublicBaseURL != "https://mcp.example.com" ||
		cfg.URLAuth.CallbackPath != "/mcp/callback" ||
		cfg.URLAuth.WaitTimeout != 12*time.Second ||
		cfg.URLAuth.PollInterval != time.Second ||
		cfg.URLAuth.StateTTL != 3*time.Minute ||
		cfg.URLAuth.MaxAttempts != 4 {
		t.Fatalf("expected options scalars to be merged, got %+v", cfg.URLAuth)
	}

	// When c.URLAuth is nil, enabling options creates a config carrying only
	// the scalar values.
	cfgNoHooks := genericserver.NewMCPServerConfig[any, any, any, any]()
	if err := opts.ApplyTo(cfgNoHooks); err != nil {
		t.Fatalf("ApplyTo failed: %v", err)
	}
	if cfgNoHooks.URLAuth == nil ||
		cfgNoHooks.URLAuth.PublicBaseURL != "https://mcp.example.com" ||
		cfgNoHooks.URLAuth.MaxAttempts != 4 ||
		cfgNoHooks.URLAuth.BuildURL != nil {
		t.Fatalf("unexpected URLAuth config without application hooks: %+v", cfgNoHooks.URLAuth)
	}
}

func TestMCPServingOptionsStreamableHTTPDisabledByDefault(t *testing.T) {
	opts := NewMCPServingOptions[any, any, any, any]()
	if opts.StreamableHTTP != nil {
		t.Fatalf("expected StreamableHTTP to be nil by default, got %+v", opts.StreamableHTTP)
	}
	if errs := opts.Validate(); len(errs) != 0 {
		t.Fatalf("expected no validation errors, got %v", errs)
	}
	if err := opts.Complete(); err != nil {
		t.Fatalf("Complete failed: %v", err)
	}
	if opts.StreamableHTTP != nil {
		t.Fatalf("Complete must not enable StreamableHTTP, got %+v", opts.StreamableHTTP)
	}

	cfg := genericserver.NewMCPServerConfig[any, any, any, any]()
	if err := opts.ApplyTo(cfg); err != nil {
		t.Fatalf("ApplyTo failed: %v", err)
	}
	if cfg.MCPServing.StreamableHTTPOptions != nil {
		t.Fatalf("expected nil StreamableHTTPOptions by default, got %+v", cfg.MCPServing.StreamableHTTPOptions)
	}

	// Application-set SDK options must be preserved untouched when no scalar
	// transport options are configured; zero protection fields keep the SDK
	// DNS rebinding and cross-origin protections enabled.
	logger := slog.Default()
	cop := http.NewCrossOriginProtection()
	existing := &mcp.StreamableHTTPOptions{
		Logger:                logger,
		CrossOriginProtection: cop,
	}
	cfgWithHooks := genericserver.NewMCPServerConfig[any, any, any, any]()
	cfgWithHooks.MCPServing = genericserver.NewMCPServingInfo()
	cfgWithHooks.MCPServing.StreamableHTTPOptions = existing
	if err := opts.ApplyTo(cfgWithHooks); err != nil {
		t.Fatalf("ApplyTo failed: %v", err)
	}
	if cfgWithHooks.MCPServing.StreamableHTTPOptions != existing {
		t.Fatal("expected ApplyTo to preserve the application StreamableHTTPOptions pointer")
	}
	if existing.DisableLocalhostProtection || existing.Logger != logger || existing.CrossOriginProtection != cop {
		t.Fatalf("expected application options and default protections to stay intact: %+v", existing)
	}
}

func TestMCPServingOptionsStreamableHTTPFlagsAndApplyTo(t *testing.T) {
	opts := NewMCPServingOptions[any, any, any, any]()
	fs := pflag.NewFlagSet("mcp", pflag.ContinueOnError)
	opts.AddFlags(fs)
	err := fs.Parse([]string{
		"--mcp.streamable-http.stateless=true",
		"--mcp.streamable-http.json-response=true",
		"--mcp.streamable-http.session-timeout=45s",
		"--mcp.streamable-http.disable-localhost-protection=true",
	})
	if err != nil {
		t.Fatalf("failed to parse flags: %v", err)
	}

	if errs := opts.Validate(); len(errs) != 0 {
		t.Fatalf("expected valid flags, got %v", errs)
	}
	if opts.StreamableHTTP == nil {
		t.Fatal("expected Streamable HTTP flags to populate StreamableHTTP")
	}
	if !opts.StreamableHTTP.Stateless || !opts.StreamableHTTP.JSONResponse ||
		opts.StreamableHTTP.SessionTimeout != 45*time.Second ||
		!opts.StreamableHTTP.DisableLocalhostProtection {
		t.Fatalf("unexpected StreamableHTTP options after flags: %+v", opts.StreamableHTTP)
	}
	if err := opts.Complete(); err != nil {
		t.Fatalf("Complete failed: %v", err)
	}

	cfg := genericserver.NewMCPServerConfig[any, any, any, any]()
	if err := opts.ApplyTo(cfg); err != nil {
		t.Fatalf("ApplyTo failed: %v", err)
	}
	got := cfg.MCPServing.StreamableHTTPOptions
	if got == nil || !got.Stateless || !got.JSONResponse ||
		got.SessionTimeout != 45*time.Second || !got.DisableLocalhostProtection {
		t.Fatalf("unexpected applied StreamableHTTPOptions: %+v", got)
	}
}

func TestMCPServingOptionsStreamableHTTPValidation(t *testing.T) {
	opts := NewMCPServingOptions[any, any, any, any]()
	opts.StreamableHTTP = &MCPStreamableHTTPOptions{SessionTimeout: -time.Second}
	errs := opts.Validate()
	found := false
	for _, err := range errs {
		if err != nil && strings.Contains(err.Error(), "mcp.streamable-http.session-timeout") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a session-timeout validation error, got %v", errs)
	}
}

func TestMCPServingOptionsStreamableHTTPApplyToPreservesHooks(t *testing.T) {
	logger := slog.Default()
	cop := http.NewCrossOriginProtection()
	cfg := genericserver.NewMCPServerConfig[any, any, any, any]()
	cfg.MCPServing = genericserver.NewMCPServingInfo()
	cfg.MCPServing.StreamableHTTPOptions = &mcp.StreamableHTTPOptions{
		Logger:                logger,
		CrossOriginProtection: cop,
	}

	opts := NewMCPServingOptions[any, any, any, any]()
	opts.StreamableHTTP = &MCPStreamableHTTPOptions{
		JSONResponse:   true,
		SessionTimeout: 12 * time.Second,
	}
	if err := opts.ApplyTo(cfg); err != nil {
		t.Fatalf("ApplyTo failed: %v", err)
	}
	got := cfg.MCPServing.StreamableHTTPOptions
	if got == nil || got.Logger != logger || got.CrossOriginProtection != cop {
		t.Fatalf("expected application hooks to be preserved: %+v", got)
	}
	if !got.JSONResponse || got.SessionTimeout != 12*time.Second ||
		got.Stateless || got.DisableLocalhostProtection {
		t.Fatalf("expected scalar options to be merged without disabling protections: %+v", got)
	}
}
