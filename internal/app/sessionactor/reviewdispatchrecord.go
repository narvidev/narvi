package sessionactor

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/review"
)

// recordReviewDispatch records on target what the dispatch being planned
// sends it with (technical plan §26.4), in that dispatch's transaction: what
// sandboxRow's gen was told of its counter-reviewer, and what target's
// prompt asked of a verdict's findings (review.PromptFacts). It writes
// nothing for a session that is not a pull request's review session.
//
// The counter-reviewer is the sandbox's own record, copied only when it is
// that of the gen the turn goes to: a record another gen left, or none,
// clears what an earlier dispatch copied. So the turn names the
// counter-reviewer of the gen that runs it, the one the verdict that gen
// posts records too (reviewverdict.CounterReviewRecordForGen).
func (a *Actor) recordReviewDispatch(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, sandboxRow sqlcgen.Sandbox, target sqlcgen.Turn) error {
	if sessionRow.SpawnSource != sqlcgen.SessionSpawnSourceGithub {
		return nil
	}
	record := sqlcgen.RecordTurnReviewDispatchParams{ID: target.ID}
	if recorded := sandboxRow.CounterReviewPinGen; recorded != nil && *recorded == sandboxRow.Gen {
		record.CounterReviewPin = sandboxRow.CounterReviewPin
		record.CounterReviewerModel = sandboxRow.CounterReviewerModel
		record.CounterReviewGen = recorded
	}
	if target.Prompt != nil {
		facts, err := json.Marshal(review.ReadPromptFacts(*target.Prompt))
		if err != nil {
			return fmt.Errorf("sessionactor: encode the review prompt's facts: %w", err)
		}
		record.ReviewPromptFacts = facts
	}
	if err := a.stores.turn.WithTx(tx).RecordReviewDispatch(ctx, record); err != nil {
		return fmt.Errorf("sessionactor: record what the review turn is sent with: %w", err)
	}
	return nil
}
