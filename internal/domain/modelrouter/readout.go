package modelrouter

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"slices"
)

// RaterKey is what makes two stated distributions comparable (technical
// plan §50.6): the rater's model, the SHA-256 of its instruction and how
// many characters of the first prompt it was shown. Two versions with the
// same key asked the same question of the same model about the same text,
// so one's answers may be read under the other's calibration, thresholds
// and levels; two with different keys may not.
type RaterKey struct {
	Model             string
	InstructionSHA256 string
	MaxInputChars     int
}

// Key is r's RaterKey.
func (r Rater) Key() RaterKey {
	sum := sha256.Sum256([]byte(r.Instruction))
	return RaterKey{Model: r.Model, InstructionSHA256: hex.EncodeToString(sum[:]), MaxInputChars: r.MaxInputChars}
}

// NotComparable is why two raters' answers cannot be compared: an open
// list on the wire.
type NotComparable string

const (
	// NotComparableRaterModel means the two raters are different models.
	NotComparableRaterModel NotComparable = "rater_model"
	// NotComparableInstruction means the two raters were given different
	// instructions.
	NotComparableInstruction NotComparable = "instruction"
	// NotComparableInputCap means the two raters were shown a different
	// share of a long first prompt.
	NotComparableInputCap NotComparable = "input_cap"
)

// Compare returns why answers stated under k cannot be read under other,
// and false when they can.
func (k RaterKey) Compare(other RaterKey) (NotComparable, bool) {
	switch {
	case k.Model != other.Model:
		return NotComparableRaterModel, true
	case k.InstructionSHA256 != other.InstructionSHA256:
		return NotComparableInstruction, true
	case k.MaxInputChars != other.MaxInputChars:
		return NotComparableInputCap, true
	}
	return "", false
}

// LabelledRating is one labelled session as the suggested factors read
// it: the rater that rated it, the distribution it stated, as stored and
// unchecked, and the level an administrator labelled it with.
type LabelledRating struct {
	Rater RaterKey
	Raw   map[Level]float64
	Label Level
}

// LevelSuggestion is one level's suggested factor, and how many of the
// counted sessions were labelled at that level.
type LevelSuggestion struct {
	Factor float64
	Labels int
}

// Suggestion is the calibration SuggestFactors suggests: Labels is how
// many labelled sessions it counted, Levels each level's factor and label
// count, nil when it counted none.
type Suggestion struct {
	Labels int
	Levels map[Level]LevelSuggestion
}

// Factors is s as a version's calibration, nil when s counted no label.
func (s Suggestion) Factors() map[Level]float64 {
	if s.Levels == nil {
		return nil
	}
	out := make(map[Level]float64, len(levels))
	for _, l := range levels {
		out[l] = s.Levels[l].Factor
	}
	return out
}

// SuggestFactors suggests calibration factors from the labelled sessions
// rated by rater (§50.6, A11). Of labelled, it counts the sessions whose
// rater is rater, whose stated distribution Stated accepts and whose label
// is a level: each level's factor is the share of those sessions labelled
// at that level over the mean of the level's stated, renormalised,
// probability across them. A calibration multiplies a stated probability
// by its factor, so the factors are read from the stated distributions,
// never from a version's calibrated ones, and a session rated by another
// rater, which was asked something else, is not counted.
//
// A level no counted session is labelled at keeps the factor 1, with 0
// labels, so a suggestion is always a calibration a version may save; a
// factor is at most MaxCalibrationFactor, which a labelled level the rater
// never gives any probability to also takes. With nothing counted the
// suggestion is empty: no factor, 0 labels. Fewer labels are never
// refused: the label count is shown beside the factors (about 80 is a
// useful start).
func SuggestFactors(rater RaterKey, labelled []LabelledRating) Suggestion {
	labels := make(map[Level]int, len(levels))
	stated := make(map[Level]float64, len(levels))
	n := 0
	for _, lr := range labelled {
		if lr.Rater != rater || !slices.Contains(levels, lr.Label) {
			continue
		}
		dist, ok := Stated(lr.Raw)
		if !ok {
			continue
		}
		n++
		labels[lr.Label]++
		for _, l := range levels {
			stated[l] += dist[l]
		}
	}
	if n == 0 {
		return Suggestion{}
	}
	out := Suggestion{Labels: n, Levels: make(map[Level]LevelSuggestion, len(levels))}
	for _, l := range levels {
		factor := 1.0
		if labels[l] > 0 {
			share, mean := float64(labels[l])/float64(n), stated[l]/float64(n)
			factor = MaxCalibrationFactor
			if mean > 0 {
				factor = math.Min(share/mean, MaxCalibrationFactor)
			}
		}
		out.Levels[l] = LevelSuggestion{Factor: factor, Labels: labels[l]}
	}
	return out
}

