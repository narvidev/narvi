-- Puts back the narrower CHECKs of migrations/000200_added_models.up.sql.
-- Refuses while a row names a provider or an id they do not admit: a row is
-- never deleted by a migration, since turns keep naming its id. Retiring it
-- is not enough; delete it on purpose first.
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM added_models
        WHERE provider NOT IN ('anthropic', 'google', 'openai')
           OR model_id !~ '^[a-z0-9][a-z0-9._:-]{0,127}$'
    ) THEN
        RAISE EXCEPTION 'cannot narrow added_models: rows still name an opened provider or an id with a slash or a capital';
    END IF;
END $$;

ALTER TABLE added_models DROP CONSTRAINT IF EXISTS added_models_provider_known;
ALTER TABLE added_models ADD CONSTRAINT added_models_provider_known CHECK (provider IN ('anthropic', 'google', 'openai'));
ALTER TABLE added_models DROP CONSTRAINT IF EXISTS added_models_model_id_shape;
ALTER TABLE added_models ADD CONSTRAINT added_models_model_id_shape CHECK (model_id ~ '^[a-z0-9][a-z0-9._:-]{0,127}$');
