//go:build integration

package modelrelay_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	migratepg "github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"golang.org/x/sync/errgroup"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/app/modelrelay"
	"github.com/narvidev/narvi/internal/domain/addedmodel"
	domain "github.com/narvidev/narvi/internal/domain/modelrelay"
	"github.com/narvidev/narvi/internal/domain/reviewengine"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/migrations"
)

// pool is this binary's one migrated database. Every test works on a turn of
// its own, so none resets it.
var pool *pgxpool.Pool

func TestMain(m *testing.M) {
	ctx := context.Background()
	container, err := startPostgres(ctx)
	if err != nil {
		log.Fatalf("modelrelay: %v", err)
	}
	code := m.Run()
	pool.Close()
	if err := testcontainers.TerminateContainer(container); err != nil {
		log.Printf("modelrelay: terminate container: %v", err)
	}
	os.Exit(code)
}

func startPostgres(ctx context.Context) (*tcpostgres.PostgresContainer, error) {
	startCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	container, err := tcpostgres.Run(startCtx, "postgres:17-alpine",
		tcpostgres.WithDatabase("narvi_test"),
		tcpostgres.WithUsername("narvi"),
		tcpostgres.WithPassword("narvi"),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		return nil, fmt.Errorf("start postgres container: %w", err)
	}
	connStr, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		return nil, fmt.Errorf("connection string: %w", err)
	}
	db, err := sql.Open("pgx", connStr)
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}
	defer func() { _ = db.Close() }()
	driver, err := migratepg.WithInstance(db, &migratepg.Config{})
	if err != nil {
		return nil, fmt.Errorf("migrate driver: %w", err)
	}
	src, err := iofs.New(migrations.FS, ".")
	if err != nil {
		return nil, fmt.Errorf("migrate source: %w", err)
	}
	mig, err := migrate.NewWithInstance("iofs", src, "pgx", driver)
	if err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if err := mig.Up(); err != nil {
		return nil, fmt.Errorf("migrate up: %w", err)
	}
	cfg, err := pgxpool.ParseConfig(connStr)
	if err != nil {
		return nil, fmt.Errorf("pool config: %w", err)
	}
	// Room for every parallel call of a test, the transaction that holds
	// them back and the read that watches them wait.
	cfg.MaxConns = parallelCalls + 4
	pool, err = pgxpool.NewWithConfig(ctx, cfg)
	return container, err
}

const (
	parallelCalls = 12
	sonnet        = "anthropic/claude-sonnet-5"
)

// model costs one micro-dollar a token, whatever the token.
var model = domain.Model{ID: "claude-sonnet-5", Prices: addedmodel.Prices{Input: 1e6, Output: 1e6, CacheRead: 1e6, CacheWrite: 1e6}}

// rig is a ledger on a clock the test moves, and one turn.
type rig struct {
	*modelrelay.Service
	t             *testing.T
	now           time.Time
	session, turn pgtype.UUID
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, now: time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)}
	r.Service = modelrelay.New(pool, narvipg.NewModelRelayStore(pool), platform.DefaultTimeouts(), func() time.Time { return r.now })
	if err := pool.QueryRow(context.Background(), `
		WITH s AS (INSERT INTO sessions (spawn_source) VALUES ('github') RETURNING id)
		INSERT INTO turns (session_id, status, prompt) SELECT id, 'processing', 'review' FROM s RETURNING session_id, id`).Scan(&r.session, &r.turn); err != nil {
		t.Fatalf("insert a turn: %v", err)
	}
	return r
}

func (r *rig) issue(ceiling domain.MicroUSD) map[reviewengine.Pass]string {
	r.t.Helper()
	tokens, err := r.IssueAttempt(context.Background(), modelrelay.Attempt{TurnID: r.turn, Models: []string{sonnet}, Ceiling: ceiling})
	if err != nil {
		r.t.Fatalf("IssueAttempt: %v", err)
	}
	return tokens
}

func (r *rig) reserve(token string, reservation domain.MicroUSD) (modelrelay.Call, error) {
	return r.Reserve(context.Background(), token, "anthropic", domain.Admitted{Model: model, Reservation: reservation})
}

