// Copyright 2024 ClessLi. All rights reserved.
// Use of this source code is governed by a MIT style
// license that can be found in the LICENSE file.

package mcpserver

import (
	"context"
	"fmt"

	mcpmwv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/middleware/v1"
	methodlog "github.com/ClessLi/component-base/pkg/methodlog/v1"
)

// GetMiddlewares returns the named middleware registry for the service factory.
// The generic server installs the middlewares listed in MCPServerConfig.Middlewares
// by looking them up here, wrapping the service factory in order.
func GetMiddlewares() mcpmwv1.Middlewares[ServiceFactory] {
	return defaultMiddlewares
}

var defaultMiddlewares = mcpmwv1.Middlewares[ServiceFactory]{
	"logging": loggingMiddleware,
}

// loggingMiddleware wraps the service factory with structured method logging
// backed by pkg/methodlog/v1: automatic info/error/panic leveling, elapsed time
// and panic recovery. No peer field extractor is used: MCP sessions are owned
// by the SDK and carry no gRPC/HTTP peer metadata in the context.
func loggingMiddleware(next ServiceFactory) ServiceFactory {
	return &loggingServiceFactory{next: next}
}

type loggingServiceFactory struct {
	next ServiceFactory
}

func (l *loggingServiceFactory) Demo() DemoService {
	return &loggingDemoService{next: l.next.Demo()}
}

type loggingDemoService struct {
	next DemoService
}

// Compile-time checks that the logging wrappers preserve the layer contracts.
var (
	_ ServiceFactory = (*loggingServiceFactory)(nil)
	_ DemoService    = (*loggingDemoService)(nil)
)

func (l *loggingDemoService) Echo(ctx context.Context, message string) (string, error) {
	var resp string
	err := methodlog.New(ctx, l.next.Echo).
		AddInfos(func() []interface{} {
			return []interface{}{"message", message}
		}).
		Result(func() string {
			return resp
		}).
		Action(func(m func(context.Context, string) (string, error)) error {
			var e error
			resp, e = m(ctx, message)
			return e
		}).
		Do()
	return resp, err
}

func (l *loggingDemoService) SecureEcho(ctx context.Context, message string) (string, error) {
	var resp string
	err := methodlog.New(ctx, l.next.SecureEcho).
		AddInfos(func() []interface{} {
			return []interface{}{"message", message}
		}).
		Result(func() string {
			return resp
		}).
		Action(func(m func(context.Context, string) (string, error)) error {
			var e error
			resp, e = m(ctx, message)
			return e
		}).
		Do()
	return resp, err
}

func (l *loggingDemoService) Read(ctx context.Context, key string) ([]byte, error) {
	var resp []byte
	err := methodlog.New(ctx, l.next.Read).
		AddInfos(func() []interface{} {
			return []interface{}{"key", key}
		}).
		Result(func() string {
			return fmt.Sprintf("%d bytes", len(resp))
		}).
		Action(func(m func(context.Context, string) ([]byte, error)) error {
			var e error
			resp, e = m(ctx, key)
			return e
		}).
		Do()
	return resp, err
}
