package server

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"

	"github.com/Autumn-27/artex/config"
	"github.com/Autumn-27/artex/db"
)

const (
	jwtKeyFilename = "jwt.key"
	jwtTTL         = 7 * 24 * time.Hour
	keyChars       = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

	// The lower bound matches the setup page's frontend validation — validation that
	// lives only in the frontend is as good as none: hitting the API directly bypasses
	// it. The upper bound is bcrypt's hard limit: past 72 bytes GenerateFromPassword returns ErrPasswordTooLong; rejecting early beats a cryptic "password encryption failed".
	// Both apply to new passwords only (init, change-password); login never checks
	// length, so passwords set under the old 8-character minimum still log in.
	minPasswordRunes = 12
	maxPasswordBytes = 72

	pwdLimitTokenPrefix = "tok:"
)

// errDataSourceUnavailable is the uniform reply when a password-related read fails.
// These handlers must never mistake a failed read for "not set": authInit once let an
// unauthenticated request through on a database error, overwriting the admin password.
const errDataSourceUnavailable = "Data source temporarily unavailable, please retry later"

// validatePassword returns an empty string when passing, otherwise a reason ready to show the user.
func validatePassword(pw string) string {
	if utf8.RuneCountInString(pw) < minPasswordRunes {
		return fmt.Sprintf("Password must be at least %d characters", minPasswordRunes)
	}
	if len(pw) > maxPasswordBytes {
		return fmt.Sprintf("Password must not exceed %d bytes", maxPasswordBytes)
	}
	return ""
}

// jwtLegacyBaseDir is the second legacy key location (the executable's directory,
// where releases before ARTEX_JWT_KEY_DIR wrote the key). A var so tests can point it
// at a temp dir.
var jwtLegacyBaseDir = config.BaseDir

// loadOrCreateJWTKey reads the 32-byte signing key from keyDir/jwt.key. keyDir is
// ARTEX_JWT_KEY_DIR (the /app/keys volume in Docker) or the project base dir, NOT
// the browsable workspace root (dataDir) — the signing key must never be
// listable/downloadable via the file manager. When keyDir/jwt.key is missing, a key
// at dataDir/jwt.key, then at BaseDir()/jwt.key, is migrated (key preserved, so
// sessions stay valid) and the old file removed. Otherwise a random key is
// generated. An existing key file is never overwritten.
func loadOrCreateJWTKey(keyDir, dataDir string) ([]byte, error) {
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		return nil, fmt.Errorf("create jwt key dir: %w", err)
	}
	if err := os.Chmod(keyDir, 0o700); err != nil {
		return nil, fmt.Errorf("chmod jwt key dir: %w", err)
	}
	path := filepath.Join(keyDir, jwtKeyFilename)
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if err := migrateJWTKey(path, dataDir); err != nil {
			return nil, err
		}
	}
	data, err := os.ReadFile(path)
	if err == nil {
		key := strings.TrimSpace(string(data))
		if len(key) < 32 {
			return nil, fmt.Errorf("jwt key %s is shorter than 32 bytes; fix or remove it (it is never overwritten)", path)
		}
		return []byte(key), nil
	}
	if !os.IsNotExist(err) {
		return nil, fmt.Errorf("read jwt key: %w", err)
	}
	buf := make([]byte, 32)
	for i := range buf {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(keyChars))))
		if err != nil {
			return nil, fmt.Errorf("generate jwt key: %w", err)
		}
		buf[i] = keyChars[n.Int64()]
	}
	if err := writeNewJWTKey(path, buf); err != nil {
		return nil, fmt.Errorf("write jwt key: %w", err)
	}
	log.Printf("[auth] new JWT key written to %s", path)
	return buf, nil
}

