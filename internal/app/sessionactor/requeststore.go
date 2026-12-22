// This file (requeststore.go) is the session actor's half of technical plan
// §52.4's stored request: the decision at each dispatch, the field on the
// turn's prompt, the request_segment events consumed outside the session's
// events, and each step's layout recorded with its manifest.
//
// The decision. executeDispatch asks the store (requeststore.Service.
// DecideTurn) whether the turn it is about to send stores, from its
// session's repositories (sessions.repos, resolved as the rollout and
// revocation re-checks resolve them), once the plan's transaction has
// committed, never inside it. A turn stores only when every repository of
// its session has the store on and the deployment has a trace key; a
// session with no repository, or one whose repository cannot be named,
// never stores. Only then is the prompt's requestStore set, to true; every
// other prompt is sent exactly as it was built.
//
// The transport. handleSandboxEvent reads a request_segment and a
// step_manifest inside its transact, after the gen fence: the turn
// processing, whether it stores, and, for a segment, whether it belongs to
// that turn's prompt (turns.dispatched_message_id). It writes nothing
// there. Once the transact has committed it writes the chunk
// (WriteChunk) or the step's layout (WriteStep, WriteStepNotSegmented)
// through the store, each in a transaction of the store's own, which locks
// the session first and the turn second (the order the actor takes them),
// so the store's writes never run inside the actor's transaction nor wait
// on it. Neither event is stored in the session's events nor relayed to a
// page, and a turn that does not store reads neither: no store call is
// made for it.
//
// The bounds. A segment's data is bounded (platform.
// MaxRequestSegmentChunkBytes) before it is decoded, and WriteChunk checks
// every field again and charges the turn's 64 MiB bound
// (platform.MaxTurnRequestStoreBytes) per chunk stored, a replayed chunk
// stored and charged once. A layout reaches the store only through
// WriteStep, which validates it (decisiontrace.RequestLayout.Validate:
// at most 64 MiB announced, one length per segment however often it is
// cited) before it reads anything.

package sessionactor

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/requeststore"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
	"github.com/narvidev/narvi/internal/domain/reposource"
	"github.com/narvidev/narvi/internal/platform"
)

// requestSegmentEventType is the sandbox event readRequestSegment consumes.
const requestSegmentEventType = "request_segment"

// maxRequestSegmentDataChars is the longest base64 a request_segment's data
// may be: platform.MaxRequestSegmentChunkBytes, encoded with padding. It
// bounds what decoding allocates; the decoded length is checked exactly
// after (one byte more encodes to as many characters).
var maxRequestSegmentDataChars = base64.StdEncoding.EncodedLen(platform.MaxRequestSegmentChunkBytes)

// decideRequestStore reports whether plan's turn stores its steps'
// requests, asking the store outside any transaction. No store, a session
// whose repositories cannot all be named, and a store that fails to answer
// all read as not storing: the prompt is then sent as it was built.
func (a *Actor) decideRequestStore(ctx context.Context, plan *dispatchPlan) bool {
	if a.requestStore == nil {
		return false
	}
	repos, ok := requestStoreRepos(plan.sessionRow)
	if !ok {
		a.logger.Info("sessionactor: a repository of the session cannot be named; the turn does not store its requests",
			"session_id", a.sessionID.String(), "turn_id", plan.turnID.String())
		return false
	}
	storing, err := a.requestStore.DecideTurn(ctx, plan.turnID, repos)
	if err != nil {
		a.logger.Warn("sessionactor: the request store's decision failed; the turn does not store its requests",
			"session_id", a.sessionID.String(), "turn_id", plan.turnID.String(), "error", err)
		return false
	}
	return storing
}

// askForRequests sets requestStore on plan's prompt when its turn stores
// (decideRequestStore), leaving the payload as it was built otherwise. A
// prompt it cannot rewrite is sent as built, without the field: the turn
// runs, and its steps' requests are not stored.
func (a *Actor) askForRequests(ctx context.Context, plan *dispatchPlan) {
	if !a.decideRequestStore(ctx, plan) {
		return
	}
	payload, err := withRequestStore(plan.payload)
	if err != nil {
		a.logger.Error("sessionactor: could not ask the agent for the turn's requests; sending the prompt as built",
			"session_id", a.sessionID.String(), "turn_id", plan.turnID.String(), "error", err)
		return
	}
	plan.payload = payload
}

