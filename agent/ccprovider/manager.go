package ccprovider

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Autumn-27/artex/mcpbridge"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/transcript"
)

// maxSessions bounds the remembered conversations; the least recently used
// idle one is forgotten first (its next request is rebuilt from history).
const maxSessions = 256

// requestKind is how a request relates to a known session (spec §3.2).
type requestKind int

const (
	kindFresh        requestKind = iota // no usable session: start one, seeded with the history
	kindRepeat                          // the last request again: return the cached turn
	kindNewTurn                         // history + plain user message(s): --resume
	kindContinuation                    // history + tool results for the parked calls
)

// session is one conversation as the CLI knows it.
type session struct {
	id         string   // CLI session uuid
	credKey    string   // credential identity; sessions never cross accounts
	normaSID   string   // transcript.SessionIDFrom of the requests, when set
	hist       []string // fingerprints of every message the CLI has seen, incl. its replies
	lastResp   *turn
	pending    []llm.ContentBlock // tool_use blocks of the parked turn
	usageSeen  map[string]bool
	proc       *proc
	busy, dead bool
	lastUsed   time.Time
	parkedAt   time.Time
	holdTimer  *time.Timer
}

// Manager owns the CLI processes and conversations of every claude-code
// profile. One per server.
type Manager struct {
	o      Options
	runSeq atomic.Uint64

	mu       sync.Mutex
	sessions []*session
	procs    int
	slotCh   chan struct{} // closed and replaced whenever a slot frees
	warned   map[string]bool
	closed   bool
}

// NewManager returns a Manager for o (defaults filled in).
func NewManager(o Options) *Manager {
	o.normalize()
	return &Manager{o: o, slotCh: make(chan struct{}), warned: map[string]bool{}}
}

var defaultManager atomic.Pointer[Manager]

// SetDefault installs the Manager used by providers built with NewLazy.
func SetDefault(m *Manager) { defaultManager.Store(m) }

// Default returns the Manager installed by SetDefault, or nil.
func Default() *Manager { return defaultManager.Load() }

// Close kills every process. Later requests fail.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	for len(m.sessions) > 0 {
		m.dropLocked(m.sessions[0])
	}
}

// Provider is the llm.Provider of one claude-code profile.
type Provider struct {
	m    *Manager // nil: Default() at call time
	prof Profile
}

// New returns a provider bound to m.
func New(m *Manager, p Profile) *Provider { return &Provider{m: m, prof: p} }

// NewLazy returns a provider that uses Default() when called, so it can be
// built before the server installs the Manager.
func NewLazy(p Profile) *Provider { return &Provider{prof: p} }

var errNotConfigured = errors.New("claude-code: the Claude Code provider is not initialized on this server")

func (p *Provider) manager() *Manager {
	if p.m != nil {
		return p.m
	}
	return Default()
}

// Stream implements llm.Provider.
func (p *Provider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		m := p.manager()
		if m == nil {
			yield(llm.StreamEvent{}, errNotConfigured)
			return
		}
		stopped := false
		err := m.serve(ctx, p.prof, req, func(ev llm.StreamEvent) bool {
			if !yield(ev, nil) {
				stopped = true
				return false
			}
			return true
		})
		if err != nil && !stopped && !errors.Is(err, errConsumerStopped) {
			yield(llm.StreamEvent{}, err)
		}
	}
}

// Complete implements llm.Provider by draining Stream.
func (p *Provider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	acc := llm.NewAccumulator()
	for ev, err := range p.Stream(ctx, req) {
		if err != nil {
			return llm.Message{}, "", acc.Usage, err
		}
		acc.Add(ev)
	}
	return acc.Message(), acc.StopReason, acc.Usage, nil
}

