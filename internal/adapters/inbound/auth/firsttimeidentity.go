package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/auditlog"
	"github.com/narvidev/narvi/internal/app/identitylink"
	domainidentitylink "github.com/narvidev/narvi/internal/domain/identitylink"
)

// firstTimeIdentityDeps bundles resolveFirstTimeIdentity's own store
// dependencies -- the shared subset of NewCallbackHandler's/
// NewOIDCCallbackHandler's own params this merge logic needs
// (pool/users/identities/auditLog/linkPrompts), plus evidenceMaxAge,
// platform.Timeouts.IdentityEmailEvidenceMaxAge, which MatchUserIDs counts
// evidence within. Allowlist evaluation is deliberately NOT included here
// -- see resolveFirstTimeIdentity's own checkAllowed parameter.
type firstTimeIdentityDeps struct {
	pool           *pgxpool.Pool
	users          *postgres.UserStore
	identities     *postgres.IdentityStore
	auditLog       *postgres.AuditLogStore
	linkPrompts    *postgres.IdentityLinkPromptStore
	evidenceMaxAge time.Duration
}

// linkDeps builds the identitylink.Deps the first-time merge and the
// returning-user refresh share, from the SAME stores the callback holds.
func (d firstTimeIdentityDeps) linkDeps() identitylink.Deps {
	return identitylink.Deps{
		Pool:           d.pool,
		Users:          d.users,
		Identities:     d.identities,
		AuditLog:       d.auditLog,
		LinkPrompts:    d.linkPrompts,
		EvidenceMaxAge: d.evidenceMaxAge,
	}
}

// firstTimeOutcome is resolveFirstTimeIdentity's own generic verdict.
// Each caller (callback.go/oidccallback.go) translates it into that
// caller's own named CallbackOutcome/OIDCCallbackOutcome for logging, so
// this package's server-side log lines keep their existing,
// provider-specific vocabulary (outcome=first_time_allowed vs.
// outcome=oidc_first_time_allowed) even though the underlying decision is
// now made in exactly one place.
type firstTimeOutcome int

const (
	firstTimeAutoLinked firstTimeOutcome = iota
	firstTimeCreated
	firstTimeDenied
	firstTimeAmbiguous
	// firstTimeSameProviderConflict (review round 2, findings P2/P3): the
	// single matched user already has an identity for THIS SAME provider
	// (any other github external_id, or an oidc identity under the SAME
	// issuer -- see identityConflictsWithExistingProvider's own doc
	// comment). Refused, never merged: every one of scmcredentials.go's
	// own GetByUserAndProvider callers (that query is ":one", no ORDER
	// BY) assumes at most one identity per (user, provider), so silently
	// attaching a second one would leave credentials/attribution
	// pinned to whichever row Postgres happens to scan first -- often
	// the OLDER one, never the account that just signed in.
	firstTimeSameProviderConflict
	// firstTimeEmailHeld (§13.2): the email is some member's primary email,
	// and that member is not the one user the recent evidence names --
	// either no evidence names anyone, or it names someone else. Refused,
	// never merged (a primary email is no evidence on its own, and never
	// given to anyone else) and never created (users.primary_email is
	// UNIQUE). Audited with the holder, for an admin's force-link.
	firstTimeEmailHeld
)

