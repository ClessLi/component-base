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
// business decisions (which method, which implementation, which declarative
// metadata); the registration control flow (duplicate detection, filtering,
// invocation order) is owned by the framework (ApplyFilters and
// GenerateMethodRegisters).
type MethodRegistration struct {
	// Name is the registration key. It must match the tool name, the resource
	// URI or the prompt name carried by the registered implementation.
	Name string

	// Kind is the capability the method belongs to.
	Kind CapabilityKind

	// Metadata carries declarative registration-time attributes consumed by
	// MethodFilter (switch, group, label, visibility).
	Metadata MethodMetadata

	// Register mounts the implementation onto the mcp.Server
	// (e.g. mcp.AddTool). It must not touch capabilities or sessions.
	Register func(server *mcp.Server)
}

// MethodMetadata carries declarative registration-time attributes. It lets the
// server prune declared methods from configuration (switches, groups, labels,
// visibility) instead of judging visibility at runtime in business code.
type MethodMetadata struct {
	// Disabled marks the declaration as unwanted. It has no implicit effect:
	// the framework prunes declarations only through MethodFilters, so a filter
	// such as func(r MethodRegistration) bool { return !r.Metadata.Disabled }
	// must be configured. The zero value keeps the method registered.
	Disabled bool

	// Group is a free-form grouping key (e.g. read/write tool sets).
	Group string

	// Labels are free-form key/value selectors.
	Labels map[string]string

	// Visibility is a free-form visibility class (e.g. read, write, admin).
	Visibility string
}

// MethodFilter decides whether a declaration survives registration. Returning
// true keeps the method; filters apply in declaration order and the first
// rejection wins.
type MethodFilter func(MethodRegistration) bool

// WithMetadata returns a copy of the declaration carrying the given metadata.
func (r MethodRegistration) WithMetadata(metadata MethodMetadata) MethodRegistration {
	r.Metadata = metadata
	return r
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

// ApplyFilters prunes declarations before registration. Filters apply in
// order; nil filters are ignored, an empty filter list keeps every declaration
// and the relative order of surviving declarations is preserved. Pruned methods
// are never mounted, so they are invisible to tools/list and rejected by
// tools/call as unknown methods (SDK protocol error), without reaching any
// business handler.
func ApplyFilters(registrations []MethodRegistration, filters ...MethodFilter) []MethodRegistration {
	if len(filters) == 0 {
		return registrations
	}

	filtered := make([]MethodRegistration, 0, len(registrations))
	for _, registration := range registrations {
		keep := true
		for _, filter := range filters {
			if filter == nil {
				continue
			}
			if !filter(registration) {
				keep = false
				break
			}
		}
		if keep {
			filtered = append(filtered, registration)
			continue
		}
		logV1.Debugf("Filtered out MCP method `%s` (kind: %d)", registration.Name, registration.Kind)
	}
	return filtered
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