// serve answers one request.
func (m *Manager) serve(ctx context.Context, prof Profile, req llm.CompletionRequest, yield func(llm.StreamEvent) bool) error {
	cred, err := selectCredential(prof.APIKey, m.o.EnvToken, m.o.UseCLILogin)
	if err != nil {
		return err
	}
	if len(req.Messages) == 0 {
		return errors.New("claude-code: request has no messages")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	m.warnIgnored(prof)
	fps := fingerprints(req.Messages)
	sid := transcript.SessionIDFrom(ctx)
	s, kind, tail, err := m.claim(credKey(cred), sid, fps, req.Messages)
	if err != nil {
		return err
	}
	yielded := false
	y := func(ev llm.StreamEvent) bool {
		yielded = true
		return yield(ev)
	}
	t, err := m.run(ctx, s, kind, tail, prof, cred, req, y, &yielded)
	m.finish(s, kind, sid, fps, t, err)
	return withSource(err, cred.source)
}

func (m *Manager) run(ctx context.Context, s *session, kind requestKind, tail int, prof Profile, cred credential, req llm.CompletionRequest, y func(llm.StreamEvent) bool, yielded *bool) (*turn, error) {
	switch kind {
	case kindRepeat:
		return s.lastResp, replay(s.lastResp, y)
	case kindContinuation:
		p := m.procOf(s)
		if p == nil || p.desynced() {
			// The CLI moved on without us (or died): rebuild from history.
			m.resetSession(s)
			break
		}
		p.deliver(deliveries(s.pending, req.Messages[tail:]))
		return m.read(ctx, s, p, y)
	case kindNewTurn:
		t, err := m.startAndRead(ctx, s, prof, cred, req, userText(req.Messages[tail:]), true, y)
		if err == nil || *yielded || ctx.Err() != nil || !resumeMissing(err) {
			return t, err
		}
		// The CLI lost the transcript: rebuild from history.
		m.resetSession(s)
	}
	return m.startAndRead(ctx, s, prof, cred, req, seedPrompt(req.Messages), false, y)
}

// resumeMissing reports the CLI's "No conversation found" on --resume.
func resumeMissing(err error) bool {
	return strings.Contains(err.Error(), "No conversation found")
}

func (m *Manager) read(ctx context.Context, s *session, p *proc, y func(llm.StreamEvent) bool) (*turn, error) {
	return readTurn(ctx, p, s.usageSeen, y)
}

func (m *Manager) procOf(s *session) *proc {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s.proc != nil && s.proc.alive() {
		return s.proc
	}
	return nil
}

// resetSession turns s into a fresh session (new CLI uuid, no history),
// killing its process.
func (m *Manager) resetSession(s *session) {
	m.mu.Lock()
	p := s.proc
	s.id = newUUID()
	s.hist, s.lastResp, s.pending = nil, nil, nil
	s.usageSeen = map[string]bool{}
	m.mu.Unlock()
	if p != nil {
		p.kill()
		<-p.done
	}
}

// claim picks the session a request belongs to and marks it busy.
func (m *Manager) claim(ck, sid string, fps []string, msgs []llm.Message) (*session, requestKind, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, 0, 0, errNotConfigured
	}
	var (
		best     *session
		bestKind requestKind
		bestTail int
		bestRank int
	)
	for _, s := range m.sessions {
		if s.busy || s.dead || s.credKey != ck {
			continue
		}
		k, tail, ok := classify(s, fps, msgs)
		if !ok {
			continue
		}
		rank := int(k) * 4
		if sid != "" && s.normaSID == sid {
			rank += 2
		}
		if best == nil || rank > bestRank || (rank == bestRank && s.lastUsed.After(best.lastUsed)) {
			best, bestKind, bestTail, bestRank = s, k, tail, rank
		}
	}
	if best != nil {
		best.busy = true
		if best.holdTimer != nil {
			best.holdTimer.Stop()
			best.holdTimer = nil
		}
		return best, bestKind, bestTail, nil
	}
	// No match. A non-busy session of the same norma conversation had its
	// history rewritten (compaction, failover back): end it.
	if sid != "" {
		for _, s := range m.sessions {
			if !s.busy && s.normaSID == sid {
				m.dropLocked(s)
			}
		}
	}
	s := &session{id: newUUID(), credKey: ck, normaSID: sid, busy: true, usageSeen: map[string]bool{}, lastUsed: time.Now()}
	m.sessions = append(m.sessions, s)
	m.evictLocked()
	return s, kindFresh, 0, nil
}

