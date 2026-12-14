package server

import (
	"context"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	mcpmwv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/middleware/v1"
	mcpregisterv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/method_register/v1"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// mcpCleanupHooks is a minimal MCPServerBizHooks stub that counts Shutdown
// calls; only Shutdown is exercised by cleanupRunState.
type mcpCleanupHooks struct {
	shutdownCalls atomic.Int32
}

// Compile-time check that the stub satisfies the generic server contract.
var _ MCPServerBizHooks[any, any, any, any] = (*mcpCleanupHooks)(nil)

func (h *mcpCleanupHooks) InitStore() (any, error) { return nil, nil }
func (h *mcpCleanupHooks) InitService(any) (any, error) { return nil, nil }
func (h *mcpCleanupHooks) InitEndpoints(any) (any, error) { return nil, nil }
func (h *mcpCleanupHooks) InitTransport(any) (any, error) { return nil, nil }
func (h *mcpCleanupHooks) Startup() error { return nil }
func (h *mcpCleanupHooks) RegisteredMiddlewares() (mcpmwv1.Middlewares[any], error) {
	return nil, nil
}
func (h *mcpCleanupHooks) MethodRegistrations(any) ([]mcpregisterv1.MethodRegistration, error) {
	return nil, nil
}
func (h *mcpCleanupHooks) Shutdown() error {
	h.shutdownCalls.Add(1)
	return nil
}

// TestCleanupRunStateClosesMCPSessions verifies that the run-failure cleanup
// path closes SDK sessions before stopping the HTTP server: the standing SSE
// stream opened by the SDK client must not block Shutdown for the full
// ShutdownTimeout, and no session may survive on the MCP server (a forced
// http.Server.Close does not close SDK sessions by itself).
func TestCleanupRunStateClosesMCPSessions(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mcpServer := mcp.NewServer(&mcp.Implementation{Name: "cleanup-test", Version: "v0.0.0"}, nil)
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpServer }, nil)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen failed: %v", err)
	}
	httpSrv := &http.Server{Handler: handler}
	go func() { _ = httpSrv.Serve(lis) }()

	endpoint := "http://" + lis.Addr().String() + "/mcp"
	client := mcp.NewClient(&mcp.Implementation{Name: "cleanup-client", Version: "v0.0.0"}, nil)
	cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint}, nil)
	if err != nil {
		t.Fatalf("connect MCP endpoint failed: %v", err)
	}
	defer cs.Close()

	// The SDK client automatically opens a standing GET SSE stream after
	// initialize (streamableClientConn.sessionUpdated). It only terminates
	// when the session is closed, so http.Server.Shutdown alone would block
	// on it. A second manual GET on the same session is rejected with 409
	// (the default stream is exclusively owned), hence no manual stream here.

	hooks := &mcpCleanupHooks{}
	runCtx, runCancel := context.WithCancel(ctx)
	s := &GenericMCPServer[any, any, any, any]{
		bizHooks:        hooks,
		ShutdownTimeout: 5 * time.Second,
		mcpServer:       mcpServer,
		insecureServer:  httpSrv,
		ctx:             runCtx,
		cancel:          runCancel,
	}
	s.state.Store(ServerStateRunning)

	start := time.Now()
	s.cleanupRunState()
	elapsed := time.Since(start)

	// Without closing sessions first, Shutdown blocks until ShutdownTimeout
	// and then force-closes the connections, leaving the sessions alive.
	if elapsed >= s.ShutdownTimeout {
		t.Fatalf("cleanupRunState blocked for %s (ShutdownTimeout=%s): sessions were not closed first", elapsed, s.ShutdownTimeout)
	}
	remaining := 0
	for range mcpServer.Sessions() {
		remaining++
	}
	if remaining != 0 {
		t.Fatalf("expected all SDK sessions closed, %d still alive", remaining)
	}

	if runCtx.Err() == nil {
		t.Fatal("expected internal context to be cancelled")
	}
	if n := hooks.shutdownCalls.Load(); n != 1 {
		t.Fatalf("expected biz hooks Shutdown exactly once, got %d", n)
	}
}