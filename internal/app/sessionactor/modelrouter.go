// This file (modelrouter.go) is the model router in the session actor
// (technical plan §50.3 to §50.6): it considers a session at the first
// turn it dispatches, once that turn passed the dispatch round's refusals,
// starts the rating while the sandbox boots, decides when the answer comes
// back or the decision's deadline passes (an in-actor deadline, armed
// again by an actor that takes the session over: A6), and records on each
// dispatched turn the pick it follows beside the model that ran.
//
// In shadow nothing here changes what a turn runs: the pick is recorded,
// never applied, and every turn runs on the model it would have run, with
// no wait. In enforcing (§50.5) the pick is written onto each pending turn
// naming neither model nor effort, in the dispatch round before the
// dispatch gate checks it (applyRouterPick), for a session considered
// while the trigger read enforcing and the trigger at that generation
// since, unless the pick's provider resolves a person's own credential
// when the turn is gated (S9); and the session's first turn waits for the
// decision until the deadline, no longer (routerHold). A pick written onto
// a pending turn that no longer applies when it is next gated is taken
// back, so what a turn runs is decided as its first dispatch reads it,
// and never changes after.
//
// The router never fails a turn by itself failing: considerRouting runs
// inside the dispatch evaluation's transaction under a savepoint whose
// failure is rolled back alone and logged, the rating call runs off the
// actor's loop and reports back through the mailbox, and the turn's record
// is written under a savepoint of the dispatch round, rolled back alone
// when it fails; such a failure leaves the turn running what it would have
// run without the router. The pick's write and the hold are the dispatch
// gate's inputs, and follow its discipline (S5): a read or a write of
// theirs that fails fails the round, which is tried again, and is never
// read as enforcing; in shadow and off they read the trigger alone. With
// the trigger off nothing is called and nothing is written, an answer or a
// deadline arriving after the trigger went off included, but for a pick
// taken back from a pending turn; the trigger and the active version are
// read in the deciding transaction, with no cache.

package sessionactor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	appmodelrouter "github.com/narvidev/narvi/internal/app/modelrouter"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/modelrouter"
	"github.com/narvidev/narvi/internal/domain/providercredential"
	"github.com/narvidev/narvi/internal/platform"
)

// RatingAnswered carries the model router's rating call's outcome for the
// session back to its actor (§50.4), from the task that made the call
// (startRating). Delivered at most once: an outcome lost with an actor
// that stopped leaves the session overdue, and the actor holding the
// session then decides it late at the deadline (routerDeadlinePassed).
type RatingAnswered struct {
	Outcome appmodelrouter.RateOutcome
}

func (RatingAnswered) isCommand() {}

// routerDeadlinePassed is the actor's own model router deadline (A6): the
// rating call's bound and the grace have passed since the rating started.
// The run loop handles it as a command when the actor's deadline timer
// fires (actor.go); never sent through the mailbox.
type routerDeadlinePassed struct{}

func (routerDeadlinePassed) isCommand() {}

// routerActive is the trigger and the active version, as one deciding
// transaction reads them; generation counts the trigger's changes
// (migrations/000217), read in the same statement as its mode.
type routerActive struct {
	mode       modelrouter.Mode
	generation int64
	paramsID   pgtype.UUID
	params     modelrouter.Parameters
	hasVersion bool
}

// enforces reports whether a session's pick applies under active (A8): the
// trigger reads enforcing, the session was considered while it did, and
// it has not changed since: the session's generation is the trigger's. So
// a flip to enforcing applies to the sessions considered after it, a
// session considered in shadow (or before the trigger left enforcing and
// came back) never changes model, and a flip out of enforcing applies at
// once. Counts, not instants: a round that began before a flip and read
// the trigger after it records the generation it read with the mode.
func (r routerActive) enforces(row sqlcgen.SessionRouting) bool {
	if r.mode != modelrouter.ModeEnforcing || modelrouter.Mode(row.Mode) != modelrouter.ModeEnforcing {
		return false
	}
	return row.ModeGeneration == r.generation
}

// heldFirstTurn reports whether row's session may have its first turn
// held for the decision (routerHold): considered in enforcing, its first
// turn ready to send. Once the trigger no longer enforces the session,
// such a turn is released by whichever of the answer or the deadline
// comes first, not left to the dispatch timer.
func heldFirstTurn(row sqlcgen.SessionRouting) bool {
	return modelrouter.Mode(row.Mode) == modelrouter.ModeEnforcing && row.ReadyAt.Valid
}

// routerEnabled reports whether this actor holds the stores the router
// reads and writes; an actor a test builds without them never routes.
func (a *Actor) routerEnabled() bool {
	return a.stores.platformSettings != nil && a.stores.sessionRouting != nil
}

