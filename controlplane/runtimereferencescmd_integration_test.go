//go:build integration

// This file proves the runtime-references subcommand (technical plan
// §45.3) on real Postgres: rows of every kind it reads, each with its
// owner, an unlisted model, an unserved effort, a model added in Settings
// that is not active, OpenCode's translatable none, and rows it must not
// read (a turn already run, an archived session, a row naming nothing);
// every place that stores or names a variable a session is given, each with
// one that no session is;
// the JSON document and the text; and the exit status, 0 with references
// refused.
package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/app/runtimereferences"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
)

// referenceModels are models of pi's generated catalogue the test needs,
// read from it: served serves off and another level; short does not serve
// unserved, one of OpenCode's effort names.
func referenceModels(t *testing.T) (served, short, unserved string) {
	t.Helper()
	for _, p := range modelcatalog.PiCatalog().Providers {
		for _, m := range p.Models {
			if served == "" && slices.Contains(m.Variants, "off") && len(m.Variants) > 1 {
				served = p.ID + "/" + m.ID
			}
			for _, level := range []string{"minimal", "low", "medium", "high", "xhigh", "max"} {
				if short == "" && !slices.Contains(m.Variants, level) {
					short, unserved = p.ID+"/"+m.ID, level
				}
			}
		}
	}
	if served == "" || short == "" {
		t.Fatalf("pi's catalogue lacks a model serving off and another level (%q) or one missing a level (%q)", served, short)
	}
	return served, short, unserved
}

// insertID runs sql, which returns one id, and returns it as text.
func insertID(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sql string, args ...any) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(ctx, sql, args...).Scan(&id); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return id
}

