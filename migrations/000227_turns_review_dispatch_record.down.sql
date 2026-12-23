-- Reverses the turns_review_dispatch_record up. With the columns go what
-- each review session's turn was sent with: its gen's counter-reviewer and
-- what its prompt asked of a verdict's findings. The turns and their prompts
-- stay, and the previous binary reads those facts off the prompt.
--
-- RUN IT WITH THE CONTROL PLANE SCALED TO ZERO, then deploy a binary without
-- this version. Do not run it against live pods of a binary that carries it:
-- its dispatch writes the columns and every read that returns a whole turn
-- row names them, so each fails with SQLSTATE 42703 until the older binary
-- replaces the pod; and a pod that restarts first applies this version again
-- at boot. Guarded: IF EXISTS, so it also runs when the columns are already
-- gone. A catalog change that rewrites nothing, under ACCESS EXCLUSIVE on
-- turns for the file's one implicit transaction.
ALTER TABLE turns
    DROP COLUMN IF EXISTS review_prompt_facts,
    DROP COLUMN IF EXISTS counter_review_gen,
    DROP COLUMN IF EXISTS counter_reviewer_model,
    DROP COLUMN IF EXISTS counter_review_pin;
