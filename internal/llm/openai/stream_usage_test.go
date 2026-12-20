package openai_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/okamyuji/go-llm-agent/internal/llm"
	"github.com/okamyuji/go-llm-agent/internal/llm/openai"
)

// TestStreamRequestsUsage ストリームの要求だけが stream_options.include_usage を送る。
// 無いと OpenAI と llama-server (b13489 以降) はストリームで usage を返さない。非ストリームに付けると OpenAI は 400 を返す。
func TestStreamRequestsUsage(t *testing.T) {
	var opts []any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		opts = append(opts, body["stream_options"])
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"x"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()
	c := openai.New(openai.Options{BaseURL: srv.URL, APIKey: "K"})
	req := llm.ChatRequest{Model: "m", Messages: []llm.Message{{Role: llm.RoleUser, Content: "hi"}}}
	if st, err := c.Stream(context.Background(), req); err == nil {
		_ = st.Close()
	}
	_, _ = c.Chat(context.Background(), req)
	want := []any{map[string]any{"include_usage": true}, nil}
	if !reflect.DeepEqual(opts, want) {
		t.Fatalf("stream_options per request = %v, want %v", opts, want)
	}
}
