package contractstest

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/inbound/verdictwire"
)

// Fixed values of the right shape, shared by the review engine's fixtures.
const (
	engineSHA1   = "0123456789abcdef0123456789abcdef01234567"
	engineSHA1b  = "89abcdef0123456789abcdef0123456789abcdef"
	engineHex64  = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	engineDigest = "sha256:" + engineHex64
)

// engineVerdictBody is the verdict endpoint's own happy-path payload
// (httpapi's validVerdictRequestJSON), the verdict part of the run record
// fixtures.
const engineVerdictBody = `{
	"riskLevel": "low",
	"premise": "ok",
	"blastRadius": [],
	"filesChanged": 3,
	"testsCoverage": "adequate",
	"docsDrift": "none",
	"proposedShippable": "auto",
	"summary": "Looks good overall, one minor nit below.",
	"digest": {
		"summary": "Adds a retry helper around the flaky upstream call and swaps every existing call site onto it.",
		"descriptionAdequacy": "ok",
		"adequacyExplanation": "The PR body accurately describes the retry helper this diff adds."
	},
	"factCheck": "done",
	"factCheckKilled": 0
}`

// engineVerdictFullBody sets every field the verdict wire carries
// (verdictwire's fullBody), so the byte splice is checked on findings,
// outcomes and the nullable parts too.
const engineVerdictFullBody = `{
	"riskLevel": "high", "premise": "questionable",
	"blastRadius": ["auth", "secrets", "data_layer"],
	"filesChanged": 9, "testsCoverage": "insufficient", "docsDrift": "found",
	"proposedShippable": "block", "summary": "s",
	"digest": {
		"summary": "d", "descriptionAdequacy": "misleading", "adequacyExplanation": "e",
		"stackRisks": "sr", "unverifiedLimits": "ul", "proposedBody": "pb", "contestedPoints": "cp",
		"archDecisions": [
			{"decision": "a", "rejectedAlternative": "b", "conventionConformance": "c"},
			{"decision": null},
			{}
		]
	},
	"counterReview": "done", "factCheck": "done", "factCheckKilled": 2,
	"additionsFactCheck": "done", "additionsFactCheckKilled": 1,
	"findings": [
		{"severity": "high", "filePath": "a/b.go", "line": 12, "description": "x", "suggestedFix": "diff", "source": "primary"},
		{"severity": "low", "filePath": "c.go", "description": "y", "sentinelKind": "coverage", "source": "counter_review"},
		{"severity": "medium", "filePath": "d.go", "line": 0, "description": "z"}
	],
	"findingOutcomes": [
		{"id": "0123456789ab", "outcome": "fixed"},
		{"id": "NOT-AN-ID", "outcome": "still_present"}
	]
}`

func enginePtr[T any](v T) *T { return &v }

func engineVerdict(t *testing.T) restdtos.PostReviewVerdictRequest {
	t.Helper()
	var v restdtos.PostReviewVerdictRequest
	if err := json.Unmarshal([]byte(engineVerdictBody), &v); err != nil {
		t.Fatalf("decode the verdict fixture: %v", err)
	}
	return v
}

