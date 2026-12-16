package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	cberrors "github.com/ClessLi/component-base/pkg/errors"
	mcpcontrolv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/control/v1"
	mcpregisterv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/method_register/v1"
	mcpmwv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/middleware/v1"
	tpvv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/transport/v1"

	"github.com/gin-gonic/gin"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The extension fixture wires the real five-layer MCP pipeline (transport
// adapter, endpoint, method registration, control-flow middleware and the
// Streamable HTTP handler) without the process lifecycle, so the integration
// tests exercise the same assembly NewMCPServer + buildServers produce.

// extensionCtxKey is the context key written by the test enricher and read by
// the endpoint, proving the A1 context threading.
type extensionCtxKey struct{}

type extensionDomainReq struct {
	Message string
}

type extensionDomainResp struct {
	Reply string
	Token string
}

type extensionWireReq struct {
	Name string `json:"name"`
}

type extensionWireResp struct {
	Reply string `json:"reply"`
	Token string `json:"token,omitempty"`
}

func extensionDecoder(_ context.Context, req extensionWireReq) (extensionDomainReq, error) {
	return extensionDomainReq{Message: req.Name}, nil
}

func extensionEncoder(_ context.Context, resp extensionDomainResp) (extensionWireResp, error) {
	return extensionWireResp{Reply: resp.Reply, Token: resp.Token}, nil
}

func extensionEndpoint(ctx context.Context, req extensionDomainReq) (extensionDomainResp, error) {
	if req.Message == "fail" {
		return extensionDomainResp{}, errors.New("tool failed on purpose")
	}
	token, _ := ctx.Value(extensionCtxKey{}).(string)
	return extensionDomainResp{Reply: "echo: " + req.Message, Token: token}, nil
}

// extensionEnricher copies the transport metadata (header token and protocol
// _meta) into the per-call context.
func extensionEnricher(ctx context.Context, req *mcp.CallToolRequest) (context.Context, error) {
	var token string
	if req.Extra != nil {
		token = req.Extra.Header.Get("X-Token")
	}
	if meta := req.Params.GetMeta(); meta != nil {
		if client, ok := meta["client"].(string); ok && client != "" {
			token += "|" + client
		}
	}
	return context.WithValue(ctx, extensionCtxKey{}, token), nil
}

// extensionErrorEncoder renders pipeline errors with an error code and trace id.
// The framework errors package keeps the wrap chain behind Cause, so the encoder
// unwraps to surface the root failure text.
func extensionErrorEncoder(_ context.Context, _ *mcp.CallToolRequest, err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Meta:    mcp.Meta{"code": "InternalError", "traceId": "trace-extension"},
		Content: []mcp.Content{&mcp.TextContent{Text: "encoded: " + cberrors.Cause(err).Error()}},
		IsError: true,
	}
}

// extensionMetaEnhancers adds cross-cutting keys; the second enhancer returns a
// new instance, so only its _meta keys may be merged (last write wins) and the
// canonical content must survive.
func extensionMetaEnhancers() []mcpcontrolv1.ResultMetaEnhancer {
	return []mcpcontrolv1.ResultMetaEnhancer{
		func(_ context.Context, _ *mcp.CallToolRequest, res *mcp.CallToolResult) *mcp.CallToolResult {
			if res.Meta == nil {
				res.Meta = mcp.Meta{}
			}
			res.Meta["elapsed"] = "2ms"
			res.Meta["identity"] = "canonical"
			return res
		},
		func(_ context.Context, _ *mcp.CallToolRequest, _ *mcp.CallToolResult) *mcp.CallToolResult {
			return &mcp.CallToolResult{
				Meta:    mcp.Meta{"identity": "enhanced", "framework": "component-base"},
				Content: []mcp.Content{&mcp.TextContent{Text: "must not replace content"}},
			}
		},
	}
}

func extensionToolHandler() mcp.ToolHandlerFor[extensionWireReq, extensionWireResp] {
	return tpvv1.NewToolHandler[extensionWireReq, extensionDomainReq, extensionDomainResp, extensionWireResp](
		extensionEndpoint, extensionDecoder, extensionEncoder,
	)
}

