package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/server/perm"
)

var userSeq atomic.Int64

// testUser creates a local user with the given hash and roles, removed when
// the test ends.
func testUser(t *testing.T, m *Manager, hash string, roles ...string) *db.User {
	t.Helper()
	name := fmt.Sprintf("test-user-%d-%d", time.Now().UnixNano(), userSeq.Add(1))
	u, err := m.pg.CreateUserWithRoles(db.NewUser{Username: name, PasswordHash: hash}, roles, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM users WHERE id=$1`, u.ID) })
	return u
}

// Every authenticated route is in the role table: it resolves to a catalog
// permission or is admin-only. Overrides name registered routes only.
func TestEveryRouteIsMapped(t *testing.T) {
	s := &Server{jwtKey: []byte("0123456789abcdef0123456789abcdef")}
	mux := s.apiRoutes()
	for pattern, p := range mux.perms {
		if p != perm.Authenticated {
			continue
		}
		ra, ok := routeAccessFor(pattern)
		if !ok {
			t.Errorf("%s: not in the role table (rbac_routes.go)", pattern)
			continue
		}
		if !ra.adminOnly && !db.ValidPermission(ra.resource, ra.action) {
			t.Errorf("%s: maps to %s:%s, which is not in the catalog", pattern, ra.resource, ra.action)
		}
	}
	for pattern := range routeAccessOverrides {
		if _, ok := mux.perms[pattern]; !ok {
			t.Errorf("override %q names no registered route", pattern)
		}
	}
	for pattern := range selfRoutes {
		if mux.perms[pattern] != perm.Authenticated {
			t.Errorf("self route %q is not a registered authenticated route", pattern)
		}
	}
	for _, pattern := range []string{"GET /api/update/status", "POST /api/update/apply", "POST /api/update/rollback", "POST /api/rbac/users", "PUT /api/rbac/roles/{id}"} {
		if ra, ok := routeAccessFor(pattern); !ok || !ra.adminOnly {
			t.Errorf("%s: want admin-only, got %+v", pattern, ra)
		}
	}
	if ra, _ := routeAccessFor("GET /api/tasks/{id}/credentials"); ra.resource != "credential" {
		t.Errorf("task credentials map to %+v", ra)
	}
	// Segment-aware prefixes: chat bridges are notification config, not chat.
	if ra, _ := routeAccessFor("PUT /api/chat-bridges/{kind}"); ra.resource != "notify" {
		t.Errorf("chat bridges map to %+v", ra)
	}
}

// stubRoutes copies the real route table onto handlers that answer 204, so
// the enforcement chain can be driven without the real handlers.
func stubRoutes(s *Server) *apiMux {
	real := s.apiRoutes()
	mux := newAPIMux()
	for pattern, p := range real.perms {
		s.handle(mux, pattern, p, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	}
	return mux
}

func TestRoleEnforcement(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		db.SkipPGUnavailable(t, err)
	}
	defer m.Close()
	s := &Server{m: m, jwtKey: []byte("0123456789abcdef0123456789abcdef")}
	h := s.handlerFor(stubRoutes(s))

	token := func(u *db.User) string {
		tok, err := signUserJWT(s.jwtKey, u.ID, u.Username, u.TokenVersion)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	admin := token(testUser(t, m, "h", db.RoleAdmin))
	operator := token(testUser(t, m, "h", db.RoleOperator))
	viewer := token(testUser(t, m, "h", db.RoleViewer))
	nobody := token(testUser(t, m, "h"))
	newAdminUser, err := m.pg.CreateUserWithRoles(db.NewUser{Username: fmt.Sprintf("test-newadmin-%d", time.Now().UnixNano()), PasswordHash: "h"}, []string{db.RoleAdmin}, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM users WHERE id=$1`, newAdminUser.ID) })
	newAdmin := token(newAdminUser)

	do := func(method, path, tok string) int {
		r := httptest.NewRequest(method, path, nil)
		if tok != "" {
			r.Header.Set("Authorization", "Bearer "+tok)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code
	}
	for _, tc := range []struct {
		name, method, path, tok string
		want                    int
	}{
		{"viewer reads tasks", "GET", "/api/tasks", viewer, 204},
		{"viewer reads findings", "GET", "/api/exploration/findings", viewer, 204},
		{"viewer cannot create a task", "POST", "/api/tasks", viewer, 403},
		{"viewer cannot delete a task", "DELETE", "/api/tasks/7", viewer, 403},
		{"viewer cannot change a finding", "PATCH", "/api/exploration/findings/7", viewer, 403},
		{"viewer cannot read credentials", "GET", "/api/tasks/7/credentials", viewer, 403},
		{"viewer cannot read settings", "GET", "/api/settings", viewer, 403},
		{"viewer cannot write settings", "PUT", "/api/settings", viewer, 403},
		{"viewer cannot list users", "GET", "/api/rbac/users", viewer, 403},
		{"viewer reads own account", "GET", "/api/rbac/me", viewer, 204},
		{"operator creates a task", "POST", "/api/tasks", operator, 204},
		{"operator reads credentials", "GET", "/api/tasks/7/credentials", operator, 204},
		{"operator cannot write settings", "PUT", "/api/settings", operator, 403},
		{"operator cannot add an MCP server", "POST", "/api/mcp", operator, 403},
		{"operator cannot add a custom tool", "POST", "/api/tools/custom", operator, 403},
		{"operator cannot create users", "POST", "/api/rbac/users", operator, 403},
		{"operator cannot self-update", "POST", "/api/update/apply", operator, 403},
		{"no role reads nothing", "GET", "/api/tasks", nobody, 403},
		{"admin writes settings", "PUT", "/api/settings", admin, 204},
		{"admin creates users", "POST", "/api/rbac/users", admin, 204},
		{"admin self-updates", "POST", "/api/update/apply", admin, 204},
		{"new admin must change password first", "GET", "/api/tasks", newAdmin, 403},
		{"new admin may read own account", "GET", "/api/rbac/me", newAdmin, 204},
		{"no token", "GET", "/api/tasks", "", 401},
	} {
		if got := do(tc.method, tc.path, tc.tok); got != tc.want {
			t.Errorf("%s: %s %s = %d, want %d", tc.name, tc.method, tc.path, got, tc.want)
		}
	}

	// Admin is served on every authenticated route; viewer is never served a
	// write on any of them.
	wildcard := regexp.MustCompile(`\{[^}]*\}`)
	mux := stubRoutes(s)
	for pattern, p := range mux.perms {
		if p != perm.Authenticated {
			continue
		}
		method, path, _ := strings.Cut(pattern, " ")
		path = wildcard.ReplaceAllString(path, "x")
		if got := do(method, path, admin); got != 204 {
			t.Errorf("admin %s: %d, want 204", pattern, got)
		}
		_, matched := mux.Handler(httptest.NewRequest(method, path, nil))
		ra, _ := routeAccessFor(matched)
		if got := do(method, path, viewer); got == 204 && !selfRoutes[matched] && (ra.adminOnly || ra.action != db.ActionRead) {
			t.Errorf("viewer was served %s (%+v)", matched, ra)
		}
	}

	// Disabling a user ends its session at once.
	vu := testUser(t, m, "h", db.RoleViewer)
	vt := token(vu)
	if got := do("GET", "/api/tasks", vt); got != 204 {
		t.Fatalf("viewer before disable: %d", got)
	}
	if err := m.pg.SetUserEnabled(vu.ID, false); err != nil {
		t.Fatal(err)
	}
	s.invalidateAccess()
	if got := do("GET", "/api/tasks", vt); got != 401 {
		t.Errorf("disabled user: %d, want 401", got)
	}
}

