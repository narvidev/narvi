// This file (modelrouterreadout.go) implements the model router's readout
// and its calibration labels (technical plan §50.6):
//
//   - GET /api/model-router/readout?parameters=<id>&compare=<id>&since=<time>
//     (every role that reads the analytics)
//   - PUT /api/model-router/sessions/{sessionID}/label  (an administrator's
//     calibration label on a rated session)
//
// The readout only reads, in one read-only transaction: what the router
// recorded under one version (session_routing, the turns' router_*
// columns), counted by modelrouter.Summarize; the calibration factors
// modelrouter.SuggestFactors suggests from the labelled sessions of the
// version's rater; and, when another version is named, modelrouter.Replay
// deciding the same sessions again under it, from the distributions their
// rater stated, with what can be picked now and the model a turn would run
// now. It carries no content: no prompt, no answer's text, no rater
// instruction and no session's id.
//
// It is bounded as every analytics read is: never further back than its
// window (platform.Timeouts.ModelRouterReadoutWindow, a since further back
// read as the window's start), and at most the newest
// platform.MaxModelRouterReadoutSessions sessions of the version, which
// the turns and the replay count too, and the newest
// platform.MaxModelRouterReadoutLabels labelled sessions, each read a
// backward range of an index of its own (migrations/000220), with truncated
// set when the window held more.
//
// The label writes the label alone (migrations/000220) and its audit_log
// row, model_router.session_labelled on resource session/<id>, in one
// transaction: it changes no decision, no pick and no turn, so nothing a
// session runs changes. It is the router's own write action,
// authz.ActionManageModelRouter, admin only, from an interactive session,
// a request carrying an MCP grant refused (modelRouterWrite), since a
// label becomes calibration factors once an administrator saves them.

package httpapi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/auditlog"
	appmodelrouter "github.com/narvidev/narvi/internal/app/modelrouter"
	"github.com/narvidev/narvi/internal/domain/authz"
	"github.com/narvidev/narvi/internal/domain/modelrouter"
	"github.com/narvidev/narvi/internal/domain/providercredential"
	"github.com/narvidev/narvi/internal/platform"
)

// The label's audit_log names, resource session/<id>.
const (
	auditActionModelRouterSessionLabelled = "model_router.session_labelled"
	auditResourceTypeSession              = "session"
	modelRouterNotRatedMessage            = "the model router has no stated distribution for this session to label"
	modelRouterNoActiveVersionMessage     = "no model router version is active: name one with parameters"
)

