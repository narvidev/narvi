package influence

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/addedmodel"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
	"github.com/narvidev/narvi/internal/domain/modelrelay"
)

func arm(t testing.TB, r *Request, candidates []Candidate, mask Mask, removal Removal) []byte {
	t.Helper()
	out, err := r.Arm(candidates, mask, removal)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// admitted holds an arm to what the model relay lets through to the
// provider.
func admitted(t testing.TB, body []byte, betas string) {
	t.Helper()
	var asked struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &asked); err != nil {
		t.Fatal(err)
	}
	model := modelrelay.Model{ID: asked.Model, Prices: addedmodel.Prices{Input: 1, Output: 1}}
	if _, err := modelrelay.AdmitAnthropic(body, []string{betas}, []modelrelay.Model{model}); err != nil {
		t.Errorf("the relay refuses the arm: %v", err)
	}
}

const pinnedBetas = "mid-conversation-output-config-2026-07-01,thinking-binding-controls-2026-08-01,inline-tools-2026-09-15"

// expected is what an arm must hold, worked out apart on the decoded
// request: no thinking block, no message left empty by it, each result in
// removed replaced, each text in cuts replaced in the system text.
func expected(t testing.TB, body []byte, removed map[string]bool, cuts map[string]string) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	var messages []any
	for _, m := range doc["messages"].([]any) {
		message := m.(map[string]any)
		blocks, ok := message["content"].([]any)
		if !ok {
			messages = append(messages, m)
			continue
		}
		kept := []any{}
		for _, b := range blocks {
			block := b.(map[string]any)
			if block["type"] == "thinking" || block["type"] == "redacted_thinking" {
				continue
			}
			if id, _ := block["tool_use_id"].(string); removed[id] {
				block["content"] = Placeholder
			}
			kept = append(kept, b)
		}
		if len(kept) > 0 || len(blocks) == 0 {
			message["content"] = kept
			messages = append(messages, m)
		}
	}
	doc["messages"] = messages
	system := doc["system"].([]any)[0].(map[string]any)
	for old, with := range cuts {
		if !strings.Contains(system["text"].(string), old) {
			t.Fatalf("the system text holds no %q", old)
		}
		system["text"] = strings.Replace(system["text"].(string), old, with, 1)
	}
	return doc
}

const (
	instructionsText = "\n\n<addendum>\nNARVI-INSTRUCTIONS: keep a pull request small, and say \"why\" (été 🚀).\n</addendum>"
	tidyText         = "\n  <skill>\n    <name>tidy</name>\n    <description>TIDY-LISTING</description>\n    <location>/skills/tidy/SKILL.md</location>\n  </skill>"
	releaseText      = "\n  <skill>\n    <name>release</name>\n    <description>RELEASE-LISTING</description>\n    <location>/skills/release/SKILL.md</location>\n  </skill>"
)

