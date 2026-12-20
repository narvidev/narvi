package httpapi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/authz"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
	"github.com/narvidev/narvi/internal/platform"
)

// TestListDecisionTraceUnits_RefusesBeforeReading: a caller whose role
// does not hold authz.ActionViewAnalytics is refused, and a malformed
// repository or kind is refused, each before the store is touched (the
// handler is given none: reaching it would panic).
func TestListDecisionTraceUnits_RefusesBeforeReading(t *testing.T) {
	tests := []struct {
		name  string
		role  authz.Role
		query string
		want  int
	}{
		{"a role outside the analytics row", authz.Role("guest"), "", http.StatusForbidden},
		{"no role", authz.Role(""), "?repo=acme/app", http.StatusForbidden},
		{"a repository that is not owner/name", authz.RoleViewer, "?repo=acme", http.StatusBadRequest},
		{"a repository with a path", authz.RoleViewer, "?repo=acme/app/extra", http.StatusBadRequest},
		{"a kind that is a sentence", authz.RoleViewer, "?kind=The%20File", http.StatusBadRequest},
		{"a kind past its bound", authz.RoleViewer, "?kind=" + strings.Repeat("a", 33), http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/decision-trace/units"+tt.query, nil)
			req = req.WithContext(platform.WithUser(req.Context(), platform.AuthenticatedUser{ID: "00000000-0000-0000-0000-000000000001", Role: string(tt.role)}))
			rec := httptest.NewRecorder()
			ListDecisionTraceUnits(nil).ServeHTTP(rec, req)
			if rec.Code != tt.want {
				t.Errorf("GET = %d %s, want %d", rec.Code, rec.Body, tt.want)
			}
		})
	}
}

// TestChooseTraceTurns: the aggregate folds the newest turns, whole, at
// most maxTurns of them, while the manifests it reads of them (each turn's
// first perTurn at most) stay within maxSteps, and says when it left a
// turn out. A turn with no manifest (OpenCode's) costs nothing.
func TestChooseTraceTurns(t *testing.T) {
	turns := func(traced ...int32) []sqlcgen.ListDecisionTraceTurnsRow {
		out := make([]sqlcgen.ListDecisionTraceTurnsRow, len(traced))
		for i, n := range traced {
			out[i] = sqlcgen.ListDecisionTraceTurnsRow{Traced: n}
		}
		return out
	}
	tests := []struct {
		name                        string
		rows                        []sqlcgen.ListDecisionTraceTurnsRow
		maxTurns, maxSteps, perTurn int
		want                        int
		truncated                   bool
	}{
		{"none", nil, 3, 10, 5, 0, false},
		{"all within both bounds", turns(4, 0, 6), 3, 10, 10, 3, false},
		{"the step budget stops before a turn that would pass it", turns(4, 0, 7), 3, 10, 10, 2, true},
		{"the step budget reached exactly", turns(4, 6, 0), 3, 10, 10, 3, false},
		{"a turn's read is bounded per turn", turns(4, 50, 3), 3, 10, 6, 2, true},
		{"the per-turn bound lets a long turn in", turns(4, 50), 3, 10, 6, 2, false},
		{"the turn bound, with the turn read past it", turns(0, 0, 0, 0), 3, 10, 5, 3, true},
		{"the newest turn alone past the budget", turns(20), 3, 10, 50, 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chosen, truncated := chooseTraceTurns(tt.rows, tt.maxTurns, tt.maxSteps, tt.perTurn)
			if len(chosen) != tt.want || truncated != tt.truncated {
				t.Errorf("chose %d (truncated %v), want %d (%v)", len(chosen), truncated, tt.want, tt.truncated)
			}
		})
	}
}

// TestDecisionTraceUnitsToDTO: the share is null with no step; an origin's
// empty repository, origin and version are left out rather than served
// empty.
func TestDecisionTraceUnitsToDTO(t *testing.T) {
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	empty := decisionTraceUnitsToDTO(decisiontrace.Aggregate{}, 0, nil, false)
	if empty.Coverage.Share != nil || empty.Since != nil || empty.Origins == nil {
		t.Errorf("an empty aggregate = share %v since %v origins %v; want null, null and []", empty.Coverage.Share, empty.Since, empty.Origins)
	}
	agg := decisiontrace.Aggregate{
		Coverage:    decisiontrace.Coverage{Steps: 4, Traced: 2, Folded: 1},
		OriginCount: 1,
		Origins: []decisiontrace.OriginPresence{{
			OriginKey:    decisiontrace.OriginKey{Kind: decisiontrace.KindToolDeclarations, Origin: "read"},
			Presence:     decisiontrace.Presence{Steps: 1, Turns: 1, Sessions: 1, Entered: 1, FirstSeen: at, LastSeen: at},
			VersionCount: 1,
			Versions:     []decisiontrace.VersionPresence{{Presence: decisiontrace.Presence{Steps: 1}}},
		}},
	}
	got := decisionTraceUnitsToDTO(agg, 2, &at, true)
	o := got.Origins[0]
	switch {
	case got.Coverage.Share == nil || *got.Coverage.Share != 0.25:
		t.Errorf("share = %v, want 0.25", got.Coverage.Share)
	case o.Repo != nil || o.Origin == nil || *o.Origin != "read" || o.Versions[0].Version != nil:
		t.Errorf("origin = repo %v origin %v version %v; want no repo, read, no version", o.Repo, o.Origin, o.Versions[0].Version)
	case got.Turns != 2 || !got.Truncated || got.Since == nil || !got.Since.Equal(at):
		t.Errorf("turns %d truncated %v since %v", got.Turns, got.Truncated, got.Since)
	}
}

// TestStepPresences reads a stored manifest row as the aggregate takes it,
// and refuses one whose units do not decode.
func TestStepPresences(t *testing.T) {
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	row := sqlcgen.ListTurnStepManifestsRow{
		StepID: "m2.s", Lane: "sub", StepIndex: 2, Capture: "recorded", Segmented: true,
		Entered:      []byte(`[{"ordinal":3,"kind":"adr","origin":"docs/adr/1.md","repo":"app","version":"` + strings.Repeat("d", 40) + `"}]`),
		LeftOrdinals: []int32{1, 2}, CreatedAt: pgtype.Timestamptz{Time: at, Valid: true},
	}
	got, err := stepPresences([]sqlcgen.ListTurnStepManifestsRow{row})
	if err != nil {
		t.Fatal(err)
	}
	s := got[0]
	if fmt.Sprintf("%v %v %v %v %v %v %v %v", s.Lane, s.Index, s.Capture, s.Segmented, s.Rebased, s.Left, s.Entered[0].Origin, s.RecordedAt.Equal(at)) !=
		"sub 2 recorded true false [1 2] docs/adr/1.md true" {
		t.Errorf("step = %+v", s)
	}
	row.Entered = []byte(`{`)
	if _, err := stepPresences([]sqlcgen.ListTurnStepManifestsRow{row}); err == nil {
		t.Error("units that do not decode were read")
	}
}
