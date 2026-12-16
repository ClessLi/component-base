// Copyright 2024 ClessLi. All rights reserved.
// Use of this source code is governed by a MIT style
// license that can be found in the LICENSE file.

package mcpserver

import (
	mcpregisterv1 "github.com/ClessLi/component-base/pkg/generic_server/framework/mcp/method_register/v1"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// echoToolName is the tools/call method name and the registration key.
	echoToolName = "echo"

	// secureEchoToolName is the URL-authentication protected tool name.
	secureEchoToolName = "secure_echo"

	// resourceURIPrefix is the demo URI scheme handled by the resource decoder.
	resourceURIPrefix = "demo://"

	// greetingResourceURI is the resources/read URI and the registration key.
	greetingResourceURI = resourceURIPrefix + sampleKey
)

// NewMethodRegistrations is the default registration scheme. It carries only
// business decisions (method name, definition, handler); the registration
// control flow (duplicate detection, invocation order) is owned by the
// framework method_register package, and capability advertisement is derived
// by the SDK from the mounted method set.
func NewMethodRegistrations(txp Factory) []mcpregisterv1.MethodRegistration {
	return []mcpregisterv1.MethodRegistration{
		mcpregisterv1.NewToolRegistration(
			echoToolName,
			&mcp.Tool{
				Name:        echoToolName,
				Description: "echo the message back to the caller",
			},
			txp.Echo(),
		),
		mcpregisterv1.NewToolRegistration(
			secureEchoToolName,
			&mcp.Tool{
				Name:        secureEchoToolName,
				Description: "echo the message after URL elicitation authentication",
			},
			txp.SecureEcho(),
		),
		mcpregisterv1.NewResourceRegistration(
			greetingResourceURI,
			&mcp.Resource{
				Name:        sampleKey,
				URI:         greetingResourceURI,
				MIMEType:    "text/plain",
				Description: "the preset greeting text of the demo store",
			},
			txp.Greeting(),
		),
	}
}
