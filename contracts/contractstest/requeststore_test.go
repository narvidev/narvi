package contractstest

import (
	"encoding/base64"
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
	"github.com/narvidev/narvi/internal/platform"
)

// TestPrompt_RequestStoreRoundTrip runs §9.2's sequence over a prompt that
// asks for its turn's requests (technical plan §52.4), and holds the key to
// what a prompt that does not ask sends: nothing at all.
func TestPrompt_RequestStoreRoundTrip(t *testing.T) {
	sch := compileSchema(t, "sandbox-ws/v1/commands.schema.json", "")
	storing := true
	cmd := sandboxws.Prompt{
		Type: "prompt", MessageId: "m1", SessionId: testSessionID, Gen: 2, Text: "fix it",
		ScmName: "Ada Lovelace", ScmEmail: "ada@example.com", RequestStore: &storing,
	}
	roundTrip(t, sch, cmd)

	cmd.RequestStore = nil
	data, err := json.Marshal(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "requestStore") {
		t.Errorf("a prompt that does not store marshals as %s, want no requestStore key", data)
	}
	refused := []byte(`{"type":"prompt","messageId":"m1","sessionId":"` + testSessionID +
		`","gen":2,"text":"t","model":null,"effort":null,"scmName":"A","scmEmail":"a@example.com","requestStore":"yes"}`)
	if err := validateJSON(t, sch, refused); err == nil {
		t.Errorf("the schema accepts a requestStore that is not a boolean: %s", refused)
	}
}

// requestSegmentFrame is a valid request_segment frame with fields
// changed: a field set to "" is left out, any other replaces or adds.
func requestSegmentFrame(fields map[string]string) []byte {
	base := map[string]string{
		"type": `"request_segment"`, "messageId": `"request_segment:p1:0"`, "sessionId": `"` + testSessionID + `"`,
		"gen": `3`, "promptMessageId": `"p1"`, "sha256": `"` + strings.Repeat("ab", 32) + `"`,
		"chunk": `0`, "chunks": `1`, "data": `"aGVsbG8="`,
	}
	for k, v := range fields {
		if v == "" {
			delete(base, k)
			continue
		}
		base[k] = v
	}
	parts := make([]string, 0, len(base))
	for k, v := range base {
		parts = append(parts, `"`+k+`":`+v)
	}
	return []byte("{" + strings.Join(parts, ",") + "}")
}

// TestRequestSegmentRoundTrip runs §9.2's sequence over a request_segment
// (technical plan §52.4) and holds the schema to its shape: a chunk named
// by the segment's hex sha256, its place, its count and the prompt it
// belongs to, its data base64. Its upper bounds (512 KiB of data, 129
// chunks) are the control plane's, which checks them before it decodes
// the data: the compatibility checker grades no maximum.
func TestRequestSegmentRoundTrip(t *testing.T) {
	sch := compileSchema(t, "sandbox-ws/v1/events.schema.json", "")
	ackID := "request_segment:p1:0"
	roundTrip(t, sch, sandboxws.RequestSegment{
		Type: "request_segment", MessageId: "p1:0", AckId: &ackID, SessionId: testSessionID, Gen: 3,
		PromptMessageId: "4f9a8c1e-0d7b-4b8e-9a51-2c3d4e5f6a7b", Sha256: strings.Repeat("0f", 32),
		Chunk: 1, Chunks: 2, Data: base64.StdEncoding.EncodeToString([]byte("the second half of a segment")),
		More: []sandboxws.RequestSegmentChunk{{Sha256: strings.Repeat("1e", 32), Chunk: 0, Chunks: 1, Data: "aGVsbG8="}},
	})
	if err := validateJSON(t, sch, requestSegmentFrame(nil)); err != nil {
		t.Fatalf("the base frame must validate: %v", err)
	}
	refused := []struct {
		name   string
		fields map[string]string
	}{
		{"no promptMessageId", map[string]string{"promptMessageId": ""}},
		{"a promptMessageId with a space", map[string]string{"promptMessageId": `"p 1"`}},
		{"a sha256 that is text", map[string]string{"sha256": `"the system prompt"`}},
		{"a negative chunk", map[string]string{"chunk": `-1`}},
		{"no chunk count", map[string]string{"chunks": `0`}},
		{"data shorter than one base64 quantum", map[string]string{"data": `"aGk"`}},
		{"no data", map[string]string{"data": ""}},
		{"a field the event has not", map[string]string{"text": `"the request"`}},
		{"another chunk with no data", map[string]string{"more": `[{"sha256":"` + strings.Repeat("ab", 32) + `","chunk":0,"chunks":1}]`}},
		{"another chunk whose sha256 is text", map[string]string{"more": `[{"sha256":"the rules","chunk":0,"chunks":1,"data":"aGVsbG8="}]`}},
		{"another type's ackId", map[string]string{"ackId": `"execution_complete:x"`}},
	}
	for _, tt := range refused {
		t.Run(tt.name, func(t *testing.T) {
			if err := validateJSON(t, sch, requestSegmentFrame(tt.fields)); err == nil {
				t.Fatalf("the schema accepted %v", tt.fields)
			}
		})
	}
}

