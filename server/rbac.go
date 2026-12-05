// Ported from AntiFox (AGPL-3.0), server/rbac_enforce.go and server/auth.go
//
// Session principals: who a session token belongs to and what that user may
// do. Tokens carry the user id (uid) and the user's password version (pwd);
// tokens from before user accounts carry subject "ARTEX" and no uid, and
// resolve to the built-in ARTEX account.

package server

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/Autumn-27/artex/db"
)

// legacySubject is the subject of every token issued before user accounts.
const legacySubject = "ARTEX"

// accessTTL bounds how long a resolved access stays cached. Changes made
// through this server drop the cache at once; the TTL covers changes made
// directly in the database (reset-password.sh).
const accessTTL = 5 * time.Second

// principal is the user behind a request's session.
type principal struct {
	UserID     int64
	Username   string
	Admin      bool
	MustChange bool
	access     *db.Access // nil only without a database (tests)
}

// can reports whether the principal may do action on resource.
func (p *principal) can(resource, action string) bool {
	if p == nil {
		return false
	}
	if p.Admin {
		return true
	}
	return p.access.Can(resource, action)
}

type principalKey struct{}

// currentPrincipal returns the principal requirePerm attached to the request,
// or nil on a public route.
func currentPrincipal(r *http.Request) *principal {
	p, _ := r.Context().Value(principalKey{}).(*principal)
	return p
}

func withPrincipal(r *http.Request, p *principal) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), principalKey{}, p))
}

// accessCache holds resolved accesses by user id, and the id of the
// built-in account legacy tokens resolve to.
type accessCache struct {
	mu      sync.Mutex
	entries map[int64]accessEntry
	adminID int64
	adminAt time.Time
}

type accessEntry struct {
	acc *db.Access
	at  time.Time
}

// invalidateAccess drops every cached access. Call it after any change to
// users, roles, grants or passwords.
func (s *Server) invalidateAccess() {
	s.accessCache.mu.Lock()
	s.accessCache.entries = nil
	s.accessCache.adminID = 0
	s.accessCache.mu.Unlock()
}

// adminUsername is the built-in account: the one setup initializes and
// legacy tokens resolve to. Tests set authUser to keep a shared database
// apart.
func (s *Server) adminUsername() string {
	if s.authUser != "" {
		return s.authUser
	}
	return legacySubject
}

func (s *Server) pgDB() *db.DB {
	if s.m == nil {
		return nil
	}
	return s.m.pg
}

// builtinAdminID returns the users id of adminUsername, 0 when there is no
// such user.
func (s *Server) builtinAdminID(pg *db.DB) (int64, error) {
	c := &s.accessCache
	c.mu.Lock()
	if c.adminID != 0 && time.Since(c.adminAt) < accessTTL {
		id := c.adminID
		c.mu.Unlock()
		return id, nil
	}
	c.mu.Unlock()
	u, err := pg.GetUserByUsername(s.adminUsername())
	if err != nil || u == nil {
		return 0, err
	}
	c.mu.Lock()
	c.adminID, c.adminAt = u.ID, time.Now()
	c.mu.Unlock()
	return u.ID, nil
}

// resolveAccess returns the user's access, from the cache when fresh. A
// read error is returned, never treated as "no access".
func (s *Server) resolveAccess(pg *db.DB, userID int64) (*db.Access, error) {
	c := &s.accessCache
	c.mu.Lock()
	if e, ok := c.entries[userID]; ok && time.Since(e.at) < accessTTL {
		c.mu.Unlock()
		return e.acc, nil
	}
	c.mu.Unlock()
	acc, err := pg.ResolveAccess(userID)
	if err != nil || acc == nil {
		return nil, err
	}
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[int64]accessEntry{}
	}
	c.entries[userID] = accessEntry{acc: acc, at: time.Now()}
	c.mu.Unlock()
	return acc, nil
}

// sessionPrincipal returns the principal of a valid session token. A token
// is valid when its signature, expiry, issuer and audience check out
// (parseSessionJWT), its user exists and is enabled, and its password
// version matches the user's (verifyJWT's rule: version 0 accepts any).
// A failed database read rejects the token.
func (s *Server) sessionPrincipal(token string) (*principal, bool) {
	p, ok, _ := s.resolveSession(token)
	return p, ok
}

// resolveSession is sessionPrincipal with the reason for a refusal: err is
// set when the account could not be read (the database is unavailable), so
// the caller can answer 503 rather than 401 and the console keeps the
// session. Either way the session is not accepted.
func (s *Server) resolveSession(token string) (*principal, bool, error) {
	if token == "" {
		return nil, false, nil
	}
	claims, ok := parseSessionJWT(token, s.jwtKey)
	if !ok {
		return nil, false, nil
	}
	pg := s.pgDB()
	if pg == nil {
		// No database (unit tests only: the server refuses to start without
		// one). Only a legacy token, for the built-in admin, is accepted.
		if claims.UID != 0 || claims.Subject != legacySubject {
			return nil, false, nil
		}
		return &principal{Username: s.adminUsername(), Admin: true}, true, nil
	}
	uid := claims.UID
	if uid == 0 {
		if claims.Subject != legacySubject {
			return nil, false, nil
		}
		id, err := s.builtinAdminID(pg)
		if err != nil {
			return nil, false, err
		}
		if id == 0 {
			return nil, false, nil
		}
		uid = id
	}
	acc, err := s.resolveAccess(pg, uid)
	if err != nil {
		return nil, false, err
	}
	if acc == nil {
		return nil, false, nil
	}
	u := acc.User
	if u.DisabledAt != nil {
		return nil, false, nil
	}
	if u.TokenVersion > 0 && claims.Pwd != u.TokenVersion {
		return nil, false, nil
	}
	return &principal{UserID: u.ID, Username: u.Username, Admin: acc.Admin, MustChange: u.MustChangePassword, access: acc}, true, nil
}

// authorize decides a request on an authenticated route for p. It returns
// 0 when allowed, otherwise the status and message to answer with. 403, not
// 401: the console treats 401 as an expired session.
func authorize(p *principal, pattern string) (int, string) {
	if selfRoutes[pattern] {
		return 0, ""
	}
	if p.MustChange {
		return 403, "Password change required: change your password before continuing"
	}
	if p.Admin {
		return 0, ""
	}
	ra, ok := routeAccessFor(pattern)
	if !ok || ra.adminOnly {
		return 403, "Forbidden: administrators only"
	}
	if !p.can(ra.resource, ra.action) {
		return 403, "Forbidden: your role lacks " + db.PermKey(ra.resource, ra.action)
	}
	return 0, ""
}