// requestStoreRepos is sessionRow's repositories as owner/name, resolved
// as the rollout re-check resolves them (reposource.CheckRepoHost, then
// ParseOwnerRepo). ok is false when the column does not decode or a
// repository cannot be named: such a session never stores, since no
// maintainer could have opted that repository in.
func requestStoreRepos(sessionRow sqlcgen.Session) (names []string, ok bool) {
	var repos []struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(sessionRow.Repos, &repos); err != nil {
		return nil, false
	}
	names = make([]string, 0, len(repos))
	for _, r := range repos {
		if err := reposource.CheckRepoHost(r.URL, ports.SupportedSourceControlHosts()...); err != nil {
			return nil, false
		}
		owner, name, err := reposource.ParseOwnerRepo(r.URL)
		if err != nil {
			return nil, false
		}
		names = append(names, owner+"/"+name)
	}
	return names, true
}

// withRequestStore is payload, a prompt built by buildPromptPayload, with
// requestStore set to true and nothing else changed.
func withRequestStore(payload json.RawMessage) (json.RawMessage, error) {
	var prompt sandboxws.Prompt
	if err := json.Unmarshal(payload, &prompt); err != nil {
		return nil, fmt.Errorf("sessionactor: decode the prompt to ask for its requests: %w", err)
	}
	storing := true
	prompt.RequestStore = &storing
	return json.Marshal(prompt)
}

// maxRequestSegmentChunks is the most chunks a segment is sent in: a
// turn's bound in chunks of the largest size, plus one (the store's own
// bound).
const maxRequestSegmentChunks = platform.MaxTurnRequestStoreBytes/platform.MaxRequestSegmentChunkBytes + 1

// requestSegmentInBounds reports whether evt's announced lengths are
// within their bounds: its data at most maxRequestSegmentDataChars, checked
// before it is decoded, and its place below a count of at most
// maxRequestSegmentChunks, checked before either is narrowed. Nothing is
// allocated, nor converted, from what the event only announces; WriteChunk
// checks every field again.
func requestSegmentInBounds(evt sandboxws.RequestSegment) bool {
	return len(evt.Data) <= maxRequestSegmentDataChars &&
		evt.Chunks >= 1 && evt.Chunks <= maxRequestSegmentChunks &&
		evt.Chunk >= 0 && evt.Chunk < evt.Chunks
}

// requestChunk is a request_segment's chunk read in the event's transact,
// for writeRequestChunk to store once the transact has committed.
type requestChunk struct {
	turnID pgtype.UUID
	sha256 string
	chunk  int32
	chunks int32
	data   []byte
}

// readRequestSegment reads raw, a request_segment, inside the event's
// transact: the chunk to store, or nil when there is nothing to store --
// the event does not decode or is out of its bounds, no turn is
// processing, the turn does not store, or the segment names another
// prompt than the turn's. It writes nothing.
func (a *Actor) readRequestSegment(ctx context.Context, tx pgx.Tx, raw json.RawMessage) (*requestChunk, error) {
	if a.requestStore == nil {
		return nil, nil
	}
	var evt sandboxws.RequestSegment
	if err := json.Unmarshal(raw, &evt); err != nil {
		a.logger.Warn("sessionactor: request_segment failed schema decode; storing nothing", "error", err)
		return nil, nil
	}
	if !requestSegmentInBounds(evt) {
		a.logger.Warn("sessionactor: request_segment announces more than its bounds; storing nothing",
			"data_chars", len(evt.Data), "chunk", evt.Chunk, "chunks", evt.Chunks)
		return nil, nil
	}
	turn, err := a.stores.turn.WithTx(tx).GetProcessingTurnForSession(ctx, a.sessionID)
	if errors.Is(err, pgx.ErrNoRows) {
		a.logger.Debug("sessionactor: request_segment with no turn processing; storing nothing")
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("sessionactor: read the processing turn for a request segment: %w", err)
	}
	if !turn.RequestStore {
		return nil, nil
	}
	if turn.DispatchedMessageID == nil || *turn.DispatchedMessageID != evt.PromptMessageId {
		a.logger.Info("sessionactor: request_segment of another prompt than the turn processing; storing nothing",
			"turn_id", turn.ID.String(), "prompt_message_id", evt.PromptMessageId)
		return nil, nil
	}
	data, err := base64.StdEncoding.DecodeString(evt.Data)
	if err != nil {
		a.logger.Warn("sessionactor: request_segment data is not base64; storing nothing", "error", err)
		return nil, nil
	}
	if len(data) > platform.MaxRequestSegmentChunkBytes {
		a.logger.Warn("sessionactor: request_segment data past a chunk's bound; storing nothing", "bytes", len(data))
		return nil, nil
	}
	return &requestChunk{
		turnID: turn.ID, sha256: evt.Sha256,
		chunk: int32(evt.Chunk), chunks: int32(evt.Chunks), // bounded above
		data: data,
	}, nil
}

