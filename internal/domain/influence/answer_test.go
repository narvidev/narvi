package influence

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/decisiontrace"
)

// events writes a response's event stream as the provider does.
func events(data ...string) string {
	var b strings.Builder
	for _, d := range data {
		var e struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal([]byte(d), &e)
		b.WriteString("event: " + e.Type + "\ndata: " + d + "\n\n")
	}
	return b.String()
}

const (
	start   = `{"type":"message_start","message":{"model":"claude-opus-5-5","usage":{"input_tokens":1,"output_tokens":1}}}`
	ping    = `{"type":"ping"}`
	stopped = `{"type":"message_stop"}`
)

func ends(reason string) string {
	return `{"type":"message_delta","delta":{"stop_reason":"` + reason + `"},"usage":{"output_tokens":9}}`
}

// calling is the events of one tool_use block at index, its input in pieces.
func calling(index, name string, pieces ...string) []string {
	out := []string{`{"type":"content_block_start","index":` + index + `,"content_block":{"type":"tool_use","id":"toolu_` + index + `","name":"` + name + `","input":{}}}`}
	for _, p := range pieces {
		quoted, _ := json.Marshal(p)
		out = append(out, `{"type":"content_block_delta","index":`+index+`,"delta":{"type":"input_json_delta","partial_json":`+string(quoted)+`}}`)
	}
	return append(out, `{"type":"content_block_stop","index":`+index+`}`)
}

