package llmrec

import (
	"context"
	"testing"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/transcript"
)

func TestRecordExternalMetersTokensOnceAndEveryTurn(t *testing.T) {
	var calls int
	var sum llm.Usage
	ctx := WithUsageSink(transcript.WithSessionID(context.Background(), "exp1-worker-i3"), func(u llm.Usage) {
		calls++
		sum.Add(u)
	})
	RecordExternal(ctx, nil, "claude-opus-5-5", "claude-code", llm.Usage{InputTokens: 100, OutputTokens: 40, CacheReadTokens: 900}, 4, 1200, "ok")
	if calls != 4 {
		t.Errorf("sink calls = %d, want 4 (one per turn)", calls)
	}
	if sum.InputTokens != 100 || sum.OutputTokens != 40 || sum.CacheReadTokens != 900 {
		t.Errorf("summed usage = %+v, want the run total once", sum)
	}
}

// A run with an advisor meters one row per model: the sink sees every model's
// tokens once, and the run's turns once in total (not once per model).
func TestRecordExternalModelsMetersEachModelOnce(t *testing.T) {
	var calls int
	var sum llm.Usage
	ctx := WithUsageSink(transcript.WithSessionID(context.Background(), "exp1-worker-i3"), func(u llm.Usage) {
		calls++
		sum.Add(u)
	})
	RecordExternalModels(ctx, nil, "claude-code", map[string]llm.Usage{
		"claude-sonnet-5": {InputTokens: 100, OutputTokens: 40},
		"claude-opus-5-5": {InputTokens: 5000, OutputTokens: 300},
	}, "claude-sonnet-5", 4, 1200, "ok")
	if calls != 4 {
		t.Errorf("sink calls = %d, want 4 (turns counted once across models)", calls)
	}
	if sum.InputTokens != 5100 || sum.OutputTokens != 340 {
		t.Errorf("summed usage = %+v, want both models once", sum)
	}

	// More models than turns: one call per model row, no padding.
	calls, sum = 0, llm.Usage{}
	RecordExternalModels(ctx, nil, "claude-code", map[string]llm.Usage{
		"a": {InputTokens: 1}, "b": {InputTokens: 2}, "c": {InputTokens: 3},
	}, "b", 1, 10, "ok")
	if calls != 3 || sum.InputTokens != 6 {
		t.Errorf("calls = %d sum = %+v, want 3 calls and 6 input tokens", calls, sum)
	}
}
