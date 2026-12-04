package sessionactor

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/sandbox"
	"github.com/narvidev/narvi/internal/domain/session"
)

// CreatorCredentialWindow says which of a build sandbox's two credential
// windows a gen is inside (technical plan §30.4): its boot, which clones
// and syncs the session's repositories, and the push of a completed
// turn's branch, which this package starts (completeProcessingTurn) and
// ends (push_complete, push_error, a failed send, a new gen). The push
// endpoint (internal/adapters/inbound/httpapi's gitpush.go) accepts a push,
// made with the session creator's credential on the control plane, only
// while Push is open; the scm-credentials endpoint, which serves every
// sandbox the read-only installation token, reads Boot only to decide
// whether a repository the GitHub App is not installed on is named in a
// session warning. No sandbox is served the creator's credential in either.
type CreatorCredentialWindow struct {
	// Boot: sandbox.BootWindow holds for the gen.
	Boot bool
	// Push: sandbox.PushDeliveryOpen holds for the gen.
	Push bool
}

// Open reports whether either window is open.
func (w CreatorCredentialWindow) Open() bool {
	return w.Boot || w.Push
}

// ReadCreatorCredentialWindow reads the windows of sessionID's sandbox at
// gen, the gen the caller authenticated, in one statement
// (SandboxStore.CredentialWindowFacts). deliveryWindow bounds the push's
// delivery stamp, measured on the database's clock, exactly as every
// other reader of that stamp bounds it (session.PRDeliveryOpen with
// platform.Timeouts.MCPStatusDeliveryWindow: the status read, the runway
// gate and the stop hold), so a push that never reports back stops
// counting once that window has passed. Returns pgx.ErrNoRows (unwrapped)
// when the sandbox is no longer at gen.
func ReadCreatorCredentialWindow(ctx context.Context, sandboxes *postgres.SandboxStore, sessionID pgtype.UUID, gen int32, deliveryWindow time.Duration) (CreatorCredentialWindow, error) {
	row, err := sandboxes.CredentialWindowFacts(ctx, sessionID, gen)
	if err != nil {
		return CreatorCredentialWindow{}, err
	}
	return creatorCredentialWindow(row, deliveryWindow), nil
}

// creatorCredentialWindow applies the two predicates to one read of the
// facts.
func creatorCredentialWindow(row sqlcgen.GetSandboxCredentialWindowFactsRow, deliveryWindow time.Duration) CreatorCredentialWindow {
	var preSuspect sandbox.State
	if row.PreSuspectStatus != nil {
		preSuspect = sandbox.State(*row.PreSuspectStatus)
	}
	deliveryOpen := row.PrDeliveryStartedAt.Valid && row.ObservedAt.Valid &&
		session.PRDeliveryOpen(row.PrDeliveryStartedAt.Time, row.ObservedAt.Time, deliveryWindow)
	return CreatorCredentialWindow{
		Boot: sandbox.BootWindow(sandbox.BootWindowFacts{
			Status:           sandbox.State(row.Status),
			PreSuspectStatus: preSuspect,
			TurnDispatched:   row.TurnDispatchedToGen,
		}),
		Push: sandbox.PushDeliveryOpen(sandbox.PushDeliveryFacts{
			SuppressedInShadow: row.PendingPushSuppressedInShadow,
			Cancelled:          row.PendingPushCancelled,
			DeliveryOpen:       deliveryOpen,
		}),
	}
}
