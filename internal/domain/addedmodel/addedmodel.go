// Package addedmodel is the pure domain of a model an administrator adds in
// Settings beside pi's generated catalogue (technical plan §45.3): what a
// row may hold (Validate), the price band a second administrator guards
// (Band), whether the row may serve (Status) and who may confirm its
// prices (CanConfirm). It reads plain values only: the generated
// catalogue comes in as a Catalogue the app layer builds from
// internal/app/modelcatalog, so this package does no I/O and imports no
// adapter.
//
// The generated catalogue is the floor: an id it lists is never added
// (ErrListed), and a row whose id it lists after a pin bump reads
// superseded, never served.
package addedmodel

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/narvidev/narvi/internal/domain/reposource"
)

// Runtime is the one runtime an added model serves on: OpenCode's
// catalogue is open, so nothing there needs a row (added_models.runtime's
// CHECK).
const Runtime = "pi"

// providers are the providers a row may name: the three pi's generated
// catalogue covers and Narvi delivers a key for (added_models.provider's
// CHECK).
var providers = []string{"anthropic", "google", "openai"}

// Providers returns the providers a row may name, sorted.
func Providers() []string { return slices.Clone(providers) }

// efforts are pi's thinking levels, in pi's order, lowest first
// (added_models.declared_efforts' CHECK).
var efforts = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

// Efforts returns pi's thinking levels in pi's order.
func Efforts() []string { return slices.Clone(efforts) }

// The bounds of a row's fields, the table's CHECKs and the API's.
const (
	MinContextWindow = 1024
	MaxContextWindow = 10_000_000
	// MaxNameChars bounds the display name, in characters after trimming.
	MaxNameChars = 200
	// MaxPrice is the largest price NUMERIC(12,6) holds, in micro-dollars
	// per million tokens: 999,999.999999 USD.
	MaxPrice Micros = 999_999_999_999
)

