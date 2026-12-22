package requeststore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
)

// ReadState is what a read of a step's request found.
type ReadState string

const (
	// ReadStored is a request read whole, with its spans.
	ReadStored ReadState = "stored"
	// ReadNotStored is a request never stored; Reason says why.
	ReadNotStored ReadState = "not_stored"
	// ReadDeleted is a request stored, then deleted when a repository of
	// its session had the store turned off.
	ReadDeleted ReadState = "deleted"
	// ReadExpired is a request past its retention, 14 days after its turn
	// ended.
	ReadExpired ReadState = "expired"
	// ReadUnreadable is a request stored but not readable here; Reason
	// says why.
	ReadUnreadable ReadState = "unreadable"
)

// The reasons a read gives, beyond a write's StepState values.
const (
	// ReasonNotReceived is a storing turn's step for which no request came.
	ReasonNotReceived = "not_received"
	// ReasonNoKey is a read while NARVI_TRACE_KEY is unset.
	ReasonNoKey = "no_key"
	// ReasonKeyRotated is a request sealed under another key.
	ReasonKeyRotated = "key_rotated"
	// ReasonCorrupt is a sealed value that did not open, or bytes that do
	// not match their digests.
	ReasonCorrupt = "corrupt"
)

// Read is a step's stored request as read.
type Read struct {
	State  ReadState
	Reason string
	TurnID pgtype.UUID
	// Body and Spans are set when State is ReadStored.
	Body  []byte
	Spans []decisiontrace.RequestSpan
	// SHA256 is the request's, when stored.
	SHA256 string
	// ExpiresAt is when the request goes, once its turn has ended.
	ExpiresAt *time.Time
}

// Read reads stepID's request in sessionID: the bytes, reconstituted and
// checked against every digest, or the state that says why not. A
// request past its retention reads expired even before the sweep deletes
// it. It returns ErrStepNotFound for a step the session has no record of.
func (s *Service) Read(ctx context.Context, sessionID pgtype.UUID, stepID string) (Read, error) {
	row, err := s.store.GetStep(ctx, sessionID, stepID)
	if errors.Is(err, pgx.ErrNoRows) {
		return s.readWithoutRow(ctx, sessionID, stepID)
	}
	if err != nil {
		return Read{}, fmt.Errorf("requeststore: read a step: %w", err)
	}
	out := Read{TurnID: row.TurnID, ExpiresAt: s.expiry(row.TurnCompletedAt)}
	if s.expired(row.TurnCreatedAt, row.TurnCompletedAt) {
		out.State, out.ExpiresAt = ReadExpired, nil
		return out, nil
	}
	switch StepState(row.State) {
	case StepStored:
	case StepDeleted:
		out.State = ReadDeleted
		return out, nil
	default:
		out.State, out.Reason = ReadNotStored, row.State
		return out, nil
	}
	switch {
	case s.sealer == nil:
		out.State, out.Reason = ReadUnreadable, ReasonNoKey
		return out, nil
	case row.KeyID == nil || *row.KeyID != s.sealer.KeyID():
		out.State, out.Reason = ReadUnreadable, ReasonKeyRotated
		return out, nil
	}
	layout, err := s.sealer.OpenLayout(sessionID.Bytes, row.TurnID.Bytes, stepID, row.Nonce, row.Sealed)
	if err != nil {
		out.State, out.Reason = ReadUnreadable, ReasonCorrupt
		return out, nil
	}
	body, err := s.reconstitute(ctx, row.TurnID, layout)
	switch {
	case errors.Is(err, decisiontrace.ErrSegmentMissing):
		out.State, out.Reason = ReadNotStored, string(StepIncomplete)
		return out, nil
	case errors.Is(err, decisiontrace.ErrRequestCorrupt), errors.Is(err, ErrUnreadable):
		out.State, out.Reason = ReadUnreadable, ReasonCorrupt
		return out, nil
	case err != nil:
		return Read{}, err
	}
	out.State, out.Body, out.Spans, out.SHA256 = ReadStored, body, layout.Spans(), layout.SHA256
	return out, nil
}

