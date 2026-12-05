package agent_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/okamyuji/go-llm-agent/internal/agent"
	"github.com/okamyuji/go-llm-agent/internal/llm"
	"github.com/okamyuji/go-llm-agent/internal/tool"
)

type anthropicProvider struct{ *fakeProvider }

func (anthropicProvider) Name() string { return "anthropic" }

func runWithEnricher(t *testing.T, p llm.Provider) int {
	t.Helper()
	calls := 0
	svc := agent.New(fakeReg{p: p}, tool.NewRegistry(nil, nil), agent.WithContextEnricher(
		func(_ context.Context, msgs []llm.Message) ([]llm.Message, error) {
			calls++
			return msgs, nil
		}))
	out := make(chan agent.Event, 16)
	err := svc.Run(context.Background(), agent.Input{
		Model:       "m",
		Messages:    []llm.Message{{Role: llm.RoleUser, Content: "hi"}},
		MaxToolHops: 1,
	}, out)
	close(out)
	if err != nil {
		t.Fatalf("run err=%v", err)
	}
	return calls
}

func TestRun_EnricherSkippedForClaude(t *testing.T) {
	p := anthropicProvider{&fakeProvider{streams: [][]llm.StreamEvent{{{DeltaText: "ok"}}}}}
	if n := runWithEnricher(t, p); n != 0 {
		t.Fatalf("enricher called %d times for Claude, want 0", n)
	}
}

func TestRun_EnricherAppliedForLocalModel(t *testing.T) {
	p := &fakeProvider{streams: [][]llm.StreamEvent{{{DeltaText: "ok"}}}}
	if n := runWithEnricher(t, p); n != 1 {
		t.Fatalf("enricher called %d times for a local model, want 1", n)
	}
}

func TestRun_FailedToolResultCarriesIsError(t *testing.T) {
	failCalls := 0
	prov := &fakeProvider{streams: [][]llm.StreamEvent{
		{{ToolCall: &llm.ToolCall{ID: "t1", Name: "fail", Arguments: json.RawMessage(`{}`)}}},
		{{DeltaText: "done"}},
	}}
	tools := tool.NewRegistry([]tool.Tool{namedTool{name: "fail", content: "boom", isError: true, calls: &failCalls}}, []string{"fail"})
	svc := agent.New(fakeReg{p: prov}, tools)
	out := make(chan agent.Event, 16)
	err := svc.Run(context.Background(), agent.Input{
		Model:       "m",
		Messages:    []llm.Message{{Role: llm.RoleUser, Content: "go"}},
		MaxToolHops: 3,
	}, out)
	close(out)
	if err != nil {
		t.Fatalf("run err=%v", err)
	}
	if len(prov.requests) != 2 {
		t.Fatalf("requests=%d, want 2", len(prov.requests))
	}
	msgs := prov.requests[1].Messages
	last := msgs[len(msgs)-1]
	if last.Role != llm.RoleTool || !last.IsError {
		t.Fatalf("last message=%+v, want a tool result with IsError", last)
	}
}
