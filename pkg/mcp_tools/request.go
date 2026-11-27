package mcp_tools

import (
	"context"
	"net/http"

	"github.com/madeindigio/remembrances-mcp/v2/internal/requestinfo"
)

// The HTTP request behind an MCP tool call.
//
// go-mcp hands a tool handler a context and the decoded call, and nothing
// else: neither the http.Request nor its headers. On a networked transport
// that is the whole identity of the caller, so a resolver installed with
// SetDefaultPrincipalResolver could see a bearer token only if something put
// it in the context first. This type is that something.
//
// The definition lives in internal/requestinfo, below the indexer, which
// reads it to tell a local caller from a network one; these names are the
// public spelling and are the same type and functions.

// RequestInfo is the HTTP metadata of an MCP call that arrived over a
// networked transport. It is absent on stdio, where there is no request.
type RequestInfo = requestinfo.Info

// NewRequestInfo builds the carried metadata from an incoming request.
func NewRequestInfo(r *http.Request) *RequestInfo { return requestinfo.New(r) }

// NewRequestContext returns a copy of ctx carrying info.
func NewRequestContext(ctx context.Context, info *RequestInfo) context.Context {
	return requestinfo.NewContext(ctx, info)
}

// RequestFromContext returns the HTTP metadata of the MCP call, if the
// transport carried any.
func RequestFromContext(ctx context.Context) (*RequestInfo, bool) {
	return requestinfo.FromContext(ctx)
}
