package runtimereferences

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/addedmodel"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/providercredential"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/piruntime"
)

// fakeAdded is an AddedReader over fixed rows keyed "<provider>/<id>".
type fakeAdded struct {
	rows map[string]addedmodel.Stored
	err  error
}

func (f fakeAdded) AddedModel(_ context.Context, provider, modelID string) (addedmodel.Stored, bool, error) {
	if f.err != nil {
		return addedmodel.Stored{}, false, f.err
	}
	s, ok := f.rows[provider+"/"+modelID]
	return s, ok, nil
}

// catalogueModels are models of pi's generated catalogue a test needs,
// read from it, never written as literals: served serves off and at least
// one other level; short and unserved are a model and a level among
// OpenCode's names that it does not serve.
type catalogueModels struct {
	served, short, unserved string
	servedLevels            []string
}

func pickModels(t *testing.T) catalogueModels {
	t.Helper()
	var out catalogueModels
	for _, p := range modelcatalog.PiCatalog().Providers {
		for _, m := range p.Models {
			id := p.ID + "/" + m.ID
			if out.served == "" && slices.Contains(m.Variants, "off") && len(m.Variants) > 1 {
				out.served, out.servedLevels = id, m.Variants
			}
			if out.short == "" {
				for _, level := range []string{"minimal", "low", "medium", "high", "xhigh", "max"} {
					if !slices.Contains(m.Variants, level) {
						out.short, out.unserved = id, level
						break
					}
				}
			}
		}
	}
	if out.served == "" || out.short == "" {
		t.Fatalf("pi's catalogue has no model serving off and another level (%q), or none missing a level (%q)", out.served, out.short)
	}
	return out
}

// addedModel is anthropic/claude-next-1, added in Settings and declaring
// low to high, active at pin when kept names efforts its latest probe
// kept there, and not active (its probe pending) otherwise.
func addedModel(pin string, kept ...string) addedmodel.Stored {
	s := addedmodel.Stored{
		Row: addedmodel.Row{
			Provider: "anthropic", ModelID: "claude-next-1", Revision: 1, PricesSetBy: "a1", DefaultEffort: "medium",
			Prices: addedmodel.Prices{Input: 2_500_000, Output: 10_000_000},
		},
		Name: "Claude Next", DeclaredEfforts: []string{"low", "medium", "high"}, ContextWindow: 200_000,
	}
	if len(kept) > 0 {
		s.Probes = []addedmodel.Probe{{State: addedmodel.ProbePassed, QueuedFor: pin, RuntimeVersion: pin, Kept: kept}}
	}
	return s
}

func ptr(s string) *string { return &s }

func piPin(t *testing.T) string {
	t.Helper()
	pin, err := piruntime.Pin()
	if err != nil {
		t.Fatal(err)
	}
	return pin.PiVersion
}

func piOffered(defaultModel string) agentruntime.Offered {
	declared, _ := agentruntime.Declared(agentruntime.Pi)
	return agentruntime.Offered{Capabilities: declared, DefaultModel: defaultModel}
}

