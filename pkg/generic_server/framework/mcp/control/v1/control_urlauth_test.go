package v1

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	pkgerrors "github.com/ClessLi/component-base/pkg/errors"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var errFakeURLElicitationRequired = stderrors.New("fake URL elicitation required (-32042)")

type fakeElicitationAdapter struct {
	mu              sync.Mutex
	sessionID       string
	hasSession      bool
	protocolVersion string
	supportsURL     bool

	elicitFn func(ctx context.Context, req mcp.Request, tx URLAuthTransaction) (elicitationAction, error)
	elicitN  int
	elicitT  []URLAuthTransaction

	requiredErr   error
	requiredN     int
	requiredDescs [][]URLAuthDescriptor

	notifyErr error
	notifyN   int
	notifyIDs []string
}

func (a *fakeElicitationAdapter) SessionID(mcp.Request) (string, bool) {
	return a.sessionID, a.hasSession
}

func (a *fakeElicitationAdapter) NegotiatedProtocolVersion(mcp.Request) string {
	return a.protocolVersion
}

func (a *fakeElicitationAdapter) SupportsURLElicitation(mcp.Request) bool {
	return a.supportsURL
}

func (a *fakeElicitationAdapter) ElicitURL(
	ctx context.Context,
	req mcp.Request,
	tx URLAuthTransaction,
) (elicitationAction, error) {
	a.mu.Lock()
	a.elicitN++
	a.elicitT = append(a.elicitT, tx)
	fn := a.elicitFn
	a.mu.Unlock()
	if fn != nil {
		return fn(ctx, req, tx)
	}
	return elicitationAccept, nil
}

func (a *fakeElicitationAdapter) URLElicitationRequired(descriptors []URLAuthDescriptor) error {
	a.mu.Lock()
	a.requiredN++
	a.requiredDescs = append(a.requiredDescs, append([]URLAuthDescriptor(nil), descriptors...))
	err := a.requiredErr
	a.mu.Unlock()
	if err != nil {
		return err
	}
	return errFakeURLElicitationRequired
}

func (a *fakeElicitationAdapter) NotifyElicitationComplete(
	_ context.Context,
	_ mcp.Request,
	elicitationID string,
) error {
	a.mu.Lock()
	a.notifyN++
	a.notifyIDs = append(a.notifyIDs, elicitationID)
	err := a.notifyErr
	a.mu.Unlock()
	return err
}

func (a *fakeElicitationAdapter) elicitCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.elicitN
}

func (a *fakeElicitationAdapter) requiredCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.requiredN
}

func (a *fakeElicitationAdapter) notifyCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.notifyN
}

func (a *fakeElicitationAdapter) lastDescriptors() []URLAuthDescriptor {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.requiredDescs) == 0 {
		return nil
	}
	return a.requiredDescs[len(a.requiredDescs)-1]
}

func fakeCallToolRequest(name, args string) *mcp.CallToolRequest {
	return &mcp.CallToolRequest{
		Params: &mcp.CallToolParamsRaw{Name: name, Arguments: json.RawMessage(args)},
	}
}

func urlauthRequirementNext(
	attempts *int,
	onSuccess func(ctx context.Context) *mcp.CallToolResult,
) mcp.MethodHandler {
	return func(ctx context.Context, _ string, req mcp.Request) (mcp.Result, error) {
		*attempts++
		callReq, _ := req.(*mcp.CallToolRequest)
		if grant, ok := URLAuthGrantFromContext(ctx); ok && grant != nil {
			if onSuccess != nil {
				return onSuccess(ctx), nil
			}
			return newToolResult("granted:" + grant.Subject), nil
		}
		err := pkgerrors.Wrap(NewURLAuthRequirement("secure:write", "please authorize"), "tool endpoint failed")
		EncodeToolError(ctx, callReq, err)
		return sdkErrorResult(err.Error()), nil
	}
}

func TestURLAuthMiddlewareRequiresCoordinator(t *testing.T) {
	cfg := &Config{URLAuth: newTestURLAuthConfig()}
	if cfg.Empty() {
		t.Fatal("config with URLAuth must not report empty")
	}

	var nextCalls []string
	handler := NewReceivingMiddleware(cfg)(func(_ context.Context, method string, _ mcp.Request) (mcp.Result, error) {
		nextCalls = append(nextCalls, method)
		return newToolResult("ok"), nil
	})

	res, err := handler(context.Background(), methodToolsCall, newCallToolRequest())
	if res != nil || err == nil || !strings.Contains(err.Error(), "without a URLAuthCoordinator") {
		t.Fatalf("tools/call = (%v, %v), want a missing coordinator configuration error", res, err)
	}
	if len(nextCalls) != 0 {
		t.Fatalf("next must not be invoked, got %v", nextCalls)
	}

	if _, err := handler(context.Background(), methodInitialize, newInitializeRequest("2025-11-25")); err != nil {
		t.Fatalf("initialize must keep working: %v", err)
	}
	if _, err := handler(context.Background(), "tools/list", newCallToolRequest()); err != nil {
		t.Fatalf("unrelated methods must keep working: %v", err)
	}
	if got := strings.Join(nextCalls, ","); got != "initialize,tools/list" {
		t.Fatalf("unexpected next calls: %s", got)
	}
}

