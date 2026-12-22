package requeststore

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/auditlog"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
	"github.com/narvidev/narvi/internal/platform"
)

// The audit row of a repository's opt-in written or withdrawn.
const (
	// AuditActionSet is its action.
	AuditActionSet = "request_store.set"
	// AuditResourceTypeRepo is its resource type: the repository.
	AuditResourceTypeRepo = "repo"
)

// ErrNoTraceKey is returned when the store is turned on while
// NARVI_TRACE_KEY is unset: nothing could be encrypted.
var ErrNoTraceKey = errors.New("requeststore: NARVI_TRACE_KEY is unset")

// ErrStepNotFound is returned by Read for a step with neither a manifest
// nor a stored request in the session.
var ErrStepNotFound = errors.New("requeststore: no such step")

// Service is the request store (technical plan §52.4). Its writes take
// their locks in one order: the session's (FOR KEY SHARE, a step's write
// only), then a repository's opt-in, then the turn's row. A session's
// actor locks the session before it writes the session's turns, and a
// write that turns a repository off locks the repository before it
// touches any turn's rows, so none of them waits on a store write in a
// cycle; and once a repository is off, a write for a turn that stored
// under it stores nothing.
//
// Each write runs in a transaction of its own. Never call one while
// holding the session's lock or a turn's row (inside the actor's
// transaction): it would wait on its caller's own transaction, a wait the
// database cannot see as a deadlock, until the context ends.
type Service struct {
	pool      *pgxpool.Pool
	store     *postgres.RequestStore
	audit     *postgres.AuditLogStore
	sealer    *Sealer
	now       func() time.Time
	retention time.Duration
}

// New builds the Service. sealer is nil when NARVI_TRACE_KEY is unset: the
// store then cannot be turned on, and nothing is stored or read.
func New(pool *pgxpool.Pool, store *postgres.RequestStore, audit *postgres.AuditLogStore, sealer *Sealer, timeouts platform.Timeouts, now func() time.Time) *Service {
	return &Service{pool: pool, store: store, audit: audit, sealer: sealer, now: now, retention: timeouts.RequestStoreRetention}
}

// Change is what SetEnabled did.
type Change struct {
	Enabled         bool
	Previous        bool
	SegmentsDeleted int64
	StepsDeleted    int64
}

// SetEnabled writes repoFullName's opt-in, by actor, with its audit row, in
// one transaction. Turning it on is refused with ErrNoTraceKey while
// NARVI_TRACE_KEY is unset; turning it off deletes, in the same
// transaction, the segments of every turn that stored under the
// repository and marks its stored steps deleted. No influence measure
// exists yet to cancel (§52.5).
func (s *Service) SetEnabled(ctx context.Context, actor pgtype.UUID, repoFullName string, enabled bool) (Change, error) {
	if enabled && s.sealer == nil {
		return Change{}, ErrNoTraceKey
	}
	var change Change
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		store := s.store.WithTx(tx)
		previous, err := store.SetRepoEnabled(ctx, repoFullName, enabled)
		if err != nil {
			return fmt.Errorf("requeststore: write the opt-in: %w", err)
		}
		change = Change{Enabled: enabled, Previous: previous}
		if !enabled {
			if change.SegmentsDeleted, change.StepsDeleted, err = store.DeleteRepo(ctx, lowerRepo(repoFullName)); err != nil {
				return fmt.Errorf("requeststore: delete the repository's requests: %w", err)
			}
		}
		return auditlog.Record(ctx, s.audit.WithTx(tx), actor, AuditActionSet, AuditResourceTypeRepo, repoFullName, map[string]any{
			"enabled":         enabled,
			"previous":        previous,
			"segmentsDeleted": change.SegmentsDeleted,
			"stepsDeleted":    change.StepsDeleted,
		})
	})
	return change, err
}