// TestCheck: each reference is read as the dispatch gate reads a turn on
// pi -- its model, or pi's default one when it stores none, and its effort
// after translation -- and only what pi cannot run is reported.
func TestCheck(t *testing.T) {
	t.Parallel()
	m := pickModels(t)
	pin := piPin(t)
	const added = "anthropic/claude-next-1"
	for _, tc := range []struct {
		name         string
		defaultModel string
		ref          Reference
		rows         map[string]addedmodel.Stored
		// wantReason is the refusal, "" for a reference pi runs.
		wantReason agentruntime.ModelRefusalReason
		// wantModel is the model checked, when refused.
		wantModel  string
		notChecked bool
	}{
		{name: "a listed model at no effort", ref: Reference{Model: ptr(m.served)}},
		{name: "a listed model at a level it serves", ref: Reference{Model: ptr(m.served), Effort: ptr(m.servedLevels[len(m.servedLevels)-1])}},
		{name: "OpenCode's none runs as off", ref: Reference{Model: ptr(m.served), Effort: ptr("none")}},
		{name: "an effort the model does not serve", ref: Reference{Model: ptr(m.short), Effort: ptr(m.unserved)},
			wantReason: agentruntime.RefusalEffortNotServed, wantModel: m.short},
		{name: "the empty effort", ref: Reference{Model: ptr(m.served), Effort: ptr("")},
			wantReason: agentruntime.RefusalEffortNotServed, wantModel: m.served},
		{name: "a model pi's catalogue does not list", ref: Reference{Model: ptr("anthropic/claude-sonnet-4-5-unlisted")},
			wantReason: agentruntime.RefusalNotInCatalogue, wantModel: "anthropic/claude-sonnet-4-5-unlisted"},
		{name: "a model of a provider outside Narvi's table", ref: Reference{Model: ptr("otherlab/large-1")},
			wantReason: agentruntime.RefusalNotInCatalogue, wantModel: "otherlab/large-1"},
		{name: "a model added in Settings and not active", ref: Reference{Model: ptr(added)},
			rows: map[string]addedmodel.Stored{added: addedModel(pin)}, wantReason: agentruntime.RefusalModelInactive, wantModel: added},
		{name: "a model added in Settings, active, at a kept effort", ref: Reference{Model: ptr(added), Effort: ptr("low")},
			rows: map[string]addedmodel.Stored{added: addedModel(pin, "low", "medium")}},
		{name: "a model added in Settings, active, at an effort its probe did not keep", ref: Reference{Model: ptr(added), Effort: ptr("high")},
			rows: map[string]addedmodel.Stored{added: addedModel(pin, "low", "medium")}, wantReason: agentruntime.RefusalEffortNotServed, wantModel: added},
		{name: "no model stored runs on pi's default model", defaultModel: m.short, ref: Reference{Effort: ptr(m.unserved)},
			wantReason: agentruntime.RefusalEffortNotServed, wantModel: m.short},
		{name: "an empty model stored runs on pi's default model", defaultModel: m.short, ref: Reference{Model: ptr(""), Effort: ptr(m.unserved)},
			wantReason: agentruntime.RefusalEffortNotServed, wantModel: m.short},
		{name: "no model stored and no default model", ref: Reference{Effort: ptr(m.unserved)}, notChecked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ref := tc.ref
			ref.Table, ref.ID, ref.About, ref.Owner = "turns", "row-1", "a pending turn", Owner{Role: OwnerSessionCreator, UserID: "u1"}
			report, err := Check(context.Background(), []Reference{ref}, piOffered(tc.defaultModel), modelcatalog.NewResolver(pin, 3), fakeAdded{rows: tc.rows})
			if err != nil {
				t.Fatal(err)
			}
			if report.Runtime != agentruntime.Pi || report.RuntimeVersion != pin || report.DefaultModel != tc.defaultModel {
				t.Errorf("report names %s %s at default %q, want pi %s at %q", report.Runtime, report.RuntimeVersion, report.DefaultModel, pin, tc.defaultModel)
			}
			if tc.notChecked {
				if report.Checked != 0 || report.NotChecked != 1 || len(report.Refused) != 0 {
					t.Fatalf("checked %d, not checked %d, refused %+v; want it counted as not checked alone", report.Checked, report.NotChecked, report.Refused)
				}
				return
			}
			if report.Checked != 1 || report.NotChecked != 0 {
				t.Fatalf("checked %d, not checked %d; want it checked", report.Checked, report.NotChecked)
			}
			if tc.wantReason == "" {
				if len(report.Refused) != 0 {
					t.Fatalf("refused %+v, want it run", report.Refused)
				}
				return
			}
			if len(report.Refused) != 1 {
				t.Fatalf("refused %+v, want it refused %s", report.Refused, tc.wantReason)
			}
			got := report.Refused[0]
			if got.Reason != tc.wantReason || got.Model != tc.wantModel {
				t.Errorf("refused %s on %s, want %s on %s", got.Reason, got.Model, tc.wantReason, tc.wantModel)
			}
			if got.Table != ref.Table || got.ID != ref.ID || got.About != ref.About || got.Owner != ref.Owner || got.StoredModel != ref.Model || got.Effort != ref.Effort {
				t.Errorf("refused %+v does not carry the reference %+v", got, ref)
			}
			if got.Why == "" || (tc.wantReason == agentruntime.RefusalEffortNotServed && !strings.Contains(got.Why, "`"+*ref.Effort+"`") && *ref.Effort != "") {
				t.Errorf("why %q does not name the refused effort", got.Why)
			}
		})
	}
}