func TestURLAuthServerRequestSuccess(t *testing.T) {
	cfg := newTestURLAuthConfig()
	cfg.Mode = URLAuthModeAuto
	coordinator := mustURLAuthCoordinator(t, cfg)
	adapter := &fakeElicitationAdapter{
		sessionID:       "sess-1",
		hasSession:      true,
		protocolVersion: "2025-11-25",
		supportsURL:     true,
		notifyErr:       stderrors.New("notify unsupported"),
	}
	adapter.elicitFn = func(_ context.Context, _ mcp.Request, tx URLAuthTransaction) (elicitationAction, error) {
		rec := serveURLAuthCallback(coordinator.CallbackHandler(), http.MethodGet,
			callbackTargetForState(tx.CallbackURL, tx.State, "code-1"), "", "", nil)
		if rec.Code != http.StatusOK {
			return "", fmt.Errorf("callback status %d: %s", rec.Code, rec.Body.String())
		}
		return elicitationAccept, nil
	}

	var enrichCalls, errorEncodeCalls, metaCalls int
	var attemptCtxs []context.Context
	config := &Config{
		URLAuth: cfg,
		RequestCtxEnrichers: []RequestCtxEnricher{
			func(ctx context.Context, _ *mcp.CallToolRequest) (context.Context, error) {
				enrichCalls++
				return context.WithValue(ctx, ctxKey("enriched"), "yes"), nil
			},
		},
		ToolErrorEncoder: func(_ context.Context, _ *mcp.CallToolRequest, err error) *mcp.CallToolResult {
			errorEncodeCalls++
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "encoded: " + err.Error()}},
				IsError: true,
			}
		},
		ResultMetaEnhancers: []ResultMetaEnhancer{
			func(_ context.Context, _ *mcp.CallToolRequest, res *mcp.CallToolResult) *mcp.CallToolResult {
				metaCalls++
				if res.Meta == nil {
					res.Meta = mcp.Meta{}
				}
				res.Meta["enhanced"] = "yes"
				return res
			},
		},
	}

	next := func(ctx context.Context, _ string, req mcp.Request) (mcp.Result, error) {
		attemptCtxs = append(attemptCtxs, ctx)
		callReq := req.(*mcp.CallToolRequest)
		if len(attemptCtxs) == 1 {
			err := pkgerrors.Wrap(NewURLAuthRequirement("secure:write", "please authorize"), "tool endpoint failed")
			EncodeToolError(ctx, callReq, err)
			return sdkErrorResult(err.Error()), nil
		}
		grant, ok := URLAuthGrantFromContext(ctx)
		if !ok || grant == nil || grant.Subject != "user-1" {
			return nil, fmt.Errorf("expected grant on retry, got %+v (ok=%v)", grant, ok)
		}
		if ctx.Value(ctxKey("enriched")) != "yes" {
			return nil, stderrors.New("expected enriched context value on retry")
		}
		return newToolResult("ok"), nil
	}

	handler := NewReceivingMiddleware(
		config,
		WithURLAuthCoordinator(coordinator),
		withElicitationAdapter(adapter),
	)(next)
	res, err := handler(context.Background(), methodToolsCall, fakeCallToolRequest("secure_echo", `{"msg":"hi"}`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	callRes, ok := res.(*mcp.CallToolResult)
	if !ok || callRes.IsError {
		t.Fatalf("unexpected result: %+v", res)
	}
	if got := firstText(t, callRes.Content).Text; got != "ok" {
		t.Fatalf("unexpected result text: %q", got)
	}
	if callRes.Meta["enhanced"] != "yes" {
		t.Fatalf("expected the A3 metadata enhancer to run, got %+v", callRes.Meta)
	}
	if enrichCalls != 1 {
		t.Fatalf("A1 enricher calls = %d, want 1", enrichCalls)
	}
	if errorEncodeCalls != 0 {
		t.Fatalf("A2 encoder must skip the auth requirement, got %d calls", errorEncodeCalls)
	}
	if metaCalls != 1 {
		t.Fatalf("A3 enhancer calls = %d, want 1", metaCalls)
	}
	if len(attemptCtxs) != 2 {
		t.Fatalf("pipeline attempts = %d, want 2", len(attemptCtxs))
	}
	if stateFromContext(attemptCtxs[0]) == nil || stateFromContext(attemptCtxs[0]) != stateFromContext(attemptCtxs[1]) {
		t.Fatal("the retry context must carry the same per-call state")
	}
	if _, ok := URLAuthGrantFromContext(attemptCtxs[0]); ok {
		t.Fatal("the first attempt must not carry a grant")
	}
	if adapter.elicitCount() != 1 || adapter.requiredCount() != 0 {
		t.Fatalf("elicit calls = %d, required calls = %d, want 1/0", adapter.elicitCount(), adapter.requiredCount())
	}
	if adapter.notifyCount() != 1 || len(adapter.notifyIDs) != 1 {
		t.Fatalf("notify calls = %d, want 1 (best-effort even when it fails)", adapter.notifyCount())
	}
	elicitTx := adapter.elicitT[0]
	if elicitTx.SessionID != "sess-1" || elicitTx.Scope != "secure:write" ||
		elicitTx.Description != "please authorize" {
		t.Fatalf("unexpected elicitation transaction: %+v", elicitTx)
	}
	if elicitTx.URL != "https://auth.example/login?state="+url.QueryEscape(elicitTx.State) {
		t.Fatalf("unexpected elicitation URL %q", elicitTx.URL)
	}
	if !strings.HasPrefix(elicitTx.CallbackURL, "https://mcp.example.com"+DefaultURLAuthCallbackPath+"?state=") {
		t.Fatalf("unexpected callback URL %q", elicitTx.CallbackURL)
	}
	if adapter.notifyIDs[0] != elicitTx.ElicitationID {
		t.Fatalf("notify ID = %q, want %q", adapter.notifyIDs[0], elicitTx.ElicitationID)
	}
}

func TestURLAuthServerRequestFailures(t *testing.T) {
	cases := []struct {
		name           string
		mutateCfg      func(*URLAuthConfig)
		setupAdapter   func(*fakeElicitationAdapter, *URLAuthCoordinator)
		wantErr        error
		wantElicitCall int
	}{
		{
			name: "decline",
			setupAdapter: func(a *fakeElicitationAdapter, _ *URLAuthCoordinator) {
				a.elicitFn = func(context.Context, mcp.Request, URLAuthTransaction) (elicitationAction, error) {
					return elicitationDecline, nil
				}
			},
			wantErr:        ErrURLAuthDeclined,
			wantElicitCall: 1,
		},
		{
			name: "cancel",
			setupAdapter: func(a *fakeElicitationAdapter, _ *URLAuthCoordinator) {
				a.elicitFn = func(context.Context, mcp.Request, URLAuthTransaction) (elicitationAction, error) {
					return elicitationCancel, nil
				}
			},
			wantErr:        ErrURLAuthCancelled,
			wantElicitCall: 1,
		},
		{
			name: "elicitation error",
			setupAdapter: func(a *fakeElicitationAdapter, _ *URLAuthCoordinator) {
				a.elicitFn = func(context.Context, mcp.Request, URLAuthTransaction) (elicitationAction, error) {
					return "", stderrors.New("client disconnected")
				}
			},
			wantErr:        ErrURLAuthFailed,
			wantElicitCall: 1,
		},
		{
			name: "unexpected action",
			setupAdapter: func(a *fakeElicitationAdapter, _ *URLAuthCoordinator) {
				a.elicitFn = func(context.Context, mcp.Request, URLAuthTransaction) (elicitationAction, error) {
					return elicitationAction("unknown"), nil
				}
			},
			wantErr:        ErrURLAuthFailed,
			wantElicitCall: 1,
		},
		{
			name: "missing session",
			setupAdapter: func(a *fakeElicitationAdapter, _ *URLAuthCoordinator) {
				a.sessionID = ""
				a.hasSession = false
			},
			wantErr:        ErrURLAuthFailed,
			wantElicitCall: 0,
		},
		{
			name: "wait timeout",
			mutateCfg: func(cfg *URLAuthConfig) {
				cfg.WaitTimeout = 30 * time.Millisecond
			},
			setupAdapter: func(a *fakeElicitationAdapter, _ *URLAuthCoordinator) {
				a.elicitFn = func(context.Context, mcp.Request, URLAuthTransaction) (elicitationAction, error) {
					return elicitationAccept, nil
				}
			},
			wantErr:        ErrURLAuthTimeout,
			wantElicitCall: 1,
		},
		{
			name: "coordinator closed while waiting",
			setupAdapter: func(a *fakeElicitationAdapter, c *URLAuthCoordinator) {
				a.elicitFn = func(context.Context, mcp.Request, URLAuthTransaction) (elicitationAction, error) {
					c.Close()
					return elicitationAccept, nil
				}
			},
			wantErr:        ErrURLAuthClosed,
			wantElicitCall: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := newTestURLAuthConfig()
			cfg.Mode = URLAuthModeServerRequest
			if tc.mutateCfg != nil {
				tc.mutateCfg(cfg)
			}
			coordinator := mustURLAuthCoordinator(t, cfg)
			adapter := &fakeElicitationAdapter{
				sessionID:       "sess-1",
				hasSession:      true,
				protocolVersion: "2025-11-25",
				supportsURL:     true,
			}
			tc.setupAdapter(adapter, coordinator)

			var encodedErr error
			var a3Calls int
			config := &Config{
				URLAuth: cfg,
				ToolErrorEncoder: func(_ context.Context, _ *mcp.CallToolRequest, err error) *mcp.CallToolResult {
					encodedErr = err
					return &mcp.CallToolResult{
						Content: []mcp.Content{&mcp.TextContent{Text: "encoded: " + err.Error()}},
						IsError: true,
					}
				},
				ResultMetaEnhancers: []ResultMetaEnhancer{
					func(_ context.Context, _ *mcp.CallToolRequest, res *mcp.CallToolResult) *mcp.CallToolResult {
						a3Calls++
						return res
					},
				},
			}
			attempts := 0
			next := urlauthRequirementNext(&attempts, nil)
			handler := NewReceivingMiddleware(
				config,
				WithURLAuthCoordinator(coordinator),
				withElicitationAdapter(adapter),
			)(next)

			res, err := handler(context.Background(), methodToolsCall, fakeCallToolRequest("secure_echo", `{"msg":"hi"}`))
			if err != nil {
				t.Fatalf("unexpected protocol error: %v", err)
			}
			callRes, ok := res.(*mcp.CallToolResult)
			if !ok || !callRes.IsError {
				t.Fatalf("expected an encoded tool error result, got %+v", res)
			}
			if encodedErr == nil || !stderrors.Is(encodedErr, tc.wantErr) {
				t.Fatalf("encoded error = %v, want %v", encodedErr, tc.wantErr)
			}
			if attempts != 1 {
				t.Fatalf("pipeline attempts = %d, want 1", attempts)
			}
			if a3Calls != 0 {
				t.Fatalf("A3 must not run on intermediate errors, got %d calls", a3Calls)
			}
			if adapter.elicitCount() != tc.wantElicitCall {
				t.Fatalf("elicit calls = %d, want %d", adapter.elicitCount(), tc.wantElicitCall)
			}
			if adapter.requiredCount() != 0 {
				t.Fatalf("error-retry must not be used, got %d required calls", adapter.requiredCount())
			}
			if adapter.notifyCount() != 0 {
				t.Fatalf("no grant was produced, got %d notify calls", adapter.notifyCount())
			}
			if _, _, ok := coordinator.grantFor("sess-1", "secure:write"); ok {
				t.Fatal("a failed flow must not cache a grant")
			}
		})
	}
}

