// Package modelprobe runs the probe of a model an administrator added in
// Settings beside pi's generated catalogue (technical plan §45.3): the
// proof that pi runs the model, at its declared efforts, and prices its
// steps from the prices the row declares. A model is active at a pin
// only once a probe of its current revision, run at that pin, passed
// (internal/domain/addedmodel.Status); nothing stores "active".
//
// Each replica runs one Runner, a pump every AddedModelProbePumpInterval
// (PumpOnce), in three passes:
//
//   - The reconciler queues the automatic probes of its pin: a row whose
//     revision passed a probe at another pin and has none at this one
//     (runtime_changed: the runtime this binary pins moved since), and a
//     row whose latest probe at this pin was inconclusive, fewer than
//     AddedModelProbeMaxInconclusive in a row, not before
//     AddedModelProbeInconclusiveBackoff after it (retry). Every
//     replica's insert of the same probe is one probe: at most one is
//     queued or running per revision and pin (the open index).
//   - The claim takes the queued probes of its pin past their not_before
//     (FOR UPDATE SKIP LOCKED) and reads the autonomy freeze (technical
//     plan §40.2) when one is automatic: frozen, every automatic probe
//     stays queued, a skip recorded; an administrator's (added, edited,
//     requested) is a person's act and starts. Each probe starts in one
//     transaction under its model's row lock: a probe the row no longer
//     wants (a newer revision, retired, listed by the generated
//     catalogue, unpriced, awaiting a confirmation) is superseded; a
//     probe repository that resolves no deployment credential of a kind
//     pi accepts for the provider fails no_deployment_credential, and one
//     this deployment does not serve fails repository_refused, both with
//     no session; otherwise the probe session is created through the
//     core every session is (httpapi.CreateSessionOnTx), with no creator
//     -- so it resolves deployment credentials only, never a person's --
//     on pi, in the row's probe repository, with one turn per declared
//     effort, and the probe is running.
//   - Each running probe, whichever pin started it, is read: once every
//     probe turn ended, or past AddedModelProbeDeadline (inconclusive,
//     deadline), its verdict is computed from persisted facts alone
//     (addedmodel.ProbeVerdict over each turn's status, cost rows, tool
//     calls and end), written with one audit_log row with no actor
//     (added_model.probe_verdict), and the session is stopped through
//     the system stop path.
//
// The session actor admits a probe session's turn on its probed model
// while the probe runs, and gives its prompt the model's models-file
// entry (internal/app/sessionactor's probegate.go). Probe sessions load
// no skills: no session does in this release.
package modelprobe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/inbound/httpapi"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/auditlog"
	"github.com/narvidev/narvi/internal/app/autonomy"
	"github.com/narvidev/narvi/internal/app/credentialscope"
	"github.com/narvidev/narvi/internal/app/turnguard"
	"github.com/narvidev/narvi/internal/domain/addedmodel"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	domainautonomy "github.com/narvidev/narvi/internal/domain/autonomy"
	"github.com/narvidev/narvi/internal/domain/providercredential"
	"github.com/narvidev/narvi/internal/domain/reposource"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
	"github.com/narvidev/narvi/internal/domain/turn"
	"github.com/narvidev/narvi/internal/platform"
)

// The probe turns' prompts. The verdict never reads the answer's text.
const (
	// FirstPrompt is the first turn's, at the default effort: one
	// read-only tool call, then a one-word answer.
	FirstPrompt = "This is an automatic check that this model runs. Make exactly one read-only tool call that lists the top-level entries of this repository, change nothing, then answer with the single word PROBE-OK."
	// OtherPrompt is every other turn's: a one-word answer.
	OtherPrompt = "This is an automatic check that this model runs at this effort. Answer with the single word PROBE-OK, and make no tool call."
)

// The audit_log names of a probe's verdict, resource added_model/<id>.
const (
	auditActionProbeVerdict = "added_model.probe_verdict"
	auditResourceAddedModel = "added_model"
)

// claimBatch is how many queued probes one tick starts at most.
const claimBatch = 10

