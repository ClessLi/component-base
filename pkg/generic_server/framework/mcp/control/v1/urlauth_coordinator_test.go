package v1

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func newTestURLAuthConfig() *URLAuthConfig {
	return &URLAuthConfig{
		Mode:          URLAuthModeServerRequest,
		PublicBaseURL: "https://mcp.example.com",
		WaitTimeout:   time.Second,
		PollInterval:  5 * time.Millisecond,
		StateTTL:      time.Minute,
		MaxAttempts:   2,
		BuildURL: func(_ context.Context, tx URLAuthTransaction) (string, error) {
			return "https://auth.example/login?state=" + url.QueryEscape(tx.State), nil
		},
		Complete: func(_ context.Context, tx URLAuthTransaction, _ URLAuthCallback) (*URLAuthGrant, error) {
			return &URLAuthGrant{
				Subject:   "user-1",
				Scopes:    []string{tx.Scope},
				ExpiresAt: time.Now().Add(time.Minute),
				Claims:    map[string]any{"provider": "test"},
			}, nil
		},
	}
}

func mustURLAuthCoordinator(t *testing.T, cfg *URLAuthConfig) *URLAuthCoordinator {
	t.Helper()
	coordinator, err := NewURLAuthCoordinator(cfg)
	if err != nil {
		t.Fatalf("NewURLAuthCoordinator failed: %v", err)
	}
	t.Cleanup(coordinator.Close)
	return coordinator
}

