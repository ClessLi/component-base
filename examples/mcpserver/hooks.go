// Copyright 2024 ClessLi. All rights reserved.
// Use of this source code is governed by a MIT style
// license that can be found in the LICENSE file.

package mcpserver

import (
	mcpregisterv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/method_register/v1"
	mcpmwv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/middleware/v1"
	genericserver "github.com/ClessLi/component-base/pkg/generic_server/server"
	logV1 "github.com/ClessLi/component-base/pkg/log/v1"
)

// bizHooks implements the generic MCP server business lifecycle hooks.
// Each method only delegates to its own layer constructor; no cross-layer
// assembly happens here (the generic server owns the initialization order).
type bizHooks struct{}

// Compile-time check that bizHooks satisfies the generic server contract.
var _ genericserver.MCPServerBizHooks[Factory, DemoEndpoints, ServiceFactory, StoreFactory] = (*bizHooks)(nil)

// NewBizHooks creates the business hooks. The hooks are stateless:
// MethodRegistrations receives the initialized transport factory.
func NewBizHooks() *bizHooks {
	return &bizHooks{}
}

// InitStore initializes the store layer.
func (h *bizHooks) InitStore() (StoreFactory, error) {
	return NewStoreFactory(), nil
}

// InitService initializes the service layer with the store instance.
func (h *bizHooks) InitService(store StoreFactory) (ServiceFactory, error) {
	return NewServiceFactory(store), nil
}

// RegisteredMiddlewares returns the middleware registry for the service factory.
func (h *bizHooks) RegisteredMiddlewares() (mcpmwv1.Middlewares[ServiceFactory], error) {
	return GetMiddlewares(), nil
}

// InitEndpoints initializes the endpoint layer from the middleware-wrapped service factory.
func (h *bizHooks) InitEndpoints(svc ServiceFactory) (DemoEndpoints, error) {
	return NewDemoEndpoints(svc.Demo()), nil
}

// InitTransport initializes the transport layer from the endpoint set.
func (h *bizHooks) InitTransport(eps DemoEndpoints) (Factory, error) {
	return NewFactory(eps), nil
}

// MethodRegistrations declares the methods to register from the initialized
// transport factory, delegating to the pure declaration in register.go.
func (h *bizHooks) MethodRegistrations(txp Factory) ([]mcpregisterv1.MethodRegistration, error) {
	return NewMethodRegistrations(txp), nil
}

// Startup starts business resources before the server begins listening.
func (h *bizHooks) Startup() error {
	logV1.Debug("mcpserver example business resources started")
	return nil
}

// Shutdown cleans up business resources during graceful shutdown.
// It must be idempotent: the framework may call it from multiple paths.
func (h *bizHooks) Shutdown() error {
	logV1.Debug("mcpserver example business resources stopped")
	return nil
}
