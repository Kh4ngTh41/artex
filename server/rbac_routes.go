// Ported from AntiFox (AGPL-3.0), server/rbac_enforce.go
//
// Route → (resource, action) table for role enforcement. AntiFox lets an
// unmapped route through; here an unmapped route is admin-only, so a route
// added without an entry fails closed (TestEveryRouteIsMapped catches it).

package server

import (
	"net/http"
	"strings"

	"github.com/Autumn-27/artex/db"
)

// routeAccess is what a non-admin needs for a route. adminOnly routes have no
// grant at all (user and role management, self-update).
type routeAccess struct {
	resource  string
	action    string
	adminOnly bool
}

// routeResources maps a path prefix to its resource. A prefix matches whole
// path segments ("/api/chat" does not match "/api/chat-bridges"); the first
// match wins, so longer prefixes come first.
var routeResources = []struct{ prefix, resource string }{
	{"/api/exploration/findings", "finding"},
	{"/api/exploration", "task"},
	{"/api/report", "finding"},
	{"/api/reports", "finding"},
	{"/api/report-templates", "finding"},
	{"/api/project-doc-drafts", "task"},
	{"/api/tasks", "task"},
	{"/api/task-categories", "task"},
	{"/api/task-templates", "task"},
	{"/api/task-archives", "task"},
	{"/api/conversations", "task"},
	{"/api/chat-bridges", "notify"},
	{"/api/chat", "task"},
	{"/api/side-questions", "task"},
	{"/api/commands", "task"},
	{"/api/audit", "task"},
	{"/api/active", "task"},
	{"/api/stats", "dashboard"},
	{"/api/tokens", "dashboard"},
	{"/api/traffic", "traffic"},
	{"/api/assets", "asset"},
	{"/api/companies", "asset"},
	{"/api/sync", "asset"},
	{"/api/workspace", "workspace"},
	{"/api/browser", "browser"},
	{"/api/intercept", "intercept"},
	{"/api/asset-intercept", "intercept"},
	{"/api/target-gate", "intercept"},
	{"/api/notify", "notify"},
	{"/api/agents", "agent"},
	{"/api/triggers", "agent"},
	{"/api/visibility", "agent"},
	{"/api/skill-gaps", "skill"},
	{"/api/skills", "skill"},
	{"/api/mcp", "mcp"},
	{"/api/tools", "tool"},
	{"/api/llm", "llm"},
	{"/api/logs", "log"},
	{"/api/settings", "config"},
	{"/api/proxy-pool", "config"},
	{"/api/gc", "config"},
	{"/api/rbac", "rbac"},
}

// adminOnlyPrefixes are served to administrators only, whatever the method.
var adminOnlyPrefixes = []string{"/api/update"}

// routeAccessOverrides classify the routes the method rule gets wrong, by
// exact pattern: a POST that only reads, or a route under a prefix whose
// resource is not the one it touches.
var routeAccessOverrides = map[string]routeAccess{
	// Task credentials are secrets: their own resource, which a viewer lacks.
	"GET /api/tasks/{id}/credentials":          {resource: "credential", action: db.ActionRead},
	"POST /api/tasks/{id}/credentials":         {resource: "credential", action: db.ActionWrite},
	"DELETE /api/tasks/{id}/credentials/{cid}": {resource: "credential", action: db.ActionWrite},
	"POST /api/agents/{key}/prompt/preview":    {resource: "agent", action: db.ActionRead},
	"POST /api/rbac/users":                     {adminOnly: true},
	"PUT /api/rbac/users/{id}":                 {adminOnly: true},
	"DELETE /api/rbac/users/{id}":              {adminOnly: true},
	"POST /api/rbac/roles":                     {adminOnly: true},
	"PUT /api/rbac/roles/{id}":                 {adminOnly: true},
	"DELETE /api/rbac/roles/{id}":              {adminOnly: true},
}

// selfRoutes need only a session: every user may read who they are. They
// stay open while the account must change its password.
var selfRoutes = map[string]bool{"GET /api/rbac/me": true}

func pathHasPrefix(path, prefix string) bool {
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

// routeAccessFor returns what a non-admin needs for a route pattern. ok is
// false for a route the table does not know; requirePerm then serves it to
// administrators only.
func routeAccessFor(pattern string) (routeAccess, bool) {
	if ra, ok := routeAccessOverrides[pattern]; ok {
		return ra, true
	}
	method, path, ok := strings.Cut(pattern, " ")
	if !ok {
		return routeAccess{}, false
	}
	for _, p := range adminOnlyPrefixes {
		if pathHasPrefix(path, p) {
			return routeAccess{adminOnly: true}, true
		}
	}
	for _, rr := range routeResources {
		if !pathHasPrefix(path, rr.prefix) {
			continue
		}
		return routeAccess{resource: rr.resource, action: methodAction(method, rr.resource)}, true
	}
	return routeAccess{}, false
}

// methodAction is the default action of a method: GET and HEAD read, DELETE
// deletes where the resource has a delete action (writes otherwise), every
// other method writes.
func methodAction(method, resource string) string {
	switch method {
	case http.MethodGet, http.MethodHead:
		return db.ActionRead
	case http.MethodDelete:
		if db.ValidPermission(resource, db.ActionDelete) {
			return db.ActionDelete
		}
	}
	return db.ActionWrite
}
