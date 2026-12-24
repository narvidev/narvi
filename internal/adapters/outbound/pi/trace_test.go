package pi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
)

// The tests of a step's manifest as pi's adapter builds it (trace.go;
// technical plan §52.2, §52.3), on records shaped as pi writes them. The
// real-binary tests (realpi_trace_integration_test.go) run the same path
// on the pinned pi, against a loopback fake provider.

func digestOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// sp is one span of a test entry: its kind, its reference, its tool (a
// tool result's) and what it holds, whose digest it carries.
type sp struct {
	kind, ref, tool, holds string
}

// entryLine is an entry_appended record of a trace entry holding spans,
// each ten bytes, the request's digest that of tag.
func entryLine(t *testing.T, tag string, spans ...sp) string {
	t.Helper()
	e := traceEntry{V: 1, API: "anthropic-messages", Segmented: true, SHA256: digestOf(tag), Bytes: int64(10*len(spans) + 5)}
	for i, s := range spans {
		e.Spans = append(e.Spans, traceSpan{Kind: s.kind, Ref: s.ref, Tool: s.tool, Start: int64(10 * i), End: int64(10*i + 10), Digest: digestOf(s.holds)})
	}
	return entryRecordLine(t, e)
}

func entryRecordLine(t *testing.T, e any) string {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"type":  "entry_appended",
		"entry": map[string]any{"type": "custom", "customType": traceEntryType, "id": "e1", "parentId": nil, "timestamp": "2026-12-18T00:00:00Z", "data": e},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// toolCall is one call an assistant message makes.
type toolCall struct {
	id, tool string
	args     map[string]any
}

const msgStart = `{"type":"message_start","message":{"role":"assistant"}}`

// msgEnd ends an assistant message making calls, or answering text.
func msgEnd(t *testing.T, calls ...toolCall) string {
	t.Helper()
	content := []any{map[string]any{"type": "text", "text": "ok"}}
	stop := "stop"
	for _, c := range calls {
		content = append(content, map[string]any{"type": "toolCall", "id": c.id, "name": c.tool, "arguments": c.args})
		stop = "toolUse"
	}
	data, err := json.Marshal(map[string]any{"type": "message_end", "message": map[string]any{
		"role": "assistant", "content": content, "stopReason": stop, "provider": "anthropic", "model": "claude-haiku-4-5",
		"usage": map[string]any{"input": 10, "output": 5, "cacheRead": 0, "cacheWrite": 0, "cost": map[string]any{"total": 0.001}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// toolRun is a call's tool_execution_start and tool_execution_end.
func toolRun(t *testing.T, c toolCall, failed bool) []string {
	t.Helper()
	start, err := json.Marshal(map[string]any{"type": "tool_execution_start", "toolCallId": c.id, "toolName": c.tool, "args": c.args})
	if err != nil {
		t.Fatal(err)
	}
	end, err := json.Marshal(map[string]any{"type": "tool_execution_end", "toolCallId": c.id, "toolName": c.tool,
		"result": map[string]any{"content": []any{map[string]any{"type": "text", "text": "x"}}}, "isError": failed})
	if err != nil {
		t.Fatal(err)
	}
	return []string{string(start), string(end)}
}

// step is a step making calls (each run, none failed), its records.
func step(t *testing.T, calls ...toolCall) []string {
	t.Helper()
	lines := []string{msgStart, msgEnd(t, calls...)}
	for _, c := range calls {
		lines = append(lines, toolRun(t, c, false)...)
	}
	return lines
}

// tracedTurn is a turn whose lane is traced over workDir and skills.
func tracedTurn(workDir string, skills ...DeliveredSkill) (*turnState, *collector) {
	c := &collector{}
	ts := newTurnState(testCmd(), c.sink, "anthropic", "claude-haiku-4-5")
	ts.trace = newLaneTrace(newTraceEnv(workDir, skills, slog.New(slog.DiscardHandler)))
	return ts, c
}

// manifests are the step_manifest events of events, in order.
func manifests(events []any) []sandboxws.StepManifest {
	var out []sandboxws.StepManifest
	for _, ev := range events {
		if m, ok := ev.(sandboxws.StepManifest); ok {
			out = append(out, m)
		}
	}
	return out
}

func concat(parts ...[]string) []string {
	var out []string
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// TestTrace_LatestPendingEntryTakesTheStep: the next step a lane opens
// takes the latest entry pending, a rebuilt payload's replacing the first;
// a step opened with none, or after a compaction or an entry that does not
// hold together, reads capture missing, never another step's entry.
func TestTrace_LatestPendingEntryTakesTheStep(t *testing.T) {
	a := entryLine(t, "A", sp{kind: "turn_prompt", holds: "p"})
	b := entryLine(t, "B", sp{kind: "turn_prompt", holds: "p"})
	broken := entryRecordLine(t, map[string]any{"v": 1, "segmented": true, "bytes": 5, "spans": []any{map[string]any{"k": "turn_prompt", "s": 4, "e": 2}}})
	const compactionStart = `{"type":"compaction_start","reason":"threshold"}`
	const compactionEnd = `{"type":"compaction_end","reason":"threshold","result":{"summary":"s","usage":{"input":1,"output":1,"cacheRead":0,"cacheWrite":0,"cost":{"total":0}}}}`
	tests := []struct {
		name  string
		lines []string
		want  []string // each step's payload digest, "missing" for none
	}{
		{"one entry", concat([]string{a}, step(t)), []string{digestOf("A")}},
		{"a rebuilt payload replaces the first", concat([]string{a, b}, step(t)), []string{digestOf("B")}},
		{"no entry", step(t), []string{"missing"}},
		{"an entry is taken once", concat([]string{a}, step(t), step(t), []string{b}, step(t)), []string{digestOf("A"), "missing", digestOf("B")}},
		{"a compaction drops a pending entry", concat([]string{a, compactionStart, compactionEnd}, step(t)), []string{"missing"}},
		{"an entry that does not hold together clears", concat([]string{a, broken}, step(t)), []string{"missing"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ts, c := tracedTurn(t.TempDir())
			feed(t, ts, tc.lines...)
			var got []string
			for i, m := range manifests(c.payloads()) {
				if m.Index != i+1 {
					t.Errorf("manifest %d has index %d", i, m.Index)
				}
				switch {
				case m.Capture == "missing" && m.PayloadSha256 == nil && len(m.Entered) == 0 && !m.Rebased:
					got = append(got, "missing")
				case m.Capture == "recorded" && m.PayloadSha256 != nil:
					got = append(got, *m.PayloadSha256)
				default:
					t.Errorf("manifest %d is neither recorded nor missing: %+v", i, m)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("steps took %q, want %q", got, tc.want)
			}
		})
	}
}

// TestTrace_ManifestFollowsItsStepFinish: a step's manifest is sent right
// after its step_finish, under its stepId, a step calling tools once its
// tools have returned; every manifest precedes the turn's end; a lane that
// is not traced sends none.
func TestTrace_ManifestFollowsItsStepFinish(t *testing.T) {
	read := toolCall{id: "c1", tool: "read", args: map[string]any{"path": "a.txt"}}
	lines := concat([]string{entryLine(t, "A", sp{kind: "turn_prompt", holds: "p"})}, step(t, read),
		[]string{entryLine(t, "B", sp{kind: "turn_prompt", holds: "p"})}, step(t))
	ts, c := tracedTurn(t.TempDir())
	feed(t, ts, lines...)
	ts.finalize(outcome{result: sandboxws.ExecutionCompleteOutcomeCompleted})
	var got []string
	for _, ev := range c.payloads() {
		switch e := ev.(type) {
		case sandboxws.StepFinish:
			got = append(got, "finish "+e.StepId)
		case sandboxws.StepManifest:
			got = append(got, "manifest "+e.MessageId+" "+e.StepId)
		case sandboxws.ExecutionComplete:
			got = append(got, "complete")
		}
	}
	want := []string{"finish msg1.p.1.s", "manifest msg1.p.1 msg1.p.1.s", "finish msg1.p.2.s", "manifest msg1.p.2 msg1.p.2.s", "complete"}
	if !slices.Equal(got, want) {
		t.Errorf("events = %q, want %q", got, want)
	}

	untraced := &collector{}
	plain := newTurnState(testCmd(), untraced.sink, "anthropic", "claude-haiku-4-5")
	feed(t, plain, lines...)
	if m := manifests(untraced.payloads()); len(m) != 0 {
		t.Errorf("an untraced lane sent %d manifests", len(m))
	}
}

// workspace lays out a workspace with one repository and a delivered
// skill outside it, and returns the workspace and the skill.
func workspace(t *testing.T) (string, DeliveredSkill) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(root, "ws")
	files := map[string]string{
		"ws/repo/.git/HEAD":             "ref: refs/heads/main\n",
		"ws/repo/docs/adr/0001-x.md":    "ADR\n",
		"ws/repo/AGENTS.md":             "AGENTS\n",
		"ws/repo/src/main.go":           "package main\n",
		"ws/repo/pkg/ADR-7.md":          "ADR 7\n",
		"ws/notes.txt":                  "notes\n",
		"skills/tidy/SKILL.md":          "SKILL\n",
		"skills/tidy/ref/guide.md":      "GUIDE\n",
		"outside/secret.txt":            "SECRET\n",
		"ws/repo/architecture/plain.md": "PLAIN\n",
	}
	for p, content := range files {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		"ws/repo/out":        filepath.Join(root, "outside/secret.txt"),
		"ws/repo/skill-link": filepath.Join(root, "skills/tidy"),
	} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mkfifo(filepath.Join(ws, "repo", "fifo"), 0o644); err != nil {
		t.Fatal(err)
	}
	big, err := os.Create(filepath.Join(ws, "repo", "big.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if err := big.Truncate(maxTracedFileBytes + 1); err != nil {
		t.Fatal(err)
	}
	_ = big.Close()
	return ws, DeliveredSkill{Name: "tidy", Path: filepath.Join(root, "skills/tidy/SKILL.md"), TreeID: strings.Repeat("a", 40)}
}

// TestTrace_UnitsJoinSpansWithToolFacts: a tool result is the unit of what
// its tool read: the file a read read, by its repository and its path,
// its kind from its path, its blob id at the tool's end; the files a bash
// read heuristic recognised, flagged; a delivered skill's body and files by
// the delivered set, through a symlinked path too; a file outside the
// workspace, behind a symlink leading out, too large or a FIFO, and a
// `git show REF:path` read, with no version; a sub-agent's answer, any
// other tool's result and a failed read by their call id. System spans of
// one section are one unit.
func TestTrace_UnitsJoinSpansWithToolFacts(t *testing.T) {
	ws, skill := workspace(t)
	calls := []toolCall{
		{id: "c-adr", tool: "read", args: map[string]any{"path": "repo/docs/adr/0001-x.md", "offset": 3}},
		{id: "c-agents", tool: "read", args: map[string]any{"path": filepath.Join(ws, "repo/AGENTS.md")}},
		{id: "c-cat", tool: "bash", args: map[string]any{"command": "cat repo/src/main.go repo/pkg/ADR-7.md"}},
		{id: "c-sed", tool: "bash", args: map[string]any{"command": "cd repo && sed -n 1,2p architecture/plain.md"}},
		{id: "c-notes", tool: "read", args: map[string]any{"path": "notes.txt"}},
		{id: "c-big", tool: "read", args: map[string]any{"path": "repo/big.bin"}},
		{id: "c-fifo", tool: "read", args: map[string]any{"path": "repo/fifo"}},
		{id: "c-out", tool: "read", args: map[string]any{"path": "repo/out"}},
		{id: "c-abs", tool: "read", args: map[string]any{"path": "/etc/hosts"}},
		{id: "c-skill", tool: "read", args: map[string]any{"path": "repo/skill-link/SKILL.md"}},
		{id: "c-skillfile", tool: "read", args: map[string]any{"path": filepath.Join(filepath.Dir(skill.Path), "ref/guide.md")}},
		{id: "c-task", tool: "narvi_task", args: map[string]any{"type": "general", "description": "d", "prompt": "p"}},
		{id: "c-grep", tool: "grep", args: map[string]any{"pattern": "x"}},
		{id: "c-make", tool: "bash", args: map[string]any{"command": "make test"}},
		{id: "c-show", tool: "bash", args: map[string]any{"command": "cd repo && git show HEAD:src/main.go"}},
	}
	ts, c := tracedTurn(ws, skill)
	lines := concat([]string{entryLine(t, "A", sp{kind: "turn_prompt", holds: "p"})}, []string{msgStart, msgEnd(t, calls...)})
	for _, call := range calls {
		lines = append(lines, toolRun(t, call, false)...)
	}
	failed := toolCall{id: "c-failed", tool: "read", args: map[string]any{"path": "repo/AGENTS.md"}}
	lines = append(lines, msgStart, msgEnd(t, failed))
	lines = append(lines, toolRun(t, failed, true)...)
	spans := []sp{
		{kind: "runtime_prompt", ref: "preamble", holds: "pre"},
		{kind: "runtime_prompt", ref: "skills", holds: "head"},
		{kind: "skill_listing", ref: "tidy", holds: "tidy"},
		{kind: "runtime_prompt", ref: "skills", holds: "tail"},
		{kind: "narvi_instructions", ref: "instructions", holds: "narvi"},
		{kind: "tool_declarations", ref: "read", holds: "decl"},
		{kind: "turn_prompt", holds: "p"},
	}
	for _, call := range append(slices.Clone(calls), failed) {
		spans = append(spans, sp{kind: "tool_result", ref: call.id, tool: call.tool, holds: call.id})
	}
	spans = append(spans, sp{kind: "tool_result", ref: "c-lost", tool: "find", holds: "lost"})
	lines = append(lines, entryLine(t, "B", spans...))
	lines = append(lines, step(t)...)
	feed(t, ts, lines...)

	ms := manifests(c.payloads())
	if len(ms) != 3 {
		t.Fatalf("%d manifests, want 3", len(ms))
	}
	last := ms[2]
	if last.Capture != "recorded" || !last.Rebased {
		t.Fatalf("the third step is %s, rebased %v; want a recorded full listing (its previous step had no entry)", last.Capture, last.Rebased)
	}
	blob := func(content string) string { return gitBlobID([]byte(content)) }
	type unit struct{ kind, origin, repo, version, flags string }
	var got []unit
	for _, u := range last.Entered {
		flags := ""
		if u.Partial != nil && *u.Partial {
			flags += "partial "
		}
		if u.Heuristic != nil && *u.Heuristic {
			flags += "heuristic"
		}
		got = append(got, unit{u.Kind, textOf(u.Origin), textOf(u.Repo), textOf(u.Version), strings.TrimSpace(flags)})
	}
	want := []unit{
		{"runtime_prompt", "preamble", "", digestOf("pre"), ""},
		{"runtime_prompt", "skills", "", combine(digestOf("head"), digestOf("tail")), ""},
		{"skill_listing", "tidy", "", skill.TreeID, ""},
		{"narvi_instructions", "instructions", "", digestOf("narvi"), ""},
		{"tool_declarations", "read", "", digestOf("decl"), ""},
		{"turn_prompt", "", "", digestOf("p"), ""},
		{"adr", "docs/adr/0001-x.md", "repo", blob("ADR\n"), "partial"},
		{"instruction_file", "AGENTS.md", "repo", blob("AGENTS\n"), ""},
		{"adr", "pkg/ADR-7.md", "repo", blob("ADR 7\n"), "heuristic"},
		{"file", "src/main.go", "repo", blob("package main\n"), "heuristic"},
		{"file", "architecture/plain.md", "repo", blob("PLAIN\n"), "partial heuristic"},
		{"file", "notes.txt", "", blob("notes\n"), ""},
		{"file", "big.bin", "repo", "", ""},
		{"file", "fifo", "repo", "", ""},
		{"file", "out", "repo", "", ""},
		{"file", "/etc/hosts", "", "", ""},
		{"skill_body", "tidy", "", skill.TreeID, ""},
		{"skill_file", "tidy/ref/guide.md", "", blob("GUIDE\n"), ""},
		{"subagent_result", "narvi_task:c-task", "", digestOf("c-task"), ""},
		{"tool_result", "grep:c-grep", "", digestOf("c-grep"), ""},
		{"tool_result", "bash:c-make", "", digestOf("c-make"), ""},
		{"file", "src/main.go", "repo", "", "heuristic"},
		{"tool_result", "read:c-failed", "", digestOf("c-failed"), ""},
		{"tool_result", "find:c-lost", "", digestOf("lost"), ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("units:\n%s\nwant\n%s", fmt.Sprint(got), fmt.Sprint(want))
	}
	ordinals := map[int]bool{}
	for _, u := range last.Entered {
		if ordinals[u.Ordinal] {
			t.Errorf("ordinal %d is given twice", u.Ordinal)
		}
		ordinals[u.Ordinal] = true
	}
	if last.Entered[5].Ordinal != ms[0].Entered[0].Ordinal {
		t.Errorf("the turn's prompt, in the first and the third step, changed ordinal %d -> %d", ms[0].Entered[0].Ordinal, last.Entered[5].Ordinal)
	}
	m := manifestFromEvent(last)
	if err := m.Validate(); err != nil {
		t.Errorf("the manifest does not validate: %v", err)
	}
}

// manifestFromEvent is the event as the control plane reads it.
func manifestFromEvent(e sandboxws.StepManifest) decisiontrace.Manifest {
	data, _ := json.Marshal(e)
	var back sandboxws.StepManifest
	if err := json.Unmarshal(data, &back); err != nil {
		panic(err)
	}
	m := decisiontrace.Manifest{
		StepID: back.StepId, Lane: textOf(back.SubTaskId), Index: back.Index, Capture: decisiontrace.Capture(back.Capture),
		Segmented: back.Segmented, Rebased: back.Rebased, Left: back.Left, PayloadSHA256: textOf(back.PayloadSha256),
	}
	for _, u := range back.Entered {
		m.Entered = append(m.Entered, decisiontrace.Unit{Ordinal: u.Ordinal, Kind: decisiontrace.UnitKind(u.Kind), Origin: textOf(u.Origin), Repo: textOf(u.Repo), Version: textOf(u.Version)})
	}
	for _, a := range back.Decision {
		m.Decision.Actions = append(m.Decision.Actions, decisiontrace.Action{Class: decisiontrace.Class(a.Class), Path: textOf(a.Path), Program: textOf(a.Program), Tool: textOf(a.Tool), Digest: textOf(a.Digest)})
	}
	return m
}

// TestTrace_DeltaFoldsToTheFullListing: presence is a delta per lane;
// folded back by decisiontrace.Fold, as the read route folds it, every
// recorded step's listing is the full listing its entry gives, through a
// request that grows by a suffix, a system section that changes, a
// compaction that rewrites the history, a capture missing and an
// unsegmented request; a unit present at two steps keeps its ordinal.
func TestTrace_DeltaFoldsToTheFullListing(t *testing.T) {
	sys := []sp{{kind: "runtime_prompt", ref: "preamble", holds: "pre"}, {kind: "tool_declarations", ref: "read", holds: "decl"}}
	msgs := func(n int) []sp {
		out := []sp{{kind: "turn_prompt", holds: "prompt"}}
		for i := range n {
			out = append(out, sp{kind: "assistant", ref: fmt.Sprintf("a%d", i), holds: fmt.Sprintf("a%d", i)}, sp{kind: "tool_result", ref: fmt.Sprintf("c%d", i), tool: "grep", holds: fmt.Sprintf("r%d", i)})
		}
		return out
	}
	changed := []sp{{kind: "runtime_prompt", ref: "preamble", holds: "pre"}, {kind: "tool_declarations", ref: "read", holds: "decl2"}}
	summary := []sp{{kind: "background", ref: "summary", holds: "summary"}, {kind: "assistant", ref: "after", holds: "after"}}
	unsegmented := entryRecordLine(t, traceEntry{V: 1, API: "openai-responses"})
	requests := [][]sp{
		append(slices.Clone(sys), msgs(0)...),
		append(slices.Clone(sys), msgs(1)...),
		append(slices.Clone(sys), msgs(2)...),
		append(slices.Clone(changed), msgs(3)...),
		append(slices.Clone(changed), summary...),
		append(slices.Clone(changed), append(slices.Clone(summary), sp{kind: "turn_prompt", holds: "again"})...),
		nil, // a capture missing
		append(slices.Clone(changed), append(slices.Clone(summary), sp{kind: "turn_prompt", holds: "again"}, sp{kind: "assistant", ref: "x", holds: "x"})...),
		{}, // unsegmented
		append(slices.Clone(changed), append(slices.Clone(summary), sp{kind: "turn_prompt", holds: "again"}, sp{kind: "assistant", ref: "x", holds: "x"}, sp{kind: "assistant", ref: "y", holds: "y"})...),
	}
	wantRebased := []bool{true, false, false, false, true, false, false, true, true, true}
	ts, c := tracedTurn(t.TempDir())
	for i, req := range requests {
		switch {
		case req == nil:
		case len(req) == 0:
			feed(t, ts, unsegmented)
		default:
			feed(t, ts, entryLine(t, fmt.Sprintf("r%d", i), req...))
		}
		feed(t, ts, step(t)...)
	}
	ms := manifests(c.payloads())
	if len(ms) != len(requests) {
		t.Fatalf("%d manifests, want %d", len(ms), len(requests))
	}
	var deltas []decisiontrace.Delta
	for _, m := range ms {
		dm := manifestFromEvent(m)
		deltas = append(deltas, decisiontrace.Delta{Index: dm.Index, Rebased: dm.Rebased, Entered: dm.Entered, Left: dm.Left})
	}
	folded := decisiontrace.Fold(deltas)
	ordinals := map[string]int{}
	for i, req := range requests {
		m := ms[i]
		if m.Rebased != wantRebased[i] {
			t.Errorf("step %d rebased = %v, want %v", i+1, m.Rebased, wantRebased[i])
		}
		if req == nil {
			if m.Capture != "missing" {
				t.Errorf("step %d capture %s, want missing", i+1, m.Capture)
			}
			continue
		}
		if !folded[i].Complete {
			t.Errorf("step %d's folded listing is not complete", i+1)
		}
		var got []string
		for _, p := range folded[i].Units {
			key := string(p.Unit.Kind) + ":" + p.Unit.Origin + ":" + p.Unit.Version
			got = append(got, key)
			if prev, ok := ordinals[key]; ok && prev != p.Unit.Ordinal && m.Segmented {
				t.Errorf("step %d: %s changed ordinal %d -> %d", i+1, key, prev, p.Unit.Ordinal)
			}
			ordinals[key] = p.Unit.Ordinal
		}
		want := expectedListing(req)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("step %d's folded listing =\n  %q\nwant\n  %q", i+1, got, want)
		}
	}
}

// expectedListing is the full listing a request's spans give, each unit
// as kind:origin:version.
func expectedListing(req []sp) []string {
	if len(req) == 0 {
		return []string{"background:request:"}
	}
	var out []string
	for _, s := range req {
		switch s.kind {
		case "tool_result":
			out = append(out, "tool_result:"+s.tool+":"+s.ref+":"+digestOf(s.holds))
		case "assistant", "background":
			out = append(out, s.kind+":"+s.ref+":")
		default:
			out = append(out, s.kind+":"+s.ref+":"+digestOf(s.holds))
		}
	}
	return out
}

// TestTrace_DecisionAndResponse: the step's decision is Normalize over its
// calls (respond with none, free text as a sha256 digest), and its
// response's facts are what the message said of itself, a value outside
// the manifest's pattern left out.
func TestTrace_DecisionAndResponse(t *testing.T) {
	tests := []struct {
		name     string
		end      string
		decision []string
		response decisiontrace.Response
	}{
		{
			name:     "an answer",
			end:      `{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"done"}],"stopReason":"stop","model":"claude-haiku-4-5","providerThinkingLevel":"high"}}`,
			decision: []string{"respond"},
			response: decisiontrace.Response{Model: "claude-haiku-4-5", Effort: "high", StopReason: "stop"},
		},
		{
			name:     "calls, a fallback model, a transformed input",
			end:      `{"type":"message_end","message":{"role":"assistant","content":[{"type":"toolCall","id":"c1","name":"bash","arguments":{"command":"make  test"}},{"type":"toolCall","id":"c2","name":"read","arguments":{"path":"a.md"}}],"stopReason":"toolUse","model":"m-asked","responseModel":"m-answered","diagnostics":[{"type":"anthropic_input_transformations"}]}}`,
			decision: []string{"execute::make:" + digestOf("make test"), "read:a.md::"},
			response: decisiontrace.Response{Model: "m-answered", StopReason: "toolUse", InputTransformed: true},
		},
		{
			name:     "a model outside the pattern",
			end:      `{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"stop","model":"bad model\n"}}`,
			decision: []string{"respond"},
			response: decisiontrace.Response{StopReason: "stop"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ts, c := tracedTurn(t.TempDir())
			feed(t, ts, msgStart, tc.end)
			for _, id := range []string{"c1", "c2"} {
				feed(t, ts, fmt.Sprintf(`{"type":"tool_execution_end","toolCallId":%q,"result":{},"isError":false}`, id))
			}
			ms := manifests(c.payloads())
			if len(ms) != 1 {
				t.Fatalf("%d manifests", len(ms))
			}
			m := manifestFromEvent(ms[0])
			var got []string
			for _, a := range m.Decision.Actions {
				got = append(got, strings.Join([]string{string(a.Class), a.Path, a.Program, a.Digest}, ":"))
			}
			if tc.decision[0] == "respond" {
				got = []string{string(m.Decision.Actions[0].Class)}
			}
			if !slices.Equal(got, tc.decision) {
				t.Errorf("decision = %q, want %q", got, tc.decision)
			}
			r := decisiontrace.Response{Model: textOf(ms[0].ResponseModel), Effort: textOf(ms[0].Effort), StopReason: textOf(ms[0].StopReason), InputTransformed: ms[0].InputTransformed != nil && *ms[0].InputTransformed}
			if r != tc.response {
				t.Errorf("response = %+v, want %+v", r, tc.response)
			}
			if err := m.Validate(); err != nil {
				t.Errorf("the manifest does not validate: %v", err)
			}
		})
	}
}

// TestTrace_TooManyUnitsGoUnsegmented: a request of more units than a
// manifest holds is recorded as one unsegmented unit, with its digest,
// and the next step's listing is full again.
func TestTrace_TooManyUnitsGoUnsegmented(t *testing.T) {
	var spans []sp
	for i := range decisiontrace.MaxUnitsPerStep + 1 {
		spans = append(spans, sp{kind: "turn_prompt", holds: fmt.Sprint(i)})
	}
	ts, c := tracedTurn(t.TempDir())
	feed(t, ts, entryLine(t, "big", spans...))
	feed(t, ts, step(t)...)
	feed(t, ts, entryLine(t, "small", sp{kind: "turn_prompt", holds: "p"}))
	feed(t, ts, step(t)...)
	ms := manifests(c.payloads())
	if len(ms) != 2 {
		t.Fatalf("%d manifests", len(ms))
	}
	if ms[0].Segmented || !ms[0].Rebased || len(ms[0].Entered) != 1 || ms[0].Entered[0].Kind != "background" || textOf(ms[0].PayloadSha256) != digestOf("big") {
		t.Errorf("the large step = %+v, want one unsegmented background unit with its digest", ms[0])
	}
	if !ms[1].Rebased || !ms[1].Segmented {
		t.Errorf("the next step = rebased %v, segmented %v; want a full segmented listing", ms[1].Rebased, ms[1].Segmented)
	}
}

// TestTrace_SubAgentLane: a sub-agent's lane is traced on its own: its
// manifests carry its subTaskId and number its steps from 1.
func TestTrace_SubAgentLane(t *testing.T) {
	ts, c := tracedTurn(t.TempDir())
	feed(t, ts, step(t)...)
	lane := ts.newLane(1, "sub-1")
	feed(t, lane, entryLine(t, "L", sp{kind: "turn_prompt", holds: "task"}))
	feed(t, lane, step(t)...)
	feed(t, lane, step(t)...)
	var lanes []string
	for _, m := range manifests(c.payloads()) {
		lanes = append(lanes, fmt.Sprintf("%s#%d", textOf(m.SubTaskId), m.Index))
	}
	if want := []string{"#1", "sub-1#1", "sub-1#2"}; !slices.Equal(lanes, want) {
		t.Errorf("manifests = %q, want %q", lanes, want)
	}
}

// TestTraceEntryOf: only a narvi.trace.v1 custom entry is a trace entry,
// and one that does not hold together is dropped.
func TestTraceEntryOf(t *testing.T) {
	good := traceEntry{V: 1, API: "anthropic-messages", Segmented: true, SHA256: digestOf("x"), Bytes: 20,
		Spans: []traceSpan{{Kind: "turn_prompt", Start: 0, End: 10, Digest: digestOf("p")}, {Kind: "tool_result", Start: 12, End: 20, Ref: "toolu_1", Tool: "read"}}}
	edit := func(f func(*traceEntry)) traceEntry {
		e := good
		e.Spans = slices.Clone(good.Spans)
		f(&e)
		return e
	}
	tests := []struct {
		name      string
		line      string
		isTrace   bool
		holdsTrue bool
	}{
		{"a trace entry", entryRecordLine(t, good), true, true},
		{"a usage entry", `{"type":"entry_appended","entry":{"type":"usage","kind":"cache_refresh"}}`, false, false},
		{"another extension's entry", `{"type":"entry_appended","entry":{"type":"custom","customType":"other","data":{}}}`, false, false},
		{"another record", `{"type":"message_start"}`, false, false},
		{"another version", entryRecordLine(t, edit(func(e *traceEntry) { e.V = 2 })), true, false},
		{"overlapping spans", entryRecordLine(t, edit(func(e *traceEntry) { e.Spans[1].Start = 5 })), true, false},
		{"a span past the request", entryRecordLine(t, edit(func(e *traceEntry) { e.Spans[1].End = 21 })), true, false},
		{"an empty span", entryRecordLine(t, edit(func(e *traceEntry) { e.Spans[0].End = 0 })), true, false},
		{"a kind outside the pattern", entryRecordLine(t, edit(func(e *traceEntry) { e.Spans[0].Kind = "Turn" })), true, false},
		{"a digest that is not sha256", entryRecordLine(t, edit(func(e *traceEntry) { e.Spans[0].Digest = "abc" })), true, false},
		{"a reference holding text", entryRecordLine(t, edit(func(e *traceEntry) { e.Spans[1].Ref = "two words" })), true, false},
		{"spans on an unsegmented request", entryRecordLine(t, edit(func(e *traceEntry) { e.Segmented = false })), true, false},
		{"too many spans", entryRecordLine(t, edit(func(e *traceEntry) {
			e.Spans = nil
			for i := range maxTraceSpans + 1 {
				e.Spans = append(e.Spans, traceSpan{Kind: "assistant", Start: int64(i), End: int64(i + 1)})
			}
			e.Bytes = maxTraceSpans + 1
		})), true, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var rec record
			if err := json.Unmarshal([]byte(tc.line), &rec); err != nil {
				t.Fatal(err)
			}
			e, isTrace := traceEntryOf(rec)
			if isTrace != tc.isTrace || (e != nil) != tc.holdsTrue {
				t.Errorf("traceEntryOf = %v, %v; want a trace entry %v, holding together %v", e != nil, isTrace, tc.isTrace, tc.holdsTrue)
			}
		})
	}
}

// TestFileKind: §52.3's lists of instruction files and ADR paths, from a
// repository's root.
func TestFileKind(t *testing.T) {
	tests := []struct {
		path string
		want decisiontrace.UnitKind
	}{
		{"AGENTS.md", decisiontrace.KindInstructionFile},
		{"sub/dir/AGENTS.override.md", decisiontrace.KindInstructionFile},
		{"CLAUDE.md", decisiontrace.KindInstructionFile},
		{"agents.md", decisiontrace.KindFile},
		{"docs/adr/0001-x.md", decisiontrace.KindADR},
		{"docs/adrs/x.txt", decisiontrace.KindADR},
		{"docs/decisions/0002.md", decisiontrace.KindADR},
		{"adr/0003.md", decisiontrace.KindADR},
		{"architecture/decisions/a.md", decisiontrace.KindADR},
		{"any/where/ADR-12.md", decisiontrace.KindADR},
		{"adr-1.md", decisiontrace.KindADR},
		{"sub/adr/0003.md", decisiontrace.KindFile},
		{"ADR-12.txt", decisiontrace.KindFile},
		{"docs/adr.md", decisiontrace.KindFile},
		{"src/main.go", decisiontrace.KindFile},
	}
	for _, tc := range tests {
		if got := fileKind(tc.path); got != tc.want {
			t.Errorf("fileKind(%q) = %s, want %s", tc.path, got, tc.want)
		}
	}
}

// TestBlobIn: a regular file's git blob id; nothing for a directory, a
// symlink leading out of the root, a file over the bound, and a FIFO,
// which is never waited on.
func TestBlobIn(t *testing.T) {
	ws, _ := workspace(t)
	if got, want := blobIn(ws, "repo/AGENTS.md"), gitBlobID([]byte("AGENTS\n")); got != want {
		t.Errorf("blobIn(AGENTS.md) = %q, want %q", got, want)
	}
	if got := gitBlobID([]byte("hello\n")); got != "ce013625030ba8dba906f756967f9e9ca394464a" {
		t.Errorf("gitBlobID(hello) = %s, not git's", got)
	}
	// On a goroutine of its own, so a blobIn waiting on the FIFO fails the
	// test instead of hanging it; that goroutine is then left blocked.
	done := make(chan []string, 1)
	var g errgroup.Group
	g.Go(func() error {
		var got []string
		for _, p := range []string{"repo", "repo/out", "repo/big.bin", "repo/fifo", "repo/missing", "../ws/repo/AGENTS.md"} {
			if id := blobIn(ws, p); id != "" {
				got = append(got, p)
			}
		}
		done <- got
		return nil
	})
	select {
	case got := <-done:
		if len(got) != 0 {
			t.Errorf("blobIn hashed %q", got)
		}
		_ = g.Wait()
	case <-time.After(10 * time.Second):
		t.Fatal("blobIn waited on a FIFO")
	}
}

// textOf is *p, "" for nil.
func textOf(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// updateManifests rewrites testdata/step_manifests.jsonl, and the lane the
// influence measure's tests read, from the adapter.
var updateManifests = flag.Bool("update-manifests", false, "rewrite testdata/step_manifests.jsonl and internal/domain/influence/testdata/lane.jsonl from the adapter's manifests")

// TestTrace_GoldenManifests: the step_manifest events the adapter sends
// for a fixed turn (a read of an ADR, a command, a step whose capture is
// missing, then the answer) are testdata/step_manifests.jsonl, byte for
// byte. The session actor's integration test delivers that file to the
// real consumer (internal/app/sessionactor,
// TestHandleSandboxEvent_StepManifest_AsThePiAdapterSendsIt), so what this
// adapter sends is what the control plane records.
func TestTrace_GoldenManifests(t *testing.T) {
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for p, content := range map[string]string{"app/.git/HEAD": "ref: refs/heads/main\n", "app/docs/adr/0001-x.md": "ADR\n"} {
		full := filepath.Join(ws, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	read := toolCall{id: "toolu_read", tool: "read", args: map[string]any{"path": "app/docs/adr/0001-x.md"}}
	command := toolCall{id: "toolu_bash", tool: "bash", args: map[string]any{"command": "go test ./... # PLANTED-SECRET"}}
	system := []sp{{kind: "runtime_prompt", ref: "preamble", holds: "pre"}, {kind: "narvi_instructions", ref: "instructions", holds: "narvi"}, {kind: "tool_declarations", ref: "read", holds: "decl"}}
	ts, c := tracedTurn(ws)
	feed(t, ts, concat(
		[]string{entryLine(t, "one", append(slices.Clone(system), sp{kind: "turn_prompt", holds: "prompt"})...)}, step(t, read),
		[]string{entryLine(t, "two", append(slices.Clone(system), sp{kind: "turn_prompt", holds: "prompt"}, sp{kind: "assistant", ref: "toolu_read", holds: "call"}, sp{kind: "tool_result", ref: "toolu_read", tool: "read", holds: "adr"})...)}, step(t, command),
		step(t),
		[]string{entryLine(t, "four", append(slices.Clone(system), sp{kind: "turn_prompt", holds: "prompt"}, sp{kind: "assistant", ref: "toolu_read", holds: "call"}, sp{kind: "tool_result", ref: "toolu_read", tool: "read", holds: "adr"}, sp{kind: "assistant", ref: "toolu_bash", holds: "call2"}, sp{kind: "tool_result", ref: "toolu_bash", tool: "bash", holds: "out"})...)}, step(t),
	)...)
	var b strings.Builder
	for _, m := range manifests(c.payloads()) {
		data, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(data)
		b.WriteByte('\n')
	}
	got := b.String()
	if strings.Contains(got, "PLANTED-SECRET") || strings.Contains(got, ws) {
		t.Fatalf("a manifest holds a command line or a local path:\n%s", got)
	}
	golden := filepath.Join("testdata", "step_manifests.jsonl")
	if *updateManifests {
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("the adapter's manifests differ from %s (run with -update-manifests if the change is meant):\n%s", golden, got)
	}
}

// TestTrace_LaneForTheInfluenceMeasure: the manifests this adapter sends for
// testdata/traced_lane.jsonl, six requests cut by Narvi's own extension
// (piruntime/extensiontest holds its entries to it), are
// internal/domain/influence/testdata/lane.jsonl, byte for byte. That package
// ties each unit to its bytes in the request (technical plan §52.5), and its
// tests read that file, so what they walk is what the extension and this
// adapter write: a file read twice, two files read by one command, a skill
// read through a link, a failed read, a sub-agent's answer, a message
// holding thinking alone, a section pi updated and a compaction.
func TestTrace_LaneForTheInfluenceMeasure(t *testing.T) {
	ws, skill := workspace(t)
	calls := [][]toolCall{
		{{id: "toolu_a", tool: "read", args: map[string]any{"path": "repo/AGENTS.md"}}},
		{
			{id: "toolu_b", tool: "bash", args: map[string]any{"command": "cat repo/docs/adr/0001-x.md repo/src/main.go"}},
			{id: "toolu_c", tool: "read", args: map[string]any{"path": "repo/skill-link/SKILL.md"}},
			{id: "toolu_d", tool: "read", args: map[string]any{"path": "repo/missing.md"}},
		},
		{
			{id: "toolu_e", tool: "narvi_task", args: map[string]any{"type": "explore", "prompt": "look around"}},
			{id: "toolu_f", tool: "bash", args: map[string]any{"command": "go test ./..."}},
		},
		{{id: "toolu_g", tool: "read", args: map[string]any{"path": "repo/AGENTS.md", "offset": 1}}},
		{{id: "toolu_h", tool: "edit", args: map[string]any{"path": "repo/src/main.go", "edits": []any{map[string]any{"oldText": "a", "newText": "b"}}}}},
		nil,
	}
	file, err := os.ReadFile(filepath.Join("testdata", "traced_lane.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(file)), "\n")
	if len(lines) != len(calls) {
		t.Fatalf("%d requests, want %d", len(lines), len(calls))
	}
	type request struct {
		Entry json.RawMessage `json:"entry"`
		Body  json.RawMessage `json:"body"`
	}
	requests := make([]request, len(lines))
	ts, c := tracedTurn(ws, skill)
	for i, line := range lines {
		if err := json.Unmarshal([]byte(line), &requests[i]); err != nil {
			t.Fatal(err)
		}
		records := []string{entryRecordLine(t, requests[i].Entry), msgStart, msgEnd(t, calls[i]...)}
		for _, call := range calls[i] {
			records = append(records, toolRun(t, call, call.id == "toolu_d")...)
		}
		feed(t, ts, records...)
	}
	ms := manifests(c.payloads())
	if len(ms) != len(requests) {
		t.Fatalf("%d manifests, want %d", len(ms), len(requests))
	}
	var b strings.Builder
	out := json.NewEncoder(&b)
	out.SetEscapeHTML(false) // the request keeps its bytes
	for i, m := range ms {
		var entry traceEntry
		if err := json.Unmarshal(requests[i].Entry, &entry); err != nil {
			t.Fatal(err)
		}
		if entry.SHA256 != digestOf(string(requests[i].Body)) {
			t.Fatalf("request %d is not the one its entry describes", i+1)
		}
		spans := make([]decisiontrace.RequestSpan, len(entry.Spans))
		for j, sp := range entry.Spans {
			spans[j] = decisiontrace.RequestSpan{Kind: sp.Kind, Ref: sp.Ref, Start: sp.Start, End: sp.End}
		}
		d := manifestFromEvent(m)
		if err := out.Encode(map[string]any{
			"sha256": entry.SHA256, "body": requests[i].Body, "spans": spans, "decision": d.Decision,
			"delta": decisiontrace.Delta{Index: d.Index, Rebased: d.Rebased, Entered: d.Entered, Left: d.Left},
		}); err != nil {
			t.Fatal(err)
		}
	}
	golden := filepath.Join("..", "..", "..", "domain", "influence", "testdata", "lane.jsonl")
	if *updateManifests {
		if err := os.WriteFile(golden, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if b.String() != string(want) {
		t.Errorf("the lane differs from %s (run with -update-manifests if the change is meant)", golden)
	}
}
