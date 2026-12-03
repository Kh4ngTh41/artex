-- Per-agent advisor model (docs/advisor-model.md §3): a second LLM profile the
-- agent consults before substantive work, when stuck, and before finishing.
-- NULL = no advisor. Deleting the profile clears the binding.
ALTER TABLE agents ADD COLUMN IF NOT EXISTS advisor_llm_profile_id BIGINT
  REFERENCES llm_profiles(id) ON DELETE SET NULL;
CREATE INDEX IF NOT EXISTS idx_agents_advisor_llm_profile ON agents(advisor_llm_profile_id);
