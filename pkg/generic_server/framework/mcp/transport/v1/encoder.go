package v1

import "context"

// Encoder defines the response encoder interface.
// It converts a domain response type to a wire response type.
// DomainResp: domain response type
// WireResp: wire response type (e.g. the SDK typed tool output struct)
type Encoder[DomainResp, WireResp any] func(ctx context.Context, r DomainResp) (WireResp, error)