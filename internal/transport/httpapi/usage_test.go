package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/okamyuji/go-llm-agent/internal/billing"
	"github.com/okamyuji/go-llm-agent/internal/config"
	"github.com/okamyuji/go-llm-agent/internal/transport/httpapi"
)

// doGet noctx 対策のため NewRequestWithContext で GET する
func doGet(t *testing.T, url string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, http.NoBody)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	return res
}

// doPost noctx 対策のため NewRequestWithContext で POST する
func doPost(t *testing.T, url string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, http.NoBody)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	return res
}

func TestUsageEndpoint_SessionScope(t *testing.T) {
	cfg := &config.Config{}
	pricing := map[string]billing.Pricing{
		"openai": {InputPerMillionJPY: 1, OutputPerMillionJPY: 1},
	}
	acc := billing.NewAccumulator(billing.Config{Pricing: pricing}, &fakeStore{})
	if _, err := acc.Add(context.Background(), "sess-1", "openai", "gpt", 100_000, 50_000); err != nil {
		t.Fatalf("acc.Add: %v", err)
	}

	srv := httptest.NewServer(httpapi.New(fakeSvc{}, cfg, acc).Handler())
	defer srv.Close()

	res := doGet(t, srv.URL+"/v1/usage?session=sess-1")
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d want 200", res.StatusCode)
	}
	var body struct {
		Scope string `json:"scope"`
		Key   string `json:"key"`
		Total struct {
			InputTokens  int     `json:"input_tokens"`
			OutputTokens int     `json:"output_tokens"`
			CostJPY      float64 `json:"cost_jpy"`
		} `json:"total"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Scope != "session" || body.Key != "sess-1" {
		t.Errorf("scope=%q key=%q", body.Scope, body.Key)
	}
	if body.Total.InputTokens != 100_000 || body.Total.OutputTokens != 50_000 {
		t.Errorf("totals unexpected: %+v", body.Total)
	}
}

func TestUsageEndpoint_DateScope(t *testing.T) {
	cfg := &config.Config{}
	pricing := map[string]billing.Pricing{
		"openai": {InputPerMillionJPY: 1, OutputPerMillionJPY: 1},
	}
	// 集計タイムスタンプを 1 度だけ取得し、acc.Add と /v1/usage クエリの date が
	// UTC 日付境界を跨いだ瞬間にズレない (UTC 真夜中の flaky) ようにする
	base := time.Now().UTC()
	acc := billing.NewAccumulator(billing.Config{Pricing: pricing, Now: func() time.Time { return base }}, &fakeStore{})
	if _, err := acc.Add(context.Background(), "sess-a", "openai", "gpt", 200_000, 100_000); err != nil {
		t.Fatalf("acc.Add: %v", err)
	}

	srv := httptest.NewServer(httpapi.New(fakeSvc{}, cfg, acc).Handler())
	defer srv.Close()

	date := base.Format("2006-01-02")
	res := doGet(t, srv.URL+"/v1/usage?date="+date)
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d want 200", res.StatusCode)
	}
	var body struct {
		Scope string `json:"scope"`
		Key   string `json:"key"`
		Date  string `json:"date"`
		Total struct {
			InputTokens  int     `json:"input_tokens"`
			OutputTokens int     `json:"output_tokens"`
			CostJPY      float64 `json:"cost_jpy"`
		} `json:"total"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Scope != "date" || body.Date != date {
		t.Errorf("scope=%q date=%q want scope=date date=%s", body.Scope, body.Date, date)
	}
	if body.Total.InputTokens != 200_000 || body.Total.OutputTokens != 100_000 {
		t.Errorf("totals unexpected: %+v", body.Total)
	}
}

func TestUsageEndpoint_InvalidDate(t *testing.T) {
	cfg := &config.Config{}
	srv := httptest.NewServer(httpapi.New(fakeSvc{}, cfg, nil).Handler())
	defer srv.Close()

	res := doGet(t, srv.URL+"/v1/usage?date=not-a-date")
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d want 400", res.StatusCode)
	}
}

func TestUsageEndpoint_MissingQueryParams(t *testing.T) {
	cfg := &config.Config{}
	srv := httptest.NewServer(httpapi.New(fakeSvc{}, cfg, nil).Handler())
	defer srv.Close()

	res := doGet(t, srv.URL+"/v1/usage")
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d want 400", res.StatusCode)
	}
}

func TestUsageEndpoint_PostRejected(t *testing.T) {
	cfg := &config.Config{}
	srv := httptest.NewServer(httpapi.New(fakeSvc{}, cfg, nil).Handler())
	defer srv.Close()

	res := doPost(t, srv.URL+"/v1/usage")
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d want 405", res.StatusCode)
	}
}

// fakeStore Accumulator 専用の最小モック
// Append と Query 系を並行で叩くテストでも race-free になるよう sync.RWMutex で保護する
// unreadableStore 日付の読み出しに失敗する Store
type unreadableStore struct{ fakeStore }

func (*unreadableStore) QueryDate(context.Context, string) ([]billing.Snapshot, error) {
	return nil, errors.New("read boom /secret/path")
}

// TestUsageEndpoint_DateScopeStoreUnreadable 記録を読めないとき、0 を 200 で返さず、内部の文言を出さずに 500 を返すことを検証する
func TestUsageEndpoint_DateScopeStoreUnreadable(t *testing.T) {
	acc := billing.NewAccumulator(billing.Config{}, &unreadableStore{})
	srv := httptest.NewServer(httpapi.New(fakeSvc{}, &config.Config{}, acc).Handler())
	defer srv.Close()

	res := doGet(t, srv.URL+"/v1/usage?date=2026-05-23")
	defer func() { _ = res.Body.Close() }()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusInternalServerError || strings.Contains(string(body), "boom") {
		t.Fatalf("status = %d body = %q, want 500 without internal detail", res.StatusCode, body)
	}
}

type fakeStore struct {
	mu    sync.RWMutex
	items []billing.Snapshot
}

func (s *fakeStore) Append(_ context.Context, snap billing.Snapshot) error {
	s.mu.Lock()
	s.items = append(s.items, snap)
	s.mu.Unlock()
	return nil
}
func (s *fakeStore) QuerySession(_ context.Context, id string) ([]billing.Snapshot, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []billing.Snapshot
	for _, it := range s.items {
		if it.SessionID == id {
			out = append(out, it)
		}
	}
	return out, nil
}
func (s *fakeStore) QueryDate(_ context.Context, date string) ([]billing.Snapshot, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if date == "" {
		// 内部スライスを直接返すと呼び出し側がロック外で読み書きしうるため、コピーを返す
		cp := append([]billing.Snapshot(nil), s.items...)
		return cp, nil
	}
	var out []billing.Snapshot
	for _, it := range s.items {
		if it.At.UTC().Format("2006-01-02") == date {
			out = append(out, it)
		}
	}
	return out, nil
}
