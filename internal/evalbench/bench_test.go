package evalbench_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/adapters/inbound/verdictwire"
	"github.com/narvidev/narvi/internal/domain/evalscore"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/evalbench"
)

// repoLayout is the repository these tests run in.
var repoLayout = evalbench.Layout{Root: filepath.Join("..", "..")}

// TestCommittedCases pins the decided first case set, twelve review cases
// and three clean ones, as a floor: cases may be added (plan and build
// cases join later) without failing this test. Every file is valid
// against evals/case.schema.json and accepted by scoring.
func TestCommittedCases(t *testing.T) {
	schema, err := evalbench.LoadCaseSchema(repoLayout.CaseSchema())
	if err != nil {
		t.Fatal(err)
	}
	cases, err := evalbench.LoadCases(repoLayout.Cases(), schema)
	if err != nil {
		t.Fatal(err)
	}
	review, clean := 0, 0
	scoreCases := make([]evalscore.Case, 0, len(cases))
	for _, c := range cases {
		switch c.Kind {
		case evalbench.KindReview:
			review++
		case evalbench.KindClean:
			clean++
		}
		scoreCases = append(scoreCases, c.Score())
	}
	if review < 12 || clean < 3 {
		t.Errorf("committed cases: %d review, %d clean; want at least 12 and 3", review, clean)
	}
	if _, err := evalscore.Score(scoreCases, nil); err != nil {
		t.Errorf("scoring refuses the committed cases: %v", err)
	}
}

const validCase = `{
  "id": "a-case",
  "kind": "review",
  "title": "feat: something",
  "pullRequest": 7,
  "fetchRef": "refs/pull/7/head",
  "base": "1111111111111111111111111111111111111111",
  "head": "2222222222222222222222222222222222222222",
  "defects": [{
    "id": "d1", "severity": "high", "severityRecorded": true, "statement": "It breaks.",
    "confirmedBy": "review round 1", "fixedBy": "3333333333333333333333333333333333333333",
    "locations": [{"path": "a/b.go", "startLine": 3, "endLine": 9}]
  }],
  "provenance": "Pinned by hand."
}`

func TestLoadCases_Refuses(t *testing.T) {
	schema, err := evalbench.LoadCaseSchema(repoLayout.CaseSchema())
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		file    string
		content string
		wantErr string
	}{
		{name: "valid", file: "a-case.json", content: validCase},
		{name: "not JSON", file: "a-case.json", content: `{`, wantErr: "not JSON"},
		{name: "id is not the file name", file: "other.json", content: validCase, wantErr: "file name"},
		{name: "missing provenance", file: "a-case.json", content: strings.Replace(validCase, `"provenance": "Pinned by hand."`, `"x": 1`, 1), wantErr: "case.schema.json"},
		{name: "short sha", file: "a-case.json", content: strings.Replace(validCase, `"1111111111111111111111111111111111111111"`, `"1111"`, 1), wantErr: "case.schema.json"},
		{name: "same base and head", file: "a-case.json", content: strings.Replace(validCase, `"2222222222222222222222222222222222222222"`, `"1111111111111111111111111111111111111111"`, 1), wantErr: "same base and head"},
		{name: "review case without defect", file: "a-case.json", content: strings.Replace(validCase, `"defects": [{`, `"defects": [], "x": [{`, 1), wantErr: "case.schema.json"},
		{name: "clean case with a defect", file: "a-case.json", content: strings.Replace(validCase, `"kind": "review"`, `"kind": "clean"`, 1), wantErr: "case.schema.json"},
		{name: "unknown severity", file: "a-case.json", content: strings.Replace(validCase, `"high"`, `"critical"`, 1), wantErr: "case.schema.json"},
		{name: "line zero", file: "a-case.json", content: strings.Replace(validCase, `"startLine": 3`, `"startLine": 0`, 1), wantErr: "case.schema.json"},
		{name: "inverted range", file: "a-case.json", content: strings.Replace(validCase, `"endLine": 9`, `"endLine": 2`, 1), wantErr: "line range"},
		{name: "absolute path", file: "a-case.json", content: strings.Replace(validCase, `"a/b.go"`, `"/a/b.go"`, 1), wantErr: "case.schema.json"},
		{name: "fetch ref of another branch", file: "a-case.json", content: strings.Replace(validCase, `"refs/pull/7/head"`, `"refs/heads/dev"`, 1), wantErr: "case.schema.json"},
		{name: "two defects with one id", file: "a-case.json", content: strings.Replace(validCase, `"locations": [{"path": "a/b.go", "startLine": 3, "endLine": 9}]
  }]`, `"locations": [{"path": "a/b.go", "startLine": 3, "endLine": 9}]
  }, {
    "id": "d1", "severity": "low", "severityRecorded": false, "statement": "Again.",
    "confirmedBy": "review round 1", "fixedBy": "3333333333333333333333333333333333333333",
    "locations": [{"path": "c.go", "startLine": 1, "endLine": 1}]
  }]`, 1), wantErr: "two defects"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, tc.file), []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := evalbench.LoadCases(dir, schema)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("LoadCases: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("LoadCases error = %v, want one containing %q", err, tc.wantErr)
			}
		})
	}
}