func serveURLAuthCallback(handler http.Handler, method, target, body, contentType string, headers map[string]string) *httptest.ResponseRecorder {
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, target, reader)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func callbackTargetForState(callbackURL, state, code string) string {
	parsed, err := url.Parse(callbackURL)
	if err != nil {
		return callbackURL
	}
	query := parsed.Query()
	if state != "" {
		query.Set("state", state)
	}
	if code != "" {
		query.Set("code", code)
	}
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func TestURLAuthConfigNormalizationAndValidation(t *testing.T) {
	t.Run("applies defaults and copies the config", func(t *testing.T) {
		cfg := &URLAuthConfig{
			PublicBaseURL: "https://mcp.example.com",
			AllowedHosts:  []string{"auth.example", "mcp.example.com"},
			BuildURL: func(context.Context, URLAuthTransaction) (string, error) {
				return "https://auth.example/login", nil
			},
			Complete: func(_ context.Context, tx URLAuthTransaction, _ URLAuthCallback) (*URLAuthGrant, error) {
				return &URLAuthGrant{Subject: "user", Scopes: []string{tx.Scope}}, nil
			},
		}
		coordinator := mustURLAuthCoordinator(t, cfg)
		got := coordinator.Config()

		if got.Mode != URLAuthModeAuto {
			t.Fatalf("mode = %q, want %q", got.Mode, URLAuthModeAuto)
		}
		if got.CallbackPath != DefaultURLAuthCallbackPath {
			t.Fatalf("callback path = %q, want %q", got.CallbackPath, DefaultURLAuthCallbackPath)
		}
		if got.WaitTimeout != DefaultURLAuthWaitTimeout ||
			got.PollInterval != DefaultURLAuthPollInterval ||
			got.StateTTL != DefaultURLAuthStateTTL ||
			got.MaxAttempts != DefaultURLAuthMaxAttempts ||
			got.MaxPendingPerSession != DefaultURLAuthMaxPendingPerSess {
			t.Fatalf("unexpected defaults: %+v", got)
		}
		if got.ApplyGrant == nil {
			t.Fatal("expected the default ApplyGrant hook")
		}
		if cfg.Mode != "" || cfg.CallbackPath != "" || cfg.WaitTimeout != 0 {
			t.Fatalf("normalization must not mutate the caller config: %+v", cfg)
		}
		got.AllowedHosts[0] = "mutated.example"
		if got2 := coordinator.Config(); got2.AllowedHosts[0] != "auth.example" {
			t.Fatalf("Config must return a copy of AllowedHosts, got %+v", got2.AllowedHosts)
		}
	})

	t.Run("rejects invalid configurations", func(t *testing.T) {
		validBuild := func(context.Context, URLAuthTransaction) (string, error) {
			return "https://auth.example/login", nil
		}
		validComplete := func(context.Context, URLAuthTransaction, URLAuthCallback) (*URLAuthGrant, error) {
			return &URLAuthGrant{Subject: "user"}, nil
		}
		cases := []struct {
			name string
			cfg  *URLAuthConfig
		}{
			{name: "nil config", cfg: nil},
			{
				name: "invalid mode",
				cfg: &URLAuthConfig{
					Mode: "bogus", PublicBaseURL: "https://mcp.example.com",
					BuildURL: validBuild, Complete: validComplete,
				},
			},
			{
				name: "relative callback path",
				cfg: &URLAuthConfig{
					CallbackPath: "callback", PublicBaseURL: "https://mcp.example.com",
					BuildURL: validBuild, Complete: validComplete,
				},
			},
			{
				name: "root callback path",
				cfg: &URLAuthConfig{
					CallbackPath: "/", PublicBaseURL: "https://mcp.example.com",
					BuildURL: validBuild, Complete: validComplete,
				},
			},
			{
				name: "callback path with query",
				cfg: &URLAuthConfig{
					CallbackPath: "/cb?x=1", PublicBaseURL: "https://mcp.example.com",
					BuildURL: validBuild, Complete: validComplete,
				},
			},
			{
				name: "callback path not clean",
				cfg: &URLAuthConfig{
					CallbackPath: "/a/../b", PublicBaseURL: "https://mcp.example.com",
					BuildURL: validBuild, Complete: validComplete,
				},
			},
			{
				name: "callback path with control character",
				cfg: &URLAuthConfig{
					CallbackPath: "/cb\x00", PublicBaseURL: "https://mcp.example.com",
					BuildURL: validBuild, Complete: validComplete,
				},
			},
			{
				name: "negative wait timeout",
				cfg: &URLAuthConfig{
					WaitTimeout: -time.Second, PublicBaseURL: "https://mcp.example.com",
					BuildURL: validBuild, Complete: validComplete,
				},
			},
			{
				name: "negative poll interval",
				cfg: &URLAuthConfig{
					PollInterval: -time.Second, PublicBaseURL: "https://mcp.example.com",
					BuildURL: validBuild, Complete: validComplete,
				},
			},
			{
				name: "negative state ttl",
				cfg: &URLAuthConfig{
					StateTTL: -time.Second, PublicBaseURL: "https://mcp.example.com",
					BuildURL: validBuild, Complete: validComplete,
				},
			},
			{
				name: "negative max attempts",
				cfg: &URLAuthConfig{
					MaxAttempts: -1, PublicBaseURL: "https://mcp.example.com",
					BuildURL: validBuild, Complete: validComplete,
				},
			},
			{
				name: "negative max pending",
				cfg: &URLAuthConfig{
					MaxPendingPerSession: -1, PublicBaseURL: "https://mcp.example.com",
					BuildURL: validBuild, Complete: validComplete,
				},
			},
			{
				name: "missing build URL",
				cfg: &URLAuthConfig{
					PublicBaseURL: "https://mcp.example.com", Complete: validComplete,
				},
			},
			{
				name: "missing complete and poll",
				cfg: &URLAuthConfig{
					PublicBaseURL: "https://mcp.example.com", BuildURL: validBuild,
				},
			},
			{
				name: "complete without public base URL",
				cfg: &URLAuthConfig{
					BuildURL: validBuild, Complete: validComplete,
				},
			},
			{
				name: "http public base URL without loopback opt-in",
				cfg: &URLAuthConfig{
					PublicBaseURL: "http://mcp.example.com", BuildURL: validBuild, Complete: validComplete,
				},
			},
			{
				name: "userinfo in public base URL",
				cfg: &URLAuthConfig{
					PublicBaseURL: "https://user:pass@mcp.example.com", BuildURL: validBuild, Complete: validComplete,
				},
			},
			{
				name: "query in public base URL",
				cfg: &URLAuthConfig{
					PublicBaseURL: "https://mcp.example.com/base?x=1", BuildURL: validBuild, Complete: validComplete,
				},
			},
			{
				name: "fragment in public base URL",
				cfg: &URLAuthConfig{
					PublicBaseURL: "https://mcp.example.com/base#frag", BuildURL: validBuild, Complete: validComplete,
				},
			},
			{
				name: "public base URL host outside allowlist",
				cfg: &URLAuthConfig{
					PublicBaseURL: "https://mcp.example.com", AllowedHosts: []string{"auth.example"},
					BuildURL: validBuild, Complete: validComplete,
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := NewURLAuthCoordinator(tc.cfg); err == nil {
					t.Fatal("expected a configuration error")
				}
			})
		}
	})

	t.Run("accepts poll-only error-retry config without public base URL", func(t *testing.T) {
		coordinator := mustURLAuthCoordinator(t, &URLAuthConfig{
			Mode: URLAuthModeErrorRetry,
			BuildURL: func(context.Context, URLAuthTransaction) (string, error) {
				return "https://auth.example/login", nil
			},
			Poll: func(context.Context, URLAuthTransaction) (*URLAuthGrant, bool, error) {
				return nil, false, nil
			},
		})
		if coordinator.Config().PublicBaseURL != "" {
			t.Fatalf("expected an empty public base URL, got %q", coordinator.Config().PublicBaseURL)
		}
	})

	t.Run("allows loopback http when explicitly enabled", func(t *testing.T) {
		coordinator := mustURLAuthCoordinator(t, &URLAuthConfig{
			PublicBaseURL:         "http://127.0.0.1:8080",
			AllowInsecureLoopback: true,
			BuildURL: func(context.Context, URLAuthTransaction) (string, error) {
				return "http://localhost:9000/login", nil
			},
			Complete: func(context.Context, URLAuthTransaction, URLAuthCallback) (*URLAuthGrant, error) {
				return &URLAuthGrant{Subject: "user"}, nil
			},
		})
		if coordinator.Config().PublicBaseURL != "http://127.0.0.1:8080" {
			t.Fatal("expected the loopback public base URL to be accepted")
		}
	})
}

func TestURLAuthURLValidation(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		allowHTTP bool
		allowed   []string
		wantErr   bool
	}{
		{name: "valid https", raw: "https://auth.example/login?state=abc"},
		{name: "http rejected by default", raw: "http://auth.example/login", wantErr: true},
		{name: "http loopback rejected without opt-in", raw: "http://127.0.0.1:8080/login", wantErr: true},
		{name: "http loopback allowed with opt-in", raw: "http://127.0.0.1:8080/login", allowHTTP: true},
		{name: "http localhost allowed with opt-in", raw: "http://localhost:8080/login", allowHTTP: true},
		{name: "http remote rejected even with opt-in", raw: "http://auth.example/login", allowHTTP: true, wantErr: true},
		{name: "non http scheme", raw: "ftp://auth.example/login", wantErr: true},
		{name: "empty", raw: "", wantErr: true},
		{name: "userinfo", raw: "https://user:pass@auth.example/login", wantErr: true},
		{name: "missing host", raw: "https:///login", wantErr: true},
		{name: "control character", raw: "https://auth.example/lo\ngin", wantErr: true},
		{name: "overlong", raw: "https://auth.example/" + strings.Repeat("a", maxURLAuthURLLength), wantErr: true},
		{name: "host allowlist match", raw: "https://auth.example/login", allowed: []string{"AUTH.example"}},
		{name: "host allowlist mismatch", raw: "https://evil.example/login", allowed: []string{"auth.example"}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := validateURLAuthURL(tc.raw, tc.allowHTTP, tc.allowed)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected an error for %q", tc.raw)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for %q: %v", tc.raw, err)
			}
			if parsed == nil {
				t.Fatal("expected a parsed URL")
			}
		})
	}
}

func TestValidateURLAuthGrant(t *testing.T) {
	future := time.Now().Add(time.Minute)
	past := time.Now().Add(-time.Second)
	tx := URLAuthTransaction{Scope: "read"}

	t.Run("nil grant", func(t *testing.T) {
		if _, err := validateURLAuthGrant(tx, nil); err == nil {
			t.Fatal("expected an error for a nil grant")
		}
	})

	t.Run("empty scopes default to the transaction scope", func(t *testing.T) {
		grant, err := validateURLAuthGrant(tx, &URLAuthGrant{Subject: "user", ExpiresAt: future})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(grant.Scopes) != 1 || grant.Scopes[0] != "read" {
			t.Fatalf("unexpected scopes: %v", grant.Scopes)
		}
	})

	t.Run("missing required scope", func(t *testing.T) {
		if _, err := validateURLAuthGrant(tx, &URLAuthGrant{
			Subject: "user", Scopes: []string{"write"}, ExpiresAt: future,
		}); err == nil {
			t.Fatal("expected a scope mismatch error")
		}
	})

	t.Run("expired grant", func(t *testing.T) {
		if _, err := validateURLAuthGrant(tx, &URLAuthGrant{
			Subject: "user", Scopes: []string{"read"}, ExpiresAt: past,
		}); err == nil {
			t.Fatal("expected an expired grant error")
		}
	})

	t.Run("deep copies scopes", func(t *testing.T) {
		in := &URLAuthGrant{Subject: "user", Scopes: []string{"read", "write"}, ExpiresAt: future}
		grant, err := validateURLAuthGrant(tx, in)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		grant.Scopes[0] = "mutated"
		if in.Scopes[0] != "read" {
			t.Fatalf("expected the input scopes to stay unchanged, got %v", in.Scopes)
		}
	})
}

