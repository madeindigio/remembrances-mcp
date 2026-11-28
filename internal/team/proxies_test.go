package team

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseTrustedProxies(t *testing.T) {
	pt, err := ParseTrustedProxies([]string{"10.0.0.0/8, 192.168.1.5", "", "fd00::/8", "::1"})
	if err != nil || pt.Len() != 4 {
		t.Fatalf("ParseTrustedProxies = %v, %v", pt, err)
	}
	for _, bad := range []string{"10.0.0.0/33", "not-an-ip", "300.1.1.1"} {
		if _, err := ParseTrustedProxies([]string{bad}); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	if empty, err := ParseTrustedProxies(nil); err != nil || empty.Len() != 0 {
		t.Fatalf("an empty list: %v, %v", empty, err)
	}
}

func TestClientIP(t *testing.T) {
	trust, err := ParseTrustedProxies([]string{"172.30.42.0/24", "10.1.0.0/16", "fd00:42::/64"})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		trust *ProxyTrust
		peer  string
		xff   []string
		want  string
	}{
		{"no trust: spoofed header ignored", nil, "203.0.113.9:5000", []string{"1.1.1.1"}, "203.0.113.9"},
		{"empty trust list: header ignored", &ProxyTrust{}, "203.0.113.9:5000", []string{"1.1.1.1"}, "203.0.113.9"},
		{"untrusted peer: spoofed header ignored", trust, "203.0.113.9:5000", []string{"172.30.42.2, 1.1.1.1"}, "203.0.113.9"},
		{"trusted peer, one hop", trust, "172.30.42.2:5000", []string{"198.51.100.7"}, "198.51.100.7"},
		{"trusted peer, client spoofs the left of the chain", trust, "172.30.42.2:5000", []string{"6.6.6.6, 198.51.100.7"}, "198.51.100.7"},
		{"trusted chain of two proxies", trust, "172.30.42.2:5000", []string{"198.51.100.7, 10.1.2.3"}, "198.51.100.7"},
		{"chain split over two header lines", trust, "172.30.42.2:5000", []string{"6.6.6.6, 198.51.100.7", "10.1.2.3"}, "198.51.100.7"},
		{"trusted peer, no header", trust, "172.30.42.2:5000", nil, "172.30.42.2"},
		{"every hop trusted", trust, "172.30.42.2:5000", []string{"10.1.2.3"}, "10.1.2.3"},
		{"garbage in the chain stops the walk", trust, "172.30.42.2:5000", []string{"198.51.100.7, garbage, 10.1.2.3"}, "10.1.2.3"},
		{"IPv6 trusted peer and client", trust, "[fd00:42::5]:5000", []string{"2001:db8::1"}, "2001:db8::1"},
		{"IPv6 bracketed entry with port", trust, "[fd00:42::5]:5000", []string{"[2001:db8::2]:4711"}, "2001:db8::2"},
		{"IPv6 untrusted peer ignores the header", trust, "[2001:db8::66]:5000", []string{"2001:db8::1"}, "2001:db8::66"},
		{"IPv4-mapped peer", trust, "[::ffff:172.30.42.2]:5000", []string{"198.51.100.7"}, "198.51.100.7"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/team/redeem", nil)
			r.RemoteAddr = c.peer
			for _, h := range c.xff {
				r.Header.Add("X-Forwarded-For", h)
			}
			if got := c.trust.ClientIP(r); got != c.want {
				t.Fatalf("ClientIP = %q, want %q", got, c.want)
			}
		})
	}
}

func TestClientsBehindOneTrustedProxyGetSeparateBuckets(t *testing.T) {
	trust, _ := ParseTrustedProxies([]string{"172.30.42.0/24"})
	api := apiWithTeamRoutesTrust(t, trust, NewRateLimiter(2))

	post := func(client string) int {
		r := httptest.NewRequest(http.MethodPost, "/team/redeem", strings.NewReader(`{"code":"rmi_x"}`))
		r.RemoteAddr = "172.30.42.2:443"
		r.Header.Set("X-Forwarded-For", client)
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, r)
		return rec.Code
	}
	for i := 0; i < 2; i++ {
		if got := post("198.51.100.1"); got != http.StatusBadRequest {
			t.Fatalf("client 1 attempt %d: %d", i+1, got)
		}
	}
	if got := post("198.51.100.1"); got != http.StatusTooManyRequests {
		t.Fatalf("client 1 third attempt: %d, want 429", got)
	}
	if got := post("198.51.100.2"); got != http.StatusBadRequest {
		t.Fatalf("client 2 shares client 1's bucket: %d", got)
	}
	if got := post("2001:db8::9"); got != http.StatusBadRequest {
		t.Fatalf("an IPv6 client shares a bucket: %d", got)
	}
}
