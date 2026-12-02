//go:build integration

// Integration tests for §13.2's email evidence through the real sign-in
// handlers: every GitHub or OIDC sign-in records the verified email its
// provider presents for the identity it authenticated, stamped now; a
// first sign-in merges only on recently confirmed evidence; and a first
// sign-in whose email is a member's primary email, with no recent
// confirmation behind it, is refused and audited -- never merged, never a
// second account.
package auth_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/inbound/auth"
	"github.com/narvidev/narvi/internal/adapters/inbound/httpapi"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/identitylink"
	"github.com/narvidev/narvi/internal/platform"
)

// agedEvidence is older than the shipped IdentityEmailEvidenceMaxAge, so a
// row stamped this long ago is no evidence.
var agedEvidence = platform.DefaultTimeouts().IdentityEmailEvidenceMaxAge + 24*time.Hour

// fakeGitHubUserID is newFakeGitHubAPI's default user, the external_id of
// every GitHub sign-in these tests make.
const fakeGitHubUserID = "555000111"

// stampIdentityAgo sets identityID's email_checked_at to age before the
// database clock.
func stampIdentityAgo(ctx context.Context, t *testing.T, pool *pgxpool.Pool, identityID pgtype.UUID, age time.Duration) {
	t.Helper()
	if _, err := pool.Exec(ctx, `UPDATE identities SET email_checked_at = now() - make_interval(secs => $2) WHERE id = $1`, identityID, age.Seconds()); err != nil {
		t.Fatalf("stamp identity %v: %v", identityID, err)
	}
}

// identityStampedJustNow reports whether identityID's email_checked_at lies
// within the last minute of the database clock.
func identityStampedJustNow(ctx context.Context, t *testing.T, pool *pgxpool.Pool, identityID pgtype.UUID) bool {
	t.Helper()
	var recent bool
	if err := pool.QueryRow(ctx, `SELECT coalesce(email_checked_at > now() - interval '1 minute', false) FROM identities WHERE id = $1`, identityID).Scan(&recent); err != nil {
		t.Fatalf("read identity %v stamp: %v", identityID, err)
	}
	return recent
}