func concat(parts ...[]string) []string {
	var out []string
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

var thinks = []string{
	`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
	`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hm"}}`,
	`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"c2ln"}}`,
	`{"type":"content_block_stop","index":0}`,
}

func TestReadAnthropicAnswer(t *testing.T) {
	t.Parallel()
	call := func(tool, input string) decisiontrace.Call {
		return decisiontrace.Call{Tool: tool, Input: json.RawMessage(input)}
	}
	for _, tt := range []struct {
		name   string
		stream string
		want   Answer
		whole  bool
	}{
		{
			"calls, their input in pieces, after thinking",
			events(concat([]string{start, ping}, thinks, calling("1", "read", `{"pa`, ``, `th":"a.go"}`), calling("2", "bash", `{"command":"ls"}`), []string{ends("tool_use"), stopped})...),
			Answer{Calls: []decisiontrace.Call{call("read", `{"path":"a.go"}`), call("bash", `{"command":"ls"}`)}, Stop: "tool_use"}, true,
		},
		{
			"a call that takes no input",
			events(concat([]string{start}, calling("0", "status"), []string{ends("tool_use"), stopped})...),
			Answer{Calls: []decisiontrace.Call{call("status", `{}`)}, Stop: "tool_use"}, true,
		},
		{
			"text alone",
			events(start, `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"done"}}`, `{"type":"content_block_stop","index":0}`, ends("end_turn"), stopped),
			Answer{Stop: "end_turn"}, true,
		},
		{
			"cut by the output limit in the middle of a call",
			events(concat([]string{start}, calling("0", "read", `{"path":"a`), []string{ends("max_tokens"), stopped})...),
			Answer{Calls: []decisiontrace.Call{call("read", `{"path":"a`)}, Stop: "max_tokens"}, false,
		},
		{"refused", events(start, ends("refusal"), stopped), Answer{Stop: "refusal"}, false},
		{"stopped for a reason not known here", events(start, ends("new_reason"), stopped), Answer{Stop: "new_reason"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			for name, stream := range map[string]string{"as sent": tt.stream, "with carriage returns": strings.ReplaceAll(tt.stream, "\n", "\r\n")} {
				got, err := ReadAnthropicAnswer([]byte(stream))
				if err != nil || !reflect.DeepEqual(got, tt.want) || got.Whole() != tt.whole {
					t.Errorf("%s: %+v (whole %v), %v; want %+v", name, got, got.Whole(), err, tt.want)
				}
			}
		})
	}
}

func TestReadAnthropicAnswer_Incomplete(t *testing.T) {
	t.Parallel()
	whole := concat([]string{start}, calling("0", "read", `{"path":"a.go"}`), []string{ends("tool_use"), stopped})
	for name, stream := range map[string]string{
		"nothing":                    "",
		"no last event":              events(whole[:len(whole)-1]...),
		"no stop reason":             events(start, stopped),
		"an error in the middle":     events(concat(whole[:2], []string{`{"type":"error","error":{"type":"overloaded_error"}}`}, whole[2:])...),
		"an event after the last":    events(concat(whole, calling("7", "read"))...),
		"a piece of no block":        events(start, `{"type":"content_block_delta","index":4,"delta":{"type":"input_json_delta","partial_json":"{}"}}`, ends("tool_use"), stopped),
		"two blocks under one index": events(concat([]string{start}, whole[1:4], whole[1:4], []string{ends("tool_use"), stopped})...),
		"a page of a proxy":          "<html>\n\n</html>",
		"data that is not JSON":      "event: message_stop\ndata: {\n\n",
	} {
		if got, err := ReadAnthropicAnswer([]byte(stream)); !errors.Is(err, ErrAnswerIncomplete) {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
}

func keyer(t *testing.T, fill byte) *decisiontrace.Keyer {
	t.Helper()
	k, err := decisiontrace.NewKeyer([]byte(strings.Repeat(string(rune(fill)), decisiontrace.KeyBytes)))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// TestTakenBy compares replays with decisions pi's adapter recorded in the
// lane, kept under the trace key as the control plane keeps them.
func TestTakenBy(t *testing.T) {
	t.Parallel()
	key := keyer(t, 'k')
	steps := readLane(t)
	original := func(step int, level decisiontrace.Level) Original {
		kept, id := decisiontrace.Key(decisiontrace.Manifest{Decision: steps[step-1].Decision}, key)
		o, err := NewOriginal(kept.Decision, id, key, level, workspace)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	call := func(tool, input string) decisiontrace.Call {
		return decisiontrace.Call{Tool: tool, Input: json.RawMessage(input)}
	}
	cat := call("bash", `{"command":"cat repo/docs/adr/0001-x.md repo/src/main.go"}`)
	skill, missing := call("read", `{"path":"repo/skill-link/SKILL.md"}`), call("read", `{"path":"repo/missing.md"}`)
	edit := func(text string) decisiontrace.Call {
		return call("edit", `{"path":"repo/src/main.go","edits":[{"oldText":"a","newText":"`+text+`"}]}`)
	}
	for _, tt := range []struct {
		name         string
		step         int
		calls        []decisiontrace.Call
		stop         string
		exact, class bool
	}{
		{"the same calls", 2, []decisiontrace.Call{cat, skill, missing}, "tool_use", true, true},
		{"in another order", 2, []decisiontrace.Call{missing, cat, skill}, "tool_use", true, true},
		{"by an absolute path", 1, []decisiontrace.Call{call("read", `{"path":"/workspace/repo/AGENTS.md"}`)}, "tool_use", true, true},
		{"the same file by a command", 1, []decisiontrace.Call{call("bash", `{"command":"cat repo/AGENTS.md"}`)}, "tool_use", true, true},
		{"a call fewer", 2, []decisiontrace.Call{cat, skill}, "tool_use", false, false},
		{"the same edit", 5, []decisiontrace.Call{edit("b")}, "tool_use", true, true},
		{"another text in the same file", 5, []decisiontrace.Call{edit("c")}, "tool_use", false, true},
		{"an answer where there was a call", 5, nil, "end_turn", false, false},
		{"an answer where there was one", 6, nil, "end_turn", true, true},
		{"the same call, cut", 5, []decisiontrace.Call{edit("b")}, "max_tokens", false, false},
		{"no call, refused", 6, nil, "refusal", false, false},
	} {
		a := Answer{Calls: tt.calls, Stop: tt.stop}
		if got := original(tt.step, decisiontrace.LevelExact).TakenBy(a); got != tt.exact {
			t.Errorf("%s: taken again %v at the exact level", tt.name, got)
		}
		if got := original(tt.step, decisiontrace.LevelClass).TakenBy(a); got != tt.class {
			t.Errorf("%s: taken again %v at the class level", tt.name, got)
		}
	}
}

func TestNewOriginal_NeedsTheKey(t *testing.T) {
	t.Parallel()
	key := keyer(t, 'k')
	recorded := readLane(t)[4].Decision
	kept, id := decisiontrace.Key(decisiontrace.Manifest{Decision: recorded}, key)
	unkeyed, none := decisiontrace.Key(decisiontrace.Manifest{Decision: recorded}, nil)
	for _, tt := range []struct {
		name     string
		decision decisiontrace.Decision
		id       string
		key      *decisiontrace.Keyer
		level    decisiontrace.Level
		ok       bool
	}{
		{"the key it was kept under", kept.Decision, id, key, decisiontrace.LevelExact, true},
		{"another key", kept.Decision, id, keyer(t, 'j'), decisiontrace.LevelExact, false},
		{"no key given", kept.Decision, id, nil, decisiontrace.LevelExact, false},
		{"kept with no key", unkeyed.Decision, none, key, decisiontrace.LevelExact, false},
		{"kept with no key, none given", unkeyed.Decision, none, nil, decisiontrace.LevelExact, false},
		{"classes need no key", unkeyed.Decision, none, nil, decisiontrace.LevelClass, true},
		{"nor the one they were kept beside", kept.Decision, id, keyer(t, 'j'), decisiontrace.LevelClass, true},
	} {
		o, err := NewOriginal(tt.decision, tt.id, tt.key, tt.level, workspace)
		if tt.ok != (err == nil) || !tt.ok && !errors.Is(err, ErrKeyRotated) {
			t.Errorf("%s: %v, want ok %v", tt.name, err, tt.ok)
			continue
		}
		again := Answer{Stop: "tool_use", Calls: []decisiontrace.Call{{Tool: "edit", Input: json.RawMessage(`{"path":"repo/src/main.go","edits":[{"oldText":"a","newText":"b"}]}`)}}}
		if tt.ok && !o.TakenBy(again) {
			t.Errorf("%s: the same edit is another decision", tt.name)
		}
	}
}
