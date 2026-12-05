package ccprovider

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/artex/agent/claudecode"
	"github.com/Autumn-27/artex/mcpbridge"
)

const (
	diagKeepBytes = 16 << 10
	drainWait     = 2 * time.Second
)

// streamLine is one decoded stream-json line. Only the fields this package
// reads are kept.
type streamLine struct {
	Type            string          `json:"type"`
	Subtype         string          `json:"subtype"`
	Event           json.RawMessage `json:"event"`   // stream_event
	Message         json.RawMessage `json:"message"` // assistant / user
	ParentToolUseID *string         `json:"parent_tool_use_id"`
	IsError         bool            `json:"is_error"`
	Result          string          `json:"result"`
	StopReason      string          `json:"stop_reason"`
}

// errExited is returned by proc.next once the process is gone and every
// line it printed has been consumed.
var errExited = errors.New("claude-code: process exited")

// proc is one running CLI process. Its stdout is decoded by a reader
// goroutine into an unbounded queue, so the CLI never blocks on a full pipe
// while the session waits for norma between turns.
type proc struct {
	cmd       *exec.Cmd
	killGrace time.Duration

	mu       sync.Mutex
	queue    []streamLine
	notify   chan struct{} // cap 1, poked on every push
	diag     bytes.Buffer  // stderr and non-JSON stdout, tail only
	result   *streamLine   // the result line, once seen
	exitCode int

	done     chan struct{} // closed after exit and drain
	killOnce sync.Once
	revoke   func()
	runDir   string

	// held MCP calls (see deliver / onCall)
	hmu     sync.Mutex
	waiting []*heldCall
	ready   []delivery
}

type heldCall struct {
	name, toolUseID string
	hash            [32]byte
	ch              chan mcpbridge.HeldResult // buffered 1
}

// delivery is norma's result for one tool_use of the parked turn.
type delivery struct {
	toolUseID, name string
	hash            [32]byte
	res             mcpbridge.HeldResult
}

// spawnSpec is everything needed to start one process.
type spawnSpec struct {
	bin    string
	args   []string
	env    []string
	dir    string
	prompt string
	onExit func(*proc)
}

// newProc returns an unstarted proc, so its onCall can be registered with
// the bridge before the CLI can reach it. Set revoke and runDir before start;
// both are cleaned up when the process ends.
func newProc(killGrace time.Duration) *proc {
	return &proc{notify: make(chan struct{}, 1), done: make(chan struct{}), exitCode: -1, killGrace: killGrace}
}

