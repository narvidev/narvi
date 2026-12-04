// This file (scmcredentials.go) implements POST /sessions/{sessionID}/
// scm-credentials (§9.3, "e2e happy path", design decision 8) -- the
// control-plane side of the wire contract internal/sandboxagent/
// credentials.CPClient (§6.4) already built and tested the CLIENT side
// of. See that package's own cpclient.go doc comment: "THE CP ENDPOINT
// THIS TALKS TO DOES NOT EXIST YET... whoever builds the real endpoint
// reconciles the two sides then." This file is that reconciliation --
// every field name/shape below matches CPClient's own
// scmCredentialsRequest/scmCredentialsResponse exactly, deliberately, not
// coincidentally.
//
// Deliberately mounted OUTSIDE auth.Middleware (§13.1's cookie-based,
// browser-user auth): this is a SANDBOX-bearer-token-authenticated
// endpoint, matching internal/adapters/inbound/wshub/sandbox.go's own
// header-bearer-token handshake precedent from §3.2 exactly, not a
// browser-facing route at all -- see cmd/control-plane/main.go's own
// mounting (outside the /api prefix, alongside the sandbox/client WS
// route, not inside the /api/sessions auth-gated group).
//
// Audit remediation (security-crosscutting & docs-completeness-vs-plan
// lenses): this Step's own original design left two gaps against §5.2
// ("scoped https+host only") and the sandbox-liveness parity
// internal/adapters/inbound/wshub/sandbox.go already enforces on the
// sibling sandbox-WS handshake:
//
//  1. Host-scoping was a no-op (`_ = req.Host`) -- the decrypted GitHub
//     OAuth token was handed back for ANY requested host, not just a host
//     the session's own repos (sessions.repos) actually use. Fixed below
//     by deriving the session's own real repo hosts (sessionRepoHosts)
//     and rejecting (403, the same generic "no usable credential" body)
//     any req.Host that matches none of them.
//  2. No dead-sandbox or gen check existed at all -- unlike wshub's own
//     handshake, a sandbox that terminalized (Stopped/Stale/Failed) kept
//     minting fresh, real credentials off its last-known-live token_hash
//     indefinitely, and no gen fencing existed on this endpoint's request
//     shape whatsoever. Fixed below by mirroring wshub's own
//     IsDeadSandboxStatus check (410, same point in the handshake: right
//     after the sandbox row lookup, before the token comparison) plus a
//     new X-Sandbox-Gen request header, compared against the sandbox
//     row's own Gen (403 on mismatch) -- see the gen-mismatch check inside
//     ScmCredentials below for why this check is deliberately built anyway
//     despite being largely redundant with token_hash's own
//     overwrite-on-respawn behavior.
//
// A later, separate audit finding (M8, cross-step): this handler is the
// EARLIER half of the same push_complete chain internal/app/sessionactor's
// own pushpr.go createPRBestEffort forms the LATER half of -- both mint/use
// the session creator's stored GitHub OAuth token, off the SAME session,
// often mere seconds apart (this endpoint hands the sandbox a credential to
// `git push` with; createPRBestEffort then opens the PR once that push
// completes). createPRBestEffort's own creatorMayGetPRAttribution
// (internal/app/sessionactor/githubtoken.go) already re-checks the
// creator's CURRENT role and disabled flag fresh, right before using their
// token, with an explicit staleness rationale: a session can outlive the
// moment its creator was disabled or demoted. This handler had NO such
// check at all -- it decrypted and handed back the creator's real token to
// any caller holding a valid sandbox bearer token, even one whose creator
// an admin had JUST disabled (e.g. offboarding, incident response) or
// demoted to viewer mid-turn. Fixed below by re-checking the creator's
// CURRENT row (Disabled, then Role) immediately after the created_by-NULL
// check, before ever looking up their identity/token -- the SAME §13.3
// viewer-guard threshold creatorMayGetPRAttribution itself uses, not a
// different one invented for this endpoint (403, the same generic body as
// every other outcome in this class -- see step 8 below).
//
// A still later audit sweep (cross-step, cross-package) found TWO MORE
// call sites inside internal/app/sessionactor itself -- contractdrift.go's
// checkContractDrift and imageresolve.go's resolveAndSetImage -- carrying
// this SAME gap, this batch never having touched either. Rather than a
// third and fourth inline copy of the identical Disabled-then-Role recheck,
// that check is now sessionactor.CheckCreatorGuard (githubtoken.go), an
// EXPORTED function all four call sites -- this handler included -- call
// directly: this package already imports internal/app/sessionactor for
// Registry/EnsureDispatched, so sharing this one further check across that
// existing dependency is a smaller, safer surface than a third bespoke
// copy would have been. This handler's own step 8 (below) now reads
// sessionactor.CheckCreatorGuard's verdict rather than re-deriving it from
// a locally fetched sqlcgen.User row -- see that function's own doc
// comment for the complete rationale, and this handler's own body for how
// its verdict maps onto THIS endpoint's own status codes (a genuine,
// unexpected GetByID failure is now a 500, matching sessions.Get/
// sandboxes.Get's own established discipline elsewhere in this same
// handler, distinct from the expected "row absent" 403 -- a nitpick this
// same audit sweep also raised: this handler's own first version of this
// check logged Warn and returned 403 unconditionally on ANY GetByID
// failure, never distinguishing the two).
//
// A review session is read-only. A REVIEW session (one with a
// github_pr_sessions row, reviewverdict.go's own identical reverse-lookup
// precedent) only clones a PR's head branch, for inline code-review
// context (§8.2). It never pushes (internal/app/sessionactor's
// completeProcessingTurn sends no push command for one) and never opens a
// PR, and its own output reaches GitHub exclusively through the
// verdict-posting tool (reviewverdict.go, §8.2), which authenticates
// server-side with cfg.GitHubOutbound. So its sandbox is served only the
// §30.4 read-only GitHub App installation token (step 7 below), through
// the same scope-checked mint as the shadow substitution, whatever the
// repository's egress mode.
//
// How it got here, since each step closed a real gap. This endpoint first
// served a review sandbox the session CREATOR's own broadly `repo`-scoped
// personal GitHub OAuth token (steps 8-10 below): an arbitrary human whose
// ONLY interaction with Narvi was commenting on a PR had their own full,
// cross-repo, cross-org personal credential cached to the reviewing
// sandbox's local disk (internal/sandboxagent/credentials.Cache) merely
// because a review session needed SOME credential to clone with. An audit
// remediation replaced it with the bot token -- the static credential
// already trusted to read (internal/app/reviewcontext.Fetch) and post
// (githubapi.VerdictNotifier) on the same repo. That was still a
// write-capable credential, for a session with no use for write at all;
// the read-only installation token now replaces it, and this handler is
// no longer given the bot token.
//
// A build session's sandbox holds its creator's credential only while it
// needs one. It makes credentialed git calls at two moments: its boot,
// which clones and syncs the session's repositories, and the push of a
// completed turn's branch, which the control plane starts. Outside both
// (sessionactor.ReadCreatorCredentialWindow: sandbox.BootWindow, which a
// turn dispatched to the gen ends, and sandbox.PushDeliveryOpen, bounded
// in time like every other reader of the delivery stamp) it is served the
// same read-only installation token a review session is (step 7.5
// below), unless its creator has been disabled or demoted, which is
// refused at any time (step 9). And a credential is served only for a
// supported source-control host (step 6.2): matching one of the session's
// own repo hosts is not enough, since a session's repo may name any https
// host.