// migrateJWTKey copies the first legacy key found (dataDir, then BaseDir) to dst
// and removes the old file. Candidates equal to dst are skipped.
func migrateJWTKey(dst, dataDir string) error {
	for _, src := range []string{
		filepath.Join(dataDir, jwtKeyFilename),
		filepath.Join(jwtLegacyBaseDir(), jwtKeyFilename),
	} {
		if samePath(src, dst) {
			continue
		}
		data, err := os.ReadFile(src)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			log.Printf("[auth] cannot read legacy JWT key %s: %v", src, err)
			continue
		}
		if err := writeNewJWTKey(dst, data); err != nil {
			return fmt.Errorf("migrate jwt key from %s: %w", src, err)
		}
		if err := os.Remove(src); err != nil {
			log.Printf("[auth] JWT key copied to %s but the old file %s could not be removed: %v", dst, src, err)
		}
		log.Printf("[auth] JWT key migrated from %s to %s", src, dst)
		return nil
	}
	return nil
}

// writeNewJWTKey creates path with mode 0600, failing if it already exists.
func writeNewJWTKey(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		_ = os.Remove(path)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}

func samePath(a, b string) bool {
	if absA, err := filepath.Abs(a); err == nil {
		a = absA
	}
	if absB, err := filepath.Abs(b); err == nil {
		b = absB
	}
	return a == b
}

// jwtIssuer and jwtAudience go into every new session token. Tokens issued
// before they were added carry neither claim and are still accepted.
const (
	jwtIssuer   = "artex"
	jwtAudience = "artex-api"
)

// sessionClaims carries the user id and the password version the token was
// signed under (users.token_version). Two changes in the same second get
// different versions, so a cutoff based on the issued-at second cannot leave
// the older token valid. Tokens from before user accounts have no uid and
// subject "ARTEX"; they resolve to the built-in account (sessionPrincipal).
type sessionClaims struct {
	Pwd int64 `json:"pwd"`
	UID int64 `json:"uid,omitempty"`
	jwt.RegisteredClaims
}

// signJWT issues a 7-day HS256 legacy-form token (subject ARTEX, no uid) at
// password version 0.
func signJWT(key []byte) (string, error) {
	return signJWTVersion(key, 0)
}

// signJWTVersion issues a 7-day HS256 legacy-form token bound to a password
// version. Login issues signUserJWT tokens; this form stays accepted.
func signJWTVersion(key []byte, version int64) (string, error) {
	return signUserJWT(key, 0, legacySubject, version)
}

// signUserJWT issues a 7-day HS256 session token for a user: subject is the
// username (what approvals record), uid the users id, pwd its token version.
func signUserJWT(key []byte, uid int64, username string, version int64) (string, error) {
	return jwt.NewWithClaims(jwt.SigningMethodHS256, sessionClaims{
		Pwd: version,
		UID: uid,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    jwtIssuer,
			Audience:  jwt.ClaimStrings{jwtAudience},
			Subject:   username,
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(jwtTTL)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
		},
	}).SignedString(key)
}

// parseSessionJWT returns the claims of tokenStr when it is a valid,
// non-expired session token. Only HS256 is accepted. The iss and aud claims
// are checked when present; tokens issued before they were added have neither.
func parseSessionJWT(tokenStr string, key []byte) (*sessionClaims, bool) {
	claims := &sessionClaims{}
	t, err := jwt.ParseWithClaims(tokenStr, claims, func(*jwt.Token) (any, error) {
		return key, nil
	}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}))
	if err != nil || !t.Valid {
		return nil, false
	}
	if claims.Issuer != "" && claims.Issuer != jwtIssuer {
		return nil, false
	}
	if len(claims.Audience) > 0 && !slices.Contains(claims.Audience, jwtAudience) {
		return nil, false
	}
	return claims, true
}

// verifyJWT returns true when tokenStr is a valid, non-expired session token
// (parseSessionJWT). version 0 means no password change is stored yet, and any
// valid token is accepted. A later version requires the token's pwd claim to
// equal it.
func verifyJWT(tokenStr string, key []byte, version int64) bool {
	claims, ok := parseSessionJWT(tokenStr, key)
	if !ok {
		return false
	}
	if version > 0 && claims.Pwd != version {
		return false
	}
	return true
}

