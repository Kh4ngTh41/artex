// Ported from AntiFox (AGPL-3.0), server/assembly.go (mcpCountTool)

package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/Autumn-27/artex/db"
	actool "github.com/Autumn-27/norma/tool"
)

// mcpCountTool wraps an MCP tool so every call bumps mcp_stats for
// (server, tool, agent). The write is a single upsert run in its own goroutine:
// it never delays or fails the tool call.
type mcpCountTool struct {
	actool.CoreTool
	record     func(server, tool, agent string)
	serverName string
	agentKey   string
}

func (m *mcpCountTool) Call(ctx context.Context, input json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
	go m.record(m.serverName, mcpBareToolName(m.CoreTool.Name(), m.serverName), m.agentKey)
	return m.CoreTool.Call(ctx, input, tc)
}

// mcpBareToolName strips the mcp__<server>__ prefix of an exposed tool name.
func mcpBareToolName(name, server string) string {
	return strings.TrimPrefix(name, "mcp__"+server+"__")
}

// wrapMCPTool counts invocations of t in pg (nil pg returns t unchanged).
func wrapMCPTool(pg *db.DB, serverName, agentKey string, t actool.CoreTool) actool.CoreTool {
	if pg == nil {
		return t
	}
	return &mcpCountTool{CoreTool: t, record: pg.RecordMCPInvocation, serverName: serverName, agentKey: agentKey}
}

// pgMCPStats serves GET /api/mcp/stats: per-server call totals with by_tool and
// by_agent breakdowns.
func (s *Server) pgMCPStats(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	stats, err := pg.MCPStats()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if stats == nil {
		stats = []*db.MCPStat{}
	}
	writeJSON(w, 200, map[string]any{"servers": stats})
}