// Deps is what a Runner reads and writes.
type Deps struct {
	Pool         *pgxpool.Pool
	Models       *postgres.AddedModelStore
	Probes       *postgres.AddedModelProbeStore
	Sessions     *postgres.SessionStore
	Turns        *postgres.TurnStore
	Events       *postgres.EventStore
	Environments *postgres.EnvironmentStore
	AuditLog     *postgres.AuditLogStore
	RepoSettings *postgres.RepoSettingsStore
	PRSessions   *postgres.GitHubPRSessionStore
	// ProviderCredentials is what a probe repository's credentials are
	// resolved through, as an automation run's launch check does.
	ProviderCredentials credentialscope.CandidateLister
	// Autonomy reads the freeze for an automatic probe.
	Autonomy *autonomy.Gate
	// Guard admits a probe session's turns beyond its first.
	Guard *turnguard.Guard
	// Stop is the system stop path's wiring (httpapi.RequestSystemStop).
	Stop httpapi.StopSessionDeps
	// Dispatch asks a created session's actor to plan its dispatch, after
	// the commit (httpapi.TriggerDispatch); nil leaves it to the dispatch
	// timer the turn armed.
	Dispatch func(ctx context.Context, sessionID pgtype.UUID)
	// Generated is this binary's generated catalogue
	// (modelcatalog.PiFloor), Pin the pi version it pins (piruntime.Pin).
	Generated addedmodel.Catalogue
	Pin       string
	// PiCapabilities is pi's declaration, which names the credential
	// kinds it accepts for each provider.
	PiCapabilities agentruntime.Capabilities
	Timeouts       platform.Timeouts
	RolloutMode    platform.RolloutMode
	// Now is the clock a running probe's deadline is read on; time.Now
	// when nil.
	Now func() time.Time
}

// Runner is one replica's probe runner.
type Runner struct {
	d    Deps
	gate *autonomy.Gate
}

// New builds a Runner, refusing Deps that miss a store, the freeze, the
// guard or the pin.
func New(d Deps) (*Runner, error) {
	switch {
	case d.Pool == nil || d.Models == nil || d.Probes == nil || d.Sessions == nil || d.Turns == nil || d.Events == nil ||
		d.Environments == nil || d.AuditLog == nil || d.RepoSettings == nil || d.PRSessions == nil || d.ProviderCredentials == nil:
		return nil, errors.New("modelprobe: a store is missing")
	case d.Autonomy == nil:
		return nil, errors.New("modelprobe: the autonomy freeze is missing")
	case d.Guard == nil:
		return nil, errors.New("modelprobe: the session guard is missing")
	case d.Pin == "":
		return nil, errors.New("modelprobe: the pi pin is missing")
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Runner{d: d, gate: d.Autonomy}, nil
}

// Run runs PumpOnce every AddedModelProbePumpInterval until ctx ends.
func (r *Runner) Run(ctx context.Context) error {
	ticker := time.NewTicker(r.d.Timeouts.AddedModelProbePumpInterval)
	defer ticker.Stop()
	ticks := platform.StartWorkerTicks(ctx, platform.WorkerModelProbe)
	tick := func() {
		err := r.PumpOnce(ctx)
		if err != nil && ctx.Err() == nil {
			platform.Logger(ctx).Error("modelprobe: probe tick failed", "error", err)
		}
		ticks.Count(ctx, err)
	}
	tick()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			tick()
		}
	}
}

// PumpOnce runs one tick: the reconciler, the claim and start of queued
// probes, then the read of running ones. One probe's failure is logged and
// isolated; the errors are returned joined.
func (r *Runner) PumpOnce(ctx context.Context) error {
	var errs []error
	if err := r.reconcile(ctx); err != nil {
		errs = append(errs, fmt.Errorf("reconcile: %w", err))
	}
	if err := r.startQueued(ctx); err != nil {
		errs = append(errs, fmt.Errorf("start: %w", err))
	}
	if err := r.evaluateRunning(ctx); err != nil {
		errs = append(errs, fmt.Errorf("evaluate: %w", err))
	}
	return errors.Join(errs...)
}

