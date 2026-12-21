-- Reverses the request store up. With the tables go every stored request
-- (each step's provider request, encrypted) and every record of the
-- provider credential a sandbox gen was served; with the columns, every
-- repository's opt-in and every turn's decision to store. The manifests,
-- the turns and the session's events stay.
--
-- RUN IT WITH THE CONTROL PLANE SCALED TO ZERO, then deploy a binary without
-- this version. Against live pods of a binary that carries it, every read
-- or write of these tables or columns fails (SQLSTATE 42P01 or 42703) and
-- is logged or answers 500, until the older binary replaces the pod; a pod
-- that restarts first applies this version again at boot. Guarded: IF
-- EXISTS, so it also runs when a table or column is already gone. It locks
-- these tables, turns and repo_settings alone.
DROP TABLE IF EXISTS sandbox_gen_credentials;
DROP TABLE IF EXISTS turn_step_requests;
DROP TABLE IF EXISTS turn_request_segments;
ALTER TABLE turns DROP COLUMN IF EXISTS request_store_bytes;
ALTER TABLE turns DROP COLUMN IF EXISTS request_store_repos;
ALTER TABLE turns DROP COLUMN IF EXISTS request_store;
ALTER TABLE repo_settings DROP COLUMN IF EXISTS request_store_enabled;