// TestRequestSegment_LargestFrameFitsTheEventBound holds technical plan
// §52.4's "every frame under the event bound": an event at both its bounds
// (platform.MaxRequestSegmentChunkBytes of data in platform.
// MaxRequestSegmentEventChunks chunks, each split where its base64 pads
// most), with the largest identifiers its schema admits and the largest
// place and count the control plane accepts, encodes to at most
// platform.MaxEventFrameBytes, the control plane's read limit, and is still
// a valid event.
func TestRequestSegment_LargestFrameFitsTheEventBound(t *testing.T) {
	sch := compileSchema(t, "sandbox-ws/v1/events.schema.json", "")
	maxChunks := platform.MaxTurnRequestStoreBytes/platform.MaxRequestSegmentChunkBytes + 1
	prompt := strings.Repeat("p", 256)
	sha := strings.Repeat("f", 64)
	id := prompt + ":" + sha + ":" + "128"
	ackID := "request_segment:" + id
	evt := sandboxws.RequestSegment{
		Type: "request_segment", SessionId: testSessionID, Gen: math.MaxInt32,
		MessageId: id, AckId: &ackID,
		PromptMessageId: prompt, Sha256: sha, Chunk: maxChunks - 1, Chunks: maxChunks,
	}
	left := platform.MaxRequestSegmentChunkBytes
	encoded := func(size int) string {
		left -= size
		return base64.StdEncoding.EncodeToString(make([]byte, size))
	}
	for range platform.MaxRequestSegmentEventChunks - 1 {
		evt.More = append(evt.More, sandboxws.RequestSegmentChunk{Sha256: sha, Chunk: maxChunks - 1, Chunks: maxChunks, Data: encoded(1)})
	}
	evt.Data = encoded(left)
	data, err := json.Marshal(evt)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > platform.MaxEventFrameBytes {
		t.Fatalf("the largest request_segment is %d bytes, over the event bound of %d", len(data), platform.MaxEventFrameBytes)
	}
	if err := validateJSON(t, sch, data); err != nil {
		t.Fatalf("the largest request_segment does not validate: %v", err)
	}
	var back sandboxws.RequestSegment
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatalf("the largest request_segment does not decode: %v", err)
	}
	t.Logf("largest request_segment: %d bytes of %d", len(data), platform.MaxEventFrameBytes)
}