// fakeRunner stands in for the live mode: it returns a fixed set.
type fakeRunner struct{ set evalbench.RecordedSet }

func (f fakeRunner) Run(context.Context, []evalbench.Case) (evalbench.RecordedSet, error) {
	return f.set, nil
}

var _ evalbench.Runner = fakeRunner{}

func validPayload(findings string) []byte {
	return []byte(`{"riskLevel":"low","premise":"ok","blastRadius":[],"filesChanged":1,"testsCoverage":"adequate","docsDrift":"none","proposedShippable":"auto","summary":"s","digest":{"summary":"d","descriptionAdequacy":"ok","adequacyExplanation":"e"},"factCheck":"done","factCheckKilled":0,"findings":[` + findings + `]}`)
}

const trueFinding = `{"severity":"high","filePath":"a/b.go","line":5,"description":"x","source":"primary"}`

// mustCase decodes a case literal the way LoadCases would.
func mustCase(t *testing.T, raw string) evalbench.Case {
	t.Helper()
	var c evalbench.Case
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		t.Fatal(err)
	}
	return c
}

// currentValues is a complete set of current values for tests that build
// a set in memory.
var currentValues = evalbench.CurrentValues{Stamp: evalscore.Stamp{
	Prompts: "p", Model: "m", Effort: "e", RuntimeName: "r", RuntimeVersion: "1", ExtensionLockfile: "none",
}}