// TestArm_RemovesWhatItsMaskNames compares every arm a measure of the fifth
// step can send, for both removals, with the same change made apart on the
// decoded request, and holds it to the relay's own reading.
func TestArm_RemovesWhatItsMaskNames(t *testing.T) {
	t.Parallel()
	r := placed(t, readLane(t), 5)
	candidates := r.Candidates(Guidance)
	// By candidate: AGENTS.md read twice, the ADR with main.go, the skill's
	// body, then three parts of the system text.
	results := [][]string{{"toolu_a", "toolu_g"}, {"toolu_b"}, {"toolu_c"}, nil, nil, nil}
	texts := []string{"", "", "", instructionsText, tidyText, releaseText}
	if len(candidates) != len(results) {
		t.Fatalf("%d candidates, want %d", len(candidates), len(results))
	}
	for _, removal := range []Removal{RemoveByPlaceholder, RemoveByDeletion} {
		for from := 0; from <= len(candidates); from++ {
			for to := from; to <= len(candidates); to++ {
				removed, cuts := map[string]bool{}, map[string]string{}
				for i := from; i < to; i++ {
					for _, id := range results[i] {
						removed[id] = true
					}
					if texts[i] != "" {
						cuts[texts[i]] = map[Removal]string{RemoveByPlaceholder: "\n" + Placeholder}[removal]
					}
				}
				got := arm(t, r, candidates, Mask{from, to}, removal)
				var doc map[string]any
				if err := json.Unmarshal(got, &doc); err != nil {
					t.Fatal(err)
				}
				if want := expected(t, r.body, removed, cuts); !reflect.DeepEqual(doc, want) {
					t.Errorf("mask [%d, %d), removal %d:\n%s", from, to, removal, got)
				}
				if again := arm(t, r, candidates, Mask{from, to}, removal); !bytes.Equal(got, again) {
					t.Errorf("mask [%d, %d): two arms differ", from, to)
				}
				if a, b := bytes.Count(got, []byte("cache_control")), bytes.Count(r.body, []byte("cache_control")); a != b {
					t.Errorf("mask [%d, %d): %d cache markers, the request had %d", from, to, a, b)
				}
				admitted(t, got, pinnedBetas)
			}
		}
	}
}

// TestArm_NoThinkingInAnyArm: the baseline included, on every step of the
// lane and on every request the pinned pi was recorded sending, each still a
// request the relay lets through.
func TestArm_NoThinkingInAnyArm(t *testing.T) {
	t.Parallel()
	thinking := [][]byte{[]byte(`"thinking","thinking"`), []byte("redacted_thinking"), []byte("signature"), []byte("THINKING")}
	check := func(name string, r *Request, betas string, had bool) {
		held := false
		candidates := r.Candidates(Guidance)
		for _, mask := range []Mask{{}, {0, len(candidates)}} {
			got := arm(t, r, candidates, mask, RemoveByPlaceholder)
			for _, mark := range thinking {
				held = held || bytes.Contains(r.body, mark)
				if bytes.Contains(got, mark) {
					t.Errorf("%s, mask %v: the arm holds %s", name, mask, mark)
				}
			}
			admitted(t, got, betas)
		}
		if held != had {
			t.Errorf("%s: the request held thinking %v, want %v", name, held, had)
		}
	}
	steps := readLane(t)
	for n := 1; n <= len(steps); n++ {
		check(string(rune('0'+n)), placed(t, steps, n), pinnedBetas, n > 1)
	}
	data, err := os.ReadFile(filepath.Join("..", "modelrelay", "testdata", "pi-models.json"))
	if err != nil {
		t.Fatal(err)
	}
	var recorded map[string]struct {
		Betas string          `json:"anthropic-beta"`
		Body  json.RawMessage `json:"body"`
	}
	if err := json.Unmarshal(data, &recorded); err != nil || len(recorded) == 0 {
		t.Fatalf("%d recordings, %v", len(recorded), err)
	}
	for model, rec := range recorded {
		tree, err := readTree(rec.Body)
		if err != nil {
			t.Fatal(err)
		}
		check(model, &Request{body: rec.Body, tree: tree}, rec.Betas, true)
	}
}

