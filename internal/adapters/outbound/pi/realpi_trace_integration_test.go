//go:build integration

package pi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc/pitest"
)

// The real-binary tests of decision tracing (technical plan §52.2,
// §52.3): the pinned pi, Narvi's extension and this adapter, every model
// call going to pitest's loopback fake, which records the bytes of each
// request it receives. No test reaches a real provider.

func rawSHA(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// messageRequests are the Messages requests the fake received, in order.
func messageRequests(f *pitest.Anthropic) []pitest.Request {
	var out []pitest.Request
	for _, r := range f.Requests() {
		if strings.HasSuffix(r.Path, "/v1/messages") {
			out = append(out, r)
		}
	}
	return out
}

// traceEntries are the trace entries pi wrote, in order, from tapped
// records.
func traceEntries(t *testing.T, tp *tapped) []traceEntry {
	t.Helper()
	tp.mu.Lock()
	defer tp.mu.Unlock()
	var out []traceEntry
	for _, raw := range tp.records {
		var rec record
		if json.Unmarshal(raw, &rec) != nil {
			continue
		}
		if e, ok := traceEntryOf(rec); ok {
			if e == nil {
				t.Fatalf("pi wrote a trace entry that does not hold together: %s", raw)
			}
			out = append(out, *e)
		}
	}
	return out
}

// stepStartIDs are the stepIds of the turn's step_start events.
func stepStartIDs(events []any) []string {
	var out []string
	for _, ev := range events {
		if s, ok := ev.(sandboxws.StepStart); ok {
			out = append(out, s.StepId)
		}
	}
	return out
}

// readThenAnswer reads path at the first request, and answers once a
// tool result came back.
func readThenAnswer(path string) func(int, pitest.Request) []map[string]any {
	return func(_ int, req pitest.Request) []map[string]any {
		if strings.Contains(req.Raw, `"tool_result"`) {
			return pitest.TextReply("ANSWERED")
		}
		return pitest.ToolReply("read", map[string]any{"path": path})
	}
}

// TestTrace_ManifestMatchesTheRequestTheProviderReceived: each model step
// of a pi turn sends a manifest after its step_finish, under its stepId,
// recorded and segmented, whose payload digest and size are those of the
// bytes the provider received for that step's request; a JSON-equal body
// with other bytes has another digest, so the comparison is of bytes.
// Every event validates against events.schema.json, and the file the turn
// read is a unit of the next step, its version git's blob id.
func TestTrace_ManifestMatchesTheRequestTheProviderReceived(t *testing.T) {
	r := newRig(t, readThenAnswer("fixture.txt"))
	if err := os.WriteFile(filepath.Join(r.work, "fixture.txt"), []byte("FIXTURE-CONTENT\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := r.turn(context.Background(), prompt("read the fixture", nil))
	if res.err != nil {
		t.Fatal(res.err)
	}
	res.complete(t)
	validate(t, eventsSchema(t), res)
	reqs := messageRequests(r.fake)
	ms := manifests(res.events)
	starts := stepStartIDs(res.events)
	if len(ms) != 2 || len(reqs) != 2 || len(starts) != 2 {
		t.Fatalf("%d manifests, %d requests, %d steps; want 2 of each", len(ms), len(reqs), len(starts))
	}
	for i, m := range ms {
		if m.StepId != starts[i] || m.Index != i+1 || m.Capture != "recorded" || !m.Segmented {
			t.Errorf("manifest %d = step %s index %d capture %s segmented %v; want step %s, index %d, recorded and segmented", i, m.StepId, m.Index, m.Capture, m.Segmented, starts[i], i+1)
		}
		if textOf(m.PayloadSha256) != rawSHA(reqs[i].Raw) || m.PayloadBytes == nil || *m.PayloadBytes != len(reqs[i].Raw) {
			t.Errorf("manifest %d payload = %s, %v bytes; the provider received %s, %d bytes", i, textOf(m.PayloadSha256), m.PayloadBytes, rawSHA(reqs[i].Raw), len(reqs[i].Raw))
		}
	}
	reencoded, err := json.Marshal(reqs[0].Body)
	if err != nil {
		t.Fatal(err)
	}
	if rawSHA(string(reencoded)) == rawSHA(reqs[0].Raw) {
		t.Fatal("a JSON-equal body has the same bytes: this comparison cannot tell bytes from JSON")
	}
	// Each manifest follows its step_finish.
	var order []string
	for _, ev := range res.events {
		switch e := ev.(type) {
		case sandboxws.StepFinish:
			order = append(order, "finish "+e.StepId)
		case sandboxws.StepManifest:
			order = append(order, "manifest "+e.StepId)
		}
	}
	if want := []string{"finish " + starts[0], "manifest " + starts[0], "finish " + starts[1], "manifest " + starts[1]}; !slices.Equal(order, want) {
		t.Errorf("order = %q, want %q", order, want)
	}
	blob := gitHashObject(t, filepath.Join(r.work, "fixture.txt"))
	if !slices.ContainsFunc(ms[1].Entered, func(u sandboxws.TraceUnit) bool {
		return u.Kind == "file" && textOf(u.Origin) == "fixture.txt" && textOf(u.Version) == blob
	}) {
		t.Errorf("the second step's units %v do not hold fixture.txt at %s", units(ms[1]), blob)
	}
}

func units(m sandboxws.StepManifest) []string {
	var out []string
	for _, u := range m.Entered {
		out = append(out, u.Kind+":"+textOf(u.Repo)+":"+textOf(u.Origin)+"@"+textOf(u.Version))
	}
	return out
}

// gitHashObject is the blob id git prints for the file at p.
func gitHashObject(t *testing.T, p string) string {
	t.Helper()
	out, err := exec.Command("git", "hash-object", p).Output()
	if err != nil {
		t.Fatalf("git hash-object %s: %v", p, err)
	}
	return strings.TrimSpace(string(out))
}

// stubExtension copies Narvi's extension beside a trace.ts whose
// registerTrace registers nothing, and returns the copy's index.ts: the
// extension with every byte of it but its hook.
func stubExtension(t *testing.T, extensionPath string) string {
	t.Helper()
	src := filepath.Dir(extensionPath)
	dst := t.TempDir()
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || e.Name() == "trace.ts" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, e.Name()), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	stub := "export function registerTrace(_pi: unknown): void {}\n"
	if err := os.WriteFile(filepath.Join(dst, "trace.ts"), []byte(stub), 0o644); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dst, "index.ts")
}

// TestTrace_PayloadUnchangedByTheHook: the same turn, on the same
// workspace, with Narvi's extension and with the same extension less its
// trace hook: the provider receives the same bytes, request by request.
// The hook only reads.
func TestTrace_PayloadUnchangedByTheHook(t *testing.T) {
	r := newRig(t, readThenAnswer("fixture.txt"))
	if err := os.WriteFile(filepath.Join(r.work, "fixture.txt"), []byte("FIXTURE-CONTENT\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func() []pitest.Request {
		before := len(messageRequests(r.fake))
		res := r.turn(context.Background(), prompt("read the fixture", nil))
		if res.err != nil {
			t.Fatal(res.err)
		}
		res.complete(t)
		return messageRequests(r.fake)[before:]
	}
	with := run()
	// tap starts the adapter anew from the rig's config, now naming the
	// extension without its hook.
	r.cfg.Layout.ExtensionPath = stubExtension(t, r.cfg.Layout.ExtensionPath)
	tp := &tapped{}
	r.tap(tp)
	without := run()
	if len(traceEntries(t, tp)) != 0 {
		t.Fatal("the stubbed extension still traced")
	}
	if len(with) != 2 || len(without) != 2 {
		t.Fatalf("%d requests with the hook, %d without; want 2 each", len(with), len(without))
	}
	for i := range with {
		if with[i].Raw != without[i].Raw {
			t.Errorf("request %d differs with the hook:\nwith:    %s\nwithout: %s", i, with[i].Raw, without[i].Raw)
		}
	}
}

// TestTrace_EveryByteLabelled: the spans of each traced request tile the
// bytes the provider received: in order, apart and inside them, each
// labelled span a JSON value or a part of the system text, and no text of
// the request -- the prompt, a tool's output, an answer, Narvi's
// instructions -- in the bytes no span covers.
func TestTrace_EveryByteLabelled(t *testing.T) {
	r := newRig(t, readThenAnswer("fixture.txt"))
	if err := os.WriteFile(filepath.Join(r.work, "fixture.txt"), []byte("FIXTURE-CONTENT\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tp := &tapped{}
	r.tap(tp)
	res := r.turn(context.Background(), prompt("PROMPT-MARKER read the fixture", nil))
	if res.err != nil {
		t.Fatal(res.err)
	}
	reqs := messageRequests(r.fake)
	entries := traceEntries(t, tp)
	if len(entries) != len(reqs) || len(reqs) != 2 {
		t.Fatalf("%d entries for %d requests; want 2 of each", len(entries), len(reqs))
	}
	for i, e := range entries {
		raw := reqs[i].Raw
		if e.SHA256 != rawSHA(raw) || e.Bytes != int64(len(raw)) || !e.Segmented || e.API != "anthropic-messages" {
			t.Fatalf("entry %d = %s, %d bytes, segmented %v, %s; the request was %s, %d bytes", i, e.SHA256, e.Bytes, e.Segmented, e.API, rawSHA(raw), len(raw))
		}
		var frame strings.Builder
		var at int64
		kinds := map[string]int{}
		for _, s := range e.Spans {
			if s.Start < at || s.End <= s.Start || s.End > e.Bytes {
				t.Fatalf("entry %d: span %+v is out of order or outside the request", i, s)
			}
			frame.WriteString(raw[at:s.Start])
			at = s.End
			kinds[s.Kind]++
			text := raw[s.Start:s.End]
			if !systemKinds[s.Kind] || s.Ref == "update" || s.Kind == "tool_declarations" {
				if !json.Valid([]byte(text)) {
					t.Errorf("entry %d: %s span %q is not a JSON value", i, s.Kind, text)
				}
				continue
			}
			if !json.Valid([]byte(`"` + text + `"`)) {
				t.Errorf("entry %d: %s span is not a part of a JSON string", i, s.Kind)
			}
		}
		frame.WriteString(raw[at:])
		for _, marker := range []string{"PROMPT-MARKER", "FIXTURE-CONTENT", "Narvi's instructions", "pi, a coding agent harness", `"read the`} {
			if strings.Contains(frame.String(), marker) {
				t.Errorf("entry %d: the bytes no span covers hold %q: %s", i, marker, frame.String())
			}
		}
		for _, k := range []string{"runtime_prompt", "narvi_instructions", "tool_declarations", "turn_prompt"} {
			if kinds[k] == 0 {
				t.Errorf("entry %d labels no %s span: %v", i, k, kinds)
			}
		}
		if i == 1 && (kinds["tool_result"] != 1 || kinds["assistant"] == 0) {
			t.Errorf("entry 1 labels %d tool results and %d assistant spans, want 1 and some", kinds["tool_result"], kinds["assistant"])
		}
	}
}

// gitRepo makes dir a repository holding files, committed.
func gitRepo(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for p, content := range files {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"add", "."},
		{"-c", "user.name=Narvi Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "fixture"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

// TestTrace_PlantedMarkersLabelledAtTheirStep: files read by the read
// tool, bash cat, sed -n and git show, a delivered skill's SKILL.md and a
// file in its directory read through a symlink, an ADR and an AGENTS.md
// are each a unit of the step after their read, not before, with their
// kind, their repository and their path; a version equal to git
// hash-object's (git show's names no version: only git knows the ref's
// blob); bash reads flagged heuristic, a ranged one partial; the skill's
// units named by the delivered set, never by the path typed. No event
// carries a file's text, the prompt or a command line: a command that is
// no read is in its step's decision as a digest only.
func TestTrace_PlantedMarkersLabelledAtTheirStep(t *testing.T) {
	type read struct {
		tool  string
		input map[string]any
	}
	// The delivered skill lies outside the workspace, as §46.2 delivers one
	// (piruntime.Profile refuses a skill under the working directory).
	skillRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	skillDir := filepath.Join(skillRoot, "tidy")
	script := []read{
		{"read", map[string]any{"path": "repo/docs/adr/0001-x.md"}},
		{"read", map[string]any{"path": "repo/AGENTS.md"}},
		{"bash", map[string]any{"command": "cat repo/c.txt"}},
		{"bash", map[string]any{"command": "sed -n 1,1p repo/src/a.go"}},
		{"bash", map[string]any{"command": "cd repo && git show HEAD:b.txt"}},
		{"read", map[string]any{"path": filepath.Join(skillDir, "SKILL.md")}},
		{"read", map[string]any{"path": "tidy-link/ref/guide.md"}},
		{"bash", map[string]any{"command": "printf SECRET-COMMAND-MARKER > /dev/null"}},
	}
	reads := len(script) - 1
	r := newRig(t, func(n int, _ pitest.Request) []map[string]any {
		if n < len(script) {
			return pitest.MessageEvents("tool_use", pitest.ToolBlock(0, "toolu_m"+string(rune('a'+n)), script[n].tool, script[n].input))
		}
		return pitest.TextReply("READ-ALL")
	}, func(c *Config) {
		c.Skills = []DeliveredSkill{{Name: "tidy", Path: filepath.Join(skillDir, "SKILL.md"), TreeID: strings.Repeat("b", 40)}}
	})
	repo := filepath.Join(r.work, "repo")
	gitRepo(t, repo, map[string]string{
		"docs/adr/0001-x.md": "ADR-MARKER\n",
		"AGENTS.md":          "AGENTS-MARKER\n",
		"src/a.go":           "package a // SED-MARKER\n",
		"b.txt":              "SHOW-MARKER\n",
		"c.txt":              "CAT-MARKER\n",
	})
	for p, content := range map[string]string{"SKILL.md": "---\nname: tidy\ndescription: Tidies.\n---\nSKILL-MARKER\n", "ref/guide.md": "GUIDE-MARKER\n"} {
		full := filepath.Join(skillDir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(skillDir, filepath.Join(r.work, "tidy-link")); err != nil {
		t.Fatal(err)
	}
	res := r.turn(context.Background(), prompt("read every marker", nil))
	if res.err != nil {
		t.Fatal(res.err)
	}
	res.complete(t)
	validate(t, eventsSchema(t), res)
	ms := manifests(res.events)
	if len(ms) != len(script)+1 {
		t.Fatalf("%d manifests, want %d", len(ms), len(script)+1)
	}
	want := []struct{ kind, repo, origin, version, flags string }{
		{"adr", "repo", "docs/adr/0001-x.md", gitHashObject(t, filepath.Join(repo, "docs/adr/0001-x.md")), ""},
		{"instruction_file", "repo", "AGENTS.md", gitHashObject(t, filepath.Join(repo, "AGENTS.md")), ""},
		{"file", "repo", "c.txt", gitHashObject(t, filepath.Join(repo, "c.txt")), "heuristic"},
		{"file", "repo", "src/a.go", gitHashObject(t, filepath.Join(repo, "src/a.go")), "partial heuristic"},
		{"file", "repo", "b.txt", "", "heuristic"},
		{"skill_body", "", "tidy", strings.Repeat("b", 40), ""},
		{"skill_file", "", "tidy/ref/guide.md", gitHashObject(t, filepath.Join(skillDir, "ref/guide.md")), ""},
	}
	for i, w := range want {
		match := func(u sandboxws.TraceUnit) bool {
			flags := ""
			if u.Partial != nil && *u.Partial {
				flags += "partial "
			}
			if u.Heuristic != nil && *u.Heuristic {
				flags += "heuristic"
			}
			return u.Kind == w.kind && textOf(u.Repo) == w.repo && textOf(u.Origin) == w.origin && textOf(u.Version) == w.version && strings.TrimSpace(flags) == w.flags
		}
		for j := 0; j <= i; j++ {
			if slices.ContainsFunc(ms[j].Entered, match) {
				t.Errorf("marker %d (%s %s) is a unit of step %d, before its read's result came back", i, w.kind, w.origin, j+1)
			}
		}
		if !ms[i+1].Rebased && !slices.ContainsFunc(ms[i+1].Entered, match) {
			t.Errorf("marker %d (%s %s %s) did not enter at step %d: %v", i, w.kind, w.origin, w.version, i+2, units(ms[i+1]))
		}
	}
	// The skill's units are named by the delivered set: the typed path
	// (tidy-link/...) is in no unit.
	for _, m := range ms {
		for _, u := range m.Entered {
			if strings.Contains(textOf(u.Origin), "tidy-link") {
				t.Errorf("a unit is named by the typed path: %+v", u)
			}
		}
	}
	// The decision of each reading step is a read of its path, the last
	// command's an execution kept as a digest.
	for i, m := range ms[:reads] {
		if len(m.Decision) != 1 || m.Decision[0].Class != "read" {
			t.Errorf("step %d decision = %+v, want one read", i+1, m.Decision)
		}
	}
	if d := ms[reads].Decision; len(d) != 1 || d[0].Class != "execute" || textOf(d[0].Program) != "printf" || d[0].Digest == nil {
		t.Errorf("the command's step decision = %+v, want an execution of printf with a digest", d)
	}
	for _, ev := range res.events {
		if _, ok := ev.(sandboxws.StepManifest); !ok {
			continue
		}
		data, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		for _, marker := range []string{"MARKER", "read every marker", "printf SECRET", "sed -n", "git show", "cat repo"} {
			if strings.Contains(string(data), marker) {
				t.Errorf("a step_manifest carries %q: %s", marker, data)
			}
		}
	}
	if d := ms[len(script)].Decision; len(d) != 1 || d[0].Class != "respond" {
		t.Errorf("the last step's decision = %+v, want respond", d)
	}
}

// TestTrace_DeltaFoldsToTheFullListing_RealPi: over two turns of one
// conversation, the second compacted by pi when its request overflows,
// every recorded step's folded listing equals the full listing its own
// entry gives, and the step whose history is the compaction's summary is
// rebased.
func TestTrace_DeltaFoldsToTheFullListing_RealPi(t *testing.T) {
	long := strings.Repeat("History that fills the context window. ", 4000)
	r := newRig(t, func(n int, req pitest.Request) []map[string]any {
		switch n {
		case 0:
			return pitest.ToolReply("read", map[string]any{"path": "fixture.txt"})
		case 1:
			return pitest.TextReply(long)
		case 2:
			return pitest.HTTPError(400, "prompt is too long: 213462 tokens > 200000 maximum")
		case 3:
			return pitest.MessageEventsUsing(pitest.Usage{Input: 900, Output: 70}, "end_turn", pitest.TextBlock(0, "SUMMARY OF THE CONVERSATION"))
		default:
			return pitest.TextReply("AFTER-COMPACTION")
		}
	})
	if err := os.WriteFile(filepath.Join(r.work, "fixture.txt"), []byte("FIXTURE-CONTENT\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tp := &tapped{}
	r.tap(tp)
	first := r.turn(context.Background(), prompt("read the fixture", nil))
	if first.err != nil {
		t.Fatal(first.err)
	}
	conv := first.conversationID
	second := r.turn(context.Background(), prompt("one more", &conv))
	if second.err != nil {
		t.Fatal(second.err)
	}
	if ec := second.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Fatalf("the second turn ended %s", ec.Outcome)
	}
	entries := map[string]traceEntry{}
	for _, e := range traceEntries(t, tp) {
		entries[e.SHA256] = e
	}
	summarised := false
	for turn, res := range []turnResult{first, second} {
		ms := manifests(res.events)
		var deltas []decisiontrace.Delta
		for _, m := range ms {
			dm := manifestFromEvent(m)
			deltas = append(deltas, decisiontrace.Delta{Index: dm.Index, Rebased: dm.Rebased, Entered: dm.Entered, Left: dm.Left})
		}
		folded := decisiontrace.Fold(deltas)
		for i, m := range ms {
			if m.Capture != "recorded" {
				continue
			}
			e, ok := entries[textOf(m.PayloadSha256)]
			if !ok {
				t.Fatalf("turn %d step %d names a request no entry traced", turn+1, i+1)
			}
			full := newLaneTrace(r.adapter.trace).units(&e)
			var want, got []string
			for _, u := range full {
				want = append(want, string(u.unit.Kind)+":"+u.unit.Origin+":"+u.unit.Version)
			}
			for _, p := range folded[i].Units {
				got = append(got, string(p.Unit.Kind)+":"+p.Unit.Origin+":"+p.Unit.Version)
			}
			slices.Sort(want)
			slices.Sort(got)
			if !folded[i].Complete || !slices.Equal(got, want) {
				t.Errorf("turn %d step %d: folded (complete %v)\n  %q\nwant\n  %q", turn+1, i+1, folded[i].Complete, got, want)
			}
			if slices.Contains(got, "background:summary:") && !m.Rebased {
				t.Errorf("turn %d step %d holds the compaction's summary and is not rebased", turn+1, i+1)
			}
			if turn == 1 && slices.Contains(got, "background:summary:") {
				summarised = true
			}
		}
	}
	if !summarised {
		t.Error("no step of the second turn held the compaction's summary")
	}
}

// TestTrace_RebuiltPayloadIsTheOneRecorded: the provider refuses the first
// send for its strict tools, as the provider refuses one over its limits, and pi
// rebuilds the request without them and sends it again: one step, whose
// manifest records the second payload, the one that was answered.
func TestTrace_RebuiltPayloadIsTheOneRecorded(t *testing.T) {
	r := newRig(t, func(n int, req pitest.Request) []map[string]any {
		if n == 0 {
			return pitest.HTTPError(400, "Too many strict tools (21 > 20)")
		}
		return pitest.TextReply("REBUILT")
	})
	res := r.turn(context.Background(), prompt("answer", nil))
	if res.err != nil {
		t.Fatal(res.err)
	}
	res.complete(t)
	reqs := messageRequests(r.fake)
	ms := manifests(res.events)
	if len(reqs) != 2 {
		t.Fatalf("pi sent %d requests, want the refused one and its rebuild: the pinned model's tools are strict (compat.supportsStrictTools)", len(reqs))
	}
	if reqs[0].Raw == reqs[1].Raw {
		t.Fatal("pi sent the same payload twice: no rebuild")
	}
	if len(ms) != 1 {
		t.Fatalf("%d manifests, want 1", len(ms))
	}
	if textOf(ms[0].PayloadSha256) != rawSHA(reqs[1].Raw) {
		t.Errorf("the step recorded %s; the rebuilt payload is %s, the first %s", textOf(ms[0].PayloadSha256), rawSHA(reqs[1].Raw), rawSHA(reqs[0].Raw))
	}
}
