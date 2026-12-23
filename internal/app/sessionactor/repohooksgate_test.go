package sessionactor

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// claimReadTx is a transaction in which every row read answers err.
type claimReadTx struct {
	pgx.Tx
	err error
}

func (tx claimReadTx) QueryRow(context.Context, string, ...any) pgx.Row { return claimReadRow{tx.err} }

type claimReadRow struct{ err error }

func (r claimReadRow) Scan(...any) error { return r.err }

// TestRepoHooksRestoreRefusal_FailsClosedOnAClaimReadFailure: a session
// whose claim could not be read may be a review, so it never restores a
// snapshot whose gen ran the repository's hooks; one with no claim does.
func TestRepoHooksRestoreRefusal_FailsClosedOnAClaimReadFailure(t *testing.T) {
	t.Parallel()
	snapshotID, protocol := "snap-1", "1.31.0"
	ranTheHooks := sqlcgen.Sandbox{SnapshotID: &snapshotID, SnapshotProvenanceID: &snapshotID, SnapshotAgentProtocol: &protocol}
	for _, tc := range []struct {
		name   string
		err    error
		refuse bool
	}{
		{name: "no claim", err: pgx.ErrNoRows},
		{name: "a claim read that failed", err: errors.New("github_pr_sessions read failed"), refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := &Actor{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
			a.stores.githubPRSession = narvipg.NewGitHubPRSessionStore(nil)
			got := a.repoHooksRestoreRefusal(context.Background(), claimReadTx{err: tc.err}, sqlcgen.Session{}, ranTheHooks, snapshotID)
			if (got != nil) != tc.refuse {
				t.Fatalf("refusal = %+v, want one: %v", got, tc.refuse)
			}
			if got != nil && (!got.clear || !strings.Contains(got.warning, "booted with them")) {
				t.Errorf("refusal = %+v, want the snapshot cleared, saying its sandbox booted with the hooks", got)
			}
		})
	}
}
