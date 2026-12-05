//go:build integration

package mcpauth_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	appplatformswitch "github.com/narvidev/narvi/internal/app/platformswitch"
	"github.com/narvidev/narvi/internal/domain/mcpclient"
	"github.com/narvidev/narvi/internal/domain/platformswitch"
)

// TestClientMechanismOffAtRuntime_RefusedThenRestored: with client ID
// metadata documents turned off at runtime (technical plan §40.2's
// amendment), a metadata-document client's live access token is refused
// on its very next /mcp call, a new authorization is refused, and the
// authorization server's metadata stops advertising the mechanism -- with
// no restart; cleared, the same token works again. Dynamic registration
// turned off stops advertising its endpoint. A pre-registered client is
// never affected.
func TestClientMechanismOffAtRuntime_RefusedThenRestored(t *testing.T) {
	base := newASRig(t)
	reader, err := appplatformswitch.NewReader(base.pool)
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}
	r := base.rebuilt(t, rigOptions{mechanisms: mcpclient.Mechanisms{MetadataDocuments: true, DynamicRegistration: true}, switches: reader})
	_, cookie := r.newUser(t, sqlcgen.UserRoleMember)
	r.serveDocument("Editor Plugin")

	verifier := newVerifier(t)
	loc := r.approve(t, forClient(r.authorizeParams(verifier), docClientURL), cookie, "mcp:read")
	rec := r.exchange(forClient(r.exchangeForm(loc.Query().Get("code"), verifier), docClientURL), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("exchange: status %d body %s", rec.Code, rec.Body.String())
	}
	documentToken := decodeToken(t, rec).AccessToken
	preregisteredToken, _ := r.issueToken(t, cookie, "mcp:read")
	if status := r.callMCP(documentToken); status != http.StatusOK {
		t.Fatalf("/mcp before the off: status %d, want 200", status)
	}

	metadata := func() (registration string, cimd bool) {
		t.Helper()
		rec := r.do(http.MethodGet, "/.well-known/oauth-authorization-server/oauth", "", nil, "")
		var doc struct {
			RegistrationEndpoint string `json:"registration_endpoint"`
			CIMD                 bool   `json:"client_id_metadata_document_supported"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &doc) != nil {
			t.Fatalf("metadata: status %d body %s", rec.Code, rec.Body.String())
		}
		return doc.RegistrationEndpoint, doc.CIMD
	}
	if reg, cimd := metadata(); reg == "" || !cimd {
		t.Fatalf("metadata before the off: registration %q, metadata documents %v; want both advertised", reg, cimd)
	}

	settings := postgres.NewPlatformSettingsStore(r.pool)
	for _, s := range []platformswitch.Switch{platformswitch.MCPCIMD, platformswitch.MCPDCR} {
		if _, err := settings.TurnSwitchOff(t.Context(), string(s), pgtype.UUID{}, "an incident"); err != nil {
			t.Fatalf("turn %s off: %v", s, err)
		}
	}
	if status := r.callMCP(documentToken); status != http.StatusUnauthorized {
		t.Errorf("/mcp with the metadata-document client's token while off: status %d, want 401", status)
	}
	if rec := r.authorize(forClient(r.authorizeParams(newVerifier(t)), docClientURL), cookie); rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" {
		t.Errorf("authorize while off: status %d Location %q, want a 400 page", rec.Code, rec.Header().Get("Location"))
	}
	if reg, cimd := metadata(); reg != "" || cimd {
		t.Errorf("metadata while off: registration %q, metadata documents %v; want neither advertised", reg, cimd)
	}
	if status := r.callMCP(preregisteredToken); status != http.StatusOK {
		t.Errorf("/mcp with a pre-registered client's token while off: status %d, want 200", status)
	}

	for _, s := range []platformswitch.Switch{platformswitch.MCPCIMD, platformswitch.MCPDCR} {
		if _, err := settings.ClearSwitch(t.Context(), string(s)); err != nil {
			t.Fatalf("clear %s: %v", s, err)
		}
	}
	if status := r.callMCP(documentToken); status != http.StatusOK {
		t.Errorf("/mcp after the clear: status %d, want 200: an off is a pause", status)
	}
	if reg, cimd := metadata(); reg == "" || !cimd {
		t.Errorf("metadata after the clear: registration %q, metadata documents %v; want both advertised again", reg, cimd)
	}
}
