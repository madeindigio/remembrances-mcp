package requestinfo

import (
	"net/http"
	"testing"
)

func TestLocalCall(t *testing.T) {
	prev := HTTPAuthActive()
	t.Cleanup(func() { SetHTTPAuthActive(prev) })
	SetHTTPAuthActive(false)

	h := func(kv ...string) http.Header {
		out := http.Header{}
		for i := 0; i+1 < len(kv); i += 2 {
			out.Set(kv[i], kv[i+1])
		}
		return out
	}
	cases := []struct {
		name  string
		info  Info
		local bool
	}{
		{"loopback, localhost", Info{RemoteAddr: "127.0.0.1:5000", Host: "localhost:3000"}, true},
		{"loopback, 127.0.0.1", Info{RemoteAddr: "127.0.0.1:5000", Host: "127.0.0.1"}, true},
		{"loopback, [::1]", Info{RemoteAddr: "[::1]:5000", Host: "[::1]:3000"}, true},
		// DNS rebinding and tunnels: the loopback port under another name.
		{"rebinding host", Info{RemoteAddr: "127.0.0.1:5000", Host: "attacker.example:3000"}, false},
		{"tunnel host", Info{RemoteAddr: "127.0.0.1:5000", Host: "abc.ngrok.io"}, false},
		{"no host", Info{RemoteAddr: "127.0.0.1:5000"}, false},
		// A browser.
		{"origin header", Info{RemoteAddr: "127.0.0.1:5000", Host: "localhost", Header: h("Origin", "https://evil.example")}, false},
		// Proxies.
		{"via", Info{RemoteAddr: "127.0.0.1:5000", Host: "localhost", Header: h("Via", "1.1 caddy")}, false},
		{"x-forwarded-proto", Info{RemoteAddr: "127.0.0.1:5000", Host: "localhost", Header: h("X-Forwarded-Proto", "https")}, false},
		{"x-forwarded-for", Info{RemoteAddr: "127.0.0.1:5000", Host: "localhost", Header: h("X-Forwarded-For", "203.0.113.4")}, false},
		{"forwarded", Info{RemoteAddr: "127.0.0.1:5000", Host: "localhost", Header: h("Forwarded", "for=203.0.113.4")}, false},
		{"x-real-ip", Info{RemoteAddr: "127.0.0.1:5000", Host: "localhost", Header: h("X-Real-Ip", "203.0.113.4")}, false},
		{"remote peer", Info{RemoteAddr: "203.0.113.4:5000", Host: "localhost"}, false},
	}
	for _, c := range cases {
		info := c.info
		if got := info.LocalCall(); got != c.local {
			t.Errorf("%s: LocalCall() = %v, want %v", c.name, got, c.local)
		}
		if got := info.Snapshot().LocalCall(); got != c.local {
			t.Errorf("%s: the snapshot's LocalCall() = %v, want %v", c.name, got, c.local)
		}
	}

	SetHTTPAuthActive(true)
	local := Info{RemoteAddr: "127.0.0.1:5000", Host: "localhost"}
	if local.LocalCall() || local.Snapshot().LocalCall() {
		t.Error("a call is local while an HTTP auth provider is installed")
	}
}

func TestSnapshotDropsHeaders(t *testing.T) {
	info := &Info{RemoteAddr: "127.0.0.1:5000", Host: "localhost", Header: http.Header{"Authorization": {"Bearer secret"}}}
	snap := info.Snapshot()
	if snap.Header != nil || snap.BearerToken() != "" {
		t.Errorf("a snapshot kept the headers: %v", snap.Header)
	}
	if snap.RemoteAddr != info.RemoteAddr {
		t.Errorf("a snapshot lost the peer address")
	}
}