// TestCheck_EveryReferenceInOrder: every reference is checked, and the
// refused ones are reported in the order read.
func TestCheck_EveryReferenceInOrder(t *testing.T) {
	t.Parallel()
	m := pickModels(t)
	refs := []Reference{
		{Table: "turns", ID: "a", Model: ptr("anthropic/unlisted-a")},
		{Table: "sessions", ID: "b", Model: ptr(m.served)},
		{Table: "automations", ID: "c", Model: ptr("anthropic/unlisted-c")},
	}
	report, err := Check(context.Background(), refs, piOffered(""), modelcatalog.NewResolver(piPin(t), 3), fakeAdded{})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range report.Refused {
		ids = append(ids, r.ID)
	}
	if report.Checked != 3 || !slices.Equal(ids, []string{"a", "c"}) {
		t.Errorf("checked %d, refused %v; want 3 checked and a, c refused", report.Checked, ids)
	}
}

// TestCheck_ReadErrorIsReturned: a model added in Settings that cannot be
// read is an error, never a verdict.
func TestCheck_ReadErrorIsReturned(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	_, err := Check(context.Background(), []Reference{{Table: "turns", ID: "a", Model: ptr("anthropic/unlisted")}}, piOffered(""), modelcatalog.NewResolver(piPin(t), 3), fakeAdded{err: boom})
	if !errors.Is(err, boom) {
		t.Fatalf("err %v, want the read's", err)
	}
}

// TestConfigured: pi's default model when set, and the deep review path's
// model and effort as reviewtriage gives them.
func TestConfigured(t *testing.T) {
	t.Parallel()
	_, deepEffort := reviewtriage.ModelAndEffort(reviewtriage.DepthDeep, "")
	if deepEffort == nil {
		t.Fatal("the deep review path names no effort")
	}
	for _, tc := range []struct {
		name, piDefault, deep string
		want                  map[string][2]string
	}{
		{name: "neither set", want: map[string][2]string{ReviewModelDeepVariable: {"", *deepEffort}}},
		{name: "both set", piDefault: "anthropic/a", deep: "anthropic/b",
			want: map[string][2]string{PiDefaultModelVariable: {"anthropic/a", ""}, ReviewModelDeepVariable: {"anthropic/b", *deepEffort}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := map[string][2]string{}
			for _, ref := range Configured(tc.piDefault, tc.deep) {
				if ref.Table != ConfigurationTable || ref.Owner != (Owner{Role: OwnerOperator}) || ref.About == "" {
					t.Errorf("reference %+v is not the operator's configuration", ref)
				}
				var model, effort string
				if ref.Model != nil {
					model = *ref.Model
				}
				if ref.Effort != nil {
					effort = *ref.Effort
				}
				got[ref.ID] = [2]string{model, effort}
			}
			if !maps.Equal(got, tc.want) {
				t.Errorf("configured %v, want %v", got, tc.want)
			}
		})
	}
}

// TestPiAsOffered: pi as the deployment offers it, or its declaration
// with no default model when the deployment does not offer it.
func TestPiAsOffered(t *testing.T) {
	t.Parallel()
	openCode, _ := agentruntime.Declared(agentruntime.OpenCode)
	pi, _ := agentruntime.Declared(agentruntime.Pi)
	withPi, err := agentruntime.NewOffer(agentruntime.OpenCode, map[agentruntime.Name]agentruntime.Offered{
		agentruntime.OpenCode: {Capabilities: openCode}, agentruntime.Pi: {Capabilities: pi, DefaultModel: "anthropic/x"},
	})
	if err != nil {
		t.Fatal(err)
	}
	withoutPi, err := agentruntime.NewOffer(agentruntime.OpenCode, map[agentruntime.Name]agentruntime.Offered{agentruntime.OpenCode: {Capabilities: openCode}})
	if err != nil {
		t.Fatal(err)
	}
	if got := PiAsOffered(withPi); got.DefaultModel != "anthropic/x" || !got.Capabilities.ClosedCatalogue {
		t.Errorf("offered pi %+v, want its default model and pi's declaration", got)
	}
	if got := PiAsOffered(withoutPi); got.DefaultModel != "" || !got.Capabilities.ClosedCatalogue || got.Capabilities.OpenProviders {
		t.Errorf("pi not offered gives %+v, want pi's declaration with no default model", got)
	}
}

