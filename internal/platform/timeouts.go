// This file (timeouts.go) is the single source of truth for timeout/
// interval values in the system (§5.4, §11: "every new timeout/interval
// goes in platform/timeouts.go... no timeout literal anywhere else in the
// codebase"). The lint rule in tools/lint/narvichecks/notimeliteral
// enforces that by forbidding time.Duration unit literals (time.Second,
// time.Hour, ...) everywhere except this package and _test.go files.
//
// PR-02 scope is deliberately narrow: exactly the two invariant chains
// §5.4 names (the PR title's own parenthetical: "provider cap > supervisor
// > bridge > SSE", plus the HTTP-client/cold-start and
// first-connect/image-pull pairs from §4.1/§3.2). Timeouts consumed by
// later PRs (heartbeat intervals, terminal_grace, ws-token TTL, HMAC
// window, reconciler interval, ...) are added by the PR that first
// consumes them, not speculatively here.

package platform

import (
	"errors"
	"fmt"
	"time"

	"github.com/narvidev/narvi/internal/domain/sandbox"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
)

// MinTimeoutMargin is the minimum gap Validate requires between every
// adjacent pair in the timeout hierarchy (§5.4: "each with explicit
// margin"). Not given an explicit figure in the plan; 30s is a round,
// conservative floor relative to a hierarchy whose links span from
// seconds (SSE inactivity) to hours (provider hard cap).
const MinTimeoutMargin = 30 * time.Second

// HardLinkProbeTimeout bounds the one short-lived process the sandbox
// agent's workspace re-own walk runs as the agent runtime's uid, to learn
// whether the kernel refuses that uid a hard link to a file it neither
// owns nor can read and write (boot.ChownWorkspaceForRuntime's doc says
// what depends on the answer). The process execs, makes one link(2) call
// and exits, so it needs milliseconds. One with no answer by then is
// killed, and the walk falls back to reading fs.protected_hardlinks. The
// probe runs once per sandbox-agent process, so this is also the most it
// can add to a boot. A package-level constant rather than a Timeouts
// field: nothing orders it against another timeout, and the walk that
// needs it takes no Timeouts. Not specified in the plan; chosen with a
// wide margin over one exec on a loaded sandbox.
const HardLinkProbeTimeout = 10 * time.Second

// Timeouts is the single struct holding every timeout/interval this PR
// covers, wired into two independent invariant chains:
//
//	Chain A (provider cap > supervisor > bridge > SSE):
//	  ProviderHardCap > SupervisorTurnCap > TurnDeadline > SSEInactivityTimeout
//
//	Chain B (two independent pairs, §4.1 / §3.2):
//	  ProviderHTTPClientTimeout > ProviderWorstColdStart
//	  FirstConnectBudget        > ImagePullBootP99
//
// Validate checks every pairwise link in both chains and requires at
// least MinTimeoutMargin of headroom, returning ALL violations found
// (joined), not just the first.
type Timeouts struct {
	// --- Chain A: provider cap > supervisor turn cap > CP turn_deadline > OpenCode SSE inactivity ---

	// ProviderHardCap is the absolute ceiling a sandbox provider enforces
	// on a running sandbox. §5.4 gives this explicitly: 2h. Nothing sends
	// it to a provider: that the provider gives every sandbox at least this
	// long is an operator's assertion (docs/PRODUCTION_CHECKLIST.md, item
	// 14), and SandboxLifetime and ReviewSandboxLifetime are held at or
	// below it.
	ProviderHardCap time.Duration

	// SandboxLifetime and ReviewSandboxLifetime are the lifetime the
	// control plane assumes its sandbox provider gives a sandbox, counted
	// from the claim that spawns or restores it (technical plan §35.2):
	// SandboxLifetime for the default kind, ReviewSandboxLifetime for a
	// pull request's review session (sandbox.LifetimeKind). The claim
	// stamps the sandbox row's lifetime_deadline_at at the database's now
	// plus the kind's lifetime, in the statement that bumps its gen
	// (UpsertSandboxForSpawn), before the provider is called, so the
	// estimate falls within the provider's own deadline whenever the
	// provider's lifetime is at least this long. Read only through
	// SandboxLifetimeFor, the one place a kind's lifetime is decided.
	//
	// Sent to no provider: neither adapter's create or restore request
	// carries a lifetime. So Validate keeps each at or below
	// ProviderHardCap, the one lifetime this file asserts a provider gives,
	// and above SupervisorTurnCap and FirstConnectBudget plus
	// BootEvidenceFallback by MinTimeoutMargin, as ProviderHardCap is, and
	// in whole seconds, the unit the row persists (lifetime_seconds). Not
	// given a value in the plan; both are ProviderHardCap, 2h, so a longer
	// lifetime for one kind is a change to its field here and to the
	// provider's cap.
	SandboxLifetime       time.Duration
	ReviewSandboxLifetime time.Duration

	// RotationRunwayFloor is the pre-dispatch gate's floor (technical plan
	// §35.3, sandbox.EvaluateRunway): a live sandbox with less than
	// min(RotationRunwayFloor, lifetime/6) of its lifetime deadline left
	// (sandbox.RotationThreshold) is rotated before a turn is dispatched
	// into it, unless the rotation is declined -- no deadline known, a
	// re-send of a turn in flight, a suspect sandbox, no snapshot
	// capability -- and the turn dispatched below it. Not given a value in the plan; derived from
	// this file alone: the least runway at which a rotation started at the
	// threshold still has its snapshot taken before the deadline when the
	// agent's delivery ends within its window. The agent runs push and
	// snapshot one after the other on one read loop, so the gate holds a
	// rotation behind a completed turn's open delivery, for at most
	// MCPStatusDeliveryWindow from its start, then waits
	// RotationSnapshotWait for the snapshot; plus MinTimeoutMargin, 12m30s,
	// rounded up to the next whole minute: 13 minutes. At the shipped 2h
	// lifetimes lifetime/6 is 20 minutes, so the floor binds, and raising
	// it brings the rotation forward up to 20.
	//
	// What that covers, and what it does not. Validate holds the post-turn
	// mint and one repository's whole push chain inside
	// MCPStatusDeliveryWindow, so a delivery of one repository, or of
	// several that push in time, ends before the hold does. A session's
	// repositories push one after another, with no bound on how many, so
	// several slow ones can still be pushing when the window ends (that
	// field's doc says as much), and no fixed floor covers every count: a
	// larger one would be false one repository later, and would rotate
	// every session earlier. The gate then starts the rotation behind the
	// push; its snapshot can miss RotationSnapshotWait, and the rotation
	// falls back to the previous snapshot, as any rotation whose snapshot
	// is not reported does (sandbox.EvaluateRunway's rows 3 and 4) --
	// normally the post-turn one, taken before the push, which a push does
	// not change. That residual is bounded by the wait and ends before the
	// deadline, since the floor outlasts the window and the wait; it costs
	// a fallback, not a turn. A push still running when the gen is then
	// retired ends with it, leaving the repositories it had not reached
	// unpushed for that turn.
	//
	// It is not §5.4's turn chain: the gate promises a turn at least the
	// threshold, never its whole TurnDeadline, and a turn that outlives its
	// sandbox is §35.4's interruption. Validate keeps it positive, above
	// MCPStatusDeliveryWindow plus RotationSnapshotWait by
	// MinTimeoutMargin, and, for every lifetime kind, keeps that kind's
	// threshold above the same sum -- a rotation at the threshold is
	// feasible -- and the kind's lifetime above its threshold plus
	// FirstConnectBudget plus BootEvidenceFallback by MinTimeoutMargin, so
	// a replacement that boots as slowly as allowed still starts above its
	// own threshold and a rotation never leads straight into another. Read
	// only by Validate and the session actor's runway gate
	// (TestRotationFieldsAreReadOnlyInPlatform).
	RotationRunwayFloor time.Duration

	// RotationSnapshotWait is how long a rotation waits for its snapshot to
	// be reported (snapshot_ready) before it treats the snapshot as failed,
	// retires the gen anyway, and the restore falls back to the previous
	// valid snapshot (technical plan §35.3). The control plane hears
	// nothing of a failed mint, so silence past this wait is the failure
	// signal. Not given a value in the plan; derived from this file alone:
	// the longest an agent whose read loop is idle takes to answer the
	// snapshot command -- the command's write (SandboxCommandSendTimeout)
	// and the agent's mint call (SnapshotMintTimeout), plus
	// MinTimeoutMargin: 100s, rounded up to the next whole minute, 2
	// minutes. Validate keeps it positive and above that sum. Read only by
	// Validate and the session actor's runway gate
	// (TestRotationFieldsAreReadOnlyInPlatform).
	RotationSnapshotWait time.Duration

	// SnapshotReportWait bounds how long a pending turn is held behind a
	// snapshot that is not a rotation's -- the post-turn snapshot (§3.3)
	// -- before the runway gate reads its silence, measured on the
	// database's clock from the snapshot's start
	// (sandboxes.snapshot_started_at). The agent reports a failed mint
	// with no frame, and one that dies mid-mint reports nothing, so
	// without a bound a snapshot that never reports would hold the turn
	// until the sandbox's deadline, or for good when none is known. Past
	// it (sandbox.EvaluateRunway's rows 7 to 7d) silence decides, read
	// where it matters, after the wait: an agent silent for
	// SteadyHeartbeatBudget is suspected through the liveness path
	// (terminal grace, recovered by any sign of life); one heard from
	// after the wait ended, past its connection's replay (an agent that
	// reconnects sends ready, then replays an unacked report, so the gate
	// waits for the second heartbeat after the ready), is alive, only its
	// snapshot failed, and the sandbox goes back to ready with its work
	// and takes the turn; one not heard from since is held until it is,
	// or until its silence reaches the budget -- its heartbeats run apart from the read loop
	// the snapshot blocks, so a live agent is heard within a heartbeat
	// interval, and one that died partway through the wait is never read
	// as alive. Not given a value in the plan; derived from this file
	// alone: an idle agent's whole answer to the snapshot command
	// (SandboxCommandSendTimeout plus SnapshotMintTimeout, plus
	// MinTimeoutMargin: 100s), rounded up to the next whole minute, 2
	// minutes. A snapshot queued on the agent's read loop behind an
	// earlier push can still be answered later than that; it is then
	// given up early, which costs that one snapshot, never the turn: its
	// late report finds the command forgotten and is ignored. Validate
	// keeps it positive and above that sum.
	SnapshotReportWait time.Duration

	// SupervisorTurnCap's CURRENT role is an invariant-chain bound ensuring
	// config sanity only: Validate below checks ProviderHardCap >
	// SupervisorTurnCap > TurnDeadline as a pairwise VALUE comparison, and
	// this field is otherwise referenced nowhere else in the codebase --
	// there is no real-time code path that reads a turn's own start time
	// and compares it against this value to actually terminate anything.
	// TurnDeadline's own already-armed named timer (handleTurnDeadlineTimer,
	// app/sessionactor/timerfired.go) is what actually terminates a
	// runaway turn in every case where the timer pump itself is healthy,
	// since TurnDeadline (60m) always fires strictly before this field's
	// own value (90m) would. This field remains reserved as a genuine
	// backstop for the (currently unhandled) case where turn_deadline
	// itself fails to fire -- a future periodic sweep across active turns
	// (a reconciler/health-check mechanism, not built today) could use it
	// for that -- but no such independent, real-time enforcement exists
	// yet; do not read this field's presence, its value, or its Validate()
	// check as proof one does. Not given an explicit value in the plan;
	// chosen as 90m, well below the 2h provider cap.
	SupervisorTurnCap time.Duration

	// TurnDeadline is the CP's turn_deadline named persistent timer
	// (§3.3 "Dispatch arms turn_deadline"; §2 "Named persistent timers").
	// Not given an explicit value in the plan; chosen as 60m, below
	// SupervisorTurnCap, so the per-turn deadline always fires before the
	// coarser supervisor cap would.
	TurnDeadline time.Duration

	// StopGrace is how long a turn in flight that a person stopped
	// (technical plan §3.3, POST /api/sessions/{sessionID}/stop) is given to
	// end through the sandbox's own `stop` command before the session actor
	// cancels it itself. The actor's `stop` timer sends the command and
	// re-arms for the turn's own stop_requested_at plus StopGrace; when it
	// fires again and the turn is still dispatched or processing -- the
	// agent stayed silent, or there was no sandbox to tell -- the turn is
	// cancelled with a synthetic execution_complete, as turn_deadline ends a
	// turn, and its sandbox gen retired. While that gen still delivers a
	// completed turn's push and pull request, only the retirement waits --
	// the turn is cancelled all the same, and nothing is dispatched to the
	// gen meanwhile -- looked at again every StopGrace and never past
	// MCPStatusDeliveryWindow from the delivery's start (sessionactor's
	// deliveryHold). Measured on the database's clock. Not given a value
	// in the plan; 30s, long enough for an agent to abort its run and report
	// it, short enough that a stop reads as a stop. Validate keeps it
	// positive -- at zero every flagged turn in flight would be cancelled at
	// the first fire, before the agent heard of the stop -- and below
	// TurnDeadline, which would otherwise end the turn first.
	StopGrace time.Duration

	// PromptResendWindow: how long after a turn's dispatch asked its sandbox for a
	// prompt receipt (turns.receipt_requested_at, database clock) the session actor
	// still re-sends that prompt, on the same gen, when the gen's next reconnect finds
	// no receipt stored (technical plan §3.3). Not given a value in the plan; 10m.
	//
	// At the bound nothing is sent: the reconnect is logged at WARN and counted
	// (turn_prompt_resend_total{outcome="window_expired"}), and the turn ends as
	// it did before receipts existed, at turn_deadline or by a person's stop --
	// no new failure path. Validate keeps it positive; below TurnDeadline by
	// MinTimeoutMargin, so a first dispatch's prompt re-sent at the last moment
	// starts before its deadline with at least TurnDeadline minus this left to
	// run (the deadline is never re-armed by a re-send); and above
	// ActorLockServerReapTime plus SandboxWSReconnectMaxBackoff plus
	// ActorHydrateTimeout by MinTimeoutMargin, the slowest path from a
	// dispatching replica that died after its commit to a same-gen ready on
	// another replica -- the server reaping the dead lock backend, the agent's
	// next dial, the hydration -- so that path still lands inside the window.
	//
	// A turn re-sent to a newer gen (technical plan §3.3's turn recovery) asks
	// that gen for a receipt in turn, so the window starts again at the
	// re-send, while the deadline stays the first dispatch's
	// (turn.ReenqueueBound). There the guarantee comes from
	// ReenqueueBudgetFloor instead: a turn is re-sent only with more than the
	// floor left, and the floor exceeds this window by MinTimeoutMargin, so
	// the re-sent prompt re-sent at the last moment still starts with at least
	// the floor minus this left to run.
	PromptResendWindow time.Duration

	// PromptResendMaxPerTurn: how many times, at most, the session actor
	// re-sends one dispatch's prompt on same-gen reconnects (technical plan
	// §3.3) -- a backstop against a loss that is not a one-off. Each re-send
	// is answered only after the next reconnect, so a frame the sandbox can
	// never take would otherwise be re-sent on every reconnect it causes,
	// for the whole PromptResendWindow. The count lives on the turn
	// (turns.receipt_resend_count), is moved by the compare-and-set that
	// claims each reconnect, and starts again at each dispatch that asks
	// for a receipt. Past it nothing is sent: one WARN per reconnect and
	// turn_prompt_resend_total{outcome="cap_reached"}, and the turn ends at
	// turn_deadline or by a person's stop, as one whose window ran out. A
	// count, not a duration; it sits here beside the window it bounds. Not
	// given a value in the plan; 3 -- one lost frame is the case the
	// re-send exists for, and three in a row on one turn is no accident.
	// Validate keeps it positive: zero would never re-send at all.
	PromptResendMaxPerTurn int

	// ReenqueueBudgetFloor is the least of its turn_deadline a turn in
	// flight must have left to be re-sent to a newer sandbox gen (technical
	// plan §3.3's turn recovery, §35.4; turn.ReenqueueBound). A re-send keeps
	// the deadline its first dispatch armed but asks the new gen for a
	// prompt receipt, which starts PromptResendWindow again; the floor keeps
	// that window inside the deadline, so a re-sent prompt that is lost and
	// sent once more still starts before the deadline. A turn with no more
	// than this left is not re-sent: nothing is sent to the new gen, and its
	// turn_deadline ends it at its bound.
	//
	// It is no bound on how long the re-sent work runs: work that outlasts
	// what is left is ended by the deadline, which then retires the gen the
	// turn was re-sent to (sessionactor's handleTurnDeadlineTimer), so the
	// work's late end, which names a gen and never a turn, cannot be booked
	// against the next turn.
	//
	// Not given a value in the plan; derived from this file. A re-send asks
	// the new gen for a prompt receipt, so PromptResendWindow starts again
	// at the re-send while the deadline does not; the floor is that window
	// plus MinTimeoutMargin, so the re-sent prompt re-sent once more at the
	// window's last moment still starts before the deadline with at least
	// the margin to run: 10m30s, rounded up to the next whole minute, 11
	// minutes. Validate keeps it positive, above PromptResendWindow by
	// MinTimeoutMargin, and below TurnDeadline by MinTimeoutMargin -- at or
	// above it no turn could ever be re-sent.
	ReenqueueBudgetFloor time.Duration

	// StopDescendantWalkTimeout bounds what a stop request does after the
	// named session's own request has committed (technical plan §3.3,
	// httpapi's StopSession): walking to every session it started, one
	// short transaction each, then waking the actor of every session
	// reached. That work runs detached from the caller -- a client that
	// times out or disconnects after the commit must not leave the sessions
	// it started running -- so it needs a bound of its own. A walk still
	// unfinished when it expires is logged at WARN, and the route answers
	// 500 to a caller still there, whose repeat reaches the rest. Not given
	// a value in the plan; 8s. Validate keeps it positive, and below
	// ShutdownGracePeriod, so a replica draining its requests on shutdown
	// lets a detached walk end on its own rather than being cut off with
	// the server. Nothing needs to sit under it: the wakes come after the
	// walk, so a hydration slower than the bound (ActorHydrateTimeout may
	// be set that high) delays a stop without costing the walk a session --
	// every request it wakes is already written with its timer, which the
	// pump delivers when a wake does not.
	StopDescendantWalkTimeout time.Duration

	// SSEInactivityTimeout is the OpenCode SSE inactivity timeout (§7:
	// "SSE inactivity timeout configurable (default 120s)").
	SSEInactivityTimeout time.Duration

	// --- Chain B: provider HTTP client timeout / cold start, first-connect budget / image pull+boot ---

	// ProviderHTTPClientTimeout is the HTTP client timeout used for calls
	// to the sandbox provider's API. §4.1: "The provider HTTP client
	// timeout MUST exceed the provider's worst cold-start." Not given an
	// explicit value; chosen as 5m, comfortably above ProviderWorstColdStart.
	ProviderHTTPClientTimeout time.Duration

	// ProviderWorstColdStart is our estimate of the worst-case provider
	// cold-start latency. §4.1: "Modal cold scheduling alone can take
	// 220s+" — taken as the stated floor.
	ProviderWorstColdStart time.Duration

	// FirstConnectBudget is the liveness budget covering provider cold
	// start + boot before the first sign of life (see
	// internal/domain/sandbox/liveness.go's EvaluateConnectingTimeout: this
	// single ceiling applies across the whole Spawning/Connecting/Booting
	// span from spawn until the FIRST liveness signal arrives; every signal
	// after that -- including a boot-progress report emitted mid-boot --
	// re-arms the watchdog and switches it onto the shorter
	// SteadyHeartbeatBudget for all subsequent checks). §3.2 gives this
	// explicitly: "first_connect_budget (default 240s, covers provider
	// cold start + boot)".
	//
	// Audit-remediation note (config/platform-hardening batch): "cold
	// start + boot" here is read as ONE ceiling over the whole
	// pre-first-signal span, not a literal sum of ProviderWorstColdStart
	// (220s, §4.1's own floor for provider scheduling ALONE) plus
	// ImagePullBootP99 (90s, this codebase's own invented sub-phase
	// estimate) stacked sequentially on top of it. Read additively, the
	// two would total 310s against this field's own 240s value -- but the
	// plan text does not actually say the two phases are sequential and
	// non-overlapping, and reading them that way would demand raising this
	// field past its own §3.2-mandated 240s value, which is not a call to
	// make unilaterally in a bundled audit batch. See ImagePullBootP99's
	// own doc comment for the matching note, and Validate()'s
	// "FirstConnectBudget > ImagePullBootP99" check for the objectively-
	// correct, deliberately weaker statement this ambiguity leaves
	// available.
	FirstConnectBudget time.Duration

	// ImagePullBootP99 is our estimate of the p99 latency of the
	// image-pull-and-boot sub-phase that FirstConnectBudget's own single
	// pre-first-signal ceiling must clear with margin. Not given an
	// explicit figure in the plan; chosen as 90s.
	//
	// Audit-remediation note (config/platform-hardening batch):
	// deliberately NOT modeled as additional time layered on top of
	// ProviderWorstColdStart's own 220s floor (§4.1: "Modal cold
	// scheduling alone can take 220s+") -- this codebase has no evidence
	// the two are sequential/non-overlapping rather than this sub-phase
	// being nested within (a portion of) that same cold-start window, and
	// FirstConnectBudget's own 240s value is §3.2-mandated, not something
	// this invented estimate should be allowed to force upward. Treat this
	// as an estimate of the boot sub-phase's own worst case, understood to
	// fit within whatever headroom the single 240s ceiling leaves once
	// cold start has resolved -- a conservative, self-contained sanity
	// floor, not one leg of a two-leg sum. See FirstConnectBudget's own
	// doc comment above for the fuller reasoning.
	ImagePullBootP99 time.Duration

	// --- PR-06 standalone additions: no ordering relationship with the
	// two chains above, so (per that PR's own instructions) not wired into
	// a fake invariant link — just plain fields with sensible defaults.

	// HMACWindow is the internal-auth HMAC freshness window (§5.2,
	// explicit: "bearer timestamp.signature, 5-min window, fail closed").
	HMACWindow time.Duration

	// ShutdownGracePeriod bounds how long `narvi serve` waits for
	// in-flight requests to drain (via http.Server.Shutdown) after
	// receiving SIGINT/SIGTERM before giving up. Not specified in the
	// plan; chosen as 10s (invented).
	ShutdownGracePeriod time.Duration

	// HealthCheckTimeout bounds how long the /health handler waits on
	// pool.Ping before reporting unhealthy, so a stuck DB never hangs the
	// handler past this. Not specified in the plan; chosen as 2s
	// (invented).
	HealthCheckTimeout time.Duration

	// StallReadTimeout bounds the one Postgres read behind
	// turn_processing_oldest_seconds and session_timer_due_oldest_seconds
	// (technical plan §51.5), made at each metric collection. Past it the
	// collection records neither: a late read is a failed one, never a 0. A
	// collection waits for it, so it stays well under the 30 s the metrics
	// SDK gives one, connection wait included.
	//
	// The spec names no value; this is a chosen default. Validate keeps it
	// positive.
	StallReadTimeout time.Duration

	// PostgresVersionCheckTimeout bounds boot's read of the Postgres
	// server's version (controlplane's requireSupportedPostgres, technical
	// plan §5.1), and a read that runs out refuses boot. It is the first
	// statement on the query pool, which dials lazily, so the bound covers
	// that first connection too: looser than HealthCheckTimeout's, since a
	// server slow to accept connections, such as a serverless database
	// waking up, can take seconds to answer the first time. Short enough
	// that a server that never answers refuses boot, with the reason
	// logged, well before the shipped manifest's liveness probe would kill
	// the pod with none (about 55 s from start,
	// deploy/control-plane/deployment.yaml). Validate keeps it positive.
	// 15 s: chosen.
	PostgresVersionCheckTimeout time.Duration

	// --- §3.2 standalone additions: no ordering relationship with the
	// two chains above (or with the PR-06 additions), so — per that PR's
	// own precedent — just plain fields with sensible defaults, not wired
	// into a fake invariant link.

	// SteadyHeartbeatBudget is the liveness budget for a sandbox that has
	// already shown at least one sign of life (heartbeat or boot-progress
	// ping), distinct from FirstConnectBudget above. §3.2 gives this
	// explicitly: "steady_heartbeat_budget (default 90s; heartbeats every
	// 30s)".
	SteadyHeartbeatBudget time.Duration

	// TerminalGracePeriod is how long a sandbox stays in "suspect" before
	// a watchdog's silence/timeout is treated as genuinely dead (§3.2:
	// "two-phase terminalization: a watchdog never writes failed directly.
	// It writes suspect and arms terminal_grace (default 60s)").
	TerminalGracePeriod time.Duration

	// CircuitBreakerWindow is the sliding window the sandbox spawn circuit
	// breaker counts permanent failures within. §3.2 gives this explicitly:
	// "3 permanent spawn failures within 5 min blocks spawning". The
	// companion threshold (3) is a plain int, not a duration, so it lives
	// as a named constant in domain/sandbox instead of here.
	//
	// U2 audit fix, SECURITY: at the Go zero value,
	// domain/sandbox.EvaluateCircuitBreaker's own `state.FailureCount > 0 &&
	// timeSinceLastFailure >= cfg.Window` reset branch is vacuously true on
	// every call (elapsed time is never negative), so the breaker resets
	// and allows spawning unconditionally -- it can never actually open.
	// Validate() below now requires this field to be > 0, the SAME "a
	// count/elapsed-time-vs-window comparison that fails OPEN at window ==
	// 0" shape AutomationDispatchThrottleWindow's own doc comment describes
	// (app/automation's own dispatch throttle), found by the identical
	// audit.
	CircuitBreakerWindow time.Duration

	// SpawnCooldown is the minimum interval between spawn attempts (bypassed
	// for failed/stopped sandboxes). Not given an explicit figure in the
	// plan; chosen as 30s.
	SpawnCooldown time.Duration

	// SpawnReadyWait is how long a sandbox that reports "ready" without an
	// active WebSocket is given to reconnect before a fresh spawn is
	// considered. Not given an explicit figure in the plan; chosen as 60s.
	SpawnReadyWait time.Duration

	// SpawnStuckTimeout is the max time a sandbox may remain in a
	// spawning/connecting-style status before it is treated as dead (an
	// interrupted spawn) and a fresh spawn is allowed. Not given an explicit
	// figure in the plan; chosen as 120s.
	SpawnStuckTimeout time.Duration

	// InactivityTimeout is how long a ready, non-processing sandbox may go
	// without activity before it is stopped (and snapshotted). Not given an
	// explicit figure in the plan; chosen as 10min.
	InactivityTimeout time.Duration

	// InactivityExtension is the additional time granted (with a warning)
	// when the inactivity timeout fires but clients are still connected.
	// Not given an explicit figure in the plan; chosen as 5min.
	InactivityExtension time.Duration

	// InactivityMinCheckInterval is the minimum interval between inactivity
	// alarm checks. Not given an explicit figure in the plan; chosen as 30s.
	InactivityMinCheckInterval time.Duration

	// --- §2 standalone additions: no ordering relationship with
	// either invariant chain above (or with the PR-06/§1 additions),
	// so — per those additions' own precedent — plain fields with
	// sensible defaults, not wired into a fake invariant link.

	// ActorIdleTTL is how long a session actor may go without processing
	// any command before it evicts itself (§2, explicit: "evicts after
	// idle TTL (default 30 min without commands or connected clients)").
	ActorIdleTTL time.Duration

	// TimerPumpInterval is how often the per-pod timer pump
	// (app/sessionactor) polls session_timers for due rows (§2: "A
	// per-pod timer pump polls due timers"). Not given an explicit figure
	// in the plan; chosen as 5s — near-real-time timer delivery without
	// hammering Postgres with a poll query.
	TimerPumpInterval time.Duration

	// TimerClaimDuration is how long a timer the pump has just claimed
	// (pushed fires_at forward, see app/sessionactor's timer pump) is
	// protected from being picked up again by a concurrent or later pump
	// tick before the actor handling it finishes. Not given an explicit
	// figure in the plan; chosen as 30s — comfortably longer than a
	// single actor's expected processing time for one timer, but short
	// enough that a genuinely crashed pod's claimed timer is retried
	// reasonably quickly.
	TimerClaimDuration time.Duration

	// A timer kind this binary does not know (§2; sessionactor's
	// DecideUnknownTimer). session_timers.name is TEXT, so a row can name a
	// kind that only a newer binary handles -- armed by a newer replica
	// during a rolling deploy -- or one nothing will ever handle again: a
	// kind left behind by a rollback past the change that introduced it, or
	// a retired one. The actor cannot tell the two apart, so it goes by the
	// time since the row was last armed: armed_at (migration 000153), which
	// every arm and re-arm sets and neither the pump's claim nor the backoff
	// moves, measured on the database's clock. A kind a newer binary keeps
	// re-arming therefore stays young however long ago it was first armed.
	// The three fields below and the ceiling they rest on are linked by
	// Validate, each with MinTimeoutMargin.

	// RollingDeployCeiling is how long a rolling deploy of the control plane
	// is assumed to run at most, from its first new pod to its last old
	// one: the window in which an older replica can claim a timer a newer
	// one armed. Nothing enforces it, and nothing in Kubernetes bounds it: a
	// Deployment's progressDeadlineSeconds (600 s by default;
	// deploy/control-plane/deployment.yaml sets none) bounds only the gap
	// between two progress events -- each new pod turning ready is one --
	// and a rollout past it is flagged, not stopped, while a paused one is
	// not timed at all. So it is an operational assumption the operator
	// keeps (docs/PRODUCTION_CHECKLIST.md, item 12): a rollout still running
	// past it is a failed deploy, to be finished or rolled back. What the
	// shipped manifest does bound is a rollout Kubernetes never flags: at
	// the default RollingUpdate (maxSurge 25% rounded up, maxUnavailable 25%
	// rounded down) its 2 replicas are replaced one pod at a time, each
	// turning ready within 600 s of the previous progress event, so within
	// 2 x 10 min plus an old pod's terminationGracePeriodSeconds (30 s by
	// default); internal/ops checks replicas x 600 s against this ceiling.
	// A larger fleet can take about replicas x 10 min without ever being
	// flagged, and keeps to the ceiling by its own means. Past it the cost
	// is bounded: a newer replica's timer claimed by an older pod waits up
	// to UnknownTimerBackoff instead of one claim window, and is deleted
	// only after UnknownTimerDeleteAfter of mixed versions. Not specified in
	// the plan; 30 minutes.
	RollingDeployCeiling time.Duration

	// UnknownTimerGrace is how long after its last arm a timer of a kind
	// this binary does not know is handled as it always was: left armed, so
	// the pump claims it again within one TimerClaimDuration. Past
	// RollingDeployCeiling, so a newer replica's timer claimed by an older
	// one during a deploy costs no more latency than one claim window. Not
	// specified in the plan; one hour, twice the ceiling.
	UnknownTimerGrace time.Duration

	// UnknownTimerBackoff is how far ahead such a timer is moved once its
	// last arm is older than UnknownTimerGrace, instead of every claim
	// window: each delivery wakes the session's actor, and past the grace
	// no deploy explains the kind. The move changes fires_at alone, so the
	// row keeps ageing. Each is logged at WARN with the kind's name and
	// counted (session_timer_unknown_kind_total). Validate keeps it above
	// TimerClaimDuration. Not specified in the plan; 10 minutes.
	UnknownTimerBackoff time.Duration

	// UnknownTimerDeleteAfter is the time since its last arm past which
	// such a timer is deleted, with a warning naming it: for that long
	// nothing that knows the kind has re-armed it. Until then the session's
	// status counts it as scheduled work (sessionactor.TimerCanCreateWork),
	// the safe direction. A day, counted from the last time a binary that
	// knows the kind re-armed it. A kind's lead -- how far ahead of its due
	// instant it is armed -- is the age it already has at its first
	// delivery, and the pump delivers only after the due instant, a pump
	// interval or a claim window later. So a kind armed with a lead of
	// about a day or more (UnknownTimerDeleteAfter less that delivery
	// delay) and first delivered by a binary that does not know it is
	// deleted at that delivery; with a lead of UnknownTimerGrace or more it
	// is backed off there. And a kind a newer binary keeps re-arming with a
	// lead L was last re-armed up to about L before a rollback strands it,
	// so it survives only about UnknownTimerDeleteAfter minus L after the
	// rollback -- a fixed redeploy the next day finds it only while L is
	// small. A Step adding a kind keeps its re-arm lead well under this
	// bound, ideally at most UnknownTimerGrace, or ships a down migration
	// that deletes its rows. Validate keeps it above UnknownTimerGrace. Not
	// specified in the plan; 24 hours.
	UnknownTimerDeleteAfter time.Duration

	// The durable dispatch trigger's retry after a failed evaluation (§2;
	// sessionactor's backOffDispatchTimer). A dispatch evaluation that
	// fails -- a read that errored, a rollout read that could not be made
	// -- rolls back the delete of the session's dispatch timer, and the
	// pump's claim alone would bring it back every TimerClaimDuration for
	// as long as the failure lasts, each delivery waking the session's
	// actor. So the actor moves the timer to now plus its age since its
	// first arm, held between these two bounds: the delay doubles with
	// each failed delivery. A prompt the sandbox never received counts as
	// such a failure, so a workflow step that re-queues itself is retried
	// on this schedule, not at every pump tick. A policy refusal (a repo
	// the cohort rollout does not admit, a substrate the provider cannot
	// give) is not retried at all: it ends the session's open turns.

	// DispatchRetryBackoff is the shortest such delay. Validate keeps it
	// above TimerClaimDuration, so a failing evaluation is never retried
	// at the claim cadence. Not specified in the plan; one minute.
	DispatchRetryBackoff time.Duration

	// DispatchRetryBackoffMax is the longest. Validate keeps it above
	// ActorIdleTTL, so that once the delay reaches it the session's actor
	// idles out between two tries, and above DispatchRetryBackoff. Not
	// specified in the plan; one hour.
	DispatchRetryBackoffMax time.Duration

	// The session actor's lock connection and hydration bound (§2, §5.1).
	// A replica holds every one of its actors' advisory locks on ONE
	// dedicated connection outside its query pool
	// (internal/app/sessionactor/lockholder.go), so hosting sessions never
	// takes a query connection. Unlike the fields above, the first three
	// are linked -- to each other and to TimerClaimDuration -- by
	// Validate, with no margin: they are a second apart at most, and each
	// link is an ordering, not a race; so are the server keepalives that
	// follow (their own comment). The values are not in the plan; they are
	// chosen, except the fourth's, which is pgxpool's.

	// ActorHydrateTimeout bounds one whole hydration (Registry.GetOrSpawn
	// for a session this replica does not yet host): the advisory lock,
	// the epoch bump and the three reads that load the actor's state,
	// including the wait of a caller that joined a hydration already in
	// flight for the same session. Past it, GetOrSpawn fails with the
	// retryable sessionactor.ErrActorUnavailable instead of waiting on a
	// saturated query pool. 2 s: a healthy hydration is five round trips,
	// milliseconds, and 2 s stays inside the shortest synchronous webhook
	// deadline on the paths that hydrate.
	//
	// It bounds waiting, not every statement a hydration has started: a
	// lock statement already in flight when the bound expires runs to its
	// own bound (ActorLockStatementTimeout) rather than being cut short --
	// cancelling a statement mid-flight breaks the connection, and with it
	// every other actor's lock -- and a hydration that fails then releases
	// its lock with one more statement, after waiting its turn on the lock
	// connection. So GetOrSpawn can return up to about this bound plus two
	// ActorLockStatementTimeouts, plus that turn, after it was called.
	//
	// It may be shorter than one host's connect_timeout. The lock
	// connection is never dialled under a hydration's bound: it is dialled
	// in the background, as the query pool dials, and a hydration only
	// waits for the dial within its bound. While a dial is still in flight
	// -- a first host that accepts and never answers, in a multi-host
	// URL -- hydrations fail fast with ErrActorUnavailable and the dial
	// goes on to the next host; the first hydration after it lands
	// succeeds.
	ActorHydrateTimeout time.Duration

	// ActorLockStatementTimeout bounds each statement on the lock
	// connection: lock, unlock, probe, and the two that ready a new
	// connection. A statement that finds the connection gone -- closed, a
	// network error, a FATAL or PANIC from the server, or this bound
	// overrun -- presumes it lost: it is closed, every actor locked under
	// it is stopped, and a new one is dialled. A server-side ERROR on a
	// live connection fails that statement only, except on an unlock,
	// where any error presumes the connection lost: the unlock's outcome is
	// unknown, and closing is the one release that is certain. It does not
	// bound the connect itself (ActorLockConnectAttemptTimeout). The
	// terminate a new connection runs after a loss waits for a backend to
	// end, so it runs under ActorLockOrphanTerminateWait plus this bound.
	// 1 s.
	ActorLockStatementTimeout time.Duration

	// ActorLockProbeInterval is how often the lock connection is probed
	// (Registry.RunLockProbe), and how often a dial that failed is
	// retried when no hydration asks for one sooner. It is roughly how
	// long a replica's actors can keep running after that replica has lost
	// their locks -- another replica may already hold them by then, and
	// only the epoch fence stops a stale actor's writes (§2). 10 s.
	ActorLockProbeInterval time.Duration

	// ActorLockConnectAttemptTimeout bounds each connect attempt of the lock
	// connection's dial -- pgx makes one per address of each host in the
	// database URL, covering the TCP connect, TLS and authentication -- when
	// the URL sets no connect_timeout. A URL that sets one keeps it, as the
	// query pool does. The query pool falls back to pgxpool's own 2 minutes
	// (pgx v5.10.0, pgxpool/pool.go), but it dials one connection per
	// acquire, while the lock connection has one dial in flight that every
	// hydration on the replica waits for: a dial started while the network
	// drops packets silently -- after a loss found during a partition -- sits
	// in the kernel's SYN retransmission backoff, and after the heal it would
	// connect only at the next retransmission, up to about a minute later,
	// every hydration failing with ErrActorUnavailable meanwhile. Bounded,
	// the attempt ends within this timeout of its start, and the next
	// hydration or probe tick dials afresh; a host that accepts and never
	// answers is passed after it too. Validate keeps it below
	// ActorLockProbeInterval, with no margin, so an attempt never spans two
	// probe ticks: once a partition heals, a hydration finds the lock
	// connection within this timeout, and the probe alone brings it back
	// within this timeout plus one interval (one address; each further
	// address adds one attempt). A healthy connect takes milliseconds; a
	// server slow to accept connections, such as a serverless database waking
	// up, calls for a connect_timeout in the URL. 5 s: chosen.
	ActorLockConnectAttemptTimeout time.Duration

	// ActorLockOrphanTerminateWait is how long the first lock connection
	// dialled after a loss waits for the lost connection's backend to end,
	// once it has signalled it to (terminateOrphan in
	// internal/app/sessionactor/lockholder.go), before it installs itself.
	// A backend releases its advisory locks only as it exits, and a
	// terminate that does not wait returns as soon as the signal is sent:
	// installed then, the new connection could answer the first hydration
	// after it that a session the orphan held is still locked elsewhere --
	// ErrSessionActorElsewhere, which the timer pump skips until the timer's
	// claim expires. Postgres waits through pg_terminate_backend's timeout,
	// which exists from Postgres 14 on, older than the floor boot refuses
	// below (MinPostgresServerVersionNum). A backend still there when the wait runs out is
	// logged, and the connection installed anyway: that backend's sessions
	// then wait for it to end, or for the server's keepalives
	// (ActorLockServerReapTime). The terminate's statement runs under this
	// wait plus ActorLockStatementTimeout, so the wait never overruns it.
	// Postgres looks for the backend's end every 100 ms, from the moment it
	// signals it, and not after the last step: a wait of 100 ms or less sees
	// only a backend that had already ended.
	//
	// Validate keeps it positive -- 0 asks the server not to wait -- in
	// whole milliseconds, the unit the server reads (below one, the value
	// would reach it as 0), and below ActorHydrateTimeout, with no margin:
	// hydrations wait for a dial within their own bound, so a wait that
	// reached it would fail the very hydration it exists for, while every
	// other session waited too. 1 s: chosen.
	ActorLockOrphanTerminateWait time.Duration

	// ActorLockServerKeepaliveIdle, ActorLockServerKeepaliveInterval and
	// ActorLockServerKeepaliveCount are the TCP keepalives every lock
	// connection asks Postgres to apply to the SERVER's end of it
	// (tcp_keepalives_idle, tcp_keepalives_interval and
	// tcp_keepalives_count), and ActorLockServerReapTime -- idle plus
	// interval times count -- is the tcp_user_timeout it asks for beside
	// them. A backend keeps its advisory locks until its session ends, and
	// the server ends the session of a client that vanished without a word
	// -- a network partition that outlasts TCP's retransmission of the
	// close, or the replica's host lost -- only when its own keepalives
	// give up: after more than two hours at Postgres's defaults, during
	// which no replica can host any session the lost lock connection held.
	// With these the server reaps such a backend within
	// ActorLockServerReapTime of the last byte it received: the keepalives
	// on an idle connection, the user timeout on one that was waiting for
	// an acknowledgement when the network failed. A replica that comes back
	// does not wait for that: its next lock connection terminates the
	// backend (internal/app/sessionactor/lockholder.go). These override any
	// value the database URL sets, for the lock connection only. Behind a
	// session-mode pooler they guard the pooler's connection to the server,
	// not the replica's to the pooler; the pooler's own client keepalives
	// and TCP user timeout guard that one, and both the keepalives' reap
	// time and the user timeout must lie between the same two bounds as
	// this one, for the same reasons: a pooler that drops a client resets
	// its backend, releasing its locks. The pooler needs the user timeout
	// for the same reason as the server: Linux sends no keepalive probe
	// while data it sent is unacknowledged, so a replica lost while a reply
	// to it was in flight is otherwise dropped only when TCP's
	// retransmissions give up -- about 15 minutes at Linux's defaults.
	// Validate cannot see the pooler's settings, so
	// docs/PRODUCTION_CHECKLIST.md, item 10, states them.
	//
	// Validate places the reap time between two bounds, with no margin.
	// Above ActorLockProbeInterval + ActorLockStatementTimeout: a replica
	// cut off from the server finds the loss and stops its actors before
	// the server can release their locks to another replica. Below
	// TimerClaimDuration: while the orphaned backend holds a session, every
	// replica's timer pump skips that session's timers as owned elsewhere
	// and leaves them claimed; each comes back when its claim expires, by
	// which time the backend is gone, so the first retry delivers it.
	// ActorIdleTTL is not the bound: it is how long an idle actor stays
	// hosted, not how long a session may go unhostable, and what waits on
	// the latter is the timer pump's retry. Postgres reads the first two in
	// whole seconds, so Validate refuses a fraction of one: below a second
	// the value would reach the server as 0, the system default. Every value
	// must be positive, for the same reason. 10 s, 5 s and 3, a reap time
	// of 25 s: chosen.
	ActorLockServerKeepaliveIdle     time.Duration
	ActorLockServerKeepaliveInterval time.Duration
	ActorLockServerKeepaliveCount    int

	// --- §6.4 standalone additions: no ordering relationship with
	// either invariant chain above (or with any prior Step's standalone
	// additions), so — per those additions' own precedent — plain fields
	// with sensible defaults, not wired into a fake invariant link.

	// HookTimeout is the max wall-clock time a single boot hook
	// (setup.sh/start.sh, §6.4) may run before sandbox-agent kills it. Not
	// specified in the plan; chosen generously as 10min since setup.sh may
	// install dependencies.
	HookTimeout time.Duration

	// ProcessStopGracePeriod is the grace period between SIGTERM and
	// SIGKILL when sandbox-agent's supervisor (internal/sandboxagent/
	// supervisor) stops one supervised process group. Not specified in the
	// plan; chosen as 10s — matches the existing, unrelated
	// ShutdownGracePeriod's own value (control-plane's own HTTP graceful
	// shutdown) only by coincidence; this is a distinct field for a
	// distinct subsystem, never reused across the two.
	ProcessStopGracePeriod time.Duration

	// ProcessOutputWaitDelay bounds how long sandbox-agent's supervisor
	// waits, once a process it started under another uid's credential (the
	// agent runtime's, technical plan §30.5) has exited, for that
	// process's captured stdout and stderr to close
	// (exec.Cmd.WaitDelay): past it, the supervisor closes them itself and
	// the process's result carries exec.ErrWaitDelay. A process run as the
	// runtime runs the runtime's own configuration (a git filter, a
	// fsmonitor or alternate-refs command), which can start a descendant
	// in a session of its own that keeps the output open; without this
	// bound the wait, and every step built on it, lasts as long as that
	// descendant. Not specified in the plan; chosen as 2s: a process's own
	// output is closed the moment it exits, so anything still holding it
	// two seconds later is such a descendant. Strictly below
	// ProcessStopGracePeriod, so a stop that kills the process sees it
	// reaped within its own grace.
	ProcessOutputWaitDelay time.Duration

	// ProcessGroupPollInterval is how often sandbox-agent's supervisor
	// asks the kernel, while it stops a process group whose leader has
	// already exited, whether the group still exists, so the stop ends with
	// its last member rather than with its whole grace. Not specified in
	// the plan; chosen as 10ms: each look is one signal 0. Strictly below
	// ProcessStopGracePeriod.
	ProcessGroupPollInterval time.Duration

	// SupervisorShutdownTimeout is the outer bound across ALL of
	// sandbox-agent's supervised processes during its own bounded
	// shutdown (Supervisor.StopAll), distinct from the per-process
	// ProcessStopGracePeriod above — this is the ceiling for StopAll as a
	// whole, not for any single process within it. Not specified in the
	// plan; chosen as 30s.
	SupervisorShutdownTimeout time.Duration

	// RepoSHADiscoveryTimeout bounds each individual `git -C <dir>
	// rev-parse HEAD` call sandbox-agent's boot-fingerprint assembly
	// (internal/sandboxagent/boot.DiscoverRepoSHAs) makes per repo — a
	// very minor, sub-second local git-plumbing call with no natural
	// existing Timeouts field. Not specified in the plan; chosen as 5s.
	RepoSHADiscoveryTimeout time.Duration

	// --- §14.2 standalone additions: no ordering relationship with
	// either invariant chain above (or with any prior Step's standalone
	// additions), so — per those additions' own precedent — plain fields
	// with sensible defaults, not wired into a fake invariant link.

	// ServiceReadinessTimeout bounds how long
	// internal/sandboxagent/services.Run waits for ONE declared
	// services.yml service (§14.2) to become ready (port dial or HTTP
	// health check succeeding) before giving up on it (PhaseTimeout). Not
	// specified in the plan; chosen as 30s — generous enough for a
	// typical dev-server/mock-server cold start without being so long
	// that a primary service's timeout stalls the whole boot sequence
	// for an unreasonable time.
	ServiceReadinessTimeout time.Duration

	// ServiceReadinessPollInterval is how often
	// internal/sandboxagent/services.Run retries a service's readiness
	// check while waiting. Not specified in the plan; chosen as 250ms —
	// frequent enough that readiness is detected promptly relative to
	// ServiceReadinessTimeout's 30s budget, without hammering the port/
	// health endpoint.
	ServiceReadinessPollInterval time.Duration

	// --- §6.4 standalone additions: no ordering relationship with
	// either invariant chain above (or with any prior Step's standalone
	// additions), so — per those additions' own precedent — plain fields
	// with sensible defaults, not wired into a fake invariant link.

	// RepoCloneTimeout bounds each step of a cold boot's clone
	// (internal/sandboxagent/gitclone.CloneAll) before sandbox-agent
	// kills it: the fetch of the whole history into the private store,
	// its publish into the runtime's repository, and each local step
	// after them. It bounds one push whole too (cmd/sandbox-agent's
	// pushFromStore): the read of the branch into the private store, the
	// `git push`, and the publish of its tracking ref. Not specified in the plan; chosen generously as 5m
	// since a large repo's initial clone can be slow.
	RepoCloneTimeout time.Duration

	// CredentialFetchTimeout bounds a single credential-helper call to CP
	// (internal/sandboxagent/credentials.CPClient.Fetch) minting a fresh
	// git credential. Not specified in the plan; chosen as 10s — a
	// lightweight mint call, not a large data transfer.
	CredentialFetchTimeout time.Duration

	// CredentialExpiryBuffer is the credential-helper's cache staleness
	// buffer (§5.2, explicit: "caches to disk with flock, 5-min expiry
	// buffer"): a cached credential within this buffer of its own
	// ExpiresAt is treated as already stale, never handed back as-is.
	CredentialExpiryBuffer time.Duration

	// ProviderCredentialFetchTimeout ("provider credential
	// injection", §25.1/§25.3) bounds a single attempt at CP's
	// /sessions/{id}/provider-credentials delivery endpoint
	// (internal/sandboxagent/credentials.CPClient.FetchProviderCredentials),
	// tried up to ProviderCredentialFetchMaxAttempts times at `opencode
	// serve` spawn time (internal/sandboxagent/opencodeproc.Spawn's own
	// caller, cmd/sandbox-agent/main.go) and before each pi turn
	// (cmd/sandbox-agent/piruntime.go). Not specified in the plan; chosen the
	// SAME as CredentialFetchTimeout's own 10s ("a lightweight mint call,
	// not a large data transfer") -- this call resolves and decrypts at
	// most 3 rows server-side, comparably lightweight. Deliberately its
	// own field, not a reuse of CredentialFetchTimeout: the two calls hit
	// different CP endpoints for a different secret class, and §25.1's
	// own "in-memory-only fetch, no disk cache" design (unlike the SCM
	// credential-helper's own flock'd disk cache) means this timeout has
	// no CredentialExpiryBuffer-shaped sibling of its own -- a failed
	// fetch here is a best-effort miss at spawn time, not a stale-cache
	// question.
	ProviderCredentialFetchTimeout time.Duration

	// ProviderCredentialFetchMaxAttempts/ProviderCredentialFetchRetryBaseDelay/
	// ProviderCredentialFetchRetryMaxDelay mirror
	// SandboxSecretFetchMaxAttempts/SandboxSecretFetchRetryBaseDelay/
	// SandboxSecretFetchRetryMaxDelay's own shape and values, for
	// cmd/sandbox-agent's fetchResolvedProviderCredentials: a transport
	// error or a 5xx is retried, a 401/403/404/410 is not
	// (classifyDeliveryFetchError). The delivery answers 500 when it
	// cannot record the credential it would serve (technical plan §52.4,
	// the served credential), so a single attempt would leave a whole gen
	// without its key over one failed write. Worst case 3x10s+2x2s = 34s,
	// counted with the other boot-time fetches against FirstConnectBudget
	// (TestDefaultTimeouts_SandboxSecretAndOpenCodeConfigFetchWorstCaseTimingBudget).
	ProviderCredentialFetchMaxAttempts    int
	ProviderCredentialFetchRetryBaseDelay time.Duration
	ProviderCredentialFetchRetryMaxDelay  time.Duration

	// --- §6.1 standalone additions: no ordering relationship with
	// either invariant chain above (or with any prior Step's standalone
	// additions), so — per those additions' own precedent — plain fields
	// with sensible defaults, not wired into a fake invariant link.

	// SandboxWSHeartbeatInterval is how often
	// internal/sandboxagent/wsbridge.Bridge sends a "heartbeat" event over
	// the sandbox WS connection. §6.1 gives this explicitly: "heartbeat
	// (30s, ...)" — unlike the other three fields in this group, this one
	// is not invented.
	SandboxWSHeartbeatInterval time.Duration

	// SandboxWSDialTimeout bounds a single sandbox-WS connect attempt
	// (internal/sandboxagent/wsbridge.Bridge.Run's call to
	// websocket.Dial). Not specified in the plan; chosen as 15s — generous
	// for a handshake round trip without letting one stuck attempt stall
	// the reconnect loop for long.
	SandboxWSDialTimeout time.Duration

	// SandboxWSReconnectMinBackoff is the initial (and floor) backoff
	// between sandbox-WS reconnect attempts after a non-fatal connect
	// failure (§6.1: "else exponential-backoff reconnect"). Not specified
	// in the plan; chosen as 1s.
	SandboxWSReconnectMinBackoff time.Duration

	// SandboxWSReconnectMaxBackoff is the ceiling the exponential backoff
	// above is capped at. Not specified in the plan; chosen as 30s.
	SandboxWSReconnectMaxBackoff time.Duration

	// --- §7 standalone additions: no ordering relationship with
	// either invariant chain above (or with any prior Step's standalone
	// additions), so — per those additions' own precedent — plain fields
	// with sensible defaults, not wired into a fake invariant link.
	// SSEInactivityTimeout (Chain A, already above) is deliberately REUSED
	// for the OpenCode adapter's own SSE-inactivity fallback (§7) rather
	// than duplicated here — it already exists specifically for this.

	// OpenCodeReadinessTimeout bounds how long
	// internal/sandboxagent/opencodeproc waits for a freshly-spawned
	// `opencode serve` process to report healthy (GET /api/health) before
	// giving up. Not specified in the plan; chosen as 30s — OpenCode's own
	// startup may need to initialize providers/plugins, generous by the
	// same reasoning as ServiceReadinessTimeout above.
	OpenCodeReadinessTimeout time.Duration

	// OpenCodeReadinessPollInterval is how often
	// internal/sandboxagent/opencodeproc retries the health check while
	// waiting. Not specified in the plan; chosen as 250ms, matching
	// ServiceReadinessPollInterval's own precedent exactly.
	OpenCodeReadinessPollInterval time.Duration

	// --- pi's closed spawn (technical plan §45.3): standalone
	// fields with no ordering relationship to any chain above, so plain
	// fields with chosen defaults and no Validate link, as the OpenCode
	// pair just above. internal/sandboxagent/piproc reads all four.

	// PiVersionCheckTimeout bounds each of the two version runs
	// internal/sandboxagent/piproc makes before it starts pi (`node
	// --version`, then pi's own `--version`). Not specified; chosen as 10s:
	// each run prints one line and exits.
	PiVersionCheckTimeout time.Duration

	// PiReadinessTimeout bounds how long internal/sandboxagent/piproc waits
	// for a freshly started pi to answer its first `get_state` over RPC.
	// Not specified; chosen as 30s, matching OpenCodeReadinessTimeout.
	PiReadinessTimeout time.Duration

	// PiRPCCommandTimeout bounds each RPC command
	// internal/sandboxagent/piproc sends pi and waits on (`set_model`,
	// `set_thinking_level`, `get_state`, ...). Not specified; chosen as 15s:
	// none of them reaches a provider.
	PiRPCCommandTimeout time.Duration

	// PiStopGrace is how long internal/sandboxagent/piproc's Stop waits after
	// sending SIGTERM to pi's process group before it sends SIGKILL, whatever
	// the caller's context says, so pi's own handler can kill the process
	// groups of the commands it started; pi's stdin is closed once it has exited, and the same bound
	// caps the final read of its output. A rotation waits for the exit
	// before the next spawn. Not specified; chosen as 10s.
	PiStopGrace time.Duration

	// PiLeftoverSweepTimeout bounds the sweep each pi process's own child
	// subreaper runs once pi has exited (internal/sandboxagent/piproc's
	// reaper, technical plan §45.3): it kills its direct children, the
	// commands pi started that outlived it, and reaps them until none is
	// left. A process stuck in an uninterruptible sleep past it is left
	// behind and counted. Not specified; chosen as 5s: SIGKILL needs no
	// cooperation, so only such a process takes long.
	PiLeftoverSweepTimeout time.Duration

	// PiReaperExitTimeout is how long internal/sandboxagent/piproc's Stop
	// waits for a pi process's reaper to exit after SIGTERM before it
	// SIGKILLs the reaper as a last resort: the reaper forwards SIGTERM to
	// pi's process group, waits PiStopGrace, SIGKILLs it, then sweeps for
	// up to PiLeftoverSweepTimeout. Validate keeps it strictly above the
	// sum, with no margin: these values are seconds apart, far below
	// MinTimeoutMargin, and the link orders a reaper's own steps. Not
	// specified; chosen as 20s, 5s above the sum.
	PiReaperExitTimeout time.Duration

	// PiSweepPause is how long a pi process's reaper pauses between two
	// rounds of its sweep that reaped nothing, for a child it killed to
	// die. Not a timeout: the sweep's bound is PiLeftoverSweepTimeout, and
	// Validate keeps the pause positive and strictly below it, so a sweep
	// always gets more than one round. Not specified; chosen as 10ms:
	// SIGKILL takes effect at once, and the pause only keeps the round
	// from spinning.
	PiSweepPause time.Duration

	// PiZombieReapInterval is how often a pi process's reaper reaps the
	// commands reparented to it that exited while pi still runs: each is
	// a zombie, holding only a process table entry, until then. Not a
	// timeout: nothing waits on it. Validate keeps it positive (a ticker
	// panics otherwise) and strictly below PiReaperExitTimeout, so a
	// reaper whose sweep is running is never mistaken for a stuck one by
	// a reaping round alone. Not specified; chosen as 1s.
	PiZombieReapInterval time.Duration

	// PiSubAgentDrainTimeout bounds how long a pi turn's execution_complete
	// waits for every sub-agent process of the turn to exit
	// (internal/adapters/outbound/pi, docs/DECISIONS.md): each is cancelled
	// and stopped through its reaper, which piproc's Stop waits
	// PiReaperExitTimeout for. A sub-agent still running at the bound has
	// its reaper's process group killed, and the spend it reported is
	// recorded, unpriced where its message never ended, before the turn's
	// end. Validate keeps it strictly above PiReaperExitTimeout, with no
	// margin, on that field's precedent: the link orders one turn's own
	// steps, seconds apart.
	//
	// Validate also keeps it at or below StopGrace, the window the control
	// plane gives a stopped turn before it cancels the turn itself and
	// retires its gen. The drain starts only once the stop has reached
	// the sandbox and the turn's primary has ended, so even within the link
	// a drain that runs to its bound (a sub-agent whose process tree
	// survives its stop: an uninterruptible sleep, a stuck leftover) ends
	// the turn after stop_requested_at plus StopGrace; the control plane's
	// cancel-and-retire is then the fallback, and the late sub_task_finish
	// is dropped by the gen fence, the same exposure as a primary whose own
	// stop hangs. The link keeps that overshoot to the stop's own latency,
	// never a configured amount. Equal is allowed and shipped: a shorter
	// drain would race the sub-agent's own orderly stop (its abort, bounded
	// by PiRPCCommandTimeout, then its reaper's PiStopGrace and sweep), and
	// a kill leaves its leftovers unswept. Not specified; chosen as 30s.
	PiSubAgentDrainTimeout time.Duration

	// --- §3.2 standalone additions: no ordering relationship with
	// either invariant chain above (or with any prior Step's standalone
	// additions), so — per those additions' own precedent — a plain field
	// with a sensible default, not wired into a fake invariant link.

	// SandboxEventAckTimeout bounds how long
	// internal/adapters/inbound/wshub's read loop waits for the session
	// actor's own reply (via the per-message SandboxEvent.Reply channel,
	// internal/app/sessionactor) on ONE inbound sandbox-WS event before
	// giving up on acking THAT message and moving on to the next frame.
	// Not specified in the plan; chosen as 5s — generous relative to a
	// single Postgres transaction (the actor's own handleSandboxEvent),
	// small relative to SandboxWSHeartbeatInterval's 30s so a lost/slow
	// ack is noticed and abandoned well before the sandbox-agent's own
	// heartbeat cadence would otherwise mask it.
	SandboxEventAckTimeout time.Duration

	// --- §6.2 standalone additions: no ordering relationship with
	// either invariant chain above (or with any prior Step's standalone
	// additions), so — per those additions' own precedent — plain fields
	// with sensible defaults, not wired into a fake invariant link.

	// ClientSubscribeTimeout bounds how long internal/adapters/inbound/
	// wshub's client-WS handshake waits for the browser's first inbound
	// message (the subscribe{token, clientId} frame) before closing the
	// connection with code 4001 ("re-auth required"). §6.2 gives this
	// explicitly: "subscribe{token, clientId} within 30s".
	ClientSubscribeTimeout time.Duration

	// WSTokenTTL is how long a minted ws-token (internal/platform.
	// GenerateToken, POST /api/sessions/:id/ws-token) remains valid before
	// the client hub's own subscribe-time verification rejects it with
	// close code 4002 ("token expired"). §6.2 (amended): a client mints one
	// right before each connection, and the token's only use is that
	// connection's subscribe frame, so it only has to outlive
	// ClientSubscribeTimeout and the delay between the mint and the dial.
	// Chosen as 2 minutes (it was 24h). Validate requires it to exceed
	// ClientSubscribeTimeout by MinTimeoutMargin, so a token minted just
	// before dialling cannot expire while the server may still wait for
	// its subscribe frame. An open socket's right to go on is not the
	// token's lifetime but the read check it repeats every
	// ClientWSAccessRecheckInterval.
	WSTokenTTL time.Duration

	// --- §13.1 standalone additions: no ordering relationship with
	// either invariant chain above (or with any prior Step's standalone
	// additions), so — per those additions' own precedent — plain fields
	// with sensible defaults, not wired into a fake invariant link.

	// OAuthStateTTL is how long the short-lived narvi_oauth_state cookie
	// (internal/adapters/inbound/auth's own login handler, §13.1) remains
	// valid before the CSRF-protection state value it carries is
	// considered expired (enforced by the cookie's own MaxAge/Expires, so
	// an abandoned login attempt's browser simply stops sending it). Not
	// specified in the plan; chosen as 10min — generous for a real browser
	// round-trip to GitHub and back, short enough that an abandoned login
	// attempt's own state cookie doesn't linger.
	OAuthStateTTL time.Duration

	// UserSessionTTL is how long a minted user-session (internal/platform.
	// GenerateToken, the narvi_auth_session cookie, §13.1) remains valid
	// before internal/adapters/inbound/auth's own Middleware rejects it.
	// Not specified in the plan; chosen as 30 days — a fairly standard
	// "stay signed in" web-app session length given GitHub itself is the
	// re-authentication backstop and no MFA/step-up flow exists to shorten
	// it for.
	UserSessionTTL time.Duration

	// --- §9.3 standalone additions ("e2e happy path"): no ordering
	// relationship with either invariant chain above (or with any prior
	// Step's standalone additions), so — per those additions' own
	// precedent — plain fields with sensible defaults, not wired into a
	// fake invariant link.

	// SandboxCommandSendTimeout bounds one internal/app/ports.
	// SandboxCommander.SendCommand write (internal/adapters/inbound/
	// wshub's own SandboxRegistry) -- generous for a single WS frame
	// write, small enough that a genuinely-dead connection is noticed
	// promptly. Not specified in the plan; chosen as 10s.
	SandboxCommandSendTimeout time.Duration

	// ScmCredentialTTL is the expiry window internal/adapters/inbound/
	// httpapi's scm-credentials endpoint mints for each credential it
	// hands back. §5.2 gives the SANDBOX-side cache's own staleness
	// buffer explicitly ("5-min expiry buffer") — this is a DIFFERENT
	// concept: the server-minted credential's own lifetime, which must
	// comfortably exceed a single push operation's realistic duration
	// plus that 5-min sandbox-side cache buffer. Not specified in the
	// plan; chosen as 15min.
	ScmCredentialTTL time.Duration

	// GitPushProxyTimeout bounds one request the control plane's push
	// endpoint (internal/adapters/inbound/httpapi's gitpush.go, technical
	// plan §30.4) makes to the code host's git smart-HTTP service on a
	// sandbox's behalf: the ref advertisement, or the push itself, its
	// pack streamed through. The sandbox's own `git push` is bounded by
	// RepoCloneTimeout, so the agent decides when a push is too slow, and a
	// client that gives up cancels the code host request through the
	// request's context; this is the backstop for a code host that stops
	// answering while the client still waits. Validate keeps it at least
	// MinTimeoutMargin above RepoCloneTimeout, so it never cuts a push the
	// agent would still wait for. Read only by gitpush.go. Not specified in
	// the plan; chosen as 5m30s.
	GitPushProxyTimeout time.Duration

	// GitPushCommandSectionTimeout bounds how long the push endpoint
	// (gitpush.go, technical plan §30.4) waits, once a push's request has
	// passed its checks, for the request's command section -- the few
	// pkt-lines naming the ref update, which git writes at once, before the
	// pack. The endpoint decides on the section and runs every check again
	// before it forwards anything, so a request held open is refused on
	// facts read late rather than forwarded on facts read early; this
	// bound keeps the section itself from being trickled in over minutes.
	// After the second check the read is bounded by GitPushProxyTimeout.
	// Validate keeps it positive and at least MinTimeoutMargin below
	// GitPushProxyTimeout. Read only by gitpush.go. Not specified in the
	// plan; chosen as 30s, a generous wait for a few hundred bytes.
	GitPushCommandSectionTimeout time.Duration

	// PRCreateTimeout bounds a single internal/app/ports.SourceControl.
	// CreatePR call (internal/adapters/outbound/githubapi's own real POST
	// to api.github.com, called by app/sessionactor's own
	// createPRBestEffort, pushpr.go) -- a genuine outbound network call
	// that must never run against the actor's own long-lived lifecycle
	// context unbounded. Not specified in the plan; chosen as 30s,
	// generous for a single GitHub REST API POST.
	PRCreateTimeout time.Duration

	// --- Audit-remediation (outbound-adapters lens, turn-completion
	// batch) standalone additions: no ordering relationship with either
	// invariant chain above (or with any prior Step's standalone
	// additions), so -- per those additions' own precedent -- plain
	// fields with sensible defaults, not wired into a fake invariant
	// link.

	// OpenCodeSSEReconnectInterval is how long
	// internal/adapters/outbound/opencode.Adapter.runEventLoop waits
	// before retrying a dropped persistent GET /event connection.
	// Deliberately much shorter than SSEInactivityTimeout so a dropped
	// connection has a real chance to reconnect well before any per-turn
	// SSE-inactivity fallback finalizes a turn based on stale silence --
	// fixes a confirmed audit finding where reusing SSEInactivityTimeout
	// itself as the reconnect delay made reconnection structurally
	// unable to ever win that race. Not specified in the plan; chosen as
	// 2s.
	OpenCodeSSEReconnectInterval time.Duration

	// OpenCodeRequestTimeout bounds every internal/adapters/outbound/
	// opencode.Adapter.doJSON-routed HTTP call (session resolution, model
	// catalog, prompt_async, abort, and the final-message-fetch fallback)
	// via a per-request context.WithTimeout wrap -- deliberately NOT
	// applied to the adapter's own persistent GET /event connection
	// (connectAndConsume), which is intentionally long-lived for the
	// adapter's whole lifetime. Generous enough for a legitimately slow
	// catalog/message-list response, bounded so a hung TCP connection can
	// never wedge a turn indefinitely -- most critically for the
	// SSE-inactivity fallback's own final-message fetch, which is called
	// exactly when a turn already looks stuck and must never itself be
	// able to hang forever. Not specified in the plan; chosen as 30s.
	OpenCodeRequestTimeout time.Duration

	// --- §7.2 standalone addition ("OpenCode adapter: context-overflow
	// compaction retry", §7.2): no ordering relationship with either
	// invariant chain above (or with any prior Step's standalone
	// additions), so -- per those additions' own precedent -- a plain
	// field with a sensible default, not wired into a fake invariant link.

	// OpenCodeSummarizeTimeout bounds internal/adapters/outbound/
	// opencode.Adapter.forceCompaction's own POST /session/{id}/summarize
	// call specifically -- via doJSONTimeout (client.go), NOT the shared
	// a.requestTimeout/OpenCodeRequestTimeout above, which this Step's own
	// live investigation found would otherwise silently cap it: doJSON's
	// context.WithTimeout(ctx, a.requestTimeout) wrap always takes the
	// SHORTER of the caller's own ctx deadline and a.requestTimeout,
	// regardless of what the call actually needs. Not specified in the
	// plan; chosen generously as 120s -- mirroring HookTimeout's own "not
	// specified in the plan; chosen generously" convention above, since
	// the concrete cost of a real /summarize call against a large,
	// genuinely-overflowed context is unknown: this Step's own real,
	// live-verified /summarize call (a small conversation, §7.2's own
	// research pass) completed in ~2s, but a large real-world context
	// that actually triggered a ContextOverflowError in the first place
	// could plausibly take far longer (40-90s), and OpenCodeRequestTimeout's
	// own 30s default is sized for ordinary session/catalog/message-list
	// calls, not a single non-streaming AI summarization pass. A dedicated
	// field (rather than reusing OpenCodeRequestTimeout) is what actually
	// makes it possible to give this ONE call site a different, more
	// generous bound at all.
	OpenCodeSummarizeTimeout time.Duration

	// --- Standalone addition ("OpenCode adapter: typed transient-error
	// retry"): no ordering relationship with either invariant chain above
	// (or with any prior Step's standalone additions), so -- per those
	// additions' own precedent -- a plain field with a sensible default,
	// not wired into a fake invariant link.

	// OpenCodeTransientRetryBackoff bounds internal/adapters/outbound/
	// opencode.Adapter.attemptTransientRetry's own wait before re-dispatching
	// the same prompt after a first-time transient APIError (OpenCode's own
	// typed isRetryable verdict, isTransientAPIError in that package's
	// outcome.go) -- reusing the SAME at-most-one-retry-per-turn latch
	// OpenCodeSummarizeTimeout's own §7.2 compaction retry already
	// established (ts.compacting/ts.compactionAttempted, turn.go), but this
	// failure class needs a WAIT of its own first: unlike a context
	// overflow (where forceCompaction IS the recovery action), a transient
	// provider blip (a 429/529-shaped response, per OpenCode's own
	// corroborating statusCode) is generally still likely to fail again
	// near-instantly without a short pause first -- immediately hammering
	// an overloaded or rate-limited provider a second time is not a
	// meaningfully different attempt from the first. Not specified in the
	// plan; chosen as 2s -- short enough that a genuinely transient blip's
	// own real-world recovery window (a rate-limit window resetting, a
	// brief provider-side overload clearing) has already plausibly passed
	// by the time this adapter retries, without adding a perceptible delay
	// to a turn that already failed once and is worth resolving promptly;
	// deliberately NOT as large as OpenCodeSummarizeTimeout's own 120s
	// (that field bounds a genuinely slow HTTP call this adapter must
	// WAIT OUT; this field is a deliberately-chosen pause this adapter
	// itself inserts, an entirely different kind of duration).
	OpenCodeTransientRetryBackoff time.Duration

	// SetupRerunRetryBackoff is the pause sandbox-agent inserts before its
	// ONE retry of a failed full `setup.sh` rerun (§19.6's "retry the
	// install on transient failure, then warn -- never fail the boot on
	// it"). Deliberately its own field rather than a reuse of
	// OpenCodeTransientRetryBackoff above, even though both are "one short
	// pause before one retry": the two bound genuinely different
	// operations whose constraints can diverge. That one paces a retry
	// inside a live turn, where added delay is felt directly by a waiting
	// human; this one paces a package-registry reinstall inside the boot
	// sequence, which has its own separate overall budget and a slower,
	// network-bound failure profile. Tuning one for turn latency must
	// never silently retime the other's boot behaviour -- the same reason
	// ProcessStopGracePeriod and SupervisorShutdownTimeout stay distinct.
	SetupRerunRetryBackoff time.Duration

	// --- Audit-remediation (inbound-hygiene lens, WS/REST hygiene batch)
	// standalone additions: no ordering relationship with either
	// invariant chain above (or with any prior Step's standalone
	// additions), so -- per those additions' own precedent -- plain
	// fields with sensible defaults, not wired into a fake invariant
	// link.

	// ClientWSPingInterval is how often internal/adapters/inbound/wshub's
	// client-WS handler (client.go, NewClientHandler) sends a real,
	// server-initiated websocket ping to a subscribed browser connection
	// and waits (bounded by this SAME duration) for the peer's pong --
	// the genuine liveness check for a client connection that only ever
	// passively watches live broadcasts and so never itself sends an
	// application frame. A Ping that goes unanswered proves the
	// connection is genuinely unresponsive, closed with custom code 4003
	// ("idle timeout"). Not specified in the plan; chosen as 30s,
	// matching SandboxWSHeartbeatInterval's own existing cadence
	// precedent (§6.1) for the analogous sandbox-side mechanism.
	ClientWSPingInterval time.Duration

	// ClientWSAccessRecheckInterval is how often internal/adapters/inbound/
	// wshub's client-WS handler (client.go, recheckClientAccessLoop) reads
	// again, for each open socket, whether its subscriber may still read
	// the session (§6.2, §13.3; actorauthz.AuthorizeSessionRead, the check
	// the socket made at subscribe): the user exists and is not disabled,
	// its role holds view_sessions, the session exists. A "no" closes the
	// socket 4001, a check that cannot be made closes it 1011. The checks
	// start when the connection is registered, before the subscribed reply
	// is written. Each check is bounded by this same duration, as
	// ClientWSPingInterval bounds its ping, so a socket whose subscriber
	// loses access at T is sent nothing read or broadcast after T plus
	// twice this interval (about one interval in the usual case): a frame
	// already being written may finish first, and when a client that
	// stopped reading holds it back, the close drops the connection after
	// coder/websocket's 5s close-write limit. Each replica re-reads
	// Postgres for the sockets it holds, so the bound needs no
	// cross-replica fan-out. Not specified in the plan; chosen as 60s: two
	// primary-key reads per socket per minute. Validate requires it to be
	// positive: time.NewTicker panics at zero, inside a per-connection
	// goroutine.
	ClientWSAccessRecheckInterval time.Duration

	// ClientFetchHistoryMinInterval is the minimum time internal/adapters/
	// inbound/wshub's client-WS read loop (client.go, readClientLoop)
	// requires between two successive fetch_history requests it actually
	// processes on one connection -- each processed request runs a real
	// Postgres page read (events.ListPageForSession), so this bounds how often a
	// single connection can trigger one, independent of the connection's
	// own liveness. A fetch_history frame arriving before this interval
	// has elapsed since the last one was processed is logged and dropped;
	// the connection stays open. Not specified in the plan; chosen as
	// 250ms -- generous for any real pagination UI (up to 4 requests/sec)
	// while preventing a tight-loop hammer.
	ClientFetchHistoryMinInterval time.Duration

	// --- Audit-remediation (outbound-adapters lens, config/platform-
	// hardening batch) standalone addition: no ordering relationship with
	// either invariant chain above (or with any prior batch's standalone
	// additions), so -- per those additions' own precedent -- a plain
	// field with a sensible default, not wired into a fake invariant link.

	// ExpiredCredentialCleanupInterval is how often
	// internal/adapters/outbound/postgres.RunExpiredTokenCleanup ticks,
	// deleting ws_tokens/user_sessions rows whose expires_at has already
	// passed (migrations/000016_ws_tokens.up.sql,
	// migrations/000017_auth_v1.up.sql -- both tables check expires_at
	// only at read/verify time; nothing else ever purges an expired row,
	// so left alone table growth is unbounded). An expired row is refused
	// at verify time whenever it is purged, so the interval bounds only
	// table size: with WSTokenTTL at 2 minutes a ws_tokens row lives about
	// an hour at most, and UserSessionTTL is 30 days, so hourly cleanup is
	// more than frequent enough. Not specified in the plan; chosen as 1h.
	ExpiredCredentialCleanupInterval time.Duration

	// --- §3.2 standalone additions ("snapshots & restore"): no
	// ordering relationship with either invariant chain above (or with any
	// prior Step's standalone additions), so -- per those additions' own
	// precedent -- a plain field with a sensible default, not wired into a
	// fake invariant link.

	// SnapshotMintTimeout bounds sandbox-agent's own call
	// (internal/sandboxagent/snapshotclient.Client.Mint) to the control
	// plane's new snapshot-mint endpoint (design decision 2, POST
	// /sessions/{id}/snapshot), which itself makes a real, network-bound
	// SandboxProvider.TakeSnapshot call server-side -- more generous than
	// CredentialFetchTimeout's own 10s (a lightweight mint call with no
	// real provider round trip behind it) since a real snapshot operation
	// can genuinely take longer. Not specified in the plan; chosen as 60s.
	SnapshotMintTimeout time.Duration

	// --- §5.3 standalone addition ("reconciler + GC"): no ordering
	// relationship with either invariant chain above (or with any prior
	// Step's standalone additions), so -- per those additions' own
	// precedent -- a plain field with a sensible default, not wired into a
	// fake invariant link.

	// ReconcilerInterval is how often the process-wide reconciler
	// (internal/app/reconciler, §5.3) ticks: one ports.SandboxProvider.List
	// call compared against Postgres's own expected-alive set, reaping any
	// orphaned provider-side sandbox instance found. §5.3 gives this
	// explicitly: "60s loop against the provider API".
	ReconcilerInterval time.Duration

	// --- §5.3 fix (reconciler orphan-GC debounce): a real,
	// empirically-reproduced race, not covered by either invariant chain
	// above -- but DOES need its own pairwise check against
	// ReconcilerInterval (see Validate() below) for the guarantee it
	// exists to provide to actually hold, so it is not a plain standalone
	// addition either.

	// ReconcilerOrphanConfirmationPeriod is the minimum wall-clock time a
	// provider-side ref found in provider.List() with no matching row in
	// Postgres's own expected-alive set (SandboxStore.ListLiveProviderIDs)
	// must remain CONTINUOUSLY unexplained, across separate ReconcileOnce
	// ticks, before app/reconciler.Reconciler actually calls StopSandbox on
	// it -- a debounce/minimum-confirmation-count grace period closing a
	// real race: internal/app/sessionactor/dispatch.go's own deliberate
	// three-step spawn sequencing (see that file's own top "# Sequencing"
	// comment) commits a sandboxes row already in a LIVE status
	// (status='spawning') with provider_id still NULL, THEN calls the
	// real, network-bound SandboxProvider.CreateSandbox OUTSIDE any
	// transaction, THEN commits a SECOND, LATER transact
	// (recordProviderOutcome) that finally records provider_id.
	// ListLiveSandboxProviderIDs requires provider_id IS NOT NULL, so that
	// row is invisible to the reconciler's own expected-alive set for the
	// whole window between CreateSandbox returning success and
	// provider_id actually being committed, even though status is already
	// genuinely live. A reconciler tick landing in exactly that window
	// would, without this debounce, see the real, already-created, wanted
	// cloud object as an "unexplained" ref and kill a legitimate, in-flight
	// spawn on its very first sighting -- requiring no race with a second
	// actor, no double-click: inherent to every successful spawn's own
	// normal timing.
	//
	// The real window this must comfortably exceed is bounded, at the
	// absolute outside, by ProviderHTTPClientTimeout (5m -- CreateSandbox's
	// own worst-case duration) but is realistically sub-second (ordinary
	// network latency plus one small Postgres commit). This field is
	// deliberately NOT set anywhere near that 5m theoretical ceiling:
	// app/reconciler.Reconciler's own tick-by-tick structure already
	// guarantees a ref is NEVER reaped on its first sighting regardless of
	// this value (see ReconcileOnce's own doc comment) -- under normal
	// ticking, the gap between a ref's first sighting and its second is
	// ALREADY a full ReconcilerInterval (60s), dwarfing the sub-second real
	// race window on its own. This field's actual job is a second,
	// independent safety margin against ticks landing unusually close
	// together (a slow ReconcileOnce call delaying the ticker, a
	// misconfigured smaller ReconcilerInterval in some future environment,
	// or a test driving ticks back-to-back) -- chosen as 30s: comfortably
	// above any realistic sub-second race window, matching
	// MinTimeoutMargin's own existing 30s floor elsewhere in this struct,
	// and (deliberately, see Validate() below) at least MinTimeoutMargin
	// below ReconcilerInterval's own 60s so the "reaped on the SECOND
	// consecutive tick, never the first" guarantee this whole mechanism
	// promises actually holds under the shipped default, not merely on
	// average -- a real orphan is still fully reaped within at most two
	// tick intervals (120s worst case), meaningfully faster than leaving
	// it uncleaned indefinitely.
	ReconcilerOrphanConfirmationPeriod time.Duration

	// --- §8.5 standalone additions ("image builds", §8.5-note/§10-P2):
	// no ordering relationship with either invariant chain above (or with
	// any prior Step's standalone additions), so -- per those additions'
	// own precedent -- plain fields with sensible defaults, not wired into
	// a fake invariant link.

	// RepoSHAResolutionTimeout bounds a single internal/app/ports.
	// SourceControl.ResolveBranchSHA call (app/sessionactor's own
	// resolveAndSetImage, dispatch.go/imageresolve.go) -- one or two real
	// outbound GitHub API GETs per repo (the repo's default branch, then
	// its HEAD commit), called once per repo IN A LOOP, each bounded
	// individually so one slow/hanging repo can't stall the others
	// indefinitely. Not specified in the plan; chosen as 10s, matching
	// CredentialFetchTimeout's own reasoning exactly ("a lightweight...
	// call, not a large data transfer").
	RepoSHAResolutionTimeout time.Duration

	// ImageBuildPumpInterval is how often the process-wide background
	// image-build loop (internal/app/imagebuild, mirroring app/reconciler's
	// own ReconcilerInterval-driven ticker shape) polls image_builds for
	// rows eligible to (re)attempt now. Not specified in the plan; chosen
	// as 60s, matching ReconcilerInterval's own precedent -- image builds
	// are a slow, infrequent background maintenance concern, not a
	// latency-sensitive one.
	ImageBuildPumpInterval time.Duration

	// ImageBuildBackoffBase is domain/imagebuild.BackoffConfig.BaseDelay:
	// the retry delay scheduled after a fingerprint's FIRST failed build
	// attempt. Not specified in the plan; chosen as 1min -- see
	// domain/imagebuild.EvaluateBackoff's own doc comment for the full
	// schedule this produces alongside ImageBuildBackoffMax below.
	ImageBuildBackoffBase time.Duration

	// ImageBuildBackoffMax is domain/imagebuild.BackoffConfig.MaxDelay: the
	// ceiling the exponential schedule above plateaus at. Not specified in
	// the plan; chosen as 30min -- deliberately the SAME cadence §3.5's own
	// language ("not fixed 30 min") explicitly rejects as a FIRST-failure
	// delay, but a reasonable EVENTUAL steady-state ceiling once a build is
	// confirmed persistently broken: this is the cap the schedule grows
	// INTO after repeated failures, never the delay applied from the very
	// first one, so it does not contradict §3.5.
	ImageBuildBackoffMax time.Duration

	// --- §14.3 standalone addition ("mocking + contract drift", §14.3):
	// no ordering relationship with either invariant chain above (or with
	// any prior Step's standalone additions), so -- per those additions'
	// own precedent -- a plain field with a sensible default, not wired
	// into a fake invariant link.

	// ContractsFingerprintResolutionTimeout bounds a single internal/app/
	// ports.SourceControl.ResolveContractsFingerprint call (app/
	// sessionactor's own checkContractDrift, contractdrift.go) -- one real
	// outbound GitHub Contents API GET per repo, called once per repo IN A
	// LOOP, each bounded individually so one slow/hanging repo can't stall
	// the others indefinitely -- mirrors RepoSHAResolutionTimeout's own
	// identical reasoning and value exactly (this codebase's own
	// convention is one named timeout per distinct network-call type, even
	// when two types happen to share the same chosen value -- see
	// RepoSHAResolutionTimeout's own addition in §8.5 for the precedent
	// this repeats rather than reuses). Not specified in the plan; chosen
	// as 10s, matching RepoSHAResolutionTimeout/CredentialFetchTimeout's
	// own "lightweight call, not a large data transfer" reasoning.
	ContractsFingerprintResolutionTimeout time.Duration

	// --- §3.4 standalone addition ("gitstate in-sandbox", §3.4): no
	// ordering relationship with either invariant chain above (or with any
	// prior Step's standalone additions), so -- per those additions' own
	// precedent -- a plain field with a sensible default, not wired into a
	// fake invariant link.

	// GitSyncStepTimeout bounds each individual git subprocess
	// internal/sandboxagent/gitclone.SyncAll spawns while reconciling one
	// already-existing repo at boot (`git status --porcelain`, `git stash
	// push`, `git rev-parse --verify`, `git checkout`/`git checkout -b`,
	// `git stash pop`) -- every one of these is local-only (no network),
	// unlike RepoCloneTimeout's own network-bound clone/push operations, so
	// a much smaller budget than RepoCloneTimeout's 5m is appropriate; still
	// more generous than RepoSHADiscoveryTimeout's 5s since checkout/stash
	// can touch a large working tree, not just read one small ref. Not
	// specified in the plan; chosen as 30s, matching ServiceReadinessTimeout/
	// OpenCodeReadinessTimeout's own "generous for typical local operations
	// without stalling the whole boot sequence" reasoning.
	GitSyncStepTimeout time.Duration

	// --- §5.1 standalone addition ("webhook toolkit", §5.1/§5.2): no
	// ordering relationship with either invariant chain above (or with any
	// prior Step's standalone additions), so -- per those additions' own
	// precedent -- a plain field with a sensible default, not wired into a
	// fake invariant link.

	// WebhookTimestampFreshnessWindow bounds how far a provider-supplied
	// webhook timestamp (e.g. Slack's X-Slack-Request-Timestamp) may drift
	// from now before platform.VerifyWebhookTimestamp rejects it as a
	// possible replay -- checked SEPARATELY from (in addition to) the
	// signature itself, mirroring Slack's own signing-secrets guidance.
	// Deliberately a DISTINCT field from HMACWindow above even though both
	// happen to default to 5 minutes: HMACWindow guards Narvi's own
	// internal "{timestamp}.{signature}" bearer scheme (hmacauth.go),
	// this one guards third-party provider webhook signatures
	// (webhooksig.go) -- two functionally distinct subsystems that must
	// stay independently rotatable/tunable, matching
	// ProcessStopGracePeriod/ShutdownGracePeriod's own "same value, two
	// distinct fields for two distinct subsystems" precedent. Not given
	// an explicit figure in the plan; chosen as 5 minutes, matching
	// Slack's own commonly recommended replay window.
	WebhookTimestampFreshnessWindow time.Duration

	// WebhookClaimReleaseTimeout bounds giving back the claim of a webhook
	// delivery that could not be processed (postgres.WebhookDeliveryStore's
	// and LinearAgentSessionStore's Release). The release is detached from
	// the request: a provider that hangs up cancels it, and a claim left
	// behind would have every redelivery skipped as a duplicate. Standalone.
	// Not specified in the plan; 5s for one DELETE by primary key, the wait
	// for a pool connection included.
	WebhookClaimReleaseTimeout time.Duration

	// --- §8.10 standalone additions ("Linear ingress", §8.10): no
	// ordering relationship with either invariant chain above (or with any
	// prior Step's standalone additions), so -- per those additions' own
	// precedent -- plain fields with sensible defaults, not wired into a
	// fake invariant link.

	// LinearWebhookTimestampWindow bounds how far a Linear webhook's own
	// body-level webhookTimestamp field may drift from now before this
	// Step's webhook handler rejects it as a possible replay -- a
	// DELIBERATELY DISTINCT field from WebhookTimestampFreshnessWindow
	// above (§5.1's generic 5-minute default, "matching Slack's own
	// commonly recommended replay window") even though both guard the same
	// general class of check, because Linear's own real, current developer
	// docs (confirmed during this Step's investigation) recommend a much
	// tighter window: "verify it's within a minute of the time your system
	// sees it." Using the shared 5-minute field here would silently accept
	// a replay window 5x wider than Linear's own stated guidance -- exactly
	// the kind of same-value-different-subsystem confusion
	// ProcessStopGracePeriod/ShutdownGracePeriod's own precedent (cited by
	// WebhookTimestampFreshnessWindow's own doc comment) argues against.
	// Chosen as 60s, Linear's own explicit figure, not invented.
	LinearWebhookTimestampWindow time.Duration

	// LinearOutboundActivityTimeout bounds the one outbound Linear
	// GraphQL API call this Step makes synchronously from inside the
	// webhook handler itself (posting an initial acknowledgment Agent
	// Activity -- see internal/adapters/outbound/linearapi's own doc
	// comment for why this is a minimal direct call, not the general
	// Notifier/outbox abstraction §5.1 owns). Linear's own real docs
	// require a webhook receiver to "return a response ... within 5
	// seconds" -- this must clear that budget with real margin, so a slow
	// or hanging Linear API call never itself causes Linear to consider
	// the webhook delivery failed. Chosen as 3s: generous for a single
	// lightweight GraphQL mutation, comfortably below the 5s ceiling with
	// margin for the rest of the handler's own (fast, no-network) work.
	LinearOutboundActivityTimeout time.Duration

	// --- Audit-remediation addition (HIGH, "releasing the
	// linear_agent_sessions claim after a SetSessionID failure can spawn a
	// duplicate, independently-dispatched agent"): no ordering relationship
	// with either invariant chain above (or with any prior standalone
	// addition), so -- per those additions' own precedent -- plain fields
	// with sensible defaults, not wired into a fake invariant link.

	// LinearSetSessionIDTimeout bounds ONE attempt of the retried
	// AgentSessions.SetSessionID call in internal/adapters/inbound/linear's
	// own handleCreated (webhook.go's own setSessionIDWithRetry) -- a
	// single, local Postgres UPDATE against a row this same request
	// already won the claim on, never an outbound network call. Not
	// specified in the plan (this fix postdates it); chosen as 2s --
	// generous for a single-row UPDATE even under a transient connection
	// blip, while keeping the retry loop's own worst-case added latency
	// small relative to Linear's 5s webhook-response requirement.
	//
	// LOW audit fix ("stale/inverted doc comment"): this field's own
	// comment used to justify 2s by claiming it was "deliberately much
	// shorter than IdentityEmailFetchTimeout's own lightweight outbound API
	// call budget" -- true when IdentityEmailFetchTimeout was still 10s,
	// but false once the L5 audit fix dropped that field well below 2s
	// (300ms, later retuned to 800ms by the HIGH audit fix -- see that
	// field's own doc comment). LinearSetSessionIDTimeout (2s) is now
	// numerically LARGER than IdentityEmailFetchTimeout (800ms), the
	// OPPOSITE of what the old comment asserted. That inversion does not
	// make either value wrong: the two fields were never comparable by
	// magnitude in the first place -- this one bounds a single, LOCAL
	// Postgres UPDATE against a row already claimed by this same request
	// (a connection blip is the only realistic failure mode, and even a
	// generous budget for that is cheap), while IdentityEmailFetchTimeout
	// bounds a genuine outbound network call to a THIRD-PARTY provider API
	// under a much tighter, retry-multiplied, externally-imposed ack
	// budget (Slack's ~3s). A local operation being allowed a numerically
	// larger per-attempt ceiling than a retried outbound one is not a
	// contradiction; it simply reflects that neither field's own budget was
	// ever derived FROM the other's value.
	LinearSetSessionIDTimeout time.Duration

	// LinearSetSessionIDMaxAttempts/LinearSetSessionIDRetryBaseDelay/
	// LinearSetSessionIDRetryMaxDelay configure platform.Retry's own
	// doubling-capped-at-max backoff for setSessionIDWithRetry -- mirrors
	// IdentityEmailFetchMaxAttempts/IdentityEmailFetchRetryBaseDelay/
	// IdentityEmailFetchRetryMaxDelay's own identical shape (a foreground,
	// in-process retry bounded by the caller's own webhook-response
	// budget, internal/platform/retry.go), reused here for a DIFFERENT
	// call: by the time setSessionIDWithRetry ever runs,
	// httpapi.CreateSessionCore has ALREADY committed the real session
	// and fired TriggerDispatch (see handleCreated's own top doc comment)
	// -- retrying this idempotent UPDATE is always safe and never risks a
	// duplicate session, unlike releasing the claim and letting Linear
	// redeliver the whole `created` event. Not specified in the plan;
	// chosen as 3 attempts / 100ms base / 500ms max -- with 3 attempts,
	// the worst case (2 waits: 100ms then 200ms) adds well under a second
	// of wall-clock time to the handler's own critical path.
	LinearSetSessionIDMaxAttempts    int
	LinearSetSessionIDRetryBaseDelay time.Duration
	LinearSetSessionIDRetryMaxDelay  time.Duration

	// --- §8.10 standalone addition ("Slack ingress", §8.10): no
	// ordering relationship with either invariant chain above (or with
	// any prior Step's standalone additions), so -- per those additions'
	// own precedent -- a plain field with a sensible default, not wired
	// into a fake invariant link.

	// SlackAckTimeout bounds a single internal/adapters/inbound/slack
	// ackClient.postAck call (a real outbound POST to Slack's own
	// chat.postMessage, made synchronously in the inbound webhook request
	// path before that handler answers Slack's own delivery with 200) --
	// mirrors PRCreateTimeout's own "a genuine outbound network call that
	// must never run against an unbounded context" precedent exactly:
	// without this, a Slack API outage would hang every webhook request
	// touching a new-or-busy thread indefinitely, since neither
	// http.DefaultClient nor the request's own context carries any
	// deadline otherwise. Not specified in the plan; chosen as 10s,
	// generous for a single Slack Web API POST while still well short of
	// Slack's own ~3s "retry the webhook" outer expectation being made
	// noticeably worse.
	SlackAckTimeout time.Duration

	// --- §8.1 standalone addition ("plan mode, cross-channel", §8.1/
	// §13.3): no ordering relationship with either invariant chain above (or
	// with any prior Step's standalone additions). SlackInteractivityAckTimeout
	// is a plain field with a sensible default; the reply budget beside it
	// is linked to it and to SlackInteractivityIdentityFetchTimeout (see
	// SlackInteractivityReplyTimeout's own doc comment).

	// SlackInteractivityAckTimeout bounds the ENTIRE synchronous decide+
	// reply sequence internal/adapters/inbound/slack/interactive.go's
	// block_actions handling runs for approve_plan/reject_plan: the decision
	// -- resolving the clicking user's identity, checking their
	// authorization, and the shared httpapi.DecidePlan call (opens a tx,
	// locks the session row, the guarded UPDATE, possibly
	// inserting+dispatching a new turn, enqueuing cross-channel
	// notifications, committing) -- followed by the reply to the click: the
	// real, synchronous chat.update reflecting an outcome, or the
	// chat.postEphemeral telling the clicker alone why nothing was decided.
	// The window is split in two, so the pair can never together exceed
	// Slack's real window: the decision runs on
	// SlackInteractivityDecisionTimeout() (this field less
	// SlackInteractivityReplyTimeout), and the reply on
	// SlackInteractivityReplyTimeout, on a context detached from the
	// decision's, so a decision that used up its share is still answered.
	//
	// Deliberately a SEPARATE, much tighter constant from SlackAckTimeout
	// above, even though both nominally guard "a Slack ack": SlackAckTimeout
	// was sized for the Events API's own in-thread ack (handler.go's
	// ackClient.postAck -- a single outbound chat.postMessage POST, with no
	// DB transaction ahead of it, and generous headroom relative to Slack's
	// own separate "~3s, then retry the whole webhook delivery" outer
	// expectation for THAT route). This field guards a COMPLETELY DIFFERENT
	// and far more time-pressured budget: Slack's own real interactivity
	// payload ack window, which Slack's docs describe as a hard ~3 seconds --
	// miss it and Slack shows the user a "dispatch_failed" error, even when
	// Narvi's own backend goes on to complete the action correctly a moment
	// later. And unlike SlackAckTimeout's single POST, this budget must
	// cover the WHOLE guarded-UPDATE transaction described above plus the
	// reply that follows it, so it cannot reuse SlackAckTimeout's own more
	// generous 10s value without risking exactly the kind of DB-contention-
	// blows-past-Slack's-real-budget failure this field exists to prevent.
	// Not given an explicit figure in the plan; chosen as 2.5s -- leaves
	// real margin (roughly 500ms) below Slack's own ~3s hard ceiling for
	// network/serialization overhead getting the response back to Slack,
	// while still being tight enough to fail fast (and let the handler
	// answer Slack's own required 200 promptly regardless) under DB
	// contention or a slow Slack response, rather than hang until either
	// finishes.
	SlackInteractivityAckTimeout time.Duration

	// SlackInteractivityReplyTimeout is the share of
	// SlackInteractivityAckTimeout kept for the reply to a click on a plan's
	// Approve or Reject button (interactive.go's decideAndUpdateMessage):
	// the chat.update that shows an outcome on the approval message, or the
	// chat.postEphemeral that tells the clicker alone why nothing was
	// decided. Every reply runs on its own context, bounded by this and
	// detached from the decision's (context.WithoutCancel), so a decision
	// that ran out of its share -- the session row's lock held by another
	// transaction, say -- is still answered, and the decision runs on
	// SlackInteractivityDecisionTimeout(), the rest of the window, so the two
	// together never exceed it. A reply that fails even on this budget is
	// logged and reaches nobody: an error reply leaves the approval message
	// and its buttons as they were, so a second click is the retry.
	//
	// Validate keeps it positive (a zero budget would cancel every reply
	// before it is sent) and keeps SlackInteractivityIdentityFetchTimeout
	// strictly inside the decision's share, since the identity fetch is the
	// decision's first step. Not specified in the plan; chosen as 800ms --
	// one attempt at a single Slack Web API POST, the same figure
	// SlackInteractivityIdentityFetchTimeout already budgets for one
	// attempt at a single Slack Web API call -- which leaves the decision
	// 1.7s of the 2.5s window, the identity fetch included.
	SlackInteractivityReplyTimeout time.Duration

	// --- §5.1 standalone additions ("outbox delivery", §5.1): no
	// ordering relationship with either invariant chain above (or with any
	// prior Step's standalone additions), so -- per those additions' own
	// precedent -- plain fields with sensible defaults, not wired into a
	// fake invariant link. OutboxClaimDuration is the one exception: see
	// the audit-fix note directly above that field below, matching
	// §5.3's own ReconcilerOrphanConfirmationPeriod precedent of a Step's
	// later fix adding its own single, independent pairwise check without
	// retroactively promoting the whole family into either named chain.

	// OutboxPumpInterval is how often the process-wide background outbox
	// delivery loop (internal/app/outboxworker, mirroring app/imagebuild's
	// own ImageBuildPumpInterval-driven ticker shape) polls the outbox
	// table for rows eligible to (re)attempt delivery now. Not specified in
	// the plan; chosen as 5s -- deliberately much shorter than
	// ImageBuildPumpInterval/ReconcilerInterval's own 60s: unlike a slow,
	// expensive image build or a coarse reconciliation sweep, an outbox
	// entry is a small, cheap notification a real user (in a Slack thread,
	// a Linear session, a GitHub PR) is actively waiting to see, so this
	// loop polls near-real-time, matching TimerPumpInterval's own identical
	// "near-real-time delivery without hammering Postgres" reasoning.
	OutboxPumpInterval time.Duration

	// OutboxBackoffBase is domain/outbox.BackoffConfig.BaseDelay: the retry
	// delay scheduled after an outbox entry's FIRST failed delivery
	// attempt. Not specified in the plan; chosen as 30s -- see
	// domain/outbox.EvaluateBackoff's own doc comment for the full
	// schedule this produces alongside OutboxBackoffMax below, and
	// domain/outbox.MaxAttempts's own doc comment for why this combination
	// comfortably survives resilience scenario 9's own 10-minute outage
	// (§9.3: "Slack API 500s for 10 min -> notification eventually
	// delivered, no loss") without ever dead-lettering partway through it.
	OutboxBackoffBase time.Duration

	// OutboxBackoffMax is domain/outbox.BackoffConfig.MaxDelay: the ceiling
	// the exponential schedule above plateaus at. Not specified in the
	// plan; chosen as 5min -- deliberately shorter than ImageBuildBackoffMax's
	// own 30min: a stuck image build can reasonably wait half an hour
	// between retries with no one watching in real time, but an outbox
	// entry backs a live notification a human is waiting on, so this
	// plateaus much sooner.
	OutboxBackoffMax time.Duration

	// OutboxDeliveryTimeout bounds ONE outbound notifier call
	// (ports.Notifier.Deliver, routed to whichever of the Slack/Linear/
	// GitHub adapters owns the claimed row's own kind) during a single
	// delivery attempt -- mirrors RepoSHAResolutionTimeout's own "a
	// lightweight outbound call, bounded individually so one slow/hanging
	// call can't stall the rest of the batch" reasoning exactly. Not
	// specified in the plan; chosen as 15s -- more generous than
	// RepoSHAResolutionTimeout/CredentialFetchTimeout's own 10s (a
	// notification POST can occasionally be slower than a lightweight GET,
	// e.g. Slack/Linear API tail latency), but still far short of
	// OutboxBackoffBase so a single hung call never meaningfully delays the
	// next pump tick's own batch.
	OutboxDeliveryTimeout time.Duration

	// --- Audit fix (H6, correctness -- internal/app/outboxworker/
	// builder.go): the ORIGINAL model below computed ONE now := time.Now()
	// per batch-level claimBatch call and stamped every row in that batch
	// (up to pumpBatchSize=20) with the identical claim-expiry timestamp,
	// before ANY of them were actually delivered. PumpOnce then attempts
	// each claimed row SEQUENTIALLY, one at a time, each bounded by
	// OutboxDeliveryTimeout -- so a row late in the batch could still be
	// waiting for its own attempt() call to even START, long after its
	// shared claim-expiry timestamp had already elapsed, letting a
	// concurrent tick (this pod's next tick, or another pod's own
	// Builder -- ListDuePendingOutboxEntries' own FOR UPDATE SKIP LOCKED
	// exists specifically so multiple pods run this loop concurrently)
	// re-claim that same row while the first delivery was still in
	// flight -- and, if that second builder's own delivery was ALSO still
	// in flight when the first builder finally reached its own turn, a
	// naive renewal guarded only by "status = 'pending'" (both builders'
	// own claims leave status at 'pending' -- the outbox table has no
	// third, in-flight status) would succeed for BOTH builders, and BOTH
	// would call notifier.Deliver on the same row concurrently: a genuine
	// double-delivery race, empirically reproduced against a real
	// Postgres testcontainer with a deliberately slow concurrent
	// claimant. Status alone cannot tell "untouched since I last observed
	// it" apart from "a different builder already re-claimed/renewed it
	// and is mid-delivery on it right now".
	//
	// The fix is a per-row re-claim/heartbeat (RenewOutboxClaim, called
	// from attempt() in internal/app/outboxworker/builder.go immediately
	// before the real notifier.Deliver call, using time.Now() at THAT
	// moment -- not the batch's shared claim-time now) that is ALSO a
	// genuine optimistic-concurrency compare-and-swap against the row's
	// own next_attempt_at: it only renews (and only succeeds) if the
	// row's CURRENT next_attempt_at still matches the value THIS caller
	// last observed (row.NextAttemptAt, from its own prior
	// ClaimOutboxEntry/RenewOutboxClaim return). If a different builder
	// already won the race, that builder's own claim/renewal already
	// changed next_attempt_at away from the value this caller observed,
	// so this caller's own renewal correctly fails (pgx.ErrNoRows) instead
	// of proceeding to deliver -- attempt() already treats that error as
	// "stop, do not deliver". This CAS is what actually gives the renewal
	// single-writer teeth: at most one builder's renewal for a given prior
	// next_attempt_at value can ever succeed, so at most one builder ever
	// proceeds to notifier.Deliver for a given row at a time. It never
	// increments attempts again (that already happened once, at
	// claimBatch time, via ClaimOutboxEntry). See that query's own doc
	// comment (queries/outbox.sql) for the full mechanism.
	//
	// This changes what OutboxClaimDuration itself protects: no longer "one
	// batch's own worst-case total sequential processing time" (which the
	// original doc comment reasoned about, and which no fixed value could
	// ever safely bound against an arbitrarily large pumpBatchSize/attempt
	// backlog), but "one row's own renewal window, renewed fresh
	// immediately before each real delivery attempt" -- so it now only
	// ever needs to comfortably outlast a SINGLE OutboxDeliveryTimeout-
	// bounded attempt, which Validate() below enforces as a new,
	// independent pairwise check (OutboxClaimDuration > OutboxDeliveryTimeout,
	// mirroring §5.3's own ReconcilerInterval > ReconcilerOrphanConfirmationPeriod
	// precedent of a single, narrow link added outside either named chain).

	// OutboxClaimDuration protects a just-claimed (or just-renewed) outbox
	// row from being re-selected by a concurrent/later pump tick (this
	// pod's or another pod's own outboxworker.Builder) before THIS row's
	// own real delivery attempt has recorded an outcome -- mirrors
	// TimerClaimDuration's own identical "push the due-again time forward
	// by a protection window at claim time" mechanism exactly, needed here
	// because the outbox table (unlike image_builds' own 'building'
	// status) has no third, in-flight status distinct from
	// pending/delivered/dead_letter to mark a row claimed with.
	// ClaimOutboxEntry bumps next_attempt_at forward by this duration (and
	// increments attempts) at batch-claim time; attempt() then RENEWS the
	// SAME row's own next_attempt_at by this same duration, from a FRESH
	// time.Now(), immediately before its own real notifier call, via the
	// genuine compare-and-swap described in the audit-fix note directly
	// above (guarded by the row's own next_attempt_at still matching what
	// this caller last observed, not merely status='pending') -- WITHOUT
	// incrementing attempts again. RecordOutboxEntryFailure/
	// MarkOutboxEntryDeadLetter then
	// overwrite that provisional value with the real domain/outbox.
	// EvaluateBackoff decision once the attempt's real outcome is known.
	// Self-healing exactly like TimerClaimDuration's own precedent: a pod
	// that crashes mid-delivery simply leaves the row due again once this
	// window elapses, picked up by a later tick with no separate sweep
	// needed. Not specified in the plan; chosen as 45s -- OutboxDeliveryTimeout
	// (15s) above is this window's own worst-case real single-attempt
	// duration, and Validate() below requires at least MinTimeoutMargin
	// (30s) of headroom beyond it, so 45s sits exactly at that minimum
	// margin (matching ReconcilerInterval/ReconcilerOrphanConfirmationPeriod's
	// own identical "exactly at the minimum margin, not extra slack beyond
	// it" precedent) rather than TimerClaimDuration's own unrelated 30s
	// value, which this field no longer needs to match now that it
	// protects one renewed row's own window rather than reasoning (as the
	// pre-fix comment above used to) about an entire batch's own
	// sequential processing time.
	OutboxClaimDuration time.Duration

	// --- §5.1's amendment: a delivery this process's own shutdown cuts
	// short is not a failed attempt. The worker's context ends when the
	// drain begins, so everything the outbox delivery worker records --
	// an interrupted delivery handed back, a claimed row it never started,
	// a success or failure whose write the shutdown overtook -- is written
	// on a context that outlives the shutdown instead, bounded here; an
	// interrupted delivery is due again only after a settle delay; and an
	// interruption is spared its attempt only so many times in a row.

	// OutboxShutdownRecordTimeout bounds the context the outbox delivery
	// worker records outcomes on (internal/app/outboxworker's
	// newOutcomeContext): one per pump tick, carrying the worker context's
	// values and not cancelled with it, so an outcome already known is
	// recorded whatever the shutdown state reads when its write starts.
	// It has no deadline while the worker runs, as the worker context has
	// none; once the worker context ends it is cancelled this long after,
	// so everything one tick still records after its shutdown began
	// finishes within this bound, however many claimed rows it covers.
	// Each write is one single-row UPDATE. Validate keeps it below
	// ShutdownGracePeriod, with no margin -- an ordering, not a race: the
	// worker is one of the loops the process waits for before it exits, so
	// a bound at or past the grace would let this write hold the process
	// past it. Not specified in the plan; chosen as 3s -- ample for twenty
	// single-row writes on a reachable database, and leaving most of the
	// 10s grace to the HTTP drain it runs beside.
	OutboxShutdownRecordTimeout time.Duration

	// OutboxInterruptedSettleDelay is the least a delivery this process's
	// shutdown cut short waits before it is due again
	// (domain/outbox.EvaluateFailure): exactly this long when it keeps its
	// attempt (RuleShutdownInterrupted), and the later of this and its
	// backoff when it counts it -- the other shutdown rules; a counted
	// interruption backs off from the attempt count every earlier deferral
	// gave back, often a first attempt's OutboxBackoffBase, shorter than
	// this. A claimed row whose delivery never started is due at once,
	// since nothing was sent. The cut request may already have reached the
	// remote end, which goes on processing it after the caller stopped
	// listening: a repeat that runs before that request lands cannot see
	// what it did. A review check's repeat, for one, would find no run to
	// adopt and create a second one, left in progress forever. Before this
	// rule the failure write ran on the cancelled context and failed, so
	// the row waited for its claim to lapse -- OutboxClaimDuration after
	// the renewal just before its delivery -- and the repeat always came
	// after the cut request had landed. Validate keeps this delay at least
	// OutboxClaimDuration, with no margin: counted from the interruption,
	// which comes after the renewal, it never makes a row due sooner than
	// that lapse did. Not specified in the plan; chosen as 45s, exactly
	// OutboxClaimDuration.
	OutboxInterruptedSettleDelay time.Duration

	// OutboxMaxConsecutiveInterruptions is how many times in a row a
	// delivery may be cut short by this process's own shutdown and still
	// keep its attempt (technical plan §5.1; domain/outbox.EvaluateFailure,
	// which applies it): the outbox row carries the count
	// (outbox.consecutive_interruptions, migrations/000152), reset when an
	// attempt completes, and the interruption past this bound counts as an
	// ordinary failed attempt. It is the outbox's own retry bound, kept
	// beside the outbox's other retry settings rather than with the
	// synchronous *MaxAttempts counts, which bound a single call's retries
	// within one request. The bound is what keeps a delivery that is
	// interrupted every time -- a pod restarted each time it reaches that
	// row, gracefully enough to set the shutdown state -- on its way to
	// dead-letter rather than retrying forever. Validate refuses a value
	// below 1: zero would make every interruption count, silently switching
	// the rule off. Not specified in the plan; chosen as 3 -- a rolling
	// deploy interrupts a delivery once per replica it lands on, and three
	// deploys in a row landing on the same row's delivery is already not a
	// deploy but a pattern.
	OutboxMaxConsecutiveInterruptions int

	// --- §8.3 standalone addition ("intent classifier", §8.3/§18): no
	// ordering relationship with either invariant chain above (or with any
	// prior Step's standalone additions), so -- per those additions' own
	// precedent -- a plain field with a sensible default, not wired into a
	// fake invariant link.

	// IntentClassifierLLMTimeout bounds ONE outbound ports.LLM.Complete
	// call (internal/adapters/outbound/llm's Anthropic adapter, called
	// once per session by internal/app/intentclassifier.Classify).
	// Configured directly on the Anthropic SDK client at construction time
	// (option.WithRequestTimeout) -- §18.1's own explicit rule is that
	// this is the ONLY timeout layer for this call: never a second,
	// redundant context.WithTimeout raced against it, since the SDK's own
	// internal abort always resolves first. Not specified in the plan;
	// chosen as 10s, matching RepoSHAResolutionTimeout/
	// CredentialFetchTimeout's own "lightweight call, not a large data
	// transfer" reasoning -- a structured-output classification call over
	// a short prompt is exactly that kind of call, and this is a
	// high-volume, latency-sensitive path called on every session across
	// every surface (never a "remotely complicated" reasoning task, hence
	// this Step's own choice of a fast/cheap model with no extended
	// thinking enabled).
	IntentClassifierLLMTimeout time.Duration

	// --- §13.2 standalone additions ("identities + full RBAC", §13.2):
	// no ordering relationship with either invariant chain above (or with
	// any prior Step's standalone additions), so -- per those additions'
	// own precedent -- plain fields with sensible defaults, not wired into
	// a fake invariant link.

	// IdentityEmailFetchTimeout bounds ONE profile-email fetch attempt
	// (Slack users.info / Linear's `user(id) { email }` query,
	// internal/app/identitylink's own Resolve) -- a single attempt's own
	// budget, sized for one outbound call. A Slack attempt also needs the
	// installation's own workspace (§13.2's definition of a verified Slack
	// email) until the client has learned it; that auth.test call runs
	// ALONGSIDE users.info, on its own budget (SlackInstallationTeamLookupTimeout,
	// never derived from this one), and is shared by every attempt that
	// waits on it, so the attempt still costs one call's latency, and an
	// attempt that gives up leaves the lookup running for the next one.
	//
	// Audit fix (L5, "the retry timing doc is wrong, and the real worst
	// case blocks Slack's actual ~3s webhook ack window"): this used to be
	// 10s, matching RepoSHAResolutionTimeout/CredentialFetchTimeout's own
	// "lightweight call, not a large data transfer" reasoning -- but unlike
	// those two fields, THIS timeout is spent inside a loop of
	// IdentityEmailFetchMaxAttempts attempts (platform.Retry, via
	// identitylink.FetchEmailWithRetry), run SYNCHRONOUSLY, inline, on the
	// Slack Events API webhook request path (internal/adapters/inbound/
	// slack/identity.go's own resolveSlackActor, called from handler.go's
	// handleEvent BEFORE thread<->session mapping, turn creation, or the
	// in-thread ack -- see that package's own doc.go for the full request-
	// handling order). So the REAL worst case this field feeds into is
	// IdentityEmailFetchMaxAttempts x IdentityEmailFetchTimeout PLUS every
	// backoff wait between attempts -- not the backoff waits in isolation.
	// At the OLD 10s/3-attempts value that real worst case was
	// 3x10s+600ms =~ 30.6s -- catastrophically over Slack's own real ~3s
	// "answer this webhook or it gets redelivered" budget (see slack's own
	// doc.go), for JUST this one step, with the entire rest of the
	// handler's own work (thread mapping, session/turn creation, the ack)
	// still to come in the SAME request. That fix lowered this field to
	// 300ms.
	//
	// HIGH audit fix ("300ms is unrealistically tight, inconsistent with
	// this codebase's own established precedent for the SAME call"): the
	// 300ms value above over-corrected -- it was picked purely to make the
	// retry-loop arithmetic fit Slack's ack budget, with no grounding in
	// real Slack/Linear API latency. This codebase's own CLOSEST precedent
	// for this exact call is SlackInteractivityIdentityFetchTimeout, below
	// -- it already budgets 800ms for a SINGLE, un-retried attempt at the
	// EXACT SAME users.info/GetUserEmail call, under an even TIGHTER
	// overall budget (SlackInteractivityAckTimeout, 2500ms, shared with a
	// real DB transaction AND a second outbound call). 300ms was 2.67x
	// tighter than that already-vetted "realistic minimum" number. The
	// concrete failure this invited: a provider answering in a genuinely
	// healthy, unremarkable ~400-600ms (very plausible real RTT/TLS
	// overhead, not evidence of anything broken, and a SYSTEMATIC
	// per-provider floor rather than independent jitter) would make ALL
	// IdentityEmailFetchMaxAttempts attempts time out IDENTICALLY every
	// single time -- retrying never helps against a consistent latency
	// floor above the per-attempt ceiling -- silently and PERMANENTLY
	// falling back to bot attribution for every message from every user on
	// an entirely healthy provider, while ALSO tripping M19's own Warn
	// log/identity_email_fetch_failures_total (see that counter's own doc
	// comment, internal/app/identitylink/retry.go) on every single one of
	// those messages: exactly the false-positive "the provider API is
	// broken" noise that counter exists to avoid, even though nothing was
	// actually broken.
	//
	// Raised to 800ms -- reusing SlackInteractivityIdentityFetchTimeout's
	// own already-vetted figure directly rather than inventing a new one,
	// since it is this codebase's own closest, already-defended precedent
	// for "one lightweight attempt at this exact call, under a tight
	// budget". This comfortably covers the realistic ~400-600ms
	// healthy-but-unremarkable case with genuine margin (200ms+) to spare,
	// so a normal, healthy provider succeeds within budget in the vast
	// majority of real-world cases, not just "technically fits the
	// arithmetic if everything is fast" -- while a real hang/dead provider
	// still fails within a bounded time so the retry loop can do its job.
	// Raising the per-attempt timeout back toward 10s-scale would blow the
	// ack budget again the way the ORIGINAL 10s value did, so
	// IdentityEmailFetchMaxAttempts was lowered from 3 to 2 (see that
	// field's own doc comment for why THIS lever, not a shorter per-attempt
	// timeout, was chosen) to keep the total worst case comfortably inside
	// Slack's real ~3s ack window -- see IdentityEmailFetchRetryBaseDelay/
	// IdentityEmailFetchRetryMaxDelay's own doc comment for the full
	// worst-case arithmetic and the headroom it leaves for the rest of the
	// handler's own work in the same request.
	IdentityEmailFetchTimeout time.Duration

	// IdentityEmailFetchMaxAttempts is how many times platform.Retry calls
	// the profile-email fetch before giving up (§13.2: "a provider
	// email-API failure is a retryable error, not an empty identity...
	// retry with backoff"). Not specified in the plan; originally chosen as
	// 3 -- enough to ride out a brief blip without indefinitely delaying
	// the webhook handler's own response (this whole retry loop runs
	// SYNCHRONOUSLY, inline, on the ingress request path -- see
	// internal/app/identitylink's own doc.go for why unbounded/background
	// retry, like domain/outbox's own persisted-schedule approach, is the
	// wrong shape for this specific call). The L5 audit fix kept this at 3
	// and fixed the real worst-case budget by shrinking the per-attempt
	// timeout instead (see IdentityEmailFetchTimeout's own doc comment) --
	// that shrink is what the HIGH audit fix below found unrealistically
	// tight.
	//
	// HIGH audit fix (see IdentityEmailFetchTimeout's own doc comment for
	// the full incident): once the per-attempt timeout was raised back to
	// a realistic 800ms, 3 attempts at 800ms no longer fits Slack's ~3s ack
	// budget with meaningful headroom (3x800ms alone is already 2.4s,
	// before any backoff wait or the rest of the handler's own work).
	// Lowered to 2 -- still genuine retry-with-backoff behavior (one retry
	// after the first failure), satisfying §13.2's own explicit
	// requirement, deliberately NOT reduced to 1 (which would remove retry
	// semantics the plan explicitly wants: a single blip on an otherwise
	// healthy provider would then never get a second chance). This is the
	// "reduce attempt count" lever, used instead of shrinking the
	// per-attempt timeout back down below a realistic figure -- see
	// IdentityEmailFetchTimeout's own doc comment for why THAT lever was
	// rejected as the primary fix. See IdentityEmailFetchRetryBaseDelay/
	// IdentityEmailFetchRetryMaxDelay's own doc comment for the full
	// worst-case arithmetic this field is one factor of.
	IdentityEmailFetchMaxAttempts int

	// IdentityEmailFetchRetryBaseDelay/IdentityEmailFetchRetryMaxDelay
	// configure platform.Retry's own doubling-capped-at-max backoff
	// between attempts -- mirrors domain/outbox.BackoffConfig's identical
	// shape, but MUCH shorter: this retry loop's own caller (a Slack/
	// Linear webhook handler) is still on the hook to answer promptly,
	// unlike outbox delivery's own background, persisted-schedule retry.
	//
	// Audit fix (L5, see IdentityEmailFetchTimeout's own doc comment for
	// the full incident): the PREVIOUS doc comment here claimed the worst
	// case "adds well under 1s of wall-clock time to the handler's own
	// critical path" -- true of the two backoff WAITS alone (200ms+400ms
	// at the old values), but this silently omitted that each of
	// IdentityEmailFetchMaxAttempts attempts is ITSELF bounded by
	// IdentityEmailFetchTimeout and can genuinely take that long if the
	// provider API hangs rather than erroring quickly -- the REAL worst
	// case is IdentityEmailFetchMaxAttempts x IdentityEmailFetchTimeout +
	// every backoff wait summed, not the backoff waits in isolation. This
	// mirrors how OutboxClaimDuration's own doc comment (audit fix H6) was
	// corrected to describe its real mechanism instead of an incomplete
	// one -- no more silent omission of the per-attempt timeout's own
	// contribution to the total.
	//
	// HIGH audit fix (see IdentityEmailFetchTimeout's own doc comment for
	// the full incident): with IdentityEmailFetchTimeout now 800ms and
	// IdentityEmailFetchMaxAttempts now 2, the REAL worst case -- 2
	// attempts at 800ms EACH genuinely timing out, plus the ONE backoff
	// wait between them, pessimistically at IdentityEmailFetchRetryMaxDelay
	// (150ms, a looser bound than the 100ms the actual, undoubled first
	// wait below would reach -- with only 2 attempts, platform.Retry's own
	// doubling never gets a second wait to double INTO) -- is
	// 2x800ms + 1x150ms = 1.75s total. That leaves 1.25s (~42%) of headroom
	// under Slack's own real ~3s webhook-ack budget (internal/adapters/
	// inbound/slack's own doc.go) for the REST of the handler's own work in
	// the same request (thread<->session mapping, turn creation, the
	// in-thread ack) -- comfortably more than the fast, no-network Postgres
	// work that remains actually needs, and a full 1.25s of absolute
	// margin, not just a technically-nonzero one. See internal/platform/
	// timeouts_test.go's own
	// TestDefaultTimeouts_IdentityEmailFetchWorstCaseTimingBudget, which
	// asserts this invariant directly against that external ~3s constant.
	// Linear's own equivalent path (internal/adapters/inbound/linear/
	// identity.go's own resolveActor) shares these SAME fields but has a
	// looser real budget of its own (~10s to post its one required
	// acknowledgment activity -- internal/adapters/inbound/linear's own
	// doc.go) -- comfortably protected by a fix sized for Slack's tighter
	// requirement, with no separate Linear-specific tuning needed.
	//
	// Chosen as 100ms/150ms (unchanged by the HIGH fix -- only the
	// attempt count and per-attempt timeout above needed retuning): the
	// ACTUAL (non-pessimistic) wait with only 2 attempts is a single
	// 100ms delay (the base; there is no second wait left to double into),
	// comfortably under the 150ms pessimistic bound used above.
	IdentityEmailFetchRetryBaseDelay time.Duration
	IdentityEmailFetchRetryMaxDelay  time.Duration

	// SlackInteractivityIdentityFetchTimeout bounds the ONE identity-
	// resolution profile-email fetch attempt Slack's own interactivity
	// path (internal/adapters/inbound/slack's decideAndUpdateMessage/
	// handleViewSubmission, interactive.go) allows itself, with
	// deliberately NO retry loop at all (unlike IdentityEmailFetchTimeout/
	// IdentityEmailFetchMaxAttempts' own general-purpose, retried budget,
	// used by the Events API ingress path instead) -- this path shares
	// Slack's own hard ~3s interactivity-ack window with DecidePlan's own
	// guarded-UPDATE transaction AND the reply to the click (see
	// SlackInteractivityAckTimeout's own doc comment), so there simply
	// isn't room for a multi-attempt backoff loop here. A
	// failed/timed-out fetch on this path defers to bot attribution for
	// THIS click; the SAME still-unlinked identity gets a full, properly-
	// retried resolution attempt the next time any OTHER event from it
	// arrives (an Events API message, a later click, a modal submission).
	// Not specified in the plan; chosen as 800ms -- for a button click, the
	// fetch is the first step of the decision, so Validate keeps it
	// strictly inside SlackInteractivityDecisionTimeout() (1700ms of the
	// 2500ms window, the reply's SlackInteractivityReplyTimeout kept
	// aside), with real margin left for the authorization check and
	// DecidePlan that follow it in the same share.
	//
	// HIGH audit fix (see IdentityEmailFetchTimeout's own doc comment): THIS
	// field's own 800ms was later reused, deliberately and directly, as
	// IdentityEmailFetchTimeout's own retuned per-attempt value too -- this
	// field was already this codebase's own closest, real-latency-grounded
	// precedent for "one lightweight attempt at this exact users.info/
	// GetUserEmail call", so the fix for that OTHER field's own
	// unrealistically-tight 300ms simply pointed back at this number rather
	// than inventing a new one. The two fields still serve genuinely
	// different budgets (this one shares a tighter 2500ms window with a DB
	// transaction and a second outbound call; IdentityEmailFetchTimeout
	// shares a looser ~3s window but is spent across up to
	// IdentityEmailFetchMaxAttempts attempts) -- they now simply agree on
	// what a single realistic attempt at this call costs.
	//
	// Like IdentityEmailFetchTimeout, this budget is sized for one call:
	// the auth.test call that learns the installation's own workspace runs
	// alongside users.info on its own budget (SlackInstallationTeamLookupTimeout)
	// and is never bounded by this one.
	SlackInteractivityIdentityFetchTimeout time.Duration

	// SlackInstallationTeamLookupTimeout bounds the one auth.test call
	// internal/adapters/outbound/slackapi makes to learn the workspace its
	// bot token belongs to -- the installation's own workspace, which
	// §13.2's definition of a verified Slack email compares each member's
	// team_id against. The client asks once, keeps the answer for its
	// lifetime, and shares one call in flight between every caller that
	// needs it. The call runs on its own context, bounded by this value and
	// never derived from a caller's: a profile-email attempt
	// (IdentityEmailFetchTimeout, SlackInteractivityIdentityFetchTimeout)
	// that gives up waiting leaves it running, so a slow first answer is
	// still cached for the next attempt instead of being cut off with every
	// attempt in turn. Started alongside users.info, and warmed once at
	// startup without blocking boot, outside the development stage.
	//
	// Not specified in the plan; chosen as 10s, SlackAckTimeout's figure
	// for a single Slack Web API call. Validate keeps it strictly longer
	// than either per-attempt budget: a lookup no longer than an attempt
	// would fail at exactly the latency the attempt itself tolerates, and
	// the workspace would never be learned.
	SlackInstallationTeamLookupTimeout time.Duration

	// IdentityLinkPromptTTL is how long a magic-link identity_link_prompts
	// row (§13.2 step 4: "a short-lived magic link") stays valid before
	// GetIdentityLinkPromptByNonceHash's own caller (internal/adapters/
	// inbound/identitylink's magic-link consume handler) must treat it as
	// expired. Not specified in the plan beyond "short-lived"; chosen as
	// 24h -- long enough that a Slack/Linear user who doesn't immediately
	// click the link (e.g. it arrives outside working hours) still has a
	// realistic same-day-ish window, but still bounded, unlike
	// UserSessionTTL's own "stay signed in" 30-day figure, which answers a
	// genuinely different question (how long a browser stays logged in,
	// not how long a one-time linking action stays offered).
	IdentityLinkPromptTTL time.Duration

	// IdentityEmailEvidenceMaxAge is how long an identity's verified email
	// counts as evidence for linking another identity automatically
	// (§13.2 step 2): only a GitHub or OIDC identities row -- one a person
	// signs in through -- with email_verified whose email_checked_at lies
	// within this age of the database clock is matched (internal/app/
	// identitylink.MatchUserIDs, queries/identities.sql's
	// ListVerifiedIdentityUserIDsByEmail). Every GitHub or OIDC sign-in
	// stamps the email its provider presents for that identity
	// (identitylink.RefreshSignInEvidence); a Slack or Linear row never
	// counts, whatever its stamp. Age never removes a link or stops it
	// resolving; it only stops its email counting as evidence.
	//
	// Not specified in the plan; chosen as 45 days, one UserSessionTTL plus
	// 15 days. Validate keeps it positive and longer than UserSessionTTL by
	// MinTimeoutMargin: someone who keeps using the web app signs in again
	// at least once per session, so their sign-in evidence never lapses. A
	// non-positive value would match nothing, so MatchUserIDs refuses it
	// with an error rather than silently matching no one.
	IdentityEmailEvidenceMaxAge time.Duration

	// --- Audit-remediation (completeness-vs-plan lens, GitHub PR-payload-
	// correctness batch): no ordering relationship with either invariant
	// chain above (or with any prior standalone addition), so -- per those
	// additions' own precedent -- a plain field with a sensible default,
	// not wired into a fake invariant link.

	// GitHubGetPRTimeout bounds a single internal/adapters/outbound/
	// githubapi.Adapter.GetPullRequest call (a real outbound GET
	// https://api.github.com/repos/{owner}/{repo}/pulls/{number}), made
	// synchronously from inside internal/adapters/inbound/github's own
	// webhook handler (H5 audit fix: resolving an issue_comment mention's
	// TRUE head branch/repo, since that event type's own payload never
	// carries them directly -- see headresolve.go's own doc comment) --
	// mirrors PRCreateTimeout's/SlackAckTimeout's own identical "a genuine
	// outbound network call made inline in a webhook handler must never
	// run against an unbounded context" precedent exactly. Not specified
	// in the plan (this fix postdates it); chosen as 10s, generous for a
	// single lightweight GitHub REST GET while still keeping the whole
	// webhook response prompt.
	GitHubGetPRTimeout time.Duration

	// GitHubResolveBaseBranchSHATimeout bounds a single
	// internal/app/ports.SourceControl.ResolveBranchSHA call made from
	// inside internal/app/reviewcontext.Fetch (finding F1 (§21.1's amendment)) --
	// a real outbound GET https://api.github.com/repos/{owner}/{repo}/
	// commits/{branch}, resolving the PR's own base branch to its LIVE
	// current tip, rather than trusting `pull_request.base.sha`
	// (verified against real GitHub PRs to be a per-PR cached snapshot
	// that lags the base branch's real tip by an unknown, sometimes
	// month-scale margin -- githubapi.PullRequest no longer even decodes
	// this field, D11; see ports.OpenPR.BaseSHA's own doc comment,
	// ports/sourcecontrol.go, for that same lag on the field that IS
	// still decoded, for a read-model-only purpose). A DISTINCT field
	// from RepoSHAResolutionTimeout (this
	// codebase's own convention: one named timeout per distinct
	// network-call type, even when two share the chosen value --
	// RepoSHAResolutionTimeout's own doc comment states this precedent
	// explicitly) -- that field bounds app/imagebuild's own pump-driven
	// resolution loop, a fundamentally different caller/context than
	// this one, made synchronously inline while a review turn's context
	// is being assembled. Not specified in the plan (this fix postdates
	// it); chosen as 10s, matching GitHubGetPRTimeout/
	// RepoSHAResolutionTimeout's own "lightweight GET, not a large data
	// transfer" reasoning exactly.
	GitHubResolveBaseBranchSHATimeout time.Duration

	// --- §19.3 standalone addition ("warm boot: fetch-aware git sync",
	// §19.3): no ordering relationship with either invariant chain above
	// (or with any prior Step's standalone additions), so -- per those
	// additions' own precedent -- a plain field with a sensible default,
	// not wired into a fake invariant link.

	// GitFetchStepTimeout bounds each individual network-bound git
	// subprocess internal/sandboxagent/gitclone.SyncAll now spawns as its
	// own new FIRST step, before the dirty-check/checkout/pop sequence
	// GitSyncStepTimeout already bounds (§19.3: "New step in syncOne,
	// before the dirty-check/checkout: `git fetch origin <resolved-branch>
	// <default-branch>`"): a `git ls-remote --symref origin HEAD` to
	// resolve the repo's real default-branch name, then one or two
	// `git fetch origin <ref>` calls (the default branch always; the
	// resolved session/explicit branch too, as a SEPARATE invocation when
	// it differs -- verified directly against real git, not assumed, that
	// a single `git fetch origin <branch> <default>` call is atomic: if
	// EITHER named ref does not exist on the remote, the whole invocation
	// fails with nothing fetched at all, which would silently deny
	// checkoutBranch's own origin/<default-branch> fallback preference
	// (§19.3 point 2) exactly in the common case -- an invented
	// "narvi/<sessionID>" branch that (by construction) almost never
	// exists upstream -- where that fallback matters most).
	//
	// A DISTINCT field from GitSyncStepTimeout is required, not a reuse of
	// it, because this is the ONE call this package makes that is
	// genuinely network-bound: every other git subprocess SyncAll spawns
	// (`git status`, `git stash push`/`pop`, `git rev-parse --verify`,
	// `git checkout`/`git checkout -b`) operates purely on the already-
	// on-disk repository (GitSyncStepTimeout's own doc comment: "every one
	// of these is local-only (no network)"). A local-only operation and a
	// real outbound git-over-HTTPS/SSH round trip to a remote host do not
	// share a realistic latency budget, exactly the same reasoning
	// RepoCloneTimeout already uses to stay a separate field from
	// GitSyncStepTimeout rather than collapsing the two.
	//
	// Not specified in the plan beyond "propose 90s, distinct from the
	// existing local-only 30s GitSyncStepTimeout" (§19.3 point 1); chosen
	// as exactly that proposed 90s -- generous enough that a real remote
	// under ordinary load, or a large default-branch delta on a first
	// warm-boot fetch against a genuinely stale image (§19.2's own
	// predicted 10-40 minute staleness window, kept small in practice only
	// because §19.1 bakes a FULL, non-shallow clone at build time), does
	// not spuriously trip the degrade policy (§19.3 point 3) merely for
	// running a bit long -- while still bounded well below
	// RepoCloneTimeout's own 5m (a fetch against an already-warm object
	// store is a much smaller delta than an initial full clone, so it
	// does not need that same budget).
	GitFetchStepTimeout time.Duration

	// --- §19.2 standalone addition ("warm boot: refresh pump + hook
	// policy", §19.2): no ordering relationship with either invariant chain
	// above (or with any prior Step's standalone additions), so -- per
	// those additions' own precedent -- a plain field with a sensible
	// default, not wired into a fake invariant link.

	// ImageRefreshCheckInterval is how often app/imagebuild.Builder's own
	// second pump phase (the freshness pump) polls every 'ready' shared
	// image_builds row, resolving each repo's CURRENT default-branch tip
	// and comparing it against that row's own built_repo_shas (§19.2).
	// §19.2 gives this explicitly: "propose 10 min" -- distinct from, and
	// much coarser than, ImageBuildPumpInterval's own 60s (that ticker
	// claims brand-new pending/failed builds, a comparatively urgent
	// warm-hit-vs-cold-boot concern; this one only ever affects an
	// ALREADY-ready row's own staleness window, which §19.2 itself frames
	// as "10-40 minutes... acceptable because staleness is no longer a
	// correctness boundary" -- ticking every 10 minutes is more than
	// frequent enough for a latency-only concern, and avoids hammering
	// GitHub's API with a tip-SHA check per repo per shared image far more
	// often than useful).
	ImageRefreshCheckInterval time.Duration

	// --- Audit fix standalone additions ("warm-boot image access
	// control", HIGH): no ordering relationship with either invariant
	// chain above (or with any prior Step's standalone additions), so --
	// per those additions' own precedent -- plain fields with sensible
	// defaults, not wired into a fake invariant link.

	// RepoAccessCheckTimeout bounds a single internal/app/ports.
	// SourceControl.RepoPermissions call made by internal/app/repoaccess's
	// Reader -- one outbound GitHub repo-info GET with a person's own token,
	// asking what their account may do on one repository. Its two callers
	// share that one Reader: the warm-boot image gate (app/sessionactor's
	// resolveAndSetImage, imageresolve.go), once per repository of a spawn
	// in a loop, and POST /api/sessions (httpapi's authorizeCallerRepos),
	// once per repository a new session names, while the request waits.
	// Each call is bounded individually (unless already cache-hit, see
	// RepoAccessCacheTTL below) so one slow repository cannot stall the
	// others. A question GitHub does not answer within it is no answer: the
	// warm boot falls back to the base image and the create answers 503.
	// Not specified in the plan; chosen as 10s, matching
	// RepoSHAResolutionTimeout/ContractsFingerprintResolutionTimeout's own
	// identical "lightweight call, not a large data transfer" reasoning --
	// this is the exact same shape of call (one bounded outbound GitHub
	// GET), just answering a different question. Validate requires it
	// positive: at zero, every question would fail before it is asked, so
	// every create would answer 503.
	RepoAccessCheckTimeout time.Duration

	// RepoAccessCacheTTL is how long internal/app/repoaccess's Reader
	// trusts a definitive answer (readable, with its push permission, or
	// not readable) about one (person, repository) before asking GitHub
	// again -- required to keep the warm-boot gate off the steady-state hot
	// path (§19.1/§19.2) and to spare POST /api/sessions a GitHub call per
	// create: unlike RepoSHAResolutionTimeout's own SHA resolution (drift-
	// sensitive, never cacheable -- §19.2's whole rationale for removing
	// it from the spawn path), repo ACCESS changes rarely, so it is safe
	// to cache with an ordinary TTL. Not specified in the plan; chosen as
	// 10 minutes, matching ImageRefreshCheckInterval's own identical
	// "acceptable staleness for an infrequently-changing fact" reasoning
	// (§19.2): an access removed on GitHub reaches both the next spawn or
	// restore and the next session create at most this long later. An
	// answer that is no answer (a timeout, a 5xx, a rate limit, a refused
	// token) is never cached. Validate requires it positive: at zero
	// nothing would ever be cached.
	RepoAccessCacheTTL time.Duration

	// SessionCreateRepoAccessDeadline bounds the whole check POST
	// /api/sessions makes that the caller's own GitHub account can read
	// every repository a new session names (httpapi's
	// authorizeCallerRepos): one question per distinct repository, in
	// series, each within RepoAccessCheckTimeout, all within this. A check
	// that has not finished by then answers 503 for the repository it had
	// reached, and nothing is written. The request's own size (the 1 MiB
	// body) is the only bound on how many repositories one create names, so
	// this is what bounds the time one create can spend asking GitHub. Not
	// specified in the plan; chosen as 45s. Validate requires it positive
	// and at least RepoAccessCheckTimeout plus MinTimeoutMargin (10s + 30s
	// = 40s as shipped), so one question can always finish within it; 45s
	// is that floor with 5s to spare, and far above what a create naming a
	// handful of repositories takes.
	SessionCreateRepoAccessDeadline time.Duration

	// RepoAccessCheckBreakerWindow bounds the sliding window
	// internal/app/repoaccess's Reader's own small in-memory circuit
	// breaker counts consecutive failures of the code host within -- only
	// the code host's own failures on the warm-boot image gate's questions
	// count: unreachable, a transport failure, RepoAccessCheckTimeout
	// passing while the gate still waits, a 5xx; never a rate limit, a
	// refused token, another 4xx, a caller that stopped waiting, or
	// anything a session create's question draws (a create reads the
	// breaker and records nothing on it) -- before it trips and
	// short-circuits every further
	// repo-access question that misses the cache straight to "no answer"
	// -- WITHOUT calling GitHub again -- for the rest of this window: the
	// warm boot falls back to the base image, and a session create answers
	// 503. Audit-remediation addition (correctness-availability, finding
	// #5): an indeterminate SCM failure is deliberately never
	// CACHED (RepoAccessCacheTTL above governs only genuine, definitive
	// verdicts), which on its own means a SUSTAINED outage/rate-limit
	// event would otherwise make EVERY subsequent spawn, for EVERY session
	// with repos, pay the full per-repo RepoAccessCheckTimeout again and
	// again for as long as the incident lasts -- reintroducing exactly the
	// "up to len(repos) * timeout of sequential GitHub latency per spawn"
	// cost class a prior fix's own commit message states was removed. This
	// breaker does not change the deny outcome (still fail-closed, exactly
	// like an uncached indeterminate failure already was) -- it only stops
	// paying for the network round trip once failures are clearly
	// systemic, shedding load the same way domain/sandbox.
	// EvaluateCircuitBreaker already does for sandbox-provider spawn
	// failures (reused directly here rather than duplicated, since it is
	// already a pure, generically-parameterized decision function). Not
	// specified in the plan (this fix postdates it); chosen as 2 minutes
	// -- short enough that a resolved outage is noticed and re-tried
	// promptly, comfortably shorter than RepoAccessCacheTTL's own 10
	// minutes (this is damping repeated NETWORK CALLS during a transient
	// failure, not caching an access verdict, so it does not need -- and
	// should not have -- that same long a window).
	//
	// U2 audit fix: at the Go zero value, the SAME
	// domain/sandbox.EvaluateCircuitBreaker vacuous-reset shape
	// CircuitBreakerWindow's own doc comment describes means this breaker
	// can never trip -- unlike that field, this one is not a security
	// control (the underlying access decision stays fail-closed either
	// way, per this doc comment's own "does not change the deny outcome"
	// paragraph above), so a zero value here reintroduces a cost/
	// availability regression (paying RepoAccessCheckTimeout again for
	// every check during a sustained outage, the exact blowup this field
	// exists to shed), not an authorization bypass. Still made
	// Validate()-mandatory (> 0) below, alongside CircuitBreakerWindow/
	// AutomationDispatchThrottleWindow: the audit finding this closes is
	// about the FAMILY of zero-value-permissive window fields, not only
	// the security-relevant members of it.
	RepoAccessCheckBreakerWindow time.Duration
	// --- Audit-remediation batch B2 addition: closes the imagebuild
	// refresh-pump crash window (see internal/app/imagebuild/doc.go and
	// migrations/000041_image_builds_refresh_lease.up.sql). No ordering
	// relationship with any invariant chain above -- a standalone field,
	// matching every other standalone addition's own precedent.

	// ImageRefreshClaimStaleAfter bounds app/imagebuild.Builder's own
	// refresh_in_progress claim LEASE: ClaimImageBuildForRefresh (and
	// ListReadyImageBuilds' matching predicate) treat a claim whose
	// refresh_started_at is older than this as abandoned and reclaimable,
	// healing a control-plane crash/SIGTERM/pod-eviction that lands
	// between ClaimImageBuildForRefresh and RecordImageRefreshSuccess/
	// RecordImageRefreshFailure -- see migrations/
	// 000041_image_builds_refresh_lease.up.sql's own doc comment for why
	// this is a lease (a bound compared against the claim's OWN
	// timestamp) rather than a startup sweep keyed to this process's own
	// boot time, which cannot safely distinguish an abandoned claim from
	// another pod's still-live one in a multi-pod deployment.
	//
	// Not specified by any plan section (this Step's own crash window was
	// originally, incorrectly, documented as "self-healing by
	// construction" -- audit-remediation batch B2 makes that true instead
	// of removing the false claim); chosen as 30 minutes, matching
	// ImageBuildBackoffMax's own exact value and its own reasoning: the
	// outer bound a legitimately slow but genuinely still-running attempt
	// should ever need (a refresh's own BuildImage call is the identical
	// provider operation attempt's own claim-time build uses, per
	// refreshBatchSize's own doc comment), comfortably above any plausible
	// single real build's duration while still reclaiming a genuinely
	// abandoned claim within a small, bounded number of
	// ImageRefreshCheckInterval (10m) ticks rather than leaving it wedged
	// for hours.
	ImageRefreshClaimStaleAfter time.Duration

	// --- Audit-remediation batch B7 addition: bounds each binary's own
	// deferred OTel shutdown/flush (see each main.go's own shutdownOTel
	// call). No ordering relationship with any invariant chain above -- a
	// standalone field, matching every other standalone addition's own
	// precedent.

	// OTelShutdownTimeout bounds platform.SetupOTel's own returned shutdown
	// func wherever either binary calls it: cmd/sandbox-agent's own
	// deferred shutdownSandboxAgentOTel(ctx) call, and (as of §33)
	// cmd/control-plane's own deferred shutdownControlPlaneOTel(ctx) call --
	// each against a fresh background context, never that binary's own
	// long-lived one (see either main.go's own doc comment: by the time
	// either deferred call runs, that context may already be canceled).
	//
	// Originally scoped to sandbox-agent alone: a single boot+session
	// process for which this really is "the last chance before the process
	// exits", unlike control-plane's own identical-looking call, which was
	// deliberately left UNBOUNDED at the time -- a long-running daemon gets
	// another periodic export anyway even if one flush is somehow missed,
	// and a bare stdout write essentially never hangs. §33 removes that
	// asymmetry: once control-plane can point SetupOTel at a real OTLP
	// endpoint (Config.OTLPEndpoint), its own shutdown flush becomes a
	// genuine network call to an operator's collector, with a real hang
	// mode a stdout write never had -- a down/unreachable collector must
	// not be allowed to block that long-running daemon's own graceful exit
	// past its configured grace period either. This field now bounds both
	// calls identically. Without a bound, a backpressured stdout exporter
	// (a slow/blocked log collector, a full pipe buffer under load, ...) or
	// an unreachable OTLP collector would let metric.NewPeriodicReader/
	// tracerProvider.Shutdown's own synchronous flush block a deferred call
	// indefinitely, hanging process teardown past whatever grace period the
	// orchestrator expects. Not specified in the plan; chosen as 10s,
	// matching ShutdownGracePeriod/ProcessStopGracePeriod's own "not
	// specified; chosen" precedent for a bounded-but-generous final-
	// teardown wait -- generous enough for either an in-process stdout
	// write or one bounded network flush attempt.
	OTelShutdownTimeout time.Duration

	// --- Batch fix/deny-unlinked-github-actors addition: bounds the
	// anti-spam dedupe window for the "please sign in via GitHub OAuth"
	// reply internal/adapters/inbound/github's own handler.go now posts
	// when an unlinked commenter's mention is denied. No ordering
	// relationship with any invariant chain above -- a standalone field,
	// matching every other standalone addition's own precedent.

	// GitHubActorNoticeTTL bounds how long a
	// github_actor_link_notices.notified_at row (migrations/
	// 000043_github_actor_link_notices.up.sql) suppresses a repeat
	// "please sign in" reply to the SAME still-unlinked commenter on the
	// SAME PR. A deliberately DISTINCT constant from IdentityLinkPromptTTL
	// above, even though both are currently 24h and both gate a
	// GitHub-adjacent "tell the user to link their account" notice: that
	// field bounds how long a Slack/Linear magic-LINK stays clickable (an
	// auto-linking mechanism GitHub has no equivalent of, see
	// actorauthz.AuthorizeLinkedActor's own doc comment); this field
	// bounds how long this package waits before repeating an ORDINARY
	// comment reply that carries no bearer secret at all. Collapsing the
	// two into one shared constant would make a future, independent
	// change to either policy (e.g. shortening the magic-link expiry for
	// security reasons) silently also retune this unrelated anti-spam
	// window. Not specified in the plan (this fix postdates it); chosen
	// as 24h, matching IdentityLinkPromptTTL's own "not specified beyond
	// short-lived" reasoning -- long enough that a repeat mention within
	// the same working day doesn't re-spam the PR thread, short enough
	// that a genuinely still-unlinked commenter is reminded again on
	// their next active day rather than only once, ever.
	GitHubActorNoticeTTL time.Duration

	// --- §8.2 standalone addition ("review sessions", §8.2): no
	// ordering relationship with either invariant chain above (or with any
	// prior standalone addition), so -- per those additions' own precedent
	// -- a plain field with a sensible default, not wired into a fake
	// invariant link.

	// GitHubPRDiffTimeout bounds a single internal/adapters/outbound/
	// githubapi.Adapter.GetPullRequestDiff call -- a real outbound GET
	// against GitHub's own pulls/{number} endpoint, content-negotiated for
	// the raw unified-diff media type rather than pullRequestResponse's own
	// JSON shape. Made synchronously, inline, by whichever review-session
	// trigger path (a PR @mention, a label retrigger, or the manual
	// re-review REST button) is about to create or reuse a review turn --
	// mirrors GitHubGetPRTimeout's own identical "a genuine outbound
	// network call made inline in a webhook/request handler must never run
	// against an unbounded context" precedent. A DISTINCT field from
	// GitHubGetPRTimeout (not a reuse), because a PR's own diff can
	// legitimately be far larger than its plain JSON resource -- a large
	// refactor or a vendored/generated-file change can genuinely take
	// longer to transfer than the small pullRequestResponse payload
	// GitHubGetPRTimeout bounds. Not specified in the plan (this Step
	// postdates it); chosen as 20s -- double GitHubGetPRTimeout's own 10s,
	// generous for a real, possibly-large diff transfer while still
	// keeping the triggering request/webhook response prompt. This fetch
	// is always best-effort (internal/app/reviewcontext.Fetch's own doc
	// comment): a timeout here degrades to "no pre-fetched diff", never a
	// reason to fail the review session's own turn creation.
	GitHubPRDiffTimeout time.Duration

	// GitHubConventionsTimeout bounds reading a repository's conventions
	// files for a review (internal/app/reviewattempt.ReadConventions): the
	// default branch's commit when it is not already known, then the files,
	// at once. They are read while the diff is, so they cost a review time
	// only when they outlast it, and then no more than this: past it the
	// review runs without its bundle. Short because a webhook delivery reads
	// them before its turn exists, and GitHub closes the connection of one
	// that takes about 10s. Standalone. Not specified in the plan; 3s for up
	// to three small reads in a row.
	GitHubConventionsTimeout time.Duration

	// --- §15 standalone addition ("release PR review", §15.2): no
	// ordering relationship with either invariant chain above (or with any
	// prior standalone addition), so -- per those additions' own precedent
	// -- a plain field with a sensible default, not wired into a fake
	// invariant link.

	// GitHubListMergedBetweenTimeout bounds ONE internal/adapters/outbound/
	// githubapi.Adapter.ListMergedBetween call -- a caller wraps its own
	// ctx with this before calling, mirroring GitHubPRDiffTimeout's own
	// identical "a genuine outbound network call must never run against
	// an unbounded context" precedent. Distinct from (and MUCH more
	// generous than) every other GitHub-flavored timeout in this struct:
	// ListMergedBetween is not one lightweight REST call but a bounded
	// SEQUENCE of them -- one compare, one revert search, plus up to six
	// further calls per discovered constituent PR, capped at
	// githubapi.maxConstituentPRs (100) -- so this budget covers the
	// WHOLE sequence, never a single request. Not specified in the plan
	// (this Step postdates it); chosen as 2 minutes: generous enough for
	// a real release cut bundling dozens of PRs against GitHub's real API
	// latency, while this check is always best-effort on the caller's own
	// side (internal/app/releasereview) -- a timeout here degrades to "no
	// manifest posted for this release PR", never a reason to fail
	// session creation itself.
	GitHubListMergedBetweenTimeout time.Duration

	// --- Blocking-finding fix #1 standalone addition ("release PR
	// review", §15.2): no ordering relationship with either invariant
	// chain above (or with any prior standalone addition) EXCEPT the one
	// explicit pairwise check Validate() adds just for this pair below --
	// per those additions' own precedent, otherwise plain fields with
	// sensible defaults.

	// ReleaseManifestCheckPumpInterval is how often
	// internal/app/releasereview.Worker (the background loop that claims
	// release_manifest_pending rows and runs the actual manifest check --
	// see migrations/000050_release_manifest_pending.up.sql's own doc
	// comment for the full "why") polls for rows to claim -- mirrors
	// OutboxPumpInterval's own ticker-driven shape. Not specified in the
	// plan (this fix postdates it); chosen as 10s -- a release PR's own
	// manifest check is not a live notification a human is actively
	// watching a chat thread for the way an ordinary outbox row is
	// (OutboxPumpInterval's own 5s reasoning), so this can poll a little
	// less aggressively without meaningfully delaying a maintainer who
	// will spend minutes reviewing the release PR regardless.
	ReleaseManifestCheckPumpInterval time.Duration

	// ReleaseManifestCheckTimeout bounds ONE internal/app/releasereview.
	// Worker attempt at running the actual manifest check
	// (internal/app/releasereview.Run) for a single claimed row -- the
	// SAME call the webhook handler used to make inline, now run on the
	// Worker's own long-lived loop instead, decoupled from any webhook
	// request's own context/lifetime (blocking-finding fix #1). MUST
	// stay comfortably above GitHubListMergedBetweenTimeout (enforced by
	// Validate() below): Run's own inner context.WithTimeout(ctx,
	// GitHubListMergedBetweenTimeout) call takes the EARLIER of its own
	// duration and whatever deadline this outer context already carries
	// (context.WithTimeout's own documented behavior) -- a
	// ReleaseManifestCheckTimeout shorter than GitHubListMergedBetweenTimeout
	// would silently truncate the very budget that field's own doc
	// comment describes, defeating the point of that generous 2-minute
	// allowance. Not specified in the plan; chosen as 3 minutes --
	// GitHubListMergedBetweenTimeout's own 2 minutes plus a full extra
	// minute of margin for the JSON-marshal/outbox-insert work Run does
	// after ListMergedBetween itself returns.
	ReleaseManifestCheckTimeout time.Duration

	// --- §3.5 standalone addition ("automations: engine", §3.5): the
	// two sweep thresholds are explicit in the plan ("orphaned starting
	// runs >5 min, running >90 min"); the two poll intervals are not, and
	// -- per every prior pump-interval addition's own precedent
	// (ReconcilerInterval/ImageBuildPumpInterval/OutboxPumpInterval) --
	// are plain fields with a sensible default, wired into ONE new
	// invariant check each below (mirroring ReconcilerInterval's own
	// pairwise link with ReconcilerOrphanConfirmationPeriod exactly): the
	// sweep must poll comfortably more often than the shortest threshold
	// it is responsible for confirming, or a run that just crosses
	// AutomationRunStartingOrphanThreshold could sit unswept for far
	// longer than that threshold's own name implies.

	// AutomationEnginePumpInterval is how often internal/app/automation.
	// Engine's own main loop polls for pending invocations to fan out and
	// in-flight runs to reconcile against their linked sessions' turn
	// history -- mirrors ReconcilerInterval/ImageBuildPumpInterval's own
	// ticker-driven shape. Not specified in the plan; chosen as 60s,
	// matching ReconcilerInterval's own cadence -- an automation's own run
	// is not a live chat a human is actively watching (OutboxPumpInterval's
	// own 5s reasoning does not apply here), so this can poll a good deal
	// less aggressively without meaningfully delaying a fire-and-forget
	// background job.
	AutomationEnginePumpInterval time.Duration

	// AutomationSweepInterval is how often internal/app/automation.Engine's
	// own recovery-sweep loop polls for orphaned runs (§3.5's own two
	// sweep thresholds, immediately below) -- mirrors
	// ReconcilerOrphanConfirmationPeriod's own debounce-poll shape, just
	// applied to a threshold read directly off a persisted timestamp
	// rather than an in-memory first-seen map (app/automation's own sweep
	// needs no cross-tick debounce state the way app/reconciler's orphan
	// confirmation does -- a run's own started_at/running_at is already
	// durable, so "has this been true continuously" is answered by a
	// single comparison against `now`, not by remembering what a PRIOR
	// tick observed). Not specified in the plan; chosen as 60s, matching
	// AutomationEnginePumpInterval's own cadence -- comfortably below
	// AutomationRunStartingOrphanThreshold (5 min) with wide margin
	// (enforced by Validate() below), so a run that just crosses either
	// threshold is reaped within roughly one tick, not many.
	AutomationSweepInterval time.Duration

	// AutomationRunStartingOrphanThreshold is §3.5's own explicit sweep
	// threshold: "orphaned starting runs >5 min" -- a run whose own
	// started_at is older than this, with automation.DeriveRunStatus still
	// reporting RunStatusStarting, is swept to RunStatusFailed via
	// automation.RunTriggerOrphanTimeout. §3.5, explicit.
	AutomationRunStartingOrphanThreshold time.Duration

	// AutomationRunRunningOrphanThreshold is §3.5's own explicit sweep
	// threshold: "running >90 min" -- a run whose own running_at is older
	// than this, with automation.DeriveRunStatus still reporting
	// RunStatusRunning, is swept the same way. §3.5, explicit.
	AutomationRunRunningOrphanThreshold time.Duration

	// AutomationCronGranularity is §8.4's own ("automations: triggers &
	// extras", §8.4) cron-trigger evaluation bucket size: internal/domain/
	// automation.CronMatches evaluates a schedule against a whole UTC
	// minute, and internal/app/automation's own trigger pump (triggerpump.go)
	// truncates `now` to this same duration to compute the CAS-guarded
	// "already fired for this bucket" key (automations.last_cron_fired_at).
	// Not a tunable knob the way the pump intervals above are -- it is a
	// STRUCTURAL constant (a standard 5-field cron schedule's own finest
	// resolution IS one minute, by definition of the format itself, not a
	// choice this codebase made) -- but every time.Duration unit literal
	// in this codebase lives here regardless (§5.4/§11, mechanically
	// enforced by tools/lint/narvichecks/notimeliteral), so this is that
	// one literal's own single home, referenced by name everywhere else
	// rather than written as a bare `time.Minute` a second time.
	AutomationCronGranularity time.Duration

	// AutomationCronCatchUpWindow is the review-fix companion to
	// AutomationCronGranularity above (adversarial-review finding: "cron
	// trigger pump has no catch-up for missed evaluations"): how far back a
	// control-plane restart or a stalled tick may backfill missed cron
	// minutes. Before this field existed, EvaluateCronTriggersOnce
	// (app/automation's own triggerpump.go) compared ONLY the exact current
	// instant against each schedule (domainautomation.CronMatches) -- a
	// point-in-time predicate, not a range query -- so any gap between two
	// consecutive evaluations wider than one AutomationEnginePumpInterval
	// tick (a routine deploy, a slow tick, a GC pause) silently and
	// permanently lost that minute's own fire, with no log line and no
	// retry path. Every other time-driven path in this codebase
	// (session_timers' fires_at <= now(), outbox's next_attempt_at <=
	// now(), image_builds' next_retry_at <= now()) is inherently
	// catch-up-safe after downtime by virtue of being a range/threshold
	// query -- this field makes cron trigger evaluation the same way:
	// app/automation's own trigger pump now evaluates the WINDOW
	// (max(last_cron_fired_at, now-AutomationCronCatchUpWindow), now] via
	// domainautomation.CronMatchesWithin, firing at most once per tick even
	// if multiple buckets inside that window matched.
	//
	// Deliberately NOT unbounded ("catch up from whenever this automation
	// last fired, no matter how long ago") -- an automation whose own
	// engine was down for days should not suddenly fire once for a
	// schedule that silently accumulated a long backlog; capping the
	// look-back keeps a legitimately long outage's own catch-up behavior
	// identical to a short one (fire at most once, for the most recent
	// missed bucket still inside the window), rather than scaling with
	// outage length. 10 minutes is chosen as comfortably wider than a
	// single AutomationEnginePumpInterval tick (60s) plus real-world
	// restart/rolling-deploy latency, while still being "the same day,
	// basically immediately" from an operator's own point of view -- not
	// specified by the plan, so this codebase's own established
	// "generous, round, clearly-justified default" precedent applies
	// (ProviderHTTPClientTimeout, OutboxClaimDuration, etc.).
	AutomationCronCatchUpWindow time.Duration

	// AutomationDispatchMaxAttempts/AutomationDispatchRetryBaseDelay/
	// AutomationDispatchRetryMaxDelay configure platform.Retry's own
	// doubling-capped-at-max backoff around the live GitHub/Linear
	// webhook-dispatch path's own two Postgres round trips (app/
	// automation's own githubdispatch.go/lineardispatch.go: listing
	// active automations, and creating an invocation) -- D6 audit fix
	// (confirmed finding: "a transient error... is logged and swallowed
	// while the handler keeps the claim and still answers 200... the
	// automation permanently never fires, and even a manual redelivery is
	// skipped as a duplicate"). Mirrors SandboxSecretFetchMaxAttempts/
	// SandboxSecretFetchRetryBaseDelay/SandboxSecretFetchRetryMaxDelay's
	// own identical shape (a foreground, in-process retry bounded by the
	// caller's own request budget) -- deliberately NOT a fix that touches
	// the shared webhook_deliveries claim (see D1's own doc comment,
	// invocationenqueue.go: that claim's lifetime is owned by the
	// @mention/AgentSessionEvent pipelines, not this consumer's to
	// release or hold onto). A genuinely transient Postgres error now
	// self-heals within the SAME request via this bounded inline retry,
	// with no need to ever touch the claim in either direction. Chosen as
	// 3 attempts / 250ms base / 1s max: this call sits inline on a real
	// GitHub/Linear webhook's own request path (unlike sandbox boot's
	// generous 240s FirstConnectBudget), so the worst case (3 attempts at
	// whatever the per-call Postgres timeout already is, plus two backoff
	// waits pessimistically at the 1s cap) must stay small relative to a
	// webhook provider's own delivery timeout (GitHub warns above ~10s).
	AutomationDispatchMaxAttempts    int
	AutomationDispatchRetryBaseDelay time.Duration
	AutomationDispatchRetryMaxDelay  time.Duration

	// AutomationDispatchTotalBudget is D18 audit fix (confirmed, MEDIUM
	// finding: "the retry budget multiplies inside a loop"). The three
	// fields immediately above bound a SINGLE Postgres round trip's own
	// worst case (750ms of sleep at today's defaults: 250ms then 500ms,
	// per this file's own doc comment above) -- but
	// DispatchGitHubWebhookEvent/DispatchLinearWebhookEvent (githubdispatch.go/
	// lineardispatch.go) call platform.Retry TWICE PER MATCHING AUTOMATION
	// (checkDispatchThrottle, then createInvocationForDeliveryWithRetry),
	// inside a `for _, row := range rows` loop over every active
	// automation of this trigger type -- so the inline webhook request's
	// own worst-case backoff is that single-call bound multiplied by
	// however many automations this delivery's trigger type happens to
	// have configured, not the single-call bound itself. A webhook
	// handler that sleeps for several seconds risks the provider's own
	// delivery timeout (GitHub warns above ~10s, this file's own doc
	// comment above) firing first, which redelivers the SAME event --
	// interacting badly with the very redelivery-dedup D1 built this
	// whole path around. This field bounds the TOTAL wall-clock time
	// DispatchGitHubWebhookEvent/DispatchLinearWebhookEvent may spend
	// (via a single context.WithTimeout wrapping the entire listing-plus-
	// per-automation-loop body, not a per-call budget), regardless of how
	// many automations match -- every platform.Retry call inside already
	// shares that one ctx and returns ctx.Err() promptly once it expires
	// (platform.Retry's own doc comment), so this is a genuine cap, not
	// merely a suggestion an individual call could ignore.
	//
	// # U1 audit fix: sized against the retry chain it must contain, not a guess
	//
	// Confirmed HIGH finding: this field used to be a flat "3 seconds,
	// chosen" literal, picked independently of
	// AutomationDispatchMaxAttempts/RetryBaseDelay/RetryMaxDelay -- smaller
	// than the retry chain's own worst case for even TWO matching
	// automations (a single call's own worst case is
	// platform.RetryWorstCaseSleep(MaxAttempts, RetryBaseDelay,
	// RetryMaxDelay) = 750ms at today's retry defaults; ONE matching
	// automation alone already spends 3 such calls -- list, throttle,
	// create = 2.25s -- leaving only 750ms for a SECOND automation's own 2
	// calls, which need 1.5s). Exhausting the shared budget mid-retry used
	// to be indistinguishable from EvaluateDispatchThrottle's own genuine
	// "too many invocations" verdict, in both the log line and
	// checkDispatchThrottle's own return value -- see
	// dispatchGateVerdict's own doc comment (githubdispatch.go) for the fix
	// to THAT half. This field's own half: DefaultTimeouts() now computes
	// it as platform.RetryWorstCaseSleep(MaxAttempts, RetryBaseDelay,
	// RetryMaxDelay) * 7 -- the list call (1) plus 3 reference matching
	// automations, each fully retried (2 calls each) -- rather than a bare
	// literal, so raising the retry parameters can never silently shrink
	// this budget's own real coverage relative to them again. Validate()
	// below additionally REQUIRES this field to cover at least the list
	// call plus ONE matching automation's own full retry chain, with one
	// more single-call worst case of margin (4x a single call's own worst
	// case) -- the smallest floor that still guarantees the AUTOMATION-COUNT
	// dimension this budget is actually sized against: the first matching
	// automation in any delivery is never starved of ITS OWN full attempt
	// count by a SECOND, THIRD, ... matching automation ahead of it in the
	// same loop (D18's own original defect -- the retry budget multiplying
	// inside a loop). There is deliberately no value here that is "enough"
	// for an unbounded number of matching automations: a delivery matching
	// more than this default's own reference count (3) degrades gracefully
	// instead (the 4th+ automation's own calls fall back to a distinctly
	// logged, distinctly returned dispatchGateBudgetExhausted/
	// dispatchBudgetExhausted verdict once the shared budget can no longer
	// fit another full chain, rather than being silently truncated
	// mid-backoff and misread as an ordinary throttle decision).
	//
	// # W1 audit fix: what this floor does NOT cover
	//
	// Confirmed HIGH finding: RetryWorstCaseSleep sums ONLY the SLEEP
	// between failed attempts (its own doc comment, retry.go) -- it carries
	// no term for a call's own EXECUTION time, yet this budget bounds a
	// single wall-clock context.WithTimeout (dispatchTotalBudgetContext)
	// that must ALSO cover however long ListActiveGitHubAutomations/
	// ListActiveLinearAutomations/CountRecentInvocations/CreateForDelivery
	// themselves take to run -- none of which carries a per-call timeout of
	// its own (platform.Retry's own doc comment: "does not additionally
	// wrap each fn() call with its own timeout"), and this repository has
	// no Postgres statement_timeout anywhere either. So the guarantee above
	// is honest only along the AUTOMATION-COUNT axis (how many matching
	// automations get their full attempt count), never along a LATENCY
	// axis this field was never sized against: reproduced directly against
	// this exact function with the shipped defaults below -- at 0/0.5/1s of
	// per-call latency the first (and only) matching automation's own
	// create call still completes its full attempt count; at 2s of
	// per-call latency it does not, and the shared budget expires mid-retry
	// (surfacing as dispatchGateBudgetExhausted/dispatchBudgetExhausted,
	// never silently). Two remedies were considered and rejected: inflating
	// this floor collides with this field's own "small fraction of GitHub's
	// ~10s delivery timeout" constraint two paragraphs below and
	// reintroduces an arbitrary literal picked to make a specific latency
	// pass, not a principled bound; adding a genuine per-call timeout to
	// the three dispatch queries (and re-deriving this floor from
	// attempts*perCallTimeout+sleep instead of sleep alone) is the more
	// complete fix but a materially larger change than this batch's own
	// scope -- filed, not attempted here (see the PR body for the full
	// argument). What this fix DOES do: the claim above is now scoped to
	// what the mechanism actually guarantees, and W4's own fix
	// (githubdispatch.go) makes the resulting drop OBSERVABLE to an
	// operator rather than only a log line, since a latency-driven
	// exhaustion is exactly as real a drop as a count-driven one.
	// A genuinely unbounded-N design would need dispatch to move off the
	// request path entirely (e.g. an outbox-style deferred dispatch,
	// mirroring how fan-out itself is already decoupled from invocation
	// creation via Engine's own background pump, doc.go) -- a materially
	// larger architectural change this fix does not attempt; see the PR
	// body for the full argument.
	//
	// Zero (the Go zero value -- an UNCONFIGURED Timeouts, e.g. a minimal
	// test rig's own bare Config{} literal) is deliberately NOT treated as
	// "expire immediately": DispatchGitHubWebhookEvent/
	// DispatchLinearWebhookEvent's own dispatchTotalBudgetContext helper
	// (githubdispatch.go) falls back to "no additional cap" (ctx passed
	// through unchanged) for budget <= 0, never a bare
	// context.WithTimeout(ctx, 0) -- which would create an
	// already-expired context and fail EVERY dispatch closed, regardless
	// of event type, the instant it is used. Caught by this batch's own
	// new machine-origin dispatch test failing with "context deadline
	// exceeded" against a test rig that never set this field. This
	// zero-value fallback is UNAFFECTED by Validate()'s own new floor
	// above: Validate is never implicitly run by a minimal test rig that
	// leaves Timeouts at its Go zero value, only by real configuration
	// (platform.Load) -- a real, non-zero-but-too-small budget is what the
	// new check rejects, not the deliberate "unconfigured" zero case.
	AutomationDispatchTotalBudget time.Duration

	// AutomationDispatchThrottleWindow is D8's own audit fix (confirmed,
	// SECURITY finding: "unbounded invocations" -- every matching webhook
	// delivery creates a brand-new invocation with no per-automation
	// throttle, coalescing, or in-flight cap, so an attacker-controlled
	// (or merely noisy, e.g. a CI system posting comments) event stream on
	// a public repo creates unbounded invocations, each fanning out into
	// up to MaxFanOutTargets sandboxed agent sessions). Bounds how far
	// back app/automation's own dispatch path counts a single
	// automation's own already-created invocations
	// (CountRecentAutomationInvocations) before comparing against
	// domainautomation.DispatchThrottleThreshold -- see that constant's
	// own doc comment for why counting, not a circuit-breaker-style
	// consecutive-FAILURE count, is the right shape reused here (this
	// counts INVOCATIONS, regardless of outcome, not failures). Chosen as
	// 5 minutes, mirroring CircuitBreakerWindow's own identical value and
	// identical "a short, real-time window, not a long lookback" reasoning
	// -- not specified by the plan.
	//
	// # U2 audit fix, SECURITY: zero fails OPEN, so Validate() now requires this field to be set
	//
	// Confirmed HIGH finding: checkDispatchThrottle (githubdispatch.go)
	// computes `since := time.Now().Add(-AutomationDispatchThrottleWindow)`
	// -- at the Go zero value, since == now(), CountRecentInvocations
	// counts rows created at-or-after "now", which is always (approximately)
	// zero, so domainautomation.EvaluateDispatchThrottle(0) is always true
	// and this control never throttles anything, for any automation, ever.
	// Validate() used to accept this silently (it only ever checked
	// PAIRWISE ordering between two named fields, never that a field is set
	// at all) -- this field participates in no pairwise chain, so nothing
	// caught it. Validate() below now requires AutomationDispatchThrottleWindow
	// > 0 directly, exactly like CircuitBreakerWindow/
	// RepoAccessCheckBreakerWindow immediately below (both share the
	// IDENTICAL fail-open shape: domain/sandbox.EvaluateCircuitBreaker's own
	// "time since last failure >= window" check is vacuously true at
	// window == 0, resetting/allowing on every call) -- the three fields
	// this audit found in this exact "a count/elapsed-time-vs-window
	// comparison that is vacuously permissive at window == 0" shape,
	// out of every duration field this struct carries. See
	// TestValidate_RequiresPositiveFields (timeouts_test.go) for the
	// mutation-verified pin, and Load's own doc comment (config.go) for why
	// this now becomes a startup failure rather than a silently-disabled
	// control in production (DefaultTimeouts() is the ONLY source
	// platform.Load wires Config.Timeouts from -- there is no separate
	// per-field override to independently verify).
	AutomationDispatchThrottleWindow time.Duration

	// The probe of a model added in Settings (technical plan §45.3,
	// internal/app/modelprobe): a session the control plane creates with
	// one turn per declared effort, whose verdict makes the model active
	// at the pin its turns ran on.
	//
	// AddedModelProbePumpInterval is how often each replica's runner
	// queues the automatic probes (a pin bump's re-probe, an inconclusive
	// probe's retry), starts the queued probes of its pin, and reads its
	// running probes for a verdict. Validate keeps it positive.
	AddedModelProbePumpInterval time.Duration
	// AddedModelProbeDeadline bounds a running probe: past it, from the
	// probe's start, its verdict is inconclusive (deadline) whatever its
	// turns did, and its session is stopped, so a probe never stays
	// running. Validate keeps it at least MinTimeoutMargin above
	// FirstConnectBudget plus TurnDeadline: a probe's first turn may wait
	// for its sandbox's first connection and then run to its own deadline,
	// which ends the turn first, so a slow first turn is read as the
	// turn's own outcome, not the probe's deadline.
	AddedModelProbeDeadline time.Duration
	// AddedModelProbeInconclusiveBackoff is how long after an inconclusive
	// probe its automatic retry waits (added_model_probes.not_before).
	// Validate keeps it positive.
	AddedModelProbeInconclusiveBackoff time.Duration
	// AddedModelProbeMaxInconclusive is how many inconclusive probes in a
	// row, at one revision and pin, stop the retries: the model then reads
	// probe_inconclusive until an administrator asks for a probe again.
	// Validate keeps it at least 1.
	AddedModelProbeMaxInconclusive int

	// ModelRouterRatingTimeout bounds the model router's one rating call
	// per session (technical plan §50.4): the request timeout of the
	// control plane's model port the rater calls through, configured on a
	// client of its own that makes one attempt per call (never retried),
	// so it bounds the whole call; never raced against a second context
	// deadline (§18.1). A call that does not answer within it fails, and
	// the session is routed at the version's no-rating level. An answer
	// that never arrives (its actor stopped, or the process) is decided
	// late once this and ModelRouterRatingGrace have passed since the call
	// started, by the actor holding the session then (A6). 10 s, as
	// IntentClassifierLLMTimeout's call over a short prompt. Validate keeps
	// it positive and above ModelRouterRatingGrace.
	ModelRouterRatingTimeout time.Duration
	// ModelRouterRatingGrace is how long after a session's first turn is
	// dispatched its rating may still decide the session (§50.4): an
	// answer after it is recorded late and never applied, and the session
	// is routed at the no-rating level. In shadow nothing waits for it; it
	// says what enforcing would have decided at the same instant. 600 ms:
	// the rating runs while the sandbox boots, and a warm sandbox waits at
	// most this long. Validate keeps it positive.
	ModelRouterRatingGrace time.Duration
	// ModelRouterReadoutWindow bounds the model router's readout (GET
	// /api/model-router/readout, technical plan §50.6): it counts the
	// sessions considered, and the labelled sessions it suggests factors
	// from, within this window back from the request, a since further back
	// read as the window's start -- the "explicit active/recent window,
	// never an unbounded scan" discipline PlatformAnalyticsWindow applies to
	// every other platform-wide analytics read, at the same 30 days ("a
	// month of history is long enough for a stable rollup, bounded"). A
	// distinct field: it bounds the router's record, session_routing, not
	// the sessions' and turns' rollups. platform.MaxModelRouterReadoutSessions
	// and platform.MaxModelRouterReadoutLabels bound how many rows a request
	// reads within it. Validate keeps it positive.
	ModelRouterReadoutWindow time.Duration

	// EvalLiveRunDeadline bounds a live run of the review bench
	// (technical plan §21.5, internal/evalbench's RunLive): past it, no
	// case starts and the case in flight is cut, reading not measured
	// (run_deadline). Each case runs under TurnDeadline itself, the time a
	// reviewer gets in production, read rather than copied, so Validate
	// keeps this at least MinTimeoutMargin above TurnDeadline: one case
	// that runs to its own deadline never reads as the run's. The live
	// workflow's job timeout sits above it, with time to write and upload
	// the set.
	EvalLiveRunDeadline time.Duration

	// EvalLiveStopDrain bounds how long a live run's case, once stopped
	// (its ceiling reached, its deadline passed), waits for the runtime to
	// end the turn it was told to stop, so that the steps the runtime
	// reports as it ends still reach the run's meter (spent after the
	// stop) rather than being dropped with a cancelled turn. Validate keeps
	// it positive and at least MinTimeoutMargin under TurnDeadline: a
	// stopped case never waits as long as a whole turn.
	EvalLiveStopDrain time.Duration

	// --- §4.1 standalone additions ("RWX provider + previews", §4.1.1):
	// RWXCLIExecTimeout has no ordering relationship with either invariant
	// chain above (or with any prior standalone addition), so — per those
	// additions' own precedent — a plain field with a sensible default, not
	// wired into a fake invariant link. RWXSandboxInactivityTimeout DOES
	// need its own pairwise check against ActorIdleTTL (see Validate()
	// below), so it is not a plain standalone addition either — mirroring
	// ReconcilerOrphanConfirmationPeriod's own identical "named in this
	// same standalone-additions block, but still gets a real invariant
	// check" precedent.

	// RWXCLIExecTimeout bounds ONE internal/adapters/outbound/rwx subprocess
	// invocation of the pinned `rwx` CLI (sandbox `start|exec|stop|reset|
	// list`, always with `--format json`) — every Provider method that
	// shells out wraps its own call with this bound, mirroring
	// RepoCloneTimeout's own "a real subprocess must never run against an
	// unbounded context" precedent. RWX's own published latency claims
	// ("spin up in seconds, not minutes") are directional marketing copy,
	// not an engineering p99 (§4.1.1) — no real pinned binary is reachable
	// from this codebase's own tests/CI to measure one empirically. Not
	// specified in the plan; chosen as 2 minutes: comfortably above
	// SnapshotMintTimeout's own 60s (a lighter, single provider API round
	// trip) since `rwx sandbox start` provisions an actual VM, while still
	// far below RepoCloneTimeout's 5m — a generous ceiling for a claimed-fast
	// operation, not an expected duration; real p99s replace this once
	// measured against a real account (§4.1.3).
	RWXCLIExecTimeout time.Duration

	// RWXSandboxInactivityTimeout is the value internal/adapters/outbound/
	// rwx.Provider.CreateSandbox passes as `rwx sandbox start`'s own
	// `--inactivity-timeout` flag — deliberately set ABOVE Narvi's own
	// session-idle authority (§2's ActorIdleTTL, 30 min; and
	// InactivityTimeout, 10 min, this package's own existing
	// "ready, non-processing sandbox" stop timer) rather than reused from
	// either, so NARVI's timers — not RWX's own auto-stop — are what
	// normally decide a session's idleness first (§4.1.1: "set above
	// Narvi's own session-idle authority... so Narvi's timers, not RWX's,
	// decide idleness"). A provider-initiated auto-stop that fires anyway
	// (e.g. Narvi's own timer pump missed a tick) is an ordinary, expected
	// entry into §3.2's `stopped` state feeding the resume/recreate lane —
	// never treated as a failure. Enforced with margin against ActorIdleTTL
	// by Validate() below. Not specified in the plan; chosen as 45 minutes
	// — comfortably above ActorIdleTTL's 30-minute ceiling (which already
	// exceeds InactivityTimeout's own 10 minutes, so clearing the larger of
	// the two named authorities clears both), while staying well below
	// ProviderHardCap's 2-hour ceiling.
	RWXSandboxInactivityTimeout time.Duration

	// --- §8.6 standalone additions ("uploads, blob storage & the
	// in-sandbox download_file tool", §28): UploadPresignPutTTL,
	// UploadPresignGetTTL, and ObjectStoreHTTPClientTimeout have no
	// ordering relationship with any invariant chain above (or with each
	// other), so — per the RWX-additions block's own precedent — each is a
	// plain field with a sensible default, not wired into a fake
	// invariant link. UploadAbandonmentSweepInterval DOES need a real
	// pairwise check against UploadPendingSweepAfter (see Validate()
	// below), mirroring AutomationSweepInterval's own identical
	// "standalone block, but still gets a real invariant check" precedent.

	// UploadPresignPutTTL is how long a presigned upload PUT URL remains
	// valid (§28.4: "propose 15 min — generous for the size cap on a slow
	// link, the same 'chosen generously when the concrete cost is
	// unknown' convention HookTimeout documents"). Passed to
	// ports.BlobStore.PresignPut's own PresignPutSpec.TTL by the mint
	// handler — the objstore adapter holds no timeout literal of its own
	// (§11's grep-test).
	UploadPresignPutTTL time.Duration

	// UploadPresignGetTTL is how long a presigned download GET URL
	// (the download_file tool's own 302 target, §28.5) remains valid.
	// §28.5: "propose 5 min". Deliberately much shorter than
	// UploadPresignPutTTL: a GET redirect is followed within the same
	// curl invocation that requested it, never left open on a slow link
	// the way an upload PUT might be.
	UploadPresignGetTTL time.Duration

	// UploadPendingSweepAfter is how old a `pending` upload artifact row
	// must be before the abandonment sweep marks it `failed(abandoned)`
	// and outboxes a blob_delete (§28.4: "propose 24 h... a browser that
	// minted and walked away costs one row and one sweep pass, nothing
	// more").
	UploadPendingSweepAfter time.Duration

	// UploadAbandonmentSweepInterval is the sweep's own tick cadence
	// (§28.4: "its own named interval in platform/timeouts.go, propose
	// 15 min"), independent of UploadPendingSweepAfter's threshold value
	// except for the margin Validate() checks below — mirrors
	// AutomationSweepInterval's own relationship to
	// AutomationRunStartingOrphanThreshold exactly.
	UploadAbandonmentSweepInterval time.Duration

	// ObjectStoreHTTPClientTimeout bounds ONE internal/adapters/outbound/
	// objstore Stat or Delete call (the adapter's only two real network
	// calls — PresignPut/PresignGet are pure local SigV4 signing with no
	// network round-trip at all, per blobstore.go's own doc comment, so
	// neither needs this timeout). Not specified in the plan; chosen as
	// 10s, matching RepoSHAResolutionTimeout/ContractsFingerprintResolutionTimeout's
	// own "lightweight call, not a large data transfer" reasoning — Stat
	// is a HeadObject, Delete a DeleteObject, neither moves object bytes.
	ObjectStoreHTTPClientTimeout time.Duration

	// --- §8.8 standalone additions ("models: Codex via ChatGPT-account
	// OAuth", §29.5/§29.9): no ordering relationship with either invariant
	// chain above (or any prior Step's own standalone additions), so —
	// per those additions' own precedent — plain fields with sensible
	// defaults, not wired into a fake invariant link.

	// ChatGPTOAuthRefreshMargin is how far ahead of an oauth-kind provider_
	// credentials row's own oauth_expires_at the refresh pump (§29.5)
	// starts trying to refresh it — i.e. the pump's own claim query is
	// "oauth_expires_at < now() + ChatGPTOAuthRefreshMargin". §29.5 gives
	// this explicitly: "propose 72h ... against the verified 10-day access
	// lifetime and OpenAI's own ~8-day staleness refresh in Codex CLI" —
	// generous enough that a served access token always has comfortably
	// more than ChatGPTOAuthRefreshPumpInterval of validity left even if a
	// single pump tick is missed.
	ChatGPTOAuthRefreshMargin time.Duration

	// ChatGPTOAuthRefreshPumpInterval is the refresh pump's own tick
	// cadence — mirrors OutboxPumpInterval/ReconcilerInterval's own
	// ticker-loop shape (outboxworker.Builder.Run, internal/app/
	// reconciler.Reconciler.Run), just far less frequent, since the whole
	// point of a 72h margin against a 10-day lifetime is that this pump
	// does not need to run often. §29.5 gives this explicitly: "propose
	// 6h".
	ChatGPTOAuthRefreshPumpInterval time.Duration

	// ChatGPTLinkAttemptTTL is a DEFENSIVE CAP on how long a single
	// device-flow link attempt (chatgpt_link_attempts row) stays valid --
	// NOT the primary source of its expiry. auth.openai.com's own
	// usercode response carries a real expires_at field (live-verified by
	// internal/adapters/outbound/chatgptoauth's own usercode canary,
	// despite §29.2's own original field list never naming it), which
	// internal/app/chatgptlink.StartLink uses directly as authoritative;
	// this field only clamps that server-provided value from above, so a
	// wildly-off or malicious response can never keep an attempt "live"
	// far longer than a human would plausibly still be mid-flow. Not
	// specified in the plan; chosen generously as 15m, mirroring this
	// codebase's own "chosen generously when the concrete cost is
	// unknown" convention (HookTimeout's own doc comment) and, numerically,
	// UploadPresignPutTTL's own identical "propose 15 min" figure for an
	// unrelated but similarly-shaped "how long can a human take" bound.
	ChatGPTLinkAttemptTTL time.Duration

	// ChatGPTOAuthHTTPClientTimeout bounds every outbound HTTP call this
	// Step's own new device-flow adapter (internal/adapters/outbound/
	// chatgptoauth) makes directly to auth.openai.com — the 4 calls §29.2/
	// §29.9 name (usercode, token-poll, code exchange, refresh). Not
	// specified in the plan; chosen generously as 15s — a real third-party
	// OAuth endpoint over the public internet, more generous than this
	// codebase's own "lightweight internal call" precedents
	// (RepoSHAResolutionTimeout/ContractsFingerprintResolutionTimeout/
	// ObjectStoreHTTPClientTimeout, all 10s) since neither this adapter's
	// own latency nor auth.openai.com's is under Narvi's control the way a
	// same-datacenter Postgres/internal-service call's is.
	ChatGPTOAuthHTTPClientTimeout time.Duration

	// --- §16 ("decision inbox: read model + API", §16) standalone
	// additions: no ordering relationship with any invariant chain above,
	// matching every other standalone addition's own precedent.

	// GitHubListOpenPRsForUserTimeout bounds ONE internal/adapters/
	// outbound/githubapi.Adapter.ListOpenPRsForUser call, from the app-
	// layer decision-inbox aggregator (§16.2) -- this is the SAME
	// "wrap the whole multi-call port method in one outer
	// context.WithTimeout at its one real call site" shape
	// GitHubListMergedBetweenTimeout already establishes for
	// ListMergedBetween (run.go's own listCtx), not a NEW pattern.
	// ListOpenPRsForUser's own worst case (this file's own top doc
	// comment, listopenprs.go) is comparable to or worse than
	// ListMergedBetween's (up to maxOpenPRsForUser candidate PRs, each
	// costing up to five further calls, versus ListMergedBetween's own
	// maxConstituentPRs bound) -- chosen as 3 minutes, matching
	// ReleaseManifestCheckTimeout's own identical figure for the same
	// class of "bounded but potentially many-call" outbound operation.
	GitHubListOpenPRsForUserTimeout time.Duration

	// GitHubResolveCodeOwnersTimeout bounds ONE ResolveCodeOwners call --
	// a materially CHEAPER operation than ListOpenPRsForUser above (up to
	// three candidate-location file fetches, plus one lookup per DISTINCT
	// owner/team actually named on a matching CODEOWNERS line -- typically
	// a handful, never per-changed-file) -- chosen as 30s, matching
	// GitHubPRDiffTimeout's own "double the lightweight-call baseline"
	// reasoning for an outbound sequence a bit heavier than a single GET
	// but nowhere near ListOpenPRsForUser's own worst case.
	GitHubResolveCodeOwnersTimeout time.Duration

	// GitHubGetOpenPRTimeout (§21.2 stage 2; split out from
	// GitHubGetPRTimeout's own misuse, H3, fifth adversarial-review round)
	// bounds ONE SourceControl.GetOpenPR call -- internal/app/decisioninbox.
	// RevalidateForAutoMerge's own one real call site (revalidate.go),
	// wrapping the whole method in one outer context.WithTimeout, the SAME
	// "wrap the whole multi-call port method in one outer
	// context.WithTimeout at its one real call site" shape
	// GitHubListOpenPRsForUserTimeout/GitHubResolveCodeOwnersTimeout
	// already establish just above, not a new pattern. GetOpenPR (getopenpr.go)
	// is FIVE sequential GETs against the SAME single target PR, never
	// one -- more when the head carries commit statuses: fetchOpenPRDetail,
	// fetchReviewDecision, fetchCIConclusionLive's own two calls
	// (combined-status, check-runs) plus the statuses listing that says who
	// posted each status (§21.2's required checks; one page, up to five
	// when a context's latest status sits past the first), and
	// fetchChangedFilePaths (all buildOpenPRFromDetail's own construction,
	// listopenprs.go) -- a previous revision of the call site reused
	// GitHubGetPRTimeout here, whose OWN doc comment names a genuinely
	// different, single-GET method (GetPullRequest, called from the
	// GitHub webhook handler) that this field must never be confused
	// with again. Chosen as 30s, matching GitHubResolveCodeOwnersTimeout's
	// own bound immediately above for a comparable few-sequential-GET
	// composite against one PR -- nowhere near GitHubListOpenPRsForUserTimeout's
	// own 3-minute figure, which additionally multiplies this SAME
	// five-call cost across up to maxOpenPRsForUser distinct candidate
	// PRs (that field's own doc comment), not just the one target this
	// call resolves.
	GitHubGetOpenPRTimeout time.Duration

	// DecisionInboxResolveBranchSHATimeout (D2, second adversarial-review
	// round; the second of its two call sites documented here, H1, fifth
	// adversarial-review round) bounds ONE SourceControl.ResolveBranchSHA
	// call made from internal/app/decisioninbox -- both SCMCache.
	// ResolveBranchSHA (scmcache.go, cached, computeRealEligibility's own
	// read-model path, aggregate.go) and revalidateCore (revalidate.go,
	// UNCACHED, the one action endpoint in this package that must never
	// serve a stale answer) share this one field, mirroring
	// DecisionInboxIsAncestorTimeout's own identical "one field, two call
	// sites" shape immediately below. This doc comment previously
	// described only the SCMCache call, naming revalidateCore's own call
	// solely as a CONTRAST (the read-model's live resolution "rather than
	// comparing ports.OpenPR.BaseSHA... against a verdict's own
	// live-resolved context") -- revalidateCore's own call was wired to
	// this same field separately (G4, fourth adversarial-review round)
	// but this doc comment was never updated to say so, the identical gap
	// DecisionInboxIsAncestorTimeout's own doc comment already had
	// corrected for its sibling call. Both call sites now genuinely share
	// it. A DISTINCT field from GitHubResolveBaseBranchSHATimeout (this
	// codebase's own established convention: one named timeout per
	// distinct network-call type/caller, even when two share the chosen
	// value -- that field's own doc comment states this precedent
	// explicitly), since THIS field bounds calls made from an entirely
	// different package (decisioninbox, both its cached read-model path
	// and its uncached action path) vs. reviewcontext.Fetch's own inline,
	// uncached call at review-turn-creation time. Chosen as 10s, matching
	// GitHubResolveBaseBranchSHATimeout/GitHubGetPRTimeout's own identical
	// "a single lightweight GitHub REST GET" reasoning -- this is the SAME
	// underlying endpoint, just two different call sites. Both paths make
	// the call through reviewfreshness.ReadLive (row 220), which bounds it
	// by this field; on the cached path SCMCache bounds its own fetch by it
	// too, so the one value applies either way.
	DecisionInboxResolveBranchSHATimeout time.Duration

	// DecisionInboxIsAncestorTimeout (D3, second adversarial-review round;
	// actually wired into revalidateCore, E4, third round) bounds ONE
	// SourceControl.IsAncestor call made from internal/app/decisioninbox
	// -- both revalidateCore (revalidate.go, uncached, an action
	// endpoint) and SCMCache.IsAncestor (aggregate.go's own read-model
	// path, cached) share this one field, mirroring DecisionInboxSCMCacheTTL's
	// own identical "one field, two cached methods" precedent in this
	// same package. This doc comment previously claimed revalidateCore's
	// own call was already bound by this field when it was not -- an
	// unbounded live GitHub call on the one action path in this package
	// that is not allowed to serve a cached/stale answer; both call sites
	// now genuinely share it. Chosen as 10s, matching every other
	// single-lightweight-GitHub-REST-GET timeout in this file
	// (GitHubGetPRTimeout/GitHubResolveBaseBranchSHATimeout/
	// DecisionInboxResolveBranchSHATimeout) -- IsAncestor is the SAME
	// class of call (one GET to the compare-two-commits endpoint), just a
	// different comparison. As with DecisionInboxResolveBranchSHATimeout,
	// both paths make the call through reviewfreshness.ReadLive (row 220),
	// the cached one also bounded by SCMCache, by this same value.
	DecisionInboxIsAncestorTimeout time.Duration

	// DecisionInboxRequiredChecksTimeout bounds ONE SourceControl.
	// ListRequiredChecks call made from internal/app/decisioninbox (§21.2,
	// "CI green means the required checks") -- SCMCache.ListRequiredChecks
	// (cached, the read model) and revalidateCore (uncached, the Merge
	// click and the auto-merge worker) share it, like the two fields
	// above. Its own field, per this file's one-timeout-per-call
	// convention: the call is a base branch's two requirement sources, the
	// branch object and its rulesets, read one after the other (a further
	// rules page only past a hundred rules). Chosen as 20s, two of this
	// file's "single lightweight GitHub REST GET" baselines of 10s. Linked
	// below GitHubListOpenPRsForUserTimeout, which bounds the whole Merge
	// click's revalidation this read runs inside.
	DecisionInboxRequiredChecksTimeout time.Duration

	// DecisionInboxResolveAppIDTimeout bounds ONE SourceControl.
	// ResolveAppID call made from internal/app/decisioninbox (§21.2): the
	// id of the App behind a commit status its bot account posted, read
	// when a required check names an App and no check run at the head
	// carries that App's id. SCMCache.ResolveAppID (the read model) and
	// the merge path (the Merge click and the auto-merge worker) share it.
	// A single lightweight GET, and one the adapter keeps once read, so
	// this file's 10s "lightweight GitHub REST GET" baseline. Linked below
	// GitHubListOpenPRsForUserTimeout, like DecisionInboxRequiredChecksTimeout
	// above, for the same reason.
	DecisionInboxResolveAppIDTimeout time.Duration

	// GitHubAppIDCacheTTL is how long the GitHub adapter keeps the id it
	// read for an App's slug (ResolveAppID, §21.2's required checks). An
	// App keeps its id, but a slug can pass to another App once freed (a
	// rename or a deletion frees it), so an answer is kept for a bounded
	// time: a slug that moved is read again within this TTL, and until then
	// a running process still attributes that slug's commit statuses to
	// the App that held it -- the residual window, bounded by this value
	// and by GitHub's own enforcement of a check's source at merge for
	// every merger the rule binds. Chosen as 10 minutes: an App is read at
	// most once per slug per ten minutes by the inbox, the Merge click and
	// the auto-merge worker together, and a moved slug is caught well
	// inside an hour. Linked above AutoMergePumpInterval, so the worker's
	// ticks do not each read again.
	GitHubAppIDCacheTTL time.Duration

	// GitHubMergePRTimeout bounds ONE MergePR call -- a single PUT, but to
	// an endpoint GitHub's own docs note can itself take a moment to
	// perform the merge server-side (unlike a plain metadata GET/POST);
	// chosen as 15s, half again GitHubGetPRTimeout's own 10s "lightweight
	// call" baseline rather than reusing it outright, since this call
	// both writes and is on this Step's own interactive, human-facing
	// path (§16.2's Merge endpoint) where a too-short timeout would
	// misreport a slow-but-succeeding merge as a failure.
	GitHubMergePRTimeout time.Duration

	// DecisionInboxSCMCacheTTL is §16.2's own "SCM data is cached with a
	// short TTL, and the response carries its as-of timestamp" -- shared
	// by every SCM-derived read the decision-inbox aggregator caches
	// (ListOpenPRsForUser's own result set, and each distinct
	// ResolveCodeOwners lookup), keyed independently per call (see
	// internal/app/decisioninbox's own cache). Not specified numerically
	// in the plan beyond its own worked example -- §16.2's own prose
	// gives "as of 2 min ago" as its illustrative staleness figure, which
	// this field's default reproduces exactly rather than picking an
	// unrelated round number: short enough that a human looking at their
	// own inbox is never staring at meaningfully stale CI/review state,
	// long enough that opening the inbox twice in quick succession (or
	// two people loading it moments apart) does not repeat this Step's
	// own genuinely expensive multi-call SCM fetch (this file's own
	// GitHubListOpenPRsForUserTimeout doc comment) on every single load.
	DecisionInboxSCMCacheTTL time.Duration

	// DecisionInboxStaleAfter is §16.1's own "stale items (>48h,
	// configurable) visually flagged" -- the threshold internal/domain/
	// decisioninbox.IsStale compares a row's own age against. §16.1 gives
	// the figure directly: 48 hours.
	DecisionInboxStaleAfter time.Duration

	// DecisionInboxLatencyWindow bounds how far back §16.2's own
	// decision-latency metric looks for already-decided items -- §21.1's
	// "explicit active/recent window... never an unbounded scan"
	// discipline, applied to the metric's own query. It lives here rather
	// than as a package const beside the metric because this file is
	// where every duration this project tunes lives, window-shaped ones
	// included: HMACWindow and CircuitBreakerWindow are both spans of
	// past time rather than deadlines on a single operation, and the
	// notimeliteral check treats them all alike.
	DecisionInboxLatencyWindow time.Duration

	// -- §21 ("review verdict persistence, analytics, digest &
	// automated approval", §21) --

	// ReviewVerdictAnalyticsWindow bounds every §21.1 analytics rollup
	// (timeseries, top-risk-driver breakdown, the finding-outcome KPI)
	// AND §21.2 stage 2's own contradiction-rate calibration read model
	// -- the SAME "explicit active/recent window... never an unbounded
	// scan" discipline DecisionInboxLatencyWindow already applies one
	// Step up, at the SAME 30-day figure (a month of history is long
	// enough for a stable rollup, bounded per §21.1, and this Step's own
	// read model is a direct sibling of that one).
	ReviewVerdictAnalyticsWindow time.Duration

	// AutoMergePumpInterval is how often internal/app/automerge.Worker's
	// own background tick runs (§21.2 stage 2) -- mirrors
	// AutomationEnginePumpInterval's own identical shape and reasoning: a
	// periodic background policy engine, not a live chat a human is
	// actively watching (OutboxPumpInterval's own near-real-time 5s is
	// the wrong comparison here).
	AutoMergePumpInterval time.Duration

	// AutoMergeCandidateLookback bounds how far back internal/app/
	// automerge.Worker's own DISCOVERY query (review_verdicts.
	// ListLatestAutoApproved) looks for candidate PRs -- a verdict older
	// than this is unlikely to still name an open, mergeable PR, and
	// every candidate is re-confirmed LIVE regardless (RevalidateForAutoMerge,
	// §21.2's own reused re-validation contract) before anything merges,
	// so this window only ever bounds a cheap discovery scan's own cost,
	// never eligibility itself.
	AutoMergeCandidateLookback time.Duration

	// AutoMergeAuthBackoffBase is domain/automerge.BackoffConfig.BaseDelay
	// (docs/TECHNICAL_PLAN.md §17's own automerge dead-letter fix): the
	// delay scheduled after internal/app/automerge.Worker's own authGuard
	// observes the FIRST consecutive authentication/permission-classified
	// failure (ports.ErrAuthenticationFailed/ports.ErrPermissionDenied)
	// for a given scope (worker-wide, or one repository). Not specified in
	// the plan; chosen as 2min -- see domain/automerge.EvaluateBackoff's
	// own doc comment for the full schedule this produces alongside
	// AutoMergeAuthBackoffMax below, and domain/automerge.MaxAuthFailures'
	// own doc comment for why a materially SHORTER total tolerance window
	// than OutboxBackoffBase/OutboxBackoffMax's own 10-attempt schedule is
	// the correct choice here: an authentication failure, unlike a
	// transient outbox delivery failure, has no realistic self-healing
	// story to wait out.
	AutoMergeAuthBackoffBase time.Duration

	// AutoMergeAuthBackoffMax is domain/automerge.BackoffConfig.MaxDelay:
	// the ceiling the exponential schedule above plateaus at. Not
	// specified in the plan; chosen as 12min. A materially SMALLER value
	// than an earlier version of this field (30min) shipped with:
	// AutoMergeAuthBackoffBase (2min) doubles four times before
	// domain/automerge.MaxAuthFailures (5) dead-letters -- 2m, 4m, 8m,
	// 16m -- so ANY ceiling at or above 16min has no effect whatsoever on
	// the schedule this produces; the 30min figure this field previously
	// held was exactly that (docs/TECHNICAL_PLAN.md §17's own
	// reachability finding: a configured value nothing can ever reach is
	// indistinguishable, in its actual runtime effect, from no cap at
	// all). 12min sits strictly below the 4th consecutive failure's own
	// natural 16min, so it demonstrably caps that step down to 12min
	// rather than merely equaling a value the schedule was already going
	// to produce on its own -- domain/automerge.
	// TestEvaluateBackoff_ShippedDefaultsMaxDelayBinds mirrors this exact
	// pair of numbers to prove it. The schedule this produces end to end
	// is 2m, 4m, 8m, 12m, dead-letter -- domain/automerge.MaxAuthFailures'
	// own doc comment has the full accounting for why a little over 25
	// minutes, not outbox's own much longer 10-attempt tolerance, is the
	// correct total window here.
	AutoMergeAuthBackoffMax time.Duration

	// DigestPumpInterval is how often internal/app/digest.Pump's own
	// background tick checks whether today's digest is due (§21.3) --
	// deliberately much coarser than AutoMergePumpInterval/
	// OutboxPumpInterval: a digest fires at most once per channel per
	// day (digest_send_state's own claim-before-act guarantee), so
	// polling for "is it time yet" every few minutes is ample.
	DigestPumpInterval time.Duration

	// DigestChannelDiscoveryLookback bounds how far back internal/app/
	// digest's own channel-discovery query (joining slack_thread_sessions/
	// linear_agent_sessions through github_pr_sessions, §21.3) looks for
	// "which channels has this repo's review activity actually reached
	// recently" -- the SAME 30-day figure as ReviewVerdictAnalyticsWindow/
	// DecisionInboxLatencyWindow above, for the same "a month is long
	// enough to be representative, bounded per §21.1" reasoning.
	DigestChannelDiscoveryLookback time.Duration

	// DigestContentWindow bounds the digest's own ROLLUP content -- a
	// DIFFERENT, much narrower window than DigestChannelDiscoveryLookback
	// above (which only decides "is this channel still relevant", not
	// "what to report"): §21.3 names this a DAILY digest, so this is one
	// calendar day (24h) of review_verdicts/auto_approval_outcomes
	// activity, exactly "yesterday's" worth, matching the mundane,
	// expected meaning of "daily digest".
	DigestContentWindow time.Duration

	// -- §22 fix ("review: learned false-positive patterns" /
	// content-anchored finding positioning, §22.1.1) -- no ordering
	// relationship with either invariant chain above (or with any prior
	// Step's standalone additions), so -- per those additions' own
	// precedent -- a plain field with a sensible default, not wired into
	// a fake invariant link.

	// FindingPositionResolveAllTimeout bounds internal/app/findingposition.
	// ResolveAll's own WHOLE relocation-fallback loop (every unmatched
	// finding's own resolver.Resolve call, run serially), NOT a single
	// call -- Resolver.Resolve's own doc comment is explicit that ONE call
	// deliberately relies on the underlying ports.LLM client's own
	// configured request timeout (the SAME client/config
	// IntentClassifierLLMTimeout already bounds at 10s, cmd/control-plane/
	// main.go), never a second, redundant per-call wrap. Without an
	// aggregate ceiling on the LOOP, N unmatched findings could block
	// httpapi.PostReviewVerdict's own synchronous, pre-transaction
	// verdict-POST handler for up to N times that per-call budget, and a
	// client cancelling mid-loop would then lose the WHOLE verdict, not
	// just its position data. Not specified in the plan (this fix
	// postdates it); chosen as 45s -- generous enough for roughly four
	// full per-finding relocation calls at IntentClassifierLLMTimeout's
	// own 10s ceiling, while keeping the worst-case added latency on this
	// synchronous request path well short of a full minute.
	FindingPositionResolveAllTimeout time.Duration

	// -- §24 ("review: automatic re-review on new commits", §24) --
	// no ordering relationship with either invariant chain above (or with
	// any prior Step's standalone additions), so -- per those additions'
	// own precedent -- a plain field with a sensible default, not wired
	// into a fake invariant link.

	// ReviewRetriggerDebounce is the trailing-edge debounce window §24.2
	// names explicitly: internal/adapters/inbound/github/
	// pullrequestsynchronize.go re-arms the review_retrigger_debounce
	// named timer (session_timers, §2) to now() + ReviewRetriggerDebounce
	// on EVERY `pull_request`/`synchronize` webhook event for a PR with a
	// review session, so a burst of pushes (a rebase, a sequence of
	// fixup commits) reviews once, at the burst's own final head, only
	// after this long a quiet period -- never once per push, and never
	// the first push in a burst (§24.2's own emphatic "leading-edge
	// throttling... recreates exactly the problem this feature exists to
	// solve"). Not specified in the plan; chosen as 2 minutes -- long
	// enough that a human pushing a short sequence of fixup commits a few
	// seconds apart (the common "oops, one more tweak" pattern this
	// debounce exists to collapse) reliably lands inside one quiet
	// window, while still short enough that a genuinely single push gets
	// reviewed promptly rather than sitting for many minutes with no
	// visible cause.
	ReviewRetriggerDebounce time.Duration

	// ReviewRetriggerHoldBackstop is how far ahead the re-review debounce
	// re-arms itself while it holds (technical plan §24.9): a firing that
	// finds a turn of the review session pending, dispatched or processing,
	// or a person's review request owed, inserts no review, spends no
	// budget, keeps the pushed head as the
	// target and re-arms the debounce at the database's now plus this. A
	// pending turn has no deadline of its own to borrow, and every write
	// that ends a turn moves the held debounce to now in its own
	// transaction, so this only bounds a wake-up that was lost; it also
	// keeps the row armed, so the status (§43.20) counts the work. The
	// wake-up tells a held debounce from a push's quiet window by how far
	// past its arm it fires, more than ReviewRetriggerDebounce plus
	// MinTimeoutMargin. Validate keeps it above TimerClaimDuration
	// (a held debounce is never re-delivered at the claim cadence), above
	// ReviewRetriggerDebounce (it is never re-checked faster than the quiet
	// window a push asks for), and below TurnDeadline (a lost wake-up costs
	// less than one turn's own deadline). Not specified in the plan; ten
	// minutes, under UnknownTimerGrace, so even a binary that did not know
	// the kind would keep it at the claim cadence (every binary that has
	// the debounce knows it).
	ReviewRetriggerHoldBackstop time.Duration

	// AutonomyFreezeRecheckInterval is how soon an automatic action the
	// autonomy freeze held (technical plan §40.2) is looked at again, for
	// the sites that have no tick of their own to bring it back: the
	// automatic re-review's debounce, re-armed this far ahead on the
	// database's clock while frozen (its pushed head and budget kept), and
	// a held outbox delivery -- the sentinel auto-fix and the description
	// rewrite -- made due again this far ahead, its attempt given back. It
	// is the unfreeze latency of both, plus the pump's own interval. It is
	// also the tick of the workflow engine's held-advance releaser
	// (internal/app/workflowengine's HeldAdvanceReleaser), which applies,
	// once the freeze lifts, every workflow advance the freeze held, all in
	// the one tick, page by page: the unfreeze latency of every held
	// advance, however many. The
	// sites with a tick of their own (the auto-merge worker, the cron
	// trigger, the automation fan-out) read the freeze again on their next
	// tick. Validate keeps it above TimerClaimDuration (a frozen debounce
	// is never re-delivered at the claim cadence) and at or below
	// ReviewRetriggerHoldBackstop (a frozen debounce is looked at again at
	// least as often as a held one, so an unfreeze is noticed no later
	// than a lost wake-up). At the defaults its lead sits under the held mark a
	// turn's end wakes (ReviewRetriggerDebounce plus MinTimeoutMargin), so
	// a turn ending does not wake a frozen debounce; one that did would
	// only read the freeze again and re-arm it. Not specified in the plan;
	// one minute: about a minute of unfreeze latency, for one actor firing
	// per frozen pull request per minute.
	//
	// It is also how soon an outbox delivery a platform switch held
	// (§40.2's amendment: a Slack, Linear or GitHub row whose surface's
	// switch is off at runtime) is made due again, its attempt given back,
	// so clearing a switch shows as fast as lifting the freeze. No snapshot
	// of the switches exists: every gate reads them per request, so no
	// timeout bounds a snapshot's age.
	AutonomyFreezeRecheckInterval time.Duration

	// SessionGuardReplyTimeout bounds the code host's reply to a mention
	// the session guard refused (technical plan §40.1): the one comment the
	// GitHub ingress posts on the pull request with the refusal's text
	// (internal/adapters/inbound/github's postSessionGuardReply). The chat
	// surface's and the issue tracker's replies have their own bounds
	// already (SlackAckTimeout, LinearOutboundActivityTimeout). Not
	// specified in the plan; 10 seconds, GitHubGetPRTimeout's figure for a
	// single REST call.
	SessionGuardReplyTimeout time.Duration

	// SessionGuardNoticeHold is how long the session guard's notice for a
	// crossing is held, undelivered, when the refused request came in on
	// the session's own channel and its caller is answering it there
	// (technical plan §40.1, turnguard.AnsweredOnChannel). The notice is
	// written with the crossing's warning, before the reply is tried, and
	// is due only this far ahead on the database's clock: a reply that
	// lands withdraws it (turnguard.Answered), and one that fails, times
	// out or never runs -- the process gone -- leaves it to be delivered,
	// so the crossing is told once either way. Validate keeps it above each
	// reply's own bound (SessionGuardReplyTimeout, SlackAckTimeout,
	// LinearOutboundActivityTimeout), so no builder delivers the notice
	// while its reply may still land. Not specified in the plan; two
	// minutes: a failed reply is made good within about two minutes.
	SessionGuardNoticeHold time.Duration

	// The no-progress budget (technical plan §40.3's amendment): how much
	// work a session may do with no observable progress before it takes
	// new turns only from a person's own act. Observable progress is a pull
	// request the code host reports opened or merged, or a person's act;
	// nothing an agent reports about itself counts. The session's window
	// opens at its last such progress (sessions.progress_observed_at,
	// migrations/000199), and the session guard
	// (internal/domain/sessionguard's ReasonNoProgress) refuses an automatic
	// producer, a turn an MCP client drives, and a queued turn's dispatch
	// once any one of the three quantities since then is at or past its
	// budget below. A person's act is never refused by it and opens a new
	// window, so these bind automatic and MCP-driven work alone. The spend
	// cap (§40.1) is separate and checked first. One budget for every
	// session of the deployment, converted once (NoProgressBudget).

	// NoProgressActiveTime is the agent time the window's turns may take
	// together: each turn from its dispatch to its completion, or to the
	// guard's read while it still runs, so time the session waits on a
	// person is not counted. Validate keeps it above TurnDeadline, so one
	// whole turn always fits in a fresh window. The owner's default,
	// 2026-12-08: four hours.
	NoProgressActiveTime time.Duration

	// NoProgressMaxTurns is how many turns the server may dispatch in the
	// window: a turn counts once, at its dispatch, whatever its re-sends.
	// Validate keeps it at two or more, so a person's turn and one
	// automatic follow-up always fit. The owner's default, 2026-12-08: 40.
	NoProgressMaxTurns int

	// NoProgressSpendCents is the priced spend the window's turns may cost
	// together, in US cents, so this struct holds no float: a step recorded
	// unpriced is in no sum (§25.15). Validate keeps it above zero. The
	// owner's default, 2026-12-08: 5000, fifty dollars.
	NoProgressSpendCents int

	// ReviewContextMoveMaxConsecutive is how many automatic review attempts
	// of one pull request in a row may meet a moved context at dispatch
	// and still ask again (technical plan §24.9): an attempt that waited
	// behind another turn checks, as it is dispatched, that the head, base
	// and ancestor chain it recorded are still the pull request's, and one
	// whose context moved ends context_moved without running and asks
	// again -- its pending head requeued, the debounce due at once. The
	// count is kept beside the pull request
	// (github_pr_sessions.auto_retrigger_context_moves) and starts again
	// when one of its automatic attempts starts. A move that takes the
	// count past this drops the request instead: the pending head is
	// cleared, the debounce deleted, and the session's status shows the
	// drop until the next push. Each re-request spends a slot of §24.6's budget like
	// any automatic review, so this bounds what a pull request whose
	// context keeps moving costs between two pushes. A person's review
	// request is held to the same bound: its count of moves in a row rides
	// on its own turn and owed row (turns.context_moves,
	// owed_review_requests.context_moves), the consumer of the
	// owed_review_request timer drops the request whose count exceeds this,
	// and its requester is told once. A count, not a
	// duration; it sits here beside the backstop of the same rule, like
	// PromptResendMaxPerTurn beside its window. Not given a value in the
	// plan; 3 -- one move is the case the re-request exists for, and three
	// in a row with no attempt starting between them is no accident.
	// Validate keeps it positive: zero would drop every request at its
	// first move.
	ReviewContextMoveMaxConsecutive int

	// ReviewCheckoutTimeout bounds how long a review turn waits for its
	// sandbox to report holding the head it recorded (technical plan
	// §21.1, §30.4; internal/app/sessionactor's reviewcheckout.go). A turn
	// of a pull request's review session that records a head stays pending
	// -- its status reads queued -- while the session actor sends the
	// sandbox a checkout command naming the pull request's ref and that
	// head, and is dispatched only once the stored checkout_result says
	// the worktree holds it. The bound starts at the turn's first checkout
	// on a gen (turns.checkout_requested_at, the database's clock); a new
	// gen starts it again. Past it with no reply the turn is refused --
	// "the sandbox did not report its checkout" -- and past it after a
	// fetch failure, a busy sandbox or a failed checkout, it is refused
	// naming the error the agent reported. The session's dispatch timer
	// is armed at the bound, so a sandbox that never answers is still
	// decided.
	//
	// Validate keeps it above ReviewCheckoutAttemptCeiling plus
	// ReviewCheckoutRefetchInterval by MinTimeoutMargin, so a slow but
	// working checkout -- one sent after a first busy answer, every git
	// step of it at its own timeout -- is never refused for slowness;
	// above ActorLockServerReapTime plus SandboxWSReconnectMaxBackoff plus
	// ActorHydrateTimeout, PromptResendWindow's expression, so a command
	// lost with a replica that died after its commit is sent again on the
	// sandbox's reconnect inside the bound; above
	// ReviewCheckoutRefLagWindow, so a ref that lags is given its window;
	// above ReviewCheckoutRefLagWindow plus ReviewCheckoutFailedRetireBackoff,
	// so a gen whose checkouts fail once its ref has caught up is retired
	// before the bound, whatever lag re-fetches came first; and below
	// TurnDeadline, so a checkout that never answers costs less than one
	// turn's own deadline. Not specified in the plan; 15 minutes, chosen
	// when the ceiling was 13m40s as the first whole minute that cleared
	// it and the margin, and kept since local git runs as the runtime
	// and the fetch runs on sandbox-agent's private store and is
	// published into the worktree (§30.5), which leaves the ceiling at
	// 13m00s with these defaults.
	ReviewCheckoutTimeout time.Duration

	// ReviewCheckoutRefLagWindow is how long after a review turn's first
	// checkout on a gen a reply saying the recorded head is not in the
	// pull request's ref (sha_absent) is taken for a ref that lags a push
	// and fetched again, every ReviewCheckoutRefetchInterval (technical
	// plan §21.1). Past it, the head is gone: an attempt a lane can ask
	// for again ends context_moved, as §24.9's context check ends one, and
	// any other turn is refused naming the head and the ref's tip.
	// Validate keeps it positive, below ReviewCheckoutTimeout and above
	// ReviewCheckoutRefetchInterval by MinTimeoutMargin, so a lagging ref
	// is fetched again at least once. Not specified in the plan; 1 minute.
	ReviewCheckoutRefLagWindow time.Duration

	// ReviewCheckoutRefetchInterval spaces a review turn's checkout
	// commands on one gen (technical plan §21.1): a ref that lags is
	// fetched again this long after the previous send. A failed checkout
	// is tried again after this interval doubled once per failed reply
	// before it on the gen -- 10s, then 20s -- so the
	// ReviewCheckoutFailuresBeforeRetire'th failure comes
	// ReviewCheckoutFailedRetireBackoff after the first, whatever sends came
	// before it; a fetch failure or a busy sandbox is tried again after it
	// doubled once per send made on the gen -- 10s, 20s, 40s -- until
	// ReviewCheckoutTimeout. Validate keeps it positive. Not specified in
	// the plan; 10 seconds.
	ReviewCheckoutRefetchInterval time.Duration

	// RepoHooksReadyRecheckInterval is how far ahead the session actor arms
	// its dispatch timer while a turn of a session that boots without the
	// repository's hooks waits for its gen's first ready, which says
	// whether the gen's agent honours SESSION_CONFIG's skipRepoHooks
	// (technical plan §6.4, §27.1, internal/app/sessionactor's
	// repohooksgate.go). The ready itself evaluates the turn again at once;
	// the timer only keeps a waiting turn looked at when no event comes.
	// Validate keeps it positive. Not specified in the plan; 10 seconds,
	// ReviewCheckoutRefetchInterval's value for the same wait.
	RepoHooksReadyRecheckInterval time.Duration

	// ControlPlanePushReadyRecheckInterval is how far ahead the session
	// actor arms its dispatch timer while a turn of a session whose
	// completed turns push waits for its gen's first ready, which says
	// whether the gen's agent pushes through the control plane's push
	// endpoint (technical plan §30.4, internal/app/sessionactor's
	// controlplanepushgate.go): no sandbox is served a write-capable
	// repository credential, so a gen that cannot push there is replaced
	// or has its turn refused. The ready itself evaluates the turn again
	// at once; the timer only keeps a waiting turn looked at when no event
	// comes. Validate keeps it positive. Not specified in the plan; 10
	// seconds, RepoHooksReadyRecheckInterval's value for the same wait.
	ControlPlanePushReadyRecheckInterval time.Duration

	// ReviewCheckoutFailuresBeforeRetire is how many checkouts of one
	// review turn on one gen may answer failed before the session actor
	// retires the gen and clears its snapshot, so the next gen boots fresh
	// (technical plan §21.1). A git killed mid-command leaves a stale
	// index.lock, or a broken index, in the worktree, and every later
	// checkout on that gen fails on it; the snapshot taken after the turn
	// holds it too. The turn stays pending, and its checkout is asked of
	// the new gen, with a bound of its own. A turn retires at most one gen
	// this way (turns.checkout_retired_gen): a fresh gen whose checkouts
	// fail as well is refused at ReviewCheckoutTimeout, naming the error.
	// A gen that answered failed at least once, but fewer times than this
	// before the bound, is retired at the bound the same way, rather than
	// its turn refused: its worktree may be the broken one.
	// A fetch failure or a busy sandbox never counts: a new gen fetches
	// from the same remote, and a busy agent is running work. A count, not
	// a duration; it sits here beside the bounds it shares a rule with,
	// like ReviewContextMoveMaxConsecutive. Not specified in the plan; 3 --
	// one failure can be a git step outlasting its timeout under load, and
	// three in a row on one gen, ten and twenty seconds apart, are not.
	// Validate keeps it positive.
	ReviewCheckoutFailuresBeforeRetire int

	// -- §26.5 ("review: wire the cost budget", §26.7/§26.9) -- no
	// ordering relationship with either invariant chain above (or with any
	// prior Step's standalone additions), so -- per those additions' own
	// precedent -- a plain field with a sensible default, not wired into a
	// fake invariant link.

	// ReviewCostBudgetServerReadHeaderTimeout bounds cmd/sandbox-agent's
	// own FIRST HTTP server (reviewcostbudgetserver.go) -- a tiny,
	// loopback-only (127.0.0.1) listener serving GET /review-cost-budget,
	// the real production call site internal/domain/reviewtriage.
	// ShouldSkipOptionalPass has never had one. Applied as
	// http.Server.ReadHeaderTimeout, guarding against a slow/stalled
	// client leaving a connection's headers half-read indefinitely. Not
	// specified in the plan; chosen as 5s -- matches
	// RepoSHADiscoveryTimeout/CredentialFetchTimeout's own "a very minor,
	// sub-second, purely local operation" precedent: the ONLY client this
	// server will ever see is the review agent's own tool use (bash/curl)
	// calling straight to 127.0.0.1 inside the same sandbox, never a real
	// network hop. This server's own graceful Shutdown, by contrast, reuses
	// SupervisorShutdownTimeout's own already-bounded shutdownCtx (main.go)
	// rather than adding a second, near-duplicate shutdown field -- it is
	// sequenced into that SAME bounded teardown window, not a separate one.
	ReviewCostBudgetServerReadHeaderTimeout time.Duration

	// SandboxSecretFetchTimeout ("sandbox secrets & opencode
	// config", §27.1) bounds a SINGLE ATTEMPT at CP's
	// /sessions/{id}/sandbox-secrets delivery endpoint
	// (internal/sandboxagent/credentials.CPClient.FetchSandboxSecrets),
	// tried up to SandboxSecretFetchMaxAttempts times (below) at boot,
	// before the first hook runs and before `opencode serve` spawns
	// (cmd/sandbox-agent's own fetchSandboxSecrets, sandboxsecrets.go).
	// Not specified in the plan; chosen the SAME as
	// ProviderCredentialFetchTimeout's own 10s -- mirrors that field's own
	// "lightweight mint call, not a large data transfer" reasoning
	// exactly: this call resolves and decrypts at most a handful of
	// name-keyed rows server-side, comparably lightweight. Deliberately
	// its own field, not a reuse of ProviderCredentialFetchTimeout -- the
	// two calls hit different CP endpoints for a different secret-storage
	// table, and mirroring a SEPARATE field per delivery endpoint is this
	// codebase's own established precedent (ProviderCredentialFetchTimeout's
	// own doc comment makes the identical "deliberately its own field"
	// choice against CredentialFetchTimeout).
	//
	// Adversarial-review MEDIUM fix (§27.1 explicitly says "with bounded
	// retry" -- an earlier version of this Step made exactly one attempt,
	// silently dropping every sandbox secret for a session's WHOLE
	// lifetime on one transient blip, e.g. a control-plane rolling
	// restart or an ingress 502, likeliest exactly at boot when CP is
	// under spawn-burst load): this field's own MEANING changed from
	// "the one and only attempt's budget" to "one attempt's budget,
	// tried up to SandboxSecretFetchMaxAttempts times" -- its VALUE is
	// unchanged (10s remains a reasonable single-attempt budget for this
	// lightweight call).
	SandboxSecretFetchTimeout time.Duration

	// SandboxSecretFetchMaxAttempts/SandboxSecretFetchRetryBaseDelay/
	// SandboxSecretFetchRetryMaxDelay configure platform.Retry's own
	// doubling-capped-at-max backoff around fetchSandboxSecrets' own call
	// to CPClient.FetchSandboxSecrets -- mirrors
	// IdentityEmailFetchMaxAttempts/IdentityEmailFetchRetryBaseDelay/
	// IdentityEmailFetchRetryMaxDelay's own identical shape (a foreground,
	// in-process retry bounded by the caller's own budget), for the
	// adversarial-review MEDIUM fix described on SandboxSecretFetchTimeout
	// above. Only a transport error or a CP 5xx is retried -- a
	// 401/403/404/410 is this delivery endpoint's own terminal handshake
	// fence (mirrors providercredentialsdelivery.go's identical four-way
	// shape) and is never worth retrying (cmd/sandbox-agent's own
	// deliveryretry.go, classifyDeliveryFetchError).
	//
	// Chosen as 3 attempts / 500ms base / 2s max: unlike
	// IdentityEmailFetchMaxAttempts (tightened to 2 specifically to fit
	// Slack's own ~3s webhook-ack budget, a real external constraint this
	// call has no equivalent of), sandbox boot's own real budget is
	// FirstConnectBudget (240s, §3.2 -- the control plane's own liveness
	// deadline for a sandbox's first WS connection, which every boot-time
	// activity, including this fetch, happens inside). 3 genuine attempts
	// -- two retries, not merely one -- rides out a longer transient CP
	// disruption than 2 would, while the real worst case (3 attempts at
	// the full 10s SandboxSecretFetchTimeout each, plus two backoff waits
	// pessimistically at the 2s cap) is 3x10s+2x2s = 34s -- comfortably
	// inside FirstConnectBudget even stacked with OpenCodeConfigFetch*'s
	// own identical worst case (a further 34s, since the two fetches run
	// sequentially, sandboxsecrets before opencodeconfig, in run()) and
	// every OTHER boot-time activity (git clone, hooks) sharing that same
	// 240s ceiling. 500ms/2s (unlike IdentityEmailFetch's own tuned-tight
	// 100ms/150ms) is deliberately more generous -- there is no tight
	// external ack window forcing this shorter, and a CP rolling restart
	// realistically takes low-single-digit seconds to recover from, not
	// hundreds of milliseconds.
	SandboxSecretFetchMaxAttempts    int
	SandboxSecretFetchRetryBaseDelay time.Duration
	SandboxSecretFetchRetryMaxDelay  time.Duration

	// OpenCodeConfigFetchTimeout (§27.2) bounds a SINGLE ATTEMPT
	// at CP's /sessions/{id}/opencode-config delivery endpoint
	// (internal/sandboxagent/credentials.CPClient.FetchOpenCodeConfig),
	// tried up to OpenCodeConfigFetchMaxAttempts times (below) at boot,
	// alongside SandboxSecretFetchTimeout's own call, before `opencode
	// serve` spawns. Not specified in the plan; chosen the SAME 10s --
	// this call returns at most 2 small JSON documents (global + this
	// session's own environment config), comparably lightweight to the
	// other 2 delivery-endpoint fetches above.
	//
	// Adversarial-review MEDIUM fix: this field's own MEANING changed
	// identically to SandboxSecretFetchTimeout's own -- see that field's
	// doc comment for the full "why" (applies here per §27.2's own
	// "delivered at boot... same handshake" framing, so the identical
	// gap and the identical fix apply to both OpenCode config documents,
	// not just general sandbox secrets).
	OpenCodeConfigFetchTimeout time.Duration

	// OpenCodeConfigFetchMaxAttempts/OpenCodeConfigFetchRetryBaseDelay/
	// OpenCodeConfigFetchRetryMaxDelay mirror
	// SandboxSecretFetchMaxAttempts/SandboxSecretFetchRetryBaseDelay/
	// SandboxSecretFetchRetryMaxDelay's own identical shape and identical
	// values, for fetchOpenCodeConfig's own call to
	// CPClient.FetchOpenCodeConfig -- see those fields' own doc comment
	// for the full worst-case-budget arithmetic (which already accounts
	// for BOTH fetches' own worst cases, run sequentially, summing to
	// well under FirstConnectBudget).
	OpenCodeConfigFetchMaxAttempts    int
	OpenCodeConfigFetchRetryBaseDelay time.Duration
	OpenCodeConfigFetchRetryMaxDelay  time.Duration

	// AgentConfigFetchTimeout (§27.2) bounds one attempt at the control
	// plane's /sessions/{id}/agent-config delivery route
	// (credentials.CPClient.FetchAgentConfig), tried up to
	// AgentConfigFetchMaxAttempts times at a pi session's boot, after the
	// sandbox secrets and in place of the OpenCode configuration, which a
	// pi session never fetches; AgentConfigFetchRetryBaseDelay and
	// AgentConfigFetchRetryMaxDelay space the attempts. Not specified;
	// chosen as OpenCodeConfigFetch*'s values, for a call of the same size
	// (two documents of at most 256 KiB), so a boot's worst case is
	// unchanged whichever runtime it runs
	// (TestDefaultTimeouts_SandboxSecretAndConfigFetchWorstCaseTimingBudget).
	AgentConfigFetchTimeout        time.Duration
	AgentConfigFetchMaxAttempts    int
	AgentConfigFetchRetryBaseDelay time.Duration
	AgentConfigFetchRetryMaxDelay  time.Duration

	// AutomationEnvVarFetchTimeout (§8 item 4, "automation env vars
	// reach the process, not just the prompt") bounds a SINGLE ATTEMPT at
	// CP's /sessions/{id}/automation-env-vars delivery endpoint
	// (internal/sandboxagent/credentials.CPClient.FetchAutomationEnvVars),
	// tried up to AutomationEnvVarFetchMaxAttempts times (below) at boot,
	// alongside SandboxSecretFetchTimeout/OpenCodeConfigFetchTimeout's own
	// calls, before `opencode serve` spawns (cmd/sandbox-agent's own
	// fetchAutomationEnvVars, automationenvvars.go). Not specified in the
	// plan; chosen the SAME 10s as every other boot-time delivery-endpoint
	// fetch in this file -- this call resolves at most one automation_runs
	// row plus its parent automations row, comparably lightweight to
	// SandboxSecretFetchTimeout's own "handful of name-keyed rows"
	// reasoning. Deliberately its own field, not a reuse of
	// SandboxSecretFetchTimeout -- the two calls hit different CP endpoints
	// resolving different tables (this codebase's own established
	// "separate field per delivery endpoint" precedent, see that field's
	// own doc comment for the identical choice against
	// ProviderCredentialFetchTimeout).
	AutomationEnvVarFetchTimeout time.Duration

	// AutomationEnvVarFetchMaxAttempts/AutomationEnvVarFetchRetryBaseDelay/
	// AutomationEnvVarFetchRetryMaxDelay mirror
	// SandboxSecretFetchMaxAttempts/SandboxSecretFetchRetryBaseDelay/
	// SandboxSecretFetchRetryMaxDelay's own identical shape and identical
	// values (3 attempts / 500ms base / 2s max), for
	// cmd/sandbox-agent/automationenvvars.go's own fetchAutomationEnvVars
	// call to CPClient.FetchAutomationEnvVars -- see those fields' own doc
	// comment for the full retry-classification and worst-case-budget
	// reasoning (this fetch's own worst case, 3*10s+2*2s=34s, stacks onto
	// that same running total of sequential boot-time delivery fetches,
	// still comfortably inside the 240s FirstConnectBudget ceiling
	// alongside every other boot-time activity).
	AutomationEnvVarFetchMaxAttempts    int
	AutomationEnvVarFetchRetryBaseDelay time.Duration
	AutomationEnvVarFetchRetryMaxDelay  time.Duration

	// CloudIdentityTokenLifetime (§27.3) is how long a CP-minted
	// cloud-identity OIDC token (POST /sessions/{id}/cloud-identity-token)
	// remains valid before its own `exp` claim expires. §27.3 gives this
	// explicitly: "exp ≈ 10 minutes" -- taken literally as 10 * time.Minute,
	// the plan's own stated approximation, not tightened or loosened
	// further without a stated reason.
	CloudIdentityTokenLifetime time.Duration

	// CloudIdentitySigningKeyOverlapWindow (§27.3) is how long a
	// just-retired oidc_signing_keys row keeps publishing in the JWKS
	// response after RotateSigningKeys marks its own retired_at, before it
	// drops out entirely -- §27.3's own rotation rule: "an overlap window
	// >= max token lifetime -- the same overlapping-validity discipline
	// §5.2 already applies to sandbox-token rotation" (that section's own
	// "previous-gen grace window during overlapping spawns"). A token
	// signed with the old key just before rotation must still verify for
	// the rest of its own natural life, so this must stay strictly above
	// CloudIdentityTokenLifetime (checked below, this chain's own single
	// link) -- not merely "greater or equal", the same explicit-margin
	// discipline §5.4 requires of every other pairwise link in this file.
	// Not specified numerically beyond that floor; chosen as 15min --
	// comfortably above the 10min token lifetime with margin to spare
	// (§27.8's own "clock skew between CP and cloud STS endpoints bounds
	// how short exp can safely go" concern cuts the other way, toward a
	// longer overlap being safer, never shorter).
	CloudIdentitySigningKeyOverlapWindow time.Duration

	// CloudIdentityConfigFetchTimeout ("cloud identity: sandbox-
	// side consumption + kubeconfig injection", §27.3/§27.4) bounds a
	// SINGLE ATTEMPT at CP's /sessions/{id}/cloud-identity-config delivery
	// endpoint (internal/sandboxagent/credentials.CPClient.
	// FetchCloudIdentityConfig), tried up to
	// CloudIdentityConfigFetchMaxAttempts times (below) at boot, alongside
	// SandboxSecretFetchTimeout/OpenCodeConfigFetchTimeout's own calls,
	// before the first per-binding mint attempt. Not specified in the
	// plan; chosen the SAME 10s as every other boot-time delivery-endpoint
	// fetch in this file -- this call resolves at most a handful of
	// identifier-only rows server-side (bindings grouped by kind, plus one
	// cluster row), comparably lightweight.
	CloudIdentityConfigFetchTimeout time.Duration

	// CloudIdentityConfigFetchMaxAttempts/CloudIdentityConfigFetchRetryBaseDelay/
	// CloudIdentityConfigFetchRetryMaxDelay mirror
	// SandboxSecretFetchMaxAttempts/SandboxSecretFetchRetryBaseDelay/
	// SandboxSecretFetchRetryMaxDelay's own identical shape and identical
	// values (3 attempts / 500ms base / 2s max), for
	// cmd/sandbox-agent/cloudidentity.go's own fetchCloudIdentityConfig
	// call to CPClient.FetchCloudIdentityConfig -- see those fields' own
	// doc comment for the full worst-case-budget arithmetic (which already
	// accounts for every sequential boot-time fetch summing to well under
	// FirstConnectBudget; this fetch's own worst case, 3*10s+2*2s=34s,
	// stacks onto that SAME running total, still comfortably inside the
	// 240s ceiling alongside every other boot-time activity).
	CloudIdentityConfigFetchMaxAttempts    int
	CloudIdentityConfigFetchRetryBaseDelay time.Duration
	CloudIdentityConfigFetchRetryMaxDelay  time.Duration

	// CloudIdentityTokenMintTimeout (§27.3) bounds a SINGLE
	// ATTEMPT at CP's /sessions/{id}/cloud-identity-token minting endpoint
	// (internal/sandboxagent/credentials.CPClient.MintCloudIdentityToken),
	// tried up to CloudIdentityTokenMintMaxAttempts times (below) --
	// called once per resolved binding at boot (cmd/sandbox-agent/
	// cloudidentity.go's own populateCloudIdentityTokenFiles), again on
	// every half-life refresh (the SAME function's own background loop,
	// woken every CloudIdentityTokenLifetime/2 -- a computed interval, not
	// a second stored duration, so it can never drift out of sync with
	// the lifetime it is literally half of), and once per kube-credential
	// subcommand invocation (main.go's runKubeCredentialHelper, for the
	// AuthKindOIDC cluster rung). Not specified in the plan; chosen the
	// SAME 10s as CloudIdentityConfigFetchTimeout immediately above -- an
	// RS256 sign is a fast, CPU-only operation server-side (no external
	// STS round trip; §27.3 is explicit that the cloud's own STS exchange
	// happens IN-SANDBOX, never CP-side), so this is, if anything, a
	// generous bound for a lightweight mint call.
	CloudIdentityTokenMintTimeout time.Duration

	// CloudIdentityTokenMintMaxAttempts/CloudIdentityTokenMintRetryBaseDelay/
	// CloudIdentityTokenMintRetryMaxDelay mirror
	// CloudIdentityConfigFetchMaxAttempts/CloudIdentityConfigFetchRetryBaseDelay/
	// CloudIdentityConfigFetchRetryMaxDelay's own identical shape and
	// identical values -- classifyMintTokenError (cmd/sandbox-agent/
	// deliveryretry.go) is this call's own retry-classification rule
	// (401/403/404/410/503 terminal, 5xx-other-than-503 and transport
	// errors retryable -- see that function's own doc comment for the
	// full "why 503 differs from every other delivery endpoint's own
	// retryable-5xx default" reasoning, this Step's own explicit gap
	// resolution). A background refresh call's own worst case
	// (3*10s+2*2s=34s) is bounded well below the token's own remaining
	// validity window at the moment a half-life refresh fires (half of
	// CloudIdentityTokenLifetime, i.e. 5 minutes at the shipped default --
	// see cmd/sandbox-agent/cloudidentity.go's own doc comment for the
	// full "why there is a real window to retry in" reasoning, this
	// Step's own first spec-gap resolution).
	CloudIdentityTokenMintMaxAttempts    int
	CloudIdentityTokenMintRetryBaseDelay time.Duration
	CloudIdentityTokenMintRetryMaxDelay  time.Duration

	// --- §27.5 standalone addition ("sandbox substrate: docker, egress
	// policy, toolchain", §27.5): no ordering relationship with either
	// invariant chain above (or with any prior Step's standalone
	// additions), so -- per those additions' own precedent -- a plain
	// field with a sensible default, not wired into a fake invariant
	// link.

	// DockerReadinessTimeout bounds how long internal/sandboxagent/boot.
	// RunDocker waits for dockerd to create its own Unix socket
	// (boot.DefaultDockerSocketPath) before giving up -- called ONLY
	// when a session's own SessionConfig.Docker is true (cmd/sandbox-
	// agent/main.go's own runBootSequence). Not specified in the plan;
	// chosen more generously than ServiceReadinessTimeout's own 30s (a
	// typical dev-server/mock-server cold start): dockerd's own startup
	// (initializing its overlay2 graph driver, bridge networking) is a
	// heavier, real-kernel operation under §27.5's own VM runtime option,
	// not a plain process binding a port -- 60s leaves comfortable
	// headroom without letting a genuinely stuck daemon stall the whole
	// boot sequence indefinitely. Polled at ServiceReadinessPollInterval
	// (250ms) -- the identical poll cadence services.Run already uses;
	// no second poll-interval field needed for what is structurally the
	// same "poll until ready or timeout" shape.
	DockerReadinessTimeout time.Duration

	// --- §10 standalone addition ("config/data seeding", §10-P6,
	// §13.4): no ordering relationship with either invariant chain above,
	// so -- per every prior Step's own standalone-addition precedent -- a
	// plain field with a sensible default, not wired into a fake
	// invariant link.

	// SeedRunTimeout bounds cmd/control-plane's own "seed" subcommand's
	// ENTIRE run (context.WithTimeout wrapping every item internal/app/
	// seed.Run processes, not a per-item bound) -- not specified in the
	// plan; chosen generously: a seed manifest processes a small,
	// operator-authored, human-scale list of rows (participants,
	// secrets, automations, repo settings), each one a handful of plain
	// INSERT/UPDATE statements, but the whole run is still a single CLI
	// invocation with no partial-progress resumption of its own (each
	// item IS individually idempotent -- see internal/app/seed/doc.go --
	// so a timed-out run is always safe to simply re-run) -- 5 minutes
	// leaves comfortable headroom for a large manifest against a
	// slow/contended database without letting a genuinely stuck
	// connection hang the operator's terminal indefinitely.
	SeedRunTimeout time.Duration

	// --- §30.4 standalone additions ("sandbox capability: GitHub App
	// read-only installation tokens"): no ordering relationship with
	// either invariant chain above, so -- per every prior Step's own
	// standalone-addition precedent -- plain fields with sensible
	// defaults, not wired into a fake invariant link.

	// GitHubAppJWTTTL bounds the "exp" claim of the short-lived JWT
	// internal/adapters/outbound/githubapp signs with the App's own
	// private key to authenticate AS THE APP (never as an installation)
	// for the two calls that need that identity: resolving a repo's
	// installation id, and minting that installation's own access token.
	// GitHub's own API rejects an App JWT whose "exp" is more than 10
	// minutes past "iat" -- this is a hard external ceiling, not a
	// judgment call, so this value must never be raised above it. Chosen
	// as 9 minutes: comfortable headroom under the 10-minute ceiling for
	// ordinary clock skew between this process and GitHub's own clock,
	// mirroring CloudIdentityTokenLifetime's own "chosen with margin
	// under an externally-imposed bound" reasoning.
	GitHubAppJWTTTL time.Duration

	// GitHubAppJWTClockSkew backdates the App JWT's "iat" claim so a small
	// clock difference between this process and GitHub cannot make a
	// freshly-signed token look future-dated.
	//
	// Not a per-deployment budget like its neighbours -- it is a fixed
	// allowance for skew, and GitHub's own tolerance is what makes any
	// particular value right. It lives here anyway, because the rule is
	// about where duration literals live and not about whether they are
	// tunable: a literal elsewhere is one the next reader has to go find,
	// whatever the reason it was put there.
	GitHubAppJWTClockSkew time.Duration

	// GitHubAppScopeCheckTimeout bounds the one-shot, boot-time GET /app
	// call cmd/control-plane's own startup sequence makes to introspect
	// the configured GitHub App's own granted permissions (§30.4's
	// "scope introspection, fail-closed, at boot") before this process
	// ever starts serving traffic. Not specified in the plan; chosen as
	// 10s, matching RepoSHAResolutionTimeout/CredentialFetchTimeout's own
	// "a single, lightweight GitHub REST GET" reasoning.
	GitHubAppScopeCheckTimeout time.Duration

	// GitHubAppMintTimeout bounds the two sequential GitHub REST calls
	// internal/adapters/outbound/githubapp.Client.MintInstallationToken
	// makes per credential mint (GET the repo's installation id, then
	// POST that installation's own access token, scoped contents:read +
	// metadata:read) -- internal/adapters/inbound/httpapi.ScmCredentials
	// calls this synchronously inside an HTTP handler, for a shadow
	// sandbox, a build boot and a pull request's review session, so it
	// must stay bounded. Not specified in the plan; chosen as 8s, and the
	// bound that matters is the caller's: the sandbox's credential helper
	// gives up after CredentialFetchTimeout (10s). The control plane must
	// answer first -- the read-only token, a named refusal (a repository
	// the GitHub App is not installed on), or a 500 -- or all the sandbox
	// ever sees is its own timeout while the server finishes a mint no one
	// is waiting for. 8s leaves 2s of that 10s for the handler's own
	// database reads and its response; two GitHub round trips normally
	// take a fraction of a second. (It was 20s, double GitHubGetPRTimeout's
	// single-GET baseline, when only a shadow sandbox minted -- already
	// past the helper's bound.) Far inside ScmCredentialTTL (15min), so a
	// slow mint cannot eat the credential's own advertised lifetime.
	// TestDefaultTimeouts_GitHubAppMintFinishesBeforeCredentialFetch pins
	// the ordering.
	GitHubAppMintTimeout time.Duration

	// LicenseNotBeforeSkew is internal/app/capability.Registry's own
	// nbfSkew (docs/design/boundaries-design.md, section 1.5): how far a host
	// clock is tolerated to run BEHIND the licence issuer's before a
	// grant's own "nbf" claim is treated as not-yet-valid. Widens nbf
	// only, in the direction that makes a grant activate slightly early
	// rather than slightly late -- it never widens a grant's own "exp",
	// which stays exact (a host clock running AHEAD expires a key early;
	// that is the safe direction, so nothing compensates for it). Not
	// given an explicit figure by any technical-plan section -- chosen as
	// 5 minutes, the same figure this file's own HMACWindow uses for its
	// own (unrelated) freshness window (§5.2): a deliberately round,
	// generous-enough default for the kind of drift a real self-hosted
	// deployment's own clock can have, without being so wide that a
	// genuinely stale key reads as current for long. A DISTINCT field
	// from HMACWindow despite the shared value, exactly like
	// GitHubAppJWTClockSkew's own neighbouring "distinct field,
	// coincidentally equal default" precedent above: this guards a
	// licence grant's own activation instant, never an HMAC bearer
	// token's freshness window.
	LicenseNotBeforeSkew time.Duration

	// KnowledgeRankerTimeout bounds a single call to a composed module's
	// own ports.KnowledgeRanker.Score (docs/design/boundaries-design.md,
	// section 2.2), layered onto the caller's own context by
	// controlplane's capabilitySwitchRanker before delegating to it --
	// never applied to the public knowledge.RecencyRanker, which is
	// first-party, synchronous, zero-I/O code this codebase already
	// trusts not to block. A composed module's own ranker is arbitrary
	// third-party code this switch cannot assume respects ctx's own
	// deadline unprompted, so the deadline is set explicitly rather than
	// left to the implementation to impose on itself (the KnowledgeRanker
	// port's own doc comment: "an implementation should still honor ctx's
	// own deadline ... it must never assume it will always be given
	// unlimited time").
	//
	// What this bound is, precisely, and what it is not. A Go deadline is
	// cooperative: context.WithTimeout signals, it does not interrupt. A
	// ranker that selects on ctx.Done returns at the deadline; a ranker
	// that ignores ctx entirely runs to completion and Score returns only
	// when it does -- measured at 2s against a 20ms bound while writing
	// this. So the guarantee here is "a well-behaved module ranker is
	// bounded", never "no module ranker can stall a review turn". Making
	// the stronger claim true would mean abandoning the call in a
	// goroutine and returning early, which converts a stall into a leak:
	// the goroutine still runs, still holds the caller's candidates, and
	// nothing joins it. A stall is observable and attributable; a leak is
	// neither, so the weaker guarantee is the deliberate choice and this
	// comment states it rather than letting the field name imply the
	// stronger one.
	//
	// Not given an explicit figure by any technical-plan section --
	// chosen as 10 seconds, matching GitHubAppScopeCheckTimeout/
	// OpenCodeConfigFetchTimeout/CloudIdentityConfigFetchTimeout's own
	// shared "a single, bounded external call" reasoning: generous enough
	// for a real hybrid lexical+embeddings retrieval call, short enough
	// that a cooperative ranker degrades to the gate's own order promptly.
	KnowledgeRankerTimeout time.Duration

	// -- §12.2 item 6 ("analytics: platform-wide rollup") --

	// PlatformAnalyticsWindow bounds every platform-wide
	// analytics rollup (sessions-per-day, success rate, top failure
	// reasons, cost by model, boot p95) -- the SAME "explicit active/
	// recent window, never an unbounded scan" discipline
	// ReviewVerdictAnalyticsWindow already applies one section up in the
	// technical plan (§21.1), at the SAME 30-day figure ("a month of
	// history is long enough for a stable rollup, bounded"). A DISTINCT
	// field from ReviewVerdictAnalyticsWindow rather than a shared one,
	// even though the two values coincide today: one bounds a repo-scoped
	// review-verdict read model, this one bounds a platform-wide
	// session/turn/event read model over entirely different tables --
	// mirrors DigestChannelDiscoveryLookback's own identical
	// "conceptually separate axis, numerically the same 30 days" relationship
	// to ReviewVerdictAnalyticsWindow.
	PlatformAnalyticsWindow time.Duration

	// -- technical plan §43.16 ("Grants, tokens, and revocation": the MCP
	// authorization server) --
	//
	// Three ordering links, all checked by Validate: an authorization code
	// must expire well inside the consent window that produced it
	// (MCPAuthorizationRequestTTL > MCPAuthorizationCodeTTL), an access
	// token well inside the refresh token issued beside it
	// (MCPRefreshTokenTTL > MCPAccessTokenTTL), and a refresh token well
	// inside the grant it is issued under (MCPGrantMaxLifetime >
	// MCPRefreshTokenTTL) -- which also puts the access token inside the
	// grant. The token endpoint caps every token at its grant's own expiry
	// anyway, so the last two links are about sane configuration, not a
	// correctness guarantee on their own. MCPDiscoveryCacheMaxAge is
	// ordered against nothing (its own doc comment says why). Every TTL
	// here fails CLOSED at zero: a zero TTL makes what it bounds read as
	// already expired.
	// The two fields that are not TTLs do not fail closed, and need not:
	// a zero MCPGrantLastUsedWriteInterval only undoes its own coalescing
	// (one last_used_at write per /mcp call), and a zero
	// MCPDiscoveryCacheMaxAge only makes clients re-fetch the discovery
	// documents every time -- neither widens what anything may do.

	// MCPAuthorizationRequestTTL is how long a validated GET
	// /oauth/authorize request waits for the user's consent decision,
	// sign-in included. Mirrors OAuthStateTTL's own 10-minute "a real
	// browser round trip, and no longer" figure.
	MCPAuthorizationRequestTTL time.Duration

	// MCPAuthorizationCodeTTL is how long an issued authorization code may
	// be exchanged at POST /oauth/token. OAuth 2.1 recommends at most 10
	// minutes; the exchange happens immediately after the redirect in
	// every real client, so 60 seconds.
	MCPAuthorizationCodeTTL time.Duration

	// MCPAccessTokenTTL is how long an MCP access token authenticates
	// /mcp calls before the client must obtain a new one -- with the
	// refresh token issued beside it, without going back through consent.
	// The MCP authorization spec asks for short-lived access tokens; one
	// hour. Revocation never waits for this: the bearer check re-reads the
	// grant on every call.
	MCPAccessTokenTTL time.Duration

	// MCPRefreshTokenTTL is how long an MCP refresh token may be exchanged
	// for a new access token. Every refresh rotates it -- the replacement
	// gets a fresh MCPRefreshTokenTTL -- and every refresh token is capped
	// at its chain's end (MCPGrantMaxLifetime after the consent that began
	// the chain) and at its grant's own expiry, so a client in regular use
	// refreshes until MCPGrantMaxLifetime and one left idle this long must
	// consent again. 30 days.
	MCPRefreshTokenTTL time.Duration

	// MCPGrantMaxLifetime is the absolute lifetime of a consent: of the
	// grant it creates or renews, and of the refresh chain its code
	// begins -- after it, the user must consent again, whatever the client
	// does. A later consent renews the grant, never a chain an earlier
	// consent began (technical plan §43.16). 90 days.
	MCPGrantMaxLifetime time.Duration

	// MCPGrantLastUsedWriteInterval coalesces the bearer check's
	// "last used" stamp: a grant's last_used_at is rewritten at most once
	// per interval, so a busy client costs one write per interval rather
	// than one per call. 5 minutes -- the Connected apps list shows
	// "last used" to the nearest few minutes, which is all it needs.
	MCPGrantLastUsedWriteInterval time.Duration

	// MCPDiscoveryCacheMaxAge is the Cache-Control max-age both discovery
	// documents carry (the protected-resource and authorization-server
	// metadata, technical plan §43.14): how long a client may reuse them
	// before asking again, which bounds how stale they can be when a client
	// next starts an authorization flow. Validate orders it against no
	// token lifetime: a client refreshes its access token at the token
	// endpoint it already knows, without re-reading either document, so no
	// token lifetime bounds when it next reads them -- and a scope newly
	// offered after an upgrade needs a new consent anyway, since a refresh
	// can only narrow. 5 minutes.
	MCPDiscoveryCacheMaxAge time.Duration

	// -- technical plan §43.15 ("Clients: pre-registration, metadata
	// documents, dynamic registration") --
	//
	// Validate checks three ordering links: a metadata document's fetch
	// must fit well inside the time its result is trusted
	// (MCPClientMetadataCacheTTL > MCPClientMetadataFetchTimeout); a
	// client counts as unused only well after its cached document could
	// last be used (MCPDynamicClientUnusedTTL > MCPClientMetadataCacheTTL
	// -- the sweep itself counts from the end of that time, a failed
	// re-fetch's grace included, so a client the authorization endpoint
	// may still serve from its cache is never a candidate whatever these
	// are; this is sane configuration, not the guarantee); and a
	// registered client always outlives the consent window of the
	// authorization it registered for (MCPDynamicClientUnusedTTL >
	// MCPAuthorizationRequestTTL -- the sweep also skips any client with a
	// pending request, so this too is sane configuration, not the
	// guarantee).
	// And two positivity checks on the registration rate limit, whose zero
	// interval would mean NO limit (rate.Every(0) is rate.Inf) -- the one
	// field here that fails OPEN at zero -- and whose burst below one would
	// refuse every registration.

	// MCPClientMetadataFetchTimeout bounds one whole client ID metadata
	// document fetch -- every redirect, the TLS handshakes, and the body
	// -- so an unresponsive or trickling document host holds a GET
	// /oauth/authorize for at most this long. 5 seconds.
	MCPClientMetadataFetchTimeout time.Duration

	// MCPClientMetadataCacheTTL is how long a fetched client ID metadata
	// document is trusted before the next authorization re-fetches it. A
	// fixed ceiling: the document's own Cache-Control max-age (or
	// no-store/no-cache) may only SHORTEN it, never extend it, so a
	// document that changes -- a redirect URI withdrawn -- is seen within
	// this long whatever its host says. The first failed re-fetch of a
	// stale document since its last successful fetch keeps the cached
	// document for ONE more TTL, measured from that failure, and no
	// longer -- and never past TWO TTLs after that last successful fetch,
	// so a document not read for longer gets no grace at all: past it the
	// client is refused until a fetch succeeds. 1 hour.
	MCPClientMetadataCacheTTL time.Duration

	// MCPDynamicClientUnusedTTL is how long a dynamically registered or
	// metadata-document client with no grant (and no pending authorization
	// request) is kept before the expired-credential sweep deletes it --
	// counted from the latest of its registration, its last successful
	// fetch and the end of the time its cached document may be used (a
	// failed re-fetch's grace included). Pre-registered clients, and
	// clients an operator disabled, are never swept. It bounds how long a
	// client an unauthenticated registration created outlives its last use,
	// not how many such clients there are: only the brakes limit that, per
	// network (technical plan §43.14). 24 hours.
	MCPDynamicClientUnusedTTL time.Duration

	// MCPRegisterRateInterval is the refill interval of the per-network
	// token bucket in front of POST /oauth/register: after a burst of
	// MCPRegisterRateBurst registrations, one client network -- one IPv4
	// address, whether it arrives as IPv4 or inside an IPv6 address that
	// carries it, or one IPv6 /48 (mcpauth.ClientAddressKey) -- may
	// register one more client per interval.
	// In-memory, per replica -- a brake on table growth, not a correctness
	// property. 12 minutes.
	MCPRegisterRateInterval time.Duration

	// MCPRegisterRateBurst is the per-network burst POST /oauth/register
	// admits before MCPRegisterRateInterval paces it. A count, kept beside
	// its interval. 5.
	MCPRegisterRateBurst int

	// -- technical plan §43.14 (the token and authorization endpoints'
	// brakes, and the pending-request cap) --
	//
	// No ordering links: each brake is keyed and refilled on its own. Four
	// positivity checks, one per brake, the registration limit's own shape:
	// a zero interval would be NO limit at all (rate.Every(0) is rate.Inf,
	// failing OPEN), and a burst below one would refuse every request. And
	// one on the cap, whose value below one would refuse every
	// authorization.

	// MCPTokenEndpointRateInterval is the refill interval of the
	// per-network token bucket in front of POST /oauth/token: after a burst
	// of MCPTokenEndpointRateBurst requests, one client network -- one IPv4
	// address, whether it arrives as IPv4 or inside an IPv6 address that
	// carries it, or one IPv6 /48 (mcpauth.ClientAddressKey) -- may make
	// one more token request per interval. A client in use makes one code
	// exchange per consent and one refresh per MCPAccessTokenTTL, so many
	// users behind one address still fit. A request the brake refuses
	// reaches no handler and spends nothing: a refresh token refused here
	// is not rotated and can be presented again. In-memory, per replica --
	// a brake on abuse, not a correctness property. 2 seconds.
	MCPTokenEndpointRateInterval time.Duration

	// MCPTokenEndpointRateBurst is the per-network burst POST /oauth/token
	// admits before MCPTokenEndpointRateInterval paces it. A count, kept
	// beside its interval. 10.
	MCPTokenEndpointRateBurst int

	// MCPAuthorizeRateInterval is the refill interval of the per-network
	// token bucket in front of GET /oauth/authorize, where every valid
	// request stores a row until MCPAuthorizationRequestTTL: after a burst
	// of MCPAuthorizeRateBurst requests, one client network may start one
	// more authorization per interval. A person starts one per consent.
	// In-memory, per replica. 3 seconds.
	MCPAuthorizeRateInterval time.Duration

	// MCPAuthorizeRateBurst is the per-network burst GET /oauth/authorize
	// admits before MCPAuthorizeRateInterval paces it. A count, kept beside
	// its interval. 10.
	MCPAuthorizeRateBurst int

	// MCPMaxPendingAuthorizationRequestsPerClient is how many authorization
	// requests one client may have waiting for a decision -- unexpired and
	// not consumed -- at once: past it, GET /oauth/authorize for that
	// client is refused with a page, storing nothing, until one of them is
	// decided or expires (MCPAuthorizationRequestTTL). Unlike the in-memory
	// brakes above, a bound Postgres enforces, whatever the number of
	// replicas or of networks the requests come from -- on one client's
	// requests, not on the table: while metadata documents or dynamic
	// registration let a party mint clients, each new one starts with an
	// empty cap (technical plan §43.14). A count, kept beside the TTL that
	// bounds how long each request waits. 100.
	MCPMaxPendingAuthorizationRequestsPerClient int

	// -- technical plan §43.6/§43.8 (the per-grant brakes on /mcp itself) --
	//
	// Keyed by the MCP grant a call is authorized by, never by address: a
	// grant is one user's approval of one client, so one runaway client
	// spends only its own bucket. The same shape and checks as the brakes
	// above: a zero interval would be no limit at all (rate.Every(0) is
	// rate.Inf, failing OPEN), and a burst below one would refuse
	// everything. In-memory, per replica -- a brake, not a correctness
	// property -- so N replicas admit up to N times these values, and a user
	// with several grants has a bucket per grant.

	// MCPCallRateInterval is the refill interval of the per-grant bucket in
	// front of POST /mcp, mounted after the bearer gate: after a burst of
	// MCPCallRateBurst calls, one grant may make one more call per interval.
	// A refused call is answered 429 before its body is read, so no tool
	// runs. 1 second.
	MCPCallRateInterval time.Duration

	// MCPCallRateBurst is the per-grant burst POST /mcp admits before
	// MCPCallRateInterval paces it. A count, kept beside its interval. 30.
	MCPCallRateBurst int

	// MCPCreateSessionRateInterval is the refill interval of the per-grant
	// bucket narvi_create_session consults after its arguments validate and
	// before its twin runs: after a burst of MCPCreateSessionRateBurst
	// calls, one grant may make one more per interval. Every call takes
	// one, a same-key retry included, since only the twin can tell it is
	// one; so the bucket bounds the sessions a grant starts. Every session
	// started spawns a sandbox and spends on models, which a call brake
	// paced in seconds does not bound. 1 minute.
	MCPCreateSessionRateInterval time.Duration

	// MCPCreateSessionRateBurst is the per-grant burst of
	// narvi_create_session calls before MCPCreateSessionRateInterval paces
	// them. A count, kept beside its interval. 5.
	MCPCreateSessionRateBurst int

	// -- technical plan §43.20 (a session's status and the suggested delay
	// before reading it again) --
	//
	// GET /api/sessions/{sessionID}/status, and narvi_get_session_status
	// over it, answer suggestedDelaySeconds: how long a client should wait
	// before its next read, from session.SuggestedReadDelay's per-activity
	// table below, clamped to [MCPStatusDelayFloor, MCPStatusDelayCeiling].
	// A hint that keeps a polling client quiet, never a brake: nothing
	// refuses a read that comes sooner.
	//
	// Links (no margin, unlike this file's slower chains -- these values are
	// seconds apart): the floor is positive (a zero floor tells a client to
	// read again at once), and every per-activity value lies inside
	// [MCPStatusDelayFloor, MCPStatusDelayCeiling], so the clamp in
	// SuggestedReadDelay is a defense, never the thing that decides a
	// shipped value.

	// MCPStatusDelayStarting is the suggestion while a session is queued
	// and no warm sandbox can take the turn yet (none, starting, or being
	// replaced): a cold start is bounded by FirstConnectBudget, minutes
	// rather than seconds. 15 seconds.
	MCPStatusDelayStarting time.Duration

	// MCPStatusDelayQueued is the suggestion while a session is queued on a
	// warm sandbox: dispatch is imminent. 5 seconds.
	MCPStatusDelayQueued time.Duration

	// MCPStatusDelayRunning is the suggestion while a turn is in flight.
	// 10 seconds.
	MCPStatusDelayRunning time.Duration

	// MCPStatusDelayDelivering is the suggestion while nothing is queued or
	// running but a completed turn's branch is being pushed and its pull
	// request opened: a git push and a few API calls. 5 seconds.
	MCPStatusDelayDelivering time.Duration

	// MCPStatusDelayScheduled is the most the suggestion waits while
	// nothing is queued, running or being delivered but the server holds
	// work that can create a turn with no new input (technical plan
	// §43.20's inventory: a timer whose kind can create one, a release
	// manifest check still to come or still running) -- a debounce of
	// minutes, or a check of minutes: polled like a cold start. Never past
	// that work's own due instant plus MCPStatusScheduledMargin. 15
	// seconds.
	MCPStatusDelayScheduled time.Duration

	// MCPStatusScheduledMargin is how long after scheduled work comes due
	// its handler is given to act -- insert the turn, or decline -- before
	// a read should see the result: the scheduled suggestion never reaches
	// past the due instant plus this margin. It also bounds a release
	// manifest check whose worker died mid-run: a claimed check stops
	// counting once ReleaseManifestCheckTimeout plus this margin has passed
	// since its claim (the worker's own context ends the check at
	// ReleaseManifestCheckTimeout). 5 seconds.
	MCPStatusScheduledMargin time.Duration

	// MCPStatusDelayAwaitingHuman is the suggestion while nothing is queued
	// or running and a person must act (a plan awaiting approval, a
	// workflow step awaiting a decision, a run escalated for review): human
	// latency. 60 seconds.
	MCPStatusDelayAwaitingHuman time.Duration

	// MCPStatusDelaySettled is the suggestion once a session is finished
	// or idle: nothing changes without new input. 300 seconds.
	MCPStatusDelaySettled time.Duration

	// MCPStatusDelayFloor is the least delay ever suggested. 2 seconds.
	MCPStatusDelayFloor time.Duration

	// MCPStatusDelayCeiling is the most delay ever suggested. 300 seconds.
	MCPStatusDelayCeiling time.Duration

	// MCPStatusDeliveryWindow bounds how long a completed turn's push and
	// pull request keep its session "delivering" -- never settled -- after
	// they began (sandboxes.pr_delivery_started_at, migrations/000145;
	// session.PRDeliveryOpen). The stamp is cleared as soon as the pull
	// request is created, the push fails or the push cannot be sent, so
	// this bound matters only for a push that never reports back (its
	// sandbox gone, its push_complete lost): past it, the session reads
	// finished whatever the stamp says, and cannot stay unsettled for good.
	// The stamp is taken when the turn completes, so everything between
	// that and the pull request counts against it. Validate keeps it above
	// one repo's whole chain at its own limits, plus MinTimeoutMargin, so a
	// slow delivery still within its own timeouts never reads finished
	// early: SnapshotMintTimeout (the snapshot command is sent just before
	// the push, and the sandbox agent handles commands one at a time, so
	// the push waits behind the mint -- which, even when it times out, does
	// not stop the push), then in the sandbox RepoSHADiscoveryTimeout (the
	// runtime's own remote URL, for a remote other than origin),
	// RepoCloneTimeout (the push: its read, git push and its publish) and
	// RepoSHADiscoveryTimeout again (an agent an earlier image carries reads
	// the pushed head's sha; today's reports the commit it pushed, and takes
	// none of it), then on the control plane RepoSHAResolutionTimeout
	// and PRCreateTimeout (createPRBestEffort). A session's repositories
	// are pushed one after another, so several slow ones can outlast it.
	// 10 minutes.
	//
	// The push endpoint reads the same bound for a push's window
	// (technical plan §30.4, internal/adapters/inbound/httpapi's
	// gitpush.go, through sessionactor.ReadCreatorCredentialWindow): it
	// accepts a push of the session's branch only while the stamp is
	// younger than this, on the database's clock, so a delivery that never
	// reports back does not keep the endpoint open for the rest of the gen.
	// No sandbox holds a write-capable credential to push with otherwise.
	// What a slow delivery can still lose to it: the agent pushes its
	// session's repositories one after another (each push bounded by
	// RepoSHADiscoveryTimeout, RepoCloneTimeout and, for the agent of an
	// earlier image, RepoSHADiscoveryTimeout again, 5m10s), and the endpoint checks the window when each push
	// starts. Two repositories pushing at their slowest both start inside
	// the window (the snapshot mint, one push chain and the next
	// repository's remote lookup, 6m15s; Validate holds that below the
	// window by MinTimeoutMargin); a third or later one at its slowest can
	// start after it. It is then refused, its push fails (push_error), and
	// the next turn's push carries those commits. No fixed bound would
	// cover every count, since a session's repositories are not bounded in
	// number.
	MCPStatusDeliveryWindow time.Duration

	// -- technical plan §43.20 (the bounded wait, row 182's piece (b)) --
	//
	// GET /api/sessions/{sessionID}/status?waitSeconds=N, and
	// narvi_wait_for_session over it, read the session's status at once
	// and, while it is not settled, again every MCPWaitPollInterval, until
	// it is or MCPWaitMaxDuration has passed (sessionactivity.Waiter). Each
	// read takes a pool connection for its one statement and gives it back
	// before the sleep, so a wait never holds a connection, and it wakes by
	// polling Postgres -- the only authority (§5.1) -- never through the
	// in-process event hub, which hears only the actors of its own replica.
	//
	// Links: the interval is positive and below the maximum (a wait polls
	// at least twice); it is no longer than MCPStatusDelayFloor (a client
	// polling the status at the least suggested delay never reads faster
	// than a wait does); and it is below ShutdownGracePeriod (a wait that
	// began a read as the drain started is still well inside it). The
	// three caps nest: per key at most per user, per user at most per
	// replica -- a cap above the one that contains it could never bind.
	// The HTTP server sets no WriteTimeout (controlplane.newHTTPServer;
	// TestOAuth_ProductionRouter/Wait_ShutdownInterruptsPromptly_RunServer
	// pins it): were one added, it must exceed MCPWaitMaxDuration, or a
	// full-length wait would be cut before its answer is written.

	// MCPWaitMaxDuration is the most one wait blocks: a longer
	// waitSeconds, or none through the tool, is clamped to it, and the
	// wait then answers the latest status with wait.reason "timeout".
	// With the tool's JSON responses nothing is written until the answer,
	// so it stays under the 30-60 s idle timeouts common reverse proxies
	// and load balancers apply by default. 25 seconds.
	MCPWaitMaxDuration time.Duration

	// MCPWaitPollInterval is how long a wait sleeps between two reads of
	// the session's status. 1 second.
	MCPWaitPollInterval time.Duration

	// MCPWaitMaxConcurrentPerKey is how many waits one caller may have
	// running at once on one replica -- the key being the MCP grant the
	// request was authenticated under, or the signed-in user for a cookie
	// request. A wait past it does not wait: it answers the status at once
	// with wait.reason "capacity", a normal result, never an error. In
	// memory, per replica, like the other MCP brakes. A count, kept beside
	// the wait's own durations. 2.
	MCPWaitMaxConcurrentPerKey int

	// MCPWaitMaxConcurrentPerUser is how many waits one signed-in user may
	// have running at once on one replica, whatever surface they came
	// through: every MCP grant of theirs and their browser, together. A
	// user holds one grant per MCP client and may authorize any number of
	// clients, so the per-key cap alone would let one user hold every slot
	// of the replica; this one bounds them all. Past it a wait degrades
	// exactly as past the per-key cap. A count. 4.
	MCPWaitMaxConcurrentPerUser int

	// MCPWaitMaxConcurrentPerReplica is how many waits one replica runs at
	// once, all callers together; past it a wait degrades exactly as past
	// the per-key cap. A count. 32.
	MCPWaitMaxConcurrentPerReplica int

	// -- technical plan §43.20 (a session's result, row 182's piece (c)) --
	//
	// GET /api/sessions/{sessionID}/result, and narvi_get_session_result
	// over it, read each assessed verdict's freshness live on every call
	// (reviewfreshness.Assess): the pull request, then the base branch and
	// ancestor link where they can change the answer -- a sequence whose
	// per-call bounds (GitHubGetOpenPRTimeout, then
	// DecisionInboxResolveBranchSHATimeout and DecisionInboxIsAncestorTimeout
	// twice each) add up to about 70 seconds. With the tool's JSON responses
	// nothing is written until the answer, so the whole live phase of one
	// call is bounded by SessionResultLiveReadBudget: a verdict not
	// established within it reads unconfirmed, saying it ran out of time.
	// The answer then carries suggestedDelaySeconds, from the small table
	// below, clamped to [SessionResultDelayFloor, SessionResultDelayCeiling]
	// -- a hint that keeps a polling client quiet, never a brake.
	//
	// Links (orderings with no margin, like the status delay table's): the
	// budget is positive and strictly below MCPWaitMaxDuration, the bound
	// already chosen to stay under common proxies' idle timeouts -- the
	// headroom covers the one snapshot read before the live phase and the
	// encoding after it; the floor is strictly above the budget, so a client
	// that waits the least suggested delay never starts a result call while
	// its previous call's live reads can still be running; and every table
	// value lies inside [floor, ceiling], so the clamp is a defense, never
	// the thing that decides a shipped value.

	// SessionResultLiveReadBudget is the most one result call spends on its
	// live reads, all pull requests together (they run concurrently). 20
	// seconds.
	SessionResultLiveReadBudget time.Duration

	// SessionResultDelayUnsettled is the suggestion while the result can
	// still change with no new input: the session is not settled (queued,
	// running, delivering, scheduled) -- its status, or the bounded wait,
	// is then the cheap way to learn when it has -- or the review session
	// behind the review of a pull request it opened is not, so that review
	// can start, end or run again on its own (an attempt queued or running,
	// the review reading in_progress; a re-review scheduled). 30 seconds.
	SessionResultDelayUnsettled time.Duration

	// SessionResultDelayLiveRead is the suggestion once nothing in the
	// result can change on its own but at least one verdict's freshness
	// was read live: it changes only when a pull request or its base
	// moves, and every read of the result asks the code host again, on the
	// deployment's shared bot token. 60 seconds.
	SessionResultDelayLiveRead time.Duration

	// SessionResultDelaySettled is the suggestion once nothing in the
	// result can change on its own and nothing was read live: the session
	// and every review session behind a review it reports are settled, so
	// the result changes only with new input -- a prompt, a review
	// requested, a push. 300 seconds.
	SessionResultDelaySettled time.Duration

	// SessionResultDelayFloor is the least delay a result ever suggests.
	// 30 seconds.
	SessionResultDelayFloor time.Duration

	// SessionResultDelayCeiling is the most delay a result ever suggests.
	// 300 seconds.
	SessionResultDelayCeiling time.Duration

	// --- §3.2 boot-evidence fallback. Linked, by Validate, to the boot
	// steps it must outlast and to the sandbox lifetime it must fit in.

	// BootEvidenceFallback is how long a sandbox generation that has shown
	// no boot evidence may stay Booting, its heartbeats flowing, before a
	// heartbeat's null lastBootPhase is accepted as boot completion anyway
	// (technical plan §3.2's boot-evidence rule;
	// internal/app/sessionactor's handleSandboxEvent). It exists for a
	// sandbox-agent built before boot_timing existed (2026-08-20), booting
	// a repo with no service and no Docker: it shows no evidence at all,
	// and every snapshot descended from a sandbox it booted keeps running
	// it (§35.2). Without this bound such a sandbox stayed Booting for as
	// long as it heartbeated, and every restore of its snapshot did the
	// same. An agent built from 2026-08-20 up to the fix (2026-09-28),
	// booting with no service and no Docker, gets here too whenever its
	// boot is still running at the bound: its only evidence is the
	// boot_duration it sends once its boot has ended. A fixed agent does
	// not. internal/app/sessionactor's bootevidence.go states who gets
	// here, and when.
	//
	// It must be longer than any boot that agent can still be running, or a
	// null phase would again be read as completion mid-boot -- the defect
	// the rule exists to close. Validate keeps it at least MinTimeoutMargin
	// above PreEvidenceAgentBootCeiling (one repo's boot with every step at
	// its timeout: 54m12s with these defaults), and keeps FirstConnectBudget
	// plus it at least MinTimeoutMargin below ProviderHardCap, so it can
	// fire within the sandbox's own lifetime. It covers one repo. Repos
	// boot one after another, but a bound scaled by the repo count would
	// pass ProviderHardCap from the third repo on, where it could never
	// fire, and the hold would be unbounded again. A multi-repo boot whose
	// steps together run past it can therefore still be read as complete
	// before it is: after an hour, where a control plane without the rule
	// read that same agent's boot as complete at its first heartbeat. So
	// can a boot of the later agent that outlasts it: several long repos,
	// or, for one built from 2026-09-24, even a single repo with every step
	// at its timeout (PreEvidenceAgentBootCeiling does not count that
	// agent's steps).
	//
	// Not specified in the plan; chosen as 60min, the ceiling rounded up.
	BootEvidenceFallback time.Duration

	// RequestStoreRetention is how long a stored request (technical plan
	// §52.4: a step's provider request, kept where every repository of its
	// session opted in) is kept after its turn ended; the request store's
	// sweep then deletes the turn's segments and steps together, and the
	// manifests stay. A turn that never recorded an end counts from its
	// creation. 14 days, the owner's decision of 2026-12-18: the smallest
	// retention that still lets a person ask for a measure the same week.
	// Validate keeps it at least MinTimeoutMargin above
	// RequestStoreSweepInterval.
	RequestStoreRetention time.Duration
	// RequestStoreSweepInterval is how often the request store's sweep
	// deletes the requests of turns past RequestStoreRetention. A request
	// is therefore gone at most one interval after its 14 days. Not
	// specified in the plan beyond "its own interval"; chosen as one hour.
	RequestStoreSweepInterval time.Duration
	// RequestStoreCallTimeout bounds each call the session actor makes to
	// the request store (technical plan §52.4): a dispatch's decision, a
	// segment's chunk, a step's layout. The actor makes them between two
	// events, so a call waiting on a lock holds the turn's prompt and every
	// later event's reply; past this it is given up and reads as a turn
	// that does not store, and the actor makes no other call for
	// SandboxEventAckTimeout, so a run of them never adds up. Validate
	// keeps it at most half SandboxEventAckTimeout: an event behind one
	// given-up call is still answered within its window. Not specified in
	// the plan; chosen as 2s, far above a chunk's write (milliseconds).
	RequestStoreCallTimeout time.Duration
	// RequestSegmentSendBudget is how long a step of a pi turn goes on
	// sending its request's segments (technical plan §52.4), read between
	// two events: the control plane reads the next frame once it has
	// written the last to the store, so on a slow store the step, its
	// turn's end and a Stop would wait for all of them. Past it the rest
	// goes with the next step. An event being written then is waited for,
	// so a step holds for a little more on such a store. Not specified in the plan; chosen as 1s: a
	// request of 16 MiB takes a fifth of it on a healthy store.
	RequestSegmentSendBudget time.Duration
	// PiSpoolRemovalTimeout bounds each removal of a turn's spool directory
	// (internal/sandboxagent/piproc, technical plan §52.4), which a command
	// left running can keep filling: the next prompt waits for it. What is
	// left goes when the process stops, its commands killed, within this
	// bound again, or with the next launch in its slot. Not specified in the
	// plan; chosen as 2s, far above what a turn leaves there.
	PiSpoolRemovalTimeout time.Duration

	// ModelRelayCallTimeout is the most one call through the model relay
	// (technical plan §45.5) may run, from its reservation to its end. The
	// relay ends a longer one, and the ledger counts a call still open past
	// it as cut off by a crash: it no longer holds one of its attempt's
	// places for calls in flight, and stays charged its reservation. 15
	// minutes: a model's longest answer, 64,000 tokens of thinking and text,
	// with room. Validate keeps it positive, since at zero no call would
	// ever count as in flight, and MinTimeoutMargin below TurnDeadline, how
	// long an attempt's tokens last.
	ModelRelayCallTimeout time.Duration
	// ModelRelayIdleTimeout is how long the relay waits for the provider
	// before it ends the call: for its answer to begin, once it has the
	// request, then for each next byte, and for the whole of an error's body.
	// 5 minutes: a long thinking is told by the provider's own pings, and
	// what says nothing for that long is not coming back. Validate keeps it
	// positive and MinTimeoutMargin below ModelRelayCallTimeout.
	ModelRelayIdleTimeout time.Duration
	// ModelRelayPingInterval is how long a connection to the provider may be
	// silent before the relay asks, by an HTTP/2 ping, whether it is still
	// there, and ModelRelayPingTimeout how long it has to say so before it is
	// closed. 15 seconds each. Calls share a connection: without them, a
	// dead one takes every call after it, each charged its reservation, until
	// the system gives it up. Validate keeps both positive, a zero being no
	// ping at all, and their sum MinTimeoutMargin below
	// ModelRelayIdleTimeout, or a call would be given up before its
	// connection is.
	ModelRelayPingInterval time.Duration
	ModelRelayPingTimeout  time.Duration
	// ModelRelayKeepAliveInterval is how often the relay writes to a host it
	// has had nothing to send, so no proxy in between takes the call for
	// dead. 15 seconds, well under the 60 seconds of silence a common proxy
	// allows. Validate keeps it positive, a ticker's need, and
	// MinTimeoutMargin below ModelRelayIdleTimeout.
	ModelRelayKeepAliveInterval time.Duration
	// ModelRelaySettleTimeout bounds each write of a call to the ledger, its
	// reservation and then its cost, both made even when the host has gone. 5
	// seconds, for a write of milliseconds that can wait for its attempt's
	// lock. Validate keeps it positive.
	ModelRelaySettleTimeout time.Duration
	// ModelRelayDrainGrace is how long the calls in progress have to finish
	// once this process shuts down, before the relay ends them itself and
	// records them. 3 seconds. Validate keeps it positive, and its sum with
	// ModelRelaySettleTimeout and two of ModelRelayCutWriteTimeout below
	// ShutdownGracePeriod: a call cut later would stay open in the ledger and
	// hold its attempt's place.
	ModelRelayDrainGrace time.Duration
	// ModelRelayBodyTimeout is how long a request to the relay has to send
	// its body, once the relay has room for it. 60 seconds: 16 MiB, the
	// longest, on a link of some 2 Mbit/s. Validate keeps it positive.
	ModelRelayBodyTimeout time.Duration
	// ModelRelayWriteTimeout is how long one write to the host may take. The
	// server sets no write timeout of its own, so without it a host that
	// stops reading would hold its call past every other bound. 30 seconds.
	// Validate keeps it positive.
	ModelRelayWriteTimeout time.Duration
	// ModelRelayCutWriteTimeout takes its place once the shutdown has ended
	// the calls in progress, for the write a host is not taking and then for
	// the last one, which tells the host: ModelRelayWriteTimeout alone would
	// outlast the process. Half a second, for bytes the connection's buffer
	// has room for unless the host reads nothing. Validate keeps it positive.
	ModelRelayCutWriteTimeout time.Duration
}

// PreEvidenceAgentBootCeiling is the longest one repo's boot can run in a
// sandbox-agent that shows no boot evidence (technical plan §3.2), every
// step at its own timeout plus ProcessStopGracePeriod -- the most a step
// takes before it is killed. BootEvidenceFallback must outlast it.
//
// Only an agent built before boot_timing (2026-08-20) booting a repo with
// no service and no Docker never shows evidence: a service or dockerd
// reports a boot_progress, and every later agent sends a boot_duration
// once its boot has ended. The steps are therefore that agent's, counted
// at 3738b77, the last commit before boot_timing. Every earlier agent
// runs a subset of them, and each field below has kept the value it was
// added with. A later agent built before the fix (2026-09-28) shows no
// evidence until that boot_duration either, and its steps are not counted
// here: b0bab4a (2026-09-24) added up to eleven local git steps to every
// sync -- an init, six config writes and four sparse-config steps -- which
// took one repo_image repo with a moved
// workspace, every step at its timeout, to at least 60m12s. Such a boot
// reaches BootEvidenceFallback mid-boot. The bound is kept to the agent
// that has no other way out of Booting; the later one does, at the end of
// its boot.
//
//   - preparing the repo, the longer of: a snapshot_restore or repo_image
//     sync -- 3 network steps (ls-remote, then the default-branch and
//     target-branch fetches; GitFetchStepTimeout) and 10 local git steps
//     (the local-branch probe, status, stash push, the checkout's 3 probes
//     and the checkout itself, stash pop, and 2 sparse-checkout steps;
//     GitSyncStepTimeout) -- or a fresh or build clone and its
//     sparse-checkout step (RepoCloneTimeout each);
//   - 2 SHA probes: the post-clone fingerprint and the setup-rerun
//     ladder's diff (RepoSHADiscoveryTimeout);
//   - 4 hooks, the most one repo runs: repo_image with a moved workspace
//     runs sync.sh, setup.sh, then setup.sh again after
//     SetupRerunRetryBackoff, then start.sh (HookTimeout each);
//   - a build boot's 2 cleanup steps (GitSyncStepTimeout), added on top
//     although a build boot runs one hook, not four.
//
// The local steps with no timeout of their own (purging the credential
// cache, writing AGENTS.md, reading the image manifest) take a small
// fraction of MinTimeoutMargin.
func (t Timeouts) PreEvidenceAgentBootCeiling() time.Duration {
	step := func(timeout time.Duration) time.Duration { return timeout + t.ProcessStopGracePeriod }
	syncPrepare := 3*step(t.GitFetchStepTimeout) + 10*step(t.GitSyncStepTimeout)
	clonePrepare := 2 * step(t.RepoCloneTimeout)
	shaProbes := 2 * step(t.RepoSHADiscoveryTimeout)
	hooks := 4*step(t.HookTimeout) + t.SetupRerunRetryBackoff
	buildCleanup := 2 * step(t.GitSyncStepTimeout)
	return max(syncPrepare, clonePrepare) + shaProbes + hooks + buildCleanup
}

// ReviewCheckoutNetworkGitSteps, ReviewCheckoutLocalGitSteps and
// ReviewCheckoutStoreBuildSteps bound one review checkout in the sandbox
// agent (technical plan §21.1): the git processes
// gitclone.CheckoutPullRef spawns, two network steps -- the fetch into
// sandbox-agent's private store and its publish into the worktree -- each
// bounded by GitFetchStepTimeout, at most this many local steps, each
// bounded by GitSyncStepTimeout, and, for a repo whose boot left no
// private store, its build, every process of it under one
// GitFetchStepTimeout -- gitclone's PullCheckoutNetworkGitSpawns,
// PullCheckoutMaxLocalGitSpawns and PullCheckoutStoreBuildSteps, which
// platform cannot import (gitclone imports platform).
// TestReviewCheckoutAttemptCeiling_CountsEveryStep fails when they drift
// apart.
const (
	ReviewCheckoutNetworkGitSteps = 2
	ReviewCheckoutLocalGitSteps   = 12
	ReviewCheckoutStoreBuildSteps = 1
)

// ReviewCheckoutAttemptCeiling is the longest one review checkout can run
// in the sandbox agent (technical plan §21.1), every git step at its own
// timeout plus ProcessStopGracePeriod -- the most a step takes before it
// is killed: ReviewCheckoutNetworkGitSteps network steps and
// ReviewCheckoutStoreBuildSteps store builds at GitFetchStepTimeout, and
// ReviewCheckoutLocalGitSteps local steps at GitSyncStepTimeout. The
// agent's other work -- writing the reply -- spawns no git and takes a
// small fraction of MinTimeoutMargin. 13m00s with these defaults.
// ReviewCheckoutTimeout must outlast it.
func (t Timeouts) ReviewCheckoutAttemptCeiling() time.Duration {
	step := func(timeout time.Duration) time.Duration { return timeout + t.ProcessStopGracePeriod }
	return (ReviewCheckoutNetworkGitSteps+ReviewCheckoutStoreBuildSteps)*step(t.GitFetchStepTimeout) + ReviewCheckoutLocalGitSteps*step(t.GitSyncStepTimeout)
}

// ReviewCheckoutFailedRetireBackoff is how long after a gen's first failed
// checkout reply for a review turn the send whose failed reply retires
// that gen is made (technical plan §21.1): the waits after each of the
// first ReviewCheckoutFailuresBeforeRetire-1 failed replies, each
// ReviewCheckoutRefetchInterval doubled once per failed reply before it.
// The waits count failures, not sends, so the lag re-fetches, busy
// answers and reconnects that came before the first failure add nothing
// to them. 30s with these defaults. ReviewCheckoutTimeout must outlast
// ReviewCheckoutRefLagWindow plus it, so a gen whose worktree fails every
// checkout once the ref has caught up is retired before its turn's
// bound; one whose failures start later still is retired at the bound.
// Saturates rather than overflows for a count so large no bound could
// hold it; an interval that is not positive, which Validate refuses on
// its own, waits nothing.
func (t Timeouts) ReviewCheckoutFailedRetireBackoff() time.Duration {
	var total time.Duration
	wait := t.ReviewCheckoutRefetchInterval
	for i := 1; i < t.ReviewCheckoutFailuresBeforeRetire; i++ {
		if wait <= 0 {
			return total
		}
		if total > maxDuration-wait {
			return maxDuration
		}
		total += wait
		if wait > maxDuration/2 {
			wait = maxDuration
		} else {
			wait *= 2
		}
	}
	return total
}

// maxDuration is the longest time.Duration.
const maxDuration = time.Duration(1<<63 - 1)

// SandboxLifetimeFor is the lifetime the control plane assumes its
// provider gives a sandbox of kind (technical plan §35.2): the one read of
// SandboxLifetime and ReviewSandboxLifetime (both fields' doc comment). A
// kind this binary does not name gets the shorter of the two, so an
// unknown kind's deadline is never later than a known one's.
func (t Timeouts) SandboxLifetimeFor(kind sandbox.LifetimeKind) time.Duration {
	switch kind {
	case sandbox.LifetimeKindReview:
		return t.ReviewSandboxLifetime
	case sandbox.LifetimeKindDefault:
		return t.SandboxLifetime
	default:
		return min(t.SandboxLifetime, t.ReviewSandboxLifetime)
	}
}

// ActorLockServerReapTime is about how long the server keeps a session
// actor lock backend whose client vanished without a word, counted from
// the last byte it received: ActorLockServerKeepaliveIdle plus
// ActorLockServerKeepaliveInterval times ActorLockServerKeepaliveCount
// (the three fields' own doc comment). The lock connection asks for it as
// its tcp_user_timeout too.
func (t Timeouts) ActorLockServerReapTime() time.Duration {
	return t.ActorLockServerKeepaliveIdle + t.ActorLockServerKeepaliveInterval*time.Duration(t.ActorLockServerKeepaliveCount)
}

// turnStuckRedeliveries and timerPumpBehindTicks are how many of the timer
// pump's own steps an alert waits past: chosen, long enough for a restart, a
// lost lock connection or a full batch to pass, short enough that a person
// learns of the rest within minutes.
const (
	turnStuckRedeliveries = 10
	timerPumpBehindTicks  = 12
)

// TurnProcessingStuckAfter is the age past which a processing turn is stuck
// (TurnProcessingStuck, technical plan §51.5): TurnDeadline, at which its
// turn_deadline timer ends it, plus ten times TimerClaimDuration, after
// which the pump delivers a timer again whose delivery failed.
func (t Timeouts) TurnProcessingStuckAfter() time.Duration {
	return t.TurnDeadline + turnStuckRedeliveries*t.TimerClaimDuration
}

// TimerPumpBehindAfter is how long the oldest due timer may stay unclaimed
// before the pump is behind (TimerPumpBehind, technical plan §51.5): twelve
// times TimerPumpInterval, within one of which a due timer is claimed.
func (t Timeouts) TimerPumpBehindAfter() time.Duration {
	return timerPumpBehindTicks * t.TimerPumpInterval
}

// NoProgressBudget is the no-progress budget NoProgressActiveTime,
// NoProgressMaxTurns and NoProgressSpendCents set, as the session guard
// compares it (technical plan §40.3's amendment): the spend converted from
// cents to micro-dollars, exactly. internal/app/turnguard's New reads it
// from DefaultTimeouts, and a deployment's Timeouts through
// Guard.WithNoProgressBudget.
func (t Timeouts) NoProgressBudget() sessionguard.NoProgressBudget {
	return sessionguard.NoProgressBudget{
		ActiveTime: t.NoProgressActiveTime,
		Turns:      int64(t.NoProgressMaxTurns),
		Spend:      sessionguard.MicroUSD(int64(t.NoProgressSpendCents) * microUSDPerCent),
	}
}

// microUSDPerCent is how many micro-dollars one US cent is.
const microUSDPerCent = 10_000

// SlackInteractivityDecisionTimeout is the decision's share of
// SlackInteractivityAckTimeout for a click on a plan's Approve or Reject
// button: the identity resolution, the authorization check and DecidePlan
// together, the window less the SlackInteractivityReplyTimeout kept for the
// reply (both fields' own doc comments).
func (t Timeouts) SlackInteractivityDecisionTimeout() time.Duration {
	return t.SlackInteractivityAckTimeout - t.SlackInteractivityReplyTimeout
}

// DefaultTimeouts returns the shipped defaults for every field, each
// justified above on the struct field and (briefly) inline here.
func DefaultTimeouts() Timeouts {
	// U1 audit fix: AutomationDispatchTotalBudget (below) is DERIVED from
	// these three retry parameters via RetryWorstCaseSleep, rather than a
	// separate literal picked independently of them -- computed once, here,
	// so the retry fields and the budget that must contain their own worst
	// case can never silently drift apart into two independent numbers.
	// See AutomationDispatchTotalBudget's own doc comment (the struct
	// field, above) for the full "why".
	automationDispatchMaxAttempts := 3                         // D6 audit fix; not specified, chosen -- see field doc comment
	automationDispatchRetryBaseDelay := 250 * time.Millisecond // D6 audit fix; not specified, chosen
	automationDispatchRetryMaxDelay := 1 * time.Second         // D6 audit fix; not specified, chosen

	// §35.2: each kind's sandbox lifetime is the provider's cap until a
	// provider is told a lifetime of its own -- assigned from one value so
	// the two cannot drift apart. See SandboxLifetime's doc comment.
	providerHardCap := 2 * time.Hour // §5.4, explicit

	return Timeouts{
		ProviderHardCap:           providerHardCap,
		SandboxLifetime:           providerHardCap,   // §35.2; not specified, chosen -- see field doc comment
		ReviewSandboxLifetime:     providerHardCap,   // §35.2; not specified, chosen -- see field doc comment
		RotationRunwayFloor:       13 * time.Minute,  // §35.3; not specified, derived -- see field doc comment
		RotationSnapshotWait:      2 * time.Minute,   // §35.3; not specified, derived -- see field doc comment
		SnapshotReportWait:        2 * time.Minute,   // §35.3; not specified, derived -- see field doc comment
		SupervisorTurnCap:         90 * time.Minute,  // not specified; chosen with margin below ProviderHardCap
		TurnDeadline:              60 * time.Minute,  // not specified; chosen with margin below SupervisorTurnCap
		StopGrace:                 30 * time.Second,  // not specified; chosen (§3.3's stop)
		PromptResendWindow:        10 * time.Minute,  // not specified; chosen (§3.3's prompt receipts)
		PromptResendMaxPerTurn:    3,                 // not specified; chosen (§3.3's prompt receipts)
		ReenqueueBudgetFloor:      11 * time.Minute,  // §3.3, §35.4; not specified, derived -- see field doc comment
		StopDescendantWalkTimeout: 8 * time.Second,   // not specified; chosen (§3.3's stop)
		SSEInactivityTimeout:      120 * time.Second, // §7, explicit
		ProviderHTTPClientTimeout: 5 * time.Minute,   // not specified; must clear ProviderWorstColdStart (§4.1) with margin
		ProviderWorstColdStart:    220 * time.Second, // §4.1, "220s+" floor
		FirstConnectBudget:        240 * time.Second, // §3.2, explicit
		ImagePullBootP99:          90 * time.Second,  // not specified; chosen with margin below FirstConnectBudget

		HMACWindow:          5 * time.Minute,  // §5.2, explicit
		ShutdownGracePeriod: 10 * time.Second, // not specified; invented
		HealthCheckTimeout:  2 * time.Second,  // not specified; invented
		StallReadTimeout:    5 * time.Second,  // §51.5; not specified, chosen

		PostgresVersionCheckTimeout: 15 * time.Second, // not specified; chosen -- a slow first dial, well inside the liveness probe

		SteadyHeartbeatBudget:      90 * time.Second,  // §3.2, explicit
		TerminalGracePeriod:        60 * time.Second,  // §3.2, explicit
		CircuitBreakerWindow:       5 * time.Minute,   // §3.2, explicit
		SpawnCooldown:              30 * time.Second,  // not specified; chosen
		SpawnReadyWait:             60 * time.Second,  // not specified; chosen
		SpawnStuckTimeout:          120 * time.Second, // not specified; chosen
		InactivityTimeout:          10 * time.Minute,  // not specified; chosen
		InactivityExtension:        5 * time.Minute,   // not specified; chosen
		InactivityMinCheckInterval: 30 * time.Second,  // not specified; chosen

		ActorIdleTTL:       30 * time.Minute, // §2, explicit
		TimerPumpInterval:  5 * time.Second,  // not specified; chosen
		TimerClaimDuration: 30 * time.Second, // not specified; chosen

		RollingDeployCeiling:    30 * time.Minute, // not specified; an operational assumption, see field doc comment
		UnknownTimerGrace:       1 * time.Hour,    // not specified; chosen, twice RollingDeployCeiling
		UnknownTimerBackoff:     10 * time.Minute, // not specified; chosen, well above TimerClaimDuration
		UnknownTimerDeleteAfter: 24 * time.Hour,   // not specified; chosen

		DispatchRetryBackoff:    1 * time.Minute, // not specified; chosen, above TimerClaimDuration
		DispatchRetryBackoffMax: 1 * time.Hour,   // not specified; chosen, above ActorIdleTTL

		ActorHydrateTimeout:       2 * time.Second,  // not specified; chosen
		ActorLockStatementTimeout: 1 * time.Second,  // not specified; chosen
		ActorLockProbeInterval:    10 * time.Second, // not specified; chosen

		ActorLockConnectAttemptTimeout: 5 * time.Second, // not specified; chosen -- half the probe interval
		ActorLockOrphanTerminateWait:   1 * time.Second, // not specified; chosen -- half the hydration bound

		ActorLockServerKeepaliveIdle:     10 * time.Second, // not specified; chosen
		ActorLockServerKeepaliveInterval: 5 * time.Second,  // not specified; chosen
		ActorLockServerKeepaliveCount:    3,                // not specified; chosen -- a reap time of 25 s, under TimerClaimDuration

		HookTimeout:               10 * time.Minute,      // not specified; chosen generously (setup.sh may install deps)
		ProcessStopGracePeriod:    10 * time.Second,      // not specified; chosen
		ProcessOutputWaitDelay:    2 * time.Second,       // not specified; chosen, see the field's doc comment
		ProcessGroupPollInterval:  10 * time.Millisecond, // not specified; chosen
		SupervisorShutdownTimeout: 30 * time.Second,      // not specified; chosen
		RepoSHADiscoveryTimeout:   5 * time.Second,       // not specified; chosen

		ServiceReadinessTimeout:      30 * time.Second,       // not specified; chosen
		ServiceReadinessPollInterval: 250 * time.Millisecond, // not specified; chosen

		RepoCloneTimeout:       5 * time.Minute,  // not specified; chosen generously (large repos)
		CredentialFetchTimeout: 10 * time.Second, // not specified; chosen (lightweight mint call)
		CredentialExpiryBuffer: 5 * time.Minute,  // §5.2, explicit

		ProviderCredentialFetchTimeout: 10 * time.Second, // not specified; chosen, matching CredentialFetchTimeout's own reasoning

		ProviderCredentialFetchMaxAttempts:    3,                      // §52.4; mirrors SandboxSecretFetchMaxAttempts
		ProviderCredentialFetchRetryBaseDelay: 500 * time.Millisecond, // §52.4; mirrors SandboxSecretFetchRetryBaseDelay
		ProviderCredentialFetchRetryMaxDelay:  2 * time.Second,        // §52.4; mirrors SandboxSecretFetchRetryMaxDelay

		SandboxWSHeartbeatInterval:   30 * time.Second, // §6.1, explicit
		SandboxWSDialTimeout:         15 * time.Second, // not specified; chosen
		SandboxWSReconnectMinBackoff: 1 * time.Second,  // not specified; chosen
		SandboxWSReconnectMaxBackoff: 30 * time.Second, // not specified; chosen

		OpenCodeReadinessTimeout:      30 * time.Second,       // not specified; chosen (OpenCode startup may init providers/plugins)
		OpenCodeReadinessPollInterval: 250 * time.Millisecond, // not specified; chosen, matches ServiceReadinessPollInterval

		PiVersionCheckTimeout:  10 * time.Second,      // not specified; chosen
		PiReadinessTimeout:     30 * time.Second,      // not specified; chosen, matches OpenCodeReadinessTimeout
		PiRPCCommandTimeout:    15 * time.Second,      // not specified; chosen
		PiStopGrace:            10 * time.Second,      // not specified; chosen
		PiLeftoverSweepTimeout: 5 * time.Second,       // not specified; chosen, see field doc comment
		PiReaperExitTimeout:    20 * time.Second,      // not specified; chosen, strictly above PiStopGrace + PiLeftoverSweepTimeout
		PiSweepPause:           10 * time.Millisecond, // not specified; chosen, strictly below PiLeftoverSweepTimeout
		PiZombieReapInterval:   time.Second,           // not specified; chosen, strictly below PiReaperExitTimeout
		PiSubAgentDrainTimeout: 30 * time.Second,      // not specified; chosen, strictly above PiReaperExitTimeout, at most StopGrace

		SandboxEventAckTimeout: 5 * time.Second, // not specified; chosen

		ClientSubscribeTimeout: 30 * time.Second, // §6.2, explicit
		WSTokenTTL:             2 * time.Minute,  // §6.2 (amended): only has to reach its subscribe frame

		OAuthStateTTL:  10 * time.Minute,    // not specified; chosen
		UserSessionTTL: 30 * 24 * time.Hour, // not specified; chosen ("stay signed in" duration)

		SandboxCommandSendTimeout: 10 * time.Second, // not specified; chosen
		ScmCredentialTTL:          15 * time.Minute, // not specified; chosen (comfortably exceeds a single push + the 5-min sandbox-side cache buffer)
		PRCreateTimeout:           30 * time.Second, // not specified; chosen (generous for a single GitHub REST API POST)

		GitPushProxyTimeout:          5*time.Minute + 30*time.Second, // §30.4; not specified, chosen -- RepoCloneTimeout plus MinTimeoutMargin, see field doc comment
		GitPushCommandSectionTimeout: 30 * time.Second,               // §30.4; not specified, chosen -- a push's command section, see field doc comment

		OpenCodeSSEReconnectInterval: 2 * time.Second,  // not specified; chosen, deliberately short relative to SSEInactivityTimeout
		OpenCodeRequestTimeout:       30 * time.Second, // not specified; chosen, bounds every doJSON call except the persistent SSE connection

		OpenCodeSummarizeTimeout: 120 * time.Second, // not specified; chosen generously (§7.2, a single non-streaming summarization call)

		OpenCodeTransientRetryBackoff: 2 * time.Second, // not specified; chosen, short pause before retrying a transient (isRetryable) provider blip

		SetupRerunRetryBackoff: 2 * time.Second, // not specified; chosen, short pause before the ONE setup.sh rerun retry (§19.6) -- same value as the OpenCode pause today, deliberately a separate field (see its doc comment)

		ClientWSPingInterval:          30 * time.Second,       // not specified; chosen, matches SandboxWSHeartbeatInterval's own 30s cadence (§6.1)
		ClientWSAccessRecheckInterval: 60 * time.Second,       // not specified; chosen: how long an open socket may outlive its subscriber's read access
		ClientFetchHistoryMinInterval: 250 * time.Millisecond, // not specified; chosen, generous for real pagination while blocking a tight-loop hammer

		ExpiredCredentialCleanupInterval: time.Hour, // not specified; chosen, bounds only table size: an expired ws_tokens/user_sessions row is refused at verify time anyway

		SnapshotMintTimeout: 60 * time.Second, // not specified; chosen (a real provider TakeSnapshot round trip, more generous than CredentialFetchTimeout)

		ReconcilerInterval: 60 * time.Second, // §5.3, explicit ("60s loop")

		ReconcilerOrphanConfirmationPeriod: 30 * time.Second, // not specified; chosen, comfortably above the realistic sub-second spawn-commit race window; exactly MinTimeoutMargin below ReconcilerInterval (the minimum Validate allows, zero slack beyond it) so the two-tick guarantee holds under the shipped default

		RepoSHAResolutionTimeout: 10 * time.Second, // not specified; chosen, matches CredentialFetchTimeout's own "lightweight call" reasoning

		ImageBuildPumpInterval: 60 * time.Second, // not specified; chosen, matches ReconcilerInterval's own cadence
		ImageBuildBackoffBase:  1 * time.Minute,  // not specified; chosen -- see EvaluateBackoff's own doc comment for the schedule this produces
		ImageBuildBackoffMax:   30 * time.Minute, // not specified; chosen -- the eventual steady-state ceiling, never the first-failure delay (§3.5)

		ContractsFingerprintResolutionTimeout: 10 * time.Second, // not specified; chosen, matches RepoSHAResolutionTimeout's own "lightweight call" reasoning

		GitSyncStepTimeout: 30 * time.Second, // not specified; chosen, generous for a local-only stash/checkout/pop step without stalling boot

		WebhookTimestampFreshnessWindow: 5 * time.Minute, // not specified; chosen, matches Slack's own commonly recommended replay window
		WebhookClaimReleaseTimeout:      5 * time.Second, // not specified; chosen, see its doc comment

		LinearWebhookTimestampWindow:  60 * time.Second, // Linear's own docs, explicit ("within a minute")
		LinearOutboundActivityTimeout: 3 * time.Second,  // not specified; chosen, comfortably below Linear's own 5s webhook-response requirement

		LinearSetSessionIDTimeout:        2 * time.Second,        // not specified; chosen, generous for a single-row Postgres UPDATE
		LinearSetSessionIDMaxAttempts:    3,                      // not specified; chosen -- originally matched IdentityEmailFetchMaxAttempts, which the HIGH audit fix (see that field's own doc comment) later lowered to 2; kept at 3 here since setSessionIDWithRetry's own retry is over a cheap, always-safe-to-retry LOCAL Postgres UPDATE (see LinearSetSessionIDTimeout's own doc comment), never the retried-outbound-call budget that fix was retuning
		LinearSetSessionIDRetryBaseDelay: 100 * time.Millisecond, // not specified; chosen, keeps the synchronous ingress path fast
		LinearSetSessionIDRetryMaxDelay:  500 * time.Millisecond, // not specified; chosen

		SlackAckTimeout: 10 * time.Second, // not specified; chosen, generous for a single Slack chat.postMessage POST, mirrors PRCreateTimeout's own reasoning

		SlackInteractivityAckTimeout:   2500 * time.Millisecond, // not specified; chosen, a SEPARATE and much tighter budget than SlackAckTimeout -- see field doc comment for why (Slack's real interactivity ack window is a hard ~3s, covering the whole decide+reply sequence, not just SlackAckTimeout's single POST)
		SlackInteractivityReplyTimeout: 800 * time.Millisecond,  // not specified; chosen, one attempt at a single Slack Web API POST (SlackInteractivityIdentityFetchTimeout's figure), leaving the decision 1700ms of the window -- see field doc comment

		OutboxPumpInterval:    5 * time.Second,  // not specified; chosen, near-real-time delivery, matches TimerPumpInterval's own reasoning
		OutboxBackoffBase:     30 * time.Second, // not specified; chosen -- see domain/outbox.EvaluateBackoff's own doc comment for the schedule this produces
		OutboxBackoffMax:      5 * time.Minute,  // not specified; chosen, shorter than ImageBuildBackoffMax since a live notification is being waited on
		OutboxDeliveryTimeout: 15 * time.Second, // not specified; chosen, generous for a single outbound notifier POST
		OutboxClaimDuration:   45 * time.Second, // not specified; chosen -- exactly MinTimeoutMargin above OutboxDeliveryTimeout (audit fix H6, see field doc comment)

		OutboxShutdownRecordTimeout:       3 * time.Second,  // §5.1; not specified, chosen -- below ShutdownGracePeriod, see field doc comment
		OutboxInterruptedSettleDelay:      45 * time.Second, // §5.1; not specified, chosen -- exactly OutboxClaimDuration, see field doc comment
		OutboxMaxConsecutiveInterruptions: 3,                // §5.1; not specified, chosen -- see field doc comment

		IntentClassifierLLMTimeout: 10 * time.Second, // not specified; chosen, matches RepoSHAResolutionTimeout's own "lightweight call" reasoning

		IdentityEmailFetchTimeout:              800 * time.Millisecond, // audit fix HIGH -- was 300ms (itself audit fix L5's shrink from 10s); see field doc comment for why 300ms was unrealistically tight and why 800ms (reusing SlackInteractivityIdentityFetchTimeout's own precedent) is the realistic figure
		IdentityEmailFetchMaxAttempts:          2,                      // audit fix HIGH -- was 3; see field doc comment for why the attempt count, not the per-attempt timeout, absorbed the budget cut this time
		IdentityEmailFetchRetryBaseDelay:       100 * time.Millisecond, // audit fix L5 -- was 200ms; see IdentityEmailFetchRetryMaxDelay's own doc comment
		IdentityEmailFetchRetryMaxDelay:        150 * time.Millisecond, // audit fix L5 -- was 1s; see field doc comment for the full worst-case timing budget
		SlackInteractivityIdentityFetchTimeout: 800 * time.Millisecond, // not specified; chosen, inside the decision's share SlackInteractivityDecisionTimeout() (Validate) with margin for the authorization check and DecidePlan
		SlackInstallationTeamLookupTimeout:     10 * time.Second,       // §13.2, not specified; chosen, SlackAckTimeout's figure for one Slack Web API call, longer than either per-attempt fetch budget (Validate) -- see field doc comment
		IdentityLinkPromptTTL:                  24 * time.Hour,         // not specified beyond "short-lived"; chosen
		IdentityEmailEvidenceMaxAge:            45 * 24 * time.Hour,    // §13.2, not specified; chosen, one UserSessionTTL plus 15 days (Validate) -- see field doc comment

		GitHubGetPRTimeout: 10 * time.Second, // not specified (fix postdates the plan); chosen, generous for a single GitHub REST GET, mirrors PRCreateTimeout/SlackAckTimeout's own reasoning

		GitHubResolveBaseBranchSHATimeout: 10 * time.Second, // finding F1 (§21.1's amendment), not specified; chosen, matches GitHubGetPRTimeout/RepoSHAResolutionTimeout's own "lightweight GET" reasoning

		GitFetchStepTimeout: 90 * time.Second, // §19.3, explicit ("propose 90s, distinct from the existing local-only 30s GitSyncStepTimeout")

		ImageRefreshCheckInterval: 10 * time.Minute, // §19.2, explicit ("propose 10 min")

		RepoAccessCheckTimeout:          10 * time.Second, // not specified; chosen, matches RepoSHAResolutionTimeout/ContractsFingerprintResolutionTimeout's own "lightweight call" reasoning
		RepoAccessCacheTTL:              10 * time.Minute, // not specified; chosen, matches ImageRefreshCheckInterval's own "acceptable staleness" reasoning
		SessionCreateRepoAccessDeadline: 45 * time.Second, // not specified; chosen, 5s above Validate's floor of RepoAccessCheckTimeout plus MinTimeoutMargin (40s), see the field's doc comment
		RepoAccessCheckBreakerWindow:    2 * time.Minute,  // not specified (fix postdates the plan); chosen, short enough to retry a resolved outage promptly
		ImageRefreshClaimStaleAfter:     30 * time.Minute, // audit-remediation batch B2; not specified, chosen -- matches ImageBuildBackoffMax's own exact value/reasoning (see field doc comment)

		OTelShutdownTimeout: 10 * time.Second, // audit-remediation batch B7; not specified, chosen -- matches ShutdownGracePeriod/ProcessStopGracePeriod's own precedent

		GitHubActorNoticeTTL: 24 * time.Hour, // batch fix/deny-unlinked-github-actors; not specified, chosen -- see field doc comment for why this is a DISTINCT constant from IdentityLinkPromptTTL despite sharing its value

		GitHubConventionsTimeout: 3 * time.Second, // §26.4, not specified; chosen, see its doc comment

		GitHubPRDiffTimeout: 20 * time.Second, // not specified (this value postdates the plan); chosen, double GitHubGetPRTimeout's own 10s -- generous for a real, possibly-large diff transfer

		GitHubListMergedBetweenTimeout: 2 * time.Minute, // not specified (this value postdates the plan); chosen, generous for the whole bounded call sequence a real release cut makes -- see field doc comment

		ReleaseManifestCheckPumpInterval: 10 * time.Second, // blocking-finding fix #1; not specified, chosen -- see field doc comment
		ReleaseManifestCheckTimeout:      3 * time.Minute,  // blocking-finding fix #1; not specified, chosen -- GitHubListMergedBetweenTimeout (2min) plus a full extra minute of margin, see field doc comment

		AutomationEnginePumpInterval:         60 * time.Second, // §3.5; not specified, chosen, matches ReconcilerInterval's own cadence
		AutomationSweepInterval:              60 * time.Second, // §3.5; not specified, chosen, matches AutomationEnginePumpInterval's own cadence
		AutomationRunStartingOrphanThreshold: 5 * time.Minute,  // §3.5, explicit ("orphaned starting runs >5 min")
		AutomationRunRunningOrphanThreshold:  90 * time.Minute, // §3.5, explicit ("running >90 min")
		AutomationCronGranularity:            1 * time.Minute,  // §8.4; structural, not tunable -- see field doc comment
		AutomationCronCatchUpWindow:          10 * time.Minute, // §8.4 fix (missed cron evaluations); not specified, chosen -- see field doc comment

		AutomationDispatchMaxAttempts:    automationDispatchMaxAttempts,
		AutomationDispatchRetryBaseDelay: automationDispatchRetryBaseDelay,
		AutomationDispatchRetryMaxDelay:  automationDispatchRetryMaxDelay,

		// U1 audit fix (confirmed HIGH finding: "the total budget is
		// smaller than the retry chain it contains"): list call (1) plus 3
		// reference matching automations, each fully retried (throttle +
		// create = 2 calls each) -- 7 single-call worst cases total. See
		// this field's own doc comment (the struct field, above) for the
		// full "why", including why only the FIRST matching automation's
		// own full retry chain is an enforced Validate() floor, and what a
		// 4th+ matching automation gets when this default is exceeded.
		AutomationDispatchTotalBudget: RetryWorstCaseSleep(automationDispatchMaxAttempts, automationDispatchRetryBaseDelay, automationDispatchRetryMaxDelay) * 7,

		AutomationDispatchThrottleWindow: 5 * time.Minute, // D8 audit fix; mirrors CircuitBreakerWindow's own identical value -- U2 audit fix: now Validate()-required to be > 0, see that field's own doc comment

		AddedModelProbePumpInterval:        30 * time.Second,       // §45.3; chosen: a probe starts within half a minute of its write
		AddedModelProbeDeadline:            90 * time.Minute,       // §45.3; chosen above FirstConnectBudget + TurnDeadline (64m) with margin -- see field doc comment
		AddedModelProbeInconclusiveBackoff: 10 * time.Minute,       // §45.3; chosen
		AddedModelProbeMaxInconclusive:     3,                      // §45.3; chosen
		ModelRouterRatingTimeout:           10 * time.Second,       // §50.4; chosen, as IntentClassifierLLMTimeout
		ModelRouterRatingGrace:             600 * time.Millisecond, // §50.4; the owner's design's figure
		ModelRouterReadoutWindow:           30 * 24 * time.Hour,    // §50.6; not specified, mirrors PlatformAnalyticsWindow's own "a month, bounded" reasoning

		EvalLiveRunDeadline: 320 * time.Minute, // §21.5; chosen: five TurnDeadlines and a margin, under the live workflow's job timeout -- see field doc comment
		EvalLiveStopDrain:   30 * time.Second,  // §21.5; chosen: the bound the adapter gives one request, the abort's included -- see field doc comment

		RWXCLIExecTimeout:           2 * time.Minute,  // §4.1.1; not specified (RWX publishes no p99), chosen generously -- see field doc comment
		RWXSandboxInactivityTimeout: 45 * time.Minute, // §4.1.1; not specified, chosen with margin above ActorIdleTTL (30min) -- see field doc comment

		UploadPresignPutTTL:            15 * time.Minute, // §28.4, explicit ("propose 15 min")
		UploadPresignGetTTL:            5 * time.Minute,  // §28.5, explicit ("propose 5 min")
		UploadPendingSweepAfter:        24 * time.Hour,   // §28.4, explicit ("propose 24 h")
		UploadAbandonmentSweepInterval: 15 * time.Minute, // §28.4, explicit ("propose 15 min")
		ObjectStoreHTTPClientTimeout:   10 * time.Second, // §8.6; not specified, chosen, matches RepoSHAResolutionTimeout's own "lightweight call" reasoning

		ChatGPTOAuthRefreshMargin:       72 * time.Hour,   // §29.5, explicit ("propose 72h")
		ChatGPTOAuthRefreshPumpInterval: 6 * time.Hour,    // §29.5, explicit ("propose 6h")
		ChatGPTLinkAttemptTTL:           15 * time.Minute, // §8.8; not specified, chosen generously (human device-switch time)
		ChatGPTOAuthHTTPClientTimeout:   15 * time.Second, // §8.8; not specified, chosen generously (a real third-party OAuth endpoint over the public internet)

		GitHubListOpenPRsForUserTimeout:      3 * time.Minute,     // §16; not specified, matches ReleaseManifestCheckTimeout's own figure for a comparable bounded-but-many-call operation
		GitHubResolveCodeOwnersTimeout:       30 * time.Second,    // §16; not specified, chosen generously (a handful of file/user/team fetches)
		GitHubGetOpenPRTimeout:               30 * time.Second,    // §21.2 stage 2, H3 (fifth adversarial-review round); not specified, matches GitHubResolveCodeOwnersTimeout's own figure for a comparable few-sequential-GET composite against one PR
		DecisionInboxResolveBranchSHATimeout: 10 * time.Second,    // D2, second adversarial-review round; not specified, matches GitHubResolveBaseBranchSHATimeout/GitHubGetPRTimeout's own "lightweight GET" reasoning
		DecisionInboxIsAncestorTimeout:       10 * time.Second,    // D3, second adversarial-review round; not specified, matches this file's own "lightweight GitHub REST GET" precedent
		DecisionInboxRequiredChecksTimeout:   20 * time.Second,    // §21.2's required-checks amendment; not specified, two sequential lightweight GETs (the branch object, then the base's rulesets)
		DecisionInboxResolveAppIDTimeout:     10 * time.Second,    // §21.2's required-checks amendment; not specified, one lightweight GET (GET /apps/{app_slug})
		GitHubAppIDCacheTTL:                  10 * time.Minute,    // §21.2's required-checks amendment; not specified, bounds how long a moved App slug keeps its old id
		GitHubMergePRTimeout:                 15 * time.Second,    // §16; not specified, half again GitHubGetPRTimeout's baseline (interactive, human-facing write)
		DecisionInboxSCMCacheTTL:             2 * time.Minute,     // §16.2's own worked example ("as of 2 min ago")
		DecisionInboxStaleAfter:              48 * time.Hour,      // §16.1, explicit ("stale items (>48h, configurable)")
		DecisionInboxLatencyWindow:           30 * 24 * time.Hour, // §16.2; not specified, chosen as a month of decision history -- long enough for a stable median, bounded per §21.1

		ReviewVerdictAnalyticsWindow:   30 * 24 * time.Hour, // §21.1, explicit ("bounded from day one ... default 30 days, mirroring the decision inbox's own DecisionInboxLatencyWindow, §16.2 -- never DecisionInboxStaleAfter's own much narrower 48h item-staleness flag, §16.1, a different concept entirely") -- mirrors DecisionInboxLatencyWindow's own identical "a month, bounded" reasoning
		AutoMergePumpInterval:          60 * time.Second,    // §21.2; not specified, mirrors AutomationEnginePumpInterval's own identical periodic-background-policy-engine reasoning
		AutoMergeCandidateLookback:     7 * 24 * time.Hour,  // §21.2; not specified, chosen generously -- every candidate is re-confirmed live regardless
		AutoMergeAuthBackoffBase:       2 * time.Minute,     // §17; not specified, chosen -- see domain/automerge.EvaluateBackoff's own doc comment for the schedule this produces
		AutoMergeAuthBackoffMax:        12 * time.Minute,    // §17; not specified, chosen -- strictly below the naturally-doubled 4th-failure delay so this ceiling actually binds, see field doc comment
		DigestPumpInterval:             5 * time.Minute,     // §21.3; not specified, chosen -- a digest fires at most once per channel per day, so coarse polling is ample
		DigestChannelDiscoveryLookback: 30 * 24 * time.Hour, // §21.3; not specified, mirrors ReviewVerdictAnalyticsWindow's own identical "a month, bounded" reasoning
		DigestContentWindow:            24 * time.Hour,      // §21.3, explicit ("a daily digest") -- one calendar day of rollup content, distinct from the channel-discovery lookback above

		FindingPositionResolveAllTimeout: 45 * time.Second, // §22 fix; not specified, chosen -- generous for several per-finding relocation calls (10s each) while bounding the worst case on a synchronous verdict-POST handler path

		ReviewRetriggerDebounce:     2 * time.Minute,  // §24.2; not specified, chosen -- long enough to collapse a short burst of fixup-commit pushes into one quiet window, short enough that a single push still reviews promptly
		ReviewRetriggerHoldBackstop: 10 * time.Minute, // §24.9; not specified, chosen -- every turn end wakes the debounce at once, so this only bounds a lost wake-up, see field doc comment

		AutonomyFreezeRecheckInterval: 60 * time.Second, // §40.2; not specified, chosen -- the unfreeze latency of a held re-review, a held outbox delivery and a held workflow advance, see field doc comment

		SessionGuardReplyTimeout: 10 * time.Second, // §40.1; not specified, chosen -- GitHubGetPRTimeout's figure for a single REST call, see field doc comment
		SessionGuardNoticeHold:   2 * time.Minute,  // §40.1; not specified, chosen -- above every refusal reply's own bound, see field doc comment

		NoProgressActiveTime: 4 * time.Hour, // §40.3's amendment; the owner's default, 2026-12-08
		NoProgressMaxTurns:   40,            // §40.3's amendment; the owner's default, 2026-12-08
		NoProgressSpendCents: 5000,          // §40.3's amendment; the owner's default, 2026-12-08 -- fifty dollars

		ReviewContextMoveMaxConsecutive: 3, // §24.9; not specified, chosen -- a count of automatic attempts in a row that met a moved context, see field doc comment

		ReviewCheckoutTimeout:              15 * time.Minute, // §21.1; not specified, chosen -- above ReviewCheckoutAttemptCeiling (13m00s) plus a re-fetch and the margin, see field doc comment
		ReviewCheckoutRefLagWindow:         1 * time.Minute,  // §21.1; not specified, chosen -- how long a ref may lag a push, see field doc comment
		ReviewCheckoutRefetchInterval:      10 * time.Second, // §21.1; not specified, chosen -- the spacing of a re-fetch, doubled for each failed send, see field doc comment
		ReviewCheckoutFailuresBeforeRetire: 3,                // §21.1; not specified, chosen -- a count of failed checkouts of one turn on one gen, see field doc comment
		RepoHooksReadyRecheckInterval:      10 * time.Second, // §6.4, §27.1; not specified, chosen -- the look-again of a turn waiting for its gen's first ready, see field doc comment

		ControlPlanePushReadyRecheckInterval: 10 * time.Second, // §30.4; not specified, chosen -- the look-again of a turn waiting for its gen's first ready, see field doc comment

		ReviewCostBudgetServerReadHeaderTimeout: 5 * time.Second, // §26.7/§26.9; not specified, chosen -- matches RepoSHADiscoveryTimeout/CredentialFetchTimeout's own "lightweight, purely local" precedent, see field doc comment

		SandboxSecretFetchTimeout:         10 * time.Second,       // §27.1; not specified, chosen, matches ProviderCredentialFetchTimeout's own reasoning
		SandboxSecretFetchMaxAttempts:     3,                      // adversarial-review MEDIUM fix (§27.1 "with bounded retry"); see field doc comment for the worst-case-budget arithmetic
		SandboxSecretFetchRetryBaseDelay:  500 * time.Millisecond, // adversarial-review MEDIUM fix; see field doc comment
		SandboxSecretFetchRetryMaxDelay:   2 * time.Second,        // adversarial-review MEDIUM fix; see field doc comment
		OpenCodeConfigFetchTimeout:        10 * time.Second,       // §27.2; not specified, chosen, matches ProviderCredentialFetchTimeout's own reasoning
		OpenCodeConfigFetchMaxAttempts:    3,                      // adversarial-review MEDIUM fix; mirrors SandboxSecretFetchMaxAttempts
		OpenCodeConfigFetchRetryBaseDelay: 500 * time.Millisecond, // adversarial-review MEDIUM fix; mirrors SandboxSecretFetchRetryBaseDelay
		OpenCodeConfigFetchRetryMaxDelay:  2 * time.Second,        // adversarial-review MEDIUM fix; mirrors SandboxSecretFetchRetryMaxDelay
		AgentConfigFetchTimeout:           10 * time.Second,       // §27.2; not specified, chosen as OpenCodeConfigFetchTimeout
		AgentConfigFetchMaxAttempts:       3,                      // §27.2; chosen as OpenCodeConfigFetchMaxAttempts
		AgentConfigFetchRetryBaseDelay:    500 * time.Millisecond, // §27.2; chosen as OpenCodeConfigFetchRetryBaseDelay
		AgentConfigFetchRetryMaxDelay:     2 * time.Second,        // §27.2; chosen as OpenCodeConfigFetchRetryMaxDelay

		AutomationEnvVarFetchTimeout:        10 * time.Second,       // §8 item 4; not specified, chosen, matches SandboxSecretFetchTimeout's own reasoning
		AutomationEnvVarFetchMaxAttempts:    3,                      // mirrors SandboxSecretFetchMaxAttempts
		AutomationEnvVarFetchRetryBaseDelay: 500 * time.Millisecond, // mirrors SandboxSecretFetchRetryBaseDelay
		AutomationEnvVarFetchRetryMaxDelay:  2 * time.Second,        // mirrors SandboxSecretFetchRetryMaxDelay

		CloudIdentityTokenLifetime:           10 * time.Minute, // §27.3, explicit ("exp ≈ 10 minutes")
		CloudIdentitySigningKeyOverlapWindow: 15 * time.Minute, // §27.3; not specified numerically beyond ">= max token lifetime", chosen with margin -- see field doc comment

		CloudIdentityConfigFetchTimeout:        10 * time.Second,       // §27.3/§27.4; not specified, chosen, matches every other boot-time delivery fetch's own reasoning
		CloudIdentityConfigFetchMaxAttempts:    3,                      // mirrors SandboxSecretFetchMaxAttempts
		CloudIdentityConfigFetchRetryBaseDelay: 500 * time.Millisecond, // mirrors SandboxSecretFetchRetryBaseDelay
		CloudIdentityConfigFetchRetryMaxDelay:  2 * time.Second,        // mirrors SandboxSecretFetchRetryMaxDelay
		CloudIdentityTokenMintTimeout:          10 * time.Second,       // §27.3; not specified, chosen -- see field doc comment
		CloudIdentityTokenMintMaxAttempts:      3,                      // mirrors CloudIdentityConfigFetchMaxAttempts
		CloudIdentityTokenMintRetryBaseDelay:   500 * time.Millisecond, // mirrors CloudIdentityConfigFetchRetryBaseDelay
		CloudIdentityTokenMintRetryMaxDelay:    2 * time.Second,        // mirrors CloudIdentityConfigFetchRetryMaxDelay

		DockerReadinessTimeout: 60 * time.Second, // §27.5; not specified, chosen generously -- see field doc comment

		SeedRunTimeout: 5 * time.Minute, // §10-P6/§13.4; not specified, chosen generously -- see field doc comment

		GitHubAppJWTTTL:            9 * time.Minute,
		GitHubAppJWTClockSkew:      60 * time.Second, // §30.4; not specified, chosen with margin under GitHub's own hard 10-minute App-JWT ceiling -- see field doc comment
		GitHubAppScopeCheckTimeout: 10 * time.Second, // §30.4; not specified, chosen, matches RepoSHAResolutionTimeout's own "lightweight call" reasoning
		GitHubAppMintTimeout:       8 * time.Second,  // §30.4; not specified, chosen strictly inside CredentialFetchTimeout -- see field doc comment

		LicenseNotBeforeSkew: 5 * time.Minute, // design note section 1.5, explicit ("default 5 minutes")

		KnowledgeRankerTimeout: 10 * time.Second, // design note section 2.2; not specified numerically, chosen -- see field doc comment

		PlatformAnalyticsWindow: 30 * 24 * time.Hour, // §12.2 item 6; not specified, mirrors ReviewVerdictAnalyticsWindow's own identical "a month, bounded" reasoning

		MCPAuthorizationRequestTTL:    10 * time.Minute,    // §43.16; mirrors OAuthStateTTL
		MCPAuthorizationCodeTTL:       60 * time.Second,    // §43.16; single-use, exchanged immediately
		MCPAccessTokenTTL:             time.Hour,           // §43.16; "short-lived access tokens"
		MCPRefreshTokenTTL:            30 * 24 * time.Hour, // §43.16; per rotation, capped by the chain and the grant
		MCPGrantMaxLifetime:           90 * 24 * time.Hour, // §43.16; absolute, re-consent after
		MCPGrantLastUsedWriteInterval: 5 * time.Minute,     // §43.16; write coalescing
		MCPDiscoveryCacheMaxAge:       5 * time.Minute,     // §43.14; discovery documents' Cache-Control max-age

		MCPClientMetadataFetchTimeout: 5 * time.Second,  // §43.15; one whole metadata document fetch
		MCPClientMetadataCacheTTL:     time.Hour,        // §43.15; fixed ceiling, Cache-Control only shortens it
		MCPDynamicClientUnusedTTL:     24 * time.Hour,   // §43.15; unused registered clients are swept after this
		MCPRegisterRateInterval:       12 * time.Minute, // §43.15; per-network refill of the registration bucket
		MCPRegisterRateBurst:          5,                // §43.15; per-network registration burst

		MCPTokenEndpointRateInterval:                2 * time.Second, // §43.14; per-network refill of the token endpoint's bucket
		MCPTokenEndpointRateBurst:                   10,              // §43.14; per-network token-endpoint burst
		MCPAuthorizeRateInterval:                    3 * time.Second, // §43.14; per-network refill of the authorization endpoint's bucket
		MCPAuthorizeRateBurst:                       10,              // §43.14; per-network authorization-endpoint burst
		MCPMaxPendingAuthorizationRequestsPerClient: 100,             // §43.14; pending authorization requests one client may have

		MCPCallRateInterval:          time.Second, // §43.6; per-grant refill of the /mcp call bucket
		MCPCallRateBurst:             30,          // §43.6; per-grant /mcp call burst
		MCPCreateSessionRateInterval: time.Minute, // §43.8; per-grant refill of narvi_create_session's bucket
		MCPCreateSessionRateBurst:    5,           // §43.8; per-grant session-start burst

		MCPStatusDelayStarting:      15 * time.Second,  // §43.20; queued behind a cold start
		MCPStatusDelayQueued:        5 * time.Second,   // §43.20; queued on a warm sandbox
		MCPStatusDelayRunning:       10 * time.Second,  // §43.20; a turn in flight
		MCPStatusDelayDelivering:    5 * time.Second,   // §43.20; a completed turn's push and pull request under way
		MCPStatusDelayScheduled:     15 * time.Second,  // §43.20; work that can create a turn armed server-side
		MCPStatusScheduledMargin:    5 * time.Second,   // §43.20; a handler's time to act once its work is due
		MCPStatusDelayAwaitingHuman: 60 * time.Second,  // §43.20; human latency
		MCPStatusDelaySettled:       300 * time.Second, // §43.20; finished or idle
		MCPStatusDelayFloor:         2 * time.Second,   // §43.20; least suggestion
		MCPStatusDelayCeiling:       300 * time.Second, // §43.20; most suggestion
		MCPStatusDeliveryWindow:     10 * time.Minute,  // §43.20; a push that never reports back stops holding the session unsettled

		MCPWaitMaxDuration:             25 * time.Second, // §43.20 (182b, D2); under the 30 s idle timeout of common proxies
		MCPWaitPollInterval:            time.Second,      // §43.20 (182b, D2); one Postgres read per second per wait
		MCPWaitMaxConcurrentPerKey:     2,                // §43.20 (182b, D4); waits one grant (or user) runs at once per replica
		MCPWaitMaxConcurrentPerUser:    4,                // §43.20 (182b, D4 strengthened); waits one user runs at once per replica, every grant and the browser together
		MCPWaitMaxConcurrentPerReplica: 32,               // §43.20 (182b, D4); waits one replica runs at once

		SessionResultLiveReadBudget: 20 * time.Second,  // §43.20 (182c); a result's live reads, all together, under MCPWaitMaxDuration
		SessionResultDelayUnsettled: 30 * time.Second,  // §43.20 (182c); the session, or a review it reports, can still change on its own
		SessionResultDelayLiveRead:  60 * time.Second,  // §43.20 (182c); settled, freshness read live on the shared bot token
		SessionResultDelaySettled:   300 * time.Second, // §43.20 (182c); nothing changes on its own, nothing read live
		SessionResultDelayFloor:     30 * time.Second,  // §43.20 (182c); least suggestion, above the live-read budget
		SessionResultDelayCeiling:   300 * time.Second, // §43.20 (182c); most suggestion

		BootEvidenceFallback: 60 * time.Minute, // §3.2; not specified, chosen -- PreEvidenceAgentBootCeiling (54m12s) rounded up, see field doc comment

		RequestStoreRetention:     14 * 24 * time.Hour, // §52.4; the owner's 14 days
		RequestStoreSweepInterval: time.Hour,           // §52.4; chosen
		RequestStoreCallTimeout:   2 * time.Second,     // §52.4; chosen, under half SandboxEventAckTimeout
		RequestSegmentSendBudget:  time.Second,         // §52.4; chosen
		PiSpoolRemovalTimeout:     2 * time.Second,     // §52.4; chosen

		ModelRelayCallTimeout:       15 * time.Minute, // §45.5; chosen
		ModelRelayIdleTimeout:       5 * time.Minute,  // §45.5; chosen
		ModelRelayPingInterval:      15 * time.Second, // §45.5; chosen
		ModelRelayPingTimeout:       15 * time.Second, // §45.5; chosen
		ModelRelayKeepAliveInterval: 15 * time.Second, // §45.5; chosen, under a common proxy's 60 s
		ModelRelaySettleTimeout:     5 * time.Second,  // §45.5; chosen
		ModelRelayDrainGrace:        3 * time.Second,  // §45.5; chosen, under ShutdownGracePeriod with the settle and the last writes
		ModelRelayBodyTimeout:       60 * time.Second, // §45.5; chosen
		ModelRelayWriteTimeout:      30 * time.Second, // §45.5; chosen
		ModelRelayCutWriteTimeout:   time.Second / 2,  // §45.5; chosen
	}
}

// TimeoutInvariantError reports one broken pairwise link in the timeout
// hierarchy: LesserValue is not at least RequiredMargin below GreaterValue.
type TimeoutInvariantError struct {
	// Chain names the pairwise relationship, e.g.
	// "ProviderHardCap > SupervisorTurnCap".
	Chain string

	LesserField  string
	LesserValue  time.Duration
	GreaterField string
	GreaterValue time.Duration

	RequiredMargin time.Duration
}

func (e *TimeoutInvariantError) Error() string {
	gap := e.GreaterValue - e.LesserValue
	return fmt.Sprintf(
		"timeout invariant violated (%s): %s=%s and %s=%s leave only %s of margin, need at least %s",
		e.Chain, e.LesserField, e.LesserValue, e.GreaterField, e.GreaterValue,
		gap, e.RequiredMargin,
	)
}

// Validate checks every pairwise link in both invariant chains and returns
// ALL violations found (via errors.Join), not just the first, so a single
// broken link never masks another. Returns nil when every link holds with
// at least MinTimeoutMargin of headroom.
func (t Timeouts) Validate() error {
	var errs []error

	check := func(chain, greaterField string, greater time.Duration, lesserField string, lesser time.Duration) {
		if greater < lesser+MinTimeoutMargin {
			errs = append(errs, &TimeoutInvariantError{
				Chain:          chain,
				LesserField:    lesserField,
				LesserValue:    lesser,
				GreaterField:   greaterField,
				GreaterValue:   greater,
				RequiredMargin: MinTimeoutMargin,
			})
		}
	}

	// Chain A: provider cap > supervisor > bridge (turn_deadline) > SSE.
	check("ProviderHardCap > SupervisorTurnCap",
		"ProviderHardCap", t.ProviderHardCap, "SupervisorTurnCap", t.SupervisorTurnCap)
	check("SupervisorTurnCap > TurnDeadline",
		"SupervisorTurnCap", t.SupervisorTurnCap, "TurnDeadline", t.TurnDeadline)
	check("TurnDeadline > SSEInactivityTimeout",
		"TurnDeadline", t.TurnDeadline, "SSEInactivityTimeout", t.SSEInactivityTimeout)

	// Chain B: two independent pairs (§4.1, §3.2).
	check("ProviderHTTPClientTimeout > ProviderWorstColdStart",
		"ProviderHTTPClientTimeout", t.ProviderHTTPClientTimeout, "ProviderWorstColdStart", t.ProviderWorstColdStart)
	// Deliberately the weaker of two possible statements -- "the overall
	// budget exceeds the boot-sub-phase's own estimate" -- not "the overall
	// budget exceeds cold-start-plus-boot summed" (which would require
	// FirstConnectBudget > ProviderWorstColdStart+ImagePullBootP99 instead).
	// See FirstConnectBudget's and ImagePullBootP99's own doc comments
	// above for why this codebase does not currently model those two as an
	// additive sum.
	check("FirstConnectBudget > ImagePullBootP99",
		"FirstConnectBudget", t.FirstConnectBudget, "ImagePullBootP99", t.ImagePullBootP99)

	// §3.2's boot-evidence fallback: longer than any boot an agent that
	// shows no evidence can still be running, and short enough to fire
	// within the sandbox's own lifetime. See BootEvidenceFallback's doc
	// comment.
	check("BootEvidenceFallback > PreEvidenceAgentBootCeiling",
		"BootEvidenceFallback", t.BootEvidenceFallback, "PreEvidenceAgentBootCeiling", t.PreEvidenceAgentBootCeiling())
	check("ProviderHardCap > FirstConnectBudget + BootEvidenceFallback",
		"ProviderHardCap", t.ProviderHardCap, "FirstConnectBudget+BootEvidenceFallback", t.FirstConnectBudget+t.BootEvidenceFallback)

	// §5.3 fix (reconciler orphan-GC debounce): ReconcilerOrphanConfirmationPeriod
	// must stay at least MinTimeoutMargin below ReconcilerInterval, or the
	// "reaped on the SECOND consecutive tick, never the first" guarantee
	// app/reconciler.Reconciler's own debounce promises silently degrades
	// to "third tick" (or later) instead -- see that field's own doc
	// comment for the full reasoning. The shipped defaults (60s/30s) sit
	// exactly at that minimum margin, not with extra slack beyond it.
	check("ReconcilerInterval > ReconcilerOrphanConfirmationPeriod",
		"ReconcilerInterval", t.ReconcilerInterval, "ReconcilerOrphanConfirmationPeriod", t.ReconcilerOrphanConfirmationPeriod)

	// Audit fix (H6, outbox claim-lease race): OutboxClaimDuration must
	// stay at least MinTimeoutMargin above OutboxDeliveryTimeout, or a
	// single real delivery attempt's own worst-case duration could outlive
	// the very claim-renewal window attempt() just refreshed to protect it
	// -- see OutboxClaimDuration's own doc comment for the full reasoning.
	check("OutboxClaimDuration > OutboxDeliveryTimeout",
		"OutboxClaimDuration", t.OutboxClaimDuration, "OutboxDeliveryTimeout", t.OutboxDeliveryTimeout)

	// Blocking-finding fix #1: ReleaseManifestCheckTimeout must stay at
	// least MinTimeoutMargin above GitHubListMergedBetweenTimeout, or
	// internal/app/releasereview.Worker's own outer context.WithTimeout(
	// ctx, ReleaseManifestCheckTimeout) call would silently cut short
	// Run's own INNER context.WithTimeout(ctx, GitHubListMergedBetweenTimeout)
	// call (context.WithTimeout always takes the EARLIER of its own
	// duration and whatever deadline the parent context already carries)
	// -- see ReleaseManifestCheckTimeout's own doc comment for the full
	// reasoning.
	check("ReleaseManifestCheckTimeout > GitHubListMergedBetweenTimeout",
		"ReleaseManifestCheckTimeout", t.ReleaseManifestCheckTimeout, "GitHubListMergedBetweenTimeout", t.GitHubListMergedBetweenTimeout)

	// §3.5 ("automations: engine", §3.5): AutomationSweepInterval must
	// stay at least MinTimeoutMargin below EACH of the two orphan
	// thresholds it polls for, or a run that just crosses one could sit
	// unswept for much longer than that threshold's own name implies --
	// mirrors ReconcilerInterval/ReconcilerOrphanConfirmationPeriod's own
	// identical pairwise reasoning, just stated as two links (one per
	// threshold) instead of one, since the two thresholds are
	// independently configurable.
	check("AutomationRunStartingOrphanThreshold > AutomationSweepInterval",
		"AutomationRunStartingOrphanThreshold", t.AutomationRunStartingOrphanThreshold, "AutomationSweepInterval", t.AutomationSweepInterval)
	check("AutomationRunRunningOrphanThreshold > AutomationSweepInterval",
		"AutomationRunRunningOrphanThreshold", t.AutomationRunRunningOrphanThreshold, "AutomationSweepInterval", t.AutomationSweepInterval)

	// §8.4 fix ("cron trigger pump has no catch-up for missed
	// evaluations"): AutomationCronCatchUpWindow must stay at least
	// MinTimeoutMargin above AutomationEnginePumpInterval (the trigger
	// pump's own tick cadence), or the catch-up window could be too
	// narrow to reliably span even ONE missed tick -- the exact gap this
	// field exists to absorb -- defeating its own purpose. Mirrors every
	// other pairwise link in this chain: a plain "wider than the interval
	// it is meant to cover, with margin" statement, nothing more elaborate.
	check("AutomationCronCatchUpWindow > AutomationEnginePumpInterval",
		"AutomationCronCatchUpWindow", t.AutomationCronCatchUpWindow, "AutomationEnginePumpInterval", t.AutomationEnginePumpInterval)

	// §4.1 ("RWX provider + previews", §4.1.1): RWXSandboxInactivityTimeout
	// must stay at least MinTimeoutMargin above ActorIdleTTL, or RWX's own
	// `--inactivity-timeout` auto-stop could fire BEFORE Narvi's own
	// session-idle authority ever gets a chance to decide idleness first —
	// exactly the inversion §4.1.1 requires this field to avoid ("set
	// above Narvi's own session-idle authority... so Narvi's timers, not
	// RWX's, decide idleness"). See RWXSandboxInactivityTimeout's own doc
	// comment for why ActorIdleTTL (the larger of the two named
	// authorities) is the one checked here.
	check("RWXSandboxInactivityTimeout > ActorIdleTTL",
		"RWXSandboxInactivityTimeout", t.RWXSandboxInactivityTimeout, "ActorIdleTTL", t.ActorIdleTTL)

	// §8.6 ("uploads, blob storage & the in-sandbox download_file
	// tool", §28.4): UploadPendingSweepAfter must stay at least
	// MinTimeoutMargin above UploadAbandonmentSweepInterval, or a pending
	// row could cross the abandonment threshold and still sit unswept for
	// much longer than that threshold's own name implies -- mirrors
	// AutomationRunStartingOrphanThreshold/AutomationSweepInterval's own
	// identical pairwise reasoning.
	check("UploadPendingSweepAfter > UploadAbandonmentSweepInterval",
		"UploadPendingSweepAfter", t.UploadPendingSweepAfter, "UploadAbandonmentSweepInterval", t.UploadAbandonmentSweepInterval)
	// §52.4: a stored request outlives at least one sweep, or a sweep could
	// delete a request before its retention began.
	check("RequestStoreRetention > RequestStoreSweepInterval",
		"RequestStoreRetention", t.RequestStoreRetention, "RequestStoreSweepInterval", t.RequestStoreSweepInterval)
	// §52.4: an event behind one given-up store call is still answered
	// within its ack window. Both are seconds, so the margin is the call's
	// own length rather than MinTimeoutMargin.
	if t.SandboxEventAckTimeout < 2*t.RequestStoreCallTimeout {
		errs = append(errs, &TimeoutInvariantError{
			Chain:          "SandboxEventAckTimeout > RequestStoreCallTimeout",
			LesserField:    "RequestStoreCallTimeout",
			LesserValue:    t.RequestStoreCallTimeout,
			GreaterField:   "SandboxEventAckTimeout",
			GreaterValue:   t.SandboxEventAckTimeout,
			RequiredMargin: t.RequestStoreCallTimeout,
		})
	}

	// (§27.3): CloudIdentitySigningKeyOverlapWindow must stay at
	// least MinTimeoutMargin above CloudIdentityTokenLifetime, or a token
	// minted right before rotation could outlive the grace window its own
	// signing key is still published for -- see
	// CloudIdentitySigningKeyOverlapWindow's own doc comment for the full
	// "why" (the same overlapping-validity discipline §5.2 already
	// requires of sandbox-token rotation).
	check("CloudIdentitySigningKeyOverlapWindow > CloudIdentityTokenLifetime",
		"CloudIdentitySigningKeyOverlapWindow", t.CloudIdentitySigningKeyOverlapWindow, "CloudIdentityTokenLifetime", t.CloudIdentityTokenLifetime)

	// §43.16: an authorization code must expire well inside the consent
	// window that produced it, an access token well inside the refresh
	// token issued beside it, and a refresh token well inside its grant
	// (the MCP fields' own block comment on the struct).
	check("MCPAuthorizationRequestTTL > MCPAuthorizationCodeTTL",
		"MCPAuthorizationRequestTTL", t.MCPAuthorizationRequestTTL, "MCPAuthorizationCodeTTL", t.MCPAuthorizationCodeTTL)
	check("MCPRefreshTokenTTL > MCPAccessTokenTTL",
		"MCPRefreshTokenTTL", t.MCPRefreshTokenTTL, "MCPAccessTokenTTL", t.MCPAccessTokenTTL)
	check("MCPGrantMaxLifetime > MCPRefreshTokenTTL",
		"MCPGrantMaxLifetime", t.MCPGrantMaxLifetime, "MCPRefreshTokenTTL", t.MCPRefreshTokenTTL)

	// §43.15: a metadata document's fetch fits inside the time it is
	// trusted, a cached metadata-document client is never old enough to
	// sweep, and a registered client outlives the consent window of the
	// authorization it registered for (the client-registration fields'
	// own block comment on the struct).
	check("MCPClientMetadataCacheTTL > MCPClientMetadataFetchTimeout",
		"MCPClientMetadataCacheTTL", t.MCPClientMetadataCacheTTL, "MCPClientMetadataFetchTimeout", t.MCPClientMetadataFetchTimeout)
	check("MCPDynamicClientUnusedTTL > MCPClientMetadataCacheTTL",
		"MCPDynamicClientUnusedTTL", t.MCPDynamicClientUnusedTTL, "MCPClientMetadataCacheTTL", t.MCPClientMetadataCacheTTL)
	check("MCPDynamicClientUnusedTTL > MCPAuthorizationRequestTTL",
		"MCPDynamicClientUnusedTTL", t.MCPDynamicClientUnusedTTL, "MCPAuthorizationRequestTTL", t.MCPAuthorizationRequestTTL)

	// U2 audit fix, SECURITY (confirmed HIGH finding: "the gate creates the
	// identity it then checks" batch's own sibling finding -- "the
	// anti-abuse throttle fails open on the zero value of its window").
	// mustBePositive is a SEPARATE assertion shape from check() above: those
	// all verify a PAIRWISE ordering between two configured fields; the
	// three fields below have no natural partner to order against at
	// all -- each is, on its own, a window a "count of recent events
	// since now()-window" or "elapsed time since last failure >= window"
	// comparison divides by, and every one of those comparisons is
	// VACUOUSLY PERMISSIVE at window == 0 (see each field's own doc
	// comment, above, for the exact shape). Requiring each to be > 0
	// directly is therefore the correct check, not a degenerate one-sided
	// pairwise link. This is deliberately NOT every zero-value-risky field
	// this struct carries (~150 duration/int fields total) -- it is
	// specifically the fields this audit traced to that one shared
	// "count/elapsed-time-vs-window, vacuous at zero" mechanism, which is
	// the mechanism the finding actually demonstrated (AutomationDispatchThrottleWindow),
	// not every timeout whose zero value merely means "instant" (most of
	// this struct's other fields fail CLOSED, not open, at zero -- e.g. a
	// zero TTL makes whatever it bounds read as already-expired, and a zero
	// webhook-timestamp freshness window makes platform.VerifyWebhookTimestamp
	// reject every real delivery outright -- breaking loudly rather than
	// silently permitting).
	mustBePositive := func(field string, value time.Duration) {
		if value <= 0 {
			errs = append(errs, &TimeoutMustBePositiveError{Field: field, Value: value})
		}
	}
	mustBePositive("AutomationDispatchThrottleWindow", t.AutomationDispatchThrottleWindow)

	// §51.5: a zero bound would fail every read of the stall gauges, and
	// their alerts would fall silent with nothing else wrong.
	mustBePositive("StallReadTimeout", t.StallReadTimeout)
	// A zero one would release no claim: every delivery that failed would be
	// skipped when it is sent again.
	mustBePositive("WebhookClaimReleaseTimeout", t.WebhookClaimReleaseTimeout)

	// §21.2's required checks: a zero bound would fail every read of a
	// base's requirements, and every pull request would read ineligible
	// ("could not be read") with nothing else wrong. The Merge click's
	// revalidation runs under GitHubListOpenPRsForUserTimeout, so that
	// bound must leave room for this read inside it. See
	// DecisionInboxRequiredChecksTimeout's own doc comment.
	mustBePositive("DecisionInboxRequiredChecksTimeout", t.DecisionInboxRequiredChecksTimeout)
	check("GitHubListOpenPRsForUserTimeout > DecisionInboxRequiredChecksTimeout",
		"GitHubListOpenPRsForUserTimeout", t.GitHubListOpenPRsForUserTimeout, "DecisionInboxRequiredChecksTimeout", t.DecisionInboxRequiredChecksTimeout)
	// The same for identifying the App behind a commit status: a zero bound
	// would leave every App-posted status unidentified, never counting for
	// a check that names an App. See DecisionInboxResolveAppIDTimeout's own
	// doc comment.
	mustBePositive("DecisionInboxResolveAppIDTimeout", t.DecisionInboxResolveAppIDTimeout)
	check("GitHubListOpenPRsForUserTimeout > DecisionInboxResolveAppIDTimeout",
		"GitHubListOpenPRsForUserTimeout", t.GitHubListOpenPRsForUserTimeout, "DecisionInboxResolveAppIDTimeout", t.DecisionInboxResolveAppIDTimeout)
	// The id kept for an App's slug: a zero TTL would read every App on
	// every load and tick, and one no longer than the auto-merge tick would
	// read it again on every tick. See GitHubAppIDCacheTTL's own doc
	// comment for the upper side, the residual window.
	mustBePositive("GitHubAppIDCacheTTL", t.GitHubAppIDCacheTTL)
	check("GitHubAppIDCacheTTL > AutoMergePumpInterval",
		"GitHubAppIDCacheTTL", t.GitHubAppIDCacheTTL, "AutoMergePumpInterval", t.AutoMergePumpInterval)
	mustBePositive("CircuitBreakerWindow", t.CircuitBreakerWindow)
	mustBePositive("RepoAccessCheckBreakerWindow", t.RepoAccessCheckBreakerWindow)
	// POST /api/sessions asks GitHub within RepoAccessCheckTimeout while
	// the request waits, and trusts an answer for RepoAccessCacheTTL: a
	// zero bound would answer every create 503, a zero TTL would ask
	// GitHub on every create and every spawn. See each field's own doc
	// comment.
	mustBePositive("RepoAccessCheckTimeout", t.RepoAccessCheckTimeout)
	mustBePositive("RepoAccessCacheTTL", t.RepoAccessCacheTTL)
	// The whole check of one create: a zero deadline would answer every
	// create 503, one no longer than a single question could cut the first
	// question short. See SessionCreateRepoAccessDeadline's own doc comment.
	mustBePositive("SessionCreateRepoAccessDeadline", t.SessionCreateRepoAccessDeadline)
	check("SessionCreateRepoAccessDeadline > RepoAccessCheckTimeout",
		"SessionCreateRepoAccessDeadline", t.SessionCreateRepoAccessDeadline, "RepoAccessCheckTimeout", t.RepoAccessCheckTimeout)

	// §3.3's stop: a zero grace cancels every stopped turn in flight at the
	// stop timer's first fire, before the sandbox has heard of the stop,
	// and a grace at or past TurnDeadline lets the deadline end the turn
	// first, as a timeout rather than a cancel. See StopGrace's own doc
	// comment.
	mustBePositive("StopGrace", t.StopGrace)
	check("TurnDeadline > StopGrace",
		"TurnDeadline", t.TurnDeadline, "StopGrace", t.StopGrace)

	// §45.5: a relayed call ends within its attempt's turn. See
	// ModelRelayCallTimeout's own doc comment.
	mustBePositive("ModelRelayCallTimeout", t.ModelRelayCallTimeout)
	check("TurnDeadline > ModelRelayCallTimeout",
		"TurnDeadline", t.TurnDeadline, "ModelRelayCallTimeout", t.ModelRelayCallTimeout)
	mustBePositive("ModelRelayIdleTimeout", t.ModelRelayIdleTimeout)
	check("ModelRelayCallTimeout > ModelRelayIdleTimeout",
		"ModelRelayCallTimeout", t.ModelRelayCallTimeout, "ModelRelayIdleTimeout", t.ModelRelayIdleTimeout)
	mustBePositive("ModelRelayPingInterval", t.ModelRelayPingInterval)
	mustBePositive("ModelRelayPingTimeout", t.ModelRelayPingTimeout)
	check("ModelRelayIdleTimeout > ModelRelayPingInterval + ModelRelayPingTimeout",
		"ModelRelayIdleTimeout", t.ModelRelayIdleTimeout, "ModelRelayPingInterval + ModelRelayPingTimeout", t.ModelRelayPingInterval+t.ModelRelayPingTimeout)
	mustBePositive("ModelRelayKeepAliveInterval", t.ModelRelayKeepAliveInterval)
	check("ModelRelayIdleTimeout > ModelRelayKeepAliveInterval",
		"ModelRelayIdleTimeout", t.ModelRelayIdleTimeout, "ModelRelayKeepAliveInterval", t.ModelRelayKeepAliveInterval)
	mustBePositive("ModelRelaySettleTimeout", t.ModelRelaySettleTimeout)
	mustBePositive("ModelRelayDrainGrace", t.ModelRelayDrainGrace)
	mustBePositive("ModelRelayBodyTimeout", t.ModelRelayBodyTimeout)
	mustBePositive("ModelRelayWriteTimeout", t.ModelRelayWriteTimeout)
	mustBePositive("ModelRelayCutWriteTimeout", t.ModelRelayCutWriteTimeout)
	if ending := t.ModelRelayDrainGrace + t.ModelRelaySettleTimeout + 2*t.ModelRelayCutWriteTimeout; ending >= t.ShutdownGracePeriod {
		errs = append(errs, &TimeoutInvariantError{
			Chain:        "ShutdownGracePeriod > ModelRelayDrainGrace + ModelRelaySettleTimeout + 2 ModelRelayCutWriteTimeout",
			LesserField:  "ModelRelayDrainGrace + ModelRelaySettleTimeout + 2 ModelRelayCutWriteTimeout",
			LesserValue:  ending,
			GreaterField: "ShutdownGracePeriod",
			GreaterValue: t.ShutdownGracePeriod,
		})
	}

	// §3.3's prompt receipts: a zero window re-sends nothing, ever; one at or
	// past TurnDeadline would re-send a prompt with no budget left before its
	// deadline, which a re-send never re-arms; and one no longer than the
	// slowest path from a replica that died after its dispatch commit to a
	// same-gen ready on another replica -- the server reaping the dead lock
	// backend, the agent's next dial, the hydration -- would refuse the very
	// reconnect the window exists for. See PromptResendWindow's own doc comment.
	mustBePositive("PromptResendWindow", t.PromptResendWindow)
	check("TurnDeadline > PromptResendWindow",
		"TurnDeadline", t.TurnDeadline, "PromptResendWindow", t.PromptResendWindow)
	check("PromptResendWindow > ActorLockServerReapTime + SandboxWSReconnectMaxBackoff + ActorHydrateTimeout",
		"PromptResendWindow", t.PromptResendWindow,
		"ActorLockServerReapTime + SandboxWSReconnectMaxBackoff + ActorHydrateTimeout",
		t.ActorLockServerReapTime()+t.SandboxWSReconnectMaxBackoff+t.ActorHydrateTimeout)

	// §3.3's turn recovery, §35.4: a turn in flight is re-sent to a newer
	// gen only with more than this floor of its first dispatch's deadline
	// left. A zero floor re-sends a turn with any budget left, even
	// seconds; one no longer than PromptResendWindow lets a re-sent prompt's
	// own same-gen re-send start at or after the deadline; and one at or
	// past TurnDeadline would never re-send a turn at all. See
	// ReenqueueBudgetFloor's own doc comment.
	mustBePositive("ReenqueueBudgetFloor", t.ReenqueueBudgetFloor)
	check("ReenqueueBudgetFloor > PromptResendWindow",
		"ReenqueueBudgetFloor", t.ReenqueueBudgetFloor, "PromptResendWindow", t.PromptResendWindow)
	check("TurnDeadline > ReenqueueBudgetFloor",
		"TurnDeadline", t.TurnDeadline, "ReenqueueBudgetFloor", t.ReenqueueBudgetFloor)

	// §2, a timer kind this binary does not know: kept at the claim cadence
	// for longer than a rolling deploy is assumed to run, so a newer
	// replica's timer never waits out a backoff; backed off to above the claim window past that;
	// deleted only past the grace, never within it. See UnknownTimerGrace's
	// and its neighbours' doc comments.
	mustBePositive("RollingDeployCeiling", t.RollingDeployCeiling)
	check("UnknownTimerGrace > RollingDeployCeiling",
		"UnknownTimerGrace", t.UnknownTimerGrace, "RollingDeployCeiling", t.RollingDeployCeiling)
	check("UnknownTimerBackoff > TimerClaimDuration",
		"UnknownTimerBackoff", t.UnknownTimerBackoff, "TimerClaimDuration", t.TimerClaimDuration)
	check("UnknownTimerDeleteAfter > UnknownTimerGrace",
		"UnknownTimerDeleteAfter", t.UnknownTimerDeleteAfter, "UnknownTimerGrace", t.UnknownTimerGrace)

	// §2, the durable dispatch trigger's retry after a failed evaluation:
	// never at the claim cadence, and slow enough at its longest for the
	// session's actor to idle out between two tries. See
	// DispatchRetryBackoff's and DispatchRetryBackoffMax's doc comments.
	check("DispatchRetryBackoff > TimerClaimDuration",
		"DispatchRetryBackoff", t.DispatchRetryBackoff, "TimerClaimDuration", t.TimerClaimDuration)
	check("DispatchRetryBackoffMax > ActorIdleTTL",
		"DispatchRetryBackoffMax", t.DispatchRetryBackoffMax, "ActorIdleTTL", t.ActorIdleTTL)
	check("DispatchRetryBackoffMax > DispatchRetryBackoff",
		"DispatchRetryBackoffMax", t.DispatchRetryBackoffMax, "DispatchRetryBackoff", t.DispatchRetryBackoff)

	// §24.9, the re-review debounce's hold: never re-delivered at the claim
	// cadence, never re-checked faster than the quiet window a push asks
	// for, and a lost wake-up costs less than one turn's own deadline. See
	// ReviewRetriggerHoldBackstop's doc comment.
	check("ReviewRetriggerHoldBackstop > TimerClaimDuration",
		"ReviewRetriggerHoldBackstop", t.ReviewRetriggerHoldBackstop, "TimerClaimDuration", t.TimerClaimDuration)
	check("ReviewRetriggerHoldBackstop > ReviewRetriggerDebounce",
		"ReviewRetriggerHoldBackstop", t.ReviewRetriggerHoldBackstop, "ReviewRetriggerDebounce", t.ReviewRetriggerDebounce)
	check("TurnDeadline > ReviewRetriggerHoldBackstop",
		"TurnDeadline", t.TurnDeadline, "ReviewRetriggerHoldBackstop", t.ReviewRetriggerHoldBackstop)

	// §40.2, the autonomy freeze's recheck: a frozen debounce is never
	// re-delivered at the claim cadence, and is looked at again at least as
	// often as a held one. The second is an ordering, not a race, so no
	// margin, and equal is at least as often. See
	// AutonomyFreezeRecheckInterval's doc comment.
	check("AutonomyFreezeRecheckInterval > TimerClaimDuration",
		"AutonomyFreezeRecheckInterval", t.AutonomyFreezeRecheckInterval, "TimerClaimDuration", t.TimerClaimDuration)
	if t.AutonomyFreezeRecheckInterval > t.ReviewRetriggerHoldBackstop {
		errs = append(errs, &TimeoutInvariantError{
			Chain:        "ReviewRetriggerHoldBackstop >= AutonomyFreezeRecheckInterval",
			LesserField:  "AutonomyFreezeRecheckInterval",
			LesserValue:  t.AutonomyFreezeRecheckInterval,
			GreaterField: "ReviewRetriggerHoldBackstop",
			GreaterValue: t.ReviewRetriggerHoldBackstop,
		})
	}

	// §40.1, a crossing told on the session's own channel: the held notice
	// outlasts every reply that may withdraw it. See SessionGuardNoticeHold's
	// doc comment.
	check("SessionGuardNoticeHold > SessionGuardReplyTimeout",
		"SessionGuardNoticeHold", t.SessionGuardNoticeHold, "SessionGuardReplyTimeout", t.SessionGuardReplyTimeout)
	check("SessionGuardNoticeHold > SlackAckTimeout",
		"SessionGuardNoticeHold", t.SessionGuardNoticeHold, "SlackAckTimeout", t.SlackAckTimeout)
	check("SessionGuardNoticeHold > LinearOutboundActivityTimeout",
		"SessionGuardNoticeHold", t.SessionGuardNoticeHold, "LinearOutboundActivityTimeout", t.LinearOutboundActivityTimeout)
	mustBePositive("SessionGuardReplyTimeout", t.SessionGuardReplyTimeout)

	// §40.3's amendment, the no-progress budget: one whole turn always fits
	// in a fresh window. See NoProgressActiveTime's doc comment.
	check("NoProgressActiveTime > TurnDeadline",
		"NoProgressActiveTime", t.NoProgressActiveTime, "TurnDeadline", t.TurnDeadline)

	// §3.3's stop, after the named session's commit: a zero walk bound
	// reaches no session it started, and one at or past
	// ShutdownGracePeriod outlasts a draining server. See
	// StopDescendantWalkTimeout's own doc comment. An ordering, not a race,
	// so no margin.
	mustBePositive("StopDescendantWalkTimeout", t.StopDescendantWalkTimeout)
	if t.StopDescendantWalkTimeout >= t.ShutdownGracePeriod {
		errs = append(errs, &TimeoutInvariantError{
			Chain:        "ShutdownGracePeriod > StopDescendantWalkTimeout",
			LesserField:  "StopDescendantWalkTimeout",
			LesserValue:  t.StopDescendantWalkTimeout,
			GreaterField: "ShutdownGracePeriod",
			GreaterValue: t.ShutdownGracePeriod,
		})
	}

	// §43.15: the registration rate limit. A zero refill interval is no
	// limit at all (rate.Every(0) is rate.Inf) -- the same fail-OPEN-at-zero
	// shape as the three windows above -- and a burst below one refuses
	// every registration, which is a broken configuration rather than a
	// stricter one.
	mustBePositive("MCPRegisterRateInterval", t.MCPRegisterRateInterval)
	countMustBePositive := func(field string, value int) {
		if value < 1 {
			errs = append(errs, &CountMustBePositiveError{Field: field, Value: value})
		}
	}
	countMustBePositive("MCPRegisterRateBurst", t.MCPRegisterRateBurst)

	// §45.3, the probe of a model added in Settings: a zero interval would
	// spin the runner, a zero backoff would retry an inconclusive probe at
	// once, and a cap below one would never retry; its deadline outlasts a
	// first turn's boot and own deadline (AddedModelProbeDeadline's doc
	// comment).
	mustBePositive("AddedModelProbePumpInterval", t.AddedModelProbePumpInterval)
	mustBePositive("AddedModelProbeInconclusiveBackoff", t.AddedModelProbeInconclusiveBackoff)
	countMustBePositive("AddedModelProbeMaxInconclusive", t.AddedModelProbeMaxInconclusive)
	check("AddedModelProbeDeadline > FirstConnectBudget + TurnDeadline",
		"AddedModelProbeDeadline", t.AddedModelProbeDeadline, "FirstConnectBudget+TurnDeadline", t.FirstConnectBudget+t.TurnDeadline)

	// §50.4, the model router's rating: both bounds positive, and the grace
	// below the call's own bound, or no answer could ever be late and
	// enforcing would wait out the whole call. No margin: they are seconds
	// and a fraction of one, not the minutes MinTimeoutMargin separates.
	mustBePositive("ModelRouterRatingTimeout", t.ModelRouterRatingTimeout)
	mustBePositive("ModelRouterRatingGrace", t.ModelRouterRatingGrace)
	// §50.6, the readout's window: positive, or the readout would count
	// nothing at all.
	mustBePositive("ModelRouterReadoutWindow", t.ModelRouterReadoutWindow)
	if t.ModelRouterRatingGrace > 0 && t.ModelRouterRatingTimeout > 0 && t.ModelRouterRatingGrace >= t.ModelRouterRatingTimeout {
		errs = append(errs, &TimeoutInvariantError{
			Chain:       "ModelRouterRatingTimeout > ModelRouterRatingGrace",
			LesserField: "ModelRouterRatingGrace", LesserValue: t.ModelRouterRatingGrace,
			GreaterField: "ModelRouterRatingTimeout", GreaterValue: t.ModelRouterRatingTimeout,
		})
	}

	// §21.5, the review bench's live run: one case running to its own
	// TurnDeadline never reads as the run's deadline
	// (EvalLiveRunDeadline's doc comment).
	check("EvalLiveRunDeadline > TurnDeadline",
		"EvalLiveRunDeadline", t.EvalLiveRunDeadline, "TurnDeadline", t.TurnDeadline)
	// A stopped case drains its turn for less than a whole turn
	// (EvalLiveStopDrain's doc comment).
	mustBePositive("EvalLiveStopDrain", t.EvalLiveStopDrain)
	check("TurnDeadline > EvalLiveStopDrain",
		"TurnDeadline", t.TurnDeadline, "EvalLiveStopDrain", t.EvalLiveStopDrain)

	// §3.3's prompt receipts: a cap of zero would never re-send a lost
	// prompt at all. See PromptResendMaxPerTurn's own doc comment.
	countMustBePositive("PromptResendMaxPerTurn", t.PromptResendMaxPerTurn)

	// §24.9's context check: a bound of zero would drop every automatic
	// re-review at its first moved context. See
	// ReviewContextMoveMaxConsecutive's own doc comment.
	countMustBePositive("ReviewContextMoveMaxConsecutive", t.ReviewContextMoveMaxConsecutive)

	// §40.3's amendment, the no-progress budget: a budget of zero turns or
	// cents is reached at once, refusing every automatic turn, and a budget
	// of one turn leaves no automatic follow-up to a person's turn. See
	// NoProgressMaxTurns's and NoProgressSpendCents's doc comments.
	countMustBePositive("NoProgressMaxTurns", t.NoProgressMaxTurns)
	if t.NoProgressMaxTurns == 1 {
		errs = append(errs, &CountInvariantError{
			Chain:        "NoProgressMaxTurns >= 2",
			LesserField:  "2 (a person's turn and one automatic follow-up)",
			LesserValue:  2,
			GreaterField: "NoProgressMaxTurns",
			GreaterValue: t.NoProgressMaxTurns,
		})
	}
	countMustBePositive("NoProgressSpendCents", t.NoProgressSpendCents)

	// §21.1's review checkout: a slow but working sandbox is never refused
	// for slowness; a command lost with a replica that died after its
	// commit is sent again on the reconnect, inside the bound; a lagging
	// ref is fetched again at least once; a gen whose checkouts fail once
	// its ref has caught up is retired before its turn's bound; and a
	// checkout that never answers costs less than one turn's own deadline.
	// See ReviewCheckoutTimeout's own doc comment.
	mustBePositive("ReviewCheckoutTimeout", t.ReviewCheckoutTimeout)
	mustBePositive("ReviewCheckoutRefLagWindow", t.ReviewCheckoutRefLagWindow)
	mustBePositive("ReviewCheckoutRefetchInterval", t.ReviewCheckoutRefetchInterval)
	countMustBePositive("ReviewCheckoutFailuresBeforeRetire", t.ReviewCheckoutFailuresBeforeRetire)
	// See RepoHooksReadyRecheckInterval's own doc comment.
	mustBePositive("RepoHooksReadyRecheckInterval", t.RepoHooksReadyRecheckInterval)
	// See ControlPlanePushReadyRecheckInterval's own doc comment.
	mustBePositive("ControlPlanePushReadyRecheckInterval", t.ControlPlanePushReadyRecheckInterval)
	check("ReviewCheckoutTimeout > ReviewCheckoutAttemptCeiling + ReviewCheckoutRefetchInterval",
		"ReviewCheckoutTimeout", t.ReviewCheckoutTimeout,
		"ReviewCheckoutAttemptCeiling + ReviewCheckoutRefetchInterval", t.ReviewCheckoutAttemptCeiling()+t.ReviewCheckoutRefetchInterval)
	check("ReviewCheckoutTimeout > ActorLockServerReapTime + SandboxWSReconnectMaxBackoff + ActorHydrateTimeout",
		"ReviewCheckoutTimeout", t.ReviewCheckoutTimeout,
		"ActorLockServerReapTime + SandboxWSReconnectMaxBackoff + ActorHydrateTimeout",
		t.ActorLockServerReapTime()+t.SandboxWSReconnectMaxBackoff+t.ActorHydrateTimeout)
	check("ReviewCheckoutTimeout > ReviewCheckoutRefLagWindow",
		"ReviewCheckoutTimeout", t.ReviewCheckoutTimeout, "ReviewCheckoutRefLagWindow", t.ReviewCheckoutRefLagWindow)
	// Saturated below the margin check adds, so a count or a window no
	// bound could hold breaks the link rather than wrapping past it.
	retireBy := maxDuration - MinTimeoutMargin
	if retire := t.ReviewCheckoutFailedRetireBackoff(); retire <= retireBy-t.ReviewCheckoutRefLagWindow {
		retireBy = t.ReviewCheckoutRefLagWindow + retire
	}
	check("ReviewCheckoutTimeout > ReviewCheckoutRefLagWindow + ReviewCheckoutFailedRetireBackoff",
		"ReviewCheckoutTimeout", t.ReviewCheckoutTimeout,
		"ReviewCheckoutRefLagWindow + ReviewCheckoutFailedRetireBackoff", retireBy)
	check("ReviewCheckoutRefLagWindow > ReviewCheckoutRefetchInterval",
		"ReviewCheckoutRefLagWindow", t.ReviewCheckoutRefLagWindow, "ReviewCheckoutRefetchInterval", t.ReviewCheckoutRefetchInterval)
	check("TurnDeadline > ReviewCheckoutTimeout",
		"TurnDeadline", t.TurnDeadline, "ReviewCheckoutTimeout", t.ReviewCheckoutTimeout)

	// §5.1: what the outbox delivery worker records once this process's
	// shutdown has begun is written on a context that outlives the
	// shutdown, and that context must end before the grace does -- the
	// worker is one of the loops the process waits for before exiting. A
	// zero bound would fail every such write at once. An ordering, not a
	// race, so no margin, like StopDescendantWalkTimeout's above. See
	// OutboxShutdownRecordTimeout's own doc comment.
	mustBePositive("OutboxShutdownRecordTimeout", t.OutboxShutdownRecordTimeout)
	if t.OutboxShutdownRecordTimeout >= t.ShutdownGracePeriod {
		errs = append(errs, &TimeoutInvariantError{
			Chain:        "ShutdownGracePeriod > OutboxShutdownRecordTimeout",
			LesserField:  "OutboxShutdownRecordTimeout",
			LesserValue:  t.OutboxShutdownRecordTimeout,
			GreaterField: "ShutdownGracePeriod",
			GreaterValue: t.ShutdownGracePeriod,
		})
	}
	// §5.1: an interrupted delivery that keeps its attempt is due again no
	// sooner than its claim would have lapsed before the rule existed, so
	// a request the shutdown cut after the remote end accepted it lands
	// before the repeat. An ordering, not a race, so no margin. See
	// OutboxInterruptedSettleDelay's own doc comment.
	if t.OutboxInterruptedSettleDelay < t.OutboxClaimDuration {
		errs = append(errs, &TimeoutInvariantError{
			Chain:        "OutboxInterruptedSettleDelay >= OutboxClaimDuration",
			LesserField:  "OutboxInterruptedSettleDelay",
			LesserValue:  t.OutboxInterruptedSettleDelay,
			GreaterField: "OutboxClaimDuration",
			GreaterValue: t.OutboxClaimDuration,
		})
	}
	// §5.1: the bound on interruptions in a row that keep their attempt.
	// Below one, every interruption would count, silently switching the
	// rule off. See OutboxMaxConsecutiveInterruptions' own doc comment.
	countMustBePositive("OutboxMaxConsecutiveInterruptions", t.OutboxMaxConsecutiveInterruptions)

	// §43.14: the token and authorization endpoints' brakes, the same shape
	// as the registration limit's (fail OPEN at a zero interval, refuse
	// everything below a burst of one), and the pending-request cap, which
	// below one would refuse every authorization.
	mustBePositive("MCPTokenEndpointRateInterval", t.MCPTokenEndpointRateInterval)
	countMustBePositive("MCPTokenEndpointRateBurst", t.MCPTokenEndpointRateBurst)
	mustBePositive("MCPAuthorizeRateInterval", t.MCPAuthorizeRateInterval)
	countMustBePositive("MCPAuthorizeRateBurst", t.MCPAuthorizeRateBurst)
	countMustBePositive("MCPMaxPendingAuthorizationRequestsPerClient", t.MCPMaxPendingAuthorizationRequestsPerClient)

	// §43.6/§43.8: the per-grant brakes on /mcp and on narvi_create_session,
	// the same shape again.
	mustBePositive("MCPCallRateInterval", t.MCPCallRateInterval)
	countMustBePositive("MCPCallRateBurst", t.MCPCallRateBurst)
	mustBePositive("MCPCreateSessionRateInterval", t.MCPCreateSessionRateInterval)
	countMustBePositive("MCPCreateSessionRateBurst", t.MCPCreateSessionRateBurst)

	// §43.20: the status delay table (the MCPStatusDelay* fields' own block
	// comment on the struct). The floor is positive -- a zero floor tells a
	// client to read again at once -- and every per-activity value lies
	// inside [floor, ceiling], checked with no margin: these values are
	// seconds apart, far below MinTimeoutMargin, and the relation is an
	// ordering, not a race. floor <= ceiling follows from any one value
	// lying between them, so it needs no link of its own.
	mustBePositive("MCPStatusDelayFloor", t.MCPStatusDelayFloor)
	withinStatusDelayBounds := func(field string, value time.Duration) {
		if value < t.MCPStatusDelayFloor {
			errs = append(errs, &TimeoutInvariantError{
				Chain:        field + " >= MCPStatusDelayFloor",
				LesserField:  "MCPStatusDelayFloor",
				LesserValue:  t.MCPStatusDelayFloor,
				GreaterField: field,
				GreaterValue: value,
			})
		}
		if value > t.MCPStatusDelayCeiling {
			errs = append(errs, &TimeoutInvariantError{
				Chain:        "MCPStatusDelayCeiling >= " + field,
				LesserField:  field,
				LesserValue:  value,
				GreaterField: "MCPStatusDelayCeiling",
				GreaterValue: t.MCPStatusDelayCeiling,
			})
		}
	}
	withinStatusDelayBounds("MCPStatusDelayStarting", t.MCPStatusDelayStarting)
	withinStatusDelayBounds("MCPStatusDelayQueued", t.MCPStatusDelayQueued)
	withinStatusDelayBounds("MCPStatusDelayRunning", t.MCPStatusDelayRunning)
	withinStatusDelayBounds("MCPStatusDelayDelivering", t.MCPStatusDelayDelivering)
	withinStatusDelayBounds("MCPStatusDelayScheduled", t.MCPStatusDelayScheduled)
	// A zero margin would suggest reading again at the very instant
	// scheduled work comes due, before its handler has run, and would drop
	// a claimed release manifest check from the status at the instant its
	// worker's own deadline ends it.
	mustBePositive("MCPStatusScheduledMargin", t.MCPStatusScheduledMargin)
	withinStatusDelayBounds("MCPStatusDelayAwaitingHuman", t.MCPStatusDelayAwaitingHuman)
	withinStatusDelayBounds("MCPStatusDelaySettled", t.MCPStatusDelaySettled)

	// §30.4: the push endpoint's request to the code host outlasts the
	// sandbox's own `git push`, so the agent, not the endpoint, decides
	// when a push is too slow. See GitPushProxyTimeout's own doc comment.
	check("GitPushProxyTimeout > RepoCloneTimeout",
		"GitPushProxyTimeout", t.GitPushProxyTimeout, "RepoCloneTimeout", t.RepoCloneTimeout)
	// See GitPushCommandSectionTimeout's own doc comment.
	mustBePositive("GitPushCommandSectionTimeout", t.GitPushCommandSectionTimeout)
	check("GitPushProxyTimeout > GitPushCommandSectionTimeout",
		"GitPushProxyTimeout", t.GitPushProxyTimeout, "GitPushCommandSectionTimeout", t.GitPushCommandSectionTimeout)

	// §43.20: a completed turn's push and pull request read as delivering
	// only within MCPStatusDeliveryWindow of the turn's completion (the
	// field's own doc comment). One repo's whole chain from that instant,
	// each step at its own limit -- the snapshot mint the push waits
	// behind, the remote URL read, the push, the head sha read, the branch
	// sha resolution and the pull request -- must fit inside it with
	// margin, or a slow delivery still within its own timeouts would read
	// finished -- settled -- before its pull request appears.
	check("MCPStatusDeliveryWindow > SnapshotMintTimeout + RepoSHADiscoveryTimeout + RepoCloneTimeout + RepoSHADiscoveryTimeout + RepoSHAResolutionTimeout + PRCreateTimeout",
		"MCPStatusDeliveryWindow", t.MCPStatusDeliveryWindow,
		"SnapshotMintTimeout+2*RepoSHADiscoveryTimeout+RepoCloneTimeout+RepoSHAResolutionTimeout+PRCreateTimeout",
		t.SnapshotMintTimeout+2*t.RepoSHADiscoveryTimeout+t.RepoCloneTimeout+t.RepoSHAResolutionTimeout+t.PRCreateTimeout)
	// §30.4: the push endpoint's window reads the same bound (the
	// field's own doc comment), and checks it when each repository's push
	// starts. The second repository's push starts after the snapshot
	// mint, the first repository's remote URL read, push and head sha
	// read, and its own remote URL read; it must start inside the window,
	// so a delivery of two repositories at their slowest is accepted for
	// both.
	check("MCPStatusDeliveryWindow > SnapshotMintTimeout + RepoSHADiscoveryTimeout + RepoCloneTimeout + RepoSHADiscoveryTimeout + RepoSHADiscoveryTimeout",
		"MCPStatusDeliveryWindow", t.MCPStatusDeliveryWindow,
		"SnapshotMintTimeout+3*RepoSHADiscoveryTimeout+RepoCloneTimeout",
		t.SnapshotMintTimeout+3*t.RepoSHADiscoveryTimeout+t.RepoCloneTimeout)

	// §43.20 (182b): the bounded wait (the MCPWait* fields' own block
	// comment on the struct). Orderings with no margin, like the status
	// delay table's: these values are seconds apart. A zero or negative
	// interval would poll Postgres in a hot loop, so it is refused; the
	// maximum is positive because it lies above the interval. A cap below
	// one would refuse every wait, which is a broken configuration rather
	// than a stricter one; and the caps nest, per key <= per user <= per
	// replica, since a cap above the one containing it never binds -- a
	// user's waits are some keys' waits, and a replica's are some users'.
	mustBePositive("MCPWaitPollInterval", t.MCPWaitPollInterval)
	strictlyBelow := func(chain, lesserField string, lesser time.Duration, greaterField string, greater time.Duration) {
		if lesser >= greater {
			errs = append(errs, &TimeoutInvariantError{
				Chain:        chain,
				LesserField:  lesserField,
				LesserValue:  lesser,
				GreaterField: greaterField,
				GreaterValue: greater,
			})
		}
	}
	// §45.3: a pi process's reaper forwards SIGTERM to pi, waits
	// PiStopGrace, SIGKILLs pi and sweeps for up to PiLeftoverSweepTimeout
	// before it exits; piproc's Stop waits PiReaperExitTimeout for that
	// exit before it SIGKILLs the reaper itself, which would leave the
	// sweep undone. The sum lies strictly below, with no margin: these
	// values are seconds apart. See PiReaperExitTimeout's doc comment.
	mustBePositive("PiStopGrace", t.PiStopGrace)
	mustBePositive("PiLeftoverSweepTimeout", t.PiLeftoverSweepTimeout)
	strictlyBelow("PiReaperExitTimeout > PiStopGrace + PiLeftoverSweepTimeout",
		"PiStopGrace+PiLeftoverSweepTimeout", t.PiStopGrace+t.PiLeftoverSweepTimeout,
		"PiReaperExitTimeout", t.PiReaperExitTimeout)
	// The reaper's sweep pauses between rounds that reaped nothing, and
	// reaps the orphans of a running pi on a ticker: both are intervals,
	// positive, the pause strictly below the sweep's bound and the reaping
	// interval strictly below the bound on the reaper's exit. See
	// PiSweepPause's and PiZombieReapInterval's doc comments.
	mustBePositive("PiSweepPause", t.PiSweepPause)
	strictlyBelow("PiLeftoverSweepTimeout > PiSweepPause",
		"PiSweepPause", t.PiSweepPause, "PiLeftoverSweepTimeout", t.PiLeftoverSweepTimeout)
	mustBePositive("PiZombieReapInterval", t.PiZombieReapInterval)
	strictlyBelow("PiReaperExitTimeout > PiZombieReapInterval",
		"PiZombieReapInterval", t.PiZombieReapInterval, "PiReaperExitTimeout", t.PiReaperExitTimeout)
	// A pi turn's end waits for its sub-agents to exit, each stopped
	// through its reaper, before it kills what is left: the drain lies
	// strictly above the bound on one reaper's exit, with no margin. See
	// PiSubAgentDrainTimeout's doc comment.
	strictlyBelow("PiSubAgentDrainTimeout > PiReaperExitTimeout",
		"PiReaperExitTimeout", t.PiReaperExitTimeout, "PiSubAgentDrainTimeout", t.PiSubAgentDrainTimeout)
	// ... and never past the control plane's own wait for a stopped turn,
	// equal allowed: a drain that runs to its bound on the stop path then
	// overshoots StopGrace by the stop's latency alone, and the control
	// plane's cancel-and-retire covers it. See PiSubAgentDrainTimeout's
	// doc comment.
	if t.PiSubAgentDrainTimeout > t.StopGrace {
		errs = append(errs, &TimeoutInvariantError{
			Chain:        "StopGrace >= PiSubAgentDrainTimeout",
			LesserField:  "PiSubAgentDrainTimeout",
			LesserValue:  t.PiSubAgentDrainTimeout,
			GreaterField: "StopGrace",
			GreaterValue: t.StopGrace,
		})
	}
	// A stopped process is reaped once its captured output closes, which
	// ProcessOutputWaitDelay bounds for a process run under another uid;
	// the stop's grace lies strictly above it. See ProcessOutputWaitDelay's
	// doc comment.
	mustBePositive("ProcessOutputWaitDelay", t.ProcessOutputWaitDelay)
	strictlyBelow("ProcessStopGracePeriod > ProcessOutputWaitDelay",
		"ProcessOutputWaitDelay", t.ProcessOutputWaitDelay, "ProcessStopGracePeriod", t.ProcessStopGracePeriod)
	// See ProcessGroupPollInterval's doc comment.
	mustBePositive("ProcessGroupPollInterval", t.ProcessGroupPollInterval)
	strictlyBelow("ProcessStopGracePeriod > ProcessGroupPollInterval",
		"ProcessGroupPollInterval", t.ProcessGroupPollInterval, "ProcessStopGracePeriod", t.ProcessStopGracePeriod)
	strictlyBelow("MCPWaitMaxDuration > MCPWaitPollInterval",
		"MCPWaitPollInterval", t.MCPWaitPollInterval, "MCPWaitMaxDuration", t.MCPWaitMaxDuration)
	if t.MCPWaitPollInterval > t.MCPStatusDelayFloor {
		errs = append(errs, &TimeoutInvariantError{
			Chain:        "MCPStatusDelayFloor >= MCPWaitPollInterval",
			LesserField:  "MCPWaitPollInterval",
			LesserValue:  t.MCPWaitPollInterval,
			GreaterField: "MCPStatusDelayFloor",
			GreaterValue: t.MCPStatusDelayFloor,
		})
	}
	strictlyBelow("ShutdownGracePeriod > MCPWaitPollInterval",
		"MCPWaitPollInterval", t.MCPWaitPollInterval, "ShutdownGracePeriod", t.ShutdownGracePeriod)
	countMustBePositive("MCPWaitMaxConcurrentPerKey", t.MCPWaitMaxConcurrentPerKey)
	countMustBePositive("MCPWaitMaxConcurrentPerUser", t.MCPWaitMaxConcurrentPerUser)
	countMustBePositive("MCPWaitMaxConcurrentPerReplica", t.MCPWaitMaxConcurrentPerReplica)
	countAtMost := func(chain, lesserField string, lesser int, greaterField string, greater int) {
		if lesser > greater {
			errs = append(errs, &CountInvariantError{
				Chain:        chain,
				LesserField:  lesserField,
				LesserValue:  lesser,
				GreaterField: greaterField,
				GreaterValue: greater,
			})
		}
	}
	countAtMost("MCPWaitMaxConcurrentPerUser >= MCPWaitMaxConcurrentPerKey",
		"MCPWaitMaxConcurrentPerKey", t.MCPWaitMaxConcurrentPerKey, "MCPWaitMaxConcurrentPerUser", t.MCPWaitMaxConcurrentPerUser)
	countAtMost("MCPWaitMaxConcurrentPerReplica >= MCPWaitMaxConcurrentPerUser",
		"MCPWaitMaxConcurrentPerUser", t.MCPWaitMaxConcurrentPerUser, "MCPWaitMaxConcurrentPerReplica", t.MCPWaitMaxConcurrentPerReplica)

	// §43.20 (182c): a session's result (the SessionResult* fields' own
	// block comment on the struct). A zero budget would report every
	// verdict unconfirmed without asking the code host; one at or above
	// MCPWaitMaxDuration would let a result call outlast the bound chosen
	// to stay under proxies' idle timeouts. A floor at or below the budget
	// would let a client following the hint overlap its own live reads.
	mustBePositive("SessionResultLiveReadBudget", t.SessionResultLiveReadBudget)
	strictlyBelow("MCPWaitMaxDuration > SessionResultLiveReadBudget",
		"SessionResultLiveReadBudget", t.SessionResultLiveReadBudget, "MCPWaitMaxDuration", t.MCPWaitMaxDuration)
	strictlyBelow("SessionResultDelayFloor > SessionResultLiveReadBudget",
		"SessionResultLiveReadBudget", t.SessionResultLiveReadBudget, "SessionResultDelayFloor", t.SessionResultDelayFloor)
	withinResultDelayBounds := func(field string, value time.Duration) {
		if value < t.SessionResultDelayFloor {
			errs = append(errs, &TimeoutInvariantError{
				Chain:        field + " >= SessionResultDelayFloor",
				LesserField:  "SessionResultDelayFloor",
				LesserValue:  t.SessionResultDelayFloor,
				GreaterField: field,
				GreaterValue: value,
			})
		}
		if value > t.SessionResultDelayCeiling {
			errs = append(errs, &TimeoutInvariantError{
				Chain:        "SessionResultDelayCeiling >= " + field,
				LesserField:  field,
				LesserValue:  value,
				GreaterField: "SessionResultDelayCeiling",
				GreaterValue: t.SessionResultDelayCeiling,
			})
		}
	}
	withinResultDelayBounds("SessionResultDelayUnsettled", t.SessionResultDelayUnsettled)
	withinResultDelayBounds("SessionResultDelayLiveRead", t.SessionResultDelayLiveRead)
	withinResultDelayBounds("SessionResultDelaySettled", t.SessionResultDelaySettled)

	// §5.1: boot's read of the Postgres server's version. A zero bound
	// would refuse every boot before the read could be sent.
	mustBePositive("PostgresVersionCheckTimeout", t.PostgresVersionCheckTimeout)

	// §2, §5.1: the session actor's lock connection and hydration bound
	// (the Actor* fields' own block comment on the struct). Orderings with
	// no margin, like the §43.20 links above. A zero bound fails every
	// hydration and a zero interval probes in a hot loop, so each is
	// refused. A lock statement is one step of a hydration, so it lies
	// below the hydration bound, or the per-statement bound never applies.
	// A pump delivery that fails on the hydration bound should end inside
	// its timer's claim, so the retry comes from the claim expiring, not
	// from a second, concurrent delivery: the link orders the bound itself,
	// and its overshoot (ActorHydrateTimeout's own comment) is a few
	// seconds at most against a 30 s claim by default. And one probe
	// finishes before the next is due. A connect attempt ends within one
	// probe interval too, so no attempt spans two probe ticks; a zero one
	// would make pgx wait on a silent host forever, so it is refused.
	mustBePositive("ActorHydrateTimeout", t.ActorHydrateTimeout)
	mustBePositive("ActorLockStatementTimeout", t.ActorLockStatementTimeout)
	mustBePositive("ActorLockProbeInterval", t.ActorLockProbeInterval)
	mustBePositive("ActorLockConnectAttemptTimeout", t.ActorLockConnectAttemptTimeout)
	strictlyBelow("ActorHydrateTimeout > ActorLockStatementTimeout",
		"ActorLockStatementTimeout", t.ActorLockStatementTimeout, "ActorHydrateTimeout", t.ActorHydrateTimeout)
	strictlyBelow("TimerClaimDuration > ActorHydrateTimeout",
		"ActorHydrateTimeout", t.ActorHydrateTimeout, "TimerClaimDuration", t.TimerClaimDuration)
	strictlyBelow("ActorLockProbeInterval > ActorLockStatementTimeout",
		"ActorLockStatementTimeout", t.ActorLockStatementTimeout, "ActorLockProbeInterval", t.ActorLockProbeInterval)
	strictlyBelow("ActorLockProbeInterval > ActorLockConnectAttemptTimeout",
		"ActorLockConnectAttemptTimeout", t.ActorLockConnectAttemptTimeout, "ActorLockProbeInterval", t.ActorLockProbeInterval)

	// §2, §5.1: how long a new lock connection waits for the backend of the
	// one lost before it to end (ActorLockOrphanTerminateWait's own doc
	// comment). The server reads it as a bare number of milliseconds, where
	// 0 means not to wait at all, so a zero or negative value is refused,
	// and so is a fraction of a millisecond. It lies below the hydration
	// bound, with no margin.
	mustBePositive("ActorLockOrphanTerminateWait", t.ActorLockOrphanTerminateWait)
	if t.ActorLockOrphanTerminateWait > 0 && t.ActorLockOrphanTerminateWait%time.Millisecond != 0 {
		errs = append(errs, &TimeoutMustBeWholeMillisecondsError{Field: "ActorLockOrphanTerminateWait", Value: t.ActorLockOrphanTerminateWait})
	}
	strictlyBelow("ActorHydrateTimeout > ActorLockOrphanTerminateWait",
		"ActorLockOrphanTerminateWait", t.ActorLockOrphanTerminateWait, "ActorHydrateTimeout", t.ActorHydrateTimeout)

	// §2, §5.1: the lock connection's server keepalives (the
	// ActorLockServerKeepalive* fields' own doc comment). Each reaches the
	// server as a bare number, where 0 means the system default -- hours --
	// so a zero or negative value is refused, and so is a fraction of a
	// second in the two the server reads in whole seconds. The reap time
	// lies above one probe and its statement, and below TimerClaimDuration,
	// with no margin.
	mustBePositive("ActorLockServerKeepaliveIdle", t.ActorLockServerKeepaliveIdle)
	mustBePositive("ActorLockServerKeepaliveInterval", t.ActorLockServerKeepaliveInterval)
	countMustBePositive("ActorLockServerKeepaliveCount", t.ActorLockServerKeepaliveCount)
	mustBeWholeSeconds := func(field string, value time.Duration) {
		if value > 0 && value%time.Second != 0 {
			errs = append(errs, &TimeoutMustBeWholeSecondsError{Field: field, Value: value})
		}
	}
	mustBeWholeSeconds("ActorLockServerKeepaliveIdle", t.ActorLockServerKeepaliveIdle)
	mustBeWholeSeconds("ActorLockServerKeepaliveInterval", t.ActorLockServerKeepaliveInterval)
	strictlyBelow("ActorLockServerReapTime > ActorLockProbeInterval + ActorLockStatementTimeout",
		"ActorLockProbeInterval+ActorLockStatementTimeout", t.ActorLockProbeInterval+t.ActorLockStatementTimeout,
		"ActorLockServerReapTime", t.ActorLockServerReapTime())
	strictlyBelow("TimerClaimDuration > ActorLockServerReapTime",
		"ActorLockServerReapTime", t.ActorLockServerReapTime(), "TimerClaimDuration", t.TimerClaimDuration)

	// §8.1, §13.2: a click on a plan's Approve or Reject button splits
	// Slack's interactivity ack window between the decision and the reply
	// (SlackInteractivityReplyTimeout's own doc comment). A zero reply
	// budget would cancel every reply before it is sent, so it is refused.
	// The identity fetch is the decision's first step, so it lies strictly
	// inside the decision's share, with no margin: these values are
	// milliseconds apart, far below MinTimeoutMargin. The reply and the
	// decision fit the window by construction -- the decision's share is
	// the window less the reply's -- and this link keeps that share
	// positive whenever the identity fetch is.
	mustBePositive("SlackInteractivityReplyTimeout", t.SlackInteractivityReplyTimeout)
	strictlyBelow("SlackInteractivityAckTimeout - SlackInteractivityReplyTimeout > SlackInteractivityIdentityFetchTimeout",
		"SlackInteractivityIdentityFetchTimeout", t.SlackInteractivityIdentityFetchTimeout,
		"SlackInteractivityAckTimeout-SlackInteractivityReplyTimeout", t.SlackInteractivityDecisionTimeout())

	// §13.2: the installation's own workspace is learned by one auth.test
	// call on its own budget, which a profile-email attempt waits on but
	// never bounds. It must outlast either attempt's budget, or it fails at
	// the very latency the attempt tolerates and is never learned -- every
	// Slack email then reads as unverified. See
	// SlackInstallationTeamLookupTimeout's own doc comment.
	strictlyBelow("SlackInstallationTeamLookupTimeout > IdentityEmailFetchTimeout",
		"IdentityEmailFetchTimeout", t.IdentityEmailFetchTimeout,
		"SlackInstallationTeamLookupTimeout", t.SlackInstallationTeamLookupTimeout)
	strictlyBelow("SlackInstallationTeamLookupTimeout > SlackInteractivityIdentityFetchTimeout",
		"SlackInteractivityIdentityFetchTimeout", t.SlackInteractivityIdentityFetchTimeout,
		"SlackInstallationTeamLookupTimeout", t.SlackInstallationTeamLookupTimeout)

	// §13.2: an identity's verified email counts as evidence only while it
	// was confirmed within IdentityEmailEvidenceMaxAge. A zero or negative
	// age matches nothing, and an age no longer than a sign-in session
	// would let the evidence of someone who keeps using the web app lapse
	// before they next sign in. See IdentityEmailEvidenceMaxAge's own doc
	// comment.
	mustBePositive("IdentityEmailEvidenceMaxAge", t.IdentityEmailEvidenceMaxAge)
	check("IdentityEmailEvidenceMaxAge > UserSessionTTL",
		"IdentityEmailEvidenceMaxAge", t.IdentityEmailEvidenceMaxAge, "UserSessionTTL", t.UserSessionTTL)

	// U1 audit fix, HIGH (confirmed finding: "the total budget is smaller
	// than the retry chain it contains"). Derived from the SAME three
	// fields the retry chain it must contain is built from
	// (RetryWorstCaseSleep(MaxAttempts, RetryBaseDelay, RetryMaxDelay)),
	// never an independently-chosen literal -- see
	// AutomationDispatchTotalBudget's own doc comment (above) for the full
	// "why" this specific floor (list call + one matching automation's own
	// full retry chain, with one more single-call worst case of margin) is
	// the smallest one that still guarantees the FIRST matching automation
	// in any delivery is never starved of its own full attempt count by
	// ANOTHER matching automation ahead of it in the same delivery's loop
	// -- see that same doc comment's own "W1 audit fix" section for what
	// this floor deliberately does NOT cover (a call's own execution
	// latency, as opposed to the sleep RetryWorstCaseSleep sums, is
	// unbounded by anything this field or this Validate check enforces;
	// confirmed HIGH finding, W1). Deliberately NOT run through the shared check() helper above: that helper's
	// MinTimeoutMargin (30s) is calibrated for THIS file's slower
	// "provider cap / cold start" scale and would require an
	// AutomationDispatchTotalBudget upward of 30 SECONDS to pass --
	// directly contradicting this field's own doc comment ("a small
	// fraction of GitHub's ~10s delivery timeout").
	if perCall := RetryWorstCaseSleep(t.AutomationDispatchMaxAttempts, t.AutomationDispatchRetryBaseDelay, t.AutomationDispatchRetryMaxDelay); t.AutomationDispatchTotalBudget < 4*perCall {
		errs = append(errs, &TimeoutInvariantError{
			Chain:          "AutomationDispatchTotalBudget > list call + one matching automation's own full retry chain (throttle + create), with margin",
			LesserField:    "3×RetryWorstCaseSleep(AutomationDispatchMaxAttempts, AutomationDispatchRetryBaseDelay, AutomationDispatchRetryMaxDelay)",
			LesserValue:    3 * perCall,
			GreaterField:   "AutomationDispatchTotalBudget",
			GreaterValue:   t.AutomationDispatchTotalBudget,
			RequiredMargin: perCall,
		})
	}

	// §35.2: each kind's sandbox lifetime. The deadline stamped from it
	// must not be later than the provider's own, and nothing tells the
	// provider a lifetime, so it lies at or below ProviderHardCap, with no
	// margin -- equal is the shipped value. It is the first term of §5.4's
	// chain for a turn on a fresh sandbox of that kind, so it lies above
	// SupervisorTurnCap and above FirstConnectBudget plus
	// BootEvidenceFallback by MinTimeoutMargin, as ProviderHardCap does.
	// The row persists it in whole seconds (lifetime_seconds). See
	// SandboxLifetime's doc comment.
	notAbove := func(chain, lesserField string, lesser time.Duration, greaterField string, greater time.Duration) {
		if lesser > greater {
			errs = append(errs, &TimeoutInvariantError{
				Chain:        chain,
				LesserField:  lesserField,
				LesserValue:  lesser,
				GreaterField: greaterField,
				GreaterValue: greater,
			})
		}
	}
	for _, kind := range sandbox.AllLifetimeKinds() {
		field := "SandboxLifetimeFor(" + string(kind) + ")"
		lifetime := t.SandboxLifetimeFor(kind)
		mustBePositive(field, lifetime)
		mustBeWholeSeconds(field, lifetime)
		notAbove("ProviderHardCap >= "+field,
			field, lifetime, "ProviderHardCap", t.ProviderHardCap)
		check(field+" > SupervisorTurnCap",
			field, lifetime, "SupervisorTurnCap", t.SupervisorTurnCap)
		check(field+" > FirstConnectBudget + BootEvidenceFallback",
			field, lifetime, "FirstConnectBudget+BootEvidenceFallback", t.FirstConnectBudget+t.BootEvidenceFallback)
	}

	// §35.3: the pre-dispatch runway gate. The snapshot wait outlasts an
	// idle agent's answer to the snapshot command; the floor outlasts an
	// open delivery and then that wait, and so does each kind's threshold,
	// the floor or a sixth of the kind's lifetime, whichever is less
	// (sandbox.RotationThreshold, the gate's own); and each kind's lifetime
	// outlasts its threshold and the slowest boot allowed, so a
	// replacement starts above its own threshold. See
	// RotationRunwayFloor's and RotationSnapshotWait's doc comments.
	mustBePositive("RotationSnapshotWait", t.RotationSnapshotWait)
	mustBePositive("RotationRunwayFloor", t.RotationRunwayFloor)
	check("RotationSnapshotWait > SnapshotMintTimeout + SandboxCommandSendTimeout",
		"RotationSnapshotWait", t.RotationSnapshotWait,
		"SnapshotMintTimeout+SandboxCommandSendTimeout", t.SnapshotMintTimeout+t.SandboxCommandSendTimeout)
	// A snapshot that is not a rotation's holds a pending turn for
	// SnapshotReportWait before its silence is read: longer than an idle
	// agent's answer. See SnapshotReportWait's doc comment.
	mustBePositive("SnapshotReportWait", t.SnapshotReportWait)
	check("SnapshotReportWait > SnapshotMintTimeout + SandboxCommandSendTimeout",
		"SnapshotReportWait", t.SnapshotReportWait,
		"SnapshotMintTimeout+SandboxCommandSendTimeout", t.SnapshotMintTimeout+t.SandboxCommandSendTimeout)
	check("RotationRunwayFloor > MCPStatusDeliveryWindow + RotationSnapshotWait",
		"RotationRunwayFloor", t.RotationRunwayFloor,
		"MCPStatusDeliveryWindow+RotationSnapshotWait", t.MCPStatusDeliveryWindow+t.RotationSnapshotWait)
	for _, kind := range sandbox.AllLifetimeKinds() {
		lifetimeField := "SandboxLifetimeFor(" + string(kind) + ")"
		thresholdField := "RotationThreshold(" + string(kind) + ")"
		lifetime := t.SandboxLifetimeFor(kind)
		threshold := sandbox.RotationThreshold(t.RotationRunwayFloor, lifetime)
		check(thresholdField+" > MCPStatusDeliveryWindow + RotationSnapshotWait",
			thresholdField, threshold,
			"MCPStatusDeliveryWindow+RotationSnapshotWait", t.MCPStatusDeliveryWindow+t.RotationSnapshotWait)
		check(lifetimeField+" > "+thresholdField+" + FirstConnectBudget + BootEvidenceFallback",
			lifetimeField, lifetime,
			thresholdField+"+FirstConnectBudget+BootEvidenceFallback", threshold+t.FirstConnectBudget+t.BootEvidenceFallback)
	}

	// §6.2's client socket. A ws-token minted right before dialling must
	// not expire while the server may still wait for its subscribe frame,
	// or a client that mints, dials and subscribes on time is refused
	// 4002. See WSTokenTTL's doc comment.
	check("WSTokenTTL > ClientSubscribeTimeout",
		"WSTokenTTL", t.WSTokenTTL, "ClientSubscribeTimeout", t.ClientSubscribeTimeout)
	// The open socket's read re-check runs on a time.NewTicker, which
	// panics at an interval of zero or less: inside a per-connection
	// goroutine, at the first subscribe. Not the vacuous-at-zero window the
	// mustBePositive block above is about, but a positive interval is the
	// same assertion, made here so a bad value fails at startup instead.
	// See ClientWSAccessRecheckInterval's doc comment.
	mustBePositive("ClientWSAccessRecheckInterval", t.ClientWSAccessRecheckInterval)

	return errors.Join(errs...)
}

// TimeoutMustBePositiveError reports a Timeouts field that Validate
// requires to be strictly positive -- U2 audit fix's own distinct error
// type from TimeoutInvariantError above: this is not a broken relationship
// between two fields, it is one field whose OWN zero value silently
// disables or unbounds whatever it governs (see the specific field's own
// doc comment for which vacuous-at-zero comparison that is, in each case).
type TimeoutMustBePositiveError struct {
	Field string
	Value time.Duration
}

func (e *TimeoutMustBePositiveError) Error() string {
	return fmt.Sprintf(
		"timeout invariant violated: %s=%s, want > 0 -- the zero value silently disables or unbounds the control this field governs, see that field's own doc comment",
		e.Field, e.Value,
	)
}

// TimeoutMustBeWholeSecondsError reports a positive Timeouts field that
// reaches a setting counted in whole seconds and carries a fraction of one:
// the fraction would be dropped on the way, and below one second the whole
// value with it (see that field's own doc comment).
type TimeoutMustBeWholeSecondsError struct {
	Field string
	Value time.Duration
}

func (e *TimeoutMustBeWholeSecondsError) Error() string {
	return fmt.Sprintf(
		"timeout invariant violated: %s=%s, want a whole number of seconds -- see that field's own doc comment",
		e.Field, e.Value,
	)
}

// TimeoutMustBeWholeMillisecondsError is TimeoutMustBeWholeSecondsError for
// a setting counted in whole milliseconds.
type TimeoutMustBeWholeMillisecondsError struct {
	Field string
	Value time.Duration
}

func (e *TimeoutMustBeWholeMillisecondsError) Error() string {
	return fmt.Sprintf(
		"timeout invariant violated: %s=%s, want a whole number of milliseconds -- see that field's own doc comment",
		e.Field, e.Value,
	)
}

// CountMustBePositiveError reports a count field of Timeouts -- one kept
// beside the interval it paces -- that Validate requires to be at least 1.
type CountMustBePositiveError struct {
	Field string
	Value int
}

func (e *CountMustBePositiveError) Error() string {
	return fmt.Sprintf("timeout invariant violated: %s=%d, want >= 1 -- see that field's own doc comment", e.Field, e.Value)
}

// CountInvariantError reports one broken ordering between two count fields
// of Timeouts -- caps that nest, so the lesser may equal the greater but
// never exceed it (e.g. "MCPWaitMaxConcurrentPerUser >=
// MCPWaitMaxConcurrentPerKey").
type CountInvariantError struct {
	// Chain names the ordering, greater field first.
	Chain string

	LesserField  string
	LesserValue  int
	GreaterField string
	GreaterValue int
}

func (e *CountInvariantError) Error() string {
	return fmt.Sprintf(
		"timeout invariant violated (%s): %s=%d is above %s=%d -- see those fields' own doc comments",
		e.Chain, e.LesserField, e.LesserValue, e.GreaterField, e.GreaterValue,
	)
}

// SecondsToDuration converts a raw whole-seconds count -- e.g. an OAuth
// response's own interval/expires_in field (chatgptoauth), or a stored
// *_seconds database column (chatgpt_link_attempts.interval_seconds) --
// into a time.Duration. §8.8 ("models: Codex via ChatGPT-account OAuth")
// introduces the first callers that need to turn a plain wire/storage
// integer into a Duration outside this package; this helper exists so
// those callers never spell out time.Second themselves, which
// notimeliteral (§5.4/§11) forbids everywhere but here and _test.go files.
func SecondsToDuration[T ~int | ~int32 | ~int64](seconds T) time.Duration {
	return time.Duration(seconds) * time.Second
}

// MicrosecondsToDuration converts a raw count of microseconds -- the
// database's own precision, as the session guard's read sums a window's
// agent time (GetSessionGuardFacts' window_active_us) -- into a
// time.Duration, so its caller never spells out time.Microsecond, which
// notimeliteral forbids outside this file.
func MicrosecondsToDuration(microseconds int64) time.Duration {
	return time.Duration(microseconds) * time.Microsecond
}

// DurationToSeconds is SecondsToDuration's own inverse, truncating toward
// zero -- e.g. for storing a time.Duration back into a database column
// typed as a raw integer seconds count.
func DurationToSeconds(d time.Duration) int32 {
	return int32(d / time.Second)
}
