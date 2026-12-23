package sessionactor

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/app/autonomy"
	"github.com/narvidev/narvi/internal/app/credentialscope"
	"github.com/narvidev/narvi/internal/app/guardcount"
	"github.com/narvidev/narvi/internal/app/platformswitch"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/repoaccess"
	"github.com/narvidev/narvi/internal/app/requeststore"
	"github.com/narvidev/narvi/internal/app/reviewcontext"
	"github.com/narvidev/narvi/internal/app/turnguard"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
	"github.com/narvidev/narvi/internal/platform"
)

// meterName is this package's own OTel meter name (§14.3, "mocking +
// contract drift" -- the contract_drift_detected counter, below, is the
// first metric this package registers) -- mirrors app/reconciler's and
// app/imagebuild's own "narvi/<package>" convention exactly.
const meterName = "narvi/sessionactor"

// storeBundle bundles the store handles this package's Registry and every
// Actor it hydrates share -- built once in NewRegistry, then referenced
// (never rebuilt) everywhere else. Each store is pool-scoped by default;
// callers needing a transaction-scoped one call its WithTx method (see
// actor.go's transact and timerpump.go's claimDueTimers).
type storeBundle struct {
	session *postgres.SessionStore
	turn    *postgres.TurnStore
	sandbox *postgres.SandboxStore
	timer   *postgres.TimerStore
	event   *postgres.EventStore

	// identity and artifact are §9.3's ("e2e happy path") own additions
	// -- both used only by pushpr.go's createPRBestEffort: identity to
	// decrypt the session's own creator's GitHub OAuth access token,
	// artifact to record a successfully created PR as an artifact row (the
	// ONLY durable place a PR's URL is written -- see that file's own doc
	// comment for why this is what makes it visible to a client at all,
	// with no new wire contract needed).
	identity *postgres.IdentityStore
	artifact *postgres.ArtifactStore

	// user is §13.2's ("identities + full RBAC", §13.3) own addition --
	// pushpr.go's own createPRBestEffort uses it for the viewer guard
	// ("viewers never gain PR-reviewer attribution or git identity on
	// session artifacts"): a defense-in-depth check of the session
	// creator's CURRENT role, distinct from (and in addition to)
	// domain/authz.Authorize already refusing a viewer at session-creation
	// time (httpapi.CreateSession) -- this second check catches a role
	// downgraded to viewer AFTER a session was already created by a
	// non-viewer, which Authorize's own create-time check cannot.
	user *postgres.UserStore

	// imageBuild is §8.5's ("image builds") own addition -- used by
	// dispatch.go/imageresolve.go's resolveAndSetImage to look up an
	// already-built image by fingerprint, and to best-effort upsert a
	// pending tracking row on any miss (internal/app/imagebuild's own
	// background loop is this table's OTHER writer, via its own
	// independently-constructed *postgres.ImageBuildStore -- see
	// cmd/control-plane/main.go).
	imageBuild *postgres.ImageBuildStore

	// environment and contractDrift are §14.3's ("mocking + contract
	// drift") own additions, mirroring imageBuild's own addition for §8.5
	// exactly: environment is used by dispatch.go/contractdrift.go's
	// checkContractDrift to read a spawn/restore plan's own Environment
	// row (MockConfigured, ContractsPath) back by id; contractDrift reads/
	// best-effort-upserts the per-repo contract_drift_snapshots row that
	// same function compares against.
	environment   *postgres.EnvironmentStore
	contractDrift *postgres.ContractDriftStore

	// outbox, slackThreadSession, githubPRSession, and linearAgentSession
	// are §5.1's ("outbox delivery", §5.1) own additions: outbox is
	// where pushpr.go's own completeProcessingTurn writes exactly one
	// notification row per non-'web'-origin session's turn completion,
	// inside that SAME transaction (§5.1: "written in the same tx as the
	// state change"); the other three are the REVERSE (session_id ->
	// origin-channel-address) lookups that write needs to know WHERE to
	// route that notification -- each mirrors imageBuild/environment's own
	// identical "added by the Step that first needs it" precedent.
	outbox *postgres.OutboxStore
	// shadowLedgerStore is the CONCRETE store, held alongside the Actor's
	// shadowledger.Store handle, because the suppressed-push record must
	// join completeProcessingTurn's own transaction (§30.6 record-or-fail)
	// and only the concrete store exposes WithTx -- the same reason
	// outbox above is concrete rather than a port.
	shadowLedgerStore  *postgres.ShadowSCMWriteStore
	slackThreadSession *postgres.SlackThreadSessionStore
	githubPRSession    *postgres.GitHubPRSessionStore
	linearAgentSession *postgres.LinearAgentSessionStore

	// plan is §8.1's ("plan mode, web", §8.1/§12.2 item 3) own
	// addition: pushpr.go's own completeProcessingTurn calls
	// recordPlanIfNeeded (planrecord.go) right after persisting a turn's
	// terminal state, inside that SAME transaction, exactly mirroring
	// outbox's own precedent above.
	plan *postgres.PlanStore

	// auditLog is an audit-fix batch's own addition (completeness/
	// observability finding against planrecord.go): recordPlanIfNeeded now
	// writes a "plan.superseded" audit_log row, in the SAME transaction, for
	// every prior awaiting_approval plan a new plan-mode turn's completion
	// supersedes -- mirroring httpapi.DecidePlanOnTx's own identical
	// "audit_log written in the same tx as the change" precedent (§13.3) for
	// a real human/bot decision, now extended to this automatic,
	// system-triggered transition too.
	auditLog *postgres.AuditLogStore

	// sentinelFix/reviewFinding are §8.2's ("sentinels + suggestions",
	// §17) own additions -- pushpr.go's own createSentinelFixPRBestEffort
	// reads sentinelFix (by this Actor's own session id, the FIX session)
	// to learn the origin PR's own head branch/number, then writes both
	// stores back once the fix PR actually opens.
	sentinelFix   *postgres.SentinelFixStore
	reviewFinding *postgres.ReviewFindingStore

	// handoffSentinelRuns is §14.4's ("handoff-readiness sentinel",
	// §14.4) own addition -- pushpr.go's own createPRBestEffort (via
	// handoffsentinel.go's runHandoffSentinelBestEffort) claims a row here,
	// in the SAME transaction as its own outbox enqueue, exactly mirroring
	// sentinelFix's own claim-before-outbox-enqueue precedent above.
	handoffSentinelRuns *postgres.HandoffSentinelStore

	// workflow is §25.6's ("workflow execution engine", §25.6) own
	// addition: every one of the six writes that ends a turn hands the end
	// to internal/app/workflowengine with this store (WithTx'd onto its own
	// already-open transact) -- pushpr.go's completeProcessingTurn,
	// timerfired.go's handleTurnDeadlineTimer and stop.go's
	// cancelStoppedTurns through OnTurnCompleted; dispatch.go's
	// failDispatchedTurn through OnTurnCompleted or, for a policy refusal,
	// OnTurnRefused; and dispatch.go's endTurnsOnSpawnRefusal and
	// dispatchrefusal.go's refuseAtDispatch through OnTurnRefused. See
	// that package's own doc.go for why every ending matters, and
	// turnstatus.go for the list of those writes.
	workflow *postgres.WorkflowStore

	// repoSettings is §4.1's ("RWX provider + previews", §4.1.2 point
	// 1) own addition -- pushpr.go's own enqueuePreviewBestEffort (called
	// from createPRBestEffort, the ONE enqueue point) reads it, per
	// pushed repo, to decide whether that repo's RWX preview setting
	// ({dispatchKey, endpointTemplate, orgSlug}) is present -- a plain,
	// pool-scoped read (never WithTx: a config lookup gating a LATER
	// fresh transact, not itself part of any state-writing transaction),
	// mirroring how createPRBestEffort already reads sessionRow via a
	// plain a.stores.session.Get before ever opening one.
	repoSettings *postgres.RepoSettingsStore

	// reviewVerdict is §24's ("review: automatic re-review on new
	// commits", §24.3) own addition -- handleReviewRetriggerDebounceTimer
	// (reviewretrigger.go) reads GetLatest to compare this PR's own
	// latest posted verdict head_sha against pending_retrigger_head_sha,
	// the same GetLatestReviewVerdict/DISTINCT-ON-per-PR reduction §21.1
	// already defines and every other caller of "the latest verdict for
	// this PR" (the auto-approval eligibility engine, the decision inbox)
	// already reuses -- never a second, independently-derived reduction.
	reviewVerdict *postgres.ReviewVerdictStore

	// falsePositivePattern is a rereview fix (finding 1) own
	// addition: handleReviewRetriggerDebounceTimer's own phase 2
	// (composeAutoRetriggerPrompt, reviewretrigger.go) calls
	// reviewcontext.FetchFalsePositivePatterns with this store, exactly
	// like httpapi.RetriggerReview's own manual-button lane and
	// internal/adapters/inbound/github/handler.go's own mention/label
	// lane already do -- before this fix, the automatic lane was the
	// ONLY review-turn producer in this codebase that never prepended
	// §22.3's own learned false-positive advisory block.
	falsePositivePattern *postgres.FalsePositivePatternStore

	// providerCredential is a B2 fix (adversarial review of §26.4)
	// own addition: sessionconfig.go's own counterReviewResolution
	// (called from reviewCounterReviewer) reads it to learn, for each
	// provider, the kind of the credential this SESSION resolves to,
	// before ever pinning the counter-reviewer sub-task to one its runtime
	// runs with that credential -- "prefer no pin over guessing when the
	// opposing provider is not known-credentialed" (technical plan §45.2:
	// the winner httpapi.ProviderCredentialsDelivery picks, through
	// credentialscope.Scope.Providers; this package never decrypts
	// anything). The dispatch gate reads it too (credentialgate.go). It is
	// the one read either makes of provider_credentials, bound to the
	// round's transaction: postgres.ProviderCredentialStore's, which a test
	// replaces with a read that fails.
	providerCredential func(tx pgx.Tx) credentialscope.CandidateLister

	// falseFailure is §12.2 item 6's own platform-wide-analytics-rollup
	// addition -- pushpr.go's own
	// recordFalseFailureIfApplicable inserts one row here, in the SAME
	// transaction as the rest of that call, the durable sibling of the
	// turn_false_failure_total OTel counter it already incremented (see
	// that function's own doc comment for the full "why").
	falseFailure *postgres.FalseFailureStore

	// owedReviewRequest is technical plan §24.9's owed human review
	// requests (migrations/000160): reviewcontextcheck.go's oweReviewRequest
	// inserts a person's moved request, owedreviewrequest.go's consumer
	// re-runs or drops it, and a person's stop drops the ones it predates.
	owedReviewRequest *postgres.OwedReviewRequestStore

	// sessionGuard is the session guard (internal/app/turnguard, technical
	// plan §40.1): every turn this package inserts -- the automatic
	// re-review, an owed review request's re-run, the workflow engine's
	// advance -- is admitted by it first, and planDispatch asks it again
	// before a queued turn is dispatched (sessionguard.go). Bound to each
	// transaction with the actor's own event appender, so a warning it
	// records is broadcast on commit like every other event.
	sessionGuard *turnguard.Guard

	// addedModel and addedModelProbe are the models added in Settings and
	// their probes (technical plan §45.3): read by a probe session's
	// dispatch gate and prompt (probegate.go).
	addedModel      *postgres.AddedModelStore
	addedModelProbe *postgres.AddedModelProbeStore

	// platformSettings and sessionRouting are the model router's
	// (technical plan §50, modelrouter.go): the trigger and the active
	// version, read in each deciding transaction, and what the router
	// decided for the session.
	platformSettings *postgres.PlatformSettingsStore
	sessionRouting   *postgres.SessionRoutingStore
}

