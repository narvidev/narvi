package httpapi

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/authz"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
	"github.com/narvidev/narvi/internal/platform"
)

// The query parameters GET /api/decision-trace/units accepts: a
// repository's full name, and a unit kind (a pattern, as a manifest's
// kinds are, so a later kind is asked for and answers nothing here).
var (
	traceRepoParam = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}$`)
	traceKindParam = regexp.MustCompile(`^[a-z_]{1,32}$`)
)

// ListDecisionTraceUnits backs GET /api/decision-trace/units (technical
// plan §52.7): each unit's presence across the deployment's sessions, by
// origin then version, folded by decisiontrace.Aggregator from the step
// manifests Step 322 records. It reads and never writes.
//
// Gated by authz.ActionViewAnalytics (every role, a viewer included), as
// the other analytics reads: a manifest names paths and git ids, which the
// sessions' own reads already show the same roles (ActionViewSessions),
// and the aggregate serves only the kinds decisiontrace.Aggregated counts,
// whose versions are git ids or sha256s of platform text, so no keyed
// digest of content and no text leaves here.
//
// repo, when given, keeps the sessions one of whose repositories it is;
// kind keeps the units of that kind. A malformed parameter is 400, before
// anything is read.
//
// Bounded (platform.MaxDecisionTraceTurnsFolded and its siblings): it
// reads the newest turns of its scope, whole, while their manifests stay
// within the step budget (chooseTraceTurns), one turn's manifests at a time
// through the read Step 322's per-turn route uses, and serves the most
// present origins; truncated and originCount say what was left out. A
// cursor is not offered: the aggregate is recomputed on each request, and a
// cursor over it would skip or repeat origins as their counts move.
func ListDecisionTraceUnits(turns *postgres.TurnStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !authorize(w, r, authz.ActionViewAnalytics, authz.Resource{}) {
			return
		}
		ctx := r.Context()
		query := r.URL.Query()
		repo, kind := query.Get("repo"), query.Get("kind")
		if repo != "" && !traceRepoParam.MatchString(repo) {
			writeError(w, http.StatusBadRequest, "repo is not a repository's full name (owner/name)")
			return
		}
		if kind != "" && !traceKindParam.MatchString(kind) {
			writeError(w, http.StatusBadRequest, "kind is not a unit kind")
			return
		}

		rows, err := turns.ListDecisionTraceTurns(ctx, repo, platform.MaxDecisionTraceTurnsFolded+1)
		if err != nil {
			platform.Logger(ctx).Error("httpapi: list the turns of the decision-trace aggregate failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		chosen, truncated := chooseTraceTurns(rows, platform.MaxDecisionTraceTurnsFolded, platform.MaxDecisionTraceStepsFolded, platform.MaxTurnStepsListed)
		var since *time.Time
		if len(chosen) > 0 {
			oldest := chosen[len(chosen)-1].CreatedAt.Time
			since = &oldest
		}

		// The aggregator counts a unit's sessions on the turns of each
		// session coming together.
		bySession := slices.Clone(chosen)
		slices.SortStableFunc(bySession, func(a, b sqlcgen.ListDecisionTraceTurnsRow) int {
			return cmp.Or(bytes.Compare(a.SessionID.Bytes[:], b.SessionID.Bytes[:]), a.CreatedAt.Time.Compare(b.CreatedAt.Time))
		})
		agg := decisiontrace.NewAggregator(decisiontrace.UnitKind(kind))
		for _, t := range bySession {
			turn := decisiontrace.TurnPresence{
				Session: t.SessionID.String(), Turn: t.ID.String(), Traced: int(t.Traced), Untraced: int(t.Untraced),
			}
			if t.Traced > 0 {
				steps, err := turns.ListStepManifests(ctx, t.SessionID, t.ID, platform.MaxTurnStepsListed)
				if err != nil {
					platform.Logger(ctx).Error("httpapi: list a turn's steps for the decision-trace aggregate failed", "error", err)
					writeError(w, http.StatusInternalServerError, "internal error")
					return
				}
				if turn.Steps, err = stepPresences(steps); err != nil {
					platform.Logger(ctx).Error("httpapi: a stored step manifest did not decode", "error", err)
					writeError(w, http.StatusInternalServerError, "internal error")
					return
				}
			}
			if err := agg.Add(turn); err != nil {
				platform.Logger(ctx).Error("httpapi: the decision-trace aggregate refused a turn", "error", err)
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
		}
		result := agg.Result(platform.MaxDecisionTraceOriginsListed, platform.MaxDecisionTraceVersionsListed)
		writeJSON(w, http.StatusOK, decisionTraceUnitsToDTO(result, len(chosen), since, truncated))
	}
}

// chooseTraceTurns is the prefix of rows, the newest turns first, the
// aggregate folds: at most maxTurns turns, whole, while the manifests read
// of them (each turn's first perTurn at most) stay within maxSteps. It
// reports whether rows held a turn it left out: the caller reads one turn
// more than maxTurns to learn so.
func chooseTraceTurns(rows []sqlcgen.ListDecisionTraceTurnsRow, maxTurns, maxSteps, perTurn int) ([]sqlcgen.ListDecisionTraceTurnsRow, bool) {
	budget := maxSteps
	for i, row := range rows {
		read := min(int(row.Traced), perTurn)
		if i == maxTurns || read > budget {
			return rows[:i], true
		}
		budget -= read
	}
	return rows, false
}

// stepPresences reads a turn's stored manifests as the aggregate takes
// them.
func stepPresences(rows []sqlcgen.ListTurnStepManifestsRow) ([]decisiontrace.StepPresence, error) {
	out := make([]decisiontrace.StepPresence, len(rows))
	for i, row := range rows {
		var entered []decisiontrace.Unit
		if err := json.Unmarshal(row.Entered, &entered); err != nil {
			return nil, fmt.Errorf("step %s units: %w", row.StepID, err)
		}
		left := make([]int, len(row.LeftOrdinals))
		for j, o := range row.LeftOrdinals {
			left[j] = int(o)
		}
		out[i] = decisiontrace.StepPresence{
			StepID: row.StepID, Lane: row.Lane, Index: int(row.StepIndex),
			Capture: decisiontrace.Capture(row.Capture), Segmented: row.Segmented, Rebased: row.Rebased,
			Entered: entered, Left: left, RecordedAt: row.CreatedAt.Time,
		}
	}
	return out, nil
}

func decisionTraceUnitsToDTO(a decisiontrace.Aggregate, turns int, since *time.Time, truncated bool) restdtos.DecisionTraceUnitsResponse {
	var share restdtos.DecisionTraceCoverageShare
	if s, ok := a.Coverage.Share(); ok {
		share = &s
	}
	origins := make([]restdtos.DecisionTraceOrigin, len(a.Origins))
	for i, o := range a.Origins {
		versions := make([]restdtos.DecisionTraceVersion, len(o.Versions))
		for j, v := range o.Versions {
			versions[j] = restdtos.DecisionTraceVersion{
				Version: nonEmpty(v.Version), Steps: v.Steps, Turns: v.Turns, Sessions: v.Sessions,
				Entered: v.Entered, FirstSeen: v.FirstSeen, LastSeen: v.LastSeen,
			}
		}
		origins[i] = restdtos.DecisionTraceOrigin{
			Kind: string(o.Kind), Repo: nonEmpty(o.Repo), Origin: nonEmpty(o.Origin),
			Steps: o.Steps, Turns: o.Turns, Sessions: o.Sessions, Entered: o.Entered,
			FirstSeen: o.FirstSeen, LastSeen: o.LastSeen, VersionCount: o.VersionCount, Versions: versions,
		}
	}
	return restdtos.DecisionTraceUnitsResponse{
		Coverage: restdtos.DecisionTraceCoverage{
			Steps: a.Coverage.Steps, Traced: a.Coverage.Traced, Folded: a.Coverage.Folded, Share: share,
		},
		Turns:       turns,
		Since:       since,
		Truncated:   truncated,
		Origins:     origins,
		OriginCount: a.OriginCount,
	}
}