func TestResolveURLAuthDelivery(t *testing.T) {
	cases := []struct {
		name          string
		mode          URLAuthMode
		supportsURL   bool
		protocol      string
		wantMode      URLAuthMode
		wantSupported bool
	}{
		{name: "auto prefers server-request", mode: URLAuthModeAuto, supportsURL: true, protocol: "2025-11-25", wantMode: URLAuthModeServerRequest, wantSupported: true},
		{name: "auto falls back to error-retry", mode: URLAuthModeAuto, supportsURL: false, protocol: "2025-11-25", wantMode: URLAuthModeErrorRetry, wantSupported: true},
		{name: "auto degrades on old protocol", mode: URLAuthModeAuto, supportsURL: false, protocol: "2025-06-18"},
		{name: "auto degrades on empty version", mode: URLAuthModeAuto, supportsURL: false, protocol: ""},
		{name: "explicit server-request requires capability", mode: URLAuthModeServerRequest, supportsURL: false, protocol: "2025-11-25"},
		{name: "explicit server-request with capability", mode: URLAuthModeServerRequest, supportsURL: true, protocol: "2025-11-25", wantMode: URLAuthModeServerRequest, wantSupported: true},
		{name: "explicit error-retry requires version", mode: URLAuthModeErrorRetry, supportsURL: true, protocol: "2025-06-18"},
		{name: "explicit error-retry supported", mode: URLAuthModeErrorRetry, supportsURL: false, protocol: "2025-11-25", wantMode: URLAuthModeErrorRetry, wantSupported: true},
		{name: "explicit error-retry later version", mode: URLAuthModeErrorRetry, supportsURL: false, protocol: "2025-12-01", wantMode: URLAuthModeErrorRetry, wantSupported: true},
		{name: "invalid mode", mode: "bogus", supportsURL: true, protocol: "2025-11-25"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mode, ok := resolveURLAuthDelivery(tc.mode, tc.supportsURL, tc.protocol)
			if ok != tc.wantSupported || mode != tc.wantMode {
				t.Fatalf("resolveURLAuthDelivery = (%q, %v), want (%q, %v)", mode, ok, tc.wantMode, tc.wantSupported)
			}
		})
	}
}

func TestURLAuthCoordinatorChallenge(t *testing.T) {
	coordinator := mustURLAuthCoordinator(t, newTestURLAuthConfig())
	ctx := context.Background()
	req := &URLAuthRequirement{
		Scope:    "secure:read",
		Message:  "Please authorize",
		Metadata: map[string]string{"tool": "secure_echo"},
	}

	tx, err := coordinator.challenge(ctx, "sess-1", req, "fingerprint-1")
	if err != nil {
		t.Fatalf("challenge failed: %v", err)
	}
	if tx.SessionID != "sess-1" || tx.Scope != "secure:read" || tx.Description != "Please authorize" {
		t.Fatalf("unexpected transaction: %+v", tx)
	}
	if !strings.HasPrefix(tx.ElicitationID, "url-auth-") {
		t.Fatalf("unexpected elicitation ID %q", tx.ElicitationID)
	}
	if len(tx.State) != 64 {
		t.Fatalf("expected a 32-byte hex state, got %d characters", len(tx.State))
	}
	if tx.URL != "https://auth.example/login?state="+url.QueryEscape(tx.State) {
		t.Fatalf("unexpected auth URL %q", tx.URL)
	}
	wantCallback := "https://mcp.example.com" + DefaultURLAuthCallbackPath + "?state=" + url.QueryEscape(tx.State)
	if tx.CallbackURL != wantCallback {
		t.Fatalf("callback URL = %q, want %q", tx.CallbackURL, wantCallback)
	}
	if tx.Metadata["tool"] != "secure_echo" {
		t.Fatalf("unexpected metadata: %+v", tx.Metadata)
	}

	// Same key reuses the pending transaction.
	reused, err := coordinator.challenge(ctx, "sess-1", req, "fingerprint-1")
	if err != nil {
		t.Fatalf("reused challenge failed: %v", err)
	}
	if reused.ElicitationID != tx.ElicitationID || reused.State != tx.State || reused.URL != tx.URL {
		t.Fatalf("expected the pending transaction to be reused, got %+v", reused)
	}

	// A different fingerprint, scope or session creates a new transaction.
	differentFingerprint, err := coordinator.challenge(ctx, "sess-1", req, "fingerprint-2")
	if err != nil {
		t.Fatalf("challenge with a different fingerprint failed: %v", err)
	}
	if differentFingerprint.ElicitationID == tx.ElicitationID {
		t.Fatal("expected a new transaction for a different argument fingerprint")
	}
	differentSession, err := coordinator.challenge(ctx, "sess-2", req, "fingerprint-1")
	if err != nil {
		t.Fatalf("challenge for a different session failed: %v", err)
	}
	if differentSession.ElicitationID == tx.ElicitationID {
		t.Fatal("expected a new transaction for a different session")
	}

	t.Run("default message and nil requirement guards", func(t *testing.T) {
		if _, err := coordinator.challenge(ctx, "", req, "fp"); err == nil {
			t.Fatal("expected a session ID error")
		}
		if _, err := coordinator.challenge(ctx, "sess-x", nil, "fp"); err == nil {
			t.Fatal("expected a requirement error")
		}
		noMessage, err := coordinator.challenge(ctx, "sess-x", &URLAuthRequirement{Scope: "s"}, "fp")
		if err != nil {
			t.Fatalf("challenge failed: %v", err)
		}
		if noMessage.Description != defaultURLAuthMessage {
			t.Fatalf("description = %q, want %q", noMessage.Description, defaultURLAuthMessage)
		}
	})
}