// DecideTurn decides, at a dispatch of turnID, whether it stores its
// steps' requests: only when a key is configured, the session holds at
// least one repository, and every one of them (repos, owner/repo in any
// case) has the store on. A turn that stores records it, once, with the
// repositories it read; it returns whether this dispatch's prompt asks the
// agent to store.
//
// A dispatch that finds no key, no repository, or one repository off
// writes nothing and takes no lock: two plain reads, the turn's and the
// settings' (none without a key), so nothing a session runs changes while
// its store is off. The turn then stays undecided (request_store false,
// its repositories NULL) and a later dispatch of it (a re-send to a new
// gen) decides again. Only when every repository reads on does it lock
// their settings and, if they are still all on, record the decision.
//
// A later dispatch of a turn that recorded its decision reads it back
// while its repositories are the ones it was decided under. When the
// session's have changed since (a review session moved to its pull
// request's base repository), the turn stores no longer, whatever the new
// ones say: they were never what it was decided under, so turning one of
// them off would neither stop nor delete anything of it. What it stored
// stays recorded under the repositories it was decided under, and goes
// when one of those is turned off.
func (s *Service) DecideTurn(ctx context.Context, turnID pgtype.UUID, repos []string) (bool, error) {
	if s.sealer == nil {
		return false, nil
	}
	repos = normaliseRepos(repos)
	turn, err := s.store.GetTurn(ctx, turnID)
	if err != nil {
		return false, fmt.Errorf("requeststore: read the turn's decision: %w", err)
	}
	if turn.RequestStoreRepos != nil && !slices.Equal(turn.RequestStoreRepos, repos) {
		if !turn.RequestStore {
			return false, nil
		}
		if err := s.store.StopTurn(ctx, turnID); err != nil {
			return false, fmt.Errorf("requeststore: stop the turn's storing: %w", err)
		}
		return false, nil
	}
	if len(repos) == 0 {
		return false, nil
	}
	enabled, err := s.store.ReadRepos(ctx, repos)
	if err != nil {
		return false, fmt.Errorf("requeststore: read the opt-ins: %w", err)
	}
	if !allOn(repos, enabled) {
		return false, nil
	}
	if turn.RequestStoreRepos != nil {
		return turn.RequestStore, nil
	}
	var decision bool
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		store := s.store.WithTx(tx)
		enabled, err := store.LockRepos(ctx, repos)
		if err != nil {
			return fmt.Errorf("requeststore: read the opt-ins: %w", err)
		}
		// One turned off since the first look: nothing recorded either.
		if !allOn(repos, enabled) {
			return nil
		}
		n, err := store.SetTurnDecision(ctx, turnID, true, repos)
		if err != nil {
			return fmt.Errorf("requeststore: record the turn's decision: %w", err)
		}
		// No row: decided by another since the first look, which this
		// session's one actor never does; not storing is the safe answer.
		decision = n == 1
		return nil
	})
	return decision && err == nil, err
}

// TurnStores reads the decision an earlier dispatch of turnID recorded,
// deciding and writing nothing: whether the turn stores, under repos, with
// every one of them still on. A prompt sent again to the gen it was
// already sent to reads it: the turn may be running there since its first
// send, so a repository turned on after that send never makes it store.
func (s *Service) TurnStores(ctx context.Context, turnID pgtype.UUID, repos []string) (bool, error) {
	if s.sealer == nil {
		return false, nil
	}
	turn, err := s.store.GetTurn(ctx, turnID)
	if err != nil {
		return false, fmt.Errorf("requeststore: read the turn's decision: %w", err)
	}
	if !turn.RequestStore || !slices.Equal(turn.RequestStoreRepos, normaliseRepos(repos)) {
		return false, nil
	}
	enabled, err := s.store.ReadRepos(ctx, turn.RequestStoreRepos)
	if err != nil {
		return false, fmt.Errorf("requeststore: read the opt-ins: %w", err)
	}
	return allOn(turn.RequestStoreRepos, enabled), nil
}

// ChunkOutcome is what WriteChunk did with a chunk.
type ChunkOutcome string

