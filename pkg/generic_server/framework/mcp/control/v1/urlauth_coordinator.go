package v1

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// urlAuthTxState tracks one transaction through the URL authentication state
// machine: pending -> elicited -> awaiting_callback -> terminal.
type urlAuthTxState int

const (
	urlAuthTxPending urlAuthTxState = iota
	urlAuthTxElicited
	urlAuthTxAwaitingCallback
	urlAuthTxVerifying
	urlAuthTxCompleted
	urlAuthTxDeclined
	urlAuthTxCancelled
	urlAuthTxExpired
	urlAuthTxFailed
)

func (s urlAuthTxState) terminal() bool {
	return s == urlAuthTxCompleted ||
		s == urlAuthTxDeclined ||
		s == urlAuthTxCancelled ||
		s == urlAuthTxExpired ||
		s == urlAuthTxFailed
}

type urlAuthPendingKey struct {
	sessionID   string
	scope       string
	fingerprint string
}

type urlAuthGrantKey struct {
	sessionID string
	scope     string
}

type urlAuthGrantEntry struct {
	grant         *URLAuthGrant
	elicitationID string
}

type urlAuthTx struct {
	tx          URLAuthTransaction
	fingerprint string
	state       urlAuthTxState
	expiresAt   time.Time

	done      chan struct{}
	urlReady  chan struct{}
	readyOnce sync.Once

	readyErr    error
	grant       *URLAuthGrant
	terminalErr error

	completionClaimed bool
}

func (tx *urlAuthTx) snapshot() URLAuthTransaction {
	out := tx.tx
	out.Metadata = cloneStringMap(tx.tx.Metadata)
	return out
}

func (tx *urlAuthTx) closeReady() {
	tx.readyOnce.Do(func() { close(tx.urlReady) })
}

// URLAuthCoordinator owns URL authentication transactions, grants, callback
// handling and polling for one server run cycle. It never calls application
// hooks while holding its mutex.
type URLAuthCoordinator struct {
	cfg     URLAuthConfig
	rootCtx context.Context
	cancel  context.CancelFunc

	mu           sync.Mutex
	closed       bool
	txByID       map[string]*urlAuthTx
	stateIndex   map[string]*urlAuthTx
	pendingIndex map[urlAuthPendingKey]*urlAuthTx
	grants       map[urlAuthGrantKey]urlAuthGrantEntry
}

// NewURLAuthCoordinator validates cfg and builds a coordinator.
func NewURLAuthCoordinator(cfg *URLAuthConfig) (*URLAuthCoordinator, error) {
	normalized, err := normalizeURLAuthConfig(cfg)
	if err != nil {
		return nil, err
	}
	rootCtx, cancel := context.WithCancel(context.Background())
	return &URLAuthCoordinator{
		cfg:          normalized,
		rootCtx:      rootCtx,
		cancel:       cancel,
		txByID:       make(map[string]*urlAuthTx),
		stateIndex:   make(map[string]*urlAuthTx),
		pendingIndex: make(map[urlAuthPendingKey]*urlAuthTx),
		grants:       make(map[urlAuthGrantKey]urlAuthGrantEntry),
	}, nil
}

// Config returns the normalized configuration used by the coordinator.
func (c *URLAuthCoordinator) Config() URLAuthConfig {
	cfg := c.cfg
	cfg.AllowedHosts = append([]string(nil), c.cfg.AllowedHosts...)
	return cfg
}

// Close terminates every active transaction, wakes all waiters and releases
// coordinator resources. It is idempotent.
func (c *URLAuthCoordinator) Close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.cancel()
	for _, tx := range c.txByID {
		if !tx.state.terminal() {
			c.finishLocked(tx, urlAuthTxFailed, nil, ErrURLAuthClosed)
		}
	}
	c.txByID = make(map[string]*urlAuthTx)
	c.stateIndex = make(map[string]*urlAuthTx)
	c.pendingIndex = make(map[urlAuthPendingKey]*urlAuthTx)
	c.grants = make(map[urlAuthGrantKey]urlAuthGrantEntry)
	c.mu.Unlock()
}

