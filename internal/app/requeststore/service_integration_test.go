//go:build integration

package requeststore_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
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
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/requeststore"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/migrations"
)

func newTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	startCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	const containerStartWatchdog = 2*time.Minute + 15*time.Second
	type containerStartResult struct {
		container *tcpostgres.PostgresContainer
		err       error
	}
	startCh := make(chan containerStartResult, 1)
	var startGroup errgroup.Group
	startGroup.Go(func() error {
		container, err := tcpostgres.Run(startCtx, "postgres:17-alpine",
			tcpostgres.WithDatabase("narvi_test"),
			tcpostgres.WithUsername("narvi"),
			tcpostgres.WithPassword("narvi"),
			tcpostgres.BasicWaitStrategies(),
		)
		startCh <- containerStartResult{container: container, err: err}
		return nil
	})
	var container *tcpostgres.PostgresContainer
	select {
	case res := <-startCh:
		if res.err != nil {
			t.Fatalf("start postgres container: %v", res.err)
		}
		container = res.container
	case <-time.After(containerStartWatchdog):
		t.Fatalf("start postgres container: tcpostgres.Run did not return within %s", containerStartWatchdog)
	}
	t.Cleanup(func() {
		if err := testcontainers.TerminateContainer(container); err != nil {
			t.Errorf("terminate container: %v", err)
		}
	})
	connStr, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("connection string: %v", err)
	}
	migrateDB, err := sql.Open("pgx", connStr)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = migrateDB.Close() })
	dbDriver, err := migratepg.WithInstance(migrateDB, &migratepg.Config{})
	if err != nil {
		t.Fatalf("migrate postgres driver: %v", err)
	}
	srcDriver, err := iofs.New(migrations.FS, ".")
	if err != nil {
		t.Fatalf("migrate iofs source: %v", err)
	}
	m, err := migrate.NewWithInstance("iofs", srcDriver, "pgx", dbDriver)
	if err != nil {
		t.Fatalf("migrate.NewWithInstance: %v", err)
	}
	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("migrate up: %v", err)
	}
	pool, err := pgxpool.New(ctx, connStr)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// rig is one database and three services over it: one under the trace key
// "k", one under another key (a rotation), and one with no key; all read
// the same fake clock.
type rig struct {
	pool    *pgxpool.Pool
	rows    *narvipg.RequestStore
	svc     *requeststore.Service
	rotated *requeststore.Service
	noKey   *requeststore.Service
	sweeper *requeststore.Sweeper
	now     time.Time
}