// TestReviewEngineBundleRoundTrip is technical plan §9.2's round trip for
// the bundle the control plane writes for a review engine run (§26.4,
// D-15): a value with every field set, and one with every nullable field
// null and every list empty, since every list is required so "none" and
// "not composed" never look alike.
func TestReviewEngineBundleRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/ReviewEngineBundle")

	tests := []struct {
		name string
		v    restdtos.ReviewEngineBundle
	}{
		{
			name: "every field set",
			v: restdtos.ReviewEngineBundle{
				Head:  engineSHA1,
				Base:  restdtos.ReviewEngineBase{Ref: "main", Sha: enginePtr(engineSHA1b)},
				Mode:  "whole",
				Depth: "deep",
				Models: restdtos.ReviewEngineModels{
					Primary:         restdtos.ReviewEngineModel{Model: "claude-opus-5", Effort: enginePtr("high")},
					CounterReviewer: &restdtos.ReviewEngineModelsCounterReviewer{Model: "gpt-5.5", Pin: "opposed"},
				},
				Budget:      restdtos.ReviewEngineBudget{OptionalPassUsd: 0.75, SafetyMarginPercent: 20},
				PullRequest: restdtos.ReviewEnginePullRequest{Repository: "acme/widgets", Number: 42, Title: "Retry the upstream call", Body: "Adds a retry helper."},
				Request:     restdtos.ReviewEngineInvocation{Trigger: "mention", Text: "@narvi review this"},
				Diff:        &restdtos.ReviewEngineBundleDiff{Text: "diff --git a/a.go b/a.go\n", Truncated: true},
				Stack:       &restdtos.ReviewEngineBundleStack{Position: 2, Size: 3, UltimateBaseRef: "main", UltimateBaseSha: enginePtr(engineSHA1b)},
				AlreadyAnswered: []restdtos.ReviewEngineAnsweredFinding{
					{Id: "0123456789ab", Kind: "bug", FilePath: "a/b.go", Description: "x", Status: "rebutted", Rebuttal: enginePtr("Intended: the caller holds the lock."), Retired: false},
					{Id: "ba9876543210", Kind: "coverage", FilePath: "c.go", Description: "y", Status: "fixed", Rebuttal: nil, Retired: true},
				},
				FalsePositivePatterns: []restdtos.ReviewEngineFalsePositivePattern{{Reason: "Generated files are not reviewed."}},
				ArchDecisions: []restdtos.ReviewEngineArchDecision{
					{PullRequest: 41, Decision: "a", RejectedAlternative: "b", ConventionConformance: "c"},
				},
				Conventions: restdtos.ReviewEngineConventions{
					DefaultBranch: restdtos.ReviewEngineBranch{Ref: "main", Sha: engineSHA1b},
					Files: []restdtos.ReviewEngineConventionsFile{
						{Path: "AGENTS.md", BlobSha: engineSHA1, Content: "# Agents\n", Truncated: false},
						{Path: "CLAUDE.md", BlobSha: engineSHA1b, Content: "# Claude\n", Truncated: true},
					},
				},
			},
		},
		{
			name: "every nullable null, every list empty",
			v: restdtos.ReviewEngineBundle{
				Head:  engineSHA1,
				Base:  restdtos.ReviewEngineBase{Ref: "main", Sha: nil},
				Mode:  "whole",
				Depth: "light",
				Models: restdtos.ReviewEngineModels{
					Primary:         restdtos.ReviewEngineModel{Model: "claude-sonnet-5", Effort: nil},
					CounterReviewer: nil,
				},
				Budget:                restdtos.ReviewEngineBudget{OptionalPassUsd: 0, SafetyMarginPercent: 0},
				PullRequest:           restdtos.ReviewEnginePullRequest{Repository: "acme/widgets", Number: 1, Title: "", Body: ""},
				Request:               restdtos.ReviewEngineInvocation{Trigger: "auto", Text: ""},
				Diff:                  nil,
				Stack:                 nil,
				AlreadyAnswered:       []restdtos.ReviewEngineAnsweredFinding{},
				FalsePositivePatterns: []restdtos.ReviewEngineFalsePositivePattern{},
				ArchDecisions:         []restdtos.ReviewEngineArchDecision{},
				Conventions: restdtos.ReviewEngineConventions{
					DefaultBranch: restdtos.ReviewEngineBranch{Ref: "main", Sha: engineSHA1b},
					Files:         []restdtos.ReviewEngineConventionsFile{},
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			roundTrip(t, sch, tt.v)
		})
	}
}

