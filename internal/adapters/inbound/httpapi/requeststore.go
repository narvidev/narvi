package httpapi

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"

	"github.com/go-chi/chi/v5"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/app/requeststore"
	"github.com/narvidev/narvi/internal/domain/authz"
	"github.com/narvidev/narvi/internal/platform"
)

// PutRequestStore backs PUT /api/repos/{owner}/{repo}/request-store
// (technical plan §52.4): turns the repository's request store on or off.
// Gated by authz.ActionConfigureRequestStore (admin and maintainer); 404
// for a repository Narvi does not know, as every repository-settings
// route; 400 for a malformed body; 409 when turning it on while
// NARVI_TRACE_KEY is unset. The write, its request_store.set audit row and,
// when it turns the store off, the deletion of the repository's stored
// requests commit together (requeststore.Service.SetEnabled). Answers the
// repository's settings as every settings route does.
func PutRequestStore(store *requeststore.Service, repoSettings *postgres.RepoSettingsStore, prSessions *postgres.GitHubPRSessionStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		logger := platform.Logger(ctx)

		if !authorize(w, r, authz.ActionConfigureRequestStore, authz.Resource{}) {
			return
		}
		actorUserID, ok := authenticatedUserID(w, r)
		if !ok {
			return
		}
		repoFullName, ok := resolveKnownRepo(w, r, prSessions)
		if !ok {
			return
		}

		r.Body = platform.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
		var req restdtos.UpdateRequestStoreRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "malformed request body")
			return
		}

		change, err := store.SetEnabled(ctx, actorUserID, repoFullName, req.Enabled)
		switch {
		case errors.Is(err, requeststore.ErrNoTraceKey):
			writeError(w, http.StatusConflict, "the request store needs NARVI_TRACE_KEY, which is unset")
			return
		case err != nil:
			logger.Error("httpapi: set the request store failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		logger.Info("httpapi: request store set", "repo", repoFullName, "enabled", change.Enabled,
			"previous", change.Previous, "segments_deleted", change.SegmentsDeleted, "steps_deleted", change.StepsDeleted)

		settings, err := repoSettings.Get(ctx, repoFullName)
		if err != nil {
			logger.Error("httpapi: read back repo settings failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		writeJSON(w, http.StatusOK, repoSettingsFromRow(repoFullName, settings))
	}
}

// stepIDParamPattern is a step id's shape, as the manifest holds it.
var stepIDParamPattern = regexp.MustCompile(`^[A-Za-z0-9._:/@+-]{1,256}$`)

// GetStepRequest backs GET /api/sessions/{sessionID}/steps/{stepID}/request
// (technical plan §52.4): one model step's exact provider request,
// reconstituted byte for byte and checked against every digest, or the
// state that says why it is not here. Its gate is GetSession's own,
// readableSession over the session alone: whoever may read the session may
// read its steps' requests; not audited, as no session read is. A
// malformed step id is 400; a step the session has no record of is 404.
func GetStepRequest(sessions *postgres.SessionStore, store *requeststore.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		session, ctx, ok := readableSession(w, r, sessions)
		if !ok {
			return
		}
		stepID, err := url.PathUnescape(chi.URLParam(r, "stepID"))
		if err != nil || !stepIDParamPattern.MatchString(stepID) {
			writeError(w, http.StatusBadRequest, "malformed step id")
			return
		}
		read, err := store.Read(ctx, session.ID, stepID)
		switch {
		case errors.Is(err, requeststore.ErrStepNotFound):
			writeError(w, http.StatusNotFound, "step not found")
			return
		case err != nil:
			platform.Logger(ctx).Error("httpapi: read a step's request failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if read.State == requeststore.ReadUnreadable && read.Reason == requeststore.ReasonCorrupt {
			platform.Logger(ctx).Error("httpapi: a stored request did not open or match its digests", "step_id", stepID)
		}
		writeJSON(w, http.StatusOK, stepRequestToDTO(stepID, read))
	}
}

func stepRequestToDTO(stepID string, read requeststore.Read) restdtos.StepRequestResponse {
	resp := restdtos.StepRequestResponse{
		StepId:    stepID,
		TurnId:    read.TurnID.String(),
		State:     string(read.State),
		Spans:     []restdtos.StepRequestSpan{},
		ExpiresAt: read.ExpiresAt,
	}
	if read.Reason != "" {
		reason := read.Reason
		resp.Reason = &reason
	}
	if read.State != requeststore.ReadStored {
		return resp
	}
	body := base64.StdEncoding.EncodeToString(read.Body)
	size := len(read.Body)
	sha := read.SHA256
	resp.Body, resp.Bytes, resp.Sha256 = &body, &size, &sha
	for _, s := range read.Spans {
		span := restdtos.StepRequestSpan{Kind: s.Kind, Start: int(s.Start), End: int(s.End)}
		if s.Ref != "" {
			ref := s.Ref
			span.Ref = &ref
		}
		resp.Spans = append(resp.Spans, span)
	}
	return resp
}
