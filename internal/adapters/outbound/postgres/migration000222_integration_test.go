//go:build integration

package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4/database"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/addedmodel"
	"github.com/narvidev/narvi/internal/domain/providercredential"
	"github.com/narvidev/narvi/migrations"
)

// The opened providers' three migrations: the credential table's enum, the
// CHECKs of the models added in Settings, and the gen that reads them.
const (
	openedProvidersMigration   = 222
	openedAddedModelsMigration = 223
	modelsFileOpenedMigration  = 224
)

// migrationRefusal is what Postgres answered to the migration err reports,
// "" when it reports none. golang-migrate's own message quotes the file's
// SQL, a RAISE's text included, so it holds that text whether or not the
// RAISE ran.
func migrationRefusal(err error) string {
	var refused database.Error
	if !errors.As(err, &refused) || refused.OrigErr == nil {
		return ""
	}
	return refused.OrigErr.Error()
}

// credentialProviders is the enum's values, in its order.
func credentialProviders(ctx context.Context, t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.QueryContext(ctx, `SELECT e.enumlabel FROM pg_enum e JOIN pg_type t ON t.oid = e.enumtypid WHERE t.typname = 'provider_credential_provider' ORDER BY e.enumsortorder`)
	if err != nil {
		t.Fatalf("read the enum: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			t.Errorf("scan: %v", err)
			break
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		t.Errorf("read the enum: %v", err)
	}
	return out
}

// TestMigrationOpenedProviders_UpAndDown runs the two migrations through
// golang-migrate against real Postgres, in a database of its own migrated
// to the version before them: the enum becomes exactly
// providercredential.AllProviders, so a credential of every provider is
// stored; the previous binary cannot boot on it; a forced version runs the
// up again; the down refuses while a credential names an opened provider,
// changing nothing, and otherwise restores the three, keeping their rows.
func TestMigrationOpenedProviders_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, openedProvidersMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)
	insert := func(provider string) error {
		_, err := db.ExecContext(ctx, `INSERT INTO provider_credentials (scope, provider, value_encrypted) VALUES ('global', $1, 'x')`, provider)
		return err
	}
	three := []string{"google", "anthropic", "openai"}
	for _, p := range three {
		if err := insert(p); err != nil {
			t.Fatalf("seed %s: %v", p, err)
		}
	}
	if err := insert("groq"); err == nil {
		t.Fatal("the version before stores a groq credential; the test proves nothing")
	}

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(openedProvidersMigration); err != nil {
		t.Fatalf("up to %d: %v", openedProvidersMigration, err)
	}
	var all []string
	for _, p := range providercredential.AllProviders {
		all = append(all, string(p))
	}
	if got := credentialProviders(ctx, t, db); !slices.Equal(got, all) {
		t.Fatalf("the enum holds %q, want providercredential.AllProviders %q", got, all)
	}
	for _, p := range all {
		if slices.Contains(three, p) {
			continue
		}
		if err := insert(p); err != nil {
			t.Errorf("store a %s credential: %v", p, err)
		}
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil {
		t.Error("the previous binary boots on the new version")
	}
	_ = pdb.Close()
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(openedProvidersMigration); err != nil {
		t.Fatalf("up again after a force: %v", err)
	}

	if err := m.Migrate(previousVersion); !strings.Contains(migrationRefusal(err), "still name one") {
		t.Fatalf("down with opened providers' credentials stored = %v, want it refused", err)
	}
	if got := credentialProviders(ctx, t, db); !slices.Equal(got, all) {
		t.Fatalf("a refused down left the enum %q, want it unchanged", got)
	}
	if err := m.Force(openedProvidersMigration); err != nil {
		t.Fatalf("force %d: %v", openedProvidersMigration, err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM provider_credentials WHERE provider::text NOT IN ('google', 'anthropic', 'openai')`); err != nil {
		t.Fatalf("delete the opened providers' credentials: %v", err)
	}
	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	if got := credentialProviders(ctx, t, db); !slices.Equal(got, three) {
		t.Errorf("after the down the enum holds %q, want %q", got, three)
	}
	var kept int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM provider_credentials`).Scan(&kept); err != nil || kept != len(three) {
		t.Errorf("after the down %d credentials are kept (err %v), want %d", kept, err, len(three))
	}
	if err := m.Migrate(openedProvidersMigration); err != nil {
		t.Fatalf("up after the down: %v", err)
	}
}

// TestMigrationOpenedAddedModels_UpAndDown: after the up, a model may be
// added to every provider addedmodel.Providers names and to no other, under
// the ids addedmodel.Validate admits and no other, those of pi's generated
// catalogue among them; the down refuses while a
// row needs it, changing nothing, and otherwise restores the narrower
// CHECKs; both run again.
func TestMigrationOpenedAddedModels_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, openedAddedModelsMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)
	var user string
	if err := db.QueryRowContext(ctx, `INSERT INTO users (primary_email, display_name) VALUES ('ada@example.com', 'Ada') RETURNING id`).Scan(&user); err != nil {
		t.Fatalf("seed a user: %v", err)
	}
	insert := func(provider, id string) error {
		_, err := db.ExecContext(ctx, `
			INSERT INTO added_models (runtime, provider, model_id, declared_efforts, default_effort, context_window,
			                          price_input, price_output, price_cache_read, price_cache_write, probe_repo_url, prices_set_by, created_by)
			VALUES ('pi', $1, $2, ARRAY['low'], 'low', 200000, 1, 5, 0, 0, 'https://github.com/acme/widgets', $3, $3)`, provider, id, user)
		return err
	}
	if err := insert("anthropic", "claude-next-1"); err != nil {
		t.Fatalf("seed a model: %v", err)
	}
	for provider, id := range map[string]string{"groq": "large-1", "openai": "some-maker/large-1", "google": "Large-1"} {
		if err := insert(provider, id); err == nil {
			t.Fatalf("the version before stores %s/%s; the test proves nothing", provider, id)
		}
	}

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(openedAddedModelsMigration); err != nil {
		t.Fatalf("up to %d: %v", openedAddedModelsMigration, err)
	}
	for _, p := range addedmodel.Providers() {
		if err := insert(p, "some-maker/Large-Next.2"); err != nil {
			t.Errorf("add a model to %s: %v", p, err)
		}
	}
	for _, provider := range []string{"zai", "openai-codex", "otherlab", ""} {
		if err := insert(provider, "large-1"); err == nil {
			t.Errorf("a model is added to %q", provider)
		}
	}
	// One id per shape: every shape the generated catalogue holds but an
	// alias's ("~maker/..."), and the shapes no id takes.
	shapes := map[string]bool{
		"": false, "/large": false, "large/": false, "some-maker//large": false, "some-maker/../large": false, "large 1": false,
		"~some-maker/large": false, "large\n": false, strings.Repeat("a", 128): true, strings.Repeat("a", 129): false, "a/" + strings.Repeat("b", 127): false,
	}
	for _, p := range modelcatalog.PiCatalog().Providers {
		for _, model := range p.Models {
			if !strings.HasPrefix(model.ID, "~") {
				shapes[model.ID] = true
			}
		}
	}
	for id, want := range shapes {
		if err := insert("google", id); (err == nil) != want {
			t.Errorf("a model added under the id %q: %v, want it stored: %v", id, err, want)
		}
		var field *addedmodel.FieldError
		err := addedmodel.Validate(addedmodel.Draft{Provider: "google", ModelID: id}, modelcatalog.PiFloor())
		if refused := errors.As(err, &field) && field.Field == "modelId"; refused == want {
			t.Errorf("addedmodel.Validate on the id %q = %v, want its shape admitted: %v", id, err, want)
		}
	}

	if err := m.Migrate(previousVersion); !strings.Contains(migrationRefusal(err), "cannot narrow added_models") {
		t.Fatalf("down with widened rows stored = %v, want it refused", err)
	}
	if err := m.Force(openedAddedModelsMigration); err != nil {
		t.Fatalf("force %d: %v", openedAddedModelsMigration, err)
	}
	if err := insert("mistral", "another/Large-3"); err != nil {
		t.Fatalf("a refused down narrowed the table: %v", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM added_models WHERE model_id <> 'claude-next-1'`); err != nil {
		t.Fatalf("delete the widened rows: %v", err)
	}
	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	if err := insert("groq", "large-1"); err == nil {
		t.Error("after the down a model is still added to groq")
	}
	if err := insert("openai", "some-maker/large-1"); err == nil {
		t.Error("after the down an id with a slash is still added")
	}
	for _, name := range []string{"000223_added_models_opened_providers.down.sql", "000223_added_models_opened_providers.up.sql", "000223_added_models_opened_providers.up.sql"} {
		script, err := fs.ReadFile(migrations.FS, name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, string(script)); err != nil {
			t.Fatalf("%s, run again: %v", name, err)
		}
	}
	var kept int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM added_models`).Scan(&kept); err != nil || kept != 1 {
		t.Errorf("%d models kept (err %v), want the one", kept, err)
	}
}

// TestMigrationModelsFileOpened_UpAndDown: the up adds
// sandboxes.models_file_opened_gen, empty on an existing row; the down
// drops it; both run again.
func TestMigrationModelsFileOpened_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, modelsFileOpenedMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)
	has := func() (n int) {
		t.Helper()
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_name = 'sandboxes' AND column_name = 'models_file_opened_gen' AND is_nullable = 'YES' AND column_default IS NULL`).Scan(&n); err != nil {
			t.Fatalf("read the columns: %v", err)
		}
		return n
	}
	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	for range 2 {
		if has() != 0 {
			t.Fatal("the version before holds the column")
		}
		if err := m.Migrate(modelsFileOpenedMigration); err != nil {
			t.Fatalf("up to %d: %v", modelsFileOpenedMigration, err)
		}
		if has() != 1 {
			t.Fatal("the up adds no nullable models_file_opened_gen without a default")
		}
		if err := m.Migrate(previousVersion); err != nil {
			t.Fatalf("down to %d: %v", previousVersion, err)
		}
	}
}
