package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/intentclassifier"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/reviewattempt"
	"github.com/narvidev/narvi/internal/app/sessionactor"
	"github.com/narvidev/narvi/internal/domain/authz"
	"github.com/narvidev/narvi/internal/domain/environment"
	plandomain "github.com/narvidev/narvi/internal/domain/plan"
	"github.com/narvidev/narvi/internal/domain/provenance"
	"github.com/narvidev/narvi/internal/domain/reposource"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
	"github.com/narvidev/narvi/internal/domain/turn"
	"github.com/narvidev/narvi/internal/platform"
)

// scopedEnvironmentProvenanceTag is the provenance_tag value (§14.1: "carry
// a provenance tag ... so the label automation and the handoff sentinel
// (§14.4) can act on it without re-deriving intent") CreateSession writes
// onto a session's sessions.provenance_tag column whenever
// environment.RequiresProvenanceTag reports true for the Environment it just
// created. §14.1 does not specify an exact wire value, so this was this
// package's own concrete choice -- a single fixed constant, not derived
// from anything about the request, since today there is exactly one
// reason a session ever carries a provenance tag at all (a non-empty
// pathScope).
//
// (§14.4, "handoff-readiness sentinel") promotes the underlying
// string into internal/domain/provenance.ScopedEnvironment (that
// package's own doc comment explains why: a fourth caller,
// internal/app/sessionactor, needs to read this exact value and cannot
// import httpapi). This alias keeps every reference in THIS file
// unchanged -- see provenance.ScopedEnvironment's own doc comment for the
// authoritative definition; this is deliberately the ONLY place the
// string literal itself is written in Go source.
const scopedEnvironmentProvenanceTag = provenance.ScopedEnvironment

// ChildSessionOptions is CreateSessionOnTx's own additive, OPTIONAL extra
// parameter ("sentinels + suggestions", §17.2) -- a variadic
// trailing parameter (see CreateSessionOnTx's own signature) so every
// EXISTING call site (every caller before this Step, including internal/
// adapters/inbound/github's own coalesce.go, which imports this function
// directly) keeps compiling and behaving byte-for-byte identically with
// no change of its own: omitting the argument entirely is exactly the
// same as passing a zero-value ChildSessionOptions{}, which sets nothing.
//
// SpawnChildSession (childsession.go) is this Step's own general-purpose
// supplier of a non-zero value, for a caller with no already-open
// transaction of its own. internal/app/outboxworker's own
// sentinelAutoFixNotifier (sentinelautofix.go) is, since the Finding-1
// audit fix, a SECOND supplier that instead calls CreateSessionOnTx
// directly (never through SpawnChildSession): that notifier needs to
// compose the session insert with its OWN atomic per-claim row lock, on
// its own already-open transaction -- exactly the shape this function's
// own doc comment above describes ("an atomic per-resource claim lock ...
// before ever reaching this function").
type ChildSessionOptions struct {
	// ParentSessionID is the review session that spawned this child
	// session (§17.2) -- pgtype.UUID{} (invalid/NULL) for every ordinary
	// session.
	ParentSessionID pgtype.UUID
	// SpawnDepth is 1 for a direct child of a depth-0 session -- this
	// Step's own one producer always sets exactly 1 (migrations/000045's
	// own doc comment: recorded as honest, queryable data, never gated on
	// numerically by any code path in this Step -- §17.1's "no recursion"
	// rule is enforced via ProvenanceTag below, not a depth check).
	SpawnDepth int32
	// ProvenanceTag, when non-nil, OVERRIDES whatever this function would
	// otherwise compute for sessions.provenance_tag from the request's own
	// pathScope/mockConfig (the "scoped_environment" tag, above) -- a
	// sentinel-auto-fix child session carries provenance.SentinelAutoFix
	// instead, and is never itself a scoped-Environment session at the
	// same time (§17.2: "in the origin PR's own environment -- full
	// access -- never a scoped prototyping environment").
	ProvenanceTag *string

	// ReviewHeadSHA is
	// unrelated to every other field on this struct (none of which this
	// function's OWN doc comment's "parent/child" framing describes) --
	// bundled into this SAME trailing-variadic options struct anyway,
	// mirroring httpapi.CreateTurnOptions' own identical "bundle a
	// genuinely unrelated, optional, caller-supplied concern behind the
	// one variadic slot a function already has, rather than a new
	// parameter that would ripple into every OTHER call site" precedent
	// (turn.go) -- CreateSessionOnTx is called from several packages
	// (this one, internal/adapters/inbound/github's own coalesce.go),
	// and only ONE of them (a brand-new GitHub PR review session's own
	// FIRST turn) ever has a review head SHA to supply. Non-nil only for
	// that ONE caller; every other caller (including this Step's own
	// sentinel-auto-fix spawner) leaves it nil. Stored verbatim onto the
	// new session's own first turn (turns.review_head_sha) at INSERT time
	// below -- see CreateTurnOptions.ReviewHeadSHA's own doc comment
	// (turn.go) for the full "why".
	ReviewHeadSHA *string

	// ReviewDepth/ReviewDepthDecision (§26.3) mirror
	// ReviewHeadSHA's own identical shape immediately above -- see
	// CreateTurnOptions.ReviewDepth/ReviewDepthDecision's own doc comment
	// (turn.go) for the full "why".
	ReviewDepth         *string
	ReviewDepthDecision []byte

	// ReviewKnowledgeMode/ReviewKnowledgeDecision (§31.2/§31.6) mirror
	// ReviewDepth/ReviewDepthDecision's own identical shape immediately
	// above -- see CreateTurnOptions.ReviewKnowledgeMode/
	// ReviewKnowledgeDecision's own doc comment (turn.go) for the full
	// "why".
	ReviewKnowledgeMode     *string
	ReviewKnowledgeDecision []byte

	// ReviewVerdictContext (§21.1's amendment) mirrors ReviewDepth/
	// ReviewDepthDecision's own identical shape one field further -- see
	// CreateTurnOptions.ReviewVerdictContext's own doc comment (turn.go)
	// for the full "why".
	ReviewVerdictContext []byte

	// ReviewGivenFindings (§22.1.2's amendment) mirrors
	// CreateTurnOptions.ReviewGivenFindings (turn.go) for a new review
	// session's first turn: the identities its already-answered block
	// lists, set by github/coalesce.go's WINNER branch, nil for every other
	// caller.
	ReviewGivenFindings []string

	// ReviewAttempt mirrors CreateTurnOptions.ReviewAttempt (turn.go) for a
	// new review session's first turn, set by github/coalesce.go's WINNER
	// branch. Its bundle is stored when the turn is an attempt, which a turn
	// with no ReviewHeadSHA is not.
	ReviewAttempt *reviewattempt.Attempt

	// RequestTrigger and RequestText (technical plan §24.9) mirror
	// CreateTurnOptions.RequestTrigger/RequestText (turn.go) for a new
	// review session's first turn: github/coalesce.go's WINNER branch sets
	// both for a label event ("label"), and the turn records createdBy as
	// its requester with them. nil for every other caller, a mention
	// included.
	RequestTrigger *string
	RequestText    *string

	// SpawnSource (§43.1) is the source the session records when it is not
	// the request's own: the zero value records req.SpawnSource, as every
	// caller did before. POST /api/sessions alone sets it, to
	// recordedSpawnSource(ctx) -- mcp for a call bridged from an MCP tool,
	// whose body says web because that is the one value the route accepts.
	// The rollout and entitlement gates label their refusals with the same
	// value.
	SpawnSource sqlcgen.SessionSpawnSource

	// entryEfforts, when non-nil, are the efforts this session stores in
	// place of req's: the runtime's names on a closed catalogue, as
	// checkRuntimeUpFront returns them. Set by CreateSessionCore alone,
	// after that check; every other caller stores req's as given.
	entryEfforts *entryEfforts
}

// spawnSourceFor is the source a create records and labels its refusals
// with: opts.SpawnSource when set, req.SpawnSource otherwise.
func (opts ChildSessionOptions) spawnSourceFor(req restdtos.CreateSessionRequest) sqlcgen.SessionSpawnSource {
	if opts.SpawnSource != "" {
		return opts.SpawnSource
	}
	return sqlcgen.SessionSpawnSource(req.SpawnSource)
}

// storedEffort is the first turn's effort the session stores: the
// entry's (entryEfforts) when CreateSessionCore checked it, req's
// otherwise.
func (opts ChildSessionOptions) storedEffort(req restdtos.CreateSessionRequest) *string {
	if opts.entryEfforts != nil {
		return opts.entryEfforts.effort
	}
	return (*string)(req.Effort)
}

// storedBuildEffort is storedEffort for the session's build effort.
func (opts ChildSessionOptions) storedBuildEffort(req restdtos.CreateSessionRequest) *string {
	if opts.entryEfforts != nil {
		return opts.entryEfforts.buildEffort
	}
	return (*string)(req.BuildEffort)
}

// childSessionOptionsFrom returns opts[0] if the caller supplied one, or
// the zero value otherwise -- the one place CreateSessionOnTx unwraps its
// own variadic parameter, so every read site below stays a plain field
// access.
func childSessionOptionsFrom(opts []ChildSessionOptions) ChildSessionOptions {
	if len(opts) > 0 {
		return opts[0]
	}
	return ChildSessionOptions{}
}

// requestedByFor is the requester a turn records (turns.requested_by,
// technical plan §24.9): who asked, when the lane that created the turn
// records its trigger, and no one otherwise.
func requestedByFor(requestTrigger *string, asker pgtype.UUID) pgtype.UUID {
	if requestTrigger == nil {
		return pgtype.UUID{}
	}
	return asker
}