// providerCredentialLister is storeBundle.providerCredential over store:
// its read, bound to the transaction it is given.
func providerCredentialLister(store *postgres.ProviderCredentialStore) func(tx pgx.Tx) credentialscope.CandidateLister {
	return func(tx pgx.Tx) credentialscope.CandidateLister { return store.WithTx(tx) }
}

func newStoreBundle(pool *pgxpool.Pool, platformShadow bool) storeBundle {
	return storeBundle{
		session:              postgres.NewSessionStore(pool),
		turn:                 postgres.NewTurnStore(pool),
		sandbox:              postgres.NewSandboxStore(pool),
		timer:                postgres.NewTimerStore(pool),
		event:                postgres.NewEventStore(pool),
		identity:             postgres.NewIdentityStore(pool),
		artifact:             postgres.NewArtifactStore(pool),
		user:                 postgres.NewUserStore(pool),
		imageBuild:           postgres.NewImageBuildStore(pool),
		environment:          postgres.NewEnvironmentStore(pool),
		contractDrift:        postgres.NewContractDriftStore(pool),
		outbox:               postgres.NewOutboxStore(pool, platformShadow),
		shadowLedgerStore:    postgres.NewShadowSCMWriteStore(pool),
		slackThreadSession:   postgres.NewSlackThreadSessionStore(pool),
		githubPRSession:      postgres.NewGitHubPRSessionStore(pool),
		linearAgentSession:   postgres.NewLinearAgentSessionStore(pool),
		plan:                 postgres.NewPlanStore(pool),
		auditLog:             postgres.NewAuditLogStore(pool),
		sentinelFix:          postgres.NewSentinelFixStore(pool),
		reviewFinding:        postgres.NewReviewFindingStore(pool),
		handoffSentinelRuns:  postgres.NewHandoffSentinelStore(pool),
		workflow:             postgres.NewWorkflowStore(pool),
		repoSettings:         postgres.NewRepoSettingsStore(pool),
		reviewVerdict:        postgres.NewReviewVerdictStore(pool),
		falsePositivePattern: postgres.NewFalsePositivePatternStore(pool),
		providerCredential:   providerCredentialLister(postgres.NewProviderCredentialStore(pool)),
		falseFailure:         postgres.NewFalseFailureStore(pool),
		owedReviewRequest:    postgres.NewOwedReviewRequestStore(pool),
		sessionGuard:         turnguard.New(pool, nil, platformShadow),
		addedModel:           postgres.NewAddedModelStore(pool),
		addedModelProbe:      postgres.NewAddedModelProbeStore(pool),
		platformSettings:     postgres.NewPlatformSettingsStore(pool),
		sessionRouting:       postgres.NewSessionRoutingStore(pool),
	}
}