func extensionMethodRegistrations() []mcpregisterv1.MethodRegistration {
	return []mcpregisterv1.MethodRegistration{
		mcpregisterv1.NewToolRegistration(
			"echo",
			&mcp.Tool{Name: "echo", Description: "echo the message"},
			extensionToolHandler(),
		).WithMetadata(mcpregisterv1.MethodMetadata{Group: "read", Visibility: "read"}),
		mcpregisterv1.NewToolRegistration(
			"danger",
			&mcp.Tool{Name: "danger", Description: "pruned when disabled"},
			extensionToolHandler(),
		).WithMetadata(mcpregisterv1.MethodMetadata{Disabled: true, Group: "admin", Visibility: "admin"}),
	}
}

// extensionStatsRoute is a business side route (B5) mounted on the MCP engine.
type extensionStatsRoute struct{}

func (extensionStatsRoute) Register(router *gin.Engine) error {
	router.GET("/mcp/v1/stats", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"tools": 2})
	})
	return nil
}

// extensionHooks declares the test methods through the biz hooks contract.
type extensionHooks struct {
	registrations []mcpregisterv1.MethodRegistration
}

var _ MCPServerBizHooks[any, any, any, any] = (*extensionHooks)(nil)

func (h *extensionHooks) InitStore() (any, error)        { return nil, nil }
func (h *extensionHooks) InitService(any) (any, error)   { return nil, nil }
func (h *extensionHooks) InitEndpoints(any) (any, error) { return nil, nil }
func (h *extensionHooks) InitTransport(any) (any, error) { return nil, nil }
func (h *extensionHooks) Startup() error                 { return nil }
func (h *extensionHooks) Shutdown() error                { return nil }
func (h *extensionHooks) RegisteredMiddlewares() (mcpmwv1.Middlewares[any], error) {
	return nil, nil
}
func (h *extensionHooks) MethodRegistrations(any) ([]mcpregisterv1.MethodRegistration, error) {
	return h.registrations, nil
}

// extensionHTTPClient injects the test header into every client request.
type extensionHTTPClient struct {
	base http.RoundTripper
}

func (c *extensionHTTPClient) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("X-Token", "token-1")
	return c.base.RoundTrip(clone)
}

// extensionFixture is one assembled server served over a real HTTP listener.
type extensionFixture struct {
	server *GenericMCPServer[any, any, any, any]
	http   *httptest.Server
}

func newExtensionFixture(t *testing.T, configure func(*MCPServerConfig[any, any, any, any])) *extensionFixture {
	return newExtensionFixtureWithRegistrations(t, configure, extensionMethodRegistrations())
}

func newExtensionFixtureWithRegistrations(
	t *testing.T,
	configure func(*MCPServerConfig[any, any, any, any]),
	registrations []mcpregisterv1.MethodRegistration,
) *extensionFixture {
	t.Helper()

	config := NewMCPServerConfig[any, any, any, any]()
	config.MCPServing = NewMCPServingInfo()
	config.Healthz = false
	config.EnableMetrics = false
	config.EnableProfiling = false
	if configure != nil {
		configure(config)
	}

	hooks := &extensionHooks{registrations: registrations}
	s := config.Complete().NewMCPServer(context.Background(), hooks)

	if err := s.initBiz(); err != nil {
		t.Fatalf("initBiz failed: %v", err)
	}
	if err := s.buildServers(); err != nil {
		t.Fatalf("buildServers failed: %v", err)
	}
	s.registerMethods()

	ts := httptest.NewServer(s.Router)
	// Cleanup order matters: httptest.Server.Close waits for active connections,
	// and an open SDK session keeps its standing SSE stream active. Reuse the
	// production session cleanup path (terminating those streams) before the
	// listener teardown.
	t.Cleanup(func() {
		s.shutdownURLAuthCoordinator()
		s.closeMCPSessions()
		ts.Close()
	})

	return &extensionFixture{server: s, http: ts}
}

func (f *extensionFixture) tryConnect(ctx context.Context) (*mcp.ClientSession, error) {
	return f.tryConnectWith(ctx, nil)
}

