package verdictwire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/domain/reviewengine"
)

// MaxRunRecordBytes caps a run record body (technical plan §26.4, D-15):
// the verdict cap and 64 KiB for the rest of the record. The verdict part
// is capped again at MaxBodyBytes by Decode, so a run record never admits
// a payload the verdict endpoint would refuse.
const MaxRunRecordBytes = MaxBodyBytes + 64<<10

// ErrRunRecordMalformed wraps every failure to decode a run record: a body
// over a cap (*http.MaxBytesError), JSON that does not parse, or a value
// the generated decoder refuses.
var ErrRunRecordMalformed = errors.New("malformed run record")

// DecodeRunRecord reads one run record body: at most MaxRunRecordBytes, a
// single JSON value decoded into the generated
// restdtos.PostReviewRunRecordRequest, which enforces the schema's required
// fields, enums and patterns. The verdict member's raw bytes are taken out
// as they are in the body and parsed by Decode, the verdict endpoint's one
// path, never through a re-encoding; the returned record carries that
// decoded verdict, and the raw bytes are returned beside it.
func DecodeRunRecord(r io.Reader) (restdtos.PostReviewRunRecordRequest, []byte, error) {
	var rec restdtos.PostReviewRunRecordRequest
	body, err := io.ReadAll(http.MaxBytesReader(nil, io.NopCloser(r), MaxRunRecordBytes))
	if err != nil {
		return rec, nil, fmt.Errorf("%w: %w", ErrRunRecordMalformed, err)
	}
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&rec); err != nil {
		return restdtos.PostReviewRunRecordRequest{}, nil, fmt.Errorf("%w: %w", ErrRunRecordMalformed, err)
	}
	var parts struct {
		Verdict json.RawMessage `json:"verdict"`
	}
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&parts); err != nil {
		return restdtos.PostReviewRunRecordRequest{}, nil, fmt.Errorf("%w: %w", ErrRunRecordMalformed, err)
	}
	verdict, err := Decode(bytes.NewReader(parts.Verdict))
	if err != nil {
		return restdtos.PostReviewRunRecordRequest{}, nil, fmt.Errorf("%w: verdict: %w", ErrRunRecordMalformed, err)
	}
	rec.Verdict = verdict
	return rec, []byte(parts.Verdict), nil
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