// readRouterMode reads the trigger in tx, and its generation, with no
// version: what the pick's write and the hold need. A missing
// platform_settings row reads as shadow.
func (a *Actor) readRouterMode(ctx context.Context, tx pgx.Tx) (routerActive, error) {
	row, err := a.stores.platformSettings.WithTx(tx).ModelRouterActive(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return routerActive{mode: modelrouter.ModeShadow}, nil
	}
	if err != nil {
		return routerActive{}, fmt.Errorf("sessionactor: read the model router's trigger: %w", err)
	}
	return routerActive{mode: modelrouter.Mode(row.ModelRouterMode), generation: row.ModeGeneration}, nil
}

// readRouterActive reads the trigger and the active version in tx. A
// missing platform_settings row reads as shadow with no version.
func (a *Actor) readRouterActive(ctx context.Context, tx pgx.Tx) (routerActive, error) {
	row, err := a.stores.platformSettings.WithTx(tx).ModelRouterActive(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return routerActive{mode: modelrouter.ModeShadow}, nil
	}
	if err != nil {
		return routerActive{}, fmt.Errorf("sessionactor: read the model router's trigger: %w", err)
	}
	out := routerActive{mode: modelrouter.Mode(row.ModelRouterMode), generation: row.ModeGeneration, paramsID: row.ParametersID}
	if row.ParametersID.Valid {
		if err := json.Unmarshal(row.ParametersContent, &out.params); err != nil {
			return routerActive{}, fmt.Errorf("sessionactor: decode the model router's active version: %w", err)
		}
		out.hasVersion = true
	}
	return out, nil
}

// routerOverdueSeconds is how long after a rating started an undecided,
// unanswered session is decided late: the call's own bound and the grace.
func (a *Actor) routerOverdueSeconds() float64 {
	return routerOverdue(a.timeouts).Seconds()
}

// readRouting reads the session's routing record in tx, with this actor's
// bounds: the overdue one and the decision's grace.
func (a *Actor) readRouting(ctx context.Context, tx pgx.Tx) (sqlcgen.GetSessionRoutingRow, error) {
	return a.stores.sessionRouting.WithTx(tx).Get(ctx, a.sessionID, a.routerOverdueSeconds(), a.timeouts.ModelRouterRatingGrace.Seconds())
}

// routerOverdue is how long after a rating started an undecided,
// unanswered session is decided late.
func routerOverdue(t platform.Timeouts) time.Duration {
	return t.ModelRouterRatingTimeout + t.ModelRouterRatingGrace
}

// armRouterDeadline arms the actor's model router deadline to fire after
// d, unless one armed before fires sooner: the handler reads the record
// again whenever it fires, and arms what is left.
func (a *Actor) armRouterDeadline(d time.Duration) {
	d = max(d, 0)
	at := time.Now().Add(d)
	if a.routerDeadline != nil && !a.routerDeadlineAt.After(at) {
		return
	}
	a.stopRouterDeadline()
	a.routerDeadline, a.routerDeadlineAt = time.NewTimer(d), at
}

// stopRouterDeadline disarms the actor's model router deadline.
func (a *Actor) stopRouterDeadline() {
	if a.routerDeadline != nil {
		a.routerDeadline.Stop()
		a.routerDeadline = nil
	}
}

// routerDeadlineC is the armed deadline's channel; nil, which a select
// never takes, when none is armed.
func (a *Actor) routerDeadlineC() <-chan time.Time {
	if a.routerDeadline == nil {
		return nil
	}
	return a.routerDeadline.C
}

// pendingRouterDeadline is how long an actor taking a session over waits
// before deciding its rating late (A6): the time left until it is overdue,
// 0 when it is already, for a session undecided whose rating started and
// never answered, or until the decision's deadline when that is sooner for
// a session considered in enforcing whose first turn could be sent (its
// turn waits on the decision); ok is false for any other session. A record
// that cannot be read arms the full bound (logged), so the deadline reads
// it again.
func pendingRouterDeadline(ctx context.Context, store *postgres.SessionRoutingStore, t platform.Timeouts, sessionID pgtype.UUID, logger *slog.Logger) (time.Duration, bool) {
	got, err := store.Get(ctx, sessionID, routerOverdue(t).Seconds(), t.ModelRouterRatingGrace.Seconds())
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		logger.Warn("sessionactor: the model router could not read the session's routing; its deadline reads it again", "error", err)
		return routerOverdue(t), true
	}
	row := got.SessionRouting
	if row.DecidedAt.Valid || row.AnsweredAt.Valid || !row.RatingStartedAt.Valid {
		return 0, false
	}
	left := platform.MicrosecondsToDuration(got.UntilOverdueUs)
	if modelrouter.Mode(row.Mode) == modelrouter.ModeEnforcing && row.ReadyAt.Valid {
		left = min(left, platform.MicrosecondsToDuration(got.UntilGraceUs))
	}
	return left, true
}