// CloseSession terminates active transactions and clears cached grants for one
// MCP session. It is safe to call for unknown sessions.
func (c *URLAuthCoordinator) CloseSession(sessionID string) {
	if sessionID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for key := range c.grants {
		if key.sessionID == sessionID {
			delete(c.grants, key)
		}
	}
	for _, tx := range c.txByID {
		if tx.tx.SessionID != sessionID {
			continue
		}
		if !tx.state.terminal() {
			c.finishLocked(tx, urlAuthTxFailed, nil, ErrURLAuthClosed)
		}
	}
}

// CallbackHandler returns the HTTP handler serving the framework callback
// route. It accepts GET or POST, consumes the state once, performs the
// server-side exchange through the Complete hook and never echoes query data.
func (c *URLAuthCoordinator) CallbackHandler() http.Handler {
	return http.HandlerFunc(c.handleCallback)
}

func (c *URLAuthCoordinator) handleCallback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		writeURLAuthCallbackPage(w, http.StatusMethodNotAllowed, "Authentication request is not supported")
		return
	}
	if c.cfg.Complete == nil {
		writeURLAuthCallbackPage(w, http.StatusNotFound, "Authentication callback is not enabled")
		return
	}

	query := make(url.Values)
	for key, values := range r.URL.Query() {
		query[key] = append([]string(nil), values...)
	}
	if r.Method == http.MethodPost {
		contentType := strings.ToLower(r.Header.Get("Content-Type"))
		if contentType == "" || strings.HasPrefix(contentType, "application/x-www-form-urlencoded") {
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
			if err := r.ParseForm(); err != nil {
				writeURLAuthCallbackPage(w, http.StatusBadRequest, "Invalid authentication request")
				return
			}
			for key, values := range r.PostForm {
				query[key] = append(query[key], values...)
			}
		}
	}
	state := query.Get("state")
	if state == "" {
		writeURLAuthCallbackPage(w, http.StatusBadRequest, "Invalid authentication state")
		return
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		writeURLAuthCallbackPage(w, http.StatusServiceUnavailable, "Authentication is unavailable")
		return
	}
	tx := c.stateIndex[state]
	if tx == nil {
		c.mu.Unlock()
		writeURLAuthCallbackPage(w, http.StatusNotFound, "Invalid or expired authentication state")
		return
	}
	// State is single-use: consume it before running the exchange so concurrent
	// callbacks or replays are rejected.
	delete(c.stateIndex, state)
	if tx.state.terminal() {
		c.mu.Unlock()
		writeURLAuthCallbackPage(w, http.StatusNotFound, "Invalid or expired authentication state")
		return
	}
	if !time.Now().Before(tx.expiresAt) {
		c.finishLocked(tx, urlAuthTxExpired, nil, ErrURLAuthExpired)
		c.mu.Unlock()
		writeURLAuthCallbackPage(w, http.StatusGone, "Authentication state expired")
		return
	}
	tx.state = urlAuthTxVerifying
	snapshot := tx.snapshot()
	c.mu.Unlock()

	grant, err := c.cfg.Complete(r.Context(), snapshot, URLAuthCallback{
		Query:  query,
		Header: r.Header.Clone(),
	})
	if err == nil {
		grant, err = validateURLAuthGrant(snapshot, grant)
	}

	c.mu.Lock()
	if err != nil {
		if !tx.state.terminal() {
			c.finishLocked(tx, urlAuthTxFailed, nil, fmt.Errorf("%w: %v", ErrURLAuthFailed, err))
		}
	} else if !tx.state.terminal() {
		c.finishLocked(tx, urlAuthTxCompleted, grant, nil)
	}
	completed := tx.state == urlAuthTxCompleted && tx.grant != nil
	expired := tx.state == urlAuthTxExpired
	c.mu.Unlock()

	switch {
	case completed:
		writeURLAuthCallbackPage(w, http.StatusOK, "Authentication complete. You may close this window.")
	case expired:
		writeURLAuthCallbackPage(w, http.StatusGone, "Authentication state expired")
	default:
		writeURLAuthCallbackPage(w, http.StatusBadGateway, "Authentication failed")
	}
}

func writeURLAuthCallbackPage(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w,
		"<!doctype html><html><head><meta charset=\"utf-8\"><title>"+message+
			"</title></head><body><p>"+message+"</p></body></html>")
}

