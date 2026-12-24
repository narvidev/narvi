package piruntime

import (
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
)

// testEntries is a two-provider set: a reasoning model offered at three
// levels, one of them xhigh, and a model without reasoning.
func testEntries() []ModelEntry {
	return []ModelEntry{
		{
			Provider: ProviderOpenAI, ID: "gpt-next-mini", ContextWindow: 400_000,
			Levels: []string{"off"}, DefaultLevel: "off",
			Prices: ModelPrices{Input: 0.25, Output: 2, CacheRead: 0.025, CacheWrite: 0},
		},
		{
			Provider: ProviderAnthropic, ID: "claude-next-2", Name: "Claude Next 2", ContextWindow: 1_000_000,
			Levels: []string{"low", "high", "xhigh"}, DefaultLevel: "high",
			Prices: ModelPrices{Input: 3, Output: 15, CacheRead: 0.3, CacheWrite: 3.75},
		},
	}
}

// goldenModelsFile is testEntries' file, byte for byte.
const goldenModelsFile = `{
  "providers": {
    "anthropic": {
      "models": [
        {
          "id": "claude-next-2",
          "name": "Claude Next 2",
          "api": "anthropic-messages",
          "reasoning": true,
          "thinkingLevelMap": {
            "max": null,
            "medium": null,
            "minimal": null,
            "off": null,
            "xhigh": "xhigh"
          },
          "contextWindow": 1000000,
          "cost": {
            "input": 3,
            "output": 15,
            "cacheRead": 0.3,
            "cacheWrite": 3.75
          }
        }
      ]
    },
    "openai": {
      "models": [
        {
          "id": "gpt-next-mini",
          "name": "gpt-next-mini",
          "api": "openai-responses",
          "reasoning": false,
          "thinkingLevelMap": {
            "high": null,
            "low": null,
            "max": null,
            "medium": null,
            "minimal": null,
            "xhigh": null
          },
          "contextWindow": 400000,
          "cost": {
            "input": 0.25,
            "output": 2,
            "cacheRead": 0.025,
            "cacheWrite": 0
          }
        }
      ]
    }
  }
}
`

// TestModelsFile_Golden pins the file for a two-provider set, byte for
// byte: each entry names its provider's chat API, an empty name is the
// id, and the same set in another order gives the same bytes.
func TestModelsFile_Golden(t *testing.T) {
	entries := testEntries()
	for _, order := range [][]ModelEntry{entries, {entries[1], entries[0]}} {
		got, err := ModelsFile(order)
		if err != nil {
			t.Fatalf("ModelsFile = %v", err)
		}
		if string(got) != goldenModelsFile {
			t.Errorf("ModelsFile =\n%s\nwant\n%s", got, goldenModelsFile)
		}
	}
	google := ModelEntry{
		Provider: ProviderGoogle, ID: "gemini-next-pro", ContextWindow: 1_048_576,
		Levels: []string{"low", "medium", "high"}, DefaultLevel: "medium",
		Prices: ModelPrices{Input: 1.25, Output: 10},
	}
	got, err := ModelsFile([]ModelEntry{google})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), `"api": "google-generative-ai"`) {
		t.Errorf("a google entry names no google-generative-ai api:\n%s", got)
	}
}