func newRig(t *testing.T) *rig {
	t.Helper()
	pool := newTestPool(t)
	r := &rig{pool: pool, rows: narvipg.NewRequestStore(pool), now: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
	clock := func() time.Time { return r.now }
	audit := narvipg.NewAuditLogStore(pool)
	timeouts := platform.DefaultTimeouts()
	sealer := func(key string) *requeststore.Sealer {
		k, err := decisiontrace.NewKeyer([]byte(strings.Repeat(key, decisiontrace.KeyBytes)))
		if err != nil {
			t.Fatalf("NewKeyer: %v", err)
		}
		s, err := requeststore.NewSealer(k, rand.Reader)
		if err != nil {
			t.Fatalf("NewSealer: %v", err)
		}
		return s
	}
	r.svc = requeststore.New(pool, r.rows, audit, sealer("k"), timeouts, clock)
	r.rotated = requeststore.New(pool, r.rows, audit, sealer("o"), timeouts, clock)
	r.noKey = requeststore.New(pool, r.rows, audit, nil, timeouts, clock)
	sw, err := requeststore.NewSweeper(pool, r.rows, timeouts, clock)
	if err != nil {
		t.Fatalf("NewSweeper: %v", err)
	}
	r.sweeper = sw
	return r
}

func (r *rig) exec(t *testing.T, stmt string, args ...any) {
	t.Helper()
	if _, err := r.pool.Exec(context.Background(), stmt, args...); err != nil {
		t.Fatalf("exec %q: %v", stmt, err)
	}
}

func (r *rig) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := r.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

func (r *rig) session(t *testing.T) pgtype.UUID {
	t.Helper()
	var id pgtype.UUID
	if err := r.pool.QueryRow(context.Background(), `INSERT INTO sessions (spawn_source) VALUES ('web') RETURNING id`).Scan(&id); err != nil {
		t.Fatalf("insert session: %v", err)
	}
	return id
}

// turn inserts a turn of session, ended at end when end is not zero.
func (r *rig) turn(t *testing.T, session pgtype.UUID, end time.Time) pgtype.UUID {
	t.Helper()
	var id pgtype.UUID
	completed := pgtype.Timestamptz{Time: end, Valid: !end.IsZero()}
	if err := r.pool.QueryRow(context.Background(),
		`INSERT INTO turns (session_id, status, prompt, created_at, completed_at) VALUES ($1, 'completed', 'x', $2, $3) RETURNING id`,
		session, r.now.Add(-time.Hour), completed).Scan(&id); err != nil {
		t.Fatalf("insert turn: %v", err)
	}
	return id
}

func (r *rig) manifest(t *testing.T, session, turn pgtype.UUID, step string) {
	t.Helper()
	r.exec(t, `INSERT INTO turn_step_manifests (session_id, step_id, turn_id, step_index, capture, segmented, rebased, entered, decision)
		VALUES ($1, $2, $3, 1, 'recorded', true, true, '[]', '[{"class":"respond"}]')`, session, step, turn)
}

func (r *rig) setRepo(t *testing.T, repo string, on bool) requeststore.Change {
	t.Helper()
	c, err := r.svc.SetEnabled(context.Background(), pgtype.UUID{}, repo, on)
	if err != nil {
		t.Fatalf("SetEnabled(%s, %v): %v", repo, on, err)
	}
	return c
}

// storingTurn is a turn of a new session decided to store under repos,
// every one turned on.
func (r *rig) storingTurn(t *testing.T, end time.Time, repos ...string) (pgtype.UUID, pgtype.UUID) {
	t.Helper()
	for _, repo := range repos {
		r.setRepo(t, repo, true)
	}
	session := r.session(t)
	turn := r.turn(t, session, end)
	stores, err := r.svc.DecideTurn(context.Background(), turn, repos)
	if err != nil || !stores {
		t.Fatalf("DecideTurn = %v, %v; want a storing turn", stores, err)
	}
	return session, turn
}

// request builds a body holding marker and the spans the extension would
// give it.
func request(marker string, messages int) ([]byte, []decisiontrace.RequestSpan) {
	var b bytes.Buffer
	var spans []decisiontrace.RequestSpan
	b.WriteString(`{"model":"m","system":"`)
	s := int64(b.Len())
	b.WriteString("the system rules")
	spans = append(spans, decisiontrace.RequestSpan{Kind: "runtime_prompt", Ref: "rules", Start: s, End: int64(b.Len())})
	b.WriteString(`","messages":[`)
	for i := range messages {
		if i > 0 {
			b.WriteString(",")
		}
		s := int64(b.Len())
		fmt.Fprintf(&b, `{"role":"user","content":"message %d %s"}`, i, marker)
		spans = append(spans, decisiontrace.RequestSpan{Kind: "turn_prompt", Start: s, End: int64(b.Len())})
	}
	b.WriteString(`]}`)
	return b.Bytes(), spans
}

// send writes body's segments, in chunks of at most chunkSize bytes, then
// the step, as an agent would.
func (r *rig) send(t *testing.T, svc *requeststore.Service, session, turn pgtype.UUID, step string, body []byte, spans []decisiontrace.RequestSpan, chunkSize int) requeststore.StepState {
	t.Helper()
	ctx := context.Background()
	layout, segments, err := decisiontrace.Cut(body, spans)
	if err != nil {
		t.Fatalf("Cut: %v", err)
	}
	for _, seg := range segments {
		chunks := (len(seg.Data) + chunkSize - 1) / chunkSize
		for i := range chunks {
			end := min((i+1)*chunkSize, len(seg.Data))
			if _, err := writeChunk(ctx, svc, turn, seg.SHA256, int32(i), int32(chunks), seg.Data[i*chunkSize:end]); err != nil {
				t.Fatalf("WriteChunk: %v", err)
			}
		}
	}
	state, err := svc.WriteStep(ctx, session, turn, step, layout)
	if err != nil {
		t.Fatalf("WriteStep: %v", err)
	}
	return state
}

// writeChunk writes one chunk alone.
func writeChunk(ctx context.Context, svc *requeststore.Service, turn pgtype.UUID, sha256 string, chunk, chunks int32, data []byte) (requeststore.ChunkOutcome, error) {
	out, err := svc.WriteChunks(ctx, turn, []requeststore.Chunk{{SHA256: sha256, Chunk: chunk, Chunks: chunks, Data: data}})
	if err != nil {
		return "", err
	}
	return out[0], nil
}

func (r *rig) read(t *testing.T, svc *requeststore.Service, session pgtype.UUID, step string) requeststore.Read {
	t.Helper()
	read, err := svc.Read(context.Background(), session, step)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	return read
}

func TestRequestStore_ReconstitutesTheExactBytes(t *testing.T) {
	r := newRig(t)
	session, turn := r.storingTurn(t, time.Time{}, "acme/app")
	first, firstSpans := request("m", 2)
	second, secondSpans := request("m", 3) // the first plus a message: shared segments
	for _, tc := range []struct {
		step  string
		body  []byte
		spans []decisiontrace.RequestSpan
		chunk int
	}{
		{"m1.main.1.s", first, firstSpans, 7},
		{"m2.main.2.s", second, secondSpans, 1 << 20},
	} {
		if state := r.send(t, r.svc, session, turn, tc.step, tc.body, tc.spans, tc.chunk); state != requeststore.StepStored {
			t.Fatalf("%s: WriteStep = %s, want stored", tc.step, state)
		}
		read := r.read(t, r.svc, session, tc.step)
		if read.State != requeststore.ReadStored || !bytes.Equal(read.Body, tc.body) {
			t.Fatalf("%s: read %s (%s), %q; want the request's bytes", tc.step, read.State, read.Reason, read.Body)
		}
		sum := sha256.Sum256(tc.body)
		if read.SHA256 != hex.EncodeToString(sum[:]) || len(read.Spans) != len(tc.spans) {
			t.Fatalf("%s: read sha256 %s and %d spans, want the request's and %d", tc.step, read.SHA256, len(read.Spans), len(tc.spans))
		}
		for i, s := range read.Spans {
			if s != tc.spans[i] {
				t.Errorf("%s: span %d = %+v, want %+v", tc.step, i, s, tc.spans[i])
			}
		}
	}
	// The second request repeats the first's segments: each held once.
	_, segs1, _ := decisiontrace.Cut(first, firstSpans)
	_, segs2, _ := decisiontrace.Cut(second, secondSpans)
	distinct := map[string]bool{}
	for _, s := range append(segs1, segs2...) {
		distinct[s.SHA256] = true
	}
	if got := r.count(t, `SELECT count(DISTINCT digest) FROM turn_request_segments WHERE turn_id = $1`, turn); got != len(distinct) {
		t.Fatalf("%d segments held, want %d (each once)", got, len(distinct))
	}
}

func TestRequestStore_ReplayStoresOnce(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	session, turn := r.storingTurn(t, time.Time{}, "acme/app")
	body, spans := request("m", 1)
	r.send(t, r.svc, session, turn, "m1.main.1.s", body, spans, 1<<20)
	rows := r.count(t, `SELECT count(*) FROM turn_request_segments WHERE turn_id = $1`, turn)
	charged := r.count(t, `SELECT request_store_bytes FROM turns WHERE id = $1`, turn)

	layout, segments, _ := decisiontrace.Cut(body, spans)
	for _, seg := range segments {
		got, err := writeChunk(ctx, r.svc, turn, seg.SHA256, 0, 1, seg.Data)
		if err != nil || got != requeststore.ChunkDuplicate {
			t.Fatalf("replayed chunk = %s, %v; want duplicate", got, err)
		}
	}
	if got, err := r.svc.WriteStep(ctx, session, turn, "m1.main.1.s", layout); err != nil || got != requeststore.StepDuplicate {
		t.Fatalf("replayed step = %s, %v; want duplicate", got, err)
	}
	if got := r.count(t, `SELECT count(*) FROM turn_request_segments WHERE turn_id = $1`, turn); got != rows {
		t.Fatalf("%d segment rows after a replay, want %d", got, rows)
	}
	if got := r.count(t, `SELECT request_store_bytes FROM turns WHERE id = $1`, turn); got != charged {
		t.Fatalf("the turn was charged %d after a replay, want %d", got, charged)
	}
}

func TestRequestStore_TablesHoldCiphertextOnly(t *testing.T) {
	r := newRig(t)
	const marker = "PLANTED-MARKER-7f3a"
	session, turn := r.storingTurn(t, time.Time{}, "acme/app")
	body, spans := request(marker, 2)
	r.send(t, r.svc, session, turn, "m1.main.1.s", body, spans, 5)
	_, segments, _ := decisiontrace.Cut(body, spans)
	needles := []string{marker, hex.EncodeToString([]byte(marker)), "the system rules"}
	for _, s := range segments {
		needles = append(needles, s.SHA256) // a plain digest of a segment is never stored
	}
	for _, table := range []string{"turn_request_segments", "turn_step_requests"} {
		rows, err := r.pool.Query(context.Background(), `SELECT t::text FROM `+table+` AS t`)
		if err != nil {
			t.Fatalf("scan %s: %v", table, err)
		}
		var texts []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				rows.Close()
				t.Fatalf("scan %s: %v", table, err)
			}
			texts = append(texts, s)
		}
		rows.Close()
		if len(texts) == 0 {
			t.Fatalf("%s holds no row", table)
		}
		for _, text := range texts {
			for _, needle := range needles {
				if strings.Contains(text, needle) {
					t.Errorf("%s holds %q in clear", table, needle)
				}
			}
		}
	}
}

func TestDecideTurn(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.setRepo(t, "acme/on", true)
	r.setRepo(t, "Acme/Other", true)
	r.setRepo(t, "acme/off", false)
	tests := []struct {
		name  string
		svc   *requeststore.Service
		repos []string
		want  bool
	}{
		{"every repository on", r.svc, []string{"acme/on", "acme/other"}, true},
		{"a repository's name in another case", r.svc, []string{"ACME/ON"}, true},
		{"one of two off", r.svc, []string{"acme/on", "acme/off"}, false},
		{"one of two never configured", r.svc, []string{"acme/on", "acme/unknown"}, false},
		{"no repository", r.svc, nil, false},
		{"no trace key", r.noKey, []string{"acme/on"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			turn := r.turn(t, r.session(t), time.Time{})
			got, err := tt.svc.DecideTurn(ctx, turn, tt.repos)
			if err != nil || got != tt.want {
				t.Fatalf("DecideTurn = %v, %v; want %v", got, err, tt.want)
			}
			// A turn that stores records it with its repositories; one
			// that does not writes nothing on its row.
			recorded := r.count(t, `SELECT count(*) FROM turns WHERE id = $1 AND request_store_repos IS NOT NULL`, turn)
			if want := map[bool]int{true: 1, false: 0}[tt.want]; recorded != want {
				t.Fatalf("%d decisions recorded on the turn, want %d", recorded, want)
			}
			// A storing turn's record is read back while its repositories
			// stay on, whatever a later dispatch names.
			if tt.want {
				again, err := r.svc.DecideTurn(ctx, turn, tt.repos)
				if err != nil || !again {
					t.Fatalf("a second DecideTurn = %v, %v; want the first, true", again, err)
				}
			}
		})
	}
}