// TestPostReviewRunRecordRequestRoundTrip is §9.2's round trip for the run
// record a review engine run returns (§26.4, D-15): every pass with every
// field set, and one pass with every nullable field absent and no prompt
// hash.
func TestPostReviewRunRecordRequestRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/PostReviewRunRecordRequest")

	tests := []struct {
		name string
		v    restdtos.PostReviewRunRecordRequest
	}{
		{
			name: "every field set",
			v: restdtos.PostReviewRunRecordRequest{
				Verdict:          engineVerdict(t),
				CheckedOutCommit: engineSHA1,
				EngineDigest:     engineDigest,
				PromptHashes:     restdtos.PostReviewRunRecordRequestPromptHashes{"primary": engineDigest, "fact-check": engineDigest},
				Passes: []restdtos.ReviewRunPass{
					{Pass: "primary", Status: "ran", Model: enginePtr("claude-opus-5"), InputSha256: enginePtr(engineHex64)},
					{Pass: "fact_check", Status: "ran", Model: enginePtr("claude-opus-5"), InputSha256: enginePtr(engineHex64), InputFindings: enginePtr(4), Killed: enginePtr(1)},
					{Pass: "architecture_recap", Status: "skipped", Reason: enginePtr("light_path")},
					{Pass: "counter_review", Status: "ran", Model: enginePtr("gpt-5.5"), InputSha256: enginePtr(engineHex64), Added: enginePtr(2)},
					{Pass: "additions_fact_check", Status: "skipped", Reason: enginePtr("budget"), InputFindings: enginePtr(0), Killed: enginePtr(0), Added: enginePtr(0)},
					{Pass: "synthesis", Status: "failed", Reason: enginePtr("model_error")},
				},
			},
		},
		{
			name: "every nullable absent, no prompt hash",
			v: restdtos.PostReviewRunRecordRequest{
				Verdict:          engineVerdict(t),
				CheckedOutCommit: engineSHA1,
				EngineDigest:     engineDigest,
				PromptHashes:     restdtos.PostReviewRunRecordRequestPromptHashes{},
				Passes:           []restdtos.ReviewRunPass{{Pass: "primary", Status: "ran"}},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			roundTrip(t, sch, tt.v)
		})
	}
}

// engineRecordEnvelope is a run record's text around its verdict: the
// verdict is spliced in last, as bytes, never re-marshalled.
const engineRecordEnvelope = `{"checkedOutCommit":"` + engineSHA1 + `","engineDigest":"` + engineDigest +
	`","promptHashes":{"primary":"` + engineDigest + `"},"passes":[{"pass":"primary","status":"ran"}],"verdict":`

