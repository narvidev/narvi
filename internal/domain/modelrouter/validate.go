package modelrouter

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/narvidev/narvi/internal/domain/addedmodel"
)

// The bounds of a version's fields, the API's (§50.2).
const (
	// MaxInstructionChars bounds the rater's instruction, in characters.
	MaxInstructionChars = 8000
	// MaxInputChars bounds how much of the first prompt the rater is shown.
	MaxInputChars = 32000
	// MaxModelChars bounds a "provider/model" name.
	MaxModelChars = 200
	// MaxCalibrationFactor bounds a calibration factor.
	MaxCalibrationFactor = 100.0
	// MaxNoteChars bounds a version's note, in characters after trimming.
	MaxNoteChars = 500
)

// FieldError is a version's first broken field, named as the request body
// names it ("parameters.levels.M.model"): the API answers it 422.
type FieldError struct {
	Field   string
	Problem string
}

func (e *FieldError) Error() string { return e.Field + ": " + e.Problem }

// CandidateFacts is what the catalogue and the runtime say of one model a
// version names for a session, on pi, at this binary's pin, with no
// credential read (§50.2). The app layer builds it.
type CandidateFacts struct {
	// Found is whether pi's generated catalogue lists the model, or a
	// model added in Settings exists under its name.
	Found bool
	// Active is whether it may serve at this binary's pin: every generated
	// model, and a model added in Settings that addedmodel.Status reads
	// active.
	Active bool
	// Inactive is why a model added in Settings is not active.
	Inactive string
	// Priced is whether its input and output prices are known: a
	// generated model with a price, or any model added in Settings.
	Priced bool
	// Refusal is why the runtime's model check, with no credential read,
	// refuses it on pi; "" when the check passes.
	Refusal string
	// Efforts are the efforts it serves, in pi's order.
	Efforts []string
}

// ValidateParameters returns p's first broken field as a *FieldError, in
// the request body's order, and nil when p may be saved. raterProviders
// are the providers the control plane's model port runs; facts holds,
// for each model p.Models names, what the catalogue and the runtime say
// of it (a model missing from facts reads as found nowhere).
//
// A level's model, and its fallback when it names one, must be found,
// active, priced and runnable on pi; the level's effort and the ends of
// its range must be efforts the model serves, ordered in pi's levels
// around the effort. The thresholds lie strictly between 0 and 1, the
// calibration factors, when given, above 0 and at most
// MaxCalibrationFactor.
func ValidateParameters(p Parameters, facts map[string]CandidateFacts, raterProviders []string) error {
	if err := validateRater(p.Rater, raterProviders); err != nil {
		return err
	}
	if p.Calibration != nil {
		if err := validateLevelNumbers("parameters.calibration", p.Calibration, levels, func(v float64) string {
			if v <= 0 || v > MaxCalibrationFactor {
				return fmt.Sprintf("must be above 0 and at most %g", MaxCalibrationFactor)
			}
			return ""
		}); err != nil {
			return err
		}
	}
	if err := validateLevelNumbers("parameters.thresholds", p.Thresholds, ThresholdLevels(), func(v float64) string {
		if v <= 0 || v >= 1 {
			return "must be above 0 and below 1"
		}
		return ""
	}); err != nil {
		return err
	}
	if _, ok := ParseLevel(string(p.NoRatingLevel)); !ok {
		return &FieldError{"parameters.noRatingLevel", "must be one of " + levelList(levels)}
	}
	for l := range p.Levels {
		if _, ok := ParseLevel(string(l)); !ok {
			return &FieldError{"parameters.levels", fmt.Sprintf("%q is not a level: the levels are %s", l, levelList(levels))}
		}
	}
	for _, l := range levels {
		pick, ok := p.Levels[l]
		if !ok {
			continue
		}
		if err := validatePick("parameters.levels."+string(l), pick, facts); err != nil {
			return err
		}
	}
	return nil
}

func validateRater(r Rater, raterProviders []string) error {
	provider, id, err := splitModel("parameters.rater.model", r.Model)
	if err != nil {
		return err
	}
	// No provider the control plane's model port runs names a maker in an
	// id.
	if strings.Contains(id, "/") {
		return &FieldError{"parameters.rater.model", `must be "provider/model"`}
	}
	if !slices.Contains(raterProviders, provider) {
		return &FieldError{"parameters.rater.model", fmt.Sprintf("the control plane's model port does not run provider %q: it runs %s", provider, strings.Join(raterProviders, ", "))}
	}
	if strings.TrimSpace(r.Instruction) == "" {
		return &FieldError{"parameters.rater.instruction", "is required"}
	}
	if utf8.RuneCountInString(r.Instruction) > MaxInstructionChars {
		return &FieldError{"parameters.rater.instruction", fmt.Sprintf("must be at most %d characters", MaxInstructionChars)}
	}
	if strings.ContainsRune(r.Instruction, 0) {
		return &FieldError{"parameters.rater.instruction", "must not contain a NUL character"}
	}
	if r.MaxInputChars < 1 || r.MaxInputChars > MaxInputChars {
		return &FieldError{"parameters.rater.maxInputChars", fmt.Sprintf("must be from 1 to %d", MaxInputChars)}
	}
	return nil
}

