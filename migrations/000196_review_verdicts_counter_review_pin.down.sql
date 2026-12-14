-- Reverses 000196_review_verdicts_counter_review_pin.up.sql: the columns
-- go, and every verdict's record of its counter-reviewer's family with
-- them. Run it before 000195's down, with the control plane scaled to zero
-- (000195's down says why: a binary carrying these columns names them in
-- every statement that returns a whole verdict row).
--
-- Guarded: IF EXISTS, so it also runs after `migrate force 194` kept the
-- columns and the version was forced back over this file. Catalog changes
-- that read no row: ACCESS EXCLUSIVE on review_verdicts for an instant once
-- granted, and no other table.
ALTER TABLE review_verdicts DROP COLUMN IF EXISTS counter_reviewer_model;
ALTER TABLE review_verdicts DROP COLUMN IF EXISTS counter_review_pin;
