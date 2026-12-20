package billing

import (
	"context"
	"errors"
	"log/slog"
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
	if got := acc.DailyTotal("2026-05-23").InputTokens; got != 1600 {
		t.Fatalf("daily total = %d, want 1600", got)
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
	if len(store.items) != 0 || acc.DailyTotal("2026-05-23").InputTokens != 0 {
		t.Fatalf("nothing may be recorded when the totals cannot be restored: %+v", store.items)
	}
}

// unreadableStore 追記はできるが読み出しに失敗する Store
type unreadableStore struct{ memoryStore }

func (*unreadableStore) QueryDate(context.Context, string) ([]Snapshot, error) {
	return nil, errors.New("read boom")
}

// TestSumSnapshots 入力、出力、費用をそれぞれ足し、識別の項目は最後の記録のものを残すことを検証する
func TestSumSnapshots(t *testing.T) {
	t.Parallel()
	got := sumSnapshots([]Snapshot{
		{SessionID: "s", Model: "a", InputTokens: 1, OutputTokens: 2, CostJPY: 0.5},
		{SessionID: "s", Model: "b", InputTokens: 10, OutputTokens: 20, CostJPY: 1.25},
	})
	if got.InputTokens != 11 || got.OutputTokens != 22 || got.CostJPY != 1.75 || got.Model != "b" {
		t.Fatalf("got %+v", got)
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
	if got := NewAccumulator(cfg, store).DailyTotal("2026-05-23").InputTokens; got != 42 {
		t.Fatalf("daily total right after restart = %d, want 42", got)
	}
}

// TestDailyTotalWarnsOnlyWhenRestoreFails 読み直しに失敗したときだけ警告を出すことを検証する。
// slog の既定を差し替えるので t.Parallel にしない
func TestDailyTotalWarnsOnlyWhenRestoreFails(t *testing.T) {
	var buf strings.Builder
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	cfg := Config{Now: fixedNow("2026-05-23")}
	NewAccumulator(cfg, newMemoryStore()).DailyTotal("2026-05-23")
	if buf.Len() != 0 {
		t.Fatalf("a readable store must not warn: %s", buf.String())
	}
	if got := NewAccumulator(cfg, &unreadableStore{}).DailyTotal("2026-05-23"); got != (Snapshot{}) {
		t.Fatalf("got %+v", got)
	}
	if !strings.Contains(buf.String(), "not restored") {
		t.Fatalf("an unreadable store must warn: %q", buf.String())
	}
}
