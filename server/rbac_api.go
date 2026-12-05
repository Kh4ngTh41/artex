// Ported from AntiFox (AGPL-3.0), server/rbac.go
//
// User, role and login-audit API (/api/rbac/*). Reads need rbac:read; every
// change is admin-only (rbac_routes.go).

package server

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"golang.org/x/crypto/bcrypt"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/server/perm"
)

func (s *Server) registerRBACRoutes(mux *apiMux) {
	s.handle(mux, "GET /api/rbac/me", perm.Authenticated, s.rbacMe)
	s.handle(mux, "GET /api/rbac/metadata", perm.Authenticated, s.rbacMetadata)
	s.handle(mux, "GET /api/rbac/users", perm.Authenticated, s.rbacListUsers)
	s.handle(mux, "POST /api/rbac/users", perm.Authenticated, s.rbacCreateUser)
	s.handle(mux, "PUT /api/rbac/users/{id}", perm.Authenticated, s.rbacUpdateUser)
	s.handle(mux, "DELETE /api/rbac/users/{id}", perm.Authenticated, s.rbacDeleteUser)
	s.handle(mux, "GET /api/rbac/roles", perm.Authenticated, s.rbacListRoles)
	s.handle(mux, "POST /api/rbac/roles", perm.Authenticated, s.rbacCreateRole)
	s.handle(mux, "PUT /api/rbac/roles/{id}", perm.Authenticated, s.rbacUpdateRole)
	s.handle(mux, "DELETE /api/rbac/roles/{id}", perm.Authenticated, s.rbacDeleteRole)
	s.handle(mux, "GET /api/rbac/audit", perm.Authenticated, s.rbacAudit)
}

// rbacError maps store errors to a status and message.
func rbacError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrUsernameTaken):
		writeErr(w, 409, "Username already exists")
	case errors.Is(err, db.ErrUserInvalid), errors.Is(err, db.ErrRoleInvalid):
		writeErr(w, 400, err.Error())
	case errors.Is(err, db.ErrRoleNotFound):
		writeErr(w, 404, err.Error())
	case errors.Is(err, db.ErrUserDisabled):
		writeErr(w, 404, "User not found")
	case errors.Is(err, db.ErrRoleSystem), errors.Is(err, db.ErrLastAdmin), errors.Is(err, db.ErrUserProtected),
		errors.Is(err, db.ErrLastBreakGlass):
		writeErr(w, 409, err.Error())
	default:
		writeErr(w, 500, "Save failed: "+err.Error())
	}
}

// GET /api/rbac/me — the caller's account, roles and permissions.
func (s *Server) rbacMe(w http.ResponseWriter, r *http.Request) {
	p := currentPrincipal(r)
	if p == nil {
		writeErr(w, 401, "Unauthorized")
		return
	}
	out := map[string]any{
		"username":             p.Username,
		"admin":                p.Admin,
		"must_change_password": p.MustChange,
		"roles":                []string{},
		"permissions":          db.AllPermissionKeys(),
		"scope":                db.ScopeAll,
	}
	if p.access != nil {
		out["user"] = p.access.User
		out["roles"] = p.access.Roles
		out["permissions"] = p.access.SortedPermissions()
		out["scope"] = p.access.Scope
	}
	writeJSON(w, 200, out)
}

// GET /api/rbac/metadata — the permission catalog, scopes and roles.
func (s *Server) rbacMetadata(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	roles, err := pg.ListRoles()
	if err != nil {
		writeErr(w, 500, "List roles failed")
		return
	}
	writeJSON(w, 200, map[string]any{
		"resources": db.RBACResources,
		"scopes":    []string{db.ScopeAll, db.ScopeAssigned, db.ScopeOwn},
		"roles":     roles,
	})
}

func (s *Server) rbacListUsers(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	users, err := pg.ListUsersWithRoles()
	if err != nil {
		writeErr(w, 500, "List users failed")
		return
	}
	if users == nil {
		users = []db.UserWithRoles{}
	}
	writeJSON(w, 200, map[string]any{"users": users})
}

func hashNewPassword(w http.ResponseWriter, pw string) (string, bool) {
	if msg := validatePassword(pw); msg != "" {
		writeErr(w, 400, msg)
		return "", false
	}
	h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		writeErr(w, 500, "Password encryption failed")
		return "", false
	}
	return string(h), true
}

// POST /api/rbac/users — create a local user. A new administrator must
// change the password on first login.
func (s *Server) rbacCreateUser(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var req struct {
		Username    string   `json:"username"`
		DisplayName string   `json:"display_name"`
		Email       string   `json:"email"`
		Password    string   `json:"password"`
		RoleIDs     []string `json:"role_ids"`
	}
	if err := decode(w, r, &req); err != nil {
		writeErr(w, 400, "Invalid request format")
		return
	}
	if strings.TrimSpace(req.Username) == "" {
		writeErr(w, 400, "Username is required")
		return
	}
	hash, ok := hashNewPassword(w, req.Password)
	if !ok {
		return
	}
	var email *string
	if e := strings.TrimSpace(req.Email); e != "" {
		email = &e
	}
	mustChange := false
	for _, id := range req.RoleIDs {
		if id == db.RoleAdmin {
			mustChange = true
		}
	}
	u, err := pg.CreateUserWithRoles(db.NewUser{Username: req.Username, DisplayName: req.DisplayName, Email: email, PasswordHash: hash}, req.RoleIDs, mustChange)
	if err != nil {
		rbacError(w, err)
		return
	}
	s.invalidateAccess()
	s.audit(r, db.AuthAudit{UserID: &u.ID, Username: u.Username, Action: "user.create", Result: db.AuditSuccess,
		Message: "roles: " + strings.Join(req.RoleIDs, ",")})
	writeJSON(w, 200, map[string]any{"user": u})
}