func TestURLAuthCoordinatorPendingLimit(t *testing.T) {
	cfg := newTestURLAuthConfig()
	cfg.MaxPendingPerSession = 1
	coordinator := mustURLAuthCoordinator(t, cfg)
	ctx := context.Background()
	req := &URLAuthRequirement{Scope: "scope-a", Message: "auth"}

	first, err := coordinator.challenge(ctx, "sess-1", req, "fp-1")
	if err != nil {
		t.Fatalf("first challenge failed: %v", err)
	}
	if _, err := coordinator.challenge(ctx, "sess-1", req, "fp-2"); !errors.Is(err, ErrURLAuthPendingLimit) {
		t.Fatalf("expected ErrURLAuthPendingLimit, got %v", err)
	}
	if _, err := coordinator.challenge(ctx, "sess-2", req, "fp-2"); err != nil {
		t.Fatalf("a different session must not hit the limit: %v", err)
	}

	coordinator.abort(first, urlAuthTxCancelled, ErrURLAuthCancelled)
	if _, err := coordinator.challenge(ctx, "sess-1", req, "fp-2"); err != nil {
		t.Fatalf("expected a new challenge after abort: %v", err)
	}
}

func TestURLAuthCoordinatorCallback(t *testing.T) {
	t.Run("GET callback completes the transaction once", func(t *testing.T) {
		var completeCalls atomic.Int32
		var mu sync.Mutex
		var received URLAuthCallback
		cfg := newTestURLAuthConfig()
		cfg.Complete = func(_ context.Context, tx URLAuthTransaction, cb URLAuthCallback) (*URLAuthGrant, error) {
			completeCalls.Add(1)
			mu.Lock()
			received = cb
			mu.Unlock()
			return &URLAuthGrant{
				Subject:   "user-1",
				Scopes:    []string{tx.Scope},
				ExpiresAt: time.Now().Add(time.Minute),
			}, nil
		}
		coordinator := mustURLAuthCoordinator(t, cfg)
		handler := coordinator.CallbackHandler()
		ctx := context.Background()

		tx, err := coordinator.challenge(ctx, "sess-1", &URLAuthRequirement{Scope: "secure:read"}, "fp")
		if err != nil {
			t.Fatalf("challenge failed: %v", err)
		}
		target := callbackTargetForState(tx.CallbackURL, tx.State, "code-1")

		rec := serveURLAuthCallback(handler, http.MethodGet, target, "", "", map[string]string{"X-Test": "yes"})
		if rec.Code != http.StatusOK {
			t.Fatalf("callback status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("Cache-Control = %q, want no-store", got)
		}
		if got := rec.Header().Get("Pragma"); got != "no-cache" {
			t.Fatalf("Pragma = %q, want no-cache", got)
		}
		if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/html") {
			t.Fatalf("Content-Type = %q, want text/html", got)
		}
		if strings.Contains(rec.Body.String(), tx.State) || strings.Contains(rec.Body.String(), "code-1") {
			t.Fatalf("callback page must not echo query data: %s", rec.Body.String())
		}
		if completeCalls.Load() != 1 {
			t.Fatalf("Complete calls = %d, want 1", completeCalls.Load())
		}
		mu.Lock()
		if received.Query.Get("state") != tx.State || received.Query.Get("code") != "code-1" {
			t.Fatalf("unexpected callback query: %+v", received.Query)
		}
		if received.Header.Get("X-Test") != "yes" {
			t.Fatalf("expected callback headers to be forwarded, got %+v", received.Header)
		}
		mu.Unlock()

		grant, elicitationID, ok := coordinator.grantFor("sess-1", "secure:read")
		if !ok || grant == nil || grant.Subject != "user-1" {
			t.Fatalf("expected a cached grant, got %+v (ok=%v)", grant, ok)
		}
		if elicitationID != tx.ElicitationID {
			t.Fatalf("grant elicitation ID = %q, want %q", elicitationID, tx.ElicitationID)
		}
		if !coordinator.claimCompletion(tx.ElicitationID) {
			t.Fatal("expected the first completion claim to succeed")
		}
		if coordinator.claimCompletion(tx.ElicitationID) {
			t.Fatal("expected the second completion claim to be rejected")
		}

		// State is single-use: replaying the callback must fail without calling Complete again.
		replay := serveURLAuthCallback(handler, http.MethodGet, target, "", "", nil)
		if replay.Code != http.StatusNotFound {
			t.Fatalf("replay status = %d, want 404", replay.Code)
		}
		if completeCalls.Load() != 1 {
			t.Fatalf("Complete calls after replay = %d, want 1", completeCalls.Load())
		}

		// A completion that happened before await is observed immediately.
		grant, err = coordinator.await(ctx, tx)
		if err != nil || grant == nil || grant.Subject != "user-1" {
			t.Fatalf("await after callback = (%+v, %v)", grant, err)
		}
	})

	t.Run("POST form callback is accepted", func(t *testing.T) {
		coordinator := mustURLAuthCoordinator(t, newTestURLAuthConfig())
		handler := coordinator.CallbackHandler()
		tx, err := coordinator.challenge(context.Background(), "sess-post", &URLAuthRequirement{Scope: "s"}, "fp")
		if err != nil {
			t.Fatalf("challenge failed: %v", err)
		}
		form := url.Values{"state": {tx.State}, "code": {"code-post"}}.Encode()
		rec := serveURLAuthCallback(handler, http.MethodPost,
			"https://mcp.example.com"+DefaultURLAuthCallbackPath, form,
			"application/x-www-form-urlencoded", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST callback status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		if _, _, ok := coordinator.grantFor("sess-post", "s"); !ok {
			t.Fatal("expected a cached grant after the POST callback")
		}
	})

	t.Run("rejects unsupported methods, missing state and unknown state", func(t *testing.T) {
		coordinator := mustURLAuthCoordinator(t, newTestURLAuthConfig())
		handler := coordinator.CallbackHandler()

		rec := serveURLAuthCallback(handler, http.MethodPut, "https://mcp.example.com"+DefaultURLAuthCallbackPath, "", "", nil)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("PUT status = %d, want 405", rec.Code)
		}
		if allow := rec.Header().Get("Allow"); allow != "GET, POST" {
			t.Fatalf("Allow = %q, want GET, POST", allow)
		}

		rec = serveURLAuthCallback(handler, http.MethodGet, "https://mcp.example.com"+DefaultURLAuthCallbackPath, "", "", nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("missing state status = %d, want 400", rec.Code)
		}

		rec = serveURLAuthCallback(handler, http.MethodGet,
			"https://mcp.example.com"+DefaultURLAuthCallbackPath+"?state=unknown", "", "", nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("unknown state status = %d, want 404", rec.Code)
		}
	})

	t.Run("returns 404 when Complete is not configured", func(t *testing.T) {
		cfg := newTestURLAuthConfig()
		cfg.Complete = nil
		cfg.PublicBaseURL = ""
		cfg.Poll = func(context.Context, URLAuthTransaction) (*URLAuthGrant, bool, error) {
			return nil, false, nil
		}
		coordinator := mustURLAuthCoordinator(t, cfg)
		rec := serveURLAuthCallback(coordinator.CallbackHandler(), http.MethodGet,
			"https://mcp.example.com"+DefaultURLAuthCallbackPath+"?state=x", "", "", nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
	})

	t.Run("Complete failure fails the transaction with 502", func(t *testing.T) {
		cfg := newTestURLAuthConfig()
		cfg.Complete = func(context.Context, URLAuthTransaction, URLAuthCallback) (*URLAuthGrant, error) {
			return nil, errors.New("provider exchange failed")
		}
		coordinator := mustURLAuthCoordinator(t, cfg)
		handler := coordinator.CallbackHandler()
		tx, err := coordinator.challenge(context.Background(), "sess-fail", &URLAuthRequirement{Scope: "s"}, "fp")
		if err != nil {
			t.Fatalf("challenge failed: %v", err)
		}
		rec := serveURLAuthCallback(handler, http.MethodGet, callbackTargetForState(tx.CallbackURL, tx.State, ""), "", "", nil)
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", rec.Code)
		}
		grant, err := coordinator.await(context.Background(), tx)
		if grant != nil || !errors.Is(err, ErrURLAuthFailed) {
			t.Fatalf("await failure = (%+v, %v), want ErrURLAuthFailed", grant, err)
		}
		if _, _, ok := coordinator.grantFor("sess-fail", "s"); ok {
			t.Fatal("a failed callback must not cache a grant")
		}
	})

	t.Run("invalid grant fails the callback", func(t *testing.T) {
		cfg := newTestURLAuthConfig()
		cfg.Complete = func(_ context.Context, _ URLAuthTransaction, _ URLAuthCallback) (*URLAuthGrant, error) {
			return &URLAuthGrant{Subject: "user", Scopes: []string{"other"}, ExpiresAt: time.Now().Add(time.Minute)}, nil
		}
		coordinator := mustURLAuthCoordinator(t, cfg)
		tx, err := coordinator.challenge(context.Background(), "sess-badgrant", &URLAuthRequirement{Scope: "required"}, "fp")
		if err != nil {
			t.Fatalf("challenge failed: %v", err)
		}
		rec := serveURLAuthCallback(coordinator.CallbackHandler(), http.MethodGet,
			callbackTargetForState(tx.CallbackURL, tx.State, ""), "", "", nil)
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", rec.Code)
		}
		if _, _, ok := coordinator.grantFor("sess-badgrant", "required"); ok {
			t.Fatal("a grant with a wrong scope must not be cached")
		}
	})

	t.Run("expired state returns 410", func(t *testing.T) {
		cfg := newTestURLAuthConfig()
		cfg.StateTTL = 40 * time.Millisecond
		coordinator := mustURLAuthCoordinator(t, cfg)
		handler := coordinator.CallbackHandler()
		tx, err := coordinator.challenge(context.Background(), "sess-exp", &URLAuthRequirement{Scope: "s"}, "fp")
		if err != nil {
			t.Fatalf("challenge failed: %v", err)
		}
		time.Sleep(80 * time.Millisecond)
		rec := serveURLAuthCallback(handler, http.MethodGet, callbackTargetForState(tx.CallbackURL, tx.State, ""), "", "", nil)
		if rec.Code != http.StatusGone {
			t.Fatalf("status = %d, want 410", rec.Code)
		}
		grant, err := coordinator.await(context.Background(), tx)
		if grant != nil || !errors.Is(err, ErrURLAuthExpired) {
			t.Fatalf("await = (%+v, %v), want ErrURLAuthExpired", grant, err)
		}
	})

	t.Run("closed coordinator returns 503", func(t *testing.T) {
		coordinator := mustURLAuthCoordinator(t, newTestURLAuthConfig())
		tx, err := coordinator.challenge(context.Background(), "sess-close", &URLAuthRequirement{Scope: "s"}, "fp")
		if err != nil {
			t.Fatalf("challenge failed: %v", err)
		}
		target := callbackTargetForState(tx.CallbackURL, tx.State, "")
		coordinator.Close()
		rec := serveURLAuthCallback(coordinator.CallbackHandler(), http.MethodGet, target, "", "", nil)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rec.Code)
		}
	})
}