const (
	// ChunkStored is a chunk stored and charged.
	ChunkStored ChunkOutcome = "stored"
	// ChunkDuplicate is a chunk already held: nothing written or charged.
	ChunkDuplicate ChunkOutcome = "duplicate"
	// ChunkNotStoring is a chunk of a turn that does not store now.
	ChunkNotStoring ChunkOutcome = "not_storing"
	// ChunkTurnBudget is a chunk past the turn's bound.
	ChunkTurnBudget ChunkOutcome = "turn_budget"
)

// ErrInvalidChunk is returned for a chunk whose fields are out of shape.
var ErrInvalidChunk = errors.New("requeststore: invalid chunk")

var sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// maxChunksPerSegment bounds a segment's chunk count: a turn's bound in
// chunks of the largest size, rounded up.
const maxChunksPerSegment = platform.MaxTurnRequestStoreBytes/platform.MaxRequestSegmentChunkBytes + 1

// WriteChunk stores chunk of chunks of the segment whose bytes hash to
// sha256Hex, for turnID, once: encrypted, under the segment's HMAC, and
// charged against the turn's bound with RequestStoreChunkChargeBytes more.
// Nothing is stored for a turn that does not store, once one of its
// repositories is off, or past the turn's bound.
func (s *Service) WriteChunk(ctx context.Context, turnID pgtype.UUID, sha256Hex string, chunk, chunks int32, data []byte) (ChunkOutcome, error) {
	switch {
	case !sha256Pattern.MatchString(sha256Hex),
		chunks < 1, chunks > maxChunksPerSegment, chunk < 0, chunk >= chunks,
		len(data) == 0, len(data) > platform.MaxRequestSegmentChunkBytes:
		return "", ErrInvalidChunk
	}
	if s.sealer == nil {
		return ChunkNotStoring, nil
	}
	outcome := ChunkNotStoring
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		store := s.store.WithTx(tx)
		storing, err := s.storing(ctx, store, turnID)
		if err != nil || !storing {
			return err
		}
		stored, err := store.LockTurnBytes(ctx, turnID)
		if err != nil {
			return fmt.Errorf("requeststore: lock the turn: %w", err)
		}
		charge := int64(len(data)) + platform.RequestStoreChunkChargeBytes
		if stored+charge > platform.MaxTurnRequestStoreBytes {
			outcome = ChunkTurnBudget
			return nil
		}
		digest := s.sealer.Digest(sha256Hex)
		nonce, ciphertext, err := s.sealer.SealChunk(turnID.Bytes, digest, chunk, chunks, data)
		if err != nil {
			return err
		}
		n, err := store.InsertChunk(ctx, sqlcgen.InsertTurnRequestChunkParams{
			TurnID: turnID, Digest: digest, Chunk: chunk, Chunks: chunks, KeyID: s.sealer.KeyID(),
			Nonce: nonce, Ciphertext: ciphertext, Bytes: int32(len(data)),
		})
		if err != nil {
			return fmt.Errorf("requeststore: insert a chunk: %w", err)
		}
		if n == 0 {
			outcome = ChunkDuplicate
			return nil
		}
		if err := store.AddTurnBytes(ctx, turnID, charge); err != nil {
			return fmt.Errorf("requeststore: charge the turn: %w", err)
		}
		outcome = ChunkStored
		return nil
	})
	return outcome, err
}

// StepState is a step's stored request's state, as recorded and as read.
type StepState string

const (
	// StepStored is a step whose request is stored whole.
	StepStored StepState = "stored"
	// StepDuplicate is a step already recorded; nothing was written.
	StepDuplicate StepState = "duplicate"
	// StepNotStoring is a step of a turn that does not store; nothing was
	// written.
	StepNotStoring StepState = "not_storing"
	// StepStoreOff is a storing turn's step once one of its repositories
	// had the store turned off.
	StepStoreOff StepState = "store_off"
	// StepTurnBudget is a step whose missing parts, or whose own layout,
	// would pass the turn's bound.
	StepTurnBudget StepState = "turn_budget"
	// StepIncomplete is a step a segment of which never arrived whole.
	StepIncomplete StepState = "incomplete"
	// StepNotSegmented is a step whose request was not cut into spans.
	StepNotSegmented StepState = "not_segmented"
	// StepDeleted is a step stored, then deleted when a repository's store
	// was turned off.
	StepDeleted StepState = "deleted"
)