func TestURLAuthDefaultErrorFrame(t *testing.T) {
	cfg := newTestURLAuthConfig()
	cfg.Mode = URLAuthModeServerRequest
	coordinator := mustURLAuthCoordinator(t, cfg)
	adapter := &fakeElicitationAdapter{
		sessionID:       "sess-1",
		hasSession:      true,
		protocolVersion: "2025-11-25",
		supportsURL:     true,
		elicitFn: func(context.Context, mcp.Request, URLAuthTransaction) (elicitationAction, error) {
			return elicitationDecline, nil
		},
	}

	var a3Calls int
	config := &Config{
		URLAuth: cfg,
		ResultMetaEnhancers: []ResultMetaEnhancer{
			func(_ context.Context, _ *mcp.CallToolRequest, res *mcp.CallToolResult) *mcp.CallToolResult {
				a3Calls++
				return res
			},
		},
	}
	attempts := 0
	handler := NewReceivingMiddleware(
		config,
		WithURLAuthCoordinator(coordinator),
		withElicitationAdapter(adapter),
	)(urlauthRequirementNext(&attempts, nil))

	res, err := handler(context.Background(), methodToolsCall, fakeCallToolRequest("secure_echo", `{"msg":"hi"}`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	callRes, ok := res.(*mcp.CallToolResult)
	if !ok || !callRes.IsError {
		t.Fatalf("expected the default error frame, got %+v", res)
	}
	if got := firstText(t, callRes.Content).Text; !strings.Contains(got, ErrURLAuthDeclined.Error()) {
		t.Fatalf("unexpected error text: %q", got)
	}
	if callRes.Meta != nil {
		t.Fatalf("the default error frame must not carry metadata, got %+v", callRes.Meta)
	}
	if a3Calls != 0 {
		t.Fatalf("A3 must not run on error frames, got %d calls", a3Calls)
	}
}

func TestURLAuthErrorRetryFlow(t *testing.T) {
	cfg := newTestURLAuthConfig()
	cfg.Mode = URLAuthModeAuto
	var buildCalls int
	var lastTx URLAuthTransaction
	cfg.BuildURL = func(_ context.Context, tx URLAuthTransaction) (string, error) {
		buildCalls++
		lastTx = tx
		return "https://auth.example/login?state=" + url.QueryEscape(tx.State), nil
	}
	coordinator := mustURLAuthCoordinator(t, cfg)
	adapter := &fakeElicitationAdapter{
		sessionID:       "sess-1",
		hasSession:      true,
		protocolVersion: "2025-11-25",
		supportsURL:     false,
	}

	var enrichCalls, errorEncodeCalls, metaCalls, attempts int
	config := &Config{
		URLAuth: cfg,
		RequestCtxEnrichers: []RequestCtxEnricher{
			func(ctx context.Context, _ *mcp.CallToolRequest) (context.Context, error) {
				enrichCalls++
				return ctx, nil
			},
		},
		ToolErrorEncoder: func(_ context.Context, _ *mcp.CallToolRequest, err error) *mcp.CallToolResult {
			errorEncodeCalls++
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "encoded: " + err.Error()}},
				IsError: true,
			}
		},
		ResultMetaEnhancers: []ResultMetaEnhancer{
			func(_ context.Context, _ *mcp.CallToolRequest, res *mcp.CallToolResult) *mcp.CallToolResult {
				metaCalls++
				if res.Meta == nil {
					res.Meta = mcp.Meta{}
				}
				res.Meta["enhanced"] = "yes"
				return res
			},
		},
	}

	next := func(ctx context.Context, _ string, req mcp.Request) (mcp.Result, error) {
		attempts++
		callReq := req.(*mcp.CallToolRequest)
		if grant, ok := URLAuthGrantFromContext(ctx); ok && grant != nil {
			return newToolResult("granted:" + grant.Subject), nil
		}
		err := pkgerrors.Wrap(&URLAuthRequirement{
			Scope:    "secure:write",
			Message:  "please authorize",
			Metadata: map[string]string{"tool": "secure_echo"},
		}, "tool endpoint failed")
		EncodeToolError(ctx, callReq, err)
		return sdkErrorResult(err.Error()), nil
	}

	handler := NewReceivingMiddleware(
		config,
		WithURLAuthCoordinator(coordinator),
		withElicitationAdapter(adapter),
	)(next)
	req := fakeCallToolRequest("secure_echo", `{"msg":"hi"}`)

	res, err := handler(context.Background(), methodToolsCall, req)
	if res != nil || !stderrors.Is(err, errFakeURLElicitationRequired) {
		t.Fatalf("first call = (%v, %v), want the -32042 protocol error", res, err)
	}
	if attempts != 1 || enrichCalls != 1 || errorEncodeCalls != 0 || metaCalls != 0 {
		t.Fatalf("unexpected hops: attempts=%d A1=%d A2=%d A3=%d", attempts, enrichCalls, errorEncodeCalls, metaCalls)
	}
	if adapter.requiredCount() != 1 || adapter.elicitCount() != 0 {
		t.Fatalf("required=%d elicit=%d, want 1/0", adapter.requiredCount(), adapter.elicitCount())
	}
	descriptors := adapter.lastDescriptors()
	if len(descriptors) != 1 {
		t.Fatalf("expected one descriptor, got %+v", descriptors)
	}
	first := descriptors[0]
	if first.Scope != "secure:write" || first.Message != "please authorize" ||
		first.Metadata["tool"] != "secure_echo" {
		t.Fatalf("unexpected descriptor: %+v", first)
	}
	if !strings.HasPrefix(first.ElicitationID, "url-auth-") ||
		first.URL != "https://auth.example/login?state="+url.QueryEscape(lastTx.State) {
		t.Fatalf("unexpected descriptor identity: %+v", first)
	}
	if buildCalls != 1 {
		t.Fatalf("BuildURL calls = %d, want 1", buildCalls)
	}
	firstElicitationID := first.ElicitationID
	firstURL := first.URL

	// Before the callback, another tools/call reuses the pending transaction.
	res, err = handler(context.Background(), methodToolsCall, req)
	if res != nil || !stderrors.Is(err, errFakeURLElicitationRequired) {
		t.Fatalf("second call = (%v, %v), want the reused protocol error", res, err)
	}
	if buildCalls != 1 || adapter.requiredCount() != 2 || adapter.elicitCount() != 0 {
		t.Fatalf("pending reuse failed: build=%d required=%d elicit=%d",
			buildCalls, adapter.requiredCount(), adapter.elicitCount())
	}
	reused := adapter.lastDescriptors()
	if len(reused) != 1 || reused[0].ElicitationID != firstElicitationID || reused[0].URL != firstURL {
		t.Fatalf("expected the reused descriptor, got %+v", reused)
	}
	if enrichCalls != 2 || errorEncodeCalls != 0 || metaCalls != 0 {
		t.Fatalf("unexpected hops before callback: A1=%d A2=%d A3=%d", enrichCalls, errorEncodeCalls, metaCalls)
	}

	// The browser completes the out-of-band callback.
	rec := serveURLAuthCallback(coordinator.CallbackHandler(), http.MethodGet,
		callbackTargetForState(lastTx.CallbackURL, lastTx.State, "code-1"), "", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("callback status = %d: %s", rec.Code, rec.Body.String())
	}

	// The next call consumes the cached grant and retries transparently.
	attempts = 0
	res, err = handler(context.Background(), methodToolsCall, req)
	if err != nil {
		t.Fatalf("third call failed: %v", err)
	}
	callRes, ok := res.(*mcp.CallToolResult)
	if !ok || callRes.IsError {
		t.Fatalf("expected a successful result, got %+v", res)
	}
	if got := firstText(t, callRes.Content).Text; got != "granted:user-1" {
		t.Fatalf("unexpected result text: %q", got)
	}
	if callRes.Meta["enhanced"] != "yes" {
		t.Fatalf("expected A3 metadata, got %+v", callRes.Meta)
	}
	if attempts != 2 || metaCalls != 1 {
		t.Fatalf("attempts=%d A3=%d, want 2/1", attempts, metaCalls)
	}
	if enrichCalls != 3 || errorEncodeCalls != 0 {
		t.Fatalf("A1=%d A2=%d, want 3/0", enrichCalls, errorEncodeCalls)
	}
	if adapter.requiredCount() != 2 || adapter.elicitCount() != 0 {
		t.Fatalf("required=%d elicit=%d, want 2/0", adapter.requiredCount(), adapter.elicitCount())
	}
	if adapter.notifyCount() != 1 || adapter.notifyIDs[0] != firstElicitationID {
		t.Fatalf("notify calls = %d ids=%v, want 1 for %q", adapter.notifyCount(), adapter.notifyIDs, firstElicitationID)
	}

	// Later calls keep reusing the cached grant without new elicitation.
	attempts = 0
	res, err = handler(context.Background(), methodToolsCall, req)
	if err != nil {
		t.Fatalf("fourth call failed: %v", err)
	}
	if res.(*mcp.CallToolResult).IsError || attempts != 2 {
		t.Fatalf("cached grant reuse failed: result=%+v attempts=%d", res, attempts)
	}
	if adapter.requiredCount() != 2 || adapter.notifyCount() != 1 {
		t.Fatalf("unexpected extra coordination: required=%d notify=%d", adapter.requiredCount(), adapter.notifyCount())
	}
	if metaCalls != 2 {
		t.Fatalf("A3 calls = %d, want 2", metaCalls)
	}
}

