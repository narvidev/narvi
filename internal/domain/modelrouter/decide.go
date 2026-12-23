package modelrouter

import (
	"math"
	"slices"
)

// Reason is why a session was routed as it was, or not routed (technical
// plan §50.3, §50.4): session_routing.reason. An open list on the wire.
type Reason string

// The reasons a session is not routed (§50.3), in the order Exclusion
// tries them.
const (
	// ReasonReview means the session's first turn is a review attempt; the
	// review's own triage sizes it (§26.3).
	ReasonReview Reason = "review"
	// ReasonChildSession means a session another session started; a choice
	// never passes to a child (§45.1).
	ReasonChildSession Reason = "child_session"
	// ReasonExplicitChoice means the first turn names a model or an effort.
	ReasonExplicitChoice Reason = "explicit_choice"
	// ReasonRuntimeNotRouted means the session runs on another runtime than pi.
	ReasonRuntimeNotRouted Reason = "runtime_not_routed"
	// ReasonNoParameters means no version of the parameters is active.
	ReasonNoParameters Reason = "no_parameters"
	// ReasonPersonalCredential means the model the session would run resolves a
	// person's own credential; the router never moves spend onto it. Tried
	// last, so a session no version could route reads no credential.
	ReasonPersonalCredential Reason = "personal_credential"
)

// The reasons of a routed session's decision (§50.4).
const (
	// ReasonRated means a usable rating decided the level.
	ReasonRated Reason = "rated"
	// ReasonRatingLate means no answer by the decision's deadline.
	ReasonRatingLate Reason = "rating_late"
	// ReasonRatingFailed means the call failed.
	ReasonRatingFailed Reason = "rating_failed"
	// ReasonRatingInvalid means the answer was not a distribution.
	ReasonRatingInvalid Reason = "rating_invalid"
	// ReasonUncalibrated means the version has no calibration factors.
	ReasonUncalibrated Reason = "uncalibrated"
)

// reasons is every Reason, the sessions not routed first, in the order
// the wire lists them.
var reasons = []Reason{
	ReasonReview, ReasonChildSession, ReasonExplicitChoice, ReasonRuntimeNotRouted, ReasonNoParameters, ReasonPersonalCredential,
	ReasonRated, ReasonRatingLate, ReasonRatingFailed, ReasonRatingInvalid, ReasonUncalibrated,
}

// Reasons returns every Reason, in the order the wire lists them.
func Reasons() []Reason { return slices.Clone(reasons) }

// Source is where a routed session's pick came from (§50.5).
type Source string

const (
	// SourceLevel means the level's own model.
	SourceLevel Source = "level"
	// SourceFallback means the level's fallback, its model not pickable.
	SourceFallback Source = "fallback"
	// SourceDefault means the model the turn would have run without the router.
	SourceDefault Source = "default"
)

// DefaultCause is why a pick fell to the default model.
type DefaultCause string

const (
	// CauseLevelUnmapped means the version maps no model to the level.
	CauseLevelUnmapped DefaultCause = "level_unmapped"
	// CauseNotEligible means neither the level's model nor its fallback could
	// be picked.
	CauseNotEligible DefaultCause = "not_eligible"
)

// TurnReason is what a dispatched turn's router record says of it
// (§50.6): turns.router_reason. An open list on the wire.
type TurnReason string

const (
	// TurnSessionPick means the turn names neither model nor effort and follows
	// its session's pick.
	TurnSessionPick TurnReason = "session_pick"
	// TurnExplicitChoice means the turn names a model or an effort, and runs it.
	TurnExplicitChoice TurnReason = "explicit_choice"
	// TurnSessionNotRouted means the turn's session was not routed, or was
	// never considered.
	TurnSessionNotRouted TurnReason = "session_not_routed"
	// TurnDecidedInShadow means the trigger reads enforcing, but the turn's
	// session was considered while it did not (in shadow, or before it last
	// turned to enforcing), so the turn names neither model nor effort and
	// runs what it would have run without the router (A8).
	TurnDecidedInShadow TurnReason = "decided_in_shadow"
	// TurnPersonalCredential means the trigger enforces the turn's session,
	// but its pick's provider resolves a person's own credential when the
	// turn is sent (a key added after the decision): the turn names neither
	// model nor effort and runs what it would have run without the router,
	// since the router never moves spend onto a person's account (S9,
	// checked at every turn).
	TurnPersonalCredential TurnReason = "personal_credential"
)

