package server

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ClessLi/component-base/pkg/core"
	"github.com/ClessLi/component-base/pkg/errors"
	mcpcontrolv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/control/v1"
	mcpregisterv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/method_register/v1"
	logV1 "github.com/ClessLi/component-base/pkg/log/v1"
	"github.com/marmotedu/component-base/pkg/version"
	"github.com/marmotedu/iam/pkg/shutdown/shutdownmanagers/posixsignal"

	"github.com/gin-gonic/gin"
	"github.com/marmotedu/iam/pkg/shutdown"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	ginprometheus "github.com/zsais/go-gin-prometheus"
	"golang.org/x/sync/errgroup"
)

// defaultMCPHealthCheckPath is the side-route path used for health checks.
// MCP protocol-level ping requires an initialized session, so the generic
// server reuses the HTTP-style healthz side route on the same engine.
const defaultMCPHealthCheckPath = "/healthz"

// MCPServingInfo holds configuration for MCP serving.
type MCPServingInfo struct {
	// MCPPath is the Streamable HTTP endpoint path (single endpoint for
	// POST/GET/DELETE as defined by the MCP Streamable HTTP transport).
	MCPPath string

	// SessionIdleTimeoutM is the session keepalive interval in minutes.
	// It maps to the SDK ServerOptions.KeepAlive: the server pings each
	// session at this interval and closes sessions whose peer fails to
	// respond. Zero disables keepalive checks.
	SessionIdleTimeoutM int

	// Instructions is the optional guidance text carried by the initialize
	// response. Empty keeps the SDK default (no instructions).
	Instructions string

	// ProtocolVersions narrows the accepted initialize protocol versions. The
	// SDK owns the negotiation table, so the set can only reject versions
	// outside it, never add new ones. Empty accepts every SDK-supported
	// version.
	ProtocolVersions []string

	// StreamableHTTPOptions carries optional SDK Streamable HTTP handler
	// options. Nil keeps the SDK defaults, which leave the DNS rebinding
	// (localhost) protection and the cross-origin protection (Origin and
	// Content-Type checks) enabled. A non-nil value with zero-valued
	// protection fields keeps those protections enabled as well; callers must
	// set DisableLocalhostProtection explicitly to opt out. Runtime hooks
	// (Logger, EventStore, CrossOriginProtection) can be set here in code and
	// are preserved when MCPServingOptions.ApplyTo merges scalar settings.
	StreamableHTTPOptions *mcp.StreamableHTTPOptions
}

// NewMCPServingInfo returns a MCPServingInfo with default values.
func NewMCPServingInfo() *MCPServingInfo {
	return &MCPServingInfo{
		MCPPath:             "/mcp",
		SessionIdleTimeoutM: 1,
	}
}

// HTTPTimeouts bounds the net/http server timeouts. Zero fields keep the
// net/http defaults, so an unset HTTPTimeouts preserves the legacy behavior.
type HTTPTimeouts struct {
	// Read is the maximum duration for reading the entire request, including
	// the body. Zero means no timeout.
	Read time.Duration

	// Write is the maximum duration before timing out writes of the response.
	// Zero means no timeout.
	Write time.Duration

	// Idle is the maximum amount of time to wait for the next request when
	// keep-alives are enabled. Zero uses the ReadTimeout value.
	Idle time.Duration

	// ReadHeader is the maximum duration for reading request headers. Zero
	// uses the ReadTimeout value.
	ReadHeader time.Duration
}

// ExtraRouteRegistrar registers business side routes (e.g. stats or admin
// endpoints) on the same gin engine as the MCP entry. Registrars run after the
// framework-owned routes; duplicate paths remain a business registration
// responsibility because gin panics on conflicting routes.
type ExtraRouteRegistrar interface {
	Register(router *gin.Engine) error
}

// MCPImplementationInfo identifies the MCP server implementation in the
// initialize response (serverInfo).
type MCPImplementationInfo struct {
	Name    string
	Version string
}

// MCPServerConfig is a structure used to configure a GenericMCPServer.
// Its members are sorted roughly in order of importance for composers.
// The endpoint/transport type parameters are carried here so that the config
// chain can fluently build the server via CompletedMCPServerConfig.NewMCPServer.
type MCPServerConfig[Txp, Ep, Svc, Store any] struct {
	SecureServing   *SecureServingInfo
	InsecureServing *InsecureServingInfo
	MCPServing      *MCPServingInfo
	ServerInfo      MCPImplementationInfo
	Middlewares     []string
	Healthz         bool
	EnableProfiling bool
	EnableMetrics   bool
	PingTimeout     time.Duration
	ShutdownTimeout time.Duration

	// RequestCtxEnrichers enrich the per-tools/call context, in order, before
	// the five-layer pipeline runs. Empty keeps the legacy behavior.
	RequestCtxEnrichers []mcpcontrolv1.RequestCtxEnricher

	// ToolErrorEncoder renders tool pipeline errors into CallToolResult frames.
	// Nil keeps the SDK built-in error frame (current behavior).
	ToolErrorEncoder mcpcontrolv1.ToolErrorEncoder

	// ResultMetaEnhancers append cross-cutting _meta keys to successful tool
	// results, in order. Empty keeps the legacy behavior.
	ResultMetaEnhancers []mcpcontrolv1.ResultMetaEnhancer

	// URLAuth configures URL mode elicitation secondary authentication for
	// tools/call. Nil disables the feature and keeps the legacy routes,
	// middleware and lifecycle unchanged.
	URLAuth *mcpcontrolv1.URLAuthConfig

	// MethodFilters prune declared methods before registration. Empty keeps
	// every declared method.
	MethodFilters []mcpregisterv1.MethodFilter

	// ExtraRoutes registers business side routes (stats, admin, ...) on the
	// same gin engine as the MCP entry, after the framework-owned routes.
	ExtraRoutes []ExtraRouteRegistrar

	// HTTPTimeouts bounds the HTTP server timeouts. Zero fields keep the
	// net/http defaults (current behavior).
	HTTPTimeouts HTTPTimeouts

	// ReceiveMiddlewares are business SDK receiving middlewares. They execute
	// in registration order and wrap the framework control-flow middleware,
	// so authentication can short-circuit before context enrichment.
	ReceiveMiddlewares []mcp.Middleware
}

