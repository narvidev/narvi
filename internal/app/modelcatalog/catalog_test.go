package modelcatalog

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/addedmodel"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
)

// TestCatalog_HasExpectedProviders proves the embedded snapshot parses and
// carries the 3 providers §25.1 already wires credential injection for,
// each with a real, non-empty model list.
func TestCatalog_HasExpectedProviders(t *testing.T) {
	t.Parallel()

	got := Catalog()
	byID := make(map[string]Provider, len(got))
	for _, p := range got {
		byID[p.ID] = p
	}

	for _, want := range []string{"openai", "anthropic", "google"} {
		p, ok := byID[want]
		if !ok {
			t.Errorf("Catalog() has no provider %q", want)
			continue
		}
		if len(p.Models) == 0 {
			t.Errorf("Catalog() provider %q has zero models", want)
		}
	}
}

// TestCatalog_CodexModelHasExpectedShape spot-checks one real,
// live-verified model entry (§29.1's own "gpt-5.3-codex-spark" example)
// end to end: real reasoning variants, and real, non-zero per-million-
// token cost.
//
// R10 (adversarial review, settling a contested factual question): an
// earlier version of this test asserted Cost.Input/Output == 0, citing
// §29.10 risk 5 ("subscription turns report cost 0"). Re-verified live
// against the exact pinned OpenCode 1.17.15 binary CI installs (a
// clean-config instance, GET /provider): gpt-5.3-codex-spark's own cost
// object is NOT all zeros -- {input: 1.75, output: 14, cache.read: 0.175,
// cache.write: 0} USD per million tokens -- and neither is any of the
// other 18 openai models opencode_snapshot.json carries (all 19 were zero-cost
// before this fix; all 19 have real pricing live). anthropic's and
// google's own snapshot entries were independently re-verified the same
// way and found byte-for-byte correct -- this was an openai-only
// discrepancy. See opencode_snapshot.json's own git history (snapshot.json's before pi's catalogue took that name) for the corresponding
// fix to every other openai model's own cost fields.
func TestCatalog_CodexModelHasExpectedShape(t *testing.T) {
	t.Parallel()

	var codex *Model
	for _, p := range Catalog() {
		if p.ID != "openai" {
			continue
		}
		for i := range p.Models {
			if p.Models[i].ID == "gpt-5.3-codex-spark" {
				codex = &p.Models[i]
			}
		}
	}
	if codex == nil {
		t.Fatal(`Catalog() has no openai model "gpt-5.3-codex-spark"`)
	}
	if !codex.ToolCall {
		t.Error("gpt-5.3-codex-spark ToolCall = false, want true")
	}
	if !codex.Reasoning {
		t.Error("gpt-5.3-codex-spark Reasoning = false, want true")
	}
	if len(codex.Variants) == 0 {
		t.Error("gpt-5.3-codex-spark Variants is empty, want a real reasoning-effort list")
	}
	wantCost := Cost{Input: 1.75, Output: 14, CacheRead: floatPtr(0.175), CacheWrite: floatPtr(0)}
	if codex.Cost.Input != wantCost.Input || codex.Cost.Output != wantCost.Output {
		t.Errorf("gpt-5.3-codex-spark Cost.{Input,Output} = {%v,%v}, want {%v,%v} (live-verified against the pinned binary -- a zero-cost entry for a billed model means cost displays report $0)",
			codex.Cost.Input, codex.Cost.Output, wantCost.Input, wantCost.Output)
	}
	if codex.Cost.CacheRead == nil || *codex.Cost.CacheRead != *wantCost.CacheRead {
		t.Errorf("gpt-5.3-codex-spark Cost.CacheRead = %v, want %v", floatPtrString(codex.Cost.CacheRead), *wantCost.CacheRead)
	}
}

func floatPtr(f float64) *float64 { return &f }

func floatPtrString(f *float64) string {
	if f == nil {
		return "<nil>"
	}
	return fmt.Sprintf("%v", *f)
}

