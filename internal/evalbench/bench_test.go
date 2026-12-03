package evalbench_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/evalscore"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/evalbench"
)

// repoLayout is the repository these tests run in.
var repoLayout = evalbench.Layout{Root: filepath.Join("..", "..")}

// TestCommittedCases pins the decided case set: twelve review cases and
// three clean ones, every file valid against evals/case.schema.json and
// accepted by scoring.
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
	if review != 12 || clean != 3 {
		t.Errorf("committed cases: %d review, %d clean; want 12 and 3", review, clean)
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

// TestRecordedSet_WhatARunnerProducesReplays is the seam live mode plugs
// into: a Runner's set, written and read back, replays as it was produced.
func TestRecordedSet_WhatARunnerProducesReplays(t *testing.T) {
	stamp := evalscore.Stamp{Prompts: "p", Model: "m", Effort: "e", RuntimeName: "r", RuntimeVersion: "1", ExtensionLockfile: "none"}
	produced, err := fakeRunner{set: evalbench.RecordedSet{
		Stamp: stamp,
		Runs: []evalbench.RecordedRun{
			{CaseID: "b", ReviewDepth: reviewtriage.DepthLight, SourceInstructed: true,
				Verdict: validPayload(`{"severity":"high","filePath":"a/b.go","line":4,"description":"x","source":"primary"}`),
				Passes:  []evalbench.PassOutput{{Name: "fact-check", Output: "killed none"}}},
			{CaseID: "a", ReviewDepth: reviewtriage.DepthDeep},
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
	want := evalbench.RecordedSet{Stamp: stamp, Runs: []evalbench.RecordedRun{produced.Runs[1], produced.Runs[0]}}
	if !reflect.DeepEqual(loaded, want) {
		t.Fatalf("loaded set differs\n got: %+v\nwant: %+v", loaded, want)
	}
	replays := evalbench.Replay(loaded, stamp)
	if len(replays) != 2 || replays[0].Run.Outcome != evalscore.OutcomeNoVerdict || replays[1].Run.Outcome != evalscore.OutcomeAccepted || replays[1].Passes != 1 {
		t.Errorf("replays = %+v", replays)
	}
}

func TestLoadRecordedSet_Refuses(t *testing.T) {
	const stamp = `{"prompts":"p","model":"m","effort":"e","runtimeName":"r","runtimeVersion":"1","extensionLockfile":"none","policyVersion":""}`
	tests := []struct {
		name    string
		set     string
		dirs    []string
		wantErr string
	}{
		{name: "valid", set: `{"stamp":` + stamp + `,"runs":[{"caseId":"a","reviewDepth":"light","sourceInstructed":true}]}`, dirs: []string{"a"}},
		{name: "stamp missing a field", set: `{"stamp":{"prompts":"p"},"runs":[]}`, wantErr: "stamp lacks"},
		{name: "unknown field", set: `{"stamp":` + stamp + `,"runs":[],"extra":1}`, wantErr: "unknown field"},
		{name: "run without case id", set: `{"stamp":` + stamp + `,"runs":[{"reviewDepth":"light"}]}`, wantErr: "without a case id"},
		{name: "two runs of one case", set: `{"stamp":` + stamp + `,"runs":[{"caseId":"a","reviewDepth":"light"},{"caseId":"a","reviewDepth":"deep"}]}`, wantErr: "two recorded runs"},
		{name: "unknown depth", set: `{"stamp":` + stamp + `,"runs":[{"caseId":"a","reviewDepth":"medium"}]}`, wantErr: "review depth"},
		{name: "a directory no run names", set: `{"stamp":` + stamp + `,"runs":[]}`, dirs: []string{"stray"}, wantErr: "no run"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "set.json"), []byte(tc.set), 0o644); err != nil {
				t.Fatal(err)
			}
			for _, d := range tc.dirs {
				if err := os.Mkdir(filepath.Join(dir, d), 0o755); err != nil {
					t.Fatal(err)
				}
			}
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

// TestReplay pins how each recorded payload reads, under a stamp that
// matches and one that differs. A malformed payload is refused by the
// shared parsing path and counted, never dropped.
func TestReplay(t *testing.T) {
	current := evalscore.Stamp{Prompts: "p", Model: "m", Effort: "e", RuntimeName: "r", RuntimeVersion: "1", ExtensionLockfile: "none"}
	changedPrompt := current
	changedPrompt.Prompts = "p2"
	line := 4
	tests := []struct {
		name        string
		stamp       evalscore.Stamp
		verdict     []byte
		facts       reviewtriage.ReviewDepth
		wantPayload string
		wantOutcome evalscore.Outcome
		wantFinds   []evalscore.Finding
		wantRefusal string
	}{
		{name: "accepted", stamp: current, verdict: validPayload(`{"severity":"high","filePath":"a/b.go","line":4,"description":"x","source":"primary"}`),
			wantPayload: evalbench.PayloadAccepted, wantOutcome: evalscore.OutcomeAccepted, wantFinds: []evalscore.Finding{{Path: "a/b.go", Line: &line}}},
		{name: "accepted with no finding", stamp: current, verdict: validPayload(``),
			wantPayload: evalbench.PayloadAccepted, wantOutcome: evalscore.OutcomeAccepted, wantFinds: []evalscore.Finding{}},
		{name: "malformed JSON refused at decode", stamp: current, verdict: []byte(`{"riskLevel":`),
			wantPayload: evalbench.PayloadRefused, wantOutcome: evalscore.OutcomeRefused, wantRefusal: "unexpected EOF"},
		{name: "empty payload refused", stamp: current, verdict: []byte{},
			wantPayload: evalbench.PayloadRefused, wantOutcome: evalscore.OutcomeRefused, wantRefusal: "EOF"},
		{name: "finding without source refused by validation", stamp: current, verdict: validPayload(`{"severity":"high","filePath":"a/b.go","line":4,"description":"x"}`),
			wantPayload: evalbench.PayloadRefused, wantOutcome: evalscore.OutcomeRefused, wantRefusal: "source"},
		{name: "light payload refused on the deep path", stamp: current, verdict: validPayload(``), facts: reviewtriage.DepthDeep,
			wantPayload: evalbench.PayloadRefused, wantOutcome: evalscore.OutcomeRefused, wantRefusal: "deep-path"},
		{name: "no verdict", stamp: current, wantPayload: evalbench.PayloadNone, wantOutcome: evalscore.OutcomeNoVerdict},
		{name: "accepted, prompt changed since", stamp: changedPrompt, verdict: validPayload(`{"severity":"high","filePath":"a/b.go","line":4,"description":"x","source":"primary"}`),
			wantPayload: evalbench.PayloadAccepted, wantOutcome: evalscore.OutcomeStampDiffers},
		{name: "refused, prompt changed since", stamp: changedPrompt, verdict: []byte(`nope`),
			wantPayload: evalbench.PayloadRefused, wantOutcome: evalscore.OutcomeStampDiffers, wantRefusal: "invalid character"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			depth := tc.facts
			if depth == "" {
				depth = reviewtriage.DepthLight
			}
			set := evalbench.RecordedSet{Stamp: tc.stamp, Runs: []evalbench.RecordedRun{
				{CaseID: "c", ReviewDepth: depth, SourceInstructed: true, Verdict: tc.verdict},
			}}
			got := evalbench.Replay(set, current)[0]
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

// TestRunRecorded_CommittedSeed runs the committed bench as CI does: the
// seed set reads "not measured" for every case, never a rate, never "no
// regression", and the report reproduces byte for byte.
func TestRunRecorded_CommittedSeed(t *testing.T) {
	res, err := evalbench.RunRecorded(evalbench.Options{Layout: repoLayout})
	if err != nil {
		t.Fatal(err)
	}
	s := res.Summary
	if s.Cases != 15 || s.StampDiffers != 15 || s.Measured != 0 || s.Recall.Defined() || s.Precision.Defined() {
		t.Errorf("seed summary = %+v, want 15 cases, all not measured, no rate", s)
	}
	for _, rp := range res.Replays {
		if rp.Payload == evalbench.PayloadRefused {
			t.Errorf("the seed payload of %s is refused: %s", rp.CaseID, rp.Refusal)
		}
	}
	if res.BaselinePath != "evals/baselines/baseline.json" {
		t.Errorf("baseline = %q, want the default one", res.BaselinePath)
	}
	report := res.Markdown()
	again, err := evalbench.RunRecorded(evalbench.Options{Layout: repoLayout})
	if err != nil {
		t.Fatal(err)
	}
	if again.Markdown() != report {
		t.Error("two runs over the same files rendered different reports")
	}
	for _, want := range []string{"**Quality not measured.**", "not measured (0 defects)", "not measured (0 findings)", "not measured: measured by neither"} {
		if !strings.Contains(report, want) {
			t.Errorf("report lacks %q", want)
		}
	}
	if strings.Contains(strings.ToLower(report), "no regression") {
		t.Error(`report says "no regression"`)
	}
}

// benchRoot builds a bench under a temporary root: the committed schema,
// the given cases, prompt hashes, a target, and a recorded set.
func benchRoot(t *testing.T, cases map[string]string, prompts map[string]string, set evalbench.RecordedSet) evalbench.Layout {
	t.Helper()
	l := evalbench.Layout{Root: t.TempDir()}
	if err := os.MkdirAll(l.Cases(), 0o755); err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile(repoLayout.CaseSchema())
	if err != nil {
		t.Fatal(err)
	}
	write := func(path string, content []byte) {
		t.Helper()
		if err := os.WriteFile(path, content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(l.CaseSchema(), schema)
	for id, c := range cases {
		write(filepath.Join(l.Cases(), id+".json"), []byte(c))
	}
	ph, err := json.Marshal(evalbench.PromptHashes{Prompts: prompts, Combined: evalbench.CombinePromptHashes(prompts)})
	if err != nil {
		t.Fatal(err)
	}
	write(l.PromptHashes(), ph)
	write(l.Target(), []byte(`{"model":"m","effort":"high","runtime":{"name":"opencode","version":"1"},"extensionLockfile":null,"policyVersion":""}`))
	if err := evalbench.WriteRecordedSet(l.Recorded(), set); err != nil {
		t.Fatal(err)
	}
	return l
}

// TestRunRecorded_APromptChangeReadsNotMeasured: a set recorded under the
// current stamp measures; the same set after a prompt changed reads "not
// measured", and its comparison with a baseline does too.
func TestRunRecorded_APromptChangeReadsNotMeasured(t *testing.T) {
	cleanCase := strings.NewReplacer(`"id": "a-case"`, `"id": "b-clean"`, `"kind": "review"`, `"kind": "clean"`).Replace(validCase)
	cut := strings.Index(cleanCase, `"defects": [`)
	if cut < 0 {
		t.Fatal("validCase has no defects field")
	}
	cleanCase = cleanCase[:cut] + `"defects": [], "provenance": "x"}`
	cases := map[string]string{"a-case": validCase, "b-clean": cleanCase}
	prompts := map[string]string{"instruction-light": evalbench.HashPrompt("v1")}
	current := evalscore.Stamp{Prompts: evalbench.CombinePromptHashes(prompts), Model: "m", Effort: "high", RuntimeName: "opencode", RuntimeVersion: "1", ExtensionLockfile: "none"}
	set := evalbench.RecordedSet{Stamp: current, Runs: []evalbench.RecordedRun{
		{CaseID: "a-case", ReviewDepth: reviewtriage.DepthLight, SourceInstructed: true, Verdict: validPayload(
			`{"severity":"high","filePath":"a/b.go","line":5,"description":"x","source":"primary"},{"severity":"low","filePath":"c.go","line":1,"description":"y","source":"primary"}`)},
		{CaseID: "b-clean", ReviewDepth: reviewtriage.DepthLight, SourceInstructed: true, Verdict: validPayload(``)},
	}}

	l := benchRoot(t, cases, prompts, set)
	res, err := evalbench.RunRecorded(evalbench.Options{Layout: l})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.StampDiffers) != 0 || res.Summary.Recall != (evalscore.Ratio{Num: 1, Den: 1}) || res.Summary.Precision != (evalscore.Ratio{Num: 1, Den: 2}) {
		t.Fatalf("under the current stamp: differs %v, recall %+v, precision %+v", res.StampDiffers, res.Summary.Recall, res.Summary.Precision)
	}
	report := res.Markdown()
	if !strings.Contains(report, "1/1 defects (100.0%)") || !strings.Contains(report, "1/2 findings (50.0%)") || strings.Contains(report, "Quality not measured") {
		t.Errorf("report under the current stamp:\n%s", report)
	}
	baseline := filepath.Join(l.Baselines(), "b.json")
	if err := os.MkdirAll(l.Baselines(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := evalbench.WriteBaseline(baseline, res.SetStamp, res.Summary.PerCase); err != nil {
		t.Fatal(err)
	}

	// A prompt changes: the committed hashes change with it.
	changed := map[string]string{"instruction-light": evalbench.HashPrompt("v2")}
	ph, err := json.Marshal(evalbench.PromptHashes{Prompts: changed, Combined: evalbench.CombinePromptHashes(changed)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.PromptHashes(), ph, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = evalbench.RunRecorded(evalbench.Options{Layout: l, Baseline: baseline})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.StampDiffers, []string{"prompts"}) || res.Summary.Measured != 0 || res.Summary.Recall.Defined() || res.Summary.Precision.Defined() {
		t.Errorf("after a prompt change: differs %v, summary %+v", res.StampDiffers, res.Summary)
	}
	for _, c := range res.Comparisons {
		if c.Measured || c.Reason != "not measured by the new result" {
			t.Errorf("comparison %+v, want not measured by the new result", c)
		}
	}
	if report := res.Markdown(); !strings.Contains(report, "**Quality not measured.**") || !strings.Contains(report, "(prompts)") {
		t.Errorf("report after a prompt change:\n%s", report)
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

func TestCurrentStamp_HashesTheTargetsExtensionLockfile(t *testing.T) {
	l := evalbench.Layout{Root: t.TempDir()}
	if err := os.MkdirAll(filepath.Join(l.Root, "evals"), 0o755); err != nil {
		t.Fatal(err)
	}
	prompts := map[string]string{"a": "sha256:1"}
	ph, _ := json.Marshal(evalbench.PromptHashes{Prompts: prompts, Combined: evalbench.CombinePromptHashes(prompts)})
	if err := os.WriteFile(l.PromptHashes(), ph, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(l.Root, "lock.json"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.Target(), []byte(`{"model":"m","effort":"e","runtime":{"name":"pi","version":"1"},"extensionLockfile":"lock.json","policyVersion":"4"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := evalbench.CurrentStamp(l)
	if err != nil {
		t.Fatal(err)
	}
	want := evalscore.Stamp{Prompts: evalbench.CombinePromptHashes(prompts), Model: "m", Effort: "e", RuntimeName: "pi", RuntimeVersion: "1",
		ExtensionLockfile: evalbench.HashPrompt("v1"), PolicyVersion: "4"}
	if got != want {
		t.Errorf("CurrentStamp = %+v, want %+v", got, want)
	}
}
