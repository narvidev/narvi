package ops

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// routeAuditFixture is the registered routes, action literals and plan
// titles every TestCheckRouteAudits case starts from.
func routeAuditFixture() (map[string]RegisteredRoute, AuditActionLiterals, map[string]string) {
	registered := map[string]RegisteredRoute{
		"GET /api/things":          {Method: "GET", Path: "/api/things", File: "serve.go", Line: 1},
		"POST /api/things":         {Method: "POST", Path: "/api/things", File: "serve.go", Line: 2},
		"PUT /api/things/{id}":     {Method: "PUT", Path: "/api/things/{id}", File: "serve.go", Line: 3},
		"DELETE /api/things/{id}":  {Method: "DELETE", Path: "/api/things/{id}", File: "serve.go", Line: 4},
		"PATCH /api/things/{id}":   {Method: "PATCH", Path: "/api/things/{id}", File: "serve.go", Line: 5},
		"POST /webhooks/somewhere": {Method: "POST", Path: "/webhooks/somewhere", File: "serve.go", Line: 6},
		"GET /api/things/callback": {Method: "GET", Path: "/api/things/callback", File: "serve.go", Line: 7},
	}
	actions := AuditActionLiterals{
		Literals: map[string]bool{"thing.created": true, "thing.updated": true, "thing.deleted": true, "thing.linked": true, "name": true, "merge_pr": true},
		Prefixes: map[string]bool{"thing.": true},
	}
	titles := map[string]string{
		"10": "a row still to ship",
		"11": "a row that shipped (shipped)",
		"12": "a row in pull requests (PRs 1-2 of 3 shipped: some)",
		"13": "a row fully shipped (PRs 1-3 of 3 shipped: all)",
	}
	return registered, actions, titles
}

// routeAuditBaseWritingGETs is the GET route of routeAuditFixture whose
// handler writes.
func routeAuditBaseWritingGETs() []string {
	return []string{"GET /api/things/callback"}
}

// routeAuditBaseRegister binds every writing route of routeAuditFixture.
func routeAuditBaseRegister() []RouteAudit {
	return []RouteAudit{
		{Route: "POST /api/things", Actions: []string{"thing.created"}},
		{Route: "PUT /api/things/{id}", Actions: []string{"thing.updated"}},
		{Route: "DELETE /api/things/{id}", Actions: []string{"thing.deleted"}},
		{Route: "PATCH /api/things/{id}", Actions: []string{"thing.patched"}},
		{Route: "POST /webhooks/somewhere", Exempt: ExemptProvider, Reason: "an external system's signed delivery, never a person's session"},
		{Route: "GET /api/things/callback", Actions: []string{"thing.linked"}},
	}
}

