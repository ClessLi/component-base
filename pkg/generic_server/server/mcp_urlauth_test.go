package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mcpcontrolv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/control/v1"
	mcpregisterv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/method_register/v1"
	tpvv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/transport/v1"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type urlauthDomainReq struct {
	Name string
}

type urlauthDomainResp struct {
	Reply   string
	Subject string
}

type urlauthWireReq struct {
	Name string `json:"name"`
}

type urlauthWireResp struct {
	Reply   string `json:"reply"`
	Subject string `json:"subject,omitempty"`
}

func urlauthDecoder(_ context.Context, req urlauthWireReq) (urlauthDomainReq, error) {
	return urlauthDomainReq{Name: req.Name}, nil
}

func urlauthEncoder(_ context.Context, resp urlauthDomainResp) (urlauthWireResp, error) {
	return urlauthWireResp{Reply: resp.Reply, Subject: resp.Subject}, nil
}

func urlauthEndpoint(ctx context.Context, req urlauthDomainReq) (urlauthDomainResp, error) {
	grant, ok := mcpcontrolv1.URLAuthGrantFromContext(ctx)
	if !ok {
		return urlauthDomainResp{}, &mcpcontrolv1.URLAuthRequirement{
			Scope:    "secure:write",
			Message:  "please sign in",
			Metadata: map[string]string{"tool": "secure_echo"},
		}
	}
	return urlauthDomainResp{Reply: "secure: " + req.Name, Subject: grant.Subject}, nil
}

func urlauthToolRegistrations() []mcpregisterv1.MethodRegistration {
	handler := tpvv1.NewToolHandler[urlauthWireReq, urlauthDomainReq, urlauthDomainResp, urlauthWireResp](
		urlauthEndpoint, urlauthDecoder, urlauthEncoder,
	)
	return []mcpregisterv1.MethodRegistration{
		mcpregisterv1.NewToolRegistration(
			"secure_echo",
			&mcp.Tool{Name: "secure_echo", Description: "requires URL authentication"},
			handler,
		).WithMetadata(mcpregisterv1.MethodMetadata{Group: "secure", Visibility: "write"}),
	}
}

// urlauthTestProvider is an in-memory authentication provider backing the
// integration tests: BuildURL returns an auth page URL carrying the state and
// Complete verifies a one-time authorization code and returns a grant.
type urlauthTestProvider struct {
	mu sync.Mutex

	buildCalls    atomic.Int32
	completeCalls atomic.Int32

	lastTx    mcpcontrolv1.URLAuthTransaction
	callbacks []mcpcontrolv1.URLAuthCallback
}

func (p *urlauthTestProvider) config(
	mode mcpcontrolv1.URLAuthMode,
	waitTimeout time.Duration,
) *mcpcontrolv1.URLAuthConfig {
	return &mcpcontrolv1.URLAuthConfig{
		Mode:          mode,
		PublicBaseURL: "https://mcp.example.com",
		WaitTimeout:   waitTimeout,
		PollInterval:  10 * time.Millisecond,
		StateTTL:      time.Minute,
		MaxAttempts:   2,
		BuildURL: func(_ context.Context, tx mcpcontrolv1.URLAuthTransaction) (string, error) {
			p.buildCalls.Add(1)
			p.mu.Lock()
			p.lastTx = tx
			p.mu.Unlock()
			return "https://auth.example/login?state=" + url.QueryEscape(tx.State), nil
		},
		Complete: func(
			_ context.Context,
			tx mcpcontrolv1.URLAuthTransaction,
			cb mcpcontrolv1.URLAuthCallback,
		) (*mcpcontrolv1.URLAuthGrant, error) {
			p.completeCalls.Add(1)
			p.mu.Lock()
			p.lastTx = tx
			p.callbacks = append(p.callbacks, cb)
			p.mu.Unlock()
			if cb.Query.Get("code") != "good-code" {
				return nil, errors.New("invalid authorization code")
			}
			return &mcpcontrolv1.URLAuthGrant{
				Subject:   "server-user",
				Scopes:    []string{tx.Scope},
				ExpiresAt: time.Now().Add(time.Minute),
				Claims:    map[string]any{"via": "callback"},
			}, nil
		},
	}
}

func (p *urlauthTestProvider) buildCount() int {
	return int(p.buildCalls.Load())
}

func (p *urlauthTestProvider) completeCount() int {
	return int(p.completeCalls.Load())
}