// defaultContractsPath is the contracts_path value CreateSession stores
// when a request's mockConfig is present but omits (or nulls)
// contractsPath -- Row 27's ("mocking + contract drift", §14.3) own
// concrete choice, matching §14.3's own "a shared contracts/api/*.{yaml,json}
// spec" example path exactly.
const defaultContractsPath = "contracts/api"

// CreateSession backs POST /api/sessions (§6.3), mounted (§13.1, "auth
// v1") behind internal/adapters/inbound/auth.Middleware -- see doc.go's own
// updated writeup. Decodes restdtos.CreateSessionRequest from a body
// bounded by http.MaxBytesReader(maxRequestBodyBytes) -- an oversized body
// surfaces as *http.MaxBytesError, reported as 413; any other decode
// failure (malformed JSON) is 400. repos' own schema-level minItems:1 is
// not enforced by Go's plain json.Unmarshal, so it is checked explicitly
// here -- 400 on an empty list.
//
// Each repo's own Name/Url/Branch is then validated via
// internal/domain/reposource's exported, plain-string validators -- the
// SAME package/functions internal/sandboxagent/gitclone's own
// validateRepoSpec already calls at actual git-invocation time. This is
// the trust-boundary half of defense in depth: without it, a malformed
// repo spec sat in Postgres past a 201 and only surfaced as a confusing,
// delayed spawn failure deep inside the sandbox agent. Validated here, in
// order, stopping at the first failure (matching validateRepoSpec's own
// stop-at-first-failure precedent): Name (it later reaches
// filepath.Join(workspaceDir, repo.Name) in gitclone, so an unvalidated
// Name is exactly as path-traversal-shaped a risk as an unvalidated Url/
// Branch), then Url, then Branch -- but ONLY when Branch is non-nil (nil
// means "use the repo's own default branch", exactly gitclone's own
// precedent for this identical nullable field). This runs entirely
// BEFORE pool.Begin below, so a rejected repo spec never reaches Postgres
// at all. gitclone's own validation at the deep git-invocation site is
// left completely unchanged -- sandbox-agent must never trust what it
// receives, even from a layer that validates first.
//
// §9.3 ("e2e happy path") update: req.Repos is now actually PERSISTED
// (marshaled to the sessions.repos JSONB column -- design decision 1,
// migrations/000018_session_repos.up.sql). When req.Prompt is non-nil, a
// Turn row is ALSO inserted, in the SAME Postgres transaction as the
// session insert (mirroring internal/adapters/inbound/auth's own
// createUserAndIdentity pool.Begin/WithTx/Commit pattern exactly, so a
// failure partway through never leaves an orphaned session with no turn
// or vice versa). After a successful commit, GetOrSpawn + Send(
// EnsureDispatched{}) run SYNCHRONOUSLY but are still "fire and forget" in
// the sense that matters: GetOrSpawn only hydrates local actor state (a
// few fast Postgres round trips, no external network call) and Send only
// enqueues into the actor's own mailbox -- the SLOW work (a real
// SandboxProvider.CreateSandbox call, if a spawn decision fires) happens
// entirely on the actor's own already-running background goroutine,
// AFTER this handler has already returned its 201. No naked goroutine is
// spun up here for that reason -- see this func's own inline comment at
// the call site.
//
// Row 10 ("domain: Environment scoping", §14.1) update: req.PathScope is
// OPTIONAL -- absent or null leaves environment_id/provenance_tag both
// NULL, byte-for-byte today's existing unscoped behavior. When non-empty,
// internal/domain/environment.ValidatePathScope validates every pattern
// BEFORE any Postgres write, exactly the same trust-boundary precedent the
// repo validation above already established (reject with 400 on the
// first invalid pattern, never call pool.Begin on that path). When valid,
// a new environments row is inserted in the SAME transaction as the
// session itself, the session's environment_id is set to that row's id,
// and provenance_tag is set to scopedEnvironmentProvenanceTag whenever
// environment.RequiresProvenanceTag (the real domain function, not a
// re-derived local check) reports true for it.
//
// Row 27 ("mocking + contract drift", §14.3) update: req.MockConfig is a
// SECOND, independent optional Environment attribute alongside PathScope
// (§14.1: "an optional path_scope ... and an optional mock_config" -- two
// separate optional fields, not a package deal). An environments row is
// now created whenever EITHER hasPathScope OR hasMockConfig (mockConfig
// key present in the request body at all, even as {}) is true -- the
// pre-existing hasPathScope-only gate is widened to an OR, never narrowed.
// When hasMockConfig, contractsPath resolves to req.MockConfig.
// ContractsPath's own value when non-nil, otherwise the literal
// defaultContractsPath ("contracts/api") -- mock_configured is set true and
// contracts_path is set to that resolved value on the SAME environments
// row pathScope's own block already creates (or a freshly-created one, if
// mockConfig was supplied with no pathScope). provenance_tag's own
// RequiresProvenanceTag check is untouched -- it only ever depends on
// PathScope (environment.RequiresProvenanceTag's own doc comment), so a
// mockConfig-only Environment does not, by itself, cause a session to
// carry a provenance tag.
//
// Audit remediation (security-crosscutting lens): a caller-supplied
// mockConfig.contractsPath previously reached Postgres (and, downstream,
// a real outbound GitHub API request built by internal/adapters/outbound/
// githubapi.ResolveContractsFingerprint) with ZERO validation -- unlike
// pathScope, which ValidatePathScope already gated. Fixed below by running
// the newly added environment.ValidateContractsPath (this same batch's own
// addition, mirroring ValidatePathScope's own ".." rejection at minimum,
// plus rejecting "?"/"#" -- see that function's own doc comment) BEFORE
// pool.Begin, the SAME trust-boundary precedent every other request field
// this handler validates already follows.
//
// Audit remediation (wire-contract/security-adjacent lens): req.SpawnSource
// -- a plain client-supplied JSON field -- previously reached Postgres
// VERBATIM via CreateSessionOnTx's own session insert below, with no
// restriction to "web" on this handler, even though this is the ONLY
// authenticated REST session-creation path (every other spawnSource --
// Slack/Linear/GitHub ingress -- calls CreateSessionCore/CreateSessionOnTx
// directly, from its own separate package, never through here). An
// authenticated web caller could claim spawnSource: "slack"/"linear"/
// "github" and get it persisted as-is, forging provenance in the UI's own
// source icons/filters and audit rows, and steering app/sessionactor/
// outboxenqueue.go's own turn-completion outbox routing (which genuinely
// branches on sessions.spawn_source) down a channel the session was never
// actually created through. Fixed below, right after decoding the body and
// before ever calling CreateSessionCore: any decoded req.SpawnSource other
// than "web" is rejected with 400 -- CreateSessionCore/CreateSessionOnTx
// themselves are UNCHANGED by this fix, so the bot-ingress callers above
// keep passing their own genuine spawnSource exactly as before.
//
// §5.1 ("webhook toolkit") update: everything this func used to do
// AFTER decoding the request body is now CreateSessionCore below -- a
// pure extraction, not a behavior change (every case this func's own doc
// comment above describes, and every existing test in this package's own
// _test.go files, is unchanged). The only two things that stay HERE,
// specific to the browser/REST path, are decoding the body off an actual
// *http.Request and requiring a real authenticated human caller via
// authenticatedUserID -- a webhook ingress handler (§8.2/§8.10) calls
// CreateSessionCore directly with its own already-decoded request and a
// NULL createdBy (no cookie, no human), never this func.
//
// §8.10 ("Slack ingress") update: CreateSessionCore (and
// CreateSessionError, alongside it) is now EXPORTED -- doc.go's own §5.1
// writeup left the unexported-vs-exported question deliberately open
// for §8.2/§8.10 to decide ("Whether that turns out to be ... or
// §8.2/§8.10 decide createSessionCore should be exported instead, is left
// to that work"). internal/adapters/inbound/slack lives in its own
// package (mirroring httpapi/linear/github's own one-package-per-ingress-
// surface shape, not folded into this one), so it needs the exported
// form to reach this function at all -- an unexported identifier is not
// reachable from outside internal/adapters/inbound/httpapi. This is
// still a pure rename, not a behavior change: every existing call site
// and test in this package keeps compiling (Go does not care whether a
// same-package caller uses the exported or unexported spelling).
//
// Reconciliation update (tx-support split): CreateSessionCore itself is
// now a THIN pool-based wrapper around two smaller, EXPORTED pieces --
// CreateSessionOnTx (everything up to and including the optional turn
// insert, taking an ALREADY-OPEN transaction the caller owns) and
// TriggerDispatch (the post-commit GetOrSpawn+EnsureDispatched
// fire-and-forget pattern) -- see both functions' own doc comments below
// for why. CreateSession itself (this func) is untouched by that split:
// it still calls CreateSessionCore exactly as before, and every existing
// test in this package's own _test.go files passes unchanged. Likewise,
// CreateSessionCore's own external signature/behavior -- the two things
// §8.10's Slack ingress (above) actually depends on -- is unchanged by
// this split: same params, same (sqlcgen.Session, *CreateSessionError)
// return, same validate -> insert -> commit -> dispatch sequencing.
// intentSvc is nil-safe (see recordExplicitIntentDecision's own doc
// comment) so every existing call site that doesn't care about §8.3
// can keep passing nil unchanged.
//
// repoAccess (§31.4) answers what the caller's own GitHub account may do
// on each repository the request names; authorizeCallerRepos
// (callerrepoaccess.go) refuses the request unless that account can read
// every one of them. It is a required parameter, not an option -- an
// omittable gate parameter is an omitted gate -- and a nil value refuses
// every create with 503 rather than admitting one. Production passes
// NewCallerRepoAccess over the process-wide repoaccess.Reader.
func CreateSession(pool *pgxpool.Pool, sessions *postgres.SessionStore, turns *postgres.TurnStore, environments *postgres.EnvironmentStore, auditLog *postgres.AuditLogStore, registry *sessionactor.Registry, intentSvc *intentclassifier.Service, epistemicCheckDefault bool, rolloutMode platform.RolloutMode, repoSettings *postgres.RepoSettingsStore, prSessions *postgres.GitHubPRSessionStore, repoAccess CallerRepoAccess) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		createdBy, ok := authenticatedUserID(w, r)
		if !ok {
			return
		}

		// §13.3 row 2: "Create sessions ... on own/joined sessions: admin,
		// maintainer, member" -- viewer never. No ownership resolution
		// needed here (there is no pre-existing resource to own yet, see
		// domain/authz's own doc comment on ActionCreateSession) -- the
		// zero-value Resource{} is always correct for this action.
		if !authorize(w, r, authz.ActionCreateSession, authz.Resource{}) {
			return
		}

		r.Body = platform.MaxBytesReader(w, r.Body, maxRequestBodyBytes)

		var req restdtos.CreateSessionRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			var maxBytesErr *http.MaxBytesError
			if errors.As(err, &maxBytesErr) {
				writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
				return
			}
			writeError(w, http.StatusBadRequest, "malformed request body")
			return
		}

		// Audit remediation (wire-contract/security-adjacent lens): this
		// handler is the only authenticated REST session-creation path
		// (every other spawnSource-bearing caller -- Slack/Linear/GitHub
		// ingress -- constructs sessions through its own separate code
		// path, calling CreateSessionCore/CreateSessionOnTx directly, never
		// this REST handler; see this func's own doc comment above).
		// req.SpawnSource is nonetheless a plain client-supplied JSON field
		// on this same request body, and was previously persisted onto the
		// new session row VERBATIM below -- letting an authenticated web
		// caller claim spawnSource: "slack"/"linear"/"github" here, forging
		// provenance in the UI's own source icons/filters and audit rows,
		// and steering app/sessionactor/outboxenqueue.go's own turn-
		// completion routing (which genuinely branches on
		// sessions.spawn_source) down a channel this session was never
		// actually created through. Rejected here instead: the decode step
		// above already guarantees req.SpawnSource is one of the 4 valid
		// enum values (restdtos.CreateSessionRequestSpawnSource's own
		// UnmarshalJSON rejects a missing key or any value outside
		// {web,slack,linear,github} before we ever reach this line), so
		// the only real question left is whether it's "web" -- anything
		// else is a deliberately-wrong claim, rejected with a 400 rather
		// than silently coerced, the same reject-don't-silently-coerce
		// convention validateCreateSessionRequest below already applies to
		// every other caller-supplied field.
		if req.SpawnSource != restdtos.CreateSessionRequestSpawnSourceWeb {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("spawnSource: must be %q on this endpoint, got %q", restdtos.CreateSessionRequestSpawnSourceWeb, req.SpawnSource))
			return
		}

		// Technical plan §45.3 and §13.3 (docs/DECISIONS.md, the owner's
		// answer): naming a runtime other than the deployment's
		// default is an administrator's act. Checked here, before the
		// replay below and before CreateSessionCore resolves the runtime
		// against what the deployment offers (422), so a caller who may not
		// choose learns nothing about the offer, and a key is never a way
		// round the check; an MCP call reaches this same line, as the user
		// who approved its client. Nothing is written on a refusal.
		if !authorizeRuntimeChoice(w, r, sessions.RuntimeOffer(), requestedRuntime(req), runtimeChoiceRemedyOmit) {
			return
		}

		// §43.1: the source this session records is decided here, from the
		// request's context, never from its body -- mcp exactly when an MCP
		// tool call bridged here, web otherwise (recordedSpawnSource).
		source := recordedSpawnSource(ctx)

		// §43.8: a create carrying an idempotencyKey this user has already
		// used is a replay, answered from the session that key created when
		// that session records source too (replayCreate) -- looked up only
		// now, after authorization above, so a key is never a way to read a
		// session its holder could not create.
		key, kerr := parseIdempotencyKey(req)
		if kerr != nil {
			writeError(w, http.StatusBadRequest, kerr.Error())
			return
		}
		var requestSHA256 []byte
		if key.Valid {
			sum, herr := createRequestSHA256(req)
			if herr != nil {
				platform.Logger(ctx).Error("httpapi: hash create-session request failed", "error", herr)
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
			requestSHA256 = sum
			if replayCreate(w, r, sessions, createdBy, key, source, requestSHA256) {
				return
			}
		}

		// §31.4: every repository the request names must be readable with
		// the caller's own GitHub account -- the session's branch is
		// pushed and its pull request opened with that account, so a
		// session it cannot read could not deliver (callerrepoaccess.go).
		// Checked here: after the replay above, which answers a session
		// this caller already created without checking again; after the
		// request's shape is validated, so a malformed request is refused
		// before GitHub is asked anything (CreateSessionCore validates it
		// again, harmlessly); and before CreateSessionCore, so with no
		// transaction open and before the known and revoked checks -- a
		// repository the caller cannot read is refused the same way
		// whether this deployment knows it or not. repoAccess is a
		// required parameter: a nil one refuses (503).
		if _, verr := validateCreateSessionRequest(req); verr != nil {
			writeError(w, verr.Status, verr.Message)
			return
		}
		if cerr := authorizeCallerRepos(ctx, repoAccess, auditLog, createdBy, string(source), req.Repos); cerr != nil {
			writeError(w, cerr.Status, cerr.Message)
			return
		}

		// rolloutMode/repoSettings (§32): a 403 with an explicit
		// "repository not enrolled" message (checkRolloutGate's own
		// Message) is exactly what the generic writeError(w, cerr.Status,
		// cerr.Message) branch immediately below already produces for
		// ANY CreateSessionError -- REST needs no special-casing of
		// CreateSessionError.RolloutRefusal at all, unlike the three
		// non-REST ingress channels (Linear/Slack/the sentinel-autofix
		// outbox), which route an ordinary error down a retry path that
		// must be bypassed for a permanent policy refusal (see each of
		// those call sites' own doc comments).
		created, cerr := CreateSessionCore(ctx, pool, sessions, turns, environments, auditLog, registry, req, createdBy, epistemicCheckDefault, rolloutMode, repoSettings, prSessions, ChildSessionOptions{SpawnSource: source})
		if cerr != nil {
			// A concurrent create with the same key committed first: this
			// one's insert waited on the unique index, failed, and rolled
			// back. The winner is committed now, so it is read and answered
			// like any replay, its source compared too -- one session
			// either way.
			if cerr.IdempotencyConflict && replayCreate(w, r, sessions, createdBy, key, source, requestSHA256) {
				return
			}
			writeError(w, cerr.Status, cerr.Message)
			return
		}

		// §8.3 ("intent classifier", §8.3/§18): this is the ONE
		// surface that ever supplies its own decision rather than calling
		// Classify -- a human's own explicit plan/build toggle on the web
		// UI, known the moment the session is created (§18.4's own
		// "architecturally capable of having classified it themselves"
		// carve-out). See recordExplicitIntentDecision's own doc comment.
		// The surface argument is hardcoded to "web", NOT req.SpawnSource:
		// req.SpawnSource is a client-supplied JSON field on this same
		// request body, and this handler (CreateSession, the generic
		// authenticated /api/sessions REST endpoint) is structurally only
		// ever reachable as the real web surface -- Slack/Linear/GitHub
		// ingress each construct sessions through their own separate code
		// paths (CreateSessionCore/CreateSessionOnTx/CreateTurnForBot
		// called directly from internal/adapters/inbound/{slack,linear,
		// github}), never through this REST handler. §18.4 requires this
		// check to be "server-side and never trust a client-supplied
		// claim" -- honoring req.SpawnSource here would let a client
		// hitting /api/sessions directly claim spawnSource: "slack" (or
		// linear/github) in its JSON body and get an "explicit" decision
		// recorded against a surface this handler never actually is.
		// req.SpawnSource itself is, by this point, already forced to
		// "web" (the audit-remediation check above, run before
		// CreateSessionCore was ever called) -- so the "session's own
		// sessions.spawn_source column below" concern this comment used to
		// flag as separate and untouched is now closed too, by that same
		// fix. §43.1 update: the surface is now the source the session
		// recorded, which this handler decided from the request's context
		// (recordedSpawnSource) -- still never the body's own claim, and
		// never anything but web or mcp here.
		recordExplicitIntentDecision(ctx, intentSvc, created.ID, string(created.SpawnSource), req.PlanMode)

		writeJSON(w, http.StatusCreated, sessionToDTO(created))
	}
}