// resolveFirstTimeIdentity implements §13.2 step 3's own email-based graph
// merge for a FIRST-TIME (provider, externalID) identity -- i.e. the
// caller has already run GetByProviderAndExternalID and gotten
// pgx.ErrNoRows for this exact (provider, externalID) pair. Shared,
// verbatim, by BOTH callback.go's GitHub callback and oidccallback.go's
// OIDC callback (§41.3: "the graph merges on verified email exactly as
// §13.2 step 3").
//
// # Why this exists (review round 1, findings O1/O2/O9)
//
// Before this function existed, only the OIDC callback ran this merge --
// resolveOIDCUser called identitylink.MatchUserIDs/AutoLink directly. The
// GitHub callback's own first-time branch went straight from an identity
// lookup miss to the allowlist to createUserAndIdentity, with no email
// match at all. Once OIDC sign-in could create a user with no GitHub
// identity (this Step's own whole point), that gap became reachable: an
// OIDC-only user's LATER GitHub sign-in with the SAME verified email hit
// users.primary_email's own UNIQUE constraint and failed with a 500, and
// a case-DIFFERENT verified email (users.primary_email is a plain,
// case-sensitive UNIQUE) silently created a SECOND user for the same
// person instead of erroring -- either way, never the §13.2 merge §41.3
// promises ("an OIDC-only user can link GitHub later through the
// ordinary GitHub flow"). Sharing this ONE function between both
// callbacks is what makes that structurally impossible now: neither
// caller ever reaches its own createFirstTime closure without
// identitylink.MatchEmail first proving that no user's recent evidence
// carries the email and that no member holds it as their primary email,
// both case-insensitively -- so createUserAndIdentity/
// createOIDCUserAndIdentity can never again attempt to INSERT a users row
// whose lower(primary_email) collides with an existing one.
//
// # Recent first-hand evidence, and held addresses (§13.2)
//
// identitylink.MatchEmail decides, the same way it does for Slack and
// Linear. Evidence is a GitHub or OIDC identity's email confirmed within
// IdentityEmailEvidenceMaxAge; users.primary_email is not evidence on its
// own, but a member's primary email is never given to anyone else. So an
// email whose only trace is old -- a primary email seeded from a manifest,
// one left behind by a sign-in identity an admin has since unlinked, an
// identity nobody has signed in with for longer than the limit -- merges
// onto no one, and when some member holds it, so does an email whose
// recent evidence names another user: the sign-in is refused
// (firstTimeEmailHeld), never merged or created.
//
// The recovery from a held refusal is an admin's force-link of the refused
// identity onto the holder (POST /api/members/{userID}/identities, body
// {provider, externalId}): the held audit entry carries exactly that --
// provider, external_id and held_by_user_id -- and the identity's next
// sign-in is then a returning one, onto the holder. A holder who already
// has a conflicting identity for the same provider is never held: that
// sign-in is refused as a same-provider conflict instead, as a match on
// them would be, since a force-link would give them two identities of one
// provider; were an admin ever to force-link one anyway, the member's
// existing identity for that provider must be unlinked first. After a
// deployment moves to a new OIDC issuer -- a different issuer is no
// same-provider conflict -- a member whose old-issuer identity was
// confirmed within IdentityEmailEvidenceMaxAge is linked automatically at
// their first sign-in through the new issuer; the others (an old-issuer
// row unstamped or past the limit, which the old issuer can no longer
// refresh) are refused as held until an admin force-links the new subject,
// so the move needs an admin who can still sign in (through GitHub, or
// with a session from before the move). Signing in through the original
// provider first helps only while that provider still presents the held
// address, which then refreshes the holder's evidence; it never does for a
// seeded member's manifest address, which no provider confirmed.
//
// # The five branches
//
//   - MatchEmail names exactly one user and no other member holds
//     verifiedEmail (domain/identitylink.VerdictLink), AND that user has no
//     CONFLICTING identity for THIS SAME provider already
//     (identityConflictsWithExistingProvider) -> identitylink.AutoLink's
//     onto that SAME account (firstTimeAutoLinked). checkAllowed is NEVER
//     called on this branch: this user already passed the allowlist once,
//     under whichever identity first created their account -- mirrors
//     resolveOIDCUser's own pre-existing "the allowlist is skipped here
//     too" behavior, now shared rather than re-derived per caller.
//   - The same, but that user ALREADY has a conflicting identity for this
//     same provider (review round 2, findings P2/P3) -> refused, never
//     merged (firstTimeSameProviderConflict), audited under
//     sameProviderAuditAction -- see identityConflictsWithExistingProvider's
//     own doc comment for what "conflicting" means per provider.
//   - A member holds verifiedEmail as their primary email, ignoring case,
//     and the evidence does not name that member alone (VerdictHeld) ->
//     refused. When the holder already has a conflicting identity for
//     this same provider, as a same-provider conflict
//     (firstTimeSameProviderConflict, audited under
//     sameProviderAuditAction), exactly as a match on them would be;
//     otherwise as held (firstTimeEmailHeld), audited under
//     heldAuditAction with provider, external_id and held_by_user_id, best
//     effort like the ambiguous-match refusal below. checkAllowed is never
//     called.
//   - No evidence and no holder (VerdictNone) -> checkAllowed() decides
//     between createFirstTime (a brand-new user+identity,
//     firstTimeCreated) and a denial (firstTimeDenied, no row ever
//     created). checkAllowed is a func, called LAZILY -- exactly once,
//     only on this branch -- so a GitHub caller's own org-membership check
//     (a real network round trip to the GitHub API, checkAnyOrgMembership)
//     is never spent when a merge match already resolved this identity
//     for free.
//   - More than one user's evidence matches (VerdictAmbiguous) -> refused,
//     never a guess (firstTimeAmbiguous), audited under auditAction (each
//     caller's own action string -- e.g. the OIDC callback keeps writing
//     exactly "identity.oidc_ambiguous_match", asserted by this package's
//     own pre-existing tests) -- regardless of what checkAllowed would
//     have said; this branch never even calls it.
//
// # Return shape
//
// (userID, firstTimeAutoLinked/firstTimeCreated, nil) on a success the
// caller should mint a session for; (pgtype.UUID{}, firstTimeDenied/
// firstTimeAmbiguous/firstTimeSameProviderConflict/firstTimeEmailHeld,
// nil) on a clean, already-handled refusal -- err is nil here on
// purpose, exactly like resolveOIDCUser's own pre-existing httpStatus!=0
// convention: these are not failures, they are this function's OWN
// considered verdicts, and the caller's only job is to translate the
// outcome into the right HTTP response; or (pgtype.UUID{}, 0, err) on a
// genuine failure (a DB error, a broken invariant) the caller must turn
// into a 500.
func resolveFirstTimeIdentity(
	ctx context.Context,
	deps firstTimeIdentityDeps,
	provider sqlcgen.IdentityProvider,
	externalID, verifiedEmail string,
	encryptedToken []byte,
	auditAction string,
	sameProviderAuditAction string,
	heldAuditAction string,
	checkAllowed func() bool,
	createFirstTime func(ctx context.Context) (pgtype.UUID, error),
) (pgtype.UUID, firstTimeOutcome, error) {
	linkDeps := deps.linkDeps()

	match, err := identitylink.MatchEmail(ctx, linkDeps, verifiedEmail)
	if err != nil {
		return pgtype.UUID{}, 0, fmt.Errorf("auth: match email: %w", err)
	}

	switch match.Verdict {
	case domainidentitylink.VerdictLink:
		// Review round 2, findings P2/P3: never attach a SECOND identity
		// of the same provider onto the matched user -- see
		// refuseSameProviderConflict.
		refused, err := refuseSameProviderConflict(ctx, deps, match.UserID, provider, externalID, sameProviderAuditAction)
		if err != nil {
			return pgtype.UUID{}, 0, err
		}
		if refused {
			return pgtype.UUID{}, firstTimeSameProviderConflict, nil
		}

		// encryptedToken (review round 1, O1/O2/O9 follow-on): nil for
		// OIDC (never stores a provider token), the caller-supplied,
		// just-obtained GitHub OAuth token for a GitHub merge -- see
		// identitylink.AutoLink's own accessTokenEncrypted doc comment for
		// why omitting this would silently leave a merged GitHub identity
		// with no usable git credential.
		// Verified: true -- verifiedEmail is the provider-verified email
		// both callers pass (GitHub's verified primary email, the OIDC ID
		// token's email with email_verified true).
		res, err := identitylink.AutoLink(ctx, linkDeps, provider, externalID, identitylink.ProfileEmail{Address: verifiedEmail, Verified: true}, match.UserID, encryptedToken)
		if err != nil {
			return pgtype.UUID{}, 0, fmt.Errorf("auth: auto-link first-time identity: %w", err)
		}
		return res.UserID, firstTimeAutoLinked, nil

	case domainidentitylink.VerdictHeld:
		// A holder who already has a conflicting identity for this same
		// provider -- another GitHub account, or an OIDC subject under the
		// same issuer -- is refused as a same-provider conflict, exactly as
		// a match on them would be: the held entry's force-link onto the
		// holder would give them two identities of one provider. A
		// different OIDC issuer is no conflict (an issuer move), so that
		// stays held, for the admin's force-link.
		refused, err := refuseSameProviderConflict(ctx, deps, match.UserID, provider, externalID, sameProviderAuditAction)
		if err != nil {
			return pgtype.UUID{}, 0, err
		}
		if refused {
			return pgtype.UUID{}, firstTimeSameProviderConflict, nil
		}

		// §13.2: another member's address is never merged onto anyone
		// else, nor given to a second user. The entry names exactly what
		// an admin's force-link of this identity onto the holder takes.
		// Audited best effort, exactly like the ambiguous-match refusal
		// below: the refusal is the safe direction.
		auditErr := auditlog.Record(ctx, deps.auditLog, pgtype.UUID{}, heldAuditAction, "identity", externalID, map[string]any{
			"provider":        string(provider),
			"external_id":     externalID,
			"held_by_user_id": match.UserID,
		})
		if auditErr != nil {
			_ = auditErr
		}
		return pgtype.UUID{}, firstTimeEmailHeld, nil

	case domainidentitylink.VerdictAmbiguous:
		// More than one existing user matches this verified email --
		// §13.2's own "never guess" rule. Audited: a human should look at
		// why more than one account shares a verified email. Never blocks
		// the refusal on the audit write failing -- the refusal itself is
		// the safe direction either way; a lost audit row here is an
		// observability gap, not a security one (mirrors resolveOIDCUser's
		// own pre-existing identical discipline).
		auditErr := auditlog.Record(ctx, deps.auditLog, pgtype.UUID{}, auditAction, "identity", externalID, map[string]any{
			"provider":         string(provider),
			"external_id":      externalID,
			"matched_user_ids": match.MatchedUserIDs,
			"matched_count":    len(match.MatchedUserIDs),
		})
		if auditErr != nil {
			_ = auditErr
		}
		return pgtype.UUID{}, firstTimeAmbiguous, nil

	default: // domainidentitylink.VerdictNone
		if !checkAllowed() {
			return pgtype.UUID{}, firstTimeDenied, nil
		}
		createdUserID, createErr := createFirstTime(ctx)
		if createErr != nil {
			return pgtype.UUID{}, 0, fmt.Errorf("auth: create first-time user: %w", createErr)
		}
		return createdUserID, firstTimeCreated, nil
	}
}