// sessionOK reports whether token is a valid session of an enabled user at
// that user's current password version (sessionPrincipal).
func (s *Server) sessionOK(token string) bool {
	_, ok := s.sessionPrincipal(token)
	return ok
}

// jwtSubject returns the subject of tokenStr when it is a valid, non-expired
// session token (parseSessionJWT), and "" otherwise.
func jwtSubject(tokenStr string, key []byte) string {
	claims, ok := parseSessionJWT(tokenStr, key)
	if !ok {
		return ""
	}
	return claims.Subject
}

// approver is who a human decision is recorded for: the username of the
// request's session ("ARTEX" for the built-in account, as before).
func (s *Server) approver(r *http.Request) string {
	p, ok := s.sessionPrincipal(extractToken(r))
	if !ok {
		return ""
	}
	return p.Username
}

// extractToken reads the JWT from Authorization: Bearer only. URLs must never
// carry reusable session credentials, including for SSE. A cookie is never a
// session either: the browser attaches cookies to requests a foreign page makes,
// while a bearer token is put there by the caller. The console sends the bearer
// header on every API call; its artex_token cookie only tells the Next.js
// route guard (web/src/proxy.ts) that a login happened.
func extractToken(r *http.Request) string {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimPrefix(h, "Bearer ")
	}
	return ""
}

// originMatchesRequest checks strictly whether the Origin header matches the
// request's scheme and host:port, without trusting Sec-Fetch-Site. Used by
// cors() before echoing Access-Control-Allow-Origin so a non-browser caller or
// proxy cannot trigger reflection of an arbitrary Origin via Sec-Fetch-Site.
func originMatchesRequest(r *http.Request) bool {
	o, err := url.Parse(r.Header.Get("Origin"))
	if err != nil || o.Host == "" {
		return false
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return strings.EqualFold(o.Scheme, scheme) && hostWithPort(o.Host, scheme) == hostWithPort(r.Host, scheme)
}

// hostWithPort returns host in lower case with its port, the scheme's default
// when host names none.
func hostWithPort(host, scheme string) string {
	u := url.URL{Host: host}
	port := u.Port()
	if port == "" {
		port = "80"
		if scheme == "https" {
			port = "443"
		}
	}
	return strings.ToLower(u.Hostname()) + ":" + port
}

// loopbackOrigin reports whether the Origin and the request target are both
// loopback names, on any port. `next dev` serves the console on :3000 and opens
// the live streams directly against the Go backend on :8787, which is a
// cross-origin request that the strict same-origin policy refuses. Only cors()
// uses this.
func loopbackOrigin(r *http.Request) bool {
	o, err := url.Parse(r.Header.Get("Origin"))
	if err != nil || o.Host == "" {
		return false
	}
	target := url.URL{Host: r.Host}
	return isLoopbackHost(o.Hostname()) && isLoopbackHost(target.Hostname())
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// requireAuth wraps h with JWT validation.
// /api/auth/*, /api/health and /api/ready are exempt. The session is only ever
// the bearer token (extractToken), so a foreign page cannot act with the
// operator's session through a cookie the browser attaches on its own.
func (s *Server) requireAuth(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if strings.HasPrefix(p, "/api/auth/") || p == "/api/health" || p == "/api/ready" {
			h.ServeHTTP(w, r)
			return
		}
		tok := extractToken(r)
		if tok == "" {
			writeErr(w, 401, "Unauthorized")
			return
		}
		_, ok, err := s.resolveSession(tok)
		if err != nil {
			// The account could not be read: not a rejected session, so not a
			// 401, which would sign the console out on a database outage.
			writeErr(w, 503, errDataSourceUnavailable)
			return
		}
		if !ok {
			writeErr(w, 401, "token is invalid or expired")
			return
		}
		h.ServeHTTP(w, r)
	})
}

