package modelrouter_test

import (
	"errors"
	"maps"
	"math"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/modelrouter"
)

// raterProviders is what the control plane's model port runs in these
// tests.
var raterProviders = []string{"anthropic"}

// served is the efforts the fixture models serve, in pi's order.
var served = []string{"off", "minimal", "low", "medium", "high"}

// validParameters is a version every check accepts: a rater, no
// calibration, every threshold, and two mapped levels, one with a
// fallback.
func validParameters() modelrouter.Parameters {
	return modelrouter.Parameters{
		Rater:       modelrouter.Rater{Model: "anthropic/rater-small", Instruction: "Rate how hard the requested work is.", MaxInputChars: 8000},
		Calibration: nil,
		Thresholds: map[modelrouter.Level]float64{
			modelrouter.LevelXS: 0.1, modelrouter.LevelS: 0.15, modelrouter.LevelM: 0.2, modelrouter.LevelL: 0.25,
		},
		NoRatingLevel: modelrouter.LevelL,
		Levels: map[modelrouter.Level]modelrouter.LevelPick{
			modelrouter.LevelXS: {Model: "openai/small", Effort: "low", EffortMin: "minimal", EffortMax: "medium", Fallback: "anthropic/fallback"},
			modelrouter.LevelL:  {Model: "anthropic/large", Effort: "high", EffortMin: "medium", EffortMax: "high"},
		},
	}
}

// validFacts says every model validParameters names is found, active,
// priced and runnable, serving every effort in served.
func validFacts() map[string]modelrouter.CandidateFacts {
	ok := modelrouter.CandidateFacts{Found: true, Active: true, Priced: true, Efforts: served}
	return map[string]modelrouter.CandidateFacts{
		"openai/small":       ok,
		"anthropic/fallback": ok,
		"anthropic/large":    ok,
	}
}