// TestRecordedSet_WhatARunnerProducesReplays is the seam live mode plugs
// into: a Runner's set, written and read back, replays as it was produced.
func TestRecordedSet_WhatARunnerProducesReplays(t *testing.T) {
	c := mustCase(t, validCase)
	produced, err := fakeRunner{set: evalbench.RecordedSet{
		Source: evalbench.SourceLive,
		Stamp:  currentValues.Stamp,
		Runs: []evalbench.RecordedRun{
			{CaseID: "z-case", CaseHash: evalbench.CaseHash(c), Head: c.Head, ReviewDepth: reviewtriage.DepthDeep},
			{CaseID: c.ID, CaseHash: evalbench.CaseHash(c), Head: c.Head, ReviewDepth: reviewtriage.DepthLight,
				Verdict: validPayload(trueFinding), Passes: []evalbench.PassOutput{{Name: "fact-check", Output: "killed none"}}},
		},
	}}.Run(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "set")
	if err := evalbench.WriteRecordedSet(dir, produced); err != nil {
		t.Fatal(err)
	}
	if err := evalbench.WriteRecordedSet(dir, produced); err == nil {
		t.Error("WriteRecordedSet wrote over an existing set")
	}
	loaded, err := evalbench.LoadRecordedSet(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := produced
	want.Runs = []evalbench.RecordedRun{produced.Runs[1], produced.Runs[0]}
	want.Runs[1].Passes = []evalbench.PassOutput{}
	if !reflect.DeepEqual(loaded, want) {
		t.Fatalf("loaded set differs\n got: %+v\nwant: %+v", loaded, want)
	}
	replays := evalbench.Replay(loaded, currentValues, []evalbench.Case{c})
	if len(replays) != 2 || replays[0].Run.Outcome != evalscore.OutcomeAccepted || replays[0].Passes != 1 || replays[1].Run.Outcome != evalscore.OutcomeNoVerdict {
		t.Errorf("replays = %+v", replays)
	}
}

func TestWriteRecordedSet_Refuses(t *testing.T) {
	c := mustCase(t, validCase)
	good := evalbench.RecordedRun{CaseID: c.ID, CaseHash: evalbench.CaseHash(c), Head: c.Head, ReviewDepth: reviewtriage.DepthLight}
	tests := []struct {
		name string
		set  evalbench.RecordedSet
	}{
		{"no source", evalbench.RecordedSet{Stamp: currentValues.Stamp, Runs: []evalbench.RecordedRun{good}}},
		{"stamp missing a field", evalbench.RecordedSet{Source: evalbench.SourceLive, Runs: []evalbench.RecordedRun{good}}},
		{"run without case hash", evalbench.RecordedSet{Source: evalbench.SourceLive, Stamp: currentValues.Stamp, Runs: []evalbench.RecordedRun{{CaseID: c.ID, Head: c.Head, ReviewDepth: reviewtriage.DepthLight}}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := evalbench.WriteRecordedSet(filepath.Join(t.TempDir(), "set"), tc.set); err == nil {
				t.Error("WriteRecordedSet accepted it")
			}
		})
	}
}

func TestLoadRecordedSet_Refuses(t *testing.T) {
	const stamp = `{"prompts":"p","model":"m","effort":"e","runtimeName":"r","runtimeVersion":"1","extensionLockfile":"none","policyVersion":""}`
	hash := "sha256:" + strings.Repeat("a", 64)
	head := strings.Repeat("2", 40)
	run := func(fields string) string {
		return `{"caseId":"a","caseHash":"` + hash + `","head":"` + head + `","reviewDepth":"light"` + fields + `}`
	}
	set := func(source, runs string) string {
		return `{"source":"` + source + `","stamp":` + stamp + `,"runs":[` + runs + `]}`
	}
	passes := map[string]string{"a/passes.json": `{"passes":[]}`}
	withVerdict := map[string]string{"a/passes.json": `{"passes":[]}`, "a/verdict.json": `{}`}
	tests := []struct {
		name    string
		set     string
		files   map[string]string
		wantErr string
	}{
		{name: "valid, verdict posted", set: set("live", run(`,"verdictPosted":true`)), files: withVerdict},
		{name: "valid, no verdict posted", set: set("seed", run(`,"verdictPosted":false`)), files: passes},
		{name: "unknown source", set: set("guess", run(`,"verdictPosted":false`)), files: passes, wantErr: "source"},
		{name: "stamp missing a field", set: `{"source":"live","stamp":{"prompts":"p"},"runs":[]}`, wantErr: "stamp lacks"},
		{name: "unknown field", set: `{"source":"live","stamp":` + stamp + `,"runs":[],"extra":1}`, wantErr: "unknown field"},
		{name: "a field the format no longer has", set: set("live", run(`,"verdictPosted":false,"sourceInstructed":true`)), files: passes, wantErr: "unknown field"},
		{name: "trailing data", set: set("live", "") + ` {}`, wantErr: "trailing data"},
		{name: "run without case id", set: set("live", `{"caseHash":"`+hash+`","head":"`+head+`","reviewDepth":"light"}`), wantErr: "without a case id"},
		{name: "malformed case hash", set: set("live", `{"caseId":"a","caseHash":"x","head":"`+head+`","reviewDepth":"light"}`), wantErr: "case hash"},
		{name: "malformed head", set: set("live", `{"caseId":"a","caseHash":"`+hash+`","head":"main","reviewDepth":"light"}`), wantErr: "head"},
		{name: "two runs of one case", set: set("live", run(``)+","+run(``)), files: passes, wantErr: "two recorded runs"},
		{name: "unknown depth", set: set("live", `{"caseId":"a","caseHash":"`+hash+`","head":"`+head+`","reviewDepth":"medium"}`), wantErr: "review depth"},
		{name: "a directory no run names", set: set("live", ""), files: map[string]string{"stray/passes.json": `{"passes":[]}`}, wantErr: "no run"},
		{name: "missing run directory", set: set("live", run(`,"verdictPosted":false`)), wantErr: "passes.json"},
		{name: "verdict present but said not posted", set: set("live", run(`,"verdictPosted":false`)), files: withVerdict, wantErr: "says no verdict"},
		{name: "verdict said posted but absent", set: set("live", run(`,"verdictPosted":true`)), files: passes, wantErr: "holds no verdict.json"},
		{name: "passes with trailing data", set: set("live", run(`,"verdictPosted":false`)), files: map[string]string{"a/passes.json": `{"passes":[]} x`}, wantErr: "trailing data"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{"set.json": tc.set})
			writeFiles(t, dir, tc.files)
			_, err := evalbench.LoadRecordedSet(dir)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("LoadRecordedSet: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("LoadRecordedSet error = %v, want one containing %q", err, tc.wantErr)
			}
		})
	}
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestReplay pins how each recorded payload reads. A malformed payload is
// refused by the shared parsing path and counted, never dropped; a run of
// a case that changed since reads "not measured".
func TestReplay(t *testing.T) {
	c := mustCase(t, validCase)
	edited := c
	edited.Base = strings.Repeat("9", 40)
	line := 5
	oversized := []byte(strings.Repeat(" ", verdictwire.MaxBodyBytes) + string(validPayload(``)))
	tests := []struct {
		name        string
		verdict     []byte
		depth       reviewtriage.ReviewDepth
		caseNow     evalbench.Case
		head        string
		wantPayload string
		wantOutcome evalscore.Outcome
		wantFinds   []evalscore.Finding
		wantRefusal string
	}{
		{name: "accepted", verdict: validPayload(trueFinding),
			wantPayload: evalbench.PayloadAccepted, wantOutcome: evalscore.OutcomeAccepted, wantFinds: []evalscore.Finding{{Path: "a/b.go", Line: &line}}},
		{name: "accepted with no finding", verdict: validPayload(``),
			wantPayload: evalbench.PayloadAccepted, wantOutcome: evalscore.OutcomeAccepted, wantFinds: []evalscore.Finding{}},
		{name: "malformed JSON refused at decode", verdict: []byte(`{"riskLevel":`),
			wantPayload: evalbench.PayloadRefused, wantOutcome: evalscore.OutcomeRefused, wantRefusal: "unexpected EOF"},
		{name: "empty payload refused", verdict: []byte{},
			wantPayload: evalbench.PayloadRefused, wantOutcome: evalscore.OutcomeRefused, wantRefusal: "EOF"},
		{name: "a payload over the endpoint's body cap refused", verdict: oversized,
			wantPayload: evalbench.PayloadRefused, wantOutcome: evalscore.OutcomeRefused, wantRefusal: "request body too large"},
		{name: "a finding without source refused: the current prompt asks for one", verdict: validPayload(`{"severity":"high","filePath":"a/b.go","line":4,"description":"x"}`),
			wantPayload: evalbench.PayloadRefused, wantOutcome: evalscore.OutcomeRefused, wantRefusal: "source"},
		{name: "light payload refused on the deep path", verdict: validPayload(``), depth: reviewtriage.DepthDeep,
			wantPayload: evalbench.PayloadRefused, wantOutcome: evalscore.OutcomeRefused, wantRefusal: "deep-path"},
		{name: "no verdict", wantPayload: evalbench.PayloadNone, wantOutcome: evalscore.OutcomeNoVerdict},
		{name: "the case's base changed since the run", verdict: validPayload(trueFinding), caseNow: edited,
			wantPayload: evalbench.PayloadAccepted, wantOutcome: evalscore.OutcomeCaseChanged},
		{name: "the run names another head", verdict: validPayload(trueFinding), head: strings.Repeat("8", 40),
			wantPayload: evalbench.PayloadAccepted, wantOutcome: evalscore.OutcomeCaseChanged},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			depth := tc.depth
			if depth == "" {
				depth = reviewtriage.DepthLight
			}
			head := tc.head
			if head == "" {
				head = c.Head
			}
			caseNow := tc.caseNow
			if caseNow.ID == "" {
				caseNow = c
			}
			set := evalbench.RecordedSet{Source: evalbench.SourceLive, Stamp: currentValues.Stamp, Runs: []evalbench.RecordedRun{
				{CaseID: c.ID, CaseHash: evalbench.CaseHash(c), Head: head, ReviewDepth: depth, Verdict: tc.verdict},
			}}
			got := evalbench.Replay(set, currentValues, []evalbench.Case{caseNow})[0]
			if got.Payload != tc.wantPayload || got.Run.Outcome != tc.wantOutcome {
				t.Fatalf("payload %q outcome %q, want %q %q (refusal %q)", got.Payload, got.Run.Outcome, tc.wantPayload, tc.wantOutcome, got.Refusal)
			}
			if !strings.Contains(got.Refusal, tc.wantRefusal) || (tc.wantRefusal == "") != (got.Refusal == "") {
				t.Errorf("refusal %q, want one containing %q", got.Refusal, tc.wantRefusal)
			}
			if tc.wantOutcome == evalscore.OutcomeAccepted && !reflect.DeepEqual(got.Run.Findings, tc.wantFinds) {
				t.Errorf("findings %+v, want %+v", got.Run.Findings, tc.wantFinds)
			}
			if tc.wantOutcome != evalscore.OutcomeAccepted && got.Run.Findings != nil {
				t.Errorf("a %s run carries findings %+v", tc.wantOutcome, got.Run.Findings)
			}
		})
	}
}

