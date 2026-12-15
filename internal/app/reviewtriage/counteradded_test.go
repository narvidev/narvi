package reviewtriage_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/app/reviewtriage"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/providercredential"
)

// TestCounterReviewer_NeverPicksAnAddedModel: the counter-reviewer's
// candidates on pi are exactly pi's generated catalogue (technical plan
// §45.3, decision 22): every one is a model the generated catalogue lists,
// so a model added in Settings, which it never lists, is never among them,
// whatever authoring model it opposes; and nothing in this package reads
// the models added in Settings at all.
func TestCounterReviewer_NeverPicksAnAddedModel(t *testing.T) {
	t.Parallel()
	pi, _ := agentruntime.Declared(agentruntime.Pi)
	catalogue := reviewtriage.RuntimeCatalogue(agentruntime.Pi)
	generated := 0
	for _, p := range modelcatalog.PiCatalog().Providers {
		generated += len(p.Models)
	}
	candidates := 0
	for provider, models := range catalogue {
		for _, c := range models {
			candidates++
			if !modelcatalog.Lists(agentruntime.Pi, string(provider)+"/"+c.ID) {
				t.Errorf("candidate %s/%s is not in pi's generated catalogue", provider, c.ID)
			}
		}
	}
	if candidates != generated {
		t.Errorf("%d candidates, want the generated catalogue's %d", candidates, generated)
	}
	everyKey := map[providercredential.Provider]providercredential.Kind{
		providercredential.ProviderAnthropic: providercredential.KindAPIKey,
		providercredential.ProviderGoogle:    providercredential.KindAPIKey,
		providercredential.ProviderOpenAI:    providercredential.KindAPIKey,
	}
	for _, authoring := range []string{"anthropic/claude-next-1", "openai/gpt-next", "google/gemini-next", "anthropic/claude-opus-4-5"} {
		got, _ := reviewtriage.ResolveCounterReviewerModel(authoring, reviewtriage.NewCounterCandidates(catalogue, pi, everyKey))
		if got != "" && !modelcatalog.Lists(agentruntime.Pi, got) {
			t.Errorf("opposing %s, pinned %s, which pi's generated catalogue does not list", authoring, got)
		}
	}

	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, banned := range []string{"domain/addedmodel", "Resolver", "AddedReader", "ListStored", "settingsModels", "SettingsModels"} {
			if strings.Contains(string(src), banned) {
				t.Errorf("%s names %q: the counter-reviewer must never read the models added in Settings", f, banned)
			}
		}
	}
}