// Pick is a decision's pick as the readout counts it: a model, its effort
// ("" for the runtime's default level) and where it came from.
type Pick struct {
	Model  string
	Effort string
	Source Source
}

// ReplaySession is one decided session as a replay reads it: its recorded
// reason, the distribution its rater stated (nil when none), and the level
// and pick it was decided with.
type ReplaySession struct {
	Reason Reason
	Raw    map[Level]float64
	Level  Level
	Pick   Pick
}

// routedReasons are the reasons of a routed session's decision (§50.4).
var routedReasons = []Reason{ReasonRated, ReasonRatingLate, ReasonRatingFailed, ReasonRatingInvalid, ReasonUncalibrated}

// IsRouted reports whether r is the reason of a routed session's
// decision, rather than of a session the router did not route.
func IsRouted(r Reason) bool { return slices.Contains(routedReasons, r) }

// ReplayOutcome is what a replay found: how many routed sessions it
// decided again, by level and by pick, and how many of them it decided at
// another level, or with another model or effort, than they were.
type ReplayOutcome struct {
	Sessions     int
	Levels       map[Level]int
	Picks        map[Pick]int
	LevelDiffers int
	PickDiffers  int
}

// Replay decides again, under to, the routed sessions decided under from
// (§50.6, A14): each session's rating as it was when it was decided (late
// and failed again, otherwise the distribution its rater stated), with
// candidates, what can be picked now, and the model a turn would run now
// without the router. A session the router did not route is skipped. It
// replays nothing, and returns why with true, when from and to's raters
// differ (RaterKey.Compare): an answer to one question is not an answer to
// another.
func Replay(from, to Parameters, sessions []ReplaySession, candidates map[string]Candidate, defaultModel string) (ReplayOutcome, NotComparable, bool) {
	if why, differ := from.Rater.Key().Compare(to.Rater.Key()); differ {
		return ReplayOutcome{}, why, true
	}
	out := ReplayOutcome{Levels: make(map[Level]int, len(levels)), Picks: map[Pick]int{}}
	for _, s := range sessions {
		if !IsRouted(s.Reason) {
			continue
		}
		rating := Rating{Status: RatingAnswered, Raw: s.Raw}
		switch s.Reason {
		case ReasonRatingLate:
			rating = Rating{Status: RatingLate}
		case ReasonRatingFailed:
			rating = Rating{Status: RatingFailed}
		}
		d := Decide(DecideInput{Params: to, Rating: rating, Candidates: candidates, Default: defaultModel})
		pick := Pick{Model: d.PickModel, Effort: d.PickEffort, Source: d.Source}
		out.Sessions++
		out.Levels[d.Level]++
		out.Picks[pick]++
		if d.Level != s.Level {
			out.LevelDiffers++
		}
		if pick.Model != s.Pick.Model || pick.Effort != s.Pick.Effort {
			out.PickDiffers++
		}
	}
	return out, "", false
}