// TestReport_JSON: the document's shape, field by field; an empty report
// lists no refusal as an empty array, and a model stored as none is null.
func TestReport_JSON(t *testing.T) {
	t.Parallel()
	report := Report{Runtime: agentruntime.Pi, RuntimeVersion: "1.10.0", DefaultModel: "anthropic/d", Checked: 2, NotChecked: 1, Refused: []Refused{{
		Table: "turns", ID: "t1", About: "a pending turn of session s1", Owner: Owner{Role: OwnerSessionCreator, UserID: "u1", Email: "ada@example.com", Name: "Ada"},
		Model: "anthropic/d", Effort: ptr("max"), Reason: agentruntime.RefusalEffortNotServed, Why: "it does not serve the effort `max`",
	}}, NamesChecked: 4, DroppedNames: []DroppedName{{
		Table: SandboxSecretsTable, ID: "s1", About: "a global sandbox secret", Owner: Owner{Role: OwnerAdministrators}, Name: "HF_TOKEN", Provider: "huggingface", Why: "it is a key variable",
	}}}
	var buf bytes.Buffer
	if err := report.WriteJSON(&buf); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, buf.String())
	}
	want := map[string]any{
		"runtime": "pi", "runtimeVersion": "1.10.0", "defaultModel": "anthropic/d", "checked": float64(2), "notChecked": float64(1),
		"refused": []any{map[string]any{
			"table": "turns", "id": "t1", "about": "a pending turn of session s1",
			"owner": map[string]any{"role": OwnerSessionCreator, "userId": "u1", "email": "ada@example.com", "name": "Ada"},
			"model": "anthropic/d", "storedModel": nil, "effort": "max", "reason": "effort_not_served", "why": "it does not serve the effort `max`",
		}},
		"namesChecked": float64(4),
		"droppedNames": []any{map[string]any{
			"table": "sandbox_secrets", "id": "s1", "about": "a global sandbox secret", "owner": map[string]any{"role": OwnerAdministrators},
			"name": "HF_TOKEN", "provider": "huggingface", "why": "it is a key variable",
		}},
	}
	if gotJSON, wantJSON := mustJSON(t, got), mustJSON(t, want); gotJSON != wantJSON {
		t.Errorf("JSON\n%s\nwant\n%s", gotJSON, wantJSON)
	}

	// A check that refuses nothing.
	m := pickModels(t)
	nothing, err := Check(context.Background(), []Reference{{Table: "turns", ID: "a", Model: ptr(m.served)}}, piOffered(""), modelcatalog.NewResolver(piPin(t), 3), fakeAdded{})
	if err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	if err := nothing.WriteJSON(&buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `"refused": []`) || !strings.Contains(buf.String(), `"droppedNames": []`) {
		t.Errorf("a report refusing nothing reads %s, want refused and droppedNames empty arrays", buf.String())
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestReport_Text: a summary line, then one line per refused reference
// naming where it is stored, its owner, its model and effort, and why.
func TestReport_Text(t *testing.T) {
	t.Parallel()
	report := Report{Runtime: agentruntime.Pi, RuntimeVersion: "1.10.0", Checked: 3, NotChecked: 2, Refused: []Refused{
		{Table: "turns", ID: "t1", About: "a pending turn of session s1", Owner: Owner{Role: OwnerSessionCreator, UserID: "u1", Email: "ada@example.com", Name: "Ada"},
			Model: "anthropic/x", StoredModel: ptr("anthropic/x"), Effort: ptr("max"), Reason: agentruntime.RefusalEffortNotServed, Why: "it does not serve the effort `max` (it serves off, low)"},
		{Table: "automations", ID: "a1", About: `automation "nightly"`, Owner: Owner{Role: OwnerAutomationOwner},
			Model: "anthropic/gone", StoredModel: ptr("anthropic/gone"), Reason: agentruntime.RefusalNotInCatalogue, Why: "its catalogue does not list it"},
		{Table: ConfigurationTable, ID: ReviewModelDeepVariable, About: "a deep review's model and effort", Owner: Owner{Role: OwnerOperator},
			Model: "anthropic/d", Effort: ptr("high"), Reason: agentruntime.RefusalEffortNotServed, Why: "it does not serve the effort `high` (it serves off)"},
	}, NamesChecked: 5, DroppedNames: []DroppedName{
		{Table: SandboxSecretsTable, ID: "s1", About: "a sandbox secret of repo acme/widgets", Owner: Owner{Role: OwnerMaintainers}, Name: "HF_TOKEN", Provider: "huggingface", Why: "it is a key variable"},
	}}
	var buf bytes.Buffer
	if err := report.WriteText(&buf); err != nil {
		t.Fatal(err)
	}
	want := "pi 1.10.0, default model none (NARVI_PI_DEFAULT_MODEL is unset): 3 of 3 references checked cannot run on pi; 2 name no model and were not checked, pi naming no default model.\n" +
		"turns t1 (a pending turn of session s1), owner session creator Ada <ada@example.com>: model anthropic/x at effort \"max\": it does not serve the effort `max` (it serves off, low) [effort_not_served]\n" +
		"automations a1 (automation \"nightly\"), owner automation owner (none recorded): model anthropic/gone: its catalogue does not list it [not_in_catalogue]\n" +
		"configuration NARVI_REVIEW_MODEL_DEEP (a deep review's model and effort), owner operator: model anthropic/d (pi's default) at effort \"high\": it does not serve the effort `high` (it serves off) [effort_not_served]\n" +
		"1 of 5 stored environment variable names checked reach no session.\n" +
		"sandbox_secrets s1 (a sandbox secret of repo acme/widgets), owner maintainers: HF_TOKEN: it is a key variable\n"
	if buf.String() != want {
		t.Errorf("text\n%s\nwant\n%s", buf.String(), want)
	}
}

// TestCheckNames: a stored variable is dropped as the sandbox agent drops
// it: under every provider's key variable, naming the provider whose
// credential replaces it, from every table alike, each saying what to do
// there; under another reserved name, naming no provider; and a lower-case
// name from any but an automation. Every other name is kept, and each is
// counted.
func TestCheckNames(t *testing.T) {
	t.Parallel()
	owner := Owner{Role: OwnerAutomationOwner, UserID: "u1"}
	var names []StoredName
	type key struct{ table, name string }
	want := map[key]string{}
	tables := []string{SandboxSecretsTable, AutomationsTable, AgentConfigsTable, CloudIdentityBindingsTable, ClusterBindingsTable}
	for _, table := range tables {
		for _, p := range providercredential.AllProviders {
			for _, name := range providercredential.EnvVarNames(p) {
				names = append(names, StoredName{Table: table, ID: "r1", About: "a variable", Owner: owner, Name: name})
				want[key{table, name}] = string(p)
			}
		}
		for _, name := range []string{"PATH", "DATABASE_URL", "ZAI_API_KEY", "lower_case"} {
			names = append(names, StoredName{Table: table, ID: "r1", About: "a variable", Owner: owner, Name: name})
		}
		want[key{table, "PATH"}] = ""
		if table != AutomationsTable {
			want[key{table, "lower_case"}] = ""
		}
	}

	var report Report
	report.CheckNames(names)
	got := map[key]string{}
	for _, d := range report.DroppedNames {
		got[key{d.Table, d.Name}] = d.Provider
		if d.ID != "r1" || d.About != "a variable" || d.Owner != owner || d.Why == "" || (d.Provider != "" && (!strings.Contains(d.Why, "`"+d.Provider+"`") || renamed[d.Table] == "" || !strings.HasSuffix(d.Why, renamed[d.Table]))) {
			t.Errorf("dropped %+v does not carry what holds it and why", d)
		}
	}
	if !maps.Equal(got, want) || len(report.DroppedNames) != len(want) {
		t.Errorf("dropped\n%v\nwant\n%v", got, want)
	}
	if report.NamesChecked != len(names) {
		t.Errorf("%d names checked, want %d", report.NamesChecked, len(names))
	}
}