func TestCheckRouteAudits(t *testing.T) {
	const reason = "a reason long enough to say why the route records nothing"
	tests := []struct {
		name   string
		mutate func([]RouteAudit) []RouteAudit
		gets   func([]string) []string // the writing GETs; unchanged when nil
		want   []string                // "kind route", in order
	}{
		{
			name:   "every writing route bound or exempt passes",
			mutate: func(r []RouteAudit) []RouteAudit { return r },
		},
		{
			name:   "a writing route bound to nothing fails",
			mutate: func(r []RouteAudit) []RouteAudit { return r[1:] },
			want:   []string{"unbound POST /api/things"},
		},
		{
			name: "an entry naming no registered route is stale",
			mutate: func(r []RouteAudit) []RouteAudit {
				return append(r, RouteAudit{Route: "POST /api/gone", Actions: []string{"thing.created"}})
			},
			want: []string{"stale POST /api/gone"},
		},
		{
			name: "an exemption naming no registered route is stale",
			mutate: func(r []RouteAudit) []RouteAudit {
				return append(r, RouteAudit{Route: "POST /webhooks/gone", Exempt: ExemptProvider, Reason: reason})
			},
			want: []string{"stale POST /webhooks/gone"},
		},
		{
			name: "a writing GET bound to nothing fails",
			mutate: func(r []RouteAudit) []RouteAudit {
				return r[:len(r)-1]
			},
			want: []string{"unbound GET /api/things/callback"},
		},
		{
			name:   "a GET entry outside the writing GETs is stale",
			mutate: func(r []RouteAudit) []RouteAudit { return r },
			gets:   func([]string) []string { return nil },
			want:   []string{"stale GET /api/things/callback"},
		},
		{
			name:   "a writing GET naming no registered GET route is stale",
			mutate: func(r []RouteAudit) []RouteAudit { return r },
			gets:   func(g []string) []string { return append(g, "GET /api/gone", "POST /api/things") },
			want:   []string{"stale GET /api/gone", "stale POST /api/things"},
		},
		{
			name:   "a writing GET named twice fails",
			mutate: func(r []RouteAudit) []RouteAudit { return r },
			gets:   func(g []string) []string { return append(g, "GET /api/things/callback") },
			want:   []string{"duplicate GET /api/things/callback"},
		},
		{
			name: "an entry naming a reading route is stale",
			mutate: func(r []RouteAudit) []RouteAudit {
				return append(r, RouteAudit{Route: "GET /api/things", Actions: []string{"thing.created"}})
			},
			want: []string{"stale GET /api/things"},
		},
		{
			name: "a route named twice fails",
			mutate: func(r []RouteAudit) []RouteAudit {
				return append(r, RouteAudit{Route: "POST /api/things", Actions: []string{"thing.created"}})
			},
			want: []string{"duplicate POST /api/things"},
		},
		{
			name: "actions and an exemption together fail",
			mutate: func(r []RouteAudit) []RouteAudit {
				r[0].Exempt, r[0].Reason = ExemptNoState, reason
				return r
			},
			want: []string{"shape POST /api/things"},
		},
		{
			name: "neither actions nor an exemption fails",
			mutate: func(r []RouteAudit) []RouteAudit {
				r[0].Actions = nil
				return r
			},
			want: []string{"shape POST /api/things"},
		},
		{
			name: "a later row named outside later_step fails",
			mutate: func(r []RouteAudit) []RouteAudit {
				r[4].LaterStep = "a row still to ship"
				return r
			},
			want: []string{"shape POST /webhooks/somewhere"},
		},
		{
			name: "an exemption outside the closed list fails",
			mutate: func(r []RouteAudit) []RouteAudit {
				r[4].Exempt = "internal_only"
				return r
			},
			want: []string{"unknown_kind POST /webhooks/somewhere"},
		},
		{
			name: "a short reason fails",
			mutate: func(r []RouteAudit) []RouteAudit {
				r[4].Reason = "a webhook"
				return r
			},
			want: []string{"reason POST /webhooks/somewhere"},
		},
		{
			name: "a stock non-answer fails",
			mutate: func(r []RouteAudit) []RouteAudit {
				r[4].Reason = "internal; internal only; n/a; not applicable; todo"
				return r
			},
			want: []string{"reason POST /webhooks/somewhere"},
		},
		{
			name: "a malformed action fails",
			mutate: func(r []RouteAudit) []RouteAudit {
				r[0].Actions = []string{"ThingCreated"}
				r[1].Actions = []string{"thing..updated"}
				return r
			},
			want: []string{"action_shape POST /api/things", "action_shape PUT /api/things/{id}"},
		},
		{
			name: "a bare word fails even when a literal carries it, an undotted action passes",
			mutate: func(r []RouteAudit) []RouteAudit {
				r[0].Actions = []string{"name"}
				r[1].Actions = []string{"merge_pr"}
				return r
			},
			want: []string{"action_shape POST /api/things"},
		},
		{
			name: "an action no production literal carries fails",
			mutate: func(r []RouteAudit) []RouteAudit {
				r[0].Actions = []string{"widget.created"}
				return r
			},
			want: []string{"action_unrecorded POST /api/things"},
		},
		{
			name: "an action under a computed prefix passes, the bare prefix does not",
			mutate: func(r []RouteAudit) []RouteAudit {
				r[3].Actions = []string{"thing.patched", "thing."}
				return r
			},
			want: []string{"action_shape PATCH /api/things/{id}"},
		},
		{
			name: "a later_step exemption on a row still to ship passes",
			mutate: func(r []RouteAudit) []RouteAudit {
				r[0] = RouteAudit{Route: "POST /api/things", Exempt: ExemptLaterStep, LaterStep: "a row still to ship", Reason: reason}
				r[1] = RouteAudit{Route: "PUT /api/things/{id}", Exempt: ExemptLaterStep, LaterStep: "a row in pull requests", Reason: reason}
				return r
			},
		},
		{
			name: "a later_step exemption naming no row fails",
			mutate: func(r []RouteAudit) []RouteAudit {
				r[0] = RouteAudit{Route: "POST /api/things", Exempt: ExemptLaterStep, Reason: reason}
				r[1] = RouteAudit{Route: "PUT /api/things/{id}", Exempt: ExemptLaterStep, LaterStep: "a renamed row", Reason: reason}
				return r
			},
			want: []string{"later_step POST /api/things", "later_step PUT /api/things/{id}"},
		},
		{
			name: "a later_step exemption on a shipped row fails",
			mutate: func(r []RouteAudit) []RouteAudit {
				r[0] = RouteAudit{Route: "POST /api/things", Exempt: ExemptLaterStep, LaterStep: "a row that shipped", Reason: reason}
				r[1] = RouteAudit{Route: "PUT /api/things/{id}", Exempt: ExemptLaterStep, LaterStep: "a row fully shipped", Reason: reason}
				return r
			},
			want: []string{"later_step POST /api/things", "later_step PUT /api/things/{id}"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			registered, actions, titles := routeAuditFixture()
			gets := routeAuditBaseWritingGETs()
			if tt.gets != nil {
				gets = tt.gets(gets)
			}
			errs := CheckRouteAudits(registered, tt.mutate(routeAuditBaseRegister()), gets, actions, titles)
			got := make([]string, len(errs))
			for i, e := range errs {
				got[i] = e.Kind + " " + e.Route
			}
			if strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
				t.Errorf("CheckRouteAudits =\n%s\nwant\n%s\nerrors: %v", strings.Join(got, "\n"), strings.Join(tt.want, "\n"), errs)
			}
		})
	}
}

