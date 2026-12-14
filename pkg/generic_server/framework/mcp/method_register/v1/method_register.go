// Package v1 provides the MCP method registration orchestration.
//
// It is the MCP counterpart of the gRPC service_register package: business
// code declares what to register via MethodRegistration, and the framework
// turns the declarations into the register map consumed by the generic server
// (GenerateMethodRegisters owns the registration control flow). Capability
// advertisement (tools/resources/prompts) is derived by the SDK from the
// mounted method set, so registrations never touch capabilities directly.
package v1

import (
	logV1 "github.com/ClessLi/component-base/pkg/log/v1"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// CapabilityKind identifies which MCP capability a registration belongs to.
type CapabilityKind int

const (
	// KindTool marks a tools/call method registration.
	KindTool CapabilityKind = iota
	// KindResource marks a resources/read method registration.
	KindResource
	// KindPrompt marks a prompts/get method registration.
	KindPrompt
)

// MethodRegister is the low-level registration contract consumed by the
// generic server: it mounts one business method onto an mcp.Server. Business
// code should not build it by hand; declare methods via MethodRegistration
// and let GenerateMethodRegisters apply the control flow.
type MethodRegister func(server *mcp.Server)

// MethodRegistration declares one business method to register. It carries only
// business decisions (which method, which implementation); the registration
// control flow (duplicate detection, invocation order) is owned by the
// framework (GenerateMethodRegisters).
type MethodRegistration struct {
	// Name is the registration key. It must match the tool name, the resource
	// URI or the prompt name carried by the registered implementation.
	Name string

	// Kind is the capability the method belongs to.
	Kind CapabilityKind

	// Register mounts the implementation onto the mcp.Server
	// (e.g. mcp.AddTool). It must not touch capabilities or sessions.
	Register func(server *mcp.Server)
}

// NewToolRegistration builds a MethodRegistration from a tool definition and
// its typed handler, so business hooks never write registration closures:
//
//	mcpregisterv1.NewToolRegistration("echo", &mcp.Tool{Name: "echo"}, factory.Echo())
func NewToolRegistration[In, Out any](name string, tool *mcp.Tool, handler mcp.ToolHandlerFor[In, Out]) MethodRegistration {
	return MethodRegistration{
		Name: name,
		Kind: KindTool,
		Register: func(server *mcp.Server) {
			mcp.AddTool(server, tool, handler)
		},
	}
}

// NewResourceRegistration builds a MethodRegistration from a resource
// definition and its handler. The registration name is the resource URI.
func NewResourceRegistration(name string, resource *mcp.Resource, handler mcp.ResourceHandler) MethodRegistration {
	return MethodRegistration{
		Name: name,
		Kind: KindResource,
		Register: func(server *mcp.Server) {
			server.AddResource(resource, handler)
		},
	}
}

// NewPromptRegistration builds a MethodRegistration from a prompt definition
// and its handler.
func NewPromptRegistration(name string, prompt *mcp.Prompt, handler mcp.PromptHandler) MethodRegistration {
	return MethodRegistration{
		Name: name,
		Kind: KindPrompt,
		Register: func(server *mcp.Server) {
			server.AddPrompt(prompt, handler)
		},
	}
}

// GenerateMethodRegisters turns business declarations into the register map
// consumed by the generic server. Declarations with an empty name or a nil
// Register func are skipped. Unlike the gRPC counterpart (which silently
// overwrites), duplicate names panic: the SDK replaces same-named methods
// silently, which would hide business declaration bugs.
func GenerateMethodRegisters(registrations ...MethodRegistration) map[string]MethodRegister {
	registers := make(map[string]MethodRegister, len(registrations))
	for _, registration := range registrations {
		if registration.Name == "" || registration.Register == nil {
			continue
		}
		if _, exists := registers[registration.Name]; exists {
			logV1.Panicf("duplicate method registration name: %s", registration.Name)
		}
		registers[registration.Name] = func(server *mcp.Server) {
			logV1.Debugf("Register MCP method `%s` (kind: %d)", registration.Name, registration.Kind)
			registration.Register(server)
		}
	}
	return registers
}