// validateLevelNumbers checks that values holds exactly want's levels,
// each finite and accepted by check.
func validateLevelNumbers(field string, values map[Level]float64, want []Level, check func(float64) string) error {
	for l := range values {
		if !slices.Contains(want, l) {
			return &FieldError{field, fmt.Sprintf("%q is not one of %s", l, levelList(want))}
		}
	}
	for _, l := range want {
		v, ok := values[l]
		if !ok {
			return &FieldError{field + "." + string(l), "is required"}
		}
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return &FieldError{field + "." + string(l), "must be a finite number"}
		}
		if problem := check(v); problem != "" {
			return &FieldError{field + "." + string(l), problem}
		}
	}
	return nil
}

func validatePick(field string, pick LevelPick, facts map[string]CandidateFacts) error {
	f, err := candidate(field+".model", pick.Model, facts)
	if err != nil {
		return err
	}
	efforts := addedmodel.Efforts()
	at := func(name, effort string) (int, error) {
		if !slices.Contains(f.Efforts, effort) {
			return 0, &FieldError{field + "." + name, fmt.Sprintf("%q is not an effort %s serves: it serves %s", effort, pick.Model, strings.Join(f.Efforts, ", "))}
		}
		return slices.Index(efforts, effort), nil
	}
	start, err := at("effort", pick.Effort)
	if err != nil {
		return err
	}
	low, err := at("effortMin", pick.EffortMin)
	if err != nil {
		return err
	}
	high, err := at("effortMax", pick.EffortMax)
	if err != nil {
		return err
	}
	if low > start {
		return &FieldError{field + ".effortMin", "must not be above the effort, in pi's order: " + strings.Join(efforts, ", ")}
	}
	if high < start {
		return &FieldError{field + ".effortMax", "must not be below the effort, in pi's order: " + strings.Join(efforts, ", ")}
	}
	if pick.Fallback == "" {
		return nil
	}
	if pick.Fallback == pick.Model {
		return &FieldError{field + ".fallback", "must be another model than the level's"}
	}
	_, err = candidate(field+".fallback", pick.Fallback, facts)
	return err
}

// MayBeNamed reports whether a version may name model, as a level's or as a
// fallback, given what the catalogue and the runtime say of it: the
// judgement ValidateParameters makes of each model a version names, so a
// model offered for a version is never one saving it would refuse.
func MayBeNamed(model string, f CandidateFacts) bool {
	_, err := candidate("", model, map[string]CandidateFacts{model: f})
	return err == nil
}

// candidate refuses a model a session may not be routed to: malformed,
// found nowhere, inactive, unpriced, or one pi cannot run.
func candidate(field, model string, facts map[string]CandidateFacts) (CandidateFacts, error) {
	if _, _, err := splitModel(field, model); err != nil {
		return CandidateFacts{}, err
	}
	f, ok := facts[model]
	switch {
	case !ok || !f.Found:
		return f, &FieldError{field, fmt.Sprintf("%s is neither in pi's generated catalogue nor added in Settings", model)}
	case !f.Active:
		return f, &FieldError{field, fmt.Sprintf("%s is not active: %s", model, f.Inactive)}
	case !f.Priced:
		return f, &FieldError{field, fmt.Sprintf("%s has no price: an unpriced model is never picked", model)}
	case f.Refusal != "":
		return f, &FieldError{field, fmt.Sprintf("pi cannot run %s: %s", model, f.Refusal)}
	}
	return f, nil
}

// splitModel reads "provider/model": both parts present, no space or
// control character, at most MaxModelChars. The provider ends at the first
// "/": an id may hold others, as an aggregator names a maker's model.
func splitModel(field, model string) (provider, id string, err error) {
	provider, id, ok := strings.Cut(model, "/")
	switch {
	case !ok || provider == "" || id == "":
		return "", "", &FieldError{field, `must be "provider/model"`}
	case utf8.RuneCountInString(model) > MaxModelChars:
		return "", "", &FieldError{field, fmt.Sprintf("must be at most %d characters", MaxModelChars)}
	case strings.ContainsFunc(model, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }):
		return "", "", &FieldError{field, "must not contain a space or a control character"}
	}
	return provider, id, nil
}

func levelList(ls []Level) string {
	names := make([]string, len(ls))
	for i, l := range ls {
		names[i] = string(l)
	}
	return strings.Join(names, ", ")
}
