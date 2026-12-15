package modelprobe

import (
	"encoding/json"
	"testing"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/addedmodel"
)

// TestReadTurnEvents: the facts a probe turn's window gives its verdict,
// read leniently and never from a message's text.
func TestReadTurnEvents(t *testing.T) {
	t.Parallel()
	ev := func(kind, payload string) sqlcgen.ListProbeTurnEventsRow {
		return sqlcgen.ListProbeTurnEventsRow{Type: kind, Payload: json.RawMessage(payload)}
	}
	call := ev("tool_call", `{"callId":"c1","toolName":"ls","input":{}}`)
	ok := ev("tool_result", `{"callId":"c1","output":{},"isError":false}`)
	mine := "m1"
	for _, tc := range []struct {
		name   string
		events []sqlcgen.ListProbeTurnEventsRow
		want   addedmodel.TurnFacts
	}{
		{"a tool call that succeeded", []sqlcgen.ListProbeTurnEventsRow{call, ok}, addedmodel.TurnFacts{ToolCallSucceeded: true}},
		{"a tool result with no call", []sqlcgen.ListProbeTurnEventsRow{ok}, addedmodel.TurnFacts{}},
		{"a tool call that errored", []sqlcgen.ListProbeTurnEventsRow{call, ev("tool_result", `{"callId":"c1","output":{},"isError":true}`)}, addedmodel.TurnFacts{}},
		{"a result for another call", []sqlcgen.ListProbeTurnEventsRow{call, ev("tool_result", `{"callId":"c2","output":{},"isError":false}`)}, addedmodel.TurnFacts{}},
		{"a sub-task's tool call", []sqlcgen.ListProbeTurnEventsRow{
			ev("tool_call", `{"callId":"c1","toolName":"ls","input":{},"subTaskId":"st"}`),
			ev("tool_result", `{"callId":"c1","output":{},"isError":false,"subTaskId":"st"}`)}, addedmodel.TurnFacts{}},
		{"its end's diagnostic", []sqlcgen.ListProbeTurnEventsRow{ev("execution_complete", `{"promptMessageId":"m1","diagnostic":{"name":"x"}}`)}, addedmodel.TurnFacts{ProviderDiagnostic: true}},
		{"a null diagnostic", []sqlcgen.ListProbeTurnEventsRow{ev("execution_complete", `{"promptMessageId":"m1","diagnostic":null}`)}, addedmodel.TurnFacts{}},
		{"its end's model refusal", []sqlcgen.ListProbeTurnEventsRow{ev("execution_complete", `{"promptMessageId":"m1","refusal":"model_refused"}`)}, addedmodel.TurnFacts{Refusal: "model_refused"}},
		{"a refusal value not named", []sqlcgen.ListProbeTurnEventsRow{ev("execution_complete", `{"promptMessageId":"m1","refusal":"later"}`)}, addedmodel.TurnFacts{}},
		{"a refusal of another shape", []sqlcgen.ListProbeTurnEventsRow{ev("execution_complete", `{"promptMessageId":"m1","refusal":{"x":1}}`)}, addedmodel.TurnFacts{}},
		{"another turn's end does not count over its own", []sqlcgen.ListProbeTurnEventsRow{
			ev("execution_complete", `{"promptMessageId":"m1"}`),
			ev("execution_complete", `{"promptMessageId":"m0","diagnostic":{"name":"x"}}`)}, addedmodel.TurnFacts{}},
		{"an end with no message id is read when none matches", []sqlcgen.ListProbeTurnEventsRow{ev("execution_complete", `{"refusal":"effort_not_applied"}`)}, addedmodel.TurnFacts{Refusal: "effort_not_applied"}},
		{"a sub-task's end is not the turn's", []sqlcgen.ListProbeTurnEventsRow{ev("execution_complete", `{"subTaskId":"st","diagnostic":{"name":"x"}}`)}, addedmodel.TurnFacts{}},
		{"a payload that does not decode", []sqlcgen.ListProbeTurnEventsRow{ev("tool_call", `not json`), ok}, addedmodel.TurnFacts{}},
	} {
		var got addedmodel.TurnFacts
		readTurnEvents(tc.events, &mine, &got)
		if got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}
