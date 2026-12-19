package modelrouter_test

import (
	"math"
	"testing"

	"github.com/narvidev/narvi/internal/domain/modelrouter"
)

func TestExclusion(t *testing.T) {
	routable := modelrouter.SessionFacts{OnPi: true, HasParameters: true}
	for _, tc := range []struct {
		name string
		edit func(*modelrouter.SessionFacts)
		want modelrouter.Reason // "" for routed
	}{
		{"routed", func(*modelrouter.SessionFacts) {}, ""},
		{"a review", func(f *modelrouter.SessionFacts) { f.FirstTurnIsReviewAttempt = true }, modelrouter.ReasonReview},
		{"a child", func(f *modelrouter.SessionFacts) { f.Child = true }, modelrouter.ReasonChildSession},
		{"an explicit choice", func(f *modelrouter.SessionFacts) { f.FirstTurnNamesModelOrEffort = true }, modelrouter.ReasonExplicitChoice},
		{"another runtime", func(f *modelrouter.SessionFacts) { f.OnPi = false }, modelrouter.ReasonRuntimeNotRouted},
		{"a personal credential", func(f *modelrouter.SessionFacts) { f.DefaultIsPersonal = true }, modelrouter.ReasonPersonalCredential},
		{"no parameters", func(f *modelrouter.SessionFacts) { f.HasParameters = false }, modelrouter.ReasonNoParameters},
		{"a review that also names a model reads review", func(f *modelrouter.SessionFacts) {
			f.FirstTurnIsReviewAttempt, f.FirstTurnNamesModelOrEffort = true, true
		}, modelrouter.ReasonReview},
		{"a child on another runtime reads child", func(f *modelrouter.SessionFacts) { f.Child, f.OnPi = true, false }, modelrouter.ReasonChildSession},
		{"an explicit choice with no parameters reads explicit", func(f *modelrouter.SessionFacts) {
			f.FirstTurnNamesModelOrEffort, f.HasParameters = true, false
		}, modelrouter.ReasonExplicitChoice},
		{"another runtime with a personal credential reads the runtime", func(f *modelrouter.SessionFacts) {
			f.OnPi, f.DefaultIsPersonal = false, true
		}, modelrouter.ReasonRuntimeNotRouted},
		{"no parameters with a personal credential reads no parameters", func(f *modelrouter.SessionFacts) {
			f.HasParameters, f.DefaultIsPersonal = false, true
		}, modelrouter.ReasonNoParameters},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := routable
			tc.edit(&f)
			got, excluded := modelrouter.Exclusion(f)
			if got != tc.want || excluded != (tc.want != "") {
				t.Fatalf("Exclusion = %q, %v; want %q, %v", got, excluded, tc.want, tc.want != "")
			}
		})
	}
}

// rateParams is identity calibration and the default thresholds.
func rateParams() modelrouter.Parameters {
	p := validParameters()
	p.Calibration = map[modelrouter.Level]float64{"XS": 1, "S": 1, "M": 1, "L": 1, "XL": 1}
	return p
}

func dist(xs, s, m, l, xl float64) map[modelrouter.Level]float64 {
	return map[modelrouter.Level]float64{"XS": xs, "S": s, "M": m, "L": l, "XL": xl}
}

