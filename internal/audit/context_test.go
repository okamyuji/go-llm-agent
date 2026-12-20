package audit

import (
	"context"
	"testing"
)

func TestSessionIDRoundTrip(t *testing.T) {
	ctx := WithSessionID(context.Background(), "abc-1")
	if got := SessionIDFrom(ctx); got != "abc-1" {
		t.Fatalf("got %q", got)
	}
	if got := SessionIDFrom(context.Background()); got != "" {
		t.Fatalf("expected empty, got %q", got)
	}
}

func TestNormalizeSessionID(t *testing.T) {
	cases := []struct {
		in       string
		want     string
		replaced bool
	}{
		{"abc_DEF-123", "abc_DEF-123", false},
		{"", "run-r1", true},
		{"../x", "run-r1", true},
		{"a:b", "run-r1", true},
		{string(make([]byte, 129)), "run-r1", true},
		// Iggy は u32 として読める名前を topic の数値 ID とみなすため、別の topic に入る
		{"7", "run-r1", true},
		{"007", "run-r1", true},
		{"4294967295", "run-r1", true},
		{"4294967296", "4294967296", false},
		{"7a", "7a", false},
	}
	for _, c := range cases {
		got, rep := NormalizeSessionID(c.in, "r1")
		if got != c.want || rep != c.replaced {
			t.Errorf("NormalizeSessionID(%q) = %q,%v want %q,%v", c.in, got, rep, c.want, c.replaced)
		}
	}
}
