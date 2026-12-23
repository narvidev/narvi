package modelrouter_test

import (
	"maps"
	"math"
	"testing"

	"github.com/narvidev/narvi/internal/domain/modelrouter"
)

// raterKey is validParameters' rater's key.
func raterKey() modelrouter.RaterKey { return validParameters().Rater.Key() }

func TestRaterKey_Compare(t *testing.T) {
	base := validParameters().Rater
	for _, tc := range []struct {
		name string
		edit func(*modelrouter.Rater)
		want modelrouter.NotComparable // "" for comparable
	}{
		{"the same rater", func(*modelrouter.Rater) {}, ""},
		{"another model", func(r *modelrouter.Rater) { r.Model = "anthropic/rater-large" }, modelrouter.NotComparableRaterModel},
		{"another instruction", func(r *modelrouter.Rater) { r.Instruction += " Be brief." }, modelrouter.NotComparableInstruction},
		{"another input cap", func(r *modelrouter.Rater) { r.MaxInputChars = 4000 }, modelrouter.NotComparableInputCap},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := base
			tc.edit(&other)
			got, differ := base.Key().Compare(other.Key())
			if got != tc.want || differ != (tc.want != "") {
				t.Fatalf("Compare = %q, %v; want %q, %v", got, differ, tc.want, tc.want != "")
			}
		})
	}
}

// near reports whether a and b agree to 1e-9.
func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestSuggestFactors(t *testing.T) {
	k := raterKey()
	otherInstruction := validParameters().Rater
	otherInstruction.Instruction = "Another instruction."
	otherModel := validParameters().Rater
	otherModel.Model = "anthropic/rater-large"
	otherCap := validParameters().Rater
	otherCap.MaxInputChars = 1000
	// four labelled sessions: XS once, M twice, L once. The mean stated
	// probabilities are XS 0.2, S 0.3, M 0.3, L 0.15, XL 0.05.
	four := []modelrouter.LabelledRating{
		{Rater: k, Raw: dist(0.6, 0.4, 0, 0, 0), Label: "XS"},
		{Rater: k, Raw: dist(0.2, 0.6, 0.2, 0, 0), Label: "M"},
		{Rater: k, Raw: dist(0, 0.2, 0.6, 0.2, 0), Label: "M"},
		{Rater: k, Raw: dist(0, 0, 0.4, 0.4, 0.2), Label: "L"},
	}
	type level struct {
		factor float64
		labels int
	}
	fourWant := map[modelrouter.Level]level{
		"XS": {0.25 / 0.2, 1}, "S": {1, 0}, "M": {0.5 / 0.3, 2}, "L": {0.25 / 0.15, 1}, "XL": {1, 0},
	}
	for _, tc := range []struct {
		name     string
		labelled []modelrouter.LabelledRating
		labels   int
		want     map[modelrouter.Level]level // nil: no suggestion
	}{
		{name: "the labelled share over the mean stated probability; an unlabelled level keeps 1 with no label",
			labelled: four, labels: 4, want: fourWant},
		{name: "sessions another rater rated are not counted",
			labelled: append(append([]modelrouter.LabelledRating{}, four...),
				modelrouter.LabelledRating{Rater: otherInstruction.Key(), Raw: dist(0, 0, 0, 0, 1), Label: "XS"},
				modelrouter.LabelledRating{Rater: otherModel.Key(), Raw: dist(1, 0, 0, 0, 0), Label: "XL"},
				modelrouter.LabelledRating{Rater: otherCap.Key(), Raw: dist(1, 0, 0, 0, 0), Label: "XL"}),
			labels: 4, want: fourWant},
		{name: "a stated answer Rate refuses, or a label that is no level, is not counted",
			labelled: append(append([]modelrouter.LabelledRating{}, four...),
				modelrouter.LabelledRating{Rater: k, Raw: map[modelrouter.Level]float64{"XS": 1}, Label: "XS"},
				modelrouter.LabelledRating{Rater: k, Raw: dist(0.5, 0.5, 0.5, 0, 0), Label: "XS"},
				modelrouter.LabelledRating{Rater: k, Raw: dist(1, 0, 0, 0, 0), Label: "XXL"}),
			labels: 4, want: fourWant},
		{name: "a stated distribution is renormalised before it is averaged",
			labelled: []modelrouter.LabelledRating{{Rater: k, Raw: dist(0.51, 0.51, 0, 0, 0), Label: "XS"}},
			labels:   1, want: map[modelrouter.Level]level{"XS": {2, 1}, "S": {1, 0}, "M": {1, 0}, "L": {1, 0}, "XL": {1, 0}}},
		{name: "a factor is at most the bound, a level never stated taking it too",
			labelled: []modelrouter.LabelledRating{
				{Rater: k, Raw: dist(0.999, 0.001, 0, 0, 0), Label: "S"},
				{Rater: k, Raw: dist(1, 0, 0, 0, 0), Label: "M"},
			},
			labels: 2, want: map[modelrouter.Level]level{"XS": {1, 0}, "S": {100, 1}, "M": {100, 1}, "L": {1, 0}, "XL": {1, 0}}},
		{name: "no labels: no suggestion", labelled: nil, labels: 0, want: nil},
		{name: "only another rater's labels: no suggestion",
			labelled: []modelrouter.LabelledRating{{Rater: otherInstruction.Key(), Raw: dist(1, 0, 0, 0, 0), Label: "XS"}},
			labels:   0, want: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := modelrouter.SuggestFactors(k, tc.labelled)
			if got.Labels != tc.labels {
				t.Fatalf("Labels = %d, want %d", got.Labels, tc.labels)
			}
			if tc.want == nil {
				if got.Levels != nil || got.Factors() != nil {
					t.Fatalf("Levels = %v, Factors = %v; want none", got.Levels, got.Factors())
				}
				return
			}
			factors := got.Factors()
			for l, w := range tc.want {
				g := got.Levels[l]
				if !near(g.Factor, w.factor) || g.Labels != w.labels || !near(factors[l], w.factor) {
					t.Fatalf("level %s: factor %v (%v as a calibration), %d labels; want %v, %d", l, g.Factor, factors[l], g.Labels, w.factor, w.labels)
				}
			}
			if len(got.Levels) != 5 || len(factors) != 5 {
				t.Fatalf("Levels %v, Factors %v; want every level", got.Levels, factors)
			}
		})
	}
}