// TestReplayFacts pins where replay takes the server's facts: the run's
// depth, and whether the current instruction asks for finding sources,
// read the way the endpoint reads the stored prompt.
func TestReplayFacts(t *testing.T) {
	for _, depth := range []reviewtriage.ReviewDepth{reviewtriage.DepthLight, reviewtriage.DepthDeep} {
		facts := evalbench.ReplayFacts(depth)
		want := review.PromptInstructsFindingSource(review.RenderTurnPrompt("", review.PreFetchedContext{DeepPath: depth == reviewtriage.DepthDeep}))
		if facts.ReviewDepth != depth || facts.SourceInstructed != want || !want {
			t.Errorf("ReplayFacts(%s) = %+v, want depth %s and SourceInstructed %v (the current prompt asks for sources)", depth, facts, depth, want)
		}
	}
}

// TestRunRecorded_CommittedSeed runs the committed bench as CI does. It
// depends on no count of cases: a contract change (a new wire field, a new
// case, a new rule in the parsing path) must update the seed set under
// evals/recorded/ in the same pull request, and this test only requires
// that every seed payload still parses, that nothing reads as measured,
// and that the report reproduces byte for byte.
func TestRunRecorded_CommittedSeed(t *testing.T) {
	res, err := evalbench.RunRecorded(evalbench.Options{Layout: repoLayout})
	if err != nil {
		t.Fatal(err)
	}
	s := res.Summary
	if s.Cases == 0 || s.Measured != 0 || s.Recall.Defined() || s.Precision.Defined() || s.CleanPass.Defined() || len(res.NotMeasured) == 0 {
		t.Errorf("seed summary = %+v, not measured because %v; want nothing measured and no rate", s, res.NotMeasured)
	}
	for _, rp := range res.Replays {
		if rp.Payload == evalbench.PayloadRefused {
			t.Errorf("the seed payload of %s is refused: %s (a contract change must update evals/recorded/ in the same pull request)", rp.CaseID, rp.Refusal)
		}
	}
	report := res.Markdown()
	again, err := evalbench.RunRecorded(evalbench.Options{Layout: repoLayout})
	if err != nil {
		t.Fatal(err)
	}
	if again.Markdown() != report {
		t.Error("two runs over the same files rendered different reports")
	}
	for _, want := range []string{"**Quality not measured.**", "not measured (0 defects)", "not measured (0 findings)", "not measured (0 clean cases)"} {
		if !strings.Contains(report, want) {
			t.Errorf("report lacks %q", want)
		}
	}
	if strings.Contains(strings.ToLower(report), "no regression") {
		t.Error(`report says "no regression"`)
	}
}