// challenge returns the pending transaction for (session, scope, fingerprint),
// reusing an active one, or creates a new transaction and builds its auth URL
// outside the lock.
func (c *URLAuthCoordinator) challenge(
	ctx context.Context,
	sessionID string,
	requirement *URLAuthRequirement,
	fingerprint string,
) (URLAuthTransaction, error) {
	if sessionID == "" {
		return URLAuthTransaction{}, errors.New("mcp url auth requires a session ID")
	}
	if requirement == nil {
		return URLAuthTransaction{}, errors.New("mcp url auth requires a requirement")
	}
	scope := requirement.Scope
	message := requirement.Message
	if message == "" {
		message = defaultURLAuthMessage
	}
	key := urlAuthPendingKey{sessionID: sessionID, scope: scope, fingerprint: fingerprint}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return URLAuthTransaction{}, ErrURLAuthClosed
	}
	now := time.Now()
	c.pruneLocked(now)
	if existing := c.pendingIndex[key]; existing != nil {
		c.mu.Unlock()
		return c.waitURLReady(ctx, existing)
	}

	pendingForSession := 0
	for _, active := range c.pendingIndex {
		if active.tx.SessionID == sessionID {
			pendingForSession++
		}
	}
	if pendingForSession >= c.cfg.MaxPendingPerSession {
		c.mu.Unlock()
		return URLAuthTransaction{}, fmt.Errorf("%w: session has %d pending requests (limit %d)",
			ErrURLAuthPendingLimit, pendingForSession, c.cfg.MaxPendingPerSession)
	}

	elicitationID, err := randomURLAuthToken(16)
	if err != nil {
		c.mu.Unlock()
		return URLAuthTransaction{}, fmt.Errorf("%w: failed to generate elicitation ID: %v", ErrURLAuthFailed, err)
	}
	state, err := randomURLAuthToken(32)
	if err != nil {
		c.mu.Unlock()
		return URLAuthTransaction{}, fmt.Errorf("%w: failed to generate state: %v", ErrURLAuthFailed, err)
	}
	expiresAt := now.Add(c.cfg.StateTTL)
	callbackURL := ""
	if c.cfg.Complete != nil {
		callbackURL = strings.TrimRight(c.cfg.PublicBaseURL, "/") + c.cfg.CallbackPath +
			"?state=" + url.QueryEscape(state)
		if _, err := validateURLAuthURL(callbackURL, c.cfg.AllowInsecureLoopback, c.cfg.AllowedHosts); err != nil {
			c.mu.Unlock()
			return URLAuthTransaction{}, fmt.Errorf("%w: invalid callback URL: %v", ErrURLAuthFailed, err)
		}
	}

	tx := &urlAuthTx{
		tx: URLAuthTransaction{
			ElicitationID: "url-auth-" + elicitationID,
			SessionID:     sessionID,
			Scope:         scope,
			State:         state,
			CallbackURL:   callbackURL,
			Description:   message,
			Metadata:      cloneStringMap(requirement.Metadata),
			ExpiresAt:     expiresAt,
		},
		fingerprint: fingerprint,
		state:       urlAuthTxPending,
		expiresAt:   expiresAt,
		done:        make(chan struct{}),
		urlReady:    make(chan struct{}),
	}
	c.txByID[tx.tx.ElicitationID] = tx
	c.stateIndex[state] = tx
	c.pendingIndex[key] = tx
	snapshot := tx.snapshot()
	c.mu.Unlock()

	authURL, buildErr := c.cfg.BuildURL(ctx, snapshot)
	if buildErr == nil {
		var parsed *url.URL
		parsed, buildErr = validateURLAuthURL(authURL, c.cfg.AllowInsecureLoopback, c.cfg.AllowedHosts)
		if buildErr == nil && c.cfg.ValidateURL != nil {
			buildErr = c.cfg.ValidateURL(parsed)
		}
	}
	if buildErr != nil {
		wrapped := fmt.Errorf("%w: failed to build authentication URL: %v", ErrURLAuthFailed, buildErr)
		c.mu.Lock()
		if !tx.state.terminal() {
			c.finishLocked(tx, urlAuthTxFailed, nil, wrapped)
		}
		tx.readyErr = wrapped
		tx.closeReady()
		c.mu.Unlock()
		return URLAuthTransaction{}, wrapped
	}

	c.mu.Lock()
	if tx.state.terminal() {
		tx.closeReady()
		err := tx.terminalErr
		if err == nil {
			err = ErrURLAuthClosed
		}
		c.mu.Unlock()
		return URLAuthTransaction{}, err
	}
	tx.tx.URL = authURL
	tx.closeReady()
	snapshot = tx.snapshot()
	if c.cfg.Poll != nil {
		go c.pollLoop(tx)
	}
	c.mu.Unlock()
	return snapshot, nil
}