// TestDecideTurn_WritesNothingWhileTheStoreIsOff holds technical plan
// §52.4's "nothing a session runs changes while the store is off": a
// dispatch of a session whose repository is off, or of a deployment with
// no key, neither writes the turn's row (its xmin unchanged) nor locks a
// repository's setting (its xmax unchanged: a row lock writes it). A turn left
// undecided decides at a later dispatch, once every repository is on; a
// storing turn keeps its record.
func TestDecideTurn_WritesNothingWhileTheStoreIsOff(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.setRepo(t, "acme/app", false)
	r.setRepo(t, "acme/lib", true)
	turn := r.turn(t, r.session(t), time.Time{})
	before := r.count(t, `SELECT xmin::text::bigint FROM turns WHERE id = $1`, turn)
	settingLock := `SELECT xmax::text::bigint FROM repo_settings WHERE repo_full_name = 'acme/lib'`
	lockBefore := r.count(t, settingLock)

	for _, svc := range []*requeststore.Service{r.svc, r.noKey} {
		if got, err := svc.DecideTurn(ctx, turn, []string{"acme/app", "acme/lib"}); err != nil || got {
			t.Fatalf("DecideTurn = %v, %v; want false", got, err)
		}
	}
	if after := r.count(t, `SELECT xmin::text::bigint FROM turns WHERE id = $1`, turn); after != before {
		t.Fatalf("the turn's row was written (xmin %d, then %d)", before, after)
	}
	if n := r.count(t, `SELECT count(*) FROM turns WHERE id = $1 AND (request_store OR request_store_repos IS NOT NULL)`, turn); n != 0 {
		t.Fatal("a turn that does not store recorded a decision")
	}
	if lockAfter := r.count(t, settingLock); lockAfter != lockBefore {
		t.Fatalf("the decision locked a repository's setting while the store was off (xmax %d, then %d)", lockBefore, lockAfter)
	}

	// Turned on, the same turn decides at its next dispatch, and keeps it.
	r.setRepo(t, "acme/app", true)
	if got, err := r.svc.DecideTurn(ctx, turn, []string{"acme/app", "acme/lib"}); err != nil || !got {
		t.Fatalf("DecideTurn once both are on = %v, %v; want true", got, err)
	}
	if n := r.count(t, `SELECT count(*) FROM turns WHERE id = $1 AND request_store AND request_store_repos = ARRAY['acme/app','acme/lib']`, turn); n != 1 {
		t.Fatal("the storing decision is not recorded with its repositories")
	}
}

// TestDecideTurn_ARepositoryTurnedOffWhileItDecides runs a decision
// against a write that turns one of the session's repositories off after
// the decision's first look read it on: the decision waits for the
// setting's lock, reads it off, and records nothing, so a turn never
// stores under a repository turned off before its decision committed.
func TestDecideTurn_ARepositoryTurnedOffWhileItDecides(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.setRepo(t, "acme/app", true)
	turn := r.turn(t, r.session(t), time.Time{})

	off, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = off.Rollback(ctx) }()
	if _, err := off.Exec(ctx, `UPDATE repo_settings SET request_store_enabled = false WHERE repo_full_name = 'acme/app'`); err != nil {
		t.Fatalf("turn the repository off, uncommitted: %v", err)
	}
	var offPID int32
	if err := off.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&offPID); err != nil {
		t.Fatalf("read the writer's backend: %v", err)
	}

	var g errgroup.Group
	var decided bool
	g.Go(func() error {
		var err error
		decided, err = r.svc.DecideTurn(ctx, turn, []string{"acme/app"})
		return err
	})
	waited := waitForABackendBlockedBy(ctx, r, offPID)
	commitErr := off.Commit(ctx)
	decideErr := g.Wait()
	switch {
	case waited != nil:
		t.Fatalf("the decision never waited on the setting's lock: %v", waited)
	case commitErr != nil:
		t.Fatalf("commit the setting: %v", commitErr)
	case decideErr != nil:
		t.Fatalf("DecideTurn: %v", decideErr)
	case decided:
		t.Fatal("DecideTurn = true for a repository turned off before it committed")
	}
	if n := r.count(t, `SELECT count(*) FROM turns WHERE id = $1 AND (request_store OR request_store_repos IS NOT NULL)`, turn); n != 0 {
		t.Fatal("a decision was recorded under a repository turned off")
	}
}

func TestRequestStore_StoresNothingForATurnThatDoesNotStore(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.setRepo(t, "acme/on", true)
	body, spans := request("m", 1)
	layout, segments, _ := decisiontrace.Cut(body, spans)

	notStoring := r.turn(t, r.session(t), time.Time{})
	if _, err := r.svc.DecideTurn(ctx, notStoring, []string{"acme/on", "acme/off"}); err != nil {
		t.Fatalf("DecideTurn: %v", err)
	}
	session, turnedOff := r.storingTurn(t, time.Time{}, "acme/on", "acme/second")
	r.setRepo(t, "acme/second", false)

	for _, tc := range []struct {
		name      string
		session   pgtype.UUID
		turn      pgtype.UUID
		wantChunk requeststore.ChunkOutcome
		wantStep  requeststore.StepState
	}{
		{"a turn decided not to store", r.session(t), notStoring, requeststore.ChunkNotStoring, requeststore.StepNotStoring},
		{"a storing turn once one of its two repositories is off", session, turnedOff, requeststore.ChunkNotStoring, requeststore.StepStoreOff},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, seg := range segments {
				if got, err := writeChunk(ctx, r.svc, tc.turn, seg.SHA256, 0, 1, seg.Data); err != nil || got != tc.wantChunk {
					t.Fatalf("WriteChunk = %s, %v; want %s", got, err, tc.wantChunk)
				}
			}
			sess := tc.session
			if tc.turn == notStoring {
				if err := r.pool.QueryRow(ctx, `SELECT session_id FROM turns WHERE id = $1`, tc.turn).Scan(&sess); err != nil {
					t.Fatalf("read the turn's session: %v", err)
				}
			}
			if got, err := r.svc.WriteStep(ctx, sess, tc.turn, "m1.main.1.s", layout); err != nil || got != tc.wantStep {
				t.Fatalf("WriteStep = %s, %v; want %s", got, err, tc.wantStep)
			}
			if n := r.count(t, `SELECT count(*) FROM turn_request_segments WHERE turn_id = $1`, tc.turn); n != 0 {
				t.Fatalf("%d segment rows stored", n)
			}
		})
	}
}

