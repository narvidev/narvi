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
			Table: runtimereferences.AutomationsTable, ID: a.ID.String(), About: "automation " + strconv.Quote(a.Name),
			Owner: referenceOwner(runtimereferences.OwnerAutomationOwner, a.OwnerID, a.OwnerEmail, a.OwnerName),
			Model: a.ModelID,
		})
	}
	return refs, nil
}

// Names returns the name of every environment variable stored for a
// session, never a value: the sandbox secrets', the automations', then those
// only named, by an agent configuration's MCP servers, a generic cloud
// identity binding and a static cluster binding, each with its owner.
func (s *RuntimeReferenceStore) Names(ctx context.Context) ([]runtimereferences.StoredName, error) {
	secrets, err := s.q.ListSandboxSecretNames(ctx)
	if err != nil {
		return nil, fmt.Errorf("postgres: list the sandbox secrets' names: %w", err)
	}
	names := make([]runtimereferences.StoredName, 0, len(secrets))
	for _, sec := range secrets {
		about, owner := "a "+string(sec.Scope)+" sandbox secret", runtimereferences.Owner{Role: runtimereferences.OwnerMaintainers}
		if sec.Scope == sqlcgen.SandboxSecretScopeGlobal {
			owner.Role = runtimereferences.OwnerAdministrators
		}
		if sec.ScopeTargetID != nil {
			about = "a sandbox secret of " + string(sec.Scope) + " " + *sec.ScopeTargetID
		}
		names = append(names, runtimereferences.StoredName{
			Table: runtimereferences.SandboxSecretsTable, ID: sec.ID.String(), About: about, Owner: owner, Name: sec.Name,
		})
	}
	vars, err := s.q.ListAutomationEnvVarNames(ctx)
	if err != nil {
		return nil, fmt.Errorf("postgres: list the automations' environment variable names: %w", err)
	}
	for _, v := range vars {
		names = append(names, runtimereferences.StoredName{
			Table: runtimereferences.AutomationsTable, ID: v.ID.String(), About: "a variable of automation " + strconv.Quote(v.AutomationName),
			Owner: referenceOwner(runtimereferences.OwnerAutomationOwner, v.OwnerID, v.OwnerEmail, v.OwnerName), Name: v.EnvVarName,
		})
	}
	references, err := s.q.ListAgentConfigSecretNames(ctx)
	if err != nil {
		return nil, fmt.Errorf("postgres: list the sandbox secrets the agent configurations name: %w", err)
	}
	for _, r := range references {
		document, owner := "the global agent configuration", runtimereferences.Owner{Role: runtimereferences.OwnerAdministrators}
		if r.ScopeTargetID != nil {
			document, owner.Role = "the agent configuration of environment "+*r.ScopeTargetID, runtimereferences.OwnerMaintainers
		}
		names = append(names, runtimereferences.StoredName{
			Table: runtimereferences.AgentConfigsTable, ID: r.ID.String(),
			About: r.ValueKind + " " + r.ValueName + " of MCP server " + strconv.Quote(r.ServerName) + " in " + document,
			Owner: owner, Name: r.SecretName,
		})
	}
	identities, err := s.q.ListCloudIdentityBindingEnvVarNames(ctx)
	if err != nil {
		return nil, fmt.Errorf("postgres: list the variables the cloud identity bindings name: %w", err)
	}
	for _, b := range identities {
		about := "the global generic cloud identity binding"
		if b.ScopeTargetID != nil {
			about = "the generic cloud identity binding of environment " + *b.ScopeTargetID
		}
		names = append(names, runtimereferences.StoredName{
			Table: runtimereferences.CloudIdentityBindingsTable, ID: b.ID.String(), About: about,
			Owner: runtimereferences.Owner{Role: runtimereferences.OwnerMaintainers}, Name: b.EnvVarName,
		})
	}
	clusters, err := s.q.ListClusterBindingSecretNames(ctx)
	if err != nil {
		return nil, fmt.Errorf("postgres: list the sandbox secrets the cluster bindings name: %w", err)
	}
	for _, b := range clusters {
		names = append(names, runtimereferences.StoredName{
			Table: runtimereferences.ClusterBindingsTable, ID: b.ID.String(),
			About: "the static cluster binding " + strconv.Quote(b.ClusterName) + " of environment " + b.EnvironmentID,
			Owner: runtimereferences.Owner{Role: runtimereferences.OwnerMaintainers}, Name: b.SecretName,
		})
	}
	return names, nil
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
