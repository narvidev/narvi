package githubapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	"github.com/narvidev/narvi/internal/app/ports"
)

// noStatuses is the combined status of a head with no legacy commit
// status at all: GitHub answers pending with total_count 0, which carries
// no signal.
var noStatuses = writeJSON(map[string]any{"state": "pending", "total_count": 0, "statuses": []map[string]any{}})

func combinedStatus(state, contextState string) requiredChecksHandler {
	return writeJSON(map[string]any{"state": state, "total_count": 1, "statuses": []map[string]any{
		{"id": 1, "context": "legacy/ci", "state": contextState},
	}})
}

func checkRuns(conclusions ...any) requiredChecksHandler {
	runs := make([]map[string]any, 0, len(conclusions))
	for i, c := range conclusions {
		runs = append(runs, map[string]any{"name": "check-" + string(rune('a'+i)), "conclusion": c, "app": map[string]any{"id": 15368, "slug": "github-actions"}})
	}
	return writeJSON(map[string]any{"total_count": len(runs), "check_runs": runs})
}

// TestFetchCIConclusionLive_States pins the open pull request's CI read
// at its head, one row per case, through GetOpenPR: CI still running is
// pending; a failure wins over everything; a cancelled run is unknown,
// even beside a running one, since it never finishes by itself; a
// degraded read is unknown, never pending, since its unread half may
// hold a failure; a head with nothing to go by is unknown.
func TestFetchCIConclusionLive_States(t *testing.T) {
	t.Parallel()
	failGET := writeStatus(http.StatusInternalServerError, `{"message":"boom"}`, nil)
	tests := []struct {
		name         string
		status       requiredChecksHandler
		checkRuns    requiredChecksHandler
		want         ports.CIConclusion
		wantDegraded bool
	}{
		{"nothing reported", noStatuses, checkRuns(), ports.CIConclusionUnknown, false},
		{"every run passed", noStatuses, checkRuns("success", "neutral"), ports.CIConclusionSuccess, false},
		{"one run in progress", noStatuses, checkRuns("success", nil), ports.CIConclusionPending, false},
		{"only queued runs", noStatuses, checkRuns(nil, nil), ports.CIConclusionPending, false},
		{"status pending", combinedStatus("pending", "pending"), checkRuns("success"), ports.CIConclusionPending, false},
		{"status pending, no check run", combinedStatus("pending", "pending"), checkRuns(), ports.CIConclusionPending, false},
		{"status passed, a run in progress", combinedStatus("success", "success"), checkRuns(nil), ports.CIConclusionPending, false},
		{"cancelled", noStatuses, checkRuns("success", "cancelled"), ports.CIConclusionUnknown, false},
		{"cancelled beside a run in progress", noStatuses, checkRuns(nil, "cancelled"), ports.CIConclusionUnknown, false},
		{"cancelled beside a pending status", combinedStatus("pending", "pending"), checkRuns("cancelled"), ports.CIConclusionUnknown, false},
		{"one failed, one running", noStatuses, checkRuns("failure", nil), ports.CIConclusionFailure, false},
		{"status error, a run in progress", combinedStatus("error", "error"), checkRuns(nil), ports.CIConclusionFailure, false},
		{"check runs GET fails, status pending", combinedStatus("pending", "pending"), failGET, ports.CIConclusionUnknown, true},
		{"status GET fails, a run in progress", failGET, checkRuns(nil), ports.CIConclusionUnknown, true},
		{"check runs truncated, a run in progress", noStatuses, writeJSON(map[string]any{"total_count": 140, "check_runs": []map[string]any{
			{"name": "build", "conclusion": nil, "app": map[string]any{"id": 15368}},
		}}), ports.CIConclusionUnknown, true},
		{"only skipped or stale runs", noStatuses, checkRuns("skipped", "stale"), ports.CIConclusionUnknown, false},
		{"only narvi/review, still running", noStatuses, writeJSON(map[string]any{"total_count": 1, "check_runs": []map[string]any{
			{"name": "narvi/review", "conclusion": nil, "app": map[string]any{"id": 7}},
		}}), ports.CIConclusionUnknown, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/acme/widgets/pulls/9":
					writeJSON(map[string]any{"number": 9, "state": "open", "head": map[string]any{"sha": "h9"}, "base": map[string]any{"ref": "main"}})(w, r)
				case "/repos/acme/widgets/pulls/9/reviews", "/repos/acme/widgets/pulls/9/files":
					writeJSON([]map[string]any{})(w, r)
				case "/repos/acme/widgets/commits/h9/status":
					tc.status(w, r)
				case "/repos/acme/widgets/commits/h9/statuses":
					writeJSON([]map[string]any{})(w, r)
				case "/repos/acme/widgets/commits/h9/check-runs":
					tc.checkRuns(w, r)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()

			pr, found, err := githubapi.New(server.Client(), server.URL).GetOpenPR(context.Background(), "acme", "widgets", 9, "tok")
			if err != nil || !found {
				t.Fatalf("GetOpenPR() = (found %v, err %v), want found and no error", found, err)
			}
			if pr.CIConclusion != tc.want || pr.CIConclusionDegraded != tc.wantDegraded {
				t.Errorf("CI = (%v, degraded %v), want (%v, degraded %v)", pr.CIConclusion, pr.CIConclusionDegraded, tc.want, tc.wantDegraded)
			}
		})
	}
}