func TestURLAuthUnsupportedClientDegrades(t *testing.T) {
	cases := []struct {
		name        string
		mode        URLAuthMode
		supportsURL bool
		protocol    string
	}{
		{name: "auto with old protocol", mode: URLAuthModeAuto, supportsURL: false, protocol: "2025-06-18"},
		{name: "auto with empty protocol", mode: URLAuthModeAuto, supportsURL: false, protocol: ""},
		{name: "explicit server-request without capability", mode: URLAuthModeServerRequest, supportsURL: false, protocol: "2025-11-25"},
		{name: "explicit error-retry with old protocol", mode: URLAuthModeErrorRetry, supportsURL: true, protocol: "2025-06-18"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := newTestURLAuthConfig()
			cfg.Mode = tc.mode
			coordinator := mustURLAuthCoordinator(t, cfg)
			adapter := &fakeElicitationAdapter{
				sessionID:       "sess-1",
				hasSession:      true,
				protocolVersion: tc.protocol,
				supportsURL:     tc.supportsURL,
			}

			var encodedErr error
			var a3Calls int
			config := &Config{
				URLAuth: cfg,
				ToolErrorEncoder: func(_ context.Context, _ *mcp.CallToolRequest, err error) *mcp.CallToolResult {
					encodedErr = err
					return &mcp.CallToolResult{
						Content: []mcp.Content{&mcp.TextContent{Text: "degraded: " + err.Error()}},
						IsError: true,
					}
				},
				ResultMetaEnhancers: []ResultMetaEnhancer{
					func(_ context.Context, _ *mcp.CallToolRequest, res *mcp.CallToolResult) *mcp.CallToolResult {
						a3Calls++
						return res
					},
				},
			}
			attempts := 0
			handler := NewReceivingMiddleware(
				config,
				WithURLAuthCoordinator(coordinator),
				withElicitationAdapter(adapter),
			)(urlauthRequirementNext(&attempts, nil))

			res, err := handler(context.Background(), methodToolsCall, fakeCallToolRequest("secure_echo", `{"msg":"hi"}`))
			if err != nil {
				t.Fatalf("unexpected protocol error: %v", err)
			}
			callRes, ok := res.(*mcp.CallToolResult)
			if !ok || !callRes.IsError {
				t.Fatalf("expected a degraded tool error, got %+v", res)
			}
			if encodedErr == nil || !stderrors.Is(encodedErr, ErrURLAuthFailed) {
				t.Fatalf("encoded error = %v, want ErrURLAuthFailed", encodedErr)
			}
			var requirement *URLAuthRequirement
			if !stderrors.As(encodedErr, &requirement) || requirement == nil || requirement.Scope != "secure:write" {
				t.Fatalf("degraded error must keep the requirement context, got %v", encodedErr)
			}
			if attempts != 1 || a3Calls != 0 {
				t.Fatalf("attempts=%d A3=%d, want 1/0", attempts, a3Calls)
			}
			if adapter.elicitCount() != 0 || adapter.requiredCount() != 0 {
				t.Fatalf("elicit=%d required=%d, want 0/0", adapter.elicitCount(), adapter.requiredCount())
			}
			coordinator.mu.Lock()
			txCount := len(coordinator.txByID)
			coordinator.mu.Unlock()
			if txCount != 0 {
				t.Fatalf("degraded clients must not create transactions, got %d", txCount)
			}
		})
	}
}