// Registry is the process-wide supervisor of session actors (§2's "one
// goroutine + mailbox per active session", scoped to THIS process --
// other pods run their own independent Registry against the same
// Postgres). At most one live *Actor per session id exists in this
// process's actors map at any time; within a process that rests on
// GetOrSpawn's singleflight plus the lock holder's held set (lockholder.go),
// ACROSS processes on the Postgres advisory lock (hydrateAndAcquire,
// hydrate.go). Every actor's lock lives on the replica's one lock
// connection, never on a pool connection: the pool serves queries only,
// however many sessions the replica hosts (§5.1).
type Registry struct {
	// mu guards actors. Lock order, where both are ever wanted: mu, then
	// the lock holder's own mutexes -- though no path nests them today: the
	// insert-time generation check reads the holder's atomic generation,
	// and onLockLost is called with the holder's mutexes released (the
	// re-dial that follows a loss starts only once onLockLost returns).
	mu     sync.Mutex
	actors map[pgtype.UUID]*Actor

	// locks holds every actor's advisory lock on one dedicated connection
	// (lockholder.go); spawns deduplicates concurrent GetOrSpawn calls for
	// the same session, keyed by its id -- required, not an optimization:
	// advisory locks are re-entrant per backend, so two goroutines of this
	// process would otherwise both "win" the same lock on the shared
	// connection.
	locks  *lockHolder
	spawns singleflight.Group

	pool     *pgxpool.Pool
	timeouts platform.Timeouts
	stores   storeBundle

	// broadcaster is threaded through to every Actor this Registry
	// hydrates (§6.2's "→ broadcast stream", made real via
	// internal/adapters/inbound/wshub's *Hub -- see
	// internal/app/ports.EventBroadcaster's own doc comment for the full
	// rationale). May be nil (some tests construct a Registry without
	// one) -- Actor.broadcastPending already guards against that.
	broadcaster ports.EventBroadcaster

	// commander, provider, and publicBaseURL are §9.3's ("e2e happy
	// path") own additions, threaded through to every Actor this Registry
	// hydrates exactly the same way broadcaster already is -- see Actor's
	// own field doc comments (actor.go) for what each is used for. All
	// three may be nil/empty (some tests, e.g. the resilience test in
	// design decision 12, never exercise the spawn/dispatch path at all).
	commander     ports.SandboxCommander
	provider      ports.SandboxProvider
	publicBaseURL string

	// sourceControl and tokenEncryptionKey are §9.3's ("e2e happy
	// path") own remaining additions, threaded through to every Actor this
	// Registry hydrates exactly the same way commander/provider already
	// are: sourceControl is the ports.SourceControl every Actor's
	// createPRBestEffort (pushpr.go) calls CreatePR on once a push_complete
	// event arrives; tokenEncryptionKey decrypts the session creator's own
	// stored identities.access_token_encrypted (§13.1) to obtain the
	// plaintext OAuth token CreatePR needs (§8.11: the PR is created with
	// the session creator's OAuth token). Both may be nil/empty (tests that
	// never exercise the push/PR path).
	sourceControl      ports.SourceControl
	tokenEncryptionKey []byte

	// imageRuntimeIdentity is §8.5's ("image builds") own remaining
	// addition, threaded through to every Actor this Registry hydrates
	// exactly like sourceControl/tokenEncryptionKey already are: the
	// RuntimeVersion input to domain/imagebuild.Fingerprint (dispatch.go/
	// imageresolve.go's own resolveAndSetImage), sourced from
	// platform.Config.ImageRuntimeIdentity. May be empty (tests that
	// never exercise the image-resolution path) -- an empty identity
	// still fingerprints deterministically, it just means every
	// session's own fingerprint shares that one (test-only) value.
	imageRuntimeIdentity string

	// sandboxBaseImage is RegistryOptions.SandboxBaseImage, threaded
	// through to every Actor this Registry hydrates.
	sandboxBaseImage string

	// githubOutbound is §8.2's ("sentinels + suggestions", §17.2) own
	// addition, threaded through to every Actor this Registry hydrates
	// exactly like the fields above: pushpr.go's own
	// createSentinelFixPRBestEffort uses this SAME static bot credential
	// (platform.Config.GitHubOutbound, §12.5's GitHub outbound axis -- the
	// identical one internal/adapters/outbound/githubapi.BotNotifier/
	// VerdictNotifier already authenticate with) to open the fix PR, since a sentinel-auto-fix
	// child session has NO human creator of its own to decrypt an OAuth
	// token FOR (sessionRow.CreatedBy is invalid/NULL, SpawnChildSession's
	// own doc comment) -- the fix PR is a system-initiated action,
	// bot-attributed by design, mirroring §17.4's own "system-initiated,
	// not a delegated human one" framing for the eventual merge. Nil when
	// GitHub outbound is off (and in tests that never exercise the
	// sentinel-fix PR path): every reader treats nil as its degraded path
	// and makes no call.
	githubOutbound *platform.GitHubOutboundConfig
	// githubOutboundSwitch reads GitHub outbound's runtime off (technical
	// plan §40.2's amendment) for every Actor this Registry hydrates: each
	// use of githubOutbound reads it first, and takes its nil path while
	// it is off. Nil reads githubOutbound as configured (tests only).
	githubOutboundSwitch platformswitch.GitHubOutboundSwitch

	// reviewModelDeep is §26.3's own addition (§26.3) -- see
	// RegistryOptions.ReviewModelDeep's own doc comment.
	reviewModelDeep string

	// reviewSizeExclusions -- see RegistryOptions.ReviewSizeExclusions'
	// own doc comment.
	reviewSizeExclusions []string

	// runtimeOffer and openCodeRuntimeVersion -- see
	// RegistryOptions.RuntimeOffer's and OpenCodeRuntimeVersion's own doc
	// comments.
	runtimeOffer           agentruntime.Offer
	openCodeRuntimeVersion string

	// traceKeyer -- see RegistryOptions.TraceKeyer's own doc comment.
	traceKeyer *decisiontrace.Keyer

	// requestStore -- see RegistryOptions.RequestStore's own doc comment.
	requestStore *requeststore.Service

	// diffFetcher is §14.4's ("handoff-readiness sentinel", §14.4) own
	// addition, threaded through to every Actor this Registry hydrates
	// exactly like the fields above: handoffsentinel.go's own
	// runHandoffSentinelBestEffort uses it to fetch a just-created PR's own
	// diff (GetPullRequestDiff) to scan for backend-adjacent TODO/FIXME
	// markers. A narrow, locally-defined interface (PRDiffFetcher,
	// handoffsentinel.go) -- NOT ports.SourceControl -- mirrors internal/
	// app/reviewcontext.Fetcher's own identical, deliberate choice for the
	// SAME underlying capability: diff-fetching is a GitHub-specific
	// capability with no GitLab (ports.SourceControl's own still-stubbed
	// second implementation) equivalent designed anywhere in this plan, so
	// it does not belong on that port (see reviewcontext's own doc comment
	// for the full precedent this mirrors). May be nil (tests that never
	// exercise the handoff-sentinel path) -- runHandoffSentinelBestEffort
	// treats a nil diffFetcher as "no diff available", degrading to a
	// TODO-scan of nothing, never a panic.
	diffFetcher PRDiffFetcher

	// reviewDiffFetcher is §24's ("review: automatic re-review on new
	// commits", §24.3) own addition, threaded through to every Actor this
	// Registry hydrates exactly like diffFetcher above -- a DIFFERENT,
	// wider interface than PRDiffFetcher (reviewcontext.Fetcher's own
	// GetPullRequest+GetCompareDiff pair, not GetPullRequestDiff alone),
	// since handleReviewRetriggerDebounceTimer needs the SAME "diff
	// providably anchored to a live-fetched head sha" guarantee every
	// OTHER review-trigger path already gets via internal/app/
	// reviewcontext.Fetch -- see that
	// package's own doc comment. *githubapi.Adapter (the SAME instance
	// diffFetcher/sourceControl above already wire) satisfies this
	// directly, with no adapter-side change. May be nil (tests that never
	// exercise the automatic-re-review path) --
	// handleReviewRetriggerDebounceTimer treats a nil reviewDiffFetcher as
	// "no diff fetcher configured", logging and declining to enqueue a
	// turn it could not honestly anchor to a real head sha, never a
	// panic.
	reviewDiffFetcher reviewcontext.Fetcher

	// reviewLiveReader is technical plan §24.9's addition, threaded through
	// to every Actor this Registry hydrates exactly like reviewDiffFetcher
	// above: a review attempt the automatic re-review asked for, dispatched
	// after waiting behind another turn, reads its pull request's live
	// head, base and ancestor chain through it (GetOpenPR, then
	// reviewfreshness.ReadLive's two calls) to compare with the context it
	// recorded (reviewcontextcheck.go). The SAME source-control instance
	// every other freshness read goes through -- ports.SourceControl
	// satisfies ReviewLiveReader directly. May be nil (tests that never
	// exercise the check): the check then cannot be made, and the attempt
	// starts with its context unconfirmed, as before the check existed.
	reviewLiveReader ReviewLiveReader

	// reviewRequestAuthorizer is technical plan §24.9's addition, threaded
	// through to every Actor this Registry hydrates like reviewLiveReader
	// above: before it re-runs a person's review request whose pull request
	// moved while it waited, the owed_review_request timer's consumer
	// (owedreviewrequest.go) asks it whether that person may still have it
	// run -- the actor cannot import the HTTP layer that checked it when the
	// request was made. May be nil (tests that never exercise the path): no
	// answer can then be had, and the request is dropped as unauthorized,
	// never re-run unchecked.
	reviewRequestAuthorizer ports.ReviewRequestAuthorizer

	// knowledgeRanker (§31.6/§34.7) orders whatever the automatic
	// re-review lane's own arch-decisions gate admits (a.stores.
	// reviewVerdict, which already satisfies reviewcontext.
	// ArchDecisionsFetcher directly -- no separate field needed for the
	// fetcher half) -- threaded through to every Actor this Registry
	// hydrates exactly like reviewDiffFetcher above. Nil is a valid,
	// common value (RegistryOptions.KnowledgeRanker's own doc comment):
	// reviewcontext.FetchPriorArchDecisions degrades a nil ranker to
	// knowledge.RecencyRanker{}, never a panic.
	knowledgeRanker ports.KnowledgeRanker

	// githubBotHandle is §24's own further addition -- the SAME
	// configured bot/app username internal/adapters/inbound/github's own
	// mention-pattern compiler already matches comment bodies against
	// (platform.Config.GitHubBotHandle) --
	// handleReviewRetriggerDebounceTimer's own budget-exhausted notice
	// (§24.6) embeds reviewpost.RerunGuidance(botHandle), the SAME
	// server-side, deterministic re-run phrasing every OTHER posted
	// verdict already carries (§5.2), which needs this handle to render
	// an "@botHandle review" mention. May be empty (GitHub ingress off,
	// §12.5, or a test that never exercises the budget-exhausted notice
	// path) -- RerunGuidance("") then points at the web Re-run review
	// button alone, with no mention and no label.
	githubBotHandle string

	// contractDriftDetected is §14.3's ("mocking + contract drift", §14.3)
	// own OTel counter, constructed exactly once here (NewRegistry), then
	// threaded through to every Actor this Registry hydrates -- mirroring
	// how every other Actor-shared field above is threaded, and mirroring
	// app/reconciler.NewReconciler's/app/imagebuild.NewBuilder's own
	// "construct the counter once, at construction time" precedent for the
	// counter itself. Incremented by dispatch.go/contractdrift.go's own
	// checkContractDrift whenever contractdrift.HasDrifted reports true for
	// a mock-configured Environment's repo.
	contractDriftDetected metric.Int64Counter

	// opsMetrics is §5.3's ("ops: dashboards, alerts, runbooks", §5.3)
	// own bundle of five OTel instruments (opsmetrics.go), constructed
	// exactly once here from the SAME meter as contractDriftDetected
	// above, then threaded through to every Actor this Registry hydrates
	// -- mirroring contractDriftDetected's own threading exactly.
	opsMetrics opsMetrics

	// repoAccess is the process-wide reader of "what may this person's
	// own GitHub account do on this repository" (internal/app/repoaccess),
	// with its per (user, repository) cache and its circuit breaker,
	// threaded through to every Actor this Registry hydrates for
	// resolveAndSetImage's own repo-access gate (imageresolve.go). It is
	// RegistryOptions.RepoAccess when given -- production passes the one
	// reader session creation asks too, so both share one cache, and only
	// this gate's questions move its breaker -- and
	// otherwise a reader of this Registry's own sourceControl.
	repoAccess *repoaccess.Reader

	// epistemicCheckDefault (F6, adversarial review) is
	// platform.Config.EpistemicCheckDefault, threaded through to every
	// Actor this Registry hydrates exactly like the fields above --
	// workflowengine.Deps.EpistemicCheckDefault (each Actor's own three
	// OnTurnCompleted call sites: pushpr.go, dispatch.go, timerfired.go)
	// is this value's one consumer, needed so a machine-triggered
	// workflow-advance turn (ApplyStepOutcome's own NextAdvance case,
	// internal/app/workflowengine/advance.go) resolves the epistemic-check
	// gate identically to every other build-turn-creating call site in
	// this codebase.
	epistemicCheckDefault bool

	// rolloutMode (§10 Phase 6, §32) is RegistryOptions.
	// RolloutMode's own resolved value (see that field's own doc comment
	// for why this is an OPTIONS field, not a required NewRegistry
	// parameter, unlike epistemicCheckDefault immediately above), threaded
	// through to every Actor this Registry hydrates. dispatch.go's own
	// refuseIfRolloutUnenrolled (beside refuseIfSubstrateUnsupported) is
	// this value's one consumer: the dispatch-time HALF of §32's own
	// "fail-closed, twice" pair, re-checked fresh on every Spawn/Restore/
	// Resume attempt against the SAME *postgres.RepoSettingsStore already
	// available on every Actor via stores.repoSettings (storeBundle,
	// above) -- no new store parameter needed on NewRegistry, only this
	// one mode value.
	rolloutMode platform.RolloutMode

	// autonomy is the autonomy freeze (§40.2), built once here from pool
	// and threaded through to every Actor this Registry hydrates: the
	// automatic re-review (reviewretrigger.go) reads it before it inserts
	// a turn. No NewRegistry caller can omit it.
	autonomy *autonomy.Gate

	// group tracks every actor's mailbox-loop goroutine, so evicted/
	// crashed actors are cleanly reaped and Shutdown can wait on all of
	// them. Deliberately the zero value, NOT errgroup.WithContext(...) --
	// see doc.go's Concurrency section: a shared cancel-on-first-error
	// context would let one session's failure tear down every OTHER
	// session's actor sharing this process, which is exactly what
	// single-session ownership must not allow.
	group errgroup.Group

	// routerRater is the control plane's model port the model router's
	// rating calls go through (technical plan §50.4,
	// RegistryOptions.ModelRouterRater); nil means no call is made and a
	// routed session is decided as a failed rating. routerTasks tracks
	// those calls (modelrouter.go's startRating), each bounded by the
	// port client's own timeout and cut by the lifecycle context; Shutdown
	// waits for them.
	routerRater ports.LLM
	routerTasks errgroup.Group

	// lifecycleCtx is the parent context every actor's run loop derives
	// its own cancellation from -- intentionally the PROCESS's lifetime
	// (supplied once at construction), never any individual caller's
	// request-scoped context: an actor spawned to satisfy one inbound
	// request or one timer-pump delivery must keep running long after
	// that request's own context is done. Storing a context in a struct
	// field is unusual, but this is the recognized exception -- a
	// long-lived component's own lifetime signal, not a request-scoped
	// value threaded through call arguments.
	lifecycleCtx context.Context
	cancel       context.CancelFunc
}

