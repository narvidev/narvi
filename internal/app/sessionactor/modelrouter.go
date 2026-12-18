// This file (modelrouter.go) is the model router's shadow in the session
// actor (technical plan §50.3 to §50.6): it considers a session at its
// first turn, starts the rating while the sandbox boots, decides when the
// answer comes back or the decision's deadline passes, and records on
// each dispatched turn the pick it follows beside the model that ran.
//
// Nothing here changes what a turn runs: in shadow the pick is recorded,
// never applied, and every turn runs on the model it would have run. The
// rating never delays, refuses or fails a turn: considerRouting runs
// inside the dispatch evaluation's transaction under a savepoint whose
// failure is rolled back alone and logged, the rating call runs off the
// actor's loop and reports back through the mailbox, and the turn's record
// is written under a savepoint of the dispatch round, rolled back alone
// when it fails. With the trigger off nothing is called and nothing is
// written; the trigger and the active version are read in the deciding
// transaction, with no cache.

package sessionactor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	appmodelrouter "github.com/narvidev/narvi/internal/app/modelrouter"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/modelrouter"
	"github.com/narvidev/narvi/internal/domain/providercredential"
)

// RatingAnswered carries the model router's rating call's outcome for the
// session back to its actor (§50.4), from the task that made the call
// (startRating). Delivered at most once: an outcome lost with an actor
// that stopped leaves the session overdue, and the next dispatch round
// decides it late.
type RatingAnswered struct {
	Outcome appmodelrouter.RateOutcome
}

func (RatingAnswered) isCommand() {}

// routerActive is the trigger and the active version, as one deciding
// transaction reads them.
type routerActive struct {
	mode       modelrouter.Mode
	paramsID   pgtype.UUID
	params     modelrouter.Parameters
	hasVersion bool
}

// routerEnabled reports whether this actor holds the stores the router
// reads and writes; an actor a test builds without them never routes.
func (a *Actor) routerEnabled() bool {
	return a.stores.platformSettings != nil && a.stores.sessionRouting != nil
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
	out := routerActive{mode: modelrouter.Mode(row.ModelRouterMode), paramsID: row.ParametersID}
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
	return (a.timeouts.ModelRouterRatingTimeout + a.timeouts.ModelRouterRatingGrace).Seconds()
}

// considerRouting considers the session for the model router inside a
// dispatch evaluation's transaction (planDispatch), right after it read the
// session and its turns, so before its first turn's sandbox is planned and
// the rating runs while the sandbox boots (§50.4). A session is considered
// once, at its first turn, while the trigger is not off: it is excluded
// with its reason (§50.3), or its rating is due. Everything here runs under
// a savepoint: a failure is rolled back alone and logged, and never fails
// or changes the evaluation. What the evaluation's commit makes true is
// kept in pendingRouting, which settleRouting applies once it commits and
// discardRouting drops when it does not.
func (a *Actor) considerRouting(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, turns []sqlcgen.Turn) {
	a.pendingRouting = pendingRouting{}
	if a.routingConsidered || !a.routerEnabled() {
		return
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		a.logger.Warn("sessionactor: the model router could not open its savepoint; the session is considered later", "error", err)
		return
	}
	pending, err := a.considerRoutingIn(ctx, sp, sessionRow, turns)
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
// that evaluation commits: the session considered, and the rating to start.
type pendingRouting struct {
	considered bool
	launch     *appmodelrouter.RateInput
}

// settleRouting applies the last committed evaluation's consideration:
// the session is considered for good, and its rating starts.
func (a *Actor) settleRouting() {
	p := a.pendingRouting
	a.pendingRouting = pendingRouting{}
	if p.considered {
		a.routingConsidered = true
	}
	if p.launch != nil {
		a.startRating(*p.launch)
	}
}

// discardRouting drops a consideration whose evaluation did not commit.
func (a *Actor) discardRouting() { a.pendingRouting = pendingRouting{} }

// considerRoutingIn is considerRouting's work, in its savepoint tx.
func (a *Actor) considerRoutingIn(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, turns []sqlcgen.Turn) (pendingRouting, error) {
	active, err := a.readRouterActive(ctx, tx)
	if err != nil || active.mode == modelrouter.ModeOff {
		return pendingRouting{}, err
	}
	routing := a.stores.sessionRouting.WithTx(tx)
	if _, err := routing.Get(ctx, a.sessionID, a.routerOverdueSeconds()); err == nil {
		return pendingRouting{considered: true}, nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return pendingRouting{}, fmt.Errorf("sessionactor: read the session's routing: %w", err)
	}
	first, ok := firstTurn(turns)
	if !ok {
		return pendingRouting{}, nil
	}
	if first.DispatchedAt.Valid {
		// The session ran before the router considered it (the trigger
		// was off): it is never considered, and its turns read
		// session_not_routed.
		return pendingRouting{considered: true}, nil
	}
	facts := modelrouter.SessionFacts{
		FirstTurnIsReviewAttempt:    first.IsReviewAttempt,
		Child:                       sessionRow.ParentSessionID.Valid,
		FirstTurnNamesModelOrEffort: namesModelOrEffort(first),
		OnPi:                        sessionAgentRuntime(sessionRow) == agentruntime.Pi,
		HasParameters:               active.hasVersion,
	}
	// The credentials are read only when they can decide: a session no
	// earlier reason excludes, so a session no version could route reads
	// none.
	var repos []string
	if _, excluded := modelrouter.Exclusion(facts); !excluded {
		creds, scopeRepos, err := a.routerCredentials(ctx, tx, sessionRow)
		if err != nil {
			return pendingRouting{}, err
		}
		facts.DefaultIsPersonal, repos = creds.PersonalFor(a.piDefaultModel()), scopeRepos
	}
	params := sqlcgen.InsertSessionRoutingParams{SessionID: a.sessionID, Mode: string(active.mode), ParametersID: active.paramsID}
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
		return pendingRouting{considered: true}, a.decideRouting(ctx, tx, row, modelrouter.Rating{Status: modelrouter.RatingFailed})
	}
	return pendingRouting{considered: true, launch: &appmodelrouter.RateInput{
		Rater:        active.params.Rater,
		Prompt:       stringOrEmpty(first.Prompt),
		Origin:       string(sessionRow.SpawnSource),
		Repositories: repos,
	}}, nil
}

