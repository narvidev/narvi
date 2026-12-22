package turn_test

import (
	"testing"

	"github.com/narvidev/narvi/internal/domain/turn"
)

func TestEndMetricReason(t *testing.T) {
	t.Parallel()

	reason := func(s string) *string { return &s }
	tests := []struct {
		name      string
		from      turn.State
		trigger   turn.Trigger
		endReason *string
		want      string
		wantOK    bool
	}{
		{"a completed turn", turn.StateProcessing, turn.TriggerComplete, nil, "none", true},
		{"a completed turn with a stray end reason", turn.StateProcessing, turn.TriggerComplete, reason(turn.EndReasonSpendCap), "none", true},
		{"the agent's failure", turn.StateProcessing, turn.TriggerFail, nil, "failed", true},
		{"the turn's deadline", turn.StateProcessing, turn.TriggerTimeout, nil, "timeout", true},
		{"a cancel while processing", turn.StateProcessing, turn.TriggerCancel, nil, "cancelled", true},
		{"a cancel while pending", turn.StatePending, turn.TriggerCancel, nil, "cancelled", true},
		{"given up on while pending", turn.StatePending, turn.TriggerAbandon, nil, "never_started", true},
		{"given up on once dispatched", turn.StateDispatched, turn.TriggerAbandon, nil, "never_started", true},
		{"a moved context", turn.StatePending, turn.TriggerAbandon, reason(turn.EndReasonContextMoved), "context_moved", true},
		{"a spent cap", turn.StatePending, turn.TriggerAbandon, reason(turn.EndReasonSpendCap), "spend_cap", true},
		{"no progress", turn.StatePending, turn.TriggerAbandon, reason(turn.EndReasonNoProgress), "no_progress", true},
		{"an end reason this release does not know", turn.StatePending, turn.TriggerAbandon, reason("a_later_reason"), "never_started", true},
		{"a dispatch ends nothing", turn.StatePending, turn.TriggerDispatch, nil, "", false},
		{"a dispatch with a stray end reason ends nothing", turn.StatePending, turn.TriggerDispatch, reason(turn.EndReasonSpendCap), "", false},
		{"a start ends nothing", turn.StateDispatched, turn.TriggerStartProcessing, nil, "", false},
		{"an edge the machine does not have", turn.StatePending, turn.TriggerComplete, nil, "", false},
		{"out of a terminal state", turn.StateFailed, turn.TriggerCancel, nil, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, ok := turn.EndMetricReason(tt.from, tt.trigger, tt.endReason)
			if got != tt.want || ok != tt.wantOK {
				t.Errorf("EndMetricReason(%s, %s, %v) = (%q, %v), want (%q, %v)", tt.from, tt.trigger, tt.endReason, got, ok, tt.want, tt.wantOK)
			}
		})
	}
}