// CreateSessionError carries the exact (status, message) pair the HTTP
// handler should surface for a CreateSessionCore/CreateSessionOnTx
// failure -- a distinct type (rather than a plain error) so CreateSession's
// own writeError call sites, and every message they produce, stay
// byte-for-byte identical to what this codebase's existing tests already
// assert. Exported (alongside
// CreateSessionCore/CreateSessionOnTx) so a caller outside this package
// can inspect Status/Message directly -- including internal/adapters/
// inbound/slack (§8.10), which reads cerr.Status/cerr.Message directly.
type CreateSessionError struct {
	Status  int
	Message string

	// RolloutRefusal (§10 Phase 6, §32) is true iff this error
	// came from checkRolloutGate (rolloutgate.go) -- a PERMANENT policy
	// refusal ("this repo is not enrolled in the cohort rollout"), never a
	// transient failure. §32's own "machine-checkable refusal marker"
	// requirement: three of CreateSessionOnTx's own callers (Linear,
	// Slack, the sentinel-autofix outbox) route an ordinary create error
	// down a RETRY path (release a claim, redeliver) that is correct for a
	// transient DB error but actively wrong for a refusal that will
	// reproduce identically on every retry forever -- checking this field
	// (never Message, which is prose, not an API) is how each of those
	// three call sites tells the two apart structurally.
	RolloutRefusal bool

	// RepoEntitlementDenied (§31.4) is true iff this error came
	// from ResolveRepoEntitlement (repoentitlementgate.go) with a
	// DEMONSTRATED (never merely transient) denial -- a further
	// machine-checkable refusal marker, mirroring RolloutRefusal's own
	// exact shape and reasoning immediately above: a repo that is not
	// entitled will be refused identically on every retry until it is
	// (i.e. until it has a real github_pr_sessions row), so a caller that
	// routes ANY error down a blind retry path should tell the two apart
	// structurally, never by string-matching Message. Defect-2 audit fix:
	// all four non-REST ingress paths (slack/handler.go, linear/
	// webhook.go, github/coalesce.go, outboxworker/sentinelautofix.go) now
	// check this field, mirroring RolloutRefusal's own established
	// terminal-vs-retry handling on each of those four surfaces exactly --
	// before this fix, this field existed but had no production reader, so
	// a permanent entitlement denial fell into each surface's own generic,
	// retried-forever transient-failure branch. See ResolveRepoEntitlement's
	// own doc comment for the full fail-closed-vs-terminal split this
	// field depends on.
	RepoEntitlementDenied bool

	// RepoEntitlementRevoked (§31.4, "Un-entitlement") is true iff the
	// denial above is an administrator's revocation of a named repository
	// (repo_entitlement_revocations), never an unknown one. It is only ever
	// set together with RepoEntitlementDenied, so a caller that never
	// checks this field still treats the refusal as permanent; a caller
	// that does tells the person who can lift it (an administrator, by
	// restoring the repository) in its own words instead of "not
	// configured".
	RepoEntitlementRevoked bool

	// IdempotencyConflict (§43.8) is true iff the session insert failed on
	// migrations/000150's unique (created_by, create_idempotency_key) index:
	// a concurrent create by the same user with the same key committed
	// first. POST /api/sessions answers it by reading that session back
	// (replayCreate); no other caller sends a key.
	IdempotencyConflict bool

	// ParentStopped (technical plan §3.3's stop) is true iff the session
	// would be a child (ChildSessionOptions.ParentSessionID) of a session a
	// person stopped and nobody has resumed since -- another permanent
	// refusal, like RolloutRefusal: the parent's stop request is cleared
	// only by a person's own act on it (SessionStore.ClearStopRequest's
	// callers), never by a retry, so a caller that routes an ordinary
	// create error down a retry path (the sentinel auto-fix outbox) checks
	// this field and gives up instead.
	ParentStopped bool
}