// NewMCPServerConfig returns a MCPServerConfig struct with the default values.
func NewMCPServerConfig[Txp, Ep, Svc, Store any]() *MCPServerConfig[Txp, Ep, Svc, Store] {
	return &MCPServerConfig[Txp, Ep, Svc, Store]{
		Healthz:         true,
		Middlewares:     []string{},
		EnableProfiling: true,
		EnableMetrics:   true,
		PingTimeout:     30 * time.Second,
		ShutdownTimeout: 30 * time.Second,
	}
}

// Complete fills in any fields not set that are required to have valid data and can be derived
// from other fields. If you're going to `ApplyOptions`, do that first. It's mutating the receiver.
func (c *MCPServerConfig[Txp, Ep, Svc, Store]) Complete() CompletedMCPServerConfig[Txp, Ep, Svc, Store] {
	if c.MCPServing == nil {
		c.MCPServing = NewMCPServingInfo()
	}
	if c.MCPServing.MCPPath == "" {
		c.MCPServing.MCPPath = NewMCPServingInfo().MCPPath
	}
	if c.ServerInfo.Name == "" {
		c.ServerInfo.Name = "mcp-server"
	}
	if c.ServerInfo.Version == "" {
		c.ServerInfo.Version = "v0.0.0"
	}
	if c.PingTimeout == 0 {
		c.PingTimeout = 30 * time.Second
	}
	if c.ShutdownTimeout == 0 {
		c.ShutdownTimeout = 30 * time.Second
	}
	if c.URLAuth != nil {
		if c.URLAuth.Mode == "" {
			c.URLAuth.Mode = mcpcontrolv1.URLAuthModeAuto
		}
		if c.URLAuth.CallbackPath == "" {
			c.URLAuth.CallbackPath = strings.TrimRight(c.MCPServing.MCPPath, "/") + "/auth/callback"
		}
		if c.URLAuth.WaitTimeout == 0 {
			c.URLAuth.WaitTimeout = mcpcontrolv1.DefaultURLAuthWaitTimeout
		}
		if c.URLAuth.PollInterval == 0 {
			c.URLAuth.PollInterval = mcpcontrolv1.DefaultURLAuthPollInterval
		}
		if c.URLAuth.StateTTL == 0 {
			c.URLAuth.StateTTL = mcpcontrolv1.DefaultURLAuthStateTTL
		}
		if c.URLAuth.MaxAttempts == 0 {
			c.URLAuth.MaxAttempts = mcpcontrolv1.DefaultURLAuthMaxAttempts
		}
		if c.URLAuth.MaxPendingPerSession == 0 {
			c.URLAuth.MaxPendingPerSession = mcpcontrolv1.DefaultURLAuthMaxPendingPerSess
		}
	}
	return CompletedMCPServerConfig[Txp, Ep, Svc, Store]{MCPServerConfig: c}
}

// CompletedMCPServerConfig is the completed configuration for GenericMCPServer.
type CompletedMCPServerConfig[Txp, Ep, Svc, Store any] struct {
	*MCPServerConfig[Txp, Ep, Svc, Store]
}