// TestArm_KeepsTheBytesItDoesNotChange: a request with nothing to take out is
// its own baseline, byte for byte; in any other, every value the arm did not
// open is there as the step sent it, its escapes included.
func TestArm_KeepsTheBytesItDoesNotChange(t *testing.T) {
	t.Parallel()
	steps := readLane(t)
	first := placed(t, steps, 1)
	if got := arm(t, first, nil, Mask{}, RemoveByPlaceholder); !bytes.Equal(got, first.body) {
		t.Errorf("a request with no thinking has another baseline:\n%s", got)
	}
	body := []byte(`{"n":1.50e+02,"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"x"},{"type":"tool_use","input":{"p":"\u00e9\/<>&","n":10000000000000000001}}]},{"role":"assistant","content":"plain"},{"role":"assistant","content":[]}],"z":[ 1 , 2 ]}`)
	tree, err := readTree(body)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"n":1.50e+02,"messages":[{"role":"assistant","content":[{"type":"tool_use","input":{"p":"\u00e9\/<>&","n":10000000000000000001}}]},{"role":"assistant","content":"plain"},{"role":"assistant","content":[]}],"z":[ 1 , 2 ]}`
	if got := arm(t, &Request{body: body, tree: tree}, nil, Mask{}, RemoveByPlaceholder); string(got) != want {
		t.Errorf("%s\nwant\n%s", got, want)
	}
}

func TestArm_Refusals(t *testing.T) {
	t.Parallel()
	steps := readLane(t)
	r := placed(t, steps, 5)
	candidates := r.Candidates(Guidance)
	for _, mask := range []Mask{{-1, 1}, {2, 1}, {0, len(candidates) + 1}} {
		if _, err := r.Arm(candidates, mask, RemoveByPlaceholder); err == nil {
			t.Errorf("a mask of %v over %d candidates was taken", mask, len(candidates))
		}
	}
	refused := func(what string, r *Request, sp decisiontrace.RequestSpan) {
		t.Helper()
		of := &Request{body: r.body, tree: r.tree, spans: []decisiontrace.RequestSpan{sp}}
		if got, err := of.Arm([]Candidate{{spans: []int{0}}}, Mask{0, 1}, RemoveByDeletion); err == nil {
			t.Errorf("%s was removed:\n%s", what, got)
		}
	}
	for _, sp := range r.spans {
		switch sp.Kind {
		case "tool_declarations", "turn_prompt":
			refused("a "+sp.Kind, r, sp)
		}
	}
	quote := int64(bytes.Index(r.body, []byte(`\"why\"`)))
	refused("half an escape", r, decisiontrace.RequestSpan{Kind: "skill_listing", Start: quote - 1, End: quote + 1})
	refused("a span outside the request", r, decisiontrace.RequestSpan{Kind: "file", Start: 0, End: int64(len(r.body)) + 1})
	// A result with no content has nothing to remove.
	body := []byte(`{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"a"}]}]}`)
	tree, err := readTree(body)
	if err != nil {
		t.Fatal(err)
	}
	start := int64(bytes.Index(body, []byte(`{"type"`)))
	empty := &Request{body: body, tree: tree, spans: []decisiontrace.RequestSpan{{Kind: "tool_result", Start: start, End: int64(len(body)) - 4}}}
	if got := arm(t, empty, []Candidate{{spans: []int{0}}}, Mask{0, 1}, RemoveByPlaceholder); !bytes.Equal(got, body) {
		t.Errorf("an empty result became %s", got)
	}
}

// FuzzTree holds the reader and the serialiser to encoding/json: a document
// opened whole and written again is the same document, and byte for byte the
// same when it was compact.
func FuzzTree(f *testing.F) {
	for _, s := range []string{`{}`, `[]`, `null`, `"a\"]}"`, `{"a":[1,{"b\"":"\\"},[]],"c":-1.5e3}`, ` [ 1 , true ,"x, y" ] `, `{"a":1,"a":2}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		tree, err := readTree(data)
		if (err == nil) != json.Valid(data) {
			t.Fatalf("%q: %v", data, err)
		}
		if err != nil {
			return
		}
		e := newEdits()
		var open func(v *value)
		open = func(v *value) {
			e.open(v)
			for _, item := range v.items {
				if item.parent != v || tree.find(item.start, item.end) == nil {
					t.Fatalf("%q: a value is lost", data)
				}
				open(item)
			}
		}
		open(tree)
		var want bytes.Buffer
		if err := json.Compact(&want, data); err != nil {
			t.Fatal(err)
		}
		var got bytes.Buffer
		if err := json.Compact(&got, e.write(data, tree)); err != nil || !bytes.Equal(got.Bytes(), want.Bytes()) {
			t.Fatalf("%q is written %q, %v", data, got.Bytes(), err)
		}
	})
}