const defaultTarget = `{"model":"m","effort":"high","runtime":{"name":"opencode","version":"1"},"extensionLockfile":null,"policyVersion":""}`

// benchRoot builds a bench under a temporary root: the committed schema,
// the given cases, prompt hashes, a target, extra files, and a recorded
// set built by makeSet from the cases as decoded.
func benchRoot(t *testing.T, cases map[string]string, prompts map[string]string, target string, extra map[string]string, makeSet func(map[string]evalbench.Case) evalbench.RecordedSet) evalbench.Layout {
	t.Helper()
	l := evalbench.Layout{Root: t.TempDir()}
	schema, err := os.ReadFile(repoLayout.CaseSchema())
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"evals/case.schema.json": string(schema), "evals/target.json": target}
	decoded := map[string]evalbench.Case{}
	for id, c := range cases {
		files["evals/cases/"+id+".json"] = c
		decoded[id] = mustCase(t, c)
	}
	ph, err := json.Marshal(evalbench.PromptHashes{Prompts: prompts, Combined: evalbench.CombinePromptHashes(prompts)})
	if err != nil {
		t.Fatal(err)
	}
	files["evals/prompt-hashes.json"] = string(ph)
	for k, v := range extra {
		files[k] = v
	}
	writeFiles(t, l.Root, files)
	if err := evalbench.WriteRecordedSet(l.Recorded(), makeSet(decoded)); err != nil {
		t.Fatal(err)
	}
	return l
}

var benchPrompts = map[string]string{"instruction-light": evalbench.HashPrompt("v1")}

// matchingStamp is what CurrentStamp computes for benchPrompts and
// defaultTarget.
var matchingStamp = evalscore.Stamp{Prompts: evalbench.CombinePromptHashes(benchPrompts), Model: "m", Effort: "high", RuntimeName: "opencode", RuntimeVersion: "1", ExtensionLockfile: "none"}

func cleanCaseJSON() string {
	c := strings.NewReplacer(`"id": "a-case"`, `"id": "b-clean"`, `"kind": "review"`, `"kind": "clean"`).Replace(validCase)
	cut := strings.Index(c, `"defects": [`)
	return c[:cut] + `"defects": [], "provenance": "x"}`
}

// liveSet records one run per case, each with the given payload, under
// stamp, from the cases as they are.
func liveSet(stamp evalscore.Stamp, payloads map[string][]byte) func(map[string]evalbench.Case) evalbench.RecordedSet {
	return func(cases map[string]evalbench.Case) evalbench.RecordedSet {
		set := evalbench.RecordedSet{Source: evalbench.SourceLive, Stamp: stamp}
		for id, c := range cases {
			set.Runs = append(set.Runs, evalbench.RecordedRun{CaseID: id, CaseHash: evalbench.CaseHash(c), Head: c.Head, ReviewDepth: reviewtriage.DepthLight, Verdict: payloads[id]})
		}
		return set
	}
}