func (p *urlauthTestProvider) lastTransaction() mcpcontrolv1.URLAuthTransaction {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastTx
}

// urlauthElicitCapture records the server-initiated elicitation requests
// observed by the client.
type urlauthElicitCapture struct {
	mu     sync.Mutex
	calls  int
	params mcp.ElicitParams
}

func (c *urlauthElicitCapture) record(params *mcp.ElicitParams) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	if params != nil {
		c.params = *params
	}
}

func (c *urlauthElicitCapture) snapshot() (int, mcp.ElicitParams) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls, c.params
}

func (c *urlauthElicitCapture) count() int {
	calls, _ := c.snapshot()
	return calls
}

func urlauthURLClientOptions(
	capture *urlauthElicitCapture,
	handle func(context.Context, *mcp.ElicitParams) (*mcp.ElicitResult, error),
) *mcp.ClientOptions {
	return &mcp.ClientOptions{
		Capabilities: &mcp.ClientCapabilities{
			Elicitation: &mcp.ElicitationCapabilities{
				URL: &mcp.URLElicitationCapabilities{},
			},
		},
		ElicitationHandler: func(ctx context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			var params *mcp.ElicitParams
			if req != nil {
				params = req.Params
			}
			if capture != nil {
				capture.record(params)
			}
			return handle(ctx, params)
		},
	}
}

// urlauthProtocolTransport injects the test header and rewrites the initialize
// request protocol version. The SDK client default negotiates 2025-06-18 and
// does not expose ClientSessionOptions.protocolVersion, so tests targeting the
// 2025-11-25 error-retry flow rewrite the wire payload.
type urlauthProtocolTransport struct {
	base    http.RoundTripper
	version string
}

func (t *urlauthProtocolTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	clone := req.Clone(req.Context())
	clone.Header.Set("X-Token", "token-1")
	if clone.Body != nil {
		body, err := io.ReadAll(clone.Body)
		if err != nil {
			return nil, err
		}
		_ = clone.Body.Close()
		if t.version != "" && bytes.Contains(body, []byte(`"initialize"`)) {
			var payload map[string]any
			if json.Unmarshal(body, &payload) == nil {
				if method, _ := payload["method"].(string); method == "initialize" {
					if params, ok := payload["params"].(map[string]any); ok {
						params["protocolVersion"] = t.version
						if updated, marshalErr := json.Marshal(payload); marshalErr == nil {
							body = updated
						}
					}
				}
			}
		}
		clone.Body = io.NopCloser(bytes.NewReader(body))
		clone.ContentLength = int64(len(body))
		clone.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(body)), nil
		}
	}
	return base.RoundTrip(clone)
}

func urlauthStateFromURL(t *testing.T, raw string) string {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse URL %q failed: %v", raw, err)
	}
	state := parsed.Query().Get("state")
	if state == "" {
		t.Fatalf("URL %q does not carry a state", raw)
	}
	return state
}

