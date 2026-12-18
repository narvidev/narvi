// Package turnguard is the application half of the session guard
// (internal/domain/sessionguard, technical plan §40.1): it reads a
// session's facts in the caller's transaction, under the session's row
// lock, asks the domain's Decide, and records a refusal -- one persisted
// warning per crossing and, when that warning is new, one outbox notice.
//
// It is the only caller of sessionguard.Decide outside the domain package
// (a source scan beside postgres's turn_insert_test.go keeps it so), and so
// the only place an Admission for an existing session is minted. Every
// turn production code creates passes it: createTurnLocked and the plan
// approval (internal/adapters/inbound/httpapi), the workflow engine's
// advance and a person's revision (internal/app/workflowengine), the
// automatic re-review and an owed review request's re-run
// (internal/app/sessionactor), the release composition review
// (internal/app/releasereview); and the session actor asks it again for
// every queued turn about to be dispatched. The first turn of a session
// created in the same transaction is admitted by
// sessionguard.AdmitNewSession instead.
//
// The cap applies to every turn on the session regardless of who asked for
// it -- §40.1's inversion of §24.6: a person's prompt, a plan approval and
// the review button are refused like every automatic producer, and the
// human's remedy is the audited raise of the cap, never a bypass.
//
// The no-progress budget (technical plan §40.3's amendment) is the guard's
// second reason, and it does read who asked: a session whose turns since its
// last observable progress reached the deployment's budget of turns, agent
// time or priced spend (platform.Timeouts.NoProgressBudget) is refused every
// automatic producer, every turn an MCP client drives and every queued
// turn's dispatch, and admits a person's act, which opens a new window. A
// refusal for it takes every path a cap refusal takes, with its own text.
//
// Admitting a person's act is also one of the three signals of observable
// progress (technical plan §40.3's amendment): the guard records it on the
// session, in the act's own transaction, as the start of the session's
// no-progress window (Guard.Admit).
//
// Its two bounds are counted once per session (technical plan §33.6): an
// admission records the bounds it evaluated in the caller's transaction
// (admit), a refusal where every refusal is recorded (Bound.record), each
// in a savepoint, so a record that fails changes nothing the guard answers
// or writes.
package turnguard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/guardcount"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/guard"
	"github.com/narvidev/narvi/internal/domain/reposource"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
	"github.com/narvidev/narvi/internal/platform"
)

// Stage is where a refusal was made: the stage attribute of
// session_guard_refused_total.
type Stage string

// The stages, one a site that asks the guard.
const (
	// StageCreate: createTurnLocked, every person's and bot's new turn.
	StageCreate Stage = "create"
	// StagePlanApproval: approving a plan, which creates its
	// implementation turn.
	StagePlanApproval Stage = "plan_approval"
	// StageWorkflowAdvance: the workflow engine's next attempt, by its own
	// advance or a person's decision.
	StageWorkflowAdvance Stage = "workflow_advance"
	// StageAutoRetrigger: the automatic re-review's debounce firing.
	StageAutoRetrigger Stage = "auto_retrigger"
	// StageOwedRequest: an owed review request's re-run.
	StageOwedRequest Stage = "owed_request"
	// StageComposition: the release composition review.
	StageComposition Stage = "composition"
	// StageDispatch: a queued turn about to be dispatched.
	StageDispatch Stage = "dispatch"
	// StageArtifactReminder: the follow-up that reminds a turn which
	// completed without its mandated artifact (technical plan §36.2).
	StageArtifactReminder Stage = "artifact_reminder"
	// StageModelProbe: a probe session's turns beyond its first, created
	// with it (technical plan §45.3, internal/app/modelprobe).
	StageModelProbe Stage = "model_probe"
)

// meterName is this package's OTel meter.
const meterName = "narvi/turnguard"

// refusedTotal is session_guard_refused_total, resolved lazily: the guard
// is built in several places (the control plane's composition root, the
// session actor's registry, tests), and one instrument serves them all.
var refusedTotal = sync.OnceValue(func() metric.Int64Counter {
	c, err := otel.Meter(meterName).Int64Counter(
		"session_guard_refused_total",
		metric.WithDescription("Count of every turn the session guard refused (technical plan §40.1): a new turn not created, or a queued turn ended before its dispatch, because the session reached its spend cap, or ran its budget of work with no observable progress (§40.3's amendment). Tagged by reason (\"spend_cap\", \"no_progress\"), by stage -- \"create\" (a person's or bot's new turn, createTurnLocked), \"plan_approval\", \"workflow_advance\", \"auto_retrigger\", \"owed_request\", \"composition\" (the release composition review), \"artifact_reminder\" (the follow-up reminding a turn that completed without its mandated artifact, the backstop then applying), \"model_probe\" (a probe session's turns beyond its first, created with it) and \"dispatch\" (a queued turn ended as it was about to be dispatched, counted once a dispatch evaluation however many queued turns it ended) -- and by the session's spawn_source. Every refusal of one crossing is counted, while the session records one warning and sends one notice for it. A guard read that failed is never counted: it is not a refusal."),
		metric.WithUnit("{refusal}"),
	)
	if err != nil {
		platform.Logger(context.Background()).Error("turnguard: construct session_guard_refused_total counter failed", "error", err)
	}
	return c
})