// TestFetchCIConclusion_MergedNeverPending pins that the release path's
// CI read at a merged commit never reports pending, whatever is still
// running there: its value lands in the release manifest, whose CI enum
// has no pending. A running check counts for nothing on that path.
func TestFetchCIConclusion_MergedNeverPending(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		status map[string]any
		runs   []map[string]any
		want   ports.CIConclusion
	}{
		{"a run in progress beside a passed one, a status pending",
			map[string]any{"state": "pending", "total_count": 1, "statuses": []map[string]any{{"id": 1, "context": "legacy/ci", "state": "pending"}}},
			[]map[string]any{{"name": "build", "conclusion": nil}, {"name": "lint", "conclusion": "success"}},
			ports.CIConclusionSuccess},
		{"only a run in progress, a status pending",
			map[string]any{"state": "pending", "total_count": 1, "statuses": []map[string]any{{"id": 1, "context": "legacy/ci", "state": "pending"}}},
			[]map[string]any{{"name": "build", "conclusion": nil}},
			ports.CIConclusionUnknown},
		{"a run in progress beside a failed one",
			map[string]any{"state": "pending", "total_count": 0, "statuses": []map[string]any{}},
			[]map[string]any{{"name": "build", "conclusion": nil}, {"name": "lint", "conclusion": "failure"}},
			ports.CIConclusionFailure},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/repos/acme/widgets/compare/main...release-1.0":
					_ = json.NewEncoder(w).Encode(map[string]any{"commits": []map[string]any{
						{"commit": map[string]any{"message": "Merge pull request #50 from acme/widgets/x"}},
					}})
				case "/repos/acme/widgets/pulls/50":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"number": 50, "title": "x", "merged": true,
						"merged_at": "2024-06-01T00:00:00Z", "merge_commit_sha": "sha50",
						"base": map[string]any{"ref": "main"}, "labels": []map[string]any{},
					})
				case "/repos/acme/widgets/pulls/50/reviews":
					_ = json.NewEncoder(w).Encode([]map[string]any{{"state": "APPROVED"}})
				case "/repos/acme/widgets/commits/sha50/status":
					_ = json.NewEncoder(w).Encode(tc.status)
				case "/repos/acme/widgets/commits/sha50/check-runs":
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(tc.runs), "check_runs": tc.runs})
				case "/repos/acme/widgets/pulls/50/files":
					_ = json.NewEncoder(w).Encode([]map[string]any{})
				case "/repos/acme/widgets/pulls/50/commits":
					_ = json.NewEncoder(w).Encode([]map[string]any{{"parents": []map[string]any{{"sha": "p1"}}}})
				case "/search/issues":
					_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{}})
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()

			merged, _, err := githubapi.New(server.Client(), server.URL).ListMergedBetween(context.Background(), ports.ListMergedBetweenSpec{
				Owner: "acme", Repo: "widgets", BaseRef: "main", HeadRef: "release-1.0", Token: "tok",
			})
			if err != nil || len(merged) != 1 {
				t.Fatalf("ListMergedBetween() = (%d merged, err %v), want one", len(merged), err)
			}
			got := merged[0].CIConclusionAtMergeSHA
			if got == ports.CIConclusionPending || got != tc.want {
				t.Errorf("CIConclusionAtMergeSHA = %v, want %v (never pending)", got, tc.want)
			}
		})
	}
}
