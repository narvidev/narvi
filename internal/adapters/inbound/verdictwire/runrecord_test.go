package verdictwire_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/inbound/verdictwire"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewengine"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

const (
	recHead   = "0123456789abcdef0123456789abcdef01234567"
	recHex64  = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	recDigest = "sha256:" + recHex64
)

// recordAround is a run record's text with payload spliced in as its
// verdict, as bytes, never re-marshalled.
func recordAround(passes string, payload []byte) []byte {
	head := `{"checkedOutCommit":"` + recHead + `","engineDigest":"` + recDigest +
		`","promptHashes":{"instruction-light":"` + recDigest + `"},"passes":` + passes + `,"verdict":`
	out := make([]byte, 0, len(head)+len(payload)+1)
	out = append(out, head...)
	out = append(out, payload...)
	return append(out, '}')
}

const primaryOnly = `[{"pass":"primary","status":"ran"}]`

func TestDecodeRunRecord(t *testing.T) {
	bigSummary := func(n int) []byte {
		return []byte(strings.Replace(happyBody, `"Looks good overall, one minor nit below."`, `"`+strings.Repeat("a", n)+`"`, 1))
	}
	tests := []struct {
		name     string
		body     []byte
		capLimit int64 // for a body over a cap: the cap that refuses it
	}{
		{name: "a record and its verdict", body: recordAround(primaryOnly, []byte(happyBody))},
		{name: "not JSON", body: []byte(`{"checkedOutCommit":`)},
		{name: "no commit", body: bytes.Replace(recordAround(primaryOnly, []byte(happyBody)), []byte(`"checkedOutCommit":"`+recHead+`",`), nil, 1)},
		{name: "a 39-character commit", body: bytes.Replace(recordAround(primaryOnly, []byte(happyBody)), []byte(recHead), []byte(recHead[:39]), 1)},
		{name: "a status a host never posts", body: recordAround(`[{"pass":"primary","status":"not_run"}]`, []byte(happyBody))},
		{name: "an unknown pass", body: recordAround(`[{"pass":"lint","status":"ran"}]`, []byte(happyBody))},
		{name: "a verdict without its summary", body: recordAround(primaryOnly, []byte(strings.Replace(happyBody, `"summary": "Looks good overall, one minor nit below.",`, "", 1)))},
		{name: "a record over its cap", body: recordAround(primaryOnly, bigSummary(verdictwire.MaxRunRecordBytes)), capLimit: verdictwire.MaxRunRecordBytes},
		{name: "a verdict over its cap in a record under the record's", body: recordAround(primaryOnly, bigSummary(verdictwire.MaxBodyBytes)), capLimit: verdictwire.MaxBodyBytes},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.capLimit == verdictwire.MaxBodyBytes && len(tt.body) > verdictwire.MaxRunRecordBytes {
				t.Fatalf("the fixture is %d bytes, over the record's cap: it would not reach the verdict's", len(tt.body))
			}
			rec, raw, err := verdictwire.DecodeRunRecord(bytes.NewReader(tt.body))
			if tt.name == "a record and its verdict" {
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(raw, bytes.TrimSpace([]byte(happyBody))) {
					t.Fatalf("the verdict's bytes changed:\n got: %s", raw)
				}
				if rec.CheckedOutCommit != recHead || rec.EngineDigest != recDigest || len(rec.Passes) != 1 || rec.Verdict.Summary != "Looks good overall, one minor nit below." {
					t.Fatalf("got %+v", rec)
				}
				return
			}
			if !errors.Is(err, verdictwire.ErrRunRecordMalformed) {
				t.Fatalf("got %v, want ErrRunRecordMalformed", err)
			}
			if got := verdictwire.RunRecordStatus(err); got != http.StatusBadRequest {
				t.Fatalf("got status %d, want 400", got)
			}
			if raw != nil {
				t.Fatalf("got verdict bytes on a refusal: %d bytes", len(raw))
			}
			if tt.capLimit != 0 {
				var tooBig *http.MaxBytesError
				if !errors.As(err, &tooBig) || tooBig.Limit != tt.capLimit {
					t.Fatalf("got %v, want the cap of %d bytes to refuse it", err, tt.capLimit)
				}
			}
		})
	}
}