// GenericMCPServer contains state for a generic MCP server.
// It serves MCP over the Streamable HTTP transport; the official MCP Go SDK
// owns the JSON-RPC handling, handshake and sessions, while this server owns
// the lifecycle (state machine, health check, graceful shutdown).
type GenericMCPServer[Txp, Ep, Svc, Store any] struct {
	// middlewareNames is the list of middleware names to install.
	middlewareNames []string

	// controlConfig carries the control-flow extensions (context enrichment,
	// tool error encoding, _meta enhancement, protocol version guard). Nil when
	// no extension is configured.
	controlConfig *mcpcontrolv1.Config

	// methodFilters prune declared methods before registration.
	methodFilters []mcpregisterv1.MethodFilter

	// instructions is the initialize response guidance text.
	instructions string

	// receiveMiddlewares are business SDK receiving middlewares, outermost first.
	receiveMiddlewares []mcp.Middleware

	// extraRoutes registers business side routes on the gin engine.
	extraRoutes []ExtraRouteRegistrar

	// httpTimeouts bounds the HTTP server timeouts.
	httpTimeouts HTTPTimeouts

	// streamableHTTPOpts configures the SDK Streamable HTTP handler. Nil
	// keeps the SDK defaults, which leave DNS rebinding protection and
	// cross-origin protection enabled.
	streamableHTTPOpts *mcp.StreamableHTTPOptions

	// SecureServingInfo holds configuration of the TLS server.
	SecureServingInfo *SecureServingInfo

	// InsecureServingInfo holds configuration of the insecure http server.
	InsecureServingInfo *InsecureServingInfo

	// MCPPath is the Streamable HTTP endpoint path.
	MCPPath string

	// SessionIdleTimeout is the session keepalive interval (SDK KeepAlive).
	SessionIdleTimeout time.Duration

	// ServerInfo identifies the implementation in the initialize response.
	ServerInfo MCPImplementationInfo

	// PingTimeout is the timeout duration for health check pings.
	PingTimeout time.Duration

	// ShutdownTimeout is the timeout used for server shutdown.
	ShutdownTimeout time.Duration

	// healthz indicates whether the healthz side route is enabled.
	healthz bool

	// enableMetrics indicates whether the metrics endpoint is enabled.
	enableMetrics bool

	// prometheus is the metrics collector, created once at construction:
	// re-creating it per run cycle would hit AlreadyRegisteredError and
	// silently detach the counters from the global registry.
	prometheus *ginprometheus.Prometheus

	// enableProfiling indicates whether the profiling endpoint is enabled.
	enableProfiling bool

	// mu protects server references and the router from concurrent access.
	mu sync.Mutex

	// Router is the gin engine, rebuilt for each run cycle.
	Router *gin.Engine

	// mcpServer is the SDK MCP server, rebuilt for each run cycle.
	mcpServer *mcp.Server

	// urlauthCoordinator owns URL authentication transactions and callback
	// routes for the current run cycle. Nil when URLAuth is not configured.
	urlauthCoordinator *mcpcontrolv1.URLAuthCoordinator

	// insecureServer is the insecure http server.
	insecureServer *http.Server

	// secureServer is the secure https server.
	secureServer *http.Server

	// methodRegisters holds the MCP method register map built by biz hooks.
	methodRegisters map[string]mcpregisterv1.MethodRegister

	// bizHooks provides lifecycle hooks for installation.
	bizHooks MCPServerBizHooks[Txp, Ep, Svc, Store]

	// svcPtr holds the initialized service factory instance.
	svcPtr *Svc

	// gs manages graceful shutdown.
	gs *shutdown.GracefulShutdown

	// parentCtx is the parent context passed from the caller.
	parentCtx context.Context
	// ctx is the internal context used for the server lifecycle.
	ctx context.Context
	// cancel is the function to cancel the internal server context.
	cancel context.CancelFunc

	// state tracks the server lifecycle state using atomic operations.
	state atomic.Int32

	// shutdownBeforeRun indicates if Close() was called before Run().
	// When true, Run() should be rejected to prevent starting after shutdown signal.
	shutdownBeforeRun atomic.Bool
}

// PreparedGenericMCPServer is the interface for a prepared server ready to run.
type PreparedGenericMCPServer interface {
	Run() error
	Close() error
}

type preparedGenericMCPServer[Txp, Ep, Svc, Store any] struct {
	*GenericMCPServer[Txp, Ep, Svc, Store]
}

// initMiddlewares installs custom middlewares in configured order.
func (s *GenericMCPServer[Txp, Ep, Svc, Store]) initMiddlewares() error {
	if s.svcPtr == nil {
		return errors.New("service pointer not initialized, initBiz must be called first")
	}

	// Get custom middleware registry
	mws, err := s.bizHooks.RegisteredMiddlewares()
	if err != nil {
		return errors.Wrap(err, "failed to get middleware registry")
	}

	// Install custom middlewares in configured order
	for _, name := range s.middlewareNames {
		mw, exists := mws[name]
		if !exists {
			return errors.Errorf("middleware not found: %s", name)
		}

		*s.svcPtr = mw(*s.svcPtr)
		logV1.Infof("Middleware installed: %s", name)
	}

	return nil
}

// initBiz initializes store, service, middlewares, endpoints, transport, and method registers.
func (s *GenericMCPServer[Txp, Ep, Svc, Store]) initBiz() error {
	// Defer cleanup to handle partial initialization failures.
	// Only triggers if installed remains false (i.e., an error occurred).
	installed := false
	defer func() {
		if !installed {
			s.cleanupBiz()
		}
	}()

	// Initialize storage layer
	logV1.Debug("Initializing store layer")
	store, err := s.bizHooks.InitStore()
	if err != nil {
		return errors.Wrap(err, "failed to initialize store")
	}
	logV1.Debug("Store layer initialized")

	// Initialize service layer
	logV1.Debug("Initializing service layer")
	svc, err := s.bizHooks.InitService(store)
	if err != nil {
		return errors.Wrap(err, "failed to initialize service")
	}
	s.svcPtr = &svc
	logV1.Debug("Service layer initialized")

	// Install middlewares
	logV1.Debug("Installing middlewares")
	if err := s.initMiddlewares(); err != nil {
		return errors.Wrap(err, "failed to install middlewares")
	}
	logV1.Debug("Middlewares installed")

	// Initialize endpoint layer
	logV1.Debug("Initializing endpoint layer")
	eps, err := s.bizHooks.InitEndpoints(*s.svcPtr)
	if err != nil {
		return errors.Wrap(err, "failed to initialize endpoints")
	}
	logV1.Debug("Endpoint layer initialized")

	// Initialize transport layer
	logV1.Debug("Initializing transport layer")
	txp, err := s.bizHooks.InitTransport(eps)
	if err != nil {
		return errors.Wrap(err, "failed to initialize transport")
	}
	logV1.Debug("Transport layer initialized")

	// Build MCP method registers (counterpart of HTTP InitController and
	// gRPC ServiceRegistrations). Biz hooks only declare what to register;
	// the framework owns the registration control flow (declarative filters
	// then duplicate detection), and the SDK derives capability advertisement
	// from the mounted method set.
	logV1.Debug("Initializing method registers")
	registrations, err := s.bizHooks.MethodRegistrations(txp)
	if err != nil {
		return errors.Wrap(err, "failed to build method registrations")
	}
	registrations = mcpregisterv1.ApplyFilters(registrations, s.methodFilters...)
	s.methodRegisters = mcpregisterv1.GenerateMethodRegisters(registrations...)
	logV1.Debug("Method registers initialized")

	installed = true
	return nil
}