func (p *proc) start(sp spawnSpec) error {
	bin := sp.bin
	cmd := exec.Command(bin, sp.args...)
	cmd.Dir = sp.dir
	cmd.Env = sp.env
	claudecode.SetProcessGroup(cmd)
	p.cmd = cmd

	// The prompt goes on stdin: a seeded history can exceed the argv limit.
	cmd.Stdin = strings.NewReader(sp.prompt)
	// Plain pipes (not StdoutPipe) so Wait does not block on a descendant
	// that still holds the write end.
	outR, outW, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("claude-code: pipe: %w", err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		outR.Close()
		outW.Close()
		return fmt.Errorf("claude-code: pipe: %w", err)
	}
	cmd.Stdout, cmd.Stderr = outW, errW
	if err := cmd.Start(); err != nil {
		outR.Close()
		outW.Close()
		errR.Close()
		errW.Close()
		return fmt.Errorf("claude-code: start %s: %w", bin, err)
	}
	outW.Close()
	errW.Close()

	var readers sync.WaitGroup
	readers.Add(2)
	go func() {
		defer readers.Done()
		buf := make([]byte, 4096)
		for {
			n, err := errR.Read(buf)
			if n > 0 {
				p.mu.Lock()
				p.writeDiag(buf[:n])
				p.mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		defer readers.Done()
		r := bufio.NewReaderSize(outR, 64<<10)
		for {
			line, err := r.ReadBytes('\n')
			if t := bytes.TrimSpace(line); len(t) > 0 {
				p.push(t)
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		_ = cmd.Wait()
		p.mu.Lock()
		if cmd.ProcessState != nil {
			p.exitCode = cmd.ProcessState.ExitCode()
		}
		p.mu.Unlock()
		// Reap descendants left in the group so they release the pipes.
		claudecode.KillGroup(cmd)
		drained := make(chan struct{})
		go func() { readers.Wait(); close(drained) }()
		select {
		case <-drained:
		case <-time.After(drainWait):
			outR.Close()
			errR.Close()
			<-drained
		}
		outR.Close()
		errR.Close()
		if p.revoke != nil {
			p.revoke()
		}
		if p.runDir != "" {
			_ = os.RemoveAll(p.runDir)
		}
		p.abandonHeld("the Claude Code process ended before the tool result was delivered")
		close(p.done)
		if sp.onExit != nil {
			sp.onExit(p)
		}
	}()
	return nil
}

func (p *proc) writeDiag(b []byte) {
	p.diag.Write(b)
	if n := p.diag.Len() - diagKeepBytes; n > 0 {
		rest := append([]byte(nil), p.diag.Bytes()[n:]...)
		p.diag.Reset()
		p.diag.Write(rest)
	}
}

// push decodes one stdout line. Progress heartbeats and system lines are
// dropped; non-JSON lines go to the diagnostics.
func (p *proc) push(raw []byte) {
	var ln streamLine
	if err := json.Unmarshal(raw, &ln); err != nil || ln.Type == "" {
		p.mu.Lock()
		p.writeDiag(append(append([]byte(nil), raw...), '\n'))
		p.mu.Unlock()
		return
	}
	switch ln.Type {
	case "tool_progress", "system", "keep_alive":
		return
	}
	p.mu.Lock()
	if ln.Type == "result" {
		r := ln
		p.result = &r
	}
	p.queue = append(p.queue, ln)
	p.mu.Unlock()
	select {
	case p.notify <- struct{}{}:
	default:
	}
}

// next pops the next line, blocking until one arrives, the process is gone
// (errExited, after the queue is empty) or ctx ends.
func (p *proc) next(ctx context.Context) (streamLine, error) {
	for {
		p.mu.Lock()
		if len(p.queue) > 0 {
			ln := p.queue[0]
			p.queue = p.queue[1:]
			p.mu.Unlock()
			return ln, nil
		}
		p.mu.Unlock()
		select {
		case <-p.notify:
		case <-p.done:
			p.mu.Lock()
			empty := len(p.queue) == 0
			p.mu.Unlock()
			if empty {
				return streamLine{}, errExited
			}
		case <-ctx.Done():
			return streamLine{}, ctx.Err()
		}
	}
}

// desynced reports whether, while the turn was parked, the CLI moved on by
// itself: it printed a tool_result, started a new model message, finished,
// or exited. The parked turn then cannot be continued.
func (p *proc) desynced() bool {
	select {
	case <-p.done:
		return true
	default:
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, ln := range p.queue {
		switch ln.Type {
		case "result":
			return true
		case "user":
			if bytes.Contains(ln.Message, []byte(`"tool_result"`)) {
				return true
			}
		case "stream_event":
			var ev struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(ln.Event, &ev) == nil && ev.Type == "message_start" {
				return true
			}
		}
	}
	return false
}

func (p *proc) alive() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

// kill terminates the process group: SIGTERM, then SIGKILL after the grace.
func (p *proc) kill() {
	p.killOnce.Do(func() {
		claudecode.TerminateGroup(p.cmd)
		go func() {
			t := time.NewTimer(p.killGrace)
			defer t.Stop()
			select {
			case <-p.done:
			case <-t.C:
				claudecode.KillGroup(p.cmd)
			}
		}()
	})
}

// failure describes why the process ended without finishing the turn.
func (p *proc) failure() (text string, haveResult bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	diag := strings.TrimSpace(p.diag.String())
	if len(diag) > 2048 {
		diag = diag[len(diag)-2048:]
	}
	if p.result != nil {
		t := strings.TrimSpace(p.result.Result)
		if t == "" {
			t = p.result.Subtype
		}
		if diag != "" && p.result.IsError {
			t += " (" + diag + ")"
		}
		return t, true
	}
	if diag == "" {
		return fmt.Sprintf("exited with code %d without a result", p.exitCode), false
	}
	return fmt.Sprintf("exited with code %d: %s", p.exitCode, diag), false
}

// --- held MCP calls ---

// onCall is the held binding's Call: match a ready result, or park the call
// until deliver supplies one, the process ends, or the CLI hangs up.
func (p *proc) onCall(ctx context.Context, name string, input json.RawMessage, toolUseID string) mcpbridge.HeldResult {
	h, _ := inputHash(input)
	p.hmu.Lock()
	if i := matchDelivery(p.ready, name, h, toolUseID); i >= 0 {
		d := p.ready[i]
		p.ready = append(p.ready[:i], p.ready[i+1:]...)
		p.hmu.Unlock()
		return d.res
	}
	c := &heldCall{name: name, toolUseID: toolUseID, hash: h, ch: make(chan mcpbridge.HeldResult, 1)}
	p.waiting = append(p.waiting, c)
	p.hmu.Unlock()
	select {
	case r := <-c.ch:
		return r
	case <-ctx.Done():
	case <-p.done:
	}
	p.hmu.Lock()
	for i, w := range p.waiting {
		if w == c {
			p.waiting = append(p.waiting[:i], p.waiting[i+1:]...)
			break
		}
	}
	p.hmu.Unlock()
	select {
	case r := <-c.ch: // delivered while we were giving up
		return r
	default:
	}
	return heldError("ARTEX: the tool call was abandoned before its result arrived")
}

// deliver hands norma's results to waiting calls and keeps the rest for the
// calls still to come. The CLI calls MCP handlers one at a time in block
// order, so usually one call is waiting and the others arrive later.
func (p *proc) deliver(ds []delivery) {
	p.hmu.Lock()
	defer p.hmu.Unlock()
	pool := append(p.ready, ds...)
	var still []*heldCall
	for _, c := range p.waiting {
		if i := matchDelivery(pool, c.name, c.hash, c.toolUseID); i >= 0 {
			c.ch <- pool[i].res
			pool = append(pool[:i], pool[i+1:]...)
			continue
		}
		still = append(still, c)
	}
	p.waiting = still
	p.ready = pool
}

func (p *proc) abandonHeld(msg string) {
	p.hmu.Lock()
	defer p.hmu.Unlock()
	for _, c := range p.waiting {
		c.ch <- heldError("ARTEX: " + msg)
	}
	p.waiting = nil
	p.ready = nil
}

// matchDelivery finds the result for a call: by tool_use id when the CLI
// sent one, else by name and input hash (FIFO for identical calls), else by
// name alone in block order.
func matchDelivery(ds []delivery, name string, h [32]byte, toolUseID string) int {
	if toolUseID != "" {
		for i, d := range ds {
			if d.toolUseID == toolUseID {
				return i
			}
		}
	}
	for i, d := range ds {
		if d.name == name && d.hash == h {
			return i
		}
	}
	for i, d := range ds {
		if d.name == name {
			return i
		}
	}
	return -1
}

func heldError(msg string) mcpbridge.HeldResult {
	return mcpbridge.HeldResult{IsError: true, Content: []mcpbridge.HeldContent{{Type: "text", Text: msg}}}
}

// inputHash hashes canonical JSON so key order and spacing do not matter.
func inputHash(raw []byte) ([32]byte, bool) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		s = "{}"
	}
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return sha256.Sum256([]byte(s)), false
	}
	out, err := json.Marshal(v)
	if err != nil {
		return sha256.Sum256([]byte(s)), false
	}
	return sha256.Sum256(out), true
}