package httpapi

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/adapters/inbound/wshub"
	"github.com/narvidev/narvi/internal/adapters/outbound/githubapp"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/egressmode"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/readonlymint"
	"github.com/narvidev/narvi/internal/app/sessionactor"
	"github.com/narvidev/narvi/internal/app/shadowledger"
	"github.com/narvidev/narvi/internal/domain/reposource"
	"github.com/narvidev/narvi/internal/domain/sandbox"
	"github.com/narvidev/narvi/internal/platform"
)

// scmCredentialsRequest mirrors internal/sandboxagent/credentials.
// cpclient.go's own scmCredentialsRequest exactly.
//
// ForceReadOnly is §30.4(2)'s own addition: the sandbox's own credential
// helper sets this true when cfg.BootMode == sandboxboot.BootModeBuild --
// "a build only needs read". It can only NARROW what this handler
// returns, never widen it: a true value forces the shadow-substitution
// branch below regardless of what the egress-mode resolution would have
// said on its own, but a false value never bypasses that resolution --
// the sandbox cannot request a WRITE-capable credential by omitting this
// field, only ask (honestly or not) for the strictly safer one.
//
// ReadOnly and Path (technical plan §30.4) come from an agent that pushes
// through the control plane's push endpoint and so never needs a
// write-capable credential: ReadOnly asks for the read-only installation
// token whatever the windows say -- like ForceReadOnly, it can only
// narrow -- and Path, git's own credential path ("owner/repo.git",
// credential.useHttpPath), names the one session repo the token is minted
// for. A Path that names no session repo on Host is refused.
type scmCredentialsRequest struct {
	Host          string `json:"host"`
	ForceReadOnly bool   `json:"forceReadOnly,omitempty"`
	ReadOnly      bool   `json:"readOnly,omitempty"`
	Path          string `json:"path,omitempty"`
}