func (c *URLAuthCoordinator) waitURLReady(ctx context.Context, tx *urlAuthTx) (URLAuthTransaction, error) {
	select {
	case <-tx.urlReady:
	case <-ctx.Done():
		return URLAuthTransaction{}, ctx.Err()
	case <-c.rootCtx.Done():
		return URLAuthTransaction{}, ErrURLAuthClosed
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if tx.readyErr != nil {
		return URLAuthTransaction{}, tx.readyErr
	}
	if tx.state.terminal() {
		if tx.terminalErr != nil {
			return URLAuthTransaction{}, tx.terminalErr
		}
		return URLAuthTransaction{}, ErrURLAuthClosed
	}
	if !time.Now().Before(tx.expiresAt) {
		c.finishLocked(tx, urlAuthTxExpired, nil, ErrURLAuthExpired)
		return URLAuthTransaction{}, ErrURLAuthExpired
	}
	return tx.snapshot(), nil
}

// claimElicitation atomically marks a pending transaction as elicited so only
// one concurrent request sends the elicitation/create request.
func (c *URLAuthCoordinator) claimElicitation(elicitationID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	tx := c.txByID[elicitationID]
	if tx == nil || tx.state.terminal() || tx.state != urlAuthTxPending {
		return false
	}
	tx.state = urlAuthTxElicited
	return true
}

func (c *URLAuthCoordinator) markAwaiting(elicitationID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	tx := c.txByID[elicitationID]
	if tx == nil || tx.state.terminal() {
		return
	}
	if tx.state == urlAuthTxPending || tx.state == urlAuthTxElicited {
		tx.state = urlAuthTxAwaitingCallback
	}
}

func (c *URLAuthCoordinator) abort(tx URLAuthTransaction, state urlAuthTxState, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	active := c.txByID[tx.ElicitationID]
	if active == nil || active.state.terminal() {
		return
	}
	c.finishLocked(active, state, nil, err)
}

// claimCompletion reports whether the completion notification for the
// transaction has not been attempted yet.
func (c *URLAuthCoordinator) claimCompletion(elicitationID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	tx := c.txByID[elicitationID]
	if tx == nil || tx.completionClaimed {
		return false
	}
	tx.completionClaimed = true
	return true
}

// await waits for the transaction to reach a terminal state or for ctx, the
// coordinator close or WaitTimeout to fire. A completion that happened before
// await is observed immediately because terminal transactions stay addressable
// until their TTL expires.
func (c *URLAuthCoordinator) await(ctx context.Context, tx URLAuthTransaction) (*URLAuthGrant, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrURLAuthClosed
	}
	active := c.txByID[tx.ElicitationID]
	if active == nil {
		c.mu.Unlock()
		if grant, _, ok := c.grantFor(tx.SessionID, tx.Scope); ok {
			return grant, nil
		}
		return nil, ErrURLAuthExpired
	}
	if active.state.terminal() {
		grant, err := active.grant, active.terminalErr
		c.mu.Unlock()
		return grant, err
	}

	waitDur := c.cfg.WaitTimeout
	reason := ErrURLAuthTimeout
	if remaining := time.Until(active.expiresAt); remaining <= waitDur {
		waitDur = remaining
		reason = ErrURLAuthExpired
	}
	if waitDur <= 0 {
		c.finishLocked(active, urlAuthTxExpired, nil, reason)
		grant, err := active.grant, active.terminalErr
		c.mu.Unlock()
		return grant, err
	}
	c.mu.Unlock()

	timer := time.NewTimer(waitDur)
	defer timer.Stop()
	var waitErr error
	select {
	case <-active.done:
	case <-ctx.Done():
		waitErr = fmt.Errorf("%w: %v", ErrURLAuthCancelled, ctx.Err())
	case <-c.rootCtx.Done():
		waitErr = ErrURLAuthClosed
	case <-timer.C:
		waitErr = reason
	}

	if waitErr != nil {
		c.mu.Lock()
		if !active.state.terminal() {
			state := urlAuthTxExpired
			switch {
			case errors.Is(waitErr, ErrURLAuthCancelled):
				state = urlAuthTxCancelled
			case errors.Is(waitErr, ErrURLAuthClosed):
				state = urlAuthTxFailed
			}
			c.finishLocked(active, state, nil, waitErr)
		}
		grant, err := active.grant, active.terminalErr
		c.mu.Unlock()
		return grant, err
	}

	c.mu.Lock()
	grant, err := active.grant, active.terminalErr
	c.mu.Unlock()
	return grant, err
}

