package v1

import (
	"context"
	"strings"
	"testing"

	"github.com/ClessLi/component-base/pkg/errors"
	mcpcontrolv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/control/v1"
	epv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/endpoint/v1"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type echoWireReq struct {
	Name string `json:"name"`
}

type echoDomainReq struct {
	Message string
}

type echoDomainResp struct {
	Reply string
}

type echoWireResp struct {
	Reply string `json:"reply"`
}

func echoDecoder(_ context.Context, r echoWireReq) (echoDomainReq, error) {
	return echoDomainReq{Message: r.Name}, nil
}

func echoEncoder(_ context.Context, r echoDomainResp) (echoWireResp, error) {
	return echoWireResp{Reply: r.Reply}, nil
}

func echoEndpoint(_ context.Context, req echoDomainReq) (echoDomainResp, error) {
	if req.Message == "" {
		return echoDomainResp{}, errors.New("empty message")
	}
	return echoDomainResp{Reply: "echo: " + req.Message}, nil
}

func newEchoToolHandler() mcp.ToolHandlerFor[echoWireReq, echoWireResp] {
	return NewToolHandler[echoWireReq, echoDomainReq, echoDomainResp, echoWireResp](
		epv1.Endpoint[echoDomainReq, echoDomainResp](echoEndpoint),
		Decoder[echoWireReq, echoDomainReq](echoDecoder),
		Encoder[echoDomainResp, echoWireResp](echoEncoder),
	)
}

// connectEchoSession wires an SDK server with the echo tool to an SDK client
// over the in-memory transport. The server must be connected before the client.
func connectEchoSession(ctx context.Context, t *testing.T) *mcp.ClientSession {
	t.Helper()

	return connectEchoSessionWithControl(ctx, t, nil)
}

// connectEchoSessionWithControl is connectEchoSession with the framework
// control-flow middleware mounted when config is not nil.
func connectEchoSessionWithControl(ctx context.Context, t *testing.T, config *mcpcontrolv1.Config) *mcp.ClientSession {
	t.Helper()

	server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "v0.0.0"}, nil)
	if config != nil {
		server.AddReceivingMiddleware(mcpcontrolv1.NewReceivingMiddleware(config))
	}
	mcp.AddTool(server, &mcp.Tool{Name: "echo", Description: "echo the message"}, newEchoToolHandler())

	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("failed to connect server session: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.0"}, nil)
	cs, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("failed to connect client session: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	return cs
}

func TestNewToolHandler(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	t.Run("call tool returns structured output", func(t *testing.T) {
		cs := connectEchoSession(ctx, t)

		res, err := cs.CallTool(ctx, &mcp.CallToolParams{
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
			t.Fatalf("expected structured content object, got %T", res.StructuredContent)
		}
		if structured["reply"] != "echo: hello" {
			t.Fatalf("unexpected reply: %v", structured["reply"])
		}
	})

	t.Run("endpoint error becomes tool error", func(t *testing.T) {
		cs := connectEchoSession(ctx, t)

		res, err := cs.CallTool(ctx, &mcp.CallToolParams{
			Name:      "echo",
			Arguments: map[string]any{"name": ""},
		})
		if err != nil {
			t.Fatalf("expected tool error result, got protocol error: %v", err)
		}
		if !res.IsError {
			t.Fatal("expected IsError=true for endpoint failure")
		}
	})

	t.Run("unknown tool becomes protocol error", func(t *testing.T) {
		cs := connectEchoSession(ctx, t)

		if _, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "unknown"}); err == nil {
			t.Fatal("expected protocol error for unknown tool")
		}
	})

	t.Run("decoder error propagates", func(t *testing.T) {
		failingDecoder := func(_ context.Context, _ echoWireReq) (echoDomainReq, error) {
			return echoDomainReq{}, errors.New("decode failed")
		}
		h := NewToolHandler[echoWireReq, echoDomainReq, echoDomainResp, echoWireResp](
			echoEndpoint, failingDecoder, echoEncoder,
		)

		res, out, err := h(ctx, nil, echoWireReq{Name: "hello"})
		if err == nil {
			t.Fatal("expected decoder error to propagate")
		}
		if res != nil || out != (echoWireResp{}) {
			t.Fatalf("expected zero result on decoder error, got res=%+v out=%+v", res, out)
		}
	})

	t.Run("encoder error propagates", func(t *testing.T) {
		failingEncoder := func(_ context.Context, _ echoDomainResp) (echoWireResp, error) {
			return echoWireResp{}, errors.New("encode failed")
		}
		h := NewToolHandler[echoWireReq, echoDomainReq, echoDomainResp, echoWireResp](
			echoEndpoint, echoDecoder, failingEncoder,
		)

		res, out, err := h(ctx, nil, echoWireReq{Name: "hello"})
		if err == nil {
			t.Fatal("expected encoder error to propagate")
		}
		if res != nil || out != (echoWireResp{}) {
			t.Fatalf("expected zero result on encoder error, got res=%+v out=%+v", res, out)
		}
	})
}

// TestNewToolHandlerErrorEncoder verifies that a server-level ToolErrorEncoder
// replaces the SDK built-in error frame while the handler shape stays intact
// (the adapter only reports errors via control.EncodeToolError).
func TestNewToolHandlerErrorEncoder(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	t.Run("configured encoder replaces the SDK error frame", func(t *testing.T) {
		cs := connectEchoSessionWithControl(ctx, t, &mcpcontrolv1.Config{
			ToolErrorEncoder: func(_ context.Context, _ *mcp.CallToolRequest, err error) *mcp.CallToolResult {
				return &mcp.CallToolResult{
					Meta:    mcp.Meta{"code": "InvalidArgument"},
					Content: []mcp.Content{&mcp.TextContent{Text: "encoded: " + err.Error()}},
					IsError: true,
				}
			},
		})

		res, err := cs.CallTool(ctx, &mcp.CallToolParams{
			Name:      "echo",
			Arguments: map[string]any{"name": ""},
		})
		if err != nil {
			t.Fatalf("expected a tool error result, got protocol error: %v", err)
		}
		if !res.IsError {
			t.Fatal("expected IsError=true for the encoded frame")
		}
		if got := res.Meta["code"]; got != "InvalidArgument" {
			t.Fatalf("unexpected meta code: %v", got)
		}
		if res.StructuredContent != nil {
			t.Fatalf("encoded frame must not set structuredContent, got %+v", res.StructuredContent)
		}
		if got := firstText(t, res.Content).Text; got != "encoded: tool endpoint failed" {
			t.Fatalf("expected the wrapped pipeline error in the encoded frame, got %q", got)
		}
	})

	t.Run("no encoder keeps the SDK default frame", func(t *testing.T) {
		cs := connectEchoSessionWithControl(ctx, t, &mcpcontrolv1.Config{
			RequestCtxEnrichers: []mcpcontrolv1.RequestCtxEnricher{
				func(ctx context.Context, _ *mcp.CallToolRequest) (context.Context, error) { return ctx, nil },
			},
		})

		res, err := cs.CallTool(ctx, &mcp.CallToolParams{
			Name:      "echo",
			Arguments: map[string]any{"name": ""},
		})
		if err != nil {
			t.Fatalf("expected a tool error result, got protocol error: %v", err)
		}
		if !res.IsError {
			t.Fatal("expected IsError=true for the default frame")
		}
		if len(res.Meta) != 0 {
			t.Fatalf("expected no meta on the default frame, got %+v", res.Meta)
		}
		if got := firstText(t, res.Content).Text; !strings.Contains(got, "tool endpoint failed") {
			t.Fatalf("unexpected content text %q", got)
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