// githubSignIn runs one GitHub sign-in against rig with a fresh browser.
func githubSignIn(t *testing.T, rig testRig, code string) *http.Response {
	t.Helper()
	client := newClient(t)
	resp := doCallback(t, client, rig.server.URL, doLogin(t, client, rig.server.URL), code)
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// oidcSignIn runs one OIDC sign-in against rig, the ID token naming sub
// with email verified.
func oidcSignIn(t *testing.T, rig oidcTestRig, sub, email, code string) *http.Response {
	t.Helper()
	client := newClient(t)
	state, nonce := doOIDCLogin(t, client, rig.server.URL)
	claims := rig.provider.defaultClaims(sub)
	claims["email"] = email
	claims["email_verified"] = true
	claims["nonce"] = nonce
	rig.provider.setNextIDToken(rig.provider.signIDToken(t, claims))
	resp := doOIDCCallback(t, client, rig.server.URL, state, code)
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// sessionUser is the user the sign-in response's session cookie belongs to.
func sessionUser(ctx context.Context, t *testing.T, sessions interface {
	GetByHash(context.Context, string) (sqlcgen.UserSession, error)
}, resp *http.Response) pgtype.UUID {
	t.Helper()
	row, err := sessions.GetByHash(ctx, platform.HashToken(authCookieFrom(t, resp)))
	if err != nil {
		t.Fatalf("GetByHash: %v", err)
	}
	return row.UserID
}

// auditActions counts the audit_log rows of resourceType/resourceID by
// action.
func auditActions(ctx context.Context, t *testing.T, pool *pgxpool.Pool, resourceType, resourceID string) map[string][]sqlcgen.AuditLog {
	t.Helper()
	out := map[string][]sqlcgen.AuditLog{}
	for _, row := range getAuditLogRowsForResource(ctx, t, pool, resourceType, resourceID) {
		out[row.Action] = append(out[row.Action], row)
	}
	return out
}

// usersWithEmail counts users whose primary email is email, ignoring case.
func usersWithEmail(ctx context.Context, t *testing.T, pool *pgxpool.Pool, email string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE lower(primary_email) = lower($1)`, email).Scan(&n); err != nil {
		t.Fatalf("count users: %v", err)
	}
	return n
}

// TestCallback_ReturningSignInRefreshesEvidence proves a returning GitHub
// sign-in records the verified primary email GitHub presents now, stamped
// now, with the fresh token, and signs in the identity's user: the same
// address is confirmed silently, a new one is audited and moves the
// primary email it came from.
func TestCallback_ReturningSignInRefreshesEvidence(t *testing.T) {
	for _, tt := range []struct {
		name      string
		presented string
		wantMoved bool
	}{
		{"the same email", "octocat@example.com", false},
		{"a new email", "octocat-moved@example.com", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			rig := newTestRig(t, defaultRiggedOptions())
			if resp := githubSignIn(t, rig, "first-code"); resp.StatusCode != http.StatusFound {
				t.Fatalf("first sign-in status = %d, want %d", resp.StatusCode, http.StatusFound)
			}
			before, err := rig.identities.GetByProviderAndExternalID(ctx, sqlcgen.IdentityProviderGithub, fakeGitHubUserID)
			if err != nil {
				t.Fatalf("GetByProviderAndExternalID: %v", err)
			}
			stampIdentityAgo(ctx, t, rig.pool, before.ID, agedEvidence)

			rig.github.setEmails([]map[string]any{{"email": tt.presented, "primary": true, "verified": true}})
			resp := githubSignIn(t, rig, "second-code")
			if resp.StatusCode != http.StatusFound {
				t.Fatalf("returning sign-in status = %d, want %d", resp.StatusCode, http.StatusFound)
			}
			if got := sessionUser(ctx, t, rig.userSessions, resp); got != before.UserID {
				t.Errorf("session user = %v, want %v", got, before.UserID)
			}

			after, err := rig.identities.GetByProviderAndExternalID(ctx, sqlcgen.IdentityProviderGithub, fakeGitHubUserID)
			if err != nil {
				t.Fatalf("GetByProviderAndExternalID: %v", err)
			}
			if after.ID != before.ID || after.UserID != before.UserID || after.LinkedVia != before.LinkedVia {
				t.Errorf("identity = %v of %v via %s, want the same link as before", after.ID, after.UserID, after.LinkedVia)
			}
			if after.Email == nil || *after.Email != tt.presented || !after.EmailVerified || !identityStampedJustNow(ctx, t, rig.pool, after.ID) {
				t.Errorf("identity email = %v (verified %v), want %q verified and stamped just now", after.Email, after.EmailVerified, tt.presented)
			}
			token, err := platform.DecryptToken(githubTestTokenKey, after.AccessTokenEncrypted)
			if err != nil || string(token) != "gho_fake_access_token_second-code" {
				t.Errorf("stored token = %q (%v), want the second sign-in's", token, err)
			}

			user, err := rig.users.GetByID(ctx, before.UserID)
			if err != nil {
				t.Fatalf("GetByID: %v", err)
			}
			if user.PrimaryEmail != tt.presented {
				t.Errorf("primary email = %q, want %q", user.PrimaryEmail, tt.presented)
			}
			updates := auditActions(ctx, t, rig.pool, "identity", before.ID.String())["identity.email_updated"]
			moves := auditActions(ctx, t, rig.pool, "user", before.UserID.String())["user.primary_email_changed"]
			if want := map[bool]int{true: 1, false: 0}[tt.wantMoved]; len(updates) != want || len(moves) != want {
				t.Errorf("identity.email_updated = %d, user.primary_email_changed = %d, want %d each", len(updates), len(moves), want)
			}
		})
	}
}

// TestOIDCCallback_ReturningSignInRefreshesEvidence is the OIDC twin: a
// returning sign-in records the ID token's verified email on the identity,
// stamped now, and the primary email follows a new one.
func TestOIDCCallback_ReturningSignInRefreshesEvidence(t *testing.T) {
	for _, tt := range []struct {
		name      string
		presented string
		wantMoved bool
	}{
		{"the same email", "oidc-returning@example.com", false},
		{"a new email", "oidc-returning-moved@example.com", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			rig := newOIDCTestRig(t, defaultOIDCRiggedOptions())
			if resp := oidcSignIn(t, rig, "oidc-returning", "oidc-returning@example.com", "first-code"); resp.StatusCode != http.StatusFound {
				t.Fatalf("first sign-in status = %d, want %d", resp.StatusCode, http.StatusFound)
			}
			externalID := rig.provider.issuer() + "|oidc-returning"
			before, err := rig.identities.GetByProviderAndExternalID(ctx, sqlcgen.IdentityProviderOidc, externalID)
			if err != nil {
				t.Fatalf("GetByProviderAndExternalID: %v", err)
			}
			stampIdentityAgo(ctx, t, rig.pool, before.ID, agedEvidence)

			resp := oidcSignIn(t, rig, "oidc-returning", tt.presented, "second-code")
			if resp.StatusCode != http.StatusFound {
				t.Fatalf("returning sign-in status = %d, want %d", resp.StatusCode, http.StatusFound)
			}
			if got := sessionUser(ctx, t, rig.userSessions, resp); got != before.UserID {
				t.Errorf("session user = %v, want %v", got, before.UserID)
			}

			after, err := rig.identities.GetByProviderAndExternalID(ctx, sqlcgen.IdentityProviderOidc, externalID)
			if err != nil {
				t.Fatalf("GetByProviderAndExternalID: %v", err)
			}
			if after.ID != before.ID || after.UserID != before.UserID || after.LinkedVia != before.LinkedVia {
				t.Errorf("identity = %v of %v via %s, want the same link as before", after.ID, after.UserID, after.LinkedVia)
			}
			if after.Email == nil || *after.Email != tt.presented || !after.EmailVerified || !identityStampedJustNow(ctx, t, rig.pool, after.ID) {
				t.Errorf("identity email = %v (verified %v), want %q verified and stamped just now", after.Email, after.EmailVerified, tt.presented)
			}
			user, err := rig.users.GetByID(ctx, before.UserID)
			if err != nil {
				t.Fatalf("GetByID: %v", err)
			}
			if user.PrimaryEmail != tt.presented {
				t.Errorf("primary email = %q, want %q", user.PrimaryEmail, tt.presented)
			}
			updates := auditActions(ctx, t, rig.pool, "identity", before.ID.String())["identity.email_updated"]
			if want := map[bool]int{true: 1, false: 0}[tt.wantMoved]; len(updates) != want {
				t.Errorf("identity.email_updated = %d, want %d", len(updates), want)
			}
		})
	}
}

// TestFirstSignIn_StampsEvidence proves a sign-in that creates its user
// stamps the identity it creates: the email its provider just presented is
// evidence from that moment.
func TestFirstSignIn_StampsEvidence(t *testing.T) {
	for _, tt := range []struct {
		name   string
		signIn func(t *testing.T) (*pgxpool.Pool, sqlcgen.Identity)
	}{
		{"github", func(t *testing.T) (*pgxpool.Pool, sqlcgen.Identity) {
			rig := newTestRig(t, defaultRiggedOptions())
			if resp := githubSignIn(t, rig, "stamp-code"); resp.StatusCode != http.StatusFound {
				t.Fatalf("sign-in status = %d, want %d", resp.StatusCode, http.StatusFound)
			}
			row, err := rig.identities.GetByProviderAndExternalID(context.Background(), sqlcgen.IdentityProviderGithub, fakeGitHubUserID)
			if err != nil {
				t.Fatalf("GetByProviderAndExternalID: %v", err)
			}
			return rig.pool, row
		}},
		{"oidc", func(t *testing.T) (*pgxpool.Pool, sqlcgen.Identity) {
			rig := newOIDCTestRig(t, defaultOIDCRiggedOptions())
			if resp := oidcSignIn(t, rig, "oidc-stamp", "oidc-stamp@example.com", "stamp-code"); resp.StatusCode != http.StatusFound {
				t.Fatalf("sign-in status = %d, want %d", resp.StatusCode, http.StatusFound)
			}
			row, err := rig.identities.GetByProviderAndExternalID(context.Background(), sqlcgen.IdentityProviderOidc, rig.provider.issuer()+"|oidc-stamp")
			if err != nil {
				t.Fatalf("GetByProviderAndExternalID: %v", err)
			}
			return rig.pool, row
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pool, row := tt.signIn(t)
			if !row.EmailVerified || !row.EmailCheckedAt.Valid || !identityStampedJustNow(context.Background(), t, pool, row.ID) {
				t.Errorf("created identity verified %v, stamped %+v, want verified and stamped just now", row.EmailVerified, row.EmailCheckedAt)
			}
		})
	}
}

// signInTarget is one provider's first sign-in against a fresh rig, with
// what a test reads back about it.
type signInTarget struct {
	pool       *pgxpool.Pool
	externalID string
	signIn     func() *http.Response
	identity   func() (sqlcgen.Identity, error)
}

// newSignInTarget builds provider's rig with allowlist, its sign-in
// presenting email.
func newSignInTarget(t *testing.T, provider string, allowlist auth.AllowlistConfig, email, code string) signInTarget {
	t.Helper()
	ctx := context.Background()
	if provider == "github" {
		rig := newTestRig(t, riggedOptions{allowlist: allowlist})
		rig.github.setEmails([]map[string]any{{"email": email, "primary": true, "verified": true}})
		return signInTarget{
			pool:       rig.pool,
			externalID: fakeGitHubUserID,
			signIn:     func() *http.Response { return githubSignIn(t, rig, code) },
			identity: func() (sqlcgen.Identity, error) {
				return rig.identities.GetByProviderAndExternalID(ctx, sqlcgen.IdentityProviderGithub, fakeGitHubUserID)
			},
		}
	}
	rig := newOIDCTestRig(t, oidcRiggedOptions{allowlist: allowlist})
	externalID := rig.provider.issuer() + "|oidc-first"
	return signInTarget{
		pool:       rig.pool,
		externalID: externalID,
		signIn:     func() *http.Response { return oidcSignIn(t, rig, "oidc-first", email, code) },
		identity: func() (sqlcgen.Identity, error) {
			return rig.identities.GetByProviderAndExternalID(ctx, sqlcgen.IdentityProviderOidc, externalID)
		},
	}
}

// TestFirstSignIn_EmailHeldWithoutCurrentEvidenceIsRefused proves a first
// sign-in whose verified email no recent evidence names, but some member
// holds as their primary email -- one seeded from a manifest, one whose
// sign-in evidence has aged out, one held in another case -- is refused
// with the generic 403 and audited with the holder, through either
// provider: never merged onto the holder, never a second user. The
// allowlist allows the address, so the refusal is the held check's own.
// When the holder already has an identity of the signing-in provider
// (seeding writes a GitHub one; an OIDC one counts only under the same
// issuer), the refusal is the same-provider conflict instead, naming the
// holder, as on main: a force-link would give them two of one provider.
func TestFirstSignIn_EmailHeldWithoutCurrentEvidenceIsRefused(t *testing.T) {
	const email = "held@example.com"
	type holderIdentity struct {
		// provider is fixed when set ("seeded" writes a GitHub row);
		// otherwise sameProvider picks the signing-in provider or the other
		// one, an OIDC row then sitting under the signing-in issuer.
		provider     sqlcgen.IdentityProvider
		sameProvider bool
		verified     bool
		stamped      bool
	}
	holders := []struct {
		name     string
		primary  string
		identity *holderIdentity
	}{
		{name: "seeded", primary: email, identity: &holderIdentity{provider: sqlcgen.IdentityProviderGithub}},
		{name: "aged-out sign-in of the other provider", primary: email, identity: &holderIdentity{verified: true, stamped: true}},
		{name: "aged-out sign-in of the same provider", primary: email, identity: &holderIdentity{sameProvider: true, verified: true, stamped: true}},
		{name: "another case", primary: strings.ToUpper(email)},
	}
	for _, provider := range []string{"github", "oidc"} {
		for _, holder := range holders {
			t.Run(provider+", "+holder.name, func(t *testing.T) {
				ctx := context.Background()
				target := newSignInTarget(t, provider, auth.AllowlistConfig{EmailDomains: []string{"example.com"}}, email, "held-code")

				holderUser, err := narvipg.NewUserStore(target.pool).Create(ctx, sqlcgen.CreateUserParams{PrimaryEmail: holder.primary, DisplayName: "Holder", Role: sqlcgen.UserRoleMember})
				if err != nil {
					t.Fatalf("create holder: %v", err)
				}
				conflict := false
				if spec := holder.identity; spec != nil {
					idProvider := spec.provider
					if idProvider == "" {
						idProvider = sqlcgen.IdentityProviderGithub
						if (provider == "oidc") == spec.sameProvider {
							idProvider = sqlcgen.IdentityProviderOidc
						}
					}
					externalID := "holder-github"
					if idProvider == sqlcgen.IdentityProviderOidc {
						// Under the signing-in rig's issuer for a GitHub sign-in
						// too: a GitHub sign-in never conflicts with an OIDC row.
						externalID = strings.SplitN(target.externalID, "|", 2)[0] + "|holder"
						if provider == "github" {
							externalID = "https://old-issuer.example|holder"
						}
					}
					conflict = string(idProvider) == provider
					e := email
					row, err := narvipg.NewIdentityStore(target.pool).Create(ctx, sqlcgen.CreateIdentityParams{
						UserID: holderUser.ID, Provider: idProvider, ExternalID: externalID,
						Email: &e, EmailVerified: spec.verified, LinkedVia: sqlcgen.IdentityLinkedViaAdmin,
					})
					if err != nil {
						t.Fatalf("create holder identity: %v", err)
					}
					if spec.stamped {
						stampIdentityAgo(ctx, t, target.pool, row.ID, agedEvidence)
					}
				}

				resp := target.signIn()
				body, _ := io.ReadAll(resp.Body)
				if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "not authorized to sign up") {
					t.Fatalf("sign-in = %d %q, want 403 with the generic refusal", resp.StatusCode, body)
				}
				if got := usersWithEmail(ctx, t, target.pool, email); got != 1 {
					t.Errorf("users holding %s = %d, want the holder alone", email, got)
				}
				if row, err := target.identity(); !errorsIsNoRows(err) {
					t.Errorf("identity for the refused sign-in = %+v (%v), want none", row, err)
				}

				action, holderKey := "identity."+provider+"_email_held", "held_by_user_id"
				if conflict {
					action, holderKey = "identity."+provider+"_already_linked", "matched_user_id"
				}
				rows := getAuditLogRowsForResource(ctx, t, target.pool, "identity", target.externalID)
				if len(rows) != 1 || rows[0].Action != action {
					t.Fatalf("audit rows for the refusal = %+v, want exactly one %s", rows, action)
				}
				if rows[0].ActorUserID.Valid {
					t.Errorf("actor = %v, want none", rows[0].ActorUserID)
				}
				detail := auditDetailOf(t, rows[0])
				if detail[holderKey] != holderUser.ID.String() || detail["provider"] != provider || detail["external_id"] != target.externalID {
					t.Errorf("detail = %v, want %s %v, provider %s, external_id %s", detail, holderKey, holderUser.ID, provider, target.externalID)
				}
			})
		}
	}
}

// TestFirstSignIn_AgedEvidenceDoesNotMerge proves a first sign-in whose
// email only aged-out evidence names -- and no member holds as a primary
// email -- is a new person: a new user behind the allowlist, or the
// allowlist's refusal, through either provider. Never the old owner.
func TestFirstSignIn_AgedEvidenceDoesNotMerge(t *testing.T) {
	const email = "aged-shared@example.com"
	for _, provider := range []string{"github", "oidc"} {
		for _, allowed := range []bool{true, false} {
			name := provider + ", the allowlist denies"
			allowlist := auth.AllowlistConfig{Emails: []string{"nobody@nowhere.invalid"}}
			if allowed {
				name = provider + ", the allowlist allows"
				allowlist = auth.AllowlistConfig{EmailDomains: []string{"example.com"}}
			}
			t.Run(name, func(t *testing.T) {
				ctx := context.Background()
				target := newSignInTarget(t, provider, allowlist, email, "aged-code")

				// The old owner: another primary email, and a sign-in
				// identity under an earlier OIDC issuer whose last
				// confirmation of the shared address is older than the limit.
				owner, err := narvipg.NewUserStore(target.pool).Create(ctx, sqlcgen.CreateUserParams{PrimaryEmail: "aged-owner@example.com", DisplayName: "Old Owner", Role: sqlcgen.UserRoleMember})
				if err != nil {
					t.Fatalf("create owner: %v", err)
				}
				shared := email
				aged, err := narvipg.NewIdentityStore(target.pool).Create(ctx, sqlcgen.CreateIdentityParams{
					UserID: owner.ID, Provider: sqlcgen.IdentityProviderOidc, ExternalID: "https://old-issuer.example|aged-owner",
					Email: &shared, EmailVerified: true, LinkedVia: sqlcgen.IdentityLinkedViaAdmin,
				})
				if err != nil {
					t.Fatalf("create owner identity: %v", err)
				}
				stampIdentityAgo(ctx, t, target.pool, aged.ID, agedEvidence)

				resp := target.signIn()
				row, rowErr := target.identity()
				actions := auditActions(ctx, t, target.pool, "identity", target.externalID)
				if len(actions["identity."+provider+"_email_held"]) != 0 {
					t.Errorf("audit = %v, want no held refusal: no member holds %s", actions, email)
				}
				if !allowed {
					if resp.StatusCode != http.StatusForbidden || !errorsIsNoRows(rowErr) {
						t.Errorf("sign-in = %d (identity %+v, %v), want 403 and no identity", resp.StatusCode, row, rowErr)
					}
					if provider == "oidc" && len(actions["identity.oidc_first_time_denied"]) != 1 {
						t.Errorf("audit = %v, want the allowlist's identity.oidc_first_time_denied", actions)
					}
					return
				}
				if resp.StatusCode != http.StatusFound || rowErr != nil {
					t.Fatalf("sign-in = %d (identity %v), want 302 and a new identity", resp.StatusCode, rowErr)
				}
				if row.UserID == owner.ID || row.LinkedVia != sqlcgen.IdentityLinkedViaAdmin {
					t.Errorf("identity = %v via %s, want a new user's own sign-in identity, never the old owner %v", row.UserID, row.LinkedVia, owner.ID)
				}
				if got := sessionUser(ctx, t, narvipg.NewUserSessionStore(target.pool), resp); got != row.UserID {
					t.Errorf("session user = %v, want the new user %v", got, row.UserID)
				}
				newUser, err := narvipg.NewUserStore(target.pool).GetByID(ctx, row.UserID)
				if err != nil || newUser.PrimaryEmail != email {
					t.Errorf("new user = %+v (%v), want primary email %s", newUser, err, email)
				}
			})
		}
	}
}

// TestCrossProvider_AddressMovedAtProvider follows one address from one
// person to another, end to end. Person A signs in with GitHub on e1, then
// GitHub moves A's primary address to e2 and A signs in again: A's
// identity and primary email move to e2. From then on e1 names no one: a
// Slack member presenting it gets the link prompt, and person B signing in
// through OIDC with it becomes a new user, not A. Once B has, e1 is B's
// evidence, and the Slack member links to B.
func TestCrossProvider_AddressMovedAtProvider(t *testing.T) {
	ctx := context.Background()
	const (
		e1 = "moved-first@example.com"
		e2 = "moved-second@example.com"
	)

	githubRig := newTestRig(t, defaultRiggedOptions())
	githubRig.github.setEmails([]map[string]any{{"email": e1, "primary": true, "verified": true}})
	if resp := githubSignIn(t, githubRig, "moved-first-code"); resp.StatusCode != http.StatusFound {
		t.Fatalf("A's first sign-in status = %d, want %d", resp.StatusCode, http.StatusFound)
	}
	identityA, err := githubRig.identities.GetByProviderAndExternalID(ctx, sqlcgen.IdentityProviderGithub, fakeGitHubUserID)
	if err != nil {
		t.Fatalf("GetByProviderAndExternalID: %v", err)
	}
	userA := identityA.UserID

	githubRig.github.setEmails([]map[string]any{{"email": e2, "primary": true, "verified": true}})
	if resp := githubSignIn(t, githubRig, "moved-second-code"); resp.StatusCode != http.StatusFound {
		t.Fatalf("A's second sign-in status = %d, want %d", resp.StatusCode, http.StatusFound)
	}
	identityA, err = githubRig.identities.GetByProviderAndExternalID(ctx, sqlcgen.IdentityProviderGithub, fakeGitHubUserID)
	if err != nil {
		t.Fatalf("GetByProviderAndExternalID: %v", err)
	}
	a, err := githubRig.users.GetByID(ctx, userA)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if identityA.UserID != userA || identityA.Email == nil || *identityA.Email != e2 || a.PrimaryEmail != e2 {
		t.Fatalf("after A's second sign-in: identity %v carries %v, primary %q, want A's identity and primary on %s", identityA.UserID, identityA.Email, a.PrimaryEmail, e2)
	}

	slackDeps := identitylink.Deps{
		Pool:           githubRig.pool,
		Users:          githubRig.users,
		Identities:     githubRig.identities,
		LinkPrompts:    githubRig.linkPrompts,
		AuditLog:       githubRig.auditLog,
		PublicBaseURL:  "https://narvi.example.com",
		PromptTTL:      time.Hour,
		EvidenceMaxAge: platform.DefaultTimeouts().IdentityEmailEvidenceMaxAge,
	}
	res, err := identitylink.Resolve(ctx, slackDeps, sqlcgen.IdentityProviderSlack, "U-MOVED-FIRST", identitylink.ProfileEmail{Address: e1, Verified: true}, true)
	if err != nil {
		t.Fatalf("Resolve (before B): %v", err)
	}
	if res.UserID.Valid || res.MagicLinkURL == "" {
		t.Errorf("Slack member on %s before B = %+v, want the link prompt and no link", e1, res)
	}

	oidcRig := oidcRigOnPool(t, githubRig.pool, defaultOIDCRiggedOptions())
	resp := oidcSignIn(t, oidcRig, "person-b", e1, "person-b-code")
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("B's sign-in status = %d, want %d: no member holds %s any more", resp.StatusCode, http.StatusFound, e1)
	}
	identityB, err := oidcRig.identities.GetByProviderAndExternalID(ctx, sqlcgen.IdentityProviderOidc, oidcRig.provider.issuer()+"|person-b")
	if err != nil {
		t.Fatalf("GetByProviderAndExternalID (B): %v", err)
	}
	if identityB.UserID == userA {
		t.Fatalf("B's identity joined A's account %v", userA)
	}
	if got := sessionUser(ctx, t, oidcRig.userSessions, resp); got != identityB.UserID {
		t.Errorf("B's session user = %v, want %v", got, identityB.UserID)
	}

	res, err = identitylink.Resolve(ctx, slackDeps, sqlcgen.IdentityProviderSlack, "U-MOVED-SECOND", identitylink.ProfileEmail{Address: e1, Verified: true}, true)
	if err != nil {
		t.Fatalf("Resolve (after B): %v", err)
	}
	if !res.AutoLinked || res.UserID != identityB.UserID {
		t.Errorf("Slack member on %s after B = %+v, want an automatic link to B %v", e1, res, identityB.UserID)
	}
}

// auditDetailOf decodes one audit row's detail.
func auditDetailOf(t *testing.T, row sqlcgen.AuditLog) map[string]any {
	t.Helper()
	var detail map[string]any
	if err := json.Unmarshal(row.DetailJson, &detail); err != nil {
		t.Fatalf("decode audit detail: %v", err)
	}
	return detail
}

// slackDepsOnPool is the identitylink.Deps Slack ingress resolves with,
// on pool.
func slackDepsOnPool(pool *pgxpool.Pool) identitylink.Deps {
	return identitylink.Deps{
		Pool:           pool,
		Users:          narvipg.NewUserStore(pool),
		Identities:     narvipg.NewIdentityStore(pool),
		LinkPrompts:    narvipg.NewIdentityLinkPromptStore(pool),
		AuditLog:       narvipg.NewAuditLogStore(pool),
		PublicBaseURL:  "https://narvi.example.com",
		PromptTTL:      time.Hour,
		EvidenceMaxAge: platform.DefaultTimeouts().IdentityEmailEvidenceMaxAge,
	}
}

// TestFirstSignIn_AnAddressAnotherMemberHoldsIsNeverMerged proves the
// held-address rule against a returning sign-in that presents another
// member's address. M signs in with GitHub; V signs in with OIDC and holds
// V's address as their primary email; then M's GitHub account presents
// V's address and M signs in again, which stamps it on M's GitHub
// identity. From then on, recent evidence names M for V's address, but V
// holds it: V's new Slack account gets the link prompt, and V's first
// sign-in under a new OIDC subject is refused -- as a same-provider
// conflict naming V when V's own evidence has aged out (V already has an
// identity under that issuer, so a force-link onto V would give V two), as
// ambiguous when it is still recent. Neither ever lands on M, and M's
// primary email does not move onto V's address.
func TestFirstSignIn_AnAddressAnotherMemberHoldsIsNeverMerged(t *testing.T) {
	const (
		emailM = "member-m@example.com"
		emailV = "member-v@example.com"
	)
	for _, tt := range []struct {
		name       string
		ageV       bool
		wantAction string
	}{
		{"the holder's own evidence aged out", true, "identity.oidc_already_linked"},
		{"the holder's own evidence still recent", false, "identity.oidc_ambiguous_match"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			githubRig := newTestRig(t, defaultRiggedOptions())
			githubRig.github.setEmails([]map[string]any{{"email": emailM, "primary": true, "verified": true}})
			if resp := githubSignIn(t, githubRig, "m-first"); resp.StatusCode != http.StatusFound {
				t.Fatalf("M's first sign-in status = %d, want %d", resp.StatusCode, http.StatusFound)
			}
			identityM, err := githubRig.identities.GetByProviderAndExternalID(ctx, sqlcgen.IdentityProviderGithub, fakeGitHubUserID)
			if err != nil {
				t.Fatalf("GetByProviderAndExternalID (M): %v", err)
			}

			oidcRig := oidcRigOnPool(t, githubRig.pool, defaultOIDCRiggedOptions())
			if resp := oidcSignIn(t, oidcRig, "member-v", emailV, "v-first"); resp.StatusCode != http.StatusFound {
				t.Fatalf("V's first sign-in status = %d, want %d", resp.StatusCode, http.StatusFound)
			}
			identityV, err := oidcRig.identities.GetByProviderAndExternalID(ctx, sqlcgen.IdentityProviderOidc, oidcRig.provider.issuer()+"|member-v")
			if err != nil {
				t.Fatalf("GetByProviderAndExternalID (V): %v", err)
			}
			if tt.ageV {
				stampIdentityAgo(ctx, t, githubRig.pool, identityV.ID, agedEvidence)
			}

			githubRig.github.setEmails([]map[string]any{{"email": emailV, "primary": true, "verified": true}})
			resp := githubSignIn(t, githubRig, "m-second")
			if resp.StatusCode != http.StatusFound || sessionUser(ctx, t, githubRig.userSessions, resp) != identityM.UserID {
				t.Fatalf("M's returning sign-in = %d, want 302 into M's own account", resp.StatusCode)
			}
			m, err := githubRig.users.GetByID(ctx, identityM.UserID)
			if err != nil || m.PrimaryEmail != emailM {
				t.Errorf("M's primary email = %q (%v), want %s: V holds the presented address", m.PrimaryEmail, err, emailM)
			}

			res, err := identitylink.Resolve(ctx, slackDepsOnPool(githubRig.pool), sqlcgen.IdentityProviderSlack, "U-MEMBER-V-NEW", identitylink.ProfileEmail{Address: emailV, Verified: true}, true)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if res.UserID.Valid || res.AutoLinked || res.MagicLinkURL == "" {
				t.Errorf("V's new Slack account = %+v, want the link prompt and no link (never M %v)", res, identityM.UserID)
			}

			resp = oidcSignIn(t, oidcRig, "member-v-new", emailV, "v-new-subject")
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("V's new OIDC subject status = %d, want 403", resp.StatusCode)
			}
			for _, c := range resp.Cookies() {
				if c.Name == platform.AuthSessionCookieName && c.Value != "" {
					t.Errorf("a session was minted for the refused sign-in")
				}
			}
			newSubject := oidcRig.provider.issuer() + "|member-v-new"
			if row, err := oidcRig.identities.GetByProviderAndExternalID(ctx, sqlcgen.IdentityProviderOidc, newSubject); !errorsIsNoRows(err) {
				t.Errorf("identity for V's new subject = %+v (%v), want none", row, err)
			}
			rows := getAuditLogRowsForResource(ctx, t, githubRig.pool, "identity", newSubject)
			if len(rows) != 1 || rows[0].Action != tt.wantAction {
				t.Fatalf("audit rows for V's new subject = %+v, want exactly one %s", rows, tt.wantAction)
			}
			if tt.wantAction == "identity.oidc_already_linked" {
				if holder := auditDetailOf(t, rows[0])["matched_user_id"]; holder != identityV.UserID.String() {
					t.Errorf("matched_user_id = %v, want V %v", holder, identityV.UserID)
				}
			}
		})
	}
}

// TestFirstSignIn_HeldAfterAnIssuerMoveRecoversByAdminForceLink proves the
// recovery from a held refusal, on the case that needs it most: a
// deployment moved to a new OIDC issuer. D signed in through the old
// issuer, whose row is now unstamped (as every row is right after this
// change ships) or past the limit. D's first sign-in through the new
// issuer finds no recent evidence and D's own primary email, and is
// refused as held; the audit entry names the provider, the new subject's
// external id and D. An admin force-links exactly that through the members
// API (an identity that has never signed in), and D's next sign-in through
// the new issuer lands on D, recording the email it presents.
func TestFirstSignIn_HeldAfterAnIssuerMoveRecoversByAdminForceLink(t *testing.T) {
	const email = "dana@example.com"
	for _, tt := range []struct {
		name  string
		stamp func(ctx context.Context, t *testing.T, pool *pgxpool.Pool, id pgtype.UUID)
	}{
		{"the old issuer's row unstamped", func(ctx context.Context, t *testing.T, pool *pgxpool.Pool, id pgtype.UUID) {
			if _, err := pool.Exec(ctx, `UPDATE identities SET email_checked_at = NULL WHERE id = $1`, id); err != nil {
				t.Fatalf("unstamp: %v", err)
			}
		}},
		{"the old issuer's row past the limit", func(ctx context.Context, t *testing.T, pool *pgxpool.Pool, id pgtype.UUID) {
			stampIdentityAgo(ctx, t, pool, id, agedEvidence)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			oldIssuer := newOIDCTestRig(t, defaultOIDCRiggedOptions())
			if resp := oidcSignIn(t, oldIssuer, "dana", email, "old-issuer"); resp.StatusCode != http.StatusFound {
				t.Fatalf("sign-in through the old issuer = %d, want 302", resp.StatusCode)
			}
			oldRow, err := oldIssuer.identities.GetByProviderAndExternalID(ctx, sqlcgen.IdentityProviderOidc, oldIssuer.provider.issuer()+"|dana")
			if err != nil {
				t.Fatalf("GetByProviderAndExternalID (old issuer): %v", err)
			}
			dana := oldRow.UserID
			tt.stamp(ctx, t, oldIssuer.pool, oldRow.ID)

			newIssuer := oidcRigOnPool(t, oldIssuer.pool, defaultOIDCRiggedOptions())
			if resp := oidcSignIn(t, newIssuer, "dana", email, "new-issuer-refused"); resp.StatusCode != http.StatusForbidden {
				t.Fatalf("first sign-in through the new issuer = %d, want 403 (held)", resp.StatusCode)
			}
			newExternalID := newIssuer.provider.issuer() + "|dana"
			rows := getAuditLogRowsForResource(ctx, t, oldIssuer.pool, "identity", newExternalID)
			if len(rows) != 1 || rows[0].Action != "identity.oidc_email_held" {
				t.Fatalf("audit rows = %+v, want exactly one identity.oidc_email_held", rows)
			}
			detail := auditDetailOf(t, rows[0])
			if detail["provider"] != "oidc" || detail["external_id"] != newExternalID || detail["held_by_user_id"] != dana.String() {
				t.Fatalf("held detail = %v, want provider oidc, external_id %s, held_by_user_id %v", detail, newExternalID, dana)
			}

			// An admin force-links exactly what the entry names, through the
			// members API.
			pool := oldIssuer.pool
			users, identities, sessions := narvipg.NewUserStore(pool), narvipg.NewIdentityStore(pool), narvipg.NewUserSessionStore(pool)
			admin, err := users.Create(ctx, sqlcgen.CreateUserParams{PrimaryEmail: "issuer-move-admin@example.com", DisplayName: "Admin", Role: sqlcgen.UserRoleAdmin})
			if err != nil {
				t.Fatalf("create admin: %v", err)
			}
			const adminToken = "issuer-move-admin-session"
			if _, err := sessions.Create(ctx, sqlcgen.CreateUserSessionParams{
				UserID: admin.ID, TokenHash: platform.HashToken(adminToken),
				ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
			}); err != nil {
				t.Fatalf("create admin session: %v", err)
			}
			router := chi.NewRouter()
			router.With(auth.Middleware(sessions, users)).Post("/api/members/{userID}/identities",
				httpapi.LinkMemberIdentity(pool, users, identities, narvipg.NewAuditLogStore(pool)))
			api := httptest.NewServer(router)
			t.Cleanup(api.Close)
			body, err := json.Marshal(map[string]any{"provider": detail["provider"], "externalId": detail["external_id"]})
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, api.URL+"/api/members/"+detail["held_by_user_id"].(string)+"/identities", strings.NewReader(string(body)))
			if err != nil {
				t.Fatalf("build request: %v", err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(&http.Cookie{Name: platform.AuthSessionCookieName, Value: adminToken})
			linkResp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("POST force-link: %v", err)
			}
			_ = linkResp.Body.Close()
			if linkResp.StatusCode != http.StatusCreated {
				t.Fatalf("force-link status = %d, want 201", linkResp.StatusCode)
			}

			resp := oidcSignIn(t, newIssuer, "dana", email, "new-issuer-linked")
			if resp.StatusCode != http.StatusFound {
				t.Fatalf("sign-in through the new issuer after the force-link = %d, want 302", resp.StatusCode)
			}
			if got := sessionUser(ctx, t, sessions, resp); got != dana {
				t.Errorf("session user = %v, want D %v", got, dana)
			}
			linked, err := identities.GetByProviderAndExternalID(ctx, sqlcgen.IdentityProviderOidc, newExternalID)
			if err != nil {
				t.Fatalf("GetByProviderAndExternalID (new issuer): %v", err)
			}
			if linked.UserID != dana || linked.LinkedVia != sqlcgen.IdentityLinkedViaAdmin || linked.Email == nil || *linked.Email != email || !identityStampedJustNow(ctx, t, pool, linked.ID) {
				t.Errorf("new-issuer identity = %v via %s carrying %v, want D's admin link carrying %s, stamped just now", linked.UserID, linked.LinkedVia, linked.Email, email)
			}
		})
	}
}

// TestFirstSignIn_SeededMember follows a member seeded from a manifest --
// primary email the manifest address, and a GitHub identity carrying it
// unverified, as seeding writes them -- through both orders of sign-in.
// The manifest address stays theirs: a GitHub sign-in presenting another
// address never moves their primary email, since no provider confirmed
// the manifest address. Their OIDC sign-in on the manifest address merges
// onto them only once their GitHub identity confirmed it; otherwise it is
// refused as held, naming them, and never becomes a second account.
func TestFirstSignIn_SeededMember(t *testing.T) {
	const (
		manifest = "alice@corp.example"
		personal = "alice@personal.example"
	)
	for _, tt := range []struct {
		name string
		// githubPresents is the address GitHub presents at a GitHub sign-in
		// before the OIDC one; "" for no GitHub sign-in.
		githubPresents string
		wantMerged     bool
	}{
		{"GitHub first, presenting the manifest address", manifest, true},
		{"GitHub first, presenting another address", personal, false},
		{"OIDC first", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			allow := auth.AllowlistConfig{EmailDomains: []string{"corp.example", "personal.example"}}
			githubRig := newTestRig(t, riggedOptions{allowlist: allow})
			seeded, err := githubRig.users.Create(ctx, sqlcgen.CreateUserParams{PrimaryEmail: manifest, DisplayName: "Alice", Role: sqlcgen.UserRoleAdmin})
			if err != nil {
				t.Fatalf("seed user: %v", err)
			}
			m := manifest
			if _, err := githubRig.identities.Create(ctx, sqlcgen.CreateIdentityParams{
				UserID: seeded.ID, Provider: sqlcgen.IdentityProviderGithub, ExternalID: fakeGitHubUserID,
				Email: &m, EmailVerified: false, LinkedVia: sqlcgen.IdentityLinkedViaAdmin,
			}); err != nil {
				t.Fatalf("seed identity: %v", err)
			}

			if tt.githubPresents != "" {
				githubRig.github.setEmails([]map[string]any{{"email": tt.githubPresents, "primary": true, "verified": true}})
				resp := githubSignIn(t, githubRig, "seeded-github")
				if resp.StatusCode != http.StatusFound || sessionUser(ctx, t, githubRig.userSessions, resp) != seeded.ID {
					t.Fatalf("GitHub sign-in = %d, want 302 into the seeded member", resp.StatusCode)
				}
			}
			if reread, err := githubRig.users.GetByID(ctx, seeded.ID); err != nil || reread.PrimaryEmail != manifest {
				t.Errorf("primary email = %q (%v), want the manifest address %s kept", reread.PrimaryEmail, err, manifest)
			}
			if moves := auditActions(ctx, t, githubRig.pool, "user", seeded.ID.String())["user.primary_email_changed"]; len(moves) != 0 {
				t.Errorf("user.primary_email_changed entries = %d, want 0", len(moves))
			}

			oidcRig := oidcRigOnPool(t, githubRig.pool, oidcRiggedOptions{allowlist: allow})
			resp := oidcSignIn(t, oidcRig, "alice", manifest, "seeded-oidc")
			externalID := oidcRig.provider.issuer() + "|alice"
			row, rowErr := oidcRig.identities.GetByProviderAndExternalID(ctx, sqlcgen.IdentityProviderOidc, externalID)
			var users int
			if err := githubRig.pool.QueryRow(ctx, `SELECT count(*) FROM users`).Scan(&users); err != nil {
				t.Fatalf("count users: %v", err)
			}
			if users != 1 {
				t.Errorf("users = %d, want the seeded member alone: never a second account", users)
			}
			if tt.wantMerged {
				if resp.StatusCode != http.StatusFound || rowErr != nil || row.UserID != seeded.ID || sessionUser(ctx, t, oidcRig.userSessions, resp) != seeded.ID {
					t.Errorf("OIDC sign-in = %d (identity %+v, %v), want a merge onto the seeded member %v", resp.StatusCode, row, rowErr, seeded.ID)
				}
				return
			}
			if resp.StatusCode != http.StatusForbidden || !errorsIsNoRows(rowErr) {
				t.Fatalf("OIDC sign-in = %d (identity %+v, %v), want 403 and no identity", resp.StatusCode, row, rowErr)
			}
			rows := getAuditLogRowsForResource(ctx, t, githubRig.pool, "identity", externalID)
			if len(rows) != 1 || rows[0].Action != "identity.oidc_email_held" || auditDetailOf(t, rows[0])["held_by_user_id"] != seeded.ID.String() {
				t.Errorf("audit rows = %+v, want one identity.oidc_email_held naming the seeded member %v", rows, seeded.ID)
			}
		})
	}
}

// TestFirstSignIn_AnAutomaticLinkNeverRenewsEvidence proves evidence is
// first-hand: U signs in with GitHub, and while U's confirmation is still
// inside the limit a Slack account presenting the same address links to U
// automatically, stamped now. Once U's own confirmation is past the limit
// -- the Slack row's still within it -- nothing names U any more: another
// Slack account gets the link prompt, and a first OIDC sign-in on the
// address is refused as held by U, never merged onto U.
func TestFirstSignIn_AnAutomaticLinkNeverRenewsEvidence(t *testing.T) {
	ctx := context.Background()
	const email = "chain@example.com"
	day := 24 * time.Hour

	githubRig := newTestRig(t, defaultRiggedOptions())
	githubRig.github.setEmails([]map[string]any{{"email": email, "primary": true, "verified": true}})
	if resp := githubSignIn(t, githubRig, "chain-github"); resp.StatusCode != http.StatusFound {
		t.Fatalf("U's sign-in status = %d, want 302", resp.StatusCode)
	}
	identityU, err := githubRig.identities.GetByProviderAndExternalID(ctx, sqlcgen.IdentityProviderGithub, fakeGitHubUserID)
	if err != nil {
		t.Fatalf("GetByProviderAndExternalID (U): %v", err)
	}
	stampIdentityAgo(ctx, t, githubRig.pool, identityU.ID, 40*day)

	deps := slackDepsOnPool(githubRig.pool)
	res, err := identitylink.Resolve(ctx, deps, sqlcgen.IdentityProviderSlack, "U-CHAIN-FIRST", identitylink.ProfileEmail{Address: email, Verified: true}, true)
	if err != nil {
		t.Fatalf("Resolve (inside the window): %v", err)
	}
	if !res.AutoLinked || res.UserID != identityU.UserID {
		t.Fatalf("Slack account inside the window = %+v, want an automatic link to U %v", res, identityU.UserID)
	}
	slackRow, err := githubRig.identities.GetByProviderAndExternalID(ctx, sqlcgen.IdentityProviderSlack, "U-CHAIN-FIRST")
	if err != nil {
		t.Fatalf("GetByProviderAndExternalID (Slack): %v", err)
	}

	// Thirty days later.
	stampIdentityAgo(ctx, t, githubRig.pool, identityU.ID, 70*day)
	stampIdentityAgo(ctx, t, githubRig.pool, slackRow.ID, 30*day)

	res, err = identitylink.Resolve(ctx, deps, sqlcgen.IdentityProviderSlack, "U-CHAIN-SECOND", identitylink.ProfileEmail{Address: email, Verified: true}, true)
	if err != nil {
		t.Fatalf("Resolve (after the window): %v", err)
	}
	if res.UserID.Valid || res.AutoLinked || res.MagicLinkURL == "" {
		t.Errorf("Slack account after the window = %+v, want the link prompt and no link", res)
	}

	oidcRig := oidcRigOnPool(t, githubRig.pool, defaultOIDCRiggedOptions())
	resp := oidcSignIn(t, oidcRig, "chain", email, "chain-oidc")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("first OIDC sign-in after the window = %d, want 403 (held by U, never merged)", resp.StatusCode)
	}
	externalID := oidcRig.provider.issuer() + "|chain"
	if row, err := oidcRig.identities.GetByProviderAndExternalID(ctx, sqlcgen.IdentityProviderOidc, externalID); !errorsIsNoRows(err) {
		t.Errorf("identity = %+v (%v), want none", row, err)
	}
	rows := getAuditLogRowsForResource(ctx, t, githubRig.pool, "identity", externalID)
	if len(rows) != 1 || rows[0].Action != "identity.oidc_email_held" || auditDetailOf(t, rows[0])["held_by_user_id"] != identityU.UserID.String() {
		t.Errorf("audit rows = %+v, want one identity.oidc_email_held naming U %v", rows, identityU.UserID)
	}
}

// setUserID makes the fake GitHub API sign in another GitHub account.
func (f *fakeGitHubAPI) setUserID(id int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.userID = id
}

// TestFirstSignIn_HeldByAMemberWithTheSameProviderIsASameProviderConflict
// proves a held address never sends the admin to a force-link that would
// give the holder two identities of one provider. G1 signs in and holds
// the address; G1's identity is then unstamped or past the limit, so no
// recent evidence names G1. A second account of the same provider on the
// same address -- another GitHub account, or another subject under the
// same OIDC issuer -- is refused as a same-provider conflict naming G1, as
// on a match, never as held. (A different OIDC issuer is no conflict and
// stays held: TestFirstSignIn_HeldAfterAnIssuerMoveRecoversByAdminForceLink.)
func TestFirstSignIn_HeldByAMemberWithTheSameProviderIsASameProviderConflict(t *testing.T) {
	const email = "gina@example.com"
	stamps := []struct {
		name  string
		apply func(ctx context.Context, t *testing.T, pool *pgxpool.Pool, id pgtype.UUID)
	}{
		{"unstamped", func(ctx context.Context, t *testing.T, pool *pgxpool.Pool, id pgtype.UUID) {
			if _, err := pool.Exec(ctx, `UPDATE identities SET email_checked_at = NULL WHERE id = $1`, id); err != nil {
				t.Fatalf("unstamp: %v", err)
			}
		}},
		{"past the limit", func(ctx context.Context, t *testing.T, pool *pgxpool.Pool, id pgtype.UUID) {
			stampIdentityAgo(ctx, t, pool, id, agedEvidence)
		}},
	}
	for _, provider := range []string{"github", "oidc"} {
		for _, stamp := range stamps {
			t.Run(provider+", "+stamp.name, func(t *testing.T) {
				ctx := context.Background()
				var (
					pool         *pgxpool.Pool
					first        sqlcgen.Identity
					signInSecond func() *http.Response
					secondID     string
					action       string
				)
				if provider == "github" {
					rig := newTestRig(t, defaultRiggedOptions())
					rig.github.setEmails([]map[string]any{{"email": email, "primary": true, "verified": true}})
					if resp := githubSignIn(t, rig, "g1"); resp.StatusCode != http.StatusFound {
						t.Fatalf("G1's sign-in status = %d, want 302", resp.StatusCode)
					}
					var err error
					if first, err = rig.identities.GetByProviderAndExternalID(ctx, sqlcgen.IdentityProviderGithub, fakeGitHubUserID); err != nil {
						t.Fatalf("GetByProviderAndExternalID (G1): %v", err)
					}
					pool, secondID, action = rig.pool, "777000222", "identity.github_already_linked"
					signInSecond = func() *http.Response {
						rig.github.setUserID(777000222)
						return githubSignIn(t, rig, "g2")
					}
				} else {
					rig := newOIDCTestRig(t, defaultOIDCRiggedOptions())
					if resp := oidcSignIn(t, rig, "g1", email, "g1"); resp.StatusCode != http.StatusFound {
						t.Fatalf("G1's sign-in status = %d, want 302", resp.StatusCode)
					}
					var err error
					if first, err = rig.identities.GetByProviderAndExternalID(ctx, sqlcgen.IdentityProviderOidc, rig.provider.issuer()+"|g1"); err != nil {
						t.Fatalf("GetByProviderAndExternalID (G1): %v", err)
					}
					pool, secondID, action = rig.pool, rig.provider.issuer()+"|g2", "identity.oidc_already_linked"
					signInSecond = func() *http.Response { return oidcSignIn(t, rig, "g2", email, "g2") }
				}
				stamp.apply(ctx, t, pool, first.ID)

				resp := signInSecond()
				body, _ := io.ReadAll(resp.Body)
				if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "not authorized to sign up") {
					t.Fatalf("second account's sign-in = %d %q, want 403 with the generic refusal", resp.StatusCode, body)
				}
				var identities int
				if err := pool.QueryRow(ctx, `SELECT count(*) FROM identities WHERE external_id = $1`, secondID).Scan(&identities); err != nil {
					t.Fatalf("count identities: %v", err)
				}
				if identities != 0 {
					t.Errorf("identities for the second account = %d, want 0", identities)
				}
				rows := getAuditLogRowsForResource(ctx, t, pool, "identity", secondID)
				if len(rows) != 1 || rows[0].Action != action {
					t.Fatalf("audit rows for the second account = %+v, want exactly one %s (never a held entry)", rows, action)
				}
				detail := auditDetailOf(t, rows[0])
				if detail["matched_user_id"] != first.UserID.String() || detail["provider"] != provider || detail["external_id"] != secondID {
					t.Errorf("detail = %v, want matched_user_id %v, provider %s, external_id %s", detail, first.UserID, provider, secondID)
				}
			})
		}
	}
}

// TestFirstSignIn_IssuerMoveWithRecentEvidenceLinksAutomatically is the
// other half of an issuer move: a member whose old-issuer identity was
// confirmed within IdentityEmailEvidenceMaxAge needs no admin -- their
// first sign-in through the new issuer is linked onto them automatically,
// a different issuer being no same-provider conflict.
func TestFirstSignIn_IssuerMoveWithRecentEvidenceLinksAutomatically(t *testing.T) {
	ctx := context.Background()
	const email = "ivy@example.com"
	oldIssuer := newOIDCTestRig(t, defaultOIDCRiggedOptions())
	if resp := oidcSignIn(t, oldIssuer, "ivy", email, "old-issuer"); resp.StatusCode != http.StatusFound {
		t.Fatalf("sign-in through the old issuer = %d, want 302", resp.StatusCode)
	}
	oldRow, err := oldIssuer.identities.GetByProviderAndExternalID(ctx, sqlcgen.IdentityProviderOidc, oldIssuer.provider.issuer()+"|ivy")
	if err != nil {
		t.Fatalf("GetByProviderAndExternalID (old issuer): %v", err)
	}
	stampIdentityAgo(ctx, t, oldIssuer.pool, oldRow.ID, 10*24*time.Hour)

	newIssuer := oidcRigOnPool(t, oldIssuer.pool, defaultOIDCRiggedOptions())
	resp := oidcSignIn(t, newIssuer, "ivy", email, "new-issuer")
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("first sign-in through the new issuer = %d, want 302 (linked automatically)", resp.StatusCode)
	}
	if got := sessionUser(ctx, t, newIssuer.userSessions, resp); got != oldRow.UserID {
		t.Errorf("session user = %v, want the member %v", got, oldRow.UserID)
	}
	linked, err := newIssuer.identities.GetByProviderAndExternalID(ctx, sqlcgen.IdentityProviderOidc, newIssuer.provider.issuer()+"|ivy")
	if err != nil || linked.UserID != oldRow.UserID || linked.LinkedVia != sqlcgen.IdentityLinkedViaAutoEmail {
		t.Errorf("new-issuer identity = %+v (%v), want an automatic link onto %v", linked, err, oldRow.UserID)
	}
}
