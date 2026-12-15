// This file (modelcatalog.go) implements GET /api/models -- §8.8's own
// "Catalog" deliverable (§8.8; §8 item 8;
// §29; §25.2). See internal/app/modelcatalog's own doc.go for the full
// "why a compiled-in snapshot, not a live per-sandbox proxy" reasoning.
//
// Available to any AUTHENTICATED user, all 4 roles including viewer --
// gated by the EXISTING authz.ActionViewAnalytics (§13.3 row 1: "everyone,
// including viewer" -- no separate write verb to withhold from a viewer),
// deliberately reused rather than a new Action: this is non-sensitive
// reference data (model names/context windows/cost/reasoning-effort
// variants, never a secret), and a viewer should still be able to see
// what models exist to understand a session's own model/effort choice
// even though §13.3 keeps them read-only everywhere else. Every OTHER
// route in this package renders a real authz.Authorize verdict rather
// than relying on auth.Middleware alone, so this reuses that same
// discipline instead of being the one exception.
//
// Beside OpenCode's snapshot (providers, byte for byte), settingsModels
// lists the models an administrator added in Settings for pi that are
// active at this binary's pin (technical plan §45.3), read through the
// same resolver as the dispatch gate and the entry checks; MCP's
// narvi_list_models is this handler, so its output follows.

package httpapi

import (
	"context"
	"net/http"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/addedmodel"
	"github.com/narvidev/narvi/internal/domain/authz"
	"github.com/narvidev/narvi/internal/platform"
)

// ModelCatalogDeps is what GET /api/models reads beside the compiled-in
// catalogues: the models added in Settings (technical plan §45.3) and the
// resolver that judges them at this binary's pin.
type ModelCatalogDeps struct {
	// Added is the models added in Settings; nil lists none.
	Added *postgres.AddedModelStore
	// Resolver judges each at this binary's pin (the session store's,
	// postgres.SessionStore.ModelResolver).
	Resolver modelcatalog.Resolver
}

// GetModelCatalog backs GET /api/models: OpenCode's snapshot as
// providers, byte for byte as before, and settingsModels, the models added
// in Settings that are active at this binary's pin (settingsModels).
func GetModelCatalog(deps ModelCatalogDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if !authorize(w, r, authz.ActionViewAnalytics, authz.Resource{}) {
			return
		}
		out := modelCatalogResponse(modelcatalog.Catalog())
		settings, err := settingsModels(ctx, deps)
		if err != nil {
			platform.Logger(ctx).Error("httpapi: list the models added in Settings failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		out.SettingsModels = settings
		writeJSON(w, http.StatusOK, out)
	}
}

// settingsModels is ModelCatalog.settingsModels: every model added in
// Settings that deps.Resolver reads active at its pin, by provider then
// model id (ListStored's order), at the efforts its last probe kept. A
// model that is not active -- retired, superseded, unpriced, awaiting a
// second administrator, its probe pending, running, failed or
// inconclusive, its runtime changed, its default removed -- is left out.
// Never nil.
func settingsModels(ctx context.Context, deps ModelCatalogDeps) ([]restdtos.ModelCatalogSettingsModel, error) {
	out := []restdtos.ModelCatalogSettingsModel{}
	if deps.Added == nil {
		return out, nil
	}
	stored, err := deps.Added.ListStored(ctx)
	if err != nil {
		return nil, err
	}
	for _, m := range stored {
		efforts, active, _ := deps.Resolver.Serving(m)
		if !active {
			continue
		}
		name := m.Name
		if name == "" {
			name = m.Row.ModelID
		}
		out = append(out, restdtos.ModelCatalogSettingsModel{
			Runtime:       addedmodel.Runtime,
			Provider:      m.Row.Provider,
			Id:            m.Row.ModelID,
			Name:          name,
			ContextWindow: int(m.ContextWindow),
			Variants:      efforts,
			DefaultEffort: m.Row.DefaultEffort,
			Cost: restdtos.AddedModelPrices{
				Input: m.Row.Prices.Input.USD(), Output: m.Row.Prices.Output.USD(),
				CacheRead: m.Row.Prices.CacheRead.USD(), CacheWrite: m.Row.Prices.CacheWrite.USD(),
			},
		})
	}
	return out, nil
}

func modelCatalogResponse(providers []modelcatalog.Provider) restdtos.ModelCatalog {
	out := restdtos.ModelCatalog{
		Providers:      make([]restdtos.ModelCatalogProvider, 0, len(providers)),
		SettingsModels: []restdtos.ModelCatalogSettingsModel{},
	}
	for _, p := range providers {
		models := make([]restdtos.ModelCatalogModel, 0, len(p.Models))
		for _, m := range p.Models {
			models = append(models, restdtos.ModelCatalogModel{
				Id:            m.ID,
				Name:          m.Name,
				ContextWindow: m.ContextWindow,
				ToolCall:      m.ToolCall,
				Reasoning:     m.Reasoning,
				// Always a non-nil slice, even for a model whose
				// catalog entry carries zero variants: the contract
				// (ModelCatalogModel.variants) declares this field
				// {"type":"array"} and required, so encoding/json's
				// default "nil slice -> null" behavior would emit a
				// body this schema itself rejects (a client validating
				// structuredContent against the tool's own outputSchema
				// -- e.g. the TypeScript SDK -- would fail every
				// narvi_list_models call). copyModel
				// (internal/app/modelcatalog/catalog.go) turns even an
				// explicit "variants": [] in opencode_snapshot.json into a nil
				// slice; nonNilStrings undoes that here, at the one
				// place this value crosses into the wire DTO.
				Variants: nonNilStrings(m.Variants),
				Cost: restdtos.ModelCatalogCost{
					Input:      m.Cost.Input,
					Output:     m.Cost.Output,
					CacheRead:  restdtos.ModelCatalogCostCacheRead(m.Cost.CacheRead),
					CacheWrite: restdtos.ModelCatalogCostCacheWrite(m.Cost.CacheWrite),
				},
			})
		}
		out.Providers = append(out.Providers, restdtos.ModelCatalogProvider{Id: p.ID, Models: models})
	}
	return out
}

// nonNilStrings returns s unchanged if it already has at least one
// element, otherwise a non-nil, zero-length []string -- so
// encoding/json always encodes it as "[]", never "null", regardless of
// whether the nil came from an omitted field or (per copyModel's own
// deep-copy, internal/app/modelcatalog/catalog.go) an explicit empty
// one.
func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
