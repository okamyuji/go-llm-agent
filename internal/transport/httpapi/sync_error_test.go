package httpapi_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/okamyuji/go-llm-agent/internal/agent"
	"github.com/okamyuji/go-llm-agent/internal/billing"
	"github.com/okamyuji/go-llm-agent/internal/config"
	"github.com/okamyuji/go-llm-agent/internal/transport/httpapi"
)

// errService Run で決まったエラーを EventError として送る偽実装
type errService struct{ err error }

func (e errService) Run(_ context.Context, _ agent.Input, out chan<- agent.Event) error {
	out <- agent.Event{Kind: agent.EventError, Err: e.err}
	return e.err
}

// TestSyncChatHidesInternalErrors 同期応答のエラー本文に、内部のパスなどを含むエラー文字列を出さないことを検証する。
// 予算超過だけは、利用者が対処できるようにそれと分かる文言を返す
func TestSyncChatHidesInternalErrors(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		wantCode int
		want     string
	}{
		{"internal", errors.New("billing restore: open /secret/path/billing.jsonl: permission denied"), http.StatusBadGateway, "agent run failed"},
		{"budget", fmt.Errorf("%w: session tokens 9 > 1", billing.ErrBudgetExceeded), http.StatusTooManyRequests, "budget exceeded"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{DefaultModel: "fake/m", Providers: map[string]config.ProviderConfig{"fake": {}}}
			srv := httptest.NewServer(httpapi.New(errService{tc.err}, cfg, nil).Handler())
			defer srv.Close()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/v1/chat/completions",
				bytes.NewBufferString(`{"model":"m","messages":[{"role":"user","content":"x"}]}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = res.Body.Close() }()
			body, _ := io.ReadAll(res.Body)
			if res.StatusCode != tc.wantCode || !strings.Contains(string(body), tc.want) || strings.Contains(string(body), "/secret/") {
				t.Fatalf("status=%d body=%q", res.StatusCode, body)
			}
		})
	}
}
