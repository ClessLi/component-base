package v1

import (
	"context"
	"slices"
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

func TestWithMetadata(t *testing.T) {
	base := MethodRegistration{Name: "tool", Kind: KindTool}
	decorated := base.WithMetadata(MethodMetadata{
		Disabled:   true,
		Group:      "admin",
		Labels:     map[string]string{"tier": "internal"},
		Visibility: "admin",
	})

	if base.Metadata.Disabled || base.Metadata.Group != "" || base.Metadata.Labels != nil || base.Metadata.Visibility != "" {
		t.Fatalf("WithMetadata must not mutate the receiver, got %+v", base.Metadata)
	}
	if !decorated.Metadata.Disabled || decorated.Metadata.Group != "admin" ||
		decorated.Metadata.Visibility != "admin" || decorated.Metadata.Labels["tier"] != "internal" {
		t.Fatalf("unexpected metadata: %+v", decorated.Metadata)
	}
	if decorated.Name != "tool" || decorated.Kind != KindTool {
		t.Fatalf("expected the declaration identity to be preserved, got %+v", decorated)
	}
}

// TestApplyFilters covers the declarative pruning path (C9): disabled, group,
// label and visibility selectors, nil filter tolerance and order preservation.
func TestApplyFilters(t *testing.T) {
	newRegistrations := func() []MethodRegistration {
		return []MethodRegistration{
			NewToolRegistration("read-one", &mcp.Tool{Name: "read-one"}, noopToolHandler).
				WithMetadata(MethodMetadata{
					Group:      "read",
					Visibility: "read",
					Labels:     map[string]string{"tier": "public"},
				}),
			NewToolRegistration("write-one", &mcp.Tool{Name: "write-one"}, noopToolHandler).
				WithMetadata(MethodMetadata{Group: "write", Visibility: "write"}),
			NewToolRegistration("legacy", &mcp.Tool{Name: "legacy"}, noopToolHandler).
				WithMetadata(MethodMetadata{Disabled: true}),
		}
	}
	names := func(registrations []MethodRegistration) []string {
		result := make([]string, 0, len(registrations))
		for _, registration := range registrations {
			result = append(result, registration.Name)
		}
		return result
	}

	t.Run("empty filter list keeps every declaration", func(t *testing.T) {
		got := ApplyFilters(newRegistrations())
		if want := []string{"read-one", "write-one", "legacy"}; !slices.Equal(names(got), want) {
			t.Fatalf("expected %v, got %v", want, names(got))
		}
	})

	t.Run("nil filters are ignored", func(t *testing.T) {
		got := ApplyFilters(newRegistrations(), nil)
		if want := []string{"read-one", "write-one", "legacy"}; !slices.Equal(names(got), want) {
			t.Fatalf("expected %v, got %v", want, names(got))
		}
	})

	t.Run("disabled declarations are pruned", func(t *testing.T) {
		got := ApplyFilters(newRegistrations(), func(r MethodRegistration) bool {
			return !r.Metadata.Disabled
		})
		if want := []string{"read-one", "write-one"}; !slices.Equal(names(got), want) {
			t.Fatalf("expected %v, got %v", want, names(got))
		}
	})

	t.Run("filters compose in order and keep the declaration order", func(t *testing.T) {
		got := ApplyFilters(newRegistrations(),
			func(r MethodRegistration) bool { return !r.Metadata.Disabled },
			func(r MethodRegistration) bool { return r.Metadata.Group != "write" },
			func(r MethodRegistration) bool { return r.Metadata.Visibility == "read" },
		)
		if want := []string{"read-one"}; !slices.Equal(names(got), want) {
			t.Fatalf("expected %v, got %v", want, names(got))
		}
	})

	t.Run("label selectors prune", func(t *testing.T) {
		got := ApplyFilters(newRegistrations(), func(r MethodRegistration) bool {
			return r.Metadata.Labels["tier"] == "public"
		})
		if want := []string{"read-one"}; !slices.Equal(names(got), want) {
			t.Fatalf("expected %v, got %v", want, names(got))
		}
	})

	t.Run("all declarations can be pruned", func(t *testing.T) {
		got := ApplyFilters(newRegistrations(), func(MethodRegistration) bool { return false })
		if len(got) != 0 {
			t.Fatalf("expected no declarations, got %v", names(got))
		}
	})
}
