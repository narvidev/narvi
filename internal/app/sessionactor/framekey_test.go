package sessionactor

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/turn"
)

// interruptionValues are interruption values an execution_complete can
// carry: the one this release knows, values a later release could add,
// and values the contract does not allow at all.
var interruptionValues = []string{
	`"sandbox_stopping"`, `"sandbox_lifetime"`, `"x"`, `""`, `null`, `1`, `1e400`, `true`, `{}`, `{"kind":"sandbox_stopping"}`, `[]`,
}

// TestDecodeExecutionComplete_AnyInterruptionValueKeepsTheFrame pins that
// an execution_complete's interruption can never cost the turn its end
// (technical plan §35.4): whatever the key holds, under its own name or in
// another case, which encoding/json also matches, the frame decodes field
// for field as the same frame without the key does -- as it did before the
// generated type named the key. The generated decode itself refuses every
// value but the one this release knows.
func TestDecodeExecutionComplete_AnyInterruptionValueKeepsTheFrame(t *testing.T) {
	t.Parallel()
	const base = `"type":"execution_complete","messageId":"m1","sessionId":"s","gen":2,"ackId":"execution_complete:m1","outcome":"cancelled","reason":"opencode: turn context canceled before completion","diagnostic":{"message":"interrupted"}`
	var want sandboxws.ExecutionComplete
	if err := json.Unmarshal([]byte(`{`+base+`}`), &want); err != nil {
		t.Fatalf("decode the frame without the key: %v", err)
	}
	for _, key := range []string{"interruption", "Interruption", "INTERRUPTION"} {
		for _, value := range interruptionValues {
			raw := json.RawMessage(`{` + base + `,"` + key + `":` + value + `}`)
			t.Run(key+"="+value, func(t *testing.T) {
				t.Parallel()
				got, err := decodeExecutionComplete(raw)
				if err != nil {
					t.Fatalf("decodeExecutionComplete(%s): %v, want the frame decoded", raw, err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("decodeExecutionComplete(%s) = %+v, want %+v: what the frame decodes to without the key", raw, got, want)
				}
				if got.Outcome != sandboxws.ExecutionCompleteOutcomeCancelled || got.Reason == nil || *got.Reason != turn.LegacyInterruptionReason {
					t.Errorf("decodeExecutionComplete(%s) = outcome %q reason %v, want cancelled with its reason", raw, got.Outcome, got.Reason)
				}
			})
		}
	}

	// The generated decode refuses a value this release does not know, so
	// a decode that kept the key would cost a later agent's end its turn.
	var generated sandboxws.ExecutionComplete
	if err := json.Unmarshal([]byte(`{`+base+`,"interruption":"sandbox_lifetime"}`), &generated); err == nil {
		t.Error("the generated decode accepts an interruption it does not know; this test no longer shows why the key is stripped")
	}
}

// TestDecodeExecutionComplete_AnyRefusalValueKeepsTheFrame pins that an
// execution_complete's refusal (contracts 1.44.0) can never cost the turn
// its end either: whatever the key holds, in any case, beside an
// interruption or not, the frame decodes field for field as the same
// frame without it does. The generated decode itself refuses every value
// but the two this release knows.
func TestDecodeExecutionComplete_AnyRefusalValueKeepsTheFrame(t *testing.T) {
	t.Parallel()
	const base = `"type":"execution_complete","messageId":"m1","sessionId":"s","gen":2,"ackId":"execution_complete:m1","outcome":"failed","reason":"pi: model anthropic/claude-next at effort \"max\" was refused"`
	var want sandboxws.ExecutionComplete
	if err := json.Unmarshal([]byte(`{`+base+`}`), &want); err != nil {
		t.Fatalf("decode the frame without the key: %v", err)
	}
	values := []string{`"model_refused"`, `"effort_not_applied"`, `"provider_refused"`, `""`, `null`, `1`, `true`, `{}`, `[]`}
	for _, key := range []string{"refusal", "Refusal", "REFUSAL"} {
		for _, value := range values {
			for _, beside := range []string{"", `,"interruption":"sandbox_lifetime"`} {
				raw := json.RawMessage(`{` + base + `,"` + key + `":` + value + beside + `}`)
				t.Run(string(raw), func(t *testing.T) {
					t.Parallel()
					got, err := decodeExecutionComplete(raw)
					if err != nil {
						t.Fatalf("decodeExecutionComplete(%s): %v, want the frame decoded", raw, err)
					}
					if !reflect.DeepEqual(got, want) {
						t.Errorf("decodeExecutionComplete(%s) = %+v, want %+v: what the frame decodes to without the key", raw, got, want)
					}
				})
			}
		}
	}
	var generated sandboxws.ExecutionComplete
	if err := json.Unmarshal([]byte(`{`+base+`,"refusal":"provider_refused"}`), &generated); err == nil {
		t.Error("the generated decode accepts a refusal it does not know; this test no longer shows why the key is stripped")
	}
}

// TestDecodeExecutionComplete_KeepsPromptMessageId pins that the control
// plane's own decode of an end strips only its interruption: the prompt the
// end names (contracts 1.42.0, technical plan §6.1) comes through it, an
// interrupted end's included, and an end from an agent built before that
// release, which lacks the key, still decodes, with no prompt named.
func TestDecodeExecutionComplete_KeepsPromptMessageId(t *testing.T) {
	t.Parallel()
	const base = `"type":"execution_complete","messageId":"m1","sessionId":"s","gen":2,"ackId":"execution_complete:m1","outcome":"cancelled","reason":"opencode: turn context canceled before completion"`
	const promptID = "6f0c2a8e-3d5b-4c1e-9a7f-2b8d4e6a1c3f"
	for _, tc := range []struct {
		name string
		raw  string
		want *string
	}{
		{name: "named", raw: `{` + base + `,"promptMessageId":"` + promptID + `"}`, want: strPtr(promptID)},
		{name: "named, beside an interruption", raw: `{` + base + `,"interruption":"sandbox_stopping","promptMessageId":"` + promptID + `"}`, want: strPtr(promptID)},
		{name: "named, beside an interruption this release does not know", raw: `{` + base + `,"promptMessageId":"` + promptID + `","interruption":"sandbox_lifetime"}`, want: strPtr(promptID)},
		{name: "absent, an agent built before 1.42.0", raw: `{` + base + `}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := decodeExecutionComplete(json.RawMessage(tc.raw))
			if err != nil {
				t.Fatalf("decodeExecutionComplete(%s): %v, want the frame decoded", tc.raw, err)
			}
			if !reflect.DeepEqual(got.PromptMessageId, tc.want) {
				t.Errorf("decodeExecutionComplete(%s).PromptMessageId = %v, want %v", tc.raw, derefOr(got.PromptMessageId), derefOr(tc.want))
			}
		})
	}
}

func derefOr(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

// TestReportedInterruption pins how the control plane reads an
// execution_complete's interruption (technical plan §35.4): on its own,
// leniently, any non-empty string counting -- a value a later release
// adds included -- and nothing for a key that is absent, null, empty or
// not a string. The reason and the diagnostic are never read.
func TestReportedInterruption(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		raw      string
		want     string
		reported bool
	}{
		{name: "the value this release knows", raw: `{"type":"execution_complete","outcome":"cancelled","interruption":"sandbox_stopping"}`, want: "sandbox_stopping", reported: true},
		{name: "a value a later release adds", raw: `{"outcome":"failed","interruption":"sandbox_lifetime"}`, want: "sandbox_lifetime", reported: true},
		{name: "on a completed end, read all the same", raw: `{"outcome":"completed","interruption":"sandbox_stopping"}`, want: "sandbox_stopping", reported: true},
		{name: "absent", raw: `{"type":"execution_complete","outcome":"cancelled","reason":"opencode: turn context canceled before completion"}`},
		{name: "null", raw: `{"interruption":null}`},
		{name: "empty", raw: `{"interruption":""}`},
		{name: "a number", raw: `{"interruption":1}`},
		{name: "a boolean", raw: `{"interruption":true}`},
		{name: "an object", raw: `{"interruption":{"kind":"sandbox_stopping"}}`},
		{name: "a list", raw: `{"interruption":["sandbox_stopping"]}`},
		{name: "only inside the diagnostic", raw: `{"diagnostic":{"interruption":"sandbox_stopping","message":"after 3600 seconds"}}`},
		{name: "a reason that names it", raw: `{"outcome":"cancelled","reason":"interruption: sandbox_stopping after 3600s"}`},
		{name: "a frame that is not JSON", raw: `{"interruption":"sandbox_stopping"`},
		{name: "a frame that is not an object", raw: `["sandbox_stopping"]`},
		{name: "the key in another case, as the generated decode matches it", raw: `{"Interruption":"sandbox_stopping"}`, want: "sandbox_stopping", reported: true},
		{name: "the last of two members wins", raw: `{"interruption":"sandbox_stopping","Interruption":null}`},
		{name: "the last of two members wins, a value", raw: `{"interruption":7,"interruption":"sandbox_stopping"}`, want: "sandbox_stopping", reported: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, reported := reportedInterruption(json.RawMessage(tc.raw))
			if got != tc.want || reported != tc.reported {
				t.Errorf("reportedInterruption(%s) = (%q, %v), want (%q, %v)", tc.raw, got, reported, tc.want, tc.reported)
			}
		})
	}
}

// runtimeNameValues are runtimeName values a ready can carry: the names
// this release knows, a later runtime's, and values outside the pattern.
var runtimeNameValues = []string{
	`"pi"`, `"opencode"`, `"later-runtime"`, `"Pi"`, `"pi@1.8.0"`, `""`, `null`, `7`, `{}`, `["pi"]`,
}

// TestDecodeReady_AnyRuntimeNameKeepsTheFrame: a ready's runtimeName can
// never cost it its capabilities (technical plan §45.3): whatever
// the key holds, under its own name or in another case, beside a
// lifetimeRemainingSeconds or not, the frame decodes field for field as
// the same frame without the key does. The generated decode itself
// refuses a value outside the pattern.
func TestDecodeReady_AnyRuntimeNameKeepsTheFrame(t *testing.T) {
	t.Parallel()
	const base = `"type":"ready","messageId":"m1","sessionId":"s","gen":2,"timestamp":"2026-12-09T10:00:00Z","agentVersion":"v1","imageDigest":"d","capabilities":{"promptReceipt":true,"maxFrameBytes":4096}`
	var want sandboxws.Ready
	if err := json.Unmarshal([]byte(`{`+base+`}`), &want); err != nil {
		t.Fatal(err)
	}
	for _, value := range runtimeNameValues {
		for _, key := range []string{"runtimeName", "RuntimeName", "runtimename"} {
			for _, lifetime := range []string{"", `,"lifetimeRemainingSeconds":60.5`} {
				raw := `{` + base + lifetime + `,"` + key + `":` + value + `}`
				got, err := decodeReady(json.RawMessage(raw))
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("decodeReady(%s) = %+v, %v; want %+v", raw, got, err, want)
				}
			}
		}
	}
}

// TestReportedRuntimeName: a runtime name is read only from a non-empty
// string within the pattern; anything else is not reported.
func TestReportedRuntimeName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		member string
		want   string
		ok     bool
	}{
		{`,"runtimeName":"pi"`, "pi", true},
		{`,"runtimeName":"opencode"`, "opencode", true},
		{`,"RuntimeName":"pi"`, "pi", true},
		{`,"runtimeName":"opencode","runtimeName":"pi"`, "pi", true},
		{``, "", false},
		{`,"runtimeName":null`, "", false},
		{`,"runtimeName":""`, "", false},
		{`,"runtimeName":"Pi"`, "", false},
		{`,"runtimeName":"pi@1.8.0"`, "", false},
		{`,"runtimeName":7`, "", false},
	} {
		raw := json.RawMessage(`{"type":"ready","gen":1` + tc.member + `}`)
		got, ok := reportedRuntimeName(raw)
		if got != tc.want || ok != tc.ok {
			t.Errorf("reportedRuntimeName(%s) = %q, %v; want %q, %v", raw, got, ok, tc.want, tc.ok)
		}
	}
	if _, ok := reportedRuntimeName(json.RawMessage(`not json`)); ok {
		t.Error("a frame that is not an object reported a runtime")
	}
}

// TestDeclaresModel_OfTheLiveGenAlone: a gen recorded for either
// capability counts only while it is the sandbox's live gen. An older
// replica that handles a respawned gen's ready records models_file_gen
// alone, and leaves models_file_opened_gen at the gen before it.
func TestDeclaresModel_OfTheLiveGenAlone(t *testing.T) {
	t.Parallel()
	gen := func(n int32) *int32 { return &n }
	const first, opened = "openai/large-1", "groq/large-1"
	for _, tc := range []struct {
		name                  string
		modelsFile, opensGen  *int32
		wantFirst, wantOpened bool
	}{
		{"both of the live gen", gen(2), gen(2), true, true},
		{"the models file alone", gen(2), nil, true, false},
		{"the opened entries of the gen before", gen(2), gen(1), true, false},
		{"both of the gen before", gen(1), gen(1), false, false},
		{"the opened entries without the models file", nil, gen(2), false, false},
		{"neither", nil, nil, false, false},
	} {
		row := sqlcgen.Sandbox{Gen: 2, ModelsFileGen: tc.modelsFile, ModelsFileOpenedGen: tc.opensGen}
		if got := declaresModel(row, first); got != tc.wantFirst {
			t.Errorf("%s: declaresModel(%s) = %v, want %v", tc.name, first, got, tc.wantFirst)
		}
		if got := declaresModel(row, opened); got != tc.wantOpened {
			t.Errorf("%s: declaresModel(%s) = %v, want %v", tc.name, opened, got, tc.wantOpened)
		}
	}
}

// TestReadyAdvertisesModelsFile: a ready advertises the models file only
// with capabilities.modelsFile true, and the opened providers' entries only
// with modelsFileOpened true; a ready that fails its decode counts as
// advertising neither.
func TestReadyAdvertisesModelsFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw              string
		want, wantOpened bool
	}{
		{`{"type":"ready","messageId":"m","sessionId":"s","gen":1,"timestamp":"2026-10-01T12:00:00Z","agentVersion":"dev","imageDigest":"unknown","capabilities":{"modelsFile":true,"modelsFileOpened":true}}`, true, true},
		{`{"type":"ready","messageId":"m","sessionId":"s","gen":1,"timestamp":"2026-10-01T12:00:00Z","agentVersion":"dev","imageDigest":"unknown","capabilities":{"modelsFile":true,"modelsFileOpened":false}}`, true, false},
		{`{"type":"ready","messageId":"m","sessionId":"s","gen":1,"timestamp":"2026-10-01T12:00:00Z","agentVersion":"dev","imageDigest":"unknown","capabilities":{"modelsFile":true}}`, true, false},
		{`{"type":"ready","messageId":"m","sessionId":"s","gen":1,"timestamp":"2026-10-01T12:00:00Z","agentVersion":"dev","imageDigest":"unknown","capabilities":{"modelsFile":false}}`, false, false},
		{`{"type":"ready","messageId":"m","sessionId":"s","gen":1,"timestamp":"2026-10-01T12:00:00Z","agentVersion":"dev","imageDigest":"unknown","capabilities":{}}`, false, false},
		{`{"type":"ready","messageId":"m","sessionId":"s","gen":1,"timestamp":"2026-10-01T12:00:00Z","agentVersion":"dev","imageDigest":"unknown"}`, false, false},
		{`{"type":"ready","gen":"one","capabilities":{"modelsFile":true,"modelsFileOpened":true}}`, false, false},
	} {
		if got, opened := readyAdvertisesModelsFile(json.RawMessage(tc.raw)); got != tc.want || opened != tc.wantOpened {
			t.Errorf("readyAdvertisesModelsFile(%s) = %v, %v, want %v, %v", tc.raw, got, opened, tc.want, tc.wantOpened)
		}
	}
}
