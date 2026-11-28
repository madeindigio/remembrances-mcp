package team

import (
	"fmt"
	"testing"
	"time"
)

func TestRateKeyGroupsAnIPv6SlashSixtyFour(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.7":                "203.0.113.7",
		"2001:db8:1:2:aaaa::1":       "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff:ffff::99": "2001:db8:1:2::/64",
		"::ffff:203.0.113.7":         "::ffff:203.0.113.7",
		"not-an-ip":                  "not-an-ip",
	} {
		if got := RateKey(in); got != want {
			t.Errorf("RateKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRateLimiterRefusesNewKeysPastItsCap(t *testing.T) {
	now := time.Unix(0, 0)
	l := NewRateLimiter(5)
	l.now = func() time.Time { return now }
	for i := 0; i < MaxRateBuckets; i++ {
		if ok, _ := l.Allow(fmt.Sprintf("k%d", i)); !ok {
			t.Fatalf("key %d refused below the cap", i)
		}
	}
	if ok, _ := l.Allow("one-too-many"); ok {
		t.Fatal("a new key past the cap was allowed")
	}
	if ok, _ := l.Allow("k1"); !ok {
		t.Fatal("an existing key was refused at the cap")
	}
	now = now.Add(2 * time.Minute)
	if ok, _ := l.Allow("one-too-many"); !ok {
		t.Fatal("stale buckets were not dropped once the cap was reached")
	}
}
