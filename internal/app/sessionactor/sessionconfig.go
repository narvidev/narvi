// This file (sessionconfig.go) implements real SessionConfig assembly
// (§9.3, "e2e happy path", design decision 6) -- the FIRST real caller
// anywhere in the repo that constructs a sessionconfig.SessionConfig
// struct literal (confirmed by a repo-wide grep before this Step started).

package sessionactor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/credentialscope"
	appreviewtriage "github.com/narvidev/narvi/internal/app/reviewtriage"
	"github.com/narvidev/narvi/internal/domain/environment"
	"github.com/narvidev/narvi/internal/domain/provenance"
	"github.com/narvidev/narvi/internal/domain/providercredential"
	"github.com/narvidev/narvi/internal/domain/reposource"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/platform"
)

// publicWsBaseURL derives a ws(s):// base URL from httpBaseURL (platform.
// Config.PublicBaseURL, an http(s):// URL) by swapping the scheme
// (http->ws, https->wss) and keeping everything else -- the same
// derive-rather-than-add-a-field choice internal/sandboxagent/credentials.
// NewCPClient already makes in the opposite direction (ws/wss ->
// http/https). Documented alternative NOT taken: a second, separately
// configured platform.Config field (e.g. PublicWsBaseURL) -- deriving
// avoids a second config value that could silently drift from
// PublicBaseURL's own host/port.
func publicWsBaseURL(httpBaseURL string) (string, error) {
	parsed, err := url.Parse(httpBaseURL)
	if err != nil {
		return "", fmt.Errorf("sessionactor: parse public base url %q: %w", httpBaseURL, err)
	}

	var wsScheme string
	switch parsed.Scheme {
	case "https":
		wsScheme = "wss"
	case "http":
		wsScheme = "ws"
	default:
		return "", fmt.Errorf("sessionactor: public base url %q has unrecognized scheme %q, want http or https", httpBaseURL, parsed.Scheme)
	}

	return wsScheme + "://" + parsed.Host, nil
}

// reposFromJSON unmarshals sessions.repos' raw JSONB bytes (design
// decision 1, migrations/000018_session_repos.up.sql) into the
// SessionConfig wire shape. Both CreateSessionRequestReposElem (the wire
// shape httpapi.CreateSession originally persisted) and
// SessionConfigReposElem share the identical JSON shape
// ({branch, name, url}), so a direct unmarshal into the SessionConfig
// type is correct -- no intermediate conversion type needed.
func reposFromJSON(raw []byte) ([]sessionconfig.SessionConfigReposElem, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var repos []sessionconfig.SessionConfigReposElem
	if err := json.Unmarshal(raw, &repos); err != nil {
		return nil, fmt.Errorf("sessionactor: unmarshal session repos: %w", err)
	}
	return repos, nil
}