// statusInput is what addedmodel.Status reads of m at this runner's pin,
// probes being its current revision's.
func (r *Runner) statusInput(m sqlcgen.AddedModel, probes []sqlcgen.AddedModelProbe) (addedmodel.StatusInput, error) {
	row, err := postgres.AddedModelRow(m)
	if err != nil {
		return addedmodel.StatusInput{}, err
	}
	in := addedmodel.StatusInput{Row: row, Generated: r.d.Generated, Pin: r.d.Pin, MaxInconclusive: r.d.Timeouts.AddedModelProbeMaxInconclusive}
	for _, p := range probes {
		in.Probes = append(in.Probes, postgres.ProbeOf(p))
	}
	return in, nil
}

// reconcile queues, for every model not retired, the automatic probe of
// this pin addedmodel.AutomaticProbe asks for: runtime_changed at once,
// retry not before its backoff ends. A probe already queued or running at
// the revision and pin stands (Queue reports false), so every replica's
// reconciler queues one.
func (r *Runner) reconcile(ctx context.Context) error {
	models, err := r.d.Models.List(ctx)
	if err != nil {
		return fmt.Errorf("list the added models: %w", err)
	}
	probes, err := r.d.Probes.ListCurrent(ctx)
	if err != nil {
		return fmt.Errorf("list their probes: %w", err)
	}
	byModel := make(map[pgtype.UUID][]sqlcgen.AddedModelProbe, len(models))
	for _, p := range probes {
		byModel[p.AddedModelID] = append(byModel[p.AddedModelID], p)
	}
	var errs []error
	for _, m := range models {
		if m.RetiredAt.Valid {
			continue
		}
		in, err := r.statusInput(m, byModel[m.ID])
		if err != nil {
			errs = append(errs, fmt.Errorf("model %s: %w", m.ID.String(), err))
			continue
		}
		cause, after, ok := addedmodel.AutomaticProbe(in)
		if !ok {
			continue
		}
		params := sqlcgen.InsertAddedModelProbeParams{AddedModelID: m.ID, Revision: m.Revision, QueuedForVersion: r.d.Pin, Trigger: string(cause)}
		if cause == addedmodel.CauseRetry {
			params.NotBefore = pgtype.Timestamptz{Time: after.Add(r.d.Timeouts.AddedModelProbeInconclusiveBackoff), Valid: true}
		}
		queued, ok, err := r.d.Probes.Queue(ctx, params)
		if err != nil {
			errs = append(errs, fmt.Errorf("queue a probe of model %s: %w", m.ID.String(), err))
			continue
		}
		if ok {
			platform.Logger(ctx).Info("modelprobe: automatic probe queued",
				"added_model_id", m.ID.String(), "probe_id", queued.ID.String(), "revision", m.Revision, "pin", r.d.Pin, "trigger", string(cause))
		}
	}
	return errors.Join(errs...)
}

