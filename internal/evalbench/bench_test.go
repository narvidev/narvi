package evalbench_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/adapters/inbound/verdictwire"
	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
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
  "triage": {"additions": 12, "deletions": 2, "changedPaths": ["a/b.go"], "fileLines": [{"path": "a/b.go", "oldPath": "", "added": 12, "deleted": 2}]},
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
		{name: "absolute path", file: "a-case.json", content: strings.Replace(validCase, `{"path": "a/b.go", "startLine"`, `{"path": "/a/b.go", "startLine"`, 1), wantErr: "case.schema.json"},
		{name: "an unfixed defect", file: "a-case.json", content: strings.Replace(validCase, `"fixedBy": "3333333333333333333333333333333333333333"`, `"fixedBy": null`, 1)},
		{name: "a fixing commit that is not a commit id", file: "a-case.json", content: strings.Replace(validCase, `"fixedBy": "3333333333333333333333333333333333333333"`, `"fixedBy": "main"`, 1), wantErr: "case.schema.json"},
		{name: "missing triage", file: "a-case.json", content: strings.Replace(validCase, `"triage":`, `"x":`, 1), wantErr: "case.schema.json"},
		{name: "negative additions", file: "a-case.json", content: strings.Replace(validCase, `"additions": 12`, `"additions": -1`, 1), wantErr: "case.schema.json"},
		{name: "no changed path", file: "a-case.json", content: strings.Replace(validCase, `"additions": 12, "deletions": 2, "changedPaths": ["a/b.go"], "fileLines": [{"path": "a/b.go", "oldPath": "", "added": 12, "deleted": 2}]`, `"additions": 0, "deletions": 0, "changedPaths": [], "fileLines": []`, 1), wantErr: "case.schema.json"},
		{name: "lines for a file not among the changed paths", file: "a-case.json", content: strings.Replace(validCase, `{"path": "a/b.go", "oldPath": ""`, `{"path": "a/c.go", "oldPath": ""`, 1), wantErr: "not among its changed paths"},
		{name: "additions that are not the files' sum", file: "a-case.json", content: strings.Replace(validCase, `"additions": 12`, `"additions": 13`, 1), wantErr: "sum to"},
		{name: "deletions that are not the files' sum", file: "a-case.json", content: strings.Replace(validCase, `"deletions": 2`, `"deletions": 0`, 1), wantErr: "sum to"},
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

const trueFinding = `{"severity":"high","filePath":"a/b.go","line":5,"description":"x","source":"primary","defectClass":"error_path","repairScope":"local"}`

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
	Prompts: "p", LightModel: "small", LightEffort: "default", DeepModel: "large", DeepEffort: "high",
	CounterReviewerModel: "other", RuntimeName: "r", RuntimeVersion: "1", ExtensionLockfile: "none",
}}

// runAt records a run of c at depth under stamp: the model, effort and
// counter-reviewer model are the stamp's for that depth.
func runAt(c evalbench.Case, stamp evalscore.Stamp, depth reviewtriage.ReviewDepth, verdict []byte) evalbench.RecordedRun {
	model, effort, counter, _ := stamp.ForDepth(string(depth))
	return evalbench.RecordedRun{CaseID: c.ID, CaseHash: evalbench.CaseHash(c), Head: c.Head, ReviewDepth: depth,
		Model: model, Effort: effort, CounterReviewerModel: counter, Verdict: verdict}
}

