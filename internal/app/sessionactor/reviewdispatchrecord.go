package sessionactor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/reviewattempt"
	"github.com/narvidev/narvi/internal/domain/review"
)

// withSentText is target with the text it is sent, and whether that text was
// rendered from the bundle stored with it, as a review attempt's is
// (reviewattempt.Text). Each path that sends a turn calls it before anything
// reads target.Prompt, the record of what that prompt asks included
// (recordReviewDispatch).
func (a *Actor) withSentText(ctx context.Context, tx pgx.Tx, target sqlcgen.Turn) (sqlcgen.Turn, bool, error) {
	text, rendered, err := reviewattempt.Text(ctx, tx, target)
	if err != nil {
		return sqlcgen.Turn{}, false, fmt.Errorf("sessionactor: read the turn's text: %w", err)
	}
	target.Prompt = text
	return target, rendered, nil
}

// recordReviewDispatch records on target what the dispatch being planned
// sends it with (technical plan §26.4), in that dispatch's transaction: what
// sandboxRow's gen was told of its counter-reviewer, and what target's
// prompt asked of a verdict's findings (review.PromptFacts), rendered from
// its bundle or not (withSentText). It writes
// nothing for a session no pull request claims, an automatic fix's among
// them, whose source is GitHub too. Only the GitHub ingress claims a
// session, so any other is passed over without a read.
//
// The counter-reviewer is the sandbox's own record, copied only when it is
// that of the gen the turn goes to: a record another gen left, or none,
// clears what an earlier dispatch copied. It is what that gen was told, for
// any turn sent to it; a counter-review only runs on the deep path (§26.9),
// so it says which one ran for a deep review alone.
func (a *Actor) recordReviewDispatch(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, sandboxRow sqlcgen.Sandbox, target sqlcgen.Turn, rendered bool) error {
	if sessionRow.SpawnSource != sqlcgen.SessionSpawnSourceGithub || a.stores.githubPRSession == nil {
		return nil
	}
	if _, err := a.stores.githubPRSession.WithTx(tx).GetBySessionID(ctx, a.sessionID); errors.Is(err, pgx.ErrNoRows) {
		return nil
	} else if err != nil {
		return fmt.Errorf("sessionactor: read the session's pull request claim: %w", err)
	}
	record := sqlcgen.RecordTurnReviewDispatchParams{ID: target.ID}
	if recorded := sandboxRow.CounterReviewPinGen; recorded != nil && *recorded == sandboxRow.Gen {
		record.CounterReviewPin = sandboxRow.CounterReviewPin
		record.CounterReviewerModel = sandboxRow.CounterReviewerModel
		record.CounterReviewGen = recorded
	}
	if target.Prompt != nil {
		facts := review.ReadPromptFacts(*target.Prompt)
		facts.FromBundle = rendered
		raw, err := json.Marshal(facts)
		if err != nil {
			return fmt.Errorf("sessionactor: encode the review prompt's facts: %w", err)
		}
		record.ReviewPromptFacts = raw
	}
	if err := a.stores.turn.WithTx(tx).RecordReviewDispatch(ctx, record); err != nil {
		return fmt.Errorf("sessionactor: record what the review turn is sent with: %w", err)
	}
	return nil
}
