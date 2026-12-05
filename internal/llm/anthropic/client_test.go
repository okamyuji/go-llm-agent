package anthropic_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.uber.org/goleak"

	"github.com/okamyuji/go-llm-agent/internal/llm"
	"github.com/okamyuji/go-llm-agent/internal/llm/anthropic"
)

// TestMain パッケージ全テスト終了時に goroutine リークを検証する
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

func TestChat_Sync(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			t.Fatalf("path=%s", r.URL.Path)
		}
		if r.Header.Get("x-api-key") != "KEY" {
			t.Fatalf("api key header missing")
		}
		if r.Header.Get("anthropic-version") == "" {
			t.Fatalf("version header missing")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"stop_reason": "end_turn",
			"content": []any{
				map[string]any{"type": "text", "text": "hello claude"},
			},
			"usage": map[string]any{"input_tokens": 5, "output_tokens": 7},
		})
	}))
	defer srv.Close()

	cli := anthropic.New(anthropic.Options{BaseURL: srv.URL, APIKey: "KEY"})
	res, err := cli.Chat(context.Background(), llm.ChatRequest{
		Model:    "claude-sonnet-4-6",
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if res.Message.Content != "hello claude" {
		t.Fatalf("content=%q", res.Message.Content)
	}
	if res.Usage.InputTokens != 5 || res.Usage.OutputTokens != 7 {
		t.Fatalf("usage=%+v", res.Usage)
	}
	if res.FinishReason != "end_turn" {
		t.Fatalf("finish reason")
	}
}

// sentBody Chat に req を渡し、API へ送られた本文を返す
func sentBody(t *testing.T, req llm.ChatRequest) map[string]any {
	t.Helper()
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"stop_reason": "end_turn", "content": []any{}})
	}))
	defer srv.Close()
	if _, err := anthropic.New(anthropic.Options{BaseURL: srv.URL, APIKey: "K"}).Chat(context.Background(), req); err != nil {
		t.Fatalf("chat err=%v", err)
	}
	return body
}

var readTool = []llm.ToolSpec{{Name: "fs_read", Description: "read", Schema: json.RawMessage(`{"type":"object"}`)}}

func TestChat_FailedToolResultIsMarkedAsError(t *testing.T) {
	body := sentBody(t, llm.ChatRequest{Model: "x", Messages: []llm.Message{
		{Role: llm.RoleUser, Content: "read"},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "t1", Name: "fs_read", Arguments: json.RawMessage(`{}`)}}},
		{Role: llm.RoleTool, ToolCallID: "t1", Name: "fs_read", Content: "no such file", IsError: true},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "t2", Name: "fs_read", Arguments: json.RawMessage(`{}`)}}},
		{Role: llm.RoleTool, ToolCallID: "t2", Name: "fs_read", Content: "ok"},
	}})
	var flags []any
	for _, m := range body["messages"].([]any) {
		for _, c := range m.(map[string]any)["content"].([]any) {
			if b := c.(map[string]any); b["type"] == "tool_result" {
				flags = append(flags, b["is_error"])
			}
		}
	}
	if len(flags) != 2 || flags[0] != true || flags[1] != nil {
		t.Fatalf("is_error flags=%v, want [true <nil>]", flags)
	}
}

func TestChat_ToolsAskForOneCallPerResponse(t *testing.T) {
	for _, tc := range []struct {
		name   string
		choice *llm.ToolChoice
		want   map[string]any
	}{
		{"unset", nil, map[string]any{"type": "auto", "disable_parallel_tool_use": true}},
		{"auto", &llm.ToolChoice{Mode: "auto"}, map[string]any{"type": "auto", "disable_parallel_tool_use": true}},
		{"none", &llm.ToolChoice{Mode: "none"}, map[string]any{"type": "none"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := sentBody(t, llm.ChatRequest{Model: "x", Tools: readTool, ToolChoice: tc.choice,
				Messages: []llm.Message{{Role: llm.RoleUser, Content: "read"}}})
			got, _ := json.Marshal(body["tool_choice"])
			want, _ := json.Marshal(tc.want)
			if string(got) != string(want) {
				t.Fatalf("tool_choice=%s, want %s", got, want)
			}
		})
	}
}

func TestChat_NoToolsSendsNoToolChoice(t *testing.T) {
	body := sentBody(t, llm.ChatRequest{Model: "x", Messages: []llm.Message{{Role: llm.RoleUser, Content: "hi"}}})
	if _, ok := body["tool_choice"]; ok {
		t.Fatalf("tool_choice sent without tools: %v", body["tool_choice"])
	}
}

func TestStream_ToolCallArgumentsAndUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for _, data := range []string{
			`{"type":"message_start","message":{"usage":{"input_tokens":12,"output_tokens":1}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"t1","name":"fs_read"}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"path\":"}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"\"a.go\"}"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":34}}`,
			`{"type":"message_stop"}`,
		} {
			_, _ = w.Write([]byte("data: " + data + "\n\n"))
		}
	}))
	defer srv.Close()

	stream, err := anthropic.New(anthropic.Options{BaseURL: srv.URL, APIKey: "K"}).Stream(context.Background(), llm.ChatRequest{Model: "x"})
	if err != nil {
		t.Fatalf("stream err=%v", err)
	}
	defer func() { _ = stream.Close() }()

	var args string
	var usage llm.Usage
	for ev, ok := stream.Recv(); ok; ev, ok = stream.Recv() {
		if ev.ToolCall != nil {
			args = string(ev.ToolCall.Arguments)
		}
		if ev.Usage != nil {
			usage = *ev.Usage
		}
	}
	if args != `{"path":"a.go"}` {
		t.Fatalf("args=%s", args)
	}
	if usage.InputTokens != 12 || usage.OutputTokens != 34 {
		t.Fatalf("usage=%+v", usage)
	}
}

func TestStream_SSE(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		events := []string{
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hel"}}`,
			``,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"lo"}}`,
			``,
			`event: message_delta`,
			`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"}}`,
			``,
			`event: message_stop`,
			`data: {"type":"message_stop"}`,
			``,
		}
		for _, line := range events {
			_, _ = w.Write([]byte(line + "\n"))
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer srv.Close()

	cli := anthropic.New(anthropic.Options{BaseURL: srv.URL, APIKey: "K"})
	stream, err := cli.Stream(context.Background(), llm.ChatRequest{Model: "x"})
	if err != nil {
		t.Fatalf("stream err=%v", err)
	}
	defer func() { _ = stream.Close() }()

	var combined string
	var finish string
	for {
		ev, ok := stream.Recv()
		if !ok {
			break
		}
		combined += ev.DeltaText
		if ev.Finish != "" {
			finish = ev.Finish
		}
	}
	if combined != "hello" {
		t.Fatalf("combined=%q", combined)
	}
	if finish != "end_turn" {
		t.Fatalf("finish=%q", finish)
	}
}