// TestRunRecorded_MeasuresOnlyUnderTheCurrentValues: a live set stamped
// with the current values, on the cases as they are, measures; a
// difference on any stamp field, a target that names no model or effort,
// a seed set, or a case edited since the run, reads "not measured".
func TestRunRecorded_MeasuresOnlyUnderTheCurrentValues(t *testing.T) {
	payloads := map[string][]byte{
		"a-case":  validPayload(trueFinding + `,{"severity":"low","filePath":"c.go","line":1,"description":"y","source":"primary"}`),
		"b-clean": validPayload(``),
	}
	cases := map[string]string{"a-case": validCase, "b-clean": cleanCaseJSON()}
	with := func(edit func(*evalscore.Stamp)) evalscore.Stamp {
		s := matchingStamp
		edit(&s)
		return s
	}
	editedCase := strings.Replace(validCase, `"base": "1111111111111111111111111111111111111111"`, `"base": "4444444444444444444444444444444444444444"`, 1)
	droppedDefect := strings.Replace(validCase, `"severity": "high"`, `"severity": "low"`, 1)
	tests := []struct {
		name         string
		stamp        evalscore.Stamp
		source       string
		target       string
		extra        map[string]string
		casesNow     map[string]string
		wantMeasured int
		wantDiffers  []string
		wantChanged  int
		wantReason   string
	}{
		{name: "everything matches: measured", stamp: matchingStamp, wantMeasured: 2},
		{name: "prompts differ", stamp: with(func(s *evalscore.Stamp) { s.Prompts = "sha256:old" }), wantDiffers: []string{"prompts"}},
		{name: "model differs", stamp: with(func(s *evalscore.Stamp) { s.Model = "other" }), wantDiffers: []string{"model"}},
		{name: "effort differs", stamp: with(func(s *evalscore.Stamp) { s.Effort = "low" }), wantDiffers: []string{"effort"}},
		{name: "runtime name differs", stamp: with(func(s *evalscore.Stamp) { s.RuntimeName = "pi" }), wantDiffers: []string{"runtimeName"}},
		{name: "runtime version differs", stamp: with(func(s *evalscore.Stamp) { s.RuntimeVersion = "2" }), wantDiffers: []string{"runtimeVersion"}},
		{name: "extension lockfile differs", stamp: matchingStamp, wantDiffers: []string{"extensionLockfile"},
			target: `{"model":"m","effort":"high","runtime":{"name":"opencode","version":"1"},"extensionLockfile":"ext/lock.json","policyVersion":""}`,
			extra:  map[string]string{"ext/lock.json": "v2"}},
		{name: "policy version differs", stamp: with(func(s *evalscore.Stamp) { s.PolicyVersion = "3" }), wantDiffers: []string{"policyVersion"}},
		{name: "the target names no model", stamp: matchingStamp, wantDiffers: []string{"model"},
			target: `{"model":null,"effort":"high","runtime":{"name":"opencode","version":"1"},"extensionLockfile":null,"policyVersion":""}`, wantReason: "does not name its model"},
		{name: "the target names no effort", stamp: matchingStamp, wantDiffers: []string{"effort"},
			target: `{"model":"m","effort":null,"runtime":{"name":"opencode","version":"1"},"extensionLockfile":null,"policyVersion":""}`, wantReason: "does not name its effort"},
		{name: "a seed set, even stamped with the current values", stamp: matchingStamp, source: evalbench.SourceSeed, wantReason: "seed"},
		{name: "a case's base edited since the run", stamp: matchingStamp, casesNow: map[string]string{"a-case": editedCase}, wantMeasured: 1, wantChanged: 1},
		{name: "a case's defect edited since the run", stamp: matchingStamp, casesNow: map[string]string{"a-case": droppedDefect}, wantMeasured: 1, wantChanged: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			target := tc.target
			if target == "" {
				target = defaultTarget
			}
			makeSet := liveSet(tc.stamp, payloads)
			if tc.source != "" {
				inner := makeSet
				makeSet = func(c map[string]evalbench.Case) evalbench.RecordedSet {
					s := inner(c)
					s.Source = tc.source
					return s
				}
			}
			l := benchRoot(t, cases, benchPrompts, target, tc.extra, makeSet)
			writeFiles(t, l.Root, prefixKeys("evals/cases/", ".json", tc.casesNow))
			res, err := evalbench.RunRecorded(evalbench.Options{Layout: l})
			if err != nil {
				t.Fatal(err)
			}
			s := res.Summary
			if s.Measured != tc.wantMeasured || s.CaseChanged != tc.wantChanged {
				t.Errorf("measured %d, case changed %d; want %d and %d (not measured because %v)", s.Measured, s.CaseChanged, tc.wantMeasured, tc.wantChanged, res.NotMeasured)
			}
			if !reflect.DeepEqual(res.StampDiffers, tc.wantDiffers) {
				t.Errorf("stamp differs on %v, want %v", res.StampDiffers, tc.wantDiffers)
			}
			if tc.wantReason != "" && !strings.Contains(strings.Join(res.NotMeasured, "; "), tc.wantReason) {
				t.Errorf("not measured because %v, want a reason containing %q", res.NotMeasured, tc.wantReason)
			}
			report := res.Markdown()
			measuresWhole := tc.wantMeasured+tc.wantChanged == 2
			if measuresWhole == strings.Contains(report, "**Quality not measured.**") {
				t.Errorf("report headline wrong for a set that measures=%v:\n%s", measuresWhole, report)
			}
			if tc.wantMeasured == 2 && (s.Recall != evalscore.Ratio{Num: 1, Den: 1} || s.Precision != evalscore.Ratio{Num: 1, Den: 2} || s.CleanPass != evalscore.Ratio{Num: 1, Den: 1} ||
				!strings.Contains(report, "1/1 defects (100.0%)") || !strings.Contains(report, "1/2 findings (50.0%)") || !strings.Contains(report, "1/1 clean cases (100.0%)")) {
				t.Errorf("measured run: recall %+v precision %+v clean %+v\n%s", s.Recall, s.Precision, s.CleanPass, report)
			}
		})
	}
}