// NewRegistry builds a Registry backed by pool. ctx represents the
// process's own lifetime; Shutdown cancels the context every spawned
// actor's run loop derives from. broadcaster is threaded through to every
// Actor this Registry hydrates (§6.2's "→ broadcast stream") -- may be
// nil, in which case every Actor simply never broadcasts (see
// Actor.broadcastPending).
//
// commander/provider/publicBaseURL are §9.3's ("e2e happy path") own
// additions (design decisions 3/4/6): commander is the
// ports.SandboxCommander every Actor's handleEnsureDispatched uses to push
// a dispatched turn's prompt to a live sandbox connection; provider is the
// ports.SandboxProvider every Actor's handleEnsureDispatched calls
// CreateSandbox on; publicBaseURL is this control plane's own externally-
// reachable http(s):// base URL, used to derive SessionConfig.
// ControlPlaneWsUrl for a freshly spawned sandbox. sourceControl and
// tokenEncryptionKey are this SAME Step's remaining additions (design
// decision 9): sourceControl is the ports.SourceControl every Actor's
// createPRBestEffort (pushpr.go) calls CreatePR on; tokenEncryptionKey
// decrypts the session creator's own stored GitHub OAuth access token for
// that same call. imageRuntimeIdentity is §8.5's ("image builds") own
// addition: the RuntimeVersion input to every Actor's own image-fingerprint
// computation (dispatch.go/imageresolve.go). diffFetcher is §14.4's
// ("handoff-readiness sentinel", §14.4) own addition: the narrow
// PRDiffFetcher (handoffsentinel.go) createPRBestEffort's own handoff-
// sentinel hook uses to fetch a just-created PR's diff. All seven may be
// nil/empty -- callers that never exercise the spawn/dispatch/push/PR/
// image-resolution/handoff-sentinel path (e.g. the resilience test,
// design decision 12) can safely omit them.
//
// §14.3 ("mocking + contract drift") adds the contract_drift_detected
// OTel counter's construction here -- exactly once per Registry, mirroring
// app/reconciler.NewReconciler's/app/imagebuild.NewBuilder's own identical
// precedent (see each of their own doc comments) -- which is why NewRegistry
// now returns an error: construction can fail exactly the same way theirs
// can (an invalid/misconfigured MeterProvider), and that failure is
// propagated up through whatever already handles Reconciler/Builder
// construction errors today (cmd/control-plane/main.go).
//
// opts is a trailing variadic of RegistryOptions (§8.2's own
// bot token started this "one small options struct, not more
// positional parameters" pattern as a bare `...string`; §24 widens it
// into a real struct since it needs to add two further optional fields
// of DIFFERENT types) -- every real caller passes at most one; only the
// first is read. This means adding a new optional field here NEVER
// requires touching NewRegistry's ~40 existing call sites across this
// codebase's test suite, which simply omit opts entirely.
func NewRegistry(
	ctx context.Context,
	pool *pgxpool.Pool,
	timeouts platform.Timeouts,
	broadcaster ports.EventBroadcaster,
	commander ports.SandboxCommander,
	provider ports.SandboxProvider,
	publicBaseURL string,
	sourceControl ports.SourceControl,
	tokenEncryptionKey []byte,
	imageRuntimeIdentity string,
	diffFetcher PRDiffFetcher,
	epistemicCheckDefault bool,
	opts ...RegistryOptions,
) (*Registry, error) {
	meter := otel.Meter(meterName)

	contractDriftDetected, err := meter.Int64Counter(
		"contract_drift_detected",
		metric.WithDescription("Number of times a mock-configured Environment's repo was found to have drifted from its own declared contracts/api spec (§14.3)."),
		metric.WithUnit("{repo}"),
	)
	if err != nil {
		return nil, fmt.Errorf("sessionactor: construct contract_drift_detected counter: %w", err)
	}

	// §5.3 ("ops: dashboards, alerts, runbooks", §5.3): the five
	// remaining instruments §5.3's own metric list names but nothing
	// before this Step ever registered -- see opsmetrics.go's own top
	// comment for the full gap analysis. Built from the SAME meter as
	// contractDriftDetected above, not a second otel.Meter(meterName) call.
	opsMetrics, err := newOpsMetrics(meter)
	if err != nil {
		return nil, err
	}

	gate, err := autonomy.NewGate(pool)
	if err != nil {
		return nil, fmt.Errorf("sessionactor: %w", err)
	}

	var opt RegistryOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	repoAccess := opt.RepoAccess
	if repoAccess == nil {
		repoAccess = repoaccess.New(sourceControl, timeouts, nil)
	}

	lifecycleCtx, cancel := context.WithCancel(ctx)
	r := &Registry{
		actors:                  make(map[pgtype.UUID]*Actor),
		pool:                    pool,
		timeouts:                timeouts,
		stores:                  newStoreBundle(pool, opt.PlatformShadow),
		broadcaster:             broadcaster,
		commander:               commander,
		provider:                provider,
		publicBaseURL:           publicBaseURL,
		sourceControl:           sourceControl,
		tokenEncryptionKey:      tokenEncryptionKey,
		imageRuntimeIdentity:    imageRuntimeIdentity,
		sandboxBaseImage:        opt.SandboxBaseImage,
		diffFetcher:             diffFetcher,
		reviewDiffFetcher:       opt.ReviewDiffFetcher,
		reviewLiveReader:        opt.ReviewLiveReader,
		reviewRequestAuthorizer: opt.ReviewRequestAuthorizer,
		knowledgeRanker:         opt.KnowledgeRanker,
		githubBotHandle:         opt.GitHubBotHandle,
		githubOutbound:          opt.GitHubOutbound,
		githubOutboundSwitch:    opt.Switches,
		reviewModelDeep:         opt.ReviewModelDeep,
		reviewSizeExclusions:    opt.ReviewSizeExclusions,
		runtimeOffer:            opt.RuntimeOffer,
		openCodeRuntimeVersion:  opt.OpenCodeRuntimeVersion,
		traceKeyer:              opt.TraceKeyer,
		requestStore:            opt.RequestStore,
		rolloutMode:             opt.RolloutMode,
		contractDriftDetected:   contractDriftDetected,
		opsMetrics:              opsMetrics,
		repoAccess:              repoAccess,
		epistemicCheckDefault:   epistemicCheckDefault,
		autonomy:                gate,
		routerRater:             opt.ModelRouterRater,
		lifecycleCtx:            lifecycleCtx,
		cancel:                  cancel,
	}
	// The actors' session guard compares a session's no-progress window
	// against the deployment's budget (technical plan §40.3's amendment),
	// and counts its bounds (§33.6), as the control plane's own guard does.
	r.stores.sessionGuard.WithNoProgressBudget(timeouts.NoProgressBudget()).WithGuardCount(opt.GuardCount)
	r.locks = newLockHolder(lifecycleCtx, pool, timeouts, r.onLockLost)
	return r, nil
}