func (r *rig) mustReserve(token string, reservation domain.MicroUSD) modelrelay.Call {
	r.t.Helper()
	call, err := r.reserve(token, reservation)
	if err != nil {
		r.t.Fatalf("Reserve(%d): %v", reservation, err)
	}
	return call
}

func (r *rig) settle(call modelrelay.Call, e domain.Ending) {
	r.t.Helper()
	if _, err := r.Settle(context.Background(), call, e); err != nil {
		r.t.Fatalf("Settle: %v", err)
	}
}

func (r *rig) read() modelrelay.AttemptRecord {
	r.t.Helper()
	rec, err := r.ReadAttempt(context.Background(), r.turn)
	if err != nil {
		r.t.Fatalf("ReadAttempt: %v", err)
	}
	return rec
}

// wantCharged fails the test unless the attempt is charged want.
func (r *rig) wantCharged(want domain.MicroUSD) {
	r.t.Helper()
	if got := r.read().Charged; got != want {
		r.t.Errorf("charged %d, want %d", got, want)
	}
}

// answered is the end of a call the provider finished, for tokens tokens.
func answered(tokens int64) domain.Ending {
	return domain.Ending{HTTPStatus: 200, Usage: &domain.Usage{Model: model.ID, InputTokens: tokens, Geo: "global"}}
}

// denied is the reason err denies a call for, "" when it is no denial.
func denied(err error) domain.Reason {
	var d *modelrelay.Denial
	if errors.As(err, &d) {
		return d.Reason
	}
	return ""
}

// holdAttempt locks the attempt's row, runs start, waits until waiting
// statements of this database wait for a lock, applies change under the
// lock, and lets them go. What each of them read before it waited is then
// out of date.
func (r *rig) holdAttempt(waiting int, change string, start func()) {
	r.t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		r.t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT 1 FROM model_relay_scopes WHERE turn_id = $1 FOR UPDATE`, r.turn); err != nil {
		r.t.Fatalf("hold the attempt: %v", err)
	}
	start()
	deadline := time.Now().Add(20 * time.Second)
	for n := 0; n != waiting; time.Sleep(10 * time.Millisecond) {
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n); err != nil {
			r.t.Fatalf("read the waits: %v", err)
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("%d statements wait for the attempt, want %d", n, waiting)
		}
	}
	if change != "" {
		if _, err := tx.Exec(ctx, change, r.turn); err != nil {
			r.t.Fatalf("change the attempt: %v", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		r.t.Fatalf("release the attempt: %v", err)
	}
}

// TestIssueAttempt_OneTokenPerPassKeptAsAHash: each engine pass gets a token
// of its own, which opens that pass and the attempt's models, and no table of
// the ledger holds one.
func TestIssueAttempt_OneTokenPerPassKeptAsAHash(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	tokens := r.issue(1_000)
	if len(tokens) != len(reviewengine.Passes()) {
		t.Fatalf("%d tokens, want one per pass (%d)", len(tokens), len(reviewengine.Passes()))
	}
	r.settle(r.mustReserve(tokens[reviewengine.PassPrimary], 10), answered(1))
	seen := map[string]bool{}
	for _, pass := range reviewengine.Passes() {
		token := tokens[pass]
		if token == "" || seen[token] {
			t.Fatalf("%s's token is empty or another pass's", pass)
		}
		seen[token] = true
		grant, err := r.Authenticate(ctx, token)
		if want := (modelrelay.Grant{SessionID: r.session, Pass: pass, Models: []string{sonnet}}); err != nil || !reflect.DeepEqual(grant, want) {
			t.Errorf("Authenticate(%s's token) = %+v, %v; want %+v", pass, grant, err, want)
		}
		for _, table := range []string{"model_relay_scopes", "model_relay_tokens", "model_relay_calls"} {
			var held int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM `+table+` AS x WHERE strpos(x::text, $1) > 0`, token).Scan(&held); err != nil || held != 0 {
				t.Errorf("%d rows of %s hold %s's token (err %v)", held, table, pass, err)
			}
		}
	}
}

