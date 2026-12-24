package modelrelay

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/providercredential"
	"github.com/narvidev/narvi/internal/platform"
)

type noPullRequest struct{}

func (noPullRequest) GetBySessionID(context.Context, pgtype.UUID) (sqlcgen.GithubPrSession, error) {
	return sqlcgen.GithubPrSession{}, pgx.ErrNoRows
}

type session struct{ err error }

func (s session) Get(context.Context, pgtype.UUID) (sqlcgen.Session, error) {
	return sqlcgen.Session{Repos: []byte(`[{"url":"https://github.com/acme/app"}]`)}, s.err
}

type rows struct {
	rows []sqlcgen.ProviderCredential
	err  error
}

func (r rows) ListForResolution(context.Context, []string, *string, *string) ([]sqlcgen.ProviderCredential, error) {
	return r.rows, r.err
}

// TestKeys_Key: a call runs on the credential the session's sandbox would be
// given, and on none when that one is a person's or no API key: the next in
// line is never taken in its place.
func TestKeys_Key(t *testing.T) {
	key := []byte(strings.Repeat("k", 32))
	repo := "acme/app"
	row := func(scope sqlcgen.ProviderCredentialScope, kind sqlcgen.ProviderCredentialKind, provider sqlcgen.ProviderCredentialProvider, value string) sqlcgen.ProviderCredential {
		sealed, err := platform.EncryptToken(key, []byte(value))
		if err != nil {
			t.Fatal(err)
		}
		c := sqlcgen.ProviderCredential{Scope: scope, Kind: kind, Provider: provider, ValueEncrypted: sealed}
		if scope == sqlcgen.ProviderCredentialScopeRepo {
			c.ScopeTargetID = &repo
		}
		return c
	}
	const (
		anthropic = sqlcgen.ProviderCredentialProviderAnthropic
		api       = sqlcgen.ProviderCredentialKindApiKey
	)
	global := row(sqlcgen.ProviderCredentialScopeGlobal, api, anthropic, "global")
	other := row(sqlcgen.ProviderCredentialScopeGlobal, api, sqlcgen.ProviderCredentialProviderOpenai, "openai")
	unopened := global
	unopened.ValueEncrypted = []byte("not sealed under this key at all")
	newline := row(sqlcgen.ProviderCredentialScopeGlobal, api, anthropic, "global\n")
	failure := errors.New("no database")
	for _, tc := range []struct {
		name    string
		session session
		rows    rows
		want    string
		err     error
	}{
		{name: "the deployment's", rows: rows{rows: []sqlcgen.ProviderCredential{other, global}}, want: "global"},
		{name: "the repository's before it", rows: rows{rows: []sqlcgen.ProviderCredential{global, row(sqlcgen.ProviderCredentialScopeRepo, api, anthropic, "repo")}}, want: "repo"},
		{name: "none", err: ErrNoKey},
		{name: "another provider's alone", rows: rows{rows: []sqlcgen.ProviderCredential{other}}, err: ErrNoKey},
		{name: "a person's own", rows: rows{rows: []sqlcgen.ProviderCredential{global, row(sqlcgen.ProviderCredentialScopeUser, api, anthropic, "personal")}}, err: ErrNoKey},
		{name: "no API key", rows: rows{rows: []sqlcgen.ProviderCredential{global, row(sqlcgen.ProviderCredentialScopeRepo, sqlcgen.ProviderCredentialKindOauth, anthropic, "{}")}}, err: ErrNoKey},
		{name: "one no header can hold", rows: rows{rows: []sqlcgen.ProviderCredential{newline}}, err: ErrNoKey},
		{name: "the session cannot be read", session: session{err: failure}, err: failure},
		{name: "the credentials cannot be read", rows: rows{err: failure}, err: failure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keys := Keys{Sessions: tc.session, PRSessions: noPullRequest{}, Credentials: tc.rows, EncryptionKey: key}
			got, err := keys.Key(context.Background(), pgtype.UUID{}, providercredential.ProviderAnthropic)
			if got != tc.want || !errors.Is(err, tc.err) {
				t.Errorf("Key = %q, %v; want %q, %v", got, err, tc.want, tc.err)
			}
		})
	}
	keys := Keys{PRSessions: noPullRequest{}, Sessions: session{}, Credentials: rows{rows: []sqlcgen.ProviderCredential{unopened}}, EncryptionKey: key}
	if got, err := keys.Key(context.Background(), pgtype.UUID{}, providercredential.ProviderAnthropic); got != "" || err == nil || errors.Is(err, ErrNoKey) {
		t.Errorf("a credential that does not open = %q, %v; want an error of its own", got, err)
	}
}
