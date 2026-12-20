// Package billing トークン使用量とコストの集計を提供する
// agent loop からの呼び出しでセッション単位/日次の合計を蓄積し、
// 設定された予算上限の超過を ErrBudgetExceeded で通知する
package billing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"
)

// Pricing 1 プロバイダーあたりの単価設定
// InputPerMillionJPY が入力トークン、OutputPerMillionJPY が出力トークンの
// 1,000,000 トークンあたり円換算単価
type Pricing struct {
	InputPerMillionJPY  float64
	OutputPerMillionJPY float64
}

// Budget 予算上限
// 0 のフィールドは無制限として扱う
type Budget struct {
	SessionMaxTokens int
	DailyMaxCostJPY  float64
}

// Snapshot 1 回の Add の結果と永続化レコードを兼ねる
type Snapshot struct {
	SessionID    string    `json:"session_id"`
	Provider     string    `json:"provider"`
	Model        string    `json:"model"`
	InputTokens  int       `json:"input_tokens"`
	OutputTokens int       `json:"output_tokens"`
	CostJPY      float64   `json:"cost_jpy"`
	At           time.Time `json:"at"`
}

// Config Accumulator の依存設定
type Config struct {
	Pricing map[string]Pricing
	Budget  Budget
	Now     func() time.Time
}

// Store 永続化バックエンドの抽象
type Store interface {
	Append(ctx context.Context, s Snapshot) error
	QuerySession(ctx context.Context, sessionID string) ([]Snapshot, error)
	QueryDate(ctx context.Context, date string) ([]Snapshot, error)
}

// Accumulator トークン集計の公開インターフェース
type Accumulator interface {
	Add(ctx context.Context, sessionID, providerName, model string, in, out int) (Snapshot, error)
	SessionTotal(sessionID string) Snapshot
	DailyTotal(date string) Snapshot
}

// ErrBudgetExceeded 予算超過を示すセンチネルエラー
var ErrBudgetExceeded = errors.New("billing: budget exceeded")

// ErrInvalidTokenCount 負のトークン数が渡された場合のセンチネルエラー
// 負数はランタイムで予算判定や累計値を破壊するため Add 段階で拒否する
var ErrInvalidTokenCount = errors.New("billing: token count must be non-negative")

// accumulator Accumulator の実装
// 集計はメモリ上に保持し、永続化は Store に委譲する
// SessionTotal は RWMutex の RLock を使う。Add と、日付を読み直す DailyTotal は Lock を取る
type accumulator struct {
	cfg   Config
	store Store

	mu        sync.RWMutex
	sessions  map[string]Snapshot
	dailyCost map[string]float64
	daily     map[string]Snapshot
	// restored Store から日ごとの累計を読み直し済みの日付
	restored map[string]bool
}

// NewAccumulator Accumulator を構築する
// Config.Now が nil のとき time.Now で代替する
// store が nil のときは Add 時の panic を防ぐため no-op の nopStore を採用する
// production の wiring ミスで永続化が消える事故を表面化させるため、フォールバック時には
// slog.Warn を一度だけ出してオペレータに気付かせる
// 呼び出し側で永続化が不要な場合 (テスト用途等) は明示的に NewNopStore() を渡すのが望ましい
func NewAccumulator(cfg Config, store Store) Accumulator {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if store == nil {
		slog.Warn("billing: nil store passed to NewAccumulator, persistence disabled")
		store = nopStore{}
	}
	return &accumulator{
		cfg:       cfg,
		store:     store,
		sessions:  map[string]Snapshot{},
		dailyCost: map[string]float64{},
		daily:     map[string]Snapshot{},
		restored:  map[string]bool{},
	}
}

// nopStore Append/Query を何もせず返すフォールバック実装
// nil Store が渡されたときに nil panic を防ぐためだけに使う
type nopStore struct{}

func (nopStore) Append(context.Context, Snapshot) error                   { return nil }
func (nopStore) QuerySession(context.Context, string) ([]Snapshot, error) { return nil, nil }
func (nopStore) QueryDate(context.Context, string) ([]Snapshot, error)    { return nil, nil }

