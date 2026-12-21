package verdictwire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/domain/reviewengine"
)

// MaxRunRecordRestBytes caps a run record beside its verdict member: the
// body's bytes less the verdict's.
const MaxRunRecordRestBytes = 64 << 10

// MaxRunRecordBytes caps a run record body (technical plan §26.4, D-15):
// the verdict cap and MaxRunRecordRestBytes for the rest of the record,
// each enforced on its own. The verdict part is capped again at
// MaxBodyBytes by Decode, so a run record never admits a payload the
// verdict endpoint would refuse.
const MaxRunRecordBytes = MaxBodyBytes + MaxRunRecordRestBytes

// ErrRunRecordMalformed wraps every failure to decode a run record: a body
// over a cap (*http.MaxBytesError), JSON that does not parse, a value the
// generated decoder refuses, a member named twice or in another case, or a
// record over MaxRunRecordRestBytes beside its verdict.
var ErrRunRecordMalformed = errors.New("malformed run record")

// DecodeRunRecord reads one run record body: at most MaxRunRecordBytes, a
// single JSON value decoded into the generated
// restdtos.PostReviewRunRecordRequest, which enforces the schema's required
// fields, enums and patterns. The verdict member's raw bytes are taken out
// as they are in the body and parsed by Decode, the verdict endpoint's one
// path, never through a re-encoding; the returned record carries that
// decoded verdict, and the raw bytes are returned beside it. A record or a
// pass that names one of its own members twice, or in another case, is
// refused (checkMemberKeys).
func DecodeRunRecord(r io.Reader) (restdtos.PostReviewRunRecordRequest, []byte, error) {
	var rec restdtos.PostReviewRunRecordRequest
	body, err := io.ReadAll(http.MaxBytesReader(nil, io.NopCloser(r), MaxRunRecordBytes))
	if err != nil {
		return rec, nil, fmt.Errorf("%w: %w", ErrRunRecordMalformed, err)
	}
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&rec); err != nil {
		return restdtos.PostReviewRunRecordRequest{}, nil, fmt.Errorf("%w: %w", ErrRunRecordMalformed, err)
	}
	if err := checkMemberKeys(body); err != nil {
		return restdtos.PostReviewRunRecordRequest{}, nil, err
	}
	var parts struct {
		Verdict json.RawMessage `json:"verdict"`
	}
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&parts); err != nil {
		return restdtos.PostReviewRunRecordRequest{}, nil, fmt.Errorf("%w: %w", ErrRunRecordMalformed, err)
	}
	if len(body)-len(parts.Verdict) > MaxRunRecordRestBytes {
		return restdtos.PostReviewRunRecordRequest{}, nil, fmt.Errorf("%w: the record beside its verdict is over %d bytes", ErrRunRecordMalformed, MaxRunRecordRestBytes)
	}
	verdict, err := Decode(bytes.NewReader(parts.Verdict))
	if err != nil {
		return restdtos.PostReviewRunRecordRequest{}, nil, fmt.Errorf("%w: verdict: %w", ErrRunRecordMalformed, err)
	}
	rec.Verdict = verdict
	return rec, []byte(parts.Verdict), nil
}

// recordMembers and passMembers are the members the contract names for a
// run record and for one of its passes.
var (
	recordMembers = []string{"checkedOutCommit", "engineDigest", "promptHashes", "passes", "verdict"}
	passMembers   = []string{"pass", "status", "reason", "model", "inputSha256", "inputFindings", "killed", "added"}
)

// checkMemberKeys refuses a record whose own object, or one of its passes,
// names a member twice, exactly or in another case, or names one of the
// contract's members in another case. encoding/json matches a member's name
// without regard to case and keeps the last one given, so either would let
// a member the schema refuses (additionalProperties: false) set a known
// field, and whoever reads the raw body would see another value than the
// one decoded. The verdict member's own object is left to Decode, read as
// the verdict endpoint reads it today; promptHashes' entries are unit
// names, not members. body has already decoded as one JSON value.
func checkMemberKeys(body []byte) error {
	members, err := objectMembers(body)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrRunRecordMalformed, err)
	}
	if err := checkKeys("the record", members, recordMembers); err != nil {
		return err
	}
	for _, m := range members {
		if m.key != "passes" {
			continue
		}
		var passes []json.RawMessage
		if err := json.Unmarshal(m.value, &passes); err != nil {
			return fmt.Errorf("%w: passes: %w", ErrRunRecordMalformed, err)
		}
		for i, p := range passes {
			pm, err := objectMembers(p)
			if err != nil {
				return fmt.Errorf("%w: passes[%d]: %w", ErrRunRecordMalformed, i, err)
			}
			if err := checkKeys(fmt.Sprintf("passes[%d]", i), pm, passMembers); err != nil {
				return err
			}
		}
	}
	return nil
}

