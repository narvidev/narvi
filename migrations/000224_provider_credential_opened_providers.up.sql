-- provider_credential_provider gains the providers opened to pi beside
-- google, anthropic and openai (technical plan §45.3, docs/DECISIONS.md,
-- "Models of providers outside Narvi's credential table"), by pi-ai's ids:
-- each authenticated by one deployment API key in one environment
-- variable, at an endpoint fixed in pi's data. internal/domain/
-- providercredential.AllProviders is the same list, in Go.
--
-- This is its OWN migration, deliberately, in the shape of
-- migrations/000149_session_spawn_source_mcp.up.sql: Postgres forbids using
-- a value added via ALTER TYPE ... ADD VALUE inside the same transaction
-- that added it, and golang-migrate sends a file as one batch, which
-- Postgres runs as one implicit transaction. No other statement in this
-- file, or in the migration landing with it, uses one of them as this type:
-- added_models.provider, widened there, is text.
--
-- # Existing rows
--
-- None changes. A sandbox secret or an automation env var already stored
-- under one of these providers' key variables (HF_TOKEN, GROQ_API_KEY, ...)
-- is not moved into this table: its name now belongs to the provider's
-- credential, so the sandbox agent drops it when it injects a session's
-- environment, naming it in its log, and `control-plane runtime-references`
-- lists every one, for whoever stored it to store the key as a provider
-- credential.
--
-- # Rolling deploy
--
-- An older replica reads a row with an added value as the string it is, and
-- never writes one: its API refuses the provider. An older sandbox agent
-- has no variable for such a provider, so a session on it is given no key
-- for it.
--
-- # Rolling back
--
-- Postgres has no ALTER TYPE ... DROP VALUE: the down recreates the type,
-- and refuses while a row holds an added value. Every control-plane boot
-- runs the embedded migrations up, and golang-migrate refuses a database
-- whose version it has no file for, so an older binary boots only after
-- this file's down, or after `migrate force` to the version before it, with
-- the control plane scaled to zero. IF NOT EXISTS lets this file run again
-- after such a force.
ALTER TYPE provider_credential_provider ADD VALUE IF NOT EXISTS 'baseten';
ALTER TYPE provider_credential_provider ADD VALUE IF NOT EXISTS 'cerebras';
ALTER TYPE provider_credential_provider ADD VALUE IF NOT EXISTS 'deepseek';
ALTER TYPE provider_credential_provider ADD VALUE IF NOT EXISTS 'fireworks';
ALTER TYPE provider_credential_provider ADD VALUE IF NOT EXISTS 'groq';
ALTER TYPE provider_credential_provider ADD VALUE IF NOT EXISTS 'huggingface';
ALTER TYPE provider_credential_provider ADD VALUE IF NOT EXISTS 'minimax';
ALTER TYPE provider_credential_provider ADD VALUE IF NOT EXISTS 'minimax-cn';
ALTER TYPE provider_credential_provider ADD VALUE IF NOT EXISTS 'mistral';
ALTER TYPE provider_credential_provider ADD VALUE IF NOT EXISTS 'moonshotai';
ALTER TYPE provider_credential_provider ADD VALUE IF NOT EXISTS 'openrouter';
ALTER TYPE provider_credential_provider ADD VALUE IF NOT EXISTS 'together';
ALTER TYPE provider_credential_provider ADD VALUE IF NOT EXISTS 'vercel-ai-gateway';
ALTER TYPE provider_credential_provider ADD VALUE IF NOT EXISTS 'xai';
ALTER TYPE provider_credential_provider ADD VALUE IF NOT EXISTS 'xiaomi';
