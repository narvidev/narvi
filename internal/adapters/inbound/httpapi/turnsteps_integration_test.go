//go:build integration

package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/inbound/auth"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
)

// TestListTurnSteps reads a turn's step manifests through the real route
// and store (technical plan §52.3): any signed-in reader of the session, a
// viewer included, reads them in lane and step order, each step's listing
// said complete or not, every content digest served as the HMAC it was
// stored as and never as the wire digest; a turn of another session reads
// as unknown; and the route answers 401, 400 and 404 where the gate does.
func TestListTurnSteps(t *testing.T) {
	ctx := context.Background()
	r := newCreatorReadRig(t)
	turns := postgres.NewTurnStore(r.pool)
	router := chi.NewRouter()
	router.Route("/api/sessions", func(rt chi.Router) {
		rt.Use(auth.Middleware(r.userSessions, r.users))
		rt.Get("/{sessionID}/turns/{turnID}/steps", ListTurnSteps(r.sessions, turns))
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	creator, _ := r.person(ctx, t, sqlcgen.UserRoleMember, "Creator", false)
	_, viewer := r.person(ctx, t, sqlcgen.UserRoleViewer, "Viewer", true)
	session := r.session(ctx, t, creator.ID)
	other := r.session(ctx, t, creator.ID)
	turn, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: session, Status: sqlcgen.TurnStatusProcessing})
	if err != nil {
		t.Fatalf("create turn: %v", err)
	}
	otherTurn, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: other, Status: sqlcgen.TurnStatusProcessing})
	if err != nil {
		t.Fatalf("create other turn: %v", err)
	}

	keyer, err := decisiontrace.NewKeyer([]byte(strings.Repeat("k", decisiontrace.KeyBytes)))
	if err != nil {
		t.Fatal(err)
	}
	wireDigest := strings.Repeat("ab", 32)
	blob := strings.Repeat("0f", 20)
	step := func(stepID, lane string, index int, rebased bool) decisiontrace.Manifest {
		return decisiontrace.Manifest{
			StepID: stepID, Lane: lane, Index: index, Capture: decisiontrace.CaptureRecorded, Segmented: true, Rebased: rebased,
			Entered: []decisiontrace.Unit{
				{Ordinal: index*10 + 1, Kind: decisiontrace.KindADR, Origin: "docs/adr/0001-x.md", Repo: "app", Version: blob},
				{Ordinal: index*10 + 2, Kind: decisiontrace.KindToolResult, Origin: "bash:call_1", Version: wireDigest},
			},
			Decision: decisiontrace.Decision{Actions: []decisiontrace.Action{{Class: decisiontrace.ClassExecute, Program: "go", Digest: wireDigest}}},
		}
	}
	for _, s := range []struct {
		m     decisiontrace.Manifest
		keyer *decisiontrace.Keyer
	}{
		{step("main.2", "", 2, false), keyer},
		{step("main.1", "", 1, true), keyer},
		{step("sub.2", "sub_a", 2, false), nil},
	} {
		keyed, keyID := decisiontrace.Key(s.m, s.keyer)
		if _, err := turns.RecordStepManifest(ctx, session, keyed, keyID); err != nil {
			t.Fatalf("record %s: %v", s.m.StepID, err)
		}
	}

	path := func(sessionID, turnID string) string {
		return "/api/sessions/" + sessionID + "/turns/" + turnID + "/steps"
	}
	status, body := creatorReadGet(t, server, path(session.String(), turn.ID.String()), viewer)
	if status != http.StatusOK {
		t.Fatalf("GET steps = %d %s, want 200", status, body)
	}
	var resp restdtos.ListTurnStepsResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	type want struct {
		stepID   string
		lane     string
		complete bool
		keyed    bool
		hmac     string
		result   string
	}
	wants := []want{
		{"main.1", "", true, true, keyer.Mac(wireDigest), keyer.Mac(wireDigest)},
		{"main.2", "", true, true, keyer.Mac(wireDigest), keyer.Mac(wireDigest)},
		{"sub.2", "sub_a", false, false, "", ""},
	}
	if len(resp.Steps) != len(wants) || resp.Truncated {
		t.Fatalf("steps = %d (truncated %v), want %d", len(resp.Steps), resp.Truncated, len(wants))
	}
	for i, w := range wants {
		s := resp.Steps[i]
		lane := ""
		if s.Lane != nil {
			lane = *s.Lane
		}
		hmac, result := "", ""
		if s.Decision[0].Hmac != nil {
			hmac = *s.Decision[0].Hmac
		}
		if s.Entered[1].Version != nil {
			result = *s.Entered[1].Version
		}
		switch {
		case s.StepId != w.stepID || lane != w.lane:
			t.Errorf("step %d = %s on lane %q, want %s on %q", i, s.StepId, lane, w.stepID, w.lane)
		case s.Complete != w.complete:
			t.Errorf("%s complete = %v, want %v", s.StepId, s.Complete, w.complete)
		case s.Keyed != w.keyed || (s.KeyId != nil) != w.keyed:
			t.Errorf("%s keyed = %v (key id %v), want %v", s.StepId, s.Keyed, s.KeyId, w.keyed)
		case hmac != w.hmac || result != w.result:
			t.Errorf("%s hmac %q and tool result %q, want %q and %q", s.StepId, hmac, result, w.hmac, w.result)
		case s.Entered[0].Version == nil || *s.Entered[0].Version != blob:
			t.Errorf("%s: the ADR's blob id is not served", s.StepId)
		}
	}
	if strings.Contains(string(body), wireDigest) {
		t.Errorf("the response serves a wire digest: %s", body)
	}

	for _, tc := range []struct {
		name, path, cookie string
		want               int
	}{
		{"signed out", path(session.String(), turn.ID.String()), "", http.StatusUnauthorized},
		{"a malformed turn id", path(session.String(), "not-a-uuid"), viewer, http.StatusBadRequest},
		{"an unknown turn", path(session.String(), uuid.NewString()), viewer, http.StatusNotFound},
		{"another session's turn", path(session.String(), otherTurn.ID.String()), viewer, http.StatusNotFound},
		{"a turn with no step", path(other.String(), otherTurn.ID.String()), viewer, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if status, body := creatorReadGet(t, server, tc.path, tc.cookie); status != tc.want {
				t.Errorf("GET = %d %s, want %d", status, body, tc.want)
			}
		})
	}
}