// environmentSubstrate resolves everything assembleSessionConfig needs
// from the session's own Environment row in exactly ONE Postgres read:
// PathScope (§14.1 -- §14.1's own clone-step enforcement needs
// the sandbox process to actually receive these glob patterns, since
// sandbox-agent is a separate process from the control plane and only
// knows what it's told via NARVI_SESSION_CONFIG), DockerRequired (§27.5),
// and EgressPolicy (§27.6) -- this folds its own
// two new derivations into what §3.4's own environmentPathScope
// (now this function) already fetched, rather than adding two more
// independent queries against the SAME row inside the SAME transact.
//
// Returns every zero value (nil pathScope, false dockerRequired, the
// EgressPolicy zero value) when environmentID is invalid (pgtype.UUID's
// own zero value) -- the overwhelming common, unscoped case -- WITHOUT
// ever querying the environments table at all, mirroring
// contractdrift.go's own checkContractDrift precedent ("no
// environment_id, ... a plain, logged, no-op") for the identical "no
// Environment attached" gate. Uses tx (the SAME already-open transact
// planFreshSpawn/planRestore run this from), not a's own pool, since this
// runs inside their transact, not after it.
func (a *Actor) environmentSubstrate(ctx context.Context, tx pgx.Tx, environmentID pgtype.UUID) (pathScope []string, dockerRequired bool, egressPolicy environment.EgressPolicy, err error) {
	if !environmentID.Valid {
		return nil, false, environment.EgressPolicy{}, nil
	}

	env, err := a.stores.environment.WithTx(tx).Get(ctx, environmentID)
	if err != nil {
		return nil, false, environment.EgressPolicy{}, fmt.Errorf("sessionactor: get environment: %w", err)
	}

	if len(env.PathScope) > 0 {
		// An Environment can be created for its mock_config/docker/
		// egressPolicy alone, with no path_scope attached (§14.1: "an
		// optional path_scope ... and an optional mock_config" -- several
		// independent optional attributes, same reasoning as
		// contractdrift.go's own MockConfigured check) -- nothing to
		// unmarshal, nothing to report, when it is absent.
		if err := json.Unmarshal(env.PathScope, &pathScope); err != nil {
			return nil, false, environment.EgressPolicy{}, fmt.Errorf("sessionactor: unmarshal environment path_scope: %w", err)
		}
	}

	dockerRequired = env.DockerRequired

	if env.EgressPolicyMode != nil {
		var allowlist []string
		if len(env.EgressPolicyAllowlist) > 0 {
			if err := json.Unmarshal(env.EgressPolicyAllowlist, &allowlist); err != nil {
				return nil, false, environment.EgressPolicy{}, fmt.Errorf("sessionactor: unmarshal environment egress_policy_allowlist: %w", err)
			}
		}
		egressPolicy = environment.EgressPolicy{Mode: environment.EgressMode(*env.EgressPolicyMode), Allowlist: allowlist}
	}

	return pathScope, dockerRequired, egressPolicy, nil
}

// allowlistFloorHosts computes §27.6's own non-negotiable allowlist
// floor for THIS session: the control plane's own WS/API host (derived
// from a.publicBaseURL, the SAME value publicWsBaseURL above already
// derives the sandbox WS URL from) plus this session's own ACTUAL git
// hosts (derived from sessionRow.Repos, never a static list -- a
// customer's own repos may live on a self-hosted GitLab/Bitbucket host
// this control plane has no other opinion about). Best-effort: a repo
// clone URL (or the public base URL itself) that fails to parse is
// simply omitted from the floor rather than blocking the whole spawn
// (environment.HostFromURL's own doc comment) -- an honest degrade, not
// a silent one: logged at Warn so a malformed value is still visible.
// Deduplicated (case-insensitively, matching AppendAllowlistFloor's own
// comparison) before being handed to that function.
func (a *Actor) allowlistFloorHosts(ctx context.Context, repos []sessionconfig.SessionConfigReposElem) []string {
	logger := platform.Logger(ctx)

	seen := make(map[string]bool, len(repos)+1)
	var floor []string

	addHost := func(source, rawURL string) {
		host, ok := environment.HostFromURL(rawURL)
		if !ok {
			logger.Warn("sessionactor: allowlist floor: could not derive a host; omitting from the server-appended floor",
				"source", source, "value", rawURL)
			return
		}
		key := strings.ToLower(host)
		if seen[key] {
			return
		}
		seen[key] = true
		floor = append(floor, host)
	}

	addHost("control_plane", a.publicBaseURL)
	for _, repo := range repos {
		addHost("repo:"+repo.Name, repo.Url)
	}
	return floor
}

// counterReviewRecord is what a gen's SESSION_CONFIG tells it of its
// counter-reviewer (technical plan §45.2, §26.4): the model pinned ("" for
// none) and the pin's outcome ("" for nothing recorded). The spawn or
// restore that assembles it records it with the gen
// (SandboxStore.RecordCounterReviewPin), and the verdict that gen posts
// carries it.
type counterReviewRecord struct {
	model string
	pin   review.CounterReviewPin
}

