-- Technical plan §26.1 (a finding's defect class and repair scope): what
-- fails, and how wide the fix must be, as the reviewer's latest publication
-- of each finding named them, and as each verdict reported them.
--
--   - defect_class: one class of the closed, versioned list
--     (review.DefectClass); Go refuses any other before writing
--     (reviewpost.ValidateVerdictInput), so no CHECK lists them here and a
--     later list version needs no migration.
--   - defect_class_version: the list version the class was named under
--     (review.DefectClassListVersion when the posting turn's prompt carried
--     none). Set exactly when defect_class is (the pair CHECKs below), so a
--     class can be compared with one named under a later list through the
--     mapping that list records.
--   - repair_scope: local, pattern or rethink, as the reviewer wrote it
--     (review.RepairScope; Go refuses any other).
--   - repair_locator: a pattern finding's search or symbol, as the verdict
--     endpoint stores it (trimmed, placeholder tokens stripped, '<' and '>'
--     entity-escaped); NULL for every other scope (the CHECK below).
--
-- On review_findings the four follow the finding's latest publication, like
-- severity: the verdict endpoint's upsert overwrites them on a re-report,
-- NULL when the publication named none. review_verdict_findings records the
-- class, its version and the scope of each verdict's row: the reported
-- values on a reported row, the stored publication's on a carried-over one.
-- Nothing that decides a standing, a count, the verdict's class or a merge
-- reads any of them.
--
-- # Existing rows
--
-- Every row that exists when this runs reads every column NULL: no class
-- and no scope were ever recorded for it. Nothing is backfilled.
--
-- # Locks
--
-- ADD COLUMN with no default rewrites no row; the CHECKs are validated by a
-- scan of each table, both bounded per pull request. Each table is held
-- under ACCESS EXCLUSIVE for the file's one implicit transaction; every
-- read and write of review_findings and review_verdict_findings waits for
-- it. It names no other table.
--
-- # Rolling deploy
--
-- The previous binary names its columns, so it neither reads nor writes
-- these; its inserts leave them NULL and its re-reports leave them as they
-- were. A finding it re-publishes during the rollout keeps the class and
-- scope a newer publication recorded.
--
-- # Rolling back
--
-- The previous binary cannot boot on this version ("no migration found for
-- version 219"). With the control plane scaled to zero, either keep the
-- columns (`migrate force` to the previous binary's last version; this
-- file, run again, keeps their values) or run the down, which drops them.
ALTER TABLE review_findings ADD COLUMN IF NOT EXISTS defect_class TEXT;
ALTER TABLE review_findings ADD COLUMN IF NOT EXISTS defect_class_version INTEGER;
ALTER TABLE review_findings ADD COLUMN IF NOT EXISTS repair_scope TEXT;
ALTER TABLE review_findings ADD COLUMN IF NOT EXISTS repair_locator TEXT;
ALTER TABLE review_findings DROP CONSTRAINT IF EXISTS review_findings_defect_class_pair;
ALTER TABLE review_findings ADD CONSTRAINT review_findings_defect_class_pair
    CHECK ((defect_class IS NULL) = (defect_class_version IS NULL));
ALTER TABLE review_findings DROP CONSTRAINT IF EXISTS review_findings_repair_locator_pattern;
ALTER TABLE review_findings ADD CONSTRAINT review_findings_repair_locator_pattern
    CHECK (repair_locator IS NULL OR repair_scope = 'pattern');

ALTER TABLE review_verdict_findings ADD COLUMN IF NOT EXISTS defect_class TEXT;
ALTER TABLE review_verdict_findings ADD COLUMN IF NOT EXISTS defect_class_version INTEGER;
ALTER TABLE review_verdict_findings ADD COLUMN IF NOT EXISTS repair_scope TEXT;
ALTER TABLE review_verdict_findings DROP CONSTRAINT IF EXISTS review_verdict_findings_defect_class_pair;
ALTER TABLE review_verdict_findings ADD CONSTRAINT review_verdict_findings_defect_class_pair
    CHECK ((defect_class IS NULL) = (defect_class_version IS NULL));