// startRating makes the rating call off the actor's loop, as a task of the
// registry's (Registry.routerTasks), and sends its outcome to whichever
// actor holds the session then. The call is bounded by the port client's
// own timeout (ModelRouterRatingTimeout) and ends with the registry.
func (a *Actor) startRating(in appmodelrouter.RateInput) {
	r := a.registry
	rater := appmodelrouter.Rater{LLM: r.routerRater}
	sessionID := a.sessionID
	logger := a.logger
	r.routerTasks.Go(func() error {
		ctx := r.lifecycleCtx
		out := rater.Rate(ctx, in)
		actor, err := r.GetOrSpawn(ctx, sessionID)
		if err == nil {
			err = actor.Send(ctx, RatingAnswered{Outcome: out})
		}
		if err != nil {
			logger.Warn("sessionactor: the model router's rating could not reach the session's actor; the session will be decided late", "error", err)
		}
		return nil
	})
}

// handleRatingAnswered records the rating call's outcome, once, and
// decides the session when it is not decided yet: an answer after the
// decision's deadline is recorded late and read as no rating (§50.4).
func (a *Actor) handleRatingAnswered(ctx context.Context, cmd RatingAnswered) error {
	if !a.routerEnabled() {
		return nil
	}
	return a.transact(ctx, func(ctx context.Context, tx pgx.Tx) error {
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
		if row.DecidedAt.Valid {
			return nil
		}
		rating := modelrouter.Rating{Status: out.Status, Raw: out.Raw}
		if row.Late {
			rating = modelrouter.Rating{Status: modelrouter.RatingLate}
		}
		return a.decideRouting(ctx, tx, row, rating)
	})
}