// TestStepManifest_RequestPartsRoundTrip runs §9.2's sequence over a step
// manifest that lays its request out (technical plan §52.4): parts named
// by sha256 and length, a frame part with no ref. A part carries no text:
// a sha256 that is text, a kind that is a sentence and a ref that is a
// path with a space are each refused.
func TestStepManifest_RequestPartsRoundTrip(t *testing.T) {
	sch := compileSchema(t, "sandbox-ws/v1/events.schema.json", "")
	ref := "call_7"
	sha := strings.Repeat("cd", 32)
	size := 42
	roundTrip(t, sch, sandboxws.StepManifest{
		Type: "step_manifest", MessageId: "m1", SessionId: testSessionID, Gen: 1,
		StepId: "m1.main.1.s", Index: 1, Capture: "recorded", Segmented: true, Rebased: true,
		Entered: []sandboxws.TraceUnit{}, Left: []int{}, Decision: []sandboxws.TraceAction{{Class: "respond"}},
		PayloadSha256: &sha, PayloadBytes: &size,
		RequestParts: []sandboxws.RequestPart{
			{Sha256: strings.Repeat("01", 32), Bytes: 12, Kind: "frame"},
			{Sha256: strings.Repeat("02", 32), Bytes: 30, Kind: "tool_result", Ref: &ref},
		},
	})
	frame := func(parts string) []byte {
		return []byte(`{"type":"step_manifest","messageId":"m1","sessionId":"` + testSessionID +
			`","gen":1,"stepId":"s1","index":1,"capture":"recorded","segmented":true,"rebased":true,"left":[],"entered":[],` +
			`"decision":[{"class":"respond"}],"requestParts":` + parts + `}`)
	}
	part := `{"sha256":"` + strings.Repeat("ab", 32) + `","bytes":10,"kind":"frame"}`
	if err := validateJSON(t, sch, frame(`[`+part+`]`)); err != nil {
		t.Fatalf("a one-part layout must validate: %v", err)
	}
	for _, tt := range []struct{ name, parts string }{
		{"an empty layout", `[]`},
		{"a sha256 that is text", strings.Replace(`[`+part+`]`, strings.Repeat("ab", 32), "you are a helpful agent", 1)},
		{"a kind that is a sentence", strings.Replace(`[`+part+`]`, `"frame"`, `"The Frame"`, 1)},
		{"a ref with a space", strings.Replace(`[`+part+`]`, `"kind":"frame"`, `"kind":"tool_result","ref":"a b"`, 1)},
		{"an empty part", strings.Replace(`[`+part+`]`, `"bytes":10`, `"bytes":0`, 1)},
		{"the part's bytes", strings.Replace(`[`+part+`]`, `"kind":"frame"`, `"kind":"frame","data":"aGVsbG8="`, 1)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := validateJSON(t, sch, frame(tt.parts)); err == nil {
				t.Fatalf("the schema accepted %s", tt.parts)
			}
		})
	}
}

// TestStepManifest_LayoutBoundIsWhatAFrameCarries holds
// decisiontrace.MaxRequestParts to the frame a layout travels in: a
// manifest laying out that many of the shortest parts fits the event
// bound, so the bound is one a layout can meet, and a twentieth more does
// not, so it is no looser than the frame's own.
func TestStepManifest_LayoutBoundIsWhatAFrameCarries(t *testing.T) {
	sha, size := strings.Repeat("cd", 32), decisiontrace.MaxRequestParts
	frame := func(parts int) int {
		m := sandboxws.StepManifest{
			Type: "step_manifest", MessageId: "m1", SessionId: testSessionID, Gen: 1,
			StepId: "m1.main.1.s", Index: 1, Capture: "recorded", Segmented: true, Rebased: true,
			Entered: []sandboxws.TraceUnit{}, Left: []int{}, Decision: []sandboxws.TraceAction{{Class: "respond"}},
			PayloadSha256: &sha, PayloadBytes: &size,
			RequestParts: make([]sandboxws.RequestPart, parts),
		}
		for i := range m.RequestParts {
			m.RequestParts[i] = sandboxws.RequestPart{Sha256: sha, Bytes: 1, Kind: "x"}
		}
		data, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return len(data)
	}
	if got := frame(decisiontrace.MaxRequestParts); got > platform.MaxEventFrameBytes {
		t.Fatalf("a layout of %d parts is a frame of %d bytes, over the event bound of %d: no layout meets the bound",
			decisiontrace.MaxRequestParts, got, platform.MaxEventFrameBytes)
	}
	if more := decisiontrace.MaxRequestParts * 21 / 20; frame(more) <= platform.MaxEventFrameBytes {
		t.Fatalf("a layout of %d parts still fits the event bound: the bound of %d refuses layouts a frame carries",
			more, decisiontrace.MaxRequestParts)
	}
}
