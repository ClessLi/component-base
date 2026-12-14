package v1

import "context"

// Decoder defines the request decoder interface.
// It converts a wire request type to a domain request type.
// WireReq: wire request type (e.g. the SDK typed tool input struct)
// DomainReq: domain request type
type Decoder[WireReq, DomainReq any] func(ctx context.Context, r WireReq) (DomainReq, error)