func TestURLAuthCustomApplyGrant(t *testing.T) {
	setup := func(t *testing.T, applyGrant func(context.Context, *mcp.CallToolRequest, *URLAuthGrant) (context.Context, error)) (
		*URLAuthConfig,
		*URLAuthCoordinator,
		*fakeElicitationAdapter,
	) {
		t.Helper()
		cfg := newTestURLAuthConfig()
		cfg.Mode = URLAuthModeServerRequest
		cfg.ApplyGrant = applyGrant
		coordinator := mustURLAuthCoordinator(t, cfg)
		adapter := &fakeElicitationAdapter{
			sessionID:       "sess-1",
			hasSession:      true,
			protocolVersion: "2025-11-25",
			supportsURL:     true,
		}
		adapter.elicitFn = func(_ context.Context, _ mcp.Request, tx URLAuthTransaction) (elicitationAction, error) {
			rec := serveURLAuthCallback(coordinator.CallbackHandler(), http.MethodGet,
				callbackTargetForState(tx.CallbackURL, tx.State, "code-1"), "", "", nil)
			if rec.Code != http.StatusOK {
				return "", fmt.Errorf("callback status %d", rec.Code)
			}
			return elicitationAccept, nil
		}
		return cfg, coordinator, adapter
	}

	t.Run("reattaches the per-call state after a fresh context", func(t *testing.T) {
		cfg, coordinator, adapter := setup(t, func(_ context.Context, _ *mcp.CallToolRequest, grant *URLAuthGrant) (context.Context, error) {
			return context.WithValue(context.Background(), ctxKey("customGrant"), grant.Subject), nil
		})
		var metaCalls int
		config := &Config{
			URLAuth: cfg,
			ResultMetaEnhancers: []ResultMetaEnhancer{
				func(_ context.Context, _ *mcp.CallToolRequest, res *mcp.CallToolResult) *mcp.CallToolResult {
					metaCalls++
					if res.Meta == nil {
						res.Meta = mcp.Meta{}
					}
					res.Meta["custom"] = "applied"
					return res
				},
			},
		}
		var attemptCtxs []context.Context
		attempts := 0
		next := func(ctx context.Context, _ string, req mcp.Request) (mcp.Result, error) {
			attempts++
			attemptCtxs = append(attemptCtxs, ctx)
			if attempts == 1 {
				err := pkgerrors.Wrap(NewURLAuthRequirement("secure:write", "please authorize"), "tool endpoint failed")
				EncodeToolError(ctx, req.(*mcp.CallToolRequest), err)
				return sdkErrorResult(err.Error()), nil
			}
			if got := ctx.Value(ctxKey("customGrant")); got != "user-1" {
				return nil, fmt.Errorf("expected the custom grant context value, got %v", got)
			}
			return newToolResult("custom-ok"), nil
		}
		handler := NewReceivingMiddleware(
			config,
			WithURLAuthCoordinator(coordinator),
			withElicitationAdapter(adapter),
		)(next)

		res, err := handler(context.Background(), methodToolsCall, fakeCallToolRequest("secure_echo", `{"msg":"hi"}`))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		callRes := res.(*mcp.CallToolResult)
		if callRes.IsError || firstText(t, callRes.Content).Text != "custom-ok" {
			t.Fatalf("unexpected result: %+v", callRes)
		}
		if callRes.Meta["custom"] != "applied" || metaCalls != 1 {
			t.Fatalf("A3 must still run after a custom context: meta=%+v calls=%d", callRes.Meta, metaCalls)
		}
		if len(attemptCtxs) != 2 || stateFromContext(attemptCtxs[1]) == nil {
			t.Fatal("the middleware must reattach the per-call state to the custom context")
		}
	})

	t.Run("retry limit is enforced when the endpoint rejects the grant", func(t *testing.T) {
		cfg, coordinator, adapter := setup(t, func(_ context.Context, _ *mcp.CallToolRequest, grant *URLAuthGrant) (context.Context, error) {
			return context.WithValue(context.Background(), ctxKey("customGrant"), grant.Subject), nil
		})
		var encodedErr error
		config := &Config{
			URLAuth: cfg,
			ToolErrorEncoder: func(_ context.Context, _ *mcp.CallToolRequest, err error) *mcp.CallToolResult {
				encodedErr = err
				return &mcp.CallToolResult{
					Content: []mcp.Content{&mcp.TextContent{Text: "encoded: " + err.Error()}},
					IsError: true,
				}
			},
		}
		attempts := 0
		next := func(ctx context.Context, _ string, req mcp.Request) (mcp.Result, error) {
			attempts++
			err := pkgerrors.Wrap(NewURLAuthRequirement("secure:write", "still not authorized"), "tool endpoint failed")
			EncodeToolError(ctx, req.(*mcp.CallToolRequest), err)
			return sdkErrorResult(err.Error()), nil
		}
		handler := NewReceivingMiddleware(
			config,
			WithURLAuthCoordinator(coordinator),
			withElicitationAdapter(adapter),
		)(next)

		res, err := handler(context.Background(), methodToolsCall, fakeCallToolRequest("secure_echo", `{"msg":"hi"}`))
		if err != nil {
			t.Fatalf("unexpected protocol error: %v", err)
		}
		if callRes, ok := res.(*mcp.CallToolResult); !ok || !callRes.IsError {
			t.Fatalf("expected an encoded attempt-limit error, got %+v", res)
		}
		if encodedErr == nil || !stderrors.Is(encodedErr, ErrURLAuthAttempts) {
			t.Fatalf("encoded error = %v, want ErrURLAuthAttempts", encodedErr)
		}
		if attempts != 2 {
			t.Fatalf("pipeline attempts = %d, want 2", attempts)
		}
		if adapter.elicitCount() != 1 {
			t.Fatalf("elicit calls = %d, want 1", adapter.elicitCount())
		}
	})

	t.Run("apply grant error fails without retrying", func(t *testing.T) {
		cfg, coordinator, adapter := setup(t, func(context.Context, *mcp.CallToolRequest, *URLAuthGrant) (context.Context, error) {
			return nil, stderrors.New("cannot attach grant")
		})
		var encodedErr error
		var metaCalls int
		config := &Config{
			URLAuth: cfg,
			ToolErrorEncoder: func(_ context.Context, _ *mcp.CallToolRequest, err error) *mcp.CallToolResult {
				encodedErr = err
				return &mcp.CallToolResult{
					Content: []mcp.Content{&mcp.TextContent{Text: "encoded: " + err.Error()}},
					IsError: true,
				}
			},
			ResultMetaEnhancers: []ResultMetaEnhancer{
				func(_ context.Context, _ *mcp.CallToolRequest, res *mcp.CallToolResult) *mcp.CallToolResult {
					metaCalls++
					return res
				},
			},
		}
		attempts := 0
		handler := NewReceivingMiddleware(
			config,
			WithURLAuthCoordinator(coordinator),
			withElicitationAdapter(adapter),
		)(urlauthRequirementNext(&attempts, nil))

		res, err := handler(context.Background(), methodToolsCall, fakeCallToolRequest("secure_echo", `{"msg":"hi"}`))
		if err != nil {
			t.Fatalf("unexpected protocol error: %v", err)
		}
		if callRes, ok := res.(*mcp.CallToolResult); !ok || !callRes.IsError {
			t.Fatalf("expected an encoded apply-grant error, got %+v", res)
		}
		if encodedErr == nil || !stderrors.Is(encodedErr, ErrURLAuthFailed) ||
			!strings.Contains(encodedErr.Error(), "apply grant failed") {
			t.Fatalf("encoded error = %v, want ErrURLAuthFailed", encodedErr)
		}
		if attempts != 1 || metaCalls != 0 {
			t.Fatalf("attempts=%d A3=%d, want 1/0", attempts, metaCalls)
		}
	})
}