// TestModelsFile_Refuses: nothing reaches the file that pi would misread,
// or that would shadow a model of the generated catalogue.
func TestModelsFile_Refuses(t *testing.T) {
	ok := testEntries()[1]
	tests := []struct {
		name string
		edit func(e *ModelEntry)
	}{
		{"an id the generated catalogue lists", func(e *ModelEntry) { e.ID = "claude-haiku-4-5" }},
		{"an unknown provider", func(e *ModelEntry) { e.Provider = "otherlab" }},
		{"a provider in another case", func(e *ModelEntry) { e.Provider = "Anthropic" }},
		{"no provider", func(e *ModelEntry) { e.Provider = "" }},
		{"a provider served through two APIs", func(e *ModelEntry) { e.Provider = "openrouter" }},
		{"a provider pi takes no key for", func(e *ModelEntry) { e.Provider = ProviderOpenAICodex }},
		{"a zero input price", func(e *ModelEntry) { e.Prices.Input = 0 }},
		{"a negative input price", func(e *ModelEntry) { e.Prices.Input = -3 }},
		{"a zero output price", func(e *ModelEntry) { e.Prices.Output = 0 }},
		{"an infinite output price", func(e *ModelEntry) { e.Prices.Output = math.Inf(1) }},
		{"a NaN input price", func(e *ModelEntry) { e.Prices.Input = math.NaN() }},
		{"a negative cache-read price", func(e *ModelEntry) { e.Prices.CacheRead = -0.1 }},
		{"a negative cache-write price", func(e *ModelEntry) { e.Prices.CacheWrite = -1 }},
		{"no level kept", func(e *ModelEntry) { e.Levels = nil }},
		{"an empty level list", func(e *ModelEntry) { e.Levels = []string{} }},
		{"a level pi does not have", func(e *ModelEntry) { e.Levels = []string{"low", "ultra"} }},
		{"levels out of pi's order", func(e *ModelEntry) { e.Levels = []string{"high", "low"} }},
		{"a level twice", func(e *ModelEntry) { e.Levels = []string{"low", "low", "high"} }},
		{"a default level not kept", func(e *ModelEntry) { e.DefaultLevel = "medium" }},
		{"no default level", func(e *ModelEntry) { e.DefaultLevel = "" }},
		{"a context window too small", func(e *ModelEntry) { e.ContextWindow = 1023 }},
		{"a context window too large", func(e *ModelEntry) { e.ContextWindow = 10_000_001 }},
		{"an id starting with a slash", func(e *ModelEntry) { e.ID = "/claude-next" }},
		{"an id ending with a slash", func(e *ModelEntry) { e.ID = "claude-next/" }},
		{"an id with a parent segment", func(e *ModelEntry) { e.ID = "claude/../next" }},
		{"an id with a space", func(e *ModelEntry) { e.ID = "claude next" }},
		{"an id of 129 characters", func(e *ModelEntry) { e.ID = strings.Repeat("a", 129) }},
		{"an empty id", func(e *ModelEntry) { e.ID = "" }},
		{"a name that makes the file too large", func(e *ModelEntry) { e.Name = strings.Repeat("n", MaxModelsFileBytes) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := ok
			e.Levels = slices.Clone(ok.Levels)
			tt.edit(&e)
			if got, err := ModelsFile([]ModelEntry{testEntries()[0], e}); !errors.Is(err, ErrModelsFile) {
				t.Errorf("ModelsFile = %q, %v; want ErrModelsFile", got, err)
			}
		})
	}
	if got, err := ModelsFile(nil); !errors.Is(err, ErrModelsFile) {
		t.Errorf("ModelsFile(nil) = %q, %v; want ErrModelsFile", got, err)
	}
	if got, err := ModelsFile([]ModelEntry{ok, ok}); !errors.Is(err, ErrModelsFile) {
		t.Errorf("ModelsFile(the same model twice) = %q, %v; want ErrModelsFile", got, err)
	}
	// An id the catalogue lists under another provider shadows nothing.
	other := ok
	other.Provider, other.ID = ProviderGoogle, "claude-haiku-4-5"
	if _, err := ModelsFile([]ModelEntry{other}); err != nil {
		t.Errorf("ModelsFile(google/claude-haiku-4-5) = %v, want it declared", err)
	}
}

// TestModelsFile_OpenedProvider: a model added to every opened provider pi
// serves through one API is declared on that API, under an id that names
// its maker in either case; the two pi serves through two APIs are refused,
// saying so.
func TestModelsFile_OpenedProvider(t *testing.T) {
	declared, refused := 0, 0
	for _, p := range modelcatalog.PiCatalog().Providers {
		if _, keyed := KeyEnvName(p.ID); !keyed {
			continue
		}
		e := testEntries()[0]
		e.Provider, e.ID = p.ID, "some-maker/Large-Next.2"
		raw, err := ModelsFile([]ModelEntry{e})
		if p.API == nil {
			refused++
			if !errors.Is(err, ErrModelsFile) || !strings.Contains(err.Error(), "more than one API") {
				t.Errorf("ModelsFile(%s) = %q, %v; want a refusal naming its two APIs", p.ID, raw, err)
			}
			continue
		}
		declared++
		if err != nil {
			t.Errorf("ModelsFile(%s) = %v, want it declared", p.ID, err)
			continue
		}
		var doc modelsFileDoc
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		if models := doc.Providers[p.ID].Models; len(models) != 1 || models[0].ID != e.ID || models[0].API != *p.API {
			t.Errorf("%s declares %+v, want %s on %s", p.ID, models, e.ID, *p.API)
		}
	}
	if declared == 0 || refused == 0 {
		t.Errorf("%d providers declared and %d refused; the catalogue should hold both", declared, refused)
	}
}

