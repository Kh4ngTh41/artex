package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
)

func TestPasswordVersionClaim(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	legacy, err := signJWT(key)
	if err != nil {
		t.Fatal(err)
	}
	previous, err := signJWTVersion(key, 1)
	if err != nil {
		t.Fatal(err)
	}
	current, err := signJWTVersion(key, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !verifyJWT(legacy, key, 0) {
		t.Fatal("before any password change a token must be accepted")
	}
	if verifyJWT(legacy, key, 2) || verifyJWT(previous, key, 2) {
		t.Fatal("a token from an older password version must be rejected")
	}
	if !verifyJWT(current, key, 2) {
		t.Fatal("a token carrying the current version must be accepted")
	}
	// Two signatures in the same second still differ by version.
	newest, err := signJWTVersion(key, 3)
	if err != nil {
		t.Fatal(err)
	}
	if verifyJWT(current, key, 3) {
		t.Fatal("two changes in the same second must not leave the older token valid")
	}
	if !verifyJWT(newest, key, 3) {
		t.Fatal("the newest version must be accepted")
	}
}

// authServer returns a Server on the test database whose built-in account is
// a fresh, unique username (authUser), removed when the test ends.
func authServer(t *testing.T) *Server {
	t.Helper()
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		db.SkipPGUnavailable(t, err)
	}
	t.Cleanup(func() { m.Close() })
	s := &Server{
		m:          m,
		jwtKey:     []byte("0123456789abcdef0123456789abcdef"),
		loginLimit: newLoginLimiter(time.Now),
		pwdLimit:   newLoginLimiter(time.Now),
		authUser:   fmt.Sprintf("test-admin-%d", time.Now().UnixNano()),
	}
	t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM users WHERE username=$1`, s.authUser) })
	return s
}

// initAuth sets the built-in account's password through authInit and returns
// the issued token.
func initAuth(t *testing.T, s *Server, password string) string {
	t.Helper()
	s.setupToken = "setup-ok"
	w := httptest.NewRecorder()
	s.authInit(w, httptest.NewRequest("POST", "/api/auth/init", strings.NewReader(fmt.Sprintf(`{"password":%q,"setup_token":"setup-ok"}`, password))))
	if w.Code != 200 {
		t.Fatalf("init status=%d body=%s", w.Code, w.Body.String())
	}
	return tokenFrom(t, w)
}

func tokenFrom(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var out struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Token == "" {
		t.Fatalf("no token: %v body=%s", err, w.Body.String())
	}
	return out.Token
}

func loginAs(s *Server, username, password string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.authLogin(w, httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(fmt.Sprintf(`{"username":%q,"password":%q}`, username, password))))
	return w
}

func TestChangePasswordRevokesOldToken(t *testing.T) {
	s := authServer(t)
	issued := initAuth(t, s, "correct-horse-1")
	if !s.sessionOK(issued) {
		t.Fatal("token from init was rejected")
	}

	change := httptest.NewRequest("POST", "/api/auth/change-password", strings.NewReader(`{"old_password":"correct-horse-1","new_password":"correct-horse-2"}`))
	change.Header.Set("Authorization", "Bearer "+issued)
	w := httptest.NewRecorder()
	s.authChangePassword(w, change)
	if w.Code != 200 {
		t.Fatalf("change status=%d body=%s", w.Code, w.Body.String())
	}
	if s.sessionOK(issued) {
		t.Fatal("token from before the password change is still accepted")
	}
	if w := loginAs(s, s.authUser, "correct-horse-1"); w.Code != 401 {
		t.Fatalf("old password after the change: status=%d", w.Code)
	}
	w = loginAs(s, s.authUser, "correct-horse-2")
	if w.Code != 200 {
		t.Fatalf("login status=%d body=%s", w.Code, w.Body.String())
	}
	logged := tokenFrom(t, w)
	if !s.sessionOK(logged) {
		t.Fatal("replacement token was rejected")
	}

	reached := false
	s.requireAuth(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		reached = true
	})).ServeHTTP(httptest.NewRecorder(), requestWithToken("GET", "/api/tasks", issued))
	if reached {
		t.Fatal("revoked token reached a protected handler")
	}

	// A wrong current password changes nothing.
	fail := httptest.NewRequest("POST", "/api/auth/change-password", strings.NewReader(`{"old_password":"wrong-horse-9","new_password":"correct-horse-3"}`))
	fail.Header.Set("Authorization", "Bearer "+logged)
	w = httptest.NewRecorder()
	s.authChangePassword(w, fail)
	if w.Code != 403 {
		t.Fatalf("wrong current password: status=%d want 403 body=%s", w.Code, w.Body.String())
	}
	if !s.sessionOK(logged) {
		t.Fatal("a failed change revoked the current token")
	}
}

// A database that cannot be read rejects every session and login: a read
// failure is never taken as "allowed".
func TestUnreadableDatabaseRejectsSessions(t *testing.T) {
	s := authServer(t)
	tok := initAuth(t, s, "correct-horse-1")
	if !s.sessionOK(tok) {
		t.Fatal("token was rejected before the read failed")
	}
	if err := s.m.pg.Close(); err != nil {
		t.Fatal(err)
	}
	s.invalidateAccess()
	if s.sessionOK(tok) {
		t.Fatal("accepted a token while the database was unreadable")
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/auth/change-password", strings.NewReader(`{"old_password":"correct-horse-1","new_password":"correct-horse-2"}`))
	req.Header.Set("Authorization", "Bearer "+tok)
	s.authChangePassword(w, req)
	// 503, not 401: an outage must not sign the console out.
	if w.Code != 503 {
		t.Fatalf("change while unreadable: status=%d want 503 body=%s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	req = httptest.NewRequest("GET", "/api/tasks", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	s.requireAuth(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("an unreadable session reached the handler")
	})).ServeHTTP(w, req)
	if w.Code != 503 {
		t.Fatalf("API request while unreadable: status=%d want 503 body=%s", w.Code, w.Body.String())
	}
	if w := loginAs(s, s.authUser, "correct-horse-1"); w.Code != 503 {
		t.Fatalf("login while unreadable: status=%d want 503 body=%s", w.Code, w.Body.String())
	}
}

// Tokens issued before user accounts (subject ARTEX, no uid) resolve to the
// built-in account and are held to its password version, as before: version
// 0 accepts any, a later version only tokens that carry it.
func TestLegacyTokenResolvesToBuiltinAccount(t *testing.T) {
	s := authServer(t)
	if _, err := s.m.pg.InitAdminPassword(s.authUser, "$2a$10$abcdefghijklmnopqrstuuJ0123456789abcdefghijklmnopqrstu"); err != nil {
		t.Fatal(err)
	}
	// Simulate an account migrated at password version 0.
	if _, err := s.m.pg.Exec(`UPDATE users SET token_version=0 WHERE username=$1`, s.authUser); err != nil {
		t.Fatal(err)
	}
	s.invalidateAccess()
	legacy, err := signJWT(s.jwtKey)
	if err != nil {
		t.Fatal(err)
	}
	p, ok := s.sessionPrincipal(legacy)
	if !ok || !p.Admin || p.Username != s.authUser {
		t.Fatalf("legacy token at version 0: %+v %v; want the built-in admin", p, ok)
	}
	if _, err := s.m.pg.Exec(`UPDATE users SET token_version=3 WHERE username=$1`, s.authUser); err != nil {
		t.Fatal(err)
	}
	s.invalidateAccess()
	old, _ := signJWTVersion(s.jwtKey, 2)
	current, _ := signJWTVersion(s.jwtKey, 3)
	if s.sessionOK(legacy) || s.sessionOK(old) {
		t.Fatal("a legacy token from an older password version was accepted")
	}
	if !s.sessionOK(current) {
		t.Fatal("a legacy token at the current version was rejected")
	}
	// A uid-less token for any other subject is not a session.
	other, _ := signUserJWT(s.jwtKey, 0, "mallory", 3)
	if s.sessionOK(other) {
		t.Fatal("a uid-less token for another subject was accepted")
	}
}

func TestStreamLogsStopsWhenPasswordVersionChanges(t *testing.T) {
	s := authServer(t)
	tok := initAuth(t, s, "correct-horse-1")
	_, cursor := logSink.recent(0, 1)
	ready := make(chan struct{})
	var once sync.Once
	w := &flushNotify{ResponseWriter: httptest.NewRecorder(), notify: func() {
		once.Do(func() { close(ready) })
	}}
	req := requestWithToken("GET", fmt.Sprintf("/api/logs/stream?since=%d", cursor), tok)
	done := make(chan struct{})
	go func() {
		s.streamLogs(w, req)
		close(done)
	}()
	select {
	case <-ready:
	case <-time.After(2 * time.Second):
		t.Fatal("log stream did not start")
	}
	u, err := s.m.pg.GetUserByUsername(s.authUser)
	if err != nil || u == nil {
		t.Fatal(err)
	}
	if _, _, err := s.m.pg.RotateUserPassword(u.ID, "$2a$10$abcdefghijklmnopqrstuuJ0123456789abcdefghijklmnopqrstu", false); err != nil {
		t.Fatal(err)
	}
	s.invalidateAccess()
	logSink.add(LogLine{Text: "after password change"})
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("log stream stayed open after the password version changed")
	}
}

func requestWithToken(method, target, token string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	r.Header.Set("Authorization", "Bearer "+token)
	return r
}

type flushNotify struct {
	http.ResponseWriter
	notify func()
}

func (f *flushNotify) Flush() {
	f.notify()
	if fl, ok := f.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}