// considerRouting considers the session for the model router inside a
// dispatch evaluation's transaction (planDispatch), once target, the
// pending turn the round would dispatch, passed the round's refusals (the
// stop gate, the dispatch refusals, the session guard) and before its
// sandbox is planned, so the rating runs while the sandbox boots (§50.4)
// and a turn refused before it starts is never rated. A session is
// considered once, at the first turn it dispatches, while the trigger is
// not off: it is excluded with its reason (§50.3), or its rating is due. Everything here runs under
// a savepoint: a failure is rolled back alone and logged, and never fails
// or changes the evaluation. What the evaluation's commit makes true is
// kept in pendingRouting, which settleRouting applies once it commits and
// discardRouting drops when it does not.
func (a *Actor) considerRouting(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, turns []sqlcgen.Turn, target sqlcgen.Turn) {
	a.pendingRouting = pendingRouting{}
	if a.routingConsidered || !a.routerEnabled() {
		return
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		a.logger.Warn("sessionactor: the model router could not open its savepoint; the session is considered later", "error", err)
		return
	}
	pending, err := a.considerRoutingIn(ctx, sp, sessionRow, turns, target)
	if err != nil {
		_ = sp.Rollback(ctx)
		a.logger.Warn("sessionactor: the model router could not consider the session; its turns run as they would anyway", "error", err)
		return
	}
	if err := sp.Commit(ctx); err != nil {
		a.logger.Warn("sessionactor: the model router could not release its savepoint", "error", err)
		return
	}
	a.pendingRouting = pending
}

// pendingRouting is what one evaluation's consideration makes true once
// that evaluation commits: the session considered, and the rating to start,
// or the one counted at once when none could be.
type pendingRouting struct {
	considered bool
	launch     *appmodelrouter.RateInput
	rated      routerRating
}

// settleRouting applies the last committed evaluation's consideration:
// the session is considered for good, its rating starts, and the actor's
// deadline for it is armed; or the rating it could not ask for is counted.
func (a *Actor) settleRouting(ctx context.Context) {
	p := a.pendingRouting
	a.pendingRouting = pendingRouting{}
	a.countRouterRating(ctx, p.rated)
	if p.considered {
		a.routingConsidered = true
	}
	if p.launch != nil {
		a.startRating(*p.launch)
		a.armRouterDeadline(routerOverdue(a.timeouts))
	}
}

// discardRouting drops a consideration whose evaluation did not commit.
func (a *Actor) discardRouting() { a.pendingRouting = pendingRouting{} }

// considerRoutingIn is considerRouting's work, in its savepoint tx.
func (a *Actor) considerRoutingIn(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, turns []sqlcgen.Turn, target sqlcgen.Turn) (pendingRouting, error) {
	active, err := a.readRouterActive(ctx, tx)
	if err != nil || active.mode == modelrouter.ModeOff {
		return pendingRouting{}, err
	}
	routing := a.stores.sessionRouting.WithTx(tx)
	if _, err := a.readRouting(ctx, tx); err == nil {
		return pendingRouting{considered: true}, nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return pendingRouting{}, fmt.Errorf("sessionactor: read the session's routing: %w", err)
	}
	if anyDispatched(turns) {
		// The session ran before the router considered it (the trigger
		// was off): it is never considered, and its turns read
		// session_not_routed.
		return pendingRouting{considered: true}, nil
	}
	facts := modelrouter.SessionFacts{
		FirstTurnIsReviewAttempt:    target.IsReviewAttempt,
		Child:                       sessionRow.ParentSessionID.Valid,
		FirstTurnNamesModelOrEffort: namesModelOrEffort(target),
		OnPi:                        sessionAgentRuntime(sessionRow) == agentruntime.Pi,
		HasParameters:               active.hasVersion,
	}
	// The credentials are read only when they can decide: a session no
	// earlier reason excludes, so a session no version could route reads
	// none.
	var repos []string
	if _, excluded := modelrouter.Exclusion(facts); !excluded {
		creds, scopeRepos, err := a.routerCredentials(ctx, tx, sessionRow, &credentialReads{})
		if err != nil {
			return pendingRouting{}, err
		}
		facts.DefaultIsPersonal, repos = creds.PersonalFor(a.piDefaultModel()), scopeRepos
	}
	params := sqlcgen.InsertSessionRoutingParams{SessionID: a.sessionID, Mode: string(active.mode), ModeGeneration: active.generation, ParametersID: active.paramsID}
	if reason, excluded := modelrouter.Exclusion(facts); excluded {
		r := string(reason)
		params.Reason = &r
	} else {
		model := active.params.Rater.Model
		params.RaterModel = &model
	}
	row, err := routing.Insert(ctx, params)
	if errors.Is(err, pgx.ErrNoRows) {
		return pendingRouting{considered: true}, nil
	}
	if err != nil {
		return pendingRouting{}, fmt.Errorf("sessionactor: consider the session for the model router: %w", err)
	}
	if row.Reason != nil {
		return pendingRouting{considered: true}, nil
	}
	if a.registry == nil || a.registry.routerRater == nil {
		// No rating call can be made: decided at once, as a failed call.
		// Not through decideRouting: a count owed inside this savepoint
		// would survive its rollback (routerratings.go).
		rated, err := a.decideSession(ctx, tx, row, modelrouter.Rating{Status: modelrouter.RatingFailed})
		return pendingRouting{considered: true, rated: rated}, err
	}
	return pendingRouting{considered: true, launch: &appmodelrouter.RateInput{
		Rater:        active.params.Rater,
		Prompt:       stringOrEmpty(target.Prompt),
		Origin:       string(sessionRow.SpawnSource),
		Repositories: repos,
	}}, nil
}

