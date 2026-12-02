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
