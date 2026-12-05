// Ported from AntiFox (AGPL-3.0), db/rbac.go
//
// Roles, grants and login audit on top of the users table (0029_users.sql,
// 0034_rbac.sql). AntiFox keeps its own rbac_users table; ARTEX uses users.

package db

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// System role ids. Their grants are rebuilt by EnsureRBAC at every start.
const (
	RoleAdmin    = "admin"
	RoleOperator = "operator"
	RoleViewer   = "viewer"
)

// Role scopes (AntiFox). Stored and shown; rows are not filtered by scope yet.
const (
	ScopeAll      = "all"
	ScopeAssigned = "assigned"
	ScopeOwn      = "own"
)

// Actions a grant can name.
const (
	ActionRead   = "read"
	ActionWrite  = "write"
	ActionDelete = "delete"
)

var (
	ErrRoleNotFound  = errors.New("role not found")
	ErrRoleSystem    = errors.New("system roles cannot be changed or deleted")
	ErrRoleInvalid   = errors.New("invalid role")
	ErrLastAdmin     = errors.New("the last enabled administrator cannot lose the admin role, be disabled or be deleted")
	ErrUserProtected = errors.New("the break-glass account cannot be deleted")
	ErrPasswordSet   = errors.New("the password is already set")
)

// Resource is one row of the permission matrix: a resource and the actions it
// supports.
type Resource struct {
	Name    string   `json:"name"`
	Actions []string `json:"actions"`
}

// RBACResources is the permission catalog. A route maps to one (resource,
// action) pair (server/rbac_routes.go). User and role management, and the
// self-update routes, are admin-only and have no grant: a grant that lets a
// user edit roles would let them make themselves admin. rbac:read lets a
// custom role see users, roles and the login audit.
var RBACResources = []Resource{
	{"dashboard", []string{ActionRead}},
	{"task", []string{ActionRead, ActionWrite, ActionDelete}},
	{"finding", []string{ActionRead, ActionWrite, ActionDelete}},
	{"traffic", []string{ActionRead, ActionWrite, ActionDelete}},
	{"asset", []string{ActionRead, ActionWrite, ActionDelete}},
	{"credential", []string{ActionRead, ActionWrite}},
	{"workspace", []string{ActionRead, ActionWrite, ActionDelete}},
	{"browser", []string{ActionRead, ActionWrite}},
	{"intercept", []string{ActionRead, ActionWrite}},
	{"notify", []string{ActionRead, ActionWrite}},
	{"agent", []string{ActionRead, ActionWrite}},
	{"skill", []string{ActionRead, ActionWrite, ActionDelete}},
	{"mcp", []string{ActionRead, ActionWrite}},
	{"tool", []string{ActionRead, ActionWrite}},
	{"llm", []string{ActionRead, ActionWrite}},
	{"log", []string{ActionRead}},
	{"config", []string{ActionRead, ActionWrite}},
	{"rbac", []string{ActionRead}},
}

// PermKey is the "resource:action" form used in the API and in Access.
func PermKey(resource, action string) string { return resource + ":" + action }

// ValidPermission reports whether resource:action is in the catalog.
func ValidPermission(resource, action string) bool {
	for _, r := range RBACResources {
		if r.Name == resource {
			return slices.Contains(r.Actions, action)
		}
	}
	return false
}

// AllPermissionKeys lists every catalog permission as resource:action.
func AllPermissionKeys() []string {
	var out []string
	for _, r := range RBACResources {
		for _, a := range r.Actions {
			out = append(out, PermKey(r.Name, a))
		}
	}
	return out
}

// operatorNoWrite are the resources an operator reads but does not change:
// LLM credentials, MCP servers and custom tools (both configure code that
// runs on the host or in the sandbox), and system settings.
var operatorNoWrite = map[string]bool{"llm": true, "mcp": true, "tool": true, "config": true, "rbac": true}

// viewerRead are the resources a viewer reads. Task credentials, the
// workspace file manager, LLM, MCP, tool and notification configuration, the
// server log, settings and accounts are left out: they hold secrets or
// operational detail a read-only reviewer does not need.
var viewerRead = map[string]bool{"dashboard": true, "task": true, "finding": true, "traffic": true,
	"asset": true, "browser": true, "intercept": true, "agent": true, "skill": true}

