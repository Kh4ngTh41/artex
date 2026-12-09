package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
)

func TestMCPCatalogLoadsAndValidates(t *testing.T) {
	entries, err := loadMCPCatalog()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"projectdiscovery", "nuclei", "nmap", "httpx-ffuf", "burp", "metasploit"}
	if len(entries) != len(want) {
		t.Fatalf("want %d entries, got %d", len(want), len(entries))
	}
	for i, e := range entries {
		if e.ID != want[i] {
			t.Errorf("entry %d: want %s, got %s", i, want[i], e.ID)
		}
		if e.Homepage == "" || !strings.Contains(e.Notes, e.Homepage) {
			t.Errorf("%s: notes must name the upstream repo", e.ID)
		}
		if e.Args == nil || e.Env == nil {
			t.Errorf("%s: args/env must be non-nil for JSON", e.ID)
		}
	}
	for _, id := range []string{"burp", "metasploit"} {
		for _, e := range entries {
			if e.ID == id && e.RiskTier != "intrusive" {
				t.Errorf("%s must be intrusive, got %s", id, e.RiskTier)
			}
		}
	}
}

func TestMCPCatalogInstall(t *testing.T) {
	s, _, request := trafficEvidenceServer(t)
	pg := s.m.PG()
	cleanup := func() { pg.Exec(`DELETE FROM mcp_servers WHERE catalog_id='nmap' OR name='nmap'`) }
	cleanup()
	t.Cleanup(cleanup)

	resp := request("GET", "/api/mcp/catalog", "")
	if resp.Code != 200 {
		t.Fatalf("catalog: HTTP %d %s", resp.Code, resp.Body.String())
	}
	var cat struct {
		Entries   []MCPCatalogEntry `json:"entries"`
		Installed []string          `json:"installed_catalog_ids"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &cat); err != nil || len(cat.Entries) != 6 || len(cat.Installed) != 0 {
		t.Fatalf("catalog body: %v %s", err, resp.Body.String())
	}

	resp = request("POST", "/api/mcp/catalog/nmap/install", "")
	if resp.Code != 200 {
		t.Fatalf("install: HTTP %d %s", resp.Code, resp.Body.String())
	}
	var ins struct{ ID int64 }
	_ = json.Unmarshal(resp.Body.Bytes(), &ins)
	var got *db.MCPServer
	all, _ := pg.ListMCP()
	for _, m := range all {
		if m.ID == ins.ID {
			got = m
		}
	}
	if got == nil || got.Enabled || got.RiskTier != "safe" || got.CatalogID != "nmap" || got.Transport != "stdio" {
		t.Fatalf("installed row wrong: %+v", got)
	}

	if resp = request("POST", "/api/mcp/catalog/nmap/install", ""); resp.Code != 409 {
		t.Fatalf("second install: want 409, got %d", resp.Code)
	}
	if resp = request("POST", "/api/mcp/catalog/nope/install", ""); resp.Code != 404 {
		t.Fatalf("unknown entry: want 404, got %d", resp.Code)
	}
	resp = request("GET", "/api/mcp/catalog", "")
	_ = json.Unmarshal(resp.Body.Bytes(), &cat)
	if len(cat.Installed) != 1 || cat.Installed[0] != "nmap" {
		t.Fatalf("installed ids: %v", cat.Installed)
	}
}

func TestMCPRiskTierCheckAndRoundTrip(t *testing.T) {
	s, _, _ := trafficEvidenceServer(t)
	pg := s.m.PG()
	t.Cleanup(func() { pg.Exec(`DELETE FROM mcp_servers WHERE name LIKE 't-tier-%'`) })
	id, err := pg.SaveMCP(&db.MCPServer{Name: "t-tier-ok", Transport: "http", URL: "http://x.invalid", RiskTier: "passive", CatalogID: "cid"})
	if err != nil {
		t.Fatal(err)
	}
	all, _ := pg.ListMCP()
	found := false
	for _, m := range all {
		if m.ID == id {
			found = true
			if m.RiskTier != "passive" || m.CatalogID != "cid" {
				t.Fatalf("round trip: %+v", m)
			}
		}
	}
	if !found {
		t.Fatal("row missing")
	}
	// an update that omits the two fields keeps them
	if _, err := pg.SaveMCP(&db.MCPServer{ID: id, Name: "t-tier-ok", Transport: "http", URL: "http://x.invalid"}); err != nil {
		t.Fatal(err)
	}
	all, _ = pg.ListMCP()
	for _, m := range all {
		if m.ID == id && (m.RiskTier != "passive" || m.CatalogID != "cid") {
			t.Fatalf("update dropped fields: %+v", m)
		}
	}
	if _, err := pg.SaveMCP(&db.MCPServer{Name: "t-tier-bad", Transport: "http", RiskTier: "yolo"}); err == nil {
		t.Fatal("bad risk_tier must be rejected by the CHECK")
	}
}
