-- added_models: a model an administrator adds in Settings may name every
-- provider Narvi delivers an API key for (technical plan §45.3,
-- internal/domain/providercredential.AllProviders), and an id as those
-- providers write theirs: segments split by '/', in either case, each
-- starting with a letter or a digit ('some-maker/Large-3.1').
--
-- The table admits fireworks and openrouter, which the API refuses a new
-- model for: their chat models use two APIs in pi's generated catalogue, a
-- fact a catalogue bump can change, so internal/domain/addedmodel.Validate
-- reads it and no CHECK repeats it.
--
-- # Existing rows and locks
--
-- Both CHECKs only widen, so every row passes; adding them reads the table
-- under an ACCESS EXCLUSIVE lock, for as long as it takes to scan a table
-- one deployment's administrators fill by hand.
--
-- # Rolling deploy and rolling back
--
-- An older replica never writes a widened row and lists one as it stores
-- it; its dispatch refuses a turn on one. The down puts the narrower
-- CHECKs back and refuses while a row needs the wider ones. DROP ... IF
-- EXISTS lets this file run again after a `migrate force` to the version
-- before it.
ALTER TABLE added_models DROP CONSTRAINT IF EXISTS added_models_provider_known;
ALTER TABLE added_models ADD CONSTRAINT added_models_provider_known CHECK (
    provider IN (
        'anthropic', 'baseten', 'cerebras', 'deepseek', 'fireworks', 'google', 'groq',
        'huggingface', 'minimax', 'minimax-cn', 'mistral', 'moonshotai', 'openai',
        'openrouter', 'together', 'vercel-ai-gateway', 'xai', 'xiaomi'
    )
);
ALTER TABLE added_models DROP CONSTRAINT IF EXISTS added_models_model_id_shape;
ALTER TABLE added_models ADD CONSTRAINT added_models_model_id_shape CHECK (
    char_length(model_id) <= 128
    AND model_id ~ '^[A-Za-z0-9][A-Za-z0-9._:-]*(/[A-Za-z0-9][A-Za-z0-9._:-]*)*$'
);
