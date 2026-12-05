package cliui

import (
	"testing"

	"github.com/okamyuji/go-llm-agent/internal/llm"
)

func thresholdREPL(model string) *REPL {
	return &REPL{
		model: model,
		opt: Options{
			Registry:   llm.NewRegistry(map[string]llm.Provider{}),
			Compaction: CompactionOptions{Enabled: true, ContextWindowTokens: 32768, TriggerRatio: 0.7},
		},
	}
}

func TestShouldCompact_ClaudeSonnetWaitsForTheAPIDefault(t *testing.T) {
	r := thresholdREPL("anthropic/claude-sonnet-4-6")
	if r.shouldCompact(149_999) {
		t.Fatal("compacted below 150000 on Claude Sonnet")
	}
	if !r.shouldCompact(150_000) {
		t.Fatal("did not compact at 150000 on Claude Sonnet")
	}
}

func TestShouldCompact_ClaudeHaikuWaitsForTheAPIDefault(t *testing.T) {
	r := thresholdREPL("anthropic/claude-haiku-4-5")
	if r.shouldCompact(149_999) {
		t.Fatal("compacted below 150000 on Claude Haiku")
	}
}

func TestShouldCompact_LocalModelKeepsTheConfiguredTrigger(t *testing.T) {
	r := thresholdREPL("llamacpp/gemma")
	if r.shouldCompact(22_936) {
		t.Fatal("compacted below the configured trigger")
	}
	if !r.shouldCompact(22_937) {
		t.Fatal("did not compact at the configured trigger")
	}
}

func TestShouldCompact_ClaudeSonnetKeepsAHigherConfiguredTrigger(t *testing.T) {
	r := thresholdREPL("anthropic/claude-sonnet-4-6")
	r.opt.Compaction.ContextWindowTokens = 1_000_000
	if r.shouldCompact(500_000) {
		t.Fatal("lowered a configured trigger above 150000")
	}
}
