// Ported from AntiFox (AGPL-3.0), server/update.go
//
// Self-update API (/api/update/*), admin-only (rbac_routes.go). The download,
// checks and swap live in package selfupdate; this file reports state, starts
// a staging run and asks main to exit with selfupdate.ExitRestart.

package server

import (
	"context"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/selfupdate"
	"github.com/Autumn-27/artex/server/perm"
)

// SelfUpdateConfig is what main hands the server: the release repository,
// the executable's upgrade paths, how the boot-time Bootstrap went and how to
// restart. A zero config leaves self-update disabled.
type SelfUpdateConfig struct {
	Repo    string
	RepoErr error
	Paths   selfupdate.Paths
	PathErr error
	Boot    selfupdate.State
	// Restart shuts the server down gracefully and makes the process exit
	// with selfupdate.ExitRestart.
	Restart func()
	// InContainer disables self-update (pull a new image instead).
	InContainer bool
	// Updater is the release client; nil builds the production one.
	Updater *selfupdate.Updater
}

// WithSelfUpdate enables the self-update routes' actions.
func WithSelfUpdate(c SelfUpdateConfig) Option {
	return func(s *Server) { s.update.cfg = c }
}

// SelfUpdateEnv is the smoke-test child's environment: the current one
// without the startup secrets (secretEnv).
func SelfUpdateEnv() []string { return withoutSecretEnv(os.Environ()) }

type updateState struct {
	cfg SelfUpdateConfig

	mu      sync.Mutex
	running bool
	phase   selfupdate.Phase
	pct     int
	message string
	err     string
	latest  *selfupdate.Release
	checked time.Time
}

func (s *Server) registerUpdateRoutes(mux *apiMux) {
	s.handle(mux, "GET /api/update/status", perm.Authenticated, s.updateStatus)
	s.handle(mux, "POST /api/update/check", perm.Authenticated, s.updateCheck)
	s.handle(mux, "POST /api/update/apply", perm.Authenticated, s.updateApply)
	s.handle(mux, "POST /api/update/rollback", perm.Authenticated, s.updateRollback)
}

// updateDisabledReason returns why self-update cannot run here, "" when it can.
func (s *Server) updateDisabledReason() string {
	c := &s.update.cfg
	switch {
	case c.InContainer:
		return "Running in a container: self-update is disabled. Pull the new image and recreate the container instead."
	case c.RepoErr != nil:
		return c.RepoErr.Error()
	case c.PathErr != nil:
		return c.PathErr.Error()
	case c.Restart == nil || c.Repo == "":
		return "Self-update is not available in this build."
	}
	if _, ok := selfupdate.CompareVersions(BuildVersion, "0.0.0"); !ok {
		return "This is a development build (" + BuildVersion + "): self-update only replaces release builds. Rebuild from source instead."
	}
	return ""
}

func (s *Server) updater() *selfupdate.Updater {
	if s.update.cfg.Updater != nil {
		return s.update.cfg.Updater
	}
	return selfupdate.New(s.update.cfg.Repo, SelfUpdateEnv())
}

func (s *Server) updateSnapshot() map[string]any {
	u := &s.update
	u.mu.Lock()
	defer u.mu.Unlock()
	out := map[string]any{
		"current_version": BuildVersion,
		"repo":            u.cfg.Repo,
		"running":         u.running,
		"phase":           u.phase,
		"progress":        u.pct,
		"message":         u.message,
		"error":           u.err,
		"boot":            u.cfg.Boot,
	}
	reason := s.updateDisabledReason()
	out["enabled"] = reason == ""
	out["disabled_reason"] = reason
	out["has_backup"] = u.cfg.PathErr == nil && u.cfg.Paths.Old != "" && selfupdate.HasBackup(u.cfg.Paths)
	if u.latest != nil {
		out["latest_version"] = u.latest.TagName
		out["release_notes"] = u.latest.Body
		out["release_url"] = u.latest.HTMLURL
		out["published_at"] = u.latest.PublishedAt
		cmp, ok := selfupdate.CompareVersions(BuildVersion, u.latest.TagName)
		out["update_available"] = ok && cmp < 0
		out["checked_at"] = u.checked
	}
	return out
}

// GET /api/update/status
func (s *Server) updateStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.updateSnapshot())
}

// POST /api/update/check — ask GitHub for the latest release.
func (s *Server) updateCheck(w http.ResponseWriter, r *http.Request) {
	if reason := s.updateDisabledReason(); reason != "" {
		writeErr(w, 409, reason)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	rel, err := s.updater().FetchLatest(ctx)
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	s.update.mu.Lock()
	s.update.latest, s.update.checked = rel, time.Now()
	s.update.mu.Unlock()
	writeJSON(w, 200, s.updateSnapshot())
}

// POST /api/update/apply — stage the latest release in the background; on
// success the server restarts into it. Answers 202 at once; the UI polls
// /api/update/status.
func (s *Server) updateApply(w http.ResponseWriter, r *http.Request) {
	if reason := s.updateDisabledReason(); reason != "" {
		writeErr(w, 409, reason)
		return
	}
	u := &s.update
	u.mu.Lock()
	if u.running {
		u.mu.Unlock()
		writeErr(w, 409, "An update is already running")
		return
	}
	rel := u.latest
	if rel == nil {
		u.mu.Unlock()
		writeErr(w, 409, "Check for updates first")
		return
	}
	if cmp, ok := selfupdate.CompareVersions(BuildVersion, rel.TagName); !ok || cmp >= 0 {
		u.mu.Unlock()
		writeErr(w, 409, "No newer release to install")
		return
	}
	u.running, u.phase, u.pct, u.message, u.err = true, selfupdate.PhaseDownload, 0, "", ""
	u.mu.Unlock()
	s.audit(r, db.AuthAudit{Action: "update.apply", Result: db.AuditSuccess, Message: BuildVersion + " -> " + rel.TagName})

	upd := s.updater()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		err := upd.Stage(ctx, rel, BuildVersion, u.cfg.Paths, func(ph selfupdate.Phase, pct int, msg string) {
			u.mu.Lock()
			u.phase, u.message = ph, msg
			if pct >= 0 {
				u.pct = pct
			}
			u.mu.Unlock()
		})
		u.mu.Lock()
		u.running = false
		if err != nil {
			u.phase, u.err = selfupdate.PhaseFailed, err.Error()
			u.mu.Unlock()
			return
		}
		u.phase = selfupdate.PhaseStaged
		u.mu.Unlock()
		// Let the UI read "staged" before the listener closes.
		time.Sleep(time.Second)
		u.cfg.Restart()
	}()
	writeJSON(w, 202, s.updateSnapshot())
}

// POST /api/update/rollback — go back to the previous binary and restart.
func (s *Server) updateRollback(w http.ResponseWriter, r *http.Request) {
	if reason := s.updateDisabledReason(); reason != "" {
		writeErr(w, 409, reason)
		return
	}
	u := &s.update
	u.mu.Lock()
	busy := u.running
	u.mu.Unlock()
	if busy {
		writeErr(w, 409, "An update is running")
		return
	}
	if !selfupdate.HasBackup(u.cfg.Paths) {
		writeErr(w, 409, "No previous version to roll back to")
		return
	}
	if err := selfupdate.Rollback(u.cfg.Paths, SelfUpdateEnv()); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.audit(r, db.AuthAudit{Action: "update.rollback", Result: db.AuditSuccess, Message: "from " + BuildVersion})
	writeJSON(w, 200, map[string]any{"ok": true, "restarting": true})
	go func() {
		time.Sleep(time.Second)
		u.cfg.Restart()
	}()
}
