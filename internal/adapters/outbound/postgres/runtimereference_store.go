package postgres

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/runtimereferences"
)

// RuntimeReferenceStore reads the stored models and efforts a turn on pi
// would run on (queries/runtimereferences.sql): what the control plane's
// runtime-references subcommand checks against pi (internal/app/
// runtimereferences). Read-only.
type RuntimeReferenceStore struct {
	q *sqlcgen.Queries
}

// NewRuntimeReferenceStore builds a RuntimeReferenceStore backed by pool.
func NewRuntimeReferenceStore(pool *pgxpool.Pool) *RuntimeReferenceStore {
	return &RuntimeReferenceStore{q: sqlcgen.New(pool)}
}

// WithTx returns a RuntimeReferenceStore whose queries run on tx: the
// subcommand reads every reference, and the models added in Settings they
// name, in one read-only transaction.
func (s *RuntimeReferenceStore) WithTx(tx pgx.Tx) *RuntimeReferenceStore {
	return &RuntimeReferenceStore{q: s.q.WithTx(tx)}
}

// Stored returns every stored reference that names a model or an effort:
// pending turns, sessions' build models, workflow steps and automations,
// in that order, each with its owner.
func (s *RuntimeReferenceStore) Stored(ctx context.Context) ([]runtimereferences.Reference, error) {
	var refs []runtimereferences.Reference
	turns, err := s.q.ListPendingTurnModelReferences(ctx)
	if err != nil {
		return nil, fmt.Errorf("postgres: list the pending turns' models: %w", err)
	}
	for _, t := range turns {
		refs = append(refs, runtimereferences.Reference{
			Table: "turns", ID: t.ID.String(), About: "a pending turn of session " + t.SessionID.String(),
			Owner: referenceOwner(runtimereferences.OwnerSessionCreator, t.OwnerID, t.OwnerEmail, t.OwnerName),
			Model: t.ModelID, Effort: t.Effort,
		})
	}
	sessions, err := s.q.ListSessionBuildModelReferences(ctx)
	if err != nil {
		return nil, fmt.Errorf("postgres: list the sessions' build models: %w", err)
	}
	for _, row := range sessions {
		refs = append(refs, runtimereferences.Reference{
			Table: "sessions", ID: row.ID.String(), About: "the session's build model and effort",
			Owner: referenceOwner(runtimereferences.OwnerSessionCreator, row.OwnerID, row.OwnerEmail, row.OwnerName),
			Model: row.BuildModelID, Effort: row.BuildEffort,
		})
	}
	steps, err := s.q.ListWorkflowStepModelReferences(ctx)
	if err != nil {
		return nil, fmt.Errorf("postgres: list the workflow steps' models: %w", err)
	}
	for _, st := range steps {
		owner := runtimereferences.Owner{Role: runtimereferences.OwnerMaintainers}
		if st.IsBuiltIn {
			owner.Role = runtimereferences.OwnerBuiltIn
		}
		refs = append(refs, runtimereferences.Reference{
			Table: "workflow_step_definitions", ID: st.ID.String(),
			About: "step " + strconv.Itoa(int(st.StepOrder)) + " of workflow " + strconv.Quote(st.WorkflowName) + " " + st.WorkflowDefinitionID.String(),
			Owner: owner, Model: st.ModelID, Effort: st.Effort,
		})
	}
	automations, err := s.q.ListAutomationModelReferences(ctx)
	if err != nil {
		return nil, fmt.Errorf("postgres: list the automations' models: %w", err)
	}
	for _, a := range automations {
		refs = append(refs, runtimereferences.Reference{
			Table: "automations", ID: a.ID.String(), About: "automation " + strconv.Quote(a.Name),
			Owner: referenceOwner(runtimereferences.OwnerAutomationOwner, a.OwnerID, a.OwnerEmail, a.OwnerName),
			Model: a.ModelID,
		})
	}
	return refs, nil
}

// referenceOwner is role with the user a row records, none when id is
// null.
func referenceOwner(role string, id pgtype.UUID, email, name *string) runtimereferences.Owner {
	owner := runtimereferences.Owner{Role: role}
	if !id.Valid {
		return owner
	}
	owner.UserID = id.String()
	if email != nil {
		owner.Email = *email
	}
	if name != nil {
		owner.Name = *name
	}
	return owner
}