func (e *CreateSessionError) Error() string { return e.Message }

// validatedCreateSessionInput carries every value validateCreateSessionRequest
// has already normalized/derived from a request -- reposJSON (the
// marshaled req.Repos, ready for the session insert), the resolved
// pathScope slice and its hasPathScope flag, and hasMockConfig/
// contractsPath -- so a caller that already validated does not need to
// re-derive any of it.
type validatedCreateSessionInput struct {
	reposJSON     []byte
	pathScope     []string
	hasPathScope  bool
	hasMockConfig bool
	contractsPath string

	// docker/hasDocker (§27.5) mirror pathScope/hasPathScope's own
	// shape: docker is req.Docker itself (a plain bool, no tri-state
	// needed -- absent and explicit-false are behaviorally identical), and
	// hasDocker is docker's own value, kept as a separate field purely for
	// symmetry with hasMockConfig/hasEgressPolicy at this struct's other
	// call sites (createSessionOnTx's own "does this request need a new
	// Environment row at all" gate).
	docker    bool
	hasDocker bool

	// egressPolicy/hasEgressPolicy (§27.6) mirror mockConfig's own
	// shape: hasEgressPolicy is true whenever the request body carried an
	// "egressPolicy" key at all (req.EgressPolicy != nil); egressPolicy is
	// the already-validated (environment.ValidateEgressPolicy) domain
	// value to persist. The zero value is EgressPolicy{} (Mode == ""),
	// exactly matching "no policy attached to this Environment" for the
	// hasEgressPolicy == false case.
	egressPolicy    environment.EgressPolicy
	hasEgressPolicy bool

	// idempotencyKey/requestSHA256 (§43.8, migrations/000150): the request's
	// own key, parsed, and the hash a replay of it is compared by --
	// idempotencyKey.Valid false and requestSHA256 nil when the request
	// carries no key.
	idempotencyKey pgtype.UUID
	requestSHA256  []byte
}

// validateCreateSessionRequest performs every check CreateSession's own
// doc comment above describes as running "BEFORE any Postgres write" --
// repos non-empty, each repo's Name/Url/Branch (reposource), pathScope
// (environment.ValidatePathScope), and mockConfig.contractsPath
// (environment.ValidateContractsPath) -- and nothing else: no tx, no
// pool, no I/O of any kind, so it is always safe (and cheap) to call
// before a transaction/connection exists.
//
// It has exactly two callers, deliberately: CreateSessionCore calls it
// FIRST, before pool.Begin, so a request that fails this validation never
// acquires a pooled Postgres connection at all -- restoring the same
// trust-boundary invariant this handler documented before the tx-support
// split (a rejected repo/pathScope/contractsPath spec never reaches
// Postgres). CreateSessionOnTx ALSO calls it, at its own top, before
// touching tx -- necessary because CreateSessionOnTx is called directly
// by callers that already hold their own open transaction (e.g. a webhook
// ingress handler mid-critical-section) and have not necessarily
// revalidated the request themselves. Calling it twice on the
// CreateSessionCore path (once to gate pool.Begin, once again inside
// CreateSessionOnTx) is deliberate, harmless, in-memory-only duplication,
// not a bug -- see CreateSessionCore's own doc comment below.
func validateCreateSessionRequest(req restdtos.CreateSessionRequest) (validatedCreateSessionInput, *CreateSessionError) {
	if len(req.Repos) < 1 {
		return validatedCreateSessionInput{}, &CreateSessionError{Status: http.StatusBadRequest, Message: "repos must be non-empty"}
	}

	// Validate every repo's Name/Url/Branch. Stops at the first failure,
	// in order, matching gitclone's own validateRepoSpec precedent
	// exactly; does not attempt to collect/report every failure across
	// every repo at once.
	for i, repo := range req.Repos {
		if err := reposource.ValidateRepoName(repo.Name); err != nil {
			return validatedCreateSessionInput{}, &CreateSessionError{Status: http.StatusBadRequest, Message: fmt.Sprintf("repos[%d].name: %s", i, err)}
		}
		if err := reposource.ValidateRepoURL(repo.Url); err != nil {
			return validatedCreateSessionInput{}, &CreateSessionError{Status: http.StatusBadRequest, Message: fmt.Sprintf("repos[%d].url: %s", i, err)}
		}
		if repo.Branch != nil {
			if err := reposource.ValidateBranch(*repo.Branch); err != nil {
				return validatedCreateSessionInput{}, &CreateSessionError{Status: http.StatusBadRequest, Message: fmt.Sprintf("repos[%d].branch: %s", i, err)}
			}
		}
	}

	reposJSON, err := json.Marshal(req.Repos)
	if err != nil {
		return validatedCreateSessionInput{}, &CreateSessionError{Status: http.StatusInternalServerError, Message: "internal error"}
	}

	// pathScope is OPTIONAL (contracts/rest/v1/dtos.schema.json's
	// CreateSessionRequest.pathScope) -- req.PathScope may be nil
	// (absent) or point at a nil/empty slice (present but null/[]);
	// either way that means "unscoped", exactly today's existing
	// behavior. Only a genuinely non-empty pathScope triggers validation
	// + environment creation.
	var pathScope []string
	if req.PathScope != nil {
		pathScope = []string(*req.PathScope)
	}
	hasPathScope := len(pathScope) > 0

	if hasPathScope {
		if err := environment.ValidatePathScope(pathScope); err != nil {
			return validatedCreateSessionInput{}, &CreateSessionError{Status: http.StatusBadRequest, Message: fmt.Sprintf("pathScope: %s", err)}
		}
	}

	// mockConfig is OPTIONAL and INDEPENDENT of pathScope (row 27,
	// "mocking + contract drift", §14.3 -- see CreateSession's own doc
	// comment). hasMockConfig is true whenever the request body carried a
	// "mockConfig" key at all (req.MockConfig != nil), even as {} --
	// contractsPath resolves to the caller's own value when supplied,
	// otherwise defaultContractsPath.
	hasMockConfig := req.MockConfig != nil
	contractsPath := defaultContractsPath
	if hasMockConfig && req.MockConfig.ContractsPath != nil {
		contractsPath = *req.MockConfig.ContractsPath

		// Audit remediation (security-crosscutting lens): a
		// caller-supplied mockConfig.contractsPath previously reached
		// Postgres (and, downstream, a real outbound GitHub API request
		// built by internal/adapters/outbound/githubapi.
		// ResolveContractsFingerprint) with ZERO validation -- unlike
		// pathScope, which ValidatePathScope already gated.
		// defaultContractsPath itself is never run through this check --
		// it is this handler's own fixed, known-safe constant, not
		// caller input.
		if err := environment.ValidateContractsPath(contractsPath); err != nil {
			return validatedCreateSessionInput{}, &CreateSessionError{Status: http.StatusBadRequest, Message: fmt.Sprintf("mockConfig.contractsPath: %s", err)}
		}
	}

	// docker (§27.5) is a plain, always-present bool (unlike
	// pathScope/mockConfig's own genuinely-optional-key shape) -- see
	// validatedCreateSessionInput.docker's own doc comment for why no
	// tri-state is needed. Nothing to validate here: every bool value is
	// already valid; the fail-closed provider-capability check
	// (environment.CheckSubstrateCapabilities) runs separately, in
	// CreateSessionCore, once a real SandboxProvider is reachable -- this
	// function stays pure/I-O-free like every other check it runs.
	hasDocker := req.Docker

	// egressPolicy is OPTIONAL and INDEPENDENT of docker/pathScope/
	// mockConfig (row 27's own "either" gate, extended here), mirroring
	// mockConfig's own genuinely-optional-key shape exactly: hasEgressPolicy
	// is true whenever the request body carried an "egressPolicy" key at
	// all (req.EgressPolicy != nil).
	var egressPolicy environment.EgressPolicy
	hasEgressPolicy := req.EgressPolicy != nil
	if hasEgressPolicy {
		egressPolicy = environment.EgressPolicy{
			Mode:      environment.EgressMode(req.EgressPolicy.Mode),
			Allowlist: append([]string(nil), req.EgressPolicy.Allowlist...),
		}
		if err := environment.ValidateEgressPolicy(egressPolicy); err != nil {
			return validatedCreateSessionInput{}, &CreateSessionError{Status: http.StatusBadRequest, Message: fmt.Sprintf("egressPolicy: %s", err)}
		}
	}

	// idempotencyKey (§43.8) is optional; when present it must be a UUID
	// (the REST decode does not check format:uuid) and its request hash is
	// stored with it.
	idempotencyKey, kerr := parseIdempotencyKey(req)
	if kerr != nil {
		return validatedCreateSessionInput{}, &CreateSessionError{Status: http.StatusBadRequest, Message: kerr.Error()}
	}
	var requestSHA256 []byte
	if idempotencyKey.Valid {
		sum, herr := createRequestSHA256(req)
		if herr != nil {
			return validatedCreateSessionInput{}, &CreateSessionError{Status: http.StatusInternalServerError, Message: "internal error"}
		}
		requestSHA256 = sum
	}

	return validatedCreateSessionInput{
		reposJSON:       reposJSON,
		pathScope:       pathScope,
		hasPathScope:    hasPathScope,
		hasMockConfig:   hasMockConfig,
		contractsPath:   contractsPath,
		docker:          req.Docker,
		hasDocker:       hasDocker,
		egressPolicy:    egressPolicy,
		hasEgressPolicy: hasEgressPolicy,
		idempotencyKey:  idempotencyKey,
		requestSHA256:   requestSHA256,
	}, nil
}