func TestValidateParameters(t *testing.T) {
	calibrated := func(xs float64) map[modelrouter.Level]float64 {
		return map[modelrouter.Level]float64{
			modelrouter.LevelXS: xs, modelrouter.LevelS: 1, modelrouter.LevelM: 1, modelrouter.LevelL: 1, modelrouter.LevelXL: 1,
		}
	}
	setPick := func(l modelrouter.Level, edit func(*modelrouter.LevelPick)) func(*modelrouter.Parameters, map[string]modelrouter.CandidateFacts) {
		return func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			pick := p.Levels[l]
			edit(&pick)
			p.Levels[l] = pick
		}
	}
	setFacts := func(model string, edit func(*modelrouter.CandidateFacts)) func(*modelrouter.Parameters, map[string]modelrouter.CandidateFacts) {
		return func(_ *modelrouter.Parameters, f map[string]modelrouter.CandidateFacts) {
			cur := f[model]
			edit(&cur)
			f[model] = cur
		}
	}
	for _, tc := range []struct {
		name      string
		edit      func(*modelrouter.Parameters, map[string]modelrouter.CandidateFacts)
		wantField string // "" for valid
		wantIn    string // a phrase the problem names
	}{
		{name: "valid", edit: func(*modelrouter.Parameters, map[string]modelrouter.CandidateFacts) {}},
		{name: "no level mapped", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			p.Levels = nil
		}},
		{name: "calibrated", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			p.Calibration = calibrated(2.5)
		}},
		{name: "a factor at the maximum", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			p.Calibration = calibrated(100)
		}},
		{name: "instruction at the maximum", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			p.Rater.Instruction = strings.Repeat("é", modelrouter.MaxInstructionChars)
		}},
		{name: "input cap at the maximum", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			p.Rater.MaxInputChars = modelrouter.MaxInputChars
		}},
		{name: "a range of one effort", edit: setPick(modelrouter.LevelXS, func(pick *modelrouter.LevelPick) {
			pick.EffortMin, pick.EffortMax = "low", "low"
		})},
		{name: "a model whose id names its maker", edit: func(p *modelrouter.Parameters, facts map[string]modelrouter.CandidateFacts) {
			pick := p.Levels[modelrouter.LevelXS]
			facts["openrouter/some-maker/small"] = facts[pick.Model]
			pick.Model = "openrouter/some-maker/small"
			p.Levels[modelrouter.LevelXS] = pick
		}},
		{name: "no fallback", edit: setPick(modelrouter.LevelXS, func(pick *modelrouter.LevelPick) { pick.Fallback = "" })},

		{name: "rater model without a provider", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			p.Rater.Model = "rater-small"
		}, wantField: "parameters.rater.model", wantIn: "provider/model"},
		{name: "rater model whose id names a maker", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			p.Rater.Model = "anthropic/some-maker/rater"
		}, wantField: "parameters.rater.model", wantIn: "provider/model"},
		{name: "rater model with a space", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			p.Rater.Model = "anthropic/rater small"
		}, wantField: "parameters.rater.model", wantIn: "space"},
		{name: "rater model too long", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			p.Rater.Model = "anthropic/" + strings.Repeat("a", modelrouter.MaxModelChars)
		}, wantField: "parameters.rater.model", wantIn: "at most"},
		{name: "rater provider the port does not run", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			p.Rater.Model = "openai/rater"
		}, wantField: "parameters.rater.model", wantIn: "does not run provider"},
		{name: "blank instruction", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			p.Rater.Instruction = "  \n "
		}, wantField: "parameters.rater.instruction", wantIn: "required"},
		{name: "instruction too long", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			p.Rater.Instruction = strings.Repeat("é", modelrouter.MaxInstructionChars+1)
		}, wantField: "parameters.rater.instruction", wantIn: "at most"},
		{name: "NUL in the instruction", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			p.Rater.Instruction = "rate\x00this"
		}, wantField: "parameters.rater.instruction", wantIn: "NUL"},
		{name: "input cap 0", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			p.Rater.MaxInputChars = 0
		}, wantField: "parameters.rater.maxInputChars"},
		{name: "input cap above the maximum", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			p.Rater.MaxInputChars = modelrouter.MaxInputChars + 1
		}, wantField: "parameters.rater.maxInputChars"},

		{name: "a calibration factor missing", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			c := calibrated(1)
			delete(c, modelrouter.LevelXL)
			p.Calibration = c
		}, wantField: "parameters.calibration.XL", wantIn: "required"},
		{name: "a calibration factor at 0", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			p.Calibration = calibrated(0)
		}, wantField: "parameters.calibration.XS", wantIn: "above 0"},
		{name: "a calibration factor above the maximum", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			p.Calibration = calibrated(100.5)
		}, wantField: "parameters.calibration.XS", wantIn: "at most"},
		{name: "a calibration factor not finite", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			p.Calibration = calibrated(math.Inf(1))
		}, wantField: "parameters.calibration.XS", wantIn: "finite"},
		{name: "a calibration factor for no level", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			c := calibrated(1)
			c["XXL"] = 1
			p.Calibration = c
		}, wantField: "parameters.calibration", wantIn: "XXL"},

		{name: "a threshold missing", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			delete(p.Thresholds, modelrouter.LevelL)
		}, wantField: "parameters.thresholds.L", wantIn: "required"},
		{name: "a threshold at 0", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			p.Thresholds[modelrouter.LevelS] = 0
		}, wantField: "parameters.thresholds.S", wantIn: "above 0 and below 1"},
		{name: "a threshold at 1", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			p.Thresholds[modelrouter.LevelM] = 1
		}, wantField: "parameters.thresholds.M", wantIn: "above 0 and below 1"},
		{name: "a threshold not a number", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			p.Thresholds[modelrouter.LevelXS] = math.NaN()
		}, wantField: "parameters.thresholds.XS", wantIn: "finite"},
		{name: "a threshold for XL", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			p.Thresholds[modelrouter.LevelXL] = 0.5
		}, wantField: "parameters.thresholds", wantIn: "XL"},

		{name: "no-rating level empty", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			p.NoRatingLevel = ""
		}, wantField: "parameters.noRatingLevel"},
		{name: "no-rating level unknown", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			p.NoRatingLevel = "xl"
		}, wantField: "parameters.noRatingLevel"},
		{name: "a pick for no level", edit: func(p *modelrouter.Parameters, _ map[string]modelrouter.CandidateFacts) {
			p.Levels["XXL"] = p.Levels[modelrouter.LevelXS]
		}, wantField: "parameters.levels", wantIn: "XXL"},

		{name: "level model malformed", edit: setPick(modelrouter.LevelXS, func(pick *modelrouter.LevelPick) { pick.Model = "small" }),
			wantField: "parameters.levels.XS.model", wantIn: "provider/model"},
		{name: "level model found nowhere", edit: setFacts("openai/small", func(f *modelrouter.CandidateFacts) { f.Found = false }),
			wantField: "parameters.levels.XS.model", wantIn: "neither"},
		{name: "level model with no facts", edit: setPick(modelrouter.LevelXS, func(pick *modelrouter.LevelPick) { pick.Model = "openai/unknown" }),
			wantField: "parameters.levels.XS.model", wantIn: "neither"},
		{name: "level model inactive", edit: setFacts("openai/small", func(f *modelrouter.CandidateFacts) { f.Active, f.Inactive = false, "probe_pending" }),
			wantField: "parameters.levels.XS.model", wantIn: "probe_pending"},
		{name: "level model unpriced", edit: setFacts("openai/small", func(f *modelrouter.CandidateFacts) { f.Priced = false }),
			wantField: "parameters.levels.XS.model", wantIn: "no price"},
		{name: "level model pi cannot run", edit: setFacts("anthropic/large", func(f *modelrouter.CandidateFacts) { f.Refusal = "it does not run provider x" }),
			wantField: "parameters.levels.L.model", wantIn: "pi cannot run"},
		{name: "effort not served", edit: setPick(modelrouter.LevelXS, func(pick *modelrouter.LevelPick) { pick.Effort = "max" }),
			wantField: "parameters.levels.XS.effort", wantIn: "serves"},
		{name: "range low end not served", edit: setPick(modelrouter.LevelXS, func(pick *modelrouter.LevelPick) { pick.EffortMin = "none" }),
			wantField: "parameters.levels.XS.effortMin", wantIn: "serves"},
		{name: "range high end not served", edit: setPick(modelrouter.LevelXS, func(pick *modelrouter.LevelPick) { pick.EffortMax = "xhigh" }),
			wantField: "parameters.levels.XS.effortMax", wantIn: "serves"},
		{name: "range low end above the effort", edit: setPick(modelrouter.LevelXS, func(pick *modelrouter.LevelPick) { pick.EffortMin = "medium" }),
			wantField: "parameters.levels.XS.effortMin", wantIn: "above"},
		{name: "range high end below the effort", edit: setPick(modelrouter.LevelXS, func(pick *modelrouter.LevelPick) { pick.EffortMax = "minimal" }),
			wantField: "parameters.levels.XS.effortMax", wantIn: "below"},
		{name: "fallback the level's own model", edit: setPick(modelrouter.LevelXS, func(pick *modelrouter.LevelPick) { pick.Fallback = "openai/small" }),
			wantField: "parameters.levels.XS.fallback", wantIn: "another model"},
		{name: "fallback found nowhere", edit: setFacts("anthropic/fallback", func(f *modelrouter.CandidateFacts) { f.Found = false }),
			wantField: "parameters.levels.XS.fallback", wantIn: "neither"},
		{name: "fallback unpriced", edit: setFacts("anthropic/fallback", func(f *modelrouter.CandidateFacts) { f.Priced = false }),
			wantField: "parameters.levels.XS.fallback", wantIn: "no price"},
		{name: "fallback inactive", edit: setFacts("anthropic/fallback", func(f *modelrouter.CandidateFacts) { f.Active, f.Inactive = false, "retired" }),
			wantField: "parameters.levels.XS.fallback", wantIn: "retired"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := validParameters()
			p.Thresholds = maps.Clone(p.Thresholds)
			p.Levels = maps.Clone(p.Levels)
			facts := validFacts()
			tc.edit(&p, facts)
			err := modelrouter.ValidateParameters(p, facts, raterProviders)
			if tc.wantField == "" {
				if err != nil {
					t.Fatalf("ValidateParameters = %v, want nil", err)
				}
				return
			}
			var fe *modelrouter.FieldError
			if !errors.As(err, &fe) {
				t.Fatalf("ValidateParameters = %v, want a *FieldError on %s", err, tc.wantField)
			}
			if fe.Field != tc.wantField || !strings.Contains(fe.Problem, tc.wantIn) {
				t.Fatalf("ValidateParameters = %q: %q, want %q naming %q", fe.Field, fe.Problem, tc.wantField, tc.wantIn)
			}
		})
	}
}

