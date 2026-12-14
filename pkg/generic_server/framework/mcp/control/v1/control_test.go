package v1

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ctxKey is the context key type used by the test enrichers.
type ctxKey string

// sdkErrorFrame is the golden JSON frame the SDK builds for a tool handler
// error (see toolForErr in mcp/server.go): text content plus IsError.
const sdkErrorFrame = `{"content":[{"type":"text","text":"boom"}],"isError":true}`

// newCallToolRequest builds a minimal tools/call request carrying transport
// metadata in Extra, mirroring what the SDK fills for streamable HTTP POSTs.
func newCallToolRequest() *mcp.CallToolRequest {
	return &mcp.CallToolRequest{
		Params: &mcp.CallToolParamsRaw{Name: "echo"},
		Extra: &mcp.RequestExtra{
			Header: http.Header{"X-Token": []string{"token-1"}},
		},
	}
}

// newInitializeRequest builds a server-side initialize request for the given
// protocol version (the server direction has no exported type alias).
func newInitializeRequest(version string) mcp.Request {
	return &mcp.ServerRequest[*mcp.InitializeParams]{
		Params: &mcp.InitializeParams{ProtocolVersion: version},
	}
}

// newToolResult builds a canonical non-error tool result.
func newToolResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// sdkErrorResult mimics the frame built by the SDK tool error path.
func sdkErrorResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
		IsError: true,
	}
}

func TestConfigEmpty(t *testing.T) {
	var nilConfig *Config
	if !nilConfig.Empty() {
		t.Fatal("nil config must be empty")
	}
	if !(&Config{}).Empty() {
		t.Fatal("zero config must be empty")
	}

	notEmpty := []*Config{
		{RequestCtxEnrichers: []RequestCtxEnricher{
			func(ctx context.Context, _ *mcp.CallToolRequest) (context.Context, error) { return ctx, nil },
		}},
		{ToolErrorEncoder: func(context.Context, *mcp.CallToolRequest, error) *mcp.CallToolResult { return nil }},
		{ResultMetaEnhancers: []ResultMetaEnhancer{
			func(_ context.Context, _ *mcp.CallToolRequest, res *mcp.CallToolResult) *mcp.CallToolResult {
				return res
			},
		}},
		{ProtocolVersions: []string{"2025-06-18"}},
	}
	for i, config := range notEmpty {
		if config.Empty() {
			t.Fatalf("case %d: expected a non-empty config", i)
		}
	}
}

func TestReceivingMiddlewarePassthrough(t *testing.T) {
	t.Run("nil config passes calls through", func(t *testing.T) {
		handler := NewReceivingMiddleware(nil)(func(_ context.Context, method string, _ mcp.Request) (mcp.Result, error) {
			if method != methodToolsCall {
				t.Fatalf("unexpected method %q", method)
			}
			return newToolResult("ok"), nil
		})
		res, err := handler(context.Background(), methodToolsCall, newCallToolRequest())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.(*mcp.CallToolResult).Content[0].(*mcp.TextContent).Text != "ok" {
			t.Fatalf("expected the handler result, got %+v", res)
		}
	})

	t.Run("unrelated methods are not intercepted", func(t *testing.T) {
		config := &Config{RequestCtxEnrichers: []RequestCtxEnricher{
			func(ctx context.Context, _ *mcp.CallToolRequest) (context.Context, error) {
				t.Error("enricher must not run for non tools/call methods")
				return ctx, nil
			},
		}}
		var called bool
		handler := NewReceivingMiddleware(config)(func(_ context.Context, method string, _ mcp.Request) (mcp.Result, error) {
			called = true
			if method != "tools/list" {
				t.Fatalf("unexpected method %q", method)
			}
			return &mcp.ListToolsResult{}, nil
		})
		if _, err := handler(context.Background(), "tools/list", newCallToolRequest()); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !called {
			t.Fatal("expected the next handler to be invoked")
		}
	})
}