func TestIssueAttempt_Refuses(t *testing.T) {
	r := newRig(t)
	for _, tc := range []struct {
		name    string
		attempt modelrelay.Attempt
	}{
		{"no model", modelrelay.Attempt{TurnID: r.turn, Ceiling: 1}},
		{"no ceiling", modelrelay.Attempt{TurnID: r.turn, Models: []string{sonnet}}},
		{"a model with no provider", modelrelay.Attempt{TurnID: r.turn, Models: []string{sonnet, "claude-opus-5"}, Ceiling: 1}},
		{"a turn that does not exist", modelrelay.Attempt{TurnID: pgtype.UUID{Bytes: [16]byte{1}, Valid: true}, Models: []string{sonnet}, Ceiling: 1}},
	} {
		if tokens, err := r.IssueAttempt(context.Background(), tc.attempt); err == nil || tokens != nil {
			t.Errorf("%s: tokens %v, err %v; want none and an error", tc.name, tokens, err)
		}
	}
}

// TestReserve_ParallelCallsNeverPassTheCeiling: calls that all wait for the
// attempt, each having seen it uncharged, take no more than its ceiling
// together.
func TestReserve_ParallelCallsNeverPassTheCeiling(t *testing.T) {
	for _, tc := range []struct {
		name          string
		ceiling       domain.MicroUSD
		admitted      int
		refusal, kept domain.Reason
	}{
		{name: "the ceiling fits three to the micro-dollar", ceiling: 90, admitted: 3, refusal: domain.ReasonCeiling, kept: domain.ReasonCeiling},
		{name: "one micro-dollar less fits two", ceiling: 89, admitted: 2, refusal: domain.ReasonCeiling, kept: domain.ReasonCeiling},
		{name: "with room for all, the calls in flight are bounded", ceiling: 1e9, admitted: domain.MaxCallsInFlight, refusal: domain.ReasonCallsInFlight},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			token := r.issue(tc.ceiling)[reviewengine.PassPrimary]
			errs := make([]error, parallelCalls)
			var calls errgroup.Group
			r.holdAttempt(parallelCalls, "", func() {
				for i := range errs {
					calls.Go(func() error {
						_, errs[i] = r.reserve(token, 30)
						return nil
					})
				}
			})
			_ = calls.Wait()
			admitted := 0
			for _, err := range errs {
				if err == nil {
					admitted++
				} else if denied(err) != tc.refusal {
					t.Errorf("a call was refused with %v, want %s", err, tc.refusal)
				}
			}
			rec := r.read()
			if admitted != tc.admitted || rec.Charged != domain.MicroUSD(30*tc.admitted) || rec.Charged > rec.Ceiling {
				t.Errorf("%d calls admitted, %d charged of %d; want %d calls", admitted, rec.Charged, rec.Ceiling, tc.admitted)
			}
			if rec.Refusal != tc.kept {
				t.Errorf("the attempt's refusal is %q, want %q", rec.Refusal, tc.kept)
			}
		})
	}
}

// TestReserve_CeilingDenialSaysTheAmounts: the refusal carries what the host
// is told, and leaves the attempt as it was.
func TestReserve_CeilingDenialSaysTheAmounts(t *testing.T) {
	r := newRig(t)
	token := r.issue(100)[reviewengine.PassPrimary]
	r.mustReserve(token, 80)
	_, err := r.reserve(token, 21)
	want := modelrelay.Denial{Reason: domain.ReasonCeiling, Charged: 80, Ceiling: 100, Reservation: 21}
	var got *modelrelay.Denial
	if !errors.As(err, &got) || *got != want {
		t.Fatalf("Reserve = %v, want %+v", err, want)
	}
	r.wantCharged(80)
	r.mustReserve(token, 20)
}

// TestReserve_OnlyTheAttemptsModels: a model the attempt does not name is
// refused under the lock too, whatever the caller checked before.
func TestReserve_OnlyTheAttemptsModels(t *testing.T) {
	r := newRig(t)
	token := r.issue(100)[reviewengine.PassPrimary]
	other := domain.Model{ID: "claude-opus-5", Prices: model.Prices}
	for _, tc := range []struct {
		provider string
		model    domain.Model
	}{{"anthropic", other}, {"openai", model}} {
		if _, err := r.Reserve(context.Background(), token, tc.provider, domain.Admitted{Model: tc.model, Reservation: 1}); denied(err) != domain.ReasonModelNotAllowed {
			t.Errorf("Reserve(%s/%s) = %v, want %s", tc.provider, tc.model.ID, err, domain.ReasonModelNotAllowed)
		}
	}
	if _, err := r.reserve(token, 0); err == nil || denied(err) != "" {
		t.Errorf("a call with no reservation = %v, want an error of its own", err)
	}
	r.wantCharged(0)
	if rec := r.read(); rec.Refusal != "" {
		t.Errorf("the attempt keeps the refusal %q, want none: it can still call", rec.Refusal)
	}
}