// checkSubstrateCapabilitiesUpFront is §27.5's own up-front half of the
// "fail-closed, twice" rule (§27.5/§27.6, brief point A) -- the clearest-
// possible-UX refusal at session-creation time, BEFORE any Postgres
// write, when this request's own docker/egressPolicy asks for a substrate
// requirement the CONFIGURED provider does not report supporting.
//
// Deliberately its own function, not folded into validateCreateSessionRequest:
// that function is pure/I-O-free by design (CreateSessionCore's own doc
// comment: "no tx, no pool, no I/O of any kind, so it is always safe...
// to call before a transaction/connection exists") and is called from
// BOTH CreateSessionCore and CreateSessionOnTx -- but a live
// ports.SandboxProvider is only reachable via registry, which
// CreateSessionOnTx's OTHER direct callers (automation/sentinelfix/
// coalesce/child-session -- see that function's own doc comment) do not
// carry today, since none of them construct a request with docker/
// egressPolicy set (verified: none of their own req-building code sets
// either new field). This check therefore lives at the ONE call site
// that both has provider access AND is the sole path every externally-
// reachable, potentially docker/egressPolicy-carrying request funnels
// through today (CreateSessionCore -- Web/Slack/Linear/bot all call it).
// A future Step that threads Environment-level docker/egress inheritance
// into one of CreateSessionOnTx's other direct callers must add the
// identical check at that new call site -- named here, not silently left
// as a gap (mirroring this codebase's own "honest, documented limitation"
// convention).
//
// Nothing to check (returns nil immediately, without ever touching
// registry) when the request asks for neither req.Docker nor an
// enforcement-requiring req.EgressPolicy -- the overwhelming common case,
// and the reason a nil registry.Provider() (some test/dev setups) never
// blocks an ordinary session that never asked for either.
func checkSubstrateCapabilitiesUpFront(ctx context.Context, registry *sessionactor.Registry, req restdtos.CreateSessionRequest) *CreateSessionError {
	dockerRequired := req.Docker
	egressEnforcementRequired := req.EgressPolicy != nil && environment.EgressMode(req.EgressPolicy.Mode) == environment.EgressModeAllowlist
	if !dockerRequired && !egressEnforcementRequired {
		return nil
	}

	var caps ports.Capabilities
	if registry != nil {
		if provider := registry.Provider(); provider != nil {
			caps = provider.Capabilities()
		}
	}
	// A nil registry/provider leaves caps at its zero value (every field
	// false) -- fail-closed, the same as a real provider that genuinely
	// supports neither: a docker/enforced-egress request with no reachable
	// provider to honor it is refused exactly like one a real,
	// unsupporting provider refuses.

	if err := environment.CheckSubstrateCapabilities(dockerRequired, egressEnforcementRequired, caps.DockerInSandbox, caps.EgressPolicy); err != nil {
		if capability, ok := environment.RefusedCapability(err); ok {
			platform.CountSandboxCapabilityRefused(ctx, capability)
		}
		return &CreateSessionError{Status: http.StatusUnprocessableEntity, Message: err.Error()}
	}
	return nil
}

