package claudecode

import "testing"

// result.modelUsage (camelCase, keyed by model id) is parsed into
// Result.ModelUsage; it is the only place an advisor model's tokens appear.
func TestDecoderParsesModelUsage(t *testing.T) {
	a := &attempt{}
	d := decoder{onEvent: func(Event) {}, attempt: a}
	line := `{"type":"result","subtype":"success","is_error":false,"result":"done","total_cost_usd":0.61,"num_turns":3,"session_id":"s",` +
		`"usage":{"input_tokens":10,"output_tokens":20,"cache_read_input_tokens":30,"cache_creation_input_tokens":40},` +
		`"modelUsage":{` +
		`"claude-opus-5-5":{"inputTokens":129586,"outputTokens":292,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"webSearchRequests":0,"costUSD":0.524184,"contextWindow":200000},` +
		`"claude-sonnet-5":{"inputTokens":7,"outputTokens":8,"cacheReadInputTokens":9,"cacheCreationInputTokens":11,"costUSD":0.01}}}`
	if !d.handle([]byte(line)) {
		t.Fatal("result line not handled")
	}
	res := a.result
	if res == nil {
		t.Fatal("no result")
	}
	if res.Usage != (Usage{InputTokens: 10, OutputTokens: 20, CacheReadTokens: 30, CacheWriteTokens: 40}) {
		t.Fatalf("usage = %+v", res.Usage)
	}
	if len(res.ModelUsage) != 2 {
		t.Fatalf("modelUsage = %+v, want 2 models", res.ModelUsage)
	}
	opus := res.ModelUsage["claude-opus-5-5"]
	if opus.InputTokens != 129586 || opus.OutputTokens != 292 || opus.CostUSD != 0.524184 {
		t.Fatalf("opus = %+v", opus)
	}
	sonnet := res.ModelUsage["claude-sonnet-5"]
	if sonnet.Usage != (Usage{InputTokens: 7, OutputTokens: 8, CacheReadTokens: 9, CacheWriteTokens: 11}) || sonnet.CostUSD != 0.01 {
		t.Fatalf("sonnet = %+v", sonnet)
	}
}

func TestDecoderWithoutModelUsage(t *testing.T) {
	a := &attempt{}
	d := decoder{onEvent: func(Event) {}, attempt: a}
	d.handle([]byte(`{"type":"result","subtype":"success","is_error":false,"result":"done","usage":{"input_tokens":1,"output_tokens":2}}`))
	if a.result == nil || a.result.ModelUsage != nil {
		t.Fatalf("result = %+v, want nil ModelUsage", a.result)
	}
}

// On --resume the CLI reports cost and modelUsage summed over the session: Run
// reports only this invocation's share.
func TestPerInvocationSubtractsSessionTotals(t *testing.T) {
	dir := t.TempDir()
	first := &Result{CostUSD: 0.5, ModelUsage: map[string]ModelUsage{
		"m": {Usage: Usage{InputTokens: 2, OutputTokens: 4, CacheReadTokens: 649}, CostUSD: 0.5},
	}}
	perInvocation(dir, "s", first)
	if first.CostUSD != 0.5 || first.ModelUsage["m"].OutputTokens != 4 {
		t.Fatalf("first run changed: %+v", first)
	}
	second := &Result{CostUSD: 0.75, ModelUsage: map[string]ModelUsage{
		"m":   {Usage: Usage{InputTokens: 4, OutputTokens: 8, CacheReadTokens: 4173}, CostUSD: 0.6},
		"adv": {Usage: Usage{InputTokens: 100, OutputTokens: 9}, CostUSD: 0.15},
	}}
	perInvocation(dir, "s", second)
	if second.CostUSD != 0.25 {
		t.Errorf("cost = %v, want 0.25", second.CostUSD)
	}
	if got := second.ModelUsage["m"].Usage; got != (Usage{InputTokens: 2, OutputTokens: 4, CacheReadTokens: 3524}) {
		t.Errorf("main model delta = %+v", got)
	}
	if got := second.ModelUsage["adv"].Usage; got != (Usage{InputTokens: 100, OutputTokens: 9}) {
		t.Errorf("new model = %+v", got)
	}
	// A session started afresh reports totals below the snapshot: taken as is.
	fresh := &Result{CostUSD: 0.1, ModelUsage: map[string]ModelUsage{"m": {Usage: Usage{InputTokens: 1, OutputTokens: 1}, CostUSD: 0.1}}}
	perInvocation(dir, "s", fresh)
	if fresh.CostUSD != 0.1 || fresh.ModelUsage["m"].InputTokens != 1 {
		t.Errorf("fresh session = %+v", fresh)
	}
}