// initLifecycle initializes and starts the graceful shutdown manager.
// It registers Close() as the unified shutdown callback and starts listening for system signals.
func (s *GenericMCPServer[Txp, Ep, Svc, Store]) initLifecycle() error {
	s.gs.AddShutdownCallback(shutdown.ShutdownFunc(func(shutdownManager string) error {
		logV1.Infof("Shutdown triggered by manager [%s], initiating graceful shutdown", shutdownManager)
		if err := s.Close(); err != nil {
			logV1.Errorf("Failed to close generic MCP server: %+v", err)
			return err
		}
		return nil
	}))
	logV1.Debug("Shutdown callback registered")

	if err := s.gs.Start(); err != nil {
		logV1.Errorf("Failed to start shutdown manager: %+v", err)
		return err
	}
	logV1.Debug("Shutdown manager started")

	return nil
}

// cleanupBiz cleans up all resources initialized during initBiz.
// Safe to call multiple times (idempotent via Shutdown implementation).
func (s *GenericMCPServer[Txp, Ep, Svc, Store]) cleanupBiz() error {
	if s.bizHooks != nil {
		if err := s.bizHooks.Shutdown(); err != nil {
			logV1.Errorf("Failed to cleanup business resources: %+v", err)
			return err
		}
	}
	return nil
}

// cleanupRunState cleans up resources initialized during run.
// It cancels the internal context, closes MCP sessions, stops servers, and
// shuts down business resources. Called in defer on failure paths.
func (s *GenericMCPServer[Txp, Ep, Svc, Store]) cleanupRunState() {
	if s.cancel != nil {
		s.cancel()
	}
	// Wake URL authentication waiters before closing sessions and stopping
	// HTTP servers (mirror close()).
	s.shutdownURLAuthCoordinator()
	// Close SDK sessions first so standing SSE streams terminate and
	// http.Server.Shutdown does not block until the timeout (mirror close()).
	s.closeMCPSessions()
	s.stopHTTPServers()
	_ = s.cleanupBiz()
}

// buildMCPControlConfig assembles the control-flow extension config. It returns
// nil when no extension is configured, so the receiving middleware is not
// mounted and the legacy behavior is preserved byte-for-byte.
func buildMCPControlConfig[Txp, Ep, Svc, Store any](c *MCPServerConfig[Txp, Ep, Svc, Store]) *mcpcontrolv1.Config {
	config := &mcpcontrolv1.Config{
		RequestCtxEnrichers: c.RequestCtxEnrichers,
		ToolErrorEncoder:    c.ToolErrorEncoder,
		ResultMetaEnhancers: c.ResultMetaEnhancers,
		ProtocolVersions:    c.MCPServing.ProtocolVersions,
		URLAuth:             c.URLAuth,
	}
	if config.Empty() {
		return nil
	}
	return config
}

// NewMCPServer returns a new GenericMCPServer instance from the given config.
func (c CompletedMCPServerConfig[Txp, Ep, Svc, Store]) NewMCPServer(ctx context.Context, bizHooks MCPServerBizHooks[Txp, Ep, Svc, Store]) *GenericMCPServer[Txp, Ep, Svc, Store] {
	if bizHooks == nil {
		logV1.Panicf("bizHooks must not be nil")
	}
	if ctx == nil {
		logV1.Panicf("ctx must not be nil")
	}

	// Initialize graceful shutdown manager
	gs := shutdown.New()
	gs.AddShutdownManager(posixsignal.NewPosixSignalManager())

	// Copy the SDK Streamable HTTP options so later mutations by the caller
	// do not race with handler construction across run cycles. Nil keeps the
	// SDK defaults (localhost and cross-origin protections enabled).
	var streamableHTTPOpts *mcp.StreamableHTTPOptions
	if c.MCPServing.StreamableHTTPOptions != nil {
		copied := *c.MCPServing.StreamableHTTPOptions
		streamableHTTPOpts = &copied
	}

	s := &GenericMCPServer[Txp, Ep, Svc, Store]{
		SecureServingInfo:   c.SecureServing,
		InsecureServingInfo: c.InsecureServing,
		MCPPath:             c.MCPServing.MCPPath,
		SessionIdleTimeout:  time.Duration(c.MCPServing.SessionIdleTimeoutM) * time.Minute,
		ServerInfo:          c.ServerInfo,
		PingTimeout:         c.PingTimeout,
		ShutdownTimeout:     c.ShutdownTimeout,
		healthz:             c.Healthz,
		enableMetrics:       c.EnableMetrics,
		enableProfiling:     c.EnableProfiling,
		middlewareNames:     c.Middlewares,
		controlConfig:       buildMCPControlConfig(c.MCPServerConfig),
		methodFilters:       c.MethodFilters,
		instructions:        c.MCPServing.Instructions,
		receiveMiddlewares:  c.ReceiveMiddlewares,
		extraRoutes:         c.ExtraRoutes,
		httpTimeouts:        c.HTTPTimeouts,
		streamableHTTPOpts:  streamableHTTPOpts,
		bizHooks:            bizHooks,
		gs:                  gs,
		parentCtx:           ctx,
	}
	s.state.Store(ServerStateCreated)

	if c.EnableMetrics {
		s.prometheus = ginprometheus.NewPrometheus("gin")
	}

	return s
}