// startRating makes the rating call off the actor's loop, as a task of the
// registry's (Registry.routerTasks), and sends its outcome to whichever
// actor holds the session then. The call is bounded by the port client's
// own timeout (ModelRouterRatingTimeout, one attempt) and ends with the
// registry; an outcome that comes back once the registry is shutting down
// is dropped, never spawning an actor, and the actor that next holds the
// session decides it at the deadline (A6).
func (a *Actor) startRating(in appmodelrouter.RateInput) {
	r := a.registry
	rater := appmodelrouter.Rater{LLM: r.routerRater}
	sessionID := a.sessionID
	logger := a.logger
	task := func() error {
		ctx := r.lifecycleCtx
		out := rater.Rate(ctx, in)
		if ctx.Err() != nil {
			return nil
		}
		if out.Failure != "" {
			logger.Warn("sessionactor: the model router's rating call failed; the session is decided without one",
				"code", out.Failure, "rater_model", in.Rater.Model, "latency_ms", out.Latency.Milliseconds())
		}
		actor, err := r.GetOrSpawn(ctx, sessionID)
		if err == nil {
			err = actor.Send(ctx, RatingAnswered{Outcome: out})
		}
		if err != nil {
			logger.Warn("sessionactor: the model router's rating could not reach the session's actor; the session will be decided late", "error", err)
		}
		return nil
	}
	r.routerTasks.Go(task)
}

// handleRatingAnswered records the rating call's outcome, once, and
// decides the session when it is not decided yet: an answer after the
// decision's deadline is recorded late and read as no rating (§50.4). With
// the trigger off by the time it arrives, nothing is written (S4).
//
// In enforcing, the decision releases the session's first turn waiting on
// it (routerHold): a dispatch evaluation follows the commit at once. So
// does an answer that finds the trigger no longer enforcing a session
// whose first turn may be held (heldFirstTurn), off included: the round no
// longer holds it, and the turn leaves now, not when the dispatch timer is
// next read.
func (a *Actor) handleRatingAnswered(ctx context.Context, cmd RatingAnswered) error {
	if !a.routerEnabled() {
		return nil
	}
	release := false
	err := a.transact(ctx, func(ctx context.Context, tx pgx.Tx) error {
		release = false
		active, err := a.readRouterActive(ctx, tx)
		if err != nil {
			return err
		}
		if active.mode == modelrouter.ModeOff {
			release, err = a.heldUnderOff(ctx, tx)
			return err
		}
		out := cmd.Outcome
		answer := "answered"
		if out.Status == modelrouter.RatingFailed {
			answer = "failed"
		}
		latency := out.Latency.Milliseconds()
		params := sqlcgen.RecordSessionRoutingAnswerParams{
			SessionID: a.sessionID, Answer: &answer, LatencyMs: &latency,
			GraceSeconds: a.timeouts.ModelRouterRatingGrace.Seconds(),
		}
		if out.CostUSD != nil && !math.IsNaN(*out.CostUSD) && *out.CostUSD >= 0 {
			params.CostUsd = usdNumeric(*out.CostUSD)
		}
		if out.Raw != nil {
			raw, err := json.Marshal(out.Raw)
			if err != nil {
				return fmt.Errorf("sessionactor: encode the rating: %w", err)
			}
			params.RawDistribution = raw
		}
		row, err := a.stores.sessionRouting.WithTx(tx).RecordAnswer(ctx, params)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("sessionactor: record the rating: %w", err)
		}
		enforces := active.enforces(row)
		release = heldFirstTurn(row) && !enforces
		if row.DecidedAt.Valid {
			return nil
		}
		rating := modelrouter.Rating{Status: out.Status, Raw: out.Raw}
		if row.Late {
			rating = modelrouter.Rating{Status: modelrouter.RatingLate}
		}
		release = release || enforces
		return a.decideRouting(ctx, tx, row, rating)
	})
	if err != nil || !release {
		return err
	}
	return a.handleEnsureDispatched(ctx)
}

