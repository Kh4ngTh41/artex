-- claude-code LLM profile format (docs/claude-code-provider.md): the official
-- `claude` CLI as the model. The idempotent schema supplies the same CHECK;
-- this migration records the feature version.
ALTER TABLE llm_profiles DROP CONSTRAINT IF EXISTS llm_profiles_format_check;
ALTER TABLE llm_profiles ADD CONSTRAINT llm_profiles_format_check
    CHECK (format IN ('openai','anthropic','openai-responses','ollama','bedrock-gateway','claude-code'));