func TestRate(t *testing.T) {
	answered := func(raw map[modelrouter.Level]float64) modelrouter.Rating {
		return modelrouter.Rating{Status: modelrouter.RatingAnswered, Raw: raw}
	}
	for _, tc := range []struct {
		name       string
		rating     modelrouter.Rating
		edit       func(*modelrouter.Parameters)
		want       modelrouter.Level
		wantReason modelrouter.Reason
	}{
		{name: "sure it is XS", rating: answered(dist(0.95, 0.05, 0, 0, 0)), want: "XS", wantReason: modelrouter.ReasonRated},
		{name: "a tail exactly at XS's threshold stops at XS", rating: answered(dist(0.9, 0.1, 0, 0, 0)), want: "XS", wantReason: modelrouter.ReasonRated},
		{name: "a tail above XS's threshold goes on to S", rating: answered(dist(0.85, 0.1, 0.05, 0, 0)), want: "S", wantReason: modelrouter.ReasonRated},
		{name: "L stops when the XL tail is small", rating: answered(dist(0, 0, 0, 0.8, 0.2)), want: "L", wantReason: modelrouter.ReasonRated},
		{name: "none stops: XL", rating: answered(dist(0, 0, 0, 0.5, 0.5)), want: "XL", wantReason: modelrouter.ReasonRated},
		{name: "calibration moves the level", rating: answered(dist(0.85, 0.15, 0, 0, 0)), edit: func(p *modelrouter.Parameters) { p.Calibration["XS"] = 2 },
			want: "XS", wantReason: modelrouter.ReasonRated},
		{name: "without that factor it is S", rating: answered(dist(0.85, 0.15, 0, 0, 0)), want: "S", wantReason: modelrouter.ReasonRated},
		{name: "a sum within the tolerance is renormalised", rating: answered(dist(0.915, 0.1, 0, 0, 0)), want: "XS", wantReason: modelrouter.ReasonRated},
		{name: "uncalibrated", rating: answered(dist(0.95, 0.05, 0, 0, 0)), edit: func(p *modelrouter.Parameters) { p.Calibration = nil },
			want: "L", wantReason: modelrouter.ReasonUncalibrated},
		{name: "failed", rating: modelrouter.Rating{Status: modelrouter.RatingFailed}, want: "L", wantReason: modelrouter.ReasonRatingFailed},
		{name: "late", rating: modelrouter.Rating{Status: modelrouter.RatingLate, Raw: dist(1, 0, 0, 0, 0)}, want: "L", wantReason: modelrouter.ReasonRatingLate},
		{name: "the no-rating level is a parameter", rating: modelrouter.Rating{Status: modelrouter.RatingFailed}, edit: func(p *modelrouter.Parameters) { p.NoRatingLevel = "M" },
			want: "M", wantReason: modelrouter.ReasonRatingFailed},
		{name: "a level missing", rating: answered(map[modelrouter.Level]float64{"XS": 0.5, "S": 0.5, "M": 0, "L": 0}), want: "L", wantReason: modelrouter.ReasonRatingInvalid},
		{name: "a level that does not exist", rating: answered(map[modelrouter.Level]float64{"XS": 0.5, "S": 0.5, "M": 0, "L": 0, "XL": 0, "XXL": 0}), want: "L", wantReason: modelrouter.ReasonRatingInvalid},
		{name: "a negative value", rating: answered(dist(1.1, -0.1, 0, 0, 0)), want: "L", wantReason: modelrouter.ReasonRatingInvalid},
		{name: "a value not finite", rating: answered(dist(math.NaN(), 0, 0, 0, 0)), want: "L", wantReason: modelrouter.ReasonRatingInvalid},
		{name: "a sum too far from 1", rating: answered(dist(0.9, 0.15, 0, 0, 0)), want: "L", wantReason: modelrouter.ReasonRatingInvalid},
		{name: "a sum of exactly 0.98 is accepted", rating: answered(dist(0.05, 0.15, 0.5, 0.25, 0.03)), want: "L", wantReason: modelrouter.ReasonRated},
		{name: "a single 0.98 is accepted", rating: answered(dist(0.98, 0, 0, 0, 0)), want: "XS", wantReason: modelrouter.ReasonRated},
		{name: "a sum of exactly 1.02 is accepted", rating: answered(dist(0.5, 0.52, 0, 0, 0)), want: "S", wantReason: modelrouter.ReasonRated},
		{name: "a sum just under 0.98 is refused", rating: answered(dist(0.9799, 0, 0, 0, 0)), want: "L", wantReason: modelrouter.ReasonRatingInvalid},
		{name: "a sum just over 1.02 is refused", rating: answered(dist(0.5, 0.5201, 0, 0, 0)), want: "L", wantReason: modelrouter.ReasonRatingInvalid},
		{name: "nothing stated", rating: answered(nil), want: "L", wantReason: modelrouter.ReasonRatingInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := rateParams()
			if tc.edit != nil {
				tc.edit(&p)
			}
			level, calibrated, reason := modelrouter.Rate(tc.rating, p)
			if level != tc.want || reason != tc.wantReason {
				t.Fatalf("Rate = %s, %s; want %s, %s", level, reason, tc.want, tc.wantReason)
			}
			if (reason == modelrouter.ReasonRated) != (calibrated != nil) {
				t.Fatalf("calibrated = %v for reason %s, want it exactly when the rating was usable", calibrated, reason)
			}
			if calibrated != nil {
				sum := 0.0
				for _, v := range calibrated {
					sum += v
				}
				if math.Abs(sum-1) > 1e-9 {
					t.Fatalf("calibrated sums to %v, want 1", sum)
				}
			}
		})
	}
}