// sessionConfigModel is the record's model as SESSION_CONFIG's
// reviewCounterReviewerModel carries it: nil for none.
func (r counterReviewRecord) sessionConfigModel() sessionconfig.SessionConfigReviewCounterReviewerModel {
	if r.model == "" {
		return nil
	}
	model := r.model
	return &model
}

// reviewCounterReviewer resolves §26.4's opposing-model-family override for
// THIS session, and what came of it (docs/DECISIONS.md decision 19):
//
//   - nothing, for a session that is not a GitHub PR review session at all
//     (prSession nil, the overwhelming common case), or is one with no
//     resolvable authoring-model provenance (a human-authored PR -- see
//     reviewtriage.ResolveCounterReviewerModel's own doc comment for why
//     this is the common case even among review sessions, not a
//     degradation): nothing to oppose, nothing recorded;
//   - an opposing model and opposed, when the session's runtime runs a
//     model of another family with the credential the session resolves
//     for its provider, from the runtime's own catalogue
//     (reviewtriage.NewCounterCandidates);
//   - no model and same_family, when it runs none: the counter-reviewer
//     runs on the review's own model, and the posted deep review says so.
//
// The candidates are filtered on the session's runtime (its declared
// providers and the credential kinds it accepts) and on the resolution the
// sandbox's credential delivery makes -- each provider's winner and its
// kind (counterReviewResolution, decision 4) -- read here, in the spawn's
// transaction, from the session row as this gen is configured with it:
// after the move onto the pull request's base repository
// (reviewbaserepository.go), which can change what the resolution is keyed
// on, so the dispatch gate's read earlier in the round is not reused.
//
// Best-effort, NEVER errors (mirrors reviewtriage.ResolveProvenance's own
// "never delayed or blocked by a degraded lookup" contract): a failed
// credential read pins nothing and records nothing -- never a guess, and
// never a blocked spawn (§10-P2) -- though a Postgres error aborts tx, the
// spawn's transaction, as any read made in it would. Logs the resolved
// decision either way, the ONE place this decision is made, keyed by
// repo/PR.
//
// prSession is the session's pull request claim, read once by reviewClaim
// for this and the pull request ref alike; nil for every session that has
// none.
func (a *Actor) reviewCounterReviewer(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, prSession *sqlcgen.GithubPrSession) counterReviewRecord {
	if prSession == nil {
		return counterReviewRecord{}
	}

	triageDeps := appreviewtriage.Deps{Artifacts: a.stores.artifact, Sessions: a.stores.session}
	prov := appreviewtriage.ResolveProvenance(ctx, triageDeps, prSession.RepoFullName, prSession.PrNumber)
	if prov.AuthoringModel == "" {
		// The overwhelming common case (human-authored PR, or a Narvi-
		// authored one with no recorded build_model_id) -- nothing to
		// oppose, so skip the credential lookup below entirely rather than
		// paying for a query whose answer could never change this outcome.
		return counterReviewRecord{}
	}

	logger := platform.Logger(ctx)
	runtime := sessionAgentRuntime(sessionRow)
	resolved, ok := a.counterReviewResolution(ctx, tx, sessionRow)
	if !ok {
		logger.Info("sessionactor: review counter-reviewer: credential resolution unread, nothing pinned or recorded",
			"repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber, "authoring_model", prov.AuthoringModel, "runtime", string(runtime))
		return counterReviewRecord{}
	}
	candidates := appreviewtriage.NewCounterCandidates(appreviewtriage.RuntimeCatalogue(runtime), a.runtimeCapabilities(runtime), resolved)
	model, pin := appreviewtriage.ResolveCounterReviewerModel(prov.AuthoringModel, candidates)
	if model == "" {
		logger.Info("sessionactor: review counter-reviewer: no opposing-model override resolved",
			"repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber,
			"authoring_model", prov.AuthoringModel, "runtime", string(runtime), "resolved", resolved, "pin", string(pin))
		return counterReviewRecord{pin: pin}
	}
	logger.Info("sessionactor: review counter-reviewer: pinned opposing model",
		"repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber,
		"authoring_model", prov.AuthoringModel, "runtime", string(runtime), "counter_reviewer_model", model)
	return counterReviewRecord{model: model, pin: pin}
}

// recordCounterReviewPin records counterReview, what gen's SESSION_CONFIG
// tells it of its counter-reviewer, with gen (technical plan §45.2,
// SandboxStore.RecordCounterReviewPin), in tx: the transaction that spawns
// or restores gen, beside the repository-hooks record, so a gen never
// exists without the record of what it was configured with.
func (a *Actor) recordCounterReviewPin(ctx context.Context, tx pgx.Tx, gen int32, counterReview counterReviewRecord) error {
	if err := a.stores.sandbox.WithTx(tx).RecordCounterReviewPin(ctx, a.sessionID, gen, string(counterReview.pin), counterReview.model); err != nil {
		return fmt.Errorf("sessionactor: record what the gen is told of its counter-reviewer: %w", err)
	}
	return nil
}

// reviewClaim reads sessionRow's pull request claim (github_pr_sessions),
// the one read assembleSessionConfig makes for the pull request ref
// (pullRequestRef), the counter-reviewer override
// (reviewCounterReviewer) and skipRepoHooks (repohooksgate.go). nil
// for a session that is not a pull request's review session
// (pgx.ErrNoRows, the overwhelming common case), and nil, logged, with
// readFailed true, on any other failure: the ref and the override are
// best-effort and never block a spawn (§10-P2), and a review session
// assembled without its ref boots exactly as one did before the ref
// existed; skipRepoHooks fails closed on it instead.
func (a *Actor) reviewClaim(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session) (claim *sqlcgen.GithubPrSession, readFailed bool) {
	if a.stores.githubPRSession == nil {
		return nil, false
	}
	prSession, err := a.stores.githubPRSession.WithTx(tx).GetBySessionID(ctx, sessionRow.ID)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			platform.Logger(ctx).Warn("sessionactor: read the session's pull request claim for its session config failed, assembling it without, and without the repository's hooks",
				"error", err)
			return nil, true
		}
		return nil, false
	}
	return &prSession, false
}

