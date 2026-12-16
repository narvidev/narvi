package opencodelive

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/inbound/verdictwire"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/evalbench"
	"github.com/narvidev/narvi/internal/sandboxagent/reviewtools"
)

// budgetPath is where the recorder serves the cost-budget read, the path
// sandbox-agent's budget server serves it at.
const budgetPath = "/review-cost-budget"

// registryPath is where the recorder refuses the runtime's package
// installs (caseEnv's registry), counting them.
const registryPath = "/package-registry/"

// recorder stands in for the control plane's verdict endpoint, for one
// case, on loopback: it checks a post's credentials as the endpoint does,
// reads its body through the endpoint's own parsing path at the case's
// depth, answers as the endpoint answers, and keeps the last payload it
// accepted, else the last one it refused, for the bench to record. It
// also serves the cost-budget read, from the case's metered spend.
type recorder struct {
	verdictPath, bearer, dispatchMessageID string
	gen                                    int
	depth                                  reviewtriage.ReviewDepth
	spent                                  func() (float64, bool)

	mu           sync.Mutex
	accepted     []byte
	refused      []byte
	posts        int
	registryHits int
}

// handler serves the verdict post at r.verdictPath and the cost-budget
// read at budgetPath.
func (r *recorder) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+r.verdictPath, r.postVerdict)
	mux.Handle(budgetPath, reviewtools.ReviewCostBudgetHandler(r.spent))
	mux.HandleFunc(registryPath, r.refuseRegistry)
	return mux
}

// refuseRegistry answers a package registry request with a refusal: a
// live review installs nothing.
func (r *recorder) refuseRegistry(w http.ResponseWriter, _ *http.Request) {
	r.mu.Lock()
	r.registryHits++
	r.mu.Unlock()
	writeError(w, http.StatusForbidden, "the review bench serves no package")
}

// registryRequests is how many package registry requests were refused.
func (r *recorder) registryRequests() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.registryHits
}

// payload is what the reviewer posted that the endpoint would record:
// the last accepted payload, else the last refused one, nil when none.
func (r *recorder) payload() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.accepted != nil {
		return r.accepted
	}
	return r.refused
}

// postVerdict answers a verdict post in the endpoint's order
// (httpapi.PostReviewVerdict): a missing or malformed bearer 401, a gen
// that is missing or not the case's 403, a wrong bearer 401, a body the
// endpoint cannot decode 400, a dispatch message id that is not the
// case's 403, a payload it refuses 400, else 201 with the shape the
// endpoint answers. A 400 is kept as the last refused payload; a 401 or
// 403 records nothing, as the endpoint records nothing.
func (r *recorder) postVerdict(w http.ResponseWriter, req *http.Request) {
	token, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		writeError(w, http.StatusUnauthorized, "missing or malformed bearer token")
		return
	}
	if gen, err := strconv.Atoi(req.Header.Get("X-Sandbox-Gen")); err != nil || gen != r.gen {
		writeError(w, http.StatusForbidden, "stale or missing sandbox gen")
		return
	}
	if subtle.ConstantTimeCompare([]byte(token), []byte(r.bearer)) != 1 {
		writeError(w, http.StatusUnauthorized, "invalid bearer token")
		return
	}
	// One byte over the cap is enough for Decode to refuse it as too
	// large; the rest is never read.
	body, err := io.ReadAll(io.LimitReader(req.Body, verdictwire.MaxBodyBytes+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "read the request body: "+err.Error())
		return
	}
	decoded, err := verdictwire.Decode(bytes.NewReader(body))
	if err != nil {
		r.keep(body, false)
		writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	if req.Header.Get("X-Sandbox-Dispatch-Message-Id") != r.dispatchMessageID {
		writeError(w, http.StatusForbidden, "no usable verdict-posting credential for this turn")
		return
	}
	facts := evalbench.ReplayFacts(r.depth)
	if _, err := evalbench.ParseVerdict(body, facts); err != nil {
		r.keep(body, false)
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	r.keep(body, true)
	writeJSON(w, http.StatusCreated, verdictResponse(decoded, facts))
}

func (r *recorder) keep(body []byte, accepted bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.posts++
	kept := append([]byte(nil), body...)
	if accepted {
		r.accepted = kept
	} else {
		r.refused = kept
	}
}

// verdictResponse is the 201 body the endpoint answers for an accepted
// payload, as for the pull request's first verdict: no finding stored
// before it, the repository's default of no block on high risk.
func verdictResponse(req restdtos.PostReviewVerdictRequest, facts verdictwire.ServerFacts) restdtos.PostReviewVerdictResponse {
	input := verdictwire.ToVerdictInput(req, facts)
	findings := reviewpost.BuildFindings(input)
	input.OpenFindings = reviewpost.BuildFindingsView(findings, nil).Tally.Open
	verdict, _ := reviewpost.BuildVerdict(input)
	hashes := make([]string, 0, len(findings))
	for _, f := range findings {
		hashes = append(hashes, f.IdentityHash)
	}
	return restdtos.PostReviewVerdictResponse{
		Shippable:             restdtos.PostReviewVerdictResponseShippable(verdict.Shippable),
		FormalReviewEvent:     restdtos.PostReviewVerdictResponseFormalReviewEvent(reviewpost.ComputeFormalReviewEvent(verdict.Shippable, verdict.RiskLevel, false)),
		SyncedLabel:           reviewpost.RiskLabel(verdict.RiskLevel),
		FindingIdentityHashes: hashes,
	}
}

// writeError writes the endpoint's error body.
func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