func TestSetEnabled_OffDeletesInTheSameWrite(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	session, turn := r.storingTurn(t, time.Time{}, "acme/app")
	keptSession, keptTurn := r.storingTurn(t, time.Time{}, "acme/kept")
	body, spans := request("m", 2)
	r.send(t, r.svc, session, turn, "m1.main.1.s", body, spans, 1<<20)
	r.send(t, r.svc, keptSession, keptTurn, "k1.main.1.s", body, spans, 1<<20)
	audits := r.count(t, `SELECT count(*) FROM audit_log WHERE action = 'request_store.set'`)

	change := r.setRepo(t, "acme/app", false)
	if !change.Previous || change.Enabled || change.SegmentsDeleted == 0 || change.StepsDeleted != 1 {
		t.Fatalf("SetEnabled(off) = %+v; want previous on, segments and one step deleted", change)
	}
	if n := r.count(t, `SELECT count(*) FROM turn_request_segments WHERE turn_id = $1`, turn); n != 0 {
		t.Fatalf("%d segment rows left after the store was turned off", n)
	}
	if read := r.read(t, r.svc, session, "m1.main.1.s"); read.State != requeststore.ReadDeleted {
		t.Fatalf("read after off = %s, want deleted", read.State)
	}
	if read := r.read(t, r.svc, keptSession, "k1.main.1.s"); read.State != requeststore.ReadStored {
		t.Fatalf("another repository's request read %s, want stored", read.State)
	}
	var detail string
	if err := r.pool.QueryRow(ctx, `SELECT detail_json::text FROM audit_log WHERE action = 'request_store.set' AND resource_id = 'acme/app' ORDER BY created_at DESC LIMIT 1`).Scan(&detail); err != nil {
		t.Fatalf("read the audit row: %v", err)
	}
	if !strings.Contains(detail, `"enabled": false`) || !strings.Contains(detail, `"stepsDeleted": 1`) {
		t.Fatalf("audit detail = %s", detail)
	}
	if got := r.count(t, `SELECT count(*) FROM audit_log WHERE action = 'request_store.set'`); got != audits+1 {
		t.Fatalf("%d audit rows, want %d", got, audits+1)
	}

	// Turning it on without a key is refused, and writes nothing.
	if _, err := r.noKey.SetEnabled(ctx, pgtype.UUID{}, "acme/app", true); !errors.Is(err, requeststore.ErrNoTraceKey) {
		t.Fatalf("SetEnabled without a key = %v, want ErrNoTraceKey", err)
	}
	if got := r.count(t, `SELECT count(*) FROM audit_log WHERE action = 'request_store.set'`); got != audits+1 {
		t.Fatal("a refused write left an audit row")
	}
	if on := r.count(t, `SELECT count(*) FROM repo_settings WHERE repo_full_name = 'acme/app' AND request_store_enabled`); on != 0 {
		t.Fatal("a refused write turned the store on")
	}
	// Turning it off needs no key.
	if _, err := r.noKey.SetEnabled(ctx, pgtype.UUID{}, "acme/kept", false); err != nil {
		t.Fatalf("SetEnabled(off) without a key: %v", err)
	}
}

// TestSetEnabled_OffMatchesAnyCase turns a repository off under the case
// GitHub gives its name: the turn that stored under it (its repositories
// recorded lower-case) loses its requests all the same.
func TestSetEnabled_OffMatchesAnyCase(t *testing.T) {
	r := newRig(t)
	session, turn := r.storingTurn(t, time.Time{}, "Acme/App")
	body, spans := request("m", 1)
	r.send(t, r.svc, session, turn, "m1.main.1.s", body, spans, 1<<20)

	change := r.setRepo(t, "Acme/App", false)
	if change.SegmentsDeleted == 0 || change.StepsDeleted != 1 {
		t.Fatalf("SetEnabled(Acme/App, off) = %+v; want its turn's segments and step deleted", change)
	}
	if n := r.count(t, `SELECT count(*) FROM turn_request_segments WHERE turn_id = $1`, turn); n != 0 {
		t.Fatalf("%d segment rows left after the store was turned off", n)
	}
	if read := r.read(t, r.svc, session, "m1.main.1.s"); read.State != requeststore.ReadDeleted {
		t.Fatalf("read after off = %s, want deleted", read.State)
	}
}

// TestSetEnabled_OffRacesWrites turns a repository off while its turn's
// chunks are written: once both are done, nothing of the turn is stored,
// whichever committed first.
func TestSetEnabled_OffRacesWrites(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	for round := range 5 {
		repo := fmt.Sprintf("acme/race%d", round)
		_, turn := r.storingTurn(t, time.Time{}, repo)
		var g errgroup.Group
		for i := range 20 {
			g.Go(func() error {
				data := []byte(fmt.Sprintf("segment %d of round %d", i, round))
				sum := sha256.Sum256(data)
				_, err := writeChunk(ctx, r.svc, turn, hex.EncodeToString(sum[:]), 0, 1, data)
				return err
			})
		}
		g.Go(func() error {
			_, err := r.svc.SetEnabled(ctx, pgtype.UUID{}, repo, false)
			return err
		})
		if err := g.Wait(); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		if n := r.count(t, `SELECT count(*) FROM turn_request_segments WHERE turn_id = $1`, turn); n != 0 {
			t.Fatalf("round %d: %d segment rows left once the store was turned off", round, n)
		}
	}
}

func TestRequestStore_TurnBudget(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	session, turn := r.storingTurn(t, time.Time{}, "acme/app")
	body, spans := request("m", 1)
	r.exec(t, `UPDATE turns SET request_store_bytes = $2 WHERE id = $1`, turn, platform.MaxTurnRequestStoreBytes-10)
	layout, segments, _ := decisiontrace.Cut(body, spans)
	for _, seg := range segments {
		if got, err := writeChunk(ctx, r.svc, turn, seg.SHA256, 0, 1, seg.Data); err != nil || got != requeststore.ChunkTurnBudget {
			t.Fatalf("WriteChunk past the bound = %s, %v; want turn_budget", got, err)
		}
	}
	if got, err := r.svc.WriteStep(ctx, session, turn, "m1.main.1.s", layout); err != nil || got != requeststore.StepTurnBudget {
		t.Fatalf("WriteStep past the bound = %s, %v; want turn_budget", got, err)
	}
	if read := r.read(t, r.svc, session, "m1.main.1.s"); read.State != requeststore.ReadNotStored || read.Reason != "turn_budget" {
		t.Fatalf("read = %s (%s), want not_stored turn_budget", read.State, read.Reason)
	}
}

// TestRequestStore_TurnBudgetIsInclusive fills a turn's bound to the byte:
// a chunk that brings the turn to the bound exactly is stored, and a step
// whose missing parts and own layout would bring it there exactly is
// incomplete, not past the bound.
func TestRequestStore_TurnBudgetIsInclusive(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	session, turn := r.storingTurn(t, time.Time{}, "acme/app")
	body, spans := request("m", 1)
	layout, segments, _ := decisiontrace.Cut(body, spans)
	var missing int64
	for _, seg := range segments {
		missing += int64(len(seg.Data)) + platform.RequestStoreChunkChargeBytes
	}
	other, otherTurn := r.storingTurn(t, time.Time{}, "acme/app")
	if got, err := r.svc.WriteStep(ctx, other, otherTurn, "at.main.1.s", layout); err != nil || got != requeststore.StepIncomplete {
		t.Fatalf("WriteStep with nothing held = %s, %v; want incomplete", got, err)
	}
	missing += int64(r.count(t, `SELECT request_store_bytes FROM turns WHERE id = $1`, otherTurn)) // the layout's own charge

	for _, tc := range []struct {
		step   string
		stored int64
		want   requeststore.StepState
	}{
		{"at.main.1.s", platform.MaxTurnRequestStoreBytes - missing, requeststore.StepIncomplete},
		{"past.main.1.s", platform.MaxTurnRequestStoreBytes - missing + 1, requeststore.StepTurnBudget},
	} {
		r.exec(t, `UPDATE turns SET request_store_bytes = $2 WHERE id = $1`, turn, tc.stored)
		if got, err := r.svc.WriteStep(ctx, session, turn, tc.step, layout); err != nil || got != tc.want {
			t.Fatalf("WriteStep with %d bytes stored and %d missing = %s, %v; want %s", tc.stored, missing, got, err, tc.want)
		}
	}

	seg := segments[0]
	charge := int64(len(seg.Data)) + platform.RequestStoreChunkChargeBytes
	r.exec(t, `UPDATE turns SET request_store_bytes = $2 WHERE id = $1`, turn, platform.MaxTurnRequestStoreBytes-charge)
	if got, err := writeChunk(ctx, r.svc, turn, seg.SHA256, 0, 1, seg.Data); err != nil || got != requeststore.ChunkStored {
		t.Fatalf("WriteChunk filling the bound exactly = %s, %v; want stored", got, err)
	}
	if n := r.count(t, `SELECT count(*) FROM turns WHERE id = $1 AND request_store_bytes = $2`, turn, platform.MaxTurnRequestStoreBytes); n != 1 {
		t.Fatal("the turn's bytes are not at its bound")
	}
}