// pullRequestRef is the ref a review session's primary repo is checked out
// at (technical plan §21.1, §30.4): the pull request's head ref, which a
// code host keeps in the pull request's base repository. It is derived
// here, each time a SESSION_CONFIG is assembled, from the session's claim,
// and never stored. nil when there is no claim, when the claim's number
// makes no valid ref, or when repo's url does not name the claim's
// repository: such a ref is not in the repository cloned. The GitHub
// ingress writes the base repository for every pull request; a session
// created before it did names the fork, and is moved onto the base in the
// transaction that spawns or restores its next gen, before this runs
// (reviewbaserepository.go). A spec the move cannot read -- not one https
// repo in owner/name shape -- is left as it is, and that session boots on
// its branch as before.
func pullRequestRef(prSession *sqlcgen.GithubPrSession, repo sessionconfig.SessionConfigReposElem) *string {
	if prSession == nil {
		return nil
	}
	if !reposource.URLNamesRepository(repo.Url, prSession.RepoFullName) {
		return nil
	}
	ref := reposource.PullHeadRef(prSession.PrNumber)
	if reposource.ValidatePullHeadRef(ref) != nil {
		return nil
	}
	return &ref
}

// counterReviewResolution is what sessionRow's credential resolution
// reaches, for the counter-reviewer: for each provider, the kind of the
// credential it resolves to -- the winner the sandbox's credential
// delivery picks, keyed on what it keys it on (CounterReviewResolution).
// ok is false when the actor holds no store to read it with (tests only)
// or a read failed, logged: the caller then pins and records nothing.
func (a *Actor) counterReviewResolution(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session) (map[providercredential.Provider]providercredential.Kind, bool) {
	if a.stores.providerCredential == nil || a.stores.githubPRSession == nil {
		return nil, false
	}
	resolved, err := CounterReviewResolution(ctx, a.stores.githubPRSession.WithTx(tx), a.stores.providerCredential(tx), sessionRow)
	if err != nil {
		platform.Logger(ctx).Warn("sessionactor: review counter-reviewer: read the session's credential resolution failed", "error", err)
		return nil, false
	}
	return resolved, true
}

