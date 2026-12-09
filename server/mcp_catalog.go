package server

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/Autumn-27/artex/db"
)

// The MCP catalog is metadata only: no binary is bundled and nothing is
// enabled. Installing an entry creates a DISABLED mcp_servers row that the
// operator reviews, configures (env values) and enables.

//go:embed mcp_catalog.json
var mcpCatalogJSON []byte

// MCPCatalogEntry is one curated catalog item.
type MCPCatalogEntry struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Homepage    string            `json:"homepage"`
	Transport   string            `json:"transport"`
	Command     string            `json:"command"`
	Args        []string          `json:"args"`
	URL         string            `json:"url"`
	Env         map[string]string `json:"env"` // keys only; values always ""
	RiskTier    string            `json:"risk_tier"`
	RequiresKey bool              `json:"requires_key"`
	Notes       string            `json:"notes"`
}

var (
	mcpCatalogOnce sync.Once
	mcpCatalog     []MCPCatalogEntry
	mcpCatalogErr  error
)

func loadMCPCatalog() ([]MCPCatalogEntry, error) {
	mcpCatalogOnce.Do(func() {
		mcpCatalogErr = json.Unmarshal(mcpCatalogJSON, &mcpCatalog)
		if mcpCatalogErr != nil {
			return
		}
		seen := map[string]bool{}
		for i := range mcpCatalog {
			e := &mcpCatalog[i]
			if err := validateMCPCatalogEntry(e); err != nil {
				mcpCatalogErr = err
				return
			}
			if seen[e.ID] {
				mcpCatalogErr = fmt.Errorf("mcp catalog: duplicate id %q", e.ID)
				return
			}
			seen[e.ID] = true
			if e.Args == nil {
				e.Args = []string{}
			}
			if e.Env == nil {
				e.Env = map[string]string{}
			}
		}
	})
	return mcpCatalog, mcpCatalogErr
}

func validateMCPCatalogEntry(e *MCPCatalogEntry) error {
	if e.ID == "" || e.Name == "" {
		return errors.New("mcp catalog: entry without id or name")
	}
	switch e.Transport {
	case "stdio":
		if e.Command == "" {
			return fmt.Errorf("mcp catalog %q: stdio needs a command", e.ID)
		}
	case "http":
		if !strings.HasPrefix(e.URL, "http://") && !strings.HasPrefix(e.URL, "https://") {
			return fmt.Errorf("mcp catalog %q: http needs an http(s) url", e.ID)
		}
	default:
		return fmt.Errorf("mcp catalog %q: unknown transport %q", e.ID, e.Transport)
	}
	switch e.RiskTier {
	case "passive", "safe", "intrusive":
	default:
		return fmt.Errorf("mcp catalog %q: bad risk_tier %q", e.ID, e.RiskTier)
	}
	for k, v := range e.Env {
		if v != "" {
			return fmt.Errorf("mcp catalog %q: env %q must be empty (no secrets in the catalog)", e.ID, k)
		}
	}
	if !strings.Contains(e.Notes, "uthorized testing only; review the upstream project before enabling") {
		return fmt.Errorf("mcp catalog %q: notes must carry the authorized-testing warning", e.ID)
	}
	return nil
}

func (s *Server) pgMCPCatalog(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	entries, err := loadMCPCatalog()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	ms, err := pg.ListMCP()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	installed := []string{}
	for _, m := range ms {
		if m.CatalogID != "" {
			installed = append(installed, m.CatalogID)
		}
	}
	writeJSON(w, 200, map[string]any{"entries": entries, "installed_catalog_ids": installed})
}

func (s *Server) pgInstallMCPCatalog(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	entries, err := loadMCPCatalog()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	id := r.PathValue("id")
	var e *MCPCatalogEntry
	for i := range entries {
		if entries[i].ID == id {
			e = &entries[i]
		}
	}
	if e == nil {
		writeErr(w, 404, "unknown catalog entry")
		return
	}
	ms, err := pg.ListMCP()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	for _, m := range ms {
		if m.CatalogID == e.ID || m.Name == e.Name {
			writeErr(w, 409, "this catalog entry (or an MCP server with the same name) is already installed")
			return
		}
	}
	args, _ := json.Marshal(e.Args)
	env, _ := json.Marshal(e.Env)
	newID, err := pg.SaveMCP(&db.MCPServer{
		Name: e.Name, Transport: e.Transport, Command: e.Command, Args: args, Env: env,
		URL: e.URL, Enabled: false, RiskTier: e.RiskTier, CatalogID: e.ID,
	})
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"id": newID})
}