// TestWriteChunks_EachItsOwnOutcome writes chunks together: one the turn
// holds and one given twice are duplicates, one past the turn's bound is
// left out while a shorter one behind it still fits, one that would have fit
// before the group is left out once the group has filled the turn, and the
// turn is charged what was stored; and one chunk out of shape stores none of them.
func TestWriteChunks_EachItsOwnOutcome(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	_, turn := r.storingTurn(t, time.Time{}, "acme/app")
	chunk := func(data string) requeststore.Chunk {
		sum := sha256.Sum256([]byte(data))
		return requeststore.Chunk{SHA256: hex.EncodeToString(sum[:]), Chunks: 1, Data: []byte(data)}
	}
	charge := func(c requeststore.Chunk) int64 { return int64(len(c.Data)) + platform.RequestStoreChunkChargeBytes }
	charged := func() int64 { return int64(r.count(t, `SELECT request_store_bytes FROM turns WHERE id = $1`, turn)) }
	held, one, long, short, last := chunk("held"), chunk("one"), chunk(strings.Repeat("long", 100)), chunk("short"), chunk("x")
	if out, err := r.svc.WriteChunks(ctx, turn, []requeststore.Chunk{held}); err != nil || !slices.Equal(out, []requeststore.ChunkOutcome{requeststore.ChunkStored}) {
		t.Fatalf("WriteChunks = %v, %v", out, err)
	}
	bad := chunk("bad")
	bad.Chunk = 1
	if out, err := r.svc.WriteChunks(ctx, turn, []requeststore.Chunk{one, bad}); !errors.Is(err, requeststore.ErrInvalidChunk) || out != nil {
		t.Fatalf("WriteChunks with one out of shape = %v, %v; want ErrInvalidChunk", out, err)
	}
	if got := charged(); got != charge(held) {
		t.Fatalf("the turn is charged %d after a refused group, want %d", got, charge(held))
	}
	start := platform.MaxTurnRequestStoreBytes - charge(one) - charge(short)
	r.exec(t, `UPDATE turns SET request_store_bytes = $2 WHERE id = $1`, turn, start)
	out, err := r.svc.WriteChunks(ctx, turn, []requeststore.Chunk{held, one, one, long, short, last})
	want := []requeststore.ChunkOutcome{requeststore.ChunkDuplicate, requeststore.ChunkStored, requeststore.ChunkDuplicate, requeststore.ChunkTurnBudget, requeststore.ChunkStored, requeststore.ChunkTurnBudget}
	if err != nil || !slices.Equal(out, want) {
		t.Fatalf("WriteChunks = %v, %v; want %v", out, err, want)
	}
	if got := charged(); got != platform.MaxTurnRequestStoreBytes {
		t.Fatalf("the turn is charged %d, want its bound of %d", got, platform.MaxTurnRequestStoreBytes)
	}
	if n := r.count(t, `SELECT count(*) FROM turn_request_segments WHERE turn_id = $1`, turn); n != 3 {
		t.Fatalf("%d chunks held, want 3", n)
	}
}

// TestWriteStep_CountsOnlyWhatIsMissing proves that a segment the turn holds
// in part is not counted whole against its bound again: turn_budget is
// final, and the step reads stored once the one chunk missing has come.
func TestWriteStep_CountsOnlyWhatIsMissing(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	session, turn := r.storingTurn(t, time.Time{}, "acme/app")
	const chunks = 4
	body := bytes.Repeat([]byte("0123456789abcdef"), chunks*platform.MaxRequestSegmentChunkBytes/16)
	layout, segments, err := decisiontrace.Cut(body, []decisiontrace.RequestSpan{{Kind: "turn_prompt", Start: 0, End: int64(len(body))}})
	if err != nil || len(segments) != 1 {
		t.Fatalf("Cut = %d segments, %v; want 1", len(segments), err)
	}
	chunk := func(i int) []byte {
		return body[i*platform.MaxRequestSegmentChunkBytes : (i+1)*platform.MaxRequestSegmentChunkBytes]
	}
	for i := range chunks - 1 {
		if got, err := writeChunk(ctx, r.svc, turn, segments[0].SHA256, int32(i), chunks, chunk(i)); err != nil || got != requeststore.ChunkStored {
			t.Fatalf("WriteChunks = %s, %v", got, err)
		}
	}
	// Room for the last chunk and the layout, not for the segment again.
	r.exec(t, `UPDATE turns SET request_store_bytes = $2 WHERE id = $1`, turn, platform.MaxTurnRequestStoreBytes-2*platform.MaxRequestSegmentChunkBytes)
	if got, err := r.svc.WriteStep(ctx, session, turn, "s1", layout); err != nil || got != requeststore.StepIncomplete {
		t.Fatalf("WriteStep with one chunk missing = %s, %v; want incomplete", got, err)
	}
	if got, err := writeChunk(ctx, r.svc, turn, segments[0].SHA256, chunks-1, chunks, chunk(chunks-1)); err != nil || got != requeststore.ChunkStored {
		t.Fatalf("WriteChunks of the last = %s, %v", got, err)
	}
	if read := r.read(t, r.svc, session, "s1"); read.State != requeststore.ReadStored || !bytes.Equal(read.Body, body) {
		t.Fatalf("the step reads %s (%s), want stored", read.State, read.Reason)
	}
}

// TestWriteStep_ChecksTheHeldLengths holds a segment with more bytes than
// the layout announces for it: the segment is not whole, so the step is
// incomplete, never stored.
func TestWriteStep_ChecksTheHeldLengths(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	session, turn := r.storingTurn(t, time.Time{}, "acme/app")
	sum := func(s string) string {
		h := sha256.Sum256([]byte(s))
		return hex.EncodeToString(h[:])
	}
	layout := decisiontrace.RequestLayout{SHA256: sum("abcdef"), Bytes: 6, Parts: []decisiontrace.RequestPart{
		{SHA256: sum("abc"), Bytes: 3, Kind: "a"},
		{SHA256: sum("def"), Bytes: 3, Kind: "b"},
	}}
	for _, c := range []struct{ sha, data string }{{sum("abc"), "abcd"}, {sum("def"), "def"}} {
		if got, err := writeChunk(ctx, r.svc, turn, c.sha, 0, 1, []byte(c.data)); err != nil || got != requeststore.ChunkStored {
			t.Fatalf("WriteChunk = %s, %v", got, err)
		}
	}
	if got, err := r.svc.WriteStep(ctx, session, turn, "m1.main.1.s", layout); err != nil || got != requeststore.StepIncomplete {
		t.Fatalf("WriteStep with a segment longer than its part = %s, %v; want incomplete", got, err)
	}
}