// handleRouterDeadline is the actor's model router deadline (A6): a session
// whose rating started and never answered is decided late once the call's
// bound and the grace have passed, with no new turn needed, or, in
// enforcing, once the decision's deadline has passed (its first turn
// waits on it, routerHold); the deadline is armed again for the time left
// when the database's clock says neither has passed yet. In enforcing, a
// decision made here is followed by a dispatch evaluation, which sends the
// turn it released; so is a deadline that finds the trigger no longer
// enforcing a session whose first turn may be held (heldFirstTurn), off
// included, so that turn leaves by the deadline it was held for. With the
// trigger off, nothing is written (S4).
func (a *Actor) handleRouterDeadline(ctx context.Context) error {
	if !a.routerEnabled() {
		return nil
	}
	rearm := time.Duration(-1)
	release := false
	err := a.transact(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rearm, release = -1, false
		active, err := a.readRouterActive(ctx, tx)
		if err != nil {
			return err
		}
		if active.mode == modelrouter.ModeOff {
			release, err = a.heldUnderOff(ctx, tx)
			return err
		}
		got, err := a.readRouting(ctx, tx)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("sessionactor: read the session's routing: %w", err)
		}
		row := got.SessionRouting
		enforces := active.enforces(row)
		release = heldFirstTurn(row) && !enforces
		switch {
		case row.DecidedAt.Valid || row.AnsweredAt.Valid || !row.RatingStartedAt.Valid:
			return nil
		case got.Overdue || (enforces && got.PastGrace):
			release = release || enforces
			return a.decideRouting(ctx, tx, row, modelrouter.Rating{Status: modelrouter.RatingLate})
		default:
			rearm = platform.MicrosecondsToDuration(got.UntilOverdueUs)
			if enforces && row.ReadyAt.Valid {
				rearm = min(rearm, platform.MicrosecondsToDuration(got.UntilGraceUs))
			}
			return nil
		}
	})
	if err != nil {
		return err
	}
	if rearm >= 0 {
		a.armRouterDeadline(rearm)
	}
	if !release {
		return nil
	}
	return a.handleEnsureDispatched(ctx)
}

// heldUnderOff reports, with the trigger off, whether the session's first
// turn may be held for a decision (heldFirstTurn), so the round that
// follows sends it. It reads, and writes nothing (S4).
func (a *Actor) heldUnderOff(ctx context.Context, tx pgx.Tx) (bool, error) {
	got, err := a.readRouting(ctx, tx)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("sessionactor: read the session's routing: %w", err)
	}
	return heldFirstTurn(got.SessionRouting), nil
}

// decideRouting is decideSession in a transaction of the actor's own (tx is
// transact's, never a savepoint of it), which owes the rating's count
// (routerratings.go).
func (a *Actor) decideRouting(ctx context.Context, tx pgx.Tx, row sqlcgen.SessionRouting, rating modelrouter.Rating) error {
	rated, err := a.decideSession(ctx, tx, row, rating)
	if err != nil {
		return err
	}
	a.owedOnCommit(func(ctx context.Context) { a.countRouterRating(ctx, rated) })
	return nil
}

// decideSession decides a routed session (§50.4, §50.5) under the version
// it was considered with, reading what can be picked for it now with its
// credentials, and writes the pick onto its turns already dispatched and
// following it. It returns the rating to count once tx has committed: none
// for a session that was decided already.
func (a *Actor) decideSession(ctx context.Context, tx pgx.Tx, row sqlcgen.SessionRouting, rating modelrouter.Rating) (routerRating, error) {
	if !row.ParametersID.Valid {
		return routerRating{}, nil
	}
	version, err := a.stores.platformSettings.WithTx(tx).ModelRouterParameters(ctx, row.ParametersID)
	if err != nil {
		return routerRating{}, fmt.Errorf("sessionactor: read the session's model router version: %w", err)
	}
	var params modelrouter.Parameters
	if err := json.Unmarshal(version.Content, &params); err != nil {
		return routerRating{}, fmt.Errorf("sessionactor: decode the session's model router version: %w", err)
	}
	sessionRow, err := a.stores.session.WithTx(tx).Get(ctx, a.sessionID)
	if err != nil {
		return routerRating{}, fmt.Errorf("sessionactor: read the session: %w", err)
	}
	creds, _, err := a.routerCredentials(ctx, tx, sessionRow, &credentialReads{})
	if err != nil {
		return routerRating{}, err
	}
	resolver, err := a.modelResolver()
	if err != nil {
		return routerRating{}, err
	}
	candidates, err := appmodelrouter.Candidates(ctx, resolver, a.addedModels(tx), creds, params.Models())
	if err != nil {
		return routerRating{}, fmt.Errorf("sessionactor: read the model router's candidates: %w", err)
	}
	d := modelrouter.Decide(modelrouter.DecideInput{Params: params, Rating: rating, Candidates: candidates, Default: a.piDefaultModel()})
	decide := sqlcgen.DecideSessionRoutingParams{
		SessionID: a.sessionID,
		Reason:    strRef(string(d.Reason)), Level: strRef(string(d.Level)), PickSource: strRef(string(d.Source)),
		PickModel: nonEmpty(d.PickModel), PickEffort: nonEmpty(d.PickEffort), DefaultCause: nonEmpty(string(d.Cause)),
	}
	if d.Calibrated != nil {
		if decide.CalibratedDistribution, err = json.Marshal(d.Calibrated); err != nil {
			return routerRating{}, fmt.Errorf("sessionactor: encode the calibrated rating: %w", err)
		}
	}
	if _, err := a.stores.sessionRouting.WithTx(tx).Decide(ctx, decide); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return routerRating{}, nil
		}
		return routerRating{}, fmt.Errorf("sessionactor: record the model router's decision: %w", err)
	}
	if err := a.stores.turn.WithTx(tx).FillRouterPicks(ctx, a.sessionID, nonEmpty(d.PickModel), nonEmpty(d.PickEffort)); err != nil {
		return routerRating{}, fmt.Errorf("sessionactor: write the pick onto the session's turns: %w", err)
	}
	return ratingOf(row, d.Reason), nil
}