// TestToken_RefusedOnceItStops: a token that was never issued, whose attempt
// was revoked, whose issuance was replaced or whose deadline passed opens no
// call, and charges nothing.
func TestToken_RefusedOnceItStops(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		stop func(r *rig, token *string)
		want domain.Reason
	}{
		{"unknown", func(_ *rig, token *string) { *token += "x" }, domain.ReasonTokenUnknown},
		{"revoked", func(r *rig, _ *string) {
			if err := r.RevokeAttempt(ctx, r.turn); err != nil {
				r.t.Fatalf("RevokeAttempt: %v", err)
			}
		}, domain.ReasonTokenRevoked},
		{"replaced", func(r *rig, _ *string) { r.issue(100) }, domain.ReasonTokenReplaced},
		{"at the end of the turn's time", func(r *rig, _ *string) { r.now = r.now.Add(platform.DefaultTimeouts().TurnDeadline) }, domain.ReasonTokenExpired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			token := r.issue(100)[reviewengine.PassPrimary]
			r.mustReserve(token, 10)
			tc.stop(r, &token)
			if _, err := r.Authenticate(ctx, token); denied(err) != tc.want {
				t.Errorf("Authenticate = %v, want %s", err, tc.want)
			}
			if _, err := r.reserve(token, 10); denied(err) != tc.want {
				t.Errorf("Reserve = %v, want %s", err, tc.want)
			}
			r.wantCharged(10)
		})
	}
	t.Run("valid to its last instant", func(t *testing.T) {
		r := newRig(t)
		token := r.issue(100)[reviewengine.PassPrimary]
		r.now = r.now.Add(platform.DefaultTimeouts().TurnDeadline - time.Microsecond)
		r.mustReserve(token, 10)
	})
}

// TestReserve_SeesTheAttemptEndWhileItWaits: a call that waited for the
// attempt's lock reads it as its last holder left it.
func TestReserve_SeesTheAttemptEndWhileItWaits(t *testing.T) {
	for _, tc := range []struct {
		name, change string
		want         domain.Reason
	}{
		{"revoked meanwhile", `UPDATE model_relay_scopes SET revoked_at = now() WHERE turn_id = $1`, domain.ReasonTokenRevoked},
		{"issued again meanwhile", `UPDATE model_relay_scopes SET issuance = issuance + 1 WHERE turn_id = $1`, domain.ReasonTokenReplaced},
		{"charged meanwhile", `UPDATE model_relay_scopes SET charged_micros = 91 WHERE turn_id = $1`, domain.ReasonCeiling},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			token := r.issue(100)[reviewengine.PassPrimary]
			var (
				call errgroup.Group
				err  error
			)
			r.holdAttempt(1, tc.change, func() {
				call.Go(func() error {
					_, err = r.reserve(token, 10)
					return nil
				})
			})
			_ = call.Wait()
			if denied(err) != tc.want {
				t.Errorf("Reserve = %v, want %s", err, tc.want)
			}
		})
	}
}

// TestRevokeAttempt_IsFinal: no token is issued after it, a second one
// changes nothing, a turn with no token has nothing to revoke, and a call in
// flight still settles at its cost.
func TestRevokeAttempt_IsFinal(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	if err := r.RevokeAttempt(ctx, r.turn); err != nil {
		t.Fatalf("RevokeAttempt with no token issued: %v", err)
	}
	call := r.mustReserve(r.issue(100)[reviewengine.PassPrimary], 50)
	first := r.now
	for range 2 {
		if err := r.RevokeAttempt(ctx, r.turn); err != nil {
			t.Fatalf("RevokeAttempt: %v", err)
		}
		r.now = r.now.Add(time.Minute)
	}
	var revoked time.Time
	if err := pool.QueryRow(ctx, `SELECT revoked_at FROM model_relay_scopes WHERE turn_id = $1`, r.turn).Scan(&revoked); err != nil || !revoked.Equal(first) {
		t.Errorf("revoked at %v (err %v), want the first revocation's %v", revoked, err, first)
	}
	tokens, err := r.IssueAttempt(ctx, modelrelay.Attempt{TurnID: r.turn, Models: []string{sonnet}, Ceiling: 100})
	if !errors.Is(err, modelrelay.ErrAttemptRevoked) || tokens != nil {
		t.Fatalf("IssueAttempt after a revocation = %v, %v; want no token and ErrAttemptRevoked", tokens, err)
	}
	r.settle(call, answered(7))
	r.wantCharged(7)
	if got := r.read().Ledger.Calls[reviewengine.PassPrimary]; got != 1 {
		t.Errorf("the primary has %d answered calls, want the one that was in flight", got)
	}
}

