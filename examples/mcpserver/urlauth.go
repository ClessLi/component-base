// Copyright 2024 ClessLi. All rights reserved.
// Use of this source code is governed by a MIT style
// license that can be found in the LICENSE file.

package mcpserver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"html"
	"net/http"
	"net/url"
	"sync"
	"time"

	mcpcontrolv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/control/v1"

	"github.com/gin-gonic/gin"
)

const (
	// authPagePath is the demo authorization page registered via ExtraRoutes.
	authPagePath = "/demo/auth"

	// demoAuthCodeTTL bounds the lifetime of one-time authorization codes.
	demoAuthCodeTTL = 5 * time.Minute
)

// demoURLAuthProvider is an in-memory authentication provider for the example.
// BuildURL returns the demo authorization page URL; the page renders an
// approval form that issues a one-time code and redirects to the framework
// callback; Complete verifies and consumes the code to produce a grant.
type demoURLAuthProvider struct {
	mu sync.Mutex

	callbackURLs map[string]string
	codes        map[string]demoAuthCode
	now          func() time.Time
}

type demoAuthCode struct {
	state     string
	expiresAt time.Time
}

// Compile-time check that demoURLAuthProvider can be mounted through ExtraRoutes.
var _ interface {
	Register(router *gin.Engine) error
} = (*demoURLAuthProvider)(nil)

func newDemoURLAuthProvider() *demoURLAuthProvider {
	return &demoURLAuthProvider{
		callbackURLs: make(map[string]string),
		codes:        make(map[string]demoAuthCode),
		now:          time.Now,
	}
}

// config returns the application-owned hooks and security settings. Scalar
// values (mode, public base URL, timings) are merged in by the options layer
// via MCPServingOptions.ApplyTo, which preserves these hooks.
func (p *demoURLAuthProvider) config() *mcpcontrolv1.URLAuthConfig {
	return &mcpcontrolv1.URLAuthConfig{
		// The example listens on plain http loopback; production deployments
		// must use https and leave this disabled.
		AllowInsecureLoopback: true,
		BuildURL:              p.buildURL,
		Complete:              p.complete,
	}
}

func (p *demoURLAuthProvider) buildURL(_ context.Context, tx mcpcontrolv1.URLAuthTransaction) (string, error) {
	callback, err := url.Parse(tx.CallbackURL)
	if err != nil || callback.Scheme == "" || callback.Host == "" {
		return "", errors.New("demo URL auth requires a valid callback URL")
	}
	authURL := url.URL{
		Scheme:   callback.Scheme,
		Host:     callback.Host,
		Path:     authPagePath,
		RawQuery: url.Values{"state": {tx.State}}.Encode(),
	}
	p.mu.Lock()
	p.callbackURLs[tx.State] = tx.CallbackURL
	p.mu.Unlock()
	return authURL.String(), nil
}

func (p *demoURLAuthProvider) complete(
	_ context.Context,
	tx mcpcontrolv1.URLAuthTransaction,
	cb mcpcontrolv1.URLAuthCallback,
) (*mcpcontrolv1.URLAuthGrant, error) {
	code := cb.Query.Get("code")
	if code == "" {
		return nil, errors.New("missing authorization code")
	}
	p.mu.Lock()
	entry, ok := p.codes[code]
	if ok {
		delete(p.codes, code)
	}
	now := p.now()
	p.mu.Unlock()
	if !ok || entry.state != tx.State || !now.Before(entry.expiresAt) {
		return nil, errors.New("invalid or expired authorization code")
	}
	return &mcpcontrolv1.URLAuthGrant{
		Subject:   "demo-user",
		Scopes:    []string{tx.Scope},
		ExpiresAt: now.Add(10 * time.Minute),
		Claims:    map[string]any{"provider": "demo"},
	}, nil
}

// Register mounts the demo authorization page on the MCP gin engine.
func (p *demoURLAuthProvider) Register(router *gin.Engine) error {
	router.GET(authPagePath, p.handleAuthPage)
	router.POST(authPagePath, p.handleAuthPage)
	return nil
}

func (p *demoURLAuthProvider) handleAuthPage(c *gin.Context) {
	if c.Request.Method == http.MethodPost {
		p.handleAuthSubmit(c)
		return
	}
	state := c.Query("state")
	if state == "" {
		c.String(http.StatusBadRequest, "missing authentication state")
		return
	}
	p.mu.Lock()
	_, ok := p.callbackURLs[state]
	p.mu.Unlock()
	if !ok {
		c.String(http.StatusBadRequest, "unknown or expired authentication state")
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Header("Pragma", "no-cache")
	c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(`<!doctype html>
<html><head><meta charset="utf-8"><title>Demo Authorization</title></head>
<body>
<h1>Demo Login</h1>
<p>Approve the request to continue the secure MCP tool call.</p>
<form method="post" action="`+authPagePath+`">
  <input type="hidden" name="state" value="`+html.EscapeString(state)+`">
  <button type="submit">Approve</button>
</form>
</body></html>`))
}

func (p *demoURLAuthProvider) handleAuthSubmit(c *gin.Context) {
	state := c.PostForm("state")
	if state == "" {
		c.String(http.StatusBadRequest, "missing authentication state")
		return
	}
	p.mu.Lock()
	callbackURL, ok := p.callbackURLs[state]
	if ok {
		delete(p.callbackURLs, state)
	}
	p.mu.Unlock()
	if !ok {
		c.String(http.StatusBadRequest, "unknown or expired authentication state")
		return
	}
	code, err := demoRandomCode()
	if err != nil {
		c.String(http.StatusInternalServerError, "failed to issue authorization code")
		return
	}
	p.mu.Lock()
	p.codes[code] = demoAuthCode{state: state, expiresAt: p.now().Add(demoAuthCodeTTL)}
	p.mu.Unlock()

	callback, err := url.Parse(callbackURL)
	if err != nil {
		c.String(http.StatusInternalServerError, "invalid callback URL")
		return
	}
	query := callback.Query()
	query.Set("code", code)
	callback.RawQuery = query.Encode()
	c.Redirect(http.StatusSeeOther, callback.String())
}

func demoRandomCode() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}