// TestRunRecord_VerdictPartIsByteCompatible pins that today's verdict
// request is a byte-compatible part of the run record (§26.4, D-15), the
// payload parsed by today's one path: each recorded verdict and each of the
// verdict wire's payloads is spliced as bytes into a record text; the
// verdict read back out of it is the same bytes, and the verdict endpoint's
// decoder reads the same request and the same input from both. The
// record's schema accepts exactly the verdicts the verdict schema accepts
// alone.
func TestRunRecord_VerdictPartIsByteCompatible(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/PostReviewRunRecordRequest")

	files, err := filepath.Glob(filepath.Join("..", "..", "evals", "recorded", "*", "verdict.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no evals/recorded/*/verdict.json: the byte-compatibility check would read nothing")
	}
	verdictSch := compileSchema(t, restDTOsSchemaPath, "#/$defs/PostReviewVerdictRequest")

	// schemaValid is whether the verdict schema accepts the payload alone.
	// The verdict wire's every-field payload is read by the endpoint's Go
	// decoder but refused by the schema (a finding's line 0 under its
	// minimum 1): the record must refuse it the same way, and its bytes
	// must still come back whole.
	type payload struct {
		raw         []byte
		schemaValid bool
	}
	payloads := map[string]payload{
		"verdict endpoint happy path": {raw: []byte(engineVerdictBody), schemaValid: true},
		"verdict wire, every field":   {raw: []byte(engineVerdictFullBody), schemaValid: false},
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		payloads[filepath.Base(filepath.Dir(f))] = payload{raw: raw, schemaValid: true}
	}

	for name, p := range payloads {
		t.Run(name, func(t *testing.T) {
			raw := p.raw
			want := bytes.TrimSpace(raw)
			record := make([]byte, 0, len(engineRecordEnvelope)+len(raw)+1)
			record = append(record, engineRecordEnvelope...)
			record = append(record, raw...)
			record = append(record, '}')

			verdictErr := validateJSON(t, verdictSch, raw)
			recordErr := validateJSON(t, sch, record)
			if (verdictErr == nil) != p.schemaValid {
				t.Fatalf("the verdict schema alone: got error %v, want valid=%v", verdictErr, p.schemaValid)
			}
			if (recordErr == nil) != (verdictErr == nil) {
				t.Fatalf("the record and its verdict are judged apart:\n record: %v\nverdict: %v", recordErr, verdictErr)
			}
			var parts struct {
				Verdict json.RawMessage `json:"verdict"`
			}
			if err := json.Unmarshal(record, &parts); err != nil {
				t.Fatalf("read the record: %v", err)
			}
			if !bytes.Equal(parts.Verdict, want) {
				t.Fatalf("the verdict part is not the payload's bytes:\n got: %s\nwant: %s", parts.Verdict, want)
			}

			fromPayload, err := verdictwire.Decode(bytes.NewReader(raw))
			if err != nil {
				t.Fatalf("decode the payload: %v", err)
			}
			fromRecord, err := verdictwire.Decode(bytes.NewReader(parts.Verdict))
			if err != nil {
				t.Fatalf("decode the record's verdict: %v", err)
			}
			if !reflect.DeepEqual(fromPayload, fromRecord) {
				t.Fatalf("the decoded requests differ:\npayload: %#v\n record: %#v", fromPayload, fromRecord)
			}
			facts := verdictwire.ServerFacts{ReviewDepth: "deep", SeverityRubric: 1}
			if a, b := verdictwire.ToVerdictInput(fromPayload, facts), verdictwire.ToVerdictInput(fromRecord, facts); !reflect.DeepEqual(a, b) {
				t.Fatalf("the verdict inputs differ:\npayload: %#v\n record: %#v", a, b)
			}
		})
	}
}

// TestPostReviewRunRecordRequest_SchemaRefuses pins what the run record's
// schema refuses on its own, and the one value it leaves to the platform:
// each case changes one field of a valid record.
func TestPostReviewRunRecordRequest_SchemaRefuses(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/PostReviewRunRecordRequest")
	valid := []byte(engineRecordEnvelope + engineVerdictBody + "}")

	tests := []struct {
		name   string
		mutate func(r map[string]any)
		ok     bool
	}{
		{name: "the valid record", mutate: func(map[string]any) {}, ok: true},
		{name: "a not_run status", mutate: func(r map[string]any) {
			r["passes"].([]any)[0].(map[string]any)["status"] = "not_run"
		}},
		{name: "an unknown pass", mutate: func(r map[string]any) {
			r["passes"].([]any)[0].(map[string]any)["pass"] = "second_opinion"
		}},
		{name: "a commit of 39 hex", mutate: func(r map[string]any) {
			r["checkedOutCommit"] = engineSHA1[:39]
		}},
		{name: "a digest without sha256:", mutate: func(r map[string]any) {
			r["engineDigest"] = engineHex64
		}},
		{name: "a prompt hash without sha256:", mutate: func(r map[string]any) {
			r["promptHashes"].(map[string]any)["primary"] = engineHex64
		}},
		{name: "a verdict without summary", mutate: func(r map[string]any) {
			delete(r["verdict"].(map[string]any), "summary")
		}},
		{name: "an empty passes", mutate: func(r map[string]any) {
			r["passes"] = []any{}
		}},
		{name: "an unknown key", mutate: func(r map[string]any) {
			r["shippable"] = "auto"
		}},
		// A reason is a nullable string the platform checks against its
		// closed list, not a schema enum, as counterReview.
		{name: "an unknown reason, left to the platform's check", mutate: func(r map[string]any) {
			r["passes"].([]any)[0].(map[string]any)["reason"] = "tired"
		}, ok: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var r map[string]any
			if err := json.Unmarshal(valid, &r); err != nil {
				t.Fatal(err)
			}
			tt.mutate(r)
			data, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			err = validateJSON(t, sch, data)
			if tt.ok && err != nil {
				t.Fatalf("refused a valid record: %v", err)
			}
			if !tt.ok && err == nil {
				t.Fatalf("accepted %s: %s", tt.name, data)
			}
		})
	}
}