func prefixKeys(prefix, suffix string, m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[prefix+k+suffix] = v
	}
	return out
}

// TestRunRecorded_APromptChangeReadsNotMeasuredAgainstABaseline: a
// baseline written from a measured run compares "not measured" once a
// prompt changed.
func TestRunRecorded_APromptChangeReadsNotMeasuredAgainstABaseline(t *testing.T) {
	cases := map[string]string{"a-case": validCase, "b-clean": cleanCaseJSON()}
	l := benchRoot(t, cases, benchPrompts, defaultTarget, nil, liveSet(matchingStamp, map[string][]byte{"a-case": validPayload(trueFinding), "b-clean": validPayload(``)}))
	res, err := evalbench.RunRecorded(evalbench.Options{Layout: l})
	if err != nil {
		t.Fatal(err)
	}
	baseline := filepath.Join(l.Baselines(), "b.json")
	writeFiles(t, l.Root, map[string]string{"evals/baselines/.keep": ""})
	if err := evalbench.WriteBaseline(baseline, res.SetStamp, res.Summary.PerCase); err != nil {
		t.Fatal(err)
	}
	changed := map[string]string{"instruction-light": evalbench.HashPrompt("v2")}
	ph, err := json.Marshal(evalbench.PromptHashes{Prompts: changed, Combined: evalbench.CombinePromptHashes(changed)})
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, l.Root, map[string]string{"evals/prompt-hashes.json": string(ph)})
	res, err = evalbench.RunRecorded(evalbench.Options{Layout: l, Baseline: baseline})
	if err != nil {
		t.Fatal(err)
	}
	if res.Summary.Measured != 0 || len(res.Comparisons) != 2 {
		t.Fatalf("after a prompt change: %+v, comparisons %+v", res.Summary, res.Comparisons)
	}
	for _, c := range res.Comparisons {
		if c.Measured || c.Reason != "not measured by the new result" {
			t.Errorf("comparison %+v, want not measured by the new result", c)
		}
	}
}

func TestRunRecorded_RefusesAnEmptyBench(t *testing.T) {
	l := benchRoot(t, map[string]string{}, benchPrompts, defaultTarget, nil, liveSet(matchingStamp, nil))
	if _, err := evalbench.RunRecorded(evalbench.Options{Layout: l}); err == nil || !strings.Contains(err.Error(), "holds no case") {
		t.Errorf("RunRecorded on an empty bench: %v, want a refusal", err)
	}
}