// GET /api/auth/status — reports whether the admin password has been initialised:
// whether the built-in account (adminUsername) has a password on its users row.
// A read failure must answer 503, not initialized:false: on initialized:false the
// frontend ships the user to /setup to set a password (login/page.tsx); wrapping a
// database outage in a 200 pushes the user toward overwriting the existing password.
func (s *Server) authStatus(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	u, err := pg.GetUserByUsername(s.adminUsername())
	if err != nil {
		writeErr(w, 503, errDataSourceUnavailable)
		return
	}
	writeJSON(w, 200, map[string]any{"initialized": u != nil && u.PasswordHash != ""})
}

// setupTokenOut is where the setup token is printed: the stderr of the process.
// It is a variable so that tests can capture it.
var setupTokenOut io.Writer = os.Stderr

// initSetupToken generates the one-time setup token when the built-in account
// has no password and prints it on the server console. Without it, anyone who
// can reach the port before the operator could claim the instance through POST
// /api/auth/init. The token goes to stderr directly, not through the standard
// logger: the log sink keeps every line for /api/logs and persists it.
func (s *Server) initSetupToken() {
	if s.m == nil || s.m.pg == nil {
		return
	}
	var u *db.User
	var err error
	for attempt := 1; attempt <= 3; attempt++ {
		u, err = s.m.pg.GetUserByUsername(s.adminUsername())
		if err == nil {
			if u != nil && u.PasswordHash != "" {
				return
			}
			break
		}
		log.Printf("[auth] password lookup attempt %d/3: %v", attempt, err)
		if attempt < 3 {
			time.Sleep(time.Duration(attempt) * 100 * time.Millisecond)
		}
	}
	if err != nil {
		log.Printf("[auth] password lookup failed; not issuing a setup token: %v", err)
		return
	}
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		log.Fatalf("[auth] generate setup token: %v", err)
	}
	token := hex.EncodeToString(buf)
	s.setupMu.Lock()
	s.setupToken = token
	s.setupMu.Unlock()
	fmt.Fprintln(setupTokenOut, time.Now().Format("2006/01/02 15:04:05"), "[auth] no admin password is set. Setup token for the /setup page:", token)
	log.Printf("[auth] no admin password is set. The setup token for the /setup page was printed on the server console (stderr); it is not kept in this log")
}

// checkSetupToken compares got with the active setup token in constant time.
// It fails when no token is active.
func (s *Server) checkSetupToken(got string) bool {
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	return s.setupToken != "" && subtle.ConstantTimeCompare([]byte(got), []byte(s.setupToken)) == 1
}

// audit records one auth_audit row, best effort: a failed write is logged and
// never changes the response.
func (s *Server) audit(r *http.Request, e db.AuthAudit) {
	pg := s.pgDB()
	if pg == nil {
		return
	}
	if e.ClientIP == "" && r != nil {
		e.ClientIP = clientIP(r, s.trustedProxies)
	}
	if e.Actor == "" && r != nil {
		if p := currentPrincipal(r); p != nil {
			e.Actor = p.Username
		}
	}
	if err := pg.RecordAuthAudit(e); err != nil {
		log.Printf("[auth] audit %s: %v", e.Action, err)
	}
}

