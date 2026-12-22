package sessionactor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/autonomy"
	"github.com/narvidev/narvi/internal/app/platformswitch"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/repoaccess"
	"github.com/narvidev/narvi/internal/app/requeststore"
	"github.com/narvidev/narvi/internal/app/reviewcontext"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
	"github.com/narvidev/narvi/internal/platform"
)

// mailboxBufferSize is the mailbox channel's queue depth -- a plain
// count, not a duration/interval, so it does not belong in
// platform.Timeouts (notimeliteral only forbids time.Duration unit
// literals; this is a plain int). Chosen generously: an actor processes
// one command at a time (that serialization is what makes §2's
// single-writer rule true), so a deep buffer just means a burst of
// timer/command deliveries queues up instead of blocking whoever is
// sending them.
const mailboxBufferSize = 32

// Actor is the single in-process owner of one session's state (§2: "All
// mutations of a session's state go through its actor -- no other code
// path writes session/sandbox/turn rows"). Built exclusively by
// Registry.hydrateAndAcquire (hydrate.go), which is the only code that
// may construct one -- every field is unexported.
type Actor struct {
	sessionID pgtype.UUID
	epoch     int64

	pool     *pgxpool.Pool
	timeouts platform.Timeouts
	stores   storeBundle

	// broadcaster is how a successfully committed event reaches every
	// currently-subscribed browser client for this session, live (§6.2's
	// "→ broadcast stream" made real -- design decision: broadcasting is a
	// generic, automatic property of transact's own commit path, not
	// something each command handler must remember to call; see
	// pendingBroadcast below and transact's own doc comment). May be nil
	// (some tests construct an Actor without one, e.g. via a fake
	// storeBundle-only setup) -- appendEvent/appendRawEvent still append to
	// pendingBroadcast unconditionally, but transact skips the delivery
	// loop entirely when broadcaster is nil.
	broadcaster ports.EventBroadcaster

	// commander is how a successfully-dispatched turn's prompt actually
	// reaches a live sandbox connection (§9.3, "e2e happy path", design
	// decision 4) -- implemented by internal/adapters/inbound/wshub's own
	// SandboxRegistry, app depends on the port
	// (internal/app/ports.SandboxCommander), never the adapter. May be nil
	// (some tests construct an Actor without one, e.g. the resilience
	// test, which never exercises the dispatch path at all).
	commander ports.SandboxCommander

	// provider is this Actor's own SandboxProvider (§9.3) -- the SAME
	// port every Actor of this Registry shares, used only by
	// handleEnsureDispatched's own spawn branch (dispatch.go) to actually
	// call CreateSandbox. May be nil (tests that never exercise the spawn
	// path, e.g. the resilience test).
	provider ports.SandboxProvider

	// publicBaseURL is this control plane's own externally-reachable
	// http(s):// base URL (platform.Config.PublicBaseURL, e.g.
	// "http://localhost:8080" in dev, a real "https://..." URL in
	// production) -- the SAME value §13.1's OAuth wiring already uses
	// for its own redirect URL. sessionconfig.go's own assembleSessionConfig
	// derives SessionConfig.ControlPlaneWsUrl from it by swapping the
	// scheme (http->ws, https->wss) rather than requiring a second,
	// separately-configured ws(s):// base URL field -- see that file's own
	// doc comment for the full reasoning.
	publicBaseURL string

	// sourceControl is this Actor's own ports.SourceControl (§9.3) --
	// used only by pushpr.go's createPRBestEffort, once a push_complete
	// event arrives for a turn that completed successfully, to open a pull
	// request. May be nil (tests that never exercise the push/PR path,
	// e.g. the resilience test).
	sourceControl ports.SourceControl

	// githubOutbound is §8.2's ("sentinels + suggestions", §17.2) own
	// addition -- see Registry's own identical field doc comment
	// (registry.go) for the full rationale; createSentinelFixPRBestEffort
	// (pushpr.go) and fetchAutoRetriggerReviewContext (reviewretrigger.go)
	// are this Actor's own uses of it. Nil when GitHub outbound is off
	// (§12.5): both then skip their GitHub call.
	githubOutbound *platform.GitHubOutboundConfig
	// githubOutboundSwitch reads GitHub outbound's runtime off (§40.2's
	// amendment): every use of githubOutbound goes through
	// platformswitch.GitHubOutbound first. Nil reads it as configured
	// (tests only).
	githubOutboundSwitch platformswitch.GitHubOutboundSwitch

	// reviewModelDeep is §26.3's own addition (§26.3) -- see
	// RegistryOptions.ReviewModelDeep's own doc comment.
	reviewModelDeep string

	// reviewSizeExclusions -- see RegistryOptions.ReviewSizeExclusions'
	// own doc comment.
	reviewSizeExclusions []string

	// runtimeOffer and openCodeRuntimeVersion -- see
	// RegistryOptions.RuntimeOffer's and OpenCodeRuntimeVersion's own doc
	// comments (runtimegate.go, modelgate.go).
	runtimeOffer           agentruntime.Offer
	openCodeRuntimeVersion string

	// traceKeyer -- see RegistryOptions.TraceKeyer's own doc comment
	// (stepmanifest.go).
	traceKeyer *decisiontrace.Keyer

	// requestStore -- see RegistryOptions.RequestStore's own doc comment
	// (requeststore.go).
	requestStore *requeststore.Service
	// requestStorePausedUntil is until when callRequestStore asks the
	// store nothing, set when a call was given up. Single-goroutine, like
	// pendingBroadcast.
	requestStorePausedUntil time.Time

	// diffFetcher is §14.4's ("handoff-readiness sentinel", §14.4) own
	// addition -- see Registry's own identical field doc comment
	// (registry.go) for the full rationale; handoffsentinel.go's own
	// runHandoffSentinelBestEffort is this Actor's own one use of it. May
	// be nil (tests that never exercise the handoff-sentinel path).
	diffFetcher PRDiffFetcher

	// reviewDiffFetcher/githubBotHandle are §24's ("review: automatic
	// re-review on new commits", §24) own additions -- see Registry's own
	// identical field doc comments (registry.go) for the full rationale;
	// reviewretrigger.go's own handleReviewRetriggerDebounceTimer is this
	// Actor's own one use of either. May be nil/empty (tests that never
	// exercise the automatic-re-review path).
	reviewDiffFetcher reviewcontext.Fetcher
	githubBotHandle   string

	// reviewLiveReader is technical plan §24.9's context check's read of a
	// pull request's live facts -- see Registry's own identical field doc
	// comment (registry.go); reviewcontextcheck.go's preReadReviewContext
	// is this Actor's one use of it. May be nil: a queued automatic review
	// attempt then starts with its context unconfirmed.
	reviewLiveReader ReviewLiveReader

	// reviewRequestAuthorizer is technical plan §24.9's re-check of a
	// person's authorization before their owed review request is re-run --
	// see Registry's own identical field doc comment (registry.go);
	// owedreviewrequest.go's consumer is this Actor's one use of it. May be
	// nil: an owed request is then dropped as unauthorized.
	reviewRequestAuthorizer ports.ReviewRequestAuthorizer

	// spawnSource is the session's sessions.spawn_source, read at hydration
	// (it never changes). Technical plan §24.9's context check applies only
	// to a pull request's review session -- the GitHub lane's -- the one
	// kind whose turns a review lane asks for (contextCheckApplies), so
	// every other session's dispatch makes no read for it.
	spawnSource sqlcgen.SessionSpawnSource

	// knowledgeRanker (§31.6/§34.7) is Registry.knowledgeRanker's own
	// doc comment -- composeAutoRetriggerPrompt (reviewretrigger.go) is
	// this Actor's own one use of it. May be nil (tests that never
	// exercise the automatic-re-review path): reviewcontext.
	// FetchPriorArchDecisions degrades a nil ranker to
	// knowledge.RecencyRanker{}, never a panic.
	knowledgeRanker ports.KnowledgeRanker

	// tokenEncryptionKey decrypts identities.access_token_encrypted (§13.1)
	// to obtain the session creator's own plaintext GitHub OAuth access
	// token -- the SAME key platform.Config.TokenEncryptionKey already
	// supplies §13.1's OAuth callback and the scm-credentials endpoint
	// (design decision 8); createPRBestEffort (pushpr.go) is this
	// package's own use of it. Never logged. May be nil/empty (tests that
	// never exercise the push/PR path).
	tokenEncryptionKey []byte

	// sandboxBaseImage is the base image reference this actor's spawns and
	// restores start from (RegistryOptions.SandboxBaseImage); read through
	// baseImage, which falls back to defaultBaseImage when it is empty.
	sandboxBaseImage string

	// imageRuntimeIdentity is §8.5's ("image builds") own addition: every
	// pinned agent runtime the image carries (platform.Config.
	// ImageRuntimeIdentity) fed into domain/imagebuild.Fingerprint
	// alongside a spawn's own resolved repo SHAs (dispatch.go/
	// imageresolve.go's resolveAndSetImage). May be empty (tests that
	// never exercise the image-resolution path).
	imageRuntimeIdentity string

	// contractDriftDetected is §14.3's ("mocking + contract drift",
	// §14.3) own OTel counter -- the SAME instance every Actor this
	// Registry hydrates shares, constructed exactly once by NewRegistry
	// and threaded through at hydration time (hydrate.go), never
	// reconstructed per-Actor. Incremented by dispatch.go/contractdrift.go's
	// own checkContractDrift.
	contractDriftDetected metric.Int64Counter

	// opsMetrics is §5.3's ("ops: dashboards, alerts, runbooks", §5.3)
	// own bundle of five OTel instruments -- the SAME instance every Actor
	// this Registry hydrates shares, constructed exactly once by
	// NewRegistry and threaded through at hydration time (hydrate.go),
	// never reconstructed per-Actor. See opsmetrics.go's own top comment
	// for the full gap this closes and each instrument's own call site.
	opsMetrics opsMetrics

	// repoAccess is the SAME *repoaccess.Reader every Actor this Registry
	// hydrates shares (registry.go's own field doc comment), and the one
	// session creation asks too -- used here only by imageresolve.go's own
	// repo-access gate, immediately before resolveAndSetImage will otherwise
	// mint a pending image_builds row or warm-hit an already-ready one. A
	// nil reader (a test that builds an Actor by hand) denies the warm boot
	// as ReasonRepoAccessNoSourceControl, never admits it.
	repoAccess *repoaccess.Reader

	// epistemicCheckDefault (F6, adversarial review) is the SAME
	// platform.Config.EpistemicCheckDefault value every Actor this
	// Registry hydrates shares (registry.go's own field doc comment) --
	// threaded into workflowengine.Deps.EpistemicCheckDefault at each of
	// this Actor's own three OnTurnCompleted call sites (pushpr.go,
	// dispatch.go, timerfired.go).
	epistemicCheckDefault bool

	// rolloutMode (§10 Phase 6, §32) is the SAME
	// Registry.rolloutMode value every Actor this Registry hydrates
	// shares (registry.go's own field doc comment, and RegistryOptions.
	// RolloutMode's own doc comment for why this is an options field, not
	// a required NewRegistry parameter) -- consulted by dispatch.go's own
	// refuseIfRolloutUnenrolled, the dispatch-time half of §32's "fail-
	// closed, twice" pair.
	rolloutMode platform.RolloutMode

	// autonomy is the autonomy freeze (§40.2), the SAME gate every Actor
	// this Registry hydrates shares: the automatic re-review reads it
	// before its turn insert (reviewretrigger.go). Nothing a person asks
	// for reads it.
	autonomy *autonomy.Gate

	// pendingBroadcast queues each event appended (via appendEvent/
	// appendRawEvent) during the CURRENT transact attempt, in order. Safe
	// unsynchronized: Actor.handle processes exactly one command at a time
	// (the same single-goroutine invariant every other Actor field already
	// relies on, see doc.go's Concurrency section), so no two goroutines
	// ever touch this slice concurrently. Reset to nil on every transact
	// entry path (see transact's own doc comment) -- never accumulates
	// across separate commands or separate attempts.
	pendingBroadcast []json.RawMessage

	// sandboxCommitted is the sandbox's generation and status as of this
	// actor's last committed sandbox write -- seeded from the row hydration
	// read, nil when the session had no sandbox then -- and sandboxWritten
	// the last one the CURRENT transact attempt wrote through
	// sandboxWrites, nil when it wrote none. transact compares the two to
	// append the sandbox_status event (sandboxstatus.go) in the same
	// transaction, and promotes sandboxWritten only once that commits.
	// Single-goroutine, like pendingBroadcast.
	sandboxCommitted *sandboxStatusKey
	sandboxWritten   *sandboxStatusKey

	// heldBehindDelivery is whether the last dispatch evaluation that
	// committed held its turn behind a completed turn's open delivery
	// (technical plan §35.3, runway.go's delivery_open hold): the
	// push_complete that ends that delivery evaluates again once the pull
	// request is created, the instant the delivery is recorded over
	// (handleSandboxEvent). Single-goroutine, like pendingBroadcast.
	heldBehindDelivery bool

	// routingConsidered is whether the model router has considered this
	// session (modelrouter.go's considerRouting), or never will: once true,
	// a dispatch evaluation reads nothing more for it. Single-goroutine,
	// like pendingBroadcast; a successor actor reads it again once.
	routingConsidered bool
	// pendingRouting is what the evaluation in flight considered, applied
	// once it commits (settleRouting) and dropped otherwise
	// (discardRouting). Single-goroutine, like pendingBroadcast.
	pendingRouting pendingRouting
	// routerDeadline is the model router's in-actor deadline (A6,
	// modelrouter.go's handleRouterDeadline), nil when none is armed: armed
	// when a rating starts, when the session's first turn waits for the
	// decision in enforcing (routerHold), and by the hydration of an actor
	// taking over a session whose rating never answered
	// (routerDeadlineOnStart, the time left until then); routerDeadlineAt
	// is when it fires, so an arm never pushes a sooner one back.
	// Single-goroutine, like pendingBroadcast.
	routerDeadline        *time.Timer
	routerDeadlineAt      time.Time
	routerDeadlineOnStart *time.Duration

	// turnEnded is whether the CURRENT transact attempt wrote a terminal
	// turn status through turnWrites (turnstatus.go): transact then wakes
	// the re-review debounce in the same transaction, before it commits
	// (technical plan §24.9). Reset on every transact entry and exit.
	// Single-goroutine, like pendingBroadcast.
	turnEnded bool

	// committedCounts are the counts the CURRENT transact attempt owes once
	// it commits (owedOnCommit, turnend.go): a turn's end, a step's spend.
	// Run after a successful commit; transact drops those of a failed
	// attempt as the next one begins, so they are never counted.
	// Single-goroutine, like pendingBroadcast.
	committedCounts []func(ctx context.Context)

	// revokedResendWarned is the turn and same-gen ready whose receipt
	// re-send refuseResendIfRepoRevoked (repoentitlement.go) last refused
	// because an administrator revoked the session's repository. That
	// reconnect is left unclaimed, so every heartbeat's evaluation finds it
	// again while the revocation lasts; this keeps the refusal to one WARN
	// and one count per turn and ready. Single-goroutine, like
	// pendingBroadcast; a successor actor starts without it, and logs the
	// same refusal once more.
	revokedResendWarned revokedResendKey

	registry *Registry

	// lockGen is the lock-connection generation this Actor's advisory lock
	// is held under (§2: "held for the actor's lifetime"). The lock itself
	// lives on the replica's one lock connection (lockholder.go), shared
	// with every other actor of this replica and never a query-pool
	// connection: this Actor holds no pool connection between commands --
	// transact (below) acquires a FRESH one per command and gives it back.
	// shutdown unlocks under lockGen, which is a no-op if the connection
	// this lock lived on has since been lost.
	lockGen uint64

	// cancel stops this Actor's run loop with a cause: errLockLost when
	// its replica lost the lock connection (Registry.onLockLost); the
	// Registry's own shutdown reaches it through the parent context.
	// stopping is that context's Done channel, so Send can refuse a
	// command the moment the Actor is told to stop, before its loop has
	// even noticed. Both are set by Registry.start before the Actor is
	// ever handed out; nil in a test that builds an Actor directly.
	cancel   context.CancelCauseFunc
	stopping <-chan struct{}

	mailbox chan Command
	// done is closed exactly once, the instant run's loop returns for any
	// reason (idle-TTL eviction, ErrStaleEpoch, or the lifecycle context
	// being cancelled) -- via run's own deferred close, BEFORE shutdown's
	// slower eviction/unlock steps, so Send starts rejecting as early as
	// possible. Send checks it to report ErrActorStopped instead of
	// blocking forever, or sending on a channel nobody will ever read
	// from again.
	done chan struct{}

	logger *slog.Logger
}