// claim returns the queued probes of this pin, past their not_before, that
// this tick starts: read under FOR UPDATE SKIP LOCKED, with the autonomy
// freeze read in the same transaction when one of them is automatic
// (technical plan §40.2, decision 24), read first: frozen -- or the
// freeze unreadable -- a person's probes are claimed ahead of every
// automatic one, so held probes never fill the batch ahead of them, and
// every automatic probe claimed stays queued, its skip recorded; a
// person's probe starts whatever the freeze. Writes nothing: each start is
// its own transaction, a compare-and-swap on the probe's status, which
// reads the freeze again for an automatic probe (start).
func (r *Runner) claim(ctx context.Context) ([]sqlcgen.AddedModelProbe, error) {
	tx, err := r.d.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin: %w", err)
	}
	// tx is nil once the retry's Begin below fails: nothing to roll back.
	defer func() {
		if tx != nil {
			_ = tx.Rollback(ctx)
		}
	}()
	reason := domainautonomy.SkipReason("")
	frozen, ferr := r.gate.FrozenTx(ctx, tx)
	switch {
	case ferr != nil:
		reason = domainautonomy.SkipFreezeUnreadable
		platform.Logger(ctx).Warn("modelprobe: the autonomy freeze could not be read; no automatic probe starts this tick", "error", ferr)
		// The failed read aborted tx: the claim reads in a fresh one.
		_ = tx.Rollback(ctx)
		if tx, err = r.d.Pool.Begin(ctx); err != nil {
			return nil, fmt.Errorf("begin: %w", err)
		}
	case frozen:
		reason = domainautonomy.SkipFrozen
	}
	claimed, err := r.d.Probes.WithTx(tx).Claim(ctx, r.d.Pin, claimBatch, reason != "")
	if err != nil {
		return nil, fmt.Errorf("claim queued probes: %w", err)
	}
	if reason == "" || !slices.ContainsFunc(claimed, isAutomatic) {
		return claimed, nil
	}
	start := make([]sqlcgen.AddedModelProbe, 0, len(claimed))
	held := 0
	for _, p := range claimed {
		if isAutomatic(p) {
			r.gate.RecordSkip(ctx, domainautonomy.SiteAddedModelReprobe, reason, "probe_id", p.ID.String(), "added_model_id", p.AddedModelID.String())
			held++
			continue
		}
		start = append(start, p)
	}
	platform.Logger(ctx).Info("modelprobe: automatic probes held by the autonomy freeze; each stays queued and starts once it lifts",
		"outcome", domainautonomy.OutcomeSkipped, "reason", string(reason), "held", held)
	return start, nil
}

// isAutomatic reports whether p was queued without a person asking.
func isAutomatic(p sqlcgen.AddedModelProbe) bool {
	return addedmodel.ProbeCause(p.Trigger).Automatic()
}

