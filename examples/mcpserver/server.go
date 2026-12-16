// Copyright 2024 ClessLi. All rights reserved.
// Use of this source code is governed by a MIT style
// license that can be found in the LICENSE file.

package mcpserver

import (
	"context"
	"time"

	"github.com/ClessLi/component-base/pkg/errors"
	mcpcontrolv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/control/v1"
	genericoptions "github.com/ClessLi/component-base/pkg/generic_server/options"
	genericserver "github.com/ClessLi/component-base/pkg/generic_server/server"
)

// Options holds the configuration options for the example MCP server.
type Options struct {
	MCPServerRunOptions    *genericoptions.MCPServerRunOptions[Factory, DemoEndpoints, ServiceFactory, StoreFactory]
	MCPServingOptions      *genericoptions.MCPServingOptions[Factory, DemoEndpoints, ServiceFactory, StoreFactory]
	InsecureServingOptions *genericoptions.InsecureServingOptions[ServiceFactory, StoreFactory]
}

// NewOptions creates Options with sensible defaults for the example.
func NewOptions() *Options {
	runOpts := genericoptions.NewMCPServerRunOptions[Factory, DemoEndpoints, ServiceFactory, StoreFactory]()
	runOpts.Middlewares = []string{"logging"}

	servingOpts := genericoptions.NewMCPServingOptions[Factory, DemoEndpoints, ServiceFactory, StoreFactory]()
	servingOpts.ServerName = "mcpserver-example"
	// Scalar Streamable HTTP handler options ride the options chain; the zero
	// value of the protection fields keeps the SDK DNS rebinding and
	// cross-origin protections enabled.
	servingOpts.StreamableHTTP = &genericoptions.MCPStreamableHTTPOptions{
		SessionTimeout: 30 * time.Minute,
	}
	servingOpts.URLAuth = &genericoptions.MCPURLAuthOptions{
		Mode:          mcpcontrolv1.URLAuthModeAuto,
		PublicBaseURL: "http://127.0.0.1:8082",
		WaitTimeout:   30 * time.Second,
	}

	insecureOpts := genericoptions.NewInsecureServingOptions[ServiceFactory, StoreFactory]()
	insecureOpts.BindAddress = "127.0.0.1"
	insecureOpts.BindPort = 8082

	return &Options{
		MCPServerRunOptions:    runOpts,
		MCPServingOptions:      servingOpts,
		InsecureServingOptions: insecureOpts,
	}
}

// CreateConfigFromOptions validates, completes and applies options to a server config.
func CreateConfigFromOptions(opts *Options) (*genericserver.MCPServerConfig[Factory, DemoEndpoints, ServiceFactory, StoreFactory], error) {
	errs := make([]error, 0)
	errs = append(errs, opts.MCPServerRunOptions.Validate()...)
	errs = append(errs, opts.MCPServingOptions.Validate()...)
	errs = append(errs, opts.InsecureServingOptions.Validate()...)
	if len(errs) > 0 {
		return nil, errors.NewAggregate(errs)
	}

	if err := opts.MCPServerRunOptions.Complete(); err != nil {
		return nil, err
	}
	if err := opts.MCPServingOptions.Complete(); err != nil {
		return nil, err
	}
	if err := opts.InsecureServingOptions.Complete(); err != nil {
		return nil, err
	}

	cfg := genericserver.NewMCPServerConfig[Factory, DemoEndpoints, ServiceFactory, StoreFactory]()
	if err := opts.MCPServerRunOptions.ApplyTo(cfg); err != nil {
		return nil, err
	}
	if opts.MCPServingOptions.URLAuth != nil {
		provider := newDemoURLAuthProvider()
		// Install the application hooks before ApplyTo so the options layer
		// only merges scalar values and preserves the callback functions.
		cfg.URLAuth = provider.config()
		cfg.ExtraRoutes = append(cfg.ExtraRoutes, provider)
	}
	if err := opts.MCPServingOptions.ApplyTo(cfg); err != nil {
		return nil, err
	}
	if err := genericoptions.ApplyInsecureServingToMCPConfig(opts.InsecureServingOptions, cfg); err != nil {
		return nil, err
	}

	// The example disables metrics/profiling to avoid prometheus global registration side effects.
	cfg.EnableMetrics = false
	cfg.EnableProfiling = false

	return cfg, nil
}

// NewServer builds a generic MCP server from the config and business hooks.
func NewServer(ctx context.Context, cfg *genericserver.MCPServerConfig[Factory, DemoEndpoints, ServiceFactory, StoreFactory]) *genericserver.GenericMCPServer[Factory, DemoEndpoints, ServiceFactory, StoreFactory] {
	return cfg.Complete().NewMCPServer(ctx, NewBizHooks())
}

// Run wires options -> config -> server and runs until shutdown.
func Run(opts *Options) error {
	cfg, err := CreateConfigFromOptions(opts)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	return NewServer(ctx, cfg).PrepareRun().Run()
}
