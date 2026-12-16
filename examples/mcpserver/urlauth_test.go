// Copyright 2024 ClessLi. All rights reserved.
// Use of this source code is governed by a MIT style
// license that can be found in the LICENSE file.

package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestMCPServerURLAuth boots the example server with URL authentication enabled
// and exercises the full flow: secure_echo returns URLAuthRequirement, the
// framework sends elicitation/create with the demo auth page URL, the simulated
// browser approves through the ExtraRoutes page, the server redirects to the
// framework callback, and the framework retries the tool call with the grant.
func TestMCPServerURLAuth(t *testing.T) {
	port := freePort(t)

	opts := NewOptions()
	opts.InsecureServingOptions.BindPort = port
	opts.MCPServingOptions.URLAuth.PublicBaseURL = fmt.Sprintf("http://127.0.0.1:%d", port)

	cfg, err := CreateConfigFromOptions(opts)
	if err != nil {
		t.Fatalf("CreateConfigFromOptions failed: %+v", err)
	}
	if cfg.URLAuth == nil || cfg.URLAuth.BuildURL == nil || cfg.URLAuth.Complete == nil ||
		!cfg.URLAuth.AllowInsecureLoopback {
		t.Fatalf("expected options ApplyTo to preserve application hooks: %+v", cfg.URLAuth)
	}
	if cfg.URLAuth.Mode != "auto" || cfg.URLAuth.WaitTimeout != 30*time.Second ||
		cfg.URLAuth.PublicBaseURL != opts.MCPServingOptions.URLAuth.PublicBaseURL ||
		cfg.URLAuth.CallbackPath != "/mcp/auth/callback" {
		t.Fatalf("unexpected merged URL auth config: %+v", cfg.URLAuth)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := NewServer(ctx, cfg)
	prepared := srv.PrepareRun()

	runErr := make(chan error, 1)
	go func() { runErr <- prepared.Run() }()
	defer func() {
		_ = prepared.Close()
		select {
		case <-runErr:
		case <-time.After(5 * time.Second):
		}
	}()

	addr := fmt.Sprintf("127.0.0.1:%d", port)
	waitHealthy(t, addr)

	var elicitations atomic.Int32
	clientOpts := &mcp.ClientOptions{
		Capabilities: &mcp.ClientCapabilities{
			Elicitation: &mcp.ElicitationCapabilities{
				URL: &mcp.URLElicitationCapabilities{},
			},
		},
		ElicitationHandler: func(ctx context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			elicitations.Add(1)
			if req == nil || req.Params == nil {
				return nil, errors.New("missing elicitation params")
			}
			if err := runDemoBrowserFlow(ctx, req.Params.URL); err != nil {
				return nil, err
			}
			return &mcp.ElicitResult{Action: "accept"}, nil
		},
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "mcpserver-urlauth-test", Version: "v0.0.0"}, clientOpts)
	cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: fmt.Sprintf("http://%s/mcp", addr),
	}, nil)
	if err != nil {
		t.Fatalf("connect MCP endpoint failed: %+v", err)
	}
	defer cs.Close()

	callSecureEcho := func() (*mcp.CallToolResult, error) {
		return cs.CallTool(ctx, &mcp.CallToolParams{
			Name:      secureEchoToolName,
			Arguments: map[string]any{"message": "hello"},
		})
	}

	res, err := callSecureEcho()
	if err != nil {
		t.Fatalf("CallTool secure_echo failed: %+v", err)
	}
	if res.IsError {
		t.Fatalf("expected success after URL authentication, got tool error: %+v", res.Content)
	}
	structured, ok := res.StructuredContent.(map[string]any)
	if !ok {
		t.Fatalf("expected structured content object, got %T", res.StructuredContent)
	}
	reply, _ := structured["reply"].(string)
	if !strings.Contains(reply, "secure echo: hello") || !strings.Contains(reply, "demo-user") {
		t.Fatalf("unexpected secure echo reply: %q", reply)
	}
	if elicitations.Load() != 1 {
		t.Fatalf("expected one elicitation round, got %d", elicitations.Load())
	}

	// Follow-up calls in the same session reuse the cached grant without
	// triggering another elicitation or browser flow.
	res2, err := callSecureEcho()
	if err != nil {
		t.Fatalf("second CallTool secure_echo failed: %+v", err)
	}
	if res2.IsError {
		t.Fatalf("expected cached grant reuse, got tool error: %+v", res2.Content)
	}
	if elicitations.Load() != 1 {
		t.Fatalf("expected no second elicitation after grant caching, got %d", elicitations.Load())
	}
}

// runDemoBrowserFlow simulates a browser that opens the auth page URL from the
// elicitation request, submits the approval form and follows the redirect to
// the framework callback.
func runDemoBrowserFlow(ctx context.Context, authPageURL string) error {
	parsed, err := url.Parse(authPageURL)
	if err != nil {
		return fmt.Errorf("parse auth page URL: %w", err)
	}
	if parsed.Path != authPagePath {
		return fmt.Errorf("unexpected auth page path %q", parsed.Path)
	}
	state := parsed.Query().Get("state")
	if state == "" {
		return errors.New("auth page URL is missing state")
	}

	client := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	pageReq, err := http.NewRequestWithContext(ctx, http.MethodGet, authPageURL, nil)
	if err != nil {
		return err
	}
	pageResp, err := client.Do(pageReq)
	if err != nil {
		return fmt.Errorf("load auth page: %w", err)
	}
	pageBody, _ := io.ReadAll(pageResp.Body)
	_ = pageResp.Body.Close()
	if pageResp.StatusCode != http.StatusOK || !strings.Contains(string(pageBody), "Approve") {
		return fmt.Errorf("unexpected auth page response: %d %s", pageResp.StatusCode, pageBody)
	}

	form := url.Values{"state": {state}}
	postReq, err := http.NewRequestWithContext(ctx, http.MethodPost, authPageURL, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postResp, err := client.Do(postReq)
	if err != nil {
		return fmt.Errorf("submit auth form: %w", err)
	}
	_ = postResp.Body.Close()
	if postResp.StatusCode != http.StatusSeeOther {
		return fmt.Errorf("unexpected auth form status %d", postResp.StatusCode)
	}
	callbackURL := postResp.Header.Get("Location")
	if callbackURL == "" {
		return errors.New("auth form submission did not redirect to the callback")
	}

	callbackURLParsed, err := url.Parse(callbackURL)
	if err != nil {
		return fmt.Errorf("parse callback redirect: %w", err)
	}
	if callbackURLParsed.Path != "/mcp/auth/callback" {
		return fmt.Errorf("unexpected callback path %q", callbackURLParsed.Path)
	}
	if callbackURLParsed.Query().Get("state") != state || callbackURLParsed.Query().Get("code") == "" {
		return fmt.Errorf("callback redirect is missing state or code: %q", callbackURL)
	}
	code := callbackURLParsed.Query().Get("code")

	callbackReq, err := http.NewRequestWithContext(ctx, http.MethodGet, callbackURL, nil)
	if err != nil {
		return err
	}
	callbackResp, err := http.DefaultClient.Do(callbackReq)
	if err != nil {
		return fmt.Errorf("callback request failed: %w", err)
	}
	callbackBody, _ := io.ReadAll(callbackResp.Body)
	_ = callbackResp.Body.Close()
	if callbackResp.StatusCode != http.StatusOK {
		return fmt.Errorf("callback returned %d: %s", callbackResp.StatusCode, callbackBody)
	}
	if strings.Contains(string(callbackBody), state) || strings.Contains(string(callbackBody), code) {
		return errors.New("callback page echoed sensitive query data")
	}
	return nil
}
