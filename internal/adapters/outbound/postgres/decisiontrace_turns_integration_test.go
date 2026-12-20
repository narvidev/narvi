//go:build integration

package postgres_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/reposource"
)

// TestListDecisionTraceTurns_RepositoryScope holds the scope of the read
// the aggregate of units' presence folds (technical plan §52.7): a session
// is in a repository's scope when one of its repositories' clone URLs
// reads, as reposource.ParseOwnerRepo reads it, as that repository's full
// name, without case; a session holding several repositories is in the
// scope of each.
func TestListDecisionTraceTurns_RepositoryScope(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessions := narvipg.NewSessionStore(pool)
	turns := narvipg.NewTurnStore(pool)
	const repo = "ACME/app"

	repoLists := [][]string{
		{"https://github.com/Acme/App.git"},
		{"https://github.com/acme/app/"},
		{"https://user@github.com/acme/app"},
		{"https://github.com/acme/app.git/"},
		{"https://github.com/acme/application"},
		{"https://github.com/acme/app/tree"},
		{"git@github.com:acme/app.git"},
		{"https://github.com/other/app"},
		{"https://github.com/x/y", "https://github.com/acme/app"},
		{},
	}
	want := map[string]bool{}
	for _, urls := range repoLists {
		repos := make([]map[string]string, len(urls))
		match := false
		for i, u := range urls {
			repos[i] = map[string]string{"url": u}
			if owner, name, err := reposource.ParseOwnerRepo(u); err == nil && strings.EqualFold(owner+"/"+name, repo) {
				match = true
			}
		}
		raw, err := json.Marshal(repos)
		if err != nil {
			t.Fatal(err)
		}
		s, err := sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceWeb, Repos: raw})
		if err != nil {
			t.Fatalf("create a session on %v: %v", urls, err)
		}
		if _, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: s.ID, Status: sqlcgen.TurnStatusCompleted}); err != nil {
			t.Fatalf("create a turn on %v: %v", urls, err)
		}
		want[s.ID.String()] = match
	}

	tests := []struct {
		filter string
		want   func(session string) bool
	}{
		{repo, func(s string) bool { return want[s] }},
		{"", func(string) bool { return true }},
		{"acme/none", func(string) bool { return false }},
	}
	for _, tt := range tests {
		rows, err := turns.ListDecisionTraceTurns(ctx, tt.filter, 100)
		if err != nil {
			t.Fatalf("list for %q: %v", tt.filter, err)
		}
		got := map[string]bool{}
		for _, row := range rows {
			got[row.SessionID.String()] = true
		}
		matched := 0
		for s := range want {
			if got[s] != tt.want(s) {
				t.Errorf("filter %q: session %s in scope = %v, want %v", tt.filter, s, got[s], tt.want(s))
			}
			if got[s] {
				matched++
			}
		}
		if tt.filter == repo && matched != 5 {
			t.Errorf("filter %q matched %d sessions, want the 5 clone URLs that read as it", tt.filter, matched)
		}
	}
}

// TestListDecisionTraceTurns_NewestFirstWithTheirCounts: the newest turns
// come first, at most max_turns of them, a turn that never ran (ended
// context_moved) left out; a turn's traced steps are its
// manifests, its untraced steps those with a cost and no manifest, so an
// OpenCode turn's steps are all untraced and a step with both counts once.
func TestListDecisionTraceTurns_NewestFirstWithTheirCounts(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := createTestSession(ctx, t, pool)
	turns := narvipg.NewTurnStore(pool)
	base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

	type step struct {
		id       string
		manifest bool
		cost     string // "priced", "unpriced" or ""
	}
	plan := []struct {
		steps []step
		want  [2]int32 // traced, untraced
	}{
		{[]step{{"a.1", true, "priced"}, {"a.2", true, "unpriced"}, {"a.c", false, "priced"}}, [2]int32{2, 1}},
		{[]step{{"b.1", false, "priced"}, {"b.2", false, "priced"}, {"b.3", false, "unpriced"}}, [2]int32{0, 3}},
		{[]step{{"c.1", true, ""}}, [2]int32{1, 0}},
	}
	ids := make([]pgtype.UUID, len(plan))
	for i, p := range plan {
		turn, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusProcessing})
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = turn.ID
		for _, s := range p.steps {
			if s.manifest {
				if n, err := turns.RecordStepManifest(ctx, sessionID, stepManifest(s.id, "", 1), ""); err != nil || n != 1 {
					t.Fatalf("record manifest %s = %d, %v", s.id, n, err)
				}
			}
			switch s.cost {
			case "priced":
				if _, err := turns.RecordStepCostUSD(ctx, sessionID, s.id, 0.01); err != nil {
					t.Fatal(err)
				}
			case "unpriced":
				if _, err := turns.RecordUnpricedStep(ctx, sessionID, s.id); err != nil {
					t.Fatal(err)
				}
			}
		}
		if _, err := pool.Exec(ctx, `UPDATE turns SET status = 'completed', created_at = $2 WHERE id = $1`, turn.ID, base.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}

	// The newest turn ended context_moved: it never ran (§24.9), and takes
	// no place among the turns read.
	moved, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusFailed})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE turns SET end_reason = 'context_moved', created_at = $2 WHERE id = $1`, moved.ID, base.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	rows, err := turns.ListDecisionTraceTurns(ctx, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != len(plan) {
		t.Fatalf("%d turns, want %d", len(rows), len(plan))
	}
	for i, row := range rows {
		p := len(plan) - 1 - i
		if row.ID != ids[p] || row.SessionID != sessionID {
			t.Errorf("row %d is turn %s, want the newest first (%s)", i, row.ID, ids[p])
		}
		if got := [2]int32{row.Traced, row.Untraced}; got != plan[p].want {
			t.Errorf("turn %d traced and untraced = %v, want %v", p, got, plan[p].want)
		}
	}
	if rows, err := turns.ListDecisionTraceTurns(ctx, "", 2); err != nil || len(rows) != 2 || rows[1].ID != ids[1] {
		t.Errorf("max_turns 2 = %d rows (%v), want the two newest", len(rows), err)
	}
}
