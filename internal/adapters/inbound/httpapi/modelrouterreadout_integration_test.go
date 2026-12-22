//go:build integration

// Integration tests for technical plan §50.6 at the HTTP edge: the model
// router's readout, GET /api/model-router/readout, counts what the router
// recorded under one version through the real store, suggests calibration
// factors from the labelled sessions of the version's rater, replays
// another version over the same sessions, and carries no content; an
// administrator labels a rated session through PUT
// /api/model-router/sessions/{sessionID}/label, audited, which changes
// nothing a session runs.
package httpapi_test

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/inbound/httpapi"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/platform"
)

// readoutPromptMarker is in every seeded turn's prompt; the readout must
// never carry it.
const readoutPromptMarker = "READOUT-PROMPT-MARKER-7f3a"

// routingSeed is one session_routing row to seed, under version (an
// invalid id for none). Empty strings and nil pointers are NULL; ago is how
// long before now the session was considered.
type routingSeed struct {
	version    pgtype.UUID
	reason     string
	answer     string
	late       bool
	latency    *int64
	cost       *float64
	raw        string
	calibrated string
	level      string
	pickModel  string
	pickEffort string
	pickSource string
	label      string
	labelledBy pgtype.UUID
	ago        time.Duration
}

// seedRouting creates a session and seeds its session_routing row.
func seedRouting(ctx context.Context, t *testing.T, rig testRig, s routingSeed) sqlcgen.Session {
	t.Helper()
	session := rig.createSession(ctx, t)
	if _, err := rig.pool.Exec(ctx, `INSERT INTO session_routing (session_id, mode, parameters_id, considered_at, reason, decided_at,
		rater_model, rating_started_at, answered_at, answer, latency_ms, cost_usd, raw_distribution, late, level,
		calibrated_distribution, pick_model, pick_effort, pick_source, label_level, labelled_at, labelled_by)
		VALUES ($1, 'shadow', $2, now() - make_interval(secs => $3::float8), NULLIF($4::text, ''), CASE WHEN $4::text = '' THEN NULL ELSE now() END,
		'anthropic/rater-small', now(), CASE WHEN $5::text = '' THEN NULL ELSE now() END, NULLIF($5::text, ''), $6::bigint, $7::numeric,
		NULLIF($8::text, '')::jsonb, $9, NULLIF($10::text, ''), NULLIF($11::text, '')::jsonb, NULLIF($12::text, ''), NULLIF($13::text, ''),
		NULLIF($14::text, ''), NULLIF($15::text, ''), CASE WHEN $15::text = '' THEN NULL ELSE now() END, $16)`,
		session.ID, s.version, s.ago.Seconds(), s.reason, s.answer, s.latency, s.cost, s.raw, s.late, s.level,
		s.calibrated, s.pickModel, s.pickEffort, s.pickSource, s.label, s.labelledBy); err != nil {
		t.Fatalf("seed a session's routing: %v", err)
	}
	return session
}

// seedRouterTurn creates a turn of session whose prompt holds
// readoutPromptMarker, recording pick and ran ("" for NULL) under version.
func seedRouterTurn(ctx context.Context, t *testing.T, rig testRig, session sqlcgen.Session, version pgtype.UUID, pick, ran string) {
	t.Helper()
	turn, err := narvipg.NewTurnStore(rig.pool).Create(ctx, sqlcgen.CreateTurnParams{
		SessionID: session.ID, Status: sqlcgen.TurnStatusPending, Prompt: strPtrRead("please fix " + readoutPromptMarker),
	})
	if err != nil {
		t.Fatalf("create a turn: %v", err)
	}
	if _, err := rig.pool.Exec(ctx, `UPDATE turns SET router_mode = 'shadow', router_applied = false, router_reason = 'session_pick',
		router_pick_model = NULLIF($2::text, ''), router_parameters_id = $3, router_ran_model = NULLIF($4::text, '') WHERE id = $1`,
		turn.ID, pick, version, ran); err != nil {
		t.Fatalf("record a turn's router columns: %v", err)
	}
}

// saveRouterVersion saves params as a version through the route and
// returns its id.
func saveRouterVersion(t *testing.T, rig testRig, token, params string) pgtype.UUID {
	t.Helper()
	var saved restdtos.ModelRouterVersion
	if status := rig.doJSON(t, http.MethodPost, "/api/model-router/parameters", versionBody(params, ""), &saved, token); status != http.StatusCreated {
		t.Fatalf("save a version: status %d, want 201", status)
	}
	var id pgtype.UUID
	if err := id.Scan(saved.Id); err != nil {
		t.Fatal(err)
	}
	return id
}

// tableDigest is the md5 of every row of a query's text form, in order:
// two digests are equal when nothing it reads changed.
func tableDigest(ctx context.Context, t *testing.T, rig testRig, query string) string {
	t.Helper()
	var digest *string
	if err := rig.pool.QueryRow(ctx, `SELECT md5(string_agg(x::text, '|' ORDER BY x::text)) FROM (`+query+`) x`).Scan(&digest); err != nil {
		t.Fatalf("digest %q: %v", query, err)
	}
	if digest == nil {
		return ""
	}
	return *digest
}

// routerRunDigests are digests of everything a session runs on or the
// router decided: every column of session_routing but the label's, and
// every turn.
func routerRunDigests(ctx context.Context, t *testing.T, rig testRig) [2]string {
	return [2]string{
		tableDigest(ctx, t, rig, `SELECT session_id, mode, mode_generation, parameters_id, considered_at, reason, rater_model, rating_started_at,
			answered_at, answer, latency_ms, cost_usd, raw_distribution, late, ready_at, decided_at, level, calibrated_distribution,
			pick_model, pick_effort, pick_source, default_cause FROM session_routing`),
		tableDigest(ctx, t, rig, `SELECT * FROM turns`),
	}
}