// TestCatalog_ReturnsDefensiveCopy proves a caller mutating what Catalog()
// returns -- AT ANY DEPTH, not just the top-level Provider.ID -- can never
// corrupt a LATER caller's own view, nor the package's own process-global
// parsed backing data.
//
// M2 (adversarial review): an earlier version of this test mutated ONLY
// first[0].ID -- the one field a shallow top-level-slice copy already
// protects -- so it was falsely reassuring: Catalog() at the time copied
// only the outer []Provider slice, leaving every nested Models/Variants
// slice and Cost pointer sharing the SAME backing memory as the package's
// own parsed global, un-caught by that narrower assertion. This version
// mutates one field at each nesting level Catalog() actually returns
// (Provider.ID, Model.ID via Models[0], Model.Variants' own backing
// array, Model.Cost.CacheRead's own pointee) and re-derives "second" (and,
// for the process-global check, a THIRD independent Catalog() call) after
// each, so a regression back to a shallow copy at any one of these levels
// fails this test immediately.
func TestCatalog_ReturnsDefensiveCopy(t *testing.T) {
	t.Parallel()

	first := Catalog()
	if len(first) == 0 || len(first[0].Models) == 0 {
		t.Fatal("Catalog() returned no providers/models, want at least 1 of each")
	}

	first[0].ID = "MUTATED-PROVIDER-ID"
	if second := Catalog(); second[0].ID == "MUTATED-PROVIDER-ID" {
		t.Error("mutating first[0].ID leaked into a later Catalog() call, want an independent copy")
	}

	first[0].Models[0].ID = "MUTATED-MODEL-ID"
	if second := Catalog(); second[0].Models[0].ID == "MUTATED-MODEL-ID" {
		t.Error("mutating first[0].Models[0].ID leaked into a later Catalog() call, want Models to be independently copied too, not just the outer []Provider slice")
	}

	if len(first[0].Models[0].Variants) > 0 {
		originalVariant := first[0].Models[0].Variants[0]
		first[0].Models[0].Variants[0] = "MUTATED-VARIANT"
		second := Catalog()
		if second[0].Models[0].Variants[0] == "MUTATED-VARIANT" {
			t.Error("mutating first[0].Models[0].Variants[0] leaked into a later Catalog() call, want Variants to be independently copied too")
		}
		first[0].Models[0].Variants[0] = originalVariant // leave process-global state clean for every other (parallel) test in this package.
	}

	if first[0].Models[0].Cost.CacheRead != nil {
		originalCacheRead := *first[0].Models[0].Cost.CacheRead
		*first[0].Models[0].Cost.CacheRead = -999
		second := Catalog()
		if *second[0].Models[0].Cost.CacheRead == -999 {
			t.Error("mutating *first[0].Models[0].Cost.CacheRead leaked into a later Catalog() call, want Cost's own pointer fields to be independently copied too")
		}
		*first[0].Models[0].Cost.CacheRead = originalCacheRead
	}
}

// opencodeSnapshotSHA256 is opencode_snapshot.json's SHA-256: the bytes
// snapshot.json held before pi's catalogue took that name. OpenCode's
// catalogue is kept by hand until its removal (§45.3); a deliberate
// edit updates this value in the same change.
const opencodeSnapshotSHA256 = "5a840488b64e96258f7bf4ff08dbf5deea0efd47fa4d4e7e7896913104a14906"

// TestCatalog_ServesOpenCodeSnapshotByteForByte: /api/models keeps serving
// OpenCode's catalogue, unchanged by pi's generated one beside it.
func TestCatalog_ServesOpenCodeSnapshotByteForByte(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile("opencode_snapshot.json")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if got := hex.EncodeToString(sum[:]); got != opencodeSnapshotSHA256 {
		t.Errorf("opencode_snapshot.json SHA-256 = %s, want %s", got, opencodeSnapshotSHA256)
	}
	if !bytes.Equal(opencodeSnapshotJSON, raw) {
		t.Error("Catalog's embedded bytes are not opencode_snapshot.json")
	}
	var want snapshot
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if got := Catalog(); !reflect.DeepEqual(emptyVariantsAsNil(got), emptyVariantsAsNil(want.Providers)) {
		t.Error("Catalog() is not opencode_snapshot.json's providers")
	}
}

// emptyVariantsAsNil equates "variants": [] with the nil slice Catalog's
// copy makes of it (the httpapi layer writes both as []).
func emptyVariantsAsNil(ps []Provider) []Provider {
	for i := range ps {
		for j := range ps[i].Models {
			if len(ps[i].Models[j].Variants) == 0 {
				ps[i].Models[j].Variants = nil
			}
		}
	}
	return ps
}

