-- Reverses 000203_review_verdicts_readout_header.up.sql: the columns go,
-- and every verdict's stored why-line and blockers with them. Nothing can
-- rebuild them (the posted comment is never parsed back), so after a re-up
-- every verdict posted before this down reads as not recorded. Run it with
-- the control plane scaled to zero: a binary carrying these columns names
-- them in every statement that returns a whole verdict row.
--
-- Guarded: IF EXISTS, so it also runs after `migrate force 202` kept the
-- columns and the version was forced back over this file. Catalog changes
-- that read no row: ACCESS EXCLUSIVE on review_verdicts for an instant once
-- granted, and no other table.
ALTER TABLE review_verdicts DROP COLUMN IF EXISTS shippable_blockers;
ALTER TABLE review_verdicts DROP COLUMN IF EXISTS why_line;