// readWithoutRow reads a step that has no request row: from its manifest's
// turn, not stored (the turn did not store, or nothing came), or expired.
func (s *Service) readWithoutRow(ctx context.Context, sessionID pgtype.UUID, stepID string) (Read, error) {
	m, err := s.store.GetManifestTurn(ctx, sessionID, stepID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Read{}, ErrStepNotFound
	}
	if err != nil {
		return Read{}, fmt.Errorf("requeststore: read a step's manifest: %w", err)
	}
	out := Read{TurnID: m.TurnID, State: ReadNotStored}
	switch {
	case !m.RequestStore:
		out.Reason = string(StepStoreOff)
	case s.expired(m.TurnCreatedAt, m.TurnCompletedAt):
		out.State = ReadExpired
	default:
		out.Reason = ReasonNotReceived
		out.ExpiresAt = s.expiry(m.TurnCompletedAt)
	}
	return out, nil
}

// reconstitute reads and opens every chunk of layout's segments and
// concatenates the parts.
func (s *Service) reconstitute(ctx context.Context, turnID pgtype.UUID, layout decisiontrace.RequestLayout) ([]byte, error) {
	bySHA := make(map[string]string, len(layout.Parts))
	digests := make([]string, 0, len(layout.Parts))
	for _, p := range layout.Parts {
		if _, seen := bySHA[p.SHA256]; !seen {
			d := s.sealer.Digest(p.SHA256)
			bySHA[p.SHA256] = d
			digests = append(digests, d)
		}
	}
	rows, err := s.store.ListChunks(ctx, turnID, digests)
	if err != nil {
		return nil, fmt.Errorf("requeststore: list the turn's chunks: %w", err)
	}
	segments, err := s.openSegments(turnID, rows)
	if err != nil {
		return nil, err
	}
	return decisiontrace.Reconstitute(layout, func(sha string) ([]byte, bool) {
		data, ok := segments[bySHA[sha]]
		return data, ok
	})
}

// openSegments opens rows, ordered by digest then chunk, into each whole
// segment's bytes by digest. A segment whose chunks are not all held, in
// order, under one count, is left out, and reads as missing.
func (s *Service) openSegments(turnID pgtype.UUID, rows []sqlcgen.ListTurnRequestChunksRow) (map[string][]byte, error) {
	type partial struct {
		data   []byte
		next   int32
		chunks int32
		broken bool
	}
	parts := make(map[string]*partial)
	for _, r := range rows {
		p := parts[r.Digest]
		if p == nil {
			p = &partial{chunks: r.Chunks}
			parts[r.Digest] = p
		}
		if p.broken {
			continue
		}
		if r.Chunk != p.next || r.Chunks != p.chunks {
			p.broken = true
			continue
		}
		if r.KeyID != s.sealer.KeyID() {
			return nil, ErrUnreadable
		}
		data, err := s.sealer.OpenChunk(turnID.Bytes, r.Digest, r.Chunk, r.Chunks, r.Nonce, r.Ciphertext)
		if err != nil {
			return nil, err
		}
		p.data = append(p.data, data...)
		p.next++
	}
	segments := make(map[string][]byte, len(parts))
	for d, p := range parts {
		if !p.broken && p.next == p.chunks {
			segments[d] = p.data
		}
	}
	return segments, nil
}

// expired reports whether a turn created at created and ended at completed
// (when it did) is past its retention now.
func (s *Service) expired(created, completed pgtype.Timestamptz) bool {
	end := created.Time
	if completed.Valid {
		end = completed.Time
	}
	return !s.now().Before(end.Add(s.retention))
}

// expiry is when a request of a turn that ended at completed goes; nil
// while the turn has not ended.
func (s *Service) expiry(completed pgtype.Timestamptz) *time.Time {
	if !completed.Valid {
		return nil
	}
	at := completed.Time.Add(s.retention)
	return &at
}

// lowerRepo is a repository's name as the store compares it.
func lowerRepo(repoFullName string) string { return strings.ToLower(repoFullName) }