// Send delivers cmd to the actor's mailbox, or reports ErrActorStopped if
// the actor's run loop has already exited or has been told to stop.
//
// The done and stopping checks run FIRST, on their own, so that once the
// actor is known dead or stopping every Send deterministically fails --
// without this priority stage, a single select with a buffered mailbox
// case and a closed done case would pick between the two
// pseudo-randomly, sometimes "accepting" a command into a mailbox nobody
// will ever read again.
//
// One narrow race is inherent to any channel-based mailbox and documented
// rather than hidden: a Send that passes the done check just as the run
// loop is exiting can still enqueue into the buffer and return nil. Those
// commands are drained and logged by shutdown on a best-effort basis (an
// enqueue racing the drain itself can still slip through unlogged) -- so
// delivery through Send is at-most-once by construction, and a command
// that must not be lost needs its own redelivery mechanism, exactly as
// TimerFired has (the timer pump's claim window redelivers an unhandled
// timer once TimerClaimDuration elapses).
func (a *Actor) Send(ctx context.Context, cmd Command) error {
	select {
	case <-a.done:
		return ErrActorStopped
	case <-a.stopping:
		return ErrActorStopped
	default:
	}
	select {
	case a.mailbox <- cmd:
		return nil
	case <-a.done:
		return ErrActorStopped
	case <-a.stopping:
		return ErrActorStopped
	case <-ctx.Done():
		return ctx.Err()
	}
}

