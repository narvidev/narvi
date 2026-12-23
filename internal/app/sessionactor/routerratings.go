package sessionactor

// This file counts how the model router's ratings come out (technical plan
// §51.6), for the alert that reads them while the router enforces: a rater
// that is down sends every routed session to its version's no-rating level,
// and no turn fails for it.
//
// A session is counted once, by the one write that decides it
// (decideSession), and only once that write has committed. Three of the
// four places that decide run in a transaction of the actor's, which owes
// the count as it owes every other (owedOnCommit). The fourth, a session
// considered with no rater to ask, decides inside the consideration's
// savepoint, which is rolled back alone while the evaluation around it
// commits: a count owed there would outlive the decision it counts. So that
// one travels with the consideration (pendingRouting), which is dropped
// with the savepoint, or with the evaluation, and is counted when the
// evaluation has committed (settleRouting).

import (
	"context"
	"fmt"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/modelrouter"
)

// ratedModes are the modes a session can be rated under: the trigger's, off
// left out, under which nothing is.
var ratedModes = []modelrouter.Mode{modelrouter.ModeShadow, modelrouter.ModeEnforcing}

// newRouterRatings constructs model_router_ratings_total and records a zero
// on each of its series: a counter that appears with its first event has no
// earlier point to be compared with, and the first failures after a start
// would be missed.
func newRouterRatings(meter metric.Meter) (metric.Int64Counter, error) {
	ratings, err := meter.Int64Counter(
		"model_router_ratings_total",
		metric.WithDescription("Sessions the model router rated (technical plan §50.4, §51.6), one each, counted once the decision has committed. By outcome: ok (the rater stated a distribution in time), late (no answer by the decision's deadline, whether one came later or never), failed (the call failed, or none could be made), invalid (the answer was not a distribution). By mode: the trigger the session was considered under, shadow (nothing a turn runs depends on it) or enforcing (any outcome but ok runs the session at its version's no-rating level). A session the router does not route is not rated and not counted."),
		metric.WithUnit("{rating}"),
	)
	if err != nil {
		return nil, fmt.Errorf("sessionactor: construct model_router_ratings_total counter: %w", err)
	}
	for _, mode := range ratedModes {
		for _, outcome := range modelrouter.RatingOutcomes() {
			ratings.Add(context.Background(), 0, routerRating{outcome, mode}.attributes())
		}
	}
	return ratings, nil
}

// routerRating is one decided session's rating as it is counted. The zero
// value is none: the write that would have decided the session decided
// nothing.
type routerRating struct {
	outcome modelrouter.RatingOutcome
	mode    modelrouter.Mode
}

// ratingOf is what row's session, decided for reason, counts as.
func ratingOf(row sqlcgen.SessionRouting, reason modelrouter.Reason) routerRating {
	outcome, rated := modelrouter.OutcomeOf(reason)
	if !rated {
		return routerRating{}
	}
	return routerRating{outcome: outcome, mode: modelrouter.Mode(row.Mode)}
}

func (r routerRating) attributes() metric.MeasurementOption {
	return metric.WithAttributes(
		attribute.String("outcome", string(r.outcome)),
		attribute.String("mode", string(r.mode)),
	)
}

// countRouterRating counts r, whose decision has committed.
func (a *Actor) countRouterRating(ctx context.Context, r routerRating) {
	if r == (routerRating{}) || a.opsMetrics.routerRatings == nil {
		return
	}
	a.opsMetrics.routerRatings.Add(ctx, 1, r.attributes())
}