// SystemRolePermissions returns the grants of a system role.
func SystemRolePermissions(role string) []string {
	var out []string
	for _, r := range RBACResources {
		for _, a := range r.Actions {
			var ok bool
			switch role {
			case RoleAdmin:
				ok = true
			case RoleOperator:
				ok = r.Name != "rbac" && (a == ActionRead || !operatorNoWrite[r.Name])
			case RoleViewer:
				ok = a == ActionRead && viewerRead[r.Name]
			}
			if ok {
				out = append(out, PermKey(r.Name, a))
			}
		}
	}
	return out
}

func isSystemRole(id string) bool { return id == RoleAdmin || id == RoleOperator || id == RoleViewer }

// EnsureRBAC writes the system roles and rebuilds their grants from the
// catalog, and drops grants that name a permission no longer in the catalog.
func (d *DB) EnsureRBAC() error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	for _, r := range []struct{ id, name, desc string }{
		{RoleAdmin, "Administrator", "Full access, including users, roles and system settings"},
		{RoleOperator, "Operator", "Runs tasks and works findings, assets and traffic; cannot manage users, LLM, MCP, tools or system settings"},
		{RoleViewer, "Viewer", "Read-only access to tasks, findings, assets and traffic"},
	} {
		if _, err := tx.Exec(`INSERT INTO rbac_roles (id, name, description, scope, is_system) VALUES ($1, $2, $3, 'all', TRUE)
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, is_system=TRUE, updated_at=now()`,
			r.id, r.name, r.desc); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM rbac_role_permissions WHERE role_id=$1`, r.id); err != nil {
			return err
		}
		for _, k := range SystemRolePermissions(r.id) {
			res, act, _ := strings.Cut(k, ":")
			if _, err := tx.Exec(`INSERT INTO rbac_role_permissions (role_id, resource, action) VALUES ($1, $2, $3)`, r.id, res, act); err != nil {
				return err
			}
		}
	}
	rows, err := tx.Query(`SELECT role_id, resource, action FROM rbac_role_permissions`)
	if err != nil {
		return err
	}
	type grant struct{ role, res, act string }
	var stale []grant
	for rows.Next() {
		var g grant
		if err := rows.Scan(&g.role, &g.res, &g.act); err != nil {
			rows.Close()
			return err
		}
		if !ValidPermission(g.res, g.act) {
			stale = append(stale, g)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, g := range stale {
		if _, err := tx.Exec(`DELETE FROM rbac_role_permissions WHERE role_id=$1 AND resource=$2 AND action=$3`, g.role, g.res, g.act); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Role is a role with its grants as resource:action keys.
type Role struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Scope       string    `json:"scope"`
	IsSystem    bool      `json:"is_system"`
	Permissions []string  `json:"permissions"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func (d *DB) rolePermissions(q interface {
	Query(string, ...any) (*sql.Rows, error)
}, roleID string) ([]string, error) {
	rows, err := q.Query(`SELECT resource, action FROM rbac_role_permissions WHERE role_id=$1 ORDER BY resource, action`, roleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var res, act string
		if err := rows.Scan(&res, &act); err != nil {
			return nil, err
		}
		out = append(out, PermKey(res, act))
	}
	return out, rows.Err()
}

// ListRoles returns every role, system roles first.
func (d *DB) ListRoles() ([]Role, error) {
	rows, err := d.Query(`SELECT id, name, description, scope, is_system, created_at, updated_at FROM rbac_roles ORDER BY is_system DESC, name, id`)
	if err != nil {
		return nil, err
	}
	var out []Role
	for rows.Next() {
		var r Role
		if err := rows.Scan(&r.ID, &r.Name, &r.Description, &r.Scope, &r.IsSystem, &r.CreatedAt, &r.UpdatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Permissions, err = d.rolePermissions(d, out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// GetRole returns the role, or nil when there is none.
func (d *DB) GetRole(id string) (*Role, error) {
	var r Role
	err := d.QueryRow(`SELECT id, name, description, scope, is_system, created_at, updated_at FROM rbac_roles WHERE id=$1`, id).
		Scan(&r.ID, &r.Name, &r.Description, &r.Scope, &r.IsSystem, &r.CreatedAt, &r.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if r.Permissions, err = d.rolePermissions(d, id); err != nil {
		return nil, err
	}
	return &r, nil
}

// RoleInput is what SaveRole writes for a custom role.
type RoleInput struct {
	Name        string
	Description string
	Scope       string
	Permissions []string // resource:action
}

func (in *RoleInput) normalize() ([][2]string, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.Description = strings.TrimSpace(in.Description)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 128 {
		return nil, fmt.Errorf("%w: name is required and at most 128 characters", ErrRoleInvalid)
	}
	if utf8.RuneCountInString(in.Description) > 1024 {
		return nil, fmt.Errorf("%w: description is longer than 1024 characters", ErrRoleInvalid)
	}
	switch in.Scope {
	case "":
		in.Scope = ScopeAll
	case ScopeAll, ScopeAssigned, ScopeOwn:
	default:
		return nil, fmt.Errorf("%w: unknown scope %q", ErrRoleInvalid, in.Scope)
	}
	seen := map[string]bool{}
	var grants [][2]string
	for _, k := range in.Permissions {
		k = strings.TrimSpace(k)
		res, act, ok := strings.Cut(k, ":")
		if !ok || !ValidPermission(res, act) {
			return nil, fmt.Errorf("%w: unknown permission %q", ErrRoleInvalid, k)
		}
		if !seen[k] {
			seen[k] = true
			grants = append(grants, [2]string{res, act})
		}
	}
	return grants, nil
}

func newRoleID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "r-" + hex.EncodeToString(b)
}

// SaveRole creates a custom role (id "") or replaces one. System roles are
// refused with ErrRoleSystem, a missing role with ErrRoleNotFound.
func (d *DB) SaveRole(id string, in RoleInput) (*Role, error) {
	grants, err := in.normalize()
	if err != nil {
		return nil, err
	}
	if isSystemRole(id) {
		return nil, ErrRoleSystem
	}
	tx, err := d.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	if id == "" {
		id = newRoleID()
		if _, err := tx.Exec(`INSERT INTO rbac_roles (id, name, description, scope) VALUES ($1, $2, $3, $4)`,
			id, in.Name, in.Description, in.Scope); err != nil {
			return nil, err
		}
	} else {
		res, err := tx.Exec(`UPDATE rbac_roles SET name=$2, description=$3, scope=$4, updated_at=now() WHERE id=$1 AND NOT is_system`,
			id, in.Name, in.Description, in.Scope)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil, ErrRoleNotFound
		}
		if _, err := tx.Exec(`DELETE FROM rbac_role_permissions WHERE role_id=$1`, id); err != nil {
			return nil, err
		}
	}
	for _, g := range grants {
		if _, err := tx.Exec(`INSERT INTO rbac_role_permissions (role_id, resource, action) VALUES ($1, $2, $3)`, id, g[0], g[1]); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return d.GetRole(id)
}

// DeleteRole deletes a custom role and its bindings.
func (d *DB) DeleteRole(id string) error {
	if isSystemRole(id) {
		return ErrRoleSystem
	}
	res, err := d.Exec(`DELETE FROM rbac_roles WHERE id=$1 AND NOT is_system`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrRoleNotFound
	}
	return nil
}

// UserRoleIDs returns the role ids bound to the user.
func (d *DB) UserRoleIDs(userID int64) ([]string, error) {
	rows, err := d.Query(`SELECT role_id FROM rbac_user_roles WHERE user_id=$1 ORDER BY role_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// adminLockKey serializes changes that can remove the last administrator.
const adminLockKey = 0x41525458 // "ARTX"

// otherEnabledAdmins counts enabled admin users other than userID, under the
// admin lock.
func otherEnabledAdmins(tx *sql.Tx, userID int64) (int, error) {
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock($1)`, adminLockKey); err != nil {
		return 0, err
	}
	var n int
	err := tx.QueryRow(`SELECT count(*) FROM users u JOIN rbac_user_roles ur ON ur.user_id=u.id
WHERE ur.role_id=$1 AND u.disabled_at IS NULL AND u.id<>$2`, RoleAdmin, userID).Scan(&n)
	return n, err
}

func userIsAdmin(tx *sql.Tx, userID int64) (bool, error) {
	var ok bool
	err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM rbac_user_roles WHERE user_id=$1 AND role_id=$2)`, userID, RoleAdmin).Scan(&ok)
	return ok, err
}

func insertRoles(tx *sql.Tx, userID int64, roleIDs []string) error {
	for _, rid := range roleIDs {
		res, err := tx.Exec(`INSERT INTO rbac_user_roles (user_id, role_id) SELECT $1, id FROM rbac_roles WHERE id=$2 ON CONFLICT DO NOTHING`, userID, rid)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			var exists bool
			if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM rbac_roles WHERE id=$1)`, rid).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return fmt.Errorf("%w: %s", ErrRoleNotFound, rid)
			}
		}
	}
	return nil
}