// stop tells this Actor's run loop to stop, with cause (Registry.onLockLost).
func (a *Actor) stop(cause error) {
	if a.cancel != nil {
		a.cancel(cause)
	}
}

// run is the actor's own mailbox-processing loop, started exactly once by
// Registry.start via errgroup.Group.Go, on the Actor's own context
// (derived from the Registry's lifecycle context). It processes exactly
// one command at a time against the mailbox channel and a shutdown signal
// (ctx.Done, or its own idle timer) -- this serialization is what makes
// §2's "single writer" true even though Postgres itself would happily
// accept concurrent connections from this same process.
//
// A context cancelled with errLockLost -- this replica lost the lock
// connection holding this actor's lock (Registry.onLockLost) -- is a
// clean stop: run returns nil for it, so the Registry's errgroup only
// ever reports shutdown's own cancellation.
//
// Deferred-cleanup ordering matters here (LIFO): close(a.done) is
// registered LAST so it runs FIRST the instant the loop exits -- marking
// the actor dead for Send before shutdown starts its slower map-eviction
// and network-round-trip unlock steps. Without that ordering, the whole
// unlock round-trip is a window during which GetOrSpawn still hands this
// dead actor out and Send still accepts commands nobody will ever read.
func (a *Actor) run(ctx context.Context) error {
	defer a.shutdown()
	defer close(a.done)

	idleTimer := time.NewTimer(a.timeouts.ActorIdleTTL)
	defer idleTimer.Stop()
	if a.routerDeadlineOnStart != nil {
		a.armRouterDeadline(*a.routerDeadlineOnStart)
	}
	defer a.stopRouterDeadline()

	for {
		select {
		case <-ctx.Done():
			if errors.Is(context.Cause(ctx), errLockLost) {
				a.logger.Warn("sessionactor: run loop stopping: this replica lost the connection holding this session's advisory lock",
					"lock_generation", a.lockGen)
				return nil
			}
			a.logger.Info("sessionactor: run loop stopping: context done", "error", ctx.Err())
			return ctx.Err()

		case <-idleTimer.C:
			// §2: "evicts after idle TTL (default 30 min without
			// commands or connected clients)". This Step has no
			// mechanism to observe "connected clients" (that's the
			// client WS hub) -- only "no commands" is
			// checked here; see doc.go for the same documented gap.
			a.logger.Info("sessionactor: evicting self: idle TTL elapsed with no commands")
			return nil

		case <-a.routerDeadlineC():
			// The model router's deadline (A6): handled as a command, in
			// turn with the mailbox's, and counted as activity.
			a.routerDeadline = nil
			if err := a.handle(ctx, routerDeadlinePassed{}); err != nil {
				if errors.Is(err, ErrStaleEpoch) {
					a.logger.Error("sessionactor: stale epoch detected -- a newer actor has taken over; evicting self", "error", err)
					return err
				}
				a.logger.Error("sessionactor: command handling failed", "error", err)
			}
			resetTimer(idleTimer, a.timeouts.ActorIdleTTL)

		case cmd, ok := <-a.mailbox:
			if !ok {
				return nil
			}

			if err := a.handle(ctx, cmd); err != nil {
				if errors.Is(err, ErrStaleEpoch) {
					a.logger.Error("sessionactor: stale epoch detected -- a newer actor has taken over; evicting self", "error", err)
					return err
				}
				// Any other error is logged but non-fatal to the actor
				// itself: a transient failure handling one command must
				// not stop it from processing the next one, or make it
				// permanently unreachable (that would require an
				// external eviction + a fresh GetOrSpawn to recover
				// from, for no correctness benefit -- this actor is
				// still the legitimate, non-fenced owner of the
				// session).
				a.logger.Error("sessionactor: command handling failed", "error", err)
			}

			resetTimer(idleTimer, a.timeouts.ActorIdleTTL)
		}
	}
}