func TestURLAuthCoordinatorCallbackConcurrentSingleUse(t *testing.T) {
	var completeCalls atomic.Int32
	cfg := newTestURLAuthConfig()
	cfg.Complete = func(_ context.Context, tx URLAuthTransaction, _ URLAuthCallback) (*URLAuthGrant, error) {
		completeCalls.Add(1)
		time.Sleep(10 * time.Millisecond)
		return &URLAuthGrant{Subject: "user", Scopes: []string{tx.Scope}, ExpiresAt: time.Now().Add(time.Minute)}, nil
	}
	coordinator := mustURLAuthCoordinator(t, cfg)
	handler := coordinator.CallbackHandler()
	tx, err := coordinator.challenge(context.Background(), "sess-race", &URLAuthRequirement{Scope: "s"}, "fp")
	if err != nil {
		t.Fatalf("challenge failed: %v", err)
	}
	target := callbackTargetForState(tx.CallbackURL, tx.State, "")

	const callers = 8
	var wg sync.WaitGroup
	statuses := make([]int, callers)
	start := make(chan struct{})
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			rec := serveURLAuthCallback(handler, http.MethodGet, target, "", "", nil)
			statuses[idx] = rec.Code
		}(i)
	}
	close(start)
	wg.Wait()

	successes := 0
	for _, status := range statuses {
		if status == http.StatusOK {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("expected exactly one 200 callback, got statuses %v", statuses)
	}
	if completeCalls.Load() != 1 {
		t.Fatalf("Complete calls = %d, want 1", completeCalls.Load())
	}
}

