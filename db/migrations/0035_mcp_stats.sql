-- Ported from AntiFox (AGPL-3.0), db/schema.sql (mcp_stats)
-- MCP tool invocation counters: one row per (server, tool, agent), bumped
-- best-effort each time an agent runs an MCP tool. Observability only.
CREATE TABLE IF NOT EXISTS mcp_stats (
    server_name TEXT        NOT NULL,
    tool_name   TEXT        NOT NULL,
    agent_key   TEXT        NOT NULL DEFAULT '',
    calls       BIGINT      NOT NULL DEFAULT 0,
    last_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT mcp_stats_pkey PRIMARY KEY (server_name, tool_name, agent_key),
    CONSTRAINT mcp_stats_calls_nonneg CHECK (calls >= 0)
);
CREATE INDEX IF NOT EXISTS mcp_stats_last_at_idx ON mcp_stats (last_at DESC);