// countRefusal adds one to session_guard_refused_total.
func countRefusal(ctx context.Context, r *sessionguard.Refusal, stage Stage, spawnSource string) {
	c := refusedTotal()
	if c == nil {
		return
	}
	c.Add(ctx, 1, metric.WithAttributes(
		attribute.String("reason", string(r.Reason)),
		attribute.String("stage", string(stage)),
		attribute.String("spawn_source", spawnSource),
	))
}

// Guard reads a session's facts and decides; built once, on the pool, and
// bound to a caller's transaction for each use.
type Guard struct {
	pool        *pgxpool.Pool
	sessions    *postgres.SessionStore
	facts       *postgres.SessionGuardStore
	sandboxes   *postgres.SandboxStore
	events      *postgres.EventStore
	slack       *postgres.SlackThreadSessionStore
	linear      *postgres.LinearAgentSessionStore
	github      *postgres.GitHubPRSessionStore
	outbox      *postgres.OutboxStore
	broadcaster ports.EventBroadcaster
	// noticeHold is how long a refusal's notice is held for the caller's
	// own reply on the session's channel (AnsweredOnChannel).
	noticeHold time.Duration
	// budget is the no-progress budget Decide compares a session's window
	// against (platform.Timeouts.NoProgressBudget).
	budget sessionguard.NoProgressBudget
	// guardCount records the bounds each decision evaluated, once per
	// session (technical plan §33.6); nil records nothing.
	guardCount *guardcount.Recorder
}

// New builds a Guard on pool. broadcaster delivers the warning
// RecordRefusal records to the session's live subscribers; nil delivers it
// to nobody, and the warning is still stored. platformShadow is the
// deployment's shadow flag, which the outbox store needs to suppress a
// customer-visible notice in shadow (postgres.NewOutboxStore).
func New(pool *pgxpool.Pool, broadcaster ports.EventBroadcaster, platformShadow bool) *Guard {
	return &Guard{
		pool:        pool,
		sessions:    postgres.NewSessionStore(pool),
		facts:       postgres.NewSessionGuardStore(pool),
		sandboxes:   postgres.NewSandboxStore(pool),
		events:      postgres.NewEventStore(pool),
		slack:       postgres.NewSlackThreadSessionStore(pool),
		linear:      postgres.NewLinearAgentSessionStore(pool),
		github:      postgres.NewGitHubPRSessionStore(pool),
		outbox:      postgres.NewOutboxStore(pool, platformShadow),
		broadcaster: broadcaster,
		noticeHold:  platform.DefaultTimeouts().SessionGuardNoticeHold,
		budget:      platform.DefaultTimeouts().NoProgressBudget(),
	}
}

// WithNoticeHold sets how long g holds a refusal's notice while the caller
// replies on the session's own channel (AnsweredOnChannel) -- the
// deployment's platform.Timeouts.SessionGuardNoticeHold -- and returns g.
// A Guard built by New holds it for the default.
func (g *Guard) WithNoticeHold(hold time.Duration) *Guard {
	if g != nil {
		g.noticeHold = hold
	}
	return g
}

// WithNoProgressBudget sets the no-progress budget g compares a session's
// window against -- the deployment's platform.Timeouts.NoProgressBudget --
// and returns g. A Guard built by New compares against the default.
func (g *Guard) WithNoProgressBudget(budget sessionguard.NoProgressBudget) *Guard {
	if g != nil {
		g.budget = budget
	}
	return g
}

// WithGuardCount sets the recorder g counts its bounds through, once per
// session, under the host turn_admitted (technical plan §33.6), and
// returns g. A Guard built by New counts nothing; nil counts nothing.
func (g *Guard) WithGuardCount(r *guardcount.Recorder) *Guard {
	if g != nil {
		g.guardCount = r
	}
	return g
}

