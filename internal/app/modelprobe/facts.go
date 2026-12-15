package modelprobe

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/addedmodel"
)

// turnFacts reads, in tx, what one probe turn's verdict reads
// (addedmodel.TurnFacts): its status, its priced steps (turn_step_costs
// above 0) and unpriced ones (turns.unpriced_steps), the runtime its
// dispatch recorded, and, in its window -- from its dispatch watermark to
// the next turn's -- whether a tool call of its main lane got a result
// that is not an error, and its end's provider diagnostic and typed
// refusal. A turn never dispatched has no window.
func (r *Runner) turnFacts(ctx context.Context, tx pgx.Tx, sessionID pgtype.UUID, t sqlcgen.Turn) (addedmodel.TurnFacts, error) {
	f := addedmodel.TurnFacts{Status: string(t.Status), UnpricedSteps: int(t.UnpricedSteps)}
	if t.RuntimeName != nil {
		f.RuntimeName = *t.RuntimeName
	}
	if t.RuntimeVersion != nil {
		f.RuntimeVersion = *t.RuntimeVersion
	}
	turns := r.d.Turns.WithTx(tx)
	priced, err := turns.CountPricedSteps(ctx, t.ID)
	if err != nil {
		return f, fmt.Errorf("count the turn's priced steps: %w", err)
	}
	f.PricedSteps = int(priced)
	if t.DispatchedEventID == nil {
		return f, nil
	}
	next, found, err := turns.NextDispatchedEventID(ctx, sessionID, t.ID, *t.DispatchedEventID)
	if err != nil {
		return f, fmt.Errorf("read the next turn's watermark: %w", err)
	}
	var upto *int64
	if found {
		upto = &next
	}
	events, err := r.d.Events.WithTx(tx).ListProbeTurnEvents(ctx, sessionID, *t.DispatchedEventID, upto)
	if err != nil {
		return f, fmt.Errorf("read the turn's events: %w", err)
	}
	readTurnEvents(events, t.DispatchedMessageID, &f)
	return f, nil
}

// probeEvent is what a probe's verdict reads of a tool call, a tool result
// or a turn's end, decoded leniently: a field of another shape reads as
// absent, never as a failed read.
type probeEvent struct {
	SubTaskID       *string         `json:"subTaskId"`
	CallID          string          `json:"callId"`
	IsError         *bool           `json:"isError"`
	PromptMessageID *string         `json:"promptMessageId"`
	Diagnostic      json.RawMessage `json:"diagnostic"`
	Refusal         json.RawMessage `json:"refusal"`
}

// mainLane reports whether e belongs to its turn's main lane, not a
// sub-task's.
func (e probeEvent) mainLane() bool { return e.SubTaskID == nil || *e.SubTaskID == "" }

// readTurnEvents sets f's tool call and end facts from a turn's window:
// ToolCallSucceeded when a main-lane tool call's result is not an error;
// ProviderDiagnostic and Refusal from the main-lane end whose
// promptMessageId is the turn's dispatched message id, or else the last
// main-lane end of the window. A refusal value this release does not name
// reads as none.
func readTurnEvents(events []sqlcgen.ListProbeTurnEventsRow, dispatchedMessageID *string, f *addedmodel.TurnFacts) {
	calls := map[string]bool{}
	var end *probeEvent
	matched := false
	for _, row := range events {
		var e probeEvent
		if json.Unmarshal(row.Payload, &e) != nil || !e.mainLane() {
			continue
		}
		switch row.Type {
		case "tool_call":
			if e.CallID != "" {
				calls[e.CallID] = true
			}
		case "tool_result":
			if calls[e.CallID] && e.IsError != nil && !*e.IsError {
				f.ToolCallSucceeded = true
			}
		case "execution_complete":
			ours := dispatchedMessageID != nil && e.PromptMessageID != nil && *e.PromptMessageID == *dispatchedMessageID
			if ours || !matched {
				end = &e
				matched = matched || ours
			}
		}
	}
	if end == nil {
		return
	}
	var diagnostic map[string]any
	f.ProviderDiagnostic = json.Unmarshal(end.Diagnostic, &diagnostic) == nil && diagnostic != nil
	var refusal string
	if json.Unmarshal(end.Refusal, &refusal) == nil && (refusal == addedmodel.RefusalModelRefused || refusal == addedmodel.RefusalEffortNotApplied) {
		f.Refusal = refusal
	}
}
