package httpapi

import (
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// TestRepairToReadoutWire_RethinkOfAFindingWithNoScope proves the server's
// rethink does not depend on the reviewer having written a scope (§26.1): a
// finding that names a class and no scope is served the rethink and the
// earlier finding, and no reportedRepairScope.
func TestRepairToReadoutWire_RethinkOfAFindingWithNoScope(t *testing.T) {
	t.Parallel()

	f := reviewpost.Finding{IdentityHash: "later", DefectClass: review.DefectClassErrorPath}
	var out restdtos.ReviewReadoutFinding
	repairToReadoutWire(&out, f, map[string]reviewpost.RethinkCause{"later": {IdentityHash: "earlier", HeadSHA: "head"}})

	if out.RepairScope == nil || *out.RepairScope != restdtos.ReviewReadoutFindingRepairScopeRethink {
		t.Errorf("repairScope = %v, want rethink", out.RepairScope)
	}
	if out.RethinkAfter == nil || out.RethinkAfter.IdentityHash != "earlier" || out.RethinkAfter.HeadSha == nil || *out.RethinkAfter.HeadSha != "head" {
		t.Errorf("rethinkAfter = %+v, want the earlier finding at its head", out.RethinkAfter)
	}
	if out.ReportedRepairScope != nil {
		t.Errorf("reportedRepairScope = %q, want none: the reviewer wrote no scope", *out.ReportedRepairScope)
	}
}
