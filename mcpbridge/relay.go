package mcpbridge

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

// relayTimeout bounds one hook round trip. The guard may wait for a human.
const relayTimeout = 15 * time.Minute

// RunHookRelay implements `artex cc-hook <url> <token>`: reads the hook payload
// from stdin, POSTs it, writes the response to stdout. Any failure writes a
// deny decision for PreToolUse (and `{}` for other events) and returns 0.
func RunHookRelay(stdin io.Reader, stdout io.Writer, url, token string) int {
	payload, readErr := io.ReadAll(io.LimitReader(stdin, maxBodyBytes))
	if readErr == nil {
		if body, ok := relayPost(payload, url, token); ok {
			_, _ = stdout.Write(body)
			return 0
		}
	}
	writeFallback(stdout, payload)
	return 0
}

func relayPost(payload []byte, url, token string) ([]byte, bool) {
	if url == "" || token == "" {
		return nil, false
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{Timeout: relayTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil || resp.StatusCode != http.StatusOK {
		return nil, false
	}
	body = bytes.TrimSpace(body)
	if len(body) == 0 || !json.Valid(body) {
		return nil, false
	}
	return body, true
}

// writeFallback writes the fail-closed answer: deny for PreToolUse (or an
// unparseable payload), `{}` for any other event.
func writeFallback(stdout io.Writer, payload []byte) {
	var p struct {
		HookEventName string `json:"hook_event_name"`
	}
	if json.Unmarshal(payload, &p) == nil && p.HookEventName != "" && p.HookEventName != "PreToolUse" {
		_, _ = io.WriteString(stdout, "{}")
		return
	}
	out, _ := json.Marshal(denyDecision("ARTEX guard unreachable; tool call denied"))
	_, _ = stdout.Write(out)
}