// CreateSessionOnTx does everything CreateSession's own doc comment above
// describes AFTER decoding the request body, up to and including the
// optional turn insert: repo validation, pathScope/mockConfig validation,
// the conditional environment insert, the session insert, and the
// conditional turn insert -- all on tx. It deliberately does NOT call
// tx.Commit (or Rollback) and does NOT trigger post-commit dispatch: tx is
// an ALREADY-OPEN transaction the CALLER owns entirely (begins, commits or
// rolls back, in every case -- including every error path out of this
// function), so this function must never assume it is safe to finalize
// that transaction itself. This is what lets a caller that is already
// holding a different, unrelated lock on the SAME transaction (e.g. an
// atomic per-resource claim taken via SELECT ... FOR UPDATE before ever
// reaching this function) create the session+turn INLINE, on that same
// connection, instead of needing a second, simultaneous connection out of
// the pool for a nested pool.Begin -- exactly the connection-pool
// exhaustion/deadlock risk a second, independently-opened transaction
// would risk under real concurrent load.
//
// hasPrompt reports whether req.Prompt was non-nil (so a turn was
// actually inserted) -- the caller uses this, ONCE ITS OWN outer
// transaction has committed, to decide whether TriggerDispatch below is
// needed at all; CreateSessionOnTx itself never fires that trigger, since
// firing it before the caller's own commit would risk dispatching against
// a session/turn that a subsequent rollback then makes disappear.
//
// createdBy is a NULLABLE creator (pgtype.UUID with Valid == false stored
// as a genuine SQL NULL in sessions.created_by) -- matching sqlcgen.
// CreateSessionParams.CreatedBy's own pgtype.UUID nullability and this
// schema's own documented intent (contracts/rest/v1/dtos.schema.json:
// Session.createdBy, "Null for bot/automation-created sessions with no
// direct human user"). CreateSession (the HTTP handler above, via
// CreateSessionCore) always passes a Valid one today, since it still
// hard-requires authenticatedUserID -- but this function itself never
// assumes that: a webhook ingress caller (§8.2/§8.10) with no
// cookie-authenticated human passes an explicitly invalid pgtype.UUID{}
// here instead.
//
// auditLog is §13.2's own addition (§13.3: "written in the same
// transaction as the change"): an audit_log row is inserted on this SAME
// tx, right after the session row itself, for EVERY caller of this
// function -- the browser REST path (CreateSession, a real authenticated
// createdBy) and every webhook-ingress path (§8.2/§8.10's own GitHub/
// Slack/Linear session creation, createdBy left invalid) alike, mirroring
// sessions.created_by's own existing NULL-for-bot convention: actor_user_id
// is NULL on a bot-attributed row, never a fabricated "system user".
//
// epistemicCheckDefault (F6, adversarial review) is a REQUIRED
// parameter, exactly mirroring createTurnLocked's own identical parameter
// (turn.go's own doc comment on why: every call site must compile-time-
// decide what to pass, never a silently-defaulted zero value) -- this
// closes F6's own verified gap: this function's own turn insert below
// used to bypass turn.MaybeInjectEpistemicPreamble entirely (the ONE other
// raw turns.Create site, alongside workflowengine's dispatchNextAttempt
// and DecidePlanOnTx, that did), so a session created WITH a prompt here
// never got the devil's-advocate preamble even when the platform default
// (or this SAME session's own just-inserted EpistemicCheckEnabled
// override) called for it -- including the "compounding absurdity" F6
// names: a caller opting in with {"epistemicCheckEnabled": true, "prompt":
// "..."} used to get no preamble on the very turn it opted in for, since
// created.EpistemicCheckEnabled (read back from this SAME INSERT ...
// RETURNING *, so it reflects the value just written) is now consulted
// below instead. Most callers pass their own real, operator-configured
// platform.Config.EpistemicCheckDefault; internal/adapters/inbound/github's
// own coalesce.go (the WINNER path, a brand-new PR REVIEW session) passes
// a hardcoded false instead -- see that call site's own doc comment for
// why (F7: a review session must never get the builder-only preamble,
// mirroring reviewretrigger.go's identical REUSE-branch precedent).
//
// rolloutMode/repoSettings (§10 Phase 6, §32) are REQUIRED
// parameters, not a variadic/optional trailing slot -- deliberately
// mirroring epistemicCheckDefault's own "every call site must
// compile-time-decide what to pass, never a silently-defaulted zero
// value" precedent immediately above, one level stricter: an omittable
// gate parameter is an omitted gate, and §32's own standing rule is that
// a check every future call site must remember is not a guard. Every
// current and future caller of this function fails to compile until it
// supplies both -- see rolloutgate.go's own checkRolloutGate, called
// immediately below, right after validateCreateSessionRequest and BEFORE
// the environment/session inserts, on this SAME tx.
//
// entitlement (§31.4) is the IDENTICAL required-parameter
// discipline, one Step later, but ONE LEVEL further removed than
// rolloutMode/repoSettings: this is not a store CreateSessionOnTx queries
// itself, it is the ALREADY-MADE RepoEntitlementDecision the caller's own
// ResolveRepoEntitlement call (repoentitlementgate.go) produced BEFORE
// this function was ever invoked, with no transaction open at all -- see
// that function's own doc comment, and RepoEntitlementDecision's own, for
// the full "why" (the Defect-1 audit fix: the OLD in-tx
// checkRepoEntitlementGate needed a SECOND pool connection for its own
// denial audit write while tx was still open, and could wedge the whole
// pool under concurrent denials). CreateSessionOnTx only ever CONSULTS
// entitlement (right after validation, before checkRolloutGate below) --
// it never re-resolves it, and never touches prSessions/auditLog for this
// purpose itself. It closes the clone amplification §31.4 names -- the
// sandbox credential helper (internal/sandboxagent/gitclone/clone.go)
// serves whatever repo list sessions.repos ends up naming, so an
// unentitled repo must be refused before that column is ever written, for
// every caller of this function (unlike rolloutMode, this predicate has
// no NARVI_ROLLOUT_MODE-shaped no-op escape hatch) -- with exactly one
// deliberate exemption, req.SpawnSource == github, see
// ResolveRepoEntitlement's own doc comment for why that one is a
// correctness requirement, not a convenience.
func CreateSessionOnTx(ctx context.Context, tx pgx.Tx, sessions *postgres.SessionStore, turns *postgres.TurnStore, environments *postgres.EnvironmentStore, auditLog *postgres.AuditLogStore, req restdtos.CreateSessionRequest, createdBy pgtype.UUID, epistemicCheckDefault bool, rolloutMode platform.RolloutMode, repoSettings *postgres.RepoSettingsStore, entitlement RepoEntitlementDecision, childOpts ...ChildSessionOptions) (session sqlcgen.Session, hasPrompt bool, cerr *CreateSessionError) {
	logger := platform.Logger(ctx)
	opts := childSessionOptionsFrom(childOpts)

	// Technical plan §3.3's stop, no orphan child: before anything else, a
	// child's parent row is read FOR SHARE. The foreign key's own KEY SHARE
	// lock does not conflict with a stop's UPDATE of the parent, and even
	// where it waits for the stop's row lock it then inserts the child
	// without ever reading the request; FOR SHARE conflicts with both, and
	// once the stop commits it reads the row the stop wrote. So a spawn
	// racing a stop either commits first -- and the stop's walk of the
	// parent's descendants, which starts after the parent's own stop has
	// committed, finds this child -- or waits for the stop and is refused
	// here. A parent that no longer exists is left to the foreign key,
	// exactly as before.
	if opts.ParentSessionID.Valid {
		stopRequestedAt, err := sessions.WithTx(tx).StopRequestedAtForShare(ctx, opts.ParentSessionID)
		switch {
		case err == nil && stopRequestedAt.Valid:
			logger.Info("httpapi: child session refused: its parent session was stopped",
				"parent_session_id", opts.ParentSessionID.String())
			return sqlcgen.Session{}, false, &CreateSessionError{Status: http.StatusConflict, Message: parentStoppedMessage, ParentStopped: true}
		case err != nil && !errors.Is(err, pgx.ErrNoRows):
			logger.Error("httpapi: read parent session's stop request failed", "error", err)
			return sqlcgen.Session{}, false, &CreateSessionError{Status: http.StatusInternalServerError, Message: "internal error"}
		}
	}

	// All request validation (repos non-empty, each repo's Name/Url/
	// Branch, pathScope, mockConfig.contractsPath) lives in
	// validateCreateSessionRequest -- see its own doc comment for why
	// this function calls it too, even though CreateSessionCore (the
	// only caller with no already-open tx) already calls it before ever
	// reaching this function's tx parameter.
	validated, verr := validateCreateSessionRequest(req)
	if verr != nil {
		return sqlcgen.Session{}, false, verr
	}
	reposJSON := validated.reposJSON
	pathScope := validated.pathScope
	hasPathScope := validated.hasPathScope
	hasMockConfig := validated.hasMockConfig
	contractsPath := validated.contractsPath
	hasDocker := validated.hasDocker
	egressPolicy := validated.egressPolicy
	hasEgressPolicy := validated.hasEgressPolicy

	// §31.4's own entitlement gate: entitlement was already fully
	// RESOLVED by the caller's own ResolveRepoEntitlement call
	// (repoentitlementgate.go), before this transaction ever began -- this
	// just consults that already-made decision, right after validation and
	// BEFORE checkRolloutGate below. See entitlement's own parameter doc
	// comment above, and RepoEntitlementDecision's own doc comment
	// (repoentitlementgate.go), for the full "why a decision, not a
	// decider" reasoning (the Defect-1 audit fix).
	if !entitlement.admitted {
		// Defensive fail-closed backstop ONLY -- every real caller of this
		// function already called ResolveRepoEntitlement itself and
		// returned ITS OWN non-nil *CreateSessionError immediately, before
		// ever reaching pool.Begin, so production code never actually
		// reaches this branch (see repoentitlementgate.go's own top doc
		// comment for the full list of callers). It exists purely so a
		// caller that some future edit accidentally lets skip the resolver
		// -- or that constructs RepoEntitlementDecision's own zero value
		// some other way -- still fails CLOSED here rather than silently
		// creating an unentitled session; RepoEntitlementDecision's own
		// zero value is unadmitted BY CONSTRUCTION for exactly this
		// reason. Treated like every other caller-wiring defect in this
		// function (mirrors the nil-prSessions precedent this used to
		// guard against, in the old in-tx gate): 503, not counted or
		// audited as a genuine policy denial, since this is not a
		// demonstrated fact about any specific repository.
		logger.Error("httpapi: repo entitlement decision was never resolved before session creation; failing closed")
		return sqlcgen.Session{}, false, &CreateSessionError{Status: http.StatusServiceUnavailable, Message: "repository entitlement could not be verified: not resolved"}
	}

	// §10's own primary gate (§10 Phase 6, §32): checked AFTER
	// validation, BEFORE the environment/session inserts below, on this
	// SAME tx -- see checkRolloutGate's own doc comment (rolloutgate.go)
	// for the full "why here" reasoning, including the no-op short-circuit
	// that keeps this a zero-cost no-op for every deployment that has
	// never set NARVI_ROLLOUT_MODE=cohort.
	source := opts.spawnSourceFor(req)
	if gerr := checkRolloutGate(ctx, tx, repoSettings, rolloutMode, req, string(source)); gerr != nil {
		return sqlcgen.Session{}, false, gerr
	}

	// An environments row is inserted in this SAME transaction, BEFORE
	// the session row itself, so the session insert below can set
	// environment_id to it directly, whenever ANY of pathScope/mockConfig/
	// docker/egressPolicy was supplied -- matching CreateSession's own doc
	// comment (row 27's "either" gate, extended by §27.5/§27.6,
	// to the two new independent attributes). environment_id/
	// provenanceTag both stay their pgtype/Go zero values (NULL) when NONE
	// is present, identical to every session created before this batch.
	var environmentID pgtype.UUID
	var provenanceTag *string
	if hasPathScope || hasMockConfig || hasDocker || hasEgressPolicy {
		var pathScopeJSON []byte
		if hasPathScope {
			var marshalErr error
			pathScopeJSON, marshalErr = json.Marshal(pathScope)
			if marshalErr != nil {
				logger.Error("httpapi: marshal pathScope failed", "error", marshalErr)
				return sqlcgen.Session{}, false, &CreateSessionError{Status: http.StatusInternalServerError, Message: "internal error"}
			}
		}

		var contractsPathCol *string
		if hasMockConfig {
			contractsPathCol = &contractsPath
		}

		// egress_policy_mode/egress_policy_allowlist (§27.6)
		// store the CUSTOMER's own configured policy ONLY -- the
		// server-appended allowlist floor is never persisted here; it is
		// computed fresh every time a SessionConfig is assembled from
		// this row (internal/app/sessionactor's own assembleSessionConfig,
		// via environment.AppendAllowlistFloor) -- see migrations/
		// 000095_environment_docker_egress.up.sql's own doc comment for
		// why. Both columns stay nil/NULL unless egressPolicy was
		// actually supplied. egress_policy_allowlist is populated ONLY
		// when Mode == EgressModeAllowlist -- migrations/
		// 000095_environment_docker_egress.up.sql's own CHECK constraint
		// enforces this pairing at the schema level too (an "open" row
		// with a non-NULL allowlist column is structurally rejected), so
		// this must match it exactly rather than always marshaling
		// whatever egressPolicy.Allowlist happens to hold.
		var egressPolicyModeCol *string
		var egressPolicyAllowlistJSON []byte
		if hasEgressPolicy {
			mode := string(egressPolicy.Mode)
			egressPolicyModeCol = &mode
			if egressPolicy.Mode == environment.EgressModeAllowlist {
				var marshalErr error
				egressPolicyAllowlistJSON, marshalErr = json.Marshal(egressPolicy.Allowlist)
				if marshalErr != nil {
					logger.Error("httpapi: marshal egressPolicy.allowlist failed", "error", marshalErr)
					return sqlcgen.Session{}, false, &CreateSessionError{Status: http.StatusInternalServerError, Message: "internal error"}
				}
			}
		}

		env, envErr := environments.WithTx(tx).Create(ctx, sqlcgen.CreateEnvironmentParams{
			PathScope:             pathScopeJSON,
			MockConfigured:        hasMockConfig,
			ContractsPath:         contractsPathCol,
			DockerRequired:        hasDocker,
			EgressPolicyMode:      egressPolicyModeCol,
			EgressPolicyAllowlist: egressPolicyAllowlistJSON,
		})
		if envErr != nil {
			logger.Error("httpapi: create environment failed", "error", envErr)
			return sqlcgen.Session{}, false, &CreateSessionError{Status: http.StatusInternalServerError, Message: "internal error"}
		}
		environmentID = env.ID

		// The real domain function, not a re-derived local boolean --
		// see CreateSession's own doc comment. Depends only on PathScope,
		// exactly like RequiresProvenanceTag's own doc comment says --
		// a mockConfig-only Environment never causes this to fire.
		if environment.RequiresProvenanceTag(environment.Environment{PathScope: pathScope}) {
			tag := scopedEnvironmentProvenanceTag
			provenanceTag = &tag
		}
	}

	// (§17.2): an explicit ChildSessionOptions.ProvenanceTag
	// OVERRIDES whatever was just computed from pathScope/mockConfig above
	// -- see ChildSessionOptions' own doc comment for why a
	// sentinel-auto-fix child session is never ALSO a scoped-Environment
	// session at the same time.
	if opts.ProvenanceTag != nil {
		provenanceTag = opts.ProvenanceTag
	}

	created, err := sessions.WithTx(tx).Create(ctx, sqlcgen.CreateSessionParams{
		Title: (*string)(req.Title),
		// §43.1: the source this create records -- opts.SpawnSource when
		// the caller decided it (POST /api/sessions, mcp for a bridged MCP
		// call), the request's own otherwise.
		SpawnSource:   source,
		CreatedBy:     createdBy,
		Repos:         reposJSON,
		EnvironmentID: environmentID,
		ProvenanceTag: provenanceTag,
		// §8.1 ("plan mode, web", §12.2 item 3): only meaningful when
		// req.PlanMode is true, but stored unconditionally either way --
		// mirrors modelId's own "always stored, only meaningful in
		// context" convention (a non-plan-mode session simply never reads
		// it back).
		BuildModelID: (*string)(req.BuildModelId),
		// (§29.8): build_effort mirrors build_model_id's own
		// shape/storage convention exactly, one field over.
		BuildEffort: opts.storedBuildEffort(req),
		// ParentSessionID/SpawnDepth (§17.2, migrations/000045):
		// zero values (pgtype.UUID{}, int32(0)) for every ordinary
		// session -- see ChildSessionOptions' own doc comment.
		ParentSessionID: opts.ParentSessionID,
		SpawnDepth:      opts.SpawnDepth,
		// EpistemicCheckEnabled ("builder epistemic pre-action
		// check", §20.4) mirrors BuildModelID's own "always stored,
		// nil/absent means no session-level override" convention exactly
		// -- consulted later by turn.ResolveEpistemicCheckEnabled
		// (createTurnLocked, turn.go), never re-derived here.
		EpistemicCheckEnabled: (*bool)(req.EpistemicCheckEnabled),
		// §43.8 (migrations/000150): the request's idempotency key and its
		// hash, both NULL when it carries none.
		CreateIdempotencyKey: validated.idempotencyKey,
		CreateRequestSha256:  validated.requestSHA256,
		// Technical plan §45.3: the runtime the request names, "" for
		// none; the store resolves it through the deployment's offer --
		// the default for none, never the default over a name -- and
		// refuses a name the offer does not have, before inserting.
		AgentRuntime: string(requestedRuntime(req)),
	})
	if err != nil {
		if isRuntimeResolveError(err) {
			return sqlcgen.Session{}, false, &CreateSessionError{Status: http.StatusUnprocessableEntity, Message: runtimeResolveMessage(requestedRuntime(req), err)}
		}
		if isCreateIdempotencyConflict(err) {
			// Expected under concurrency, not a defect: the caller reads
			// the winner back (CreateSessionError.IdempotencyConflict).
			logger.Info("httpapi: create session lost an idempotency-key race", "created_by", createdBy)
			return sqlcgen.Session{}, false, &CreateSessionError{Status: http.StatusConflict, Message: "idempotencyKey is being used by a concurrent request", IdempotencyConflict: true}
		}
		logger.Error("httpapi: create session failed", "error", err)
		return sqlcgen.Session{}, false, &CreateSessionError{Status: http.StatusInternalServerError, Message: "internal error"}
	}

	if err := recordAuditLog(ctx, auditLog.WithTx(tx), createdBy, "session.create", "session", created.ID.String(), map[string]any{
		"spawn_source": string(created.SpawnSource),
	}); err != nil {
		logger.Error("httpapi: record session.create audit log failed", "error", err)
		return sqlcgen.Session{}, false, &CreateSessionError{Status: http.StatusInternalServerError, Message: "internal error"}
	}

	hasPrompt = req.Prompt != nil
	if hasPrompt {
		// F6 (adversarial review): the SAME shared gate
		// createTurnLocked/dispatchNextAttempt/DecidePlanOnTx now all
		// route through (internal/domain/turn.MaybeInjectEpistemicPreamble)
		// -- created.EpistemicCheckEnabled is THIS SAME session's own
		// just-inserted override (created is this function's own INSERT
		// ... RETURNING * result, above), never re-derived or re-read, so
		// a caller opting in via req.EpistemicCheckEnabled on this exact
		// request sees it take effect on this exact first turn. req.PlanMode
		// excludes per §20.3 exactly like every other caller.
		// A review attempt's text is assembled around a slot, as
		// createTurnLocked assembles it (reviewattempt.Slot).
		attempt := opts.ReviewAttempt
		if opts.ReviewHeadSHA == nil {
			attempt = nil
		}
		firstTurnPrompt, slot := string(*req.Prompt), reviewattempt.NewSlot()
		if attempt != nil {
			firstTurnPrompt = string(slot)
		}
		firstTurnPrompt = turn.MaybeInjectEpistemicPreamble(epistemicCheckDefault, created.EpistemicCheckEnabled, req.PlanMode, firstTurnPrompt)
		// §12.2 item 3's own structured-plan-document instruction -- see
		// turn.go's own identical call site (CreateTurnCore) for the full
		// "mirrors the epistemic preamble, opposite condition, unconditional
		// on config" rationale; this is the OTHER of the two real places a
		// plan_mode=true turn's prompt is assembled (a brand-new session's
		// own first turn, here, vs. every subsequent turn including a
		// revise, there).
		firstTurnPrompt = plandomain.MaybeInjectStructureInstruction(req.PlanMode, firstTurnPrompt)
		envelope := slot.Envelope(firstTurnPrompt)
		if attempt != nil {
			firstTurnPrompt = envelope.Around(string(*req.Prompt))
		}
		// correlationID (§12.2 item 1's own session-rail gap, migrations/
		// 000121_turns_correlation_id.up.sql): this request's own id, when
		// the ingress that created it minted one.
		var correlationID *string
		if id, ok := platform.CorrelationIDFromContext(ctx); ok && id != "" {
			correlationID = &id
		}
		firstTurn, err := turns.WithTx(tx).CreateAndArmDispatch(ctx, sqlcgen.CreateTurnParams{
			SessionID:               created.ID,
			Status:                  sqlcgen.TurnStatusPending,
			Prompt:                  &firstTurnPrompt,
			ModelID:                 (*string)(req.ModelId),
			Effort:                  opts.storedEffort(req),
			PlanMode:                req.PlanMode,
			ReviewHeadSha:           opts.ReviewHeadSHA,
			ReviewDepth:             opts.ReviewDepth,
			ReviewDepthDecision:     opts.ReviewDepthDecision,
			ReviewKnowledgeMode:     opts.ReviewKnowledgeMode,
			ReviewKnowledgeDecision: opts.ReviewKnowledgeDecision,
			ReviewVerdictContext:    opts.ReviewVerdictContext,
			ReviewGivenFindings:     opts.ReviewGivenFindings,
			// IsReviewAttempt (finding A4): opts.ReviewHeadSHA != nil is a
			// safe stand-in for "genuine review attempt" ONLY here --
			// unlike CreateTurnOptions.IsReviewAttempt's own doc comment
			// (turn.go), which warns against exactly this inference for
			// CreateTurnCore's general case, ChildSessionOptions.
			// ReviewHeadSHA's own doc comment (above) states it is
			// non-nil for EXACTLY ONE caller: github/coalesce.go's WINNER
			// branch, a brand-new review session's own FIRST turn --
			// always a genuine attempt, never an ordinary follow-up (a
			// follow-up cannot reach the WINNER branch at all; it always
			// finds an existing github_pr_sessions claim row and takes the
			// REUSE branch instead).
			IsReviewAttempt: opts.ReviewHeadSHA != nil,
			// A pull request nothing was read of has no head: what opened
			// the session is then a question, not a review of the whole.
			ReviewMode:     nonEmptyColumn(string(turn.ReviewModeOf(opts.ReviewHeadSHA != nil, opts.ReviewAttempt != nil))),
			CorrelationID:  correlationID,
			RequestTrigger: opts.RequestTrigger,
			RequestedBy:    requestedByFor(opts.RequestTrigger, createdBy),
			RequestText:    opts.RequestText,
			// The session guard (technical plan §40.1) admits a session's
			// first turn when the session is created in this same
			// transaction: it has spent nothing, and no cap -- always
			// above zero -- can refuse it. This is the one place
			// sessionguard.AdmitNewSession is called
			// (TestAdmitNewSessionOnlyInCreateSessionOnTx).
		}, sessionguard.AdmitNewSession(created.ID.Bytes))
		if err != nil {
			logger.Error("httpapi: create turn failed", "error", err)
			return sqlcgen.Session{}, false, &CreateSessionError{Status: http.StatusInternalServerError, Message: "internal error"}
		}
		if attempt != nil {
			if err := attempt.Store(ctx, tx, sessions.RuntimeOffer(), created, firstTurn, envelope); err != nil {
				logger.Error("httpapi: store the review attempt's bundle failed", "error", err)
				return sqlcgen.Session{}, false, &CreateSessionError{Status: http.StatusInternalServerError, Message: "internal error"}
			}
		}
	}

	return created, hasPrompt, nil
}