func TestURLAuthCoordinatorBuildURLFailureAndReuse(t *testing.T) {
	cfg := newTestURLAuthConfig()
	cfg.PublicBaseURL = ""
	cfg.Complete = nil
	cfg.Poll = func(context.Context, URLAuthTransaction) (*URLAuthGrant, bool, error) {
		return nil, false, nil
	}
	var calls atomic.Int32
	buildStarted := make(chan struct{})
	release := make(chan struct{})
	cfg.BuildURL = func(context.Context, URLAuthTransaction) (string, error) {
		if calls.Add(1) == 1 {
			close(buildStarted)
			<-release
			return "", errors.New("provider down")
		}
		return "https://auth.example/login", nil
	}
	coordinator := mustURLAuthCoordinator(t, cfg)
	ctx := context.Background()
	req := &URLAuthRequirement{Scope: "s"}

	firstErr := make(chan error, 1)
	go func() {
		_, err := coordinator.challenge(ctx, "sess-1", req, "fp")
		firstErr <- err
	}()
	<-buildStarted

	secondErr := make(chan error, 1)
	go func() {
		_, err := coordinator.challenge(ctx, "sess-1", req, "fp")
		secondErr <- err
	}()
	time.Sleep(20 * time.Millisecond)
	close(release)

	err1 := <-firstErr
	err2 := <-secondErr
	if !errors.Is(err1, ErrURLAuthFailed) || !errors.Is(err2, ErrURLAuthFailed) {
		t.Fatalf("expected both callers to receive ErrURLAuthFailed, got %v and %v", err1, err2)
	}
	if calls.Load() != 1 {
		t.Fatalf("BuildURL calls = %d, want 1 (pending transaction must be reused)", calls.Load())
	}

	tx, err := coordinator.challenge(ctx, "sess-1", req, "fp")
	if err != nil {
		t.Fatalf("expected a fresh transaction after the failure: %v", err)
	}
	if tx.URL != "https://auth.example/login" {
		t.Fatalf("unexpected URL %q", tx.URL)
	}
}

func TestURLAuthCoordinatorURLValidationOnChallenge(t *testing.T) {
	t.Run("rejects unsafe BuildURL output", func(t *testing.T) {
		cfg := newTestURLAuthConfig()
		cfg.BuildURL = func(context.Context, URLAuthTransaction) (string, error) {
			return "http://auth.example/login", nil
		}
		coordinator := mustURLAuthCoordinator(t, cfg)
		if _, err := coordinator.challenge(context.Background(), "sess-1", &URLAuthRequirement{Scope: "s"}, "fp"); !errors.Is(err, ErrURLAuthFailed) {
			t.Fatalf("expected ErrURLAuthFailed, got %v", err)
		}
		// The failed transaction must not leave a usable state behind.
		coordinator.mu.Lock()
		states := len(coordinator.stateIndex)
		coordinator.mu.Unlock()
		if states != 0 {
			t.Fatalf("expected the failed state to be removed, got %d entries", states)
		}
	})

	t.Run("applies the optional ValidateURL hook", func(t *testing.T) {
		cfg := newTestURLAuthConfig()
		cfg.ValidateURL = func(*url.URL) error { return errors.New("blocked by policy") }
		coordinator := mustURLAuthCoordinator(t, cfg)
		if _, err := coordinator.challenge(context.Background(), "sess-1", &URLAuthRequirement{Scope: "s"}, "fp"); !errors.Is(err, ErrURLAuthFailed) {
			t.Fatalf("expected ErrURLAuthFailed, got %v", err)
		}
	})

	t.Run("rejects loopback http when not explicitly enabled", func(t *testing.T) {
		cfg := newTestURLAuthConfig()
		cfg.PublicBaseURL = "http://127.0.0.1:8080"
		coordinator, err := NewURLAuthCoordinator(cfg)
		if err == nil {
			coordinator.Close()
			t.Fatal("expected NewURLAuthCoordinator to reject the http public base URL")
		}
	})
}