// TestLedger_CountsAnsweredCallsForTheirOwnPass: a call counts for the pass
// whose token it was made under and no other, once the provider answered it.
func TestLedger_CountsAnsweredCallsForTheirOwnPass(t *testing.T) {
	r := newRig(t)
	tokens := r.issue(1e6)
	r.settle(r.mustReserve(tokens[reviewengine.PassPrimary], 10), answered(1))
	r.settle(r.mustReserve(tokens[reviewengine.PassPrimary], 10), answered(1))
	r.settle(r.mustReserve(tokens[reviewengine.PassFactCheck], 10), answered(1))
	r.settle(r.mustReserve(tokens[reviewengine.PassFactCheck], 10), domain.Ending{HTTPStatus: 529, Unbilled: true})
	r.settle(r.mustReserve(tokens[reviewengine.PassCounterReview], 10), domain.Ending{HTTPStatus: 200})
	r.mustReserve(tokens[reviewengine.PassSynthesis], 10)

	ledger := r.read().Ledger
	want := map[reviewengine.Pass]int{reviewengine.PassPrimary: 2, reviewengine.PassFactCheck: 1}
	if !ledger.Read {
		t.Error("the ledger reads as unread")
	}
	for _, pass := range reviewengine.Passes() {
		if ledger.Calls[pass] != want[pass] {
			t.Errorf("%s has %d answered calls, want %d", pass, ledger.Calls[pass], want[pass])
		}
	}
}

// TestIssueAttempt_AgainKeepsTheChargeAndNotTheCalls: tokens issued again
// start the passes over, a late answer to an earlier call included, and
// leave every cost charged.
func TestIssueAttempt_AgainKeepsTheChargeAndNotTheCalls(t *testing.T) {
	r := newRig(t)
	first := r.issue(100)
	r.settle(r.mustReserve(first[reviewengine.PassPrimary], 40), answered(30))
	late := r.mustReserve(first[reviewengine.PassFactCheck], 60)
	if _, err := r.reserve(first[reviewengine.PassPrimary], 20); denied(err) != domain.ReasonCeiling {
		t.Fatalf("Reserve past the ceiling = %v", err)
	}
	if got := r.read(); got.Refusal != domain.ReasonCeiling || got.Charged != 90 {
		t.Fatalf("before: refusal %q, %d charged; want %q, 90", got.Refusal, got.Charged, domain.ReasonCeiling)
	}

	second := r.issue(200)
	want := modelrelay.AttemptRecord{Ledger: reviewengine.RelayLedger{Read: true, Calls: map[reviewengine.Pass]int{}}, Charged: 90, Ceiling: 200}
	if got := r.read(); !reflect.DeepEqual(got, want) {
		t.Errorf("issued again = %+v, want %+v", got, want)
	}
	r.settle(late, answered(5))
	r.settle(r.mustReserve(second[reviewengine.PassPrimary], 40), answered(1))
	want.Charged, want.Ledger.Calls = 36, map[reviewengine.Pass]int{reviewengine.PassPrimary: 1}
	if got := r.read(); !reflect.DeepEqual(got, want) {
		t.Errorf("after a late answer and a new call = %+v, want %+v", got, want)
	}
}

