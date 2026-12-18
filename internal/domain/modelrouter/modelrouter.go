// Package modelrouter is the pure domain of the model router (technical
// plan §50): the trigger's modes, the five levels a session's work is
// rated on, the parameters an administrator saves as an immutable version,
// what a version must hold to be saved (ValidateParameters) and the name
// it is known by (Version).
//
// It reads plain values only: what the catalogue and the runtime say of a
// model comes in as CandidateFacts, which the app layer builds
// (internal/app/modelrouter), so this package does no I/O and imports no
// adapter.
package modelrouter

import "slices"

// Mode is the trigger's state (§50.1), as platform_settings.model_router_mode
// stores it and the REST contract spells it.
type Mode string

const (
	// ModeOff is the trigger at rest: the router does nothing, records nothing and calls nothing.
	ModeOff Mode = "off"
	// ModeShadow is the default: the router decides and records, and every turn runs on
	// the model it would have run without it. The default.
	ModeShadow Mode = "shadow"
	// ModeEnforcing is the trigger on: a routed turn runs on the router's
	// pick.
	ModeEnforcing Mode = "enforcing"
)

// modes is every mode, in the order Settings shows them.
var modes = []Mode{ModeOff, ModeShadow, ModeEnforcing}

// Modes returns every mode, in display order.
func Modes() []Mode { return slices.Clone(modes) }

// ParseMode returns the mode s spells, exactly: a mistyped case or an
// unknown name is not a mode.
func ParseMode(s string) (Mode, bool) {
	m := Mode(s)
	if slices.Contains(modes, m) {
		return m, true
	}
	return "", false
}

// Level is how hard a session's work is rated (§50.4), lowest first.
type Level string

const (
	// LevelXS is a question, or a trivial edit in one place.
	LevelXS Level = "XS"
	// LevelS is a small, well-located change in one or two files.
	LevelS Level = "S"
	// LevelM is a feature or a fix over a few files, with tests.
	LevelM Level = "M"
	// LevelL is work across packages, a migration, concurrency,
	// authentication or security, or a cause not yet known.
	LevelL Level = "L"
	// LevelXL is an ambiguous goal, or a redesign that needs a plan.
	LevelXL Level = "XL"
)

// levels is every level, lowest first.
var levels = []Level{LevelXS, LevelS, LevelM, LevelL, LevelXL}

// Levels returns every level, lowest first.
func Levels() []Level { return slices.Clone(levels) }

// ThresholdLevels returns the levels a threshold is set for: every level
// but the highest, where the upper-tail rule stops anyway.
func ThresholdLevels() []Level { return slices.Clone(levels[:len(levels)-1]) }

// ParseLevel returns the level s spells, exactly.
func ParseLevel(s string) (Level, bool) {
	l := Level(s)
	if slices.Contains(levels, l) {
		return l, true
	}
	return "", false
}

// Rater is the rating call's settings (§50.4): the control plane's model
// it calls ("provider/model"), the instruction it is given, and how many
// characters of the first prompt it is shown.
type Rater struct {
	Model         string `json:"model"`
	Instruction   string `json:"instruction"`
	MaxInputChars int    `json:"maxInputChars"`
}

// LevelPick is what one level picks (§50.5): a model and its starting
// effort, the range a later per-turn move stays within, and the model
// tried when the first cannot be picked ("" for none).
type LevelPick struct {
	Model     string `json:"model"`
	Effort    string `json:"effort"`
	EffortMin string `json:"effortMin"`
	EffortMax string `json:"effortMax"`
	Fallback  string `json:"fallback"`
}

// Parameters is one version's content (§50.2). Calibration is nil for an
// uncalibrated rater; Thresholds holds every level but XL; a level absent
// from Levels is unmapped.
type Parameters struct {
	Rater         Rater               `json:"rater"`
	Calibration   map[Level]float64   `json:"calibration"`
	Thresholds    map[Level]float64   `json:"thresholds"`
	NoRatingLevel Level               `json:"noRatingLevel"`
	Levels        map[Level]LevelPick `json:"levels"`
}

// Models returns every model p names for a session, its levels' models and
// fallbacks, sorted and without repeats: the models whose CandidateFacts
// ValidateParameters reads. The rater's model is not among them: it is a
// call of the control plane's, never a session's model.
func (p Parameters) Models() []string {
	var out []string
	for _, pick := range p.Levels {
		if pick.Model != "" {
			out = append(out, pick.Model)
		}
		if pick.Fallback != "" {
			out = append(out, pick.Fallback)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