func TestRequestCtxEnrichers(t *testing.T) {
	t.Run("enrichers run in order and thread the context", func(t *testing.T) {
		var order []string
		config := &Config{RequestCtxEnrichers: []RequestCtxEnricher{
			func(ctx context.Context, req *mcp.CallToolRequest) (context.Context, error) {
				order = append(order, "first")
				if got := req.Extra.Header.Get("X-Token"); got != "token-1" {
					t.Errorf("expected the header from request extra, got %q", got)
				}
				return context.WithValue(ctx, ctxKey("first"), true), nil
			},
			func(ctx context.Context, _ *mcp.CallToolRequest) (context.Context, error) {
				order = append(order, "second")
				if ctx.Value(ctxKey("first")) != true {
					t.Error("expected the first enricher value on the context")
				}
				return context.WithValue(ctx, ctxKey("second"), true), nil
			},
		}}

		handler := NewReceivingMiddleware(config)(func(ctx context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
			if ctx.Value(ctxKey("first")) != true || ctx.Value(ctxKey("second")) != true {
				t.Error("expected both enriched values on the handler context")
			}
			return newToolResult("ok"), nil
		})

		if _, err := handler(context.Background(), methodToolsCall, newCallToolRequest()); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got := strings.Join(order, ","); got != "first,second" {
			t.Fatalf("unexpected enricher order: %s", got)
		}
	})

	t.Run("enricher failure short-circuits", func(t *testing.T) {
		var secondCalled, nextCalled bool
		config := &Config{RequestCtxEnrichers: []RequestCtxEnricher{
			func(context.Context, *mcp.CallToolRequest) (context.Context, error) {
				return nil, errors.New("denied")
			},
			func(ctx context.Context, _ *mcp.CallToolRequest) (context.Context, error) {
				secondCalled = true
				return ctx, nil
			},
		}}
		handler := NewReceivingMiddleware(config)(func(context.Context, string, mcp.Request) (mcp.Result, error) {
			nextCalled = true
			return newToolResult("ok"), nil
		})

		_, err := handler(context.Background(), methodToolsCall, newCallToolRequest())
		if err == nil || !strings.Contains(err.Error(), "denied") {
			t.Fatalf("expected the enricher error, got %v", err)
		}
		if secondCalled {
			t.Fatal("expected later enrichers to be skipped")
		}
		if nextCalled {
			t.Fatal("expected the handler to be skipped")
		}
	})
}