// RegistryOptions bundles NewRegistry's own less-frequently-set,
// nil/empty-safe additions -- see NewRegistry's own doc comment for why
// this is a trailing variadic struct rather than more required
// positional parameters.
type RegistryOptions struct {
	// ModelRouterRater is the control plane's model port the model
	// router's rating calls go through (technical plan §50.4), its client
	// bounded by Timeouts.ModelRouterRatingTimeout. Nil makes no call: a
	// routed session is then decided as a failed rating, and nothing a
	// session runs changes either way.
	ModelRouterRater ports.LLM

	// GitHubOutbound is §8.2's ("sentinels + suggestions", §17.2) own
	// addition: §12.5's GitHub outbound axis (platform.Config.
	// GitHubOutbound), whose bot credential pushpr.go's own
	// createSentinelFixPRBestEffort uses to open a sentinel-auto-fix child
	// session's own fix PR, and reviewretrigger.go's automatic re-review
	// uses to read the pull request. May be nil -- GitHub outbound off, or
	// a test that never exercises either path -- and nil makes both skip
	// their GitHub call entirely.
	GitHubOutbound *platform.GitHubOutboundConfig
	// Switches reads GitHub outbound's runtime off (technical plan §40.2's
	// amendment): each of the actor's uses of GitHubOutbound reads it per
	// use, and takes its nil path while it is off. *platformswitch.Reader
	// in production; nil reads GitHubOutbound as configured (tests only).
	Switches platformswitch.GitHubOutboundSwitch
	// GitHubBotHandle is §24's own addition -- see Registry.
	// githubBotHandle's own doc comment.
	GitHubBotHandle string
	// ReviewDiffFetcher is §24's own addition -- see Registry.
	// reviewDiffFetcher's own doc comment.
	ReviewDiffFetcher reviewcontext.Fetcher
	// ReviewLiveReader is technical plan §24.9's addition -- see Registry.
	// reviewLiveReader's own doc comment.
	ReviewLiveReader ReviewLiveReader
	// ReviewRequestAuthorizer is technical plan §24.9's addition -- see
	// Registry.reviewRequestAuthorizer's own doc comment.
	ReviewRequestAuthorizer ports.ReviewRequestAuthorizer
	// KnowledgeRanker (§31.6/§34.7) is Registry.knowledgeRanker's own
	// doc comment -- knowledge.RecencyRanker{} (the public product's own
	// default, controlplane.selectKnowledgeRanker's return value with no
	// module composed) when nil.
	KnowledgeRanker ports.KnowledgeRanker
	// ReviewModelDeep is §26.3's own addition (§26.3): platform.Config.
	// ReviewModelDeep, threaded through to reviewretrigger.go's own
	// automatic re-review turn insert exactly like internal/adapters/
	// inbound/github's own SessionCoalescer.ReviewModelDeep field. Empty
	// means "not configured" -- see internal/domain/reviewtriage.
	// ModelAndEffort's own doc comment.
	ReviewModelDeep string
	// ReviewSizeExclusions (§26.3) is platform.Config.
	// ReviewSizeExcludedPaths, threaded to the automatic re-review's own
	// depth decision exactly as the other two review lanes receive it
	// (appreviewtriage.Deps.SizeExclusions). Nil excludes nothing.
	ReviewSizeExclusions []string

	// RuntimeOffer is platform.Config.RuntimeOffer (technical plan §45.3):
	// the runtimes the deployment offers, each with its declaration and the
	// default model the control plane knows for it. pi's default model
	// (NARVI_PI_DEFAULT_MODEL) is what a pi session's
	// SESSION_CONFIG.agentRuntime carries and what a pi turn naming no
	// model is checked on at dispatch (modelgate.go); a pi session's spawn
	// is refused, naming the variable, while the offer knows none
	// (runtimegate.go). The dispatch gate reads an offered runtime's
	// declaration from it, agentruntime.Declared's for one it does not
	// offer. The zero Offer offers nothing: every runtime's declaration is
	// the table's and pi has no default model (tests only).
	RuntimeOffer agentruntime.Offer
	// OpenCodeRuntimeVersion is platform.Config.OpenCodeRuntimeVersion
	// (NARVI_OPENCODE_RUNTIME_VERSION): the version an OpenCode turn
	// records at dispatch (turns.runtime_version, technical plan §46.4).
	// Empty reads as platform.DefaultOpenCodeRuntimeVersion, Load's own
	// default.
	OpenCodeRuntimeVersion string

	// TraceKeyer keys every digest of content a step's manifest carries
	// (technical plan §52.3) before the manifest is stored, from
	// platform.Config.TraceKey (NARVI_TRACE_KEY). Nil, the zero value, is a
	// deployment with no trace key: manifests are stored unkeyed, their
	// digests of content dropped (decisiontrace.Key), never stored as sent.
	TraceKeyer *decisiontrace.Keyer

	// RequestStore keeps the exact provider request of each step of a
	// turn whose session's every repository opted in (technical plan
	// §52.4, requeststore.go): each dispatch asks it whether the turn
	// stores, and a storing turn's request_segment events and its steps'
	// layouts are written through it, each after the event's own
	// transaction has committed, never inside it. Nil, the zero value,
	// stores nothing: no prompt asks for it, and the events are dropped.
	RequestStore *requeststore.Service

	// SandboxBaseImage is platform.Config.SandboxBaseImage
	// (NARVI_SANDBOX_BASE_IMAGE): the image reference every spawn and
	// restore starts from and every image build is based on (technical
	// plan §27.7), and whose digest, when it names one, a gen booted from
	// it reports (§5.3). Empty reads as defaultBaseImage.
	SandboxBaseImage string

	// RolloutMode is §10's own master switch (§10 Phase 6, §32):
	// platform.Config.RolloutMode, threaded through to dispatch.go's own
	// refuseIfRolloutUnenrolled (beside refuseIfSubstrateUnsupported),
	// the dispatch-time HALF of §32's "fail-closed, twice" pair. Placed
	// in this options struct, NOT as a required NewRegistry parameter
	// (unlike httpapi.CreateSessionOnTx's own rolloutMode/repoSettings,
	// both required there) -- a deliberate, narrower choice than that
	// function's own "an omittable gate parameter is an omitted gate"
	// rule: THIS zero value (the empty string) is not a distinct,
	// weaker-but-plausible state the way an omitted *postgres.
	// RepoSettingsStore would be (a nil store cannot be read from at
	// all, so omitting it structurally disables the check) -- an unset
	// RolloutMode here is rollout.Mode(""), which internal/domain/
	// rollout.Decide already treats identically to rollout.ModeOpen (its
	// own "mode != ModeCohort admits unconditionally" gate), the exact
	// same safe, no-op behavior every existing deployment gets when
	// NARVI_ROLLOUT_MODE itself is unset. Leaving this field at its zero
	// value in this registry's own ~50 existing test call sites is
	// therefore indistinguishable from those tests running against an
	// ordinary open-mode deployment, not a silently-disabled gate --
	// mirroring GitHubOutbound/ReviewModelDeep's own identical "safe to
	// default, so it belongs here, not on every call site" reasoning
	// immediately above. Production wiring (cmd/control-plane/main.go)
	// is this field's one real, non-test caller, and passes the actual
	// cfg.RolloutMode value.
	RolloutMode platform.RolloutMode

	// PlatformShadow is §30.8's own deployment-level master switch
	// (platform.Config.ShadowMode, NARVI_SHADOW_MODE), threaded through
	// to storeBundle.outbox's own postgres.NewOutboxStore construction --
	// mirrors RolloutMode's own reasoning immediately above field for
	// field: the zero value (false) is not a distinct, weaker-but-
	// plausible state, it IS "an ordinary, non-shadow deployment", the
	// exact behavior every existing test/deployment already has today
	// (nothing consulted this bit before this Step). Production wiring
	// (cmd/control-plane/main.go) is this field's one real, non-test
	// caller, and passes the actual cfg.ShadowMode value.
	PlatformShadow bool

	// RepoAccess is the reader resolveAndSetImage's repo-access gate asks
	// (imageresolve.go). Production passes the one reader
	// httpapi.CreateSession asks too (controlplane/serve.go), so the warm
	// boot and session creation share one cache and one breaker, which
	// only the warm boot's questions move. Nil means a reader of
	// NewRegistry's own sourceControl, built here.
	RepoAccess *repoaccess.Reader

	// GuardCount (technical plan §33.6) is the recorder the actors' session
	// guard counts its bounds through, once per session, as the control
	// plane's own guard does: production passes the control plane's one
	// recorder. Nil counts nothing.
	GuardCount *guardcount.Recorder
}

