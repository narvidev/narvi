// This file (credentialgate.go) refuses, at the dispatch gate, a turn whose
// model only a personal provider link could run, in a session that never
// resolves that link (technical plan §29.4): a pull request's review
// session, whose creator is merely the first linked person who triggered
// it, or a child session. Its sandbox is never delivered the link
// (httpapi.ProviderCredentialsDelivery, through the same
// credentialscope.Scope), so such a turn could only fail somewhere inside
// the agent runtime with a provider error that names nothing. It is refused
// before it is sent instead, with that reason named: the turn fails,
// never_started; its terminal event and a session warning open with
// providercredential.RefusalPersonalLinkOnly; a review attempt's check
// closes as not completed with the same reason; and a workflow run the
// turn belongs to escalates for a person instead of following an edge
// (workflowengine.OnTurnRefused). It never runs on the link, and never on
// another model in its place.
//
// A model runs on its provider's credential, or on the one its session's
// runtime maps it to (agentruntime.CredentialProvider: pi's openai-codex
// runs on openai's, the ChatGPT link), so a ChatGPT account's model is
// refused like its openai twin, its reason offering no deployment
// credential, which could not run it (agentruntime.LinkOnly).
//
// Only the session creator's own link is known here, so only a model that
// link carries is refused by name. A model no credential this session
// resolves serves -- whoever else holds a link for it -- is dispatched as
// before and fails inside the agent runtime; it runs on nobody's link
// either way.
//
// Bounded twice (dispatchrefusal.go, which runs this check after the
// runtime's capability check and its model check, modelgate.go). Within one round, only the turns pending
// when the round began are ever refused: a turn the refusal itself queued
// is neither refused nor dispatched in that round. Across rounds, a
// refusal queues nothing, because the workflow run escalates rather than
// re-firing the step.
//
// A turn that names no model is not this gate's business: the agent
// runtime picks its default among the credentials the sandbox holds, and
// the sandbox agent removes OpenCode's persisted auth store before every
// boot, so it holds only what was delivered on that boot, never a withheld
// link.

package sessionactor

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/credentialscope"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/providercredential"
	"github.com/narvidev/narvi/internal/domain/reviewcheck"
)

// credentialReads is what one dispatch round reads of its session's
// provider-credential resolution, each read at most once, and only when a
// check of the round needs it: the session's credential scope
// (credentialscope.Load, which reads its github_pr_sessions membership),
// then the providers that resolution reaches with the kind of the
// credential each resolves to, beside the providers its creator's own link
// carries that it withholds (Scope.Providers). The model arm
// (modelgate.go) and the personal-link arm share them.
type credentialReads struct {
	scope    *credentialscope.Scope
	listed   bool
	resolved map[providercredential.Provider]providercredential.Kind
	personal map[providercredential.Provider]bool
}

// roundScope is sessionRow's credential scope, loaded the first time a
// check of the round asks for it. ok is false when the actor holds no
// store to read it with (tests only), and nothing is then known to resolve
// or to be withheld. A read failure is returned, never taken as "nothing
// withheld": planDispatch then dispatches nothing this round.
func (a *Actor) roundScope(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, reads *credentialReads) (credentialscope.Scope, bool, error) {
	if a.stores.githubPRSession == nil || a.stores.providerCredential == nil {
		return credentialscope.Scope{}, false, nil
	}
	if reads.scope == nil {
		scope, err := credentialscope.Load(ctx, a.stores.githubPRSession.WithTx(tx), sessionRow)
		if err != nil {
			return credentialscope.Scope{}, false, fmt.Errorf("sessionactor: dispatch gate: %w", err)
		}
		reads.scope = &scope
	}
	return *reads.scope, true, nil
}

// roundResolution is what sessionRow's resolution reaches, read the first
// time a check of the round asks for it: for each provider, the kind of
// the credential it resolves to, and the providers its creator's link
// carries that it withholds. Both are empty when the actor holds no store
// to read them with (tests only). A read failure is returned.
func (a *Actor) roundResolution(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, reads *credentialReads) (map[providercredential.Provider]providercredential.Kind, map[providercredential.Provider]bool, error) {
	scope, ok, err := a.roundScope(ctx, tx, sessionRow, reads)
	if err != nil || !ok {
		return nil, nil, err
	}
	if !reads.listed {
		resolved, personal, err := scope.Providers(ctx, a.stores.providerCredential(tx))
		if err != nil {
			return nil, nil, fmt.Errorf("sessionactor: dispatch gate: %w", err)
		}
		reads.resolved, reads.personal, reads.listed = resolved, personal, true
	}
	return reads.resolved, reads.personal, nil
}

// personalLinkRefusal reports whether target, a pending turn, names a
// model only a personal link this session withholds could run, and the
// refusal that names it: its reason, which the session warning repeats,
// and the review check's not-assessed reason. A turn naming no model is
// not this gate's business (this file's top comment); neither is a session
// that resolves its creator's link, or has no creator, since nothing is
// withheld from it: the round reads no credential for either.
func (a *Actor) personalLinkRefusal(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, target sqlcgen.Turn, reads *credentialReads) (dispatchRefusal, bool, error) {
	if target.ModelID == nil || *target.ModelID == "" {
		return dispatchRefusal{}, false, nil
	}
	scope, ok, err := a.roundScope(ctx, tx, sessionRow, reads)
	if err != nil || !ok {
		return dispatchRefusal{}, false, err
	}
	if scope.UserID() != nil || scope.Origin.CreatedBy == "" {
		return dispatchRefusal{}, false, nil
	}
	resolved, personal, err := a.roundResolution(ctx, tx, sessionRow, reads)
	if err != nil {
		return dispatchRefusal{}, false, err
	}
	resolvable := make(map[providercredential.Provider]bool, len(resolved))
	for p := range resolved {
		resolvable[p] = true
	}
	// The provider whose credential the model runs on: openai for pi's
	// openai-codex, which runs on the ChatGPT link alone.
	have := a.runtimeCapabilities(sessionAgentRuntime(sessionRow))
	provider, ok := agentruntime.CredentialProvider(have, *target.ModelID)
	if !ok || !providercredential.PersonalLinkOnly(provider, resolvable, personal) {
		return dispatchRefusal{}, false, nil
	}
	_, linkOnly := agentruntime.LinkOnly(have, *target.ModelID)
	reason := providercredential.PersonalLinkOnlyMessage(*target.ModelID, provider, linkOnly)
	return dispatchRefusal{
		reason:      reason,
		warning:     reason,
		notAssessed: reviewcheck.NotAssessedPersonalLinkOnly,
		log:         "sessionactor: turn refused: its model is available only through a personal provider link this session never runs on",
		logAttrs:    []any{"model", *target.ModelID, "provider", string(provider), "refusal", string(providercredential.RefusalPersonalLinkOnly)},
	}, true, nil
}