// PrepareRun prepares the server for running by installing services and registering shutdown callbacks.
func (s *GenericMCPServer[Txp, Ep, Svc, Store]) PrepareRun() PreparedGenericMCPServer {
	logV1.Info("Preparing generic MCP server")

	if s.SecureServingInfo == nil && s.InsecureServingInfo == nil {
		logV1.Panicf("no serving information is available for setup")
	}

	// Install all services
	if err := s.initBiz(); err != nil {
		logV1.Panicf("Failed to install services: %+v", err)
	}

	// Initialize and start shutdown manager
	if err := s.initLifecycle(); err != nil {
		logV1.Panicf("Failed to initialize lifecycle: %+v", err)
	}

	logV1.Info("Generic MCP server prepared")
	return &preparedGenericMCPServer[Txp, Ep, Svc, Store]{s}
}

// Run starts the MCP server. The shutdown manager is already started in PrepareRun.
func (p *preparedGenericMCPServer[Txp, Ep, Svc, Store]) Run() error {
	logV1.Debug("Starting prepared generic MCP server")

	// Reject if shutdown signal was received before Run() was called.
	// This prevents starting the server after resources have been cleaned up.
	if p.shutdownBeforeRun.Load() {
		return errors.New("server shutdown was requested before Run(), cannot start")
	}

	// Check state: created or stopped to running
	currentState := p.state.Load()
	if currentState != ServerStateCreated && currentState != ServerStateStopped {
		return errors.Errorf("server cannot run in current state: %d", currentState)
	}

	// Check if parent context is still valid before creating a new child context
	if p.parentCtx.Err() != nil {
		return errors.Wrapf(p.parentCtx.Err(), "parent context is no longer valid")
	}

	// Rebuild context for each run cycle to ensure a fresh, uncancelled context
	p.ctx, p.cancel = context.WithCancel(p.parentCtx)

	logV1.Debugf("Server state transition: %d -> Running", currentState)
	p.state.Store(ServerStateRunning)

	return p.GenericMCPServer.run()
}

// run spawns the HTTP servers carrying the MCP Streamable HTTP endpoint.
// It only returns when the port cannot be listened on initially, the health
// check fails, or the servers exit.
func (s *GenericMCPServer[Txp, Ep, Svc, Store]) run() error {
	var eg errgroup.Group

	// Defer cleanup to handle startup failure or server exit with error.
	// Only triggers if cleanupNeeded remains true (i.e., an error occurred).
	cleanupNeeded := true
	defer func() {
		if cleanupNeeded {
			s.cleanupRunState()
		}
	}()

	// Call startup hook
	if err := s.bizHooks.Startup(); err != nil {
		s.transitionToStopped("startup failure")
		return errors.Wrap(err, "failed to startup business resources")
	}

	// Build fresh router and MCP server for this run cycle
	if err := s.buildServers(); err != nil {
		s.transitionToStopped("build servers failure")
		return errors.Wrap(err, "failed to build MCP servers")
	}

	// Register business methods onto the fresh MCP server
	s.registerMethods()

	// Start insecure server if configured
	if s.InsecureServingInfo != nil {
		// Ping requires the healthz side route; skip it when healthz is
		// disabled (mirrors the grpc.go gating).
		var pingFunc func(ctx context.Context) error
		if s.healthz {
			pingFunc = s.ping
		}
		if err := s.startHTTPServer(
			&eg,
			s.InsecureServingInfo.Address(),
			false,
			"",
			"",
			pingFunc,
			"Insecure",
			func(server *http.Server) { s.insecureServer = server },
			func() *http.Server { return s.insecureServer },
		); err != nil {
			s.transitionToStopped("insecure server startup failure")
			return err
		}
	} else {
		logV1.Info("Pass start insecure MCP server")
	}

	// Start secure server if configured
	if s.SecureServingInfo != nil {
		if err := s.startHTTPServer(
			&eg,
			s.SecureServingInfo.Address(),
			true,
			s.SecureServingInfo.CertKey.CertFile,
			s.SecureServingInfo.CertKey.KeyFile,
			nil, // TODO: Implement pingSecure for HTTPS health check
			"Secure",
			func(server *http.Server) { s.secureServer = server },
			func() *http.Server { return s.secureServer },
		); err != nil {
			s.transitionToStopped("secure server startup failure")
			return err
		}
	} else {
		logV1.Info("Pass start secure MCP server")
	}

	if err := eg.Wait(); err != nil {
		s.transitionToStopped("error")
		return errors.Wrap(err, "server exited with error")
	}

	s.transitionToStopped("normal exit")

	// Normal exit, no cleanup needed (resources are cleaned up by Close)
	cleanupNeeded = false
	return nil
}

