// Copyright 2024 ClessLi. All rights reserved.
// Use of this source code is governed by a MIT style
// license that can be found in the LICENSE file.

package mcpserver

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// EchoResponse is the wire output of the echo tool. The SDK derives the tool
// output schema from it and fills CallToolResult.StructuredContent.
type EchoResponse struct {
	Reply string `json:"reply"`
}

// encodeEchoResponse converts the domain reply to the wire tool output.
func encodeEchoResponse(_ context.Context, reply string) (EchoResponse, error) {
	return EchoResponse{Reply: reply}, nil
}

// encodeReadResourceResult packs the domain payload into the SDK
// resources/read result as a single text content.
func encodeReadResourceResult(_ context.Context, data []byte) (*mcp.ReadResourceResult, error) {
	return &mcp.ReadResourceResult{
		Contents: []*mcp.ResourceContents{
			{
				URI:      greetingResourceURI,
				MIMEType: "text/plain",
				Text:     string(data),
			},
		},
	}, nil
}