func ptrInt64(v int64) *int64       { return &v }
func ptrFloat64(v float64) *float64 { return &v }

// nearReadout reports whether a and b agree to 1e-9.
func nearReadout(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestModelRouterReadout_ThroughTheStore(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	seedServeTestModels(ctx, t, rig)
	admin, adminToken := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	_, viewerToken := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleViewer)

	// P, uncalibrated and active; C, P calibrated, the same rater; D, P
	// with another instruction.
	p := saveRouterVersion(t, rig, adminToken, routerParams)
	c := saveRouterVersion(t, rig, adminToken, strings.Replace(routerParams, `"calibration": null`, `"calibration": {"XS": 1, "S": 1, "M": 1, "L": 1, "XL": 1}`, 1))
	d := saveRouterVersion(t, rig, adminToken, strings.Replace(routerParams, "not how many tool calls it might take.", "and nothing else.", 1))
	if status := rig.doJSON(t, http.MethodPost, "/api/model-router/parameters/"+p.String()+"/activate", nil, nil, adminToken); status != http.StatusOK {
		t.Fatalf("activate P: status %d, want 200", status)
	}

	const fable, live = "anthropic/claude-fable-5", "anthropic/claude-live-1"
	xs := `{"XS": 0.9, "S": 0.1, "M": 0, "L": 0, "XL": 0}`
	// s1's calibrated distribution differs from its stated one: the
	// suggested factors read the stated one.
	s1 := seedRouting(ctx, t, rig, routingSeed{version: p, reason: "rated", answer: "answered", latency: ptrInt64(100), cost: ptrFloat64(0.001),
		raw: xs, calibrated: `{"XS": 0.5, "S": 0.5, "M": 0, "L": 0, "XL": 0}`, level: "XS", pickModel: fable, pickEffort: "low", pickSource: "level",
		label: "S", labelledBy: admin.ID})
	seedRouting(ctx, t, rig, routingSeed{version: p, reason: "uncalibrated", answer: "answered", latency: ptrInt64(300),
		raw: `{"XS": 0.1, "S": 0.1, "M": 0.6, "L": 0.1, "XL": 0.1}`, level: "L", pickModel: live, pickEffort: "medium", pickSource: "level",
		label: "M", labelledBy: admin.ID})
	seedRouting(ctx, t, rig, routingSeed{version: p, reason: "rating_late", level: "L", pickModel: live, pickEffort: "medium", pickSource: "level"})
	// decided late, its answer recorded after: replayed late, never as
	// the XS it stated.
	seedRouting(ctx, t, rig, routingSeed{version: p, reason: "rating_late", answer: "answered", late: true, latency: ptrInt64(900), cost: ptrFloat64(0.004),
		raw: `{"XS": 1, "S": 0, "M": 0, "L": 0, "XL": 0}`, level: "L", pickModel: live, pickEffort: "medium", pickSource: "level"})
	seedRouting(ctx, t, rig, routingSeed{version: p, reason: "rating_failed", answer: "failed", latency: ptrInt64(50), level: "L", pickModel: live, pickEffort: "medium", pickSource: "level"})
	s6 := seedRouting(ctx, t, rig, routingSeed{version: p, reason: "explicit_choice"})
	seedRouting(ctx, t, rig, routingSeed{version: p}) // in flight
	s10 := seedRouting(ctx, t, rig, routingSeed{version: p, reason: "rated", answer: "answered", latency: ptrInt64(200), cost: ptrFloat64(0.002),
		raw: `{"XS": 1, "S": 0, "M": 0, "L": 0, "XL": 0}`, level: "XS", pickModel: fable, pickEffort: "low", pickSource: "level", ago: 10 * 24 * time.Hour})
	// considered before the readout's 30-day window: never counted, its
	// label and its turn neither.
	old := seedRouting(ctx, t, rig, routingSeed{version: p, reason: "rated", answer: "answered", latency: ptrInt64(5000), cost: ptrFloat64(0.5),
		raw: `{"XS": 0, "S": 0, "M": 0, "L": 0, "XL": 1}`, level: "XS", pickModel: fable, pickEffort: "low", pickSource: "level",
		label: "XL", labelledBy: admin.ID, ago: 40 * 24 * time.Hour})
	// not P's sessions: two labelled under C (the same rater, counted in
	// the suggestion; one two days ago), one under D (another instruction,
	// not counted), one with no version.
	seedRouting(ctx, t, rig, routingSeed{version: c, reason: "rated", answer: "answered", latency: ptrInt64(10),
		raw: `{"XS": 0.2, "S": 0.2, "M": 0.2, "L": 0.2, "XL": 0.2}`, level: "L", pickModel: live, pickEffort: "medium", pickSource: "level",
		label: "L", labelledBy: admin.ID})
	seedRouting(ctx, t, rig, routingSeed{version: c, reason: "rated", answer: "answered", latency: ptrInt64(10),
		raw: `{"XS": 0.5, "S": 0.5, "M": 0, "L": 0, "XL": 0}`, level: "XS", pickModel: fable, pickEffort: "low", pickSource: "level",
		label: "XS", labelledBy: admin.ID, ago: 2 * 24 * time.Hour})
	seedRouting(ctx, t, rig, routingSeed{version: d, reason: "rated", answer: "answered", latency: ptrInt64(10),
		raw: `{"XS": 1, "S": 0, "M": 0, "L": 0, "XL": 0}`, level: "XS", pickModel: fable, pickEffort: "low", pickSource: "level",
		label: "XL", labelledBy: admin.ID})
	seedRouting(ctx, t, rig, routingSeed{reason: "no_parameters"})

	seedRouterTurn(ctx, t, rig, s1, p, fable, fable)
	seedRouterTurn(ctx, t, rig, s1, p, fable, "anthropic/claude-default-1")
	seedRouterTurn(ctx, t, rig, s6, p, "", "anthropic/claude-other-1")
	seedRouterTurn(ctx, t, rig, s10, p, fable, fable)
	seedRouterTurn(ctx, t, rig, old, p, fable, fable)

	before := routerRunDigests(ctx, t, rig)
	read := func(t *testing.T, query string) (restdtos.ModelRouterReadout, string) {
		t.Helper()
		res := routerDo(t, rig, http.MethodGet, "/api/model-router/readout"+query, nil, viewerToken)
		if res.Code != http.StatusOK {
			t.Fatalf("GET readout%s: status %d, body %s; want 200", query, res.Code, res.Body.String())
		}
		text := res.Body.String()
		var got restdtos.ModelRouterReadout
		if err := json.Unmarshal([]byte(text), &got); err != nil {
			t.Fatalf("decode the readout: %v\n%s", err, text)
		}
		return got, text
	}

	// windowStart reports whether since is the readout's window's start,
	// 30 days before the read, to a minute.
	windowStart := func(since time.Time) bool {
		d := time.Since(since) - 30*24*time.Hour
		return d > -time.Minute && d < time.Minute
	}

	t.Run("every count of the version, through the store", func(t *testing.T) {
		got, text := read(t, "?parameters="+p.String())
		if got.Version.Id != p.String() || !windowStart(got.Since) || got.WindowDays != 30 || got.Truncated || got.Suggestion.Truncated {
			t.Fatalf("version %+v, since %v, window %d days, truncated %v and %v; want P from the window's start, 30 days, nothing left out",
				got.Version, got.Since, got.WindowDays, got.Truncated, got.Suggestion.Truncated)
		}
		if got.Sessions.Total != 8 || got.Sessions.Undecided != 1 {
			t.Fatalf("sessions %+v, want 8 with 1 undecided", got.Sessions)
		}
		wantReasons := []restdtos.ModelRouterReadoutReasonCount{
			{Reason: "explicit_choice", Count: 1}, {Reason: "rated", Count: 2}, {Reason: "rating_late", Count: 2},
			{Reason: "rating_failed", Count: 1}, {Reason: "uncalibrated", Count: 1},
		}
		if len(got.Sessions.ByReason) != len(wantReasons) {
			t.Fatalf("byReason %+v, want %+v", got.Sessions.ByReason, wantReasons)
		}
		for i, w := range wantReasons {
			if got.Sessions.ByReason[i] != w {
				t.Fatalf("byReason %+v, want %+v", got.Sessions.ByReason, wantReasons)
			}
		}
		if got.RatedByLevel != (restdtos.ModelRouterLevelCounts{XS: 2}) {
			t.Fatalf("ratedByLevel %+v, want XS 2", got.RatedByLevel)
		}
		r := got.Ratings
		if r.Answered != 4 || r.Failed != 1 || r.AnsweredLate != 1 || r.UnpricedCalls != 2 || !nearReadout(r.CostUsd, 0.007) {
			t.Fatalf("ratings %+v, want 4 answered, 1 failed, 1 late, 2 unpriced, 0.007 USD", r)
		}
		if r.LatencyMedianMs == nil || *r.LatencyMedianMs != 200 || r.LatencyP95Ms == nil || *r.LatencyP95Ms != 900 {
			t.Fatalf("latency median %v, p95 %v; want 200, 900", r.LatencyMedianMs, r.LatencyP95Ms)
		}
		if len(got.Picks) != 2 || *got.Picks[0].Model != live || got.Picks[0].Count != 4 || *got.Picks[1].Model != fable || got.Picks[1].Count != 2 ||
			*got.Picks[1].Effort != "low" || got.Picks[1].Source != "level" {
			t.Fatalf("picks %s, want the live model 4 times then fable at low twice", readoutJSON(t, got.Picks))
		}
		if got.Turns != (restdtos.ModelRouterReadoutTurns{WithPick: 3, RanPick: 2}) {
			t.Fatalf("turns %+v, want 3 with a pick, 2 ran it (none of the session before the window)", got.Turns)
		}
		if got.Labels.Count != 2 || len(got.Labels.ByLevel) != 2 ||
			got.Labels.ByLevel[0] != (restdtos.ModelRouterReadoutLabelCell{Level: "XS", Label: "S", Count: 1}) ||
			got.Labels.ByLevel[1] != (restdtos.ModelRouterReadoutLabelCell{Level: "L", Label: "M", Count: 1}) {
			t.Fatalf("labels %+v, want XS labelled S and L labelled M", got.Labels)
		}
		// The suggestion counts P's two labels and C's two (the same
		// rater), never D's nor the one before the window: stated sums XS
		// 1.7, S 0.9, M 0.8, L 0.3, XL 0.3 over 4, one label at each of XS
		// to L, so each factor is 1 over its level's sum.
		s := got.Suggestion
		if s.RaterModel != "anthropic/rater-small" || s.Labels != 4 || s.LabelsByLevel != (restdtos.ModelRouterLevelCounts{XS: 1, S: 1, M: 1, L: 1}) || s.Factors == nil {
			t.Fatalf("suggestion %s, want 4 labels of the rater, one each at XS, S, M and L", readoutJSON(t, s))
		}
		f := s.Factors
		if !nearReadout(f.XS, 1/1.7) || !nearReadout(f.S, 1/0.9) || !nearReadout(f.M, 1.25) || !nearReadout(f.L, 1/0.3) || !nearReadout(f.XL, 1) {
			t.Fatalf("factors %+v, want XS 0.59, S 1.11, M 1.25, L 3.33, XL 1", *f)
		}
		if got.Compare != nil {
			t.Fatalf("compare %+v, want null with none named", got.Compare)
		}
		if got.EstimatedPickCost.Status != "not_measured" || got.EstimatedPickCost.Usd != nil {
			t.Fatalf("estimated cost %+v, want not measured", got.EstimatedPickCost)
		}
		for _, forbidden := range []string{readoutPromptMarker, "please fix", "Rate how hard", s1.ID.String(), old.ID.String()} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("the readout carries %q, which is content: %s", forbidden, text)
			}
		}
	})

	t.Run("no version named reads the active one", func(t *testing.T) {
		got, _ := read(t, "")
		if got.Version.Id != p.String() || got.Sessions.Total != 8 {
			t.Fatalf("version %+v, %d sessions; want P's 8", got.Version, got.Sessions.Total)
		}
	})

	t.Run("since leaves out the sessions considered before it, their turns and labels", func(t *testing.T) {
		asked := time.Now().Add(-24 * time.Hour).UTC().Truncate(time.Second)
		got, _ := read(t, "?since="+asked.Format(time.RFC3339))
		if !got.Since.Equal(asked) || got.Sessions.Total != 7 || got.RatedByLevel.XS != 1 || got.Ratings.Answered != 3 {
			t.Fatalf("since %v: %d sessions, XS %d, %d answered; want %v, 7, 1, 3", got.Since, got.Sessions.Total, got.RatedByLevel.XS, got.Ratings.Answered, asked)
		}
		if got.Turns != (restdtos.ModelRouterReadoutTurns{WithPick: 2, RanPick: 1}) {
			t.Fatalf("turns %+v, want 2 with a pick, 1 ran it: not the turn of the session ten days ago", got.Turns)
		}
		// C's label two days ago is left out: the three others, as before
		// it, S's factor 2.5.
		if s := got.Suggestion; s.Labels != 3 || s.LabelsByLevel != (restdtos.ModelRouterLevelCounts{S: 1, M: 1, L: 1}) || s.Factors == nil || !nearReadout(s.Factors.S, 2.5) {
			t.Fatalf("suggestion %s, want 3 labels, one each at S, M and L, S at 2.5", readoutJSON(t, s))
		}
	})

	t.Run("a since further back than the window reads from the window's start", func(t *testing.T) {
		got, _ := read(t, "?since="+time.Now().Add(-60*24*time.Hour).UTC().Format(time.RFC3339))
		if !windowStart(got.Since) || got.Sessions.Total != 8 || got.Turns.WithPick != 3 || got.Labels.Count != 2 || got.Suggestion.Labels != 4 {
			t.Fatalf("since %v: %d sessions, %d turns with a pick, %d labels, %d suggestion labels; want the window's start, 8, 3, 2, 4",
				got.Since, got.Sessions.Total, got.Turns.WithPick, got.Labels.Count, got.Suggestion.Labels)
		}
	})

	t.Run("a person's own credential is never the replay's", func(t *testing.T) {
		// Only the administrator's own key is stored for the versions'
		// provider: as in a session, no model of it is picked, every
		// session replays on the default.
		if _, err := rig.pool.Exec(ctx, `INSERT INTO provider_credentials (scope, scope_target_id, provider, value_encrypted) VALUES ('user', $1, 'anthropic', '\x00')`, admin.ID.String()); err != nil {
			t.Fatalf("store a person's own credential: %v", err)
		}
		got, _ := read(t, "?parameters="+p.String()+"&compare="+c.String())
		cmp := got.Compare
		if cmp == nil || !cmp.Comparable || cmp.Sessions != 6 || cmp.Levels != (restdtos.ModelRouterLevelCounts{XS: 2, M: 1, L: 3}) || cmp.PickDiffers != 6 ||
			len(cmp.Picks) != 1 || cmp.Picks[0].Source != "default" || cmp.Picks[0].Model == nil || *cmp.Picks[0].Model != routerDefaultModel || cmp.Picks[0].Count != 6 {
			t.Fatalf("compare %s, want the 6 sessions at their levels, each on the default model", readoutJSON(t, cmp))
		}
	})
	// A deployment's own key for the provider, at the global scope: what
	// a session with no key of its repository or environment resolves.
	if _, err := rig.pool.Exec(ctx, `INSERT INTO provider_credentials (scope, provider, value_encrypted) VALUES ('global', 'anthropic', '\x00')`); err != nil {
		t.Fatalf("store the deployment's credential: %v", err)
	}

	t.Run("a version of the same rater is replayed over the same sessions", func(t *testing.T) {
		got, _ := read(t, "?parameters="+p.String()+"&compare="+c.String())
		cmp := got.Compare
		if cmp == nil || !cmp.Comparable || cmp.NotComparable != nil || cmp.Version.Id != c.String() {
			t.Fatalf("compare %s, want C, comparable", readoutJSON(t, cmp))
		}
		// C calibrates the uncalibrated session to M, unmapped: the default.
		// The late sessions stay late, the failed one failed: L.
		if cmp.Sessions != 6 || cmp.Levels != (restdtos.ModelRouterLevelCounts{XS: 2, M: 1, L: 3}) || cmp.LevelDiffers != 1 || cmp.PickDiffers != 1 {
			t.Fatalf("compare %s, want 6 sessions, XS 2, M 1, L 3, one level and one pick different", readoutJSON(t, cmp))
		}
		var sawDefault bool
		for _, pc := range cmp.Picks {
			if pc.Source == "default" {
				sawDefault = pc.Model != nil && *pc.Model == routerDefaultModel && pc.Effort == nil && pc.Count == 1
			}
		}
		if !sawDefault {
			t.Fatalf("compare picks %s, want the default model once", readoutJSON(t, cmp.Picks))
		}
	})

	t.Run("a version of another instruction is not comparable", func(t *testing.T) {
		got, _ := read(t, "?parameters="+p.String()+"&compare="+d.String())
		cmp := got.Compare
		if cmp == nil || cmp.Comparable || cmp.NotComparable == nil || cmp.NotComparable.Value != "instruction" || cmp.Sessions != 0 || len(cmp.Picks) != 0 {
			t.Fatalf("compare %s, want not comparable for the instruction, nothing replayed", readoutJSON(t, cmp))
		}
	})

	if after := routerRunDigests(ctx, t, rig); after != before {
		t.Fatal("reading the readout changed a decision or a turn")
	}
}