// decideRouting decides a routed session (§50.4, §50.5) under the version
// it was considered with, reading what can be picked for it now with its
// credentials, and writes the pick onto its turns already dispatched and
// following it.
func (a *Actor) decideRouting(ctx context.Context, tx pgx.Tx, row sqlcgen.SessionRouting, rating modelrouter.Rating) error {
	if !row.ParametersID.Valid {
		return nil
	}
	version, err := a.stores.platformSettings.WithTx(tx).ModelRouterParameters(ctx, row.ParametersID)
	if err != nil {
		return fmt.Errorf("sessionactor: read the session's model router version: %w", err)
	}
	var params modelrouter.Parameters
	if err := json.Unmarshal(version.Content, &params); err != nil {
		return fmt.Errorf("sessionactor: decode the session's model router version: %w", err)
	}
	sessionRow, err := a.stores.session.WithTx(tx).Get(ctx, a.sessionID)
	if err != nil {
		return fmt.Errorf("sessionactor: read the session: %w", err)
	}
	creds, _, err := a.routerCredentials(ctx, tx, sessionRow)
	if err != nil {
		return err
	}
	resolver, err := a.modelResolver()
	if err != nil {
		return err
	}
	candidates, err := appmodelrouter.Candidates(ctx, resolver, a.addedModels(tx), creds, params.Models())
	if err != nil {
		return fmt.Errorf("sessionactor: read the model router's candidates: %w", err)
	}
	d := modelrouter.Decide(modelrouter.DecideInput{Params: params, Rating: rating, Candidates: candidates, Default: a.piDefaultModel()})
	decide := sqlcgen.DecideSessionRoutingParams{
		SessionID: a.sessionID,
		Reason:    strRef(string(d.Reason)), Level: strRef(string(d.Level)), PickSource: strRef(string(d.Source)),
		PickModel: nonEmpty(d.PickModel), PickEffort: nonEmpty(d.PickEffort), DefaultCause: nonEmpty(string(d.Cause)),
	}
	if d.Calibrated != nil {
		if decide.CalibratedDistribution, err = json.Marshal(d.Calibrated); err != nil {
			return fmt.Errorf("sessionactor: encode the calibrated rating: %w", err)
		}
	}
	if _, err := a.stores.sessionRouting.WithTx(tx).Decide(ctx, decide); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("sessionactor: record the model router's decision: %w", err)
	}
	if err := a.stores.turn.WithTx(tx).FillRouterPicks(ctx, a.sessionID, nonEmpty(d.PickModel), nonEmpty(d.PickEffort)); err != nil {
		return fmt.Errorf("sessionactor: write the pick onto the session's turns: %w", err)
	}
	return nil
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
	got, err := routing.Get(ctx, a.sessionID, a.routerOverdueSeconds())
	switch {
	case err == nil:
		if !got.SessionRouting.ReadyAt.Valid {
			if err := routing.RecordReady(ctx, a.sessionID); err != nil {
				return fmt.Errorf("record the first dispatch: %w", err)
			}
		}
		if got.Overdue {
			if err := a.decideRouting(ctx, tx, got.SessionRouting, modelrouter.Rating{Status: modelrouter.RatingLate}); err != nil {
				return err
			}
			if got, err = routing.Get(ctx, a.sessionID, a.routerOverdueSeconds()); err != nil {
				return fmt.Errorf("read the session's routing again: %w", err)
			}
		}
		row = &got.SessionRouting
	case !errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("read the session's routing: %w", err)
	}

	reason := modelrouter.TurnSessionNotRouted
	switch {
	case namesModelOrEffort(target):
		reason = modelrouter.TurnExplicitChoice
	case row != nil && routedReason(row.Reason):
		reason = modelrouter.TurnSessionPick
	}
	applied := false
	mode := string(active.mode)
	params := sqlcgen.RecordTurnRouterParams{
		ID: target.ID, RouterMode: &mode, RouterApplied: &applied, RouterReason: strRef(string(reason)),
		RouterRanModel: nonEmpty(a.runtimeOffer.EffectiveModel(sessionAgentRuntime(sessionRow), stringOrEmpty(target.ModelID))),
	}
	if row != nil {
		params.RouterParametersID = row.ParametersID
		if reason == modelrouter.TurnSessionPick && row.DecidedAt.Valid {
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
// Nothing is known for an actor built without the credential stores.
func (a *Actor) routerCredentials(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session) (appmodelrouter.CredentialFacts, []string, error) {
	scope, ok, err := a.roundScope(ctx, tx, sessionRow, &credentialReads{})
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

// firstTurn is the session's earliest turn by creation.
func firstTurn(turns []sqlcgen.Turn) (sqlcgen.Turn, bool) {
	if len(turns) == 0 {
		return sqlcgen.Turn{}, false
	}
	first := turns[0]
	for _, t := range turns[1:] {
		if t.CreatedAt.Time.Before(first.CreatedAt.Time) {
			first = t
		}
	}
	return first, true
}

// namesModelOrEffort reports whether t names a model or an effort: an
// explicit choice the router never overrides (§50.3).
func namesModelOrEffort(t sqlcgen.Turn) bool {
	return (t.ModelID != nil && *t.ModelID != "") || (t.Effort != nil && *t.Effort != "")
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
