// This file (launchcheck.go) is an automation run's launch check
// (technical plan §3.5 and §45.3, docs/DECISIONS.md decision 13): before
// any session or sandbox exists for a run -- before its repository
// entitlement is resolved, before its transaction opens -- the runtime the
// automation pinned (automations.agent_runtime) is checked against what the
// run's session will need of it:
//
//  1. a runtime this release knows (runtime_unknown otherwise);
//  2. one the deployment offers -- pi only while a pi default model is set
//     (runtime_unconfigured);
//  3. that it declares what the run's first turn needs (runtime_capability);
//  4. that it can run the model that turn will run on, through every arm of
//     agentruntime.CheckModel, the credential kind included, read with the
//     credentials the run's target repository resolves (runtime_model); a
//     model added in Settings is read through the session store's
//     modelcatalog.Resolver, on the pool. A model the runtime runs on a
//     person's link alone (agentruntime.LinkOnly: pi's openai-codex) is
//     refused runtime_model too when the target resolves no credential for
//     it: a run never resolves a link, so it could only fail inside the
//     sandbox.
//
// The turn checked is the one createRunAndSession builds: its model and
// plan mode are the request's (req.ModelId, req.PlanMode), which
// httpapi.CreateSessionOnTx inserts the session's first turn with as they
// are -- that insert resolves no workflow step, so nothing replaces its
// model -- and its model is, when it names none, the runtime's default
// model the control plane knows (Offer.EffectiveModel), as the dispatch
// gate reads it. A run's turn names the automation's model
// (automations.model_id), or none when the automation names none. Every
// later turn of the session meets the dispatch gate, the check's
// authority.
//
// The check runs per target, after the hold (modelhold.go) read the same
// model once for the invocation: a model added in Settings that is not
// active is held there, before any target, and never reaches this check
// as a refusal -- unless it turned inactive between the two reads, the
// hold's residual, when it is refused here like any model.
//
// A refusal is a failed run with no session, recorded through
// createFailedRun with its reason (automation_runs.failure_reason), so the
// existing close-out counts the invocation's failure as one strike and
// three in a row auto-pause the automation. No role is checked here: an
// automation's runtime was authorised when it was set (POST
// /api/automations, PUT /api/automations/{automationID}/runtime), and its
// runs launch on it whoever created it.

package automation

import (
	"context"
	"fmt"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/credentialscope"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	domainautomation "github.com/narvidev/narvi/internal/domain/automation"
)

// launchRefusal is the launch check's verdict on a run it refuses: the
// reason the failed run records, and the sentence the log names it with.
type launchRefusal struct {
	reason  domainautomation.LaunchRefusal
	message string
}

// checkLaunch runs the launch check (this file's top comment) on req, the
// session request createRunAndSession built for one target, whose runtime
// is automationRow's. It reads the provider credentials req's repositories
// resolve -- the run's target, as the session the fan-out then creates
// will resolve them (credentialscope.ForUnattendedSession) -- only when
// the runtime restricts the kinds of the model's provider
// (agentruntime.KindsMatter), and only once the arms that need none have
// passed. A credential read that fails is returned, never taken as a
// verdict.
func (e *Engine) checkLaunch(ctx context.Context, automationRow sqlcgen.Automation, req restdtos.CreateSessionRequest) (launchRefusal, bool, error) {
	offer := e.sessions.RuntimeOffer()
	runtime := agentruntime.Name(automationRow.AgentRuntime)
	if !agentruntime.Known(runtime) {
		return launchRefusal{domainautomation.LaunchRuntimeUnknown, fmt.Sprintf("the automation's runtime `%s` is not one this release knows", runtime)}, true, nil
	}
	offered, ok := offer.Lookup(runtime)
	if !ok {
		message := fmt.Sprintf("this deployment does not offer the automation's runtime `%s`", runtime)
		if runtime == agentruntime.Pi {
			message += ": NARVI_PI_DEFAULT_MODEL is unset"
		}
		return launchRefusal{domainautomation.LaunchRuntimeUnconfigured, message}, true, nil
	}
	have := offered.Capabilities
	if missing := agentruntime.Missing(agentruntime.Needs(agentruntime.TurnFacts{PlanMode: req.PlanMode}), have); len(missing) > 0 {
		return launchRefusal{domainautomation.LaunchRuntimeCapability, agentruntime.RefusalMessage(runtime, missing)}, true, nil
	}

	turnModel := ""
	if req.ModelId != nil {
		turnModel = string(*req.ModelId)
	}
	facts, err := e.sessions.ModelFacts(ctx, runtime, offer.EffectiveModel(runtime, turnModel))
	if err != nil {
		return launchRefusal{}, false, fmt.Errorf("automation: launch check: %w", err)
	}
	// No effort is checked here: an automation stores a model and no
	// effort, so its run asks for the model's default level, which always
	// exists (docs/DECISIONS.md). The effort arm, and the strike rule for a
	// refused stored effort, are wired when an automation stores one.
	refusal, refused := agentruntime.CheckModel(have, facts)
	if !refused && agentruntime.KindsMatter(have, facts.Model) {
		repoURLs := make([]string, len(req.Repos))
		for i, repo := range req.Repos {
			repoURLs[i] = repo.Url
		}
		resolved, _, err := credentialscope.ForUnattendedSession(repoURLs...).Providers(ctx, e.providerCredentials)
		if err != nil {
			return launchRefusal{}, false, fmt.Errorf("automation: launch check: %w", err)
		}
		provider, _ := agentruntime.CredentialProvider(have, facts.Model)
		facts.ResolvedKind = resolved[provider]
		refusal, refused = agentruntime.CheckModel(have, facts)
		// A run never resolves a person's link
		// (credentialscope.ForUnattendedSession): a model the runtime runs
		// on a link alone, with nothing resolved for it, could only fail
		// inside the sandbox.
		if named, linkOnly := agentruntime.LinkOnly(have, facts.Model); !refused && linkOnly && facts.ResolvedKind == "" {
			return launchRefusal{domainautomation.LaunchRuntimeModel, fmt.Sprintf("the automation's runtime `%s` cannot run the model `%s`: it runs `%s` only on a linked account's `%s` credential, and an automation's run never uses a person's own link", runtime, facts.Model, named, provider)}, true, nil
		}
	}
	if refused {
		return launchRefusal{domainautomation.LaunchRuntimeModel, fmt.Sprintf("the automation's runtime `%s` cannot run the model `%s`: %s", runtime, refusal.Model, refusal.Why(runtime, have))}, true, nil
	}
	return launchRefusal{}, false, nil
}
