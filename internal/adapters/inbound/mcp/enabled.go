package mcp

import (
	"context"
	"net/http"
)

// disabledBody is the exact JSON body httpapi.RequireCapability's own
// sibling gates write on a 503 -- reproduced verbatim (not imported: this
// package must not import httpapi's own RequireCapability, which takes a
// func() bool for a licence/registry) so an operator sees the SAME "this
// capability is not enabled on this deployment" message regardless of
// which surface answered, and whether the environment or a runtime off
// turned it off.
const disabledBody = `{"error":"this capability is not enabled on this deployment"}`

// RequireEnabled returns chi middleware that answers 503 for the ENTIRE
// /mcp route group whenever its switch is off (technical plan §43.11) --
// and, mounted by controlplane/serve.go the same way, for every route of
// the MCP authorization server and both discovery documents (§43.14), and
// with dynamic registration's switch for /oauth/register (§43.15). The
// switch is off when the environment has it off (configured false: no
// read, as before), and when on reports false: an administrator turned it
// off at runtime, or the runtime switches could not be read (§40.2's
// amendment). Same 503, same body, either way, so a runtime off behaves
// exactly as the environment's.
//
// on reads the switch per request, with no cache: controlplane/serve.go
// passes platformswitch.Reader.On bound to the switch. It is a function,
// not the reader, so this package's production imports stay on
// mcpimportban's allow-list.
//
// In the /mcp group it runs SECOND -- after mcp.RequireTrustedOrigin
// (§43.2/§43.6: an invalid Origin is refused 403 unconditionally, before
// this gate ever runs), but still BEFORE auth.RequireMCPBearer -- so a
// surface that is off never touches a credential store at all, mirroring
// the OIDC routes' own "503 unauthenticated when unconfigured" precedent
// (§43 D9). Every route is still mounted unconditionally, so
// routes.golden, the guide-omission register, and tools/contractscompat
// see the identical route table whether the surface is on or off.
func RequireEnabled(configured bool, on func(ctx context.Context) bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !configured || !on(r.Context()) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(disabledBody))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