// SetUserRoles replaces the user's role bindings. Removing admin from the
// last enabled administrator is refused with ErrLastAdmin.
func (d *DB) SetUserRoles(userID int64, roleIDs []string) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	if !slices.Contains(roleIDs, RoleAdmin) {
		was, err := userIsAdmin(tx, userID)
		if err != nil {
			return err
		}
		if was {
			n, err := otherEnabledAdmins(tx, userID)
			if err != nil {
				return err
			}
			if n == 0 {
				return ErrLastAdmin
			}
		}
	}
	if _, err := tx.Exec(`DELETE FROM rbac_user_roles WHERE user_id=$1`, userID); err != nil {
		return err
	}
	if err := insertRoles(tx, userID, roleIDs); err != nil {
		return err
	}
	return tx.Commit()
}

// CreateUserWithRoles creates a local user with a password hash and binds the
// roles in one transaction. mustChange marks the account so its first login
// may only change the password.
func (d *DB) CreateUserWithRoles(n NewUser, roleIDs []string, mustChange bool) (*User, error) {
	username := strings.TrimSpace(n.Username)
	if err := validUsername(username); err != nil {
		return nil, err
	}
	if n.PasswordHash == "" {
		return nil, fmt.Errorf("%w: a password is required", ErrUserInvalid)
	}
	tx, err := d.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	u, err := scanUser(tx.QueryRow(`INSERT INTO users (username, display_name, email, password_hash, source, token_version, must_change_password)
VALUES ($1, $2, $3, $4, 'local', 1, $5)
RETURNING `+userCols, username, strings.TrimSpace(n.DisplayName), n.Email, n.PasswordHash, mustChange))
	if userUniqueViolation(err, "uq_users_username_lower") {
		return nil, ErrUsernameTaken
	}
	if err != nil {
		return nil, err
	}
	if err := insertRoles(tx, u.ID, roleIDs); err != nil {
		return nil, err
	}
	return u, tx.Commit()
}