// GetModelRouterReadout backs GET /api/model-router/readout: 403 unless
// the caller passes authz.ActionViewAnalytics; 400 for a malformed
// parameters or compare id or since instant (RFC 3339); 404 for a version
// that does not exist, or with no parameters named and none active.
// Otherwise 200 with restdtos.ModelRouterReadout, read in one read-only
// transaction from since, or from the window's start when since is absent
// or further back.
func GetModelRouterReadout(deps ModelRouterDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		logger := platform.Logger(ctx)
		if !authorize(w, r, authz.ActionViewAnalytics, authz.Resource{}) {
			return
		}
		q := r.URL.Query()
		var versionID, compareID pgtype.UUID
		if s := q.Get("parameters"); s != "" {
			if err := versionID.Scan(s); err != nil {
				writeError(w, http.StatusBadRequest, "malformed parameters: want a version id")
				return
			}
		}
		if s := q.Get("compare"); s != "" {
			if err := compareID.Scan(s); err != nil {
				writeError(w, http.StatusBadRequest, "malformed compare: want a version id")
				return
			}
		}
		from := time.Now().Add(-deps.ReadoutWindow)
		if s := q.Get("since"); s != "" {
			t, err := time.Parse(time.RFC3339Nano, s)
			if err != nil {
				writeError(w, http.StatusBadRequest, "malformed since: want an RFC 3339 instant")
				return
			}
			if t.After(from) {
				from = t
			}
		}

		tx, err := deps.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			logger.Error("httpapi: model router readout: begin tx failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		out, status, message, err := readModelRouterReadout(ctx, deps, tx, versionID, compareID, from)
		if err != nil {
			logger.Error("httpapi: model router readout failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if status != 0 {
			writeError(w, status, message)
			return
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// readoutVersion is a stored version, decoded.
type readoutVersion struct {
	row    sqlcgen.GetModelRouterParametersRow
	params modelrouter.Parameters
}

// dto is v as the readout names it.
func (v readoutVersion) dto() restdtos.ModelRouterReadoutVersion {
	return restdtos.ModelRouterReadoutVersion{Id: v.row.ID.String(), Version: v.row.Version}
}

// readModelRouterReadout reads the readout on tx, from the instant from.
// A status other than 0 is a refusal to answer with message; err a read
// that failed.
func readModelRouterReadout(ctx context.Context, deps ModelRouterDeps, tx pgx.Tx, versionID, compareID pgtype.UUID, from time.Time) (restdtos.ModelRouterReadout, int, string, error) {
	settings := deps.Settings.WithTx(tx)
	routing := deps.Routing.WithTx(tx)
	if !versionID.Valid {
		row, err := settings.ModelRouter(ctx)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return restdtos.ModelRouterReadout{}, 0, "", fmt.Errorf("read the trigger: %w", err)
		}
		if !row.ModelRouterParametersID.Valid {
			return restdtos.ModelRouterReadout{}, http.StatusNotFound, modelRouterNoActiveVersionMessage, nil
		}
		versionID = row.ModelRouterParametersID
	}
	version, found, err := readReadoutVersion(ctx, settings, versionID)
	if err != nil || !found {
		return restdtos.ModelRouterReadout{}, http.StatusNotFound, "no such model router version", err
	}
	var compare readoutVersion
	if compareID.Valid {
		if compare, found, err = readReadoutVersion(ctx, settings, compareID); err != nil || !found {
			return restdtos.ModelRouterReadout{}, http.StatusNotFound, "no such model router version to compare", err
		}
	}

	rows, err := routing.Readout(ctx, version.row.ID, from, platform.MaxModelRouterReadoutSessions+1)
	if err != nil {
		return restdtos.ModelRouterReadout{}, 0, "", fmt.Errorf("read the version's sessions: %w", err)
	}
	truncated := len(rows) > platform.MaxModelRouterReadoutSessions
	rows = rows[:min(len(rows), platform.MaxModelRouterReadoutSessions)]
	sessions := make([]modelrouter.ReadoutSession, 0, len(rows))
	replay := make([]modelrouter.ReplaySession, 0, len(rows))
	for _, row := range rows {
		s, raw := readoutSession(row)
		sessions = append(sessions, s)
		replay = append(replay, modelrouter.ReplaySession{Reason: s.Reason, Raw: raw, Level: s.Level, Pick: s.Pick})
	}
	labelledRows, err := routing.LabelledRatings(ctx, from, platform.MaxModelRouterReadoutLabels+1)
	if err != nil {
		return restdtos.ModelRouterReadout{}, 0, "", fmt.Errorf("read the labelled sessions: %w", err)
	}
	labelsTruncated := len(labelledRows) > platform.MaxModelRouterReadoutLabels
	labelledRows = labelledRows[:min(len(labelledRows), platform.MaxModelRouterReadoutLabels)]
	labelled := make([]modelrouter.LabelledRating, 0, len(labelledRows))
	for _, row := range labelledRows {
		var rater modelrouter.Rater
		raw, ok := decodeRawDistribution(row.RawDistribution)
		if !ok || row.LabelLevel == nil || json.Unmarshal(row.Rater, &rater) != nil {
			continue
		}
		labelled = append(labelled, modelrouter.LabelledRating{Rater: rater.Key(), Raw: raw, Label: modelrouter.Level(*row.LabelLevel)})
	}
	turns, err := routing.TurnPicks(ctx, version.row.ID, from, platform.MaxModelRouterReadoutSessions)
	if err != nil {
		return restdtos.ModelRouterReadout{}, 0, "", fmt.Errorf("count the version's turns: %w", err)
	}

	summary := modelrouter.Summarize(sessions)
	suggestion := modelrouter.SuggestFactors(version.params.Rater.Key(), labelled)
	out := restdtos.ModelRouterReadout{
		Version:           version.dto(),
		Since:             from,
		WindowDays:        windowDays(deps.ReadoutWindow),
		Truncated:         truncated,
		Sessions:          readoutSessionsDTO(summary),
		RatedByLevel:      levelCountsDTO(summary.RatedByLevel),
		Ratings:           readoutRatingsDTO(summary),
		Picks:             pickCountsDTO(summary.Picks),
		Turns:             restdtos.ModelRouterReadoutTurns{WithPick: int(turns.WithPick), RanPick: int(turns.RanPick)},
		Labels:            readoutLabelsDTO(summary),
		Suggestion:        readoutSuggestionDTO(version.params.Rater.Model, suggestion, labelsTruncated),
		EstimatedPickCost: restdtos.ModelRouterReadoutCost{Status: restdtos.ModelRouterReadoutCostStatusNotMeasured},
	}
	if compareID.Valid {
		servedRows, err := deps.ProviderCredentials.WithTx(tx).ServedNonPersonalKinds(ctx)
		if err != nil {
			return restdtos.ModelRouterReadout{}, 0, "", fmt.Errorf("read the providers served: %w", err)
		}
		served := make(map[providercredential.Provider][]providercredential.Kind, len(servedRows))
		for _, row := range servedRows {
			p := providercredential.Provider(row.Provider)
			served[p] = append(served[p], providercredential.Kind(row.Kind))
		}
		candidates, err := appmodelrouter.ReplayCandidates(ctx, deps.Resolver, deps.Added, served, compare.params.Models())
		if err != nil {
			return restdtos.ModelRouterReadout{}, 0, "", fmt.Errorf("read the compared version's candidates: %w", err)
		}
		outcome, why, differ := modelrouter.Replay(version.params, compare.params, replay, candidates, deps.PiDefaultModel)
		c := &restdtos.ModelRouterReadoutCompare{
			Version:      compare.dto(),
			Comparable:   !differ,
			Sessions:     outcome.Sessions,
			Levels:       levelCountsDTO(outcome.Levels),
			Picks:        pickCountsDTO(outcome.Picks),
			LevelDiffers: outcome.LevelDiffers,
			PickDiffers:  outcome.PickDiffers,
		}
		if differ {
			c.NotComparable = &restdtos.ModelRouterReadoutReplayNotComparable{Value: string(why)}
		}
		out.Compare = c
	}
	return out, 0, "", nil
}

// windowDays is window in whole days, rounded up, so that no count reaches
// further back than the days it names; at least 1.
func windowDays(window time.Duration) int {
	return max(int(math.Ceil(window.Hours()/24)), 1)
}

// readReadoutVersion reads and decodes the version id names; false when
// it does not exist.
func readReadoutVersion(ctx context.Context, src interface {
	ModelRouterParameters(context.Context, pgtype.UUID) (sqlcgen.GetModelRouterParametersRow, error)
}, id pgtype.UUID) (readoutVersion, bool, error) {
	row, err := src.ModelRouterParameters(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return readoutVersion{}, false, nil
	}
	if err != nil {
		return readoutVersion{}, false, fmt.Errorf("read version %s: %w", id.String(), err)
	}
	var p modelrouter.Parameters
	if err := json.Unmarshal(row.Content, &p); err != nil {
		return readoutVersion{}, false, fmt.Errorf("decode version %s: %w", row.Version, err)
	}
	return readoutVersion{row: row, params: p}, true, nil
}

// readoutSession is one stored session as the readout counts it, and the
// distribution its rater stated (nil when none decodes).
func readoutSession(row sqlcgen.ListSessionRoutingReadoutRow) (modelrouter.ReadoutSession, map[modelrouter.Level]float64) {
	s := modelrouter.ReadoutSession{
		Reason:    modelrouter.Reason(stringOrEmpty(row.Reason)),
		Answer:    modelrouter.RatingStatus(stringOrEmpty(row.Answer)),
		Late:      row.Late,
		LatencyMS: row.LatencyMs,
		Level:     modelrouter.Level(stringOrEmpty(row.Level)),
		Pick: modelrouter.Pick{
			Model:  stringOrEmpty(row.PickModel),
			Effort: stringOrEmpty(row.PickEffort),
			Source: modelrouter.Source(stringOrEmpty(row.PickSource)),
		},
		Label: modelrouter.Level(stringOrEmpty(row.LabelLevel)),
	}
	if f, err := row.CostUsd.Float64Value(); err == nil && f.Valid {
		v := f.Float64
		s.CostUSD = &v
	}
	raw, _ := decodeRawDistribution(row.RawDistribution)
	return s, raw
}

// readoutSessionsDTO is the sessions' counts, the reasons in the wire's
// order and a reason no session has left out.
func readoutSessionsDTO(s modelrouter.Summary) restdtos.ModelRouterReadoutSessions {
	out := restdtos.ModelRouterReadoutSessions{Total: s.Sessions, Undecided: s.Undecided, ByReason: []restdtos.ModelRouterReadoutReasonCount{}}
	for _, reason := range modelrouter.Reasons() {
		if n := s.ByReason[reason]; n > 0 {
			out.ByReason = append(out.ByReason, restdtos.ModelRouterReadoutReasonCount{Reason: restdtos.ModelRouterReadoutReasonCountReason(reason), Count: n})
		}
	}
	return out
}

// readoutRatingsDTO is the rating calls' counts, cost and latency.
func readoutRatingsDTO(s modelrouter.Summary) restdtos.ModelRouterReadoutRatings {
	out := restdtos.ModelRouterReadoutRatings{
		Answered: s.Answered, Failed: s.Failed, AnsweredLate: s.AnsweredLate,
		CostUsd: s.CostUSD, UnpricedCalls: s.UnpricedCalls,
	}
	if s.LatencyMedianMS != nil {
		v := int(*s.LatencyMedianMS)
		out.LatencyMedianMs = &v
	}
	if s.LatencyP95MS != nil {
		v := int(*s.LatencyP95MS)
		out.LatencyP95Ms = &v
	}
	return out
}

// levelCountsDTO is counts by level, 0 for a level absent.
func levelCountsDTO(counts map[modelrouter.Level]int) restdtos.ModelRouterLevelCounts {
	return restdtos.ModelRouterLevelCounts{
		XS: counts[modelrouter.LevelXS], S: counts[modelrouter.LevelS], M: counts[modelrouter.LevelM],
		L: counts[modelrouter.LevelL], XL: counts[modelrouter.LevelXL],
	}
}

// pickCountsDTO is counts by pick, the most frequent first, then by
// model, effort and source.
func pickCountsDTO(counts map[modelrouter.Pick]int) []restdtos.ModelRouterReadoutPickCount {
	picks := make([]modelrouter.Pick, 0, len(counts))
	for p := range counts {
		picks = append(picks, p)
	}
	slices.SortFunc(picks, func(a, b modelrouter.Pick) int {
		return cmp.Or(cmp.Compare(counts[b], counts[a]), cmp.Compare(a.Model, b.Model), cmp.Compare(a.Effort, b.Effort), cmp.Compare(a.Source, b.Source))
	})
	out := make([]restdtos.ModelRouterReadoutPickCount, 0, len(picks))
	for _, p := range picks {
		out = append(out, restdtos.ModelRouterReadoutPickCount{
			Model:  nonEmpty(p.Model),
			Effort: nonEmpty(p.Effort),
			Source: restdtos.ModelRouterReadoutPickCountSource(p.Source),
			Count:  counts[p],
		})
	}
	return out
}

// readoutLabelsDTO is the labelled sessions' count and the labels against
// the levels, in level order.
func readoutLabelsDTO(s modelrouter.Summary) restdtos.ModelRouterReadoutLabels {
	out := restdtos.ModelRouterReadoutLabels{Count: s.Labelled, ByLevel: []restdtos.ModelRouterReadoutLabelCell{}}
	for _, level := range modelrouter.Levels() {
		for _, label := range modelrouter.Levels() {
			if n := s.LabelByLevel[modelrouter.LabelCell{Level: level, Label: label}]; n > 0 {
				out.ByLevel = append(out.ByLevel, restdtos.ModelRouterReadoutLabelCell{
					Level: restdtos.ModelRouterReadoutLabelCellLevel(level), Label: restdtos.ModelRouterReadoutLabelCellLabel(label), Count: n,
				})
			}
		}
	}
	return out
}

// readoutSuggestionDTO is the suggested factors, null with no label
// counted; truncated when more labelled sessions were left out.
func readoutSuggestionDTO(raterModel string, s modelrouter.Suggestion, truncated bool) restdtos.ModelRouterReadoutSuggestion {
	byLevel := make(map[modelrouter.Level]int, len(s.Levels))
	for l, ls := range s.Levels {
		byLevel[l] = ls.Labels
	}
	out := restdtos.ModelRouterReadoutSuggestion{RaterModel: raterModel, Labels: s.Labels, LabelsByLevel: levelCountsDTO(byLevel), Truncated: truncated}
	if f := s.Factors(); f != nil {
		out.Factors = &restdtos.ModelRouterReadoutSuggestionFactors{
			XS: f[modelrouter.LevelXS], S: f[modelrouter.LevelS], M: f[modelrouter.LevelM],
			L: f[modelrouter.LevelL], XL: f[modelrouter.LevelXL],
		}
	}
	return out
}

// LabelModelRouterSession backs PUT
// /api/model-router/sessions/{sessionID}/label
// (restdtos.LabelModelRouterSessionRequest): modelRouterWrite's refusals;
// 400 for a malformed session id or body, or a level that is none of XS to
// XL; 404 for a session that does not exist; 409 for one the router never
// rated, or whose rater stated no distribution the router can read
// (modelrouter.Stated). Otherwise the label and its
// model_router.session_labelled audit row, naming the level before and
// after, commit together; the label the session already has writes
// nothing. 200 answers the session's restdtos.SessionRouting.
func LabelModelRouterSession(deps ModelRouterDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		logger := platform.Logger(ctx)
		actor, ok := modelRouterWrite(w, r)
		if !ok {
			return
		}
		var sessionID pgtype.UUID
		if err := sessionID.Scan(chi.URLParam(r, "sessionID")); err != nil {
			writeError(w, http.StatusBadRequest, "malformed session id")
			return
		}
		var contract restdtos.LabelModelRouterSessionRequest
		var body struct {
			Level string `json:"level"`
		}
		if !readModelRouterBody(w, r, &contract, &body) {
			return
		}
		level, known := modelrouter.ParseLevel(body.Level)
		if !known {
			writeError(w, http.StatusBadRequest, "level must be XS, S, M, L or XL")
			return
		}

		tx, err := deps.Pool.Begin(ctx)
		if err != nil {
			logger.Error("httpapi: label a session for the model router: begin tx failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		routing := deps.Routing.WithTx(tx)
		current, err := routing.LockForLabel(ctx, sessionID)
		if errors.Is(err, pgx.ErrNoRows) {
			if _, err := deps.Sessions.WithTx(tx).Get(ctx, sessionID); errors.Is(err, pgx.ErrNoRows) {
				writeError(w, http.StatusNotFound, "no such session")
				return
			} else if err != nil {
				logger.Error("httpapi: label a session for the model router: read the session failed", "error", err)
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
			writeError(w, http.StatusConflict, modelRouterNotRatedMessage)
			return
		}
		if err != nil {
			logger.Error("httpapi: label a session for the model router: lock failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if !routingRated(current.RawDistribution) {
			writeError(w, http.StatusConflict, modelRouterNotRatedMessage)
			return
		}
		if stringOrEmpty(current.LabelLevel) != string(level) {
			if err := routing.Label(ctx, sqlcgen.LabelSessionRoutingParams{SessionID: sessionID, LabelLevel: string(level), LabelledBy: actor}); err != nil {
				logger.Error("httpapi: label a session for the model router: write failed", "error", err)
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
			var from any
			if current.LabelLevel != nil {
				from = *current.LabelLevel
			}
			if err := auditlog.Record(ctx, deps.AuditLog.WithTx(tx), actor, auditActionModelRouterSessionLabelled, auditResourceTypeSession, sessionID.String(), map[string]any{
				"from": from,
				"to":   string(level),
			}); err != nil {
				logger.Error("httpapi: label a session for the model router: record audit log failed", "error", err)
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
		}
		row, err := deps.Sessions.WithTx(tx).GetWithCreator(ctx, sessionID)
		if err != nil {
			logger.Error("httpapi: label a session for the model router: read back failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if err := tx.Commit(ctx); err != nil {
			logger.Error("httpapi: label a session for the model router: commit failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		logger.Info("httpapi: model router session labelled", "session_id", sessionID.String(), "level", string(level), "actor_user_id", actor.String())
		writeJSON(w, http.StatusOK, sessionRoutingDTO(row))
	}
}
