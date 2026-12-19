//go:build integration

package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/inbound/auth"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
)

// TestListDecisionTraceUnits reads the aggregate of units' presence
// through the real route, store and sign-in (technical plan §52.7): a
// viewer reads each origin's steps, turns, sessions and entries, by
// version, over the deployment or a repository's sessions; an OpenCode
// session's steps lower the coverage share; a kind keeps that kind alone;
// a turn's prompt and a tool's result are never served, nor the digest or
// the HMAC they were stored with; and a caller who has not signed in is
// refused.
func TestListDecisionTraceUnits(t *testing.T) {
	ctx := context.Background()
	r := newCreatorReadRig(t)
	turns := postgres.NewTurnStore(r.pool)
	router := chi.NewRouter()
	router.Route("/api/decision-trace", func(rt chi.Router) {
		rt.Use(auth.Middleware(r.userSessions, r.users))
		rt.Get("/units", ListDecisionTraceUnits(turns))
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	creator, _ := r.person(ctx, t, sqlcgen.UserRoleMember, "Creator", false)
	_, viewer := r.person(ctx, t, sqlcgen.UserRoleViewer, "Viewer", true)
	offering := r.sessions.WithRuntimeOffer(runtimeTestOffer(t, agentruntime.OpenCode, true, nil))
	session := func(runtime, url string) pgtype.UUID {
		row, err := offering.Create(ctx, sqlcgen.CreateSessionParams{
			SpawnSource: sqlcgen.SessionSpawnSourceWeb, CreatedBy: creator.ID, AgentRuntime: runtime,
			Repos: []byte(`[{"url":"` + url + `"}]`),
		})
		if err != nil {
			t.Fatalf("create a session on %s: %v", runtime, err)
		}
		return row.ID
	}
	keyer, err := decisiontrace.NewKeyer([]byte(strings.Repeat("k", decisiontrace.KeyBytes)))
	if err != nil {
		t.Fatal(err)
	}
	wireDigest := strings.Repeat("ab", 32)
	shaRead := strings.Repeat("1", 64)
	blobADR, blobMain, blobLib := strings.Repeat("d", 40), strings.Repeat("a", 40), strings.Repeat("b", 40)
	readDecl := func(o int) decisiontrace.Unit {
		return decisiontrace.Unit{Ordinal: o, Kind: decisiontrace.KindToolDeclarations, Origin: "read", Version: shaRead}
	}
	adr := func(o int) decisiontrace.Unit {
		return decisiontrace.Unit{Ordinal: o, Kind: decisiontrace.KindADR, Origin: "docs/adr/0001-x.md", Repo: "app", Version: blobADR}
	}
	manifest := func(stepID string, index int, rebased bool, entered ...decisiontrace.Unit) decisiontrace.Manifest {
		return decisiontrace.Manifest{
			StepID: stepID, Index: index, Capture: decisiontrace.CaptureRecorded, Segmented: true, Rebased: rebased,
			Entered:  entered,
			Decision: decisiontrace.Decision{Actions: []decisiontrace.Action{{Class: decisiontrace.ClassRespond}}},
		}
	}
	// runTurn runs one turn of session: each manifest recorded keyed, as
	// the session actor records it, each step's cost recorded, and the
	// turn completed.
	runTurn := func(sessionID pgtype.UUID, costOnly []string, steps ...decisiontrace.Manifest) sqlcgen.Turn {
		turn, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusProcessing})
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range steps {
			if err := m.Validate(); err != nil {
				t.Fatalf("%s: %v", m.StepID, err)
			}
			k, keyID := decisiontrace.Key(m, keyer)
			if _, err := turns.RecordStepManifest(ctx, sessionID, k, keyID); err != nil {
				t.Fatal(err)
			}
			costOnly = append(costOnly, m.StepID)
		}
		for _, id := range costOnly {
			if _, err := turns.RecordStepCostUSD(ctx, sessionID, id, 0.01); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := r.pool.Exec(ctx, `UPDATE turns SET status = 'completed' WHERE id = $1`, turn.ID); err != nil {
			t.Fatal(err)
		}
		return turn
	}

	app := session("pi", "https://github.com/Acme/App.git")
	first := runTurn(app, []string{"a1.compaction"},
		manifest("a1.1", 1, true, readDecl(1), adr(2),
			decisiontrace.Unit{Ordinal: 3, Kind: decisiontrace.KindTurnPrompt, Version: wireDigest}),
		manifest("a1.2", 2, false,
			decisiontrace.Unit{Ordinal: 4, Kind: decisiontrace.KindFile, Origin: "main.go", Repo: "app", Version: blobMain},
			decisiontrace.Unit{Ordinal: 5, Kind: decisiontrace.KindToolResult, Origin: "read:call_1", Version: wireDigest}),
	)
	// Another session's turn between the app session's two, so the newest
	// turns first interleave the sessions: the route feeds the aggregate
	// each session's turns together.
	runTurn(session("pi", "https://github.com/acme/other"), nil, manifest("b1.1", 1, true, readDecl(1),
		decisiontrace.Unit{Ordinal: 2, Kind: decisiontrace.KindFile, Origin: "lib.go", Repo: "other", Version: blobLib}))
	runTurn(app, nil, manifest("a2.1", 1, true, readDecl(1), adr(2)))
	runTurn(session("opencode", "https://github.com/acme/app/"), []string{"c1.1", "c1.2", "c1.3"})

	get := func(t *testing.T, query, cookie string) (int, []byte, restdtos.DecisionTraceUnitsResponse) {
		t.Helper()
		status, body := creatorReadGet(t, server, "/api/decision-trace/units"+query, cookie)
		var resp restdtos.DecisionTraceUnitsResponse
		if status == http.StatusOK {
			if err := json.Unmarshal(body, &resp); err != nil {
				t.Fatalf("decode %s: %v", body, err)
			}
		}
		return status, body, resp
	}
	// origins renders each origin as "kind origin steps/turns/sessions/entered
	// [version steps,...]", a version by its first character.
	origins := func(resp restdtos.DecisionTraceUnitsResponse) string {
		var out []string
		for _, o := range resp.Origins {
			origin := ""
			if o.Origin != nil {
				origin = *o.Origin
			}
			var versions []string
			for _, v := range o.Versions {
				versions = append(versions, fmt.Sprintf("%s:%d", (*v.Version)[:1], v.Steps))
			}
			out = append(out, fmt.Sprintf("%s %s %d/%d/%d/%d %v", o.Kind, origin, o.Steps, o.Turns, o.Sessions, o.Entered, versions))
		}
		return strings.Join(out, "; ")
	}

	tests := []struct {
		name     string
		query    string
		coverage string
		origins  string
	}{
		{
			"the deployment",
			"",
			"8/4/4 0.5 4 turns",
			"tool_declarations read 4/3/2/3 [1:4]; adr docs/adr/0001-x.md 3/2/1/2 [d:3]; file lib.go 1/1/1/1 [b:1]; file main.go 1/1/1/1 [a:1]",
		},
		{
			"a repository's sessions, the OpenCode one among them",
			"?repo=acme/APP",
			"7/3/3 0.42857142857142855 3 turns",
			"adr docs/adr/0001-x.md 3/2/1/2 [d:3]; tool_declarations read 3/2/1/2 [1:3]; file main.go 1/1/1/1 [a:1]",
		},
		{
			"another repository's",
			"?repo=acme/other",
			"1/1/1 1 1 turns",
			"file lib.go 1/1/1/1 [b:1]; tool_declarations read 1/1/1/1 [1:1]",
		},
		{
			"a kind",
			"?kind=adr",
			"8/4/4 0.5 4 turns",
			"adr docs/adr/0001-x.md 3/2/1/2 [d:3]",
		},
		{
			"a repository no session holds",
			"?repo=acme/none",
			"0/0/0 null 0 turns",
			"",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, body, resp := get(t, tt.query, viewer)
			if status != http.StatusOK {
				t.Fatalf("GET = %d %s, want 200", status, body)
			}
			share := "null"
			if resp.Coverage.Share != nil {
				share = fmt.Sprint(*resp.Coverage.Share)
			}
			c := resp.Coverage
			if got := fmt.Sprintf("%d/%d/%d %s %d turns", c.Steps, c.Traced, c.Folded, share, resp.Turns); got != tt.coverage {
				t.Errorf("coverage = %s, want %s", got, tt.coverage)
			}
			if got := origins(resp); got != tt.origins {
				t.Errorf("origins = %s\nwant      %s", got, tt.origins)
			}
			if resp.OriginCount != len(resp.Origins) || resp.Truncated {
				t.Errorf("originCount %d for %d origins, truncated %v", resp.OriginCount, len(resp.Origins), resp.Truncated)
			}
			switch {
			case resp.Turns == 0 && resp.Since != nil:
				t.Errorf("since = %v with no turn folded", resp.Since)
			case tt.query == "" && (resp.Since == nil || !resp.Since.Equal(first.CreatedAt.Time)):
				t.Errorf("since = %v, want the oldest turn's creation %v", resp.Since, first.CreatedAt.Time)
			}
			for _, leak := range []string{wireDigest, keyer.Mac(wireDigest), "turn_prompt", "tool_result", "read:call_1"} {
				if strings.Contains(string(body), leak) {
					t.Errorf("the response serves %q: %s", leak, body)
				}
			}
		})
	}

	if status, body, _ := get(t, "", ""); status != http.StatusUnauthorized {
		t.Errorf("GET without signing in = %d %s, want 401", status, body)
	}
}