// UpdateUserDisplayName sets the display name.
func (d *DB) UpdateUserDisplayName(id int64, name string) error {
	_, err := d.Exec(`UPDATE users SET display_name=$2, updated_at=now() WHERE id=$1`, id, strings.TrimSpace(name))
	return err
}

// SetUserEnabled enables or disables the user. Disabling revokes its
// sessions (DisableUser) and is refused for the last enabled administrator
// (ErrLastAdmin) and the last break-glass account (ErrLastBreakGlass).
func (d *DB) SetUserEnabled(id int64, enabled bool) error {
	if enabled {
		_, err := d.Exec(`UPDATE users SET disabled_at=NULL, updated_at=now() WHERE id=$1`, id)
		return err
	}
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	if admin, err := userIsAdmin(tx, id); err != nil {
		return err
	} else if admin {
		n, err := otherEnabledAdmins(tx, id)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrLastAdmin
		}
	}
	// Hold the admin lock across DisableUser's own transaction.
	if _, err := d.DisableUser(id); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteUser deletes a user. The break-glass account (ErrUserProtected) and
// the last enabled administrator (ErrLastAdmin) are kept. Audit rows keep
// the username; their user_id becomes NULL.
func (d *DB) DeleteUser(id int64) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	var breakGlass bool
	if err := tx.QueryRow(`SELECT is_break_glass FROM users WHERE id=$1`, id).Scan(&breakGlass); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUserDisabled
		}
		return err
	}
	if breakGlass {
		return ErrUserProtected
	}
	if admin, err := userIsAdmin(tx, id); err != nil {
		return err
	} else if admin {
		n, err := otherEnabledAdmins(tx, id)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrLastAdmin
		}
	}
	if _, err := tx.Exec(`DELETE FROM users WHERE id=$1`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// RotateUserPassword stores a new hash, raises token_version (signing out
// every earlier token) and clears must_change_password. It returns the new
// version; ok is false when the user does not exist. setMustChange marks the
// account instead (an administrator reset another user's password).
func (d *DB) RotateUserPassword(id int64, hash string, setMustChange bool) (version int64, ok bool, err error) {
	err = d.QueryRow(`UPDATE users SET password_hash=$2, token_version=token_version+1, must_change_password=$3, updated_at=now()
WHERE id=$1 AND source='local' RETURNING token_version`, id, hash, setMustChange).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return version, err == nil, err
}

// InitAdminPassword sets the first password of the named administrator
// account: the row is created if missing, and bound to the admin role. A row
// that already has a password is left alone (ErrPasswordSet), so two
// concurrent setups cannot both win.
func (d *DB) InitAdminPassword(username, hash string) (*User, error) {
	username = strings.TrimSpace(username)
	if err := validUsername(username); err != nil {
		return nil, err
	}
	tx, err := d.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	if _, err := tx.Exec(`INSERT INTO users (username, display_name, source) VALUES ($1, $1, 'local') ON CONFLICT ((lower(username))) DO NOTHING`, username); err != nil {
		return nil, err
	}
	u, err := scanUser(tx.QueryRow(`UPDATE users SET password_hash=$2, token_version=token_version+1, updated_at=now()
WHERE lower(username)=lower($1) AND password_hash IS NULL AND source='local'
RETURNING `+userCols, username, hash))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrPasswordSet
	}
	if err != nil {
		return nil, err
	}
	if err := insertRoles(tx, u.ID, []string{RoleAdmin}); err != nil {
		return nil, err
	}
	return u, tx.Commit()
}