// classify relates a request to session s.
func classify(s *session, fps []string, msgs []llm.Message) (requestKind, int, bool) {
	n := len(s.hist)
	if n == 0 {
		return 0, 0, false
	}
	if s.lastResp != nil && len(fps) == n-1 && equalPrefix(fps, s.hist) {
		return kindRepeat, 0, true
	}
	if len(fps) <= n || !equalPrefix(s.hist, fps) {
		return 0, 0, false
	}
	results := map[string]bool{}
	for _, m := range msgs[n:] {
		if m.Role != llm.RoleUser {
			return 0, 0, false
		}
		for _, b := range m.Content {
			if b.Type == llm.BlockToolResult {
				results[b.ToolUseID] = true
			}
		}
	}
	if len(s.pending) == 0 {
		if len(results) > 0 {
			return 0, 0, false
		}
		return kindNewTurn, n, true
	}
	if s.proc == nil || !s.proc.alive() {
		return 0, 0, false
	}
	for _, u := range s.pending {
		if !results[u.ID] {
			return 0, 0, false
		}
	}
	return kindContinuation, n, true
}

// equalPrefix reports whether a is a prefix of b.
func equalPrefix(a, b []string) bool {
	if len(a) > len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// deliveries maps norma's tool results onto the parked tool_use blocks. Text
// norma added after the results (reminders, tool extra messages, task
// notifications) cannot be sent mid-turn any other way, so it rides along
// with the last result.
func deliveries(pending []llm.ContentBlock, tail []llm.Message) []delivery {
	results := map[string]llm.ContentBlock{}
	var extra []string
	for _, m := range tail {
		for _, b := range m.Content {
			switch b.Type {
			case llm.BlockToolResult:
				results[b.ToolUseID] = b
			case llm.BlockText:
				if t := strings.TrimSpace(b.Text); t != "" {
					extra = append(extra, t)
				}
			}
		}
	}
	ds := make([]delivery, 0, len(pending))
	for _, u := range pending {
		r := results[u.ID]
		h, _ := inputHash(u.Input)
		res := mcpbridge.HeldResult{IsError: r.IsError}
		if t := toolResultText(r); t != "" {
			res.Content = append(res.Content, mcpbridge.HeldContent{Type: "text", Text: t})
		}
		ds = append(ds, delivery{toolUseID: u.ID, name: u.Name, hash: h, res: res})
	}
	if len(extra) > 0 && len(ds) > 0 {
		last := &ds[len(ds)-1]
		last.res.Content = append(last.res.Content, mcpbridge.HeldContent{Type: "text", Text: strings.Join(extra, "\n\n")})
	}
	return ds
}

// finish records the outcome and releases the session.
func (m *Manager) finish(s *session, kind requestKind, sid string, fps []string, t *turn, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s.busy = false
	s.lastUsed = time.Now()
	if err != nil {
		m.dropLocked(s)
		return
	}
	if kind != kindRepeat {
		s.hist = append(append(make([]string, 0, len(fps)+1), fps...), fingerprint(t.msg))
		s.lastResp = t
		s.pending = nil
		if t.stopReason == "tool_use" {
			s.pending = t.msg.ToolUses()
		}
		if sid != "" {
			s.normaSID = sid
		}
	}
	if len(s.pending) > 0 && s.proc != nil && s.proc.alive() {
		s.parkedAt = time.Now()
		p := s.proc
		s.holdTimer = time.AfterFunc(m.o.HoldTimeout, func() { m.holdExpired(s, p) })
	}
}

// holdExpired ends a parked session whose tool results never arrived.
func (m *Manager) holdExpired(s *session, p *proc) {
	m.mu.Lock()
	if s.busy || s.proc != p {
		m.mu.Unlock()
		return
	}
	m.dropLocked(s)
	m.mu.Unlock()
	slog.Warn("[claude-code] no tool result within the hold timeout; Claude Code process stopped", "hold", m.o.HoldTimeout)
	p.abandonHeld("no tool result arrived within ARTEX_CCP_HOLD_SEC")
}

// dropLocked forgets s and kills its process. m.mu must be held.
func (m *Manager) dropLocked(s *session) {
	s.dead = true
	if s.holdTimer != nil {
		s.holdTimer.Stop()
		s.holdTimer = nil
	}
	if s.proc != nil {
		s.proc.kill()
	}
	for i, x := range m.sessions {
		if x == s {
			m.sessions = append(m.sessions[:i], m.sessions[i+1:]...)
			break
		}
	}
}

// evictLocked keeps at most maxSessions, forgetting idle ones first.
func (m *Manager) evictLocked() {
	for len(m.sessions) > maxSessions {
		var victim *session
		for _, s := range m.sessions {
			if s.busy {
				continue
			}
			switch {
			case victim == nil:
				victim = s
			case (s.proc == nil) != (victim.proc == nil):
				if s.proc == nil { // sessions without a process go first
					victim = s
				}
			case s.lastUsed.Before(victim.lastUsed):
				victim = s
			}
		}
		if victim == nil {
			return
		}
		m.dropLocked(victim)
	}
}

func (m *Manager) warnIgnored(prof Profile) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.warned[prof.Name] {
		return
	}
	m.warned[prof.Name] = true
	slog.Info("[claude-code] max_tokens, temperature, stop sequences and thinking settings are not passed to the Claude Code CLI and are ignored", "profile", prof.Name)
}