// TestWriteStep_RefusesAnotherSessionsTurn writes a storing turn's step
// under a session that is not the turn's, and under one that does not
// exist: nothing is recorded, and the other session has no such step.
func TestWriteStep_RefusesAnotherSessionsTurn(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	session, turn := r.storingTurn(t, time.Time{}, "acme/app")
	body, spans := request("m", 1)
	layout, segments, _ := decisiontrace.Cut(body, spans)
	for _, seg := range segments {
		if _, err := writeChunk(ctx, r.svc, turn, seg.SHA256, 0, 1, seg.Data); err != nil {
			t.Fatalf("WriteChunk: %v", err)
		}
	}
	other := r.session(t)
	var gone pgtype.UUID
	_ = gone.Scan("00000000-0000-0000-0000-00000000dead")
	for _, sess := range []pgtype.UUID{other, gone} {
		if got, err := r.svc.WriteStep(ctx, sess, turn, "m1.main.1.s", layout); err != nil || got != requeststore.StepNotStoring {
			t.Fatalf("WriteStep under a session not the turn's = %s, %v; want not_storing", got, err)
		}
	}
	if n := r.count(t, `SELECT count(*) FROM turn_step_requests WHERE turn_id = $1`, turn); n != 0 {
		t.Fatalf("%d step rows recorded under another session", n)
	}
	if _, err := r.svc.Read(ctx, other, "m1.main.1.s"); !errors.Is(err, requeststore.ErrStepNotFound) {
		t.Fatalf("Read under the other session = %v, want ErrStepNotFound", err)
	}
	if got, err := r.svc.WriteStep(ctx, session, turn, "m1.main.1.s", layout); err != nil || got != requeststore.StepStored {
		t.Fatalf("WriteStep under the turn's own session = %s, %v; want stored", got, err)
	}
}

// TestWriteStep_RacesTheActorsTransaction runs a step's write against a
// transaction shaped as the session actor's (the session FOR UPDATE, then
// a write of the turn's row) on the same turn: the step's write waits for
// the session before it locks the turn, so both commit and neither waits
// on the other in a cycle.
func TestWriteStep_RacesTheActorsTransaction(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	session, turn := r.storingTurn(t, time.Time{}, "acme/app")
	body, spans := request("m", 2)
	layout, segments, _ := decisiontrace.Cut(body, spans)
	for _, seg := range segments {
		if _, err := writeChunk(ctx, r.svc, turn, seg.SHA256, 0, 1, seg.Data); err != nil {
			t.Fatalf("WriteChunk: %v", err)
		}
	}

	actor, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = actor.Rollback(ctx) }()
	if _, err := sqlcgen.New(actor).GetSessionActorEpochForUpdate(ctx, session); err != nil {
		t.Fatalf("lock the session as the actor does: %v", err)
	}
	var actorPID int32
	if err := actor.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&actorPID); err != nil {
		t.Fatalf("read the actor's backend: %v", err)
	}

	var g errgroup.Group
	var state requeststore.StepState
	g.Go(func() error {
		var err error
		state, err = r.svc.WriteStep(ctx, session, turn, "m1.main.1.s", layout)
		return err
	})
	waited := waitForABackendBlockedBy(ctx, r, actorPID)
	var actorErr error
	if waited == nil {
		if _, actorErr = actor.Exec(ctx, `UPDATE turns SET status = status WHERE id = $1`, turn); actorErr == nil {
			actorErr = actor.Commit(ctx)
		}
	}
	_ = actor.Rollback(ctx)
	writeErr := g.Wait()
	switch {
	case waited != nil:
		t.Fatalf("the step's write never waited on the actor: %v", waited)
	case actorErr != nil:
		t.Fatalf("the actor's write of the turn: %v", actorErr)
	case writeErr != nil:
		t.Fatalf("WriteStep: %v", writeErr)
	case state != requeststore.StepStored:
		t.Fatalf("WriteStep = %s, want stored", state)
	}
}

// waitForABackendBlockedBy waits until a backend waits on a lock pid
// holds, or 30 seconds pass.
func waitForABackendBlockedBy(ctx context.Context, r *rig, pid int32) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		var n int
		if err := r.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, pid).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func TestRequestStore_ReadStates(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	body, spans := request("m", 2)

	stored, storedTurn := r.storingTurn(t, r.now.Add(-time.Hour), "acme/app")
	r.send(t, r.svc, stored, storedTurn, "s.main.1.s", body, spans, 1<<20)

	incomplete, incompleteTurn := r.storingTurn(t, time.Time{}, "acme/app")
	layout, segments, _ := decisiontrace.Cut(body, spans)
	if _, err := writeChunk(ctx, r.svc, incompleteTurn, segments[0].SHA256, 0, 1, segments[0].Data); err != nil {
		t.Fatalf("WriteChunk: %v", err)
	}
	if got, err := r.svc.WriteStep(ctx, incomplete, incompleteTurn, "i.main.1.s", layout); err != nil || got != requeststore.StepIncomplete {
		t.Fatalf("WriteStep with a segment missing = %s, %v; want incomplete", got, err)
	}

	unsegmented, unsegmentedTurn := r.storingTurn(t, time.Time{}, "acme/app")
	if got, err := r.svc.WriteStepNotSegmented(ctx, unsegmented, unsegmentedTurn, "u.main.1.s"); err != nil || got != requeststore.StepNotSegmented {
		t.Fatalf("WriteStepNotSegmented = %s, %v", got, err)
	}

	notReceived, notReceivedTurn := r.storingTurn(t, time.Time{}, "acme/app")
	r.manifest(t, notReceived, notReceivedTurn, "n.main.1.s")

	off := r.session(t)
	offTurn := r.turn(t, off, time.Time{})
	r.manifest(t, off, offTurn, "o.main.1.s")

	ended := r.now.Add(-platform.DefaultTimeouts().RequestStoreRetention - time.Minute)
	expired, expiredTurn := r.storingTurn(t, ended, "acme/app")
	r.send(t, r.svc, expired, expiredTurn, "e.main.1.s", body, spans, 1<<20)
	expiredNone, expiredNoneTurn := r.storingTurn(t, ended, "acme/app")
	r.manifest(t, expiredNone, expiredNoneTurn, "x.main.1.s")

	corrupt, corruptTurn := r.storingTurn(t, time.Time{}, "acme/app")
	r.send(t, r.svc, corrupt, corruptTurn, "c.main.1.s", body, spans, 1<<20)
	r.exec(t, `UPDATE turn_request_segments SET ciphertext = set_byte(ciphertext, 0, get_byte(ciphertext, 0) # 1) WHERE turn_id = $1`, corruptTurn)

	tests := []struct {
		name       string
		svc        *requeststore.Service
		session    pgtype.UUID
		step       string
		state      requeststore.ReadState
		reason     string
		withExpiry bool
	}{
		{"stored", r.svc, stored, "s.main.1.s", requeststore.ReadStored, "", true},
		{"a segment missing", r.svc, incomplete, "i.main.1.s", requeststore.ReadNotStored, "incomplete", false},
		{"not cut into spans", r.svc, unsegmented, "u.main.1.s", requeststore.ReadNotStored, "not_segmented", false},
		{"a manifest and no request", r.svc, notReceived, "n.main.1.s", requeststore.ReadNotStored, "not_received", false},
		{"a turn that did not store", r.svc, off, "o.main.1.s", requeststore.ReadNotStored, "store_off", false},
		{"under another key", r.rotated, stored, "s.main.1.s", requeststore.ReadUnreadable, "key_rotated", true},
		{"no key", r.noKey, stored, "s.main.1.s", requeststore.ReadUnreadable, "no_key", true},
		{"a changed ciphertext", r.svc, corrupt, "c.main.1.s", requeststore.ReadUnreadable, "corrupt", false},
		{"past its retention, before the sweep", r.svc, expired, "e.main.1.s", requeststore.ReadExpired, "", false},
		{"past its retention, never received", r.svc, expiredNone, "x.main.1.s", requeststore.ReadExpired, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			read := r.read(t, tt.svc, tt.session, tt.step)
			if read.State != tt.state || read.Reason != tt.reason {
				t.Fatalf("read = %s (%s), want %s (%s)", read.State, read.Reason, tt.state, tt.reason)
			}
			if (read.ExpiresAt != nil) != tt.withExpiry {
				t.Fatalf("expiresAt = %v, want set %v", read.ExpiresAt, tt.withExpiry)
			}
			if tt.state != requeststore.ReadStored && read.Body != nil {
				t.Fatal("a request that is not stored served bytes")
			}
		})
	}
	if _, err := r.svc.Read(ctx, stored, "unknown.main.1.s"); !errors.Is(err, requeststore.ErrStepNotFound) {
		t.Fatalf("Read of an unknown step = %v, want ErrStepNotFound", err)
	}
	// Another session's step is not found, even when the step id exists.
	if _, err := r.svc.Read(ctx, off, "s.main.1.s"); !errors.Is(err, requeststore.ErrStepNotFound) {
		t.Fatalf("Read of another session's step = %v, want ErrStepNotFound", err)
	}
}

