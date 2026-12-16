package v1

import (
	"context"
	"errors"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// elicitationAction mirrors the client action returned by elicitation/create.
type elicitationAction string

const (
	elicitationAccept  elicitationAction = "accept"
	elicitationDecline elicitationAction = "decline"
	elicitationCancel  elicitationAction = "cancel"
)

// sdkProtocolVersions mirrors the SDK negotiation table. The SDK keeps the
// table private, so the adapter duplicates it to report the effective version
// returned in the initialize result.
var sdkProtocolVersions = []string{
	"2025-11-25",
	"2025-06-18",
	"2025-03-26",
	"2024-11-05",
}

const sdkFallbackProtocolVersion = "2025-06-18"

// errElicitationCompleteUnsupported reports that the SDK build in use does not
// expose a public server-side API for notifications/elicitation/complete. The
// control flow treats completion notifications as best-effort and ignores it.
var errElicitationCompleteUnsupported = errors.New("mcp sdk does not expose server-side notifications/elicitation/complete")

// sdkElicitationAdapter isolates every MCP SDK API used by URL authentication.
// Business code never references SDK types; tests can inject a fake adapter to
// exercise the control flow without a real session.
type sdkElicitationAdapter interface {
	SessionID(req mcp.Request) (string, bool)
	NegotiatedProtocolVersion(req mcp.Request) string
	SupportsURLElicitation(req mcp.Request) bool
	ElicitURL(ctx context.Context, req mcp.Request, tx URLAuthTransaction) (elicitationAction, error)
	URLElicitationRequired(elicitations []URLAuthDescriptor) error
	NotifyElicitationComplete(ctx context.Context, req mcp.Request, elicitationID string) error
}

type defaultSDKElicitationAdapter struct{}

func newSDKElicitationAdapter() sdkElicitationAdapter {
	return defaultSDKElicitationAdapter{}
}

func (defaultSDKElicitationAdapter) serverSession(req mcp.Request) *mcp.ServerSession {
	if req == nil {
		return nil
	}
	ss, _ := req.GetSession().(*mcp.ServerSession)
	return ss
}

func (a defaultSDKElicitationAdapter) SessionID(req mcp.Request) (string, bool) {
	if req == nil {
		return "", false
	}
	session := req.GetSession()
	if session == nil {
		return "", false
	}
	id := session.ID()
	if id == "" {
		return "", false
	}
	return id, true
}

func (a defaultSDKElicitationAdapter) NegotiatedProtocolVersion(req mcp.Request) string {
	ss := a.serverSession(req)
	if ss == nil {
		return ""
	}
	params := ss.InitializeParams()
	if params == nil || params.ProtocolVersion == "" {
		return ""
	}
	if slices.Contains(sdkProtocolVersions, params.ProtocolVersion) {
		return params.ProtocolVersion
	}
	return sdkFallbackProtocolVersion
}

func (a defaultSDKElicitationAdapter) SupportsURLElicitation(req mcp.Request) bool {
	ss := a.serverSession(req)
	if ss == nil {
		return false
	}
	params := ss.InitializeParams()
	if params == nil || params.Capabilities == nil || params.Capabilities.Elicitation == nil {
		return false
	}
	return params.Capabilities.Elicitation.URL != nil
}

func (a defaultSDKElicitationAdapter) ElicitURL(ctx context.Context, req mcp.Request, tx URLAuthTransaction) (elicitationAction, error) {
	ss := a.serverSession(req)
	if ss == nil {
		return "", errors.New("mcp url elicitation requires a server session")
	}
	result, err := ss.Elicit(ctx, &mcp.ElicitParams{
		Mode:          "url",
		Message:       tx.Description,
		URL:           tx.URL,
		ElicitationID: tx.ElicitationID,
	})
	if err != nil {
		return "", err
	}
	if result == nil {
		return "", errors.New("mcp url elicitation returned no result")
	}
	return elicitationAction(result.Action), nil
}

func (defaultSDKElicitationAdapter) URLElicitationRequired(elicitations []URLAuthDescriptor) error {
	params := make([]*mcp.ElicitParams, 0, len(elicitations))
	for _, descriptor := range elicitations {
		params = append(params, &mcp.ElicitParams{
			Mode:          "url",
			Message:       descriptor.Message,
			URL:           descriptor.URL,
			ElicitationID: descriptor.ElicitationID,
		})
	}
	return mcp.URLElicitationRequiredError(params)
}

func (defaultSDKElicitationAdapter) NotifyElicitationComplete(context.Context, mcp.Request, string) error {
	return errElicitationCompleteUnsupported
}