func TestDecide(t *testing.T) {
	ok := modelrouter.Candidate{Eligible: true, Efforts: served, DefaultEffort: "medium"}
	notOK := modelrouter.Candidate{Eligible: false, Efforts: served, DefaultEffort: "medium"}
	narrow := modelrouter.Candidate{Eligible: true, Efforts: []string{"medium", "high"}, DefaultEffort: "high"}
	xs := modelrouter.Rating{Status: modelrouter.RatingAnswered, Raw: dist(1, 0, 0, 0, 0)}
	failed := modelrouter.Rating{Status: modelrouter.RatingFailed}
	const def = "anthropic/default"
	for _, tc := range []struct {
		name       string
		rating     modelrouter.Rating
		candidates map[string]modelrouter.Candidate
		edit       func(*modelrouter.Parameters)
		want       modelrouter.Decision
	}{
		{name: "the level's model", rating: xs,
			candidates: map[string]modelrouter.Candidate{"openai/small": ok, "anthropic/fallback": ok},
			want:       modelrouter.Decision{Reason: modelrouter.ReasonRated, Level: "XS", PickModel: "openai/small", PickEffort: "low", Source: modelrouter.SourceLevel}},
		{name: "a level's model that no longer serves the level's effort gives way to the fallback", rating: xs,
			candidates: map[string]modelrouter.Candidate{"openai/small": narrow, "anthropic/fallback": ok},
			want:       modelrouter.Decision{Reason: modelrouter.ReasonRated, Level: "XS", PickModel: "anthropic/fallback", PickEffort: "low", Source: modelrouter.SourceFallback}},
		{name: "and to the default when the fallback cannot be picked", rating: xs,
			candidates: map[string]modelrouter.Candidate{"openai/small": narrow, "anthropic/fallback": notOK},
			want:       modelrouter.Decision{Reason: modelrouter.ReasonRated, Level: "XS", PickModel: def, Source: modelrouter.SourceDefault, Cause: modelrouter.CauseNotEligible}},
		{name: "a level with no starting effort runs at the runtime's default level", rating: xs,
			edit: func(p *modelrouter.Parameters) {
				pick := p.Levels["XS"]
				pick.Effort = ""
				p.Levels["XS"] = pick
			},
			candidates: map[string]modelrouter.Candidate{"openai/small": narrow},
			want:       modelrouter.Decision{Reason: modelrouter.ReasonRated, Level: "XS", PickModel: "openai/small", Source: modelrouter.SourceLevel}},
		{name: "the fallback when the model cannot be picked", rating: xs,
			candidates: map[string]modelrouter.Candidate{"openai/small": notOK, "anthropic/fallback": ok},
			want:       modelrouter.Decision{Reason: modelrouter.ReasonRated, Level: "XS", PickModel: "anthropic/fallback", PickEffort: "low", Source: modelrouter.SourceFallback}},
		{name: "the fallback at its default effort", rating: xs,
			candidates: map[string]modelrouter.Candidate{"openai/small": notOK, "anthropic/fallback": narrow},
			want:       modelrouter.Decision{Reason: modelrouter.ReasonRated, Level: "XS", PickModel: "anthropic/fallback", PickEffort: "high", Source: modelrouter.SourceFallback}},
		{name: "a model nothing is known of is not picked", rating: xs,
			candidates: map[string]modelrouter.Candidate{"anthropic/fallback": ok},
			want:       modelrouter.Decision{Reason: modelrouter.ReasonRated, Level: "XS", PickModel: "anthropic/fallback", PickEffort: "low", Source: modelrouter.SourceFallback}},
		{name: "the default when neither can be picked", rating: xs,
			candidates: map[string]modelrouter.Candidate{"openai/small": notOK, "anthropic/fallback": notOK},
			want:       modelrouter.Decision{Reason: modelrouter.ReasonRated, Level: "XS", PickModel: def, Source: modelrouter.SourceDefault, Cause: modelrouter.CauseNotEligible}},
		{name: "the default when the level has no fallback", rating: modelrouter.Rating{Status: modelrouter.RatingAnswered, Raw: dist(0, 0, 0, 0.8, 0.2)},
			candidates: map[string]modelrouter.Candidate{"anthropic/large": notOK},
			want:       modelrouter.Decision{Reason: modelrouter.ReasonRated, Level: "L", PickModel: def, Source: modelrouter.SourceDefault, Cause: modelrouter.CauseNotEligible}},
		{name: "an unmapped level goes to the default", rating: modelrouter.Rating{Status: modelrouter.RatingAnswered, Raw: dist(0, 0, 1, 0, 0)},
			candidates: map[string]modelrouter.Candidate{"openai/small": ok},
			want:       modelrouter.Decision{Reason: modelrouter.ReasonRated, Level: "M", PickModel: def, Source: modelrouter.SourceDefault, Cause: modelrouter.CauseLevelUnmapped}},
		{name: "no usable rating takes L's pick", rating: failed,
			candidates: map[string]modelrouter.Candidate{"anthropic/large": ok},
			want:       modelrouter.Decision{Reason: modelrouter.ReasonRatingFailed, Level: "L", PickModel: "anthropic/large", PickEffort: "high", Source: modelrouter.SourceLevel}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := rateParams()
			if tc.edit != nil {
				tc.edit(&p)
			}
			got := modelrouter.Decide(modelrouter.DecideInput{Params: p, Rating: tc.rating, Candidates: tc.candidates, Default: def})
			got.Calibrated = nil
			if got.Reason != tc.want.Reason || got.Level != tc.want.Level || got.PickModel != tc.want.PickModel ||
				got.PickEffort != tc.want.PickEffort || got.Source != tc.want.Source || got.Cause != tc.want.Cause {
				t.Fatalf("Decide = %+v, want %+v", got, tc.want)
			}
		})
	}
}