// TestRequestStore_IncompleteStepCompletes proves that a step written
// before its segments is not incomplete for good: it reads stored, byte for
// byte, once the last of them has arrived, with nothing written of the step
// again; and that one still incomplete when its repository is turned off
// reads deleted, as a stored one does.
func TestRequestStore_IncompleteStepCompletes(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	body, spans := request("m", 2)
	layout, segments, err := decisiontrace.Cut(body, spans)
	if err != nil {
		t.Fatalf("Cut: %v", err)
	}
	session, turn := r.storingTurn(t, time.Time{}, "acme/app")
	never, neverTurn := r.storingTurn(t, time.Time{}, "acme/app")
	for s, id := range map[pgtype.UUID]pgtype.UUID{session: turn, never: neverTurn} {
		if got, err := r.svc.WriteStep(ctx, s, id, "s1", layout); err != nil || got != requeststore.StepIncomplete {
			t.Fatalf("WriteStep before its segments = %s, %v; want incomplete", got, err)
		}
	}
	for i, seg := range segments {
		if read := r.read(t, r.svc, session, "s1"); read.State != requeststore.ReadNotStored || read.Reason != "incomplete" || read.Body != nil {
			t.Fatalf("with %d of %d segments held the step reads %s (%s)", i, len(segments), read.State, read.Reason)
		}
		if got, err := writeChunk(ctx, r.svc, turn, seg.SHA256, 0, 1, seg.Data); err != nil || got != requeststore.ChunkStored {
			t.Fatalf("WriteChunk = %s, %v; want stored", got, err)
		}
	}
	if read := r.read(t, r.svc, session, "s1"); read.State != requeststore.ReadStored || !bytes.Equal(read.Body, body) {
		t.Fatalf("with every segment held the step reads %s (%s), %d bytes; want the request's %d", read.State, read.Reason, len(read.Body), len(body))
	}
	if got, err := r.svc.WriteStep(ctx, session, turn, "s1", layout); err != nil || got != requeststore.StepDuplicate {
		t.Fatalf("the step's manifest replayed = %s, %v; want duplicate", got, err)
	}
	r.setRepo(t, "acme/app", false)
	for _, s := range []pgtype.UUID{session, never} {
		if read := r.read(t, r.svc, s, "s1"); read.State != requeststore.ReadDeleted {
			t.Fatalf("once the store is off the step reads %s (%s), want deleted", read.State, read.Reason)
		}
	}
}

func TestSweeper_DeletesAfterRetention(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	retention := platform.DefaultTimeouts().RequestStoreRetention
	body, spans := request("m", 1)
	end := r.now
	session, turn := r.storingTurn(t, end, "acme/app")
	r.send(t, r.svc, session, turn, "m1.main.1.s", body, spans, 1<<20)
	r.manifest(t, session, turn, "m1.main.1.s")
	// A turn that never recorded an end counts from its creation, an hour
	// before end.
	openSession, openTurn := r.storingTurn(t, time.Time{}, "acme/app")
	r.send(t, r.svc, openSession, openTurn, "o1.main.1.s", body, spans, 1<<20)

	r.now = end.Add(retention - time.Hour - time.Second)
	if n, err := r.sweeper.SweepOnce(ctx); err != nil || n != 0 {
		t.Fatalf("a sweep before any retention ended deleted %d turns (%v)", n, err)
	}
	r.now = end.Add(retention - time.Hour)
	if n, err := r.sweeper.SweepOnce(ctx); err != nil || n != 1 {
		t.Fatalf("a sweep at the open turn's retention swept %d turns (%v), want 1", n, err)
	}
	if read := r.read(t, r.svc, session, "m1.main.1.s"); read.State != requeststore.ReadStored {
		t.Fatalf("a request one hour before its retention read %s", read.State)
	}
	r.now = end.Add(retention)
	if read := r.read(t, r.svc, session, "m1.main.1.s"); read.State != requeststore.ReadExpired {
		t.Fatalf("a request at its retention, before the sweep, read %s, want expired", read.State)
	}
	if n, err := r.sweeper.SweepOnce(ctx); err != nil || n != 1 {
		t.Fatalf("a sweep at the retention swept %d turns (%v), want 1", n, err)
	}
	for _, table := range []string{"turn_request_segments", "turn_step_requests"} {
		if n := r.count(t, `SELECT count(*) FROM `+table+` WHERE turn_id = ANY($1)`, []pgtype.UUID{turn, openTurn}); n != 0 {
			t.Fatalf("%s holds %d rows after the sweep", table, n)
		}
	}
	if n := r.count(t, `SELECT count(*) FROM turn_step_manifests WHERE turn_id = $1`, turn); n != 1 {
		t.Fatal("the sweep deleted a manifest")
	}
	if read := r.read(t, r.svc, session, "m1.main.1.s"); read.State != requeststore.ReadExpired {
		t.Fatalf("a swept request read %s, want expired", read.State)
	}
}

// TestSweeper_SweepsPastOneBatch sweeps more expired turns than two of the
// sweep's batches hold: one pass deletes them all.
func TestSweeper_SweepsPastOneBatch(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	const turns = 250
	ended := r.now.Add(-platform.DefaultTimeouts().RequestStoreRetention - time.Minute)
	session := r.session(t)
	for i := range turns {
		turn := r.turn(t, session, ended)
		r.exec(t, `INSERT INTO turn_step_requests (session_id, step_id, turn_id, state) VALUES ($1, $2, $3, 'not_segmented')`,
			session, fmt.Sprintf("t%d.main.1.s", i), turn)
	}
	if n, err := r.sweeper.SweepOnce(ctx); err != nil || n != turns {
		t.Fatalf("SweepOnce = %d turns, %v; want %d", n, err, turns)
	}
	if n := r.count(t, `SELECT count(*) FROM turn_step_requests WHERE session_id = $1`, session); n != 0 {
		t.Fatalf("%d step rows left after the sweep", n)
	}
}

func TestRecordGenCredential(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	session := r.session(t)
	var deployment, personal pgtype.UUID
	_ = deployment.Scan("00000000-0000-0000-0000-0000000000d1")
	_ = personal.Scan("00000000-0000-0000-0000-0000000000a1")
	for _, c := range []struct {
		id    pgtype.UUID
		scope sqlcgen.ProviderCredentialScope
	}{{deployment, sqlcgen.ProviderCredentialScopeGlobal}, {deployment, sqlcgen.ProviderCredentialScopeGlobal}, {personal, sqlcgen.ProviderCredentialScopeUser}} {
		if err := r.rows.RecordGenCredential(ctx, session, 1, "anthropic", c.id, c.scope); err != nil {
			t.Fatalf("RecordGenCredential: %v", err)
		}
	}
	got, err := r.rows.ListGenCredentials(ctx, session, 1)
	if err != nil || len(got) != 2 {
		t.Fatalf("ListGenCredentials = %d rows, %v; want each credential once", len(got), err)
	}
	if other, _ := r.rows.ListGenCredentials(ctx, session, 2); len(other) != 0 {
		t.Fatal("another gen reads this gen's credentials")
	}
}

