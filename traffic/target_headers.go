package traffic

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"strings"
	"unicode"
)

// targetHeadersEnv is the env var holding extra request headers to set on every
// request the agent sends to a target through the recording proxy. Its value is
// a JSON object of header name -> value, e.g.
//
//	ARTEX_TARGET_HEADERS={"X-Intigriti-Username":"alice"}
//
// This is how a bug-bounty program's required identification header (Intigriti,
// HackerOne, Bugcrowd) is attached to all authorized traffic. Headers are set
// (overwriting any existing value) on every non-CONNECT request so the mark is
// never missing; a control character in a name or value drops that one header.
const targetHeadersEnv = "ARTEX_TARGET_HEADERS"

// parseTargetHeaders parses a JSON object of header name -> value. An empty or
// absent value yields a nil map (feature off). A malformed value, or a name or
// value with a control character or an empty name, is dropped with a warning;
// the rest are kept, so one bad entry never silences the required header.
func parseTargetHeaders(raw string) map[string]string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		slog.Warn("[traffic] "+targetHeadersEnv+" is not a JSON object of header->value, ignored", "err", err)
		return nil
	}
	out := make(map[string]string, len(m))
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	sort.Strings(names) // deterministic logging/order
	for _, k := range names {
		v := m[k]
		name := strings.TrimSpace(k)
		if name == "" {
			slog.Warn("[traffic] " + targetHeadersEnv + " has an empty header name, dropped")
			continue
		}
		if strings.ContainsFunc(name, unicode.IsControl) || strings.ContainsFunc(v, unicode.IsControl) {
			slog.Warn("[traffic] "+targetHeadersEnv+" header has a control character, dropped", "name", name)
			continue
		}
		out[http.CanonicalHeaderKey(name)] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// targetHeadersFromEnv reads the configured extra target headers from the
// environment. Called once at startup.
func targetHeadersFromEnv() map[string]string {
	return parseTargetHeaders(os.Getenv(targetHeadersEnv))
}

// applyTargetHeaders sets every configured header on a target request, in place.
// It overwrites any value already present, so a required identification header
// cannot be dropped or spoofed by a tool that set its own.
func applyTargetHeaders(h http.Header, extra map[string]string) {
	for name, val := range extra {
		h.Set(name, val)
	}
}
