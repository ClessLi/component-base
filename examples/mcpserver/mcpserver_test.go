// Copyright 2024 ClessLi. All rights reserved.
// Use of this source code is governed by a MIT style
// license that can be found in the LICENSE file.

package mcpserver

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestMCPServer boots the generic MCP server on a real port and verifies the
// initialize -> tools/list -> tools/call -> error propagation paths (plus the
// resources/read path) with the SDK client over the Streamable HTTP transport.
func TestMCPServer(t *testing.T) {
	port := freePort(t)

	opts := NewOptions()
	opts.InsecureServingOptions.BindPort = port

	cfg, err := CreateConfigFromOptions(opts)
	if err != nil {
		t.Fatalf("CreateConfigFromOptions failed: %+v", err)
	}
	if cfg.MCPServing.StreamableHTTPOptions == nil ||
		cfg.MCPServing.StreamableHTTPOptions.SessionTimeout != 30*time.Minute ||
		cfg.MCPServing.StreamableHTTPOptions.DisableLocalhostProtection ||
		cfg.MCPServing.StreamableHTTPOptions.CrossOriginProtection != nil {
		t.Fatalf("expected example StreamableHTTP options to keep SDK protections enabled, got %+v", cfg.MCPServing.StreamableHTTPOptions)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := NewServer(ctx, cfg)
	prepared := srv.PrepareRun()

	runErr := make(chan error, 1)
	go func() { runErr <- prepared.Run() }()
	defer func() {
		_ = prepared.Close()
		// Wait for Run to exit to avoid goroutine leaks.
		select {
		case <-runErr:
		case <-time.After(5 * time.Second):
		}
	}()

	addr := fmt.Sprintf("127.0.0.1:%d", port)
	waitHealthy(t, addr)

	// The example keeps the SDK default Streamable HTTP protections enabled:
	// DNS rebinding (external Host on a loopback listener), cross-origin Origin
	// validation, and strict POST Content-Type validation.
	t.Run("StreamableHTTPProtections", func(t *testing.T) {
		doPost := func(configure func(*http.Request)) *http.Response {
			t.Helper()
			req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://%s/mcp", addr), strings.NewReader("{}"))
			if err != nil {
				t.Fatalf("build request failed: %+v", err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			if configure != nil {
				configure(req)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("request failed: %+v", err)
			}
			return resp
		}

		resp := doPost(func(req *http.Request) {
			req.Host = "evil.example"
		})
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected DNS rebinding protection to reject the external Host with 403, got %d", resp.StatusCode)
		}

		resp = doPost(func(req *http.Request) {
			req.Header.Set("Origin", "https://evil.example")
		})
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected cross-origin protection to reject the external Origin with 403, got %d", resp.StatusCode)
		}

		resp = doPost(func(req *http.Request) {
			req.Header.Set("Content-Type", "application/json; charset=utf-8")
		})
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnsupportedMediaType {
			t.Fatalf("expected Content-Type validation to reject parameters with 415, got %d", resp.StatusCode)
		}
	})

	client := mcp.NewClient(&mcp.Implementation{Name: "mcpserver-test", Version: "v0.0.0"}, nil)
	cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: fmt.Sprintf("http://%s/mcp", addr),
	}, nil)
	if err != nil {
		t.Fatalf("connect MCP endpoint failed: %+v", err)
	}
	defer cs.Close()

	// Initialize: Connect performs the handshake; verify serverInfo and the
	// capability advertisement derived by the SDK from the mounted methods.
	t.Run("Initialize", func(t *testing.T) {
		res := cs.InitializeResult()
		if res == nil {
			t.Fatal("expected initialize result after connect")
		}
		if res.ServerInfo.Name != "mcpserver-example" {
			t.Fatalf("serverInfo.name = %q, want %q", res.ServerInfo.Name, "mcpserver-example")
		}
		if res.Capabilities == nil || res.Capabilities.Tools == nil || res.Capabilities.Resources == nil {
			t.Fatalf("expected tools and resources capabilities, got %+v", res.Capabilities)
		}
	})

	// Tools list: the echo tool must be advertised with derived schemas.
	t.Run("ListTools", func(t *testing.T) {
		res, err := cs.ListTools(ctx, nil)
		if err != nil {
			t.Fatalf("ListTools failed: %+v", err)
		}
		found := false
		for _, tool := range res.Tools {
			if tool.Name == echoToolName {
				found = true
			}
		}
		if !found {
			t.Fatalf("tool %q not found in %+v", echoToolName, res.Tools)
		}
	})

	// Tool call: verifies the decode -> endpoint -> service -> encode pipeline
	// and the structured output filled by the SDK.
	t.Run("CallTool", func(t *testing.T) {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{
			Name:      echoToolName,
			Arguments: map[string]any{"message": "hello"},
		})
		if err != nil {
			t.Fatalf("CallTool failed: %+v", err)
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

	// Error propagation: a service validation error must travel through the
	// service -> endpoint -> transport layers and surface as a tool error
	// result (IsError=true), not a protocol error.
	t.Run("CallToolError", func(t *testing.T) {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{
			Name:      echoToolName,
			Arguments: map[string]any{"message": ""},
		})
		if err != nil {
			t.Fatalf("expected tool error result, got protocol error: %+v", err)
		}
		if !res.IsError {
			t.Fatal("expected IsError=true for service failure")
		}
	})

	// Resource read: the greeting resource must return the preset store data.
	t.Run("ReadResource", func(t *testing.T) {
		res, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: greetingResourceURI})
		if err != nil {
			t.Fatalf("ReadResource failed: %+v", err)
		}
		if len(res.Contents) != 1 {
			t.Fatalf("expected 1 content, got %d", len(res.Contents))
		}
		if res.Contents[0].Text != string(sampleData) {
			t.Fatalf("resource text = %q, want %q", res.Contents[0].Text, sampleData)
		}
	})

	// Unknown resource URI: must surface as a protocol error.
	t.Run("ReadResourceUnknownURI", func(t *testing.T) {
		if _, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "demo://no-such-key"}); err == nil {
			t.Fatal("expected protocol error for unknown resource URI")
		}
	})
}

// waitHealthy polls the healthz side route until the server is listening.
func waitHealthy(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	url := fmt.Sprintf("http://%s/healthz", addr)
	for time.Now().Before(deadline) {
		resp, err := http.Get(url)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("server at %s did not become healthy in time", addr)
}

// freePort grabs a free port (listen on :0 then release) for the test to bind.
func freePort(t *testing.T) int {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for free port failed: %+v", err)
	}
	port := lis.Addr().(*net.TCPAddr).Port
	_ = lis.Close()
	return port
}