// recordRouterTurn writes target's model router record at its first
// dispatch (§50.6), under a savepoint of the dispatch round: a failure is
// rolled back alone and logged, and the turn is dispatched as it would be
// anyway. With the trigger off nothing is written.
func (a *Actor) recordRouterTurn(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, target sqlcgen.Turn) {
	if !a.routerEnabled() {
		return
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		a.logger.Warn("sessionactor: the model router could not open its savepoint; the turn records nothing", "error", err)
		return
	}
	if err := a.writeRouterTurn(ctx, sp, sessionRow, target); err != nil {
		_ = sp.Rollback(ctx)
		a.logger.Warn("sessionactor: the model router could not record the turn; it runs as it would anyway", "error", err, "turn_id", target.ID.String())
		return
	}
	if err := sp.Commit(ctx); err != nil {
		a.logger.Warn("sessionactor: the model router could not release its savepoint", "error", err)
	}
}

// writeRouterTurn is recordRouterTurn's work, in the savepoint tx.
func (a *Actor) writeRouterTurn(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, target sqlcgen.Turn) error {
	active, err := a.readRouterActive(ctx, tx)
	if err != nil || active.mode == modelrouter.ModeOff {
		return err
	}
	routing := a.stores.sessionRouting.WithTx(tx)
	var row *sqlcgen.SessionRouting
	got, err := a.readRouting(ctx, tx)
	switch {
	case err == nil:
		if !got.SessionRouting.ReadyAt.Valid {
			if err := routing.RecordReady(ctx, a.sessionID); err != nil {
				return fmt.Errorf("record the first dispatch: %w", err)
			}
		}
		row = &got.SessionRouting
	case !errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("read the session's routing: %w", err)
	}

	// A turn carrying the pick was written in this round, before the
	// dispatch gate, under the trigger at enforcing (applyRouterPick takes
	// a pick back in every round it no longer applies to): its record says
	// so, whatever a later read of the trigger in this round says.
	applied := routerApplied(target)
	mode := string(active.mode)
	if applied {
		mode = string(modelrouter.ModeEnforcing)
	}
	reason := modelrouter.TurnSessionNotRouted
	switch {
	case explicitChoice(target):
		reason = modelrouter.TurnExplicitChoice
	case row != nil && routedReason(row.Reason):
		reason = modelrouter.TurnSessionPick
		switch {
		case applied:
		case active.mode == modelrouter.ModeEnforcing && !active.enforces(*row):
			reason = modelrouter.TurnDecidedInShadow
		case active.enforces(*row) && row.DecidedAt.Valid:
			// Enforcing applied no pick to a turn of a session it routes:
			// the pick's provider resolves a person's own credential now
			// (applyRouterPick, S9 at every turn), read again here.
			personal, err := a.pickOnPersonalCredential(ctx, tx, sessionRow, *row, &credentialReads{})
			if err != nil {
				return fmt.Errorf("read the session's provider credentials: %w", err)
			}
			if personal {
				reason = modelrouter.TurnPersonalCredential
			}
		}
	}
	params := sqlcgen.RecordTurnRouterParams{
		ID: target.ID, RouterMode: &mode, RouterApplied: &applied, RouterReason: strRef(string(reason)),
		RouterRanModel: nonEmpty(a.runtimeOffer.EffectiveModel(sessionAgentRuntime(sessionRow), stringOrEmpty(target.ModelID))),
	}
	if row != nil {
		params.RouterParametersID = row.ParametersID
		if reason != modelrouter.TurnExplicitChoice && reason != modelrouter.TurnSessionNotRouted && row.DecidedAt.Valid {
			params.RouterPickModel, params.RouterPickEffort = row.PickModel, row.PickEffort
		}
	}
	if err := a.stores.turn.WithTx(tx).RecordRouter(ctx, params); err != nil {
		return fmt.Errorf("record the turn: %w", err)
	}
	return nil
}

