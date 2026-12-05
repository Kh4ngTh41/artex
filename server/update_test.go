package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/selfupdate"
)

func withBuildVersion(t *testing.T, v string) {
	t.Helper()
	prev := BuildVersion
	BuildVersion = v
	t.Cleanup(func() { BuildVersion = prev })
}

func updateStatusOf(t *testing.T, s *Server) map[string]any {
	t.Helper()
	w := httptest.NewRecorder()
	s.updateStatus(w, httptest.NewRequest("GET", "/api/update/status", nil))
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// Self-update is off, with a reason the UI shows, in a container, for a
// development build, with an invalid ARTEX_UPDATE_REPO and without a
// supervisor hook; every action then answers 409.
func TestSelfUpdateDisabledReasons(t *testing.T) {
	paths := selfupdate.PathsFor(filepath.Join(t.TempDir(), "artex"))
	restart := func() {}
	for _, tc := range []struct {
		name    string
		version string
		cfg     SelfUpdateConfig
		want    string
	}{
		{"container", "v1.0.0", SelfUpdateConfig{Repo: "a/b", Paths: paths, Restart: restart, InContainer: true}, "container"},
		{"dev build", "dev", SelfUpdateConfig{Repo: "a/b", Paths: paths, Restart: restart}, "development build"},
		{"bad repo", "v1.0.0", SelfUpdateConfig{RepoErr: errors.New("ARTEX_UPDATE_REPO=\"x\" is not a GitHub owner/name"), Paths: paths, Restart: restart}, "ARTEX_UPDATE_REPO"},
		{"no supervisor hook", "v1.0.0", SelfUpdateConfig{Repo: "a/b", Paths: paths}, "not available"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withBuildVersion(t, tc.version)
			s := &Server{}
			s.update.cfg = tc.cfg
			st := updateStatusOf(t, s)
			if st["enabled"] != false || !strings.Contains(st["disabled_reason"].(string), tc.want) {
				t.Fatalf("status = %v, want disabled mentioning %q", st, tc.want)
			}
			for _, h := range []http.HandlerFunc{s.updateCheck, s.updateApply, s.updateRollback} {
				w := httptest.NewRecorder()
				h(w, httptest.NewRequest("POST", "/api/update/x", nil))
				if w.Code != 409 {
					t.Errorf("action while disabled: %d %s", w.Code, w.Body.String())
				}
			}
		})
	}
}

// Check reads the latest release from the configured repository; apply is
// refused until a newer release has been found.
func TestSelfUpdateCheck(t *testing.T) {
	withBuildVersion(t, "v1.0.0")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/artex/releases/latest" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"tag_name":"v1.2.0","body":"notes","assets":[]}`))
	}))
	defer srv.Close()
	s := &Server{}
	s.update.cfg = SelfUpdateConfig{Repo: "acme/artex", Paths: selfupdate.PathsFor(filepath.Join(t.TempDir(), "artex")), Restart: func() {},
		Updater: &selfupdate.Updater{Repo: "acme/artex", APIBase: srv.URL, Client: srv.Client()}}

	w := httptest.NewRecorder()
	s.updateApply(w, httptest.NewRequest("POST", "/api/update/apply", nil))
	if w.Code != 409 {
		t.Fatalf("apply before check: %d", w.Code)
	}
	w = httptest.NewRecorder()
	s.updateCheck(w, httptest.NewRequest("POST", "/api/update/check", nil))
	if w.Code != 200 {
		t.Fatalf("check: %d %s", w.Code, w.Body.String())
	}
	st := updateStatusOf(t, s)
	if st["enabled"] != true || st["latest_version"] != "v1.2.0" || st["update_available"] != true || st["repo"] != "acme/artex" {
		t.Fatalf("status after check = %v", st)
	}
	// No previous binary: rollback is refused.
	w = httptest.NewRecorder()
	s.updateRollback(w, httptest.NewRequest("POST", "/api/update/rollback", nil))
	if w.Code != 409 {
		t.Fatalf("rollback without backup: %d", w.Code)
	}
}
