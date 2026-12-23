package piruntime

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
)

// ModelsFileName is the name of pi's models file in its agent directory:
// pi reads it at start as the models it may select beside its built-in
// ones (technical plan §45.3).
const ModelsFileName = "models.json"

// MaxModelsFileBytes bounds a models file: ModelsFile refuses a set whose
// file is larger, and the sandbox agent reads no more of one it checks.
// It is far above the file of the models one deployment adds.
const MaxModelsFileBytes = 4 << 20

// thinkingLevels is pi's thinking levels, lowest first: pi-ai's own order,
// the one getSupportedThinkingLevels returns them in.
var thinkingLevels = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

// ThinkingLevels returns pi's thinking levels, lowest first.
func ThinkingLevels() []string { return slices.Clone(thinkingLevels) }

// optInLevels are the levels pi offers a model only when its
// thinkingLevelMap maps them to a string; every other level is offered
// unless mapped to null.
var optInLevels = []string{"xhigh", "max"}

// The bounds of a declared model's context window, in tokens.
const (
	MinModelContextWindow = 1024
	MaxModelContextWindow = 10_000_000
)

// maxModelIDChars bounds a declared model's id.
const maxModelIDChars = 128

// modelIDPattern is the shape of a declared model's id, with
// maxModelIDChars: segments split by "/", as an aggregator names a maker's
// model, each starting with a letter or a digit, so none is empty, "." or
// "..", and nothing a shell reads. A turn names the model
// "<provider>/<id>", whose provider ends at the first "/".
var modelIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*(/[A-Za-z0-9][A-Za-z0-9._:-]*)*$`)

// ModelEntry is one model added in Settings (technical plan §45.3), as the sandbox
// agent declares it to pi: the closed set of facts its models-file entry
// is built from. Nothing else reaches the file, so no field here can carry
// a key, a header, a base URL or a command: pi keeps the provider's own
// endpoint and authentication for a model added to a built-in provider.
type ModelEntry struct {
	// Provider is a provider pi takes an API key for (KeyEnvName), whose
	// chat models pi serves through one API.
	Provider string
	// ID is the model's id at the provider, one the generated catalogue
	// does not list for Provider.
	ID string
	// Name is its display name; empty is its id.
	Name string
	// Levels are the thinking levels it is offered at, in pi's order
	// (ThinkingLevels), at least one. Every other level is hidden.
	Levels []string
	// DefaultLevel is the level a turn naming none runs at, one of
	// Levels.
	DefaultLevel string
	// ContextWindow is its context window in tokens, from
	// MinModelContextWindow to MaxModelContextWindow.
	ContextWindow int
	// Prices are its base prices, in USD per million tokens.
	Prices ModelPrices
}

// ModelPrices are a declared model's base prices, in USD per million
// tokens: input and output above zero, the cache prices zero or more.
type ModelPrices struct {
	Input, Output, CacheRead, CacheWrite float64
}

// ErrModelsFile wraps every refusal of ModelsFile.
var ErrModelsFile = errors.New("piruntime: a declared model is refused")

// The models file's own shape: exactly the keys of pi's models.json that
// declare a model on a built-in provider. No type here has a field for an
// API key, a header, a base URL, compat settings or OAuth, so ModelsFile
// cannot write one whatever it is given (TestModelsFile_NeverAKeyHeaderOrURL).
type (
	modelsFileDoc struct {
		Providers map[string]modelsFileProvider `json:"providers"`
	}
	modelsFileProvider struct {
		Models []modelsFileModel `json:"models"`
	}
	modelsFileModel struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		API       string `json:"api"`
		Reasoning bool   `json:"reasoning"`
		// ThinkingLevelMap hides every level the model is not offered at
		// (null) and offers xhigh and max, when kept, under their own
		// name; a kept level from off to high is left out, pi then using
		// the provider's own value for it.
		ThinkingLevelMap map[string]*string `json:"thinkingLevelMap"`
		ContextWindow    int                `json:"contextWindow"`
		Cost             modelsFileCost     `json:"cost"`
	}
	modelsFileCost struct {
		Input      float64 `json:"input"`
		Output     float64 `json:"output"`
		CacheRead  float64 `json:"cacheRead"`
		CacheWrite float64 `json:"cacheWrite"`
	}
)

// ModelsFile returns the models.json declaring entries to pi, the same
// bytes for the same set in any order: providers and models sorted by id.
// Each entry names its provider's chat API, as the generated catalogue
// records it, since pi otherwise takes the provider's first chat model's.
// It refuses no entry at all, a provider pi takes no API key for or whose
// chat models use more than one API, an id the generated catalogue lists for its provider (a models-file entry with a
// built-in id replaces that model, at the entry's prices), an id outside
// its pattern or declared twice, levels that are empty, unknown or out of
// pi's order, a default level not among them, a context window outside
// its bounds, an input or output price not above zero or a cache price
// below zero, and a set whose file would exceed MaxModelsFileBytes.
func ModelsFile(entries []ModelEntry) ([]byte, error) {
	if len(entries) == 0 {
		return nil, fmt.Errorf("%w: no model to declare", ErrModelsFile)
	}
	doc := modelsFileDoc{Providers: map[string]modelsFileProvider{}}
	seen := map[string]bool{}
	for _, e := range entries {
		m, err := fileModel(e)
		if err != nil {
			return nil, err
		}
		key := e.Provider + "/" + e.ID
		if seen[key] {
			return nil, fmt.Errorf("%w: %s is declared twice", ErrModelsFile, key)
		}
		seen[key] = true
		p := doc.Providers[e.Provider]
		p.Models = append(p.Models, m)
		doc.Providers[e.Provider] = p
	}
	for id, p := range doc.Providers {
		slices.SortFunc(p.Models, func(a, b modelsFileModel) int { return strings.Compare(a.ID, b.ID) })
		doc.Providers[id] = p
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrModelsFile, err)
	}
	if buf.Len() > MaxModelsFileBytes {
		return nil, fmt.Errorf("%w: the models file would be %d bytes, above %d", ErrModelsFile, buf.Len(), MaxModelsFileBytes)
	}
	return buf.Bytes(), nil
}

// fileModel checks e and returns its models-file entry.
func fileModel(e ModelEntry) (modelsFileModel, error) {
	key := e.Provider + "/" + e.ID
	_, keyed := KeyEnvName(e.Provider)
	api, one := modelcatalog.PiProviderAPI(e.Provider)
	switch {
	case !keyed:
		return modelsFileModel{}, fmt.Errorf("%w: pi takes no API key for provider %q", ErrModelsFile, e.Provider)
	case !one:
		return modelsFileModel{}, fmt.Errorf("%w: pi serves provider %q through more than one API, so which one %s speaks is not known", ErrModelsFile, e.Provider, key)
	case len(e.ID) > maxModelIDChars || !modelIDPattern.MatchString(e.ID):
		return modelsFileModel{}, fmt.Errorf("%w: model id %q does not match %s", ErrModelsFile, e.ID, modelIDPattern)
	}
	if _, listed := modelcatalog.PiDefaultLevel(e.Provider, e.ID); listed {
		return modelsFileModel{}, fmt.Errorf("%w: %s is in pi's generated catalogue, which an entry must never replace", ErrModelsFile, key)
	}
	levelMap, err := thinkingLevelMap(key, e.Levels)
	if err != nil {
		return modelsFileModel{}, err
	}
	switch {
	case !slices.Contains(e.Levels, e.DefaultLevel):
		return modelsFileModel{}, fmt.Errorf("%w: %s: default level %q is not among its levels %v", ErrModelsFile, key, e.DefaultLevel, e.Levels)
	case e.ContextWindow < MinModelContextWindow || e.ContextWindow > MaxModelContextWindow:
		return modelsFileModel{}, fmt.Errorf("%w: %s: context window %d is outside %d to %d", ErrModelsFile, key, e.ContextWindow, MinModelContextWindow, MaxModelContextWindow)
	case !positive(e.Prices.Input) || !positive(e.Prices.Output):
		return modelsFileModel{}, fmt.Errorf("%w: %s: input %v and output %v must both be priced above zero", ErrModelsFile, key, e.Prices.Input, e.Prices.Output)
	case !price(e.Prices.CacheRead) || !price(e.Prices.CacheWrite):
		return modelsFileModel{}, fmt.Errorf("%w: %s: cache prices %v and %v must be zero or more", ErrModelsFile, key, e.Prices.CacheRead, e.Prices.CacheWrite)
	}
	name := e.Name
	if name == "" {
		name = e.ID
	}
	return modelsFileModel{
		ID:   e.ID,
		Name: name,
		API:  api,
		// pi offers "off" alone to a model without reasoning, whatever
		// its map says.
		Reasoning:        !slices.Equal(e.Levels, []string{"off"}),
		ThinkingLevelMap: levelMap,
		ContextWindow:    e.ContextWindow,
		Cost: modelsFileCost{
			Input: e.Prices.Input, Output: e.Prices.Output,
			CacheRead: e.Prices.CacheRead, CacheWrite: e.Prices.CacheWrite,
		},
	}, nil
}

// thinkingLevelMap checks levels (at least one, each pi's, in pi's order,
// none twice) and returns the map that offers exactly them: every other
// level null, xhigh and max mapped to their own name when kept (the one
// value pi-ai 1.8.0's own data ever gives either), the rest left out.
func thinkingLevelMap(key string, levels []string) (map[string]*string, error) {
	if len(levels) == 0 {
		return nil, fmt.Errorf("%w: %s declares no thinking level", ErrModelsFile, key)
	}
	last := -1
	for _, l := range levels {
		i := slices.Index(thinkingLevels, l)
		if i < 0 {
			return nil, fmt.Errorf("%w: %s: %q is not one of pi's levels %v", ErrModelsFile, key, l, thinkingLevels)
		}
		if i <= last {
			return nil, fmt.Errorf("%w: %s: levels %v are not in pi's order %v", ErrModelsFile, key, levels, thinkingLevels)
		}
		last = i
	}
	out := map[string]*string{}
	for _, l := range thinkingLevels {
		switch {
		case !slices.Contains(levels, l):
			out[l] = nil
		case slices.Contains(optInLevels, l):
			name := l
			out[l] = &name
		}
	}
	return out, nil
}

func positive(n float64) bool { return n > 0 && !math.IsInf(n, 0) && !math.IsNaN(n) }

func price(n float64) bool { return n >= 0 && !math.IsInf(n, 0) && !math.IsNaN(n) }
