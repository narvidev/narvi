//go:build integration

package decisioninbox_test

import (
	"context"

	"github.com/narvidev/narvi/internal/app/decisioninbox"
	"github.com/narvidev/narvi/internal/app/ports"
)

// revalidateForMerge runs decisioninbox.RevalidateForMerge and spreads
// its result the way these tests read it: whether the pull request may
// merge, the head it would merge, the refusal's text, and the
// acceptance that let it.
func revalidateForMerge(ctx context.Context, deps decisioninbox.Deps, sourceControl ports.SourceControl, actorGitHubID, repoFullName string, prNumber int, token string) (ok bool, headSHA, reason string, viaAcceptance bool, acceptanceID string, err error) {
	res, err := decisioninbox.RevalidateForMerge(ctx, deps, sourceControl, actorGitHubID, repoFullName, prNumber, token)
	return res.OK, res.HeadSHA, res.Reason, res.ViaAcceptance, res.AcceptanceID, err
}