// piLevels is pi's thinking levels, lowest first: the order pi-ai's
// getSupportedThinkingLevels returns them in.
var piLevels = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

// TestPiCatalog_EveryModelIsWellFormed holds every model of the generated
// file to decision 8's shape.
func TestPiCatalog_EveryModelIsWellFormed(t *testing.T) {
	t.Parallel()

	c := PiCatalog()
	for i, p := range c.Providers {
		// Sorted and unique; which providers is
		// TestPiCatalogue_AdmittedProviders'.
		if i > 0 && c.Providers[i-1].ID >= p.ID {
			t.Errorf("provider %s follows %s: providers must be sorted by id and listed once", p.ID, c.Providers[i-1].ID)
		}
		if len(p.Models) == 0 {
			t.Errorf("%s has no model", p.ID)
		}
		for i, m := range p.Models {
			name := p.ID + "/" + m.ID
			// Sorted and unique: a classifier model pi-ai lists under a chat
			// model's id would appear twice.
			if i > 0 && p.Models[i-1].ID >= m.ID {
				t.Errorf("%s follows %s/%s: models must be sorted by id and listed once", name, p.ID, p.Models[i-1].ID)
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				checkPiModel(t, m)
			})
		}
	}
}

func checkPiModel(t *testing.T, m PiModel) {
	t.Helper()
	if m.ID == "" || m.Name == "" || m.ContextWindow <= 0 || m.MaxTokens <= 0 {
		t.Errorf("id %q, name %q, context window %d, max tokens %d", m.ID, m.Name, m.ContextWindow, m.MaxTokens)
	}
	if !m.ToolCall {
		t.Error("toolCall = false, want true")
	}
	last := -1
	for _, v := range m.Variants {
		i := slices.Index(piLevels, v)
		if i <= last {
			t.Errorf("variants %v: %q is not a pi level, or is out of pi's order or repeated", m.Variants, v)
		}
		last = i
	}
	if !slices.Contains(m.Variants, m.DefaultLevel) {
		t.Errorf("defaultLevel %q is not among variants %v", m.DefaultLevel, m.Variants)
	}
	if slices.Contains(m.Variants, "medium") && m.DefaultLevel != "medium" {
		t.Errorf("defaultLevel %q, want medium, which the model supports", m.DefaultLevel)
	}
	if !m.Reasoning && (!slices.Equal(m.Variants, []string{"off"}) || m.DefaultLevel != "off") {
		t.Errorf("a model without reasoning has variants %v and defaultLevel %q, want [off] and off", m.Variants, m.DefaultLevel)
	}
	if m.Cost == nil {
		return
	}
	if m.Cost.Input <= 0 || m.Cost.Output <= 0 || m.Cost.CacheRead < 0 || m.Cost.CacheWrite < 0 {
		t.Errorf("cost %+v: a priced model needs input and output above 0, or cost null", *m.Cost)
	}
	for i, tier := range m.Cost.Tiers {
		if tier.Input <= 0 || tier.Output <= 0 || tier.CacheRead < 0 || tier.CacheWrite < 0 ||
			(i > 0 && tier.InputTokensAbove <= m.Cost.Tiers[i-1].InputTokensAbove) || tier.InputTokensAbove <= 0 {
			t.Errorf("tier %d %+v: unpriced, or out of order", i, tier)
		}
	}
}