// WriteStep records stepID's request, of turnID in sessionID, laid out as
// layout, once: stored when every chunk of every part is held, else the
// reason it is not (store_off once a repository is off, turn_budget when
// the missing parts could not fit the turn's bound, or its sealed layout
// does not, incomplete otherwise). A stored step's sealed layout is charged
// against the turn's bound, with RequestStoreChunkChargeBytes more, as a
// chunk is: steps repeating one held request stay within it. A step of a
// turn that does not store records nothing.
func (s *Service) WriteStep(ctx context.Context, sessionID, turnID pgtype.UUID, stepID string, layout decisiontrace.RequestLayout) (StepState, error) {
	if err := layout.Validate(); err != nil {
		return "", err
	}
	return s.writeStep(ctx, sessionID, turnID, stepID, &layout)
}

// WriteStepNotSegmented records that stepID's request, of a storing turn,
// was not cut into spans and so is not stored.
func (s *Service) WriteStepNotSegmented(ctx context.Context, sessionID, turnID pgtype.UUID, stepID string) (StepState, error) {
	return s.writeStep(ctx, sessionID, turnID, stepID, nil)
}

func (s *Service) writeStep(ctx context.Context, sessionID, turnID pgtype.UUID, stepID string, layout *decisiontrace.RequestLayout) (StepState, error) {
	if stepID == "" {
		return "", ErrInvalidChunk
	}
	if s.sealer == nil {
		return StepNotStoring, nil
	}
	state := StepNotStoring
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		store := s.store.WithTx(tx)
		// The session first: the step's insert locks it for its foreign
		// key, and the actor locks it before the turn (the order on
		// Service).
		switch err := store.LockSession(ctx, sessionID); {
		case errors.Is(err, pgx.ErrNoRows):
			return nil
		case err != nil:
			return fmt.Errorf("requeststore: lock the session: %w", err)
		}
		turn, err := store.GetTurn(ctx, turnID)
		if err != nil {
			return fmt.Errorf("requeststore: read the turn: %w", err)
		}
		if !turn.RequestStore || turn.SessionID != sessionID {
			return nil
		}
		storing, err := s.storing(ctx, store, turnID)
		if err != nil {
			return err
		}
		row := sqlcgen.InsertTurnStepRequestParams{SessionID: sessionID, StepID: stepID, TurnID: turnID}
		var stored, charge int64
		switch {
		case !storing:
			state = StepStoreOff
		case layout == nil:
			state = StepNotSegmented
		default:
			if state, stored, err = s.checkHeld(ctx, store, turnID, *layout); err != nil {
				return err
			}
		}
		if state == StepStored {
			nonce, sealed, err := s.sealer.SealLayout(sessionID.Bytes, turnID.Bytes, stepID, *layout)
			if err != nil {
				return err
			}
			if charge = int64(len(sealed)) + platform.RequestStoreChunkChargeBytes; stored+charge > platform.MaxTurnRequestStoreBytes {
				state, charge = StepTurnBudget, 0
			} else {
				keyID, size := s.sealer.KeyID(), layout.Bytes
				row.KeyID, row.Nonce, row.Sealed, row.RequestBytes = &keyID, nonce, sealed, &size
			}
		}
		row.State = string(state)
		n, err := store.InsertStep(ctx, row)
		if err != nil {
			return fmt.Errorf("requeststore: insert a step: %w", err)
		}
		if n == 0 {
			state = StepDuplicate
			return nil
		}
		if charge > 0 {
			if err := store.AddTurnBytes(ctx, turnID, charge); err != nil {
				return fmt.Errorf("requeststore: charge the turn: %w", err)
			}
		}
		return nil
	})
	return state, err
}

