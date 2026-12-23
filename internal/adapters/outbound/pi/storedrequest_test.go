package pi

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
)

// fakeSpool holds requests by their number.
type fakeSpool map[int64]string

func (s fakeSpool) ReadSpool(n, _ int64) ([]byte, error) {
	body, ok := s[n]
	if !ok {
		return nil, errors.New("no such request")
	}
	return []byte(body), nil
}

// spooled is the entry of the n-th request, body cut into spans of kind
// runtime_prompt, each length bytes one byte apart, all of one section ref.
func spooled(n int64, body, ref string, length int) traceEntry {
	e := traceEntry{V: 1, N: n, API: "anthropic-messages", Segmented: true, SHA256: digestOf(body), Bytes: int64(len(body))}
	for at := 1; at+length < len(body); at += length + 1 {
		e.Spans = append(e.Spans, traceSpan{Kind: "runtime_prompt", Ref: ref, Start: int64(at), End: int64(at + length), Digest: digestOf(body[at : at+length])})
	}
	return e
}

// storedRequests are the request segments events carry, in order, each with
// the index in events it came at.
func storedRequests(events []any) (sent []ports.RequestSegments, at []int) {
	for i, ev := range events {
		if s, ok := ev.(ports.RequestSegments); ok {
			sent, at = append(sent, s), append(at, i)
		}
	}
	return sent, at
}

// rebuilt is the request parts lay out, from segments.
func rebuilt(t *testing.T, m sandboxws.StepManifest, sent ...ports.RequestSegments) string {
	t.Helper()
	held := map[string][]byte{}
	for _, s := range sent {
		for _, seg := range s.Segments {
			held[seg.SHA256] = seg.Data
		}
	}
	layout := decisiontrace.RequestLayout{SHA256: *m.PayloadSha256, Bytes: int64(*m.PayloadBytes)}
	for _, p := range m.RequestParts {
		part := decisiontrace.RequestPart{SHA256: p.Sha256, Bytes: int64(p.Bytes), Kind: p.Kind}
		if p.Ref != nil {
			part.Ref = *p.Ref
		}
		layout.Parts = append(layout.Parts, part)
	}
	body, err := decisiontrace.Reconstitute(layout, func(sha string) ([]byte, bool) { d, ok := held[sha]; return d, ok })
	if err != nil {
		t.Fatalf("Reconstitute: %v", err)
	}
	return string(body)
}

// TestStoredRequest_GoesBeforeItsManifest: on a turn that stores its
// requests, each step's segments go right before its manifest, under the
// turn's prompt, and the manifest's requestParts lay them out as the
// request's exact bytes.
func TestStoredRequest_GoesBeforeItsManifest(t *testing.T) {
	first, second := `{"system":"the rules","messages":[]}`, `{"system":"the rules","messages":["more"]}`
	ts, c := tracedTurn(t.TempDir())
	ts.trace.spool = fakeSpool{1: first, 2: second}
	feed(t, ts, concat([]string{entryRecordLine(t, spooled(1, first, "rules", 10))}, step(t),
		[]string{entryRecordLine(t, spooled(2, second, "rules", 10))}, step(t))...)
	events := c.payloads()
	sent, at := storedRequests(events)
	ms := manifests(events)
	if len(sent) != 2 || len(ms) != 2 {
		t.Fatalf("%d requests and %d manifests for two steps", len(sent), len(ms))
	}
	for i, body := range []string{first, second} {
		if next, ok := events[at[i]+1].(sandboxws.StepManifest); !ok || next.StepId != ms[i].StepId {
			t.Fatalf("step %d's segments are followed by %T, want its manifest", i+1, events[at[i]+1])
		}
		if sent[i].PromptMessageID != testCmd().MessageId {
			t.Fatalf("step %d's segments are of prompt %q, want the turn's", i+1, sent[i].PromptMessageID)
		}
		if got := rebuilt(t, ms[i], sent[i]); got != body {
			t.Fatalf("step %d lays out %q, want %q", i+1, got, body)
		}
	}
}

// TestStoredRequest_TheManifestNeverDependsOnIt: a step whose request
// cannot be stored sends the manifest the same step sends on a turn that
// does not store, and no segment.
func TestStoredRequest_TheManifestNeverDependsOnIt(t *testing.T) {
	body := `{"system":"the rules","messages":[]}`
	big := strings.Repeat("0123456789", 4000)
	unlabelled := traceEntry{V: 1, N: 1, API: "other", Segmented: false}
	for _, tc := range []struct {
		name  string
		entry traceEntry
		spool fakeSpool
	}{
		{"no file", spooled(1, body, "rules", 10), fakeSpool{}},
		{"another request's bytes", spooled(1, body, "rules", 10), fakeSpool{1: strings.Replace(body, "rules", "RULES", 1)}},
		{"a file cut short", spooled(1, body, "rules", 10), fakeSpool{1: body[:20]}},
		{"an unlabelled request", unlabelled, fakeSpool{1: body}},
		// One unit, laid out in thousands of parts: the layout alone passes
		// what a manifest may weigh.
		{"a layout too large for its manifest", spooled(1, big, strings.Repeat("r", 250), 8), fakeSpool{1: big}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines := concat([]string{entryRecordLine(t, tc.entry)}, step(t))
			off, offEvents := tracedTurn(t.TempDir())
			feed(t, off, lines...)
			on, onEvents := tracedTurn(t.TempDir())
			on.trace.spool = tc.spool
			feed(t, on, lines...)
			want, got := manifests(offEvents.payloads()), manifests(onEvents.payloads())
			if len(want) != 1 || !reflect.DeepEqual(got, want) {
				t.Fatalf("the manifest is\n%+v\nwant the one of a turn that does not store\n%+v", got, want)
			}
			if sent, _ := storedRequests(onEvents.payloads()); len(sent) != 0 {
				t.Fatalf("%d requests sent, want none", len(sent))
			}
		})
	}
}

