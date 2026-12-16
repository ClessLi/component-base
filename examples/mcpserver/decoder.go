// Copyright 2024 ClessLi. All rights reserved.
// Use of this source code is governed by a MIT style
// license that can be found in the LICENSE file.

package mcpserver

import (
	"context"
	"strings"

	"github.com/ClessLi/component-base/pkg/errors"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// EchoRequest is the wire input of the echo tool. The SDK unmarshals and
// validates the tools/call arguments into this struct and derives the tool
// input schema from it (structured output counterpart: EchoResponse).
type EchoRequest struct {
	Message string `json:"message"`
}

// decodeEchoRequest converts the wire tool input to the domain request.
func decodeEchoRequest(_ context.Context, r EchoRequest) (string, error) {
	return r.Message, nil
}

// decodeReadResourceRequest converts the SDK resources/read request to the
// domain storage key by stripping the demo URI scheme.
func decodeReadResourceRequest(_ context.Context, r *mcp.ReadResourceRequest) (string, error) {
	if !strings.HasPrefix(r.Params.URI, resourceURIPrefix) {
		return "", mcp.ResourceNotFoundError(r.Params.URI)
	}
	key := strings.TrimPrefix(r.Params.URI, resourceURIPrefix)
	if key == "" {
		return "", errors.New("resource URI carries an empty key")
	}
	return key, nil
}