// TestModelsFile_NeverAKeyHeaderOrURL: the file's own types name exactly
// the keys that declare a model on a built-in provider, so no key, header,
// base URL, compat setting or OAuth can be written, whatever the entries
// hold: pi runs an apiKey or header value starting with "!" and reads one
// starting with "$" from its environment, and a base URL sends the keys
// elsewhere.
func TestModelsFile_NeverAKeyHeaderOrURL(t *testing.T) {
	names := map[string]bool{}
	var walk func(reflect.Type)
	walk = func(typ reflect.Type) {
		switch typ.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Map:
			walk(typ.Elem())
		case reflect.Struct:
			for i := range typ.NumField() {
				f := typ.Field(i)
				name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
				if name == "" || name == "-" {
					t.Errorf("%s.%s has no JSON name", typ.Name(), f.Name)
				}
				names[name] = true
				walk(f.Type)
			}
		}
	}
	walk(reflect.TypeFor[modelsFileDoc]())
	want := []string{"api", "cacheRead", "cacheWrite", "contextWindow", "cost", "id", "input", "models", "name", "output", "providers", "reasoning", "thinkingLevelMap"}
	var got []string
	for n := range names {
		got = append(got, n)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("the models file's keys are %v, want exactly %v", got, want)
	}
	// What the file holds, beside the keys its types name, is the
	// providers' ids and the level names of thinkingLevelMap: none of pi's
	// keys that carry a credential or an endpoint.
	data, err := ModelsFile(testEntries())
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"apiKey", "headers", "baseUrl", "authHeader", "compat", "oauth", "modelOverrides", "env", "!", "$"} {
		if strings.Contains(string(data), forbidden) {
			t.Errorf("the models file holds %q:\n%s", forbidden, data)
		}
	}
}

// TestModelsFile_ThinkingLevelMap: a kept level from off to high is left
// out, xhigh and max kept are mapped to their own name, every level not
// kept is null; reasoning is false only for off alone.
func TestModelsFile_ThinkingLevelMap(t *testing.T) {
	null := (*string)(nil)
	name := func(s string) *string { return &s }
	tests := []struct {
		name      string
		levels    []string
		want      map[string]*string
		reasoning bool
	}{
		{"off alone", []string{"off"}, map[string]*string{
			"minimal": null, "low": null, "medium": null, "high": null, "xhigh": null, "max": null,
		}, false},
		{"every level", []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}, map[string]*string{
			"xhigh": name("xhigh"), "max": name("max"),
		}, true},
		{"off to high", []string{"off", "minimal", "low", "medium", "high"}, map[string]*string{
			"xhigh": null, "max": null,
		}, true},
		{"minimal to xhigh", []string{"minimal", "low", "medium", "high", "xhigh"}, map[string]*string{
			"off": null, "xhigh": name("xhigh"), "max": null,
		}, true},
		{"max alone", []string{"max"}, map[string]*string{
			"off": null, "minimal": null, "low": null, "medium": null, "high": null, "xhigh": null, "max": name("max"),
		}, true},
		{"off and max", []string{"off", "max"}, map[string]*string{
			"minimal": null, "low": null, "medium": null, "high": null, "xhigh": null, "max": name("max"),
		}, true},
		{"medium alone", []string{"medium"}, map[string]*string{
			"off": null, "minimal": null, "low": null, "high": null, "xhigh": null, "max": null,
		}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := testEntries()[1]
			e.Levels, e.DefaultLevel = tt.levels, tt.levels[0]
			data, err := ModelsFile([]ModelEntry{e})
			if err != nil {
				t.Fatal(err)
			}
			var doc struct {
				Providers map[string]struct {
					Models []struct {
						Reasoning        bool               `json:"reasoning"`
						ThinkingLevelMap map[string]*string `json:"thinkingLevelMap"`
					} `json:"models"`
				} `json:"providers"`
			}
			if err := json.Unmarshal(data, &doc); err != nil {
				t.Fatal(err)
			}
			m := doc.Providers[ProviderAnthropic].Models[0]
			if !reflect.DeepEqual(m.ThinkingLevelMap, tt.want) {
				t.Errorf("thinkingLevelMap = %s, want %v", show(m.ThinkingLevelMap), show(tt.want))
			}
			if m.Reasoning != tt.reasoning {
				t.Errorf("reasoning = %v, want %v", m.Reasoning, tt.reasoning)
			}
		})
	}
}

func show(m map[string]*string) string {
	parts := make([]string, 0, len(m))
	for _, l := range thinkingLevels {
		v, ok := m[l]
		switch {
		case !ok:
		case v == nil:
			parts = append(parts, l+":null")
		default:
			parts = append(parts, l+":"+*v)
		}
	}
	return "{" + strings.Join(parts, " ") + "}"
}
