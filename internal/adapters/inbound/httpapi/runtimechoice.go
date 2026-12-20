// This file (runtimechoice.go) is a session's runtime chosen at creation,
// and the early refusals where a model enters a session (technical plan
// §45.3 and §13.3, docs/DECISIONS.md).
//
// A create may name its runtime (CreateSessionRequest.runtime, POST
// /api/sessions and MCP narvi_create_session, which reaches that route).
// Naming none, or the deployment's default, is the default; naming any
// other runtime is an administrator's act (authz.ActionChooseAgentRuntime),
// refused to every other role with 403 before the route reads which
// runtimes the deployment offers, so the refusal tells nothing about them.
// The runtime is then resolved through the deployment's offer
// (agentruntime.Offer, held by the session store): an unknown runtime, one
// the deployment does not offer, plan mode it does not declare, or a model
// it cannot run (the intrinsic arms of agentruntime.CheckModel, with no
// credential read; a model added in Settings is read through
// modelcatalog.Resolver, and one not active at this binary's pin is
// refused naming why), or, on a closed catalogue, an effort the model does
// not serve (agentruntime.ResolveEffort, the empty string included) is
// refused with 422 before anything is written. The session store records
// the resolved runtime and nothing changes it; an effort that passes is
// stored under the runtime's name (storedEffort: OpenCode's `none` is
// pi's `off`), while a workflow step's, bound to no runtime, is stored as
// named.
//
// An automation's runtime is chosen by the same rule
// (automationruntime.go): POST /api/automations and PUT
// /api/automations/{automationID}/runtime run authorizeRuntimeChoice
// before anything else about the runtime, then resolve it through the
// same offer.
//
// These are early refusals, at the interactive entry points: session
// create, a turn's create (REST and its MCP twins narvi_send_prompt and
// narvi_request_plan_revision, on the model and plan mode the turn will
// run with, after a workflow step's own model replaces the caller's), and
// a workflow definition's save. The
// dispatch gate (sessionactor's modelgate.go) stays the authority over
// every pending turn, whatever inserted it -- a plan's approval, a review
// session the GitHub coalescer creates, a sentinel fix: none of those is
// refused at creation, since a refusal there would strand a plan or be
// only a log line, while the dispatch refusal closes a review's check and
// leaves a failed turn the session shows.

package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/authz"
	"github.com/narvidev/narvi/internal/platform"
)

// requestedRuntime is the runtime req names, "" when it names none.
func requestedRuntime(req restdtos.CreateSessionRequest) agentruntime.Name {
	if req.Runtime == nil {
		return ""
	}
	return agentruntime.Name(*req.Runtime)
}

// choosesRuntime reports whether requested names a runtime other than
// offer's default: the choice only an administrator may make. Naming the
// default, or naming none (""), is no choice.
func choosesRuntime(offer agentruntime.Offer, requested agentruntime.Name) bool {
	return requested != "" && requested != offer.Default()
}

// The remedy a runtime choice's 403 ends with: what the caller may do
// instead, on a create that may omit its runtime, and on PUT
// /api/automations/{automationID}/runtime, which must name one.
const (
	runtimeChoiceRemedyOmit        = "omit runtime to use the default"
	runtimeChoiceRemedyNameDefault = "name the default to use it"
)

// authorizeRuntimeChoice runs the role check on requested, the runtime a
// request names ("" for none), for the request's caller -- the one rule
// for every route that takes a runtime (technical plan §13.3, the owner's
// answer): POST /api/sessions (and MCP narvi_create_session through it),
// POST /api/automations and PUT /api/automations/{automationID}/runtime.
// Nothing to check when requested is "" or the deployment's default;
// otherwise authz.ActionChooseAgentRuntime, and a 403 naming the runtime
// and ending with remedy when the caller is not an administrator. It
// reads the offer's default alone, never which runtimes it offers, so a
// refused caller learns nothing about them: a runtime the deployment does
// not offer, or one this release does not know, is refused the same way.
// Each route runs it before anything else about the runtime. It reports
// whether the request may go on, having written the response when it may
// not.
func authorizeRuntimeChoice(w http.ResponseWriter, r *http.Request, offer agentruntime.Offer, requested agentruntime.Name, remedy string) bool {
	if !choosesRuntime(offer, requested) {
		return true
	}
	ctx := r.Context()
	authUser, ok := platform.UserFromContext(ctx)
	if !ok {
		platform.Logger(ctx).Error("httpapi: no authenticated user in context (route not mounted behind auth.Middleware?)")
		writeError(w, http.StatusInternalServerError, "internal error")
		return false
	}
	err := authz.Authorize(authz.Actor{UserID: authUser.ID, Role: authz.Role(authUser.Role)}, authz.ActionChooseAgentRuntime, authz.Resource{})
	switch {
	case err == nil:
		return true
	case errors.Is(err, authz.ErrForbidden):
		writeError(w, http.StatusForbidden, runtimeChoiceForbiddenMessage(requested, remedy))
		return false
	default:
		platform.Logger(ctx).Error("httpapi: authz.Authorize failed", "error", err, "action", string(authz.ActionChooseAgentRuntime))
		writeError(w, http.StatusInternalServerError, "internal error")
		return false
	}
}