// Add 1 回の LLM 呼び出しのトークンを集計し、Store に永続化する
// 予算超過時も使われたトークンは記録してから、Snapshot を返さず ErrBudgetExceeded を返す。
// 予算判定・状態更新・store.Append を a.mu 内で一貫処理して同時呼び出しのレースを防ぐ。
// store.Append 失敗時は同じロック保持中に in-memory aggregate を巻き戻して divergence を防ぐ
func (a *accumulator) Add(ctx context.Context, sessionID, providerName, model string, in, out int) (Snapshot, error) {
	if in < 0 || out < 0 {
		return Snapshot{}, fmt.Errorf("%w: in=%d out=%d", ErrInvalidTokenCount, in, out)
	}
	now := a.cfg.Now().UTC()
	date := now.Format("2006-01-02")
	cost := computeCostJPY(a.cfg.Pricing[providerName], in, out)

	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.restore(ctx, date); err != nil {
		return Snapshot{}, fmt.Errorf("billing restore: %w", err)
	}

	// 失敗時に完全に巻き戻すための直前状態のスナップショットを保持する
	// At / SessionID / Provider / Model などフィールド単位の partial 戻しでは
	// 初回 Add 失敗時にゼロ値ではなく中途半端な状態が残ったままになる
	prevSess, sessExisted := a.sessions[sessionID]
	prevDaily, dailyExisted := a.daily[date]
	prevDailyCost, dailyCostExisted := a.dailyCost[date]

	sessSoFar := prevSess
	// int64 で計算し、int overflow による予算チェックすり抜けを防ぐ
	// 32bit プラットフォームでも安全に評価でき、超過時は MaxInt 越えとして即拒否する
	projected64 := int64(sessSoFar.InputTokens) + int64(sessSoFar.OutputTokens) + int64(in) + int64(out)
	if projected64 > int64(math.MaxInt) {
		return Snapshot{}, fmt.Errorf("billing: token count overflow (in=%d out=%d session_so_far=%d)", in, out, sessSoFar.InputTokens+sessSoFar.OutputTokens)
	}
	projectedTokens := int(projected64)
	projectedDailyCost := prevDailyCost + cost
	exceeded := a.cfg.Budget.check(projectedTokens, projectedDailyCost)

	snap := Snapshot{
		SessionID:    sessionID,
		Provider:     providerName,
		Model:        model,
		InputTokens:  in,
		OutputTokens: out,
		CostJPY:      cost,
		At:           now,
	}

	sessSoFar.SessionID = sessionID
	sessSoFar.Provider = providerName
	sessSoFar.Model = model
	sessSoFar.InputTokens += in
	sessSoFar.OutputTokens += out
	sessSoFar.CostJPY += cost
	sessSoFar.At = now
	a.sessions[sessionID] = sessSoFar

	dailySoFar := prevDaily
	dailySoFar.InputTokens += in
	dailySoFar.OutputTokens += out
	dailySoFar.CostJPY += cost
	dailySoFar.At = now
	a.daily[date] = dailySoFar
	a.dailyCost[date] = projectedDailyCost

	if err := a.store.Append(ctx, snap); err != nil {
		// 永続化失敗時は in-memory aggregate を直前状態に完全に巻き戻す
		// At / SessionID / Provider / Model も同時に戻すため、prev スナップショットを使う
		if sessExisted {
			a.sessions[sessionID] = prevSess
		} else {
			delete(a.sessions, sessionID)
		}
		if dailyExisted {
			a.daily[date] = prevDaily
		} else {
			delete(a.daily, date)
		}
		if dailyCostExisted {
			a.dailyCost[date] = prevDailyCost
		} else {
			delete(a.dailyCost, date)
		}
		return Snapshot{}, fmt.Errorf("billing append: %w", err)
	}
	if exceeded != nil {
		return Snapshot{}, exceeded
	}
	return snap, nil
}

// restore 日付を初めて扱うときに、Store の記録からその日の累計を読み直す。
// agent run は呼び出しごとに新しいプロセスなので、読み直さないと日ごとの予算が実行のたびに 0 へ戻る。
// セッションの累計は読み直さない。agent run はどの実行も "default" セッションで記録するため、
// 読み直すと session_max_tokens が全実行の合計と比べられる。a.mu を持って呼ぶ
// shortcut: FileStore の Query はファイル全体を読む。記録が大きくなり日付の変わり目で遅くなったら、日付ごとの集計を持つ
func (a *accumulator) restore(ctx context.Context, date string) error {
	if a.restored[date] {
		return nil
	}
	snaps, err := a.store.QueryDate(ctx, date)
	if err != nil {
		return err
	}
	total := sumSnapshots(snaps)
	a.daily[date] = total
	a.dailyCost[date] = total.CostJPY
	a.restored[date] = true
	return nil
}

// sumSnapshots 記録を足し上げる。識別の項目は最後の記録のものを残す
func sumSnapshots(snaps []Snapshot) Snapshot {
	var t Snapshot
	for _, s := range snaps {
		in, out, cost := t.InputTokens+s.InputTokens, t.OutputTokens+s.OutputTokens, t.CostJPY+s.CostJPY
		t = s
		t.InputTokens, t.OutputTokens, t.CostJPY = in, out, cost
	}
	return t
}

// check 記録後の累計が上限を超えるなら ErrBudgetExceeded を包んだエラーを返す。0 の上限は無制限
func (b Budget) check(tokens int, dailyCost float64) error {
	if b.SessionMaxTokens > 0 && tokens > b.SessionMaxTokens {
		return fmt.Errorf("%w: session tokens %d > %d", ErrBudgetExceeded, tokens, b.SessionMaxTokens)
	}
	if b.DailyMaxCostJPY > 0 && dailyCost > b.DailyMaxCostJPY {
		return fmt.Errorf("%w: daily cost %.2f > %.2f", ErrBudgetExceeded, dailyCost, b.DailyMaxCostJPY)
	}
	return nil
}

// SessionTotal セッション単位の累計を返す。未存在のセッションはゼロ値
// 読み取り経路なので RLock を使い、複数の集計クエリを並行して捌けるようにする
func (a *accumulator) SessionTotal(sessionID string) Snapshot {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.sessions[sessionID]
}

// DailyTotal 日付単位の累計を返す。未存在の日付はゼロ値
// 初めて見る日付は Store から読み直すので Lock を取る。serve を再起動した直後の /v1/usage が 0 を返さないようにする
func (a *accumulator) DailyTotal(date string) Snapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.restore(context.Background(), date); err != nil {
		slog.Warn("billing: daily total not restored from the store", "date", date, "err", err)
	}
	return a.daily[date]
}

// computeCostJPY 単価とトークン数から円コストを算出する
func computeCostJPY(p Pricing, in, out int) float64 {
	const million = 1_000_000.0
	return float64(in)/million*p.InputPerMillionJPY + float64(out)/million*p.OutputPerMillionJPY
}