// The existing ARTEX account after 0034: its migrated hash and password
// version are on its users row. Logging in as "ARTEX" (any case) still works,
// sessions from before the upgrade (legacy tokens at the carried version)
// stay valid, the account is admin and is not forced to change its password,
// and approvals keep recording "ARTEX".
func TestExistingARTEXLoginKeepsWorking(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		db.SkipPGUnavailable(t, err)
	}
	defer m.Close()
	artex, err := m.pg.GetUserByUsername("ARTEX")
	if err != nil || artex == nil {
		t.Fatalf("ARTEX row: %+v %v", artex, err)
	}
	// Restore the row as it was (the package database is shared).
	defer func() {
		_, _ = m.pg.Exec(`UPDATE users SET password_hash=NULLIF($2,''), token_version=$3, must_change_password=$4 WHERE id=$1`,
			artex.ID, artex.PasswordHash, artex.TokenVersion, artex.MustChangePassword)
	}()
	hash, err := bcrypt.GenerateFromPassword([]byte("existing-passphrase"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.pg.Exec(`UPDATE users SET password_hash=$2, token_version=5, must_change_password=FALSE WHERE id=$1`, artex.ID, string(hash)); err != nil {
		t.Fatal(err)
	}
	s := &Server{m: m, jwtKey: []byte("0123456789abcdef0123456789abcdef"), loginLimit: newLoginLimiter(time.Now), pwdLimit: newLoginLimiter(time.Now)}

	preUpgrade, _ := signJWTVersion(s.jwtKey, 5)
	if p, ok := s.sessionPrincipal(preUpgrade); !ok || !p.Admin || p.Username != "ARTEX" {
		t.Fatalf("pre-upgrade session: %+v %v", p, ok)
	}
	for _, name := range []string{"ARTEX", "artex"} {
		w := loginAs(s, name, "existing-passphrase")
		if w.Code != 200 {
			t.Fatalf("login as %s: %d %s", name, w.Code, w.Body.String())
		}
		var out struct {
			Token      string `json:"token"`
			MustChange bool   `json:"must_change_password"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.MustChange {
			t.Fatalf("login body %s: %v", w.Body.String(), err)
		}
		p, ok := s.sessionPrincipal(out.Token)
		if !ok || !p.Admin || p.MustChange || p.Username != "ARTEX" {
			t.Fatalf("session after login as %s: %+v %v", name, p, ok)
		}
		r := requestWithToken("POST", "/api/intercept/pending/1/decide", out.Token)
		if got := s.approver(r); got != "ARTEX" {
			t.Fatalf("approver = %q, want ARTEX", got)
		}
	}
	if w := loginAs(s, "ARTEX", "wrong-passphrase"); w.Code != 401 {
		t.Fatalf("wrong password: %d", w.Code)
	}
	// The login is audited.
	rows, _, err := m.pg.ListAuthAudit(db.AuthAuditFilter{Username: "ARTEX", Action: "login", Limit: 5})
	if err != nil || len(rows) == 0 || rows[0].Result != db.AuditFailure {
		t.Fatalf("audit = %+v, %v; want the failed attempt first", rows, err)
	}
}

// The users API: an admin creates an admin, which must change its password
// at first login; the change clears the flag; the last admin guard holds.
func TestRBACUsersAPI(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		db.SkipPGUnavailable(t, err)
	}
	defer m.Close()
	s := &Server{m: m, jwtKey: []byte("0123456789abcdef0123456789abcdef"), loginLimit: newLoginLimiter(time.Now), pwdLimit: newLoginLimiter(time.Now)}
	h := s.Handler()
	admin := testUser(t, m, "h", db.RoleAdmin)
	adminTok, _ := signUserJWT(s.jwtKey, admin.ID, admin.Username, admin.TokenVersion)

	call := func(method, path, tok, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if tok != "" {
			r.Header.Set("Authorization", "Bearer "+tok)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	name := fmt.Sprintf("test-api-admin-%d", time.Now().UnixNano())
	t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM users WHERE username=$1`, name) })
	if w := call("POST", "/api/rbac/users", adminTok, `{"username":"`+name+`","password":"short","role_ids":["admin"]}`); w.Code != 400 {
		t.Fatalf("short password: %d %s", w.Code, w.Body.String())
	}
	if w := call("POST", "/api/rbac/users", adminTok, `{"username":"`+name+`","password":"first-passphrase","role_ids":["admin"]}`); w.Code != 200 {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	w := loginAs(s, name, "first-passphrase")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"must_change_password":true`) {
		t.Fatalf("first login: %d %s", w.Code, w.Body.String())
	}
	tok := tokenFrom(t, w)
	if w := call("GET", "/api/tasks", tok, ""); w.Code != 403 {
		t.Fatalf("before change: %d", w.Code)
	}
	if w := call("POST", "/api/auth/change-password", tok, `{"old_password":"first-passphrase","new_password":"second-passphrase"}`); w.Code != 200 {
		t.Fatalf("change: %d %s", w.Code, w.Body.String())
	}
	tok = tokenFrom(t, loginAs(s, name, "second-passphrase"))
	if w := call("GET", "/api/rbac/me", tok, ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"must_change_password":false`) {
		t.Fatalf("me after change: %d %s", w.Code, w.Body.String())
	}
	if w := call("GET", "/api/rbac/users", tok, ""); w.Code != 200 || !strings.Contains(w.Body.String(), name) {
		t.Fatalf("list: %d", w.Code)
	}
	if w := call("PUT", "/api/rbac/roles/viewer", tok, `{"name":"x"}`); w.Code != 409 {
		t.Fatalf("edit system role: %d %s", w.Code, w.Body.String())
	}
	if w := call("POST", "/api/rbac/roles", tok, `{"name":"Readers","permissions":["task:read","rbac:write"]}`); w.Code != 400 {
		t.Fatalf("role with an unknown permission: %d %s", w.Code, w.Body.String())
	}
}