// startQueued starts each probe claim returns, one transaction each.
func (r *Runner) startQueued(ctx context.Context) error {
	probes, err := r.claim(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range probes {
		if err := r.start(ctx, p); err != nil {
			errs = append(errs, fmt.Errorf("probe %s: %w", p.ID.String(), err))
		}
	}
	return errors.Join(errs...)
}

// probeable reports whether m, at p's revision, may still be probed: the
// revision is p's, and Status, with no probe, reads probe pending -- not
// retired, not listed by the generated catalogue, priced, its prices in
// band or confirmed.
func (r *Runner) probeable(m sqlcgen.AddedModel, p sqlcgen.AddedModelProbe) (bool, error) {
	if m.Revision != p.Revision {
		return false, nil
	}
	row, err := postgres.AddedModelRow(m)
	if err != nil {
		return false, err
	}
	_, reason := addedmodel.Status(addedmodel.StatusInput{Row: row, Generated: r.d.Generated})
	return reason == addedmodel.ReasonProbePending, nil
}

// start starts one queued probe (this file's top comment): the model
// re-read, its credential and repository resolved with no transaction
// open, then the session, its turns and the probe's start committed
// together under the model's row lock -- the lock every write of the model
// takes first -- and the session's dispatch asked for.
func (r *Runner) start(ctx context.Context, p sqlcgen.AddedModelProbe) error {
	logger := platform.Logger(ctx).With("probe_id", p.ID.String(), "added_model_id", p.AddedModelID.String())
	m, err := r.d.Models.Get(ctx, p.AddedModelID)
	if err != nil {
		return fmt.Errorf("read the model: %w", err)
	}
	if ok, err := r.probeable(m, p); err != nil || !ok {
		if err != nil {
			return err
		}
		return r.supersede(ctx, p)
	}

	// Deployment credentials only: the scope of a session with no creator
	// reads no user-scope row (providercredential.UserScopeTarget).
	resolved, _, err := credentialscope.ForUnattendedSession(m.ProbeRepoUrl).Providers(ctx, r.d.ProviderCredentials)
	if err != nil {
		return fmt.Errorf("resolve the probe repository's credentials: %w", err)
	}
	provider := providercredential.Provider(m.Provider)
	kind, ok := resolved[provider]
	if !ok || !slices.Contains(r.d.PiCapabilities.Providers[provider], kind) {
		logger.Warn("modelprobe: probe failed before its session: the probe repository resolves no deployment credential pi accepts for the provider",
			"provider", m.Provider, "resolved_kind", string(kind))
		return r.endWithoutSession(ctx, p, addedmodel.ProbeFail, addedmodel.ReasonNoDeploymentCredential)
	}

	req := probeRequest(m, p)
	entitlement, cerr := httpapi.ResolveRepoEntitlement(ctx, r.d.PRSessions, r.d.AuditLog, pgtype.UUID{}, req)
	if cerr != nil {
		if cerr.Status >= 500 {
			return fmt.Errorf("resolve the probe repository's entitlement: %s", cerr.Message)
		}
		logger.Warn("modelprobe: probe failed before its session: this deployment does not serve the probe repository", "refusal", cerr.Message)
		return r.endWithoutSession(ctx, p, addedmodel.ProbeFail, addedmodel.ReasonRepositoryRefused)
	}

	tx, err := r.d.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	locked, err := r.d.Models.WithTx(tx).GetForUpdate(ctx, m.ID)
	if err != nil {
		return fmt.Errorf("lock the model: %w", err)
	}
	probes := r.d.Probes.WithTx(tx)
	current, ok, err := probes.LockSkipLocked(ctx, p.ID)
	if err != nil || !ok || addedmodel.ProbeState(current.Status) != addedmodel.ProbeQueued {
		return err
	}
	// Technical plan §40.2: an automatic probe reads the freeze again in
	// the transaction that would start it, since a freeze can commit after
	// the claim read it -- while this probe's credentials and repository
	// resolve, or while the batch's earlier probes start. Frozen or
	// unreadable, it is left queued, nothing written.
	if isAutomatic(current) {
		frozen, ferr := r.gate.FrozenTx(ctx, tx)
		if ferr != nil || frozen {
			reason := domainautonomy.SkipFrozen
			if ferr != nil {
				reason = domainautonomy.SkipFreezeUnreadable
				logger.Warn("modelprobe: the autonomy freeze could not be read; the automatic probe stays queued", "error", ferr)
			}
			r.gate.RecordSkip(ctx, domainautonomy.SiteAddedModelReprobe, reason, "probe_id", current.ID.String(), "added_model_id", current.AddedModelID.String())
			logger.Info("modelprobe: automatic probe held by the autonomy freeze at its start; it stays queued and starts once the freeze lifts",
				"outcome", domainautonomy.OutcomeSkipped, "reason", string(reason), "trigger", current.Trigger)
			return nil
		}
	}
	if ok, err := r.probeable(locked, current); err != nil || !ok {
		if err != nil {
			return err
		}
		if err := supersedeIn(ctx, probes, current); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}

	session, hasPrompt, cerr := httpapi.CreateSessionOnTx(ctx, tx, r.d.Sessions, r.d.Turns, r.d.Environments, r.d.AuditLog, req,
		pgtype.UUID{}, false, r.d.RolloutMode, r.d.RepoSettings, entitlement)
	if cerr != nil {
		_ = tx.Rollback(ctx)
		if cerr.Status >= 500 {
			return fmt.Errorf("create the probe session: %s", cerr.Message)
		}
		logger.Warn("modelprobe: probe session not created", "refusal", cerr.Message)
		return r.endWithoutSession(ctx, current, addedmodel.ProbeEndInconclusive, addedmodel.ReasonSessionNotCreated)
	}
	if ok, err := r.d.Sessions.WithTx(tx).SetAddedModelProbe(ctx, session.ID, current.ID); err != nil || !ok {
		return fmt.Errorf("mark the probe session: %v (set %v)", err, ok)
	}
	model := locked.Provider + "/" + locked.ModelID
	for _, effort := range addedmodel.ProbeEfforts(locked.DeclaredEfforts, locked.DefaultEffort)[1:] {
		admission, refusal, err := r.d.Guard.Admit(ctx, tx, session.ID, sessionguard.OriginAutomatic, turnguard.StageModelProbe)
		if err != nil {
			return fmt.Errorf("admit the probe turn at %s: %w", effort, err)
		}
		if refusal != nil {
			return fmt.Errorf("the session guard refused the probe turn at %s: %s", effort, turnguard.RefusalSummary(refusal))
		}
		prompt, effort := OtherPrompt, effort
		if _, err := r.d.Turns.WithTx(tx).CreateAndArmDispatch(ctx, sqlcgen.CreateTurnParams{
			SessionID: session.ID, Status: sqlcgen.TurnStatusPending, Prompt: &prompt, ModelID: &model, Effort: &effort,
		}, admission); err != nil {
			return fmt.Errorf("create the probe turn at %s: %w", effort, err)
		}
	}
	to, err := addedmodel.ProbeTransition(addedmodel.ProbeQueued, addedmodel.ProbeStart)
	if err != nil {
		return err
	}
	if ok, err := probes.Start(ctx, current.ID, addedmodel.ProbeQueued, to, session.ID); err != nil || !ok {
		return fmt.Errorf("start the probe: %v (started %v)", err, ok)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	logger.Info("modelprobe: probe started", "session_id", session.ID.String(), "model", model, "revision", current.Revision,
		"trigger", current.Trigger, "efforts", len(locked.DeclaredEfforts))
	if hasPrompt && r.d.Dispatch != nil {
		r.d.Dispatch(ctx, session.ID)
	}
	return nil
}

// probeRequest is the probe session m's probe p creates: on pi, in m's
// probe repository, its first turn on m at its default effort.
func probeRequest(m sqlcgen.AddedModel, p sqlcgen.AddedModelProbe) restdtos.CreateSessionRequest {
	name := m.ProbeRepoUrl
	if _, repo, err := reposource.ParseOwnerRepo(m.ProbeRepoUrl); err == nil {
		name = repo
	}
	title := fmt.Sprintf("Model probe: %s/%s (revision %d)", m.Provider, m.ModelID, p.Revision)
	model := m.Provider + "/" + m.ModelID
	effort := m.DefaultEffort
	prompt := FirstPrompt
	runtime := string(agentruntime.Pi)
	return restdtos.CreateSessionRequest{
		SpawnSource: restdtos.CreateSessionRequestSpawnSourceWeb,
		Repos:       []restdtos.CreateSessionRequestReposElem{{Name: name, Url: m.ProbeRepoUrl}},
		Title:       &title,
		ModelId:     &model,
		Effort:      &effort,
		Prompt:      &prompt,
		Runtime:     &runtime,
	}
}

// supersede marks p superseded, in a transaction of its own: its model no
// longer wants it.
func (r *Runner) supersede(ctx context.Context, p sqlcgen.AddedModelProbe) error {
	tx, err := r.d.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	probes := r.d.Probes.WithTx(tx)
	current, ok, err := probes.LockSkipLocked(ctx, p.ID)
	if err != nil || !ok || !addedmodel.ProbeState(current.Status).IsOpen() {
		return err
	}
	if err := supersedeIn(ctx, probes, current); err != nil {
		return err
	}
	platform.Logger(ctx).Info("modelprobe: probe superseded: its model no longer wants it", "probe_id", p.ID.String(), "added_model_id", p.AddedModelID.String())
	return tx.Commit(ctx)
}

// supersedeIn writes p's supersede edge on probes.
func supersedeIn(ctx context.Context, probes *postgres.AddedModelProbeStore, p sqlcgen.AddedModelProbe) error {
	from := addedmodel.ProbeState(p.Status)
	to, err := addedmodel.ProbeTransition(from, addedmodel.ProbeSupersede)
	if err != nil {
		return err
	}
	if _, err := probes.Finish(ctx, sqlcgen.FinishAddedModelProbeParams{ID: p.ID, FromStatus: string(from), Status: string(to)}); err != nil {
		return fmt.Errorf("supersede the probe: %w", err)
	}
	return nil
}

// endWithoutSession ends a queued probe that created no session -- start,
// then trigger, the machine's two edges -- with reason, and its verdict's
// audit row, in one transaction.
func (r *Runner) endWithoutSession(ctx context.Context, p sqlcgen.AddedModelProbe, trigger addedmodel.ProbeTrigger, reason string) error {
	tx, err := r.d.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	probes := r.d.Probes.WithTx(tx)
	current, ok, err := probes.LockSkipLocked(ctx, p.ID)
	if err != nil || !ok || addedmodel.ProbeState(current.Status) != addedmodel.ProbeQueued {
		return err
	}
	running, err := addedmodel.ProbeTransition(addedmodel.ProbeQueued, addedmodel.ProbeStart)
	if err != nil {
		return err
	}
	if ok, err := probes.Start(ctx, current.ID, addedmodel.ProbeQueued, running, pgtype.UUID{}); err != nil || !ok {
		return fmt.Errorf("start the probe: %v (started %v)", err, ok)
	}
	current.Status = string(running)
	if err := r.writeVerdict(ctx, tx, current, addedmodel.Outcome{State: stateOf(trigger), Reason: reason}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// stateOf is the state a verdict trigger ends a running probe in.
func stateOf(trigger addedmodel.ProbeTrigger) addedmodel.ProbeState {
	to, _ := addedmodel.ProbeTransition(addedmodel.ProbeRunning, trigger)
	return to
}

// triggerOf is the trigger that ends a running probe in state.
func triggerOf(state addedmodel.ProbeState) addedmodel.ProbeTrigger {
	switch state {
	case addedmodel.ProbePassed:
		return addedmodel.ProbePass
	case addedmodel.ProbeFailed:
		return addedmodel.ProbeFail
	default:
		return addedmodel.ProbeEndInconclusive
	}
}

// writeVerdict ends p, running, with out (the machine's edge for its
// state), and records its audit row with no actor, in tx.
func (r *Runner) writeVerdict(ctx context.Context, tx pgx.Tx, p sqlcgen.AddedModelProbe, out addedmodel.Outcome) error {
	from := addedmodel.ProbeState(p.Status)
	to, err := addedmodel.ProbeTransition(from, triggerOf(out.State))
	if err != nil {
		return err
	}
	params := sqlcgen.FinishAddedModelProbeParams{ID: p.ID, FromStatus: string(from), Status: string(to)}
	if out.Reason != "" {
		params.Reason = &out.Reason
	}
	if out.RuntimeName != "" {
		params.RuntimeName = &out.RuntimeName
	}
	if out.RuntimeVersion != "" {
		params.RuntimeVersion = &out.RuntimeVersion
	}
	var removed map[string]string
	if to == addedmodel.ProbePassed {
		params.KeptEfforts = out.Kept
		removed = make(map[string]string, len(out.Removed))
		for e, v := range out.Removed {
			removed[e] = string(v)
		}
		if params.RemovedEfforts, err = json.Marshal(removed); err != nil {
			return err
		}
	}
	if ok, err := r.d.Probes.WithTx(tx).Finish(ctx, params); err != nil || !ok {
		return fmt.Errorf("write the verdict: %v (written %v)", err, ok)
	}
	detail := map[string]any{
		"probe_id":           p.ID.String(),
		"revision":           p.Revision,
		"queued_for_version": p.QueuedForVersion,
		"runtime_name":       out.RuntimeName,
		"runtime_version":    out.RuntimeVersion,
		"trigger":            p.Trigger,
		"outcome":            string(to),
		"reason":             out.Reason,
		"kept_efforts":       out.Kept,
		"removed_efforts":    removed,
	}
	if p.SessionID.Valid {
		detail["session_id"] = p.SessionID.String()
	}
	if err := auditlog.Record(ctx, r.d.AuditLog.WithTx(tx), pgtype.UUID{}, auditActionProbeVerdict, auditResourceAddedModel, p.AddedModelID.String(), detail); err != nil {
		return fmt.Errorf("record the verdict's audit row: %w", err)
	}
	platform.Logger(ctx).Info("modelprobe: probe verdict", "probe_id", p.ID.String(), "added_model_id", p.AddedModelID.String(),
		"outcome", string(to), "reason", out.Reason, "runtime_version", out.RuntimeVersion, "kept", out.Kept)
	return nil
}

// evaluateRunning reads every running probe, whichever pin started it: its
// verdict reads its turns' own facts, the pin they ran on included.
func (r *Runner) evaluateRunning(ctx context.Context) error {
	ids, err := r.d.Probes.ListRunningIDs(ctx)
	if err != nil {
		return fmt.Errorf("list running probes: %w", err)
	}
	var errs []error
	for _, id := range ids {
		if err := r.evaluate(ctx, id); err != nil {
			errs = append(errs, fmt.Errorf("probe %s: %w", id.String(), err))
		}
	}
	return errors.Join(errs...)
}

// evaluate reads one running probe, locked: once every probe turn ended,
// or past the deadline, it writes the verdict and its audit row, commits,
// and stops the session.
func (r *Runner) evaluate(ctx context.Context, id pgtype.UUID) error {
	tx, err := r.d.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	p, ok, err := r.d.Probes.WithTx(tx).LockSkipLocked(ctx, id)
	if err != nil || !ok || addedmodel.ProbeState(p.Status) != addedmodel.ProbeRunning {
		return err
	}
	m, err := r.d.Models.WithTx(tx).Get(ctx, p.AddedModelID)
	if err != nil {
		return fmt.Errorf("read the model: %w", err)
	}
	out, done, err := r.verdict(ctx, tx, p, m)
	if err != nil || !done {
		return err
	}
	if err := r.writeVerdict(ctx, tx, p, out); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	if p.SessionID.Valid {
		if err := httpapi.RequestSystemStop(ctx, r.d.Stop, p.SessionID, map[string]any{"reason": "model_probe_verdict", "probe_id": p.ID.String()}); err != nil {
			platform.Logger(ctx).Warn("modelprobe: stop the probe session failed; it idles out", "session_id", p.SessionID.String(), "error", err)
		}
	}
	return nil
}

// verdict is p's outcome once every probe turn of its session ended (done),
// or inconclusive past the deadline, read in tx. A probe turn is one that
// names m and an effort; the session holds no other but by a person's
// prompt, which the verdict ignores.
func (r *Runner) verdict(ctx context.Context, tx pgx.Tx, p sqlcgen.AddedModelProbe, m sqlcgen.AddedModel) (addedmodel.Outcome, bool, error) {
	var turns []sqlcgen.Turn
	if p.SessionID.Valid {
		all, err := r.d.Turns.WithTx(tx).ListForSession(ctx, p.SessionID)
		if err != nil {
			return addedmodel.Outcome{}, false, fmt.Errorf("list the probe turns: %w", err)
		}
		model := m.Provider + "/" + m.ModelID
		for _, t := range all {
			if t.ModelID != nil && *t.ModelID == model && t.Effort != nil {
				turns = append(turns, t)
			}
		}
	}
	ended := len(turns) > 0
	for _, t := range turns {
		if !turn.IsTerminal(turn.State(t.Status)) {
			ended = false
		}
	}
	past := p.StartedAt.Valid && r.d.Now().After(p.StartedAt.Time.Add(r.d.Timeouts.AddedModelProbeDeadline))
	switch {
	case !ended && !past:
		return addedmodel.Outcome{}, false, nil
	case !ended:
		return addedmodel.Outcome{State: addedmodel.ProbeInconclusive, Reason: addedmodel.ReasonDeadline}, true, nil
	}
	byEffort := make(map[string]sqlcgen.Turn, len(turns))
	for _, t := range turns {
		if _, dup := byEffort[*t.Effort]; dup {
			return addedmodel.Outcome{State: addedmodel.ProbeInconclusive, Reason: addedmodel.ReasonTurnInconclusive}, true, nil
		}
		byEffort[*t.Effort] = t
	}
	var probeTurns []addedmodel.ProbeTurn
	for _, effort := range addedmodel.ProbeEfforts(m.DeclaredEfforts, m.DefaultEffort) {
		t, ok := byEffort[effort]
		if !ok {
			continue
		}
		facts, err := r.turnFacts(ctx, tx, p.SessionID, t)
		if err != nil {
			return addedmodel.Outcome{}, false, err
		}
		probeTurns = append(probeTurns, addedmodel.ProbeTurn{Effort: effort, Facts: facts})
	}
	return addedmodel.ProbeVerdict(probeTurns, m.DeclaredEfforts, m.DefaultEffort), true, nil
}