// writeRequestChunk stores c through the store, outside any transaction of
// the actor's. A failure is logged, never the event's: a chunk not stored
// leaves the steps citing its segment not stored (incomplete).
func (a *Actor) writeRequestChunk(ctx context.Context, c *requestChunk) {
	outcome, err := a.requestStore.WriteChunk(ctx, c.turnID, c.sha256, c.chunk, c.chunks, c.data)
	switch {
	case err != nil:
		a.logger.Warn("sessionactor: storing a request segment's chunk failed",
			"turn_id", c.turnID.String(), "chunk", c.chunk, "chunks", c.chunks, "error", err)
	case outcome != requeststore.ChunkStored && outcome != requeststore.ChunkDuplicate:
		a.logger.Info("sessionactor: a request segment's chunk was not stored",
			"turn_id", c.turnID.String(), "outcome", string(outcome))
	}
}

// requestStep is a step's layout read with its manifest in the event's
// transact, for writeRequestStep to record once the transact has
// committed: its layout, or notSegmented for a request not cut into
// spans.
type requestStep struct {
	turnID       pgtype.UUID
	stepID       string
	layout       *decisiontrace.RequestLayout
	notSegmented bool
}

// readRequestStep reads what the store records of evt, a manifest just
// recorded on turn: its layout when it carries one, the request's not
// being segmented when it was recorded without spans, and nil otherwise --
// a turn that does not store, or a step whose request never came (the
// read then answers not_received).
func readRequestStep(turn sqlcgen.Turn, evt sandboxws.StepManifest) *requestStep {
	if !turn.RequestStore {
		return nil
	}
	step := &requestStep{turnID: turn.ID, stepID: evt.StepId}
	switch {
	case len(evt.RequestParts) > 0:
		step.layout = layoutFromWire(evt)
	case evt.Capture == string(decisiontrace.CaptureRecorded) && !evt.Segmented:
		step.notSegmented = true
	default:
		return nil
	}
	return step
}

// layoutFromWire is evt's requestParts as the domain reads a layout, the
// request's sha256 and length from payloadSha256 and payloadBytes. It
// converts and checks nothing: WriteStep validates it.
func layoutFromWire(evt sandboxws.StepManifest) *decisiontrace.RequestLayout {
	layout := &decisiontrace.RequestLayout{SHA256: deref(evt.PayloadSha256), Parts: make([]decisiontrace.RequestPart, len(evt.RequestParts))}
	if evt.PayloadBytes != nil {
		layout.Bytes = int64(*evt.PayloadBytes)
	}
	for i, p := range evt.RequestParts {
		layout.Parts[i] = decisiontrace.RequestPart{SHA256: p.Sha256, Bytes: int64(p.Bytes), Kind: p.Kind, Ref: deref(p.Ref)}
	}
	return layout
}

// writeRequestStep records s through the store, outside any transaction
// of the actor's; a failure, or a layout the store refuses, is logged.
func (a *Actor) writeRequestStep(ctx context.Context, s *requestStep) {
	var (
		state requeststore.StepState
		err   error
	)
	if s.notSegmented {
		state, err = a.requestStore.WriteStepNotSegmented(ctx, a.sessionID, s.turnID, s.stepID)
	} else {
		state, err = a.requestStore.WriteStep(ctx, a.sessionID, s.turnID, s.stepID, *s.layout)
	}
	if err != nil {
		a.logger.Warn("sessionactor: recording a step's stored request failed",
			"turn_id", s.turnID.String(), "step_id", s.stepID, "error", err)
		return
	}
	if state != requeststore.StepStored {
		a.logger.Info("sessionactor: a step's request is not stored",
			"turn_id", s.turnID.String(), "step_id", s.stepID, "state", string(state))
	}
}