// ErrNoGuard is the answer of a nil Guard: no admission without a guard.
var ErrNoGuard = errors.New("turnguard: no session guard is configured")

// Admit is the guard's decision for one turn of sessionID, read in tx: the
// caller's transaction, which must already hold the session's row lock
// (SessionStore.GetActorEpochForUpdate) -- every actor transaction takes it
// first, and every turn insert on an existing session takes it too, so a
// step cost committed before the lock is read here and one written after it
// waits. It reads the session row, resolves the repositories its clone
// URLs name, reads the facts (postgres.SessionGuardStore.Facts) and asks
// sessionguard.Decide, with g's no-progress budget, which binds every origin
// but a person's act. A refusal is counted under stage; a read that failed
// is returned as an error, never as a refusal and never as an admission.
// pgx.ErrNoRows when the session is gone.
//
// It writes one thing: when it admits a person's act (OriginPerson,
// sessionguard.MarksProgress), it records the session's resumption by a
// person (sessionguard.ProgressPersonResumed) in tx, so the session's
// no-progress window opens again (technical plan §40.3's amendment). A
// refused act marks nothing, and a caller that rolls tx back rolls the
// mark back with it. An automatic producer, a turn an MCP client drives and
// a queued turn's dispatch never mark (the owner, 2026-12-14). A mark that
// failed is an error, as a read that failed is. A session with unpriced
// spend is told so by Bound.Admit, which every turn passes at its dispatch,
// and by the step that records a turn's first unpriced step
// (Bound.NoteUnpricedSpend).
func (g *Guard) Admit(ctx context.Context, tx pgx.Tx, sessionID pgtype.UUID, origin sessionguard.Origin, stage Stage) (sessionguard.Admission, *sessionguard.Refusal, error) {
	_, _, admission, refusal, err := g.admit(ctx, tx, sessionID, origin, stage)
	return admission, refusal, err
}

// readFacts reads sessionID's row and the guard's facts about it in tx.
func (g *Guard) readFacts(ctx context.Context, tx pgx.Tx, sessionID pgtype.UUID) (sqlcgen.Session, sessionguard.Facts, error) {
	sessionRow, err := g.sessions.WithTx(tx).Get(ctx, sessionID)
	if err != nil {
		return sqlcgen.Session{}, sessionguard.Facts{}, fmt.Errorf("turnguard: read the session: %w", err)
	}
	facts, err := g.facts.WithTx(tx).Facts(ctx, sessionID, RepoFullNames(ctx, sessionRow))
	if err != nil {
		return sqlcgen.Session{}, sessionguard.Facts{}, fmt.Errorf("turnguard: read the session's spend and caps: %w", err)
	}
	return sessionRow, facts, nil
}

// admit is Admit, returning also the session row and the facts it decided
// on, for Bound.Admit's warning.
func (g *Guard) admit(ctx context.Context, tx pgx.Tx, sessionID pgtype.UUID, origin sessionguard.Origin, stage Stage) (sqlcgen.Session, sessionguard.Facts, sessionguard.Admission, *sessionguard.Refusal, error) {
	if g == nil {
		return sqlcgen.Session{}, sessionguard.Facts{}, sessionguard.Admission{}, nil, ErrNoGuard
	}
	sessionRow, facts, err := g.readFacts(ctx, tx, sessionID)
	if err != nil {
		return sqlcgen.Session{}, sessionguard.Facts{}, sessionguard.Admission{}, nil, err
	}
	admission, refusal := sessionguard.Decide(facts, origin, g.budget)
	if refusal != nil {
		countRefusal(ctx, refusal, stage, string(sessionRow.SpawnSource))
		logRefusal(ctx, "turnguard: a turn was refused", sessionID, refusal,
			"stage", string(stage), "origin", origin.String())
		return sessionRow, facts, admission, refusal, nil
	}
	if sessionguard.MarksProgress(origin) {
		if err := g.sessions.WithTx(tx).MarkSessionProgress(ctx, sessionID, sessionguard.ProgressPersonResumed); err != nil {
			return sqlcgen.Session{}, sessionguard.Facts{}, sessionguard.Admission{}, nil, fmt.Errorf("turnguard: record a person's resumption of the session: %w", err)
		}
	}
	// §33.6: the bounds Decide evaluated for this admission, recorded once
	// per session in tx -- in a savepoint of it, so a record that fails
	// rolls back alone and the admission stands -- and counted right after,
	// tx's commit being its caller's: a caller that then rolls tx back
	// leaves the counters ahead of the record by this case. A refusal is
	// recorded where every refusal path records it (Bound.record), since a
	// refusing transaction is often rolled back.
	g.guardCount.Record(ctx, tx, guard.HostTurnAdmitted, guard.SessionSubject(sessionID.String()), guard.SessionBoundOutcomes(facts, origin, nil)).Count(ctx)
	return sessionRow, facts, admission, refusal, nil
}

