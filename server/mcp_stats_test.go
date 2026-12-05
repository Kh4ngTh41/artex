// Ported from AntiFox (AGPL-3.0), db/mcp_stats.go

package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/server/perm"
	actool "github.com/Autumn-27/norma/tool"
)

type stubMCPTool struct {
	actool.CoreTool
	name string
}

func (s stubMCPTool) Name() string { return s.name }
func (s stubMCPTool) Call(context.Context, json.RawMessage, *actool.ToolContext) (actool.Result, error) {
	return actool.Result{}, nil
}

func openMCPStatsPG(t *testing.T) *db.DB {
	t.Helper()
	dsn, _, err := db.DSN()
	if err != nil {
		db.SkipPGUnavailable(t, err)
	}
	pg, err := db.Open(dsn)
	if err != nil {
		db.SkipPGUnavailable(t, err)
	}
	clean := func() { pg.Exec(`DELETE FROM mcp_stats WHERE server_name LIKE 't-mcpstats-%'`) }
	clean()
	t.Cleanup(func() { clean(); pg.Close() })
	return pg
}

func TestMCPToolCallBumpsCounter(t *testing.T) {
	pg := openMCPStatsPG(t)
	tool := wrapMCPTool(pg, "t-mcpstats-srv", "planner", stubMCPTool{name: "mcp__t-mcpstats-srv__ping"})
	for i := 0; i < 2; i++ {
		if _, err := tool.Call(context.Background(), nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	// The counter is written asynchronously.
	deadline := time.Now().Add(5 * time.Second)
	for {
		stats, err := pg.MCPStats()
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range stats {
			if s.ServerName == "t-mcpstats-srv" && s.ByTool["ping"] == 2 && s.ByAgent["planner"] == 2 {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("counter not bumped: %+v", stats)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestWrapMCPToolNilDBIsPassthrough(t *testing.T) {
	in := stubMCPTool{name: "x"}
	if out := wrapMCPTool(nil, "s", "a", in); out != actool.CoreTool(in) {
		t.Fatal("nil pg must not wrap")
	}
}

func TestMCPStatsRoute(t *testing.T) {
	s := &Server{jwtKey: []byte("0123456789abcdef0123456789abcdef"), m: &Manager{}}
	if p, ok := s.apiRoutes().perms["GET /api/mcp/stats"]; !ok || p != perm.Authenticated {
		t.Fatalf("GET /api/mcp/stats perm = %v, registered %v", p, ok)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/mcp/stats", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("without a session: %d, want 401", rec.Code)
	}

	pg := openMCPStatsPG(t)
	pg.RecordMCPInvocation("t-mcpstats-route", "ping", "worker")
	s.m.pg = pg
	rec = httptest.NewRecorder()
	s.pgMCPStats(rec, httptest.NewRequest("GET", "/api/mcp/stats", nil))
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var resp struct {
		Servers []db.MCPStat `json:"servers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	for _, st := range resp.Servers {
		if st.ServerName == "t-mcpstats-route" {
			if st.Calls != 1 || st.ByTool["ping"] != 1 || st.ByAgent["worker"] != 1 {
				t.Fatalf("stat = %+v", st)
			}
			return
		}
	}
	t.Fatalf("server missing from %s", rec.Body)
}
