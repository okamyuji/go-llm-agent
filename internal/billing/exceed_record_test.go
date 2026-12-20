package billing

import (
	"context"
	"errors"
	"testing"
)

// TestAccumulator_RecordsUsageThatExceedsBudget 上限を超えた呼び出しのトークンも、止める前に記録することを検証する。
// トークンはすでに使われているので、記録しないと /v1/usage と次の予算判定から消える
func TestAccumulator_RecordsUsageThatExceedsBudget(t *testing.T) {
	t.Parallel()
	pricing := map[string]Pricing{"openai": {InputPerMillionJPY: 1000, OutputPerMillionJPY: 1000}}
	for _, b := range []Budget{{SessionMaxTokens: 1500}, {DailyMaxCostJPY: 1.0}} {
		store := newMemoryStore()
		acc := NewAccumulator(Config{Pricing: pricing, Budget: b, Now: fixedNow("2026-05-23")}, store)
		ctx := context.Background()
		if _, err := acc.Add(ctx, "s", "openai", "gpt", 900, 0); err != nil {
			t.Fatalf("%+v: first add: %v", b, err)
		}
		if _, err := acc.Add(ctx, "s", "openai", "gpt", 700, 0); !errors.Is(err, ErrBudgetExceeded) {
			t.Fatalf("%+v: want ErrBudgetExceeded, got %v", b, err)
		}
		if got := acc.SessionTotal("s").InputTokens; got != 1600 {
			t.Fatalf("%+v: session total = %d, want 1600", b, got)
		}
		if got, _ := acc.DailyTotal("2026-05-23"); got.InputTokens != 1600 {
			t.Fatalf("%+v: daily total = %d, want 1600", b, got.InputTokens)
		}
		if snaps, _ := store.QuerySession(ctx, "s"); len(snaps) != 2 {
			t.Fatalf("%+v: stored %d snapshots, want 2", b, len(snaps))
		}
	}
}

// TestBudgetCheckAllowsExactLimit 上限と等しい累計は超過ではないことを検証する
func TestBudgetCheckAllowsExactLimit(t *testing.T) {
	t.Parallel()
	b := Budget{SessionMaxTokens: 100, DailyMaxCostJPY: 1.0}
	if err := b.check(100, 1.0); err != nil {
		t.Fatalf("exact limits must pass: %v", err)
	}
	if err := b.check(100, 1.01); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("cost over the limit must fail: %v", err)
	}
	if err := b.check(101, 0); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("tokens over the limit must fail: %v", err)
	}
}
