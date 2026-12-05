// Package mcpbridge exposes an ARTEX tool set and guard to a headless Claude
// Code session: an HTTP MCP endpoint that serves the tools, a hook endpoint
// that relays PreToolUse/PostToolUse decisions to the ARTEX guard, and the
// `artex cc-hook` relay the CLI runs as its hook command.
//
// The guard runs once per call, in the PreToolUse hook. An allowed ARTEX tool
// call leaves a single-use approval bound to its tool_use_id, tool name and
// input hash; tools/call consumes it. A caller that skips the hook (for
// example the agent's own shell posting to the endpoint) cannot run a tool.
package mcpbridge

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/harness"
	actool "github.com/Autumn-27/norma/tool"
)

// ServerName is the MCP server name; tools show up in Claude as
// mcp__artex__<name>.
const ServerName = "artex"

const (
	mcpPath  = "/api/cc-bridge/mcp"
	hookPath = "/api/cc-bridge/hook"

	approvalTTL  = 10 * time.Minute
	maxBodyBytes = 16 << 20
)

// builtinAllow is the set of Claude Code built-in tools the bridge lets
// through to the guard. Everything else is denied.
var builtinAllow = map[string]bool{
	"Bash": true, "Read": true, "Write": true, "Edit": true, "TodoWrite": true, "Agent": true,
}

// Binding is what one Claude Code run may use.
type Binding struct {
	Ctx       context.Context    // run context for tool calls (RunInfo, TargetScope, task ctx)
	Tools     []actool.CoreTool  // exposed as MCP tools, names unchanged
	Hooks     harness.HookRunner // guard + steer; nil = allow everything
	Untrusted bool               // frame tool output as untrusted data
	// WorkDir, OutputDir and Env fill the ToolContext of every call, as norma's
	// session does: custom tools read WorkingDir and Env (proxy vars), and large
	// output spills to OutputDir. Empty values leave the field unset.
	WorkDir   string
	OutputDir string
	Env       []string
	// Held, when set, switches the binding to held mode (the claude-code LLM
	// provider, docs/claude-code-provider.md §3.3): tools/list serves
	// Held.Tools, and tools/call executes nothing. It hands the call to
	// Held.Call, which blocks until the provider supplies the result that norma
	// produced by running the tool itself. No approval is required: the CLI has
	// no built-in tools on this path, and norma gates every call when it runs
	// it. Tools and Hooks are ignored in held mode.
	Held *Held
}

// Held describes a held-mode binding.
type Held struct {
	Tools []HeldTool
	// Call receives every tools/call. ctx is the HTTP request context: it ends
	// when the CLI drops the connection. toolUseID is the CLI's
	// _meta["claudecode/toolUseId"] when present, "" otherwise.
	Call func(ctx context.Context, name string, input json.RawMessage, toolUseID string) HeldResult
}

// HeldTool is one tool schema served by tools/list in held mode.
type HeldTool struct {
	Name        string
	Description string
	InputSchema map[string]any
}

// HeldResult is the MCP result of a held call.
type HeldResult struct {
	Content []HeldContent
	IsError bool
}

// HeldContent is one MCP content item: Type "text" uses Text; Type "image"
// uses Data (base64) and MimeType.
type HeldContent struct {
	Type     string
	Text     string
	Data     string
	MimeType string
}

type approval struct {
	name    string
	hash    [32]byte
	expires time.Time
}

type entry struct {
	b         Binding
	tools     map[string]actool.CoreTool
	approvals map[string]approval // tool_use_id -> approval
}

// Registry maps bearer tokens to bindings and holds their approvals.
type Registry struct {
	mu      sync.Mutex
	entries map[string]*entry
	now     func() time.Time
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{entries: map[string]*entry{}, now: time.Now}
}

// Register binds b to a fresh random token. revoke removes the binding and
// its pending approvals; it is idempotent.
func (r *Registry) Register(b Binding) (token string, revoke func()) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panic("mcpbridge: crypto/rand: " + err.Error())
	}
	token = hex.EncodeToString(raw[:])
	if b.Ctx == nil {
		b.Ctx = context.Background()
	}
	e := &entry{b: b, tools: map[string]actool.CoreTool{}, approvals: map[string]approval{}}
	for _, t := range b.Tools {
		if t != nil {
			e.tools[t.Name()] = t
		}
	}
	r.mu.Lock()
	r.entries[token] = e
	r.mu.Unlock()
	var once sync.Once
	return token, func() {
		once.Do(func() {
			r.mu.Lock()
			delete(r.entries, token)
			r.mu.Unlock()
		})
	}
}

// Handler serves POST /api/cc-bridge/mcp and POST /api/cc-bridge/hook. Mount
// it outside any user-auth middleware; it does its own (loopback + bearer).
func (r *Registry) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(mcpPath, r.guarded(r.serveMCP))
	mux.HandleFunc(hookPath, r.guarded(r.serveHook))
	return mux
}

func (r *Registry) guarded(next func(http.ResponseWriter, *http.Request, *entry, []byte)) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if !loopbackPeer(req.RemoteAddr) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if req.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		e := r.lookup(req.Header.Get("Authorization"))
		if e == nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		body, err := readBody(w, req)
		if err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		next(w, req, e, body)
	}
}

func readBody(w http.ResponseWriter, req *http.Request) ([]byte, error) {
	return io.ReadAll(http.MaxBytesReader(w, req.Body, maxBodyBytes))
}

func loopbackPeer(remote string) bool {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (r *Registry) lookup(authz string) *entry {
	tok, ok := strings.CutPrefix(authz, "Bearer ")
	if !ok || tok == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.entries[strings.TrimSpace(tok)]
}

// recordApproval stores a single-use approval, pruning expired ones.
func (r *Registry) recordApproval(e *entry, toolUseID, name string, input []byte) {
	if toolUseID == "" {
		return
	}
	h, ok := inputHash(input)
	if !ok {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	for id, a := range e.approvals {
		if now.After(a.expires) {
			delete(e.approvals, id)
		}
	}
	e.approvals[toolUseID] = approval{name: name, hash: h, expires: now.Add(approvalTTL)}
}

// consumeApproval matches and deletes the approval for toolUseID under one
// lock. The approval is consumed when it exists, matched or not.
func (r *Registry) consumeApproval(e *entry, toolUseID, name string, input []byte) bool {
	if toolUseID == "" {
		return false
	}
	h, ok := inputHash(input)
	if !ok {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	a, found := e.approvals[toolUseID]
	if !found {
		return false
	}
	delete(e.approvals, toolUseID)
	return a.name == name && a.hash == h && !r.now().After(a.expires)
}

// canonicalJSON re-encodes v so key order and escaping differences vanish.
// Absent or null input is the empty object.
func canonicalJSON(raw []byte) ([]byte, bool) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return []byte("{}"), true
	}
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	if dec.More() {
		return nil, false
	}
	out, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	return out, true
}

func inputHash(raw []byte) ([32]byte, bool) {
	c, ok := canonicalJSON(raw)
	if !ok {
		return [32]byte{}, false
	}
	return sha256.Sum256(c), true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
