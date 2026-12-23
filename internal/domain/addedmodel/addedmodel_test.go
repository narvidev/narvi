package addedmodel_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/addedmodel"
	"github.com/narvidev/narvi/internal/domain/providercredential"
)

// usd is a price in micro-dollars, from whole micro-dollars written as a
// decimal for readability: usd(0.1) is 100000.
func usd(v float64) addedmodel.Micros { return addedmodel.Micros(v*1e6 + 0.5) }

func prices(in, out, read, write float64) *addedmodel.Prices {
	return &addedmodel.Prices{Input: usd(in), Output: usd(out), CacheRead: usd(read), CacheWrite: usd(write)}
}

// fixture is a small generated catalogue: anthropic with two priced
// models and an unpriced one; google with one priced model that leaves
// cache write at 0; openai with an unpriced model only; groq, whose ids
// name a maker; openrouter, served through more than one API.
var fixture = addedmodel.Catalogue{
	{Provider: "anthropic", API: "anthropic-messages", ID: "claude-small", Prices: prices(1, 5, 0.1, 1.25)},
	{Provider: "anthropic", API: "anthropic-messages", ID: "claude-large", Prices: prices(3, 15, 0.3, 3.75)},
	{Provider: "anthropic", API: "anthropic-messages", ID: "claude-free", Prices: nil},
	{Provider: "google", API: "google-generative-ai", ID: "gemini-one", Prices: prices(0.1, 0.4, 0.025, 0)},
	{Provider: "openai", API: "openai-responses", ID: "gpt-free", Prices: nil},
	{Provider: "groq", API: "openai-completions", ID: "some-maker/large-1", Prices: prices(1, 5, 0.1, 0)},
	{Provider: "openrouter", ID: "some-maker/large-1", Prices: prices(1, 5, 0.1, 0)},
}

func validDraft() addedmodel.Draft {
	return addedmodel.Draft{
		Provider:        "anthropic",
		ModelID:         "claude-next-1",
		Name:            "Claude Next",
		DeclaredEfforts: []string{"low", "medium", "high"},
		DefaultEffort:   "medium",
		ContextWindow:   200_000,
		Prices:          *prices(2, 10, 0.2, 2.5),
		ProbeRepoURL:    "https://github.com/acme/widgets",
	}
}