func TestURLAuthCoordinatorAwait(t *testing.T) {
	t.Run("wait timeout", func(t *testing.T) {
		cfg := newTestURLAuthConfig()
		cfg.WaitTimeout = 40 * time.Millisecond
		coordinator := mustURLAuthCoordinator(t, cfg)
		tx, err := coordinator.challenge(context.Background(), "sess-timeout", &URLAuthRequirement{Scope: "s"}, "fp")
		if err != nil {
			t.Fatalf("challenge failed: %v", err)
		}
		start := time.Now()
		grant, err := coordinator.await(context.Background(), tx)
		if grant != nil || !errors.Is(err, ErrURLAuthTimeout) {
			t.Fatalf("await = (%+v, %v), want ErrURLAuthTimeout", grant, err)
		}
		if elapsed := time.Since(start); elapsed < 30*time.Millisecond || elapsed > time.Second {
			t.Fatalf("unexpected wait duration %s", elapsed)
		}
	})

	t.Run("state ttl expiry beats wait timeout", func(t *testing.T) {
		cfg := newTestURLAuthConfig()
		cfg.WaitTimeout = time.Second
		cfg.StateTTL = 40 * time.Millisecond
		coordinator := mustURLAuthCoordinator(t, cfg)
		tx, err := coordinator.challenge(context.Background(), "sess-ttl", &URLAuthRequirement{Scope: "s"}, "fp")
		if err != nil {
			t.Fatalf("challenge failed: %v", err)
		}
		grant, err := coordinator.await(context.Background(), tx)
		if grant != nil || !errors.Is(err, ErrURLAuthExpired) {
			t.Fatalf("await = (%+v, %v), want ErrURLAuthExpired", grant, err)
		}
	})

	t.Run("context cancel", func(t *testing.T) {
		coordinator := mustURLAuthCoordinator(t, newTestURLAuthConfig())
		tx, err := coordinator.challenge(context.Background(), "sess-cancel", &URLAuthRequirement{Scope: "s"}, "fp")
		if err != nil {
			t.Fatalf("challenge failed: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(20 * time.Millisecond)
			cancel()
		}()
		grant, err := coordinator.await(ctx, tx)
		if grant != nil || !errors.Is(err, ErrURLAuthCancelled) {
			t.Fatalf("await = (%+v, %v), want ErrURLAuthCancelled", grant, err)
		}
	})

	t.Run("close wakes waiters with ErrURLAuthClosed", func(t *testing.T) {
		coordinator := mustURLAuthCoordinator(t, newTestURLAuthConfig())
		tx, err := coordinator.challenge(context.Background(), "sess-close", &URLAuthRequirement{Scope: "s"}, "fp")
		if err != nil {
			t.Fatalf("challenge failed: %v", err)
		}
		resultCh := make(chan error, 1)
		go func() {
			_, err := coordinator.await(context.Background(), tx)
			resultCh <- err
		}()
		time.Sleep(20 * time.Millisecond)
		coordinator.Close()
		select {
		case err := <-resultCh:
			if !errors.Is(err, ErrURLAuthClosed) {
				t.Fatalf("await error = %v, want ErrURLAuthClosed", err)
			}
		case <-time.After(time.Second):
			t.Fatal("Close did not wake the waiter")
		}
		coordinator.Close() // idempotent
		if _, err := coordinator.challenge(context.Background(), "sess-close", &URLAuthRequirement{Scope: "s"}, "fp"); !errors.Is(err, ErrURLAuthClosed) {
			t.Fatalf("challenge after Close = %v, want ErrURLAuthClosed", err)
		}
	})

	t.Run("unknown transaction falls back to the grant cache", func(t *testing.T) {
		coordinator := mustURLAuthCoordinator(t, newTestURLAuthConfig())
		if _, err := coordinator.await(context.Background(), URLAuthTransaction{
			ElicitationID: "missing", SessionID: "sess", Scope: "s",
		}); !errors.Is(err, ErrURLAuthExpired) {
			t.Fatalf("await unknown = %v, want ErrURLAuthExpired", err)
		}
	})
}

func TestURLAuthCoordinatorPolling(t *testing.T) {
	t.Run("poll completes the transaction", func(t *testing.T) {
		cfg := newTestURLAuthConfig()
		ready := make(chan struct{})
		var pollCalls atomic.Int32
		cfg.Poll = func(_ context.Context, tx URLAuthTransaction) (*URLAuthGrant, bool, error) {
			pollCalls.Add(1)
			select {
			case <-ready:
				return &URLAuthGrant{Subject: "poll-user", Scopes: []string{tx.Scope}, ExpiresAt: time.Now().Add(time.Minute)}, true, nil
			default:
				return nil, false, nil
			}
		}
		coordinator := mustURLAuthCoordinator(t, cfg)
		tx, err := coordinator.challenge(context.Background(), "sess-poll", &URLAuthRequirement{Scope: "s"}, "fp")
		if err != nil {
			t.Fatalf("challenge failed: %v", err)
		}
		close(ready)
		grant, err := coordinator.await(context.Background(), tx)
		if err != nil || grant == nil || grant.Subject != "poll-user" {
			t.Fatalf("await = (%+v, %v), want the polled grant", grant, err)
		}
		if pollCalls.Load() < 1 {
			t.Fatal("expected the Poll hook to be called")
		}
		cached, _, ok := coordinator.grantFor("sess-poll", "s")
		if !ok || cached.Subject != "poll-user" {
			t.Fatalf("expected the polled grant to be cached, got %+v", cached)
		}
	})

	t.Run("poll error fails the transaction", func(t *testing.T) {
		cfg := newTestURLAuthConfig()
		cfg.Poll = func(context.Context, URLAuthTransaction) (*URLAuthGrant, bool, error) {
			return nil, false, errors.New("provider unavailable")
		}
		coordinator := mustURLAuthCoordinator(t, cfg)
		tx, err := coordinator.challenge(context.Background(), "sess-poll-err", &URLAuthRequirement{Scope: "s"}, "fp")
		if err != nil {
			t.Fatalf("challenge failed: %v", err)
		}
		grant, err := coordinator.await(context.Background(), tx)
		if grant != nil || !errors.Is(err, ErrURLAuthFailed) {
			t.Fatalf("await = (%+v, %v), want ErrURLAuthFailed", grant, err)
		}
	})

	t.Run("poll without grant fails the transaction", func(t *testing.T) {
		cfg := newTestURLAuthConfig()
		cfg.Poll = func(context.Context, URLAuthTransaction) (*URLAuthGrant, bool, error) {
			return nil, true, nil
		}
		coordinator := mustURLAuthCoordinator(t, cfg)
		tx, err := coordinator.challenge(context.Background(), "sess-poll-nil", &URLAuthRequirement{Scope: "s"}, "fp")
		if err != nil {
			t.Fatalf("challenge failed: %v", err)
		}
		grant, err := coordinator.await(context.Background(), tx)
		if grant != nil || !errors.Is(err, ErrURLAuthFailed) {
			t.Fatalf("await = (%+v, %v), want ErrURLAuthFailed", grant, err)
		}
	})

	t.Run("callback completion stops polling and keeps the first terminal state", func(t *testing.T) {
		cfg := newTestURLAuthConfig()
		pollStarted := make(chan struct{})
		releasePoll := make(chan struct{})
		var pollCalls atomic.Int32
		cfg.Poll = func(_ context.Context, tx URLAuthTransaction) (*URLAuthGrant, bool, error) {
			if pollCalls.Add(1) == 1 {
				close(pollStarted)
				<-releasePoll
			}
			return &URLAuthGrant{Subject: "late-poll", Scopes: []string{tx.Scope}, ExpiresAt: time.Now().Add(time.Minute)}, true, nil
		}
		coordinator := mustURLAuthCoordinator(t, cfg)
		tx, err := coordinator.challenge(context.Background(), "sess-poll-race", &URLAuthRequirement{Scope: "s"}, "fp")
		if err != nil {
			t.Fatalf("challenge failed: %v", err)
		}
		select {
		case <-pollStarted:
		case <-time.After(time.Second):
			t.Fatal("Poll was never invoked")
		}

		rec := serveURLAuthCallback(coordinator.CallbackHandler(), http.MethodGet,
			callbackTargetForState(tx.CallbackURL, tx.State, ""), "", "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("callback status = %d, want 200", rec.Code)
		}
		// Release the in-flight poll only after the callback already finalized
		// the transaction; its late grant must not overwrite the first result.
		close(releasePoll)

		grant, err := coordinator.await(context.Background(), tx)
		if err != nil || grant == nil || grant.Subject != "user-1" {
			t.Fatalf("await = (%+v, %v), want the callback grant", grant, err)
		}
		time.Sleep(30 * time.Millisecond)
		cached, _, ok := coordinator.grantFor("sess-poll-race", "s")
		if !ok || cached.Subject != "user-1" {
			t.Fatalf("expected the callback grant to win, got %+v", cached)
		}
		coordinator.mu.Lock()
		terminalState := coordinator.txByID[tx.ElicitationID].state
		coordinator.mu.Unlock()
		if terminalState != urlAuthTxCompleted {
			t.Fatalf("terminal state = %v, want completed", terminalState)
		}
	})
}

func TestURLAuthCoordinatorCloseSession(t *testing.T) {
	cfg := newTestURLAuthConfig()
	coordinator := mustURLAuthCoordinator(t, cfg)
	ctx := context.Background()

	tx1, err := coordinator.challenge(ctx, "sess-1", &URLAuthRequirement{Scope: "s1"}, "fp1")
	if err != nil {
		t.Fatalf("challenge tx1 failed: %v", err)
	}
	rec := serveURLAuthCallback(coordinator.CallbackHandler(), http.MethodGet,
		callbackTargetForState(tx1.CallbackURL, tx1.State, ""), "", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("callback status = %d, want 200", rec.Code)
	}
	tx2, err := coordinator.challenge(ctx, "sess-2", &URLAuthRequirement{Scope: "s2"}, "fp2")
	if err != nil {
		t.Fatalf("challenge tx2 failed: %v", err)
	}

	coordinator.CloseSession("")
	coordinator.CloseSession("unknown-session")

	coordinator.CloseSession("sess-1")
	if _, _, ok := coordinator.grantFor("sess-1", "s1"); ok {
		t.Fatal("CloseSession must clear cached grants for the session")
	}
	coordinator.mu.Lock()
	state2 := coordinator.txByID[tx2.ElicitationID].state
	coordinator.mu.Unlock()
	if state2.terminal() {
		t.Fatalf("CloseSession must not touch other sessions, tx2 state = %v", state2)
	}

	waiter := make(chan error, 1)
	go func() {
		_, err := coordinator.await(ctx, tx2)
		waiter <- err
	}()
	time.Sleep(20 * time.Millisecond)
	coordinator.CloseSession("sess-2")
	select {
	case err := <-waiter:
		if !errors.Is(err, ErrURLAuthClosed) {
			t.Fatalf("await error = %v, want ErrURLAuthClosed", err)
		}
	case <-time.After(time.Second):
		t.Fatal("CloseSession did not wake the waiter")
	}
}

func TestURLAuthCoordinatorGrantExpiry(t *testing.T) {
	cfg := newTestURLAuthConfig()
	cfg.Complete = func(_ context.Context, tx URLAuthTransaction, _ URLAuthCallback) (*URLAuthGrant, error) {
		return &URLAuthGrant{
			Subject:   "short-lived",
			Scopes:    []string{tx.Scope},
			ExpiresAt: time.Now().Add(30 * time.Millisecond),
		}, nil
	}
	coordinator := mustURLAuthCoordinator(t, cfg)
	tx, err := coordinator.challenge(context.Background(), "sess-exp-grant", &URLAuthRequirement{Scope: "s"}, "fp")
	if err != nil {
		t.Fatalf("challenge failed: %v", err)
	}
	rec := serveURLAuthCallback(coordinator.CallbackHandler(), http.MethodGet,
		callbackTargetForState(tx.CallbackURL, tx.State, ""), "", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("callback status = %d, want 200", rec.Code)
	}
	if _, _, ok := coordinator.grantFor("sess-exp-grant", "s"); !ok {
		t.Fatal("expected the grant to be cached before expiry")
	}
	time.Sleep(60 * time.Millisecond)
	if _, _, ok := coordinator.grantFor("sess-exp-grant", "s"); ok {
		t.Fatal("expected the expired grant to be evicted")
	}
	coordinator.mu.Lock()
	grants := len(coordinator.grants)
	coordinator.mu.Unlock()
	if grants != 0 {
		t.Fatalf("expected the expired grant to be pruned, got %d entries", grants)
	}
}

func TestURLAuthCoordinatorConcurrentChallengeReuse(t *testing.T) {
	var buildCalls atomic.Int32
	cfg := newTestURLAuthConfig()
	cfg.BuildURL = func(_ context.Context, tx URLAuthTransaction) (string, error) {
		buildCalls.Add(1)
		time.Sleep(5 * time.Millisecond)
		return "https://auth.example/login?state=" + url.QueryEscape(tx.State), nil
	}
	coordinator := mustURLAuthCoordinator(t, cfg)
	req := &URLAuthRequirement{Scope: "shared"}

	const callers = 12
	var wg sync.WaitGroup
	results := make([]URLAuthTransaction, callers)
	errs := make([]error, callers)
	start := make(chan struct{})
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			results[idx], errs[idx] = coordinator.challenge(context.Background(), "sess-shared", req, "same-fp")
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("caller %d failed: %v", i, err)
		}
		if results[i].ElicitationID != results[0].ElicitationID || results[i].State != results[0].State {
			t.Fatalf("caller %d got a different transaction: %+v vs %+v", i, results[i], results[0])
		}
	}
	if buildCalls.Load() != 1 {
		t.Fatalf("BuildURL calls = %d, want 1", buildCalls.Load())
	}
}

