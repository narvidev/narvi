//go:build integration

// Integration tests for the models an administrator adds in Settings
// (technical plan §45.3) at the HTTP edge: /api/models/added and its
// writes, against a real Postgres instance and this package's testRig.
// They carry the exit criteria of the first part: a model without an
// input or output price, or with a negative one, cannot be activated; a
// price outside the band needs a second administrator; every write is
// admin only and one audit row in its own transaction.
package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/inbound/httpapi"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/piruntime"
)

// addedModelsDeps is the rig's wiring of the routes, as
// controlplane/serve.go wires them: this binary's generated catalogue and
// pi pin, the default retry cap.
func (r testRig) addedModelsDeps() httpapi.AddedModelsDeps {
	return httpapi.AddedModelsDeps{
		Pool:            r.pool,
		Store:           narvipg.NewAddedModelStore(r.pool),
		AuditLog:        r.auditLog,
		Probes:          narvipg.NewAddedModelProbeStore(r.pool),
		Generated:       modelcatalog.PiFloor(),
		Pin:             thisPin(),
		MaxInconclusive: platform.DefaultTimeouts().AddedModelProbeMaxInconclusive,
	}
}

// thisPin is the pi version this binary pins.
func thisPin() string {
	pin, err := piruntime.Pin()
	if err != nil {
		panic(err)
	}
	return pin.PiVersion
}

// Prices against anthropic's band on the generated catalogue (input 0.01
// to 100, output 0.05 to 500): inBandPrices are all in; outOfBandPrices
// have an input a thousand times too high.
const (
	inBandPrices    = `{"input":2.5,"output":10,"cacheRead":0.25,"cacheWrite":3}`
	outOfBandPrices = `{"input":2500,"output":10,"cacheRead":0.25,"cacheWrite":3}`
)

// createBody is a valid POST /api/models/added body for anthropic's
// modelID at prices (a JSON object, or "" to leave prices out).
func createBody(modelID, prices string) []byte {
	pricesField := ""
	if prices != "" {
		pricesField = `,"prices":` + prices
	}
	return []byte(fmt.Sprintf(`{"provider":"anthropic","modelId":%q,"name":"Claude Next","declaredEfforts":["low","medium","high"],"defaultEffort":"medium","contextWindow":200000,"probeRepoUrl":"https://github.com/acme/widgets"%s}`, modelID, pricesField))
}

// updateBody is a valid PUT body at revision with prices and name.
func updateBody(revision int, name, prices string) []byte {
	return []byte(fmt.Sprintf(`{"revision":%d,"name":%q,"declaredEfforts":["low","medium","high"],"defaultEffort":"medium","contextWindow":200000,"prices":%s,"probeRepoUrl":"https://github.com/acme/widgets"}`, revision, name, prices))
}

// addModel adds modelID at prices as token's administrator and returns it.
func addModel(t *testing.T, rig testRig, token, modelID, prices string) restdtos.AddedModel {
	t.Helper()
	var got restdtos.AddedModel
	if status := rig.doJSON(t, http.MethodPost, "/api/models/added", createBody(modelID, prices), &got, token); status != http.StatusCreated {
		t.Fatalf("add %s: status %d, want 201", modelID, status)
	}
	return got
}

// doAddedModel sends method on path with body (none when "") and token's
// cookie (none when ""), and returns the status, the model answered on a
// 2xx, and the error text otherwise.
func doAddedModel(t *testing.T, rig testRig, method, path, body, token string) (int, restdtos.AddedModel, string) {
	t.Helper()
	var reqBody io.Reader
	if body != "" {
		reqBody = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, rig.server.URL+path, reqBody)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.AddCookie(&http.Cookie{Name: platform.AuthSessionCookieName, Value: token})
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s %s: read the body: %v", method, path, err)
	}
	var model restdtos.AddedModel
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if err := json.Unmarshal(raw, &model); err != nil {
			t.Fatalf("%s %s: decode the model %s: %v", method, path, raw, err)
		}
		return resp.StatusCode, model, ""
	}
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(raw, &e)
	return resp.StatusCode, model, e.Error
}

func addedModelReason(m restdtos.AddedModel) string {
	if m.InactiveReason == nil {
		return ""
	}
	return *m.InactiveReason
}

func strOf(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// addedModelAuditRows returns the detail and actor of every audit_log row
// with action on added_model/<id>, oldest first: each write is its own
// transaction, so created_at orders them.
func addedModelAuditRows(ctx context.Context, t *testing.T, rig testRig, action, id string) ([]map[string]any, []pgtype.UUID) {
	t.Helper()
	rows, err := rig.pool.Query(ctx, `SELECT detail_json, actor_user_id FROM audit_log WHERE action = $1 AND resource_type = 'added_model' AND resource_id = $2 ORDER BY created_at, id`, action, id)
	if err != nil {
		t.Fatalf("query audit_log: %v", err)
	}
	var raws [][]byte
	var actors []pgtype.UUID
	for rows.Next() {
		var raw []byte
		var actor pgtype.UUID
		if err := rows.Scan(&raw, &actor); err != nil {
			rows.Close()
			t.Fatalf("scan audit_log: %v", err)
		}
		raws, actors = append(raws, raw), append(actors, actor)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("audit_log rows: %v", err)
	}
	details := make([]map[string]any, 0, len(raws))
	for _, raw := range raws {
		var d map[string]any
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatalf("decode detail_json %s: %v", raw, err)
		}
		details = append(details, d)
	}
	return details, actors
}