type member struct {
	key   string
	value json.RawMessage
}

// objectMembers lists a JSON object's members in their order.
func objectMembers(data []byte) ([]member, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, errors.New("not an object")
	}
	var out []member
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := tok.(string)
		if !ok {
			return nil, errors.New("a member name that is not a string")
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		out = append(out, member{key: key, value: v})
	}
	return out, nil
}

// checkKeys refuses members naming one key twice under case folding, or
// naming one of known in another case. An error names the contract's own
// member name, never the host's spelling.
func checkKeys(where string, members []member, known []string) error {
	canonical := make(map[string]string, len(known))
	for _, k := range known {
		canonical[foldKey(k)] = k
	}
	seen := make(map[string]bool, len(members))
	for _, m := range members {
		f := foldKey(m.key)
		name, isKnown := canonical[f]
		if seen[f] {
			if isKnown {
				return fmt.Errorf("%w: %s names %q twice", ErrRunRecordMalformed, where, name)
			}
			return fmt.Errorf("%w: %s names a member twice", ErrRunRecordMalformed, where)
		}
		seen[f] = true
		if isKnown && name != m.key {
			return fmt.Errorf("%w: %s names %q in another case", ErrRunRecordMalformed, where, name)
		}
	}
	return nil
}

// foldKey maps each rune of s to the least rune of its simple case-folding
// orbit, so foldKey(a) == foldKey(b) exactly when strings.EqualFold(a, b),
// the equality encoding/json matches member names by.
func foldKey(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		least := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f < least {
				least = f
			}
		}
		b.WriteRune(least)
	}
	return b.String()
}

// ToRunRecord converts a decoded record, its verdict aside, into
// reviewengine.RunRecord, the one place this conversion happens. The
// verdict goes through ToVerdictInput.
func ToRunRecord(rec restdtos.PostReviewRunRecordRequest) reviewengine.RunRecord {
	out := reviewengine.RunRecord{
		CheckedOutCommit: rec.CheckedOutCommit,
		EngineDigest:     rec.EngineDigest,
		PromptHashes:     map[string]string(rec.PromptHashes),
		Passes:           make([]reviewengine.PassRecord, 0, len(rec.Passes)),
	}
	for _, p := range rec.Passes {
		out.Passes = append(out.Passes, reviewengine.PassRecord{
			Pass:          reviewengine.Pass(p.Pass),
			Status:        reviewengine.Status(p.Status),
			Reason:        (*string)(p.Reason),
			Model:         (*string)(p.Model),
			InputSha256:   (*string)(p.InputSha256),
			InputFindings: (*int)(p.InputFindings),
			Killed:        (*int)(p.Killed),
			Added:         (*int)(p.Added),
		})
	}
	return out
}

// RunRecordStatus is the HTTP status for a refusal of a run record, one
// table for every route that takes one: a malformed or invalid record 400,
// another commit or engine 409, a primary with no relayed call 422, an
// unread relay ledger 503 (retryable), anything else 500. A refusal of the
// payload by reviewpost.ValidateVerdictInput keeps the verdict endpoint's
// own 400. nil is 200.
func RunRecordStatus(err error) int {
	switch {
	case err == nil:
		return http.StatusOK
	case errors.Is(err, ErrRunRecordMalformed), errors.Is(err, reviewengine.ErrRunRecordInvalid):
		return http.StatusBadRequest
	case errors.Is(err, reviewengine.ErrRunRecordCommit), errors.Is(err, reviewengine.ErrRunRecordEngine):
		return http.StatusConflict
	case errors.Is(err, reviewengine.ErrPrimaryNotRelayed):
		return http.StatusUnprocessableEntity
	case errors.Is(err, reviewengine.ErrRelayUnread):
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}