func TestURLAuthFingerprintCanonicalization(t *testing.T) {
	makeReq := func(name, args string) *mcp.CallToolRequest {
		return &mcp.CallToolRequest{
			Params: &mcp.CallToolParamsRaw{Name: name, Arguments: json.RawMessage(args)},
		}
	}

	reordered := urlAuthFingerprint(makeReq("secure_echo", `{"b":2,"a":1,"nested":{"y":true,"x":[1,2]}}`))
	canonical := urlAuthFingerprint(makeReq("secure_echo", `{ "a": 1, "nested": {"x": [1, 2], "y": true}, "b": 2 }`))
	if reordered != canonical {
		t.Fatalf("expected key order and whitespace to be ignored: %q vs %q", reordered, canonical)
	}
	if reordered == urlAuthFingerprint(makeReq("secure_echo", `{"a":1}`)) {
		t.Fatal("different arguments must produce a different fingerprint")
	}
	if reordered == urlAuthFingerprint(makeReq("other_tool", `{"b":2,"a":1,"nested":{"y":true,"x":[1,2]}}`)) {
		t.Fatal("different tool names must produce a different fingerprint")
	}
	if urlAuthFingerprint(nil) != urlAuthFingerprint(makeReq("", "")) {
		t.Fatal("nil requests and empty requests must share the empty fingerprint")
	}

	big1 := urlAuthFingerprint(makeReq("tool", `{"id":9007199254740993}`))
	big2 := urlAuthFingerprint(makeReq("tool", `{"id":9007199254740992}`))
	if big1 == big2 {
		t.Fatal("large integer arguments must not be rounded through float64")
	}

	invalidA := urlAuthFingerprint(makeReq("tool", `{not-json`))
	invalidB := urlAuthFingerprint(makeReq("tool", `{}`))
	if invalidA == invalidB {
		t.Fatal("invalid JSON must fall back to the trimmed raw arguments")
	}
}