// --- process start ---

// acquireSlot waits for a free process slot. At the cap it evicts the
// longest-parked session (its next request is rebuilt from history) rather
// than wait for the hold timeout.
func (m *Manager) acquireSlot(ctx context.Context, self *session) error {
	for {
		m.mu.Lock()
		if m.procs < m.o.MaxProcs {
			m.procs++
			m.mu.Unlock()
			return nil
		}
		var victim *session
		for _, s := range m.sessions {
			if s == self || s.busy || len(s.pending) == 0 || s.proc == nil || !s.proc.alive() {
				continue
			}
			if victim == nil || s.parkedAt.Before(victim.parkedAt) {
				victim = s
			}
		}
		if victim != nil {
			m.dropLocked(victim)
			slog.Info("[claude-code] process cap reached; stopped the longest-parked session", "max_procs", m.o.MaxProcs)
		}
		ch := m.slotCh
		m.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (m *Manager) releaseSlot() {
	m.mu.Lock()
	m.procs--
	close(m.slotCh)
	m.slotCh = make(chan struct{})
	m.mu.Unlock()
}

func (m *Manager) onExit(s *session, p *proc) {
	m.releaseSlot()
	m.mu.Lock()
	defer m.mu.Unlock()
	if s.proc != p {
		return
	}
	s.proc = nil
	if len(s.pending) > 0 && !s.busy && !s.dead {
		// Parked calls can no longer be answered.
		m.dropLocked(s)
	}
}

// startAndRead starts a CLI process for s and reads its first turn.
func (m *Manager) startAndRead(ctx context.Context, s *session, prof Profile, cred credential, req llm.CompletionRequest, prompt string, resume bool, y func(llm.StreamEvent) bool) (*turn, error) {
	// A process that finished its last turn may still be exiting.
	m.mu.Lock()
	old := s.proc
	m.mu.Unlock()
	if old != nil {
		select {
		case <-old.done:
		case <-time.After(m.o.ExitWait):
			old.kill()
			<-old.done
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err := m.acquireSlot(ctx, s); err != nil {
		return nil, err
	}
	p, err := m.spawn(s, prof, cred, req, prompt, resume)
	if err != nil {
		m.releaseSlot()
		return nil, err
	}
	m.mu.Lock()
	s.proc = p
	m.mu.Unlock()
	return m.read(ctx, s, p, y)
}

func (m *Manager) spawn(s *session, prof Profile, cred credential, req llm.CompletionRequest, prompt string, resume bool) (*proc, error) {
	if m.o.ConfigDir == "" {
		return nil, errors.New("claude-code: no config dir")
	}
	cwd := filepath.Join(m.o.ConfigDir, "cwd")
	runDir := filepath.Join(m.o.ConfigDir, "runs", s.id+"-"+strconv.FormatUint(m.runSeq.Add(1), 10))
	for _, d := range []string{m.o.ConfigDir, cwd, runDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, fmt.Errorf("claude-code: create %s: %w", d, err)
		}
	}
	_ = os.Chmod(m.o.ConfigDir, 0o700)
	cleanup := func() { _ = os.RemoveAll(runDir) }
	write := func(name string, data []byte) (string, error) {
		path := filepath.Join(runDir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			return "", fmt.Errorf("claude-code: write %s: %w", name, err)
		}
		return path, nil
	}
	system := joinSystem(req.System)
	if system == "" {
		system = "You are a helpful assistant."
	}
	// The system prompt goes through a file: it can exceed the argv limit.
	sysPath, err := write("system.md", []byte(system))
	if err != nil {
		cleanup()
		return nil, err
	}
	args := []string{"-p",
		"--output-format", "stream-json", "--verbose", "--include-partial-messages",
		"--setting-sources", "",
		"--strict-mcp-config",
		"--disable-slash-commands",
		"--system-prompt-file", sysPath,
	}
	if prof.Model != "" {
		args = append(args, "--model", prof.Model)
	}
	if prof.Effort != "" {
		args = append(args, "--effort", prof.Effort)
	}
	p := newProc(m.o.KillGrace)
	p.runDir = runDir
	if len(req.Tools) > 0 {
		if m.o.Registry == nil {
			cleanup()
			return nil, errors.New("claude-code: the MCP bridge is not available on this server")
		}
		held := &mcpbridge.Held{Call: p.onCall}
		names := make([]string, 0, len(req.Tools))
		for _, t := range req.Tools {
			held.Tools = append(held.Tools, mcpbridge.HeldTool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
			names = append(names, toolPrefix+t.Name)
		}
		token, revoke := m.o.Registry.Register(mcpbridge.Binding{Held: held})
		p.revoke = revoke
		mcpPath, err := write("mcp.json", mcpbridge.MCPConfig(m.o.BridgeURL, token))
		if err != nil {
			revoke()
			cleanup()
			return nil, err
		}
		args = append(args, "--mcp-config", mcpPath, "--allowedTools", strings.Join(names, ","))
	}
	// --tools is variadic: keep it after the other value flags.
	args = append(args, "--tools", "")
	if resume {
		args = append(args, "--resume", s.id)
	} else {
		args = append(args, "--session-id", s.id)
	}
	err = p.start(spawnSpec{
		bin:    m.o.Bin,
		args:   args,
		env:    m.childEnv(cred),
		dir:    cwd,
		prompt: prompt,
		onExit: func(p *proc) { m.onExit(s, p) },
	})
	if err != nil {
		if p.revoke != nil {
			p.revoke()
		}
		cleanup()
		return nil, err
	}
	return p, nil
}

// childEnv builds the child environment from scratch (spec §3.1). The
// server's environment is not inherited beyond PATH, HOME, LANG and TMPDIR.
func (m *Manager) childEnv(cred credential) []string {
	var env []string
	for _, k := range []string{"PATH", "HOME", "LANG", "TMPDIR"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	// The CLI login lives in the default config dir (~/.claude), so that mode
	// keeps it and sets no credential variable; the flags still lock the
	// session down (no user settings, MCP, skills or built-in tools).
	if cred.name != "" {
		env = append(env, "CLAUDE_CONFIG_DIR="+m.o.ConfigDir, cred.name+"="+cred.value)
	}
	env = append(env,
		"MCP_TOOL_TIMEOUT="+mcpToolTimeoutMS,
		"DISABLE_AUTOUPDATER=1",
		"DISABLE_TELEMETRY=1",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		// Keep every ARTEX tool loaded: with tool search the model would call
		// a CLI-side search tool instead of the tool itself.
		"ENABLE_TOOL_SEARCH=false",
	)
	return append(env, m.o.ExtraEnv...)
}

func joinSystem(segs []string) string {
	parts := make([]string, 0, len(segs))
	for _, s := range segs {
		if s = strings.TrimSpace(s); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "\n\n")
}

func credKey(c credential) string {
	h := sha256.Sum256([]byte(c.name + "\x00" + c.value))
	return hex.EncodeToString(h[:8])
}

func newUUID() string {
	var u [16]byte
	if _, err := rand.Read(u[:]); err != nil {
		panic("ccprovider: crypto/rand: " + err.Error())
	}
	u[6] = (u[6] & 0x0f) | 0x40
	u[8] = (u[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])
}
