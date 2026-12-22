package opencodelive

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/inbound/verdictwire"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

const (
	testVerdictPath = "/sessions/s1/review/verdict"
	testBearer      = "bearer-0123456789abcdef"
	testMessageID   = "message-0123456789abcdef"
)

// lightPayload is a payload the endpoint accepts on the light path.
func lightPayload(summary string) string {
	return `{"riskLevel":"low","premise":"ok","blastRadius":[],"filesChanged":1,"testsCoverage":"adequate","docsDrift":"none",` +
		`"proposedShippable":"auto","summary":"` + summary + `","digest":{"summary":"d","descriptionAdequacy":"ok","adequacyExplanation":"e"},` +
		`"factCheck":"done","factCheckKilled":0,"findings":[{"severity":"high","filePath":"a/b.go","line":5,"description":"x","source":"primary","defectClass":"error_path","repairScope":"local"}]}`
}

func testRecorder(spent float64) *recorder {
	return &recorder{verdictPath: testVerdictPath, bearer: testBearer, dispatchMessageID: testMessageID, gen: 1,
		depth: reviewtriage.DepthLight, spent: func() (float64, bool) { return spent, true }}
}

type post struct {
	auth, gen, message, body string
}

func goodPost(body string) post {
	return post{auth: "Bearer " + testBearer, gen: "1", message: testMessageID, body: body}
}

func (p post) send(h http.Handler) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+testVerdictPath, strings.NewReader(p.body))
	for name, v := range map[string]string{"Authorization": p.auth, "X-Sandbox-Gen": p.gen, "X-Sandbox-Dispatch-Message-Id": p.message} {
		if v != "" {
			req.Header.Set(name, v)
		}
	}
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

// TestRecorder: the recorder answers a post as the verdict endpoint does,
// in its order, and keeps the last accepted payload, else the last
// refused one; it serves the cost-budget read from the case's spend.
func TestRecorder(t *testing.T) {
	refusedBody := `{"riskLevel":"low"}`
	oversized := lightPayload(strings.Repeat("a", verdictwire.MaxBodyBytes))
	for _, tc := range []struct {
		name       string
		post       post
		wantStatus int
		kept       string // "" when nothing is kept
	}{
		{"no bearer", post{gen: "1", message: testMessageID, body: lightPayload("s")}, http.StatusUnauthorized, ""},
		{"not a bearer", post{auth: "Basic " + testBearer, gen: "1", message: testMessageID, body: lightPayload("s")}, http.StatusUnauthorized, ""},
		{"a wrong bearer", post{auth: "Bearer nope", gen: "1", message: testMessageID, body: lightPayload("s")}, http.StatusUnauthorized, ""},
		{"no gen", post{auth: "Bearer " + testBearer, message: testMessageID, body: lightPayload("s")}, http.StatusForbidden, ""},
		{"a wrong gen", post{auth: "Bearer " + testBearer, gen: "2", message: testMessageID, body: lightPayload("s")}, http.StatusForbidden, ""},
		{"a wrong gen before a wrong bearer", post{auth: "Bearer nope", gen: "2", message: testMessageID, body: lightPayload("s")}, http.StatusForbidden, ""},
		{"a wrong message id", post{auth: "Bearer " + testBearer, gen: "1", message: "other", body: lightPayload("s")}, http.StatusForbidden, ""},
		{"an undecodable body before a wrong message id", post{auth: "Bearer " + testBearer, gen: "1", message: "other", body: "{"}, http.StatusBadRequest, "{"},
		{"a body over 1 MiB", goodPost(oversized), http.StatusBadRequest, "oversized"},
		{"a refused payload", goodPost(refusedBody), http.StatusBadRequest, refusedBody},
		{"an accepted payload", goodPost(lightPayload("s")), http.StatusCreated, lightPayload("s")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := testRecorder(0)
			w := tc.post.send(rec.handler())
			if w.Code != tc.wantStatus {
				t.Fatalf("status %d, want %d (%s)", w.Code, tc.wantStatus, w.Body.String())
			}
			got := rec.payload()
			switch tc.kept {
			case "":
				if got != nil {
					t.Errorf("kept %q, want nothing", got)
				}
			case "oversized":
				if len(got) != verdictwire.MaxBodyBytes+1 {
					t.Errorf("kept %d bytes, want the cap plus one", len(got))
				}
			default:
				if string(got) != tc.kept {
					t.Errorf("kept %q, want %q", got, tc.kept)
				}
			}
			if w.Code == http.StatusCreated {
				var resp restdtos.PostReviewVerdictResponse
				if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
					t.Fatalf("201 body %s: %v", w.Body.String(), err)
				}
				if resp.SyncedLabel == "" || resp.Shippable == "" || resp.FormalReviewEvent == "" || len(resp.FindingIdentityHashes) != 1 {
					t.Errorf("201 body %+v, want the endpoint's shape", resp)
				}
			} else if !strings.Contains(w.Body.String(), `"error"`) {
				t.Errorf("error body %s, want the endpoint's", w.Body.String())
			}
		})
	}

	t.Run("the last accepted payload wins, a refused one never replaces it", func(t *testing.T) {
		rec := testRecorder(0)
		h := rec.handler()
		for _, p := range []post{goodPost(refusedBody), goodPost(lightPayload("first")), goodPost(lightPayload("second")), goodPost(refusedBody)} {
			p.send(h)
		}
		if got := string(rec.payload()); got != lightPayload("second") {
			t.Errorf("kept %q, want the last accepted payload", got)
		}
		rec = testRecorder(0)
		h = rec.handler()
		goodPost(`{"a":1}`).send(h)
		goodPost(refusedBody).send(h)
		if got := string(rec.payload()); got != refusedBody {
			t.Errorf("kept %q, want the last refused payload", got)
		}
	})

	t.Run("the budget read", func(t *testing.T) {
		for _, tc := range []struct {
			spent, ceiling float64
			skip           bool
		}{{0.1, 0.5, false}, {0.49, 0.5, true}} {
			rec := testRecorder(tc.spent)
			w := httptest.NewRecorder()
			rec.handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+budgetPath+"?ceilingUsd="+strconv.FormatFloat(tc.ceiling, 'f', -1, 64), nil))
			var got struct {
				SpentUSD, CeilingUSD float64
				ShouldSkip           bool
			}
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil {
				t.Fatalf("budget read %d %s", w.Code, w.Body.String())
			}
			if got.SpentUSD != tc.spent || got.CeilingUSD != tc.ceiling || got.ShouldSkip != tc.skip {
				t.Errorf("budget read %+v, want spent %v, ceiling %v, skip %v", got, tc.spent, tc.ceiling, tc.skip)
			}
		}
	})

	t.Run("a package registry request is refused and counted", func(t *testing.T) {
		rec := testRecorder(0)
		for range 2 {
			w := httptest.NewRecorder()
			rec.handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+registryPath+"@opencode-ai%2fplugin", nil))
			if w.Code != http.StatusForbidden {
				t.Errorf("status %d, want 403", w.Code)
			}
		}
		if got := rec.registryRequests(); got != 2 {
			t.Errorf("registryRequests() = %d, want 2", got)
		}
	})

	t.Run("a GET of the verdict path", func(t *testing.T) {
		w := httptest.NewRecorder()
		testRecorder(0).handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+testVerdictPath, nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("status %d, want 405", w.Code)
		}
	})
}
