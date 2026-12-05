package db

import (
	"errors"
	"slices"
	"testing"
)

// The system roles: admin holds every catalog permission, operator does not
// change LLM, MCP, tools, settings or accounts, viewer only reads and never
// sees credentials, the workspace, LLM configuration, logs or settings.
func TestSystemRolePermissions(t *testing.T) {
	admin := SystemRolePermissions(RoleAdmin)
	if !slices.Equal(admin, AllPermissionKeys()) {
		t.Fatalf("admin = %v, want the whole catalog", admin)
	}
	op := SystemRolePermissions(RoleOperator)
	for _, want := range []string{"task:write", "task:delete", "finding:write", "traffic:read", "credential:write", "llm:read", "config:read"} {
		if !slices.Contains(op, want) {
			t.Errorf("operator lacks %s", want)
		}
	}
	for _, deny := range []string{"llm:write", "mcp:write", "tool:write", "config:write", "rbac:read"} {
		if slices.Contains(op, deny) {
			t.Errorf("operator has %s", deny)
		}
	}
	viewer := SystemRolePermissions(RoleViewer)
	for _, k := range viewer {
		if _, act, _ := cutKey(k); act != ActionRead {
			t.Errorf("viewer has non-read permission %s", k)
		}
	}
	for _, deny := range []string{"credential:read", "workspace:read", "llm:read", "log:read", "config:read", "rbac:read", "notify:read"} {
		if slices.Contains(viewer, deny) {
			t.Errorf("viewer has %s", deny)
		}
	}
	if !slices.Contains(viewer, "task:read") || !slices.Contains(viewer, "finding:read") {
		t.Errorf("viewer = %v, want task and finding reads", viewer)
	}
}

func cutKey(k string) (string, string, bool) {
	for i := range k {
		if k[i] == ':' {
			return k[:i], k[i+1:], true
		}
	}
	return k, "", false
}