// modelIDPattern is the id a row may name (added_models.model_id's CHECK):
// lower case, no "/", at most 128 characters.
var modelIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._:-]{0,127}$`)

// Micros is a price in micro-dollars per million tokens: the exact value of
// a NUMERIC(12,6) USD price, so the band compares prices with no rounding.
type Micros int64

// USD is m in US dollars per million tokens.
func (m Micros) USD() float64 { return float64(m) / 1e6 }

// PriceKind names one of a model's four prices.
type PriceKind string

// The four price kinds, named as the request body names them under
// "prices".
const (
	PriceInput      PriceKind = "input"
	PriceOutput     PriceKind = "output"
	PriceCacheRead  PriceKind = "cacheRead"
	PriceCacheWrite PriceKind = "cacheWrite"
)

// PriceKinds returns the four kinds in display order.
func PriceKinds() []PriceKind {
	return []PriceKind{PriceInput, PriceOutput, PriceCacheRead, PriceCacheWrite}
}

// Prices are a model's four base prices: no tiers.
type Prices struct {
	Input, Output, CacheRead, CacheWrite Micros
}

// Of returns the price of kind k.
func (p Prices) Of(k PriceKind) Micros {
	switch k {
	case PriceInput:
		return p.Input
	case PriceOutput:
		return p.Output
	case PriceCacheRead:
		return p.CacheRead
	case PriceCacheWrite:
		return p.CacheWrite
	default:
		return 0
	}
}

// Draft is what an administrator submits for a row: every field it may
// hold. Name is "" for none.
type Draft struct {
	Provider        string
	ModelID         string
	Name            string
	DeclaredEfforts []string
	DefaultEffort   string
	ContextWindow   int64
	Prices          Prices
	ProbeRepoURL    string
}

// FieldError is a draft's first broken field, named as the request body
// names it ("prices.input"): the API answers it 422.
type FieldError struct {
	Field   string
	Problem string
}

func (e *FieldError) Error() string { return e.Field + ": " + e.Problem }

// ErrListed is Validate's refusal of an id the generated catalogue lists:
// a models-file entry with that id would replace the generated model at
// the row's prices, so the generated catalogue stays the floor (409).
var ErrListed = errors.New("the generated catalogue already lists this model: it serves as generated, and is never added")

// CatalogueModel is one model of the running binary's generated catalogue
// as this package reads it. Prices is nil for a model the catalogue leaves
// unpriced.
type CatalogueModel struct {
	Provider string
	ID       string
	Prices   *Prices
}

// Catalogue is the running binary's generated catalogue.
type Catalogue []CatalogueModel

// Lists reports whether the catalogue lists provider/id.
func (c Catalogue) Lists(provider, id string) bool {
	return slices.ContainsFunc(c, func(m CatalogueModel) bool { return m.Provider == provider && m.ID == id })
}

// Validate returns the first field d breaks as a *FieldError, in the
// request body's order, then ErrListed when generated lists the model, and
// nil otherwise. The efforts must be pi's levels, unique, in pi's order;
// the default one of them; the prices of input and output above 0, the
// cache prices 0 or more, each within NUMERIC(12,6); the probe repository
// an https clone URL.
func Validate(d Draft, generated Catalogue) error {
	if !slices.Contains(providers, d.Provider) {
		return &FieldError{"provider", fmt.Sprintf("must be one of %s", strings.Join(providers, ", "))}
	}
	if !modelIDPattern.MatchString(d.ModelID) {
		return &FieldError{"modelId", "must be 1 to 128 characters of a-z, 0-9, '.', '_', ':' or '-', starting with a letter or digit"}
	}
	if err := validateName(d.Name); err != nil {
		return err
	}
	if err := validateEfforts(d.DeclaredEfforts); err != nil {
		return err
	}
	if !slices.Contains(d.DeclaredEfforts, d.DefaultEffort) {
		return &FieldError{"defaultEffort", "must be one of the declared efforts"}
	}
	if d.ContextWindow < MinContextWindow || d.ContextWindow > MaxContextWindow {
		return &FieldError{"contextWindow", fmt.Sprintf("must be from %d to %d tokens", MinContextWindow, MaxContextWindow)}
	}
	if err := validatePrices(d.Prices); err != nil {
		return err
	}
	if err := reposource.ValidateRepoURL(d.ProbeRepoURL); err != nil {
		return &FieldError{"probeRepoUrl", "must be an https clone URL with a host"}
	}
	if generated.Lists(d.Provider, d.ModelID) {
		return ErrListed
	}
	return nil
}

func validateName(name string) error {
	if name == "" {
		return nil
	}
	if name != strings.TrimSpace(name) {
		return &FieldError{"name", "must not start or end with a space"}
	}
	if utf8.RuneCountInString(name) > MaxNameChars {
		return &FieldError{"name", fmt.Sprintf("must be at most %d characters", MaxNameChars)}
	}
	if strings.ContainsFunc(name, unicode.IsControl) {
		return &FieldError{"name", "must not contain a control character"}
	}
	return nil
}

func validateEfforts(declared []string) error {
	if len(declared) == 0 {
		return &FieldError{"declaredEfforts", "must name at least one effort"}
	}
	last := -1
	for _, e := range declared {
		i := slices.Index(efforts, e)
		if i < 0 {
			return &FieldError{"declaredEfforts", fmt.Sprintf("%q is not one of pi's levels (%s)", e, strings.Join(efforts, ", "))}
		}
		if i <= last {
			return &FieldError{"declaredEfforts", "must be unique and in pi's order: " + strings.Join(efforts, ", ")}
		}
		last = i
	}
	return nil
}

func validatePrices(p Prices) error {
	for _, k := range PriceKinds() {
		v := p.Of(k)
		field := "prices." + string(k)
		switch {
		case (k == PriceInput || k == PriceOutput) && v <= 0:
			return &FieldError{field, "must be above 0"}
		case v < 0:
			return &FieldError{field, "must be 0 or more"}
		case v > MaxPrice:
			return &FieldError{field, "must be at most 999999.999999"}
		}
	}
	return nil
}