// checkHeld reports whether every chunk of every part of layout is held
// for turnID, under the turn's row lock: stored when all are, turn_budget
// when the missing parts would pass the turn's bound, incomplete
// otherwise. It returns the bytes charged to the turn, read under that
// lock.
func (s *Service) checkHeld(ctx context.Context, store *postgres.RequestStore, turnID pgtype.UUID, layout decisiontrace.RequestLayout) (state StepState, stored int64, err error) {
	stored, err = store.LockTurnBytes(ctx, turnID)
	if err != nil {
		return "", 0, fmt.Errorf("requeststore: lock the turn: %w", err)
	}
	sizes := make(map[string]int64)
	for _, p := range layout.Parts {
		sizes[s.sealer.Digest(p.SHA256)] = p.Bytes
	}
	digests := make([]string, 0, len(sizes))
	for d := range sizes {
		digests = append(digests, d)
	}
	slices.Sort(digests)
	rows, err := store.ListChunkSizes(ctx, turnID, digests)
	if err != nil {
		return "", 0, fmt.Errorf("requeststore: list the turn's chunks: %w", err)
	}
	held := make(map[string]chunkSet, len(digests))
	for _, r := range rows {
		cs := held[r.Digest]
		cs.add(r.Chunk, r.Chunks, int64(r.Bytes))
		held[r.Digest] = cs
	}
	var missing int64
	for d, size := range sizes {
		if cs := held[d]; !cs.whole(size) {
			missing += size + platform.RequestStoreChunkChargeBytes
		}
	}
	switch {
	case missing == 0:
		return StepStored, stored, nil
	case stored+missing > platform.MaxTurnRequestStoreBytes:
		return StepTurnBudget, stored, nil
	default:
		return StepIncomplete, stored, nil
	}
}

// chunkSet is what a turn holds of one segment: its chunks by index, the
// count they each claim, and their bytes.
type chunkSet struct {
	indices    map[int32]bool
	counts     map[int32]bool
	totalBytes int64
}

func (c *chunkSet) add(chunk, chunks int32, size int64) {
	if c.indices == nil {
		c.indices, c.counts = map[int32]bool{}, map[int32]bool{}
	}
	c.indices[chunk] = true
	c.counts[chunks] = true
	c.totalBytes += size
}

// whole reports whether the set is every chunk of a segment of size bytes:
// one count claimed by every chunk, every index below it, and the bytes.
func (c chunkSet) whole(size int64) bool {
	if len(c.counts) != 1 {
		return false
	}
	for n := range c.counts {
		if int(n) != len(c.indices) {
			return false
		}
		for i := range n {
			if !c.indices[i] {
				return false
			}
		}
	}
	return c.totalBytes == size
}

// storing reports whether turnID stores now: it decided to at dispatch and
// every repository it decided under is still on, read under a share lock
// taken before the turn's own.
func (s *Service) storing(ctx context.Context, store *postgres.RequestStore, turnID pgtype.UUID) (bool, error) {
	turn, err := store.GetTurn(ctx, turnID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("requeststore: read the turn: %w", err)
	}
	if !turn.RequestStore {
		return false, nil
	}
	enabled, err := store.LockRepos(ctx, turn.RequestStoreRepos)
	if err != nil {
		return false, fmt.Errorf("requeststore: read the opt-ins: %w", err)
	}
	return allOn(turn.RequestStoreRepos, enabled), nil
}

func (s *Service) inTx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("requeststore: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// allOn reports whether repos is not empty and every one is on.
func allOn(repos []string, enabled map[string]bool) bool {
	if len(repos) == 0 {
		return false
	}
	for _, r := range repos {
		if !enabled[r] {
			return false
		}
	}
	return true
}

// normaliseRepos lower-cases, sorts and dedups repos.
func normaliseRepos(repos []string) []string {
	out := make([]string, 0, len(repos))
	for _, r := range repos {
		out = append(out, lowerRepo(r))
	}
	slices.Sort(out)
	return slices.Compact(out)
}
