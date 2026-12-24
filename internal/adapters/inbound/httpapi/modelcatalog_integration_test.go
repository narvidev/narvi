//go:build integration

package httpapi_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/platform"
)

type modelCatalogModelForTest struct {
	Id            string   `json:"id"`
	Name          string   `json:"name"`
	ContextWindow int      `json:"contextWindow"`
	ToolCall      bool     `json:"toolCall"`
	Reasoning     bool     `json:"reasoning"`
	Variants      []string `json:"variants"`
}

type modelCatalogProviderForTest struct {
	Id     string                     `json:"id"`
	Models []modelCatalogModelForTest `json:"models"`
}

type modelCatalogResponseForTest struct {
	Providers []modelCatalogProviderForTest `json:"providers"`
}

func TestGetModelCatalog_RequiresAuth(t *testing.T) {
	rig := newTestRig(t)

	status := rig.doJSON(t, http.MethodGet, "/api/models", nil, nil, "")
	if status != http.StatusUnauthorized {
		t.Errorf("GET /api/models with no auth cookie: status = %d, want %d", status, http.StatusUnauthorized)
	}
}

// TestGetModelCatalog_ViewerCanRead proves §13.3 row 1's own "everyone,
// including viewer" -- unlike /api/me/chatgpt-link, a viewer is NOT
// forbidden here.
func TestGetModelCatalog_ViewerCanRead(t *testing.T) {
	ctx := context.Background()
	rig := newTestRig(t)
	_, viewerToken := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleViewer)

	var got modelCatalogResponseForTest
	status := rig.doJSON(t, http.MethodGet, "/api/models", nil, &got, viewerToken)
	if status != http.StatusOK {
		t.Fatalf("GET /api/models as viewer: status = %d, want %d", status, http.StatusOK)
	}

	byID := make(map[string]modelCatalogProviderForTest, len(got.Providers))
	for _, p := range got.Providers {
		byID[p.Id] = p
	}
	for _, want := range []string{"openai", "anthropic", "google"} {
		p, ok := byID[want]
		if !ok {
			t.Errorf("GET /api/models response has no provider %q", want)
			continue
		}
		if len(p.Models) == 0 {
			t.Errorf("GET /api/models provider %q has zero models", want)
		}
	}
}

// TestModelCatalog_FollowsTheDefaultRuntime: a deployment whose default
// runtime is OpenCode lists OpenCode's snapshot, whatever credentials it
// holds and even when it offers pi.
func TestModelCatalog_FollowsTheDefaultRuntime(t *testing.T) {
	ctx := context.Background()
	rig := newModelCatalogRig(t, agentruntime.OpenCode)
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleMember)
	if _, err := rig.providerCredentials.Create(ctx, sqlcgen.ProviderCredentialScopeGlobal, nil, sqlcgen.ProviderCredentialProviderMistral, encryptForTest(t, rig, "k")); err != nil {
		t.Fatal(err)
	}
	got := listModels(t, rig, token)
	want := modelcatalog.Catalog()
	if len(got.Providers) != len(want) {
		t.Fatalf("%d providers, want OpenCode's %d", len(got.Providers), len(want))
	}
	for i, p := range want {
		if got.Providers[i].Id != p.ID || !slices.EqualFunc(got.Providers[i].Models, p.Models, func(g restdtos.ModelCatalogModel, w modelcatalog.Model) bool {
			return g.Id == w.ID && slices.Equal(g.Variants, w.Variants)
		}) {
			t.Errorf("provider %s is not OpenCode's", p.ID)
		}
	}
}

