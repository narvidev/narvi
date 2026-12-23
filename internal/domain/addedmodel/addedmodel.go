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

	"github.com/narvidev/narvi/internal/domain/providercredential"
	"github.com/narvidev/narvi/internal/domain/reposource"
)

// Runtime is the one runtime an added model serves on: OpenCode's
// catalogue is open, so nothing there needs a row (added_models.runtime's
// CHECK).
const Runtime = "pi"

// providers are the providers a row may name, sorted: every one Narvi
// delivers an API key for (added_models.provider's CHECK), each in pi's
// generated catalogue. Validate still refuses one the catalogue serves
// through more than one API.
var providers = func() []string {
	out := make([]string, 0, len(providercredential.AllProviders))
	for _, p := range providercredential.AllProviders {
		out = append(out, string(p))
	}
	slices.Sort(out)
	return out
}()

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

// MaxModelIDChars bounds a row's id.
const MaxModelIDChars = 128

// modelIDPattern is the id a row may name (added_models.model_id's CHECK),
// with MaxModelIDChars: segments split by "/", as an aggregator names a
// maker's model, each starting with a letter or a digit, so no segment is
// empty, "." or "..".
var modelIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*(/[A-Za-z0-9][A-Za-z0-9._:-]*)*$`)

// firstModelsFile matches the models, "<provider>/<model id>", that the
// first agent to declare models to pi reads (contracts 1.44.0's
// ModelsFileEntry): the three providers a row could name then, an id in
// lower case with no "/". It never changes: it is what those agents were
// built with.
var firstModelsFile = regexp.MustCompile(`^(anthropic|google|openai)/[a-z0-9][a-z0-9._:-]{0,127}$`)

// InFirstModelsFile reports whether every agent that declares models to pi
// reads an entry for model. An older one refuses any other with the whole
// prompt that carries it.
func InFirstModelsFile(model string) bool { return firstModelsFile.MatchString(model) }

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
// as this package reads it. API is the one API pi serves every chat model
// of its provider through, "" when they use two or more. Prices is nil for
// a model the catalogue leaves unpriced.
type CatalogueModel struct {
	Provider string
	API      string
	ID       string
	Prices   *Prices
}

// Catalogue is the running binary's generated catalogue.
type Catalogue []CatalogueModel

// Lists reports whether the catalogue lists provider/id.
func (c Catalogue) Lists(provider, id string) bool {
	return slices.ContainsFunc(c, func(m CatalogueModel) bool { return m.Provider == provider && m.ID == id })
}

// listedAs is the id under which the catalogue lists provider/id, whatever
// the capitals of either; false when it lists neither.
func (c Catalogue) listedAs(provider, id string) (string, bool) {
	i := slices.IndexFunc(c, func(m CatalogueModel) bool { return m.Provider == provider && strings.EqualFold(m.ID, id) })
	if i < 0 {
		return "", false
	}
	return c[i].ID, true
}

// oneAPI reports whether pi serves every chat model of provider through one
// API, the one a models-file entry names for a model added to it. False for
// a provider the catalogue does not hold.
func (c Catalogue) oneAPI(provider string) bool {
	return slices.ContainsFunc(c, func(m CatalogueModel) bool { return m.Provider == provider && m.API != "" })
}

// Validate returns the first field d breaks as a *FieldError, in the
// request body's order, then ErrListed when generated lists the model, be it
// under other capitals, which would offer one model twice at two prices, and
// nil otherwise. The provider must be one generated serves through one API:
// which API an added model speaks would be a guess otherwise. The efforts
// must be pi's levels, unique, in pi's order; the default one of them; the
// prices of input and output above 0, the cache prices 0 or more, each
// within NUMERIC(12,6); the probe repository an https clone URL.
func Validate(d Draft, generated Catalogue) error {
	if !slices.Contains(providers, d.Provider) {
		return &FieldError{"provider", fmt.Sprintf("must be one of %s", strings.Join(providers, ", "))}
	}
	if !generated.oneAPI(d.Provider) {
		return &FieldError{"provider", fmt.Sprintf("no model can be added to %s: its models use more than one API, and which one this model speaks is not known; its models in the generated catalogue run as they are", d.Provider)}
	}
	if len(d.ModelID) > MaxModelIDChars || !modelIDPattern.MatchString(d.ModelID) {
		return &FieldError{"modelId", "must be 1 to 128 characters: letters, digits, '.', '_', ':' or '-', in segments split by '/', each starting with a letter or digit"}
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
	if id, ok := generated.listedAs(d.Provider, d.ModelID); ok {
		return fmt.Errorf("%w (as %s: the two ids differ only in their capitals)", ErrListed, id)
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