func TestReplay(t *testing.T) {
	ok := modelrouter.Candidate{Eligible: true, Efforts: served, DefaultEffort: "medium"}
	candidates := map[string]modelrouter.Candidate{"openai/small": ok, "anthropic/fallback": ok, "anthropic/large": ok}
	const def = "anthropic/default"
	from := rateParams()
	// to runs XS at medium and takes M, unmapped, without a usable rating.
	to := rateParams()
	to.NoRatingLevel = modelrouter.LevelM
	xs := to.Levels[modelrouter.LevelXS]
	xs.Effort = "medium"
	to.Levels[modelrouter.LevelXS] = xs

	xsPick := modelrouter.Pick{Model: "openai/small", Effort: "low", Source: modelrouter.SourceLevel}
	lPick := modelrouter.Pick{Model: "anthropic/large", Effort: "high", Source: modelrouter.SourceLevel}
	sessions := []modelrouter.ReplaySession{
		{Reason: modelrouter.ReasonRated, Raw: dist(1, 0, 0, 0, 0), Level: "XS", Pick: xsPick},
		// a late session whose answer came after its decision: replayed
		// late, as it was decided, never as the XS it stated.
		{Reason: modelrouter.ReasonRatingLate, Raw: dist(1, 0, 0, 0, 0), Level: "L", Pick: lPick},
		{Reason: modelrouter.ReasonRatingFailed, Level: "L", Pick: lPick},
		{Reason: modelrouter.ReasonRatingInvalid, Raw: dist(0.5, 0.5, 0.5, 0, 0), Level: "L", Pick: lPick},
		// not routed: skipped.
		{Reason: modelrouter.ReasonReview},
		{Reason: modelrouter.ReasonNoParameters},
	}
	defPick := modelrouter.Pick{Model: def, Source: modelrouter.SourceDefault}

	t.Run("the same rater: every routed session decided again", func(t *testing.T) {
		got, why, differ := modelrouter.Replay(from, to, sessions, candidates, def)
		if differ {
			t.Fatalf("Replay refused: %q", why)
		}
		want := modelrouter.ReplayOutcome{
			Sessions:     4,
			Levels:       map[modelrouter.Level]int{"XS": 1, "M": 3},
			Picks:        map[modelrouter.Pick]int{{Model: "openai/small", Effort: "medium", Source: modelrouter.SourceLevel}: 1, defPick: 3},
			LevelDiffers: 3,
			PickDiffers:  4,
		}
		if got.Sessions != want.Sessions || got.LevelDiffers != want.LevelDiffers || got.PickDiffers != want.PickDiffers ||
			!maps.Equal(got.Levels, want.Levels) || !maps.Equal(got.Picks, want.Picks) {
			t.Fatalf("Replay = %+v, want %+v", got, want)
		}
	})
	t.Run("a version replayed over its own sessions differs nowhere", func(t *testing.T) {
		got, _, differ := modelrouter.Replay(from, from, sessions[:1], candidates, def)
		if differ || got.Sessions != 1 || got.LevelDiffers != 0 || got.PickDiffers != 0 {
			t.Fatalf("Replay = %+v, %v; want one session, no difference", got, differ)
		}
	})
	for _, tc := range []struct {
		name string
		edit func(*modelrouter.Rater)
		want modelrouter.NotComparable
	}{
		{"another rater model is not comparable", func(r *modelrouter.Rater) { r.Model = "anthropic/rater-large" }, modelrouter.NotComparableRaterModel},
		{"another instruction is not comparable", func(r *modelrouter.Rater) { r.Instruction = "Rate it." }, modelrouter.NotComparableInstruction},
		{"another input cap is not comparable", func(r *modelrouter.Rater) { r.MaxInputChars = 100 }, modelrouter.NotComparableInputCap},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := to
			tc.edit(&other.Rater)
			got, why, differ := modelrouter.Replay(from, other, sessions, candidates, def)
			if !differ || why != tc.want || got.Sessions != 0 || got.Levels != nil {
				t.Fatalf("Replay = %+v, %q, %v; want nothing replayed, %q", got, why, differ, tc.want)
			}
		})
	}
}