// runtimeChoiceForbiddenMessage is the 403 a caller who is not an
// administrator gets for naming requested, ending with remedy.
func runtimeChoiceForbiddenMessage(requested agentruntime.Name, remedy string) string {
	return fmt.Sprintf("runtime `%s`: only an admin may choose a runtime other than the deployment's default; %s", requested, remedy)
}

// runtimeResolveMessage is the 422 for requested, which the offer refused
// with err (agentruntime.ErrUnknownRuntime or ErrRuntimeNotOffered).
func runtimeResolveMessage(requested agentruntime.Name, err error) string {
	switch {
	case errors.Is(err, agentruntime.ErrUnknownRuntime):
		return fmt.Sprintf("unknown runtime `%s`", requested)
	case errors.Is(err, agentruntime.ErrRuntimeNotOffered) && requested == agentruntime.Pi:
		return "this deployment does not offer `pi`: NARVI_PI_DEFAULT_MODEL is unset"
	default:
		return fmt.Sprintf("this deployment does not offer `%s`", requested)
	}
}

// isRuntimeResolveError reports whether err is the session store's
// refusal of the runtime a create named.
func isRuntimeResolveError(err error) bool {
	return errors.Is(err, agentruntime.ErrUnknownRuntime) || errors.Is(err, agentruntime.ErrRuntimeNotOffered)
}

// runtimeCapabilitiesIn is name's declaration as offer offers it; for a
// runtime offer does not offer -- a pi session created while pi was
// offered, its default model unset since -- the table's
// (agentruntime.Declared), as the dispatch gate reads it.
func runtimeCapabilitiesIn(offer agentruntime.Offer, name agentruntime.Name) agentruntime.Capabilities {
	if offered, ok := offer.Lookup(name); ok {
		return offered.Capabilities
	}
	have, _ := agentruntime.Declared(name)
	return have
}

// modelFactsFunc reads what agentruntime.CheckModel reads of a model on a
// runtime, a model added in Settings included (technical plan §45.3):
// postgres.SessionStore.ModelFacts, through modelcatalog.Resolver, on the
// pool or on the request's own transaction where one is open. Its answer
// is an early refusal's; the dispatch gate, which reads in its own
// transaction, stays the check's authority.
type modelFactsFunc func(ctx context.Context, runtime agentruntime.Name, model string) (agentruntime.ModelFacts, error)

// modelEntry is intrinsicModelRefusal's answer on a model and the effort a
// request names for it.
type modelEntry struct {
	// refusal is the message naming the runtime and the model (and the
	// effort and the levels the model serves, for an effort refusal); ""
	// when the model and the effort pass.
	refusal string
	// onEffort is whether the refusal is the effort's, so the caller names
	// the effort's field rather than the model's.
	onEffort bool
	// effort is the effort to store: on a closed catalogue, the name the
	// runtime serves (an OpenCode name translated, agentruntime.
	// ResolveEffort); otherwise the requested one, unchanged. Nil for nil.
	effort *string
}