// CounterReviewResolution is the counter-reviewer's credential read: for
// each provider sessionRow's own resolution reaches, the kind of the
// credential it resolves to (credentialscope.Scope.Providers), keyed on
// exactly what httpapi.ProviderCredentialsDelivery keys it on -- both load
// the session's credentialscope.Scope and pick each provider's winner
// through Scope.Winners, so the user scope is read by the one rule
// (providercredential.UserScopeTarget) and a pull request's review session
// never counts its requester's personal link: its opposing model is chosen
// among the deployment's credentials only. It stops at the kind: nothing
// is decrypted, and ValueEncrypted is never read.
//
// Exported so httpapi's integration tests can run this function and the
// delivery endpoint over the same sessions and pin that the two agree.
func CounterReviewResolution(ctx context.Context, prSessions credentialscope.PRSessionReader, credentials credentialscope.CandidateLister, sessionRow sqlcgen.Session) (map[providercredential.Provider]providercredential.Kind, error) {
	scope, err := credentialscope.Load(ctx, prSessions, sessionRow)
	if err != nil {
		return nil, err
	}
	resolved, _, err := scope.Providers(ctx, credentials)
	return resolved, err
}

// assembleSessionConfig builds the real SESSION_CONFIG document (§6.4) a
// freshly spawned OR restored sandbox receives -- design decision 6's own
// exact field mapping:
//
//   - BootMode: the caller-supplied bootMode -- Fresh for a plain spawn
//     (dispatch.go's planFreshSpawn), SnapshotRestore for a restore
//     (dispatch.go's planRestore, §3.2 "snapshots & restore", design
//     decision 6b: "thread a boolean/enum parameter through
//     assembleSessionConfig rather than hardcoding a second copy of this
//     function"). §8.5 ("image builds") upgrades a Fresh value to
//     RepoImage AFTER this function returns (dispatch.go's own
//     resolveAndSetImage, imageresolve.go), once -- and only once -- a
//     real, ready, matching prebuilt image is actually found for that
//     spawn's own fingerprint: internal/domain/sandboxboot.EvaluateHook's
//     own hook policy (§6.4) treats repo_image as "setup.sh already ran at
//     build time and does not run again", which is exactly the case a real
//     prebuilt-image spawn is; reporting Fresh in that case would make
//     sandbox-agent redundantly re-run setup.sh at every boot regardless,
//     defeating the entire point of image prebuilding. A restore's own
//     BootMode is deliberately never upgraded this way (see
//     resolveAndSetImage's own doc comment for why). BootModeBuild remains
//     an unused placeholder even after §8.5 -- ports.SandboxProvider.
//     BuildImage's own signature (§4.1) carries no SessionConfig at all, so
//     there is no SessionConfig for this control plane to ever stamp
//     BootModeBuild onto; that value is reserved for whatever
//     provider-internal (or future) mechanism actually drives a real
//     image-baking boot sequence, out of this Step's own scope since it
//     doesn't go through CreateSandbox/assembleSessionConfig at all.
//   - ControlPlaneWsUrl: publicWsBaseURL(a.publicBaseURL) +
//     "/sessions/{id}/ws?type=sandbox".
//   - CorrelationId: always nil (no ingress webhook exists yet to have
//     minted one -- SessionConfig.CorrelationId's own doc comment: "Null
//     only when no upstream correlation id exists").
//   - Gen: the sandbox row's own just-bumped gen.
//   - PathScope: §3.4's own addition -- environmentSubstrate(ctx, tx,
//     sessionRow.EnvironmentID), above; nil (absent from the wire document
//     entirely, via its own omitempty) for the overwhelming common,
//     unscoped case.
//   - Docker/EgressPolicy: §27.5's own additions (§27.5/§27.6) -- the
//     SAME environmentSubstrate call's other two return values. Docker is
//     env.DockerRequired verbatim (a plain bool, no further processing).
//     EgressPolicy, when its Mode == EgressModeAllowlist, is threaded
//     through environment.AppendAllowlistFloor with THIS session's own
//     freshly-computed floor (allowlistFloorHosts, below) before ever
//     reaching the wire -- computed fresh on every assembly, never read
//     back from a previously-appended value, so the floor can never go
//     stale (brief point B: "appended on the server as the policy is
//     built, never merely validated at input").
//   - Repos: read back from sessions.repos; on a pull request's review
//     session the primary repo also carries the pull request's head ref,
//     derived from its claim (pullRequestRef), never stored.
//   - SandboxId: sandboxID, the caller's already-known sandboxes.id
//     (row.ID.String() at the one production call site, tryPlanSpawn) --
//     this sandbox's own stable, real identity, closing the env-leak
//     remediation batch's other honest gap: the ONLY channel into the
//     sandbox's own environment (NARVI_SESSION_CONFIG) is now how
//     sandbox-agent learns its own X-Sandbox-ID for the sandbox WS
//     handshake (§6.1), instead of always defaulting to "".
//   - SandboxToken: the freshly minted PLAINTEXT token (never logged).
//   - SessionId: the session's own id string.
//
// It also returns what the document tells the gen of its counter-reviewer
// (reviewCounterReviewer, technical plan §45.2), which the caller records
// with the gen in the same transaction: the very decision the document
// carries, never recomputed.
func (a *Actor) assembleSessionConfig(
	ctx context.Context, tx pgx.Tx,
	sessionRow sqlcgen.Session, gen int, plaintextToken, sandboxID string, bootMode sessionconfig.SessionConfigBootMode,
) (sessionconfig.SessionConfig, counterReviewRecord, error) {
	prSession, claimReadFailed := a.reviewClaim(ctx, tx, sessionRow)
	return a.assembleSessionConfigWithClaim(ctx, tx, sessionRow, gen, plaintextToken, sandboxID, bootMode, prSession, claimReadFailed)
}