func TestValidate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		edit   func(*addedmodel.Draft)
		field  string // "" for no field error
		listed bool
		names  string // what ErrListed must name, when listed
	}{
		{name: "valid", edit: func(*addedmodel.Draft) {}},
		{name: "valid with no name, one effort and zero cache prices", edit: func(d *addedmodel.Draft) {
			d.Name, d.DeclaredEfforts, d.DefaultEffort, d.Prices.CacheRead, d.Prices.CacheWrite = "", []string{"off"}, "off", 0, 0
		}},
		{name: "valid with every level", edit: func(d *addedmodel.Draft) { d.DeclaredEfforts = addedmodel.Efforts() }},
		{name: "unknown provider", edit: func(d *addedmodel.Draft) { d.Provider = "otherlab" }, field: "provider"},
		{name: "the ChatGPT link's provider", edit: func(d *addedmodel.Draft) { d.Provider = "openai-codex" }, field: "provider"},
		{name: "an opened provider", edit: func(d *addedmodel.Draft) { d.Provider, d.ModelID = "groq", "large-2" }},
		{name: "a provider served through two APIs", edit: func(d *addedmodel.Draft) { d.Provider, d.ModelID = "openrouter", "large-2" }, field: "provider"},
		{name: "a provider the generated catalogue does not hold", edit: func(d *addedmodel.Draft) { d.Provider = "mistral" }, field: "provider"},
		{name: "empty provider", edit: func(d *addedmodel.Draft) { d.Provider = "" }, field: "provider"},
		{name: "id naming a maker", edit: func(d *addedmodel.Draft) { d.Provider, d.ModelID = "groq", "some-maker/large-2" }},
		{name: "id of four segments", edit: func(d *addedmodel.Draft) { d.ModelID = "accounts/some-maker/models/large-2" }},
		{name: "id in upper case", edit: func(d *addedmodel.Draft) { d.ModelID = "Some-Maker/Large-2.1" }},
		{name: "id starting with a slash", edit: func(d *addedmodel.Draft) { d.ModelID = "/claude" }, field: "modelId"},
		{name: "id ending with a slash", edit: func(d *addedmodel.Draft) { d.ModelID = "claude/" }, field: "modelId"},
		{name: "id with an empty segment", edit: func(d *addedmodel.Draft) { d.ModelID = "some-maker//large-2" }, field: "modelId"},
		{name: "id with a parent segment", edit: func(d *addedmodel.Draft) { d.ModelID = "some-maker/../large-2" }, field: "modelId"},
		{name: "id with a space", edit: func(d *addedmodel.Draft) { d.ModelID = "claude next" }, field: "modelId"},
		{name: "id ending with a newline", edit: func(d *addedmodel.Draft) { d.ModelID = "claude\n" }, field: "modelId"},
		{name: "an id naming a maker the generated catalogue lists", edit: func(d *addedmodel.Draft) { d.Provider, d.ModelID = "groq", "some-maker/large-1" }, listed: true},
		{name: "id starting with a dash", edit: func(d *addedmodel.Draft) { d.ModelID = "-claude" }, field: "modelId"},
		{name: "empty id", edit: func(d *addedmodel.Draft) { d.ModelID = "" }, field: "modelId"},
		{name: "id of 129 characters", edit: func(d *addedmodel.Draft) { d.ModelID = strings.Repeat("a", 129) }, field: "modelId"},
		{name: "id of 128 characters", edit: func(d *addedmodel.Draft) { d.ModelID = strings.Repeat("a", 128) }},
		{name: "name padded", edit: func(d *addedmodel.Draft) { d.Name = " Claude " }, field: "name"},
		{name: "name too long", edit: func(d *addedmodel.Draft) { d.Name = strings.Repeat("é", addedmodel.MaxNameChars+1) }, field: "name"},
		{name: "name at its bound", edit: func(d *addedmodel.Draft) { d.Name = strings.Repeat("é", addedmodel.MaxNameChars) }},
		{name: "name with a NUL", edit: func(d *addedmodel.Draft) { d.Name = "Claude\x00" }, field: "name"},
		{name: "no effort", edit: func(d *addedmodel.Draft) { d.DeclaredEfforts = nil }, field: "declaredEfforts"},
		{name: "effort outside pi's levels", edit: func(d *addedmodel.Draft) { d.DeclaredEfforts = []string{"medium", "extreme"} }, field: "declaredEfforts"},
		{name: "efforts out of order", edit: func(d *addedmodel.Draft) { d.DeclaredEfforts = []string{"high", "medium"} }, field: "declaredEfforts"},
		{name: "effort twice", edit: func(d *addedmodel.Draft) { d.DeclaredEfforts = []string{"medium", "medium"} }, field: "declaredEfforts"},
		{name: "default not declared", edit: func(d *addedmodel.Draft) { d.DefaultEffort = "max" }, field: "defaultEffort"},
		{name: "context window below", edit: func(d *addedmodel.Draft) { d.ContextWindow = addedmodel.MinContextWindow - 1 }, field: "contextWindow"},
		{name: "context window at its floor", edit: func(d *addedmodel.Draft) { d.ContextWindow = addedmodel.MinContextWindow }},
		{name: "context window at its ceiling", edit: func(d *addedmodel.Draft) { d.ContextWindow = addedmodel.MaxContextWindow }},
		{name: "context window above", edit: func(d *addedmodel.Draft) { d.ContextWindow = addedmodel.MaxContextWindow + 1 }, field: "contextWindow"},
		{name: "input 0", edit: func(d *addedmodel.Draft) { d.Prices.Input = 0 }, field: "prices.input"},
		{name: "input negative", edit: func(d *addedmodel.Draft) { d.Prices.Input = -1 }, field: "prices.input"},
		{name: "output 0", edit: func(d *addedmodel.Draft) { d.Prices.Output = 0 }, field: "prices.output"},
		{name: "output negative", edit: func(d *addedmodel.Draft) { d.Prices.Output = -usd(1) }, field: "prices.output"},
		{name: "cache read negative", edit: func(d *addedmodel.Draft) { d.Prices.CacheRead = -1 }, field: "prices.cacheRead"},
		{name: "cache write negative", edit: func(d *addedmodel.Draft) { d.Prices.CacheWrite = -1 }, field: "prices.cacheWrite"},
		{name: "input above NUMERIC(12,6)", edit: func(d *addedmodel.Draft) { d.Prices.Input = addedmodel.MaxPrice + 1 }, field: "prices.input"},
		{name: "input at NUMERIC(12,6)'s ceiling", edit: func(d *addedmodel.Draft) { d.Prices.Input = addedmodel.MaxPrice }},
		{name: "plain http probe repository", edit: func(d *addedmodel.Draft) { d.ProbeRepoURL = "http://github.com/acme/widgets" }, field: "probeRepoUrl"},
		{name: "no probe repository", edit: func(d *addedmodel.Draft) { d.ProbeRepoURL = "" }, field: "probeRepoUrl"},
		{name: "an id the generated catalogue lists", edit: func(d *addedmodel.Draft) { d.ModelID = "claude-small" }, listed: true},
		{name: "an unpriced id the generated catalogue lists", edit: func(d *addedmodel.Draft) { d.ModelID = "claude-free" }, listed: true},
		{name: "a listed id in other capitals", edit: func(d *addedmodel.Draft) { d.ModelID = "Claude-SMALL" }, listed: true, names: "claude-small"},
		{name: "a listed id with one character more", edit: func(d *addedmodel.Draft) { d.ModelID = "claude-small-2" }},
		{name: "a listed id in other capitals, under another provider", edit: func(d *addedmodel.Draft) { d.Provider, d.ModelID = "openai", "Claude-Small" }},
		{name: "a listed id under another provider", edit: func(d *addedmodel.Draft) { d.Provider, d.ModelID = "openai", "claude-small" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := validDraft()
			tc.edit(&d)
			err := addedmodel.Validate(d, fixture)
			var fe *addedmodel.FieldError
			switch {
			case tc.field != "":
				if !errors.As(err, &fe) || fe.Field != tc.field || !strings.HasPrefix(err.Error(), tc.field+": ") {
					t.Fatalf("Validate = %v, want a field error naming %s", err, tc.field)
				}
			case tc.listed:
				if !errors.Is(err, addedmodel.ErrListed) || !strings.Contains(err.Error(), tc.names) {
					t.Fatalf("Validate = %v, want ErrListed naming %q", err, tc.names)
				}
			case err != nil:
				t.Fatalf("Validate = %v, want nil", err)
			}
		})
	}
}