func TestMCPURLAuthServerRequest(t *testing.T) {
	provider := &urlauthTestProvider{}
	fixture := newExtensionFixtureWithRegistrations(t, func(config *MCPServerConfig[any, any, any, any]) {
		config.ResultMetaEnhancers = extensionMetaEnhancers()
		config.URLAuth = provider.config(mcpcontrolv1.URLAuthModeServerRequest, 5*time.Second)
	}, urlauthToolRegistrations())

	type callbackOutcome struct {
		status       int
		cacheControl string
		body         string
	}
	var (
		cbMu   sync.Mutex
		cbSeen callbackOutcome
	)
	capture := &urlauthElicitCapture{}
	opts := urlauthURLClientOptions(capture, func(_ context.Context, params *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		if params == nil {
			return nil, errors.New("missing elicitation params")
		}
		parsed, err := url.Parse(params.URL)
		if err != nil {
			return nil, fmt.Errorf("parse elicitation URL: %w", err)
		}
		state := parsed.Query().Get("state")
		if state == "" {
			return nil, errors.New("elicitation URL is missing state")
		}
		callbackURL := fixture.http.URL + "/mcp/auth/callback?state=" +
			url.QueryEscape(state) + "&code=good-code"
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, callbackURL, nil)
		if err != nil {
			return nil, err
		}
		resp, err := fixture.http.Client().Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		cbMu.Lock()
		cbSeen = callbackOutcome{
			status:       resp.StatusCode,
			cacheControl: resp.Header.Get("Cache-Control"),
			body:         string(body),
		}
		cbMu.Unlock()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("callback returned %d: %s", resp.StatusCode, body)
		}
		return &mcp.ElicitResult{Action: "accept"}, nil
	})
	cs := fixture.connectWith(t, opts)

	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "secure_echo",
		Arguments: map[string]any{"name": "hello"},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if res.IsError {
		t.Fatalf("expected success after URL auth, got tool error: %+v", res.Content)
	}
	structured, ok := res.StructuredContent.(map[string]any)
	if !ok || structured["reply"] != "secure: hello" || structured["subject"] != "server-user" {
		t.Fatalf("unexpected structured content: %+v", res.StructuredContent)
	}
	if got := res.Meta["elapsed"]; got != "2ms" {
		t.Fatalf("expected A3 meta elapsed, got %v", got)
	}
	if got := res.Meta["framework"]; got != "component-base" {
		t.Fatalf("expected A3 meta framework, got %v", got)
	}

	calls, params := capture.snapshot()
	if calls != 1 {
		t.Fatalf("expected exactly one elicitation request, got %d", calls)
	}
	if params.Mode != "url" || params.Message != "please sign in" ||
		params.ElicitationID == "" ||
		!strings.HasPrefix(params.URL, "https://auth.example/login?state=") {
		t.Fatalf("unexpected elicitation params: %+v", params)
	}
	if provider.buildCount() != 1 || provider.completeCount() != 1 {
		t.Fatalf("expected one build and one complete call, got build=%d complete=%d",
			provider.buildCount(), provider.completeCount())
	}
	tx := provider.lastTransaction()
	if tx.Scope != "secure:write" || tx.Metadata["tool"] != "secure_echo" {
		t.Fatalf("unexpected transaction snapshot: %+v", tx)
	}
	if !strings.HasPrefix(tx.CallbackURL, "https://mcp.example.com/mcp/auth/callback?state=") {
		t.Fatalf("unexpected callback URL: %q", tx.CallbackURL)
	}

	cbMu.Lock()
	seen := cbSeen
	cbMu.Unlock()
	if seen.status != http.StatusOK || seen.cacheControl != "no-store" {
		t.Fatalf("unexpected callback response: %+v", seen)
	}
	state := urlauthStateFromURL(t, params.URL)
	if strings.Contains(seen.body, state) || strings.Contains(seen.body, "good-code") {
		t.Fatalf("callback page must not echo query data: %s", seen.body)
	}

	// A replayed callback must be rejected because state is single-use.
	replayReq, err := http.NewRequestWithContext(context.Background(), http.MethodGet,
		fixture.http.URL+"/mcp/auth/callback?state="+url.QueryEscape(state)+"&code=good-code", nil)
	if err != nil {
		t.Fatalf("failed to build replay request: %v", err)
	}
	replayResp, err := fixture.http.Client().Do(replayReq)
	if err != nil {
		t.Fatalf("replay callback request failed: %v", err)
	}
	replayBody, _ := io.ReadAll(replayResp.Body)
	_ = replayResp.Body.Close()
	if replayResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected replayed callback to be rejected with 404, got %d: %s",
			replayResp.StatusCode, replayBody)
	}

	// The cached grant is reused by follow-up calls in the same session.
	res2, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "secure_echo",
		Arguments: map[string]any{"name": "hello"},
	})
	if err != nil {
		t.Fatalf("second CallTool failed: %v", err)
	}
	if res2.IsError {
		t.Fatalf("expected second call to reuse the grant, got tool error: %+v", res2.Content)
	}
	structured2, ok := res2.StructuredContent.(map[string]any)
	if !ok || structured2["reply"] != "secure: hello" || structured2["subject"] != "server-user" {
		t.Fatalf("unexpected second structured content: %+v", res2.StructuredContent)
	}
	if capture.count() != 1 || provider.buildCount() != 1 || provider.completeCount() != 1 {
		t.Fatalf("expected cached grant reuse, got elicit=%d build=%d complete=%d",
			capture.count(), provider.buildCount(), provider.completeCount())
	}
}

