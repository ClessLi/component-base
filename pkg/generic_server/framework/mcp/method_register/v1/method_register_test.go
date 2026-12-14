package v1

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func noopToolHandler(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, struct{}, error) {
	return nil, struct{}{}, nil
}

func TestGenerateMethodRegisters(t *testing.T) {
	t.Run("skips empty name and nil register", func(t *testing.T) {
		registers := GenerateMethodRegisters(
			MethodRegistration{Name: "", Register: func(*mcp.Server) {}},
			MethodRegistration{Name: "nil-register"},
			MethodRegistration{Name: "ok", Kind: KindTool, Register: func(*mcp.Server) {}},
		)
		if len(registers) != 1 {
			t.Fatalf("expected 1 register, got %d", len(registers))
		}
		if _, exists := registers["ok"]; !exists {
			t.Fatal("expected register keyed by name `ok`")
		}
	})

	t.Run("duplicate name panics", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Fatal("expected panic on duplicate registration name")
			}
		}()
		GenerateMethodRegisters(
			MethodRegistration{Name: "dup", Register: func(*mcp.Server) {}},
			MethodRegistration{Name: "dup", Register: func(*mcp.Server) {}},
		)
	})

	t.Run("registers mount methods onto the server", func(t *testing.T) {
		registers := GenerateMethodRegisters(
			NewToolRegistration("noop", &mcp.Tool{Name: "noop", Description: "do nothing"}, noopToolHandler),
		)

		server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "v0.0.0"}, nil)
		for _, register := range registers {
			register(server)
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		serverTransport, clientTransport := mcp.NewInMemoryTransports()
		ss, err := server.Connect(ctx, serverTransport, nil)
		if err != nil {
			t.Fatalf("failed to connect server session: %v", err)
		}
		defer func() { _ = ss.Close() }()

		client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.0"}, nil)
		cs, err := client.Connect(ctx, clientTransport, nil)
		if err != nil {
			t.Fatalf("failed to connect client session: %v", err)
		}
		defer func() { _ = cs.Close() }()

		res, err := cs.ListTools(ctx, nil)
		if err != nil {
			t.Fatalf("ListTools failed: %v", err)
		}
		if len(res.Tools) != 1 || res.Tools[0].Name != "noop" {
			t.Fatalf("expected the mounted `noop` tool, got %+v", res.Tools)
		}
	})
}