// assembleSessionConfigWithClaim is assembleSessionConfig once the
// session's pull request claim is read: prSession, nil for none, and
// claimReadFailed when the read failed, which skipRepoHooks fails closed
// on.
func (a *Actor) assembleSessionConfigWithClaim(
	ctx context.Context, tx pgx.Tx,
	sessionRow sqlcgen.Session, gen int, plaintextToken, sandboxID string, bootMode sessionconfig.SessionConfigBootMode,
	prSession *sqlcgen.GithubPrSession, claimReadFailed bool,
) (sessionconfig.SessionConfig, counterReviewRecord, error) {
	wsBase, err := publicWsBaseURL(a.publicBaseURL)
	if err != nil {
		return sessionconfig.SessionConfig{}, counterReviewRecord{}, err
	}

	repos, err := reposFromJSON(sessionRow.Repos)
	if err != nil {
		return sessionconfig.SessionConfig{}, counterReviewRecord{}, err
	}

	if len(repos) > 0 {
		repos[0].Ref = pullRequestRef(prSession, repos[0])
	}

	pathScope, dockerRequired, egressPolicy, err := a.environmentSubstrate(ctx, tx, sessionRow.EnvironmentID)
	if err != nil {
		return sessionconfig.SessionConfig{}, counterReviewRecord{}, err
	}
	var pathScopeField *sessionconfig.SessionConfigPathScope
	if len(pathScope) > 0 {
		typed := sessionconfig.SessionConfigPathScope(pathScope)
		pathScopeField = &typed
	}

	// egressPolicyField stays nil (absent from the wire document, §27.6's
	// own "genuinely OPTIONAL... absent or null both mean no egress
	// policy is attached") unless egressPolicy actually has a Mode set --
	// environment.EgressPolicy's own zero value ("not configured") must
	// never round-trip onto the wire as an empty-but-present object.
	var egressPolicyField *sessionconfig.SessionConfigEgressPolicy
	if egressPolicy.Mode != "" {
		if egressPolicy.RequiresEnforcement() {
			// Point B (brief): the floor is appended HERE, structurally,
			// every single time -- never merely validated once when the
			// customer's own allowlist was first saved. See
			// allowlistFloorHosts' own doc comment for what it computes.
			egressPolicy = environment.AppendAllowlistFloor(egressPolicy, a.allowlistFloorHosts(ctx, repos))
		}
		// allowlist is normalized to a non-nil (possibly empty) slice
		// before hitting the wire -- the schema types "allowlist" as a
		// plain (non-nullable) array; a nil Go slice would otherwise
		// marshal as JSON null, which satisfies the generated decoder's
		// own "key present" check but is not the array shape the schema
		// actually declares.
		allowlist := egressPolicy.Allowlist
		if allowlist == nil {
			allowlist = []string{}
		}
		egressPolicyField = &sessionconfig.SessionConfigEgressPolicy{
			Mode:      sessionconfig.SessionConfigEgressPolicyMode(egressPolicy.Mode),
			Allowlist: allowlist,
		}
	}

	sessionID := sessionRow.ID.String()
	controlPlaneWsURL := strings.TrimSuffix(wsBase, "/") + "/sessions/" + sessionID + "/ws?type=sandbox"
	counterReview := a.reviewCounterReviewer(ctx, tx, sessionRow, prSession)

	return sessionconfig.SessionConfig{
		// AgentRuntime (technical plan §45.3, runtimegate.go): the
		// session's runtime and pi's default model, for a pi session
		// only; absent for an OpenCode session, as from every control
		// plane before the key, so its document is unchanged.
		AgentRuntime:      a.sessionConfigAgentRuntime(sessionRow),
		BootMode:          bootMode,
		ControlPlaneWsUrl: controlPlaneWsURL,
		CorrelationId:     nil,
		Gen:               gen,
		PathScope:         pathScopeField,
		Docker:            dockerRequired,
		EgressPolicy:      egressPolicyField,
		Repos:             repos,
		SandboxId:         sandboxID,
		SandboxToken:      plaintextToken,
		SessionId:         sessionID,
		// CapabilityRestricted (§17.2): true exactly for a
		// sentinel-auto-fix child session -- see provenance.
		// IsSentinelAutoFix's own doc comment for the three independent
		// things that key off this SAME provenance_tag value; this is the
		// third: sandbox-agent writes the glob-restricted OpenCode agent
		// config into the workspace before ever spawning `opencode serve`
		// for this ONE kind of session.
		CapabilityRestricted: provenance.IsSentinelAutoFix(sessionRow.ProvenanceTag),
		// ReviewCounterReviewerModel (§26.4, §45.2): nil for every
		// session that either is not a GitHub PR review session at all, or
		// is one but has no resolvable authoring-model provenance to
		// oppose, or whose runtime runs no model of another family with
		// the credentials it resolves -- see reviewCounterReviewer's own
		// doc comment, above.
		ReviewCounterReviewerModel: counterReview.sessionConfigModel(),
		// SkipRepoHooks (technical plan §6.4, §27.1, §30.4): a pull
		// request's review session whose head is not in its base
		// repository boots without the repository's hooks, so code the
		// pull request brings never runs at boot -- decided from the claim
		// as it is at this spawn or restore (repohooksgate.go). A claim
		// that could not be read is not known to be in the base: fail
		// closed.
		SkipRepoHooks: claimReadFailed || sessionSkipsRepoHooks(prSession, sessionRow.Repos),
	}, counterReview, nil
}