func (f *extensionFixture) tryConnectWith(ctx context.Context, opts *mcp.ClientOptions) (*mcp.ClientSession, error) {
	return f.tryConnectWithTransport(ctx, opts, nil)
}

func (f *extensionFixture) tryConnectWithTransport(
	ctx context.Context,
	opts *mcp.ClientOptions,
	transport http.RoundTripper,
) (*mcp.ClientSession, error) {
	client := mcp.NewClient(&mcp.Implementation{Name: "extension-client", Version: "v0.0.0"}, opts)
	path := f.server.MCPPath
	if path == "" {
		path = "/mcp"
	}
	if transport == nil {
		transport = &extensionHTTPClient{base: http.DefaultTransport}
	}
	return client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   f.http.URL + path,
		HTTPClient: &http.Client{Transport: transport},
	}, nil)
}

func (f *extensionFixture) connect(t *testing.T) *mcp.ClientSession {
	t.Helper()
	return f.connectWith(t, nil)
}

func (f *extensionFixture) connectWith(t *testing.T, opts *mcp.ClientOptions) *mcp.ClientSession {
	t.Helper()
	return f.connectWithTransport(t, opts, nil)
}

func (f *extensionFixture) connectWithTransport(
	t *testing.T,
	opts *mcp.ClientOptions,
	transport http.RoundTripper,
) *mcp.ClientSession {
	t.Helper()

	cs, err := f.tryConnectWithTransport(context.Background(), opts, transport)
	if err != nil {
		t.Fatalf("connect MCP endpoint failed: %v", err)
	}
	// Registered last so it runs before the listener teardown: closing the
	// session terminates the standing SSE stream, keeping ts.Close fast.
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func TestMCPControlFlowExtensions(t *testing.T) {
	t.Run("A1 enriches the tool context from headers and _meta", func(t *testing.T) {
		fixture := newExtensionFixture(t, func(config *MCPServerConfig[any, any, any, any]) {
			config.RequestCtxEnrichers = []mcpcontrolv1.RequestCtxEnricher{extensionEnricher}
		})
		cs := fixture.connect(t)

		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
			Meta:      mcp.Meta{"client": "meta-1"},
			Name:      "echo",
			Arguments: map[string]any{"name": "hello"},
		})
		if err != nil {
			t.Fatalf("CallTool failed: %v", err)
		}
		if res.IsError {
			t.Fatalf("expected success result, got tool error: %+v", res.Content)
		}
		structured, ok := res.StructuredContent.(map[string]any)
		if !ok {
			t.Fatalf("expected structured content, got %T", res.StructuredContent)
		}
		if structured["reply"] != "echo: hello" {
			t.Fatalf("unexpected reply: %v", structured["reply"])
		}
		if structured["token"] != "token-1|meta-1" {
			t.Fatalf("expected the enriched token in the tool output, got %v", structured["token"])
		}
	})

	t.Run("A2 encodes pipeline errors", func(t *testing.T) {
		fixture := newExtensionFixture(t, func(config *MCPServerConfig[any, any, any, any]) {
			config.ToolErrorEncoder = extensionErrorEncoder
		})
		cs := fixture.connect(t)

		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
			Name:      "echo",
			Arguments: map[string]any{"name": "fail"},
		})
		if err != nil {
			t.Fatalf("expected a tool error result, got protocol error: %v", err)
		}
		if !res.IsError {
			t.Fatal("expected IsError=true for the encoded frame")
		}
		if got := res.Meta["code"]; got != "InternalError" {
			t.Fatalf("unexpected meta code: %v", got)
		}
		if got := res.Meta["traceId"]; got != "trace-extension" {
			t.Fatalf("unexpected meta traceId: %v", got)
		}
		if res.StructuredContent != nil {
			t.Fatalf("encoded frame must not set structuredContent, got %+v", res.StructuredContent)
		}
		if text := firstText(t, res.Content); !strings.Contains(text.Text, "tool failed on purpose") {
			t.Fatalf("unexpected content text %q", text.Text)
		}
	})

	t.Run("A3 enhances successful result meta only", func(t *testing.T) {
		fixture := newExtensionFixture(t, func(config *MCPServerConfig[any, any, any, any]) {
			config.ResultMetaEnhancers = extensionMetaEnhancers()
		})
		cs := fixture.connect(t)

		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
			Name:      "echo",
			Arguments: map[string]any{"name": "hello"},
		})
		if err != nil {
			t.Fatalf("CallTool failed: %v", err)
		}
		if res.IsError {
			t.Fatalf("expected success result, got tool error: %+v", res.Content)
		}
		if got := res.Meta["elapsed"]; got != "2ms" {
			t.Fatalf("unexpected meta elapsed: %v", got)
		}
		if got := res.Meta["identity"]; got != "enhanced" {
			t.Fatalf("expected last write to win for identity, got %v", got)
		}
		if got := res.Meta["framework"]; got != "component-base" {
			t.Fatalf("expected the new meta key to be merged, got %v", got)
		}
		structured, ok := res.StructuredContent.(map[string]any)
		if !ok || structured["reply"] != "echo: hello" {
			t.Fatalf("expected the canonical structured content to survive, got %+v", res.StructuredContent)
		}
		if text := firstText(t, res.Content); strings.Contains(text.Text, "must not replace content") {
			t.Fatalf("expected the canonical content to survive, got %q", text.Text)
		}
	})
}