// routerCredentials reads what the router needs of sessionRow's provider
// credentials (§50.5): for each provider its resolution reaches, the kind
// of the credential it resolves to and whether that credential is a
// person's own; and the session's repositories' full names, primary first.
// The session's credential scope is reads' when a check of the round
// loaded it already. Nothing is known for an actor built without the
// credential stores.
func (a *Actor) routerCredentials(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, reads *credentialReads) (appmodelrouter.CredentialFacts, []string, error) {
	scope, ok, err := a.roundScope(ctx, tx, sessionRow, reads)
	if err != nil || !ok {
		return appmodelrouter.CredentialFacts{}, nil, err
	}
	rows, err := scope.Candidates(ctx, a.stores.providerCredential(tx))
	if err != nil {
		return appmodelrouter.CredentialFacts{}, nil, fmt.Errorf("sessionactor: read the session's provider credentials: %w", err)
	}
	creds := appmodelrouter.CredentialFacts{
		Kinds:    map[providercredential.Provider]providercredential.Kind{},
		Personal: map[providercredential.Provider]bool{},
	}
	for provider, row := range scope.Winners(rows) {
		creds.Kinds[provider] = providercredential.Kind(row.Kind)
		creds.Personal[provider] = row.Scope == sqlcgen.ProviderCredentialScopeUser
	}
	return creds, scope.RepoFullNames, nil
}

// anyDispatched reports whether one of turns was ever dispatched.
func anyDispatched(turns []sqlcgen.Turn) bool {
	for _, t := range turns {
		if t.DispatchedAt.Valid {
			return true
		}
	}
	return false
}

// namesModelOrEffort reports whether t names a model or an effort.
func namesModelOrEffort(t sqlcgen.Turn) bool {
	return (t.ModelID != nil && *t.ModelID != "") || (t.Effort != nil && *t.Effort != "")
}

// explicitChoice reports whether t names a model or an effort of its own:
// a choice the router never overrides (§50.3). A model and an effort the
// router wrote (router_applied) are its pick, not a choice.
func explicitChoice(t sqlcgen.Turn) bool {
	return !routerApplied(t) && namesModelOrEffort(t)
}

// routerApplied reports whether t carries the router's pick, written by
// enforcing (applyRouterPick).
func routerApplied(t sqlcgen.Turn) bool {
	return t.RouterApplied != nil && *t.RouterApplied
}

// applyRouterPick is enforcing's write of the session's pick onto target,
// a pending turn the dispatch round is about to gate (§50.5, A9): in the
// round's transaction, before the dispatch gate's checks, so the gate
// checks the routed model, the prompt sends it, and every reader of
// turns.model_id (the spend cap, the analytics, the turns read) reads it.
// The pick applies to a turn never dispatched naming neither model nor
// effort, in a session enforcing routes now (routerActive.enforces) and
// decided; its model is left unnamed when it is the runtime's default
// (the turn runs it as it would anyway, and the gate checks what it
// checks today), its effort when it is the default level. It does not
// apply when its provider's winning credential for the session is a
// person's own now (S9, read at every turn: a person may add their own
// key after the decision): the turn names nothing and runs the session's
// default, as it would without the router, and its record says why
// (personal_credential). A session whose decision's deadline has passed
// with no answer is decided late here first (A6), so a round that finds
// the deadline passed (an actor taking the session over) never sends the
// turn on the model it would have run. A pick written in an earlier round
// that no longer applies (the trigger left enforcing, or the provider now
// resolves a person's credential, before the turn was sent) is taken
// back. It returns
// target as it now stands. A read or a write that fails is returned, as
// the gate's own are: the round fails and is tried again, and is never
// read as enforcing (S5).
func (a *Actor) applyRouterPick(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, target sqlcgen.Turn, reads *credentialReads) (sqlcgen.Turn, error) {
	if !a.routerEnabled() || target.RouterMode != nil || explicitChoice(target) {
		return target, nil
	}
	active, err := a.readRouterMode(ctx, tx)
	if err != nil {
		return target, err
	}
	var want sqlcgen.ApplyTurnRouterPickParams
	if active.mode == modelrouter.ModeEnforcing {
		got, err := a.readRouting(ctx, tx)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return target, fmt.Errorf("sessionactor: read the session's routing: %w", err)
		}
		row := got.SessionRouting
		if active.enforces(row) && !row.DecidedAt.Valid && !row.AnsweredAt.Valid && row.RatingStartedAt.Valid && got.PastGrace {
			if err := a.decideRouting(ctx, tx, row, modelrouter.Rating{Status: modelrouter.RatingLate}); err != nil {
				return target, err
			}
			if got, err = a.readRouting(ctx, tx); err != nil {
				return target, fmt.Errorf("sessionactor: read the session's routing: %w", err)
			}
			row = got.SessionRouting
		}
		if active.enforces(row) && row.DecidedAt.Valid && routedReason(row.Reason) {
			personal, err := a.pickOnPersonalCredential(ctx, tx, sessionRow, row, reads)
			if err != nil {
				return target, err
			}
			if !personal {
				applied := true
				want.RouterApplied = &applied
				if modelrouter.Source(stringOrEmpty(row.PickSource)) != modelrouter.SourceDefault {
					want.ModelID, want.Effort = row.PickModel, row.PickEffort
				}
			}
		}
	}
	if (want.RouterApplied != nil) == routerApplied(target) {
		return target, nil
	}
	want.ID = target.ID
	written, err := a.stores.turn.WithTx(tx).ApplyRouterPick(ctx, want)
	if err != nil {
		return target, fmt.Errorf("sessionactor: write the model router's pick onto the turn: %w", err)
	}
	if written {
		target.ModelID, target.Effort, target.RouterApplied = want.ModelID, want.Effort, want.RouterApplied
	}
	return target, nil
}