// TestSettle_ChargesWhatTheCallCost: the charge moves from the reservation to
// the cost, and the call's row keeps what the provider said.
func TestSettle_ChargesWhatTheCallCost(t *testing.T) {
	ctx := context.Background()
	type row struct {
		State                         string
		Cost                          int64
		Answered                      *string
		In, Read, Write, Write1h, Out *int64
		Status                        *int32
	}
	str := func(s string) *string { return &s }
	i64 := func(n int64) *int64 { return &n }
	i32 := func(n int32) *int32 { return &n }
	for _, tc := range []struct {
		name string
		end  domain.Ending
		want row
	}{
		{
			"answered",
			domain.Ending{HTTPStatus: 200, Usage: &domain.Usage{Model: "claude-sonnet-5-20261001", InputTokens: 1, CacheReadTokens: 2, CacheWriteTokens: 7, CacheWrite1hTokens: 3, OutputTokens: 5, Geo: "global"}},
			row{State: "answered", Cost: 18, Answered: str("claude-sonnet-5-20261001"), In: i64(1), Read: i64(2), Write: i64(7), Write1h: i64(3), Out: i64(5), Status: i32(200)},
		},
		{
			"answered past its reservation",
			answered(5_000),
			row{State: "answered", Cost: 5_000, Answered: str("claude-sonnet-5"), In: i64(5_000), Read: i64(0), Write: i64(0), Write1h: i64(0), Out: i64(0), Status: i32(200)},
		},
		{
			"answered by a model whose name no text column holds",
			domain.Ending{HTTPStatus: 200, Usage: &domain.Usage{Model: "other\x00\xff", InputTokens: -4}},
			row{State: "answered", Cost: 100, Answered: str("other\uFFFD"), In: i64(-4), Read: i64(0), Write: i64(0), Write1h: i64(0), Out: i64(0), Status: i32(200)},
		},
		{"cut after its first bytes", domain.Ending{HTTPStatus: 200}, row{State: "failed", Cost: 100, Status: i32(200)}},
		{"never answered", domain.Ending{}, row{State: "failed", Cost: 100}},
		{"refused by the provider", domain.Ending{HTTPStatus: 429, Unbilled: true}, row{State: "failed", Cost: 0, Status: i32(429)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			call := r.mustReserve(r.issue(1_000)[reviewengine.PassPrimary], 100)
			r.wantCharged(100)
			r.now = r.now.Add(time.Minute)
			cost, err := r.Settle(ctx, call, tc.end)
			if err != nil || int64(cost) != tc.want.Cost {
				t.Fatalf("Settle = %d, %v; want %d", cost, err, tc.want.Cost)
			}
			r.wantCharged(domain.MicroUSD(tc.want.Cost))
			var (
				got            row
				reserved       int64
				started, ended time.Time
			)
			if err := pool.QueryRow(ctx, `
				SELECT c.state, c.cost_micros, c.answered_model, c.input_tokens, c.cache_read_tokens, c.cache_write_tokens,
				       c.cache_write_1h_tokens, c.output_tokens, c.http_status, c.reserved_micros, c.started_at, c.ended_at
				FROM model_relay_calls c JOIN model_relay_scopes s ON s.id = c.scope_id WHERE s.turn_id = $1`, r.turn).Scan(
				&got.State, &got.Cost, &got.Answered, &got.In, &got.Read, &got.Write, &got.Write1h, &got.Out, &got.Status, &reserved, &started, &ended); err != nil {
				t.Fatalf("read the call: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) || reserved != 100 || ended.Sub(started) != time.Minute {
				t.Errorf("the call is %+v, reserved %d, for %v; want %+v, 100, 1m", got, reserved, ended.Sub(started), tc.want)
			}
		})
	}
}

// TestSettle_Once: a call ends once, two ends at the same time included, and
// the first stands.
func TestSettle_Once(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	call := r.mustReserve(r.issue(1_000)[reviewengine.PassPrimary], 100)
	errs := make([]error, 2)
	var ends errgroup.Group
	r.holdAttempt(len(errs), "", func() {
		for i := range errs {
			ends.Go(func() error {
				_, errs[i] = r.Settle(ctx, call, answered(30))
				return nil
			})
		}
	})
	_ = ends.Wait()
	if (errs[0] == nil) == (errs[1] == nil) || !errors.Is(errors.Join(errs...), modelrelay.ErrCallEnded) {
		t.Errorf("two ends = %v, want one ErrCallEnded", errs)
	}
	if _, err := r.Settle(ctx, call, domain.Ending{}); !errors.Is(err, modelrelay.ErrCallEnded) {
		t.Errorf("a third end = %v, want ErrCallEnded", err)
	}
	r.wantCharged(30)
}

// TestReserve_ACallCutOffFreesItsPlaceNotItsReservation: a call no one ended
// stops counting as in flight once it can no longer run, and stays charged.
func TestReserve_ACallCutOffFreesItsPlaceNotItsReservation(t *testing.T) {
	r := newRig(t)
	token := r.issue(1_000)[reviewengine.PassPrimary]
	for range domain.MaxCallsInFlight {
		r.mustReserve(token, 10)
	}
	r.now = r.now.Add(platform.DefaultTimeouts().ModelRelayCallTimeout - time.Second)
	if _, err := r.reserve(token, 10); denied(err) != domain.ReasonCallsInFlight {
		t.Fatalf("Reserve while they can run = %v, want %s", err, domain.ReasonCallsInFlight)
	}
	r.now = r.now.Add(time.Second)
	r.mustReserve(token, 10)
	r.wantCharged(50)
}

// TestReserve_CallLimit: the attempt's calls are bounded whatever they cost,
// those of an earlier issuance included, and the attempt keeps the first
// bound that refused it.
func TestReserve_CallLimit(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name        string
		pastCeiling bool
		want        domain.Reason
	}{
		{name: "the first bound met", want: domain.ReasonCallLimit},
		{name: "after the ceiling refused a call", pastCeiling: true, want: domain.ReasonCeiling},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.issue(1_000)
			if _, err := pool.Exec(ctx, `
				INSERT INTO model_relay_calls (scope_id, issuance, pass, model, state, reserved_micros, cost_micros, started_at, ended_at)
				SELECT s.id, 1, 'primary', 'anthropic/claude-sonnet-5', 'failed', 1, 0, now(), now()
				FROM model_relay_scopes s, generate_series(1, $2::int) WHERE s.turn_id = $1`, r.turn, domain.MaxCalls-1); err != nil {
				t.Fatalf("insert calls: %v", err)
			}
			token := r.issue(1_000)[reviewengine.PassPrimary]
			if tc.pastCeiling {
				if _, err := r.reserve(token, 1_001); denied(err) != domain.ReasonCeiling {
					t.Fatalf("a call past the ceiling = %v, want %s", err, domain.ReasonCeiling)
				}
			}
			r.settle(r.mustReserve(token, 10), answered(1))
			if _, err := r.reserve(token, 10); denied(err) != domain.ReasonCallLimit {
				t.Errorf("the call past the limit = %v, want %s", err, domain.ReasonCallLimit)
			}
			if got := r.read().Refusal; got != tc.want {
				t.Errorf("the attempt's refusal is %q, want %q", got, tc.want)
			}
		})
	}
}