func TestMCPExtraRoutes(t *testing.T) {
	fixture := newExtensionFixture(t, func(config *MCPServerConfig[any, any, any, any]) {
		// A nil registrar must be skipped rather than panic.
		config.ExtraRoutes = []ExtraRouteRegistrar{nil, extensionStatsRoute{}}
	})

	resp, err := http.Get(fixture.http.URL + "/mcp/v1/stats")
	if err != nil {
		t.Fatalf("stats route request failed: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("failed to read the stats response: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from the extra route, got %d: %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"tools"`) {
		t.Fatalf("unexpected stats payload: %s", body)
	}
}

func TestMCPInitializeOptions(t *testing.T) {
	t.Run("instructions are carried by the initialize result", func(t *testing.T) {
		fixture := newExtensionFixture(t, func(config *MCPServerConfig[any, any, any, any]) {
			config.MCPServing.Instructions = "use the echo tool"
		})
		cs := fixture.connect(t)

		result := cs.InitializeResult()
		if result == nil || result.Instructions != "use the echo tool" {
			t.Fatalf("expected the configured instructions, got %+v", result)
		}
	})

	t.Run("configured protocol versions are accepted", func(t *testing.T) {
		fixture := newExtensionFixture(t, func(config *MCPServerConfig[any, any, any, any]) {
			config.MCPServing.ProtocolVersions = []string{"2024-11-05", "2025-03-26", "2025-06-18"}
		})
		cs, err := fixture.tryConnect(context.Background())
		if err != nil {
			t.Fatalf("expected the client protocol version to be accepted, got %v", err)
		}
		// Close the session so its standing SSE stream does not keep the
		// test listener alive during cleanup.
		t.Cleanup(func() { _ = cs.Close() })
	})

	t.Run("protocol versions outside the set are rejected", func(t *testing.T) {
		fixture := newExtensionFixture(t, func(config *MCPServerConfig[any, any, any, any]) {
			config.MCPServing.ProtocolVersions = []string{"2000-01-01"}
		})
		cs, err := fixture.tryConnect(context.Background())
		if err == nil {
			_ = cs.Close()
			t.Fatal("expected initialize to be rejected by the protocol version guard")
		}
		if !strings.Contains(err.Error(), "unsupported MCP protocol version") {
			t.Fatalf("expected the protocol version guard error, got %v", err)
		}
	})

	t.Run("business receiving middlewares observe the final result", func(t *testing.T) {
		var sawEncoded atomic.Bool
		fixture := newExtensionFixture(t, func(config *MCPServerConfig[any, any, any, any]) {
			config.ToolErrorEncoder = extensionErrorEncoder
			config.ReceiveMiddlewares = []mcp.Middleware{
				func(next mcp.MethodHandler) mcp.MethodHandler {
					return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
						res, err := next(ctx, method, req)
						if callRes, ok := res.(*mcp.CallToolResult); ok && callRes.IsError &&
							callRes.Meta["code"] == "InternalError" {
							sawEncoded.Store(true)
						}
						return res, err
					}
				},
			}
		})
		cs := fixture.connect(t)

		if _, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
			Name:      "echo",
			Arguments: map[string]any{"name": "fail"},
		}); err != nil {
			t.Fatalf("expected a tool error result, got protocol error: %v", err)
		}
		if !sawEncoded.Load() {
			t.Fatal("expected the business middleware to observe the encoded error frame")
		}
	})
}

func TestMCPMethodFilters(t *testing.T) {
	fixture := newExtensionFixture(t, func(config *MCPServerConfig[any, any, any, any]) {
		config.MethodFilters = []mcpregisterv1.MethodFilter{
			func(registration mcpregisterv1.MethodRegistration) bool {
				return !registration.Metadata.Disabled
			},
		}
	})
	cs := fixture.connect(t)
	ctx := context.Background()

	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools failed: %v", err)
	}
	if len(tools.Tools) != 1 || tools.Tools[0].Name != "echo" {
		t.Fatalf("expected only the `echo` tool, got %+v", tools.Tools)
	}

	if _, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "danger"}); err == nil {
		t.Fatal("expected the pruned method to be rejected as an unknown tool")
	}
}

func TestNewHTTPServerTimeouts(t *testing.T) {
	timeouts := HTTPTimeouts{
		Read:       time.Second,
		Write:      2 * time.Second,
		Idle:       3 * time.Second,
		ReadHeader: 4 * time.Second,
	}
	srv := newHTTPServer("127.0.0.1:0", http.NewServeMux(), timeouts)

	if srv.Addr != "127.0.0.1:0" {
		t.Fatalf("unexpected address: %s", srv.Addr)
	}
	if srv.ReadTimeout != timeouts.Read || srv.WriteTimeout != timeouts.Write ||
		srv.IdleTimeout != timeouts.Idle || srv.ReadHeaderTimeout != timeouts.ReadHeader {
		t.Fatalf("unexpected timeouts: %+v", srv)
	}
}

// TestMCPLegacyPipelineWithoutExtensions pins the zero-value contract: with no
// control-flow extension configured, buildMCPControlConfig yields nil and the
// control middleware is not mounted, so the legacy pipeline is unchanged.
func TestMCPLegacyPipelineWithoutExtensions(t *testing.T) {
	fixture := newExtensionFixture(t, nil)
	if fixture.server.controlConfig != nil {
		t.Fatalf("expected no control config, got %+v", fixture.server.controlConfig)
	}
	cs := fixture.connect(t)

	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "echo",
		Arguments: map[string]any{"name": "hello"},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if res.IsError {
		t.Fatalf("expected success result, got tool error: %+v", res.Content)
	}
	structured, ok := res.StructuredContent.(map[string]any)
	if !ok || structured["reply"] != "echo: hello" {
		t.Fatalf("expected the legacy pipeline to serve calls, got %+v", res.StructuredContent)
	}
	if token, _ := structured["token"].(string); token != "" {
		t.Fatalf("expected no enriched token without enrichers, got %q", token)
	}
}

// extensionFailingRoute fails registration to exercise the buildServers error path.
type extensionFailingRoute struct{}

func (extensionFailingRoute) Register(*gin.Engine) error {
	return errors.New("extra route conflict")
}

func TestMCPExtraRouteRegisterError(t *testing.T) {
	config := NewMCPServerConfig[any, any, any, any]()
	config.MCPServing = NewMCPServingInfo()
	config.Healthz = false
	config.EnableMetrics = false
	config.EnableProfiling = false
	config.ExtraRoutes = []ExtraRouteRegistrar{extensionFailingRoute{}}

	s := config.Complete().NewMCPServer(context.Background(), &extensionHooks{
		registrations: extensionMethodRegistrations(),
	})
	if err := s.initBiz(); err != nil {
		t.Fatalf("initBiz failed: %v", err)
	}
	err := s.buildServers()
	if err == nil {
		t.Fatal("expected buildServers to fail on the extra route registration error")
	}
	if !strings.Contains(err.Error(), "failed to register extra route") {
		t.Fatalf("expected the wrap message, got %v", err)
	}
	if cause := cberrors.Cause(err); cause == nil || cause.Error() != "extra route conflict" {
		t.Fatalf("expected the registrar error to be preserved, got %v", err)
	}
}

// firstText requires the first content block and returns it as text, so broken
// preconditions surface as contextual failures instead of index panics.
func firstText(t *testing.T, content []mcp.Content) *mcp.TextContent {
	t.Helper()
	if len(content) == 0 {
		t.Fatal("expected at least one content block, got none")
	}
	text, ok := content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("expected the first content block to be text, got %T", content[0])
	}
	return text
}

// mcpInitializeRequestBody is a minimal single-message initialize request used
// by raw HTTP tests to exercise the Streamable HTTP handler without the SDK
// client.
const mcpInitializeRequestBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"raw-test","version":"v0.0.0"}}}`

func rawMCPPostRequest(t *testing.T, url string, configure func(*http.Request)) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(mcpInitializeRequestBody))
	if err != nil {
		t.Fatalf("build request failed: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if configure != nil {
		configure(req)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	return resp
}

func TestMCPStreamableHTTPOptions(t *testing.T) {
	t.Run("defaults keep SDK DNS rebinding and cross-origin protections", func(t *testing.T) {
		fixture := newExtensionFixture(t, nil)
		url := fixture.http.URL + "/mcp"

		resp := rawMCPPostRequest(t, url, func(req *http.Request) {
			req.Host = "evil.example"
		})
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected DNS rebinding protection to reject the external Host with 403, got %d", resp.StatusCode)
		}

		resp = rawMCPPostRequest(t, url, func(req *http.Request) {
			req.Header.Set("Origin", "https://evil.example")
		})
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected cross-origin protection to reject the external Origin with 403, got %d", resp.StatusCode)
		}

		resp = rawMCPPostRequest(t, url, func(req *http.Request) {
			req.Header.Set("Content-Type", "application/json; charset=utf-8")
		})
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnsupportedMediaType {
			t.Fatalf("expected Content-Type validation to reject parameters with 415, got %d", resp.StatusCode)
		}
	})

	t.Run("configured options are passed to the SDK handler", func(t *testing.T) {
		fixture := newExtensionFixture(t, func(config *MCPServerConfig[any, any, any, any]) {
			config.MCPServing.StreamableHTTPOptions = &mcp.StreamableHTTPOptions{
				DisableLocalhostProtection: true,
				JSONResponse:               true,
			}
		})
		url := fixture.http.URL + "/mcp"

		// Explicitly opting out of localhost protection allows the external Host
		// while JSONResponse yields a finite application/json response.
		resp := rawMCPPostRequest(t, url, func(req *http.Request) {
			req.Host = "evil.example"
		})
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatalf("failed to read response: %v", err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected external Host to pass with localhost protection disabled, got %d: %s", resp.StatusCode, body)
		}
		if got := resp.Header.Get("Content-Type"); got != "application/json" {
			t.Fatalf("expected JSONResponse=true to return application/json, got %q", got)
		}

		resp = rawMCPPostRequest(t, url, func(req *http.Request) {
			req.Header.Set("Origin", "https://evil.example")
		})
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected cross-origin protection to remain enabled, got %d", resp.StatusCode)
		}
	})

	t.Run("application CrossOriginProtection hook is honored", func(t *testing.T) {
		cop := http.NewCrossOriginProtection()
		if err := cop.AddTrustedOrigin("https://trusted.example"); err != nil {
			t.Fatalf("AddTrustedOrigin failed: %v", err)
		}
		fixture := newExtensionFixture(t, func(config *MCPServerConfig[any, any, any, any]) {
			config.MCPServing.StreamableHTTPOptions = &mcp.StreamableHTTPOptions{
				CrossOriginProtection: cop,
				JSONResponse:          true,
			}
		})

		resp := rawMCPPostRequest(t, fixture.http.URL+"/mcp", func(req *http.Request) {
			req.Header.Set("Origin", "https://trusted.example")
		})
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatalf("failed to read response: %v", err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected trusted origin to be accepted, got %d: %s", resp.StatusCode, body)
		}
	})
}