func TestRuntimeReferences(t *testing.T) {
	setRequiredEnv(t)
	served, short, unserved := referenceModels(t)
	const (
		unlistedBuild = "anthropic/claude-unlisted-build"
		unlistedStep  = "google/gemini-unlisted-step"
		unlistedDeep  = "openai/gpt-unlisted-deep"
	)
	inactive := inactiveAddedModel
	t.Setenv("NARVI_PI_DEFAULT_MODEL", short)
	t.Setenv("NARVI_REVIEW_MODEL_DEEP", unlistedDeep)
	pool, connStr := newTestPool(t)
	t.Setenv("NARVI_DATABASE_URL", connStr)
	ctx := context.Background()

	ada := insertID(ctx, t, pool, `INSERT INTO users (primary_email, display_name) VALUES ('ada@example.com', 'Ada') RETURNING id::text`)
	bob := insertID(ctx, t, pool, `INSERT INTO users (primary_email, display_name) VALUES ('bob@example.com', 'Bob') RETURNING id::text`)
	var bobID pgtype.UUID
	if err := bobID.Scan(bob); err != nil {
		t.Fatal(err)
	}
	addRouterTestModel(ctx, t, pool, strings.TrimPrefix(inactive, "anthropic/"), bobID, false)

	// Sessions: Ada's, building on an unlisted model; a bot's (no
	// creator), building at OpenCode's none on a model serving off; an
	// archived one, never read.
	adas := insertID(ctx, t, pool, `INSERT INTO sessions (spawn_source, created_by, build_model_id) VALUES ('web', $1, $2) RETURNING id::text`, ada, unlistedBuild)
	bots := insertID(ctx, t, pool, `INSERT INTO sessions (spawn_source, build_model_id, build_effort) VALUES ('github', $1, 'none') RETURNING id::text`, served)
	insertID(ctx, t, pool, `INSERT INTO sessions (spawn_source, created_by, build_model_id, archived) VALUES ('web', $1, $2, true) RETURNING id::text`, ada, unlistedBuild)

	// Turns: pending at an unserved effort; pending at none; pending
	// naming no model, so on pi's default model, at an effort it does not
	// serve; pending naming nothing; and one already run on an unlisted
	// model -- the last two never read.
	turn := func(session, status string, model, effort *string, age string) string {
		return insertID(ctx, t, pool, `INSERT INTO turns (session_id, status, model_id, effort, created_at) VALUES ($1, $2, $3, $4, now() - $5::interval) RETURNING id::text`,
			session, status, model, effort, age)
	}
	unservedTurn := turn(adas, "pending", &short, &unserved, "4 minutes")
	turn(bots, "pending", &served, new("none"), "3 minutes")
	defaultTurn := turn(bots, "pending", nil, &unserved, "2 minutes")
	turn(adas, "pending", nil, nil, "1 minute")
	turn(adas, "completed", new(unlistedBuild), nil, "5 minutes")

	// A workflow: a step on an unlisted model, a step at none.
	flow := insertID(ctx, t, pool, `INSERT INTO workflow_definitions (lane, name, is_built_in, version) VALUES ('request', 'refs-flow', false, 1) RETURNING id::text`)
	step := insertID(ctx, t, pool, `INSERT INTO workflow_step_definitions (workflow_definition_id, step_order, kind, prompt_template, model_id) VALUES ($1, 1, 'agent', '{{prompt}}', $2) RETURNING id::text`, flow, unlistedStep)
	insertID(ctx, t, pool, `INSERT INTO workflow_step_definitions (workflow_definition_id, step_order, kind, prompt_template, model_id, effort) VALUES ($1, 2, 'agent', '{{prompt}}', $2, 'none') RETURNING id::text`, flow, served)

	// Automations: Bob's, on a model added in Settings and not active; one
	// on a listed model.
	automation := insertID(ctx, t, pool, `INSERT INTO automations (name, repos, created_by, model_id) VALUES ('nightly', '[]'::jsonb, $1, $2) RETURNING id::text`, bob, inactive)
	insertID(ctx, t, pool, `INSERT INTO automations (name, repos, created_by, model_id) VALUES ('weekly', '[]'::jsonb, $1, $2) RETURNING id::text`, bob, served)

	// Variables stored for a session's commands: a repository's and a
	// global secret under two providers' key variables, and one under a
	// name of its own; Bob's automation, one under a third provider's.
	const secretValue, varValue, literalValue = "encrypted-secret-value", "automation-variable-value", "literal-header-value"
	secret := func(scope string, target *string, name string) string {
		return insertID(ctx, t, pool, `INSERT INTO sandbox_secrets (scope, scope_target_id, name, value_encrypted) VALUES ($1, $2, $3, $4) RETURNING id::text`, scope, target, name, []byte(secretValue))
	}
	globalSecret := secret("global", nil, "HF_TOKEN")
	repoSecret := secret("repo", new("acme/widgets"), "GROQ_API_KEY")
	secret("repo", new("acme/widgets"), "DATABASE_URL")
	if _, err := pool.Exec(ctx, `UPDATE automations SET env_vars = $2 WHERE id = $1`, automation,
		`[{"name":"MISTRAL_API_KEY","value":"`+varValue+`"},{"name":"TARGET_ENV","value":"`+varValue+`"}]`); err != nil {
		t.Fatal(err)
	}

	// What only names a variable: MCP servers of the global and of an
	// environment's agent configuration, two generic cloud identity
	// bindings and two static cluster bindings, each with one that a
	// session is given beside one that none is; another kind of cloud
	// identity binding and another of cluster binding name none.
	const envA, envB = "11111111-1111-1111-1111-111111111111", "22222222-2222-2222-2222-222222222222"
	globalConfig := insertID(ctx, t, pool, `INSERT INTO agent_configs (scope, document) VALUES ('global', $1) RETURNING id::text`,
		`{"instructions":["Be brief."],"mcpServers":{"docs":{"url":"https://mcp.example.test","headers":{"X-Team":"`+literalValue+`"},"secretHeaders":{"Authorization":{"secret":"XAI_API_KEY","prefix":"Bearer "},"X-Key":{"secret":"DOCS_KEY"}}},"plain":{"command":"srv"}}}`)
	envConfig := insertID(ctx, t, pool, `INSERT INTO agent_configs (scope, scope_target_id, document) VALUES ('environment', $1, $2) RETURNING id::text`, envA,
		`{"mcpServers":{"gh":{"command":"gh-mcp","env":{"GROQ_API_KEY":"`+literalValue+`"},"secretEnv":{"TOKEN":{"secret":"TOGETHER_API_KEY"}}}}}`)
	insertID(ctx, t, pool, `INSERT INTO agent_configs (scope, scope_target_id, document) VALUES ('environment', $1, '{"instructions":["No server."]}') RETURNING id::text`, envB)
	identity := func(target *string, scope, kind, params string) string {
		return insertID(ctx, t, pool, `INSERT INTO cloud_identity_bindings (scope, scope_target_id, kind, audience, params) VALUES ($1, $2, $3, 'aud', $4) RETURNING id::text`, scope, target, kind, params)
	}
	globalIdentity := identity(nil, "global", "generic", `{"envVar":"DEEPSEEK_API_KEY"}`)
	identity(new(envA), "environment", "generic", `{"envVar":"VAULT_TOKEN_PATH"}`)
	identity(new(envA), "environment", "aws", `{"roleArn":"arn:aws:iam::123456789012:role/narvi"}`)
	cluster := func(environment, kind, params string) string {
		return insertID(ctx, t, pool, `INSERT INTO cluster_bindings (environment_id, name, server_url, ca_bundle, auth_kind, params) VALUES ($1, 'prod', 'https://k8s.example.test', 'ca', $2, $3) RETURNING id::text`, environment, kind, params)
	}
	staticCluster := cluster(envA, "static", `{"secretName":"KUBECONFIG"}`)
	cluster(envB, "static", `{"secretName":"PROD_KUBECONFIG"}`)
	cluster("33333333-3333-3333-3333-333333333333", "oidc", `{"secretName":"HF_TOKEN"}`)

	var out bytes.Buffer
	if err := runRuntimeReferencesCommand(ctx, []string{"-json"}, &out); err != nil {
		t.Fatalf("runRuntimeReferencesCommand: %v", err)
	}
	if strings.Contains(out.String(), secretValue) || strings.Contains(out.String(), varValue) || strings.Contains(out.String(), literalValue) {
		t.Errorf("the report prints a stored value:\n%s", out.String())
	}
	var report runtimereferences.Report
	dec := json.NewDecoder(bytes.NewReader(out.Bytes()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&report); err != nil {
		t.Fatalf("the JSON report does not decode as a Report: %v\n%s", err, out.String())
	}

	adaOwner := runtimereferences.Owner{Role: runtimereferences.OwnerSessionCreator, UserID: ada, Email: "ada@example.com", Name: "Ada"}
	type row struct {
		table, id, model string
		reason           agentruntime.ModelRefusalReason
		owner            runtimereferences.Owner
	}
	want := []row{
		{"turns", unservedTurn, short, agentruntime.RefusalEffortNotServed, adaOwner},
		{"turns", defaultTurn, short, agentruntime.RefusalEffortNotServed, runtimereferences.Owner{Role: runtimereferences.OwnerSessionCreator}},
		{"sessions", adas, unlistedBuild, agentruntime.RefusalNotInCatalogue, adaOwner},
		{"workflow_step_definitions", step, unlistedStep, agentruntime.RefusalNotInCatalogue, runtimereferences.Owner{Role: runtimereferences.OwnerMaintainers}},
		{"automations", automation, inactive, agentruntime.RefusalModelInactive, runtimereferences.Owner{Role: runtimereferences.OwnerAutomationOwner, UserID: bob, Email: "bob@example.com", Name: "Bob"}},
		{runtimereferences.ConfigurationTable, runtimereferences.ReviewModelDeepVariable, unlistedDeep, agentruntime.RefusalNotInCatalogue, runtimereferences.Owner{Role: runtimereferences.OwnerOperator}},
	}
	var got []row
	for _, r := range report.Refused {
		got = append(got, row{r.Table, r.ID, r.Model, r.Reason, r.Owner})
	}
	if !slices.Equal(got, want) {
		t.Errorf("refused\n%+v\nwant\n%+v", got, want)
	}
	// Checked: three pending turns, two sessions, two steps, two
	// automations, and the two configured references.
	if report.Runtime != agentruntime.Pi || report.DefaultModel != short || report.RuntimeVersion == "" || report.Checked != 11 || report.NotChecked != 0 {
		t.Errorf("report %s %q default %q, checked %d, not checked %d; want pi at its pin, default %q, 11 checked", report.Runtime, report.RuntimeVersion, report.DefaultModel, report.Checked, report.NotChecked, short)
	}
	for _, r := range report.Refused {
		if r.ID == defaultTurn && (r.StoredModel != nil || r.Effort == nil || *r.Effort != unserved || !strings.Contains(r.Why, "`"+unserved+"`")) {
			t.Errorf("the turn naming no model reads %+v; want no stored model, the effort %q named", r, unserved)
		}
	}

	type name struct {
		table, id, name, provider string
		owner                     runtimereferences.Owner
	}
	wantNames := []name{
		{runtimereferences.SandboxSecretsTable, repoSecret, "GROQ_API_KEY", "groq", runtimereferences.Owner{Role: runtimereferences.OwnerMaintainers}},
		{runtimereferences.SandboxSecretsTable, globalSecret, "HF_TOKEN", "huggingface", runtimereferences.Owner{Role: runtimereferences.OwnerAdministrators}},
		{runtimereferences.AutomationsTable, automation, "MISTRAL_API_KEY", "mistral", runtimereferences.Owner{Role: runtimereferences.OwnerAutomationOwner, UserID: bob, Email: "bob@example.com", Name: "Bob"}},
		{runtimereferences.AgentConfigsTable, envConfig, "TOGETHER_API_KEY", "together", runtimereferences.Owner{Role: runtimereferences.OwnerMaintainers}},
		{runtimereferences.AgentConfigsTable, globalConfig, "XAI_API_KEY", "xai", runtimereferences.Owner{Role: runtimereferences.OwnerAdministrators}},
		{runtimereferences.CloudIdentityBindingsTable, globalIdentity, "DEEPSEEK_API_KEY", "deepseek", runtimereferences.Owner{Role: runtimereferences.OwnerMaintainers}},
		{runtimereferences.ClusterBindingsTable, staticCluster, "KUBECONFIG", "", runtimereferences.Owner{Role: runtimereferences.OwnerMaintainers}},
	}
	var gotNames []name
	for _, n := range report.DroppedNames {
		gotNames = append(gotNames, name{n.Table, n.ID, n.Name, n.Provider, n.Owner})
	}
	if !slices.Equal(gotNames, wantNames) || report.NamesChecked != 12 {
		t.Errorf("dropped names\n%+v\nof %d, want\n%+v\nof 12", gotNames, report.NamesChecked, wantNames)
	}

	// The text names every refused reference, then every dropped name, one
	// line each.
	out.Reset()
	if err := runRuntimeReferencesCommand(ctx, nil, &out); err != nil {
		t.Fatalf("runRuntimeReferencesCommand: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 2+len(want)+len(wantNames) || !strings.Contains(lines[0], "6 of 11 references checked cannot run on pi") || !strings.Contains(lines[1+len(want)], "7 of 12 stored environment variable names") {
		t.Fatalf("text report\n%s\nwant a summary of 6 of 11, one line per refused reference, a summary of 7 of 12 and one line per dropped name", out.String())
	}
	for i, w := range wantNames {
		if line := lines[2+len(want)+i]; !strings.HasPrefix(line, w.table+" "+w.id+" ") || !strings.Contains(line, w.name) {
			t.Errorf("line %q, want it to name %s %s's %s", line, w.table, w.id, w.name)
		}
	}
	for _, where := range []string{
		`header Authorization of MCP server "docs" in the global agent configuration`, `env TOKEN of MCP server "gh" in the agent configuration of environment ` + envA,
		"the global generic cloud identity binding", `the static cluster binding "prod" of environment ` + envA,
	} {
		if !strings.Contains(out.String(), where) {
			t.Errorf("the text report does not say where %q names its variable:\n%s", where, out.String())
		}
	}
	for i, w := range want {
		if !strings.HasPrefix(lines[1+i], w.table+" "+w.id+" ") {
			t.Errorf("line %d %q, want it to name %s %s", 1+i, lines[1+i], w.table, w.id)
		}
	}

	// Through Main: exit status 0 with references refused.
	stdout := os.Stdout
	f, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = f
	code := Main([]string{"control-plane", "runtime-references", "--json"})
	os.Stdout = stdout
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	printed, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	var viaMain runtimereferences.Report
	if code != 0 || json.Unmarshal(printed, &viaMain) != nil || len(viaMain.Refused) != len(want) {
		t.Errorf("Main exits %d printing %s; want 0 and the same %d refused references", code, printed, len(want))
	}
	if code := Main([]string{"control-plane", "runtime-references", "extra"}); code == 0 {
		t.Error("Main exits 0 on an unexpected argument, want 1")
	}
}