// TestReadAttempt_UnreadWhenItFails: a ledger that cannot be read says so,
// and one no token was issued for reads whole and empty.
func TestReadAttempt_UnreadWhenItFails(t *testing.T) {
	r := newRig(t)
	empty := modelrelay.AttemptRecord{Ledger: reviewengine.RelayLedger{Read: true, Calls: map[reviewengine.Pass]int{}}}
	if got := r.read(); !reflect.DeepEqual(got, empty) {
		t.Errorf("a turn with no token = %+v, want %+v", got, empty)
	}
	r.settle(r.mustReserve(r.issue(100)[reviewengine.PassPrimary], 10), answered(1))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := r.ReadAttempt(ctx, r.turn); err == nil || got.Ledger.Read || got.Ledger.Calls != nil {
		t.Errorf("a read that failed = %+v, %v; want an unread ledger and an error", got, err)
	}
}

// TestLedger_GoesWithItsSession: deleting the session deletes the attempt's
// rows, and a call still open then ends in an error, never in silence.
func TestLedger_GoesWithItsSession(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	call := r.mustReserve(r.issue(100)[reviewengine.PassPrimary], 10)
	if _, err := pool.Exec(ctx, `DELETE FROM sessions WHERE id = (SELECT session_id FROM turns WHERE id = $1)`, r.turn); err != nil {
		t.Fatalf("delete the session: %v", err)
	}
	if _, err := r.Settle(ctx, call, answered(1)); err == nil || strings.Contains(err.Error(), "already ended") {
		t.Errorf("Settle = %v, want an error naming the missing call", err)
	}
}