// resetTimer stops t, drains a fire not yet taken, and arms it for d.
func resetTimer(t *time.Timer, d time.Duration) {
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
	t.Reset(d)
}

// shutdown finishes tearing the actor down after run's own deferred
// close(a.done) has already marked it dead. Deferred by run, so it
// executes exactly once regardless of which branch run returned from.
// Step order is deliberate:
//
//  1. evict from the Registry's map FIRST, so GetOrSpawn stops handing
//     this dead actor out (a caller arriving during the remaining steps
//     misses the map, attempts hydration, and gets a clean
//     ErrSessionActorElsewhere until the lock below is released -- the
//     lock holder's held check refuses a second, stacked lock on the same
//     backend -- fail-fast, retryable, never a silent black hole). An
//     actor stopped by Registry.onLockLost was already evicted there, and
//     this step is then a no-op;
//  2. drain the mailbox, logging any command that slipped in through
//     Send's inherent enqueue-vs-death race (see Send's own comment) --
//     dropped commands are observable in logs, never silently retained;
//  3. release the advisory lock LAST -- the slow, network-bound step,
//     safe to do last precisely because steps 1-2 already made this
//     actor unreachable. Released under this actor's own lock generation,
//     so it is a no-op if the lock connection it lived on was lost since
//     (and the session perhaps locked again under a new one).
//
// Uses context.Background() rather than run's own ctx: by the time this
// runs, ctx may already be Done (process shutdown, or the idle-TTL/
// ErrStaleEpoch paths that return before any external cancellation) and
// the unlock statement must still be attempted with a live, un-cancelled
// context -- it is bounded by ActorLockStatementTimeout on its own.
func (a *Actor) shutdown() {
	a.registry.evict(a.sessionID, a)
	a.drainMailbox()
	a.registry.locks.Unlock(context.Background(), a.sessionID, a.lockGen)
}