// SessionFacts is what Exclusion reads of a session and its first turn.
type SessionFacts struct {
	FirstTurnIsReviewAttempt    bool
	Child                       bool
	FirstTurnNamesModelOrEffort bool
	OnPi                        bool
	DefaultIsPersonal           bool
	HasParameters               bool
}

// Exclusion returns why a session is not routed, and true, or false when
// it is routed (§50.3). The reasons are tried in a fixed order, so a
// session that is several of them records the first.
func Exclusion(f SessionFacts) (Reason, bool) {
	switch {
	case f.FirstTurnIsReviewAttempt:
		return ReasonReview, true
	case f.Child:
		return ReasonChildSession, true
	case f.FirstTurnNamesModelOrEffort:
		return ReasonExplicitChoice, true
	case !f.OnPi:
		return ReasonRuntimeNotRouted, true
	case !f.HasParameters:
		return ReasonNoParameters, true
	case f.DefaultIsPersonal:
		return ReasonPersonalCredential, true
	}
	return "", false
}

// RatingStatus is how a rating call ended.
type RatingStatus string

const (
	// RatingAnswered means the call returned a body, Raw its numbers.
	RatingAnswered RatingStatus = "answered"
	// RatingFailed means the call failed.
	RatingFailed RatingStatus = "failed"
	// RatingLate means no answer by the decision's deadline.
	RatingLate RatingStatus = "late"
)

// Rating is a rating call's outcome as the decision reads it.
type Rating struct {
	Status RatingStatus
	// Raw is the distribution the rater stated, one number per level, as
	// it stated them: unchecked.
	Raw map[Level]float64
}

// rawSumTolerance is how far the stated distribution's sum may stray from
// 1 before it is refused rather than renormalised: a sum from 0.98 to 1.02
// inclusive is accepted. rawSumSlack absorbs the rounding of the float sum,
// so a sum stated as exactly 0.98 or 1.02 is not refused for it.
const (
	rawSumTolerance = 0.02
	rawSumSlack     = 1e-9
)

// Rate reads a rating into a level (§50.4): a failed or late rating, a
// distribution that is not one (a level missing, a value negative or not
// finite, a sum outside 0.98 to 1.02) and an
// uncalibrated version give p.NoRatingLevel with their reason; otherwise
// the distribution is renormalised, each level's probability multiplied
// by its calibration factor and renormalised again, and the upper-tail
// rule walks XS, S, M and L, stopping at the first level whose calibrated
// probability that the work is harder is at most that level's threshold,
// and at XL when none does. calibrated is nil unless the rating was
// usable.
func Rate(r Rating, p Parameters) (level Level, calibrated map[Level]float64, reason Reason) {
	switch r.Status {
	case RatingFailed:
		return p.NoRatingLevel, nil, ReasonRatingFailed
	case RatingLate:
		return p.NoRatingLevel, nil, ReasonRatingLate
	}
	stated, ok := Stated(r.Raw)
	if !ok {
		return p.NoRatingLevel, nil, ReasonRatingInvalid
	}
	if p.Calibration == nil {
		return p.NoRatingLevel, nil, ReasonUncalibrated
	}
	calibrated = make(map[Level]float64, len(levels))
	total := 0.0
	for _, l := range levels {
		calibrated[l] = stated[l] * p.Calibration[l]
		total += calibrated[l]
	}
	if total <= 0 {
		return p.NoRatingLevel, nil, ReasonRatingInvalid
	}
	for _, l := range levels {
		calibrated[l] /= total
	}
	for i, l := range levels[:len(levels)-1] {
		harder := 0.0
		for _, h := range levels[i+1:] {
			harder += calibrated[h]
		}
		if harder <= p.Thresholds[l] {
			return l, calibrated, ReasonRated
		}
	}
	return LevelXL, calibrated, ReasonRated
}

