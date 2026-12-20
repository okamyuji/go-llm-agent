package billing

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// TestAccumulator_RestoresDailyTotalFromStore 作り直した Accumulator が、同じ Store の記録から日ごとの累計を引き継ぐことを検証する。
// agent run は呼び出しごとに新しいプロセスなので、引き継がないと日ごとの予算が実行のたびに 0 へ戻る。
// セッションの累計は引き継がない。agent run はどの実行も "default" セッションで記録するので、
// 引き継ぐと session_max_tokens が全実行の合計と比べられてしまう
func TestAccumulator_RestoresDailyTotalFromStore(t *testing.T) {
	t.Parallel()
	pricing := map[string]Pricing{"openai": {InputPerMillionJPY: 1000, OutputPerMillionJPY: 1000}}
	cfg := Config{Pricing: pricing, Budget: Budget{SessionMaxTokens: 1500, DailyMaxCostJPY: 1.0}, Now: fixedNow("2026-05-23")}
	store := newMemoryStore()
	ctx := context.Background()
	if _, err := NewAccumulator(cfg, store).Add(ctx, "default", "openai", "gpt", 900, 0); err != nil {
		t.Fatalf("first run: %v", err)
	}

	acc := NewAccumulator(cfg, store)
	if _, err := acc.Add(ctx, "default", "openai", "gpt", 700, 0); !errors.Is(err, ErrBudgetExceeded) || !strings.Contains(err.Error(), "daily cost") {
		t.Fatalf("daily budget must count the earlier run, got %v", err)
	}
	if got, _ := acc.DailyTotal("2026-05-23"); got.InputTokens != 1600 {
		t.Fatalf("daily total = %d, want 1600", got.InputTokens)
	}
	if got := acc.SessionTotal("default").InputTokens; got != 700 {
		t.Fatalf("session total = %d, want 700 (this process only)", got)
	}
}

// TestAccumulator_RestoreFailurePropagates Store を読めないときは、0 から数え直さずにエラーを返すことを検証する
func TestAccumulator_RestoreFailurePropagates(t *testing.T) {
	t.Parallel()
	store := &unreadableStore{}
	acc := NewAccumulator(Config{Now: fixedNow("2026-05-23")}, store)
	if _, err := acc.Add(context.Background(), "s", "openai", "gpt", 1, 0); err == nil {
		t.Fatal("unreadable store must be an error")
	}
	if got, _ := acc.DailyTotal("2026-05-23"); len(store.items) != 0 || got.InputTokens != 0 {
		t.Fatalf("nothing may be recorded when the totals cannot be restored: %+v", store.items)
	}
}

// unreadableStore 追記はできるが読み出しに失敗する Store
type unreadableStore struct{ memoryStore }

func (*unreadableStore) QueryDate(context.Context, string) ([]Snapshot, error) {
	return nil, errors.New("read boom")
}

// TestSumSnapshots 入力、出力、費用を足し、識別の項目は持たず、At は最後の記録に合わせることを検証する
func TestSumSnapshots(t *testing.T) {
	t.Parallel()
	last := fixedNow("2026-05-23")()
	got := sumSnapshots([]Snapshot{
		{SessionID: "s", Provider: "p", Model: "a", InputTokens: 1, OutputTokens: 2, CostJPY: 0.5},
		{SessionID: "s", Provider: "p", Model: "b", InputTokens: 10, OutputTokens: 20, CostJPY: 1.25, At: last},
	})
	want := Snapshot{InputTokens: 11, OutputTokens: 22, CostJPY: 1.75, At: last}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if empty := sumSnapshots(nil); empty != (Snapshot{}) {
		t.Fatalf("no snapshots must sum to zero: %+v", empty)
	}
}

// TestDailyTotalRestoresBeforeFirstAdd 作り直した直後の DailyTotal が、Add を待たずに記録の累計を返すことを検証する。
// serve を再起動した直後の /v1/usage?date= が 0 を返さないようにする
func TestDailyTotalRestoresBeforeFirstAdd(t *testing.T) {
	t.Parallel()
	cfg := Config{Now: fixedNow("2026-05-23")}
	store := newMemoryStore()
	if _, err := NewAccumulator(cfg, store).Add(context.Background(), "s", "openai", "gpt", 42, 0); err != nil {
		t.Fatal(err)
	}
	got, err := NewAccumulator(cfg, store).DailyTotal("2026-05-23")
	if err != nil || got.InputTokens != 42 || got.SessionID != "" || got.Provider != "" || got.Model != "" {
		t.Fatalf("daily total right after restart = %+v (%v), want 42 tokens and no identity fields", got, err)
	}
}

// TestDailyTotalReturnsRestoreError 読み直しに失敗したときだけエラーを返し、0 を成功として返さないことを検証する
func TestDailyTotalReturnsRestoreError(t *testing.T) {
	t.Parallel()
	cfg := Config{Now: fixedNow("2026-05-23")}
	if _, err := NewAccumulator(cfg, newMemoryStore()).DailyTotal("2026-05-23"); err != nil {
		t.Fatalf("a readable store must not fail: %v", err)
	}
	if _, err := NewAccumulator(cfg, &unreadableStore{}).DailyTotal("2026-05-23"); err == nil {
		t.Fatal("an unreadable store must return an error")
	}
}