// TriggerDispatch is the post-commit "fire-and-forget" dispatch trigger
// every CreateSessionOnTx caller runs, once (and only once) its own outer
// transaction has committed successfully AND hasPrompt was true (a turn
// was actually created) -- GetOrSpawn hydrates local actor state (fast,
// no external network call) and Send only enqueues into the actor's own
// mailbox -- the actual spawn/dispatch decision (including any real
// SandboxProvider.CreateSandbox network call) runs entirely on the
// actor's own background goroutine, not on the caller's own goroutine, so
// this never blocks the caller on how long that decision takes. Errors
// from either step are only warn-logged, never returned -- by the time
// this runs, the session/turn are already durably committed, so a
// dispatch-trigger failure here must not itself surface as a
// session-creation failure to any caller. That includes
// sessionactor.ErrActorUnavailable (this replica could not hydrate the
// actor within ActorHydrateTimeout): answering 503 would make a client
// retry and create a duplicate, and asking a webhook sender to redeliver
// would re-run work that is not idempotent -- so the response is
// unchanged and the warning carries reason=actor_unavailable. This trigger
// is the fast path, not the only one (technical plan §2, §3.3): the
// transaction that created the turn armed the session's dispatch timer due
// at once (postgres.TurnStore.CreateAndArmDispatch), so when this fails --
// actor_unavailable, actor_elsewhere (with more than one replica, the
// answer on every replica but the one hosting the session), a Send to an
// actor that has stopped, or a replica that dies before it runs -- the
// timer pump delivers the same dispatch evaluation on whichever replica
// claims the timer, and again after each claim window.
func TriggerDispatch(ctx context.Context, registry *sessionactor.Registry, sessionID pgtype.UUID) {
	logger := platform.Logger(ctx)

	actor, spawnErr := registry.GetOrSpawn(ctx, sessionID)
	if spawnErr != nil {
		logger.Warn("httpapi: GetOrSpawn after session create failed",
			"reason", sessionactor.SpawnFailureReason(spawnErr), "error", spawnErr)
		return
	}
	if sendErr := actor.Send(ctx, sessionactor.EnsureDispatched{}); sendErr != nil {
		logger.Warn("httpapi: send EnsureDispatched after session create failed", "error", sendErr)
	}
}