// logRefusal logs r under msg, naming its reason and what it compared: the
// spend and the cap for the cap, the window and the quantities reached for
// the no-progress budget. attrs are the caller's own.
func logRefusal(ctx context.Context, msg string, sessionID pgtype.UUID, r *sessionguard.Refusal, attrs ...any) {
	attrs = append([]any{"session_id", sessionID.String(), "reason", string(r.Reason)}, attrs...)
	switch r.Reason {
	case sessionguard.ReasonNoProgress:
		attrs = append(attrs, "window_start", r.Window.Start, "window_kind", string(r.Window.Kind),
			"window_turns", r.Window.Turns, "window_active", r.Window.Active.String(), "window_spent_usd", r.Window.Spent.String(),
			"exceeded", fmt.Sprint(r.Exceeded))
	default:
		attrs = append(attrs, "spent_usd", r.Spent.String(), "cap_usd", r.Cap.String(),
			"cap_source", r.Source.Kind, "cap_source_name", r.Source.Name, "unpriced", r.Unpriced)
	}
	platform.Logger(ctx).Info(msg+": "+RefusalSummary(r), attrs...)
}

// RefusalSummary is a short clause naming why r refused, for a log line:
// "the session has reached its spend cap" or "the session has run its
// budget of work with no observable progress".
func RefusalSummary(r *sessionguard.Refusal) string {
	switch r.Reason {
	case sessionguard.ReasonSpendCap:
		return "the session has reached its spend cap"
	case sessionguard.ReasonNoProgress:
		return "the session has run its budget of work with no observable progress"
	default:
		return "the session guard refused it (" + string(r.Reason) + ")"
	}
}

// Admitter is the admission postgres.LockedTurnCreator.CreateLockedTurn
// runs in its own transaction, after the session's row lock: Admit for
// sessionID, with a refusal returned as its error.
func (g *Guard) Admitter(sessionID pgtype.UUID, origin sessionguard.Origin, stage Stage) postgres.TurnAdmit {
	return func(ctx context.Context, tx pgx.Tx) (sessionguard.Admission, error) {
		admission, refusal, err := g.Admit(ctx, tx, sessionID, origin, stage)
		if err != nil {
			return sessionguard.Admission{}, err
		}
		if refusal != nil {
			return sessionguard.Admission{}, refusal
		}
		return admission, nil
	}
}

// RepoFullNames is the owner/name of every repository sessionRow's clone
// URLs name, resolved as the rollout and entitlement re-checks resolve
// them (reposource.CheckRepoHost, then ParseOwnerRepo): a URL that resolves
// to no trusted owner/repo can match no cap and is skipped. A malformed
// repos column contributes no names, and the session's pull-request claims
// are still read beside them (GetSessionGuardFacts).
func RepoFullNames(ctx context.Context, sessionRow sqlcgen.Session) []string {
	var repos []struct {
		URL string `json:"url"`
	}
	if len(sessionRow.Repos) > 0 {
		if err := json.Unmarshal(sessionRow.Repos, &repos); err != nil {
			platform.Logger(ctx).Warn("turnguard: unmarshal session repos failed; reading the session's pull-request claims only",
				"session_id", sessionRow.ID.String(), "error", err)
			repos = nil
		}
	}
	names := make([]string, 0, len(repos))
	for _, r := range repos {
		if err := reposource.CheckRepoHost(r.URL, ports.SupportedSourceControlHosts()...); err != nil {
			continue
		}
		owner, name, err := reposource.ParseOwnerRepo(r.URL)
		if err != nil {
			continue
		}
		names = append(names, owner+"/"+name)
	}
	return names
}

// OriginForRequest is the origin of a turn a request asks for: a person's
// act when an authenticated person asked (actorUserID valid) and not
// through an MCP client's grant; automatic otherwise -- a bot-attributed
// caller, or an MCP-driven one.
func OriginForRequest(ctx context.Context, actorUserID pgtype.UUID) sessionguard.Origin {
	if !actorUserID.Valid {
		return sessionguard.OriginAutomatic
	}
	if _, ok := platform.MCPGrantFromContext(ctx); ok {
		return sessionguard.OriginAutomatic
	}
	return sessionguard.OriginPerson
}