func pathUserID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 400, "Invalid user id")
		return 0, false
	}
	return id, true
}

// PUT /api/rbac/users/{id} — change display name, enabled state, roles or
// reset the password. Omitted fields are left as they are.
func (s *Server) rbacUpdateUser(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathUserID(w, r)
	if !ok {
		return
	}
	var req struct {
		DisplayName *string   `json:"display_name"`
		Enabled     *bool     `json:"enabled"`
		RoleIDs     *[]string `json:"role_ids"`
		Password    string    `json:"password"`
	}
	if err := decode(w, r, &req); err != nil {
		writeErr(w, 400, "Invalid request format")
		return
	}
	u, err := pg.GetUserByID(id)
	if err != nil {
		writeErr(w, 503, errDataSourceUnavailable)
		return
	}
	if u == nil {
		writeErr(w, 404, "User not found")
		return
	}
	var hash string
	if req.Password != "" {
		if hash, ok = hashNewPassword(w, req.Password); !ok {
			return
		}
	}
	defer s.invalidateAccess()
	if req.DisplayName != nil {
		if err := pg.UpdateUserDisplayName(id, *req.DisplayName); err != nil {
			rbacError(w, err)
			return
		}
	}
	if req.RoleIDs != nil {
		if err := pg.SetUserRoles(id, *req.RoleIDs); err != nil {
			rbacError(w, err)
			return
		}
		s.audit(r, db.AuthAudit{UserID: &id, Username: u.Username, Action: "user.roles", Result: db.AuditSuccess,
			Message: "roles: " + strings.Join(*req.RoleIDs, ",")})
	}
	if req.Enabled != nil {
		if p := currentPrincipal(r); p != nil && p.UserID == id && !*req.Enabled {
			writeErr(w, 409, "You cannot disable your own account")
			return
		}
		if err := pg.SetUserEnabled(id, *req.Enabled); err != nil {
			rbacError(w, err)
			return
		}
		action := "user.enable"
		if !*req.Enabled {
			action = "user.disable"
		}
		s.audit(r, db.AuthAudit{UserID: &id, Username: u.Username, Action: action, Result: db.AuditSuccess})
	}
	if hash != "" {
		if _, _, err := pg.RotateUserPassword(id, hash, false); err != nil {
			rbacError(w, err)
			return
		}
		s.audit(r, db.AuthAudit{UserID: &id, Username: u.Username, Action: "user.reset_password", Result: db.AuditSuccess})
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// DELETE /api/rbac/users/{id}
func (s *Server) rbacDeleteUser(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathUserID(w, r)
	if !ok {
		return
	}
	if p := currentPrincipal(r); p != nil && p.UserID == id {
		writeErr(w, 409, "You cannot delete your own account")
		return
	}
	u, err := pg.GetUserByID(id)
	if err != nil {
		writeErr(w, 503, errDataSourceUnavailable)
		return
	}
	if u == nil {
		writeErr(w, 404, "User not found")
		return
	}
	if err := pg.DeleteUser(id); err != nil {
		rbacError(w, err)
		return
	}
	s.invalidateAccess()
	s.audit(r, db.AuthAudit{Username: u.Username, Action: "user.delete", Result: db.AuditSuccess})
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) rbacListRoles(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	roles, err := pg.ListRoles()
	if err != nil {
		writeErr(w, 500, "List roles failed")
		return
	}
	if roles == nil {
		roles = []db.Role{}
	}
	writeJSON(w, 200, map[string]any{"roles": roles})
}

type roleRequest struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Scope       string   `json:"scope"`
	Permissions []string `json:"permissions"`
}

func (s *Server) saveRole(w http.ResponseWriter, r *http.Request, id string) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var req roleRequest
	if err := decode(w, r, &req); err != nil {
		writeErr(w, 400, "Invalid request format")
		return
	}
	role, err := pg.SaveRole(id, db.RoleInput{Name: req.Name, Description: req.Description, Scope: req.Scope, Permissions: req.Permissions})
	if err != nil {
		rbacError(w, err)
		return
	}
	s.invalidateAccess()
	action := "role.update"
	if id == "" {
		action = "role.create"
	}
	s.audit(r, db.AuthAudit{Action: action, Result: db.AuditSuccess, Message: role.ID + " " + strings.Join(role.Permissions, ",")})
	writeJSON(w, 200, map[string]any{"role": role})
}

func (s *Server) rbacCreateRole(w http.ResponseWriter, r *http.Request) { s.saveRole(w, r, "") }

func (s *Server) rbacUpdateRole(w http.ResponseWriter, r *http.Request) {
	s.saveRole(w, r, r.PathValue("id"))
}

func (s *Server) rbacDeleteRole(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id := r.PathValue("id")
	if err := pg.DeleteRole(id); err != nil {
		rbacError(w, err)
		return
	}
	s.invalidateAccess()
	s.audit(r, db.AuthAudit{Action: "role.delete", Result: db.AuditSuccess, Message: id})
	writeJSON(w, 200, map[string]any{"ok": true})
}

// GET /api/rbac/audit?username=&action=&result=&limit=&offset=
func (s *Server) rbacAudit(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	rows, total, err := pg.ListAuthAudit(db.AuthAuditFilter{Username: q.Get("username"), Action: q.Get("action"),
		Result: q.Get("result"), Limit: limit, Offset: offset})
	if err != nil {
		writeErr(w, 500, "List audit failed")
		return
	}
	writeJSON(w, 200, map[string]any{"entries": rows, "total": total})
}