// drainMailbox empties whatever commands were still buffered (or raced
// in) when the run loop exited, logging each one: they were accepted by
// Send but will never be processed by THIS actor. TimerFired commands are
// re-delivered automatically by the timer pump once their claim window
// elapses; any future command type without redelivery semantics will at
// least be visibly accounted for here instead of vanishing.
func (a *Actor) drainMailbox() {
	for {
		select {
		case cmd := <-a.mailbox:
			a.logger.Error(
				"sessionactor: dropping command accepted during shutdown; it will not be processed by this actor",
				"command", fmt.Sprintf("%T", cmd),
			)
		default:
			return
		}
	}
}

// appendRawEvent inserts a session event row inside tx, exactly like
// timerfired.go's own appendEvent, but for a caller that already holds raw
// wire bytes to persist verbatim (§3.2's sandboxevent.go) rather than a
// map[string]any this package would otherwise have to marshal itself --
// skipping that round-trip means the append-only event log holds precisely
// what the sandbox sent, not a lossy re-encoding through an intermediate Go
// value. messageID is the storage key: the wire event's own top-level
// "messageId" (cmd.MessageID, command.go), except for a `token` part's
// later frames: every frame of a text part shares one messageId, so each
// frame after the part's first is stored under a per-frame key instead
// (appendTokenFrame, tokenframe.go); and for a `tool_call`, `tool_result`
// or `step_finish`, stored under a key derived from its callId or stepId,
// since each carries its enclosing message's id, which that message's
// `step_start` holds (appendCorrelatedEvent, toolevent.go).
// CreateEvent upserts on (session_id, messageID)
// (§6.1), so a genuine resend of an already-persisted event is deduped
// (Inserted false) rather than appended as an indistinguishable duplicate
// row; see this function's own broadcast-queueing guard below for why a
// deduped resend must never reach a.pendingBroadcast twice.
//
// Returns row.Inserted (an audit-fix batch's own addition, finding M16,
// "completeness"): handleSandboxEvent's own cmd.Type == "tool_call" case
// (sandboxevent.go) reuses this SAME already-computed signal to gate its
// mid-turn Linear progress notification against a wire-level redelivery
// of an already-processed tool_call, rather than inventing a second,
// separate dedupe check for the same underlying fact -- see
// progressnotify.go's own doc comment for the full reasoning.
func (a *Actor) appendRawEvent(ctx context.Context, tx pgx.Tx, eventType string, messageID string, raw json.RawMessage) (bool, error) {
	row, err := a.stores.event.WithTx(tx).Create(ctx, sqlcgen.CreateEventParams{
		SessionID: a.sessionID,
		Type:      eventType,
		MessageID: messageID,
		Payload:   raw,
	})
	if err != nil {
		return false, fmt.Errorf("sessionactor: append raw %s event: %w", eventType, err)
	}
	// Queue for broadcast AFTER commit (§6.2's "→ broadcast stream", made
	// generic rather than per-handler -- see transact's own doc comment
	// for the commit-then-broadcast, discard-on-rollback ordering) -- only
	// when this call genuinely inserted a fresh row: a deduped resend
	// (Inserted false) must never cause the SAME event to be broadcast
	// twice to live subscribers.
	if row.Inserted {
		a.pendingBroadcast = append(a.pendingBroadcast, raw)
	}
	return row.Inserted, nil
}