// storing is cmd, its prompt asking for the turn's requests.
func storing(cmd sandboxws.Prompt) sandboxws.Prompt {
	on := true
	cmd.RequestStore = &on
	return cmd
}

// TestStartTurn_SpoolsOnlyAStoringTurn: a turn whose prompt asks for its
// requests has its process spool them from before the prompt to its end,
// and only that turn, though one process serves them all; and a spool that
// cannot be made costs the turn nothing but its requests.
func TestStartTurn_SpoolsOnlyAStoringTurn(t *testing.T) {
	body := `{"system":"the rules","messages":[]}`
	r := newFakeRig(t, func(string) []string {
		return concat([]string{entryRecordLine(t, spooled(1, body, "rules", 10))}, []string{assistantStart, assistantEnd, settled})
	})
	r.edit = func(f *fakeProc) { f.spool = fakeSpool{1: body} }
	_, conv, err := r.run(context.Background(), t, turnCmd(nil))
	if err != nil {
		t.Fatal(err)
	}
	no := false
	refused := turnCmd(&conv)
	refused.RequestStore = &no
	for _, tc := range []struct {
		name     string
		cmd      sandboxws.Prompt
		spoolErr error
		calls    []string // since the turn before
		sent     int
	}{
		{"a turn that stores", storing(turnCmd(&conv)), nil, []string{"open", "prompt", "close"}, 1},
		{"one that does not", turnCmd(&conv), nil, []string{"prompt"}, 0},
		{"one told not to", refused, nil, []string{"prompt"}, 0},
		{"one whose spool cannot be made", storing(turnCmd(&conv)), errors.New("no space"), []string{"open", "prompt"}, 0},
	} {
		p := r.procs()[0]
		p.mu.Lock()
		p.spoolErr = tc.spoolErr
		before := len(p.calls)
		p.mu.Unlock()
		events, _, err := r.run(context.Background(), t, tc.cmd)
		if err != nil {
			t.Fatal(err)
		}
		if ec := lastComplete(t, events); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
			t.Fatalf("%s: %+v", tc.name, ec)
		}
		p.mu.Lock()
		calls := slices.DeleteFunc(slices.Clone(p.calls[before:]), func(c string) bool { return c != "open" && c != "prompt" && c != "close" })
		p.mu.Unlock()
		if !slices.Equal(calls, tc.calls) {
			t.Fatalf("%s: the process was asked %q, want %q", tc.name, calls, tc.calls)
		}
		if sent, _ := storedRequests(events); len(sent) != tc.sent || len(manifests(events)) != 1 {
			t.Fatalf("%s: %d requests and %d manifests sent, want %d and 1", tc.name, len(sent), len(manifests(events)), tc.sent)
		}
	}
	if n := len(r.procs()); n != 1 {
		t.Fatalf("%d processes, want the one", n)
	}
}

// TestSubAgent_SpoolsWithItsTurn: a storing turn's sub-agent has its own
// process spool its requests, from before its prompt, and they are sent
// under the turn's prompt; a turn that does not store has it spool nothing.
func TestSubAgent_SpoolsWithItsTurn(t *testing.T) {
	body := `{"system":"the sub-agent's rules","messages":[]}`
	for _, stores := range []bool{true, false} {
		t.Run(fmt.Sprintf("stores %v", stores), func(t *testing.T) {
			r := newSubRig(t)
			r.sub = func(string) []string {
				return []string{entryRecordLine(t, spooled(1, body, "rules", 10)), assistantStart, subEnd, settled}
			}
			r.subEdit = func(f *fakeProc) { f.spool = fakeSpool{1: body} }
			cmd := turnCmd(nil)
			if stores {
				cmd = storing(cmd)
			}
			events, _, err := r.run(context.Background(), t, cmd)
			if err != nil {
				t.Fatal(err)
			}
			subs := r.subs()
			if len(subs) != 1 {
				t.Fatalf("%d sub-agents, want 1", len(subs))
			}
			subs[0].mu.Lock()
			opened := slices.Index(subs[0].calls, "open")
			prompted := slices.Index(subs[0].calls, "prompt")
			subs[0].mu.Unlock()
			sent, _ := storedRequests(events)
			if !stores {
				if opened != -1 || len(sent) != 0 {
					t.Fatalf("a turn that does not store spooled its sub-agent's requests: opened %d, %d sent", opened, len(sent))
				}
				return
			}
			if opened == -1 || opened > prompted {
				t.Fatalf("the sub-agent's spool was made at call %d, its prompt sent at %d", opened, prompted)
			}
			if len(sent) != 1 || sent[0].PromptMessageID != cmd.MessageId {
				t.Fatalf("sent %+v, want the sub-agent's request under the turn's prompt", sent)
			}
			for _, m := range manifests(events) {
				if m.SubTaskId != nil && rebuilt(t, m, sent[0]) == body {
					return
				}
			}
			t.Fatal("no manifest of the sub-agent's lays its request out")
		})
	}
}