// intrinsicModelRefusal is CheckModel's verdict on model at effort, run
// on the session runtime name whose declaration is have, with no
// credential read: the arms a request can be refused on before anything
// is written (no model known passes; a closed catalogue not listing it,
// or listing it only as a model added in Settings that is not active; a
// provider the runtime does not run; one whose credential does not reach
// the runtime yet; on a closed catalogue, an effort the model does not
// serve). The model checked is model, or the runtime's
// default model the control plane knows when model is "" (Offer.
// EffectiveModel), as the dispatch gate checks it, read through facts,
// with the levels the resolver reads for it. The message names the
// runtime and the model. A read that fails is returned, never taken as a
// verdict.
func intrinsicModelRefusal(ctx context.Context, facts modelFactsFunc, offer agentruntime.Offer, name agentruntime.Name, have agentruntime.Capabilities, model string, effort *string) (modelEntry, error) {
	f, err := facts(ctx, name, offer.EffectiveModel(name, model))
	if err != nil {
		return modelEntry{}, err
	}
	f.Effort = effort
	refusal, refused := agentruntime.CheckModel(have, f)
	if refused {
		return modelEntry{refusal: refusal.Message(name, have), onEffort: refusal.Reason == agentruntime.RefusalEffortNotServed}, nil
	}
	return modelEntry{effort: storedEffort(have, f, effort)}, nil
}

// storedEffort is the effort an entry stores for effort on the model f
// reads, once the check passed: on a closed catalogue, the level the
// runtime serves under that name (ResolveEffort translates an OpenCode
// name); effort unchanged otherwise, and nil for nil. The dispatch gate
// reads a row stored before this rule through the same translation.
func storedEffort(have agentruntime.Capabilities, f agentruntime.ModelFacts, effort *string) *string {
	if effort == nil || !have.ClosedCatalogue || f.Model == "" {
		return effort
	}
	resolved, _, refused := agentruntime.ResolveEffort(f.Model, f.Levels, effort, "")
	if refused {
		return effort
	}
	return &resolved
}

// checkRuntimeUpFront is the runtime's half of POST /api/sessions'
// refusals before any write (CreateSessionCore): req's runtime resolved
// through offer (the deployment's default when it names none), then what
// the session's first turn needs of it -- the baseline, and plan_mode for
// a plan-mode session -- then its modelId at its effort and its
// buildModelId at its buildEffort, each run through CheckModel's
// intrinsic arms, read through facts (a model added in Settings and not
// active is refused, and on a closed catalogue an effort the model does
// not serve). Each refusal is a 422 naming the runtime and the
// capability, or the field and the model (the effort's field for an
// effort refusal, naming the effort and the levels the model serves); a
// read that fails is a 500. A buildModelId or a buildEffort is checked
// whenever either is named, plan mode or not: a plan-mode turn sent later
// gives the session a plan, and its approval queues the build turn on the
// stored build model and effort (decideplan.go). A plan-mode session
// naming no build model has the runtime's default model checked in its
// place, the model its build turn runs on; a plan-less session naming
// neither checks nothing more. On success it returns the efforts the
// session stores (storedEffort: the runtime's names on a closed
// catalogue).
func checkRuntimeUpFront(ctx context.Context, offer agentruntime.Offer, facts modelFactsFunc, req restdtos.CreateSessionRequest) (entryEfforts, *CreateSessionError) {
	stored := entryEfforts{effort: (*string)(req.Effort), buildEffort: (*string)(req.BuildEffort)}
	requested := requestedRuntime(req)
	name, err := offer.Resolve(requested)
	if err != nil {
		return entryEfforts{}, &CreateSessionError{Status: http.StatusUnprocessableEntity, Message: runtimeResolveMessage(requested, err)}
	}
	have := runtimeCapabilitiesIn(offer, name)
	if missing := agentruntime.Missing(agentruntime.Needs(agentruntime.TurnFacts{PlanMode: req.PlanMode}), have); len(missing) > 0 {
		return entryEfforts{}, &CreateSessionError{Status: http.StatusUnprocessableEntity, Message: agentruntime.RefusalMessage(name, missing)}
	}
	fields := []struct {
		modelField, effortField string
		model, effort           *string
		check                   bool
		store                   **string
	}{
		{"modelId", "effort", (*string)(req.ModelId), (*string)(req.Effort), true, &stored.effort},
		{"buildModelId", "buildEffort", (*string)(req.BuildModelId), (*string)(req.BuildEffort), req.PlanMode || req.BuildModelId != nil || req.BuildEffort != nil, &stored.buildEffort},
	}
	for _, f := range fields {
		if !f.check {
			continue
		}
		entry, err := intrinsicModelRefusal(ctx, facts, offer, name, have, derefString(f.model), f.effort)
		if err != nil {
			platform.Logger(ctx).Error("httpapi: read the session's model facts failed", "error", err, "field", f.modelField)
			return entryEfforts{}, &CreateSessionError{Status: http.StatusInternalServerError, Message: "internal error"}
		}
		if entry.refusal != "" {
			field := f.modelField
			if entry.onEffort {
				field = f.effortField
			}
			return entryEfforts{}, &CreateSessionError{Status: http.StatusUnprocessableEntity, Message: field + ": " + entry.refusal}
		}
		*f.store = entry.effort
	}
	return stored, nil
}