// Provider returns this Registry's own configured ports.SandboxProvider --
// the SAME provider every Actor it hydrates shares (r.provider, threaded
// through at hydration time, actor.go's own field doc comment) -- so a
// caller that needs to consult provider capabilities BEFORE a session (and
// therefore an Actor) exists at all can do so without reaching into an
// unexported field. §27.5's own up-front fail-closed substrate check
// (httpapi.CreateSessionCore, §27.5/§27.6 "refused up-front when the
// configured provider reports no support") is this method's one caller
// today. May be nil (some tests construct a Registry without one, e.g.
// the resilience test) -- callers must nil-check before calling
// Capabilities() on the result, exactly like every other r.provider
// consumer in this package already does.
func (r *Registry) Provider() ports.SandboxProvider {
	return r.provider
}

// SetKnowledgeRanker sets this Registry's own knowledgeRanker AFTER
// construction -- the one exception to every other RegistryOptions field's
// "set once, at NewRegistry time, read-only forever after" convention,
// needed because controlplane.Build's own knowledgeRanker (selectKnowledgeRanker's
// return value, docs/design/boundaries-design.md section 2) is not
// resolved until AFTER this Registry already exists: it depends on the
// composed modules' own declared capabilities, computed later in that
// SAME function for reasons unrelated to session-actor wiring. Safe to
// call with no lock (mirroring every other field here, which is likewise
// read without one): this Registry hydrates its first Actor only once
// Run starts serving real traffic, strictly after Build (and therefore
// this call) has already returned -- see hydrate.go's own
// knowledgeRanker: r.knowledgeRanker copy for the one place this value is
// ever read.
func (r *Registry) SetKnowledgeRanker(ranker ports.KnowledgeRanker) {
	r.knowledgeRanker = ranker
}