// POST /api/auth/init — sets the built-in account's password for the first time;
// rejected if already set. Requires the setup token from the server log.
func (s *Server) authInit(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	existing, err := pg.GetUserByUsername(s.adminUsername())
	if err != nil {
		writeErr(w, 503, errDataSourceUnavailable)
		return
	}
	if existing != nil && existing.PasswordHash != "" {
		writeErr(w, 403, "Password is already set")
		return
	}
	var req struct {
		Password   string `json:"password"`
		SetupToken string `json:"setup_token"`
	}
	if err := decode(w, r, &req); err != nil || req.Password == "" {
		writeErr(w, 400, "Password cannot be empty")
		return
	}
	// 403, not 401: the frontend treats any 401 as an expired session and redirects to /login.
	if !s.checkSetupToken(req.SetupToken) {
		writeErr(w, 403, "Invalid setup token. The server log prints it at startup while no password is set")
		return
	}
	if msg := validatePassword(req.Password); msg != "" {
		writeErr(w, 400, msg)
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		writeErr(w, 500, "Password encryption failed")
		return
	}
	// The hash and version commit in one statement that only fills an empty
	// password: the read above is only a fast-fail path. bcrypt runs tens of
	// milliseconds, another request may set the password meanwhile, and the read
	// check itself can fail under an outage.
	u, err := pg.InitAdminPassword(s.adminUsername(), string(hash))
	if errors.Is(err, db.ErrPasswordSet) {
		writeErr(w, 403, "Password is already set")
		return
	}
	if err != nil {
		writeErr(w, 500, "Save failed: "+err.Error())
		return
	}
	s.setupMu.Lock()
	s.setupToken = ""
	s.setupMu.Unlock()
	s.invalidateAccess()
	s.audit(r, db.AuthAudit{UserID: &u.ID, Username: u.Username, Actor: u.Username, Action: "init", Result: db.AuditSuccess, Message: "initial administrator password set"})
	tok, err := signUserJWT(s.jwtKey, u.ID, u.Username, u.TokenVersion)
	if err != nil {
		writeErr(w, 500, "token generation failed")
		return
	}
	writeJSON(w, 200, map[string]any{"token": tok})
}

// POST /api/auth/change-password — changes the caller's own password. Requires a
// valid token (this route is under /api/auth/* which requireAuth exempts, so the
// token is validated here) AND the current password. It is the one action an
// account that must change its password may take.
func (s *Server) authChangePassword(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	p, ok, err := s.resolveSession(extractToken(r))
	if err != nil {
		writeErr(w, 503, errDataSourceUnavailable)
		return
	}
	if !ok {
		writeErr(w, 401, "Unauthorized")
		return
	}
	if wait := s.passwordChangeWait(r); wait > 0 {
		secs := int((wait + time.Second - 1) / time.Second)
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeErr(w, 429, fmt.Sprintf("Too many password change attempts, try again in %d seconds", secs))
		return
	}
	var req struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if err := decode(w, r, &req); err != nil {
		writeErr(w, 400, "Invalid request format")
		return
	}
	if req.NewPassword == "" {
		writeErr(w, 400, "New password cannot be empty")
		return
	}
	if msg := validatePassword(req.NewPassword); msg != "" {
		writeErr(w, 400, msg)
		return
	}
	var u *db.User
	if p.UserID != 0 {
		u, err = pg.GetUserByID(p.UserID)
	} else {
		u, err = pg.GetUserByUsername(s.adminUsername())
	}
	if err != nil {
		writeErr(w, 503, errDataSourceUnavailable)
		return
	}
	if u == nil || u.PasswordHash == "" {
		writeErr(w, 403, "Password not initialized; set a password first")
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(req.OldPassword)); err != nil {
		// 403, not 401: the frontend treats any 401 as an expired session and
		// redirects to /login. A wrong current password is a failed re-check on
		// a valid session, like authInit's bad setup token.
		s.audit(r, db.AuthAudit{UserID: &u.ID, Username: u.Username, Actor: u.Username, Action: "change_password", Result: db.AuditFailure, Message: "current password is wrong"})
		writeErr(w, 403, "Current password is wrong")
		return
	}
	newHash, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		writeErr(w, 500, "Password encryption failed")
		return
	}
	// Hash and version commit together. A failed write returns 500 and leaves
	// the previous session valid. This response has no replacement token.
	if _, _, err := pg.RotateUserPassword(u.ID, string(newHash), false); err != nil {
		writeErr(w, 500, "Save failed: "+err.Error())
		return
	}
	s.invalidateAccess()
	s.passwordChangeReset(r)
	s.audit(r, db.AuthAudit{UserID: &u.ID, Username: u.Username, Actor: u.Username, Action: "change_password", Result: db.AuditSuccess})
	writeJSON(w, 200, map[string]any{"ok": true})
}