// engineReachedDefs walks defs from root through every local $ref and
// returns the names of the definitions it reaches, root included.
func engineReachedDefs(t *testing.T, defs map[string]any, root string) []string {
	t.Helper()
	seen := map[string]bool{}
	var walkNode func(n any)
	var visit func(name string)
	walkNode = func(n any) {
		switch v := n.(type) {
		case map[string]any:
			if ref, ok := v["$ref"].(string); ok {
				name, found := strings.CutPrefix(ref, "#/$defs/")
				if !found {
					t.Fatalf("a $ref outside the document's $defs: %s", ref)
				}
				visit(name)
			}
			for _, child := range v {
				walkNode(child)
			}
		case []any:
			for _, child := range v {
				walkNode(child)
			}
		}
	}
	visit = func(name string) {
		if seen[name] {
			return
		}
		def, ok := defs[name]
		if !ok {
			t.Fatalf("$ref to an undefined definition %s", name)
		}
		seen[name] = true
		walkNode(def)
	}
	visit(root)
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// engineProperties returns "Def.property" for every property of the named
// definitions.
func engineProperties(t *testing.T, defs map[string]any, names []string) []string {
	t.Helper()
	var out []string
	for _, name := range names {
		props, _ := defs[name].(map[string]any)["properties"].(map[string]any)
		for p := range props {
			out = append(out, name+"."+p)
		}
	}
	sort.Strings(out)
	return out
}

// TestRunRecordSchema_HasNoClassField pins in the schema that the run
// record never carries the authoritative class: nothing it reaches has a
// class property, since the server computes the class at ingest from the
// payload and its own facts. proposedShippable stays: it is the model's
// advice, as today.
func TestRunRecordSchema_HasNoClassField(t *testing.T) {
	defs := restDTOsDefs(t)
	reached := engineReachedDefs(t, defs, "PostReviewRunRecordRequest")
	for _, must := range []string{"PostReviewVerdictRequest", "ReviewRunPass", "PostedFinding", "Digest"} {
		if !slices.Contains(reached, must) {
			t.Fatalf("the walk did not reach %s, so it reads less than the record: %v", must, reached)
		}
	}
	for _, prop := range engineProperties(t, defs, reached) {
		_, name, _ := strings.Cut(prop, ".")
		if name == "class" || name == "shippable" {
			t.Errorf("%s: the run record carries a class; the server computes it at ingest", prop)
		}
	}
}

// engineBundleFields is the bundle's every property with the kind of data
// it carries: a platform fact, the code host's, a person's or a model's
// text, or the repository's content. A property added to a definition the
// bundle reaches fails until it is listed here, with its kind.
var engineBundleFields = map[string]string{
	"ReviewEngineBundle.head":                  "platform fact",
	"ReviewEngineBundle.base":                  "code host",
	"ReviewEngineBundle.mode":                  "platform",
	"ReviewEngineBundle.depth":                 "platform",
	"ReviewEngineBundle.models":                "platform",
	"ReviewEngineBundle.budget":                "platform",
	"ReviewEngineBundle.pullRequest":           "person-written",
	"ReviewEngineBundle.request":               "person-written or a platform constant",
	"ReviewEngineBundle.diff":                  "code host, author-controlled",
	"ReviewEngineBundle.stack":                 "code host",
	"ReviewEngineBundle.alreadyAnswered":       "model-written and person-written",
	"ReviewEngineBundle.falsePositivePatterns": "person-written",
	"ReviewEngineBundle.archDecisions":         "model-written",
	"ReviewEngineBundle.conventions":           "repository content",

	"ReviewEngineBase.ref": "code host",
	"ReviewEngineBase.sha": "code host",

	"ReviewEngineModels.primary":         "platform",
	"ReviewEngineModels.counterReviewer": "platform",
	"ReviewEngineModel.model":            "platform",
	"ReviewEngineModel.effort":           "platform",
	"ReviewEngineCounterReviewer.model":  "platform",
	"ReviewEngineCounterReviewer.pin":    "platform",

	"ReviewEngineBudget.optionalPassUsd":     "platform",
	"ReviewEngineBudget.safetyMarginPercent": "platform",

	"ReviewEnginePullRequest.repository": "code host",
	"ReviewEnginePullRequest.number":     "code host",
	"ReviewEnginePullRequest.title":      "person-written",
	"ReviewEnginePullRequest.body":       "person-written",

	"ReviewEngineInvocation.trigger": "platform",
	"ReviewEngineInvocation.text":    "person-written or a platform constant",

	"ReviewEngineDiff.text":      "code host, author-controlled",
	"ReviewEngineDiff.truncated": "platform",

	"ReviewEngineStack.position":        "code host",
	"ReviewEngineStack.size":            "code host",
	"ReviewEngineStack.ultimateBaseRef": "code host",
	"ReviewEngineStack.ultimateBaseSha": "code host",

	"ReviewEngineAnsweredFinding.id":          "platform",
	"ReviewEngineAnsweredFinding.kind":        "model-written",
	"ReviewEngineAnsweredFinding.filePath":    "model-written",
	"ReviewEngineAnsweredFinding.description": "model-written",
	"ReviewEngineAnsweredFinding.status":      "platform",
	"ReviewEngineAnsweredFinding.rebuttal":    "person-written",
	"ReviewEngineAnsweredFinding.retired":     "platform",

	"ReviewEngineFalsePositivePattern.reason": "person-written",

	"ReviewEngineArchDecision.pullRequest":           "platform",
	"ReviewEngineArchDecision.decision":              "model-written",
	"ReviewEngineArchDecision.rejectedAlternative":   "model-written",
	"ReviewEngineArchDecision.conventionConformance": "model-written",

	"ReviewEngineConventions.defaultBranch": "code host",
	"ReviewEngineConventions.files":         "repository content",
	"ReviewEngineBranch.ref":                "code host",
	"ReviewEngineBranch.sha":                "code host",

	"ReviewEngineConventionsFile.path":      "platform",
	"ReviewEngineConventionsFile.blobSha":   "code host",
	"ReviewEngineConventionsFile.content":   "repository content",
	"ReviewEngineConventionsFile.truncated": "platform",
}

// engineCredentialWords are the words no bundle property may carry in its
// name: the bundle never holds a credential, and a field named for one is
// where one would end up.
var engineCredentialWords = []string{"token", "bearer", "secret", "password", "credential", "key"}

// TestReviewEngineBundle_EveryFieldIsClassified walks every definition the
// bundle reaches and requires each property to be listed with the kind of
// data it carries, and none named for a credential. A listed property the
// schema no longer has fails too, so the list stays the schema's.
func TestReviewEngineBundle_EveryFieldIsClassified(t *testing.T) {
	defs := restDTOsDefs(t)
	reached := engineReachedDefs(t, defs, "ReviewEngineBundle")
	props := engineProperties(t, defs, reached)

	present := map[string]bool{}
	for _, prop := range props {
		present[prop] = true
		if _, ok := engineBundleFields[prop]; !ok {
			t.Errorf("%s is not classified: list it in engineBundleFields with the kind of data it carries", prop)
		}
		lower := strings.ToLower(prop)
		for _, w := range engineCredentialWords {
			if strings.Contains(lower, w) {
				t.Errorf("%s is named for a credential (%q): the bundle never carries one", prop, w)
			}
		}
	}
	for prop := range engineBundleFields {
		if !present[prop] {
			t.Errorf("%s is classified but the bundle's schema has no such property", prop)
		}
	}
}