// turnRuntimeRefusal is POST /api/sessions/{sessionID}/turns' refusal
// before any write (and its MCP twins'), run by createTurnLocked on the
// turn as it would be stored (CreateTurnOptions.CheckSessionRuntime): what
// the turn needs of its session's runtime -- the baseline, and plan_mode
// for a plan-mode turn -- then the model it will run on at its effort
// through CheckModel's intrinsic arms, read through facts, the refusal
// naming that model as modelField ("modelId", or the workflow step's model
// that replaced it), or, for an effort the model does not serve, the
// effort as effortField; "" when the turn may be queued, with the effort
// the turn stores (storedEffort). A read that fails is returned. The
// session's runtime is never re-resolved: it was resolved when the
// session was created, and a runtime the deployment no longer offers is
// the dispatch gate's to refuse.
func turnRuntimeRefusal(ctx context.Context, offer agentruntime.Offer, facts modelFactsFunc, runtime agentruntime.Name, modelID, effort *string, planMode bool, modelField, effortField string) (string, *string, error) {
	have := runtimeCapabilitiesIn(offer, runtime)
	if missing := agentruntime.Missing(agentruntime.Needs(agentruntime.TurnFacts{PlanMode: planMode}), have); len(missing) > 0 {
		return agentruntime.RefusalMessage(runtime, missing), nil, nil
	}
	entry, err := intrinsicModelRefusal(ctx, facts, offer, runtime, have, derefString(modelID), effort)
	if err != nil {
		return "", nil, err
	}
	if entry.refusal == "" {
		return "", entry.effort, nil
	}
	field := modelField
	if entry.onEffort {
		field = effortField
	}
	return field + ": " + entry.refusal, nil, nil
}

// stepModelRefusal is a workflow step's model and effort checked when its
// definition is saved: a definition is bound to no runtime (a lane binds
// per repository), so the step passes when any runtime offer offers can
// run it through CheckModel's intrinsic arms, read through facts -- its
// model at its effort, or, for a step naming no model, the runtime's
// default model the control plane knows at the step's effort (Offer.
// EffectiveModel) -- and a step naming neither passes. When none can, the
// reason names each runtime and why; "" otherwise. The step's effort is
// stored as named: a runtime that reads OpenCode's names may run it. A
// read that fails is returned.
func stepModelRefusal(ctx context.Context, facts modelFactsFunc, offer agentruntime.Offer, model string, effort *string) (string, error) {
	if model == "" && effort == nil {
		return "", nil
	}
	offered := offer.Offered()
	reasons := make([]string, 0, len(offered))
	for _, name := range offered {
		have := runtimeCapabilitiesIn(offer, name)
		effective := offer.EffectiveModel(name, model)
		f, err := facts(ctx, name, effective)
		if err != nil {
			return "", err
		}
		f.Effort = effort
		refusal, refused := agentruntime.CheckModel(have, f)
		if !refused {
			return "", nil
		}
		reason := "`" + string(name) + "`: "
		if model == "" {
			reason += "its default model `" + effective + "`: "
		}
		reasons = append(reasons, reason+refusal.Why(name, have))
	}
	if model == "" {
		return fmt.Sprintf("no runtime this deployment offers can run the effort %s on its default model (%s)", effortLabel(*effort), strings.Join(reasons, "; ")), nil
	}
	if effort != nil {
		return fmt.Sprintf("no runtime this deployment offers can run the model `%s` at the effort %s (%s)", model, effortLabel(*effort), strings.Join(reasons, "; ")), nil
	}
	return fmt.Sprintf("no runtime this deployment offers can run the model `%s` (%s)", model, strings.Join(reasons, "; ")), nil
}

// effortLabel is an effort as a message names it: in backquotes, the
// empty string as "".
func effortLabel(effort string) string {
	if effort == "" {
		return `""`
	}
	return "`" + effort + "`"
}

// entryEfforts are the efforts a session create stores, as
// checkRuntimeUpFront returns them: the first turn's and the build
// turn's, each the runtime's name on a closed catalogue (storedEffort).
type entryEfforts struct {
	effort, buildEffort *string
}

// derefString is *s, "" for nil.
func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