// pickOnPersonalCredential reports whether row's pick names a model whose
// provider's winning credential for the session is a person's own now
// (S9, read at every turn the pick would apply to). A pick that fell to
// the default writes no model, so the turn runs what it would without the
// router, and is never this check's business. A read that fails is
// returned.
func (a *Actor) pickOnPersonalCredential(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, row sqlcgen.SessionRouting, reads *credentialReads) (bool, error) {
	if row.PickModel == nil || modelrouter.Source(stringOrEmpty(row.PickSource)) == modelrouter.SourceDefault {
		return false, nil
	}
	creds, _, err := a.routerCredentials(ctx, tx, sessionRow, reads)
	if err != nil {
		return false, err
	}
	return creds.PersonalFor(*row.PickModel), nil
}

// routerHold reports how long the session's first turn, about to be sent
// (target), waits for the decision in enforcing (A6): from the instant it
// could first be sent (ready_at, recorded here then) until the decision's
// deadline, the grace later, and no longer; nil when it is not held: the
// trigger not enforcing the session, the session decided or its rating not
// in flight, the turn not the session's first, or the deadline passed. A
// later turn never waits. The round that holds the turn sends nothing; the
// decision (handleRatingAnswered) or the deadline (handleRouterDeadline,
// armed for the time returned) evaluates again, as either does once the
// trigger no longer enforces the session, and the session's dispatch
// timer, armed for the same instant, does so too for an actor that takes
// the session over. A read or a write that fails is returned, as
// applyRouterPick's are.
func (a *Actor) routerHold(ctx context.Context, tx pgx.Tx, turns []sqlcgen.Turn, target sqlcgen.Turn) (*time.Duration, error) {
	if !a.routerEnabled() || target.RouterMode != nil || namesModelOrEffort(target) || anyDispatched(turns) {
		return nil, nil
	}
	active, err := a.readRouterMode(ctx, tx)
	if err != nil || active.mode != modelrouter.ModeEnforcing {
		return nil, err
	}
	got, err := a.readRouting(ctx, tx)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("sessionactor: read the session's routing: %w", err)
	}
	row := got.SessionRouting
	if !active.enforces(row) || row.DecidedAt.Valid || row.AnsweredAt.Valid || !row.RatingStartedAt.Valid {
		return nil, nil
	}
	if !row.ReadyAt.Valid {
		if err := a.stores.sessionRouting.WithTx(tx).RecordReady(ctx, a.sessionID); err != nil {
			return nil, fmt.Errorf("sessionactor: record the first turn ready: %w", err)
		}
		if got, err = a.readRouting(ctx, tx); err != nil {
			return nil, fmt.Errorf("sessionactor: read the session's routing: %w", err)
		}
	}
	wait := platform.MicrosecondsToDuration(got.UntilGraceUs)
	if got.PastGrace || wait <= 0 {
		return nil, nil
	}
	if err := a.stores.timer.WithTx(tx).ArmDispatchAfter(ctx, a.sessionID, wait); err != nil {
		return nil, fmt.Errorf("sessionactor: arm the dispatch timer for the model router's deadline: %w", err)
	}
	return &wait, nil
}

// routedReason reports whether a session's recorded reason is a routed
// session's: decided from a rating, or a rating still in flight (NULL).
func routedReason(reason *string) bool {
	if reason == nil {
		return true
	}
	switch modelrouter.Reason(*reason) {
	case modelrouter.ReasonRated, modelrouter.ReasonRatingLate, modelrouter.ReasonRatingFailed, modelrouter.ReasonRatingInvalid, modelrouter.ReasonUncalibrated:
		return true
	}
	return false
}

func strRef(s string) *string { return &s }

// nonEmpty is s, nil when empty.
func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// usdNumeric is a cost in USD as session_routing.cost_usd stores it,
// rounded to the micro-dollar.
func usdNumeric(usd float64) pgtype.Numeric {
	micros := int64(math.Round(usd * 1e6))
	return pgtype.Numeric{Int: big.NewInt(micros), Exp: -6, Valid: true}
}