func TestBand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		provider string
		kind     addedmodel.PriceKind
		value    addedmodel.Micros
		in       bool
	}{
		{"anthropic input at a tenth of the lowest", "anthropic", addedmodel.PriceInput, usd(0.1), true},
		{"anthropic input just below a tenth of the lowest", "anthropic", addedmodel.PriceInput, usd(0.1) - 1, false},
		{"anthropic input at ten times the highest", "anthropic", addedmodel.PriceInput, usd(30), true},
		{"anthropic input just above ten times the highest", "anthropic", addedmodel.PriceInput, usd(30) + 1, false},
		{"anthropic input a thousand times too high", "anthropic", addedmodel.PriceInput, usd(2) * 1000, false},
		{"anthropic input per thousand typed per million", "anthropic", addedmodel.PriceInput, usd(0.002), false},
		{"anthropic output inside", "anthropic", addedmodel.PriceOutput, usd(150), true},
		{"anthropic output just below", "anthropic", addedmodel.PriceOutput, usd(0.5) - 1, false},
		{"anthropic cache read at its floor", "anthropic", addedmodel.PriceCacheRead, usd(0.01), true},
		{"anthropic cache write above", "anthropic", addedmodel.PriceCacheWrite, usd(37.5) + 1, false},
		{"anthropic zero cache read is in", "anthropic", addedmodel.PriceCacheRead, 0, true},
		{"anthropic zero cache write is in", "anthropic", addedmodel.PriceCacheWrite, 0, true},
		{"anthropic zero input is out", "anthropic", addedmodel.PriceInput, 0, false},
		{"google zero cache write is in", "google", addedmodel.PriceCacheWrite, 0, true},
		{"google cache write above 0 has no band", "google", addedmodel.PriceCacheWrite, 1, false},
		{"google input inside", "google", addedmodel.PriceInput, usd(0.5), true},
		{"openai has no priced model: input out", "openai", addedmodel.PriceInput, usd(1), false},
		{"openai has no priced model: output out", "openai", addedmodel.PriceOutput, usd(4), false},
		{"openai has no priced model: zero cache in", "openai", addedmodel.PriceCacheRead, 0, true},
		{"a provider the catalogue does not name: out", "mistral", addedmodel.PriceInput, usd(1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := addedmodel.Band(tc.provider, fixture).InBand(tc.kind, tc.value); got != tc.in {
				t.Fatalf("InBand(%s, %d) = %v, want %v", tc.kind, tc.value, got, tc.in)
			}
		})
	}

	t.Run("bounds", func(t *testing.T) {
		t.Parallel()
		b := addedmodel.Band("anthropic", fixture)
		for _, tc := range []struct {
			kind     addedmodel.PriceKind
			min, max float64
		}{
			{addedmodel.PriceInput, 0.1, 30},
			{addedmodel.PriceOutput, 0.5, 150},
			{addedmodel.PriceCacheRead, 0.01, 3},
			{addedmodel.PriceCacheWrite, 0.125, 37.5},
		} {
			kb, ok := b[tc.kind]
			if !ok || kb.MinUSD() != tc.min || kb.MaxUSD() != tc.max {
				t.Errorf("anthropic %s band = %+v (%v to %v), want %v to %v", tc.kind, kb, kb.MinUSD(), kb.MaxUSD(), tc.min, tc.max)
			}
		}
		if g := addedmodel.Band("google", fixture); len(g) != 3 {
			t.Errorf("google bands = %+v, want input, output and cache read only: its cache write is 0 everywhere", g)
		}
		if o := addedmodel.Band("openai", fixture); len(o) != 0 {
			t.Errorf("openai bands = %+v, want none: it has no priced model", o)
		}
	})

	t.Run("outside", func(t *testing.T) {
		t.Parallel()
		got := addedmodel.Band("anthropic", fixture).Outside(addedmodel.Prices{Input: usd(2000), Output: usd(10), CacheRead: 0, CacheWrite: usd(100)})
		if len(got) != 2 || got[0] != addedmodel.PriceInput || got[1] != addedmodel.PriceCacheWrite {
			t.Fatalf("Outside = %v, want [input cacheWrite]", got)
		}
		if got := addedmodel.Band("anthropic", fixture).Outside(*prices(2, 10, 0.2, 2.5)); len(got) != 0 {
			t.Fatalf("Outside of in-band prices = %v, want none", got)
		}
	})
}

