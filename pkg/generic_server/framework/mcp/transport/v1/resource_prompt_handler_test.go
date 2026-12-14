package v1

import (
	"context"
	"strings"
	"testing"

	"github.com/ClessLi/component-base/pkg/errors"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const greetingURI = "demo://greeting"

// resourceDecoder extracts the storage key from the resource URI.
func resourceDecoder(_ context.Context, r *mcp.ReadResourceRequest) (string, error) {
	return strings.TrimPrefix(r.Params.URI, "demo://"), nil
}

// resourceEncoder packs the domain payload into a text resource result.
func resourceEncoder(_ context.Context, payload string) (*mcp.ReadResourceResult, error) {
	return &mcp.ReadResourceResult{
		Contents: []*mcp.ResourceContents{
			{URI: greetingURI, MIMEType: "text/plain", Text: payload},
		},
	}, nil
}

func resourceEndpoint(_ context.Context, key string) (string, error) {
	if key != "greeting" {
		return "", errors.Errorf("key %q not found", key)
	}
	return "hello greeting", nil
}

func newGreetingResourceHandler() mcp.ResourceHandler {
	return NewResourceHandler[string, string](resourceEndpoint, resourceDecoder, resourceEncoder)
}

func TestNewResourceHandler(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "v0.0.0"}, nil)
	server.AddResource(&mcp.Resource{
		Name:     "greeting",
		URI:      greetingURI,
		MIMEType: "text/plain",
	}, newGreetingResourceHandler())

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

	t.Run("read resource returns contents", func(t *testing.T) {
		res, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: greetingURI})
		if err != nil {
			t.Fatalf("ReadResource failed: %v", err)
		}
		if len(res.Contents) != 1 {
			t.Fatalf("expected 1 content, got %d", len(res.Contents))
		}
		if res.Contents[0].Text != "hello greeting" {
			t.Fatalf("unexpected text: %q", res.Contents[0].Text)
		}
	})

	t.Run("unknown uri becomes protocol error", func(t *testing.T) {
		if _, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "demo://missing"}); err == nil {
			t.Fatal("expected protocol error for unknown resource URI")
		}
	})

	t.Run("endpoint error propagates", func(t *testing.T) {
		h := newGreetingResourceHandler()
		if _, err := h(ctx, &mcp.ReadResourceRequest{
			Params: &mcp.ReadResourceParams{URI: "demo://missing"},
		}); err == nil {
			t.Fatal("expected endpoint error to propagate")
		}
	})

	t.Run("decoder error propagates", func(t *testing.T) {
		failingDecoder := func(_ context.Context, _ *mcp.ReadResourceRequest) (string, error) {
			return "", errors.New("decode failed")
		}
		h := NewResourceHandler[string, string](resourceEndpoint, failingDecoder, resourceEncoder)

		if _, err := h(ctx, &mcp.ReadResourceRequest{
			Params: &mcp.ReadResourceParams{URI: greetingURI},
		}); err == nil {
			t.Fatal("expected decoder error to propagate")
		}
	})

	t.Run("encoder error propagates", func(t *testing.T) {
		failingEncoder := func(_ context.Context, _ string) (*mcp.ReadResourceResult, error) {
			return nil, errors.New("encode failed")
		}
		h := NewResourceHandler[string, string](resourceEndpoint, resourceDecoder, failingEncoder)

		if _, err := h(ctx, &mcp.ReadResourceRequest{
			Params: &mcp.ReadResourceParams{URI: greetingURI},
		}); err == nil {
			t.Fatal("expected encoder error to propagate")
		}
	})
}

// promptDecoder extracts the templating argument from the prompt request.
func promptDecoder(_ context.Context, r *mcp.GetPromptRequest) (string, error) {
	return r.Params.Arguments["name"], nil
}

// promptEncoder packs the domain text into a single user prompt message.
func promptEncoder(_ context.Context, text string) (*mcp.GetPromptResult, error) {
	return &mcp.GetPromptResult{
		Description: "greet prompt",
		Messages: []*mcp.PromptMessage{
			{Role: mcp.Role("user"), Content: &mcp.TextContent{Text: text}},
		},
	}, nil
}

func promptEndpoint(_ context.Context, name string) (string, error) {
	if name == "" {
		return "", errors.New("empty name")
	}
	return "Hello, " + name, nil
}

func newGreetPromptHandler() mcp.PromptHandler {
	return NewPromptHandler[string, string](promptEndpoint, promptDecoder, promptEncoder)
}

func TestNewPromptHandler(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "v0.0.0"}, nil)
	server.AddPrompt(&mcp.Prompt{
		Name:      "greet",
		Arguments: []*mcp.PromptArgument{{Name: "name", Required: true}},
	}, newGreetPromptHandler())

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

	t.Run("get prompt returns messages", func(t *testing.T) {
		res, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{
			Name:      "greet",
			Arguments: map[string]string{"name": "component-base"},
		})
		if err != nil {
			t.Fatalf("GetPrompt failed: %v", err)
		}
		if len(res.Messages) != 1 {
			t.Fatalf("expected 1 message, got %d", len(res.Messages))
		}
		text, ok := res.Messages[0].Content.(*mcp.TextContent)
		if !ok {
			t.Fatalf("expected text content, got %T", res.Messages[0].Content)
		}
		if text.Text != "Hello, component-base" {
			t.Fatalf("unexpected text: %q", text.Text)
		}
	})

	t.Run("endpoint error becomes protocol error", func(t *testing.T) {
		if _, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{
			Name:      "greet",
			Arguments: map[string]string{"name": ""},
		}); err == nil {
			t.Fatal("expected protocol error for endpoint failure")
		}
	})

	t.Run("decoder error propagates", func(t *testing.T) {
		failingDecoder := func(_ context.Context, _ *mcp.GetPromptRequest) (string, error) {
			return "", errors.New("decode failed")
		}
		h := NewPromptHandler[string, string](promptEndpoint, failingDecoder, promptEncoder)

		if _, err := h(ctx, &mcp.GetPromptRequest{
			Params: &mcp.GetPromptParams{Name: "greet"},
		}); err == nil {
			t.Fatal("expected decoder error to propagate")
		}
	})

	t.Run("encoder error propagates", func(t *testing.T) {
		failingEncoder := func(_ context.Context, _ string) (*mcp.GetPromptResult, error) {
			return nil, errors.New("encode failed")
		}
		h := NewPromptHandler[string, string](promptEndpoint, promptDecoder, failingEncoder)

		if _, err := h(ctx, &mcp.GetPromptRequest{
			Params: &mcp.GetPromptParams{Name: "greet", Arguments: map[string]string{"name": "x"}},
		}); err == nil {
			t.Fatal("expected encoder error to propagate")
		}
	})
}