// Stated is raw read as a distribution (§50.4): one number per level and
// no other key, none negative or not finite, summing from 0.98 to 1.02,
// returned renormalised to sum to 1, and true; nil and false otherwise.
// Rate reads a rating through it, and so do the readout's suggested
// factors, so a stated answer Rate refuses is never counted.
func Stated(raw map[Level]float64) (map[Level]float64, bool) {
	sum := 0.0
	for _, l := range levels {
		v, ok := raw[l]
		if !ok || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return nil, false
		}
		sum += v
	}
	if len(raw) != len(levels) || math.Abs(sum-1) > rawSumTolerance+rawSumSlack {
		return nil, false
	}
	out := make(map[Level]float64, len(levels))
	for _, l := range levels {
		out[l] = raw[l] / sum
	}
	return out, true
}

// Candidate is what the router knows of a model when it picks (§50.5):
// whether it may be picked for this session now (active and priced at the
// binary's pin, every arm of the runtime's model check with the session's
// credential resolution, its provider's credential not a person's own),
// the efforts it serves and its default one.
type Candidate struct {
	Eligible      bool
	Efforts       []string
	DefaultEffort string
}

// Decision is a routed session's decision (§50.4, §50.5).
type Decision struct {
	Reason     Reason
	Level      Level
	Calibrated map[Level]float64
	// PickModel is the model the session's turns naming none would run
	// on; PickEffort its effort, "" for the runtime's default level.
	PickModel  string
	PickEffort string
	Source     Source
	// Cause is why the pick fell to the default, "" otherwise.
	Cause DefaultCause
}

// DecideInput is what Decide reads: the active version, the rating, what
// is known now of every model the version names for the level and its
// fallback, and the model the session would run without the router.
type DecideInput struct {
	Params     Parameters
	Rating     Rating
	Candidates map[string]Candidate
	Default    string
}

// Decide is a routed session's decision (§50.4, §50.5, A7): the level Rate
// gives, then the level's model at its starting effort; when that model
// cannot be picked, or no longer serves that effort (S9: every arm of the
// runtime's check, the effort's included), the level's fallback, at that
// effort or at its own default when it does not serve it; and otherwise
// the default model at the runtime's default level. An unmapped level goes
// straight to the default. A session never ends with no model to run.
func Decide(in DecideInput) Decision {
	level, calibrated, reason := Rate(in.Rating, in.Params)
	d := Decision{Reason: reason, Level: level, Calibrated: calibrated}
	pick, mapped := in.Params.Levels[level]
	if !mapped {
		d.PickModel, d.Source, d.Cause = in.Default, SourceDefault, CauseLevelUnmapped
		return d
	}
	if c, ok := in.Candidates[pick.Model]; ok && c.Eligible && serves(c, pick.Effort) {
		d.PickModel, d.PickEffort, d.Source = pick.Model, pick.Effort, SourceLevel
		return d
	}
	if pick.Fallback != "" {
		if c, ok := in.Candidates[pick.Fallback]; ok && c.Eligible {
			d.PickModel, d.PickEffort, d.Source = pick.Fallback, effortFor(c, pick.Effort), SourceFallback
			return d
		}
	}
	d.PickModel, d.Source, d.Cause = in.Default, SourceDefault, CauseNotEligible
	return d
}

// serves reports whether c runs at effort; "" is the runtime's default
// level, which every model serves.
func serves(c Candidate, effort string) bool {
	return effort == "" || slices.Contains(c.Efforts, effort)
}

// effortFor is want when c serves it, c's default effort otherwise.
func effortFor(c Candidate, want string) string {
	if slices.Contains(c.Efforts, want) {
		return want
	}
	return c.DefaultEffort
}