// refuseSameProviderConflict refuses -- audited under auditAction, best
// effort -- a first-time (provider, externalID) identity that would give
// userIDStr a SECOND identity of the same provider
// (identityConflictsWithExistingProvider): the user the email matches, or
// the member who holds it. Reports whether it refused. Audited exactly
// like the ambiguous-match refusal -- same sink (auditlog.Record), same
// actor_user_id=NULL (system-driven refusal, no human actor), same
// never-block-the-refusal-on-the-audit-write discipline: the refusal
// itself is the safe direction either way; a lost audit row here is an
// observability gap, not a security one. Checked BEFORE AutoLink, which
// has no such guard of its own (identities only enforces
// UNIQUE(provider, external_id), never UNIQUE(user_id, provider)), and
// before a held refusal, whose force-link would attach that second
// identity just the same.
func refuseSameProviderConflict(ctx context.Context, deps firstTimeIdentityDeps, userIDStr string, provider sqlcgen.IdentityProvider, externalID, auditAction string) (bool, error) {
	var userID pgtype.UUID
	if err := userID.Scan(userIDStr); err != nil {
		return false, fmt.Errorf("auth: parse matched user id: %w", err)
	}
	conflict, err := identityConflictsWithExistingProvider(ctx, deps.identities, userID, provider, externalID)
	if err != nil {
		return false, fmt.Errorf("auth: check same-provider identity conflict: %w", err)
	}
	if !conflict {
		return false, nil
	}
	auditErr := auditlog.Record(ctx, deps.auditLog, pgtype.UUID{}, auditAction, "identity", externalID, map[string]any{
		"provider":        string(provider),
		"external_id":     externalID,
		"matched_user_id": userIDStr,
	})
	if auditErr != nil {
		_ = auditErr
	}
	return true, nil
}