// buildServers creates a fresh gin engine and SDK MCP server for each run cycle.
// The Streamable HTTP handler resolves the current MCP server under lock so
// that rebuilding across run cycles is safe.
func (s *GenericMCPServer[Txp, Ep, Svc, Store]) buildServers() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Close any coordinator left from a previous run cycle before building a
	// fresh one.
	if oldCoordinator := s.urlauthCoordinator; oldCoordinator != nil {
		s.urlauthCoordinator = nil
		oldCoordinator.Close()
	}

	var coordinator *mcpcontrolv1.URLAuthCoordinator
	var callbackPath string
	if s.controlConfig != nil && s.controlConfig.URLAuth != nil {
		var err error
		coordinator, err = mcpcontrolv1.NewURLAuthCoordinator(s.controlConfig.URLAuth)
		if err != nil {
			return errors.Wrap(err, "failed to initialize MCP URL auth coordinator")
		}
		coordConfig := coordinator.Config()
		callbackPath = coordConfig.CallbackPath
		if callbackPath == s.MCPPath {
			coordinator.Close()
			return errors.Errorf("MCP URL auth callback path %q must differ from the MCP endpoint path", callbackPath)
		}
		if s.httpTimeouts.Write > 0 && coordConfig.WaitTimeout > 0 &&
			s.httpTimeouts.Write < coordConfig.WaitTimeout &&
			coordConfig.Mode != mcpcontrolv1.URLAuthModeErrorRetry {
			coordinator.Close()
			return errors.Errorf(
				"MCP URL auth wait timeout %s exceeds HTTP write timeout %s; use error-retry mode or raise the write timeout",
				coordConfig.WaitTimeout, s.httpTimeouts.Write)
		}
	}

	router := gin.New()
	router.Use(gin.Recovery())

	// Install metrics handler (the collector is created once in NewMCPServer;
	// Use only mounts the middleware and the /metrics route on this router).
	if s.enableMetrics {
		logV1.Debug("Installing metrics handler")
		s.prometheus.Use(router)
		logV1.Debug("Metrics handler installed")
	}

	// Install healthz side route (MCP protocol-level ping needs a session,
	// so health checking reuses the HTTP-style side route).
	if s.healthz {
		logV1.Debug("Installing healthz handler")
		router.GET(defaultMCPHealthCheckPath, func(c *gin.Context) {
			core.WriteResponse(c, nil, map[string]string{"status": "ok"})
		})
	}

	// Install profiling handler
	if s.enableProfiling {
		// TODO: Add profiling handlers (pprof, trace, etc.)
		logV1.Debug("Profiling handlers not yet implemented")
	}

	// Install version handler
	router.GET("/version", func(c *gin.Context) {
		core.WriteResponse(c, nil, version.Get())
	})

	s.mcpServer = mcp.NewServer(
		&mcp.Implementation{Name: s.ServerInfo.Name, Version: s.ServerInfo.Version},
		&mcp.ServerOptions{
			KeepAlive:    s.SessionIdleTimeout,
			Instructions: s.instructions,
		},
	)

	// Install the framework control-flow middleware first (innermost), then the
	// business receiving middlewares (outermost, in registration order). Business
	// middlewares can thereby authenticate before context enrichment and observe
	// the final (encoded/enhanced) result, while the control-flow middleware
	// still wraps the tool handler that reports errors via EncodeToolError.
	if s.controlConfig != nil {
		var middlewareOpts []mcpcontrolv1.MiddlewareOption
		if coordinator != nil {
			middlewareOpts = append(middlewareOpts, mcpcontrolv1.WithURLAuthCoordinator(coordinator))
		}
		s.mcpServer.AddReceivingMiddleware(mcpcontrolv1.NewReceivingMiddleware(s.controlConfig, middlewareOpts...))
	}
	if len(s.receiveMiddlewares) > 0 {
		s.mcpServer.AddReceivingMiddleware(s.receiveMiddlewares...)
	}

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.mcpServer
	}, s.streamableHTTPOpts)
	router.Any(s.MCPPath, gin.WrapH(handler))

	if coordinator != nil {
		router.Any(callbackPath, gin.WrapH(coordinator.CallbackHandler()))
	}

	// Install business side routes after the framework-owned routes. The MCP
	// entry keeps its fixed path prefix; duplicate paths remain a business
	// registration responsibility (gin panics on conflicting routes).
	for _, route := range s.extraRoutes {
		if route == nil {
			continue
		}
		if err := route.Register(router); err != nil {
			if coordinator != nil {
				coordinator.Close()
			}
			return errors.Wrap(err, "failed to register extra route")
		}
	}

	s.urlauthCoordinator = coordinator
	s.Router = router
	return nil
}