// TestModelCatalog_ServesPisCatalogue: a deployment whose default runtime is
// pi lists pi's generated catalogue. The three providers OpenCode's list
// held are always there; another only while a credential that is not a
// person's own is stored for it, at any scope; openai-codex only for a
// caller whose own ChatGPT account is linked and needs no new sign-in. A
// model pi has no price for is left out; the others carry pi's levels, none
// when they do not reason, and pi's base prices.
func TestModelCatalog_ServesPisCatalogue(t *testing.T) {
	ctx := context.Background()
	rig := newModelCatalogRig(t, agentruntime.Pi)
	linked, linkedToken := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleMember)
	_, otherToken := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleViewer)
	providers := func(token string) []string {
		var ids []string
		for _, p := range listModels(t, rig, token).Providers {
			ids = append(ids, p.Id)
		}
		return ids
	}
	always := []string{"anthropic", "google", "openai"}
	assertProviders := func(when, token string, want ...string) {
		t.Helper()
		if got := providers(token); !slices.Equal(got, want) {
			t.Errorf("%s: providers %v, want %v", when, got, want)
		}
	}
	assertProviders("with no credential", otherToken, always...)

	// A person's own key lists its provider for nobody.
	own := linked.ID.String()
	if _, err := rig.providerCredentials.Create(ctx, sqlcgen.ProviderCredentialScopeUser, &own, sqlcgen.ProviderCredentialProviderGroq, encryptForTest(t, rig, "k")); err != nil {
		t.Fatal(err)
	}
	assertProviders("with a person's own key", linkedToken, always...)

	repo := "acme/widgets"
	if _, err := rig.providerCredentials.Create(ctx, sqlcgen.ProviderCredentialScopeRepo, &repo, sqlcgen.ProviderCredentialProviderMistral, encryptForTest(t, rig, "k")); err != nil {
		t.Fatal(err)
	}
	assertProviders("with a repository's key", otherToken, "anthropic", "google", "mistral", "openai")

	link, err := rig.providerCredentials.UpsertOAuth(ctx, own, sqlcgen.ProviderCredentialProviderOpenai, encryptForTest(t, rig, "{}"), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	assertProviders("to a linked caller", linkedToken, "anthropic", "google", "mistral", "openai", "openai-codex")
	assertProviders("to another caller", otherToken, "anthropic", "google", "mistral", "openai")
	if _, err := rig.providerCredentials.MarkNeedsRelink(ctx, link.ID); err != nil {
		t.Fatal(err)
	}
	assertProviders("to a caller whose link needs a new sign-in", linkedToken, "anthropic", "google", "mistral", "openai")

	unpriced, plain := 0, 0
	served := map[string]restdtos.ModelCatalogModel{}
	for _, p := range listModels(t, rig, otherToken).Providers {
		for _, m := range p.Models {
			served[p.Id+"/"+m.Id] = m
		}
	}
	for _, p := range modelcatalog.PiCatalog().Providers {
		if !slices.Contains([]string{"anthropic", "google", "mistral", "openai"}, p.ID) {
			continue
		}
		for _, m := range p.Models {
			got, listed := served[p.ID+"/"+m.ID]
			delete(served, p.ID+"/"+m.ID)
			if m.Cost == nil {
				unpriced++
				if listed {
					t.Errorf("%s/%s, which pi has no price for, is listed", p.ID, m.ID)
				}
				continue
			}
			levels := m.Variants
			if !m.Reasoning {
				levels = []string{}
				plain++
			}
			if !listed || got.Name != m.Name || got.ContextWindow != m.ContextWindow || got.Reasoning != m.Reasoning || got.ToolCall != m.ToolCall || !slices.Equal(got.Variants, levels) {
				t.Errorf("%s/%s is listed as %+v, want pi's %+v", p.ID, m.ID, got, m)
			}
			if got.Cost.Input != m.Cost.Input || got.Cost.Output != m.Cost.Output || !samePrice(got.Cost.CacheRead, m.Cost.CacheRead) || !samePrice(got.Cost.CacheWrite, m.Cost.CacheWrite) {
				t.Errorf("%s/%s is priced %+v, want pi's %+v", p.ID, m.ID, got.Cost, m.Cost)
			}
		}
	}
	if len(served) != 0 {
		t.Errorf("models pi does not have are listed: %v", served)
	}
	if unpriced == 0 || plain == 0 {
		t.Errorf("the catalogue has %d unpriced models and %d that do not reason: this test needs one of each", unpriced, plain)
	}
}

// newModelCatalogRig is a rig of a deployment that offers OpenCode and pi,
// def its default runtime.
func newModelCatalogRig(t *testing.T, def agentruntime.Name) testRig {
	t.Helper()
	offer, err := platform.Config{AgentRuntimeDefault: def, PiDefaultModel: "anthropic/claude-sonnet-5"}.RuntimeOffer()
	if err != nil {
		t.Fatal(err)
	}
	return newTestRig(t, func(r *testRig) { r.sessions = r.sessions.WithRuntimeOffer(offer) })
}

// samePrice reports whether got is pi's price: null for the 0 pi records
// when a provider has none.
func samePrice(got *float64, pi float64) bool {
	if pi == 0 {
		return got == nil
	}
	return got != nil && *got == pi
}

// listModels is GET /api/models as token's user reads it, decoded as the
// contract requires.
func listModels(t *testing.T, rig testRig, token string) restdtos.ModelCatalog {
	t.Helper()
	var got restdtos.ModelCatalog
	if status := rig.doJSON(t, http.MethodGet, "/api/models", nil, &got, token); status != http.StatusOK {
		t.Fatalf("GET /api/models: status = %d, want %d", status, http.StatusOK)
	}
	return got
}