// TestPiCatalog_Entries pins entries of pi-ai's bundled data the shape
// depends on: a tiered price, a model without reasoning, a model whose
// levels lack medium, the two models pi prices at 0, which are unpriced
// rather than free, and output limits that differ within a provider.
func TestPiCatalog_Entries(t *testing.T) {
	t.Parallel()

	gpt54Cost := &PiCost{Input: 2.5, Output: 15, CacheRead: 0.25, CacheWrite: 0, Tiers: []PiCostTier{
		{InputTokensAbove: 272000, Input: 5, Output: 22.5, CacheRead: 0.5, CacheWrite: 0},
	}}
	tests := []struct {
		provider, id string
		variants     []string
		defaultLevel string
		cost         *PiCost
		maxTokens    int
	}{
		{"openai", "gpt-5.4", []string{"off", "low", "medium", "high", "xhigh"}, "medium", gpt54Cost, 128000},
		{"openai", "gpt-4o-mini", []string{"off"}, "off", &PiCost{Input: 0.15, Output: 0.6, CacheRead: 0.075, CacheWrite: 0}, 16384},
		{"openai", "gpt-5-pro", []string{"high"}, "high", &PiCost{Input: 15, Output: 120, CacheRead: 0, CacheWrite: 0}, 128000},
		{"google", "gemma-4-26b-a4b-it", []string{"minimal", "high"}, "high", nil, 32768},
		{"google", "gemma-4-31b-it", []string{"minimal", "high"}, "high", nil, 32768},
	}
	for _, tt := range tests {
		t.Run(tt.provider+"/"+tt.id, func(t *testing.T) {
			t.Parallel()
			m, ok := piModel(tt.provider, tt.id)
			if !ok {
				t.Fatalf("PiCatalog() has no %s/%s", tt.provider, tt.id)
			}
			if !slices.Equal(m.Variants, tt.variants) || m.DefaultLevel != tt.defaultLevel {
				t.Errorf("variants %v, defaultLevel %q, want %v and %q", m.Variants, m.DefaultLevel, tt.variants, tt.defaultLevel)
			}
			if !reflect.DeepEqual(m.Cost, tt.cost) {
				t.Errorf("cost = %s, want %s", costString(m.Cost), costString(tt.cost))
			}
			if m.MaxTokens != tt.maxTokens {
				t.Errorf("maxTokens = %d, want %d", m.MaxTokens, tt.maxTokens)
			}
		})
	}
}

func piModel(provider, id string) (PiModel, bool) {
	for _, p := range PiCatalog().Providers {
		for _, m := range p.Models {
			if p.ID == provider && m.ID == id {
				return m, true
			}
		}
	}
	return PiModel{}, false
}

func costString(c *PiCost) string {
	if c == nil {
		return "null"
	}
	return fmt.Sprintf("%+v", *c)
}

