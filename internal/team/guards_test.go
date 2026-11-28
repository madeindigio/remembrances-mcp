package team

import (
	"errors"
	"testing"
)

func TestIsLoopback(t *testing.T) {
	cases := []struct {
		addr string
		want bool
	}{
		{"127.0.0.1:3000", true},
		{"127.1.2.3:3000", true},
		{"localhost:8080", true},
		{"LOCALHOST:8080", true},
		{"[::1]:3000", true},
		{"::1", true},
		{"127.0.0.1", true},
		{":3000", false},
		{"3000", false},
		{":8080", false},
		{"0.0.0.0:3000", false},
		{"[::]:3000", false},
		{"192.168.1.10:3000", false},
		{"example.com:3000", false},
		{"", false},
	}
	for _, c := range cases {
		if got := IsLoopback(c.addr); got != c.want {
			t.Errorf("IsLoopback(%q) = %v, want %v", c.addr, got, c.want)
		}
	}
}

func TestCheckStartup(t *testing.T) {
	cases := []struct {
		name string
		cfg  StartupConfig
		want error
	}{
		// (a) team mode refuses another auth provider.
		{"team mode with Mem", StartupConfig{TeamMode: true, MCPHTTP: true, MCPHTTPAddr: ":3000", AuthProviders: []string{"alchemai.mem"}}, ErrTeamModeWithOtherAuth},
		// (b) team mode needs a network transport.
		{"team mode on stdio", StartupConfig{TeamMode: true}, ErrTeamModeNeedsHTTP},
		{"team mode on mcp-http", StartupConfig{TeamMode: true, MCPHTTP: true, MCPHTTPAddr: ":3000"}, nil},
		{"team mode on http", StartupConfig{TeamMode: true, HTTP: true, HTTPAddr: "0.0.0.0:8080"}, nil},
		// (c) no auth on a non-loopback address.
		{"stdio only", StartupConfig{}, nil},
		{"mcp-http on all interfaces", StartupConfig{MCPHTTP: true, MCPHTTPAddr: ":3000"}, ErrUnauthenticatedBind},
		{"mcp-http on a public address", StartupConfig{MCPHTTP: true, MCPHTTPAddr: "10.0.0.5:3000"}, ErrUnauthenticatedBind},
		{"http on the default :8080", StartupConfig{HTTP: true, HTTPAddr: ":8080"}, ErrUnauthenticatedBind},
		{"mcp-http on loopback", StartupConfig{MCPHTTP: true, MCPHTTPAddr: "127.0.0.1:3000"}, nil},
		{"both on loopback", StartupConfig{MCPHTTP: true, MCPHTTPAddr: "localhost:3000", HTTP: true, HTTPAddr: "[::1]:8080"}, nil},
		{"loopback mcp-http, public http", StartupConfig{MCPHTTP: true, MCPHTTPAddr: "127.0.0.1:3000", HTTP: true, HTTPAddr: ":8080"}, ErrUnauthenticatedBind},
		{"insecure-no-auth opt out", StartupConfig{InsecureNoAuth: true, MCPHTTP: true, MCPHTTPAddr: ":3000"}, nil},
		{"another auth provider protects it", StartupConfig{MCPHTTP: true, MCPHTTPAddr: ":3000", AuthProviders: []string{"alchemai.mem"}}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := CheckStartup(c.cfg)
			if c.want == nil {
				if err != nil {
					t.Fatalf("CheckStartup: %v", err)
				}
				return
			}
			if !errors.Is(err, c.want) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
		})
	}
}