// GetOrSpawn returns the live local Actor for sessionID if this process
// already has one running, otherwise hydrates and starts a new one (§2:
// "hydration on demand"). Returns ErrSessionActorElsewhere if another
// owner already holds the session's advisory lock -- deliberately never
// blocks waiting for it, so a caller in a later Step can route the
// request to whichever pod actually holds the session rather than
// hanging on a lock that may not release for the rest of that actor's
// lifetime. Returns ErrActorUnavailable (retryable) when this replica
// could not hydrate the actor within ActorHydrateTimeout, for any of the
// causes that error's doc comment lists, having released any lock it took.
// The bound is ActorHydrateTimeout, whatever context the caller passed,
// but it bounds the waiting, not every statement a hydration started: a
// lock statement already running when the bound expires finishes under
// its own ActorLockStatementTimeout, and a failed hydration's unlock waits
// its turn on the lock connection and runs under that bound too. So a
// call can return up to about ActorHydrateTimeout + 2 x
// ActorLockStatementTimeout after it began, plus that turn.
//
// Concurrent calls for the SAME session share one hydration and one
// Actor (singleflight): the lock lives on one connection shared by the
// whole replica, where a second pg_try_advisory_lock would succeed and
// stack rather than fail, so the in-process dedupe is required, not an
// optimization. The shared hydration runs on the first caller's values
// but on no caller's cancellation (hydrateAndAcquire), and a caller that
// joined it waits for the whole of it, under the same bound. Hydrations of
// DIFFERENT sessions still run concurrently: nothing here holds the
// registry mutex across I/O.
func (r *Registry) GetOrSpawn(ctx context.Context, sessionID pgtype.UUID) (*Actor, error) {
	if a := r.lookup(sessionID); a != nil {
		return a, nil
	}

	v, err, _ := r.spawns.Do(sessionID.String(), func() (any, error) {
		// Re-check inside the flight: a hydration for this session may
		// have finished and inserted between the lookup above and this
		// call becoming the flight's leader.
		if a := r.lookup(sessionID); a != nil {
			return a, nil
		}
		return r.spawn(ctx, sessionID)
	})
	if err != nil {
		return nil, err
	}
	a, ok := v.(*Actor)
	if !ok || a == nil {
		return nil, fmt.Errorf("sessionactor: spawn for session %s returned no actor", sessionID.String())
	}
	return a, nil
}

// spawn hydrates sessionID's actor and starts it, recording the outcome.
func (r *Registry) spawn(ctx context.Context, sessionID pgtype.UUID) (*Actor, error) {
	started := time.Now()
	a, err := r.hydrateAndAcquire(ctx, sessionID)
	if err == nil {
		err = r.start(ctx, a)
	}
	r.recordHydration(ctx, sessionID, started, err)
	if err != nil {
		return nil, err
	}
	return a, nil
}

