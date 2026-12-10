package traffic

import (
	"net/http"
	"testing"
)

func TestParseTargetHeaders(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want map[string]string
	}{
		{"empty", "", nil},
		{"blank", "   ", nil},
		{"bad json", "not json", nil},
		{"not object", `["a","b"]`, nil},
		{"one", `{"X-Intigriti-Username":"alice"}`, map[string]string{"X-Intigriti-Username": "alice"}},
		{"canonicalizes", `{"x-intigriti-username":"alice"}`, map[string]string{"X-Intigriti-Username": "alice"}},
		{"two", `{"X-A":"1","X-B":"2"}`, map[string]string{"X-A": "1", "X-B": "2"}},
		{"drops control in value, keeps good", `{"X-Bad":"a\nb","X-Good":"ok"}`, map[string]string{"X-Good": "ok"}},
		{"drops empty name", `{"":"v","X-Ok":"1"}`, map[string]string{"X-Ok": "1"}},
		{"all bad -> nil", `{"X-Bad":"a\nb"}`, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := parseTargetHeaders(c.in)
			if len(got) != len(c.want) {
				t.Fatalf("len=%d want %d (%v)", len(got), len(c.want), got)
			}
			for k, v := range c.want {
				if got[k] != v {
					t.Fatalf("%q=%q want %q", k, got[k], v)
				}
			}
		})
	}
}

func TestApplyTargetHeadersOverwrites(t *testing.T) {
	h := http.Header{}
	h.Set("X-Intigriti-Username", "spoofed-by-tool")
	h.Set("User-Agent", "curl")
	applyTargetHeaders(h, map[string]string{"X-Intigriti-Username": "alice"})
	if got := h.Get("X-Intigriti-Username"); got != "alice" {
		t.Fatalf("required header not enforced: %q", got)
	}
	if got := h.Get("User-Agent"); got != "curl" {
		t.Fatalf("unrelated header changed: %q", got)
	}
}