// TestDecideTurn_ItsRepositoriesChangedSince proves that a turn decided to
// store under some repositories stores no longer once a dispatch finds its
// session on others, whether those have the store on or not: it answers
// false, now and when the first ones come back, and writes nothing more.
// What it stored stays readable, and goes when a repository it was decided
// under is turned off, never when a new one is.
func TestDecideTurn_ItsRepositoriesChangedSince(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		newOn bool
	}{{"the new repository on", true}, {"the new repository off", false}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			session, turn := r.storingTurn(t, time.Time{}, "fork/app")
			r.setRepo(t, "acme/app", tc.newOn)
			body, spans := request("m", 1)
			if state := r.send(t, r.svc, session, turn, "s1", body, spans, 1<<20); state != requeststore.StepStored {
				t.Fatalf("WriteStep = %s, want stored", state)
			}
			for _, repos := range [][]string{{"acme/app"}, {"fork/app"}} {
				if stores, err := r.svc.DecideTurn(ctx, turn, repos); err != nil || stores {
					t.Fatalf("DecideTurn under %v = %v, %v; want the turn to store no longer", repos, stores, err)
				}
			}
			if n := r.count(t, `SELECT count(*) FROM turns WHERE id = $1 AND NOT request_store AND request_store_repos = '{fork/app}'`, turn); n != 1 {
				t.Fatal("the turn does not read stopped, under the repositories it was decided under")
			}
			sum := sha256.Sum256([]byte("more"))
			if got, err := writeChunk(ctx, r.svc, turn, hex.EncodeToString(sum[:]), 0, 1, []byte("more")); err != nil || got != requeststore.ChunkNotStoring {
				t.Fatalf("a later chunk = %s, %v; want not_storing", got, err)
			}
			if c := r.setRepo(t, "acme/app", false); c.SegmentsDeleted != 0 || c.StepsDeleted != 0 {
				t.Fatalf("turning the new repository off deleted %+v", c)
			}
			if read := r.read(t, r.svc, session, "s1"); read.State != requeststore.ReadStored || !bytes.Equal(read.Body, body) {
				t.Fatalf("the step stored before reads %s (%s), want stored", read.State, read.Reason)
			}
			if c := r.setRepo(t, "fork/app", false); c.SegmentsDeleted == 0 || c.StepsDeleted != 1 {
				t.Fatalf("turning off the repository it was decided under deleted %+v, want its segments and its step", c)
			}
		})
	}
}

// TestTurnStores proves that reading a turn's decision takes none: only a
// turn an earlier dispatch recorded as storing, under the same
// repositories, each still on, answers true, and nothing is written in any
// case.
func TestTurnStores(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.setRepo(t, "acme/app", true)
	r.setRepo(t, "acme/lib", true)
	undecided := r.turn(t, r.session(t), time.Time{})
	_, decided := r.storingTurn(t, time.Time{}, "acme/app")
	_, off := r.storingTurn(t, time.Time{}, "acme/off")
	r.setRepo(t, "acme/off", false)
	for _, tc := range []struct {
		name  string
		svc   *requeststore.Service
		turn  pgtype.UUID
		repos []string
		want  bool
	}{
		{"decided, its repository on", r.svc, decided, []string{"Acme/App"}, true},
		{"never decided, its repository on", r.svc, undecided, []string{"acme/app"}, false},
		{"decided, its repository off since", r.svc, off, []string{"acme/off"}, false},
		{"decided under another repository", r.svc, decided, []string{"acme/lib"}, false},
		{"decided, no repository now", r.svc, decided, nil, false},
		{"decided, no key now", r.noKey, decided, []string{"acme/app"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := func() string {
				var s string
				if err := r.pool.QueryRow(ctx, `SELECT xmin::text || request_store::text || coalesce(request_store_repos::text, '') FROM turns WHERE id = $1`, tc.turn).Scan(&s); err != nil {
					t.Fatalf("read the turn: %v", err)
				}
				return s
			}
			before := row()
			if got, err := tc.svc.TurnStores(ctx, tc.turn, tc.repos); err != nil || got != tc.want {
				t.Fatalf("TurnStores = %v, %v; want %v", got, err, tc.want)
			}
			if after := row(); after != before {
				t.Fatalf("the turn's row changed: %s, then %s", before, after)
			}
		})
	}
}

// TestWriteStep_LayoutsCountAgainstTheTurnBound proves that a step's sealed
// layout is charged to its turn as a chunk is, once: steps repeating one
// request the turn already holds stop being stored at the turn's bound,
// the ones past it reading turn_budget with nothing sealed.
func TestWriteStep_LayoutsCountAgainstTheTurnBound(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	session, turn := r.storingTurn(t, time.Time{}, "acme/app")
	body, spans := request("m", 3)
	layout, _, err := decisiontrace.Cut(body, spans)
	if err != nil {
		t.Fatalf("Cut: %v", err)
	}
	charged := func() int { return r.count(t, `SELECT request_store_bytes FROM turns WHERE id = $1`, turn) }
	r.send(t, r.svc, session, turn, "s0", body, spans, 1<<20)
	sealed := r.count(t, `SELECT length(sealed) FROM turn_step_requests WHERE step_id = 's0'`)
	chunks := r.count(t, `SELECT sum(bytes + $2::int) FROM turn_request_segments WHERE turn_id = $1`, turn, platform.RequestStoreChunkChargeBytes)
	each := sealed + platform.RequestStoreChunkChargeBytes
	if got := charged(); got != chunks+each {
		t.Fatalf("the turn is charged %d bytes for chunks of %d and a layout of %d, want both", got, chunks, each)
	}
	if _, err := r.svc.WriteStep(ctx, session, turn, "s0", layout); err != nil || charged() != chunks+each {
		t.Fatalf("a replayed step left the turn charged %d (%v), want %d", charged(), err, chunks+each)
	}

	// Room for exactly two more layouts of this size.
	r.exec(t, `UPDATE turns SET request_store_bytes = $2 WHERE id = $1`, turn, platform.MaxTurnRequestStoreBytes-2*each)
	for i, want := range []requeststore.StepState{requeststore.StepStored, requeststore.StepStored, requeststore.StepTurnBudget, requeststore.StepTurnBudget} {
		step := fmt.Sprintf("s%d", i+1)
		if state, err := r.svc.WriteStep(ctx, session, turn, step, layout); err != nil || state != want {
			t.Fatalf("%s: WriteStep = %s, %v; want %s", step, state, err, want)
		}
	}
	if got := charged(); got != platform.MaxTurnRequestStoreBytes {
		t.Fatalf("the turn is charged %d bytes, want its bound of %d and no more", got, platform.MaxTurnRequestStoreBytes)
	}
	if n := r.count(t, `SELECT count(*) FROM turn_step_requests WHERE turn_id = $1 AND sealed IS NOT NULL`, turn); n != 3 {
		t.Fatalf("%d layouts sealed, want the 3 within the bound", n)
	}
	if read := r.read(t, r.svc, session, "s3"); read.State != requeststore.ReadNotStored || read.Reason != string(requeststore.StepTurnBudget) {
		t.Fatalf("the step past the bound reads %s (%s), want not_stored (turn_budget)", read.State, read.Reason)
	}
}