func TestURLAuthConcurrentCallsShareElicitation(t *testing.T) {
	cfg := newTestURLAuthConfig()
	cfg.Mode = URLAuthModeAuto
	cfg.WaitTimeout = time.Second
	coordinator := mustURLAuthCoordinator(t, cfg)
	adapter := &fakeElicitationAdapter{
		sessionID:       "sess-1",
		hasSession:      true,
		protocolVersion: "2025-11-25",
		supportsURL:     true,
	}
	adapter.elicitFn = func(_ context.Context, _ mcp.Request, tx URLAuthTransaction) (elicitationAction, error) {
		time.Sleep(10 * time.Millisecond)
		rec := serveURLAuthCallback(coordinator.CallbackHandler(), http.MethodGet,
			callbackTargetForState(tx.CallbackURL, tx.State, "code-1"), "", "", nil)
		if rec.Code != http.StatusOK {
			return "", fmt.Errorf("callback status %d", rec.Code)
		}
		return elicitationAccept, nil
	}

	config := &Config{URLAuth: cfg}
	next := urlauthRequirementNext(new(int), nil)
	handler := NewReceivingMiddleware(
		config,
		WithURLAuthCoordinator(coordinator),
		withElicitationAdapter(adapter),
	)(next)

	const callers = 4
	var wg sync.WaitGroup
	results := make([]*mcp.CallToolResult, callers)
	errs := make([]error, callers)
	start := make(chan struct{})
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			res, err := handler(context.Background(), methodToolsCall, fakeCallToolRequest("secure_echo", `{"msg":"hi"}`))
			errs[idx] = err
			if callRes, ok := res.(*mcp.CallToolResult); ok {
				results[idx] = callRes
			}
		}(i)
	}
	close(start)
	wg.Wait()

	for i := 0; i < callers; i++ {
		if errs[i] != nil {
			t.Fatalf("caller %d failed: %v", i, errs[i])
		}
		if results[i] == nil || results[i].IsError {
			t.Fatalf("caller %d got an error result: %+v", i, results[i])
		}
		if got := firstText(t, results[i].Content).Text; got != "granted:user-1" {
			t.Fatalf("caller %d result = %q, want the granted result", i, got)
		}
	}
	if adapter.elicitCount() != 1 {
		t.Fatalf("elicit calls = %d, want 1 shared elicitation", adapter.elicitCount())
	}
	if adapter.requiredCount() != 0 {
		t.Fatalf("required calls = %d, want 0", adapter.requiredCount())
	}
	if adapter.notifyCount() != 1 {
		t.Fatalf("notify calls = %d, want 1", adapter.notifyCount())
	}
}
