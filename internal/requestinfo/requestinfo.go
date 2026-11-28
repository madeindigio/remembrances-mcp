// Package requestinfo carries the HTTP metadata of a call through its
// context. It sits below both the MCP tools and the indexer, so the code
// tools' decision about who is a local caller can read where a call came
// from without an import cycle; pkg/mcp_tools re-exports it unchanged.
package requestinfo

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
)

// The HTTP request behind an MCP tool call.
//
// go-mcp hands a tool handler a context and the decoded call, and nothing
// else: neither the http.Request nor its headers. On a networked transport
// that is the whole identity of the caller, so a resolver installed with
// SetDefaultPrincipalResolver could see a bearer token only if something put
// it in the context first. This type is that something.
//
// It carries a copy of the metadata rather than the *http.Request because the
// body has already been consumed by the transport by the time a tool runs, and
// because a resolver has no business writing to the response.

// Info is the HTTP metadata of an MCP call that arrived over a
// networked transport. It is absent on stdio, where there is no request.
type Info struct {
	// Header is a copy of the request headers, so a resolver may read the
	// Authorization header (or any deployment-specific one) without holding
	// the request alive.
	Header http.Header

	// Method and Path are the HTTP method and the endpoint path the call
	// arrived on.
	Method string
	Path   string

	// RemoteAddr is the client address as the server saw it, for audit.
	RemoteAddr string

	// Host is the request's Host, the name the client addressed.
	Host string

	// TLS reports whether the connection reaching this process was encrypted.
	// A proxy terminating TLS makes this false, which is why it is a fact
	// about the connection and not an authorisation input.
	TLS bool

	// A snapshot (see Snapshot) carries no headers; its provenance was
	// decided when it was taken and is kept here.
	snapshot bool
	loopback bool
	local    bool
}

// Snapshot returns the call's provenance without its headers: the peer
// address and whether the call was loopback and local, decided now. Work
// that outlives the request (a background job, a watcher) carries this
// instead of the request, so it is judged like the call that started it and
// no Authorization header or other credential travels with it.
func (i *Info) Snapshot() *Info {
	if i == nil {
		return nil
	}
	return &Info{
		Method:     i.Method,
		Path:       i.Path,
		RemoteAddr: i.RemoteAddr,
		Host:       i.Host,
		TLS:        i.TLS,
		snapshot:   true,
		loopback:   i.FromLoopback(),
		local:      i.LocalCall(),
	}
}

// requestKey is unexported so no other package can put a value under this key.
type requestKey struct{}

// New builds the carried metadata from an incoming request.
func New(r *http.Request) *Info {
	if r == nil {
		return nil
	}
	info := &Info{
		Header:     r.Header.Clone(),
		Method:     r.Method,
		RemoteAddr: r.RemoteAddr,
		Host:       r.Host,
		TLS:        r.TLS != nil,
	}
	if r.URL != nil {
		info.Path = r.URL.Path
	}
	return info
}

// NewContext returns a copy of ctx carrying info.
func NewContext(ctx context.Context, info *Info) context.Context {
	if info == nil {
		return ctx
	}
	return context.WithValue(ctx, requestKey{}, info)
}

// FromContext returns the HTTP metadata of the call, if the transport
// carried any.
func FromContext(ctx context.Context) (*Info, bool) {
	if ctx == nil {
		return nil, false
	}
	info, ok := ctx.Value(requestKey{}).(*Info)
	if !ok || info == nil {
		return nil, false
	}
	return info, true
}

// BearerToken returns the token of an "Authorization: Bearer …" header, or the
// empty string. The scheme comparison is case insensitive because RFC 7235
// says it is.
func (i *Info) BearerToken() string {
	if i == nil || i.Header == nil {
		return ""
	}
	value := strings.TrimSpace(i.Header.Get("Authorization"))
	const prefix = "bearer "
	if len(value) <= len(prefix) || !strings.EqualFold(value[:len(prefix)], prefix) {
		return ""
	}
	return strings.TrimSpace(value[len(prefix):])
}

// httpAuthActive records that an HTTP authentication provider is installed
// (team mode, Alchemai Mem, any module HTTPAuthProvider). It is
// process-wide because the providers are: once one guards the HTTP
// transports, every HTTP caller is expected to be authenticated, and none is
// the local user, wherever the connection appears to come from.
var httpAuthActive atomic.Bool

// MarkHTTPAuthActive records that an HTTP authentication provider is
// installed. It only ever turns the flag on: modules.AuthMiddleware, the
// transports and main call it whenever they are given providers, and
// nothing in production turns it off.
func MarkHTTPAuthActive() { httpAuthActive.Store(true) }

// SetHTTPAuthActive sets the flag either way. It exists for tests, which
// must restore the state they found; production code calls
// MarkHTTPAuthActive.
func SetHTTPAuthActive(active bool) { httpAuthActive.Store(active) }

// HTTPAuthActive reports whether an HTTP authentication provider is
// installed.
func HTTPAuthActive() bool { return httpAuthActive.Load() }

// LocalCall reports whether an HTTP call may be treated as the machine's
// local user. All of these must hold:
//
//   - it came from a loopback peer with no proxy header (FromLoopback): a
//     reverse proxy on the same host makes every remote request look like
//     loopback;
//   - it carries no Origin header: a browser sends one, and a page on any
//     site can make a browser call a loopback port;
//   - its Host is a loopback name (localhost, 127.0.0.1 or [::1], with an
//     optional port): a DNS-rebinding page or a tunnel reaches the loopback
//     port under another name;
//   - no HTTP authentication provider is installed: with one, HTTP callers
//     are tenants.
func (i *Info) LocalCall() bool {
	if i == nil || HTTPAuthActive() {
		return false
	}
	if i.snapshot {
		return i.local
	}
	return i.decideLocal()
}

// decideLocal is LocalCall without the provider check and the snapshot.
func (i *Info) decideLocal() bool {
	if !i.FromLoopback() {
		return false
	}
	if i.Header != nil && i.Header.Get("Origin") != "" {
		return false
	}
	return loopbackHost(i.Host)
}

// loopbackHost reports whether a Host value names this machine's loopback.
func loopbackHost(host string) bool {
	name := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		name = h
	}
	switch strings.ToLower(strings.Trim(name, "[]")) {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

// proxied reports whether a header set shows a proxy in the path: Via,
// Forwarded, any X-Forwarded-* header, or one of the client-address headers
// proxies and CDNs add.
func proxied(h http.Header) bool {
	for name := range h {
		canon := http.CanonicalHeaderKey(name)
		switch {
		case canon == "Via", canon == "Forwarded",
			strings.HasPrefix(canon, "X-Forwarded-"),
			canon == "X-Real-Ip", canon == "X-Client-Ip", canon == "True-Client-Ip",
			canon == "Cf-Connecting-Ip", canon == "X-Original-Forwarded-For":
			return true
		}
	}
	return false
}

// FromLoopback reports whether the call came straight from this machine: the
// peer address is a loopback address (127.0.0.0/8 or ::1) and no forwarding
// header is present. A request forwarded by a proxy, even a local one, is not
// a loopback call: there is no trusted-proxy configuration to say whose
// address the headers carry, so the answer is strict.
func (i *Info) FromLoopback() bool {
	if i == nil {
		return false
	}
	if i.snapshot {
		return i.loopback
	}
	if proxied(i.Header) {
		return false
	}
	host := i.RemoteAddr
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}
