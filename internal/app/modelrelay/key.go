package modelrelay

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/credentialscope"
	"github.com/narvidev/narvi/internal/domain/providercredential"
	"github.com/narvidev/narvi/internal/platform"
)

// ErrNoKey is returned when the deployment holds no credential a relayed
// call may be made with.
var ErrNoKey = errors.New("modelrelay: no API key of the deployment for this provider")

// SessionReader reads a session's row (postgres.SessionStore satisfies it).
type SessionReader interface {
	Get(ctx context.Context, id pgtype.UUID) (sqlcgen.Session, error)
}

// Keys reads the deployment's credential a session's calls run on: the one
// its sandbox would be given (credentialscope), when it is an API key and
// not a person's own. It is read again for each call, so a key replaced or
// withdrawn is so for the next one.
type Keys struct {
	Sessions    SessionReader
	PRSessions  credentialscope.PRSessionReader
	Credentials credentialscope.CandidateLister
	// EncryptionKey opens the stored credentials.
	EncryptionKey []byte
}

// Key returns sessionID's API key for provider, ErrNoKey when it has none.
func (k Keys) Key(ctx context.Context, sessionID pgtype.UUID, provider providercredential.Provider) (string, error) {
	session, err := k.Sessions.Get(ctx, sessionID)
	if err != nil {
		return "", fmt.Errorf("modelrelay: read the session: %w", err)
	}
	scope, err := credentialscope.Load(ctx, k.PRSessions, session)
	if err != nil {
		return "", fmt.Errorf("modelrelay: read the session's credential scope: %w", err)
	}
	rows, err := scope.Candidates(ctx, k.Credentials)
	if err != nil {
		return "", fmt.Errorf("modelrelay: list the credentials: %w", err)
	}
	// The most specific one alone, as the sandbox would get: a personal or
	// OAuth credential that wins is refused, never passed over for the next.
	winner, ok := scope.Winners(rows)[provider]
	if !ok || winner.Kind != sqlcgen.ProviderCredentialKindApiKey || winner.Scope == sqlcgen.ProviderCredentialScopeUser {
		return "", ErrNoKey
	}
	key, err := platform.DecryptToken(k.EncryptionKey, winner.ValueEncrypted)
	if err != nil {
		return "", fmt.Errorf("modelrelay: open the credential: %w", err)
	}
	if err := providercredential.ValidateKey(string(key)); err != nil {
		return "", fmt.Errorf("%w: the one stored %w", ErrNoKey, err)
	}
	return string(key), nil
}