// readoutJSON is v's JSON, for a failure's message.
func readoutJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestModelRouterReadout_Refusals(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	seedServeTestModels(ctx, t, rig)
	_, adminToken := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	_, memberToken := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleMember)

	if res := routerDo(t, rig, http.MethodGet, "/api/model-router/readout", nil, memberToken); res.Code != http.StatusNotFound || !strings.Contains(res.Body.String(), "no model router version is active") {
		t.Fatalf("no version named and none active: status %d, body %s; want 404 saying so", res.Code, res.Body.String())
	}
	p := saveRouterVersion(t, rig, adminToken, routerParams)
	const unknown = "00000000-0000-0000-0000-000000000001"
	for _, tc := range []struct {
		name  string
		query string
		token string
		want  int
	}{
		{"unauthenticated", "?parameters=" + p.String(), "", http.StatusUnauthorized},
		{"a member reads it", "?parameters=" + p.String(), memberToken, http.StatusOK},
		{"a malformed version id", "?parameters=nope", memberToken, http.StatusBadRequest},
		{"a malformed compare id", "?parameters=" + p.String() + "&compare=nope", memberToken, http.StatusBadRequest},
		{"a malformed instant", "?parameters=" + p.String() + "&since=yesterday", memberToken, http.StatusBadRequest},
		{"an unknown version", "?parameters=" + unknown, memberToken, http.StatusNotFound},
		{"an unknown version to compare", "?parameters=" + p.String() + "&compare=" + unknown, memberToken, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if res := routerDo(t, rig, http.MethodGet, "/api/model-router/readout"+tc.query, nil, tc.token); res.Code != tc.want {
				t.Fatalf("status %d, body %s; want %d", res.Code, res.Body.String(), tc.want)
			}
		})
	}
}

