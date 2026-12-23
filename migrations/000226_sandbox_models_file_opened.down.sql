-- Reverses the sandbox_models_file_opened up.
ALTER TABLE sandboxes DROP COLUMN IF EXISTS models_file_opened_gen;
