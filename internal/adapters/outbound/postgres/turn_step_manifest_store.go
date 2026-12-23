package postgres

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
)

// RecordStepManifest records one model step's manifest (technical plan
// §52.3) on sessionID's currently processing turn, exactly once per
// m.StepID, on §25.15's key and attribution (RecordTurnStepManifest's
// generated doc comment, sourced from queries/turnstepmanifests.sql).
// m must already be keyed (decisiontrace.Key), keyID the key's id or ""
// when unkeyed: this method stores what it is given.
//
// Returns rows inserted: 0 means EITHER this stepID was already recorded
// (a redelivery) OR sessionID has no turn processing; the two are not told
// apart, because the answer to both is to record nothing more.
func (s *TurnStore) RecordStepManifest(ctx context.Context, sessionID pgtype.UUID, m decisiontrace.Manifest, keyID string) (int64, error) {
	entered := m.Entered
	if entered == nil {
		entered = []decisiontrace.Unit{}
	}
	enteredJSON, err := json.Marshal(entered)
	if err != nil {
		return 0, fmt.Errorf("postgres: encode a step's units: %w", err)
	}
	decisionJSON, err := json.Marshal(m.Decision.Actions)
	if err != nil {
		return 0, fmt.Errorf("postgres: encode a step's decision: %w", err)
	}
	left := make([]int32, len(m.Left))
	for i, o := range m.Left {
		left[i] = int32(o) // bounded by decisiontrace.Manifest.Validate
	}
	var payloadBytes *int64
	if m.PayloadSHA256 != "" || m.PayloadBytes > 0 {
		b := m.PayloadBytes
		payloadBytes = &b
	}
	return s.q.RecordTurnStepManifest(ctx, sqlcgen.RecordTurnStepManifestParams{
		SessionID:        sessionID,
		StepID:           m.StepID,
		Lane:             m.Lane,
		StepIndex:        int32(m.Index),
		Capture:          string(m.Capture),
		Segmented:        m.Segmented,
		Rebased:          m.Rebased,
		Entered:          enteredJSON,
		LeftOrdinals:     left,
		Decision:         decisionJSON,
		KeyID:            optionalText(keyID),
		ResponseModel:    optionalText(m.Response.Model),
		Effort:           optionalText(m.Response.Effort),
		StopReason:       optionalText(m.Response.StopReason),
		InputTransformed: m.Response.InputTransformed,
		ServerTools:      m.ServerTools,
		PayloadSha256:    optionalText(m.PayloadSHA256),
		PayloadBytes:     payloadBytes,
	})
}

// StepManifestTurn returns the turn stepID's manifest is recorded on, in
// sessionID, and whether that turn stores its requests (technical plan
// §52.4): pgx.ErrNoRows when none is.
func (s *TurnStore) StepManifestTurn(ctx context.Context, sessionID pgtype.UUID, stepID string) (turnID pgtype.UUID, storing bool, err error) {
	row, err := s.q.GetStepManifestTurn(ctx, sqlcgen.GetStepManifestTurnParams{SessionID: sessionID, StepID: stepID})
	return row.TurnID, row.RequestStore, err
}

// ListStepManifests returns the step manifests of turnID, a turn of
// sessionID, main lane first and in step order, at most maxSteps of them
// (technical plan §52.3).
func (s *TurnStore) ListStepManifests(ctx context.Context, sessionID, turnID pgtype.UUID, maxSteps int32) ([]sqlcgen.ListTurnStepManifestsRow, error) {
	return s.q.ListTurnStepManifests(ctx, sqlcgen.ListTurnStepManifestsParams{SessionID: sessionID, TurnID: turnID, MaxSteps: maxSteps})
}

func optionalText(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// ListDecisionTraceTurns returns the turns the aggregate of units' presence
// folds (technical plan §52.7): the newest maxTurns turns of every session,
// or of the sessions one of whose repositories is repo ("owner/name") when
// repo is not "", newest first, each with how many of its steps have a
// manifest and how many have a cost and none.
func (s *TurnStore) ListDecisionTraceTurns(ctx context.Context, repo string, maxTurns int32) ([]sqlcgen.ListDecisionTraceTurnsRow, error) {
	return s.q.ListDecisionTraceTurns(ctx, sqlcgen.ListDecisionTraceTurnsParams{Repo: repo, MaxTurns: maxTurns})
}