func TestToolErrorEncoding(t *testing.T) {
	// newNext mirrors the SDK dispatch path: the transport adapter reports the
	// pipeline error via EncodeToolError and keeps returning the error, so the
	// SDK ends up building its default error frame.
	newNext := func(adapterErr error) mcp.MethodHandler {
		return func(ctx context.Context, _ string, req mcp.Request) (mcp.Result, error) {
			callReq, ok := req.(*mcp.CallToolRequest)
			if !ok {
				t.Fatalf("unexpected request type %T", req)
			}
			EncodeToolError(ctx, callReq, adapterErr)
			return sdkErrorResult(adapterErr.Error()), nil
		}
	}

	t.Run("no encoder keeps the SDK frame byte-for-byte", func(t *testing.T) {
		config := &Config{RequestCtxEnrichers: []RequestCtxEnricher{
			func(ctx context.Context, _ *mcp.CallToolRequest) (context.Context, error) { return ctx, nil },
		}}

		res, err := NewReceivingMiddleware(config)(newNext(errors.New("boom")))(
			context.Background(), methodToolsCall, newCallToolRequest(),
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		encoded, err := json.Marshal(res)
		if err != nil {
			t.Fatalf("failed to marshal result: %v", err)
		}
		if string(encoded) != sdkErrorFrame {
			t.Fatalf("expected the SDK default frame unchanged, got %s", encoded)
		}
	})

	t.Run("encoder replaces the SDK error frame", func(t *testing.T) {
		config := &Config{ToolErrorEncoder: func(_ context.Context, _ *mcp.CallToolRequest, err error) *mcp.CallToolResult {
			return &mcp.CallToolResult{
				Meta:    mcp.Meta{"code": 500, "traceId": "trace-1"},
				Content: []mcp.Content{&mcp.TextContent{Text: "encoded: " + err.Error()}},
				IsError: true,
			}
		}}

		res, err := NewReceivingMiddleware(config)(newNext(errors.New("boom")))(
			context.Background(), methodToolsCall, newCallToolRequest(),
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		callRes, ok := res.(*mcp.CallToolResult)
		if !ok {
			t.Fatalf("expected a CallToolResult, got %T", res)
		}
		if !callRes.IsError {
			t.Fatal("expected IsError=true on the encoded frame")
		}
		if got := callRes.Meta["code"]; got != 500 {
			t.Fatalf("unexpected meta code: %v", got)
		}
		if got := callRes.Meta["traceId"]; got != "trace-1" {
			t.Fatalf("unexpected meta traceId: %v", got)
		}
		if got := firstText(t, callRes.Content).Text; got != "encoded: boom" {
			t.Fatalf("unexpected content text: %q", got)
		}
		if callRes.StructuredContent != nil {
			t.Fatalf("encoded frame must not set structuredContent, got %+v", callRes.StructuredContent)
		}
	})

	t.Run("nil encoder result keeps the SDK frame", func(t *testing.T) {
		var encoded int
		config := &Config{ToolErrorEncoder: func(context.Context, *mcp.CallToolRequest, error) *mcp.CallToolResult {
			encoded++
			return nil
		}}

		res, err := NewReceivingMiddleware(config)(newNext(errors.New("boom")))(
			context.Background(), methodToolsCall, newCallToolRequest(),
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if encoded != 1 {
			t.Fatalf("expected the encoder to run exactly once, got %d", encoded)
		}
		frame, err := json.Marshal(res)
		if err != nil {
			t.Fatalf("failed to marshal result: %v", err)
		}
		if string(frame) != sdkErrorFrame {
			t.Fatalf("expected the SDK default frame, got %s", frame)
		}
	})

	t.Run("protocol errors bypass the encoder", func(t *testing.T) {
		var encoded int
		config := &Config{ToolErrorEncoder: func(context.Context, *mcp.CallToolRequest, error) *mcp.CallToolResult {
			encoded++
			return &mcp.CallToolResult{IsError: true}
		}}
		protocolErr := errors.New("protocol failure")
		handler := NewReceivingMiddleware(config)(func(context.Context, string, mcp.Request) (mcp.Result, error) {
			return nil, protocolErr
		})

		res, err := handler(context.Background(), methodToolsCall, newCallToolRequest())
		if !errors.Is(err, protocolErr) {
			t.Fatalf("expected the protocol error to be returned as is, got %v", err)
		}
		if res != nil {
			t.Fatalf("expected a nil result on the protocol error path, got %+v", res)
		}
		if encoded != 0 {
			t.Fatalf("expected the encoder not to run, got %d calls", encoded)
		}
	})
}

func TestEncodeToolError(t *testing.T) {
	req := newCallToolRequest()

	t.Run("no-op without the middleware state", func(t *testing.T) {
		// Must not panic when the control-flow middleware is not mounted.
		EncodeToolError(context.Background(), req, errors.New("boom"))
	})

	t.Run("no-op without an encoder", func(t *testing.T) {
		state := &callState{config: &Config{}}
		ctx := context.WithValue(context.Background(), callStateKey{}, state)
		EncodeToolError(ctx, req, errors.New("boom"))
		if state.toolErrorResult != nil {
			t.Fatalf("expected no stashed result, got %+v", state.toolErrorResult)
		}
	})

	t.Run("stores the encoder result", func(t *testing.T) {
		want := &mcp.CallToolResult{IsError: true}
		state := &callState{config: &Config{
			ToolErrorEncoder: func(context.Context, *mcp.CallToolRequest, error) *mcp.CallToolResult { return want },
		}}
		ctx := context.WithValue(context.Background(), callStateKey{}, state)
		EncodeToolError(ctx, req, errors.New("boom"))
		if state.toolErrorResult != want {
			t.Fatalf("expected the encoder result to be stashed, got %+v", state.toolErrorResult)
		}
	})
}

func TestResultMetaEnhancement(t *testing.T) {
	t.Run("skips error results", func(t *testing.T) {
		var calls int
		config := &Config{ResultMetaEnhancers: []ResultMetaEnhancer{
			func(_ context.Context, _ *mcp.CallToolRequest, res *mcp.CallToolResult) *mcp.CallToolResult {
				calls++
				return res
			},
		}}
		handler := NewReceivingMiddleware(config)(func(context.Context, string, mcp.Request) (mcp.Result, error) {
			return sdkErrorResult("boom"), nil
		})

		if _, err := handler(context.Background(), methodToolsCall, newCallToolRequest()); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if calls != 0 {
			t.Fatalf("expected enhancers to skip error results, got %d calls", calls)
		}
	})

	t.Run("merges in place when the enhancer mutates the canonical result", func(t *testing.T) {
		config := &Config{ResultMetaEnhancers: []ResultMetaEnhancer{
			func(_ context.Context, _ *mcp.CallToolRequest, res *mcp.CallToolResult) *mcp.CallToolResult {
				if res.Meta == nil {
					res.Meta = mcp.Meta{}
				}
				res.Meta["elapsed"] = "1ms"
				return res
			},
		}}
		canonical := newToolResult("ok")
		handler := NewReceivingMiddleware(config)(func(context.Context, string, mcp.Request) (mcp.Result, error) {
			return canonical, nil
		})

		res, err := handler(context.Background(), methodToolsCall, newCallToolRequest())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.(*mcp.CallToolResult) != canonical {
			t.Fatal("expected the canonical instance to be returned")
		}
		if got := canonical.Meta["elapsed"]; got != "1ms" {
			t.Fatalf("unexpected meta elapsed: %v", got)
		}
	})

	t.Run("merges only meta from a new instance", func(t *testing.T) {
		canonical := newToolResult("ok")
		canonical.Meta = mcp.Meta{"cache": "hit"}
		replacement := &mcp.CallToolResult{
			Meta:              mcp.Meta{"newToken": "token-2", "cache": "miss"},
			Content:           []mcp.Content{&mcp.TextContent{Text: "replaced"}},
			StructuredContent: map[string]any{"replaced": true},
		}
		config := &Config{ResultMetaEnhancers: []ResultMetaEnhancer{
			func(_ context.Context, _ *mcp.CallToolRequest, _ *mcp.CallToolResult) *mcp.CallToolResult {
				return replacement
			},
		}}
		handler := NewReceivingMiddleware(config)(func(context.Context, string, mcp.Request) (mcp.Result, error) {
			return canonical, nil
		})

		res, err := handler(context.Background(), methodToolsCall, newCallToolRequest())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		got := res.(*mcp.CallToolResult)
		if got != canonical {
			t.Fatal("expected the canonical instance to be returned")
		}
		if text := firstText(t, got.Content).Text; text != "ok" {
			t.Fatalf("expected the canonical content to survive, got %q", text)
		}
		if got.StructuredContent != nil {
			t.Fatalf("expected structured content to remain unset, got %+v", got.StructuredContent)
		}
		if got.Meta["cache"] != "miss" {
			t.Fatalf("expected last write to win for `cache`, got %v", got.Meta["cache"])
		}
		if got.Meta["newToken"] != "token-2" {
			t.Fatalf("expected the new meta key to be merged, got %+v", got.Meta)
		}
	})

	t.Run("nil return keeps the previous result", func(t *testing.T) {
		canonical := newToolResult("ok")
		config := &Config{ResultMetaEnhancers: []ResultMetaEnhancer{
			func(context.Context, *mcp.CallToolRequest, *mcp.CallToolResult) *mcp.CallToolResult {
				return nil
			},
		}}
		handler := NewReceivingMiddleware(config)(func(context.Context, string, mcp.Request) (mcp.Result, error) {
			return canonical, nil
		})

		res, err := handler(context.Background(), methodToolsCall, newCallToolRequest())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.(*mcp.CallToolResult) != canonical {
			t.Fatal("expected the canonical result to be kept")
		}
		if canonical.Meta != nil {
			t.Fatalf("expected no meta to be added, got %+v", canonical.Meta)
		}
	})

	t.Run("enhancers run in order and later keys win", func(t *testing.T) {
		config := &Config{ResultMetaEnhancers: []ResultMetaEnhancer{
			func(_ context.Context, _ *mcp.CallToolRequest, res *mcp.CallToolResult) *mcp.CallToolResult {
				if res.Meta == nil {
					res.Meta = mcp.Meta{}
				}
				res.Meta["order"] = "first"
				return res
			},
			func(_ context.Context, _ *mcp.CallToolRequest, res *mcp.CallToolResult) *mcp.CallToolResult {
				if res.Meta["order"] != "first" {
					t.Errorf("expected to observe the first enhancer key, got %v", res.Meta["order"])
				}
				res.Meta["order"] = "second"
				return res
			},
		}}
		handler := NewReceivingMiddleware(config)(func(context.Context, string, mcp.Request) (mcp.Result, error) {
			return newToolResult("ok"), nil
		})

		res, err := handler(context.Background(), methodToolsCall, newCallToolRequest())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got := res.(*mcp.CallToolResult).Meta["order"]; got != "second" {
			t.Fatalf("expected the later enhancer to win, got %v", got)
		}
	})
}

func TestProtocolVersionGuard(t *testing.T) {
	newHandler := func(called *bool) mcp.MethodHandler {
		return func(context.Context, string, mcp.Request) (mcp.Result, error) {
			*called = true
			return newToolResult("ok"), nil
		}
	}

	t.Run("accepts a configured version", func(t *testing.T) {
		config := &Config{ProtocolVersions: []string{"2024-11-05", "2025-06-18"}}
		var called bool
		handler := NewReceivingMiddleware(config)(newHandler(&called))

		if _, err := handler(context.Background(), methodInitialize, newInitializeRequest("2025-06-18")); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !called {
			t.Fatal("expected the next handler to be invoked")
		}
	})

	t.Run("rejects a version outside the set", func(t *testing.T) {
		config := &Config{ProtocolVersions: []string{"2025-06-18"}}
		var called bool
		handler := NewReceivingMiddleware(config)(newHandler(&called))

		_, err := handler(context.Background(), methodInitialize, newInitializeRequest("2000-01-01"))
		if err == nil || !strings.Contains(err.Error(), "unsupported MCP protocol version") {
			t.Fatalf("expected the protocol version error, got %v", err)
		}
		if called {
			t.Fatal("expected the next handler to be skipped")
		}
	})

	t.Run("empty set accepts every version", func(t *testing.T) {
		config := &Config{ResultMetaEnhancers: []ResultMetaEnhancer{
			func(_ context.Context, _ *mcp.CallToolRequest, res *mcp.CallToolResult) *mcp.CallToolResult {
				return res
			},
		}}
		var called bool
		handler := NewReceivingMiddleware(config)(newHandler(&called))

		if _, err := handler(context.Background(), methodInitialize, newInitializeRequest("2000-01-01")); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !called {
			t.Fatal("expected the next handler to be invoked")
		}
	})
}

// firstText requires the first content block and returns it as text, so broken
// preconditions surface as contextual failures instead of assertion panics.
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
