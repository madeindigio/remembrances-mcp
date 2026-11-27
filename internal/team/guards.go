package team

import (
	"errors"
	"fmt"
	"net"
	"strings"
)

// StartupConfig is what the startup guards look at. Addresses are the bind
// addresses after normalisation ("3000" already turned into ":3000").
type StartupConfig struct {
	TeamMode       bool
	InsecureNoAuth bool

	MCPHTTP     bool
	MCPHTTPAddr string
	HTTP        bool
	HTTPAddr    string

	// AuthProviders are the module ids of the HTTPAuthProvider modules the
	// module manager loaded, team mode's own provider excluded.
	AuthProviders []string
}

// Startup guard errors.
var (
	ErrTeamModeWithOtherAuth = errors.New("team mode cannot run together with another auth provider")
	ErrTeamModeNeedsHTTP     = errors.New("team mode requires the mcp-http or http transport")
	ErrUnauthenticatedBind   = errors.New("refusing to serve without authentication on a non-loopback address")
)

// CheckStartup applies the team mode startup guards (B4):
//
//   - team mode and any other auth provider (Alchemai Mem, say) refuse to
//     start: two identity sources would disagree about who a caller is;
//   - team mode needs a network transport, since its whole point is sharing;
//   - a listener on a non-loopback address with no authentication at all is
//     refused unless insecure-no-auth is set. This is deliberately breaking:
//     an unauthenticated memory server on 0.0.0.0 is a data leak, not a
//     default.
func CheckStartup(c StartupConfig) error {
	if c.TeamMode {
		if len(c.AuthProviders) > 0 {
			return fmt.Errorf("%w (loaded: %s); disable team-mode or the module", ErrTeamModeWithOtherAuth, strings.Join(c.AuthProviders, ", "))
		}
		if !c.MCPHTTP && !c.HTTP {
			return fmt.Errorf("%w; enable --mcp-http or --http", ErrTeamModeNeedsHTTP)
		}
		return nil
	}

	if len(c.AuthProviders) > 0 || c.InsecureNoAuth {
		return nil
	}
	if c.MCPHTTP && !IsLoopback(c.MCPHTTPAddr) {
		return unauthenticatedBind("mcp-http-addr", c.MCPHTTPAddr)
	}
	if c.HTTP && !IsLoopback(c.HTTPAddr) {
		return unauthenticatedBind("http-addr", c.HTTPAddr)
	}
	return nil
}

func unauthenticatedBind(flag, addr string) error {
	return fmt.Errorf("%w: --%s %q listens on every interface or a public one; "+
		"enable --team-mode, bind a loopback address (for example 127.0.0.1:3000), "+
		"or pass --insecure-no-auth to accept the risk", ErrUnauthenticatedBind, flag, addr)
}

// IsLoopback reports whether a bind address only accepts local connections.
// An empty host (":8080", or a bare port) means every interface and is not
// loopback; a host name other than localhost is not trusted to resolve to
// one.
func IsLoopback(addr string) bool {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return false
	}
	host := addr
	if h, _, err := net.SplitHostPort(addr); err == nil {
		host = h
	} else if isPort(addr) {
		return false
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func isPort(s string) bool {
	if s == "" || len(s) > 5 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