// grantFor returns a cached grant for (sessionID, scope) if it is still valid.
func (c *URLAuthCoordinator) grantFor(sessionID, scope string) (*URLAuthGrant, string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, "", false
	}
	now := time.Now()
	c.pruneLocked(now)
	key := urlAuthGrantKey{sessionID: sessionID, scope: scope}
	entry, ok := c.grants[key]
	if !ok || entry.grant == nil {
		return nil, "", false
	}
	if !entry.grant.ExpiresAt.IsZero() && !now.Before(entry.grant.ExpiresAt) {
		delete(c.grants, key)
		return nil, "", false
	}
	return entry.grant, entry.elicitationID, true
}

func (c *URLAuthCoordinator) pollLoop(tx *urlAuthTx) {
	ticker := time.NewTicker(c.cfg.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-tx.done:
			return
		case <-c.rootCtx.Done():
			return
		case <-ticker.C:
		}

		c.mu.Lock()
		if tx.state.terminal() {
			c.mu.Unlock()
			return
		}
		snapshot := tx.snapshot()
		c.mu.Unlock()

		grant, completed, err := c.cfg.Poll(c.rootCtx, snapshot)
		if err != nil {
			c.failTransaction(tx, fmt.Errorf("%w: %v", ErrURLAuthFailed, err))
			return
		}
		if !completed {
			continue
		}
		if grant == nil {
			c.failTransaction(tx, fmt.Errorf("%w: poll completed without a grant", ErrURLAuthFailed))
			return
		}
		validated, verifyErr := validateURLAuthGrant(snapshot, grant)
		if verifyErr != nil {
			c.failTransaction(tx, fmt.Errorf("%w: %v", ErrURLAuthFailed, verifyErr))
			return
		}
		c.mu.Lock()
		if !tx.state.terminal() {
			c.finishLocked(tx, urlAuthTxCompleted, validated, nil)
		}
		c.mu.Unlock()
		return
	}
}

func (c *URLAuthCoordinator) failTransaction(tx *urlAuthTx, err error) {
	c.mu.Lock()
	if !tx.state.terminal() {
		c.finishLocked(tx, urlAuthTxFailed, nil, err)
	}
	c.mu.Unlock()
}

// finishLocked performs the single terminal transition and wakes every waiter.
// Callers must hold c.mu.
func (c *URLAuthCoordinator) finishLocked(tx *urlAuthTx, state urlAuthTxState, grant *URLAuthGrant, err error) {
	if tx.state.terminal() {
		return
	}
	tx.state = state
	tx.grant = grant
	tx.terminalErr = err
	if state == urlAuthTxCompleted && grant != nil {
		c.grants[urlAuthGrantKey{sessionID: tx.tx.SessionID, scope: tx.tx.Scope}] = urlAuthGrantEntry{
			grant:         grant,
			elicitationID: tx.tx.ElicitationID,
		}
	}
	if active := c.stateIndex[tx.tx.State]; active == tx {
		delete(c.stateIndex, tx.tx.State)
	}
	key := urlAuthPendingKey{
		sessionID:   tx.tx.SessionID,
		scope:       tx.tx.Scope,
		fingerprint: tx.fingerprint,
	}
	if active := c.pendingIndex[key]; active == tx {
		delete(c.pendingIndex, key)
	}
	tx.closeReady()
	close(tx.done)
}

func (c *URLAuthCoordinator) pruneLocked(now time.Time) {
	for id, tx := range c.txByID {
		if tx.state.terminal() {
			if !now.Before(tx.expiresAt) {
				delete(c.txByID, id)
			}
			continue
		}
		if !now.Before(tx.expiresAt) {
			c.finishLocked(tx, urlAuthTxExpired, nil, ErrURLAuthExpired)
		}
	}
	for key, entry := range c.grants {
		if entry.grant != nil && !entry.grant.ExpiresAt.IsZero() && !now.Before(entry.grant.ExpiresAt) {
			delete(c.grants, key)
		}
	}
}

func randomURLAuthToken(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}