// labelAuditRows returns the detail of every model_router.session_labelled
// audit row on session/<id>, oldest first.
func labelAuditRows(ctx context.Context, t *testing.T, rig testRig, sessionID pgtype.UUID) []map[string]any {
	t.Helper()
	rows, err := rig.pool.Query(ctx, `SELECT detail_json FROM audit_log WHERE action = 'model_router.session_labelled' AND resource_type = 'session' AND resource_id = $1 ORDER BY created_at, id`, sessionID.String())
	if err != nil {
		t.Fatalf("query audit_log: %v", err)
	}
	var raws [][]byte
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			t.Fatalf("scan audit_log: %v", err)
		}
		raws = append(raws, raw)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("audit_log rows: %v", err)
	}
	out := make([]map[string]any, 0, len(raws))
	for _, raw := range raws {
		var d map[string]any
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatalf("decode detail_json: %v", err)
		}
		out = append(out, d)
	}
	return out
}

func TestModelRouterLabel(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	seedServeTestModels(ctx, t, rig)
	admin, adminToken := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	p := saveRouterVersion(t, rig, adminToken, routerParams)

	rated := seedRouting(ctx, t, rig, routingSeed{version: p, reason: "uncalibrated", answer: "answered", latency: ptrInt64(100),
		raw: `{"XS": 0.1, "S": 0.1, "M": 0.6, "L": 0.1, "XL": 0.1}`, level: "L", pickModel: "anthropic/claude-live-1", pickEffort: "medium", pickSource: "level"})
	seedRouterTurn(ctx, t, rig, rated, p, "anthropic/claude-live-1", "anthropic/claude-default-1")
	excluded := seedRouting(ctx, t, rig, routingSeed{version: p, reason: "review"})
	failed := seedRouting(ctx, t, rig, routingSeed{version: p, reason: "rating_failed", answer: "failed", latency: ptrInt64(5), level: "L",
		pickModel: "anthropic/claude-live-1", pickEffort: "medium", pickSource: "level"})
	invalid := seedRouting(ctx, t, rig, routingSeed{version: p, reason: "rating_invalid", answer: "answered", latency: ptrInt64(5),
		raw: `{"XS": 0.5, "S": 0.5, "M": 0.5, "L": 0, "XL": 0}`, level: "L", pickModel: "anthropic/claude-live-1", pickEffort: "medium", pickSource: "level"})
	neverConsidered := rig.createSession(ctx, t)
	contended := seedRouting(ctx, t, rig, routingSeed{version: p, reason: "rated", answer: "answered", latency: ptrInt64(100),
		raw: `{"XS": 1, "S": 0, "M": 0, "L": 0, "XL": 0}`, level: "XS", pickModel: "anthropic/claude-fable-5", pickEffort: "low", pickSource: "level",
		label: "S", labelledBy: admin.ID})

	label := func(t *testing.T, id, body, token string) routerResponse {
		t.Helper()
		return routerDo(t, rig, http.MethodPut, "/api/model-router/sessions/"+id+"/label", []byte(body), token)
	}
	before := routerRunDigests(ctx, t, rig)

	t.Run("an administrator labels a rated session, audited", func(t *testing.T) {
		res := label(t, rated.ID.String(), `{"level": "M"}`, adminToken)
		if res.Code != http.StatusOK {
			t.Fatalf("status %d, body %s; want 200", res.Code, res.Body.String())
		}
		var got restdtos.SessionRouting
		if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Label == nil || got.Label.Value != "M" || !got.Rated || got.Level == nil || got.Level.Value != "L" {
			t.Fatalf("decision %s, want label M on the rated session decided at L", res.Body.String())
		}
		audits := labelAuditRows(ctx, t, rig, rated.ID)
		if len(audits) != 1 || audits[0]["from"] != nil || audits[0]["to"] != "M" {
			t.Fatalf("audit rows %v, want one from null to M", audits)
		}
		var by, actor pgtype.UUID
		if err := rig.pool.QueryRow(ctx, `SELECT labelled_by FROM session_routing WHERE session_id = $1`, rated.ID).Scan(&by); err != nil || by != admin.ID {
			t.Fatalf("labelled_by %v (err %v), want the administrator", by, err)
		}
		if err := rig.pool.QueryRow(ctx, `SELECT actor_user_id FROM audit_log WHERE action = 'model_router.session_labelled' AND resource_id = $1`, rated.ID.String()).Scan(&actor); err != nil || actor != admin.ID {
			t.Fatalf("the audit row's actor %v (err %v), want the administrator", actor, err)
		}
	})
	t.Run("the same label writes nothing", func(t *testing.T) {
		if res := label(t, rated.ID.String(), `{"level": "M"}`, adminToken); res.Code != http.StatusOK {
			t.Fatalf("status %d, want 200", res.Code)
		}
		if audits := labelAuditRows(ctx, t, rig, rated.ID); len(audits) != 1 {
			t.Fatalf("%d audit rows, want still 1", len(audits))
		}
	})
	t.Run("another label replaces it, naming the one before", func(t *testing.T) {
		if res := label(t, rated.ID.String(), `{"level": "XL"}`, adminToken); res.Code != http.StatusOK {
			t.Fatalf("status %d, want 200", res.Code)
		}
		audits := labelAuditRows(ctx, t, rig, rated.ID)
		if len(audits) != 2 || audits[1]["from"] != "M" || audits[1]["to"] != "XL" {
			t.Fatalf("audit rows %v, want the second from M to XL", audits)
		}
	})
	t.Run("the session read serves the label", func(t *testing.T) {
		var got restdtos.Session
		if status := rig.doJSON(t, http.MethodGet, "/api/sessions/"+rated.ID.String(), nil, &got, adminToken); status != http.StatusOK {
			t.Fatalf("GET session status %d, want 200", status)
		}
		if got.Routing == nil || !got.Routing.Rated || got.Routing.Label == nil || got.Routing.Label.Value != "XL" {
			t.Fatalf("routing %s, want rated and labelled XL", readoutJSON(t, got.Routing))
		}
		var other restdtos.Session
		if status := rig.doJSON(t, http.MethodGet, "/api/sessions/"+failed.ID.String(), nil, &other, adminToken); status != http.StatusOK {
			t.Fatalf("GET session status %d, want 200", status)
		}
		if other.Routing == nil || other.Routing.Rated || other.Routing.Label != nil {
			t.Fatalf("routing %s, want not rated and unlabelled", readoutJSON(t, other.Routing))
		}
		// A distribution is stored, but not one the router can read: the
		// session cannot be labelled, and its read says so.
		var unreadable restdtos.Session
		if status := rig.doJSON(t, http.MethodGet, "/api/sessions/"+invalid.ID.String(), nil, &unreadable, adminToken); status != http.StatusOK {
			t.Fatalf("GET session status %d, want 200", status)
		}
		if unreadable.Routing == nil || unreadable.Routing.Rated {
			t.Fatalf("routing %s, want not rated: its stored distribution does not sum to one", readoutJSON(t, unreadable.Routing))
		}
	})

	t.Run("a label waits for the row's lock and names the label committed before it", func(t *testing.T) {
		// Another transaction holds the row, relabelling it L: the request
		// waits for it, then reads L, not the S it replaced.
		tx, err := rig.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `UPDATE session_routing SET label_level = 'L', labelled_at = now() WHERE session_id = $1`, contended.ID); err != nil {
			t.Fatalf("hold the row: %v", err)
		}
		var g errgroup.Group
		var status int
		g.Go(func() error {
			req, err := http.NewRequest(http.MethodPut, rig.server.URL+"/api/model-router/sessions/"+contended.ID.String()+"/label", strings.NewReader(`{"level": "XL"}`))
			if err != nil {
				return err
			}
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(&http.Cookie{Name: platform.AuthSessionCookieName, Value: adminToken})
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return err
			}
			status = resp.StatusCode
			return resp.Body.Close()
		})
		waited := false
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			var n int
			if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND query LIKE '%session_routing%'`).Scan(&n); err != nil {
				t.Fatalf("read the waits: %v", err)
			}
			if n > 0 {
				waited = true
				break
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("release the row: %v", err)
		}
		if err := g.Wait(); err != nil || status != http.StatusOK {
			t.Fatalf("the label: status %d (err %v), want 200", status, err)
		}
		if !waited {
			t.Fatal("the label never waited for the row's lock")
		}
		audits := labelAuditRows(ctx, t, rig, contended.ID)
		if len(audits) != 1 || audits[0]["from"] != "L" || audits[0]["to"] != "XL" {
			t.Fatalf("audit rows %v, want one from L, the label committed while it waited, to XL", audits)
		}
	})

	for _, role := range []sqlcgen.UserRole{sqlcgen.UserRoleMaintainer, sqlcgen.UserRoleMember, sqlcgen.UserRoleViewer} {
		t.Run("a "+string(role)+" is refused", func(t *testing.T) {
			_, token := createUserWithRole(ctx, t, rig, role)
			if res := label(t, rated.ID.String(), `{"level": "XS"}`, token); res.Code != http.StatusForbidden {
				t.Fatalf("status %d, want 403", res.Code)
			}
		})
	}
	for _, tc := range []struct {
		name string
		id   string
		body string
		want int
	}{
		{"unauthenticated", rated.ID.String(), `{"level": "XS"}`, http.StatusUnauthorized},
		{"a malformed session id", "nope", `{"level": "XS"}`, http.StatusBadRequest},
		{"an unknown level", rated.ID.String(), `{"level": "XXL"}`, http.StatusBadRequest},
		{"no level", rated.ID.String(), `{}`, http.StatusBadRequest},
		{"a key the contract does not name", rated.ID.String(), `{"level": "XS", "note": "x"}`, http.StatusBadRequest},
		{"a session that does not exist", "00000000-0000-0000-0000-000000000001", `{"level": "XS"}`, http.StatusNotFound},
		{"a session never considered", neverConsidered.ID.String(), `{"level": "XS"}`, http.StatusConflict},
		{"a session the router did not route", excluded.ID.String(), `{"level": "XS"}`, http.StatusConflict},
		{"a session whose rating failed", failed.ID.String(), `{"level": "XS"}`, http.StatusConflict},
		{"a session whose rater stated no distribution", invalid.ID.String(), `{"level": "XS"}`, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token := adminToken
			if tc.want == http.StatusUnauthorized {
				token = ""
			}
			if res := label(t, tc.id, tc.body, token); res.Code != tc.want {
				t.Fatalf("status %d, body %s; want %d", res.Code, res.Body.String(), tc.want)
			}
		})
	}

	t.Run("a request carrying an MCP grant is refused", func(t *testing.T) {
		router := chi.NewRouter()
		h := httpapi.LabelModelRouterSession(rig.modelRouterDeps())
		router.Put("/api/model-router/sessions/{sessionID}/label", func(w http.ResponseWriter, r *http.Request) {
			c := platform.WithUser(r.Context(), platform.AuthenticatedUser{ID: admin.ID.String(), Role: string(sqlcgen.UserRoleAdmin)})
			c = platform.WithMCPGrant(c, platform.MCPGrant{GrantID: "grant-1", ClientID: "client-1", Scopes: []string{"mcp:write"}})
			h(w, r.WithContext(c))
		})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/model-router/sessions/"+rated.ID.String()+"/label", strings.NewReader(`{"level": "XS"}`)))
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "interactive session") {
			t.Fatalf("status %d, body %s; want 403 naming the interactive session", rec.Code, rec.Body.String())
		}
	})

	var labelNow string
	if err := rig.pool.QueryRow(ctx, `SELECT label_level FROM session_routing WHERE session_id = $1`, rated.ID).Scan(&labelNow); err != nil || labelNow != "XL" {
		t.Fatalf("label after the refusals %q (err %v), want XL kept", labelNow, err)
	}
	if audits := labelAuditRows(ctx, t, rig, rated.ID); len(audits) != 2 {
		t.Fatalf("%d audit rows after the refusals, want 2", len(audits))
	}
	if after := routerRunDigests(ctx, t, rig); after != before {
		t.Fatal("a label changed a decision or a turn")
	}
}

// TestModelRouterLabel_AuditInTheSameTransaction: the label and its audit
// row commit together. An audit insert that fails fails the request and
// leaves the label as it was; a commit that fails leaves no audit row, so
// the row is never written outside the label's transaction.
func TestModelRouterLabel_AuditInTheSameTransaction(t *testing.T) {
	setup := func(t *testing.T) (testRig, string, sqlcgen.Session) {
		rig := newTestRig(t)
		ctx := context.Background()
		seedServeTestModels(ctx, t, rig)
		_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
		p := saveRouterVersion(t, rig, token, routerParams)
		session := seedRouting(ctx, t, rig, routingSeed{version: p, reason: "rated", answer: "answered", latency: ptrInt64(100),
			raw: `{"XS": 1, "S": 0, "M": 0, "L": 0, "XL": 0}`, level: "XS", pickModel: "anthropic/claude-fable-5", pickEffort: "low", pickSource: "level"})
		return rig, token, session
	}
	unlabelled := func(ctx context.Context, t *testing.T, rig testRig, session sqlcgen.Session) {
		t.Helper()
		var level *string
		if err := rig.pool.QueryRow(ctx, `SELECT label_level FROM session_routing WHERE session_id = $1`, session.ID).Scan(&level); err != nil || level != nil {
			t.Fatalf("label %v (err %v), want none written", level, err)
		}
		if audits := labelAuditRows(ctx, t, rig, session.ID); len(audits) != 0 {
			t.Fatalf("audit rows %v, want none", audits)
		}
	}
	t.Run("the audit insert fails", func(t *testing.T) {
		rig, token, session := setup(t)
		ctx := context.Background()
		failAuditInserts(ctx, t, rig, "model_router.session_labelled")
		if res := routerDo(t, rig, http.MethodPut, "/api/model-router/sessions/"+session.ID.String()+"/label", []byte(`{"level": "M"}`), token); res.Code != http.StatusInternalServerError {
			t.Fatalf("label with a failing audit: status %d, want 500", res.Code)
		}
		unlabelled(ctx, t, rig, session)
	})
	t.Run("the commit fails", func(t *testing.T) {
		rig, token, session := setup(t)
		ctx := context.Background()
		for _, stmt := range []string{
			`CREATE OR REPLACE FUNCTION model_router_label_test_fail_commit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected commit failure'; END $$`,
			`CREATE CONSTRAINT TRIGGER model_router_label_test_fail_commit AFTER UPDATE ON session_routing DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION model_router_label_test_fail_commit()`,
		} {
			if _, err := rig.pool.Exec(ctx, stmt); err != nil {
				t.Fatalf("inject the commit failure: %v", err)
			}
		}
		t.Cleanup(func() {
			_, _ = rig.pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS model_router_label_test_fail_commit ON session_routing`)
			_, _ = rig.pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS model_router_label_test_fail_commit()`)
		})
		if res := routerDo(t, rig, http.MethodPut, "/api/model-router/sessions/"+session.ID.String()+"/label", []byte(`{"level": "M"}`), token); res.Code != http.StatusInternalServerError {
			t.Fatalf("label whose commit fails: status %d, want 500", res.Code)
		}
		unlabelled(ctx, t, rig, session)
	})
}

