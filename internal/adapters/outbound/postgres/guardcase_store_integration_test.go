//go:build integration

package postgres_test

import (
	"context"
	"reflect"
	"testing"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
)

// guardCase is a verdict host's case for one pull request at head, writing
// the host's own row and the given guard writes.
func guardCase(head string, writes ...narvipg.GuardCaseWrite) narvipg.GuardCase {
	return narvipg.GuardCase{
		Host: "verdict_posted", SubjectKind: "pull_request", SubjectRef: "acme/widgets#7", SubjectRev: head,
		Writes: append([]narvipg.GuardCaseWrite{{Guard: "*"}}, writes...),
	}
}

// TestGuardCaseStore_RepeatedEvaluationIsOneCase pins the record behind
// §33.6's counting: a first record inserts every row and returns each; the
// same record again changes nothing and returns nothing; a new head is a
// new case.
func TestGuardCaseStore_RepeatedEvaluationIsOneCase(t *testing.T) {
	ctx := context.Background()
	store := narvipg.NewGuardCaseStore(newTestPool(t))
	record := func(c narvipg.GuardCase) []narvipg.GuardCaseChange {
		t.Helper()
		changes, err := store.Record(ctx, c)
		if err != nil {
			t.Fatalf("Record: %v", err)
		}
		return changes
	}
	writes := []narvipg.GuardCaseWrite{{Guard: "floor.premise", RefusedReason: "questionable"}, {Guard: "floor.open_findings"}}

	first := record(guardCase("sha-1", writes...))
	want := []narvipg.GuardCaseChange{{Guard: "*", Inserted: true}, {Guard: "floor.premise", RefusedReason: "questionable", Inserted: true}, {Guard: "floor.open_findings", Inserted: true}}
	if !reflect.DeepEqual(first, want) {
		t.Errorf("first record changed %+v, want %+v", first, want)
	}
	for i := range 3 {
		if again := record(guardCase("sha-1", writes...)); len(again) != 0 {
			t.Errorf("record %d of the same case changed %+v, want nothing", i+2, again)
		}
	}
	if second := record(guardCase("sha-2", writes...)); !reflect.DeepEqual(second, want) {
		t.Errorf("a new head changed %+v, want %+v (a new case)", second, want)
	}
}

// TestGuardCaseStore_FirstReasonKept: a refusal is set on a case already
// evaluated without one, returned as a change that is not an insert; a
// later refusal for another reason changes nothing, the first reason stays.
func TestGuardCaseStore_FirstReasonKept(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	store := narvipg.NewGuardCaseStore(pool)
	steps := []struct {
		write narvipg.GuardCaseWrite
		want  []narvipg.GuardCaseChange
	}{
		{narvipg.GuardCaseWrite{Guard: "criterion.ci"}, []narvipg.GuardCaseChange{{Guard: "*", Inserted: true}, {Guard: "criterion.ci", Inserted: true}}},
		{narvipg.GuardCaseWrite{Guard: "criterion.ci", RefusedReason: "unread"}, []narvipg.GuardCaseChange{{Guard: "criterion.ci", RefusedReason: "unread"}}},
		{narvipg.GuardCaseWrite{Guard: "criterion.ci", RefusedReason: "failed"}, nil},
		{narvipg.GuardCaseWrite{Guard: "criterion.ci"}, nil},
	}
	for i, s := range steps {
		got, err := store.Record(ctx, guardCase("sha-1", s.write))
		if err != nil {
			t.Fatalf("step %d: Record: %v", i, err)
		}
		if !reflect.DeepEqual(got, s.want) {
			t.Errorf("step %d: changed %+v, want %+v", i, got, s.want)
		}
	}
	var reason string
	if err := pool.QueryRow(ctx, `SELECT refused_reason FROM guard_cases WHERE guard = 'criterion.ci' AND subject_rev = 'sha-1'`).Scan(&reason); err != nil {
		t.Fatalf("read the refusal: %v", err)
	}
	if reason != "unread" {
		t.Errorf("refused_reason = %q, want the first, %q", reason, "unread")
	}
}

// TestGuardCaseStore_ErrorRecordsNothing: a record that fails part-way
// writes none of its rows -- here its last write is refused by the table's
// own check.
func TestGuardCaseStore_ErrorRecordsNothing(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	store := narvipg.NewGuardCaseStore(pool)
	if _, err := store.Record(ctx, guardCase("sha-1", narvipg.GuardCaseWrite{Guard: "floor.premise"}, narvipg.GuardCaseWrite{Guard: ""})); err == nil {
		t.Fatal("Record with an empty guard succeeded, want the check's error")
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM guard_cases`).Scan(&n); err != nil {
		t.Fatalf("count guard_cases: %v", err)
	}
	if n != 0 {
		t.Errorf("%d rows written by a failed record, want 0", n)
	}
}