func TestParameters_Models(t *testing.T) {
	p := validParameters()
	p.Levels[modelrouter.LevelM] = modelrouter.LevelPick{Model: "openai/small", Effort: "low", EffortMin: "low", EffortMax: "low", Fallback: "anthropic/large"}
	got := p.Models()
	want := []string{"anthropic/fallback", "anthropic/large", "openai/small"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("Models = %v, want %v (sorted, each once, the rater's model left out)", got, want)
	}
}

func TestParseModeAndLevel(t *testing.T) {
	for _, tc := range []struct {
		in   string
		mode bool
	}{
		{"off", true}, {"shadow", true}, {"enforcing", true}, {"Shadow", false}, {"", false}, {"enforce", false},
	} {
		if _, ok := modelrouter.ParseMode(tc.in); ok != tc.mode {
			t.Errorf("ParseMode(%q) ok = %v, want %v", tc.in, ok, tc.mode)
		}
	}
	if got := modelrouter.Modes(); len(got) != 3 || got[0] != modelrouter.ModeOff || got[2] != modelrouter.ModeEnforcing {
		t.Errorf("Modes = %v, want off, shadow, enforcing", got)
	}
	for _, tc := range []struct {
		in string
		ok bool
	}{
		{"XS", true}, {"S", true}, {"M", true}, {"L", true}, {"XL", true}, {"xs", false}, {"XXL", false}, {"", false},
	} {
		if _, ok := modelrouter.ParseLevel(tc.in); ok != tc.ok {
			t.Errorf("ParseLevel(%q) ok = %v, want %v", tc.in, ok, tc.ok)
		}
	}
	if got := modelrouter.ThresholdLevels(); len(got) != 4 || got[3] != modelrouter.LevelL {
		t.Errorf("ThresholdLevels = %v, want XS, S, M, L", got)
	}
}
