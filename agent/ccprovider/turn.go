package ccprovider

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Autumn-27/norma/llm"
)

// turn is one completed model turn as returned to norma.
type turn struct {
	events     []llm.StreamEvent // as yielded, for a cached repeat
	msg        llm.Message       // what norma's accumulator rebuilds from events
	stopReason string
	usage      llm.Usage
}

// errConsumerStopped means norma stopped reading the stream mid-turn.
var errConsumerStopped = errors.New("claude-code: stream consumer stopped")

// wire shapes of the Anthropic stream events the CLI forwards with
// --include-partial-messages.
type wireUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
}

func (w *wireUsage) usage() llm.Usage {
	if w == nil {
		return llm.Usage{}
	}
	return llm.Usage{InputTokens: w.InputTokens, OutputTokens: w.OutputTokens, CacheReadTokens: w.CacheReadInputTokens, CacheWriteTokens: w.CacheCreationInputTokens}
}

type wireEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message *struct {
		ID    string     `json:"id"`
		Model string     `json:"model"`
		Usage *wireUsage `json:"usage"`
	} `json:"message"`
	ContentBlock *struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
		Text string `json:"text"`
	} `json:"content_block"`
	Delta *struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage *wireUsage `json:"usage"`
}

type wireAssistant struct {
	ID    string     `json:"id"`
	Usage *wireUsage `json:"usage"`
}

// maxUsage keeps the larger value of each field: message_start and
// message_delta both report usage for the same API call.
func maxUsage(a, b llm.Usage) llm.Usage {
	return llm.Usage{
		InputTokens:      max(a.InputTokens, b.InputTokens),
		OutputTokens:     max(a.OutputTokens, b.OutputTokens),
		CacheReadTokens:  max(a.CacheReadTokens, b.CacheReadTokens),
		CacheWriteTokens: max(a.CacheWriteTokens, b.CacheWriteTokens),
	}
}

// blockKind classifies a content block of the current message.
type blockKind int

const (
	blockSkip blockKind = iota // thinking, server tools, non-ARTEX tools
	blockText
	blockTool
)