// MarkUserLogin records a successful login.
func (d *DB) MarkUserLogin(id int64) error {
	_, err := d.Exec(`UPDATE users SET last_login_at=now() WHERE id=$1`, id)
	return err
}

// UserWithRoles is a user and its role ids, for the users page.
type UserWithRoles struct {
	User
	RoleIDs []string `json:"role_ids"`
}

// ListUsersWithRoles returns every user with its role ids, by username.
func (d *DB) ListUsersWithRoles() ([]UserWithRoles, error) {
	rows, err := d.Query(`SELECT ` + userCols + ` FROM users ORDER BY lower(username)`)
	if err != nil {
		return nil, err
	}
	var out []UserWithRoles
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, UserWithRoles{User: *u})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].RoleIDs, err = d.UserRoleIDs(out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Access is a user's resolved authorization: roles and the union of their
// grants. Admin is true when the user has the admin role.
type Access struct {
	User        User            `json:"user"`
	Roles       []string        `json:"roles"`
	Permissions map[string]bool `json:"-"`
	Admin       bool            `json:"admin"`
	Scope       string          `json:"scope"`
}

// Can reports whether the access grants resource:action. Admin can do
// everything.
func (a *Access) Can(resource, action string) bool {
	return a != nil && (a.Admin || a.Permissions[PermKey(resource, action)])
}

func mergeScope(a, b string) string {
	if a == ScopeAll || b == ScopeAll {
		return ScopeAll
	}
	if a == ScopeAssigned || b == ScopeAssigned {
		return ScopeAssigned
	}
	return ScopeOwn
}

// ResolveAccess loads the user, its roles and grants. It returns nil, nil
// when the user does not exist.
func (d *DB) ResolveAccess(userID int64) (*Access, error) {
	u, err := d.GetUserByID(userID)
	if err != nil || u == nil {
		return nil, err
	}
	acc := &Access{User: *u, Roles: []string{}, Permissions: map[string]bool{}, Scope: ScopeOwn}
	rows, err := d.Query(`SELECT r.id, r.scope FROM rbac_roles r JOIN rbac_user_roles ur ON ur.role_id=r.id WHERE ur.user_id=$1 ORDER BY r.id`, userID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, scope string
		if err := rows.Scan(&id, &scope); err != nil {
			rows.Close()
			return nil, err
		}
		acc.Roles = append(acc.Roles, id)
		acc.Scope = mergeScope(acc.Scope, scope)
		if id == RoleAdmin {
			acc.Admin = true
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	prows, err := d.Query(`SELECT DISTINCT rp.resource, rp.action FROM rbac_role_permissions rp
JOIN rbac_user_roles ur ON ur.role_id=rp.role_id WHERE ur.user_id=$1`, userID)
	if err != nil {
		return nil, err
	}
	defer prows.Close()
	for prows.Next() {
		var res, act string
		if err := prows.Scan(&res, &act); err != nil {
			return nil, err
		}
		acc.Permissions[PermKey(res, act)] = true
	}
	return acc, prows.Err()
}

// SortedPermissions returns the granted keys in order.
func (a *Access) SortedPermissions() []string {
	if a.Admin {
		return AllPermissionKeys()
	}
	out := make([]string, 0, len(a.Permissions))
	for k, v := range a.Permissions {
		if v {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}