func TestBaseline_RoundTripAndRefusals(t *testing.T) {
	dir := t.TempDir()
	scores := []evalscore.CaseScore{
		{CaseID: "a", Outcome: evalscore.OutcomeAccepted, Defects: 2, Found: []string{"a1"}, Missed: []string{"a2"}, Findings: 3, MatchingFindings: 1},
		{CaseID: "b", Clean: true, Outcome: evalscore.OutcomeRefused},
	}
	p := filepath.Join(dir, "b.json")
	if err := evalbench.WriteBaseline(p, currentValues.Stamp, scores); err != nil {
		t.Fatal(err)
	}
	b, err := evalbench.LoadBaseline(p)
	if err != nil {
		t.Fatal(err)
	}
	want := []evalscore.CaseScore{scores[0], {CaseID: "b", Clean: true, Outcome: evalscore.OutcomeRefused, Found: []string{}, Missed: []string{}}}
	if b.Stamp != currentValues.Stamp || !reflect.DeepEqual(b.Cases, want) {
		t.Errorf("round trip: %+v, want %+v", b, want)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct{ name, content, wantErr string }{
		{"unknown outcome", strings.Replace(string(raw), `"accepted"`, `"great"`, 1), "unknown outcome"},
		{"trailing data", string(raw) + "{}", "trailing data"},
		{"repeated case", strings.Replace(string(raw), `"caseId": "b"`, `"caseId": "a"`, 1), "repeated case id"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			q := filepath.Join(dir, "bad.json")
			writeFiles(t, dir, map[string]string{"bad.json": tc.content})
			if _, err := evalbench.LoadBaseline(q); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("LoadBaseline error = %v, want one containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestLoadPromptHashes_RefusesAnInconsistentFile(t *testing.T) {
	dir := t.TempDir()
	tests := []struct {
		name, content, wantErr string
	}{
		{"combined does not match", `{"prompts":{"a":"sha256:1"},"combined":"sha256:2"}`, "combine to"},
		{"no prompt", `{"prompts":{},"combined":"x"}`, "names no prompt"},
		{"unknown field", `{"prompts":{"a":"b"},"combined":"x","extra":1}`, "unknown field"},
		{"trailing data", `{"prompts":{"a":"b"},"combined":"x"} []`, "trailing data"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, "h.json")
			if err := os.WriteFile(p, []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := evalbench.LoadPromptHashes(p); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %v, want one containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestLoadTarget(t *testing.T) {
	tests := []struct {
		name, content, wantErr string
		wantUnnamed            []string
	}{
		{name: "named", content: defaultTarget},
		{name: "model and effort unnamed", content: `{"model":null,"effort":null,"runtime":{"name":"opencode","version":"1"},"extensionLockfile":null,"policyVersion":""}`, wantUnnamed: []string{"model", "effort"}},
		{name: "empty model", content: `{"model":"","effort":"e","runtime":{"name":"opencode","version":"1"},"extensionLockfile":null,"policyVersion":""}`, wantErr: "model is empty"},
		{name: "empty effort", content: `{"model":"m","effort":"","runtime":{"name":"opencode","version":"1"},"extensionLockfile":null,"policyVersion":""}`, wantErr: "effort is empty"},
		{name: "empty lockfile path", content: `{"model":"m","effort":"e","runtime":{"name":"opencode","version":"1"},"extensionLockfile":"","policyVersion":""}`, wantErr: "extensionLockfile is empty"},
		{name: "no runtime name", content: `{"model":"m","effort":"e","runtime":{"name":"","version":"1"},"extensionLockfile":null,"policyVersion":""}`, wantErr: "runtime's name"},
		{name: "no runtime version", content: `{"model":"m","effort":"e","runtime":{"name":"opencode"},"extensionLockfile":null,"policyVersion":""}`, wantErr: "runtime's name"},
		{name: "unknown field", content: `{"model":"m","effort":"e","runtime":{"name":"opencode","version":"1"},"extensionLockfile":null,"policyVersion":"","extra":1}`, wantErr: "unknown field"},
		{name: "trailing data", content: defaultTarget + ` 1`, wantErr: "trailing data"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			l := evalbench.Layout{Root: t.TempDir()}
			prompts := map[string]string{"a": "sha256:1"}
			ph, _ := json.Marshal(evalbench.PromptHashes{Prompts: prompts, Combined: evalbench.CombinePromptHashes(prompts)})
			writeFiles(t, l.Root, map[string]string{"evals/target.json": tc.content, "evals/prompt-hashes.json": string(ph)})
			cur, err := evalbench.CurrentStamp(l)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("CurrentStamp error = %v, want one containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(cur.Unnamed, tc.wantUnnamed) {
				t.Errorf("unnamed = %v, want %v", cur.Unnamed, tc.wantUnnamed)
			}
		})
	}
}

func TestCurrentStamp_HashesTheTargetsExtensionLockfile(t *testing.T) {
	l := evalbench.Layout{Root: t.TempDir()}
	prompts := map[string]string{"a": "sha256:1"}
	ph, _ := json.Marshal(evalbench.PromptHashes{Prompts: prompts, Combined: evalbench.CombinePromptHashes(prompts)})
	writeFiles(t, l.Root, map[string]string{
		"evals/prompt-hashes.json": string(ph),
		"lock.json":                "v1",
		"evals/target.json":        `{"model":"m","effort":"e","runtime":{"name":"pi","version":"1"},"extensionLockfile":"lock.json","policyVersion":"4"}`,
	})
	got, err := evalbench.CurrentStamp(l)
	if err != nil {
		t.Fatal(err)
	}
	want := evalbench.CurrentValues{Stamp: evalscore.Stamp{Prompts: evalbench.CombinePromptHashes(prompts), Model: "m", Effort: "e", RuntimeName: "pi", RuntimeVersion: "1",
		ExtensionLockfile: evalbench.HashPrompt("v1"), PolicyVersion: "4"}, ExtensionLockfile: "lock.json"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("CurrentStamp = %+v, want %+v", got, want)
	}
}