// scmCredentialsResponse mirrors internal/sandboxagent/credentials.
// cpclient.go's own scmCredentialsResponse exactly.
type scmCredentialsResponse struct {
	Username  string    `json:"username"`
	Password  string    `json:"password"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// verifySandboxBearerToken duplicates internal/adapters/inbound/wshub's
// own (unexported) verifySandboxToken logic for the HASH COMPARISON half
// only -- SHA-256 hash (wshub.HashSandboxToken, already exported for
// exactly this reuse) + crypto/subtle.ConstantTimeCompare, never a bare
// `==` (§3.2's own established constant-time-comparison discipline).
//
// Deliberately DOES NOT copy wshub's own nil-token_hash bypass (a sandbox
// row with no token_hash yet minted is treated there as "accept any
// non-empty presented token" -- see internal/adapters/inbound/wshub/
// doc.go's own doc comment on verifySandboxToken). That bypass's blast
// radius on the WS handshake is bounded to gating a connection; a
// successful check HERE hands back a real, decrypted GitHub OAuth access
// token -- a genuine live credential, not just a connection -- so this
// endpoint is deliberately stricter: a nil/absent token_hash is an
// immediate reject, never an implicit accept. Confirmed currently
// unreachable in production (every sandbox-row-creation path this Step's
// own code uses -- tryPlanSpawn's own UpsertSandboxForSpawn call,
// internal/app/sessionactor/dispatch.go -- always sets token_hash), but
// the elevated stakes here mean this endpoint must not inherit that
// bypass regardless of whether it is reachable today.
func verifySandboxBearerToken(presented string, storedHash *string) bool {
	if presented == "" || storedHash == nil {
		return false
	}
	got := wshub.HashSandboxToken(presented)
	return subtle.ConstantTimeCompare([]byte(got), []byte(*storedHash)) == 1
}

// ReadOnlyMinter mints a §30.4 read-only GitHub App installation token
// scoped to owner's own repoNames -- satisfied in production by
// internal/adapters/outbound/githubapp.Client (see that package's own
// doc.go for why no real GitHub App is reachable to test against), and
// fakeable here without one.
type ReadOnlyMinter interface {
	MintInstallationToken(ctx context.Context, owner string, repoNames []string) (githubapp.Token, error)
}

// ScmCredentials backs POST /sessions/{sessionID}/scm-credentials (note:
// no /api prefix -- a sandbox-to-CP endpoint, not a browser-facing REST
// route, §5.2). Outcome table (design decision 8; steps 2 and 4 below are
// this audit remediation's own additions, deliberately placed at the SAME
// points internal/adapters/inbound/wshub/sandbox.go's own sandbox-WS
// handshake places its equivalent checks -- see that file's own doc
// comment steps 7/8; step 9 below is the M8 audit finding's own addition,
// calling internal/app/sessionactor's own CheckCreatorGuard; step 7 below
// is this audit remediation's own addition):
//
//  1. sessionID does not parse as a UUID, or no sandbox row exists for it
//     -> 404 (mirrors wshub/sandbox.go's own "malformed and nonexistent
//     both mean no such session" precedent -- this caller is
//     sandbox-agent code, never a browser).
//  2. sandbox.IsDeadSandboxStatus(sandboxRow.Status) -> 410 (mirrors
//     wshub's own "session stopped" status/message convention). Checked
//     immediately after the sandbox row lookup, BEFORE the token
//     comparison and gen check below -- same ordering wshub itself uses,
//     since a terminalized sandbox's last-known-live token_hash/gen are
//     no longer meaningful to compare against at all. This closes a real,
//     previously-open window: sandboxes.token_hash is neither rotated nor
//     cleared when a sandbox terminalizes (only overwritten by a later
//     respawn's own UpsertSandboxForSpawn), so before this check a dead
//     sandbox's last-known token could mint fresh, real GitHub credentials
//     indefinitely.
//  3. The presented X-Sandbox-Gen header is missing/malformed, or parses
//     but does not equal sandboxRow.Gen -> 403 (mirrors wshub's own
//     gen-mismatch reasoning, §9.3 scenario #6). Genuinely defense-in-depth
//     rather than the primary fix for an otherwise-open hole: sandboxes.
//     token_hash is overwritten on every respawn (UpsertSandboxForSpawn,
//     internal/app/sessionactor/dispatch.go), so an old gen's sandbox
//     token already implicitly fails the token comparison in step 5 below
//     once a respawn has happened. Built anyway to match wshub's own
//     parity and this endpoint's own elevated stakes (a live external
//     credential, not just a connection) -- never assume token_hash
//     overwrite alone is sufficient for every future code path.
//  4. Authorization: Bearer <token> missing/malformed, or the presented
//     token fails verifySandboxBearerToken -> 401.
//  5. Malformed request body -> 400.
//  6. req.Host does not case-insensitively match ANY host among the
//     session's own repos (sessions.repos, via sessionRepoHosts) -> 403,
//     the SAME generic body as steps 8-10 below (§5.2: "scoped https+host
//     only" -- the decrypted token must never be handed back for a host
//     the session's own repos don't actually use, e.g. a compromised
//     in-sandbox dependency probing an arbitrary host via the
//     credential-helper protocol).
//     6.2. req.Host is not a supported source-control host
//     (ports.SupportedSourceControlHosts, compared case-insensitively)
//     -> 403, the SAME generic body, before any mint and before any
//     identity is read. The host-scoping check above accepts any host
//     one of the session's repos names, and session creation accepts a
//     repo URL on any https host; every credential this endpoint serves
//     is the supported code host's own, so a request for any other host
//     is answered with none.
//     6.3. req.Path is set (an agent that pushes through the control
//     plane sends git's credential path, "owner/repo.git") and names no
//     session repo on req.Host, owner and repo compared
//     case-insensitively -> 403, the SAME generic body. When it names
//     one, every read-only mint below is scoped to that one repository,
//     so the "more than one owner" refusal of step 6.5 does not apply to
//     it: a session whose repos belong to several owners is served one
//     installation at a time.
//     6.5. §30.4's own shadow substitution -- a SINGLE, server-side-only
//     interception covering every session, review session or not
//     (§30.4(1): "a dedicated test asserts a review session in shadow
//     receives a read-only credential"). Resolved from req.ForceReadOnly (§30.4(2), a build boot)
//     OR ANY of the session's own repos on req.Host resolving shadow
//     (egressmode.Resolve, monotone toward suppression -- mirrors
//     postgres.OutboxStore.ResolveEffectiveMode's own identical "any
//     suppressed repo suppresses the whole" reasoning for a multi-repo
//     session). When shadow: mints a read-only GitHub App installation
//     token (internal/adapters/outbound/githubapp), validates its granted
//     permissions are read-only (§30.4(4), internal/domain/scmscope.
//     ValidateReadOnly) before ever returning it, records a refusal into
//     the ledger and 500s if that scope check fails AND the record itself
//     fails (never silently), otherwise 403s the SAME generic body as
//     every other outcome in this class -> steps 8-10 never run at
//     all. A session whose repos on req.Host span more than one distinct
//     owner cannot be served by one substituted credential (a GitHub App
//     installation is per-account) -> the SAME 403, logged separately.
//  7. This session has a github_pr_sessions row (prSessions.
//     GetBySessionID succeeds): a review session, which is read-only ->
//     step 6.5's outcome on a live repository too: the read-only
//     installation token through the SAME scope-checked mint (or its 403/
//     500), never a write-capable credential and never the creator's own
//     -- see this file's own top comment for the full rationale. It is not
//     a shadow-mode substitution, so it writes nothing to the shadow
//     ledger (readonlymint.MintUnrecorded; each outcome is logged
//     instead), and a ledger failure cannot fail it. A repository the
//     GitHub App is not installed on (githubapp.InstallationNotFoundError
//     -- for a review session, the pull request's base repository, which
//     its spec names for a pull request from a fork too, §30.4) is
//     refused like any failed mint, but as a 403, with a session-visible
//     warning naming the repository and the remedy, once per session and
//     repository (a shadow or build-boot mint gets the same; step 7.5's
//     does not). The
//     creator-guard/identity/decrypt path (steps 8-10 below) never runs
//     for a review session: it exists to find and gate a PER-USER OAuth
//     credential, which a review session has no legitimate use for at
//     all. A genuine, unexpected error from GetBySessionID OTHER than
//     "no such row" (pgx.ErrNoRows) is a 500, matching this handler's own
//     established "row absent vs genuine failure" discipline (step 9's
//     identical distinction, and sessions.Get/sandboxes.Get above) -- and
//     never a fall-through to steps 8-10.
//     7.5. Otherwise -- not shadow, not a review session -- step 9's
//     creator recheck runs first, for a session with a creator, so a
//     disabled or demoted creator's session is refused whatever the
//     windows say. Then the creator's own credential (steps 8-10) is
//     served only inside one of the two windows in which a build sandbox
//     makes a credentialed git call, read in one statement for the gen
//     this request authenticated as (sessionactor.
//     ReadCreatorCredentialWindow; a gen that moved since step 3 is
//     refused 403, as step 3 would): while it boots (sandbox.BootWindow:
//     spawning, connecting or booting, or suspect after one of those --
//     a watchdog can suspect a gen mid-clone -- and only while no turn
//     has been dispatched to the gen, so no prompt ever runs inside it),
//     and while the control plane is pushing the session's branch
//     (sandbox.PushDeliveryOpen: the turn's push decision is live and not
//     cancelled, and its delivery stamp is less than
//     MCPStatusDeliveryWindow old on the database's clock, the bound
//     session.PRDeliveryOpen puts on every reader of that stamp). Outside
//     both, the request takes step 7's outcome: the read-only
//     installation token through the SAME scope-checked mint, unrecorded,
//     since it is no shadow-mode substitution. A repository the GitHub
//     App is not installed on is still refused 403, but logged only: no
//     session warning is recorded, since nothing in the sandbox clones
//     outside its boot window (inside it no mint is asked at all). A
//     session with no creator (step 8), or whose creator has no usable
//     GitHub identity or token (step 10), takes this outcome too outside
//     the windows; inside them it is refused as before.
//     7.6. Inside step 7.5, after the creator recheck: a request with
//     req.ReadOnly set, or from a gen whose ready advertised it pushes
//     through the control plane (sessionactor.ControlPlanePushCapable,
//     recorded for the gen and never cleared by a later ready of it),
//     takes step 7's outcome whatever the windows say: the read-only
//     installation token, unrecorded. Such an agent pushes through the
//     control plane's push endpoint (gitpush.go), which holds the
//     creator's credential on the server, so the sandbox has no use for
//     it. A not-installed repository is warned about only while the gen
//     boots, when it clones.
//     7.7. The exception to 7.6, while the gen boots: when the mint
//     reports the GitHub App is not installed on the repository, the
//     not-installed warning is recorded and the request is served the
//     creator's credential (steps 8-10), as a booting build sandbox was
//     before its agent pushed through the control plane, so a live
//     repository without the App still clones. The change that stops
//     serving any sandbox a write-capable credential will require the App
//     on every live repository; the warning names it.
//  8. The session's own created_by is NULL -> 403, the SAME generic body
//     as steps 6/9/10 -- no bot/service-account fallback exists (§8.11),
//     nothing further to even check once a session has no creator at all.
//  9. OR the session's own created_by user is now Disabled, OR their Role
//     is now viewer -> 403, the SAME generic body as steps 6/8/10 (M8 audit
//     finding: re-checked FRESH, before step 7.5 reads the windows and so
//     before step 10's identity/token lookup -- not the role/disabled
//     state as of session creation). It holds inside the windows and
//     outside them: an offboarded creator's live build sandbox is served no
//     credential at all, not even the read-only one (creatorStillEligible);
//     a shadow build session skips it and is only ever served the read-only token. Calls internal/app/sessionactor's own CheckCreatorGuard
//     (githubtoken.go) -- the SAME §13.3 viewer-guard threshold
//     creatorMayGetPRAttribution itself uses, via the SAME shared function
//     (not a separately-maintained copy) -- see this file's own top
//     comment for the full "why this endpoint needs the identical
//     staleness recheck the later PR-creation step of the same
//     push_complete chain already performs" rationale. A missing user row
//     (should be unreachable -- created_by is a real FK) is treated the
//     SAME as this outcome class's other sub-cases: no usable credential,
//     nothing to fail loudly over -- 403, same as Disabled/Viewer. A
//     GENUINE, unexpected failure fetching that row is instead a 500,
//     matching how sessions.Get/sandboxes.Get above already treat a real
//     DB failure (only the row's clean absence is folded into this 403
//     class, not any other lookup failure).
//  10. OR (regardless of step 9 passing): that user has NO linked
//     identities row for provider=github at all -> 403, the SAME generic
//     body as every other sub-case in this class -- the ordinary case
//     for a creator who signed in ONLY through OIDC (§41.3) and has
//     never linked GitHub. Review round 1 (finding O5) added a bot-token
//     fallback here (mirroring what was then step 7's review-session
//     branch); review round 2 (finding P1, HIGH) reverted it: a live
//     session's creator picks
//     the branch a push targets (reposource.ValidateBranch accepts
//     "main"), so that fallback handed exactly the principal with the
//     LEAST GitHub authority -- an OIDC-only creator -- the bot's full,
//     unaudited write authority on a branch of their own choosing. There
//     is no bot/service-account fallback for this case (§8.11's own
//     honest gap, restored): such a creator cannot push until they link
//     a GitHub identity via the ordinary GitHub sign-in.
//     completeProcessingTurn (internal/app/sessionactor/pushpr.go)
//     detects this SAME condition before ever asking the sandbox to
//     push, and records a session-visible warning naming it honestly --
//     see that package's pushBlockedByMissingGitHubIdentity. OR that
//     identity's access_token_encrypted is NULL, OR platform.DecryptToken
//     fails on it -> 403, exactly the same as the no-identity-at-all
//     case above (never a bot fallback either) -- a creator who DOES
//     have a github identity, but whose stored token is merely unusable,
//     must not be silently re-attributed to the bot (that would
//     misrepresent a token problem as "no linked account" to whoever
//     reviews the resulting push/PR); see createPRBestEffort's own
//     identical, deliberate distinction (creatorHasNoGitHubIdentity).
//     These two decrypt-failure sub-cases, plus step 6's host-scoping
//     failure, step 8's no-creator failure, and step 9's
//     disabled/demoted failure above, are deliberately
//     grouped as ONE outcome class ("no usable OAuth credential is
//     available for this session/host"). 403 (not 500): this is an
//     authorization-shaped absence from the caller's perspective, not a
//     server malfunction, and mirrors auth.Middleware's own
//     generic-rejection-body discipline (never distinguishing WHICH
//     sub-case applied, in the response body -- an enumeration-hardening
//     precedent this package already established at §13.1). §5.3's
//     gen-mismatch reuses the SAME 403 status code but is logged
//     separately server-side (see the handler body) so it stays
//     observable without adding a caller-visible distinction.
//  11. Otherwise -> 200 with scmCredentialsResponse{Username:
//     "x-access-token", Password: <decrypted token>, ExpiresAt: now +
//     timeouts.ScmCredentialTTL}.
//
// The decrypted token is NEVER logged, at any point, under any
// circumstance -- grepped for in this Step's own diff before reporting
// done, exactly like every prior security-sensitive Step's own discipline.
func ScmCredentials(
	sessions *postgres.SessionStore,
	sandboxes *postgres.SandboxStore,
	identities *postgres.IdentityStore,
	users *postgres.UserStore,
	prSessions *postgres.GitHubPRSessionStore,
	repoSettings egressmode.RepoSettingsReader,
	ledger shadowledger.Store,
	readOnlyMinter ReadOnlyMinter,
	events *postgres.EventStore,
	broadcaster ports.EventBroadcaster,
	tokenEncryptionKey []byte,
	timeouts platform.Timeouts,
	platformShadow bool,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		var sessionID pgtype.UUID
		if err := sessionID.Scan(chi.URLParam(r, "sessionID")); err != nil {
			writeError(w, http.StatusNotFound, "session not found")
			return
		}
		ctx = platform.WithSessionID(ctx, sessionID.String())
		logger := platform.Logger(ctx)

		token, ok := bearerTokenFromHeader(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "missing or malformed authorization header")
			return
		}

		sandboxRow, err := sandboxes.Get(ctx, sessionID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeError(w, http.StatusNotFound, "session not found")
				return
			}
			logger.Error("httpapi: scm-credentials: get sandbox failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		// Dead-sandbox check FIRST, before the gen/token comparisons below
		// -- same ordering wshub/sandbox.go's own handshake uses (see this
		// func's own doc comment step 2 for why). A Suspect sandbox is
		// deliberately NOT dead (IsDeadSandboxStatus is a deny-list, not an
		// allow-list) -- it must still be able to mint credentials.
		if sandbox.IsDeadSandboxStatus(sandbox.State(sandboxRow.Status)) {
			writeError(w, http.StatusGone, "session stopped")
			return
		}

		// Gen check (this func's own doc comment step 3): defense-in-depth
		// alongside the token comparison below, not the primary fix for a
		// distinct hole -- see that doc comment for the full reasoning.
		// Missing/malformed gen is treated identically to a mismatch (403,
		// the same generic body every other sub-case in this class uses):
		// a well-formed caller (CPClient.Fetch, updated by this same audit
		// remediation to always send it) always presents one, so there is
		// no legitimate case to distinguish here.
		presentedGen, genErr := strconv.Atoi(r.Header.Get("X-Sandbox-Gen"))
		if genErr != nil || presentedGen != int(sandboxRow.Gen) {
			logger.Warn("httpapi: scm-credentials: rejecting: gen mismatch",
				"presented_gen_header", r.Header.Get("X-Sandbox-Gen"), "sandbox_gen", sandboxRow.Gen)
			writeError(w, http.StatusForbidden, "no usable git credential for this session")
			return
		}

		if !verifySandboxBearerToken(token, sandboxRow.TokenHash) {
			writeError(w, http.StatusUnauthorized, "invalid sandbox token")
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
		var req scmCredentialsRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "malformed request body")
			return
		}

		sessionRow, err := sessions.Get(ctx, sessionID)
		if err != nil {
			logger.Error("httpapi: scm-credentials: get session failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		// Host-scoping check (this func's own doc comment step 6, §5.2
		// "scoped https+host only"): req.Host must match at least one of
		// the session's own real repo hosts before ANY credential is ever
		// minted for it.
		hasHost, err := sessionHasRepoHost(sessionRow.Repos, req.Host)
		if err != nil {
			logger.Error("httpapi: scm-credentials: parse session repos failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if !hasHost {
			logger.Warn("httpapi: scm-credentials: rejecting: requested host not among session's own repo hosts",
				"requested_host", req.Host)
			writeError(w, http.StatusForbidden, "no usable git credential for this session")
			return
		}

		// Supported-host check (this func's own doc comment step 6.2):
		// a session's repo may name any https host, and step 6 only asks
		// that req.Host be one of them. Every credential below is the
		// supported code host's own, so any other host is refused here,
		// before any mint and before any identity is read.
		if !supportedSourceControlHost(req.Host) {
			logger.Warn("httpapi: scm-credentials: rejecting: requested host is not a supported source-control host",
				"requested_host", req.Host)
			writeError(w, http.StatusForbidden, "no usable git credential for this session")
			return
		}

		// Path scoping (this func's own doc comment step 6.3): a request
		// that names a repository is served, if at all, for that one
		// session repo only.
		var pathRepo *ownerRepo
		if req.Path != "" {
			repo, ok := sessionRepoForPath(sessionRow.Repos, req.Host, req.Path)
			if !ok {
				logger.Warn("httpapi: scm-credentials: rejecting: requested path names no session repo on this host",
					"requested_host", req.Host, "requested_path", req.Path)
				writeError(w, http.StatusForbidden, "no usable git credential for this session")
				return
			}
			pathRepo = &repo
		}

		// §30.4's own shadow substitution (this func's own doc comment
		// step 6.5): a SINGLE interception, server-side only, ahead of
		// every other branch below -- the review-session rule (step 7)
		// and the creator-OAuth path (steps 8-10). hostRepoFullNames is every session
		// repo on req.Host regardless of owner (used for the egress-mode
		// resolution, which must see all of them -- §30.8's own "any
		// suppressed repo suppresses the whole" rule); hostReposByOwner
		// groups the SAME repos by owner, since a GitHub App installation
		// token covers exactly one account and MintInstallationToken can
		// only be scoped to one.
		hostRepoFullNames, hostReposByOwner := shadowHostRepos(sessionRow.Repos, req.Host)

		// Two parsers read the same repos, and they do not agree. The
		// authorization gate above accepts any URL with a host;
		// shadowHostRepos additionally drops anything that is not
		// owner/repo shaped. A session repo like "https://github.com/acme"
		// -- which session creation accepts, since it validates only
		// scheme and host -- therefore passes the gate and contributes
		// NOTHING to the set resolved below.
		//
		// Left as a bare loop over that set, an empty set meant the loop
		// never ran, shadow stayed false, and the handler fell through to
		// the write-capable branches. Worse, platformShadow is only read
		// INSIDE the loop, so a dedicated evaluation deployment with the
		// master switch on would have handed out a write-capable token
		// too -- a fail-open in the one direction §30.8 forbids, and the
		// deployment-wide switch bypassed by a malformed URL.
		//
		// So the repo-less case resolves on the switch alone, through the
		// resolver's own ResolvePlatform, which exists for exactly this:
		// an artifact with no single customer repository to check the
		// per-repo flag against. And an unparseable repo is not treated as
		// absent -- see hostReposUnparseable below.
		shadow := req.ForceReadOnly
		if !shadow {
			if len(hostRepoFullNames) == 0 {
				shadow = egressmode.ResolvePlatform(platformShadow).Suppressed()
			}
			for _, repoFullName := range hostRepoFullNames {
				if egressmode.Resolve(ctx, egressmode.Deps{
					RepoSettings:   repoSettings,
					PlatformShadow: platformShadow,
				}, repoFullName).Suppressed() {
					shadow = true
					break
				}
			}
		}
		// A repo this code could not parse is a repo whose egress mode
		// nobody established. It resolves shadow rather than being
		// skipped: the alternative is that a URL shape decides whether a
		// credential can write.
		if !shadow && hostReposUnparseable(sessionRow.Repos, req.Host) {
			logger.Warn("httpapi: scm-credentials: a repo on this host could not be read as owner/repo; forcing shadow for this request",
				"requested_host", req.Host)
			shadow = true
		}

		// A pull request's review session is read-only (this func's own
		// doc comment step 7): it only ever reads the pull request's head,
		// it never pushes, and its output reaches GitHub through the
		// verdict path. So its sandbox is served exactly what a shadow
		// sandbox is -- the read-only installation token, through the SAME
		// scope-checked mint below -- whatever the repository's egress
		// mode. Never a write-capable credential, and never the creator's
		// own: steps 8-10 exist to find a per-user credential, which a
		// review session has no use for. A genuine lookup failure is a 500,
		// never "not a review session": that would fall through to a
		// write-capable branch.
		readOnly := shadow
		review := false
		if !readOnly {
			if _, err := prSessions.GetBySessionID(ctx, sessionID); err == nil {
				readOnly, review = true, true
			} else if !errors.Is(err, pgx.ErrNoRows) {
				logger.Error("httpapi: scm-credentials: get github pr session failed", "error", err)
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
		}

		// A build session's sandbox is served its creator's credential
		// only while it can need one (this func's own doc comment step
		// 7.5): while its gen boots, to clone and sync, and while the
		// control plane is pushing the session's branch. Its turns run
		// past boot, and its push is the control plane's own, so at any
		// other time it is served what a review session is: the read-only
		// installation token, through the same scope-checked mint below.
		//
		// Before the windows are read, a session with a creator has that
		// creator re-checked (step 9): a disabled or demoted creator's
		// session is refused at any time, inside the windows or outside
		// them, never served even the read-only token. A session with no
		// creator has no one to re-check; inside the windows step 8
		// refuses it, outside them it takes the read-only branch.
		outsideWindow, requestedReadOnly, bootFallback := false, false, false
		if !readOnly {
			if sessionRow.CreatedBy.Valid && !creatorStillEligible(ctx, w, logger, users, sessionRow.CreatedBy) {
				return
			}
			window, err := sessionactor.ReadCreatorCredentialWindow(ctx, sandboxes, sessionID, sandboxRow.Gen, timeouts.MCPStatusDeliveryWindow)
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					// The sandbox moved to another gen since step 3
					// compared it: this request's gen is no longer
					// the live one, refused exactly as step 3 would.
					logger.Warn("httpapi: scm-credentials: rejecting: gen mismatch while reading the credential windows",
						"presented_gen", sandboxRow.Gen)
					writeError(w, http.StatusForbidden, "no usable git credential for this session")
					return
				}
				logger.Error("httpapi: scm-credentials: read credential windows failed", "error", err)
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
			switch {
			case req.ReadOnly || sessionactor.ControlPlanePushCapable(sandboxRow):
				// An agent that pushes through the control plane
				// (step 7.6): the read-only token, unrecorded, and a
				// not-installed warning only while the gen boots, the
				// one time it clones.
				// While the gen boots, a repository the read-only App is
				// not installed on is still cloned with the creator's
				// credential, as before this agent (step 7.7).
				readOnly, requestedReadOnly, outsideWindow = true, true, !window.Boot
				bootFallback = window.Boot
			case !window.Open():
				readOnly, outsideWindow = true, true
			}
		}
		// readOnlyReason names, in every log line below, why the
		// read-only mint was chosen.
		readOnlyReason := "shadow or build boot"
		switch {
		case review:
			readOnlyReason = "review session"
		case requestedReadOnly:
			readOnlyReason = "the gen pushes through the control plane"
		case outsideWindow:
			readOnlyReason = "outside the boot and push windows"
		}

		if readOnly {
			// Both arms below refuse, and both are correct: no
			// credential at all is strictly safer than a write-capable
			// one. They are separated only so each log line states the
			// reason that actually applies -- "spans more than one
			// owner" is false when the count is zero.
			switch {
			case pathRepo != nil:
				// Scoped to the one repository the request names, so a
				// session whose repos span several owners is served one
				// installation at a time.
				hostReposByOwner = map[string][]string{pathRepo.owner: {pathRepo.repo}}
				hostRepoFullNames = []string{pathRepo.owner + "/" + pathRepo.repo}
			case len(hostReposByOwner) == 0:
				logger.Warn("httpapi: scm-credentials: rejecting: no repo on this host could be read as owner/repo, so no read-only credential can be scoped; serving none",
					"requested_host", req.Host)
				writeError(w, http.StatusForbidden, "no usable git credential for this session")
				return
			case len(hostReposByOwner) > 1:
				logger.Warn("httpapi: scm-credentials: rejecting: session's repos on this host span more than one owner; a single substituted read-only credential cannot cover them",
					"requested_host", req.Host, "distinct_owners", len(hostReposByOwner))
				writeError(w, http.StatusForbidden, "no usable git credential for this session")
				return
			}
			var owner string
			var repoNames []string
			for o, names := range hostReposByOwner {
				owner, repoNames = o, names
			}

			// One implementation of "mint, then refuse to serve what
			// came back over-scoped" -- internal/app/readonlymint, which
			// also owns §30.4(4)'s record-or-fail on a refusal. This
			// handler previously inlined a second copy of that sequence;
			// two copies of a security rule is one that can silently
			// drift out from under the other's tests.
			//
			// Only a shadow-mode substitution is recorded: a shadow
			// sandbox or a build boot, recorded in the shadow ledger
			// exactly as §30.6 requires (readonlymint.Mint). A review
			// session on a live repository is not one -- it is read-only
			// in every mode -- and neither is a build sandbox outside its
			// boot and push windows: the ledger, the record of what shadow
			// mode suppressed or substituted, which the shadow operator's
			// summary reads back, is not the place for either's ordinary
			// read-only credential. Both run the same mint and the same
			// scope check with nothing recorded (readonlymint.
			// MintUnrecorded), and each outcome is logged here instead; a
			// ledger failure cannot fail them. A review session on a
			// shadow repository, or in a build boot, is a shadow mint like
			// any other and is recorded.
			recorded := shadow
			mintCtx, cancel := context.WithTimeout(ctx, timeouts.GitHubAppMintTimeout)
			var (
				token   githubapp.Token
				mintErr error
			)
			if recorded {
				token, mintErr = readonlymint.Mint(mintCtx, readOnlyMinter, ledger, owner, repoNames, hostRepoFullNames[0], req.Host, sessionID)
			} else {
				token, mintErr = readonlymint.MintUnrecorded(mintCtx, readOnlyMinter, owner, repoNames)
			}
			cancel()
			var refused *readonlymint.ErrRefusedByScopeCheck
			var notInstalled *githubapp.InstallationNotFoundError
			switch {
			case errors.As(mintErr, &notInstalled):
				// The GitHub App is not installed on the repository this
				// sandbox clones -- for a review session, the pull
				// request's base repository, a fork's pull request's too
				// (§30.4); a fork owner's installation is never asked
				// for. Still a refusal, never a
				// fallback to any other credential; but a configuration
				// state someone can fix, not an outage, so it is named
				// where the session is read (a warning, once per session
				// and repository) and answered 403, not a bare 500.
				//
				// Not for a build sandbox outside its boot and push
				// windows: it has nothing to clone then, so a warning
				// that it cannot would tell its session something untrue.
				// Logged only.
				notInstalledRepo := notInstalled.Owner + "/" + notInstalled.Repo
				if !outsideWindow {
					recordGitHubAppNotInstalledWarning(ctx, events, broadcaster, sessionID, int(sandboxRow.Gen), notInstalledRepo)
				}
				if bootFallback {
					// This func's outcome step 7.7: a booting gen of
					// an agent that pushes through the control plane
					// clones this repository with the creator's
					// credential, as a booting build sandbox did before
					// that agent; the warning above names the App the
					// repository will need.
					logger.Warn("httpapi: scm-credentials: the GitHub App is not installed on the repository this booting sandbox clones; serving the creator's credential for its boot, as before",
						"repo", notInstalledRepo, "requested_host", req.Host)
					break
				}
				logger.Warn("httpapi: scm-credentials: refusing: the GitHub App is not installed on the repository this sandbox clones; serving no credential",
					"repo", notInstalledRepo, "requested_host", req.Host, "read_only_reason", readOnlyReason)
				writeError(w, http.StatusForbidden, "no usable git credential for this session")
				return
			case errors.As(mintErr, &refused):
				// Refused -- and, for a shadow mint, recorded. 403: no
				// credential exists to serve.
				logger.Warn("httpapi: scm-credentials: refusing: minted installation token failed the read-only scope check",
					"error", mintErr, "requested_host", req.Host, "owner", owner, "repo_names", repoNames,
					"granted_permissions", refused.GrantedPermissions, "read_only_reason", readOnlyReason, "recorded_in_shadow_ledger", recorded)
				writeError(w, http.StatusForbidden, "no usable git credential for this session")
				return
			case mintErr != nil:
				// The mint itself failed, or a shadow refusal or
				// substitution could not be recorded. Both are 500:
				// "suppressed but unrecorded" is exactly the contract
				// violation the ledger exists to prevent, so it must
				// never present as a quiet 403.
				logger.Error("httpapi: scm-credentials: read-only installation token unavailable", "error", mintErr,
					"requested_host", req.Host, "owner", owner, "repo_names", repoNames, "read_only_reason", readOnlyReason)
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
			if mintErr == nil {
				if !recorded {
					logger.Info("httpapi: scm-credentials: served a read-only installation token",
						"requested_host", req.Host, "owner", owner, "repo_names", repoNames, "granted_permissions", token.Permissions,
						"read_only_reason", readOnlyReason)
				}

				writeJSON(w, http.StatusOK, scmCredentialsResponse{
					Username:  "x-access-token",
					Password:  token.Value,
					ExpiresAt: time.Now().Add(timeouts.ScmCredentialTTL),
				})
				return
			}
			// Only step 7.7's boot fallback reaches here: the creator's
			// credential, below, exactly as inside the boot window.
		}

		if !sessionRow.CreatedBy.Valid {
			logger.Warn("httpapi: scm-credentials: session has no created_by user; no bot fallback exists (§8.11)")
			writeError(w, http.StatusForbidden, "no usable git credential for this session")
			return
		}

		// The creator's disabled/role recheck (step 9) already ran, before
		// the windows were read (creatorStillEligible): a creator who
		// reaches this point passed it.

		identity, err := identities.GetByUserAndProvider(ctx, sessionRow.CreatedBy, sqlcgen.IdentityProviderGithub)
		if err != nil {
			if !errors.Is(err, pgx.ErrNoRows) {
				logger.Error("httpapi: scm-credentials: get identity failed", "error", err)
				writeError(w, http.StatusForbidden, "no usable git credential for this session")
				return
			}
			// No github identity AT ALL -- the ordinary case for a
			// creator who signed in ONLY through OIDC (§41.3) and has
			// never linked a GitHub identity. review round 1 (finding
			// O5) added a bot-token fallback here; review round 2
			// (finding P1, HIGH) reverted it: this endpoint mints a
			// SANDBOX credential for a LIVE session whose creator picks
			// the target branch (reposource.ValidateBranch accepts
			// "main"), so falling back to the deployment's single
			// static write credential handed this exact creator the
			// bot's full write authority on a branch of their own
			// choosing, unaudited -- a privilege escalation, not a
			// convenience. A review session never reaches this point:
			// step 7 above serves it the read-only installation token.
			// There is no bot/service-account fallback
			// for a live, non-review session's creator (§8.11's own
			// honest gap, restored): such a creator cannot push until
			// they link a GitHub identity via the ordinary GitHub
			// sign-in. completeProcessingTurn (pushpr.go) detects this
			// SAME condition before ever asking the sandbox to push, and
			// records a session-visible warning naming it honestly --
			// see pushBlockedByMissingGitHubIdentity's own doc comment.
			//
			// A creator who DOES have a github identity, but whose
			// stored token is merely unusable (nil, or fails to
			// decrypt, below), is a DIFFERENT case and was NEVER given
			// any fallback -- see createPRBestEffort's own identical,
			// deliberate distinction (creatorHasNoGitHubIdentity) for
			// why: re-attributing a push to the bot here would
			// misrepresent an existing account's broken credential as
			// "no linked account" to whoever reviews the resulting PR.
			logger.Warn("httpapi: scm-credentials: user has no github identity; no bot/service-account fallback exists for a live, non-review session (§8.11, review round 2 finding P1)")
			writeError(w, http.StatusForbidden, "no usable git credential for this session")
			return
		}

		if identity.AccessTokenEncrypted == nil {
			logger.Warn("httpapi: scm-credentials: github identity has no stored access token")
			writeError(w, http.StatusForbidden, "no usable git credential for this session")
			return
		}

		plaintext, err := platform.DecryptToken(tokenEncryptionKey, identity.AccessTokenEncrypted)
		if err != nil {
			// The decrypt error itself is safe to log (it never contains
			// the ciphertext or plaintext -- see platform.DecryptToken's
			// own doc comment), but the plaintext token it would have
			// produced is NEVER logged, here or anywhere else.
			logger.Error("httpapi: scm-credentials: decrypt access token failed", "error", err)
			writeError(w, http.StatusForbidden, "no usable git credential for this session")
			return
		}

		writeJSON(w, http.StatusOK, scmCredentialsResponse{
			Username:  "x-access-token",
			Password:  string(plaintext),
			ExpiresAt: time.Now().Add(timeouts.ScmCredentialTTL),
		})
	}
}

// creatorStillEligible is step 9 of ScmCredentials' outcome table: the
// creator's disabled/role recheck (M8 audit finding). It re-reads the
// creator's CURRENT row fresh, through internal/app/sessionactor's own
// CheckCreatorGuard (githubtoken.go), the SAME shared function
// creatorMayGetPRAttribution itself calls (same Disabled-then-Role order,
// same §13.3 viewer-guard threshold), which already gates the LATER
// PR-creation step of the same push_complete chain. A session can outlive
// the moment its creator was disabled or demoted -- that function's own
// doc comment's full rationale applies here identically, since this
// endpoint mints the very credential that later push uses. It runs for
// every live build session with a creator before the credential windows
// are read, so the refusal holds inside the windows and outside them: an
// offboarded creator's live sandbox is served nothing at all. A shadow
// build session never reaches it and is only ever served the read-only
// installation token.
//
// It writes the refusal itself and reports false; true means the caller
// goes on. A genuine, unexpected GetByID failure (Err set, ErrNotFound
// false) is a 500 -- matching sessions.Get/sandboxes.Get's own
// established discipline in the handler -- distinct from the expected
// "row absent" case (Err set, ErrNotFound true), which denies exactly
// like Disabled/Viewer: this endpoint's own first version of this check
// logged Warn and returned 403 unconditionally for ANY GetByID failure,
// never distinguishing the two (a nitpick the same audit sweep raised).
func creatorStillEligible(ctx context.Context, w http.ResponseWriter, logger *slog.Logger, users *postgres.UserStore, createdBy pgtype.UUID) bool {
	guard := sessionactor.CheckCreatorGuard(ctx, users, createdBy)
	if guard.Err != nil {
		if !guard.ErrNotFound {
			logger.Error("httpapi: scm-credentials: get session creator for disabled/role recheck failed",
				"error", guard.Err, "user_id", createdBy.String())
			writeError(w, http.StatusInternalServerError, "internal error")
			return false
		}
		logger.Warn("httpapi: scm-credentials: session creator row not found for disabled/role recheck; denying",
			"user_id", createdBy.String())
		writeError(w, http.StatusForbidden, "no usable git credential for this session")
		return false
	}
	if guard.Disabled {
		logger.Warn("httpapi: scm-credentials: session creator is now disabled; refusing credential (audit M8, §13.3 viewer guard parity)",
			"user_id", createdBy.String())
		writeError(w, http.StatusForbidden, "no usable git credential for this session")
		return false
	}
	if guard.Viewer {
		logger.Warn("httpapi: scm-credentials: session creator is now a viewer; refusing credential (audit M8, §13.3 viewer guard parity)",
			"user_id", createdBy.String())
		writeError(w, http.StatusForbidden, "no usable git credential for this session")
		return false
	}
	return true
}

// bearerTokenFromHeader extracts the bearer token from r's Authorization
// header -- mirrors internal/adapters/inbound/wshub/sandbox.go's own
// bearerToken function exactly (that one is unexported to its own
// package; duplicated here rather than exported cross-package for such a
// tiny, dependency-free helper).
func bearerTokenFromHeader(r *http.Request) (string, bool) {
	const prefix = "Bearer "
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, prefix) {
		return "", false
	}
	token := strings.TrimPrefix(h, prefix)
	if token == "" {
		return "", false
	}
	return token, true
}

// sessionRepoHosts unmarshals rawRepos (sessions.repos' own raw JSONB
// bytes, sqlcgen.Session.Repos) and returns the lowercased host of each
// repo whose Url parses successfully -- audit remediation (security-
// crosscutting & docs-completeness-vs-plan lenses), design decision 1.
//
// This is a local, httpapi-package equivalent of internal/app/sessionactor/
// sessionconfig.go's own (unexported, cross-package-unreachable)
// reposFromJSON: same JSON shape ({branch, name, url}), same generated
// wire TYPE (sessionconfig.SessionConfigReposElem, reused for the type
// only), but its own separate function -- httpapi is a different, adjacent
// inbound layer, and importing sessionactor's unexported helper isn't
// possible; exporting it purely for this one cross-layer reuse would risk
// an import-cycle/layering violation this batch's own design explicitly
// avoids.
//
// A repo whose Url fails to parse, or parses with an empty Host, is
// skipped rather than erroring the whole request: sessions.repos is
// already-trusted, already-persisted data by the time this endpoint runs
// (§9.3's CreateSession already accepted/persisted it) -- this is HOST
// COMPARISON against an already-trusted list, not input validation of a
// new untrusted value, so one defensively-malformed entry should not fail
// credential minting for every OTHER, well-formed repo host the session
// does have.
func sessionRepoHosts(rawRepos []byte) ([]string, error) {
	if len(rawRepos) == 0 {
		return nil, nil
	}
	var repos []sessionconfig.SessionConfigReposElem
	if err := json.Unmarshal(rawRepos, &repos); err != nil {
		return nil, fmt.Errorf("httpapi: unmarshal session repos: %w", err)
	}
	hosts := make([]string, 0, len(repos))
	for _, repo := range repos {
		parsed, err := url.Parse(repo.Url)
		if err != nil || parsed.Host == "" {
			continue
		}
		hosts = append(hosts, strings.ToLower(parsed.Host))
	}
	return hosts, nil
}

// shadowHostRepos parses rawRepos (sessions.repos' own raw JSONB bytes)
// and returns every repo whose clone URL's host case-insensitively
// matches host: repoFullNames is "owner/repo" for each -- every one of
// them, regardless of owner, since §30.4's own shadow-mode resolution
// below must see all of them (§30.8's "any suppressed repo suppresses the
// whole" rule, mirroring postgres.OutboxStore's own identical
// sessionRepoFullNames/ResolveEffectiveMode reasoning). byOwner groups
// the SAME repos' bare names by owner, since MintInstallationToken can
// only ever be scoped to one account's own installation -- a session
// whose matched repos span more than one owner therefore has
// len(byOwner) > 1, which this func's one caller (ScmCredentials) treats
// as "cannot be served by a single substituted credential" and refuses.
//
// A repo whose URL fails to parse, or whose host doesn't match, is
// skipped rather than erroring the whole request -- mirrors
// sessionRepoHosts' own identical "already-trusted, already-persisted
// data; one malformed entry should not fail credential minting for every
// other, well-formed repo" reasoning immediately below.
func shadowHostRepos(rawRepos []byte, host string) (repoFullNames []string, byOwner map[string][]string) {
	if len(rawRepos) == 0 {
		return nil, nil
	}
	var repos []sessionconfig.SessionConfigReposElem
	if err := json.Unmarshal(rawRepos, &repos); err != nil {
		return nil, nil
	}
	host = strings.ToLower(host)
	byOwner = make(map[string][]string)
	for _, repo := range repos {
		parsed, err := url.Parse(repo.Url)
		if err != nil || parsed.Host == "" || strings.ToLower(parsed.Host) != host {
			continue
		}
		owner, name, err := reposource.ParseOwnerRepo(repo.Url)
		if err != nil {
			continue
		}
		repoFullNames = append(repoFullNames, owner+"/"+name)
		byOwner[owner] = append(byOwner[owner], name)
	}
	return repoFullNames, byOwner
}

// sessionHasRepoHost reports whether host case-insensitively matches at
// least one of the hosts sessionRepoHosts derives from rawRepos -- ordinary
// HTTP host-header comparison convention (lowercase both sides), per this
// batch's own design decision 1.
func sessionHasRepoHost(rawRepos []byte, host string) (bool, error) {
	hosts, err := sessionRepoHosts(rawRepos)
	if err != nil {
		return false, err
	}
	host = strings.ToLower(host)
	for _, h := range hosts {
		if h == host {
			return true, nil
		}
	}
	return false, nil
}

// ownerRepo is one session repo's owner and name, as its URL spells them.
type ownerRepo struct {
	owner string
	repo  string
}

// sessionRepoForPath finds the session repo on host that path names: git's
// credential path for it, "owner/repo.git" or "owner/repo", leading and
// trailing slashes aside, compared case-insensitively, as the code host
// compares them. It returns the repo as the session's URL spells it.
func sessionRepoForPath(rawRepos []byte, host, path string) (ownerRepo, bool) {
	trimmed := strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	wantOwner, wantRepo, ok := strings.Cut(trimmed, "/")
	if !ok || wantOwner == "" || wantRepo == "" || strings.Contains(wantRepo, "/") {
		return ownerRepo{}, false
	}
	var repos []sessionconfig.SessionConfigReposElem
	if err := json.Unmarshal(rawRepos, &repos); err != nil {
		return ownerRepo{}, false
	}
	for _, repo := range repos {
		parsed, err := url.Parse(repo.Url)
		if err != nil || !strings.EqualFold(parsed.Host, host) {
			continue
		}
		owner, name, err := reposource.ParseOwnerRepo(repo.Url)
		if err != nil {
			continue
		}
		if strings.EqualFold(owner, wantOwner) && strings.EqualFold(name, wantRepo) {
			return ownerRepo{owner: owner, repo: name}, true
		}
	}
	return ownerRepo{}, false
}

// supportedSourceControlHost reports whether host case-insensitively
// equals one of ports.SupportedSourceControlHosts -- the one allowlist
// every reposource.CheckRepoHost call site uses, asked here of the host a
// credential request names rather than of a repo URL.
func supportedSourceControlHost(host string) bool {
	for _, supported := range ports.SupportedSourceControlHosts() {
		if strings.EqualFold(host, supported) {
			return true
		}
	}
	return false
}

// hostReposUnparseable reports whether any repo on host is one this code
// could not read as owner/repo.
//
// It exists because shadowHostRepos SKIPS such a repo, and a skip is
// silent: the caller sees a shorter list, not a problem. That is the right
// shape for building a substitution set -- you cannot substitute for a
// repository you cannot name -- and the wrong shape for deciding whether
// to substitute at all, where a skipped repo would quietly mean "nothing
// to suppress here".
//
// So the two questions get two functions. This one answers "was anything
// dropped", and its caller resolves shadow when the answer is yes.
func hostReposUnparseable(rawRepos []byte, host string) bool {
	if len(rawRepos) == 0 {
		return false
	}
	var repos []sessionconfig.SessionConfigReposElem
	if err := json.Unmarshal(rawRepos, &repos); err != nil {
		// Unreadable repos JSON is itself an unestablished egress mode.
		return true
	}
	host = strings.ToLower(host)
	for _, repo := range repos {
		parsed, err := url.Parse(repo.Url)
		if err != nil || parsed.Host == "" || strings.ToLower(parsed.Host) != host {
			continue
		}
		if _, _, err := reposource.ParseOwnerRepo(repo.Url); err != nil {
			return true
		}
	}
	return false
}

// githubAppNotInstalledWarning is the session-visible text
// recordGitHubAppNotInstalledWarning records for repoFullName.
func githubAppNotInstalledWarning(repoFullName string) string {
	return fmt.Sprintf("Narvi's GitHub App is not installed on %s, so this session's sandbox has no read-only credential to clone it. "+
		"Install the GitHub App on %s with read access, then retry.",
		repoFullName, repoFullName)
}

// githubAppNotInstalledWarningID is the warning's message id: derived from
// the session and the repository, so the events table's own (session_id,
// message_id) dedupe keeps one warning per session and repository however
// many credential requests fail the same way -- git asks again on every
// fetch.
func githubAppNotInstalledWarningID(sessionID pgtype.UUID, repoFullName string) string {
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte("urn:narvi:scm-credentials:github-app-not-installed:"+sessionID.String()+":"+repoFullName)).String()
}

// recordGitHubAppNotInstalledWarning appends a session-visible "warning"
// event naming repoFullName and the remedy -- the same wire type, and the
// same append-then-broadcast shape, as every other warning a session shows
// (internal/app/sessionactor's recordSessionWarning; ConfirmUpload's own
// event append for a handler outside the actor). Broadcast only when the
// row is new. Best-effort: the credential is refused either way, and a
// failure here is logged, never turned into a different response.
func recordGitHubAppNotInstalledWarning(ctx context.Context, events *postgres.EventStore, broadcaster ports.EventBroadcaster, sessionID pgtype.UUID, gen int, repoFullName string) {
	logger := platform.Logger(ctx)
	msg := sandboxws.Warning{
		Type:      "warning",
		MessageId: githubAppNotInstalledWarningID(sessionID, repoFullName),
		SessionId: sessionID.String(),
		Gen:       gen,
		Message:   githubAppNotInstalledWarning(repoFullName),
	}
	payload, err := json.Marshal(msg)
	if err != nil {
		logger.Error("httpapi: scm-credentials: marshal GitHub App not-installed warning failed", "error", err)
		return
	}
	row, err := events.Create(ctx, sqlcgen.CreateEventParams{
		SessionID: sessionID,
		Type:      "warning",
		MessageID: msg.MessageId,
		Payload:   payload,
	})
	if err != nil {
		logger.Error("httpapi: scm-credentials: record GitHub App not-installed warning failed", "error", err, "repo", repoFullName)
		return
	}
	if broadcaster != nil && row.Inserted {
		broadcaster.Broadcast(sessionID.String(), payload)
	}
}