func TestRBACStore(t *testing.T) {
	_, d := openScratch(t, "rbac_store")

	roles, err := d.ListRoles()
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range roles {
		ids = append(ids, r.ID)
		if r.IsSystem && !slices.Equal(r.Permissions, sorted(SystemRolePermissions(r.ID))) {
			t.Errorf("system role %s grants %v, want %v", r.ID, r.Permissions, SystemRolePermissions(r.ID))
		}
	}
	for _, want := range []string{RoleAdmin, RoleOperator, RoleViewer} {
		if !slices.Contains(ids, want) {
			t.Fatalf("roles = %v, missing %s", ids, want)
		}
	}

	t.Run("system roles are read-only", func(t *testing.T) {
		if _, err := d.SaveRole(RoleViewer, RoleInput{Name: "x"}); !errors.Is(err, ErrRoleSystem) {
			t.Errorf("SaveRole(viewer) err = %v", err)
		}
		if err := d.DeleteRole(RoleAdmin); !errors.Is(err, ErrRoleSystem) {
			t.Errorf("DeleteRole(admin) err = %v", err)
		}
	})

	t.Run("custom role", func(t *testing.T) {
		if _, err := d.SaveRole("", RoleInput{Name: "bad", Permissions: []string{"rbac:write"}}); !errors.Is(err, ErrRoleInvalid) {
			t.Errorf("unknown permission err = %v", err)
		}
		if _, err := d.SaveRole("", RoleInput{Name: "bad", Scope: "galaxy"}); !errors.Is(err, ErrRoleInvalid) {
			t.Errorf("unknown scope err = %v", err)
		}
		r, err := d.SaveRole("", RoleInput{Name: "Triage", Scope: ScopeAssigned, Permissions: []string{"finding:read", "finding:write", "finding:read"}})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(r.Permissions, []string{"finding:read", "finding:write"}) || r.Scope != ScopeAssigned || r.IsSystem {
			t.Fatalf("role = %+v", r)
		}
		r, err = d.SaveRole(r.ID, RoleInput{Name: "Triage 2", Permissions: []string{"task:read"}})
		if err != nil || r.Name != "Triage 2" || !slices.Equal(r.Permissions, []string{"task:read"}) || r.Scope != ScopeAll {
			t.Fatalf("updated role = %+v, %v", r, err)
		}
		u, err := d.CreateUserWithRoles(NewUser{Username: "triager", PasswordHash: "h"}, []string{r.ID}, false)
		if err != nil {
			t.Fatal(err)
		}
		acc, err := d.ResolveAccess(u.ID)
		if err != nil {
			t.Fatal(err)
		}
		if acc.Admin || !acc.Can("task", ActionRead) || acc.Can("task", ActionWrite) || acc.Can("finding", ActionWrite) {
			t.Fatalf("access = %+v", acc)
		}
		if err := d.DeleteRole(r.ID); err != nil {
			t.Fatal(err)
		}
		if acc, _ := d.ResolveAccess(u.ID); acc.Can("task", ActionRead) || len(acc.Roles) != 0 {
			t.Fatalf("access after role delete = %+v", acc)
		}
		if err := d.DeleteRole(r.ID); !errors.Is(err, ErrRoleNotFound) {
			t.Errorf("second delete err = %v", err)
		}
		if err := d.SetUserRoles(u.ID, []string{"no-such-role"}); !errors.Is(err, ErrRoleNotFound) {
			t.Errorf("unknown role binding err = %v", err)
		}
	})

	t.Run("new admin must change password, viewer does not", func(t *testing.T) {
		a, err := d.CreateUserWithRoles(NewUser{Username: "second-admin", PasswordHash: "h"}, []string{RoleAdmin}, true)
		if err != nil {
			t.Fatal(err)
		}
		if !a.MustChangePassword || a.TokenVersion != 1 {
			t.Fatalf("new admin = %+v", a)
		}
		v, ok, err := d.RotateUserPassword(a.ID, "h2", false)
		if err != nil || !ok || v != 2 {
			t.Fatalf("RotateUserPassword = %d, %v, %v", v, ok, err)
		}
		if a, _ = d.GetUserByID(a.ID); a.MustChangePassword || a.PasswordHash != "h2" {
			t.Fatalf("after rotate = %+v", a)
		}
		if _, err := d.CreateUserWithRoles(NewUser{Username: "Second-Admin", PasswordHash: "h"}, nil, false); !errors.Is(err, ErrUsernameTaken) {
			t.Errorf("duplicate username err = %v", err)
		}
	})

	t.Run("last admin guard", func(t *testing.T) {
		artex := mustBreakGlass(t, d)
		second, err := d.GetUserByUsername("second-admin")
		if err != nil || second == nil {
			t.Fatal(err)
		}
		if err := d.DeleteUser(artex.ID); !errors.Is(err, ErrUserProtected) {
			t.Errorf("delete break-glass err = %v", err)
		}
		// Two admins: one can step down.
		if err := d.SetUserRoles(second.ID, []string{RoleViewer}); err != nil {
			t.Fatal(err)
		}
		// Now ARTEX is the last admin.
		if err := d.SetUserRoles(artex.ID, []string{RoleOperator}); !errors.Is(err, ErrLastAdmin) {
			t.Errorf("demote last admin err = %v", err)
		}
		if err := d.SetUserRoles(second.ID, []string{RoleAdmin}); err != nil {
			t.Fatal(err)
		}
		if err := d.SetUserEnabled(second.ID, false); err != nil {
			t.Fatal(err)
		}
		if err := d.SetUserRoles(artex.ID, nil); !errors.Is(err, ErrLastAdmin) {
			t.Errorf("a disabled admin must not count: err = %v", err)
		}
		if err := d.DeleteUser(second.ID); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("init admin password once", func(t *testing.T) {
		u, err := d.InitAdminPassword("init-admin", "h1")
		if err != nil {
			t.Fatal(err)
		}
		if u.PasswordHash != "h1" || u.TokenVersion != 1 || u.MustChangePassword {
			t.Fatalf("init = %+v", u)
		}
		if acc, _ := d.ResolveAccess(u.ID); !acc.Admin {
			t.Fatal("initialized account is not admin")
		}
		if _, err := d.InitAdminPassword("INIT-admin", "h2"); !errors.Is(err, ErrPasswordSet) {
			t.Fatalf("second init err = %v", err)
		}
	})

	t.Run("audit", func(t *testing.T) {
		artex := mustBreakGlass(t, d)
		long := make([]byte, 300)
		for i := range long {
			long[i] = 'x'
		}
		for _, e := range []AuthAudit{
			{UserID: &artex.ID, Username: "ARTEX", Action: "login", Result: AuditSuccess, ClientIP: "192.0.2.1"},
			{Username: string(long), Action: "login", Result: AuditFailure, ClientIP: "192.0.2.2", Message: "unknown user"},
		} {
			if err := d.RecordAuthAudit(e); err != nil {
				t.Fatal(err)
			}
		}
		rows, total, err := d.ListAuthAudit(AuthAuditFilter{Result: AuditFailure})
		if err != nil {
			t.Fatal(err)
		}
		if total != 1 || len(rows) != 1 || len(rows[0].Username) != 128 || rows[0].UserID != nil {
			t.Fatalf("failures = %d %+v", total, rows)
		}
		rows, _, err = d.ListAuthAudit(AuthAuditFilter{Username: "artex"})
		if err != nil || len(rows) != 1 || rows[0].UserID == nil || *rows[0].UserID != artex.ID {
			t.Fatalf("by user = %+v, %v", rows, err)
		}
	})
}

func sorted(s []string) []string {
	out := slices.Clone(s)
	slices.Sort(out)
	return out
}