// addedModelCount is how many rows added_models holds, and how many
// added_model audit rows audit_log does.
func addedModelCount(ctx context.Context, t *testing.T, rig testRig) (models, audits int) {
	t.Helper()
	if err := rig.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM added_models), (SELECT count(*) FROM audit_log WHERE resource_type = 'added_model')`).Scan(&models, &audits); err != nil {
		t.Fatalf("count: %v", err)
	}
	return models, audits
}

// TestCreateAddedModel_RefusesMissingZeroOrNegativePrices: the first
// defence of the exit "a model without an input or output price, or with a
// negative one, cannot be activated". Each price missing, at 0 or below
// for input and output, below 0 for a cache price, or more precise than a
// micro-dollar is refused 422 naming the price, and nothing is written.
func TestCreateAddedModel_RefusesMissingZeroOrNegativePrices(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)

	for _, tc := range []struct {
		name, prices, field, problem string
	}{
		{"no prices", "", "prices", "is required"},
		{"input absent", `{"output":10,"cacheRead":0,"cacheWrite":0}`, "prices.input", "is required"},
		{"output absent", `{"input":2,"cacheRead":0,"cacheWrite":0}`, "prices.output", "is required"},
		{"cache read absent", `{"input":2,"output":10,"cacheWrite":0}`, "prices.cacheRead", "is required"},
		{"input 0", `{"input":0,"output":10,"cacheRead":0,"cacheWrite":0}`, "prices.input", "must be above 0"},
		{"input negative", `{"input":-2,"output":10,"cacheRead":0,"cacheWrite":0}`, "prices.input", "must be above 0"},
		{"output 0", `{"input":2,"output":0,"cacheRead":0,"cacheWrite":0}`, "prices.output", "must be above 0"},
		{"output negative", `{"input":2,"output":-0.000001,"cacheRead":0,"cacheWrite":0}`, "prices.output", "must be above 0"},
		{"cache read negative", `{"input":2,"output":10,"cacheRead":-0.1,"cacheWrite":0}`, "prices.cacheRead", "must be 0 or more"},
		{"cache write negative", `{"input":2,"output":10,"cacheRead":0,"cacheWrite":-1}`, "prices.cacheWrite", "must be 0 or more"},
		{"input below a micro-dollar", `{"input":0.0000001,"output":10,"cacheRead":0,"cacheWrite":0}`, "prices.input", "must have at most six decimals"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, _, msg := doAddedModel(t, rig, http.MethodPost, "/api/models/added", string(createBody("claude-next-1", tc.prices)), token)
			if status != http.StatusUnprocessableEntity || msg != tc.field+": "+tc.problem {
				t.Fatalf("status %d, error %q; want 422 %q", status, msg, tc.field+": "+tc.problem)
			}
		})
	}
	if models, audits := addedModelCount(ctx, t, rig); models != 0 || audits != 0 {
		t.Fatalf("after the refusals: %d models and %d audit rows, want none", models, audits)
	}
	// The same body with prices the band accepts is added.
	if got := addModel(t, rig, token, "claude-next-1", `{"input":0.000001,"output":10,"cacheRead":0,"cacheWrite":0}`); got.Prices.Input != 0.000001 {
		t.Fatalf("input read back %v, want 0.000001 exactly", got.Prices.Input)
	}
}

// TestCreateAddedModel_GeneratedIdConflicts: the generated catalogue is
// the floor. An id it lists is refused 409 under its provider, whatever its
// capitals, naming the id it lists, and a
// second add of one provider's id is refused 409; nothing is written for
// either.
func TestCreateAddedModel_GeneratedIdConflicts(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)

	var listed string
	for _, p := range modelcatalog.PiCatalog().Providers {
		if p.ID == "anthropic" && len(p.Models) > 0 {
			listed = p.Models[0].ID
		}
	}
	if listed == "" {
		t.Fatal("the generated catalogue lists no anthropic model")
	}
	for id, names := range map[string]string{listed: "generated catalogue", strings.ToUpper(listed): "generated catalogue already lists this model: it serves as generated, and is never added (as " + listed + ":"} {
		status, _, msg := doAddedModel(t, rig, http.MethodPost, "/api/models/added", string(createBody(id, inBandPrices)), token)
		if status != http.StatusConflict || !strings.Contains(msg, names) {
			t.Fatalf("adding %s, the generated %s: status %d, error %q; want 409 holding %q", id, listed, status, msg, names)
		}
	}
	if models, audits := addedModelCount(ctx, t, rig); models != 0 || audits != 0 {
		t.Fatalf("after the refusal: %d models, %d audit rows; want none", models, audits)
	}

	addModel(t, rig, token, "claude-next-1", inBandPrices)
	status, _, msg := doAddedModel(t, rig, http.MethodPost, "/api/models/added", string(createBody("claude-next-1", outOfBandPrices)), token)
	if status != http.StatusConflict || !strings.Contains(msg, "already added") {
		t.Fatalf("adding it twice: status %d, error %q; want 409 already added", status, msg)
	}
	if models, audits := addedModelCount(ctx, t, rig); models != 1 || audits != 1 {
		t.Fatalf("after the second add: %d models, %d audit rows; want the first alone", models, audits)
	}
}

// TestConfirmPrices_SameAdministratorRefused: the administrator who set
// prices outside the band cannot confirm them (403), and the model keeps
// awaiting confirmation; the band and the figure are answered.
func TestConfirmPrices_SameAdministratorRefused(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	admin, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)

	m := addModel(t, rig, token, "claude-next-1", outOfBandPrices)
	if m.Status != "inactive" || addedModelReason(m) != "awaiting_confirmation" || m.PricesSetByUserId != admin.ID.String() {
		t.Fatalf("added out of band: %+v, want inactive awaiting_confirmation, set by the admin", m)
	}
	if len(m.PricesOutsideBand) != 1 || m.PricesOutsideBand[0].Kind != "input" || m.PricesOutsideBand[0].Price != 2500 ||
		m.PricesOutsideBand[0].BandMin == nil || *m.PricesOutsideBand[0].BandMin != 0.01 || m.PricesOutsideBand[0].BandMax == nil || *m.PricesOutsideBand[0].BandMax != 100 {
		t.Fatalf("prices outside the band = %+v, want input 2500 outside 0.01 to 100", m.PricesOutsideBand)
	}
	status, after, msg := doAddedModel(t, rig, http.MethodPost, "/api/models/added/"+m.Id+"/confirm-prices", `{"revision":1}`, token)
	if status != http.StatusForbidden || !strings.Contains(msg, "another administrator") {
		t.Fatalf("self-confirmation: status %d %+v, error %q; want 403", status, after, msg)
	}
	var list restdtos.AddedModelList
	if status := rig.doJSON(t, http.MethodGet, "/api/models/added", nil, &list, token); status != http.StatusOK || len(list.Models) != 1 ||
		addedModelReason(list.Models[0]) != "awaiting_confirmation" || list.Models[0].PriceConfirmedByUserId != nil {
		t.Fatalf("after the refusal: %d %+v, want it still awaiting confirmation", status, list)
	}
	if details, _ := addedModelAuditRows(ctx, t, rig, "added_model.confirm_prices", m.Id); len(details) != 0 {
		t.Fatalf("confirm_prices rows = %v, want none", details)
	}
}

// TestConfirmPrices_SecondAdministratorConfirms: a second administrator
// confirms the revision's prices: the model leaves awaiting confirmation
// (probe pending), the confirmation names them, a third one is told it is
// already confirmed, and prices all in band have nothing to confirm.
func TestConfirmPrices_SecondAdministratorConfirms(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	second, secondToken := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	_, thirdToken := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)

	m := addModel(t, rig, token, "claude-next-1", outOfBandPrices)
	status, got, msg := doAddedModel(t, rig, http.MethodPost, "/api/models/added/"+m.Id+"/confirm-prices", `{"revision":1}`, secondToken)
	if status != http.StatusOK || strOf(got.PriceConfirmedByUserId) != second.ID.String() || addedModelReason(got) != "probe_pending" || got.Status != "inactive" || got.Revision != 1 {
		t.Fatalf("second administrator's confirmation: %d %+v %q, want 200, confirmed by them, probe pending, revision 1", status, got, msg)
	}
	if len(got.PricesOutsideBand) != 1 {
		t.Fatalf("prices outside the band after the confirmation = %+v, want still listed: the confirmation does not move the band", got.PricesOutsideBand)
	}
	if status, _, msg := doAddedModel(t, rig, http.MethodPost, "/api/models/added/"+m.Id+"/confirm-prices", `{"revision":1}`, thirdToken); status != http.StatusConflict || !strings.Contains(msg, "already confirmed") {
		t.Fatalf("a third confirmation: %d %q, want 409 already confirmed", status, msg)
	}
	in := addModel(t, rig, token, "claude-next-2", inBandPrices)
	if in.Status != "inactive" || addedModelReason(in) != "probe_pending" || len(in.PricesOutsideBand) != 0 {
		t.Fatalf("in band: %+v, want probe pending with no price outside", in)
	}
	if status, _, msg := doAddedModel(t, rig, http.MethodPost, "/api/models/added/"+in.Id+"/confirm-prices", `{"revision":1}`, secondToken); status != http.StatusUnprocessableEntity || !strings.Contains(msg, "nothing to confirm") {
		t.Fatalf("confirming in-band prices: %d %q, want 422", status, msg)
	}
}

// TestConfirmPrices_StaleRevisionConflicts: a confirmation names the
// revision whose figures it read. Once the row moved past it, the
// confirmation is refused 409 and changes nothing; the current revision
// can be confirmed.
func TestConfirmPrices_StaleRevisionConflicts(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	_, secondToken := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)

	m := addModel(t, rig, token, "claude-next-1", outOfBandPrices)
	if status, edited, msg := doAddedModel(t, rig, http.MethodPut, "/api/models/added/"+m.Id, string(updateBody(1, "Claude Next", `{"input":5000,"output":10,"cacheRead":0.25,"cacheWrite":3}`)), token); status != http.StatusOK || edited.Revision != 2 {
		t.Fatalf("edit: %d %+v %q, want revision 2", status, edited, msg)
	}
	status, got, msg := doAddedModel(t, rig, http.MethodPost, "/api/models/added/"+m.Id+"/confirm-prices", `{"revision":1}`, secondToken)
	if status != http.StatusConflict || !strings.Contains(msg, "changed since you read it") {
		t.Fatalf("confirming revision 1 at revision 2: %d %+v %q, want 409", status, got, msg)
	}
	if status, _, msg := doAddedModel(t, rig, http.MethodPost, "/api/models/added/"+m.Id+"/confirm-prices", `{}`, secondToken); status != http.StatusUnprocessableEntity || msg != "revision: is required" {
		t.Fatalf("confirming with no revision: %d %q, want 422", status, msg)
	}
	if status, got, _ = doAddedModel(t, rig, http.MethodPost, "/api/models/added/"+m.Id+"/confirm-prices", `{"revision":2}`, secondToken); status != http.StatusOK || addedModelReason(got) != "probe_pending" {
		t.Fatalf("confirming revision 2: %d %+v, want 200 probe pending", status, got)
	}
	if details, _ := addedModelAuditRows(ctx, t, rig, "added_model.confirm_prices", m.Id); len(details) != 1 || details[0]["revision"] != float64(2) {
		t.Fatalf("confirm_prices rows = %v, want one, for revision 2", details)
	}
}

// TestUpdateAddedModel_PriceEditVoidsConfirmation: a confirmation is of
// figures. An edit that leaves the prices as they are carries it to the
// new revision; a price edit voids it and makes its author the prices'
// setter, so the model awaits a confirmation again, which the other
// administrator can then give.
func TestUpdateAddedModel_PriceEditVoidsConfirmation(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	first, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	second, secondToken := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	path := ""

	m := addModel(t, rig, token, "claude-next-1", outOfBandPrices)
	path = "/api/models/added/" + m.Id
	if status, _, _ := doAddedModel(t, rig, http.MethodPost, path+"/confirm-prices", `{"revision":1}`, secondToken); status != http.StatusOK {
		t.Fatalf("confirm: %d", status)
	}
	status, renamed, msg := doAddedModel(t, rig, http.MethodPut, path, string(updateBody(1, "Claude Next (renamed)", outOfBandPrices)), secondToken)
	if status != http.StatusOK || renamed.Revision != 2 || strOf(renamed.Name) != "Claude Next (renamed)" || strOf(renamed.PriceConfirmedByUserId) != second.ID.String() ||
		renamed.PricesSetByUserId != first.ID.String() || addedModelReason(renamed) != "probe_pending" {
		t.Fatalf("an edit leaving the prices: %d %+v %q; want revision 2, the confirmation carried, the setter kept", status, renamed, msg)
	}
	status, repriced, msg := doAddedModel(t, rig, http.MethodPut, path, string(updateBody(2, "Claude Next (renamed)", `{"input":2500,"output":12,"cacheRead":0.25,"cacheWrite":3}`)), secondToken)
	if status != http.StatusOK || repriced.Revision != 3 || repriced.PriceConfirmedByUserId != nil || repriced.PricesSetByUserId != second.ID.String() || addedModelReason(repriced) != "awaiting_confirmation" {
		t.Fatalf("a price edit: %d %+v %q; want revision 3, no confirmation, set by its author, awaiting confirmation", status, repriced, msg)
	}
	details, _ := addedModelAuditRows(ctx, t, rig, "added_model.update", m.Id)
	if len(details) != 2 || details[0]["confirmation_voided"] != false || details[1]["confirmation_voided"] != true || details[1]["prices_changed"] != true {
		t.Fatalf("update rows = %v, want the first carrying the confirmation and the second voiding it", details)
	}
	if status, _, _ := doAddedModel(t, rig, http.MethodPost, path+"/confirm-prices", `{"revision":3}`, secondToken); status != http.StatusForbidden {
		t.Fatalf("the new setter confirming: %d, want 403", status)
	}
	if status, got, _ := doAddedModel(t, rig, http.MethodPost, path+"/confirm-prices", `{"revision":3}`, token); status != http.StatusOK || strOf(got.PriceConfirmedByUserId) != first.ID.String() {
		t.Fatalf("the first administrator confirming the new figures: %d %+v, want 200", status, got)
	}
}

// TestAddedModelRoutes_AdminOnly: every write is admin only -- a
// maintainer, a member and a viewer each get 403 and change nothing --
// while every role reads the list; no cookie is 401.
func TestAddedModelRoutes_AdminOnly(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, adminToken := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	m := addModel(t, rig, adminToken, "claude-next-1", outOfBandPrices)
	base := "/api/models/added/" + m.Id

	writes := []struct{ method, path, body string }{
		{http.MethodPost, "/api/models/added", string(createBody("claude-next-2", inBandPrices))},
		{http.MethodPut, base, string(updateBody(1, "x", inBandPrices))},
		{http.MethodPost, base + "/confirm-prices", `{"revision":1}`},
		{http.MethodPost, base + "/default", `{"revision":1,"defaultEffort":"high"}`},
		{http.MethodPost, base + "/probe", ""},
		{http.MethodPost, base + "/retire", ""},
		{http.MethodPost, base + "/restore", ""},
	}
	for _, role := range []sqlcgen.UserRole{sqlcgen.UserRoleMaintainer, sqlcgen.UserRoleMember, sqlcgen.UserRoleViewer} {
		_, token := createUserWithRole(ctx, t, rig, role)
		for _, wr := range writes {
			if status, _, _ := doAddedModel(t, rig, wr.method, wr.path, wr.body, token); status != http.StatusForbidden {
				t.Errorf("%s %s %s: status %d, want 403", role, wr.method, wr.path, status)
			}
		}
		var list restdtos.AddedModelList
		if status := rig.doJSON(t, http.MethodGet, "/api/models/added", nil, &list, token); status != http.StatusOK || len(list.Models) != 1 {
			t.Errorf("%s reads the list: %d %+v, want 200 with the model", role, status, list)
		}
	}
	for _, wr := range append(writes, struct{ method, path, body string }{http.MethodGet, "/api/models/added", ""}) {
		if status, _, _ := doAddedModel(t, rig, wr.method, wr.path, wr.body, ""); status != http.StatusUnauthorized {
			t.Errorf("no cookie %s %s: status %d, want 401", wr.method, wr.path, status)
		}
	}
	if models, audits := addedModelCount(ctx, t, rig); models != 1 || audits != 1 {
		t.Fatalf("after the refused writes: %d models, %d audit rows; want the admin's add alone", models, audits)
	}
	var list restdtos.AddedModelList
	if rig.doJSON(t, http.MethodGet, "/api/models/added", nil, &list, adminToken); list.Models[0].Revision != 1 || list.Models[0].RetiredAt != nil {
		t.Fatalf("the model after the refused writes: %+v, want it as added", list.Models[0])
	}
}

// TestAddedModelWrites_EachIsOneAuditRow: each of the seven writes is
// exactly one audit_log row naming its action, its administrator, the
// model and its revision; an audit insert that fails fails the write and
// leaves the model as it was; a write that fails at commit leaves no audit
// row.
func TestAddedModelWrites_EachIsOneAuditRow(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	first, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	second, secondToken := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)

	m := addModel(t, rig, token, "claude-next-1", outOfBandPrices)
	base := "/api/models/added/" + m.Id
	steps := []struct {
		action, method, path, body string
		token                      string
		actor                      pgtype.UUID
		status, revision           int
		detail                     map[string]any
	}{
		{"added_model.confirm_prices", http.MethodPost, base + "/confirm-prices", `{"revision":1}`, secondToken, second.ID, http.StatusOK, 1,
			map[string]any{"prices_set_by": first.ID.String(), "inactive_reason": "probe_pending", "probe_queued": true}},
		{"added_model.update", http.MethodPut, base, string(updateBody(1, "Claude Next 2", outOfBandPrices)), token, first.ID, http.StatusOK, 2,
			map[string]any{"previous_revision": float64(1), "name": "Claude Next 2", "prices_changed": false, "probe_queued": true}},
		{"added_model.set_default", http.MethodPost, base + "/default", `{"revision":2,"defaultEffort":"high"}`, token, first.ID, http.StatusOK, 3,
			map[string]any{"default_effort": "high", "previous_default_effort": "medium"}},
		{"added_model.probe", http.MethodPost, base + "/probe", "", token, first.ID, http.StatusAccepted, 3,
			// The default's edit queued this revision's probe at this pin:
			// "Probe again" queues none beside it.
			map[string]any{"probe_queued": false}},
		{"added_model.retire", http.MethodPost, base + "/retire", "", token, first.ID, http.StatusOK, 3,
			map[string]any{"inactive_reason": "retired"}},
		{"added_model.restore", http.MethodPost, base + "/restore", "", token, first.ID, http.StatusOK, 4,
			map[string]any{"previous_revision": float64(3), "inactive_reason": "probe_pending"}},
	}

	details, actors := addedModelAuditRows(ctx, t, rig, "added_model.create", m.Id)
	if len(details) != 1 || actors[0] != first.ID || details[0]["model_id"] != "claude-next-1" || details[0]["provider"] != "anthropic" ||
		details[0]["revision"] != float64(1) || details[0]["inactive_reason"] != "awaiting_confirmation" {
		t.Fatalf("create rows = %v by %v, want one by the first administrator naming the model at revision 1", details, actors)
	}
	if prices, _ := details[0]["prices"].(map[string]any); prices["input"] != "2500" || prices["cache_read"] != "0.25" {
		t.Fatalf("create row prices = %v, want the exact decimals", details[0]["prices"])
	}

	for _, st := range steps {
		// An audit insert that fails fails the write and changes nothing.
		t.Run(st.action+"/audit fails", func(t *testing.T) {
			failAuditInserts(ctx, t, rig, st.action)
			var before restdtos.AddedModelList
			rig.doJSON(t, http.MethodGet, "/api/models/added", nil, &before, token)
			if status, _, _ := doAddedModel(t, rig, st.method, st.path, st.body, st.token); status != http.StatusInternalServerError {
				t.Fatalf("with a failing audit: status %d, want 500", status)
			}
			var after restdtos.AddedModelList
			rig.doJSON(t, http.MethodGet, "/api/models/added", nil, &after, token)
			if b, a := before.Models[0], after.Models[0]; a.Revision != b.Revision || !a.UpdatedAt.Equal(b.UpdatedAt) || (a.RetiredAt == nil) != (b.RetiredAt == nil) {
				t.Fatalf("the model changed although its audit row was never written: %+v then %+v", b, a)
			}
		})
		t.Run(st.action, func(t *testing.T) {
			status, got, msg := doAddedModel(t, rig, st.method, st.path, st.body, st.token)
			if status != st.status || got.Revision != st.revision {
				t.Fatalf("status %d revision %d (%q), want %d at revision %d", status, got.Revision, msg, st.status, st.revision)
			}
			details, actors := addedModelAuditRows(ctx, t, rig, st.action, m.Id)
			if len(details) != 1 || actors[0] != st.actor || details[0]["revision"] != float64(st.revision) || details[0]["model_id"] != "claude-next-1" {
				t.Fatalf("%s rows = %v by %v, want one by %v at revision %d", st.action, details, actors, st.actor, st.revision)
			}
			for k, v := range st.detail {
				if details[0][k] != v {
					t.Errorf("%s detail %s = %v, want %v", st.action, k, details[0][k], v)
				}
			}
		})
	}

	// The converse: a write whose commit fails leaves no audit row.
	t.Run("commit fails", func(t *testing.T) {
		for _, stmt := range []string{
			`CREATE OR REPLACE FUNCTION added_models_test_fail_commit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected commit failure'; END $$`,
			`CREATE CONSTRAINT TRIGGER added_models_test_fail_commit AFTER INSERT OR UPDATE ON added_models DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION added_models_test_fail_commit()`,
		} {
			if _, err := rig.pool.Exec(ctx, stmt); err != nil {
				t.Fatalf("inject the commit failure: %v", err)
			}
		}
		t.Cleanup(func() {
			_, _ = rig.pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS added_models_test_fail_commit ON added_models`)
			_, _ = rig.pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS added_models_test_fail_commit()`)
		})
		if status, _, _ := doAddedModel(t, rig, http.MethodPost, "/api/models/added", string(createBody("claude-next-2", inBandPrices)), token); status != http.StatusInternalServerError {
			t.Fatalf("an add whose commit fails: status %d, want 500", status)
		}
		if status, _, _ := doAddedModel(t, rig, http.MethodPost, base+"/retire", "", token); status != http.StatusInternalServerError {
			t.Fatalf("a retire whose commit fails: status %d, want 500", status)
		}
		if models, _ := addedModelCount(ctx, t, rig); models != 1 {
			t.Fatalf("%d models after the failed add, want the first alone", models)
		}
		if details, _ := addedModelAuditRows(ctx, t, rig, "added_model.retire", m.Id); len(details) != 1 {
			t.Fatalf("retire rows = %v after a failed commit, want the first alone", details)
		}
		var n int
		if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'added_model.create'`).Scan(&n); err != nil || n != 1 {
			t.Fatalf("create rows after a failed commit = %d (%v), want the first alone", n, err)
		}
	})
}

// TestAddedModels_Lifecycle walks one model through every write and its
// refusals: added in band it is probe pending at revision 1 and listed;
// its default moves to a declared effort only, as a new revision; "Probe
// again" is accepted with nothing queued and changes nothing; retired, it
// refuses every write but restore; restored, it is a new revision. A
// model awaiting confirmation is never probed. Malformed ids and bodies,
// unknown ids and fields the contract does not name are refused.
func TestAddedModels_Lifecycle(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	admin, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)

	m := addModel(t, rig, token, "claude-next-1", inBandPrices)
	if m.Revision != 1 || m.Runtime != "pi" || m.Provider != "anthropic" || m.ModelId != "claude-next-1" || strOf(m.Name) != "Claude Next" ||
		len(m.DeclaredEfforts) != 3 || m.DefaultEffort != "medium" || m.ContextWindow != 200000 || m.ProbeRepoUrl != "https://github.com/acme/widgets" ||
		m.Prices != (restdtos.AddedModelPrices{Input: 2.5, Output: 10, CacheRead: 0.25, CacheWrite: 3}) || m.Status != "inactive" || addedModelReason(m) != "probe_pending" ||
		m.CreatedByUserId != admin.ID.String() || m.PricesSetByUserId != admin.ID.String() || m.PriceConfirmedByUserId != nil || m.RetiredAt != nil {
		t.Fatalf("added: %+v", m)
	}
	path := "/api/models/added/" + m.Id

	other := addModel(t, rig, token, "a-model", outOfBandPrices)
	var list restdtos.AddedModelList
	if status := rig.doJSON(t, http.MethodGet, "/api/models/added", nil, &list, token); status != http.StatusOK || len(list.Models) != 2 ||
		list.Models[0].ModelId != "a-model" || list.Models[1].ModelId != "claude-next-1" {
		t.Fatalf("list: %d %+v, want both by model id", status, list)
	}
	if status, _, msg := doAddedModel(t, rig, http.MethodPost, "/api/models/added/"+other.Id+"/probe", "", token); status != http.StatusConflict || !strings.Contains(msg, "confirm these prices") {
		t.Fatalf("probing a model awaiting confirmation: %d %q, want 409", status, msg)
	}

	for _, tc := range []struct {
		name, method, path, body string
		status                   int
		contains                 string
	}{
		{"a default not declared", http.MethodPost, path + "/default", `{"revision":1,"defaultEffort":"max"}`, http.StatusUnprocessableEntity, "defaultEffort: "},
		{"a default with no revision", http.MethodPost, path + "/default", `{"defaultEffort":"high"}`, http.StatusUnprocessableEntity, "revision: is required"},
		{"a default at a stale revision", http.MethodPost, path + "/default", `{"revision":7,"defaultEffort":"high"}`, http.StatusConflict, "changed since you read it"},
		{"an edit with efforts out of order", http.MethodPut, path, `{"revision":1,"declaredEfforts":["high","low"],"defaultEffort":"low","contextWindow":200000,"prices":` + inBandPrices + `,"probeRepoUrl":"https://github.com/acme/widgets"}`, http.StatusUnprocessableEntity, "declaredEfforts: "},
		{"an edit with no probe repository", http.MethodPut, path, `{"revision":1,"declaredEfforts":["low"],"defaultEffort":"low","contextWindow":200000,"prices":` + inBandPrices + `}`, http.StatusUnprocessableEntity, "probeRepoUrl: is required"},
		{"a field the contract does not name", http.MethodPost, "/api/models/added", `{"provider":"anthropic","modelId":"x","baseUrl":"https://example.com"}`, http.StatusBadRequest, "unknown field"},
		{"a malformed body", http.MethodPost, "/api/models/added", `{"provider":`, http.StatusBadRequest, "malformed"},
		{"a malformed id", http.MethodPost, "/api/models/added/not-a-uuid/retire", "", http.StatusBadRequest, "malformed"},
		{"an unknown id", http.MethodPost, "/api/models/added/00000000-0000-0000-0000-000000000001/retire", "", http.StatusNotFound, "no such"},
		{"an unknown provider", http.MethodPost, "/api/models/added", strings.Replace(string(createBody("x", inBandPrices)), `"anthropic"`, `"nvidia"`, 1), http.StatusUnprocessableEntity, "provider: must be one of "},
		{"a provider served through two APIs", http.MethodPost, "/api/models/added", strings.Replace(string(createBody("x", inBandPrices)), `"anthropic"`, `"openrouter"`, 1), http.StatusUnprocessableEntity, "provider: no model can be added to openrouter"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if status, _, msg := doAddedModel(t, rig, tc.method, tc.path, tc.body, token); status != tc.status || !strings.Contains(msg, tc.contains) {
				t.Fatalf("status %d, error %q; want %d containing %q", status, msg, tc.status, tc.contains)
			}
		})
	}

	status, got, _ := doAddedModel(t, rig, http.MethodPost, path+"/default", `{"revision":1,"defaultEffort":"high"}`, token)
	if status != http.StatusOK || got.Revision != 2 || got.DefaultEffort != "high" || addedModelReason(got) != "probe_pending" {
		t.Fatalf("set the default: %d %+v, want revision 2 at high", status, got)
	}
	status, got, _ = doAddedModel(t, rig, http.MethodPost, path+"/probe", "", token)
	if status != http.StatusAccepted || got.Revision != 2 || addedModelReason(got) != "probe_pending" {
		t.Fatalf("probe again: %d %+v, want 202, nothing changed", status, got)
	}
	status, got, _ = doAddedModel(t, rig, http.MethodPost, path+"/retire", "", token)
	if status != http.StatusOK || got.RetiredAt == nil || addedModelReason(got) != "retired" || got.Revision != 2 {
		t.Fatalf("retire: %d %+v, want retired at revision 2", status, got)
	}
	for _, wr := range []struct{ method, path, body string }{
		{http.MethodPost, path + "/retire", ""},
		{http.MethodPut, path, string(updateBody(2, "x", inBandPrices))},
		{http.MethodPost, path + "/default", `{"revision":2,"defaultEffort":"low"}`},
		{http.MethodPost, path + "/probe", ""},
		{http.MethodPost, path + "/confirm-prices", `{"revision":2}`},
	} {
		if status, _, _ := doAddedModel(t, rig, wr.method, wr.path, wr.body, token); status != http.StatusConflict {
			t.Errorf("%s %s on a retired model: %d, want 409", wr.method, wr.path, status)
		}
	}
	status, got, _ = doAddedModel(t, rig, http.MethodPost, path+"/restore", "", token)
	if status != http.StatusOK || got.RetiredAt != nil || got.Revision != 3 || addedModelReason(got) != "probe_pending" {
		t.Fatalf("restore: %d %+v, want revision 3, probe pending", status, got)
	}
	if status, _, _ := doAddedModel(t, rig, http.MethodPost, path+"/restore", "", token); status != http.StatusConflict {
		t.Fatalf("restoring a model that is not retired: %d, want 409", status)
	}
}

// sendAddedModel is doAddedModel for a goroutine other than the test's: it
// returns the status, or the error, and never fails the test itself.
func sendAddedModel(rig testRig, method, path, body, token string) (int, error) {
	req, err := http.NewRequest(method, rig.server.URL+path, strings.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: platform.AuthSessionCookieName, Value: token})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}

// TestAddedModelWrites_ConcurrentWritesAtOneRevision: two writes naming the
// same revision race for one row. The row lock each write takes before it
// reads the row serialises them: the first commits, and the second reads
// the revision the first left and is refused 409 -- never two successes
// with one write lost and both audited. A third transaction holds the
// row's lock until both requests wait on a lock over the table
// (pg_stat_activity), so the race is forced every time, with no sleep.
func TestAddedModelWrites_ConcurrentWritesAtOneRevision(t *testing.T) {
	for _, tc := range []struct {
		name   string
		prices string // the model's prices when added
		action string
		method string
		path   string // after /api/models/added/<id>
		bodies [2]string
	}{
		{
			name: "two edits", prices: inBandPrices, action: "added_model.update", method: http.MethodPut,
			bodies: [2]string{
				string(updateBody(1, "Claude Next", `{"input":3,"output":10,"cacheRead":0.25,"cacheWrite":3}`)),
				string(updateBody(1, "Claude Next", `{"input":4,"output":10,"cacheRead":0.25,"cacheWrite":3}`)),
			},
		},
		{
			name: "two confirmations", prices: outOfBandPrices, action: "added_model.confirm_prices", method: http.MethodPost, path: "/confirm-prices",
			bodies: [2]string{`{"revision":1}`, `{"revision":1}`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			ctx := context.Background()
			_, ownerToken := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
			var admins [2]sqlcgen.User
			var tokens [2]string
			for i := range admins {
				admins[i], tokens[i] = createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
			}
			m := addModel(t, rig, ownerToken, "claude-next-1", tc.prices)

			_, connStr := httpapi.IntegrationTestPoolAndConnStr(t)
			cfg, err := pgxpool.ParseConfig(connStr)
			if err != nil {
				t.Fatalf("parse pool config: %v", err)
			}
			cfg.MaxConns = 2
			side, err := pgxpool.NewWithConfig(ctx, cfg)
			if err != nil {
				t.Fatalf("open the side pool: %v", err)
			}
			t.Cleanup(side.Close)

			lock, err := side.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the lock holder: %v", err)
			}
			defer func() { _ = lock.Rollback(context.Background()) }()
			var blocker int32
			if err := lock.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&blocker); err != nil {
				t.Fatalf("read the lock holder's pid: %v", err)
			}
			if _, err := lock.Exec(ctx, `SELECT 1 FROM added_models WHERE id = $1 FOR UPDATE`, m.Id); err != nil {
				t.Fatalf("hold the row's lock: %v", err)
			}

			var statuses [2]int
			var g errgroup.Group
			for i := range statuses {
				g.Go(func() error {
					status, err := sendAddedModel(rig, tc.method, "/api/models/added/"+m.Id+tc.path, tc.bodies[i], tokens[i])
					statuses[i] = status
					return err
				})
			}

			waitCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			for waiting := 0; waiting < 2; {
				// The first write waits on the holder's transaction, the
				// second on the row's tuple lock the first one took, so
				// pg_blocking_pids names the holder for the first alone:
				// count every backend waiting on a lock over this table.
				if err := side.QueryRow(waitCtx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND pid <> $1 AND wait_event_type = 'Lock' AND query ILIKE '%added_models%'`, blocker).Scan(&waiting); err != nil {
					_ = lock.Rollback(ctx)
					_ = g.Wait()
					t.Fatalf("wait for both writes to queue behind the lock: %v (statuses %v)", err, statuses)
				}
			}
			if err := lock.Rollback(ctx); err != nil {
				t.Fatalf("release the lock: %v", err)
			}
			if err := g.Wait(); err != nil {
				t.Fatalf("send the writes: %v", err)
			}

			winner := slices.Index(statuses[:], http.StatusOK)
			if winner < 0 || statuses[1-winner] != http.StatusConflict {
				t.Fatalf("statuses %v, want one 200 and one 409", statuses)
			}
			var list restdtos.AddedModelList
			rig.doJSON(t, http.MethodGet, "/api/models/added", nil, &list, ownerToken)
			got := list.Models[0]
			switch tc.action {
			case "added_model.update":
				if want := []float64{3, 4}[winner]; got.Revision != 2 || got.Prices.Input != want || got.PricesSetByUserId != admins[winner].ID.String() {
					t.Fatalf("after the race: %+v, want revision 2 with the winner's input %v, set by the winner", got, want)
				}
			default:
				if got.Revision != 1 || strOf(got.PriceConfirmedByUserId) != admins[winner].ID.String() {
					t.Fatalf("after the race: %+v, want revision 1 confirmed by the winner", got)
				}
			}
			details, actors := addedModelAuditRows(ctx, t, rig, tc.action, m.Id)
			if len(details) != 1 || actors[0] != admins[winner].ID {
				t.Fatalf("%s rows = %v by %v, want the winner's alone", tc.action, details, actors)
			}
		})
	}
}