func TestMCPURLAuthServerRequestDecline(t *testing.T) {
	provider := &urlauthTestProvider{}
	fixture := newExtensionFixtureWithRegistrations(t, func(config *MCPServerConfig[any, any, any, any]) {
		config.ToolErrorEncoder = extensionErrorEncoder
		config.ResultMetaEnhancers = extensionMetaEnhancers()
		config.URLAuth = provider.config(mcpcontrolv1.URLAuthModeServerRequest, time.Second)
	}, urlauthToolRegistrations())

	capture := &urlauthElicitCapture{}
	opts := urlauthURLClientOptions(capture, func(context.Context, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "decline"}, nil
	})
	cs := fixture.connectWith(t, opts)

	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "secure_echo",
		Arguments: map[string]any{"name": "hello"},
	})
	if err != nil {
		t.Fatalf("expected an encoded tool error result, got protocol error: %v", err)
	}
	if res == nil || !res.IsError {
		t.Fatalf("expected IsError=true after decline, got %+v", res)
	}
	if text := firstText(t, res.Content); !strings.Contains(text.Text, "URL authentication declined") {
		t.Fatalf("unexpected error content: %q", text.Text)
	}
	if got := res.Meta["code"]; got != "InternalError" {
		t.Fatalf("expected A2 encoded meta, got %v", got)
	}
	if _, ok := res.Meta["elapsed"]; ok {
		t.Fatalf("A3 must not run on authentication failures, got meta %+v", res.Meta)
	}
	if provider.buildCount() != 1 || provider.completeCount() != 0 {
		t.Fatalf("unexpected hook counts after decline: build=%d complete=%d",
			provider.buildCount(), provider.completeCount())
	}
	if capture.count() != 1 {
		t.Fatalf("expected one elicitation request, got %d", capture.count())
	}
}

func TestMCPURLAuthErrorRetry(t *testing.T) {
	provider := &urlauthTestProvider{}
	fixture := newExtensionFixtureWithRegistrations(t, func(config *MCPServerConfig[any, any, any, any]) {
		config.ResultMetaEnhancers = extensionMetaEnhancers()
		config.URLAuth = provider.config(mcpcontrolv1.URLAuthModeAuto, time.Second)
	}, urlauthToolRegistrations())

	transport := &urlauthProtocolTransport{base: http.DefaultTransport, version: "2025-11-25"}
	cs := fixture.connectWithTransport(t, nil, transport)
	callTool := func() (*mcp.CallToolResult, error) {
		return cs.CallTool(context.Background(), &mcp.CallToolParams{
			Name:      "secure_echo",
			Arguments: map[string]any{"name": "hello"},
		})
	}

	decodeElicitations := func(err error) []*mcp.ElicitParams {
		t.Helper()
		var rpcErr *jsonrpc.Error
		if !errors.As(err, &rpcErr) {
			t.Fatalf("expected a JSON-RPC wire error, got %T: %v", err, err)
		}
		if rpcErr.Code != mcp.CodeURLElicitationRequired {
			t.Fatalf("expected error code %d, got %d (%s)",
				mcp.CodeURLElicitationRequired, rpcErr.Code, rpcErr.Message)
		}
		var data struct {
			Elicitations []*mcp.ElicitParams `json:"elicitations"`
		}
		if unmarshalErr := json.Unmarshal(rpcErr.Data, &data); unmarshalErr != nil {
			t.Fatalf("failed to decode error data %s: %v", rpcErr.Data, unmarshalErr)
		}
		if len(data.Elicitations) != 1 {
			t.Fatalf("expected one elicitation descriptor, got %d", len(data.Elicitations))
		}
		return data.Elicitations
	}

	_, err := callTool()
	if err == nil {
		t.Fatal("expected -32042 URL elicitation required error on the first call")
	}
	first := decodeElicitations(err)[0]
	if first.Mode != "url" || first.Message != "please sign in" ||
		first.ElicitationID == "" ||
		!strings.HasPrefix(first.URL, "https://auth.example/login?state=") {
		t.Fatalf("unexpected elicitation descriptor: %+v", first)
	}
	if provider.buildCount() != 1 || provider.completeCount() != 0 {
		t.Fatalf("unexpected hook counts after first -32042: build=%d complete=%d",
			provider.buildCount(), provider.completeCount())
	}

	// Retrying while the transaction is still pending reuses the same
	// transaction and returns the same elicitation descriptor.
	_, err = callTool()
	if err == nil {
		t.Fatal("expected -32042 to repeat while the transaction is pending")
	}
	second := decodeElicitations(err)[0]
	if second.ElicitationID != first.ElicitationID || second.URL != first.URL {
		t.Fatalf("expected pending transaction reuse, got %+v", second)
	}
	if provider.buildCount() != 1 {
		t.Fatalf("expected the pending transaction to avoid rebuilding the URL, got build=%d",
			provider.buildCount())
	}

	// Simulate the browser completing authentication through the callback route.
	tx := provider.lastTransaction()
	callbackURL := fixture.http.URL + "/mcp/auth/callback?state=" +
		url.QueryEscape(tx.State) + "&code=good-code"
	resp, err := fixture.http.Client().Get(callbackURL)
	if err != nil {
		t.Fatalf("callback request failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected callback 200, got %d: %s", resp.StatusCode, body)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("expected no-store callback response, got %q", cc)
	}
	if strings.Contains(string(body), tx.State) || strings.Contains(string(body), "good-code") {
		t.Fatalf("callback page must not echo sensitive query data: %s", body)
	}
	if provider.completeCount() != 1 {
		t.Fatalf("expected Complete to run once, got %d", provider.completeCount())
	}

	// The client retries in the same session and now receives the grant.
	res, err := callTool()
	if err != nil {
		t.Fatalf("CallTool after callback failed: %v", err)
	}
	if res.IsError {
		t.Fatalf("expected success after authentication, got tool error: %+v", res.Content)
	}
	structured, ok := res.StructuredContent.(map[string]any)
	if !ok || structured["reply"] != "secure: hello" || structured["subject"] != "server-user" {
		t.Fatalf("unexpected structured content: %+v", res.StructuredContent)
	}
	if got := res.Meta["elapsed"]; got != "2ms" {
		t.Fatalf("expected A3 meta on the final successful result, got %v", got)
	}
	if provider.buildCount() != 1 || provider.completeCount() != 1 {
		t.Fatalf("expected no duplicate hooks after retry: build=%d complete=%d",
			provider.buildCount(), provider.completeCount())
	}
}