// TestModelRouterReadout_Bounds: past its bounds the readout counts the
// newest of the window and says what it left out. With 10,001 sessions
// considered under one version within the window, every one labelled, it
// counts the newest 10,000 (platform.MaxModelRouterReadoutSessions), the
// turns of those alone, and replays those alone; the suggestion reads the
// newest 10,000 labels (platform.MaxModelRouterReadoutLabels).
func TestModelRouterReadout_Bounds(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	seedServeTestModels(ctx, t, rig)
	admin, adminToken := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	p := saveRouterVersion(t, rig, adminToken, routerParams)
	c := saveRouterVersion(t, rig, adminToken, strings.Replace(routerParams, `"calibration": null`, `"calibration": {"XS": 1, "S": 1, "M": 1, "L": 1, "XL": 1}`, 1))
	if platform.MaxModelRouterReadoutSessions != platform.MaxModelRouterReadoutLabels {
		t.Fatalf("the bounds differ (%d, %d): seed each", platform.MaxModelRouterReadoutSessions, platform.MaxModelRouterReadoutLabels)
	}
	const fable = "anthropic/claude-fable-5"
	n := platform.MaxModelRouterReadoutSessions + 1
	// One session past each bound, the oldest, the only one rated and labelled
	// XL: a readout of the oldest sessions, or labels, counts it.
	if _, err := rig.pool.Exec(ctx, `
		WITH s AS (INSERT INTO sessions (spawn_source) SELECT 'web' FROM generate_series(1, $1::int) RETURNING id),
		     k AS (SELECT id, row_number() OVER () AS g FROM s)
		INSERT INTO session_routing (session_id, mode, parameters_id, considered_at, reason, decided_at, rater_model, rating_started_at,
			answered_at, answer, latency_ms, raw_distribution, late, level, pick_model, pick_effort, pick_source, label_level, labelled_at, labelled_by)
		SELECT id, 'shadow', $2, now() - make_interval(secs => g), 'rated', now(), 'anthropic/rater-small', now(),
			now(), 'answered', 10, '{"XS": 1, "S": 0, "M": 0, "L": 0, "XL": 0}', false, CASE WHEN g = $1::int THEN 'XL' ELSE 'XS' END,
			$3, 'low', 'level', CASE WHEN g = $1::int THEN 'XL' ELSE 'XS' END, now(), $4
		FROM k`, n, p, fable, admin.ID); err != nil {
		t.Fatalf("seed %d sessions: %v", n, err)
	}
	var oldest, newest pgtype.UUID
	if err := rig.pool.QueryRow(ctx, `SELECT session_id FROM session_routing WHERE parameters_id = $1 ORDER BY considered_at ASC LIMIT 1`, p).Scan(&oldest); err != nil {
		t.Fatal(err)
	}
	if err := rig.pool.QueryRow(ctx, `SELECT session_id FROM session_routing WHERE parameters_id = $1 ORDER BY considered_at DESC LIMIT 1`, p).Scan(&newest); err != nil {
		t.Fatal(err)
	}
	// The oldest session's turn is past the bound, the newest's within it: one
	// ran another model than its pick, the other the pick's, so counting the
	// wrong one shows.
	seedRouterTurn(ctx, t, rig, sqlcgen.Session{ID: oldest}, p, fable, "anthropic/claude-opus-5")
	seedRouterTurn(ctx, t, rig, sqlcgen.Session{ID: newest}, p, fable, fable)

	start := time.Now()
	res := routerDo(t, rig, http.MethodGet, "/api/model-router/readout?parameters="+p.String()+"&compare="+c.String(), nil, adminToken)
	elapsed := time.Since(start)
	if res.Code != http.StatusOK {
		t.Fatalf("GET readout: status %d, body %s; want 200", res.Code, res.Body.String())
	}
	t.Logf("a readout of %d sessions and labels, replayed: %v", platform.MaxModelRouterReadoutSessions, elapsed)
	var got restdtos.ModelRouterReadout
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	t.Run("the sessions: the newest of the window, truncated", func(t *testing.T) {
		if !got.Truncated || got.Sessions.Total != platform.MaxModelRouterReadoutSessions || got.RatedByLevel.XS != platform.MaxModelRouterReadoutSessions || got.RatedByLevel.XL != 0 {
			t.Fatalf("truncated %v, %d sessions, XS %d, XL %d; want true, %d, all XS, the oldest's XL left out", got.Truncated, got.Sessions.Total, got.RatedByLevel.XS, got.RatedByLevel.XL, platform.MaxModelRouterReadoutSessions)
		}
	})
	t.Run("the turns: those of the sessions counted", func(t *testing.T) {
		if got.Turns != (restdtos.ModelRouterReadoutTurns{WithPick: 1, RanPick: 1}) {
			t.Fatalf("turns %+v, want the newest session's alone", got.Turns)
		}
	})
	t.Run("the replay: the sessions counted", func(t *testing.T) {
		if got.Compare == nil || got.Compare.Sessions != platform.MaxModelRouterReadoutSessions {
			t.Fatalf("compare %s, want %d sessions replayed", readoutJSON(t, got.Compare), platform.MaxModelRouterReadoutSessions)
		}
	})
	t.Run("the labels: the newest of the window, truncated", func(t *testing.T) {
		if s := got.Suggestion; !s.Truncated || s.Labels != platform.MaxModelRouterReadoutLabels || s.LabelsByLevel.XS != platform.MaxModelRouterReadoutLabels || s.LabelsByLevel.XL != 0 {
			t.Fatalf("suggestion truncated %v, %d labels, XS %d, XL %d; want true, %d, all XS, the oldest's XL left out", s.Truncated, s.Labels, s.LabelsByLevel.XS, s.LabelsByLevel.XL, platform.MaxModelRouterReadoutLabels)
		}
	})
}