// ReadoutSession is one session the router considered under a version, as
// the readout counts it: no prompt, no answer text. Reason is "" while its
// rating is in flight; Answer how its call ended ("" while none ended);
// Late whether an answer came after the decision's deadline; LatencyMS and
// CostUSD the call's, nil when not recorded (a cost the port could not
// price); Level, Pick and Label the decision's level and pick and an
// administrator's label ("" for none).
type ReadoutSession struct {
	Reason    Reason
	Answer    RatingStatus
	Late      bool
	LatencyMS *int64
	CostUSD   *float64
	Level     Level
	Pick      Pick
	Label     Level
}

// LabelCell is one cell of the labels-against-levels table: the level a
// session was decided at and the level it was labelled with.
type LabelCell struct {
	Level Level
	Label Level
}

// Summary is what the readout counts of one version's sessions (§50.6,
// A14).
type Summary struct {
	// Sessions is every session considered; Undecided those whose rating
	// is in flight.
	Sessions  int
	Undecided int
	// ByReason counts the decided sessions by reason.
	ByReason map[Reason]int
	// RatedByLevel counts the sessions a usable rating decided, by level.
	RatedByLevel map[Level]int
	// Answered and Failed count the rating calls by how they ended;
	// AnsweredLate the answers that came after the decision's deadline,
	// recorded and never applied (a call that failed after it is a
	// failure, never an answer).
	Answered, Failed, AnsweredLate int
	// CostUSD is the priced calls' total, UnpricedCalls the calls that
	// ended with no price.
	CostUSD       float64
	UnpricedCalls int
	// LatencyMedianMS and LatencyP95MS are the ended calls' latencies'
	// median and 95th percentile, by nearest rank; nil with no call ended.
	LatencyMedianMS, LatencyP95MS *int64
	// Picks counts the routed sessions' picks.
	Picks map[Pick]int
	// Labelled counts the labelled sessions, LabelByLevel each one's
	// decided level against its label (a session with no decided level
	// is counted in Labelled alone).
	Labelled     int
	LabelByLevel map[LabelCell]int
}

// Summarize counts sessions into a Summary.
func Summarize(sessions []ReadoutSession) Summary {
	out := Summary{
		ByReason:     map[Reason]int{},
		RatedByLevel: map[Level]int{},
		Picks:        map[Pick]int{},
		LabelByLevel: map[LabelCell]int{},
	}
	var latencies []int64
	for _, s := range sessions {
		out.Sessions++
		if s.Reason == "" {
			out.Undecided++
		} else {
			out.ByReason[s.Reason]++
		}
		if s.Reason == ReasonRated {
			out.RatedByLevel[s.Level]++
		}
		if IsRouted(s.Reason) {
			out.Picks[s.Pick]++
		}
		switch s.Answer {
		case RatingAnswered:
			out.Answered++
			if s.Late {
				out.AnsweredLate++
			}
		case RatingFailed:
			out.Failed++
		}
		if s.Answer != "" {
			if s.CostUSD != nil {
				out.CostUSD += *s.CostUSD
			} else {
				out.UnpricedCalls++
			}
			if s.LatencyMS != nil {
				latencies = append(latencies, *s.LatencyMS)
			}
		}
		if s.Label != "" {
			out.Labelled++
			if s.Level != "" {
				out.LabelByLevel[LabelCell{Level: s.Level, Label: s.Label}]++
			}
		}
	}
	out.LatencyMedianMS = nearestRank(latencies, 0.5)
	out.LatencyP95MS = nearestRank(latencies, 0.95)
	return out
}

// nearestRank is the q quantile of values by nearest rank (the smallest
// value at or above which a share q of them lie), nil for none.
func nearestRank(values []int64, q float64) *int64 {
	if len(values) == 0 {
		return nil
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	rank := max(int(math.Ceil(q*float64(len(sorted)))), 1)
	v := sorted[rank-1]
	return &v
}