// TestRunRecord_VerdictPartIsByteCompatible pins, through DecodeRunRecord,
// that today's verdict request is a byte-compatible part of the run record
// (technical plan §26.4, D-15): each recorded verdict and each payload of
// this package's tests is spliced as bytes into a record; the verdict bytes
// DecodeRunRecord returns are the payload's, and the request and the input
// it gives are the ones Decode and ToVerdictInput give the payload alone.
// fullBody's spacing and key order are not Go's, so a re-encoding shows.
func TestRunRecord_VerdictPartIsByteCompatible(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "..", "..", "evals", "recorded", "*", "verdict.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no evals/recorded/*/verdict.json: the check would read nothing")
	}
	payloads := map[string][]byte{"happyBody": []byte(happyBody), "fullBody": []byte(fullBody)}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		payloads[filepath.Base(filepath.Dir(f))] = raw
	}
	for name, payload := range payloads {
		t.Run(name, func(t *testing.T) {
			rec, raw, err := verdictwire.DecodeRunRecord(bytes.NewReader(recordAround(primaryOnly, payload)))
			if err != nil {
				t.Fatalf("decode the record: %v", err)
			}
			if !bytes.Equal(raw, bytes.TrimSpace(payload)) {
				t.Fatalf("the verdict's bytes changed:\n got: %s\nwant: %s", raw, bytes.TrimSpace(payload))
			}
			alone, err := verdictwire.Decode(bytes.NewReader(payload))
			if err != nil {
				t.Fatalf("decode the payload alone: %v", err)
			}
			if !reflect.DeepEqual(rec.Verdict, alone) {
				t.Fatalf("the decoded requests differ:\nrecord: %#v\n alone: %#v", rec.Verdict, alone)
			}
			facts := verdictwire.ServerFacts{ReviewDepth: reviewtriage.DepthDeep, SourceInstructed: true, SeverityRubric: 1}
			if a, b := verdictwire.ToVerdictInput(rec.Verdict, facts), verdictwire.ToVerdictInput(alone, facts); !reflect.DeepEqual(a, b) {
				t.Fatalf("the verdict inputs differ:\nrecord: %#v\n alone: %#v", a, b)
			}
		})
	}
}

func TestToRunRecord(t *testing.T) {
	in := restdtos.PostReviewRunRecordRequest{
		CheckedOutCommit: recHead,
		EngineDigest:     recDigest,
		PromptHashes:     restdtos.PostReviewRunRecordRequestPromptHashes{"instruction-deep": recDigest},
		Passes: []restdtos.ReviewRunPass{
			{Pass: "primary", Status: "ran", Model: ptr("claude-opus-5"), InputSha256: ptr(recHex64)},
			{Pass: "counter_review", Status: "ran", InputFindings: ptr(3), Killed: ptr(1), Added: ptr(2)},
			{Pass: "synthesis", Status: "failed", Reason: ptr("model_error")},
		},
	}
	want := reviewengine.RunRecord{
		CheckedOutCommit: recHead,
		EngineDigest:     recDigest,
		PromptHashes:     map[string]string{"instruction-deep": recDigest},
		Passes: []reviewengine.PassRecord{
			{Pass: reviewengine.PassPrimary, Status: reviewengine.StatusRan, Model: ptr("claude-opus-5"), InputSha256: ptr(recHex64)},
			{Pass: reviewengine.PassCounterReview, Status: reviewengine.StatusRan, InputFindings: ptr(3), Killed: ptr(1), Added: ptr(2)},
			{Pass: reviewengine.PassSynthesis, Status: reviewengine.StatusFailed, Reason: ptr("model_error")},
		},
	}
	if got := verdictwire.ToRunRecord(in); !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %#v\nwant %#v", got, want)
	}
}

func TestRunRecordStatus(t *testing.T) {
	tests := []struct {
		err  error
		want int
	}{
		{nil, http.StatusOK},
		{fmt.Errorf("%w: x", verdictwire.ErrRunRecordMalformed), http.StatusBadRequest},
		{fmt.Errorf("%w: passes: empty", reviewengine.ErrRunRecordInvalid), http.StatusBadRequest},
		{fmt.Errorf("%w: other", reviewengine.ErrRunRecordCommit), http.StatusConflict},
		{fmt.Errorf("%w: other", reviewengine.ErrRunRecordEngine), http.StatusConflict},
		{reviewengine.ErrPrimaryNotRelayed, http.StatusUnprocessableEntity},
		{reviewengine.ErrRelayUnread, http.StatusServiceUnavailable},
		{fmt.Errorf("wrapped: %w", reviewengine.ErrRelayUnread), http.StatusServiceUnavailable},
		{errors.New("anything else"), http.StatusInternalServerError},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprint(tt.err), func(t *testing.T) {
			if got := verdictwire.RunRecordStatus(tt.err); got != tt.want {
				t.Fatalf("got %d, want %d", got, tt.want)
			}
		})
	}
}

