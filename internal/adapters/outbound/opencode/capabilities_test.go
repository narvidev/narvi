package opencode

import (
	"reflect"
	"testing"

	"github.com/narvidev/narvi/internal/domain/agentruntime"
)

// TestCapabilities_MatchesTheTable: what the adapter declares is exactly
// OpenCode's row of the table the control plane reads at dispatch, and
// its name is the table's.
func TestCapabilities_MatchesTheTable(t *testing.T) {
	t.Parallel()
	want, ok := agentruntime.Declared(agentruntime.OpenCode)
	if !ok {
		t.Fatal("the table has no row for opencode")
	}
	a := &Adapter{}
	if got := a.Capabilities(); !reflect.DeepEqual(got, want) {
		t.Errorf("Capabilities() = %+v, want the table's %+v", got, want)
	}
	if got := a.RuntimeName(); got != string(agentruntime.OpenCode) {
		t.Errorf("RuntimeName() = %q, want %q", got, agentruntime.OpenCode)
	}
}