// readTurn consumes the process's stream until the end of the model turn and
// yields norma stream events. A turn ends at message_stop after a
// message_delta that carried a stop reason. A tool_use stop whose message has
// no ARTEX tool (nothing norma could run) does not end the turn: the CLI
// handles it and the model continues within the same request.
//
// usageSeen dedupes usage by API message id across the session's turns.
func readTurn(ctx context.Context, p *proc, usageSeen map[string]bool, yield func(llm.StreamEvent) bool) (*turn, error) {
	t := &turn{}
	acc := llm.NewAccumulator()
	emit := func(ev llm.StreamEvent) bool {
		acc.Add(ev)
		t.events = append(t.events, ev)
		return yield(ev)
	}
	started := false
	var (
		msgID      string
		msgUsage   llm.Usage
		stopReason string
		artexTools int
		blocks     = map[int]blockKind{}
	)
	perMsg := map[string]llm.Usage{} // usage of messages in this turn, by id
	var order []string
	note := func(id string, u llm.Usage) {
		if id == "" || usageSeen[id] {
			return
		}
		if _, ok := perMsg[id]; !ok {
			order = append(order, id)
		}
		perMsg[id] = maxUsage(perMsg[id], u)
	}
	for {
		ln, err := p.next(ctx)
		if err != nil {
			if errors.Is(err, errExited) {
				text, _ := p.failure()
				return nil, ClassifyFailure(text)
			}
			return nil, err
		}
		switch ln.Type {
		case "result":
			// The process finished without a turn end we could return.
			text, _ := p.failure()
			if !ln.IsError && strings.TrimSpace(text) == "" {
				text = "the run ended without a model reply"
			}
			return nil, ClassifyFailure(text)
		case "assistant":
			if ln.ParentToolUseID != nil && *ln.ParentToolUseID != "" {
				continue
			}
			// Fallback usage when the stream events carried none.
			var m wireAssistant
			if json.Unmarshal(ln.Message, &m) == nil && m.Usage != nil {
				if _, ok := perMsg[m.ID]; !ok {
					note(m.ID, m.Usage.usage())
				}
			}
			continue
		case "stream_event":
		default:
			continue
		}
		if ln.ParentToolUseID != nil && *ln.ParentToolUseID != "" {
			continue
		}
		var ev wireEvent
		if json.Unmarshal(ln.Event, &ev) != nil {
			continue
		}
		switch ev.Type {
		case "message_start":
			msgID, msgUsage, stopReason, artexTools = "", llm.Usage{}, "", 0
			clear(blocks)
			if ev.Message != nil {
				msgID = ev.Message.ID
				msgUsage = ev.Message.Usage.usage()
			}
			if !started {
				started = true
				if !emit(llm.StreamEvent{Type: llm.SEMessageStart}) {
					return nil, errConsumerStopped
				}
			}
		case "content_block_start":
			if ev.ContentBlock == nil {
				blocks[ev.Index] = blockSkip
				continue
			}
			switch ev.ContentBlock.Type {
			case "text":
				blocks[ev.Index] = blockText
				if ev.ContentBlock.Text != "" && !emit(llm.StreamEvent{Type: llm.SETextDelta, Text: ev.ContentBlock.Text}) {
					return nil, errConsumerStopped
				}
			case "tool_use":
				name := ev.ContentBlock.Name
				if !strings.HasPrefix(name, toolPrefix) {
					blocks[ev.Index] = blockSkip
					continue
				}
				blocks[ev.Index] = blockTool
				artexTools++
				if !emit(llm.StreamEvent{Type: llm.SEToolUseStart, ToolID: ev.ContentBlock.ID, ToolName: strings.TrimPrefix(name, toolPrefix)}) {
					return nil, errConsumerStopped
				}
			default: // thinking, redacted_thinking, server_tool_use, ...
				blocks[ev.Index] = blockSkip
			}
		case "content_block_delta":
			if ev.Delta == nil {
				continue
			}
			switch blocks[ev.Index] {
			case blockText:
				if ev.Delta.Type == "text_delta" && ev.Delta.Text != "" && !emit(llm.StreamEvent{Type: llm.SETextDelta, Text: ev.Delta.Text}) {
					return nil, errConsumerStopped
				}
			case blockTool:
				if ev.Delta.Type == "input_json_delta" && ev.Delta.PartialJSON != "" && !emit(llm.StreamEvent{Type: llm.SEToolInputJSON, Text: ev.Delta.PartialJSON}) {
					return nil, errConsumerStopped
				}
			}
		case "message_delta":
			if ev.Delta != nil && ev.Delta.StopReason != "" {
				stopReason = ev.Delta.StopReason
			}
			if ev.Usage != nil {
				msgUsage = maxUsage(msgUsage, ev.Usage.usage())
			}
		case "message_stop":
			note(msgID, msgUsage)
			if stopReason == "" {
				continue
			}
			if stopReason == "tool_use" && artexTools == 0 {
				continue // nothing for norma to run; the CLI goes on
			}
			for _, id := range order {
				t.usage.Add(perMsg[id])
				usageSeen[id] = true
			}
			if !started {
				started = true
				if !emit(llm.StreamEvent{Type: llm.SEMessageStart}) {
					return nil, errConsumerStopped
				}
			}
			// The whole turn's usage rides on message_delta: norma's
			// accumulator maxes the input side and adds the output side, so a
			// zero message_start plus this event counts each field once.
			if !emit(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: stopReason, Usage: t.usage}) {
				return nil, errConsumerStopped
			}
			if !emit(llm.StreamEvent{Type: llm.SEMessageStop}) {
				return nil, errConsumerStopped
			}
			t.stopReason = stopReason
			t.msg = acc.Message()
			return t, nil
		}
	}
}

// replay yields a cached turn again with its usage zeroed (it was billed the
// first time).
func replay(t *turn, yield func(llm.StreamEvent) bool) error {
	for _, ev := range t.events {
		ev.Usage = llm.Usage{}
		if !yield(ev) {
			return errConsumerStopped
		}
	}
	return nil
}