// registerMethods mounts the business methods onto the current MCP server.
// Capability advertisement is derived by the SDK from the mounted method set.
func (s *GenericMCPServer[Txp, Ep, Svc, Store]) registerMethods() {
	s.mu.Lock()
	defer s.mu.Unlock()

	for name, register := range s.methodRegisters {
		if register == nil {
			logV1.Warnf("Method register is nil: %s", name)
			continue
		}
		logV1.Debugf("Register method `%s` for MCP server...", name)
		register(s.mcpServer)
	}
}

// startHTTPServer starts an HTTP or HTTPS server with proper lifecycle management.
// It handles old server cleanup, new server creation, goroutine startup, and health check.
func (s *GenericMCPServer[Txp, Ep, Svc, Store]) startHTTPServer(
	eg *errgroup.Group,
	address string,
	isSecure bool,
	certFile, keyFile string,
	pingFunc func(ctx context.Context) error,
	pingName string,
	setServer func(server *http.Server),
	getOldServer func() *http.Server,
) error {
	serverType := "insecure HTTP"
	if isSecure {
		serverType = "secure HTTPS"
	}
	logV1.Infof("Starting %s server on %s", serverType, address)

	// Save and clear old server reference under lock
	s.mu.Lock()
	oldServer := getOldServer()
	setServer(nil)
	s.mu.Unlock()

	// Shutdown previous server outside the lock to avoid blocking concurrent access
	if oldServer != nil {
		logV1.Warnf("Previous %s server instance exists, shutting down before overwrite", serverType)
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), s.ShutdownTimeout)
		if err := oldServer.Shutdown(shutdownCtx); err != nil {
			logV1.Errorf("Failed to shutdown previous %s server: %+v", serverType, err)
		}
		shutdownCancel()
	}

	// Create new server under lock
	s.mu.Lock()
	newServer := newHTTPServer(address, s.Router, s.httpTimeouts)
	setServer(newServer)
	serverToStart := newServer
	s.mu.Unlock()

	eg.Go(func() error {
		var err error
		if isSecure {
			logV1.Debugf("Starting HTTPS server with cert=%s, key=%s", certFile, keyFile)
			err = serverToStart.ListenAndServeTLS(certFile, keyFile)
		} else {
			logV1.Debug("Starting HTTP server")
			err = serverToStart.ListenAndServe()
		}

		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return errors.Wrap(err, "server failed to start")
		}
		return nil
	})

	// Health check if provided
	if pingFunc != nil {
		pingCtx, pingCancel := context.WithTimeout(s.ctx, s.PingTimeout)
		defer pingCancel()

		if err := pingFunc(pingCtx); err != nil {
			// Shutdown the server goroutine to prevent resource leak
			shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), s.ShutdownTimeout)
			if shutdownErr := serverToStart.Shutdown(shutdownCtx); shutdownErr != nil {
				logV1.Errorf("Failed to shutdown %s server after health check failure: %+v", pingName, shutdownErr)
			}
			shutdownCancel()
			return errors.Wrapf(err, "%s server health check failed", pingName)
		}
	}

	logV1.Infof("%s server started", serverType)
	return nil
}

// newHTTPServer builds the HTTP server with the configured timeouts. Zero
// fields keep the net/http defaults, preserving the legacy behavior.
func newHTTPServer(address string, handler http.Handler, timeouts HTTPTimeouts) *http.Server {
	return &http.Server{
		Addr:              address,
		Handler:           handler,
		ReadTimeout:       timeouts.Read,
		WriteTimeout:      timeouts.Write,
		IdleTimeout:       timeouts.Idle,
		ReadHeaderTimeout: timeouts.ReadHeader,
	}
}

// Close gracefully shuts down the MCP server.
// Safe to call multiple times; concurrent calls are idempotent.
func (s *GenericMCPServer[Txp, Ep, Svc, Store]) Close() error {
	// Atomic state transition: Running -> Closing
	if !s.state.CompareAndSwap(ServerStateRunning, ServerStateClosing) {
		currentState := s.state.Load()
		if currentState == ServerStateCreated {
			logV1.Debug("Server not started, cleaning up business resources")
			s.shutdownBeforeRun.Store(true)
			if err := s.cleanupBiz(); err != nil {
				return err
			}
			logV1.Debug("Business resources cleaned up")
			s.state.Store(ServerStateStopped)
			return nil
		}
		if currentState == ServerStateClosing {
			logV1.Debug("Server close already in progress")
			return nil
		}
		if currentState == ServerStateStopped {
			logV1.Debug("Server already closed")
			return nil
		}
		return errors.Errorf("server cannot be closed in current state: %d", currentState)
	}

	logV1.Debug("Server state transition: Running -> Closing")

	// Perform actual close
	err := s.close()

	s.state.Store(ServerStateStopped)
	logV1.Debug("Server state transition: Closing -> Stopped")

	return err
}

// transitionToStopped atomically transitions the server state from Running to Stopped.
func (s *GenericMCPServer[Txp, Ep, Svc, Store]) transitionToStopped(reason string) {
	if s.state.CompareAndSwap(ServerStateRunning, ServerStateStopped) {
		logV1.Debugf("Server state transition: Running -> Stopped (reason: %s)", reason)
	}
}

