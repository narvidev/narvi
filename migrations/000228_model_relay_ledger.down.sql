-- Reverses the model relay's ledger up. With the tables go every attempt's
-- ceiling and tokens, and the record of every relayed call and its cost;
-- the turns, their own costs and the verdicts stay.
--
-- RUN IT WITH THE CONTROL PLANE SCALED TO ZERO, then deploy a binary without
-- this version. Against live pods of a binary that carries it, every read or
-- write of these tables fails (SQLSTATE 42P01), so no relayed call is made,
-- until the older binary replaces the pod; a pod that restarts first applies
-- this version again at boot. Guarded: IF EXISTS, so it also runs when the
-- tables are already gone. It locks these tables, and turns for the moment
-- its foreign key goes.
DROP TABLE IF EXISTS model_relay_calls;
DROP TABLE IF EXISTS model_relay_tokens;
DROP TABLE IF EXISTS model_relay_scopes;
