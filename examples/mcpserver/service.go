// Copyright 2024 ClessLi. All rights reserved.
// Use of this source code is governed by a MIT style
// license that can be found in the LICENSE file.

package mcpserver

import (
	"context"
	"fmt"

	"github.com/ClessLi/component-base/pkg/errors"
	mcpcontrolv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/control/v1"
)

// DemoService defines the business operations for the demo methods.
type DemoService interface {
	Echo(ctx context.Context, message string) (string, error)
	SecureEcho(ctx context.Context, message string) (string, error)
	Read(ctx context.Context, key string) ([]byte, error)
}

// ServiceFactory provides access to all service instances. It is the entry point
// of the service layer, mirroring bifrost's service/v1.ServiceFactory.
type ServiceFactory interface {
	Demo() DemoService
}

// NewServiceFactory creates a ServiceFactory backed by the given store.
func NewServiceFactory(store StoreFactory) ServiceFactory {
	return &serviceFactory{store: store}
}

type serviceFactory struct {
	store StoreFactory
}

// Compile-time check that serviceFactory satisfies the factory contract.
var _ ServiceFactory = (*serviceFactory)(nil)

func (f *serviceFactory) Demo() DemoService {
	return NewDemoService(f.store.Demo())
}

type demoService struct {
	store DemoStore
}

// Compile-time check that demoService satisfies the service contract.
var _ DemoService = (*demoService)(nil)

// NewDemoService creates a DemoService backed by the given store.
func NewDemoService(store DemoStore) DemoService {
	return &demoService{store: store}
}

func (s *demoService) Echo(ctx context.Context, message string) (string, error) {
	if message == "" {
		return "", errors.New("message must not be empty")
	}
	return "echo: " + message, nil
}

// SecureEcho requires a verified URL authentication grant. Business code only
// returns an URLAuthRequirement and reads the grant from the context; URL
// delivery, waiting, callbacks and retries are owned by the control-flow
// middleware.
func (s *demoService) SecureEcho(ctx context.Context, message string) (string, error) {
	if message == "" {
		return "", errors.New("message must not be empty")
	}
	grant, ok := mcpcontrolv1.URLAuthGrantFromContext(ctx)
	if !ok {
		return "", mcpcontrolv1.NewURLAuthRequirement(
			"secure:echo",
			"please authenticate in the browser to use secure_echo",
		)
	}
	return fmt.Sprintf("secure echo: %s (subject: %s)", message, grant.Subject), nil
}

func (s *demoService) Read(ctx context.Context, key string) ([]byte, error) {
	return s.store.Get(key)
}
