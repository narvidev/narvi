package controlplane

import (
	"testing"

	"github.com/narvidev/narvi/internal/app/outboxworker"
	"github.com/narvidev/narvi/internal/domain/platformswitch"
)

// TestGitHubOutboundKinds_HeldByGitHubOutbound pins the outbox's surface
// table against this package's list of GitHub outbound kinds (technical
// plan §40.2's amendment): every kind GitHub outbound registers is held
// by GitHub outbound's runtime switch, so turning GitHub outbound off at
// runtime holds exactly the deliveries its environment off would not
// register.
func TestGitHubOutboundKinds_HeldByGitHubOutbound(t *testing.T) {
	if len(githubOutboundKinds) == 0 {
		t.Fatal("githubOutboundKinds is empty; the test is vacuous")
	}
	for _, kind := range githubOutboundKinds {
		if s, gated := outboxworker.SurfaceOf(kind); !gated || s != platformswitch.OutboundGitHub {
			t.Errorf("outboxworker.SurfaceOf(%q) = (%q, %v), want %q", kind, s, gated, platformswitch.OutboundGitHub)
		}
	}
}
