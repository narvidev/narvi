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
// Only the session creator's own link is known here, so only a model that
// link carries is refused by name. A model no credential this session
// resolves serves -- whoever else holds a link for it -- is dispatched as
// before and fails inside the agent runtime; it runs on nobody's link
// either way.
//
// Bounded twice (dispatchrefusal.go, which runs this check after the
// runtime's capability check). Within one round, only the turns pending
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
	"github.com/narvidev/narvi/internal/domain/providercredential"
	"github.com/narvidev/narvi/internal/domain/reviewcheck"
)

// personalLinkGate is what one planDispatch round needs to know to refuse
// a turn: the providers the session's resolution reaches, and those its
// creator's own link carries that the resolution withholds. Loaded at most
// once per round, and only when the turn about to be dispatched names a
// model.
type personalLinkGate struct {
	resolvable map[providercredential.Provider]bool
	personal   map[providercredential.Provider]bool
}

// loadPersonalLinkGate reads sessionRow's credential scope -- its
// github_pr_sessions membership included, read here, in this transaction --
// and, when the scope withholds its creator's link, which providers fall on
// each side. A read failure is returned, never taken as "nothing
// withheld": planDispatch then dispatches nothing this round.
func (a *Actor) loadPersonalLinkGate(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session) (personalLinkGate, error) {
	if a.stores.githubPRSession == nil || a.stores.providerCredential == nil {
		return personalLinkGate{}, nil
	}
	scope, err := credentialscope.Load(ctx, a.stores.githubPRSession.WithTx(tx), sessionRow)
	if err != nil {
		return personalLinkGate{}, fmt.Errorf("sessionactor: personal-link gate: %w", err)
	}
	if scope.UserID() != nil || scope.Origin.CreatedBy == "" {
		// The session resolves its creator's link, or has no creator:
		// nothing is withheld, so nothing can be refused for it.
		return personalLinkGate{}, nil
	}
	resolvable, personal, err := scope.Providers(ctx, a.stores.providerCredential.WithTx(tx))
	if err != nil {
		return personalLinkGate{}, fmt.Errorf("sessionactor: personal-link gate: %w", err)
	}
	return personalLinkGate{resolvable: resolvable, personal: personal}, nil
}

// personalLinkRefusal reports whether target, a pending turn, names a
// model only a personal link this session withholds could run (gate,
// loaded once per round by the caller), and the refusal that names it:
// its reason, which the session warning repeats, and the review check's
// not-assessed reason. A turn naming no model is not this gate's business
// (this file's top comment).
func personalLinkRefusal(target sqlcgen.Turn, gate personalLinkGate) (dispatchRefusal, bool) {
	if target.ModelID == nil || *target.ModelID == "" {
		return dispatchRefusal{}, false
	}
	provider, refused := providercredential.PersonalLinkOnly(*target.ModelID, gate.resolvable, gate.personal)
	if !refused {
		return dispatchRefusal{}, false
	}
	reason := providercredential.PersonalLinkOnlyMessage(*target.ModelID, provider)
	return dispatchRefusal{
		reason:      reason,
		warning:     reason,
		notAssessed: reviewcheck.NotAssessedPersonalLinkOnly,
		log:         "sessionactor: turn refused: its model is available only through a personal provider link this session never runs on",
		logAttrs:    []any{"model", *target.ModelID, "provider", string(provider), "refusal", string(providercredential.RefusalPersonalLinkOnly)},
	}, true
}