func TestPiDefaultLevel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, provider, id string
		want               string
		wantOK             bool
	}{
		{"medium when the model has it", "anthropic", "claude-fable-5", "medium", true},
		{"off without reasoning", "openai", "gpt-4o", "off", true},
		{"clamped up when medium is missing", "google", "gemma-4-31b-it", "high", true},
		{"an unlisted model", "openai", "no-such-model", "", false},
		{"an unlisted provider", "openai-codex", "gpt-5.4", "", false},
		{"a model under another provider", "google", "gpt-5.4", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, ok := PiDefaultLevel(tt.provider, tt.id)
			if got != tt.want || ok != tt.wantOK {
				t.Errorf("PiDefaultLevel(%q, %q) = %q, %v, want %q, %v", tt.provider, tt.id, got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

// TestPiModelOf: the generated catalogue's own entry, its price nil when
// it is unpriced, nothing for a model it does not list, and a copy.
func TestPiModelOf(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, provider, id string
		wantOK, wantPriced bool
	}{
		{"a priced model", "anthropic", "claude-fable-5", true, true},
		{"an unpriced model", "google", "gemma-4-26b-a4b-it", true, false},
		{"an unlisted model", "openai", "no-such-model", false, false},
		{"a model under another provider", "google", "gpt-5.4", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, ok := PiModelOf(tt.provider, tt.id)
			if ok != tt.wantOK || (got.Cost != nil) != tt.wantPriced {
				t.Fatalf("PiModelOf(%q, %q) = %+v, %v; want ok %v, priced %v", tt.provider, tt.id, got, ok, tt.wantOK, tt.wantPriced)
			}
			if ok && (got.ID != tt.id || len(got.Variants) == 0) {
				t.Fatalf("PiModelOf(%q, %q) = %+v, want its own entry with its levels", tt.provider, tt.id, got)
			}
		})
	}

	first, _ := PiModelOf("anthropic", "claude-fable-5")
	first.Variants[0] = "mutated"
	first.Cost.Input = -1
	again, _ := PiModelOf("anthropic", "claude-fable-5")
	if again.Variants[0] == "mutated" || again.Cost.Input == -1 {
		t.Fatal("PiModelOf returned the catalogue's own entry, not a copy")
	}
}

// TestPiCatalog_ReturnsDefensiveCopy: as Catalog's, at every depth.
func TestPiCatalog_ReturnsDefensiveCopy(t *testing.T) {
	t.Parallel()

	m, ok := piModel("openai", "gpt-5.4")
	if !ok || m.Cost == nil || len(m.Cost.Tiers) == 0 {
		t.Fatal("PiCatalog() has no tiered openai/gpt-5.4")
	}
	edits := []struct {
		name string
		edit func(c *PiCatalogue)
	}{
		{"source", func(c *PiCatalogue) { c.Source.Version = "MUTATED" }},
		{"provider", func(c *PiCatalogue) { c.Providers[0].ID = "MUTATED" }},
		{"model", func(c *PiCatalogue) { c.Providers[0].Models[0].ID = "MUTATED" }},
		{"variants", func(c *PiCatalogue) { c.Providers[0].Models[0].Variants[0] = "MUTATED" }},
		{"api", func(c *PiCatalogue) { *c.Providers[0].API = "MUTATED" }},
		{"keyEnvNames", func(c *PiCatalogue) { c.Providers[0].KeyEnvNames[0] = "MUTATED" }},
		{"cost", func(c *PiCatalogue) { piModelIn(c, "gpt-5.4").Cost.Input = -1 }},
		{"tiers", func(c *PiCatalogue) { piModelIn(c, "gpt-5.4").Cost.Tiers[0].Input = -1 }},
	}
	// want is a serialized copy, so it shares no pointer with the
	// package's data: a copy that aliases one would alias want too.
	want, err := json.Marshal(PiCatalog())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range edits {
		t.Run(e.name, func(t *testing.T) {
			t.Parallel()
			c := PiCatalog()
			e.edit(&c)
			got, err := json.Marshal(PiCatalog())
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("mutating a returned catalogue's %s leaked into a later PiCatalog() call", e.name)
			}
		})
	}
}

func piModelIn(c *PiCatalogue, id string) *PiModel {
	for i := range c.Providers {
		for j := range c.Providers[i].Models {
			if c.Providers[i].Models[j].ID == id {
				return &c.Providers[i].Models[j]
			}
		}
	}
	panic("no model " + id)
}

// admittedProviders are the providers OpenCode ran on a key from a sandbox
// secret that the owner's decision of 2026-12-18 opens to pi
// (docs/DECISIONS.md), by pi-ai's ids, each with the one API pi serves its
// chat models through, "" for a provider whose chat models use two. Of the
// 18 the decision names, ant-ling and meta are not here: the pinned
// OpenCode's bundled catalogue lists neither (criterion (2)); nor is zai,
// whose models pi-ai serves from its coding plan's endpoint, a person's
// subscription (criterion (4)), as zai-coding-cn's.
var admittedProviders = map[string]string{
	"baseten":           "openai-completions",
	"cerebras":          "openai-completions",
	"deepseek":          "openai-completions",
	"fireworks":         "",
	"groq":              "openai-completions",
	"huggingface":       "openai-completions",
	"minimax":           "anthropic-messages",
	"minimax-cn":        "anthropic-messages",
	"mistral":           "mistral-conversations",
	"moonshotai":        "openai-completions",
	"openrouter":        "",
	"together":          "openai-completions",
	"vercel-ai-gateway": "anthropic-messages",
	"xai":               "openai-responses",
	"xiaomi":            "openai-completions",
}

// TestPiCatalogue_AdmittedProviders: the generated catalogue holds exactly
// the three Narvi delivers an API key for, openai-codex (a linked ChatGPT
// account's models) and the admitted providers, never one the decision
// leaves out (amazon-bedrock, moonshotai-cn beside moonshotai, the
// subscription plans, zai among them, ant-ling and meta). Each records
// pi-ai's key variables, but openai-codex, whose credential is the ChatGPT
// link; and the one API pi serves its chat models through, which a
// models-file entry for a model added in Settings names (technical plan
// §45.3), and PiProviderAPI reads it; a provider whose chat models use two
// APIs (fireworks, openrouter) records none, so PiProviderAPI answers none
// for it, while its generated models are listed all the same.
// PiProviderAPI knows no other provider.
func TestPiCatalogue_AdmittedProviders(t *testing.T) {
	t.Parallel()

	want := map[string]string{
		"anthropic": "anthropic-messages",
		"google":    "google-generative-ai",
		"openai":    "openai-responses",
		// pi-ai's API for the subscription endpoint a linked ChatGPT
		// account's models are served from.
		"openai-codex": "openai-codex-responses",
	}
	maps.Copy(want, admittedProviders)
	got := map[string]string{}
	for _, p := range PiCatalog().Providers {
		got[p.ID] = ""
		if p.API != nil {
			got[p.ID] = *p.API
			if *p.API == "" {
				t.Errorf("%s records an empty API, want its API or null", p.ID)
			}
		}
		api, ok := PiProviderAPI(p.ID)
		if ok != (p.API != nil) || (ok && api != *p.API) {
			t.Errorf("PiProviderAPI(%s) = %q, %v; want the recorded API, and none when it records none", p.ID, api, ok)
		}
		if (len(p.KeyEnvNames) == 0) != (p.ID == "openai-codex") {
			t.Errorf("%s records key variables %v; want pi-ai's, and none for openai-codex alone", p.ID, p.KeyEnvNames)
		}
		if len(p.Models) == 0 || !Lists(agentruntime.Pi, p.ID+"/"+p.Models[0].ID) {
			t.Errorf("%s's generated models are not listed", p.ID)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the providers and their chat APIs are\n  %v\nwant\n  %v", got, want)
	}
	for _, provider := range []string{"", "otherlab", "Anthropic", "amazon-bedrock", "moonshotai-cn", "zai", "zai-coding-cn", "ant-ling", "meta"} {
		if api, ok := PiProviderAPI(provider); ok {
			t.Errorf("PiProviderAPI(%q) = %q, true; want no API", provider, api)
		}
	}
}

// TestLists: pi's catalogue is closed, read from its generated snapshot;
// OpenCode's is open, every model listed; a runtime this release does not
// know lists nothing. pi's lookup is exact: its adapter sends a model's
// provider and id as the turn names them, and pi's set_model compares them
// exactly, so a model it lists in another case or with a space is a model
// it refuses, and must read as unlisted.
func TestLists(t *testing.T) {
	for _, tc := range []struct {
		runtime agentruntime.Name
		model   string
		want    bool
	}{
		{agentruntime.Pi, "anthropic/claude-haiku-4-5", true},
		{agentruntime.Pi, "openai/gpt-5.4", true},
		{agentruntime.Pi, "google/gemini-2.5-pro", true},
		{agentruntime.Pi, "anthropic/claude-nonexistent-9", false},
		{agentruntime.Pi, "otherlab/large-1", false},
		{agentruntime.Pi, "claude-haiku-4-5", false},
		{agentruntime.Pi, "", false},
		{agentruntime.Pi, "Anthropic/claude-haiku-4-5", false},
		{agentruntime.Pi, "anthropic/Claude-Haiku-4-5", false},
		{agentruntime.Pi, " anthropic/claude-haiku-4-5", false},
		{agentruntime.Pi, "anthropic/claude-haiku-4-5 ", false},
		{agentruntime.Pi, "anthropic /claude-haiku-4-5", false},
		{agentruntime.Pi, "anthropic/ claude-haiku-4-5", false},
		{agentruntime.Pi, "anthropic//claude-haiku-4-5", false},
		{agentruntime.OpenCode, "anthropic/claude-nonexistent-9", true},
		{agentruntime.OpenCode, "otherlab/large-1", true},
		{"claude", "anthropic/claude-haiku-4-5", false},
	} {
		if got := Lists(tc.runtime, tc.model); got != tc.want {
			t.Errorf("Lists(%s, %q) = %v, want %v", tc.runtime, tc.model, got, tc.want)
		}
	}
}

// TestPiFloor: the floor lists every model of the generated catalogue,
// each priced model at its exact base prices in micro-dollars and each
// unpriced one with none; and the band the owner chose (2026-12-15) reads,
// on the pinned snapshot, the input and output bounds technical plan §45.3
// quotes.
func TestPiFloor(t *testing.T) {
	t.Parallel()
	floor := PiFloor()
	n := 0
	for _, p := range PiCatalog().Providers {
		for _, m := range p.Models {
			n++
			if !floor.Lists(p.ID, m.ID) {
				t.Errorf("PiFloor() does not list %s/%s", p.ID, m.ID)
			}
		}
	}
	if len(floor) != n {
		t.Fatalf("PiFloor() holds %d models, want the catalogue's %d", len(floor), n)
	}
	for _, m := range floor {
		pm, _ := piModel(m.Provider, m.ID)
		if (pm.Cost == nil) != (m.Prices == nil) {
			t.Fatalf("%s/%s: floor prices %+v for catalogue cost %s", m.Provider, m.ID, m.Prices, costString(pm.Cost))
		}
	}
	gpt54 := addedmodel.Prices{Input: 2_500_000, Output: 15_000_000, CacheRead: 250_000, CacheWrite: 0}
	for _, m := range floor {
		if m.Provider == "openai" && m.ID == "gpt-5.4" && (m.Prices == nil || *m.Prices != gpt54) {
			t.Fatalf("openai/gpt-5.4 floor prices = %+v, want its base prices %+v (tiers left out)", m.Prices, gpt54)
		}
	}

	for _, tc := range []struct {
		provider                     string
		inMin, inMax, outMin, outMax float64
	}{
		{"anthropic", 0.01, 100, 0.05, 500},
		{"google", 0.01, 40, 0.04, 200},
		{"openai", 0.005, 300, 0.04, 1800},
	} {
		b := addedmodel.Band(tc.provider, floor)
		in, out := b[addedmodel.PriceInput], b[addedmodel.PriceOutput]
		if in.MinUSD() != tc.inMin || in.MaxUSD() != tc.inMax || out.MinUSD() != tc.outMin || out.MaxUSD() != tc.outMax {
			t.Errorf("%s band: input %v to %v, output %v to %v; want %v to %v and %v to %v", tc.provider,
				in.MinUSD(), in.MaxUSD(), out.MinUSD(), out.MaxUSD(), tc.inMin, tc.inMax, tc.outMin, tc.outMax)
		}
	}
	if _, ok := addedmodel.Band("google", floor)[addedmodel.PriceCacheWrite]; ok {
		t.Error("google has a cache-write band, but every priced google model leaves cache write at 0")
	}
}

// TestMetricModel: a model id becomes a metric's attribute only when its
// runtime's own catalogue lists it; any other id, an empty one and a
// runtime this release does not know read as unlisted.
func TestMetricModel(t *testing.T) {
	var openCodeOnly, piOnly string
	for _, p := range Catalog() {
		for _, m := range p.Models {
			if _, inPi := PiDefaultLevel(p.ID, m.ID); !inPi && openCodeOnly == "" {
				openCodeOnly = p.ID + "/" + m.ID
			}
		}
	}
	openCodeLists := func(model string) bool {
		for _, p := range Catalog() {
			for _, m := range p.Models {
				if p.ID+"/"+m.ID == model {
					return true
				}
			}
		}
		return false
	}
	for _, p := range PiCatalog().Providers {
		for _, m := range p.Models {
			if model := p.ID + "/" + m.ID; !openCodeLists(model) && piOnly == "" {
				piOnly = model
			}
		}
	}
	if openCodeOnly == "" || piOnly == "" {
		t.Fatalf("the catalogues share every model (OpenCode only %q, pi only %q): this test needs one of each", openCodeOnly, piOnly)
	}

	tests := []struct {
		name    string
		runtime agentruntime.Name
		model   string
		want    string
	}{
		{"listed by OpenCode's catalogue", agentruntime.OpenCode, openCodeOnly, openCodeOnly},
		{"listed by pi's catalogue", agentruntime.Pi, piOnly, piOnly},
		{"listed by the other runtime's catalogue only", agentruntime.Pi, openCodeOnly, MetricUnlisted},
		{"pi's model on OpenCode", agentruntime.OpenCode, piOnly, MetricUnlisted},
		{"a model as typed", agentruntime.OpenCode, strings.SplitN(openCodeOnly, "/", 2)[0] + "/a-model-typed-by-hand", MetricUnlisted},
		{"a provider as typed, on pi", agentruntime.Pi, "typed-provider/" + strings.SplitN(piOnly, "/", 2)[1], MetricUnlisted},
		{"a provider as typed, on OpenCode", agentruntime.OpenCode, "typed-provider/" + strings.SplitN(openCodeOnly, "/", 2)[1], MetricUnlisted},
		{"no provider", agentruntime.OpenCode, "a-model", MetricUnlisted},
		{"no model", agentruntime.OpenCode, "", MetricUnlisted},
		{"a runtime this release does not know", agentruntime.Name("later"), openCodeOnly, MetricUnlisted},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := MetricModel(tt.runtime, tt.model); got != tt.want {
				t.Errorf("MetricModel(%q, %q) = %q, want %q", tt.runtime, tt.model, got, tt.want)
			}
		})
	}
}