// TestValidate_TwoAPIsNamesWhy: the refusal of a provider pi serves through
// more than one API says so, naming the provider, never that it is unknown.
func TestValidate_TwoAPIsNamesWhy(t *testing.T) {
	t.Parallel()
	d := validDraft()
	d.Provider, d.ModelID = "openrouter", "some-maker/large-2"
	err := addedmodel.Validate(d, fixture)
	if err == nil || !strings.Contains(err.Error(), "openrouter") || !strings.Contains(err.Error(), "more than one API") {
		t.Errorf("Validate = %v, want a refusal naming openrouter and its APIs", err)
	}
}

// TestProviders: a row may name exactly the providers Narvi delivers an API
// key for, sorted.
func TestProviders(t *testing.T) {
	t.Parallel()
	var want []string
	for _, p := range providercredential.AllProviders {
		want = append(want, string(p))
	}
	slices.Sort(want)
	if got := addedmodel.Providers(); !slices.Equal(got, want) {
		t.Errorf("Providers() = %q, want the credential table's %q", got, want)
	}
}

// TestInFirstModelsFile: only the three first providers' models, named in
// lower case with no slash, are read by every agent that declares models.
func TestInFirstModelsFile(t *testing.T) {
	t.Parallel()
	for model, want := range map[string]bool{
		"anthropic/claude-next-1":            true,
		"google/a":                           true,
		"openai/" + strings.Repeat("a", 128): true,
		"openai/" + strings.Repeat("a", 129): false,
		"openai/some-maker/large-1":          false,
		"openai/Large-1":                     false,
		"openai/":                            false,
		"openai":                             false,
		"groq/large-1":                       false,
		"xopenai/large-1":                    false,
		"openai/large-1\n":                   false,
		"":                                   false,
	} {
		if got := addedmodel.InFirstModelsFile(model); got != want {
			t.Errorf("InFirstModelsFile(%q) = %v, want %v", model, got, want)
		}
	}
	for _, p := range addedmodel.Providers() {
		if got, want := addedmodel.InFirstModelsFile(p+"/a"), p == "anthropic" || p == "google" || p == "openai"; got != want {
			t.Errorf("InFirstModelsFile(%s/a) = %v, want %v", p, got, want)
		}
	}
}
