//go:build integration

package controlplane

import (
	"context"
	"net/http"
	"slices"
	"testing"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
)

// TestModelCatalog_ProductionRouter: the application as production boot
// builds it lists the catalogue of the runtime NARVI_AGENT_RUNTIME_DEFAULT
// names, pi's with the providers this deployment's credentials add: offering
// pi beside an OpenCode default changes nothing (technical plan §45.3).
func TestModelCatalog_ProductionRouter(t *testing.T) {
	setRequiredEnv(t)
	pool, connStr := newTestPool(t)
	t.Setenv("NARVI_DATABASE_URL", connStr)
	ctx := context.Background()
	if _, err := narvipg.NewProviderCredentialStore(pool).Create(ctx, sqlcgen.ProviderCredentialScopeGlobal, nil, sqlcgen.ProviderCredentialProviderMistral, []byte("sealed")); err != nil {
		t.Fatal(err)
	}
	_, cookie := createRouterUser(ctx, t, pool, sqlcgen.UserRoleViewer)
	var openCodes []string
	for _, p := range modelcatalog.Catalog() {
		openCodes = append(openCodes, p.ID)
	}
	for _, tt := range []struct {
		name string
		env  map[string]string
		want []string
	}{
		{"OpenCode the default, pi offered", map[string]string{"NARVI_PI_DEFAULT_MODEL": "anthropic/claude-haiku-4-5"}, openCodes},
		{"pi the default", map[string]string{"NARVI_AGENT_RUNTIME_DEFAULT": "pi", "NARVI_PI_DEFAULT_MODEL": "anthropic/claude-haiku-4-5"}, []string{"anthropic", "google", "mistral", "openai"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			app := buildAutomationRuntimeApp(t, pool, tt.env)
			status, body := serveJSON(t, app.Router, http.MethodGet, "/api/models", "", cookie)
			if status != http.StatusOK {
				t.Fatalf("GET /api/models = %d %v", status, body)
			}
			var got []string
			providers, _ := body["providers"].([]any)
			for _, p := range providers {
				provider, _ := p.(map[string]any)
				id, _ := provider["id"].(string)
				got = append(got, id)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("providers %v, want %v", got, tt.want)
			}
		})
	}
}