// TestRunRecord_ClassComputedNeverRead pins that a run record never carries
// the class: a record proposing auto, with a shippable key on the record
// and on its verdict, and an open high finding, is read and built into a
// class that is not auto. Nothing decodes the key; BuildVerdict computes
// the class.
func TestRunRecord_ClassComputedNeverRead(t *testing.T) {
	payload := strings.Replace(happyBody, `"riskLevel": "low",`, `"riskLevel": "high", "shippable": "auto",`, 1)
	payload = strings.Replace(payload, `"factCheck": "done",`, `"factCheck": "done", "findings": [{"severity": "high", "filePath": "a.go", "line": 3, "description": "x", "source": "primary"}],`, 1)
	passes := `[{"pass":"primary","status":"ran"},{"pass":"fact_check","status":"ran","inputFindings":1,"killed":0},{"pass":"synthesis","status":"ran"}]`
	body := bytes.Replace(recordAround(passes, []byte(payload)), []byte(`{"checkedOutCommit"`), []byte(`{"shippable":"auto","checkedOutCommit"`), 1)

	rec, _, err := verdictwire.DecodeRunRecord(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if rec.Verdict.ProposedShippable != "auto" {
		t.Fatalf("the fixture must propose auto, got %q", rec.Verdict.ProposedShippable)
	}
	in := verdictwire.ToVerdictInput(rec.Verdict, verdictwire.ServerFacts{ReviewDepth: reviewtriage.DepthLight, SourceInstructed: true})
	ledger := reviewengine.RelayLedger{Read: true, Calls: map[reviewengine.Pass]int{reviewengine.PassPrimary: 1, reviewengine.PassFactCheck: 1, reviewengine.PassSynthesis: 1}}
	reading, err := reviewengine.ReadRunRecord(verdictwire.ToRunRecord(rec), in, reviewengine.AttemptFacts{Head: recHead}, ledger)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	in.CounterReviewCorroborated = reading.CounterReviewCorroborated
	in.AdditionsTrace = reading.AdditionsTrace
	in.OpenFindings = review.OpenFindings{Known: true, High: 1}
	verdict, _ := reviewpost.BuildVerdict(in)
	v := verdict.Shippable
	if v == review.ShippableAuto || v == "" {
		t.Fatalf("got class %q, want a class above auto computed from the payload", v)
	}
}

// TestRunRecordVocabularyMatchesTheContract pins reviewengine's pass and
// status lists to the contract's enums, and its reasons to the ones the
// contract's description names, so a value added to the contract is
// added to the reading in the same change.
func TestRunRecordVocabularyMatchesTheContract(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "contracts", "rest", "v1", "dtos.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Defs map[string]struct {
			Properties map[string]struct {
				Enum        []string `json:"enum"`
				Description string   `json:"description"`
			} `json:"properties"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	props := schema.Defs["ReviewRunPass"].Properties

	var passes []string
	for _, p := range reviewengine.Passes() {
		passes = append(passes, string(p))
	}
	if !slices.Equal(passes, props["pass"].Enum) {
		t.Fatalf("passes: reviewengine %v, contract %v", passes, props["pass"].Enum)
	}
	statuses := []string{string(reviewengine.StatusRan), string(reviewengine.StatusSkipped), string(reviewengine.StatusFailed)}
	if !slices.Equal(statuses, props["status"].Enum) {
		t.Fatalf("statuses: reviewengine %v, contract %v", statuses, props["status"].Enum)
	}
	if slices.Contains(props["status"].Enum, string(reviewengine.NotRun)) {
		t.Fatal("the contract lets a host post not_run")
	}
	for _, r := range reviewengine.Reasons() {
		if !strings.Contains(props["reason"].Description, string(r)+" (") {
			t.Fatalf("reason %q is not named in the contract's description", r)
		}
	}
}

// TestDecodeRunRecord_RefusesAMemberNamedTwiceOrInAnotherCase pins that a
// record or a pass naming one of its own members twice, or in another case,
// is refused: encoding/json matches names without regard to case and keeps
// the last, so either would set a known field from a member the schema
// refuses. The verdict's own object is read by Decode, as today.
func TestDecodeRunRecord_RefusesAMemberNamedTwiceOrInAnotherCase(t *testing.T) {
	envelope := func(members string) []byte {
		return []byte(`{"checkedOutCommit":"` + recHead + `","engineDigest":"` + recDigest + `","promptHashes":{},` + members + `}`)
	}
	verdict := `"verdict":` + happyBody
	tests := []struct {
		name    string
		body    []byte
		refused string // "" when the record is accepted
	}{
		{name: "a pass's status in another case after it", body: recordAround(`[{"pass":"primary","status":"ran"},{"pass":"synthesis","status":"skipped","reason":"budget","Status":"ran","Reason":null}]`, []byte(happyBody)), refused: `passes[1] names "status" twice`},
		{name: "a pass's reason in another case, alone", body: recordAround(`[{"pass":"primary","status":"ran"},{"pass":"synthesis","status":"skipped","Reason":"budget"}]`, []byte(happyBody)), refused: `passes[1] names "reason" in another case`},
		{name: "a pass's killed spelled with the Kelvin sign", body: recordAround(`[{"pass":"primary","status":"ran"},{"pass":"fact_check","status":"ran","inputFindings":1,"`+"K"+`illed":0}]`, []byte(happyBody)), refused: `passes[1] names "killed" in another case`},
		{name: "a pass's status spelled with the long s, after it", body: recordAround(`[{"pass":"primary","status":"ran","`+"\u017f"+`tatus":"failed"}]`, []byte(happyBody)), refused: `passes[0] names "status" twice`},
		{name: "a pass's status twice", body: recordAround(`[{"pass":"primary","status":"failed","status":"ran"}]`, []byte(happyBody)), refused: `passes[0] names "status" twice`},
		{name: "the verdict in another case after it", body: envelope(`"passes":` + primaryOnly + `,` + verdict + `,"Verdict":` + happyBody), refused: `the record names "verdict" twice`},
		{name: "the engine digest twice", body: envelope(`"engineDigest":"` + recDigest + `","passes":` + primaryOnly + `,` + verdict), refused: `the record names "engineDigest" twice`},
		{name: "an unknown member twice", body: envelope(`"shippable":"auto","passes":` + primaryOnly + `,` + verdict + `,"shippable":"auto"`), refused: "the record names a member twice"},
		{name: "an unknown member in two cases", body: envelope(`"Shippable":"auto","passes":` + primaryOnly + `,` + verdict + `,"shippable":"auto"`), refused: "the record names a member twice"},
		{name: "an unknown member once", body: envelope(`"shippable":"auto","passes":` + primaryOnly + `,` + verdict)},
		{name: "a member twice inside the verdict, read by Decode as today", body: recordAround(primaryOnly, []byte(strings.Replace(happyBody, `"summary": "Looks good overall, one minor nit below.",`, `"summary": "first", "summary": "second",`, 1)))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec, _, err := verdictwire.DecodeRunRecord(bytes.NewReader(tt.body))
			if tt.refused == "" {
				if err != nil {
					t.Fatalf("got %v, want the record accepted", err)
				}
				if strings.Contains(tt.name, "inside the verdict") && rec.Verdict.Summary != "second" {
					t.Fatalf("got summary %q, want the last one, as Decode reads it", rec.Verdict.Summary)
				}
				return
			}
			if !errors.Is(err, verdictwire.ErrRunRecordMalformed) || !strings.Contains(err.Error(), tt.refused) {
				t.Fatalf("got %v, want ErrRunRecordMalformed naming %q", err, tt.refused)
			}
			if got := verdictwire.RunRecordStatus(err); got != http.StatusBadRequest {
				t.Fatalf("got status %d, want 400", got)
			}
		})
	}
}

// TestDecodeRunRecord_BoundsTheRecordBesideItsVerdict pins that the record
// beside its verdict member is capped on its own: with a small verdict, a
// record at MaxRunRecordRestBytes beside it is read, one byte more is not.
func TestDecodeRunRecord_BoundsTheRecordBesideItsVerdict(t *testing.T) {
	if verdictwire.MaxRunRecordRestBytes != 64<<10 {
		t.Fatalf("MaxRunRecordRestBytes is %d, want 64 KiB, the bound docs/DECISIONS.md states", verdictwire.MaxRunRecordRestBytes)
	}
	withPad := func(n int) []byte {
		head := `{"pad":"` + strings.Repeat("p", n) + `","checkedOutCommit":"` + recHead + `","engineDigest":"` + recDigest +
			`","promptHashes":{},"passes":` + primaryOnly + `,"verdict":`
		return []byte(head + happyBody + `}`)
	}
	rest := func(body []byte) int { return len(body) - len(bytes.TrimSpace([]byte(happyBody))) }
	base := withPad(0)
	atCap := withPad(verdictwire.MaxRunRecordRestBytes - rest(base))
	if got := rest(atCap); got != verdictwire.MaxRunRecordRestBytes {
		t.Fatalf("the fixture's rest is %d bytes, want %d", got, verdictwire.MaxRunRecordRestBytes)
	}
	if _, _, err := verdictwire.DecodeRunRecord(bytes.NewReader(atCap)); err != nil {
		t.Fatalf("at the cap: got %v, want the record read", err)
	}
	over := withPad(verdictwire.MaxRunRecordRestBytes - rest(base) + 1)
	_, _, err := verdictwire.DecodeRunRecord(bytes.NewReader(over))
	if !errors.Is(err, verdictwire.ErrRunRecordMalformed) || !strings.Contains(err.Error(), "beside its verdict") {
		t.Fatalf("one byte over: got %v, want ErrRunRecordMalformed for the record beside its verdict", err)
	}
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		t.Fatalf("one byte over: refused by the body cap (%d), not by the cap beside the verdict", tooBig.Limit)
	}
}