func TestMCPURLAuthRoutesAndValidation(t *testing.T) {
	t.Run("unconfigured keeps the callback route absent", func(t *testing.T) {
		fixture := newExtensionFixture(t, nil)
		if fixture.server.urlauthCoordinator != nil {
			t.Fatal("expected no URL auth coordinator without configuration")
		}
		resp, err := fixture.http.Client().Get(fixture.http.URL + "/mcp/auth/callback?state=abc")
		if err != nil {
			t.Fatalf("callback request failed: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("expected 404 without URL auth configuration, got %d", resp.StatusCode)
		}
	})

	t.Run("default callback path derives from the MCP path", func(t *testing.T) {
		provider := &urlauthTestProvider{}
		fixture := newExtensionFixtureWithRegistrations(t, func(config *MCPServerConfig[any, any, any, any]) {
			config.MCPServing.MCPPath = "/custom-mcp"
			config.URLAuth = provider.config(mcpcontrolv1.URLAuthModeErrorRetry, time.Second)
			config.URLAuth.CallbackPath = ""
		}, urlauthToolRegistrations())
		if fixture.server.urlauthCoordinator == nil {
			t.Fatal("expected URL auth coordinator to be created")
		}
		if got := fixture.server.urlauthCoordinator.Config().CallbackPath; got != "/custom-mcp/auth/callback" {
			t.Fatalf("unexpected derived callback path: %q", got)
		}

		req, err := http.NewRequestWithContext(context.Background(), http.MethodPut,
			fixture.http.URL+"/custom-mcp/auth/callback", nil)
		if err != nil {
			t.Fatalf("failed to build PUT request: %v", err)
		}
		resp, err := fixture.http.Client().Do(req)
		if err != nil {
			t.Fatalf("PUT callback request failed: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("expected 405 from the callback route, got %d", resp.StatusCode)
		}
		if allow := resp.Header.Get("Allow"); allow != "GET, POST" {
			t.Fatalf("unexpected Allow header: %q", allow)
		}
	})

	t.Run("callback path equal to the MCP path is rejected", func(t *testing.T) {
		provider := &urlauthTestProvider{}
		s := newURLAuthBareServer(t, func(config *MCPServerConfig[any, any, any, any]) {
			cfg := provider.config(mcpcontrolv1.URLAuthModeErrorRetry, time.Second)
			cfg.CallbackPath = config.MCPServing.MCPPath
			config.URLAuth = cfg
		})
		err := s.buildServers()
		if err == nil || !strings.Contains(err.Error(), "must differ from the MCP endpoint path") {
			t.Fatalf("expected callback path conflict error, got %v", err)
		}
	})

	t.Run("wait timeout above HTTP write timeout is rejected", func(t *testing.T) {
		provider := &urlauthTestProvider{}
		s := newURLAuthBareServer(t, func(config *MCPServerConfig[any, any, any, any]) {
			config.HTTPTimeouts.Write = 100 * time.Millisecond
			config.URLAuth = provider.config(mcpcontrolv1.URLAuthModeServerRequest, time.Second)
		})
		err := s.buildServers()
		if err == nil || !strings.Contains(err.Error(), "exceeds HTTP write timeout") {
			t.Fatalf("expected HTTP write timeout conflict error, got %v", err)
		}
	})

	t.Run("error-retry tolerates a short HTTP write timeout", func(t *testing.T) {
		provider := &urlauthTestProvider{}
		s := newURLAuthBareServer(t, func(config *MCPServerConfig[any, any, any, any]) {
			config.HTTPTimeouts.Write = 100 * time.Millisecond
			config.URLAuth = provider.config(mcpcontrolv1.URLAuthModeErrorRetry, time.Second)
		})
		if err := s.buildServers(); err != nil {
			t.Fatalf("expected error-retry mode to allow a short write timeout, got %v", err)
		}
		if s.urlauthCoordinator == nil {
			t.Fatal("expected the URL auth coordinator to be created")
		}
	})

	t.Run("invalid URL auth configuration fails server build", func(t *testing.T) {
		s := newURLAuthBareServer(t, func(config *MCPServerConfig[any, any, any, any]) {
			config.URLAuth = &mcpcontrolv1.URLAuthConfig{Mode: mcpcontrolv1.URLAuthModeErrorRetry}
		})
		err := s.buildServers()
		if err == nil || !strings.Contains(err.Error(), "failed to initialize MCP URL auth coordinator") {
			t.Fatalf("expected coordinator initialization error, got %v", err)
		}
	})
}

func TestMCPURLAuthShutdownWakesWaitingCall(t *testing.T) {
	provider := &urlauthTestProvider{}
	fixture := newExtensionFixtureWithRegistrations(t, func(config *MCPServerConfig[any, any, any, any]) {
		config.URLAuth = provider.config(mcpcontrolv1.URLAuthModeServerRequest, 10*time.Second)
	}, urlauthToolRegistrations())

	elicitCalled := make(chan struct{})
	var once sync.Once
	opts := urlauthURLClientOptions(nil, func(context.Context, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		once.Do(func() { close(elicitCalled) })
		return &mcp.ElicitResult{Action: "accept"}, nil
	})
	cs := fixture.connectWith(t, opts)

	type callOutcome struct {
		res *mcp.CallToolResult
		err error
	}
	done := make(chan callOutcome, 1)
	go func() {
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
			Name:      "secure_echo",
			Arguments: map[string]any{"name": "hello"},
		})
		done <- callOutcome{res: res, err: err}
	}()

	select {
	case <-elicitCalled:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for the elicitation request")
	}
	// Let the server enter the waiting phase before shutting down.
	time.Sleep(50 * time.Millisecond)
	fixture.server.shutdownURLAuthCoordinator()

	select {
	case out := <-done:
		if out.err != nil {
			t.Fatalf("expected an encoded tool error result, got protocol error: %v", out.err)
		}
		if out.res == nil || !out.res.IsError {
			t.Fatalf("expected IsError=true after coordinator shutdown, got %+v", out.res)
		}
		if text := firstText(t, out.res.Content); !strings.Contains(text.Text, "URL authentication closed") {
			t.Fatalf("unexpected error content after shutdown: %q", text.Text)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("tools/call did not wake after coordinator shutdown")
	}
}

func newURLAuthBareServer(
	t *testing.T,
	configure func(*MCPServerConfig[any, any, any, any]),
) *GenericMCPServer[any, any, any, any] {
	t.Helper()
	config := NewMCPServerConfig[any, any, any, any]()
	config.MCPServing = NewMCPServingInfo()
	config.Healthz = false
	config.EnableMetrics = false
	config.EnableProfiling = false
	if configure != nil {
		configure(config)
	}
	s := config.Complete().NewMCPServer(context.Background(), &extensionHooks{
		registrations: extensionMethodRegistrations(),
	})
	if err := s.initBiz(); err != nil {
		t.Fatalf("initBiz failed: %v", err)
	}
	t.Cleanup(func() { s.shutdownURLAuthCoordinator() })
	return s
}