// TestRecordedSet_WhatARunnerProducesReplays is the seam live mode plugs
// into: a Runner's set, written and read back, replays as it was produced.
func TestRecordedSet_WhatARunnerProducesReplays(t *testing.T) {
	c := mustCase(t, validCase)
	other := c
	other.ID = "z-case"
	lightRun := runAt(c, currentValues.Stamp, reviewtriage.DepthLight, validPayload(trueFinding))
	lightRun.Passes = []evalbench.PassOutput{{Name: "fact-check", Output: "killed none"}}
	produced, err := fakeRunner{set: evalbench.RecordedSet{
		Source: evalbench.SourceLive,
		Stamp:  currentValues.Stamp,
		Runs:   []evalbench.RecordedRun{runAt(other, currentValues.Stamp, reviewtriage.DepthDeep, nil), lightRun},
		Live:   liveBlock(),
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
	good := runAt(c, currentValues.Stamp, reviewtriage.DepthLight, nil)
	noHash := good
	noHash.CaseHash = ""
	wrongModel := good
	wrongModel.Model = "large"
	tests := []struct {
		name string
		set  evalbench.RecordedSet
	}{
		{"no source", evalbench.RecordedSet{Stamp: currentValues.Stamp, Runs: []evalbench.RecordedRun{good}}},
		{"stamp missing a field", evalbench.RecordedSet{Source: evalbench.SourceLive, Runs: []evalbench.RecordedRun{good}, Live: liveBlock()}},
		{"run without case hash", evalbench.RecordedSet{Source: evalbench.SourceLive, Stamp: currentValues.Stamp, Runs: []evalbench.RecordedRun{noHash}, Live: liveBlock()}},
		{"run whose model is not the stamp's for its depth", evalbench.RecordedSet{Source: evalbench.SourceLive, Stamp: currentValues.Stamp, Runs: []evalbench.RecordedRun{wrongModel}, Live: liveBlock()}},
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
	const stamp = `{"prompts":"p","lightModel":"small","lightEffort":"default","deepModel":"large","deepEffort":"high","counterReviewerModel":"other","runtimeName":"r","runtimeVersion":"1","extensionLockfile":"none","policyVersion":""}`
	hash := "sha256:" + strings.Repeat("a", 64)
	head := strings.Repeat("2", 40)
	const light = `"reviewDepth":"light","model":"small","effort":"default","counterReviewerModel":""`
	const deep = `"reviewDepth":"deep","model":"large","effort":"high","counterReviewerModel":"other"`
	run := func(fields string) string {
		return `{"caseId":"a","caseHash":"` + hash + `","head":"` + head + `",` + light + fields + `}`
	}
	set := func(source, runs string) string {
		live := ""
		if source == "live" {
			live = `,"live":` + liveBlockJSON
		}
		return `{"source":"` + source + `","stamp":` + stamp + `,"runs":[` + runs + `]` + live + `}`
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
		{name: "valid, a deep run", set: set("live", `{"caseId":"a","caseHash":"`+hash+`","head":"`+head+`",`+deep+`}`), files: passes},
		{name: "unknown source", set: set("guess", run(`,"verdictPosted":false`)), files: passes, wantErr: "source"},
		{name: "stamp missing a field", set: `{"source":"live","stamp":{"prompts":"p"},"runs":[]}`, wantErr: "stamp lacks"},
		{name: "unknown field", set: `{"source":"live","stamp":` + stamp + `,"runs":[],"extra":1}`, wantErr: "unknown field"},
		{name: "a field the format no longer has", set: set("live", run(`,"verdictPosted":false,"sourceInstructed":true`)), files: passes, wantErr: "unknown field"},
		{name: "trailing data", set: set("live", "") + ` {}`, wantErr: "trailing data"},
		{name: "run without case id", set: set("live", `{"caseHash":"`+hash+`","head":"`+head+`",`+light+`}`), wantErr: "without a case id"},
		{name: "malformed case hash", set: set("live", `{"caseId":"a","caseHash":"x","head":"`+head+`",`+light+`}`), wantErr: "case hash"},
		{name: "malformed head", set: set("live", `{"caseId":"a","caseHash":"`+hash+`","head":"main",`+light+`}`), wantErr: "head"},
		{name: "two runs of one case", set: set("live", run(``)+","+run(``)), files: passes, wantErr: "two recorded runs"},
		{name: "unknown depth", set: set("live", `{"caseId":"a","caseHash":"`+hash+`","head":"`+head+`","reviewDepth":"medium"}`), wantErr: "review depth"},
		{name: "a light run at the deep model", set: set("live", `{"caseId":"a","caseHash":"`+hash+`","head":"`+head+`","reviewDepth":"light","model":"large","effort":"default","counterReviewerModel":""}`), files: passes, wantErr: "stamp for that depth"},
		{name: "a deep run at another effort", set: set("live", `{"caseId":"a","caseHash":"`+hash+`","head":"`+head+`","reviewDepth":"deep","model":"large","effort":"low","counterReviewerModel":"other"}`), files: passes, wantErr: "stamp for that depth"},
		{name: "a light run naming a counter-reviewer", set: set("live", `{"caseId":"a","caseHash":"`+hash+`","head":"`+head+`","reviewDepth":"light","model":"small","effort":"default","counterReviewerModel":"other"}`), files: passes, wantErr: "stamp for that depth"},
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
// a case that changed since, or at a depth the current triage no longer
// gives the case, reads "not measured".
func TestReplay(t *testing.T) {
	c := mustCase(t, validCase)
	if c.ExpectedDepth() != reviewtriage.DepthLight {
		t.Fatalf("validCase's triage gives %s, want light", c.ExpectedDepth())
	}
	edited := c
	edited.Base = strings.Repeat("9", 40)
	line, four := 5, 4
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
		{name: "a medium finding without a class refused: the current prompt asks for one", verdict: validPayload(`{"severity":"medium","filePath":"a/b.go","line":4,"description":"x","source":"primary","repairScope":"local"}`),
			wantPayload: evalbench.PayloadRefused, wantOutcome: evalscore.OutcomeRefused, wantRefusal: "defectClass"},
		{name: "a low finding without a class or a scope accepted", verdict: validPayload(`{"severity":"low","filePath":"a/b.go","line":4,"description":"x","source":"primary"}`),
			wantPayload: evalbench.PayloadAccepted, wantOutcome: evalscore.OutcomeAccepted, wantFinds: []evalscore.Finding{{Path: "a/b.go", Line: &four}}},
		{name: "no verdict", wantPayload: evalbench.PayloadNone, wantOutcome: evalscore.OutcomeNoVerdict},
		{name: "the case's base changed since the run", verdict: validPayload(trueFinding), caseNow: edited,
			wantPayload: evalbench.PayloadAccepted, wantOutcome: evalscore.OutcomeCaseChanged},
		{name: "the run names another head", verdict: validPayload(trueFinding), head: strings.Repeat("8", 40),
			wantPayload: evalbench.PayloadAccepted, wantOutcome: evalscore.OutcomeCaseChanged},
		{name: "a deep run of a case triage now routes light: not measured", verdict: validPayload(``), depth: reviewtriage.DepthDeep,
			wantPayload: evalbench.PayloadRefused, wantOutcome: evalscore.OutcomeDepthChanged, wantRefusal: "deep-path"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			depth := tc.depth
			if depth == "" {
				depth = reviewtriage.DepthLight
			}
			caseNow := tc.caseNow
			if caseNow.ID == "" {
				caseNow = c
			}
			run := runAt(c, currentValues.Stamp, depth, tc.verdict)
			if tc.head != "" {
				run.Head = tc.head
			}
			set := evalbench.RecordedSet{Source: evalbench.SourceLive, Stamp: currentValues.Stamp, Runs: []evalbench.RecordedRun{run}}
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

// TestExpectedDepth pins that a case's depth is the current triage's
// decision over its recorded signals: a sensitive path, or a diff over the
// light path's size, goes deep.
func TestExpectedDepth(t *testing.T) {
	small := mustCase(t, validCase)
	sensitive := small
	sensitive.Triage.ChangedPaths = []string{"migrations/000001_init.up.sql"}
	big := small
	big.Triage.FileLines = []evalbench.FileLines{{Path: "a/b.go", Added: 5000}}
	big.Triage.Additions = 5000
	for _, tc := range []struct {
		name string
		c    evalbench.Case
		want reviewtriage.ReviewDepth
	}{
		{"small diff", small, reviewtriage.DepthLight},
		{"a sensitive path", sensitive, reviewtriage.DepthDeep},
		{"a large diff", big, reviewtriage.DepthDeep},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.c.ExpectedDepth(); got != tc.want {
				t.Errorf("ExpectedDepth = %s, want %s", got, tc.want)
			}
		})
	}
}

// TestReplayFacts pins where replay takes the server's facts: the run's
// depth, whether the current instruction asks for finding sources, and the
// severity-rubric version it carries, read the way the endpoint reads the
// stored prompt.
func TestReplayFacts(t *testing.T) {
	for _, depth := range []reviewtriage.ReviewDepth{reviewtriage.DepthLight, reviewtriage.DepthDeep} {
		facts := evalbench.ReplayFacts(depth)
		prompt := review.RenderTurnPrompt("", review.PreFetchedContext{DeepPath: depth == reviewtriage.DepthDeep})
		want := review.PromptInstructsFindingSource(prompt)
		if facts.ReviewDepth != depth || facts.SourceInstructed != want || !want {
			t.Errorf("ReplayFacts(%s) = %+v, want depth %s and SourceInstructed %v (the current prompt asks for sources)", depth, facts, depth, want)
		}
		if wantRubric := review.PromptSeverityRubricVersion(prompt); facts.SeverityRubric != wantRubric || wantRubric != review.SeverityRubricVersion {
			t.Errorf("ReplayFacts(%s).SeverityRubric = %d, want %d (the current prompt carries the rubric)", depth, facts.SeverityRubric, review.SeverityRubricVersion)
		}
	}
}

// TestRunRecorded_CommittedSet runs the committed bench as CI does, on
// whichever set evals/recorded/ holds (checkCommittedSet): the seed until
// the first live run's set is imported, then that set.
func TestRunRecorded_CommittedSet(t *testing.T) {
	checkCommittedSet(t, repoLayout)
}

// checkCommittedSet holds the recorded set at l to what the required
// checks job requires of the one committed in evals/recorded/. It depends
// on no count of cases. Of either source: the set loads (keys matched
// exactly), the report reproduces byte for byte and never says "no
// regression".
//
// A seed is hand-written: every case has a seed run bound to its current
// version and depth, every seed payload still parses, and nothing reads
// as measured. So a contract change (a new wire field, a new case, a new
// rule in the parsing path) must update the seed in the same pull request.
//
// A live set is what reviewers posted: it measures exactly when its stamp
// equals the current values and the target names every field, and the
// report says which. A refused payload, no verdict, a case changed or
// added since the run, or a stamp a later change moved, each reads as the
// replay reads it, never as a failure here, since only a new live run
// could change it. Where a live set came from is the eval-recorded job's
// provenance check (narvi-eval live verify), which reads the set as this
// test does.
func checkCommittedSet(t *testing.T, l evalbench.Layout) {
	t.Helper()
	res, err := evalbench.RunRecorded(evalbench.Options{Layout: l})
	if err != nil {
		t.Fatal(err)
	}
	set, err := evalbench.LoadRecordedSet(l.Recorded())
	if err != nil {
		t.Fatal(err)
	}
	report := res.Markdown()
	again, err := evalbench.RunRecorded(evalbench.Options{Layout: l})
	if err != nil {
		t.Fatal(err)
	}
	if again.Markdown() != report {
		t.Error("two runs over the same files rendered different reports")
	}
	if strings.Contains(strings.ToLower(report), "no regression") {
		t.Error(`report says "no regression"`)
	}
	s := res.Summary
	switch set.Source {
	case evalbench.SourceSeed:
		if s.Cases == 0 || s.Measured != 0 || s.Recall.Defined() || s.Precision.Defined() || s.CleanPass.Defined() || len(res.NotMeasured) == 0 {
			t.Errorf("seed summary = %+v, not measured because %v; want nothing measured and no rate", s, res.NotMeasured)
		}
		runs := make(map[string]evalbench.RecordedRun, len(set.Runs))
		for _, r := range set.Runs {
			runs[r.CaseID] = r
		}
		for _, c := range res.Cases {
			r, ok := runs[c.ID]
			switch {
			case !ok:
				t.Errorf("case %s has no seed run (update evals/recorded/ with it)", c.ID)
			case r.CaseHash != evalbench.CaseHash(c) || r.Head != c.Head:
				t.Errorf("the seed run of %s is bound to another version of the case (update evals/recorded/)", c.ID)
			case r.ReviewDepth != c.ExpectedDepth():
				t.Errorf("the seed run of %s ran %s, the current triage gives %s (update evals/recorded/)", c.ID, r.ReviewDepth, c.ExpectedDepth())
			}
		}
		for _, rp := range res.Replays {
			if rp.Payload == evalbench.PayloadRefused {
				t.Errorf("the seed payload of %s is refused: %s (a contract change must update evals/recorded/ in the same pull request)", rp.CaseID, rp.Refusal)
			}
		}
		for _, want := range []string{"**Quality not measured.**", "not measured (0 defects)", "not measured (0 findings)", "not measured (0 clean cases)"} {
			if !strings.Contains(report, want) {
				t.Errorf("report lacks %q", want)
			}
		}
	case evalbench.SourceLive:
		current, err := evalbench.CurrentStamp(l)
		if err != nil {
			t.Fatal(err)
		}
		reasons := evalbench.NotMeasuredReasons(set, current)
		if !reflect.DeepEqual(res.NotMeasured, reasons) {
			t.Errorf("the replay reads the live set not measured because %v, its stamp says %v", res.NotMeasured, reasons)
		}
		if len(reasons) == 0 {
			if s.Measured == 0 || !strings.Contains(report, "its stamp matches the current values") {
				t.Errorf("a live set under the current stamp measures nothing (%+v), or its report does not say it measures", s)
			}
		} else if s.Measured != 0 || !strings.Contains(report, "**Quality not measured.**") {
			t.Errorf("a live set under another stamp measures %d cases, or its report does not say it measures nothing", s.Measured)
		}
	default:
		t.Errorf("the committed set's source is %q", set.Source)
	}
}

// TestCommittedSet_TheImportProcedure follows evals/README.md's procedure
// on a copy of this repository's bench (its cases, prompt hashes and
// target): a live run of every case writes its set (a stand-in executor
// posting each case's seed payload, no key, no network), the set is
// imported as make eval-live-import imports it, and the baseline is
// written from it. The result passes what the required checks job holds
// the committed set to, measured; and still passes, reading not measured,
// once a later change moves a prompt's hash.
func TestCommittedSet_TheImportProcedure(t *testing.T) {
	root := t.TempDir()
	l := evalbench.Layout{Root: root}
	copyFile := func(from, to string) {
		t.Helper()
		raw, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(to, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	copyFile(repoLayout.CaseSchema(), l.CaseSchema())
	copyFile(repoLayout.PromptHashes(), l.PromptHashes())
	copyFile(repoLayout.Target(), l.Target())
	copyFile(repoLayout.DefaultBaseline(), l.DefaultBaseline())
	paths, err := filepath.Glob(filepath.Join(repoLayout.Cases(), "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no committed case (%v)", err)
	}
	for _, p := range paths {
		copyFile(p, filepath.Join(l.Cases(), filepath.Base(p)))
	}
	seed, err := evalbench.LoadRecordedSet(repoLayout.Recorded())
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]fakeCase{}
	for _, r := range seed.Runs {
		cases[r.CaseID] = fakeCase{steps: []step{priced(0.01)}, verdict: r.Verdict, passes: r.Passes}
	}
	cur, err := evalbench.CurrentStamp(l)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out")
	opts := evalbench.LiveOptions{
		Layout: l, CeilingUSD: "25", Out: out, Executors: []evalbench.Executor{&fakeExecutor{runtime: cur.Stamp.RuntimeName, cases: cases}},
		Run:         &evalbench.LiveRunID{ID: 4242, Attempt: 1, HeadSHA: liveHead},
		RunDeadline: time.Minute, CaseDeadline: time.Minute,
	}
	if _, err := evalbench.RunLive(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	run := evalbench.WorkflowRun{ID: 4242, Path: evalbench.LiveWorkflowPath, Event: "workflow_dispatch", Status: "completed",
		HeadSHA: liveHead, Repository: "owner/repo", HeadRepository: "owner/repo"}
	if _, err := evalbench.ImportLiveSet(l, out, 4242, run, "owner/repo"); err != nil {
		t.Fatal(err)
	}
	res, err := evalbench.RunRecorded(evalbench.Options{Layout: l})
	if err != nil {
		t.Fatal(err)
	}
	if res.Summary.Measured != len(paths) {
		t.Fatalf("the imported set measures %d of %d cases", res.Summary.Measured, len(paths))
	}
	if err := evalbench.WriteBaseline(l.DefaultBaseline(), res.SetStamp, res.Summary.PerCase); err != nil {
		t.Fatal(err)
	}
	checkCommittedSet(t, l)
	if err := evalbench.VerifyLiveSet(out, l.Recorded(), run, "owner/repo"); err != nil {
		t.Errorf("the committed set fails the provenance check: %v", err)
	}

	// A later pull request changes a prompt: the set reads not measured,
	// and the required test still passes.
	ph, err := evalbench.LoadPromptHashes(l.PromptHashes())
	if err != nil {
		t.Fatal(err)
	}
	for name := range ph.Prompts {
		ph.Prompts[name] = evalbench.HashPrompt("a prompt a later pull request changed")
		break
	}
	ph.Combined = evalbench.CombinePromptHashes(ph.Prompts)
	raw, err := json.Marshal(ph)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.PromptHashes(), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	moved, err := evalbench.RunRecorded(evalbench.Options{Layout: l})
	if err != nil {
		t.Fatal(err)
	}
	if moved.Summary.Measured != 0 {
		t.Fatalf("under a moved prompt hash the set measures %d cases", moved.Summary.Measured)
	}
	checkCommittedSet(t, l)
}

// target renders a target.json, edit changing the default one: every
// field named, no extension, no routing.
func target(t *testing.T, edit func(map[string]any)) string {
	t.Helper()
	doc := map[string]any{
		"light":             map[string]any{"model": "small", "effort": "default"},
		"deep":              map[string]any{"model": "large", "effort": "high", "counterReviewerModel": "other"},
		"runtime":           map[string]any{"name": "opencode", "version": "1"},
		"extensionLockfile": nil,
		"policyVersion":     "",
	}
	if edit != nil {
		edit(doc)
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// benchRoot builds a bench under a temporary root: the committed schema,
// the given cases, prompt hashes, a target, extra files, and a recorded
// set built by makeSet from the cases as decoded.
func benchRoot(t *testing.T, cases map[string]string, prompts map[string]string, targetJSON string, extra map[string]string, makeSet func(map[string]evalbench.Case) evalbench.RecordedSet) evalbench.Layout {
	t.Helper()
	l := evalbench.Layout{Root: t.TempDir()}
	schema, err := os.ReadFile(repoLayout.CaseSchema())
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"evals/case.schema.json": string(schema), "evals/target.json": targetJSON}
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

// matchingStamp is what CurrentStamp computes for benchPrompts and the
// default target.
var matchingStamp = evalscore.Stamp{
	Prompts: evalbench.CombinePromptHashes(benchPrompts), LightModel: "small", LightEffort: "default", DeepModel: "large", DeepEffort: "high",
	CounterReviewerModel: "other", RuntimeName: "opencode", RuntimeVersion: "1", ExtensionLockfile: "none",
}

func cleanCaseJSON() string {
	c := strings.NewReplacer(`"id": "a-case"`, `"id": "b-clean"`, `"kind": "review"`, `"kind": "clean"`).Replace(validCase)
	cut := strings.Index(c, `"defects": [`)
	return c[:cut] + `"defects": [], "provenance": "x"}`
}

// liveSet records one run per case, at the depth given (light when not
// listed), each with the given payload, under stamp, from the cases as
// they are.
func liveSet(stamp evalscore.Stamp, payloads map[string][]byte, depths map[string]reviewtriage.ReviewDepth) func(map[string]evalbench.Case) evalbench.RecordedSet {
	return func(cases map[string]evalbench.Case) evalbench.RecordedSet {
		set := evalbench.RecordedSet{Source: evalbench.SourceLive, Stamp: stamp, Live: liveBlock()}
		for id, c := range cases {
			depth, ok := depths[id]
			if !ok {
				depth = reviewtriage.DepthLight
			}
			set.Runs = append(set.Runs, runAt(c, stamp, depth, payloads[id]))
		}
		return set
	}
}

// TestRunRecorded_MeasuresOnlyUnderTheCurrentValues: a live set stamped
// with the current values, on the cases as they are, at the depth the
// current triage gives them, measures; a difference on any stamp field, a
// target that leaves any model or effort unnamed, a seed set, a case
// edited since the run, or a run at another depth, reads "not measured".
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
	unname := func(depth, field string) string {
		return target(t, func(d map[string]any) { d[depth].(map[string]any)[field] = nil })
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
		depths       map[string]reviewtriage.ReviewDepth
		wantMeasured int
		wantDiffers  []string
		wantChanged  int
		wantDepth    int
		wantReason   string
	}{
		{name: "everything matches: measured", stamp: matchingStamp, wantMeasured: 2},
		{name: "prompts differ", stamp: with(func(s *evalscore.Stamp) { s.Prompts = "sha256:old" }), wantDiffers: []string{"prompts"}},
		{name: "light model differs", stamp: with(func(s *evalscore.Stamp) { s.LightModel = "x" }), wantDiffers: []string{"lightModel"}},
		{name: "light effort differs", stamp: with(func(s *evalscore.Stamp) { s.LightEffort = "x" }), wantDiffers: []string{"lightEffort"}},
		{name: "deep model differs", stamp: with(func(s *evalscore.Stamp) { s.DeepModel = "x" }), wantDiffers: []string{"deepModel"}},
		{name: "deep effort differs", stamp: with(func(s *evalscore.Stamp) { s.DeepEffort = "x" }), wantDiffers: []string{"deepEffort"}},
		{name: "counter-reviewer model differs", stamp: with(func(s *evalscore.Stamp) { s.CounterReviewerModel = "x" }), wantDiffers: []string{"counterReviewerModel"}},
		{name: "runtime name differs", stamp: with(func(s *evalscore.Stamp) { s.RuntimeName = "pi" }), wantDiffers: []string{"runtimeName"}},
		{name: "runtime version differs", stamp: with(func(s *evalscore.Stamp) { s.RuntimeVersion = "2" }), wantDiffers: []string{"runtimeVersion"}},
		{name: "extension lockfile differs", stamp: matchingStamp, wantDiffers: []string{"extensionLockfile"},
			target: target(t, func(d map[string]any) { d["extensionLockfile"] = "ext/lock.json" }),
			extra:  map[string]string{"ext/lock.json": "v2"}},
		{name: "policy version differs", stamp: with(func(s *evalscore.Stamp) { s.PolicyVersion = "3" }), wantDiffers: []string{"policyVersion"}},
		{name: "the target names no light model", stamp: matchingStamp, target: unname("light", "model"), wantDiffers: []string{"lightModel"}, wantReason: "does not name its light.model"},
		{name: "the target names no light effort", stamp: matchingStamp, target: unname("light", "effort"), wantDiffers: []string{"lightEffort"}, wantReason: "does not name its light.effort"},
		{name: "the target names no deep model", stamp: matchingStamp, target: unname("deep", "model"), wantDiffers: []string{"deepModel"}, wantReason: "does not name its deep.model"},
		{name: "the target names no deep effort", stamp: matchingStamp, target: unname("deep", "effort"), wantDiffers: []string{"deepEffort"}, wantReason: "does not name its deep.effort"},
		{name: "the target names no counter-reviewer", stamp: matchingStamp, target: unname("deep", "counterReviewerModel"), wantDiffers: []string{"counterReviewerModel"}, wantReason: "does not name its deep.counterReviewerModel"},
		{name: "a seed set, even stamped with the current values", stamp: matchingStamp, source: evalbench.SourceSeed, wantReason: "seed"},
		{name: "no counter-reviewer pinned is a name, and measures", stamp: with(func(s *evalscore.Stamp) { s.CounterReviewerModel = evalbench.NoCounterReviewer }),
			target: target(t, func(d map[string]any) {
				d["deep"].(map[string]any)["counterReviewerModel"] = evalbench.NoCounterReviewer
			}), wantMeasured: 2},
		{name: "a case's base edited since the run", stamp: matchingStamp, casesNow: map[string]string{"a-case": editedCase}, wantMeasured: 1, wantChanged: 1},
		{name: "a case's defect edited since the run", stamp: matchingStamp, casesNow: map[string]string{"a-case": droppedDefect}, wantMeasured: 1, wantChanged: 1},
		{name: "a run at a depth the current triage does not give its case", stamp: matchingStamp, depths: map[string]reviewtriage.ReviewDepth{"b-clean": reviewtriage.DepthDeep}, wantMeasured: 1, wantDepth: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			targetJSON := tc.target
			if targetJSON == "" {
				targetJSON = target(t, nil)
			}
			makeSet := liveSet(tc.stamp, payloads, tc.depths)
			if tc.source != "" {
				inner := makeSet
				makeSet = func(c map[string]evalbench.Case) evalbench.RecordedSet {
					s := inner(c)
					s.Source = tc.source
					if tc.source == evalbench.SourceSeed {
						s.Live = nil
					}
					return s
				}
			}
			l := benchRoot(t, cases, benchPrompts, targetJSON, tc.extra, makeSet)
			writeFiles(t, l.Root, prefixKeys("evals/cases/", ".json", tc.casesNow))
			res, err := evalbench.RunRecorded(evalbench.Options{Layout: l})
			if err != nil {
				t.Fatal(err)
			}
			s := res.Summary
			if s.Measured != tc.wantMeasured || s.CaseChanged != tc.wantChanged || s.DepthChanged != tc.wantDepth {
				t.Errorf("measured %d, case changed %d, depth changed %d; want %d, %d, %d (not measured because %v)",
					s.Measured, s.CaseChanged, s.DepthChanged, tc.wantMeasured, tc.wantChanged, tc.wantDepth, res.NotMeasured)
			}
			if !reflect.DeepEqual(res.StampDiffers, tc.wantDiffers) {
				t.Errorf("stamp differs on %v, want %v", res.StampDiffers, tc.wantDiffers)
			}
			if tc.wantReason != "" && !strings.Contains(strings.Join(res.NotMeasured, "; "), tc.wantReason) {
				t.Errorf("not measured because %v, want a reason containing %q", res.NotMeasured, tc.wantReason)
			}
			report := res.Markdown()
			measuresWhole := tc.wantMeasured+tc.wantChanged+tc.wantDepth == 2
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

// TestRunRecorded_Baseline: a baseline written from a measured run
// compares "not measured" once a prompt changed, "case changed since the
// baseline" once a case's version moved, and shows a clean case going
// from passed to refused and a review case from accepted to no verdict.
func TestRunRecorded_Baseline(t *testing.T) {
	cases := map[string]string{"a-case": validCase, "b-clean": cleanCaseJSON()}
	l := benchRoot(t, cases, benchPrompts, target(t, nil), nil, liveSet(matchingStamp, map[string][]byte{"a-case": validPayload(trueFinding), "b-clean": validPayload(``)}, nil))
	res, err := evalbench.RunRecorded(evalbench.Options{Layout: l})
	if err != nil {
		t.Fatal(err)
	}
	baseline := filepath.Join(l.Baselines(), "b.json")
	writeFiles(t, l.Root, map[string]string{"evals/baselines/.keep": ""})
	if err := evalbench.WriteBaseline(baseline, res.SetStamp, res.Summary.PerCase); err != nil {
		t.Fatal(err)
	}

	t.Run("outcomes move", func(t *testing.T) {
		// The same cases, a new set: the clean case's payload refused, the
		// review case posting no verdict.
		if err := os.RemoveAll(l.Recorded()); err != nil {
			t.Fatal(err)
		}
		decoded := map[string]evalbench.Case{"a-case": mustCase(t, validCase), "b-clean": mustCase(t, cleanCaseJSON())}
		set := liveSet(matchingStamp, map[string][]byte{"b-clean": []byte(`{`)}, nil)(decoded)
		if err := evalbench.WriteRecordedSet(l.Recorded(), set); err != nil {
			t.Fatal(err)
		}
		res, err := evalbench.RunRecorded(evalbench.Options{Layout: l, Baseline: baseline})
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]evalscore.Comparison{}
		for _, c := range res.Comparisons {
			got[c.CaseID] = c
		}
		if a := got["a-case"]; !a.Measured || a.BaselineOutcome != evalscore.OutcomeAccepted || a.CurrentOutcome != evalscore.OutcomeNoVerdict || !reflect.DeepEqual(a.Lost, []string{"d1"}) {
			t.Errorf("review case comparison = %+v", a)
		}
		if b := got["b-clean"]; !b.Measured || !b.BaselineCleanPass || b.CurrentCleanPass || b.CurrentOutcome != evalscore.OutcomeRefused {
			t.Errorf("clean case comparison = %+v", b)
		}
		report := res.Markdown()
		for _, want := range []string{"payload accepted, then no_verdict", "clean case passed, then failed", "payload accepted, then refused"} {
			if !strings.Contains(report, want) {
				t.Errorf("report lacks %q:\n%s", want, report)
			}
		}
	})

	t.Run("triage moved a case from light to deep", func(t *testing.T) {
		// The same commits and defects (so the same hash), new signals
		// that route the case deep, and a new set run at deep.
		deep := strings.Replace(validCase, `"changedPaths": ["a/b.go"]`, `"changedPaths": ["a/b.go", "migrations/000001_init.up.sql"]`, 1)
		writeFiles(t, l.Root, map[string]string{"evals/cases/a-case.json": deep})
		if err := os.RemoveAll(l.Recorded()); err != nil {
			t.Fatal(err)
		}
		deepPayload := []byte(`{"riskLevel":"high","premise":"ok","blastRadius":[],"filesChanged":1,"testsCoverage":"adequate","docsDrift":"none","proposedShippable":"auto","summary":"s","digest":{"summary":"d","descriptionAdequacy":"ok","adequacyExplanation":"e","archDecisions":[{"decision":"a","rejectedAlternative":"b","conventionConformance":"c"}],"stackRisks":"r","unverifiedLimits":"u"},"counterReview":"done","factCheck":"done","factCheckKilled":0,"findings":[` + trueFinding + `]}`)
		decoded := map[string]evalbench.Case{"a-case": mustCase(t, deep), "b-clean": mustCase(t, cleanCaseJSON())}
		set := liveSet(matchingStamp, map[string][]byte{"a-case": deepPayload, "b-clean": validPayload(``)}, map[string]reviewtriage.ReviewDepth{"a-case": reviewtriage.DepthDeep})(decoded)
		if err := evalbench.WriteRecordedSet(l.Recorded(), set); err != nil {
			t.Fatal(err)
		}
		res, err := evalbench.RunRecorded(evalbench.Options{Layout: l, Baseline: baseline})
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range res.Comparisons {
			if c.CaseID == "a-case" && (!c.Measured || c.BaselineDepth != evalscore.DepthLight || c.CurrentDepth != evalscore.DepthDeep || !c.Changed()) {
				t.Errorf("comparison after a depth move = %+v, want measured, light then deep", c)
			}
		}
		if report := res.Markdown(); !strings.Contains(report, "depth light, then deep") {
			t.Errorf("report does not show the depth move:\n%s", report)
		}
		writeFiles(t, l.Root, map[string]string{"evals/cases/a-case.json": validCase})
	})

	t.Run("a case's version moved", func(t *testing.T) {
		widened := strings.Replace(validCase, `"endLine": 9`, `"endLine": 40`, 1)
		writeFiles(t, l.Root, map[string]string{"evals/cases/a-case.json": widened})
		res, err := evalbench.RunRecorded(evalbench.Options{Layout: l, Baseline: baseline})
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range res.Comparisons {
			if c.CaseID == "a-case" && (c.Measured || c.Reason != "case changed since the baseline") {
				t.Errorf("comparison after widening a range = %+v, want case changed since the baseline", c)
			}
		}
		writeFiles(t, l.Root, map[string]string{"evals/cases/a-case.json": validCase})
	})

	t.Run("a prompt changed", func(t *testing.T) {
		changed := map[string]string{"instruction-light": evalbench.HashPrompt("v2")}
		ph, err := json.Marshal(evalbench.PromptHashes{Prompts: changed, Combined: evalbench.CombinePromptHashes(changed)})
		if err != nil {
			t.Fatal(err)
		}
		writeFiles(t, l.Root, map[string]string{"evals/prompt-hashes.json": string(ph)})
		res, err := evalbench.RunRecorded(evalbench.Options{Layout: l, Baseline: baseline})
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
	})
}

func TestRunRecorded_RefusesAnEmptyBench(t *testing.T) {
	l := benchRoot(t, map[string]string{}, benchPrompts, target(t, nil), nil, liveSet(matchingStamp, nil, nil))
	if _, err := evalbench.RunRecorded(evalbench.Options{Layout: l}); err == nil || !strings.Contains(err.Error(), "holds no case") {
		t.Errorf("RunRecorded on an empty bench: %v, want a refusal", err)
	}
}

func TestBaseline_RoundTripAndRefusals(t *testing.T) {
	dir := t.TempDir()
	hash := "sha256:" + strings.Repeat("c", 64)
	scores := []evalscore.CaseScore{
		{CaseID: "a", CaseHash: hash, Depth: evalscore.DepthLight, Outcome: evalscore.OutcomeAccepted, Defects: 2, Found: []string{"a1"}, Missed: []string{"a2"}, Findings: 3, MatchingFindings: 1},
		{CaseID: "b", CaseHash: hash, Clean: true, Outcome: evalscore.OutcomeRefused},
	}
	p := filepath.Join(dir, "b.json")
	if err := evalbench.WriteBaseline(p, currentValues.Stamp, scores); err != nil {
		t.Fatal(err)
	}
	b, err := evalbench.LoadBaseline(p)
	if err != nil {
		t.Fatal(err)
	}
	want := []evalscore.CaseScore{scores[0], {CaseID: "b", CaseHash: hash, Clean: true, Outcome: evalscore.OutcomeRefused, Found: []string{}, Missed: []string{}}}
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
		{"no case hash", strings.Replace(string(raw), `"caseHash": "`+hash+`"`, `"caseHash": ""`, 1), "case hash"},
		{"unknown depth", strings.Replace(string(raw), `"depth": "light"`, `"depth": "medium"`, 1), "depth"},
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
	set := func(depth, field string, v any) string {
		return target(t, func(d map[string]any) { d[depth].(map[string]any)[field] = v })
	}
	tests := []struct {
		name, content, wantErr string
		wantUnnamed            []string
	}{
		{name: "named", content: target(t, nil)},
		{name: "everything unnamed", content: target(t, func(d map[string]any) {
			d["light"] = map[string]any{"model": nil, "effort": nil}
			d["deep"] = map[string]any{"model": nil, "effort": nil, "counterReviewerModel": nil}
		}), wantUnnamed: []string{"light.model", "light.effort", "deep.model", "deep.effort", "deep.counterReviewerModel"}},
		{name: "empty light model", content: set("light", "model", ""), wantErr: "light.model is empty"},
		{name: "empty light effort", content: set("light", "effort", ""), wantErr: "light.effort is empty"},
		{name: "empty deep model", content: set("deep", "model", ""), wantErr: "deep.model is empty"},
		{name: "empty deep effort", content: set("deep", "effort", ""), wantErr: "deep.effort is empty"},
		{name: "empty counter-reviewer", content: set("deep", "counterReviewerModel", ""), wantErr: "deep.counterReviewerModel is empty"},
		{name: "no counter-reviewer pinned", content: set("deep", "counterReviewerModel", evalbench.NoCounterReviewer)},
		{name: "empty lockfile path", content: target(t, func(d map[string]any) { d["extensionLockfile"] = "" }), wantErr: "extensionLockfile is empty"},
		{name: "no runtime name", content: target(t, func(d map[string]any) { d["runtime"] = map[string]any{"name": "", "version": "1"} }), wantErr: "runtime's name"},
		{name: "no runtime version", content: target(t, func(d map[string]any) { d["runtime"] = map[string]any{"name": "opencode"} }), wantErr: "runtime's name"},
		{name: "a depth's unknown field", content: set("light", "counterReviewerModel", "x"), wantErr: "unknown field"},
		{name: "an old single model", content: target(t, func(d map[string]any) { d["model"] = "m" }), wantErr: "unknown field"},
		{name: "trailing data", content: target(t, nil) + ` 1`, wantErr: "trailing data"},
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
		"evals/target.json": target(t, func(d map[string]any) {
			d["runtime"] = map[string]any{"name": "pi", "version": "1"}
			d["extensionLockfile"] = "lock.json"
			d["policyVersion"] = "4"
		}),
	})
	got, err := evalbench.CurrentStamp(l)
	if err != nil {
		t.Fatal(err)
	}
	want := evalbench.CurrentValues{Stamp: evalscore.Stamp{Prompts: evalbench.CombinePromptHashes(prompts),
		LightModel: "small", LightEffort: "default", DeepModel: "large", DeepEffort: "high", CounterReviewerModel: "other",
		RuntimeName: "pi", RuntimeVersion: "1", ExtensionLockfile: evalbench.HashPrompt("v1"), PolicyVersion: "4"}, ExtensionLockfile: "lock.json"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("CurrentStamp = %+v, want %+v", got, want)
	}
}

// triageDiff is a small diff with a modified, an added and a renamed
// file, as git diff writes it.
const triageDiff = `diff --git a/internal/app/a.go b/internal/app/a.go
index 1111111..2222222 100644
--- a/internal/app/a.go
+++ b/internal/app/a.go
@@ -1,3 +1,4 @@
 package app
-var x = 1
+var x = 2
+var y = 3
 // end
diff --git a/internal/app/new.go b/internal/app/new.go
new file mode 100644
index 0000000..3333333
--- /dev/null
+++ b/internal/app/new.go
@@ -0,0 +1,2 @@
+package app
+// new
diff --git a/old/name.go b/new/name.go
similarity index 90%
rename from old/name.go
rename to new/name.go
index 4444444..5555555 100644
--- a/old/name.go
+++ b/new/name.go
@@ -1,2 +1,2 @@
-package old
+package new
 // same
`

// TestTriageFromDiff pins the signals production's parsers read off a
// diff, with the counts written out: a parser change that moves them
// fails here as well as in make eval-triage.
func TestTriageFromDiff(t *testing.T) {
	got := evalbench.TriageFromDiff(triageDiff)
	want := evalbench.Triage{
		Additions: 5, Deletions: 2,
		ChangedPaths: []string{"internal/app/a.go", "internal/app/new.go", "old/name.go", "new/name.go"},
		FileLines: []evalbench.FileLines{
			{Path: "internal/app/a.go", Added: 2, Deleted: 1},
			{Path: "internal/app/new.go", Added: 2},
			{Path: "new/name.go", OldPath: "old/name.go", Added: 1, Deleted: 1},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("TriageFromDiff =\n %+v\nwant\n %+v", got, want)
	}
	if empty := evalbench.TriageFromDiff(""); empty.Additions != 0 || len(empty.ChangedPaths) != 0 || empty.ChangedPaths == nil {
		t.Errorf("TriageFromDiff(\"\") = %+v, want zero counts and empty, non-nil lists", empty)
	}
}

// TestCheckTriage: stored signals equal to the diff's pass; signals that
// differ, or a diff that is missing, fail -- a missing diff is a commit
// that could not be read, never a case to skip.
func TestCheckTriage(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"good.diff": triageDiff, "stale.diff": triageDiff})
	good := evalbench.Case{ID: "good", Triage: evalbench.TriageFromDiff(triageDiff)}
	stale := evalbench.Case{ID: "stale", Triage: evalbench.TriageFromDiff(triageDiff)}
	stale.Triage.FileLines[0].Added--
	stale.Triage.Additions--
	missing := evalbench.Case{ID: "missing", Triage: good.Triage}
	errs := evalbench.CheckTriage([]evalbench.Case{good, stale, missing}, dir)
	if len(errs) != 2 || !strings.Contains(errs[0].Error(), "stale") || !strings.Contains(errs[0].Error(), "differ") || !strings.Contains(errs[1].Error(), "missing") {
		t.Errorf("CheckTriage errors = %v, want the stale case and the missing diff", errs)
	}

	// A diff production would cut at its read cap, even one whose signals
	// match, is refused: production would route it deep as truncated.
	huge := triageDiff + "+" + strings.Repeat("x", githubapi.MaxPRDiffResponseBytes) + "\n"
	writeFiles(t, dir, map[string]string{"huge.diff": huge})
	tooLong := evalbench.Case{ID: "huge", Triage: evalbench.TriageFromDiff(huge)}
	if errs := evalbench.CheckTriage([]evalbench.Case{tooLong}, dir); len(errs) != 1 || !strings.Contains(errs[0].Error(), "past the") {
		t.Errorf("CheckTriage on a diff past production's cap = %v, want a refusal", errs)
	}

	// No case at all is refused, never "0 cases match".
	if errs := evalbench.CheckTriage(nil, dir); len(errs) != 1 || !strings.Contains(errs[0].Error(), "no case") {
		t.Errorf("CheckTriage with no case = %v, want a refusal", errs)
	}
}

// TestCaseHash_LeavesTheTriageSignalsOut: the signals are a function of
// the commits the hash covers, so regenerating them after a parser change
// moves no case's version; the commits and defects do.
func TestCaseHash_LeavesTheTriageSignalsOut(t *testing.T) {
	c := mustCase(t, validCase)
	moreLines := c
	moreLines.Triage = evalbench.Triage{Additions: 900, ChangedPaths: []string{"a/b.go"}, FileLines: []evalbench.FileLines{{Path: "a/b.go", Added: 900}}}
	otherBase := c
	otherBase.Base = strings.Repeat("9", 40)
	if evalbench.CaseHash(moreLines) != evalbench.CaseHash(c) {
		t.Error("the triage signals moved the case's hash")
	}
	if evalbench.CaseHash(otherBase) == evalbench.CaseHash(c) {
		t.Error("another base left the case's hash unchanged")
	}
}