// close performs the actual shutdown logic.
func (s *GenericMCPServer[Txp, Ep, Svc, Store]) close() error {
	logV1.Info("Shutting down MCP server")

	// Stop URL authentication transactions first so waiting tools/call
	// handlers wake and release their SSE streams.
	s.shutdownURLAuthCoordinator()

	// Close MCP sessions first so that long-lived SSE streams terminate and
	// http.Server.Shutdown does not block on them until the timeout.
	s.closeMCPSessions()

	// Gracefully stop HTTP servers, with a forced close fallback after ShutdownTimeout.
	s.stopHTTPServers()

	// Cancel internal context to propagate shutdown signal to all dependent goroutines.
	// cancel may be nil if Close is called before Run creates the context.
	// This is done AFTER server graceful shutdown to allow in-flight requests to complete.
	if s.cancel != nil {
		s.cancel()
	}

	// Clean up business resources (Store/Service) regardless of server shutdown result.
	// Reuse cleanupBiz to centralize cleanup logic and error handling.
	if err := s.cleanupBiz(); err != nil {
		logV1.Error("MCP server shutdown completed with errors")
		return err
	}

	logV1.Info("MCP server shutdown completed")
	return nil
}

// closeMCPSessions closes all active SDK sessions on the current MCP server.
// Closing a session terminates its underlying connection (including standing
// SSE streams). Safe to call when no server or sessions exist.
func (s *GenericMCPServer[Txp, Ep, Svc, Store]) closeMCPSessions() {
	s.mu.Lock()
	server := s.mcpServer
	coordinator := s.urlauthCoordinator
	s.mu.Unlock()

	if server == nil {
		return
	}

	for session := range server.Sessions() {
		if coordinator != nil {
			coordinator.CloseSession(session.ID())
		}
		if err := session.Close(); err != nil {
			logV1.Warnf("Failed to close MCP session `%s`: %+v", session.ID(), err)
		}
	}
}

// shutdownURLAuthCoordinator stops the current URL authentication coordinator,
// waking any waiting tools/call handlers before sessions and HTTP servers are
// torn down. Safe to call multiple times or when URLAuth is not configured.
func (s *GenericMCPServer[Txp, Ep, Svc, Store]) shutdownURLAuthCoordinator() {
	s.mu.Lock()
	coordinator := s.urlauthCoordinator
	s.urlauthCoordinator = nil
	s.mu.Unlock()
	if coordinator != nil {
		coordinator.Close()
	}
}

// stopHTTPServers stops all HTTP servers gracefully with a forced close fallback.
// Safe to call when servers are nil or already stopped.
func (s *GenericMCPServer[Txp, Ep, Svc, Store]) stopHTTPServers() {
	s.mu.Lock()
	insecureServer, secureServer := s.insecureServer, s.secureServer
	s.mu.Unlock()

	var eg errgroup.Group
	if insecureServer != nil {
		s.stopHTTPServer(&eg, insecureServer, "insecure")
	}
	if secureServer != nil {
		s.stopHTTPServer(&eg, secureServer, "secure")
	}
	_ = eg.Wait()
}

// stopHTTPServer adds a server shutdown task to the error group.
// Shutdown is bounded by ShutdownTimeout; on timeout the server is force-closed
// to prevent hanging on long-lived connections (mirrors the gRPC forced-stop
// fallback rather than the HTTP log-only behavior).
func (s *GenericMCPServer[Txp, Ep, Svc, Store]) stopHTTPServer(eg *errgroup.Group, server *http.Server, serverType string) {
	eg.Go(func() error {
		ctx, cancel := context.WithTimeout(context.Background(), s.ShutdownTimeout)
		defer cancel()
		logV1.Debugf("Shutting down %s MCP server", serverType)
		if err := server.Shutdown(ctx); err != nil {
			logV1.Warnf("%s MCP server graceful shutdown timed out after %s, forcing close: %+v", serverType, s.ShutdownTimeout, err)
			if closeErr := server.Close(); closeErr != nil {
				logV1.Errorf("Failed to force close %s MCP server: %+v", serverType, closeErr)
			}
		}
		logV1.Debugf("%s MCP server shutdown complete", serverType)
		return nil
	})
}

// ping verifies the HTTP server is responding to health checks.
func (s *GenericMCPServer[Txp, Ep, Svc, Store]) ping(ctx context.Context) error {
	addr := s.InsecureServingInfo.Address()
	if strings.HasPrefix(addr, "0.0.0.0") {
		idx := strings.LastIndex(addr, ":")
		if idx == -1 {
			return errors.Errorf("invalid address format: %s", addr)
		}
		addr = "127.0.0.1" + addr[idx:]
	}
	url := "http://" + addr + defaultMCPHealthCheckPath

	logV1.Debugf("Pinging health check endpoint: %s", url)

	// Use HTTP client with timeout to avoid hanging requests
	client := &http.Client{
		Timeout: 5 * time.Second,
	}

	// Exponential backoff: 1s -> 2s -> 4s -> 8s (max 8s)
	backoff := 1 * time.Second
	maxBackoff := 8 * time.Second

	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return errors.Wrap(err, "failed to create health check request")
		}

		resp, err := client.Do(req)
		if err == nil {
			if resp.StatusCode == http.StatusOK {
				logV1.Debug("Health check passed")
				resp.Body.Close()
				return nil
			}
			resp.Body.Close()
		}

		// Sleep with exponential backoff before retrying
		time.Sleep(backoff)
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}

		select {
		case <-ctx.Done():
			return errors.New("health check timed out")
		default:
		}
	}
}
