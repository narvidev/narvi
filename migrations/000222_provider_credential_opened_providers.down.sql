-- Postgres has no ALTER TYPE ... DROP VALUE -- removing an enum value
-- requires recreating the type. Guarded like
-- migrations/000149_session_spawn_source_mcp.down.sql: it fails loudly
-- while a stored credential names an added provider, rather than losing a
-- key nobody can read back. Delete those credentials first, on purpose.
--
-- When it refuses, golang-migrate has already marked the target version
-- dirty while the schema is still this one: the file ran as one implicit
-- transaction, so the RAISE rolled everything back. Recover with `migrate
-- force` to this file's version.
--
-- ONE column uses this enum, provider_credentials.provider
-- (migrations/000056_provider_credentials.up.sql): the conversion rewrites
-- the table and its two unique indexes under an ACCESS EXCLUSIVE lock. Run
-- it with the control plane scaled to zero: the recreated type has a new
-- OID, which a live pod's cached statements do not know.
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM provider_credentials
        WHERE provider::text NOT IN ('google', 'anthropic', 'openai')
    ) THEN
        RAISE EXCEPTION 'cannot drop provider_credential_provider''s opened providers: provider_credentials rows still name one';
    END IF;
END $$;

ALTER TYPE provider_credential_provider RENAME TO provider_credential_provider_old;
CREATE TYPE provider_credential_provider AS ENUM ('google', 'anthropic', 'openai');
ALTER TABLE provider_credentials
    ALTER COLUMN provider TYPE provider_credential_provider
    USING provider::text::provider_credential_provider;
DROP TYPE provider_credential_provider_old;