// identityConflictsWithExistingProvider reports whether matchedUserID
// already has an identity row for provider that would conflict with the
// NEW (provider, externalID) pair resolveFirstTimeIdentity is about to
// auto-link onto it (review round 2, findings P2/P3).
//
// This call is only ever reached for a first-time (provider, externalID)
// pair (the caller's own GetByProviderAndExternalID already missed), so
// ANY existing row this returns for matchedUserID is necessarily under a
// DIFFERENT external_id already -- the question is only whether that
// existing row counts as "the same provider" for conflict purposes:
//
//   - Every provider OTHER than OIDC (today, only github): "the same
//     provider" means the whole provider -- a user gets at most one
//     github identity through this merge path, ever. identities.sql's
//     own GetByUserAndProvider query (a ":one" query, no ORDER BY) is
//     what scmcredentials.go/decryptCreatorGitHubToken/createPRBestEffort
//     all read a session creator's github credential through --
//     attaching a second github identity would leave THAT query
//     returning whichever row Postgres happens to scan first (in
//     practice, the older one), silently pinning every future push/PR to
//     an account that may no longer even be the one the user just signed
//     in with.
//   - OIDC is scoped to the SAME ISSUER only: external_id is
//     "{issuer}|{sub}" (oidcExternalID, oidccallback.go), and a
//     deployment reconfigured onto a DIFFERENT OIDC issuer later
//     legitimately leaves the OLD issuer's identity row in place --
//     that is not the same account-duplication risk the github case is
//     (nothing reads "a user's OIDC identity" the way the github
//     helpers above read "a user's github identity"; OIDC sign-in only
//     ever looks its own (provider, external_id) up directly, never by
//     (user, provider) alone), so only a SAME-issuer conflict is refused
//     here -- checked against EVERY oidc row matchedUserID has (review
//     round 3, finding Q3), not just one: a user migrated from an earlier
//     issuer legitimately carries more than one oidc row, by this same
//     rule's own design, and identities.GetByUserAndProvider (a ":one"
//     query, no ORDER BY) returns whichever row Postgres happens to scan
//     first -- often the OLDEST, stale-issuer one -- which let a second
//     SAME-issuer sub slip through merged instead of refused whenever a
//     user already had an earlier issuer's row on file.
func identityConflictsWithExistingProvider(ctx context.Context, identities *postgres.IdentityStore, matchedUserID pgtype.UUID, provider sqlcgen.IdentityProvider, externalID string) (bool, error) {
	if provider != sqlcgen.IdentityProviderOidc {
		_, err := identities.GetByUserAndProvider(ctx, matchedUserID, provider)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return false, nil
			}
			return false, fmt.Errorf("get existing identity for same-provider conflict check: %w", err)
		}
		return true, nil
	}

	// OIDC: refuse only when SOME existing oidc row shares externalID's
	// own issuer prefix -- never just the first row a ":one" lookup
	// happens to return. ListForUser is oldest-first but that order is
	// irrelevant here: every row is checked, not just the first.
	rows, err := identities.ListForUser(ctx, matchedUserID)
	if err != nil {
		return false, fmt.Errorf("list existing identities for same-provider conflict check: %w", err)
	}
	newIssuer := oidcIssuerPrefix(externalID)
	for _, row := range rows {
		if row.Provider != sqlcgen.IdentityProviderOidc {
			continue
		}
		if oidcIssuerPrefix(row.ExternalID) == newIssuer {
			return true, nil
		}
	}
	return false, nil
}

// oidcIssuerPrefix extracts the "{issuer}" half of an OIDC identity's own
// external_id ("{issuer}|{sub}", oidcExternalID) -- returns externalID
// unchanged (never panics/errors) if it carries no "|" at all, which
// should not happen for a genuine OIDC row but is not this function's own
// invariant to enforce.
func oidcIssuerPrefix(externalID string) string {
	if idx := strings.IndexByte(externalID, '|'); idx >= 0 {
		return externalID[:idx]
	}
	return externalID
}