// CreateSessionCore is the pool-based wrapper CreateSession (the HTTP
// handler above) and any other caller with no already-open transaction
// of its own use: it validates the request FIRST (validateCreateSession
// Request, below) -- a rejected repo/pathScope/mockConfig.contractsPath
// spec never reaches pool.Begin, let alone Postgres, restoring the same
// trust-boundary invariant this handler documented before the tx-support
// split (CreateSession's own doc comment above) -- then owns a SINGLE
// transaction start-to-finish (pool.Begin -> CreateSessionOnTx ->
// tx.Commit -> TriggerDispatch). Validating again inside CreateSessionOnTx
// is redundant on this path (harmless, in-memory only) but necessary for
// CreateSessionOnTx's OTHER callers -- see its own doc comment. With that
// pre-check in place, this is byte-for-byte the same validate -> insert ->
// commit sequencing this function performed before the tx-support split:
// a pure refactor for every existing caller, not a behavior change -- every
// existing CreateSession/CreateSessionCore test keeps passing unchanged.
//
// A caller that is ALREADY holding an open transaction of its own (e.g.
// one that took an atomic per-resource claim lock via SELECT ... FOR
// UPDATE before ever reaching this point) must NOT call CreateSessionCore
// -- doing so would open a SECOND, simultaneous connection out of the
// same pool while the first transaction's own connection is still held,
// risking connection-pool exhaustion/deadlock under real concurrent load.
// That caller should call CreateSessionOnTx directly, inline on its own
// already-open tx, and call TriggerDispatch itself once its own outer
// transaction has committed and hasPrompt is true.
//
// rolloutMode/repoSettings (§32) and prSessions (§31.4) are
// threaded straight through -- rolloutMode/repoSettings unchanged, all the
// way to CreateSessionOnTx below; prSessions instead feeds THIS function's
// own ResolveRepoEntitlement call, below, BEFORE pool.Begin -- see that
// function's own doc comment (repoentitlementgate.go) for why all three
// remain required, not optional, and why entitlement resolution
// specifically must happen here, this early.
//
// opts (§43.1) is CreateSessionOnTx's own options, passed straight through:
// POST /api/sessions sets SpawnSource there, which also labels the
// entitlement gate's refusals below. Every other caller passes none.
func CreateSessionCore(ctx context.Context, pool *pgxpool.Pool, sessions *postgres.SessionStore, turns *postgres.TurnStore, environments *postgres.EnvironmentStore, auditLog *postgres.AuditLogStore, registry *sessionactor.Registry, req restdtos.CreateSessionRequest, createdBy pgtype.UUID, epistemicCheckDefault bool, rolloutMode platform.RolloutMode, repoSettings *postgres.RepoSettingsStore, prSessions *postgres.GitHubPRSessionStore, opts ...ChildSessionOptions) (sqlcgen.Session, *CreateSessionError) {
	logger := platform.Logger(ctx)
	options := childSessionOptionsFrom(opts)

	// Validate BEFORE ever acquiring a pooled connection -- see
	// validateCreateSessionRequest's own doc comment. A request that
	// fails this check returns its 400/500 having opened zero Postgres
	// connections/transactions, matching this function's pre-tx-support-
	// split behavior exactly.
	if _, verr := validateCreateSessionRequest(req); verr != nil {
		return sqlcgen.Session{}, verr
	}

	// §27.5's own up-front half of the "fail-closed, twice" rule
	// (§27.5/§27.6, brief point A): refused HERE, before any Postgres
	// write, when this request asks for a docker/enforced-egress
	// requirement the CONFIGURED provider does not report supporting --
	// "the clearest possible UX" per §27.5's own wording. This is
	// deliberately a SEPARATE, independent check from the one
	// sessionactor.tryPlanSpawn runs again at dispatch time (dispatch.go's
	// own doc comment) -- disabling either one alone must not disable the
	// other; see checkSubstrateCapabilitiesUpFront's own doc comment for
	// why this is where it runs (registry is the one thing this function
	// has that validateCreateSessionRequest itself does not: a live
	// ports.SandboxProvider to actually consult).
	if verr := checkSubstrateCapabilitiesUpFront(ctx, registry, req); verr != nil {
		return sqlcgen.Session{}, verr
	}

	// Technical plan §45.3 (docs/DECISIONS.md): the runtime the
	// request names, or the deployment's default, resolved through the
	// offer the session store holds, then what the first turn needs of it
	// and the models it names -- refused HERE with 422, before any write
	// (checkRuntimeUpFront's own doc comment). Only this function's
	// callers (the API, MCP through it, Slack, Linear, the bot path) are
	// refused here: CreateSessionOnTx's other callers -- a review session,
	// a sentinel fix, an automation, a child -- never are, since their
	// turns meet the dispatch gate, the check's authority.
	efforts, verr := checkRuntimeUpFront(ctx, sessions.RuntimeOffer(), sessions.ModelFacts, req)
	if verr != nil {
		return sqlcgen.Session{}, verr
	}
	// The efforts the session stores, the runtime's names on a closed
	// catalogue; req itself is left as received, so its idempotency hash
	// is the request's.
	options.entryEfforts = &efforts

	// §31.4 (Defect-1 audit fix): resolved with NO transaction open --
	// see ResolveRepoEntitlement's own doc comment (repoentitlementgate.go)
	// for why this must run strictly BEFORE pool.Begin below, never inside
	// the transaction it opens. A denial returns here directly, often
	// without this function ever acquiring a pooled connection at all.
	entitlement, everr := resolveRepoEntitlement(ctx, prSessions, auditLog, createdBy, req, string(options.spawnSourceFor(req)))
	if everr != nil {
		return sqlcgen.Session{}, everr
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		logger.Error("httpapi: begin create-session tx failed", "error", err)
		return sqlcgen.Session{}, &CreateSessionError{Status: http.StatusInternalServerError, Message: "internal error"}
	}
	// Rollback is a safety net for every return path other than a
	// successful Commit below -- same pattern as internal/adapters/
	// inbound/auth's own createUserAndIdentity and app/sessionactor's
	// own transact.
	defer func() { _ = tx.Rollback(ctx) }()

	created, hasPrompt, cerr := CreateSessionOnTx(ctx, tx, sessions, turns, environments, auditLog, req, createdBy, epistemicCheckDefault, rolloutMode, repoSettings, entitlement, options)
	if cerr != nil {
		return sqlcgen.Session{}, cerr
	}

	if err := tx.Commit(ctx); err != nil {
		logger.Error("httpapi: commit create-session tx failed", "error", err)
		return sqlcgen.Session{}, &CreateSessionError{Status: http.StatusInternalServerError, Message: "internal error"}
	}

	if hasPrompt {
		TriggerDispatch(ctx, registry, created.ID)
	}

	return created, nil
}
