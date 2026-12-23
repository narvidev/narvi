//go:build integration

package pi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc/pitest"
)

// findingsTool is the request a composition prompt tells the agent to
// make: its URL, bearer and gen, as the model reads them.
var findingsTool = regexp.MustCompile(`POST (\S+)\nAuthorization: Bearer (\S+)\nX-Sandbox-Gen: (\S+)\n`)

// TestRealPi_CompositionPassPostsItsFindings: the release composition pass
// (technical plan §15.3) runs on the pinned pi as the control plane renders
// it and the sandbox agent completes it. The model receives the release's
// diff and the findings tool's address, posts its findings with pi's own
// bash, and the endpoint reads a well-formed request; the turn then
// completes. It needs no verdict tool and no review sub-agent, which is
// why a review session's other turns stay refused on pi
// (agentruntime.Needs).
func TestRealPi_CompositionPassPostsItsFindings(t *testing.T) {
	const (
		path   = "/sessions/" + testSessionID + "/release-manifest/composition-findings"
		bearer = "sandbox-bearer-of-this-gen"
		body   = `{"findings":[{"kind":"conflict","detail":"two pull requests add migration 000042"}]}`
	)
	type posted struct {
		method, path, auth, gen, contentType string
		request                              restdtos.PostReleaseCompositionFindingsRequest
		err                                  error
	}
	var mu sync.Mutex
	var got []posted
	controlPlane := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		p := posted{method: req.Method, path: req.URL.Path, auth: req.Header.Get("Authorization"), gen: req.Header.Get("X-Sandbox-Gen"), contentType: req.Header.Get("Content-Type")}
		p.err = json.NewDecoder(req.Body).Decode(&p.request)
		mu.Lock()
		got = append(got, p)
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(controlPlane.Close)

	r := newRig(t, func(n int, req pitest.Request) []map[string]any {
		if n > 0 {
			return pitest.TextReply("The findings are posted.")
		}
		tool := findingsTool.FindStringSubmatch(req.LastUserText())
		if tool == nil {
			return pitest.TextReply("the prompt names no findings tool")
		}
		return pitest.ToolReply("bash", map[string]any{"command": "curl -sS -o /dev/null -w 'status %{http_code}' -X POST '" + tool[1] + "'" +
			" -H 'Authorization: Bearer " + tool[2] + "' -H 'X-Sandbox-Gen: " + tool[3] + "' -H 'Content-Type: application/json' --data '" + body + "'"})
	})
	// The placeholders the sandbox agent substitutes, whatever the runtime
	// (cmd/sandbox-agent's renderCompositionFindingsToolPromptText).
	text := strings.NewReplacer(
		review.CompositionFindingsToolURLPlaceholder, controlPlane.URL+path,
		review.CompositionFindingsToolBearerPlaceholder, bearer,
		review.CompositionFindingsToolGenPlaceholder, "7",
	).Replace(review.RenderCompositionReviewPrompt("Review this release's composition.", review.PreFetchedContext{Diff: "diff --git a/migrations/000042_a.sql b/migrations/000042_a.sql"}))

	res := r.turn(context.Background(), prompt(text, nil))
	if res.err != nil {
		t.Fatal(res.err)
	}
	if ec := res.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Fatalf("outcome %s (%v), want completed", ec.Outcome, derefString(ec.Reason))
	}
	validate(t, eventsSchema(t), res)

	reqs := r.fake.Requests()
	if len(reqs) == 0 || !strings.Contains(reqs[0].LastUserText(), "a/migrations/000042_a.sql") {
		t.Fatal("the model did not receive the release's diff")
	}
	if !slices.Contains(reqs[0].ToolNames(), "bash") {
		t.Fatalf("tools offered %v, want bash among them", reqs[0].ToolNames())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("the control plane received %d requests, want the findings once", len(got))
	}
	p := got[0]
	if p.err != nil || p.method != http.MethodPost || p.path != path || p.auth != "Bearer "+bearer || p.gen != "7" || p.contentType != "application/json" {
		t.Fatalf("the findings came as %+v", p)
	}
	want := restdtos.ReleaseCompositionFinding{Kind: restdtos.ReleaseCompositionFindingKindConflict, Detail: "two pull requests add migration 000042"}
	if !slices.Equal(p.request.Findings, []restdtos.ReleaseCompositionFinding{want}) {
		t.Fatalf("findings %+v, want %+v", p.request.Findings, want)
	}
	var results []sandboxws.ToolResult
	for _, ev := range res.events {
		if tr, ok := ev.(sandboxws.ToolResult); ok {
			results = append(results, tr)
		}
	}
	if len(results) != 1 || results[0].IsError || !strings.Contains(pitest.Flatten(map[string]any(results[0].Output)), "status 201") {
		t.Fatalf("tool results %+v, want the command's own, reading status 201", results)
	}
}