// transact is the ONLY way this package writes session/turn/sandbox state
// (§2's transactional-write rule): it acquires a FRESH connection from
// the pool (never the replica's lock connection), holds it for this one
// command only, begins a transaction, re-reads the session's actor_epoch INSIDE that
// transaction and fences it against the epoch this Actor was hydrated
// with -- returning ErrStaleEpoch (never running fn, never committing) if
// they no longer match, since that proves a newer actor has since taken
// ownership -- and otherwise runs the caller's fn (the actual
// state-transition writes) and commits. §2: "state transition + appended
// event + outbox entries commit in ONE Postgres transaction. There is no
// such thing as a fire-and-forget state write."
//
// Broadcasting (§6.2's "→ broadcast stream") is wired here, generically,
// rather than in any individual command handler: appendEvent/
// appendRawEvent both queue their own already-marshaled payload onto
// a.pendingBroadcast as they run inside fn (see each of their own doc
// comments). On any early return -- fn's own error, or tx.Commit's own
// error -- that queue is discarded (a.pendingBroadcast reset to nil)
// without ever calling a.broadcaster: an event that might still roll back,
// or whose surrounding transaction never actually committed, must never
// be announced to a live client. Only on a SUCCESSFUL commit is the queue
// taken, the field reset to nil, and THEN (deliberately after the reset,
// so a panic or re-entrancy inside Broadcast can never corrupt the next
// call's own queue) each payload handed to a.broadcaster.Broadcast, once
// per item, in order. A nil a.broadcaster (some tests construct an Actor
// without one) is guarded against by skipping the loop entirely.
//
// Two writes ride on what fn wrote, in the same transaction, before the
// commit: the sandbox_status event, when fn changed the sandbox's status or
// generation through sandboxWrites (appendSandboxStatusIfChanged), and the
// re-review debounce's wake-up, when fn ended a turn through turnWrites
// (wakeReviewRetriggerIfTurnEnded, technical plan §24.9). Neither depends on
// which handler fn is, so a new way to end a turn or move a sandbox owes
// nothing more than going through its recorder. The counts fn owes (a
// turn's end, a step's spend, technical plan §51.3: owedOnCommit) are added
// only after the commit succeeds, and dropped otherwise.
func (a *Actor) transact(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error {
	conn, err := a.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("sessionactor: transact: acquire connection: %w", err)
	}
	defer conn.Release()

	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("sessionactor: transact: begin: %w", err)
	}
	// Rollback is a safety net for every return path other than a
	// successful Commit below; pgx reports (and this discards) an
	// already-closed-transaction error on the no-op case where Commit
	// already ran.
	defer func() { _ = tx.Rollback(ctx) }()

	currentEpoch, err := a.stores.session.WithTx(tx).GetActorEpochForUpdate(ctx, a.sessionID)
	if err != nil {
		return fmt.Errorf("sessionactor: transact: get actor epoch for update: %w", err)
	}
	if currentEpoch != a.epoch {
		return ErrStaleEpoch
	}

	a.sandboxWritten = nil
	a.turnEnded = false
	a.committedCounts = nil
	if err := fn(ctx, tx); err != nil {
		a.pendingBroadcast = nil
		a.sandboxWritten = nil
		a.turnEnded = false
		return err
	}
	// The sandbox_status event commits with the write it reports (§2), and
	// is broadcast with every other event below.
	if err := a.appendSandboxStatusIfChanged(ctx, tx); err != nil {
		a.pendingBroadcast = nil
		a.sandboxWritten = nil
		a.turnEnded = false
		return err
	}
	// A turn that ended in this transaction wakes the re-review debounce in
	// it too (technical plan §24.9), whichever writer ended it.
	if err := a.wakeReviewRetriggerIfTurnEnded(ctx, tx); err != nil {
		a.pendingBroadcast = nil
		a.sandboxWritten = nil
		a.turnEnded = false
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		a.pendingBroadcast = nil
		a.sandboxWritten = nil
		a.turnEnded = false
		return fmt.Errorf("sessionactor: transact: commit: %w", err)
	}
	a.turnEnded = false
	if a.sandboxWritten != nil {
		a.sandboxCommitted = a.sandboxWritten
		a.sandboxWritten = nil
	}

	a.countCommitted(ctx)
	a.broadcastPending()
	return nil
}

// broadcastPending delivers every queued event payload (in order) to
// a.broadcaster, then resets the queue -- called only after transact's own
// successful commit above. Takes and resets a.pendingBroadcast BEFORE
// calling Broadcast for any item, so a panic or re-entrant call partway
// through the loop can never leave a stale/duplicated queue for the next
// transact attempt to inherit.
func (a *Actor) broadcastPending() {
	pending := a.pendingBroadcast
	a.pendingBroadcast = nil

	if a.broadcaster == nil {
		return
	}
	for _, payload := range pending {
		a.broadcaster.Broadcast(a.sessionID.String(), payload)
	}
}