// passwordChangeWait records one authenticated change-password attempt against
// the client IP and the session token. Either bucket can block; rotating the
// source address with a stolen token still hits the token bucket.
func (s *Server) passwordChangeWait(r *http.Request) time.Duration {
	if s.pwdLimit == nil {
		return 0
	}
	ip := clientIP(r, s.trustedProxies)
	tok := pwdLimitTokenPrefix + extractToken(r)
	return max(s.pwdLimit.allow(ip), s.pwdLimit.allow(tok))
}

func (s *Server) passwordChangeReset(r *http.Request) {
	if s.pwdLimit == nil {
		return
	}
	s.pwdLimit.reset(clientIP(r, s.trustedProxies))
	s.pwdLimit.reset(pwdLimitTokenPrefix + extractToken(r))
}

// POST /api/auth/login — validates username/password against users and returns a JWT.
func (s *Server) authLogin(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	s.login(w, r, pg.GetUserByUsername)
}

// dummyHash is compared against when the username is unknown, so an unknown
// name costs the same bcrypt work as a wrong password.
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("artex-no-such-user-placeholder"), bcrypt.DefaultCost)

// login is authLogin past the data-source check; lookup is
// pg.GetUserByUsername, a parameter so tests can run it without PostgreSQL.
// Every attempt counts against the caller's IP (s.loginLimit, keyed by
// clientIP) and a successful one clears it. There is no per-account lockout
// (it would let anyone lock the ARTEX account out) and no password length
// check here. Usernames match case-insensitively; the built-in account still
// signs in as "ARTEX".
func (s *Server) login(w http.ResponseWriter, r *http.Request, lookup func(string) (*db.User, error)) {
	ip := clientIP(r, s.trustedProxies)
	if wait := s.loginLimit.allow(ip); wait > 0 {
		secs := int((wait + time.Second - 1) / time.Second)
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeErr(w, 429, fmt.Sprintf("Too many login attempts, try again in %d seconds", secs))
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decode(w, r, &req); err != nil {
		writeErr(w, 400, "Invalid request format")
		return
	}
	name := strings.TrimSpace(req.Username)
	var u *db.User
	if name != "" {
		var err error
		if u, err = lookup(name); err != nil {
			writeErr(w, 503, errDataSourceUnavailable)
			return
		}
	}
	fail := func(uid *int64, msg string) {
		s.audit(r, db.AuthAudit{UserID: uid, Username: name, Actor: name, Action: "login", Result: db.AuditFailure, ClientIP: ip, Message: msg})
		writeErr(w, 401, "Incorrect username or password")
	}
	if u == nil {
		_ = bcrypt.CompareHashAndPassword(dummyHash, []byte(req.Password))
		fail(nil, "unknown user")
		return
	}
	if u.PasswordHash == "" {
		if strings.EqualFold(u.Username, s.adminUsername()) {
			writeErr(w, 403, "Password not initialized; set a password first")
			return
		}
		_ = bcrypt.CompareHashAndPassword(dummyHash, []byte(req.Password))
		fail(&u.ID, "account has no local password")
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(req.Password)); err != nil {
		fail(&u.ID, "wrong password")
		return
	}
	if u.DisabledAt != nil {
		fail(&u.ID, "account disabled")
		return
	}
	s.loginLimit.reset(ip)
	tok, err := signUserJWT(s.jwtKey, u.ID, u.Username, u.TokenVersion)
	if err != nil {
		writeErr(w, 500, "token generation failed")
		return
	}
	if pg := s.pgDB(); pg != nil {
		if err := pg.MarkUserLogin(u.ID); err != nil {
			log.Printf("[auth] record login of user %d: %v", u.ID, err)
		}
	}
	s.audit(r, db.AuthAudit{UserID: &u.ID, Username: u.Username, Actor: u.Username, Action: "login", Result: db.AuditSuccess, ClientIP: ip})
	writeJSON(w, 200, map[string]any{"token": tok, "must_change_password": u.MustChangePassword})
}
