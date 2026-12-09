-- MCP catalog: which curated catalog entry an installed row came from, and a
-- risk tier shown as a badge. Metadata only; existing rows keep '' (hand-made).
ALTER TABLE mcp_servers ADD COLUMN IF NOT EXISTS risk_tier  TEXT NOT NULL DEFAULT '';
ALTER TABLE mcp_servers ADD COLUMN IF NOT EXISTS catalog_id TEXT NOT NULL DEFAULT '';
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'mcp_servers_risk_tier_check') THEN
        ALTER TABLE mcp_servers ADD CONSTRAINT mcp_servers_risk_tier_check
            CHECK (risk_tier IN ('', 'passive', 'safe', 'intrusive'));
    END IF;
END $$;