func TestSummarize(t *testing.T) {
	ms := func(v int64) *int64 { return &v }
	usd := func(v float64) *float64 { return &v }
	xsPick := modelrouter.Pick{Model: "openai/small", Effort: "low", Source: modelrouter.SourceLevel}
	defPick := modelrouter.Pick{Model: "anthropic/default", Source: modelrouter.SourceDefault}
	sessions := []modelrouter.ReadoutSession{
		{Reason: modelrouter.ReasonRated, Answer: modelrouter.RatingAnswered, LatencyMS: ms(100), CostUSD: usd(0.001), Level: "XS", Pick: xsPick, Label: "S"},
		{Reason: modelrouter.ReasonRated, Answer: modelrouter.RatingAnswered, LatencyMS: ms(300), CostUSD: usd(0.002), Level: "XS", Pick: xsPick, Label: "XS"},
		{Reason: modelrouter.ReasonUncalibrated, Answer: modelrouter.RatingAnswered, LatencyMS: ms(200), Level: "L", Pick: defPick, Label: "S"},
		{Reason: modelrouter.ReasonRatingLate, Answer: modelrouter.RatingAnswered, Late: true, LatencyMS: ms(900), CostUSD: usd(0.004), Level: "L", Pick: defPick},
		{Reason: modelrouter.ReasonRatingLate, Level: "L", Pick: defPick},
		{Reason: modelrouter.ReasonRatingFailed, Answer: modelrouter.RatingFailed, LatencyMS: ms(50), Level: "L", Pick: defPick},
		{Reason: modelrouter.ReasonRatingInvalid, Answer: modelrouter.RatingAnswered, LatencyMS: ms(400), CostUSD: usd(0.003), Level: "L", Pick: defPick},
		{Reason: modelrouter.ReasonExplicitChoice},
		{}, // in flight
	}
	got := modelrouter.Summarize(sessions)
	if got.Sessions != 9 || got.Undecided != 1 {
		t.Fatalf("Sessions %d, Undecided %d; want 9, 1", got.Sessions, got.Undecided)
	}
	wantReasons := map[modelrouter.Reason]int{"rated": 2, "uncalibrated": 1, "rating_late": 2, "rating_failed": 1, "rating_invalid": 1, "explicit_choice": 1}
	if !maps.Equal(got.ByReason, wantReasons) {
		t.Fatalf("ByReason = %v, want %v", got.ByReason, wantReasons)
	}
	if !maps.Equal(got.RatedByLevel, map[modelrouter.Level]int{"XS": 2}) {
		t.Fatalf("RatedByLevel = %v, want XS: 2 (only a usable rating counts)", got.RatedByLevel)
	}
	if got.Answered != 5 || got.Failed != 1 || got.AnsweredLate != 1 {
		t.Fatalf("Answered %d, Failed %d, AnsweredLate %d; want 5, 1, 1", got.Answered, got.Failed, got.AnsweredLate)
	}
	if !near(got.CostUSD, 0.010) || got.UnpricedCalls != 2 {
		t.Fatalf("CostUSD %v, UnpricedCalls %d; want 0.010, 2", got.CostUSD, got.UnpricedCalls)
	}
	// latencies 50, 100, 200, 300, 400, 900: the median by nearest rank is
	// the third, the 95th percentile the sixth.
	if got.LatencyMedianMS == nil || *got.LatencyMedianMS != 200 || got.LatencyP95MS == nil || *got.LatencyP95MS != 900 {
		t.Fatalf("latency median %v, p95 %v; want 200, 900", got.LatencyMedianMS, got.LatencyP95MS)
	}
	if !maps.Equal(got.Picks, map[modelrouter.Pick]int{xsPick: 2, defPick: 5}) {
		t.Fatalf("Picks = %v, want the routed sessions' picks", got.Picks)
	}
	wantCells := map[modelrouter.LabelCell]int{{Level: "XS", Label: "S"}: 1, {Level: "XS", Label: "XS"}: 1, {Level: "L", Label: "S"}: 1}
	if got.Labelled != 3 || !maps.Equal(got.LabelByLevel, wantCells) {
		t.Fatalf("Labelled %d, LabelByLevel %v; want 3, %v", got.Labelled, got.LabelByLevel, wantCells)
	}

	empty := modelrouter.Summarize(nil)
	if empty.Sessions != 0 || empty.LatencyMedianMS != nil || empty.LatencyP95MS != nil {
		t.Fatalf("Summarize(nil) = %+v, want nothing counted and no latency", empty)
	}

	// A call that failed after the decision's deadline (the rating timed
	// out long after the grace) is a failure, never a late answer.
	failedLate := modelrouter.Summarize([]modelrouter.ReadoutSession{
		{Reason: modelrouter.ReasonRatingLate, Answer: modelrouter.RatingFailed, Late: true, LatencyMS: ms(10000), Level: "L", Pick: defPick},
		{Reason: modelrouter.ReasonRated, Answer: modelrouter.RatingAnswered, LatencyMS: ms(100), Level: "XS", Pick: xsPick},
	})
	if failedLate.Answered != 1 || failedLate.Failed != 1 || failedLate.AnsweredLate != 0 {
		t.Fatalf("a late failure: Answered %d, Failed %d, AnsweredLate %d; want 1, 1, 0", failedLate.Answered, failedLate.Failed, failedLate.AnsweredLate)
	}

	// latencies 1 to 20 ms: the median by nearest rank is the tenth, the
	// 95th percentile the nineteenth, where the 90th would be the
	// eighteenth.
	twenty := make([]modelrouter.ReadoutSession, 0, 20)
	for i := int64(1); i <= 20; i++ {
		twenty = append(twenty, modelrouter.ReadoutSession{Reason: modelrouter.ReasonRated, Answer: modelrouter.RatingAnswered, LatencyMS: ms(i), Level: "XS", Pick: xsPick})
	}
	ranked := modelrouter.Summarize(twenty)
	if ranked.LatencyMedianMS == nil || *ranked.LatencyMedianMS != 10 || ranked.LatencyP95MS == nil || *ranked.LatencyP95MS != 19 {
		t.Fatalf("20 latencies: median %v, p95 %v; want 10, 19", ranked.LatencyMedianMS, ranked.LatencyP95MS)
	}
}