func TestPlanRowShipped(t *testing.T) {
	tests := []struct {
		title string
		want  bool
	}{
		{"why an automation did, or did not, run is answerable afterwards", false},
		{"the session read names its creator (shipped)", true},
		{"warm boot: dependency-work reduction (3 PRs (a)+(b)+(c) all shipped)", true},
		{"telemetry (PR 1 of 6 shipped: readers)", false},
		{"pi is pinned once (PRs 1-4 of 4 shipped: pi 1.8.0)", true},
		{"a model router (PRs 1-3 of 6 shipped: the plan)", false},
		{"pi replaces OpenCode (PRs 1 to 6, 7a and 7c of 17 shipped: an effort)", false},
		{"a row (PRs 1 to 3 of 3 shipped: done)", true},
	}
	for _, tt := range tests {
		if got := planRowShipped(tt.title); got != tt.want {
			t.Errorf("planRowShipped(%q) = %v, want %v", tt.title, got, tt.want)
		}
	}
}

func TestScanAuditActionLiterals(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"a.go": `package a
const actionSet = "thing.set"
func f(verdict string) { record("plan." + verdict); record("Not An Action"); record("x.y.z"); record("name"); record("merge_pr") }
func record(string) {}
`,
		"a_test.go": `package a
const testOnly = "test.only"
`,
		"register/r.go": `package register
var bound = []string{"register.only"}
`,
	}
	for name, src := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ScanAuditActionLiterals([]string{filepath.Join(dir, "register")}, dir)
	if err != nil {
		t.Fatalf("ScanAuditActionLiterals: %v", err)
	}
	for _, tt := range []struct {
		action string
		want   bool
	}{
		{"thing.set", true},
		{"x.y.z", true},
		{"plan.approve", true},
		{"plan.", false},
		{"test.only", false},
		{"register.only", false},
		{"Not An Action", false},
		{"other.set", false},
		{"name", false},
		{"merge_pr", true},
	} {
		if r := got.recorded(tt.action); r != tt.want {
			t.Errorf("recorded(%q) = %v, want %v (literals %v, prefixes %v)", tt.action, r, tt.want, got.Literals, got.Prefixes)
		}
	}
}

// TestEveryWritingRouteIsAudited is technical plan §51.2's check on the
// real tree: every writing route controlplane registers (a writing method,
// or a GET of WritingGETs) is bound in
// RouteAudits to the audit actions its handler records, or exempt with a
// kind and a reason; every entry names a registered writing route; every
// bound action is carried by production code; and a later_step exemption
// names a plan row that has not shipped.
func TestEveryWritingRouteIsAudited(t *testing.T) {
	root := repoRoot(t)
	registered, err := ScanRegisteredRoutes(filepath.Join(root, "controlplane"))
	if err != nil {
		t.Fatalf("ScanRegisteredRoutes: %v", err)
	}
	actions, err := ScanAuditActionLiterals(
		[]string{filepath.Join(root, "internal", "ops")},
		filepath.Join(root, "internal"),
		filepath.Join(root, "cmd"),
		filepath.Join(root, "controlplane"),
	)
	if err != nil {
		t.Fatalf("ScanAuditActionLiterals: %v", err)
	}
	titles, err := LoadPlanStepTitles(root)
	if err != nil {
		t.Fatalf("LoadPlanStepTitles: %v", err)
	}

	writing, exempt := 0, map[string]int{}
	for _, reg := range registered {
		if writingMethods[reg.Method] {
			writing++
		}
	}
	if writing == 0 {
		t.Fatal("ScanRegisteredRoutes found no writing route: a scan-path bug")
	}
	writing += len(WritingGETs)
	for _, e := range CheckRouteAudits(registered, RouteAudits, WritingGETs, actions, titles) {
		t.Error(e)
	}
	for _, e := range RouteAudits {
		if e.Exempt != "" {
			exempt[e.Exempt]++
		}
	}
	t.Logf("%d writing routes, %d entries, exempt by kind: %v", writing, len(RouteAudits), exempt)
}