// start inserts a freshly hydrated actor into the map and starts its run
// loop -- unless the lock connection its lock was taken on has been lost
// since (a hydration racing a loss). The generation check and the insert
// happen together under r.mu, and onLockLost takes r.mu after bumping the
// generation, so a racing actor is either refused here or found and
// stopped there: never left running on a lock nobody holds. A refused
// actor needs no unlock: its lock went with the lost connection.
//
// The actor's own context is released the moment its run loop returns,
// however it ends -- idle TTL, a stale epoch, a closed mailbox, as well as
// a stop -- so no ended actor stays registered on the Registry's lifecycle
// context until shutdown.
func (r *Registry) start(ctx context.Context, a *Actor) error {
	actorCtx, cancel := context.WithCancelCause(r.lifecycleCtx)
	a.cancel = cancel
	a.stopping = actorCtx.Done()

	r.mu.Lock()
	if a.lockGen != r.locks.currentGen() {
		r.mu.Unlock()
		cancel(errLockLost)
		return fmt.Errorf("%w: %w", ErrActorUnavailable, errLockLost)
	}
	r.actors[a.sessionID] = a
	r.opsMetrics.addActorsLive(ctx, 1)
	r.mu.Unlock()

	r.group.Go(func() error {
		defer cancel(nil)
		return a.run(actorCtx)
	})
	return nil
}

// recordHydration counts one hydration by outcome
// (session_actor_hydrations) and logs an unavailable one with what an
// operator needs to tell its causes (ErrActorUnavailable's doc comment)
// apart: the time it waited, the pool's use, and the error, which names
// the step that failed.
func (r *Registry) recordHydration(ctx context.Context, sessionID pgtype.UUID, started time.Time, err error) {
	outcome := "ok"
	switch {
	case err == nil:
	case errors.Is(err, ErrSessionActorElsewhere):
		outcome = "elsewhere"
	case errors.Is(err, ErrActorUnavailable):
		outcome = "unavailable"
		stat := r.pool.Stat()
		platform.Logger(ctx).Warn("sessionactor: session actor unavailable on this replica",
			"session_id", sessionID.String(),
			"waited_ms", time.Since(started).Milliseconds(),
			"pool_acquired_conns", stat.AcquiredConns(),
			"pool_max_conns", stat.MaxConns(),
			"error", err)
	default:
		outcome = "error"
	}
	r.opsMetrics.recordHydration(ctx, outcome)
}

// onLockLost is the lock holder's onLost: the connection holding every
// lock of generation loss.gen is gone, so another replica may already hold
// any of those sessions. Every actor locked under it leaves the map at
// once -- GetOrSpawn must not hand one out again -- and is told to stop
// (errLockLost); each rehydrates, under a new connection, on the next
// command for its session once the lost connection's backend has let its
// lock go: at once if the server heard the connection close, and otherwise
// when this replica's next lock connection terminates that backend, or the
// server's keepalives reap it within ActorLockServerReapTime (lockHolder's
// doc comment) -- until then the session answers ErrSessionActorElsewhere
// everywhere. The same recovery a pod restart gives, for this replica's
// actors only.
func (r *Registry) onLockLost(ctx context.Context, loss lockLoss) {
	r.mu.Lock()
	var stopped []*Actor
	for id, a := range r.actors {
		if a.lockGen == loss.gen {
			delete(r.actors, id)
			stopped = append(stopped, a)
		}
	}
	r.opsMetrics.addActorsLive(ctx, -int64(len(stopped)))
	r.mu.Unlock()

	for _, a := range stopped {
		a.stop(errLockLost)
	}
	r.opsMetrics.recordLockConnLost(ctx)
	platform.Logger(ctx).Error("sessionactor: lock connection lost; stopped every actor whose advisory lock it held",
		"generation", loss.gen,
		"actors_stopped", len(stopped),
		"locks_held", loss.held,
		"error", loss.cause)
}

// RunLockProbe keeps this replica's lock connection until ctx is done. It
// starts dialling one at once, in the background, so the first hydration
// finds it open; then, every ActorLockProbeInterval, it probes the one
// open, so a connection that died silently -- no statement has run on it
// since -- is found, and its actors stopped, within one interval rather
// than whenever the next spawn or unlock happens to touch it, or dials
// again if none is open (a dial that failed). A lost connection is
// re-dialled at once whoever finds the loss. The caller starts this via
// its own errgroup.Go exactly once per process, beside RunTimerPump (§11:
// no naked `go` statements).
func (r *Registry) RunLockProbe(ctx context.Context) error {
	r.locks.startDial()

	ticker := time.NewTicker(r.timeouts.ActorLockProbeInterval)
	defer ticker.Stop()
	ticks := platform.StartWorkerTicks(ctx, platform.WorkerActorLockProbe)

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			// A failed probe has already been reported, with the actors it
			// stopped (onLockLost); there is nothing to log here.
			ticks.Count(ctx, r.ProbeLockOnce(ctx))
		}
	}
}

// ProbeLockOnce runs exactly one probe of the lock connection, if one is
// open, or starts a dial if none is (RunLockProbe's tick). Exported, like
// PumpOnce, so a test can drive one deterministically. A probe that finds
// the connection lost stops every actor locked under it before returning
// its error.
func (r *Registry) ProbeLockOnce(ctx context.Context) error {
	return r.locks.ProbeOnce(ctx)
}

func (r *Registry) lookup(sessionID pgtype.UUID) *Actor {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.actors[sessionID]
}

// evict removes a from the registry's map, but only if a is still the
// entry on file for sessionID -- an actor onLockLost already removed may
// have been replaced by a fresh one for the same session by the time its
// own shutdown gets here.
func (r *Registry) evict(sessionID pgtype.UUID, a *Actor) {
	r.mu.Lock()
	if cur, ok := r.actors[sessionID]; ok && cur == a {
		delete(r.actors, sessionID)
		r.opsMetrics.addActorsLive(context.Background(), -1)
	}
	r.mu.Unlock()
}

// HasGitHubOutbound reports whether this Registry's actors were handed
// §12.5's GitHub outbound axis (RegistryOptions.GitHubOutbound). It exists
// for composition-root tests (controlplane's Build), mirroring
// outboxworker.Builder.HasNotifier: the actor's two uses of the axis -- the
// automatic re-review's context and the sentinel fix PR -- are otherwise
// reachable only through a timer or a spawned fix session.
func (r *Registry) HasGitHubOutbound() bool {
	return r.githubOutbound != nil
}

// BaseImage is the base image reference this Registry's actors spawn and
// restore from (RegistryOptions.SandboxBaseImage, or defaultBaseImage when
// it was given none), for the same composition-root tests as
// HasGitHubOutbound: a configured reference that never reaches the
// actors would boot the placeholder and report its digest unknown, with
// no warning, the configured reference naming one.
func (r *Registry) BaseImage() string {
	if r.sandboxBaseImage == "" {
		return defaultBaseImage
	}
	return r.sandboxBaseImage
}

// HasGitHubOutboundSwitch reports whether this Registry's actors read
// GitHub outbound's runtime off (RegistryOptions.Switches), for the same
// composition-root tests as HasGitHubOutbound.
func (r *Registry) HasGitHubOutboundSwitch() bool {
	return r.githubOutboundSwitch != nil
}

// Shutdown cancels every live actor's run loop (each releases its
// advisory lock and evicts itself as it exits, per Actor.shutdown), waits
// for all of them to finish, then for the model router's rating calls,
// then closes the lock connection for good. The actors first: an actor is
// what starts a rating call (routerTasks.Go), so once they have all ended
// no call can start while that wait runs; a call ending after the cancel
// drops its outcome rather than spawn an actor (startRating).
func (r *Registry) Shutdown() error {
	r.cancel()
	err := r.group.Wait()
	_ = r.routerTasks.Wait()
	r.locks.Close()
	return err
}
